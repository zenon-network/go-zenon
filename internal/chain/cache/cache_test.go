package cache

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func makeAddr(id byte) types.Address {
	var a types.Address
	a[0] = 0x00
	a[19] = id
	return a
}

func makeHash(v uint64) types.Hash {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], v)
	return types.NewHash(buf[:])
}

func u256Bytes32(v uint64) []byte {
	b := common.FromUint64(v).ToBytes32()
	return b[:]
}

// compactTrackingEngine wraps storage.MemEngine to count exact Compact() and batch Commit() calls.
type compactTrackingEngine struct {
	*storage.MemEngine
	compactions atomic.Int64
	commits     atomic.Int64
}

type trackingCacheBatch struct {
	storage.KVBatch
	parent *compactTrackingEngine
}

func newCompactTrackingEngine() *compactTrackingEngine {
	return &compactTrackingEngine{MemEngine: storage.NewMemEngine()}
}

func (e *compactTrackingEngine) NewBatch() storage.KVBatch {
	return &trackingCacheBatch{KVBatch: e.MemEngine.NewBatch(), parent: e}
}

func (b *trackingCacheBatch) Commit(sync bool) error {
	b.parent.commits.Add(1)
	return b.KVBatch.Commit(sync)
}

func (e *compactTrackingEngine) Compact(start, end []byte) error {
	e.compactions.Add(1)
	return e.MemEngine.Compact(start, end)
}

// mockMomentumSource implements MomentumSource for deterministic Init() tests.
type mockMomentumSource struct {
	hashes  map[uint64]types.Hash
	patches map[uint64]*storage.Patch
	height  uint64
}

func newMockMomentumSource() *mockMomentumSource {
	return &mockMomentumSource{
		hashes:  make(map[uint64]types.Hash),
		patches: make(map[uint64]*storage.Patch),
	}
}

func (m *mockMomentumSource) Append(hash types.Hash, patch *storage.Patch) uint64 {
	m.height++
	m.hashes[m.height] = hash
	if patch == nil {
		patch = storage.NewPatch()
	}
	m.patches[m.height] = patch.Clone()
	return m.height
}

func (m *mockMomentumSource) FrontierHeight() uint64 {
	return m.height
}

func (m *mockMomentumSource) HashAtHeight(height uint64) (types.Hash, error) {
	if height == 0 {
		return types.ZeroHash, nil
	}
	h, ok := m.hashes[height]
	if !ok {
		return types.ZeroHash, storage.ErrNotFound
	}
	return h, nil
}

func (m *mockMomentumSource) ForwardPatchAtHeight(height uint64) (*storage.Patch, error) {
	p, ok := m.patches[height]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return p.Clone(), nil
}

// -----------------------------------------------------------------------------
// 1. Extractor, findValue (<= targetHeight), Delete zero-marker & Pop recovery
// -----------------------------------------------------------------------------

