package libp2p

import (
	"fmt"
	"net"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// LUP-174 (#38): limited Seeds(n) calls must rotate across every origin group
// instead of always returning the lexicographically smallest ones.

// resetSeedRotation clears the Seeds rotation and fixes the first-call offset so
// tests do not depend on the random per-process start.
func resetSeedRotation(db *PeerDB, offset uint64) {
	db.seedMu.Lock()
	defer db.seedMu.Unlock()
	db.seedLastOrigin = ""
	db.seedHasLast = false
	db.seedOffset = offset
}

func newSeedTestDB(t *testing.T) *PeerDB {
	t.Helper()
	db, err := NewPeerDB(PeerDBConfig{
		Clock:      common.NewMockClock(time.Unix(1_700_300_000, 0).UTC()),
		MaxRecords: 10_000,
	})
	if err != nil {
		t.Fatalf("NewPeerDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	resetSeedRotation(db, 0)
	return db
}

var seedTestAddrSeq atomic.Int64

// seedTestAddr returns a distinct dialable multiaddr; safe for parallel tests.
func seedTestAddr() string {
	i := seedTestAddrSeq.Add(1)
	return fmt.Sprintf("/ip4/203.0.113.%d/tcp/%d", i%250+1, 30000+i)
}

// addOriginPeers inserts count fresh peers into origin and returns their IDs.
func addOriginPeers(t *testing.T, db *PeerDB, origin string, count int) []peer.ID {
	t.Helper()
	ids := make([]peer.ID, 0, count)
	for range count {
		id := mustPeerID(t)
		if _, _, err := db.Upsert(id, []string{seedTestAddr()}, origin); err != nil {
			t.Fatalf("Upsert(%s): %v", origin, err)
		}
		ids = append(ids, id)
	}
	return ids
}

func deletePeers(t *testing.T, db *PeerDB, ids []peer.ID) {
	t.Helper()
	for _, id := range ids {
		if err := db.Delete(id); err != nil {
			t.Fatalf("Delete: %v", err)
		}
	}
}

func v4Origin(a, b byte) string {
	g, _ := OriginGroupFromIP(net.IPv4(a, b, 7, 9))
	return g
}

func v6Origin(s string) string {
	g, _ := OriginGroupFromIP(net.ParseIP(s))
	return g
}

func seedOrigins(seeds []PeerEntry) []string {
	out := make([]string, len(seeds))
	for i, s := range seeds {
		out[i] = s.Record.Origin
	}
	return out
}

// assertNoDuplicateSeeds fails if one Seeds result holds the same peer twice
// or an entry without addresses. It uses Errorf so goroutines may call it.
func assertNoDuplicateSeeds(t *testing.T, seeds []PeerEntry) {
	t.Helper()
	seen := make(map[peer.ID]struct{}, len(seeds))
	for _, s := range seeds {
		if _, dup := seen[s.ID]; dup {
			t.Errorf("Seeds returned peer %s twice in one call", s.ID)
		}
		seen[s.ID] = struct{}{}
		if len(s.Record.Addrs) == 0 {
			t.Errorf("Seeds returned peer %s without addresses", s.ID)
		}
	}
}

// fortyOrigins returns 34 IPv4 /16 groups, 4 IPv6 /48 groups, relayed and
// unobserved. String order differs from numeric order ("ipv4:9." sorts after
// "ipv4:89."), so the old code starved several numerically small prefixes too.
func fortyOrigins() []string {
	octets := []byte{1, 2, 3, 5, 8, 9, 11, 13, 17, 19, 23, 29, 31, 37, 41, 43, 47,
		53, 59, 61, 67, 71, 73, 79, 83, 89, 97, 101, 103, 107, 109, 113, 199, 223}
	var out []string
	for _, a := range octets {
		out = append(out, v4Origin(a, 1))
	}
	out = append(out,
		v6Origin("2001:db8:1::1"),
		v6Origin("2a01:4f8:c0c::1"),
		v6Origin("2600:1f18:aa::1"),
		v6Origin("2c0f:fb50:4002::1"),
		OriginRelayed,
		OriginUnobserved,
	)
	return out
}

func TestPeerDBSeedsRotatesAcrossAllOriginGroups(t *testing.T) {
	t.Parallel()
	db := newSeedTestDB(t)

	origins := fortyOrigins()
	if len(origins) != 40 {
		t.Fatalf("fixture has %d origins, want 40", len(origins))
	}
	for i, o := range origins {
		addOriginPeers(t, db, o, 1+i%3) // uneven group sizes: 1, 2 or 3 peers
	}
	sorted := slices.Clone(origins)
	sort.Strings(sorted)

	// These groups sort after every "ipv4:1xx" prefix. Before LUP-174 a
	// limited Seeds(16) call never reached any of them.
	starved := []string{v4Origin(5, 1), v4Origin(9, 1), v4Origin(89, 1), v4Origin(97, 1),
		v6Origin("2001:db8:1::1"), v6Origin("2c0f:fb50:4002::1"), OriginRelayed, OriginUnobserved}
	for _, o := range starved {
		if idx := slices.Index(sorted, o); idx < 16 {
			t.Fatalf("fixture error: %s sorts at %d, want >= 16 so the old code would starve it", o, idx)
		}
	}

	const n = 16
	visits := make(map[string]int)
	var calls [][]string
	for c := range 5 { // 5 calls * 16 = 80 slots = exactly 2 full cycles over 40 origins
		seeds := db.Seeds(n)
		assertNoDuplicateSeeds(t, seeds)
		got := seedOrigins(seeds)
		want := make([]string, n)
		for j := range n {
			want[j] = sorted[(c*n+j)%len(sorted)]
		}
		if !slices.Equal(got, want) {
			t.Fatalf("call %d origins:\n got %v\nwant %v", c, got, want)
		}
		calls = append(calls, got)
		for _, o := range got {
			visits[o]++
		}
	}

	// ceil(40/16) = 3 calls must cover every origin group.
	union := make(map[string]struct{})
	for _, call := range calls[:3] {
		for _, o := range call {
			union[o] = struct{}{}
		}
	}
	for _, o := range origins {
		if _, ok := union[o]; !ok {
			t.Errorf("origin %s not seeded within 3 Seeds(16) calls", o)
		}
	}
	for _, o := range starved {
		if _, ok := union[o]; !ok {
			t.Errorf("previously starved origin %s still not seeded", o)
		}
	}
	// Consecutive calls must not repeat a group while unvisited groups remain.
	for _, o := range calls[0] {
		if slices.Contains(calls[1], o) {
			t.Errorf("origin %s returned by both call 0 and call 1 while 8 groups were still unvisited", o)
		}
	}
	// Over two full cycles every origin is visited exactly twice.
	for _, o := range origins {
		if visits[o] != 2 {
			t.Errorf("origin %s visited %d times in 5 calls, want 2", o, visits[o])
		}
	}
}

func TestPeerDBSeedsFirstCallUsesOffset(t *testing.T) {
	t.Parallel()
	db := newSeedTestDB(t)
	origins := fortyOrigins()[:10]
	for _, o := range origins {
		addOriginPeers(t, db, o, 1)
	}
	sorted := slices.Clone(origins)
	sort.Strings(sorted)

	resetSeedRotation(db, 17) // 17 % 10 = 7
	got := seedOrigins(db.Seeds(4))
	want := []string{sorted[7], sorted[8], sorted[9], sorted[0]}
	if !slices.Equal(got, want) {
		t.Fatalf("first call with offset 17:\n got %v\nwant %v", got, want)
	}
	// Later calls continue from the cursor, not from the offset.
	got = seedOrigins(db.Seeds(4))
	want = []string{sorted[1], sorted[2], sorted[3], sorted[4]}
	if !slices.Equal(got, want) {
		t.Fatalf("second call:\n got %v\nwant %v", got, want)
	}
}

func TestPeerDBSeedsRotationSurvivesOriginChurn(t *testing.T) {
	t.Parallel()
	db := newSeedTestDB(t)

	o1, o2, o3, o4 := v4Origin(1, 1), v4Origin(2, 1), v4Origin(3, 1), v4Origin(4, 1)
	o5, o6, o7, o8 := v4Origin(5, 1), v4Origin(6, 1), v4Origin(7, 1), v4Origin(8, 1)
	ids := make(map[string][]peer.ID)
	for _, o := range []string{o1, o2, o3, o4, o5, o6, o7, o8} {
		ids[o] = addOriginPeers(t, db, o, 1)
	}

	const n = 3
	check := func(step string, want ...string) {
		t.Helper()
		seeds := db.Seeds(n)
		assertNoDuplicateSeeds(t, seeds)
		if got := seedOrigins(seeds); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %v\nwant %v", step, got, want)
		}
	}

	check("initial", o1, o2, o3)

	// Shrink: drop the last-visited origin (o3) and one before it (o2). An
	// index cursor advanced by n would now start at o6 and skip o4 and o5.
	deletePeers(t, db, ids[o3])
	deletePeers(t, db, ids[o2])
	check("after removing last-visited and earlier origins", o4, o5, o6)

	// Grow: add a group that sorts before the cursor, one just after it, and
	// the high-sorting IPv6, relayed and unobserved groups. An index cursor
	// would now revisit o6. The key cursor visits the new o6b next and reaches
	// o0 on wrap-around.
	o0 := v4Origin(0, 1)
	o6b := v4Origin(6, 9)
	v6 := v6Origin("2a01:4f8:c0c::1")
	for _, o := range []string{o0, o6b, v6, OriginRelayed, OriginUnobserved} {
		ids[o] = addOriginPeers(t, db, o, 1)
	}
	check("new origin right after cursor", o6b, o7, o8)
	check("high-sorting ipv6/relayed/unobserved", v6, OriginRelayed, OriginUnobserved)

	// Shrink at the top: the last-visited origin (unobserved) was the highest
	// key. Removing it must wrap to the lowest origin, including o0, which was
	// inserted before the cursor.
	deletePeers(t, db, ids[OriginUnobserved])
	check("wrap after removing highest last-visited origin", o0, o1, o4)
	check("continue after wrap", o5, o6, o6b)

	// Shrink below n: only two single-peer groups remain, so the call returns
	// both, once each, with no duplicate.
	for _, o := range []string{o0, o1, o4, o5, o6, o6b, o7, v6} {
		deletePeers(t, db, ids[o])
	}
	check("fewer origins than n", o8, OriginRelayed)

	// Grow back: the cursor is now relayed, so the next call starts at the
	// first origin after it, which wraps to o8.
	ids[o2] = addOriginPeers(t, db, o2, 1)
	ids[OriginUnobserved] = addOriginPeers(t, db, OriginUnobserved, 1)
	check("regrow after shrink", OriginUnobserved, o2, o8)
}

func TestPeerDBSeedsRotatesExtraSlotsAndKeepsGroupOrder(t *testing.T) {
	t.Parallel()
	db := newSeedTestDB(t)

	oa, ob, oc, od := v4Origin(11, 1), v4Origin(12, 1), v4Origin(13, 1), v4Origin(14, 1)
	groups := make(map[string][]peer.ID)
	for _, o := range []string{oa, ob, oc, od} {
		groups[o] = addOriginPeers(t, db, o, 2)
	}
	// Within a group, lower FailCount ranks first.
	worse := groups[oa][0]
	if _, err := db.RecordDialFailure(worse); err != nil {
		t.Fatal(err)
	}

	// n = 5 with four groups: one group gets a second slot each call, and that
	// group rotates instead of always being the first.
	wantExtra := []string{oa, ob, oc, od, oa}
	for c, extra := range wantExtra {
		seeds := db.Seeds(5)
		assertNoDuplicateSeeds(t, seeds)
		if len(seeds) != 5 {
			t.Fatalf("call %d: got %d seeds, want 5", c, len(seeds))
		}
		perOrigin := make(map[string][]peer.ID)
		for _, s := range seeds {
			perOrigin[s.Record.Origin] = append(perOrigin[s.Record.Origin], s.ID)
		}
		if len(perOrigin) != 4 {
			t.Fatalf("call %d: got %d origins, want all 4", c, len(perOrigin))
		}
		if got := seeds[4].Record.Origin; got != extra {
			t.Fatalf("call %d: extra slot went to %s, want %s", c, got, extra)
		}
		if aIDs := perOrigin[oa]; aIDs[0] == worse {
			t.Fatalf("call %d: peer with FailCount 1 ranked ahead of its healthy group peer", c)
		}
	}
}

func TestPeerDBSeedsNoDuplicatesAndBalancedForEveryN(t *testing.T) {
	t.Parallel()
	db := newSeedTestDB(t)

	sizes := map[string]int{
		v4Origin(1, 1):                5,
		v4Origin(200, 7):              1,
		v6Origin("2001:db8:1::1"):     3,
		OriginRelayed:                 2,
		OriginUnobserved:              4,
		v6Origin("2c0f:fb50:4002::1"): 1,
	}
	total := 0
	for o, sz := range sizes {
		addOriginPeers(t, db, o, sz)
		total += sz
	}
	// A record without addresses is never a seed.
	noAddr := mustPeerID(t)
	if _, _, err := db.Upsert(noAddr, nil, v4Origin(1, 1)); err != nil {
		t.Fatal(err)
	}

	for n := 1; n <= total+3; n++ {
		seeds := db.Seeds(n)
		assertNoDuplicateSeeds(t, seeds)
		if want := min(n, total); len(seeds) != want {
			t.Fatalf("Seeds(%d) returned %d entries, want %d", n, len(seeds), want)
		}
		counts := make(map[string]int)
		for _, s := range seeds {
			if s.ID == noAddr {
				t.Fatalf("Seeds(%d) returned a record without addresses", n)
			}
			counts[s.Record.Origin]++
		}
		// Round-robin balance: a group may trail another by more than one
		// slot only if it has no peers left.
		for x, cx := range counts {
			for y := range sizes {
				if cy := counts[y]; cy+1 < cx && cy < sizes[y] {
					t.Fatalf("Seeds(%d) unbalanced: %s has %d, %s has %d of %d", n, x, cx, y, cy, sizes[y])
				}
			}
		}
	}
}

type seedCursorState struct {
	lastOrigin string
	hasLast    bool
	offset     uint64
}

func seedCursor(db *PeerDB) seedCursorState {
	db.seedMu.Lock()
	defer db.seedMu.Unlock()
	return seedCursorState{db.seedLastOrigin, db.seedHasLast, db.seedOffset}
}

// Calls that return no entries must keep the result shape of the
// pre-rotation code (nil for n <= 0 or an empty DB, a non-nil empty slice
// when no record has an address) and must not move the rotation cursor.
func TestPeerDBSeedsEmptyResultsKeepShapeAndCursor(t *testing.T) {
	t.Parallel()

	oa, ob, oc, od := v4Origin(21, 1), v4Origin(22, 1), v4Origin(23, 1), v4Origin(24, 1)
	addAddressless := func(t *testing.T, db *PeerDB) {
		t.Helper()
		for _, o := range []string{oa, ob, oc} {
			if _, _, err := db.Upsert(mustPeerID(t), nil, o); err != nil {
				t.Fatalf("Upsert(%s, no addrs): %v", o, err)
			}
		}
	}
	cases := []struct {
		name    string
		setup   func(t *testing.T, db *PeerDB)
		n       int
		wantNil bool
	}{
		{name: "n=0 on populated DB", setup: func(t *testing.T, db *PeerDB) { addOriginPeers(t, db, oa, 1) }, n: 0, wantNil: true},
		{name: "n<0 on populated DB", setup: func(t *testing.T, db *PeerDB) { addOriginPeers(t, db, oa, 1) }, n: -3, wantNil: true},
		{name: "n=0 on empty DB", setup: func(*testing.T, *PeerDB) {}, n: 0, wantNil: true},
		{name: "empty DB", setup: func(*testing.T, *PeerDB) {}, n: 4, wantNil: true},
		{name: "addressless DB", setup: addAddressless, n: 4, wantNil: false},
		{name: "addressless DB n=1", setup: addAddressless, n: 1, wantNil: false},
	}
	for _, tc := range cases {
		for _, hasLast := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cursorSet=%v", tc.name, hasLast), func(t *testing.T) {
				t.Parallel()
				db := newSeedTestDB(t)
				tc.setup(t, db)
				// Put the cursor on oa, or leave it unset with offset 1.
				db.seedMu.Lock()
				db.seedLastOrigin, db.seedHasLast, db.seedOffset = "", false, 1
				if hasLast {
					db.seedLastOrigin, db.seedHasLast = oa, true
				}
				db.seedMu.Unlock()
				before := seedCursor(db)

				for range 3 {
					got := db.Seeds(tc.n)
					if len(got) != 0 {
						t.Fatalf("Seeds(%d) returned %d entries, want 0", tc.n, len(got))
					}
					if (got == nil) != tc.wantNil {
						t.Fatalf("Seeds(%d) returned nil=%v, want nil=%v", tc.n, got == nil, tc.wantNil)
					}
					if after := seedCursor(db); after != before {
						t.Fatalf("Seeds(%d) moved the cursor: before %+v, after %+v", tc.n, before, after)
					}
				}

				// The preserved cursor drives the next non-empty call. With
				// the cursor on oa the rotation resumes at ob; with no cursor
				// it starts at offset 1 of the sorted origins, also ob.
				for _, o := range []string{oa, ob, oc, od} {
					addOriginPeers(t, db, o, 1)
				}
				if got, want := seedOrigins(db.Seeds(2)), []string{ob, oc}; !slices.Equal(got, want) {
					t.Fatalf("first non-empty call after empty calls: got %v, want %v", got, want)
				}
			})
		}
	}
}

