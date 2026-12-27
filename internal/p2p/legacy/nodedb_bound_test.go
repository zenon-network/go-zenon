package legacy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/storage/pebble"
)

// LUP-169 / #34: the legacy nodeDB must bound persisted Discovery identities
// globally and per IP, keep honest peers from other IPs and origins, protect
// seeds, survive reopen, and stay consistent under concurrent use.

func genNodeIDs(t testing.TB, n int) []p2p.NodeID {
	t.Helper()
	out := make([]p2p.NodeID, n)
	for i := range out {
		k, err := p2p.GeneratePrivateKey()
		if err != nil {
			t.Fatalf("GeneratePrivateKey: %v", err)
		}
		out[i] = k.NodeID()
		k.Zeroize()
	}
	return out
}

func newBoundedNodeDB(t testing.TB, eng storage.KVEngine, clk common.Clock, maxNodes, perIP int) *NodeDB {
	t.Helper()
	db, err := NewNodeDBWithLimits(eng, clk, NodeDBLimits{MaxNodes: maxNodes, MaxNodesPerIP: perIP})
	if err != nil {
		t.Fatalf("NewNodeDBWithLimits: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func mustBond(t testing.TB, db *NodeDB, id p2p.NodeID, ip net.IP, at time.Time) {
	t.Helper()
	n := &p2p.Enode{ID: id, IP: ip, UDP: 35995, TCP: 35995}
	if err := db.RecordBond(n, ip, at, at); err != nil {
		t.Fatalf("RecordBond(%s @ %s): %v", id.ShortHex(), ip, err)
	}
}

func hasEntry(db *NodeDB, id p2p.NodeID) bool {
	db.mu.RLock()
	defer db.mu.RUnlock()
	_, ok := db.entries[id]
	return ok
}

// countByBondIP counts indexed identities whose accounting IP equals ip.
func countByBondIP(db *NodeDB, ip net.IP) int {
	want := canonicalNodeIP(ip)
	db.mu.RLock()
	defer db.mu.RUnlock()
	n := 0
	for _, e := range db.entries {
		if got := e.accountingIP(); got != nil && got.Equal(want) {
			n++
		}
	}
	return n
}

// nodeIDsOnDisk returns every NodeID owning at least one "n:<id>:*" key and the
// total number of such keys.
func nodeIDsOnDisk(t testing.TB, eng storage.KVEngine) (map[p2p.NodeID]struct{}, int) {
	t.Helper()
	iter, err := eng.NewIter(nodeDBItemPrefix, storage.PrefixUpperBound(nodeDBItemPrefix))
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}
	defer func() { _ = iter.Close() }()
	ids := make(map[p2p.NodeID]struct{})
	keys := 0
	for iter.First(); iter.Valid(); iter.Next() {
		id, _, ok := splitNodeKey(iter.Key())
		if !ok {
			continue
		}
		ids[id] = struct{}{}
		keys++
	}
	if err := iter.Error(); err != nil {
		t.Fatalf("iter: %v", err)
	}
	return ids, keys
}

// checkNodeDBInvariants asserts the in-memory index mirrors exactly the NodeIDs
// persisted in eng, that every limit holds, and that the per-IP and per-group
// sets are consistent with the entries.
func checkNodeDBInvariants(t testing.TB, db *NodeDB, eng storage.KVEngine) {
	t.Helper()
	onDisk, _ := nodeIDsOnDisk(t, eng)
	db.mu.RLock()
	defer db.mu.RUnlock()
	if len(onDisk) != len(db.entries) {
		t.Fatalf("index holds %d NodeIDs, engine holds %d", len(db.entries), len(onDisk))
	}
	for id := range onDisk {
		if db.entries[id] == nil {
			t.Fatalf("NodeID %s persisted but missing from index", id.ShortHex())
		}
	}
	if len(db.entries) > db.maxNodes {
		t.Fatalf("index holds %d NodeIDs, above MaxNodes %d", len(db.entries), db.maxNodes)
	}
	inGroups, inIPs := 0, 0
	for key, set := range db.byIP {
		if len(set) > db.maxNodesPerIP {
			t.Fatalf("IP key %x holds %d NodeIDs, above MaxNodesPerIP %d", key, len(set), db.maxNodesPerIP)
		}
		inIPs += len(set)
	}
	for _, set := range db.byGroup {
		inGroups += len(set)
	}
	wantGroups, wantIPs := 0, 0
	for id, e := range db.entries {
		if e.protected {
			if _, ok := db.byGroup[e.group][id]; ok {
				t.Fatalf("protected %s linked into an eviction group", id.ShortHex())
			}
			continue
		}
		wantGroups++
		if db.byGroup[e.group][id] != e {
			t.Fatalf("entry %s missing from its origin group", id.ShortHex())
		}
		if e.capped {
			wantIPs++
			if db.byIP[e.ipKey][id] != e {
				t.Fatalf("entry %s missing from its per-IP set", id.ShortHex())
			}
		}
	}
	if inGroups != wantGroups || inIPs != wantIPs {
		t.Fatalf("stale set members: groups %d/%d, per-IP %d/%d", inGroups, wantGroups, inIPs, wantIPs)
	}
}

// writeLegacyRecord writes one identity in the unchanged v4 on-disk format,
// exactly as a build without the LUP-169 bounds would have left it.
func writeLegacyRecord(t testing.TB, eng storage.KVEngine, id p2p.NodeID, ip net.IP, pingSec, pongSec int64) {
	t.Helper()
	varint := func(v int64) []byte {
		var buf [binary.MaxVarintLen64]byte
		return append([]byte(nil), buf[:binary.PutVarint(buf[:], v)]...)
	}
	b := eng.NewBatch()
	defer func() { _ = b.Close() }()
	sets := []struct{ k, v []byte }{
		{makeNodeKey(id, nodeDBDiscoverRoot), encodeEnodeRLP(&p2p.Enode{ID: id, IP: ip, UDP: 35995, TCP: 35995})},
		{makeNodeKey(id, nodeDBLastPingSuffix), varint(pingSec)},
		{makeNodeKey(id, nodeDBLastPongSuffix), varint(pongSec)},
		{makeNodeKey(id, nodeDBFindFailSuffix), varint(0)},
		{makeNodeKey(id, nodeDBBondIPSuffix), canonicalNodeIP(ip)},
	}
	for _, s := range sets {
		if err := b.Set(s.k, s.v); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Commit(false); err != nil {
		t.Fatal(err)
	}
}

func writeVersion(t testing.TB, eng storage.KVEngine) {
	t.Helper()
	var buf [binary.MaxVarintLen64]byte
	b := eng.NewBatch()
	defer func() { _ = b.Close() }()
	if err := b.Set(nodeDBVersionKey, buf[:binary.PutVarint(buf[:], NodeDBVersion)]); err != nil {
		t.Fatal(err)
	}
	if err := b.Commit(false); err != nil {
		t.Fatal(err)
	}
}

func TestNodeDBPerIPCapStopsSingleIPChurn(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_700_200_000, 0).UTC())
	const perIP = 4
	db := newBoundedNodeDB(t, eng, clk, 64, perIP)

	// Honest peers share the attacker's /24 but not its address.
	honest := genNodeIDs(t, 10)
	for i, id := range honest {
		mustBond(t, db, id, net.IPv4(203, 0, 113, byte(10+i)), clk.Now())
	}
	clk.Advance(time.Second)

	attackerIP := net.IPv4(203, 0, 113, 66)
	churn := genNodeIDs(t, 400)
	for i, id := range churn {
		mustBond(t, db, id, attackerIP, clk.Now())
		if got := countByBondIP(db, attackerIP); got > perIP {
			t.Fatalf("after %d fresh IDs, attacker IP holds %d identities, want <= %d", i+1, got, perIP)
		}
		if i%50 == 0 {
			clk.Advance(time.Second)
		}
	}
	if got := countByBondIP(db, attackerIP); got != perIP {
		t.Fatalf("attacker IP holds %d identities, want %d", got, perIP)
	}
	// Per-IP eviction is least-recently-active first: the newest IDs remain.
	for _, id := range churn[len(churn)-perIP:] {
		if !hasEntry(db, id) {
			t.Fatalf("most recent attacker identity %s was evicted", id.ShortHex())
		}
	}
	for i, id := range honest {
		ip := net.IPv4(203, 0, 113, byte(10+i))
		if !db.HasBondWithIP(id, ip, DiscV4BondExpiration) {
			t.Fatalf("honest peer %s at %s lost its bond to single-IP churn", id.ShortHex(), ip)
		}
		if n, ok := db.Node(id); !ok || !n.IP.Equal(ip) {
			t.Fatalf("honest peer %s endpoint lost: ok=%v node=%+v", id.ShortHex(), ok, n)
		}
	}
	if got, want := db.Len(), len(honest)+perIP; got != want {
		t.Fatalf("Len = %d, want %d", got, want)
	}
	// Disk footprint is bounded too: only live identities own keys.
	ids, keys := nodeIDsOnDisk(t, eng)
	if len(ids) != len(honest)+perIP || keys > 5*(len(honest)+perIP) {
		t.Fatalf("engine holds %d identities / %d keys after churn", len(ids), keys)
	}

	// An IPv6 host rotating addresses inside its /64 is one per-IP key; a
	// neighbouring /64 is charged separately.
	_, attacker64, _ := net.ParseCIDR("2001:db8:1:2::/64")
	v6 := genNodeIDs(t, 20)
	for i, id := range v6 {
		ip := make(net.IP, net.IPv6len)
		copy(ip, attacker64.IP)
		ip[15] = byte(i + 1)
		mustBond(t, db, id, ip, clk.Now())
	}
	other64 := net.ParseIP("2001:db8:1:3::1")
	otherID := genNodeIDs(t, 1)[0]
	mustBond(t, db, otherID, other64, clk.Now())
	db.mu.RLock()
	in64 := len(db.byIP[nodeDBIPKey(attacker64.IP)])
	db.mu.RUnlock()
	if in64 != perIP {
		t.Fatalf("IPv6 /64 holds %d identities, want %d", in64, perIP)
	}
	if !hasEntry(db, otherID) {
		t.Fatal("identity in a different /64 was evicted")
	}
	checkNodeDBInvariants(t, db, eng)
}

