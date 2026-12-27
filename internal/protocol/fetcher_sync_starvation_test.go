package protocol_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-186 (#49) review, blocking: a BlocksMsg reply was offered to the Fetcher
// before the Downloader. The Fetcher took every momentum whose hash any peer
// had announced, so a peer that only announced the hashes a syncing node was
// about to download diverted the sync origin's replies. The Fetcher imported
// them, the Downloader never saw its own delivery, retried after BlockHardTTL,
// got ErrBatchInconclusive for a batch that was canonical by then, and
// disconnected the honest origin as DiscUselessPeer.
//
// The Downloader is now offered every reply first and keeps the momentums of
// its session; the Fetcher only sees the rest.

// syncedPair is a victim ProtocolManager at genesis and an honest one holding
// a longer chain, connected on demand over an in-memory "eth"/61 session.
type syncedPair struct {
	victimEnv, honestEnv *protoTestEnv
	victim, honest       *protocol.ProtocolManager
	chain                []*nom.DetailedMomentum // the honest chain above genesis
	hashes               []types.Hash

	// honestPeer is the honest node as the victim sees it: the victim's
	// Downloader disconnects this object when it drops its sync origin.
	honestPeer *memPeer
	conns      *common.TaskGroup
	closePipe  func()
}

func newSyncedPair(t *testing.T, chainLen int) *syncedPair {
	t.Helper()
	sp := &syncedPair{
		victimEnv: newProtoTestEnv(t, nil),
		honestEnv: newProtoTestEnv(t, nil),
	}
	t.Cleanup(sp.victimEnv.close)
	t.Cleanup(sp.honestEnv.close)
	for range chainLen {
		dm := sp.honestEnv.appendEmptyMomentum(t, 10)
		sp.chain = append(sp.chain, dm)
		sp.hashes = append(sp.hashes, dm.Momentum.Hash)
	}
	sp.victim = startRetryManager(t, sp.victimEnv, 0)
	t.Cleanup(sp.victim.Stop)
	sp.honest = startRetryManager(t, sp.honestEnv, 0)
	t.Cleanup(sp.honest.Stop)
	return sp
}

// connect starts the session between the two managers.
func (sp *syncedPair) connect(t *testing.T) {
	t.Helper()
	honestPeer, rwVictim, victimPeer, rwHonest, closePipe := newMemPipe(makeNodeID(7001), makeNodeID(7002))
	sp.honestPeer, sp.closePipe = honestPeer, closePipe
	sp.conns = common.NewTaskGroup(context.Background())
	sp.conns.Go(func(context.Context) { _ = sp.victim.HandlePeer(honestPeer, rwVictim) })
	sp.conns.Go(func(context.Context) { _ = sp.honest.HandlePeer(victimPeer, rwHonest) })
	t.Cleanup(func() {
		closePipe()
		sp.conns.Stop()
	})
}

func (sp *syncedPair) honestDisconnected() (bool, p2p.DiscReason) {
	sp.honestPeer.mu.Lock()
	defer sp.honestPeer.mu.Unlock()
	return sp.honestPeer.closed, sp.honestPeer.disc
}

// awaitFullSync waits until the victim holds the whole honest chain, and fails
// at once if the victim disconnects the honest origin on the way.
//
// The victim runs on a mock clock, so a session that is waiting for a reply it
// will never be given would wait forever. When the sync makes no progress for
// syncStallNudge of real time, the clock is moved past BlockHardTTL so the
// Downloader retries; a healthy sync never stalls that long.
func (sp *syncedPair) awaitFullSync(t *testing.T, within time.Duration) {
	t.Helper()
	const syncStallNudge = 10 * time.Second
	wantHeight, wantHash := sp.honestEnv.mp.Height(), sp.honestEnv.mp.Hash()
	deadline := time.Now().Add(within)
	lastHeight, lastProgress := sp.victimEnv.mp.Height(), time.Now()
	for {
		if gone, reason := sp.honestDisconnected(); gone {
			t.Fatalf("victim disconnected its honest sync origin (%v) at height %d of %d",
				reason, sp.victimEnv.mp.Height(), wantHeight)
		}
		height := sp.victimEnv.mp.Height()
		if height == wantHeight && sp.victimEnv.mp.Hash() == wantHash {
			return
		}
		if time.Now().After(deadline) {
			tracked, _ := sp.victim.Fetcher().AnnounceStateForTest()
			t.Fatalf("victim synced %d of %d momentums within %v (sync state %v, fetcher tracks %d hashes, %d queued)",
				height, wantHeight, within, sp.victim.SyncInfo().State,
				tracked, sp.victim.Fetcher().QueuedLen())
		}
		switch {
		case height != lastHeight:
			lastHeight, lastProgress = height, time.Now()
		case time.Since(lastProgress) > syncStallNudge:
			t.Logf("sync stalled at height %d of %d: moving the victim's clock past BlockHardTTL", height, wantHeight)
			sp.victimEnv.clock.Advance(protocol.BlockHardTTL)
			lastProgress = time.Now()
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// expectOriginKept lets every downloader and fetcher timeout pass on the
// victim's clock and requires the honest origin to stay connected, in good
// standing, with the chains still equal.
func (sp *syncedPair) expectOriginKept(t *testing.T) {
	t.Helper()
	for range 8 {
		sp.victimEnv.clock.Advance(protocol.BlockHardTTL)
		time.Sleep(60 * time.Millisecond) // a few sync-loop ticks
		if gone, reason := sp.honestDisconnected(); gone {
			t.Fatalf("victim disconnected its honest sync origin after syncing: %v", reason)
		}
	}
	if sp.victim.Downloader().IsUnproductive(sp.honestPeer.ID()) {
		t.Fatal("victim put its honest sync origin on unproductive backoff")
	}
	if got := sp.victim.PeerCount(); got < 1 {
		t.Fatalf("victim PeerCount = %d, want the honest origin still registered", got)
	}
	if sp.victimEnv.mp.Height() != sp.honestEnv.mp.Height() || sp.victimEnv.mp.Hash() != sp.honestEnv.mp.Hash() {
		t.Fatalf("victim head (%d, %s) != honest head (%d, %s)",
			sp.victimEnv.mp.Height(), sp.victimEnv.mp.Hash(), sp.honestEnv.mp.Height(), sp.honestEnv.mp.Hash())
	}
}

// The reviewed scenario, end to end: an attacker announces the next 256
// canonical hashes to a node that is about to sync from an honest
// ProtocolManager, and never serves them. Every reply of the honest origin
// must reach the victim's sync session and none of it the Fetcher, and the
// victim must sync the whole chain from the origin and keep it.
func TestProtocolManagerAnnouncedHashesDoNotStarveSync(t *testing.T) {
	const announced = protocol.FetcherMaxAnnouncesPerPeer
	sp := newSyncedPair(t, announced+44)
	fetcher := sp.victim.Fetcher()

	attacker := connectRawEthPeer(t, sp.victim, sp.victimEnv, makeNodeID(7003))
	defer attacker.disconnect()
	upcoming := sp.hashes[:announced]
	attacker.announce(t, upcoming...)
	// The victim asks the attacker for all of them; the attacker stays silent.
	attacker.expectGetBlocks(t, 5*time.Second, upcoming[:protocol.FetcherMaxRequestBatch]...)
	attacker.expectGetBlocks(t, 5*time.Second, upcoming[protocol.FetcherMaxRequestBatch:]...)
	waitForCondition(t, 5*time.Second, "every announced hash to be in flight to the attacker", func() bool {
		tracked, perPeer := fetcher.AnnounceStateForTest()
		if tracked != announced || perPeer[attacker.id] != announced {
			return false
		}
		state, _, ok := fetcher.FetchStateForTest(upcoming[announced-1])
		return ok && state == "in-flight"
	})

	// Hold the chain insert lock while the session downloads, so that nothing
	// can be imported yet and whoever was handed a momentum still holds it.
	sp.victimEnv.mp.AcquireInsert()
	importsHeld := true
	releaseImports := func() {
		if importsHeld {
			importsHeld = false
			sp.victimEnv.mp.ReleaseInsert()
		}
	}
	defer releaseImports()

	// Had the Fetcher been handed any momentum of the session, it would be
	// waiting in the Fetcher's import queue (all but the one being imported).
	expectNoneQueued := func() {
		t.Helper()
		if got := fetcher.QueuedLen(); got != 0 {
			t.Fatalf("the Fetcher was handed %d momentums of the sync session's replies", got+1)
		}
	}
	sp.connect(t)
	// The session takes every reply of its origin, and the Fetcher stops
	// fetching an announced hash as soon as the session holds its momentum.
	waitForCondition(t, 30*time.Second, "the sync session to take every announced momentum", func() bool {
		if gone, reason := sp.honestDisconnected(); gone {
			t.Fatalf("victim disconnected its honest sync origin while downloading: %v", reason)
		}
		expectNoneQueued()
		tracked, _ := fetcher.AnnounceStateForTest()
		return tracked == 0
	})
	expectNoneQueued()
	if _, perPeer := fetcher.AnnounceStateForTest(); len(perPeer) != 0 {
		t.Fatalf("%d peers are still charged for announced hashes the session took", len(perPeer))
	}
	if got := sp.victimEnv.mp.Height(); got != 1 {
		t.Fatalf("victim height = %d while imports are held, want 1", got)
	}

	releaseImports()
	sp.awaitFullSync(t, 60*time.Second)
	if tracked, _ := fetcher.AnnounceStateForTest(); tracked != 0 || fetcher.QueuedLen() != 0 {
		t.Fatalf("fetcher tracks %d hashes and queues %d momentums after the sync", tracked, fetcher.QueuedLen())
	}
	sp.expectOriginKept(t)
	attacker.expectNoGetBlocks(t)
}

// The honest peer is the sync origin and the announcer at once: while the
// victim syncs from it, it announces hashes of the same chain, so the victim's
// Fetcher and Downloader both ask it for the same momentums and its replies to
// either request carry hashes the other one wants. Whichever request a reply
// answers, the session must complete and the origin must be kept.
func TestProtocolManagerSyncsFromOriginThatAlsoAnnounces(t *testing.T) {
	for _, tc := range []struct {
		name string
		// pick returns the momentums the origin announces.
		pick func(chain []*nom.DetailedMomentum) []*nom.DetailedMomentum
	}{
		// The victim's Fetcher may win the race for the first momentums and
		// import them itself while the session downloads the same ones.
		{"the next momentums", func(c []*nom.DetailedMomentum) []*nom.DetailedMomentum { return c[:200] }},
		{"momentums further ahead", func(c []*nom.DetailedMomentum) []*nom.DetailedMomentum { return c[150:] }},
		{"the tip", func(c []*nom.DetailedMomentum) []*nom.DetailedMomentum { return c[len(c)-1:] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := newSyncedPair(t, 300)
			sp.connect(t)
			waitForCondition(t, 5*time.Second, "the session to be established", func() bool {
				return sp.honest.PeerCount() == 1 && sp.victim.PeerCount() == 1
			})
			for _, dm := range tc.pick(sp.chain) {
				sp.honest.BroadcastMomentum(dm, false)
			}
			sp.awaitFullSync(t, 60*time.Second)
			sp.expectOriginKept(t)
			// Whatever the Fetcher was still asking for is canonical now and is
			// dropped when its request expires; nothing may be left queued.
			waitForCondition(t, 5*time.Second, "the fetcher queue to drain", func() bool {
				return sp.victim.Fetcher().QueuedLen() == 0
			})
		})
	}
}

// Filter leaves the momentums the Downloader's session claimed alone: they are
// returned neither as requested nor as rest, the hashes stop being tracked,
// and they still count as answered for the request they were part of.
func TestFetcherFilterLeavesClaimedMomentumsToDownloader(t *testing.T) {
	claim := func(hs ...types.Hash) map[types.Hash]struct{} {
		m := make(map[types.Hash]struct{}, len(hs))
		for _, h := range hs {
			m[h] = struct{}{}
		}
		return m
	}

	t.Run("announced by another peer, delivered by the sync origin", func(t *testing.T) {
		e := newRetryFetcherEnv()
		e.setSynced(false)
		f, rec := e.f, e.rec
		hs, dms := e.chainOf(6, 620000, 0)
		attacker, origin := makeNodeID(6201), makeNodeID(6202)

		if n := f.Notify(attacker, hs[:4]); n != 4 {
			t.Fatalf("Notify(attacker) scheduled %d, want 4", n)
		}
		expectFetchCalls(t, rec, fetchCall{attacker, hs[:4]})

		// The origin's reply carries the session's momentums: the first three
		// announced ones, one the Fetcher never heard of (also the session's)
		// and one nobody claims.
		reply := []*nom.DetailedMomentum{dms[0], dms[1], dms[2], dms[4], dms[5]}
		requested, rest := f.Filter(origin, reply, claim(hs[0], hs[1], hs[2], hs[4]))
		expectMomentums(t, "requested", requested, nil)
		expectMomentums(t, "rest", rest, dms[5:])
		if got := f.QueuedLen(); got != 0 {
			t.Fatalf("QueuedLen = %d, want 0: the Fetcher took momentums of the sync session", got)
		}
		// The claimed hashes are no longer fetched; the unclaimed one still is.
		expectAnnounceState(t, f, 1, map[p2p.NodeID]int{attacker: 1})
		expectAnnouncers(t, f, hs[3], attacker)
		// Nothing was asked of anyone because of the reply.
		expectFetchCalls(t, rec)
	})

	t.Run("unclaimed announced momentums still reach the Fetcher", func(t *testing.T) {
		e := newRetryFetcherEnv()
		e.setSynced(false)
		f := e.f
		hs, dms := e.chainOf(4, 621000, 0)
		announcer := makeNodeID(6211)
		f.Notify(announcer, hs)

		// No session runs, or the session does not want them.
		for _, claimed := range []map[types.Hash]struct{}{nil, claim(makeHash(1))} {
			requested, rest := f.Filter(announcer, dms[:2], claimed)
			expectMomentums(t, "requested", requested, dms[:2])
			expectMomentums(t, "rest", rest, nil)
		}
	})

	t.Run("a claimed momentum counts as answered", func(t *testing.T) {
		e := newRetryFetcherEnv()
		f, rec := e.f, e.rec
		hs, dms := e.chainOf(5, 622000, 0)
		p, q := makeNodeID(6221), makeNodeID(6222)
		f.Notify(p, hs)
		f.Notify(q, hs)
		expectFetchCalls(t, rec, fetchCall{p, hs})

		// p answers the first three of five; the session keeps the third. The
		// reply reached hs[2], so only hs[3:] is asked from p again: hs[2] is
		// neither re-requested nor counted against p.
		requested, rest := f.Filter(p, dms[:3], claim(hs[2]))
		expectMomentums(t, "requested", requested, dms[:2])
		expectMomentums(t, "rest", rest, nil)
		expectFetchCalls(t, rec, fetchCall{p, hs[3:]})
		if _, _, ok := f.AnnouncersForTest(hs[2]); ok {
			t.Fatalf("%s still tracked after the sync session took it", hashLabel(hs[2]))
		}
		expectAnnouncers(t, f, hs[4], p, q)
		expectFetchState(t, f, hs[4], "in-flight", 2)
	})

	t.Run("claimed momentums are dropped from rest when nothing is tracked", func(t *testing.T) {
		e := newRetryFetcherEnv()
		_, dms := e.chainOf(3, 623000, 0)
		requested, rest := e.f.Filter(makeNodeID(6231), dms, claim(dms[1].Momentum.Hash))
		expectMomentums(t, "requested", requested, nil)
		expectMomentums(t, "rest", rest, []*nom.DetailedMomentum{dms[0], dms[2]})
	})
}

// claimTestSession runs a sync session against origin on its own goroutine
// and returns once the Downloader asked the origin for the session's first
// momentums. stop ends the session.
func claimTestSession(t *testing.T, dl *protocol.Downloader, origin *trackingSyncPeer) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = dl.SynchroniseWith(ctx, origin)
	}()
	stop = func() {
		cancel()
		<-done
	}
	deadline := time.Now().Add(5 * time.Second)
	for origin.blockReqCount() == 0 {
		if time.Now().After(deadline) {
			stop()
			t.Fatal("the session never requested its momentums")
		}
		time.Sleep(time.Millisecond)
	}
	return stop
}

// DeliverBlocksClaimed reports every momentum that belongs to the session,
// from whichever peer and whether or not it was already cached, and nothing
// else. The claim does not depend on the reply being taken: the session only
// caches what it asked the sender for (LUP-184), but a reply it ignores as
// unsolicited still names its momentums, so they stay out of the Fetcher.
func TestDownloaderClaimsSessionMomentums(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()
	chain := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 8, 10)
	stray := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 2, 7)

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		HasMomentum: func(h types.Hash) bool { return h == env.genesis.Hash },
		Clock:       env.clock,
	})
	origin := &trackingSyncPeer{
		id:         makeNodeID(6301),
		headHash:   chain[len(chain)-1].Momentum.Hash,
		headHeight: chain[len(chain)-1].Momentum.Height,
	}
	origin.onReqHashes = func(from, count uint64) error {
		var out []types.Hash
		for _, dm := range chain {
			if h := dm.Momentum.Height; h >= from && h < from+count {
				out = append(out, dm.Momentum.Hash)
			}
		}
		slices.Reverse(out) // newest first, as on the wire
		dl.DeliverHashes(origin.id, out)
		return nil
	}
	dl.RegisterPeer(origin)

	// No session: nothing is claimed.
	if added, claimed := dl.DeliverBlocksClaimed(origin.id, chain[:2]); added != 0 || claimed != nil {
		t.Fatalf("DeliverBlocksClaimed without a session = (%d, %v), want (0, nil)", added, claimed)
	}

	// The Downloader has no importer, so the session keeps what it caches.
	stop := claimTestSession(t, dl, origin)
	defer stop()

	expectClaim := func(what string, peer p2p.NodeID, blocks []*nom.DetailedMomentum, wantAdded int, want ...*nom.DetailedMomentum) {
		t.Helper()
		added, claimed := dl.DeliverBlocksClaimed(peer, blocks)
		if added != wantAdded {
			t.Fatalf("%s: added = %d, want %d", what, added, wantAdded)
		}
		if len(claimed) != len(want) {
			t.Fatalf("%s: claimed %d momentums, want %d", what, len(claimed), len(want))
		}
		for _, dm := range want {
			if _, ok := claimed[dm.Momentum.Hash]; !ok {
				t.Fatalf("%s: momentum at height %d not claimed", what, dm.Momentum.Height)
			}
		}
	}
	// A reply completes the request it answers, and the session asks the
	// origin again for what is still missing: wait for that request before
	// the next reply, which is unsolicited without it.
	awaitRequest := func(n int) {
		t.Helper()
		waitForCondition(t, 5*time.Second, fmt.Sprintf("block request %d to the origin", n), func() bool {
			return origin.blockReqCount() >= n
		})
	}

	other := makeNodeID(6302)
	expectClaim("session momentums from a peer that was not asked, next to strays", other,
		[]*nom.DetailedMomentum{chain[0], stray[0], chain[1], nil, stray[1]}, 0, chain[0], chain[1])
	expectClaim("session momentums from the origin", origin.id,
		[]*nom.DetailedMomentum{chain[1], chain[2]}, 2, chain[1], chain[2])
	awaitRequest(2)
	expectClaim("already cached momentums from the origin", origin.id,
		[]*nom.DetailedMomentum{chain[1], chain[2]}, 0, chain[1], chain[2])
	expectClaim("already cached momentums from a peer that was not asked", other,
		[]*nom.DetailedMomentum{chain[2]}, 0, chain[2])
	expectClaim("only strays", origin.id, stray, 0)

	// DeliverBlocks is the same delivery without the report.
	if added := dl.DeliverBlocks(origin.id, chain[3:5]); added != 2 {
		t.Fatalf("DeliverBlocks added %d, want 2", added)
	}
	awaitRequest(3)
	expectClaim("empty reply", origin.id, nil, 0)
}

