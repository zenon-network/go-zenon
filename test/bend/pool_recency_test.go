//go:build bendrules

package bend_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	poolRecencyTraceRelPath      = "test/bend/pool_recency/trace.bend"
	poolRecencyDefaultRandomSeed = int64(20260404)
	maxPoolRecencyBatchLines     = 350

	prSporkInfoStoragePrefix byte = 0x01
)

// -----------------------------------------------------------------------------
// Deterministic bijections between Bend Nat identifiers and Zenon Go types
// -----------------------------------------------------------------------------

func parsePRBool(s string) (bool, error) {
	switch s {
	case "1", "true", "True":
		return true, nil
	case "0", "false", "False":
		return false, nil
	default:
		return false, fmt.Errorf("invalid bool %q", s)
	}
}

// prHashFromNat maps uint64 into a 32-byte types.Hash preserving strict
// big-endian lexicographic order: bytes.Compare(h(a), h(b)) < 0 iff a < b.
func prHashFromNat(n uint64) types.Hash {
	var h types.Hash
	binary.BigEndian.PutUint64(h[24:32], n)
	return h
}

func prNatFromHash(h types.Hash) uint64 {
	return binary.BigEndian.Uint64(h[24:32])
}

// prMailboxAddr deterministically maps Bend address Nats into Zenon addresses:
//   - [1..9]    -> embedded contract class (addr[0] == 0x01)
//   - 0 or >=10 -> user account class (addr[0] == 0x00, non-zero)
func prMailboxAddr(addrNat uint64) types.Address {
	var a types.Address
	if addrNat >= 1 && addrNat <= 9 {
		a[0] = types.ContractAddrByte
		binary.BigEndian.PutUint64(a[12:20], addrNat)
		return a
	}
	a[0] = types.UserAddrByte
	a[1] = 0x21
	binary.BigEndian.PutUint64(a[12:20], addrNat)
	return a
}

func prPoolAddr(isEmbedded bool) types.Address {
	if isEmbedded {
		return types.PlasmaContract
	}
	var a types.Address
	a[0] = types.UserAddrByte
	a[1] = 0x77
	a[19] = 0x01
	return a
}

func prSigFromBytesTag(bt uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], bt)
	return b[:]
}

func prBytesTagFromSig(sig []byte) uint64 {
	if len(sig) < 8 {
		return 0
	}
	return binary.BigEndian.Uint64(sig[:8])
}

func prSporkID(idx uint64) types.Hash {
	var h types.Hash
	h[0] = 0xAA
	binary.BigEndian.PutUint64(h[24:32], idx+1)
	if h == types.DynamicPlasmaSpork {
		h[1] ^= 0x01
	}
	return h
}

func prGenAddr(addrNat uint64) types.Address {
	switch addrNat {
	case 1:
		return types.PlasmaContract
	case 2:
		return types.PillarContract
	case 3:
		return types.SwapContract
	default:
		var a types.Address
		a[0] = types.UserAddrByte
		a[1] = 0x42
		binary.BigEndian.PutUint64(a[12:20], addrNat)
		return a
	}
}

func prGenZTS(ztsNat uint64) types.ZenonTokenStandard {
	switch ztsNat {
	case 1:
		return types.ZnnTokenStandard
	case 2:
		return types.QsrTokenStandard
	default:
		var z types.ZenonTokenStandard
		z[0] = 0x55
		binary.BigEndian.PutUint64(z[2:10], ztsNat)
		return z
	}
}

func formatPRMaybeNat(val uint64, ok bool) string {
	if !ok {
		return "None"
	}
	return fmt.Sprintf("Some=%d", val)
}

func formatPRNatList(xs []uint64) string {
	if len(xs) == 0 {
		return "-"
	}
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.FormatUint(x, 10)
	}
	return strings.Join(parts, ",")
}

func formatPRBlockShort(b *nom.AccountBlock) string {
	return fmt.Sprintf("%d:%d:%d", b.Height, prNatFromHash(b.Hash), prBytesTagFromSig(b.Signature))
}

func formatPRBlockList(bs []*nom.AccountBlock) string {
	if len(bs) == 0 {
		return "-"
	}
	parts := make([]string, len(bs))
	for i, b := range bs {
		parts[i] = formatPRBlockShort(b)
	}
	return strings.Join(parts, ",")
}

// -----------------------------------------------------------------------------
// CSV Parsers matching test/bend/pool_recency/trace.bend
// -----------------------------------------------------------------------------

type prSporkSpec struct {
	activated bool
	enfHeight uint64
}

func parsePRHHCSV(s string) ([]types.HashHeight, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	items := strings.Split(s, ",")
	out := make([]types.HashHeight, 0, len(items))
	for _, it := range items {
		parts := strings.Split(it, ":")
		if len(parts) != 2 {
			return nil, fmt.Errorf("bad hh item %q", it)
		}
		h, err1 := strconv.ParseUint(parts[0], 10, 64)
		ht, err2 := strconv.ParseUint(parts[1], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("bad hh numbers %q", it)
		}
		out = append(out, types.HashHeight{Hash: prHashFromNat(h), Height: ht})
	}
	return out, nil
}