func TestNodeDBPerIPCapExemptsLoopbackAndPrivate(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_700_200_000, 0).UTC())
	db := newBoundedNodeDB(t, eng, clk, 128, 4)

	// A single-host devnet (many nodes on 127.0.0.1) and a LAN host must keep
	// every identity bonded.
	loop := genNodeIDs(t, 40)
	for _, id := range loop {
		mustBond(t, db, id, net.IPv4(127, 0, 0, 1), clk.Now())
	}
	lan := genNodeIDs(t, 30)
	for _, id := range lan {
		mustBond(t, db, id, net.IPv4(10, 0, 0, 5), clk.Now())
	}
	for _, id := range loop {
		if !db.HasBondWithIP(id, net.IPv4(127, 0, 0, 1), DiscV4BondExpiration) {
			t.Fatalf("loopback devnet identity %s lost its bond", id.ShortHex())
		}
	}
	for _, id := range lan {
		if !db.HasBondWithIP(id, net.IPv4(10, 0, 0, 5), DiscV4BondExpiration) {
			t.Fatalf("private LAN identity %s lost its bond", id.ShortHex())
		}
	}
	if got := db.Len(); got != len(loop)+len(lan) {
		t.Fatalf("Len = %d, want %d", got, len(loop)+len(lan))
	}
	checkNodeDBInvariants(t, db, eng)
}