// A momentum the session already handed to its importer is still the
// session's: a late copy of it must not reach another importer either.
func TestDownloaderClaimsMomentumsBeingImported(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()
	chain := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 6, 10)
	stray := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 1, 7)

	importing := make(chan int, 1)
	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		HasMomentum: func(h types.Hash) bool { return h == env.genesis.Hash },
		ImportBatch: func(ctx context.Context, _ protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			importing <- len(batch)
			<-ctx.Done() // the import never completes
			return protocol.ReorgOutcome{}, ctx.Err()
		},
		Clock: env.clock,
	})
	hashesByNum := make(map[uint64]types.Hash, len(chain))
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, len(chain))
	for _, dm := range chain {
		hashesByNum[dm.Momentum.Height] = dm.Momentum.Hash
		blocksByHash[dm.Momentum.Hash] = dm
	}
	origin := &mockSyncPeer{
		id:           makeNodeID(6351),
		headHash:     chain[len(chain)-1].Momentum.Hash,
		headHeight:   chain[len(chain)-1].Momentum.Height,
		hashesByNum:  hashesByNum,
		blocksByHash: blocksByHash,
		dl:           dl,
	}
	dl.RegisterPeer(origin)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = dl.SynchroniseWith(ctx, origin)
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case n := <-importing:
		if n != len(chain) {
			t.Fatalf("the session handed %d momentums to its importer, want %d", n, len(chain))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the session never started importing")
	}

	added, claimed := dl.DeliverBlocksClaimed(makeNodeID(6352), []*nom.DetailedMomentum{chain[0], stray[0], chain[5]})
	if added != 0 {
		t.Fatalf("added = %d, want 0: the momentums are being imported already", added)
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed %d momentums, want the 2 being imported", len(claimed))
	}
	for _, dm := range []*nom.DetailedMomentum{chain[0], chain[5]} {
		if _, ok := claimed[dm.Momentum.Hash]; !ok {
			t.Fatalf("momentum at height %d, being imported by the session, was not claimed", dm.Momentum.Height)
		}
	}
}

