//go:build bendrules

package bend_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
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
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/gorand"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/points"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	electionsIndexTraceRelPath      = "test/bend/elections_index/trace.bend"
	electionsIndexDefaultRandomSeed = int64(20260406)
	maxElectionsIndexBatchLines     = 350
)

// Fixed 32-byte Ed25519 public key and derived Zenon producer address used for
// PointStore period/compound point verification.
var (
	eiTestPubKey = [32]byte{
		0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88,
		0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x01,
		0x10, 0x20, 0x30, 0x40, 0x50, 0x60, 0x70, 0x80,
		0x90, 0xa0, 0xb0, 0xc0, 0xd0, 0xe0, 0xf0, 0x02,
	}
	eiTestProdAddr = types.PubKeyToAddress(eiTestPubKey[:])
)

// -----------------------------------------------------------------------------
// Deterministic Order-Preserving Bijections (Bend Nat <-> Zenon Go Types)
// -----------------------------------------------------------------------------

// eiPillarName formats pillar Nat id as fixed-width zero-padded decimal so
// lexicographical byte order matches Nat order identically for SortPDByWeight.
func eiPillarName(id uint64) string {
	return fmt.Sprintf("p%020d", id)
}

func eiPillarIDFromName(name string) (uint64, error) {
	if !strings.HasPrefix(name, "p") {
		return 0, fmt.Errorf("unexpected pillar name %q", name)
	}
	return strconv.ParseUint(name[1:], 10, 64)
}

// eiAddr maps Nat id into a non-zero user Zenon address (addr[0] == 0x00).
func eiAddr(id uint64) types.Address {
	var a types.Address
	a[0] = types.UserAddrByte
	a[1] = 0x33
	binary.BigEndian.PutUint64(a[12:20], id)
	return a
}

func eiIDFromAddr(a types.Address) uint64 {
	return binary.BigEndian.Uint64(a[12:20])
}

func eiHashFromNat(n uint64) types.Hash {
	var h types.Hash
	binary.BigEndian.PutUint64(h[24:32], n)
	return h
}

func eiNatFromHash(h types.Hash) uint64 {
	return binary.BigEndian.Uint64(h[24:32])
}

func eiMomHash(height, fork uint64) types.Hash {
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[0:8], height)
	binary.BigEndian.PutUint64(buf[8:16], fork)
	return crypto.SHA3256(buf[:])
}

// -----------------------------------------------------------------------------
// CSV Parsers & Formatters matching test/bend/elections_index/trace.bend
// -----------------------------------------------------------------------------

type eiPD struct {
	name   uint64
	weight uint64
}

type eiMomStamp struct {
	height   uint64
	ts       uint64
	hash     uint64
	prevHash uint64
}

type eiPointSpec struct {
	prevHash   uint64
	endHash    uint64
	expNum     uint64
	factNum    uint64
	weightSum  uint64
	numPresent uint64
}

func parseEINatCSV(s string) ([]uint64, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]uint64, 0, len(parts))
	for _, p := range parts {
		v, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("bad nat %q in %q", p, s)
		}
		out = append(out, v)
	}
	return out, nil
}

func parseEIPDCSV(s string) ([]eiPD, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	items := strings.Split(s, ",")
	out := make([]eiPD, 0, len(items))
	for _, it := range items {
		parts := strings.Split(it, ":")
		if len(parts) != 2 {
			return nil, fmt.Errorf("bad pd item %q", it)
		}
		n, err1 := strconv.ParseUint(parts[0], 10, 64)
		w, err2 := strconv.ParseUint(parts[1], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("bad pd numbers %q", it)
		}
		out = append(out, eiPD{name: n, weight: w})
	}
	return out, nil
}

func parseEIMomStampCSV(s string) ([]eiMomStamp, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	items := strings.Split(s, ",")
	out := make([]eiMomStamp, 0, len(items))
	for _, it := range items {
		parts := strings.Split(it, ":")
		if len(parts) != 4 {
			return nil, fmt.Errorf("bad mom stamp item %q", it)
		}
		h, err1 := strconv.ParseUint(parts[0], 10, 64)
		ts, err2 := strconv.ParseUint(parts[1], 10, 64)
		ha, err3 := strconv.ParseUint(parts[2], 10, 64)
		ph, err4 := strconv.ParseUint(parts[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return nil, fmt.Errorf("bad mom stamp numbers %q", it)
		}
		out = append(out, eiMomStamp{height: h, ts: ts, hash: ha, prevHash: ph})
	}
	return out, nil
}

func parseEIPointSpec(s string) (eiPointSpec, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 6 {
		return eiPointSpec{}, fmt.Errorf("bad point spec %q", s)
	}
	v0, err0 := strconv.ParseUint(parts[0], 10, 64)
	v1, err1 := strconv.ParseUint(parts[1], 10, 64)
	v2, err2 := strconv.ParseUint(parts[2], 10, 64)
	v3, err3 := strconv.ParseUint(parts[3], 10, 64)
	v4, err4 := strconv.ParseUint(parts[4], 10, 64)
	v5, err5 := strconv.ParseUint(parts[5], 10, 64)
	if err0 != nil || err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
		return eiPointSpec{}, fmt.Errorf("bad point spec numbers %q", s)
	}
	return eiPointSpec{
		prevHash:   v0,
		endHash:    v1,
		expNum:     v2,
		factNum:    v3,
		weightSum:  v4,
		numPresent: v5,
	}, nil
}

func formatEIPDCSV(ds []types.PillarDelegation) (string, error) {
	if len(ds) == 0 {
		return "-", nil
	}
	parts := make([]string, len(ds))
	for i, d := range ds {
		id, err := eiPillarIDFromName(d.Name)
		if err != nil {
			return "", err
		}
		parts[i] = fmt.Sprintf("%d:%s", id, d.Weight.String())
	}
	return strings.Join(parts, ","), nil
}

func formatEIPoint(prev, end, expNum, factNum, weightSum, numPresent uint64) string {
	return fmt.Sprintf("prev=%d end=%d exp=%d fact=%d w=%d np=%d",
		prev, end, expNum, factNum, weightSum, numPresent)
}

func formatEIIntSliceCSV(xs []int) string {
	if len(xs) == 0 {
		return "-"
	}
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(x)
	}
	return strings.Join(parts, ",")
}

// makeSelProdCmdLine constructs a sel_prod command whose (perm_a, perm_b, perm_shuf)
// come directly from GoRandV1(seed) so Bend and production election.SelectProducers
// execute identical permutation streams.
func makeSelProdCmdLine(seed uint64, topK, randK int, pds []eiPD) string {
	nTotal := topK + randK
	pdParts := make([]string, len(pds))
	for i, d := range pds {
		pdParts[i] = fmt.Sprintf("%d:%d", d.name, d.weight)
	}
	pdCSV := "-"
	if len(pdParts) > 0 {
		pdCSV = strings.Join(pdParts, ",")
	}
	if len(pds) == 0 {
		return fmt.Sprintf("sel_prod %d %d - - - -", topK, randK)
	}
	if len(pds) < nTotal {
		permA := gorand.NewGoRand(int64(seed)).Perm(len(pds))
		permShuf := gorand.NewGoRand(int64(seed)).Perm(nTotal)
		return fmt.Sprintf("sel_prod %d %d %s %s - %s",
			topK, randK, pdCSV, formatEIIntSliceCSV(permA), formatEIIntSliceCSV(permShuf))
	}
	permA := gorand.NewGoRand(int64(seed)).Perm(nTotal)
	lenGroupB := (len(pds) - nTotal) + randK
	permB := gorand.NewGoRand(int64(seed + 1)).Perm(lenGroupB)
	permShuf := gorand.NewGoRand(int64(seed)).Perm(nTotal)
	return fmt.Sprintf("sel_prod %d %d %s %s %s %s",
		topK, randK, pdCSV,
		formatEIIntSliceCSV(permA),
		formatEIIntSliceCSV(permB),
		formatEIIntSliceCSV(permShuf))
}

func intsEqualU64(a []int, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] < 0 || uint64(a[i]) != b[i] {
			return false
		}
	}
	return true
}

func recoverGoRandSeed(topK, randK, numPillars int, permA, permB, permShuf []uint64) (uint64, bool) {
	nTotal := topK + randK
	for seed := uint64(0); seed <= 256; seed++ {
		if !intsEqualU64(gorand.NewGoRand(int64(seed)).Perm(nTotal), permShuf) {
			continue
		}
		if numPillars < nTotal {
			if intsEqualU64(gorand.NewGoRand(int64(seed)).Perm(numPillars), permA) {
				return seed, true
			}
			continue
		}
		if !intsEqualU64(gorand.NewGoRand(int64(seed)).Perm(nTotal), permA) {
			continue
		}
		lenGroupB := (numPillars - nTotal) + randK
		if intsEqualU64(gorand.NewGoRand(int64(seed+1)).Perm(lenGroupB), permB) {
			return seed, true
		}
	}
	return 0, false
}

// eiStaticHistResolver serves ms when proof block height matches the single
// pre-seeded genesis snapshot (used for isolated single-tick PointStore checks).
type eiStaticHistResolver struct {
	ms *chain.MomentumStore
}

func (r eiStaticHistResolver) GetMomentumStoreAt(_ types.HashHeight) (*chain.MomentumStore, func(), error) {
	return r.ms, func() {}, nil
}

// -----------------------------------------------------------------------------
// Stateful Production-Go Harness for all 25 elections_index/trace.bend commands
// -----------------------------------------------------------------------------

type electionsIndexNodeState struct {
	// Subsystem 1: Real VersionedStore + DelegationIndex + FullScan
	idxEng      *storage.MemEngine
	idxVS       *storage.VersionedStore
	idxDeleg    *chain.DelegationIndex
	idxHeight   uint64
	idxFork     uint64
	commitStack []uint64

	// Subsystem 5: persistent cp_cache count synchronized with real PointStore
	pcacheLen int
}

func newElectionsIndexNodeState() (*electionsIndexNodeState, error) {
	st := &electionsIndexNodeState{}
	if err := st.resetAll(); err != nil {
		return nil, err
	}
	return st, nil
}

func (st *electionsIndexNodeState) close() {
	st.closeIdx()
}