func TestNodeDBGlobalCapEvictsLargestOriginLRU(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_700_300_000, 0).UTC())

	t.Run("flood from one origin evicts itself", func(t *testing.T) {
		eng := storage.NewMemEngine()
		defer eng.Close()
		const maxNodes = 16
		db := newBoundedNodeDB(t, eng, clk, maxNodes, 16)

		honest := genNodeIDs(t, 8)
		honestIP := func(i int) net.IP { return net.IPv4(byte(11+i), byte(20+i), 0, 1) }
		for i, id := range honest {
			mustBond(t, db, id, honestIP(i), clk.Now())
		}
		// Distinct addresses (so the per-IP cap never fires) inside one /16.
		flood := genNodeIDs(t, 300)
		for i, id := range flood {
			if i%25 == 0 {
				clk.Advance(time.Second)
			}
			mustBond(t, db, id, net.IPv4(45, 33, byte(i/250), byte(i%250+1)), clk.Now())
			if got := db.Len(); got > maxNodes {
				t.Fatalf("Len = %d after %d flood IDs, above MaxNodes %d", got, i+1, maxNodes)
			}
		}
		if got := db.Len(); got != maxNodes {
			t.Fatalf("Len = %d, want %d", got, maxNodes)
		}
		for i, id := range honest {
			if !db.HasBondWithIP(id, honestIP(i), DiscV4BondExpiration) {
				t.Fatalf("honest peer %s in another origin was evicted by the flood", id.ShortHex())
			}
		}
		for _, id := range flood[len(flood)-(maxNodes-len(honest)):] {
			if !hasEntry(db, id) {
				t.Fatalf("recent flood identity %s evicted before older ones", id.ShortHex())
			}
		}
		checkNodeDBInvariants(t, db, eng)
	})

	t.Run("equal origins evict least recently active", func(t *testing.T) {
		eng := storage.NewMemEngine()
		defer eng.Close()
		db := newBoundedNodeDB(t, eng, clk, 4, 16)
		ids := genNodeIDs(t, 5)
		ip := func(i int) net.IP { return net.IPv4(byte(60+i), 1, 1, 1) }
		// All four bond within the same second, so write order breaks the tie.
		for i := 0; i < 4; i++ {
			mustBond(t, db, ids[i], ip(i), clk.Now())
		}
		// Refresh the oldest by time; the next oldest (ids[1]) becomes LRU.
		clk.Advance(time.Second)
		if err := db.UpdateLastPing(ids[0], clk.Now()); err != nil {
			t.Fatal(err)
		}
		// A findnode failure is not activity and must not rescue ids[1].
		if _, err := db.RecordFindFail(ids[1]); err != nil {
			t.Fatal(err)
		}
		mustBond(t, db, ids[4], ip(4), clk.Now())
		if hasEntry(db, ids[1]) {
			t.Fatal("least recently active identity survived global eviction")
		}
		for _, i := range []int{0, 2, 3, 4} {
			if !hasEntry(db, ids[i]) {
				t.Fatalf("identity %d evicted instead of the LRU entry", i)
			}
		}
		if _, ok := db.Node(ids[1]); ok {
			t.Fatal("evicted identity still has :discover on disk")
		}
		checkNodeDBInvariants(t, db, eng)
	})
}