func TestChainCacheFindValueDeleteMarkerAndPop(t *testing.T) {
	t.Parallel()

	eng := newCompactTrackingEngine()
	defer eng.Close()
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	alice := makeAddr(1)
	bob := makeAddr(2)
	sporkA := makeHash(9001)
	sporkB := makeHash(9002)

	// Height 1: Alice gets 50 QSR fused, 21000 ChainPlasma; SporkA created; unrelated nom key ignored.
	p1 := storage.NewPatch()
	qAlice := NomBeneficiaryQsrKey(alice)
	pAlice := NomChainPlasmaKey(alice)
	sKeyA := NomSporkKey(sporkA)
	p1.Put(qAlice[:], u256Bytes32(50_00000000))
	p1.Put(pAlice[:], u256Bytes32(21_000))
	p1.Put(sKeyA[:], []byte("spork-a-v1"))
	p1.Put([]byte{0x09, 0x01, 0x02}, []byte("unrelated-ignored"))
	if err := cc.Add(1, makeHash(1), p1); err != nil {
		t.Fatalf("Add(1): %v", err)
	}

	// Height 2: empty patch.
	if err := cc.Add(2, makeHash(2), storage.NewPatch()); err != nil {
		t.Fatalf("Add(2): %v", err)
	}

	// Height 3: Alice fused QSR increased to 120 QSR; Bob gets 30 QSR; SporkA activated (v2); SporkB created.
	p3 := storage.NewPatch()
	qBob := NomBeneficiaryQsrKey(bob)
	sKeyB := NomSporkKey(sporkB)
	p3.Put(qAlice[:], u256Bytes32(120_00000000))
	p3.Put(qBob[:], u256Bytes32(30_00000000))
	p3.Put(sKeyA[:], []byte("spork-a-v2"))
	p3.Put(sKeyB[:], []byte("spork-b-v1"))
	if err := cc.Add(3, makeHash(3), p3); err != nil {
		t.Fatalf("Add(3): %v", err)
	}

	// Height 4: Alice cancels ALL fusions -> nom Delete(PlasmaContract 0x02||alice)!
	// cacheExtractor.Delete MUST write a present empty-slice zero-marker at height 4!
	// Also test deleting SporkB and zeroing Alice's ChainPlasma via Delete.
	p4 := storage.NewPatch()
	p4.Delete(qAlice[:])
	p4.Delete(pAlice[:])
	p4.Delete(sKeyB[:])
	if err := cc.Add(4, makeHash(4), p4); err != nil {
		t.Fatalf("Add(4): %v", err)
	}

	// Query exact historical heights (cache_find_returns_higher_height & delete zero-marker!).
	checkQsr := func(addr types.Address, h, want uint64) {
		t.Helper()
		got, err := cc.GetBeneficiaryFusedQsr(addr, h)
		if err != nil {
			t.Fatalf("GetBeneficiaryFusedQsr(h=%d): %v", h, err)
		}
		if got != common.FromUint64(want) {
			t.Fatalf("GetBeneficiaryFusedQsr(h=%d) = %s, want %d", h, got.String(), want)
		}
	}

	checkQsr(alice, 0, 0)              // before any entry -> 0 (never returns height 1!)
	checkQsr(alice, 1, 50_00000000)    // exact height 1
	checkQsr(alice, 2, 50_00000000)    // between 1 and 3 -> returns height 1 (never height 3!)
	checkQsr(alice, 3, 120_00000000)   // exact height 3
	checkQsr(alice, 4, 0)              // Delete zero-marker at height 4 MUST override height 3!
	checkQsr(alice, 999, 0)            // future height still hits height-4 zero-marker!
	checkQsr(alice, math.MaxUint64, 0) // MaxUint64 boundary!

	// Bob untouched by Alice's Delete.
	checkQsr(bob, 2, 0)
	checkQsr(bob, 3, 30_00000000)
	checkQsr(bob, 4, 30_00000000)

	// ChainPlasma historical + Delete zero-marker.
	if cp, err := cc.GetChainPlasma(alice, 3); err != nil || cp != common.FromUint64(21_000) {
		t.Fatalf("ChainPlasma(alice, 3) = (%s, %v), want 21000", cp.String(), err)
	}
	if cp, err := cc.GetChainPlasma(alice, 4); err != nil || !cp.IsZero() {
		t.Fatalf("ChainPlasma(alice, 4) = (%s, %v), want 0", cp.String(), err)
	}

	// Spork historical reads & GetAllSporksRaw.
	if raw, ok, err := cc.GetSporkRaw(sporkA, 2); err != nil || !ok || string(raw) != "spork-a-v1" {
		t.Fatalf("GetSporkRaw(A, 2) = (%q, %v, %v)", raw, ok, err)
	}
	if raw, ok, err := cc.GetSporkRaw(sporkA, 4); err != nil || !ok || string(raw) != "spork-a-v2" {
		t.Fatalf("GetSporkRaw(A, 4) = (%q, %v, %v)", raw, ok, err)
	}
	if raw, ok, err := cc.GetSporkRaw(sporkB, 3); err != nil || !ok || string(raw) != "spork-b-v1" {
		t.Fatalf("GetSporkRaw(B, 3) = (%q, %v, %v)", raw, ok, err)
	}
	if raw, ok, err := cc.GetSporkRaw(sporkB, 4); err != nil || ok || raw != nil {
		t.Fatalf("GetSporkRaw(B, 4) after delete marker = (%q, %v, %v), want absent", raw, ok, err)
	}

	allAt3, err := cc.GetAllSporksRaw(3)
	if err != nil || len(allAt3) != 2 || string(allAt3[sporkA]) != "spork-a-v2" || string(allAt3[sporkB]) != "spork-b-v1" {
		t.Fatalf("GetAllSporksRaw(3) = (%v, %v)", allAt3, err)
	}
	allAt4, err := cc.GetAllSporksRaw(4)
	if err != nil || len(allAt4) != 1 || string(allAt4[sporkA]) != "spork-a-v2" {
		t.Fatalf("GetAllSporksRaw(4) = (%v, %v)", allAt4, err)
	}

	// Pop height 4 -> removes height-4 delete markers so Alice reverts to 120 QSR / 21000 plasma and SporkB returns!
	if err := cc.Pop(); err != nil {
		t.Fatalf("Pop(4->3): %v", err)
	}
	checkQsr(alice, 4, 120_00000000)
	if cp, err := cc.GetChainPlasma(alice, 4); err != nil || cp != common.FromUint64(21_000) {
		t.Fatalf("ChainPlasma(alice, 4) after Pop = (%s, %v), want 21000", cp.String(), err)
	}
	if raw, ok, err := cc.GetSporkRaw(sporkB, 4); err != nil || !ok || string(raw) != "spork-b-v1" {
		t.Fatalf("GetSporkRaw(B, 4) after Pop = (%q, %v, %v), want spork-b-v1", raw, ok, err)
	}

	// Reject malformed non-32B nom amount value cleanly.
	badPatch := storage.NewPatch()
	badPatch.Put(qAlice[:], []byte{0x01, 0x02})
	if err := cc.Add(4, makeHash(44), badPatch); !errors.Is(err, ErrInvalidNomValue) {
		t.Fatalf("Add with malformed 2-byte amount = %v, want ErrInvalidNomValue", err)
	}

	// Put(32 zero bytes) also writes present empty-slice zero-marker overriding older non-zero value!
	zeroPatch := storage.NewPatch()
	zeroPatch.Put(qAlice[:], u256Bytes32(0))
	if err := cc.Add(4, makeHash(45), zeroPatch); err != nil {
		t.Fatalf("Add(4, zero32): %v", err)
	}
	checkQsr(alice, 4, 0)
	checkQsr(alice, 3, 120_00000000)

	// Nil constructor / Init guards and closed-store errors.
	if _, err := NewChainCache(nil); !errors.Is(err, ErrNilEngine) {
		t.Fatalf("NewChainCache(nil) = %v, want ErrNilEngine", err)
	}
	if _, err := cc.Init(nil); !errors.Is(err, ErrNilSource) {
		t.Fatalf("Init(nil) = %v, want ErrNilSource", err)
	}
	if err := cc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := cc.GetBeneficiaryFusedQsr(alice, 4); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("Get after Close = %v, want ErrClosed", err)
	}
	if err := cc.PruneAccountCache(alice, 4); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("PruneAccountCache after Close = %v, want ErrClosed", err)
	}
}