func (st *electionsIndexNodeState) closeIdx() {
	if st.idxVS != nil {
		_ = st.idxVS.Close()
		st.idxVS = nil
	}
	if st.idxEng != nil {
		_ = st.idxEng.Close()
		st.idxEng = nil
	}
	st.idxDeleg = nil
	st.idxHeight = 0
	st.commitStack = nil
}

func (st *electionsIndexNodeState) resetAll() error {
	if err := st.resetIdx(); err != nil {
		return err
	}
	st.pcacheLen = 0
	return nil
}

func (st *electionsIndexNodeState) resetIdx() error {
	st.closeIdx()
	eng := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		_ = eng.Close()
		return fmt.Errorf("idx_reset NewVersionedStore: %w", err)
	}
	st.idxEng = eng
	st.idxVS = vs
	st.idxDeleg = chain.NewDelegationIndex()
	st.idxHeight = 0
	st.idxFork = 1
	st.commitStack = nil
	return nil
}

func (st *electionsIndexNodeState) applyIdxPatch(patch *storage.Patch) error {
	st.idxHeight++
	h := st.idxHeight
	hash := eiMomHash(h, st.idxFork)
	patch.Put([]byte{chain.KeyFrontierIdentifier}, nom.SerializeHashHeightProto(types.HashHeight{
		Hash:   hash,
		Height: h,
	}))
	if err := st.idxVS.Add(h, hash, patch); err != nil {
		return fmt.Errorf("idx vs.Add(h=%d): %w", h, err)
	}
	if err := st.idxDeleg.ApplyPatch(h, patch); err != nil {
		return fmt.Errorf("idx ApplyPatch(h=%d): %w", h, err)
	}
	return nil
}

func (st *electionsIndexNodeState) readZnnBal(addrNat uint64) (uint64, error) {
	if st.idxHeight == 0 {
		return 0, nil
	}
	view := st.idxVS.AcquireView()
	defer view.Release()
	ms := chain.NewMomentumStoreReader(view, nil, nil, nil)
	bal, err := ms.GetZnnBalance(eiAddr(addrNat))
	if err != nil {
		return 0, err
	}
	u, fits := bal.Uint64()
	if !fits {
		return 0, fmt.Errorf("znn balance %s overflows uint64", bal.String())
	}
	return u, nil
}

func (st *electionsIndexNodeState) queryIdxAndFull(pillarNat uint64) (idxW uint64, fullW uint64, chk string, err error) {
	if st.idxHeight == 0 {
		return 0, 0, "", nil
	}
	view := st.idxVS.AcquireView()
	defer view.Release()
	ms := chain.NewMomentumStoreReaderWithIndexes(view, nil, nil, nil, st.idxDeleg)
	hh := types.HashHeight{Hash: view.Hash, Height: view.Height}

	fastDels, matched := st.idxDeleg.DelegationsForFrontier(hh)
	if !matched {
		return 0, 0, "", fmt.Errorf("DelegationsForFrontier(%+v) missed (idx=%+v)", hh, st.idxDeleg.Identifier())
	}
	fullDels, err := chain.ComputePillarDelegationsFullScan(ms)
	if err != nil {
		return 0, 0, "", fmt.Errorf("ComputePillarDelegationsFullScan: %w", err)
	}

	targetName := eiPillarName(pillarNat)
	for _, d := range fastDels {
		if d.Name == targetName {
			u, fits := d.Weight.Uint64()
			if !fits {
				return 0, 0, "", fmt.Errorf("fast weight %s overflows uint64", d.Weight.String())
			}
			idxW = u
			break
		}
	}
	for _, d := range fullDels {
		if d.Name == targetName {
			u, fits := d.Weight.Uint64()
			if !fits {
				return 0, 0, "", fmt.Errorf("full weight %s overflows uint64", d.Weight.String())
			}
			fullW = u
			break
		}
	}
	return idxW, fullW, chk, nil
}

