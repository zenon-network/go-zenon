package legacy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// LUP-177 / #41 regression tests: inbound handshake admission must not let idle
// or trickling TCP clients from one source exhaust the pending pool.

// fakeOriginListener rewrites each accepted connection's remote IP so loopback
// tests can model distinct public source hosts.
type fakeOriginListener struct {
	net.Listener
	assign   func(n int) net.IP
	accepted atomic.Int64
}

func (l *fakeOriginListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	n := int(l.accepted.Add(1)) - 1
	ip := l.assign(n)
	if ip == nil {
		return c, nil
	}
	port := 0
	if ta, ok := c.RemoteAddr().(*net.TCPAddr); ok {
		port = ta.Port
	}
	return &fakeOriginConn{Conn: c, remote: &net.TCPAddr{IP: ip, Port: port}}, nil
}

type fakeOriginConn struct {
	net.Conn
	remote net.Addr
}

func (c *fakeOriginConn) RemoteAddr() net.Addr { return c.remote }

// pendingState is a consistent snapshot of the inbound admission accounting.
type pendingState struct {
	inUse       int            // pending handshake slots held
	queued      int            // accepted connections waiting for a slot
	handshaking int            // connections inside setupConn's handshake
	byIP        map[string]int // per-origin reservations (running + queued)
}

func (p pendingState) idle() bool {
	return p.inUse == 0 && p.queued == 0 && p.handshaking == 0 && len(p.byIP) == 0
}

func (s *LegacyServer) pendingSnapshot() pendingState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	byIP := make(map[string]int, len(s.pendingByIP))
	for k, v := range s.pendingByIP {
		byIP[k] = v
	}
	return pendingState{
		inUse:       len(s.pendingSem),
		queued:      len(s.queued),
		handshaking: len(s.handshaking),
		byIP:        byIP,
	}
}

// distinctOrigins gives every accepted connection its own public source IP.
func distinctOrigins(ln net.Listener) net.Listener {
	return &fakeOriginListener{Listener: ln, assign: func(n int) net.IP {
		return net.IPv4(198, 51, 100, byte(1+n%250)).To4()
	}}
}

func admissionHoldProto() p2p.Protocol {
	return p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			_, err := rw.ReadMsg()
			return err
		},
	}
}

func startAdmissionServer(t *testing.T, ctx context.Context, cfg ServerConfig, hook func(net.Listener) net.Listener) *LegacyServer {
	t.Helper()
	if cfg.Key == nil {
		cfg.Key = mustKey(t)
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	if len(cfg.Protocols) == 0 {
		cfg.Protocols = []p2p.Protocol{admissionHoldProto()}
	}
	cfg.NoDiscovery = true
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.listenerHook = hook
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	return s
}

func waitUntil(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", timeout, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func dialIdle(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// closeWatch records when the server closed a client connection. Any bytes the
// server sends first (e.g. its base protocol handshake frame) are discarded.
type closeWatch struct {
	done    chan struct{}
	elapsed time.Duration // since start; -1 if still open after max
}

func watchServerClose(c net.Conn, start time.Time, max time.Duration) *closeWatch {
	w := &closeWatch{done: make(chan struct{})}
	go func() {
		defer close(w.done)
		_ = c.SetReadDeadline(start.Add(max))
		_, err := io.Copy(io.Discard, c)
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			w.elapsed = -1
			return
		}
		w.elapsed = time.Since(start)
	}()
	return w
}

func (w *closeWatch) closedByServer() bool {
	select {
	case <-w.done:
		return w.elapsed >= 0
	default:
		return false
	}
}

func (w *closeWatch) wait() time.Duration {
	<-w.done
	return w.elapsed
}

func countClosed(ws []*closeWatch) int {
	n := 0
	for _, w := range ws {
		if w.closedByServer() {
			n++
		}
	}
	return n
}

// rawInboundHandshake completes the RLPx + base protocol handshake against addr
// as cliKey and returns the first frame the server sends. It does not use t, so
// it may run off the test goroutine.
func rawInboundHandshake(addr string, cliKey *p2p.PrivateKey, targetID p2p.NodeID) (p2p.Msg, net.Conn, error) {
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return p2p.Msg{}, nil, err
	}
	rc, err := DoEncHandshakeClient(conn, cliKey, targetID)
	if err != nil {
		return p2p.Msg{}, conn, err
	}
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- rc.WriteMsg(p2p.Msg{
			Code: p2p.HandshakeMsgCode,
			Payload: p2p.EncodeProtoHandshake(p2p.ProtoHandshake{
				Version:    p2p.BaseProtocolVersion,
				Name:       "raw-legit",
				Caps:       []p2p.Cap{{Name: "eth", Version: 61}},
				ListenPort: 35995,
				ID:         cliKey.NodeID(),
			}),
		})
	}()
	first, err := rc.ReadMsg()
	if werr := <-writeDone; err == nil {
		err = werr
	}
	return first, conn, err
}

