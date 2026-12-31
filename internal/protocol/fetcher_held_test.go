package protocol

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Tests for requests held back while an unsolicited copy of the announced
// momentum is queued or being imported. The Fetcher is not started, so every
// step runs when the test calls it.

var errHeldImport = errors.New("not imported")

func heldTestMomentum(n uint64) *nom.DetailedMomentum {
	return &nom.DetailedMomentum{Momentum: &nom.Momentum{
		Height: 5, PreviousHash: notifyTestHash(n + 1_000_000), Hash: notifyTestHash(n),
	}}
}

// enqueueUnsolicited queues dm as sent by a peer nobody asked.
func (h *notifyHarness) enqueueUnsolicited(t *testing.T, dm *nom.DetailedMomentum) {
	t.Helper()
	if ok, err := h.f.Enqueue(notifyTestPeer(99), dm); !ok || err != nil {
		t.Fatalf("Enqueue = (%v, %v)", ok, err)
	}
}

// importNext imports the oldest queued momentum with the given result.
func (h *notifyHarness) importNext(t *testing.T, result error) {
	t.Helper()
	h.f.cfg.ImportBlock = func(context.Context, p2p.NodeID, *nom.DetailedMomentum) error { return result }
	item, ok := h.f.popNext()
	if !ok {
		t.Fatal("nothing is queued")
	}
	h.f.importOne(t.Context(), item)
}

// hold announces x from each peer in turn and requires the request to be held.
func (h *notifyHarness) hold(t *testing.T, x types.Hash, peers ...p2p.NodeID) {
	t.Helper()
	calls := h.requestCalls()
	for _, p := range peers {
		if n := h.f.Notify(p, []types.Hash{x}); n != 0 {
			t.Fatalf("Notify reported %d requests, want 0", n)
		}
	}
	h.expectAnnouncers(t, x, peers[0], peers[1:]...)
	if got := h.requestCalls(); got != calls {
		t.Fatalf("%d requests while the copy is queued, want 0", got-calls)
	}
}

func TestFetcherHeldRequestFollowsTheImport(t *testing.T) {
	a := notifyTestPeer(1)
	for _, tc := range []struct {
		name      string
		result    error
		canonical bool // by other means, e.g. a sync session
		asked     bool
	}{
		{name: "imported"},
		{name: "not imported", result: errHeldImport, asked: true},
		{name: "not imported but canonical", result: errHeldImport, canonical: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newNotifyHarness(t)
			dm := heldTestMomentum(1)
			x := dm.Momentum.Hash
			h.enqueueUnsolicited(t, dm)
			h.hold(t, x, a)
			h.canonical[x] = tc.canonical
			h.importNext(t, tc.result)
			var want []types.Hash
			if tc.asked {
				want = []types.Hash{x}
			}
			if got := h.requestedFrom(a, 0); !slices.Equal(got, want) {
				t.Fatalf("requested %d hashes, want %d", len(got), len(want))
			}
			if got := h.tracked(x); got != tc.asked {
				t.Fatalf("tracked = %v, want %v", got, tc.asked)
			}
			wantHeld := 0
			if tc.asked {
				wantHeld = 1
			}
			if got := h.announcedBy(a); got != wantHeld {
				t.Fatalf("announcer is charged for %d hashes, want %d", got, wantHeld)
			}
		})
	}
}

