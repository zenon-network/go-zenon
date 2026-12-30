package chain

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Tests for LUP-141 (#77): CommitCoalescedBatch must verify that the staged
// BatchCommitter and the items slice describe the same chain, anchored on the
// live frontier, before touching NomStore or any index.

// snapTrackingEngine records every engine snapshot it hands out. VersionedStore
// takes exactly one snapshot per published frontier, so the latest snapshot is
// the one backing the current frontier view, which is what a BatchCommitter
// opened at that moment anchors on. Tests use it to check that a rejected
// committer gives its base snapshot back.
type snapTrackingEngine struct {
	storage.KVEngine
	mu    sync.Mutex
	snaps []*trackedSnapshot
}

func (e *snapTrackingEngine) NewSnapshot() storage.KVSnapshot {
	s := &trackedSnapshot{KVSnapshot: e.KVEngine.NewSnapshot()}
	e.mu.Lock()
	e.snaps = append(e.snaps, s)
	e.mu.Unlock()
	return s
}

func (e *snapTrackingEngine) latest() *trackedSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snaps[len(e.snaps)-1]
}

type trackedSnapshot struct {
	storage.KVSnapshot
	closed atomic.Bool
}

func (s *trackedSnapshot) Close() error {
	s.closed.Store(true)
	return s.KVSnapshot.Close()
}

// waitSnapClosed waits for s to be closed. Views released by readers are
// closed by the store's next write or its idle closer, so this polls.
func waitSnapClosed(t *testing.T, s *trackedSnapshot, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !s.closed.Load() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: snapshot still open after 5s (BatchCommitter leaked its base view)", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type coalescedVerifyFixture struct {
	mp       *MomentumPool
	nomStore *storage.VersionedStore
	cc       *cache.ChainCache
	eng      *snapTrackingEngine
	alice    types.Address
	m1, m2   *nom.Momentum
	// Canonical continuation m3, m4 on top of m2, and a competing fork
	// m3b, m4b on top of m2 at the same heights.
	m3, m4   *nom.Momentum
	m3b, m4b *nom.Momentum
	m4OnM3   *nom.Momentum // fork tail: extends canonical m3, differs from m4
	patches  map[types.Hash]*storage.Patch
}

// newCoalescedVerifyFixture builds a MomentumPool with every index attached
// (SporkIndex, DelegationIndex, TimestampIndex, ChainCache) and commits
// heights 1 and 2. Nothing in the returned fixture is staged yet.
func newCoalescedVerifyFixture(t *testing.T) *coalescedVerifyFixture {
	t.Helper()
	mem := storage.NewMemEngine()
	t.Cleanup(func() { _ = mem.Close() })
	eng := &snapTrackingEngine{KVEngine: mem}
	nomStore, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	cacheEng := storage.NewMemEngine()
	t.Cleanup(func() { _ = cacheEng.Close() })
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: nomStore, ChainCache: cc})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	t.Cleanup(func() { _ = mp.Close() })

	f := &coalescedVerifyFixture{
		mp:       mp,
		nomStore: nomStore,
		cc:       cc,
		eng:      eng,
		alice:    testUserAddr(1),
		patches:  make(map[types.Hash]*storage.Patch),
	}
	f.m1 = makeMomentum(1, 1000, types.ZeroHash, types.ZeroHash)
	f.m2 = makeMomentum(2, 1010, f.m1.Hash, types.ZeroHash)
	f.m3 = makeMomentum(3, 1020, f.m2.Hash, types.ZeroHash)
	f.m4 = makeMomentum(4, 1030, f.m3.Hash, types.ZeroHash)
	f.m3b = makeMomentum(3, 1021, f.m2.Hash, types.ZeroHash)
	f.m4b = makeMomentum(4, 1031, f.m3b.Hash, types.ZeroHash)
	f.m4OnM3 = makeMomentum(4, 1032, f.m3.Hash, types.ZeroHash)
	for _, m := range []*nom.Momentum{f.m1, f.m2, f.m3, f.m4, f.m3b, f.m4b, f.m4OnM3} {
		f.patches[m.Hash] = f.balancePatch(m)
	}
	for _, m := range []*nom.Momentum{f.m1, f.m2} {
		f.addSingle(t, m)
	}
	return f
}

