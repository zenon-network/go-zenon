package protocol_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-193 (#56): a Downloader session that hits a local *ImportDeferredError
// must keep the honest origin, credit the committed prefix, retain the
// uncommitted suffix (and anything queued behind it) without re-fetching it,
// and import it once RetryAfter has elapsed.

// deferralHoldWindow is the real-time window during which a frozen mock clock
// keeps a deferral pending; it spans many 50ms SynchroniseWith loop ticks, so
// any tight-loop re-fetch, re-import or session restart would show up.
const deferralHoldWindow = 400 * time.Millisecond

// countingSyncPeer serves a fixed chain to a Downloader and counts every header
// and block request.
type countingSyncPeer struct {
	*trackingSyncPeer
	mu         sync.Mutex
	hdrReqs    int
	blockByReq map[types.Hash]int
}

func newCountingSyncPeer(
	id p2p.NodeID,
	dl func() *protocol.Downloader,
	hashAt func(height uint64) (types.Hash, bool),
	blockOf func(h types.Hash) (*nom.DetailedMomentum, bool),
	tipHash types.Hash,
	tipHeight uint64,
) *countingSyncPeer {
	p := &countingSyncPeer{
		trackingSyncPeer: &trackingSyncPeer{id: id, headHash: tipHash, headHeight: tipHeight},
		blockByReq:       make(map[types.Hash]int),
	}
	p.onReqHashes = func(from, count uint64) error {
		p.mu.Lock()
		p.hdrReqs++
		p.mu.Unlock()
		// Canonical GetBlockHashesFromNumber replies are newest-first.
		out := make([]types.Hash, 0, count)
		for i := count; i > 0; i-- {
			if h, ok := hashAt(from + i - 1); ok {
				out = append(out, h)
			}
		}
		dl().DeliverHashes(id, out)
		return nil
	}
	p.onReqBlocks = func(hs []types.Hash) error {
		out := make([]*nom.DetailedMomentum, 0, len(hs))
		p.mu.Lock()
		for _, h := range hs {
			p.blockByReq[h]++
		}
		p.mu.Unlock()
		for _, h := range hs {
			if dm, ok := blockOf(h); ok {
				out = append(out, dm)
			}
		}
		dl().DeliverBlocks(id, out)
		return nil
	}
	return p
}

func (p *countingSyncPeer) headerRequests() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hdrReqs
}

// maxBlockRequests returns the highest number of times any single hash was
// requested, and that hash.
func (p *countingSyncPeer) maxBlockRequests() (int, types.Hash) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var (
		worst int
		which types.Hash
	)
	for h, n := range p.blockByReq {
		if n > worst {
			worst, which = n, h
		}
	}
	return worst, which
}

func (p *countingSyncPeer) blockRequests(h types.Hash) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.blockByReq[h]
}

func runSyncAsync(t *testing.T, dl *protocol.Downloader, origin protocol.SyncPeer) (<-chan error, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	errCh := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		errCh <- dl.SynchroniseWith(ctx, origin)
	}()
	return errCh, func() {
		cancel()
		<-done
	}
}

func requireSessionAlive(t *testing.T, errCh <-chan error) {
	t.Helper()
	select {
	case err := <-errCh:
		t.Fatalf("sync session ended while the import deferral was pending: %v", err)
	default:
	}
}

func waitSyncDone(t *testing.T, errCh <-chan error) {
	t.Helper()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("SynchroniseWith after cooldown expiry: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("sync session did not complete after cooldown expiry")
	}
}

func requireOriginKept(t *testing.T, dl *protocol.Downloader, peer *countingSyncPeer, dropped *atomic.Bool, q *protocol.PeerQuarantine) {
	t.Helper()
	if disc, reason := peer.isDisconnected(); disc {
		t.Fatalf("honest origin disconnected (%v) over a local import deferral", reason)
	}
	if dropped.Load() {
		t.Fatalf("honest origin dropped via OnDropPeer over a local import deferral")
	}
	if dl.IsUnproductive(peer.id) {
		t.Fatalf("honest origin marked unproductive over a local import deferral")
	}
	if q != nil && q.IsQuarantined(peer.id) {
		t.Fatalf("honest origin quarantined over a local import deferral")
	}
}

