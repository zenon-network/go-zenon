package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"maps"
	"math/rand"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Tests for LUP-187 (#50): Fetcher.Notify must apply the per-peer cap and the
// in-memory duplicate filters before any HasMomentum (canonical-store) lookup,
// must never hold f.mu while it performs one, and must inspect at most
// MaxHashFetch hashes per call. Hashes queued by another caller while f.mu
// is released must not cost the peer a free slot, expired announces must not
// cause false rejections, and a failed request's rollback must never remove a
// newer entry.
//
// The tests run against the LUP-186 (#49) announcer model: a hash another peer
// already announced is not skipped but joined as an alternate announcer, which
// costs one unit of the peer's allowance and one store lookup, exactly like a
// new hash; and an expired request is handed to its next announcer rather
// than dropped.

func notifyTestHash(n uint64) types.Hash {
	var h types.Hash
	h[0] = 0x5e
	binary.BigEndian.PutUint64(h[24:32], n)
	return h
}

func notifyTestPeer(n uint64) p2p.NodeID {
	var id p2p.NodeID
	id[0] = 0x9a
	binary.BigEndian.PutUint64(id[56:64], n)
	return id
}

func notifyTestHashes(from, count uint64) []types.Hash {
	out := make([]types.Hash, count)
	for i := range out {
		out[i] = notifyTestHash(from + uint64(i))
	}
	return out
}

// notifyHarness wires a Fetcher to a counting HasMomentum stub. The stub also
// records every lookup made while f.mu was held. The tests call Notify from a
// single goroutine and must not Start the fetcher loop, so a failed TryLock can
// only mean Notify itself holds f.mu across the lookup.
type notifyHarness struct {
	f *Fetcher

	canonical map[types.Hash]bool
	clockNs   atomic.Int64

	lookups       atomic.Int64
	lockedLookups atomic.Int64
	onLookup      func(types.Hash)

	reqMu       sync.Mutex
	requested   [][]types.Hash
	requestedTo []p2p.NodeID
	reqErr      error
	// onRequest, when set, runs first in RequestBlocks; a non-nil error is
	// returned without recording the request.
	onRequest func(p2p.NodeID, []types.Hash) error
}

func newNotifyHarness(t *testing.T) *notifyHarness {
	t.Helper()
	h := &notifyHarness{canonical: make(map[types.Hash]bool)}
	h.clockNs.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	h.f = NewFetcher(FetcherConfig{
		Clock:       notifyTestClock{h},
		IsSynced:    func() bool { return true },
		CurrentHead: func() (types.Hash, uint64) { return notifyTestHash(0), 0 },
		HasMomentum: func(hash types.Hash) bool {
			h.lookups.Add(1)
			if h.f.mu.TryLock() {
				h.f.mu.Unlock()
			} else {
				h.lockedLookups.Add(1)
			}
			if h.onLookup != nil {
				h.onLookup(hash)
			}
			return h.canonical[hash]
		},
		RequestBlocks: func(peer p2p.NodeID, hs []types.Hash) error {
			if h.onRequest != nil {
				if err := h.onRequest(peer, hs); err != nil {
					return err
				}
			}
			h.reqMu.Lock()
			defer h.reqMu.Unlock()
			if h.reqErr != nil {
				return h.reqErr
			}
			h.requested = append(h.requested, slices.Clone(hs))
			h.requestedTo = append(h.requestedTo, peer)
			return nil
		},
	})
	t.Cleanup(func() {
		if n := h.lockedLookups.Load(); n != 0 {
			t.Errorf("HasMomentum ran %d times while f.mu was held", n)
		}
	})
	return h
}

type notifyTestClock struct{ h *notifyHarness }

func (c notifyTestClock) Now() time.Time { return time.Unix(0, c.h.clockNs.Load()).UTC() }

func (h *notifyHarness) advance(d time.Duration) { h.clockNs.Add(int64(d)) }

func (h *notifyHarness) resetLookups() { h.lookups.Store(0) }

func (h *notifyHarness) lastRequest() []types.Hash {
	h.reqMu.Lock()
	defer h.reqMu.Unlock()
	if len(h.requested) == 0 {
		return nil
	}
	return h.requested[len(h.requested)-1]
}

func (h *notifyHarness) requestCalls() int {
	h.reqMu.Lock()
	defer h.reqMu.Unlock()
	return len(h.requested)
}

// requestedSince returns the hashes of every request made after the first
// calls ones, in order. A Notify that schedules more than
// FetcherMaxRequestBatch hashes is written as several requests.
func (h *notifyHarness) requestedSince(calls int) []types.Hash {
	h.reqMu.Lock()
	defer h.reqMu.Unlock()
	var out []types.Hash
	for _, req := range h.requested[calls:] {
		out = append(out, req...)
	}
	return out
}

// requestedFrom returns the hashes requested from peer after the first calls
// requests, in order.
func (h *notifyHarness) requestedFrom(peer p2p.NodeID, calls int) []types.Hash {
	h.reqMu.Lock()
	defer h.reqMu.Unlock()
	var out []types.Hash
	for i := calls; i < len(h.requested); i++ {
		if h.requestedTo[i] == peer {
			out = append(out, h.requested[i]...)
		}
	}
	return out
}

// expectAnnouncers requires hash to be asked from current, with alternates
// waiting behind it in that order.
func (h *notifyHarness) expectAnnouncers(t *testing.T, hash types.Hash, current p2p.NodeID, alternates ...p2p.NodeID) {
	t.Helper()
	cur, alts, ok := h.f.AnnouncersForTest(hash)
	if !ok {
		t.Fatalf("hash %x is not tracked", hash[24:])
	}
	if cur != current || !slices.Equal(alts, alternates) {
		t.Fatalf("hash %x announcers = (%x, alternates %x), want (%x, alternates %x)",
			hash[24:], cur[56:], alts, current[56:], alternates)
	}
}

func (h *notifyHarness) tracked(hash types.Hash) bool {
	_, _, ok := h.f.AnnouncersForTest(hash)
	return ok
}

func (h *notifyHarness) announcedBy(peer p2p.NodeID) int {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	return h.f.announcesByPr[peer]
}

func (h *notifyHarness) totalAnnounced() int {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	return len(h.f.announces)
}

// fillPeer brings peer to exactly FetcherMaxAnnouncesPerPeer tracked announces.
func (h *notifyHarness) fillPeer(t *testing.T, peer p2p.NodeID, from uint64) {
	t.Helper()
	if n := h.f.Notify(peer, notifyTestHashes(from, FetcherMaxAnnouncesPerPeer)); n != FetcherMaxAnnouncesPerPeer {
		t.Fatalf("fill Notify recorded %d, want %d", n, FetcherMaxAnnouncesPerPeer)
	}
	if got := h.announcedBy(peer); got != FetcherMaxAnnouncesPerPeer {
		t.Fatalf("peer holds %d announces after fill, want %d", got, FetcherMaxAnnouncesPerPeer)
	}
}

// (a) A peer at its cap must not reach the canonical store at all.
func TestFetcherNotifyAtCapPerformsNoStoreLookups(t *testing.T) {
	h := newNotifyHarness(t)
	peer := notifyTestPeer(1)
	h.fillPeer(t, peer, 1_000)
	callsBefore := h.requestCalls()

	t.Run("unknown hashes", func(t *testing.T) {
		h.resetLookups()
		if n := h.f.Notify(peer, notifyTestHashes(10_000, MaxHashFetch)); n != 0 {
			t.Fatalf("Notify at cap recorded %d, want 0", n)
		}
		if got := h.lookups.Load(); got != 0 {
			t.Fatalf("Notify at cap made %d HasMomentum lookups for a %d-hash announcement, want 0", got, MaxHashFetch)
		}
	})

	t.Run("canonical hashes", func(t *testing.T) {
		known := notifyTestHashes(20_000, MaxHashFetch)
		for _, k := range known {
			h.canonical[k] = true
		}
		h.resetLookups()
		if n := h.f.Notify(peer, known); n != 0 {
			t.Fatalf("Notify at cap recorded %d, want 0", n)
		}
		if got := h.lookups.Load(); got != 0 {
			t.Fatalf("Notify at cap made %d HasMomentum lookups for %d canonical hashes, want 0", got, MaxHashFetch)
		}
	})

	if got := h.announcedBy(peer); got != FetcherMaxAnnouncesPerPeer {
		t.Fatalf("peer announces changed to %d, want %d", got, FetcherMaxAnnouncesPerPeer)
	}
	if got := h.requestCalls(); got != callsBefore {
		t.Fatalf("RequestBlocks called %d more times for an at-cap peer", got-callsBefore)
	}

	// Another peer is unaffected by the first peer's cap.
	other := notifyTestPeer(2)
	h.resetLookups()
	if n := h.f.Notify(other, notifyTestHashes(30_000, 3)); n != 3 {
		t.Fatalf("other peer recorded %d, want 3", n)
	}
	if got := h.lookups.Load(); got != 3 {
		t.Fatalf("other peer made %d lookups, want 3", got)
	}
}

// (a') Lookups stop once the peer's remaining slots are filled.
func TestFetcherNotifyLookupsBoundedByRemainingSlots(t *testing.T) {
	h := newNotifyHarness(t)
	peer := notifyTestPeer(1)
	if n := h.f.Notify(peer, notifyTestHashes(1_000, FetcherMaxAnnouncesPerPeer-1)); n != FetcherMaxAnnouncesPerPeer-1 {
		t.Fatalf("setup recorded %d, want %d", n, FetcherMaxAnnouncesPerPeer-1)
	}

	h.resetLookups()
	batch := notifyTestHashes(10_000, MaxHashFetch)
	if n := h.f.Notify(peer, batch); n != 1 {
		t.Fatalf("Notify with one free slot recorded %d, want 1", n)
	}
	if got := h.lookups.Load(); got != 1 {
		t.Fatalf("Notify with one free slot made %d lookups, want 1", got)
	}
	if got := h.lastRequest(); !slices.Equal(got, batch[:1]) {
		t.Fatalf("requested %v, want the first announced hash", got)
	}
	if got := h.announcedBy(peer); got != FetcherMaxAnnouncesPerPeer {
		t.Fatalf("peer holds %d announces, want %d", got, FetcherMaxAnnouncesPerPeer)
	}
}

// (b) Hashes the fetcher has queued, tracks with the peer already listed, or
// tracks with a full announcer list never reach the store. Joining a hash
// another peer announced costs one lookup and one unit, like a new hash.
func TestFetcherNotifyTrackedHashesPerformNoStoreLookups(t *testing.T) {
	h := newNotifyHarness(t)
	announcer := notifyTestPeer(1)
	repeater := notifyTestPeer(2)

	tracked := notifyTestHashes(1_000, 100)
	if n := h.f.Notify(announcer, tracked); n != len(tracked) {
		t.Fatalf("setup Notify recorded %d, want %d", n, len(tracked))
	}

	queued := make([]types.Hash, 0, 4)
	for i := uint64(0); i < 4; i++ {
		qh := notifyTestHash(2_000 + i)
		dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{
			Height:       5,
			PreviousHash: notifyTestHash(3_000 + i),
			Hash:         qh,
		}}
		if ok, err := h.f.EnqueueRequested(announcer, dm); !ok || err != nil {
			t.Fatalf("setup Enqueue: (%v, %v)", ok, err)
		}
		queued = append(queued, qh)
	}
	if got := h.f.QueuedLen(); got != len(queued) {
		t.Fatalf("QueuedLen = %d, want %d", got, len(queued))
	}
	callsBefore := h.requestCalls()

	expectNoLookups := func(t *testing.T, peer p2p.NodeID, hashes []types.Hash) {
		t.Helper()
		h.resetLookups()
		if n := h.f.Notify(peer, hashes); n != 0 {
			t.Fatalf("Notify recorded %d, want 0", n)
		}
		if got := h.lookups.Load(); got != 0 {
			t.Fatalf("Notify made %d HasMomentum lookups, want 0", got)
		}
	}
	cases := []struct {
		name   string
		hashes []types.Hash
	}{
		{"already announced", tracked},
		{"already queued", queued},
		{"zero hashes", []types.Hash{types.ZeroHash, types.ZeroHash}},
		{"mixed tracked, queued and zero", append(append(slices.Clone(tracked[:50]), queued...), types.ZeroHash)},
	}
	for _, tc := range cases {
		t.Run("announcer/"+tc.name, func(t *testing.T) {
			expectNoLookups(t, announcer, tc.hashes)
		})
	}
	for _, tc := range cases[1:3] {
		t.Run("repeater/"+tc.name, func(t *testing.T) {
			expectNoLookups(t, repeater, tc.hashes)
		})
	}

	// A second peer announcing the tracked hashes joins each as an alternate:
	// one lookup and one unit per hash, and no request.
	h.resetLookups()
	if n := h.f.Notify(repeater, tracked); n != 0 {
		t.Fatalf("Notify of hashes in flight to another peer recorded %d, want 0", n)
	}
	if got := h.lookups.Load(); got != int64(len(tracked)) {
		t.Fatalf("joining %d tracked hashes made %d lookups, want %d", len(tracked), got, len(tracked))
	}
	if got := h.announcedBy(repeater); got != len(tracked) {
		t.Fatalf("repeater holds %d announces, want %d", got, len(tracked))
	}
	h.expectAnnouncers(t, tracked[0], announcer, repeater)

	// Once listed, the repeater costs nothing either.
	for _, tc := range cases {
		t.Run("listed repeater/"+tc.name, func(t *testing.T) {
			expectNoLookups(t, repeater, tc.hashes)
		})
	}

	// A hash with a full announcer list is skipped without a lookup.
	full := notifyTestHash(4_000)
	for i := uint64(0); i < FetcherMaxAnnouncersPerHash; i++ {
		h.f.Notify(notifyTestPeer(100+i), []types.Hash{full})
	}
	t.Run("full announcer list", func(t *testing.T) {
		expectNoLookups(t, repeater, []types.Hash{full})
	})
	if got := h.announcedBy(repeater); got != len(tracked) {
		t.Fatalf("repeater holds %d announces after the skipped hashes, want %d", got, len(tracked))
	}
	if got := h.requestedFrom(repeater, callsBefore); len(got) != 0 {
		t.Fatalf("RequestBlocks asked the repeater for %d already-tracked hashes", len(got))
	}
	if got := h.requestedFrom(announcer, callsBefore); len(got) != 0 {
		t.Fatalf("RequestBlocks asked the announcer again for %d hashes", len(got))
	}

	// A message that repeats one fresh hash costs a single lookup.
	fresh := notifyTestHash(9_999)
	repeated := []types.Hash{fresh, tracked[0], fresh, queued[0], fresh}
	h.resetLookups()
	if n := h.f.Notify(repeater, repeated); n != 1 {
		t.Fatalf("Notify recorded %d, want 1", n)
	}
	if got := h.lookups.Load(); got != 1 {
		t.Fatalf("Notify made %d lookups for one distinct fresh hash, want 1", got)
	}
	if got := h.lastRequest(); !slices.Equal(got, []types.Hash{fresh}) {
		t.Fatalf("requested %v, want [fresh]", got)
	}
}