// The import may end during Notify. The momentum must not be requested because a
// store lookup did not find it just before.
func TestFetcherAnnouncementAsTheImportEnds(t *testing.T) {
	a, b := notifyTestPeer(1), notifyTestPeer(2)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, h *notifyHarness, dm *nom.DetailedMomentum)
	}{
		{"first announcer", func(t *testing.T, h *notifyHarness, dm *nom.DetailedMomentum) {
			h.enqueueUnsolicited(t, dm)
		}},
		{"another one's request is held", func(t *testing.T, h *notifyHarness, dm *nom.DetailedMomentum) {
			h.enqueueUnsolicited(t, dm)
			h.hold(t, dm.Momentum.Hash, b)
		}},
		{"another one's request is in flight", func(t *testing.T, h *notifyHarness, dm *nom.DetailedMomentum) {
			h.f.Notify(b, []types.Hash{dm.Momentum.Hash})
			h.enqueueUnsolicited(t, dm)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newNotifyHarness(t)
			dm := heldTestMomentum(1)
			x := dm.Momentum.Hash
			tc.setup(t, h, dm)
			finish := func() {
				if h.f.QueuedLen() == 1 {
					h.importNext(t, nil)
				}
			}
			h.f.cfg.HasMomentum = func(hash types.Hash) bool {
				known := h.canonical[hash]
				h.canonical[x] = true
				finish()
				return known
			}
			h.f.Notify(a, []types.Hash{x})
			h.canonical[x] = true
			finish()
			if got := h.requestedFrom(a, 0); len(got) != 0 || h.totalAnnounced() != 0 {
				t.Fatalf("%d requests and %d tracked hashes after the import, want none", len(got), h.totalAnnounced())
			}
		})
	}
}

// A momentum that became canonical by other means while a copy of it was queued
// is not tracked any longer, whether its request was held or in flight.
func TestFetcherImportOfCanonicalMomentumEndsItsFetch(t *testing.T) {
	a, b := notifyTestPeer(1), notifyTestPeer(2)
	h := newNotifyHarness(t)
	dm := heldTestMomentum(1)
	x := dm.Momentum.Hash
	h.f.Notify(a, []types.Hash{x})
	h.enqueueUnsolicited(t, dm)
	h.canonical[x] = true
	h.f.Notify(b, []types.Hash{x})
	h.importNext(t, errHeldImport)
	if h.tracked(x) || h.announcedBy(a) != 0 || h.announcedBy(b) != 0 {
		t.Fatalf("tracked = %v, charged %d and %d, want nothing left", h.tracked(x), h.announcedBy(a), h.announcedBy(b))
	}
	h.f.UnregisterPeer(a)
	if got := h.requestedFrom(b, 0); len(got) != 0 {
		t.Fatal("requested a canonical momentum")
	}
}

// The request is also held if the unsolicited copy arrives during the lookup.
func TestFetcherUnsolicitedCopyArrivesDuringLookup(t *testing.T) {
	a := notifyTestPeer(1)
	h := newNotifyHarness(t)
	dm := heldTestMomentum(1)
	h.onLookup = func(types.Hash) {
		h.onLookup = nil
		h.enqueueUnsolicited(t, dm)
	}
	h.f.Notify(a, []types.Hash{dm.Momentum.Hash})
	h.expectAnnouncers(t, dm.Momentum.Hash, a)
	if h.requestCalls() != 0 {
		t.Fatal("requested while the copy is queued")
	}
	h.importNext(t, errHeldImport)
	if h.requestCalls() != 1 {
		t.Fatalf("%d requests after the failed import, want 1", h.requestCalls())
	}
}

// A hash repeated in one message is inspected once, also if the import of its
// unsolicited copy ends in between.
func TestFetcherRepeatedHeldHashIsInspectedOnce(t *testing.T) {
	a := notifyTestPeer(1)
	h := newNotifyHarness(t)
	h.holdPeer(t, a, 10_000, FetcherMaxAnnouncesPerPeer-2)
	dm := heldTestMomentum(1)
	x, c := dm.Momentum.Hash, notifyTestHash(500)
	h.canonical[c] = true
	h.enqueueUnsolicited(t, dm)
	lookups := 0
	h.onLookup = func(hash types.Hash) {
		switch hash {
		case c:
			h.canonical[x] = true
			h.importNext(t, nil)
		case x:
			lookups++
		}
	}
	// The first round takes x and c.
	h.f.Notify(a, []types.Hash{x, c, x})
	if lookups != 1 { // by finishImport
		t.Fatalf("x was looked up %d times, want 1", lookups)
	}
}

