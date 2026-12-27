package chain

import (
	"bytes"
	"errors"
	"fmt"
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

// Regression tests for the ChainCache half of #76 (LUP-140).
//
// ChainCache keeps rollback patches for cache.RollbackCacheSize (100) heights,
// while the sync pipeline stages up to 256 heights per coalesced batch. A
// ChainCache written before the NomStore commit therefore could not be undone
// when that commit failed, or when the node crashed between the two writes: the
// cache led NomStore by more heights than it could pop and had to be wiped and
// rebuilt from height 1. Even a batch short enough to pop had already pruned the
// pre-batch rollback patches and exposed its inline account prunes to readers.
//
// CommitCoalescedBatch must only prepare the cache batch before bc.Commit()
// (writing nothing) and write it afterwards.

const (
	// ccMaxBatchLen is pipeline.DefaultMaxBatchSize, the largest batch the sync
	// pipeline hands to CommitCoalescedBatch.
	ccMaxBatchLen = 256
	// ccHistoryLen is the number of heights committed before the batch.
	ccHistoryLen = 60
	// ccReorgDepth is the reorg run after a rejected batch.
	ccReorgDepth = 30
	// ccPruneAckLag: the batch's first momentum carries an account block of
	// ccPruned acknowledging height base-ccPruneAckLag, which makes the cache
	// batch prune ccPruned's rows below that height.
	ccPruneAckLag = 5
)

var (
	ccPruned = testUserAddr(0x51) // has one ChainCache row per pre-batch height
	ccWriter = testUserAddr(0x52) // written by every batch height
)

// cachePrepFixture is a MomentumPool over fault-counting NomStore and
// ChainCache engines with ccHistoryLen committed heights. Every height h wrote
// ccPruned's ChainPlasma and fused QSR, so the cache holds a distinct row per
// height that an inline prune would delete.
type cachePrepFixture struct {
	nomMem, cacheMem *storage.MemEngine
	nomEng, cacheEng *coalescedFaultEngine
	nomStore         *storage.VersionedStore
	cc               *cache.ChainCache
	mp               *MomentumPool
	moms             []*nom.Momentum // moms[h-1] is the momentum at height h
}

func ccPlasmaAt(h uint64) common.Uint256 { return common.FromUint64(1_000_000 + h) }
func ccQsrAt(h uint64) common.Uint256    { return common.FromUint64(5_000_000 + 3*h) }

func ccPutFusedQsr(p *storage.Patch, addr types.Address, v common.Uint256) {
	k := cache.NomBeneficiaryQsrKey(addr)
	b32 := v.ToBytes32()
	p.Put(k[:], b32[:])
}

func ccPutPlasma(p *storage.Patch, addr types.Address, v common.Uint256) {
	b32 := v.ToBytes32()
	crPutChainPlasma(p, addr, b32[:])
}

func newCachePrepFixture(t *testing.T) *cachePrepFixture {
	t.Helper()
	fx := &cachePrepFixture{nomMem: storage.NewMemEngine(), cacheMem: storage.NewMemEngine()}
	t.Cleanup(func() { _ = fx.nomMem.Close(); _ = fx.cacheMem.Close() })
	fx.nomEng = &coalescedFaultEngine{KVEngine: fx.nomMem}
	fx.cacheEng = &coalescedFaultEngine{KVEngine: fx.cacheMem, commitErr: errInjectedCacheCommit}

	var err error
	fx.nomStore, err = storage.NewVersionedStore(fx.nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	fx.cc, err = cache.NewChainCache(fx.cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	fx.mp, err = NewMomentumPool(MomentumPoolConfig{NomStore: fx.nomStore, ChainCache: fx.cc})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	t.Cleanup(func() { _ = fx.mp.Close() })

	prev := types.ZeroHash
	for h := uint64(1); h <= ccHistoryLen; h++ {
		p := storage.NewPatch()
		ccPutPlasma(p, ccPruned, ccPlasmaAt(h))
		ccPutFusedQsr(p, ccPruned, ccQsrAt(h))
		m := makeMomentum(h, 1000+10*h, prev, types.ZeroHash)
		if err := fx.mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}); err != nil {
			t.Fatalf("AddMomentumTransaction(%d): %v", h, err)
		}
		fx.moms = append(fx.moms, m)
		prev = m.Hash
	}
	return fx
}

func (fx *cachePrepFixture) base() *nom.Momentum { return fx.moms[len(fx.moms)-1] }

// buildBatch stages n heights on the current NomStore frontier. Every height
// writes ccWriter's ChainPlasma. With prunes, the first momentum also carries a
// ccPruned account block acknowledging height frontier-ccPruneAckLag.
func (fx *cachePrepFixture) buildBatch(t *testing.T, n int, prunes bool) (*storage.BatchCommitter, []CoalescedMomentumItem) {
	t.Helper()
	bc, err := fx.nomStore.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	front := fx.nomStore.Frontier()
	prevHash, prevTs := front.Hash, 1000+10*front.Height
	items := make([]CoalescedMomentumItem, 0, n)
	for i := 0; i < n; i++ {
		h := front.Height + uint64(i) + 1
		p := storage.NewPatch()
		ccPutPlasma(p, ccWriter, common.FromUint64(9_000_000+h))
		m := makeMomentum(h, prevTs+10, prevHash, types.ZeroHash)
		fp, err := ensureMomentumFrontierPatch(m, p)
		if err != nil {
			bc.Abort()
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", h, err)
		}
		if err := bc.Stage(h, m.Hash, fp); err != nil {
			bc.Abort()
			t.Fatalf("bc.Stage(%d): %v", h, err)
		}
		var blocks []*nom.AccountBlock
		if prunes && i == 0 {
			ackH := front.Height - ccPruneAckLag
			blocks = []*nom.AccountBlock{{
				Address:              ccPruned,
				MomentumAcknowledged: types.HashHeight{Hash: fx.moms[ackH-1].Hash, Height: ackH},
			}}
		}
		items = append(items, CoalescedMomentumItem{
			Detailed:  &nom.DetailedMomentum{Momentum: m, AccountBlocks: blocks},
			FullPatch: fp,
		})
		prevHash, prevTs = m.Hash, m.TimestampUnix
	}
	return bc, items
}

type ccEngineCounts struct{ attempts, commits, deleteRanges int64 }

func ccCounts(e *coalescedFaultEngine) ccEngineCounts {
	return ccEngineCounts{e.commitAttempts.Load(), e.commits.Load(), e.deleteRanges.Load()}
}

func (c ccEngineCounts) since(c0 ccEngineCounts) ccEngineCounts {
	return ccEngineCounts{c.attempts - c0.attempts, c.commits - c0.commits, c.deleteRanges - c0.deleteRanges}
}

// ccDumpEngine returns every key-value pair in eng, in key order.
func ccDumpEngine(t *testing.T, eng storage.KVEngine) [][2][]byte {
	t.Helper()
	it, err := eng.NewIter(nil, nil)
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}
	defer it.Close()
	var out [][2][]byte
	for ok := it.First(); ok; ok = it.Next() {
		out = append(out, [2][]byte{bytes.Clone(it.Key()), bytes.Clone(it.Value())})
	}
	if err := it.Error(); err != nil {
		t.Fatalf("iterate engine: %v", err)
	}
	return out
}

