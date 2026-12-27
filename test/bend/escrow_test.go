//go:build bendrules

package bend_test

import (
	"crypto/ed25519"
	"crypto/sha256"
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

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/htlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

const maxEscrowBatchLines = 400

var errEscrowDescendantFailed = errors.New("escrow descendant transfer failed")

// -----------------------------------------------------------------------------
// Deterministic Addresses, IDs, Preimages & Real Cryptographic Keys
// -----------------------------------------------------------------------------

func escrowAddr(id uint64, isUser bool) types.Address {
	if id == 0 {
		return types.ZeroAddress
	}
	var a types.Address
	if isUser {
		a[0] = 0x00
	} else {
		a[0] = 0x01
	}
	a[1] = 0xee
	binary.BigEndian.PutUint64(a[12:20], id)
	return a
}

func escrowUserAddr(id uint64) types.Address {
	return escrowAddr(id, true)
}

func escrowAddrToID(a types.Address) uint64 {
	if a == types.ZeroAddress {
		return 0
	}
	return binary.BigEndian.Uint64(a[12:20])
}

func escrowEntryHash(domain string, id uint64) types.Hash {
	return types.Hash(sha256.Sum256([]byte(fmt.Sprintf("go-zenon-v1-bend-escrow-%s-%d", domain, id))))
}

// escrowPreimage builds a deterministic byte slice of exact length preimageLen
// bound to tag, used for real SHA3-256 / SHA-256 HTLC locks and unlocks.
func escrowPreimage(preimageLen, tag uint64) []byte {
	out := make([]byte, preimageLen)
	if preimageLen == 0 {
		return out
	}
	var seed [16]byte
	binary.BigEndian.PutUint64(seed[0:8], preimageLen)
	binary.BigEndian.PutUint64(seed[8:16], tag)
	var block [32]byte
	for off := uint64(0); off < preimageLen; off += 32 {
		var in [24]byte
		copy(in[0:16], seed[:])
		binary.BigEndian.PutUint64(in[16:24], off)
		block = sha256.Sum256(in[:])
		copy(out[off:], block[:])
	}
	return out
}

func escrowCanonicalPreimageLen(keyMaxSize uint64) uint64 {
	if keyMaxSize < 32 {
		return keyMaxSize
	}
	return 32
}

func escrowEd25519Key(tag uint64) (ed25519.PublicKey, ed25519.PrivateKey) {
	sum := sha256.Sum256([]byte(fmt.Sprintf("go-zenon-v1-bend-escrow-ed25519-%d", tag)))
	priv := ed25519.NewKeyFromSeed(sum[:ed25519.SeedSize])
	return priv.Public().(ed25519.PublicKey), priv
}

func escrowSecpScalar(tag uint64) [32]byte {
	sum := sha256.Sum256([]byte(fmt.Sprintf("go-zenon-v1-bend-escrow-secp-%d", tag)))
	// Clear top nibble so scalar is strictly in (0, secp256k1.n).
	sum[0] &= 0x0f
	if sum[31] == 0 {
		sum[31] = 1
	}
	return sum
}

func escrowBuildPointLock(pt, lockLen, tag uint64) ([]byte, error) {
	switch pt {
	case uint64(ptlc.PointTypeEd25519):
		if lockLen != 32 {
			return make([]byte, lockLen), nil
		}
		pub, _ := escrowEd25519Key(tag)
		return append([]byte(nil), pub...), nil

	case uint64(ptlc.PointTypeBIP340):
		if lockLen != 32 {
			return make([]byte, lockLen), nil
		}
		d := escrowSecpScalar(tag)
		xOnly, err := crypto.BIP340Pubkey(d[:])
		if err != nil {
			return nil, err
		}
		return append([]byte(nil), xOnly[:]...), nil

	case uint64(ptlc.PointTypeSecp256k1Point):
		if lockLen != 33 {
			return make([]byte, lockLen), nil
		}
		k := escrowSecpScalar(tag)
		comp33, err := crypto.ScalarBaseMultCompressed(k)
		if err != nil {
			return nil, err
		}
		return append([]byte(nil), comp33[:]...), nil

	default:
		return make([]byte, lockLen), nil
	}
}

func escrowErrName(err error) string {
	switch {
	case err == nil:
		return "None"
	case errors.Is(err, vmerr.ErrInvalidHashType):
		return "ErrInvalidHashType"
	case errors.Is(err, vmerr.ErrInvalidHashDigest):
		return "ErrInvalidHashDigest"
	case errors.Is(err, vmerr.ErrInvalidTokenOrAmount):
		return "ErrInvalidTokenOrAmount"
	case errors.Is(err, vmerr.ErrInvalidExpirationTime):
		return "ErrInvalidExpirationTime"
	case errors.Is(err, vmerr.ErrDataNonExistent):
		return "ErrDataNonExistent"
	case errors.Is(err, vmerr.ErrNotUnique):
		return "ErrNotUnique"
	case errors.Is(err, vmerr.ErrPermissionDenied):
		return "ErrPermissionDenied"
	case errors.Is(err, vmerr.ErrExpired):
		return "ErrExpired"
	case errors.Is(err, vmerr.ErrReclaimNotDue):
		return "ErrReclaimNotDue"
	case errors.Is(err, vmerr.ErrRevokeNotDue):
		return "ErrRevokeNotDue"
	case errors.Is(err, vmerr.ErrInvalidPreimage):
		return "ErrInvalidPreimage"
	case errors.Is(err, vmerr.ErrInvalidPointType):
		return "ErrInvalidPointType"
	case errors.Is(err, vmerr.ErrInvalidPointLock):
		return "ErrInvalidPointLock"
	case errors.Is(err, vmerr.ErrInvalidDestination):
		return "ErrInvalidDestination"
	case errors.Is(err, vmerr.ErrInvalidPointSignature):
		return "ErrInvalidPointSignature"
	case errors.Is(err, vmerr.ErrInvalidPointScalar):
		return "ErrInvalidPointScalar"
	case errors.Is(err, vmerr.ErrReclaimSignatureRequired):
		return "ErrReclaimSignatureRequired"
	case errors.Is(err, vmerr.ErrNoReclaimLock):
		return "ErrNoReclaimLock"
	case errors.Is(err, vmerr.ErrInvalidStakingPeriod):
		return "ErrInvalidStakingPeriod"
	case errors.Is(err, vmerr.ErrStakeAlreadyRevoked):
		return "ErrStakeAlreadyRevoked"
	case errors.Is(err, errEscrowDescendantFailed):
		return "ErrDescendantFailed"
	default:
		return fmt.Sprintf("Unexpected(%v)", err)
	}
}

func escrowParseBool(s string) bool {
	return s == "1" || s == "true" || s == "True"
}

func escrowParseU64(s string) (uint64, error) {
	return strconv.ParseUint(s, 10, 64)
}

// -----------------------------------------------------------------------------
// Bend Trace Batch Runner (test/bend/escrow/trace.bend)
// -----------------------------------------------------------------------------

func (r *bendRunner) runEscrowTraceBatch(lines []string) ([]string, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	tmpDir, err := os.MkdirTemp("", "go-zenon-bend-escrow-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir for escrow trace: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("chmod temp dir for escrow trace: %w", err)
	}

	tracePath := filepath.Join(tmpDir, "commands.txt")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(tracePath, []byte(content), 0o644); err != nil {
		return nil, fmt.Errorf("write escrow trace file: %w", err)
	}

	var cmd *exec.Cmd
	if r.mode == "native" {
		cmd = exec.Command(r.bendBin, "test/bend/escrow/trace.bend", "file", tracePath)
		cmd.Dir = r.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", r.repoRoot+":/work:ro",
			"-v", tmpDir+":/trace:ro",
			r.image,
			"test/bend/escrow/trace.bend", "file", "/trace/commands.txt",
		)
	}

	raw, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("bend escrow trace failed (%s): %v\n%s", r.mode, err, string(raw))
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
		return nil, fmt.Errorf("bend escrow trace produced %d lines for %d commands:\n%s",
			len(out), len(lines), string(raw))
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Live Production Escrow State Over MomentumStore + AccountVmContext +
// Real HTLC / PTLC / Stake / Plasma Contracts & Supervisor VM Rollback
// -----------------------------------------------------------------------------

type escrowPtlcKeyMeta struct {
	pointType    uint64
	pointLockTag uint64
	hasReclaim   bool
	reclaimPT    uint64
	reclaimTag   uint64
}

type escrowNodeState struct {
	ov       *storage.FlatOverlay
	ms       *chain.MomentumStore
	params   *common.ProtocolParams
	vm       *supervisor.VM
	ptlcMeta map[uint64]escrowPtlcKeyMeta

	totIn   uint64
	totPaid uint64
	totRef  uint64
}

func newEscrowNodeState() (*escrowNodeState, error) {
	st := &escrowNodeState{}
	if err := st.resetAll(); err != nil {
		return nil, err
	}
	return st, nil
}

func (st *escrowNodeState) resetAll() error {
	st.params = common.AlphanetParams()
	st.ov = storage.NewFlatOverlay(nil, nil, nil)
	st.ms = chain.NewMomentumStoreOverlay(st.ov, nil, nil)
	st.vm = supervisor.NewVM(supervisor.NewFullRegistry(st.params))
	st.ptlcMeta = make(map[uint64]escrowPtlcKeyMeta, 16)
	st.totIn = 0
	st.totPaid = 0
	st.totRef = 0

	// Seed DynamicPlasmaSpork activated at EnforcementHeight = 2 in SporkContract
	// storage so real AccountVmContext.IsSporkActive(DynamicPlasmaSpork) toggles
	// cleanly via SporkHeight = 1 (pre-DP) vs SporkHeight = 2 (post-DP).
	if err := lgSeedSpork(st.ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 2); err != nil {
		return fmt.Errorf("seed DynamicPlasmaSpork: %w", err)
	}
	return nil
}

func (st *escrowNodeState) newCtx(
	contractAddr types.Address,
	frontierH, nowUnix uint64,
	dpActive bool,
	params *common.ProtocolParams,
) *supervisor.AccountVmContext {
	if params == nil {
		params = st.params
	}
	sporkHeight := uint64(1)
	if dpActive {
		sporkHeight = 2
	}
	return supervisor.NewAccountVmContext(supervisor.AccountVmContextConfig{
		Address:       contractAddr,
		MomentumStore: st.ms,
		FrontierMomentum: &nom.Momentum{
			ChainIdentifier: params.ChainIdentifier(),
			Height:          frontierH,
			TimestampUnix:   nowUnix,
		},
		SporkHeight: sporkHeight,
		Params:      params,
	})
}

func (st *escrowNodeState) commitAccountPatch(addr types.Address, patch *storage.Patch) error {
	if patch == nil || patch.Len() == 0 {
		return nil
	}
	prefix := chain.AccountStorePrefix(addr)
	for _, e := range patch.Entries() {
		fullKey := make([]byte, len(prefix)+len(e.Key))
		copy(fullKey, prefix[:])
		copy(fullKey[len(prefix):], e.Key)
		if e.Deleted {
			st.ov.Delete(fullKey)
		} else {
			st.ov.Put(fullKey, e.Value)
		}
	}
	return nil
}

func (st *escrowNodeState) vaultBalanceU64(addr types.Address, zts types.ZenonTokenStandard) (uint64, error) {
	bal, err := st.ms.GetAccountStore(addr).GetBalance(zts)
	if err != nil {
		return 0, err
	}
	u, ok := bal.Uint64()
	if !ok {
		return 0, fmt.Errorf("vault balance overflow uint64: %s", bal)
	}
	return u, nil
}

type escrowExecOutcome struct {
	ok        bool
	err       error
	recipient uint64
	payout    uint64
	refund    uint64
}

// execContractCall executes a real embedded contract method through
// ValidateSendBlock + AccountVmContext.Save/Reset + ReceiveBlock +
// VM.ApplyTransfer for emitted ContractSend descendants.
func (st *escrowNodeState) execContractCall(
	contractAddr types.Address,
	method abi_common.EmbeddedMethod,
	sendBlock *nom.AccountBlock,
	sentAmt uint64,
	sentZTS types.ZenonTokenStandard,
	frontierH, nowUnix uint64,
	dpActive bool,
	params *common.ProtocolParams,
	descOK bool,
	dupCheck func(*supervisor.AccountVmContext) error,
) (escrowExecOutcome, error) {
	st.totIn += sentAmt

	workSend := sendBlock.Copy()
	if err := method.ValidateSendBlock(workSend); err != nil {
		st.totRef += sentAmt
		return escrowExecOutcome{ok: false, err: err, refund: sentAmt}, nil
	}

	vmCtx := st.newCtx(contractAddr, frontierH, nowUnix, dpActive, params)
	if sentAmt > 0 {
		if err := vmCtx.AddBalance(sentZTS, common.FromUint64(sentAmt)); err != nil {
			return escrowExecOutcome{}, err
		}
	}
	vmCtx.Save()

	// Check synthetic ID uniqueness after ValidateSendBlock / before ReceiveBlock
	// ONLY when ReceiveBlock itself passes its expiry/argument checks: run
	// ReceiveBlock first on a Save/Reset probe or check dupCheck after ReceiveBlock!
	var dupErr error
	if dupCheck != nil {
		dupErr = dupCheck(vmCtx)
	}

	emitted, err := method.ReceiveBlock(vmCtx, sendBlock)
	if err != nil {
		vmCtx.Reset()
		st.totRef += sentAmt
		return escrowExecOutcome{ok: false, err: err, refund: sentAmt}, nil
	}
	if dupErr != nil {
		vmCtx.Reset()
		st.totRef += sentAmt
		return escrowExecOutcome{ok: false, err: dupErr, refund: sentAmt}, nil
	}

	var recipient uint64
	var payout uint64
	if len(emitted) > 0 {
		if !descOK {
			// Exercise real VM.ApplyTransfer failure on an empty overlay + real vmCtx.Reset() rollback!
			emptyOv := storage.NewFlatOverlay(nil, nil, nil)
			emptyCtx := supervisor.NewAccountVmContext(supervisor.AccountVmContextConfig{
				Address: contractAddr,
				Overlay: emptyOv,
				Params:  params,
			})
			if err := st.vm.ApplyTransfer(emptyCtx, emitted[0]); err == nil && !emitted[0].Amount.IsZero() {
				return escrowExecOutcome{}, errors.New("expected ApplyTransfer failure on empty overlay")
			}
			vmCtx.Reset()
			st.totRef += sentAmt
			return escrowExecOutcome{ok: false, err: errEscrowDescendantFailed, refund: sentAmt}, nil
		}

		for _, desc := range emitted {
			if err := st.vm.ApplyTransfer(vmCtx, desc); err != nil {
				vmCtx.Reset()
				st.totRef += sentAmt
				return escrowExecOutcome{ok: false, err: errEscrowDescendantFailed, refund: sentAmt}, nil
			}
			u, ok := desc.Amount.Uint64()
			if !ok {
				return escrowExecOutcome{}, fmt.Errorf("descendant payout overflow uint64: %s", desc.Amount)
			}
			recipient = escrowAddrToID(desc.ToAddress)
			payout += u
		}
	}

	if err := st.commitAccountPatch(contractAddr, vmCtx.Changes()); err != nil {
		return escrowExecOutcome{}, err
	}
	st.totPaid += payout
	return escrowExecOutcome{
		ok:        true,
		err:       nil,
		recipient: recipient,
		payout:    payout,
		refund:    0,
	}, nil
}

// -----------------------------------------------------------------------------
// Storage Auditors (Read Real Production Storage Keys for `vaults` & Dup Checks)
// -----------------------------------------------------------------------------

func (st *escrowNodeState) sumHtlcEntries() (uint64, error) {
	as := st.ms.GetAccountStore(types.HtlcContract)
	it, err := as.NewStorageIter([]byte{htlc.PrefixHtlcInfo})
	if err != nil {
		return 0, err
	}
	var sum uint64
	for ok := it.First(); ok; ok = it.Next() {
		if len(it.Key()) != 1+types.HashSize {
			continue
		}
		var info htlc.HtlcInfo
		if decErr := htlc.ABI().UnpackVariable(&info, "htlcInfo", it.Value()); decErr != nil {
			_ = it.Close()
			return 0, decErr
		}
		u, okU := info.Amount.Uint64()
		if !okU {
			_ = it.Close()
			return 0, errors.New("htlc amount overflow")
		}
		sum += u
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return 0, iterErr
	}
	return sum, closeErr
}

func (st *escrowNodeState) sumPtlcEntries() (uint64, error) {
	as := st.ms.GetAccountStore(types.PtlcContract)
	it, err := as.NewStorageIter([]byte{ptlc.PrefixPtlcInfo})
	if err != nil {
		return 0, err
	}
	var sum uint64
	for ok := it.First(); ok; ok = it.Next() {
		if len(it.Key()) != 1+types.HashSize {
			continue
		}
		var info ptlc.PtlcInfo
		if decErr := ptlc.ABI().UnpackVariable(&info, "ptlcInfo", it.Value()); decErr != nil {
			_ = it.Close()
			return 0, decErr
		}
		u, okU := info.Amount.Uint64()
		if !okU {
			_ = it.Close()
			return 0, errors.New("ptlc amount overflow")
		}
		sum += u
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return 0, iterErr
	}
	return sum, closeErr
}

func (st *escrowNodeState) sumStakeEntries() (uint64, error) {
	entries, err := stake.ListStakeEntries(st.newCtx(types.StakeContract, 1, 0, false, st.params))
	if err != nil {
		return 0, err
	}
	var sum uint64
	for _, e := range entries {
		u, okU := e.Amount.Uint64()
		if !okU {
			return 0, errors.New("stake amount overflow")
		}
		sum += u
	}
	return sum, nil
}

func (st *escrowNodeState) stakeHasID(hashID types.Hash) (bool, error) {
	entries, err := stake.ListStakeEntries(st.newCtx(types.StakeContract, 1, 0, false, st.params))
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.Id == hashID {
			return true, nil
		}
	}
	return false, nil
}

