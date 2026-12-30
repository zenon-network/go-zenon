package protocol

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Fetcher admission & announcement bounds (spec/08 §2.1).
const (
	FetcherQueueCap            = 1024
	FetcherMaxChildrenPerPeer  = 1
	FetcherMaxRelayedPerPeer   = 16 // unsolicited momentums queued per peer; p2p.DefaultMaxPeers of them cannot fill the queue
	FetcherMaxAnnouncesPerPeer = 256
	// FetcherAnnounceFetchTimeout bounds both halves of one GetBlocksMsg the
	// Fetcher sends for announced hashes: the transport must accept the request
	// within it of the hashes being assigned to the peer, and the peer must
	// answer within it of the transport accepting the request.
	FetcherAnnounceFetchTimeout = 5 * time.Second
	// FetcherMaxAnnouncersPerHash caps the distinct peers remembered for one
	// announced hash: the first announcer plus up to 4 alternates. They are
	// asked one at a time in announcement order, and a peer that was replaced
	// never re-joins (LUP-186).
	FetcherMaxAnnouncersPerHash = 5
	// FetcherMaxRequestBatch caps the hashes in one GetBlocksMsg the Fetcher
	// sends. It equals MaxBlocksResponse, so the 128-block reply cap of an
	// honest peer never cuts a fetcher request short.
	FetcherMaxRequestBatch = MaxBlocksResponse
	// FetcherMaxPartialResends caps the follow-up requests one announcer is
	// sent for one hash. A follow-up is sent only when the announcer answered
	// part of the request carrying the hash but stopped before reaching it, as
	// a reply hitting the 2 MiB SoftResponseLimit does. Once the cap is used
	// up, the next such reply hands the hash to the next announcer.
	FetcherMaxPartialResends = 8
	// FetcherMaxConcurrentSends caps the sender goroutines that write the
	// Fetcher's GetBlocksMsg requests while it runs. A peer is written to by
	// one sender at a time, so a slow peer holds up at most one of them.
	FetcherMaxConcurrentSends = 4
	// fetcherImportBatch is the number of queued momentums the Fetcher loop
	// imports between two checks for expired fetches.
	fetcherImportBatch = 16
)

// Fetcher sentinel errors.
var (
	ErrFetcherQueueFull      = errors.New("protocol: fetcher queue full")
	ErrFetcherNotSynced      = errors.New("protocol: momentum rejected while syncing (not direct child of head)")
	ErrFetcherChildCapPerPr  = errors.New("protocol: peer exceeded 1 child momentum per parent head limit")
	ErrFetcherRelayCapPerPr  = errors.New("protocol: peer exceeded its limit of queued unsolicited momentums")
	ErrFetcherDuplicateBlock = errors.New("protocol: momentum already queued in fetcher")
)

type fetchedBlock struct {
	origin p2p.NodeID
	dm     *nom.DetailedMomentum
	// requested reports that dm answers a request the Fetcher made to origin.
	// Otherwise origin only passed dm on (NewBlockMsg).
	requested bool
}

// queuedMomentum describes an entry of Fetcher.queuedByHash.
type queuedMomentum struct {
	height    uint64
	requested bool // see fetchedBlock.requested
}

type peerHeadKey struct {
	peer   p2p.NodeID
	parent types.Hash
}

// fetchState is where the request for a tracked hash stands.
type fetchState uint8

const (
	// fetchQueued: the request to the current announcer waits for a sender.
	fetchQueued fetchState = iota
	// fetchSending: a sender is writing the request.
	fetchSending
	// fetchInFlight: the transport accepted the request; the reply is due.
	fetchInFlight
	// fetchHeld: nobody was asked yet, because an unsolicited copy is queued or
	// being imported. finishImport schedules the request if that import fails.
	fetchHeld
)

func (s fetchState) String() string {
	switch s {
	case fetchQueued:
		return "queued"
	case fetchSending:
		return "sending"
	case fetchHeld:
		return "held"
	default:
		return "in-flight"
	}
}

// fetchRequest is one GetBlocksMsg the transport accepted, hashes in request
// order. It lets a reply that answers part of it be told apart from one that
// answers none of it.
type fetchRequest struct {
	peer   p2p.NodeID
	hashes []types.Hash
}

// announceEntry tracks one announced hash while it is fetched (LUP-186).
//
// peers lists every distinct peer that announced the hash, in announcement
// order, capped at FetcherMaxAnnouncersPerHash. peers[:next] have been asked,
// and peers[next-1] is the current announcer, whose request is queued, being
// written or in flight. peers[next:] are alternates waiting their turn. The
// current announcer and the alternates each hold one unit of their
// FetcherMaxAnnouncesPerPeer allowance. Peers that were already replaced hold
// none, and stay listed only so they cannot re-join. While the entry is
// fetchHeld, peers[0] is the current announcer but was not asked yet.
//
// id never repeats across entries, and attempt grows every time a request for
// the hash is scheduled. A sender carries both, so the outcome of a write that
// was overtaken by a delivery, an expiry, a failover or a newer request for the
// same hash is recognised as stale and ignored.
type announceEntry struct {
	id      uint64
	attempt uint32
	peers   []p2p.NodeID
	next    int
	state   fetchState
	// since is when the request was scheduled (fetchQueued, fetchSending) or
	// when the transport accepted it (fetchInFlight). Unused while fetchHeld.
	since time.Time
	// resends counts the follow-up requests sent to the current announcer.
	resends int
	// req and reqIdx locate the hash in its in-flight request.
	req    *fetchRequest
	reqIdx int
}

// current returns the peer whose request for the hash is held, queued or in
// flight.
func (e *announceEntry) current() p2p.NodeID { return e.peers[e.next-1] }

// hasAlternate reports whether a peer that has not been asked yet remains.
func (e *announceEntry) hasAlternate() bool { return e.next < len(e.peers) }

func (e *announceEntry) has(peer p2p.NodeID) bool {
	return slices.Contains(e.peers, peer)
}

// asked reports whether the Fetcher made a fetch for the hash from peer: peer
// is the current announcer or one that was replaced. An alternate still
// waiting its turn was not asked (LUP-184), nor was anyone while the request is
// held.
func (e *announceEntry) asked(peer p2p.NodeID) bool {
	return e.state != fetchHeld && slices.Contains(e.peers[:e.next], peer)
}

