package chain

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"reflect"
	"sync"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-139 (#10): attaching a balance store to a warm DelegationIndex must not
// lose the balances that its retained undo history still needs.

// warmScopeHarness drives a subject DelegationIndex (whose balance store the
// test attaches or detaches) next to an oracle DelegationIndex that is never
// scoped and therefore keeps complete balances and unscoped undo records. Both
// receive identical patches and rollbacks, and vs mirrors the canonical chain
// so the full-scan readers can check the live frontier.
type warmScopeHarness struct {
	t       *testing.T
	vs      *storage.VersionedStore
	idx     *DelegationIndex
	oracle  *DelegationIndex
	pillars []string
	hashes  map[uint64]types.Hash
	height  uint64
	salt    uint64
	// lazyRead applies scoped patches with a nil reader BEFORE vs.Add, so idx
	// loads first-delegation balances lazily from the attached store's
	// pre-patch view. Otherwise patches follow the production order: vs.Add,
	// then ApplyPatchWithReader with the pre-patch view.
	lazyRead bool
}

func newWarmScopeHarness(t *testing.T, window uint64, pillars []string) *warmScopeHarness {
	t.Helper()
	eng := storage.NewMemEngine()
	t.Cleanup(func() { _ = eng.Close() })
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })
	return &warmScopeHarness{
		t:       t,
		vs:      vs,
		idx:     NewDelegationIndexWithUndoWindow(window),
		oracle:  NewDelegationIndexWithUndoWindow(window),
		pillars: pillars,
		hashes:  make(map[uint64]types.Hash),
		salt:    1,
	}
}

func (h *warmScopeHarness) storeAttached() bool {
	h.idx.mu.RLock()
	defer h.idx.mu.RUnlock()
	return h.idx.balanceStore != nil
}

// apply applies one patch to idx with a nil reader while no store is attached
// (unscoped) and, once one is, as configured by lazyRead.
func (h *warmScopeHarness) apply(build func(p *storage.Patch)) uint64 {
	h.t.Helper()
	return h.applyMode(build, func(*storage.Patch) bool { return h.storeAttached() && !h.lazyRead })
}

// applyWithReader applies one patch through ApplyPatchWithReader with the
// pre-patch view, even while no store is attached: a reader-backed (scoped)
// patch on a detached index, which skips non-delegators' [0x08] changes.
func (h *warmScopeHarness) applyWithReader(build func(p *storage.Patch)) uint64 {
	h.t.Helper()
	return h.applyMode(build, func(*storage.Patch) bool { return true })
}

// applyMode builds the next patch and applies it to idx with the pre-patch
// view as reader when withReader(patch) is true, else with a nil reader.
func (h *warmScopeHarness) applyMode(build func(p *storage.Patch), withReader func(p *storage.Patch) bool) uint64 {
	h.t.Helper()
	h.height++
	hash := testDelMomHash(h.height, h.salt)
	p := storage.NewPatch()
	build(p)
	testPutFrontier(p, h.height, hash)
	useReader := withReader(p)

	if err := h.oracle.ApplyPatch(h.height, p); err != nil {
		h.t.Fatalf("oracle.ApplyPatch(h=%d): %v", h.height, err)
	}
	if !useReader {
		if err := h.idx.ApplyPatch(h.height, p); err != nil {
			h.t.Fatalf("idx.ApplyPatch(h=%d): %v", h.height, err)
		}
		if err := h.vs.Add(h.height, hash, p); err != nil {
			h.t.Fatalf("vs.Add(h=%d): %v", h.height, err)
		}
	} else {
		pre := h.vs.AcquireView()
		if pre == nil {
			h.t.Fatalf("vs.AcquireView returned nil")
		}
		if err := h.vs.Add(h.height, hash, p); err != nil {
			pre.Release()
			h.t.Fatalf("vs.Add(h=%d): %v", h.height, err)
		}
		err := h.idx.ApplyPatchWithReader(h.height, p, pre)
		pre.Release()
		if err != nil {
			h.t.Fatalf("idx.ApplyPatchWithReader(h=%d): %v", h.height, err)
		}
	}
	h.hashes[h.height] = hash
	return h.height
}

// nilReaderWouldUseStaleBalance reports whether applying p to idx with a nil
// reader would attach a first delegator whose cached balance differs from the
// oracle's true one. Reader-backed patches skip non-delegators' [0x08] changes
// and scoped undelegations evict the balance, so a detached index can take a
// first delegator's balance from its own cache only if that cache saw every
// change; mixed histories use the reader for such a patch, as a node must.
func (h *warmScopeHarness) nilReaderWouldUseStaleBalance(p *storage.Patch) bool {
	h.idx.mu.RLock()
	defer h.idx.mu.RUnlock()
	h.oracle.mu.RLock()
	defer h.oracle.mu.RUnlock()
	for _, e := range p.Entries() {
		addr, ok := parseNomDelegationInfoKey(e.Key)
		if !ok || e.Deleted {
			continue
		}
		if _, delegated := h.idx.backerToPillar[addr]; delegated {
			continue
		}
		if h.idx.znnBalances[addr] != h.oracle.znnBalances[addr] {
			return true
		}
	}
	return false
}

func (h *warmScopeHarness) rollbackTo(target uint64) {
	h.t.Helper()
	if err := h.idx.RollbackTo(target); err != nil {
		h.t.Fatalf("idx.RollbackTo(%d): %v", target, err)
	}
	if err := h.oracle.RollbackTo(target); err != nil {
		h.t.Fatalf("oracle.RollbackTo(%d): %v", target, err)
	}
	if err := h.vs.PopTo(target); err != nil {
		h.t.Fatalf("vs.PopTo(%d): %v", target, err)
	}
	for hgt := target + 1; hgt <= h.height; hgt++ {
		delete(h.hashes, hgt)
	}
	h.height = target
	h.salt++ // re-applied heights land on a fresh fork hash
}

func (h *warmScopeHarness) frontier(height uint64) types.HashHeight {
	return types.HashHeight{Hash: h.hashes[height], Height: height}
}

// assertScopedRAM checks the scoped invariant on idx: znnBalances holds exactly
// the non-zero balances of current delegators, and each equals the true balance
// kept by the never-scoped oracle.
func (h *warmScopeHarness) assertScopedRAM(label string) {
	h.t.Helper()
	h.idx.mu.RLock()
	defer h.idx.mu.RUnlock()
	h.oracle.mu.RLock()
	defer h.oracle.mu.RUnlock()
	for addr, bal := range h.idx.znnBalances {
		if _, delegated := h.idx.backerToPillar[addr]; !delegated {
			h.t.Fatalf("%s: non-delegating %s cached in znnBalances (bal=%s)", label, addr, bal)
		}
		if bal.IsZero() {
			h.t.Fatalf("%s: zero balance cached for %s", label, addr)
		}
	}
	for addr := range h.idx.backerToPillar {
		if got, want := h.idx.znnBalances[addr], h.oracle.znnBalances[addr]; got != want {
			h.t.Fatalf("%s: delegator %s balance = %s, want %s", label, addr, got, want)
		}
	}
}