func (st *escrowNodeState) sumPlasmaFusions() (uint64, error) {
	as := st.ms.GetAccountStore(types.PlasmaContract)
	it, err := as.NewStorageIter([]byte{plasma.PrefixFusionInfo})
	if err != nil {
		return 0, err
	}
	var sum uint64
	for ok := it.First(); ok; ok = it.Next() {
		if len(it.Key()) != 1+types.AddressSize+types.HashSize {
			continue
		}
		var info plasma.FusionInfo
		if decErr := plasma.ABI().UnpackVariable(&info, "fusionInfo", it.Value()); decErr != nil {
			_ = it.Close()
			return 0, decErr
		}
		u, okU := info.Amount.Uint64()
		if !okU {
			_ = it.Close()
			return 0, errors.New("fusion amount overflow")
		}
		sum += u
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return 0, iterErr
	}
	return sum, closeErr
}

func (st *escrowNodeState) plasmaHasID(hashID types.Hash) (bool, error) {
	as := st.ms.GetAccountStore(types.PlasmaContract)
	it, err := as.NewStorageIter([]byte{plasma.PrefixFusionInfo})
	if err != nil {
		return false, err
	}
	found := false
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != 1+types.AddressSize+types.HashSize {
			continue
		}
		var id types.Hash
		copy(id[:], k[1+types.AddressSize:])
		if id == hashID {
			found = true
			break
		}
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return false, iterErr
	}
	return found, closeErr
}

// -----------------------------------------------------------------------------
// All 18 Command Evaluators Matching test/bend/escrow/trace.bend
// -----------------------------------------------------------------------------

func (st *escrowNodeState) evalCommand(line string) (string, error) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) == 0 {
		return "", nil
	}
	cmd := fields[0]
	args := fields[1:]

	switch cmd {
	case "reset_all":
		if err := st.resetAll(); err != nil {
			return "", err
		}
		return "reset_all ok", nil

	case "htlc_create":
		return st.evalHtlcCreate(args)
	case "htlc_unlock":
		return st.evalHtlcUnlock(args, true)
	case "htlc_reclaim":
		return st.evalHtlcReclaim(args)
	case "htlc_proxy":
		return st.evalHtlcProxy(args)
	case "htlc_proxy_get":
		return st.evalHtlcProxyGet(args)
	case "ptlc_create":
		return st.evalPtlcCreate(args)
	case "ptlc_unlock":
		return st.evalPtlcUnlock(args)
	case "ptlc_reclaim":
		return st.evalPtlcReclaim(args)
	case "stake_create":
		return st.evalStakeCreate(args)
	case "stake_cancel":
		return st.evalStakeCancel(args)
	case "plasma_fuse":
		return st.evalPlasmaFuse(args)
	case "plasma_cancel":
		return st.evalPlasmaCancel(args)
	case "ben_info":
		return st.evalBenInfo(args)
	case "desc_fail_htlc_unlock":
		return st.evalHtlcUnlock(args, false)
	case "vaults":
		return st.evalVaults()
	case "windows":
		return st.evalWindows(args)
	case "story":
		return st.evalStory()
	default:
		return "err unknown", nil
	}
}

