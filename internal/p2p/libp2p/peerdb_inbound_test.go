package libp2p

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// LUP-176 (#40): an inbound connection from an already-known peer must refresh
// LastSeen without clearing the outbound dial history (FailCount, Addrs, and the
// server's dial cooldown), and must never insert an addressless record.

const lup176Origin = "ipv4:198.51.0.0/16"

func recordFailures(t *testing.T, db *PeerDB, id peer.ID, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := db.RecordDialFailure(id); err != nil {
			t.Fatalf("RecordDialFailure #%d: %v", i+1, err)
		}
	}
}

func TestPeerDBTouchInboundPreservesFailCountAndAddrs(t *testing.T) {
	t.Parallel()
	t0 := time.Unix(1_700_500_000, 0).UTC()
	clk := common.NewMockClock(t0)
	eng := storage.NewMemEngine()
	db, err := NewPeerDB(PeerDBConfig{Engine: eng, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pid := mustPeerID(t)
	listen := "/ip4/198.51.100.7/tcp/35995"
	if _, _, err := db.Upsert(pid, []string{listen}, lup176Origin); err != nil {
		t.Fatal(err)
	}
	recordFailures(t, db, pid, 5)

	t1 := clk.Advance(90 * time.Second)
	refreshed, err := db.TouchInbound(pid, lup176Origin)
	if err != nil || !refreshed {
		t.Fatalf("TouchInbound(known) = (%v, %v), want (true, nil)", refreshed, err)
	}

	want := PeerRecord{
		Version:   PeerDBSchemaVersion,
		Addrs:     []string{listen},
		LastSeen:  t1.Unix(),
		FailCount: 5,
		FirstSeen: t0.Unix(),
		Origin:    lup176Origin,
	}
	assertRecord := func(label string, got PeerRecord, ok bool) {
		t.Helper()
		if !ok {
			t.Fatalf("%s: record missing", label)
		}
		if got.Version != want.Version || got.LastSeen != want.LastSeen || got.FailCount != want.FailCount ||
			got.FirstSeen != want.FirstSeen || got.Origin != want.Origin ||
			len(got.Addrs) != 1 || got.Addrs[0] != listen {
			t.Fatalf("%s: got %+v, want %+v", label, got, want)
		}
	}
	got, ok := db.Get(pid)
	assertRecord("in-memory", got, ok)

	// The refresh is persisted: a PeerDB reopened on the same engine sees it.
	db2, err := NewPeerDB(PeerDBConfig{Engine: eng, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	got, ok = db2.Get(pid)
	assertRecord("reloaded", got, ok)

	// Backoff stays at the level the failures earned.
	if d := DialBackoff(got.FailCount, 0); d != DialBackoff(5, 0) || d == 0 {
		t.Fatalf("DialBackoff after TouchInbound = %v, want %v", d, DialBackoff(5, 0))
	}
}

func TestPeerDBTouchInboundOriginRule(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_700_500_000, 0).UTC())
	db, err := NewPeerDB(PeerDBConfig{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pid := mustPeerID(t)
	if _, _, err := db.Upsert(pid, []string{"/ip4/198.51.100.7/tcp/35995"}, lup176Origin); err != nil {
		t.Fatal(err)
	}

	// Unobserved (or empty, which normalises to unobserved) never overwrites an observed origin.
	for _, o := range []string{OriginUnobserved, ""} {
		if _, err := db.TouchInbound(pid, o); err != nil {
			t.Fatal(err)
		}
		if rec, _ := db.Get(pid); rec.Origin != lup176Origin {
			t.Fatalf("TouchInbound(%q) overwrote observed origin: got %q", o, rec.Origin)
		}
	}

	// An observed origin replaces the stored one, exactly as Upsert does.
	const newer = "ipv4:203.0.0.0/16"
	if _, err := db.TouchInbound(pid, newer); err != nil {
		t.Fatal(err)
	}
	if rec, _ := db.Get(pid); rec.Origin != newer {
		t.Fatalf("TouchInbound(%q) origin = %q, want %q", newer, rec.Origin, newer)
	}
}

func TestPeerDBTouchInboundUnknownPeerDoesNotInsert(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_700_500_000, 0).UTC())
	eng := storage.NewMemEngine()
	// Capacity 1 and already full: an insert would have to evict the known peer.
	db, err := NewPeerDB(PeerDBConfig{Engine: eng, Clock: clk, MaxRecords: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	known := mustPeerID(t)
	if _, _, err := db.Upsert(known, []string{"/ip4/198.51.100.7/tcp/35995"}, lup176Origin); err != nil {
		t.Fatal(err)
	}

	unknown := mustPeerID(t)
	for _, id := range []peer.ID{unknown, ""} {
		refreshed, err := db.TouchInbound(id, lup176Origin)
		if err != nil || refreshed {
			t.Fatalf("TouchInbound(unknown %q) = (%v, %v), want (false, nil)", id, refreshed, err)
		}
	}
	if _, ok := db.Get(unknown); ok {
		t.Fatal("TouchInbound inserted an unknown peer")
	}
	if db.Len() != 1 {
		t.Fatalf("Len = %d, want 1", db.Len())
	}
	if _, ok := db.Get(known); !ok {
		t.Fatal("TouchInbound on an unknown peer evicted the known peer")
	}

	// Nothing was written to the engine for the unknown peer.
	_, closer, err := eng.Get(peerDBKey(unknown))
	if closer != nil {
		_ = closer.Close()
	}
	if !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("engine has a record for the unknown peer: err=%v", err)
	}
}

func TestPeerDBTouchInboundClosed(t *testing.T) {
	t.Parallel()
	db, err := NewPeerDB(PeerDBConfig{})
	if err != nil {
		t.Fatal(err)
	}
	pid := mustPeerID(t)
	if _, _, err := db.Upsert(pid, []string{"/ip4/198.51.100.7/tcp/35995"}, lup176Origin); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if refreshed, err := db.TouchInbound(pid, lup176Origin); !errors.Is(err, storage.ErrClosed) || refreshed {
		t.Fatalf("TouchInbound after Close = (%v, %v), want (false, ErrClosed)", refreshed, err)
	}
}

// A failing peer that keeps connecting inbound must not outrank a healthy peer
// in Seeds: FailCount sorts first, and the refresh gives it the newer LastSeen.
func TestPeerDBSeedsRankingAfterTouchInbound(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_700_500_000, 0).UTC())
	db, err := NewPeerDB(PeerDBConfig{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	healthy := mustPeerID(t)
	flaky := mustPeerID(t)
	if _, _, err := db.Upsert(healthy, []string{"/ip4/198.51.100.1/tcp/35995"}, lup176Origin); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Upsert(flaky, []string{"/ip4/198.51.100.2/tcp/35995"}, lup176Origin); err != nil {
		t.Fatal(err)
	}
	recordFailures(t, db, flaky, 5)

	clk.Advance(time.Minute)
	if _, err := db.TouchInbound(flaky, lup176Origin); err != nil {
		t.Fatal(err)
	}

	seeds := db.Seeds(2)
	if len(seeds) != 2 {
		t.Fatalf("Seeds(2) returned %d entries", len(seeds))
	}
	if seeds[0].ID != healthy || seeds[1].ID != flaky {
		t.Fatalf("Seeds order = [%s %s], want healthy %s first", seeds[0].ID, seeds[1].ID, healthy)
	}
	if seeds[1].Record.FailCount != 5 {
		t.Fatalf("flaky FailCount in Seeds = %d, want 5", seeds[1].Record.FailCount)
	}
}

func TestPeerDBUpsertResetsFailCountOnlyWithAddrs(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_700_500_000, 0).UTC())
	db, err := NewPeerDB(PeerDBConfig{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pid := mustPeerID(t)
	orig := "/ip4/198.51.100.7/tcp/35995"
	if _, _, err := db.Upsert(pid, []string{orig}, lup176Origin); err != nil {
		t.Fatal(err)
	}
	recordFailures(t, db, pid, 5)

	// No dialable address: not a dial confirmation, FailCount survives.
	for _, addrs := range [][]string{nil, {}, {""}} {
		clk.Advance(time.Second)
		if _, _, err := db.Upsert(pid, addrs, lup176Origin); err != nil {
			t.Fatal(err)
		}
		rec, _ := db.Get(pid)
		if rec.FailCount != 5 || len(rec.Addrs) != 1 || rec.Addrs[0] != orig || rec.LastSeen != clk.Now().Unix() {
			t.Fatalf("Upsert(%q) = %+v, want FailCount 5, addr %q, LastSeen %d", addrs, rec, orig, clk.Now().Unix())
		}
	}

	// Verified outbound address: FailCount resets and Addrs is replaced.
	verified := "/ip4/198.51.100.8/tcp/35995"
	if _, _, err := db.Upsert(pid, []string{verified}, lup176Origin); err != nil {
		t.Fatal(err)
	}
	rec, _ := db.Get(pid)
	if rec.FailCount != 0 || len(rec.Addrs) != 1 || rec.Addrs[0] != verified {
		t.Fatalf("Upsert(verified) = %+v, want FailCount 0 and addr %q", rec, verified)
	}
}

func TestPeerDBUpsertIgnoresUndialableAddrs(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_700_500_000, 0).UTC())
	eng := storage.NewMemEngine()
	db, err := NewPeerDB(PeerDBConfig{Engine: eng, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pid := mustPeerID(t)
	orig := "/ip4/198.51.100.7/tcp/35995"
	if _, _, err := db.Upsert(pid, []string{orig}, lup176Origin); err != nil {
		t.Fatal(err)
	}
	recordFailures(t, db, pid, 5)

	// Non-empty but not a dialable TCP multiaddr: dropped, so not a dial confirmation.
	undialable := []string{
		"not-a-multiaddr",
		"198.51.100.8:35995",
		" /ip4/198.51.100.8/tcp/35995",
		"/ip4/198.51.100.8/tcp/",
		"/ip4/198.51.100.8/tcp/99999",
		"/ip4/198.51.100.8/tcp/0",
		"/ip4/0.0.0.0/tcp/35995",
		"/ip6/::/tcp/35995",
		"/ip4/198.51.100.8",
		"/ip4/198.51.100.8/udp/35995",
		"/ip4/198.51.100.8/udp/35995/quic-v1",
		"/ip4/198.51.100.8/tcp/35995/ws",
		"/ip4/198.51.100.8/tcp/35995/p2p/" + pid.String(),
		"/tcp/35995",
		"/tcp/1/tcp/35995",
		"/dnsaddr/node.example/tcp/35995",
		"/p2p/" + pid.String(),
		"/unix/tmp/zenon.sock",
	}
	for _, raw := range undialable {
		clk.Advance(time.Second)
		if _, _, err := db.Upsert(pid, []string{raw}, lup176Origin); err != nil {
			t.Fatal(err)
		}
		rec, _ := db.Get(pid)
		if rec.FailCount != 5 || len(rec.Addrs) != 1 || rec.Addrs[0] != orig || rec.LastSeen != clk.Now().Unix() {
			t.Fatalf("Upsert(%q) = %+v, want FailCount 5, addr %q, LastSeen %d", raw, rec, orig, clk.Now().Unix())
		}
	}

	// The malformed entry is dropped from a mixed list; the dialable one counts.
	dialable := "/ip4/198.51.100.8/tcp/35995"
	if _, _, err := db.Upsert(pid, []string{"garbage", dialable, "/ip4/0.0.0.0/tcp/1", dialable}, lup176Origin); err != nil {
		t.Fatal(err)
	}
	rec, _ := db.Get(pid)
	if rec.FailCount != 0 || len(rec.Addrs) != 1 || rec.Addrs[0] != dialable {
		t.Fatalf("Upsert(mixed) = %+v, want FailCount 0 and only %q", rec, dialable)
	}

	// IPv6 and DNS listen addresses are dialable and stored canonically.
	for _, tc := range []struct{ in, want string }{
		{"/ip6/2001:db8::1/tcp/35995", "/ip6/2001:db8::1/tcp/35995"},
		{"/dns4/node.example/tcp/35995", "/dns4/node.example/tcp/35995"},
		{"/ip6/2001:0db8:0000::0001/tcp/35995", "/ip6/2001:db8::1/tcp/35995"},
	} {
		recordFailures(t, db, pid, 1)
		if _, _, err := db.Upsert(pid, []string{tc.in}, lup176Origin); err != nil {
			t.Fatal(err)
		}
		rec, _ := db.Get(pid)
		if rec.FailCount != 0 || len(rec.Addrs) != 1 || rec.Addrs[0] != tc.want {
			t.Fatalf("Upsert(%q) = %+v, want FailCount 0 and addr %q", tc.in, rec, tc.want)
		}
	}

	// An unknown peer given only undialable addrs is stored without them.
	other := mustPeerID(t)
	if _, _, err := db.Upsert(other, []string{"garbage"}, lup176Origin); err != nil {
		t.Fatal(err)
	}
	if rec, ok := db.Get(other); !ok || len(rec.Addrs) != 0 {
		t.Fatalf("Upsert(unknown, garbage) = (%+v, %v), want a record with no addrs", rec, ok)
	}

	// UpsertAt shares the filter: a malformed entry never replaces stored addrs.
	if _, _, err := db.UpsertAt(pid, []string{"garbage"}, lup176Origin, clk.Now(), clk.Now()); err != nil {
		t.Fatal(err)
	}
	if rec, _ := db.Get(pid); len(rec.Addrs) != 1 || rec.Addrs[0] != "/ip6/2001:db8::1/tcp/35995" {
		t.Fatalf("UpsertAt(garbage) replaced Addrs: %+v", rec)
	}
}

// admissionProto is the "eth"/61 test protocol. When sessions is non-nil it
// reports every peer whose session starts. Run is called only after
// setupStream has finished admission and the PeerDB update, so a report means
// the server's bookkeeping for that peer is complete.
func admissionProto(sessions chan<- p2p.Peer) p2p.Protocol {
	return p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			if sessions != nil {
				select {
				case sessions <- peer:
				default:
				}
			}
			_, err := rw.ReadMsg()
			return err
		},
	}
}

// waitAdmitted waits for the session report of id and returns that peer.
func waitAdmitted(t *testing.T, sessions <-chan p2p.Peer, id p2p.NodeID) p2p.Peer {
	t.Helper()
	return waitAdmittedAll(t, sessions, id)[id]
}

// waitAdmittedAll waits until a session has been reported for every id, in
// any order, and returns those peers by ID.
func waitAdmittedAll(t *testing.T, sessions <-chan p2p.Peer, ids ...p2p.NodeID) map[p2p.NodeID]p2p.Peer {
	t.Helper()
	want := make(map[p2p.NodeID]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	got := make(map[p2p.NodeID]p2p.Peer, len(ids))
	timeout := time.After(5 * time.Second)
	for len(got) < len(want) {
		select {
		case p := <-sessions:
			if want[p.ID()] {
				got[p.ID()] = p
			}
		case <-timeout:
			t.Fatalf("timed out waiting for sessions %v, have %d", ids, len(got))
		}
	}
	return got
}

// lup176Servers starts srvB on a frozen MockClock with the background dial loop
// effectively disabled, and srvC on the real clock. Both listen on loopback.
// The returned channel reports every session that starts on srvB.
func lup176Servers(t *testing.T, ctx context.Context) (srvB, srvC *Libp2pServer, clkB *common.MockClock, sessionsB <-chan p2p.Peer) {
	t.Helper()
	sessions := make(chan p2p.Peer, 16)
	clkB = common.NewMockClock(time.Unix(1_700_600_000, 0).UTC())
	var err error
	srvB, err = NewServer(ServerConfig{
		Key:              mustKey(t),
		ListenAddr:       "127.0.0.1:0",
		Protocols:        []p2p.Protocol{admissionProto(sessions)},
		DisableDHT:       true,
		Clock:            clkB,
		DialLoopInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvC, err = NewServer(ServerConfig{
		Key:              mustKey(t),
		ListenAddr:       "127.0.0.1:0",
		Protocols:        []p2p.Protocol{admissionProto(nil)},
		DisableDHT:       true,
		DialLoopInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvB.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srvB.Stop() })
	if err := srvC.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srvC.Stop() })
	return srvB, srvC, clkB, sessions
}

func (s *Libp2pServer) dialCooldownFor(id peer.ID) (peerDialState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st, ok := s.dialCooldowns[id]
	return st, ok
}

func (s *Libp2pServer) dialingFor(id peer.ID) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.dialingPeers[id]
	return ok
}

func (s *Libp2pServer) markDialing(id peer.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialingPeers[id] = struct{}{}
}

func mustAddrInfo(t *testing.T, raw string) peer.AddrInfo {
	t.Helper()
	ai, err := peer.AddrInfoFromString(raw)
	if err != nil {
		t.Fatal(err)
	}
	return *ai
}

func waitForPeerRecord(t *testing.T, db *PeerDB, id peer.ID, cond func(PeerRecord) bool) PeerRecord {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec, ok := db.Get(id)
		if ok && cond(rec) {
			return rec
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for PeerDB record of %s: ok=%v rec=%+v", id, ok, rec)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// seedFailingPeer stores addr for id in srv's PeerDB and records five dial
// failures for it, returning the resulting dial cooldown.
func seedFailingPeer(t *testing.T, srv *Libp2pServer, id peer.ID, addr, origin string) peerDialState {
	t.Helper()
	if _, _, err := srv.PeerDB().Upsert(id, []string{addr}, origin); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		srv.recordPeerDialFailure(id)
	}
	cooldown, ok := srv.dialCooldownFor(id)
	if !ok || cooldown.failCount != 5 {
		t.Fatalf("setup: dial cooldown = (%+v, %v), want failCount 5", cooldown, ok)
	}
	if rec, _ := srv.PeerDB().Get(id); rec.FailCount != 5 {
		t.Fatalf("setup: PeerDB FailCount = %d, want 5", rec.FailCount)
	}
	return cooldown
}

func TestLibp2pInboundKnownPeerPreservesDialBackoff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvB, srvC, clkB, sessionsB := lup176Servers(t, ctx)
	dbB := srvB.PeerDB()
	t0 := clkB.Now()

	// B knows C's real listen address but failed to dial it 5 times.
	cListen := strings.Split(srvC.ListenAddr(), "/p2p/")[0]
	const loopOrigin = "ipv4:127.0.0.0/16"
	cooldownBefore := seedFailingPeer(t, srvB, srvC.PeerID(), cListen, loopOrigin)

	// A healthy peer in the same origin group with an older LastSeen.
	healthy := mustPeerID(t)
	if _, _, err := dbB.Upsert(healthy, []string{"/ip4/127.0.0.1/tcp/1"}, loopOrigin); err != nil {
		t.Fatal(err)
	}

	// Stay inside the cooldown (DialBackoff(5) is at least 56s) so only C's
	// inbound connection can touch C's state.
	t1 := clkB.Advance(10 * time.Second)
	if !t1.Before(cooldownBefore.nextDialAt) {
		t.Fatalf("setup: clock %v already past cooldown %v", t1, cooldownBefore.nextDialAt)
	}

	if err := srvC.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatal(err)
	}
	if p := waitAdmitted(t, sessionsB, srvC.SelfID()); !p.Inbound() {
		t.Fatal("setup: B admitted C outbound, want C inbound")
	}

	rec, ok := dbB.Get(srvC.PeerID())
	if !ok || rec.LastSeen != t1.Unix() {
		t.Fatalf("inbound connection did not refresh LastSeen: ok=%v rec=%+v, want LastSeen %d", ok, rec, t1.Unix())
	}
	if srvB.PeerCount() != 1 {
		t.Fatalf("srvB PeerCount = %d, want 1 (C inbound)", srvB.PeerCount())
	}
	if rec.FailCount != 5 {
		t.Fatalf("inbound connection reset FailCount: got %d, want 5", rec.FailCount)
	}
	if len(rec.Addrs) != 1 || rec.Addrs[0] != cListen {
		t.Fatalf("inbound connection changed Addrs: got %q, want [%q]", rec.Addrs, cListen)
	}
	if rec.FirstSeen != t0.Unix() || rec.Origin != loopOrigin {
		t.Fatalf("inbound connection changed FirstSeen/Origin: %+v", rec)
	}

	cooldownAfter, ok := srvB.dialCooldownFor(srvC.PeerID())
	if !ok {
		t.Fatal("inbound admission cleared the outbound dial cooldown")
	}
	if cooldownAfter != cooldownBefore {
		t.Fatalf("inbound admission changed the dial cooldown: before %+v, after %+v", cooldownBefore, cooldownAfter)
	}

	seeds := dbB.Seeds(2)
	if len(seeds) != 2 || seeds[0].ID != healthy || seeds[1].ID != srvC.PeerID() {
		ids := make([]peer.ID, 0, len(seeds))
		for _, s := range seeds {
			ids = append(ids, s.ID)
		}
		t.Fatalf("Seeds order = %v, want healthy %s before failing C %s", ids, healthy, srvC.PeerID())
	}
}