// expired reports whether the current announcer used up its time. A held
// request has no time limit: it ends with the import it waits for.
func (e *announceEntry) expired(now time.Time) bool {
	return e.state != fetchHeld && now.Sub(e.since) >= FetcherAnnounceFetchTimeout
}

// removeAlternate drops peer from the alternates still waiting to be asked.
func (e *announceEntry) removeAlternate(peer p2p.NodeID) bool {
	for i := e.next; i < len(e.peers); i++ {
		if e.peers[i] == peer {
			e.peers = slices.Delete(e.peers, i, i+1)
			return true
		}
	}
	return false
}

// sendItem is one hash waiting to be requested, with the generation token of
// the entry it was scheduled for.
type sendItem struct {
	hash    types.Hash
	id      uint64
	attempt uint32
}

func (it sendItem) matches(ent *announceEntry) bool {
	return ent != nil && ent.id == it.id && ent.attempt == it.attempt
}

// peerSends is one peer's queue of hashes waiting to be requested. Its live
// items are at most the hashes the peer is the current announcer of, which
// its FetcherMaxAnnouncesPerPeer allowance bounds. Stale items are skipped
// when taken and compacted away before the queue can grow past twice that.
type peerSends struct {
	items []sendItem
	// claimed is set while a sender writes to the peer.
	claimed bool
	// listed is set while the peer waits in Fetcher.sendOrder.
	listed bool
}

// FetcherConfig configures a tip momentum Fetcher.
type FetcherConfig struct {
	// IsSynced reports whether the node is currently SyncDone.
	IsSynced func() bool
	// CurrentHead returns the current canonical frontier (Hash, Height).
	CurrentHead func() (types.Hash, uint64)
	// HasMomentum reports whether hash is already canonical locally.
	HasMomentum func(h types.Hash) bool
	// RequestBlocks asks peerID for the announced momentum hashes via
	// GetBlocksMsg, at most FetcherMaxRequestBatch at a time. While the
	// Fetcher runs it is called from the Fetcher's sender goroutines; before
	// the first Start it is called inline. It is never called between Stop
	// returning and the next Start.
	RequestBlocks func(peerID p2p.NodeID, hashes []types.Hash) error
	// ImportBlock imports an admitted tip momentum (typically ReorgManager.ApplyBatch).
	// origin is the peer a rejection is held against: the peer that served dm on
	// request, or the zero NodeID when dm arrived unsolicited, because its
	// deliverer only relayed it.
	ImportBlock func(ctx context.Context, origin p2p.NodeID, dm *nom.DetailedMomentum) error
	// DropPeer disconnects a peer that served an invalid momentum on request.
	DropPeer func(peerID p2p.NodeID, reason p2p.DiscReason)
	// OnRelayFailed is called when an unsolicited momentum did not import, for
	// whatever reason. relay is the peer that passed it on; it is not at fault
	// (optional).
	OnRelayFailed func(relay p2p.NodeID, m *nom.Momentum, err error)
	// OnImported is called outside locks when a tip momentum imports cleanly.
	OnImported func(dm *nom.DetailedMomentum)
	// OnFatalError is invoked when canonical state becomes uncertain or an unknown active spork halts tip import.
	OnFatalError func(error)
	Clock        common.Clock
}

// Fetcher handles gossiped NewBlockMsg (0x17) admission and NewBlockHashesMsg
// (0x11) announcement fetching (spec/08 §2.1):
//   - NewBlockMsg is admitted ONLY when SyncDone OR direct child of current head.
//   - At most 1 child momentum per (peer, parentHash) is queued at a time.
//   - Total queued momentums are strictly capped at 1,024.
//   - An announced hash is requested from one announcer at a time. When that
//     announcer cannot be written to, does not answer in time or disconnects,
//     the next of up to FetcherMaxAnnouncersPerHash announcers is asked
//     (LUP-186). Each announcer gets FetcherAnnounceFetchTimeout for the
//     transport to accept the request and FetcherAnnounceFetchTimeout to
//     answer it, plus at most FetcherMaxPartialResends follow-up requests,
//     each sent only after it answered part of the previous one.
//   - A hash announced while an unsolicited copy of its momentum is queued or
//     being imported is requested only if that import fails. go-zenon v0.0.10
//     and this node send legacy peers both messages, so asking at once would
//     download most momentums twice.
//   - Replies are routed through Filter once the Downloader took the
//     momentums of its sync session, so every other momentum the Fetcher
//     requested reaches it individually, whatever the size of the reply.
//   - All background goroutines are owned by a common.TaskGroup: the import
//     loop and FetcherMaxConcurrentSends request senders.
type Fetcher struct {
	cfg   FetcherConfig
	clock common.Clock

	mu     sync.Mutex
	queued []fetchedBlock
	// queuedByHash holds each queued momentum, and the one being imported.
	queuedByHash   map[types.Hash]queuedMomentum
	peerHeadCounts map[peerHeadKey]int
	relayedByPr    map[p2p.NodeID]int // queued unsolicited momentums per peer
	announces      map[types.Hash]*announceEntry
	// announcesByPr counts, per peer, the tracked hashes for which the peer
	// is the current or an alternate announcer.
	announcesByPr map[p2p.NodeID]int
	nextEntryID   uint64
	// oldestSince is at or before the since of every tracked entry that is not
	// held, and zero when there was none at the last sweep. Entries only ever
	// move to a later since, so an early value at worst causes one extra sweep,
	// which recomputes it.
	oldestSince time.Time
	// sends holds the requests waiting to be written, per peer. sendOrder
	// lists, oldest first, the peers with waiting requests that no sender
	// has claimed.
	sends     map[p2p.NodeID]*peerSends
	sendOrder []p2p.NodeID
	// started is set while the Fetcher runs. stopped is set by Stop before the
	// TaskGroup is cancelled and cleared by Start: while it is set Notify
	// records nothing and no request is written.
	started bool
	stopped bool
	// sendWG counts the RequestBlocks calls in progress; Stop waits for it.
	sendWG sync.WaitGroup

	notify   chan struct{}
	sendWake chan struct{}

	tgMu sync.Mutex
	tg   *common.TaskGroup
}