func (st *escrowNodeState) evalHtlcCreate(args []string) (string, error) {
	if len(args) != 10 {
		return "err htlc_create", nil
	}
	id, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	maker, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	taker, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}
	amt, err := escrowParseU64(args[3])
	if err != nil {
		return "", err
	}
	now, err := escrowParseU64(args[4])
	if err != nil {
		return "", err
	}
	exp, err := escrowParseU64(args[5])
	if err != nil {
		return "", err
	}
	hashType, err := escrowParseU64(args[6])
	if err != nil {
		return "", err
	}
	lockLen, err := escrowParseU64(args[7])
	if err != nil {
		return "", err
	}
	keyMaxSize, err := escrowParseU64(args[8])
	if err != nil {
		return "", err
	}
	hashLockTag, err := escrowParseU64(args[9])
	if err != nil {
		return "", err
	}

	var hashLock []byte
	if lockLen == htlc.HashDigestSize && (hashType == uint64(htlc.HashTypeSHA3) || hashType == uint64(htlc.HashTypeSHA256)) {
		preLen := escrowCanonicalPreimageLen(keyMaxSize)
		pre := escrowPreimage(preLen, hashLockTag)
		d, err := htlc.ComputeHashDigest(uint8(hashType), pre)
		if err != nil {
			return "", err
		}
		hashLock = d[:]
	} else {
		hashLock = make([]byte, lockLen)
	}

	data, err := htlc.ABI().PackMethod("Create", escrowUserAddr(taker), int64(exp), uint8(hashType), uint8(keyMaxSize), hashLock)
	if err != nil {
		return "", err
	}
	hashID := escrowEntryHash("htlc", id)
	sendBlk := &nom.AccountBlock{
		Hash:          hashID,
		Address:       escrowUserAddr(maker),
		ToAddress:     types.HtlcContract,
		Amount:        common.FromUint64(amt),
		TokenStandard: types.ZnnTokenStandard,
		Data:          data,
	}

	contract := htlc.NewContract(st.params, true)
	method, _ := contract.GetMethod(htlc.SelectorCreate)
	out, err := st.execContractCall(
		types.HtlcContract, method, sendBlk, amt, types.ZnnTokenStandard,
		1, now, true, st.params, true,
		func(ctx *supervisor.AccountVmContext) error {
			if _, err := htlc.GetHtlcInfo(ctx, hashID); err == nil {
				return vmerr.ErrNotUnique
			}
			return nil
		},
	)
	if err != nil {
		return "", err
	}
	hv, err := st.vaultBalanceU64(types.HtlcContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("htlc_create ok=%s err=%s pay=%d ref=%d hv=%d",
		bendBool(out.ok), escrowErrName(out.err), out.payout, out.refund, hv), nil
}

func (st *escrowNodeState) evalHtlcUnlock(args []string, descOK bool) (string, error) {
	if len(args) != 6 {
		if descOK {
			return "err htlc_unlock", nil
		}
		return "err desc_fail_htlc_unlock", nil
	}
	dp := escrowParseBool(args[0])
	snd, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	id, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}
	now, err := escrowParseU64(args[3])
	if err != nil {
		return "", err
	}
	preLen, err := escrowParseU64(args[4])
	if err != nil {
		return "", err
	}
	preHashTag, err := escrowParseU64(args[5])
	if err != nil {
		return "", err
	}

	hashID := escrowEntryHash("htlc", id)
	preimage := escrowPreimage(preLen, preHashTag)
	data, err := htlc.ABI().PackMethod("Unlock", hashID, preimage)
	if err != nil {
		return "", err
	}
	sendBlk := &nom.AccountBlock{
		Address:   escrowUserAddr(snd),
		ToAddress: types.HtlcContract,
		Data:      data,
	}

	contract := htlc.NewContract(st.params, dp)
	method, _ := contract.GetMethod(htlc.SelectorUnlock)
	out, err := st.execContractCall(
		types.HtlcContract, method, sendBlk, 0, types.ZnnTokenStandard,
		1, now, dp, st.params, descOK, nil,
	)
	if err != nil {
		return "", err
	}
	hv, err := st.vaultBalanceU64(types.HtlcContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	if descOK {
		return fmt.Sprintf("htlc_unlock ok=%s err=%s rcp=%d pay=%d hv=%d",
			bendBool(out.ok), escrowErrName(out.err), out.recipient, out.payout, hv), nil
	}
	return fmt.Sprintf("desc_fail_htlc_unlock ok=%s err=%s pay=%d ref=%d hv=%d",
		bendBool(out.ok), escrowErrName(out.err), out.payout, out.refund, hv), nil
}

func (st *escrowNodeState) evalHtlcReclaim(args []string) (string, error) {
	if len(args) != 3 {
		return "err htlc_reclaim", nil
	}
	snd, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	id, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	now, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}

	hashID := escrowEntryHash("htlc", id)
	data, err := htlc.ABI().PackMethod("Reclaim", hashID)
	if err != nil {
		return "", err
	}
	sendBlk := &nom.AccountBlock{
		Address:   escrowUserAddr(snd),
		ToAddress: types.HtlcContract,
		Data:      data,
	}

	contract := htlc.NewContract(st.params, true)
	method, _ := contract.GetMethod(htlc.SelectorReclaim)
	out, err := st.execContractCall(
		types.HtlcContract, method, sendBlk, 0, types.ZnnTokenStandard,
		1, now, true, st.params, true, nil,
	)
	if err != nil {
		return "", err
	}
	hv, err := st.vaultBalanceU64(types.HtlcContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("htlc_reclaim ok=%s err=%s rcp=%d pay=%d hv=%d",
		bendBool(out.ok), escrowErrName(out.err), out.recipient, out.payout, hv), nil
}

func (st *escrowNodeState) evalHtlcProxy(args []string) (string, error) {
	if len(args) != 2 {
		return "err htlc_proxy", nil
	}
	snd, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	allow := escrowParseBool(args[1])

	contract := htlc.NewContract(st.params, true)
	sel := htlc.SelectorDenyProxyUnlock
	if allow {
		sel = htlc.SelectorAllowProxyUnlock
	}
	method, _ := contract.GetMethod(sel)
	sendBlk := &nom.AccountBlock{
		Address:   escrowUserAddr(snd),
		ToAddress: types.HtlcContract,
		Data:      append([]byte(nil), sel[:]...),
	}
	out, err := st.execContractCall(
		types.HtlcContract, method, sendBlk, 0, types.ZnnTokenStandard,
		1, 1, true, st.params, true, nil,
	)
	if err != nil {
		return "", err
	}
	allowed, err := htlc.GetProxyUnlockStatus(st.newCtx(types.HtlcContract, 1, 1, true, st.params), escrowUserAddr(snd))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("htlc_proxy ok=%s allowed=%s", bendBool(out.ok), bendBool(allowed)), nil
}

func (st *escrowNodeState) evalHtlcProxyGet(args []string) (string, error) {
	if len(args) != 1 {
		return "err htlc_proxy_get", nil
	}
	addrID, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	allowed, err := htlc.GetProxyUnlockStatus(st.newCtx(types.HtlcContract, 1, 1, true, st.params), escrowUserAddr(addrID))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("htlc_proxy_get %s", bendBool(allowed)), nil
}

func (st *escrowNodeState) evalPtlcCreate(args []string) (string, error) {
	if len(args) != 14 {
		return "err ptlc_create", nil
	}
	id, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	maker, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	amt, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}
	now, err := escrowParseU64(args[3])
	if err != nil {
		return "", err
	}
	exp, err := escrowParseU64(args[4])
	if err != nil {
		return "", err
	}
	pt, err := escrowParseU64(args[5])
	if err != nil {
		return "", err
	}
	lockLen, err := escrowParseU64(args[6])
	if err != nil {
		return "", err
	}
	pointLockTag, err := escrowParseU64(args[7])
	if err != nil {
		return "", err
	}
	destID, err := escrowParseU64(args[8])
	if err != nil {
		return "", err
	}
	destIsUser := escrowParseBool(args[9])
	hasRL := escrowParseBool(args[10])
	rlPT, err := escrowParseU64(args[11])
	if err != nil {
		return "", err
	}
	rlLen, err := escrowParseU64(args[12])
	if err != nil {
		return "", err
	}
	rlTag, err := escrowParseU64(args[13])
	if err != nil {
		return "", err
	}

	pointLockBytes, err := escrowBuildPointLock(pt, lockLen, pointLockTag)
	if err != nil {
		return "", err
	}
	destAddr := escrowAddr(destID, destIsUser)
	contract := ptlc.NewContract(st.params)
	var data []byte
	var method abi_common.EmbeddedMethod
	if hasRL {
		rlBytes, err := escrowBuildPointLock(rlPT, rlLen, rlTag)
		if err != nil {
			return "", err
		}
		data, err = ptlc.ABI().PackMethod("CreateWithReclaimLock", int64(exp), uint8(pt), pointLockBytes, destAddr, uint8(rlPT), rlBytes)
		if err != nil {
			return "", err
		}
		method, _ = contract.GetMethod(ptlc.SelectorCreateWithReclaimLock)
	} else {
		data, err = ptlc.ABI().PackMethod("Create", int64(exp), uint8(pt), pointLockBytes, destAddr)
		if err != nil {
			return "", err
		}
		method, _ = contract.GetMethod(ptlc.SelectorCreate)
	}

	hashID := escrowEntryHash("ptlc", id)
	sendBlk := &nom.AccountBlock{
		Hash:            hashID,
		ChainIdentifier: st.params.ChainIdentifier(),
		Address:         escrowUserAddr(maker),
		ToAddress:       types.PtlcContract,
		Amount:          common.FromUint64(amt),
		TokenStandard:   types.ZnnTokenStandard,
		Data:            data,
	}

	out, err := st.execContractCall(
		types.PtlcContract, method, sendBlk, amt, types.ZnnTokenStandard,
		1, now, true, st.params, true,
		func(ctx *supervisor.AccountVmContext) error {
			if _, err := ptlc.GetPtlcInfo(ctx, hashID); err == nil {
				return vmerr.ErrNotUnique
			}
			return nil
		},
	)
	if err != nil {
		return "", err
	}
	if out.ok {
		st.ptlcMeta[id] = escrowPtlcKeyMeta{
			pointType:    pt,
			pointLockTag: pointLockTag,
			hasReclaim:   hasRL,
			reclaimPT:    rlPT,
			reclaimTag:   rlTag,
		}
	}
	pv, err := st.vaultBalanceU64(types.PtlcContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("ptlc_create ok=%s err=%s ref=%d pv=%d",
		bendBool(out.ok), escrowErrName(out.err), out.refund, pv), nil
}