func parsePRSporkCSV(s string) ([]prSporkSpec, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	items := strings.Split(s, ",")
	out := make([]prSporkSpec, 0, len(items))
	for _, it := range items {
		parts := strings.Split(it, ":")
		if len(parts) != 2 {
			return nil, fmt.Errorf("bad spork item %q", it)
		}
		act, err1 := parsePRBool(parts[0])
		eh, err2 := strconv.ParseUint(parts[1], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("bad spork fields %q", it)
		}
		out = append(out, prSporkSpec{activated: act, enfHeight: eh})
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Acknowledgement Recency store wiring (historical spork state source)
// -----------------------------------------------------------------------------

// prOverlayKVReader exposes a FlatOverlay as a read-only storage.KVReader so
// AcknowledgementRequirement runs over a reader-backed MomentumStore +
// SporkIndex, the historical spork path a live node takes. An overlay-only
// MomentumStore has no source for the acknowledged momentum's own spork
// state, and Check fails closed on it with ErrHistoricalSporkStateUnavailable
// (LUP-142).
type prOverlayKVReader struct {
	ov *storage.FlatOverlay
}

type prNopCloser struct{}

func (prNopCloser) Close() error { return nil }

func (r prOverlayKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	val, ok, err := r.ov.Get(key)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, prNopCloser{}, storage.ErrNotFound
	}
	return val, prNopCloser{}, nil
}

func (r prOverlayKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return r.ov.NewIter(lower, upper)
}

func newPRRecencyStore(ov *storage.FlatOverlay, spIdx *chain.SporkIndex) *chain.MomentumStore {
	return chain.NewMomentumStoreReader(prOverlayKVReader{ov: ov}, nil, spIdx, nil)
}

// prSporkLandingHeight is the momentum height at which the harness lands a
// spork record in the SporkIndex: the record's own EnforcementHeight, clamped
// to [2, frontier]. The model has no landing heights; it treats a spork as
// enforced at M iff EnforcementHeight <= M.Height, which is what the chain
// says exactly when no record lands after its EnforcementHeight. A record
// landing later than that is Rule 5b's late-landing case, which the model
// does not describe and the internal/chain unit tests cover instead.
func prSporkLandingHeight(enfHeight, frontierHeight uint64) uint64 {
	if frontierHeight < 2 {
		return frontierHeight
	}
	return min(max(enfHeight, 2), frontierHeight)
}

// applyPRSporkLandings replays changes into spIdx in ascending height order:
// each spork record at landing[key] and every other entry (the frontier
// identifier included) at frontierHeight.
func applyPRSporkLandings(spIdx *chain.SporkIndex, changes *storage.Patch, landing map[string]uint64, frontierHeight uint64) error {
	byHeight := make(map[uint64]*storage.Patch)
	landed := 0
	for _, e := range changes.Entries() {
		h := frontierHeight
		if lh, ok := landing[string(e.Key)]; ok {
			h = lh
			landed++
		}
		p := byHeight[h]
		if p == nil {
			p = storage.NewPatch()
			byHeight[h] = p
		}
		if e.Deleted {
			p.Delete(e.Key)
		} else {
			p.Put(e.Key, e.Value)
		}
	}
	if landed != len(landing) {
		return fmt.Errorf("found %d of %d spork records in the overlay changes", landed, len(landing))
	}
	heights := make([]uint64, 0, len(byHeight))
	for h := range byHeight {
		heights = append(heights, h)
	}
	slices.Sort(heights)
	for _, h := range heights {
		if err := spIdx.ApplyPatch(h, byHeight[h]); err != nil {
			return fmt.Errorf("SporkIndex.ApplyPatch(%d): %w", h, err)
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// AccountPool Event Recorder (distinguishes Accepted / Replaced / Duplicate)
// -----------------------------------------------------------------------------

type prPoolEventRecorder struct {
	inserted []*nom.AccountBlock
	deleted  []*nom.AccountBlock
}

func (r *prPoolEventRecorder) reset() {
	r.inserted = r.inserted[:0]
	r.deleted = r.deleted[:0]
}

func (r *prPoolEventRecorder) InsertAccountBlock(_ types.Address, block *nom.AccountBlock) {
	r.inserted = append(r.inserted, block)
}

func (r *prPoolEventRecorder) DeleteAccountBlock(_ types.Address, block *nom.AccountBlock) {
	r.deleted = append(r.deleted, block)
}

// -----------------------------------------------------------------------------
// Genesis Spec Staging Records
// -----------------------------------------------------------------------------

type prGenToken struct {
	ztsNat uint64
	supply uint64
}

type prGenBal struct {
	addrNat uint64
	ztsNat  uint64
	amount  uint64
}

type prGenFusion struct {
	benefNat uint64
	amount   uint64
}

type prGenPillar struct {
	nameNat uint64
	stake   uint64
}

// -----------------------------------------------------------------------------
// Stateful Production-Go Harness for all 26 pool_recency/trace.bend commands
// -----------------------------------------------------------------------------

type poolRecencyNodeState struct {
	// 1. Mailbox & Embedded FIFO Sequencer (real MomentumStore + FlatOverlay)
	mbOverlay *storage.FlatOverlay
	mbStore   *chain.MomentumStore

	// 2. Acknowledgement Recency (real MomentumStore + SporkIndex + AcknowledgementRequirement)
	recOverlay  *storage.FlatOverlay
	recSporkIdx *chain.SporkIndex
	recStore    *chain.MomentumStore
	recReq      *chain.AcknowledgementRequirement

	// 3. AccountPool (real MemEngine + VersionedStore + AccountPool)
	poolEng     *storage.MemEngine
	poolVS      *storage.VersionedStore
	pool        *chain.AccountPool
	poolEvents  *prPoolEventRecorder
	poolAddr    types.Address
	poolAddrSet bool

	// 4. Genesis Conservation (real genesis.GenesisConfig + genesis.CheckGenesis)
	genFuseMin      uint64
	genFuseUnitPred uint64
	genPillarStake  uint64
	genQsrScale     uint64
	genZnnScale     uint64
	genTokens       []prGenToken
	genBalances     []prGenBal
	genFusions      []prGenFusion
	genPillars      []prGenPillar
}

func newPoolRecencyNodeState() (*poolRecencyNodeState, error) {
	st := &poolRecencyNodeState{
		poolEvents: &prPoolEventRecorder{},
	}
	if err := st.resetAll(); err != nil {
		return nil, err
	}
	return st, nil
}

func (st *poolRecencyNodeState) close() {
	st.closePool()
}

func (st *poolRecencyNodeState) closePool() {
	if st.poolVS != nil {
		_ = st.poolVS.Close()
		st.poolVS = nil
	}
	if st.poolEng != nil {
		_ = st.poolEng.Close()
		st.poolEng = nil
	}
	st.pool = nil
	st.poolAddrSet = false
}

func (st *poolRecencyNodeState) resetAll() error {
	st.resetMailbox()
	if err := st.resetRecency(); err != nil {
		return err
	}
	if err := st.resetPool(0, 0); err != nil {
		return err
	}
	return st.resetGenesis(10, 0, 15)
}

func (st *poolRecencyNodeState) resetMailbox() {
	st.mbOverlay = storage.NewFlatOverlay(nil, nil, nil)
	st.mbStore = chain.NewMomentumStoreOverlay(st.mbOverlay, nil, nil)
}

func (st *poolRecencyNodeState) resetRecency() error {
	st.recOverlay = storage.NewFlatOverlay(nil, nil, nil)
	st.recSporkIdx = chain.NewSporkIndex(nil)
	st.recStore = newPRRecencyStore(st.recOverlay, st.recSporkIdx)
	req, err := chain.NewAcknowledgementRequirement(st.recStore)
	if err != nil {
		return err
	}
	st.recReq = req
	return nil
}

func (st *poolRecencyNodeState) resetPool(committedH, committedHash uint64) error {
	if committedH == 0 && committedHash != 0 {
		return fmt.Errorf("pool_reset: committed_height=0 requires committed_hash=0 (got %d)", committedHash)
	}
	st.closePool()

	eng := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		_ = eng.Close()
		return fmt.Errorf("pool_reset NewVersionedStore: %w", err)
	}

	if committedH > 0 {
		ov := storage.NewFlatOverlay(nil, nil, nil)
		ms := chain.NewMomentumStoreOverlay(ov, nil, nil)
		hhHash := prHashFromNat(committedHash)
		for _, isEmb := range []bool{false, true} {
			addr := prPoolAddr(isEmb)
			blk := &nom.AccountBlock{
				Version:         1,
				ChainIdentifier: 1,
				BlockType:       nom.BlockTypeUserSend,
				Address:         addr,
				Height:          committedH,
				Hash:            hhHash,
				TokenStandard:   types.ZnnTokenStandard,
			}
			if isEmb {
				blk.BlockType = nom.BlockTypeContractSend
			}
			if err := ms.GetAccountStore(addr).SetFrontier(blk); err != nil {
				_ = vs.Close()
				_ = eng.Close()
				return fmt.Errorf("pool_reset SetFrontier: %w", err)
			}
		}
		if err := vs.Add(1, prHashFromNat(1), ov.Changes()); err != nil {
			_ = vs.Close()
			_ = eng.Close()
			return fmt.Errorf("pool_reset vs.Add: %w", err)
		}
	}

	st.poolEng = eng
	st.poolVS = vs
	st.pool = chain.NewAccountPool(vs)
	st.poolEvents.reset()
	st.pool.RegisterListener(st.poolEvents)
	st.poolAddrSet = false
	return nil
}

func (st *poolRecencyNodeState) resetGenesis(fmin, fup, pstake uint64) error {
	unit := fup + 1
	if unit == 0 || pow.CostPerFusionUnit%unit != 0 {
		return fmt.Errorf("gen_reset: fuse_unit=%d must divide CostPerFusionUnit=%d", unit, pow.CostPerFusionUnit)
	}
	if fmin != 10*unit {
		return fmt.Errorf("gen_reset: fuse_min=%d must equal 10*fuse_unit=%d (spec/04 §1.2.1)", fmin, 10*unit)
	}
	if pstake == 0 || genesis.PillarStakeAmount%pstake != 0 {
		return fmt.Errorf("gen_reset: pillar_stake=%d must divide PillarStakeAmount=%d", pstake, genesis.PillarStakeAmount)
	}

	st.genFuseMin = fmin
	st.genFuseUnitPred = fup
	st.genPillarStake = pstake
	st.genQsrScale = pow.CostPerFusionUnit / unit
	st.genZnnScale = genesis.PillarStakeAmount / pstake
	st.genTokens = nil
	st.genBalances = nil
	st.genFusions = nil
	st.genPillars = nil
	return nil
}

func (st *poolRecencyNodeState) buildPoolBlock(args []string) (blk *nom.AccountBlock, isEmb bool, err error) {
	if len(args) != 10 {
		return nil, false, fmt.Errorf("expected 10 block args, got %d", len(args))
	}
	ht, err1 := strconv.ParseUint(args[0], 10, 64)
	h, err2 := strconv.ParseUint(args[1], 10, 64)
	prevH, err3 := strconv.ParseUint(args[2], 10, 64)
	emb, err4 := parsePRBool(args[3])
	ch, err5 := strconv.ParseUint(args[4], 10, 64)
	bt, err6 := strconv.ParseUint(args[5], 10, 64)
	priceNum, err7 := strconv.ParseUint(args[6], 10, 64)
	basePred, err8 := strconv.ParseUint(args[7], 10, 64)
	maHash, err9 := strconv.ParseUint(args[8], 10, 64)
	maHt, err10 := strconv.ParseUint(args[9], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil ||
		err6 != nil || err7 != nil || err8 != nil || err9 != nil || err10 != nil {
		return nil, false, fmt.Errorf("pool block parse error: %v", args)
	}

	addr := prPoolAddr(emb)
	btType := nom.BlockTypeUserSend
	if emb {
		btType = nom.BlockTypeContractSend
	}
	basePlasma := basePred + 1
	return &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            btType,
		Hash:                 prHashFromNat(h),
		PreviousHash:         prHashFromNat(prevH),
		Height:               ht,
		MomentumAcknowledged: types.HashHeight{Hash: prHashFromNat(maHash), Height: maHt},
		Address:              addr,
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          priceNum,
		Difficulty:           0,
		BasePlasma:           basePlasma,
		TotalPlasma:          priceNum,
		ChangesHash:          prHashFromNat(ch),
		Signature:            prSigFromBytesTag(bt),
	}, emb, nil
}

func (st *poolRecencyNodeState) bindPoolAddr(isEmb bool) (types.Address, error) {
	addr := prPoolAddr(isEmb)
	if !st.poolAddrSet {
		st.poolAddr = addr
		st.poolAddrSet = true
		return addr, nil
	}
	if st.poolAddr != addr {
		return types.ZeroAddress, fmt.Errorf("pool address class switched mid-chain without pool_reset (have embedded=%v, got %v)",
			types.IsEmbeddedAddress(st.poolAddr), isEmb)
	}
	return addr, nil
}

func (st *poolRecencyNodeState) evalLine(line string) (traceLine string, checkErr string, unreadableErr string) {
	toks := strings.Fields(line)
	if len(toks) == 0 {
		return "", "", "empty command line"
	}
	cmd := toks[0]
	args := toks[1:]

	switch cmd {
	case "reset_all":
		if err := st.resetAll(); err != nil {
			return "", "", fmt.Sprintf("reset_all: %v", err)
		}
		return "reset_all ok", "", ""

	// -------------------------------------------------------------------------
	// 1. Mailbox & Embedded FIFO Sequencer (8 commands)
	// -------------------------------------------------------------------------

	case "mb_reset":
		st.resetMailbox()
		return "mb_reset ok", "", ""

	case "mb_send":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("mb_send bad args: %v", args)
		}
		recipNat, err1 := strconv.ParseUint(args[0], 10, 64)
		sendHashNat, err2 := strconv.ParseUint(args[1], 10, 64)
		isEmb, err3 := parsePRBool(args[2])
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("mb_send parse error: %v", args)
		}
		recipAddr := prMailboxAddr(recipNat)
		if types.IsEmbeddedAddress(recipAddr) != isEmb {
			return "", "", fmt.Sprintf("mb_send addr=%d has embedded=%v, command passed %v (use 1..9 for embedded, >=10 for user)",
				recipNat, types.IsEmbeddedAddress(recipAddr), isEmb)
		}
		sendBlk := &nom.AccountBlock{
			Version:         1,
			ChainIdentifier: 1,
			BlockType:       nom.BlockTypeUserSend,
			Hash:            prHashFromNat(sendHashNat),
			Height:          1,
			Address:         prMailboxAddr(100),
			ToAddress:       recipAddr,
			TokenStandard:   types.ZnnTokenStandard,
		}
		if err := st.mbStore.GetAccountMailbox(recipAddr).ConfirmSend(sendBlk); err != nil {
			return "", "", fmt.Sprintf("ConfirmSend: %v", err)
		}
		return "mb_send ok", "", ""

	case "mb_recv":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("mb_recv bad args: %v", args)
		}
		senderNat, err1 := strconv.ParseUint(args[0], 10, 64)
		recipNat, err2 := strconv.ParseUint(args[1], 10, 64)
		sendHashNat, err3 := strconv.ParseUint(args[2], 10, 64)
		recvHashNat, err4 := strconv.ParseUint(args[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("mb_recv parse error: %v", args)
		}
		senderAddr := prMailboxAddr(senderNat)
		recipAddr := prMailboxAddr(recipNat)
		senderMbox := st.mbStore.GetAccountMailbox(senderAddr)
		recipMbox := st.mbStore.GetAccountMailbox(recipAddr)
		recvHdr := types.AccountHeader{
			Address: recipAddr,
			HashHeight: types.HashHeight{
				Hash:   prHashFromNat(recvHashNat),
				Height: 1,
			},
		}
		if err := recipMbox.ConfirmReceive(senderMbox, prHashFromNat(sendHashNat), recvHdr); err != nil {
			return "", "", fmt.Sprintf("ConfirmReceive: %v", err)
		}
		return "mb_recv ok", "", ""

	case "mb_seq_front":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("mb_seq_front bad args: %v", args)
		}
		addrNat, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("mb_seq_front parse error: %v", args)
		}
		addr := prMailboxAddr(addrNat)
		as := st.mbStore.GetAccountStore(addr)
		mbox := st.mbStore.GetAccountMailbox(addr)
		cur, err := as.SequencerCursor()
		if err != nil {
			return "", "", fmt.Sprintf("SequencerCursor: %v", err)
		}
		hdr, err := mbox.SequencerFront(cur)
		if err != nil {
			return "", "", fmt.Sprintf("SequencerFront: %v", err)
		}
		if hdr == nil {
			return "mb_seq_front None", "", ""
		}
		return fmt.Sprintf("mb_seq_front Some=%d", prNatFromHash(hdr.Hash)), "", ""

	case "mb_seq_pop":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("mb_seq_pop bad args: %v", args)
		}
		addrNat, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("mb_seq_pop parse error: %v", args)
		}
		addr := prMailboxAddr(addrNat)
		as := st.mbStore.GetAccountStore(addr)
		mbox := st.mbStore.GetAccountMailbox(addr)
		curBefore, err := as.SequencerCursor()
		if err != nil {
			return "", "", fmt.Sprintf("SequencerCursor before: %v", err)
		}
		popped, err := as.SequencerPopFront(mbox)
		if err != nil {
			return "", "", fmt.Sprintf("SequencerPopFront: %v", err)
		}
		curAfter, err := as.SequencerCursor()
		if err != nil {
			return "", "", fmt.Sprintf("SequencerCursor after: %v", err)
		}
		num, err := mbox.SequencerNumInserted()
		if err != nil {
			return "", "", fmt.Sprintf("SequencerNumInserted: %v", err)
		}
		var chk string
		if curBefore >= num && (popped != nil || curAfter != curBefore) {
			chk = fmt.Sprintf("empty SequencerPopFront mutated state: popped=%v cur %d->%d num=%d",
				popped, curBefore, curAfter, num)
		}
		return fmt.Sprintf("mb_seq_pop cur=%d num=%d", curAfter, num), chk, ""

	case "mb_seq_drain":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("mb_seq_drain bad args: %v", args)
		}
		addrNat, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("mb_seq_drain parse error: %v", args)
		}
		addr := prMailboxAddr(addrNat)
		as := st.mbStore.GetAccountStore(addr)
		mbox := st.mbStore.GetAccountMailbox(addr)
		num, err := mbox.SequencerNumInserted()
		if err != nil {
			return "", "", fmt.Sprintf("SequencerNumInserted: %v", err)
		}

		// Mirror trace.bend eval_mb_seq_drain (non-mutating view) while still
		// driving production AccountStore.SequencerPopFront via FlatOverlay Save/Reset.
		st.mbOverlay.Save()
		var drained []uint64
		maxSteps := num + 2
		for step := uint64(0); step < maxSteps; step++ {
			hdr, popErr := as.SequencerPopFront(mbox)
			if popErr != nil {
				st.mbOverlay.Reset()
				return "", "", fmt.Sprintf("SequencerPopFront during drain: %v", popErr)
			}
			if hdr == nil {
				break
			}
			drained = append(drained, prNatFromHash(hdr.Hash))
		}
		st.mbOverlay.Reset()
		return "mb_seq_drain " + formatPRNatList(drained), "", ""

	case "mb_status":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("mb_status bad args: %v", args)
		}
		addrNat, err1 := strconv.ParseUint(args[0], 10, 64)
		hashNat, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("mb_status parse error: %v", args)
		}
		mbox := st.mbStore.GetAccountMailbox(prMailboxAddr(addrNat))
		h := prHashFromNat(hashNat)
		unrec, err1 := mbox.WasSentTo(h)
		pend, err2 := mbox.IsPending(h)
		recvHdr, err3 := mbox.GetReceivingBlock(h)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("mb_status read error: %v %v %v", err1, err2, err3)
		}
		var recvVal uint64
		hasRecv := recvHdr != nil
		if hasRecv {
			recvVal = prNatFromHash(recvHdr.Hash)
		}
		return fmt.Sprintf("mb_status unrec=%s pend=%s recv=%s",
			bendBool(unrec), bendBool(pend), formatPRMaybeNat(recvVal, hasRecv)), "", ""

	case "mb_seq_info":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("mb_seq_info bad args: %v", args)
		}
		addrNat, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("mb_seq_info parse error: %v", args)
		}
		addr := prMailboxAddr(addrNat)
		as := st.mbStore.GetAccountStore(addr)
		mbox := st.mbStore.GetAccountMailbox(addr)
		cur, err1 := as.SequencerCursor()
		num, err2 := mbox.SequencerNumInserted()
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("mb_seq_info read error: %v %v", err1, err2)
		}
		hdr, err := mbox.SequencerFront(cur)
		if err != nil {
			return "", "", fmt.Sprintf("SequencerFront: %v", err)
		}
		var frontVal uint64
		hasFront := hdr != nil
		if hasFront {
			frontVal = prNatFromHash(hdr.Hash)
		}
		return fmt.Sprintf("mb_seq_info cur=%d num=%d front=%s",
			cur, num, formatPRMaybeNat(frontVal, hasFront)), "", ""

	// -------------------------------------------------------------------------
	// 2. Acknowledgement Recency — Issue #227 (4 commands)
	// -------------------------------------------------------------------------

	case "rec_reset":
		if err := st.resetRecency(); err != nil {
			return "", "", fmt.Sprintf("rec_reset: %v", err)
		}
		return "rec_reset ok", "", ""

	case "rec_init":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("rec_init bad args: %v", args)
		}
		dpActive, err1 := parsePRBool(args[0])
		fHashNat, err2 := strconv.ParseUint(args[1], 10, 64)
		fHeight, err3 := strconv.ParseUint(args[2], 10, 64)
		canonList, err4 := parsePRHHCSV(args[3])
		sporkList, err5 := parsePRSporkCSV(args[4])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return "", "", fmt.Sprintf("rec_init parse error: %v", args)
		}

		if fHeight > 0 && fHashNat == 0 {
			return "", "", "rec_init: frontier height > 0 requires non-zero frontier hash"
		}
		if dpActive && fHeight <= 1 {
			return "", "", fmt.Sprintf("rec_init: dp_active=true requires frontier_height > 1 (got %d)", fHeight)
		}

		// Validate canonical momentum list maps cleanly onto MomentumStore.
		frontierHH := types.HashHeight{Hash: prHashFromNat(fHashNat), Height: fHeight}
		seenH := make(map[uint64]bool, len(canonList))
		seenHash := make(map[types.Hash]bool, len(canonList))
		hasFrontierInCanon := false
		for _, hh := range canonList {
			if hh.Height == 0 || hh.Hash == types.ZeroHash {
				return "", "", fmt.Sprintf("rec_init: canonical momentum requires non-zero hash & height (got %+v)", hh)
			}
			if hh.Height > fHeight {
				return "", "", fmt.Sprintf("rec_init: canonical height %d > frontier height %d", hh.Height, fHeight)
			}
			if seenH[hh.Height] || seenHash[hh.Hash] {
				return "", "", fmt.Sprintf("rec_init: duplicate canonical height/hash %+v", hh)
			}
			seenH[hh.Height] = true
			seenHash[hh.Hash] = true
			if hh == frontierHH {
				hasFrontierInCanon = true
			}
		}
		if fHeight > 0 && !hasFrontierInCanon {
			if seenH[frontierHH.Height] || seenHash[frontierHH.Hash] {
				return "", "", fmt.Sprintf("rec_init: frontier %+v conflicts with canonical list", frontierHH)
			}
			canonList = append(canonList, frontierHH)
		}
		slices.SortFunc(canonList, func(a, b types.HashHeight) int {
			if a.Height < b.Height {
				return -1
			}
			if a.Height > b.Height {
				return 1
			}
			return 0
		})

		// Validate sporks and map one enforced spork to types.DynamicPlasmaSpork when dpActive.
		dpSporkIdx := -1
		for i, sp := range sporkList {
			if sp.activated && sp.enfHeight == 0 {
				return "", "", "rec_init: activated spork requires enforcementHeight > 0"
			}
			if sp.activated && sp.enfHeight <= fHeight && fHeight <= 1 {
				return "", "", fmt.Sprintf("rec_init: enforced spork requires frontier_height > 1 (got %d)", fHeight)
			}
			if dpActive && dpSporkIdx < 0 && sp.activated && sp.enfHeight > 0 && sp.enfHeight <= fHeight {
				dpSporkIdx = i
			}
		}
		if dpActive && dpSporkIdx < 0 {
			return "", "", "rec_init: dp_active=true requires at least one activated spork with 1 <= enf_h <= frontier_height"
		}

		ov := storage.NewFlatOverlay(nil, nil, nil)
		spIdx := chain.NewSporkIndex(nil)
		ms := chain.NewMomentumStoreOverlay(ov, spIdx, nil)

		for _, hh := range canonList {
			m := &nom.Momentum{
				Version:         1,
				ChainIdentifier: 1,
				Hash:            hh.Hash,
				Height:          hh.Height,
			}
			if err := ms.SetFrontier(m); err != nil {
				return "", "", fmt.Sprintf("rec_init SetFrontier(%d): %v", hh.Height, err)
			}
		}

		sporkAcct := ms.GetAccountStore(types.SporkContract)
		landing := make(map[string]uint64, len(sporkList))
		for i, sp := range sporkList {
			id := prSporkID(uint64(i))
			name := fmt.Sprintf("spork-%d", i)
			if i == dpSporkIdx {
				id = types.DynamicPlasmaSpork
				name = "dynamic-plasma"
			}
			rec := chain.SporkRecord{
				ID:                id,
				Name:              name,
				Description:       "bend-recency-test",
				Activated:         sp.activated,
				EnforcementHeight: sp.enfHeight,
			}
			enc, err := rec.EncodeABI()
			if err != nil {
				return "", "", fmt.Sprintf("rec_init EncodeABI: %v", err)
			}
			var key [1 + types.HashSize]byte
			key[0] = prSporkInfoStoragePrefix
			copy(key[1:], id[:])
			if err := sporkAcct.SetStorage(key[:], enc); err != nil {
				return "", "", fmt.Sprintf("rec_init SetStorage: %v", err)
			}
			nomKey := chain.NomSporkKey(id)
			landing[string(nomKey[:])] = prSporkLandingHeight(sp.enfHeight, fHeight)
		}

		if fHeight > 0 {
			if err := applyPRSporkLandings(spIdx, ov.Changes(), landing, fHeight); err != nil {
				return "", "", fmt.Sprintf("rec_init: %v", err)
			}
		}

		// Run the requirement over a reader-backed store so Rule 5b resolves
		// the acknowledged momentum's spork state through the SporkIndex; the
		// overlay store ms stays the raw-record reference for the cross-check.
		recStore := newPRRecencyStore(ov, spIdx)
		req, err := chain.NewAcknowledgementRequirement(recStore)
		if err != nil {
			return "", "", fmt.Sprintf("NewAcknowledgementRequirement: %v", err)
		}

		st.recOverlay = ov
		st.recSporkIdx = spIdx
		st.recStore = recStore
		st.recReq = req

		var chk string
		if req.Active() != dpActive {
			chk = fmt.Sprintf("AcknowledgementRequirement.Active()=%v, want %v", req.Active(), dpActive)
		} else if req.Frontier() != frontierHH {
			chk = fmt.Sprintf("AcknowledgementRequirement.Frontier()=%+v, want %+v", req.Frontier(), frontierHH)
		} else if fHeight > 1 && spIdx.IsSporkActiveAt(fHeight, types.DynamicPlasmaSpork) != ms.IsSporkActive(types.DynamicPlasmaSpork) {
			chk = "SporkIndex disagreed with MomentumStore on DynamicPlasmaSpork"
		}

		var minAck uint64
		if req.Active() {
			minAck = req.MinAcknowledgedHeight()
		} else {
			enforced, enfErr := ms.EnforcedSporks()
			if enfErr != nil {
				return "", "", fmt.Sprintf("EnforcedSporks: %v", enfErr)
			}
			for _, rec := range enforced {
				if rec.EnforcementHeight > minAck {
					minAck = rec.EnforcementHeight
				}
			}
			if chk == "" && req.MinAcknowledgedHeight() != 0 {
				chk = fmt.Sprintf("inactive AcknowledgementRequirement reported minAckHeight=%d, want 0", req.MinAcknowledgedHeight())
			}
		}
		return fmt.Sprintf("rec_init min=%d", minAck), chk, ""

	case "rec_check":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("rec_check bad args: %v", args)
		}
		isEmb, err1 := parsePRBool(args[0])
		maHash, err2 := strconv.ParseUint(args[1], 10, 64)
		maHt, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("rec_check parse error: %v", args)
		}
		blk := &nom.AccountBlock{
			Address:              prPoolAddr(isEmb),
			MomentumAcknowledged: types.HashHeight{Hash: prHashFromNat(maHash), Height: maHt},
		}
		err := st.recReq.Check(blk)
		switch {
		case err == nil:
			return "rec_check Ok", "", ""
		case errors.Is(err, chain.ErrABMAMissing):
			return "rec_check ErrMissing", "", ""
		case errors.Is(err, chain.ErrABMAStale):
			return "rec_check ErrStale", "", ""
		default:
			return "", "", fmt.Sprintf("AcknowledgementRequirement.Check unexpected error: %v", err)
		}

	case "rec_evict":
		if !st.poolAddrSet {
			return "rec_evict kept=- evicted=-", "", ""
		}
		before := st.pool.GetUncommittedAccountBlocksByAddress(st.poolAddr)
		keptFilter, evictedFilter := st.recReq.FilterUncommittedChain(before)
		evCount := st.pool.PruneStaleUncommitted(st.recReq)
		after := st.pool.GetUncommittedAccountBlocksByAddress(st.poolAddr)

		var chk string
		if evCount != len(evictedFilter) {
			chk = fmt.Sprintf("PruneStaleUncommitted evicted %d blocks, FilterUncommittedChain evicted %d", evCount, len(evictedFilter))
		} else if formatPRBlockList(after) != formatPRBlockList(keptFilter) {
			chk = fmt.Sprintf("AccountPool after PruneStaleUncommitted (%s) != FilterUncommittedChain kept (%s)",
				formatPRBlockList(after), formatPRBlockList(keptFilter))
		}
		return fmt.Sprintf("rec_evict kept=%s evicted=%s", formatPRBlockList(after), formatPRBlockList(evictedFilter)), chk, ""

	// -------------------------------------------------------------------------
	// 3. AccountPool (7 commands)
	// -------------------------------------------------------------------------

	case "pool_reset":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("pool_reset bad args: %v", args)
		}
		ch, err1 := strconv.ParseUint(args[0], 10, 64)
		chash, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("pool_reset parse error: %v", args)
		}
		if err := st.resetPool(ch, chash); err != nil {
			return "", "", err.Error()
		}
		return "pool_reset ok", "", ""

	case "pool_depth_check":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("pool_depth_check bad args: %v", args)
		}
		depth, err1 := strconv.ParseUint(args[0], 10, 64)
		isEmb, err2 := parsePRBool(args[1])
		isForce, err3 := parsePRBool(args[2])
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("pool_depth_check parse error: %v", args)
		}
		if depth > 505 {
			return "", "", fmt.Sprintf("pool_depth_check depth=%d exceeds fast-test bound 505", depth)
		}
		ap := chain.NewAccountPool(nil)
		addr := prPoolAddr(isEmb)
		btType := nom.BlockTypeUserSend
		if isEmb {
			btType = nom.BlockTypeContractSend
		}
		prevHash := types.ZeroHash
		for i := uint64(1); i <= depth; i++ {
			h := prHashFromNat(i)
			b := &nom.AccountBlock{
				Version:         1,
				ChainIdentifier: 1,
				BlockType:       btType,
				Address:         addr,
				Height:          i,
				Hash:            h,
				PreviousHash:    prevHash,
				TokenStandard:   types.ZnnTokenStandard,
				BasePlasma:      1,
			}
			if err := ap.ForceAddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: b}); err != nil {
				return "", "", fmt.Sprintf("pool_depth_check seed(%d): %v", i, err)
			}
			prevHash = h
		}
		nextBlk := &nom.AccountBlock{
			Version:         1,
			ChainIdentifier: 1,
			BlockType:       btType,
			Address:         addr,
			Height:          depth + 1,
			Hash:            prHashFromNat(depth + 1),
			PreviousHash:    prevHash,
			TokenStandard:   types.ZnnTokenStandard,
			BasePlasma:      1,
		}
		var addErr error
		if isForce {
			addErr = ap.ForceAddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: nextBlk})
		} else {
			addErr = ap.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: nextBlk}, true, 1, 1)
		}
		var chk string
		if addErr != nil && !errors.Is(addErr, chain.ErrUncommittedPoolFull) {
			return "", "", fmt.Sprintf("pool_depth_check unexpected error: %v", addErr)
		}
		allowed := addErr == nil
		if !allowed && !ap.IsOversizedReported(addr) {
			chk = "ErrUncommittedPoolFull did not record address in oversizedReported LRU"
		}
		return "pool_depth_check " + bendBool(allowed), chk, ""

	case "pool_beats":
		if len(args) != 6 {
			return "", "", fmt.Sprintf("pool_beats bad args: %v", args)
		}
		p1, err1 := strconv.ParseUint(args[0], 10, 64)
		b1p, err2 := strconv.ParseUint(args[1], 10, 64)
		h1, err3 := strconv.ParseUint(args[2], 10, 64)
		p2, err4 := strconv.ParseUint(args[3], 10, 64)
		b2p, err5 := strconv.ParseUint(args[4], 10, 64)
		h2, err6 := strconv.ParseUint(args[5], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			return "", "", fmt.Sprintf("pool_beats parse error: %v", args)
		}

		// Drive REAL AccountPool.AddAccountBlockTransaction fork replacement
		// so Fault #1 (`pool-tiebreak-prefers-larger-hash`) is caught directly.
		// When h1 == h2, use (h1Eff=2, h2Eff=1) so duplicate-hash short-circuit
		// does not mask strict price dominance while keeping tiebreak identical (False).
		h1Eff, h2Eff := h1, h2
		if h1 == h2 {
			h1Eff, h2Eff = 2, 1
		}
		addr := prPoolAddr(false)
		existing := &nom.AccountBlock{
			Version:         1,
			ChainIdentifier: 1,
			BlockType:       nom.BlockTypeUserSend,
			Address:         addr,
			Height:          1,
			Hash:            prHashFromNat(h2Eff),
			PreviousHash:    types.ZeroHash,
			TokenStandard:   types.ZnnTokenStandard,
			FusedPlasma:     p2,
			TotalPlasma:     p2,
			BasePlasma:      b2p + 1,
		}
		incoming := &nom.AccountBlock{
			Version:         1,
			ChainIdentifier: 1,
			BlockType:       nom.BlockTypeUserSend,
			Address:         addr,
			Height:          1,
			Hash:            prHashFromNat(h1Eff),
			PreviousHash:    types.ZeroHash,
			TokenStandard:   types.ZnnTokenStandard,
			FusedPlasma:     p1,
			TotalPlasma:     p1,
			BasePlasma:      b1p + 1,
		}

		apDP := chain.NewAccountPool(nil)
		if err := apDP.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: existing}, true, 1, 1); err != nil {
			return "", "", fmt.Sprintf("pool_beats seed DP: %v", err)
		}
		errDP := apDP.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: incoming}, true, 1, 1)
		if errDP != nil && !errors.Is(errDP, pow.ErrBlockPriceWorse) && !errors.Is(errDP, chain.ErrForkLostTieBreak) {
			return "", "", fmt.Sprintf("pool_beats unexpected DP error: %v", errDP)
		}
		beatsDP := errDP == nil

		// Cross-check pre-DP path agrees with post-DP path on exact ratio & tiebreak.
		apPre := chain.NewAccountPool(nil)
		if err := apPre.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: existing}, false, 1, 1); err != nil {
			return "", "", fmt.Sprintf("pool_beats seed pre-DP: %v", err)
		}
		errPre := apPre.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: incoming}, false, 1, 1)
		var chk string
		if (errPre == nil) != beatsDP {
			chk = fmt.Sprintf("AccountPool post-DP (%v) disagreed with pre-DP (%v)", errDP, errPre)
		}
		return "pool_beats " + bendBool(beatsDP), chk, ""

	case "pool_add":
		blk, isEmb, err := st.buildPoolBlock(args)
		if err != nil {
			return "", "", fmt.Sprintf("pool_add: %v", err)
		}
		addr, err := st.bindPoolAddr(isEmb)
		if err != nil {
			return "", "", fmt.Sprintf("pool_add: %v", err)
		}
		st.poolEvents.reset()
		addErr := st.pool.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: blk}, true, 1, 1)
		status, mapErr := classifyPoolAddResult(addErr, st.poolEvents, false)
		if mapErr != nil {
			return "", "", fmt.Sprintf("pool_add: %v", mapErr)
		}
		depth := len(st.pool.GetUncommittedAccountBlocksByAddress(addr))
		var chk string
		if st.pool.HasUncommittedBlocks(addr) != (depth > 0) {
			chk = fmt.Sprintf("HasUncommittedBlocks disagreed with depth=%d", depth)
		}
		return fmt.Sprintf("pool_add %s depth=%d", status, depth), chk, ""

	case "pool_force_add":
		blk, isEmb, err := st.buildPoolBlock(args)
		if err != nil {
			return "", "", fmt.Sprintf("pool_force_add: %v", err)
		}
		addr, err := st.bindPoolAddr(isEmb)
		if err != nil {
			return "", "", fmt.Sprintf("pool_force_add: %v", err)
		}
		st.poolEvents.reset()
		addErr := st.pool.ForceAddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: blk})
		status, mapErr := classifyPoolAddResult(addErr, st.poolEvents, true)
		if mapErr != nil {
			return "", "", fmt.Sprintf("pool_force_add: %v", mapErr)
		}
		depth := len(st.pool.GetUncommittedAccountBlocksByAddress(addr))
		var chk string
		if st.pool.HasUncommittedBlocks(addr) != (depth > 0) {
			chk = fmt.Sprintf("HasUncommittedBlocks disagreed with depth=%d", depth)
		}
		return fmt.Sprintf("pool_force_add %s depth=%d", status, depth), chk, ""

	case "pool_get":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("pool_get bad args: %v", args)
		}
		ht, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("pool_get parse error: %v", args)
		}
		if !st.poolAddrSet {
			return "pool_get None", "", ""
		}
		for _, b := range st.pool.GetUncommittedAccountBlocksByAddress(st.poolAddr) {
			if b.Height == ht {
				return fmt.Sprintf("pool_get Some=%d:%d:%d:%s:%d",
					b.Height,
					prNatFromHash(b.Hash),
					prBytesTagFromSig(b.Signature),
					bendBool(types.IsEmbeddedAddress(b.Address)),
					prNatFromHash(b.ChangesHash),
				), "", ""
			}
		}
		return "pool_get None", "", ""

	case "pool_blocks":
		if !st.poolAddrSet {
			return "pool_blocks -", "", ""
		}
		return "pool_blocks " + formatPRBlockList(st.pool.GetUncommittedAccountBlocksByAddress(st.poolAddr)), "", ""

	// -------------------------------------------------------------------------
	// 4. Genesis Conservation (6 commands)
	// -------------------------------------------------------------------------

	case "gen_reset":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("gen_reset bad args: %v", args)
		}
		fmin, err1 := strconv.ParseUint(args[0], 10, 64)
		fup, err2 := strconv.ParseUint(args[1], 10, 64)
		pstake, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("gen_reset parse error: %v", args)
		}
		if err := st.resetGenesis(fmin, fup, pstake); err != nil {
			return "", "", err.Error()
		}
		return "gen_reset ok", "", ""

	case "gen_add_token":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("gen_add_token bad args: %v", args)
		}
		ztsNat, err1 := strconv.ParseUint(args[0], 10, 64)
		supply, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("gen_add_token parse error: %v", args)
		}
		st.genTokens = append(st.genTokens, prGenToken{ztsNat: ztsNat, supply: supply})
		return "gen_add_token ok", "", ""

	case "gen_add_bal":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("gen_add_bal bad args: %v", args)
		}
		addrNat, err1 := strconv.ParseUint(args[0], 10, 64)
		ztsNat, err2 := strconv.ParseUint(args[1], 10, 64)
		amt, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("gen_add_bal parse error: %v", args)
		}
		st.genBalances = append(st.genBalances, prGenBal{addrNat: addrNat, ztsNat: ztsNat, amount: amt})
		return "gen_add_bal ok", "", ""

	case "gen_add_fusion":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("gen_add_fusion bad args: %v", args)
		}
		benefNat, err1 := strconv.ParseUint(args[0], 10, 64)
		amt, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("gen_add_fusion parse error: %v", args)
		}
		st.genFusions = append(st.genFusions, prGenFusion{benefNat: benefNat, amount: amt})
		return "gen_add_fusion ok", "", ""

	case "gen_add_pillar":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("gen_add_pillar bad args: %v", args)
		}
		nameNat, err1 := strconv.ParseUint(args[0], 10, 64)
		stake, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("gen_add_pillar parse error: %v", args)
		}
		st.genPillars = append(st.genPillars, prGenPillar{nameNat: nameNat, stake: stake})
		return "gen_add_pillar ok", "", ""

	case "gen_check":
		return st.evalGenCheck()

	default:
		return "", "", fmt.Sprintf("unknown pool_recency command %q", cmd)
	}
}

