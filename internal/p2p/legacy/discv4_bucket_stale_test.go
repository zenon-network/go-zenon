package legacy

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// LUP-168 / #33, second round: a bond is no measure of liveness. It ages out
// after DiscV4BondExpiration and the hourly ExpireNodes then deletes its nodeDB
// record, while the peer may be as alive as ever. A full bucket therefore gives
// up, without a probe, only the relayed rumours this node never verified; every
// other entry leaves only after its liveness probe timed out, and a probe that
// is answered records the bond again through the bounded, indexed nodeDB write
// of LUP-169 / LUP-175 (#34, #39).

// rumourSender is a loopback discovery peer's IP: such a sender may relay any
// unicast record, including the documentation ranges these tests use.
var rumourSender = net.IPv4(127, 0, 0, 1)

// pongPeer is a minimal loopback discovery peer at a chosen distance from a
// table owner. Until silenced it answers every PING with a matching PONG
// stamped with the owner's clock, and it never sends anything else, so the
// owner's bucket changes only through the owner's own pings and probes.
type pongPeer struct {
	en     *p2p.Enode
	silent atomic.Bool
	pings  atomic.Int32 // PINGs received, answered or not
}

func startPongPeer(t *testing.T, d *DiscoveryV4, dist int) *pongPeer {
	t.Helper()
	key := grindKeyAtDist(t, d.selfHash, dist)
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(conn.LocalAddr().(*net.UDPAddr).Port)
	p := &pongPeer{en: &p2p.Enode{ID: key.NodeID(), IP: net.IPv4(127, 0, 0, 1).To4(), UDP: port, TCP: port}}
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = conn.Close()
		<-done
	})
	go func() {
		defer close(done)
		buf := make([]byte, DiscV4MaxPacketSize+1)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, mac, ptype, _, err := DecodeDiscV4Packet(buf[:n])
			if err != nil || ptype != PacketPing {
				continue
			}
			p.pings.Add(1)
			if p.silent.Load() {
				continue
			}
			pong := encodePongRLP(pongPacket{
				To:         rpcEndpoint{IP: from.IP, UDP: uint16(from.Port), TCP: uint16(from.Port)},
				ReplyTok:   mac,
				Expiration: uint64(d.clock.Now().Add(DiscV4Expiration).Unix()),
			})
			pkt, _, err := EncodeDiscV4Packet(key, PacketPong, pong)
			if err != nil {
				continue
			}
			_, _ = conn.WriteToUDP(pkt, from)
		}
	}()
	return p
}

// fillPongPeerBucket starts DiscV4BucketSize live pong peers at dist from d
// and bonds each through a real d.Ping, filling the bucket. The first peer
// returned is the bucket's tail.
func fillPongPeerBucket(t *testing.T, ctx context.Context, d *DiscoveryV4, dist int) ([]*pongPeer, []p2p.NodeID) {
	t.Helper()
	var (
		peers []*pongPeer
		ids   []p2p.NodeID
	)
	for len(peers) < DiscV4BucketSize {
		p := startPongPeer(t, d, dist)
		if err := d.Ping(ctx, p.en); err != nil {
			t.Fatalf("Ping live peer %d: %v", len(peers), err)
		}
		peers = append(peers, p)
		ids = append(ids, p.en.ID)
	}
	s := snapshotBucket(d, dist)
	assertSameMembers(t, "bucket after fill", s.entries, ids)
	if s.entries[len(s.entries)-1] != ids[0] {
		t.Fatal("setup: first live peer is not the bucket's tail")
	}
	if rumourCount(d) != 0 {
		t.Fatal("setup: a peer bonded by a real Ping->Pong is tracked as a rumour")
	}
	return peers, ids
}

// ageBonds advances the clock past DiscV4BondExpiration, so that none of peers
// holds a live bond with d any more. With expire it also runs the hourly nodeDB
// expiry, which deletes their aged records outright.
func ageBonds(t *testing.T, d *DiscoveryV4, clock *common.MockClock, peers []*pongPeer, expire bool) {
	t.Helper()
	clock.Advance(DiscV4BondExpiration + time.Second)
	if expire {
		n, err := d.db.ExpireNodes(NodeDBExpiration, d.seedIDs)
		if err != nil || n != len(peers) {
			t.Fatalf("ExpireNodes = %d, %v; want all %d aged records deleted", n, err, len(peers))
		}
	}
	for _, p := range peers {
		if d.isBondedEntry(p.en) || d.db.HasBondWithIP(p.en.ID, p.en.IP, DiscV4BondExpiration) {
			t.Fatalf("setup: %s still holds a live bond after aging", p.en.ID.ShortHex())
		}
		if _, persisted := d.db.Node(p.en.ID); persisted == expire {
			t.Fatalf("setup: %s persisted=%v after aging with expire=%v", p.en.ID.ShortHex(), persisted, expire)
		}
	}
}