// -----------------------------------------------------------------------------
// 2. Baseline-Preserving Pruning (pruneAccountCache: keys[:len(keys)-1])
// -----------------------------------------------------------------------------

func TestChainCachePruneAccountCachePreservesBaseline(t *testing.T) {
	t.Parallel()

	eng := newCompactTrackingEngine()
	defer eng.Close()
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	alice := makeAddr(10)
	bob := makeAddr(20)
	qAlice := NomBeneficiaryQsrKey(alice)
	pAlice := NomChainPlasmaKey(alice)
	qBob := NomBeneficiaryQsrKey(bob)

	// Write entries at heights 1, 3, 5, 8 for Alice and heights 1, 2, 4 for Bob.
	updates := map[uint64]struct {
		aliceQsr, alicePlasma, bobQsr uint64
	}{
		1: {10, 100, 500},
		2: {0, 0, 600},
		3: {20, 200, 0},
		4: {0, 0, 700},
		5: {30, 300, 0},
		8: {40, 400, 0},
	}
	for h := uint64(1); h <= 8; h++ {
		p := storage.NewPatch()
		if u, ok := updates[h]; ok {
			if u.aliceQsr > 0 {
				p.Put(qAlice[:], u256Bytes32(u.aliceQsr))
				p.Put(pAlice[:], u256Bytes32(u.alicePlasma))
			}
			if u.bobQsr > 0 {
				p.Put(qBob[:], u256Bytes32(u.bobQsr))
			}
		}
		if err := cc.Add(h, makeHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}

	// Prune Alice at ackHeight=6:
	//   keys <= 6 are {1, 3, 5} -> {1, 3} deleted immediately (even at curH=8 <= 100!),
	//   baseline {5} MUST BE PRESERVED, {8} untouched!
	//   Bob's keys {1, 2, 4} MUST BE COMPLETELY UNTOUCHED!
	if err := cc.PruneAccountCache(alice, 6); err != nil {
		t.Fatalf("PruneAccountCache(alice, 6): %v", err)
	}

	// Baseline at height 5 must serve queries for heights 5, 6, 7!
	for _, h := range []uint64{5, 6, 7} {
		q, err := cc.GetBeneficiaryFusedQsr(alice, h)
		if err != nil || q != common.FromUint64(30) {
			t.Fatalf("alice QSR at h=%d after prune = (%s, %v), want 30 (baseline h=5)", h, q.String(), err)
		}
		cp, err := cc.GetChainPlasma(alice, h)
		if err != nil || cp != common.FromUint64(300) {
			t.Fatalf("alice ChainPlasma at h=%d after prune = (%s, %v), want 300", h, cp.String(), err)
		}
	}
	// Newer entry at height 8 must remain intact!
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 8); err != nil || q != common.FromUint64(40) {
		t.Fatalf("alice QSR at h=8 after prune = (%s, %v), want 40", q.String(), err)
	}
	// Pruned entries {1, 3} must actually be physically deleted (querying h=3 now returns 0).
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 3); err != nil || !q.IsZero() {
		t.Fatalf("alice QSR at pruned h=3 = (%s, %v), want 0", q.String(), err)
	}

	// Pruning again at ackHeight=6 when only 1 key <= 6 remains ({5}) MUST be a no-op!
	if err := cc.PruneAccountCache(alice, 6); err != nil {
		t.Fatalf("second PruneAccountCache(alice, 6): %v", err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 6); err != nil || q != common.FromUint64(30) {
		t.Fatalf("second prune deleted baseline h=5! got (%s, %v), want 30", q.String(), err)
	}

	// Bob's older unpruned entries {1, 2, 4} MUST remain completely intact!
	for _, tc := range [][2]uint64{{1, 500}, {2, 600}, {4, 700}} {
		if q, err := cc.GetBeneficiaryFusedQsr(bob, tc[0]); err != nil || q != common.FromUint64(tc[1]) {
			t.Fatalf("bob QSR at h=%d disturbed by alice prune: (%s, %v), want %d", tc[0], q.String(), err, tc[1])
		}
	}
}

