package legacy

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// LUP-172 x LUP-175 (#37 x #39): how the relay filter and the port-verified bond
// handling compose in FindNode.

// drainCaptured returns the datagrams captured so far without waiting.
func drainCaptured(w *captureWriter) []capturedPacket {
	var out []capturedPacket
	for {
		select {
		case p := <-w.ch:
			out = append(out, p)
		default:
			return out
		}
	}
}

// LUP-172 x LUP-175: the relay filter judges a NEIGHBORS record as relayed,
// before the record is swapped for a bonded node's stored endpoint or its
// advertised port is probed. A public peer therefore cannot use the ID of a node
// we bonded with on our LAN to aim a PING at a port of that LAN host, and a
// bonded node relayed with an address the sender may not name is dropped, not
// replaced by its stored endpoint.
func TestDiscV4FindNodeRelayFilterRunsBeforeBondedEndpointHandling(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w := &captureWriter{ch: make(chan capturedPacket, 64)}
	discA := startDiscWith(t, ctx, DiscoveryV4Config{Key: mustKey(t)}, func(d *DiscoveryV4) {
		d.out = w
		d.localPrefixes = func() []netip.Prefix { return nil }
	})
	now := time.Now()
	bondAt := func(key *p2p.PrivateKey, ip net.IP, udp uint16) *p2p.Enode {
		t.Helper()
		rec, _, err := discA.db.CommitBond(&p2p.Enode{ID: key.NodeID(), IP: ip, UDP: udp, TCP: udp}, true, time.Time{}, now)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}

	// The queried peer is a public one we hold a verified bond with.
	remoteKey := mustKey(t)
	remote := bondAt(remoteKey, ip4("8.8.4.4"), fakeRemotePort)
	h := &findNodeHarness{t: t, d: discA.DiscoveryV4, w: w, key: remoteKey, remote: remote}

	var (
		lanPort   = bondAt(mustKey(t), ip4("10.0.0.7"), 30303) // bonded over our LAN
		lanMoved  = bondAt(mustKey(t), ip4("10.0.0.8"), 30303) // bonded over our LAN
		pubAtLAN  = bondAt(mustKey(t), ip4("9.9.9.10"), 30303) // bonded, public
		pubAtLoop = bondAt(mustKey(t), ip4("9.9.9.12"), 30303) // bonded, public
		pubPort   = bondAt(mustKey(t), ip4("9.9.9.11"), 30303) // bonded, public
		unbonded  = relayedRecord{name: "unbonded public node", ip: ip4("8.20.1.1"), udp: 30303, id: mustKey(t).NodeID()}
		dropped   = []relayedRecord{
			// Would start a probe of 10.0.0.7:22 if the bonded-port handling ran first.
			{name: "LAN-bonded node, another port of its LAN IP", ip: ip4("10.0.0.7"), udp: 22, id: lanPort.ID},
			// Would be returned as the stored 9.9.9.x endpoint if substitution ran first.
			{name: "public-bonded node at a LAN address", ip: ip4("192.168.1.1"), udp: 30303, id: pubAtLAN.ID},
			{name: "public-bonded node at loopback", ip: ip4("127.0.0.1"), udp: 30303, id: pubAtLoop.ID},
		}
		kept = []relayedRecord{
			// A public address the sender may name: replaced by the stored endpoint.
			{name: "LAN-bonded node at a public address", ip: ip4("8.8.8.8"), udp: 30303, id: lanMoved.ID},
			// Same public IP, another port: stored endpoint returned, new port probed.
			{name: "public-bonded node, another port of its IP", ip: ip4("9.9.9.11"), udp: 30304, id: pubPort.ID},
			unbonded,
		}
	)

	h.start()
	h.expect(PacketFindNode)
	h.injectNeighbors(remote.IP, append(append([]relayedRecord(nil), dropped...), kept...))
	h.requirePending("after the records", 1)
	h.injectNeighbors(remote.IP, nil) // explicit end of the reply
	out, err := h.result()
	if err != nil {
		t.Fatalf("FindNode: %v", err)
	}
	h.requireExactly(out, kept, dropped)

	// Records for bonded nodes come back as the stored, verified endpoint.
	byID := make(map[p2p.NodeID]*p2p.Enode, len(out))
	for _, n := range out {
		byID[n.ID] = n
	}
	for _, stored := range []*p2p.Enode{lanMoved, pubPort} {
		if got := byID[stored.ID]; got == nil || !samePorts(*got, stored) {
			t.Fatalf("bonded node %s returned as %+v, want its stored endpoint %v:%d", stored.ID.ShortHex(), got, stored.IP, stored.UDP)
		}
	}
	if got := byID[unbonded.id]; got == nil || !got.IP.Equal(unbonded.ip) || got.UDP != unbonded.udp {
		t.Fatalf("unbonded node returned as %+v, want the relayed %v:%d", got, unbonded.ip, unbonded.udp)
	}
	// The stored endpoint of a node we verified ourselves is not a relayed claim:
	// it enters the table although this sender could not have relayed it.
	if e, ok := tableEntry(discA, lanMoved.ID); !ok || !samePorts(e, lanMoved) {
		t.Fatalf("LAN-bonded node's stored endpoint missing from the table: %+v ok=%v", e, ok)
	}

	// Exactly one probe: the advertised port of the public-bonded node, on its
	// stored IP. Nothing was sent to a LAN or loopback address.
	if n := discA.probes.waitIdle(t); n != 1 {
		t.Fatalf("%d probes started, want exactly 1", n)
	}
	if ev, ok := discA.probes.finishedNow(pubPort.ID, 30304); !ok || !errors.Is(ev.err, ErrDiscTimeout) {
		t.Fatalf("probe of the advertised public port: finished=%v err=%v, want an unanswered probe", ok, ev.err)
	}
	sent := drainCaptured(w)
	if len(sent) != 1 || sent[0].ptype != PacketPing || !sent[0].to.IP.Equal(pubPort.IP) || sent[0].to.Port != 30304 {
		t.Fatalf("after FINDNODE, A sent %d datagrams %+v, want one PING to %v:30304", len(sent), sent, pubPort.IP)
	}

	// No bond moved.
	for _, stored := range []*p2p.Enode{lanPort, lanMoved, pubAtLAN, pubAtLoop, pubPort} {
		if !discA.db.HasBondWithEndpoint(stored.ID, stored.IP, stored.UDP, DiscV4BondExpiration) {
			t.Fatalf("bond of %s at %v:%d was changed by a relayed record", stored.ID.ShortHex(), stored.IP, stored.UDP)
		}
	}
}