// (a) Ten idle sockets from one public IP must not stop peers on other IPs from
// completing inbound handshakes, and the idle sockets must be cut at the 5s
// total handshake deadline (was 20s + 30s, with all legit inbound dropped).
func TestLegacyInboundIdleSocketsFromOneIPCannotStarveOtherPeers(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const attackerSockets = 10
	attackerIP := net.IPv4(203, 0, 113, 66).To4()
	var attackPhase atomic.Bool
	attackPhase.Store(true)
	var fl *fakeOriginListener
	hook := func(ln net.Listener) net.Listener {
		fl = &fakeOriginListener{Listener: ln, assign: func(n int) net.IP {
			if attackPhase.Load() {
				return attackerIP
			}
			return net.IPv4(198, 51, 100, byte(1+n%250)).To4()
		}}
		return fl
	}
	srv := startAdmissionServer(t, ctx, ServerConfig{
		MaxPendingPeers: p2p.DefaultMaxPendingPeers, // 10, the shipped default
	}, hook)
	if srv.cfg.HandshakeTimeout != RLPxHandshakeTimeout || RLPxHandshakeTimeout != 5*time.Second {
		t.Fatalf("default handshake budget = %v (const %v), want 5s", srv.cfg.HandshakeTimeout, RLPxHandshakeTimeout)
	}

	start := time.Now()
	watches := make([]*closeWatch, attackerSockets)
	for i := range watches {
		watches[i] = watchServerClose(dialIdle(t, srv.ListenAddr()), start, 15*time.Second)
	}
	waitUntil(t, 3*time.Second, "attacker sockets accepted", func() bool {
		return fl.accepted.Load() >= attackerSockets
	})

	// Only DefaultLegacyMaxPendingPerIP sockets may occupy pending slots; the
	// rest are closed straight away.
	const overCap = attackerSockets - DefaultLegacyMaxPendingPerIP
	waitUntil(t, 2*time.Second, "over-cap attacker sockets closed", func() bool {
		return countClosed(watches) >= overCap
	})
	time.Sleep(200 * time.Millisecond)
	if n := countClosed(watches); n != overCap {
		t.Fatalf("attacker sockets closed immediately = %d, want %d", n, overCap)
	}
	var held []*closeWatch
	for _, w := range watches {
		if !w.closedByServer() {
			held = append(held, w)
		}
	}
	if ps := srv.pendingSnapshot(); ps.inUse != DefaultLegacyMaxPendingPerIP || ps.queued != 0 ||
		ps.byIP[attackerIP.String()] != DefaultLegacyMaxPendingPerIP || len(ps.byIP) != 1 {
		t.Fatalf("pending after attack: %+v", ps)
	}

	// Legitimate peers from other public IPs complete their handshakes while the
	// attacker's sockets are still idle (well inside the 5s budget).
	attackPhase.Store(false)
	const legit = 3
	for i := 0; i < legit; i++ {
		p := startAdmissionServer(t, ctx, ServerConfig{}, nil)
		if err := p.AddPeer(srv.SelfEnode()); err != nil {
			t.Fatal(err)
		}
	}
	// Admitted peers release their pending slot; only the attacker's remain.
	// Peer count and slot release are polled together: onAdmitted runs just
	// after the peer is registered, so checking them one after the other races.
	waitUntil(t, 3*time.Second, "legit inbound peers admitted with their slots released", func() bool {
		ps := srv.pendingSnapshot()
		return srv.PeerCount() == legit && ps.inUse == DefaultLegacyMaxPendingPerIP && ps.queued == 0 &&
			len(ps.byIP) == 1 && ps.byIP[attackerIP.String()] == DefaultLegacyMaxPendingPerIP
	})
	if elapsed := time.Since(start); elapsed >= RLPxHandshakeTimeout {
		t.Fatalf("legit peers needed %v, i.e. they waited for the attacker's slots to expire", elapsed)
	}
	for _, pi := range srv.Peers() {
		if !pi.Inbound || !strings.HasPrefix(pi.RemoteAddr, "198.51.100.") {
			t.Fatalf("unexpected inbound peer %+v (expected non-exempt public source)", pi)
		}
	}

	if n := countClosed(held); n != 0 {
		t.Fatalf("%d held attacker sockets closed before the handshake deadline", n)
	}

	// The held idle sockets are closed by the 5s total handshake deadline.
	for _, w := range held {
		d := w.wait()
		if d < 0 {
			t.Fatal("held idle socket was never closed")
		}
		if d < RLPxHandshakeTimeout-100*time.Millisecond || d > RLPxHandshakeTimeout+3*time.Second {
			t.Fatalf("held idle socket closed after %v, want ~%v", d, RLPxHandshakeTimeout)
		}
	}
	waitUntil(t, 2*time.Second, "pending slots released", func() bool { return srv.pendingSnapshot().idle() })

	// No leaked per-IP accounting: the same source gets its full share again.
	attackPhase.Store(true)
	before := fl.accepted.Load()
	again := []*closeWatch{
		watchServerClose(dialIdle(t, srv.ListenAddr()), time.Now(), 10*time.Second),
		watchServerClose(dialIdle(t, srv.ListenAddr()), time.Now(), 10*time.Second),
	}
	waitUntil(t, 3*time.Second, "re-dials accepted", func() bool { return fl.accepted.Load() >= before+2 })
	waitUntil(t, 2*time.Second, "attacker re-admitted", func() bool {
		ps := srv.pendingSnapshot()
		return ps.inUse == 2 && ps.byIP[attackerIP.String()] == 2
	})
	if countClosed(again) != 0 {
		t.Fatal("re-dialed socket closed although its source was back under the cap")
	}
	if srv.PeerCount() != legit {
		t.Fatalf("legit peers dropped: PeerCount=%d", srv.PeerCount())
	}
}