func (st *escrowNodeState) evalPtlcUnlock(args []string) (string, error) {
	if len(args) != 8 {
		return "err ptlc_unlock", nil
	}
	isProxy := escrowParseBool(args[0])
	snd, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	id, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}
	destID, err := escrowParseU64(args[3])
	if err != nil {
		return "", err
	}
	destIsUser := escrowParseBool(args[4])
	now, err := escrowParseU64(args[5])
	if err != nil {
		return "", err
	}
	sigLen, err := escrowParseU64(args[6])
	if err != nil {
		return "", err
	}
	witnessOK := escrowParseBool(args[7])

	hashID := escrowEntryHash("ptlc", id)
	var senderAddr, effDestAddr types.Address
	if isProxy {
		senderAddr = escrowUserAddr(snd)
		effDestAddr = escrowAddr(destID, destIsUser)
	} else {
		senderAddr = escrowAddr(snd, destIsUser)
		effDestAddr = senderAddr
	}

	// Construct real witness matching sigLen and witnessOK.
	sigBytes := make([]byte, sigLen)
	if len(sigBytes) > 0 {
		sigBytes[0] = 0x01 // non-zero invalid default witness
	}
	if witnessOK {
		if meta, ok := st.ptlcMeta[id]; ok {
			switch meta.pointType {
			case uint64(ptlc.PointTypeEd25519):
				if sigLen == 64 {
					_, priv := escrowEd25519Key(meta.pointLockTag)
					msg32 := ptlc.UnlockMessageHash(st.params.ChainIdentifier(), ptlc.PointTypeEd25519, hashID, effDestAddr)
					sigBytes = ed25519.Sign(priv, msg32[:])
				}
			case uint64(ptlc.PointTypeBIP340):
				if sigLen == 64 {
					d := escrowSecpScalar(meta.pointLockTag)
					msg32 := ptlc.UnlockMessageHash(st.params.ChainIdentifier(), ptlc.PointTypeBIP340, hashID, effDestAddr)
					var aux [32]byte
					aux[0] = 0x5a
					s64, err := crypto.SignBIP340(d[:], msg32[:], aux[:])
					if err != nil {
						return "", err
					}
					sigBytes = s64[:]
				}
			case uint64(ptlc.PointTypeSecp256k1Point):
				if sigLen == 32 {
					k := escrowSecpScalar(meta.pointLockTag)
					sigBytes = k[:]
				}
			}
		}
	}

	contract := ptlc.NewContract(st.params)
	var data []byte
	var method abi_common.EmbeddedMethod
	if isProxy {
		data, err = ptlc.ABI().PackMethod("ProxyUnlock", hashID, effDestAddr, sigBytes)
		if err != nil {
			return "", err
		}
		method, _ = contract.GetMethod(ptlc.SelectorProxyUnlock)
	} else {
		data, err = ptlc.ABI().PackMethod("Unlock", hashID, sigBytes)
		if err != nil {
			return "", err
		}
		method, _ = contract.GetMethod(ptlc.SelectorUnlock)
	}

	sendBlk := &nom.AccountBlock{
		ChainIdentifier: st.params.ChainIdentifier(),
		Address:         senderAddr,
		ToAddress:       types.PtlcContract,
		Data:            data,
	}
	out, err := st.execContractCall(
		types.PtlcContract, method, sendBlk, 0, types.ZnnTokenStandard,
		1, now, true, st.params, true, nil,
	)
	if err != nil {
		return "", err
	}
	if out.ok {
		delete(st.ptlcMeta, id)
	}
	pv, err := st.vaultBalanceU64(types.PtlcContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("ptlc_unlock ok=%s err=%s rcp=%d pay=%d pv=%d",
		bendBool(out.ok), escrowErrName(out.err), out.recipient, out.payout, pv), nil
}

func (st *escrowNodeState) evalPtlcReclaim(args []string) (string, error) {
	if len(args) != 6 {
		return "err ptlc_reclaim", nil
	}
	withSig := escrowParseBool(args[0])
	snd, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	id, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}
	now, err := escrowParseU64(args[3])
	if err != nil {
		return "", err
	}
	sigLen, err := escrowParseU64(args[4])
	if err != nil {
		return "", err
	}
	sigOK := escrowParseBool(args[5])

	hashID := escrowEntryHash("ptlc", id)
	contract := ptlc.NewContract(st.params)
	var data []byte
	var method abi_common.EmbeddedMethod
	if !withSig {
		data, err = ptlc.ABI().PackMethod("Reclaim", hashID)
		if err != nil {
			return "", err
		}
		method, _ = contract.GetMethod(ptlc.SelectorReclaim)
	} else {
		sigBytes := make([]byte, sigLen)
		if len(sigBytes) > 0 {
			sigBytes[0] = 0x01
		}
		if sigOK && sigLen == 64 {
			if meta, ok := st.ptlcMeta[id]; ok && meta.hasReclaim {
				entry, err := ptlc.GetPtlcInfo(st.newCtx(types.PtlcContract, 1, now, true, st.params), hashID)
				if err == nil && entry != nil {
					msg32 := ptlc.ReclaimMessageHash(st.params.ChainIdentifier(), uint8(meta.reclaimPT), entry)
					switch meta.reclaimPT {
					case uint64(ptlc.PointTypeEd25519):
						_, priv := escrowEd25519Key(meta.reclaimTag)
						sigBytes = ed25519.Sign(priv, msg32[:])
					case uint64(ptlc.PointTypeBIP340):
						d := escrowSecpScalar(meta.reclaimTag)
						var aux [32]byte
						aux[0] = 0x7c
						s64, err := crypto.SignBIP340(d[:], msg32[:], aux[:])
						if err != nil {
							return "", err
						}
						sigBytes = s64[:]
					}
				}
			}
		}
		data, err = ptlc.ABI().PackMethod("ReclaimWithSignature", hashID, sigBytes)
		if err != nil {
			return "", err
		}
		method, _ = contract.GetMethod(ptlc.SelectorReclaimWithSignature)
	}

	sendBlk := &nom.AccountBlock{
		ChainIdentifier: st.params.ChainIdentifier(),
		Address:         escrowUserAddr(snd),
		ToAddress:       types.PtlcContract,
		Data:            data,
	}
	out, err := st.execContractCall(
		types.PtlcContract, method, sendBlk, 0, types.ZnnTokenStandard,
		1, now, true, st.params, true, nil,
	)
	if err != nil {
		return "", err
	}
	if out.ok {
		delete(st.ptlcMeta, id)
	}
	pv, err := st.vaultBalanceU64(types.PtlcContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("ptlc_reclaim ok=%s err=%s rcp=%d pay=%d pv=%d",
		bendBool(out.ok), escrowErrName(out.err), out.recipient, out.payout, pv), nil
}

func (st *escrowNodeState) evalStakeCreate(args []string) (string, error) {
	if len(args) != 7 {
		return "err stake_create", nil
	}
	id, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	owner, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	amt, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}
	minStake, err := escrowParseU64(args[3])
	if err != nil {
		return "", err
	}
	months, err := escrowParseU64(args[4])
	if err != nil {
		return "", err
	}
	unitSecs, err := escrowParseU64(args[5])
	if err != nil {
		return "", err
	}
	now, err := escrowParseU64(args[6])
	if err != nil {
		return "", err
	}

	cfg := st.params.Config()
	if minStake == 0 {
		minStake = 1
	}
	if unitSecs == 0 {
		unitSecs = 1
	}
	cfg.StakeMinZnnAmount = common.FromUint64(minStake)
	cfg.StakeTimeUnitSec = int64(unitSecs)
	cfg.StakeTimeMinSec = int64(unitSecs)
	cfg.StakeTimeMaxSec = int64(12 * unitSecs)
	customParams, err := common.NewProtocolParams(cfg)
	if err != nil {
		return "", err
	}

	durSec := int64(months * unitSecs)
	data, err := stake.ABI().PackMethod("Stake", durSec)
	if err != nil {
		return "", err
	}
	hashID := escrowEntryHash("stake", id)
	sendBlk := &nom.AccountBlock{
		Hash:          hashID,
		Address:       escrowUserAddr(owner),
		ToAddress:     types.StakeContract,
		Amount:        common.FromUint64(amt),
		TokenStandard: types.ZnnTokenStandard,
		Data:          data,
	}

	contract := stake.NewContract(customParams)
	method, _ := contract.GetMethod(stake.SelectorStake)
	out, err := st.execContractCall(
		types.StakeContract, method, sendBlk, amt, types.ZnnTokenStandard,
		1, now, true, customParams, true,
		func(_ *supervisor.AccountVmContext) error {
			has, err := st.stakeHasID(hashID)
			if err != nil {
				return err
			}
			if has {
				return vmerr.ErrNotUnique
			}
			return nil
		},
	)
	if err != nil {
		return "", err
	}
	sv, err := st.vaultBalanceU64(types.StakeContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	wa, err := stake.ComputeWeightedAmount(common.FromUint64(amt), months)
	if err != nil {
		return "", err
	}
	waU64, ok := wa.Uint64()
	if !ok {
		return "", fmt.Errorf("weighted amount overflow: %s", wa)
	}
	return fmt.Sprintf("stake_create ok=%s err=%s ref=%d sv=%d weight=%d",
		bendBool(out.ok), escrowErrName(out.err), out.refund, sv, waU64), nil
}

func (st *escrowNodeState) evalStakeCancel(args []string) (string, error) {
	if len(args) != 4 {
		return "err stake_cancel", nil
	}
	dp := escrowParseBool(args[0])
	snd, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	id, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}
	now, err := escrowParseU64(args[3])
	if err != nil {
		return "", err
	}

	hashID := escrowEntryHash("stake", id)
	data, err := stake.ABI().PackMethod("Cancel", hashID)
	if err != nil {
		return "", err
	}
	sendBlk := &nom.AccountBlock{
		Address:   escrowUserAddr(snd),
		ToAddress: types.StakeContract,
		Data:      data,
	}

	contract := stake.NewContract(st.params)
	method, _ := contract.GetMethod(stake.SelectorCancel)
	out, err := st.execContractCall(
		types.StakeContract, method, sendBlk, 0, types.ZnnTokenStandard,
		1, now, dp, st.params, true, nil,
	)
	if err != nil {
		return "", err
	}
	sv, err := st.vaultBalanceU64(types.StakeContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("stake_cancel ok=%s err=%s rcp=%d pay=%d sv=%d",
		bendBool(out.ok), escrowErrName(out.err), out.recipient, out.payout, sv), nil
}

