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

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// LUP-174 (#38): maintainPeersOnce must examine every seed a PeerDB.Seeds
// batch returns before it asks for the next batch. Before the fix, each tick
// called Seeds(16), dialed only the first dialable seed and dropped the other
// 15, while the PeerDB rotation still moved 16 origins ahead. With 32 origins
// and MinConnectedPeers=1 the rotation alternated between two batch starts,
// and once cooldowns expired the same two origins were redialed forever while
// the other 30 were never dialed.
func TestLibp2pMaintainPeersDialsEveryPeerDBOrigin(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// A loopback port with no listener: every dial fails fast with
	// connection refused, so each tick's attempt completes and is recorded
	// as a PeerDB dial failure before the next tick.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", ln.Addr().(*net.TCPAddr).Port)
	_ = ln.Close()

	clk := common.NewMockClock(time.Unix(1_700_500_000, 0).UTC())
	srv, err := NewServer(ServerConfig{
		Key:               mustKey(t),
		ListenAddr:        "127.0.0.1:0",
		MinConnectedPeers: 1,
		MaxPeers:          10,
		DialLoopInterval:  time.Hour, // the test drives maintainPeersOnce itself
		DisableDHT:        true,
		Clock:             clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	// 32 origin groups with one peer each: 26 IPv4 /16s plus the
	// high-sorting IPv6, relayed and unobserved groups.
	all := fortyOrigins()
	origins := append(slices.Clone(all[:26]), all[34:]...)
	if len(origins) != 32 {
		t.Fatalf("fixture has %d origins, want 32", len(origins))
	}
	db := srv.PeerDB()
	originOf := make(map[peer.ID]string, len(origins))
	for _, o := range origins {
		id := mustPeerID(t)
		if _, _, err := db.Upsert(id, []string{deadAddr}, o); err != nil {
			t.Fatalf("Upsert(%s): %v", o, err)
		}
		originOf[id] = o
	}

	failCounts := func() map[peer.ID]int {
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
	waitDialsIdle := func() {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			srv.mu.RLock()
			busy := len(srv.dialingPeers)
			srv.mu.RUnlock()
			if busy == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d dials still in flight after 15s", busy)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	// tick runs one maintenance pass, waits for its dials to fail, and
	// returns the origins whose peer received a dial attempt.
	tick := func() []string {
		t.Helper()
		before := failCounts()
		srv.maintainPeersOnce(ctx)
		waitDialsIdle()
		var got []string
		for id, fc := range failCounts() {
			if fc > before[id] {
				got = append(got, originOf[id])
			}
		}
		sort.Strings(got)
		return got
	}
	queueLen := func() int {
		srv.maintMu.Lock()
		defer srv.maintMu.Unlock()
		return len(srv.seedQueue)
	}

	// Rounds 0 and 1 use quick cooldowns: before every tick the clock moves
	// past the largest possible RandomDialBackoff, so every peer is dialable
	// again. The old code then kept redialing the first seed of each batch.
	// Round 2 advances the clock once and then holds it, so every peer dialed
	// in that round stays in backoff and the queue must move past it.
	const rounds = 3
	attempts := make(map[string]int, len(origins))
	var sequence []string
	for i := range rounds * len(origins) {
		round, pos := i/len(origins), i%len(origins)
		if round < 2 || pos == 0 {
			clk.Advance(2 * DialBackoffMax)
		}
		got := tick()
		if len(got) != 1 {
			t.Fatalf("round %d tick %d: %d origins dialed %v, want exactly 1 (MinConnectedPeers=1)", round, pos, len(got), got)
		}
		attempts[got[0]]++
		sequence = append(sequence, got[0])
		if i == 0 {
			// The first tick took a batch of max(2*1, 16) seeds and dialed
			// one; the other 15 wait for later ticks.
			if n := queueLen(); n != 15 {
				t.Fatalf("after first tick seedQueue holds %d seeds, want 15", n)
			}
		}
		if i == len(origins)-1 {
			var missing []string
			for _, o := range origins {
				if attempts[o] == 0 {
					missing = append(missing, o)
				}
			}
			if len(missing) > 0 {
				t.Fatalf("after %d ticks %d of %d origins were never dialed (starved): %s\ndial sequence: %s",
					i+1, len(missing), len(origins), strings.Join(missing, ", "), strings.Join(sequence, ", "))
			}
		}
	}
	for _, o := range origins {
		if attempts[o] != rounds {
			t.Errorf("origin %s dialed %d times in %d ticks, want %d", o, attempts[o], rounds*len(origins), rounds)
		}
	}
	// Each block of 32 consecutive ticks dials 32 distinct origins.
	for r := range rounds {
		block := slices.Clone(sequence[r*len(origins) : (r+1)*len(origins)])
		sort.Strings(block)
		if len(slices.Compact(block)) != len(origins) {
			t.Errorf("round %d repeated an origin before dialing all %d: %v", r, len(origins), sequence[r*len(origins):(r+1)*len(origins)])
		}
	}

	// Round 2 left every peer in backoff. Each tick refills one batch,
	// examines and skips all of it, schedules no dial, and leaves nothing
	// queued.
	for i := range 2 {
		if got := tick(); len(got) != 0 {
			t.Fatalf("cooldown tick %d dialed %v; every peer is in backoff", i, got)
		}
		if n := queueLen(); n != 0 {
			t.Fatalf("cooldown tick %d left %d seeds queued, want 0 (all examined and skipped)", i, n)
		}
	}

	// Stop clears the queue. Leave seeds queued first.
	clk.Advance(2 * DialBackoffMax)
	if got := tick(); len(got) != 1 {
		t.Fatalf("post-cooldown tick dialed %v, want exactly 1 origin", got)
	}
	if n := queueLen(); n == 0 {
		t.Fatal("expected undialed seeds queued before Stop")
	}
	if err := srv.Stop(); err != nil {
		t.Fatal(err)
	}
	if n := queueLen(); n != 0 {
		t.Fatalf("Stop left %d seeds queued", n)
	}
}