// ccCopyEngine returns a new MemEngine holding exactly eng's current contents:
// the disk image a process that crashed at this instant would reopen.
func ccCopyEngine(t *testing.T, eng storage.KVEngine) *storage.MemEngine {
	t.Helper()
	cp := storage.NewMemEngine()
	t.Cleanup(func() { _ = cp.Close() })
	b := cp.NewBatch()
	defer b.Close()
	for _, kv := range ccDumpEngine(t, eng) {
		if err := b.Set(kv[0], kv[1]); err != nil {
			t.Fatalf("copy engine: %v", err)
		}
	}
	if err := b.Commit(false); err != nil {
		t.Fatalf("copy engine: %v", err)
	}
	return cp
}

func ccAssertSameDump(t *testing.T, label string, got, want [][2][]byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: engine holds %d keys, want %d", label, len(got), len(want))
	}
	for i := range got {
		if !bytes.Equal(got[i][0], want[i][0]) || !bytes.Equal(got[i][1], want[i][1]) {
			t.Fatalf("%s: engine entry %d = (%x, %x), want (%x, %x)", label, i, got[i][0], got[i][1], want[i][0], want[i][1])
		}
	}
}

// checkPreBatchRows reads every pre-batch ccPruned row up to maxH through the
// lock-free reader API and requires the exact value written at that height.
// An inline prune of the batch would make rows below base-ccPruneAckLag read 0.
func (fx *cachePrepFixture) checkPreBatchRows(maxH uint64) error {
	for h := uint64(1); h <= maxH; h++ {
		cp, err := fx.cc.GetChainPlasma(ccPruned, h)
		if err != nil || cp != ccPlasmaAt(h) {
			return fmt.Errorf("ChainPlasma(pruned,%d) = (%s, %v), want %s", h, cp.String(), err, ccPlasmaAt(h).String())
		}
		fq, err := fx.cc.GetBeneficiaryFusedQsr(ccPruned, h)
		if err != nil || fq != ccQsrAt(h) {
			return fmt.Errorf("FusedQsr(pruned,%d) = (%s, %v), want %s", h, fq.String(), err, ccQsrAt(h).String())
		}
	}
	return nil
}