// assertMatchesOracle compares every frontier reader of idx against the oracle
// at every retained height, plus the full scan of vs at the live frontier.
func (h *warmScopeHarness) assertMatchesOracle(label string) {
	h.t.Helper()
	if h.idx.Height() != h.height || h.oracle.Height() != h.height {
		h.t.Fatalf("%s: heights idx=%d oracle=%d, want %d", label, h.idx.Height(), h.oracle.Height(), h.height)
	}
	if gb, wb := h.idx.BaseHeight(), h.oracle.BaseHeight(); gb != wb {
		h.t.Fatalf("%s: BaseHeight idx=%d oracle=%d", label, gb, wb)
	}
	if h.height > 0 {
		verifyIndexMatchesFullScan(h.t, label, h.vs, h.idx, h.pillars)
	}
	for hgt := max(h.idx.BaseHeight(), 1); hgt <= h.height; hgt++ {
		hh := h.frontier(hgt)
		at := fmt.Sprintf("%s @h=%d", label, hgt)

		gotDels, okG := h.idx.DelegationsForFrontier(hh)
		wantDels, okW := h.oracle.DelegationsForFrontier(hh)
		if okG != okW {
			h.t.Fatalf("%s: DelegationsForFrontier ok idx=%v oracle=%v", at, okG, okW)
		}
		assertDelegationsEqual(h.t, at+" delegations", gotDels, wantDels)

		for _, name := range h.pillars {
			got, okG := h.idx.GetPillarBackersForFrontier(hh, name)
			want, okW := h.oracle.GetPillarBackersForFrontier(hh, name)
			if !okG || !okW {
				h.t.Fatalf("%s: GetPillarBackersForFrontier(%q) ok idx=%v oracle=%v", at, name, okG, okW)
			}
			assertBackersEqual(h.t, fmt.Sprintf("%s backers(%q)", at, name), got, want)
		}

		gotAll, okG := h.idx.SnapshotAllBackersForFrontier(hh)
		wantAll, okW := h.oracle.SnapshotAllBackersForFrontier(hh)
		if !okG || !okW {
			h.t.Fatalf("%s: SnapshotAllBackersForFrontier ok idx=%v oracle=%v", at, okG, okW)
		}
		if !maps.Equal(gotAll.PillarsByHash, wantAll.PillarsByHash) {
			h.t.Fatalf("%s: PillarsByHash\n got=%+v\nwant=%+v", at, gotAll.PillarsByHash, wantAll.PillarsByHash)
		}
		if !maps.Equal(gotAll.ActivePillars, wantAll.ActivePillars) {
			h.t.Fatalf("%s: ActivePillars got=%v want=%v", at, gotAll.ActivePillars, wantAll.ActivePillars)
		}
		if !maps.Equal(gotAll.BackerPillar, wantAll.BackerPillar) {
			h.t.Fatalf("%s: BackerPillar got=%v want=%v", at, gotAll.BackerPillar, wantAll.BackerPillar)
		}
		if !maps.Equal(gotAll.BackerBalance, wantAll.BackerBalance) {
			h.t.Fatalf("%s: BackerBalance got=%v want=%v", at, gotAll.BackerBalance, wantAll.BackerBalance)
		}
	}
}

func (h *warmScopeHarness) assertBackersAt(label string, height uint64, pillar string, want map[types.Address]common.Uint256) {
	h.t.Helper()
	got, ok := h.idx.GetPillarBackersForFrontier(h.frontier(height), pillar)
	if !ok {
		h.t.Fatalf("%s: GetPillarBackersForFrontier(h=%d, %q) missed", label, height, pillar)
	}
	assertBackersEqual(h.t, fmt.Sprintf("%s backers(h=%d, %q)", label, height, pillar), got, want)
}

func (h *warmScopeHarness) assertSnapshotBalanceAt(label string, height uint64, addr types.Address, wantPillar string, wantBal common.Uint256) {
	h.t.Helper()
	snap, ok := h.idx.SnapshotAllBackersForFrontier(h.frontier(height))
	if !ok {
		h.t.Fatalf("%s: SnapshotAllBackersForFrontier(h=%d) missed", label, height)
	}
	if p, delegated := snap.BackerPillar[addr]; !delegated || p != wantPillar {
		h.t.Fatalf("%s: snapshot h=%d BackerPillar[%s] = (%q, %v), want (%q, true)", label, height, addr, p, delegated, wantPillar)
	}
	if got := snap.BackerBalance[addr]; got != wantBal {
		h.t.Fatalf("%s: snapshot h=%d BackerBalance[%s] = %s, want %s", label, height, addr, got, wantBal)
	}
}

func (h *warmScopeHarness) assertWeight(label, pillar string, want common.Uint256) {
	h.t.Helper()
	dels, ok := h.idx.DelegationsForFrontier(h.frontier(h.height))
	if !ok {
		h.t.Fatalf("%s: DelegationsForFrontier(h=%d) missed", label, h.height)
	}
	for _, d := range dels {
		if d.Name == pillar {
			if d.Weight != want {
				h.t.Fatalf("%s: %q weight = %s, want %s", label, pillar, d.Weight, want)
			}
			return
		}
	}
	h.t.Fatalf("%s: pillar %q not active at h=%d (%+v)", label, pillar, h.height, dels)
}

func (h *warmScopeHarness) cacheLen(label string, want int) {
	h.t.Helper()
	if got := h.idx.ZnnBalanceCacheLen(); got != want {
		h.t.Fatalf("%s: ZnnBalanceCacheLen = %d, want %d", label, got, want)
	}
}

func lup139Pillar(name string, producer byte) PillarInfoRecord {
	return PillarInfoRecord{
		Name:                  name,
		BlockProducingAddress: testDelAddr(0x3a, uint32(producer)),
		RewardWithdrawAddress: testDelAddr(0x3b, uint32(producer)),
		StakeAddress:          testDelAddr(0x3c, uint32(producer)),
		Amount:                common.FromUint64(15_000 * 100_000_000),
		RegistrationTime:      1000,
	}
}

var (
	lup139A = testDelAddr(0x39, 1)
	lup139B = testDelAddr(0x39, 2)
	lup139C = testDelAddr(0x39, 3)
)

func lupZnn(v uint64) common.Uint256 { return common.FromUint64(v) }

