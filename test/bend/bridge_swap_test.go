//go:build bendrules

package bend_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

const (
	bridgeSwapTraceRelPath      = "test/bend/bridge_swap/trace.bend"
	bridgeSwapDefaultRandomSeed = int64(20260502)
	maxBridgeSwapBatchLines     = 220

	bsBaseT0           uint64 = 1_700_000_000
	bsBridgeHeightBase uint64 = 100
	bsTCMethodName            = "BridgeSwapTC"

	bsContractEVMAddr = "0x1111111111111111111111111111111111111111"
	bsDestEVMAddr     = "0x2222222222222222222222222222222222222222"
	bsOwnedEVMAddr    = "0x3333333333333333333333333333333333333333"
	bsUnownedEVMAddr  = "0x4444444444444444444444444444444444444444"
)

// -----------------------------------------------------------------------------
// Deterministic Address / Hash / TokenStandard / Key Bijections
// -----------------------------------------------------------------------------

func bsAddr(id uint64) types.Address {
	var a types.Address
	a[0] = types.UserAddrByte
	a[1] = 0x5b
	binary.BigEndian.PutUint64(a[12:20], id)
	return a
}

func bsTxHash(id uint64) types.Hash {
	var h types.Hash
	h[0] = 0x5b
	binary.BigEndian.PutUint64(h[24:32], id)
	return h
}

func bsTCHash(id uint64) types.Hash {
	if id == 0 {
		return types.ZeroHash
	}
	var h types.Hash
	h[0] = 0x7c
	binary.BigEndian.PutUint64(h[24:32], id)
	return h
}

func bsTCFromHash(h types.Hash) uint64 {
	if h == types.ZeroHash {
		return 0
	}
	return binary.BigEndian.Uint64(h[24:32])
}

func bsZTS(id uint64) types.ZenonTokenStandard {
	var z types.ZenonTokenStandard
	z[0] = 0x05
	binary.BigEndian.PutUint64(z[2:10], id)
	return z
}

var (
	bsAdminAddr  = bsAddr(1)
	bsUserAddr   = bsAddr(2)
	bsWrapZTS    = bsZTS(1)
	bsOwnedZTS   = bsZTS(2)
	bsUnownedZTS = bsZTS(3)
)

type bsSwapKey struct {
	priv      [32]byte
	pub65     [65]byte
	pubB64    string
	keyIdHash types.Hash
}

func deriveSwapKey(kid uint64) (bsSwapKey, error) {
	var priv [32]byte
	priv[0] = 0x11
	binary.BigEndian.PutUint64(priv[24:32], kid+1)

	pub33, err := crypto.ScalarBaseMultCompressed(priv)
	if err != nil {
		return bsSwapKey{}, fmt.Errorf("swap key %d scalar mult: %w", kid, err)
	}
	pub65, err := crypto.DecompressPubkey(pub33[:])
	if err != nil {
		return bsSwapKey{}, fmt.Errorf("swap key %d decompress: %w", kid, err)
	}
	h160 := crypto.Hash160(pub33[:])
	keyIdHash := types.Hash(sha256.Sum256(h160[:]))

	return bsSwapKey{
		priv:      priv,
		pub65:     pub65,
		pubB64:    base64.StdEncoding.EncodeToString(pub65[:]),
		keyIdHash: keyIdHash,
	}, nil
}

func signSwapRetrieveAssets(k bsSwapKey, sender types.Address) (string, error) {
	const header = "Zenon secp256k1 signature:"
	body := "ZNN swap retrieve assets " + k.pubB64 + " " + sender.String()
	preimage := make([]byte, 0, 1+len(header)+1+len(body))
	preimage = append(preimage, byte(len(header)))
	preimage = append(preimage, header...)
	preimage = append(preimage, uint8(len(body)&0xff))
	preimage = append(preimage, body...)

	h1 := sha256.Sum256(preimage)
	digest := sha256.Sum256(h1[:])

	recSig, err := crypto.SignRecoverable(digest[:], k.priv[:])
	if err != nil {
		return "", fmt.Errorf("sign swap retrieve assets: %w", err)
	}
	var sig65 [65]byte
	sig65[0] = recSig[64] + 31
	copy(sig65[1:65], recSig[0:64])
	return base64.StdEncoding.EncodeToString(sig65[:]), nil
}

func bsCustomParams(fn func(*common.ProtocolParamsConfig)) (*common.ProtocolParams, error) {
	base := common.AlphanetParams().WithGenesis(int64(bsBaseT0), types.DefaultSporkAddress)
	return base.With(fn)
}

func bsLiquidityPoolParams(pool uint64) (*common.ProtocolParams, error) {
	return bsCustomParams(func(c *common.ProtocolParamsConfig) {
		c.PillarDelegationZnnSharePct = 0
		c.PillarProducingZnnSharePct = 0
		c.SentinelZnnSharePct = 0
		c.LiquidityZnnSharePct = 100
		for i := range c.NetworkZnnRewardConfig {
			c.NetworkZnnRewardConfig[i] = common.FromUint64(pool)
		}
		for i := range c.NetworkQsrRewardConfig {
			c.NetworkQsrRewardConfig[i] = common.ZeroUint256()
		}
	})
}

// -----------------------------------------------------------------------------
// Bend Trace Batch Runner (Native & Docker `:ro` Bind Mount)
// -----------------------------------------------------------------------------