// -----------------------------------------------------------------------------
// 3. Startup Init(): fresh backfill, fast-forward, <=100 rollback, >100 wipe,
//    single post-backfill Compact() (PR #344)
// -----------------------------------------------------------------------------

func TestChainCacheInitBackfillRollbackWipeAndCompact(t *testing.T) {
	t.Parallel()

	alice := makeAddr(1)
	qAlice := NomBeneficiaryQsrKey(alice)

	makeSrcPatch := func(val uint64) *storage.Patch {
		p := storage.NewPatch()
		p.Put(qAlice[:], u256Bytes32(val))
		return p
	}

	// Case 1: Fresh cache (height 0) backfills 1..15 and compacts ONCE.
	src := newMockMomentumSource()
	for h := uint64(1); h <= 15; h++ {
		src.Append(makeHash(h), makeSrcPatch(h*100))
	}

	eng := newCompactTrackingEngine()
	defer eng.Close()
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	backfilled, err := cc.Init(src)
	if err != nil {
		t.Fatalf("Init(fresh): %v", err)
	}
	if backfilled != 15 || cc.Height() != 15 || cc.Hash() != makeHash(15) {
		t.Fatalf("Init(fresh): backfilled=%d height=%d hash=%s", backfilled, cc.Height(), cc.Hash())
	}
	if got := eng.compactions.Load(); got != 1 {
		t.Fatalf("expected exactly 1 Compact() after fresh backfill, got %d", got)
	}

	// Case 2: Already synced -> backfilled=0, NO extra Compact()!
	backfilled, err = cc.Init(src)
	if err != nil || backfilled != 0 {
		t.Fatalf("Init(synced): backfilled=%d err=%v", backfilled, err)
	}
	if got := eng.compactions.Load(); got != 1 {
		t.Fatalf("Init(synced) should not call Compact(), count=%d", got)
	}

	// Case 3: Fast-forward 15 -> 25 -> backfilled=10, 1 more Compact().
	for h := uint64(16); h <= 25; h++ {
		src.Append(makeHash(h), makeSrcPatch(h*100))
	}
	backfilled, err = cc.Init(src)
	if err != nil || backfilled != 10 || cc.Height() != 25 {
		t.Fatalf("Init(fast-forward): backfilled=%d height=%d err=%v", backfilled, cc.Height(), err)
	}
	if got := eng.compactions.Load(); got != 2 {
		t.Fatalf("expected compaction count=2, got %d", got)
	}

	// Case 4: Fork within RollbackCacheSize (reorg at height 20: cache has 25, src forks at 21..27).
	forkSrc := newMockMomentumSource()
	for h := uint64(1); h <= 20; h++ {
		forkSrc.Append(makeHash(h), makeSrcPatch(h*100))
	}
	for h := uint64(21); h <= 27; h++ {
		forkSrc.Append(makeHash(1000+h), makeSrcPatch(9000+h))
	}
	backfilled, err = cc.Init(forkSrc)
	if err != nil || backfilled != 7 || cc.Height() != 27 || cc.Hash() != makeHash(1027) {
		t.Fatalf("Init(<=100 fork): backfilled=%d height=%d hash=%s err=%v", backfilled, cc.Height(), cc.Hash(), err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 21); err != nil || q != common.FromUint64(9021) {
		t.Fatalf("fork value at h=21 = (%s, %v), want 9021", q.String(), err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 20); err != nil || q != common.FromUint64(2000) {
		t.Fatalf("common ancestor value at h=20 = (%s, %v), want 2000", q.String(), err)
	}
	if got := eng.compactions.Load(); got != 3 {
		t.Fatalf("expected compaction count=3, got %d", got)
	}

	// Case 5: Cache ahead of src (same chain) -> PopTo(22), backfilled=0, NO extra Compact().
	shortSrc := newMockMomentumSource()
	for h := uint64(1); h <= 20; h++ {
		shortSrc.Append(makeHash(h), makeSrcPatch(h*100))
	}
	for h := uint64(21); h <= 22; h++ {
		shortSrc.Append(makeHash(1000+h), makeSrcPatch(9000+h))
	}
	backfilled, err = cc.Init(shortSrc)
	if err != nil || backfilled != 0 || cc.Height() != 22 || cc.Hash() != makeHash(1022) {
		t.Fatalf("Init(cache ahead): backfilled=%d height=%d hash=%s err=%v", backfilled, cc.Height(), cc.Hash(), err)
	}
	if got := eng.compactions.Load(); got != 3 {
		t.Fatalf("Init(pop only) should not call Compact(), count=%d", got)
	}

	// Case 6: Exact boundary 100-height rollback vs 101-height divergence wipe!
	engDeep := newCompactTrackingEngine()
	defer engDeep.Close()
	ccDeep, err := NewChainCache(engDeep)
	if err != nil {
		t.Fatalf("NewChainCache(deep): %v", err)
	}
	defer ccDeep.Close()

	// Build cache on branch A for heights 1..105.
	srcA := newMockMomentumSource()
	for h := uint64(1); h <= 105; h++ {
		srcA.Append(makeHash(h), makeSrcPatch(h))
	}
	if _, err := ccDeep.Init(srcA); err != nil {
		t.Fatalf("Init(srcA): %v", err)
	}

	// Branch B diverges at height 6 (common ancestor = 5 -> exactly 100 rollbacks: 105 -> 5!).
	srcB := newMockMomentumSource()
	for h := uint64(1); h <= 5; h++ {
		srcB.Append(makeHash(h), makeSrcPatch(h))
	}
	for h := uint64(6); h <= 105; h++ {
		srcB.Append(makeHash(5000+h), makeSrcPatch(5000+h))
	}
	bf100, err := ccDeep.Init(srcB)
	if err != nil || bf100 != 100 || ccDeep.Height() != 105 || ccDeep.Hash() != makeHash(5105) {
		t.Fatalf("Init(exact 100 rollback): backfilled=%d height=%d hash=%s err=%v", bf100, ccDeep.Height(), ccDeep.Hash(), err)
	}
	if q, err := ccDeep.GetBeneficiaryFusedQsr(alice, 6); err != nil || q != common.FromUint64(5006) {
		t.Fatalf("branchB value at h=6 = (%s, %v), want 5006", q.String(), err)
	}

	// Branch C diverges at height 5 (common ancestor = 4 -> 101 rollbacks > RollbackCacheSize=100 -> FULL WIPE + REBUILD!).
	srcC := newMockMomentumSource()
	for h := uint64(1); h <= 4; h++ {
		srcC.Append(makeHash(h), makeSrcPatch(h))
	}
	for h := uint64(5); h <= 105; h++ {
		srcC.Append(makeHash(8000+h), makeSrcPatch(8000+h))
	}
	bfWipe, err := ccDeep.Init(srcC)
	if err != nil || bfWipe != 105 || ccDeep.Height() != 105 || ccDeep.Hash() != makeHash(8105) {
		t.Fatalf("Init(>100 divergence wipe): backfilled=%d height=%d hash=%s err=%v", bfWipe, ccDeep.Height(), ccDeep.Hash(), err)
	}
	if q, err := ccDeep.GetBeneficiaryFusedQsr(alice, 5); err != nil || q != common.FromUint64(8005) {
		t.Fatalf("branchC value at h=5 after wipe = (%s, %v), want 8005", q.String(), err)
	}
	if q, err := ccDeep.GetBeneficiaryFusedQsr(alice, 4); err != nil || q != common.FromUint64(4) {
		t.Fatalf("branchC value at h=4 after wipe = (%s, %v), want 4", q.String(), err)
	}
}

// -----------------------------------------------------------------------------
// 4. Concurrent readers racing against Add / Pop / PruneAccountCache (-race)
// -----------------------------------------------------------------------------

func TestChainCacheConcurrentReadersRacingMutations(t *testing.T) {
	t.Parallel()

	eng := newCompactTrackingEngine()
	defer eng.Close()
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	alice := makeAddr(1)
	sporkID := makeHash(777)
	qAlice := NomBeneficiaryQsrKey(alice)
	pAlice := NomChainPlasmaKey(alice)
	sKey := NomSporkKey(sporkID)

	seed := func(h uint64) *storage.Patch {
		p := storage.NewPatch()
		p.Put(qAlice[:], u256Bytes32(h*10))
		p.Put(pAlice[:], u256Bytes32(h*100))
		p.Put(sKey[:], []byte{byte(h)})
		return p
	}
	if err := cc.Add(1, makeHash(1), seed(1)); err != nil {
		t.Fatalf("Add(1): %v", err)
	}

	stop := make(chan struct{})
	errCh := make(chan error, 16)
	var wg sync.WaitGroup

	for r := 0; r < 16; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					h := cc.Height()
					if h == 0 {
						continue
					}
					if _, err := cc.GetBeneficiaryFusedQsr(alice, h); err != nil {
						errCh <- err
						return
					}
					if _, err := cc.GetChainPlasma(alice, h); err != nil {
						errCh <- err
						return
					}
					if _, _, err := cc.GetSporkRaw(sporkID, h); err != nil {
						errCh <- err
						return
					}
					if _, err := cc.GetAllSporksRaw(h); err != nil {
						errCh <- err
						return
					}
				}
			}
		}()
	}

	curH := uint64(1)
	for round := 0; round < 25; round++ {
		for i := 0; i < 4; i++ {
			curH++
			if err := cc.Add(curH, makeHash(curH), seed(curH)); err != nil {
				t.Fatalf("Add(%d): %v", curH, err)
			}
		}
		if err := cc.PruneAccountCache(alice, curH-2); err != nil {
			t.Fatalf("PruneAccountCache(%d): %v", curH-2, err)
		}
		if err := cc.Pop(); err != nil {
			t.Fatalf("Pop(%d): %v", curH, err)
		}
		curH--
	}

	close(stop)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Verify Spork key value round-tripped cleanly at final frontier height.
	raw, ok, err := cc.GetSporkRaw(sporkID, curH)
	if err != nil || !ok || !bytes.Equal(raw, []byte{byte(curH)}) {
		t.Fatalf("final GetSporkRaw = (%x, %v, %v), want [%x]", raw, ok, err, byte(curH))
	}
}