// balancePatch gives each momentum a distinct ZNN balance for alice so a
// commit of any of them is visible in NomStore and the DelegationIndex.
func (f *coalescedVerifyFixture) balancePatch(m *nom.Momentum) *storage.Patch {
	p := storage.NewPatch()
	testPutZnn(p, f.alice, common.FromUint64(m.TimestampUnix))
	return p
}

func (f *coalescedVerifyFixture) addSingle(t *testing.T, m *nom.Momentum) {
	t.Helper()
	if err := f.mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m},
		Changes:  f.patches[m.Hash],
	}); err != nil {
		t.Fatalf("AddMomentumTransaction(%d): %v", m.Height, err)
	}
}

// reorgHeight2 replaces canonical m2 with a competing m2b at the same height
// and returns m2b, the new frontier.
func (f *coalescedVerifyFixture) reorgHeight2(t *testing.T) *nom.Momentum {
	t.Helper()
	if err := f.mp.RollbackTo(1); err != nil {
		t.Fatalf("RollbackTo(1): %v", err)
	}
	m2b := makeMomentum(2, 1011, f.m1.Hash, types.ZeroHash)
	f.patches[m2b.Hash] = f.balancePatch(m2b)
	f.addSingle(t, m2b)
	return m2b
}

// stage opens a BatchCommitter on the current frontier and stages moms in
// order, exactly as the sync pipeline does.
func (f *coalescedVerifyFixture) stage(t *testing.T, moms ...*nom.Momentum) *storage.BatchCommitter {
	t.Helper()
	bc, _ := f.stageWithBase(t, moms...)
	return bc
}

// stageWithBase is stage, also returning the engine snapshot bc's base view
// pins.
func (f *coalescedVerifyFixture) stageWithBase(t *testing.T, moms ...*nom.Momentum) (*storage.BatchCommitter, *trackedSnapshot) {
	t.Helper()
	bc, err := f.nomStore.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	t.Cleanup(bc.Abort)
	baseSnap := f.eng.latest()
	if baseSnap.closed.Load() {
		t.Fatalf("latest engine snapshot is closed; it should back bc's base view")
	}
	for _, m := range moms {
		fp, err := ensureMomentumFrontierPatch(m, f.patches[m.Hash])
		if err != nil {
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", m.Height, err)
		}
		if err := bc.Stage(m.Height, m.Hash, fp); err != nil {
			t.Fatalf("bc.Stage(%d): %v", m.Height, err)
		}
	}
	return bc, baseSnap
}

func (f *coalescedVerifyFixture) items(t *testing.T, moms ...*nom.Momentum) []CoalescedMomentumItem {
	t.Helper()
	out := make([]CoalescedMomentumItem, 0, len(moms))
	for _, m := range moms {
		fp, err := ensureMomentumFrontierPatch(m, f.patches[m.Hash])
		if err != nil {
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", m.Height, err)
		}
		out = append(out, CoalescedMomentumItem{
			Detailed:  &nom.DetailedMomentum{Momentum: m},
			FullPatch: fp,
		})
	}
	return out
}

// poolState is everything CommitCoalescedBatch may mutate: the NomStore
// frontier and state, and each index's frontier.
type poolState struct {
	nomFrontier  types.HashHeight
	aliceBalance common.Uint256
	spork        types.HashHeight
	sporkCount   int
	deleg        types.HashHeight
	backers      int
	time         types.HashHeight
	cacheHeight  uint64
	cacheHash    types.Hash
}