// NewFetcher constructs a Fetcher.
func NewFetcher(cfg FetcherConfig) *Fetcher {
	clk := cfg.Clock
	if clk == nil {
		clk = common.RealClock{}
	}
	return &Fetcher{
		cfg:            cfg,
		clock:          clk,
		queuedByHash:   make(map[types.Hash]queuedMomentum, 64),
		relayedByPr:    make(map[p2p.NodeID]int, 64),
		peerHeadCounts: make(map[peerHeadKey]int, 64),
		announces:      make(map[types.Hash]*announceEntry, 128),
		announcesByPr:  make(map[p2p.NodeID]int, 32),
		sends:          make(map[p2p.NodeID]*peerSends, 16),
		notify:         make(chan struct{}, 1),
		sendWake:       make(chan struct{}, 1),
	}
}

// Start launches the Fetcher's import loop and request senders under a
// common.TaskGroup. A Fetcher that was stopped may be started again: requests
// that were waiting when it stopped are written then.
func (f *Fetcher) Start(ctx context.Context) {
	f.tgMu.Lock()
	defer f.tgMu.Unlock()
	if f.tg != nil {
		return
	}
	f.mu.Lock()
	f.stopped = false
	f.started = true
	// Requests scheduled while the Fetcher was stopped were queued but not
	// listed for a sender. List their peers now, oldest request first.
	var waiting []p2p.NodeID
	for peer, ps := range f.sends {
		if len(ps.items) > 0 && !ps.listed && !ps.claimed {
			waiting = append(waiting, peer)
		}
	}
	slices.SortFunc(waiting, func(a, b p2p.NodeID) int {
		return cmp.Compare(f.sends[a].items[0].id, f.sends[b].items[0].id)
	})
	for _, peer := range waiting {
		f.relistLocked(peer, f.sends[peer])
	}
	f.mu.Unlock()

	tg := common.NewTaskGroup(ctx)
	tg.Go(f.loop)
	for range FetcherMaxConcurrentSends {
		tg.Go(f.sender)
	}
	f.tg = tg
	f.wakeSenders()
}

// Stop cancels and joins the Fetcher's goroutines. It first marks the Fetcher
// stopped, so no request is written and Notify records nothing from then on,
// whether by a sender, a departing peer's UnregisterPeer or any other caller.
// When Stop returns no RequestBlocks call is in progress, and none is made
// until Start is called again. Idempotent.
func (f *Fetcher) Stop() {
	// tgMu is held throughout, so a concurrent Start cannot spawn senders
	// while this Stop still waits for the previous ones.
	f.tgMu.Lock()
	defer f.tgMu.Unlock()

	f.mu.Lock()
	f.stopped = true
	f.started = false
	f.mu.Unlock()

	tg := f.tg
	f.tg = nil
	if tg != nil {
		tg.Stop()
	}
	f.sendWG.Wait()
}

func (f *Fetcher) signal() {
	select {
	case f.notify <- struct{}{}:
	default:
	}
}

func (f *Fetcher) wakeSenders() {
	select {
	case f.sendWake <- struct{}{}:
	default:
	}
}

// Enqueue admits a gossiped NewBlockMsg (0x17) DetailedMomentum if and only if:
//  1. The node is SyncDone OR dm is a direct child of the current canonical head,
//  2. The peer has not exceeded 1 child per parent head,
//  3. Total queued momentums < FetcherQueueCap (1,024),
//  4. Hash is not already queued or canonical.
func (f *Fetcher) Enqueue(origin p2p.NodeID, dm *nom.DetailedMomentum) (bool, error) {
	return f.enqueue(origin, dm, false)
}

// EnqueueRequested admits a momentum that Filter returned as requested by the
// Fetcher. On top of the rules of Enqueue, it is admitted while the node is not
// SyncDone when it is the direct child of a momentum queued in the Fetcher, so
// a reply carrying several consecutive momentums on top of the current head is
// imported whole. Feed requested momentums in the order Filter returns them.
func (f *Fetcher) EnqueueRequested(origin p2p.NodeID, dm *nom.DetailedMomentum) (bool, error) {
	return f.enqueue(origin, dm, true)
}

func (f *Fetcher) enqueue(origin p2p.NodeID, dm *nom.DetailedMomentum, requested bool) (bool, error) {
	if dm == nil || dm.Momentum == nil {
		return false, ErrNilBlock
	}
	m := dm.Momentum
	if f.cfg.HasMomentum != nil && f.cfg.HasMomentum(m.Hash) {
		f.mu.Lock()
		if ent, ok := f.announces[m.Hash]; ok {
			f.forgetLocked(m.Hash, ent)
		}
		f.mu.Unlock()
		return false, nil
	}

	// The queued parent is looked for before the head is read: a parent that
	// leaves the queue has been imported by the time the head is read.
	queuedChild := false
	if requested {
		f.mu.Lock()
		parent, ok := f.queuedByHash[m.PreviousHash]
		queuedChild = ok && m.Height == parent.height+1
		f.mu.Unlock()
	}
	if !queuedChild {
		synced := f.cfg.IsSynced != nil && f.cfg.IsSynced()
		isDirectChild := false
		if f.cfg.CurrentHead != nil {
			headHash, headHeight := f.cfg.CurrentHead()
			if m.Height == headHeight+1 && m.PreviousHash == headHash {
				isDirectChild = true
			}
		}
		if !synced && !isDirectChild {
			return false, ErrFetcherNotSynced
		}
	}

	f.mu.Lock()
	// A requested momentum is queued behind an unsolicited one of the same hash,
	// which may be an altered copy of it.
	if q, dup := f.queuedByHash[m.Hash]; dup && (q.requested || !requested) {
		f.mu.Unlock()
		return false, ErrFetcherDuplicateBlock
	}
	if len(f.queued) >= FetcherQueueCap {
		f.mu.Unlock()
		return false, ErrFetcherQueueFull
	}
	key := peerHeadKey{peer: origin, parent: m.PreviousHash}
	if f.peerHeadCounts[key] >= FetcherMaxChildrenPerPeer {
		f.mu.Unlock()
		return false, ErrFetcherChildCapPerPr
	}
	if !requested {
		if f.relayedByPr[origin] >= FetcherMaxRelayedPerPeer {
			f.mu.Unlock()
			return false, ErrFetcherRelayCapPerPr
		}
		f.relayedByPr[origin]++
	}

	f.queued = append(f.queued, fetchedBlock{origin: origin, dm: dm, requested: requested})
	f.queuedByHash[m.Hash] = queuedMomentum{height: m.Height, requested: requested}
	f.peerHeadCounts[key]++
	// An unsolicited momentum may be an altered copy of the announced one, so
	// the fetch goes on until the momentum has been imported.
	if ent, ok := f.announces[m.Hash]; ok && requested {
		f.forgetLocked(m.Hash, ent)
	}
	f.mu.Unlock()

	f.signal()
	return true, nil
}