func classifyPoolAddResult(err error, rec *prPoolEventRecorder, isForce bool) (string, error) {
	if err == nil {
		if len(rec.deleted) > 0 && len(rec.inserted) > 0 {
			return "Replaced", nil
		}
		if len(rec.deleted) == 0 && len(rec.inserted) == 1 {
			return "Accepted", nil
		}
		if isForce && len(rec.deleted) == 0 && len(rec.inserted) == 0 {
			return "Duplicate", nil
		}
		return "", fmt.Errorf("ambiguous nil-error event counts: deleted=%d inserted=%d isForce=%v",
			len(rec.deleted), len(rec.inserted), isForce)
	}
	switch {
	case errors.Is(err, chain.ErrUncommittedPoolFull):
		return "RejectedCap", nil
	case errors.Is(err, chain.ErrBlockAlreadyInPool):
		return "Duplicate", nil
	case errors.Is(err, chain.ErrEmbeddedBlockImmutable),
		errors.Is(err, chain.ErrForkLostTieBreak),
		errors.Is(err, pow.ErrBlockPriceWorse):
		return "RejectedFork", nil
	case errors.Is(err, chain.ErrAccountBlockGap),
		errors.Is(err, chain.ErrAccountHeightAlreadyConfirmed),
		errors.Is(err, chain.ErrInvalidBlockHeight):
		return "RejectedContig", nil
	default:
		return "", fmt.Errorf("unexpected AccountPool error: %w", err)
	}
}

