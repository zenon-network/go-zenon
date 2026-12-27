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
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

const (
	lgGenesisTs          uint64 = 1_700_000_000
	lgUserFusedQsrAmount uint64 = 10_000_000_000_000 // 100,000 QSR -> ample fusion plasma
	lgUserBlockPlasma    uint64 = 21_000
	maxLedgerBatchLines         = 400
	lgSporkInfoPrefix    byte   = 0x01
)

var (
	lgSelMethodOk   = [4]byte{0x11, 0x22, 0x33, 0x44}
	lgSelMethodFail = [4]byte{0x55, 0x66, 0x77, 0x88}
)

// -----------------------------------------------------------------------------
// Deterministic Keypairs, Signing & Custom Test Method Helpers
// -----------------------------------------------------------------------------

type lgKeyPair struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
	addr types.Address
}

func lgKeyPairFor(tag string, id uint64) lgKeyPair {
	sum := sha256.Sum256([]byte(fmt.Sprintf("go-zenon-v1-bend-ledger-%s-%d", tag, id)))
	priv := ed25519.NewKeyFromSeed(sum[:ed25519.SeedSize])
	pub := priv.Public().(ed25519.PublicKey)
	return lgKeyPair{
		priv: priv,
		pub:  pub,
		addr: types.PubKeyToAddress(pub),
	}
}

func lgSignAB(b *nom.AccountBlock, kp lgKeyPair) {
	b.Hash = b.ComputeHash()
	b.PublicKey = append([]byte(nil), kp.pub...)
	b.Signature = ed25519.Sign(kp.priv, b.Hash[:])
}

func lgSignMom(m *nom.Momentum, kp lgKeyPair) {
	m.Hash = m.ComputeHash()
	m.PublicKey = append([]byte(nil), kp.pub...)
	m.Signature = ed25519.Sign(kp.priv, m.Hash[:])
}

func lgSyntheticHash(tag string, id uint64) types.Hash {
	sum := sha256.Sum256([]byte(fmt.Sprintf("go-zenon-v1-bend-ledger-hash-%s-%d", tag, id)))
	return types.Hash(sum)
}

func lgSetFrontierPatch(blk *nom.AccountBlock) (*storage.Patch, error) {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	as := chain.NewAccountStoreOverlay(blk.Address, ov)
	if err := as.SetFrontier(blk); err != nil {
		return nil, err
	}
	return ov.Changes(), nil
}

func lgSeedSpork(ms *chain.MomentumStore, id types.Hash, name string, activated bool, enfHeight uint64) error {
	raw, err := (chain.SporkRecord{
		ID:                id,
		Name:              name,
		Description:       name,
		Activated:         activated,
		EnforcementHeight: enfHeight,
	}).EncodeABI()
	if err != nil {
		return err
	}
	var key [1 + types.HashSize]byte
	key[0] = lgSporkInfoPrefix
	copy(key[1:], id[:])
	return ms.GetAccountStore(types.SporkContract).SetStorage(key[:], raw)
}

type lgStubMethod struct {
	name     string
	selector [4]byte
	failErr  error
}

func (m *lgStubMethod) Name() string                              { return m.name }
func (m *lgStubMethod) Selector() [4]byte                         { return m.selector }
func (m *lgStubMethod) ABI() *abi.Method                          { return nil }
func (m *lgStubMethod) ValidateSendBlock(*nom.AccountBlock) error { return nil }
func (m *lgStubMethod) ReceiveBlock(_ abi_common.VmContext, _ *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if m.failErr != nil {
		return nil, m.failErr
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// Bend Trace Batch Runner (test/bend/ledger/trace.bend)
// -----------------------------------------------------------------------------

func (r *bendRunner) runLedgerTraceBatch(lines []string) ([]string, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	tmpDir, err := os.MkdirTemp("", "go-zenon-bend-ledger-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir for ledger trace: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("chmod temp dir for ledger trace: %w", err)
	}

	tracePath := filepath.Join(tmpDir, "commands.txt")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(tracePath, []byte(content), 0o644); err != nil {
		return nil, fmt.Errorf("write ledger trace file: %w", err)
	}

	var cmd *exec.Cmd
	if r.mode == "native" {
		cmd = exec.Command(r.bendBin, "test/bend/ledger/trace.bend", "file", tracePath)
		cmd.Dir = r.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", r.repoRoot+":/work:ro",
			"-v", tmpDir+":/trace:ro",
			r.image,
			"test/bend/ledger/trace.bend", "file", "/trace/commands.txt",
		)
	}

	raw, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("bend ledger trace failed (%s): %v\n%s", r.mode, err, string(raw))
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
		return nil, fmt.Errorf("bend ledger trace produced %d lines for %d commands:\n%s",
			len(out), len(lines), string(raw))
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Live Production Dual-Ledger Harness Over MomentumPool + AccountPool +
// Supervisor + MomentumVM + Verifier
// -----------------------------------------------------------------------------

type lgSendRecord struct {
	id         uint64
	fromID     uint64
	toID       uint64
	block      *nom.AccountBlock
	receivedBy []uint64
}

type ledgerNodeState struct {
	nomEng       storage.KVEngine
	vs           *storage.VersionedStore
	cacheEng     storage.KVEngine
	chainCache   *cache.ChainCache
	mp           *chain.MomentumPool
	ap           *chain.AccountPool
	legacyParams *common.ProtocolParams
	strictParams *common.ProtocolParams
	legacySup    *supervisor.Supervisor
	strictSup    *supervisor.Supervisor
	mvm          *supervisor.MomentumVM
	producer     lgKeyPair
	sporkKP      lgKeyPair

	kps      map[uint64]lgKeyPair
	knownIDs map[uint64]bool
	sends    []*lgSendRecord
	sendByID map[uint64]*lgSendRecord
	nextID   uint64
	momTs    uint64
}

func newLedgerNodeState() (*ledgerNodeState, error) {
	st := &ledgerNodeState{
		producer: lgKeyPairFor("producer", 0),
		sporkKP:  lgKeyPairFor("spork", 0),
		kps:      make(map[uint64]lgKeyPair, 16),
	}
	if err := st.resetAll(); err != nil {
		st.close()
		return nil, err
	}
	return st, nil
}

func (st *ledgerNodeState) close() {
	if st.mp != nil {
		_ = st.mp.Close()
		st.mp = nil
	}
	if st.chainCache != nil {
		_ = st.chainCache.Close()
		st.chainCache = nil
	}
	if st.cacheEng != nil {
		_ = st.cacheEng.Close()
		st.cacheEng = nil
	}
	if st.vs != nil {
		_ = st.vs.Close()
		st.vs = nil
	}
	if st.nomEng != nil {
		_ = st.nomEng.Close()
		st.nomEng = nil
	}
	st.ap = nil
}

func (st *ledgerNodeState) keyPair(id uint64) lgKeyPair {
	if kp, ok := st.kps[id]; ok {
		return kp
	}
	kp := lgKeyPairFor("user", id)
	st.kps[id] = kp
	return kp
}

func (st *ledgerNodeState) resetAll() error {
	st.close()

	legacyParams := common.AlphanetParams().WithGenesis(int64(lgGenesisTs), [20]byte(st.sporkKP.addr))
	strictParams, err := legacyParams.With(func(c *common.ProtocolParamsConfig) {
		c.ReceiverMismatchEnforcementHeight = 1
	})
	if err != nil {
		return err
	}

	nomEng := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		_ = nomEng.Close()
		return err
	}
	cacheEng := storage.NewMemEngine()
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		_ = cacheEng.Close()
		_ = vs.Close()
		_ = nomEng.Close()
		return err
	}

	ap := chain.NewAccountPool(vs)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    vs,
		ChainCache:  cc,
		AccountPool: ap,
		Params:      legacyParams,
	})
	if err != nil {
		_ = cc.Close()
		_ = cacheEng.Close()
		_ = vs.Close()
		_ = nomEng.Close()
		return err
	}

	st.nomEng = nomEng
	st.vs = vs
	st.cacheEng = cacheEng
	st.chainCache = cc
	st.ap = ap
	st.mp = mp
	st.legacyParams = legacyParams
	st.strictParams = strictParams
	st.legacySup = supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Params:     legacyParams,
		ChainCache: cc,
	})
	st.strictSup = supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Params:     strictParams,
		ChainCache: cc,
	})
	st.mvm = supervisor.NewMomentumVM(st.legacySup)
	st.knownIDs = make(map[uint64]bool, 16)
	st.sends = nil
	st.sendByID = make(map[uint64]*lgSendRecord, 16)
	st.nextID = 0
	st.momTs = lgGenesisTs

	// Commit genesis momentum at height 1 with pre-seeded fusion QSR for test accounts
	// 0..31 so every UserSend/UserReceive satisfies real VM.EnoughPlasma with FusedPlasma.
	view := st.vs.AcquireView()
	ov := storage.NewFlatOverlay(view, nil, nil)
	ms := chain.NewMomentumStoreOverlay(ov, nil, nil)
	fusedBytes := common.FromUint64(lgUserFusedQsrAmount).ToBytes32()
	plasmaAS := ms.GetAccountStore(types.PlasmaContract)
	for id := uint64(0); id < 32; id++ {
		kp := st.keyPair(id)
		fk := plasma.FusedAmountKey(kp.addr)
		if err := plasmaAS.SetStorage(fk[:], fusedBytes[:]); err != nil {
			view.Release()
			return err
		}
	}
	changes := ms.MomentumChanges()
	view.Release()

	gen := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		Height:          1,
		TimestampUnix:   st.momTs,
		ChangesHash:     changes.PatchHash(),
	}
	lgSignMom(gen, st.producer)
	return st.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: gen},
		Changes:  changes,
	})
}