// (b) Idle, trickling and post-ECIES-stalled clients are all cut at the total
// handshake deadline, release every slot, and leave no goroutines behind.
// Not parallel so the goroutine count is stable.
func TestLegacyInboundHandshakeDeadlineBoundsSlowPeersWithoutLeaks(t *testing.T) {
	baseline := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const hsTimeout = 600 * time.Millisecond
	srvKey := mustKey(t)
	srv := startAdmissionServer(t, ctx, ServerConfig{
		Key:                  srvKey,
		HandshakeTimeout:     hsTimeout,
		MaxPendingPeers:      10,
		MaxPendingPerIP:      4,
		EnforceLoopbackIPCap: true, // count 127.0.0.1 like a public source
	}, nil)
	addr := srv.ListenAddr()

	// 1. Fully idle socket.
	start := time.Now()
	idle := watchServerClose(dialIdle(t, addr), start, 10*time.Second)

	// 2. Trickler: one byte of a would-be authMsg every 50ms.
	tc := dialIdle(t, addr)
	trickleDone := make(chan struct{})
	go func() {
		defer close(trickleDone)
		for i := 0; i < authWireLen; i++ {
			if _, err := tc.Write([]byte{0x04}); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	trickle := watchServerClose(tc, start, 10*time.Second)

	// 3. Completes the ECIES handshake, then never sends the base protocol
	// handshake (previously held for a further 30s read timeout).
	sc := dialIdle(t, addr)
	if _, err := DoEncHandshakeClient(sc, mustKey(t), srvKey.NodeID()); err != nil {
		t.Fatalf("stalled client ECIES handshake: %v", err)
	}
	stalled := watchServerClose(sc, start, 10*time.Second)

	waitUntil(t, time.Second, "slow clients pending", func() bool { return srv.pendingSnapshot().inUse == 3 })
	for name, w := range map[string]*closeWatch{"idle": idle, "trickle": trickle, "stalled-proto": stalled} {
		d := w.wait()
		if d < 0 {
			t.Fatalf("%s client never closed by server", name)
		}
		if d < hsTimeout-50*time.Millisecond || d > hsTimeout+2*time.Second {
			t.Fatalf("%s client closed after %v, want ~%v total handshake budget", name, d, hsTimeout)
		}
	}
	<-trickleDone
	waitUntil(t, 2*time.Second, "slots released", func() bool { return srv.pendingSnapshot().idle() })

	// A real peer still handshakes in well under the budget and then releases
	// its pending slot even though its session stays open.
	peer := startAdmissionServer(t, ctx, ServerConfig{}, nil)
	if err := peer.AddPeer(srv.SelfEnode()); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, "legit peer admitted with its slot released", func() bool {
		return srv.PeerCount() == 1 && srv.pendingSnapshot().idle()
	})
	// Session outlives the handshake budget once SetHandshakeComplete lifts it.
	time.Sleep(hsTimeout + 200*time.Millisecond)
	if srv.PeerCount() != 1 || peer.PeerCount() != 1 {
		t.Fatalf("admitted session dropped after handshake budget: (%d, %d)", srv.PeerCount(), peer.PeerCount())
	}

	if err := peer.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := srv.Stop(); err != nil {
		t.Fatal(err)
	}
	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > baseline && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > baseline {
		var buf bytes.Buffer
		_ = pprof.Lookup("goroutine").WriteTo(&buf, 1)
		t.Fatalf("goroutine leak: %d running after Stop, baseline %d\n%s", n, baseline, buf.String())
	}
}

// Loopback sources (single-host devnets and tests) are exempt from the per-IP
// pending cap, and admitted peers never keep holding pending slots.
func TestLegacyInboundLoopbackExemptAndAdmittedPeersReleaseSlots(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := startAdmissionServer(t, ctx, ServerConfig{MaxPendingPeers: 8}, nil)
	if srv.maxPendingPerIP != DefaultLegacyMaxPendingPerIP {
		t.Fatalf("maxPendingPerIP = %d, want %d", srv.maxPendingPerIP, DefaultLegacyMaxPendingPerIP)
	}

	// More idle loopback sockets than the per-IP cap: all admitted (exempt).
	const idleN = 5
	start := time.Now()
	idle := make([]net.Conn, idleN)
	for i := range idle {
		idle[i] = dialIdle(t, srv.ListenAddr())
	}
	waitUntil(t, 2*time.Second, "exempt idle sockets pending", func() bool { return srv.pendingSnapshot().inUse == idleN })
	if ps := srv.pendingSnapshot(); len(ps.byIP) != 0 {
		t.Fatalf("exempt loopback sources were counted: %v", ps.byIP)
	}

	// 6 loopback peers dial concurrently through the 3 remaining slots. Before
	// the fix, admitted peers held their slot for the whole session, so only 3
	// could ever connect.
	const peersN = 6
	for i := 0; i < peersN; i++ {
		p := startAdmissionServer(t, ctx, ServerConfig{}, nil)
		if err := p.AddPeer(srv.SelfEnode()); err != nil {
			t.Fatal(err)
		}
	}
	// Polled together, since onAdmitted releases the slot just after the peer
	// is registered: only the idle sockets may still hold slots.
	waitUntil(t, 4*time.Second, "loopback peers admitted with their slots released", func() bool {
		ps := srv.pendingSnapshot()
		return srv.PeerCount() == peersN && ps.inUse == idleN && ps.queued == 0
	})
	if time.Since(start) >= RLPxHandshakeTimeout {
		t.Fatalf("loopback peers only connected after the idle sockets expired")
	}

	for _, c := range idle {
		_ = c.Close()
	}
	waitUntil(t, 2*time.Second, "slots released after idle close", func() bool { return srv.pendingSnapshot().idle() })
	if srv.PeerCount() != peersN {
		t.Fatalf("PeerCount = %d, want %d", srv.PeerCount(), peersN)
	}
}

// When every global slot is busy, a new connection waits in the bounded queue
// (go-zenon listenLoop parity) instead of being dropped, and completes its
// handshake as soon as a slot frees up.
func TestLegacyInboundQueuesForPendingSlotInsteadOfDropping(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const hsTimeout = 3 * time.Second
	srv := startAdmissionServer(t, ctx, ServerConfig{
		MaxPendingPeers:  2,
		HandshakeTimeout: hsTimeout,
	}, distinctOrigins)
	if srv.maxPendingPerIP != 1 || srv.maxQueued != 2 {
		t.Fatalf("maxPendingPerIP=%d maxQueued=%d, want clamp to MaxPendingPeers/2 = 1 and queue = MaxPendingPeers = 2",
			srv.maxPendingPerIP, srv.maxQueued)
	}
	holder := dialIdle(t, srv.ListenAddr())
	dialIdle(t, srv.ListenAddr())
	waitUntil(t, 2*time.Second, "global pending pool full", func() bool { return srv.pendingSnapshot().inUse == 2 })

	type result struct {
		first p2p.Msg
		conn  net.Conn
		err   error
	}
	resCh := make(chan result, 1)
	cliKey := mustKey(t)
	go func() {
		first, conn, err := rawInboundHandshake(srv.ListenAddr(), cliKey, srv.SelfID())
		resCh <- result{first, conn, err}
	}()
	waitUntil(t, 2*time.Second, "third connection queued", func() bool {
		ps := srv.pendingSnapshot()
		return ps.inUse == 2 && ps.queued == 1 && len(ps.byIP) == 3
	})
	time.Sleep(200 * time.Millisecond)
	select {
	case r := <-resCh:
		t.Fatalf("queued handshake ended while both slots were busy: %v", r.err)
	default:
	}

	// Free one slot: the queued connection takes it and completes the handshake.
	_ = holder.Close()
	var r result
	select {
	case r = <-resCh:
	case <-time.After(hsTimeout + 2*time.Second):
		t.Fatal("queued handshake never completed after a slot was freed")
	}
	if r.conn != nil {
		defer r.conn.Close()
	}
	if r.err != nil {
		t.Fatalf("queued inbound handshake failed: %v (connection dropped instead of waiting for a slot)", r.err)
	}
	if r.first.Code != p2p.HandshakeMsgCode {
		t.Fatalf("first frame code 0x%x, want handshake", r.first.Code)
	}
	waitUntil(t, 2*time.Second, "queued peer admitted with its slot released", func() bool {
		ps := srv.pendingSnapshot()
		return srv.PeerCount() == 1 && ps.inUse == 1 && ps.queued == 0 && len(ps.byIP) == 1
	})
}

// Stop closes connections queued for a pending slot and is not held up by them
// or by the accept loop.
func TestLegacyInboundStopWithConnectionQueuedForSlot(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := startAdmissionServer(t, ctx, ServerConfig{MaxPendingPeers: 2}, distinctOrigins)
	start := time.Now()
	var watches []*closeWatch
	for i := 0; i < 3; i++ {
		watches = append(watches, watchServerClose(dialIdle(t, srv.ListenAddr()), start, 3*time.Second))
	}
	// Three distinct origins reserved: two running handshakes and one waiting.
	waitUntil(t, 2*time.Second, "2 active + 1 queued origin reservations", func() bool {
		ps := srv.pendingSnapshot()
		return ps.inUse == 2 && ps.queued == 1 && len(ps.byIP) == 3
	})

	stopped := make(chan error, 1)
	go func() { stopped <- srv.Stop() }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return with a connection queued for a pending slot")
	}
	for i, w := range watches {
		if d := w.wait(); d < 0 {
			t.Fatalf("client %d was not closed by Stop", i)
		}
	}
	if ps := srv.pendingSnapshot(); !ps.idle() {
		t.Fatalf("admission state not released after Stop: %+v", ps)
	}
}