// warmUnscoped builds this unscoped history (balanceStore == nil throughout):
//
//	h1: Alpha + Beta registered; A=100, B=200, C=50
//	h2: A -> Alpha, B -> Alpha                       (Alpha 300)
//	h3: A 100 -> 150                                 (Alpha 350)
//	h4: A undelegates; A's balance never changes again (Alpha 200)
//	h5: C 50 -> 60 (C never delegates)
//	h6: B undelegates AND B 200 -> 210 in one block  (Alpha 0)
//
// Only A depends on znnBalances for its historical balance: no later [0x08]
// undo entry carries it. That is the balance LUP-139 lost to pruning.
func warmUnscoped(t *testing.T, window uint64) *warmScopeHarness {
	t.Helper()
	h := newWarmScopeHarness(t, window, []string{"Alpha", "Beta"})
	h.apply(func(p *storage.Patch) {
		testPutPillar(t, p, lup139Pillar("Alpha", 1))
		testPutPillar(t, p, lup139Pillar("Beta", 2))
		testPutZnn(p, lup139A, lupZnn(100))
		testPutZnn(p, lup139B, lupZnn(200))
		testPutZnn(p, lup139C, lupZnn(50))
	})
	h.apply(func(p *storage.Patch) {
		testPutDelegation(t, p, lup139A, "Alpha")
		testPutDelegation(t, p, lup139B, "Alpha")
	})
	h.apply(func(p *storage.Patch) { testPutZnn(p, lup139A, lupZnn(150)) })
	h.apply(func(p *storage.Patch) { testDelDelegation(p, lup139A) })
	h.apply(func(p *storage.Patch) { testPutZnn(p, lup139C, lupZnn(60)) })
	h.apply(func(p *storage.Patch) {
		testDelDelegation(p, lup139B)
		testPutZnn(p, lup139B, lupZnn(210))
	})
	if h.storeAttached() {
		t.Fatalf("warm-up must run unscoped")
	}
	if got := h.idx.ZnnBalanceCacheLen(); got != 3 {
		t.Fatalf("unscoped warm-up ZnnBalanceCacheLen = %d, want 3 (A, B, C)", got)
	}
	h.assertMatchesOracle("warm-up")
	return h
}

func (h *warmScopeHarness) assertWarmHistory(label string) {
	h.t.Helper()
	empty := map[types.Address]common.Uint256{}
	h.assertBackersAt(label, 1, "Alpha", empty)
	h.assertBackersAt(label, 2, "Alpha", map[types.Address]common.Uint256{lup139A: lupZnn(100), lup139B: lupZnn(200)})
	h.assertBackersAt(label, 3, "Alpha", map[types.Address]common.Uint256{lup139A: lupZnn(150), lup139B: lupZnn(200)})
	h.assertBackersAt(label, 4, "Alpha", map[types.Address]common.Uint256{lup139B: lupZnn(200)})
	h.assertBackersAt(label, 5, "Alpha", map[types.Address]common.Uint256{lup139B: lupZnn(200)})
	h.assertSnapshotBalanceAt(label, 2, lup139A, "Alpha", lupZnn(100))
	h.assertSnapshotBalanceAt(label, 3, lup139A, "Alpha", lupZnn(150))
	h.assertSnapshotBalanceAt(label, 3, lup139B, "Alpha", lupZnn(200))
	h.assertSnapshotBalanceAt(label, 5, lup139B, "Alpha", lupZnn(200))
}

// TestDelegationIndexSetBalanceStoreWarmPreservesHistory is the LUP-139
// regression: attaching a store to a warm unscoped index used to prune A's
// balance, so h=3 reported A with 0 ZNN and RollbackTo(3) restored Alpha with
// weight 200 instead of 350.
func TestDelegationIndexSetBalanceStoreWarmPreservesHistory(t *testing.T) {
	h := warmUnscoped(t, 0)

	h.idx.SetBalanceStore(h.vs)
	h.cacheLen("after attach", 0) // nobody delegates at h=6
	h.assertScopedRAM("after attach")
	h.assertWarmHistory("after attach")
	h.assertMatchesOracle("after attach")

	// Rolling back past h=6 (B undelegate + balance change) and h=5 (C, a
	// non-delegator) must neither lose B nor leak C into the scoped cache.
	h.rollbackTo(4)
	h.cacheLen("RollbackTo(4)", 1)
	h.assertScopedRAM("RollbackTo(4)")
	h.assertWeight("RollbackTo(4)", "Alpha", lupZnn(200))
	h.assertMatchesOracle("RollbackTo(4)")

	// Rolling back past A's undelegation must restore A's exact balance.
	h.rollbackTo(3)
	h.cacheLen("RollbackTo(3)", 2)
	h.assertScopedRAM("RollbackTo(3)")
	h.assertWeight("RollbackTo(3)", "Alpha", lupZnn(350))
	h.assertBackersAt("RollbackTo(3)", 3, "Alpha", map[types.Address]common.Uint256{lup139A: lupZnn(150), lup139B: lupZnn(200)})
	h.assertSnapshotBalanceAt("RollbackTo(3)", 3, lup139A, "Alpha", lupZnn(150))
	h.assertMatchesOracle("RollbackTo(3)")
}