// End-to-end SynchroniseWith against a real ReorgManager, in both the direct
// ImportBatch shape and the production PreverifyBatch + ImportPreverified
// shape. A cooled-down candidate at ext[cooledIdx]:
//
//	(a) the fast-path prefix ext[:cooledIdx] commits and is credited;
//	(b) the uncommitted suffix is neither re-fetched nor re-imported (and the
//	    session is not restarted) while RetryAfter is pending;
//	(c) the origin stays connected, unquarantined and productive;
//	(d) after RetryAfter the retained suffix imports cleanly, every momentum
//	    executed and requested exactly once.
func TestReorgDeferredDownloaderRetainsSuffixAcrossCooldown(t *testing.T) {
	const extLen = 6
	for _, mode := range []deferredImportMode{modeDirect, modePreverified} {
		for _, cooledIdx := range []int{0, 3} {
			t.Run(fmt.Sprintf("%s/cooled-at-%d", mode, cooledIdx), func(t *testing.T) {
				h := newDeferredHarness(t, mode)
				defer h.close()
				env := h.env
				ext := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, extLen, 10)
				tip := ext[extLen-1].Momentum
				cooled := ext[cooledIdx].Momentum.Hash
				byHeight := make(map[uint64]types.Hash, extLen)
				byHash := make(map[types.Hash]*nom.DetailedMomentum, extLen)
				for _, dm := range ext {
					byHeight[dm.Momentum.Height] = dm.Momentum.Hash
					byHash[dm.Momentum.Hash] = dm
				}

				var (
					imports      atomic.Int32
					deferredSeen = make(chan struct{})
					deferredOnce sync.Once
					dropped      atomic.Bool
				)
				observe := func(outcome protocol.ReorgOutcome, err error) (protocol.ReorgOutcome, error) {
					imports.Add(1)
					if protocol.IsImportDeferred(err) {
						deferredOnce.Do(func() { close(deferredSeen) })
					}
					return outcome, err
				}
				cfg := protocol.DownloaderConfig{
					CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
					HasMomentum: func(hh types.Hash) bool {
						ms, rel := env.mp.GetFrontierMomentumStore()
						if ms == nil {
							return false
						}
						defer rel()
						m, err := ms.ByHash(hh)
						return err == nil && m != nil
					},
					Quarantine: h.rm.Quarantine(),
					OnDropPeer: func(p2p.NodeID, p2p.DiscReason) { dropped.Store(true) },
					Clock:      env.clock,
				}
				if mode == modePreverified {
					cfg.PreverifyBatch = h.pipe.Preverify
					cfg.ImportPreverified = func(ctx context.Context, attr protocol.BatchAttribution, pre []*pipeline.PreverifiedDetailed) (protocol.ReorgOutcome, error) {
						return observe(h.rm.ApplyAttributedBatchPreverified(ctx, attr, pre))
					}
				} else {
					cfg.ImportBatch = func(ctx context.Context, attr protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
						return observe(h.rm.ApplyAttributedBatch(ctx, attr, batch))
					}
				}
				dl := protocol.NewDownloader(cfg)
				peer := newCountingSyncPeer(makeNodeID(5620), func() *protocol.Downloader { return dl },
					func(height uint64) (types.Hash, bool) { hh, ok := byHeight[height]; return hh, ok },
					func(hh types.Hash) (*nom.DetailedMomentum, bool) { dm, ok := byHash[hh]; return dm, ok },
					tip.Hash, tip.Height)
				dl.RegisterPeer(peer)

				h.rm.EmbeddedReceiveCache().MarkDeferred(cooled, errors.New("far embedded receive"))
				errCh, stop := runSyncAsync(t, dl, peer)
				defer stop()

				waitClosed(t, deferredSeen, "the session import to be deferred")
				waitFor(t, "the deferred chunk to be drained and retained", func() bool { return dl.InFlightImportCount() == 0 })

				// (a) Prefix committed and credited.
				wantHeight := uint64(1 + cooledIdx)
				if env.mp.Height() != wantHeight {
					t.Fatalf("frontier after deferral = %d, want prefix height %d", env.mp.Height(), wantHeight)
				}

				// (b) Hold the cooldown (frozen mock clock) across many loop ticks.
				hdrAtDefer := peer.headerRequests()
				time.Sleep(deferralHoldWindow)
				requireSessionAlive(t, errCh)
				if got := imports.Load(); got != 1 {
					t.Fatalf("import attempts during the pending deferral = %d, want 1 (no tight-loop re-import)", got)
				}
				if got := peer.headerRequests(); got != hdrAtDefer {
					t.Fatalf("header requests grew %d -> %d during the deferral (session restarted / re-fetched)", hdrAtDefer, got)
				}
				for i, dm := range ext {
					if n := peer.blockRequests(dm.Momentum.Hash); n != 1 {
						t.Fatalf("ext[%d] requested %d times during the deferral, want exactly 1 (no re-fetch)", i, n)
					}
				}
				if env.mp.Height() != wantHeight {
					t.Fatalf("frontier moved to %d before RetryAfter elapsed", env.mp.Height())
				}
				h.requireSealCounts(t, ext, func(i int) int {
					if i < cooledIdx {
						return 1
					}
					return 0
				})

				// (c) Honest origin kept.
				requireOriginKept(t, dl, peer, &dropped, h.rm.Quarantine())

				// (d) RetryAfter elapses: the retained suffix imports cleanly.
				env.clock.Advance(protocol.ImportDeferredCooldown)
				waitSyncDone(t, errCh)
				if env.mp.Height() != tip.Height || env.mp.Hash() != tip.Hash {
					t.Fatalf("frontier = (%d,%s), want tip (%d,%s)", env.mp.Height(), env.mp.Hash(), tip.Height, tip.Hash)
				}
				if got := imports.Load(); got != 2 {
					t.Fatalf("import attempts overall = %d, want 2 (deferred + one post-expiry retry)", got)
				}
				if worst, which := peer.maxBlockRequests(); worst != 1 {
					t.Fatalf("block %s requested %d times, want every block exactly once", which, worst)
				}
				h.requireSealCounts(t, ext, func(int) int { return 1 })
				requireOriginKept(t, dl, peer, &dropped, h.rm.Quarantine())
			})
		}
	}
}