func TestNodeDBSeedsProtectedFromCapacityEviction(t *testing.T) {
	t.Parallel()
	clk := common.NewMockClock(time.Unix(1_700_400_000, 0).UTC())

	eng := storage.NewMemEngine()
	defer eng.Close()
	db := newBoundedNodeDB(t, eng, clk, 4, 1)
	seeds := genNodeIDs(t, 2)
	seedIP := net.IPv4(198, 51, 100, 1) // both seeds share one public IP
	for _, id := range seeds {
		db.ProtectNode(id)
		if err := db.UpdateNode(&p2p.Enode{ID: id, IP: seedIP, UDP: 35995, TCP: 35995}); err != nil {
			t.Fatalf("seed UpdateNode: %v", err)
		}
	}
	for i, id := range genNodeIDs(t, 50) {
		clk.Advance(time.Second)
		mustBond(t, db, id, net.IPv4(byte(70+i), 9, 9, 9), clk.Now())
	}
	for _, id := range seeds {
		if _, ok := db.Node(id); !ok {
			t.Fatalf("protected seed %s was evicted", id.ShortHex())
		}
	}
	if got := db.Len(); got != 4 {
		t.Fatalf("Len = %d, want 4", got)
	}
	checkNodeDBInvariants(t, db, eng)

	// Capacity held entirely by seeds: a new identity is refused, not stored.
	eng2 := storage.NewMemEngine()
	defer eng2.Close()
	full := newBoundedNodeDB(t, eng2, clk, 2, 16)
	for _, id := range seeds {
		full.ProtectNode(id)
		if err := full.UpdateNode(&p2p.Enode{ID: id, IP: seedIP, UDP: 35995, TCP: 35995}); err != nil {
			t.Fatal(err)
		}
	}
	extra := genNodeIDs(t, 1)[0]
	if err := full.UpdateNode(&p2p.Enode{ID: extra, IP: net.IPv4(8, 8, 4, 4), UDP: 1, TCP: 1}); !errors.Is(err, ErrNodeDBFull) {
		t.Fatalf("UpdateNode at seed-only capacity = %v, want ErrNodeDBFull", err)
	}
	if _, ok := full.Node(extra); ok || full.Len() != 2 {
		t.Fatalf("refused identity persisted: Len=%d", full.Len())
	}
	checkNodeDBInvariants(t, full, eng2)

	// NewDiscoveryV4 protects its configured seeds.
	eng3 := storage.NewMemEngine()
	defer eng3.Close()
	ddb := newBoundedNodeDB(t, eng3, clk, 3, 16)
	seedKey := mustKey(t)
	disc, err := NewDiscoveryV4(DiscoveryV4Config{
		Key:        mustKey(t),
		ListenAddr: "127.0.0.1:0",
		NodeDB:     ddb,
		Seeds:      []*p2p.Enode{{ID: seedKey.NodeID(), IP: net.IPv4(198, 51, 100, 9), UDP: 35995, TCP: 35995}},
		Clock:      clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disc.Stop()
	for i, id := range genNodeIDs(t, 20) {
		mustBond(t, ddb, id, net.IPv4(byte(120+i), 7, 7, 7), clk.Now())
	}
	if _, ok := ddb.Node(seedKey.NodeID()); !ok {
		t.Fatal("DiscoveryV4 seed evicted from bounded nodeDB")
	}
	checkNodeDBInvariants(t, ddb, eng3)
}

func TestNodeDBLoadsLegacyDBAndBoundsPersistAcrossReopen(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "network")
	shared := pebble.NewSharedCache(8 << 20)
	defer shared.Unref()
	cfg := pebble.DefaultConfig(shared)
	open := func() (*pebble.DB, storage.KVEngine) {
		t.Helper()
		pdb, err := pebble.Open(dir, cfg)
		if err != nil {
			t.Fatalf("pebble.Open: %v", err)
		}
		return pdb, pdb.AsKVEngine()
	}
	clk := common.NewMockClock(time.Unix(1_700_500_000, 0).UTC())
	base := clk.Now().Unix()

	// 1. A pre-LUP-169 nodeDB: no bounds, 60 identities bonded from one IP.
	pdb, eng := open()
	writeVersion(t, eng)
	honest := genNodeIDs(t, 10)
	honestIP := func(i int) net.IP { return net.IPv4(byte(31+i), byte(40+i), 1, 1) }
	for i, id := range honest {
		writeLegacyRecord(t, eng, id, honestIP(i), base-100, base-100)
	}
	attackerIP := net.IPv4(203, 0, 113, 66)
	churn := genNodeIDs(t, 60)
	for i, id := range churn {
		writeLegacyRecord(t, eng, id, attackerIP, base-1000+int64(i), base-1000+int64(i))
	}
	orphan := genNodeIDs(t, 1)[0]
	var buf [binary.MaxVarintLen64]byte
	ob := eng.NewBatch()
	_ = ob.Set(makeNodeKey(orphan, nodeDBLastPingSuffix), buf[:binary.PutVarint(buf[:], base-10)])
	junkKey := []byte("n:not-a-node-key")
	_ = ob.Set(junkKey, []byte{1})
	if err := ob.Commit(false); err != nil {
		t.Fatal(err)
	}
	_ = ob.Close()

	// 2. Open with bounds: the legacy format loads and is trimmed in place.
	const perIP = 4
	db, err := NewNodeDBWithLimits(eng, clk, NodeDBLimits{MaxNodes: 32, MaxNodesPerIP: perIP})
	if err != nil {
		t.Fatalf("open legacy nodeDB: %v", err)
	}
	want := len(honest) + perIP + 1
	if got := db.Len(); got != want {
		t.Fatalf("Len after trimming legacy DB = %d, want %d", got, want)
	}
	for i, id := range honest {
		if !db.HasBondWithIP(id, honestIP(i), DiscV4BondExpiration) {
			t.Fatalf("honest legacy record %s lost on load", id.ShortHex())
		}
	}
	for i, id := range churn {
		if kept, wantKept := hasEntry(db, id), i >= len(churn)-perIP; kept != wantKept {
			t.Fatalf("churn[%d] kept=%v, want %v (newest %d per IP survive)", i, kept, wantKept, perIP)
		}
	}
	if db.LastPing(orphan).IsZero() {
		t.Fatal("orphan :lastping record dropped on load")
	}
	checkNodeDBInvariants(t, db, eng)
	snapshot, _ := nodeIDsOnDisk(t, eng)
	_ = db.Close()
	if err := pdb.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Reopen (default limits): identical state, nothing further trimmed.
	pdb, eng = open()
	db, err = NewNodeDB(eng, clk)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := db.Len(); got != want {
		t.Fatalf("Len after reopen = %d, want %d", got, want)
	}
	reopened, _ := nodeIDsOnDisk(t, eng)
	for id := range snapshot {
		if _, ok := reopened[id]; !ok {
			t.Fatalf("identity %s lost across reopen", id.ShortHex())
		}
	}
	val, closer, err := eng.Get(nodeDBVersionKey)
	if err != nil {
		t.Fatalf("version key: %v", err)
	}
	if v, n := binary.Varint(val); n <= 0 || v != NodeDBVersion {
		t.Fatalf("schema version changed to %d", v)
	}
	_ = closer.Close()
	if _, closer, err := eng.Get(junkKey); err != nil {
		t.Fatalf("unrelated key under n: was touched: %v", err)
	} else {
		_ = closer.Close()
	}
	// New bonded writes after reopen still enforce the per-IP bound.
	for _, id := range genNodeIDs(t, 30) {
		mustBond(t, db, id, attackerIP, clk.Now())
	}
	if got := countByBondIP(db, attackerIP); got != NodeDBMaxNodesPerIP {
		t.Fatalf("attacker IP after reopen holds %d identities, want %d", got, NodeDBMaxNodesPerIP)
	}
	checkNodeDBInvariants(t, db, eng)
	_ = db.Close()
	if err := pdb.Close(); err != nil {
		t.Fatal(err)
	}

	// 4. Reopen with a smaller global bound: trimming keeps origin diversity
	// (no group keeps two entries while another group was emptied).
	pdb, eng = open()
	defer pdb.Close()
	db, err = NewNodeDBWithLimits(eng, clk, NodeDBLimits{MaxNodes: 6, MaxNodesPerIP: perIP})
	if err != nil {
		t.Fatalf("reopen smaller: %v", err)
	}
	defer db.Close()
	if got := db.Len(); got != 6 {
		t.Fatalf("Len after trimming to 6 = %d", got)
	}
	db.mu.RLock()
	for g, set := range db.byGroup {
		if len(set) > 1 {
			db.mu.RUnlock()
			t.Fatalf("origin group %x kept %d entries while trimming to 6 of 12 groups", g, len(set))
		}
	}
	db.mu.RUnlock()
	checkNodeDBInvariants(t, db, eng)
}

func TestNodeDBLoadTrimsOversizedLegacyDB(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_700_600_000, 0).UTC())
	base := clk.Now().Unix()
	writeVersion(t, eng)

	// 600 stale flood records over 30 /16s (well above 2*MaxNodes, so the
	// bounded-memory mid-load trim runs), plus 10 recent honest peers each in
	// its own /16.
	flood := genNodeIDs(t, 600)
	for i, id := range flood {
		writeLegacyRecord(t, eng, id, net.IPv4(100, byte(i%30), byte(i/30), 1), base-5000+int64(i), base-5000+int64(i))
	}
	honest := genNodeIDs(t, 10)
	for i, id := range honest {
		writeLegacyRecord(t, eng, id, net.IPv4(byte(150+i), 1, 1, 1), base-10, base-10)
	}

	db := newBoundedNodeDB(t, eng, clk, 16, 16)
	if got := db.Len(); got != 16 {
		t.Fatalf("Len = %d, want 16", got)
	}
	for _, id := range honest {
		if !hasEntry(db, id) {
			t.Fatalf("recent honest peer %s trimmed from oversized legacy DB", id.ShortHex())
		}
	}
	checkNodeDBInvariants(t, db, eng)
}