func rumourCount(d *DiscoveryV4) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.rumours)
}

// isRumour reports whether the bucket entry for id is tracked as never verified.
func isRumour(d *DiscoveryV4, dist int, id p2p.NodeID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, n := range d.buckets[dist] {
		if n.ID == id {
			_, ok := d.rumours[n]
			return ok
		}
	}
	return false
}

// addRumours appends count relayed, never-verified records at dist through
// addCandidateNode and returns their IDs in bucket order.
func addRumours(t *testing.T, d *DiscoveryV4, dist, count int, ipPrefix byte) []p2p.NodeID {
	t.Helper()
	var ids []p2p.NodeID
	for i := 0; i < count; i++ {
		k := grindKeyAtDist(t, d.selfHash, dist)
		d.addCandidateNode(rumourSender, &p2p.Enode{ID: k.NodeID(), IP: net.IPv4(192, 0, 2, ipPrefix+byte(i)), UDP: 30303, TCP: 30303})
		if !isRumour(d, dist, k.NodeID()) {
			t.Fatalf("rumour %d not appended as a never-verified entry", i)
		}
		ids = append(ids, k.NodeID())
	}
	return ids
}

var staleBondCases = []struct {
	name string
	// expire also runs the hourly ExpireNodes after the bonds aged out, so
	// the peers' nodeDB records are gone, not merely too old.
	expire bool
}{
	{name: "bonds-aged-out"},
	{name: "records-deleted-by-ExpireNodes", expire: true},
}

// The defect the first LUP-168 fix left open: it took "holds no live bond" for
// "may be evicted without a probe". A day after a bucket filled with 16 live
// honest peers, their bonds have aged out (and the hourly expiry has deleted
// their records), so 16 attacker ping/pongs at that distance evicted all 16
// with no probe at all. Each attacker must instead wait in the replacement list
// while the tail is really pinged; every honest peer answers, stays, and is
// bonded again.
func TestDiscoveryV4StaleBondsDoNotEvictLivePeers(t *testing.T) {
	t.Parallel()
	for _, tc := range staleBondCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			clock := common.NewMockClock(time.Unix(1_700_000_000, 0))
			d := newBucketTestDiscWithClock(t, clock)
			results := make(chan probeResult, 64)
			d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
				err := d.pingLiveness(pctx, n, since)
				results <- probeResult{id: n.ID, err: err}
				return err
			}
			done := probeDoneSignal(d)
			if err := d.Start(ctx); err != nil {
				t.Fatal(err)
			}

			honest, honestIDs := fillPongPeerBucket(t, ctx, d, bucketTestDist)
			ageBonds(t, d, clock, honest, tc.expire)

			var attackers []p2p.NodeID
			for i := 0; i < DiscV4BucketSize; i++ {
				// Each answered probe rotates its tail to the front, so the
				// honest peers are probed in insertion order.
				tail := honest[i]
				if s := snapshotBucket(d, bucketTestDist); s.entries[len(s.entries)-1] != tail.en.ID {
					t.Fatalf("attacker %d: tail is not honest peer %d", i, i)
				}

				// A real ping/pong: the attacker is a bonded, verified newcomer.
				attacker := startPongPeer(t, d, bucketTestDist)
				attackers = append(attackers, attacker.en.ID)
				if err := d.Ping(ctx, attacker.en); err != nil {
					t.Fatalf("attacker %d: ping/pong: %v", i, err)
				}

				select {
				case r := <-results:
					if r.id != tail.en.ID {
						t.Fatalf("attacker %d: probed %s, want the tail %s", i, r.id.ShortHex(), tail.en.ID.ShortHex())
					}
					if r.err != nil {
						t.Fatalf("attacker %d: probe of live honest tail failed: %v", i, r.err)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("attacker %d: no tail probe ran for a bucket of live peers with stale bonds", i)
				}
				s := waitProbeDone(t, d, done, bucketTestDist)
				assertNoProbePermits(t, d)
				assertSameMembers(t, "bucket after attacker", s.entries, honestIDs)
				if containsID(s.entries, attacker.en.ID) {
					t.Fatalf("attacker %d admitted to a bucket of live honest peers", i)
				}
				if s.entries[0] != tail.en.ID {
					t.Fatalf("attacker %d: answering tail not rotated to the front", i)
				}
				// The tail's pong recorded its bond again: port-verified and indexed.
				if !d.isBondedEntry(tail.en) || !hasEntry(d.db, tail.en.ID) {
					t.Fatalf("attacker %d: answering tail not bonded again in the nodeDB", i)
				}
			}

			// 16 of 16 live honest peers kept, each after exactly one probe ping.
			s := snapshotBucket(d, bucketTestDist)
			assertSameMembers(t, "final bucket", s.entries, honestIDs)
			for i, p := range honest {
				if got := p.pings.Load(); got != 2 {
					t.Fatalf("honest peer %d received %d PINGs, want 2 (its bond and one probe)", i, got)
				}
				stored, _, ok := d.db.BondedNode(p.en.ID, DiscV4BondExpiration)
				if !ok || !sameUDPEndpoint(stored, p.en) {
					t.Fatalf("honest peer %d: bonded record %v (ok=%v), want its endpoint", i, stored, ok)
				}
			}
			if len(s.replacements) != DiscV4MaxReplacements {
				t.Fatalf("replacements = %d, want the bound %d", len(s.replacements), DiscV4MaxReplacements)
			}
			for _, id := range s.replacements {
				if !containsID(attackers, id) {
					t.Fatalf("unexpected replacement %s", id.ShortHex())
				}
			}
			if want := 2 * DiscV4BucketSize; d.db.Len() != want {
				t.Fatalf("nodeDB holds %d NodeIDs, want %d (16 honest, 16 attackers)", d.db.Len(), want)
			}
			checkBondGens(t, d.db)
		})
	}
}