func TestPeerDBSeedsConcurrentCallersAdvanceRotationOnce(t *testing.T) {
	t.Parallel()
	db := newSeedTestDB(t)

	origins := fortyOrigins()[:24]
	for _, o := range origins {
		addOriginPeers(t, db, o, 1)
	}

	// Each round releases 8 goroutines at once, each calling Seeds(3) once:
	// 8 * 3 = 24 slots = one full cycle over 24 single-peer origins. If every
	// call advances the cursor exactly once, the 8 results partition the
	// origins and each appears exactly once. A lost cursor update makes two
	// calls return the same 3 origins, so one origin appears twice and
	// another is missing. A round ends exactly where it started, so every
	// round must be an exact partition.
	const (
		callers = 8
		n       = 3
		rounds  = 25
	)
	if callers*n != len(origins) {
		t.Fatalf("fixture error: %d callers * Seeds(%d) != %d origins", callers, n, len(origins))
	}
	for r := range rounds {
		var (
			wg      sync.WaitGroup
			release = make(chan struct{})
			results = make([][]PeerEntry, callers)
		)
		for c := range callers {
			wg.Go(func() {
				<-release
				results[c] = db.Seeds(n)
			})
		}
		close(release)
		wg.Wait()

		visits := make(map[string]int, len(origins))
		for c, seeds := range results {
			assertNoDuplicateSeeds(t, seeds)
			if len(seeds) != n {
				t.Fatalf("round %d caller %d: Seeds(%d) returned %d entries", r, c, n, len(seeds))
			}
			for _, o := range seedOrigins(seeds) {
				visits[o]++
			}
		}
		for _, o := range origins {
			if visits[o] != 1 {
				t.Fatalf("round %d: origin %s returned %d times across %d concurrent Seeds(%d) calls, want exactly 1 (lost cursor update?)\nresults: %v",
					r, o, visits[o], callers, n, results)
			}
		}
	}
}

