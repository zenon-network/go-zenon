package supervisor

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// Canonical 4-byte selectors for the 6 post-DynamicPlasmaSpork send validation
// gates (spec/05 §4 #2, spec/07 §3, §5, §6, and #151 RemoveTokenPair).
var (
	selLiquiditySetTokenTuple     = [4]byte{0xf0, 0xad, 0x68, 0xdb} // SetTokenTuple(string[],uint32[],uint32[],uint256[])
	selHtlcUnlock                 = [4]byte{0xd3, 0x37, 0x91, 0xd3} // Unlock(hash,bytes)
	selBridgeUpdateWrapRequest    = [4]byte{0xd4, 0xbb, 0x11, 0xc0} // UpdateWrapRequest(hash,string)
	selBridgeUnwrapToken          = [4]byte{0xb6, 0x06, 0x94, 0x01} // UnwrapToken(uint32,uint32,hash,uint32,address,string,uint256,string)
	selNominateGuardians          = [4]byte{0x68, 0x8a, 0xc6, 0x08} // NominateGuardians(address[])
	selBridgeChangeTssECDSAPubKey = [4]byte{0x15, 0xa0, 0xc6, 0x41} // ChangeTssECDSAPubKey(string,string,string)
	selBridgeRemoveTokenPair      = [4]byte{0xb4, 0x97, 0xbf, 0x39} // RemoveTokenPair(uint32,uint32,tokenStandard,string)
)

const sporkGatedSendABISchemaJSON = `[
	{"type":"function","name":"SetTokenTuple","inputs":[
		{"name":"tokenStandards","type":"string[]"},
		{"name":"znnPercentages","type":"uint32[]"},
		{"name":"qsrPercentages","type":"uint32[]"},
		{"name":"minAmounts","type":"uint256[]"}
	]},
	{"type":"function","name":"Unlock","inputs":[
		{"name":"id","type":"hash"},
		{"name":"preimage","type":"bytes"}
	]},
	{"type":"function","name":"UpdateWrapRequest","inputs":[
		{"name":"id","type":"hash"},
		{"name":"signature","type":"string"}
	]},
	{"type":"function","name":"UnwrapToken","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"transactionHash","type":"hash"},
		{"name":"logIndex","type":"uint32"},
		{"name":"toAddress","type":"address"},
		{"name":"tokenAddress","type":"string"},
		{"name":"amount","type":"uint256"},
		{"name":"signature","type":"string"}
	]},
	{"type":"function","name":"NominateGuardians","inputs":[
		{"name":"guardiansAddress","type":"address[]"}
	]},
	{"type":"function","name":"ChangeTssECDSAPubKey","inputs":[
		{"name":"pubKey","type":"string"},
		{"name":"oldPubKeySignature","type":"string"},
		{"name":"newPubKeySignature","type":"string"}
	]},
	{"type":"function","name":"RemoveTokenPair","inputs":[
		{"name":"networkClass","type":"uint32"},
		{"name":"chainId","type":"uint32"},
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"tokenAddress","type":"string"}
	]}
]`

var sporkGatedSendABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(sporkGatedSendABISchemaJSON))
	if err != nil {
		// Static compile-time JSON schema is tested by supervisor_test.go.
		return abi.ABI{}
	}
	return parsed
})

// VM executes Zenon account-block plasma checks, transfers, user receives, and
// deterministic embedded contract receive/rollback/descendant chaining (spec/05 §4).
type VM struct {
	registry *ContractRegistry
}

// NewVM constructs a stateless VM bound to registry (defaulting to
// NewDefaultRegistry(nil) when registry is nil).
func NewVM(registry *ContractRegistry) *VM {
	if registry == nil {
		registry = NewDefaultRegistry(nil)
	}
	return &VM{registry: registry}
}

// Registry returns the VM's immutable ContractRegistry.
func (vm *VM) Registry() *ContractRegistry { return vm.registry }