// A stale bond does not protect a dead peer either: a tail that really is gone
// is still evicted and replaced, but only after its probe ping went unanswered
// (ErrPongTimeout), never before.
func TestDiscoveryV4StaleBondedDeadTailIsEvictedAfterProbeTimeout(t *testing.T) {
	t.Parallel()
	for _, tc := range staleBondCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			clock := common.NewMockClock(time.Unix(1_700_000_000, 0))
			d := newBucketTestDiscWithClock(t, clock)
			started := make(chan p2p.NodeID, 4)
			release := make(chan struct{})
			results := make(chan probeResult, 4)
			d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
				started <- n.ID
				select {
				case <-release:
				case <-pctx.Done():
					return pctx.Err()
				}
				err := d.pingLiveness(pctx, n, since)
				results <- probeResult{id: n.ID, err: err}
				return err
			}
			done := probeDoneSignal(d)
			if err := d.Start(ctx); err != nil {
				t.Fatal(err)
			}

			peers, ids := fillPongPeerBucket(t, ctx, d, bucketTestDist)
			dead, live := peers[0], ids[1:]
			ageBonds(t, d, clock, peers, tc.expire)
			dead.silent.Store(true)
			pingsBefore := dead.pings.Load()

			newcomer := startPongPeer(t, d, bucketTestDist)
			if err := d.Ping(ctx, newcomer.en); err != nil {
				t.Fatalf("newcomer ping/pong: %v", err)
			}
			select {
			case id := <-started:
				if id != dead.en.ID {
					t.Fatalf("probed %s, want the tail %s", id.ShortHex(), dead.en.ID.ShortHex())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no tail probe started")
			}

			// Probe in flight: the stale-bonded tail is still there.
			s := snapshotBucket(d, bucketTestDist)
			assertSameMembers(t, "bucket during the probe", s.entries, ids)
			if s.entries[len(s.entries)-1] != dead.en.ID || !containsID(s.replacements, newcomer.en.ID) {
				t.Fatal("stale-bonded tail evicted, or newcomer admitted, before the probe finished")
			}
			if dead.pings.Load() != pingsBefore {
				t.Fatal("setup: the held probe already pinged the tail")
			}

			close(release)
			select {
			case r := <-results:
				if !errors.Is(r.err, ErrPongTimeout) {
					t.Fatalf("probe of dead tail: err=%v, want ErrPongTimeout", r.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("dead-tail probe did not finish")
			}
			s = waitProbeDone(t, d, done, bucketTestDist)
			assertNoProbePermits(t, d)
			assertNoStrandedReplacement(t, s)

			if got := dead.pings.Load(); got != pingsBefore+1 {
				t.Fatalf("dead tail received %d probe PINGs, want exactly 1", got-pingsBefore)
			}
			if containsID(s.entries, dead.en.ID) {
				t.Fatal("dead stale-bonded tail not evicted after its probe timed out")
			}
			if len(s.entries) != DiscV4BucketSize || s.entries[0] != newcomer.en.ID || len(s.replacements) != 0 {
				t.Fatalf("bucket len=%d head=%s replacements=%d, want full with the bonded newcomer at head",
					len(s.entries), s.entries[0].ShortHex(), len(s.replacements))
			}
			for _, id := range live {
				if !containsID(s.entries, id) {
					t.Fatalf("live peer %s evicted", id.ShortHex())
				}
			}
		})
	}
}

