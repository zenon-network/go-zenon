package libp2p

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// These tests cover how cutover dial hints (LUP-179, #43) interact with the
// PeerDB seed queue (LUP-174, #38) and with connection-direction gating
// (LUP-176, #40).

// heldLoopbackEndpoint listens on a loopback port and rejects every connection
// with an invalid multistream header, so dials fail fast with a protocol
// mismatch rather than EOF/ECONNRESET (avoiding simultaneous-open retries on
// the same loopback 4-tuple). release frees the port for a server that binds
// it later. It returns the endpoint as host:port and as a multiaddr.
func heldLoopbackEndpoint(t *testing.T) (listenAddr, multiaddr string, release func()) {
	t.Helper()
	holder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := holder.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				_ = conn.SetDeadline(time.Now().Add(200 * time.Millisecond))
				_, _ = conn.Write([]byte("\x07/bogus\n"))
				if tc, ok := conn.(*net.TCPConn); ok {
					_ = tc.CloseWrite()
					var sink [64]byte
					_, _ = tc.Read(sink[:])
				}
			}(c)
		}
	}()
	release = func() { _ = holder.Close() }
	t.Cleanup(release)
	return holder.Addr().String(), fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", holder.Addr().(*net.TCPAddr).Port), release
}

// LUP-179 with LUP-176: a hint is dropped only when a connection this node
// dialled verified the peer, because only then does PeerDB record the peer's
// address. When the hint dial instead rides a connection the peer opened to
// us, TouchInbound stores nothing, so the hint is the only place the address
// is kept and it must stay.
func TestLibp2pDialHintKeptWhenDialRidesInboundConn(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clk := common.NewMockClock(time.Unix(1_700_700_000, 0).UTC())

	// Hold C's future endpoint, so B's startup dial of the hint fails fast and C
	// can bind the endpoint later.
	cListen, cAddr, releaseEndpoint := heldLoopbackEndpoint(t)
	keyC := mustKey(t)
	pidC, err := PeerIDFromNodeID(keyC.NodeID())
	if err != nil {
		t.Fatal(err)
	}

	sessionsB := make(chan p2p.Peer, 16)
	srvB := startTestServer(ctx, t, ServerConfig{
		Key:               mustKey(t),
		Name:              "hint-keeper",
		Protocols:         []p2p.Protocol{admissionProto(sessionsB)},
		DialHints:         []string{cAddr + "/p2p/" + pidC.String()},
		MinConnectedPeers: 2,
		MaxPeers:          10,
		DisableDHT:        true,
		Clock:             clk,
		// maintainPeersOnce is driven by hand below.
		DialLoopInterval: time.Hour,
	})

	// 1. The startup dial fails and puts the hint into dial backoff.
	waitUntilWithin(t, "startup hint dial to fail", 5*time.Second, func() bool {
		_, cooling := srvB.dialCooldownFor(pidC)
		return cooling && !srvB.dialingFor(pidC)
	})

	// 2. C comes up late on the hinted endpoint and opens a bare libp2p
	//    connection to B (inbound on B) without an eth stream.
	releaseEndpoint()
	srvC := startTestServer(ctx, t, ServerConfig{
		Key:              keyC,
		Name:             "late-cutover-peer",
		ListenAddr:       cListen,
		DisableDHT:       true,
		DialLoopInterval: time.Hour, // C never dials on its own
	})
	if err := srvC.Host().Connect(ctx, mustAddrInfo(t, srvB.ListenAddr())); err != nil {
		t.Fatal(err)
	}
	requireConnsToC := func(label string, want network.Direction) {
		t.Helper()
		var conns []network.Conn
		waitUntilWithin(t, label+": a connection from B to C", 5*time.Second, func() bool {
			conns = srvB.Host().Network().ConnsToPeer(pidC)
			return len(conns) > 0
		})
		for _, c := range conns {
			if d := c.Stat().Direction; d != want {
				t.Fatalf("%s: B has a %v connection to C, want only %v", label, d, want)
			}
		}
	}
	requireConnsToC("before the hint retry", network.DirInbound)

	// 3. The maintain loop retries the hint. Host.Connect returns early on C's
	//    inbound connection and B's own eth stream rides it.
	clk.Advance(10 * time.Second) // past RandomDialBackoff(1) <= 6.5s
	srvB.maintainPeersOnce(ctx)
	if p := waitAdmitted(t, sessionsB, keyC.NodeID()); p.Inbound() {
		t.Fatal("setup: B admitted C on C's stream, want B's own stream over the inbound connection")
	}
	requireConnsToC("after the hint retry", network.DirInbound)

	if rec, ok := srvB.PeerDB().Get(pidC); ok {
		t.Fatalf("setup: PeerDB recorded C from a connection B did not dial: %+v", rec)
	}
	if got := dialHintIDs(srvB); len(got) != 1 || got[0] != pidC {
		t.Fatalf("dial hints = %v after the hint dial rode C's inbound connection, want [%s]: "+
			"PeerDB holds no address for C, so dropping the hint forgets the peer", got, pidC)
	}

	// 4. Control: once C's connection is gone, the kept hint is dialled for
	//    real. That verifies the endpoint, PeerDB records it and the hint goes.
	//    Close both ends directly: with SO_REUSEPORT + go-libp2p's SO_LINGER(0)
	//    on a recycled loopback 4-tuple (B previously dialed heldLoopbackEndpoint
	//    on C's port), macOS XNU can drop C's RST and leave B's half-open socket
	//    ESTABLISHED until StreamReadTimeout.
	if err := srvC.Host().Network().ClosePeer(srvB.PeerID()); err != nil {
		t.Fatal(err)
	}
	if err := srvB.Host().Network().ClosePeer(pidC); err != nil {
		t.Fatal(err)
	}
	waitUntilWithin(t, "C's inbound connection to close", 5*time.Second, func() bool {
		return srvB.PeerCount() == 0 && srvC.PeerCount() == 0 &&
			len(srvB.Host().Network().ConnsToPeer(pidC)) == 0
	})
	srvB.maintainPeersOnce(ctx)
	if p := waitAdmitted(t, sessionsB, keyC.NodeID()); p.Inbound() {
		t.Fatal("control: B admitted C inbound, want B's dialled connection")
	}
	requireConnsToC("after the dialled connection", network.DirOutbound)
	if got := dialHintIDs(srvB); len(got) != 0 {
		t.Fatalf("dial hints = %v after a dialled connection verified C, want none", got)
	}
	if rec, ok := srvB.PeerDB().Get(pidC); !ok || len(rec.Addrs) != 1 || rec.Addrs[0] != cAddr {
		t.Fatalf("PeerDB record of C after the dialled connection = (%+v, %v), want Addrs [%s]", rec, ok, cAddr)
	}
}

