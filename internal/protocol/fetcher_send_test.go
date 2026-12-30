package protocol_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-186 follow-ups: how the Fetcher writes its GetBlocksMsg requests. Retries
// go through a bounded set of senders, a request's response timer starts when
// the transport accepts it, the outcome of a write that was overtaken is
// ignored, and nothing is written between Stop returning and the next Start.

// callsTo returns the recorded writes to peer, in order.
func callsTo(calls []fetchCall, peer p2p.NodeID) []fetchCall {
	var out []fetchCall
	for _, c := range calls {
		if c.peer == peer {
			out = append(out, c)
		}
	}
	return out
}

func waitForFetchState(t *testing.T, f *protocol.Fetcher, h types.Hash, state string) {
	t.Helper()
	waitForCondition(t, 5*time.Second, hashLabel(h)+" "+state, func() bool {
		got, _, ok := f.FetchStateForTest(h)
		return ok && got == state
	})
}

// Codex #3: once the Fetcher runs, retries to many peers are written by at
// most FetcherMaxConcurrentSends goroutines, however many peers are slow.
func TestFetcherRetrySendsAreBounded(t *testing.T) {
	e := newRetryFetcherEnv()
	f, rec := e.f, e.rec
	f.Start(context.Background())
	defer f.Stop()
	defer rec.ungateAll()

	const n = 3 * protocol.FetcherMaxConcurrentSends
	a := makeNodeID(5700)
	hs := make([]types.Hash, n)
	alts := make([]p2p.NodeID, n)
	releases := make([]chan error, n)
	for i := range n {
		hs[i] = makeHash(uint64(5700 + i))
		alts[i] = makeNodeID(uint64(5701 + i))
		releases[i] = rec.gate(alts[i])
	}
	f.Notify(a, hs)
	for i := range n {
		f.Notify(alts[i], hs[i:i+1])
	}
	for _, h := range hs {
		waitForFetchState(t, f, h, "in-flight")
	}

	// a drops: n retries to n different slow peers.
	f.UnregisterPeer(a)
	for range protocol.FetcherMaxConcurrentSends {
		select {
		case <-rec.entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("fewer than %d retry writes started", protocol.FetcherMaxConcurrentSends)
		}
	}
	// No further write starts while those are blocked.
	time.Sleep(50 * time.Millisecond)
	if active, _ := rec.concurrency(); active != protocol.FetcherMaxConcurrentSends {
		t.Fatalf("concurrent writes = %d, want %d", active, protocol.FetcherMaxConcurrentSends)
	}
	if got := rec.count(); got != 1+protocol.FetcherMaxConcurrentSends {
		t.Fatalf("writes = %d, want %d", got, 1+protocol.FetcherMaxConcurrentSends)
	}

	// Release every slow peer: all retries are written, never more than the
	// bound at once.
	for _, r := range releases {
		r <- nil
	}
	for i, h := range hs {
		waitForFetchState(t, f, h, "in-flight")
		expectAnnouncers(t, f, h, alts[i])
	}
	if _, maxActive := rec.concurrency(); maxActive != protocol.FetcherMaxConcurrentSends {
		t.Fatalf("max concurrent writes = %d, want %d", maxActive, protocol.FetcherMaxConcurrentSends)
	}
	calls := rec.take()
	if len(calls) != 1+n {
		t.Fatalf("writes = %d (%v), want %d", len(calls), calls, 1+n)
	}
	for i := range n {
		if got := callsTo(calls, alts[i]); len(got) != 1 || !slices.Equal(got[0].hashes, hs[i:i+1]) {
			t.Fatalf("writes to %s = %v, want one for %s", peerLabel(alts[i]), got, hashLabel(hs[i]))
		}
	}
}

// Codex #3: the queue of requests waiting for a peer stays bounded while a
// write to it is stuck and its hashes keep expiring.
func TestFetcherPendingSendsStayBoundedBehindStuckWrite(t *testing.T) {
	e := newRetryFetcherEnv()
	f, rec := e.f, e.rec
	f.Start(context.Background())
	defer f.Stop()

	p := makeNodeID(5750)
	rec.gate(p)
	defer rec.ungateAll()
	f.Notify(p, []types.Hash{makeHash(575000)})
	rec.awaitEntered(t, fetchCall{p, []types.Hash{makeHash(575000)}})

	for i := 1; i <= 3*protocol.FetcherMaxAnnouncesPerPeer; i++ {
		e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)
		f.ExpireAnnouncesForTest()
		f.Notify(p, []types.Hash{makeHash(uint64(575000 + i))})
		if got := f.PendingSendsForTest(p); got > 2*protocol.FetcherMaxAnnouncesPerPeer {
			t.Fatalf("after %d expiries %s has %d pending sends, want <= %d", i, peerLabel(p), got, 2*protocol.FetcherMaxAnnouncesPerPeer)
		}
	}
	if got := rec.count(); got != 1 {
		t.Fatalf("writes = %d, want only the stuck one", got)
	}
}