func (st *ledgerNodeState) ensurePlasmaFused(id uint64) error {
	if id < 32 {
		return nil
	}
	kp := st.keyPair(id)
	ms, release := st.mp.GetFrontierMomentumStore()
	fk := plasma.FusedAmountKey(kp.addr)
	raw, ok, err := ms.GetAccountStore(types.PlasmaContract).GetStorage(fk[:])
	release()
	if err != nil {
		return err
	}
	if ok && len(raw) > 0 {
		return nil
	}
	return st.commitCustomMomentum(func(msOv *chain.MomentumStore) error {
		fusedBytes := common.FromUint64(lgUserFusedQsrAmount).ToBytes32()
		return msOv.GetAccountStore(types.PlasmaContract).SetStorage(fk[:], fusedBytes[:])
	})
}

func (st *ledgerNodeState) commitCustomMomentum(mutate func(ms *chain.MomentumStore) error) error {
	prev, err := st.mp.Frontier()
	if err != nil || prev == nil {
		return fmt.Errorf("frontier: %v", err)
	}
	view := st.vs.AcquireView()
	ov := storage.NewFlatOverlay(view, nil, nil)
	ms := chain.NewMomentumStoreOverlay(ov, nil, nil)
	if mutate != nil {
		if err := mutate(ms); err != nil {
			view.Release()
			return err
		}
	}
	changes := ms.MomentumChanges()
	view.Release()

	st.momTs += 10
	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    prev.Hash,
		Height:          prev.Height + 1,
		TimestampUnix:   st.momTs,
		ChangesHash:     changes.PatchHash(),
	}
	lgSignMom(m, st.producer)
	return st.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m},
		Changes:  changes,
	})
}

func (st *ledgerNodeState) acctBalanceAndHeight(id uint64) (bal uint64, height uint64, hh types.HashHeight, err error) {
	kp := st.keyPair(id)
	as, release := st.ap.GetFrontierAccountStore(kp.addr)
	defer release()

	b256, err := as.GetBalance(types.ZnnTokenStandard)
	if err != nil {
		return 0, 0, types.ZeroHashHeight, err
	}
	hh, err = as.Identifier()
	if err != nil {
		return 0, 0, types.ZeroHashHeight, err
	}
	bal, _ = b256.Uint64()
	return bal, hh.Height, hh, nil
}

func (st *ledgerNodeState) isSendConfirmed(rec *lgSendRecord) (bool, error) {
	ms, release := st.mp.GetFrontierMomentumStore()
	defer release()
	_, ok, err := ms.GetBlockConfirmationHeight(rec.block.Hash)
	return ok, err
}

func (st *ledgerNodeState) isSendReceived(rec *lgSendRecord) (bool, error) {
	// Check addressee first, then any recorded non-addressee legacy receiver.
	checked := make(map[uint64]bool, 1+len(rec.receivedBy))
	candidates := make([]uint64, 0, 1+len(rec.receivedBy))
	candidates = append(candidates, rec.toID)
	candidates = append(candidates, rec.receivedBy...)
	for _, cid := range candidates {
		if checked[cid] {
			continue
		}
		checked[cid] = true
		kp := st.keyPair(cid)
		as, release := st.ap.GetFrontierAccountStore(kp.addr)
		got, err := as.IsReceived(rec.block.Hash)
		release()
		if err != nil {
			return false, err
		}
		if got {
			return true, nil
		}
	}
	return false, nil
}

func (st *ledgerNodeState) totalValueBreakdown() (tot, sumBals, sumUnrec uint64, err error) {
	for id := range st.knownIDs {
		b, _, _, bErr := st.acctBalanceAndHeight(id)
		if bErr != nil {
			return 0, 0, 0, bErr
		}
		sumBals += b
	}
	for _, rec := range st.sends {
		rcvd, rErr := st.isSendReceived(rec)
		if rErr != nil {
			return 0, 0, 0, rErr
		}
		if !rcvd {
			amt, _ := rec.block.Amount.Uint64()
			sumUnrec += amt
		}
	}
	return sumBals + sumUnrec, sumBals, sumUnrec, nil
}

// fund credits ZNN to id without changing id's account height, preserving any
// existing uncommitted blocks on id by replaying them cleanly on top of the
// updated committed balance.
func (st *ledgerNodeState) fund(id, amt uint64) error {
	if err := st.ensurePlasmaFused(id); err != nil {
		return err
	}
	st.knownIDs[id] = true
	kp := st.keyPair(id)

	hadUncommitted := st.ap.HasUncommittedBlocks(kp.addr)
	var savedOther map[types.Address][]*chain.AccountBlockTransaction
	var savedSelf []*nom.AccountBlock
	if hadUncommitted {
		savedSelf = st.ap.GetUncommittedAccountBlocksByAddress(kp.addr)
		savedOther = make(map[types.Address][]*chain.AccountBlockTransaction)
		for _, a := range st.ap.GetAllUncommittedAddresses() {
			if a == kp.addr {
				continue
			}
			blks := st.ap.GetUncommittedAccountBlocksByAddress(a)
			txs := make([]*chain.AccountBlockTransaction, 0, len(blks))
			for _, b := range blks {
				p, ok := st.ap.GetPatch(a, b.Identifier())
				if !ok {
					return fmt.Errorf("missing patch for uncommitted block %s", b.Hash)
				}
				txs = append(txs, &chain.AccountBlockTransaction{Block: b, Changes: p})
			}
			savedOther[a] = txs
		}
	}

	if err := st.commitCustomMomentum(func(ms *chain.MomentumStore) error {
		cur, err := ms.GetAccountStore(kp.addr).GetBalance(types.ZnnTokenStandard)
		if err != nil {
			return err
		}
		next, ov := cur.Add(common.FromUint64(amt))
		if ov {
			return errors.New("fund uint256 overflow")
		}
		if err := ms.GetAccountStore(kp.addr).SetBalance(types.ZnnTokenStandard, next); err != nil {
			return err
		}
		return ms.SetZnnBalance(kp.addr, next)
	}); err != nil {
		return err
	}

	if !hadUncommitted {
		return nil
	}

	// Rebuild AccountPool on the new committed frontier so uncommitted patches for
	// kp.addr reflect the newly funded balance.
	newAP := chain.NewAccountPool(st.vs)
	for _, txs := range savedOther {
		for _, tx := range txs {
			if err := newAP.ForceAddAccountBlockTransaction(tx); err != nil {
				return err
			}
		}
	}
	for _, blk := range savedSelf {
		vctx := verifier.NewPoolContext(st.mp, newAP, st.legacyParams)
		tx, err := st.legacySup.ApplyBlock(vctx, blk, supervisor.ApplyOptions{
			StrictPoW:            false,
			ContractReceiveRules: false,
			External:             false,
			SkipVerify:           true,
		})
		if err != nil {
			return fmt.Errorf("replay uncommitted after fund: %w", err)
		}
		if err := newAP.ForceAddAccountBlockTransaction(tx); err != nil {
			return err
		}
	}
	// Replace mp's AccountPool cleanly by syncing existing ap via snapshot/restore.
	snap := newAP.SnapshotUncommitted()
	st.ap.RestoreUncommitted(snap)
	return nil
}

