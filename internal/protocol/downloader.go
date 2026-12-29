package protocol

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// Downloader timing, windowing, and cache constants (spec/08 §2.2, OWNERSHIP.tsv).
const (
	HeaderWindowPipelines   = 4                // 4 x 512 pipelined header requests
	MaxQueuedHashes         = 262_144          // max queued header hashes
	HeaderLookaheadCap      = 8_192            // active header lookahead bound ahead of import cursor (P6-02)
	BlockCacheLimit         = 4_096            // max cached downloaded DetailedMomentums
	BlockCacheMaxBytes      = 64 * 1024 * 1024 // 64 MiB byte cap keeping RSS < 400 MB; only the next block to import may exceed it
	BlockThrottleThreshold  = 2_048            // pause non-HoL block dispatches above threshold
	HeadOfLinePrioritySlots = 2 * MaxBlockProcess
	MaxBlockProcess         = 256              // max momentums processed per Stage-4 chunk
	DefaultPeerMaxInflight  = 2                // starting pipelined GetBlocksMsg per healthy peer
	MaxPeerMaxInflight      = 4                // max pipelined GetBlocksMsg for fast low-RTT peers
	ImportPipelineDepth     = 2                // bounded async Stage-2 -> Stage-4 chunk queue
	HashTTL                 = 5 * time.Second  // header fetch request timeout
	BlockSoftTTL            = 3 * time.Second  // allow hedged duplicate dispatch to healthier peer
	BlockHardTTL            = 9 * time.Second  // reclaim timed-out request & reassign
	StallTimeout            = 36 * time.Second // abort stalled sync session
	UnproductivePeerBackoff = time.Minute      // backoff duration for unproductive peer
	RelayPendingBackoff     = time.Second      // least time between two requests to a peer for a momentum it only relayed
	MaxRelayMisses          = 2                // empty answers after which a relayed momentum is no longer asked for
	ProducerStallWindow     = 60 * time.Second // ReadyToProduce() fallback window
)

// SyncState values matching stats.syncInfo (spec/08 §3.2).
const (
	SyncStateSyncing        = 1
	SyncStateSyncDone       = 2
	SyncStateNotEnoughPeers = 3
)

// SyncInfo matches the JSON-RPC stats.syncInfo response payload.
type SyncInfo struct {
	State         int
	CurrentHeight uint64
	TargetHeight  uint64
}

// Downloader sentinel errors.
var (
	ErrSyncBusy           = errors.New("protocol: sync already in progress")
	ErrSyncNoPeers        = errors.New("protocol: no eligible sync peers")
	ErrSyncStalled        = errors.New("protocol: sync session stalled")
	ErrSyncOriginRejected = errors.New("protocol: sync session origin peer rejected")
	ErrSyncPeerRejected   = errors.New("protocol: sync helper peer rejected")
	ErrSyncCancelled      = errors.New("protocol: sync cancelled")
	// ErrForgedDelivery marks a solicited BlocksMsg item that is not the
	// momentum its requested hash names (LUP-184).
	ErrForgedDelivery = errors.New("protocol: delivered momentum is not what its hash names")
	// ErrSyncLocalImportFailure ends a sync session whose import failed on a
	// local index, cache, or storage error (chain.ErrLocalStateFailure). The
	// origin peer is not penalized; a later session retries.
	ErrSyncLocalImportFailure = errors.New("protocol: sync session aborted by local import failure")
)

// SyncPeer is the minimal peer abstraction consumed by Downloader.
type SyncPeer interface {
	ID() p2p.NodeID
	Head() (types.Hash, uint64)
	RequestHashesFromNumber(from uint64, count uint64) error
	RequestHashes(origin types.Hash, count uint64) error
	RequestBlocks(hashes []types.Hash) error
	Disconnect(reason p2p.DiscReason)
}

// relayingPeer is implemented by a SyncPeer that also reports the highest
// momentum it relayed, read together with the height of its Head().
type relayingPeer interface {
	HeadAndRelayed() (uint64, RelayedMomentum)
}

// syncTarget is what a sync session with a peer can aim for.
type syncTarget struct {
	held    uint64     // height the peer is known to hold
	goal    uint64     // height that completes the session: held, or that of relayed
	relayed types.Hash // relayed momentum the session is for (zero if none)
}

// syncTargetLocked returns the sync target of peer for a local height of curH.
// There is something to sync when goal > curH.
//
// The goal is the height the peer is known to hold. Once the node is there, a
// momentum the peer merely relayed becomes the goal if the Fetcher did not
// import it: it may belong to another fork, have been refused or deferred, or be
// an altered copy of the momentum the peer holds. The peer may not hold any, see
// relayMissedLocked. Caller must hold d.mu.
func (d *Downloader) syncTargetLocked(peer SyncPeer, curH uint64) syncTarget {
	rp, ok := peer.(relayingPeer)
	if !ok {
		_, held := peer.Head()
		return syncTarget{held: held, goal: held}
	}
	held, r := rp.HeadAndRelayed()
	t := syncTarget{held: held, goal: held}
	if held > curH || !r.Unimported || r.Height != held+1 {
		return t
	}
	if rec, ok := d.peers[peer.ID()]; ok && (d.clock.Now().Before(rec.relayRetryAt) ||
		(rec.relayMissed == r.Hash && rec.relayMisses >= MaxRelayMisses)) {
		return t
	}
	t.goal, t.relayed = r.Height, r.Hash
	return t
}

// relayMissedLocked notes that peerID took the time took to answer a request for
// the momentum it relayed with an empty hash list. That is no misbehavior (see
// ProtocolPeer.SetRelayed), and the peer stays available for everything it is
// known to hold. But it is not asked for a relayed momentum again for
// RelayPendingBackoff, plus ten times took so that slow answers cannot keep the
// one sync session busy, and after MaxRelayMisses not for this one. Caller must
// hold d.mu.
func (d *Downloader) relayMissedLocked(peerID p2p.NodeID, h types.Hash, now time.Time, took time.Duration) {
	rec, ok := d.peers[peerID]
	if !ok {
		return
	}
	if rec.relayMissed != h {
		rec.relayMissed, rec.relayMisses = h, 0
	}
	rec.relayMisses++
	rec.relayRetryAt = now.Add(RelayPendingBackoff + 10*took)
}

// DownloaderConfig configures a multi-peer windowed Downloader.
type DownloaderConfig struct {
	// CurrentHead returns the local canonical frontier (Hash, Height).
	CurrentHead func() (types.Hash, uint64)
	// HasMomentum reports whether hash is already canonical locally.
	HasMomentum func(h types.Hash) bool
	// ImportBatch imports a contiguous batch ordered by attr.Session's hash list
	// whose momentums attr.Deliverers delivered (ReorgManager.ApplyAttributedBatch).
	ImportBatch func(ctx context.Context, attr BatchAttribution, batch []*nom.DetailedMomentum) (ReorgOutcome, error)
	// PreverifyBatch optionally runs Stage-2 stateless pre-verification outside L1
	// concurrently with Stage-1 fetching and Stage-4 commits (P6-08).
	PreverifyBatch func(ctx context.Context, batch []*nom.DetailedMomentum) ([]*pipeline.PreverifiedDetailed, error)
	// ImportPreverified optionally imports a Stage-2 pre-verified batch (ReorgManager.ApplyAttributedBatchPreverified).
	ImportPreverified func(ctx context.Context, attr BatchAttribution, pre []*pipeline.PreverifiedDetailed) (ReorgOutcome, error)
	// Quarantine optionally filters quarantined peers from sync selection and
	// quarantines peers caught delivering forged momentums.
	Quarantine *PeerQuarantine
	// PeerAddr optionally resolves a peer's remote address for subnet-bounded quarantine.
	PeerAddr func(p2p.NodeID) string
	// MinPeers is the minimum peer count before transitioning out of NotEnoughPeers.
	MinPeers int
	// OnDropPeer is called when a peer is dropped: the session origin on a
	// rejection its hash list decides, or the peer that delivered a forged or
	// rejected momentum.
	OnDropPeer func(peerID p2p.NodeID, reason p2p.DiscReason)
	// OnFatalError is invoked when canonical state becomes uncertain or an unknown active spork halts sync.
	OnFatalError func(error)
	// Clock supplies deterministic or wall-clock time.
	Clock common.Clock
	// Logger optionally logs sync rejections and session failures.
	Logger common.Logger
	// SpillDir is where a sync session spills a staged reorg candidate that
	// does not fit in ReorgStageMemBytes (LUP-185). "" uses os.TempDir(). A
	// non-empty SpillDir must belong to this node alone: Start removes stage
	// files a crashed run left there.
	SpillDir string
}

type peerRecord struct {
	peer                SyncPeer
	unproductiveUntil   time.Time
	rttEwma             time.Duration
	rateEwma            float64
	batchCap            int
	maxInflight         int
	consecutiveTimeouts int
	lastDeliveredAt     time.Time
	// relayMissed is the relayed momentum the peer last answered with an empty
	// hash list, and relayMisses how often it did (see relayMissedLocked).
	relayMissed  types.Hash
	relayMisses  int
	relayRetryAt time.Time // no request for a relayed momentum before then
}

type queuedHash struct {
	hash   types.Hash
	height uint64
}

type headerSlot struct {
	fromHeight uint64
	count      uint64
	peerID     p2p.NodeID
	sentAt     time.Time
	expired    bool
}

type blockReq struct {
	peerID p2p.NodeID
	hashes []types.Hash
	sentAt time.Time
	softRe bool
}

type cachedBlock struct {
	dm *nom.DetailedMomentum
	// height is the height the session origin's header chain queued this hash
	// at, not the peer-supplied dm.Momentum.Height, so a delivering peer cannot
	// change the block's eviction order.
	height uint64
	origin p2p.NodeID // the peer that delivered dm, in reply to a request for its hash
	bytes  int64
}

// Downloader coordinates multi-peer pipelined header fetching (4 x 512),
// capacity-reserved block downloads (cached+inFlight <= 4,096, HoL priority),
// adaptive per-peer pipelining, immediate partial-reply recovery, async
// Stage-1 -> Stage-2 -> Stage-3/4 overlap, session origin attribution, and
// ReadyToProduce() 60s stall fallback (spec/08 §2.2, spec/09 §3.7, P6-01..P6-11).
type Downloader struct {
	cfg   DownloaderConfig
	clock common.Clock
	// verifyDelivered checks that a requested BlocksMsg item is the momentum
	// its hash names (verifyDeliveredMomentum; replaceable in tests).
	verifyDelivered func(*nom.DetailedMomentum) error

	mu               sync.Mutex
	peers            map[p2p.NodeID]*peerRecord
	peerOrder        []p2p.NodeID
	turn             int
	syncing          bool
	everSynced       bool
	targetHeight     uint64
	lastSyncProgress time.Time

	// Active sync session state (guarded by mu).
	sessionGen               uint64 // bumped whenever the session's queues are reset
	sessionOrigin            p2p.NodeID
	sessionOriginPeer        SyncPeer
	sessionStarted           time.Time
	sessionProgress          time.Time
	ancestorOverlapRefreshed bool
	originRejected           bool
	originHeld               uint64 // height the session origin is known to hold
	originNotReady           bool   // origin does not hold the momentum it relayed: end the session, keep the peer
	originDisconnected       bool
	originVerified           bool
	originEmptyRetryAt       time.Time
	originHeaderTimeouts     int
	nextHeaderH              uint64
	headerQueue              []*headerSlot         // strict FIFO per TCP stream (P6-05)
	blockOrder               []queuedHash          // strictly ascending by height; drives all fetches (P6-01..P6-03)
	hashQueueSet             map[types.Hash]uint64 // hash -> queued height; exactly the hashes in blockOrder
	inFlightImportSet        map[types.Hash]struct{}
	// activeImportChunks counts chunks actually handed to the session importer
	// (excluding blocks only staged in reorgStage), so a peer dripping unsigned
	// blocks into reorgStage cannot pin ReadyToProduce() after ProducerStallWindow.
	activeImportChunks int
	pendingBlocks      map[types.Hash]*blockReq
	peerBlockReqs      map[p2p.NodeID][]*blockReq // per-peer FIFO GetBlocks tracking (P6-04)
	softRetryExclude   map[types.Hash]p2p.NodeID  // hedged duplicate dispatch excluding slow peer (P6-04)
	retryOnOrigin      map[types.Hash]struct{}
	blockCache         map[types.Hash]cachedBlock
	blockCacheBytes    int64                // always the sum of blockCache[*].bytes, saturating at math.MaxInt64
	uncachedSize       map[types.Hash]int64 // queued, uncached hash -> size of its last refused or evicted delivery
	deliverNotify      chan struct{}
	// blockBytes estimates a block's cache charge. It is always
	// estimateDetailedMomentumBytes outside tests.
	blockBytes func(*nom.DetailedMomentum) int64

	tgMu sync.Mutex
	tg   *common.TaskGroup
}