// (c) A slow canonical-store lookup must not block other fetcher operations.
func TestFetcherNotifyStoreLookupDoesNotHoldMutex(t *testing.T) {
	h := newNotifyHarness(t)
	peer := notifyTestPeer(1)
	slow := notifyTestHash(42)

	entered := make(chan struct{})
	release := make(chan struct{})
	h.onLookup = func(hash types.Hash) {
		if hash == slow {
			close(entered)
			<-release
		}
	}

	done := make(chan int, 1)
	go func() { done <- h.f.Notify(peer, []types.Hash{slow}) }()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("Notify never reached HasMomentum")
	}

	// While the lookup is blocked, every f.mu user must still make progress.
	progressed := make(chan error, 1)
	go func() {
		other := notifyTestPeer(2)
		if n := h.f.Notify(other, []types.Hash{notifyTestHash(43)}); n != 1 {
			progressed <- errors.New("concurrent Notify did not record its hash")
			return
		}
		dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{
			Height: 1, PreviousHash: notifyTestHash(0), Hash: notifyTestHash(44),
		}}
		if ok, err := h.f.EnqueueRequested(other, dm); !ok || err != nil {
			progressed <- errors.New("concurrent Enqueue was not admitted")
			return
		}
		if h.f.QueuedLen() != 1 {
			progressed <- errors.New("concurrent QueuedLen mismatch")
			return
		}
		h.f.pruneExpiredAnnounces()
		progressed <- nil
	}()

	select {
	case err := <-progressed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("fetcher operations blocked while Notify was inside HasMomentum: f.mu is held across the lookup")
	}

	close(release)
	select {
	case n := <-done:
		if n != 1 {
			t.Fatalf("blocked Notify recorded %d, want 1", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("blocked Notify did not finish after release")
	}
	if got := h.announcedBy(peer); got != 1 {
		t.Fatalf("peer holds %d announces, want 1", got)
	}
}

// (c') State that changes during the unlocked lookup is re-checked before
// recording: a hash queued meanwhile is not announced, and a hash another peer
// announced meanwhile keeps its first announcer, with this peer behind it as
// an alternate.
func TestFetcherNotifyRechecksStateAfterLookup(t *testing.T) {
	h := newNotifyHarness(t)
	peer := notifyTestPeer(1)
	rival := notifyTestPeer(2)
	queuedMeanwhile := notifyTestHash(100)
	announcedMeanwhile := notifyTestHash(101)
	fresh := notifyTestHash(102)

	// Single goroutine: the nested Enqueue/Notify re-enter this hook through
	// HasMomentum, so a plain flag (not sync.Once) guards the one-shot.
	fired := false
	h.onLookup = func(types.Hash) {
		if fired {
			return
		}
		fired = true
		dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{
			Height: 1, PreviousHash: notifyTestHash(0), Hash: queuedMeanwhile,
		}}
		if ok, err := h.f.EnqueueRequested(rival, dm); !ok || err != nil {
			t.Errorf("Enqueue during lookup: (%v, %v)", ok, err)
		}
		if n := h.f.Notify(rival, []types.Hash{announcedMeanwhile}); n != 1 {
			t.Errorf("rival Notify during lookup recorded %d, want 1", n)
		}
	}

	n := h.f.Notify(peer, []types.Hash{queuedMeanwhile, announcedMeanwhile, fresh})
	if n != 1 {
		t.Fatalf("Notify recorded %d, want 1", n)
	}
	if got := h.lastRequest(); !slices.Equal(got, []types.Hash{fresh}) {
		t.Fatalf("requested %v, want [fresh]", got)
	}
	h.expectAnnouncers(t, announcedMeanwhile, rival, peer)
	h.expectAnnouncers(t, fresh, peer)
	if h.tracked(queuedMeanwhile) {
		t.Fatal("hash queued during the lookup was still announced")
	}
	if got := h.announcedBy(peer); got != 2 {
		t.Fatalf("peer holds %d announces, want 2 (fresh, and alternate of the rival's hash)", got)
	}
	if got := h.announcedBy(rival); got != 1 {
		t.Fatalf("rival holds %d announces, want 1", got)
	}
}