func (r *bendRunner) runBridgeSwapTraceBatch(lines []string) ([]string, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	tmpDir, err := os.MkdirTemp("", "go-zenon-bend-bridge-swap-*")
	if err != nil {
		return nil, fmt.Errorf("create bridge_swap trace tempdir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("chmod bridge_swap trace tempdir: %w", err)
	}

	tracePath := filepath.Join(tmpDir, "commands.txt")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(tracePath, []byte(content), 0o644); err != nil {
		return nil, fmt.Errorf("write bridge_swap trace file: %w", err)
	}

	var cmd *exec.Cmd
	if r.mode == "native" {
		cmd = exec.Command(r.bendBin, bridgeSwapTraceRelPath, "file", tracePath)
		cmd.Dir = r.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", r.repoRoot+":/work:ro",
			"-v", tmpDir+":/trace:ro",
			r.image,
			bridgeSwapTraceRelPath, "file", "/trace/commands.txt",
		)
	}

	raw, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("bend bridge_swap trace failed (%s): %v\n%s", r.mode, err, string(raw))
	}

	rawLines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range rawLines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			continue
		}
		out = append(out, trimmed)
	}
	if len(out) != len(lines) {
		return nil, fmt.Errorf("bend bridge_swap trace produced %d lines for %d commands:\n%s",
			len(out), len(lines), string(raw))
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Live Production Node State (SwapContract, BridgeContract, LiquidityContract,
// and abi_common.TimeChallenge)
// -----------------------------------------------------------------------------

type bridgeSwapNodeState struct {
	baseParams *common.ProtocolParams

	tssPriv      [32]byte
	tssPubB64    string
	tssDecompB64 string
	swapKeys     map[uint64]bsSwapKey

	swapCtx *rwVmCtx

	wrapCtx    *rwVmCtx
	wrapBurned uint64
	wrapSeq    uint64

	brCtx *rwVmCtx

	tcCtx *rwVmCtx
}

func newBridgeSwapNodeState() (*bridgeSwapNodeState, error) {
	params := common.AlphanetParams().WithGenesis(int64(bsBaseT0), types.DefaultSporkAddress)

	var tssPriv [32]byte
	tssPriv[31] = 0x2a
	tssPub33, err := crypto.ScalarBaseMultCompressed(tssPriv)
	if err != nil {
		return nil, fmt.Errorf("init tss key: %w", err)
	}
	tssPub65, err := crypto.DecompressPubkey(tssPub33[:])
	if err != nil {
		return nil, fmt.Errorf("decompress tss key: %w", err)
	}

	st := &bridgeSwapNodeState{
		baseParams:   params,
		tssPriv:      tssPriv,
		tssPubB64:    base64.StdEncoding.EncodeToString(tssPub33[:]),
		tssDecompB64: base64.StdEncoding.EncodeToString(tssPub65[:]),
		swapKeys:     make(map[uint64]bsSwapKey, 16),
	}
	if err := st.resetAll(); err != nil {
		return nil, err
	}
	return st, nil
}

func (st *bridgeSwapNodeState) swapKey(kid uint64) (bsSwapKey, error) {
	if k, ok := st.swapKeys[kid]; ok {
		return k, nil
	}
	k, err := deriveSwapKey(kid)
	if err != nil {
		return bsSwapKey{}, err
	}
	st.swapKeys[kid] = k
	return k, nil
}

func (st *bridgeSwapNodeState) signTSS(hash types.Hash) (string, error) {
	sig, err := crypto.SignRecoverable(hash[:], st.tssPriv[:])
	if err != nil {
		return "", fmt.Errorf("sign TSS digest: %w", err)
	}
	return base64.StdEncoding.EncodeToString(sig[:]), nil
}

func (st *bridgeSwapNodeState) seedBootstrappedBridge(ctx *rwVmCtx, halted bool, pairs []bridge.TokenPair) error {
	bi := &bridge.BridgeInfo{
		Administrator:              bsAdminAddr,
		CompressedTssECDSAPubKey:   st.tssPubB64,
		DecompressedTssECDSAPubKey: st.tssDecompB64,
		Halted:                     halted,
		UnhaltedAt:                 0,
		UnhaltDurationInMomentums:  0,
	}
	if err := bridge.SaveBridgeInfo(ctx, bi); err != nil {
		return err
	}
	si := abi_common.DefaultSecurityInfo(ctx.Params())
	si.Guardians = []types.Address{bsAddr(101), bsAddr(102), bsAddr(103), bsAddr(104), bsAddr(105)}
	si.GuardiansVotes = make([]types.Address, len(si.Guardians))
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		return err
	}
	oi := &bridge.OrchestratorInfo{
		WindowSize:              10,
		KeyGenThreshold:         3,
		ConfirmationsToFinality: 6,
		EstimatedMomentumTime:   10,
	}
	if err := bridge.SaveOrchestratorInfo(ctx, oi); err != nil {
		return err
	}
	net := &bridge.NetworkInfo{
		NetworkClass:    bridge.NetworkClassEVM,
		Id:              1,
		Name:            "EVM-Test",
		ContractAddress: bsContractEVMAddr,
		Metadata:        "{}",
		TokenPairs:      pairs,
	}
	return bridge.SaveNetworkInfo(ctx, net)
}

func (st *bridgeSwapNodeState) resetAll() error {
	st.swapCtx = newRWVmCtx(types.SwapContract, 100, bsBaseT0+1, st.baseParams)
	if err := st.resetWrap(0, 0, 0); err != nil {
		return err
	}
	if err := st.resetBridge(0); err != nil {
		return err
	}
	return st.resetTC(0, 0)
}

func (st *bridgeSwapNodeState) resetWrap(locked, fees, burned uint64) error {
	ctx := newRWVmCtx(types.BridgeContract, bsBridgeHeightBase+10, bsBaseT0+100, st.baseParams)
	pairs := []bridge.TokenPair{
		{
			TokenStandard: bsWrapZTS,
			TokenAddress:  bsUnownedEVMAddr,
			Bridgeable:    true,
			Redeemable:    true,
			Owned:         false,
			MinAmount:     common.ZeroUint256(),
			FeePercentage: 0,
			RedeemDelay:   0,
		},
	}
	if err := st.seedBootstrappedBridge(ctx, false, pairs); err != nil {
		return err
	}
	if locked > 0 {
		if err := ctx.AddBalance(bsWrapZTS, common.FromUint64(locked)); err != nil {
			return err
		}
	}
	if err := bridge.SaveFeeTokenPair(ctx, &bridge.FeeTokenPair{
		TokenStandard:  bsWrapZTS,
		AccumulatedFee: common.FromUint64(fees),
	}); err != nil {
		return err
	}
	st.wrapCtx = ctx
	st.wrapBurned = burned
	return nil
}

func (st *bridgeSwapNodeState) resetBridge(locked uint64) error {
	ctx := newRWVmCtx(types.BridgeContract, bsBridgeHeightBase, bsBaseT0+100, st.baseParams)
	pairs := []bridge.TokenPair{
		{
			TokenStandard: bsOwnedZTS,
			TokenAddress:  bsOwnedEVMAddr,
			Bridgeable:    true,
			Redeemable:    true,
			Owned:         true,
			MinAmount:     common.ZeroUint256(),
			FeePercentage: 0,
			RedeemDelay:   0,
		},
		{
			TokenStandard: bsUnownedZTS,
			TokenAddress:  bsUnownedEVMAddr,
			Bridgeable:    true,
			Redeemable:    true,
			Owned:         false,
			MinAmount:     common.ZeroUint256(),
			FeePercentage: 0,
			RedeemDelay:   0,
		},
	}
	if err := st.seedBootstrappedBridge(ctx, false, pairs); err != nil {
		return err
	}
	if locked > 0 {
		if err := ctx.AddBalance(bsUnownedZTS, common.FromUint64(locked)); err != nil {
			return err
		}
	}
	st.brCtx = ctx
	return nil
}

func (st *bridgeSwapNodeState) resetTC(hashID, startH uint64) error {
	ctx := newRWVmCtx(types.BridgeContract, startH, bsBaseT0+100, st.baseParams)
	if err := abi_common.SaveTimeChallengeInfo(ctx, &abi_common.TimeChallengeInfo{
		MethodName:           bsTCMethodName,
		ParamsHash:           bsTCHash(hashID),
		ChallengeStartHeight: startH,
	}); err != nil {
		return err
	}
	st.tcCtx = ctx
	return nil
}

// -----------------------------------------------------------------------------
// Production Contract Evaluators (All 20 `bridge_swap/trace.bend` Commands)
// -----------------------------------------------------------------------------

func (st *bridgeSwapNodeState) evalSwapDecay(epoch, amt uint64) (pct, out uint64) {
	pct = swap.DecayPercentage(epoch, st.baseParams)
	znnOut, _ := swap.ApplyDecay(epoch, common.FromUint64(amt), common.ZeroUint256(), st.baseParams)
	out, _ = znnOut.Uint64()
	return pct, out
}

func (st *bridgeSwapNodeState) evalSwapSeed(kid, znn, qsr uint64) error {
	k, err := st.swapKey(kid)
	if err != nil {
		return err
	}
	return swap.SaveSwapEntry(st.swapCtx, &swap.SwapEntry{
		KeyIdHash: k.keyIdHash,
		Znn:       common.FromUint64(znn),
		Qsr:       common.FromUint64(qsr),
	})
}

func (st *bridgeSwapNodeState) evalSwapClaim(kid, epoch uint64) (status string, outZnn, outQsr uint64, err error) {
	k, err := st.swapKey(kid)
	if err != nil {
		return "", 0, 0, err
	}
	sigB64, err := signSwapRetrieveAssets(k, bsUserAddr)
	if err != nil {
		return "", 0, 0, err
	}
	packed, err := swap.ABI().PackMethod("RetrieveAssets", k.pubB64, sigB64)
	if err != nil {
		return "", 0, 0, err
	}
	st.swapCtx.frontier.TimestampUnix = bsBaseT0 + epoch*abi_common.SecsInDay + 1

	contract := swap.NewContract(st.baseParams)
	m, ok := contract.GetMethod(swap.SelectorRetrieveAssets)
	if !ok {
		return "", 0, 0, errors.New("Swap.RetrieveAssets method missing")
	}
	blocks, recvErr := m.ReceiveBlock(st.swapCtx, &nom.AccountBlock{
		Address:       bsUserAddr,
		ToAddress:     types.SwapContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          packed,
	})
	if errors.Is(recvErr, vmerr.ErrDataNonExistent) {
		return "ErrMissing", 0, 0, nil
	}
	if recvErr != nil {
		return "", 0, 0, fmt.Errorf("Swap.RetrieveAssets unexpected err: %w", recvErr)
	}
	for _, blk := range blocks {
		if blk.ToAddress != types.TokenContract {
			return "", 0, 0, fmt.Errorf("Swap.RetrieveAssets emitted unexpected target %s", blk.ToAddress)
		}
		var mp token.MintParam
		if err := token.ABI().UnpackMethod(&mp, "Mint", blk.Data); err != nil {
			return "", 0, 0, fmt.Errorf("unpack swap Mint: %w", err)
		}
		v, _ := mp.Amount.Uint64()
		switch mp.TokenStandard {
		case types.ZnnTokenStandard:
			outZnn += v
		case types.QsrTokenStandard:
			outQsr += v
		default:
			return "", 0, 0, fmt.Errorf("Swap.RetrieveAssets unexpected token %s", mp.TokenStandard)
		}
	}
	return "Ok", outZnn, outQsr, nil
}

func (st *bridgeSwapNodeState) evalWrap(owned bool, amt, feePct, bps uint64) (fee, net, burnDelta, lockDelta, vLocked, vFees, vBurned uint64, err error) {
	if amt == 0 || bps == 0 {
		return 0, 0, 0, 0, 0, 0, 0, fmt.Errorf("wrap requires amt > 0 and bps > 0 (got amt=%d bps=%d)", amt, bps)
	}
	params, err := bsCustomParams(func(c *common.ProtocolParamsConfig) {
		c.BasisPointsDenominator = bps
	})
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, err
	}
	st.wrapCtx.params = params

	netInfo, err := bridge.GetNetworkInfo(st.wrapCtx, bridge.NetworkClassEVM, 1)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, err
	}
	netInfo.TokenPairs[0].Owned = owned
	netInfo.TokenPairs[0].FeePercentage = uint32(feePct)
	if err := bridge.SaveNetworkInfo(st.wrapCtx, netInfo); err != nil {
		return 0, 0, 0, 0, 0, 0, 0, err
	}

	st.wrapSeq++
	reqID := bsTxHash(100_000 + st.wrapSeq)
	packed, err := bridge.ABI().PackMethod("WrapToken", bridge.NetworkClassEVM, uint32(1), bsDestEVMAddr)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, err
	}

	contract := bridge.NewContract(params)
	m, ok := contract.GetMethod(bridge.SelectorWrapToken)
	if !ok {
		return 0, 0, 0, 0, 0, 0, 0, errors.New("Bridge.WrapToken method missing")
	}
	blocks, err := m.ReceiveBlock(st.wrapCtx, &nom.AccountBlock{
		Hash:          reqID,
		Address:       bsUserAddr,
		ToAddress:     types.BridgeContract,
		TokenStandard: bsWrapZTS,
		Amount:        common.FromUint64(amt),
		Data:          packed,
	})
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, fmt.Errorf("Bridge.WrapToken: %w", err)
	}

	req, err := bridge.GetWrapTokenRequestById(st.wrapCtx, reqID)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, err
	}
	fee, _ = req.Fee.Uint64()
	if fee > amt {
		return 0, 0, 0, 0, 0, 0, 0, fmt.Errorf("Bridge.WrapToken fee %d > amt %d", fee, amt)
	}
	net = amt - fee

	if owned {
		if len(blocks) == 1 {
			if blocks[0].ToAddress != types.TokenContract || !bytes.Equal(blocks[0].Data, abi_common.PackTokenBurn()) {
				return 0, 0, 0, 0, 0, 0, 0, errors.New("owned WrapToken emitted non-Burn block")
			}
			burnDelta, _ = blocks[0].Amount.Uint64()
		} else if len(blocks) != 0 {
			return 0, 0, 0, 0, 0, 0, 0, fmt.Errorf("owned WrapToken emitted %d blocks, want 0 or 1", len(blocks))
		}
		st.wrapBurned += burnDelta
		lockDelta = 0
	} else {
		if len(blocks) != 0 {
			return 0, 0, 0, 0, 0, 0, 0, fmt.Errorf("unowned WrapToken emitted %d blocks, want 0", len(blocks))
		}
		if err := st.wrapCtx.AddBalance(bsWrapZTS, common.FromUint64(amt)); err != nil {
			return 0, 0, 0, 0, 0, 0, 0, err
		}
		burnDelta = 0
		lockDelta = amt
	}

	locked256, err := st.wrapCtx.Balance(bsWrapZTS)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, err
	}
	vLocked, _ = locked256.Uint64()

	fp, err := bridge.GetFeeTokenPair(st.wrapCtx, bsWrapZTS)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, err
	}
	vFees, _ = fp.AccumulatedFee.Uint64()
	vBurned = st.wrapBurned
	return fee, net, burnDelta, lockDelta, vLocked, vFees, vBurned, nil
}

func (st *bridgeSwapNodeState) evalCanAct(initFlag bool, numG uint64, halted bool, unhaltedAt, unhaltDur, frontierH uint64, orchOK bool) (bool, error) {
	ctx := newRWVmCtx(types.BridgeContract, frontierH, bsBaseT0+100, st.baseParams)

	bi := &bridge.BridgeInfo{
		Halted:                    halted,
		UnhaltedAt:                unhaltedAt,
		UnhaltDurationInMomentums: unhaltDur,
	}
	if initFlag {
		bi.Administrator = bsAdminAddr
		bi.CompressedTssECDSAPubKey = st.tssPubB64
		bi.DecompressedTssECDSAPubKey = st.tssDecompB64
	}
	if err := bridge.SaveBridgeInfo(ctx, bi); err != nil {
		return false, err
	}

	si := abi_common.DefaultSecurityInfo(st.baseParams)
	si.Guardians = make([]types.Address, numG)
	for i := uint64(0); i < numG; i++ {
		si.Guardians[i] = bsAddr(200 + i)
	}
	si.GuardiansVotes = make([]types.Address, numG)
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		return false, err
	}

	oi := &bridge.OrchestratorInfo{}
	if orchOK {
		oi.WindowSize = 10
		oi.KeyGenThreshold = 3
		oi.ConfirmationsToFinality = 6
		oi.EstimatedMomentumTime = 10
	}
	if err := bridge.SaveOrchestratorInfo(ctx, oi); err != nil {
		return false, err
	}

	_, err := bridge.CanPerformAction(ctx)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, vmerr.ErrBridgeNotInitialized) ||
		errors.Is(err, vmerr.ErrSecurityNotInitialized) ||
		errors.Is(err, vmerr.ErrBridgeHalted) ||
		errors.Is(err, vmerr.ErrOrchestratorNotInitialized) {
		return false, nil
	}
	return false, fmt.Errorf("CanPerformAction unexpected err: %w", err)
}

func (st *bridgeSwapNodeState) brLocked() (uint64, error) {
	b, err := st.brCtx.Balance(bsUnownedZTS)
	if err != nil {
		return 0, err
	}
	v, _ := b.Uint64()
	return v, nil
}

