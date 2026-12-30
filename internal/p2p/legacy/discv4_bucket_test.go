package legacy

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// LUP-168 / #33: a full Kademlia bucket of peers this node verified must keep
// a live least-recently-seen entry. A newcomer waits in a bounded replacement
// list while the tail is pinged off the UDP read loop, and a replacement takes
// a slot only if the tail's ping goes unanswered. Only a relayed rumour, which
// this node never verified, is given up without a probe.

const bucketTestDist = 256

// grindKeyAtDist returns a fresh key whose NodeID is at log-distance dist from selfHash.
func grindKeyAtDist(t *testing.T, selfHash [32]byte, dist int) *p2p.PrivateKey {
	t.Helper()
	for i := 0; i < 1<<16; i++ {
		k, err := p2p.GeneratePrivateKey()
		if err != nil {
			t.Fatalf("GeneratePrivateKey: %v", err)
		}
		if LogDist(selfHash, k.NodeID().KeccakHash()) == dist {
			t.Cleanup(k.Zeroize)
			return k
		}
		k.Zeroize()
	}
	t.Fatalf("no key found at distance %d", dist)
	return nil
}

func newBucketTestDisc(t *testing.T) *DiscoveryV4 {
	t.Helper()
	return newBucketTestDiscWithClock(t, nil)
}

func newBucketTestDiscWithClock(t *testing.T, clock common.Clock) *DiscoveryV4 {
	t.Helper()
	d, err := NewDiscoveryV4(DiscoveryV4Config{Key: mustKey(t), ListenAddr: "127.0.0.1:0", Clock: clock})
	if err != nil {
		t.Fatalf("NewDiscoveryV4: %v", err)
	}
	t.Cleanup(func() { _ = d.Stop() })
	return d
}

// seedBond records a port-verified bond with en's UDP endpoint in d's NodeDB,
// exactly as a completed Ping->Pong does (CommitBond), and returns its
// generation. AddNode then treats en as a verified, bonded node.
func seedBond(t *testing.T, d *DiscoveryV4, en *p2p.Enode) uint64 {
	t.Helper()
	now := d.clock.Now()
	_, gen, err := d.db.CommitBond(en, false, now, now)
	if err != nil {
		t.Fatalf("CommitBond: %v", err)
	}
	return gen
}

// bondedSynthetic returns a bonded, never-contacted node at dist from d.
func bondedSynthetic(t *testing.T, d *DiscoveryV4, dist int, ip net.IP) *p2p.Enode {
	t.Helper()
	k := grindKeyAtDist(t, d.selfHash, dist)
	en := &p2p.Enode{ID: k.NodeID(), IP: ip, UDP: 30303, TCP: 30303}
	seedBond(t, d, en)
	return en
}

// fillBonded adds count bonded synthetic nodes at dist and returns them in
// insertion order, so the first one ends up as the bucket's tail.
func fillBonded(t *testing.T, d *DiscoveryV4, dist, count int, ipPrefix byte) []*p2p.Enode {
	t.Helper()
	var out []*p2p.Enode
	for i := 0; i < count; i++ {
		en := bondedSynthetic(t, d, dist, net.IPv4(198, 51, ipPrefix, byte(i+1)))
		d.AddNode(en)
		out = append(out, en)
	}
	return out
}

type bucketState struct {
	entries      []p2p.NodeID
	replacements []p2p.NodeID
	replacing    bool
}

func snapshotBucket(d *DiscoveryV4, dist int) bucketState {
	d.mu.Lock()
	defer d.mu.Unlock()
	var s bucketState
	for _, n := range d.buckets[dist] {
		s.entries = append(s.entries, n.ID)
	}
	for _, n := range d.replacements[dist] {
		s.replacements = append(s.replacements, n.ID)
	}
	s.replacing = d.replacing[dist]
	return s
}

// bucketEntry returns a copy of the bucket entry for id, or nil.
func bucketEntry(d *DiscoveryV4, dist int, id p2p.NodeID) *p2p.Enode {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, n := range d.buckets[dist] {
		if n.ID == id {
			return copyEnode(n)
		}
	}
	return nil
}

func containsID(ids []p2p.NodeID, id p2p.NodeID) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func assertSameMembers(t *testing.T, what string, got, want []p2p.NodeID) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d entries, want %d", what, len(got), len(want))
	}
	for _, id := range want {
		if !containsID(got, id) {
			t.Fatalf("%s: %s missing", what, id.ShortHex())
		}
	}
}

// assertNoStrandedReplacement fails if the bucket has a free slot while a
// replacement is still queued for it.
func assertNoStrandedReplacement(t *testing.T, s bucketState) {
	t.Helper()
	if len(s.entries) < DiscV4BucketSize && len(s.replacements) > 0 {
		t.Fatalf("bucket left with %d entries while %d replacements are queued", len(s.entries), len(s.replacements))
	}
}

// probeDoneSignal makes d report every finished tail probe worker. Set it
// before Start.
func probeDoneSignal(d *DiscoveryV4) <-chan int {
	done := make(chan int, 64)
	d.tailProbeDone = func(dist int) { done <- dist }
	return done
}

// waitProbeDone waits until a tail probe worker for bucket dist has fully
// finished, including releasing its global permit, and returns the bucket.
func waitProbeDone(t *testing.T, d *DiscoveryV4, done <-chan int, dist int) bucketState {
	t.Helper()
	select {
	case got := <-done:
		if got != dist {
			t.Fatalf("tail probe finished for bucket %d, want %d", got, dist)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("tail probe for bucket %d did not finish within 5s", dist)
	}
	s := snapshotBucket(d, dist)
	if s.replacing {
		t.Fatalf("bucket %d still marked replacing after its probe finished", dist)
	}
	return s
}

func assertNoProbePermits(t *testing.T, d *DiscoveryV4) {
	t.Helper()
	if got := len(d.tailProbeSem); got != 0 {
		t.Fatalf("%d tail probe permits held, want 0", got)
	}
}

// startLiveNode starts a loopback discovery node at dist from d that already
// holds a bond with d, so it answers d's pings without pinging d back, and
// sends d no traffic of its own.
func startLiveNode(t *testing.T, ctx context.Context, d *DiscoveryV4, dist int) *DiscoveryV4 {
	t.Helper()
	k := grindKeyAtDist(t, d.selfHash, dist)
	live, err := NewDiscoveryV4(DiscoveryV4Config{Key: k, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("NewDiscoveryV4 live: %v", err)
	}
	t.Cleanup(func() { _ = live.Stop() })
	seedBond(t, live, d.SelfEnode())
	if err := live.Start(ctx); err != nil {
		t.Fatalf("live.Start: %v", err)
	}
	return live
}

// fillLiveBucket starts DiscV4BucketSize live loopback discovery nodes at dist
// from d and bonds each through a real d.Ping, filling the bucket. The first
// node returned is the bucket's tail.
func fillLiveBucket(t *testing.T, ctx context.Context, d *DiscoveryV4, dist int) []p2p.NodeID {
	t.Helper()
	ids := make([]p2p.NodeID, 0, DiscV4BucketSize)
	for len(ids) < DiscV4BucketSize {
		live := startLiveNode(t, ctx, d, dist)
		if err := d.Ping(ctx, live.SelfEnode()); err != nil {
			t.Fatalf("Ping live node %d: %v", len(ids), err)
		}
		ids = append(ids, live.selfID)
	}
	s := snapshotBucket(d, dist)
	assertSameMembers(t, "live bucket after fill", s.entries, ids)
	if s.entries[len(s.entries)-1] != ids[0] {
		t.Fatal("setup: first live node is not the bucket's tail")
	}
	return ids
}

// addNodeMustNotBlock calls AddNode and fails the test if it waits on the
// tail probe: AddNode runs on the UDP read loop and must never block on it.
func addNodeMustNotBlock(t *testing.T, d *DiscoveryV4, n *p2p.Enode) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.AddNode(n)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("AddNode blocked on the tail liveness probe")
	}
}