func (fx *cachePrepFixture) cacheFrontier() types.HashHeight {
	return types.HashHeight{Hash: fx.cc.Hash(), Height: fx.cc.Height()}
}

// TestCommitCoalescedBatchRejectedBatchLeavesChainCacheUntouched rejects a
// batch whose NomStore bc.Commit() fails, for batch lengths below, at, and above
// the ChainCache rollback window (up to the pipeline maximum of 256). The
// ChainCache store must be byte-for-byte untouched, concurrent readers must
// never see the batch's inline prunes or a moved cache frontier, and a
// following depth-30 reorg must be an ordinary cache pop rather than a wipe and
// rebuild.
func TestCommitCoalescedBatchRejectedBatchLeavesChainCacheUntouched(t *testing.T) {
	for _, n := range []int{80, int(cache.RollbackCacheSize), ccMaxBatchLen} {
		t.Run(fmt.Sprintf("batch-%d", n), func(t *testing.T) {
			fx := newCachePrepFixture(t)
			base := fx.base().Identifier()
			before := ccDumpEngine(t, fx.cacheMem)

			// Concurrent lock-free readers run for the whole CommitCoalescedBatch call.
			var passes atomic.Int64
			var readerErr atomic.Pointer[error]
			fail := func(err error) { readerErr.CompareAndSwap(nil, &err) }
			stop := make(chan struct{})
			var stopOnce sync.Once
			var wg sync.WaitGroup
			t.Cleanup(func() {
				stopOnce.Do(func() { close(stop) })
				wg.Wait()
			})
			for r := 0; r < 3; r++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						select {
						case <-stop:
							return
						default:
						}
						if got := fx.cacheFrontier(); got != base {
							fail(fmt.Errorf("ChainCache frontier = %+v, want base %+v", got, base))
							return
						}
						if err := fx.checkPreBatchRows(base.Height); err != nil {
							fail(err)
							return
						}
						// The batch never becomes visible in the cache.
						if cp, err := fx.cc.GetChainPlasma(ccWriter, base.Height+uint64(n)); err != nil || !cp.IsZero() {
							fail(fmt.Errorf("ChainPlasma(writer) = (%s, %v), want 0: an unpublished batch row is visible", cp.String(), err))
							return
						}
						passes.Add(1)
					}
				}()
			}

			bc, items := fx.buildBatch(t, n, true)
			var points []coalescedHookPoint
			fx.mp.coalescedHook = func(p coalescedHookPoint) {
				points = append(points, p)
				// Hold the commit at this step until the readers have made
				// several more complete passes.
				start, deadline := passes.Load(), time.Now().Add(10*time.Second)
				for passes.Load() < start+10 && readerErr.Load() == nil {
					if time.Now().After(deadline) {
						fail(fmt.Errorf("readers made no progress while CommitCoalescedBatch was held at step %d", p))
						return
					}
					time.Sleep(50 * time.Microsecond)
				}
			}
			nom0, cache0 := ccCounts(fx.nomEng), ccCounts(fx.cacheEng)
			fx.nomEng.failCommits.Store(true)
			ev, err := fx.mp.CommitCoalescedBatch(bc, items)
			fx.nomEng.failCommits.Store(false)
			fx.mp.coalescedHook = nil
			stopOnce.Do(func() { close(stop) })
			wg.Wait()

			if p := readerErr.Load(); p != nil {
				t.Fatalf("concurrent reader during the rejected batch: %v", *p)
			}
			if passes.Load() == 0 {
				t.Fatalf("readers never completed a pass")
			}
			if !errors.Is(err, ErrLocalStateFailure) || !errors.Is(err, errInjectedCommit) || errors.Is(err, ErrCanonicalStateUncertain) {
				t.Fatalf("err = %v, want a clean local rejection wrapping the NomStore commit failure", err)
			}
			if ev != nil {
				t.Fatalf("CommitCoalescedBatch returned events for a rejected batch: %+v", ev)
			}
			want := []coalescedHookPoint{coalescedHookStaged, coalescedHookCachePrepared, coalescedHookRejected}
			if fmt.Sprint(points) != fmt.Sprint(want) {
				t.Fatalf("steps reached = %v, want %v", points, want)
			}
			if d := ccCounts(fx.nomEng).since(nom0); d.attempts != 1 || d.commits != 0 {
				t.Fatalf("NomStore engine commits attempted=%d succeeded=%d, want only the failing bc.Commit()", d.attempts, d.commits)
			}
			if d := ccCounts(fx.cacheEng).since(cache0); d != (ccEngineCounts{}) {
				t.Fatalf("ChainCache engine saw %+v during a batch rejected before publication, want no commit attempt and no DeleteRange", d)
			}
			ccAssertSameDump(t, "ChainCache store after the rejected batch", ccDumpEngine(t, fx.cacheMem), before)
			if got := fx.cacheFrontier(); got != base {
				t.Fatalf("ChainCache frontier = %+v, want base %+v", got, base)
			}
			if got := fx.nomStore.Frontier(); got != base {
				t.Fatalf("NomStore frontier = %+v, want base %+v", got, base)
			}

			// The rollback window is intact: a depth-30 reorg is one cache pop.
			target := fx.moms[base.Height-ccReorgDepth-1].Identifier()
			cache0 = ccCounts(fx.cacheEng)
			if err := fx.mp.RollbackTo(target.Height); err != nil {
				t.Fatalf("RollbackTo(%d) after the rejected batch: %v", target.Height, err)
			}
			if d := ccCounts(fx.cacheEng).since(cache0); d.deleteRanges != 0 || d.commits != 1 {
				t.Fatalf("depth-%d reorg after the rejected batch: ChainCache engine saw %+v, want a single pop commit and no wipe", ccReorgDepth, d)
			}
			if got := fx.cacheFrontier(); got != target {
				t.Fatalf("ChainCache frontier after reorg = %+v, want %+v", got, target)
			}
			if err := fx.checkPreBatchRows(target.Height); err != nil {
				t.Fatalf("after reorg: %v", err)
			}
			if cp, err := fx.cc.GetChainPlasma(ccPruned, base.Height); err != nil || cp != ccPlasmaAt(target.Height) {
				t.Fatalf("after reorg: ChainPlasma(pruned,%d) = (%s, %v), want the value at the new frontier %s",
					base.Height, cp.String(), err, ccPlasmaAt(target.Height).String())
			}

			// It ends exactly where a pool that never saw the batch ends.
			control := newCachePrepFixture(t)
			if err := control.mp.RollbackTo(target.Height); err != nil {
				t.Fatalf("control RollbackTo(%d): %v", target.Height, err)
			}
			ccAssertSameDump(t, "ChainCache store after reorg vs control", ccDumpEngine(t, fx.cacheMem), ccDumpEngine(t, control.cacheMem))

			// The rejected batch left no cache lock behind: a clean batch of
			// the same length (with its inline prunes) commits on the new tip.
			fx.moms = fx.moms[:target.Height]
			bc2, items2 := fx.buildBatch(t, n, true)
			ev2, err := fx.mp.CommitCoalescedBatch(bc2, items2)
			if err != nil {
				t.Fatalf("commit clean batch after the rejection: %v", err)
			}
			ev2.Notify()
			tip := items2[len(items2)-1].Detailed.Momentum.Identifier()
			if fx.cacheFrontier() != tip || fx.nomStore.Frontier() != tip {
				t.Fatalf("frontiers after clean batch: cache %+v nom %+v, want %+v", fx.cacheFrontier(), fx.nomStore.Frontier(), tip)
			}
			// Published now, the batch's inline prune is visible: only the
			// baseline row at the acknowledged height survives below it.
			ackH := target.Height - ccPruneAckLag
			if cp, err := fx.cc.GetChainPlasma(ccPruned, ackH-1); err != nil || !cp.IsZero() {
				t.Fatalf("ChainPlasma(pruned,%d) after the published batch = (%s, %v), want 0 (pruned)", ackH-1, cp.String(), err)
			}
			if cp, err := fx.cc.GetChainPlasma(ccPruned, ackH); err != nil || cp != ccPlasmaAt(ackH) {
				t.Fatalf("ChainPlasma(pruned,%d) after the published batch = (%s, %v), want baseline %s", ackH, cp.String(), err, ccPlasmaAt(ackH).String())
			}
		})
	}
}