// (d) Below the cap, Notify requests the same hashes, in the same order, as
// before. A hash another peer announced is joined as an alternate.
func TestFetcherNotifyBelowCapBehaviourUnchanged(t *testing.T) {
	t.Run("filters and order", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		other := notifyTestPeer(2)

		canon1, canon2 := notifyTestHash(1), notifyTestHash(2)
		h.canonical[canon1], h.canonical[canon2] = true, true
		alreadyAnnounced := notifyTestHash(3)
		if n := h.f.Notify(other, []types.Hash{alreadyAnnounced}); n != 1 {
			t.Fatalf("setup Notify recorded %d", n)
		}
		queued := notifyTestHash(4)
		dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: 1, PreviousHash: notifyTestHash(0), Hash: queued}}
		if ok, err := h.f.EnqueueRequested(other, dm); !ok || err != nil {
			t.Fatalf("setup Enqueue: (%v, %v)", ok, err)
		}
		u1, u2, u3 := notifyTestHash(11), notifyTestHash(12), notifyTestHash(13)

		h.resetLookups()
		n := h.f.Notify(peer, []types.Hash{
			types.ZeroHash, canon1, u1, u1, queued, u2, canon2, alreadyAnnounced, u3,
		})
		if n != 3 {
			t.Fatalf("Notify recorded %d, want 3", n)
		}
		if got := h.lastRequest(); !slices.Equal(got, []types.Hash{u1, u2, u3}) {
			t.Fatalf("requested %v, want [u1 u2 u3]", got)
		}
		if got := h.lookups.Load(); got != 6 {
			t.Fatalf("lookups = %d, want 6 (canon1, u1, u2, canon2, alreadyAnnounced, u3)", got)
		}
		h.expectAnnouncers(t, alreadyAnnounced, other, peer)
		if got := h.announcedBy(peer); got != 4 {
			t.Fatalf("peer holds %d announces, want 4 (u1, u2, u3, alternate of alreadyAnnounced)", got)
		}
	})

	t.Run("partial room keeps the first unknown hashes", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		const held = FetcherMaxAnnouncesPerPeer - 4
		if n := h.f.Notify(peer, notifyTestHashes(1_000, held)); n != held {
			t.Fatalf("setup recorded %d, want %d", n, held)
		}
		var batch, want []types.Hash
		for i := uint64(0); i < 10; i++ {
			c := notifyTestHash(5_000 + i)
			h.canonical[c] = true
			u := notifyTestHash(6_000 + i)
			batch = append(batch, c, u)
			if len(want) < 4 {
				want = append(want, u)
			}
		}
		if n := h.f.Notify(peer, batch); n != 4 {
			t.Fatalf("Notify recorded %d, want 4", n)
		}
		if got := h.lastRequest(); !slices.Equal(got, want) {
			t.Fatalf("requested %v, want %v", got, want)
		}
		if got := h.announcedBy(peer); got != FetcherMaxAnnouncesPerPeer {
			t.Fatalf("peer holds %d announces, want %d", got, FetcherMaxAnnouncesPerPeer)
		}
	})

	t.Run("RequestBlocks failure releases the slots", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		h.reqErr = errors.New("send failed")
		if n := h.f.Notify(peer, notifyTestHashes(1, 5)); n != 0 {
			t.Fatalf("failed Notify returned %d, want 0", n)
		}
		if got := h.announcedBy(peer); got != 0 {
			t.Fatalf("peer holds %d announces after failed request, want 0", got)
		}
		if got := h.totalAnnounced(); got != 0 {
			t.Fatalf("%d announces left after failed request, want 0", got)
		}
		h.reqErr = nil
		if n := h.f.Notify(notifyTestPeer(2), notifyTestHashes(1, 5)); n != 5 {
			t.Fatalf("retry by another peer recorded %d, want 5", n)
		}
	})

	t.Run("nil HasMomentum", func(t *testing.T) {
		var requested []types.Hash
		f := NewFetcher(FetcherConfig{
			RequestBlocks: func(_ p2p.NodeID, hs []types.Hash) error {
				requested = append(requested, hs...)
				return nil
			},
		})
		peer := notifyTestPeer(1)
		if n := f.Notify(peer, notifyTestHashes(1, FetcherMaxAnnouncesPerPeer+10)); n != FetcherMaxAnnouncesPerPeer {
			t.Fatalf("Notify recorded %d, want %d", n, FetcherMaxAnnouncesPerPeer)
		}
		if !slices.Equal(requested, notifyTestHashes(1, FetcherMaxAnnouncesPerPeer)) {
			t.Fatal("nil HasMomentum: requested hashes differ from the first cap-many announced")
		}
	})
}