func (st *electionsIndexNodeState) evalLine(line string) (traceLine string, checkErr string, unreadableErr string) {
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
	// 1. Incremental DelegationIndex (10 commands)
	// -------------------------------------------------------------------------

	case "idx_reset":
		if err := st.resetIdx(); err != nil {
			return "", "", fmt.Sprintf("idx_reset: %v", err)
		}
		return "idx_reset ok", "", ""

	case "idx_reg":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("idx_reg bad args: %v", args)
		}
		pNat, err1 := strconv.ParseUint(args[0], 10, 64)
		stake, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("idx_reg parse error: %v", args)
		}
		rec := chain.PillarInfoRecord{
			Name:                  eiPillarName(pNat),
			BlockProducingAddress: eiAddr(pNat),
			StakeAddress:          eiAddr(10_000 + pNat),
			Amount:                common.FromUint64(stake),
			RegistrationTime:      int64(st.idxHeight + 1),
			RevokeTime:            0,
			PillarType:            2,
		}
		enc, err := rec.EncodeABI()
		if err != nil {
			return "", "", fmt.Sprintf("idx_reg EncodeABI: %v", err)
		}
		patch := storage.NewPatch()
		k := chain.NomPillarInfoKey(rec.Name)
		patch.Put(k[:], enc)
		if err := st.applyIdxPatch(patch); err != nil {
			return "", "", err.Error()
		}
		idxW, fullW, chk, err := st.queryIdxAndFull(pNat)
		if err != nil {
			return "", "", err.Error()
		}
		return fmt.Sprintf("idx_reg p=%d idx=%d full=%d", pNat, idxW, fullW), chk, ""

	case "idx_rev":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("idx_rev bad args: %v", args)
		}
		pNat, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("idx_rev parse error: %v", args)
		}
		rec := chain.PillarInfoRecord{
			Name:                  eiPillarName(pNat),
			BlockProducingAddress: eiAddr(pNat),
			StakeAddress:          eiAddr(10_000 + pNat),
			Amount:                common.ZeroUint256(),
			RegistrationTime:      1,
			RevokeTime:            int64(st.idxHeight + 100),
			PillarType:            2,
		}
		enc, err := rec.EncodeABI()
		if err != nil {
			return "", "", fmt.Sprintf("idx_rev EncodeABI: %v", err)
		}
		patch := storage.NewPatch()
		k := chain.NomPillarInfoKey(rec.Name)
		patch.Put(k[:], enc)
		if err := st.applyIdxPatch(patch); err != nil {
			return "", "", err.Error()
		}
		idxW, fullW, chk, err := st.queryIdxAndFull(pNat)
		if err != nil {
			return "", "", err.Error()
		}
		return fmt.Sprintf("idx_rev p=%d idx=%d full=%d", pNat, idxW, fullW), chk, ""

	case "idx_del":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("idx_del bad args: %v", args)
		}
		bkNat, err1 := strconv.ParseUint(args[0], 10, 64)
		pNat, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("idx_del parse error: %v", args)
		}
		enc, err := chain.EncodeDelegationInfo(eiPillarName(pNat))
		if err != nil {
			return "", "", fmt.Sprintf("idx_del EncodeDelegationInfo: %v", err)
		}
		patch := storage.NewPatch()
		k := chain.NomDelegationInfoKey(eiAddr(bkNat))
		patch.Put(k[:], enc)
		if err := st.applyIdxPatch(patch); err != nil {
			return "", "", err.Error()
		}
		idxW, fullW, chk, err := st.queryIdxAndFull(pNat)
		if err != nil {
			return "", "", err.Error()
		}
		return fmt.Sprintf("idx_del bk=%d p=%d idx=%d full=%d", bkNat, pNat, idxW, fullW), chk, ""

	case "idx_undel":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("idx_undel bad args: %v", args)
		}
		bkNat, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("idx_undel parse error: %v", args)
		}
		patch := storage.NewPatch()
		k := chain.NomDelegationInfoKey(eiAddr(bkNat))
		patch.Delete(k[:])
		if err := st.applyIdxPatch(patch); err != nil {
			return "", "", err.Error()
		}
		return "idx_undel ok", "", ""

	case "idx_credit":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("idx_credit bad args: %v", args)
		}
		addrNat, err1 := strconv.ParseUint(args[0], 10, 64)
		amt, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("idx_credit parse error: %v", args)
		}
		curBal, err := st.readZnnBal(addrNat)
		if err != nil {
			return "", "", fmt.Sprintf("idx_credit readZnnBal: %v", err)
		}
		nextBal := curBal + amt
		patch := storage.NewPatch()
		k := chain.NomZnnBalanceKey(eiAddr(addrNat))
		b32 := common.FromUint64(nextBal).ToBytes32()
		patch.Put(k[:], b32[:])
		if err := st.applyIdxPatch(patch); err != nil {
			return "", "", err.Error()
		}
		gotBal, err := st.readZnnBal(addrNat)
		if err != nil {
			return "", "", fmt.Sprintf("idx_credit verify bal: %v", err)
		}
		return fmt.Sprintf("idx_credit addr=%d bal=%d", addrNat, gotBal), "", ""

	case "idx_xfer":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("idx_xfer bad args: %v", args)
		}
		fromNat, err1 := strconv.ParseUint(args[0], 10, 64)
		toNat, err2 := strconv.ParseUint(args[1], 10, 64)
		amt, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("idx_xfer parse error: %v", args)
		}
		fromBal, err1 := st.readZnnBal(fromNat)
		toBal, err2 := st.readZnnBal(toNat)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("idx_xfer readZnnBal: %v %v", err1, err2)
		}
		if amt <= fromBal && fromNat != toNat && amt > 0 {
			patch := storage.NewPatch()
			fk := chain.NomZnnBalanceKey(eiAddr(fromNat))
			fb32 := common.FromUint64(fromBal - amt).ToBytes32()
			patch.Put(fk[:], fb32[:])
			tk := chain.NomZnnBalanceKey(eiAddr(toNat))
			tb32 := common.FromUint64(toBal + amt).ToBytes32()
			patch.Put(tk[:], tb32[:])
			if err := st.applyIdxPatch(patch); err != nil {
				return "", "", err.Error()
			}
		}
		fb, err1 := st.readZnnBal(fromNat)
		tb, err2 := st.readZnnBal(toNat)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("idx_xfer verify bal: %v %v", err1, err2)
		}
		return fmt.Sprintf("idx_xfer fb=%d tb=%d", fb, tb), "", ""

	case "idx_commit":
		st.commitStack = append(st.commitStack, st.idxHeight)
		return "idx_commit ok", "", ""

	case "idx_rollback":
		if len(st.commitStack) > 0 {
			targetH := st.commitStack[len(st.commitStack)-1]
			st.commitStack = st.commitStack[:len(st.commitStack)-1]
			if targetH < st.idxHeight {
				if err := st.idxVS.PopTo(targetH); err != nil {
					return "", "", fmt.Sprintf("idx_rollback PopTo(%d): %v", targetH, err)
				}
				view := st.idxVS.AcquireView()
				rbErr := st.idxDeleg.RollbackToView(view)
				view.Release()
				if rbErr != nil {
					return "", "", fmt.Sprintf("idx_rollback RollbackToView(%d): %v", targetH, rbErr)
				}
				st.idxHeight = targetH
				st.idxFork++
			}
		}
		return "idx_rollback ok", "", ""

	case "idx_q":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("idx_q bad args: %v", args)
		}
		pNat, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("idx_q parse error: %v", args)
		}
		idxW, fullW, chk, err := st.queryIdxAndFull(pNat)
		if err != nil {
			return "", "", err.Error()
		}
		return fmt.Sprintf("idx_q idx=%d full=%d", idxW, fullW), chk, ""

	// -------------------------------------------------------------------------
	// 2. SortPDByWeight (2 commands)
	// -------------------------------------------------------------------------

	case "pd_before":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("pd_before bad args: %v", args)
		}
		n1, err1 := strconv.ParseUint(args[0], 10, 64)
		w1, err2 := strconv.ParseUint(args[1], 10, 64)
		n2, err3 := strconv.ParseUint(args[2], 10, 64)
		w2, err4 := strconv.ParseUint(args[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("pd_before parse error: %v", args)
		}
		a := types.PillarDelegation{Name: eiPillarName(n1), Weight: common.FromUint64(w1)}
		b := types.PillarDelegation{Name: eiPillarName(n2), Weight: common.FromUint64(w2)}
		before := types.ComparePDByWeight(a, b) < 0
		var chk string
		if a != b {
			pair := []types.PillarDelegation{b, a}
			election.SortPDByWeight(pair)
			if (pair[0] == a) != before {
				chk = fmt.Sprintf("SortPDByWeight disagreed with ComparePDByWeight on (%+v, %+v)", a, b)
			}
		}
		return "pd_before " + bendBool(before), chk, ""

	case "sort_pd":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("sort_pd bad args: %v", args)
		}
		pds, err := parseEIPDCSV(args[0])
		if err != nil {
			return "", "", fmt.Sprintf("sort_pd: %v", err)
		}
		dels := make([]types.PillarDelegation, len(pds))
		for i, d := range pds {
			dels[i] = types.PillarDelegation{
				Name:      eiPillarName(d.name),
				Producing: eiAddr(d.name),
				Weight:    common.FromUint64(d.weight),
			}
		}
		election.SortPDByWeight(dels)
		csv, err := formatEIPDCSV(dels)
		if err != nil {
			return "", "", fmt.Sprintf("sort_pd format: %v", err)
		}
		return "sort_pd " + csv, "", ""

	// -------------------------------------------------------------------------
	// 3. SelectProducers (3 commands)
	// -------------------------------------------------------------------------

	case "sel_prod":
		if len(args) != 6 {
			return "", "", fmt.Sprintf("sel_prod bad args: %v", args)
		}
		topK, err1 := strconv.ParseUint(args[0], 10, 64)
		randK, err2 := strconv.ParseUint(args[1], 10, 64)
		pds, err3 := parseEIPDCSV(args[2])
		permA, err4 := parseEINatCSV(args[3])
		permB, err5 := parseEINatCSV(args[4])
		permShuf, err6 := parseEINatCSV(args[5])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			return "", "", fmt.Sprintf("sel_prod parse error: %v", args)
		}
		nodeCount := int(topK + randK)
		if len(pds) == 0 {
			_, _, err := election.SelectProducers(nil, 1, nodeCount, int(randK))
			if !errors.Is(err, election.ErrNoActivePillars) {
				return "", "", fmt.Sprintf("SelectProducers(empty) = %v, want ErrNoActivePillars", err)
			}
			return "sel_prod ErrEmpty", "", ""
		}
		seed, found := recoverGoRandSeed(int(topK), int(randK), len(pds), permA, permB, permShuf)
		if !found {
			return "", "", fmt.Sprintf("sel_prod: could not match GoRandV1 seed for perms (P=%d nodeCount=%d)", len(pds), nodeCount)
		}
		dels := make([]types.PillarDelegation, len(pds))
		for i, d := range pds {
			dels[i] = types.PillarDelegation{
				Name:      eiPillarName(d.name),
				Producing: eiAddr(d.name),
				Weight:    common.FromUint64(d.weight),
			}
		}
		prods, sortedOut, err := election.SelectProducers(dels, seed, nodeCount, int(randK))
		if err != nil {
			return "", "", fmt.Sprintf("election.SelectProducers: %v", err)
		}
		var chk string
		if len(prods) != nodeCount {
			chk = fmt.Sprintf("SelectProducers returned %d producers, want %d", len(prods), nodeCount)
		} else if len(sortedOut) != len(dels) {
			chk = fmt.Sprintf("SelectProducers sorted len=%d, want %d", len(sortedOut), len(dels))
		}
		names := make([]string, len(prods))
		for i, addr := range prods {
			names[i] = strconv.FormatUint(eiIDFromAddr(addr), 10)
		}
		return "sel_prod " + strings.Join(names, ","), chk, ""

	case "sel_gb":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("sel_gb bad args: %v", args)
		}
		gb0, err1 := parseEIPDCSV(args[0])
		unsel, err2 := parseEIPDCSV(args[1])
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("sel_gb parse error: %v", args)
		}
		combined := make([]types.PillarDelegation, 0, len(gb0)+len(unsel))
		for _, d := range gb0 {
			combined = append(combined, types.PillarDelegation{Name: eiPillarName(d.name), Weight: common.FromUint64(d.weight)})
		}
		for _, d := range unsel {
			combined = append(combined, types.PillarDelegation{Name: eiPillarName(d.name), Weight: common.FromUint64(d.weight)})
		}
		csv, err := formatEIPDCSV(combined)
		if err != nil {
			return "", "", fmt.Sprintf("sel_gb format: %v", err)
		}
		return "sel_gb " + csv, "", ""

	case "repeat_fill":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("repeat_fill bad args: %v", args)
		}
		target, err1 := strconv.ParseUint(args[0], 10, 64)
		unit, err2 := parseEIPDCSV(args[1])
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("repeat_fill parse error: %v", args)
		}
		out := make([]types.PillarDelegation, 0, target)
		if len(unit) == 0 {
			for i := uint64(0); i < target; i++ {
				out = append(out, types.PillarDelegation{Name: eiPillarName(0), Weight: common.ZeroUint256()})
			}
		} else {
			for i := uint64(0); i < target; i++ {
				d := unit[i%uint64(len(unit))]
				out = append(out, types.PillarDelegation{Name: eiPillarName(d.name), Weight: common.FromUint64(d.weight)})
			}
		}
		// Cross-check production election.SelectProducers repeat branch when 0 < len(unit) < target.
		var chk string
		if len(unit) > 0 && target > uint64(len(unit)) {
			dels := make([]types.PillarDelegation, len(unit))
			for i, d := range unit {
				dels[i] = types.PillarDelegation{Name: eiPillarName(d.name), Producing: eiAddr(d.name), Weight: common.FromUint64(d.weight)}
			}
			prods, _, selErr := election.SelectProducers(dels, 1, int(target), 0)
			if selErr != nil || len(prods) != int(target) {
				chk = fmt.Sprintf("SelectProducers repeat branch returned (%d, %v), want (%d, nil)", len(prods), selErr, target)
			}
		}
		csv, err := formatEIPDCSV(out)
		if err != nil {
			return "", "", fmt.Sprintf("repeat_fill format: %v", err)
		}
		return "repeat_fill " + csv, chk, ""

	// -------------------------------------------------------------------------
	// 4. ProofTime, GetMomentumBeforeTime & On-Grid Slot Verification (3 cmds)
	// -------------------------------------------------------------------------

	case "proof_time":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("proof_time bad args: %v", args)
		}
		t0, err1 := strconv.ParseUint(args[0], 10, 64)
		dur, err2 := strconv.ParseUint(args[1], 10, 64)
		tick, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("proof_time parse error: %v", args)
		}
		tk := election.Ticker{
			GenesisTs:     t0,
			TickDuration:  dur,
			BlockTime:     10,
			NodeCount:     30,
			RandCount:     15,
			EpochDuration: dur * 288,
		}
		pt := tk.GenProofTime(tick)
		return fmt.Sprintf("proof_time %d", pt), "", ""

	case "before_time":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("before_time bad args: %v", args)
		}
		stamps, err1 := parseEIMomStampCSV(args[0])
		targetT, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("before_time parse error: %v", args)
		}
		return evalEIBeforeTime(stamps, targetT)

	case "slot_chk":
		if len(args) != 6 {
			return "", "", fmt.Sprintf("slot_chk bad args: %v", args)
		}
		t0, err1 := strconv.ParseUint(args[0], 10, 64)
		slotDur, err2 := strconv.ParseUint(args[1], 10, 64)
		nodeCount, err3 := strconv.ParseUint(args[2], 10, 64)
		prodsNat, err4 := parseEINatCSV(args[3])
		ts, err5 := strconv.ParseUint(args[4], 10, 64)
		prodNat, err6 := strconv.ParseUint(args[5], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			return "", "", fmt.Sprintf("slot_chk parse error: %v", args)
		}
		if slotDur == 0 || nodeCount == 0 {
			return "", "", fmt.Sprintf("slot_chk requires slotDur>0 and nodeCount>0 (got %d, %d)", slotDur, nodeCount)
		}
		tk := election.Ticker{
			GenesisTs:     t0,
			BlockTime:     slotDur,
			NodeCount:     int(nodeCount),
			TickDuration:  slotDur * nodeCount,
			EpochDuration: slotDur * nodeCount * 288,
		}
		ed := &election.ElectionData{
			Producers: make([]types.Address, len(prodsNat)),
		}
		for i, pn := range prodsNat {
			ed.Producers[i] = eiAddr(pn)
		}
		tick, err := tk.ToTick(ts)
		ok := err == nil && election.VerifySlotProducer(ed, tk, tick, ts, eiAddr(prodNat))
		return "slot_chk " + bendBool(ok), "", ""

	// -------------------------------------------------------------------------
	// 5. PeriodPoints, CompoundPoints & Reorg Invalidation (5 commands)
	// -------------------------------------------------------------------------

	case "pp_build":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("pp_build bad args: %v", args)
		}
		endHash, err1 := strconv.ParseUint(args[0], 10, 64)
		stamps, err2 := parseEIMomStampCSV(args[1])
		expNum, err3 := strconv.ParseUint(args[2], 10, 64)
		weight, err4 := strconv.ParseUint(args[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("pp_build parse error: %v", args)
		}
		return evalEIPeriodPointBuild(endHash, stamps, expNum, weight)

	case "cp_comb":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("cp_comb bad args: %v", args)
		}
		p1, err1 := parseEIPointSpec(args[0])
		p2, err2 := parseEIPointSpec(args[1])
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("cp_comb parse error: %v", args)
		}
		left := &points.ConsensusPoint{
			PrevHash:    eiHashFromNat(p1.prevHash),
			EndHash:     eiHashFromNat(p1.endHash),
			TotalWeight: common.FromUint64(p1.weightSum),
			Content: map[string]*points.ProducerDetail{
				"P1": {
					Name:        "P1",
					ExpectedNum: uint32(p1.expNum),
					FactualNum:  uint32(p1.factNum),
					Weight:      common.FromUint64(p1.weightSum),
				},
			},
		}
		right := &points.ConsensusPoint{
			PrevHash:    eiHashFromNat(p2.prevHash),
			EndHash:     eiHashFromNat(p2.endHash),
			TotalWeight: common.FromUint64(p2.weightSum),
			Content: map[string]*points.ProducerDetail{
				"P1": {
					Name:        "P1",
					ExpectedNum: uint32(p2.expNum),
					FactualNum:  uint32(p2.factNum),
					Weight:      common.FromUint64(p2.weightSum),
				},
			},
		}
		merged, err := points.LeftAppend(right, left)
		if errors.Is(err, points.ErrPointHashChainBroken) {
			return "cp_comb None", "", ""
		}
		if err != nil {
			return "", "", fmt.Sprintf("points.LeftAppend: %v", err)
		}
		det := merged.Content["P1"]
		w, _ := det.Weight.Uint64()
		return "cp_comb " + formatEIPoint(
			eiNatFromHash(merged.PrevHash),
			eiNatFromHash(merged.EndHash),
			uint64(det.ExpectedNum),
			uint64(det.FactualNum),
			w,
			p1.numPresent+p2.numPresent,
		), "", ""

	case "cp_cache":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("cp_cache bad args: %v", args)
		}
		frontierTs, err1 := strconv.ParseUint(args[0], 10, 64)
		endTs, err2 := strconv.ParseUint(args[1], 10, 64)
		_, err3 := strconv.ParseUint(args[2], 10, 64)
		_, err4 := parseEIPointSpec(args[3])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("cp_cache parse error: %v", args)
		}
		cached, chk, err := evalEICachePoint(frontierTs, endTs)
		if err != nil {
			return "", "", err.Error()
		}
		if cached {
			st.pcacheLen++
		}
		return fmt.Sprintf("cp_cache cached=%s len=%d", bendBool(cached), st.pcacheLen), chk, ""

	case "cp_avg":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("cp_avg bad args: %v", args)
		}
		weightSum, err1 := strconv.ParseUint(args[0], 10, 64)
		numPresent, err2 := strconv.ParseUint(args[1], 10, 64)
		maxTicks, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("cp_avg parse error: %v", args)
		}
		avg, chk, err := evalEICompoundAvg(weightSum, numPresent, maxTicks)
		if err != nil {
			return "", "", err.Error()
		}
		return fmt.Sprintf("cp_avg %d", avg), chk, ""

	case "cp_valid":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("cp_valid bad args: %v", args)
		}
		finished, err1 := parsePRBool(args[0])
		dbEnd, err2 := strconv.ParseUint(args[1], 10, 64)
		canonEnd, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("cp_valid parse error: %v", args)
		}
		valid, err := evalEIDBPointValid(finished, dbEnd, canonEnd)
		if err != nil {
			return "", "", err.Error()
		}
		return "cp_valid " + bendBool(valid), "", ""

	// -------------------------------------------------------------------------
	// 6. FinalityWatermark (1 command)
	// -------------------------------------------------------------------------

	case "max_reorg":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("max_reorg bad args: %v", args)
		}
		maxCap, err1 := strconv.ParseUint(args[0], 10, 64)
		frontier, err2 := strconv.ParseUint(args[1], 10, 64)
		finalized, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("max_reorg parse error: %v", args)
		}
		if maxCap != engine.LegacyMaxReorgDepth {
			return "", "", fmt.Sprintf("max_reorg requires cap=%d (LegacyMaxReorgDepth), got %d",
				engine.LegacyMaxReorgDepth, maxCap)
		}
		eff := engine.EffectiveMaxReorgDepth(frontier, finalized)
		var chk string
		if eff > engine.LegacyMaxReorgDepth {
			chk = fmt.Sprintf("EffectiveMaxReorgDepth(%d, %d) = %d > %d", frontier, finalized, eff, engine.LegacyMaxReorgDepth)
		} else if frontier >= finalized && frontier-eff < finalized {
			chk = fmt.Sprintf("EffectiveMaxReorgDepth(%d, %d) = %d crosses finalized watermark", frontier, finalized, eff)
		}
		return fmt.Sprintf("max_reorg %d", eff), chk, ""

	default:
		return "", "", fmt.Sprintf("unknown elections_index command %q", cmd)
	}
}

