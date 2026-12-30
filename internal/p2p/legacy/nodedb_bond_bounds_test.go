package legacy

import (
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// LUP-175 x LUP-169 (#39 x #34): the port-verified bond writes go through the
// bounded nodeDB's writeLocked, so they obey its global and per-IP limits and
// keep its index, and a bond generation never outlives the identity it belongs
// to.

func mustCommitBond(t testing.TB, db *NodeDB, id p2p.NodeID, ip net.IP, udp uint16, at time.Time) (*p2p.Enode, uint64) {
	t.Helper()
	rec, gen, err := db.CommitBond(&p2p.Enode{ID: id, IP: ip, UDP: udp, TCP: udp}, true, at, at)
	if err != nil {
		t.Fatalf("CommitBond(%s @ %s:%d): %v", id.ShortHex(), ip, udp, err)
	}
	if gen == 0 {
		t.Fatalf("CommitBond(%s) returned generation 0", id.ShortHex())
	}
	return rec, gen
}

// seqNodeID returns a distinct NodeID for i without generating a key.
func seqNodeID(i int) p2p.NodeID {
	var id p2p.NodeID
	binary.BigEndian.PutUint64(id[:8], uint64(i)+1)
	id[63] = 0xA5
	return id
}

func bondGenOf(db *NodeDB, id p2p.NodeID) (uint64, bool) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	g, ok := db.bondGens[id]
	return g, ok
}

func bondGenCount(db *NodeDB) int {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return len(db.bondGens)
}

// checkBondGens asserts that bondGens holds only indexed NodeIDs, and so no
// more than MaxNodes of them.
func checkBondGens(t testing.TB, db *NodeDB) {
	t.Helper()
	db.mu.RLock()
	defer db.mu.RUnlock()
	if len(db.bondGens) > db.maxNodes {
		t.Fatalf("bondGens holds %d generations, above MaxNodes %d", len(db.bondGens), db.maxNodes)
	}
	for id, g := range db.bondGens {
		if db.entries[id] == nil {
			t.Fatalf("bondGens keeps generation %d of %s, which is no longer persisted", g, id.ShortHex())
		}
		if g == 0 || g > db.lastGen {
			t.Fatalf("bondGens[%s] = %d, outside (0, lastGen=%d]", id.ShortHex(), g, db.lastGen)
		}
	}
}