// (d') Seeded differential against a model that walks a message one hash at a
// time, as the pre-LUP-187 algorithm did, with the LUP-186 announcer rules: a
// hash in flight to another peer is joined as an alternate (at most
// FetcherMaxAnnouncersPerHash announcers), which costs a unit like a new hash.
// The run also frees units the two ways production does (a hash being queued
// by Enqueue, and requests expiring) so peers cycle below and at the cap.
func TestFetcherNotifyMatchesLegacyModel(t *testing.T) {
	const (
		rounds   = 2_000
		poolSize = 4_000
		peers    = 4
	)
	rng := rand.New(rand.NewSource(187))
	h := newNotifyHarness(t)

	pool := notifyTestHashes(1, poolSize)
	for i, ph := range pool {
		if i%7 == 0 {
			h.canonical[ph] = true
		}
	}

	// announced maps a tracked hash to its announcers: the peer it is asked
	// from first, then the alternates.
	announced := map[types.Hash][]p2p.NodeID{}
	byPeer := map[p2p.NodeID]int{}
	queued := map[types.Hash]bool{}
	forget := func(x types.Hash) {
		for _, p := range announced[x] {
			byPeer[p]--
		}
		delete(announced, x)
	}
	modelNotify := func(peer p2p.NodeID, hashes []types.Hash) []types.Hash {
		var out []types.Hash
		seen := map[types.Hash]bool{}
		for _, x := range hashes {
			if x == types.ZeroHash || queued[x] {
				continue
			}
			announcers, tracked := announced[x]
			if tracked && (slices.Contains(announcers, peer) || len(announcers) >= FetcherMaxAnnouncersPerHash) {
				continue
			}
			if byPeer[peer] >= FetcherMaxAnnouncesPerPeer {
				break
			}
			if seen[x] {
				continue
			}
			seen[x] = true
			if h.canonical[x] {
				if tracked {
					forget(x)
				}
				continue
			}
			byPeer[peer]++
			announced[x] = append(announcers, peer)
			if !tracked {
				out = append(out, x)
			}
		}
		return out
	}

	var atCapRounds, enqueues, prunes, nonEmpty, joins int
	var parent uint64 = 1 << 40
	for r := 0; r < rounds; r++ {
		switch {
		case r%97 == 96:
			// Import everything queued (it becomes canonical), then expire
			// every outstanding request until each hash has run out of
			// announcers.
			for {
				item, ok := h.f.popNext()
				if !ok {
					break
				}
				x := item.dm.Momentum.Hash
				h.f.finishImport(item)
				if !queued[x] {
					t.Fatalf("round %d: popped %x, which the model never queued", r, x[:])
				}
				delete(queued, x)
				h.canonical[x] = true
			}
			if len(queued) != 0 {
				t.Fatalf("round %d: %d modelled queued hashes were not popped", r, len(queued))
			}
			for range FetcherMaxAnnouncersPerHash {
				h.advance(FetcherAnnounceFetchTimeout)
				h.f.pruneExpiredAnnounces()
			}
			if got := h.totalAnnounced(); got != 0 {
				t.Fatalf("round %d: %d announces survived %d expiries", r, got, FetcherMaxAnnouncersPerHash)
			}
			clear(announced)
			clear(byPeer)
			prunes++
			continue
		case r%5 == 4 && len(announced) > 0:
			// Queue some announced hashes, as a delivery would. Sorted so the
			// seeded run is reproducible (map order is randomised).
			keys := slices.SortedFunc(maps.Keys(announced), func(a, b types.Hash) int {
				return bytes.Compare(a[:], b[:])
			})
			for _, x := range keys {
				origin := announced[x][0]
				parent++
				dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{
					Height: 2, PreviousHash: notifyTestHash(parent), Hash: x,
				}}
				if ok, err := h.f.EnqueueRequested(origin, dm); !ok || err != nil {
					t.Fatalf("round %d: Enqueue announced hash: (%v, %v)", r, ok, err)
				}
				forget(x)
				queued[x] = true
				enqueues++
				if rng.Intn(3) == 0 {
					break
				}
			}
			continue
		}

		peer := notifyTestPeer(uint64(rng.Intn(peers)))
		if byPeer[peer] >= FetcherMaxAnnouncesPerPeer {
			atCapRounds++
		}
		n := 1 + rng.Intn(MaxHashFetch)
		if rng.Intn(4) != 0 {
			n = 1 + rng.Intn(8) // honest announcements are short
		}
		batch := make([]types.Hash, n)
		for i := range batch {
			if rng.Intn(50) == 0 {
				batch[i] = types.ZeroHash
			} else {
				batch[i] = pool[rng.Intn(poolSize)]
			}
		}

		heldBefore := byPeer[peer]
		want := modelNotify(peer, batch)
		joins += byPeer[peer] - heldBefore - len(want)
		callsBefore := h.requestCalls()
		got := h.f.Notify(peer, batch)
		if got != len(want) {
			t.Fatalf("round %d: Notify recorded %d, model %d", r, got, len(want))
		}
		if len(want) == 0 {
			if h.requestCalls() != callsBefore {
				t.Fatalf("round %d: RequestBlocks called for an empty selection", r)
			}
		} else {
			nonEmpty++
			if req := h.requestedSince(callsBefore); !slices.Equal(req, want) {
				t.Fatalf("round %d: requested %v, model %v", r, req, want)
			}
			if req := h.requestedFrom(peer, callsBefore); !slices.Equal(req, want) {
				t.Fatalf("round %d: requested %v from the announcing peer, model %v", r, req, want)
			}
		}
		for i := uint64(0); i < peers; i++ {
			p := notifyTestPeer(i)
			if got := h.announcedBy(p); got != byPeer[p] {
				t.Fatalf("round %d: peer %d announces %d, model %d", r, i, got, byPeer[p])
			}
		}
		if got := h.totalAnnounced(); got != len(announced) {
			t.Fatalf("round %d: total announces %d, model %d", r, got, len(announced))
		}
		for x, announcers := range announced {
			cur, alts, ok := h.f.AnnouncersForTest(x)
			if !ok || cur != announcers[0] || !slices.Equal(alts, announcers[1:]) {
				t.Fatalf("round %d: announcers of %x = (%x, %x, %v), model %x", r, x[24:], cur[56:], alts, ok, announcers)
			}
		}
	}
	if got := h.f.QueuedLen(); got != len(queued) {
		t.Fatalf("QueuedLen %d, model %d", got, len(queued))
	}
	// Guard against a run that never exercises the cap, alternate or unit
	// release paths.
	if atCapRounds == 0 || enqueues == 0 || prunes == 0 || nonEmpty == 0 || joins == 0 {
		t.Fatalf("weak run: atCapRounds=%d enqueues=%d prunes=%d nonEmpty=%d joins=%d", atCapRounds, enqueues, prunes, nonEmpty, joins)
	}
	t.Logf("rounds=%d nonEmpty=%d atCapRounds=%d enqueues=%d prunes=%d joins=%d", rounds, nonEmpty, atCapRounds, enqueues, prunes, joins)
}

// holdPeer gives peer exactly n tracked announces, hashes from..from+n-1.
func (h *notifyHarness) holdPeer(t *testing.T, peer p2p.NodeID, from uint64, n int) {
	t.Helper()
	if got := h.f.Notify(peer, notifyTestHashes(from, uint64(n))); got != n {
		t.Fatalf("setup Notify recorded %d, want %d", got, n)
	}
}