// Notify handles a NewBlockHashesMsg (0x11) announcement from peerID, fetching
// unknown hashes via RequestBlocks subject to per-peer announcement caps.
//
// A hash that is already being fetched from another peer is not requested
// again. peerID is remembered as an alternate instead (at most
// FetcherMaxAnnouncersPerHash peers per hash), and is asked if the earlier
// announcers fail to deliver (LUP-186). Being the current announcer or an
// alternate of a hash each costs one unit of the peer's
// FetcherMaxAnnouncesPerPeer allowance.
//
// Work per call is bounded: only the first MaxHashFetch hashes (the most one
// NewBlockHashesMsg may carry) are inspected, and each at most once.
// Canonical-store lookups (HasMomentum) are the expensive step, so they run
// last, at most one per free unit of the peer's allowance and round, and never
// under f.mu (LUP-187). The hashes are walked in order, in rounds:
//  1. Under f.mu, sweep expired requests if the peer is at its allowance and
//     stop if it still is. Otherwise take the next hashes, skipping zero and
//     repeated ones, ones with a requested copy queued, and tracked ones the
//     peer is already listed for or that have FetcherMaxAnnouncersPerHash
//     announcers, until there is one candidate per free unit. A hash with an
//     unsolicited copy queued or being imported is no candidate but recorded at
//     once, with its request held if it is new; finishImport looks it up.
//  2. Without f.mu, look every candidate up. A canonical one costs the peer
//     nothing.
//  3. Under f.mu again, stop tracking the canonical candidates and re-check
//     the others against state that changed while unlocked. A candidate that
//     was requested and queued meanwhile is skipped; one that another peer
//     announced meanwhile is joined as an alternate; the rest are tracked and
//     their request to peerID is scheduled, or held if an unsolicited copy was
//     queued meanwhile.
//
// The next round carries on with the hashes not yet inspected: the peer may
// have units left (candidates were canonical or queued meanwhile), or get some
// back from requests that expired.
//
// Notify returns the number of hashes newly scheduled for request from peerID.
// Held requests are not counted. Before Start the requests are written before
// Notify returns, and hashes whose write failed are not counted. While the
// Fetcher is stopped Notify records nothing; a Stop that lands mid-call undoes
// what the call recorded.
func (f *Fetcher) Notify(peerID p2p.NodeID, hashes []types.Hash) int {
	if len(hashes) > MaxHashFetch {
		hashes = hashes[:MaxHashFetch]
	}
	if len(hashes) == 0 {
		return 0
	}

	var (
		created    []sendItem // entries this call created
		joined     []sendItem // entries this call added peerID to as an alternate
		candidates []types.Hash
		known      []bool
		seen       map[types.Hash]struct{}
		next       int  // index of the first hash not yet inspected
		kick       bool // an expired request was handed to its next announcer
	)
	record := func(h types.Hash, now time.Time) {
		if it, isNew := f.announceLocked(peerID, h, now); isNew {
			created = append(created, it)
		} else {
			joined = append(joined, it)
		}
	}
	for next < len(hashes) {
		// Phase 1: cheap in-memory filtering under f.mu.
		now := f.clock.Now()
		f.mu.Lock()
		if f.stopped {
			f.undoNotifyLocked(peerID, created, joined, now)
			f.mu.Unlock()
			return 0
		}
		if f.releaseExpiredLocked(peerID, now) {
			kick = true
		}
		room := FetcherMaxAnnouncesPerPeer - f.announcesByPr[peerID]
		if room <= 0 {
			f.mu.Unlock()
			break
		}
		candidates = candidates[:0]
		for len(candidates) < room && next < len(hashes) {
			h := hashes[next]
			next++
			if h == types.ZeroHash {
				continue
			}
			ok, expired := f.announceableLocked(peerID, h, now)
			kick = kick || expired
			if !ok {
				continue
			}
			if len(hashes) > 1 {
				if seen == nil {
					seen = make(map[types.Hash]struct{}, min(len(hashes), room))
				}
				if _, dup := seen[h]; dup {
					continue
				}
				seen[h] = struct{}{}
			}
			if _, queued := f.queuedByHash[h]; queued {
				// Record it now: the import could be over by the end of a
				// lookup that did not find the momentum yet. finishImport
				// makes the lookup instead.
				record(h, now)
				room--
				continue
			}
			candidates = append(candidates, h)
		}
		f.mu.Unlock()
		if len(candidates) == 0 {
			continue
		}

		// Phase 2: canonical-store lookups without f.mu.
		known = known[:0]
		if f.cfg.HasMomentum != nil {
			for _, h := range candidates {
				known = append(known, f.cfg.HasMomentum(h))
			}
		}

		// Phase 3: record the announcements, re-checking state changed while unlocked.
		now = f.clock.Now()
		f.mu.Lock()
		if f.stopped {
			f.undoNotifyLocked(peerID, created, joined, now)
			f.mu.Unlock()
			return 0
		}
		for i, h := range candidates {
			if len(known) > 0 && known[i] {
				// Canonical: nothing is charged, and a fetch still running
				// for it has nothing left to deliver.
				if ent, tracked := f.announces[h]; tracked {
					f.forgetLocked(h, ent)
				}
				continue
			}
			ok, expired := f.announceableLocked(peerID, h, now)
			kick = kick || expired
			if !ok {
				continue
			}
			if f.announcesByPr[peerID] >= FetcherMaxAnnouncesPerPeer {
				if f.releaseExpiredLocked(peerID, now) {
					kick = true
				}
				if f.announcesByPr[peerID] >= FetcherMaxAnnouncesPerPeer {
					break
				}
				// The sweep may have moved h on to peerID or dropped it.
				if ok, _ = f.announceableLocked(peerID, h, now); !ok {
					continue
				}
			}
			record(h, now)
		}
		f.mu.Unlock()
	}
	if len(created) == 0 && !kick {
		return 0
	}

	f.kickSends()

	n := 0
	f.mu.Lock()
	for _, it := range created {
		if ent := f.announces[it.hash]; ent != nil && ent.id == it.id && ent.state != fetchHeld && ent.current() == peerID {
			n++
		}
	}
	f.mu.Unlock()
	return n
}