// Codex review, finding 1: Host.Connect succeeds without dialling when the peer
// already has an inbound connection to us, and NewStream then opens our
// "outbound" eth stream over that inbound TCP connection. That proves nothing
// about dialability, so it must keep FailCount, Addrs and the dial cooldown.
func TestLibp2pLocalStreamOverInboundConnPreservesDialHistory(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvB, srvC, clkB, sessionsB := lup176Servers(t, ctx)
	dbB := srvB.PeerDB()
	cID := srvC.PeerID()
	t0 := clkB.Now()

	// The stored address differs from any address C's connection can come from
	// (even if TCP reuses C's listen port as the source port), so an overwrite
	// with the connection's remote address is always visible.
	const storedAddr = "/ip4/127.0.0.1/tcp/1"
	const loopOrigin = "ipv4:127.0.0.0/16"
	cooldownBefore := seedFailingPeer(t, srvB, cID, storedAddr, loopOrigin)
	t1 := clkB.Advance(10 * time.Second)
	if !t1.Before(cooldownBefore.nextDialAt) {
		t.Fatalf("setup: clock %v already past cooldown %v", t1, cooldownBefore.nextDialAt)
	}

	// C opens a bare libp2p connection to B (inbound on B) without an eth stream.
	if err := srvC.Host().Connect(ctx, mustAddrInfo(t, srvB.ListenAddr())); err != nil {
		t.Fatal(err)
	}
	requireOnlyInboundConns := func(label string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		conns := srvB.Host().Network().ConnsToPeer(cID)
		for len(conns) == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
			conns = srvB.Host().Network().ConnsToPeer(cID)
		}
		if len(conns) == 0 {
			t.Fatalf("%s: B has no connection to C", label)
		}
		for _, c := range conns {
			if d := c.Stat().Direction; d != network.DirInbound {
				t.Fatalf("%s: B has a %v connection to C, want only inbound", label, d)
			}
		}
	}
	requireOnlyInboundConns("before dial")

	// B dials C: Host.Connect returns early on the existing inbound connection
	// and B's own eth stream to C rides it. dialAddrInfo blocks for the session.
	go func() { _ = srvB.dialAddrInfo(ctx, mustAddrInfo(t, srvC.ListenAddr())) }()
	if p := waitAdmitted(t, sessionsB, srvC.SelfID()); p.Inbound() {
		t.Fatal("setup: B admitted C on C's stream, want B's own stream over the inbound connection")
	}
	requireOnlyInboundConns("after dial")

	rec, ok := dbB.Get(cID)
	if !ok {
		t.Fatal("C's record disappeared")
	}
	if rec.FailCount != 5 {
		t.Fatalf("local stream over an inbound connection reset FailCount: got %d, want 5", rec.FailCount)
	}
	if len(rec.Addrs) != 1 || rec.Addrs[0] != storedAddr {
		t.Fatalf("local stream over an inbound connection replaced Addrs: got %q, want [%q]", rec.Addrs, storedAddr)
	}
	if rec.LastSeen != t1.Unix() || rec.FirstSeen != t0.Unix() || rec.Origin != loopOrigin {
		t.Fatalf("record not refreshed like an inbound peer: %+v, want LastSeen %d", rec, t1.Unix())
	}
	cooldownAfter, ok := srvB.dialCooldownFor(cID)
	if !ok {
		t.Fatal("local stream over an inbound connection cleared the dial cooldown")
	}
	if cooldownAfter != cooldownBefore {
		t.Fatalf("dial cooldown changed: before %+v, after %+v", cooldownBefore, cooldownAfter)
	}
}