func (f *coalescedVerifyFixture) capture(t *testing.T) poolState {
	t.Helper()
	ms, release := f.mp.GetFrontierMomentumStore()
	defer release()
	if ms == nil {
		t.Fatalf("GetFrontierMomentumStore returned nil")
	}
	bal, err := ms.GetZnnBalance(f.alice)
	if err != nil {
		t.Fatalf("GetZnnBalance: %v", err)
	}
	return poolState{
		nomFrontier:  f.nomStore.Frontier(),
		aliceBalance: bal,
		spork:        f.mp.SporkIndex().Identifier(),
		sporkCount:   len(f.mp.SporkIndex().AllSporks()),
		deleg:        f.mp.DelegationIndex().Identifier(),
		backers:      f.mp.DelegationIndex().BackerCount(),
		time:         f.mp.TimestampIndex().Identifier(),
		cacheHeight:  f.cc.Height(),
		cacheHash:    f.cc.Hash(),
	}
}

// assertUntouched checks that a rejected batch left NomStore and every index
// exactly as before and committed none of the batch's heights.
func (f *coalescedVerifyFixture) assertUntouched(t *testing.T, before poolState) {
	t.Helper()
	if after := f.capture(t); after != before {
		t.Fatalf("pool state changed by rejected batch:\n before %+v\n after  %+v", before, after)
	}
	for _, m := range []*nom.Momentum{f.m3, f.m4, f.m3b, f.m4b, f.m4OnM3} {
		if _, ok := f.mp.TimestampIndex().TimestampAt(m.Height); ok {
			t.Fatalf("TimestampIndex gained height %d from a rejected batch", m.Height)
		}
		if _, release, err := f.mp.GetMomentumStoreAt(m.Identifier()); err == nil {
			release()
			t.Fatalf("NomStore gained momentum (%d,%s) from a rejected batch", m.Height, m.Hash)
		}
	}
}

// assertReleased checks that bc was aborted and gave back its anchored view.
func assertReleased(t *testing.T, bc *storage.BatchCommitter) {
	t.Helper()
	if !bc.IsClosed() {
		t.Fatalf("BatchCommitter still open after rejected CommitCoalescedBatch")
	}
	if bc.BaseView() != nil {
		t.Fatalf("BatchCommitter still holds its base view after rejected CommitCoalescedBatch")
	}
	if ids := bc.StagedIdentifiers(); ids != nil {
		t.Fatalf("BatchCommitter still has staged heights %+v", ids)
	}
}

// commitCanonical commits m3, m4 through a fresh, matching batch and checks
// that NomStore and every index land on m4.
func (f *coalescedVerifyFixture) commitCanonical(t *testing.T) {
	t.Helper()
	bc := f.stage(t, f.m3, f.m4)
	ev, err := f.mp.CommitCoalescedBatch(bc, f.items(t, f.m3, f.m4))
	if err != nil {
		t.Fatalf("matching CommitCoalescedBatch: %v", err)
	}
	ev.Notify()
	if !bc.IsClosed() {
		t.Fatalf("BatchCommitter still open after successful commit")
	}
	want := f.m4.Identifier()
	got := f.capture(t)
	if got.nomFrontier != want || got.spork != want || got.deleg != want || got.time != want ||
		got.cacheHeight != want.Height || got.cacheHash != want.Hash {
		t.Fatalf("after matching batch, state = %+v, want every frontier at %+v", got, want)
	}
	if wantBal := common.FromUint64(f.m4.TimestampUnix); got.aliceBalance != wantBal {
		t.Fatalf("alice balance after matching batch = %s, want %s", got.aliceBalance.String(), wantBal.String())
	}
	for _, m := range []*nom.Momentum{f.m3, f.m4} {
		if ts, ok := f.mp.TimestampIndex().TimestampAt(m.Height); !ok || ts != m.TimestampUnix {
			t.Fatalf("TimestampAt(%d) = (%d, %v), want (%d, true)", m.Height, ts, ok, m.TimestampUnix)
		}
		ms, release, err := f.mp.GetMomentumStoreAt(m.Identifier())
		if err != nil {
			t.Fatalf("GetMomentumStoreAt(%d): %v", m.Height, err)
		}
		bal, err := ms.GetZnnBalance(f.alice)
		release()
		if err != nil || bal != common.FromUint64(m.TimestampUnix) {
			t.Fatalf("balance at %d = (%s, %v), want %d", m.Height, bal.String(), err, m.TimestampUnix)
		}
	}
}

