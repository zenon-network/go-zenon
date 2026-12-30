package legacy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// Regression tests for LUP-175 (#39): a cached discovery bond only vouches for the
// stored, Pong-verified (ID, IP, UDP) endpoint. Relayed or replayed records with
// other ports must be revalidated with a Ping->Pong from the new endpoint before
// they replace the stored one, must never drive findfail eviction of the honest
// node, and a third party can never set its TCP port.

var loopbackIP = net.IPv4(127, 0, 0, 1)

// probeWaitTimeout bounds every event wait. Waits end as soon as the event
// arrives; the timeout only turns a hang into a test failure.
const probeWaitTimeout = 5 * time.Second

// ---- probe events ---------------------------------------------------------

type probeEvent struct {
	target p2p.Enode
	err    error
}

// probeRecorder receives a DiscoveryV4's probeHook events so tests wait for the
// specific revalidation probes they expect instead of polling or sleeping.
type probeRecorder struct {
	mu       sync.Mutex
	started  int
	finished []probeEvent
	taken    []bool
	wake     chan struct{}
}

func newProbeRecorder() *probeRecorder {
	return &probeRecorder{wake: make(chan struct{}, 1)}
}

func (r *probeRecorder) hook(target *p2p.Enode, finished bool, err error) {
	r.mu.Lock()
	if finished {
		r.finished = append(r.finished, probeEvent{target: *target, err: err})
		r.taken = append(r.taken, false)
	} else {
		r.started++
	}
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// await blocks until cond, evaluated under r.mu, holds. Only the test goroutine
// may wait on a recorder.
func (r *probeRecorder) await(t *testing.T, what string, cond func() bool) {
	t.Helper()
	timer := time.NewTimer(probeWaitTimeout)
	defer timer.Stop()
	for {
		r.mu.Lock()
		ok := cond()
		r.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-r.wake:
		case <-timer.C:
			t.Fatalf("timed out after %v waiting for %s", probeWaitTimeout, what)
		}
	}
}

// waitProbe returns the next not yet returned finished probe of endpoint (id, udp).
func (r *probeRecorder) waitProbe(t *testing.T, id p2p.NodeID, udp uint16) probeEvent {
	t.Helper()
	var ev probeEvent
	r.await(t, fmt.Sprintf("probe of %s at udp %d", id.ShortHex(), udp), func() bool {
		for i, e := range r.finished {
			if !r.taken[i] && e.target.ID == id && e.target.UDP == udp {
				r.taken[i] = true
				ev = e
				return true
			}
		}
		return false
	})
	return ev
}

// finishedNow reports, without waiting, a finished probe of endpoint (id, udp).
func (r *probeRecorder) finishedNow(id p2p.NodeID, udp uint16) (probeEvent, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.finished {
		if e.target.ID == id && e.target.UDP == udp {
			return e, true
		}
	}
	return probeEvent{}, false
}

// waitIdle waits until every started probe has finished and returns how many started.
func (r *probeRecorder) waitIdle(t *testing.T) int {
	t.Helper()
	n := 0
	r.await(t, "running probes to finish", func() bool {
		n = r.started
		return r.started == len(r.finished)
	})
	return n
}