// (e) What another caller does to a hash while Notify is inside HasMomentum
// for it decides what the hash costs the peer. Queued for import meanwhile, it
// costs nothing and Notify goes on to the next hash in the message. Announced
// by another peer meanwhile, the peer joins it as an alternate, which uses the
// free unit like any other announcement.
func TestFetcherNotifyContinuesPastConcurrentlyClaimedHash(t *testing.T) {
	claims := []struct {
		name  string
		claim func(h *notifyHarness, rival p2p.NodeID, x types.Hash) error
		// joins: the peer ends up an alternate of x, and y is not reached.
		joins       bool
		wantLookups int64
	}{
		{"announced by another peer", func(h *notifyHarness, rival p2p.NodeID, x types.Hash) error {
			if n := h.f.Notify(rival, []types.Hash{x}); n != 1 {
				return errors.New("rival Notify did not record the claimed hash")
			}
			return nil
		}, true, 2}, // x by the peer, x by the rival
		{"queued by EnqueueRequested", func(h *notifyHarness, rival p2p.NodeID, x types.Hash) error {
			dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{
				Height: 1, PreviousHash: notifyTestHash(0), Hash: x,
			}}
			if ok, err := h.f.EnqueueRequested(rival, dm); !ok || err != nil {
				return errors.New("rival EnqueueRequested did not queue the claimed hash")
			}
			return nil
		}, false, 3}, // x and y by the peer, x by the rival's EnqueueRequested
	}
	for _, tc := range claims {
		t.Run(tc.name, func(t *testing.T) {
			h := newNotifyHarness(t)
			peer := notifyTestPeer(1)
			rival := notifyTestPeer(2)
			h.holdPeer(t, peer, 1_000, FetcherMaxAnnouncesPerPeer-1) // one free slot
			x, y := notifyTestHash(100), notifyTestHash(101)
			callsBefore := h.requestCalls()

			// The rival runs on its own goroutine while this Notify is parked
			// inside HasMomentum(x); it can only finish if f.mu is free.
			var claimed atomic.Bool
			h.onLookup = func(hash types.Hash) {
				if hash != x || !claimed.CompareAndSwap(false, true) {
					return
				}
				errc := make(chan error, 1)
				go func() { errc <- tc.claim(h, rival, x) }()
				select {
				case err := <-errc:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(10 * time.Second):
					t.Error("rival claim blocked while Notify was inside HasMomentum")
				}
			}

			h.resetLookups()
			n := h.f.Notify(peer, []types.Hash{x, y})
			if !claimed.Load() {
				t.Fatal("the claim never ran")
			}
			if tc.joins {
				if n != 0 {
					t.Fatalf("Notify recorded %d, want 0 (x joined as an alternate)", n)
				}
				h.expectAnnouncers(t, x, rival, peer)
				if h.tracked(y) {
					t.Fatal("y was announced although joining x used the peer's last unit")
				}
				if got := h.requestedFrom(peer, callsBefore); len(got) != 0 {
					t.Fatalf("requested %v from the peer, want nothing", got)
				}
			} else {
				if n != 1 {
					t.Fatalf("Notify recorded %d, want 1 (y, after x was queued)", n)
				}
				if got := h.requestedFrom(peer, callsBefore); !slices.Equal(got, []types.Hash{y}) {
					t.Fatalf("requested %v from the peer, want [y]", got)
				}
				h.expectAnnouncers(t, y, peer)
				if h.tracked(x) {
					t.Fatal("x was announced although it was queued for import")
				}
			}
			if got := h.announcedBy(peer); got != FetcherMaxAnnouncesPerPeer {
				t.Fatalf("peer holds %d announces, want %d", got, FetcherMaxAnnouncesPerPeer)
			}
			if got := h.lookups.Load(); got != tc.wantLookups {
				t.Fatalf("lookups = %d, want %d", got, tc.wantLookups)
			}
		})
	}
}

// (f) A direct caller passing more than MaxHashFetch hashes gets at most
// MaxHashFetch inspected; the rest are ignored.
func TestFetcherNotifyInspectsAtMostMaxHashFetch(t *testing.T) {
	const oversized = 5_000

	canonicalBatch := func(h *notifyHarness, from uint64) []types.Hash {
		batch := notifyTestHashes(from, oversized)
		for _, b := range batch {
			h.canonical[b] = true
		}
		return batch
	}

	t.Run("canonical, one free slot", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		h.holdPeer(t, peer, 1_000, FetcherMaxAnnouncesPerPeer-1)
		batch := canonicalBatch(h, 100_000)
		callsBefore := h.requestCalls()
		h.resetLookups()
		if n := h.f.Notify(peer, batch); n != 0 {
			t.Fatalf("Notify recorded %d, want 0", n)
		}
		if got := h.lookups.Load(); got != MaxHashFetch {
			t.Fatalf("lookups = %d for a %d-hash slice, want %d", got, oversized, MaxHashFetch)
		}
		if got := h.requestCalls(); got != callsBefore {
			t.Fatalf("RequestBlocks called %d times for canonical hashes", got-callsBefore)
		}
	})

	t.Run("canonical, fresh peer", func(t *testing.T) {
		h := newNotifyHarness(t)
		h.resetLookups()
		if n := h.f.Notify(notifyTestPeer(1), canonicalBatch(h, 100_000)); n != 0 {
			t.Fatalf("Notify recorded %d, want 0", n)
		}
		if got := h.lookups.Load(); got != MaxHashFetch {
			t.Fatalf("lookups = %d for a %d-hash slice, want %d", got, oversized, MaxHashFetch)
		}
	})

	t.Run("at cap", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		h.fillPeer(t, peer, 1_000)
		h.resetLookups()
		if n := h.f.Notify(peer, canonicalBatch(h, 100_000)); n != 0 {
			t.Fatalf("Notify recorded %d, want 0", n)
		}
		if got := h.lookups.Load(); got != 0 {
			t.Fatalf("lookups = %d at cap, want 0", got)
		}
	})

	t.Run("hashes past MaxHashFetch are ignored", func(t *testing.T) {
		h := newNotifyHarness(t)
		batch := notifyTestHashes(100_000, oversized)
		for _, b := range batch[:MaxHashFetch] {
			h.canonical[b] = true
		}
		h.resetLookups()
		if n := h.f.Notify(notifyTestPeer(1), batch); n != 0 {
			t.Fatalf("Notify recorded %d hashes from past index %d, want 0", n, MaxHashFetch)
		}
		if got := h.lookups.Load(); got != MaxHashFetch {
			t.Fatalf("lookups = %d, want %d", got, MaxHashFetch)
		}
		if got := h.requestCalls(); got != 0 {
			t.Fatalf("RequestBlocks called %d times", got)
		}
	})

	t.Run("unknown, fresh peer", func(t *testing.T) {
		h := newNotifyHarness(t)
		batch := notifyTestHashes(100_000, oversized)
		h.resetLookups()
		if n := h.f.Notify(notifyTestPeer(1), batch); n != FetcherMaxAnnouncesPerPeer {
			t.Fatalf("Notify recorded %d, want %d", n, FetcherMaxAnnouncesPerPeer)
		}
		if got := h.lookups.Load(); got != FetcherMaxAnnouncesPerPeer {
			t.Fatalf("lookups = %d, want %d", got, FetcherMaxAnnouncesPerPeer)
		}
		if got := h.requestedSince(0); !slices.Equal(got, batch[:FetcherMaxAnnouncesPerPeer]) {
			t.Fatal("requested hashes differ from the first cap-many announced")
		}
	})
}