func TestCommitCoalescedBatchRejectsItemsNotMatchingStagedBatch(t *testing.T) {
	cases := []struct {
		name    string
		staged  func(f *coalescedVerifyFixture) []*nom.Momentum
		items   func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem
		wantErr []error
	}{
		{
			// The LUP-141 bug: same heights, contiguous items that extend the
			// frontier, but a different chain than the one staged in bc.
			name:    "fork hashes at the same heights",
			staged:  func(f *coalescedVerifyFixture) []*nom.Momentum { return []*nom.Momentum{f.m3, f.m4} },
			items:   func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem { return f.items(t, f.m3b, f.m4b) },
			wantErr: []error{storage.ErrHeightMismatch},
		},
		{
			name:   "fork hash at the tail only",
			staged: func(f *coalescedVerifyFixture) []*nom.Momentum { return []*nom.Momentum{f.m3, f.m4} },
			items: func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem {
				return f.items(t, f.m3, f.m4OnM3)
			},
			wantErr: []error{storage.ErrHeightMismatch},
		},
		{
			name:    "swapped item order",
			staged:  func(f *coalescedVerifyFixture) []*nom.Momentum { return []*nom.Momentum{f.m3, f.m4} },
			items:   func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem { return f.items(t, f.m4, f.m3) },
			wantErr: []error{storage.ErrHeightMismatch},
		},
		{
			name:    "fewer staged heights than items",
			staged:  func(f *coalescedVerifyFixture) []*nom.Momentum { return []*nom.Momentum{f.m3} },
			items:   func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem { return f.items(t, f.m3, f.m4) },
			wantErr: []error{storage.ErrHeightMismatch},
		},
		{
			name:    "more staged heights than items",
			staged:  func(f *coalescedVerifyFixture) []*nom.Momentum { return []*nom.Momentum{f.m3, f.m4} },
			items:   func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem { return f.items(t, f.m3) },
			wantErr: []error{storage.ErrHeightMismatch},
		},
		{
			name:   "no items but staged heights",
			staged: func(f *coalescedVerifyFixture) []*nom.Momentum { return []*nom.Momentum{f.m3, f.m4} },
			items: func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem {
				return []CoalescedMomentumItem{}
			},
			wantErr: []error{storage.ErrHeightMismatch},
		},
		{
			name:   "nil Detailed first",
			staged: func(f *coalescedVerifyFixture) []*nom.Momentum { return []*nom.Momentum{f.m3, f.m4} },
			items: func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem {
				it := f.items(t, f.m3, f.m4)
				it[0].Detailed = nil
				return it
			},
			wantErr: []error{ErrNilMomentumTransaction},
		},
		{
			name:   "nil Detailed after a matching item",
			staged: func(f *coalescedVerifyFixture) []*nom.Momentum { return []*nom.Momentum{f.m3, f.m4} },
			items: func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem {
				it := f.items(t, f.m3, f.m4)
				it[1].Detailed = nil
				return it
			},
			wantErr: []error{ErrNilMomentumTransaction},
		},
		{
			name:   "nil Momentum",
			staged: func(f *coalescedVerifyFixture) []*nom.Momentum { return []*nom.Momentum{f.m3, f.m4} },
			items: func(t *testing.T, f *coalescedVerifyFixture) []CoalescedMomentumItem {
				it := f.items(t, f.m3, f.m4)
				it[1].Detailed = &nom.DetailedMomentum{}
				return it
			},
			wantErr: []error{ErrNilMomentumTransaction},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCoalescedVerifyFixture(t)
			bc, baseSnap := f.stageWithBase(t, tc.staged(f)...)
			items := tc.items(t, f)
			before := f.capture(t)

			ev, err := f.mp.CommitCoalescedBatch(bc, items)
			if err == nil {
				t.Fatalf("CommitCoalescedBatch accepted a mismatched batch")
			}
			for _, want := range tc.wantErr {
				if !errors.Is(err, want) {
					t.Fatalf("CommitCoalescedBatch err = %v, want errors.Is %v", err, want)
				}
			}
			// A committer/items mismatch is a local condition (#76): exactly
			// the ErrHeightMismatch rejections are ErrLocalStateFailure, so
			// the downloader never drops the origin peer for them.
			if local, mismatch := errors.Is(err, ErrLocalStateFailure), errors.Is(err, storage.ErrHeightMismatch); local != mismatch {
				t.Fatalf("CommitCoalescedBatch err = %v: ErrLocalStateFailure=%v but ErrHeightMismatch=%v", err, local, mismatch)
			}
			if errors.Is(err, ErrCanonicalStateUncertain) {
				t.Fatalf("CommitCoalescedBatch err = %v: a pre-commit mismatch reported as ErrCanonicalStateUncertain", err)
			}
			if ev != nil {
				t.Fatalf("CommitCoalescedBatch returned events with error %v", err)
			}
			assertReleased(t, bc)
			f.assertUntouched(t, before)

			// The pool is still usable, and once the frontier moves past the
			// batch's base, nothing holds the base snapshot open any more.
			f.commitCanonical(t)
			waitSnapClosed(t, baseSnap, "rejected batch base")
		})
	}
}