// settle waits until no probe runs on any of ds and a full pass saw none start.
// A probe's reciprocal effects start before the Pong it waits for is sent (a
// PING starts its probe before answering), so once one pass finds every node
// idle with unchanged counts, no probe can still be pending.
func settle(t *testing.T, ds ...*loopDisc) {
	t.Helper()
	prev := make([]int, len(ds))
	for i := range prev {
		prev[i] = -1
	}
	for {
		changed := false
		for i, d := range ds {
			if n := d.probes.waitIdle(t); n != prev[i] {
				prev[i] = n
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

// ---- discovery nodes ------------------------------------------------------

// loopDisc is a started loopback DiscoveryV4 with its probe events recorded.
type loopDisc struct {
	*DiscoveryV4
	probes *probeRecorder
}

func startDisc(t *testing.T, ctx context.Context, cfg DiscoveryV4Config) *loopDisc {
	t.Helper()
	return startDiscWith(t, ctx, cfg, nil)
}

// startDiscWith is startDisc with setup, if non-nil, applied to the node before
// Start, e.g. to replace its packet writer.
func startDiscWith(t *testing.T, ctx context.Context, cfg DiscoveryV4Config, setup func(d *DiscoveryV4)) *loopDisc {
	t.Helper()
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	d, err := NewDiscoveryV4(cfg)
	if err != nil {
		t.Fatalf("NewDiscoveryV4: %v", err)
	}
	rec := newProbeRecorder()
	d.probeHook = rec.hook // before Start, as probeHook requires
	if setup != nil {
		setup(d)
	}
	t.Cleanup(func() { _ = d.Stop() })
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return &loopDisc{DiscoveryV4: d, probes: rec}
}

func startLoopbackDisc(t *testing.T, ctx context.Context, key *p2p.PrivateKey, tcpPort uint16) *loopDisc {
	t.Helper()
	return startDisc(t, ctx, DiscoveryV4Config{Key: key, TCPPort: tcpPort})
}

func (d *loopDisc) udpPort() uint16 { return uint16(d.LocalAddr().Port) }

// bondLoopback bonds a -> b, waits for b's reciprocal probe of a, and settles.
// Both ends then hold a port-verified bond with the other's exact endpoint, and
// a holds b's TCP port as peer-confirmed (b's reciprocal PING signed it).
func bondLoopback(t *testing.T, ctx context.Context, a, b *loopDisc) {
	t.Helper()
	if err := a.Ping(ctx, b.SelfEnode()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if ev := b.probes.waitProbe(t, a.selfID, a.udpPort()); ev.err != nil {
		t.Fatalf("reciprocal probe failed: %v", ev.err)
	}
	settle(t, a, b)
	if !a.db.HasBondWithEndpoint(b.selfID, loopbackIP, b.udpPort(), DiscV4BondExpiration) ||
		!b.db.HasBondWithEndpoint(a.selfID, loopbackIP, a.udpPort(), DiscV4BondExpiration) {
		t.Fatal("bondLoopback: endpoint bonds missing")
	}
	if got, want := a.db.PeerTCP(b.selfID), b.SelfEnode().TCP; got != want {
		t.Fatalf("bondLoopback: peer-confirmed TCP = %d, want %d", got, want)
	}
}

// ---- fake peer ------------------------------------------------------------

type fakePeerOpts struct {
	autoPong       bool // answer every PING with a valid PONG from this socket
	answerFindNode bool // answer every FINDNODE with an empty NEIGHBORS
}

type fakeDatagram struct {
	mac  [32]byte
	from *net.UDPAddr
}

// fakePeer is a scripted discovery endpoint that signs with key. It lets tests
// put one node ID at several UDP ports and control exactly which packets each
// port answers.
type fakePeer struct {
	key       *p2p.PrivateKey
	conn      *net.UDPConn
	opts      fakePeerOpts
	pings     chan fakeDatagram
	findNodes chan fakeDatagram
	neighbors chan fakeDatagram
	done      chan struct{}
}

func listenLoopbackUDP(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: loopbackIP, Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// blackHoleUDPPort binds a UDP socket that never answers, standing in for a
// spoofed endpoint the honest node does not own.
func blackHoleUDPPort(t *testing.T) uint16 {
	t.Helper()
	return uint16(listenLoopbackUDP(t).LocalAddr().(*net.UDPAddr).Port)
}

func newFakePeer(t *testing.T, key *p2p.PrivateKey, opts fakePeerOpts) *fakePeer {
	t.Helper()
	f := &fakePeer{
		key:       key,
		conn:      listenLoopbackUDP(t),
		opts:      opts,
		pings:     make(chan fakeDatagram, 64),
		findNodes: make(chan fakeDatagram, 64),
		neighbors: make(chan fakeDatagram, 64),
		done:      make(chan struct{}),
	}
	go f.serve()
	t.Cleanup(func() {
		_ = f.conn.Close()
		<-f.done
	})
	return f
}

func offer(ch chan fakeDatagram, dg fakeDatagram) {
	select {
	case ch <- dg:
	default:
	}
}

func (f *fakePeer) serve() {
	defer close(f.done)
	buf := make([]byte, DiscV4MaxPacketSize+1)
	for {
		n, from, err := f.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		_, mac, ptype, _, err := DecodeDiscV4Packet(buf[:n])
		if err != nil {
			continue
		}
		dg := fakeDatagram{mac: mac, from: from}
		switch ptype {
		case PacketPing:
			if f.opts.autoPong {
				_ = writeSigned(f.key, f.conn, from, PacketPong, pongBody(from, mac))
			}
			offer(f.pings, dg)
		case PacketFindNode:
			if f.opts.answerFindNode {
				_ = writeSigned(f.key, f.conn, from, PacketNeighbors, neighborsBody(nil))
			}
			offer(f.findNodes, dg)
		case PacketNeighbors:
			offer(f.neighbors, dg)
		}
	}
}

func (f *fakePeer) port() uint16       { return uint16(f.conn.LocalAddr().(*net.UDPAddr).Port) }
func (f *fakePeer) addr() *net.UDPAddr { return &net.UDPAddr{IP: loopbackIP, Port: int(f.port())} }
func (f *fakePeer) enode(tcp uint16) *p2p.Enode {
	return &p2p.Enode{ID: f.key.NodeID(), IP: loopbackIP, UDP: f.port(), TCP: tcp}
}

// sendPing sends a PING signed by f's key from f's socket, advertising fromTCP.
func (f *fakePeer) sendPing(t *testing.T, to *net.UDPAddr, fromTCP uint16) {
	t.Helper()
	body := encodePingRLP(pingPacket{
		Version:    DiscV4Version,
		From:       rpcEndpoint{IP: loopbackIP, UDP: f.port(), TCP: fromTCP},
		To:         rpcEndpoint{IP: to.IP, UDP: uint16(to.Port)},
		Expiration: expiry(),
	})
	if err := writeSigned(f.key, f.conn, to, PacketPing, body); err != nil {
		t.Fatal(err)
	}
}

func waitDatagram(t *testing.T, ch chan fakeDatagram, what string) fakeDatagram {
	t.Helper()
	select {
	case dg := <-ch:
		return dg
	case <-time.After(probeWaitTimeout):
		t.Fatalf("timed out after %v waiting for %s", probeWaitTimeout, what)
		return fakeDatagram{}
	}
}

func expiry() uint64 { return uint64(time.Now().Add(DiscV4Expiration).Unix()) }

func writeSigned(key *p2p.PrivateKey, conn *net.UDPConn, to *net.UDPAddr, ptype byte, body []byte) error {
	pkt, _, err := EncodeDiscV4Packet(key, ptype, body)
	if err != nil {
		return err
	}
	_, err = conn.WriteToUDP(pkt, to)
	return err
}

func pongBody(to *net.UDPAddr, replyTok [32]byte) []byte {
	return encodePongRLP(pongPacket{
		To:         rpcEndpoint{IP: to.IP, UDP: uint16(to.Port)},
		ReplyTok:   replyTok,
		Expiration: expiry(),
	})
}

func neighborsBody(nodes []*p2p.Enode) []byte {
	return encodeNeighborsRLP(neighborsPacket{Nodes: nodes, Expiration: expiry()})
}

func signedPing(t *testing.T, key *p2p.PrivateKey, from rpcEndpoint, to rpcEndpoint) []byte {
	t.Helper()
	body := encodePingRLP(pingPacket{Version: DiscV4Version, From: from, To: to, Expiration: expiry()})
	pkt, _, err := EncodeDiscV4Packet(key, PacketPing, body)
	if err != nil {
		t.Fatal(err)
	}
	return pkt
}

// ---- assertions -----------------------------------------------------------

func tableEntry(d *loopDisc, id p2p.NodeID) (p2p.Enode, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, b := range d.buckets {
		for _, n := range b {
			if n.ID == id {
				return *n, true
			}
		}
	}
	return p2p.Enode{}, false
}

func removeFromTable(d *loopDisc, id p2p.NodeID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, b := range d.buckets {
		kept := b[:0]
		for _, n := range b {
			if n.ID != id {
				kept = append(kept, n)
			}
		}
		d.buckets[i] = kept
	}
}

func samePorts(n p2p.Enode, want *p2p.Enode) bool {
	return n.ID == want.ID && n.IP.Equal(want.IP) && n.UDP == want.UDP && n.TCP == want.TCP
}

// assertHonestEndpoint checks that d holds want as id's live port-verified bond,
// as its NodeDB record and as its routing-table entry, with no findnode failures.
func assertHonestEndpoint(t *testing.T, d *loopDisc, want *p2p.Enode, step string) {
	t.Helper()
	stored, ok := d.db.Node(want.ID)
	if !ok {
		t.Fatalf("%s: honest node was deleted from NodeDB", step)
	}
	if !samePorts(*stored, want) {
		t.Fatalf("%s: NodeDB endpoint = ip=%v udp=%d tcp=%d, want ip=%v udp=%d tcp=%d",
			step, stored.IP, stored.UDP, stored.TCP, want.IP, want.UDP, want.TCP)
	}
	entry, ok := tableEntry(d, want.ID)
	if !ok {
		t.Fatalf("%s: honest node missing from the routing table", step)
	}
	if !samePorts(entry, want) {
		t.Fatalf("%s: routing-table endpoint = udp=%d tcp=%d, want udp=%d tcp=%d",
			step, entry.UDP, entry.TCP, want.UDP, want.TCP)
	}
	if fails := d.db.FindFails(want.ID); fails != 0 {
		t.Fatalf("%s: honest node accrued %d findnode failures, want 0", step, fails)
	}
	if !d.db.HasBondWithEndpoint(want.ID, want.IP, want.UDP, DiscV4BondExpiration) {
		t.Fatalf("%s: honest node lost its bond at udp %d", step, want.UDP)
	}
}

// ---- tests ----------------------------------------------------------------

// A malicious bonded neighbour M relays honest bonded node X with X's real ID and
// IP but bogus UDP/TCP ports. None of the relayed, Bond, FindNode or Lookup paths
// may overwrite X's stored endpoint, record findnode failures against X or evict it.
func TestDiscV4RelayedPortSpoofDoesNotOverwriteBondedNode(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	discX := startLoopbackDisc(t, ctx, mustKey(t), 0)
	discM := startLoopbackDisc(t, ctx, mustKey(t), 0)
	bondLoopback(t, ctx, discA, discX)
	bondLoopback(t, ctx, discA, discM)

	realX := discX.SelfEnode()
	assertHonestEndpoint(t, discA, realX, "setup")

	bogusUDP := blackHoleUDPPort(t)
	const bogusTCP uint16 = 9
	forgedBoth := &p2p.Enode{ID: realX.ID, IP: loopbackIP, UDP: bogusUDP, TCP: bogusTCP}
	forgedUDP := &p2p.Enode{ID: realX.ID, IP: loopbackIP, UDP: bogusUDP, TCP: realX.TCP}
	forgedTCP := &p2p.Enode{ID: realX.ID, IP: loopbackIP, UDP: realX.UDP, TCP: bogusTCP}

	// 1. Relayed NEIGHBORS path. X is bonded in NodeDB but absent from A's table
	// (e.g. after a restart or a bucket eviction), so addCandidateNode would admit
	// whatever endpoint M relays for it.
	discM.AddNode(forgedBoth)
	removeFromTable(discA, realX.ID)
	found, err := discA.FindNode(ctx, discM.SelfEnode(), realX.ID)
	if err != nil {
		t.Fatalf("FindNode(M): %v", err)
	}
	relayed := false
	for _, n := range found {
		if n.ID != realX.ID {
			continue
		}
		relayed = true
		if !samePorts(*n, realX) {
			t.Fatalf("FindNode(M) returned relayed X with udp=%d tcp=%d, want stored udp=%d tcp=%d",
				n.UDP, n.TCP, realX.UDP, realX.TCP)
		}
	}
	if !relayed {
		t.Fatal("expected M to relay X")
	}
	// The relayed port might be X's new home, so A probes it in the background.
	// The black hole never answers, so nothing changes.
	if ev := discA.probes.waitProbe(t, realX.ID, bogusUDP); !errors.Is(ev.err, ErrDiscTimeout) {
		t.Fatalf("probe of relayed bogus port = %v, want ErrDiscTimeout", ev.err)
	}
	settle(t, discA, discX, discM)
	assertHonestEndpoint(t, discA, realX, "relayed NEIGHBORS")

	// 2. Bond/FindNode with a forged UDP port. Before the fix the cached bond was
	// reused, FINDNODE went to the bogus port, and NodeDBMaxFails timeouts deleted X.
	for i := 0; i < NodeDBMaxFails; i++ {
		forged := forgedBoth
		if i%2 == 1 {
			forged = forgedUDP
		}
		if _, err := discA.FindNode(ctx, forged, realX.ID); !errors.Is(err, ErrDiscTimeout) {
			t.Fatalf("FindNode via forged UDP endpoint #%d = %v, want ErrDiscTimeout from the revalidation Ping", i, err)
		}
		assertHonestEndpoint(t, discA, realX, "FindNode(forged UDP)")
	}
	if err := discA.Bond(ctx, forgedBoth); !errors.Is(err, ErrDiscTimeout) {
		t.Fatalf("Bond(forged UDP+TCP) = %v, want ErrDiscTimeout from the revalidation Ping", err)
	}
	assertHonestEndpoint(t, discA, realX, "Bond(forged UDP+TCP)")

	// 3. Forged TCP port only. The UDP endpoint matches the bond, so the cached bond
	// is reused, but with the stored record: the relayed TCP port is ignored.
	if err := discA.Bond(ctx, forgedTCP); err != nil {
		t.Fatalf("Bond(forged TCP): %v", err)
	}
	assertHonestEndpoint(t, discA, realX, "Bond(forged TCP)")
	if _, err := discA.FindNode(ctx, forgedTCP, realX.ID); err != nil {
		t.Fatalf("FindNode(forged TCP) should reach X at its stored UDP endpoint: %v", err)
	}
	assertHonestEndpoint(t, discA, realX, "FindNode(forged TCP)")

	// 4. End-to-end Lookup: X is found, and the result handed to the dialer carries
	// X's stored endpoint even though M keeps relaying the forged one.
	gotX := false
	for _, n := range discA.Lookup(ctx, realX.ID) {
		if n.ID != realX.ID {
			continue
		}
		gotX = true
		if !samePorts(*n, realX) {
			t.Fatalf("Lookup returned X with udp=%d tcp=%d, want udp=%d tcp=%d", n.UDP, n.TCP, realX.UDP, realX.TCP)
		}
	}
	if !gotX {
		t.Fatal("Lookup did not return its target X")
	}
	settle(t, discA, discX, discM)
	assertHonestEndpoint(t, discA, realX, "Lookup")
}

// A PING signed by bonded node X arriving from a different (spoofed) source port,
// e.g. a captured ping replayed with a forged source address, must not refresh X's
// endpoint until the new port answers a reciprocal Ping.
func TestDiscV4BondInboundPingFromChangedPortRequiresRevalidation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	discX := startLoopbackDisc(t, ctx, keyX, 0)
	bondLoopback(t, ctx, discA, discX)
	realX := discX.SelfEnode()
	assertHonestEndpoint(t, discA, realX, "setup")

	bogusUDP := blackHoleUDPPort(t)
	for _, tcp := range []uint16{realX.TCP, 9} {
		pkt := signedPing(t, keyX, rpcEndpoint{IP: loopbackIP, UDP: bogusUDP, TCP: tcp}, discA.selfEndpoint())
		discA.handlePacket(ctx, &net.UDPAddr{IP: loopbackIP, Port: int(bogusUDP)}, pkt)
		// handlePacket starts the re-probe before it returns; nothing may change
		// while the probe runs.
		assertHonestEndpoint(t, discA, realX, "inbound spoofed-port PING (immediate)")
		ev := discA.probes.waitProbe(t, realX.ID, bogusUDP)
		if !errors.Is(ev.err, ErrDiscTimeout) || ev.target.TCP != tcp {
			t.Fatalf("re-probe of spoofed port: tcp=%d err=%v, want tcp=%d and ErrDiscTimeout", ev.target.TCP, ev.err, tcp)
		}
		assertHonestEndpoint(t, discA, realX, "inbound spoofed-port PING (after re-probe)")
		// Clear the 500ms per-ID probe dedup so the next spoof is probed as well.
		discA.clearPreBondPing(realX.ID)
	}
}

// A legitimate bonded peer that genuinely moves ports is re-probed at its new
// endpoint and, once it answers, replaces the stored endpoint. This holds both
// when the new endpoint comes from a record (Bond) and when the peer pings from
// it (inbound). Only the peer's own signed PING sets its TCP port.
func TestDiscV4BondedPeerMovingPortsRevalidatesAndUpdates(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	discX1 := startLoopbackDisc(t, ctx, keyX, 40001)
	bondLoopback(t, ctx, discA, discX1)
	assertHonestEndpoint(t, discA, discX1.SelfEnode(), "setup")

	// (b1) X restarts on new UDP and TCP ports. A learns the new endpoint from a
	// record: Bond re-pings it and only the Pong from there moves the UDP port.
	// The record's TCP port is not the peer's word, so the peer-confirmed one
	// stays until X2, whose NodeDB is fresh, answers A's PING with a reciprocal
	// PING signing TCP 40002 from the new endpoint. A revalidates and adopts it.
	// The new instance binds before the old one closes, so the UDP port differs.
	discX2 := startLoopbackDisc(t, ctx, keyX, 40002)
	_ = discX1.Stop()
	movedX := discX2.SelfEnode()
	if err := discA.Bond(ctx, movedX); err != nil {
		t.Fatalf("Bond(moved X): %v", err)
	}
	// X2 can only probe A if A really pinged the new endpoint.
	if ev := discX2.probes.waitProbe(t, discA.selfID, discA.udpPort()); ev.err != nil {
		t.Fatalf("X2's reciprocal probe of A: %v", ev.err)
	}
	if ev := discA.probes.waitProbe(t, movedX.ID, movedX.UDP); ev.err != nil || ev.target.TCP != movedX.TCP {
		t.Fatalf("A's revalidation of X2's signed endpoint: tcp=%d err=%v", ev.target.TCP, ev.err)
	}
	settle(t, discA, discX2)
	assertHonestEndpoint(t, discA, movedX, "relayed port move")
	if got := discA.db.PeerTCP(movedX.ID); got != movedX.TCP {
		t.Fatalf("peer-confirmed TCP = %d, want %d", got, movedX.TCP)
	}
	if _, err := discA.FindNode(ctx, movedX, discA.selfID); err != nil {
		t.Fatalf("FindNode(moved X): %v", err)
	}
	assertHonestEndpoint(t, discA, movedX, "FindNode(moved X)")

	// (b2) X moves again and this time pings A from the new endpoint. A answers,
	// then revalidates the new endpoint asynchronously and adopts it on Pong.
	discX3 := startLoopbackDisc(t, ctx, keyX, 40003)
	_ = discX2.Stop()
	movedAgain := discX3.SelfEnode()
	if err := discX3.Ping(ctx, discA.SelfEnode()); err != nil {
		t.Fatalf("X3 Ping(A): %v", err)
	}
	if ev := discA.probes.waitProbe(t, movedAgain.ID, movedAgain.UDP); ev.err != nil {
		t.Fatalf("A's revalidation of X3: %v", ev.err)
	}
	settle(t, discA, discX3)
	assertHonestEndpoint(t, discA, movedAgain, "inbound port move")
}

// Finding 5 (and 2): a NEIGHBORS record advertising a new UDP port for a bonded
// peer triggers a background probe of that port. Callers keep getting the
// verified endpoint until the probe's Pong migrates the bond; the relaying
// third party's TCP port is never adopted, only the peer's own signed one.
func TestDiscV4BondNeighborsAdvertisedPortMigratesBondedPeer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	discM := startLoopbackDisc(t, ctx, mustKey(t), 0)
	discX1 := startLoopbackDisc(t, ctx, keyX, 40001)
	bondLoopback(t, ctx, discA, discX1)
	bondLoopback(t, ctx, discA, discM)
	old := discX1.SelfEnode()

	// X restarts on a new UDP port. The new instance answers PINGs as X but never
	// pings A, so A can learn the port only from the NEIGHBORS record M relays,
	// which also carries a TCP port X never signed.
	_ = discX1.Stop()
	newX := newFakePeer(t, keyX, fakePeerOpts{autoPong: true, answerFindNode: true})
	const relayedTCP uint16 = 9
	discM.AddNode(&p2p.Enode{ID: keyX.NodeID(), IP: loopbackIP, UDP: newX.port(), TCP: relayedTCP})

	found, err := discA.FindNode(ctx, discM.SelfEnode(), keyX.NodeID())
	if err != nil {
		t.Fatalf("FindNode(M): %v", err)
	}
	gotX := false
	for _, n := range found {
		if n.ID == keyX.NodeID() {
			gotX = true
			if !samePorts(*n, old) {
				t.Fatalf("FindNode(M) returned X as udp=%d tcp=%d before revalidation, want verified udp=%d tcp=%d",
					n.UDP, n.TCP, old.UDP, old.TCP)
			}
		}
	}
	if !gotX {
		t.Fatal("expected M to relay X")
	}
	if ev := discA.probes.waitProbe(t, keyX.NodeID(), newX.port()); ev.err != nil {
		t.Fatalf("probe of advertised port: %v", ev.err)
	}
	settle(t, discA, discM)

	migrated := &p2p.Enode{ID: keyX.NodeID(), IP: loopbackIP, UDP: newX.port(), TCP: old.TCP}
	assertHonestEndpoint(t, discA, migrated, "migrated via NEIGHBORS")
	if _, err := discA.FindNode(ctx, migrated, keyX.NodeID()); err != nil {
		t.Fatalf("FindNode(migrated X): %v", err)
	}
	waitDatagram(t, newX.findNodes, "FINDNODE at X's new port")
	assertHonestEndpoint(t, discA, migrated, "FindNode(migrated X)")

	// X itself signs a new TCP port in a PING from its verified endpoint; that,
	// after a reciprocal Ping->Pong, is what moves the TCP port.
	const signedTCP uint16 = 40005
	newX.sendPing(t, discA.LocalAddr(), signedTCP)
	if ev := discA.probes.waitProbe(t, keyX.NodeID(), newX.port()); ev.err != nil {
		t.Fatalf("revalidation of X's signed TCP port: %v", ev.err)
	}
	settle(t, discA)
	migrated.TCP = signedTCP
	assertHonestEndpoint(t, discA, migrated, "peer-signed TCP")
	if got := discA.db.PeerTCP(keyX.NodeID()); got != signedTCP {
		t.Fatalf("peer-confirmed TCP = %d, want %d", got, signedTCP)
	}
}

// Finding 3: FINDNODEs in flight to a peer's old port must not be charged once
// the peer has migrated. Before the fix, NodeDBMaxFails concurrent stale
// timeouts landed after the migration's findfail reset and evicted the peer.
func TestDiscV4BondStaleFindNodeTimeoutCannotEvictMigratedPeer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	oldEP := newFakePeer(t, keyX, fakePeerOpts{autoPong: true}) // swallows FINDNODE
	newEP := newFakePeer(t, keyX, fakePeerOpts{autoPong: true, answerFindNode: true})
	const tcp uint16 = 40001

	stale := oldEP.enode(tcp)
	if err := discA.Bond(ctx, stale); err != nil {
		t.Fatalf("Bond(old): %v", err)
	}
	assertHonestEndpoint(t, discA, stale, "bonded at old port")

	// Several lookups query X at its old port at once.
	target := mustKey(t).NodeID()
	errs := make([]error, NodeDBMaxFails)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = discA.FindNode(ctx, stale, target)
		}(i)
	}
	for i := 0; i < NodeDBMaxFails; i++ {
		waitDatagram(t, oldEP.findNodes, "FINDNODE at the old port")
	}
	// Every FINDNODE is now in flight. X moves: its new port answers a fresh Ping,
	// which migrates the bond while those requests are still waiting.
	moved := newEP.enode(tcp)
	if err := discA.Bond(ctx, moved); err != nil {
		t.Fatalf("Bond(new): %v", err)
	}
	assertHonestEndpoint(t, discA, moved, "migrated")
	wg.Wait()
	for i, err := range errs {
		if !errors.Is(err, ErrDiscTimeout) {
			t.Fatalf("stale FindNode #%d = %v, want ErrDiscTimeout", i, err)
		}
	}
	assertHonestEndpoint(t, discA, moved, "after stale timeouts")

	// Control: a timeout at the current endpoint is still charged.
	silent := newFakePeer(t, keyX, fakePeerOpts{autoPong: true})
	if err := discA.Bond(ctx, silent.enode(tcp)); err != nil {
		t.Fatalf("Bond(silent): %v", err)
	}
	if _, err := discA.FindNode(ctx, silent.enode(tcp), target); !errors.Is(err, ErrDiscTimeout) {
		t.Fatalf("FindNode(silent) = %v, want ErrDiscTimeout", err)
	}
	if fails := discA.db.FindFails(keyX.NodeID()); fails != 1 {
		t.Fatalf("FindFails after a current-endpoint timeout = %d, want 1", fails)
	}
}

// Finding 4: a cached-bond refresh that read the bond before a concurrent port
// migration must not put the old endpoint back into the table or NodeDB.
func TestDiscV4BondStaleCachedRefreshCannotClobberMigration(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	oldEP := newFakePeer(t, keyX, fakePeerOpts{autoPong: true})
	newEP := newFakePeer(t, keyX, fakePeerOpts{autoPong: true})
	const tcp uint16 = 40001

	if err := discA.Bond(ctx, oldEP.enode(tcp)); err != nil {
		t.Fatalf("Bond(old): %v", err)
	}
	// A cached-bond path (Bond/FindNode fast path, inbound PING refresh) reads X's
	// bond...
	stale, staleGen, ok := discA.db.BondedNode(keyX.NodeID(), DiscV4BondExpiration)
	if !ok {
		t.Fatal("expected a live bond at the old port")
	}
	// ...and before it refreshes the table, X migrates to its new port.
	moved := newEP.enode(tcp)
	if err := discA.Bond(ctx, moved); err != nil {
		t.Fatalf("Bond(new): %v", err)
	}
	if discA.refreshBonded(stale, staleGen) {
		t.Fatal("stale cached refresh updated the routing table")
	}
	assertHonestEndpoint(t, discA, moved, "after stale cached refresh")
	// The pre-fix cached path called AddNode(stored); that must not clobber either.
	discA.AddNode(stale)
	assertHonestEndpoint(t, discA, moved, "after AddNode(stale record)")

	// Under concurrency, cached refreshes racing real migrations between the two
	// live ports must leave the table and NodeDB on the bonded endpoint.
	eps := []*p2p.Enode{oldEP.enode(tcp), newEP.enode(tcp)}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_ = discA.Bond(ctx, eps[(i+j)%2])
			}
		}(i)
	}
	wg.Wait()
	cur, _, ok := discA.db.BondedNode(keyX.NodeID(), DiscV4BondExpiration)
	if !ok {
		t.Fatal("bond lost under concurrent migrations")
	}
	assertHonestEndpoint(t, discA, cur, "after concurrent migrations")
}