// EnoughPlasma enforces spec/05 §4 #1:
//   - Embedded sender: sets BasePlasma = 0, TotalPlasma = 0, no-op.
//   - User sender: verifies FusedPlasma <= available (ErrNotEnoughPlasma),
//     computes TotalPlasma = PoWPlasma(Difficulty, isDP) + FusedPlasma <= MaxPlasmaForAccountBlock
//     (ErrBlockPlasmaLimitReached), computes BasePlasma = GetBasePlasmaForAccountBlock
//     (ErrNotEnoughTotalPlasma if TotalPlasma < BasePlasma), updates block.BasePlasma
//     and block.TotalPlasma, and writes AddChainPlasma(FusedPlasma) to [0x05].
func (vm *VM) EnoughPlasma(ctx *AccountVmContext, block *nom.AccountBlock) error {
	if ctx == nil || block == nil {
		return vmerr.ErrInvalidArguments
	}
	if types.IsEmbeddedAddress(block.Address) {
		block.BasePlasma = 0
		block.TotalPlasma = 0
		return nil
	}

	isDP, err := ctx.IsSporkActiveErr(abi_common.DynamicPlasmaSporkID(ctx, nil))
	if err != nil {
		return vmerr.InternalError(err)
	}
	sporkMask, err := ctx.SporkMaskErr()
	if err != nil {
		return vmerr.InternalError(err)
	}

	var curChainPlasma common.Uint256
	if block.FusedPlasma > 0 {
		fusedQsr, baselineChainPlasma, err := resolvePlasmaSnapshot(ctx, block.Address, block.MomentumAcknowledged)
		if err != nil {
			return err
		}
		curChainPlasma, err = ctx.GetAccountStore().ChainPlasma()
		if err != nil {
			return err
		}

		var usedSinceMA common.Uint256
		if curChainPlasma.Cmp(baselineChainPlasma) > 0 {
			usedSinceMA, _ = curChainPlasma.Sub(baselineChainPlasma)
		}

		available := pow.AvailableFusionPlasma(fusedQsr, usedSinceMA, isDP)
		if block.FusedPlasma > available {
			return vmerr.ErrNotEnoughPlasma
		}
	}

	powPlasma := pow.PoWPlasma(block.Difficulty, isDP)
	if block.FusedPlasma > math.MaxUint64-powPlasma {
		return vmerr.ErrBlockPlasmaLimitReached
	}
	totalPlasma := powPlasma + block.FusedPlasma
	if totalPlasma > pow.MaxPlasmaForAccountBlock(isDP) {
		return vmerr.ErrBlockPlasmaLimitReached
	}

	basePlasma, err := pow.GetBasePlasmaForAccountBlock(block, sporkMask)
	if err != nil {
		return mapPowError(err)
	}
	if totalPlasma < basePlasma {
		return vmerr.ErrNotEnoughTotalPlasma
	}

	block.BasePlasma = basePlasma
	block.TotalPlasma = totalPlasma

	if block.FusedPlasma > 0 {
		nextChainPlasma, overflow := curChainPlasma.Add(common.FromUint64(block.FusedPlasma))
		if overflow {
			return chain.ErrChainPlasmaOverflow
		}
		return ctx.GetAccountStore().SetChainPlasma(nextChainPlasma)
	}
	return ctx.GetAccountStore().AddChainPlasma(0)
}

func resolvePlasmaSnapshot(
	ctx *AccountVmContext,
	addr types.Address,
	ma types.HashHeight,
) (fusedQsr common.Uint256, baselineChainPlasma common.Uint256, err error) {
	if ma == types.ZeroHashHeight || ma.Height == 0 {
		return common.ZeroUint256(), common.ZeroUint256(), vmerr.ErrABMAMustNotBeZero
	}
	ms := ctx.GetMomentumStore()
	if ms == nil {
		return common.ZeroUint256(), common.ZeroUint256(), vmerr.InternalError(chain.ErrNilStore)
	}
	frontierHH, err := ms.Identifier()
	if err != nil {
		return common.ZeroUint256(), common.ZeroUint256(), vmerr.InternalError(err)
	}

	// Fast path 1: ma matches the current MomentumStore frontier directly.
	if ma == frontierHH {
		fq, err := readBeneficiaryFusedQsrFromStore(ms, addr)
		if err != nil {
			return common.ZeroUint256(), common.ZeroUint256(), err
		}
		cp, err := ms.GetAccountStore(addr).ChainPlasma()
		if err != nil {
			return common.ZeroUint256(), common.ZeroUint256(), err
		}
		return fq, cp, nil
	}

	// Historical ma != frontierHH: verify canonicality first so non-canonical
	// references always return ErrABMAMissing rather than an internal error.
	canon, err := ms.IsCanonical(ma)
	if err != nil {
		return common.ZeroUint256(), common.ZeroUint256(), vmerr.InternalError(err)
	}
	if !canon {
		return common.ZeroUint256(), common.ZeroUint256(), vmerr.ErrABMAMissing
	}

	// Priority 2: O(log H) ChainCache whenever ma.Height <= cc.Height() and
	// ChainCache's tip (ccH, ccHash) matches or is a canonical ancestor of ms.
	// Because ma was already proven canonical in ms and ms extends (ccH, ccHash)
	// with ma.Height <= ccH, ChainCache's snapshot at ma.Height is guaranteed
	// identical — avoiding StoreLoader rollback-patch walks during coalesced
	// sync chunks where frontierHH.Height > cc.Height() (P6-09).
	if ctx.chainCache != nil {
		ccH := ctx.chainCache.Height()
		if ccH > 0 && ma.Height <= ccH {
			ccHash := ctx.chainCache.Hash()
			ccMatch := ccH == frontierHH.Height && ccHash == frontierHH.Hash
			if !ccMatch {
				ccCanonical, cErr := ms.IsCanonical(types.HashHeight{Hash: ccHash, Height: ccH})
				ccMatch = cErr == nil && ccCanonical
			}
			if ccMatch {
				fq, fErr := ctx.chainCache.GetBeneficiaryFusedQsr(addr, ma.Height)
				if fErr != nil {
					return common.ZeroUint256(), common.ZeroUint256(), fErr
				}
				cp, pErr := ctx.chainCache.GetChainPlasma(addr, ma.Height)
				if pErr != nil {
					return common.ZeroUint256(), common.ZeroUint256(), pErr
				}
				return fq, cp, nil
			}
		}
	}

	// Priority 3: Exact historical MomentumStore snapshot via StoreLoader.
	// Fail closed (NEVER silently substitute frontier ms!) when unavailable.
	histMS, release, loadErr := loadHistoricalMomentumStore(ctx, ma)
	if loadErr != nil {
		return common.ZeroUint256(), common.ZeroUint256(), loadErr
	}
	defer release()

	fq, err := readBeneficiaryFusedQsrFromStore(histMS, addr)
	if err != nil {
		return common.ZeroUint256(), common.ZeroUint256(), err
	}
	cp, err := histMS.GetAccountStore(addr).ChainPlasma()
	if err != nil {
		return common.ZeroUint256(), common.ZeroUint256(), err
	}
	return fq, cp, nil
}