// TestDelegationIndexSetBalanceStoreWarmSubsequentPatches keeps applying
// scoped patches after the store is attached to the warm index, then rolls back
// across the attach point down to before the unscoped first delegations.
func TestDelegationIndexSetBalanceStoreWarmSubsequentPatches(t *testing.T) {
	for _, lazy := range []bool{false, true} {
		t.Run(fmt.Sprintf("lazyRead=%v", lazy), func(t *testing.T) {
			h := warmUnscoped(t, 0)
			h.lazyRead = lazy
			h.idx.SetBalanceStore(h.vs)

			// h7: A re-delegates (scoped first delegation loads 150 from the store).
			h.apply(func(p *storage.Patch) { testPutDelegation(t, p, lup139A, "Alpha") })
			h.assertWeight("h7", "Alpha", lupZnn(150))
			h.cacheLen("h7", 1)
			// h8: A 150 -> 175; C 60 -> 70 is not cached (C does not delegate).
			h.apply(func(p *storage.Patch) {
				testPutZnn(p, lup139A, lupZnn(175))
				testPutZnn(p, lup139C, lupZnn(70))
			})
			h.assertWeight("h8", "Alpha", lupZnn(175))
			h.cacheLen("h8", 1)
			// h9: B re-delegates (loads 210).
			h.apply(func(p *storage.Patch) { testPutDelegation(t, p, lup139B, "Alpha") })
			h.assertWeight("h9", "Alpha", lupZnn(385))
			// h10: A undelegates again (scoped).
			h.apply(func(p *storage.Patch) { testDelDelegation(p, lup139A) })
			h.assertWeight("h10", "Alpha", lupZnn(210))
			h.cacheLen("h10", 1)
			// h11: B moves Alpha -> Beta and its balance drops in the same block.
			h.apply(func(p *storage.Patch) {
				testPutDelegation(t, p, lup139B, "Beta")
				testPutZnn(p, lup139B, lupZnn(205))
			})
			h.assertWeight("h11", "Alpha", lupZnn(0))
			h.assertWeight("h11", "Beta", lupZnn(205))
			h.assertScopedRAM("h11")
			h.assertWarmHistory("h11")
			h.assertBackersAt("h11", 8, "Alpha", map[types.Address]common.Uint256{lup139A: lupZnn(175)})
			h.assertBackersAt("h11", 9, "Alpha", map[types.Address]common.Uint256{lup139A: lupZnn(175), lup139B: lupZnn(210)})
			h.assertBackersAt("h11", 10, "Alpha", map[types.Address]common.Uint256{lup139B: lupZnn(210)})
			h.assertBackersAt("h11", 11, "Beta", map[types.Address]common.Uint256{lup139B: lupZnn(205)})
			h.assertSnapshotBalanceAt("h11", 9, lup139A, "Alpha", lupZnn(175))
			h.assertMatchesOracle("h11")

			h.rollbackTo(9)
			h.assertWeight("RollbackTo(9)", "Alpha", lupZnn(385))
			h.cacheLen("RollbackTo(9)", 2)
			h.assertScopedRAM("RollbackTo(9)")
			h.assertMatchesOracle("RollbackTo(9)")

			// Across the attach point (h6) into the converted unscoped history.
			h.rollbackTo(3)
			h.assertWeight("RollbackTo(3)", "Alpha", lupZnn(350))
			h.cacheLen("RollbackTo(3)", 2)
			h.assertScopedRAM("RollbackTo(3)")
			h.assertMatchesOracle("RollbackTo(3)")

			// Forward again from the rolled-back state.
			h.apply(func(p *storage.Patch) { testPutZnn(p, lup139A, lupZnn(160)) })
			h.apply(func(p *storage.Patch) { testPutDelegation(t, p, lup139C, "Beta") })
			h.assertWeight("re-apply", "Alpha", lupZnn(360))
			h.assertWeight("re-apply", "Beta", lupZnn(50))
			h.apply(func(p *storage.Patch) { testDelDelegation(p, lup139A) })
			h.assertWeight("re-apply", "Alpha", lupZnn(200))
			h.assertScopedRAM("re-apply")
			h.assertMatchesOracle("re-apply")

			// Past the unscoped first delegations: nothing may stay cached.
			h.rollbackTo(1)
			h.cacheLen("RollbackTo(1)", 0)
			h.assertWeight("RollbackTo(1)", "Alpha", lupZnn(0))
			h.assertScopedRAM("RollbackTo(1)")
			h.assertMatchesOracle("RollbackTo(1)")
		})
	}
}

// TestDelegationIndexSetBalanceStoreDetachKeepsHistoryExact detaches the store
// again after the warm attach: the scoped undo records stay, so historical
// reads and rollbacks remain exact.
func TestDelegationIndexSetBalanceStoreDetachKeepsHistoryExact(t *testing.T) {
	h := warmUnscoped(t, 0)
	h.idx.SetBalanceStore(h.vs)
	h.idx.SetBalanceStore(nil)
	if h.storeAttached() {
		t.Fatalf("SetBalanceStore(nil) left a store attached")
	}
	h.cacheLen("after detach", 0)
	h.assertWarmHistory("after detach")
	h.assertMatchesOracle("after detach")

	h.rollbackTo(3)
	h.assertWeight("detached RollbackTo(3)", "Alpha", lupZnn(350))
	h.assertScopedRAM("detached RollbackTo(3)")
	h.assertMatchesOracle("detached RollbackTo(3)")

	// Re-attaching is idempotent on already-scoped history.
	h.idx.SetBalanceStore(h.vs)
	h.assertScopedRAM("re-attach")
	h.assertMatchesOracle("re-attach")
	h.rollbackTo(1)
	h.cacheLen("re-attached RollbackTo(1)", 0)
	h.assertMatchesOracle("re-attached RollbackTo(1)")
}

// TestDelegationIndexSetBalanceStoreWarmPrunedWindow attaches after the undo
// window has already pruned the oldest history (BaseHeight > 0).
func TestDelegationIndexSetBalanceStoreWarmPrunedWindow(t *testing.T) {
	h := warmUnscoped(t, 3) // retains h=4..6 (base 3)
	if base := h.idx.BaseHeight(); base != 3 {
		t.Fatalf("BaseHeight = %d, want 3", base)
	}
	h.idx.SetBalanceStore(h.vs)
	h.assertScopedRAM("pruned attach")
	h.assertMatchesOracle("pruned attach")
	h.rollbackTo(3)
	h.assertWeight("pruned RollbackTo(3)", "Alpha", lupZnn(350))
	h.cacheLen("pruned RollbackTo(3)", 2)
	h.assertScopedRAM("pruned RollbackTo(3)")
	h.assertMatchesOracle("pruned RollbackTo(3)")
}

// TestDelegationIndexSetBalanceStoreFreshScopesMemory pins the production path:
// a fresh index gets its store before RebuildFromStore and only ever caches
// delegators' balances.
func TestDelegationIndexSetBalanceStoreFreshScopesMemory(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	d1, d2, d3 := testDelAddr(0x3d, 1), testDelAddr(0x3d, 2), testDelAddr(0x3d, 3)
	p := storage.NewPatch()
	testPutPillar(t, p, lup139Pillar("Alpha", 1))
	for i := uint32(0); i < 500; i++ {
		testPutZnn(p, testDelAddr(0x3e, i), lupZnn(uint64(i+1)*10))
	}
	testPutZnn(p, d1, lupZnn(1_000))
	testPutZnn(p, d2, lupZnn(2_000))
	testPutDelegation(t, p, d1, "Alpha")
	testPutDelegation(t, p, d2, "Alpha")
	testPutDelegation(t, p, d3, "Alpha") // delegator with no ZNN
	testPutFrontier(p, 1, testDelMomHash(1, 1))
	if err := vs.Add(1, testDelMomHash(1, 1), p); err != nil {
		t.Fatalf("vs.Add: %v", err)
	}

	idx := NewDelegationIndex()
	idx.SetBalanceStore(vs)
	if got := idx.ZnnBalanceCacheLen(); got != 0 {
		t.Fatalf("fresh attach ZnnBalanceCacheLen = %d, want 0", got)
	}
	idx.mu.RLock()
	histLen := len(idx.history)
	idx.mu.RUnlock()
	if histLen != 0 {
		t.Fatalf("fresh attach history len = %d, want 0", histLen)
	}

	view := vs.AcquireView()
	err = idx.RebuildFromStore(view)
	view.Release()
	if err != nil {
		t.Fatalf("RebuildFromStore: %v", err)
	}
	if got := idx.ZnnBalanceCacheLen(); got != 2 {
		t.Fatalf("scoped rebuild ZnnBalanceCacheLen = %d, want 2 (d1, d2)", got)
	}
	if got := idx.BackerCount(); got != 3 {
		t.Fatalf("scoped rebuild BackerCount = %d, want 3", got)
	}
	verifyIndexMatchesFullScan(t, "fresh scoped rebuild", vs, idx, []string{"Alpha"})
}

