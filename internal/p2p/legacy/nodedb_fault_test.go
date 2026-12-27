package legacy

import (
	"encoding/binary"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/storage/pebble"
)

// LUP-169 / #34 fault injection: failed commits and compactions, interrupted
// trims at open, and compaction racing Close.

var errInjected = errors.New("injected storage fault")

// faultEngine wraps a KVEngine to fail batch commits on demand and to record
// how writes and compactions relate to open iterators.
type faultEngine struct {
	storage.KVEngine

	failCommits  atomic.Bool  // fail every Commit while set
	failCommitAt atomic.Int32 // fail the Nth Commit (1-based); 0 never

	commits       atomic.Int32 // Commit calls, failed ones included
	maxBatchCount atomic.Int32 // largest batch Count() seen at Commit
	compacts      atomic.Int32
	openIters     atomic.Int32
	pinnedWrites  atomic.Int32 // Commit or Compact calls made with an iterator open
}

func (e *faultEngine) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	it, err := e.KVEngine.NewIter(lower, upper)
	if err != nil {
		return nil, err
	}
	e.openIters.Add(1)
	return &faultIter{KVIterator: it, e: e}, nil
}

func (e *faultEngine) NewBatch() storage.KVBatch {
	return &faultBatch{KVBatch: e.KVEngine.NewBatch(), e: e}
}

func (e *faultEngine) Compact(start, end []byte) error {
	e.compacts.Add(1)
	if e.openIters.Load() != 0 {
		e.pinnedWrites.Add(1)
	}
	return e.KVEngine.Compact(start, end)
}

type faultIter struct {
	storage.KVIterator
	e      *faultEngine
	closed bool
}

func (it *faultIter) Close() error {
	if !it.closed {
		it.closed = true
		it.e.openIters.Add(-1)
	}
	return it.KVIterator.Close()
}

type faultBatch struct {
	storage.KVBatch
	e *faultEngine
}

func (b *faultBatch) Commit(sync bool) error {
	e := b.e
	n := e.commits.Add(1)
	if e.openIters.Load() != 0 {
		e.pinnedWrites.Add(1)
	}
	for c := int32(b.Count()); ; {
		m := e.maxBatchCount.Load()
		if c <= m || e.maxBatchCount.CompareAndSwap(m, c) {
			break
		}
	}
	if e.failCommits.Load() || n == e.failCommitAt.Load() {
		return errInjected
	}
	return b.KVBatch.Commit(sync)
}

func openPebbleEngine(t *testing.T, dir string) (*pebble.DB, storage.KVEngine) {
	t.Helper()
	shared := pebble.NewSharedCache(8 << 20)
	t.Cleanup(shared.Unref)
	pdb, err := pebble.Open(dir, pebble.DefaultConfig(shared))
	if err != nil {
		t.Fatalf("pebble.Open: %v", err)
	}
	return pdb, pdb.AsKVEngine()
}