// TestCommitCoalescedBatchCrashRecoveryNeverWipesChainCache takes the on-disk
// image of both stores at each point a crash can interrupt a 256-height
// coalesced commit, reopens it, and requires ChainCache startup recovery to be
// incremental: nothing to do before the NomStore commit, and a backfill of
// exactly the batch after it. The cache is never ahead of NomStore, so it is
// never wiped (ResetAll) and rebuilt from height 1.
func TestCommitCoalescedBatchCrashRecoveryNeverWipesChainCache(t *testing.T) {
	cases := []struct {
		name           string
		crashAt        coalescedHookPoint
		nomHasBatch    bool
		wantBackfilled uint64
		wantCommits    int64
	}{
		{name: "before-NomStore-commit", crashAt: coalescedHookCachePrepared},
		{name: "between-NomStore-and-cache-commit", crashAt: coalescedHookCommitted, nomHasBatch: true, wantBackfilled: ccMaxBatchLen, wantCommits: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newCachePrepFixture(t)
			base := fx.base().Identifier()
			// No prune targets: the fixture's momentums carry no account
			// blocks in NomStore for a backfill to derive them from.
			bc, items := fx.buildBatch(t, ccMaxBatchLen, false)
			tip := items[len(items)-1].Detailed.Momentum.Identifier()

			var nomImage, cacheImage *storage.MemEngine
			fx.mp.coalescedHook = func(p coalescedHookPoint) {
				if p == tc.crashAt {
					nomImage, cacheImage = ccCopyEngine(t, fx.nomMem), ccCopyEngine(t, fx.cacheMem)
				}
			}
			ev, err := fx.mp.CommitCoalescedBatch(bc, items)
			fx.mp.coalescedHook = nil
			if err != nil {
				t.Fatalf("CommitCoalescedBatch: %v", err)
			}
			ev.Notify()
			if nomImage == nil {
				t.Fatalf("crash point %d was never reached", tc.crashAt)
			}

			// Reopen the crash image.
			nomStore, err := storage.NewVersionedStore(nomImage, storage.DefaultVersionedOptions())
			if err != nil {
				t.Fatalf("reopen NomStore: %v", err)
			}
			cacheEng := &coalescedFaultEngine{KVEngine: cacheImage}
			cc, err := cache.NewChainCache(cacheEng)
			if err != nil {
				t.Fatalf("reopen ChainCache: %v", err)
			}
			wantNom := base
			if tc.nomHasBatch {
				wantNom = tip
			}
			if got := nomStore.Frontier(); got != wantNom {
				t.Fatalf("crash image NomStore frontier = %+v, want %+v", got, wantNom)
			}
			if got := (types.HashHeight{Hash: cc.Hash(), Height: cc.Height()}); got != base {
				t.Fatalf("crash image ChainCache frontier = %+v, want the pre-batch frontier %+v (never ahead of NomStore)", got, base)
			}

			backfilled, err := cc.Init(&nomMomentumSource{store: nomStore})
			if err != nil {
				t.Fatalf("ChainCache.Init on the crash image: %v", err)
			}
			if backfilled != tc.wantBackfilled {
				t.Fatalf("ChainCache.Init backfilled %d heights, want %d (a rebuild from height 1 backfills %d)",
					backfilled, tc.wantBackfilled, wantNom.Height)
			}
			if d := ccCounts(cacheEng); d.deleteRanges != 0 || d.commits != tc.wantCommits {
				t.Fatalf("recovery: ChainCache engine saw %+v, want %d commit(s) and no wipe", d, tc.wantCommits)
			}

			mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: nomStore, ChainCache: cc})
			if err != nil {
				t.Fatalf("NewMomentumPool on the crash image: %v", err)
			}
			defer mp.Close()
			if got := (types.HashHeight{Hash: cc.Hash(), Height: cc.Height()}); got != wantNom {
				t.Fatalf("recovered ChainCache frontier = %+v, want %+v", got, wantNom)
			}
			if !tc.nomHasBatch {
				return
			}

			// The recovered cache is the cache of the node that did not crash.
			ccAssertSameDump(t, "recovered ChainCache store vs uncrashed node", ccDumpEngine(t, cacheImage), ccDumpEngine(t, fx.cacheMem))
			for _, h := range []uint64{1, base.Height, base.Height + 1, tip.Height} {
				got, gerr := cc.GetChainPlasma(ccWriter, h)
				want, werr := fx.cc.GetChainPlasma(ccWriter, h)
				if gerr != nil || werr != nil || got != want {
					t.Fatalf("ChainPlasma(writer,%d): recovered (%s,%v) uncrashed (%s,%v)", h, got.String(), gerr, want.String(), werr)
				}
			}

			// And it kept its rollback window: a depth-30 reorg is one pop.
			c0 := ccCounts(cacheEng)
			if err := mp.RollbackTo(tip.Height - ccReorgDepth); err != nil {
				t.Fatalf("RollbackTo(%d) after recovery: %v", tip.Height-ccReorgDepth, err)
			}
			if d := ccCounts(cacheEng).since(c0); d.deleteRanges != 0 || d.commits != 1 {
				t.Fatalf("depth-%d reorg after recovery: ChainCache engine saw %+v, want a single pop commit and no wipe", ccReorgDepth, d)
			}
			if cc.Height() != tip.Height-ccReorgDepth {
				t.Fatalf("ChainCache height after reorg = %d, want %d", cc.Height(), tip.Height-ccReorgDepth)
			}
		})
	}
}