func TestPeerDBSeedsConcurrentWithMutations(t *testing.T) {
	t.Parallel()
	db := newSeedTestDB(t)

	base := fortyOrigins()
	baseIDs := make([][]peer.ID, len(base))
	for i, o := range base[:20] {
		baseIDs[i] = addOriginPeers(t, db, o, 2)
	}
	// Pre-generate IDs: mustPeerID must not run off the test goroutine.
	extraIDs := make([]peer.ID, 40)
	for i := range extraIDs {
		extraIDs[i] = mustPeerID(t)
	}

	const readerCount = 4
	var (
		readers, mutators sync.WaitGroup
		stop              = make(chan struct{})
		completedReads    atomic.Int64
	)
	for range readerCount {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				seeds := db.Seeds(7)
				assertNoDuplicateSeeds(t, seeds)
				if len(seeds) > 7 {
					t.Errorf("Seeds(7) returned %d entries", len(seeds))
				}
				_ = db.Len()
				completedReads.Add(1)
			}
		})
	}
	// awaitReadsAfterBatch blocks until a Seeds call has both started and
	// finished after the caller's latest mutation. At most readerCount calls
	// can be in flight when it is called, so readerCount+1 further
	// completions include at least one call that started afterwards. Without
	// this handshake the mutators could finish before any reader ran, and the
	// test would never observe an intermediate origin set.
	awaitReadsAfterBatch := func() {
		target := completedReads.Load() + readerCount + 1
		for completedReads.Load() < target {
			runtime.Gosched()
		}
	}
	mutators.Go(func() { // grows the origin set, 4 upserts per batch
		for i, id := range extraIDs {
			if _, _, err := db.Upsert(id, []string{seedTestAddr()}, base[20+i%20]); err != nil {
				t.Errorf("Upsert: %v", err)
			}
			if i%4 == 3 {
				awaitReadsAfterBatch()
			}
		}
	})
	mutators.Go(func() { // shrinks the origin set and changes in-group order, one origin per batch
		for i := range 10 {
			for _, id := range baseIDs[i] {
				if _, err := db.RecordDialFailure(id); err != nil {
					t.Errorf("RecordDialFailure: %v", err)
				}
				if err := db.Delete(id); err != nil {
					t.Errorf("Delete: %v", err)
				}
			}
			awaitReadsAfterBatch()
		}
	})
	// Seeds callers run for the whole mutation window, then stop.
	mutators.Wait()
	close(stop)
	readers.Wait()

	// After churn settles, ceil(K/n) calls must still cover every group.
	current := make(map[string]struct{})
	for _, id := range extraIDs {
		if rec, ok := db.Get(id); ok {
			current[rec.Origin] = struct{}{}
		}
	}
	for i := 10; i < 20; i++ {
		current[base[i]] = struct{}{}
	}
	const n = 7
	seen := make(map[string]struct{})
	for range (len(current) + n - 1) / n {
		for _, o := range seedOrigins(db.Seeds(n)) {
			seen[o] = struct{}{}
		}
	}
	for o := range current {
		if _, ok := seen[o]; !ok {
			t.Errorf("origin %s not seeded within one rotation after concurrent churn", o)
		}
	}
}
