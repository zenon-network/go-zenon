package discover

// Regression tests for the zombie-networking defect of go-zenon#360: the
// local node's own record could be bonded into the routing table (remotes
// return it in answer to the routine refresh Lookup(self.ID), and the
// ping succeeds on a NAT with hairpin). After total peer loss the table
// then held only self: Lookup never queried self (asked[self]) so it was
// never evicted, closest() returned a non-empty [self], and the
// empty-table reseed never ran — zero discovery packets until restart.
// The counting transport below stands in for the UDP transport.

import (
	"net"
	"sync"
	"sync/atomic"
	"testing"
)

// selfReturningTransport answers findnode with the nodes the remote knows,
// which includes the local node itself, and lets the test kill all remotes
// at once. Every packet the table would send is counted.
type selfReturningTransport struct {
	self     NodeID
	selfAddr *net.UDPAddr
	remotes  []*Node
	dead     atomic.Bool // remote side stops answering (mass peer loss)
	pings    atomic.Int64
	finds    atomic.Int64
}

func (tr *selfReturningTransport) ping(id NodeID, _ *net.UDPAddr) error {
	tr.pings.Add(1)
	if id == tr.self {
		return nil // NAT hairpin: our own ping reaches our own socket
	}
	if tr.dead.Load() {
		return errTimeout
	}
	return nil
}
func (tr *selfReturningTransport) waitping(NodeID) error { return errTimeout }
func (tr *selfReturningTransport) findnode(to NodeID, _ *net.UDPAddr, _ NodeID) ([]*Node, error) {
	tr.finds.Add(1)
	if tr.dead.Load() {
		return nil, errTimeout
	}
	// Healthy remotes answer with the nodes they know - which includes us.
	out := []*Node{newNode(tr.self, tr.selfAddr.IP, uint16(tr.selfAddr.Port), uint16(tr.selfAddr.Port))}
	for _, r := range tr.remotes {
		if r.ID != to {
			out = append(out, newNode(r.ID, r.IP, r.UDP, r.TCP))
		}
	}
	return out, nil
}
func (tr *selfReturningTransport) close() {}

// selfTable returns a table over the counting transport with a nursery of 8
// remotes, bootstrapped and exercised while the remotes are healthy.
func selfTable(t *testing.T) (*Table, *selfReturningTransport) {
	t.Helper()
	self := newTestNodeID(t)
	selfAddr := &net.UDPAddr{IP: net.IPv4(87, 144, 40, 227), Port: 38995}
	tr := &selfReturningTransport{self: self, selfAddr: selfAddr}
	var nursery []*Node
	for i := 0; i < 8; i++ {
		n := newNode(newTestNodeID(t), net.IP{10, 0, 0, byte(i + 1)}, 35995, 35995)
		tr.remotes = append(tr.remotes, n)
		nursery = append(nursery, n)
	}
	tab := newTable(tr, self, selfAddr, "")
	tab.Bootstrap(nursery)
	wg := new(sync.WaitGroup)
	for i := 0; i < 5; i++ {
		tab.Lookup(newTestNodeID(t), wg, false)
	}
	return tab, tr
}

func (tab *Table) hasSelfEntry() bool {
	tab.mutex.Lock()
	defer tab.mutex.Unlock()
	for _, b := range tab.buckets {
		for _, n := range b.entries {
			if n.ID == tab.self.ID {
				return true
			}
		}
	}
	return false
}

// Healthy remotes hand our own record back to us during every refresh
// Lookup(self.ID); bonding it must not put self into a bucket: self can
// never be queried (Lookup marks it asked) or dialed (rejected as self), so
// it only ever makes a bucket look non-empty and blocks the reseed path
// once every real peer is gone. Fails if any bucket holds self.
func TestBondWithOwnRecordDoesNotInsertSelf(t *testing.T) {
	tab, _ := selfTable(t)
	defer tab.Close()
	if tab.hasSelfEntry() {
		t.Fatal("the local node's own record was inserted into the routing table")
	}
}

// After total peer loss the table holds no usable entries, so every
// discoverTask cycle must run the empty-table reseed (ping the nursery and
// database seeds) instead of returning the inert self record: a node that
// silently stops discovering stays network-silent for as long as its loops
// keep cycling. Fails if a lookup cycle emits no packets — the exact
// zero-UDP signature of the incident.
func TestTableReseedsAfterTotalPeerLoss(t *testing.T) {
	tab, tr := selfTable(t)
	defer tab.Close()
	tr.dead.Store(true) // all remotes gone at once

	wg := new(sync.WaitGroup)
	var lastLookupPackets int64
	for cycle := 0; cycle < 200; cycle++ { // discoverTask: Lookup every ~4 s
		before := tr.pings.Load() + tr.finds.Load()
		tab.Lookup(newTestNodeID(t), wg, false)
		lastLookupPackets = tr.pings.Load() + tr.finds.Load() - before
	}
	// Assert the lookup count on its own: nursery pings from the
	// empty-table refresh inside Lookup are what must bring the packets
	// back, so a silent Lookup must fail even if a later explicit refresh
	// would still emit packets.
	if lastLookupPackets == 0 {
		t.Fatal("lookup cycles emitted no packets after total peer loss")
	}
	// udp.loop's 30-minute refresh takes the same path; assert it
	// separately so its nursery pings cannot mask a silent Lookup.
	before := tr.pings.Load() + tr.finds.Load()
	tab.refresh(false)
	if tr.pings.Load()+tr.finds.Load()-before == 0 {
		t.Fatal("refresh cycle emitted no packets after total peer loss")
	}
}