type probeResult struct {
	id  p2p.NodeID
	err error
}

// (a) A full bucket of live bonded peers is not flushed by bonded newcomers:
// each newcomer triggers a real asynchronous ping of the tail, the tail answers,
// is kept and rotates to the front, and the newcomer only lands in the bounded
// replacement list.
func TestDiscoveryV4FullBucketKeepsLiveBondedTail(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newBucketTestDisc(t)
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

	live := fillLiveBucket(t, ctx, d, bucketTestDist)

	var sybils []p2p.NodeID
	for i := 0; i < DiscV4BucketSize; i++ {
		before := snapshotBucket(d, bucketTestDist)
		tail := before.entries[len(before.entries)-1]
		// Each successful probe rotates its tail to the front, so the live
		// nodes are probed in insertion order.
		if tail != live[i] {
			t.Fatalf("sybil %d: tail is %s, want live node %d", i, tail.ShortHex(), i)
		}

		en := bondedSynthetic(t, d, bucketTestDist, net.IPv4(192, 0, 2, byte(i+1)))
		sybils = append(sybils, en.ID)
		d.AddNode(en)

		select {
		case r := <-results:
			if r.err != nil {
				t.Fatalf("sybil %d: probe of live tail %s failed: %v", i, r.id.ShortHex(), r.err)
			}
			if r.id != tail {
				t.Fatalf("sybil %d: probed %s, want the observed tail %s", i, r.id.ShortHex(), tail.ShortHex())
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("sybil %d: no tail probe started for a full bonded bucket", i)
		}
		s := waitProbeDone(t, d, done, bucketTestDist)
		assertNoProbePermits(t, d)
		assertSameMembers(t, "bucket after sybil", s.entries, live)
		if s.entries[0] != tail {
			t.Fatalf("sybil %d: answered tail %s not rotated to the front (head %s)", i, tail.ShortHex(), s.entries[0].ShortHex())
		}
		if containsID(s.entries, en.ID) {
			t.Fatalf("sybil %d admitted to a bucket of live bonded peers", i)
		}
	}

	s := snapshotBucket(d, bucketTestDist)
	assertSameMembers(t, "final bucket", s.entries, live)
	// The replacement list is bounded and keeps its older entries: only its
	// newest slot rotates once it is full.
	if len(s.replacements) != DiscV4MaxReplacements {
		t.Fatalf("replacements = %d, want bound %d", len(s.replacements), DiscV4MaxReplacements)
	}
	for i := 0; i < DiscV4MaxReplacements-1; i++ {
		if s.replacements[i] != sybils[i] {
			t.Fatalf("replacements[%d] = %s, want oldest-first %s", i, s.replacements[i].ShortHex(), sybils[i].ShortHex())
		}
	}
	if last := s.replacements[DiscV4MaxReplacements-1]; last != sybils[len(sybils)-1] {
		t.Fatalf("newest replacement slot = %s, want latest arrival %s", last.ShortHex(), sybils[len(sybils)-1].ShortHex())
	}
	// The newcomer stays a persisted dial candidate, as before the fix.
	if _, ok := d.db.Node(sybils[0]); !ok {
		t.Fatal("bonded newcomer not persisted to NodeDB")
	}
}

// (b) A dead tail is evicted, but only after its real ping went unanswered,
// and a bonded replacement takes its place in the same step. While the probe
// is in flight the bucket is unchanged and a second newcomer does not start a
// second probe.
func TestDiscoveryV4FullBucketEvictsDeadTailAfterFailedProbe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newBucketTestDisc(t)
	started := make(chan p2p.NodeID, 8)
	release := make(chan struct{})
	results := make(chan probeResult, 8)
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

	// The dead tail is a bound loopback socket that never answers.
	deadConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer deadConn.Close()
	deadKey := grindKeyAtDist(t, d.selfHash, bucketTestDist)
	deadPort := uint16(deadConn.LocalAddr().(*net.UDPAddr).Port)
	dead := &p2p.Enode{ID: deadKey.NodeID(), IP: net.IPv4(127, 0, 0, 1), UDP: deadPort, TCP: deadPort}
	seedBond(t, d, dead)
	d.AddNode(dead) // first in, so it ends up as the least-recently-seen tail

	fillers := fillBonded(t, d, bucketTestDist, DiscV4BucketSize-1, 100)
	s := snapshotBucket(d, bucketTestDist)
	if len(s.entries) != DiscV4BucketSize || s.entries[len(s.entries)-1] != dead.ID {
		t.Fatalf("setup: bucket len=%d, want full with dead node at tail", len(s.entries))
	}

	newcomer1 := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 1))
	addNodeMustNotBlock(t, d, newcomer1)
	select {
	case id := <-started:
		if id != dead.ID {
			t.Fatalf("probed %s, want the tail %s", id.ShortHex(), dead.ID.ShortHex())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no tail probe started")
	}

	// Probe in flight: nothing evicted, newcomer only queued.
	s = snapshotBucket(d, bucketTestDist)
	if !s.replacing {
		t.Fatal("replacing flag not set while probe in flight")
	}
	if s.entries[len(s.entries)-1] != dead.ID || containsID(s.entries, newcomer1.ID) {
		t.Fatal("bucket changed before the tail probe completed")
	}
	if !containsID(s.replacements, newcomer1.ID) {
		t.Fatal("newcomer not queued as replacement")
	}

	// A concurrent newcomer for the same bucket must not start a second probe.
	newcomer2 := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 2))
	addNodeMustNotBlock(t, d, newcomer2)
	select {
	case id := <-started:
		t.Fatalf("second probe (%s) started for a bucket with a probe in flight", id.ShortHex())
	default:
	}
	if got := len(d.tailProbeSem); got != 1 {
		t.Fatalf("tail probe permits in use = %d, want 1", got)
	}
	s = snapshotBucket(d, bucketTestDist)
	if len(s.replacements) != 2 || s.replacements[0] != newcomer1.ID || s.replacements[1] != newcomer2.ID {
		t.Fatalf("replacements = %d entries, want [newcomer1 newcomer2] in arrival order", len(s.replacements))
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

	if containsID(s.entries, dead.ID) {
		t.Fatal("dead tail not evicted after failed probe")
	}
	if len(s.entries) != DiscV4BucketSize {
		t.Fatalf("bucket len=%d after replacing the dead tail, want full", len(s.entries))
	}
	promoted, waiting := newcomer1.ID, newcomer2.ID
	if s.entries[0] == newcomer2.ID {
		promoted, waiting = newcomer2.ID, newcomer1.ID
	}
	if s.entries[0] != promoted {
		t.Fatalf("bucket head %s is not one of the bonded replacements", s.entries[0].ShortHex())
	}
	if containsID(s.entries, waiting) || len(s.replacements) != 1 || s.replacements[0] != waiting {
		t.Fatal("the other replacement should stay queued, not admitted")
	}
	for _, en := range fillers {
		if !containsID(s.entries, en.ID) {
			t.Fatalf("bonded filler %s evicted", en.ID.ShortHex())
		}
	}

	// The probe was a real discv4 PING from d to the dead endpoint.
	_ = deadConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, DiscV4MaxPacketSize)
	n, _, err := deadConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("dead endpoint received no probe: %v", err)
	}
	fromID, _, ptype, _, err := DecodeDiscV4Packet(buf[:n])
	if err != nil || fromID != d.selfID || ptype != PacketPing {
		t.Fatalf("dead endpoint got from=%s type=%d err=%v, want PING from table owner", fromID.ShortHex(), ptype, err)
	}
}