// TestDelegationIndexScopedFirstDelegationAuthoritativeZeroLoad covers a stale
// RAM balance: scoped patches skip [0x08] changes of non-delegators, so a warm
// unscoped index fed scoped patches can still cache an outdated balance. A
// first delegation whose store balance is zero must evict it, not count it.
func TestDelegationIndexScopedFirstDelegationAuthoritativeZeroLoad(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()
	idx := NewDelegationIndex()
	a := testDelAddr(0x3f, 1)

	commitScoped := func(height uint64, p *storage.Patch, scoped bool) {
		t.Helper()
		hash := testDelMomHash(height, 7)
		testPutFrontier(p, height, hash)
		pre := vs.AcquireView()
		defer pre.Release()
		if err := vs.Add(height, hash, p); err != nil {
			t.Fatalf("vs.Add(%d): %v", height, err)
		}
		var r storage.KVReader
		if scoped {
			r = pre
		}
		if err := idx.ApplyPatchWithReader(height, p, r); err != nil {
			t.Fatalf("ApplyPatchWithReader(%d): %v", height, err)
		}
	}

	p1 := storage.NewPatch()
	testPutPillar(t, p1, lup139Pillar("Alpha", 1))
	testPutZnn(p1, a, lupZnn(100))
	commitScoped(1, p1, false) // unscoped: A=100 cached

	p2 := storage.NewPatch()
	testDelZnn(p2, a)
	commitScoped(2, p2, true) // scoped: A is not delegating, so the delete is skipped
	if got := idx.ZnnBalanceCacheLen(); got != 1 {
		t.Fatalf("stale setup ZnnBalanceCacheLen = %d, want 1", got)
	}

	p3 := storage.NewPatch()
	testPutDelegation(t, p3, a, "Alpha")
	commitScoped(3, p3, true) // store says A has 0 ZNN
	if got := idx.ZnnBalanceCacheLen(); got != 0 {
		t.Fatalf("zero-balance first delegation left ZnnBalanceCacheLen = %d, want 0", got)
	}
	verifyIndexMatchesFullScan(t, "authoritative zero load", vs, idx, []string{"Alpha"})

	if err := idx.RollbackTo(2); err != nil {
		t.Fatalf("RollbackTo(2): %v", err)
	}
	if err := vs.PopTo(2); err != nil {
		t.Fatalf("vs.PopTo(2): %v", err)
	}
	if got := idx.BackerCount(); got != 0 {
		t.Fatalf("RollbackTo(2) BackerCount = %d, want 0", got)
	}
	verifyIndexMatchesFullScan(t, "authoritative zero load RollbackTo(2)", vs, idx, []string{"Alpha"})
}

// TestDelegationIndexSetBalanceStoreWarmDifferential attaches the store at a
// random point of a random detached history (with reorgs before and after) and
// checks every retained height against the never-scoped oracle. Before the
// attach, mixed cases apply about half the patches reader-backed (scoped) and
// the rest with a nil reader, in random interleavings.
func TestDelegationIndexSetBalanceStoreWarmDifferential(t *testing.T) {
	pillars := []string{"P0", "P1", "P2"}
	users := make([]types.Address, 8)
	for i := range users {
		users[i] = testDelAddr(0x40, uint32(i+1))
	}
	for _, tc := range []struct {
		seed   int64
		window uint64
		lazy   bool
		mixed  bool
	}{
		{seed: 1390001, window: 0},
		{seed: 1390002, window: 0, lazy: true},
		{seed: 1390003, window: 6},
		{seed: 1390004, window: 11, lazy: true},
		{seed: 1390005, window: 0, mixed: true},
		{seed: 1390006, window: 0, mixed: true, lazy: true},
		{seed: 1390007, window: 0, mixed: true},
		{seed: 1390008, window: 0, mixed: true},
		{seed: 1390009, window: 9, mixed: true},
		{seed: 1390010, window: 14, mixed: true, lazy: true},
		{seed: 1390011, window: 0, mixed: true},
		{seed: 1390012, window: 0, mixed: true, lazy: true},
	} {
		t.Run(fmt.Sprintf("seed=%d/window=%d/lazy=%v/mixed=%v", tc.seed, tc.window, tc.lazy, tc.mixed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(tc.seed))
			h := newWarmScopeHarness(t, tc.window, pillars)
			h.lazyRead = tc.lazy
			attachAt := 25 + rng.Intn(30)
			const steps = 90
			var detachedReader, detachedNil int
			withReader := func(p *storage.Patch) bool {
				if h.storeAttached() {
					return !h.lazyRead
				}
				if rng.Intn(100) < 50 || h.nilReaderWouldUseStaleBalance(p) {
					detachedReader++
					return true
				}
				detachedNil++
				return false
			}
			for step := 0; step < steps; step++ {
				if step == attachAt {
					h.idx.SetBalanceStore(h.vs)
					h.assertScopedRAM(fmt.Sprintf("step %d attach", step))
					h.assertMatchesOracle(fmt.Sprintf("step %d attach", step))
				}
				label := fmt.Sprintf("step %d", step)
				if h.height > 2 && rng.Intn(100) < 14 {
					lo := max(h.idx.BaseHeight(), 1)
					if lo < h.height {
						h.rollbackTo(lo + uint64(rng.Intn(int(h.height-lo))))
					}
				} else {
					build := func(p *storage.Patch) {
						for op := 1 + rng.Intn(4); op > 0; op-- {
							addr := users[rng.Intn(len(users))]
							switch rng.Intn(5) {
							case 0:
								rec := lup139Pillar(pillars[rng.Intn(len(pillars))], byte(1+rng.Intn(4)))
								if rng.Intn(3) == 0 {
									rec.RevokeTime = int64(2000 + h.height)
								}
								testPutPillar(t, p, rec)
							case 1:
								testPutDelegation(t, p, addr, pillars[rng.Intn(len(pillars))])
							case 2:
								testDelDelegation(p, addr)
							default:
								if rng.Intn(5) == 0 {
									testDelZnn(p, addr)
								} else {
									testPutZnn(p, addr, lupZnn(uint64(1+rng.Intn(9))*100))
								}
							}
						}
					}
					if tc.mixed {
						h.applyMode(build, withReader)
					} else {
						h.apply(build)
					}
				}
				if h.storeAttached() {
					h.assertScopedRAM(label)
				}
				h.assertMatchesOracle(label)
			}
			if !h.storeAttached() {
				t.Fatalf("store was never attached")
			}
			if tc.mixed && (detachedReader == 0 || detachedNil == 0) {
				t.Fatalf("detached history not mixed: %d reader-backed, %d nil-reader patches", detachedReader, detachedNil)
			}
		})
	}
}