// send executes a real UserSend through verifier.VerifyAccountBlock +
// supervisor.Supervisor.ApplyBlock (VM.ApplySend -> VM.ApplyTransfer), directly
// exercising Fault #1 (`ledger-overspend-allowed`).
func (st *ledgerNodeState) send(fromID, toID, amt, reqHeight uint64) (string, error) {
	if err := st.ensurePlasmaFused(fromID); err != nil {
		return "", err
	}
	if err := st.ensurePlasmaFused(toID); err != nil {
		return "", err
	}
	st.knownIDs[fromID] = true
	st.knownIDs[toID] = true

	fromKP := st.keyPair(fromID)
	toKP := st.keyPair(toID)
	_, curH, curHH, err := st.acctBalanceAndHeight(fromID)
	if err != nil {
		return "", err
	}
	frontierMom, err := st.mp.Frontier()
	if err != nil || frontierMom == nil {
		return "", fmt.Errorf("frontier: %v", err)
	}

	var prevHash types.Hash
	if reqHeight > 1 {
		if curH > 0 {
			prevHash = curHH.Hash
		} else {
			prevHash = lgSyntheticHash("prev-send", fromID*1_000+reqHeight)
		}
	}

	blk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Address:              fromKP.addr,
		ToAddress:            toKP.addr,
		Height:               reqHeight,
		PreviousHash:         prevHash,
		MomentumAcknowledged: frontierMom.Identifier(),
		TokenStandard:        types.ZnnTokenStandard,
		Amount:               common.FromUint64(amt),
		FusedPlasma:          lgUserBlockPlasma,
	}
	lgSignAB(blk, fromKP)

	vctx := verifier.NewPoolContext(st.mp, st.ap, st.legacyParams)
	tx, applyErr := st.legacySup.ApplyBlock(vctx, blk, supervisor.ApplyOptions{
		StrictPoW:            true,
		ContractReceiveRules: false,
		External:             true,
		SkipVerify:           false,
	})
	if applyErr != nil {
		status, mapped := mapLedgerSendErr(applyErr)
		if !mapped {
			return "", fmt.Errorf("unexpected send error: %w", applyErr)
		}
		return status, nil
	}

	if err := st.ap.AddAccountBlockTransaction(tx, false, 1, 1); err != nil {
		return "", fmt.Errorf("AccountPool.AddAccountBlockTransaction(send): %w", err)
	}
	rec := &lgSendRecord{
		id:     st.nextID,
		fromID: fromID,
		toID:   toID,
		block:  tx.Block,
	}
	st.sends = append(st.sends, rec)
	st.sendByID[rec.id] = rec
	st.nextID++
	return "Ok", nil
}

func mapLedgerSendErr(err error) (string, bool) {
	switch {
	case errors.Is(err, vmerr.ErrInsufficientBalance):
		return "ErrInsufficientBalance", true
	case errors.Is(err, vmerr.ErrABMHeightMissing),
		errors.Is(err, vmerr.ErrABPrevHashMissing),
		errors.Is(err, vmerr.ErrABPrevHashMustBeZero),
		errors.Is(err, vmerr.ErrABPreviousMissing),
		errors.Is(err, vmerr.ErrABPrevHeightExists),
		errors.Is(err, vmerr.ErrABPrevHasCementedOnTop):
		return "ErrHeightContig", true
	default:
		return "", false
	}
}

// confirm commits the requested sends (plus any prerequisite earlier
// uncommitted receive blocks on those sender accounts) via real
// MomentumVM.ApplyMomentum + MomentumPool.AddMomentumTransaction.
func (st *ledgerNodeState) confirm(ids []uint64) error {
	reqSend := make(map[types.Hash]bool, len(ids))
	senders := make([]types.Address, 0, len(ids))
	seenSender := make(map[types.Address]bool, len(ids))
	for _, sid := range ids {
		rec, ok := st.sendByID[sid]
		if !ok {
			continue
		}
		conf, err := st.isSendConfirmed(rec)
		if err != nil {
			return err
		}
		if conf {
			continue
		}
		reqSend[rec.block.Hash] = true
		if !seenSender[rec.block.Address] {
			seenSender[rec.block.Address] = true
			senders = append(senders, rec.block.Address)
		}
	}

	sort.Slice(senders, func(i, j int) bool {
		return string(senders[i][:]) < string(senders[j][:])
	})

	var toCommit []*nom.AccountBlock
	for _, addr := range senders {
		uncomm := st.ap.GetUncommittedAccountBlocksByAddress(addr)
		// Find the highest requested send block on addr and commit the contiguous
		// uncommitted prefix up to it (rejecting out-of-order skipped unrequested sends).
		lastIdx := -1
		for i, b := range uncomm {
			if reqSend[b.Hash] {
				lastIdx = i
			}
		}
		if lastIdx < 0 {
			continue
		}
		for i := 0; i <= lastIdx; i++ {
			b := uncomm[i]
			if b.IsSendBlock() && !reqSend[b.Hash] {
				return fmt.Errorf("confirm skipped earlier unconfirmed send %s at height %d on %s", b.Hash, b.Height, addr)
			}
			toCommit = append(toCommit, b)
		}
	}

	parentMS, release := st.mp.GetFrontierMomentumStore()
	defer release()
	prev, err := parentMS.Frontier()
	if err != nil || prev == nil {
		return fmt.Errorf("confirm frontier: %v", err)
	}

	st.momTs += 10
	cand := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    prev.Hash,
		Height:          prev.Height + 1,
		TimestampUnix:   st.momTs,
		Content:         nom.NewMomentumContent(toCommit),
	}
	momTx, err := st.mvm.ApplyMomentum(parentMS, &nom.DetailedMomentum{
		Momentum:      cand,
		AccountBlocks: toCommit,
	}, supervisor.ApplyMomentumOptions{
		BuildChangesHash: true,
		SkipHeaderVerify: true,
	})
	if err != nil {
		return fmt.Errorf("MomentumVM.ApplyMomentum: %w", err)
	}
	lgSignMom(momTx.Detailed.Momentum, st.producer)
	return st.mp.AddMomentumTransaction(momTx)
}

// recv executes a real UserReceive through verifier.VerifyAccountBlock +
// supervisor.Supervisor.ApplyBlock (fromHash -> IsReceived & AllowReceiverMismatchWithParams
// -> VM.ApplyReceive), directly exercising Fault #2 (`ledger-receive-twice-allowed`)
// and Fault #3 (`ledger-receiver-mismatch-allowed-post-gate`).
func (st *ledgerNodeState) recv(recvID, sid, reqHeight uint64, strict bool) (string, error) {
	if err := st.ensurePlasmaFused(recvID); err != nil {
		return "", err
	}
	st.knownIDs[recvID] = true

	recvKP := st.keyPair(recvID)
	_, curH, curHH, err := st.acctBalanceAndHeight(recvID)
	if err != nil {
		return "", err
	}
	frontierMom, err := st.mp.Frontier()
	if err != nil || frontierMom == nil {
		return "", fmt.Errorf("frontier: %v", err)
	}

	rec, knownSend := st.sendByID[sid]
	fromHash := lgSyntheticHash("missing-send", sid)
	if knownSend {
		fromHash = rec.block.Hash
	}

	var prevHash types.Hash
	if reqHeight > 1 {
		if curH > 0 {
			prevHash = curHH.Hash
		} else {
			prevHash = lgSyntheticHash("prev-recv", recvID*1_000+reqHeight)
		}
	}

	blk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserReceive,
		Address:              recvKP.addr,
		Height:               reqHeight,
		PreviousHash:         prevHash,
		MomentumAcknowledged: frontierMom.Identifier(),
		FromBlockHash:        fromHash,
		FusedPlasma:          lgUserBlockPlasma,
	}
	lgSignAB(blk, recvKP)

	params := st.legacyParams
	sup := st.legacySup
	if strict {
		params = st.strictParams
		sup = st.strictSup
	}

	vctx := verifier.NewPoolContext(st.mp, st.ap, params)
	tx, applyErr := sup.ApplyBlock(vctx, blk, supervisor.ApplyOptions{
		StrictPoW:            true,
		ContractReceiveRules: false,
		External:             true,
		SkipVerify:           false,
	})
	if applyErr != nil {
		status, mapped := mapLedgerRecvErr(applyErr, knownSend)
		if !mapped {
			return "", fmt.Errorf("unexpected recv error: %w", applyErr)
		}
		return status, nil
	}

	if err := st.ap.AddAccountBlockTransaction(tx, false, 1, 1); err != nil {
		return "", fmt.Errorf("AccountPool.AddAccountBlockTransaction(recv): %w", err)
	}
	if knownSend {
		rec.receivedBy = append(rec.receivedBy, recvID)
	}
	return "Ok", nil
}

func mapLedgerRecvErr(err error, knownSend bool) (string, bool) {
	switch {
	case errors.Is(err, vmerr.ErrABMHeightMissing),
		errors.Is(err, vmerr.ErrABPrevHashMissing),
		errors.Is(err, vmerr.ErrABPrevHashMustBeZero),
		errors.Is(err, vmerr.ErrABPreviousMissing),
		errors.Is(err, vmerr.ErrABPrevHeightExists),
		errors.Is(err, vmerr.ErrABPrevHasCementedOnTop):
		return "ErrHeightContig", true
	case errors.Is(err, vmerr.ErrABFromBlockMissing):
		if knownSend {
			return "ErrUnconfirmed", true
		}
		return "ErrFromMissing", true
	case errors.Is(err, vmerr.ErrABFromBlockReceiverMismatch):
		return "ErrReceiverMismatch", true
	case errors.Is(err, vmerr.ErrABFromBlockAlreadyReceived):
		return "ErrAlreadyReceived", true
	default:
		return "", false
	}
}

// -----------------------------------------------------------------------------
// Subsystem Evaluators (Gate, EmbeddedRefundSpork, Token.Burn() Recovery)
// -----------------------------------------------------------------------------