// compactCountingEngine counts Compact calls on an otherwise unchanged engine.
type compactCountingEngine struct {
	storage.KVEngine
	compacts atomic.Int32
}

func (e *compactCountingEngine) Compact(start, end []byte) error {
	e.compacts.Add(1)
	return e.KVEngine.Compact(start, end)
}

func TestNodeDBExpireCompactsAfterEvictionChurn(t *testing.T) {
	t.Parallel()
	mem := storage.NewMemEngine()
	defer mem.Close()
	eng := &compactCountingEngine{KVEngine: mem}
	clk := common.NewMockClock(time.Unix(1_700_700_000, 0).UTC())
	db := newBoundedNodeDB(t, eng, clk, NodeDBMaxNodes, 1)
	if got := eng.compacts.Load(); got != 0 {
		t.Fatalf("clean open compacted %d times", got)
	}

	ip := net.IPv4(203, 0, 113, 99)
	for _, id := range genNodeIDs(t, nodeDBCompactAfterDeletes+5) {
		mustBond(t, db, id, ip, clk.Now())
	}
	if got := db.Len(); got != 1 {
		t.Fatalf("Len = %d, want 1", got)
	}
	if got := eng.compacts.Load(); got != 0 {
		t.Fatalf("compaction ran on the write path (%d times)", got)
	}
	if _, err := db.ExpireNodes(NodeDBExpiration, nil); err != nil {
		t.Fatal(err)
	}
	if got := eng.compacts.Load(); got != 1 {
		t.Fatalf("ExpireNodes compactions = %d after %d evictions, want 1", got, nodeDBCompactAfterDeletes+4)
	}
	if _, err := db.ExpireNodes(NodeDBExpiration, nil); err != nil {
		t.Fatal(err)
	}
	if got := eng.compacts.Load(); got != 1 {
		t.Fatalf("ExpireNodes compacted again without new deletions (%d)", got)
	}
	checkNodeDBInvariants(t, db, eng)
}