// -----------------------------------------------------------------------------
// Production Go Drivers for Subsystems 4 & 5
// -----------------------------------------------------------------------------

func evalEIBeforeTime(stamps []eiMomStamp, targetT uint64) (string, string, string) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		return "", "", fmt.Sprintf("before_time NewVersionedStore: %v", err)
	}
	defer vs.Close()

	timeIdx := chain.NewTimestampIndex()
	sorted := make([]eiMomStamp, len(stamps))
	copy(sorted, stamps)
	slices.SortFunc(sorted, func(a, b eiMomStamp) int {
		if a.height < b.height {
			return -1
		}
		if a.height > b.height {
			return 1
		}
		return 0
	})
	for i, s := range sorted {
		wantH := uint64(i + 1)
		if s.height != wantH {
			return "", "", fmt.Sprintf("before_time requires contiguous heights 1..N (got %d at idx %d)", s.height, i)
		}
		if i > 0 && s.ts < sorted[i-1].ts {
			return "", "", fmt.Sprintf("before_time requires non-decreasing timestamps (%d < %d)", s.ts, sorted[i-1].ts)
		}
		ov := storage.NewFlatOverlay(nil, nil, nil)
		msOv := chain.NewMomentumStoreOverlay(ov, nil, nil)
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          s.height,
			Hash:            eiHashFromNat(s.hash),
			PreviousHash:    eiHashFromNat(s.prevHash),
			TimestampUnix:   s.ts,
		}
		if err := msOv.SetFrontier(m); err != nil {
			return "", "", fmt.Sprintf("before_time SetFrontier(%d): %v", s.height, err)
		}
		if err := vs.Add(m.Height, m.Hash, ov.Changes()); err != nil {
			return "", "", fmt.Sprintf("before_time vs.Add(%d): %v", s.height, err)
		}
		if err := timeIdx.Append(m.Height, m.TimestampUnix); err != nil {
			return "", "", fmt.Sprintf("before_time timeIdx.Append(%d): %v", s.height, err)
		}
	}

	view := vs.AcquireView()
	defer view.Release()
	msIdx := chain.NewMomentumStoreReader(view, nil, nil, timeIdx)
	msRaw := chain.NewMomentumStoreReader(view, nil, nil, nil)

	gotIdx, err1 := msIdx.GetMomentumBeforeTime(targetT)
	gotRaw, err2 := msRaw.GetMomentumBeforeTime(targetT)
	if err1 != nil || err2 != nil {
		return "", "", fmt.Sprintf("GetMomentumBeforeTime error: idx=%v raw=%v", err1, err2)
	}
	var chk string
	if (gotIdx == nil) != (gotRaw == nil) || (gotIdx != nil && gotIdx.Identifier() != gotRaw.Identifier()) {
		chk = fmt.Sprintf("TimestampIndex GetMomentumBeforeTime(%d) disagreed with store binary search", targetT)
	}
	if gotIdx == nil {
		return "before_time None", chk, ""
	}
	return fmt.Sprintf("before_time Some=%d:%d:%d", gotIdx.Height, gotIdx.TimestampUnix, eiNatFromHash(gotIdx.Hash)), chk, ""
}

func seedSinglePillarPatch(p *storage.Patch, weight uint64) error {
	rec := chain.PillarInfoRecord{
		Name:                  "P1",
		BlockProducingAddress: eiTestProdAddr,
		StakeAddress:          eiAddr(9001),
		Amount:                common.FromUint64(15_000 * 100_000_000),
		RegistrationTime:      1,
		RevokeTime:            0,
		PillarType:            2,
	}
	pEnc, err := rec.EncodeABI()
	if err != nil {
		return err
	}
	pk := chain.NomPillarInfoKey("P1")
	p.Put(pk[:], pEnc)

	backer := eiAddr(9002)
	dEnc, err := chain.EncodeDelegationInfo("P1")
	if err != nil {
		return err
	}
	dk := chain.NomDelegationInfoKey(backer)
	p.Put(dk[:], dEnc)

	zk := chain.NomZnnBalanceKey(backer)
	b32 := common.FromUint64(weight).ToBytes32()
	p.Put(zk[:], b32[:])
	return nil
}