// Codex #1: only an unanswered ping is evidence of a dead tail. A probe that
// fails locally (the ping cannot be built or written) says nothing about the
// tail, which must stay.
func TestDiscoveryV4TailProbeLocalErrorKeepsIncumbent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// tailIP is the incumbent tail's endpoint IP.
		tailIP net.IP
		// probe returns the probe outcome for the tail.
		probe func(d *DiscoveryV4) func(context.Context, *p2p.Enode, uint64) error
	}{
		{
			// d listens on IPv4 only, so writing the real ping to an IPv6
			// endpoint fails in the local socket layer.
			name:   "real-udp-write-error",
			tailIP: net.ParseIP("2001:db8::1"),
			probe: func(d *DiscoveryV4) func(context.Context, *p2p.Enode, uint64) error {
				return d.pingLiveness
			},
		},
		{
			name:   "local-signing-error",
			tailIP: net.IPv4(198, 51, 101, 99),
			probe: func(*DiscoveryV4) func(context.Context, *p2p.Enode, uint64) error {
				return func(context.Context, *p2p.Enode, uint64) error {
					return errors.New("discv4: signing ping: key unavailable")
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			d := newBucketTestDisc(t)
			results := make(chan probeResult, 4)
			probe := tc.probe(d)
			d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
				err := probe(pctx, n, since)
				results <- probeResult{id: n.ID, err: err}
				return err
			}
			done := probeDoneSignal(d)
			if err := d.Start(ctx); err != nil {
				t.Fatal(err)
			}

			tailKey := grindKeyAtDist(t, d.selfHash, bucketTestDist)
			tail := &p2p.Enode{ID: tailKey.NodeID(), IP: tc.tailIP, UDP: 30303, TCP: 30303}
			seedBond(t, d, tail)
			d.AddNode(tail)
			fillers := fillBonded(t, d, bucketTestDist, DiscV4BucketSize-1, 101)
			before := snapshotBucket(d, bucketTestDist)
			if before.entries[len(before.entries)-1] != tail.ID {
				t.Fatal("setup: incumbent is not the tail")
			}

			newcomer := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 7))
			addNodeMustNotBlock(t, d, newcomer)
			select {
			case r := <-results:
				if r.id != tail.ID {
					t.Fatalf("probed %s, want the tail %s", r.id.ShortHex(), tail.ID.ShortHex())
				}
				if r.err == nil || errors.Is(r.err, ErrPongTimeout) {
					t.Fatalf("probe err = %v, want a local error that is not ErrPongTimeout", r.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no tail probe ran")
			}
			s := waitProbeDone(t, d, done, bucketTestDist)
			assertNoProbePermits(t, d)

			if len(s.entries) != DiscV4BucketSize || s.entries[len(s.entries)-1] != tail.ID {
				t.Fatal("incumbent tail evicted or moved after a local probe error")
			}
			for _, en := range fillers {
				if !containsID(s.entries, en.ID) {
					t.Fatalf("bonded filler %s evicted", en.ID.ShortHex())
				}
			}
			if containsID(s.entries, newcomer.ID) || len(s.replacements) != 1 || s.replacements[0] != newcomer.ID {
				t.Fatal("newcomer admitted after a local probe error, or no longer queued")
			}
		})
	}
}

// Codex #2: a successful tail probe moves the table's current entry for the
// tail to the front. A newer endpoint bonded around the probe must survive, in
// the table and in NodeDB: the probe's pong came from the older endpoint, so
// it neither moves the bond back there nor overwrites the newer bond's pong
// time.
func TestDiscoveryV4TailProbeSuccessKeepsNewerEndpoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// bondBeforeProbe commits the newer bond before the probe is
		// reserved, with its table refresh still to come (the window inside
		// ping between CommitBond and the table insert). The probe then
		// starts from the newer bond's generation, and only the replaced
		// table entry tells it that its pong is the older news. Otherwise the
		// bond is committed while the probe is in flight, after the generation
		// the probe started from.
		bondBeforeProbe bool
	}{
		{name: "bonded-during-the-probe"},
		{name: "bonded-before-the-probe-table-refreshed-during-it", bondBeforeProbe: true},
	} {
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

			live := startPongPeer(t, d, bucketTestDist)
			stale := live.en
			if err := d.Ping(ctx, stale); err != nil {
				t.Fatalf("Ping live tail: %v", err)
			}
			fillers := fillBonded(t, d, bucketTestDist, DiscV4BucketSize-1, 102)

			// The peer bonds from another UDP port (a port migration,
			// committed as a completed Ping->Pong commits it).
			newer := copyEnode(stale)
			newer.UDP, newer.TCP = stale.UDP+1, stale.TCP+7
			if newer.UDP == 0 {
				newer.UDP = 1024
			}
			var (
				bondAt      time.Time
				storedNewer *p2p.Enode
				newerGen    uint64
			)
			commitNewer := func() {
				t.Helper()
				bondAt = clock.Advance(5 * time.Second)
				var err error
				if storedNewer, newerGen, err = d.db.CommitBond(newer, true, bondAt, bondAt); err != nil {
					t.Fatalf("CommitBond newer endpoint: %v", err)
				}
			}
			if tc.bondBeforeProbe {
				commitNewer()
			}

			newcomer := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 8))
			addNodeMustNotBlock(t, d, newcomer)
			select {
			case id := <-started:
				if id != stale.ID {
					t.Fatalf("probed %s, want the live tail %s", id.ShortHex(), stale.ID.ShortHex())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no tail probe started")
			}
			if got := bucketEntry(d, bucketTestDist, stale.ID); got.UDP != stale.UDP {
				t.Fatalf("setup: probe started on table UDP %d, want the older %d", got.UDP, stale.UDP)
			}

			// While the probe is in flight the newer bond reaches the table,
			// and its entry falls back to the tail position.
			if !tc.bondBeforeProbe {
				commitNewer()
			}
			if !d.refreshBonded(storedNewer, newerGen) {
				t.Fatal("setup: newer bond not applied to the table")
			}
			for _, en := range fillers {
				d.AddNode(en)
			}
			s := snapshotBucket(d, bucketTestDist)
			if s.entries[len(s.entries)-1] != stale.ID {
				t.Fatal("setup: refreshed tail not back at the tail")
			}
			if got := bucketEntry(d, bucketTestDist, stale.ID); got.UDP != newer.UDP {
				t.Fatalf("setup: table UDP %d, want newer %d", got.UDP, newer.UDP)
			}

			pongAt := clock.Advance(10 * time.Second)
			close(release)
			select {
			case r := <-results:
				if r.err != nil {
					t.Fatalf("probe of live tail failed: %v", r.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("tail probe did not finish")
			}
			s = waitProbeDone(t, d, done, bucketTestDist)

			if live.pings.Load() != 2 {
				t.Fatalf("older endpoint received %d PINGs, want 2 (its bond and the probe)", live.pings.Load())
			}
			if s.entries[0] != stale.ID {
				t.Fatalf("answered tail not rotated to the front (head %s)", s.entries[0].ShortHex())
			}
			got := bucketEntry(d, bucketTestDist, stale.ID)
			if got.TCP != newer.TCP || got.UDP != newer.UDP || !got.IP.Equal(newer.IP) {
				t.Fatalf("table entry = %s:%d/%d, want newer endpoint %s:%d/%d", got.IP, got.UDP, got.TCP, newer.IP, newer.UDP, newer.TCP)
			}
			stored, gen, ok := d.db.BondedNode(stale.ID, DiscV4BondExpiration)
			if !ok || stored.UDP != newer.UDP || stored.TCP != newer.TCP {
				t.Fatalf("NodeDB bonded record = %v (ok=%v), want the newer endpoint :%d/%d", stored, ok, newer.UDP, newer.TCP)
			}
			if gen != newerGen {
				t.Fatalf("bond generation = %d, want the newer bond's %d: the older endpoint's pong replaced it", gen, newerGen)
			}
			if d.db.HasBondWithEndpoint(stale.ID, stale.IP, stale.UDP, DiscV4BondExpiration) {
				t.Fatal("the probe's pong moved the bond back to the older endpoint")
			}
			if lp := d.db.LastPong(stale.ID); !lp.Equal(bondAt) || lp.Equal(pongAt) {
				t.Fatalf("LastPong = %v, want the newer bond's pong time %v", lp, bondAt)
			}
			if len(s.entries) != DiscV4BucketSize || containsID(s.entries, newcomer.ID) || !containsID(s.replacements, newcomer.ID) {
				t.Fatal("live tail probe changed bucket membership")
			}
		})
	}
}