func (st *bridgeSwapNodeState) evalBrUnwrap(canAct bool, txH, logI, regH, amt uint64, owned bool) (status string, locked uint64, err error) {
	bi, err := bridge.GetBridgeInfo(st.brCtx)
	if err != nil {
		return "", 0, err
	}
	bi.Halted = !canAct
	if err := bridge.SaveBridgeInfo(st.brCtx, bi); err != nil {
		return "", 0, err
	}
	st.brCtx.frontier.Height = bsBridgeHeightBase + regH

	tokAddr := bsUnownedEVMAddr
	if owned {
		tokAddr = bsOwnedEVMAddr
	}
	txHash := bsTxHash(txH)
	amt256 := common.FromUint64(amt)

	msgHash, err := bridge.UnwrapMessageHash(
		bridge.NetworkClassEVM,
		1,
		txHash,
		uint32(logI),
		bsUserAddr,
		tokAddr,
		amt256,
	)
	if err != nil {
		return "", 0, err
	}
	sigB64, err := st.signTSS(msgHash)
	if err != nil {
		return "", 0, err
	}
	packed, err := bridge.ABI().PackMethod(
		"UnwrapToken",
		bridge.NetworkClassEVM,
		uint32(1),
		txHash,
		uint32(logI),
		bsUserAddr,
		tokAddr,
		amt256,
		sigB64,
	)
	if err != nil {
		return "", 0, err
	}

	contract := bridge.NewContract(st.baseParams)
	m, ok := contract.GetMethod(bridge.SelectorUnwrapToken)
	if !ok {
		return "", 0, errors.New("Bridge.UnwrapToken method missing")
	}
	_, recvErr := m.ReceiveBlock(st.brCtx, &nom.AccountBlock{
		Address:       bsUserAddr,
		ToAddress:     types.BridgeContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          packed,
	})
	switch {
	case recvErr == nil:
		status = "Ok"
	case errors.Is(recvErr, vmerr.ErrBridgeHalted):
		status = "ErrHalted"
	case errors.Is(recvErr, vmerr.ErrInvalidTokenOrAmount):
		status = "ErrInvalidAmount"
	case errors.Is(recvErr, vmerr.ErrInvalidTransactionHash):
		status = "ErrDuplicate"
	default:
		return "", 0, fmt.Errorf("Bridge.UnwrapToken unexpected err: %w", recvErr)
	}

	locked, err = st.brLocked()
	return status, locked, err
}

func (st *bridgeSwapNodeState) evalBrRevoke(txH, logI uint64) (status string, locked uint64, err error) {
	txHash := bsTxHash(txH)
	packed, err := bridge.ABI().PackMethod("RevokeUnwrapRequest", txHash, uint32(logI))
	if err != nil {
		return "", 0, err
	}

	contract := bridge.NewContract(st.baseParams)
	m, ok := contract.GetMethod(bridge.SelectorRevokeUnwrapRequest)
	if !ok {
		return "", 0, errors.New("Bridge.RevokeUnwrapRequest method missing")
	}
	_, recvErr := m.ReceiveBlock(st.brCtx, &nom.AccountBlock{
		Address:       bsAdminAddr,
		ToAddress:     types.BridgeContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          packed,
	})
	switch {
	case recvErr == nil:
		status = "Ok"
	case errors.Is(recvErr, vmerr.ErrDataNonExistent):
		status = "ErrMissing"
	default:
		return "", 0, fmt.Errorf("Bridge.RevokeUnwrapRequest unexpected err: %w", recvErr)
	}

	locked, err = st.brLocked()
	return status, locked, err
}

func (st *bridgeSwapNodeState) evalBrRedeem(canAct bool, txH, logI, frontierH, delay uint64) (status string, paid, locked uint64, err error) {
	bi, err := bridge.GetBridgeInfo(st.brCtx)
	if err != nil {
		return "", 0, 0, err
	}
	bi.Halted = !canAct
	if err := bridge.SaveBridgeInfo(st.brCtx, bi); err != nil {
		return "", 0, 0, err
	}
	netInfo, err := bridge.GetNetworkInfo(st.brCtx, bridge.NetworkClassEVM, 1)
	if err != nil {
		return "", 0, 0, err
	}
	for i := range netInfo.TokenPairs {
		netInfo.TokenPairs[i].RedeemDelay = uint32(delay)
	}
	if err := bridge.SaveNetworkInfo(st.brCtx, netInfo); err != nil {
		return "", 0, 0, err
	}
	st.brCtx.frontier.Height = bsBridgeHeightBase + frontierH

	txHash := bsTxHash(txH)
	packed, err := bridge.ABI().PackMethod("Redeem", txHash, uint32(logI))
	if err != nil {
		return "", 0, 0, err
	}

	contract := bridge.NewContract(st.baseParams)
	m, ok := contract.GetMethod(bridge.SelectorRedeem)
	if !ok {
		return "", 0, 0, errors.New("Bridge.Redeem method missing")
	}
	blocks, recvErr := m.ReceiveBlock(st.brCtx, &nom.AccountBlock{
		Address:       bsUserAddr,
		ToAddress:     types.BridgeContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          packed,
	})
	switch {
	case recvErr == nil:
		if len(blocks) != 1 {
			return "", 0, 0, fmt.Errorf("Bridge.Redeem emitted %d blocks, want 1", len(blocks))
		}
		if blocks[0].ToAddress == types.TokenContract {
			var mp token.MintParam
			if err := token.ABI().UnpackMethod(&mp, "Mint", blocks[0].Data); err != nil {
				return "", 0, 0, fmt.Errorf("unpack Bridge.Redeem Mint: %w", err)
			}
			paid, _ = mp.Amount.Uint64()
		} else {
			paid, _ = blocks[0].Amount.Uint64()
			if err := st.brCtx.SubBalance(blocks[0].TokenStandard, blocks[0].Amount); err != nil {
				return "", 0, 0, fmt.Errorf("deduct Bridge.Redeem vault: %w", err)
			}
		}
		status = "Ok"
	case errors.Is(recvErr, vmerr.ErrBridgeHalted):
		status = "ErrHalted"
	case errors.Is(recvErr, vmerr.ErrDataNonExistent):
		status = "ErrMissing"
	case errors.Is(recvErr, vmerr.ErrInvalidRedeemRequest):
		req, getErr := bridge.GetUnwrapTokenRequest(st.brCtx, txHash, uint32(logI))
		if getErr != nil {
			return "", 0, 0, getErr
		}
		if req.Redeemed != 0 {
			status = "ErrAlreadyRedeemed"
		} else if req.Revoked != 0 {
			status = "ErrRevoked"
		} else {
			return "", 0, 0, errors.New("ErrInvalidRedeemRequest on unredeemed & unrevoked entry")
		}
	case errors.Is(recvErr, vmerr.ErrInvalidRedeemPeriod):
		status = "ErrDelayNotElapsed"
	case errors.Is(recvErr, vmerr.ErrInsufficientBalance):
		status = "ErrInsufficientVault"
	default:
		return "", 0, 0, fmt.Errorf("Bridge.Redeem unexpected err: %w", recvErr)
	}

	locked, err = st.brLocked()
	return status, paid, locked, err
}

func (st *bridgeSwapNodeState) evalTCStep(paramsHashID, delay, frontierH uint64) (status string, activeHash, startH uint64, err error) {
	if paramsHashID == 0 {
		return "", 0, 0, errors.New("tc_step requires params_hash >= 1")
	}
	st.tcCtx.frontier.Height = frontierH
	started, tcErr := abi_common.TimeChallenge(st.tcCtx, bsTCMethodName, bsTCHash(paramsHashID), delay)
	switch {
	case errors.Is(tcErr, vmerr.ErrTimeChallengeNotDue):
		status = "NotDue"
	case tcErr != nil:
		return "", 0, 0, fmt.Errorf("abi_common.TimeChallenge unexpected err: %w", tcErr)
	case started:
		status = "Started"
	default:
		status = "Executed"
	}

	info, err := abi_common.GetTimeChallengeInfo(st.tcCtx, bsTCMethodName)
	if err != nil {
		return "", 0, 0, err
	}
	if info == nil {
		return status, 0, 0, nil
	}
	return status, bsTCFromHash(info.ParamsHash), info.ChallengeStartHeight, nil
}

func (st *bridgeSwapNodeState) evalGuardianMaj(votes, numG uint64) (bool, error) {
	if votes > numG {
		return false, fmt.Errorf("guardian_maj requires votes (%d) <= num_g (%d)", votes, numG)
	}
	ctx := newRWVmCtx(types.BridgeContract, 500, bsBaseT0+100, st.baseParams)
	ctx.sporks[types.DynamicPlasmaSpork] = true

	// Emergency state: Administrator == ZeroAddress, Halted == true.
	if err := bridge.SaveBridgeInfo(ctx, &bridge.BridgeInfo{
		Administrator: types.ZeroAddress,
		Halted:        true,
	}); err != nil {
		return false, err
	}
	si := abi_common.DefaultSecurityInfo(st.baseParams)
	si.Guardians = make([]types.Address, numG)
	for i := uint64(0); i < numG; i++ {
		si.Guardians[i] = bsAddr(300 + i)
	}
	si.GuardiansVotes = make([]types.Address, numG)
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		return false, err
	}

	if _, err := abi_common.CheckSecurityInitialized(ctx); err != nil {
		if errors.Is(err, vmerr.ErrSecurityNotInitialized) {
			return false, nil
		}
		return false, err
	}

	candidate := bsAddr(9999)
	packed, err := bridge.ABI().PackMethod("ProposeAdministrator", candidate)
	if err != nil {
		return false, err
	}
	contract := bridge.NewContract(st.baseParams)
	m, ok := contract.GetMethod(bridge.SelectorProposeAdministrator)
	if !ok {
		return false, errors.New("Bridge.ProposeAdministrator method missing")
	}

	for i := uint64(0); i < votes; i++ {
		_, recvErr := m.ReceiveBlock(ctx, &nom.AccountBlock{
			Address:       si.Guardians[i],
			ToAddress:     types.BridgeContract,
			TokenStandard: types.ZnnTokenStandard,
			Amount:        common.ZeroUint256(),
			Data:          packed,
		})
		if recvErr != nil {
			if errors.Is(recvErr, vmerr.ErrNotEmergency) {
				break
			}
			return false, fmt.Errorf("Bridge.ProposeAdministrator vote %d: %w", i, recvErr)
		}
	}

	bi, err := bridge.GetBridgeInfo(ctx)
	if err != nil {
		return false, err
	}
	return bi.Administrator == candidate, nil
}