func (st *poolRecencyNodeState) scaleForZTS(ztsNat uint64) uint64 {
	switch ztsNat {
	case 1:
		return st.genZnnScale
	case 2:
		return st.genQsrScale
	default:
		return 1
	}
}

func (st *poolRecencyNodeState) evalGenCheck() (string, string, string) {
	declared := make(map[types.ZenonTokenStandard]bool, len(st.genTokens))
	tokens := make([]*genesis.TokenGenesisInfo, 0, len(st.genTokens))
	for _, tk := range st.genTokens {
		zts := prGenZTS(tk.ztsNat)
		if declared[zts] {
			return "", "", fmt.Sprintf("gen_check: duplicate token standard %d", tk.ztsNat)
		}
		declared[zts] = true
		scaled, ov := common.FromUint64(tk.supply).Mul(common.FromUint64(st.scaleForZTS(tk.ztsNat)))
		if ov {
			return "", "", "gen_check: token supply uint256 overflow"
		}
		tokens = append(tokens, &genesis.TokenGenesisInfo{
			Owner:         types.TokenContract,
			TokenName:     fmt.Sprintf("tok-%d", tk.ztsNat),
			TokenSymbol:   fmt.Sprintf("T%d", tk.ztsNat),
			TokenDomain:   "zenon.network",
			TotalSupply:   scaled,
			MaxSupply:     scaled,
			Decimals:      8,
			TokenStandard: zts,
		})
	}

	// Merge balances per address (CheckGenesis requires unique GenesisBlockConfig.Address)
	// and ensure every balance's ZTS was declared via gen_add_token.
	blocksByAddr := make(map[types.Address]*genesis.GenesisBlockConfig)
	var blockOrder []types.Address
	for _, b := range st.genBalances {
		zts := prGenZTS(b.ztsNat)
		if !declared[zts] {
			return "", "", fmt.Sprintf("gen_check: balance uses undeclared token zts=%d (call gen_add_token first)", b.ztsNat)
		}
		addr := prGenAddr(b.addrNat)
		blk, exists := blocksByAddr[addr]
		if !exists {
			blk = &genesis.GenesisBlockConfig{
				Address:     addr,
				BalanceList: make(map[types.ZenonTokenStandard]common.Uint256),
			}
			blocksByAddr[addr] = blk
			blockOrder = append(blockOrder, addr)
		}
		scaled, ov1 := common.FromUint64(b.amount).Mul(common.FromUint64(st.scaleForZTS(b.ztsNat)))
		next, ov2 := blk.BalanceList[zts].Add(scaled)
		if ov1 || ov2 {
			return "", "", "gen_check: balance uint256 overflow"
		}
		blk.BalanceList[zts] = next
	}
	genBlocks := make([]*genesis.GenesisBlockConfig, 0, len(blockOrder))
	for _, addr := range blockOrder {
		genBlocks = append(genBlocks, blocksByAddr[addr])
	}

	fusions := make([]*genesis.FusionGenesisInfo, 0, len(st.genFusions))
	for i, f := range st.genFusions {
		scaled, ov := common.FromUint64(f.amount).Mul(common.FromUint64(st.genQsrScale))
		if ov {
			return "", "", "gen_check: fusion amount uint256 overflow"
		}
		fusions = append(fusions, &genesis.FusionGenesisInfo{
			Owner:            prGenAddr(1000 + uint64(i+1)),
			Id:               prHashFromNat(uint64(i + 1)),
			Amount:           scaled,
			ExpirationHeight: 1,
			Beneficiary:      prGenAddr(100 + f.benefNat),
		})
	}

	pillars := make([]*genesis.PillarGenesisInfo, 0, len(st.genPillars))
	for i, p := range st.genPillars {
		scaled, ov := common.FromUint64(p.stake).Mul(common.FromUint64(st.genZnnScale))
		if ov {
			return "", "", "gen_check: pillar stake uint256 overflow"
		}
		pillars = append(pillars, &genesis.PillarGenesisInfo{
			Name:                  fmt.Sprintf("pillar-%d-%d", p.nameNat, i),
			BlockProducingAddress: prGenAddr(2000 + uint64(i+1)),
			RewardWithdrawAddress: prGenAddr(3000 + uint64(i+1)),
			StakeAddress:          prGenAddr(4000 + uint64(i+1)),
			Amount:                scaled,
		})
	}

	sporkAddr := types.DefaultSporkAddress
	cfg := &genesis.GenesisConfig{
		ChainIdentifier:     1,
		GenesisTimestampSec: 1,
		SporkAddress:        &sporkAddr,
		TokenConfig:         &genesis.TokenGenesisConfig{Tokens: tokens},
		PlasmaConfig:        &genesis.PlasmaGenesisConfig{Fusions: fusions},
		PillarConfig:        &genesis.PillarGenesisConfig{Pillars: pillars},
		SwapConfig:          &genesis.SwapGenesisConfig{},
		GenesisBlocks:       genBlocks,
	}

	checkErr := genesis.CheckGenesis(cfg)
	ok := checkErr == nil

	// Recompute sums directly from cfg (unscaling back to model units).
	var znnScaled, qsrScaled, fusScaled, pilScaled common.Uint256
	for _, blk := range cfg.GenesisBlocks {
		znnScaled, _ = znnScaled.Add(blk.BalanceList[types.ZnnTokenStandard])
		qsrScaled, _ = qsrScaled.Add(blk.BalanceList[types.QsrTokenStandard])
	}
	for _, f := range cfg.PlasmaConfig.Fusions {
		fusScaled, _ = fusScaled.Add(f.Amount)
	}
	for _, p := range cfg.PillarConfig.Pillars {
		pilScaled, _ = pilScaled.Add(p.Amount)
	}

	znnSum, znnRem, _ := znnScaled.DivMod(common.FromUint64(st.genZnnScale))
	qsrSum, qsrRem, _ := qsrScaled.DivMod(common.FromUint64(st.genQsrScale))
	fusSum, fusRem, _ := fusScaled.DivMod(common.FromUint64(st.genQsrScale))
	pilSum, pilRem, _ := pilScaled.DivMod(common.FromUint64(st.genZnnScale))

	var invErr string
	if !znnRem.IsZero() || !qsrRem.IsZero() || !fusRem.IsZero() || !pilRem.IsZero() {
		invErr = "gen_check unscaling left non-zero remainder"
	}
	return fmt.Sprintf("gen_check %s znn_sum=%s qsr_sum=%s fus_sum=%s pil_sum=%s",
		bendBool(ok), znnSum.String(), qsrSum.String(), fusSum.String(), pilSum.String()), invErr, ""
}