func TestNodeDBCommitBondRespectsCapacityBounds(t *testing.T) {
	t.Parallel()

	t.Run("per-IP limit", func(t *testing.T) {
		t.Parallel()
		eng := storage.NewMemEngine()
		defer eng.Close()
		clk := common.NewMockClock(time.Unix(1_703_000_000, 0).UTC())
		const perIP = 4
		db := newBoundedNodeDB(t, eng, clk, 64, perIP)

		// Honest peers on their own IPs bond first, so they are the oldest.
		honest := genNodeIDs(t, 3)
		honestGen := make(map[p2p.NodeID]uint64)
		for i, id := range honest {
			_, honestGen[id] = mustCommitBond(t, db, id, net.IPv4(198, 51, byte(100+i), 9), 30303, clk.Now())
		}
		// One host then churns fresh identities through port-verified bonds.
		floodIP := net.IPv4(203, 0, 113, 7)
		flood := genNodeIDs(t, 5*perIP)
		for i, id := range flood {
			clk.Advance(time.Second)
			mustCommitBond(t, db, id, floodIP, uint16(40000+i), clk.Now())
			checkBondGens(t, db)
		}

		if got := countByBondIP(db, floodIP); got != perIP {
			t.Fatalf("flooding IP holds %d identities, want MaxNodesPerIP %d", got, perIP)
		}
		if got, want := db.Len(), len(honest)+perIP; got != want {
			t.Fatalf("Len = %d, want %d", got, want)
		}
		for i, id := range flood {
			_, _, bonded := db.BondedNode(id, DiscV4BondExpiration)
			_, hasGen := bondGenOf(db, id)
			if kept := i >= len(flood)-perIP; bonded != kept || hasEntry(db, id) != kept || hasGen != kept {
				t.Fatalf("flood identity %d: bonded=%v indexed=%v generation=%v, want all %v", i, bonded, hasEntry(db, id), hasGen, kept)
			}
		}
		for i, id := range honest {
			ip := net.IPv4(198, 51, byte(100+i), 9)
			if !db.BondCurrent(id, ip, 30303, honestGen[id]) {
				t.Fatalf("honest peer %d lost its bond or generation to a flood on another IP", i)
			}
		}
		if got, want := bondGenCount(db), len(honest)+perIP; got != want {
			t.Fatalf("bondGens holds %d generations, want %d", got, want)
		}
		if onDisk, _ := nodeIDsOnDisk(t, eng); len(onDisk) != len(honest)+perIP {
			t.Fatalf("engine holds %d identities, want %d", len(onDisk), len(honest)+perIP)
		}
		checkNodeDBInvariants(t, db, eng)
	})

	t.Run("global limit", func(t *testing.T) {
		t.Parallel()
		eng := storage.NewMemEngine()
		defer eng.Close()
		clk := common.NewMockClock(time.Unix(1_703_100_000, 0).UTC())
		const maxNodes = 8
		db := newBoundedNodeDB(t, eng, clk, maxNodes, 16)

		honest := genNodeIDs(t, 3)
		honestIP := func(i int) net.IP { return net.IPv4(byte(20+i), 1, 1, 1) }
		for i, id := range honest {
			mustCommitBond(t, db, id, honestIP(i), 30303, clk.Now())
		}
		// A flood from one /16, every identity on its own IP (no per-IP eviction).
		for i, id := range genNodeIDs(t, 5*maxNodes) {
			clk.Advance(time.Second)
			mustCommitBond(t, db, id, net.IPv4(203, 0, byte(i), 1), 30303, clk.Now())
			if got := db.Len(); got > maxNodes {
				t.Fatalf("Len = %d after flood bond %d, above MaxNodes %d", got, i, maxNodes)
			}
			checkBondGens(t, db)
		}
		if got := db.Len(); got != maxNodes {
			t.Fatalf("Len = %d, want MaxNodes %d", got, maxNodes)
		}
		for i, id := range honest {
			if !db.HasBondWithEndpoint(id, honestIP(i), 30303, DiscV4BondExpiration) {
				t.Fatalf("honest peer %d was evicted by a flood from another origin", i)
			}
		}
		if got := bondGenCount(db); got != maxNodes {
			t.Fatalf("bondGens holds %d generations, want %d", got, maxNodes)
		}
		checkNodeDBInvariants(t, db, eng)
	})

	t.Run("full of protected seeds", func(t *testing.T) {
		t.Parallel()
		eng := storage.NewMemEngine()
		defer eng.Close()
		clk := common.NewMockClock(time.Unix(1_703_200_000, 0).UTC())
		ids := genNodeIDs(t, 2)
		seed, x := ids[0], ids[1]
		db, err := OpenNodeDBWithOptions(eng, clk, NodeDBOptions{
			Limits:       NodeDBLimits{MaxNodes: 1},
			ProtectedIDs: []p2p.NodeID{seed},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if stored, err := db.UpdateNodeIfUnbonded(&p2p.Enode{ID: seed, IP: net.IPv4(198, 51, 100, 9), UDP: 35995, TCP: 35995}, DiscV4BondExpiration); err != nil || !stored {
			t.Fatalf("UpdateNodeIfUnbonded(seed) = (%v, %v)", stored, err)
		}

		rec, gen, err := db.CommitBond(&p2p.Enode{ID: x, IP: net.IPv4(203, 0, 113, 7), UDP: 30303}, true, clk.Now(), clk.Now())
		if !errors.Is(err, ErrNodeDBFull) || rec != nil || gen != 0 {
			t.Fatalf("CommitBond into a seed-only full nodeDB = (%v, %d, %v), want ErrNodeDBFull", rec, gen, err)
		}
		if stored, err := db.UpdateNodeIfUnbonded(&p2p.Enode{ID: x, IP: net.IPv4(203, 0, 113, 7), UDP: 30303}, DiscV4BondExpiration); !errors.Is(err, ErrNodeDBFull) || stored {
			t.Fatalf("UpdateNodeIfUnbonded into a seed-only full nodeDB = (%v, %v), want ErrNodeDBFull", stored, err)
		}
		if hasEntry(db, x) || bondGenCount(db) != 0 {
			t.Fatal("a refused bond left an index entry or a bond generation")
		}
		if _, ok := db.Node(seed); !ok {
			t.Fatal("seed lost")
		}
		// The seed itself still bonds: it is an existing identity.
		mustCommitBond(t, db, seed, net.IPv4(198, 51, 100, 9), 35995, clk.Now())
		checkNodeDBInvariants(t, db, eng)
		checkBondGens(t, db)
	})

	t.Run("loopback and private stay exempt per IP", func(t *testing.T) {
		t.Parallel()
		eng := storage.NewMemEngine()
		defer eng.Close()
		clk := common.NewMockClock(time.Unix(1_703_300_000, 0).UTC())
		db := newBoundedNodeDB(t, eng, clk, 64, 2)
		ids := genNodeIDs(t, 20)
		for i, id := range ids {
			ip := net.IPv4(127, 0, 0, 1)
			if i%2 == 1 {
				ip = net.IPv4(10, 0, 0, 5)
			}
			mustCommitBond(t, db, id, ip, uint16(30000+i), clk.Now())
		}
		if got := db.Len(); got != len(ids) {
			t.Fatalf("Len = %d, want every devnet/LAN identity (%d)", got, len(ids))
		}
		if got := bondGenCount(db); got != len(ids) {
			t.Fatalf("bondGens holds %d generations, want %d", got, len(ids))
		}
		checkNodeDBInvariants(t, db, eng)
	})

	t.Run("unverified records are bounded too", func(t *testing.T) {
		t.Parallel()
		eng := storage.NewMemEngine()
		defer eng.Close()
		clk := common.NewMockClock(time.Unix(1_703_400_000, 0).UTC())
		const perIP = 2
		db := newBoundedNodeDB(t, eng, clk, 64, perIP)
		ip := net.IPv4(203, 0, 113, 7)
		for i, id := range genNodeIDs(t, 4*perIP) {
			if stored, err := db.UpdateNodeIfUnbonded(&p2p.Enode{ID: id, IP: ip, UDP: uint16(30000 + i), TCP: 1}, DiscV4BondExpiration); err != nil || !stored {
				t.Fatalf("UpdateNodeIfUnbonded %d = (%v, %v)", i, stored, err)
			}
		}
		if got := db.Len(); got != perIP {
			t.Fatalf("Len = %d after unverified records from one IP, want MaxNodesPerIP %d", got, perIP)
		}
		// A bonded record is left alone, and nothing is admitted for it.
		b := genNodeIDs(t, 1)[0]
		bondIP := net.IPv4(198, 51, 100, 9)
		_, gen := mustCommitBond(t, db, b, bondIP, 30001, clk.Now())
		before := db.Len()
		if stored, err := db.UpdateNodeIfUnbonded(&p2p.Enode{ID: b, IP: bondIP, UDP: 30999, TCP: 30999}, DiscV4BondExpiration); err != nil || stored {
			t.Fatalf("UpdateNodeIfUnbonded over a bonded record = (%v, %v), want (false, nil)", stored, err)
		}
		if !db.BondCurrent(b, bondIP, 30001, gen) || db.Len() != before {
			t.Fatal("an unverified record changed a bonded one")
		}
		checkNodeDBInvariants(t, db, eng)
		checkBondGens(t, db)
	})
}

// Every bond write bumps a generation and every removal path forgets it, so
// bondGens stays within MaxNodes however many identities churn through.
func TestNodeDBBondGenerationsBoundedUnderChurn(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_703_500_000, 0).UTC())
	const maxNodes, perIP = 32, 4
	db := newBoundedNodeDB(t, eng, clk, maxNodes, perIP)

	const churn = 3000
	for i := 0; i < churn; i++ {
		id := seqNodeID(i)
		// 48 public IPs across 4 origin groups: both limits evict.
		ip := net.IPv4(byte(60+i%4), 7, byte(i%12), 1)
		at := clk.Now()
		var err error
		switch i % 3 {
		case 0:
			_, _, err = db.CommitBond(&p2p.Enode{ID: id, IP: ip, UDP: 30303, TCP: 30303}, i%2 == 0, at, at)
		case 1:
			err = db.RecordBond(&p2p.Enode{ID: id, IP: ip, UDP: 30303, TCP: 30303}, ip, at, at)
		default:
			err = db.UpdateLastPongFromIP(id, ip, at)
		}
		if err != nil {
			t.Fatalf("bond write %d: %v", i, err)
		}
		if i%64 == 0 {
			clk.Advance(time.Second)
			checkBondGens(t, db)
		}
	}
	if got := db.Len(); got != maxNodes {
		t.Fatalf("Len = %d after churn, want MaxNodes %d", got, maxNodes)
	}
	if got := bondGenCount(db); got != maxNodes {
		t.Fatalf("bondGens holds %d generations after %d identities churned, want %d", got, churn, maxNodes)
	}
	checkBondGens(t, db)
	checkNodeDBInvariants(t, db, eng)

	// DeleteNode and a findnode-failure eviction forget the generation as well.
	survivors := func() []p2p.NodeID {
		db.mu.RLock()
		defer db.mu.RUnlock()
		ids := make([]p2p.NodeID, 0, len(db.bondGens))
		for id := range db.bondGens {
			ids = append(ids, id)
		}
		return ids
	}()
	deleted, failed := survivors[0], survivors[1]
	if err := db.DeleteNode(deleted); err != nil {
		t.Fatal(err)
	}
	if _, ok := bondGenOf(db, deleted); ok {
		t.Fatal("DeleteNode kept the bond generation")
	}
	for i := 0; i < NodeDBMaxFails; i++ {
		if _, err := db.RecordFindFail(failed); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := bondGenOf(db, failed); ok || hasEntry(db, failed) {
		t.Fatal("findnode-failure eviction kept the identity or its bond generation")
	}
	checkBondGens(t, db)

	// Expiry removes the rest.
	clk.Advance(NodeDBExpiration + time.Hour)
	n, err := db.ExpireNodes(NodeDBExpiration, nil)
	if err != nil || n != maxNodes-2 {
		t.Fatalf("ExpireNodes = (%d, %v), want (%d, nil)", n, err, maxNodes-2)
	}
	if got := bondGenCount(db); got != 0 || db.Len() != 0 {
		t.Fatalf("after expiry: %d generations, %d identities, want none", got, db.Len())
	}
	checkNodeDBInvariants(t, db, eng)
}

// The bond-guarded writes carry a generation read before the eviction. They
// must neither recreate the evicted identity as an orphan (and so evict another
// one), nor match a later bond at the very same endpoint.
func TestNodeDBStaleBondWritesDoNotRecreateEvictedNode(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_703_600_000, 0).UTC())
	db := newBoundedNodeDB(t, eng, clk, 16, 1)

	// The unknown-IP bucket (per-IP bound 1) holds one identity; an orphan
	// record of x would land there and evict it.
	unknown := genNodeIDs(t, 1)[0]
	if err := db.UpdateNode(&p2p.Enode{ID: unknown, IP: net.IPv4zero, UDP: 1, TCP: 1}); err != nil {
		t.Fatal(err)
	}
	ids := genNodeIDs(t, 2)
	x, y := ids[0], ids[1]
	ip := net.IPv4(203, 0, 113, 7)
	bond := func(id p2p.NodeID, udp uint16) uint64 {
		t.Helper()
		// Not peer-confirmed, so ConfirmPeerTCP still has something to write.
		_, gen, err := db.CommitBond(&p2p.Enode{ID: id, IP: ip, UDP: udp, TCP: udp}, false, clk.Now(), clk.Now())
		if err != nil {
			t.Fatal(err)
		}
		return gen
	}
	gx := bond(x, 30001)
	clk.Advance(time.Second)
	gy := bond(y, 30002)
	if hasEntry(db, x) {
		t.Fatal("setup: x should have been evicted by y")
	}
	if _, ok := bondGenOf(db, x); ok {
		t.Fatal("eviction kept x's bond generation")
	}

	// Late writes for x, from a FINDNODE timeout and a PING that were in flight.
	if db.BondCurrent(x, ip, 30001, gx) {
		t.Fatal("evicted bond still reported current")
	}
	if evicted, charged, err := db.RecordFindFailIfCurrent(x, ip, 30001, gx); err != nil || evicted || charged {
		t.Fatalf("late RecordFindFailIfCurrent = (%v, %v, %v), want (false, false, nil)", evicted, charged, err)
	}
	if err := db.ConfirmPeerTCP(x, ip, 30001, gx, 30001); err != nil {
		t.Fatal(err)
	}
	// Generation 0 is what a caller holds for a bond loaded from disk.
	if evicted, charged, err := db.RecordFindFailIfCurrent(x, ip, 30001, 0); err != nil || evicted || charged {
		t.Fatalf("late RecordFindFailIfCurrent at generation 0 = (%v, %v, %v), want (false, false, nil)", evicted, charged, err)
	}
	if err := db.ConfirmPeerTCP(x, ip, 30001, 0, 30001); err != nil {
		t.Fatal(err)
	}
	if hasEntry(db, x) || db.FindFails(x) != 0 || db.PeerTCP(x) != 0 {
		t.Fatal("late bond-guarded write recreated the evicted identity")
	}
	if onDisk, _ := nodeIDsOnDisk(t, eng); len(onDisk) != 2 {
		t.Fatalf("engine holds %d identities, want 2", len(onDisk))
	}
	if !hasEntry(db, unknown) || !db.BondCurrent(y, ip, 30002, gy) {
		t.Fatal("late write for an evicted node evicted or changed another identity")
	}
	checkNodeDBInvariants(t, db, eng)
	checkBondGens(t, db)

	// The bonded identity is still updated.
	if err := db.ConfirmPeerTCP(y, ip, 30002, gy, 30002); err != nil || db.PeerTCP(y) != 30002 {
		t.Fatalf("ConfirmPeerTCP on the stored bond: peertcp=%d err=%v", db.PeerTCP(y), err)
	}
	if _, charged, err := db.RecordFindFailIfCurrent(y, ip, 30002, gy); err != nil || !charged || db.FindFails(y) != 1 {
		t.Fatalf("RecordFindFailIfCurrent on the stored bond: charged=%v fails=%d err=%v", charged, db.FindFails(y), err)
	}

	// x bonds again at the same endpoint (evicting y): a fresh generation, which
	// the one read before the eviction does not match.
	clk.Advance(time.Second)
	gx2 := bond(x, 30001)
	if gx2 <= gy || gx2 == gx {
		t.Fatalf("re-bond generation %d, want one newer than %d and %d", gx2, gx, gy)
	}
	if db.BondCurrent(x, ip, 30001, gx) || !db.BondCurrent(x, ip, 30001, gx2) {
		t.Fatal("a generation from before the eviction matches the re-created bond")
	}
	if _, charged, err := db.RecordFindFailIfCurrent(x, ip, 30001, gx); err != nil || charged || db.FindFails(x) != 0 {
		t.Fatalf("stale findnode failure charged to the re-created bond: charged=%v fails=%d err=%v", charged, db.FindFails(x), err)
	}
	// Likewise a TCP port signed in a PING from before the eviction: the record
	// carries the same port again, but only the current generation confirms it.
	if err := db.ConfirmPeerTCP(x, ip, 30001, gx, 30001); err != nil || db.PeerTCP(x) != 0 {
		t.Fatalf("stale ConfirmPeerTCP confirmed a port for the re-created bond: peertcp=%d err=%v", db.PeerTCP(x), err)
	}
	if err := db.ConfirmPeerTCP(x, ip, 30001, gx2, 30001); err != nil || db.PeerTCP(x) != 30001 {
		t.Fatalf("ConfirmPeerTCP at the current generation: peertcp=%d err=%v", db.PeerTCP(x), err)
	}
	if _, ok := bondGenOf(db, y); ok || hasEntry(db, y) {
		t.Fatal("y was evicted but its identity or bond generation remains")
	}
	checkNodeDBInvariants(t, db, eng)
	checkBondGens(t, db)
}