// A batch that became canonical while the session held it (the Fetcher
// imported the same momentums from an announcement or gossip) is not held
// against the origin. A batch that is inconclusive for any other reason still
// drops it.
//
// Two guards keep the origin. ReorgManager reports such a batch as
// ErrBatchAlreadyCanonical, which the session counts as completed progress
// (LUP-184). An importer that reports it as a bare ErrBatchInconclusive is
// covered by the session's own check that every hash of the batch is
// canonical, which ends the session without a penalty (LUP-186).
func TestDownloaderKeepsOriginWhenBatchBecameCanonical(t *testing.T) {
	type outcome struct {
		err        error
		dropped    bool
		reason     p2p.DiscReason
		backedOff  bool
		height     uint64
		importerIn int32
	}
	type importerVerdict int
	const (
		// The batch is not canonical and the importer calls it inconclusive.
		notCanonical importerVerdict = iota
		// The batch became canonical; the importer returns ReorgManager's verdict.
		canonicalClassified
		// The batch became canonical; the importer returns a bare ErrBatchInconclusive.
		canonicalUnclassified
	)
	run := func(t *testing.T, verdict importerVerdict) outcome {
		importedMeanwhile := verdict != notCanonical
		env := newProtoTestEnv(t, nil)
		defer env.close()
		chain := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 12, 10)
		rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
			MomentumPool: env.mp,
			NomStore:     env.nomStore,
			MomentumVM:   env.mvm,
			Params:       env.params,
			Clock:        env.clock,

			SealVerifier: nopSealVerifier{},
		})
		if err != nil {
			t.Fatalf("NewReorgManager: %v", err)
		}

		gossiper := makeNodeID(6402)
		var imports atomic.Int32
		var dropMu sync.Mutex
		var dropped []p2p.NodeID
		dl := protocol.NewDownloader(protocol.DownloaderConfig{
			CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
			HasMomentum: func(h types.Hash) bool {
				ms, rel := env.mp.GetFrontierMomentumStore()
				if ms == nil {
					return false
				}
				defer rel()
				m, err := ms.ByHash(h)
				return err == nil && m != nil
			},
			ImportBatch: func(ctx context.Context, attr protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
				imports.Add(1)
				if !importedMeanwhile {
					// Inconclusive, and the batch is not canonical.
					return protocol.ReorgOutcome{}, protocol.ErrBatchInconclusive
				}
				// The Fetcher imports the same momentums first, one by one,
				// as it does for a run announced on top of the head.
				for _, dm := range batch {
					if _, err := rm.ApplyBatch(ctx, gossiper, []*nom.DetailedMomentum{dm}); err != nil {
						t.Errorf("fetcher-side import of height %d: %v", dm.Momentum.Height, err)
					}
				}
				out, err := rm.ApplyAttributedBatch(ctx, attr, batch)
				if !errors.Is(err, protocol.ErrBatchAlreadyCanonical) {
					t.Errorf("import of the canonical batch = %v, want ErrBatchAlreadyCanonical", err)
				}
				if verdict == canonicalUnclassified {
					return protocol.ReorgOutcome{}, protocol.ErrBatchInconclusive
				}
				return out, err
			},
			OnDropPeer: func(id p2p.NodeID, _ p2p.DiscReason) {
				dropMu.Lock()
				dropped = append(dropped, id)
				dropMu.Unlock()
			},
			Quarantine: rm.Quarantine(),
			Clock:      env.clock,
		})

		hashesByNum := make(map[uint64]types.Hash, len(chain))
		blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, len(chain))
		for _, dm := range chain {
			hashesByNum[dm.Momentum.Height] = dm.Momentum.Hash
			blocksByHash[dm.Momentum.Hash] = dm
		}
		origin := &mockSyncPeer{
			id:           makeNodeID(6401),
			headHash:     chain[len(chain)-1].Momentum.Hash,
			headHeight:   chain[len(chain)-1].Momentum.Height,
			hashesByNum:  hashesByNum,
			blocksByHash: blocksByHash,
			dl:           dl,
		}
		dl.RegisterPeer(origin)
		// A second peer, so that a dropped origin would also be backed off.
		dl.RegisterPeer(&mockSyncPeer{id: makeNodeID(6403), headHeight: 1, dl: dl})

		out := outcome{err: dl.SynchroniseWith(context.Background(), origin)}
		out.dropped, out.reason = origin.isDisconnected()
		out.backedOff = dl.IsUnproductive(origin.id)
		out.height = env.mp.Height()
		out.importerIn = imports.Load()
		dropMu.Lock()
		defer dropMu.Unlock()
		if out.dropped != (len(dropped) == 1) {
			t.Fatalf("origin disconnected = %v but OnDropPeer ran %d times", out.dropped, len(dropped))
		}

		if importedMeanwhile {
			// The chain is whole, so the next session has nothing left to do.
			if err := dl.SynchroniseWith(context.Background(), origin); err != nil {
				t.Fatalf("next session after the canonical batch = %v, want nil", err)
			}
		}
		return out
	}

	expectOriginKept := func(t *testing.T, out outcome) {
		t.Helper()
		if errors.Is(out.err, protocol.ErrSyncOriginRejected) || errors.Is(out.err, protocol.ErrSyncPeerRejected) {
			t.Fatalf("session error = %v: a peer was judged rejected", out.err)
		}
		if out.dropped || out.backedOff {
			t.Fatalf("honest origin disconnected=%v (%v) backedOff=%v for a batch the node already holds",
				out.dropped, out.reason, out.backedOff)
		}
		if out.height != 13 || out.importerIn != 1 {
			t.Fatalf("height = %d after %d imports, want 13 after 1", out.height, out.importerIn)
		}
	}

	t.Run("imported by the fetcher meanwhile", func(t *testing.T) {
		out := run(t, canonicalClassified)
		if out.err != nil {
			t.Fatalf("session error = %v, want nil: an already canonical batch is completed progress", out.err)
		}
		expectOriginKept(t, out)
	})

	t.Run("imported by the fetcher meanwhile, importer reports inconclusive", func(t *testing.T) {
		out := run(t, canonicalUnclassified)
		if !errors.Is(out.err, protocol.ErrBatchInconclusive) {
			t.Fatalf("session error = %v, want ErrBatchInconclusive", out.err)
		}
		expectOriginKept(t, out)
	})

	t.Run("inconclusive and not canonical", func(t *testing.T) {
		out := run(t, notCanonical)
		if !errors.Is(out.err, protocol.ErrSyncOriginRejected) || !errors.Is(out.err, protocol.ErrBatchInconclusive) {
			t.Fatalf("session error = %v, want ErrSyncOriginRejected wrapping ErrBatchInconclusive", out.err)
		}
		if !out.dropped || out.reason != p2p.DiscUselessPeer || !out.backedOff {
			t.Fatalf("origin disconnected=%v (%v) backedOff=%v, want dropped as DiscUselessPeer and backed off",
				out.dropped, out.reason, out.backedOff)
		}
		if out.height != 1 {
			t.Fatalf("height = %d, want 1", out.height)
		}
	})
}