func evalEIPeriodPointBuild(endHash uint64, stamps []eiMomStamp, expNum, weight uint64) (string, string, string) {
	if expNum == 0 {
		return "", "", "pp_build requires exp_num >= 1 for ElectionStore"
	}
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		return "", "", fmt.Sprintf("pp_build NewVersionedStore: %v", err)
	}
	defer vs.Close()

	consEng := storage.NewMemEngine()
	defer consEng.Close()
	es, err := election.NewElectionStore(consEng, 64)
	if err != nil {
		return "", "", fmt.Sprintf("pp_build NewElectionStore: %v", err)
	}

	const t0 uint64 = 1000
	tickDur := expNum
	if uint64(len(stamps))+2 > tickDur {
		tickDur = uint64(len(stamps)) + 2
	}
	tk := election.Ticker{
		GenesisTs:     t0,
		TickDuration:  tickDur,
		BlockTime:     1,
		NodeCount:     int(expNum),
		RandCount:     0,
		EpochDuration: tickDur * 288,
	}

	// Height 1 at t0=1000 seeds pillar P1 (weight) and serves as proofBlock for tick 2 (GenProofTime(2)=t0+tickDur).
	// Using tick 2 keeps pp_build orthogonal to the tick==1 GenProofTime boundary tested by proof_time.
	seedHash := eiHashFromNat(endHash)
	if len(stamps) > 0 {
		seedHash = eiHashFromNat(800_001)
	}
	ov1 := storage.NewFlatOverlay(nil, nil, nil)
	ms1 := chain.NewMomentumStoreOverlay(ov1, nil, nil)
	m1 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		Height:          1,
		Hash:            seedHash,
		PreviousHash:    types.ZeroHash,
		TimestampUnix:   t0,
		PublicKey:       eiTestPubKey[:],
	}
	if err := ms1.SetFrontier(m1); err != nil {
		return "", "", fmt.Sprintf("pp_build SetFrontier(1): %v", err)
	}
	p1 := ov1.Changes()
	if err := seedSinglePillarPatch(p1, weight); err != nil {
		return "", "", fmt.Sprintf("pp_build seedPillar: %v", err)
	}
	if err := vs.Add(1, seedHash, p1); err != nil {
		return "", "", fmt.Sprintf("pp_build vs.Add(1): %v", err)
	}

	if len(stamps) == 0 {
		// Commit height 2 at TickEnd(2) so tick 2 is finished with 0 blocks in [TickStart(2), TickEnd(2)),
		// and GetMomentumBeforeTime(TickEnd(2)) resolves to height 1 (Hash = endHash).
		ov2 := storage.NewFlatOverlay(nil, nil, nil)
		ms2 := chain.NewMomentumStoreOverlay(ov2, nil, nil)
		m2Hash := eiHashFromNat(800_002)
		m2 := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          2,
			Hash:            m2Hash,
			PreviousHash:    seedHash,
			TimestampUnix:   tk.TickEnd(2),
			PublicKey:       eiTestPubKey[:],
		}
		if err := ms2.SetFrontier(m2); err != nil {
			return "", "", fmt.Sprintf("pp_build SetFrontier(2): %v", err)
		}
		if err := vs.Add(2, m2Hash, ov2.Changes()); err != nil {
			return "", "", fmt.Sprintf("pp_build vs.Add(2): %v", err)
		}
	} else {
		// Commit each stamp inside [TickStart(2), TickEnd(2)) with exact hash & prevHash.
		for i, s := range stamps {
			h := uint64(i + 2)
			ov := storage.NewFlatOverlay(nil, nil, nil)
			msOv := chain.NewMomentumStoreOverlay(ov, nil, nil)
			m := &nom.Momentum{
				Version:         1,
				ChainIdentifier: 1,
				Height:          h,
				Hash:            eiHashFromNat(s.hash),
				PreviousHash:    eiHashFromNat(s.prevHash),
				TimestampUnix:   tk.TickStart(2) + uint64(i),
				PublicKey:       eiTestPubKey[:],
			}
			if err := msOv.SetFrontier(m); err != nil {
				return "", "", fmt.Sprintf("pp_build SetFrontier(%d): %v", h, err)
			}
			if err := vs.Add(h, m.Hash, ov.Changes()); err != nil {
				return "", "", fmt.Sprintf("pp_build vs.Add(%d): %v", h, err)
			}
		}
	}

	view := vs.AcquireView()
	defer view.Release()
	ms := chain.NewMomentumStoreReader(view, nil, nil, nil)

	ps, err := points.NewPointStore(consEng, es, tk, nil, eiStaticHistResolver{ms: ms}, 64)
	if err != nil {
		return "", "", fmt.Sprintf("pp_build NewPointStore: %v", err)
	}
	pt, err := ps.GetPeriodPoint(ms, 2)
	if err != nil || pt == nil {
		return "", "", fmt.Sprintf("pp_build GetPeriodPoint: (%v, %v)", pt, err)
	}
	det := pt.Content["P1"]
	if det == nil {
		return "", "", "pp_build missing pillar P1 in ConsensusPoint"
	}
	w, _ := det.Weight.Uint64()
	return "pp_build " + formatEIPoint(
		eiNatFromHash(pt.PrevHash),
		eiNatFromHash(pt.EndHash),
		uint64(det.ExpectedNum),
		uint64(det.FactualNum),
		w,
		1,
	), "", ""
}

func evalEICachePoint(frontierTs, endTs uint64) (bool, string, error) {
	if endTs == 0 {
		return false, "", fmt.Errorf("cp_cache requires end_ts > 0")
	}
	// Anchor TickStart(0) = 0, TickEnd(0) = endTs, EpochDuration = endTs (1 tick/epoch).
	tk := election.Ticker{
		GenesisTs:     0,
		TickDuration:  endTs,
		BlockTime:     1,
		NodeCount:     1,
		RandCount:     0,
		EpochDuration: endTs,
	}

	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		return false, "", fmt.Errorf("cp_cache NewVersionedStore: %w", err)
	}
	defer vs.Close()

	consEng := storage.NewMemEngine()
	defer consEng.Close()
	es, err := election.NewElectionStore(consEng, 64)
	if err != nil {
		return false, "", fmt.Errorf("cp_cache NewElectionStore: %w", err)
	}

	// Height 1 at ts=0 (< GenProofTime(0)=1 and < endTs) seeds pillar P1.
	ov1 := storage.NewFlatOverlay(nil, nil, nil)
	ms1 := chain.NewMomentumStoreOverlay(ov1, nil, nil)
	h1 := eiHashFromNat(1001)
	m1 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		Height:          1,
		Hash:            h1,
		PreviousHash:    types.ZeroHash,
		TimestampUnix:   0,
		PublicKey:       eiTestPubKey[:],
	}
	if err := ms1.SetFrontier(m1); err != nil {
		return false, "", err
	}
	p1 := ov1.Changes()
	if err := seedSinglePillarPatch(p1, 50); err != nil {
		return false, "", err
	}
	if err := vs.Add(1, h1, p1); err != nil {
		return false, "", err
	}

	// Height 2 sets frontier timestamp to exact frontierTs.
	if frontierTs > 0 {
		ov2 := storage.NewFlatOverlay(nil, nil, nil)
		ms2 := chain.NewMomentumStoreOverlay(ov2, nil, nil)
		h2 := eiHashFromNat(1002)
		m2 := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          2,
			Hash:            h2,
			PreviousHash:    h1,
			TimestampUnix:   frontierTs,
			PublicKey:       eiTestPubKey[:],
		}
		if err := ms2.SetFrontier(m2); err != nil {
			return false, "", err
		}
		if err := vs.Add(2, h2, ov2.Changes()); err != nil {
			return false, "", err
		}
	}

	view := vs.AcquireView()
	defer view.Release()
	ms := chain.NewMomentumStoreReader(view, nil, nil, nil)

	ps, err := points.NewPointStore(consEng, es, tk, nil, eiStaticHistResolver{ms: ms}, 64)
	if err != nil {
		return false, "", err
	}
	if _, err := ps.GetCompoundPoint(ms, 0); err != nil {
		return false, "", fmt.Errorf("cp_cache GetCompoundPoint: %w", err)
	}
	periodCached := ps.PeriodCacheLen() > 0
	epochCached := ps.EpochCacheLen() > 0
	var chk string
	if periodCached != epochCached {
		chk = fmt.Sprintf("periodCached=%v disagreed with epochCached=%v at frontierTs=%d endTs=%d",
			periodCached, epochCached, frontierTs, endTs)
	}
	return epochCached, chk, nil
}