// -----------------------------------------------------------------------------
// Batched Bend Trace Runner for test/bend/pool_recency/trace.bend
// -----------------------------------------------------------------------------

type poolRecencyScenario struct {
	name  string
	lines []string
}

func runPoolRecencyTraceChunk(runner *bendRunner, cmdLines []string) ([]string, error) {
	tmpDir, err := os.MkdirTemp("", "bend-pool-recency-*")
	if err != nil {
		return nil, fmt.Errorf("mkdirtemp: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("chmod temp dir: %w", err)
	}

	cmdPath := filepath.Join(tmpDir, "cmds.txt")
	payload := strings.Join(cmdLines, "\n") + "\n"
	if err := os.WriteFile(cmdPath, []byte(payload), 0o644); err != nil {
		return nil, fmt.Errorf("write commands file: %w", err)
	}

	var cmd *exec.Cmd
	if runner.mode == "native" {
		cmd = exec.Command(runner.bendBin, poolRecencyTraceRelPath, "file", cmdPath)
		cmd.Dir = runner.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", runner.repoRoot+":/work:ro",
			"-v", tmpDir+":/bendio:ro",
			runner.image,
			poolRecencyTraceRelPath, "file", "/bendio/cmds.txt",
		)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bend pool_recency trace failed (%v): stderr=%q", err, strings.TrimSpace(stderr.String()))
	}

	rawLines := strings.Split(stdout.String(), "\n")
	lines := make([]string, 0, len(cmdLines))
	for _, ln := range rawLines {
		cleaned := strings.TrimSpace(strings.TrimRight(ln, "\r"))
		if cleaned != "" {
			lines = append(lines, cleaned)
		}
	}
	if len(lines) != len(cmdLines) {
		return nil, fmt.Errorf("pool_recency trace line count mismatch: got %d, want %d (stderr=%q)",
			len(lines), len(cmdLines), strings.TrimSpace(stderr.String()))
	}
	return lines, nil
}