// Finding 6: a Pong only completes a Ping when it comes back from exactly the
// pinged (IP, UDP) endpoint. A valid, correctly signed reply token arriving from
// another port proves nothing.
func TestDiscV4BondPongFromOtherSourcePortRejected(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	pinged := newFakePeer(t, keyX, fakePeerOpts{}) // never answers on its own
	other := listenLoopbackUDP(t)                  // same IP, different port
	ep := pinged.enode(40001)

	errc := make(chan error, 1)
	go func() { errc <- discA.Ping(ctx, ep) }()
	ping := waitDatagram(t, pinged.pings, "PING")
	if err := writeSigned(keyX, other, discA.LocalAddr(), PacketPong, pongBody(ping.from, ping.mac)); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; !errors.Is(err, ErrDiscTimeout) {
		t.Fatalf("Ping answered from another source port = %v, want ErrDiscTimeout", err)
	}
	if _, ok := discA.db.Node(ep.ID); ok {
		t.Fatal("a Pong from the wrong port created a NodeDB record")
	}
	if _, ok := tableEntry(discA, ep.ID); ok {
		t.Fatal("a Pong from the wrong port added the node to the table")
	}

	// A reply with no known source port (fromPort 0) used to be exempt from the
	// port check. A real socket cannot produce one, so dispatch it directly.
	go func() { errc <- discA.Ping(ctx, ep) }()
	ping = waitDatagram(t, pinged.pings, "PING")
	discA.dispatchReply(keyX.NodeID(), PacketPong, pongReply{
		pkt:    pongPacket{ReplyTok: ping.mac, Expiration: expiry()},
		fromIP: canonicalNodeIP(loopbackIP),
	})
	if err := <-errc; !errors.Is(err, ErrDiscTimeout) {
		t.Fatalf("Ping answered with source port 0 = %v, want ErrDiscTimeout", err)
	}
	if _, ok := discA.db.Node(ep.ID); ok {
		t.Fatal("a Pong without a source port created a NodeDB record")
	}

	// The same reply from the pinged port completes the bond at that port.
	go func() { errc <- discA.Ping(ctx, ep) }()
	ping = waitDatagram(t, pinged.pings, "PING")
	if err := writeSigned(keyX, pinged.conn, discA.LocalAddr(), PacketPong, pongBody(ping.from, ping.mac)); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; err != nil {
		t.Fatalf("Ping answered from the pinged port: %v", err)
	}
	assertHonestEndpoint(t, discA, ep, "Pong from pinged port")
}