// NewDownloader constructs a Downloader.
func NewDownloader(cfg DownloaderConfig) *Downloader {
	clk := cfg.Clock
	if clk == nil {
		clk = common.RealClock{}
	}
	now := clk.Now()
	return &Downloader{
		cfg:               cfg,
		clock:             clk,
		verifyDelivered:   verifyDeliveredMomentum,
		peers:             make(map[p2p.NodeID]*peerRecord, 16),
		lastSyncProgress:  now,
		hashQueueSet:      make(map[types.Hash]uint64),
		inFlightImportSet: make(map[types.Hash]struct{}),
		pendingBlocks:     make(map[types.Hash]*blockReq),
		peerBlockReqs:     make(map[p2p.NodeID][]*blockReq),
		softRetryExclude:  make(map[types.Hash]p2p.NodeID),
		retryOnOrigin:     make(map[types.Hash]struct{}),
		blockCache:        make(map[types.Hash]cachedBlock),
		uncachedSize:      make(map[types.Hash]int64),
		deliverNotify:     make(chan struct{}, 1),
		blockBytes:        estimateDetailedMomentumBytes,
	}
}

// Start launches the Downloader's periodic sync scheduler under common.TaskGroup.
func (d *Downloader) Start(ctx context.Context) {
	d.tgMu.Lock()
	defer d.tgMu.Unlock()
	if d.tg != nil {
		return
	}
	if d.cfg.SpillDir != "" {
		if err := removeStaleReorgStageFiles(d.cfg.SpillDir); err != nil && d.cfg.Logger != nil {
			d.cfg.Logger.Warn("could not remove stale reorg stage files", "dir", d.cfg.SpillDir, "err", err.Error())
		}
	}
	tg := common.NewTaskGroup(ctx)
	tg.Go(d.syncLoop)
	d.tg = tg
}

// Stop cancels and awaits the Downloader's background loop cleanly. Idempotent.
func (d *Downloader) Stop() {
	d.tgMu.Lock()
	tg := d.tg
	d.tg = nil
	d.tgMu.Unlock()
	if tg != nil {
		tg.Stop()
	}
}

// RegisterPeer adds or replaces a peer in the Downloader's peer pool.
func (d *Downloader) RegisterPeer(p SyncPeer) {
	if p == nil || p.ID().IsZero() {
		return
	}
	id := p.ID()
	d.mu.Lock()
	prevCount := len(d.peers)
	if _, exists := d.peers[id]; !exists {
		d.peerOrder = append(d.peerOrder, id)
	}
	d.peers[id] = &peerRecord{
		peer:        p,
		rttEwma:     150 * time.Millisecond,
		rateEwma:    256.0,
		batchCap:    MaxBlocksResponse,
		maxInflight: DefaultPeerMaxInflight,
	}
	// When transitioning from below MinPeers to at least MinPeers, start a
	// fresh ProducerStallWindow so the downloader has a full window to catch up
	// before ReadyToProduce() falls back on stall. While peer count stays at or
	// above MinPeers, further peer arrivals never reset the stall timer.
	if d.cfg.MinPeers > 0 && prevCount < d.cfg.MinPeers && len(d.peers) >= d.cfg.MinPeers {
		d.lastSyncProgress = d.clock.Now()
	}
	d.mu.Unlock()
	d.signalDeliver()
}

// UnregisterPeer removes peerID from the Downloader's peer pool and immediately
// reclaims all in-flight block requests so the sync window never stalls waiting
// for BlockHardTTL.
func (d *Downloader) UnregisterPeer(peerID p2p.NodeID) {
	d.mu.Lock()
	delete(d.peers, peerID)
	d.peerOrder = slices.DeleteFunc(d.peerOrder, func(id p2p.NodeID) bool { return id == peerID })
	if d.turn >= len(d.peerOrder) {
		d.turn = 0
	}
	if d.syncing {
		d.reclaimPeerRequestsLocked(peerID)
		if peerID == d.sessionOrigin {
			d.originDisconnected = true
		}
	}
	d.mu.Unlock()
	d.signalDeliver()
}

// PeerCount returns the number of registered peers.
func (d *Downloader) PeerCount() int {
	d.mu.Lock()
	n := len(d.peers)
	d.mu.Unlock()
	return n
}

// recordSyncProgress records that the Downloader actually imported canonical
// momentum(s), resetting the 60s ReadyToProduce() stall window. Called
// immediately inside the importer goroutine when an import commits so progress
// is never lost if the session exits before draining resCh.
func (d *Downloader) recordSyncProgress() {
	d.mu.Lock()
	d.lastSyncProgress = d.clock.Now()
	d.mu.Unlock()
}

// syncInfoLocked computes the current SyncInfo without mutating sync progress
// state. Caller must hold d.mu. Quarantined peers are excluded from
// TargetHeight; transiently backed-off peers remain included (matching
// go-zenon's BestPeer() semantics) so a brief link stall on honest peers while
// far behind never collapses SyncInfo to SyncDone or skips ProducerStallWindow.
//
// Only heights a peer is known to hold count. A session that asks for a relayed
// momentum counts once its origin delivered one above its known head, so that
// relayed momentums nobody holds cannot keep a producer from producing.
func (d *Downloader) syncInfoLocked(curH uint64) SyncInfo {
	bestH := curH
	for id, rec := range d.peers {
		if d.cfg.Quarantine != nil && d.cfg.Quarantine.IsQuarantined(id) {
			continue
		}
		_, h := rec.peer.Head()
		if h > bestH {
			bestH = h
		}
	}
	syncing := d.syncing && d.targetHeight <= d.originHeld
	if d.targetHeight > bestH && syncing {
		bestH = d.targetHeight
	}

	if d.cfg.MinPeers > 0 && len(d.peers) < d.cfg.MinPeers {
		return SyncInfo{
			State:         SyncStateNotEnoughPeers,
			CurrentHeight: curH,
			TargetHeight:  bestH,
		}
	}
	if syncing || bestH > curH {
		return SyncInfo{
			State:         SyncStateSyncing,
			CurrentHeight: curH,
			TargetHeight:  bestH,
		}
	}
	return SyncInfo{
		State:         SyncStateSyncDone,
		CurrentHeight: curH,
		TargetHeight:  bestH,
	}
}

// SyncInfo returns the current SyncState, CurrentHeight, and TargetHeight
// matching spec/08 §3.2 stats.syncInfo.
func (d *Downloader) SyncInfo() SyncInfo {
	var curH uint64
	if d.cfg.CurrentHead != nil {
		_, curH = d.cfg.CurrentHead()
	}

	d.mu.Lock()
	info := d.syncInfoLocked(curH)
	d.mu.Unlock()
	return info
}

// ReadyToProduce reports whether the local Pillar producer may build momentums
// (spec/08 §2.2): true when synced OR when zero downloader import progress has
// occurred for >= ProducerStallWindow (60s) with no active importer chunks even
// if peers advertise higher TD. Gossip and local frontier advances do NOT reset
// the stall window, preventing a peer advertising an unreachable height from
// keeping a live pillar blocked. Note: like go-zenon, a long-synced node whose
// lastSyncProgress is already >= 60s old when it falls behind will only block
// once an importer chunk is in flight or after its first downloader import.
func (d *Downloader) ReadyToProduce() bool {
	var curH uint64
	if d.cfg.CurrentHead != nil {
		_, curH = d.cfg.CurrentHead()
	}

	d.mu.Lock()
	info := d.syncInfoLocked(curH)
	if info.State == SyncStateSyncDone {
		d.mu.Unlock()
		return true
	}
	if info.State == SyncStateNotEnoughPeers {
		d.mu.Unlock()
		return false
	}
	inFlight := d.activeImportChunks > 0
	stalled := !inFlight && d.clock.Now().Sub(d.lastSyncProgress) >= ProducerStallWindow
	d.mu.Unlock()
	return stalled
}

// IsUnproductive reports whether peerID is currently in its 1-minute
// unproductive backoff window.
func (d *Downloader) IsUnproductive(peerID p2p.NodeID) bool {
	d.mu.Lock()
	rec, ok := d.peers[peerID]
	var backedOff bool
	if ok {
		backedOff = d.clock.Now().Before(rec.unproductiveUntil)
	}
	d.mu.Unlock()
	return backedOff
}

// MarkUnproductive places peerID on UnproductivePeerBackoff (1m) cooldown.
func (d *Downloader) MarkUnproductive(peerID p2p.NodeID) {
	d.backOff(peerID, UnproductivePeerBackoff)
}

// backOff passes peerID over for period without disconnecting it.
func (d *Downloader) backOff(peerID p2p.NodeID, period time.Duration) {
	d.mu.Lock()
	if rec, ok := d.peers[peerID]; ok {
		if until := d.clock.Now().Add(period); until.After(rec.unproductiveUntil) {
			rec.unproductiveUntil = until
		}
	}
	d.mu.Unlock()
}

func (d *Downloader) signalDeliver() {
	select {
	case d.deliverNotify <- struct{}{}:
	default:
	}
}

// insertOrderedHashLocked inserts h at height into blockOrder and reports
// whether it did. It returns false when another hash already holds that height.
func (d *Downloader) insertOrderedHashLocked(h types.Hash, height uint64) bool {
	item := queuedHash{hash: h, height: height}
	n := len(d.blockOrder)
	if n == 0 || height > d.blockOrder[n-1].height {
		d.blockOrder = append(d.blockOrder, item)
		return true
	}
	idx, found := slices.BinarySearchFunc(d.blockOrder, height, func(a queuedHash, target uint64) int {
		if a.height < target {
			return -1
		}
		if a.height > target {
			return 1
		}
		return 0
	})
	if found {
		// Height already populated in window; do not insert duplicate slot.
		return false
	}
	d.blockOrder = slices.Insert(d.blockOrder, idx, item)
	return true
}

// requeueDeferredLocked hands momentums that the session importer accepted but
// did not commit (the suffix of a chunk that returned *ImportDeferredError,
// plus every chunk queued behind it) back to the session window as cached,
// queued blocks. They are therefore neither re-fetched from peers nor lost, and
// import again in height order once the deferral expires (LUP-193).
//
// blocks must be in ascending height order. Each one re-enters the block cache
// under the admission rule of a delivery (reserveCacheLocked, LUP-185): blocks
// cached above it are evicted to make room, and the next block to import is
// always admitted. A retained block that still does not fit stays queued
// without its body and is fetched again once it can fit, so retention never
// takes the cache past BlockCacheLimit or BlockCacheMaxBytes.
func (d *Downloader) requeueDeferredLocked(blocks []readyBlock) {
	for _, rb := range blocks {
		h := rb.hash
		delete(d.inFlightImportSet, h)
		if _, queued := d.hashQueueSet[h]; !queued {
			if !d.insertOrderedHashLocked(h, rb.height) {
				continue
			}
			d.hashQueueSet[h] = rb.height
		}
		delete(d.pendingBlocks, h)
		delete(d.softRetryExclude, h)
		delete(d.retryOnOrigin, h)
		if _, cached := d.blockCache[h]; cached || rb.dm == nil {
			continue
		}
		headOfLine := d.blockOrder[0].hash == h
		if !d.reserveCacheLocked(rb.height, rb.bytes, headOfLine) {
			d.uncachedSize[h] = rb.bytes
			continue
		}
		d.cacheBlockLocked(h, cachedBlock{dm: rb.dm, height: rb.height, origin: rb.deliverer, bytes: rb.bytes})
	}
}

// pruneCanonicalHeadLocked drops leading queued momentums that became canonical
// through another import path (e.g. gossip via the Fetcher) while the session
// waited out an import deferral, so the retained window resumes at the first
// momentum still missing locally.
func (d *Downloader) pruneCanonicalHeadLocked() {
	if d.cfg.HasMomentum == nil {
		return
	}
	n := 0
	for n < len(d.blockOrder) && d.cfg.HasMomentum(d.blockOrder[n].hash) {
		h := d.blockOrder[n].hash
		d.uncacheBlockLocked(h)
		delete(d.hashQueueSet, h)
		delete(d.pendingBlocks, h)
		delete(d.softRetryExclude, h)
		delete(d.retryOnOrigin, h)
		delete(d.uncachedSize, h)
		n++
	}
	if n == 0 {
		return
	}
	d.blockOrder = d.blockOrder[n:]
	if len(d.blockOrder) == 0 {
		d.blockOrder = nil
	}
}