// lup139MixedReaderHistory builds a detached history that mixes nil-reader and
// reader-backed patches:
//
//	h1 (nil reader): Alpha registered; A holds `initial` ZNN and -> Alpha
//	h2 (nil reader): A undelegates
//	h3 (reader):     A's balance moves to `credit`; skipped, A is not delegating
//	h4 (reader):     A -> Alpha again, loading `credit` from the pre-patch view
//
// The first attach conversion inferred h2's undelegation balance by walking
// back from the live cache, so it carried h4's loaded `credit` across h3's
// unrecorded change into h1 (Codex review of LUP-139).
func lup139MixedReaderHistory(t *testing.T, initial, credit uint64) *warmScopeHarness {
	t.Helper()
	h := newWarmScopeHarness(t, 0, []string{"Alpha"})
	h.apply(func(p *storage.Patch) {
		testPutPillar(t, p, lup139Pillar("Alpha", 1))
		if initial > 0 {
			testPutZnn(p, lup139A, lupZnn(initial))
		}
		testPutDelegation(t, p, lup139A, "Alpha")
	})
	h.apply(func(p *storage.Patch) { testDelDelegation(p, lup139A) })
	h.applyWithReader(func(p *storage.Patch) { testPutZnn(p, lup139A, lupZnn(credit)) })
	h.applyWithReader(func(p *storage.Patch) { testPutDelegation(t, p, lup139A, "Alpha") })
	if h.storeAttached() {
		t.Fatalf("mixed history must run detached")
	}
	return h
}

// TestDelegationIndexSetBalanceStoreMixedReaderHistory pins the exact Codex
// sequence (0 ZNN delegation, undelegation, reader-backed 50 credit,
// reader-backed re-delegation): h1 must report A with 0 ZNN — not 50 — from
// GetPillarBackersForFrontier, SnapshotAllBackersForFrontier and RollbackTo(1),
// both with the index still detached and after SetBalanceStore. The 100/150
// variant also checks a non-zero balance survives (the detached index lost it
// too, before undelegations always recorded their balance).
func TestDelegationIndexSetBalanceStoreMixedReaderHistory(t *testing.T) {
	for _, tc := range []struct{ initial, credit uint64 }{{0, 50}, {100, 150}} {
		for _, attach := range []bool{false, true} {
			t.Run(fmt.Sprintf("initial=%d/credit=%d/attach=%v", tc.initial, tc.credit, attach), func(t *testing.T) {
				h := lup139MixedReaderHistory(t, tc.initial, tc.credit)
				initial, credit := lupZnn(tc.initial), lupZnn(tc.credit)
				empty := map[types.Address]common.Uint256{}
				checkHistory := func(label string) {
					t.Helper()
					h.assertBackersAt(label, 1, "Alpha", map[types.Address]common.Uint256{lup139A: initial})
					h.assertBackersAt(label, 2, "Alpha", empty)
					h.assertBackersAt(label, 3, "Alpha", empty)
					h.assertBackersAt(label, 4, "Alpha", map[types.Address]common.Uint256{lup139A: credit})
					h.assertSnapshotBalanceAt(label, 1, lup139A, "Alpha", initial)
					h.assertSnapshotBalanceAt(label, 4, lup139A, "Alpha", credit)
					h.assertMatchesOracle(label)
				}
				checkHistory("detached")
				if attach {
					h.idx.SetBalanceStore(h.vs)
					h.cacheLen("attach", 1)
					h.assertScopedRAM("attach")
					checkHistory("attached")
				}

				h.rollbackTo(1)
				h.assertWeight("RollbackTo(1)", "Alpha", initial)
				h.assertBackersAt("RollbackTo(1)", 1, "Alpha", map[types.Address]common.Uint256{lup139A: initial})
				h.assertSnapshotBalanceAt("RollbackTo(1)", 1, lup139A, "Alpha", initial)
				wantCache := 0
				if tc.initial > 0 {
					wantCache = 1
				}
				h.cacheLen("RollbackTo(1)", wantCache)
				if attach {
					h.assertScopedRAM("RollbackTo(1)")
				}
				h.assertMatchesOracle("RollbackTo(1)")
			})
		}
	}
}

// TestDelegationIndexSetBalanceStoreMixedReaderInterleavings runs one scripted
// history under every nil-reader / reader-backed assignment of its patches and
// every attach point (before the first patch, after each patch, never), then
// rolls back one height at a time, checking every retained height against the
// oracle after each step. A nil-reader patch that would attach a first
// delegator from a stale cache entry is applied reader-backed instead (see
// nilReaderWouldUseStaleBalance).
func TestDelegationIndexSetBalanceStoreMixedReaderInterleavings(t *testing.T) {
	a, b := lup139A, lup139B
	script := []func(t *testing.T, p *storage.Patch){
		// h1: Alpha + Beta; A -> Alpha with 0 ZNN; B=200 -> Beta.
		func(t *testing.T, p *storage.Patch) {
			testPutPillar(t, p, lup139Pillar("Alpha", 1))
			testPutPillar(t, p, lup139Pillar("Beta", 2))
			testPutZnn(p, b, lupZnn(200))
			testPutDelegation(t, p, a, "Alpha")
			testPutDelegation(t, p, b, "Beta")
		},
		// h2: A undelegates; B 200 -> 220.
		func(t *testing.T, p *storage.Patch) {
			testDelDelegation(p, a)
			testPutZnn(p, b, lupZnn(220))
		},
		// h3: A credited 50 while not delegating; B undelegates.
		func(t *testing.T, p *storage.Patch) {
			testPutZnn(p, a, lupZnn(50))
			testDelDelegation(p, b)
		},
		// h4: A -> Alpha again; B credited 300 while not delegating.
		func(t *testing.T, p *storage.Patch) {
			testPutDelegation(t, p, a, "Alpha")
			testPutZnn(p, b, lupZnn(300))
		},
		// h5: A 50 -> 70; B -> Alpha.
		func(t *testing.T, p *storage.Patch) {
			testPutZnn(p, a, lupZnn(70))
			testPutDelegation(t, p, b, "Alpha")
		},
		// h6: A undelegates and A 70 -> 90 in one block; B moves to Beta.
		func(t *testing.T, p *storage.Patch) {
			testDelDelegation(p, a)
			testPutZnn(p, a, lupZnn(90))
			testPutDelegation(t, p, b, "Beta")
		},
	}
	n := len(script)
	for mask := 0; mask < 1<<n; mask++ {
		for attachAfter := 0; attachAfter <= n+1; attachAfter++ { // n+1: never attach
			t.Run(fmt.Sprintf("readers=%0*b/attachAfter=%d", n, mask, attachAfter), func(t *testing.T) {
				h := newWarmScopeHarness(t, 0, []string{"Alpha", "Beta"})
				check := func(label string) {
					t.Helper()
					if h.storeAttached() {
						h.assertScopedRAM(label)
					}
					h.assertMatchesOracle(label)
				}
				if attachAfter == 0 {
					h.idx.SetBalanceStore(h.vs)
				}
				for i, step := range script {
					h.applyMode(func(p *storage.Patch) { step(t, p) }, func(p *storage.Patch) bool {
						if h.storeAttached() {
							return true
						}
						return mask&(1<<i) != 0 || h.nilReaderWouldUseStaleBalance(p)
					})
					check(fmt.Sprintf("h%d", i+1))
					if i+1 == attachAfter {
						h.idx.SetBalanceStore(h.vs)
						check(fmt.Sprintf("attach after h%d", i+1))
					}
				}
				for target := uint64(n - 1); target >= 1; target-- {
					h.rollbackTo(target)
					check(fmt.Sprintf("RollbackTo(%d)", target))
				}
			})
		}
	}
}