// TestCommitCoalescedBatchRejectsStaleBaseFrontier: bc was anchored on a
// momentum that a reorg replaced at the same height. The items and the staged
// sequence agree and extend the new frontier, so only the base-frontier check
// can reject the batch, and it must do so before any index is touched.
func TestCommitCoalescedBatchRejectsStaleBaseFrontier(t *testing.T) {
	f := newCoalescedVerifyFixture(t)

	bc, baseSnap := f.stageWithBase(t)
	if got := bc.Base(); got != f.m2.Identifier() {
		t.Fatalf("bc.Base() = %+v, want %+v", got, f.m2.Identifier())
	}

	// Reorg height 2 to m2b; build the next momentum on the new frontier.
	m2b := f.reorgHeight2(t)
	m3OnM2b := makeMomentum(3, 1022, m2b.Hash, types.ZeroHash)
	f.patches[m3OnM2b.Hash] = f.balancePatch(m3OnM2b)

	fp, err := ensureMomentumFrontierPatch(m3OnM2b, f.patches[m3OnM2b.Hash])
	if err != nil {
		t.Fatalf("ensureMomentumFrontierPatch: %v", err)
	}
	if err := bc.Stage(3, m3OnM2b.Hash, fp); err != nil {
		t.Fatalf("bc.Stage(3): %v", err)
	}
	items := f.items(t, m3OnM2b)
	if ids := bc.StagedIdentifiers(); len(ids) != 1 || ids[0] != m3OnM2b.Identifier() {
		t.Fatalf("staged identifiers %+v should match items for this test", ids)
	}
	before := f.capture(t)
	if before.nomFrontier != m2b.Identifier() {
		t.Fatalf("frontier after reorg = %+v, want %+v", before.nomFrontier, m2b.Identifier())
	}

	ev, err := f.mp.CommitCoalescedBatch(bc, items)
	if !errors.Is(err, storage.ErrHeightMismatch) || !errors.Is(err, ErrLocalStateFailure) {
		t.Fatalf("CommitCoalescedBatch with stale base err = %v, want a local ErrHeightMismatch", err)
	}
	if ev != nil {
		t.Fatalf("CommitCoalescedBatch returned events with error %v", err)
	}
	assertReleased(t, bc)
	if after := f.capture(t); after != before {
		t.Fatalf("pool state changed by stale-base batch:\n before %+v\n after  %+v", before, after)
	}
	if _, ok := f.mp.TimestampIndex().TimestampAt(3); ok {
		t.Fatalf("TimestampIndex gained height 3 from a stale-base batch")
	}
	// The reorg already retired bc's base view, so releasing bc frees it.
	waitSnapClosed(t, baseSnap, "stale-base batch base")

	// A batch anchored on the new frontier commits normally.
	bc2 := f.stage(t, m3OnM2b)
	if bc2.Base() != m2b.Identifier() {
		t.Fatalf("bc2.Base() = %+v, want %+v", bc2.Base(), m2b.Identifier())
	}
	if _, err := f.mp.CommitCoalescedBatch(bc2, f.items(t, m3OnM2b)); err != nil {
		t.Fatalf("CommitCoalescedBatch on the new frontier: %v", err)
	}
	want := m3OnM2b.Identifier()
	if got := f.capture(t); got.nomFrontier != want || got.spork != want || got.deleg != want ||
		got.time != want || got.cacheHeight != want.Height || got.cacheHash != want.Hash {
		t.Fatalf("after commit on new frontier, state = %+v, want every frontier at %+v", got, want)
	}
}