// TestCommitCoalescedBatchChainCacheWriteFailureIsFatal covers the commit half
// of the split on a 256-height batch: the ChainCache engine write fails after
// bc.Commit() published the batch. That can no longer be a clean rejection. The
// batch is rolled back and ErrCanonicalStateUncertain is returned, and the
// cache (never written) is neither popped nor wiped.
func TestCommitCoalescedBatchChainCacheWriteFailureIsFatal(t *testing.T) {
	for _, rollbackFails := range []bool{false, true} {
		name := "rollback-succeeds"
		if rollbackFails {
			name = "rollback-fails"
		}
		t.Run(name, func(t *testing.T) {
			fx := newCachePrepFixture(t)
			base := fx.base().Identifier()
			before := ccDumpEngine(t, fx.cacheMem)
			bc, items := fx.buildBatch(t, ccMaxBatchLen, true)
			tip := items[len(items)-1].Detailed.Momentum.Identifier()

			var points []coalescedHookPoint
			fx.mp.coalescedHook = func(p coalescedHookPoint) {
				points = append(points, p)
				if p == coalescedHookCommitted {
					fx.nomEng.failRollbackReads.Store(rollbackFails)
				}
			}
			// Armed for the whole call: nothing may write the cache store
			// before the NomStore commit.
			nom0, cache0 := ccCounts(fx.nomEng), ccCounts(fx.cacheEng)
			fx.cacheEng.failCommits.Store(true)
			ev, err := fx.mp.CommitCoalescedBatch(bc, items)
			fx.cacheEng.failCommits.Store(false)
			fx.nomEng.failRollbackReads.Store(false)
			fx.mp.coalescedHook = nil

			if !errors.Is(err, ErrCanonicalStateUncertain) || !errors.Is(err, errInjectedCacheCommit) {
				t.Fatalf("err = %v, want ErrCanonicalStateUncertain joined with the ChainCache write failure", err)
			}
			if errors.Is(err, ErrLocalStateFailure) {
				t.Fatalf("err = %v: a failure after bc.Commit() reported as a clean local rejection", err)
			}
			if ev != nil {
				t.Fatalf("CommitCoalescedBatch returned events for a rejected batch: %+v", ev)
			}
			want := []coalescedHookPoint{coalescedHookStaged, coalescedHookCachePrepared, coalescedHookCommitted}
			if fmt.Sprint(points) != fmt.Sprint(want) {
				t.Fatalf("steps reached = %v, want %v", points, want)
			}
			// One failed cache write, after the NomStore commit; no pop, no wipe.
			if d := ccCounts(fx.cacheEng).since(cache0); d != (ccEngineCounts{attempts: 1}) {
				t.Fatalf("ChainCache engine saw %+v, want exactly the one failed batch write", d)
			}
			ccAssertSameDump(t, "ChainCache store after the failed write", ccDumpEngine(t, fx.cacheMem), before)
			if got := fx.cacheFrontier(); got != base {
				t.Fatalf("ChainCache frontier = %+v, want base %+v", got, base)
			}

			nomDelta := ccCounts(fx.nomEng).since(nom0)
			if rollbackFails {
				if !errors.Is(err, errInjectedRollbackRead) {
					t.Fatalf("err = %v, want the rollback failure joined in", err)
				}
				if nomDelta.commits != 1 {
					t.Fatalf("NomStore engine commits = %d, want only the published batch", nomDelta.commits)
				}
				if got := fx.nomStore.Frontier(); got != tip {
					t.Fatalf("NomStore frontier = %+v, want the unpopped batch tip %+v", got, tip)
				}
				return
			}
			if nomDelta.commits != 2 {
				t.Fatalf("NomStore engine commits = %d, want 2 (the published batch and its rollback)", nomDelta.commits)
			}
			for name, got := range map[string]types.HashHeight{
				"NomStore":        fx.nomStore.Frontier(),
				"SporkIndex":      fx.mp.SporkIndex().Identifier(),
				"DelegationIndex": fx.mp.DelegationIndex().Identifier(),
				"TimestampIndex":  fx.mp.TimestampIndex().Identifier(),
			} {
				if got != base {
					t.Fatalf("%s identifier = %+v, want rolled back to base %+v", name, got, base)
				}
			}
			if err := fx.checkPreBatchRows(base.Height); err != nil {
				t.Fatalf("after the failed write: %v", err)
			}

			// The failed write released the cache: the same batch commits.
			bc2, items2 := fx.buildBatch(t, ccMaxBatchLen, true)
			ev2, err := fx.mp.CommitCoalescedBatch(bc2, items2)
			if err != nil {
				t.Fatalf("re-commit after the cache write failure: %v", err)
			}
			ev2.Notify()
			if fx.cacheFrontier() != tip || fx.nomStore.Frontier() != tip {
				t.Fatalf("frontiers after re-commit: cache %+v nom %+v, want %+v", fx.cacheFrontier(), fx.nomStore.Frontier(), tip)
			}
		})
	}
}