// LUP-179 with LUP-174: hints and PeerDB seeds alternate dial slots, seed
// first, and the seeds come from the seed queue. A hint slot must not consume
// or discard queued seeds, so every PeerDB origin is still dialed once before
// any is repeated. When one side has nothing eligible, the other takes the
// remaining slots.
func TestLibp2pMaintainAlternatesHintsWithQueuedSeeds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// A loopback port with no listener: every dial fails fast, so each tick's
	// attempts are recorded as failures before the next tick.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", ln.Addr().(*net.TCPAddr).Port)
	_ = ln.Close()

	const nHints = 3
	hintIDs := make([]peer.ID, nHints)
	hints := make([]string, nHints)
	for i := range hintIDs {
		hintIDs[i] = mustPeerID(t)
		hints[i] = deadAddr + "/p2p/" + hintIDs[i].String()
	}

	clk := common.NewMockClock(time.Unix(1_700_800_000, 0).UTC())
	// MinConnectedPeers = 3 makes the slot order visible in the counts: seed,
	// hint, seed dials two seeds and one hint, while hint, seed, hint would
	// dial one seed and two hints.
	srv := startTestServer(ctx, t, ServerConfig{
		Key:               mustKey(t),
		Name:              "hint-seed-slots",
		DialHints:         hints,
		DialHintTTL:       10_000 * time.Hour, // hints outlive every clock advance below
		MinConnectedPeers: 3,
		MaxPeers:          10,
		DisableDHT:        true,
		Clock:             clk,
		DialLoopInterval:  time.Hour, // the test drives maintainPeersOnce itself
	})
	db := srv.PeerDB()

	waitDialsIdle := func() {
		t.Helper()
		waitUntilWithin(t, "in-flight dials to finish", 15*time.Second, func() bool {
			srv.mu.RLock()
			defer srv.mu.RUnlock()
			return len(srv.dialingPeers) == 0
		})
	}
	originOf := make(map[peer.ID]string)
	seedFails := func() map[peer.ID]int {
		out := make(map[peer.ID]int, len(originOf))
		for id := range originOf {
			rec, ok := db.Get(id)
			if !ok {
				t.Fatalf("peer %s (%s) vanished from PeerDB", id, originOf[id])
			}
			out[id] = rec.FailCount
		}
		return out
	}
	hintDeadlines := func() [nHints]time.Time {
		var out [nHints]time.Time
		for i, id := range hintIDs {
			st, _ := srv.dialCooldownFor(id)
			out[i] = st.nextDialAt
		}
		return out
	}
	// tick runs one maintenance pass, waits for its dials to fail, and returns
	// the PeerDB origins and the hint indexes that received a dial attempt.
	tick := func() (seeds []string, hinted []int) {
		t.Helper()
		seedsBefore, hintsBefore := seedFails(), hintDeadlines()
		srv.maintainPeersOnce(ctx)
		waitDialsIdle()
		for id, fc := range seedFails() {
			if fc > seedsBefore[id] {
				seeds = append(seeds, originOf[id])
			}
		}
		sort.Strings(seeds)
		for i, at := range hintDeadlines() {
			if !at.Equal(hintsBefore[i]) {
				hinted = append(hinted, i)
			}
		}
		return seeds, hinted
	}
	queueLen := func() int {
		srv.maintMu.Lock()
		defer srv.maintMu.Unlock()
		return len(srv.seedQueue)
	}

	// Start dialed all three hints (the outbound target is 3).
	waitDialsIdle()
	if got := hintDeadlines(); got[0].IsZero() || got[1].IsZero() || got[2].IsZero() {
		t.Fatalf("setup: Start did not dial every hint: cooldowns %v", got)
	}

	// 1. PeerDB is empty: the hints take every slot.
	clk.Advance(2 * DialBackoffMax)
	if seeds, hinted := tick(); len(seeds) != 0 || !slices.Equal(hinted, []int{0, 1, 2}) {
		t.Fatalf("empty PeerDB: dialed seeds %v and hints %v, want no seed and hints [0 1 2]", seeds, hinted)
	}

	// 32 origin groups with one dead peer each, as in the LUP-174 test.
	all := fortyOrigins()
	origins := append(slices.Clone(all[:26]), all[34:]...)
	if len(origins) != 32 {
		t.Fatalf("fixture has %d origins, want 32", len(origins))
	}
	for _, o := range origins {
		id := mustPeerID(t)
		if _, _, err := db.Upsert(id, []string{deadAddr}, o); err != nil {
			t.Fatalf("Upsert(%s): %v", o, err)
		}
		originOf[id] = o
	}

	// 2. Every peer is dialable again before each tick. Each tick dials seed,
	//    hint, seed; the hint slot always goes to the first hint.
	attempts := make(map[string]int, len(origins))
	const ticks = 16 // 2 seeds per tick: 32 seed dials
	for i := range ticks {
		clk.Advance(2 * DialBackoffMax)
		seeds, hinted := tick()
		if len(seeds) != 2 || !slices.Equal(hinted, []int{0}) {
			t.Fatalf("tick %d: dialed seeds %v and hints %v, want 2 seeds and hint [0] (slots: seed, hint, seed)", i, seeds, hinted)
		}
		for _, o := range seeds {
			attempts[o]++
		}
		if i == 0 {
			// The batch holds max(2*3, 16) seeds and two were dialed. The hint
			// slot took nothing from the queue.
			if n := queueLen(); n != 14 {
				t.Fatalf("after first tick seedQueue holds %d seeds, want 14", n)
			}
		}
	}
	for _, o := range origins {
		if attempts[o] != 1 {
			t.Errorf("origin %s dialed %d times in %d seed dials, want exactly 1", o, attempts[o], 2*ticks)
		}
	}

	// 3. The clock holds, so each dialed peer stays in backoff. Hint 0 was
	//    dialed last tick: the hint slot moves to hint 1, then hint 2. With
	//    every hint in backoff, the seeds take all three slots.
	for i, want := range []struct {
		seeds  int
		hinted []int
	}{
		{seeds: 2, hinted: []int{1}},
		{seeds: 2, hinted: []int{2}},
		{seeds: 3, hinted: nil},
	} {
		seeds, hinted := tick()
		if len(seeds) != want.seeds || !slices.Equal(hinted, want.hinted) {
			t.Fatalf("held-clock tick %d: dialed seeds %v and hints %v, want %d seeds and hints %v",
				i, seeds, hinted, want.seeds, want.hinted)
		}
	}
}