// evalLGGate calls production vmerr.AllowReceiverMismatch and
// vmerr.AllowReceiverMismatchWithParams directly. Directly catches Fault #3
// (`ledger-receiver-mismatch-allowed-post-gate`).
func evalLGGate(chainID, frontierH, gateH uint64) (allowMismatch, strict bool, err error) {
	if chainID == 0 || gateH == vmerr.ReceiverMismatchEnforcementHeight {
		allowMismatch = vmerr.AllowReceiverMismatch(chainID, frontierH)
		return allowMismatch, !allowMismatch, nil
	}
	params, err := common.AlphanetParams().With(func(c *common.ProtocolParamsConfig) {
		c.ChainIdentifier = chainID
		c.ReceiverMismatchEnforcementHeight = gateH
	})
	if err != nil {
		return false, false, err
	}
	allowMismatch = vmerr.AllowReceiverMismatchWithParams(params, frontierH)
	return allowMismatch, !allowMismatch, nil
}

// evalLGEmbRecv drives real supervisor.Supervisor.GenerateContractReceive ->
// VM.GenerateEmbeddedReceive over a live MomentumPool, directly exercising
// Steps 1–6 (empty-data deposit, method execution, rollback, user/contract
// refund, pre-spork stall) and catching Fault #4 (`ledger-embedded-refund-deposit-blocked`).
func evalLGEmbRecv(refundSpork, senderIsEmb, dataEmpty, methodOk bool, amt uint64) (string, error) {
	producer := lgKeyPairFor("emb-prod", 1)
	sporkKP := lgKeyPairFor("emb-spork", 1)
	userKP := lgKeyPairFor("emb-user", 1)
	params := common.AlphanetParams().WithGenesis(int64(lgGenesisTs), [20]byte(sporkKP.addr))

	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		return "", err
	}
	defer vs.Close()

	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore: vs,
		Params:   params,
	})
	if err != nil {
		return "", err
	}
	defer mp.Close()

	// Build ContractRegistry with recipient PlasmaContract exposing lgSelMethodOk
	// and lgSelMethodFail, and sender TokenContract having no empty-data method.
	regBuilder := supervisor.NewRegistryBuilder()
	regBuilder.RegisterMethod(types.PlasmaContract, 0, &lgStubMethod{
		name:     "TestOk",
		selector: lgSelMethodOk,
	})
	regBuilder.RegisterMethod(types.PlasmaContract, 0, &lgStubMethod{
		name:     "TestFail",
		selector: lgSelMethodFail,
		failErr:  vmerr.ErrInvalidArguments,
	})
	regBuilder.RegisterMethod(types.TokenContract, 0, &lgStubMethod{
		name:     "Other",
		selector: [4]byte{0xde, 0xad, 0xbe, 0xef},
	})
	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Registry: regBuilder.Build(),
		Params:   params,
	})

	// Momentum 1 (genesis).
	m1 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		Height:          1,
		TimestampUnix:   lgGenesisTs,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	lgSignMom(m1, producer)
	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  storage.NewPatch(),
	}); err != nil {
		return "", err
	}

	// Build send block targeted at PlasmaContract.
	var data []byte
	if !dataEmpty {
		if methodOk {
			data = append([]byte(nil), lgSelMethodOk[:]...)
		} else {
			data = append([]byte(nil), lgSelMethodFail[:]...)
		}
	}
	senderAddr := userKP.addr
	blkType := nom.BlockTypeUserSend
	if senderIsEmb {
		senderAddr = types.TokenContract
		blkType = nom.BlockTypeContractSend
	}
	sendBlk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            blkType,
		Address:              senderAddr,
		ToAddress:            types.PlasmaContract,
		Height:               1,
		MomentumAcknowledged: m1.Identifier(),
		TokenStandard:        types.ZnnTokenStandard,
		Amount:               common.FromUint64(amt),
		Data:                 data,
	}
	if senderIsEmb {
		sendBlk.Hash = sendBlk.ComputeHash()
	} else {
		lgSignAB(sendBlk, userKP)
	}
	sendPatch, err := lgSetFrontierPatch(sendBlk)
	if err != nil {
		return "", err
	}

	// Momentum 2: seed EmbeddedRefundSpork (enforced at height 2 when refundSpork == true)
	// and commit sendBlk into PlasmaContract's FIFO mailbox.
	view := vs.AcquireView()
	ov := storage.NewFlatOverlay(view, nil, nil)
	msOv := chain.NewMomentumStoreOverlay(ov, nil, nil)
	if refundSpork {
		if err := lgSeedSpork(msOv, types.EmbeddedRefundSpork, "EmbeddedRefundSpork", true, 2); err != nil {
			view.Release()
			return "", err
		}
	}
	if err := msOv.ApplyAccountBlockCommit(sendBlk, sendPatch, 2); err != nil {
		view.Release()
		return "", err
	}
	m2Changes := msOv.MomentumChanges()
	view.Release()

	m2 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m1.Hash,
		Height:          2,
		TimestampUnix:   lgGenesisTs + 10,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{sendBlk}),
		ChangesHash:     m2Changes.PatchHash(),
	}
	lgSignMom(m2, producer)
	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2, AccountBlocks: []*nom.AccountBlock{sendBlk}},
		Changes:  m2Changes,
	}); err != nil {
		return "", err
	}

	vctx := verifier.NewPoolContext(mp, nil, params)
	tx, rollbackCause, fatalErr := sup.GenerateContractReceive(vctx, types.PlasmaContract, sendBlk.Hash, m2.Identifier(), nil)
	if fatalErr != nil {
		if errors.Is(fatalErr, vmerr.ErrContractMethodNotFound) {
			return "Stalled", nil
		}
		return "", fmt.Errorf("unexpected GenerateContractReceive fatal error: %w", fatalErr)
	}
	if tx == nil || tx.Block == nil {
		return "", errors.New("GenerateContractReceive returned nil tx without fatalErr")
	}

	if rollbackCause == nil {
		if dataEmpty {
			return fmt.Sprintf("Deposited=%d", amt), nil
		}
		return fmt.Sprintf("MethodOk=%d", amt), nil
	}

	if len(tx.Block.DescendantBlocks) == 0 {
		return "RollbackNoRefund", nil
	}
	desc := tx.Block.DescendantBlocks[0]
	refAmt, _ := desc.Amount.Uint64()
	if types.IsEmbeddedAddress(desc.ToAddress) {
		return fmt.Sprintf("RefundContract=%d", refAmt), nil
	}
	return fmt.Sprintf("RefundUser=%d", refAmt), nil
}

// evalLGSporkActive queries real supervisor.AccountVmContext.IsSporkActive
// over a MomentumStore with EmbeddedRefundSpork stored in SporkContract [0x01].
func evalLGSporkActive(activated bool, enfH, height uint64) (bool, error) {
	if height == 0 {
		return false, nil
	}
	ov := storage.NewFlatOverlay(nil, nil, nil)
	ms := chain.NewMomentumStoreOverlay(ov, nil, nil)
	if activated {
		effEnf := enfH
		if effEnf == 0 {
			// Sporks are never active at height <= 1; enf=0 and enf=1 are identical for all h >= 1.
			effEnf = 1
		}
		if err := lgSeedSpork(ms, types.EmbeddedRefundSpork, "EmbeddedRefundSpork", true, effEnf); err != nil {
			return false, err
		}
	}
	ctx := supervisor.NewAccountVmContext(supervisor.AccountVmContextConfig{
		Address:       types.TokenContract,
		MomentumStore: ms,
		SporkHeight:   height,
	})
	return ctx.IsSporkActive(types.EmbeddedRefundSpork), nil
}

// evalLGBSearch calls real verifier.EmbeddedRefundRecoveryHeightWithChecker
// directly, catching Fault #5 (`ledger-burn-recovery-height-off-by-one`).
func evalLGBSearch(activated bool, enfH, lo, hi uint64) (uint64, bool, error) {
	return verifier.EmbeddedRefundRecoveryHeightWithChecker(lo, hi, func(h uint64) (bool, error) {
		return evalLGSporkActive(activated, enfH, h)
	})
}