// ErrHistoricalMomentumStoreUnavailable reports that execution anchored at a
// historical momentum (a delayed embedded receive's MomentumAcknowledged, or a
// historical plasma snapshot) could not obtain that exact MomentumStore. It is
// always wrapped by vmerr.InternalError, so it is never a peer validation
// verdict, and it also wraps chain.ErrMomentumNotFound when the loader is
// missing or returns no snapshot (or a snapshot at another momentum).
var ErrHistoricalMomentumStoreUnavailable = errors.New("supervisor: historical MomentumStore snapshot unavailable")

// loadHistoricalMomentumStore resolves the exact MomentumStore snapshot at ma
// through ctx.storeLoader. It fails closed with vmerr.InternalError when no
// loader is configured, the loader errors, returns a nil store, or returns a
// store positioned anywhere other than ma, and it NEVER substitutes the newer
// frontier MomentumStore. On success the returned release is non-nil and must
// be called exactly once by the caller; on failure, and on a panic before
// ownership transfers (e.g. a corrupt snapshot reader panicking inside
// Identifier()), the loader's release has already been called exactly once.
func loadHistoricalMomentumStore(ctx *AccountVmContext, ma types.HashHeight) (*chain.MomentumStore, func(), error) {
	noop := func() {}
	if ctx.storeLoader == nil {
		return nil, noop, vmerr.InternalError(fmt.Errorf("%w at %v: no MomentumStoreLoader configured: %w",
			ErrHistoricalMomentumStoreUnavailable, ma, chain.ErrMomentumNotFound))
	}
	histMS, release, err := ctx.storeLoader(ma)
	if release == nil {
		release = noop
	}
	// This function owns the loader's handle until it is handed to the caller:
	// every early return AND any panic below releases it exactly once.
	transferred := false
	defer func() {
		if !transferred {
			release()
		}
	}()
	if err != nil {
		return nil, noop, vmerr.InternalError(fmt.Errorf("%w at %v: %w", ErrHistoricalMomentumStoreUnavailable, ma, err))
	}
	if histMS == nil {
		return nil, noop, vmerr.InternalError(fmt.Errorf("%w at %v: loader returned no store: %w",
			ErrHistoricalMomentumStoreUnavailable, ma, chain.ErrMomentumNotFound))
	}
	got, err := histMS.Identifier()
	if err != nil {
		return nil, noop, vmerr.InternalError(fmt.Errorf("%w at %v: %w", ErrHistoricalMomentumStoreUnavailable, ma, err))
	}
	if got != ma {
		return nil, noop, vmerr.InternalError(fmt.Errorf("%w at %v: loader returned store at %v: %w",
			ErrHistoricalMomentumStoreUnavailable, ma, got, chain.ErrMomentumNotFound))
	}
	transferred = true
	return histMS, release, nil
}

func readBeneficiaryFusedQsrFromStore(ms *chain.MomentumStore, beneficiary types.Address) (common.Uint256, error) {
	if ms == nil {
		return common.ZeroUint256(), nil
	}
	key := plasma.FusedAmountKey(beneficiary)
	raw, ok, err := ms.GetAccountStore(types.PlasmaContract).GetStorage(key[:])
	if err != nil || !ok || len(raw) == 0 {
		return common.ZeroUint256(), err
	}
	if len(raw) == 32 {
		var b32 [32]byte
		copy(b32[:], raw)
		return common.FromBytes32(b32), nil
	}
	return common.FromBytes(raw)
}

func mapPowError(err error) error {
	switch {
	case errors.Is(err, pow.ErrABDataTooBig):
		return vmerr.ErrABDataTooBig
	case errors.Is(err, pow.ErrABTypeUnsupported):
		return vmerr.ErrABTypeUnsupported
	case errors.Is(err, pow.ErrContractDoesntExist):
		return vmerr.ErrContractDoesntExist
	case errors.Is(err, pow.ErrContractMethodNotFound):
		return vmerr.ErrContractMethodNotFound
	default:
		return err
	}
}