func runPoolRecencyScenarios(t *testing.T, runner *bendRunner, scenarios []poolRecencyScenario) (totalSteps int, different int) {
	t.Helper()

	state, err := newPoolRecencyNodeState()
	if err != nil {
		emitUnreadable(t, "state-init", err.Error())
		return 0, len(scenarios)
	}
	defer state.close()

	idx := 0
	for idx < len(scenarios) {
		var chunkScenarios []poolRecencyScenario
		var chunkLines []string
		for idx < len(scenarios) {
			sc := scenarios[idx]
			needed := 1 + len(sc.lines)
			if len(chunkScenarios) > 0 && len(chunkLines)+needed > maxPoolRecencyBatchLines {
				break
			}
			chunkScenarios = append(chunkScenarios, sc)
			chunkLines = append(chunkLines, "reset_all")
			chunkLines = append(chunkLines, sc.lines...)
			idx++
		}

		modelLines, err := runPoolRecencyTraceChunk(runner, chunkLines)
		if err != nil {
			emitUnreadable(t, chunkScenarios[0].name, err.Error())
			different += len(chunkScenarios)
			totalSteps += len(chunkLines)
			continue
		}

		cursor := 0
		for _, sc := range chunkScenarios {
			scDiff := false

			resetModel := modelLines[cursor]
			cursor++
			resetNode, resetChk, resetUnr := state.evalLine("reset_all")
			if resetUnr != "" {
				emitUnreadable(t, sc.name, resetUnr)
				scDiff = true
			} else if resetNode != resetModel {
				emitDiff(t, sc.name, resetNode, resetModel)
				scDiff = true
			}
			if resetChk != "" {
				emitCheck(t, sc.name, 0, resetChk)
				scDiff = true
			}

			for stepIdx, line := range sc.lines {
				modelLine := modelLines[cursor]
				cursor++
				totalSteps++

				nodeLine, checkErr, unreadableErr := state.evalLine(line)
				if unreadableErr != "" {
					emitUnreadable(t, sc.name, unreadableErr)
					scDiff = true
					continue
				}
				if strings.HasPrefix(modelLine, "err ") {
					emitUnreadable(t, sc.name, fmt.Sprintf("model returned error %q for %q", modelLine, line))
					scDiff = true
					continue
				}
				if nodeLine != modelLine {
					emitDiff(t, sc.name, nodeLine, modelLine)
					scDiff = true
				}
				if checkErr != "" {
					emitCheck(t, sc.name, stepIdx+1, checkErr)
					scDiff = true
				}
			}

			if scDiff {
				different++
			}
		}
	}
	return totalSteps, different
}

// -----------------------------------------------------------------------------
// Written Scenarios (Steps 4 & 5: covers all 20 laws & all 3 Go -overlay faults)
// -----------------------------------------------------------------------------

func writtenPoolRecencyScenarios() []poolRecencyScenario {
	return []poolRecencyScenario{
		// 1. Mailbox embedded FIFO sequencer: strict FIFO drain, pop +1, empty no-op, multi-addr isolation
		//    (Laws 1-2; catches Go fault #3 `sequencer-pop-skips-two`)
		{
			name: "mailbox-embedded-fifo-sequencer",
			lines: []string{
				"mb_seq_info 1",
				"mb_seq_pop 1", // empty pop -> no-op cur=0 num=0
				"mb_send 1 11 1",
				"mb_send 1 22 1",
				"mb_send 1 33 1",
				"mb_send 2 77 1", // second embedded address isolated from addr 1
				"mb_seq_front 1",
				"mb_seq_drain 1",
				"mb_seq_info 1",
				"mb_seq_pop 1", // cur=1 num=3 (Fault #3 -> cur=2!)
				"mb_seq_info 1",
				"mb_seq_drain 1", // 22,33
				"mb_seq_info 2",  // cursor on addr 2 untouched: cur=0 num=1 front=Some=77
				"mb_seq_pop 1",   // cur=2 num=3
				"mb_seq_front 1", // Some=33
				"mb_seq_pop 1",   // cur=3 num=3
				"mb_seq_front 1", // None
				"mb_seq_pop 1",   // empty pop -> stays cur=3 num=3
				"mb_seq_drain 1", // -
				"mb_seq_pop 2",   // cur=1 num=1
				"mb_seq_drain 2", // -
				"mb_reset",
				"mb_seq_info 1",
			},
		},

		// 2. Mailbox receive semantics & user-address sequencer isolation (Laws 3, 4, 17)
		{
			name: "mailbox-receive-and-user-isolation",
			lines: []string{
				"mb_send 10 101 0", // user address 10: must NOT enqueue sequencer
				"mb_send 10 102 0",
				"mb_seq_info 10", // cur=0 num=0 front=None
				"mb_status 10 101",
				"mb_status 10 102",
				"mb_recv 11 10 101 901", // sender=11, recipient=10
				"mb_status 10 101",      // unrec=True, pend=False, recv=None (hdr belongs to sender 11!)
				"mb_status 10 102",      // sibling pending untouched: unrec=True, pend=True
				"mb_status 11 101",      // sender mailbox [0x06]: recv=Some=901
				"mb_status 11 102",      // unrelated send on sender: recv=None
				"mb_send 1 201 1",       // embedded address 1
				"mb_recv 12 1 201 902",
				"mb_status 1 201",  // unrec=True, pend=False, recv=None
				"mb_status 12 201", // recv=Some=902
				"mb_seq_info 1",    // sequencer entry still present until popped
			},
		},

		// 3. Recency DP gate, embedded exemption & parent/frontier pass (Laws 5, 6, 7)
		{
			name: "recency-dp-gate-and-exemptions",
			lines: []string{
				"rec_init 0 300 10 100:1,200:5,300:10 1:5",
				"rec_check 0 999 3", // DP inactive -> even non-canonical passes
				"rec_check 0 100 1", // DP inactive -> even pre-spork passes
				"rec_check 1 999 3", // DP inactive + embedded -> Ok
				"rec_init 1 300 10 100:1,200:5,300:10 1:5",
				"rec_check 1 999 3",  // DP active + embedded + non-canonical -> Ok (Law 6)
				"rec_check 1 100 1",  // DP active + embedded + pre-spork -> Ok (Law 6)
				"rec_check 0 300 10", // DP active + parent/frontier ack -> Ok (Law 7)
				"rec_reset",
				"rec_check 0 999 3", // after reset, inactive -> Ok
			},
		},

		// 4. Recency canonical check, enforced-spork freshness & unactivated/future sporks
		//    (Laws 8, 9, 18; catches Go fault #2 `recency-allows-stale-spork-ack`)
		{
			name: "recency-canonical-and-enforced-sporks",
			lines: []string{
				"rec_init 1 500 20 100:1,200:5,300:10,400:15,500:20 0:18,1:5,1:10,1:25",
				"rec_check 0 999 10", // non-canonical hash -> ErrMissing (Law 8)
				"rec_check 0 200 10", // wrong height for canonical hash -> ErrMissing (Law 8)
				"rec_check 0 100 1",  // canonical height 1 < min_ack=10 -> ErrStale (Law 9, Fault #2!)
				"rec_check 0 200 5",  // canonical height 5 < min_ack=10 -> ErrStale (Law 9, Fault #2!)
				"rec_check 0 300 10", // exact enforcement boundary 10 == 10 -> Ok (Law 18)
				"rec_check 0 400 15", // 15 >= 10 -> Ok (ignores unactivated 0:18 & future 1:25)
				"rec_check 0 500 20", // parent frontier -> Ok
			},
		},

		// 5. Recency uncommitted chain eviction & descendant truncation (Law 10; secondary Fault #2 trigger)
		{
			name: "recency-chain-eviction-and-descendants",
			lines: []string{
				"rec_init 1 300 10 100:1,200:5,300:10 1:5",
				"pool_reset 0 0",
				"pool_add 1 10 0 0 0 1 100 0 200 5",  // Ok (height 5 == min 5)
				"pool_add 2 20 10 0 0 1 100 0 100 1", // Stale (height 1 < min 5)
				"pool_add 3 30 20 0 0 1 100 0 300 10",
				"rec_evict", // keeps h1, evicts [h2, h3] (even though h3 acked frontier!)
				"pool_blocks",
				// First block missing -> evicts entire remaining chain
				"pool_reset 0 0",
				"pool_add 1 11 0 0 0 1 50 0 999 4",
				"pool_add 2 21 11 0 0 1 50 0 300 10",
				"rec_evict",
				"pool_blocks",
				// Embedded pool chain is unconditionally exempt from recency eviction
				"pool_reset 0 0",
				"pool_add 1 31 0 1 7 1 50 0 100 1",
				"pool_add 2 32 31 1 8 1 50 0 999 4",
				"rec_evict",
				"pool_blocks",
			},
		},

		// 6. AccountPool depth cap = 500 user-only; embedded & ForceAdd exempt (Law 11)
		{
			name: "pool-depth-500-cap-user-vs-exempt",
			lines: []string{
				"pool_depth_check 0 0 0",
				"pool_depth_check 1 0 0",
				"pool_depth_check 499 0 0", // < 500 -> True
				"pool_depth_check 500 0 0", // >= 500 -> False
				"pool_depth_check 501 0 0", // >= 500 -> False
				"pool_depth_check 500 1 0", // embedded exempt -> True
				"pool_depth_check 501 1 0", // embedded exempt -> True
				"pool_depth_check 500 0 1", // ForceAdd exempt -> True
				"pool_depth_check 501 0 1", // ForceAdd exempt -> True
				"pool_depth_check 501 1 1", // embedded + ForceAdd -> True
			},
		},

		// 7. AccountPool priority total order, smaller-hash tiebreak, fork truncation & contiguity
		//    (Laws 12, 13, 19; catches Go fault #1 `pool-tiebreak-prefers-larger-hash`)
		{
			name: "pool-priority-order-and-smaller-hash-tiebreak",
			lines: []string{
				// Strict total order & cross-multiplied ratios via pool_beats
				"pool_beats 50 0 10 50 0 10", // irreflexive -> False
				"pool_beats 50 0 5 50 0 9",   // equal ratio, smaller hash 5 < 9 -> True (Fault #1!)
				"pool_beats 50 0 9 50 0 5",   // equal ratio, larger hash 9 > 5 -> False (Fault #1!)
				"pool_beats 100 1 20 50 0 3", // 100/2 == 50/1 tie, 20 > 3 -> False
				"pool_beats 100 1 2 50 0 3",  // 100/2 == 50/1 tie, 2 < 3 -> True
				"pool_beats 101 1 99 50 0 1", // 101*1 > 50*2 -> True regardless of hash
				"pool_beats 99 1 1 50 0 99",  // 99*1 < 50*2 -> False regardless of hash
				// Live AccountPool fork competition, tiebreak & higher-descendant truncation
				"pool_reset 5 500",
				"pool_add 5 500 400 0 0 1 50 0 300 10", // already confirmed -> RejectedContig
				"pool_add 7 70 60 0 0 1 50 0 300 10",   // gap -> RejectedContig
				"pool_add 6 20 500 0 0 1 50 0 300 10",  // Accepted (depth=1)
				"pool_add 7 30 20 0 0 1 50 0 300 10",   // Accepted (depth=2)
				"pool_add 6 20 500 0 0 1 50 0 300 10",  // Duplicate (depth=2)
				"pool_add 6 25 500 0 0 1 50 0 300 10",  // equal price, larger hash 25 > 20 -> RejectedFork (Fault #1!)
				"pool_add 6 15 500 0 0 1 50 0 300 10",  // equal price, smaller hash 15 < 20 -> Replaced + truncates h7 (Fault #1!)
				"pool_blocks",
				"pool_add 7 31 15 0 0 1 50 0 300 10",  // re-extend from h6(15)
				"pool_add 6 90 500 0 0 1 40 0 300 10", // lower price -> RejectedFork
				"pool_add 6 90 500 0 0 1 80 0 300 10", // higher price -> Replaced + truncates h7
				"pool_get 6",
				"pool_get 7",
				"pool_blocks",
			},
		},

		// 8. AccountPool embedded non-zero ChangesHash immutability (Law 14)
		{
			name: "pool-embedded-changes-hash-immutable",
			lines: []string{
				"pool_reset 0 0",
				"pool_add 1 50 0 1 77 1 10 0 300 10",  // embedded with ChangesHash=77 != 0
				"pool_add 2 60 50 1 0 1 10 0 300 10",  // embedded with ChangesHash=0
				"pool_add 1 1 0 1 88 1 9999 0 300 10", // higher price + smaller hash MUST STILL be RejectedFork!
				"pool_add 2 5 50 1 99 1 100 0 300 10", // h2 has ChangesHash=0 -> CAN be Replaced!
				"pool_get 1",
				"pool_get 2",
				"pool_blocks",
			},
		},

		// 9. AccountPool ForceAdd: unequal-bytes replacement + higher replay, idempotent duplicate,
		//    different-hash truncation, and authoritative override of embedded immutability (Law 15)
		{
			name: "pool-force-add-unequal-bytes-replay",
			lines: []string{
				"pool_reset 0 0",
				"pool_add 1 10 0 0 0 1 100 0 200 5",
				"pool_add 2 20 10 0 0 2 100 0 200 5",
				"pool_add 3 30 20 0 0 3 100 0 200 5",
				"pool_force_add 1 10 0 0 0 1 100 0 200 5",  // exact same bytes -> Duplicate, depth=3
				"pool_force_add 1 10 0 0 0 99 100 0 200 5", // same hash, unequal bytes_tag=99 -> Replaced + replays h2, h3!
				"pool_get 1",
				"pool_blocks",
				"pool_force_add 2 25 10 0 0 4 50 0 200 5", // different hash at h2 -> Replaced, drops unlinked h3
				"pool_blocks",
				// ForceAdd authoritatively overrides embedded non-zero ChangesHash immutability
				"pool_reset 0 0",
				"pool_add 1 50 0 1 77 1 10 0 300 10",
				"pool_force_add 1 51 0 1 88 2 1 0 300 10",
				"pool_get 1",
				"pool_blocks",
			},
		},

		// 10. Genesis conservation: valid multi-contract config + every individual invariant failure (Laws 16, 20)
		{
			name: "genesis-conservation-valid-and-violations",
			lines: []string{
				// Valid config (fmin=10, unit=1, pstake=15)
				"gen_reset 10 0 15",
				"gen_add_token 1 35",
				"gen_add_token 2 20",
				"gen_add_bal 2 1 30", // PillarContract ZNN = 30 == 2 * 15
				"gen_add_bal 10 1 5", // user ZNN = 5 (total ZNN = 35)
				"gen_add_bal 1 2 20", // PlasmaContract QSR = 20 == 10 + 10
				"gen_add_fusion 10 10",
				"gen_add_fusion 11 10",
				"gen_add_pillar 1 15",
				"gen_add_pillar 2 15",
				"gen_check",
				// Token totalSupply mismatch -> False
				"gen_add_bal 12 1 1",
				"gen_check",
				// PlasmaContract QSR != sum fusions -> False
				"gen_reset 10 0 15",
				"gen_add_token 1 0",
				"gen_add_token 2 25",
				"gen_add_bal 1 2 25",
				"gen_add_fusion 10 10",
				"gen_check",
				// PillarContract ZNN != sum pillars -> False
				"gen_reset 10 0 15",
				"gen_add_token 1 15",
				"gen_add_token 2 0",
				"gen_add_bal 2 1 10",
				"gen_add_bal 10 1 5",
				"gen_add_pillar 1 15",
				"gen_check",
				// SwapContract non-zero ZNN -> False
				"gen_reset 10 0 15",
				"gen_add_token 1 5",
				"gen_add_token 2 0",
				"gen_add_bal 3 1 5",
				"gen_check",
				// SwapContract non-zero QSR -> False
				"gen_reset 10 0 15",
				"gen_add_token 1 0",
				"gen_add_token 2 5",
				"gen_add_bal 3 2 5",
				"gen_check",
				// Fusion below FuseMinAmount (90 < 100 with unit=10) -> False
				"gen_reset 100 9 15",
				"gen_add_token 1 0",
				"gen_add_token 2 90",
				"gen_add_bal 1 2 90",
				"gen_add_fusion 10 90",
				"gen_check",
				// Fusion not a multiple of CostPerFusionUnit (105 % 10 != 0) -> False
				"gen_reset 100 9 15",
				"gen_add_token 1 0",
				"gen_add_token 2 105",
				"gen_add_bal 1 2 105",
				"gen_add_fusion 10 105",
				"gen_check",
				// Valid scaled unit=10 fusion (110 >= 100 and 110 % 10 == 0) -> True
				"gen_reset 100 9 15",
				"gen_add_token 1 0",
				"gen_add_token 2 110",
				"gen_add_bal 1 2 110",
				"gen_add_fusion 10 110",
				"gen_check",
				// Pillar stake != expected pillar_stake -> False
				"gen_reset 10 0 15",
				"gen_add_token 1 14",
				"gen_add_token 2 0",
				"gen_add_bal 2 1 14",
				"gen_add_pillar 1 14",
				"gen_check",
			},
		},

		// 11. End-to-end Phase 2B story matching model.bend:story_pool_recency_pipeline() (Law 20)
		{
			name: "end-to-end-pool-recency-story",
			lines: []string{
				// Mailbox
				"mb_send 1 11 1",
				"mb_send 1 22 1",
				"mb_seq_drain 1",
				"mb_recv 10 1 11 91",
				"mb_status 1 11",
				"mb_status 1 22",
				"mb_status 10 11",
				"mb_status 10 91",
				// Recency + Eviction
				"rec_init 1 300 10 100:1,200:5,300:10 1:5",
				"pool_reset 0 0",
				"pool_add 1 10 0 0 0 1 100 0 200 5",
				"pool_add 2 20 10 0 0 1 100 0 100 1",
				"pool_add 3 30 20 0 0 1 100 0 300 10",
				"rec_evict",
				"pool_blocks",
				// AccountPool tiebreak + ForceAdd replay
				"pool_beats 50 0 5 50 0 9",
				"pool_add 2 20 10 0 0 1 100 0 200 5",
				"pool_force_add 1 10 0 0 0 99 100 0 200 5",
				"pool_blocks",
				// Genesis conservation
				"gen_reset 10 0 15",
				"gen_add_token 1 35",
				"gen_add_token 2 20",
				"gen_add_bal 2 1 30",
				"gen_add_bal 10 1 5",
				"gen_add_bal 1 2 20",
				"gen_add_fusion 10 10",
				"gen_add_fusion 11 10",
				"gen_add_pillar 1 15",
				"gen_add_pillar 2 15",
				"gen_check",
			},
		},
	}
}