func TestNodeDBConcurrentBoundedWritesAreConsistent(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_700_800_000, 0).UTC())
	const maxNodes, perIP = 32, 3
	db := newBoundedNodeDB(t, eng, clk, maxNodes, perIP)

	ids := genNodeIDs(t, 300)
	ips := []net.IP{
		net.IPv4(203, 0, 113, 1), net.IPv4(203, 0, 113, 2), net.IPv4(203, 0, 7, 3),
		net.IPv4(45, 33, 1, 1), net.IPv4(45, 33, 2, 2), net.IPv4(8, 8, 8, 8),
		net.IPv4(127, 0, 0, 1), net.ParseIP("2001:db8::1"), net.ParseIP("2001:db8::2"),
	}
	seeds := ids[:2]
	for _, id := range seeds {
		db.ProtectNode(id)
	}

	var (
		wg     sync.WaitGroup
		stop   atomic.Bool
		errMu  sync.Mutex
		failed error
	)
	fail := func(err error) {
		errMu.Lock()
		if failed == nil {
			failed = err
		}
		errMu.Unlock()
	}
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(seed uint64) {
			defer wg.Done()
			r := rand.New(rand.NewPCG(seed, 0x169))
			for i := 0; i < 400; i++ {
				id := ids[r.IntN(len(ids))]
				ip := ips[r.IntN(len(ips))]
				now := clk.Now()
				var err error
				switch r.IntN(7) {
				case 0, 1:
					err = db.RecordBond(&p2p.Enode{ID: id, IP: ip, UDP: 1, TCP: 1}, ip, now, now)
				case 2:
					err = db.UpdateNode(&p2p.Enode{ID: id, IP: ip, UDP: 2, TCP: 2})
				case 3:
					err = db.UpdateLastPing(id, now)
				case 4:
					err = db.UpdateLastPongFromIP(id, ip, now)
				case 5:
					_, err = db.RecordFindFail(id)
				case 6:
					err = db.DeleteNode(id)
				}
				if err != nil {
					fail(fmt.Errorf("op on %s: %w", id.ShortHex(), err))
					return
				}
			}
		}(uint64(w + 1))
	}
	var readers sync.WaitGroup
	for rdr := 0; rdr < 2; rdr++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for !stop.Load() {
				id := ids[rand.IntN(len(ids))]
				_ = db.HasBondWithIP(id, ips[0], DiscV4BondExpiration)
				_, _ = db.Node(id)
				_ = db.QuerySeeds(16, NodeDBExpiration)
				if n := db.Len(); n > maxNodes {
					fail(fmt.Errorf("Len = %d above MaxNodes", n))
				}
			}
		}()
	}
	readers.Add(1)
	go func() {
		defer readers.Done()
		for !stop.Load() {
			clk.Advance(time.Hour)
			if _, err := db.ExpireNodes(NodeDBExpiration, map[p2p.NodeID]struct{}{seeds[0]: {}}); err != nil {
				fail(err)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	wg.Wait()
	stop.Store(true)
	readers.Wait()
	if failed != nil {
		t.Fatal(failed)
	}
	checkNodeDBInvariants(t, db, eng)

	// The index rebuilt from disk at reopen agrees with the live one.
	live := make(map[p2p.NodeID]struct{})
	db.mu.RLock()
	for id := range db.entries {
		live[id] = struct{}{}
	}
	db.mu.RUnlock()
	_ = db.Close()
	// Seed protection is in-memory (NewDiscoveryV4 re-applies it), so the
	// reopened nodeDB charges the seeds to their IPs; allow for that.
	re := newBoundedNodeDB(t, eng, clk, maxNodes, perIP+len(seeds))
	if re.Len() != len(live) {
		t.Fatalf("reopened Len = %d, live index had %d", re.Len(), len(live))
	}
	for id := range live {
		if !hasEntry(re, id) {
			t.Fatalf("identity %s missing after reopen", id.ShortHex())
		}
	}
	checkNodeDBInvariants(t, re, eng)
}

// Seeds must be protected before the index is loaded: protecting them only
// after open is too late, because the trim at open has already run.
func TestNodeDBSeedsProtectedAtOpenSurviveTrim(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_701_000_000, 0).UTC())
	ids := genNodeIDs(t, 2)
	seed, other := ids[0], ids[1]
	ip := net.IPv4(198, 51, 100, 9)
	opts := NodeDBOptions{
		Limits:       NodeDBLimits{MaxNodes: 8, MaxNodesPerIP: 1},
		ProtectedIDs: []p2p.NodeID{seed},
	}

	db, err := OpenNodeDBWithOptions(eng, clk, opts)
	if err != nil {
		t.Fatal(err)
	}
	// The seed bonds first and another identity bonds on the same IP later;
	// the seed is exempt from the per-IP bound, so both are kept.
	mustBond(t, db, seed, ip, clk.Now())
	clk.Advance(time.Minute)
	mustBond(t, db, other, ip, clk.Now())
	if !hasEntry(db, seed) || !hasEntry(db, other) {
		t.Fatal("seed and its IP neighbour must both be stored")
	}
	_ = db.Close()

	// Reopen with identical limits and the seed protected at open: the seed,
	// the least recently active identity on its IP, keeps its bond.
	db, err = OpenNodeDBWithOptions(eng, clk, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !db.HasBondWithIP(seed, ip, DiscV4BondExpiration) {
		t.Fatal("protected seed lost its bond to the trim at open")
	}
	if n, ok := db.Node(seed); !ok || !n.IP.Equal(ip) {
		t.Fatalf("protected seed endpoint lost at open: ok=%v node=%+v", ok, n)
	}
	if !hasEntry(db, other) || db.Len() != 2 {
		t.Fatalf("reopen changed the nodeDB: Len=%d", db.Len())
	}
	checkNodeDBInvariants(t, db, eng)
	_ = db.Close()

	// Control: the former wiring (open, then ProtectNode) loses the seed.
	db, err = NewNodeDBWithLimits(eng, clk, opts.Limits)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.ProtectNode(seed)
	if hasEntry(db, seed) {
		t.Fatal("control: an unprotected open was expected to trim the older seed")
	}
	if !hasEntry(db, other) {
		t.Fatal("control: the newer identity must be kept")
	}
	checkNodeDBInvariants(t, db, eng)
}

// 0.0.0.0 and :: identify no host. They must share the capped unknown-IP
// bucket instead of being exempt like loopback and private addresses.
func TestNodeDBUnspecifiedIPsUseCappedUnknownBucket(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ips  []net.IP
	}{
		{"IPv4 0.0.0.0", []net.IP{net.IPv4zero}},
		{"IPv6 ::", []net.IP{net.IPv6unspecified}},
		{"IPv4 and IPv6 share one bucket", []net.IP{net.IPv4zero, net.IPv6unspecified}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eng := storage.NewMemEngine()
			defer eng.Close()
			clk := common.NewMockClock(time.Unix(1_701_100_000, 0).UTC())
			const perIP = 3
			db := newBoundedNodeDB(t, eng, clk, 64, perIP)

			bonded := genNodeIDs(t, 12)
			for i, id := range bonded {
				mustBond(t, db, id, tc.ips[i%len(tc.ips)], clk.Now())
				clk.Advance(time.Second)
			}
			// An endpoint-only write with an unspecified IP is charged there too.
			for i, id := range genNodeIDs(t, 4) {
				n := &p2p.Enode{ID: id, IP: tc.ips[i%len(tc.ips)], UDP: 1, TCP: 1}
				if err := db.UpdateNode(n); err != nil {
					t.Fatal(err)
				}
				clk.Advance(time.Second)
			}
			if got := db.Len(); got != perIP {
				t.Fatalf("Len = %d, want %d: unspecified IPs escaped the unknown-IP bound", got, perIP)
			}
			db.mu.RLock()
			inBucket := len(db.byIP[nodeDBNoIP])
			for id, e := range db.entries {
				if !e.capped || e.ipKey != nodeDBNoIP || e.group != nodeDBNoIP {
					db.mu.RUnlock()
					t.Fatalf("%s: capped=%v ipKey=%q group=%q, want the capped unknown-IP bucket", id.ShortHex(), e.capped, e.ipKey, e.group)
				}
			}
			db.mu.RUnlock()
			if inBucket != perIP {
				t.Fatalf("unknown-IP bucket holds %d, want %d", inBucket, perIP)
			}
			checkNodeDBInvariants(t, db, eng)

			// Control: loopback stays exempt.
			for _, id := range genNodeIDs(t, 2*perIP) {
				mustBond(t, db, id, net.IPv4(127, 0, 0, 1), clk.Now())
			}
			if got := db.Len(); got != 3*perIP {
				t.Fatalf("Len = %d after loopback bonds, want %d", got, 3*perIP)
			}
			checkNodeDBInvariants(t, db, eng)
		})
	}
}