// Multi-chunk retention: when the deferred chunk has further chunks queued
// behind it in the async importer, the importer stops at the deferral; every
// queued chunk must be retained (not lost to inFlightImportSet, not re-fetched)
// and imported in order after RetryAfter.
func TestReorgDeferredDownloaderRetainsChunksQueuedBehindDeferral(t *testing.T) {
	clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs+5000), 0).UTC())
	const (
		total  = 2*protocol.MaxBlockProcess + 50 // heights 2..563: the deferred chunk always has a tail
		deferH = uint64(300)
		retry  = 10 * time.Second
	)
	genHash := makeHash(1)
	hashesByNum := make(map[uint64]types.Hash, total)
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, total)
	prev := genHash
	for hgt := uint64(2); hgt <= 1+total; hgt++ {
		// Authentic headers: the Downloader caches only momentums that are
		// what their hash names (LUP-184).
		dm := authenticHeaderAt(hgt, prev, 300_000+hgt)
		mh := dm.Momentum.Hash
		blocksByHash[mh] = dm
		hashesByNum[hgt] = mh
		prev = mh
	}
	tipHash := hashesByNum[1+total]

	var (
		headMu        sync.Mutex
		curH          uint64 = 1
		curHsh               = genHash
		canon                = map[types.Hash]bool{genHash: true}
		importedTimes        = map[uint64]int{}
		deferredAt    time.Time
		retriedAt     time.Time
		queuedBehind  int
		deferredOnce  atomic.Bool
		calls         atomic.Int32
		deferredSeen  = make(chan struct{})
		dropped       atomic.Bool
	)
	var dl *protocol.Downloader
	dl = protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) {
			headMu.Lock()
			defer headMu.Unlock()
			return curHsh, curH
		},
		HasMomentum: func(h types.Hash) bool {
			headMu.Lock()
			defer headMu.Unlock()
			return canon[h]
		},
		ImportBatch: func(_ context.Context, _ protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			calls.Add(1)
			first, last := batch[0].Momentum.Height, batch[len(batch)-1].Momentum.Height
			holdsDeferred := first <= deferH && deferH <= last
			deferNow := holdsDeferred && deferredOnce.CompareAndSwap(false, true)
			queued := 0
			if deferNow {
				// Keep the deferred chunk in the importer until the session has
				// queued at least one more chunk behind it.
				deadline := time.Now().Add(10 * time.Second)
				for dl.InFlightImportCount() <= len(batch) {
					if time.Now().After(deadline) {
						return protocol.ReorgOutcome{}, errors.New("test: no chunk was queued behind the deferred chunk")
					}
					time.Sleep(time.Millisecond)
				}
				queued = dl.InFlightImportCount() - len(batch)
			}

			headMu.Lock()
			defer headMu.Unlock()
			if holdsDeferred && !deferNow && retriedAt.IsZero() {
				retriedAt = clk.Now()
			}
			imported := 0
			for _, dm := range batch {
				m := dm.Momentum
				if deferNow && m.Height == deferH {
					deferredAt = clk.Now()
					queuedBehind = queued
					close(deferredSeen)
					return protocol.ReorgOutcome{Imported: imported, NewHeight: curH, NewHash: curHsh},
						&protocol.ImportDeferredError{MomentumHash: m.Hash, RetryAfter: retry}
				}
				if m.Height != curH+1 || m.PreviousHash != curHsh {
					return protocol.ReorgOutcome{Imported: imported, NewHeight: curH, NewHash: curHsh}, protocol.ErrBatchNonContiguous
				}
				curH, curHsh = m.Height, m.Hash
				canon[m.Hash] = true
				importedTimes[m.Height]++
				imported++
			}
			return protocol.ReorgOutcome{Imported: imported, NewHeight: curH, NewHash: curHsh}, nil
		},
		OnDropPeer: func(p2p.NodeID, p2p.DiscReason) { dropped.Store(true) },
		Clock:      clk,
	})
	origin := newCountingSyncPeer(makeNodeID(5630), func() *protocol.Downloader { return dl },
		func(height uint64) (types.Hash, bool) { h, ok := hashesByNum[height]; return h, ok },
		func(h types.Hash) (*nom.DetailedMomentum, bool) { dm, ok := blocksByHash[h]; return dm, ok },
		tipHash, 1+total)
	dl.RegisterPeer(origin)

	errCh, stop := runSyncAsync(t, dl, origin)
	defer stop()

	waitClosed(t, deferredSeen, "the session import to be deferred")
	waitFor(t, "the deferred and queued chunks to be drained and retained", func() bool { return dl.InFlightImportCount() == 0 })

	headMu.Lock()
	gotH, behind := curH, queuedBehind
	headMu.Unlock()
	if behind < 1 {
		t.Fatalf("no chunk was queued behind the deferred chunk (queued=%d)", behind)
	}
	if gotH != deferH-1 {
		t.Fatalf("frontier after deferral = %d, want committed prefix up to %d", gotH, deferH-1)
	}

	callsAtDefer := calls.Load()
	time.Sleep(deferralHoldWindow)
	requireSessionAlive(t, errCh)
	if got := calls.Load(); got != callsAtDefer {
		t.Fatalf("ImportBatch calls grew %d -> %d before RetryAfter elapsed", callsAtDefer, got)
	}
	if worst, which := origin.maxBlockRequests(); worst > 1 {
		t.Fatalf("block %s re-fetched (%d requests) during the deferral", which, worst)
	}
	requireOriginKept(t, dl, origin, &dropped, nil)

	clk.Advance(retry)
	waitSyncDone(t, errCh)

	headMu.Lock()
	defer headMu.Unlock()
	if curH != 1+total || curHsh != tipHash {
		t.Fatalf("synced to (%d,%s), want tip (%d,%s)", curH, curHsh, 1+total, tipHash)
	}
	for hgt := uint64(2); hgt <= 1+total; hgt++ {
		if importedTimes[hgt] != 1 {
			t.Fatalf("height %d imported %d times, want exactly 1", hgt, importedTimes[hgt])
		}
	}
	if retriedAt.Before(deferredAt.Add(retry)) {
		t.Fatalf("deferred momentum retried at %s, before RetryAfter expiry %s", retriedAt, deferredAt.Add(retry))
	}
	if worst, which := origin.maxBlockRequests(); worst != 1 {
		t.Fatalf("block %s requested %d times, want every block exactly once", which, worst)
	}
	requireOriginKept(t, dl, origin, &dropped, nil)
}

// -----------------------------------------------------------------------------
// Bounded deferral retry (LUP-193 review): a session retries a deferred
// momentum at most once. A second consecutive deferral of the same momentum, or
// a deferral that arrives after the origin left, ends the session with the
// deferral error and no penalty for any peer, so syncLoop can select again.
// -----------------------------------------------------------------------------

// boundedDeferralRetryAfter is the RetryAfter every deferral in these tests
// carries; boundedDeferralRound is how far the mock clock moves per round (31s,
// under the 36s StallTimeout).
const (
	boundedDeferralRetryAfter = protocol.ImportDeferredCooldown
	boundedDeferralRound      = boundedDeferralRetryAfter + time.Second
)