// announceLocked makes peerID an announcer of h, which announceableLocked just
// accepted: an alternate if h is tracked, or else the first one. The request to
// the first one is scheduled, or held while a copy of the momentum, which can
// only be an unsolicited one, is queued or being imported. It returns the entry
// and whether it is new. f.mu must be held.
func (f *Fetcher) announceLocked(peerID p2p.NodeID, h types.Hash, now time.Time) (it sendItem, isNew bool) {
	f.announcesByPr[peerID]++
	if ent, tracked := f.announces[h]; tracked {
		ent.peers = append(ent.peers, peerID)
		return sendItem{hash: h, id: ent.id}, false
	}
	f.nextEntryID++
	ent := &announceEntry{id: f.nextEntryID, peers: []p2p.NodeID{peerID}, next: 1}
	f.announces[h] = ent
	if _, queued := f.queuedByHash[h]; queued {
		ent.state = fetchHeld
	} else {
		f.scheduleLocked(h, ent, now)
	}
	return sendItem{hash: h, id: ent.id}, true
}

// announceableLocked reports whether peerID announcing h may record anything:
// h is not queued for import from a peer that was asked for it, and it is either
// untracked or tracked with room for peerID as a further announcer. A tracked request past
// FetcherAnnounceFetchTimeout that the ticker has not swept yet is handed to
// its next announcer first (expired is then true and the caller must get the
// sends written), or forgotten when it has none, so it can neither keep the
// hash from a later announcer nor hold a stale announcer's place.
// f.mu must be held.
func (f *Fetcher) announceableLocked(peerID p2p.NodeID, h types.Hash, now time.Time) (ok, expired bool) {
	if f.queuedByHash[h].requested {
		return false, false
	}
	ent, tracked := f.announces[h]
	if !tracked {
		return true, false
	}
	if ent.expired(now) {
		if !f.advanceLocked(h, ent, now) {
			return true, false
		}
		expired = true
	}
	return !ent.has(peerID) && len(ent.peers) < FetcherMaxAnnouncersPerHash, expired
}

// releaseExpiredLocked sweeps expired requests when peerID is at
// FetcherMaxAnnouncesPerPeer and the oldest tracked request has passed
// FetcherAnnounceFetchTimeout, so a capped peer is judged on live entries
// only, as upstream's releaseExpired does. The ticker sweeps once a second, so
// without this a peer whose requests had all just expired would still be
// refused. The sweep runs only when something may actually have expired, so
// refused announcements from a capped peer cannot make every call walk the
// table. It reports whether a request was handed to another announcer.
// f.mu must be held.
func (f *Fetcher) releaseExpiredLocked(peerID p2p.NodeID, now time.Time) bool {
	if f.announcesByPr[peerID] < FetcherMaxAnnouncesPerPeer ||
		f.oldestSince.IsZero() ||
		now.Sub(f.oldestSince) < FetcherAnnounceFetchTimeout {
		return false
	}
	return f.sweepExpiredLocked(now)
}

// sweepExpiredLocked hands every request past FetcherAnnounceFetchTimeout to
// its next announcer, in announcement order, forgetting the hashes that have
// none left, and recomputes oldestSince. Unlike pruneExpiredAnnounces it makes
// no canonical-store lookup, so it may run under f.mu: a hash imported
// meanwhile is asked from its next announcer once more and dropped on
// delivery or at the next expiry. It reports whether a request was handed on.
// f.mu must be held.
func (f *Fetcher) sweepExpiredLocked(now time.Time) bool {
	var (
		expired []types.Hash
		oldest  time.Time
	)
	for h, ent := range f.announces {
		if ent.expired(now) {
			expired = append(expired, h)
		} else if ent.state != fetchHeld && (oldest.IsZero() || ent.since.Before(oldest)) {
			oldest = ent.since
		}
	}
	f.sortByEntryLocked(expired)
	advanced := false
	for _, h := range expired {
		if f.advanceLocked(h, f.announces[h], now) {
			advanced = true
		}
	}
	if advanced && (oldest.IsZero() || now.Before(oldest)) {
		oldest = now
	}
	f.oldestSince = oldest
	return advanced
}

// undoNotifyLocked takes back what a Notify call that was overtaken by Stop
// recorded for peerID. An entry that still waits for peerID, as the entries the
// call created do, is handed to the next announcer or forgotten; peerID is
// removed from the others. An entry that was dropped and recorded again has
// another id and is left alone. f.mu must be held.
func (f *Fetcher) undoNotifyLocked(peerID p2p.NodeID, created, joined []sendItem, now time.Time) {
	for _, it := range slices.Concat(joined, created) {
		ent := f.announces[it.hash]
		if ent == nil || ent.id != it.id {
			continue
		}
		if ent.removeAlternate(peerID) {
			f.releaseLocked(peerID)
		} else if ent.current() == peerID {
			f.advanceLocked(it.hash, ent, now)
		}
	}
}