func TestLibp2pInboundUnknownPeerNotInserted(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvB, srvC, _, sessionsB := lup176Servers(t, ctx)

	if err := srvC.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatal(err)
	}
	if p := waitAdmitted(t, sessionsB, srvC.SelfID()); !p.Inbound() {
		t.Fatal("setup: B admitted C outbound, want C inbound")
	}

	if _, ok := srvB.PeerDB().Get(srvC.PeerID()); ok {
		t.Fatal("inbound unknown peer C was inserted into B's PeerDB")
	}
	if n := srvB.PeerDB().Len(); n != 0 {
		t.Fatalf("B's PeerDB Len = %d, want 0", n)
	}
}

func TestLibp2pOutboundSuccessResetsFailCountAndCooldown(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvB, srvC, _, sessionsB := lup176Servers(t, ctx)
	dbB := srvB.PeerDB()

	cListen := strings.Split(srvC.ListenAddr(), "/p2p/")[0]
	seedFailingPeer(t, srvB, srvC.PeerID(), "/ip4/127.0.0.1/tcp/1", "ipv4:127.0.0.0/16")

	// AddPeer dials immediately (it is not gated by the cooldown): B -> C outbound.
	if err := srvB.AddPeer(srvC.ListenAddr()); err != nil {
		t.Fatal(err)
	}
	if p := waitAdmitted(t, sessionsB, srvC.SelfID()); p.Inbound() {
		t.Fatal("setup: B admitted C inbound, want B's outbound dial")
	}
	rec, _ := dbB.Get(srvC.PeerID())
	if rec.FailCount != 0 {
		t.Fatalf("outbound success kept FailCount %d, want 0", rec.FailCount)
	}
	if len(rec.Addrs) != 1 || rec.Addrs[0] != cListen {
		t.Fatalf("outbound success stored Addrs %q, want [%q]", rec.Addrs, cListen)
	}
	if srvB.PeerCount() != 1 {
		t.Fatalf("srvB PeerCount = %d, want 1 (C outbound)", srvB.PeerCount())
	}
	if st, ok := srvB.dialCooldownFor(srvC.PeerID()); ok {
		t.Fatalf("outbound success left the dial cooldown in place: %+v", st)
	}
}

