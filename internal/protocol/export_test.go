package protocol

import (
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// ExpireAnnouncesForTest runs one announcement-expiry sweep synchronously,
// without waiting for the Fetcher loop's ticker.
func (f *Fetcher) ExpireAnnouncesForTest() { f.pruneExpiredAnnounces() }

// AnnouncersForTest returns the peer h is in flight to and the alternates
// still waiting to be asked, in order. It returns (zero, nil, false) when h is
// not tracked.
func (f *Fetcher) AnnouncersForTest(h types.Hash) (current p2p.NodeID, alternates []p2p.NodeID, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ent, ok := f.announces[h]
	if !ok {
		return p2p.NodeID{}, nil, false
	}
	return ent.current(), append([]p2p.NodeID(nil), ent.peers[ent.next:]...), true
}

// AnnounceStateForTest returns the number of tracked hashes and a copy of the
// per-peer announcement allowance counters.
func (f *Fetcher) AnnounceStateForTest() (tracked int, perPeer map[p2p.NodeID]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	perPeer = make(map[p2p.NodeID]int, len(f.announcesByPr))
	for id, n := range f.announcesByPr {
		perPeer[id] = n
	}
	return len(f.announces), perPeer
}

// FetchStateForTest returns where the request for h stands ("held", "queued",
// "sending" or "in-flight") and how many requests for h have been scheduled.
// It returns ok == false when h is not tracked.
func (f *Fetcher) FetchStateForTest(h types.Hash) (state string, attempt uint32, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ent, ok := f.announces[h]
	if !ok {
		return "", 0, false
	}
	return ent.state.String(), ent.attempt, true
}

// PendingSendsForTest returns the number of items, stale ones included,
// waiting in peer's send queue.
func (f *Fetcher) PendingSendsForTest(peer p2p.NodeID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ps := f.sends[peer]; ps != nil {
		return len(ps.items)
	}
	return 0
}

// Test-only accessors for the external protocol_test package.

// SetTestHookBeforeInsertLock installs fn to run after ApplyBatch's pre-L1
// cooldown scan and Stage-2/3 work, immediately before L1 AcquireInsert(), so
// tests can interleave concurrent importers deterministically. Install it
// before any concurrent ApplyBatch call.
func (rm *ReorgManager) SetTestHookBeforeInsertLock(fn func()) {
	rm.testHookBeforeInsertLock = fn
}

// InFlightImportCount reports how many momentums the active sync session has
// handed to its importer and not yet drained.
func (d *Downloader) InFlightImportCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.inFlightImportSet)
}

// SetBeforeReorgPruneHook installs fn on rm to run under L1 immediately before
// the post-reorg AccountPool prune pass, so tests can stage pool state that
// only that pass can observe. Not safe to call while rm is in use.
func SetBeforeReorgPruneHook(rm *ReorgManager, fn func()) {
	rm.beforeReorgPrune = fn
}

// SetBlockBytesForTest makes d charge f(dm) block cache bytes for each block,
// so tests can stand valid but small momentums in for large ones.
func SetBlockBytesForTest(d *Downloader, f func(*nom.DetailedMomentum) int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.blockBytes = f
}

// BlockCacheBytesForTest returns the bytes d's block cache holds.
func BlockCacheBytesForTest(d *Downloader) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.blockCacheBytes
}

// CachedBlockCount reports how many downloaded momentums the active sync
// session holds in its block cache.
func (d *Downloader) CachedBlockCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.blockCache)
}

// CacheAccountingErr reports a mismatch between the block cache byte total and
// the bytes charged for the momentums it holds, or nil when they agree.
func (d *Downloader) CacheAccountingErr() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return lup189CacheAccountingErrLocked(d)
}

// SetTxBatchMaxPendingForTest overrides the outbound TxMsg coalescer's pending
// block cap so tests can deterministically exercise overflow ordering and bounds.
func (pm *ProtocolManager) SetTxBatchMaxPendingForTest(limit int) {
	pm.txBatch.mu.Lock()
	pm.txBatch.maxPending = limit
	pm.txBatch.mu.Unlock()
}

// TxBatchPendingLenForTest reports the current number of pending blocks buffered
// inside the outbound TxMsg coalescer.
func (pm *ProtocolManager) TxBatchPendingLenForTest() int {
	return pm.txBatch.pendingLen()
}