// Codex #3: the response timer starts when the transport accepts the request,
// not when the hash is queued behind a slow write, and a write that stays
// stuck does not hold the hash: it moves on to the next announcer.
func TestFetcherResponseTimerStartsWhenTransportAccepts(t *testing.T) {
	const timeout = protocol.FetcherAnnounceFetchTimeout

	setup := func(t *testing.T) (*retryFetcherEnv, types.Hash, p2p.NodeID, p2p.NodeID, p2p.NodeID, chan error) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		f.Start(context.Background())
		t.Cleanup(f.Stop)
		t.Cleanup(rec.ungateAll)
		h := makeHash(5801)
		a, b, c := makeNodeID(5801), makeNodeID(5802), makeNodeID(5803)
		f.Notify(a, []types.Hash{h})
		f.Notify(b, []types.Hash{h})
		f.Notify(c, []types.Hash{h})
		waitForFetchState(t, f, h, "in-flight")
		releaseB := rec.gate(b)

		e.clk.Advance(timeout)
		f.ExpireAnnouncesForTest()
		rec.awaitEntered(t, fetchCall{b, []types.Hash{h}})
		expectFetchState(t, f, h, "sending", 2)
		return e, h, a, b, c, releaseB
	}

	t.Run("slow write", func(t *testing.T) {
		e, h, _, b, c, releaseB := setup(t)
		f, rec := e.f, e.rec

		// The write to b takes half a timeout.
		e.clk.Advance(timeout / 2)
		f.ExpireAnnouncesForTest()
		releaseB <- nil
		waitForFetchState(t, f, h, "in-flight")

		// b gets a full timeout from the moment its transport accepted.
		e.clk.Advance(timeout - time.Millisecond)
		f.ExpireAnnouncesForTest()
		expectAnnouncers(t, f, h, b, c)
		expectFetchState(t, f, h, "in-flight", 2)

		e.clk.Advance(time.Millisecond)
		f.ExpireAnnouncesForTest()
		waitForFetchState(t, f, h, "in-flight")
		expectAnnouncers(t, f, h, c)
		if got := callsTo(rec.take(), c); len(got) != 1 {
			t.Fatalf("writes to c = %v, want 1", got)
		}
	})

	t.Run("stuck write", func(t *testing.T) {
		e, h, _, b, c, releaseB := setup(t)
		f, rec := e.f, e.rec

		// The write to b does not complete within a timeout: c is asked,
		// by another sender, while b's write is still stuck.
		e.clk.Advance(timeout)
		f.ExpireAnnouncesForTest()
		waitForFetchState(t, f, h, "in-flight")
		expectAnnouncers(t, f, h, c)
		expectFetchState(t, f, h, "in-flight", 3)

		// b's write finally fails. The error belongs to an overtaken attempt
		// and leaves the request to c alone.
		releaseB <- errTestPeerGone
		waitForCondition(t, 5*time.Second, "stuck write to return", func() bool {
			active, _ := rec.concurrency()
			return active == 0
		})
		e.clk.Advance(timeout - time.Millisecond)
		f.ExpireAnnouncesForTest()
		expectAnnouncers(t, f, h, c)
		expectFetchState(t, f, h, "in-flight", 3)
		calls := rec.take()
		if got := callsTo(calls, c); len(got) != 1 {
			t.Fatalf("writes to c = %v, want 1", got)
		}
		if got := callsTo(calls, b); len(got) != 1 {
			t.Fatalf("writes to b = %v, want 1", got)
		}
	})
}

// Codex #4: a write error is applied only to the exact (entry, attempt) it was
// written for. Here the hash is dropped and announced again by the same peer
// while the old write is stuck; the old write's error must not cancel the
// fresh request, which the old code (matching on peer only) did.
func TestFetcherStaleSendErrorCannotCancelFreshRequest(t *testing.T) {
	e := newRetryFetcherEnv()
	f, rec := e.f, e.rec
	h := makeHash(5901)
	a, b := makeNodeID(5901), makeNodeID(5902)

	f.Notify(a, []types.Hash{h})
	f.Notify(b, []types.Hash{h})
	expectFetchCalls(t, rec, fetchCall{a, []types.Hash{h}})
	releaseB := rec.gate(b)
	t.Cleanup(rec.ungateAll)

	// a drops; the retry to b is written inline (the Fetcher is not started)
	// and gets stuck.
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.UnregisterPeer(a)
	}()
	rec.awaitEntered(t, fetchCall{b, []types.Hash{h}})
	expectFetchState(t, f, h, "sending", 2)

	// The stuck write outlives its timeout and, with no alternate left, h
	// is dropped. b then announces h again: a fresh entry, queued behind
	// the stuck write to the same peer.
	e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)
	f.ExpireAnnouncesForTest()
	if _, _, ok := f.AnnouncersForTest(h); ok {
		t.Fatalf("%s still tracked after its last announcer's write expired", hashLabel(h))
	}
	if n := f.Notify(b, []types.Hash{h}); n != 1 {
		t.Fatalf("Notify(b) again scheduled %d, want 1", n)
	}
	expectFetchState(t, f, h, "queued", 1)

	// The stuck write fails late. Its error is stale; the fresh request is
	// written next and stands.
	releaseB <- errTestPeerGone
	rec.awaitEntered(t, fetchCall{b, []types.Hash{h}})
	releaseB <- nil
	<-done

	// The stale write and the fresh one, nothing else.
	expectFetchCalls(t, rec,
		fetchCall{b, []types.Hash{h}},
		fetchCall{b, []types.Hash{h}})
	expectAnnouncers(t, f, h, b)
	expectFetchState(t, f, h, "in-flight", 1)
	expectAnnounceState(t, f, 1, map[p2p.NodeID]int{b: 1})
}

