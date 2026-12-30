package supervisor

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/htlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// faultInjectKVReader wraps a storage.KVReader and injects errors into Get,
// NewIter open, iterator Error(), or iterator Close() when predicates match.
type faultInjectKVReader struct {
	storage.KVReader
	matchGet      func(key []byte) bool
	getErr        error
	matchIterOpen func(lower, upper []byte) bool
	iterOpenErr   error
	matchIterErr  func(lower, upper []byte) bool
	iterErr       error
	matchIterCls  func(lower, upper []byte) bool
	iterCloseErr  error
	// faultInjectKVReader can also return corrupt bytes for matching keys to
	// simulate on-disk corruption without tripping genesis index extractors.
	matchCorrupt func(key []byte) bool
	corruptBytes []byte
}

type bytesNopCloser struct{}

func (bytesNopCloser) Close() error { return nil }

func (r *faultInjectKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	if r.matchGet != nil && r.matchGet(key) {
		return nil, nil, r.getErr
	}
	if r.matchCorrupt != nil && r.matchCorrupt(key) {
		out := append([]byte(nil), r.corruptBytes...)
		return out, bytesNopCloser{}, nil
	}
	return r.KVReader.Get(key)
}

func (r *faultInjectKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if r.matchIterOpen != nil && r.matchIterOpen(lower, upper) {
		return nil, r.iterOpenErr
	}
	it, err := r.KVReader.NewIter(lower, upper)
	if err != nil {
		return nil, err
	}
	var errVal, closeErrVal error
	if r.matchIterErr != nil && r.matchIterErr(lower, upper) {
		errVal = r.iterErr
	}
	if r.matchIterCls != nil && r.matchIterCls(lower, upper) {
		closeErrVal = r.iterCloseErr
	}
	if errVal != nil || closeErrVal != nil || r.matchCorrupt != nil {
		return &faultInjectKVIterator{
			KVIterator:   it,
			errVal:       errVal,
			closeErr:     closeErrVal,
			matchCorrupt: r.matchCorrupt,
			corruptBytes: r.corruptBytes,
		}, nil
	}
	return it, nil
}

type faultInjectKVIterator struct {
	storage.KVIterator
	errVal       error
	closeErr     error
	matchCorrupt func(key []byte) bool
	corruptBytes []byte
}

func (it *faultInjectKVIterator) Value() []byte {
	if it.matchCorrupt != nil && it.KVIterator.Valid() && it.matchCorrupt(it.KVIterator.Key()) {
		return append([]byte(nil), it.corruptBytes...)
	}
	return it.KVIterator.Value()
}

func (it *faultInjectKVIterator) Error() error {
	if it.errVal != nil {
		return it.errVal
	}
	return it.KVIterator.Error()
}

func (it *faultInjectKVIterator) Close() error {
	baseErr := it.KVIterator.Close()
	if it.closeErr != nil {
		return it.closeErr
	}
	return baseErr
}

func TestAccountVmContextStorageWrapsInternalError(t *testing.T) {
	t.Parallel()

	ioErr := errors.New("injected pebble storage fault")
	iterOpenErr := errors.New("injected iterator open fault")
	iterScanErr := errors.New("injected iterator scan fault")
	iterCloseErr := errors.New("injected iterator close fault")

	mem := storage.NewMemEngine()
	defer func() { _ = mem.Close() }()

	// Nil receiver / nil accountStore fail closed as InternalError(chain.ErrNilStore).
	var nilCtx *AccountVmContext
	if _, err := nilCtx.GetStorage([]byte{0x01}); !vmerr.IsInternalError(err) || !errors.Is(err, chain.ErrNilStore) {
		t.Fatalf("nilCtx.GetStorage: got %v, want InternalError(ErrNilStore)", err)
	}
	if err := nilCtx.SetStorage([]byte{0x01}, []byte{0x02}); !vmerr.IsInternalError(err) || !errors.Is(err, chain.ErrNilStore) {
		t.Fatalf("nilCtx.SetStorage: got %v, want InternalError(ErrNilStore)", err)
	}
	if err := nilCtx.DeleteStorage([]byte{0x01}); !vmerr.IsInternalError(err) || !errors.Is(err, chain.ErrNilStore) {
		t.Fatalf("nilCtx.DeleteStorage: got %v, want InternalError(ErrNilStore)", err)
	}
	if _, err := nilCtx.NewStorageIter([]byte{0x01}); !vmerr.IsInternalError(err) || !errors.Is(err, chain.ErrNilStore) {
		t.Fatalf("nilCtx.NewStorageIter: got %v, want InternalError(ErrNilStore)", err)
	}

	// Read-only AccountStore -> SetStorage & DeleteStorage return InternalError(chain.ErrReadOnly).
	roCtx := &AccountVmContext{
		accountStore: chain.NewAccountStoreReader(types.TokenContract, mem, nil, nil),
	}
	if err := roCtx.SetStorage([]byte{0x01}, []byte{0x02}); !vmerr.IsInternalError(err) || !errors.Is(err, chain.ErrReadOnly) {
		t.Fatalf("roCtx.SetStorage: got %v, want InternalError(ErrReadOnly)", err)
	}
	if err := roCtx.DeleteStorage([]byte{0x01}); !vmerr.IsInternalError(err) || !errors.Is(err, chain.ErrReadOnly) {
		t.Fatalf("roCtx.DeleteStorage: got %v, want InternalError(ErrReadOnly)", err)
	}
	// Absent key still returns (nil, nil), NOT an internal error.
	if val, err := roCtx.GetStorage([]byte{0x01, 0x02}); err != nil || val != nil {
		t.Fatalf("roCtx.GetStorage(absent): got (%x, %v), want (nil, nil)", val, err)
	}

	// Faulted GetStorage, NewStorageIter open, it.Error(), it.Close().
	mkCtx := func(r storage.KVReader) *AccountVmContext {
		return NewAccountVmContext(AccountVmContextConfig{
			Address: types.TokenContract,
			Overlay: storage.NewFlatOverlay(r, nil, nil),
		})
	}

	ctxGet := mkCtx(&faultInjectKVReader{
		KVReader: mem,
		matchGet: func([]byte) bool { return true },
		getErr:   ioErr,
	})
	if _, err := ctxGet.GetStorage([]byte{0x01}); !vmerr.IsInternalError(err) || !errors.Is(err, ioErr) {
		t.Fatalf("GetStorage fault: got %v, want InternalError(%v)", err, ioErr)
	}

	ctxIterOpen := mkCtx(&faultInjectKVReader{
		KVReader:      mem,
		matchIterOpen: func(_, _ []byte) bool { return true },
		iterOpenErr:   iterOpenErr,
	})
	if _, err := ctxIterOpen.NewStorageIter([]byte{0x01}); !vmerr.IsInternalError(err) || !errors.Is(err, iterOpenErr) {
		t.Fatalf("NewStorageIter open fault: got %v, want InternalError(%v)", err, iterOpenErr)
	}

	ctxIterScan := mkCtx(&faultInjectKVReader{
		KVReader:     mem,
		matchIterErr: func(_, _ []byte) bool { return true },
		iterErr:      iterScanErr,
	})
	itScan, err := ctxIterScan.NewStorageIter([]byte{0x01})
	if err != nil {
		t.Fatalf("NewStorageIter(scan): %v", err)
	}
	for ok := itScan.First(); ok; ok = itScan.Next() {
	}
	if err := itScan.Error(); !vmerr.IsInternalError(err) || !errors.Is(err, iterScanErr) {
		t.Fatalf("it.Error() fault: got %v, want InternalError(%v)", err, iterScanErr)
	}
	_ = itScan.Close()

	ctxIterClose := mkCtx(&faultInjectKVReader{
		KVReader:     mem,
		matchIterCls: func(_, _ []byte) bool { return true },
		iterCloseErr: iterCloseErr,
	})
	itClose, err := ctxIterClose.NewStorageIter([]byte{0x01})
	if err != nil {
		t.Fatalf("NewStorageIter(close): %v", err)
	}
	if err := itClose.Close(); !vmerr.IsInternalError(err) || !errors.Is(err, iterCloseErr) {
		t.Fatalf("it.Close() fault: got %v, want InternalError(%v)", err, iterCloseErr)
	}
}

