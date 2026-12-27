package legacy

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// LUP-175 / #39, inbound FINDNODE from an endpoint we hold no port-verified bond
// with.
//
// A peer that already bonded with us keeps its own bond and so sends FINDNODE
// without pinging first. If its NAT rebound its UDP source port, or our bond with
// it was persisted by a build that recorded no ":bondport", we can no longer
// match its endpoint. Dropping such a FINDNODE silently costs the peer a findnode
// failure per query, and after NodeDBMaxFails it removes us from its table. So a
// sender that holds a live bond on the same IP is revalidated with one bounded
// probe; the bond then migrates on the Pong and the next FINDNODE is answered. A
// sender with no live bond on that IP still gets neither a reply nor a probe.

// teeWriter records every datagram a DiscoveryV4 sends, in send order, and
// forwards it to the real socket. A node's readLoop sends its replies from one
// goroutine, so the record gives tests the exact reply sequence without waiting
// for datagrams that must not arrive.
type teeWriter struct {
	conn *net.UDPConn

	mu   sync.Mutex
	sent []capturedPacket
}

func (w *teeWriter) WriteToUDP(b []byte, addr *net.UDPAddr) (int, error) {
	if _, mac, ptype, _, err := DecodeDiscV4Packet(b); err == nil {
		w.mu.Lock()
		w.sent = append(w.sent, capturedPacket{to: addr, ptype: ptype, mac: mac})
		w.mu.Unlock()
	}
	return w.conn.WriteToUDP(b, addr)
}

// typesTo returns the packet types sent to UDP port, in send order.
func (w *teeWriter) typesTo(port uint16) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []byte
	for _, p := range w.sent {
		if p.to.Port == int(port) {
			out = append(out, p.ptype)
		}
	}
	return out
}

func startTeeDisc(t *testing.T, ctx context.Context, cfg DiscoveryV4Config) (*loopDisc, *teeWriter) {
	t.Helper()
	w := &teeWriter{}
	d := startDiscWith(t, ctx, cfg, func(d *DiscoveryV4) {
		w.conn = d.conn
		d.out = w
	})
	return d, w
}

func requireSent(t *testing.T, w *teeWriter, port uint16, step string, want ...byte) {
	t.Helper()
	got := w.typesTo(port)
	if string(got) != string(want) {
		t.Fatalf("%s: packet types sent to udp %d = %v, want %v", step, port, got, want)
	}
}

func findNodeBody(t *testing.T) []byte {
	t.Helper()
	return encodeFindNodeRLP(findNodePacket{Target: mustKey(t).NodeID(), Expiration: expiry()})
}

// sendFindNode sends a FINDNODE signed by key from conn.
func sendFindNode(t *testing.T, key *p2p.PrivateKey, conn *net.UDPConn, to *net.UDPAddr) {
	t.Helper()
	if err := writeSigned(key, conn, to, PacketFindNode, findNodeBody(t)); err != nil {
		t.Fatal(err)
	}
}