// evalLiqTuples drives real liquidity.SetTokenTupleMethod.ReceiveBlock.
// When modCap divides 2^32 (e.g. 256 -> scale = 2^24), multiplying percentages
// and BasisPointsDenominator by scale maps Z / modCap Z isomorphically into
// Go's exact uint32 wrapping arithmetic (pre-DP) and uint64 non-wrapping
// arithmetic (post-DP), keeping Bend Peano Nat values tiny while directly
// exercising the real post-DP uint64 guard (Fault #4).
func (st *bridgeSwapNodeState) evalLiqTuples(isDP bool, znnPcts, qsrPcts []uint64, bps, modCap uint64) (bool, error) {
	if len(znnPcts) != len(qsrPcts) {
		return false, fmt.Errorf("liq_tuples requires equal len(znn)=%d and len(qsr)=%d", len(znnPcts), len(qsrPcts))
	}
	if bps == 0 || modCap == 0 || (uint64(1)<<32)%modCap != 0 || bps >= modCap {
		return false, fmt.Errorf("liq_tuples requires bps (%d) in [1, modCap) with modCap (%d) dividing 2^32", bps, modCap)
	}
	scale := (uint64(1) << 32) / modCap

	params, err := bsCustomParams(func(c *common.ProtocolParamsConfig) {
		c.BasisPointsDenominator = bps * scale
	})
	if err != nil {
		return false, err
	}

	ctx := newRWVmCtx(types.LiquidityContract, 500, bsBaseT0+100, params)
	ctx.sporks[types.DynamicPlasmaSpork] = isDP

	si := abi_common.DefaultSecurityInfo(params)
	si.Guardians = []types.Address{bsAddr(401), bsAddr(402), bsAddr(403), bsAddr(404), bsAddr(405)}
	si.GuardiansVotes = make([]types.Address, len(si.Guardians))
	if err := abi_common.SaveSecurityInfo(ctx, si); err != nil {
		return false, err
	}
	if err := liquidity.SaveLiquidityInfo(ctx, &liquidity.LiquidityInfo{
		Administrator: bsAdminAddr,
	}); err != nil {
		return false, err
	}

	n := len(znnPcts)
	ztsList := make([]string, n)
	z32 := make([]uint32, n)
	q32 := make([]uint32, n)
	mins := make([]common.Uint256, n)
	for i := 0; i < n; i++ {
		if znnPcts[i] >= modCap || qsrPcts[i] >= modCap {
			return false, fmt.Errorf("liq_tuples entry [%d] (%d, %d) >= modCap %d", i, znnPcts[i], qsrPcts[i], modCap)
		}
		ztsList[i] = bsZTS(10 + uint64(i)).String()
		z32[i] = uint32(znnPcts[i] * scale)
		q32[i] = uint32(qsrPcts[i] * scale)
		mins[i] = common.ZeroUint256()
	}

	packed, err := liquidity.ABI().PackMethod("SetTokenTuple", ztsList, z32, q32, mins)
	if err != nil {
		return false, err
	}
	contract := liquidity.NewFullContract(params)
	m, ok := contract.GetMethod(liquidity.SelectorSetTokenTuple)
	if !ok {
		return false, errors.New("Liquidity.SetTokenTuple method missing")
	}
	_, recvErr := m.ReceiveBlock(ctx, &nom.AccountBlock{
		Address:       bsAdminAddr,
		ToAddress:     types.LiquidityContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          packed,
	})
	if recvErr == nil {
		return true, nil
	}
	if errors.Is(recvErr, vmerr.ErrInvalidPercentages) {
		return false, nil
	}
	return false, fmt.Errorf("Liquidity.SetTokenTuple unexpected err: %w", recvErr)
}

func (st *bridgeSwapNodeState) evalLiqWeight(amt, months uint64) (valid bool, weighted uint64, err error) {
	if amt == 0 {
		return false, 0, errors.New("liq_weight requires amt > 0")
	}
	ctx := newRWVmCtx(types.LiquidityContract, 500, bsBaseT0+100, st.baseParams)
	if err := liquidity.SaveLiquidityInfo(ctx, &liquidity.LiquidityInfo{
		Administrator: bsAdminAddr,
		TokenTuples: []liquidity.TokenTuple{
			{
				TokenStandard: bsZTS(1).String(),
				ZnnPercentage: 10_000,
				QsrPercentage: 10_000,
				MinAmount:     common.ZeroUint256(),
			},
		},
	}); err != nil {
		return false, 0, err
	}

	dur := int64(months) * st.baseParams.Config().StakeTimeUnitSec
	packed, err := liquidity.ABI().PackMethod("LiquidityStake", dur)
	if err != nil {
		return false, 0, err
	}
	stakeID := bsTxHash(7001)

	contract := liquidity.NewFullContract(st.baseParams)
	m, ok := contract.GetMethod(liquidity.SelectorLiquidityStake)
	if !ok {
		return false, 0, errors.New("Liquidity.LiquidityStake method missing")
	}
	_, recvErr := m.ReceiveBlock(ctx, &nom.AccountBlock{
		Hash:          stakeID,
		Address:       bsUserAddr,
		ToAddress:     types.LiquidityContract,
		TokenStandard: bsZTS(1),
		Amount:        common.FromUint64(amt),
		Data:          packed,
	})
	if errors.Is(recvErr, vmerr.ErrInvalidStakingPeriod) {
		return false, amt * months, nil
	}
	if recvErr != nil {
		return false, 0, fmt.Errorf("Liquidity.LiquidityStake unexpected err: %w", recvErr)
	}
	entry, err := liquidity.GetLiquidityStakeEntry(ctx, bsUserAddr, stakeID)
	if err != nil {
		return false, 0, err
	}
	w, _ := entry.WeightedAmount.Uint64()
	return true, w, nil
}

func (st *bridgeSwapNodeState) evalLiqDist(pool uint64, ws []uint64) (shares []uint64, rem uint64, err error) {
	params, err := bsLiquidityPoolParams(pool)
	if err != nil {
		return nil, 0, err
	}
	ctx := newRWVmCtx(
		types.LiquidityContract,
		300,
		bsBaseT0+abi_common.SecsInDay+uint64(abi_common.EpochUpdateGracePeriodSec),
		params,
	)
	if err := liquidity.SaveLiquidityInfo(ctx, &liquidity.LiquidityInfo{
		Administrator: bsAdminAddr,
		IsHalted:      false,
		TokenTuples: []liquidity.TokenTuple{
			{
				TokenStandard: bsZTS(1).String(),
				ZnnPercentage: 10_000,
				QsrPercentage: 10_000,
				MinAmount:     common.ZeroUint256(),
			},
		},
	}); err != nil {
		return nil, 0, err
	}

	for i, w := range ws {
		if err := liquidity.SaveLiquidityStakeEntry(ctx, &liquidity.LiquidityStakeEntry{
			StakeAddress:   bsAddr(500 + uint64(i)),
			Id:             bsTxHash(500 + uint64(i)),
			Amount:         common.FromUint64(w),
			TokenStandard:  bsZTS(1),
			WeightedAmount: common.FromUint64(w),
			StartTime:      int64(bsBaseT0),
			RevokeTime:     0,
			ExpirationTime: int64(bsBaseT0 + 10*abi_common.SecsInDay),
		}); err != nil {
			return nil, 0, err
		}
	}

	contract := liquidity.NewFullContract(params)
	m, ok := contract.GetMethod(liquidity.SelectorUpdate)
	if !ok {
		return nil, 0, errors.New("Liquidity.Update method missing")
	}
	blocks, err := m.ReceiveBlock(ctx, &nom.AccountBlock{
		Address:       bsUserAddr,
		ToAddress:     types.LiquidityContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          abi_common.PackUpdate(),
	})
	if err != nil {
		return nil, 0, fmt.Errorf("Liquidity.Update (liq_dist): %w", err)
	}

	shares = make([]uint64, len(ws))
	for i := range ws {
		hist, err := abi_common.GetRewardDepositHistory(ctx, bsAddr(500+uint64(i)), 0)
		if err != nil {
			return nil, 0, err
		}
		shares[i], _ = hist.Znn.Uint64()
	}

	for _, blk := range blocks {
		if blk.ToAddress != types.TokenContract {
			continue
		}
		var mp token.MintParam
		if err := token.ABI().UnpackMethod(&mp, "Mint", blk.Data); err != nil {
			return nil, 0, fmt.Errorf("unpack liquidity remainder Mint: %w", err)
		}
		if mp.TokenStandard == types.ZnnTokenStandard && mp.ReceiveAddress == types.LiquidityContract {
			v, _ := mp.Amount.Uint64()
			rem += v
		}
	}
	return shares, rem, nil
}

func (st *bridgeSwapNodeState) evalLiqLegacy(dueEpochs, lastEp uint64) (nextLast, emittedBlocks, paid, skipped uint64, err error) {
	frontierTs := bsBaseT0 + (lastEp+dueEpochs)*abi_common.SecsInDay + uint64(abi_common.EpochUpdateGracePeriodSec)
	ctx := newRWVmCtx(types.LiquidityContract, 300, frontierTs, st.baseParams)
	if lastEp > 0 {
		if err := abi_common.SaveLastEpochUpdate(ctx, int64(lastEp)-1); err != nil {
			return 0, 0, 0, 0, err
		}
	}

	origin := liquidity.NewContract(st.baseParams, false, false)
	m, ok := origin.GetMethod(liquidity.SelectorUpdate)
	if !ok {
		return 0, 0, 0, 0, errors.New("Liquidity.LegacyUpdate method missing")
	}
	blocks, err := m.ReceiveBlock(ctx, &nom.AccountBlock{
		Address:       bsUserAddr,
		ToAddress:     types.LiquidityContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          abi_common.PackUpdate(),
	})
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("Liquidity.LegacyUpdate: %w", err)
	}

	le, err := abi_common.GetLastEpochUpdate(ctx)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	nextLast = uint64(le.LastEpoch + 1)
	emittedBlocks = uint64(len(blocks))
	if emittedBlocks%2 != 0 {
		return 0, 0, 0, 0, fmt.Errorf("LegacyUpdate emitted odd block count %d", emittedBlocks)
	}
	paid = emittedBlocks / 2
	advanced := nextLast - lastEp
	if advanced < paid {
		return 0, 0, 0, 0, fmt.Errorf("LegacyUpdate advanced=%d < paid=%d", advanced, paid)
	}
	skipped = advanced - paid
	return nextLast, emittedBlocks, paid, skipped, nil
}

func (st *bridgeSwapNodeState) evalLiqPost(dueEpochs uint64, isHalted bool, lastEp, pool uint64, ws []uint64) (nextLast, paid, skipped, userPaid, contractMinted uint64, err error) {
	params, err := bsLiquidityPoolParams(pool)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	frontierTs := bsBaseT0 + (lastEp+dueEpochs)*abi_common.SecsInDay + uint64(abi_common.EpochUpdateGracePeriodSec)
	ctx := newRWVmCtx(types.LiquidityContract, 300, frontierTs, params)
	if lastEp > 0 {
		if err := abi_common.SaveLastEpochUpdate(ctx, int64(lastEp)-1); err != nil {
			return 0, 0, 0, 0, 0, err
		}
	}
	if err := liquidity.SaveLiquidityInfo(ctx, &liquidity.LiquidityInfo{
		Administrator: bsAdminAddr,
		IsHalted:      isHalted,
		TokenTuples: []liquidity.TokenTuple{
			{
				TokenStandard: bsZTS(1).String(),
				ZnnPercentage: 10_000,
				QsrPercentage: 10_000,
				MinAmount:     common.ZeroUint256(),
			},
		},
	}); err != nil {
		return 0, 0, 0, 0, 0, err
	}
	for i, w := range ws {
		if err := liquidity.SaveLiquidityStakeEntry(ctx, &liquidity.LiquidityStakeEntry{
			StakeAddress:   bsAddr(600 + uint64(i)),
			Id:             bsTxHash(600 + uint64(i)),
			Amount:         common.FromUint64(w),
			TokenStandard:  bsZTS(1),
			WeightedAmount: common.FromUint64(w),
			StartTime:      int64(bsBaseT0),
			RevokeTime:     0,
			ExpirationTime: int64(bsBaseT0 + (lastEp+dueEpochs+10)*abi_common.SecsInDay),
		}); err != nil {
			return 0, 0, 0, 0, 0, err
		}
	}

	contract := liquidity.NewFullContract(params)
	m, ok := contract.GetMethod(liquidity.SelectorUpdate)
	if !ok {
		return 0, 0, 0, 0, 0, errors.New("Liquidity.Update method missing")
	}
	blocks, err := m.ReceiveBlock(ctx, &nom.AccountBlock{
		Address:       bsUserAddr,
		ToAddress:     types.LiquidityContract,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.ZeroUint256(),
		Data:          abi_common.PackUpdate(),
	})
	if err != nil {
		return 0, 0, 0, 0, 0, fmt.Errorf("Liquidity.Update (liq_post): %w", err)
	}

	le, err := abi_common.GetLastEpochUpdate(ctx)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	nextLast = uint64(le.LastEpoch + 1)
	paid = nextLast - lastEp
	skipped = 0

	for i := range ws {
		dep, err := abi_common.GetRewardDeposit(ctx, bsAddr(600+uint64(i)))
		if err != nil {
			return 0, 0, 0, 0, 0, err
		}
		v, _ := dep.Znn.Uint64()
		userPaid += v
	}
	for _, blk := range blocks {
		if blk.ToAddress != types.TokenContract {
			continue
		}
		var mp token.MintParam
		if err := token.ABI().UnpackMethod(&mp, "Mint", blk.Data); err != nil {
			return 0, 0, 0, 0, 0, fmt.Errorf("unpack post-spork Mint: %w", err)
		}
		if mp.TokenStandard == types.ZnnTokenStandard && mp.ReceiveAddress == types.LiquidityContract {
			v, _ := mp.Amount.Uint64()
			contractMinted += v
		}
	}
	return nextLast, paid, skipped, userPaid, contractMinted, nil
}