func TestEpochTickerFromContextWrapsStorageErrors(t *testing.T) {
	t.Parallel()

	if _, err := abi_common.EpochTickerFromContext(nil); !vmerr.IsInternalError(err) {
		t.Fatalf("EpochTickerFromContext(nil): got %v, want InternalError", err)
	}

	ioErr := errors.New("injected genesis height-1 read error")
	mem := storage.NewMemEngine()
	defer func() { _ = mem.Close() }()

	faultedMS := chain.NewMomentumStoreReader(&faultInjectKVReader{
		KVReader: mem,
		matchGet: func(key []byte) bool {
			return len(key) > 0 && key[0] == chain.PrefixEntryByHeight
		},
		getErr: ioErr,
	}, nil, nil, nil)

	// Unbound genesis timestamp forces fallback to ms.ByHeight(1).
	noGenParams := common.AlphanetParams().WithGenesis(0, [20]byte{})
	ctx := NewAccountVmContext(AccountVmContextConfig{
		Address:       types.StakeContract,
		Overlay:       storage.NewFlatOverlay(nil, nil, nil),
		MomentumStore: faultedMS,
		Params:        noGenParams,
	})
	if _, err := abi_common.EpochTickerFromContext(ctx); !vmerr.IsInternalError(err) || !errors.Is(err, ioErr) {
		t.Fatalf("EpochTickerFromContext(ByHeight fault): got %v, want InternalError(%v)", err, ioErr)
	}
}