var errLup139InjectedRead = errors.New("lup139: injected balance read failure")

// lup139FailingReader serves the wrapped reader but fails the lookup of one
// key, like an I/O error in the middle of a patch.
type lup139FailingReader struct {
	storage.KVReader
	failKey []byte
}

func (r lup139FailingReader) Get(key []byte) ([]byte, io.Closer, error) {
	if bytes.Equal(key, r.failKey) {
		return nil, nil, errLup139InjectedRead
	}
	return r.KVReader.Get(key)
}

// TestDelegationIndexFailedReaderPatchKeepsCachedBalance: an unscoped
// undelegation leaves A's 100 ZNN cached; a reader-backed patch then
// first-delegates A (replacing that entry with the store balance, or evicting
// it on a zero load) and fails afterwards — on a later balance lookup, or on
// A's own weight overflow. The failed patch must leave znnBalances, and every
// historical read, exactly as they were.
func TestDelegationIndexFailedReaderPatchKeepsCachedBalance(t *testing.T) {
	for _, tc := range []struct {
		name     string
		storeBal uint64
		overflow bool
	}{
		{name: "later-load-fails/nonzero-load", storeBal: 120},
		{name: "later-load-fails/zero-load", storeBal: 0},
		{name: "own-weight-overflow", storeBal: 120, overflow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWarmScopeHarness(t, 0, []string{"Alpha"})
			// C nearly fills Alpha's weight in the overflow case, so A's
			// 120 ZNN cannot be added back.
			bigC, _ := common.MaxUint256().Sub(lupZnn(110))
			wantH1 := map[types.Address]common.Uint256{lup139A: lupZnn(100)}
			wantH3 := map[types.Address]common.Uint256{}
			wantWeight := lupZnn(100)
			if tc.overflow {
				wantH1[lup139C] = bigC
				wantH3[lup139C] = bigC
				wantWeight, _ = bigC.Add(lupZnn(100))
			}
			// h1 (nil reader): A=100 -> Alpha.
			h.apply(func(p *storage.Patch) {
				testPutPillar(t, p, lup139Pillar("Alpha", 1))
				testPutZnn(p, lup139A, lupZnn(100))
				testPutDelegation(t, p, lup139A, "Alpha")
				if tc.overflow {
					testPutZnn(p, lup139C, bigC)
					testPutDelegation(t, p, lup139C, "Alpha")
				}
			})
			// h2 (nil reader): A undelegates; its 100 ZNN stays cached.
			h.apply(func(p *storage.Patch) { testDelDelegation(p, lup139A) })
			// h3 (reader): A's store balance moves; skipped, A is not delegating.
			h.applyWithReader(func(p *storage.Patch) {
				if tc.storeBal == 0 {
					testDelZnn(p, lup139A)
				} else {
					testPutZnn(p, lup139A, lupZnn(tc.storeBal))
				}
			})
			cachedA := func() (common.Uint256, bool) {
				h.idx.mu.RLock()
				defer h.idx.mu.RUnlock()
				v, ok := h.idx.znnBalances[lup139A]
				return v, ok
			}
			if v, ok := cachedA(); !ok || v != lupZnn(100) {
				t.Fatalf("setup: A cached = (%s, %v), want (100, true)", v, ok)
			}
			cacheBefore := h.idx.ZnnBalanceCacheLen()

			p := storage.NewPatch()
			testPutDelegation(t, p, lup139A, "Alpha")
			pre := h.vs.AcquireView()
			if pre == nil {
				t.Fatalf("vs.AcquireView returned nil")
			}
			defer pre.Release()
			var r storage.KVReader = pre
			wantErr := ErrDelegationWeightOverflow
			if !tc.overflow {
				// B's first delegation applies after A's and its load fails.
				testPutDelegation(t, p, lup139B, "Alpha")
				kA, kB := NomDelegationInfoKey(lup139A), NomDelegationInfoKey(lup139B)
				if bytes.Compare(kA[:], kB[:]) >= 0 {
					t.Fatalf("A's delegation key must sort before B's")
				}
				zB := NomZnnBalanceKey(lup139B)
				r = lup139FailingReader{KVReader: pre, failKey: zB[:]}
				wantErr = errLup139InjectedRead
			}
			testPutFrontier(p, 4, testDelMomHash(4, h.salt))
			if err := h.idx.ApplyPatchWithReader(4, p, r); !errors.Is(err, wantErr) {
				t.Fatalf("failing ApplyPatchWithReader err = %v, want %v", err, wantErr)
			}

			if got := h.idx.Height(); got != 3 {
				t.Fatalf("failed patch moved Height to %d, want 3", got)
			}
			if v, ok := cachedA(); !ok || v != lupZnn(100) {
				t.Fatalf("failed patch left A cached = (%s, %v), want (100, true)", v, ok)
			}
			h.cacheLen("failed patch", cacheBefore)
			h.assertBackersAt("failed patch", 1, "Alpha", wantH1)
			h.assertBackersAt("failed patch", 3, "Alpha", wantH3)
			h.assertSnapshotBalanceAt("failed patch", 1, lup139A, "Alpha", lupZnn(100))
			h.assertMatchesOracle("failed patch")

			h.rollbackTo(1)
			h.assertWeight("RollbackTo(1)", "Alpha", wantWeight)
			h.assertMatchesOracle("RollbackTo(1)")
		})
	}
}