// deferralSyncWorld is a mock-chain sync fixture: an importer that extends a
// mock canonical head strictly linearly and defers chosen momentums on demand,
// plus peers that each advertise their own header chain. Blocks are served from
// one shared map, so whichever peer the multi-peer fetcher asks can serve them.
type deferralSyncWorld struct {
	clk *common.MockClock
	dl  *protocol.Downloader

	// deferIf decides whether the attempt-th import attempt of a momentum is
	// deferred. beforeImport runs at the start of the call-th importer call,
	// with its batch, outside the fixture lock.
	deferIf      func(h types.Hash, attempt int) bool
	beforeImport func(call int, batch []*nom.DetailedMomentum)

	mu       sync.Mutex
	curH     uint64
	curHash  types.Hash
	canon    map[types.Hash]bool
	blocks   map[types.Hash]*nom.DetailedMomentum
	calls    int
	attempts map[types.Hash]int
	deferred map[types.Hash]int
	peers    []*countingSyncPeer
	dropped  atomic.Bool
}

func newDeferralSyncWorld(mode deferredImportMode) *deferralSyncWorld {
	genesis := makeHash(1)
	w := &deferralSyncWorld{
		clk:      common.NewMockClock(time.Unix(int64(protoTestGenesisTs+9000), 0).UTC()),
		curH:     1,
		curHash:  genesis,
		canon:    map[types.Hash]bool{genesis: true},
		blocks:   make(map[types.Hash]*nom.DetailedMomentum),
		attempts: make(map[types.Hash]int),
		deferred: make(map[types.Hash]int),
	}
	cfg := protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.curHash, w.curH
		},
		HasMomentum: func(h types.Hash) bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.canon[h]
		},
		OnDropPeer: func(p2p.NodeID, p2p.DiscReason) { w.dropped.Store(true) },
		Clock:      w.clk,
	}
	if mode == modePreverified {
		cfg.PreverifyBatch = func(_ context.Context, batch []*nom.DetailedMomentum) ([]*pipeline.PreverifiedDetailed, error) {
			pre := make([]*pipeline.PreverifiedDetailed, len(batch))
			for i, dm := range batch {
				pre[i] = &pipeline.PreverifiedDetailed{Detailed: dm}
			}
			return pre, nil
		}
		cfg.ImportPreverified = func(_ context.Context, _ protocol.BatchAttribution, pre []*pipeline.PreverifiedDetailed) (protocol.ReorgOutcome, error) {
			batch := make([]*nom.DetailedMomentum, len(pre))
			for i, p := range pre {
				batch[i] = p.Detailed
			}
			return w.importBatch(batch)
		}
	} else {
		cfg.ImportBatch = func(_ context.Context, _ protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			return w.importBatch(batch)
		}
	}
	w.dl = protocol.NewDownloader(cfg)
	return w
}

func (w *deferralSyncWorld) importBatch(batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
	w.mu.Lock()
	w.calls++
	call := w.calls
	w.mu.Unlock()
	if w.beforeImport != nil {
		w.beforeImport(call, batch)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	imported := 0
	outcome := func() protocol.ReorgOutcome {
		return protocol.ReorgOutcome{Imported: imported, NewHeight: w.curH, NewHash: w.curHash}
	}
	for _, dm := range batch {
		m := dm.Momentum
		if m.Height > w.curH+1 {
			// The batch no longer attaches to the head (see rollbackTo).
			return outcome(), protocol.ErrBatchMisplaced
		}
		if m.Height != w.curH+1 || m.PreviousHash != w.curHash {
			return outcome(), protocol.ErrBatchNonContiguous
		}
		w.attempts[m.Hash]++
		if w.deferIf != nil && w.deferIf(m.Hash, w.attempts[m.Hash]) {
			w.deferred[m.Hash]++
			return outcome(), &protocol.ImportDeferredError{MomentumHash: m.Hash, RetryAfter: boundedDeferralRetryAfter}
		}
		w.curH, w.curHash = m.Height, m.Hash
		w.canon[m.Hash] = true
		imported++
	}
	return outcome(), nil
}

// extend adds momentums for heights from..to on top of parent and returns them
// by height.
func (w *deferralSyncWorld) extend(seed uint64, parent types.Hash, from, to uint64) map[uint64]types.Hash {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[uint64]types.Hash, to-from+1)
	prev := parent
	for hgt := from; hgt <= to; hgt++ {
		// Authentic headers (LUP-184); the seed keeps chains built on one
		// parent apart.
		dm := authenticHeaderAt(hgt, prev, seed+hgt)
		mh := dm.Momentum.Hash
		w.blocks[mh] = dm
		out[hgt] = mh
		prev = mh
	}
	return out
}

// rollbackTo moves the mock canonical head back to height on chain, as a reorg
// arriving through another import path would.
func (w *deferralSyncWorld) rollbackTo(height uint64, chain map[uint64]types.Hash) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for hgt, h := range chain {
		if hgt > height {
			delete(w.canon, h)
		}
	}
	w.curH, w.curHash = height, chain[height]
}

// commitElsewhere advances the mock canonical head through heights from..to of
// chain without going through the session importer, as gossip via the Fetcher
// would.
func (w *deferralSyncWorld) commitElsewhere(chain map[uint64]types.Hash, from, to uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for hgt := from; hgt <= to; hgt++ {
		w.canon[chain[hgt]] = true
		w.curH, w.curHash = hgt, chain[hgt]
	}
}

// requireCache fails unless the session block cache holds exactly want
// momentums and its byte total matches what was charged for them.
func (w *deferralSyncWorld) requireCache(t *testing.T, when string, want int) {
	t.Helper()
	if got := w.dl.CachedBlockCount(); got != want {
		t.Fatalf("cached momentums %s = %d, want %d", when, got, want)
	}
	if err := w.dl.CacheAccountingErr(); err != nil {
		t.Fatalf("block cache accounting %s: %v", when, err)
	}
}