// The accept loop never blocks on handshake capacity: with every pending slot
// busy, a connection from an origin already at its cap, or one that finds the
// wait queue full, is closed at once instead of sitting in the kernel backlog.
// A queued connection's handshake budget counts from Accept, not from when it
// gets a slot.
func TestLegacyInboundAcceptLoopNeverBlocksWhenPoolSaturated(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ip := func(last byte) net.IP { return net.IPv4(198, 51, 100, last).To4() }
	// Accept order: A and B fill both slots, C and D queue, then A again (at
	// its per-origin cap) and E (queue full).
	order := []net.IP{ip(1), ip(2), ip(3), ip(4), ip(1), ip(5)}
	var fl *fakeOriginListener
	hook := func(ln net.Listener) net.Listener {
		fl = &fakeOriginListener{Listener: ln, assign: func(n int) net.IP {
			if n < len(order) {
				return order[n]
			}
			return ip(200)
		}}
		return fl
	}
	const hsTimeout = 2 * time.Second
	srv := startAdmissionServer(t, ctx, ServerConfig{MaxPendingPeers: 2, HandshakeTimeout: hsTimeout}, hook)

	dial := func(n int64) (*closeWatch, time.Time) {
		t.Helper()
		start := time.Now()
		w := watchServerClose(dialIdle(t, srv.ListenAddr()), start, 3*hsTimeout)
		waitUntil(t, time.Second, "connection accepted", func() bool { return fl.accepted.Load() >= n })
		return w, start
	}
	a, _ := dial(1)
	b, _ := dial(2)
	waitUntil(t, time.Second, "both slots busy", func() bool { return srv.pendingSnapshot().inUse == 2 })
	c, _ := dial(3)
	d, _ := dial(4)
	waitUntil(t, time.Second, "C and D queued", func() bool {
		ps := srv.pendingSnapshot()
		return ps.inUse == 2 && ps.queued == 2 && len(ps.byIP) == 4
	})

	const immediate = 500 * time.Millisecond
	a2, _ := dial(5)
	if el := a2.wait(); el < 0 || el > immediate {
		t.Fatalf("over-cap origin closed after %v with the pool saturated, want < %v", el, immediate)
	}
	e, _ := dial(6)
	if el := e.wait(); el < 0 || el > immediate {
		t.Fatalf("connection finding the wait queue full closed after %v, want < %v", el, immediate)
	}
	if ps := srv.pendingSnapshot(); ps.inUse != 2 || ps.queued != 2 || len(ps.byIP) != 4 || ps.byIP[ip(1).String()] != 1 {
		t.Fatalf("rejected connections changed admission state: %+v", ps)
	}

	// Every connection, queued or not, is closed ~hsTimeout after its own
	// Accept. Waiting for a slot must not extend that to ~2*hsTimeout.
	for name, w := range map[string]*closeWatch{"A": a, "B": b, "C (queued)": c, "D (queued)": d} {
		el := w.wait()
		if el < 0 {
			t.Fatalf("%s never closed", name)
		}
		if el < hsTimeout-100*time.Millisecond || el > hsTimeout+time.Second {
			t.Fatalf("%s closed %v after accept, want ~%v", name, el, hsTimeout)
		}
	}
	waitUntil(t, 2*time.Second, "admission state released", func() bool { return srv.pendingSnapshot().idle() })
}