// Codex #3: the replacement's bond is checked without d.mu, and the result is
// applied to its current record matched by NodeID. A refresh during the check
// must neither strand the bucket with a free slot and a queued bonded
// replacement, nor promote a record whose endpoint was not checked.
func TestDiscoveryV4DeadTailPromotesRefreshedReplacementByID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// refresh returns the replacement's record as re-added during its
		// bond check, after putting NodeDB in the state that makes AddNode
		// queue exactly that record.
		refresh func(t *testing.T, d *DiscoveryV4, r *p2p.Enode) *p2p.Enode
		// promoted says whether the refreshed record should enter the bucket.
		promoted bool
	}{
		{
			// The peer confirms another TCP port: the same UDP endpoint in a
			// new record, promoted on the strength of the first check.
			name: "same-endpoint-new-tcp",
			refresh: func(t *testing.T, d *DiscoveryV4, r *p2p.Enode) *p2p.Enode {
				c := copyEnode(r)
				c.TCP = 40404
				if _, _, err := d.db.CommitBond(c, true, d.clock.Now(), d.clock.Now()); err != nil {
					t.Fatalf("CommitBond: %v", err)
				}
				return c
			},
			promoted: true,
		},
		{
			// The peer re-bonded from another UDP endpoint: that endpoint
			// needs its own check.
			name: "new-bonded-endpoint",
			refresh: func(t *testing.T, d *DiscoveryV4, r *p2p.Enode) *p2p.Enode {
				c := copyEnode(r)
				c.IP, c.UDP = net.IPv4(203, 0, 113, 77), 30304
				seedBond(t, d, c)
				return c
			},
			promoted: true,
		},
		{
			// The bond is gone and the record names an endpoint that never
			// answered: it must not be promoted on the old endpoint's check.
			name: "new-unbonded-endpoint",
			refresh: func(t *testing.T, d *DiscoveryV4, r *p2p.Enode) *p2p.Enode {
				if err := d.db.DeleteNode(r.ID); err != nil {
					t.Fatalf("DeleteNode: %v", err)
				}
				c := copyEnode(r)
				c.IP = net.IPv4(203, 0, 113, 78)
				return c
			},
			promoted: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			d := newBucketTestDisc(t)
			releaseProbe := make(chan struct{})
			d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
				select {
				case <-releaseProbe:
					return ErrPongTimeout
				case <-pctx.Done():
					return pctx.Err()
				}
			}
			checked := make(chan *p2p.Enode, 8)
			resume := make(chan struct{})
			var checks atomic.Int32
			d.replacementBondChecked = func(_ int, cand *p2p.Enode) {
				checked <- copyEnode(cand)
				if checks.Add(1) == 1 {
					<-resume // hold only the first check open
				}
			}
			done := probeDoneSignal(d)
			if err := d.Start(ctx); err != nil {
				t.Fatal(err)
			}

			entries := fillBonded(t, d, bucketTestDist, DiscV4BucketSize, 103)
			deadTail := entries[0]
			repl := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 9))
			addNodeMustNotBlock(t, d, repl)
			close(releaseProbe)

			select {
			case c := <-checked:
				if c.ID != repl.ID {
					t.Fatalf("bond check for %s, want the replacement %s", c.ID.ShortHex(), repl.ID.ShortHex())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("replacement bond check never ran")
			}
			// The bucket is still full: the dead tail leaves only together
			// with the promotion.
			if s := snapshotBucket(d, bucketTestDist); len(s.entries) != DiscV4BucketSize || !containsID(s.entries, deadTail.ID) {
				t.Fatal("dead tail evicted before a replacement was verified")
			}

			refreshed := tc.refresh(t, d, repl)
			d.AddNode(refreshed) // bucket full: refreshes the queued record
			if s := snapshotBucket(d, bucketTestDist); len(s.replacements) != 1 || s.replacements[0] != repl.ID {
				t.Fatal("refresh did not update the queued replacement in place")
			}
			d.mu.Lock()
			queued := copyEnode(d.replacements[bucketTestDist][0])
			d.mu.Unlock()
			if queued.TCP != refreshed.TCP || queued.UDP != refreshed.UDP || !queued.IP.Equal(refreshed.IP) {
				t.Fatalf("queued replacement = %s:%d/%d, want the refreshed record %s:%d/%d",
					queued.IP, queued.UDP, queued.TCP, refreshed.IP, refreshed.UDP, refreshed.TCP)
			}
			close(resume)

			s := waitProbeDone(t, d, done, bucketTestDist)
			assertNoProbePermits(t, d)
			assertNoStrandedReplacement(t, s)
			if containsID(s.entries, deadTail.ID) {
				t.Fatal("dead tail not evicted")
			}
			if !tc.promoted {
				if containsID(s.entries, repl.ID) || len(s.replacements) != 0 {
					t.Fatal("replacement without a bond for its current endpoint was promoted or kept")
				}
				if len(s.entries) != DiscV4BucketSize-1 {
					t.Fatalf("bucket len=%d, want the dead tail's slot free", len(s.entries))
				}
				return
			}
			if len(s.entries) != DiscV4BucketSize || s.entries[0] != repl.ID || len(s.replacements) != 0 {
				t.Fatalf("bucket len=%d head=%s replacements=%d, want full with the replacement at head",
					len(s.entries), s.entries[0].ShortHex(), len(s.replacements))
			}
			got := bucketEntry(d, bucketTestDist, repl.ID)
			if got.TCP != refreshed.TCP || got.UDP != refreshed.UDP || !got.IP.Equal(refreshed.IP) {
				t.Fatalf("promoted %s:%d/%d, want the refreshed record %s:%d/%d", got.IP, got.UDP, got.TCP, refreshed.IP, refreshed.UDP, refreshed.TCP)
			}
			if !sameUDPEndpoint(refreshed, repl) {
				// A new endpoint must have had its own bond check.
				select {
				case c := <-checked:
					if !sameUDPEndpoint(c, refreshed) {
						t.Fatalf("re-check used endpoint %s:%d, want %s:%d", c.IP, c.UDP, refreshed.IP, refreshed.UDP)
					}
				default:
					t.Fatal("refreshed endpoint promoted without a bond check")
				}
			}
		})
	}
}