// evalStory runs the exact end-to-end concrete verification story from
// model.bend:story_bridge_swap against isolated fresh production contract state.
func (st *bridgeSwapNodeState) evalStory() (bool, error) {
	sub, err := newBridgeSwapNodeState()
	if err != nil {
		return false, err
	}

	// 1. Swap claim-once & decay boundaries (118->100, 119->90, 388->10, 389->0).
	if err := sub.evalSwapSeed(1, 200, 100); err != nil {
		return false, err
	}
	st1, z1, q1, err := sub.evalSwapClaim(1, 119)
	if err != nil {
		return false, err
	}
	st2, _, _, err := sub.evalSwapClaim(1, 119)
	if err != nil {
		return false, err
	}
	p118, _ := sub.evalSwapDecay(118, 100)
	p388, _ := sub.evalSwapDecay(388, 100)
	p389, _ := sub.evalSwapDecay(389, 100)
	sOK := st1 == "Ok" && z1 == 180 && q1 == 90 && st2 == "ErrMissing" && p118 == 100 && p388 == 10 && p389 == 0

	// 2. Bridge wrap (owned vs unowned).
	if err := sub.resetWrap(0, 0, 0); err != nil {
		return false, err
	}
	woFee, woNet, _, _, _, _, woBurned, err := sub.evalWrap(true, 100, 5, 100)
	if err != nil {
		return false, err
	}
	if err := sub.resetWrap(0, 0, 0); err != nil {
		return false, err
	}
	_, _, _, _, wuLocked, _, wuBurned, err := sub.evalWrap(false, 100, 5, 100)
	if err != nil {
		return false, err
	}
	wOK := woFee == 5 && woNet == 95 && woBurned == 95 && wuLocked == 100 && wuBurned == 0

	// 3. Bridge unwrap uniqueness, redeem delay & claim-once.
	if err := sub.resetBridge(100); err != nil {
		return false, err
	}
	u1, _, err := sub.evalBrUnwrap(true, 7, 0, 10, 60, false)
	if err != nil {
		return false, err
	}
	uDup, _, err := sub.evalBrUnwrap(true, 7, 0, 10, 60, false)
	if err != nil {
		return false, err
	}
	uDiff, _, err := sub.evalBrUnwrap(true, 7, 1, 10, 40, false)
	if err != nil {
		return false, err
	}
	rdEarly, _, _, err := sub.evalBrRedeem(true, 7, 0, 14, 5)
	if err != nil {
		return false, err
	}
	rdOK, _, rdLocked, err := sub.evalBrRedeem(true, 7, 0, 15, 5)
	if err != nil {
		return false, err
	}
	rdTwice, _, _, err := sub.evalBrRedeem(true, 7, 0, 20, 5)
	if err != nil {
		return false, err
	}
	brOK := u1 == "Ok" && uDup != "Ok" && uDiff == "Ok" &&
		rdEarly != "Ok" && rdOK == "Ok" && rdLocked == 40 && rdTwice != "Ok"

	// 4. Cooldown strict `<` & Guardian strict majority.
	ca15, err := sub.evalCanAct(true, 5, false, 10, 5, 15, true)
	if err != nil {
		return false, err
	}
	ca16, err := sub.evalCanAct(true, 5, false, 10, 5, 16, true)
	if err != nil {
		return false, err
	}
	gm36, err := sub.evalGuardianMaj(3, 6)
	if err != nil {
		return false, err
	}
	gm46, err := sub.evalGuardianMaj(4, 6)
	if err != nil {
		return false, err
	}
	gOK := !ca15 && ca16 && !gm36 && gm46

	// 5. Liquidity post-DP bps & legacy 11th-epoch skip.
	tGood, err := sub.evalLiqTuples(true, []uint64{60, 40}, []uint64{50, 50}, 100, 256)
	if err != nil {
		return false, err
	}
	tWrap, err := sub.evalLiqTuples(true, []uint64{200, 156}, []uint64{100, 0}, 100, 256)
	if err != nil {
		return false, err
	}
	luLast, _, luPaid, luSkip, err := sub.evalLiqLegacy(12, 0)
	if err != nil {
		return false, err
	}
	lOK := tGood && !tWrap && luLast == 11 && luPaid == 10 && luSkip == 1

	return sOK && wOK && brOK && gOK && lOK, nil
}

// -----------------------------------------------------------------------------
// Single-Command Production Evaluator (All 20 Commands)
// -----------------------------------------------------------------------------