// -----------------------------------------------------------------------------
// 5. AddCoalescedBatch (256-chunk single commit) & Rollback-Safe Prune + Pop()
// -----------------------------------------------------------------------------

func TestChainCacheAddCoalescedBatchAndRollbackSafePrune(t *testing.T) {
	t.Parallel()

	alice := makeAddr(31)
	bob := makeAddr(32)
	sporkID := makeHash(9900)
	qAlice := NomBeneficiaryQsrKey(alice)
	pAlice := NomChainPlasmaKey(alice)
	qBob := NomBeneficiaryQsrKey(bob)
	sKey := NomSporkKey(sporkID)

	// 1. Verify 256-momentum AddCoalescedBatch commits in strictly 1 KVBatch.Commit
	// and produces state identical to 256 sequential Add calls.
	engBatch := newCompactTrackingEngine()
	defer engBatch.Close()
	engSeq := newCompactTrackingEngine()
	defer engSeq.Close()

	ccBatch, err := NewChainCache(engBatch)
	if err != nil {
		t.Fatalf("NewChainCache(batch): %v", err)
	}
	defer ccBatch.Close()

	ccSeq, err := NewChainCache(engSeq)
	if err != nil {
		t.Fatalf("NewChainCache(seq): %v", err)
	}
	defer ccSeq.Close()

	// Empty batch must be a zero-commit no-op.
	if err := ccBatch.AddCoalescedBatch(nil); err != nil {
		t.Fatalf("AddCoalescedBatch(nil): %v", err)
	}
	if engBatch.commits.Load() != 0 {
		t.Fatalf("empty AddCoalescedBatch committed %d batches, want 0", engBatch.commits.Load())
	}

	// Height mismatch and malformed amount value must fail cleanly without committing.
	if err := ccBatch.AddCoalescedBatch([]CoalescedCacheStep{{Height: 2, Hash: makeHash(2)}}); !errors.Is(err, storage.ErrHeightMismatch) {
		t.Fatalf("AddCoalescedBatch height mismatch = %v, want ErrHeightMismatch", err)
	}
	badPatch := storage.NewPatch()
	badPatch.Put(qAlice[:], []byte{0x01})
	if err := ccBatch.AddCoalescedBatch([]CoalescedCacheStep{{Height: 1, Hash: makeHash(1), Patch: badPatch}}); !errors.Is(err, ErrInvalidNomValue) {
		t.Fatalf("AddCoalescedBatch invalid value = %v, want ErrInvalidNomValue", err)
	}
	if engBatch.commits.Load() != 0 || ccBatch.Height() != 0 {
		t.Fatalf("failed AddCoalescedBatch mutated state: commits=%d height=%d", engBatch.commits.Load(), ccBatch.Height())
	}

	const chunkHeights = 256
	steps := make([]CoalescedCacheStep, chunkHeights)
	for i := 0; i < chunkHeights; i++ {
		h := uint64(i + 1)
		p := storage.NewPatch()
		switch {
		case h%17 == 0:
			p.Delete(qAlice[:])
		case h%5 == 0:
			p.Put(qAlice[:], u256Bytes32(h*100))
			p.Put(pAlice[:], u256Bytes32(h*10))
		}
		if h%11 == 0 {
			p.Put(qBob[:], u256Bytes32(h*7))
		}
		if h%25 == 0 {
			p.Put(sKey[:], []byte{byte(h)})
		}
		hash := makeHash(h)
		steps[i] = CoalescedCacheStep{Height: h, Hash: hash, Patch: p}
		if err := ccSeq.Add(h, hash, p); err != nil {
			t.Fatalf("ccSeq.Add(%d): %v", h, err)
		}
	}

	commitsBefore := engBatch.commits.Load()
	if err := ccBatch.AddCoalescedBatch(steps); err != nil {
		t.Fatalf("ccBatch.AddCoalescedBatch(256): %v", err)
	}
	if got := engBatch.commits.Load() - commitsBefore; got != 1 {
		t.Fatalf("AddCoalescedBatch(256) executed %d commits, want strictly 1", got)
	}
	if ccBatch.Height() != chunkHeights || ccBatch.Hash() != ccSeq.Hash() {
		t.Fatalf("frontier mismatch: batch=(%d,%s) seq=(%d,%s)", ccBatch.Height(), ccBatch.Hash(), ccSeq.Height(), ccSeq.Hash())
	}

	for _, h := range []uint64{1, 5, 17, 50, 156, 200, 255, 256} {
		qb, err := ccBatch.GetBeneficiaryFusedQsr(alice, h)
		if err != nil {
			t.Fatalf("batch QSR(%d): %v", h, err)
		}
		qs, _ := ccSeq.GetBeneficiaryFusedQsr(alice, h)
		if qb != qs {
			t.Fatalf("QSR mismatch at h=%d: batch=%s seq=%s", h, qb.String(), qs.String())
		}
		pb, err := ccBatch.GetChainPlasma(alice, h)
		if err != nil {
			t.Fatalf("batch Plasma(%d): %v", h, err)
		}
		ps, _ := ccSeq.GetChainPlasma(alice, h)
		if pb != ps {
			t.Fatalf("Plasma mismatch at h=%d: batch=%s seq=%s", h, pb.String(), ps.String())
		}
	}

	// 2. Rollback-safe PruneAccountCache followed by Pop() & PopTo():
	// Build heights 1..110 where Alice mutates at {5, 10, 60, 109, 110}.
	// At curH=110, safeMax = 110 - 100 = 10. Calling PruneAccountCache(alice, 109)
	// MUST clamp ackHeight to 10 (pruning {5}, preserving baseline {10}, and
	// NEVER pruning {60, 109, 110} inside the 100-block reorg window!).
	engPrune := newCompactTrackingEngine()
	defer engPrune.Close()
	ccPrune, err := NewChainCache(engPrune)
	if err != nil {
		t.Fatalf("NewChainCache(prune): %v", err)
	}
	defer ccPrune.Close()

	pSteps := make([]CoalescedCacheStep, 0, 110)
	for h := uint64(1); h <= 110; h++ {
		p := storage.NewPatch()
		switch h {
		case 5, 10, 60, 109, 110:
			p.Put(qAlice[:], u256Bytes32(h*10))
			p.Put(pAlice[:], u256Bytes32(h*100))
		}
		pSteps = append(pSteps, CoalescedCacheStep{Height: h, Hash: makeHash(h), Patch: p})
	}
	if err := ccPrune.AddCoalescedBatch(pSteps); err != nil {
		t.Fatalf("ccPrune.AddCoalescedBatch: %v", err)
	}

	if err := ccPrune.PruneAccountCache(alice, 109); err != nil {
		t.Fatalf("PruneAccountCache(alice, 109) at curH=110: %v", err)
	}

	// Heights {5, 10, 60} were physically pruned from the frontier while baseline 109 was preserved.
	if q, err := ccPrune.GetBeneficiaryFusedQsr(alice, 10); err != nil || !q.IsZero() {
		t.Fatalf("expected h=10 physically pruned from frontier before Pop, got (%s, %v)", q.String(), err)
	}
	if q, err := ccPrune.GetBeneficiaryFusedQsr(alice, 109); err != nil || q != common.FromUint64(1090) {
		t.Fatalf("expected baseline h=109 preserved, got (%s, %v)", q.String(), err)
	}

	// Pop 110 -> 109 -> 108: entry at h=60 inside RollbackCacheSize window MUST still exist!
	if err := ccPrune.Pop(); err != nil {
		t.Fatalf("Pop(110->109): %v", err)
	}
	if q, err := ccPrune.GetBeneficiaryFusedQsr(alice, 109); err != nil || q != common.FromUint64(1090) {
		t.Fatalf("QSR after Pop(110->109) = (%s, %v), want 1090", q.String(), err)
	}
	if err := ccPrune.Pop(); err != nil {
		t.Fatalf("Pop(109->108): %v", err)
	}
	if q, err := ccPrune.GetBeneficiaryFusedQsr(alice, 108); err != nil || q != common.FromUint64(600) {
		t.Fatalf("QSR after Pop(109->108) = (%s, %v), want 600 (from h=60)", q.String(), err)
	}
	if cp, err := ccPrune.GetChainPlasma(alice, 108); err != nil || cp != common.FromUint64(6000) {
		t.Fatalf("ChainPlasma after Pop(109->108) = (%s, %v), want 6000 (from h=60)", cp.String(), err)
	}

	// Pop all the way to the 100-block boundary (108 -> 10): preserved baseline at h=10 serves exact values!
	if err := ccPrune.PopTo(10); err != nil {
		t.Fatalf("PopTo(10): %v", err)
	}
	if q, err := ccPrune.GetBeneficiaryFusedQsr(alice, 10); err != nil || q != common.FromUint64(100) {
		t.Fatalf("QSR after PopTo(10) = (%s, %v), want 100", q.String(), err)
	}
	if cp, err := ccPrune.GetChainPlasma(alice, 10); err != nil || cp != common.FromUint64(1000) {
		t.Fatalf("ChainPlasma after PopTo(10) = (%s, %v), want 1000", cp.String(), err)
	}
}