// Replacements whose bond lapsed while queued are dropped, and a bonded one
// is promoted, whatever order the random pick tries them in.
func TestDiscoveryV4DeadTailPromotesOnlyBondedReplacement(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newBucketTestDisc(t)
	releaseProbe := make(chan struct{})
	d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
		select {
		case <-releaseProbe:
			return ErrPongTimeout
		case <-pctx.Done():
			return pctx.Err()
		}
	}
	done := probeDoneSignal(d)
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	entries := fillBonded(t, d, bucketTestDist, DiscV4BucketSize, 104)

	// AddNode's callers hold a bond; queuing these without one stands in for
	// bonds that lapsed while the nodes waited.
	var lapsed []p2p.NodeID
	for i := 0; i < 4; i++ {
		k := grindKeyAtDist(t, d.selfHash, bucketTestDist)
		d.AddNode(&p2p.Enode{ID: k.NodeID(), IP: net.IPv4(192, 0, 2, byte(50+i)), UDP: 30303, TCP: 30303})
		lapsed = append(lapsed, k.NodeID())
	}
	bonded := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 10))
	d.AddNode(bonded)
	close(releaseProbe)

	s := waitProbeDone(t, d, done, bucketTestDist)
	assertNoStrandedReplacement(t, s)
	if containsID(s.entries, entries[0].ID) {
		t.Fatal("dead tail not evicted")
	}
	if len(s.entries) != DiscV4BucketSize || s.entries[0] != bonded.ID {
		t.Fatal("bonded replacement not promoted into the dead tail's slot")
	}
	for _, id := range lapsed {
		if containsID(s.entries, id) {
			t.Fatalf("unbonded replacement %s promoted", id.ShortHex())
		}
	}
	for _, id := range s.replacements {
		if !containsID(lapsed, id) {
			t.Fatalf("unexpected replacement %s left queued", id.ShortHex())
		}
	}
}

// Codex #7: a burst of newcomers cannot flush earlier replacements. A full
// list keeps its older entries and only its newest slot rotates, and not even
// that one while it holds the trigger of an in-flight probe.
func TestDiscoveryV4FullBucketReplacementBurstKeepsOlderReplacements(t *testing.T) {
	t.Parallel()

	t.Run("older-replacements-kept", func(t *testing.T) {
		t.Parallel()
		d := newBucketTestDisc(t) // not started: no probes
		fillBonded(t, d, bucketTestDist, DiscV4BucketSize, 105)
		var honest []*p2p.Enode
		for i := 0; i < DiscV4MaxReplacements; i++ {
			en := bondedSynthetic(t, d, bucketTestDist, net.IPv4(192, 0, 2, byte(i+1)))
			d.AddNode(en)
			honest = append(honest, en)
		}
		var sybils []p2p.NodeID
		for i := 0; i < DiscV4MaxReplacements; i++ {
			en := bondedSynthetic(t, d, bucketTestDist, net.IPv4(198, 18, 0, byte(i+1)))
			d.AddNode(en)
			sybils = append(sybils, en.ID)
		}
		// A queued node that re-arrives keeps its place, with its record as
		// NodeDB now holds it (here a newly confirmed TCP port).
		again := copyEnode(honest[3])
		again.TCP = 40001
		if _, _, err := d.db.CommitBond(again, true, d.clock.Now(), d.clock.Now()); err != nil {
			t.Fatalf("CommitBond: %v", err)
		}
		d.AddNode(again)

		s := snapshotBucket(d, bucketTestDist)
		if len(s.replacements) != DiscV4MaxReplacements {
			t.Fatalf("replacements = %d, want %d", len(s.replacements), DiscV4MaxReplacements)
		}
		for i := 0; i < DiscV4MaxReplacements-1; i++ {
			if s.replacements[i] != honest[i].ID {
				t.Fatalf("replacements[%d] = %s, want earlier replacement %s", i, s.replacements[i].ShortHex(), honest[i].ID.ShortHex())
			}
		}
		if s.replacements[DiscV4MaxReplacements-1] != sybils[len(sybils)-1] {
			t.Fatal("newest slot does not hold the latest arrival")
		}
		d.mu.Lock()
		gotTCP := d.replacements[bucketTestDist][3].TCP
		d.mu.Unlock()
		if gotTCP != again.TCP {
			t.Fatalf("re-arrived replacement TCP %d, want refreshed %d", gotTCP, again.TCP)
		}
	})

	t.Run("probe-trigger-pinned", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		d := newBucketTestDisc(t)
		started := make(chan p2p.NodeID, 4)
		releaseProbe := make(chan struct{})
		d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
			started <- n.ID
			select {
			case <-releaseProbe:
				return ErrPongTimeout
			case <-pctx.Done():
				return pctx.Err()
			}
		}
		done := probeDoneSignal(d)

		// Before Start no probe can run, so these just queue.
		entries := fillBonded(t, d, bucketTestDist, DiscV4BucketSize, 106)
		var queued []p2p.NodeID
		for i := 0; i < DiscV4MaxReplacements-1; i++ {
			en := bondedSynthetic(t, d, bucketTestDist, net.IPv4(192, 0, 2, byte(i+1)))
			d.AddNode(en)
			queued = append(queued, en.ID)
		}
		if err := d.Start(ctx); err != nil {
			t.Fatal(err)
		}

		trigger := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 11))
		addNodeMustNotBlock(t, d, trigger)
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("trigger started no probe")
		}
		queued = append(queued, trigger.ID)

		var sybils []p2p.NodeID
		for i := 0; i < DiscV4MaxReplacements; i++ {
			en := bondedSynthetic(t, d, bucketTestDist, net.IPv4(198, 18, 1, byte(i+1)))
			addNodeMustNotBlock(t, d, en)
			sybils = append(sybils, en.ID)
		}
		s := snapshotBucket(d, bucketTestDist)
		if len(s.replacements) != len(queued) {
			t.Fatalf("replacements = %d, want %d", len(s.replacements), len(queued))
		}
		for i, id := range queued {
			if s.replacements[i] != id {
				t.Fatalf("replacements[%d] displaced during the probe", i)
			}
		}

		close(releaseProbe)
		s = waitProbeDone(t, d, done, bucketTestDist)
		assertNoStrandedReplacement(t, s)
		if containsID(s.entries, entries[0].ID) || len(s.entries) != DiscV4BucketSize {
			t.Fatal("dead tail not replaced")
		}
		if !containsID(queued, s.entries[0]) {
			t.Fatalf("promoted %s, which was not an earlier replacement", s.entries[0].ShortHex())
		}
		for _, id := range sybils {
			if containsID(s.entries, id) || containsID(s.replacements, id) {
				t.Fatalf("burst arrival %s displaced an earlier replacement", id.ShortHex())
			}
		}
		if len(s.replacements) != len(queued)-1 {
			t.Fatalf("replacements = %d after one promotion, want %d", len(s.replacements), len(queued)-1)
		}
	})
}