// Hashes that are held use the peer's allowance like others, and reaching it
// with them releases expired requests.
func TestFetcherHeldRequestsCountTowardsTheAllowance(t *testing.T) {
	a := notifyTestPeer(1)
	h := newNotifyHarness(t)
	h.holdPeer(t, a, 10_000, FetcherMaxAnnouncesPerPeer-2)
	var held []types.Hash
	for i := range uint64(3) {
		dm := heldTestMomentum(1 + i)
		h.enqueueUnsolicited(t, dm)
		held = append(held, dm.Momentum.Hash)
	}
	h.f.Notify(a, held)
	if got := h.announcedBy(a); got != FetcherMaxAnnouncesPerPeer || h.tracked(held[2]) {
		t.Fatalf("peer holds %d announces, want %d without the last hash", got, FetcherMaxAnnouncesPerPeer)
	}

	h.f.UnregisterPeer(a)
	h.holdPeer(t, a, 10_000, FetcherMaxAnnouncesPerPeer-2)
	h.advance(FetcherAnnounceFetchTimeout)
	h.f.Notify(a, held)
	if got := h.announcedBy(a); got != len(held) {
		t.Fatalf("peer holds %d announces, want the %d held ones", got, len(held))
	}
}

// The request passes to the next announcer when its own disconnects, and a
// peer that was never asked is not taken for one that was.
func TestFetcherHeldRequestAnnouncerLeaves(t *testing.T) {
	a, b, c := notifyTestPeer(1), notifyTestPeer(2), notifyTestPeer(3)
	h := newNotifyHarness(t)
	dm := heldTestMomentum(1)
	x := dm.Momentum.Hash
	asked := func(p p2p.NodeID) bool {
		requested, _ := h.f.Filter(p, []*nom.DetailedMomentum{dm}, nil)
		return len(requested) == 1
	}
	h.enqueueUnsolicited(t, dm)
	h.hold(t, x, a, b, c)

	h.f.UnregisterPeer(a)
	h.expectAnnouncers(t, x, b, c)
	if h.requestCalls() != 0 {
		t.Fatal("requested while the copy is queued")
	}
	for _, p := range []p2p.NodeID{a, b, c} {
		if asked(p) {
			t.Fatalf("peer %x counts as asked while the request is held", p[56:])
		}
	}

	h.importNext(t, errHeldImport)
	if got := h.requestedFrom(b, 0); !slices.Equal(got, []types.Hash{x}) || h.requestCalls() != 1 {
		t.Fatalf("requested %d hashes from the next announcer in %d requests, want 1 in 1", len(got), h.requestCalls())
	}
	if asked(a) || asked(c) {
		t.Fatal("a peer that was not asked counts as asked")
	}
	if !asked(b) {
		t.Fatal("the asked peer's reply is not wanted")
	}
}

func TestFetcherHeldRequestOnlyAnnouncerLeaves(t *testing.T) {
	a := notifyTestPeer(1)
	h := newNotifyHarness(t)
	dm := heldTestMomentum(1)
	h.enqueueUnsolicited(t, dm)
	h.hold(t, dm.Momentum.Hash, a)
	h.f.UnregisterPeer(a)
	h.importNext(t, errHeldImport)
	if h.requestCalls() != 0 || h.totalAnnounced() != 0 {
		t.Fatalf("%d requests and %d tracked hashes, want none", h.requestCalls(), h.totalAnnounced())
	}
}