// A failed commit while a bond moves an identity onto a full per-IP bucket
// must leave both the index and the engine as they were, and a retry must
// apply the move and its eviction together.
func TestNodeDBFailedCommitDuringBondIPMoveKeepsIndexAndDisk(t *testing.T) {
	t.Parallel()
	pdb, eng := openPebbleEngine(t, filepath.Join(t.TempDir(), "network"))
	defer pdb.Close()
	fe := &faultEngine{KVEngine: eng}
	clk := common.NewMockClock(time.Unix(1_701_300_000, 0).UTC())
	db := newBoundedNodeDB(t, fe, clk, 16, 2)

	ip1, ip2 := net.IPv4(203, 0, 113, 1), net.IPv4(203, 0, 113, 2)
	ids := genNodeIDs(t, 3)
	p0, p1, x := ids[0], ids[1], ids[2]
	mustBond(t, db, p0, ip2, clk.Now())
	clk.Advance(time.Second)
	mustBond(t, db, p1, ip2, clk.Now())
	clk.Advance(time.Second)
	xBondAt := clk.Now()
	mustBond(t, db, x, ip1, xBondAt)
	clk.Advance(time.Second)

	moved := &p2p.Enode{ID: x, IP: ip2, UDP: 4040, TCP: 4040}
	fe.failCommits.Store(true)
	if err := db.RecordBond(moved, ip2, clk.Now(), clk.Now()); !errors.Is(err, errInjected) {
		t.Fatalf("RecordBond with failing commit = %v, want injected fault", err)
	}
	fe.failCommits.Store(false)

	// Index unchanged: x is still charged to ip1 and ip2 still holds p0, p1.
	for _, id := range ids {
		if !hasEntry(db, id) {
			t.Fatalf("failed commit unlinked %s from the index", id.ShortHex())
		}
	}
	if got := countByBondIP(db, ip2); got != 2 {
		t.Fatalf("ip2 holds %d identities after failed move, want 2", got)
	}
	if got := countByBondIP(db, ip1); got != 1 {
		t.Fatalf("ip1 holds %d identities after failed move, want 1", got)
	}
	// Disk unchanged.
	if got := db.BondedIP(x); !got.Equal(ip1) {
		t.Fatalf("x bond IP on disk = %v after failed move, want %v", got, ip1)
	}
	if n, ok := db.Node(x); !ok || !n.IP.Equal(ip1) {
		t.Fatalf("x endpoint on disk changed by failed move: %+v", n)
	}
	if !db.LastPong(x).Equal(xBondAt) {
		t.Fatalf("x :lastpong changed by failed move: %v", db.LastPong(x))
	}
	if !db.HasBondWithIP(p0, ip2, DiscV4BondExpiration) {
		t.Fatal("failed move deleted the would-be victim on disk")
	}
	checkNodeDBInvariants(t, db, fe)

	// The retry applies the move and its eviction in one batch.
	if err := db.RecordBond(moved, ip2, clk.Now(), clk.Now()); err != nil {
		t.Fatalf("retry RecordBond: %v", err)
	}
	if !db.HasBondWithIP(x, ip2, DiscV4BondExpiration) {
		t.Fatal("retried move did not record the bond on ip2")
	}
	if hasEntry(db, p0) || !hasEntry(db, p1) {
		t.Fatal("retried move must evict exactly ip2's least recently active identity")
	}
	if countByBondIP(db, ip2) != 2 || countByBondIP(db, ip1) != 0 {
		t.Fatalf("after retry: ip2=%d ip1=%d", countByBondIP(db, ip2), countByBondIP(db, ip1))
	}
	checkNodeDBInvariants(t, db, fe)

	// The index rebuilt from disk agrees.
	_ = db.Close()
	re := newBoundedNodeDB(t, eng, clk, 16, 2)
	if re.Len() != 2 || !hasEntry(re, x) || !hasEntry(re, p1) {
		t.Fatalf("reopened nodeDB disagrees: Len=%d", re.Len())
	}
	if got := countByBondIP(re, ip2); got != 2 {
		t.Fatalf("reopened ip2 holds %d identities, want 2", got)
	}
	checkNodeDBInvariants(t, re, eng)
}