// A tail refreshed while its probe is in flight is a new entry: the probe's
// failure must not evict it.
func TestDiscoveryV4TailRefreshedDuringProbeIsNotEvicted(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newBucketTestDisc(t)
	started := make(chan p2p.NodeID, 4)
	release := make(chan struct{})
	d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
		started <- n.ID
		select {
		case <-release:
			return ErrPongTimeout
		case <-pctx.Done():
			return pctx.Err()
		}
	}
	done := probeDoneSignal(d)
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}

	all := fillBonded(t, d, bucketTestDist, DiscV4BucketSize, 107)
	tail := all[0]
	newcomer := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 9))
	addNodeMustNotBlock(t, d, newcomer)
	select {
	case id := <-started:
		if id != tail.ID {
			t.Fatalf("probed %s, want tail %s", id.ShortHex(), tail.ID.ShortHex())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no tail probe started")
	}

	// The tail proves itself (e.g. an inbound ping) while the probe is pending,
	// then 15 refreshes push the same ID back to the tail as a new entry.
	d.AddNode(tail)
	for _, en := range all[1:] {
		d.AddNode(en)
	}
	if s := snapshotBucket(d, bucketTestDist); s.entries[len(s.entries)-1] != tail.ID {
		t.Fatal("setup: refreshed tail not back at the tail")
	}

	close(release)
	s := waitProbeDone(t, d, done, bucketTestDist)
	assertNoProbePermits(t, d)
	if !containsID(s.entries, tail.ID) {
		t.Fatal("tail refreshed during its probe was evicted by the stale probe result")
	}
	if containsID(s.entries, newcomer.ID) || !containsID(s.replacements, newcomer.ID) {
		t.Fatal("newcomer admitted without a valid eviction")
	}
}