// RecordBond and UpdateLastPongFromIP prove an IP, not a UDP port. Written over
// a port-verified bond they must leave an IP-only one, even when the record and
// IP are unchanged, and retire the generation of the bond they replaced.
func TestNodeDBIPOnlyBondWritesClearVerifiedPort(t *testing.T) {
	t.Parallel()
	ip := net.IPv4(203, 0, 113, 7)
	for _, tc := range []struct {
		name  string
		write func(db *NodeDB, n *p2p.Enode, at time.Time) error
	}{
		{"RecordBond", func(db *NodeDB, n *p2p.Enode, at time.Time) error { return db.RecordBond(n, ip, at, at) }},
		{"UpdateLastPongFromIP", func(db *NodeDB, n *p2p.Enode, at time.Time) error { return db.UpdateLastPongFromIP(n.ID, ip, at) }},
		{"UpdateLastPong", func(db *NodeDB, n *p2p.Enode, at time.Time) error { return db.UpdateLastPong(n.ID, at) }},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eng := storage.NewMemEngine()
			defer eng.Close()
			clk := common.NewMockClock(time.Unix(1_703_650_000, 0).UTC())
			db := newBoundedNodeDB(t, eng, clk, 16, 4)
			id := genNodeIDs(t, 1)[0]
			rec, gen := mustCommitBond(t, db, id, ip, 30001, clk.Now())

			clk.Advance(time.Second)
			if err := tc.write(db, rec, clk.Now()); err != nil {
				t.Fatal(err)
			}
			if _, _, ok := db.BondedNode(id, DiscV4BondExpiration); ok {
				t.Fatal("an IP-only bond write left a port-verified bond in place")
			}
			if db.HasBondWithEndpoint(id, ip, 30001, DiscV4BondExpiration) || db.BondCurrent(id, ip, 30001, gen) {
				t.Fatal("the replaced bond still vouches for its endpoint or generation")
			}
			if !db.HasBondWithIP(id, ip, DiscV4BondExpiration) {
				t.Fatal("the IP-only bond itself is missing")
			}
			if g, ok := bondGenOf(db, id); !ok || g <= gen {
				t.Fatalf("bond generation = %d (present=%v), want one newer than %d", g, ok, gen)
			}
			checkNodeDBInvariants(t, db, eng)
			checkBondGens(t, db)
		})
	}
}