// Relayed rumours are still given up at once: a bucket full of records this
// node never verified cannot starve verified peers out, each verified newcomer
// takes one rumour's slot without any probe, and the bucket stays full
// throughout. Once only verified entries are left, the next newcomer has to
// wait for a tail probe.
func TestDiscoveryV4RumoursAreDisplacedByVerifiedPeersWithoutProbe(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newBucketTestDisc(t)
	var probes atomic.Int32
	d.tailProbe = func(context.Context, *p2p.Enode, uint64) error {
		probes.Add(1)
		return nil
	}
	done := probeDoneSignal(d)
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}

	rumours := addRumours(t, d, bucketTestDist, DiscV4BucketSize, 1)
	if s := snapshotBucket(d, bucketTestDist); len(s.entries) != DiscV4BucketSize || rumourCount(d) != DiscV4BucketSize {
		t.Fatalf("setup: bucket len=%d rumours=%d, want a bucket full of rumours", len(s.entries), rumourCount(d))
	}
	// A full bucket takes no further rumour, and a rumour evicts nothing.
	extraKey := grindKeyAtDist(t, d.selfHash, bucketTestDist)
	d.addCandidateNode(rumourSender, &p2p.Enode{ID: extraKey.NodeID(), IP: net.IPv4(192, 0, 2, 250), UDP: 30303, TCP: 30303})
	assertSameMembers(t, "bucket of rumours", snapshotBucket(d, bucketTestDist).entries, rumours)

	var verified []p2p.NodeID
	for i := 0; i < DiscV4BucketSize; i++ {
		en := bondedSynthetic(t, d, bucketTestDist, net.IPv4(198, 51, 100, byte(i+1)))
		addNodeMustNotBlock(t, d, en)
		verified = append(verified, en.ID)

		s := snapshotBucket(d, bucketTestDist)
		if len(s.entries) != DiscV4BucketSize {
			t.Fatalf("newcomer %d: bucket len=%d, want it to stay full", i, len(s.entries))
		}
		if s.entries[0] != en.ID {
			t.Fatalf("newcomer %d: verified peer not admitted at the head of a bucket holding rumours", i)
		}
		for _, id := range verified {
			if !containsID(s.entries, id) {
				t.Fatalf("newcomer %d: verified entry %s evicted while rumours remained", i, id.ShortHex())
			}
		}
		// Rumours go tail-first, one per newcomer.
		left := rumours[:len(rumours)-(i+1)]
		for _, id := range left {
			if !containsID(s.entries, id) || !isRumour(d, bucketTestDist, id) {
				t.Fatalf("newcomer %d: more than one rumour displaced", i)
			}
		}
		if got := rumourCount(d); got != len(left) {
			t.Fatalf("newcomer %d: %d rumours tracked, want %d", i, got, len(left))
		}
		if s.replacing || len(s.replacements) != 0 || probes.Load() != 0 {
			t.Fatalf("newcomer %d: a rumour was available, yet a probe started or the newcomer was queued", i)
		}
	}
	assertSameMembers(t, "bucket after the rumours are gone", snapshotBucket(d, bucketTestDist).entries, verified)

	// No rumour left: verified entries are never given up without a probe.
	late := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 1))
	addNodeMustNotBlock(t, d, late)
	s := waitProbeDone(t, d, done, bucketTestDist)
	if probes.Load() != 1 {
		t.Fatalf("tail probes = %d, want 1 for a newcomer at a bucket of verified entries", probes.Load())
	}
	assertSameMembers(t, "bucket of verified entries", s.entries, verified)
	if len(s.replacements) != 1 || s.replacements[0] != late.ID {
		t.Fatal("newcomer at a bucket of verified entries not queued as a replacement")
	}
}

// A rumour stops being one as soon as this node verifies it, and from then on
// it is protected by the tail probe like every other verified entry, also after
// its bond aged out again.
func TestDiscoveryV4VerifiedRumourIsNotEvictedWithoutProbe(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clock := common.NewMockClock(time.Unix(1_700_000_000, 0))
	d := newBucketTestDiscWithClock(t, clock)
	started := make(chan p2p.NodeID, 4)
	d.tailProbe = func(_ context.Context, n *p2p.Enode, _ uint64) error {
		started <- n.ID
		return nil
	}
	done := probeDoneSignal(d)
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// The rumour is relayed first, so it ends up as the bucket's tail.
	rumour := addRumours(t, d, bucketTestDist, 1, 1)[0]
	fillers := fillBonded(t, d, bucketTestDist, DiscV4BucketSize-1, 111)
	if s := snapshotBucket(d, bucketTestDist); s.entries[len(s.entries)-1] != rumour {
		t.Fatal("setup: rumour is not the tail")
	}

	// It completes a Ping->Pong: its bond is committed and the table refreshed
	// with the verified record, as ping does.
	rec := bucketEntry(d, bucketTestDist, rumour)
	gen := seedBond(t, d, rec)
	if !d.refreshBonded(rec, gen) {
		t.Fatal("setup: bond not applied to the table")
	}
	if isRumour(d, bucketTestDist, rumour) || rumourCount(d) != 0 {
		t.Fatal("entry still tracked as a rumour after it was verified")
	}
	for _, en := range fillers {
		d.AddNode(en)
	}
	if s := snapshotBucket(d, bucketTestDist); s.entries[len(s.entries)-1] != rumour {
		t.Fatal("setup: verified entry not back at the tail")
	}

	// A day later its bond has aged out; it is still a verified entry.
	clock.Advance(DiscV4BondExpiration + time.Second)
	if d.isBondedEntry(rec) {
		t.Fatal("setup: bond still live")
	}
	newcomer := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 2))
	addNodeMustNotBlock(t, d, newcomer)
	select {
	case id := <-started:
		if id != rumour {
			t.Fatalf("probed %s, want the once-rumoured tail %s", id.ShortHex(), rumour.ShortHex())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("verified entry with an aged-out bond was not probed")
	}
	s := waitProbeDone(t, d, done, bucketTestDist)
	if !containsID(s.entries, rumour) || containsID(s.entries, newcomer.ID) {
		t.Fatal("verified entry evicted without a failed probe")
	}
}