func (st *bridgeSwapNodeState) evalCommand(line string) (nodeLine, checkErr, unreadableErr string) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", "", "empty command"
	}
	cmd := fields[0]
	args := fields[1:]

	switch cmd {
	case "reset_all":
		if err := st.resetAll(); err != nil {
			return "", "", fmt.Sprintf("reset_all: %v", err)
		}
		return "reset_all ok", "", ""

	case "swap_decay":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("swap_decay bad args: %v", args)
		}
		ep, err1 := strconv.ParseUint(args[0], 10, 64)
		amt, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("swap_decay parse: %v %v", err1, err2)
		}
		pct, out := st.evalSwapDecay(ep, amt)
		if pct > 100 || out > amt {
			checkErr = fmt.Sprintf("swap_decay invariant violated: pct=%d out=%d amt=%d", pct, out, amt)
		}
		return fmt.Sprintf("swap_decay pct=%d out=%d", pct, out), checkErr, ""

	case "swap_seed":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("swap_seed bad args: %v", args)
		}
		kid, err1 := strconv.ParseUint(args[0], 10, 64)
		znn, err2 := strconv.ParseUint(args[1], 10, 64)
		qsr, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("swap_seed parse: %v %v %v", err1, err2, err3)
		}
		if err := st.evalSwapSeed(kid, znn, qsr); err != nil {
			return "", "", fmt.Sprintf("swap_seed: %v", err)
		}
		return fmt.Sprintf("swap_seed ok kid=%d znn=%d qsr=%d", kid, znn, qsr), "", ""

	case "swap_claim":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("swap_claim bad args: %v", args)
		}
		kid, err1 := strconv.ParseUint(args[0], 10, 64)
		ep, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("swap_claim parse: %v %v", err1, err2)
		}
		status, znn, qsr, err := st.evalSwapClaim(kid, ep)
		if err != nil {
			return "", "", fmt.Sprintf("swap_claim: %v", err)
		}
		return fmt.Sprintf("swap_claim %s znn=%d qsr=%d", status, znn, qsr), "", ""

	case "wrap_reset":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("wrap_reset bad args: %v", args)
		}
		l, err1 := strconv.ParseUint(args[0], 10, 64)
		f, err2 := strconv.ParseUint(args[1], 10, 64)
		b, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("wrap_reset parse: %v %v %v", err1, err2, err3)
		}
		if err := st.resetWrap(l, f, b); err != nil {
			return "", "", fmt.Sprintf("wrap_reset: %v", err)
		}
		return fmt.Sprintf("wrap_reset ok locked=%d fees=%d burned=%d", l, f, b), "", ""

	case "wrap":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("wrap bad args: %v", args)
		}
		owned, err1 := parsePRBool(args[0])
		amt, err2 := strconv.ParseUint(args[1], 10, 64)
		fp, err3 := strconv.ParseUint(args[2], 10, 64)
		bps, err4 := strconv.ParseUint(args[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("wrap parse: %v %v %v %v", err1, err2, err3, err4)
		}
		fee, net, bd, ld, vl, vf, vb, err := st.evalWrap(owned, amt, fp, bps)
		if err != nil {
			return "", "", fmt.Sprintf("wrap: %v", err)
		}
		if fee+net != amt {
			checkErr = fmt.Sprintf("wrap conservation fee(%d)+net(%d) != amt(%d)", fee, net, amt)
		}
		return fmt.Sprintf("wrap fee=%d net=%d burn=%d lock=%d v_locked=%d v_fees=%d v_burned=%d",
			fee, net, bd, ld, vl, vf, vb), checkErr, ""

	case "can_act":
		if len(args) != 7 {
			return "", "", fmt.Sprintf("can_act bad args: %v", args)
		}
		initFlag, err1 := parsePRBool(args[0])
		numG, err2 := strconv.ParseUint(args[1], 10, 64)
		halted, err3 := parsePRBool(args[2])
		ua, err4 := strconv.ParseUint(args[3], 10, 64)
		ud, err5 := strconv.ParseUint(args[4], 10, 64)
		fh, err6 := strconv.ParseUint(args[5], 10, 64)
		orchOK, err7 := parsePRBool(args[6])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil || err7 != nil {
			return "", "", fmt.Sprintf("can_act parse error in %v", args)
		}
		ok, err := st.evalCanAct(initFlag, numG, halted, ua, ud, fh, orchOK)
		if err != nil {
			return "", "", fmt.Sprintf("can_act: %v", err)
		}
		return "can_act " + bendBool(ok), "", ""

	case "br_reset":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("br_reset bad args: %v", args)
		}
		l, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("br_reset parse: %v", err)
		}
		if err := st.resetBridge(l); err != nil {
			return "", "", fmt.Sprintf("br_reset: %v", err)
		}
		return fmt.Sprintf("br_reset ok locked=%d", l), "", ""

	case "br_unwrap":
		if len(args) != 6 {
			return "", "", fmt.Sprintf("br_unwrap bad args: %v", args)
		}
		canAct, err1 := parsePRBool(args[0])
		txH, err2 := strconv.ParseUint(args[1], 10, 64)
		logI, err3 := strconv.ParseUint(args[2], 10, 64)
		regH, err4 := strconv.ParseUint(args[3], 10, 64)
		amt, err5 := strconv.ParseUint(args[4], 10, 64)
		owned, err6 := parsePRBool(args[5])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			return "", "", fmt.Sprintf("br_unwrap parse error in %v", args)
		}
		status, locked, err := st.evalBrUnwrap(canAct, txH, logI, regH, amt, owned)
		if err != nil {
			return "", "", fmt.Sprintf("br_unwrap: %v", err)
		}
		return fmt.Sprintf("br_unwrap %s locked=%d", status, locked), "", ""

	case "br_revoke":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("br_revoke bad args: %v", args)
		}
		txH, err1 := strconv.ParseUint(args[0], 10, 64)
		logI, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("br_revoke parse: %v %v", err1, err2)
		}
		status, locked, err := st.evalBrRevoke(txH, logI)
		if err != nil {
			return "", "", fmt.Sprintf("br_revoke: %v", err)
		}
		return fmt.Sprintf("br_revoke %s locked=%d", status, locked), "", ""

	case "br_redeem":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("br_redeem bad args: %v", args)
		}
		canAct, err1 := parsePRBool(args[0])
		txH, err2 := strconv.ParseUint(args[1], 10, 64)
		logI, err3 := strconv.ParseUint(args[2], 10, 64)
		fh, err4 := strconv.ParseUint(args[3], 10, 64)
		delay, err5 := strconv.ParseUint(args[4], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return "", "", fmt.Sprintf("br_redeem parse error in %v", args)
		}
		status, paid, locked, err := st.evalBrRedeem(canAct, txH, logI, fh, delay)
		if err != nil {
			return "", "", fmt.Sprintf("br_redeem: %v", err)
		}
		return fmt.Sprintf("br_redeem %s paid=%d locked=%d", status, paid, locked), "", ""

	case "tc_reset":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("tc_reset bad args: %v", args)
		}
		h, err1 := strconv.ParseUint(args[0], 10, 64)
		sh, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("tc_reset parse: %v %v", err1, err2)
		}
		if err := st.resetTC(h, sh); err != nil {
			return "", "", fmt.Sprintf("tc_reset: %v", err)
		}
		return fmt.Sprintf("tc_reset ok hash=%d start=%d", h, sh), "", ""

	case "tc_step":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("tc_step bad args: %v", args)
		}
		ph, err1 := strconv.ParseUint(args[0], 10, 64)
		dl, err2 := strconv.ParseUint(args[1], 10, 64)
		fh, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("tc_step parse: %v %v %v", err1, err2, err3)
		}
		status, ah, sh, err := st.evalTCStep(ph, dl, fh)
		if err != nil {
			return "", "", fmt.Sprintf("tc_step: %v", err)
		}
		return fmt.Sprintf("tc_step %s hash=%d start=%d", status, ah, sh), "", ""

	case "guardian_maj":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("guardian_maj bad args: %v", args)
		}
		votes, err1 := strconv.ParseUint(args[0], 10, 64)
		numG, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("guardian_maj parse: %v %v", err1, err2)
		}
		ok, err := st.evalGuardianMaj(votes, numG)
		if err != nil {
			return "", "", fmt.Sprintf("guardian_maj: %v", err)
		}
		return "guardian_maj " + bendBool(ok), "", ""

	case "liq_tuples":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("liq_tuples bad args: %v", args)
		}
		isDP, err1 := parsePRBool(args[0])
		znn, err2 := parseRWNatCSV(args[1])
		qsr, err3 := parseRWNatCSV(args[2])
		bps, err4 := strconv.ParseUint(args[3], 10, 64)
		mc, err5 := strconv.ParseUint(args[4], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return "", "", fmt.Sprintf("liq_tuples parse error in %v", args)
		}
		ok, err := st.evalLiqTuples(isDP, znn, qsr, bps, mc)
		if err != nil {
			return "", "", fmt.Sprintf("liq_tuples: %v", err)
		}
		return "liq_tuples " + bendBool(ok), "", ""

	case "liq_weight":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("liq_weight bad args: %v", args)
		}
		amt, err1 := strconv.ParseUint(args[0], 10, 64)
		months, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("liq_weight parse: %v %v", err1, err2)
		}
		valid, weighted, err := st.evalLiqWeight(amt, months)
		if err != nil {
			return "", "", fmt.Sprintf("liq_weight: %v", err)
		}
		return fmt.Sprintf("liq_weight valid=%s weighted=%d", bendBool(valid), weighted), "", ""

	case "liq_dist":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("liq_dist bad args: %v", args)
		}
		pool, err1 := strconv.ParseUint(args[0], 10, 64)
		ws, err2 := parseRWNatCSV(args[1])
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("liq_dist parse: %v %v", err1, err2)
		}
		shares, rem, err := st.evalLiqDist(pool, ws)
		if err != nil {
			return "", "", fmt.Sprintf("liq_dist: %v", err)
		}
		var sumShares uint64
		for _, s := range shares {
			sumShares += s
		}
		if sumShares+rem != pool {
			checkErr = fmt.Sprintf("liq_dist conservation sum(%d)+rem(%d) != pool(%d)", sumShares, rem, pool)
		}
		return fmt.Sprintf("liq_dist shares=%s rem=%d", formatRWNatCSV(shares), rem), checkErr, ""

	case "liq_legacy":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("liq_legacy bad args: %v", args)
		}
		due, err1 := strconv.ParseUint(args[0], 10, 64)
		lastEp, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("liq_legacy parse: %v %v", err1, err2)
		}
		nextLast, emitted, paid, skipped, err := st.evalLiqLegacy(due, lastEp)
		if err != nil {
			return "", "", fmt.Sprintf("liq_legacy: %v", err)
		}
		return fmt.Sprintf("liq_legacy last=%d blocks=%d paid=%d skipped=%d",
			nextLast, emitted, paid, skipped), "", ""

	case "liq_post":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("liq_post bad args: %v", args)
		}
		due, err1 := strconv.ParseUint(args[0], 10, 64)
		halted, err2 := parsePRBool(args[1])
		lastEp, err3 := strconv.ParseUint(args[2], 10, 64)
		pool, err4 := strconv.ParseUint(args[3], 10, 64)
		ws, err5 := parseRWNatCSV(args[4])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return "", "", fmt.Sprintf("liq_post parse error in %v", args)
		}
		nextLast, paid, skipped, userPaid, contractMinted, err := st.evalLiqPost(due, halted, lastEp, pool, ws)
		if err != nil {
			return "", "", fmt.Sprintf("liq_post: %v", err)
		}
		if due > 0 && userPaid+contractMinted != pool {
			checkErr = fmt.Sprintf("liq_post conservation user(%d)+contract(%d) != pool(%d)",
				userPaid, contractMinted, pool)
		}
		return fmt.Sprintf("liq_post last=%d paid=%d skipped=%d user=%d contract=%d",
			nextLast, paid, skipped, userPaid, contractMinted), checkErr, ""

	case "story":
		if len(args) != 0 {
			return "", "", fmt.Sprintf("story takes no args: %v", args)
		}
		ok, err := st.evalStory()
		if err != nil {
			return "", "", fmt.Sprintf("story: %v", err)
		}
		return "story " + bendBool(ok), "", ""

	default:
		return "", "", fmt.Sprintf("unknown bridge_swap command %q", cmd)
	}
}

// -----------------------------------------------------------------------------
// Scenario Runner (Exact spec/09 §4.2 bend-diff / bend-check / bend-unreadable)
// -----------------------------------------------------------------------------

type bridgeSwapScenario struct {
	name  string
	lines []string
}

func runBridgeSwapScenarios(t *testing.T, runner *bendRunner, scenarios []bridgeSwapScenario) (totalSteps, totalDiff int) {
	t.Helper()

	type scenarioSpan struct {
		name  string
		start int
		count int
	}

	st, err := newBridgeSwapNodeState()
	if err != nil {
		emitUnreadable(t, "bridge-swap-init", err.Error())
		return 0, 0
	}

	// Chunk strictly at scenario boundaries so stateful scenarios (swap, wrap,
	// bridge unwrap/redeem, TimeChallenge) never straddle a Bend batch split.
	idx := 0
	for idx < len(scenarios) {
		var (
			batchLines []string
			spans      []scenarioSpan
		)
		for idx < len(scenarios) {
			sc := scenarios[idx]
			extra := len(sc.lines)
			if len(spans) > 0 {
				extra++ // "reset_all" separator
			}
			if len(spans) > 0 && len(batchLines)+extra > maxBridgeSwapBatchLines {
				break
			}
			if len(spans) > 0 {
				batchLines = append(batchLines, "reset_all")
			}
			spans = append(spans, scenarioSpan{
				name:  sc.name,
				start: len(batchLines),
				count: len(sc.lines),
			})
			batchLines = append(batchLines, sc.lines...)
			idx++
		}

		modelOut, err := runner.runBridgeSwapTraceBatch(batchLines)
		if err != nil {
			emitUnreadable(t, "bridge-swap-batch", err.Error())
			return totalSteps, totalDiff
		}

		for _, sp := range spans {
			if err := st.resetAll(); err != nil {
				emitUnreadable(t, sp.name, fmt.Sprintf("reset: %v", err))
				continue
			}
			for i := 0; i < sp.count; i++ {
				lineIdx := sp.start + i
				line := batchLines[lineIdx]
				want := modelOut[lineIdx]
				got, chkErr, unreadErr := st.evalCommand(line)
				totalSteps++
				if unreadErr != "" {
					emitUnreadable(t, sp.name, unreadErr)
					break
				}
				if chkErr != "" {
					emitCheck(t, sp.name, i, chkErr)
				}
				if got != want {
					emitDiff(t, sp.name, got, want)
					totalDiff++
					break
				}
			}
		}
	}
	return totalSteps, totalDiff
}

// -----------------------------------------------------------------------------
// Written Scenarios Covering All 22 Laws & All 5 Go -overlay Faults (Step 4 & 5)
// -----------------------------------------------------------------------------