func (st *escrowNodeState) evalPlasmaFuse(args []string) (string, error) {
	if len(args) != 8 {
		return "err plasma_fuse", nil
	}
	id, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	owner, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	ben, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}
	amt, err := escrowParseU64(args[3])
	if err != nil {
		return "", err
	}
	minFuse, err := escrowParseU64(args[4])
	if err != nil {
		return "", err
	}
	stepUnit, err := escrowParseU64(args[5])
	if err != nil {
		return "", err
	}
	frontierH, err := escrowParseU64(args[6])
	if err != nil {
		return "", err
	}
	lockBlocks, err := escrowParseU64(args[7])
	if err != nil {
		return "", err
	}

	cfg := st.params.Config()
	if minFuse == 0 {
		minFuse = 1
	}
	if stepUnit == 0 {
		stepUnit = 1
	}
	cfg.FuseMinAmount = common.FromUint64(minFuse)
	cfg.CostPerFusionUnit = common.FromUint64(stepUnit)
	cfg.FuseExpirationMomentums = lockBlocks
	customParams, err := common.NewProtocolParams(cfg)
	if err != nil {
		return "", err
	}

	benAddr := escrowUserAddr(ben)
	data, err := plasma.ABI().PackMethod("Fuse", benAddr)
	if err != nil {
		return "", err
	}
	hashID := escrowEntryHash("plasma", id)
	sendBlk := &nom.AccountBlock{
		Hash:          hashID,
		Address:       escrowUserAddr(owner),
		ToAddress:     types.PlasmaContract,
		Amount:        common.FromUint64(amt),
		TokenStandard: types.QsrTokenStandard,
		Data:          data,
	}

	contract := plasma.NewContract(customParams, true)
	method, _ := contract.GetMethod(plasma.SelectorFuse)
	out, err := st.execContractCall(
		types.PlasmaContract, method, sendBlk, amt, types.QsrTokenStandard,
		frontierH, 1, true, customParams, true,
		func(_ *supervisor.AccountVmContext) error {
			has, err := st.plasmaHasID(hashID)
			if err != nil {
				return err
			}
			if has {
				return vmerr.ErrNotUnique
			}
			return nil
		},
	)
	if err != nil {
		return "", err
	}
	plv, err := st.vaultBalanceU64(types.PlasmaContract, types.QsrTokenStandard)
	if err != nil {
		return "", err
	}
	benTot, err := plasma.GetFusedAmount(st.newCtx(types.PlasmaContract, frontierH, 1, true, customParams), benAddr)
	if err != nil {
		return "", err
	}
	benTotU64, ok := benTot.Uint64()
	if !ok {
		return "", fmt.Errorf("ben_tot overflow: %s", benTot)
	}
	return fmt.Sprintf("plasma_fuse ok=%s err=%s ref=%d plv=%d ben_tot=%d",
		bendBool(out.ok), escrowErrName(out.err), out.refund, plv, benTotU64), nil
}

func (st *escrowNodeState) evalPlasmaCancel(args []string) (string, error) {
	if len(args) != 3 {
		return "err plasma_cancel", nil
	}
	snd, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	id, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}
	frontierH, err := escrowParseU64(args[2])
	if err != nil {
		return "", err
	}

	hashID := escrowEntryHash("plasma", id)
	data, err := plasma.ABI().PackMethod("CancelFuse", hashID)
	if err != nil {
		return "", err
	}
	sendBlk := &nom.AccountBlock{
		Address:   escrowUserAddr(snd),
		ToAddress: types.PlasmaContract,
		Data:      data,
	}

	contract := plasma.NewContract(st.params, true)
	method, _ := contract.GetMethod(plasma.SelectorCancelFuse)
	out, err := st.execContractCall(
		types.PlasmaContract, method, sendBlk, 0, types.QsrTokenStandard,
		frontierH, 1, true, st.params, true, nil,
	)
	if err != nil {
		return "", err
	}
	plv, err := st.vaultBalanceU64(types.PlasmaContract, types.QsrTokenStandard)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("plasma_cancel ok=%s err=%s rcp=%d pay=%d plv=%d",
		bendBool(out.ok), escrowErrName(out.err), out.recipient, out.payout, plv), nil
}

func (st *escrowNodeState) evalBenInfo(args []string) (string, error) {
	if len(args) != 1 {
		return "err ben_info", nil
	}
	ben, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	benAddr := escrowUserAddr(ben)
	k := plasma.FusedAmountKey(benAddr)
	raw, present, err := st.ms.GetAccountStore(types.PlasmaContract).GetStorage(k[:])
	if err != nil {
		return "", err
	}
	present = present && len(raw) > 0
	tot, err := plasma.GetFusedAmount(st.newCtx(types.PlasmaContract, 1, 1, true, st.params), benAddr)
	if err != nil {
		return "", err
	}
	totU64, ok := tot.Uint64()
	if !ok {
		return "", fmt.Errorf("ben_info total overflow: %s", tot)
	}
	return fmt.Sprintf("ben_info present=%s total=%d", bendBool(present), totU64), nil
}