// addPeer registers a peer advertising the header chain made of segments, with
// its tip at tipHeight.
func (w *deferralSyncWorld) addPeer(id uint64, tipHeight uint64, segments ...map[uint64]types.Hash) *countingSyncPeer {
	hashAt := func(height uint64) (types.Hash, bool) {
		for _, seg := range segments {
			if h, ok := seg[height]; ok {
				return h, true
			}
		}
		return types.Hash{}, false
	}
	tip, _ := hashAt(tipHeight)
	p := newCountingSyncPeer(makeNodeID(id), func() *protocol.Downloader { return w.dl }, hashAt,
		func(h types.Hash) (*nom.DetailedMomentum, bool) {
			w.mu.Lock()
			defer w.mu.Unlock()
			dm, ok := w.blocks[h]
			return dm, ok
		}, tip, tipHeight)
	w.dl.RegisterPeer(p)
	w.peers = append(w.peers, p)
	return p
}

func (w *deferralSyncWorld) head() (types.Hash, uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.curHash, w.curH
}

func (w *deferralSyncWorld) importCalls() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}

func (w *deferralSyncWorld) deferrals(h types.Hash) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.deferred[h]
}

func (w *deferralSyncWorld) importAttempts(h types.Hash) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.attempts[h]
}

// requireFetchedOnce fails unless every momentum of chain was requested exactly
// once across all peers: retained momentums are never re-fetched.
func (w *deferralSyncWorld) requireFetchedOnce(t *testing.T, chain ...map[uint64]types.Hash) {
	t.Helper()
	for _, seg := range chain {
		for hgt, h := range seg {
			n := 0
			for _, p := range w.peers {
				n += p.blockRequests(h)
			}
			if n != 1 {
				t.Fatalf("height %d requested %d times across peers, want exactly 1 (retained, never re-fetched)", hgt, n)
			}
		}
	}
}

// requireNobodyPenalized fails if any peer was disconnected, dropped, or put on
// the unproductive backoff.
func (w *deferralSyncWorld) requireNobodyPenalized(t *testing.T) {
	t.Helper()
	if w.dropped.Load() {
		t.Fatalf("a peer was dropped via OnDropPeer over a local import deferral")
	}
	for _, p := range w.peers {
		if disc, reason := p.isDisconnected(); disc {
			t.Fatalf("peer %s disconnected (%v) over a local import deferral", p.id.ShortHex(), reason)
		}
		if w.dl.IsUnproductive(p.id) {
			t.Fatalf("peer %s marked unproductive over a local import deferral", p.id.ShortHex())
		}
	}
}

// requireDeferralEndedSession fails unless err is the *ImportDeferredError for
// momentum, reported as a local deferral rather than a peer verdict or a stall.
func requireDeferralEndedSession(t *testing.T, err error, momentum types.Hash) {
	t.Helper()
	var de *protocol.ImportDeferredError
	if !errors.As(err, &de) || de.MomentumHash != momentum {
		t.Fatalf("session ended with %v, want the *ImportDeferredError for %s", err, momentum)
	}
	if errors.Is(err, protocol.ErrSyncOriginRejected) || errors.Is(err, protocol.ErrSyncStalled) {
		t.Fatalf("session ended with %v: a local deferral must not be reported as an origin rejection or a stall", err)
	}
}