// ApplySend executes spec/05 §4 #2:
//  1. If ToAddress is embedded: resolve method, run post-DP CheckNoTrailingBytes
//     (ErrABDataTrailingBytes), run method.ValidateSendBlock (canonical block.Data
//     repack), and run post-DP checkSporkGatedSendRules (5 rules incl. PR #347).
//  2. Execute ApplyTransfer (balance check + 32B BE SubBalance write).
func (vm *VM) ApplySend(ctx *AccountVmContext, block *nom.AccountBlock) error {
	if ctx == nil || block == nil {
		return vmerr.ErrInvalidArguments
	}

	if types.IsEmbeddedAddress(block.ToAddress) {
		sporkMask, err := ctx.SporkMaskErr()
		if err != nil {
			return vmerr.InternalError(err)
		}
		method, err := vm.registry.GetMethod(sporkMask, block.ToAddress, block.Data)
		if err != nil {
			return err
		}
		isDP, err := ctx.IsSporkActiveErr(abi_common.DynamicPlasmaSporkID(ctx, nil))
		if err != nil {
			return vmerr.InternalError(err)
		}
		if isDP {
			if abiMethod := method.ABI(); abiMethod != nil {
				if trailing, tErr := abi.HasTrailingBytes(abiMethod, block.Data); tErr == nil && trailing {
					return vmerr.ErrABDataTrailingBytes
				}
			}
		}
		if err := method.ValidateSendBlock(block); err != nil {
			return err
		}
		if isDP {
			if err := checkSporkGatedSendRules(block); err != nil {
				return err
			}
		}
	}

	return vm.ApplyTransfer(ctx, block)
}

// ApplyTransfer executes the balance deduction for a send block (spec/05 §4 #2).
// Verifies balance >= Amount (vmerr.ErrInsufficientBalance) when
// block.TokenStandard != ZeroTokenStandard, and ALWAYS writes the 32-byte BE
// SubBalance entry (including 32 zero bytes for ZeroTokenStandard; P4-01).
func (vm *VM) ApplyTransfer(ctx *AccountVmContext, block *nom.AccountBlock) error {
	if ctx == nil || block == nil {
		return vmerr.ErrInvalidArguments
	}
	if block.TokenStandard == types.ZeroTokenStandard {
		return ctx.SubBalance(block.TokenStandard, block.Amount)
	}
	bal, err := ctx.Balance(block.TokenStandard)
	if err != nil {
		return err
	}
	if bal.Cmp(block.Amount) < 0 {
		return vmerr.ErrInsufficientBalance
	}
	return ctx.SubBalance(block.TokenStandard, block.Amount)
}