// lup139ScopedRebuildStore commits one height holding Alpha, 200 non-delegating
// ZNN holders, two funded delegators (1000 and 2000 ZNN) and one delegator
// without ZNN.
func lup139ScopedRebuildStore(t *testing.T) *storage.VersionedStore {
	t.Helper()
	eng := storage.NewMemEngine()
	t.Cleanup(func() { _ = eng.Close() })
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })
	p := storage.NewPatch()
	testPutPillar(t, p, lup139Pillar("Alpha", 1))
	for i := uint32(0); i < 200; i++ {
		testPutZnn(p, testDelAddr(0x41, i), lupZnn(uint64(i+1)*10))
	}
	d1, d2, d3 := testDelAddr(0x42, 1), testDelAddr(0x42, 2), testDelAddr(0x42, 3)
	testPutZnn(p, d1, lupZnn(1_000))
	testPutZnn(p, d2, lupZnn(2_000))
	testPutDelegation(t, p, d1, "Alpha")
	testPutDelegation(t, p, d2, "Alpha")
	testPutDelegation(t, p, d3, "Alpha")
	testPutFrontier(p, 1, testDelMomHash(1, 1))
	if err := vs.Add(1, testDelMomHash(1, 1), p); err != nil {
		t.Fatalf("vs.Add: %v", err)
	}
	return vs
}

func assertLup139ScopedRebuild(t *testing.T, label string, vs *storage.VersionedStore, idx *DelegationIndex) {
	t.Helper()
	idx.mu.RLock()
	attached := idx.balanceStore != nil
	idx.mu.RUnlock()
	if !attached {
		t.Fatalf("%s: no balance store attached", label)
	}
	if got := idx.ZnnBalanceCacheLen(); got != 2 {
		t.Fatalf("%s: ZnnBalanceCacheLen = %d, want 2 (the funded delegators only)", label, got)
	}
	if got := idx.BackerCount(); got != 3 {
		t.Fatalf("%s: BackerCount = %d, want 3", label, got)
	}
	verifyIndexMatchesFullScan(t, label, vs, idx, []string{"Alpha"})
}

// lup139RebuildHookReader runs onBalanceScan once, right before a rebuild
// starts its [0x08] balance scan: after the rebuild sampled whether a store is
// attached, while it holds no lock.
type lup139RebuildHookReader struct {
	storage.KVReader
	onBalanceScan func()
}

func (r *lup139RebuildHookReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if fn := r.onBalanceScan; fn != nil && len(lower) == 1 && lower[0] == PrefixMomentumZnnBalance {
		r.onBalanceScan = nil
		fn()
	}
	return r.KVReader.NewIter(lower, upper)
}

// TestDelegationIndexRebuildRacingSetBalanceStoreStaysScoped attaches the store
// while an unscoped rebuild is mid-scan. Publishing the rebuilt state must not
// undo the attach's pruning by caching every non-delegator again.
func TestDelegationIndexRebuildRacingSetBalanceStoreStaysScoped(t *testing.T) {
	vs := lup139ScopedRebuildStore(t)
	idx := NewDelegationIndex()
	view := vs.AcquireView()
	if view == nil {
		t.Fatalf("vs.AcquireView returned nil")
	}
	defer view.Release()
	fired := false
	r := &lup139RebuildHookReader{KVReader: view, onBalanceScan: func() {
		fired = true
		idx.SetBalanceStore(vs)
	}}
	if err := idx.RebuildFromReader(r, view.Height); err != nil {
		t.Fatalf("RebuildFromReader: %v", err)
	}
	if !fired {
		t.Fatalf("hook never ran: the rebuild did not scan [0x08] unscoped")
	}
	assertLup139ScopedRebuild(t, "attach during unscoped scan", vs, idx)
}

// TestDelegationIndexRebuildConcurrentSetBalanceStore races RebuildFromStore
// against SetBalanceStore (run it with -race): whichever wins, the published
// cache must end up scoped to delegators.
func TestDelegationIndexRebuildConcurrentSetBalanceStore(t *testing.T) {
	vs := lup139ScopedRebuildStore(t)
	for i := 0; i < 64; i++ {
		idx := NewDelegationIndex()
		view := vs.AcquireView()
		if view == nil {
			t.Fatalf("vs.AcquireView returned nil")
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var rebuildErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			rebuildErr = idx.RebuildFromStore(view)
		}()
		go func() {
			defer wg.Done()
			<-start
			idx.SetBalanceStore(vs)
		}()
		close(start)
		wg.Wait()
		view.Release()
		if rebuildErr != nil {
			t.Fatalf("iteration %d: RebuildFromStore: %v", i, rebuildErr)
		}
		assertLup139ScopedRebuild(t, fmt.Sprintf("iteration %d", i), vs, idx)
	}
}

// cloneUndoHistory deep-copies an undo history for later comparison.
func cloneUndoHistory(hist []delegationUndoBlock) []delegationUndoBlock {
	out := make([]delegationUndoBlock, len(hist))
	for i, blk := range hist {
		out[i] = delegationUndoBlock{height: blk.height, changes: append([]delegationUndoEntry(nil), blk.changes...)}
	}
	return out
}

// TestDelegationStageDoesNotAliasUndoHistory: a DelegationStage (the private
// copy CommitCoalescedBatch applies a batch to, #76) must own its undo records.
// SetBalanceStore rewrites and compacts the live index's retained undo blocks
// in place (scopeRetainedHistoryLocked, LUP-139), so a stage sharing their
// backing arrays would have its history rewritten under it and Publish would
// install blocks whose lengths no longer match their contents.
func TestDelegationStageDoesNotAliasUndoHistory(t *testing.T) {
	h := warmUnscoped(t, 64)
	stage, err := h.idx.BeginStage(h.idx.Identifier())
	if err != nil {
		t.Fatalf("BeginStage: %v", err)
	}
	liveBefore := cloneUndoHistory(h.idx.history)
	want := cloneUndoHistory(stage.work.history)
	if !reflect.DeepEqual(want, liveBefore) {
		t.Fatalf("stage undo history differs from the live index at BeginStage")
	}
	for i := range stage.work.history {
		live, staged := h.idx.history[i].changes, stage.work.history[i].changes
		if len(live) > 0 && &live[0] == &staged[0] {
			t.Fatalf("stage undo block at height %d shares its backing array with the live index", h.idx.history[i].height)
		}
	}

	// Scoping the live index rewrites its retained undo records in place.
	h.idx.SetBalanceStore(h.vs)
	if reflect.DeepEqual(cloneUndoHistory(h.idx.history), liveBefore) {
		t.Fatalf("SetBalanceStore did not rewrite the live undo history: the test no longer exercises in-place scoping")
	}
	if !reflect.DeepEqual(stage.work.history, want) {
		t.Fatalf("the stage's undo history changed when the live index scoped its own:\n got %+v\nwant %+v", stage.work.history, want)
	}
}