// Private (RFC 1918, fc00::/7) and link-local sources are capped per origin
// like public ones: one untrusted LAN/VPC host cannot occupy every pending slot.
func TestLegacyInboundPrivateAndLinkLocalSourcesAreCapped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ip   net.IP
		key  string
	}{
		{"rfc1918-10", net.IPv4(10, 0, 0, 5).To4(), "10.0.0.5"},
		{"rfc1918-192.168", net.IPv4(192, 168, 1, 20).To4(), "192.168.1.20"},
		{"link-local-v4", net.IPv4(169, 254, 10, 10).To4(), "169.254.10.10"},
		{"link-local-v6", net.ParseIP("fe80::5"), "fe80::/64"},
		{"ula-v6", net.ParseIP("fd12:3456:789a:1::5"), "fd12:3456:789a:1::/64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var lanPhase atomic.Bool
			lanPhase.Store(true)
			var fl *fakeOriginListener
			hook := func(ln net.Listener) net.Listener {
				fl = &fakeOriginListener{Listener: ln, assign: func(n int) net.IP {
					if lanPhase.Load() {
						return tc.ip
					}
					return net.IPv4(172, 16, 9, byte(1+n%250)).To4() // another LAN host
				}}
				return fl
			}
			srv := startAdmissionServer(t, ctx, ServerConfig{MaxPendingPeers: p2p.DefaultMaxPendingPeers}, hook)

			const sockets = 6
			start := time.Now()
			watches := make([]*closeWatch, sockets)
			for i := range watches {
				watches[i] = watchServerClose(dialIdle(t, srv.ListenAddr()), start, 10*time.Second)
			}
			waitUntil(t, 3*time.Second, "LAN sockets accepted", func() bool { return fl.accepted.Load() >= sockets })
			const overCap = sockets - DefaultLegacyMaxPendingPerIP
			waitUntil(t, 2*time.Second, "over-cap LAN sockets closed", func() bool { return countClosed(watches) >= overCap })
			time.Sleep(200 * time.Millisecond)
			if n := countClosed(watches); n != overCap {
				t.Fatalf("LAN sockets closed at once = %d, want %d", n, overCap)
			}
			if ps := srv.pendingSnapshot(); ps.inUse != DefaultLegacyMaxPendingPerIP || ps.queued != 0 ||
				len(ps.byIP) != 1 || ps.byIP[tc.key] != DefaultLegacyMaxPendingPerIP {
				t.Fatalf("pending after LAN flood: %+v, want %d reserved under %q", ps, DefaultLegacyMaxPendingPerIP, tc.key)
			}

			// A different LAN host still completes its handshake meanwhile.
			lanPhase.Store(false)
			p := startAdmissionServer(t, ctx, ServerConfig{}, nil)
			if err := p.AddPeer(srv.SelfEnode()); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 3*time.Second, "other LAN peer admitted", func() bool {
				ps := srv.pendingSnapshot()
				return srv.PeerCount() == 1 && ps.inUse == DefaultLegacyMaxPendingPerIP && len(ps.byIP) == 1
			})
		})
	}
}