// checkSporkGatedSendRules enforces all 6 post-DynamicPlasmaSpork send-block
// validation rules specified in spec/05 §4 #2 (including PR #347 secp256k1 and #151).
func checkSporkGatedSendRules(block *nom.AccountBlock) error {
	if block == nil || len(block.Data) < 4 {
		return nil
	}
	var sel [4]byte
	copy(sel[:], block.Data[:4])
	schema := sporkGatedSendABIOnce()

	switch {
	// 1. Liquidity.SetTokenTuple: any percentage > 10_000 (or uint64 sum != 10_000 when non-empty) -> ErrInvalidPercentages.
	case block.ToAddress == types.LiquidityContract && sel == selLiquiditySetTokenTuple:
		var param struct {
			TokenStandards []string
			ZnnPercentages []uint32
			QsrPercentages []uint32
			MinAmounts     []common.Uint256
		}
		if err := schema.UnpackMethod(&param, "SetTokenTuple", block.Data); err != nil {
			return vmerr.ErrUnpackError
		}
		var sumZnn, sumQsr uint64
		for _, p := range param.ZnnPercentages {
			if p > 10_000 {
				return vmerr.ErrInvalidPercentages
			}
			sumZnn += uint64(p)
		}
		for _, p := range param.QsrPercentages {
			if p > 10_000 {
				return vmerr.ErrInvalidPercentages
			}
			sumQsr += uint64(p)
		}
		if len(param.TokenStandards) > 0 && (sumZnn != 10_000 || sumQsr != 10_000) {
			return vmerr.ErrInvalidPercentages
		}

	// 2. Htlc.Unlock: len(preimage) > 255 -> ErrInvalidPreimage.
	case block.ToAddress == types.HtlcContract && sel == selHtlcUnlock:
		var param struct {
			Id       types.Hash
			Preimage []byte
		}
		if err := schema.UnpackMethod(&param, "Unlock", block.Data); err != nil {
			return vmerr.ErrUnpackError
		}
		if len(param.Preimage) > 255 {
			return vmerr.ErrInvalidPreimage
		}

	// 3a. Bridge.UpdateWrapRequest: len(sigStr) > 88 -> ErrInvalidECDSASignature.
	case block.ToAddress == types.BridgeContract && sel == selBridgeUpdateWrapRequest:
		var param struct {
			Id        types.Hash
			Signature string
		}
		if err := schema.UnpackMethod(&param, "UpdateWrapRequest", block.Data); err != nil {
			return vmerr.ErrUnpackError
		}
		if len(param.Signature) > 88 {
			return vmerr.ErrInvalidECDSASignature
		}

	// 3b. Bridge.UnwrapToken: len(sigStr) > 88 -> ErrInvalidECDSASignature.
	case block.ToAddress == types.BridgeContract && sel == selBridgeUnwrapToken:
		var param struct {
			NetworkClass    uint32
			ChainId         uint32
			TransactionHash types.Hash
			LogIndex        uint32
			ToAddress       types.Address
			TokenAddress    string
			Amount          common.Uint256
			Signature       string
		}
		if err := schema.UnpackMethod(&param, "UnwrapToken", block.Data); err != nil {
			return vmerr.ErrUnpackError
		}
		if len(param.Signature) > 88 {
			return vmerr.ErrInvalidECDSASignature
		}

	// 4. Bridge.NominateGuardians / Liquidity.NominateGuardians: len < 5 || len > 30 || duplicate -> ErrInvalidGuardians.
	case (block.ToAddress == types.BridgeContract || block.ToAddress == types.LiquidityContract) && sel == selNominateGuardians:
		var guardians []types.Address
		if err := schema.UnpackMethod(&guardians, "NominateGuardians", block.Data); err != nil {
			return vmerr.ErrUnpackError
		}
		if len(guardians) < 5 || len(guardians) > 30 {
			return vmerr.ErrInvalidGuardians
		}
		seen := make(map[types.Address]struct{}, len(guardians))
		for _, g := range guardians {
			if _, dup := seen[g]; dup {
				return vmerr.ErrInvalidGuardians
			}
			seen[g] = struct{}{}
		}

	// 5. Bridge.ChangeTssECDSAPubKey (PR #347): 33B base64 PubKey must lie on secp256k1.
	case block.ToAddress == types.BridgeContract && sel == selBridgeChangeTssECDSAPubKey:
		var param struct {
			PubKey             string
			OldPubKeySignature string
			NewPubKeySignature string
		}
		if err := schema.UnpackMethod(&param, "ChangeTssECDSAPubKey", block.Data); err != nil {
			return vmerr.ErrUnpackError
		}
		raw, err := base64.StdEncoding.DecodeString(param.PubKey)
		if err != nil {
			return vmerr.ErrInvalidB64Decode
		}
		if len(raw) != 33 {
			return vmerr.ErrInvalidCompressedECDSAPubKeyLength
		}
		if _, err := crypto.DecompressPubkey(raw); err != nil {
			return vmerr.ErrInvalidCompressedECDSAPubKey
		}

	// 6. Bridge.RemoveTokenPair (#151): ZeroTokenStandard is rejected post-DynamicPlasmaSpork.
	case block.ToAddress == types.BridgeContract && sel == selBridgeRemoveTokenPair:
		var param struct {
			NetworkClass  uint32
			ChainId       uint32
			TokenStandard types.ZenonTokenStandard
			TokenAddress  string
		}
		if err := schema.UnpackMethod(&param, "RemoveTokenPair", block.Data); err != nil {
			return vmerr.ErrUnpackError
		}
		if param.TokenStandard == types.ZeroTokenStandard {
			return vmerr.ErrForbiddenParam
		}
	}

	return nil
}

// ApplyReceive executes spec/05 §4 #3 for a UserReceive block:
// MarkAsReceived(block.FromBlockHash) ([0x06]||hash -> be_u64(1)) +
// AddBalance(sendBlock.TokenStandard, sendBlock.Amount).
func (vm *VM) ApplyReceive(ctx *AccountVmContext, block *nom.AccountBlock) error {
	if ctx == nil || block == nil {
		return vmerr.ErrInvalidArguments
	}
	ms := ctx.GetMomentumStore()
	if ms == nil {
		return chain.ErrNilStore
	}
	sendBlock, err := ms.GetAccountBlockByHash(block.FromBlockHash)
	if err != nil {
		return err
	}
	if sendBlock == nil {
		return vmerr.ErrABFromBlockMissing
	}
	if err := ctx.GetAccountStore().MarkAsReceived(block.FromBlockHash); err != nil {
		return err
	}
	if err := ctx.AddBalance(sendBlock.TokenStandard, sendBlock.Amount); err != nil {
		return err
	}
	return nil
}