// A bond write whose batch fails changes nothing: not the index, not the
// identity it would have evicted, and not any bond generation.
func TestNodeDBCommitBondFailureLeavesBondsAndGenerationsIntact(t *testing.T) {
	t.Parallel()
	mem := storage.NewMemEngine()
	defer mem.Close()
	fe := &faultEngine{KVEngine: mem}
	clk := common.NewMockClock(time.Unix(1_703_700_000, 0).UTC())
	db := newBoundedNodeDB(t, fe, clk, 16, 1)
	ids := genNodeIDs(t, 2)
	x, y := ids[0], ids[1]
	ip := net.IPv4(203, 0, 113, 7)

	_, gy := mustCommitBond(t, db, y, ip, 30002, clk.Now())
	lastGen := func() uint64 {
		db.mu.RLock()
		defer db.mu.RUnlock()
		return db.lastGen
	}
	before := lastGen()

	fe.failCommits.Store(true)
	clk.Advance(time.Second)
	// A new identity that would evict y under the per-IP limit.
	if _, _, err := db.CommitBond(&p2p.Enode{ID: x, IP: ip, UDP: 30001}, true, clk.Now(), clk.Now()); !errors.Is(err, errInjected) {
		t.Fatalf("CommitBond with failing commit = %v, want injected fault", err)
	}
	// y moving to another port, and the IP-only writes.
	if _, _, err := db.CommitBond(&p2p.Enode{ID: y, IP: ip, UDP: 30009}, true, clk.Now(), clk.Now()); !errors.Is(err, errInjected) {
		t.Fatalf("re-bond with failing commit = %v, want injected fault", err)
	}
	if err := db.UpdateLastPongFromIP(y, ip, clk.Now()); !errors.Is(err, errInjected) {
		t.Fatalf("UpdateLastPongFromIP with failing commit = %v, want injected fault", err)
	}
	if err := db.RecordBond(&p2p.Enode{ID: y, IP: ip, UDP: 30009, TCP: 30009}, ip, clk.Now(), clk.Now()); !errors.Is(err, errInjected) {
		t.Fatalf("RecordBond with failing commit = %v, want injected fault", err)
	}
	if hasEntry(db, x) || bondGenCount(db) != 1 || lastGen() != before {
		t.Fatalf("failed bond writes changed the index or generations: x indexed=%v, %d generations, lastGen %d (was %d)",
			hasEntry(db, x), bondGenCount(db), lastGen(), before)
	}
	if !db.BondCurrent(y, ip, 30002, gy) {
		t.Fatal("failed bond writes replaced or evicted the existing bond")
	}
	checkNodeDBInvariants(t, db, fe)

	fe.failCommits.Store(false)
	_, gx := mustCommitBond(t, db, x, ip, 30001, clk.Now())
	if gx <= gy || hasEntry(db, y) {
		t.Fatalf("retry: generation %d (y had %d), y indexed=%v; want a newer generation and y evicted", gx, gy, hasEntry(db, y))
	}
	if _, ok := bondGenOf(db, y); ok {
		t.Fatal("retry evicted y but kept its bond generation")
	}
	checkNodeDBInvariants(t, db, fe)
	checkBondGens(t, db)
}