// evalLGBurnMA drives real verifier.VerifyAccountBlock (momentumAcknowledged ->
// matchesEmbeddedRefundRecovery -> EmbeddedRefundRecoveryHeight) on a real
// TokenContract ContractReceive block over a live MomentumPool, catching Fault #5
// (`ledger-burn-recovery-height-off-by-one`).
func evalLGBurnMA(activated bool, enfH uint64, isEmb, isBurn bool, sendConfH, frontierH, maH uint64) (bool, error) {
	if sendConfH == 0 || frontierH == 0 || sendConfH > frontierH {
		return false, fmt.Errorf("burn_ma requires 1 <= send_conf_h (%d) <= frontier_h (%d)", sendConfH, frontierH)
	}
	if maH == 0 || maH > frontierH {
		return false, nil
	}

	producer := lgKeyPairFor("burn-prod", 1)
	sporkKP := lgKeyPairFor("burn-spork", 1)
	userKP := lgKeyPairFor("burn-user", 1)
	params := common.AlphanetParams().WithGenesis(int64(lgGenesisTs), [20]byte(sporkKP.addr))

	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		return false, err
	}
	defer vs.Close()

	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore: vs,
		Params:   params,
	})
	if err != nil {
		return false, err
	}
	defer mp.Close()

	// Build send block (embedded PillarContract vs user, Token.Burn() selector vs non-burn).
	senderAddr := userKP.addr
	blkType := nom.BlockTypeUserSend
	if isEmb {
		senderAddr = types.PillarContract
		blkType = nom.BlockTypeContractSend
	}
	var data []byte
	if isBurn {
		data = append([]byte(nil), vmerr.TokenBurnSelector[:]...)
	} else {
		data = []byte{0xaa, 0xbb, 0xcc, 0xdd}
	}

	var (
		prevHash types.Hash
		moms     = make([]*nom.Momentum, frontierH+1)
		sendBlk  *nom.AccountBlock
	)

	for h := uint64(1); h <= frontierH; h++ {
		view := vs.AcquireView()
		ov := storage.NewFlatOverlay(view, nil, nil)
		msOv := chain.NewMomentumStoreOverlay(ov, nil, nil)

		if h == 1 && activated {
			effEnf := enfH
			if effEnf == 0 {
				effEnf = 1
			}
			if err := lgSeedSpork(msOv, types.EmbeddedRefundSpork, "EmbeddedRefundSpork", true, effEnf); err != nil {
				view.Release()
				return false, err
			}
		}

		var accBlks []*nom.AccountBlock
		if h == sendConfH {
			maID := types.ZeroHashHeight
			if h > 1 {
				maID = moms[h-1].Identifier()
			}
			sendBlk = &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      1,
				BlockType:            blkType,
				Address:              senderAddr,
				ToAddress:            types.TokenContract,
				Height:               1,
				MomentumAcknowledged: maID,
				TokenStandard:        types.ZnnTokenStandard,
				Amount:               common.FromUint64(10),
				Data:                 data,
			}
			if isEmb {
				sendBlk.Hash = sendBlk.ComputeHash()
			} else {
				lgSignAB(sendBlk, userKP)
			}
			sendPatch, err := lgSetFrontierPatch(sendBlk)
			if err != nil {
				view.Release()
				return false, err
			}
			if err := msOv.ApplyAccountBlockCommit(sendBlk, sendPatch, h); err != nil {
				view.Release()
				return false, err
			}
			accBlks = []*nom.AccountBlock{sendBlk}
		}

		changes := msOv.MomentumChanges()
		view.Release()

		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			PreviousHash:    prevHash,
			Height:          h,
			TimestampUnix:   lgGenesisTs + (h-1)*10,
			Content:         nom.NewMomentumContent(accBlks),
			ChangesHash:     changes.PatchHash(),
		}
		lgSignMom(m, producer)
		if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m, AccountBlocks: accBlks},
			Changes:  changes,
		}); err != nil {
			return false, err
		}
		moms[h] = m
		prevHash = m.Hash
	}

	var statusOk [8]byte
	binary.BigEndian.PutUint64(statusOk[:], 1)
	recvBlk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractReceive,
		Address:              types.TokenContract,
		Height:               1,
		MomentumAcknowledged: moms[maH].Identifier(),
		FromBlockHash:        sendBlk.Hash,
		Data:                 statusOk[:],
	}
	recvBlk.Hash = recvBlk.ComputeHash()

	vctx := verifier.NewPoolContext(mp, nil, params)
	vErr := verifier.VerifyAccountBlock(vctx, recvBlk, false)
	if vErr == nil {
		return true, nil
	}
	if errors.Is(vErr, vmerr.ErrABMAInvalidForAutoGenerated) ||
		errors.Is(vErr, vmerr.ErrABMAMissing) ||
		errors.Is(vErr, vmerr.ErrABFromBlockMissing) ||
		errors.Is(vErr, vmerr.ErrABSequencerNothing) {
		return false, nil
	}
	return false, fmt.Errorf("unexpected VerifyAccountBlock error in burn_ma: %w", vErr)
}

// evalLGStory executes the complete 4-part story_ledger_pipeline() through
// real Go production code (dual-ledger, gate, EmbeddedRefundSpork, burn recovery).
func evalLGStory() (bool, error) {
	st, err := newLedgerNodeState()
	if err != nil {
		return false, err
	}
	defer st.close()

	if err := st.fund(1, 100); err != nil {
		return false, err
	}
	if s, err := st.send(1, 2, 150, 1); err != nil || s != "ErrInsufficientBalance" {
		return false, err
	}
	if s, err := st.send(1, 2, 40, 2); err != nil || s != "ErrHeightContig" {
		return false, err
	}
	if s, err := st.send(1, 2, 40, 1); err != nil || s != "Ok" {
		return false, err
	}
	if s, err := st.recv(2, 0, 1, true); err != nil || s != "ErrUnconfirmed" {
		return false, err
	}
	if err := st.confirm([]uint64{0}); err != nil {
		return false, err
	}
	if s, err := st.recv(3, 0, 1, true); err != nil || s != "ErrReceiverMismatch" {
		return false, err
	}
	if s, err := st.recv(2, 0, 1, true); err != nil || s != "Ok" {
		return false, err
	}
	if s, err := st.recv(2, 0, 2, true); err != nil || s != "ErrAlreadyReceived" {
		return false, err
	}
	tot, _, _, err := st.totalValueBreakdown()
	if err != nil || tot != 100 {
		return false, err
	}
	b1, _, _, err := st.acctBalanceAndHeight(1)
	if err != nil || b1 != 60 {
		return false, err
	}
	b2, _, _, err := st.acctBalanceAndHeight(2)
	if err != nil || b2 != 40 {
		return false, err
	}

	_, s1, err := evalLGGate(1, 9, 10)
	if err != nil || s1 {
		return false, err
	}
	_, s2, err := evalLGGate(1, 10, 10)
	if err != nil || !s2 {
		return false, err
	}
	_, s3, err := evalLGGate(2, 5, 10)
	if err != nil || !s3 {
		return false, err
	}

	o1, err := evalLGEmbRecv(true, true, true, false, 25)
	if err != nil || o1 != "Deposited=25" {
		return false, err
	}
	o2, err := evalLGEmbRecv(false, true, true, false, 25)
	if err != nil || o2 != "Stalled" {
		return false, err
	}
	o3, err := evalLGEmbRecv(true, true, false, false, 25)
	if err != nil || o3 != "RefundContract=25" {
		return false, err
	}
	o4, err := evalLGEmbRecv(false, false, false, false, 25)
	if err != nil || o4 != "RefundUser=25" {
		return false, err
	}

	rH, ok, err := evalLGBSearch(true, 10, 3, 20)
	if err != nil || !ok || rH != 10 {
		return false, err
	}
	bOk, err := evalLGBurnMA(true, 10, true, true, 3, 20, 10)
	if err != nil || !bOk {
		return false, err
	}
	bBad, err := evalLGBurnMA(true, 10, true, false, 3, 20, 10)
	if err != nil || bBad {
		return false, err
	}
	return true, nil
}

// -----------------------------------------------------------------------------
// Single-Command Production Evaluator (All 16 `ledger/trace.bend` Commands)
// -----------------------------------------------------------------------------