// Trimming an oversized nodeDB at open deletes at most nodeDBDeleteBatchSize
// identities per batch, commits and compacts with no iterator open, and when a
// later batch fails the next open resumes from what the earlier ones left.
func TestNodeDBInterruptedTrimAtOpenResumesOnReopen(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		maxNodes int
		flood    int
	}{
		// Many small mid-load trims: the scan stops, flushes and resumes.
		{"resumed scan", 16, 2*nodeDBDeleteBatchSize + 100},
		// One mid-load trim of more than nodeDBDeleteBatchSize victims is
		// split into batches.
		{"bulk trim split", nodeDBDeleteBatchSize + 76, 2*(nodeDBDeleteBatchSize+76) + 290},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pdb, eng := openPebbleEngine(t, filepath.Join(t.TempDir(), "network"))
			defer pdb.Close()
			clk := common.NewMockClock(time.Unix(1_701_400_000, 0).UTC())
			base := clk.Now().Unix()
			writeVersion(t, eng)

			// Stale flood records across 200 /16s, plus recent honest peers
			// each in its own /16: trimming keeps all honest peers.
			flood := genNodeIDs(t, tc.flood)
			for i, id := range flood {
				writeLegacyRecord(t, eng, id, net.IPv4(100, byte(i%200), byte(i/200), 1), base-9000+int64(i), base-9000+int64(i))
			}
			honest := genNodeIDs(t, 10)
			for i, id := range honest {
				writeLegacyRecord(t, eng, id, net.IPv4(byte(150+i), 1, 1, 1), base-10, base-10)
			}
			total := tc.flood + len(honest)
			limits := NodeDBLimits{MaxNodes: tc.maxNodes, MaxNodesPerIP: 16}
			maxOps := int32(5 * nodeDBDeleteBatchSize)

			// Batch 2 fails after batch 1 committed.
			fe := &faultEngine{KVEngine: eng}
			fe.failCommitAt.Store(2)
			if _, err := NewNodeDBWithLimits(fe, clk, limits); !errors.Is(err, errInjected) {
				t.Fatalf("open with failing second batch = %v, want injected fault", err)
			}
			if got := fe.commits.Load(); got != 2 {
				t.Fatalf("open made %d commits before failing, want 2", got)
			}
			if got := fe.pinnedWrites.Load(); got != 0 {
				t.Fatalf("%d commits/compactions ran with a scan iterator open", got)
			}
			if got := fe.maxBatchCount.Load(); got > maxOps {
				t.Fatalf("largest trim batch had %d ops, above %d (%d identities)", got, maxOps, nodeDBDeleteBatchSize)
			}
			onDisk, _ := nodeIDsOnDisk(t, eng)
			if got, want := len(onDisk), total-nodeDBDeleteBatchSize; got != want {
				t.Fatalf("after interrupted trim the engine holds %d identities, want %d (one batch committed)", got, want)
			}
			for _, id := range honest {
				if _, ok := onDisk[id]; !ok {
					t.Fatalf("honest peer %s deleted by the interrupted trim", id.ShortHex())
				}
			}

			// A clean reopen finishes trimming.
			fe2 := &faultEngine{KVEngine: eng}
			db, err := NewNodeDBWithLimits(fe2, clk, limits)
			if err != nil {
				t.Fatalf("reopen after interrupted trim: %v", err)
			}
			defer db.Close()
			if got := db.Len(); got != limits.MaxNodes {
				t.Fatalf("Len after resumed trim = %d, want %d", got, limits.MaxNodes)
			}
			for _, id := range honest {
				if !hasEntry(db, id) {
					t.Fatalf("honest peer %s trimmed on resume", id.ShortHex())
				}
			}
			if onDisk, _ := nodeIDsOnDisk(t, eng); len(onDisk) != limits.MaxNodes {
				t.Fatalf("engine holds %d identities after resumed trim, want %d", len(onDisk), limits.MaxNodes)
			}
			if got := fe2.pinnedWrites.Load(); got != 0 {
				t.Fatalf("%d commits/compactions ran with a scan iterator open on resume", got)
			}
			if got := fe2.maxBatchCount.Load(); got > maxOps {
				t.Fatalf("largest resumed trim batch had %d ops, above %d", got, maxOps)
			}
			if got := fe2.compacts.Load(); got != 1 {
				t.Fatalf("resumed trim compacted %d times, want 1", got)
			}
			checkNodeDBInvariants(t, db, eng)
		})
	}
}