// Codex #5: Stop racing peers that disconnect (UnregisterPeer) never lets a
// request be written after Stop has returned, whether the Fetcher was started
// (senders) or not (inline writes), and later calls write nothing while it
// stays stopped. A restart then finds nothing left to write, every announcer
// having gone.
func TestFetcherStopRacesUnregisterPeer(t *testing.T) {
	for iter := range 40 {
		started := iter%2 == 0
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		if started {
			f.Start(context.Background())
		}

		const n = 24
		hs := make([]types.Hash, n)
		for i := range hs {
			hs[i] = makeHash(uint64(600000 + iter*n + i))
		}
		a, b, c, d := makeNodeID(6001), makeNodeID(6002), makeNodeID(6003), makeNodeID(6004)
		f.Notify(a, hs)
		f.Notify(b, hs)
		f.Notify(c, hs)
		f.Notify(d, hs)
		for _, h := range hs {
			waitForFetchState(t, f, h, "in-flight")
		}

		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, p := range []p2p.NodeID{a, b, c} {
			wg.Go(func() {
				<-start
				f.UnregisterPeer(p)
			})
		}
		wg.Go(func() {
			<-start
			f.Stop()
			rec.seal()
		})
		close(start)
		wg.Wait()

		if late := rec.lateCalls(); len(late) != 0 {
			t.Fatalf("iter %d (started=%v): RequestBlocks called after Stop returned: %v", iter, started, late)
		}

		// While stopped nothing is recorded or written any more.
		f.UnregisterPeer(d)
		if got := f.Notify(makeNodeID(6005), []types.Hash{makeHash(uint64(690000 + iter))}); got != 0 {
			t.Fatalf("iter %d: Notify after Stop scheduled %d, want 0", iter, got)
		}
		e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)
		f.ExpireAnnouncesForTest()
		if late := rec.lateCalls(); len(late) != 0 {
			t.Fatalf("iter %d (started=%v): RequestBlocks called after Stop: %v", iter, started, late)
		}
		expectAnnounceState(t, f, 0, nil)

		// Every announcer is gone, so a restart has no request to write.
		f.Start(context.Background())
		f.Stop()
		if late := rec.lateCalls(); len(late) != 0 {
			t.Fatalf("iter %d (started=%v): RequestBlocks called by a restart with nothing tracked: %v", iter, started, late)
		}
	}
}

// Codex #8: a long import queue does not hold up failover. The loop checks for
// expired fetches after every fetcherImportBatch (16) imports, not only once
// the whole queue has drained.
func TestFetcherExpiresAnnouncesBetweenImportBatches(t *testing.T) {
	gate := make(chan struct{})
	importing := make(chan struct{}, 256)
	e := newRetryFetcherEnvWith(func(cfg *protocol.FetcherConfig) {
		cfg.ImportBlock = func(ctx context.Context, _ p2p.NodeID, _ *nom.DetailedMomentum) error {
			importing <- struct{}{}
			select {
			case <-gate:
			case <-ctx.Done():
			}
			return nil
		}
	})
	f, rec := e.f, e.rec
	h := makeHash(6101)
	a, b := makeNodeID(6101), makeNodeID(6102)
	f.Notify(a, []types.Hash{h})
	f.Notify(b, []types.Hash{h})
	expectFetchCalls(t, rec, fetchCall{a, []types.Hash{h}})

	const queued = 48
	_, dms := e.chainOf(queued, 610000, 0)
	for _, dm := range dms {
		if ok, err := f.EnqueueRequested(makeNodeID(6103), dm); !ok || err != nil {
			t.Fatalf("Enqueue = (%v, %v)", ok, err)
		}
	}
	e.clk.Advance(protocol.FetcherAnnounceFetchTimeout)

	f.Start(context.Background())
	defer f.Stop()
	defer close(gate)
	<-importing
	// Let the loop's 1 s ticker fire while the first import is blocked.
	time.Sleep(1100 * time.Millisecond)

	// Complete the first batch only; the second batch's first import blocks.
	for range 16 {
		gate <- struct{}{}
	}
	waitForCondition(t, 5*time.Second, "retry to the alternate while imports are still queued", func() bool {
		return len(callsTo(rec.snapshot(), b)) > 0
	})
	if got := f.QueuedLen(); got == 0 {
		t.Fatalf("QueuedLen = 0 when the alternate was asked, want imports still pending")
	}
	waitForFetchState(t, f, h, "in-flight")
	expectAnnouncers(t, f, h, b)
}