// LUP-168 x LUP-169 x LUP-175 (#33 x #34 x #39): the bond a tail probe records
// again goes through the bounded nodeDB's writeLocked, like every other bond.
// It is therefore indexed (the hourly expiry judges it by its new Pong time and
// Len counts it), port-verified (":bondport" names the probed endpoint), has a
// fresh generation that is dropped with the identity, and for a NodeID the
// nodeDB no longer holds it is a whole admitted identity, never loose keys.
func TestDiscoveryV4TailProbeBondRefreshStaysIndexed(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clock := common.NewMockClock(time.Unix(1_700_000_000, 0))
	eng := storage.NewMemEngine()
	db := newBoundedNodeDB(t, eng, clock, 4*DiscV4BucketSize, NodeDBMaxNodesPerIP)
	d, err := NewDiscoveryV4(DiscoveryV4Config{Key: mustKey(t), ListenAddr: "127.0.0.1:0", NodeDB: db, Clock: clock})
	if err != nil {
		t.Fatalf("NewDiscoveryV4: %v", err)
	}
	t.Cleanup(func() { _ = d.Stop() })
	results := make(chan probeResult, 8)
	d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
		err := d.pingLiveness(pctx, n, since)
		results <- probeResult{id: n.ID, err: err}
		return err
	}
	done := probeDoneSignal(d)
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}

	peers, _ := fillPongPeerBucket(t, ctx, d, bucketTestDist)
	first, second := peers[0], peers[1]
	firstGen, _ := bondGenOf(db, first.en.ID)
	ageBonds(t, d, clock, peers, false)

	// probeTail has a fresh bonded newcomer arrive, which makes d probe the
	// current tail, and waits for the answered probe to be applied.
	probeTail := func(want *pongPeer) {
		t.Helper()
		newcomer := startPongPeer(t, d, bucketTestDist)
		if err := d.Ping(ctx, newcomer.en); err != nil {
			t.Fatalf("newcomer ping/pong: %v", err)
		}
		select {
		case r := <-results:
			if r.id != want.en.ID || r.err != nil {
				t.Fatalf("probe of %s: err=%v, want an answered probe of %s", r.id.ShortHex(), r.err, want.en.ID.ShortHex())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no tail probe ran")
		}
		waitProbeDone(t, d, done, bucketTestDist)
	}
	// assertIndexedBond checks that p holds a live port-verified bond whose
	// Pong time at is also what the index and the persisted keys say.
	assertIndexedBond := func(what string, p *pongPeer, at time.Time) uint64 {
		t.Helper()
		id := p.en.ID
		stored, gen, ok := db.BondedNode(id, DiscV4BondExpiration)
		if !ok || !sameUDPEndpoint(stored, p.en) {
			t.Fatalf("%s: bonded record %v (ok=%v), want a live bond at the probed endpoint", what, stored, ok)
		}
		db.mu.RLock()
		e := db.entries[id]
		var idxPong int64
		var idxBondIP net.IP
		if e != nil {
			idxPong, idxBondIP = e.lastPong, e.bondIP
		}
		bondIP, bondPort, lastPong := db.bondEndpointLocked(id)
		db.mu.RUnlock()
		if e == nil {
			t.Fatalf("%s: refreshed bond is not in the nodeDB index", what)
		}
		if idxPong != at.Unix() || !lastPong.Equal(at) {
			t.Fatalf("%s: Pong time index=%d disk=%v, want %v in both", what, idxPong, lastPong, at)
		}
		if bondPort != p.en.UDP || !sameIP(bondIP, p.en.IP) || !sameIP(idxBondIP, p.en.IP) {
			t.Fatalf("%s: bond endpoint %s:%d (index IP %s), want %s:%d", what, bondIP, bondPort, idxBondIP, p.en.IP, p.en.UDP)
		}
		if got, held := bondGenOf(db, id); !held || got != gen || gen == 0 {
			t.Fatalf("%s: bond generation %d (held=%v), want the live bond's %d", what, got, held, gen)
		}
		checkNodeDBInvariants(t, db, eng)
		checkBondGens(t, db)
		return gen
	}

	// 1. An aged-out bond whose record is still persisted is renewed in place.
	probeTail(first)
	refreshedAt := clock.Now()
	if gen := assertIndexedBond("renewed bond", first, refreshedAt); gen <= firstGen {
		t.Fatalf("renewed bond generation %d, want one after %d", gen, firstGen)
	}
	if want := DiscV4BucketSize + 1; db.Len() != want {
		t.Fatalf("Len = %d after renewing a persisted NodeID, want %d", db.Len(), want)
	}

	// 2. The index knows the new Pong time: the hourly expiry deletes the 15
	// records that are still aged and keeps the renewed one.
	clock.Advance(time.Hour)
	deleted, err := db.ExpireNodes(NodeDBExpiration, d.seedIDs)
	if err != nil || deleted != DiscV4BucketSize-1 {
		t.Fatalf("ExpireNodes = %d, %v; want the %d aged records deleted", deleted, err, DiscV4BucketSize-1)
	}
	assertIndexedBond("renewed bond after ExpireNodes", first, refreshedAt)
	if db.Len() != 2 {
		t.Fatalf("Len = %d, want 2 (the renewed peer and the newcomer)", db.Len())
	}

	// 3. The next tail is a verified table entry with no nodeDB record at all.
	// Its answered probe admits it again as a whole, indexed identity.
	if hasEntry(db, second.en.ID) {
		t.Fatal("setup: second peer still persisted")
	}
	probeTail(second)
	assertIndexedBond("re-admitted bond", second, clock.Now())
	if db.Len() != 4 {
		t.Fatalf("Len = %d, want 4 after re-admitting one NodeID and bonding one newcomer", db.Len())
	}

	// 4. Nothing outlives its identity: once these bonds age out as well, the
	// expiry removes every key and every bond generation.
	clock.Advance(NodeDBExpiration + time.Second)
	if deleted, err := db.ExpireNodes(NodeDBExpiration, d.seedIDs); err != nil || deleted != 4 {
		t.Fatalf("final ExpireNodes = %d, %v; want 4", deleted, err)
	}
	if ids, keys := nodeIDsOnDisk(t, eng); len(ids) != 0 || keys != 0 || db.Len() != 0 || bondGenCount(db) != 0 {
		t.Fatalf("after expiry: %d NodeIDs / %d keys on disk, Len=%d, %d bond generations; want none",
			len(ids), keys, db.Len(), bondGenCount(db))
	}
}