// A version mismatch drops the stale records and writes the new version in a
// single atomic batch: a failed commit leaves the old nodeDB untouched.
func TestNodeDBVersionMismatchResetIsAtomic(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_701_500_000, 0).UTC())
	base := clk.Now().Unix()

	var buf [binary.MaxVarintLen64]byte
	vb := eng.NewBatch()
	if err := vb.Set(nodeDBVersionKey, buf[:binary.PutVarint(buf[:], NodeDBVersion-1)]); err != nil {
		t.Fatal(err)
	}
	unrelated := []byte("zz-unrelated")
	if err := vb.Set(unrelated, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := vb.Commit(false); err != nil {
		t.Fatal(err)
	}
	_ = vb.Close()
	ids := genNodeIDs(t, 20)
	for i, id := range ids {
		writeLegacyRecord(t, eng, id, net.IPv4(44, byte(i), 1, 1), base, base)
	}
	version := func() int64 {
		val, closer, err := eng.Get(nodeDBVersionKey)
		if err != nil {
			t.Fatal(err)
		}
		defer closer.Close()
		v, _ := binary.Varint(val)
		return v
	}

	fe := &faultEngine{KVEngine: eng}
	fe.failCommits.Store(true)
	if _, err := NewNodeDB(fe, clk); !errors.Is(err, errInjected) {
		t.Fatalf("open with failing commit = %v, want injected fault", err)
	}
	if onDisk, _ := nodeIDsOnDisk(t, eng); len(onDisk) != len(ids) || version() != NodeDBVersion-1 {
		t.Fatalf("failed reset was partially applied: %d records, version %d", len(onDisk), version())
	}

	fe.failCommits.Store(false)
	before := fe.commits.Load()
	db, err := NewNodeDB(fe, clk)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := fe.commits.Load() - before; got != 1 {
		t.Fatalf("version reset used %d commits, want 1 atomic batch", got)
	}
	if onDisk, keys := nodeIDsOnDisk(t, eng); len(onDisk) != 0 || keys != 0 || db.Len() != 0 {
		t.Fatalf("stale records survived the version reset: %d identities / %d keys", len(onDisk), keys)
	}
	if version() != NodeDBVersion {
		t.Fatalf("version = %d after reset, want %d", version(), NodeDBVersion)
	}
	if _, closer, err := eng.Get(unrelated); err != nil {
		t.Fatalf("key outside the n: range was touched: %v", err)
	} else {
		_ = closer.Close()
	}
	if fe.pinnedWrites.Load() != 0 || fe.compacts.Load() != 1 {
		t.Fatalf("reset: pinned writes %d, compactions %d (want 0, 1)", fe.pinnedWrites.Load(), fe.compacts.Load())
	}
}

// compactGateEngine instruments Compact: it can block on gate, fail a number
// of calls, and records overlapping calls and calls after the engine closed.
type compactGateEngine struct {
	storage.KVEngine
	gate     chan struct{} // when non-nil, Compact waits for it to close
	entered  chan struct{} // when non-nil, signalled as Compact starts
	delay    time.Duration
	failNext atomic.Int32

	compacts    atomic.Int32
	active      atomic.Int32
	overlapped  atomic.Bool
	engClosed   atomic.Bool
	afterClosed atomic.Bool
}

func (e *compactGateEngine) Compact(start, end []byte) error {
	e.compacts.Add(1)
	if e.active.Add(1) > 1 {
		e.overlapped.Store(true)
	}
	defer e.active.Add(-1)
	if e.engClosed.Load() {
		e.afterClosed.Store(true)
	}
	if e.entered != nil {
		select {
		case e.entered <- struct{}{}:
		default:
		}
	}
	if e.gate != nil {
		<-e.gate
	}
	if e.delay > 0 {
		time.Sleep(e.delay)
	}
	if e.engClosed.Load() {
		e.afterClosed.Store(true)
	}
	if e.failNext.Load() > 0 {
		e.failNext.Add(-1)
		return errInjected
	}
	return e.KVEngine.Compact(start, end)
}

func (e *compactGateEngine) Close() error {
	e.engClosed.Store(true)
	return e.KVEngine.Close()
}

// armCompaction makes the next ExpireNodes due for a compaction.
func armCompaction(db *NodeDB) {
	db.mu.Lock()
	db.deletesSinceCompact = max(db.deletesSinceCompact, nodeDBCompactAfterDeletes)
	db.mu.Unlock()
}