// Concurrent bond writes, guarded writes, reads and expiry keep the index, the
// limits and bondGens consistent (run under -race).
func TestNodeDBBondWritesConcurrentStayBounded(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_703_800_000, 0).UTC())
	const maxNodes, perIP = 24, 3
	db := newBoundedNodeDB(t, eng, clk, maxNodes, perIP)

	const workers, rounds = 8, 150
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				// Workers share a small ID space so writes for one identity race.
				id := seqNodeID((w*rounds + i) % 97)
				ip := net.IPv4(byte(70+i%3), 9, byte((w+i)%5), 1)
				udp := uint16(30000 + i%4)
				now := clk.Now()
				switch (w + i) % 6 {
				case 0, 1:
					if rec, gen, err := db.CommitBond(&p2p.Enode{ID: id, IP: ip, UDP: udp}, i%2 == 0, now, now); err == nil {
						_ = db.ConfirmPeerTCP(id, rec.IP, rec.UDP, gen, rec.TCP)
						_, _, _ = db.RecordFindFailIfCurrent(id, rec.IP, rec.UDP, gen)
					}
				case 2:
					_, _ = db.UpdateNodeIfUnbonded(&p2p.Enode{ID: id, IP: ip, UDP: udp, TCP: udp}, DiscV4BondExpiration)
				case 3:
					_ = db.UpdateLastPongFromIP(id, ip, now)
				case 4:
					if rec, gen, ok := db.BondedNode(id, DiscV4BondExpiration); ok {
						_ = db.BondCurrent(id, rec.IP, rec.UDP, gen)
						_ = db.HasBondWithEndpoint(id, rec.IP, rec.UDP, DiscV4BondExpiration)
					}
					_ = db.PeerTCP(id)
				default:
					_ = db.DeleteNode(id)
					_, _ = db.ExpireNodes(NodeDBExpiration, nil)
				}
			}
		}()
	}
	wg.Wait()

	if got := db.Len(); got > maxNodes {
		t.Fatalf("Len = %d, above MaxNodes %d", got, maxNodes)
	}
	checkNodeDBInvariants(t, db, eng)
	checkBondGens(t, db)
}