// A peer that answered its probe is alive whatever the nodeDB can record: a
// failed bond write keeps it in the bucket and leaves no partial identity.
func TestDiscoveryV4TailProbeAnsweredButUnrecordedKeepsTail(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clock := common.NewMockClock(time.Unix(1_700_000_000, 0))
	eng := &faultEngine{KVEngine: storage.NewMemEngine()}
	db := newBoundedNodeDB(t, eng, clock, NodeDBMaxNodes, NodeDBMaxNodesPerIP)
	d, err := NewDiscoveryV4(DiscoveryV4Config{Key: mustKey(t), ListenAddr: "127.0.0.1:0", NodeDB: db, Clock: clock})
	if err != nil {
		t.Fatalf("NewDiscoveryV4: %v", err)
	}
	t.Cleanup(func() { _ = d.Stop() })
	started := make(chan p2p.NodeID, 4)
	release := make(chan struct{})
	results := make(chan probeResult, 4)
	d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
		started <- n.ID
		select {
		case <-release:
		case <-pctx.Done():
			return pctx.Err()
		}
		err := d.pingLiveness(pctx, n, since)
		results <- probeResult{id: n.ID, err: err}
		return err
	}
	done := probeDoneSignal(d)
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}

	peers, ids := fillPongPeerBucket(t, ctx, d, bucketTestDist)
	tail := peers[0]
	ageBonds(t, d, clock, peers, true)

	newcomer := startPongPeer(t, d, bucketTestDist)
	if err := d.Ping(ctx, newcomer.en); err != nil {
		t.Fatalf("newcomer ping/pong: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no tail probe started")
	}
	eng.failCommits.Store(true)
	close(release)
	select {
	case r := <-results:
		if r.err != nil {
			t.Fatalf("answered probe reported %v, want nil: the peer is alive", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tail probe did not finish")
	}
	s := waitProbeDone(t, d, done, bucketTestDist)
	eng.failCommits.Store(false)

	assertSameMembers(t, "bucket after an unrecorded pong", s.entries, ids)
	if s.entries[0] != tail.en.ID {
		t.Fatal("answering tail not rotated to the front")
	}
	if hasEntry(db, tail.en.ID) || d.isBondedEntry(tail.en) {
		t.Fatal("failed bond write left the tail bonded or indexed")
	}
	if _, held := bondGenOf(db, tail.en.ID); held {
		t.Fatal("failed bond write left a bond generation")
	}
	checkNodeDBInvariants(t, db, eng)
	checkBondGens(t, db)
}

// NodeDB.RefreshBond is CommitBond for a liveness probe's Pong: indexed,
// bounded and port-verified, except that it never replaces a bond made after
// the probe started.
func TestNodeDBRefreshBond(t *testing.T) {
	t.Parallel()
	ipA, ipB := net.IPv4(192, 0, 2, 1), net.IPv4(198, 51, 100, 1)
	open := func(t *testing.T, maxNodes int) (*NodeDB, storage.KVEngine, *common.MockClock) {
		t.Helper()
		clock := common.NewMockClock(time.Unix(1_700_000_000, 0))
		eng := storage.NewMemEngine()
		return newBoundedNodeDB(t, eng, clock, maxNodes, NodeDBMaxNodesPerIP), eng, clock
	}
	refresh := func(t *testing.T, db *NodeDB, n *p2p.Enode, since uint64, at time.Time) (*p2p.Enode, uint64, bool) {
		t.Helper()
		stored, gen, ok, err := db.RefreshBond(n, since, at, at)
		if err != nil {
			t.Fatalf("RefreshBond: %v", err)
		}
		return stored, gen, ok
	}

	t.Run("renews-an-aged-out-bond-in-place", func(t *testing.T) {
		t.Parallel()
		db, eng, clock := open(t, 8)
		id := genNodeIDs(t, 1)[0]
		rec, gen := mustCommitBond(t, db, id, ipA, 30303, clock.Now())
		if got := db.BondGeneration(id); got != gen {
			t.Fatalf("BondGeneration = %d, want %d", got, gen)
		}
		clock.Advance(DiscV4BondExpiration + time.Second)
		if _, _, ok := db.BondedNode(id, DiscV4BondExpiration); ok {
			t.Fatal("setup: bond still live")
		}

		stored, newGen, ok := refresh(t, db, rec, gen, clock.Now())
		if !ok || newGen <= gen || !sameUDPEndpoint(stored, rec) {
			t.Fatalf("RefreshBond = %v, gen %d, refreshed=%v; want the endpoint renewed with a generation after %d", stored, newGen, ok, gen)
		}
		if got, cur, live := db.BondedNode(id, DiscV4BondExpiration); !live || cur != newGen || !sameUDPEndpoint(got, rec) {
			t.Fatalf("BondedNode = %v, gen %d, ok=%v after the refresh", got, cur, live)
		}
		if !db.BondCurrent(id, ipA, 30303, newGen) || db.BondCurrent(id, ipA, 30303, gen) {
			t.Fatal("the refreshed bond did not replace the old generation")
		}
		if db.Len() != 1 {
			t.Fatalf("Len = %d, want 1", db.Len())
		}
		// Indexed by its new Pong time: not expired with the bond it renewed.
		if n, err := db.ExpireNodes(NodeDBExpiration, nil); err != nil || n != 0 {
			t.Fatalf("ExpireNodes deleted %d (%v), want the renewed bond kept", n, err)
		}
		checkNodeDBInvariants(t, db, eng)
		checkBondGens(t, db)
	})

	t.Run("leaves-a-newer-bond-untouched", func(t *testing.T) {
		t.Parallel()
		db, eng, clock := open(t, 8)
		id := genNodeIDs(t, 1)[0]
		old, since := mustCommitBond(t, db, id, ipA, 30303, clock.Now())
		// While the probe of the old endpoint is in flight the peer bonds
		// from another port.
		movedAt := clock.Advance(time.Minute)
		moved, movedGen := mustCommitBond(t, db, id, ipA, 30304, movedAt)

		if _, _, ok := refresh(t, db, old, since, clock.Advance(time.Second)); ok {
			t.Fatal("a pong from the older endpoint replaced a bond made after the probe started")
		}
		got, gen, live := db.BondedNode(id, DiscV4BondExpiration)
		if !live || gen != movedGen || !sameUDPEndpoint(got, moved) || !db.LastPong(id).Equal(movedAt) {
			t.Fatalf("bond = %v gen %d ok=%v lastPong %v, want the newer bond untouched", got, gen, live, db.LastPong(id))
		}
		// The same endpoint re-bonded meanwhile is newer too: nothing to add.
		if _, _, ok := refresh(t, db, moved, since, clock.Advance(time.Second)); ok {
			t.Fatal("a probe's pong replaced a later bond with the same endpoint")
		}
		if db.BondGeneration(id) != movedGen {
			t.Fatal("bond generation changed")
		}
		checkNodeDBInvariants(t, db, eng)
		checkBondGens(t, db)
	})

	t.Run("deleted-identity", func(t *testing.T) {
		t.Parallel()
		db, eng, clock := open(t, 8)
		id := genNodeIDs(t, 1)[0]
		rec, since := mustCommitBond(t, db, id, ipA, 30303, clock.Now())
		clock.Advance(NodeDBExpiration + time.Second)
		if n, err := db.ExpireNodes(NodeDBExpiration, nil); err != nil || n != 1 {
			t.Fatalf("ExpireNodes = %d, %v; want 1", n, err)
		}
		if db.BondGeneration(id) != 0 || db.Len() != 0 {
			t.Fatal("setup: identity not deleted")
		}

		// Deleted and not bonded since: the probe's pong admits it again,
		// with a generation never used before.
		_, gen, ok := refresh(t, db, rec, since, clock.Now())
		if !ok || gen <= since || db.Len() != 1 || !hasEntry(db, id) {
			t.Fatalf("RefreshBond of a deleted identity: refreshed=%v gen=%d Len=%d", ok, gen, db.Len())
		}
		if got, _, live := db.BondedNode(id, DiscV4BondExpiration); !live || !sameUDPEndpoint(got, rec) {
			t.Fatal("re-admitted identity holds no port-verified bond")
		}
		checkNodeDBInvariants(t, db, eng)

		// Deleted and bonded again while a probe was in flight: that bond is
		// newer than the probe, whatever generation the probe started from.
		if err := db.DeleteNode(id); err != nil {
			t.Fatal(err)
		}
		moved, movedGen := mustCommitBond(t, db, id, ipB, 30305, clock.Advance(time.Minute))
		if _, _, ok := refresh(t, db, rec, gen, clock.Now()); ok {
			t.Fatal("a pong from before the deletion replaced the bond made after it")
		}
		if got, cur, live := db.BondedNode(id, DiscV4BondExpiration); !live || cur != movedGen || !sameUDPEndpoint(got, moved) {
			t.Fatal("bond made after the deletion was changed")
		}
		checkNodeDBInvariants(t, db, eng)
		checkBondGens(t, db)
	})

	t.Run("admits-under-the-bounds", func(t *testing.T) {
		t.Parallel()
		db, eng, clock := open(t, 2)
		ids := genNodeIDs(t, 3)
		a, b, c := ids[0], ids[1], ids[2]
		mustCommitBond(t, db, a, ipA, 30303, clock.Now())
		mustCommitBond(t, db, b, ipA, 30304, clock.Advance(time.Second))

		// c is not persisted. Its probe's pong admits it through the same
		// bounded write: the least recently active identity makes room in
		// the same batch and loses its bond generation.
		rec := &p2p.Enode{ID: c, IP: ipB, UDP: 30305, TCP: 30305}
		if _, _, ok := refresh(t, db, rec, db.BondGeneration(c), clock.Advance(time.Second)); !ok {
			t.Fatal("unpersisted identity not admitted")
		}
		if db.Len() != 2 || !hasEntry(db, c) || hasEntry(db, a) || !hasEntry(db, b) {
			t.Fatalf("Len=%d a=%v b=%v c=%v, want the oldest identity replaced by the admitted one",
				db.Len(), hasEntry(db, a), hasEntry(db, b), hasEntry(db, c))
		}
		if _, held := bondGenOf(db, a); held {
			t.Fatal("evicted identity kept its bond generation")
		}
		if ids, _ := nodeIDsOnDisk(t, eng); len(ids) != 2 {
			t.Fatalf("%d NodeIDs on disk, want 2", len(ids))
		}
		checkNodeDBInvariants(t, db, eng)
		checkBondGens(t, db)
	})

	t.Run("records-nothing-when-full", func(t *testing.T) {
		t.Parallel()
		clock := common.NewMockClock(time.Unix(1_700_000_000, 0))
		eng := storage.NewMemEngine()
		ids := genNodeIDs(t, 2)
		seed, x := ids[0], ids[1]
		db, err := OpenNodeDBWithOptions(eng, clock, NodeDBOptions{
			Limits:       NodeDBLimits{MaxNodes: 1},
			ProtectedIDs: []p2p.NodeID{seed},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		mustCommitBond(t, db, seed, ipA, 30303, clock.Now())

		_, _, ok, err := db.RefreshBond(&p2p.Enode{ID: x, IP: ipB, UDP: 30305, TCP: 30305}, 0, clock.Now(), clock.Now())
		if !errors.Is(err, ErrNodeDBFull) || ok {
			t.Fatalf("RefreshBond at capacity = refreshed %v, %v; want ErrNodeDBFull", ok, err)
		}
		if hasEntry(db, x) || db.BondGeneration(x) != 0 || db.Len() != 1 {
			t.Fatal("a refused refresh left state behind")
		}
		checkNodeDBInvariants(t, db, eng)
		checkBondGens(t, db)

		if _, _, _, err := db.RefreshBond(&p2p.Enode{ID: x, IP: ipB}, 0, clock.Now(), clock.Now()); err == nil {
			t.Fatal("RefreshBond accepted an endpoint without a UDP port")
		}
	})
}