// LUP-179 with LUP-174: a hint's dial target also carries the addresses PeerDB
// holds for that peer ID, so a stale hint endpoint cannot hide a live one.
// Seeds are drawn from the queue only as slots need them, so this merge must
// not depend on the hint's own seed being examined before its hint slot.
func TestLibp2pMaintainMergesPeerDBAddrsIntoHintDial(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clk := common.NewMockClock(time.Unix(1_700_900_000, 0).UTC())
	keyHint, keySeed := mustKey(t), mustKey(t)
	srvHint := startTestServer(ctx, t, ServerConfig{Key: keyHint, Name: "moved-hint", DisableDHT: true, DialLoopInterval: time.Hour})
	srvSeed := startTestServer(ctx, t, ServerConfig{Key: keySeed, Name: "seed", DisableDHT: true, DialLoopInterval: time.Hour})
	pidHint, pidSeed := srvHint.PeerID(), srvSeed.PeerID()
	liveHint := strings.Split(srvHint.ListenAddr(), "/p2p/")[0]
	liveSeed := strings.Split(srvSeed.ListenAddr(), "/p2p/")[0]

	srvB := startTestServer(ctx, t, ServerConfig{
		Key:               mustKey(t),
		Name:              "hint-merge",
		DialHints:         []string{closedLoopbackMultiaddr(t, pidHint)}, // stale cutover endpoint
		MinConnectedPeers: 2,
		MaxPeers:          10,
		DisableDHT:        true,
		Clock:             clk,
		// maintainPeersOnce is driven by hand below.
		DialLoopInterval: time.Hour,
	})

	// 1. The startup dial of the stale hint endpoint fails.
	waitUntilWithin(t, "startup hint dial to fail", 5*time.Second, func() bool {
		_, cooling := srvB.dialCooldownFor(pidHint)
		return cooling && !srvB.dialingFor(pidHint)
	})

	// 2. PeerDB holds the live endpoint of the hinted peer and of another seed
	//    in the same origin group. The other seed is seen later, so it sorts
	//    first and the queue reaches the hinted peer's own seed only after the
	//    first seed dial has handed a slot to the hint.
	const loopOrigin = "ipv4:127.0.0.0/16"
	db := srvB.PeerDB()
	if _, _, err := db.Upsert(pidHint, []string{liveHint}, loopOrigin); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	if _, _, err := db.Upsert(pidSeed, []string{liveSeed}, loopOrigin); err != nil {
		t.Fatal(err)
	}
	if seeds := db.Seeds(2); len(seeds) != 2 || seeds[0].ID != pidSeed || seeds[1].ID != pidHint {
		t.Fatalf("setup: Seeds order = %v, want the other seed before the hinted peer", seeds)
	}

	// 3. One tick: the seed slot dials the other seed, then the hint slot dials
	//    the hinted peer at its stale and its PeerDB address together.
	clk.Advance(10 * time.Second) // past RandomDialBackoff(1) <= 6.5s
	srvB.maintainPeersOnce(ctx)
	waitUntilWithin(t, "the seed and the hinted peer to connect", 5*time.Second, func() bool { return srvB.PeerCount() == 2 })
	for _, pi := range srvB.Peers() {
		want := liveSeed
		if pi.ID == keyHint.NodeID() {
			want = liveHint
		}
		if pi.Inbound || pi.RemoteAddr != want {
			t.Fatalf("peer %x: inbound=%v remote=%s, want outbound to %s", pi.ID[:4], pi.Inbound, pi.RemoteAddr, want)
		}
	}
	// The dialled connection verified the hinted peer, so its hint is dropped.
	if got := dialHintIDs(srvB); len(got) != 0 {
		t.Fatalf("dial hints = %v after a dialled connection verified the peer, want none", got)
	}
}