// TestCommitCoalescedBatchChecksBaseBeforeSporkWork pins where the base check
// runs. bc.Commit() refuses a stale anchor too, but only after SporkIndex has
// been advanced (and must then be rolled back). Here the stale-base batch would
// also activate an unknown spork, so reaching any spork work at all surfaces
// ErrUnknownActiveSpork; the up-front base check must reject it first.
func TestCommitCoalescedBatchChecksBaseBeforeSporkWork(t *testing.T) {
	f := newCoalescedVerifyFixture(t)
	bc := f.stage(t)
	m2b := f.reorgHeight2(t)

	rawUnk, err := SporkRecord{ID: testHash(0xEE), Name: "future-spork", Activated: true, EnforcementHeight: 3}.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI: %v", err)
	}
	kUnk := NomSporkKey(testHash(0xEE))
	p := storage.NewPatch()
	p.Put(kUnk[:], rawUnk)
	m3 := makeMomentum(3, 1023, m2b.Hash, p.PatchHash())
	f.patches[m3.Hash] = p
	fp, err := ensureMomentumFrontierPatch(m3, p)
	if err != nil {
		t.Fatalf("ensureMomentumFrontierPatch: %v", err)
	}
	if err := bc.Stage(3, m3.Hash, fp); err != nil {
		t.Fatalf("bc.Stage(3): %v", err)
	}
	before := f.capture(t)

	_, err = f.mp.CommitCoalescedBatch(bc, f.items(t, m3))
	if !errors.Is(err, storage.ErrHeightMismatch) || !errors.Is(err, ErrLocalStateFailure) || errors.Is(err, ErrUnknownActiveSpork) {
		t.Fatalf("CommitCoalescedBatch(stale base + unknown spork) err = %v, want a local ErrHeightMismatch before any spork work", err)
	}
	assertReleased(t, bc)
	if after := f.capture(t); after != before {
		t.Fatalf("pool state changed by stale-base batch:\n before %+v\n after  %+v", before, after)
	}
	if _, ok := f.mp.SporkIndex().GetSpork(testHash(0xEE)); ok {
		t.Fatalf("SporkIndex picked up the rejected batch's spork")
	}
}

func TestCommitCoalescedBatchRejectsClosedCommitter(t *testing.T) {
	f := newCoalescedVerifyFixture(t)
	bc := f.stage(t, f.m3, f.m4)
	bc.Abort()
	before := f.capture(t)

	_, err := f.mp.CommitCoalescedBatch(bc, f.items(t, f.m3, f.m4))
	if !errors.Is(err, storage.ErrHeightMismatch) || !errors.Is(err, storage.ErrClosed) || !errors.Is(err, ErrLocalStateFailure) {
		t.Fatalf("CommitCoalescedBatch(aborted bc) err = %v, want a local ErrHeightMismatch and ErrClosed", err)
	}
	f.assertUntouched(t, before)
	f.commitCanonical(t)
}