// (g) Announces past FetcherAnnounceFetchTimeout that the 1s ticker has not
// swept yet must neither keep a peer capped nor suppress a fresh announcement.
func TestFetcherNotifyReleasesExpiredAnnounces(t *testing.T) {
	t.Run("all expired at cap", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		h.fillPeer(t, peer, 1_000)
		h.advance(FetcherAnnounceFetchTimeout)
		fresh := notifyTestHash(50_000)
		h.resetLookups()
		if n := h.f.Notify(peer, []types.Hash{fresh}); n != 1 {
			t.Fatalf("Notify after expiry recorded %d, want 1", n)
		}
		if got := h.lookups.Load(); got != 1 {
			t.Fatalf("lookups = %d, want 1", got)
		}
		if got := h.lastRequest(); !slices.Equal(got, []types.Hash{fresh}) {
			t.Fatalf("requested %v, want [fresh]", got)
		}
		if got := h.announcedBy(peer); got != 1 {
			t.Fatalf("peer holds %d announces, want 1 (expired ones released)", got)
		}
		if got := h.totalAnnounced(); got != 1 {
			t.Fatalf("%d announces tracked, want 1", got)
		}
	})

	t.Run("only expired entries are released", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		const half = FetcherMaxAnnouncesPerPeer / 2
		h.holdPeer(t, peer, 1_000, half)
		h.advance(3 * time.Second)
		h.holdPeer(t, peer, 2_000, half)
		h.advance(FetcherAnnounceFetchTimeout - 3*time.Second) // first half expired
		h.resetLookups()
		if n := h.f.Notify(peer, notifyTestHashes(50_000, 200)); n != half {
			t.Fatalf("Notify recorded %d, want %d", n, half)
		}
		if got := h.lookups.Load(); got != half {
			t.Fatalf("lookups = %d, want %d", got, half)
		}
		if got := h.announcedBy(peer); got != FetcherMaxAnnouncesPerPeer {
			t.Fatalf("peer holds %d announces, want %d", got, FetcherMaxAnnouncesPerPeer)
		}
		if !h.tracked(notifyTestHash(2_000)) {
			t.Fatal("a live announce was released")
		}
		if h.tracked(notifyTestHash(1_000)) {
			t.Fatal("an expired announce with no other announcer was kept")
		}
	})

	t.Run("live entries keep the peer capped", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		h.fillPeer(t, peer, 1_000)
		h.advance(FetcherAnnounceFetchTimeout - time.Nanosecond)
		h.resetLookups()
		if n := h.f.Notify(peer, notifyTestHashes(50_000, 10)); n != 0 {
			t.Fatalf("Notify recorded %d before expiry, want 0", n)
		}
		if got := h.lookups.Load(); got != 0 {
			t.Fatalf("lookups = %d at cap, want 0", got)
		}
		if got := h.announcedBy(peer); got != FetcherMaxAnnouncesPerPeer {
			t.Fatalf("peer holds %d announces, want %d", got, FetcherMaxAnnouncesPerPeer)
		}
	})

	t.Run("expired announce by another peer does not suppress the hash", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		rival := notifyTestPeer(2)
		x := notifyTestHash(77)
		if n := h.f.Notify(rival, []types.Hash{x}); n != 1 {
			t.Fatalf("rival Notify recorded %d, want 1", n)
		}
		h.advance(FetcherAnnounceFetchTimeout)
		if n := h.f.Notify(peer, []types.Hash{x}); n != 1 {
			t.Fatalf("Notify of a hash whose announce expired recorded %d, want 1", n)
		}
		h.expectAnnouncers(t, x, peer)
		if got := h.announcedBy(rival); got != 0 {
			t.Fatalf("rival holds %d announces, want 0", got)
		}
	})

	// LUP-186: an expired request that still has an announcer waiting is
	// handed to it, never dropped, whichever Notify path notices the expiry.
	t.Run("expired request found on lookup goes to its alternate", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer, silent, alt := notifyTestPeer(1), notifyTestPeer(2), notifyTestPeer(3)
		x := notifyTestHash(78)
		if n := h.f.Notify(silent, []types.Hash{x}); n != 1 {
			t.Fatalf("first announcer recorded %d, want 1", n)
		}
		h.f.Notify(alt, []types.Hash{x})
		h.expectAnnouncers(t, x, silent, alt)
		callsBefore := h.requestCalls()

		h.advance(FetcherAnnounceFetchTimeout)
		h.resetLookups()
		if n := h.f.Notify(peer, []types.Hash{x}); n != 0 {
			t.Fatalf("Notify recorded %d, want 0 (x went to its alternate)", n)
		}
		h.expectAnnouncers(t, x, alt, peer)
		if got := h.requestedFrom(alt, callsBefore); !slices.Equal(got, []types.Hash{x}) {
			t.Fatalf("requested %v from the alternate, want [x]", got)
		}
		if got := h.announcedBy(silent); got != 0 {
			t.Fatalf("silent announcer holds %d announces, want 0", got)
		}
		// The silent peer cannot queue up again behind the others.
		if n := h.f.Notify(silent, []types.Hash{x}); n != 0 {
			t.Fatalf("re-announce by the replaced peer recorded %d, want 0", n)
		}
		h.expectAnnouncers(t, x, alt, peer)
	})

	t.Run("sweep at the cap hands expired requests to their alternates", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer, alt := notifyTestPeer(1), notifyTestPeer(2)
		h.fillPeer(t, peer, 1_000)
		held := notifyTestHashes(1_000, FetcherMaxAnnouncesPerPeer)
		if n := h.f.Notify(alt, held); n != 0 {
			t.Fatalf("alternate recorded %d, want 0", n)
		}
		callsBefore := h.requestCalls()

		h.advance(FetcherAnnounceFetchTimeout)
		fresh := notifyTestHash(50_000)
		h.resetLookups()
		if n := h.f.Notify(peer, []types.Hash{fresh}); n != 1 {
			t.Fatalf("Notify after expiry recorded %d, want 1", n)
		}
		if got := h.lookups.Load(); got != 1 {
			t.Fatalf("lookups = %d, want 1 (the sweep makes none)", got)
		}
		if got := h.totalAnnounced(); got != FetcherMaxAnnouncesPerPeer+1 {
			t.Fatalf("%d announces tracked, want %d: expired requests with an alternate must survive", got, FetcherMaxAnnouncesPerPeer+1)
		}
		for _, x := range []types.Hash{held[0], held[len(held)-1]} {
			h.expectAnnouncers(t, x, alt)
		}
		if got := h.requestedFrom(alt, callsBefore); !slices.Equal(got, held) {
			t.Fatalf("the alternate was asked for %d hashes, want all %d in announcement order", len(got), len(held))
		}
		if got := h.announcedBy(peer); got != 1 {
			t.Fatalf("peer holds %d announces, want 1", got)
		}
		if got := h.announcedBy(alt); got != FetcherMaxAnnouncesPerPeer {
			t.Fatalf("alternate holds %d announces, want %d", got, FetcherMaxAnnouncesPerPeer)
		}
	})
}