// buildValidSwapRetrieveData constructs a valid secp256k1 recoverable signature
// and ABI payload for Swap.RetrieveAssets so ReceiveBlock reaches GetSwapEntry.
func buildValidSwapRetrieveData(t *testing.T, sender types.Address) (data []byte, keyIdHash types.Hash) {
	t.Helper()
	var priv [32]byte
	priv[31] = 7
	pub65, err := crypto.ScalarBaseMult(priv)
	if err != nil {
		t.Fatalf("ScalarBaseMult: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub65[:])
	const swapSigHeader = "Zenon secp256k1 signature:"
	body := "ZNN swap retrieve assets " + pubB64 + " " + sender.String()
	preimage := make([]byte, 0, 1+len(swapSigHeader)+1+len(body))
	preimage = append(preimage, byte(len(swapSigHeader)))
	preimage = append(preimage, swapSigHeader...)
	preimage = append(preimage, uint8(len(body)&0xff))
	preimage = append(preimage, body...)
	h1 := sha256.Sum256(preimage)
	digest := sha256.Sum256(h1[:])

	recSig, err := crypto.SignRecoverable(digest[:], priv[:])
	if err != nil {
		t.Fatalf("SignRecoverable: %v", err)
	}
	var btcSig [65]byte
	btcSig[0] = recSig[64] + 31
	copy(btcSig[1:], recSig[:64])
	sigB64 := base64.StdEncoding.EncodeToString(btcSig[:])

	keyIdHash, err = swap.CheckSwapSignature(swap.SwapCodeRetrieveAssets, sender, pubB64, sigB64)
	if err != nil {
		t.Fatalf("CheckSwapSignature: %v", err)
	}
	packed, err := swap.ABI().PackMethod("RetrieveAssets", pubB64, sigB64)
	if err != nil {
		t.Fatalf("PackMethod(RetrieveAssets): %v", err)
	}
	return packed, keyIdHash
}

// TestAll12ContractsStorageFaultsAndCorruptDecodeAbortReceive verifies issue #187:
// across ALL 12 embedded contracts, arbitrary storage I/O faults (GetStorage,
// NewStorageIter open, iterator Error(), iterator Close(), cross-contract
// MomentumStore reads) AND corrupt on-chain storage decode failures abort
// GenerateEmbeddedReceive with tx == nil and vmerr.IsInternalError(fatalErr) == true
// (never emitting a status-2 refund block), while legitimate contract errors
// (ErrDataNonExistent, ErrUnpackError, ErrForbiddenParam) still roll back to status 2.
func TestAll12ContractsStorageFaultsAndCorruptDecodeAbortReceive(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	ioErr := errors.New("injected arbitrary pebble I/O fault")
	corruptVal := []byte{0xde, 0xad, 0xbe, 0xef}

	sporkOwner := newKP(0x90)
	alice := newKP(0x91)
	prodKP := newKP(0x92)
	rewAddr := newKP(0x93).addr

	baseParams := common.AlphanetParams().WithGenesis(int64(t0), [20]byte(sporkOwner.addr))
	params, err := baseParams.With(func(c *common.ProtocolParamsConfig) {
		c.UpdateMinMomentumHeightDiff = 1
	})
	if err != nil {
		t.Fatalf("params.With: %v", err)
	}

	targetID := types.NewHash([]byte("issue-187-target-id"))
	customZTS := types.ZenonTokenStandard{0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b}
	swapData, swapKeyIDHash := buildValidSwapRetrieveData(t, alice.addr)

	// Prepare ABI payloads for all 12 contracts.
	accelVoteByNameData, _ := accelerator.ABI().PackMethod("VoteByName", targetID, "AlphaPillar", uint8(accelerator.VoteYes))
	accelVoteByProdData, _ := accelerator.ABI().PackMethod("VoteByProdAddress", targetID, uint8(accelerator.VoteYes))
	accelUpdateData := abi_common.PackUpdate()
	bridgeRedeemData, _ := bridge.ABI().PackMethod("Redeem", targetID, uint32(0))
	htlcReclaimData, _ := htlc.ABI().PackMethod("Reclaim", targetID)
	liqStakeData, _ := liquidity.ABI().PackMethod("LiquidityStake", int64(30*86400))
	liqUpdateData := abi_common.PackUpdate()
	pillarRegData, _ := pillar.ABI().PackMethod("Register", "NewPillar", prodKP.addr, rewAddr, uint8(10), uint8(10))
	pillarDelData, _ := pillar.ABI().PackMethod("Delegate", "AlphaPillar")
	plasmaFuseData, _ := plasma.ABI().PackMethod("Fuse", alice.addr)
	plasmaCancelData, _ := plasma.ABI().PackMethod("CancelFuse", targetID)
	ptlcReclaimData, _ := ptlc.ABI().PackMethod("Reclaim", targetID)
	sentinelRevokeData, _ := sentinel.ABI().PackMethod("Revoke")
	sentinelUpdateData := abi_common.PackUpdate()
	sporkActivateData, _ := spork.ABI().PackMethod("ActivateSpork", targetID)
	stakeCancelData, _ := stake.ABI().PackMethod("Cancel", targetID)
	stakeUpdateData := abi_common.PackUpdate()
	tokenMintData, _ := token.ABI().PackMethod("Mint", customZTS, common.FromUint64(10), alice.addr)
	tokenUpdateData, _ := token.ABI().PackMethod("UpdateToken", customZTS, alice.addr, true, true)
	tokenBurnData := abi_common.PackTokenBurn()

	// Seed a fresh chain with all 5 sporks active at height 1 and commit one send block.
	setupCase := func(
		t *testing.T,
		sender testKP,
		contract types.Address,
		zts types.ZenonTokenStandard,
		amount common.Uint256,
		data []byte,
		momTs uint64,
		seed func(tb testing.TB, ms *chain.MomentumStore),
	) (*supHarness, *nom.Momentum, *nom.AccountBlock) {
		t.Helper()
		h := newSupHarness(t, params)
		h.commitGenesis(func(ms *chain.MomentumStore) {
			seedSpork(t, ms, types.AcceleratorSpork, "AcceleratorSpork", true, 1)
			seedSpork(t, ms, types.HtlcSpork, "HtlcSpork", true, 1)
			seedSpork(t, ms, types.BridgeAndLiquiditySpork, "BridgeAndLiquiditySpork", true, 1)
			seedSpork(t, ms, types.PtlcSpork, "PtlcSpork", true, 1)
			seedSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 1)
			if seed != nil {
				seed(t, ms)
			}
		})
		send := &nom.AccountBlock{
			Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
			Address: sender.addr, ToAddress: contract, Height: 1,
			TokenStandard: zts, Amount: amount, Data: data,
		}
		signAB(send, sender)
		m2 := h.commitCustomMomentum(momTs, 1, 0, 0, func(ms *chain.MomentumStore) {
			ovTmp := storage.NewFlatOverlay(nil, nil, nil)
			asTmp := chain.NewAccountStoreOverlay(send.Address, ovTmp)
			if err := asTmp.SetFrontier(send); err != nil {
				t.Fatalf("SetFrontier: %v", err)
			}
			if err := ms.ApplyAccountBlockCommit(send, ovTmp.Changes(), 2); err != nil {
				t.Fatalf("ApplyAccountBlockCommit: %v", err)
			}
		})
		return h, m2, send
	}

	assertInternalAbort := func(
		t *testing.T,
		label string,
		h *supHarness,
		m2 *nom.Momentum,
		contract types.Address,
		send *nom.AccountBlock,
		acctFault *faultInjectKVReader,
		momFault *faultInjectKVReader,
		wantCause error,
	) {
		t.Helper()
		vm := NewVM(NewFullRegistry(params))
		view := h.nomStore.AcquireView()
		defer view.Release()

		var msReader storage.KVReader = view
		if momFault != nil {
			momFault.KVReader = view
			msReader = momFault
		}
		ms := chain.NewMomentumStoreReader(msReader, nil, nil, nil)

		baseAcct := ms.GetAccountStore(contract).KVReader()
		var acctReader storage.KVReader = baseAcct
		if acctFault != nil {
			acctFault.KVReader = baseAcct
			acctReader = acctFault
		}
		ov := storage.NewFlatOverlay(acctReader, nil, nil)
		ctx := NewAccountVmContext(AccountVmContextConfig{
			Address:          contract,
			Overlay:          ov,
			MomentumStore:    ms,
			FrontierMomentum: m2,
			Params:           params,
		})
		tx, rbCause, fatalErr := vm.GenerateEmbeddedReceive(ctx, send.Hash, m2.Identifier())
		if tx != nil {
			t.Fatalf("%s: emitted receive block on fault (data=%x rbCause=%v), want nil tx", label, tx.Block.Data, rbCause)
		}
		if fatalErr == nil || !vmerr.IsInternalError(fatalErr) {
			t.Fatalf("%s: fatalErr = %v, want vmerr.InternalError", label, fatalErr)
		}
		if vmerr.IsValidationError(fatalErr) {
			t.Fatalf("%s: IsValidationError(fatalErr) = true, want false", label)
		}
		if wantCause != nil && !errors.Is(fatalErr, wantCause) {
			t.Fatalf("%s: fatalErr = %v, want wrapped cause %v", label, fatalErr, wantCause)
		}
	}

	matchContractPrefix := func(prefix byte) func(key []byte) bool {
		return func(key []byte) bool {
			return len(key) >= 2 && key[0] == chain.PrefixAccountContractStorage && key[1] == prefix
		}
	}
	matchIterPrefix := func(prefix byte) func(lower, upper []byte) bool {
		return func(lower, _ []byte) bool {
			return len(lower) >= 2 && lower[0] == chain.PrefixAccountContractStorage && lower[1] == prefix
		}
	}
	matchCrossAccountStorage := func(addr types.Address, prefix byte) func(key []byte) bool {
		want := chain.AccountStorePrefix(addr)
		return func(key []byte) bool {
			return len(key) >= len(want)+2 &&
				string(key[:len(want)]) == string(want[:]) &&
				key[len(want)] == chain.PrefixAccountContractStorage &&
				key[len(want)+1] == prefix
		}
	}
	matchCrossAccountIter := func(addr types.Address, prefix byte) func(lower, upper []byte) bool {
		want := chain.AccountStorePrefix(addr)
		return func(lower, _ []byte) bool {
			return len(lower) >= len(want)+2 &&
				string(lower[:len(want)]) == string(want[:]) &&
				lower[len(want)] == chain.PrefixAccountContractStorage &&
				lower[len(want)+1] == prefix
		}
	}

	seedActivePillar := func(tb testing.TB, ms *chain.MomentumStore, name string) {
		tb.Helper()
		rawPI, err := pillar.ABI().PackVariable("pillarInfo",
			name, prodKP.addr, rewAddr, alice.addr,
			common.FromUint64(15000_00000000), int64(t0), int64(0),
			uint8(0), uint8(0), pillar.PillarTypeNormal)
		if err != nil {
			tb.Fatalf("PackVariable(pillarInfo): %v", err)
		}
		k := pillar.PillarInfoKey(name)
		if err := ms.GetAccountStore(types.PillarContract).SetStorage(k[:], rawPI); err != nil {
			tb.Fatalf("SetStorage(pillarInfo): %v", err)
		}
	}
	seedAccelVotingProject := func(tb testing.TB, ms *chain.MomentumStore) {
		tb.Helper()
		rawProj, err := accelerator.ABI().PackVariable("project",
			targetID, alice.addr, "Proj", "Desc", "https://example.com",
			common.FromUint64(100), common.FromUint64(100),
			int64(t0), int64(t0), uint8(accelerator.StatusVoting), []types.Hash{})
		if err != nil {
			tb.Fatalf("PackVariable(project): %v", err)
		}
		pk := accelerator.ProjectKey(targetID)
		_ = ms.GetAccountStore(types.AcceleratorContract).SetStorage(pk[:], rawProj)
		vhRaw, _ := abi_common.CommonABI().PackVariable("votableHash", true)
		vk := abi_common.VotableHashKey(targetID)
		_ = ms.GetAccountStore(types.AcceleratorContract).SetStorage(vk[:], vhRaw)
	}

	seedBridgeInfo := func(tb testing.TB, ms *chain.MomentumStore, halted bool, withSecurity bool) {
		tb.Helper()
		rawBI, err := bridge.ABI().PackVariable("bridgeInfo",
			alice.addr, "0xpub", "0xpub", true, halted, uint64(0), uint64(0), uint64(0), "{}")
		if err != nil {
			tb.Fatalf("PackVariable(bridgeInfo): %v", err)
		}
		k := bridge.BridgeInfoKey()
		if err := ms.GetAccountStore(types.BridgeContract).SetStorage(k[:], rawBI); err != nil {
			tb.Fatalf("SetStorage(bridgeInfo): %v", err)
		}
		if withSecurity {
			guardians := []types.Address{
				newKP(0xa1).addr, newKP(0xa2).addr, newKP(0xa3).addr, newKP(0xa4).addr, newKP(0xa5).addr,
			}
			rawSI, err := abi_common.CommonABI().PackVariable("securityInfo",
				guardians, []types.Address{}, uint64(17280), uint64(8640))
			if err != nil {
				tb.Fatalf("PackVariable(securityInfo): %v", err)
			}
			sk := abi_common.SecurityInfoKey()
			if err := ms.GetAccountStore(types.BridgeContract).SetStorage(sk[:], rawSI); err != nil {
				tb.Fatalf("SetStorage(securityInfo): %v", err)
			}
			rawOI, err := bridge.ABI().PackVariable("orchestratorInfo",
				uint64(10), uint32(10), uint32(10), uint32(10), uint32(10))
			if err != nil {
				tb.Fatalf("PackVariable(orchestratorInfo): %v", err)
			}
			ok := bridge.OrchestratorInfoKey()
			if err := ms.GetAccountStore(types.BridgeContract).SetStorage(ok[:], rawOI); err != nil {
				tb.Fatalf("SetStorage(orchestratorInfo): %v", err)
			}
		}
	}

	// -------------------------------------------------------------------------
	// 1. Storage GetStorage I/O faults across ALL 12 contracts
	// -------------------------------------------------------------------------
	type getIOCase struct {
		name     string
		sender   testKP
		contract types.Address
		zts      types.ZenonTokenStandard
		amount   common.Uint256
		data     []byte
		prefix   byte
		seed     func(tb testing.TB, ms *chain.MomentumStore)
	}
	getIOCases := []getIOCase{
		{
			name: "Accelerator.VoteByName/GetVotableHash", sender: alice, contract: types.AcceleratorContract,
			zts: types.ZnnTokenStandard, data: accelVoteByNameData, prefix: abi_common.PrefixVotableHash,
			seed: func(tb testing.TB, ms *chain.MomentumStore) { seedActivePillar(tb, ms, "AlphaPillar") },
		},
		{
			name: "Bridge.Redeem/GetBridgeInfo", sender: alice, contract: types.BridgeContract,
			zts: types.ZnnTokenStandard, data: bridgeRedeemData, prefix: bridge.PrefixBridgeInfo,
		},
		{
			name: "Bridge.Redeem/CheckSecurityInitialized", sender: alice, contract: types.BridgeContract,
			zts: types.ZnnTokenStandard, data: bridgeRedeemData, prefix: abi_common.PrefixSecurityInfo,
			seed: func(tb testing.TB, ms *chain.MomentumStore) { seedBridgeInfo(tb, ms, false, false) },
		},
		{
			name: "Bridge.Redeem/GetUnwrapRequest", sender: alice, contract: types.BridgeContract,
			zts: types.ZnnTokenStandard, data: bridgeRedeemData, prefix: bridge.PrefixUnwrapRequest,
			seed: func(tb testing.TB, ms *chain.MomentumStore) { seedBridgeInfo(tb, ms, false, true) },
		},
		{
			name: "HTLC.Reclaim/GetHtlcInfo", sender: alice, contract: types.HtlcContract,
			zts: types.ZnnTokenStandard, data: htlcReclaimData, prefix: htlc.PrefixHtlcInfo,
		},
		{
			name: "Liquidity.LiquidityStake/GetLiquidityInfo", sender: alice, contract: types.LiquidityContract,
			zts: customZTS, amount: common.FromUint64(100), data: liqStakeData, prefix: liquidity.PrefixLiquidityInfo,
		},
		{
			name: "Pillar.Delegate/GetPillarInfo", sender: alice, contract: types.PillarContract,
			zts: types.ZnnTokenStandard, data: pillarDelData, prefix: pillar.PrefixPillarInfo,
		},
		{
			name: "Plasma.Fuse/GetFusedAmount", sender: alice, contract: types.PlasmaContract,
			zts: types.QsrTokenStandard, amount: params.Config().FuseMinAmount, data: plasmaFuseData, prefix: plasma.PrefixFusedAmount,
		},
		{
			name: "Plasma.CancelFuse/GetFusionInfo", sender: alice, contract: types.PlasmaContract,
			zts: types.ZnnTokenStandard, data: plasmaCancelData, prefix: plasma.PrefixFusionInfo,
		},
		{
			name: "PTLC.Reclaim/GetPtlcInfo", sender: alice, contract: types.PtlcContract,
			zts: types.ZnnTokenStandard, data: ptlcReclaimData, prefix: ptlc.PrefixPtlcInfo,
		},
		{
			name: "Sentinel.Revoke/GetSentinelInfo", sender: alice, contract: types.SentinelContract,
			zts: types.ZnnTokenStandard, data: sentinelRevokeData, prefix: sentinel.PrefixSentinelInfo,
		},
		{
			name: "Spork.ActivateSpork/GetSporkInfo", sender: sporkOwner, contract: types.SporkContract,
			zts: types.ZnnTokenStandard, data: sporkActivateData, prefix: spork.PrefixSporkInfo,
		},
		{
			name: "Stake.Cancel/GetStakeInfo", sender: alice, contract: types.StakeContract,
			zts: types.ZnnTokenStandard, data: stakeCancelData, prefix: stake.PrefixStakeInfo,
		},
		{
			name: "Swap.RetrieveAssets/GetSwapEntry", sender: alice, contract: types.SwapContract,
			zts: types.ZnnTokenStandard, data: swapData, prefix: swapKeyIDHash[0],
		},
		{
			name: "Token.Mint/GetTokenInfo", sender: alice, contract: types.TokenContract,
			zts: types.ZnnTokenStandard, data: tokenMintData, prefix: token.PrefixTokenInfo,
		},
		{
			name: "Token.Burn/GetTokenInfo", sender: alice, contract: types.TokenContract,
			zts: customZTS, amount: common.FromUint64(5), data: tokenBurnData, prefix: token.PrefixTokenInfo,
		},
		{
			name: "Token.UpdateToken/GetTokenInfo", sender: alice, contract: types.TokenContract,
			zts: types.ZnnTokenStandard, data: tokenUpdateData, prefix: token.PrefixTokenInfo,
		},
	}

	for _, tc := range getIOCases {
		t.Run("GetIO/"+tc.name, func(t *testing.T) {
			t.Parallel()
			h, m2, send := setupCase(t, tc.sender, tc.contract, tc.zts, tc.amount, tc.data, t0+20, tc.seed)
			assertInternalAbort(t, tc.name, h, m2, tc.contract, send, &faultInjectKVReader{
				matchGet: matchContractPrefix(tc.prefix),
				getErr:   ioErr,
			}, nil, ioErr)
		})
	}

	// -------------------------------------------------------------------------
	// 2. Iterator open, Error(), and Close() faults across scanning contracts
	// -------------------------------------------------------------------------
	type iterIOCase struct {
		name     string
		sender   testKP
		contract types.Address
		zts      types.ZenonTokenStandard
		amount   common.Uint256
		data     []byte
		momTs    uint64
		prefix   byte
		seed     func(tb testing.TB, ms *chain.MomentumStore)
	}
	epochDueTs := t0 + 86400 + 3600 + 10
	iterIOCases := []iterIOCase{
		{
			name: "Pillar.Register/GetPillarQsrCost", sender: alice, contract: types.PillarContract,
			zts: types.ZnnTokenStandard, amount: params.Config().PillarRegisterZnnAmount,
			data: pillarRegData, momTs: t0 + 20, prefix: pillar.PrefixPillarInfo,
		},
		{
			name: "Accelerator.Update/ListProjects", sender: alice, contract: types.AcceleratorContract,
			zts: types.ZnnTokenStandard, data: accelUpdateData, momTs: t0 + 20, prefix: accelerator.PrefixProject,
		},
		{
			name: "Accelerator.Update/CheckVotes", sender: alice, contract: types.AcceleratorContract,
			zts: types.ZnnTokenStandard, data: accelUpdateData, momTs: t0 + 20, prefix: abi_common.PrefixPillarVote,
			seed: func(tb testing.TB, ms *chain.MomentumStore) {
				seedActivePillar(tb, ms, "AlphaPillar")
				seedAccelVotingProject(tb, ms)
			},
		},
		{
			name: "Liquidity.Update/ListLiquidityStakeEntries", sender: alice, contract: types.LiquidityContract,
			zts: types.ZnnTokenStandard, data: liqUpdateData, momTs: epochDueTs, prefix: liquidity.PrefixLiquidityStakeEntry,
		},
		{
			name: "Sentinel.Update/ListSentinels", sender: alice, contract: types.SentinelContract,
			zts: types.ZnnTokenStandard, data: sentinelUpdateData, momTs: epochDueTs, prefix: sentinel.PrefixSentinelInfo,
		},
		{
			name: "Stake.Update/ListStakeEntries", sender: alice, contract: types.StakeContract,
			zts: types.ZnnTokenStandard, data: stakeUpdateData, momTs: epochDueTs, prefix: stake.PrefixStakeInfo,
		},
	}

	for _, tc := range iterIOCases {
		for _, mode := range []string{"open", "error", "close"} {
			t.Run("IterIO/"+tc.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				h, m2, send := setupCase(t, tc.sender, tc.contract, tc.zts, tc.amount, tc.data, tc.momTs, tc.seed)
				fault := &faultInjectKVReader{}
				switch mode {
				case "open":
					fault.matchIterOpen = matchIterPrefix(tc.prefix)
					fault.iterOpenErr = ioErr
				case "error":
					fault.matchIterErr = matchIterPrefix(tc.prefix)
					fault.iterErr = ioErr
				case "close":
					fault.matchIterCls = matchIterPrefix(tc.prefix)
					fault.iterCloseErr = ioErr
				}
				assertInternalAbort(t, tc.name+"/"+mode, h, m2, tc.contract, send, fault, nil, ioErr)
			})
		}
	}

	// -------------------------------------------------------------------------
	// 3. Cross-contract MomentumStore reads (Accelerator -> PillarContract)
	// -------------------------------------------------------------------------
	t.Run("CrossContract/Accelerator.VoteByName/PillarGetIO", func(t *testing.T) {
		t.Parallel()
		h, m2, send := setupCase(t, alice, types.AcceleratorContract, types.ZnnTokenStandard, common.ZeroUint256(), accelVoteByNameData, t0+20, seedAccelVotingProject)
		assertInternalAbort(t, "Accel.VoteByName/PillarGetIO", h, m2, types.AcceleratorContract, send, nil, &faultInjectKVReader{
			matchGet: matchCrossAccountStorage(types.PillarContract, pillar.PrefixPillarInfo),
			getErr:   ioErr,
		}, ioErr)
	})
	for _, mode := range []string{"open", "error", "close"} {
		t.Run("CrossContract/Accelerator.VoteByProdAddress/PillarIter/"+mode, func(t *testing.T) {
			t.Parallel()
			h, m2, send := setupCase(t, prodKP, types.AcceleratorContract, types.ZnnTokenStandard, common.ZeroUint256(), accelVoteByProdData, t0+20, seedAccelVotingProject)
			fault := &faultInjectKVReader{}
			switch mode {
			case "open":
				fault.matchIterOpen = matchCrossAccountIter(types.PillarContract, pillar.PrefixPillarInfo)
				fault.iterOpenErr = ioErr
			case "error":
				fault.matchIterErr = matchCrossAccountIter(types.PillarContract, pillar.PrefixPillarInfo)
				fault.iterErr = ioErr
			case "close":
				fault.matchIterCls = matchCrossAccountIter(types.PillarContract, pillar.PrefixPillarInfo)
				fault.iterCloseErr = ioErr
			}
			assertInternalAbort(t, "Accel.VoteByProd/PillarIter/"+mode, h, m2, types.AcceleratorContract, send, nil, fault, ioErr)
		})
	}

	// -------------------------------------------------------------------------
	// 4. Corrupt on-chain storage decode (UnpackVariable) across ALL 12 contracts
	// -------------------------------------------------------------------------
	type corruptCase struct {
		name      string
		sender    testKP
		contract  types.Address
		zts       types.ZenonTokenStandard
		amount    common.Uint256
		data      []byte
		momTs     uint64
		seed      func(tb testing.TB, ms *chain.MomentumStore)
		acctFault *faultInjectKVReader
		momFault  *faultInjectKVReader
	}
	corruptCases := []corruptCase{
		{
			name: "Accelerator.VoteByName/CorruptPillarInfo", sender: alice, contract: types.AcceleratorContract,
			zts: types.ZnnTokenStandard, data: accelVoteByNameData, momTs: t0 + 20,
			seed: func(tb testing.TB, ms *chain.MomentumStore) {
				seedAccelVotingProject(tb, ms)
				seedActivePillar(tb, ms, "AlphaPillar")
			},
			momFault: &faultInjectKVReader{
				matchCorrupt: matchCrossAccountStorage(types.PillarContract, pillar.PrefixPillarInfo),
				corruptBytes: corruptVal,
			},
		},
		{
			name: "Accelerator.Update/CorruptPillarVote", sender: alice, contract: types.AcceleratorContract,
			zts: types.ZnnTokenStandard, data: accelUpdateData, momTs: t0 + 20,
			seed: func(tb testing.TB, ms *chain.MomentumStore) {
				seedActivePillar(tb, ms, "AlphaPillar")
				seedAccelVotingProject(tb, ms)
				vk := abi_common.PillarVoteKey(targetID, "AlphaPillar")
				_ = ms.GetAccountStore(types.AcceleratorContract).SetStorage(vk[:], corruptVal)
			},
		},
		{
			name: "Bridge.Redeem/CorruptUnwrapRequest", sender: alice, contract: types.BridgeContract,
			zts: types.ZnnTokenStandard, data: bridgeRedeemData, momTs: t0 + 20,
			seed: func(tb testing.TB, ms *chain.MomentumStore) {
				seedBridgeInfo(tb, ms, false, true)
				k := bridge.UnwrapRequestKey(targetID, 0)
				_ = ms.GetAccountStore(types.BridgeContract).SetStorage(k[:], corruptVal)
			},
		},
		{
			name: "HTLC.Reclaim/CorruptHtlcInfo", sender: alice, contract: types.HtlcContract,
			zts: types.ZnnTokenStandard, data: htlcReclaimData, momTs: t0 + 20,
			seed: func(_ testing.TB, ms *chain.MomentumStore) {
				k := htlc.HtlcInfoKey(targetID)
				_ = ms.GetAccountStore(types.HtlcContract).SetStorage(k[:], corruptVal)
			},
		},
		{
			name: "Liquidity.LiquidityStake/CorruptLiquidityInfo", sender: alice, contract: types.LiquidityContract,
			zts: customZTS, amount: common.FromUint64(100), data: liqStakeData, momTs: t0 + 20,
			seed: func(_ testing.TB, ms *chain.MomentumStore) {
				k := liquidity.LiquidityInfoKey()
				_ = ms.GetAccountStore(types.LiquidityContract).SetStorage(k[:], corruptVal)
			},
		},
		{
			name: "Pillar.Register/CorruptPillarInfoScan", sender: alice, contract: types.PillarContract,
			zts: types.ZnnTokenStandard, amount: params.Config().PillarRegisterZnnAmount,
			data: pillarRegData, momTs: t0 + 20,
			seed: func(tb testing.TB, ms *chain.MomentumStore) {
				seedActivePillar(tb, ms, "AlphaPillar")
			},
			acctFault: &faultInjectKVReader{
				matchCorrupt: matchContractPrefix(pillar.PrefixPillarInfo),
				corruptBytes: corruptVal,
			},
		},
		{
			name: "Plasma.Fuse/CorruptFusedAmount", sender: alice, contract: types.PlasmaContract,
			zts: types.QsrTokenStandard, amount: params.Config().FuseMinAmount, data: plasmaFuseData, momTs: t0 + 20,
			acctFault: &faultInjectKVReader{
				matchCorrupt: matchContractPrefix(plasma.PrefixFusedAmount),
				corruptBytes: corruptVal,
			},
		},
		{
			name: "PTLC.Reclaim/CorruptPtlcInfo", sender: alice, contract: types.PtlcContract,
			zts: types.ZnnTokenStandard, data: ptlcReclaimData, momTs: t0 + 20,
			seed: func(_ testing.TB, ms *chain.MomentumStore) {
				k := ptlc.PtlcInfoKey(targetID)
				_ = ms.GetAccountStore(types.PtlcContract).SetStorage(k[:], corruptVal)
			},
		},
		{
			name: "Sentinel.Revoke/CorruptSentinelInfo", sender: alice, contract: types.SentinelContract,
			zts: types.ZnnTokenStandard, data: sentinelRevokeData, momTs: t0 + 20,
			seed: func(_ testing.TB, ms *chain.MomentumStore) {
				k := sentinel.SentinelInfoKey(alice.addr)
				_ = ms.GetAccountStore(types.SentinelContract).SetStorage(k[:], corruptVal)
			},
		},
		{
			name: "Spork.ActivateSpork/CorruptSporkInfo", sender: sporkOwner, contract: types.SporkContract,
			zts: types.ZnnTokenStandard, data: sporkActivateData, momTs: t0 + 20,
			acctFault: &faultInjectKVReader{
				matchCorrupt: matchContractPrefix(spork.PrefixSporkInfo),
				corruptBytes: corruptVal,
			},
		},
		{
			name: "Stake.Cancel/CorruptStakeInfo", sender: alice, contract: types.StakeContract,
			zts: types.ZnnTokenStandard, data: stakeCancelData, momTs: t0 + 20,
			seed: func(_ testing.TB, ms *chain.MomentumStore) {
				k := stake.StakeInfoKey(alice.addr, targetID)
				_ = ms.GetAccountStore(types.StakeContract).SetStorage(k[:], corruptVal)
			},
		},
		{
			name: "Swap.RetrieveAssets/CorruptSwapEntry", sender: alice, contract: types.SwapContract,
			zts: types.ZnnTokenStandard, data: swapData, momTs: t0 + 20,
			seed: func(_ testing.TB, ms *chain.MomentumStore) {
				k := swap.SwapEntryKey(swapKeyIDHash)
				_ = ms.GetAccountStore(types.SwapContract).SetStorage(k[:], corruptVal)
			},
		},
		{
			name: "Token.Mint/CorruptTokenInfo", sender: alice, contract: types.TokenContract,
			zts: types.ZnnTokenStandard, data: tokenMintData, momTs: t0 + 20,
			seed: func(_ testing.TB, ms *chain.MomentumStore) {
				k := token.TokenInfoKey(customZTS)
				_ = ms.GetAccountStore(types.TokenContract).SetStorage(k[:], corruptVal)
			},
		},
	}

	for _, tc := range corruptCases {
		t.Run("CorruptDecode/"+tc.name, func(t *testing.T) {
			t.Parallel()
			h, m2, send := setupCase(t, tc.sender, tc.contract, tc.zts, tc.amount, tc.data, tc.momTs, tc.seed)
			var af, mf *faultInjectKVReader
			if tc.acctFault != nil {
				cp := *tc.acctFault
				af = &cp
			}
			if tc.momFault != nil {
				cp := *tc.momFault
				mf = &cp
			}
			assertInternalAbort(t, tc.name, h, m2, tc.contract, send, af, mf, abi.ErrInvalidVariableData)
		})
	}

	// -------------------------------------------------------------------------
	// 5. Control: legitimate contract errors STILL roll back to status-2
	// -------------------------------------------------------------------------
	type rollbackCase struct {
		name      string
		sender    testKP
		contract  types.Address
		zts       types.ZenonTokenStandard
		amount    common.Uint256
		data      []byte
		seed      func(tb testing.TB, ms *chain.MomentumStore)
		wantCause error
	}
	badUnpackData := append([]byte(nil), token.SelectorMint[:]...)
	badUnpackData = append(badUnpackData, 0x01, 0x02) // valid selector, truncated method args -> ErrUnpackError
	rollbackCases := []rollbackCase{
		{"Token.Mint/Missing", alice, types.TokenContract, types.ZnnTokenStandard, common.ZeroUint256(), tokenMintData, nil, vmerr.ErrDataNonExistent},
		{"Token.Mint/BadCalldata", alice, types.TokenContract, types.ZnnTokenStandard, common.ZeroUint256(), badUnpackData, nil, vmerr.ErrUnpackError},
		{"Plasma.CancelFuse/Missing", alice, types.PlasmaContract, types.ZnnTokenStandard, common.ZeroUint256(), plasmaCancelData, nil, vmerr.ErrDataNonExistent},
		{"HTLC.Reclaim/Missing", alice, types.HtlcContract, types.ZnnTokenStandard, common.ZeroUint256(), htlcReclaimData, nil, vmerr.ErrDataNonExistent},
		{"PTLC.Reclaim/Missing", alice, types.PtlcContract, types.ZnnTokenStandard, common.ZeroUint256(), ptlcReclaimData, nil, vmerr.ErrDataNonExistent},
		{"Stake.Cancel/Missing", alice, types.StakeContract, types.ZnnTokenStandard, common.ZeroUint256(), stakeCancelData, nil, vmerr.ErrDataNonExistent},
		{"Sentinel.Revoke/Missing", alice, types.SentinelContract, types.ZnnTokenStandard, common.ZeroUint256(), sentinelRevokeData, nil, vmerr.ErrDataNonExistent},
		{"Spork.ActivateSpork/Missing", sporkOwner, types.SporkContract, types.ZnnTokenStandard, common.ZeroUint256(), sporkActivateData, nil, vmerr.ErrDataNonExistent},
		{"Bridge.Redeem/Missing", alice, types.BridgeContract, types.ZnnTokenStandard, common.ZeroUint256(), bridgeRedeemData, func(tb testing.TB, ms *chain.MomentumStore) { seedBridgeInfo(tb, ms, false, true) }, vmerr.ErrDataNonExistent},
		{"Accelerator.VoteByName/AbsentPillar", alice, types.AcceleratorContract, types.ZnnTokenStandard, common.ZeroUint256(), accelVoteByNameData, seedAccelVotingProject, vmerr.ErrForbiddenParam},
	}

	for _, tc := range rollbackCases {
		t.Run("RollbackControl/"+tc.name, func(t *testing.T) {
			t.Parallel()
			h, m2, send := setupCase(t, tc.sender, tc.contract, tc.zts, tc.amount, tc.data, t0+20, tc.seed)
			vm := NewVM(NewFullRegistry(params))
			view := h.nomStore.AcquireView()
			defer view.Release()
			ms := chain.NewMomentumStoreReader(view, nil, nil, nil)
			ov := storage.NewFlatOverlay(ms.GetAccountStore(tc.contract).KVReader(), nil, nil)
			ctx := NewAccountVmContext(AccountVmContextConfig{
				Address:          tc.contract,
				Overlay:          ov,
				MomentumStore:    ms,
				FrontierMomentum: m2,
				Params:           params,
			})
			tx, rbCause, fatalErr := vm.GenerateEmbeddedReceive(ctx, send.Hash, m2.Identifier())
			if fatalErr != nil || tx == nil {
				t.Fatalf("%s: got tx=%v rbCause=%v fatalErr=%v, want clean status-2 rollback", tc.name, tx, rbCause, fatalErr)
			}
			if got := binary.BigEndian.Uint64(tx.Block.Data); got != 2 {
				t.Fatalf("%s: status = %d, want 2", tc.name, got)
			}
			if !errors.Is(rbCause, tc.wantCause) {
				t.Fatalf("%s: rbCause = %v, want %v", tc.name, rbCause, tc.wantCause)
			}
		})
	}
}