// (c) The newcomer arrives as an inbound PING, so AddNode runs on the UDP read
// loop. The read loop must keep serving packets while the tail probe is in
// flight, and must read the live tail's pong; a synchronous probe there would
// always time out and evict the live tail.
func TestDiscoveryV4InboundPingAtFullBucketDoesNotBlockReadLoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newBucketTestDisc(t)
	started := make(chan p2p.NodeID, 8)
	release := make(chan struct{})
	results := make(chan probeResult, 8)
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
	live := fillLiveBucket(t, ctx, d, bucketTestDist)

	// sendBondedPing sends a signed PING from a bonded loopback newcomer and
	// waits for d's PONG, which only the read loop can produce.
	sendBondedPing := func(i int) p2p.NodeID {
		t.Helper()
		k := grindKeyAtDist(t, d.selfHash, bucketTestDist)
		conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		port := uint16(conn.LocalAddr().(*net.UDPAddr).Port)
		seedBond(t, d, &p2p.Enode{ID: k.NodeID(), IP: net.IPv4(127, 0, 0, 1), UDP: port, TCP: port})

		ping := encodePingRLP(pingPacket{
			Version:    DiscV4Version,
			From:       rpcEndpoint{IP: net.IPv4(127, 0, 0, 1), UDP: port, TCP: port},
			To:         d.selfEndpoint(),
			Expiration: uint64(time.Now().Add(DiscV4Expiration).Unix()),
		})
		pkt, mac, err := EncodeDiscV4Packet(k, PacketPing, ping)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.WriteToUDP(pkt, d.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, DiscV4MaxPacketSize)
		for {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				t.Fatalf("newcomer %d: no PONG from read loop: %v", i, err)
			}
			fromID, _, ptype, payload, err := DecodeDiscV4Packet(buf[:n])
			if err != nil || fromID != d.selfID || ptype != PacketPong {
				continue
			}
			pong, err := decodePongRLP(payload)
			if err == nil && bytes.Equal(pong.ReplyTok[:], mac[:]) {
				return k.NodeID()
			}
		}
	}

	waitQueued := func(id p2p.NodeID) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !containsID(snapshotBucket(d, bucketTestDist).replacements, id) {
			if time.Now().After(deadline) {
				t.Fatalf("newcomer %s never queued as replacement", id.ShortHex())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	newcomer1 := sendBondedPing(1)
	var probed p2p.NodeID
	select {
	case probed = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("inbound bonded newcomer at a full bucket started no tail probe")
	}
	if probed != live[0] {
		t.Fatalf("probed %s, want the live tail %s", probed.ShortHex(), live[0].ShortHex())
	}
	waitQueued(newcomer1)

	// The probe is held in flight. The read loop must still answer a new PING.
	newcomer2 := sendBondedPing(2)
	waitQueued(newcomer2)
	select {
	case id := <-started:
		t.Fatalf("second probe (%s) started while one is in flight", id.ShortHex())
	default:
	}

	// Let the real ping go out. Its pong is read by the same read loop.
	close(release)
	select {
	case r := <-results:
		if r.err != nil {
			t.Fatalf("probe of live tail %s failed: %v (read loop could not deliver the pong)", r.id.ShortHex(), r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tail probe did not finish")
	}
	s := waitProbeDone(t, d, done, bucketTestDist)
	assertNoProbePermits(t, d)
	assertSameMembers(t, "bucket after inbound newcomers", s.entries, live)
	if s.entries[0] != probed {
		t.Fatalf("answered tail %s not rotated to the front", probed.ShortHex())
	}
	if !containsID(s.replacements, newcomer1) || !containsID(s.replacements, newcomer2) {
		t.Fatal("inbound newcomers not kept as replacements")
	}
}

// Codex #4: a cached bond only authorizes talking to a node. Bond and a
// FindNode the node never answers must not rotate a dead tail to the front;
// a FindNode the node does answer refreshes it.
func TestDiscoveryV4CachedBondDoesNotRotateDeadTail(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newBucketTestDisc(t)
	var probes atomic.Int32
	d.tailProbe = func(context.Context, *p2p.Enode, uint64) error {
		probes.Add(1)
		return nil
	}
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}

	deadConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer deadConn.Close()
	deadKey := grindKeyAtDist(t, d.selfHash, bucketTestDist)
	deadPort := uint16(deadConn.LocalAddr().(*net.UDPAddr).Port)
	dead := &p2p.Enode{ID: deadKey.NodeID(), IP: net.IPv4(127, 0, 0, 1), UDP: deadPort, TCP: deadPort}
	seedBond(t, d, dead)
	d.AddNode(dead)
	fillBonded(t, d, bucketTestDist, DiscV4BucketSize-1, 108)

	assertDeadAtTail := func(what string) {
		t.Helper()
		s := snapshotBucket(d, bucketTestDist)
		if len(s.entries) != DiscV4BucketSize || s.entries[len(s.entries)-1] != dead.ID {
			t.Fatalf("%s rotated the silent tail away from the tail", what)
		}
	}

	if err := d.Bond(ctx, dead); err != nil {
		t.Fatalf("Bond with cached bond: %v", err)
	}
	assertDeadAtTail("Bond with a cached bond")
	if _, err := d.FindNode(ctx, dead, d.selfID); !errors.Is(err, ErrDiscTimeout) {
		t.Fatalf("FindNode to a silent node = %v, want ErrDiscTimeout", err)
	}
	assertDeadAtTail("an unanswered FindNode")
	if probes.Load() != 0 {
		t.Fatal("cached-bond traffic started a tail probe")
	}

	// A live node that answers FindNode is refreshed by the answer. Its
	// distance is 255, a separate bucket with room.
	live := startLiveNode(t, ctx, d, bucketTestDist-1)
	liveEn := live.SelfEnode()
	if err := d.Ping(ctx, liveEn); err != nil {
		t.Fatalf("Ping live node: %v", err)
	}
	fillBonded(t, d, bucketTestDist-1, 3, 109)
	if s := snapshotBucket(d, bucketTestDist-1); s.entries[len(s.entries)-1] != liveEn.ID {
		t.Fatal("setup: live node is not the tail of its bucket")
	}
	if _, err := d.FindNode(ctx, liveEn, d.selfID); err != nil {
		t.Fatalf("FindNode to live node: %v", err)
	}
	if s := snapshotBucket(d, bucketTestDist-1); s.entries[0] != liveEn.ID {
		t.Fatal("answered FindNode did not refresh the live node")
	}
}

// Codex #5: a neighbor rumor never takes a slot ahead of a queued bonded
// replacement or duplicates its ID, and the table's entries never leak out
// through addCandidateNode's input or Closest's result. The same precedence
// holds for a bonded node's stored record appended as a verified candidate.
func TestDiscoveryV4BucketCandidatePrecedenceAndPrivateCopies(t *testing.T) {
	t.Parallel()
	d := newBucketTestDisc(t)
	fillBonded(t, d, bucketTestDist, DiscV4BucketSize-2, 110)

	// Force a queued replacement next to free slots (a state the table
	// itself avoids) to check precedence directly.
	queued := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 12))
	d.mu.Lock()
	d.replacements[bucketTestDist] = []*p2p.Enode{copyEnode(queued)}
	d.mu.Unlock()

	rumorKey := grindKeyAtDist(t, d.selfHash, bucketTestDist)
	rumor := &p2p.Enode{ID: rumorKey.NodeID(), IP: net.IPv4(192, 0, 2, 200), UDP: 30303, TCP: 30303}
	verified := bondedSynthetic(t, d, bucketTestDist, net.IPv4(203, 0, 113, 13))
	d.addCandidateNode(rumourSender, rumor)
	d.addCandidateNode(rumourSender, copyEnode(queued))
	d.appendCandidate(verified, false)
	d.appendCandidate(queued, false)
	s := snapshotBucket(d, bucketTestDist)
	if len(s.entries) != DiscV4BucketSize-2 || containsID(s.entries, rumor.ID) || containsID(s.entries, queued.ID) || containsID(s.entries, verified.ID) {
		t.Fatal("candidate took a slot ahead of a queued bonded replacement")
	}

	d.mu.Lock()
	d.replacements[bucketTestDist] = nil
	d.mu.Unlock()
	d.addCandidateNode(rumourSender, rumor)
	if s := snapshotBucket(d, bucketTestDist); len(s.entries) != DiscV4BucketSize-1 || s.entries[len(s.entries)-1] != rumor.ID {
		t.Fatal("rumor not appended to a free slot")
	}
	// A bonded node's stored record is appended the same way, but it is an
	// endpoint this node verified, not a rumour.
	d.appendCandidate(verified, false)
	if s := snapshotBucket(d, bucketTestDist); len(s.entries) != DiscV4BucketSize || s.entries[len(s.entries)-1] != verified.ID {
		t.Fatal("verified candidate not appended to a free slot")
	}
	if !isRumour(d, bucketTestDist, rumor.ID) || isRumour(d, bucketTestDist, verified.ID) || rumourCount(d) != 1 {
		t.Fatal("only the relayed record must be tracked as a never-verified rumour")
	}

	// Mutating the caller's input or Closest's result leaves the table alone.
	before := make(map[p2p.NodeID]p2p.Enode)
	for _, id := range snapshotBucket(d, bucketTestDist).entries {
		before[id] = *bucketEntry(d, bucketTestDist, id)
	}
	rumor.IP[len(rumor.IP)-1] = 201
	rumor.TCP = 1
	closest := d.Closest(rumor.ID.KeccakHash(), DiscV4BucketSize)
	if len(closest) != DiscV4BucketSize {
		t.Fatalf("Closest returned %d nodes, want %d", len(closest), DiscV4BucketSize)
	}
	for _, n := range closest {
		n.IP[len(n.IP)-1]++
		n.TCP = 2
		n.UDP = 2
	}
	for id, want := range before {
		got := bucketEntry(d, bucketTestDist, id)
		if !got.IP.Equal(want.IP) || got.TCP != want.TCP || got.UDP != want.UDP {
			t.Fatalf("table entry %s changed through a caller's pointer: %s:%d/%d, want %s:%d/%d",
				id.ShortHex(), got.IP, got.UDP, got.TCP, want.IP, want.UDP, want.TCP)
		}
	}
	if got := before[rumor.ID]; !got.IP.Equal(net.IPv4(192, 0, 2, 200)) || got.TCP != 30303 {
		t.Fatal("addCandidateNode stored the caller's record instead of a copy")
	}
}