// -----------------------------------------------------------------------------
// Deterministic Randomized Differential Scenarios (Step 4)
// -----------------------------------------------------------------------------

func randomPoolRecencyScenarios(count int, seed int64) []poolRecencyScenario {
	if count <= 0 {
		return nil
	}
	rng := rand.New(rand.NewSource(seed))
	out := make([]poolRecencyScenario, 0, count)

	for i := 0; i < count; i++ {
		var lines []string

		// 1. Mailbox random operations (embedded addrs 1..3, user addrs 10..12)
		embAddr := uint64(1 + rng.Intn(3))
		usrAddr := uint64(10 + rng.Intn(3))
		senderAddr := uint64(13 + rng.Intn(3))
		hA := uint64(100 + rng.Intn(400))
		hB := hA + 1 + uint64(rng.Intn(50))
		hC := hB + 1 + uint64(rng.Intn(50))
		rA := uint64(900 + rng.Intn(99))
		lines = append(lines,
			fmt.Sprintf("mb_send %d %d 1", embAddr, hA),
			fmt.Sprintf("mb_send %d %d 1", embAddr, hB),
			fmt.Sprintf("mb_send %d %d 0", usrAddr, hC),
			fmt.Sprintf("mb_seq_drain %d", embAddr),
			fmt.Sprintf("mb_seq_pop %d", embAddr),
			fmt.Sprintf("mb_seq_info %d", embAddr),
			fmt.Sprintf("mb_seq_info %d", usrAddr),
			fmt.Sprintf("mb_recv %d %d %d %d", senderAddr, embAddr, hA, rA),
			fmt.Sprintf("mb_status %d %d", embAddr, hA),
			fmt.Sprintf("mb_status %d %d", embAddr, hB),
			fmt.Sprintf("mb_status %d %d", senderAddr, hA),
			fmt.Sprintf("mb_status %d %d", usrAddr, hC),
		)

		// 2. Recency + AccountPool eviction
		fHt := uint64(12 + rng.Intn(20)) // 12..31
		midHt := uint64(4 + rng.Intn(6)) // 4..9
		dpActive := rng.Intn(4) != 0     // 75% active
		enfHt := uint64(3 + rng.Intn(int(fHt-3)))
		futHt := fHt + 1 + uint64(rng.Intn(10))
		unactHt := uint64(2 + rng.Intn(int(fHt-1)))
		canonCSV := fmt.Sprintf("101:1,202:%d,303:%d", midHt, fHt)
		sporkCSV := fmt.Sprintf("0:%d,1:%d,1:%d", unactHt, enfHt, futHt)
		dpInt := 0
		if dpActive {
			dpInt = 1
		}
		lines = append(lines,
			fmt.Sprintf("rec_init %d 303 %d %s %s", dpInt, fHt, canonCSV, sporkCSV),
			"rec_check 0 101 1",
			fmt.Sprintf("rec_check 0 202 %d", midHt),
			fmt.Sprintf("rec_check 0 303 %d", fHt),
			fmt.Sprintf("rec_check 0 999 %d", midHt),
			fmt.Sprintf("rec_check 1 999 %d", midHt),
		)

		// 3. AccountPool chain, fork, tie-break, ForceAdd replay & recency eviction
		p1 := uint64(10 + rng.Intn(90))
		b1p := uint64(rng.Intn(4))
		p2 := uint64(10 + rng.Intn(90))
		b2p := uint64(rng.Intn(4))
		if rng.Intn(2) == 0 {
			// Force exact tie to exercise smaller-hash tie-breaking frequently
			p2 = p1
			b2p = b1p
		}
		bh1 := uint64(20 + rng.Intn(50))
		bh2 := uint64(20 + rng.Intn(50))
		bhFork := uint64(10 + rng.Intn(60))
		bt1 := uint64(1 + rng.Intn(5))
		bt2 := bt1 + 1 + uint64(rng.Intn(5))
		isEmbPool := rng.Intn(4) == 0
		embFlag := 0
		chVal := uint64(0)
		if isEmbPool {
			embFlag = 1
			if rng.Intn(2) == 0 {
				chVal = uint64(1 + rng.Intn(50))
			}
		}
		lines = append(lines,
			fmt.Sprintf("pool_beats %d %d %d %d %d %d", p1, b1p, bh1, p2, b2p, bh2),
			"pool_reset 0 0",
			fmt.Sprintf("pool_add 1 %d 0 %d %d %d %d %d 202 %d", bh1, embFlag, chVal, bt1, p1, b1p, midHt),
			fmt.Sprintf("pool_add 2 %d %d %d 0 %d %d %d 101 1", bh2+100, bh1, embFlag, bt1, p2, b2p),
			fmt.Sprintf("pool_add 1 %d 0 %d 0 %d %d %d 303 %d", bhFork, embFlag, bt2, p2, b2p, fHt),
			fmt.Sprintf("pool_force_add 1 %d 0 %d %d %d %d %d 202 %d", bh1, embFlag, chVal, bt2, p1, b1p, midHt),
			"pool_get 1",
			"pool_blocks",
			"rec_evict",
			"pool_blocks",
		)

		// 4. Genesis conservation (valid + mutated)
		unitPred := uint64(0)
		if rng.Intn(2) == 1 {
			unitPred = 9 // unit=10, fmin=100
		}
		unit := unitPred + 1
		fmin := 10 * unit
		pstake := uint64(15)
		nPillars := uint64(1 + rng.Intn(3))
		pilZnn := nPillars * pstake
		userZnn := uint64(1 + rng.Intn(25))
		fusAmt1 := fmin + uint64(rng.Intn(4))*unit
		fusAmt2 := fmin + uint64(rng.Intn(4))*unit
		if rng.Intn(5) == 0 && unit > 1 {
			fusAmt2 += 1 // inject non-unit fusion error
		}
		totFus := fusAmt1 + fusAmt2
		swapLeak := uint64(0)
		if rng.Intn(5) == 0 {
			swapLeak = 1 // inject SwapContract non-zero violation
		}
		lines = append(lines,
			fmt.Sprintf("gen_reset %d %d %d", fmin, unitPred, pstake),
			fmt.Sprintf("gen_add_token 1 %d", pilZnn+userZnn+swapLeak),
			fmt.Sprintf("gen_add_token 2 %d", totFus),
			fmt.Sprintf("gen_add_bal 2 1 %d", pilZnn),
			fmt.Sprintf("gen_add_bal 10 1 %d", userZnn),
			fmt.Sprintf("gen_add_bal 1 2 %d", totFus),
			fmt.Sprintf("gen_add_fusion 10 %d", fusAmt1),
			fmt.Sprintf("gen_add_fusion 11 %d", fusAmt2),
		)
		if swapLeak > 0 {
			lines = append(lines, fmt.Sprintf("gen_add_bal 3 1 %d", swapLeak))
		}
		for p := uint64(1); p <= nPillars; p++ {
			lines = append(lines, fmt.Sprintf("gen_add_pillar %d %d", p, pstake))
		}
		lines = append(lines, "gen_check")

		out = append(out, poolRecencyScenario{
			name:  fmt.Sprintf("random-%02d", i),
			lines: lines,
		})
	}
	return out
}