func TestNodeDBCloseJoinsSingleInFlightCompaction(t *testing.T) {
	t.Parallel()
	eng := &compactGateEngine{
		KVEngine: storage.NewMemEngine(),
		gate:     make(chan struct{}),
		entered:  make(chan struct{}, 1),
	}
	clk := common.NewMockClock(time.Unix(1_701_600_000, 0).UTC())
	db, err := NewNodeDB(eng, clk)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { close(eng.gate) })
	defer release() // never leave a compaction blocked if the test fails

	armCompaction(db)
	expired := make(chan error, 1)
	go func() {
		_, err := db.ExpireNodes(NodeDBExpiration, nil)
		expired <- err
	}()
	select {
	case <-eng.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("compaction never started")
	}

	// A second call while one compaction is in flight does not start another.
	armCompaction(db)
	second := make(chan error, 1)
	go func() {
		_, err := db.ExpireNodes(NodeDBExpiration, nil)
		second <- err
	}()
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-eng.entered:
		t.Fatal("a second compaction started while one was in flight")
	case <-time.After(5 * time.Second):
		t.Fatal("second ExpireNodes blocked behind the in-flight compaction")
	}
	if got := eng.compacts.Load(); got != 1 {
		t.Fatalf("%d compactions started, want 1 in flight", got)
	}

	closed := make(chan struct{})
	go func() {
		_ = db.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close returned while a compaction was still running")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return after the compaction finished")
	}
	if eng.active.Load() != 0 {
		t.Fatal("Close returned before the compaction finished")
	}
	// The caller-owned engine may now be closed.
	_ = eng.Close()
	if err := <-expired; err != nil {
		t.Fatalf("in-flight ExpireNodes: %v", err)
	}
	if _, err := db.ExpireNodes(NodeDBExpiration, nil); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("ExpireNodes after Close = %v, want ErrClosed", err)
	}
	if eng.compacts.Load() != 1 || eng.overlapped.Load() || eng.afterClosed.Load() {
		t.Fatalf("compactions=%d overlapped=%v afterEngineClose=%v", eng.compacts.Load(), eng.overlapped.Load(), eng.afterClosed.Load())
	}
}

func TestNodeDBFailedCompactionIsRetried(t *testing.T) {
	t.Parallel()
	mem := storage.NewMemEngine()
	defer mem.Close()
	eng := &compactGateEngine{KVEngine: mem}
	eng.failNext.Store(1)
	clk := common.NewMockClock(time.Unix(1_701_700_000, 0).UTC())
	db := newBoundedNodeDB(t, eng, clk, NodeDBMaxNodes, 1)

	// Real deletions: per-IP churn evicts all but one identity.
	ip := net.IPv4(203, 0, 113, 99)
	for _, id := range genNodeIDs(t, nodeDBCompactAfterDeletes+1) {
		mustBond(t, db, id, ip, clk.Now())
	}
	if _, err := db.ExpireNodes(NodeDBExpiration, nil); !errors.Is(err, errInjected) {
		t.Fatalf("ExpireNodes with failing compaction = %v, want injected fault", err)
	}
	db.mu.RLock()
	pending := db.deletesSinceCompact
	db.mu.RUnlock()
	if pending < nodeDBCompactAfterDeletes {
		t.Fatalf("failed compaction dropped its deletions (%d pending)", pending)
	}
	if _, err := db.ExpireNodes(NodeDBExpiration, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := eng.compacts.Load(); got != 2 {
		t.Fatalf("compactions = %d, want the failed one retried", got)
	}
	if _, err := db.ExpireNodes(NodeDBExpiration, nil); err != nil {
		t.Fatal(err)
	}
	if got := eng.compacts.Load(); got != 2 {
		t.Fatalf("compacted again without new deletions (%d)", got)
	}
	checkNodeDBInvariants(t, db, eng)
}

// Under -race: concurrent ExpireNodes calls never run two compactions at once,
// and no compaction runs once Close has returned and the engine was closed.
func TestNodeDBConcurrentExpireAndCloseNeverRaceCompaction(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_701_800_000, 0).UTC())
	for round := 0; round < 25; round++ {
		eng := &compactGateEngine{KVEngine: storage.NewMemEngine(), delay: 200 * time.Microsecond}
		db, err := NewNodeDB(eng, clk)
		if err != nil {
			t.Fatal(err)
		}
		var (
			wg     sync.WaitGroup
			start  = make(chan struct{})
			failed atomic.Pointer[error]
		)
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for {
					armCompaction(db)
					_, err := db.ExpireNodes(NodeDBExpiration, nil)
					if errors.Is(err, storage.ErrClosed) {
						return
					}
					if err != nil {
						failed.CompareAndSwap(nil, &err)
						return
					}
				}
			}()
		}
		close(start)
		time.Sleep(time.Duration(round%5) * time.Millisecond)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		_ = eng.Close()
		wg.Wait()
		if p := failed.Load(); p != nil {
			t.Fatalf("round %d: ExpireNodes: %v", round, *p)
		}
		if eng.overlapped.Load() {
			t.Fatalf("round %d: two compactions ran concurrently", round)
		}
		if eng.afterClosed.Load() {
			t.Fatalf("round %d: a compaction ran after Close returned and the engine closed", round)
		}
	}
}