// X is bonded at UDP port A. Its NAT rebinds it to port B and it sends FINDNODE
// from there with no PING first. The first FINDNODE is not answered but starts a
// revalidation probe of port B; the Pong migrates the bond, and the next
// FINDNODE from port B is answered.
func TestDiscV4FindNodeFromReboundPortRevalidatesAndMigratesBond(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyX := mustKey(t)
	id := keyX.NodeID()
	discA, sent := startTeeDisc(t, ctx, DiscoveryV4Config{Key: mustKey(t)})
	portA := newFakePeer(t, keyX, fakePeerOpts{autoPong: true})
	portB := newFakePeer(t, keyX, fakePeerOpts{autoPong: true}) // X after the rebind

	if err := discA.Bond(ctx, portA.enode(40001)); err != nil {
		t.Fatalf("Bond at port A: %v", err)
	}
	assertHonestEndpoint(t, discA, portA.enode(40001), "bonded at port A")
	if discA.db.HasBondWithEndpoint(id, loopbackIP, portB.port(), DiscV4BondExpiration) {
		t.Fatal("setup: port B is bonded before X ever used it")
	}

	// First FINDNODE from port B.
	sendFindNode(t, keyX, portB.conn, discA.LocalAddr())
	waitDatagram(t, portB.pings, "revalidation PING at the rebound port")
	ev := discA.probes.waitProbe(t, id, portB.port())
	if ev.err != nil {
		t.Fatalf("revalidation probe of the rebound port: %v", ev.err)
	}
	// The probe's Pong is read by the same readLoop that handled the FINDNODE, so
	// that handler has returned: whatever it sent to port B is on record. It must
	// be the PING alone, never NEIGHBORS to a port that had not proven itself.
	requireSent(t, sent, portB.port(), "first FINDNODE from the rebound port", PacketPing)

	settle(t, discA)
	// FINDNODE names no TCP port, so the stored one is carried over.
	assertHonestEndpoint(t, discA, portB.enode(40001), "bond migrated to the rebound port")
	if discA.db.HasBondWithEndpoint(id, loopbackIP, portA.port(), DiscV4BondExpiration) {
		t.Fatal("the old port is still bonded after the migration")
	}

	// Next FINDNODE from port B: answered, and no further probe.
	sendFindNode(t, keyX, portB.conn, discA.LocalAddr())
	waitDatagram(t, portB.neighbors, "NEIGHBORS at the rebound port")
	requireSent(t, sent, portB.port(), "second FINDNODE from the rebound port", PacketPing, PacketNeighbors)
	if n := discA.probes.waitIdle(t); n != 1 {
		t.Fatalf("%d revalidation probes started, want exactly 1", n)
	}
	assertHonestEndpoint(t, discA, portB.enode(40001), "after the answered FINDNODE")
}

// Upgrade: the nodeDB holds a bond written before ":bondport" existed. The peer
// still holds its side of the bond and sends FINDNODE straight away, from the
// recorded port or (upgrade and rebind at once) from another one. Either way one
// probe turns the IP-only bond into a port-verified one at the sender's
// endpoint, and the next FINDNODE is answered.
func TestDiscV4FindNodeFromLegacyIPOnlyBondRevalidates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		samePort bool
	}{
		{"sender at the recorded port", true},
		{"sender at another port", false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			keyX := mustKey(t)
			id := keyX.NodeID()
			ep := newFakePeer(t, keyX, fakePeerOpts{autoPong: true})
			recPort := ep.port()
			if !tc.samePort {
				recPort = blackHoleUDPPort(t)
			}

			eng := storage.NewMemEngine()
			t.Cleanup(func() { _ = eng.Close() })
			if _, err := NewNodeDB(eng, nil); err != nil { // writes the current schema version
				t.Fatal(err)
			}
			legacyRec := &p2p.Enode{ID: id, IP: loopbackIP, UDP: recPort, TCP: 40001}
			writeLegacyBond(t, eng, legacyRec, time.Now())
			db, err := NewNodeDB(eng, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !db.HasBondWithIP(id, loopbackIP, DiscV4BondExpiration) {
				t.Fatal("setup: legacy IP-only bond did not load")
			}
			if db.HasBondWithEndpoint(id, loopbackIP, ep.port(), DiscV4BondExpiration) {
				t.Fatal("setup: legacy bond without a port counts as port-verified")
			}
			discA, sent := startTeeDisc(t, ctx, DiscoveryV4Config{Key: mustKey(t), NodeDB: db})

			sendFindNode(t, keyX, ep.conn, discA.LocalAddr())
			waitDatagram(t, ep.pings, "revalidation PING for the legacy bond")
			if ev := discA.probes.waitProbe(t, id, ep.port()); ev.err != nil {
				t.Fatalf("revalidation probe of the legacy bond: %v", ev.err)
			}
			requireSent(t, sent, ep.port(), "first FINDNODE on a legacy bond", PacketPing)
			settle(t, discA)
			assertHonestEndpoint(t, discA, ep.enode(40001), "legacy bond upgraded to a port-verified one")

			sendFindNode(t, keyX, ep.conn, discA.LocalAddr())
			waitDatagram(t, ep.neighbors, "NEIGHBORS after the legacy bond was upgraded")
			requireSent(t, sent, ep.port(), "second FINDNODE on a legacy bond", PacketPing, PacketNeighbors)
			if n := discA.probes.waitIdle(t); n != 1 {
				t.Fatalf("%d revalidation probes started, want exactly 1", n)
			}
		})
	}
}