// (h) A failed RequestBlocks rolls back only the entries its own call
// recorded: if the announce expired and was recorded again meanwhile, the
// newer entry survives.
func TestFetcherNotifyRollbackKeepsNewerEntry(t *testing.T) {
	h := newNotifyHarness(t)
	peer := notifyTestPeer(1)
	x := notifyTestHash(88)

	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	h.onRequest = func(p2p.NodeID, []types.Hash) error {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
			return errors.New("send failed")
		}
		return nil
	}

	done := make(chan int, 1)
	go func() { done <- h.f.Notify(peer, []types.Hash{x}) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first Notify never reached RequestBlocks")
	}

	// The first request is still being written when its announce expires, is
	// swept, and the same peer announces x again. The new request waits
	// behind the stuck write to the same peer.
	h.advance(FetcherAnnounceFetchTimeout)
	h.f.pruneExpiredAnnounces()
	if h.tracked(x) {
		close(release)
		t.Fatal("the expired announce was not swept")
	}
	reannouncedAt := h.f.clock.Now()
	if n := h.f.Notify(peer, []types.Hash{x}); n != 1 {
		close(release)
		t.Fatalf("second Notify recorded %d, want 1", n)
	}
	h.f.mu.Lock()
	secondID := h.f.announces[x].id
	h.f.mu.Unlock()

	close(release)
	select {
	case n := <-done:
		if n != 0 {
			t.Fatalf("failed Notify returned %d, want 0", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first Notify did not finish")
	}

	h.f.mu.Lock()
	ent, ok := h.f.announces[x]
	var (
		id      uint64
		current p2p.NodeID
		state   fetchState
		since   time.Time
	)
	if ok {
		id, current, state, since = ent.id, ent.current(), ent.state, ent.since
	}
	h.f.mu.Unlock()
	if !ok {
		t.Fatal("the late rollback removed the newer announce")
	}
	if id != secondID || current != peer || !since.Equal(reannouncedAt) {
		t.Fatalf("announce = (id %d, %v, %v), want the second call's entry (id %d)", id, current, since, secondID)
	}
	// The second request was written once the stuck write returned.
	if state != fetchInFlight {
		t.Fatalf("second request is %v, want in-flight", state)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("RequestBlocks called %d times, want 2", got)
	}
	if got := h.announcedBy(peer); got != 1 {
		t.Fatalf("peer holds %d announces, want 1", got)
	}
}

// (i) After Stop, Notify records nothing and sends no request, including when
// Stop lands while Notify is between rounds.
func TestFetcherNotifyAfterStop(t *testing.T) {
	t.Run("stopped before the call", func(t *testing.T) {
		h := newNotifyHarness(t)
		h.f.Stop()
		h.resetLookups()
		if n := h.f.Notify(notifyTestPeer(1), notifyTestHashes(1, 5)); n != 0 {
			t.Fatalf("Notify after Stop recorded %d, want 0", n)
		}
		if got := h.lookups.Load(); got != 0 {
			t.Fatalf("lookups = %d after Stop, want 0", got)
		}
		if got := h.requestCalls(); got != 0 {
			t.Fatalf("RequestBlocks called %d times after Stop", got)
		}
		if got := h.totalAnnounced(); got != 0 {
			t.Fatalf("%d announces recorded after Stop, want 0", got)
		}
	})

	t.Run("stop during a later round rolls back earlier rounds", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer := notifyTestPeer(1)
		const held = FetcherMaxAnnouncesPerPeer - 2
		h.holdPeer(t, peer, 1_000, held)
		callsBefore := h.requestCalls()

		u0, c1, u2 := notifyTestHash(10), notifyTestHash(11), notifyTestHash(12)
		h.canonical[c1] = true
		// Round 1 takes u0 and c1 and records u0; round 2 takes u2.
		h.onLookup = func(hash types.Hash) {
			if hash == u2 {
				h.f.Stop()
			}
		}
		if n := h.f.Notify(peer, []types.Hash{u0, c1, u2}); n != 0 {
			t.Fatalf("Notify stopped mid-call recorded %d, want 0", n)
		}
		if got := h.requestCalls(); got != callsBefore {
			t.Fatalf("RequestBlocks called %d times after Stop", got-callsBefore)
		}
		if h.tracked(u0) {
			t.Fatal("announce recorded before Stop was not rolled back")
		}
		if got := h.announcedBy(peer); got != held {
			t.Fatalf("peer holds %d announces, want %d", got, held)
		}
	})

	t.Run("stop during a later round removes the peer from hashes it joined", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer, rival := notifyTestPeer(1), notifyTestPeer(2)
		const held = FetcherMaxAnnouncesPerPeer - 2
		h.holdPeer(t, peer, 1_000, held)
		a0, c1, u2 := notifyTestHash(10), notifyTestHash(11), notifyTestHash(12)
		h.holdPeer(t, rival, 10, 1) // a0 is in flight to the rival
		h.canonical[c1] = true
		callsBefore := h.requestCalls()

		// Round 1 takes a0 and c1 and joins a0; round 2 takes u2.
		joinedBeforeStop := false
		h.onLookup = func(hash types.Hash) {
			if hash == u2 {
				_, alts, _ := h.f.AnnouncersForTest(a0)
				joinedBeforeStop = slices.Equal(alts, []p2p.NodeID{peer})
				h.f.Stop()
			}
		}
		if n := h.f.Notify(peer, []types.Hash{a0, c1, u2}); n != 0 {
			t.Fatalf("Notify stopped mid-call recorded %d, want 0", n)
		}
		if !joinedBeforeStop {
			t.Fatal("the peer had not joined a0 when Stop landed: the test no longer covers the rollback")
		}
		h.expectAnnouncers(t, a0, rival)
		if got := h.announcedBy(peer); got != held {
			t.Fatalf("peer holds %d announces, want %d", got, held)
		}
		if got := h.announcedBy(rival); got != 1 {
			t.Fatalf("rival holds %d announces, want 1", got)
		}
		if got := h.requestCalls(); got != callsBefore {
			t.Fatalf("RequestBlocks called %d times after Stop", got-callsBefore)
		}
	})

	t.Run("stop during a later round hands a held hash to its next announcer", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer, rival := notifyTestPeer(1), notifyTestPeer(2)
		const held = FetcherMaxAnnouncesPerPeer - 2
		h.holdPeer(t, peer, 1_000, held)
		dm := heldTestMomentum(10)
		x, c1, u2 := dm.Momentum.Hash, notifyTestHash(11), notifyTestHash(12)
		h.enqueueUnsolicited(t, dm)
		h.canonical[c1] = true

		// Round 1 takes x and c1 and holds x; round 2 takes u2.
		h.onLookup = func(hash types.Hash) {
			if hash == u2 {
				h.onLookup = nil
				h.f.Notify(rival, []types.Hash{x})
				h.expectAnnouncers(t, x, peer, rival)
				h.f.Stop()
			}
		}
		if n := h.f.Notify(peer, []types.Hash{x, c1, u2}); n != 0 {
			t.Fatalf("Notify stopped mid-call recorded %d, want 0", n)
		}
		h.expectAnnouncers(t, x, rival)
		if got := h.announcedBy(peer); got != held {
			t.Fatalf("peer holds %d announces, want %d", got, held)
		}
	})

	t.Run("stop during a later round leaves hashes that moved on alone", func(t *testing.T) {
		h := newNotifyHarness(t)
		peer, rival := notifyTestPeer(1), notifyTestPeer(2)
		h.holdPeer(t, peer, 1_000, FetcherMaxAnnouncesPerPeer-2)
		dm := heldTestMomentum(10)
		x, c1, u2 := dm.Momentum.Hash, notifyTestHash(11), notifyTestHash(12)
		h.enqueueUnsolicited(t, dm)
		h.canonical[c1] = true

		// Round 1 takes x and c1 and holds x; round 2 takes u2.
		h.onLookup = func(hash types.Hash) {
			if hash == u2 {
				h.onLookup = nil
				h.f.Notify(rival, []types.Hash{x})
				h.f.UnregisterPeer(peer)
				h.expectAnnouncers(t, x, rival)
				h.f.Stop()
			}
		}
		if n := h.f.Notify(peer, []types.Hash{x, c1, u2}); n != 0 {
			t.Fatalf("Notify stopped mid-call recorded %d, want 0", n)
		}
		h.expectAnnouncers(t, x, rival)
		if got := h.announcedBy(rival); got != 1 {
			t.Fatalf("rival holds %d announces, want 1", got)
		}
	})

	t.Run("Start re-enables Notify", func(t *testing.T) {
		var requests atomic.Int32
		f := NewFetcher(FetcherConfig{
			RequestBlocks: func(p2p.NodeID, []types.Hash) error {
				requests.Add(1)
				return nil
			},
		})
		f.Start(t.Context())
		f.Stop()
		if n := f.Notify(notifyTestPeer(1), notifyTestHashes(1, 2)); n != 0 {
			t.Fatalf("Notify after Stop recorded %d, want 0", n)
		}
		f.Start(t.Context())
		t.Cleanup(f.Stop)
		if n := f.Notify(notifyTestPeer(1), notifyTestHashes(1, 2)); n != 2 {
			t.Fatalf("Notify after restart recorded %d, want 2", n)
		}
		// A running Fetcher writes its requests from the sender goroutines:
		// both hashes go out in one GetBlocksMsg, shortly after Notify.
		for _, x := range notifyTestHashes(1, 2) {
			notifyAwaitInFlight(t, f, x)
		}
		if got := requests.Load(); got != 1 {
			t.Fatalf("RequestBlocks called %d times, want 1", got)
		}
	})

	t.Run("restart writes the requests that were waiting", func(t *testing.T) {
		var mu sync.Mutex
		var requests []p2p.NodeID
		f := NewFetcher(FetcherConfig{
			RequestBlocks: func(peer p2p.NodeID, _ []types.Hash) error {
				mu.Lock()
				defer mu.Unlock()
				requests = append(requests, peer)
				return nil
			},
		})
		first, alt := notifyTestPeer(1), notifyTestPeer(2)
		x := notifyTestHash(1)
		f.Start(t.Context())
		if n := f.Notify(first, []types.Hash{x}); n != 1 {
			t.Fatalf("Notify recorded %d, want 1", n)
		}
		notifyAwaitInFlight(t, f, x)
		f.Notify(alt, []types.Hash{x})
		f.Stop()

		// The first announcer leaves while the Fetcher is stopped: x moves on
		// to the alternate, but nothing is written.
		f.UnregisterPeer(first)
		if cur, _, ok := f.AnnouncersForTest(x); !ok || cur != alt {
			t.Fatalf("x is asked from %x (tracked %v), want the alternate", cur[56:], ok)
		}
		mu.Lock()
		got := slices.Clone(requests)
		mu.Unlock()
		if !slices.Equal(got, []p2p.NodeID{first}) {
			t.Fatalf("requests while stopped = %x, want only the first announcer's", got)
		}

		f.Start(t.Context())
		t.Cleanup(f.Stop)
		notifyAwaitInFlight(t, f, x)
		mu.Lock()
		got = slices.Clone(requests)
		mu.Unlock()
		if !slices.Equal(got, []p2p.NodeID{first, alt}) {
			t.Fatalf("requests after restart = %x, want the alternate asked once", got)
		}
	})
}