// childCountingCtx counts the child contexts registered on it and not yet
// canceled. context.WithCancel registers through AfterFunc for a parent that
// implements it and is not a *cancelCtx.
type childCountingCtx struct {
	context.Context
	done chan struct{}
	live atomic.Int64
}

func newChildCountingCtx() *childCountingCtx {
	return &childCountingCtx{Context: context.Background(), done: make(chan struct{})}
}

func (c *childCountingCtx) Done() <-chan struct{} { return c.done }

func (c *childCountingCtx) AfterFunc(func()) func() bool {
	c.live.Add(1)
	var once sync.Once
	return func() bool {
		stopped := false
		once.Do(func() {
			c.live.Add(-1)
			stopped = true
		})
		return stopped
	}
}

// Peers rejected after the base handshake (duplicate, too many peers) must not
// register a child context on the server's context: one that is never canceled
// stays referenced by the parent until shutdown.
func TestLegacyRejectedPeerDoesNotLeakChildContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := startAdmissionServer(t, ctx, ServerConfig{MaxPeers: 1}, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	parent := newChildCountingCtx()
	// connect runs setupConn with parent as the peer's parent context against
	// a raw client handshaking as key.
	connect := func(key *p2p.PrivateKey) (<-chan bool, net.Conn) {
		t.Helper()
		admitted := make(chan bool, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				admitted <- false
				return
			}
			admitted <- srv.setupConn(parent, c, p2p.NodeID{}, true, time.Now().Add(srv.cfg.HandshakeTimeout), nil)
		}()
		_, conn, err := rawInboundHandshake(ln.Addr().String(), key, srv.SelfID())
		if err != nil {
			t.Fatalf("client handshake: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return admitted, conn
	}
	rejected := func(what string, admitted <-chan bool) {
		t.Helper()
		select {
		case ok := <-admitted:
			if ok {
				t.Fatalf("%s peer was admitted", what)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s peer: setupConn did not return", what)
		}
		if n := parent.live.Load(); n != 1 {
			t.Fatalf("after %s rejection: %d live child contexts, want 1 (the admitted peer)", what, n)
		}
	}

	key := mustKey(t)
	firstDone, firstConn := connect(key)
	waitUntil(t, 3*time.Second, "first peer admitted", func() bool { return srv.PeerCount() == 1 && parent.live.Load() == 1 })

	dupDone, _ := connect(key)
	rejected("duplicate", dupDone)
	tooManyDone, _ := connect(mustKey(t))
	rejected("over MaxPeers", tooManyDone)

	_ = firstConn.Close()
	select {
	case <-firstDone:
	case <-time.After(3 * time.Second):
		t.Fatal("admitted peer did not exit after its connection closed")
	}
	if n := parent.live.Load(); n != 0 {
		t.Fatalf("%d live child contexts after the admitted peer exited, want 0", n)
	}
}

func TestLegacyInboundPendingLimitConfigAndOriginKeys(t *testing.T) {
	t.Parallel()

	s, err := NewServer(ServerConfig{Key: mustKey(t)})
	if err != nil {
		t.Fatal(err)
	}
	if cap(s.pendingSem) != DefaultLegacyMaxAcceptConns || s.maxQueued != DefaultLegacyMaxAcceptConns ||
		s.maxPendingPerIP != DefaultLegacyMaxPendingPerIP || s.cfg.HandshakeTimeout != RLPxHandshakeTimeout {
		t.Fatalf("defaults: pending=%d queued=%d perIP=%d hs=%v", cap(s.pendingSem), s.maxQueued, s.maxPendingPerIP, s.cfg.HandshakeTimeout)
	}
	for _, tc := range []struct{ pending, perIP, want int }{
		{10, 0, 2},
		{10, 8, 5},
		{3, 5, 1},
		{2, 0, 1},
		{1, 0, 1}, // a single slot cannot be shared across origins
	} {
		s, err := NewServer(ServerConfig{Key: mustKey(t), MaxPendingPeers: tc.pending, MaxPendingPerIP: tc.perIP})
		if err != nil {
			t.Fatal(err)
		}
		if s.maxPendingPerIP != tc.want {
			t.Fatalf("MaxPendingPeers=%d MaxPendingPerIP=%d -> %d, want %d", tc.pending, tc.perIP, s.maxPendingPerIP, tc.want)
		}
	}

	tcp := func(ip string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: 30303} }
	for _, tc := range []struct {
		ip      string
		enforce bool
		key     string
		counted bool
	}{
		{"203.0.113.5", false, "203.0.113.5", true},
		{"::ffff:203.0.113.5", false, "203.0.113.5", true},
		// Only loopback is exempt by default.
		{"127.0.0.1", false, "", false},
		{"127.8.9.10", false, "", false},
		{"::1", false, "", false},
		{"::ffff:127.0.0.1", false, "", false},
		// Private and link-local sources are counted like public ones.
		{"10.1.2.3", false, "10.1.2.3", true},
		{"172.16.0.9", false, "172.16.0.9", true},
		{"192.168.1.9", false, "192.168.1.9", true},
		{"169.254.10.10", false, "169.254.10.10", true},
		{"fe80::1", false, "fe80::/64", true},
		{"fd12:3456:789a:1::5", false, "fd12:3456:789a:1::/64", true},
		// EnforceLoopbackIPCap counts loopback too.
		{"127.0.0.1", true, "127.0.0.1", true},
		{"::1", true, "::/64", true},
		{"2001:db8:1:2::1", false, "2001:db8:1:2::/64", true},
		{"2001:db8:1:2:ffff:ffff:ffff:9", false, "2001:db8:1:2::/64", true},
		{"2001:db8:1:3::1", false, "2001:db8:1:3::/64", true},
	} {
		s.cfg.EnforceLoopbackIPCap = tc.enforce
		key, counted := s.pendingOriginKey(tcp(tc.ip))
		if key != tc.key || counted != tc.counted {
			t.Fatalf("pendingOriginKey(%s, enforce=%v) = (%q, %v), want (%q, %v)", tc.ip, tc.enforce, key, counted, tc.key, tc.counted)
		}
	}
	// An address without an IP is capped under one shared key, not exempt.
	s.cfg.EnforceLoopbackIPCap = false
	if key, counted := s.pendingOriginKey(&net.UnixAddr{Name: "/tmp/znn.sock", Net: "unix"}); key != unknownPendingOrigin || !counted {
		t.Fatalf("pendingOriginKey(unix) = (%q, %v), want (%q, true)", key, counted, unknownPendingOrigin)
	}
}

// The base protocol handshake shares the ECIES handshake deadline instead of a
// fresh 30s read timeout; SetHandshakeComplete restores per-frame timeouts.
func TestRLPxHandshakeDeadlineCapsFramesUntilComplete(t *testing.T) {
	t.Parallel()
	clientKey := mustKey(t)
	serverKey := mustKey(t)
	cConn, sConn := net.Pipe()
	defer cConn.Close()
	defer sConn.Close()

	const budget = 300 * time.Millisecond
	start := time.Now()
	deadline := start.Add(budget)
	var (
		srvRC  *RLPxConn
		srvErr error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		srvRC, srvErr = doEncHandshakeServer(sConn, serverKey, deadline)
	}()
	cliRC, cliErr := doEncHandshakeClient(cConn, clientKey, serverKey.NodeID(), deadline)
	<-done
	if cliErr != nil || srvErr != nil {
		t.Fatalf("handshake: cli=%v srv=%v", cliErr, srvErr)
	}

	// Client never sends its protocol handshake: the server read must give up
	// at the shared deadline, not after RLPxReadTimeout.
	_, err := srvRC.ReadMsg()
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("pre-handshake ReadMsg err = %v, want timeout", err)
	}
	if elapsed := time.Since(start); elapsed > budget+time.Second {
		t.Fatalf("pre-handshake ReadMsg returned after %v, want ~%v", elapsed, budget)
	}
	got := srvRC.frameDeadline(RLPxWriteTimeout)
	if !got.Equal(deadline) {
		t.Fatalf("pre-handshake write deadline %v, want the handshake deadline %v", got, deadline)
	}
	// The stored deadline keeps time.Now()'s monotonic reading (Time.String
	// prints it as "m=..."), so wall-clock steps cannot move it.
	if !strings.Contains(got.String(), " m=") {
		t.Fatalf("handshake deadline %v lost its monotonic clock reading", got)
	}

	cliRC.SetHandshakeComplete()
	if got := cliRC.frameDeadline(RLPxReadTimeout); time.Until(got) < RLPxReadTimeout-time.Second {
		t.Fatalf("post-handshake read deadline only %v away, want ~%v", time.Until(got), RLPxReadTimeout)
	}
}
