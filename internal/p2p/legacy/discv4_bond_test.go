package legacy

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// LUP-169 / #34: how Ping, the routing table and the bounded nodeDB interact.

// startPongResponder runs a minimal Discovery v4 peer on 127.0.0.1 that only
// answers pings with a matching pong. It never pings back, so a test controls
// exactly which bonds the local node records.
func startPongResponder(t *testing.T, clk common.Clock) *p2p.Enode {
	t.Helper()
	key := mustKey(t)
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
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
			pong := encodePongRLP(pongPacket{
				To:         rpcEndpoint{IP: from.IP, UDP: uint16(from.Port), TCP: uint16(from.Port)},
				ReplyTok:   mac,
				Expiration: uint64(clk.Now().Add(DiscV4Expiration).Unix()),
			})
			pkt, _, err := EncodeDiscV4Packet(key, PacketPong, pong)
			if err != nil {
				continue
			}
			_, _ = conn.WriteToUDP(pkt, from)
		}
	}()
	port := uint16(conn.LocalAddr().(*net.UDPAddr).Port)
	return &p2p.Enode{ID: key.NodeID(), IP: net.IPv4(127, 0, 0, 1).To4(), UDP: port, TCP: port}
}

func startTestDiscovery(t *testing.T, db *NodeDB, clk common.Clock, seeds []*p2p.Enode) *DiscoveryV4 {
	t.Helper()
	d, err := NewDiscoveryV4(DiscoveryV4Config{
		Key:        mustKey(t),
		ListenAddr: "127.0.0.1:0",
		NodeDB:     db,
		Seeds:      seeds,
		Clock:      clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Stop()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return d
}

func hasPreBondPing(d *DiscoveryV4, id p2p.NodeID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.preBondPings[id]
	return ok
}

func tableHas(d *DiscoveryV4, id p2p.NodeID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, b := range d.buckets {
		for _, n := range b {
			if n.ID == id {
				return true
			}
		}
	}
	return false
}

// Bond A, then bond B evicting A, then Ping(A)'s table insert: the insert is
// memory-only, so it cannot re-persist A and evict B's newer bond.
func TestDiscoveryV4PingTableInsertDoesNotRewriteBond(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_701_900_000, 0).UTC())
	eng := storage.NewMemEngine()
	defer eng.Close()
	// Capacity 1 makes bond B evict bond A (loopback is per-IP exempt).
	db := newBoundedNodeDB(t, eng, clk, 1, NodeDBMaxNodesPerIP)
	d := startTestDiscovery(t, db, clk, nil)
	a := startPongResponder(t, clk)
	b := startPongResponder(t, clk)
	ctx := context.Background()

	var (
		once    sync.Once
		hookErr error
	)
	d.testHookAfterBond = func(n *p2p.Enode) {
		if n.ID != a.ID {
			return
		}
		once.Do(func() {
			if !hasEntry(db, a.ID) {
				hookErr = errors.New("bond A was not persisted before the table insert")
				return
			}
			if hookErr = d.Ping(ctx, b); hookErr == nil && hasEntry(db, a.ID) {
				hookErr = errors.New("bond B did not evict bond A")
			}
		})
	}
	if err := d.Ping(ctx, a); err != nil {
		t.Fatalf("Ping(A): %v", err)
	}
	if hookErr != nil {
		t.Fatal(hookErr)
	}

	if !db.HasBondWithIP(b.ID, b.IP, DiscV4BondExpiration) {
		t.Fatal("bond B was destroyed by A's delayed table insert")
	}
	if n, ok := db.Node(b.ID); !ok || n.UDP != b.UDP || db.LastPing(b.ID).IsZero() {
		t.Fatalf("bond B lost fields: node=%+v lastping=%v", n, db.LastPing(b.ID))
	}
	if hasEntry(db, a.ID) {
		t.Fatal("A's table insert re-persisted A after it was evicted")
	}
	if got := db.Len(); got != 1 {
		t.Fatalf("Len = %d, want 1", got)
	}
	if !tableHas(d, a.ID) || !tableHas(d, b.ID) {
		t.Fatal("both bonded peers belong in the in-memory routing table")
	}
	checkNodeDBInvariants(t, db, eng)
}