// TestBendPoolRecency runs Step 4 (written + BEND_RANDOM differential scenarios)
// and Step 5 (with BEND_RANDOM=0 under go test -overlay fault injection) comparing
// production internal/chain & internal/genesis against test/bend/pool_recency/trace.bend.
func TestBendPoolRecency(t *testing.T) {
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
	seed, err := parseEnvInt64("BEND_SEED", poolRecencyDefaultRandomSeed)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := writtenPoolRecencyScenarios()
	scenarios = append(scenarios, randomPoolRecencyScenarios(randomCount, seed)...)

	steps, diff := runPoolRecencyScenarios(t, runner, scenarios)
	t.Logf("pool_recency differential: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, randomCount, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Exhaustive Sequence Enumeration (TestBendPoolRecencyExhaustive)
// -----------------------------------------------------------------------------

type poolRecencyExState struct {
	step        uint64
	mbHash      uint64
	poolIsEmb   bool
	poolTipH    uint64
	poolTipHash uint64
}

type poolRecencyExAction struct {
	name  string
	build func(st poolRecencyExState) ([]string, poolRecencyExState)
}

func poolRecencyAlphabet() []poolRecencyExAction {
	return []poolRecencyExAction{
		{
			name: "mb_emb_send_pop",
			build: func(st poolRecencyExState) ([]string, poolRecencyExState) {
				st.step++
				st.mbHash += 2
				h1, h2 := st.mbHash-1, st.mbHash
				return []string{
					fmt.Sprintf("mb_send 1 %d 1", h1),
					fmt.Sprintf("mb_send 1 %d 1", h2),
					"mb_seq_info 1",
					"mb_seq_pop 1",
					"mb_seq_drain 1",
				}, st
			},
		},
		{
			name: "mb_user_send_recv",
			build: func(st poolRecencyExState) ([]string, poolRecencyExState) {
				st.step++
				st.mbHash++
				h := st.mbHash
				rh := 500 + h
				return []string{
					fmt.Sprintf("mb_send 10 %d 0", h),
					fmt.Sprintf("mb_recv 11 10 %d %d", h, rh),
					fmt.Sprintf("mb_status 10 %d", h),
					fmt.Sprintf("mb_status 11 %d", h),
					"mb_seq_info 10",
				}, st
			},
		},
		{
			name: "rec_active_check",
			build: func(st poolRecencyExState) ([]string, poolRecencyExState) {
				st.step++
				enf := uint64(5)
				if st.step%2 == 0 {
					enf = 8
				}
				return []string{
					fmt.Sprintf("rec_init 1 300 10 100:1,200:5,250:8,300:10 0:9,1:%d,1:15", enf),
					"rec_check 0 100 1",
					"rec_check 0 200 5",
					"rec_check 0 250 8",
					"rec_check 0 999 8",
					"rec_check 1 999 8",
				}, st
			},
		},
		{
			name: "rec_evict_chain",
			build: func(st poolRecencyExState) ([]string, poolRecencyExState) {
				st.step++
				var lines []string
				if st.poolIsEmb || st.poolTipH == 0 {
					lines = append(lines, "pool_reset 0 0")
					st.poolIsEmb = false
					st.poolTipH = 0
					st.poolTipHash = 0
				}
				h1 := 10 + st.step*10
				h2 := h1 + 1
				lines = append(lines,
					"rec_init 1 300 10 100:1,200:5,300:10 1:5",
					fmt.Sprintf("pool_add %d %d %d 0 0 1 50 0 200 5", st.poolTipH+1, h1, st.poolTipHash),
					fmt.Sprintf("pool_add %d %d %d 0 0 1 50 0 100 1", st.poolTipH+2, h2, h1),
					"rec_evict",
					"pool_blocks",
				)
				st.poolTipH++
				st.poolTipHash = h1
				return lines, st
			},
		},
		{
			name: "pool_append_fork",
			build: func(st poolRecencyExState) ([]string, poolRecencyExState) {
				st.step++
				var lines []string
				if st.poolIsEmb {
					lines = append(lines, "pool_reset 0 0")
					st.poolIsEmb = false
					st.poolTipH = 0
					st.poolTipHash = 0
				}
				hMain := 50 + st.step*5
				hWin := hMain - 2 // strictly smaller hash on tied price -> wins!
				lines = append(lines,
					fmt.Sprintf("pool_add %d %d %d 0 0 1 60 0 300 10", st.poolTipH+1, hMain, st.poolTipHash),
					fmt.Sprintf("pool_add %d %d %d 0 0 2 60 0 300 10", st.poolTipH+1, hWin, st.poolTipHash),
					"pool_blocks",
				)
				st.poolTipH++
				st.poolTipHash = hWin
				return lines, st
			},
		},
		{
			name: "pool_force_replay",
			build: func(st poolRecencyExState) ([]string, poolRecencyExState) {
				st.step++
				var lines []string
				if st.poolIsEmb || st.poolTipH == 0 {
					lines = append(lines, "pool_reset 0 0")
					st.poolIsEmb = false
					st.poolTipH = 0
					st.poolTipHash = 0
				}
				h1 := 20 + st.step*7
				h2 := h1 + 1
				lines = append(lines,
					fmt.Sprintf("pool_add %d %d %d 0 0 1 80 0 300 10", st.poolTipH+1, h1, st.poolTipHash),
					fmt.Sprintf("pool_add %d %d %d 0 0 2 80 0 300 10", st.poolTipH+2, h2, h1),
					fmt.Sprintf("pool_force_add %d %d %d 0 0 1 80 0 300 10", st.poolTipH+1, h1, st.poolTipHash),
					fmt.Sprintf("pool_force_add %d %d %d 0 0 9 80 0 300 10", st.poolTipH+1, h1, st.poolTipHash),
					fmt.Sprintf("pool_get %d", st.poolTipH+1),
					"pool_blocks",
				)
				st.poolTipH += 2
				st.poolTipHash = h2
				return lines, st
			},
		},
		{
			name: "pool_emb_immut_depth",
			build: func(st poolRecencyExState) ([]string, poolRecencyExState) {
				st.step++
				st.poolIsEmb = true
				st.poolTipH = 1
				st.poolTipHash = 40
				return []string{
					"pool_reset 0 0",
					"pool_add 1 40 0 1 77 1 10 0 300 10",
					"pool_add 1 5 0 1 88 2 999 0 300 10",
					"pool_get 1",
					"pool_depth_check 500 0 0",
					"pool_depth_check 500 1 0",
					"pool_beats 50 0 5 50 0 9",
				}, st
			},
		},
		{
			name: "gen_conservation",
			build: func(st poolRecencyExState) ([]string, poolRecencyExState) {
				st.step++
				if st.step%2 == 1 {
					return []string{
						"gen_reset 10 0 15",
						"gen_add_token 1 20",
						"gen_add_token 2 10",
						"gen_add_bal 2 1 15",
						"gen_add_bal 10 1 5",
						"gen_add_bal 1 2 10",
						"gen_add_fusion 10 10",
						"gen_add_pillar 1 15",
						"gen_check",
					}, st
				}
				return []string{
					"gen_reset 100 9 15",
					"gen_add_token 1 15",
					"gen_add_token 2 105",
					"gen_add_bal 2 1 15",
					"gen_add_bal 1 2 105",
					"gen_add_fusion 10 105",
					"gen_add_pillar 1 15",
					"gen_check",
				}, st
			},
		},
	}
}

func buildPoolRecencyExhaustiveShard(alphabet []poolRecencyExAction, depth, totalShards, shard int) ([]poolRecencyScenario, string) {
	var scenarios []poolRecencyScenario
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
			st := poolRecencyExState{}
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
			scenarios = append(scenarios, poolRecencyScenario{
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

// TestBendPoolRecencyExhaustive runs Step 6 sharded exhaustive sequence comparison
// up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact summary line
// validated by test/bend/summary.py.
// Returns cleanly without skipping when BEND_DEPTH is unset or 0.
func TestBendPoolRecencyExhaustive(t *testing.T) {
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

	alphabet := poolRecencyAlphabet()
	scenarios, namesDigest := buildPoolRecencyExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runPoolRecencyScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