// DeliverHashes accepts a BlockHashesMsg (0x14) reply from peerID for the
// active sync session using strict FIFO slot matching (P6-05), inserting
// unique hashes in strict ascending height order and tolerating duplicate
// hashes without falsely dropping an honest origin.
func (d *Downloader) DeliverHashes(peerID p2p.NodeID, hashes []types.Hash) int {
	var localHeight uint64
	if d.cfg.CurrentHead != nil {
		_, localHeight = d.cfg.CurrentHead()
	}

	d.mu.Lock()
	if !d.syncing {
		d.mu.Unlock()
		return 0
	}

	// Pop the earliest (FIFO) in-flight header slot owned by peerID (P6-05).
	slotIdx := -1
	for i, slot := range d.headerQueue {
		if slot.peerID == peerID {
			slotIdx = i
			break
		}
	}
	if slotIdx < 0 {
		d.mu.Unlock()
		return 0
	}
	slot := d.headerQueue[slotIdx]
	d.headerQueue = slices.Delete(d.headerQueue, slotIdx, slotIdx+1)
	matchedFrom := slot.fromHeight
	matchedCount := slot.count
	if peerID == d.sessionOrigin {
		d.originHeaderTimeouts = 0
	}

	// Canonical Zenon GetBlockHashesFromNumberMsg (0x18) replies are newest-first
	// (descending heights [matchedFrom+n-1 .. matchedFrom]). When oversized, the
	// requested heights are the tail of the reply.
	if uint64(len(hashes)) > matchedCount {
		hashes = hashes[len(hashes)-int(matchedCount):]
	}

	added := 0
	dupQueued := 0
	skippedKnown := 0
	for ascIdx := 0; ascIdx < len(hashes); ascIdx++ {
		h := hashes[len(hashes)-1-ascIdx]
		if h == types.ZeroHash {
			continue
		}
		if len(d.blockOrder) >= MaxQueuedHashes {
			break
		}
		if _, dup := d.hashQueueSet[h]; dup {
			dupQueued++
			continue
		}
		if _, inImp := d.inFlightImportSet[h]; inImp {
			dupQueued++
			continue
		}
		if d.cfg.HasMomentum != nil && d.cfg.HasMomentum(h) {
			skippedKnown++
			continue
		}
		height := matchedFrom + uint64(ascIdx)
		if height <= 1 {
			// Genesis is trusted local state and never fetched: a BlocksMsg
			// carries it stripped of its content (P6-13), so it could never
			// pass the delivery check and would get an honest deliverer
			// rejected as a forger (LUP-184).
			skippedKnown++
			continue
		}
		// Track h only if it took a blockOrder slot. A hash for an already-held
		// height is never fetched or popped, so caching it would pin its bytes
		// until the session ends. Such a conflict is tolerated like a duplicate
		// but is not progress, so it never refreshes sessionProgress.
		if !d.insertOrderedHashLocked(h, height) {
			dupQueued++
			continue
		}
		d.hashQueueSet[h] = height
		added++
	}
	if skippedKnown > 0 && d.cfg.CurrentHead != nil {
		// A listed momentum may have been imported from gossip since localHeight
		// was read. CurrentHead takes no lock, so it may be called under mu.
		_, localHeight = d.cfg.CurrentHead()
	}

	var dropOrigin SyncPeer
	if added > 0 {
		// Refresh sessionProgress on real new hashes when origin is verified
		// or this is the initial unverified window (prevents unverified origins
		// from stalling endlessly via header replies alone).
		if d.originVerified || len(d.blockOrder) <= MaxHashFetch {
			d.sessionProgress = d.clock.Now()
		}
	} else if dupQueued > 0 {
		// P6-05: Tolerate duplicate/already-queued hashes and hashes for heights
		// already queued (e.g. from late FIFO reply or overlapping window)
		// without falsely banning the honest origin!
	} else if len(hashes) == 0 && peerID == d.sessionOrigin && matchedFrom > d.originHeld {
		// Only a relayed momentum was asked for, and the origin does not hold it
		// (yet). An honest relay answers just that: end the session, keep the peer.
		d.originNotReady = true
	} else if matchedFrom > localHeight {
		// Peer replied with zero new AND zero already-queued hashes (e.g. [genesisHash],
		// empty reply, or only already-canonical hashes) for heights strictly above
		// localHeight: do NOT refresh sessionProgress and drop session origin immediately!
		d.originRejected = true
		dropOrigin = d.sessionOriginPeer
		if dropOrigin == nil {
			if rec, ok := d.peers[d.sessionOrigin]; ok {
				dropOrigin = rec.peer
			}
		}
		if d.cfg.Logger != nil {
			d.cfg.Logger.Warn("sync origin returned no new hashes",
				"peer", peerID.ShortHex(),
				"from", matchedFrom,
				"received", len(hashes),
				"localHeight", localHeight,
			)
		}
	} else if skippedKnown > 0 && !d.ancestorOverlapRefreshed {
		// Allow initial ancestor-overlap header lookback (matchedFrom <= localHeight)
		// to refresh sessionProgress at most once per sync session.
		d.ancestorOverlapRefreshed = true
		d.sessionProgress = d.clock.Now()
	}
	d.mu.Unlock()

	if dropOrigin != nil {
		d.dropSessionOrigin(dropOrigin, p2p.DiscUselessPeer)
	}
	d.signalDeliver()
	return added
}

// Fixed per-object heap costs charged by estimateDetailedMomentumBytes. Each is
// rounded up past the in-memory size of the structs it covers to absorb
// allocator size-class slack; TestLUP189_CacheByteOverheadsCoverStructSizes
// pins that.
const (
	// detailedMomentumOverheadBytes covers the DetailedMomentum and Momentum
	// structs (the fixed Hash, PreviousHash and ChangesHash arrays, the scalar
	// fields, and the Data/Content/PublicKey/Signature/AccountBlocks slice
	// headers) plus the blockCache map entry holding its cachedBlock.
	detailedMomentumOverheadBytes int64 = 512
	// accountBlockOverheadBytes covers one AccountBlock struct (its fixed
	// hashes, addresses, Amount, Nonce, ChangesHash, scalars and the
	// DescendantBlocks/Data/PublicKey/Signature slice headers).
	accountBlockOverheadBytes int64 = 512
	// blockPointerSlotBytes covers one *AccountBlock slot in an AccountBlocks
	// or DescendantBlocks backing array. Every slot up to cap is charged,
	// including nil slots and spare capacity past len.
	blockPointerSlotBytes int64 = 8
	// momentumContentEntryBytes covers one MomentumContent AccountHeader slot,
	// charged up to cap.
	momentumContentEntryBytes int64 = 64
)