func writtenBridgeSwapScenarios() []bridgeSwapScenario {
	return []bridgeSwapScenario{
		// 1. Swap decay schedule boundaries & claim-once zeroing (Laws 1..4)
		//    Directly catches Fault #1 (`swap-decay-wrong-epoch-offset`).
		{
			name: "swap-decay-boundaries-and-claim-once",
			lines: []string{
				"swap_decay 0 250",
				"swap_decay 89 250",
				"swap_decay 90 250",
				"swap_decay 118 250",
				"swap_decay 119 250", // 90% (Fault #1 returns 100%!)
				"swap_decay 148 250",
				"swap_decay 149 250",
				"swap_decay 179 250",
				"swap_decay 209 250",
				"swap_decay 239 250",
				"swap_decay 269 250",
				"swap_decay 299 250",
				"swap_decay 329 250",
				"swap_decay 359 250",
				"swap_decay 388 250",
				"swap_decay 389 250", // 0% (Fault #1 returns 10%!)
				"swap_decay 420 250",
				"swap_seed 1 200 100",
				"swap_seed 2 300 150",
				"swap_seed 3 0 0",
				"swap_claim 1 118", // 100% -> 200, 100
				"swap_claim 1 118", // already claimed -> ErrMissing
				"swap_claim 2 119", // 90% -> 270, 135 (Fault #1 returns 300, 150!)
				"swap_claim 2 120", // already claimed -> ErrMissing
				"swap_claim 3 50",  // zero entry -> ErrMissing
				"swap_claim 99 50", // absent key -> ErrMissing
			},
		},

		// 2. Bridge WrapToken owned burn vs unowned lock & fee conservation (Laws 5..7)
		{
			name: "bridge-wrap-owned-vs-unowned-accounting",
			lines: []string{
				"wrap_reset 0 0 0",
				"wrap 1 100 5 100",  // owned: fee=5, net=95, burn=95, lock=0
				"wrap 1 137 7 100",  // owned non-divisible: fee=9, net=128, burn=128
				"wrap 1 50 100 100", // owned 100% fee: fee=50, net=0, burn=0
				"wrap 1 80 0 100",   // owned 0% fee: fee=0, net=80, burn=80
				"wrap_reset 25 10 0",
				"wrap 0 100 5 100", // unowned: fee=5, net=95, burn=0, lock=100, v_locked=125
				"wrap 0 137 7 100", // unowned: fee=9, net=128, burn=0, lock=137, v_locked=262
				"wrap 0 40 0 100",  // unowned 0% fee
			},
		},

		// 3. Bridge CanPerformAction readiness, halt & unhalt cooldown strict `<` (Laws 11..12)
		{
			name: "bridge-can-perform-action-and-cooldown",
			lines: []string{
				"can_act 0 5 0 10 5 20 1", // uninitialized bridge -> False
				"can_act 1 0 0 10 5 20 1", // 0 guardians -> False
				"can_act 1 4 0 10 5 20 1", // 4 guardians (< 5) -> False
				"can_act 1 5 1 10 5 20 1", // halted -> False
				"can_act 1 5 0 10 5 14 1", // before cooldown -> False
				"can_act 1 5 0 10 5 15 1", // exact ua+ud (strict <) -> False
				"can_act 1 5 0 10 5 16 1", // strictly after cooldown -> True
				"can_act 1 7 0 0 0 0 1",   // frontier == 0 == 0+0 -> False
				"can_act 1 7 0 0 0 1 1",   // frontier == 1 > 0+0 -> True
				"can_act 1 5 0 10 5 20 0", // orchestrator uninitialized -> False
			},
		},

		// 4. Bridge Unwrap composite uniqueness, Revoke & Redeem delay/vault/once (Laws 8..10, 21)
		//    Directly catches Fault #2 (`bridge-redeem-skips-delay-check`).
		{
			name: "bridge-unwrap-revoke-redeem-lifecycle",
			lines: []string{
				"br_reset 100",
				"br_unwrap 0 7 0 10 60 0", // halted -> ErrHalted
				"br_unwrap 1 7 0 10 0 0",  // zero amount -> ErrInvalidAmount
				"br_unwrap 1 7 0 10 60 0", // unowned unwrap (7, 0) -> Ok
				"br_unwrap 1 7 0 10 60 0", // duplicate (7, 0) -> ErrDuplicate
				"br_unwrap 1 7 1 10 50 0", // same txHash, different logIndex -> Ok
				"br_unwrap 1 8 0 10 80 1", // owned unwrap (8, 0) -> Ok
				"br_unwrap 1 9 0 10 30 0", // to be revoked -> Ok
				"br_redeem 0 7 0 20 5",    // halted -> ErrHalted
				"br_redeem 1 99 0 20 5",   // missing -> ErrMissing
				"br_redeem 1 7 0 10 5",    // frontier == reg (0 elapsed < 5) -> ErrDelayNotElapsed (Fault #2!)
				"br_redeem 1 7 0 14 5",    // frontier < reg+delay -> ErrDelayNotElapsed (Fault #2!)
				"br_redeem 1 7 0 15 5",    // exact reg+delay -> Ok (paid=60, locked=40)
				"br_redeem 1 7 0 20 5",    // already redeemed -> ErrAlreadyRedeemed
				"br_redeem 1 7 1 15 5",    // unowned 50 > locked 40 -> ErrInsufficientVault
				"br_redeem 1 8 0 14 5",    // owned early -> ErrDelayNotElapsed (Fault #2!)
				"br_redeem 1 8 0 15 5",    // owned due -> Ok (paid=80, locked still 40!)
				"br_revoke 99 0",          // missing -> ErrMissing
				"br_revoke 9 0",           // active -> Ok
				"br_redeem 1 9 0 25 5",    // revoked -> ErrRevoked
			},
		},

		// 5. Two-step governance TimeChallenge strict `<` & paramsHash reset (Laws 13..14)
		//    Directly catches Fault #3 (`bridge-time-challenge-allows-equal-height`).
		{
			name: "time-challenge-strict-lt-and-restart",
			lines: []string{
				"tc_reset 0 0",
				"tc_step 10 5 20", // first call -> Started (hash=10, start=20)
				"tc_step 10 5 19", // before start -> NotDue
				"tc_step 10 5 24", // start+4 -> NotDue
				"tc_step 10 5 25", // EXACT start+delay (20+5==25) -> NotDue (Fault #3 executes!)
				"tc_step 10 5 26", // strictly after (26>25) -> Executed (hash=0, start=20)
				"tc_step 10 5 27", // cleared hash -> restarts (hash=10, start=27)
				"tc_step 11 5 40", // changed paramsHash -> restarts (hash=11, start=40)
				"tc_step 11 5 45", // EXACT 40+5==45 -> NotDue (Fault #3 executes!)
				"tc_step 11 5 46", // strictly after -> Executed (hash=0, start=40)
				"tc_step 12 0 50", // zero delay starts at 50
				"tc_step 12 0 50", // EXACT 50+0==50 -> NotDue (Fault #3 executes!)
				"tc_step 12 0 51", // 51 > 50+0 -> Executed
			},
		},

		// 6. Guardian Emergency strict majority (votes > N/2, ties rejected) (Law 15)
		{
			name: "guardian-emergency-strict-majority",
			lines: []string{
				"guardian_maj 0 0",
				"guardian_maj 4 4", // < 5 guardians -> False
				"guardian_maj 0 5",
				"guardian_maj 2 5", // 2 <= 5/2 -> False
				"guardian_maj 3 5", // 3 > 5/2 -> True
				"guardian_maj 5 5",
				"guardian_maj 3 6", // exact tie 3 == 6/2 -> False
				"guardian_maj 4 6", // 4 > 6/2 -> True
				"guardian_maj 3 7", // 3 <= 7/2 -> False
				"guardian_maj 4 7", // 4 > 7/2 -> True
				"guardian_maj 4 8", // exact tie 4 == 8/2 -> False
				"guardian_maj 5 8", // 5 > 8/2 -> True
			},
		},

		// 7. Liquidity SetTokenTuple post-DP exact bps vs pre-DP uint32 wrap (Law 16)
		//    Directly catches Fault #4 (`liquidity-post-dp-skips-10000-bps-check`).
		{
			name: "liquidity-tuples-pre-dp-wrap-vs-post-dp-exact",
			lines: []string{
				"liq_tuples 0 - - 100 256",
				"liq_tuples 1 - - 100 256",
				"liq_tuples 0 60,40 50,50 100 256",
				"liq_tuples 1 60,40 50,50 100 256",
				"liq_tuples 0 60,30 50,50 100 256",
				"liq_tuples 1 60,30 50,50 100 256",
				"liq_tuples 0 200,156 100,0 100 256",       // pre-DP wraps mod 256 -> True
				"liq_tuples 1 200,156 100,0 100 256",       // post-DP rejects ZNN wrap -> False (Fault #4 returns True!)
				"liq_tuples 1 100,0 200,156 100 256",       // post-DP rejects QSR wrap -> False (Fault #4 returns True!)
				"liq_tuples 0 150,150,56 40,40,20 100 256", // 3-tuple wrap pre-DP -> True
				"liq_tuples 1 150,150,56 40,40,20 100 256", // 3-tuple wrap post-DP -> False (Fault #4 returns True!)
			},
		},

		// 8. Liquidity linear 1x..12x stake weights & pro-rata distribution conservation (Laws 17..18)
		{
			name: "liquidity-stake-weights-and-distribution",
			lines: []string{
				"liq_weight 100 0",
				"liq_weight 100 1",
				"liq_weight 100 6",
				"liq_weight 100 12",
				"liq_weight 100 13",
				"liq_weight 75 15",
				"liq_dist 100 -",
				"liq_dist 100 0,0",
				"liq_dist 0 10,20",
				"liq_dist 100 50,50",
				"liq_dist 100 1,1,1",
				"liq_dist 137 10,20,30",
				"liq_dist 250 13,29,47",
			},
		},

		// 9. Legacy Liquidity.Update() 11th-epoch skip vs post-spork 1-epoch cap (Laws 19..20)
		//    Directly catches Fault #5 (`liquidity-legacy-update-skips-11th-quirk`).
		{
			name: "liquidity-legacy-11th-skip-and-post-spork-cap",
			lines: []string{
				"liq_legacy 0 0",
				"liq_legacy 1 0",
				"liq_legacy 5 3",
				"liq_legacy 10 0",
				"liq_legacy 11 0", // 11th epoch skipped! (Fault #5 gives last=10 skipped=0!)
				"liq_legacy 12 0", // 11th epoch skipped! (Fault #5 gives last=10 skipped=0!)
				"liq_legacy 15 4", // last=15 blocks=20 paid=10 skipped=1
				"liq_post 0 0 3 100 20,30",
				"liq_post 1 0 3 100 20,30",
				"liq_post 5 0 3 100 1,1,1",
				"liq_post 1 1 3 100 20,30", // halted -> user=0, contract=100
				"liq_post 8 1 3 175 10,20", // halted + multi-due -> caps at 1 epoch
				"liq_post 3 0 0 120 -",     // empty stakers -> user=0, contract=120
			},
		},

		// 10. Cross-subsystem unowned wrap+unwrap+redeem vault conservation & full story (Laws 21..22)
		{
			name: "cross-subsystem-vault-conservation-and-story",
			lines: []string{
				"wrap_reset 40 0 0",
				"wrap 0 60 5 100",         // unowned wrap locks full 60 -> v_locked=100
				"br_reset 100",            // match vault locked=100
				"br_unwrap 1 11 0 5 60 0", // unwrap 60
				"br_redeem 1 11 0 9 5",    // early -> ErrDelayNotElapsed
				"br_redeem 1 11 0 10 5",   // exact due -> restores locked=40
				"br_unwrap 1 12 0 10 41 0",
				"br_redeem 1 12 0 15 5", // over-vault (41 > 40) -> ErrInsufficientVault
				"story",
			},
		},
	}
}

// -----------------------------------------------------------------------------
// Deterministic Randomized Differential Scenarios (Step 4)
// -----------------------------------------------------------------------------