// Finding 7: inbound FINDNODE is answered only from the bonded (IP, UDP)
// endpoint, and a pending FINDNODE accepts NEIGHBORS only from the endpoint it
// was sent to.
func TestDiscV4BondFindNodeAndNeighborsBoundToVerifiedEndpoint(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	x := newFakePeer(t, keyX, fakePeerOpts{autoPong: true}) // swallows FINDNODE
	other := listenLoopbackUDP(t)                           // X's IP, unbonded port
	if err := discA.Bond(ctx, x.enode(40001)); err != nil {
		t.Fatalf("Bond: %v", err)
	}

	// Inbound FINDNODE signed by X: first from the unbonded port, then from the
	// bonded one. A handles datagrams in arrival order, so once the bonded port
	// has its NEIGHBORS, any answer to the unbonded port would already be queued.
	fn := encodeFindNodeRLP(findNodePacket{Target: mustKey(t).NodeID(), Expiration: expiry()})
	if err := writeSigned(keyX, other, discA.LocalAddr(), PacketFindNode, fn); err != nil {
		t.Fatal(err)
	}
	if err := writeSigned(keyX, x.conn, discA.LocalAddr(), PacketFindNode, fn); err != nil {
		t.Fatal(err)
	}
	waitDatagram(t, x.neighbors, "NEIGHBORS at the bonded port")
	// X holds a live bond on this IP, so the unbonded port is revalidated with one
	// PING (see revalidateFindNodeSender) but never answered. Nothing answers that
	// PING here, so the probe times out and X's bond stays where it was.
	otherPort := uint16(other.LocalAddr().(*net.UDPAddr).Port)
	if ev := discA.probes.waitProbe(t, keyX.NodeID(), otherPort); !errors.Is(ev.err, ErrDiscTimeout) {
		t.Fatalf("probe of the unbonded port ended with %v, want ErrDiscTimeout", ev.err)
	}
	_ = other.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	buf := make([]byte, DiscV4MaxPacketSize)
	pings := 0
	for {
		n, _, err := other.ReadFromUDP(buf)
		if err != nil {
			break
		}
		_, _, ptype, _, err := DecodeDiscV4Packet(buf[:n])
		if err != nil || ptype != PacketPing {
			t.Fatalf("A sent packet type %d (err %v, %d bytes) to an unbonded port of a bonded IP, want only the revalidation PING", ptype, err, n)
		}
		pings++
	}
	if pings != 1 {
		t.Fatalf("unbonded port of a bonded IP received %d PINGs, want exactly 1", pings)
	}
	assertHonestEndpoint(t, discA, x.enode(40001), "unanswered revalidation probe")

	// Outbound FINDNODE to X: a NEIGHBORS signed by X but sent from another port
	// is ignored; only the one from X's bonded endpoint counts.
	type result struct {
		nodes []*p2p.Enode
		err   error
	}
	resc := make(chan result, 1)
	go func() {
		nodes, err := discA.FindNode(ctx, x.enode(40001), mustKey(t).NodeID())
		resc <- result{nodes, err}
	}()
	waitDatagram(t, x.findNodes, "FINDNODE at X")
	decoy := &p2p.Enode{ID: mustKey(t).NodeID(), IP: net.IPv4(10, 9, 9, 9), UDP: 30303, TCP: 30303}
	genuine := &p2p.Enode{ID: mustKey(t).NodeID(), IP: net.IPv4(10, 9, 9, 10), UDP: 30303, TCP: 30303}
	if err := writeSigned(keyX, other, discA.LocalAddr(), PacketNeighbors, neighborsBody([]*p2p.Enode{decoy})); err != nil {
		t.Fatal(err)
	}
	if err := writeSigned(keyX, x.conn, discA.LocalAddr(), PacketNeighbors, neighborsBody([]*p2p.Enode{genuine})); err != nil {
		t.Fatal(err)
	}
	res := <-resc
	if res.err != nil {
		t.Fatalf("FindNode(X): %v", res.err)
	}
	if len(res.nodes) != 1 || res.nodes[0].ID != genuine.ID {
		ids := make([]string, 0, len(res.nodes))
		for _, n := range res.nodes {
			ids = append(ids, n.ID.ShortHex())
		}
		t.Fatalf("FindNode(X) = %v, want only %s (decoy %s came from another port)", ids, genuine.ID.ShortHex(), decoy.ID.ShortHex())
	}
}