// GenerateEmbeddedReceive executes the full 6-step ContractReceive state machine
// (spec/05 §4 #4–#6):
//  1. SequencerPopFront() BEFORE Save() so [0x07] advances even on rollback.
//  2. Post-EmbeddedRefundSpork contract-to-contract empty-data refund deposit.
//  3. GetMethod (failure triggers rollbackEmbedded BEFORE Save()).
//  4. Save(), AddBalance, method.ReceiveBlock (error triggers rollbackEmbedded).
//  5. ApplySend on each emitted descendant in order (any error triggers rollbackEmbedded).
//  6. Done() and finalizeEmbedded.
//
// Returns (tx, rollbackMethodErr, fatalErr):
//   - On clean success: tx != nil (Data = be_u64(1)), rollbackMethodErr == nil, fatalErr == nil.
//   - On clean rollback: tx != nil (Data = be_u64(2)), rollbackMethodErr != nil, fatalErr == nil.
//   - On fatal error (e.g. pre-EmbeddedRefundSpork contract-to-contract stall or DB fault):
//     tx == nil, fatalErr != nil.
func (vm *VM) GenerateEmbeddedReceive(
	ctx *AccountVmContext,
	fromBlockHash types.Hash,
	targetMA types.HashHeight,
) (tx *chain.AccountBlockTransaction, rollbackCause error, fatalErr error) {
	if ctx == nil || ctx.GetMomentumStore() == nil {
		return nil, nil, vmerr.InternalError(chain.ErrNilStore)
	}
	ms := ctx.GetMomentumStore()
	sendBlock, err := ms.GetAccountBlockByHash(fromBlockHash)
	if err != nil {
		return nil, nil, vmerr.InternalError(err)
	}
	if sendBlock == nil {
		return nil, nil, vmerr.ErrABFromBlockMissing
	}

	confHeight, ok, err := ms.GetBlockConfirmationHeight(fromBlockHash)
	if err != nil {
		return nil, nil, vmerr.InternalError(err)
	}
	if !ok {
		return nil, nil, vmerr.ErrABFromBlockMissing
	}

	var maMom *nom.Momentum
	refundSporkID := abi_common.EmbeddedRefundSporkID(ctx, nil)
	if targetMA == types.ZeroHashHeight {
		maHeight := confHeight
		if ctx.address == types.TokenContract &&
			types.IsEmbeddedAddress(sendBlock.Address) &&
			sendBlock.ToAddress == types.TokenContract &&
			!sendBlock.Amount.IsZero() &&
			bytes.Equal(sendBlock.Data, vmerr.TokenBurnSelector[:]) {
			activeAtSend, err := isSporkActiveAtHeight(ms, confHeight, refundSporkID)
			if err != nil {
				return nil, nil, vmerr.InternalError(err)
			}
			if !activeAtSend {
				if recH, found, recErr := verifier.EmbeddedRefundRecoveryHeightWithParams(ms, confHeight, ctx.Params()); recErr != nil {
					return nil, nil, vmerr.InternalError(recErr)
				} else if found {
					maHeight = recH
				}
			}
		}
		if ctx.frontierMomentum != nil && ctx.frontierMomentum.Height == maHeight {
			maMom = ctx.frontierMomentum
		} else if fm, fErr := ms.FrontierHeader(); fErr == nil && fm != nil && fm.Height == maHeight {
			maMom = fm
		} else {
			maMom, err = ms.HeaderByHeight(maHeight)
			if err != nil {
				return nil, nil, vmerr.InternalError(err)
			}
			if maMom == nil {
				return nil, nil, vmerr.ErrABMAMissing
			}
		}
		targetMA = maMom.Identifier()
	} else {
		if targetMA.Height == 0 || targetMA.Hash == types.ZeroHash {
			return nil, nil, vmerr.ErrABMAMissing
		}
		if ctx.frontierMomentum != nil && ctx.frontierMomentum.Identifier() == targetMA {
			maMom = ctx.frontierMomentum
		} else if fm, fErr := ms.FrontierHeader(); fErr == nil && fm != nil && fm.Identifier() == targetMA {
			maMom = fm
		} else {
			maMom, err = ms.HeaderByHeight(targetMA.Height)
			if err != nil {
				return nil, nil, vmerr.InternalError(err)
			}
			if maMom == nil || maMom.Hash != targetMA.Hash {
				return nil, nil, vmerr.ErrABMAMissing
			}
		}
		if confHeight > targetMA.Height {
			return nil, nil, vmerr.ErrABFromBlockMissing
		}
	}

	// Anchor cross-account MomentumStore reads (e.g. AcceleratorContract reading
	// PillarContract, Pillar.Update reading delegations) strictly at targetMA
	// whenever ms is ahead of it, exactly like go-zenon's newEmbeddedBlockContext
	// (GetMomentumStore(block.MomentumAcknowledged)). Resolved BEFORE any context
	// or state mutation and fail closed: a delayed receive is NEVER executed
	// against the newer frontier ms, and a failed lookup leaves ctx untouched
	// (issue #74 / LUP-225).
	msHH, err := ms.Identifier()
	if err != nil {
		return nil, nil, vmerr.InternalError(err)
	}
	if msHH != targetMA {
		maStore, releaseMA, err := loadHistoricalMomentumStore(ctx, targetMA)
		if err != nil {
			return nil, nil, err
		}
		defer releaseMA()
		origMS := ctx.momentumStore
		ctx.momentumStore = maStore
		defer func() { ctx.momentumStore = origMS }()
	}

	// Bind spork & frontier context strictly to canonical targetMA, only once
	// the anchored snapshot is in hand.
	ctx.sporkHeight = targetMA.Height
	ctx.frontierMomentum = maMom
	ctx.frontierResolved = true

	// Step 1: SequencerPopFront() BEFORE Save() so [0x07] survives Reset()!
	mailbox := ms.GetAccountMailbox(ctx.address)
	frontHdr, err := ctx.GetAccountStore().SequencerPopFront(mailbox)
	if err != nil {
		return nil, nil, vmerr.InternalError(err)
	}
	if frontHdr == nil {
		return nil, nil, vmerr.ErrABSequencerNothing
	}
	if *frontHdr != sendBlock.Header() {
		return nil, nil, vmerr.ErrABSequencerNotNext
	}

	// Step 2: Post-EmbeddedRefundSpork contract-to-contract empty-data refund deposit.
	refundActive, err := ctx.IsSporkActiveErr(refundSporkID)
	if err != nil {
		return nil, nil, vmerr.InternalError(err)
	}
	if refundActive &&
		types.IsEmbeddedAddress(sendBlock.Address) &&
		types.IsEmbeddedAddress(sendBlock.ToAddress) &&
		len(sendBlock.Data) == 0 {
		if err := ctx.AddBalance(sendBlock.TokenStandard, sendBlock.Amount); err != nil {
			return nil, nil, err
		}
		tx, err := vm.finalizeEmbedded(ctx, sendBlock, targetMA, nil, nil)
		return tx, nil, err
	}

	// Step 3: GetMethod BEFORE Save() (Reset() with no Save() is a no-op, keeping [0x07]!).
	sporkMask, err := ctx.SporkMaskErr()
	if err != nil {
		return nil, nil, vmerr.InternalError(err)
	}
	method, err := vm.registry.GetMethod(sporkMask, ctx.address, sendBlock.Data)
	if err != nil {
		tx, rErr := vm.rollbackEmbedded(ctx, sendBlock, targetMA, err)
		return tx, err, rErr
	}

	// Step 4: Save(), AddBalance, and ReceiveBlock.
	ctx.Save()
	if err := ctx.AddBalance(sendBlock.TokenStandard, sendBlock.Amount); err != nil {
		if isInternalReceiveErr(err) {
			ctx.Reset()
			return nil, err, vmerr.InternalError(err)
		}
		tx, rErr := vm.rollbackEmbedded(ctx, sendBlock, targetMA, err)
		return tx, err, rErr
	}
	descendants, err := method.ReceiveBlock(ctx, sendBlock)
	if sporkErr := ctx.SporkErr(); sporkErr != nil {
		ctx.Reset()
		return nil, sporkErr, vmerr.InternalError(sporkErr)
	}
	if err != nil {
		if isInternalReceiveErr(err) {
			ctx.Reset()
			return nil, err, vmerr.InternalError(err)
		}
		tx, rErr := vm.rollbackEmbedded(ctx, sendBlock, targetMA, err)
		return tx, err, rErr
	}

	// Step 5: ApplySend on each emitted descendant in order; any failure rolls back all.
	maxDesc := ctx.Params().Config().MaxDescendantDepth
	if len(descendants) > maxDesc {
		tx, rErr := vm.rollbackEmbedded(ctx, sendBlock, targetMA, nom.ErrMaxDescendantDepth)
		return tx, nom.ErrMaxDescendantDepth, rErr
	}
	chainID := resolveChainID(ctx)
	version := ctx.Params().Config().AccountBlockVersion
	for _, dblock := range descendants {
		if dblock == nil {
			tx, rErr := vm.rollbackEmbedded(ctx, sendBlock, targetMA, vmerr.ErrInvalidArguments)
			return tx, vmerr.ErrInvalidArguments, rErr
		}
		dblock.Version = version
		dblock.ChainIdentifier = chainID
		dblock.BlockType = nom.BlockTypeContractSend
		dblock.Address = ctx.address
		dblock.MomentumAcknowledged = targetMA
		if err := vm.ApplySend(ctx, dblock); err != nil {
			if isInternalReceiveErr(err) {
				ctx.Reset()
				return nil, err, vmerr.InternalError(err)
			}
			tx, rErr := vm.rollbackEmbedded(ctx, sendBlock, targetMA, err)
			return tx, err, rErr
		}
	}

	// Step 6: Done() and finalizeEmbedded.
	ctx.Done()
	tx, err = vm.finalizeEmbedded(ctx, sendBlock, targetMA, descendants, nil)
	return tx, nil, err
}