func randomBridgeSwapScenarios(count int, seed int64) []bridgeSwapScenario {
	if count <= 0 {
		return nil
	}
	rng := rand.New(rand.NewSource(seed))
	out := make([]bridgeSwapScenario, 0, count)

	for i := 0; i < count; i++ {
		var lines []string

		// 1. Swap decay & claim-once
		ep1 := uint64(rng.Intn(410))
		ep2 := uint64(rng.Intn(410))
		zAmt := uint64(1 + rng.Intn(250))
		qAmt := uint64(rng.Intn(250))
		kid := uint64(1 + rng.Intn(8))
		lines = append(lines,
			fmt.Sprintf("swap_decay %d %d", ep1, zAmt),
			fmt.Sprintf("swap_seed %d %d %d", kid, zAmt, qAmt),
			fmt.Sprintf("swap_claim %d %d", kid, ep1),
			fmt.Sprintf("swap_claim %d %d", kid, ep2),
		)

		// 2. Bridge wrap owned & unowned
		wAmt := uint64(1 + rng.Intn(200))
		wFeePct := uint64(rng.Intn(101))
		wOwned := rng.Intn(2)
		lines = append(lines,
			fmt.Sprintf("wrap_reset %d %d %d", rng.Intn(50), rng.Intn(20), rng.Intn(30)),
			fmt.Sprintf("wrap %d %d %d 100", wOwned, wAmt, wFeePct),
			fmt.Sprintf("wrap %d %d %d 100", 1-wOwned, 1+rng.Intn(150), rng.Intn(101)),
		)

		// 3. CanPerformAction & Guardian majority
		ua := uint64(rng.Intn(30))
		ud := uint64(rng.Intn(15))
		fh := ua + ud + uint64(rng.Intn(3))
		if rng.Intn(2) == 0 && ua+ud > 0 {
			fh = ua + ud - uint64(rng.Intn(2))
		}
		numG := uint64(3 + rng.Intn(7)) // 3..9
		votes := uint64(rng.Intn(int(numG) + 1))
		lines = append(lines,
			fmt.Sprintf("can_act %d %d %d %d %d %d %d",
				rng.Intn(2), numG, rng.Intn(2), ua, ud, fh, rng.Intn(2)),
			fmt.Sprintf("guardian_maj %d %d", votes, numG),
		)

		// 4. Bridge unwrap / revoke / redeem
		initLocked := uint64(20 + rng.Intn(120))
		uAmt := uint64(1 + rng.Intn(100))
		regH := uint64(5 + rng.Intn(20))
		delay := uint64(1 + rng.Intn(10))
		uOwned := rng.Intn(2)
		lines = append(lines,
			fmt.Sprintf("br_reset %d", initLocked),
			fmt.Sprintf("br_unwrap 1 1 0 %d %d %d", regH, uAmt, uOwned),
			fmt.Sprintf("br_unwrap 1 1 0 %d %d %d", regH, uAmt, uOwned),
			fmt.Sprintf("br_unwrap 1 1 1 %d %d %d", regH, 1+rng.Intn(40), 1-uOwned),
			fmt.Sprintf("br_redeem 1 1 0 %d %d", regH+delay-1, delay),
			fmt.Sprintf("br_redeem 1 1 0 %d %d", regH+delay, delay),
			fmt.Sprintf("br_redeem 1 1 0 %d %d", regH+delay+2, delay),
			"br_revoke 1 1",
			fmt.Sprintf("br_redeem 1 1 1 %d %d", regH+delay+5, delay),
		)

		// 5. TimeChallenge strict `<` & restart
		tcH1 := uint64(1 + rng.Intn(50))
		tcH2 := tcH1 + 1
		tcStart := uint64(10 + rng.Intn(30))
		tcDelay := uint64(rng.Intn(10))
		lines = append(lines,
			"tc_reset 0 0",
			fmt.Sprintf("tc_step %d %d %d", tcH1, tcDelay, tcStart),
			fmt.Sprintf("tc_step %d %d %d", tcH1, tcDelay, tcStart+tcDelay),
			fmt.Sprintf("tc_step %d %d %d", tcH1, tcDelay, tcStart+tcDelay+1),
			fmt.Sprintf("tc_step %d %d %d", tcH2, tcDelay, tcStart+tcDelay+2),
		)

		// 6. Liquidity tuples (valid & wrapping), weights, dist, legacy & post-spork update
		dpFlag := rng.Intn(2)
		if rng.Intn(2) == 0 {
			a := uint64(rng.Intn(101))
			b := 100 - a
			c := uint64(rng.Intn(101))
			d := 100 - c
			lines = append(lines, fmt.Sprintf("liq_tuples %d %d,%d %d,%d 100 256", dpFlag, a, b, c, d))
		} else {
			// Wrapping pair summing to 356 ≡ 100 (mod 256) with both < 256.
			a := uint64(101 + rng.Intn(155))
			b := 356 - a
			lines = append(lines, fmt.Sprintf("liq_tuples %d %d,%d 100,0 100 256", dpFlag, a, b))
		}
		months := uint64(rng.Intn(15))
		pool := uint64(rng.Intn(200))
		w1 := uint64(rng.Intn(50))
		w2 := uint64(rng.Intn(50))
		due := uint64(rng.Intn(16))
		lastEp := uint64(rng.Intn(6))
		lines = append(lines,
			fmt.Sprintf("liq_weight %d %d", 1+rng.Intn(100), months),
			fmt.Sprintf("liq_dist %d %d,%d", pool, w1, w2),
			fmt.Sprintf("liq_legacy %d %d", due, lastEp),
			fmt.Sprintf("liq_post %d %d %d %d %d,%d", due, rng.Intn(2), lastEp, pool, w1, w2),
		)

		out = append(out, bridgeSwapScenario{
			name:  fmt.Sprintf("random-%02d", i),
			lines: lines,
		})
	}
	return out
}

// TestBendBridgeSwap runs Step 4 (written + BEND_RANDOM differential scenarios)
// and Step 5 (BEND_RANDOM=0 under go test -overlay fault injection) comparing
// production swap, bridge, liquidity, and abi_common.TimeChallenge against
// test/bend/bridge_swap/trace.bend.
func TestBendBridgeSwap(t *testing.T) {
	runner, err := newBendRunner()
	if err != nil {
		emitUnreadable(t, "setup", err.Error())
		return
	}

	randomCount, err := parseEnvInt("BEND_RANDOM", defaultRandomCount)
	if err != nil || randomCount < 0 {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_RANDOM: %v", err))
		return
	}
	seed, err := parseEnvInt64("BEND_SEED", bridgeSwapDefaultRandomSeed)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := writtenBridgeSwapScenarios()
	scenarios = append(scenarios, randomBridgeSwapScenarios(randomCount, seed)...)

	steps, diff := runBridgeSwapScenarios(t, runner, scenarios)
	t.Logf("bridge_swap differential: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, randomCount, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Exhaustive Sequence Enumeration (TestBendBridgeSwapExhaustive)
// -----------------------------------------------------------------------------

type bsExState struct {
	step uint64
}

type bsExAction struct {
	name  string
	build func(st bsExState) ([]string, bsExState)
}

func bridgeSwapAlphabet() []bsExAction {
	return []bsExAction{
		{
			name: "swap_decay_and_claim",
			build: func(st bsExState) ([]string, bsExState) {
				st.step++
				ep := uint64(118 + st.step%2)
				if st.step%3 == 0 {
					ep = 389
				}
				return []string{
					fmt.Sprintf("swap_decay %d 200", ep),
					fmt.Sprintf("swap_seed %d 150 90", st.step),
					fmt.Sprintf("swap_claim %d %d", st.step, ep),
					fmt.Sprintf("swap_claim %d %d", st.step, ep),
				}, st
			},
		},
		{
			name: "bridge_wrap_accounting",
			build: func(st bsExState) ([]string, bsExState) {
				st.step++
				return []string{
					fmt.Sprintf("wrap_reset %d 0 0", st.step*10),
					fmt.Sprintf("wrap 1 %d 5 100", 80+st.step*10),
					fmt.Sprintf("wrap 0 %d 10 100", 60+st.step*10),
				}, st
			},
		},
		{
			name: "bridge_can_act_cooldown",
			build: func(st bsExState) ([]string, bsExState) {
				st.step++
				return []string{
					fmt.Sprintf("can_act 1 %d 0 10 5 15 1", 4+st.step%2),
					"can_act 1 5 0 10 5 16 1",
					"can_act 1 5 1 10 5 25 1",
				}, st
			},
		},
		{
			name: "bridge_unwrap_redeem_revoke",
			build: func(st bsExState) ([]string, bsExState) {
				st.step++
				tx := 10 + st.step
				return []string{
					"br_reset 100",
					fmt.Sprintf("br_unwrap 1 %d 0 10 60 0", tx),
					fmt.Sprintf("br_unwrap 1 %d 0 10 60 0", tx),
					fmt.Sprintf("br_redeem 1 %d 0 14 5", tx),
					fmt.Sprintf("br_redeem 1 %d 0 15 5", tx),
					fmt.Sprintf("br_redeem 1 %d 0 20 5", tx),
					fmt.Sprintf("br_unwrap 1 %d 1 10 25 1", tx),
					fmt.Sprintf("br_revoke %d 1", tx),
					fmt.Sprintf("br_redeem 1 %d 1 20 5", tx),
				}, st
			},
		},
		{
			name: "time_challenge_strict_lt",
			build: func(st bsExState) ([]string, bsExState) {
				st.step++
				h := 20 + st.step
				return []string{
					"tc_reset 0 0",
					fmt.Sprintf("tc_step %d 5 10", h),
					fmt.Sprintf("tc_step %d 5 15", h),
					fmt.Sprintf("tc_step %d 5 16", h),
					fmt.Sprintf("tc_step %d 5 17", h+1),
				}, st
			},
		},
		{
			name: "guardian_strict_majority",
			build: func(st bsExState) ([]string, bsExState) {
				st.step++
				return []string{
					"guardian_maj 2 5",
					"guardian_maj 3 5",
					"guardian_maj 3 6",
					"guardian_maj 4 6",
				}, st
			},
		},
		{
			name: "liq_tuples_weights_dist",
			build: func(st bsExState) ([]string, bsExState) {
				st.step++
				return []string{
					"liq_tuples 0 200,156 100,0 100 256",
					"liq_tuples 1 200,156 100,0 100 256",
					"liq_tuples 1 60,40 50,50 100 256",
					fmt.Sprintf("liq_weight 50 %d", 1+st.step%13),
					fmt.Sprintf("liq_dist %d 10,20,30", 90+st.step*11),
				}, st
			},
		},
		{
			name: "liq_legacy_and_post_update",
			build: func(st bsExState) ([]string, bsExState) {
				st.step++
				return []string{
					fmt.Sprintf("liq_legacy 12 %d", st.step%3),
					fmt.Sprintf("liq_legacy 5 %d", st.step%3),
					fmt.Sprintf("liq_post 4 0 %d 100 1,1,1", st.step%3),
					fmt.Sprintf("liq_post 4 1 %d 100 1,1,1", st.step%3),
				}, st
			},
		},
	}
}

func buildBridgeSwapExhaustiveShard(alphabet []bsExAction, depth, totalShards, shard int) ([]bridgeSwapScenario, string) {
	var scenarios []bridgeSwapScenario
	hasher := sha256.New()
	seqIdx := 0

	var dfs func(targetLen int, path []int)
	dfs = func(targetLen int, path []int) {
		if len(path) == targetLen {
			idx := seqIdx
			seqIdx++
			if idx%totalShards != shard {
				return
			}
			names := make([]string, len(path))
			var lines []string
			st := bsExState{}
			for i, actIdx := range path {
				act := alphabet[actIdx]
				names[i] = act.name
				var stepLines []string
				stepLines, st = act.build(st)
				lines = append(lines, stepLines...)
			}
			seqName := strings.Join(names, "/")
			hasher.Write([]byte(seqName))
			hasher.Write([]byte{'\n'})
			scenarios = append(scenarios, bridgeSwapScenario{
				name:  seqName,
				lines: lines,
			})
			return
		}
		for i := range alphabet {
			dfs(targetLen, append(path, i))
		}
	}

	for length := 1; length <= depth; length++ {
		dfs(length, make([]int, 0, length))
	}
	return scenarios, hex.EncodeToString(hasher.Sum(nil))
}

// TestBendBridgeSwapExhaustive runs Step 6 sharded exhaustive sequence
// comparison up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact
// summary line validated by test/bend/summary.py. Returns cleanly without
// skipping when BEND_DEPTH is unset or 0.
func TestBendBridgeSwapExhaustive(t *testing.T) {
	depth, err := parseEnvInt("BEND_DEPTH", 0)
	if err != nil || depth < 0 {
		emitUnreadable(t, "exhaustive-setup", fmt.Sprintf("invalid BEND_DEPTH: %v", err))
		return
	}
	if depth == 0 {
		return
	}

	totalShards, err := parseEnvInt("BEND_SHARDS", 1)
	if err != nil || totalShards <= 0 {
		emitUnreadable(t, "exhaustive-setup", fmt.Sprintf("invalid BEND_SHARDS: %v", err))
		return
	}
	shard, err := parseEnvInt("BEND_SHARD", 0)
	if err != nil || shard < 0 || shard >= totalShards {
		emitUnreadable(t, "exhaustive-setup", fmt.Sprintf("invalid BEND_SHARD=%d for BEND_SHARDS=%d", shard, totalShards))
		return
	}

	runner, err := newBendRunner()
	if err != nil {
		emitUnreadable(t, "exhaustive-setup", err.Error())
		return
	}

	alphabet := bridgeSwapAlphabet()
	scenarios, namesDigest := buildBridgeSwapExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runBridgeSwapScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