// Finding 8: Stop while a revalidation probe is in flight cancels the probe,
// waits for it, releases its inboundSem slot and records nothing; no probe can
// start after Stop.
func TestDiscV4BondProbeStopsCleanlyOnShutdown(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	hole := newFakePeer(t, keyX, fakePeerOpts{}) // receives the probe PING, never answers

	pkt := signedPing(t, keyX, rpcEndpoint{IP: loopbackIP, UDP: hole.port(), TCP: 40001}, discA.selfEndpoint())
	discA.handlePacket(ctx, hole.addr(), pkt)
	waitDatagram(t, hole.pings, "probe PING") // in flight; its Pong never comes

	if err := discA.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	// Stop waits for every TaskGroup goroutine, so the probe has already ended.
	ev, ok := discA.probes.finishedNow(keyX.NodeID(), hole.port())
	if !ok {
		t.Fatal("Stop returned while the probe was still running")
	}
	if !errors.Is(ev.err, p2p.ErrServerStopped) && !errors.Is(ev.err, context.Canceled) {
		t.Fatalf("probe ended with %v, want ErrServerStopped or context.Canceled (not a timeout)", ev.err)
	}
	if n := len(discA.inboundSem); n != 0 {
		t.Fatalf("inboundSem holds %d slots after Stop, want 0", n)
	}
	if _, ok := discA.db.Node(keyX.NodeID()); ok {
		t.Fatal("cancelled probe recorded a node")
	}

	discA.clearPreBondPing(keyX.NodeID())
	if discA.probe(hole.enode(40001), true) {
		t.Fatal("probe started after Stop")
	}
	if n := len(discA.inboundSem); n != 0 {
		t.Fatalf("inboundSem holds %d slots after a refused probe, want 0", n)
	}
}