func TestAcceleratorNilMomentumStoreFailsClosed(t *testing.T) {
	t.Parallel()
	params := common.AlphanetParams()
	c := accelerator.NewContract(params, true)
	voteByName, _ := c.GetMethod(accelerator.SelectorVoteByName)
	voteByProd, _ := c.GetMethod(accelerator.SelectorVoteByProdAddress)

	alice := newKP(0x95).addr
	id := types.NewHash([]byte("nil-ms-vote"))
	dName, _ := accelerator.ABI().PackMethod("VoteByName", id, "Alpha", uint8(accelerator.VoteYes))
	dProd, _ := accelerator.ABI().PackMethod("VoteByProdAddress", id, uint8(accelerator.VoteYes))

	// Construct an AccountVmContext with nil MomentumStore and a seeded votableHash
	// so VoteByName and VoteByProdAddress both reach the MomentumStore pillar lookup.
	ctx := NewAccountVmContext(AccountVmContextConfig{
		Address:          types.AcceleratorContract,
		Overlay:          storage.NewFlatOverlay(nil, nil, nil),
		FrontierMomentum: &nom.Momentum{ChainIdentifier: 1, Height: 10, TimestampUnix: 1_700_000_000},
		Params:           params,
	})
	if err := abi_common.SaveVotableHash(ctx, id); err != nil {
		t.Fatalf("SaveVotableHash: %v", err)
	}
	blkName := &nom.AccountBlock{Address: alice, ToAddress: types.AcceleratorContract, TokenStandard: types.ZnnTokenStandard, Data: dName}
	if _, err := voteByName.ReceiveBlock(ctx, blkName); !vmerr.IsInternalError(err) {
		t.Fatalf("VoteByName(nil ms): got %v, want InternalError", err)
	}
	blkProd := &nom.AccountBlock{Address: alice, ToAddress: types.AcceleratorContract, TokenStandard: types.ZnnTokenStandard, Data: dProd}
	if _, err := voteByProd.ReceiveBlock(ctx, blkProd); !vmerr.IsInternalError(err) {
		t.Fatalf("VoteByProdAddress(nil ms): got %v, want InternalError", err)
	}
}