// Filter splits a BlocksMsg reply that arrived from origin. Momentums that
// answer a fetch the Fetcher made from origin for an announcement are returned
// in requested, one per hash, in ascending height order, to be handed to
// EnqueueRequested one by one. All others are returned in rest, in reply
// order.
//
// Unlike the upstream fetcher's Filter, a tracked hash is matched to the peer
// as well: a momentum the Fetcher is fetching, delivered by a peer it did not
// ask for it, lands in rest and its fetch goes on. Nothing in rest was asked
// of origin by the Fetcher: it is a stale sync reply or a block origin pushed
// unsolicited, and must not reach import attributed to origin (spec/08 §2.1,
// LUP-184).
//
// claimed holds the hashes of the reply that the Downloader's sync session
// keeps (Downloader.DeliverBlocksClaimed). The session imports those itself,
// so they are returned in neither requested nor rest, and a claimed hash the
// Fetcher was fetching stops being tracked. The Downloader must be offered a
// reply before Filter is: a reply the Fetcher took first would leave the
// session's request for the same momentums unanswered (LUP-186).
//
// A reply that answers part of a fetcher request to origin but stops before
// its last hashes, as one capped by MaxBlocksResponse or the 2 MiB
// SoftResponseLimit does, has the hashes after the last one answered asked
// from origin again (at most FetcherMaxPartialResends times per hash) rather
// than counted against origin. Hashes the reply skipped before that point
// stay in flight until they time out.
func (f *Fetcher) Filter(origin p2p.NodeID, blocks []*nom.DetailedMomentum, claimed map[types.Hash]struct{}) (requested, rest []*nom.DetailedMomentum) {
	if len(blocks) == 0 {
		return nil, blocks
	}
	now := f.clock.Now()
	scheduled := false

	f.mu.Lock()
	if len(f.announces) == 0 && len(claimed) == 0 {
		f.mu.Unlock()
		return nil, blocks
	}
	var (
		got      map[types.Hash]struct{}
		answered []*fetchRequest
		lastIdx  map[*fetchRequest]int
	)
	for _, dm := range blocks {
		if dm == nil || dm.Momentum == nil {
			rest = append(rest, dm)
			continue
		}
		h := dm.Momentum.Hash
		_, taken := claimed[h]
		ent, ok := f.announces[h]
		// A claimed hash stops being tracked whoever delivered it. An
		// unclaimed one is the Fetcher's only when origin was asked for it.
		if !ok || (!taken && !ent.asked(origin)) {
			if !taken {
				rest = append(rest, dm)
			}
			continue
		}
		if got == nil {
			got = make(map[types.Hash]struct{}, len(blocks))
			lastIdx = make(map[*fetchRequest]int)
		}
		if _, dup := got[h]; dup {
			continue
		}
		got[h] = struct{}{}
		if ent.state == fetchInFlight && ent.req != nil && ent.req.peer == origin {
			if last, seen := lastIdx[ent.req]; !seen {
				answered = append(answered, ent.req)
				lastIdx[ent.req] = ent.reqIdx
			} else if ent.reqIdx > last {
				lastIdx[ent.req] = ent.reqIdx
			}
		}
		if taken {
			f.forgetLocked(h, ent)
			continue
		}
		requested = append(requested, dm)
	}
	for _, req := range answered {
		for _, h := range req.hashes[lastIdx[req]+1:] {
			ent := f.announces[h]
			if ent == nil || ent.req != req || ent.state != fetchInFlight {
				continue
			}
			if _, ok := got[h]; ok {
				continue
			}
			if ent.resends < FetcherMaxPartialResends {
				ent.resends++
				f.scheduleLocked(h, ent, now)
			} else {
				f.advanceLocked(h, ent, now)
			}
			scheduled = true
		}
	}
	f.mu.Unlock()

	if scheduled {
		f.kickSends()
	}
	slices.SortStableFunc(requested, func(a, b *nom.DetailedMomentum) int {
		return cmp.Compare(a.Momentum.Height, b.Momentum.Height)
	})
	return requested, rest
}

// UnregisterPeer releases everything peerID holds in the announcement tracker.
// Hashes whose request was queued or in flight to peerID are asked from their
// next alternate announcer at once, without waiting for
// FetcherAnnounceFetchTimeout (LUP-186). Call it when the peer disconnects.
// While the Fetcher is stopped it only updates state: nothing is written.
func (f *Fetcher) UnregisterPeer(peerID p2p.NodeID) {
	now := f.clock.Now()

	f.mu.Lock()
	if f.announcesByPr[peerID] > 0 {
		var asked []types.Hash
		for h, ent := range f.announces {
			if ent.current() == peerID {
				asked = append(asked, h)
				continue
			}
			if ent.removeAlternate(peerID) {
				f.releaseLocked(peerID)
			}
		}
		f.sortByEntryLocked(asked)
		for _, h := range asked {
			f.advanceLocked(h, f.announces[h], now)
		}
	}
	delete(f.announcesByPr, peerID)
	if ps := f.sends[peerID]; ps != nil {
		ps.items = nil
		f.relistLocked(peerID, ps)
	}
	f.mu.Unlock()

	f.kickSends()
}

// QueuedLen returns the number of momentums currently queued for import.
func (f *Fetcher) QueuedLen() int {
	f.mu.Lock()
	n := len(f.queued)
	f.mu.Unlock()
	return n
}

// popNext takes the oldest queued momentum. It stays in queuedByHash until
// finishImport, so it is neither queued again nor lost as a parent while it
// imports.
func (f *Fetcher) popNext() (fetchedBlock, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queued) == 0 {
		return fetchedBlock{}, false
	}
	item := f.queued[0]
	f.queued[0] = fetchedBlock{}
	f.queued = f.queued[1:]
	if len(f.queued) == 0 {
		f.queued = nil
	}
	key := peerHeadKey{peer: item.origin, parent: item.dm.Momentum.PreviousHash}
	if f.peerHeadCounts[key] <= 1 {
		delete(f.peerHeadCounts, key)
	} else {
		f.peerHeadCounts[key]--
	}
	if !item.requested {
		if n := f.relayedByPr[item.origin]; n <= 1 {
			delete(f.relayedByPr, item.origin)
		} else {
			f.relayedByPr[item.origin] = n - 1
		}
	}
	return item, true
}