// TestCommitCoalescedBatchReleasesCommitterOnEveryReturn: with no items, an
// empty committer is released (not leaked) and the call is a no-op; after the
// pool is closed, the committer is released too.
func TestCommitCoalescedBatchReleasesCommitterOnEveryReturn(t *testing.T) {
	f := newCoalescedVerifyFixture(t)
	before := f.capture(t)

	if ev, err := f.mp.CommitCoalescedBatch(nil, nil); ev != nil || err != nil {
		t.Fatalf("CommitCoalescedBatch(nil, nil) = (%v, %v), want (nil, nil)", ev, err)
	}
	bcEmpty, baseSnap := f.stageWithBase(t)
	if ev, err := f.mp.CommitCoalescedBatch(bcEmpty, nil); ev != nil || err != nil {
		t.Fatalf("CommitCoalescedBatch(empty bc, nil) = (%v, %v), want (nil, nil)", ev, err)
	}
	assertReleased(t, bcEmpty)
	f.assertUntouched(t, before)
	f.commitCanonical(t)
	waitSnapClosed(t, baseSnap, "empty batch base")

	m5 := makeMomentum(5, 1040, f.m4.Hash, types.ZeroHash)
	f.patches[m5.Hash] = f.balancePatch(m5)
	bc := f.stage(t, m5)
	if err := f.mp.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := f.mp.CommitCoalescedBatch(bc, f.items(t, m5)); !errors.Is(err, ErrMomentumPoolClosed) {
		t.Fatalf("CommitCoalescedBatch after Close err = %v, want ErrMomentumPoolClosed", err)
	}
	if !bc.IsClosed() {
		t.Fatalf("BatchCommitter still open after CommitCoalescedBatch on a closed pool")
	}
}

// TestCoalescedVerifySnapshotTrackerDetectsLeak shows the base-snapshot check
// used above does catch a BatchCommitter that keeps its base view: the
// snapshot stays open while the committer is live, well past the point where
// the frontier moved on and the store's idle closer ran, and closes on Abort.
func TestCoalescedVerifySnapshotTrackerDetectsLeak(t *testing.T) {
	f := newCoalescedVerifyFixture(t)
	leaked, baseSnap := f.stageWithBase(t)
	f.addSingle(t, f.m3)
	f.addSingle(t, f.m4)
	time.Sleep(300 * time.Millisecond)
	if baseSnap.closed.Load() {
		t.Fatalf("base snapshot closed while its BatchCommitter is still live")
	}
	leaked.Abort()
	waitSnapClosed(t, baseSnap, "aborted stale committer base")
}

// TestCommitCoalescedBatchRejectsCommitterFromAnotherStore: bc comes from a
// second VersionedStore whose frontier is the pool's exact (height, hash).
// bc.Base() equals the pool's frontier and the items match bc, but bc.Commit()
// would write to the other store while the pool's indexes advance. The
// committer must be rejected before anything is touched, and neither store may
// change.
func TestCommitCoalescedBatchRejectsCommitterFromAnotherStore(t *testing.T) {
	f := newCoalescedVerifyFixture(t)

	otherEng := storage.NewMemEngine()
	t.Cleanup(func() { _ = otherEng.Close() })
	other, err := storage.NewVersionedStore(otherEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore(other): %v", err)
	}
	t.Cleanup(func() { _ = other.Close() })
	for _, m := range []*nom.Momentum{f.m1, f.m2} {
		fp, err := ensureMomentumFrontierPatch(m, f.patches[m.Hash])
		if err != nil {
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", m.Height, err)
		}
		if err := other.Add(m.Height, m.Hash, fp); err != nil {
			t.Fatalf("other.Add(%d): %v", m.Height, err)
		}
	}

	bc, err := other.NewBatchCommitter()
	if err != nil {
		t.Fatalf("other.NewBatchCommitter: %v", err)
	}
	t.Cleanup(bc.Abort)
	for _, m := range []*nom.Momentum{f.m3, f.m4} {
		fp, err := ensureMomentumFrontierPatch(m, f.patches[m.Hash])
		if err != nil {
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", m.Height, err)
		}
		if err := bc.Stage(m.Height, m.Hash, fp); err != nil {
			t.Fatalf("bc.Stage(%d): %v", m.Height, err)
		}
	}
	before := f.capture(t)
	if got := bc.Base(); got != before.nomFrontier || got != f.m2.Identifier() {
		t.Fatalf("setup: bc.Base() = %+v, pool frontier %+v; want both %+v", got, before.nomFrontier, f.m2.Identifier())
	}

	ev, err := f.mp.CommitCoalescedBatch(bc, f.items(t, f.m3, f.m4))
	if !errors.Is(err, storage.ErrHeightMismatch) || !errors.Is(err, ErrLocalStateFailure) {
		t.Fatalf("CommitCoalescedBatch(committer from another store) err = %v, want a local ErrHeightMismatch", err)
	}
	if ev != nil {
		t.Fatalf("CommitCoalescedBatch returned events with error %v", err)
	}
	assertReleased(t, bc)
	f.assertUntouched(t, before)
	if got := other.Frontier(); got != f.m2.Identifier() {
		t.Fatalf("other store frontier = %+v, want %+v (rejected batch must not commit there)", got, f.m2.Identifier())
	}

	// A committer from the pool's own store still commits normally.
	f.commitCanonical(t)
}