// LUP-179 with LUP-174: a queued seed whose peer ID is also a cutover hint is
// not dialed in the seed slot. Its PeerDB addresses join the hint's dial
// target instead, so a stale PeerDB address cannot claim the per-ID dial slot
// and hide the hint's live endpoint.
func TestLibp2pMaintainQueuedSeedJoinsHintDial(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clk := common.NewMockClock(time.Unix(1_701_000_000, 0).UTC())
	// Hold the peer's future endpoint, so the startup dial of the hint fails
	// although the hint names the endpoint the peer will listen on.
	peerListen, peerAddr, releaseEndpoint := heldLoopbackEndpoint(t)
	keyPeer := mustKey(t)
	pidPeer, err := PeerIDFromNodeID(keyPeer.NodeID())
	if err != nil {
		t.Fatal(err)
	}

	srvB := startTestServer(ctx, t, ServerConfig{
		Key:               mustKey(t),
		Name:              "seed-is-hint",
		DialHints:         []string{peerAddr + "/p2p/" + pidPeer.String()},
		MinConnectedPeers: 2,
		MaxPeers:          10,
		DisableDHT:        true,
		Clock:             clk,
		// maintainPeersOnce is driven by hand below.
		DialLoopInterval: time.Hour,
	})
	waitUntilWithin(t, "startup hint dial to fail", 5*time.Second, func() bool {
		_, cooling := srvB.dialCooldownFor(pidPeer)
		return cooling && !srvB.dialingFor(pidPeer)
	})

	// The peer comes up on the hinted endpoint. PeerDB only knows a stale one.
	releaseEndpoint()
	startTestServer(ctx, t, ServerConfig{Key: keyPeer, Name: "late-peer", ListenAddr: peerListen, DisableDHT: true, DialLoopInterval: time.Hour})
	staleAddr := strings.Split(closedLoopbackMultiaddr(t, pidPeer), "/p2p/")[0]
	if _, _, err := srvB.PeerDB().Upsert(pidPeer, []string{staleAddr}, "ipv4:127.0.0.0/16"); err != nil {
		t.Fatal(err)
	}
	// The startup dial left the hint address in the libp2p peerstore (TempAddrTTL).
	// Clear it as if that TTL had lapsed, so a dial reaches only the addresses of
	// its own dial target.
	srvB.Host().Peerstore().ClearAddrs(pidPeer)

	// The seed slot comes first and examines the peer's own seed. The peer must
	// still be reached, through the hint's live endpoint.
	clk.Advance(10 * time.Second) // past RandomDialBackoff(1) <= 6.5s
	srvB.maintainPeersOnce(ctx)
	waitUntilWithin(t, "the hinted peer to connect", 5*time.Second, func() bool {
		peers := srvB.Peers()
		return len(peers) == 1 && peers[0].ID == keyPeer.NodeID() && !peers[0].Inbound && peers[0].RemoteAddr == peerAddr
	})
}