// The reviewer's persistent-deferral probe: the importer defers the same
// momentum on every attempt and the mock clock moves 31s per round. The session
// retries the momentum once and then ends with the deferral error, whether the
// origin stayed connected or left after the first deferral. Nobody is
// penalized, the retained momentums were never re-fetched, and the next
// selection goes to a second honest peer whose chain imports.
func TestReorgDeferredDownloaderEndsSessionOnRepeatedDeferral(t *testing.T) {
	const (
		forkH = uint64(5) // first height where the two peers' chains differ
		tipH  = uint64(9)
	)
	for _, mode := range []deferredImportMode{modeDirect, modePreverified} {
		for _, originLeaves := range []bool{false, true} {
			name := "origin-connected"
			if originLeaves {
				name = "origin-disconnected"
			}
			t.Run(fmt.Sprintf("%s/%s", mode, name), func(t *testing.T) {
				w := newDeferralSyncWorld(mode)
				shared := w.extend(410_000, makeHash(1), 2, forkH-1)
				stuck := w.extend(420_000, shared[forkH-1], forkH, tipH)
				clean := w.extend(430_000, shared[forkH-1], forkH, tipH)
				x := stuck[forkH]
				w.deferIf = func(h types.Hash, _ int) bool { return h == x }

				origin := w.addPeer(5640, tipH, shared, stuck)
				second := w.addPeer(5641, tipH, shared, clean)

				// syncLoop's selection: the tips tie and the origin registered first.
				if sel, _, ok := w.dl.SelectSyncPeer(); !ok || sel.ID() != origin.id {
					t.Fatalf("first selection did not pick the origin (ok=%v)", ok)
				}
				errCh, stop := runSyncAsync(t, w.dl, origin)
				defer stop()

				// First deferral: prefix credited, suffix retained, session alive.
				waitFor(t, "the first deferral", func() bool { return w.deferrals(x) == 1 })
				waitFor(t, "the deferred chunk to be drained and retained", func() bool { return w.dl.InFlightImportCount() == 0 })
				time.Sleep(deferralHoldWindow)
				requireSessionAlive(t, errCh)
				if got := w.importCalls(); got != 1 {
					t.Fatalf("import calls during the pending deferral = %d, want 1", got)
				}
				if _, hgt := w.head(); hgt != forkH-1 {
					t.Fatalf("frontier after the first deferral = %d, want the committed prefix %d", hgt, forkH-1)
				}
				w.requireCache(t, "while the first deferral is pending", int(tipH-forkH+1))
				if originLeaves {
					w.dl.UnregisterPeer(origin.id)
				}

				// The single retry: RetryAfter elapses and the momentum defers again.
				w.clk.Advance(boundedDeferralRound)
				waitFor(t, "the retry to be deferred", func() bool { return w.deferrals(x) == 2 })

				// The session must now end by itself. Keep moving the clock a
				// round at a time, as a session that kept retrying would need.
				var sessionErr error
				deadline := time.Now().Add(10 * time.Second)
			waitEnd:
				for {
					select {
					case sessionErr = <-errCh:
						break waitEnd
					case <-time.After(50 * time.Millisecond):
						if n := w.deferrals(x); n > 2 {
							t.Fatalf("the same momentum was deferred %d times in one session, want 2 (one retry): the retry is unbounded", n)
						}
						if time.Now().After(deadline) {
							t.Fatalf("session still alive after the same momentum was deferred twice")
						}
						w.clk.Advance(boundedDeferralRound)
					}
				}

				requireDeferralEndedSession(t, sessionErr, x)
				if got := w.importAttempts(x); got != 2 {
					t.Fatalf("deferred momentum import attempts = %d, want 2 (original + one retry)", got)
				}
				if got := w.importCalls(); got != 2 {
					t.Fatalf("import calls = %d, want 2", got)
				}
				if hash, hgt := w.head(); hgt != forkH-1 || hash != shared[forkH-1] {
					t.Fatalf("frontier after the session = (%d,%s), want the committed prefix (%d,%s)", hgt, hash, forkH-1, shared[forkH-1])
				}
				w.requireFetchedOnce(t, shared, stuck)
				w.requireNobodyPenalized(t)
				if got := w.dl.InFlightImportCount(); got != 0 {
					t.Fatalf("in-flight imports after the session = %d, want 0", got)
				}
				w.requireCache(t, "after the session", 0)

				// The next selection moves on: the tie rotates to the second honest
				// peer, or it is the only peer left. Its chain imports.
				wantPeers := 2
				if originLeaves {
					wantPeers = 1
				}
				if got := w.dl.PeerCount(); got != wantPeers {
					t.Fatalf("registered peers after the session = %d, want %d", got, wantPeers)
				}
				next, target, ok := w.dl.SelectSyncPeer()
				if !ok || next.ID() != second.id || target != tipH {
					t.Fatalf("next selection = (ok=%v, target=%d), want the second honest peer at %d", ok, target, tipH)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if err := w.dl.SynchroniseWith(ctx, next); err != nil {
					t.Fatalf("sync with the second honest peer: %v", err)
				}
				if hash, hgt := w.head(); hgt != tipH || hash != clean[tipH] {
					t.Fatalf("frontier = (%d,%s), want the second peer's tip (%d,%s)", hgt, hash, tipH, clean[tipH])
				}
				if got := w.importAttempts(x); got != 2 {
					t.Fatalf("deferred momentum import attempts after the second sync = %d, want 2", got)
				}
				w.requireFetchedOnce(t, clean)
				w.requireNobodyPenalized(t)
			})
		}
	}
}

// A deferral that arrives after the origin has already left ends the session
// immediately, with no retry: the session is not kept waiting, stall clock
// paused, on a peer that is gone. The mock clock never moves.
func TestReorgDeferredDownloaderEndsSessionWhenOriginGoneAtDeferral(t *testing.T) {
	const (
		forkH = uint64(5)
		tipH  = uint64(9)
	)
	w := newDeferralSyncWorld(modeDirect)
	shared := w.extend(440_000, makeHash(1), 2, forkH-1)
	stuck := w.extend(450_000, shared[forkH-1], forkH, tipH)
	clean := w.extend(460_000, shared[forkH-1], forkH, tipH)
	x := stuck[forkH]
	w.deferIf = func(h types.Hash, _ int) bool { return h == x }

	// Hold the first import until the origin has been unregistered.
	inImport := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseImport := func() { releaseOnce.Do(func() { close(release) }) }
	w.beforeImport = func(call int, _ []*nom.DetailedMomentum) {
		if call == 1 {
			close(inImport)
			<-release
		}
	}

	origin := w.addPeer(5650, tipH, shared, stuck)
	errCh, stop := runSyncAsync(t, w.dl, origin)
	defer stop()
	defer releaseImport() // before stop: stop waits for the held import

	waitClosed(t, inImport, "the first import to start")
	w.dl.UnregisterPeer(origin.id)
	releaseImport()

	select {
	case err := <-errCh:
		requireDeferralEndedSession(t, err, x)
	case <-time.After(10 * time.Second):
		t.Fatalf("session kept waiting on an import deferral after its origin left")
	}
	if got := w.importAttempts(x); got != 1 {
		t.Fatalf("deferred momentum import attempts = %d, want 1 (no retry once the origin is gone)", got)
	}
	if got := w.importCalls(); got != 1 {
		t.Fatalf("import calls = %d, want 1", got)
	}
	if _, hgt := w.head(); hgt != forkH-1 {
		t.Fatalf("frontier after the session = %d, want the committed prefix %d", hgt, forkH-1)
	}
	w.requireNobodyPenalized(t)

	// A second honest peer with an importable chain is then selected and synced.
	second := w.addPeer(5651, tipH, shared, clean)
	next, _, ok := w.dl.SelectSyncPeer()
	if !ok || next.ID() != second.id {
		t.Fatalf("next selection did not pick the second honest peer (ok=%v)", ok)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := w.dl.SynchroniseWith(ctx, next); err != nil {
		t.Fatalf("sync with the second honest peer: %v", err)
	}
	if hash, hgt := w.head(); hgt != tipH || hash != clean[tipH] {
		t.Fatalf("frontier = (%d,%s), want the second peer's tip (%d,%s)", hgt, hash, tipH, clean[tipH])
	}
	w.requireNobodyPenalized(t)
}

// The bound is per momentum, not per session: with the origin connected, two
// different momentums that each defer once both get their own retry and the
// session still syncs to the tip, every momentum fetched exactly once.
func TestReorgDeferredDownloaderRetriesEachDeferredMomentumOnce(t *testing.T) {
	const (
		firstH  = uint64(5)
		secondH = uint64(7)
		tipH    = uint64(9)
	)
	w := newDeferralSyncWorld(modeDirect)
	chain := w.extend(470_000, makeHash(1), 2, tipH)
	x, y := chain[firstH], chain[secondH]
	w.deferIf = func(h types.Hash, attempt int) bool { return attempt == 1 && (h == x || h == y) }

	origin := w.addPeer(5660, tipH, chain)
	errCh, stop := runSyncAsync(t, w.dl, origin)
	defer stop()

	for i, step := range []struct {
		deferred types.Hash
		frontier uint64
	}{{x, firstH - 1}, {y, secondH - 1}} {
		waitFor(t, fmt.Sprintf("deferral %d", i+1), func() bool { return w.deferrals(step.deferred) == 1 })
		waitFor(t, "the deferred chunk to be drained and retained", func() bool { return w.dl.InFlightImportCount() == 0 })
		time.Sleep(deferralHoldWindow)
		requireSessionAlive(t, errCh)
		if got := w.importCalls(); got != i+1 {
			t.Fatalf("import calls while deferral %d is pending = %d, want %d", i+1, got, i+1)
		}
		if _, hgt := w.head(); hgt != step.frontier {
			t.Fatalf("frontier while deferral %d is pending = %d, want %d", i+1, hgt, step.frontier)
		}
		w.clk.Advance(boundedDeferralRound)
	}

	waitSyncDone(t, errCh)
	if hash, hgt := w.head(); hgt != tipH || hash != chain[tipH] {
		t.Fatalf("frontier = (%d,%s), want tip (%d,%s)", hgt, hash, tipH, chain[tipH])
	}
	if got := w.importCalls(); got != 3 {
		t.Fatalf("import calls = %d, want 3 (two deferrals, each retried once)", got)
	}
	for _, h := range []types.Hash{x, y} {
		if got := w.importAttempts(h); got != 2 {
			t.Fatalf("deferred momentum %s import attempts = %d, want 2", h, got)
		}
	}
	w.requireFetchedOnce(t, chain)
	w.requireNobodyPenalized(t)
}

// The retry bound counts consecutive deferrals only: once a chunk has imported
// cleanly the session is past the momentum it deferred on. If a reorg from
// another import path then rolls that momentum back and it defers again, that
// is a fresh deferral with its own single retry, not a repeat.
func TestReorgDeferredDownloaderForgetsDeferralAfterCleanImport(t *testing.T) {
	const (
		deferH = uint64(100)
		tipH   = uint64(2*protocol.MaxBlockProcess + 41) // the retried chunk always has a chunk behind it
	)
	w := newDeferralSyncWorld(modeDirect)
	chain := w.extend(480_000, makeHash(1), 2, tipH)
	x := chain[deferH]
	// Attempt 1 defers and its retry (2) imports; after the rollback attempt 3
	// defers and its retry (4) imports.
	w.deferIf = func(h types.Hash, attempt int) bool { return h == x && (attempt == 1 || attempt == 3) }
	var rolledBack atomic.Bool
	w.beforeImport = func(int, []*nom.DetailedMomentum) {
		// The first import after the retry committed the deferred momentum
		// finds the chain rolled back to just below it.
		w.mu.Lock()
		retried := w.attempts[x] == 2 && w.canon[x]
		w.mu.Unlock()
		if retried && rolledBack.CompareAndSwap(false, true) {
			w.rollbackTo(deferH-1, chain)
		}
	}

	origin := w.addPeer(5670, tipH, chain)
	errCh, stop := runSyncAsync(t, w.dl, origin)
	defer stop()

	for round := 1; round <= 2; round++ {
		waitFor(t, fmt.Sprintf("deferral %d of the same momentum", round), func() bool { return w.deferrals(x) == round })
		waitFor(t, "the deferred chunk to be drained and retained", func() bool { return w.dl.InFlightImportCount() == 0 })
		time.Sleep(deferralHoldWindow)
		requireSessionAlive(t, errCh)
		if _, hgt := w.head(); hgt != deferH-1 {
			t.Fatalf("frontier while deferral %d is pending = %d, want %d", round, hgt, deferH-1)
		}
		if got := rolledBack.Load(); got != (round == 2) {
			t.Fatalf("rolled back before deferral %d = %v, want %v", round, got, round == 2)
		}
		w.clk.Advance(boundedDeferralRound)
	}

	waitSyncDone(t, errCh)
	if hash, hgt := w.head(); hgt != tipH || hash != chain[tipH] {
		t.Fatalf("frontier = (%d,%s), want tip (%d,%s)", hgt, hash, tipH, chain[tipH])
	}
	if got := w.importAttempts(x); got != 4 {
		t.Fatalf("deferred momentum import attempts = %d, want 4 (two deferrals, each retried once)", got)
	}
	w.requireNobodyPenalized(t)
}

// While a deferral is pending, another import path may commit the deferred
// momentum. After RetryAfter the session resumes at the first retained momentum
// still missing locally: it never re-imports what is already canonical, and the
// momentums it drops from its window are released from the block cache exactly.
func TestReorgDeferredDownloaderResumesPastMomentumsCommittedDuringDeferral(t *testing.T) {
	const (
		deferH = uint64(5)
		tipH   = uint64(9)
	)
	w := newDeferralSyncWorld(modeDirect)
	chain := w.extend(490_000, makeHash(1), 2, tipH)
	x := chain[deferH]
	w.deferIf = func(h types.Hash, attempt int) bool { return h == x && attempt == 1 }

	// Hold the post-deferral import so the cache can be inspected once the
	// resumed chunk has left it.
	resumed := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseImport := func() { releaseOnce.Do(func() { close(release) }) }
	w.beforeImport = func(call int, _ []*nom.DetailedMomentum) {
		if call == 2 {
			close(resumed)
			<-release
		}
	}

	origin := w.addPeer(5680, tipH, chain)
	errCh, stop := runSyncAsync(t, w.dl, origin)
	defer stop()
	defer releaseImport() // before stop: stop waits for the held import

	waitFor(t, "the deferral", func() bool { return w.deferrals(x) == 1 })
	waitFor(t, "the deferred chunk to be drained and retained", func() bool { return w.dl.InFlightImportCount() == 0 })
	w.requireCache(t, "while the deferral is pending", int(tipH-deferH+1))

	// Gossip commits the deferred momentum and its child during the wait.
	w.commitElsewhere(chain, deferH, deferH+1)
	time.Sleep(deferralHoldWindow)
	requireSessionAlive(t, errCh)
	w.clk.Advance(boundedDeferralRound)

	// The resumed chunk starts past both: nothing is left cached behind it.
	waitClosed(t, resumed, "the session to resume importing")
	w.requireCache(t, "after resuming past the momentums committed elsewhere", 0)
	if got := w.dl.InFlightImportCount(); got != int(tipH-deferH-1) {
		t.Fatalf("momentums resubmitted after the deferral = %d, want %d", got, tipH-deferH-1)
	}
	releaseImport()

	waitSyncDone(t, errCh)
	if hash, hgt := w.head(); hgt != tipH || hash != chain[tipH] {
		t.Fatalf("frontier = (%d,%s), want tip (%d,%s)", hgt, hash, tipH, chain[tipH])
	}
	if got := w.importAttempts(x); got != 1 {
		t.Fatalf("deferred momentum import attempts = %d, want 1 (committed elsewhere, never re-imported)", got)
	}
	if got := w.importAttempts(chain[deferH+1]); got != 0 {
		t.Fatalf("import attempts of the momentum committed elsewhere = %d, want 0", got)
	}
	if got := w.importCalls(); got != 2 {
		t.Fatalf("import calls = %d, want 2", got)
	}
	w.requireFetchedOnce(t, chain)
	w.requireNobodyPenalized(t)
}

// Retained momentums re-enter the block cache under its admission rule
// (LUP-185): a deferral never takes the cache past BlockCacheMaxBytes. With
// blocks charged a quarter of the cap each, the deferral retains more than the
// cache can hold. The lowest retained momentums are kept, evicting what was
// cached above them, and are never fetched again; the rest stay queued and are
// fetched again once they fit. The session still imports every momentum once.
func TestReorgDeferredDownloaderRetentionRespectsBlockCacheCap(t *testing.T) {
	const (
		deferH     = uint64(3)
		tipH       = uint64(25)
		blockBytes = int64(protocol.BlockCacheMaxBytes / 4)
		cacheSlots = 4 // blocks of blockBytes the cache holds
	)
	w := newDeferralSyncWorld(modeDirect)
	protocol.SetBlockBytesForTest(w.dl, func(*nom.DetailedMomentum) int64 { return blockBytes })
	chain := w.extend(500_000, makeHash(1), 2, tipH)
	x := chain[deferH]
	w.deferIf = func(h types.Hash, attempt int) bool { return h == x && attempt == 1 }

	// Hold the import that will defer until more momentums than the cache can
	// hold are queued behind it and the cache has filled again above them.
	var retainedFrom atomic.Uint64
	w.beforeImport = func(_ int, batch []*nom.DetailedMomentum) {
		holdsDeferred := false
		for _, dm := range batch {
			holdsDeferred = holdsDeferred || dm.Momentum.Hash == x
		}
		if !holdsDeferred || w.importAttempts(x) > 0 {
			return
		}
		deadline := time.Now().Add(10 * time.Second)
		for w.dl.InFlightImportCount() <= len(batch)+cacheSlots || w.dl.CachedBlockCount() < cacheSlots {
			if time.Now().After(deadline) {
				return // the assertions below report the shortfall
			}
			time.Sleep(time.Millisecond)
		}
		retainedFrom.Store(uint64(w.dl.InFlightImportCount()))
	}

	origin := w.addPeer(5690, tipH, chain)
	errCh, stop := runSyncAsync(t, w.dl, origin)
	defer stop()

	waitFor(t, "the deferral", func() bool { return w.deferrals(x) == 1 })
	waitFor(t, "the deferred chunk to be drained and retained", func() bool { return w.dl.InFlightImportCount() == 0 })
	if got := retainedFrom.Load(); got <= cacheSlots+1 {
		t.Fatalf("momentums in flight at the deferral = %d, want more than the cache holds (%d)", got, cacheSlots)
	}
	if _, hgt := w.head(); hgt != deferH-1 {
		t.Fatalf("frontier after the deferral = %d, want the committed prefix %d", hgt, deferH-1)
	}

	// The cache holds exactly the lowest retained momentums, within its cap.
	requireCap := func(when string) {
		t.Helper()
		if got := protocol.BlockCacheBytesForTest(w.dl); got > protocol.BlockCacheMaxBytes {
			t.Fatalf("block cache bytes %s = %d, over BlockCacheMaxBytes (%d)", when, got, protocol.BlockCacheMaxBytes)
		}
	}
	requireCap("while the deferral is pending")
	if got := w.dl.CachedBlockCount(); got != cacheSlots {
		t.Fatalf("cached momentums while the deferral is pending = %d, want %d", got, cacheSlots)
	}
	keptRequests := make(map[uint64]int, cacheSlots)
	for hgt := deferH; hgt < deferH+cacheSlots; hgt++ {
		keptRequests[hgt] = origin.blockRequests(chain[hgt])
	}
	time.Sleep(deferralHoldWindow)
	requireSessionAlive(t, errCh)
	requireCap("after holding the deferral")
	if got := w.importCalls(); got != 1 {
		t.Fatalf("import calls during the pending deferral = %d, want 1", got)
	}

	w.clk.Advance(boundedDeferralRound)
	waitSyncDone(t, errCh)
	if hash, hgt := w.head(); hgt != tipH || hash != chain[tipH] {
		t.Fatalf("frontier = (%d,%s), want tip (%d,%s)", hgt, hash, tipH, chain[tipH])
	}
	for hgt := uint64(2); hgt <= tipH; hgt++ {
		want := 1
		if hgt == deferH {
			want = 2
		}
		if got := w.importAttempts(chain[hgt]); got != want {
			t.Fatalf("height %d import attempts = %d, want %d", hgt, got, want)
		}
	}
	for hgt, before := range keptRequests {
		if got := origin.blockRequests(chain[hgt]); got != before {
			t.Fatalf("retained height %d fetched again after the deferral (%d -> %d requests)", hgt, before, got)
		}
	}
	w.requireNobodyPenalized(t)
}