// TestCommitCoalescedBatchRejectsCommitterAfterPopAndReAdd: bc was anchored on
// m2, then m2 was rolled back and the identical m2 re-added. The frontier's
// (height, hash) is what bc.Base() reports, but the store's commit epoch moved,
// so bc.Commit() would refuse it, and only after SporkIndex work. The staged m3
// also activates an unknown spork, so reaching the spork guard would surface
// ErrUnknownActiveSpork; the anchor check must reject the batch first.
func TestCommitCoalescedBatchRejectsCommitterAfterPopAndReAdd(t *testing.T) {
	f := newCoalescedVerifyFixture(t)
	bc, baseSnap := f.stageWithBase(t)

	if err := f.mp.RollbackTo(1); err != nil {
		t.Fatalf("RollbackTo(1): %v", err)
	}
	f.addSingle(t, f.m2)
	if got := f.nomStore.Frontier(); got != bc.Base() || got != f.m2.Identifier() {
		t.Fatalf("setup: frontier %+v, bc.Base() %+v; want both %+v", got, bc.Base(), f.m2.Identifier())
	}

	rawUnk, err := SporkRecord{ID: testHash(0xEF), Name: "future-spork", Activated: true, EnforcementHeight: 3}.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI: %v", err)
	}
	kUnk := NomSporkKey(testHash(0xEF))
	p := storage.NewPatch()
	p.Put(kUnk[:], rawUnk)
	m3 := makeMomentum(3, 1024, f.m2.Hash, p.PatchHash())
	f.patches[m3.Hash] = p
	fp, err := ensureMomentumFrontierPatch(m3, p)
	if err != nil {
		t.Fatalf("ensureMomentumFrontierPatch: %v", err)
	}
	if err := bc.Stage(3, m3.Hash, fp); err != nil {
		t.Fatalf("bc.Stage(3): %v", err)
	}
	before := f.capture(t)

	ev, err := f.mp.CommitCoalescedBatch(bc, f.items(t, m3))
	if !errors.Is(err, storage.ErrHeightMismatch) || !errors.Is(err, ErrLocalStateFailure) || errors.Is(err, ErrUnknownActiveSpork) {
		t.Fatalf("CommitCoalescedBatch(committer predating Pop + re-add) err = %v, want a local ErrHeightMismatch before any spork work", err)
	}
	if ev != nil {
		t.Fatalf("CommitCoalescedBatch returned events with error %v", err)
	}
	assertReleased(t, bc)
	f.assertUntouched(t, before)
	if _, ok := f.mp.SporkIndex().GetSpork(testHash(0xEF)); ok {
		t.Fatalf("SporkIndex picked up the rejected batch's spork")
	}
	if _, ok := f.mp.TimestampIndex().TimestampAt(3); ok {
		t.Fatalf("TimestampIndex gained height 3 from a rejected batch")
	}
	// The rollback already retired bc's base view, so releasing bc frees it.
	waitSnapClosed(t, baseSnap, "pre-rollback batch base")

	// A committer anchored after the re-add commits normally.
	f.commitCanonical(t)
}