func (st *escrowNodeState) evalVaults() (string, error) {
	sumH, err := st.sumHtlcEntries()
	if err != nil {
		return "", err
	}
	sumP, err := st.sumPtlcEntries()
	if err != nil {
		return "", err
	}
	sumS, err := st.sumStakeEntries()
	if err != nil {
		return "", err
	}
	sumPl, err := st.sumPlasmaFusions()
	if err != nil {
		return "", err
	}
	hv, err := st.vaultBalanceU64(types.HtlcContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	pv, err := st.vaultBalanceU64(types.PtlcContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	sv, err := st.vaultBalanceU64(types.StakeContract, types.ZnnTokenStandard)
	if err != nil {
		return "", err
	}
	plv, err := st.vaultBalanceU64(types.PlasmaContract, types.QsrTokenStandard)
	if err != nil {
		return "", err
	}
	locked := sumH + sumP + sumS + sumPl
	vaults := hv + pv + sv + plv
	match := hv == sumH && pv == sumP && sv == sumS && plv == sumPl
	return fmt.Sprintf("vaults locked=%d vaults=%d match=%s in=%d paid=%d ref=%d",
		locked, vaults, bendBool(match), st.totIn, st.totPaid, st.totRef), nil
}

// evalWindows exercises the real production window checks of all 4 contracts
// (HTLC Unlock/Reclaim, PTLC Unlock/Reclaim, Stake Cancel, Plasma CancelFuse)
// on isolated probe states at (now, exp).
func (st *escrowNodeState) evalWindows(args []string) (string, error) {
	if len(args) != 2 {
		return "err windows", nil
	}
	now, err := escrowParseU64(args[0])
	if err != nil {
		return "", err
	}
	exp, err := escrowParseU64(args[1])
	if err != nil {
		return "", err
	}

	maker := escrowUserAddr(1)
	taker := escrowUserAddr(2)
	id := escrowEntryHash("win", 1)

	// 1. HTLC unlock & reclaim windows.
	pre := escrowPreimage(32, 7)
	hLock, _ := htlc.ComputeHashDigest(htlc.HashTypeSHA3, pre)
	probeHtlc := func() *supervisor.AccountVmContext {
		ov := storage.NewFlatOverlay(nil, nil, nil)
		ms := chain.NewMomentumStoreOverlay(ov, nil, nil)
		ctx := supervisor.NewAccountVmContext(supervisor.AccountVmContextConfig{
			Address:          types.HtlcContract,
			MomentumStore:    ms,
			FrontierMomentum: &nom.Momentum{ChainIdentifier: 1, Height: 1, TimestampUnix: now},
			Params:           st.params,
		})
		_ = htlc.SaveHtlcInfo(ctx, &htlc.HtlcInfo{
			Id:             id,
			TimeLocked:     maker,
			HashLocked:     taker,
			TokenStandard:  types.ZnnTokenStandard,
			Amount:         common.FromUint64(10),
			ExpirationTime: int64(exp),
			HashType:       htlc.HashTypeSHA3,
			KeyMaxSize:     32,
			HashLock:       hLock[:],
		})
		return ctx
	}
	hc := htlc.NewContract(st.params, true)
	huData, _ := htlc.ABI().PackMethod("Unlock", id, pre)
	huM, _ := hc.GetMethod(htlc.SelectorUnlock)
	_, huErr := huM.ReceiveBlock(probeHtlc(), &nom.AccountBlock{Address: taker, Data: huData})
	hrData, _ := htlc.ABI().PackMethod("Reclaim", id)
	hrM, _ := hc.GetMethod(htlc.SelectorReclaim)
	_, hrErr := hrM.ReceiveBlock(probeHtlc(), &nom.AccountBlock{Address: maker, Data: hrData})

	// 2. PTLC unlock & reclaim windows.
	pub, priv := escrowEd25519Key(7)
	probePtlc := func() *supervisor.AccountVmContext {
		ov := storage.NewFlatOverlay(nil, nil, nil)
		ms := chain.NewMomentumStoreOverlay(ov, nil, nil)
		ctx := supervisor.NewAccountVmContext(supervisor.AccountVmContextConfig{
			Address:          types.PtlcContract,
			MomentumStore:    ms,
			FrontierMomentum: &nom.Momentum{ChainIdentifier: 1, Height: 1, TimestampUnix: now},
			Params:           st.params,
		})
		_ = ptlc.SavePtlcInfo(ctx, &ptlc.PtlcInfo{
			Id:             id,
			TimeLocked:     maker,
			TokenStandard:  types.ZnnTokenStandard,
			Amount:         common.FromUint64(10),
			ExpirationTime: int64(exp),
			PointType:      ptlc.PointTypeEd25519,
			PointLock:      pub,
			Destination:    taker,
		})
		return ctx
	}
	pc := ptlc.NewContract(st.params)
	msg32 := ptlc.UnlockMessageHash(1, ptlc.PointTypeEd25519, id, taker)
	pSig := ed25519.Sign(priv, msg32[:])
	puData, _ := ptlc.ABI().PackMethod("Unlock", id, pSig)
	puM, _ := pc.GetMethod(ptlc.SelectorUnlock)
	_, puErr := puM.ReceiveBlock(probePtlc(), &nom.AccountBlock{ChainIdentifier: 1, Address: taker, Data: puData})
	prData, _ := ptlc.ABI().PackMethod("Reclaim", id)
	prM, _ := pc.GetMethod(ptlc.SelectorReclaim)
	_, prErr := prM.ReceiveBlock(probePtlc(), &nom.AccountBlock{ChainIdentifier: 1, Address: maker, Data: prData})

	// 3. Stake cancel window.
	ovS := storage.NewFlatOverlay(nil, nil, nil)
	msS := chain.NewMomentumStoreOverlay(ovS, nil, nil)
	ctxS := supervisor.NewAccountVmContext(supervisor.AccountVmContextConfig{
		Address:          types.StakeContract,
		MomentumStore:    msS,
		FrontierMomentum: &nom.Momentum{ChainIdentifier: 1, Height: 1, TimestampUnix: now},
		Params:           st.params,
	})
	_ = stake.SaveStakeInfo(ctxS, &stake.StakeInfo{
		StakeAddress:   maker,
		Id:             id,
		Amount:         common.FromUint64(10),
		WeightedAmount: common.FromUint64(10),
		StartTime:      0,
		ExpirationTime: int64(exp),
	})
	sc := stake.NewContract(st.params)
	scData, _ := stake.ABI().PackMethod("Cancel", id)
	scM, _ := sc.GetMethod(stake.SelectorCancel)
	_, scErr := scM.ReceiveBlock(ctxS, &nom.AccountBlock{Address: maker, Data: scData})

	// 4. Plasma cancel window.
	ovP := storage.NewFlatOverlay(nil, nil, nil)
	msP := chain.NewMomentumStoreOverlay(ovP, nil, nil)
	ctxP := supervisor.NewAccountVmContext(supervisor.AccountVmContextConfig{
		Address:          types.PlasmaContract,
		MomentumStore:    msP,
		FrontierMomentum: &nom.Momentum{ChainIdentifier: 1, Height: now, TimestampUnix: 1},
		Params:           st.params,
	})
	_ = plasma.SaveFusionInfo(ctxP, &plasma.FusionInfo{
		Owner:            maker,
		Id:               id,
		Amount:           common.FromUint64(10),
		ExpirationHeight: exp,
		Beneficiary:      taker,
	})
	_ = plasma.SaveFusedAmount(ctxP, taker, common.FromUint64(10))
	plc := plasma.NewContract(st.params, true)
	plcData, _ := plasma.ABI().PackMethod("CancelFuse", id)
	plcM, _ := plc.GetMethod(plasma.SelectorCancelFuse)
	_, plcErr := plcM.ReceiveBlock(ctxP, &nom.AccountBlock{Address: maker, Data: plcData})

	return fmt.Sprintf("windows h_un=%s h_re=%s p_un=%s p_re=%s s_due=%s pl_due=%s",
		bendBool(huErr == nil), bendBool(hrErr == nil),
		bendBool(puErr == nil), bendBool(prErr == nil),
		bendBool(scErr == nil), bendBool(plcErr == nil)), nil
}

// evalStory runs the exact 4-part story_escrow_pipeline from test/bend/escrow/model.bend
// on a fresh real production escrowNodeState!
func (st *escrowNodeState) evalStory() (string, error) {
	s, err := newEscrowNodeState()
	if err != nil {
		return "", err
	}
	steps := []struct {
		cmd  string
		want string
	}{
		// 1. HTLC create, proxy unlock (default allowed -> pays taker 20, not proxy 99), double-unlock fails
		{"htlc_create 1 10 20 50 10 100 0 32 64 777", "htlc_create ok=True err=None pay=0 ref=0 hv=50"},
		{"htlc_unlock 1 99 1 50 32 777", "htlc_unlock ok=True err=None rcp=20 pay=50 hv=0"},
		{"htlc_unlock 1 20 1 55 32 777", "htlc_unlock ok=False err=ErrDataNonExistent rcp=0 pay=0 hv=0"},
		// 2. PTLC secp256k1 reject as reclaim lock, valid ED25519 create with BIP340 reclaim lock, Reclaim rejected, ReclaimWithSignature ok
		{"ptlc_create 2 10 40 10 100 0 32 111 20 1 1 2 33 222", "ptlc_create ok=False err=ErrInvalidPointType ref=40 pv=0"},
		{"ptlc_create 2 10 40 10 100 0 32 111 20 1 1 1 32 222", "ptlc_create ok=True err=None ref=0 pv=40"},
		{"ptlc_reclaim 0 10 2 100 0 0", "ptlc_reclaim ok=False err=ErrReclaimSignatureRequired rcp=0 pay=0 pv=40"},
		{"ptlc_reclaim 1 10 2 100 64 1", "ptlc_reclaim ok=True err=None rcp=10 pay=40 pv=0"},
		// 3. Stake create (6 months, amt=100 -> weight=150), cancel pre-DP twice (2nd pays 0), post-DP rejects
		{"stake_create 3 10 100 1 6 10 5", "stake_create ok=True err=None ref=0 sv=100 weight=150"},
		{"stake_cancel 0 10 3 65", "stake_cancel ok=True err=None rcp=10 pay=100 sv=0"},
		{"stake_cancel 0 10 3 70", "stake_cancel ok=True err=None rcp=10 pay=0 sv=0"},
		{"stake_cancel 1 10 3 70", "stake_cancel ok=False err=ErrStakeAlreadyRevoked rcp=0 pay=0 sv=0"},
		// 4. Plasma fuse & cancel deletes [0x02] beneficiary entry on 0
		{"plasma_fuse 4 10 30 20 10 10 5 36", "plasma_fuse ok=True err=None ref=0 plv=20 ben_tot=20"},
		{"plasma_cancel 10 4 40", "plasma_cancel ok=False err=ErrRevokeNotDue rcp=0 pay=0 plv=20"},
		{"plasma_cancel 10 4 41", "plasma_cancel ok=True err=None rcp=10 pay=20 plv=0"},
		{"ben_info 30", "ben_info present=False total=0"},
		{"vaults", "vaults locked=0 vaults=0 match=True in=250 paid=210 ref=40"},
	}
	for _, tc := range steps {
		got, err := s.evalCommand(tc.cmd)
		if err != nil {
			return "", err
		}
		if got != tc.want {
			return "story False", nil
		}
	}
	return "story True", nil
}

// -----------------------------------------------------------------------------
// Scenario Runner, Written Scenarios & Deterministic Random Generator
// -----------------------------------------------------------------------------

type escrowScenario struct {
	name  string
	lines []string
}

func runEscrowScenarios(t *testing.T, runner *bendRunner, scenarios []escrowScenario) (totalSteps int, different int) {
	t.Helper()

	type batchEntry struct {
		scenario escrowScenario
		startIdx int
	}

	var batchLines []string
	var entries []batchEntry

	flush := func() {
		if len(batchLines) == 0 {
			return
		}
		modelLines, err := runner.runEscrowTraceBatch(batchLines)
		if err != nil {
			emitUnreadable(t, entries[0].scenario.name, err.Error())
			batchLines = nil
			entries = nil
			return
		}

		node, err := newEscrowNodeState()
		if err != nil {
			emitUnreadable(t, entries[0].scenario.name, err.Error())
			batchLines = nil
			entries = nil
			return
		}

		for _, ent := range entries {
			if _, err := node.evalCommand("reset_all"); err != nil {
				emitUnreadable(t, ent.scenario.name, err.Error())
				continue
			}
			for i, cmdLine := range ent.scenario.lines {
				totalSteps++
				modelLine := modelLines[ent.startIdx+1+i]
				nodeLine, err := node.evalCommand(cmdLine)
				if err != nil {
					emitUnreadable(t, ent.scenario.name, fmt.Sprintf("step %d (%s): %v", i, cmdLine, err))
					break
				}
				if nodeLine != modelLine {
					different++
					emitDiff(t, fmt.Sprintf("%s[%d] (%s)", ent.scenario.name, i, cmdLine), nodeLine, modelLine)
					break
				}
			}
		}

		batchLines = nil
		entries = nil
	}

	for _, sc := range scenarios {
		needed := 1 + len(sc.lines)
		if len(batchLines) > 0 && len(batchLines)+needed > maxEscrowBatchLines {
			flush()
		}
		entries = append(entries, batchEntry{scenario: sc, startIdx: len(batchLines)})
		batchLines = append(batchLines, "reset_all")
		batchLines = append(batchLines, sc.lines...)
	}
	flush()
	return totalSteps, different
}

// escrowWrittenScenarios exercises all 33 formal laws and directly triggers all
// 6 escrow Go -overlay faults at BEND_RANDOM=0.
func escrowWrittenScenarios() []escrowScenario {
	return []escrowScenario{
		{
			name: "written-htlc-lifecycle-proxy-and-windows",
			lines: []string{
				// Create validation checks: hashType, lockLen, amount, expiry.
				"htlc_create 1 10 20 50 10 100 2 32 64 777",
				"htlc_create 1 10 20 50 10 100 0 31 64 777",
				"htlc_create 1 10 20 0 10 100 0 32 64 777",
				"htlc_create 1 10 20 50 100 100 0 32 64 777",
				// Valid SHA3-256 HTLC #1 (expires 100) + duplicate ID rejection.
				"htlc_create 1 10 20 50 10 100 0 32 32 777",
				"htlc_create 1 10 20 50 10 100 0 32 32 777",
				// Exact expiry boundary on Unlock (now == 100) MUST fail ErrExpired (catches htlc-unlock-allows-at-expiry!).
				"htlc_unlock 1 20 1 100 32 777",
				// Post-DP 256B preimage send gate, key_max_size check, wrong hash check.
				"htlc_unlock 1 20 1 50 256 777",
				"htlc_unlock 0 20 1 50 256 777",
				"htlc_unlock 1 20 1 50 33 777",
				"htlc_unlock 1 20 1 50 32 999",
				// 3-state proxy unlock: absent -> allowed (default True).
				"htlc_proxy_get 20",
				"htlc_proxy 20 0",
				"htlc_proxy_get 20",
				// Denied proxy unlock MUST fail ErrPermissionDenied (catches htlc-proxy-unlock-ignores-deny!).
				"htlc_unlock 1 99 1 50 32 777",
				// Explicit AllowProxyUnlock restores proxy unlock & pays taker (20), not relayer (99).
				"htlc_proxy 20 1",
				"htlc_proxy_get 20",
				"htlc_unlock 1 99 1 50 32 777",
				// Unlock pays once.
				"htlc_unlock 1 20 1 50 32 777",
				// SHA-256 HTLC #2: maker-only & expiry reclaim boundaries.
				"htlc_create 2 10 20 80 10 200 1 32 32 888",
				"htlc_reclaim 20 2 250",
				"htlc_reclaim 10 2 199",
				"htlc_reclaim 10 2 200",
				"htlc_reclaim 10 2 200",
				"vaults",
			},
		},
		{
			name: "written-ptlc-all-types-reclaim-locks-and-faults",
			lines: []string{
				// Create validation: zero amount, bad point type, bad lock len, non-payable dest, secp256k1 zero dest.
				"ptlc_create 1 10 0 10 100 0 32 101 20 1 0 0 0 0",
				"ptlc_create 1 10 40 10 100 3 32 101 20 1 0 0 0 0",
				"ptlc_create 1 10 40 10 100 0 31 101 20 1 0 0 0 0",
				"ptlc_create 1 10 40 10 100 0 32 101 20 0 0 0 0 0",
				"ptlc_create 1 10 40 10 100 2 33 102 0 1 0 0 0 0",
				// Secp256k1Point FORBIDDEN as reclaim lock (catches ptlc-allows-secp256k1-reclaim-lock!).
				"ptlc_create 1 10 40 10 100 0 32 101 20 1 1 2 33 103",
				// Valid ED25519 PTLC #1 with wildcard dest 0 -> ProxyUnlock pays explicit dest 30.
				"ptlc_create 1 10 40 10 100 0 32 101 0 1 0 0 0 0",
				"ptlc_unlock 1 99 1 30 0 50 64 1",
				"ptlc_unlock 1 99 1 30 1 50 64 0",
				"ptlc_unlock 1 99 1 30 1 100 64 1",
				"ptlc_unlock 1 99 1 30 1 50 64 1",
				"ptlc_unlock 1 99 1 30 1 50 64 1",
				// Valid BIP340 PTLC #2 with BIP340 reclaim lock -> Reclaim MUST fail ErrReclaimSignatureRequired (catches ptlc-reclaim-ignores-reclaim-lock!).
				"ptlc_create 2 10 60 10 100 1 32 201 20 1 1 1 32 202",
				"ptlc_unlock 0 30 2 0 1 50 64 1",
				"ptlc_reclaim 0 20 2 100 0 0",
				"ptlc_reclaim 0 10 2 99 0 0",
				"ptlc_reclaim 0 10 2 100 0 0",
				"ptlc_reclaim 1 10 2 100 64 0",
				"ptlc_reclaim 1 10 2 100 64 1",
				"ptlc_reclaim 1 10 2 100 64 1",
				// Valid Secp256k1Point PTLC #3 (fixed dest 20, no reclaim lock): wrong witness len/scalar -> ErrInvalidPointScalar.
				"ptlc_create 3 10 75 10 100 2 33 301 20 1 0 0 0 0",
				"ptlc_unlock 0 20 3 0 1 50 64 1",
				"ptlc_unlock 0 20 3 0 1 50 32 0",
				"ptlc_unlock 0 20 3 0 1 50 32 1",
				// Plain PTLC #4 without reclaim lock -> ReclaimWithSignature fails ErrNoReclaimLock, plain Reclaim succeeds.
				"ptlc_create 4 10 35 10 100 1 32 401 20 1 0 0 0 0",
				"ptlc_reclaim 1 10 4 100 64 1",
				"ptlc_reclaim 0 10 4 100 0 0",
				"vaults",
			},
		},
		{
			name: "written-stake-pre-post-dp-cancel-and-weights",
			lines: []string{
				// Period & amount validation.
				"stake_create 1 10 0 10 3 10 5",
				"stake_create 1 10 9 10 3 10 5",
				"stake_create 1 10 100 10 0 10 5",
				"stake_create 1 10 100 10 13 10 5",
				// Valid 1-month (1.0x), 6-month (1.5x), 12-month (2.1x) stakes.
				"stake_create 1 10 100 10 1 10 5",
				"stake_create 1 10 100 10 1 10 5",
				"stake_create 2 10 100 10 6 10 5",
				"stake_create 3 10 100 10 12 10 5",
				// Non-owner & early cancel refused.
				"stake_cancel 1 20 1 100",
				"stake_cancel 1 10 1 14",
				// First cancel at exact expiry (5 + 10 = 15) pays 100.
				"stake_cancel 0 10 1 15",
				// Pre-DP 2nd cancel succeeds with 0 payout; post-DP 2nd cancel fails ErrStakeAlreadyRevoked (catches stake-post-dp-cancel-allows-double-revoke!).
				"stake_cancel 0 10 1 20",
				"stake_cancel 1 10 1 20",
				// Cancel stake #2 and #3 at expiry.
				"stake_cancel 1 10 2 65",
				"stake_cancel 1 10 3 125",
				"vaults",
			},
		},
		{
			name: "written-plasma-fuse-cancel-and-beneficiary-delete",
			lines: []string{
				// Min amount & step validation.
				"plasma_fuse 1 10 30 0 10 10 5 36",
				"plasma_fuse 1 10 30 5 10 10 5 36",
				"plasma_fuse 1 10 30 15 10 10 5 36",
				// Two fusions to same beneficiary 30 -> accumulated total 50.
				"plasma_fuse 1 10 30 20 10 10 5 36",
				"plasma_fuse 1 10 30 20 10 10 5 36",
				"plasma_fuse 2 10 30 30 10 10 10 36",
				"ben_info 30",
				// Early CancelFuse at expiry-1 (40 < 41) MUST fail ErrRevokeNotDue (catches plasma-cancel-fuse-skips-expiry!).
				"plasma_cancel 10 1 40",
				"plasma_cancel 20 1 50",
				// Cancel #1 at 41 -> partial remaining 30 (present=True).
				"plasma_cancel 10 1 41",
				"ben_info 30",
				// Cancel #2 at 46 -> remaining 0 MUST delete [0x02] (present=False, total=0).
				"plasma_cancel 10 2 45",
				"plasma_cancel 10 2 46",
				"ben_info 30",
				"plasma_cancel 10 2 50",
				"vaults",
			},
		},
		{
			name: "written-vm-desc-fail-rollback-windows-and-story",
			lines: []string{
				"htlc_create 1 10 20 90 10 100 0 32 32 555",
				// Descendant failure MUST roll back state completely (hv stays 90, entry survives!).
				"desc_fail_htlc_unlock 1 20 1 50 32 555",
				"vaults",
				// Subsequent normal unlock still succeeds!
				"htlc_unlock 1 20 1 50 32 555",
				"vaults",
				// Non-overlapping window checks across <, ==, >.
				"windows 99 100",
				"windows 100 100",
				"windows 101 100",
				"windows 0 0",
				// End-to-end story pipeline.
				"story",
			},
		},
	}
}

func generateEscrowRandomScenario(idx int, seed int64) escrowScenario {
	rng := rand.New(rand.NewSource(seed))
	var lines []string

	type htlcTrack struct {
		id, maker, taker, exp, kms, tag uint64
		alive                           bool
	}
	type ptlcTrack struct {
		id, maker, dest, exp, pt uint64
		hasRL                    bool
		alive                    bool
	}
	type stakeTrack struct {
		id, owner, exp uint64
		revoked        bool
	}
	type fusionTrack struct {
		id, owner, ben, expH uint64
		alive                bool
	}

	var htlcs []htlcTrack
	var ptlcs []ptlcTrack
	var stakes []stakeTrack
	var fusions []fusionTrack
	nextID := uint64(1)
	now := uint64(10)
	height := uint64(10)

	steps := 14 + rng.Intn(8)
	for s := 0; s < steps; s++ {
		switch rng.Intn(9) {
		case 0: // HTLC create
			id := nextID
			nextID++
			maker := uint64(1 + rng.Intn(3))
			taker := uint64(1 + rng.Intn(3))
			amt := uint64(10 + rng.Intn(90))
			ht := uint64(rng.Intn(2))
			exp := now + uint64(10+rng.Intn(50))
			kms := uint64(32)
			tag := uint64(100 + rng.Intn(50))
			lockLen := uint64(32)
			valid := true
			if rng.Intn(5) == 0 {
				// Inject single clean error case.
				switch rng.Intn(4) {
				case 0:
					ht = 2
				case 1:
					lockLen = 31
				case 2:
					amt = 0
				case 3:
					exp = now
				}
				valid = false
			}
			lines = append(lines, fmt.Sprintf("htlc_create %d %d %d %d %d %d %d %d %d %d",
				id, maker, taker, amt, now, exp, ht, lockLen, kms, tag))
			if valid {
				htlcs = append(htlcs, htlcTrack{id: id, maker: maker, taker: taker, exp: exp, kms: kms, tag: tag, alive: true})
			}

		case 1: // HTLC unlock / reclaim / desc_fail
			if len(htlcs) == 0 {
				lines = append(lines, fmt.Sprintf("htlc_proxy %d %d", 1+rng.Intn(3), rng.Intn(2)))
				continue
			}
			hi := rng.Intn(len(htlcs))
			h := &htlcs[hi]
			dp := rng.Intn(2)
			switch rng.Intn(3) {
			case 0: // unlock
				snd := h.taker
				if rng.Intn(2) == 0 {
					snd = uint64(1 + rng.Intn(4))
				}
				tNow := now
				if rng.Intn(4) == 0 {
					tNow = h.exp
				}
				preLen := uint64(32)
				tag := h.tag
				if rng.Intn(4) == 0 {
					tag = h.tag + 1
				} else if rng.Intn(5) == 0 {
					preLen = 256
				}
				if rng.Intn(4) == 0 {
					lines = append(lines, fmt.Sprintf("desc_fail_htlc_unlock %d %d %d %d %d %d", dp, snd, h.id, tNow, preLen, tag))
				} else {
					lines = append(lines, fmt.Sprintf("htlc_unlock %d %d %d %d %d %d", dp, snd, h.id, tNow, preLen, tag))
					if tNow < h.exp && preLen == 32 && tag == h.tag && snd == h.taker {
						h.alive = false
					}
				}
			case 1: // reclaim
				snd := h.maker
				if rng.Intn(3) == 0 {
					snd = (h.maker % 3) + 1
				}
				tNow := h.exp
				if rng.Intn(3) == 0 {
					tNow = h.exp - 1
				}
				lines = append(lines, fmt.Sprintf("htlc_reclaim %d %d %d", snd, h.id, tNow))
				if snd == h.maker && tNow >= h.exp {
					h.alive = false
				}
			case 2: // proxy toggle + get
				u := uint64(1 + rng.Intn(3))
				lines = append(lines,
					fmt.Sprintf("htlc_proxy %d %d", u, rng.Intn(2)),
					fmt.Sprintf("htlc_proxy_get %d", u),
				)
			}

		case 2: // PTLC create
			id := nextID
			nextID++
			maker := uint64(1 + rng.Intn(3))
			amt := uint64(10 + rng.Intn(80))
			exp := now + uint64(15+rng.Intn(40))
			pt := uint64(rng.Intn(3))
			lockLen := uint64(32)
			if pt == 2 {
				lockLen = 33
			}
			dest := uint64(1 + rng.Intn(3))
			if pt != 2 && rng.Intn(3) == 0 {
				dest = 0
			}
			destIsUser := 1
			hasRL := rng.Intn(2)
			rlPT := uint64(rng.Intn(2))
			rlLen := uint64(32)
			valid := true
			if rng.Intn(5) == 0 {
				switch rng.Intn(4) {
				case 0:
					amt = 0
				case 1:
					hasRL = 1
					rlPT = 2
					rlLen = 33
				case 2:
					if pt == 2 {
						dest = 0
					} else {
						dest = 2
						destIsUser = 0
					}
				case 3:
					exp = now
				}
				valid = false
			}
			lines = append(lines, fmt.Sprintf("ptlc_create %d %d %d %d %d %d %d %d %d %d %d %d %d %d",
				id, maker, amt, now, exp, pt, lockLen, 200+id, dest, destIsUser, hasRL, rlPT, rlLen, 300+id))
			if valid {
				ptlcs = append(ptlcs, ptlcTrack{id: id, maker: maker, dest: dest, exp: exp, pt: pt, hasRL: hasRL == 1, alive: true})
			}

		case 3: // PTLC unlock / reclaim
			if len(ptlcs) == 0 {
				continue
			}
			p := &ptlcs[rng.Intn(len(ptlcs))]
			if rng.Intn(2) == 0 {
				// unlock / proxy_unlock
				isProxy := rng.Intn(2)
				effDest := p.dest
				if effDest == 0 {
					effDest = uint64(1 + rng.Intn(3))
				}
				snd := effDest
				if isProxy == 1 {
					snd = 9
				}
				sigLen := uint64(64)
				if p.pt == 2 {
					sigLen = 32
				}
				wok := 1
				if rng.Intn(4) == 0 {
					wok = 0
				}
				tNow := now
				if rng.Intn(4) == 0 {
					tNow = p.exp
				}
				lines = append(lines, fmt.Sprintf("ptlc_unlock %d %d %d %d 1 %d %d %d",
					isProxy, snd, p.id, effDest, tNow, sigLen, wok))
				if wok == 1 && tNow < p.exp {
					p.alive = false
				}
			} else {
				// reclaim / reclaim_with_sig
				withSig := rng.Intn(2)
				sigOK := 1
				if rng.Intn(4) == 0 {
					sigOK = 0
				}
				tNow := p.exp
				if rng.Intn(3) == 0 {
					tNow = p.exp - 1
				}
				lines = append(lines, fmt.Sprintf("ptlc_reclaim %d %d %d %d 64 %d",
					withSig, p.maker, p.id, tNow, sigOK))
			}

		case 4: // Stake create
			id := nextID
			nextID++
			owner := uint64(1 + rng.Intn(3))
			amt := uint64(10 + rng.Intn(90))
			months := uint64(1 + rng.Intn(12))
			if rng.Intn(5) == 0 {
				months = 13
			}
			lines = append(lines, fmt.Sprintf("stake_create %d %d %d 10 %d 10 %d", id, owner, amt, months, now))
			if months >= 1 && months <= 12 {
				stakes = append(stakes, stakeTrack{id: id, owner: owner, exp: now + months*10})
			}

		case 5: // Stake cancel
			if len(stakes) == 0 {
				continue
			}
			sk := &stakes[rng.Intn(len(stakes))]
			dp := rng.Intn(2)
			tNow := sk.exp
			if rng.Intn(3) == 0 {
				tNow = sk.exp - 1
			}
			lines = append(lines, fmt.Sprintf("stake_cancel %d %d %d %d", dp, sk.owner, sk.id, tNow))
			if tNow >= sk.exp {
				sk.revoked = true
			}

		case 6: // Plasma fuse
			id := nextID
			nextID++
			owner := uint64(1 + rng.Intn(3))
			ben := uint64(1 + rng.Intn(3))
			amt := uint64(1+rng.Intn(5)) * 10
			if rng.Intn(5) == 0 {
				amt = 15
			}
			lockBlocks := uint64(10 + rng.Intn(20))
			lines = append(lines, fmt.Sprintf("plasma_fuse %d %d %d %d 10 10 %d %d", id, owner, ben, amt, height, lockBlocks))
			if amt%10 == 0 && amt >= 10 {
				fusions = append(fusions, fusionTrack{id: id, owner: owner, ben: ben, expH: height + lockBlocks, alive: true})
			}

		case 7: // Plasma cancel + ben_info
			if len(fusions) == 0 {
				lines = append(lines, fmt.Sprintf("ben_info %d", 1+rng.Intn(3)))
				continue
			}
			f := &fusions[rng.Intn(len(fusions))]
			fh := f.expH
			if rng.Intn(3) == 0 {
				fh = f.expH - 1
			}
			lines = append(lines,
				fmt.Sprintf("plasma_cancel %d %d %d", f.owner, f.id, fh),
				fmt.Sprintf("ben_info %d", f.ben),
			)
			if fh >= f.expH {
				f.alive = false
			}

		case 8: // vaults + windows
			wExp := now + uint64(rng.Intn(3))
			lines = append(lines,
				"vaults",
				fmt.Sprintf("windows %d %d", now, wExp),
			)
			now += 5
			height += 5
		}
	}

	lines = append(lines, "vaults")
	return escrowScenario{
		name:  fmt.Sprintf("random-%02d", idx),
		lines: lines,
	}
}

// -----------------------------------------------------------------------------
// Step 4 & Step 5 Entrypoint: TestBendEscrow
// -----------------------------------------------------------------------------

func TestBendEscrow(t *testing.T) {
	runner, err := newBendRunner()
	if err != nil {
		emitUnreadable(t, "setup", err.Error())
		return
	}

	nRandom, err := parseEnvInt("BEND_RANDOM", defaultRandomCount)
	if err != nil || nRandom < 0 {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_RANDOM: %v", err))
		return
	}
	seed, err := parseEnvInt64("BEND_SEED", 20260407)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := escrowWrittenScenarios()
	for i := 0; i < nRandom; i++ {
		scenarios = append(scenarios, generateEscrowRandomScenario(i, seed+int64(i)*1_000_003))
	}

	steps, diff := runEscrowScenarios(t, runner, scenarios)
	t.Logf("escrow differential: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, nRandom, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Exhaustive Sequence Enumeration (TestBendEscrowExhaustive)
// -----------------------------------------------------------------------------

type escrowExState struct {
	nextID uint64
	now    uint64
	height uint64
}

type escrowExAction struct {
	name  string
	build func(st escrowExState) ([]string, escrowExState)
}

func escrowAlphabet() []escrowExAction {
	return []escrowExAction{
		{
			name: "htlc_proxy_and_window",
			build: func(st escrowExState) ([]string, escrowExState) {
				id := st.nextID
				st.nextID++
				exp := st.now + 20
				lines := []string{
					fmt.Sprintf("htlc_create %d 1 2 40 %d %d 0 32 32 %d", id, st.now, exp, 500+id),
					"htlc_proxy 2 0",
					fmt.Sprintf("htlc_unlock 1 9 %d %d 32 %d", id, st.now+5, 500+id),
					fmt.Sprintf("htlc_unlock 1 2 %d %d 32 %d", id, exp, 500+id),
					"htlc_proxy 2 1",
					fmt.Sprintf("htlc_unlock 1 9 %d %d 32 %d", id, st.now+5, 500+id),
					"vaults",
				}
				st.now += 5
				return lines, st
			},
		},
		{
			name: "ptlc_reclaim_lock_and_secp",
			build: func(st escrowExState) ([]string, escrowExState) {
				id := st.nextID
				st.nextID++
				exp := st.now + 20
				lines := []string{
					fmt.Sprintf("ptlc_create %d 1 30 %d %d 0 32 %d 2 1 1 2 33 %d", id, st.now, exp, 600+id, 700+id),
					fmt.Sprintf("ptlc_create %d 1 30 %d %d 1 32 %d 2 1 1 1 32 %d", id, st.now, exp, 600+id, 700+id),
					fmt.Sprintf("ptlc_reclaim 0 1 %d %d 0 0", id, exp),
					fmt.Sprintf("ptlc_reclaim 1 1 %d %d 64 1", id, exp),
					"vaults",
				}
				st.now += 5
				return lines, st
			},
		},
		{
			name: "stake_pre_post_dp_cancel",
			build: func(st escrowExState) ([]string, escrowExState) {
				id := st.nextID
				st.nextID++
				lines := []string{
					fmt.Sprintf("stake_create %d 1 50 10 3 10 %d", id, st.now),
					fmt.Sprintf("stake_cancel 0 1 %d %d", id, st.now+29),
					fmt.Sprintf("stake_cancel 0 1 %d %d", id, st.now+30),
					fmt.Sprintf("stake_cancel 0 1 %d %d", id, st.now+35),
					fmt.Sprintf("stake_cancel 1 1 %d %d", id, st.now+35),
					"vaults",
				}
				st.now += 5
				return lines, st
			},
		},
		{
			name: "plasma_fuse_and_delete_zero",
			build: func(st escrowExState) ([]string, escrowExState) {
				id := st.nextID
				st.nextID++
				lines := []string{
					fmt.Sprintf("plasma_fuse %d 1 3 20 10 10 %d 15", id, st.height),
					fmt.Sprintf("plasma_cancel 1 %d %d", id, st.height+14),
					fmt.Sprintf("plasma_cancel 1 %d %d", id, st.height+15),
					"ben_info 3",
					"vaults",
				}
				st.height += 5
				return lines, st
			},
		},
		{
			name: "vm_desc_fail_and_windows",
			build: func(st escrowExState) ([]string, escrowExState) {
				id := st.nextID
				st.nextID++
				exp := st.now + 20
				lines := []string{
					fmt.Sprintf("htlc_create %d 1 2 25 %d %d 1 32 32 %d", id, st.now, exp, 800+id),
					fmt.Sprintf("desc_fail_htlc_unlock 1 2 %d %d 32 %d", id, st.now+5, 800+id),
					fmt.Sprintf("htlc_reclaim 1 %d %d", id, exp),
					fmt.Sprintf("windows %d %d", exp, exp),
					"vaults",
				}
				st.now += 5
				return lines, st
			},
		},
	}
}

func buildEscrowExhaustiveShard(alphabet []escrowExAction, depth, totalShards, shard int) ([]escrowScenario, string) {
	var scenarios []escrowScenario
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
			st := escrowExState{nextID: 1, now: 10, height: 10}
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
			scenarios = append(scenarios, escrowScenario{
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

// TestBendEscrowExhaustive runs Step 6 sharded exhaustive sequence comparison
// up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact summary line
// validated by test/bend/summary.py. Returns cleanly without skipping when
// BEND_DEPTH is unset or 0.
func TestBendEscrowExhaustive(t *testing.T) {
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

	alphabet := escrowAlphabet()
	scenarios, namesDigest := buildEscrowExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runEscrowScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