// (d) Probes are bounded (one per bucket, and by the global permit pool),
// concurrent AddNode calls are race-free, and Stop cancels in-flight probes
// promptly without evicting anything or leaking goroutines or permits.
func TestDiscoveryV4TailProbeBoundedConcurrencyAndCleanShutdown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		permits      int
		wantInFlight int
	}{
		{name: "one-per-bucket", permits: DiscV4MaxTailProbes, wantInFlight: 2},
		{name: "global-permit-bound", permits: 1, wantInFlight: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			d := newBucketTestDisc(t)
			d.tailProbeSem = make(chan struct{}, tc.permits)
			var inflight, maxInflight, calls atomic.Int32
			started := make(chan p2p.NodeID, 64)
			d.tailProbe = func(pctx context.Context, n *p2p.Enode, since uint64) error {
				cur := inflight.Add(1)
				for {
					m := maxInflight.Load()
					if cur <= m || maxInflight.CompareAndSwap(m, cur) {
						break
					}
				}
				calls.Add(1)
				started <- n.ID
				// An unresponsive peer: only shutdown ends this probe.
				<-pctx.Done()
				inflight.Add(-1)
				return pctx.Err()
			}

			dists := []int{256, 255}
			originals := make(map[int][]p2p.NodeID)
			for _, dist := range dists {
				for _, en := range fillBonded(t, d, dist, DiscV4BucketSize, byte(dist-200)) {
					originals[dist] = append(originals[dist], en.ID)
				}
			}
			if err := d.Start(ctx); err != nil {
				t.Fatal(err)
			}

			// 32 bonded newcomers, half per bucket, added from 8 goroutines
			// while readers walk the table.
			var newcomers []*p2p.Enode
			for i := 0; i < 32; i++ {
				newcomers = append(newcomers, bondedSynthetic(t, d, dists[i%2], net.IPv4(203, 0, 113, byte(i+1))))
			}
			var wg sync.WaitGroup
			for w := 0; w < 8; w++ {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					for i := w; i < len(newcomers); i += 8 {
						d.AddNode(newcomers[i])
						_ = d.Closest(newcomers[i].ID.KeccakHash(), DiscV4BucketSize)
						_ = d.TableSize()
					}
				}(w)
			}
			addsDone := make(chan struct{})
			go func() {
				wg.Wait()
				close(addsDone)
			}()
			select {
			case <-addsDone:
			case <-time.After(5 * time.Second):
				t.Fatal("concurrent AddNode calls blocked on tail liveness probes")
			}

			// Every probe that will start has been registered synchronously inside AddNode.
			for i := 0; i < tc.wantInFlight; i++ {
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatalf("probe %d of %d never started", i+1, tc.wantInFlight)
				}
			}
			replacing := 0
			for _, dist := range dists {
				s := snapshotBucket(d, dist)
				if s.replacing {
					replacing++
				}
				assertSameMembers(t, "bucket during probes", s.entries, originals[dist])
				if len(s.replacements) > DiscV4MaxReplacements {
					t.Fatalf("bucket %d: %d replacements exceed bound %d", dist, len(s.replacements), DiscV4MaxReplacements)
				}
			}
			if replacing != tc.wantInFlight || len(d.tailProbeSem) != tc.wantInFlight {
				t.Fatalf("probes in flight: replacing=%d permits=%d, want %d", replacing, len(d.tailProbeSem), tc.wantInFlight)
			}

			stopped := make(chan struct{})
			go func() {
				_ = d.Stop()
				close(stopped)
			}()
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("Stop blocked behind in-flight tail probes")
			}

			if got := inflight.Load(); got != 0 {
				t.Fatalf("%d probes still running after Stop", got)
			}
			if got, want := calls.Load(), int32(tc.wantInFlight); got != want {
				t.Fatalf("probe calls = %d, want %d", got, want)
			}
			if got := maxInflight.Load(); got != int32(tc.wantInFlight) {
				t.Fatalf("max concurrent probes = %d, want %d", got, tc.wantInFlight)
			}
			if got := d.tg.Active(); got != 0 {
				t.Fatalf("%d discovery goroutines alive after Stop", got)
			}
			assertNoProbePermits(t, d)
			for _, dist := range dists {
				s := snapshotBucket(d, dist)
				if s.replacing {
					t.Fatalf("bucket %d still marked replacing after Stop", dist)
				}
				// Shutdown is not a liveness verdict.
				assertSameMembers(t, "bucket after Stop", s.entries, originals[dist])
			}

			// AddNode after Stop must not spawn a probe or panic.
			late := bondedSynthetic(t, d, dists[0], net.IPv4(203, 0, 113, 200))
			d.AddNode(late)
			if s := snapshotBucket(d, dists[0]); s.replacing || containsID(s.entries, late.ID) {
				t.Fatal("AddNode after Stop started a probe or evicted a bonded entry")
			}
			if len(d.tailProbeSem) != 0 || calls.Load() != int32(tc.wantInFlight) {
				t.Fatal("AddNode after Stop reserved or ran a probe")
			}
		})
	}
}

// Codex #8: Stop racing concurrent AddNode calls. A probe reservation is
// registered with the TaskGroup in the same critical section that makes it,
// so once Stop returns no probe permit or replacing flag is held and every
// probe that started has finished. Probes fail fast with a local error, which
// changes nothing, so nearly every AddNode makes a fresh reservation while
// Stop runs.
func TestDiscoveryV4TailProbeStopRacingAddNode(t *testing.T) {
	t.Parallel()
	for round := 0; round < 12; round++ {
		stopRacingAddNodeRound(t, round)
	}
}

func stopRacingAddNodeRound(t *testing.T, round int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := newBucketTestDisc(t)
	var probesStarted, probesFinished atomic.Int32
	errLocal := errors.New("discv4: local send failure")
	d.tailProbe = func(context.Context, *p2p.Enode, uint64) error {
		probesStarted.Add(1)
		defer probesFinished.Add(1)
		return errLocal
	}

	dists := []int{256, 255}
	for _, dist := range dists {
		fillBonded(t, d, dist, DiscV4BucketSize, byte(dist-200))
	}
	var newcomers []*p2p.Enode
	for i := 0; i < 8; i++ {
		newcomers = append(newcomers, bondedSynthetic(t, d, dists[i%2], net.IPv4(203, 0, 113, byte(i+1))))
	}
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}

	checkQuiescent := func(when string) {
		t.Helper()
		if got := len(d.tailProbeSem); got != 0 {
			t.Fatalf("round %d %s: %d probe permits still held", round, when, got)
		}
		for _, dist := range dists {
			if snapshotBucket(d, dist).replacing {
				t.Fatalf("round %d %s: bucket %d still marked replacing", round, when, dist)
			}
		}
		if s, f := probesStarted.Load(), probesFinished.Load(); s != f {
			t.Fatalf("round %d %s: %d probes started, %d finished", round, when, s, f)
		}
		if got := d.tg.Active(); got != 0 {
			t.Fatalf("round %d %s: %d discovery goroutines alive", round, when, got)
		}
	}

	stopDone := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			// Keep adding until Stop has returned, then a little longer.
			for i, after := w, 0; after < 32; i++ {
				select {
				case <-stopDone:
					after++
				default:
				}
				d.AddNode(newcomers[i%len(newcomers)])
			}
		}(w)
	}
	// Let probes start and finish for a while before stopping.
	deadline := time.Now().Add(2 * time.Second)
	for probesFinished.Load() < 64 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Microsecond)
	}
	if probesFinished.Load() == 0 {
		t.Fatalf("round %d: no tail probe ran before Stop", round)
	}
	go func() {
		_ = d.Stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("round %d: Stop blocked", round)
	}
	checkQuiescent("right after Stop")
	wg.Wait()
	checkQuiescent("after all AddNode calls")
}