// addCacheBytes returns a+b for non-negative byte counts, saturating at
// math.MaxInt64 rather than wrapping negative.
func addCacheBytes(a, b int64) int64 {
	if b <= 0 {
		return a
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// mulCacheBytes returns n*unit for a non-negative element count, saturating at
// math.MaxInt64 rather than wrapping negative.
func mulCacheBytes(n int, unit int64) int64 {
	if n <= 0 || unit <= 0 {
		return 0
	}
	if int64(n) > math.MaxInt64/unit {
		return math.MaxInt64
	}
	return int64(n) * unit
}

// blockCursor is one level of estimateDetailedMomentumBytes' descendant walk:
// the sibling slice at that level and the index of the next sibling to visit.
type blockCursor struct {
	blocks []*nom.AccountBlock
	next   int
}

// estimateDetailedMomentumBytes is a conservative heap-footprint estimate of dm
// for blockCache byte budgeting (GC/RSS < 400 MB target). It charges every
// variable-length payload decoding allocates at arbitrary length: the
// momentum's Data, Content, PublicKey and Signature, and the Data, PublicKey
// and Signature of every AccountBlock and every DescendantBlock at any depth.
// PublicKey and Signature are not covered by the momentum or account-block
// hash, so even an authentic block can carry multi-MiB values there (LUP-189).
//
// Byte payloads are fresh per-field clones of their wire value, so len is
// charged (allocator size-class rounding aside). Content, AccountBlocks and
// DescendantBlocks may be grown with append by a decoder, so their backing
// arrays are charged at cap; only the live elements below len are visited.
//
// Descendants are walked with an explicit stack of per-level cursors, never
// recursion, because nom accepts nesting up to MaxDescendantDepth. The stack
// holds one cursor per level of the current path, so scratch space is
// O(depth) however wide any level is. dm must be acyclic, as wire decoding
// guarantees: a block that is its own descendant would make the walk unbounded.
// A node reachable through several parents is charged once per path, which
// only overestimates. All arithmetic saturates at math.MaxInt64, and the walk
// stops as soon as the estimate saturates.
func estimateDetailedMomentumBytes(dm *nom.DetailedMomentum) int64 {
	if dm == nil {
		return 0
	}
	size := detailedMomentumOverheadBytes
	if m := dm.Momentum; m != nil {
		size = addCacheBytes(size, mulCacheBytes(cap(m.Content), momentumContentEntryBytes))
		size = addCacheBytes(size, int64(len(m.Data)))
		size = addCacheBytes(size, int64(len(m.PublicKey)))
		size = addCacheBytes(size, int64(len(m.Signature)))
	}
	size = addCacheBytes(size, mulCacheBytes(cap(dm.AccountBlocks), blockPointerSlotBytes))
	if len(dm.AccountBlocks) == 0 {
		return size
	}
	stack := []blockCursor{{blocks: dm.AccountBlocks}}
	for len(stack) > 0 && size < math.MaxInt64 {
		top := &stack[len(stack)-1]
		if top.next >= len(top.blocks) {
			stack[len(stack)-1] = blockCursor{}
			stack = stack[:len(stack)-1]
			continue
		}
		blk := top.blocks[top.next]
		top.next++
		if blk == nil {
			continue
		}
		size = addCacheBytes(size, accountBlockOverheadBytes)
		size = addCacheBytes(size, int64(len(blk.Data)))
		size = addCacheBytes(size, int64(len(blk.PublicKey)))
		size = addCacheBytes(size, int64(len(blk.Signature)))
		size = addCacheBytes(size, mulCacheBytes(cap(blk.DescendantBlocks), blockPointerSlotBytes))
		if len(blk.DescendantBlocks) > 0 {
			// top is not used past this append, which may move the stack.
			stack = append(stack, blockCursor{blocks: blk.DescendantBlocks})
		}
	}
	return size
}

// cacheBlockLocked stores cb in blockCache under h and charges exactly
// cb.bytes to blockCacheBytes (saturating, never wrapping negative). An entry
// already cached under h is released first, so replacing one never
// double-charges. A cached hash never keeps an uncachedSize entry.
func (d *Downloader) cacheBlockLocked(h types.Hash, cb cachedBlock) {
	if cb.bytes < 0 {
		cb.bytes = 0
	}
	d.uncacheBlockLocked(h)
	d.blockCache[h] = cb
	d.blockCacheBytes = addCacheBytes(d.blockCacheBytes, cb.bytes)
	delete(d.uncachedSize, h)
}

// uncacheBlockLocked removes h from blockCache and releases exactly the bytes
// charged when it was admitted, so insert, evict and pop stay symmetric.
func (d *Downloader) uncacheBlockLocked(h types.Hash) bool {
	cb, ok := d.blockCache[h]
	if !ok {
		return false
	}
	delete(d.blockCache, h)
	if d.blockCacheBytes == math.MaxInt64 {
		// The running total saturated, so subtracting would under-count the
		// remaining entries. Re-derive it; only absurd estimates get here.
		d.blockCacheBytes = d.cachedBytesLocked()
		return true
	}
	d.blockCacheBytes -= cb.bytes
	if d.blockCacheBytes < 0 {
		d.blockCacheBytes = 0
	}
	return true
}

// releasePendingLocked forgets that req is fetching h, unless a newer hedged
// request (BlockSoftTTL re-dispatch to another peer) has taken h over: that
// request's pending entry and hedge state are its own, and an older peer
// answering, or failing to answer, never clears them.
func (d *Downloader) releasePendingLocked(h types.Hash, req *blockReq) {
	if d.pendingBlocks[h] == req {
		delete(d.pendingBlocks, h)
		delete(d.softRetryExclude, h)
	}
}

// reclaimPeerRequestsLocked forgets every in-flight GetBlocksMsg of peerID so
// its hashes re-dispatch immediately and any later reply from it is unsolicited.
func (d *Downloader) reclaimPeerRequestsLocked(peerID p2p.NodeID) {
	for _, req := range d.peerBlockReqs[peerID] {
		for _, h := range req.hashes {
			d.releasePendingLocked(h, req)
		}
	}
	delete(d.peerBlockReqs, peerID)
}

// removeBlockReqLocked removes req from peerID's in-flight requests and
// reports whether it was still there.
func (d *Downloader) removeBlockReqLocked(peerID p2p.NodeID, req *blockReq) bool {
	reqs := d.peerBlockReqs[peerID]
	i := slices.Index(reqs, req)
	if i < 0 {
		return false
	}
	reqs = slices.Delete(reqs, i, i+1)
	if len(reqs) == 0 {
		delete(d.peerBlockReqs, peerID)
	} else {
		d.peerBlockReqs[peerID] = reqs
	}
	return true
}

// cachedBytesLocked sums the bytes charged for every blockCache entry,
// saturating at math.MaxInt64.
func (d *Downloader) cachedBytesLocked() int64 {
	var total int64
	for _, cb := range d.blockCache {
		total = addCacheBytes(total, cb.bytes)
	}
	return total
}

type cacheVictim struct {
	hash   types.Hash
	height uint64
	bytes  int64
}

// reserveCacheLocked makes room for a block of size bytes queued at height. It
// evicts cached blocks strictly above height, highest first, until both
// BlockCacheLimit and BlockCacheMaxBytes hold. Evicted hashes stay in
// blockOrder and are fetched again once they fit. Blocks at or below height are never
// evicted, so a block can never displace one closer to the import frontier
// (P6-01, P6-03).
//
// When eviction cannot make room, it evicts nothing and returns false (LUP-185).
//
// headOfLine marks the next block the importer needs (blockOrder[0]). It is
// always admitted, after evicting what is needed above it, so a single block
// larger than the remaining budget can never stall sync. That is the only way
// blockCacheBytes can exceed BlockCacheMaxBytes, and then the cache holds only
// that one block.
//
// Every byte comparison has the form size > cap-cached, never
// cached+size > cap: cached is never negative, so the check cannot wrap even
// when size or the running total saturates at math.MaxInt64 (LUP-189).
func (d *Downloader) reserveCacheLocked(height uint64, size int64, headOfLine bool) bool {
	fits := func() bool {
		return len(d.blockCache) < BlockCacheLimit && size <= BlockCacheMaxBytes-d.blockCacheBytes
	}
	if fits() {
		return true
	}
	var (
		victims []cacheVictim
		// keptBytes is what stays cached if every victim is evicted. It is
		// summed directly, not derived from blockCacheBytes, which may be
		// saturated.
		keptBytes int64
	)
	for h, cb := range d.blockCache {
		if cb.height > height {
			victims = append(victims, cacheVictim{hash: h, height: cb.height, bytes: cb.bytes})
		} else {
			keptBytes = addCacheBytes(keptBytes, cb.bytes)
		}
	}
	if !headOfLine &&
		(len(d.blockCache)-len(victims) >= BlockCacheLimit ||
			size > BlockCacheMaxBytes-keptBytes) {
		return false
	}
	slices.SortFunc(victims, func(a, b cacheVictim) int { return cmp.Compare(b.height, a.height) })
	for _, v := range victims {
		if fits() {
			break
		}
		d.uncacheBlockLocked(v.hash)
		d.uncachedSize[v.hash] = v.bytes
	}
	return true
}

// purgeCachedFromLocked drops every cached block peerID delivered and refunds
// its cache bytes; the hashes stay in blockOrder and are fetched again from
// other peers. No uncachedSize is kept for them: a size reported by a peer
// caught forging never defers a fetch.
func (d *Downloader) purgeCachedFromLocked(peerID p2p.NodeID) {
	for h, cb := range d.blockCache {
		if cb.origin == peerID {
			d.uncacheBlockLocked(h)
		}
	}
}

// verifyDeliveredMomentum reports whether dm is the momentum its Hash names:
// the header hashes to Hash and the body is Content, 1:1 and in order. Bytes
// failing either check can never import (the verifier rejects them with
// ErrMHashInvalid or an uncommitted-body error), so a peer that serves them in
// reply to a request for Hash has forged them (LUP-184).
func verifyDeliveredMomentum(dm *nom.DetailedMomentum) error {
	m := dm.Momentum
	if got := m.ComputeHash(); got != m.Hash {
		return fmt.Errorf("%w: height %d carries hash %s but hashes to %s", ErrForgedDelivery, m.Height, m.Hash, got)
	}
	if err := verifier.VerifyDetailedContentMatch(dm); err != nil {
		return fmt.Errorf("%w: height %d hash %s: %v", ErrForgedDelivery, m.Height, m.Hash, err)
	}
	return nil
}

// deliverableItem reports whether a BlocksMsg item can answer a sync request.
// Genesis (height 1) never does: it is trusted local state that is never
// requested, and a BlocksMsg carries it stripped of its content (P6-13), so
// it is ignored rather than mistaken for a forgery.
func deliverableItem(dm *nom.DetailedMomentum) bool {
	return dm != nil && dm.Momentum != nil && dm.Momentum.Height != 1
}

// matchBlockReply matches a non-empty BlocksMsg to the oldest of reqs naming
// any delivered item's hash, and returns that request with the items it
// asked for: the first copy of each requested hash, in reply order. It
// returns a nil request when no item answers any of reqs. Only the hashes
// the items claim are compared, so nothing is hashed or verified here.
func matchBlockReply(reqs []*blockReq, blocks []*nom.DetailedMomentum) (*blockReq, []*nom.DetailedMomentum) {
	oldest := make(map[types.Hash]int, len(reqs)*MaxBlocksResponse)
	for i, req := range reqs {
		for _, h := range req.hashes {
			if _, dup := oldest[h]; !dup {
				oldest[h] = i
			}
		}
	}
	match := -1
	for _, dm := range blocks {
		if !deliverableItem(dm) {
			continue
		}
		if i, ok := oldest[dm.Momentum.Hash]; ok && (match < 0 || i < match) {
			if match = i; match == 0 {
				break
			}
		}
	}
	if match < 0 {
		return nil, nil
	}
	req := reqs[match]
	asked := make(map[types.Hash]struct{}, len(req.hashes))
	for _, h := range req.hashes {
		asked[h] = struct{}{}
	}
	taken := make([]*nom.DetailedMomentum, 0, len(req.hashes))
	for _, dm := range blocks {
		if !deliverableItem(dm) {
			continue
		}
		if _, ok := asked[dm.Momentum.Hash]; ok {
			delete(asked, dm.Momentum.Hash)
			taken = append(taken, dm)
		}
	}
	return req, taken
}

// deliverEmptyLocked handles an empty BlocksMsg from peerID. An empty reply
// names no hash, so it identifies the request it answers only when peerID has
// exactly one in flight: that request is complete and its hashes re-dispatch
// immediately. With several in flight it could answer any of them (replies
// need not arrive in request order), so none is popped: a later non-empty
// reply identifies its own request, and the others resolve on BlockHardTTL.
func (d *Downloader) deliverEmptyLocked(peerID p2p.NodeID, now time.Time) {
	reqs := d.peerBlockReqs[peerID]
	if len(reqs) == 1 {
		req := reqs[0]
		delete(d.peerBlockReqs, peerID)
		for _, h := range req.hashes {
			d.releasePendingLocked(h, req)
			if peerID != d.sessionOrigin {
				if _, cached := d.blockCache[h]; !cached {
					d.retryOnOrigin[h] = struct{}{}
				}
			}
		}
		if peerID == d.sessionOrigin && !d.originVerified {
			// Prevent tight retry spin when an unverified origin synchronously returns empty replies.
			d.originEmptyRetryAt = now.Add(BlockSoftTTL)
		}
	}
	if rec, ok := d.peers[peerID]; ok && peerID != d.sessionOrigin {
		// One request at a time from now on, so its replies stay unambiguous.
		rec.maxInflight = 1
	}
}

// deferredFetchesLocked returns the queued hashes among the first scanLimit
// positions of blockOrder that were refused or evicted and still cannot fit:
// the blocks cached below them plus their last delivered size exceed
// BlockCacheMaxBytes. Requesting them again before the importer drains those
// blocks would only be refused again. blockOrder[0] is never deferred.
func (d *Downloader) deferredFetchesLocked(scanLimit int) map[types.Hash]struct{} {
	if len(d.uncachedSize) == 0 {
		return nil
	}
	var (
		deferred    map[types.Hash]struct{}
		cachedBelow int64
	)
	for i := 0; i < scanLimit && i < len(d.blockOrder); i++ {
		h := d.blockOrder[i].hash
		if cb, ok := d.blockCache[h]; ok {
			cachedBelow = addCacheBytes(cachedBelow, cb.bytes)
			continue
		}
		size, known := d.uncachedSize[h]
		// size <= cap-cachedBelow cannot wrap on saturated estimates (LUP-189).
		if !known || i == 0 || size <= BlockCacheMaxBytes-cachedBelow {
			continue
		}
		if deferred == nil {
			deferred = make(map[types.Hash]struct{})
		}
		deferred[h] = struct{}{}
	}
	return deferred
}

// DeliverBlocks accepts a BlocksMsg (0x16) reply from peerID into the bounded
// blockCache (BlockCacheLimit = 4,096 / BlockCacheMaxBytes = 64 MiB). Never orphans hashes
// on cache saturation (P6-01), immediately re-queues missing tails on partial
// SoftResponseLimit replies without 9s stall or 1m peer ban (P6-04), and updates
// per-peer EWMA throughput/RTT metrics (P6-02).
//
// A reply answers one GetBlocksMsg: it is matched, by the hashes its items
// claim and before any of them is hashed or verified, to peerID's oldest
// in-flight request naming any of them, and only the first copy of each hash
// that request named is taken (LUP-184). A reply from a peer with nothing in
// flight, or naming nothing it was asked for, costs no verification and is
// ignored: it is never cached, never clears another peer's pending request
// and never feeds peerID's metrics, so no peer can plant bytes under a hash
// it was not asked for or be credited with a block it did not deliver. The
// taken items are verified outside mu, and the reply counts only if the same
// session and the same request are still live afterwards, so a request made
// meanwhile never authorizes an earlier delivery. A taken item that is not
// the momentum its hash names (verifyDeliveredMomentum) is a forged
// delivery: the reply is discarded, peerID is made ineligible, its requests
// reclaimed and its cached blocks purged in one step, and peerID alone is
// quarantined and dropped.
//
// Every momentum in blocks must be acyclic: no AccountBlock may be reachable
// from its own DescendantBlocks. Wire decoding always yields trees, and the
// byte estimate charged against BlockCacheMaxBytes walks every descendant, so
// an in-process caller handing over a cyclic graph would make that walk
// unbounded.
func (d *Downloader) DeliverBlocks(peerID p2p.NodeID, blocks []*nom.DetailedMomentum) int {
	added, _ := d.DeliverBlocksClaimed(peerID, blocks)
	return added
}

// DeliverBlocksClaimed is DeliverBlocks, and also reports which momentums of
// blocks belong to the active sync session. claimed holds the hash of every
// one the session has queued, cached, staged or handed to its importer,
// whether or not this reply added it to the cache; it is nil when there is
// none or no session runs.
//
// The claim covers the whole reply, whoever sent it and whether or not the
// session asked peerID for anything: a reply the session ignores as
// unsolicited, or discards as forged, still names its momentums (LUP-184,
// LUP-186). Only the hashes the items carry are looked up, so claiming hashes
// or verifies nothing.
//
// The session imports its claimed momentums itself, so the caller must keep
// them from any other importer (ProtocolManager keeps them from the Fetcher).
// A momentum imported behind the session's back turns the batch that carries
// it into one that no longer extends the frontier.
func (d *Downloader) DeliverBlocksClaimed(peerID p2p.NodeID, blocks []*nom.DetailedMomentum) (added int, claimed map[types.Hash]struct{}) {
	d.mu.Lock()
	if !d.syncing {
		d.mu.Unlock()
		return 0, nil
	}
	if len(d.peerBlockReqs[peerID]) == 0 {
		// Nothing was asked of peerID: whatever it sent is unsolicited.
		claimed = d.claimLocked(blocks)
		d.mu.Unlock()
		return 0, claimed
	}
	if len(blocks) == 0 {
		d.deliverEmptyLocked(peerID, d.clock.Now())
		d.mu.Unlock()
		d.signalDeliver()
		return 0, nil
	}
	req, taken := matchBlockReply(d.peerBlockReqs[peerID], blocks)
	if req == nil {
		// Unsolicited: nothing in this reply was requested from peerID.
		claimed = d.claimLocked(blocks)
		d.mu.Unlock()
		return 0, claimed
	}
	gen := d.sessionGen
	d.mu.Unlock()

	// Integrity depends only on the bytes: verify the taken items outside mu.
	var forgedErr error
	for _, dm := range taken {
		if err := d.verifyDelivered(dm); err != nil {
			forgedErr = err
			break
		}
	}

	d.mu.Lock()
	if !d.syncing || d.sessionGen != gen || !d.removeBlockReqLocked(peerID, req) {
		// The session or the request ended while the reply was verified
		// (reclaimed, timed out, answered): the reply no longer answers
		// anything. What a session still running holds is claimed all the same.
		claimed = d.claimLocked(blocks)
		d.mu.Unlock()
		return 0, claimed
	}
	now := d.clock.Now()

	if forgedErr != nil {
		// LUP-184: peerID answered a request for a hash with bytes that are
		// not that momentum. Hold it against peerID alone, in one step under
		// mu so no dispatch can pick it in between: back it off, discard the
		// reply, return every hash it was asked for to the queue, drop the
		// blocks it delivered before, and never touch another peer's requests.
		if rec, ok := d.peers[peerID]; ok {
			rec.unproductiveUntil = now.Add(UnproductivePeerBackoff)
		}
		for _, h := range req.hashes {
			d.releasePendingLocked(h, req)
		}
		d.reclaimPeerRequestsLocked(peerID)
		d.purgeCachedFromLocked(peerID)
		if peerID == d.sessionOrigin {
			d.originRejected = true
		}
		// The hashes stay queued, so the reply's momentums are still the
		// session's: no other importer may take the discarded bytes.
		claimed = d.claimLocked(blocks)
		d.mu.Unlock()
		if d.cfg.Logger != nil {
			d.cfg.Logger.Warn("sync peer delivered a forged momentum",
				"peer", peerID.ShortHex(),
				"err", forgedErr.Error(),
			)
		}
		d.rejectPeer(peerID, forgedErr)
		d.signalDeliver()
		return 0, claimed
	}

	for _, dm := range taken {
		h := dm.Momentum.Hash
		queuedHeight, wanted := d.hashQueueSet[h]
		if !wanted {
			continue
		}
		if peerID == d.sessionOrigin && queuedHeight > d.originHeld {
			d.originHeld = queuedHeight
		}

		if _, exists := d.blockCache[h]; exists {
			// A hedged duplicate: the other requested peer answered first.
			d.releasePendingLocked(h, req)
			delete(d.softRetryExclude, h)
			delete(d.retryOnOrigin, h)
			continue
		}

		// P6-01, LUP-185: check both caps BEFORE releasing the pending request,
		// for every block, at any cache size. Only blocks above h may be evicted,
		// and only the next block to import may exceed the byte cap. If there
		// is no room, leave h uncached and release it so blockOrder fetches it
		// again; uncachedSize defers that until it can fit.
		dmSize := d.blockBytes(dm)
		headOfLine := len(d.blockOrder) > 0 && d.blockOrder[0].hash == h
		if !d.reserveCacheLocked(queuedHeight, dmSize, headOfLine) {
			d.uncachedSize[h] = dmSize
			d.releasePendingLocked(h, req)
			continue
		}

		d.cacheBlockLocked(h, cachedBlock{
			dm:     dm,
			height: queuedHeight,
			origin: peerID,
			bytes:  dmSize,
		})
		d.releasePendingLocked(h, req)
		delete(d.softRetryExclude, h)
		delete(d.retryOnOrigin, h)
		added++
	}

	// P6-04: The matched request is complete: clear pendingBlocks for any
	// unreturned tail hashes (e.g., SoftResponseLimit 2 MiB truncation) so they
	// re-dispatch immediately without a 9s stall or 1-minute peer penalty!
	for _, h := range req.hashes {
		if _, cached := d.blockCache[h]; !cached {
			d.releasePendingLocked(h, req)
		}
	}
	// Update peer EWMA RTT, throughput, and adaptive pipelining cap (P6-02),
	// counting the distinct hashes peerID was asked for and answered, so
	// repeated copies of one hash earn no extra credit.
	solicited := len(taken)
	if rec, ok := d.peers[peerID]; ok {
		rtt := now.Sub(req.sentAt)
		if rtt < time.Millisecond {
			rtt = time.Millisecond
		}
		rec.rttEwma = (rec.rttEwma*3 + rtt) / 4
		secs := rtt.Seconds()
		if secs < 0.001 {
			secs = 0.001
		}
		instRate := float64(solicited) / secs
		rec.rateEwma = rec.rateEwma*0.7 + instRate*0.3
		rec.consecutiveTimeouts = 0
		rec.lastDeliveredAt = now
		if solicited >= len(req.hashes) && rec.rttEwma <= 300*time.Millisecond {
			if rec.maxInflight < MaxPeerMaxInflight {
				rec.maxInflight++
			}
			if rec.batchCap < MaxBlocksResponse {
				rec.batchCap = min(MaxBlocksResponse, rec.batchCap+16)
			}
		} else if solicited < len(req.hashes)/2 && solicited >= 1 {
			// Peer hit SoftResponseLimit early; gently tune batchCap toward observed sweet spot.
			rec.batchCap = max(1, (rec.batchCap+solicited)/2)
		}
	}

	if added > 0 {
		d.sessionProgress = now
	}
	claimed = d.claimLocked(blocks)
	d.mu.Unlock()

	d.signalDeliver()
	return added, claimed
}

// claimLocked returns the hashes of the momentums in blocks that belong to
// the active sync session: every one still queued, which covers the cached
// ones, and every one that left the queue for the reorg stage or the importer.
// It is nil when there is none. Only the hash each item carries is looked up.
func (d *Downloader) claimLocked(blocks []*nom.DetailedMomentum) map[types.Hash]struct{} {
	var claimed map[types.Hash]struct{}
	for _, dm := range blocks {
		if dm == nil || dm.Momentum == nil {
			continue
		}
		h := dm.Momentum.Hash
		if _, queued := d.hashQueueSet[h]; !queued {
			if _, importing := d.inFlightImportSet[h]; !importing {
				continue
			}
		}
		if claimed == nil {
			claimed = make(map[types.Hash]struct{}, len(blocks))
		}
		claimed[h] = struct{}{}
	}
	return claimed
}

// SelectSyncPeer selects the highest-TD eligible peer (skipping quarantined
// peers and peers in 1-minute unproductive backoff), breaking ties using fair
// round-robin turn rotation (spec/08 §2.2). A peer known to hold that height
// goes before one that merely relayed a momentum of it.
func (d *Downloader) SelectSyncPeer() (SyncPeer, uint64, bool) {
	var curH uint64
	if d.cfg.CurrentHead != nil {
		_, curH = d.cfg.CurrentHead()
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	now := d.clock.Now()
	n := len(d.peerOrder)
	if n == 0 {
		return nil, 0, false
	}

	var best SyncPeer
	var bestH, bestHeld uint64
	bestIdx := -1
	for off := 0; off < n; off++ {
		idx := (d.turn + off) % n
		id := d.peerOrder[idx]
		rec, ok := d.peers[id]
		if !ok {
			continue
		}
		if d.cfg.Quarantine != nil && d.cfg.Quarantine.IsQuarantined(id) {
			continue
		}
		if now.Before(rec.unproductiveUntil) {
			continue
		}
		t := d.syncTargetLocked(rec.peer, curH)
		if t.goal > curH && (best == nil || t.goal > bestH || (t.goal == bestH && t.held > bestHeld)) {
			best = rec.peer
			bestH, bestHeld = t.goal, t.held
			bestIdx = idx
		}
	}
	if best == nil {
		return nil, 0, false
	}
	d.turn = (bestIdx + 1) % n
	return best, bestH, true
}

// nextHealthyPeerLocked selects an eligible non-quarantined, non-backed-off
// peer advertising at least minHeight that has available per-peer in-flight
// capacity (P6-02). Spreads work across least-loaded peers first (using d.turn
// round-robin for fair fanout and exploration of newly connected peers), while
// fast peers naturally drain more chunks per second via higher maxInflight and
// faster completion.
func (d *Downloader) nextHealthyPeerLocked(exclude p2p.NodeID, minHeight uint64) (SyncPeer, int) {
	n := len(d.peerOrder)
	if n == 0 {
		return nil, 0
	}
	now := d.clock.Now()
	var (
		bestPeer   SyncPeer
		bestCap    int
		bestIdx    = -1
		bestInf    int
		bestSlow   bool
		fastestRTT = time.Hour
	)
	for _, id := range d.peerOrder {
		if rec, ok := d.peers[id]; ok && !rec.lastDeliveredAt.IsZero() && rec.rttEwma < fastestRTT {
			fastestRTT = rec.rttEwma
		}
	}
	slowThreshold := fastestRTT * 4
	if slowThreshold < 400*time.Millisecond {
		slowThreshold = 400 * time.Millisecond
	}

	for off := 0; off < n; off++ {
		idx := (d.turn + off) % n
		id := d.peerOrder[idx]
		if !exclude.IsZero() && id == exclude {
			continue
		}
		rec, ok := d.peers[id]
		if !ok {
			continue
		}
		if d.cfg.Quarantine != nil && d.cfg.Quarantine.IsQuarantined(id) {
			continue
		}
		if now.Before(rec.unproductiveUntil) {
			continue
		}
		if minHeight > 0 {
			_, headH := rec.peer.Head()
			if headH < minHeight {
				continue
			}
		}
		inflight := len(d.peerBlockReqs[id])
		maxInf := rec.maxInflight
		if maxInf <= 0 {
			maxInf = DefaultPeerMaxInflight
		}
		if inflight >= maxInf {
			continue
		}
		isSlow := !rec.lastDeliveredAt.IsZero() && rec.rttEwma > slowThreshold
		// Prefer non-slow peers first, then fewest in-flight requests (round-robin tie-break via d.turn).
		if bestPeer == nil || (!isSlow && bestSlow) || (isSlow == bestSlow && inflight < bestInf) {
			bestPeer = rec.peer
			bestCap = rec.batchCap
			if bestCap <= 0 {
				bestCap = MaxBlocksResponse
			}
			bestIdx = idx
			bestInf = inflight
			bestSlow = isSlow
		}
	}
	if bestPeer == nil {
		return nil, 0
	}
	d.turn = (bestIdx + 1) % n
	return bestPeer, bestCap
}

// blkDispatch is a GetBlocksMsg the sync loop sends after releasing mu.
type blkDispatch struct {
	peer   SyncPeer
	hashes []types.Hash
}

// scheduleBlockFetchesLocked plans the session's next GetBlocksMsg requests in
// strict ascending height order and records them as in flight. The caller sends
// them after releasing mu (P6-01..P6-04).
//   - The first HeadOfLinePrioritySlots (512) positions of blockOrder are never
//     throttled by BlockThrottleThreshold (P6-03).
//   - Positions past them are requested only while cached + in flight stays
//     below BlockCacheLimit (4,096) and the byte cache below
//     BlockCacheMaxBytes (P6-02). A chunk never spans that boundary, so the
//     throttle is checked before any position past it is collected (LUP-185).
//   - Per-peer in-flight requests are bounded by peer.maxInflight (1..4) (P6-02).
func (d *Downloader) scheduleBlockFetchesLocked(origin SyncPeer, now time.Time) []blkDispatch {
	if len(d.blockOrder) == 0 || (!d.originVerified && now.Before(d.originEmptyRetryAt)) {
		return nil
	}
	scanLimit := len(d.blockOrder)
	if !d.originVerified {
		if scanLimit > MaxBlocksResponse {
			scanLimit = MaxBlocksResponse
		}
	} else if scanLimit > BlockCacheLimit {
		scanLimit = BlockCacheLimit
	}
	deferred := d.deferredFetchesLocked(scanLimit)

	// Collect eligible hashes in strict ascending height order.
	var jobs []blkDispatch
	pos := 0
	for pos < scanLimit {
		inHoL := pos < HeadOfLinePrioritySlots
		if !inHoL {
			if len(d.blockCache) >= BlockThrottleThreshold ||
				len(d.blockCache)+len(d.pendingBlocks) >= BlockCacheLimit ||
				d.blockCacheBytes >= BlockCacheMaxBytes {
				break
			}
		}

		// Find next needed (uncached, non-pending OR soft-retryable) hash at or after pos.
		var (
			chunk       []types.Hash
			maxH        uint64
			forceOrigin = !d.originVerified
			excludePeer p2p.NodeID
		)

		// Reserve capacity for this chunk. A head-of-line chunk stops at the
		// last head-of-line position.
		chunkCap := MaxBlocksResponse
		scanEnd := scanLimit
		if inHoL {
			scanEnd = min(scanLimit, HeadOfLinePrioritySlots)
		} else {
			remCap := BlockCacheLimit - (len(d.blockCache) + len(d.pendingBlocks))
			if remCap <= 0 {
				break
			}
			if remCap < chunkCap {
				chunkCap = remCap
			}
		}

		// First probe which peer will own this chunk so we respect its adaptive batchCap.
		var chunkNextPos []int
		for pos < scanEnd && len(chunk) < chunkCap {
			qh := d.blockOrder[pos]
			pos++
			if _, cached := d.blockCache[qh.hash]; cached {
				continue
			}
			if _, wait := deferred[qh.hash]; wait {
				continue
			}
			_, isPending := d.pendingBlocks[qh.hash]
			slowPeer, isSoftRetry := d.softRetryExclude[qh.hash]
			if isPending && !isSoftRetry {
				continue
			}
			if _, mustOrig := d.retryOnOrigin[qh.hash]; mustOrig {
				forceOrigin = true
			}
			if isSoftRetry && excludePeer.IsZero() {
				excludePeer = slowPeer
			}
			if qh.height > maxH {
				maxH = qh.height
			}
			chunk = append(chunk, qh.hash)
			chunkNextPos = append(chunkNextPos, pos)
			if !d.originVerified && len(chunk) >= MaxBlocksResponse {
				break
			}
		}
		if len(chunk) == 0 {
			if pos < scanLimit {
				// The head-of-line scan reached its boundary with nothing to
				// request: positions past it go through the throttle first.
				continue
			}
			break
		}

		var (
			p       SyncPeer
			peerCap int
		)
		if forceOrigin {
			if len(d.peerBlockReqs[origin.ID()]) < MaxPeerMaxInflight {
				p = origin
				peerCap = MaxBlocksResponse
			}
		} else {
			p, peerCap = d.nextHealthyPeerLocked(excludePeer, maxH)
			if p == nil && !excludePeer.IsZero() {
				// No alternate peer available; do not re-hit slowPeer immediately unless HardTTL expires.
				break
			}
			if p == nil && len(d.peerBlockReqs[origin.ID()]) < MaxPeerMaxInflight {
				p = origin
				peerCap = MaxBlocksResponse
			}
		}
		if p == nil {
			// All eligible peers are currently at their per-peer in-flight cap (P6-02).
			break
		}
		if peerCap > 0 && len(chunk) > peerCap {
			// Respect peer's adaptive batchCap; resume scan strictly after the last included hash.
			chunk = chunk[:peerCap]
			pos = chunkNextPos[peerCap-1]
		}

		req := &blockReq{peerID: p.ID(), hashes: chunk, sentAt: now}
		d.peerBlockReqs[p.ID()] = append(d.peerBlockReqs[p.ID()], req)
		for _, h := range chunk {
			d.pendingBlocks[h] = req
			delete(d.softRetryExclude, h)
			delete(d.retryOnOrigin, h)
		}
		jobs = append(jobs, blkDispatch{peer: p, hashes: chunk})

		// While !originVerified, dispatch only 1 initial chunk strictly to origin.
		if !d.originVerified {
			break
		}
	}
	return jobs
}

// takeReadyPrefixLocked removes up to limit contiguous cached blocks from the
// front of blockOrder, refunds their cache bytes and marks them in flight for
// import. It returns them in height order.
func (d *Downloader) takeReadyPrefixLocked(limit int) []readyBlock {
	readyCount := 0
	for readyCount < len(d.blockOrder) && readyCount < limit {
		if _, ok := d.blockCache[d.blockOrder[readyCount].hash]; !ok {
			break
		}
		readyCount++
	}
	if readyCount == 0 {
		return nil
	}
	ready := make([]readyBlock, 0, readyCount)
	for _, qh := range d.blockOrder[:readyCount] {
		h := qh.hash
		cb := d.blockCache[h]
		ready = append(ready, readyBlock{hash: h, height: qh.height, dm: cb.dm, bytes: cb.bytes, deliverer: cb.origin})
		d.uncacheBlockLocked(h)
		delete(d.hashQueueSet, h)
		delete(d.pendingBlocks, h)
		delete(d.softRetryExclude, h)
		delete(d.retryOnOrigin, h)
		delete(d.uncachedSize, h)
		d.inFlightImportSet[h] = struct{}{}
	}
	d.blockOrder = d.blockOrder[readyCount:]
	// Compact backing array to prevent monotonic slice memory growth.
	if len(d.blockOrder) == 0 {
		d.blockOrder = nil
	} else if cap(d.blockOrder) > 4096 && len(d.blockOrder) < cap(d.blockOrder)/4 {
		compacted := make([]queuedHash, len(d.blockOrder))
		copy(compacted, d.blockOrder)
		d.blockOrder = compacted
	}
	return ready
}

// closeStage resets stage, removing its spill file, and logs a cleanup failure.
func (d *Downloader) closeStage(stage *reorgStage) {
	if err := stage.reset(); err != nil && d.cfg.Logger != nil {
		d.cfg.Logger.Warn("could not remove reorg stage file", "err", err.Error())
	}
}

// allCanonical reports whether every hash is canonical locally. It is false
// when hashes is empty or the Downloader has no HasMomentum to ask.
func (d *Downloader) allCanonical(hashes []types.Hash) bool {
	if d.cfg.HasMomentum == nil || len(hashes) == 0 {
		return false
	}
	for _, h := range hashes {
		if !d.cfg.HasMomentum(h) {
			return false
		}
	}
	return true
}

func (d *Downloader) clearSessionQueuesLocked() {
	d.sessionGen++
	d.headerQueue = nil
	d.blockOrder = nil
	clear(d.hashQueueSet)
	clear(d.inFlightImportSet)
	d.activeImportChunks = 0
	clear(d.pendingBlocks)
	clear(d.peerBlockReqs)
	clear(d.softRetryExclude)
	clear(d.retryOnOrigin)
	clear(d.blockCache)
	d.blockCacheBytes = 0
	clear(d.uncachedSize)
}

func (d *Downloader) resetSessionLocked() {
	d.syncing = false
	d.sessionOrigin = p2p.NodeID{}
	d.sessionOriginPeer = nil
	d.ancestorOverlapRefreshed = false
	d.originRejected = false
	d.originHeld = 0
	d.originNotReady = false
	d.originDisconnected = false
	d.originVerified = false
	d.originEmptyRetryAt = time.Time{}
	d.originHeaderTimeouts = 0
	d.targetHeight = 0
	d.clearSessionQueuesLocked()
}

func (d *Downloader) dropSessionOrigin(origin SyncPeer, reason p2p.DiscReason) {
	if origin == nil {
		return
	}
	d.MarkUnproductive(origin.ID())
	origin.Disconnect(reason)
	if d.cfg.OnDropPeer != nil {
		d.cfg.OnDropPeer(origin.ID(), reason)
	}
}

// dropPeer backs off and disconnects peerID, the peer a sync failure belongs to.
func (d *Downloader) dropPeer(peerID p2p.NodeID, reason p2p.DiscReason) {
	if peerID.IsZero() {
		return
	}
	d.mu.Lock()
	var p SyncPeer
	if rec, ok := d.peers[peerID]; ok {
		p = rec.peer
		rec.unproductiveUntil = d.clock.Now().Add(UnproductivePeerBackoff)
	} else if peerID == d.sessionOrigin {
		p = d.sessionOriginPeer
	}
	d.mu.Unlock()
	if p != nil {
		p.Disconnect(reason)
	}
	if d.cfg.OnDropPeer != nil {
		d.cfg.OnDropPeer(peerID, reason)
	}
}

// rejectPeer quarantines and drops peerID for a forged delivery (LUP-184), as
// ReorgManager would had the bytes reached import.
func (d *Downloader) rejectPeer(peerID p2p.NodeID, cause error) {
	if d.cfg.Quarantine != nil {
		var addr string
		if d.cfg.PeerAddr != nil {
			addr = d.cfg.PeerAddr(peerID)
		}
		d.cfg.Quarantine.QuarantinePeer(peerID, addr, cause.Error())
	}
	d.dropPeer(peerID, p2p.DiscUselessPeer)
}

type asyncReadyChunk struct {
	batch  []*nom.DetailedMomentum
	hashes []types.Hash
	attr   BatchAttribution
}

type asyncPreChunk struct {
	batch  []*nom.DetailedMomentum
	pre    []*pipeline.PreverifiedDetailed
	hashes []types.Hash
	attr   BatchAttribution
}

type asyncImportResult struct {
	outcome ReorgOutcome
	hashes  []types.Hash
	err     error
}

// settleImport treats a chunk the local chain already holds in full (its
// momentums imported meanwhile, e.g. from gossip) as completed progress: it is
// nobody's failure, and the session goes on with the next chunk.
func settleImport(outcome ReorgOutcome, err error) (ReorgOutcome, error) {
	if errors.Is(err, ErrBatchAlreadyCanonical) {
		return outcome, nil
	}
	return outcome, err
}

type sessionImporter struct {
	tg      *common.TaskGroup
	readyCh chan asyncReadyChunk
	resCh   chan asyncImportResult
}

func (d *Downloader) startSessionImporter(parentCtx context.Context) *sessionImporter {
	imp := &sessionImporter{
		tg:      common.NewTaskGroup(parentCtx),
		readyCh: make(chan asyncReadyChunk, ImportPipelineDepth),
		resCh:   make(chan asyncImportResult, ImportPipelineDepth+1),
	}

	if d.cfg.PreverifyBatch != nil && d.cfg.ImportPreverified != nil {
		preCh := make(chan asyncPreChunk, ImportPipelineDepth)
		// Stage 2: Parallel stateless pre-verification outside L1 AcquireInsert() (P6-08).
		imp.tg.Go(func(sctx context.Context) {
			defer close(preCh)
			for {
				select {
				case <-sctx.Done():
					return
				case item, ok := <-imp.readyCh:
					if !ok {
						return
					}
					pre, err := d.cfg.PreverifyBatch(sctx, item.batch)
					if err != nil {
						select {
						case imp.resCh <- asyncImportResult{hashes: item.hashes, err: err}:
						case <-sctx.Done():
						}
						d.signalDeliver()
						return
					}
					select {
					case preCh <- asyncPreChunk{batch: item.batch, pre: pre, hashes: item.hashes, attr: item.attr}:
					case <-sctx.Done():
						return
					}
				}
			}
		})
		// Stage 3/4: Prefetch + deterministic single-writer coalesced commit (P6-08).
		imp.tg.Go(func(sctx context.Context) {
			for item := range preCh {
				if sctx.Err() != nil {
					return
				}
				outcome, err := settleImport(d.cfg.ImportPreverified(sctx, item.attr, item.pre))
				if outcome.Imported > 0 {
					d.recordSyncProgress()
				}
				select {
				case imp.resCh <- asyncImportResult{outcome: outcome, hashes: item.hashes, err: err}:
				case <-sctx.Done():
					return
				}
				d.signalDeliver()
				if err != nil {
					return
				}
			}
		})
	} else {
		// Direct async Stage-4 importer when custom ImportBatch callback is provided.
		imp.tg.Go(func(sctx context.Context) {
			for {
				select {
				case <-sctx.Done():
					return
				case item, ok := <-imp.readyCh:
					if !ok {
						return
					}
					outcome, err := settleImport(d.cfg.ImportBatch(sctx, item.attr, item.batch))
					if outcome.Imported > 0 {
						d.recordSyncProgress()
					}
					select {
					case imp.resCh <- asyncImportResult{outcome: outcome, hashes: item.hashes, err: err}:
					case <-sctx.Done():
						return
					}
					d.signalDeliver()
					if err != nil {
						return
					}
				}
			}
		})
	}
	return imp
}

func (si *sessionImporter) stop() {
	if si == nil {
		return
	}
	si.tg.Stop()
}

// SynchroniseWith runs one complete windowed sync session anchored on origin
// with capacity-reserved multi-peer block fetching (cached+inFlight <= 4,096),
// HoL priority, instant partial-reply recovery, FIFO header pipelining, and
// async Stage-1 -> Stage-2 -> Stage-3/4 overlap (P6-01..P6-11).
func (d *Downloader) SynchroniseWith(ctx context.Context, origin SyncPeer) error {
	if origin == nil {
		return ErrSyncNoPeers
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var curH uint64
	if d.cfg.CurrentHead != nil {
		_, curH = d.cfg.CurrentHead()
	}

	d.mu.Lock()
	target := d.syncTargetLocked(origin, curH)
	targetH := target.goal
	if targetH <= curH {
		d.mu.Unlock()
		return nil
	}
	if d.syncing {
		d.mu.Unlock()
		return ErrSyncBusy
	}
	now := d.clock.Now()
	d.syncing = true
	d.sessionOrigin = origin.ID()
	d.sessionOriginPeer = origin
	d.sessionStarted = now
	d.sessionProgress = now
	d.ancestorOverlapRefreshed = false
	d.originRejected = false
	d.originHeld = target.held
	d.originNotReady = false
	d.originDisconnected = false
	d.originVerified = false
	d.originEmptyRetryAt = time.Time{}
	d.originHeaderTimeouts = 0
	d.targetHeight = targetH
	d.nextHeaderH = curH + 1
	if d.nextHeaderH == 0 {
		d.nextHeaderH = 1
	}
	d.clearSessionQueuesLocked()
	d.mu.Unlock()

	var imp *sessionImporter
	hasImporter := d.cfg.ImportBatch != nil || (d.cfg.PreverifyBatch != nil && d.cfg.ImportPreverified != nil)
	if hasImporter {
		imp = d.startSessionImporter(ctx)
	}
	stage := newReorgStage(d.cfg.SpillDir)

	defer func() {
		if imp != nil {
			imp.stop()
		}
		d.closeStage(stage)
		d.mu.Lock()
		d.resetSessionLocked()
		d.mu.Unlock()
	}()

	backedUpForReorg := false
	inFlightChunks := 0
	sessionImported := 0
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	// submitted tracks, in submission order, every chunk handed to the session
	// importer whose result has not been drained yet, so an import deferral can
	// retain the uncommitted momentums instead of re-fetching them.
	type submittedChunk struct {
		hashes []types.Hash
		blocks []readyBlock
	}
	var submitted []submittedChunk
	// deferredUntil holds back chunk submission while a candidate is inside its
	// local deferred-import cooldown (*ImportDeferredError.RetryAfter).
	var deferredUntil time.Time
	// lastDeferred is the momentum the most recent import deferral named (the
	// zero hash if the importer named none). It bounds the retry: a deferred
	// momentum is retried once, and deferring it again ends the session. It is
	// forgotten once a chunk imports without deferring, so the next deferral,
	// of any momentum, gets its own retry.
	var (
		lastDeferred    types.Hash
		hasLastDeferred bool
	)

	// handleImportDeferred keeps the session alive across a local, transient
	// *ImportDeferredError (LUP-193): the committed prefix was already credited,
	// the uncommitted suffix and every chunk queued behind it are re-queued as
	// cached blocks (no peer re-fetch), and submission pauses until RetryAfter
	// elapses. The session origin is neither dropped nor marked unproductive.
	//
	// The retry is bounded. It reports false, leaving the caller to end the
	// session with the deferral error and no penalty for any peer, when:
	//   - the same momentum was deferred by the previous deferral too, with no
	//     chunk imported cleanly in between. A deferral that outlives its own
	//     RetryAfter is not transient for this session, and retaining its
	//     suffix again would hold the session, and its paused stall clock,
	//     forever;
	//   - the session origin has disconnected. Its chain is the one that
	//     deferred, so the session is not kept waiting on a peer that is gone.
	// Either way syncLoop is free to select a peer again, possibly one whose
	// chain imports. It also reports false, with the same outcome, while a
	// reorg candidate prefix is staged (see below).
	handleImportDeferred := func(res asyncImportResult, de *ImportDeferredError) bool {
		idx := -1
		if len(res.hashes) > 0 {
			idx = slices.IndexFunc(submitted, func(c submittedChunk) bool {
				return len(c.hashes) > 0 && c.hashes[0] == res.hashes[0]
			})
		}
		if idx < 0 {
			return false
		}
		repeated := hasLastDeferred && de.MomentumHash == lastDeferred
		d.mu.Lock()
		originGone := d.originDisconnected
		d.mu.Unlock()
		if repeated || originGone {
			if d.cfg.Logger != nil {
				d.cfg.Logger.Info("sync import deferred; ending session without penalizing any peer",
					"peer", origin.ID().ShortHex(),
					"hash", de.MomentumHash.String(),
					"imported", res.outcome.Imported,
					"repeated", repeated,
					"originGone", originGone,
				)
			}
			return false
		}
		lastDeferred, hasLastDeferred = de.MomentumHash, true

		if stage.len() > 0 {
			// A reorg candidate prefix is staged behind the submitted chunks
			// (LUP-185). Its blocks are in neither the window nor a chunk, so
			// the window cannot be put back in order around them: end the
			// session with the deferral error instead of retaining.
			return false
		}
		// The importer stops at its first error, so nothing queued behind the
		// deferred chunk was imported: retain all of it, in order.
		var retained []readyBlock
		for i, c := range submitted {
			blocks := c.blocks
			if i == idx {
				blocks = blocks[min(max(res.outcome.Imported, 0), len(blocks)):]
			}
			retained = append(retained, blocks...)
		}
		imp.stop()
		submitted = nil
		inFlightChunks = 0

		now := d.clock.Now()
		d.mu.Lock()
		d.activeImportChunks = 0
		// The committed prefix already left inFlightImportSet with res.hashes;
		// requeueDeferredLocked releases every retained hash.
		d.requeueDeferredLocked(retained)
		deferredUntil = now.Add(max(de.RetryAfter, 0))
		d.sessionProgress = now
		d.mu.Unlock()

		imp = d.startSessionImporter(ctx)
		if d.cfg.Logger != nil {
			d.cfg.Logger.Info("sync import deferred; retaining uncommitted momentums",
				"peer", origin.ID().ShortHex(),
				"hash", de.MomentumHash.String(),
				"imported", res.outcome.Imported,
				"retained", len(retained),
				"retryAfter", de.RetryAfter.String(),
			)
		}
		return true
	}

	drainImportResults := func() (rewound bool, retErr error) {
		if imp == nil {
			return false, nil
		}
		for {
			select {
			case res := <-imp.resCh:
				inFlightChunks--
				d.mu.Lock()
				if d.activeImportChunks > 0 {
					d.activeImportChunks--
				}
				for _, h := range res.hashes {
					delete(d.inFlightImportSet, h)
				}
				if res.outcome.Imported > 0 {
					sessionImported += res.outcome.Imported
					d.originVerified = true
					d.sessionProgress = d.clock.Now()
				} else if res.err == nil {
					d.sessionProgress = d.clock.Now()
				}
				d.mu.Unlock()
				var deferred *ImportDeferredError
				if !errors.As(res.err, &deferred) && len(res.hashes) > 0 {
					submitted = slices.DeleteFunc(submitted, func(c submittedChunk) bool {
						return len(c.hashes) > 0 && c.hashes[0] == res.hashes[0]
					})
				}
				if res.err == nil {
					// A chunk imported without deferring: the session is past
					// the momentum it last deferred on.
					hasLastDeferred = false
				}
				if res.err != nil {
					if errors.Is(res.err, chain.ErrCanonicalStateUncertain) || errors.Is(res.err, chain.ErrUnknownActiveSpork) {
						if d.cfg.OnFatalError != nil {
							d.cfg.OnFatalError(res.err)
						}
						return false, res.err
					}
					// Local transient deferral: keep the session and the honest
					// origin, retain the uncommitted suffix, and wait RetryAfter,
					// at most once per deferred momentum. A repeated deferral, or
					// one that arrives after the origin left, falls through and
					// ends the session below without penalizing anyone.
					if deferred != nil && handleImportDeferred(res, deferred) {
						return false, nil
					}
					// Local, non-peer failures end the session WITHOUT disconnecting or
					// backing off the origin: the batch was never judged invalid, so
					// a later session simply retries it. This covers deferred far
					// embedded receives, cancellation, and vmerr.ErrVerifierInternal
					// (e.g. this node cannot load the historical MomentumStore a
					// delayed embedded receive is anchored at, or a local DB/VM
					// fault). ReorgManager never quarantines on these either
					// (isValidationRejection); dropping here would evict honest
					// peers one by one (issue #74 / LUP-225).
					if IsImportDeferred(res.err) || errors.Is(res.err, vmerr.ErrVerifierInternal) ||
						errors.Is(res.err, context.Canceled) || errors.Is(res.err, context.DeadlineExceeded) {
						return false, res.err
					}
					// This node could not read the historical spork state an
					// acknowledgement recency check needs (LUP-142). That is a
					// local fault, not a verdict on the batch: end the session
					// without disconnecting, backing off, or quarantining the
					// origin, and without halting the node (not fatal).
					if errors.Is(res.err, chain.ErrHistoricalSporkStateUnavailable) {
						return false, res.err
					}
					// Whether a momentum is too far in the future depends on
					// this node's clock. When the elected producer signed it,
					// nobody is at fault, so the origin keeps its connection,
					// but asking it again right away would only fetch the same
					// momentum: back it off.
					if errors.Is(res.err, ErrMomentumEarly) {
						d.backOff(origin.ID(), ImportDeferredCooldown)
						return false, res.err
					}
					if errors.Is(res.err, chain.ErrLocalStateFailure) {
						// The batch was rejected for a local reason and canonical
						// state is intact: end the session without dropping or
						// marking the origin peer.
						return false, errors.Join(ErrSyncLocalImportFailure, res.err)
					}
					// Every momentum of the batch became canonical while the
					// session held it: the Fetcher imported the same momentums
					// from gossip or an announcement (it admits children of
					// the head while the node syncs). The origin served
					// canonical momentums, so the batch says nothing against
					// it. End the session without disconnecting or backing
					// it off; the next session resumes from the new head.
					if errors.Is(res.err, ErrBatchInconclusive) && d.allCanonical(res.hashes) {
						return false, res.err
					}
					if d.cfg.CurrentHead != nil {
						_, curH = d.cfg.CurrentHead()
					}
					if errors.Is(res.err, ErrBatchMisplaced) && !backedUpForReorg && curH > 1 {
						backedUpForReorg = true
						imp.stop()
						inFlightChunks = 0
						submitted = nil
						deferredUntil = time.Time{}
						d.closeStage(stage)
						rewind := uint64(2)
						if curH > MaxSideChainRollback {
							rewind = curH - MaxSideChainRollback + 1
						}
						d.mu.Lock()
						d.clearSessionQueuesLocked()
						d.originVerified = false
						d.originHeaderTimeouts = 0
						d.originEmptyRetryAt = time.Time{}
						d.nextHeaderH = rewind
						d.sessionProgress = d.clock.Now()
						d.mu.Unlock()
						imp = d.startSessionImporter(ctx)
						return true, nil
					}
					// Batch rejection drops ONLY the peer it belongs to (spec/09 §3.7,
					// LUP-184): the session origin for a verdict its hash list
					// decides, otherwise the deliverer of the failing momentum. A
					// failure no peer is answerable for drops nobody.
					switch culprit := importFailureCulprit(origin.ID(), res.err); {
					case culprit == origin.ID():
						d.dropSessionOrigin(origin, p2p.DiscUselessPeer)
						return false, errors.Join(ErrSyncOriginRejected, res.err)
					case !culprit.IsZero():
						d.dropPeer(culprit, p2p.DiscUselessPeer)
						return false, errors.Join(ErrSyncPeerRejected, res.err)
					default:
						return false, res.err
					}
				}
			default:
				return false, nil
			}
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return ErrSyncCancelled
		}

		// 0. Drain any completed async Stage-2/3/4 import results first.
		rewound, impErr := drainImportResults()
		if impErr != nil {
			return impErr
		}
		if rewound {
			continue
		}

		// 1. Check current frontier against session targetHeight.
		if d.cfg.CurrentHead != nil {
			_, curH = d.cfg.CurrentHead()
		}
		if curH >= targetH && inFlightChunks == 0 {
			d.mu.Lock()
			d.everSynced = true
			d.mu.Unlock()
			return nil
		}

		// 2. Check stall timeout (36s), origin disconnect, and request TTLs.
		now = d.clock.Now()
		d.mu.Lock()
		if d.originRejected {
			d.mu.Unlock()
			return ErrSyncOriginRejected
		}
		if d.originNotReady {
			d.relayMissedLocked(origin.ID(), target.relayed, now, now.Sub(d.sessionStarted))
			d.mu.Unlock()
			return nil
		}
		if d.originDisconnected && inFlightChunks == 0 && len(d.blockOrder) == 0 {
			d.mu.Unlock()
			return ErrSyncStalled
		}
		importDeferred := now.Before(deferredUntil)
		if inFlightChunks > 0 || importDeferred {
			// Local Stage-2/3/4 import is actively processing downloaded chunks,
			// or is waiting out a local deferred-import cooldown: pause the peer
			// stall clock so local work never triggers ErrSyncStalled or
			// penalizes an honest origin peer. The cooldown pause is bounded:
			// handleImportDeferred grants one RetryAfter per deferred momentum.
			d.sessionProgress = now
		}
		if !importDeferred && !deferredUntil.IsZero() {
			// Deferral expired: resume at the first retained momentum that is
			// still missing locally.
			deferredUntil = time.Time{}
			d.pruneCanonicalHeadLocked()
		}
		if now.Sub(d.sessionProgress) >= StallTimeout {
			// P6-11: Do not apply a 60s backoff when only 1 peer is available
			// or after recoverable partial progress on a lone peer.
			peerCount := len(d.peers)
			d.mu.Unlock()
			if peerCount > 1 || sessionImported == 0 {
				if peerCount > 1 {
					d.MarkUnproductive(origin.ID())
				}
			}
			return ErrSyncStalled
		}

		// P6-05: Detect expired header slots without overwriting live FIFO TCP slots!
		for _, slot := range d.headerQueue {
			if !slot.expired && now.Sub(slot.sentAt) >= HashTTL {
				slot.expired = true
				if slot.peerID == origin.ID() {
					d.originHeaderTimeouts++
				}
			}
		}
		// If origin failed to answer consecutive header slots or left the oldest
		// header request unanswered for >= 2*HashTTL while our window is dry, fail fast!
		// One timeout is enough when all it was asked for is a relayed momentum.
		oldestHdrStalled := len(d.headerQueue) > 0 && now.Sub(d.headerQueue[0].sentAt) >= 2*HashTTL
		relayTimedOut := targetH > d.originHeld && d.originHeaderTimeouts >= 1
		if (d.originHeaderTimeouts >= 2 || oldestHdrStalled || relayTimedOut) && len(d.blockOrder) == 0 && inFlightChunks == 0 {
			peerCount := len(d.peers)
			d.mu.Unlock()
			if peerCount > 1 {
				d.MarkUnproductive(origin.ID())
			}
			return ErrSyncStalled
		}

		// P6-04: Process BlockSoftTTL (3s) & BlockHardTTL (9s) per unique in-flight request!
		for pid, reqs := range d.peerBlockReqs {
			kept := reqs[:0]
			for _, req := range reqs {
				age := now.Sub(req.sentAt)
				if age >= BlockHardTTL {
					for _, h := range req.hashes {
						d.releasePendingLocked(h, req)
					}
					if rec, ok := d.peers[pid]; ok {
						rec.consecutiveTimeouts++
						rec.maxInflight = 1
						// P6-11: Only apply 1m backoff when multiple peers exist and peer
						// hasn't delivered blocks recently.
						if len(d.peers) > 1 && now.Sub(rec.lastDeliveredAt) >= BlockHardTTL {
							rec.unproductiveUntil = now.Add(UnproductivePeerBackoff)
						}
					}
					continue
				}
				if age >= BlockSoftTTL && !req.softRe {
					req.softRe = true
					// Re-enable ALL still-missing hashes in req for hedged dispatch to another peer!
					for _, h := range req.hashes {
						if _, cached := d.blockCache[h]; !cached {
							d.softRetryExclude[h] = req.peerID
						}
					}
				}
				kept = append(kept, req)
			}
			if len(kept) == 0 {
				delete(d.peerBlockReqs, pid)
			} else {
				d.peerBlockReqs[pid] = kept
			}
		}

		// 3. Pipeline bounded header requests strictly FIFO (P6-02, P6-05):
		//    - While !originVerified: at most 1 slot (512 hashes) so bad origins don't race ahead.
		//    - Once verified: up to HeaderWindowPipelines (4) x 512, capped at HeaderLookaheadCap (8,192).
		type hdrDispatch struct {
			peer  SyncPeer
			fromH uint64
			count uint64
		}
		var hdrJobs []hdrDispatch
		maxHdrSlots := HeaderWindowPipelines
		maxLookahead := HeaderLookaheadCap
		if !d.originVerified {
			maxHdrSlots = 1
			maxLookahead = MaxHashFetch
		}
		inflightHdrHashes := 0
		hasExpiredHdr := false
		for _, slot := range d.headerQueue {
			inflightHdrHashes += int(slot.count)
			if slot.expired {
				hasExpiredHdr = true
			}
		}
		for !d.originDisconnected &&
			!hasExpiredHdr &&
			len(d.headerQueue) < maxHdrSlots &&
			d.nextHeaderH <= targetH &&
			len(d.blockOrder)+inflightHdrHashes < maxLookahead &&
			len(d.blockOrder)+inflightHdrHashes < MaxQueuedHashes {
			fromH := d.nextHeaderH
			count := uint64(MaxHashFetch)
			if remain := targetH - fromH + 1; remain < count {
				count = remain
			}
			d.headerQueue = append(d.headerQueue, &headerSlot{
				fromHeight: fromH,
				count:      count,
				peerID:     origin.ID(),
				sentAt:     now,
			})
			d.nextHeaderH += count
			inflightHdrHashes += int(count)
			hdrJobs = append(hdrJobs, hdrDispatch{peer: origin, fromH: fromH, count: count})
		}

		// 4. Promote originVerified once blockOrder[0] is delivered by origin.
		if !d.originVerified && len(d.blockOrder) > 0 {
			h0 := d.blockOrder[0].hash
			if cb, ok := d.blockCache[h0]; ok && cb.origin == origin.ID() {
				d.originVerified = true
			}
		}

		// 5. Capacity-reserved, height-ordered block dispatch with HoL priority (P6-01..P6-04).
		blkJobs := d.scheduleBlockFetchesLocked(origin, now)

		// 6. Extract contiguous ready blocks in strict height order (up to MaxBlockProcess = 256)
		//    and hand off to async Stage-2 -> Stage-3/4 importer (P6-08).
		//    Held back while an import deferral is pending (retained blocks stay
		//    cached and are never re-fetched).
		var (
			ready        []readyBlock
			moreExpected bool
		)
		canSubmit := imp != nil && !importDeferred && len(imp.readyCh) < cap(imp.readyCh) && (d.originVerified || inFlightChunks == 0)
		if canSubmit {
			ready = d.takeReadyPrefixLocked(MaxBlockProcess - stage.len())
			moreExpected = len(d.blockOrder) > 0 || len(d.headerQueue) > 0 || d.nextHeaderH <= targetH
		}
		d.mu.Unlock()

		// Issue network requests strictly outside mu (Unlock-Before-Callback Law).
		for _, job := range hdrJobs {
			if err := job.peer.RequestHashesFromNumber(job.fromH, job.count); err != nil {
				d.mu.Lock()
				for i, slot := range d.headerQueue {
					if slot.peerID == job.peer.ID() && slot.fromHeight == job.fromH {
						d.headerQueue = slices.Delete(d.headerQueue, i, i+1)
						break
					}
				}
				if job.fromH < d.nextHeaderH {
					d.nextHeaderH = job.fromH
				}
				peerCount := len(d.peers)
				d.mu.Unlock()
				if peerCount > 1 {
					d.MarkUnproductive(job.peer.ID())
				}
				return err
			}
		}
		d.mu.Lock()
		rejectedAfterHdr := d.originRejected
		d.mu.Unlock()
		if rejectedAfterHdr {
			return ErrSyncOriginRejected
		}
		for _, job := range blkJobs {
			if err := job.peer.RequestBlocks(job.hashes); err != nil {
				d.mu.Lock()
				if reqs := d.peerBlockReqs[job.peer.ID()]; len(reqs) > 0 {
					for i := len(reqs) - 1; i >= 0; i-- {
						if len(reqs[i].hashes) == len(job.hashes) && len(job.hashes) > 0 && reqs[i].hashes[0] == job.hashes[0] {
							req := reqs[i]
							reqs = slices.Delete(reqs, i, i+1)
							if len(reqs) == 0 {
								delete(d.peerBlockReqs, job.peer.ID())
							} else {
								d.peerBlockReqs[job.peer.ID()] = reqs
							}
							for _, h := range req.hashes {
								if d.pendingBlocks[h] == req {
									delete(d.pendingBlocks, h)
								}
							}
							break
						}
					}
				}
				peerCount := len(d.peers)
				d.mu.Unlock()
				if peerCount > 1 {
					d.MarkUnproductive(job.peer.ID())
				}
			}
		}

		// LUP-185: a ready prefix that ends at or below the local frontier can
		// only be the start of a side-chain reorg, which ReorgManager accepts
		// only once its tail is above the frontier. Stage it, so the block cache
		// drains and stays within its cap while the rest of the candidate
		// downloads, and submit it together with the blocks that surpass the
		// frontier. If the session has nothing more to fetch, or the candidate
		// outgrows any allowed rollback, submit what there is and let
		// ReorgManager decide.
		var batch []readyBlock
		switch {
		case !canSubmit:
		case len(ready) > 0 && ready[len(ready)-1].height <= curH &&
			stage.len()+len(ready) <= maxStagedReorgBlocks && moreExpected:
			for _, rb := range ready {
				if err := stage.add(rb); err != nil {
					return fmt.Errorf("protocol: stage reorg candidate: %w", err)
				}
			}
			// The cache just drained: dispatch the rest of the candidate now.
			continue
		case stage.len() > 0 && (len(ready) > 0 || !moreExpected):
			staged, err := stage.take()
			d.closeStage(stage)
			if err != nil {
				return fmt.Errorf("protocol: load staged reorg candidate: %w", err)
			}
			batch = append(staged, ready...)
		default:
			batch = ready
		}

		// Hand off ready chunk asynchronously to Stage 2 -> Stage 3/4 (P6-08)!
		if len(batch) > 0 && imp != nil {
			// Each momentum keeps the peer that delivered it, staged or not, so
			// a rejection is held against that peer (LUP-184).
			chunk := asyncReadyChunk{
				batch:  make([]*nom.DetailedMomentum, len(batch)),
				hashes: make([]types.Hash, len(batch)),
				attr:   BatchAttribution{Session: origin.ID(), Deliverers: make([]p2p.NodeID, len(batch))},
			}
			for i, rb := range batch {
				chunk.batch[i] = rb.dm
				chunk.hashes[i] = rb.hash
				chunk.attr.Deliverers[i] = rb.deliverer
			}
			d.mu.Lock()
			d.activeImportChunks++
			d.mu.Unlock()
			select {
			case imp.readyCh <- chunk:
				inFlightChunks++
				submitted = append(submitted, submittedChunk{hashes: chunk.hashes, blocks: batch})
				// Immediately loop back so Stage-1 keeps fetching while Stage-2/3/4 run!
				continue
			case <-ctx.Done():
				d.mu.Lock()
				if d.activeImportChunks > 0 {
					d.activeImportChunks--
				}
				d.mu.Unlock()
				return ErrSyncCancelled
			}
		}

		select {
		case <-ctx.Done():
			return ErrSyncCancelled
		case <-d.deliverNotify:
		case <-ticker.C:
		}
	}
}

// importFailureCulprit returns the peer a failed sync import belongs to, or
// the zero NodeID when it belongs to nobody (LUP-184):
//   - a *SideChainRejected names it (BatchAttribution.culprit);
//   - ErrBatchMisplaced / ErrBatchInconclusive are decided by the session's
//     hash list over momentums verified at delivery: the session origin;
//   - ErrBatchAlreadyCanonical is nobody's fault (settleImport);
//   - any other error (local store or I/O failure, ErrVerifierInternal,
//     Stage-2 internals) says nothing about any peer: nobody is dropped,
//     whoever delivered the chunk.
func importFailureCulprit(sessionOrigin p2p.NodeID, err error) p2p.NodeID {
	if rej, ok := IsSideChainRejected(err); ok && !rej.OriginPeer.IsZero() {
		return rej.OriginPeer
	}
	if errors.Is(err, ErrBatchAlreadyCanonical) {
		return p2p.NodeID{}
	}
	if errors.Is(err, ErrBatchMisplaced) || errors.Is(err, ErrBatchInconclusive) {
		return sessionOrigin
	}
	return p2p.NodeID{}
}

func (d *Downloader) syncLoop(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-d.deliverNotify:
		case <-ticker.C:
		}

		peer, targetH, ok := d.SelectSyncPeer()
		if !ok {
			continue
		}
		if err := d.SynchroniseWith(ctx, peer); err != nil &&
			!errors.Is(err, ErrSyncCancelled) &&
			!errors.Is(err, context.Canceled) &&
			d.cfg.Logger != nil {
			d.cfg.Logger.Warn("sync session ended with error",
				"peer", peer.ID().ShortHex(),
				"targetHeight", targetH,
				"err", err.Error(),
			)
		}
	}
}