// finishImport takes item out of queuedByHash. If the momentum is canonical now
// it stops tracking its hash, and otherwise gets a request sent that was held
// back for the import.
func (f *Fetcher) finishImport(item fetchedBlock) {
	h := item.dm.Momentum.Hash
	known := f.cfg.HasMomentum != nil && f.cfg.HasMomentum(h)
	f.mu.Lock()
	if f.queuedByHash[h].requested == item.requested { // else a requested copy is still queued
		delete(f.queuedByHash, h)
	}
	ent := f.announces[h]
	held := ent != nil && ent.state == fetchHeld
	switch {
	case ent != nil && known:
		f.forgetLocked(h, ent)
	case held:
		f.scheduleLocked(h, ent, f.clock.Now())
	}
	f.mu.Unlock()
	if held && !known {
		f.kickSends()
	}
}

// pruneExpiredAnnounces gives up on requests whose transport did not accept
// them, or whose peer did not answer, within FetcherAnnounceFetchTimeout. Each
// such hash is asked from its next alternate announcer, and forgotten when
// none remains or it became canonical by other means (LUP-186).
func (f *Fetcher) pruneExpiredAnnounces() {
	now := f.clock.Now()
	var retry []sendItem

	f.mu.Lock()
	var oldest time.Time
	for h, ent := range f.announces {
		if ent.state == fetchHeld {
			continue
		}
		expired := ent.expired(now)
		if expired && !ent.hasAlternate() {
			f.forgetLocked(h, ent)
			continue
		}
		if oldest.IsZero() || ent.since.Before(oldest) {
			oldest = ent.since
		}
		if expired {
			retry = append(retry, sendItem{hash: h, id: ent.id, attempt: ent.attempt})
		}
	}
	f.oldestSince = oldest
	f.mu.Unlock()
	if len(retry) == 0 {
		return
	}
	slices.SortFunc(retry, func(a, b sendItem) int { return cmp.Compare(a.id, b.id) })

	// Skip hashes imported meanwhile (e.g. by the downloader). The store
	// lookups run outside f.mu so they do not serialise Enqueue or Notify.
	known := make([]bool, len(retry))
	if f.cfg.HasMomentum != nil {
		for i, it := range retry {
			known[i] = f.cfg.HasMomentum(it.hash)
		}
	}

	f.mu.Lock()
	for i, it := range retry {
		ent := f.announces[it.hash]
		if !it.matches(ent) {
			// Delivered, failed over or re-requested meanwhile.
			continue
		}
		if known[i] {
			f.forgetLocked(it.hash, ent)
			continue
		}
		f.advanceLocked(it.hash, ent, now)
	}
	f.mu.Unlock()

	f.kickSends()
}

// releaseLocked returns one unit of peer's announcement allowance.
func (f *Fetcher) releaseLocked(peer p2p.NodeID) {
	if n := f.announcesByPr[peer]; n <= 1 {
		delete(f.announcesByPr, peer)
	} else {
		f.announcesByPr[peer] = n - 1
	}
}

// forgetLocked stops tracking h and releases the current and alternate
// announcers' allowances. Requests still queued for h become stale.
func (f *Fetcher) forgetLocked(h types.Hash, ent *announceEntry) {
	for _, p := range ent.peers[ent.next-1:] {
		f.releaseLocked(p)
	}
	delete(f.announces, h)
}

// advanceLocked gives up on the current announcer of h and schedules a request
// to the next alternate, or leaves the request to it held. It forgets h and
// returns false when no alternate remains.
func (f *Fetcher) advanceLocked(h types.Hash, ent *announceEntry, now time.Time) bool {
	if !ent.hasAlternate() {
		f.forgetLocked(h, ent)
		return false
	}
	f.releaseLocked(ent.current())
	if ent.state == fetchHeld {
		ent.peers = slices.Delete(ent.peers, ent.next-1, ent.next) // was not asked
		return true
	}
	ent.next++
	ent.resends = 0
	f.scheduleLocked(h, ent, now)
	return true
}

// scheduleLocked starts a new attempt at fetching h from its current
// announcer and queues the request for a sender. Any earlier request for h
// becomes stale. While the Fetcher is stopped the request only waits in the
// peer's queue; Start lists it for a sender.
func (f *Fetcher) scheduleLocked(h types.Hash, ent *announceEntry, now time.Time) {
	ent.attempt++
	ent.state = fetchQueued
	ent.since = now
	ent.req = nil
	if f.oldestSince.IsZero() || now.Before(f.oldestSince) {
		f.oldestSince = now
	}
	peer := ent.current()
	ps := f.sends[peer]
	if ps == nil {
		ps = &peerSends{}
		f.sends[peer] = ps
	}
	if len(ps.items) >= 2*FetcherMaxAnnouncesPerPeer {
		ps.items = slices.DeleteFunc(ps.items, func(it sendItem) bool {
			ent := f.announces[it.hash]
			return !it.matches(ent) || ent.state != fetchQueued
		})
	}
	ps.items = append(ps.items, sendItem{hash: h, id: ent.id, attempt: ent.attempt})
	f.relistLocked(peer, ps)
}

// relistLocked puts peer back in sendOrder when it has waiting requests and no
// sender, and drops its queue once it is empty and unused. While the Fetcher
// is stopped the peer is not listed; Start does that.
func (f *Fetcher) relistLocked(peer p2p.NodeID, ps *peerSends) {
	if ps.claimed || ps.listed {
		return
	}
	if len(ps.items) == 0 {
		delete(f.sends, peer)
		return
	}
	if f.stopped {
		return
	}
	ps.listed = true
	f.sendOrder = append(f.sendOrder, peer)
}

// sortByEntryLocked orders tracked hashes by entry id, which is announcement
// order, so requests are written in a deterministic order.
func (f *Fetcher) sortByEntryLocked(hs []types.Hash) {
	slices.SortFunc(hs, func(a, b types.Hash) int {
		return cmp.Compare(f.announces[a].id, f.announces[b].id)
	})
}