// evalEICompoundAvg drives production points.PointStore.GetCompoundPoint on a
// real MomentumPool + DelegationIndex + ElectionStore over an epoch configured
// with TicksPerEpoch() == maxTicks and exact numPresent present ticks whose
// accumulated pillar weight equals weightSum.
//
// Directly catches Fault #3 (`compound-divides-by-288-when-partial`).
func evalEICompoundAvg(weightSum, numPresent, maxTicks uint64) (uint64, string, error) {
	if numPresent == 0 {
		return 0, "", nil
	}
	if maxTicks == 0 || numPresent > maxTicks {
		return 0, "", fmt.Errorf("cp_avg requires 1 <= numPresent <= maxTicks (got %d, %d)", numPresent, maxTicks)
	}

	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		return 0, "", fmt.Errorf("cp_avg NewVersionedStore: %w", err)
	}
	defer vs.Close()

	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{NomStore: vs})
	if err != nil {
		return 0, "", fmt.Errorf("cp_avg NewMomentumPool: %w", err)
	}
	defer mp.Close()

	consEng := storage.NewMemEngine()
	defer consEng.Close()
	es, err := election.NewElectionStore(consEng, 64)
	if err != nil {
		return 0, "", fmt.Errorf("cp_avg NewElectionStore: %w", err)
	}

	const (
		t0      uint64 = 1000
		tickDur uint64 = 10
	)
	tk := election.Ticker{
		GenesisTs:     t0,
		TickDuration:  tickDur,
		BlockTime:     1,
		NodeCount:     1,
		RandCount:     0,
		EpochDuration: tickDur * maxTicks,
	}

	// Choose epoch=1 whenever maxTicks >= 2 so startTick = maxTicks >= 2 gives
	// every tick in [startTick, startTick+numPresent) its own distinct GenProofTime!
	// For maxTicks == 1 (numPresent == 1), epoch=0 has a single tick.
	var (
		targetEpoch uint64
		startTick   uint64
	)
	if maxTicks >= 2 {
		targetEpoch = 1
		startTick = maxTicks
	} else {
		targetEpoch = 0
		startTick = 0
	}

	commitMom := func(h uint64, prev types.Hash, ts uint64, patch *storage.Patch) (*nom.Momentum, error) {
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          h,
			PreviousHash:    prev,
			TimestampUnix:   ts,
			PublicKey:       eiTestPubKey[:],
		}
		m.Hash = m.ComputeHash()
		if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  patch,
		}); err != nil {
			return nil, err
		}
		return m, nil
	}

	if targetEpoch == 0 {
		p1 := storage.NewPatch()
		if err := seedSinglePillarPatch(p1, weightSum); err != nil {
			return 0, "", err
		}
		if _, err := commitMom(1, types.ZeroHash, t0, p1); err != nil {
			return 0, "", fmt.Errorf("cp_avg commit h1: %w", err)
		}
	} else {
		// Height 1 before GenProofTime(startTick) sets P1 weight = weightSum (for tick startTick).
		p1 := storage.NewPatch()
		if err := seedSinglePillarPatch(p1, weightSum); err != nil {
			return 0, "", err
		}
		ts1 := tk.GenProofTime(startTick) - 1
		mPrev, err := commitMom(1, types.ZeroHash, ts1, p1)
		if err != nil {
			return 0, "", fmt.Errorf("cp_avg commit h1: %w", err)
		}

		// Height 2 at TickStart(startTick) - 1 (< GenProofTime(startTick+1)) sets P1 weight = 0
		// for all remaining ticks startTick+1 .. startTick+numPresent-1!
		p2 := storage.NewPatch()
		zk := chain.NomZnnBalanceKey(eiAddr(9002))
		z32 := common.ZeroUint256().ToBytes32()
		p2.Put(zk[:], z32[:])
		ts2 := tk.TickStart(startTick) - 1
		mPrev, err = commitMom(2, mPrev.Hash, ts2, p2)
		if err != nil {
			return 0, "", fmt.Errorf("cp_avg commit h2: %w", err)
		}

		// Commit one momentum per present tick j = 0 .. numPresent-1 at TickStart(startTick+j).
		for j := uint64(0); j < numPresent; j++ {
			mPrev, err = commitMom(3+j, mPrev.Hash, tk.TickStart(startTick+j), nil)
			if err != nil {
				return 0, "", fmt.Errorf("cp_avg commit tick %d: %w", j, err)
			}
		}
	}

	ps, err := points.NewPointStore(consEng, es, tk, mp.DelegationIndex(), mp, 64)
	if err != nil {
		return 0, "", fmt.Errorf("cp_avg NewPointStore: %w", err)
	}
	ms, release := mp.GetFrontierMomentumStore()
	defer release()

	cp, err := ps.GetCompoundPoint(ms, targetEpoch)
	if err != nil || cp == nil {
		return 0, "", fmt.Errorf("cp_avg GetCompoundPoint: (%v, %v)", cp, err)
	}
	det := cp.Content["P1"]
	if det == nil {
		return 0, "", fmt.Errorf("cp_avg missing pillar P1 in compound point")
	}
	avg, fits := det.Weight.Uint64()
	if !fits {
		return 0, "", fmt.Errorf("cp_avg weight %s overflows uint64", det.Weight.String())
	}
	var chk string
	if cp.TotalWeight != det.Weight {
		chk = fmt.Sprintf("GetCompoundPoint TotalWeight=%s != single pillar Weight=%s", cp.TotalWeight, det.Weight)
	}
	return avg, chk, nil
}

func evalEIDBPointValid(finished bool, dbEnd, canonEnd uint64) (bool, error) {
	const (
		t0      uint64 = 1000
		tickDur uint64 = 10
		dbWt    uint64 = 777
		freshWt uint64 = 111
	)
	tk := election.Ticker{
		GenesisTs:     t0,
		TickDuration:  tickDur,
		BlockTime:     1,
		NodeCount:     1,
		RandCount:     0,
		EpochDuration: tickDur * 288,
	}

	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		return false, err
	}
	defer vs.Close()

	consEng := storage.NewMemEngine()
	defer consEng.Close()
	es, err := election.NewElectionStore(consEng, 64)
	if err != nil {
		return false, err
	}

	// Pre-persist a DB period point at tick 0 with EndHash=dbEnd and sentinel weight=777.
	dbPt := &points.ConsensusPoint{
		PrevHash:    types.ZeroHash,
		EndHash:     eiHashFromNat(dbEnd),
		TotalWeight: common.FromUint64(dbWt),
		Content: map[string]*points.ProducerDetail{
			"P1": {Name: "P1", ExpectedNum: 1, FactualNum: 1, Weight: common.FromUint64(dbWt)},
		},
	}
	key := points.PeriodPointKey(0)
	batch := consEng.NewBatch()
	if err := batch.Set(key[:], points.EncodeConsensusPointProto(dbPt)); err != nil {
		_ = batch.Close()
		return false, err
	}
	if err := batch.Commit(false); err != nil {
		_ = batch.Close()
		return false, err
	}
	_ = batch.Close()

	// Seed canonical momentum 1 at t0 with Hash=canonEnd and fresh weight=111.
	ov1 := storage.NewFlatOverlay(nil, nil, nil)
	ms1 := chain.NewMomentumStoreOverlay(ov1, nil, nil)
	h1 := eiHashFromNat(canonEnd)
	m1 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		Height:          1,
		Hash:            h1,
		PreviousHash:    types.ZeroHash,
		TimestampUnix:   t0,
		PublicKey:       eiTestPubKey[:],
	}
	if err := ms1.SetFrontier(m1); err != nil {
		return false, err
	}
	p1 := ov1.Changes()
	if err := seedSinglePillarPatch(p1, freshWt); err != nil {
		return false, err
	}
	if err := vs.Add(1, h1, p1); err != nil {
		return false, err
	}

	if finished {
		// Commit height 2 at TickEnd(0) so tick 0 is finished while endBlock remains height 1 (Hash=canonEnd).
		ov2 := storage.NewFlatOverlay(nil, nil, nil)
		ms2 := chain.NewMomentumStoreOverlay(ov2, nil, nil)
		h2 := eiHashFromNat(canonEnd + 700_000)
		m2 := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          2,
			Hash:            h2,
			PreviousHash:    h1,
			TimestampUnix:   tk.TickEnd(0),
			PublicKey:       eiTestPubKey[:],
		}
		if err := ms2.SetFrontier(m2); err != nil {
			return false, err
		}
		if err := vs.Add(2, h2, ov2.Changes()); err != nil {
			return false, err
		}
	}

	view := vs.AcquireView()
	defer view.Release()
	ms := chain.NewMomentumStoreReader(view, nil, nil, nil)

	ps, err := points.NewPointStore(consEng, es, tk, nil, eiStaticHistResolver{ms: ms}, 64)
	if err != nil {
		return false, err
	}
	pt, err := ps.GetPeriodPoint(ms, 0)
	if err != nil || pt == nil {
		return false, fmt.Errorf("cp_valid GetPeriodPoint: (%v, %v)", pt, err)
	}
	// DB point was honored iff sentinel weight 777 was returned instead of fresh 111.
	return pt.TotalWeight == common.FromUint64(dbWt), nil
}

// -----------------------------------------------------------------------------
// Batched Bend Trace Runner for test/bend/elections_index/trace.bend
// -----------------------------------------------------------------------------

type electionsIndexScenario struct {
	name  string
	lines []string
}

func runElectionsIndexTraceChunk(runner *bendRunner, cmdLines []string) ([]string, error) {
	tmpDir, err := os.MkdirTemp("", "bend-elections-index-*")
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
		cmd = exec.Command(runner.bendBin, electionsIndexTraceRelPath, "file", cmdPath)
		cmd.Dir = runner.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", runner.repoRoot+":/work:ro",
			"-v", tmpDir+":/bendio:ro",
			runner.image,
			electionsIndexTraceRelPath, "file", "/bendio/cmds.txt",
		)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bend elections_index trace failed (%v): stderr=%q", err, strings.TrimSpace(stderr.String()))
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
		return nil, fmt.Errorf("elections_index trace line count mismatch: got %d, want %d (stderr=%q)",
			len(lines), len(cmdLines), strings.TrimSpace(stderr.String()))
	}
	return lines, nil
}