func putLegacyInt(t *testing.T, eng storage.KVEngine, key []byte, v int64) {
	t.Helper()
	var buf [binary.MaxVarintLen64]byte
	n := binary.PutVarint(buf[:], v)
	b := eng.NewBatch()
	defer func() { _ = b.Close() }()
	if err := b.Set(key, buf[:n]); err != nil {
		t.Fatal(err)
	}
	if err := b.Commit(false); err != nil {
		t.Fatal(err)
	}
}

// writeLegacyBond writes rec exactly as NodeDB stored a bond before ":bondport"
// existed: the record, an IP-only bond and the pong time.
func writeLegacyBond(t *testing.T, eng storage.KVEngine, rec *p2p.Enode, pong time.Time) {
	t.Helper()
	b := eng.NewBatch()
	defer func() { _ = b.Close() }()
	if err := b.Set(makeNodeKey(rec.ID, nodeDBDiscoverRoot), encodeEnodeRLP(rec)); err != nil {
		t.Fatal(err)
	}
	if err := b.Set(makeNodeKey(rec.ID, nodeDBBondIPSuffix), canonicalNodeIP(rec.IP)); err != nil {
		t.Fatal(err)
	}
	if err := b.Commit(false); err != nil {
		t.Fatal(err)
	}
	putLegacyInt(t, eng, makeNodeKey(rec.ID, nodeDBLastPongSuffix), pong.Unix())
	putLegacyInt(t, eng, makeNodeKey(rec.ID, nodeDBFindFailSuffix), 0)
}