// TestGenerateEmbeddedReceivePreflightAndFinalizeWrapsInternalError covers every
// storage-read fault path inside GenerateEmbeddedReceive and finalizeEmbedded
// (before and after method.ReceiveBlock) so local DB errors always satisfy
// vmerr.IsInternalError(fatalErr) == true and vmerr.IsValidationError == false.
func TestGenerateEmbeddedReceivePreflightAndFinalizeWrapsInternalError(t *testing.T) {
	t.Parallel()

	const t0 uint64 = 1_700_000_000
	ioErr := errors.New("injected preflight/finalize pebble fault")
	alice := newKP(0x96)
	params := common.AlphanetParams().WithGenesis(int64(t0), [20]byte(newKP(0x97).addr))
	vm := NewVM(NewFullRegistry(params))

	// 1. Nil context and nil MomentumStore -> InternalError(chain.ErrNilStore).
	if tx, _, fErr := vm.GenerateEmbeddedReceive(nil, types.Hash{0x01}, types.ZeroHashHeight); tx != nil || !vmerr.IsInternalError(fErr) || !errors.Is(fErr, chain.ErrNilStore) {
		t.Fatalf("nil ctx: got tx=%v fErr=%v, want InternalError(ErrNilStore)", tx, fErr)
	}
	nilMSCtx := NewAccountVmContext(AccountVmContextConfig{
		Address: types.PlasmaContract,
		Overlay: storage.NewFlatOverlay(nil, nil, nil),
		Params:  params,
	})
	if tx, _, fErr := vm.GenerateEmbeddedReceive(nilMSCtx, types.Hash{0x01}, types.ZeroHashHeight); tx != nil || !vmerr.IsInternalError(fErr) || !errors.Is(fErr, chain.ErrNilStore) {
		t.Fatalf("nil ms: got tx=%v fErr=%v, want InternalError(ErrNilStore)", tx, fErr)
	}

	// Build a chain with two momentums after genesis:
	// - m2 confirms a user Plasma.Fuse send AND an embedded-to-Token Burn send
	//   (to exercise the pre-EmbeddedRefundSpork recovery check on TokenContract).
	// - m3 advances the frontier so m2 != frontier (exercising HeaderByHeight).
	h := newSupHarness(t, params)
	h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, types.PillarContract, types.QsrTokenStandard, common.FromUint64(100))
	})

	fuseData, _ := plasma.ABI().PackMethod("Fuse", alice.addr)
	sendFuse := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		Address: alice.addr, ToAddress: types.PlasmaContract, Height: 1,
		TokenStandard: types.QsrTokenStandard, Amount: params.Config().FuseMinAmount, Data: fuseData,
	}
	signAB(sendFuse, alice)

	sendContractBurn := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeContractSend,
		Address: types.PillarContract, ToAddress: types.TokenContract, Height: 1,
		TokenStandard: types.QsrTokenStandard, Amount: common.FromUint64(10), Data: abi_common.PackTokenBurn(),
	}
	sendContractBurn.Hash = sendContractBurn.ComputeHash()

	m2 := h.commitCustomMomentum(t0+10, 1, 0, 0, func(ms *chain.MomentumStore) {
		for _, sb := range []*nom.AccountBlock{sendFuse, sendContractBurn} {
			ovTmp := storage.NewFlatOverlay(nil, nil, nil)
			asTmp := chain.NewAccountStoreOverlay(sb.Address, ovTmp)
			if err := asTmp.SetFrontier(sb); err != nil {
				t.Fatalf("SetFrontier: %v", err)
			}
			if err := ms.ApplyAccountBlockCommit(sb, ovTmp.Changes(), 2); err != nil {
				t.Fatalf("ApplyAccountBlockCommit: %v", err)
			}
		}
	})
	m3 := h.commitCustomMomentum(t0+20, 1, 0, 0, nil)

	// Build a second harness committed only up to m2 (frontier == confHeight == 2)
	// so isSporkActiveAtHeight(ms, 2, refundSporkID) succeeds (false, nil) on its
	// 1st KeyFrontierIdentifier read, allowing EmbeddedRefundRecoveryHeightWithParams
	// to hit the 2nd KeyFrontierIdentifier read and fail with ioErr.
	h2 := newSupHarness(t, params)
	h2.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, types.PillarContract, types.QsrTokenStandard, common.FromUint64(100))
	})
	m2Only := h2.commitCustomMomentum(t0+10, 1, 0, 0, func(ms *chain.MomentumStore) {
		ovTmp := storage.NewFlatOverlay(nil, nil, nil)
		asTmp := chain.NewAccountStoreOverlay(sendContractBurn.Address, ovTmp)
		if err := asTmp.SetFrontier(sendContractBurn); err != nil {
			t.Fatalf("SetFrontier: %v", err)
		}
		if err := ms.ApplyAccountBlockCommit(sendContractBurn, ovTmp.Changes(), 2); err != nil {
			t.Fatalf("ApplyAccountBlockCommit: %v", err)
		}
	})

	cases := []struct {
		name      string
		harness   *supHarness
		frontier  *nom.Momentum
		contract  types.Address
		sendHash  types.Hash
		targetMA  types.HashHeight
		wantCause error
		momFault  func(view storage.KVReader) storage.KVReader
		acctFault func(base storage.KVReader) storage.KVReader
	}{
		{
			name:      "GetAccountBlockByHash",
			contract:  types.PlasmaContract,
			sendHash:  sendFuse.Hash,
			targetMA:  m2.Identifier(),
			wantCause: ioErr,
			momFault: func(view storage.KVReader) storage.KVReader {
				return &faultInjectKVReader{
					KVReader: view,
					matchGet: func(key []byte) bool {
						return len(key) > 0 && key[0] == chain.PrefixMomentumAccountHeaderByHash
					},
					getErr: ioErr,
				}
			},
		},
		{
			name:      "GetBlockConfirmationHeight",
			contract:  types.PlasmaContract,
			sendHash:  sendFuse.Hash,
			targetMA:  m2.Identifier(),
			wantCause: ioErr,
			momFault: func(view storage.KVReader) storage.KVReader {
				return &faultInjectKVReader{
					KVReader: view,
					matchGet: func(key []byte) bool {
						return len(key) > 0 && key[0] == chain.PrefixMomentumBlockConfHeight
					},
					getErr: ioErr,
				}
			},
		},
		{
			name:      "IsSporkActiveAtHeight_BurnRecovery",
			contract:  types.TokenContract,
			sendHash:  sendContractBurn.Hash,
			targetMA:  types.ZeroHashHeight,
			wantCause: chain.ErrHistoricalSporkStateUnavailable,
		},
		{
			name:      "EmbeddedRefundRecoveryHeight",
			harness:   h2,
			frontier:  m2Only,
			contract:  types.TokenContract,
			sendHash:  sendContractBurn.Hash,
			targetMA:  types.ZeroHashHeight,
			wantCause: ioErr,
			momFault: func(view storage.KVReader) storage.KVReader {
				var idReads int
				return &faultInjectKVReader{
					KVReader: view,
					matchGet: func(key []byte) bool {
						if len(key) == 1 && key[0] == chain.KeyFrontierIdentifier {
							idReads++
							return idReads == 2
						}
						return false
					},
					getErr: ioErr,
				}
			},
		},
		{
			name:      "HeaderByHeight_ZeroTargetMA",
			contract:  types.PlasmaContract,
			sendHash:  sendFuse.Hash,
			targetMA:  types.ZeroHashHeight,
			wantCause: ioErr,
			momFault: func(view storage.KVReader) storage.KVReader {
				return &faultInjectKVReader{
					KVReader: view,
					matchGet: func(key []byte) bool {
						return len(key) == 9 && key[0] == chain.PrefixEntryByHeight &&
							binary.BigEndian.Uint64(key[1:9]) == m2.Height
					},
					getErr: ioErr,
				}
			},
		},
		{
			name:      "HeaderByHeight_ExplicitTargetMA",
			contract:  types.PlasmaContract,
			sendHash:  sendFuse.Hash,
			targetMA:  m2.Identifier(),
			wantCause: ioErr,
			momFault: func(view storage.KVReader) storage.KVReader {
				return &faultInjectKVReader{
					KVReader: view,
					matchGet: func(key []byte) bool {
						return len(key) == 9 && key[0] == chain.PrefixEntryByHeight &&
							binary.BigEndian.Uint64(key[1:9]) == m2.Height
					},
					getErr: ioErr,
				}
			},
		},
		{
			name:      "SequencerPopFront",
			contract:  types.PlasmaContract,
			sendHash:  sendFuse.Hash,
			targetMA:  m3.Identifier(),
			wantCause: ioErr,
			acctFault: func(base storage.KVReader) storage.KVReader {
				return &faultInjectKVReader{
					KVReader: base,
					matchGet: func(key []byte) bool {
						return len(key) == 1 && key[0] == chain.KeyAccountSequencerCursor
					},
					getErr: ioErr,
				}
			},
		},
		{
			name:      "FinalizeEmbedded_AccountIdentifier",
			contract:  types.PlasmaContract,
			sendHash:  sendFuse.Hash,
			targetMA:  m3.Identifier(),
			wantCause: ioErr,
			acctFault: func(base storage.KVReader) storage.KVReader {
				return &faultInjectKVReader{
					KVReader: base,
					matchGet: func(key []byte) bool {
						return len(key) == 1 && key[0] == chain.KeyFrontierIdentifier
					},
					getErr: ioErr,
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			useH := h
			if tc.harness != nil {
				useH = tc.harness
			}
			useFrontier := m3
			if tc.frontier != nil {
				useFrontier = tc.frontier
			}
			view := useH.nomStore.AcquireView()
			defer view.Release()

			var msReader storage.KVReader = view
			if tc.momFault != nil {
				msReader = tc.momFault(view)
			}
			ms := chain.NewMomentumStoreReader(msReader, nil, nil, nil)
			acctReader := ms.GetAccountStore(tc.contract).KVReader()
			if tc.acctFault != nil {
				acctReader = tc.acctFault(acctReader)
			}
			ov := storage.NewFlatOverlay(acctReader, nil, nil)
			ctx := NewAccountVmContext(AccountVmContextConfig{
				Address:          tc.contract,
				Overlay:          ov,
				MomentumStore:    ms,
				FrontierMomentum: useFrontier,
				Params:           params,
			})
			tx, _, fErr := vm.GenerateEmbeddedReceive(ctx, tc.sendHash, tc.targetMA)
			if tx != nil {
				t.Fatalf("%s: got non-nil tx (data=%x), want nil", tc.name, tx.Block.Data)
			}
			if !vmerr.IsInternalError(fErr) || !errors.Is(fErr, tc.wantCause) {
				t.Fatalf("%s: fErr = %v, want InternalError(%v)", tc.name, fErr, tc.wantCause)
			}
			if vmerr.IsValidationError(fErr) {
				t.Fatalf("%s: IsValidationError = true, want false", tc.name)
			}
		})
	}
}