// rollbackEmbedded executes spec/05 §4 #5:
//   - Reset() (rewinds to Save(), keeping pre-Save() SequencerPopFront()).
//   - AddBalance(sendBlock.TokenStandard, sendBlock.Amount) (unconditionally, P4-01).
//   - If sendBlock.Amount > 0: build refund ContractSend (ToAddress = sendBlock.Address,
//     Data = []); pre-EmbeddedRefundSpork or user recipient runs ApplySend (stalling
//     pre-spork contract-to-contract refunds with ErrContractMethodNotFound);
//     post-EmbeddedRefundSpork with embedded recipient runs ApplyTransfer directly.
//   - Return finalizeEmbedded(refundDescendants, methodErr).
func (vm *VM) rollbackEmbedded(
	ctx *AccountVmContext,
	sendBlock *nom.AccountBlock,
	targetMA types.HashHeight,
	methodErr error,
) (*chain.AccountBlockTransaction, error) {
	ctx.Reset()
	if err := ctx.AddBalance(sendBlock.TokenStandard, sendBlock.Amount); err != nil {
		return nil, err
	}

	var refundDescendants []*nom.AccountBlock
	if !sendBlock.Amount.IsZero() {
		refund := abi_common.NewContractSendBlock(
			ctx.address,
			sendBlock.Address,
			sendBlock.TokenStandard,
			sendBlock.Amount,
			nil,
		)
		refund.Version = ctx.Params().Config().AccountBlockVersion
		refund.ChainIdentifier = resolveChainID(ctx)
		refund.MomentumAcknowledged = targetMA

		refundActive, err := ctx.IsSporkActiveErr(abi_common.EmbeddedRefundSporkID(ctx, nil))
		if err != nil {
			return nil, vmerr.InternalError(err)
		}
		if refundActive && types.IsEmbeddedAddress(sendBlock.Address) {
			if err := vm.ApplyTransfer(ctx, refund); err != nil {
				return nil, err
			}
		} else {
			if err := vm.ApplySend(ctx, refund); err != nil {
				return nil, err
			}
		}
		refundDescendants = []*nom.AccountBlock{refund}
	}

	return vm.finalizeEmbedded(ctx, sendBlock, targetMA, refundDescendants, methodErr)
}