func waitCaptured(t *testing.T, w *captureWriter, what string) capturedPacket {
	t.Helper()
	select {
	case p := <-w.ch:
		return p
	case <-time.After(probeWaitTimeout):
		t.Fatalf("timed out after %v waiting for %s", probeWaitTimeout, what)
		return capturedPacket{}
	}
}

// The revalidation probe only ever goes to an IP the sender completed a
// Ping->Pong from, so it gives an unbonded address nothing to reflect: FINDNODE
// from any sender with no live bond on its source IP gets no reply and no probe.
// With a live bond on the IP, the probe is one PING, deduplicated per NodeID, and
// NEIGHBORS still goes to verified endpoints only.
func TestDiscV4FindNodeWithoutBondOnSenderIPGetsNoProbeOrReply(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Datagrams are captured, never sent: the peers below sit on public addresses.
	w := &captureWriter{ch: make(chan capturedPacket, 64)}
	discA := startDiscWith(t, ctx, DiscoveryV4Config{Key: mustKey(t)}, func(d *DiscoveryV4) { d.out = w })
	db := discA.db
	now := time.Now()

	var (
		bondedIP = ip4("8.8.4.4")
		otherIP  = ip4("9.9.9.9")
		keyBond  = mustKey(t) // port-verified bond at bondedIP:30303
		keyOld   = mustKey(t) // IP-only (pre-":bondport") bond at bondedIP
		keyStale = mustKey(t) // port-verified bond at bondedIP:30303, expired
		keyRumor = mustKey(t) // stored record, never bonded
		keyNone  = mustKey(t) // unknown
	)
	enodeAt := func(key *p2p.PrivateKey, ip net.IP, udp uint16) *p2p.Enode {
		return &p2p.Enode{ID: key.NodeID(), IP: ip, UDP: udp, TCP: udp}
	}
	if _, _, err := db.CommitBond(enodeAt(keyBond, bondedIP, 30303), true, time.Time{}, now); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordBond(enodeAt(keyOld, bondedIP, 30303), bondedIP, now, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CommitBond(enodeAt(keyStale, bondedIP, 30303), true, time.Time{}, now.Add(-DiscV4BondExpiration-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateNode(enodeAt(keyRumor, bondedIP, 30303)); err != nil {
		t.Fatal(err)
	}

	// handlePacket runs the whole FINDNODE handler, and probe() reports a started
	// probe to the hook, before it returns: both checks below are synchronous.
	inject := func(key *p2p.PrivateKey, ip net.IP, port int) {
		t.Helper()
		pkt, _, err := EncodeDiscV4Packet(key, PacketFindNode, findNodeBody(t))
		if err != nil {
			t.Fatal(err)
		}
		discA.handlePacket(ctx, &net.UDPAddr{IP: ip, Port: port}, pkt)
	}
	probesStarted := func() int {
		discA.probes.mu.Lock()
		defer discA.probes.mu.Unlock()
		return discA.probes.started
	}

	for _, tc := range []struct {
		name string
		key  *p2p.PrivateKey
		ip   net.IP
		port int
	}{
		{"unknown NodeID", keyNone, bondedIP, 30303},
		{"stored but never bonded, from its recorded endpoint", keyRumor, bondedIP, 30303},
		{"expired bond, from its bonded endpoint", keyStale, bondedIP, 30303},
		{"expired bond, from another port of its IP", keyStale, bondedIP, 30404},
		{"bonded NodeID, its bonded port on another IP", keyBond, otherIP, 30303},
		{"bonded NodeID, another IP and port", keyBond, otherIP, 30404},
		{"bonded NodeID, mapped form of another IP", keyBond, ip16("9.9.9.9"), 30303},
		{"IP-only bond, from another IP", keyOld, otherIP, 30303},
		{"bonded NodeID, source port 0 on its IP", keyBond, bondedIP, 0},
	} {
		inject(tc.key, tc.ip, tc.port)
		if n := probesStarted(); n != 0 {
			t.Fatalf("%s: FINDNODE started %d revalidation probes, want 0", tc.name, n)
		}
		if got := drainCaptured(w); len(got) != 0 {
			t.Fatalf("%s: FINDNODE made A send %d datagrams (first: type %d to %v), want none", tc.name, len(got), got[0].ptype, got[0].to)
		}
	}

	// A live bond on the IP: one PING to the new port, no NEIGHBORS. A repeat
	// within DiscV4RespTimeout is deduplicated.
	inject(keyBond, bondedIP, 30404)
	inject(keyBond, bondedIP, 30404)
	inject(keyBond, ip16("8.8.4.4"), 30505)
	if n := probesStarted(); n != 1 {
		t.Fatalf("repeated FINDNODEs from a rebound port started %d probes, want 1", n)
	}
	p := waitCaptured(t, w, "revalidation PING to the rebound port")
	if p.ptype != PacketPing || !p.to.IP.Equal(bondedIP) || p.to.Port != 30404 {
		t.Fatalf("FINDNODE from a rebound port made A send type %d to %v, want a PING to %v:30404", p.ptype, p.to, bondedIP)
	}

	// An IP-only bond gets the same single PING.
	inject(keyOld, bondedIP, 30303)
	if n := probesStarted(); n != 2 {
		t.Fatalf("FINDNODE on an IP-only bond: %d probes started in total, want 2", n)
	}
	p = waitCaptured(t, w, "revalidation PING for the IP-only bond")
	if p.ptype != PacketPing || !p.to.IP.Equal(bondedIP) || p.to.Port != 30303 {
		t.Fatalf("FINDNODE on an IP-only bond made A send type %d to %v, want a PING to %v:30303", p.ptype, p.to, bondedIP)
	}

	// Nothing answers the captured PINGs: both probes time out and change nothing.
	if n := discA.probes.waitIdle(t); n != 2 {
		t.Fatalf("%d probes started, want 2", n)
	}
	for _, port := range []uint16{30404, 30303} {
		id := keyBond.NodeID()
		if port == 30303 {
			id = keyOld.NodeID()
		}
		if ev, ok := discA.probes.finishedNow(id, port); !ok || !errors.Is(ev.err, ErrDiscTimeout) {
			t.Fatalf("unanswered probe of udp %d ended with %v (finished=%v), want ErrDiscTimeout", port, ev.err, ok)
		}
	}
	if got := drainCaptured(w); len(got) != 0 {
		t.Fatalf("A sent %d more datagrams (first: type %d to %v), want none", len(got), got[0].ptype, got[0].to)
	}
	if !db.HasBondWithEndpoint(keyBond.NodeID(), bondedIP, 30303, DiscV4BondExpiration) ||
		db.HasBondWithEndpoint(keyBond.NodeID(), bondedIP, 30404, DiscV4BondExpiration) {
		t.Fatal("an unanswered probe moved the bond")
	}
	if _, _, ok := db.BondedNode(keyOld.NodeID(), DiscV4BondExpiration); ok {
		t.Fatal("an unanswered probe made an IP-only bond port-verified")
	}

	// Control: the verified endpoint itself is answered, with no probe.
	inject(keyBond, bondedIP, 30303)
	p = waitCaptured(t, w, "NEIGHBORS to the verified endpoint")
	if p.ptype != PacketNeighbors || !p.to.IP.Equal(bondedIP) || p.to.Port != 30303 {
		t.Fatalf("FINDNODE from the verified endpoint made A send type %d to %v, want NEIGHBORS to %v:30303", p.ptype, p.to, bondedIP)
	}
	if n := probesStarted(); n != 2 {
		t.Fatalf("FINDNODE from the verified endpoint started a probe (%d in total, want 2)", n)
	}
}