// Codex review, finding 2: an inbound admission must not release the
// dialingPeers marker that a dialAddrInfoAuto worker owns for the same peer.
func TestLibp2pInboundAdmissionKeepsDialClaim(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvB, srvC, _, sessionsB := lup176Servers(t, ctx)
	cID := srvC.PeerID()

	// An auto-dial worker on B has claimed C and is still dialing.
	srvB.markDialing(cID)

	if err := srvC.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatal(err)
	}
	if p := waitAdmitted(t, sessionsB, srvC.SelfID()); !p.Inbound() {
		t.Fatal("setup: B admitted C outbound, want C inbound")
	}
	if !srvB.dialingFor(cID) {
		t.Fatal("inbound admission released a dialingPeers marker it does not own")
	}
}

// The auto-dial worker releases its own marker as soon as its peer is
// admitted, so a connected peer is not also counted as dialing.
func TestLibp2pAutoDialReleasesClaimOnAdmission(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvB, srvC, _, sessionsB := lup176Servers(t, ctx)
	cID := srvC.PeerID()

	if !srvB.dialAddrInfoAuto(mustAddrInfo(t, srvC.ListenAddr())) {
		t.Fatal("dialAddrInfoAuto did not start a dial")
	}
	if p := waitAdmitted(t, sessionsB, srvC.SelfID()); p.Inbound() {
		t.Fatal("setup: B admitted C inbound, want B's auto dial")
	}
	if srvB.dialingFor(cID) {
		t.Fatal("auto dial kept its dialingPeers marker after its peer was admitted")
	}
}

// Once a worker has released its marker at admission, its own exit must not
// delete a marker that a newer dial has claimed since.
func TestLibp2pDialClaimExitKeepsNewerClaim(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvB, srvC, _, sessionsB := lup176Servers(t, ctx)
	cID := srvC.PeerID()

	claim := &dialClaim{id: cID}
	srvB.markDialing(cID)
	done := make(chan struct{})
	go func() {
		defer close(done)
		srvB.runClaimedDial(ctx, mustAddrInfo(t, srvC.ListenAddr()), claim)
	}()
	p := waitAdmitted(t, sessionsB, srvC.SelfID())
	if p.Inbound() {
		t.Fatal("setup: B admitted C inbound, want B's claimed dial")
	}
	if srvB.dialingFor(cID) {
		t.Fatal("claimed dial kept its marker after its peer was admitted")
	}

	// A newer worker claims C while the first session is still running.
	srvB.markDialing(cID)
	p.Disconnect(p2p.DiscRequested)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("first dial worker did not exit after its session ended")
	}
	if !srvB.dialingFor(cID) {
		t.Fatal("first worker's exit released the newer dial's marker")
	}
}