// notifyAwaitInFlight waits until the transport accepted the request for x.
func notifyAwaitInFlight(t *testing.T, f *Fetcher, x types.Hash) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if state, _, ok := f.FetchStateForTest(x); ok && state == fetchInFlight.String() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("request for %x was not written", x[24:])
		}
		time.Sleep(time.Millisecond)
	}
}

// (j) Concurrent Notify calls from several peers over overlapping hashes keep
// the bookkeeping consistent: per-peer counts match the table, no peer exceeds
// its cap, no hash has more than FetcherMaxAnnouncersPerHash announcers, and
// every tracked hash was requested from the peer it is in flight to.
func TestFetcherNotifyConcurrentInvariants(t *testing.T) {
	const (
		peers      = 6
		callers    = 3 // goroutines per peer
		calls      = 150
		poolSize   = 1_500
		failModulo = 11
	)
	pool := notifyTestHashes(1, poolSize)
	canonical := make(map[types.Hash]bool, poolSize/5)
	for i, ph := range pool {
		if i%5 == 0 {
			canonical[ph] = true
		}
	}

	var clockNs atomic.Int64
	clockNs.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	var reqMu sync.Mutex
	requested := make(map[p2p.NodeID]map[types.Hash]int)
	var reqCalls atomic.Int64
	f := NewFetcher(FetcherConfig{
		Clock:       notifyFuncClock(func() time.Time { return time.Unix(0, clockNs.Load()).UTC() }),
		HasMomentum: func(x types.Hash) bool { return canonical[x] },
		RequestBlocks: func(peer p2p.NodeID, hs []types.Hash) error {
			if reqCalls.Add(1)%failModulo == 0 {
				return errors.New("send failed")
			}
			reqMu.Lock()
			defer reqMu.Unlock()
			m := requested[peer]
			if m == nil {
				m = make(map[types.Hash]int)
				requested[peer] = m
			}
			for _, x := range hs {
				m[x]++
			}
			return nil
		},
	})

	// sawAlternates counts the calls after which the first announced hash had
	// an alternate announcer waiting. Expiries and failed requests use the
	// alternates up, so the table may hold none by the end of the run.
	var sawAlternates atomic.Int64
	var wg sync.WaitGroup
	for p := 0; p < peers; p++ {
		for c := 0; c < callers; c++ {
			wg.Add(1)
			go func(peer p2p.NodeID, seed int64) {
				defer wg.Done()
				rng := rand.New(rand.NewSource(seed))
				for i := 0; i < calls; i++ {
					n := 1 + rng.Intn(16)
					if rng.Intn(10) == 0 {
						n = 1 + rng.Intn(2*MaxHashFetch)
					}
					batch := make([]types.Hash, n)
					for j := range batch {
						batch[j] = pool[rng.Intn(poolSize)]
					}
					f.Notify(peer, batch)
					if _, alts, ok := f.AnnouncersForTest(batch[0]); ok && len(alts) > 0 {
						sawAlternates.Add(1)
					}
					switch rng.Intn(40) {
					case 0:
						clockNs.Add(int64(FetcherAnnounceFetchTimeout / 2))
					case 1:
						f.pruneExpiredAnnounces()
					}
				}
			}(notifyTestPeer(uint64(p)), int64(1_000*p+c))
		}
	}
	wg.Wait()

	f.mu.Lock()
	defer f.mu.Unlock()
	counts := make(map[p2p.NodeID]int)
	alternates := 0
	for x, ent := range f.announces {
		if canonical[x] {
			t.Fatalf("canonical hash %x was announced", x[:])
		}
		if ent.next < 1 || ent.next > len(ent.peers) || len(ent.peers) > FetcherMaxAnnouncersPerHash {
			t.Fatalf("hash %x: next=%d over %d announcers, cap %d", x[:], ent.next, len(ent.peers), FetcherMaxAnnouncersPerHash)
		}
		distinct := make(map[p2p.NodeID]struct{}, len(ent.peers))
		for _, p := range ent.peers {
			distinct[p] = struct{}{}
		}
		if len(distinct) != len(ent.peers) {
			t.Fatalf("hash %x lists an announcer twice: %x", x[:], ent.peers)
		}
		// The current announcer and the alternates hold a unit each.
		for _, p := range ent.peers[ent.next-1:] {
			counts[p]++
		}
		alternates += len(ent.peers) - ent.next
		// No call is running and there are no senders, so every scheduled
		// request was written (or failed over) before its Notify returned.
		if ent.state != fetchInFlight {
			t.Fatalf("hash %x is left %v with no caller to write its request", x[:], ent.state)
		}
		if requested[ent.current()][x] == 0 {
			t.Fatalf("hash %x was never successfully requested from the peer it is in flight to", x[:])
		}
	}
	for peer, n := range f.announcesByPr {
		if n <= 0 {
			t.Fatalf("announcesByPr holds non-positive count %d", n)
		}
		if n > FetcherMaxAnnouncesPerPeer {
			t.Fatalf("peer holds %d announces, cap %d", n, FetcherMaxAnnouncesPerPeer)
		}
		if counts[peer] != n {
			t.Fatalf("announcesByPr = %d, table holds %d for the peer", n, counts[peer])
		}
	}
	if len(counts) != len(f.announcesByPr) {
		t.Fatalf("%d peers in the table, %d in announcesByPr", len(counts), len(f.announcesByPr))
	}
	if sawAlternates.Load() == 0 {
		t.Fatal("weak run: no hash ever had an alternate announcer")
	}
	t.Logf("tracked=%d alternates=%d (seen after %d calls) peers=%d requests=%d",
		len(f.announces), alternates, sawAlternates.Load(), len(counts), reqCalls.Load())
}

type notifyFuncClock func() time.Time

func (c notifyFuncClock) Now() time.Time { return c() }