// A findnode failure or ping that lands after its NodeID was evicted must not
// recreate it as an orphan in the unknown-IP bucket. (The endpoint refresh this
// test also covered is gone: since LUP-175 a bonded peer's table refresh writes
// nothing to the nodeDB. The bond-guarded writes that replaced it are covered by
// TestNodeDBStaleBondWritesDoNotRecreateEvictedNode.)
func TestNodeDBLateUpdatesDoNotRecreateEvictedNodes(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()
	clk := common.NewMockClock(time.Unix(1_701_200_000, 0).UTC())
	db := newBoundedNodeDB(t, eng, clk, 16, 1)

	// The unknown-IP bucket (per-IP bound 1) holds one identity.
	unknown := genNodeIDs(t, 1)[0]
	if err := db.UpdateNode(&p2p.Enode{ID: unknown, IP: net.IPv4zero, UDP: 1, TCP: 1}); err != nil {
		t.Fatal(err)
	}
	// x bonds, then a newer identity on its IP evicts it.
	ids := genNodeIDs(t, 2)
	x, y := ids[0], ids[1]
	ip := net.IPv4(203, 0, 113, 7)
	mustBond(t, db, x, ip, clk.Now())
	clk.Advance(time.Second)
	mustBond(t, db, y, ip, clk.Now())
	if hasEntry(db, x) {
		t.Fatal("setup: x should have been evicted by y")
	}

	// Late writes for x from a findnode or ping that was in flight.
	if evicted, err := db.RecordFindFail(x); err != nil || evicted {
		t.Fatalf("late RecordFindFail = (%v, %v), want (false, nil)", evicted, err)
	}
	if err := db.UpdateLastPing(x, clk.Now()); err != nil {
		t.Fatal(err)
	}
	if hasEntry(db, x) || db.FindFails(x) != 0 || !db.LastPing(x).IsZero() {
		t.Fatal("late update recreated the evicted identity")
	}
	if onDisk, _ := nodeIDsOnDisk(t, eng); len(onDisk) != 2 {
		t.Fatalf("engine holds %d identities, want 2", len(onDisk))
	}
	if !hasEntry(db, unknown) || !db.HasBondWithIP(y, ip, DiscV4BondExpiration) {
		t.Fatal("late update for an evicted node evicted another identity")
	}
	checkNodeDBInvariants(t, db, eng)

	// Persisted identities are still updated.
	if _, err := db.RecordFindFail(y); err != nil || db.FindFails(y) != 1 {
		t.Fatalf("RecordFindFail on a stored node: fails=%d err=%v", db.FindFails(y), err)
	}
	clk.Advance(time.Second)
	if err := db.UpdateLastPing(y, clk.Now()); err != nil || !db.LastPing(y).Equal(clk.Now()) {
		t.Fatalf("UpdateLastPing on a stored node: %v (err %v)", db.LastPing(y), err)
	}
	checkNodeDBInvariants(t, db, eng)
}