// A held request does not expire, and does not keep the expired requests of an
// announcer at its cap from being released.
func TestFetcherHeldRequestHasNoTimeLimit(t *testing.T) {
	for name, sweep := range map[string]func(h *notifyHarness){
		"announcements": func(h *notifyHarness) { h.f.Notify(notifyTestPeer(1), notifyTestHashes(60_000, 1)) },
		"ticker":        func(h *notifyHarness) { h.f.pruneExpiredAnnounces() },
	} {
		t.Run(name, func(t *testing.T) {
			const held = FetcherMaxAnnouncesPerPeer - 2
			a, b := notifyTestPeer(1), notifyTestPeer(2)
			h := newNotifyHarness(t)
			for i := range uint64(held) {
				dm := heldTestMomentum(1 + i)
				h.f.mu.Lock()
				h.f.relayedByPr = map[p2p.NodeID]int{} // not under test
				h.f.mu.Unlock()
				h.enqueueUnsolicited(t, dm)
				h.hold(t, dm.Momentum.Hash, a, b)
			}
			// These bring a to its cap.
			h.holdPeer(t, a, 10_000, 1)
			h.advance(FetcherAnnounceFetchTimeout - 1)
			h.holdPeer(t, a, 20_000, 1)
			h.advance(1)
			sweep(h) // the first one expired

			h.f.mu.Lock()
			oldest := h.f.oldestSince
			h.f.mu.Unlock()
			if want := h.f.clock.Now().Add(-1); !oldest.Equal(want) {
				t.Fatalf("oldest request is from %v, want %v", oldest, want)
			}
			if h.tracked(notifyTestHash(10_000)) || !h.tracked(notifyTestHash(20_000)) {
				t.Fatal("the sweep did not release exactly the expired request")
			}
			h.advance(3 * FetcherAnnounceFetchTimeout)
			sweep(h)
			for i := range uint64(held) {
				h.expectAnnouncers(t, notifyTestHash(1+i), a, b)
			}
		})
	}
}

// The time limit of a held request starts when it is sent, also if nothing else
// was in flight before.
func TestFetcherHeldRequestStartsItsTimeLimit(t *testing.T) {
	a := notifyTestPeer(1)
	h := newNotifyHarness(t)
	dm := heldTestMomentum(1)
	h.enqueueUnsolicited(t, dm)
	h.hold(t, dm.Momentum.Hash, a)
	h.f.pruneExpiredAnnounces()
	h.importNext(t, errHeldImport)
	h.advance(1)
	h.holdPeer(t, a, 10_000, FetcherMaxAnnouncesPerPeer-1) // a is at its cap
	h.advance(FetcherAnnounceFetchTimeout - 1)
	if n := h.f.Notify(a, notifyTestHashes(20_000, 1)); n != 1 {
		t.Fatalf("Notify recorded %d, want 1 in place of the expired request", n)
	}
	if h.tracked(dm.Momentum.Hash) {
		t.Fatal("the request did not expire")
	}
}

// Stopping the Fetcher during an import leaves the momentums behind it queued,
// and with them the requests held for them.
func TestFetcherStopKeepsTheQueue(t *testing.T) {
	a := notifyTestPeer(1)
	first, second := heldTestMomentum(1), heldTestMomentum(2)
	x := second.Momentum.Hash
	importing := make(chan types.Hash, 2)
	asked := make(chan p2p.NodeID, 2)
	f := NewFetcher(FetcherConfig{
		IsSynced:      func() bool { return true },
		CurrentHead:   func() (types.Hash, uint64) { return notifyTestHash(0), 0 },
		RequestBlocks: func(id p2p.NodeID, _ []types.Hash) error { asked <- id; return nil },
		ImportBlock: func(ctx context.Context, _ p2p.NodeID, dm *nom.DetailedMomentum) error {
			importing <- dm.Momentum.Hash
			if dm == first {
				<-ctx.Done()
			}
			return errHeldImport
		},
	})
	for _, dm := range []*nom.DetailedMomentum{first, second} {
		if ok, err := f.Enqueue(notifyTestPeer(99), dm); !ok || err != nil {
			t.Fatalf("Enqueue = (%v, %v)", ok, err)
		}
	}
	f.Notify(a, []types.Hash{x})
	f.Start(t.Context())
	t.Cleanup(f.Stop)
	if got := <-importing; got != first.Momentum.Hash {
		t.Fatalf("importing %s first", got)
	}
	f.Stop()
	if got := f.QueuedLen(); got != 1 {
		t.Fatalf("%d momentums queued after Stop, want 1", got)
	}
	if state, _, _ := f.FetchStateForTest(x); state != "held" || len(asked) != 0 {
		t.Fatalf("request is %q after Stop with %d sent, want held", state, len(asked))
	}

	f.Start(t.Context())
	if got := <-importing; got != x {
		t.Fatalf("importing %s after the restart, want the queued momentum", got)
	}
	if got := <-asked; got != a {
		t.Fatalf("asked %x, want the announcer", got[56:])
	}
}