// finalizeEmbedded builds the canonical chained descendants (heights prev+1..prev+k,
// ChangesHash = ZeroHash) and parent ContractReceive (height prev+k+1, Data = be_u64(1)
// on success or be_u64(2) on rollback, ChangesHash = ctx.ChangesHash()) per spec/05 §4 #6.
func (vm *VM) finalizeEmbedded(
	ctx *AccountVmContext,
	sendBlock *nom.AccountBlock,
	targetMA types.HashHeight,
	descendants []*nom.AccountBlock,
	methodErr error,
) (*chain.AccountBlockTransaction, error) {
	prevHH, err := ctx.GetAccountStore().Identifier()
	if err != nil {
		return nil, vmerr.InternalError(err)
	}

	version := ctx.Params().Config().AccountBlockVersion
	chainID := resolveChainID(ctx)

	curPrevHash := prevHH.Hash
	curHeight := prevHH.Height
	for _, d := range descendants {
		curHeight++
		d.Version = version
		d.ChainIdentifier = chainID
		d.BlockType = nom.BlockTypeContractSend
		d.Address = ctx.address
		d.Height = curHeight
		d.PreviousHash = curPrevHash
		d.MomentumAcknowledged = targetMA
		d.FromBlockHash = types.ZeroHash
		d.DescendantBlocks = nil
		d.FusedPlasma = 0
		d.Difficulty = 0
		d.Nonce = nom.Nonce{}
		d.BasePlasma = 0
		d.TotalPlasma = 0
		d.ChangesHash = types.ZeroHash
		d.PublicKey = nil
		d.Signature = nil
		d.Hash = d.ComputeHash()
		curPrevHash = d.Hash
	}

	var statusBytes [8]byte
	if methodErr == nil {
		binary.BigEndian.PutUint64(statusBytes[:], 1)
	} else {
		binary.BigEndian.PutUint64(statusBytes[:], 2)
	}

	changes := ctx.Changes()
	changesHash := changes.PatchHash()

	parent := &nom.AccountBlock{
		Version:              version,
		ChainIdentifier:      chainID,
		BlockType:            nom.BlockTypeContractReceive,
		PreviousHash:         curPrevHash,
		Height:               curHeight + 1,
		MomentumAcknowledged: targetMA,
		Address:              ctx.address,
		FromBlockHash:        sendBlock.Hash,
		DescendantBlocks:     descendants,
		Data:                 statusBytes[:],
		BasePlasma:           0,
		TotalPlasma:          0,
		ChangesHash:          changesHash,
	}
	parent.Hash = parent.ComputeHash()

	return &chain.AccountBlockTransaction{
		Block:   parent,
		Changes: changes,
	}, nil
}

func isInternalReceiveErr(err error) bool {
	if err == nil {
		return false
	}
	return vmerr.IsInternalError(err) ||
		errors.Is(err, chain.ErrMomentumNotFound) ||
		errors.Is(err, chain.ErrMomentumPoolClosed) ||
		errors.Is(err, chain.ErrNilStore) ||
		errors.Is(err, storage.ErrClosed) ||
		errors.Is(err, abi.ErrInvalidVariableData) ||
		errors.Is(err, abi.ErrVariableNotFound)
}

func resolveChainID(ctx *AccountVmContext) uint64 {
	if ctx != nil {
		if f := ctx.FrontierMomentum(); f != nil && f.ChainIdentifier != 0 {
			return f.ChainIdentifier
		}
		if p := ctx.Params(); p != nil {
			return p.ChainIdentifier()
		}
	}
	return 1
}