// Finding 1: the bonded UDP port is persisted atomically with LastPong and
// survives a reopen. A record from before ":bondport" existed still loads but is
// not a port-verified bond, so the first Bond runs a fresh Ping.
func TestDiscV4BondPortPersistedAndLegacyRecordsRevalidated(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	id := keyX.NodeID()

	eng := storage.NewMemEngine()
	db, err := NewNodeDB(eng, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec, gen, err := db.CommitBond(&p2p.Enode{ID: id, IP: loopbackIP, UDP: 30001}, true, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rec.TCP != 30001 || gen == 0 {
		t.Fatalf("CommitBond = tcp %d gen %d, want TCP falling back to UDP 30001 and gen > 0", rec.TCP, gen)
	}
	reopened, err := NewNodeDB(eng, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _, ok := reopened.BondedNode(id, DiscV4BondExpiration)
	if !ok || !samePorts(*got, rec) {
		t.Fatalf("reopened BondedNode = %+v ok=%v, want %+v", got, ok, *rec)
	}
	if !reopened.HasBondWithEndpoint(id, loopbackIP, 30001, DiscV4BondExpiration) ||
		reopened.HasBondWithEndpoint(id, loopbackIP, 30002, DiscV4BondExpiration) {
		t.Fatal("reopened bond is not bound to UDP port 30001")
	}
	if p := reopened.PeerTCP(id); p != 30001 {
		t.Fatalf("reopened PeerTCP = %d, want 30001", p)
	}

	// Legacy record: loads intact, keeps its IP-only bond, but no port is proven.
	ep := newFakePeer(t, keyX, fakePeerOpts{autoPong: true})
	legacyEng := storage.NewMemEngine()
	if _, err := NewNodeDB(legacyEng, nil); err != nil { // writes the current schema version
		t.Fatal(err)
	}
	legacyRec := ep.enode(40001)
	writeLegacyBond(t, legacyEng, legacyRec, time.Now())
	legacyDB, err := NewNodeDB(legacyEng, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stored, ok := legacyDB.Node(id); !ok || !samePorts(*stored, legacyRec) {
		t.Fatalf("legacy record did not load intact: %+v ok=%v", stored, ok)
	}
	if !legacyDB.HasBondWithIP(id, loopbackIP, DiscV4BondExpiration) {
		t.Fatal("legacy IP-only bond no longer loads")
	}
	if _, _, ok := legacyDB.BondedNode(id, DiscV4BondExpiration); ok {
		t.Fatal("legacy bond without a port counts as port-verified")
	}
	discA := startDisc(t, ctx, DiscoveryV4Config{Key: mustKey(t), NodeDB: legacyDB})
	if err := discA.Bond(ctx, legacyRec); err != nil {
		t.Fatalf("Bond(legacy record): %v", err)
	}
	waitDatagram(t, ep.pings, "fresh PING for the legacy record")
	assertHonestEndpoint(t, discA, legacyRec, "legacy record revalidated")
}

// Finding 1: a configured seed neither replaces a port-verified bond from an
// earlier run nor inherits it for its own port; bonding with the seed's port
// needs its own Ping->Pong.
func TestDiscV4BondSeedCannotInheritBond(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	id := keyX.NodeID()
	bonded := newFakePeer(t, keyX, fakePeerOpts{autoPong: true})
	seedEP := newFakePeer(t, keyX, fakePeerOpts{autoPong: true})

	db, err := NewNodeDB(storage.NewMemEngine(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CommitBond(bonded.enode(40001), true, time.Time{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	seed := seedEP.enode(40001)
	discA := startDisc(t, ctx, DiscoveryV4Config{Key: mustKey(t), NodeDB: db, Seeds: []*p2p.Enode{seed}})

	if stored, _, ok := db.BondedNode(id, DiscV4BondExpiration); !ok || !samePorts(*stored, bonded.enode(40001)) {
		t.Fatalf("seed init replaced the verified endpoint: %+v ok=%v", stored, ok)
	}
	if db.HasBondWithEndpoint(id, loopbackIP, seed.UDP, DiscV4BondExpiration) {
		t.Fatal("seed endpoint inherited the earlier bond")
	}
	if err := discA.Bond(ctx, seed); err != nil {
		t.Fatalf("Bond(seed): %v", err)
	}
	waitDatagram(t, seedEP.pings, "fresh PING to the seed's port")
	assertHonestEndpoint(t, discA, seed, "seed revalidated")

	// Same for a legacy IP-only bond: the seed record may replace it, but is not bonded.
	keyY := mustKey(t)
	legacyEP := newFakePeer(t, keyY, fakePeerOpts{autoPong: true})
	seedY := newFakePeer(t, keyY, fakePeerOpts{autoPong: true})
	legacyEng := storage.NewMemEngine()
	if _, err := NewNodeDB(legacyEng, nil); err != nil {
		t.Fatal(err)
	}
	writeLegacyBond(t, legacyEng, legacyEP.enode(40001), time.Now())
	legacyDB, err := NewNodeDB(legacyEng, nil)
	if err != nil {
		t.Fatal(err)
	}
	discB := startDisc(t, ctx, DiscoveryV4Config{Key: mustKey(t), NodeDB: legacyDB, Seeds: []*p2p.Enode{seedY.enode(40001)}})
	if _, _, ok := legacyDB.BondedNode(keyY.NodeID(), DiscV4BondExpiration); ok {
		t.Fatal("seed over a legacy IP-only bond counts as bonded")
	}
	if err := discB.Bond(ctx, seedY.enode(40001)); err != nil {
		t.Fatalf("Bond(seed over legacy bond): %v", err)
	}
	waitDatagram(t, seedY.pings, "fresh PING to the seed's port")
	assertHonestEndpoint(t, discB, seedY.enode(40001), "seed over legacy bond revalidated")
}

// Finding 3 (NodeDB level): findfail is charged only at the current endpoint and
// bond generation, under the NodeDB lock.
func TestDiscV4BondGenerationGuardsFindFail(t *testing.T) {
	t.Parallel()
	db, err := NewNodeDB(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := mustKey(t).NodeID()
	ep1 := &p2p.Enode{ID: id, IP: loopbackIP, UDP: 30001, TCP: 30001}
	ep2 := &p2p.Enode{ID: id, IP: loopbackIP, UDP: 30002, TCP: 30001}
	now := time.Now()

	_, g1, err := db.CommitBond(ep1, false, time.Time{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, charged, _ := db.RecordFindFailIfCurrent(id, ep1.IP, ep1.UDP, g1); !charged || db.FindFails(id) != 1 {
		t.Fatalf("current endpoint and generation: charged=%v fails=%d, want charged and 1", charged, db.FindFails(id))
	}

	// Re-bond at the same endpoint: a timeout from the earlier generation is stale.
	_, g2, _ := db.CommitBond(ep1, false, time.Time{}, now)
	if g2 <= g1 {
		t.Fatalf("generation did not advance: %d -> %d", g1, g2)
	}
	if _, charged, _ := db.RecordFindFailIfCurrent(id, ep1.IP, ep1.UDP, g1); charged {
		t.Fatal("charged a timeout from an earlier bond generation")
	}

	// Migration: neither the old endpoint nor the old generation is charged.
	_, g3, _ := db.CommitBond(ep2, false, time.Time{}, now)
	if _, charged, _ := db.RecordFindFailIfCurrent(id, ep1.IP, ep1.UDP, g3); charged {
		t.Fatal("charged a timeout at the pre-migration endpoint")
	}
	if _, charged, _ := db.RecordFindFailIfCurrent(id, ep2.IP, ep2.UDP, g2); charged {
		t.Fatal("charged a timeout from the pre-migration generation")
	}
	if db.FindFails(id) != 0 {
		t.Fatalf("FindFails = %d, want 0", db.FindFails(id))
	}
	if db.BondCurrent(id, ep1.IP, ep1.UDP, g2) || !db.BondCurrent(id, ep2.IP, ep2.UDP, g3) {
		t.Fatal("BondCurrent does not track the migration")
	}

	// NodeDBMaxFails current failures still evict.
	for i := 1; i <= NodeDBMaxFails; i++ {
		evicted, charged, err := db.RecordFindFailIfCurrent(id, ep2.IP, ep2.UDP, g3)
		if err != nil || !charged || evicted != (i == NodeDBMaxFails) {
			t.Fatalf("failure %d: evicted=%v charged=%v err=%v", i, evicted, charged, err)
		}
	}
	if _, ok := db.Node(id); ok || db.BondCurrent(id, ep2.IP, ep2.UDP, g3) {
		t.Fatal("node not evicted after NodeDBMaxFails current failures")
	}

	// IP-only bond updates never create a port-verified bond.
	_, g4, _ := db.CommitBond(ep1, false, time.Time{}, now)
	if err := db.UpdateLastPongFromIP(id, loopbackIP, now); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := db.BondedNode(id, DiscV4BondExpiration); ok || db.BondCurrent(id, ep1.IP, ep1.UDP, g4) {
		t.Fatal("UpdateLastPongFromIP left a port-verified bond in place")
	}
}

// Concurrent forged Bond/FindNode calls, inbound spoofed-port pings and honest
// traffic must leave X's endpoint intact. Run under -race to check the new paths
// for data races.
func TestDiscV4BondPortRevalidationConcurrent(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	discA := startLoopbackDisc(t, ctx, mustKey(t), 0)
	discX := startLoopbackDisc(t, ctx, keyX, 0)
	bondLoopback(t, ctx, discA, discX)
	realX := discX.SelfEnode()

	bogusUDP := blackHoleUDPPort(t)
	forgedUDP := &p2p.Enode{ID: realX.ID, IP: loopbackIP, UDP: bogusUDP, TCP: realX.TCP}
	forgedTCP := &p2p.Enode{ID: realX.ID, IP: loopbackIP, UDP: realX.UDP, TCP: 9}
	forgedBoth := &p2p.Enode{ID: realX.ID, IP: loopbackIP, UDP: bogusUDP, TCP: 9}
	spoofPkt := signedPing(t, keyX, rpcEndpoint{IP: loopbackIP, UDP: bogusUDP, TCP: 9}, discA.selfEndpoint())
	spoofFrom := &net.UDPAddr{IP: loopbackIP, Port: int(bogusUDP)}

	var (
		wg      sync.WaitGroup
		errMu   sync.Mutex
		errList []string
	)
	fail := func(msg string) {
		errMu.Lock()
		errList = append(errList, msg)
		errMu.Unlock()
	}
	run := func(n int, fn func()) {
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				fn()
			}()
		}
	}
	run(6, func() {
		if err := discA.Bond(ctx, forgedTCP); err != nil {
			fail("Bond(forged TCP) failed: " + err.Error())
		}
	})
	run(6, func() {
		if err := discA.Bond(ctx, forgedUDP); err == nil {
			fail("Bond(forged UDP) unexpectedly succeeded")
		}
	})
	run(6, func() {
		if _, err := discA.FindNode(ctx, forgedBoth, realX.ID); err == nil {
			fail("FindNode(forged UDP+TCP) unexpectedly succeeded")
		}
	})
	run(6, func() {
		discA.handlePacket(ctx, spoofFrom, spoofPkt)
	})
	run(4, func() {
		if err := discA.Bond(ctx, realX); err != nil {
			fail("Bond(real X) failed: " + err.Error())
		}
	})
	run(4, func() {
		_ = discA.Closest(realX.ID.KeccakHash(), DiscV4BucketSize)
		_ = discA.TableSize()
	})
	wg.Wait()
	settle(t, discA, discX)

	for _, e := range errList {
		t.Error(e)
	}
	assertHonestEndpoint(t, discA, realX, "concurrent forged traffic")
}