// takeSendLocked claims the oldest listed peer and up to
// FetcherMaxRequestBatch of its waiting hashes that are still current, marking
// them fetchSending. Stale items are dropped on the way. It returns false when
// nothing is left to send or the Fetcher is stopped.
func (f *Fetcher) takeSendLocked() (p2p.NodeID, []sendItem, bool) {
	for !f.stopped && len(f.sendOrder) > 0 {
		peer := f.sendOrder[0]
		f.sendOrder = f.sendOrder[1:]
		if len(f.sendOrder) == 0 {
			f.sendOrder = nil
		}
		ps := f.sends[peer]
		if ps == nil {
			continue
		}
		ps.listed = false
		var batch []sendItem
		i := 0
		for ; i < len(ps.items) && len(batch) < FetcherMaxRequestBatch; i++ {
			it := ps.items[i]
			ent := f.announces[it.hash]
			if !it.matches(ent) || ent.state != fetchQueued || ent.current() != peer {
				continue
			}
			ent.state = fetchSending
			batch = append(batch, it)
		}
		ps.items = ps.items[i:]
		if len(ps.items) == 0 {
			ps.items = nil
		}
		if len(batch) == 0 {
			f.relistLocked(peer, ps)
			continue
		}
		ps.claimed = true
		f.sendWG.Add(1)
		return peer, batch, true
	}
	return p2p.NodeID{}, nil, false
}

// finishSendLocked applies the outcome of writing batch to peer. Items whose
// entry moved on while the request was written are stale and left alone, so a
// late error can never cancel a newer request for the same hash. On success
// the response timer starts now, when the transport accepted the request. On
// failure each hash is asked from its next announcer.
func (f *Fetcher) finishSendLocked(peer p2p.NodeID, batch []sendItem, hashes []types.Hash, err error, now time.Time) {
	var req *fetchRequest
	if err == nil {
		req = &fetchRequest{peer: peer, hashes: hashes}
	}
	for i, it := range batch {
		ent := f.announces[it.hash]
		if !it.matches(ent) || ent.state != fetchSending {
			continue
		}
		if err != nil {
			f.advanceLocked(it.hash, ent, now)
			continue
		}
		ent.state = fetchInFlight
		ent.since = now
		ent.req = req
		ent.reqIdx = i
	}
	if ps := f.sends[peer]; ps != nil {
		ps.claimed = false
		f.relistLocked(peer, ps)
	}
}

// kickSends gets waiting requests written: by the senders while the Fetcher
// runs, inline before its first Start, and not at all while it is stopped.
func (f *Fetcher) kickSends() {
	f.mu.Lock()
	started, stopped, pending := f.started, f.stopped, len(f.sendOrder) > 0
	f.mu.Unlock()
	switch {
	case stopped || !pending:
	case started:
		f.wakeSenders()
	default:
		f.drainSends(context.Background())
	}
}

// drainSends writes waiting requests until none is left that it may take, ctx
// is cancelled or the Fetcher is stopped.
func (f *Fetcher) drainSends(ctx context.Context) {
	for ctx.Err() == nil {
		f.mu.Lock()
		peer, batch, ok := f.takeSendLocked()
		more := len(f.sendOrder) > 0
		f.mu.Unlock()
		if !ok {
			return
		}
		if more {
			// Let another sender write to the next peer meanwhile.
			f.wakeSenders()
		}

		hashes := make([]types.Hash, len(batch))
		for i, it := range batch {
			hashes[i] = it.hash
		}
		var err error
		if f.cfg.RequestBlocks != nil {
			err = f.cfg.RequestBlocks(peer, hashes)
		}
		now := f.clock.Now()

		f.mu.Lock()
		f.finishSendLocked(peer, batch, hashes, err, now)
		f.mu.Unlock()
		f.sendWG.Done()
	}
}

// sender is one of the FetcherMaxConcurrentSends goroutines writing requests.
func (f *Fetcher) sender(ctx context.Context) {
	for {
		f.drainSends(ctx)
		select {
		case <-ctx.Done():
			return
		case <-f.sendWake:
		}
	}
}

// importOne imports one queued momentum. A rejection is held against the peer
// that served it on request. It is held against nobody when the momentum came
// unsolicited: go-zenon up to v0.0.10 forwards a momentum before validating it,
// so the deliverer is usually an honest relay and never provably the author.
// go-zenon's fetcher has no rejection hook for the same reason.
func (f *Fetcher) importOne(ctx context.Context, item fetchedBlock) {
	defer f.finishImport(item)
	if item.requested && f.cfg.HasMomentum != nil && f.cfg.HasMomentum(item.dm.Momentum.Hash) {
		return // imported while it was queued, usually from the unsolicited copy before it
	}
	if f.cfg.ImportBlock != nil {
		var culprit p2p.NodeID
		if item.requested {
			culprit = item.origin
		}
		err := f.cfg.ImportBlock(ctx, culprit, item.dm)
		if err != nil {
			if errors.Is(err, chain.ErrCanonicalStateUncertain) || errors.Is(err, chain.ErrUnknownActiveSpork) {
				if f.cfg.OnFatalError != nil {
					f.cfg.OnFatalError(err)
				}
				return
			}
			if !item.requested {
				if f.cfg.OnRelayFailed != nil {
					f.cfg.OnRelayFailed(item.origin, item.dm.Momentum, err)
				}
				return
			}
			if rej, ok := IsSideChainRejected(err); ok && f.cfg.DropPeer != nil {
				f.cfg.DropPeer(rej.OriginPeer, p2p.DiscUselessPeer)
			}
			return
		}
	}
	f.mu.Lock()
	if ent, ok := f.announces[item.dm.Momentum.Hash]; ok {
		f.forgetLocked(item.dm.Momentum.Hash, ent)
	}
	f.mu.Unlock()
	if f.cfg.OnImported != nil {
		f.cfg.OnImported(item.dm)
	}
}

// loop imports queued momentums and expires announcement fetches. It imports
// at most fetcherImportBatch momentums between two expiry checks, so a long
// import queue delays a failover by one batch at most.
func (f *Fetcher) loop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		for range fetcherImportBatch {
			if ctx.Err() != nil {
				return
			}
			item, ok := f.popNext()
			if !ok {
				break
			}
			f.importOne(ctx, item)
		}

		if f.QueuedLen() > 0 {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				f.pruneExpiredAnnounces()
			default:
			}
			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-f.notify:
		case <-ticker.C:
			f.pruneExpiredAnnounces()
		}
	}
}