func (st *ledgerNodeState) evalCommand(line string) (nodeLine string, checkErr string, unreadableErr string) {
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

	case "fund":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("fund bad args: %v", args)
		}
		aID, err1 := strconv.ParseUint(args[0], 10, 64)
		amt, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("fund parse: %v", args)
		}
		if err := st.fund(aID, amt); err != nil {
			return "", "", fmt.Sprintf("fund: %v", err)
		}
		bal, _, _, err := st.acctBalanceAndHeight(aID)
		if err != nil {
			return "", "", fmt.Sprintf("fund bal: %v", err)
		}
		tot, _, _, err := st.totalValueBreakdown()
		if err != nil {
			return "", "", fmt.Sprintf("fund total: %v", err)
		}
		return fmt.Sprintf("fund ok bal=%d total=%d", bal, tot), "", ""

	case "send":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("send bad args: %v", args)
		}
		frID, err1 := strconv.ParseUint(args[0], 10, 64)
		toID, err2 := strconv.ParseUint(args[1], 10, 64)
		amt, err3 := strconv.ParseUint(args[2], 10, 64)
		h, err4 := strconv.ParseUint(args[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("send parse: %v", args)
		}
		status, err := st.send(frID, toID, amt, h)
		if err != nil {
			return "", "", fmt.Sprintf("send: %v", err)
		}
		bal, curH, _, err := st.acctBalanceAndHeight(frID)
		if err != nil {
			return "", "", fmt.Sprintf("send bal: %v", err)
		}
		tot, _, _, err := st.totalValueBreakdown()
		if err != nil {
			return "", "", fmt.Sprintf("send total: %v", err)
		}
		return fmt.Sprintf("send %s next_id=%d bal=%d h=%d total=%d", status, st.nextID, bal, curH, tot), "", ""

	case "confirm":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("confirm bad args: %v", args)
		}
		ids, err := parseRWNatCSV(args[0])
		if err != nil {
			return "", "", fmt.Sprintf("confirm parse: %v", err)
		}
		if err := st.confirm(ids); err != nil {
			return "", "", fmt.Sprintf("confirm: %v", err)
		}
		tot, _, _, err := st.totalValueBreakdown()
		if err != nil {
			return "", "", fmt.Sprintf("confirm total: %v", err)
		}
		return fmt.Sprintf("confirm ok total=%d", tot), "", ""

	case "recv":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("recv bad args: %v", args)
		}
		rID, err1 := strconv.ParseUint(args[0], 10, 64)
		sid, err2 := strconv.ParseUint(args[1], 10, 64)
		h, err3 := strconv.ParseUint(args[2], 10, 64)
		strict, err4 := parsePRBool(args[3])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("recv parse: %v", args)
		}
		status, err := st.recv(rID, sid, h, strict)
		if err != nil {
			return "", "", fmt.Sprintf("recv: %v", err)
		}
		bal, curH, _, err := st.acctBalanceAndHeight(rID)
		if err != nil {
			return "", "", fmt.Sprintf("recv bal: %v", err)
		}
		tot, _, _, err := st.totalValueBreakdown()
		if err != nil {
			return "", "", fmt.Sprintf("recv total: %v", err)
		}
		return fmt.Sprintf("recv %s bal=%d h=%d total=%d", status, bal, curH, tot), "", ""

	case "bal":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("bal bad args: %v", args)
		}
		aID, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("bal parse: %v", args)
		}
		bal, _, _, err := st.acctBalanceAndHeight(aID)
		if err != nil {
			return "", "", fmt.Sprintf("bal: %v", err)
		}
		return fmt.Sprintf("bal %d", bal), "", ""

	case "height":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("height bad args: %v", args)
		}
		aID, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("height parse: %v", args)
		}
		_, curH, _, err := st.acctBalanceAndHeight(aID)
		if err != nil {
			return "", "", fmt.Sprintf("height: %v", err)
		}
		return fmt.Sprintf("height %d", curH), "", ""

	case "send_info":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("send_info bad args: %v", args)
		}
		sid, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("send_info parse: %v", args)
		}
		rec, ok := st.sendByID[sid]
		if !ok {
			return "send_info None", "", ""
		}
		conf, err := st.isSendConfirmed(rec)
		if err != nil {
			return "", "", fmt.Sprintf("send_info conf: %v", err)
		}
		rcvd, err := st.isSendReceived(rec)
		if err != nil {
			return "", "", fmt.Sprintf("send_info rcvd: %v", err)
		}
		amt, _ := rec.block.Amount.Uint64()
		return fmt.Sprintf("send_info Some=%d:%d:%d:%d:%s:%s",
			rec.id, rec.fromID, rec.toID, amt, bendBool(conf), bendBool(rcvd)), "", ""

	case "total_value":
		tot, sb, su, err := st.totalValueBreakdown()
		if err != nil {
			return "", "", fmt.Sprintf("total_value: %v", err)
		}
		return fmt.Sprintf("total_value total=%d bals=%d unrec=%d", tot, sb, su), "", ""

	case "gate":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("gate bad args: %v", args)
		}
		cid, err1 := strconv.ParseUint(args[0], 10, 64)
		fh, err2 := strconv.ParseUint(args[1], 10, 64)
		gh, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("gate parse: %v", args)
		}
		allowM, strict, err := evalLGGate(cid, fh, gh)
		if err != nil {
			return "", "", fmt.Sprintf("gate: %v", err)
		}
		return fmt.Sprintf("gate allow_mismatch=%s strict=%s", bendBool(allowM), bendBool(strict)), "", ""

	case "emb_recv":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("emb_recv bad args: %v", args)
		}
		rp, err1 := parsePRBool(args[0])
		emb, err2 := parsePRBool(args[1])
		dt, err3 := parsePRBool(args[2])
		mok, err4 := parsePRBool(args[3])
		amt, err5 := strconv.ParseUint(args[4], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return "", "", fmt.Sprintf("emb_recv parse: %v", args)
		}
		out, err := evalLGEmbRecv(rp, emb, dt, mok, amt)
		if err != nil {
			return "", "", fmt.Sprintf("emb_recv: %v", err)
		}
		return "emb_recv " + out, "", ""

	case "rollback":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("rollback bad args: %v", args)
		}
		rp, err1 := parsePRBool(args[0])
		emb, err2 := parsePRBool(args[1])
		amt, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("rollback parse: %v", args)
		}
		out, err := evalLGEmbRecv(rp, emb, false, false, amt)
		if err != nil {
			return "", "", fmt.Sprintf("rollback: %v", err)
		}
		return "rollback " + out, "", ""

	case "spork_active":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("spork_active bad args: %v", args)
		}
		act, err1 := parsePRBool(args[0])
		enf, err2 := strconv.ParseUint(args[1], 10, 64)
		h, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("spork_active parse: %v", args)
		}
		got, err := evalLGSporkActive(act, enf, h)
		if err != nil {
			return "", "", fmt.Sprintf("spork_active: %v", err)
		}
		return "spork_active " + bendBool(got), "", ""

	case "bsearch":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("bsearch bad args: %v", args)
		}
		act, err1 := parsePRBool(args[0])
		enf, err2 := strconv.ParseUint(args[1], 10, 64)
		lo, err3 := strconv.ParseUint(args[2], 10, 64)
		hi, err4 := strconv.ParseUint(args[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("bsearch parse: %v", args)
		}
		h, ok, err := evalLGBSearch(act, enf, lo, hi)
		if err != nil {
			return "", "", fmt.Sprintf("bsearch: %v", err)
		}
		if !ok {
			return "bsearch None", "", ""
		}
		return fmt.Sprintf("bsearch Some=%d", h), "", ""

	case "burn_ma":
		if len(args) != 7 {
			return "", "", fmt.Sprintf("burn_ma bad args: %v", args)
		}
		act, err1 := parsePRBool(args[0])
		enf, err2 := strconv.ParseUint(args[1], 10, 64)
		emb, err3 := parsePRBool(args[2])
		brn, err4 := parsePRBool(args[3])
		sch, err5 := strconv.ParseUint(args[4], 10, 64)
		frh, err6 := strconv.ParseUint(args[5], 10, 64)
		mah, err7 := strconv.ParseUint(args[6], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil || err7 != nil {
			return "", "", fmt.Sprintf("burn_ma parse: %v", args)
		}
		ok, err := evalLGBurnMA(act, enf, emb, brn, sch, frh, mah)
		if err != nil {
			return "", "", fmt.Sprintf("burn_ma: %v", err)
		}
		return "burn_ma " + bendBool(ok), "", ""

	case "story":
		ok, err := evalLGStory()
		if err != nil {
			return "", "", fmt.Sprintf("story: %v", err)
		}
		return "story " + bendBool(ok), "", ""

	default:
		return "", "", fmt.Sprintf("unknown ledger trace command %q", cmd)
	}
}

// -----------------------------------------------------------------------------
// Scenario Runner (Exact spec/09 §4.2 bend-diff / bend-check / bend-unreadable)
// -----------------------------------------------------------------------------

type ledgerScenario struct {
	name  string
	lines []string
}