// A bond the nodeDB refuses or fails to commit fails Ping before the pre-bond
// state is cleared or the peer enters the routing table.
func TestDiscoveryV4PingFailsWhenBondIsNotRecorded(t *testing.T) {
	t.Parallel()

	t.Run("nodeDB full of seeds", func(t *testing.T) {
		t.Parallel()
		clk := common.NewMockClock(time.Unix(1_702_000_000, 0).UTC())
		eng := storage.NewMemEngine()
		defer eng.Close()
		seed := &p2p.Enode{ID: mustKey(t).NodeID(), IP: net.IPv4(198, 51, 100, 9), UDP: 35995, TCP: 35995}
		db, err := OpenNodeDBWithOptions(eng, clk, NodeDBOptions{
			Limits:       NodeDBLimits{MaxNodes: 1},
			ProtectedIDs: []p2p.NodeID{seed.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		d := startTestDiscovery(t, db, clk, []*p2p.Enode{seed})
		a := startPongResponder(t, clk)

		if err := d.Ping(context.Background(), a); !errors.Is(err, ErrNodeDBFull) {
			t.Fatalf("Ping with a seed-only full nodeDB = %v, want ErrNodeDBFull", err)
		}
		if tableHas(d, a.ID) || hasEntry(db, a.ID) {
			t.Fatal("unrecorded bond added the peer to the table or nodeDB")
		}
		if !hasPreBondPing(d, a.ID) {
			t.Fatal("unrecorded bond cleared the peer's pre-bond state")
		}
		if _, ok := db.Node(seed.ID); !ok {
			t.Fatal("seed lost")
		}
	})

	t.Run("commit failure", func(t *testing.T) {
		t.Parallel()
		clk := common.NewMockClock(time.Unix(1_702_100_000, 0).UTC())
		mem := storage.NewMemEngine()
		defer mem.Close()
		fe := &faultEngine{KVEngine: mem}
		db := newBoundedNodeDB(t, fe, clk, 16, 16)
		d := startTestDiscovery(t, db, clk, nil)
		a := startPongResponder(t, clk)

		fe.failCommits.Store(true)
		if err := d.Ping(context.Background(), a); !errors.Is(err, errInjected) {
			t.Fatalf("Ping with failing commit = %v, want injected fault", err)
		}
		if tableHas(d, a.ID) || hasEntry(db, a.ID) {
			t.Fatal("failed bond commit added the peer to the table or nodeDB")
		}
		if !hasPreBondPing(d, a.ID) {
			t.Fatal("failed bond commit cleared the peer's pre-bond state")
		}

		fe.failCommits.Store(false)
		if err := d.Ping(context.Background(), a); err != nil {
			t.Fatalf("retry Ping: %v", err)
		}
		if !tableHas(d, a.ID) || !db.HasBondWithIP(a.ID, a.IP, DiscV4BondExpiration) || hasPreBondPing(d, a.ID) {
			t.Fatal("successful retry must bond, insert and clear the pre-bond state")
		}
		checkNodeDBInvariants(t, db, fe)
	})
}

// LegacyServer protects its configured seeds before its nodeDB is loaded, so
// the trim at open keeps a seed that is the oldest identity on a full IP.
func TestLegacyServerProtectsSeedsBeforeNodeDBLoad(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_702_200_000, 0).UTC())
	base := clk.Now().Unix()
	eng := storage.NewMemEngine()
	defer eng.Close()
	writeVersion(t, eng)

	seedIP := net.IPv4(198, 51, 100, 9)
	seed := &p2p.Enode{ID: mustKey(t).NodeID(), IP: seedIP, UDP: 35995, TCP: 35995}
	writeLegacyRecord(t, eng, seed.ID, seedIP, base-100, base-100)
	for i, id := range genNodeIDs(t, NodeDBMaxNodesPerIP) {
		writeLegacyRecord(t, eng, id, seedIP, base-50+int64(i), base-50+int64(i))
	}

	srv, err := NewServer(ServerConfig{
		Key:          mustKey(t),
		ListenAddr:   "127.0.0.1:0",
		Seeders:      []string{seed.String()},
		NodeDBEngine: eng,
		Clock:        clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	srv.mu.RLock()
	ndb := srv.nodeDB
	srv.mu.RUnlock()

	if !ndb.HasBondWithIP(seed.ID, seedIP, DiscV4BondExpiration) {
		t.Fatal("configured seed's bond was trimmed when the server opened its nodeDB")
	}
	if got, want := ndb.Len(), 1+NodeDBMaxNodesPerIP; got != want {
		t.Fatalf("Len = %d, want %d", got, want)
	}
	checkNodeDBInvariants(t, ndb, eng)
}