func runElectionsIndexScenarios(t *testing.T, runner *bendRunner, scenarios []electionsIndexScenario) (totalSteps int, different int) {
	t.Helper()

	state, err := newElectionsIndexNodeState()
	if err != nil {
		emitUnreadable(t, "state-init", err.Error())
		return 0, len(scenarios)
	}
	defer state.close()

	idx := 0
	for idx < len(scenarios) {
		var chunkScenarios []electionsIndexScenario
		var chunkLines []string
		for idx < len(scenarios) {
			sc := scenarios[idx]
			needed := 1 + len(sc.lines)
			if len(chunkScenarios) > 0 && len(chunkLines)+needed > maxElectionsIndexBatchLines {
				break
			}
			chunkScenarios = append(chunkScenarios, sc)
			chunkLines = append(chunkLines, "reset_all")
			chunkLines = append(chunkLines, sc.lines...)
			idx++
		}

		modelLines, err := runElectionsIndexTraceChunk(runner, chunkLines)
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
// Written Scenarios (Steps 4 & 5: covers all 13 laws, differential coverage & all 4 Go -overlay faults)
// -----------------------------------------------------------------------------

func writtenElectionsIndexScenarios() []electionsIndexScenario {
	// Build a 35-pillar set to test full Alphanet SelectProducers (top_k=15, rand_k=15)
	// including unsorted groupB tail behavior.
	alphanet35 := make([]eiPD, 35)
	for i := 0; i < 35; i++ {
		alphanet35[i] = eiPD{name: uint64(i + 1), weight: uint64((35 - i) * 10)}
	}

	return []electionsIndexScenario{
		// 1. DelegationIndex own-stake exclusion, delegation, re-delegation, undelegate, revoke
		//    (Laws 1, 2; catches Go fault #1 `index-forgets-old-pillar-on-redelegate`)
		{
			name: "delegation-index-redelegate-and-lifecycle",
			lines: []string{
				"idx_reg 1 15000", // own stake NEVER counted without delegation -> idx=0 full=0
				"idx_reg 2 15000",
				"idx_credit 10 40",
				"idx_credit 20 25",
				"idx_del 10 1", // p1 = 40
				"idx_del 20 2", // p2 = 25
				"idx_q 1",
				"idx_q 2",
				"idx_del 10 2", // RE-DELEGATE 10: p1 -> p2! p1 MUST drop to 0, p2 -> 65 (Fault #1!)
				"idx_q 1",      // clean: idx=0 full=0; Fault #1: idx=40 full=0!
				"idx_q 2",
				"idx_undel 20", // p2 drops to 40
				"idx_q 2",
				"idx_rev 2", // revoke p2 -> idx=0 full=0
				"idx_q 2",
				"idx_reset",
				"idx_q 1",
			},
		},

		// 2. DelegationIndex ZNN transfers (both sides + overspend), nested commits & rollbacks
		//    (Laws 1, 3)
		{
			name: "delegation-index-transfer-commit-rollback",
			lines: []string{
				"idx_rollback", // empty rollback -> no-op
				"idx_reg 1 150",
				"idx_reg 2 150",
				"idx_credit 10 100",
				"idx_credit 20 50",
				"idx_del 10 1",
				"idx_del 20 2",
				"idx_commit",
				"idx_xfer 10 20 35",  // sender p1: 100->65, receiver p2: 50->85
				"idx_xfer 10 20 999", // overspend -> no-op
				"idx_q 1",
				"idx_q 2",
				"idx_commit",
				"idx_del 10 2", // p1=0, p2=150
				"idx_rev 1",
				"idx_q 1",
				"idx_q 2",
				"idx_rollback", // restores post-transfer state: p1=65, p2=85
				"idx_q 1",
				"idx_q 2",
				"idx_rollback", // restores pre-transfer state: p1=100, p2=50
				"idx_q 1",
				"idx_q 2",
			},
		},

		// 3. SortPDByWeight strict total order & ascending name tiebreak (Law 4)
		{
			name: "sort-pd-strict-total-order-and-tiebreak",
			lines: []string{
				"pd_before 1 50 1 50",  // irreflexive -> False
				"pd_before 1 100 2 50", // higher weight -> True
				"pd_before 2 50 1 100", // lower weight -> False
				"pd_before 1 50 3 50",  // tied weight, smaller name -> True
				"pd_before 3 50 1 50",  // tied weight, larger name -> False
				"sort_pd -",
				"sort_pd 5:10",
				"sort_pd 3:50,1:50,2:100,4:50,6:10,7:100",
			},
		},

		// 4. SelectProducers: P==0 refused, P<nodeCount repeats cleanly, P>=nodeCount unsorted groupB tail
		//    (Law 5)
		{
			name: "select-producers-empty-small-and-full-groupB",
			lines: []string{
				makeSelProdCmdLine(1, 2, 2, nil),                                // P==0 -> ErrEmpty
				makeSelProdCmdLine(3, 2, 2, []eiPD{{1, 100}}),                   // P=1 < 4
				makeSelProdCmdLine(5, 3, 3, []eiPD{{3, 50}, {1, 100}, {2, 50}}), // P=3 < 6
				makeSelProdCmdLine(7, 3, 3, []eiPD{{1, 60}, {2, 50}, {3, 40}, {4, 30}, {5, 20}, {6, 10}}),
				makeSelProdCmdLine(11, 3, 3, []eiPD{
					{1, 90}, {2, 80}, {3, 70}, {4, 60}, {5, 50}, {6, 40}, {7, 30}, {8, 20}, {9, 10},
				}),
				makeSelProdCmdLine(17, 15, 15, alphanet35), // full 30-slot Alphanet selection (35 pillars!)
				"sel_gb 4:10,5:5 1:90,2:80",                // unselected appended to tail WITHOUT re-sorting!
				"sel_gb - 1:90,2:80",
				"repeat_fill 6 1:100,2:50",
				"repeat_fill 5 7:42",
			},
		},

		// 5. GenProofTime (tick 0 & 1 -> T0+1), GetMomentumBeforeTime (strict <), on-grid slot verification
		//    (Laws 6, 7, 8; catches Go fault #2 `tick-1-uses-tick-formula`)
		{
			name: "proof-time-before-time-and-on-grid-slots",
			lines: []string{
				"proof_time 1000 300 0",  // T0 + 1 = 1001
				"proof_time 1000 300 1",  // T0 + 1 = 1001 (Fault #2 -> 1000!)
				"proof_time 1000 300 2",  // T0 + 300 = 1300
				"proof_time 1000 300 10", // T0 + 2700 = 3700
				"before_time - 100",
				"before_time 1:100:11:0,2:110:22:11,3:120:33:22 100", // exact == first -> None (strict <!)
				"before_time 1:100:11:0,2:110:22:11,3:120:33:22 101", // Some=1:100:11
				"before_time 1:100:11:0,2:110:22:11,3:120:33:22 110", // exact == h2 -> Some=1:100:11 (strict <!)
				"before_time 1:100:11:0,2:110:22:11,3:120:33:22 125", // Some=3:120:33
				"slot_chk 100 10 3 1,2,3 90 1",                       // before genesis -> False
				"slot_chk 100 10 3 1,2,3 100 1",                      // slot 0 on-grid -> True
				"slot_chk 100 10 3 1,2,3 105 1",                      // off-grid +5s -> False
				"slot_chk 100 10 3 1,2,3 110 2",                      // slot 1 on-grid -> True
				"slot_chk 100 10 3 1,2,3 110 1",                      // wrong producer -> False
				"slot_chk 100 10 3 1,2,3 130 1",                      // tick 1 slot 0 wraps cleanly -> True
			},
		},

		// 6. PeriodPoints hash-chain build & CompoundPoints LeftAppend associativity (Laws 9, 10)
		{
			name: "period-points-and-compound-left-append",
			lines: []string{
				"pp_build 500 - 3 120",
				"pp_build 500 1:100:11:10,2:110:22:11,3:120:33:22 4 250",
				"cp_comb 10:20:3:2:100:1 20:30:3:3:150:1", // contiguous -> Some
				"cp_comb 10:20:3:2:100:1 99:30:3:3:150:1", // broken hash chain -> None
				"cp_comb 10:30:6:5:250:2 30:40:3:1:50:1",  // (a+b)+c
				"cp_comb 20:30:3:3:150:1 30:40:3:1:50:1",  // b+c
				"cp_comb 10:20:3:2:100:1 20:40:6:4:200:2", // a+(b+c) == (a+b)+c
			},
		},

		// 7. CompoundPoint caching discipline, partial-epoch TruncDiv average & reorg invalidation
		//    (Laws 11, 12, 13; catches Go fault #3 `compound-divides-by-288-when-partial`)
		{
			name: "compound-cache-partial-avg-and-reorg",
			lines: []string{
				"cp_cache 200 300 1 10:20:3:2:100:1", // unfinished (200 < 300) -> cached=False len=0
				"cp_cache 299 300 1 10:20:3:2:100:1", // boundary unfinished -> cached=False len=0
				"cp_cache 300 300 1 10:20:3:2:100:1", // exact finished -> cached=True len=1
				"cp_cache 450 300 2 20:30:3:3:150:1", // finished -> cached=True len=2
				"cp_avg 100 2 288",                   // partial 2/288 ticks -> 50 (Fault #3 -> 0!)
				"cp_avg 101 2 288",                   // TruncDiv 101/2 -> 50 (Fault #3 -> 0!)
				"cp_avg 23 2 5",                      // TruncDiv 23/2 -> 11 (Fault #3 -> 4!)
				"cp_avg 999 3 288",                   // TruncDiv 999/3 -> 333
				"cp_avg 500 1 288",                   // 1/288 -> 500
				"cp_avg 500 1 1",                     // single-tick full epoch -> 500
				"cp_valid 1 100 100",                 // finished + matching EndHash -> True
				"cp_valid 1 99 100",                  // finished + reorged EndHash -> False
				"cp_valid 0 100 100",                 // unfinished even with matching EndHash -> False
			},
		},

		// 8. FinalityWatermark clamping (Law 13; catches Go fault #4 `finality-watermark-ignored`)
		{
			name: "finality-watermark-reorg-clamping",
			lines: []string{
				"max_reorg 30 100 0",  // full cap = 30
				"max_reorg 30 100 70", // exact boundary = 30
				"max_reorg 30 100 90", // clamped to 10 (Fault #4 -> 30!)
				"max_reorg 30 50 45",  // clamped to 5 (Fault #4 -> 30!)
				"max_reorg 30 50 50",  // finalized == frontier -> 0 (Fault #4 -> 30!)
				"max_reorg 30 40 50",  // finalized > frontier -> saturates at 0
				"max_reorg 30 12 0",   // below cap -> 12
			},
		},

		// 9. Concrete end-to-end story matching model.bend:story_elections_index() (differential coverage)
		{
			name: "end-to-end-elections-index-story",
			lines: []string{
				"idx_reg 1 150",
				"idx_reg 2 150",
				"idx_credit 10 40",
				"idx_credit 20 25",
				"idx_del 10 1",
				"idx_del 20 2",
				"idx_commit",
				"idx_del 10 2",
				"idx_xfer 10 20 15",
				"idx_rev 1",
				"idx_q 1",
				"idx_q 2",
				"idx_rollback",
				"idx_q 1",
				"idx_q 2",
				"sort_pd 3:50,1:50,2:100",
				"sel_gb 4:10 1:90",
				"proof_time 100 300 1",
				"proof_time 100 300 3",
				"before_time 1:100:11:0,2:110:22:11 110",
				"slot_chk 100 10 2 1,2 110 2",
				"slot_chk 100 10 2 1,2 115 2",
				"cp_cache 200 300 1 10:20:2:1:50:1",
				"cp_avg 100 2 288",
				"cp_valid 1 99 100",
				"max_reorg 30 50 45",
				"max_reorg 30 50 50",
			},
		},
	}
}

// -----------------------------------------------------------------------------
// Deterministic Randomized Differential Scenarios (Step 4)
// -----------------------------------------------------------------------------

func randomElectionsIndexScenarios(count int, seed int64) []electionsIndexScenario {
	if count <= 0 {
		return nil
	}
	rng := rand.New(rand.NewSource(seed))
	out := make([]electionsIndexScenario, 0, count)

	for i := 0; i < count; i++ {
		var lines []string

		// 1. Random DelegationIndex sequence with commit, redelegate, transfer, revoke, rollback
		p1 := uint64(1 + rng.Intn(4))
		p2 := p1 + 1
		b1 := uint64(10 + rng.Intn(5))
		b2 := b1 + 1
		amt1 := uint64(10 + rng.Intn(80))
		amt2 := uint64(10 + rng.Intn(80))
		xfer := uint64(1 + rng.Intn(int(amt1)+10))
		lines = append(lines,
			fmt.Sprintf("idx_reg %d 150", p1),
			fmt.Sprintf("idx_reg %d 150", p2),
			fmt.Sprintf("idx_credit %d %d", b1, amt1),
			fmt.Sprintf("idx_credit %d %d", b2, amt2),
			fmt.Sprintf("idx_del %d %d", b1, p1),
			fmt.Sprintf("idx_del %d %d", b2, p2),
			"idx_commit",
			fmt.Sprintf("idx_del %d %d", b1, p2),
			fmt.Sprintf("idx_xfer %d %d %d", b1, b2, xfer),
			fmt.Sprintf("idx_q %d", p1),
			fmt.Sprintf("idx_q %d", p2),
			fmt.Sprintf("idx_rev %d", p2),
			fmt.Sprintf("idx_q %d", p2),
			"idx_rollback",
			fmt.Sprintf("idx_q %d", p1),
			fmt.Sprintf("idx_q %d", p2),
		)

		// 2. Random SortPD & SelectProducers
		numP := 2 + rng.Intn(8) // 2..9
		pds := make([]eiPD, numP)
		pdParts := make([]string, numP)
		for k := 0; k < numP; k++ {
			w := uint64((1 + rng.Intn(5)) * 10)
			pds[k] = eiPD{name: uint64(k + 1), weight: w}
			pdParts[k] = fmt.Sprintf("%d:%d", k+1, w)
		}
		selSeed := uint64(1 + rng.Intn(60))
		lines = append(lines,
			"sort_pd "+strings.Join(pdParts, ","),
			makeSelProdCmdLine(selSeed, 2, 2, pds),
		)

		// 3. Random ProofTime, BeforeTime & SlotCheck
		t0 := uint64(100 + rng.Intn(500))
		tick := uint64(rng.Intn(6))
		qT := t0 + uint64(rng.Intn(45))
		slotTs := t0 + uint64(rng.Intn(40))
		slotProd := uint64(1 + rng.Intn(3))
		lines = append(lines,
			fmt.Sprintf("proof_time %d 300 %d", t0, tick),
			fmt.Sprintf("before_time 1:%d:11:0,2:%d:22:11,3:%d:33:22 %d", t0, t0+10, t0+25, qT),
			fmt.Sprintf("slot_chk %d 10 3 1,2,3 %d %d", t0, slotTs, slotProd),
		)

		// 4. Random CompoundPoint avg, cache, valid & FinalityWatermark
		wSum := uint64(10 + rng.Intn(500))
		np := uint64(1 + rng.Intn(4))
		maxT := uint64(5 + rng.Intn(10))
		if rng.Intn(2) == 0 {
			maxT = 288
		}
		ft := uint64(150 + rng.Intn(250))
		finFlag := rng.Intn(2)
		dbE := uint64(100 + rng.Intn(3))
		fr := uint64(20 + rng.Intn(80))
		finH := uint64(rng.Intn(int(fr) + 5))
		lines = append(lines,
			fmt.Sprintf("cp_cache %d 300 %d 10:20:2:1:50:1", ft, i+1),
			fmt.Sprintf("cp_avg %d %d %d", wSum, np, maxT),
			fmt.Sprintf("cp_valid %d %d 100", finFlag, dbE),
			fmt.Sprintf("max_reorg 30 %d %d", fr, finH),
		)

		out = append(out, electionsIndexScenario{
			name:  fmt.Sprintf("random-%02d", i),
			lines: lines,
		})
	}
	return out
}

// TestBendElectionsIndex runs Step 4 (written + BEND_RANDOM differential scenarios)
// and Step 5 (with BEND_RANDOM=0 under go test -overlay fault injection) comparing
// production internal/chain & internal/consensus against test/bend/elections_index/trace.bend.
func TestBendElectionsIndex(t *testing.T) {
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
	seed, err := parseEnvInt64("BEND_SEED", electionsIndexDefaultRandomSeed)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := writtenElectionsIndexScenarios()
	scenarios = append(scenarios, randomElectionsIndexScenarios(randomCount, seed)...)

	steps, diff := runElectionsIndexScenarios(t, runner, scenarios)
	t.Logf("elections_index differential: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, randomCount, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Exhaustive Sequence Enumeration (TestBendElectionsIndexExhaustive)
// -----------------------------------------------------------------------------

type electionsIndexExState struct {
	step uint64
}

type electionsIndexExAction struct {
	name  string
	build func(st electionsIndexExState) ([]string, electionsIndexExState)
}

func electionsIndexAlphabet() []electionsIndexExAction {
	return []electionsIndexExAction{
		{
			name: "idx_reg_del_redeleg",
			build: func(st electionsIndexExState) ([]string, electionsIndexExState) {
				st.step++
				p1 := uint64(1 + (st.step % 2))
				p2 := uint64(3 - p1)
				bk := uint64(10 + st.step)
				amt := uint64(20 + st.step*5)
				return []string{
					fmt.Sprintf("idx_reg %d 150", p1),
					fmt.Sprintf("idx_reg %d 150", p2),
					fmt.Sprintf("idx_credit %d %d", bk, amt),
					fmt.Sprintf("idx_del %d %d", bk, p1),
					fmt.Sprintf("idx_del %d %d", bk, p2),
					fmt.Sprintf("idx_q %d", p1),
					fmt.Sprintf("idx_q %d", p2),
				}, st
			},
		},
		{
			name: "idx_commit_xfer_rb",
			build: func(st electionsIndexExState) ([]string, electionsIndexExState) {
				st.step++
				return []string{
					"idx_reg 1 150",
					"idx_reg 2 150",
					"idx_credit 11 50",
					"idx_credit 12 30",
					"idx_del 11 1",
					"idx_del 12 2",
					"idx_commit",
					"idx_xfer 11 12 20",
					"idx_q 1",
					"idx_q 2",
					"idx_rollback",
					"idx_q 1",
				}, st
			},
		},
		{
			name: "idx_revoke_undel",
			build: func(st electionsIndexExState) ([]string, electionsIndexExState) {
				st.step++
				return []string{
					"idx_reg 1 150",
					"idx_credit 15 40",
					"idx_del 15 1",
					"idx_rev 1",
					"idx_undel 15",
					"idx_q 1",
				}, st
			},
		},
		{
			name: "sort_and_sel_prod",
			build: func(st electionsIndexExState) ([]string, electionsIndexExState) {
				st.step++
				pds := []eiPD{{3, 50}, {1, 50}, {2, 100}, {4, 30}, {5, 20}}
				return []string{
					"pd_before 1 50 3 50",
					"sort_pd 3:50,1:50,2:100,4:30,5:20",
					makeSelProdCmdLine(st.step, 2, 2, pds),
					"sel_gb 4:30,5:20 1:50",
				}, st
			},
		},
		{
			name: "proof_before_slot",
			build: func(st electionsIndexExState) ([]string, electionsIndexExState) {
				st.step++
				tick := st.step % 3
				ts := 100 + (st.step%4)*5
				return []string{
					fmt.Sprintf("proof_time 100 300 %d", tick),
					fmt.Sprintf("before_time 1:100:11:0,2:110:22:11 %d", 105+st.step*5),
					fmt.Sprintf("slot_chk 100 10 2 1,2 %d 2", ts),
				}, st
			},
		},
		{
			name: "pp_and_cp_comb",
			build: func(st electionsIndexExState) ([]string, electionsIndexExState) {
				st.step++
				end2 := uint64(20)
				if st.step%2 == 0 {
					end2 = 99 // broken link
				}
				return []string{
					"pp_build 50 1:100:11:10,2:110:22:11 2 80",
					fmt.Sprintf("cp_comb 10:20:2:1:80:1 %d:30:2:2:40:1", end2),
				}, st
			},
		},
		{
			name: "cp_cache_avg_valid",
			build: func(st electionsIndexExState) ([]string, electionsIndexExState) {
				st.step++
				ft := uint64(250)
				if st.step%2 == 0 {
					ft = 300
				}
				return []string{
					fmt.Sprintf("cp_cache %d 300 %d 10:20:2:1:50:1", ft, st.step),
					fmt.Sprintf("cp_avg %d 2 288", 90+st.step*11),
					fmt.Sprintf("cp_valid %d %d 100", st.step%2, 99+(st.step%2)),
				}, st
			},
		},
		{
			name: "finality_clamp",
			build: func(st electionsIndexExState) ([]string, electionsIndexExState) {
				st.step++
				fin := uint64(40 + (st.step%3)*5)
				return []string{
					fmt.Sprintf("max_reorg 30 50 %d", fin),
				}, st
			},
		},
	}
}

func buildElectionsIndexExhaustiveShard(alphabet []electionsIndexExAction, depth, totalShards, shard int) ([]electionsIndexScenario, string) {
	var scenarios []electionsIndexScenario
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
			st := electionsIndexExState{}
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
			scenarios = append(scenarios, electionsIndexScenario{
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

// TestBendElectionsIndexExhaustive runs Step 6 sharded exhaustive sequence
// comparison up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact
// summary line validated by test/bend/summary.py.
// Returns cleanly without skipping when BEND_DEPTH is unset or 0.
func TestBendElectionsIndexExhaustive(t *testing.T) {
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

	alphabet := electionsIndexAlphabet()
	scenarios, namesDigest := buildElectionsIndexExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runElectionsIndexScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