func runLedgerScenarios(t *testing.T, runner *bendRunner, scenarios []ledgerScenario) (totalSteps, totalDiff int) {
	t.Helper()

	type scenarioSpan struct {
		name  string
		start int
		count int
	}

	st, err := newLedgerNodeState()
	if err != nil {
		emitUnreadable(t, "ledger-init", err.Error())
		return 0, 0
	}
	defer st.close()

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
			if len(spans) > 0 && len(batchLines)+extra > maxLedgerBatchLines {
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

		modelOut, err := runner.runLedgerTraceBatch(batchLines)
		if err != nil {
			emitUnreadable(t, "ledger-batch", err.Error())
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
// Written Scenarios Covering All 20 Laws & All 5 Go -overlay Faults (Step 4 & 5)
// -----------------------------------------------------------------------------

func ledgerWrittenScenarios() []ledgerScenario {
	return []ledgerScenario{
		{
			// Laws 1, 2, 3, 4: Value conservation, overspend refusal (Fault #1),
			// debit+unconfirmed send, strict send height contiguity.
			name: "dual-ledger-overspend-and-send-contiguity",
			lines: []string{
				"fund 1 100",
				"total_value",
				"send 1 2 150 1", // Fault #1 (`ledger-overspend-allowed`) -> Ok bal=0 total=150 instead of ErrInsufficientBalance
				"send 1 2 101 1", // boundary bal+1
				"send 1 2 40 2",  // height gap (want 1)
				"send 1 2 40 0",  // height 0
				"send 1 2 40 1",  // exact valid send sid=0
				"send_info 0",
				"send 1 2 60 2", // drain exact remaining 60 -> bal=0, sid=1
				"send 1 2 1 3",  // overspend on zero balance
				"send 1 2 0 3",  // 0-value send succeeds
				"bal 1",
				"height 1",
				"total_value",
			},
		},
		{
			// Laws 5, 6, 9, 10, 11, 12: Momentum confirmation, unconfirmed/missing
			// refusal, receive contiguity, receive-once (Fault #2), exact credit.
			name: "confirm-and-receive-once-lifecycle",
			lines: []string{
				"fund 1 200",
				"send 1 2 75 1", // sid=0
				"send 1 3 25 2", // sid=1
				"recv 2 99 1 1", // missing send
				"recv 2 0 1 1",  // unconfirmed send
				"confirm 0",     // momentum only confirms sid=0
				"send_info 0",
				"send_info 1",
				"bal 1",
				"bal 2",
				"total_value",
				"recv 2 0 2 1", // receive height gap (want 1)
				"recv 2 0 0 1", // receive height 0
				"recv 2 0 1 1", // valid receive sid=0
				"send_info 0",
				"bal 2",
				"height 2",
				"recv 2 0 2 1", // Fault #2 (`ledger-receive-twice-allowed`) -> Ok bal=150 instead of ErrAlreadyReceived
				"confirm 1",
				"recv 3 1 1 1",
				"recv 3 1 2 1", // second double-receive check on acct 3
				"total_value",
			},
		},
		{
			// Laws 7, 8: Mainnet 10,109,240 addressee gate & strict vs legacy receive
			// (Fault #3 `ledger-receiver-mismatch-allowed-post-gate`).
			name: "mainnet-receiver-mismatch-height-gate",
			lines: []string{
				"gate 1 0 10109240",
				"gate 1 10109239 10109240",
				"gate 1 10109240 10109240", // Fault #3 -> allow_mismatch=True instead of False
				"gate 1 10109241 10109240",
				"gate 2 0 10109240", // non-mainnet always strict
				"gate 2 5 10",
				"gate 0 0 10",
				"gate 1 9 10",
				"gate 1 10 10",
				"fund 1 100",
				"send 1 2 50 1",
				"confirm 0",
				"recv 3 0 1 1", // strict=True rejects wrong receiver (also hits Fault #3!)
				"recv 3 0 1 0", // strict=False (pre-gate legacy) accepts mismatch while conserving value
				"recv 3 0 2 0", // same receiver cannot double-receive even in legacy mode
				"bal 3",
				"total_value",
			},
		},
		{
			// Laws 13, 14, 15, 16: EmbeddedRefundSpork deposit vs pre-spork stall &
			// rollback refund (Fault #4 `ledger-embedded-refund-deposit-blocked`).
			name: "embedded-refund-spork-deposit-and-rollback",
			lines: []string{
				"emb_recv 1 1 1 0 25", // Fault #4 -> RefundContract=25 instead of Deposited=25
				"emb_recv 1 1 1 1 0",  // post-spork empty contract deposit of 0
				"emb_recv 1 1 1 0 100",
				"emb_recv 0 1 1 0 25", // pre-spork empty contract send stalls
				"emb_recv 0 1 1 1 1",  // pre-spork empty contract send stalls even if method_ok=1
				"emb_recv 0 1 1 0 0",  // pre-spork empty contract send with amt=0 -> RollbackNoRefund
				"emb_recv 1 1 0 1 40", // valid method execution
				"emb_recv 0 0 0 1 40",
				"emb_recv 1 0 0 0 30", // user sender failure -> RefundUser post-spork
				"emb_recv 0 0 0 0 30", // user sender failure -> RefundUser pre-spork
				"emb_recv 1 0 1 0 30", // user sender empty data -> RefundUser
				"emb_recv 1 0 0 0 0",  // user sender failure amt=0 -> RollbackNoRefund
				"emb_recv 1 1 0 0 50", // contract sender failure post-spork -> RefundContract
				"emb_recv 0 1 0 0 50", // contract sender failure pre-spork -> Stalled
				"rollback 1 1 50",
				"rollback 0 1 50",
				"rollback 1 0 50",
				"rollback 0 0 50",
				"rollback 1 1 0",
			},
		},
		{
			// Laws 17, 18, 19: Spork height-1 inactivity, Token.Burn() recovery
			// height binary search & ContractReceive MA validation
			// (Fault #5 `ledger-burn-recovery-height-off-by-one`).
			name: "token-burn-recovery-bsearch-and-ma-validation",
			lines: []string{
				"spork_active 1 1 1",  // height 1 ALWAYS inactive
				"spork_active 1 1 2",  // height 2 active
				"spork_active 1 10 9", // before enforcement
				"spork_active 1 10 10",
				"spork_active 0 1 10",       // unactivated
				"bsearch 1 10 3 20",         // Fault #5 -> Some=11 instead of Some=10
				"bsearch 1 1 1 10",          // height-1 inactive -> earliest active is 2
				"bsearch 1 20 5 20",         // boundary at hi
				"bsearch 1 5 5 20",          // boundary at lo
				"bsearch 1 25 5 20",         // inactive at frontier -> None
				"bsearch 0 5 5 20",          // unactivated -> None
				"bsearch 1 5 15 10",         // empty range hi < lo -> None
				"burn_ma 1 10 1 1 3 20 10",  // valid recovery at exact earliest height 10 (Fault #5 -> False!)
				"burn_ma 1 10 1 1 3 20 11",  // off-by-one MA rejected (Fault #5 -> True!)
				"burn_ma 1 10 1 1 3 20 9",   // pre-spork MA rejected
				"burn_ma 1 10 1 1 3 20 3",   // exact sendConfHeight always valid
				"burn_ma 1 10 1 0 3 20 10",  // non-burn selector rejected for recovery
				"burn_ma 1 10 0 1 3 20 10",  // non-embedded sender rejected for recovery
				"burn_ma 1 10 1 1 10 20 12", // already active at sendConfHeight -> no recovery shift
				"burn_ma 0 10 1 1 3 20 10",  // spork inactive -> recovery rejected
				"burn_ma 1 1 1 1 1 10 2",    // height-1 send recovers at height 2
			},
		},
		{
			// Law 20: End-to-end concrete verification story + multi-hop value conservation.
			name: "end-to-end-story-and-multi-hop-chain",
			lines: []string{
				"story",
				"fund 1 100",
				"fund 2 50",
				"send 1 2 30 1", // sid=0
				"confirm 0",
				"recv 2 0 1 1",  // acct 2 now has 80 at h=1 (uncommitted recv)
				"send 2 3 60 2", // sid=1 chained on top of uncommitted recv
				"confirm 1",     // commits acct 2's recv(h=1) + send(h=2) in one momentum!
				"recv 3 1 1 1",
				"fund 1 25",     // fund on clean acct 1
				"send 1 3 95 2", // drain exact 95 (70 + 25) -> sid=2
				"fund 1 10",     // fund on acct 1 WHILE sid=2 is still uncommitted!
				"bal 1",
				"confirm 2",
				"recv 3 2 2 1",
				"bal 1",
				"bal 2",
				"bal 3",
				"height 1",
				"height 2",
				"height 3",
				"total_value",
			},
		},
	}
}

// -----------------------------------------------------------------------------
// Seeded Deterministic Randomized Generator (Step 4: BEND_RANDOM, default 40)
// -----------------------------------------------------------------------------

func generateLedgerRandomScenario(idx int, seed int64) ledgerScenario {
	rng := rand.New(rand.NewSource(seed))
	var lines []string

	// Local shadow tracker ONLY for generating valid Zenon confirmation order
	// and realistic mixed valid/invalid queries (the oracle is Bend, NOT Go).
	type genSend struct {
		id     uint64
		from   uint64
		to     uint64
		amt    uint64
		conf   bool
		rcvd   bool
		recvBy uint64
	}
	bal := map[uint64]uint64{1: 0, 2: 0, 3: 0, 4: 0}
	ht := map[uint64]uint64{1: 0, 2: 0, 3: 0, 4: 0}
	var sends []*genSend

	// Seed initial funding across accounts 1..3.
	for a := uint64(1); a <= 3; a++ {
		amt := uint64(20 + rng.Intn(80))
		lines = append(lines, fmt.Sprintf("fund %d %d", a, amt))
		bal[a] += amt
	}

	// Random dual-ledger operations (10 steps).
	for step := 0; step < 10; step++ {
		switch rng.Intn(7) {
		case 0: // valid or overspend send
			fr := uint64(1 + rng.Intn(4))
			to := uint64(1 + rng.Intn(4))
			if to == fr {
				to = (fr % 4) + 1
			}
			var amt uint64
			if bal[fr] > 0 && rng.Intn(3) != 0 {
				amt = uint64(rng.Intn(int(bal[fr]) + 1))
			} else {
				amt = bal[fr] + uint64(1+rng.Intn(40))
			}
			h := ht[fr] + 1
			if rng.Intn(5) == 0 {
				// Deliberate height contiguity error.
				h = ht[fr] + 2
			}
			lines = append(lines, fmt.Sprintf("send %d %d %d %d", fr, to, amt, h))
			if h == ht[fr]+1 && amt <= bal[fr] {
				bal[fr] -= amt
				ht[fr]++
				sends = append(sends, &genSend{id: uint64(len(sends)), from: fr, to: to, amt: amt})
			}

		case 1: // confirm next unconfirmed send(s) in per-sender FIFO order
			var toConf []string
			for _, s := range sends {
				if !s.conf {
					toConf = append(toConf, strconv.FormatUint(s.id, 10))
					s.conf = true
					if len(toConf) >= 2 {
						break
					}
				}
			}
			if len(toConf) == 0 {
				lines = append(lines, "confirm -")
			} else {
				lines = append(lines, "confirm "+strings.Join(toConf, ","))
			}

		case 2: // receive (valid, unconfirmed, wrong addressee, double-receive, or missing)
			if len(sends) == 0 {
				lines = append(lines, "recv 2 9 1 1")
				break
			}
			s := sends[rng.Intn(len(sends))]
			strict := 1
			r := s.to
			if s.rcvd {
				// Test double-receive by the original receiver (exercises real AccountStore.IsReceived).
				r = s.recvBy
				if r != s.to {
					strict = 0
				}
			} else if rng.Intn(3) == 0 {
				// Wrong addressee: test either strict rejection or legacy acceptance.
				r = (s.to % 4) + 1
				strict = rng.Intn(2)
			}
			h := ht[r] + 1
			if rng.Intn(6) == 0 {
				h = ht[r] + 2
			}
			lines = append(lines, fmt.Sprintf("recv %d %d %d %d", r, s.id, h, strict))
			if h == ht[r]+1 && s.conf && !s.rcvd && (strict == 0 || r == s.to) {
				bal[r] += s.amt
				ht[r]++
				s.rcvd = true
				s.recvBy = r
			}

		case 3: // query bal, height, send_info, total_value
			a := uint64(1 + rng.Intn(4))
			lines = append(lines,
				fmt.Sprintf("bal %d", a),
				fmt.Sprintf("height %d", a),
				"total_value",
			)
			if len(sends) > 0 {
				lines = append(lines, fmt.Sprintf("send_info %d", rng.Intn(len(sends)+1)))
			}

		case 4: // mainnet height gate
			cid := uint64(1 + rng.Intn(3))
			gateH := uint64(10 + rng.Intn(50))
			if rng.Intn(2) == 0 {
				gateH = vmerr.ReceiverMismatchEnforcementHeight
			}
			fh := gateH - 1 + uint64(rng.Intn(3))
			lines = append(lines, fmt.Sprintf("gate %d %d %d", cid, fh, gateH))

		case 5: // EmbeddedRefundSpork deposit & rollback
			rp := rng.Intn(2)
			emb := rng.Intn(2)
			dt := rng.Intn(2)
			mok := rng.Intn(2)
			amt := uint64(rng.Intn(60))
			lines = append(lines,
				fmt.Sprintf("emb_recv %d %d %d %d %d", rp, emb, dt, mok, amt),
				fmt.Sprintf("rollback %d %d %d", rp, emb, amt),
			)

		case 6: // spork_active, bsearch, burn_ma (canonical heights >= 1)
			act := rng.Intn(2)
			enf := uint64(1 + rng.Intn(18))
			lo := uint64(1 + rng.Intn(10))
			hi := lo + uint64(rng.Intn(14))
			ma := uint64(1 + rng.Intn(int(hi)+1))
			if act == 1 && enf >= lo && enf <= hi && rng.Intn(2) == 0 {
				ma = enf
				if ma == 1 {
					ma = 2
				}
			}
			lines = append(lines,
				fmt.Sprintf("spork_active %d %d %d", act, enf, 1+rng.Intn(20)),
				fmt.Sprintf("bsearch %d %d %d %d", act, enf, lo, hi),
				fmt.Sprintf("burn_ma %d %d %d %d %d %d %d", act, enf, rng.Intn(2), rng.Intn(2), lo, hi, ma),
			)
		}
	}

	lines = append(lines, "total_value")
	return ledgerScenario{
		name:  fmt.Sprintf("random-%02d", idx),
		lines: lines,
	}
}

// -----------------------------------------------------------------------------
// Step 4 & Step 5 Entrypoint: TestBendLedger
// -----------------------------------------------------------------------------

func TestBendLedger(t *testing.T) {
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

	scenarios := ledgerWrittenScenarios()
	for i := 0; i < nRandom; i++ {
		scenarios = append(scenarios, generateLedgerRandomScenario(i, seed+int64(i)*1_000_003))
	}

	steps, diff := runLedgerScenarios(t, runner, scenarios)
	t.Logf("ledger differential: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, nRandom, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Exhaustive Sequence Enumeration (TestBendLedgerExhaustive)
// -----------------------------------------------------------------------------

type ledgerExState struct {
	step      uint64
	funded    bool
	h1        uint64
	h2        uint64
	h3        uint64
	nextID    uint64
	unconfIDs []uint64
	confID    int64 // latest confirmed unreceived send to acct 2, or -1
}

type ledgerExAction struct {
	name  string
	build func(st ledgerExState) ([]string, ledgerExState)
}

func ledgerAlphabet() []ledgerExAction {
	return []ledgerExAction{
		{
			name: "fund_and_send",
			build: func(st ledgerExState) ([]string, ledgerExState) {
				st.step++
				var lines []string
				lines = append(lines, "fund 1 50")
				st.funded = true
				st.h1++
				sid := st.nextID
				st.nextID++
				lines = append(lines,
					fmt.Sprintf("send 1 2 999 %d", st.h1), // overspend refused
					fmt.Sprintf("send 1 2 20 %d", st.h1),  // valid send
					fmt.Sprintf("send_info %d", sid),
					"total_value",
				)
				st.unconfIDs = append(st.unconfIDs, sid)
				return lines, st
			},
		},
		{
			name: "confirm_and_recv_once",
			build: func(st ledgerExState) ([]string, ledgerExState) {
				st.step++
				var lines []string
				if len(st.unconfIDs) > 0 {
					sid := st.unconfIDs[0]
					st.unconfIDs = st.unconfIDs[1:]
					lines = append(lines,
						fmt.Sprintf("recv 2 %d %d 1", sid, st.h2+1), // unconfirmed refused
						fmt.Sprintf("confirm %d", sid),
					)
					st.confID = int64(sid)
				} else {
					lines = append(lines, "confirm -")
				}
				if st.confID >= 0 {
					sid := uint64(st.confID)
					st.h2++
					lines = append(lines,
						fmt.Sprintf("recv 3 %d %d 1", sid, st.h3+1), // strict mismatch refused
						fmt.Sprintf("recv 2 %d %d 1", sid, st.h2),   // valid receive
						fmt.Sprintf("recv 2 %d %d 1", sid, st.h2+1), // double receive refused
						"total_value",
					)
					st.confID = -1
				} else {
					lines = append(lines, fmt.Sprintf("recv 2 99 %d 1", st.h2+1))
				}
				return lines, st
			},
		},
		{
			name: "mainnet_gate_check",
			build: func(st ledgerExState) ([]string, ledgerExState) {
				st.step++
				return []string{
					"gate 1 10109239 10109240",
					"gate 1 10109240 10109240",
					fmt.Sprintf("gate %d %d 10", 1+(st.step%2), 9+(st.step%2)),
				}, st
			},
		},
		{
			name: "emb_refund_deposit_and_stall",
			build: func(st ledgerExState) ([]string, ledgerExState) {
				st.step++
				amt := 10 + st.step*5
				return []string{
					fmt.Sprintf("emb_recv 1 1 1 0 %d", amt),
					fmt.Sprintf("emb_recv 0 1 1 0 %d", amt),
					fmt.Sprintf("rollback 1 1 %d", amt),
					fmt.Sprintf("rollback 0 0 %d", amt),
				}, st
			},
		},
		{
			name: "burn_recovery_bsearch",
			build: func(st ledgerExState) ([]string, ledgerExState) {
				st.step++
				enf := 5 + st.step*3
				return []string{
					fmt.Sprintf("spork_active 1 1 %d", 1+(st.step%2)),
					fmt.Sprintf("bsearch 1 %d 2 %d", enf, enf+6),
					fmt.Sprintf("burn_ma 1 %d 1 1 2 %d %d", enf, enf+6, enf),
					fmt.Sprintf("burn_ma 1 %d 1 0 2 %d %d", enf, enf+6, enf),
				}, st
			},
		},
	}
}

func buildLedgerExhaustiveShard(alphabet []ledgerExAction, depth, totalShards, shard int) ([]ledgerScenario, string) {
	var scenarios []ledgerScenario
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
			st := ledgerExState{confID: -1}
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
			scenarios = append(scenarios, ledgerScenario{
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

// TestBendLedgerExhaustive runs Step 6 sharded exhaustive sequence comparison
// up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact summary line
// validated by test/bend/summary.py. Returns cleanly without skipping when
// BEND_DEPTH is unset or 0.
func TestBendLedgerExhaustive(t *testing.T) {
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

	alphabet := ledgerAlphabet()
	scenarios, namesDigest := buildLedgerExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runLedgerScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
