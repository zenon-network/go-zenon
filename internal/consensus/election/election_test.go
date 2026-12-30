package election

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/codec/proto"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/gorand"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func makeTestAddress(id uint64) types.Address {
	var a types.Address
	a[0] = 0x00
	binary.BigEndian.PutUint64(a[12:20], id)
	return a
}

func makeTestHash(id uint64) types.Hash {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], id)
	return types.NewHash(buf[:])
}

func makeDelegations(n int) []types.PillarDelegation {
	out := make([]types.PillarDelegation, n)
	for i := 0; i < n; i++ {
		// Deliberately construct unsorted input with equal-weight ties to test SortPDByWeight.
		w := uint64((n - i) * 1_000_000)
		if i%7 == 0 {
			w = 50_000_000 // force tie groups
		}
		out[i] = types.PillarDelegation{
			Name:      fmt.Sprintf("pillar-%03d", i),
			Producing: makeTestAddress(uint64(i + 1)),
			Weight:    common.FromUint64(w),
		}
	}
	return out
}

// -----------------------------------------------------------------------------
// 1. Unboxed Generic LruCache Tests
// -----------------------------------------------------------------------------

func TestLruCacheEvictionRecencyAndConcurrency(t *testing.T) {
	def := NewLruCache[int, string](0)
	if def.Cap() != DefaultLRUCap {
		t.Fatalf("default cap = %d, want %d", def.Cap(), DefaultLRUCap)
	}

	c := NewLruCache[int, string](3)
	c.Put(1, "a")
	c.Put(2, "b")
	c.Put(3, "c")
	if c.Len() != 3 {
		t.Fatalf("Len = %d, want 3", c.Len())
	}

	// Touch 1 so 2 becomes LRU.
	if v, ok := c.Get(1); !ok || v != "a" {
		t.Fatalf("Get(1) = (%q, %v), want (a, true)", v, ok)
	}
	// Peek 2 must NOT change recency.
	if v, ok := c.Peek(2); !ok || v != "b" {
		t.Fatalf("Peek(2) = (%q, %v), want (b, true)", v, ok)
	}
	// Insert 4 -> evicts 2 (LRU).
	c.Put(4, "d")
	if _, ok := c.Get(2); ok {
		t.Fatal("expected key 2 to be evicted as LRU")
	}
	for _, k := range []int{1, 3, 4} {
		if _, ok := c.Peek(k); !ok {
			t.Fatalf("expected key %d to remain cached", k)
		}
	}

	// Update existing key 3 -> moves to MRU; inserting 5 evicts 1.
	c.Put(3, "c2")
	if v, ok := c.Peek(3); !ok || v != "c2" {
		t.Fatalf("updated key 3 = (%q, %v), want (c2, true)", v, ok)
	}
	c.Put(4, "d2")
	c.Put(5, "e")
	if _, ok := c.Peek(1); ok {
		t.Fatal("expected key 1 to be evicted")
	}

	// Delete + Clear.
	if !c.Delete(3) || c.Delete(3) {
		t.Fatal("Delete(3) return values incorrect")
	}
	if c.Len() != 2 {
		t.Fatalf("Len after Delete = %d, want 2", c.Len())
	}
	c.Clear()
	if c.Len() != 0 {
		t.Fatalf("Len after Clear = %d, want 0", c.Len())
	}

	// Cap=1 single-slot eviction edge case.
	one := NewLruCache[int, string](1)
	one.Put(10, "x")
	one.Put(20, "y")
	if one.Len() != 1 {
		t.Fatalf("cap=1 Len = %d, want 1", one.Len())
	}
	if _, ok := one.Get(10); ok {
		t.Fatal("cap=1 failed to evict old key 10")
	}
	if v, ok := one.Get(20); !ok || v != "y" {
		t.Fatalf("cap=1 Get(20) = (%q, %v), want (y, true)", v, ok)
	}

	// Concurrent -race stress test.
	rc := NewLruCache[int, int](64)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				k := (id*31 + i) % 128
				rc.Put(k, i)
				_, _ = rc.Get(k)
				if i%17 == 0 {
					rc.Delete(k)
				}
			}
		}(g)
	}
	wg.Wait()
	if rc.Len() > 64 {
		t.Fatalf("concurrent cache exceeded cap: Len=%d", rc.Len())
	}
}

// -----------------------------------------------------------------------------
// 2. Ticker, ProofTime & Epoch Schedule Tests
// -----------------------------------------------------------------------------

func TestTickerGenProofTimeAndSchedule(t *testing.T) {
	const T0 uint64 = 1_637_755_200
	tk := NewTicker(T0)

	// GenProofTime: tick 0 and tick 1 MUST both return T0 + 1; tick >= 2 returns T0 + (tick-1)*300.
	cases := []struct {
		tick uint64
		want uint64
	}{
		{0, T0 + 1},
		{1, T0 + 1},
		{2, T0 + 300},
		{3, T0 + 600},
		{10, T0 + 2700},
		{288, T0 + 287*300},
	}
	for _, tc := range cases {
		if got := tk.GenProofTime(tc.tick); got != tc.want {
			t.Fatalf("GenProofTime(%d) = %d, want %d", tc.tick, got, tc.want)
		}
	}

	// Before genesis returns ErrElectionBeforeGenesis.
	if _, err := tk.ToTick(T0 - 1); !errors.Is(err, ErrElectionBeforeGenesis) {
		t.Fatalf("ToTick(T0-1) err = %v, want ErrElectionBeforeGenesis", err)
	}
	if _, err := tk.ToEpoch(T0 - 1); !errors.Is(err, ErrElectionBeforeGenesis) {
		t.Fatalf("ToEpoch(T0-1) err = %v, want ErrElectionBeforeGenesis", err)
	}

	// Exact boundary ticks & slots.
	for _, tc := range []struct {
		ts   uint64
		tick uint64
	}{
		{T0, 0},
		{T0 + 299, 0},
		{T0 + 300, 1},
		{T0 + 599, 1},
		{T0 + 600, 2},
		{T0 + 86_400, 288},
	} {
		got, err := tk.ToTick(tc.ts)
		if err != nil || got != tc.tick {
			t.Fatalf("ToTick(%d) = (%d, %v), want (%d, nil)", tc.ts, got, err, tc.tick)
		}
	}

	if tk.TickStart(5) != T0+1500 || tk.TickEnd(5) != T0+1800 {
		t.Fatalf("TickStart/End(5) = (%d, %d)", tk.TickStart(5), tk.TickEnd(5))
	}
	s0, e0 := tk.SlotBounds(5, 0)
	s29, e29 := tk.SlotBounds(5, 29)
	if s0 != T0+1500 || e0 != T0+1510 || s29 != T0+1790 || e29 != T0+1800 {
		t.Fatalf("SlotBounds mismatch: slot0=(%d,%d) slot29=(%d,%d)", s0, e0, s29, e29)
	}
	if sNeg, eNeg := tk.SlotBounds(5, -1); sNeg != 0 || eNeg != 0 {
		t.Fatalf("negative slot bounds = (%d,%d), want (0,0)", sNeg, eNeg)
	}

	// EpochToTicks: exact 288 ticks/epoch.
	st0, en0 := tk.EpochToTicks(0)
	st1, en1 := tk.EpochToTicks(1)
	if st0 != 0 || en0 != 288 || st1 != 288 || en1 != 576 {
		t.Fatalf("EpochToTicks mismatch: e0=[%d,%d) e1=[%d,%d)", st0, en0, st1, en1)
	}
	if tk.TickStart(st1) != T0+DefaultEpochDurationSec {
		t.Fatal("Epoch 1 start tick does not align with EpochDuration")
	}

	// NewTickerFromParams aligns cleanly with AlphanetParams.
	fromParams := NewTickerFromParams(nil)
	if fromParams.TickDuration != 300 || fromParams.BlockTime != 10 || fromParams.NodeCount != 30 || fromParams.RandCount != 15 || fromParams.TicksPerEpoch() != 288 {
		t.Fatalf("NewTickerFromParams(nil) unexpected: %+v", fromParams)
	}
}

func TestTickerEpochBoundariesAndOverflow(t *testing.T) {
	const T0 uint64 = 1_637_755_200
	tk := NewTicker(T0)

	// ToEpochClamped agrees with ToEpoch for all ts >= T0, including ts >= 2^63 and MaxUint64.
	if got := tk.ToEpochClamped(0); got != 0 {
		t.Fatalf("ToEpochClamped(0) = %d, want 0", got)
	}
	if got := tk.ToEpochClamped(T0 - 1); got != 0 {
		t.Fatalf("ToEpochClamped(T0-1) = %d, want 0", got)
	}
	for _, ts := range []uint64{T0, T0 + 86_399, T0 + 86_400, 1 << 63, math.MaxUint64} {
		want, err := tk.ToEpoch(ts)
		if err != nil {
			t.Fatalf("ToEpoch(%d) err = %v", ts, err)
		}
		if got := tk.ToEpochClamped(ts); got != want {
			t.Fatalf("ToEpochClamped(%d) = %d, want %d", ts, got, want)
		}
	}

	// Zero-duration fallback in ToEpochClamped and EpochBounds uses DefaultEpochDurationSec.
	zeroDur := Ticker{GenesisTs: T0}
	if got := zeroDur.ToEpochClamped(T0 + DefaultEpochDurationSec); got != 1 {
		t.Fatalf("zeroDur.ToEpochClamped = %d, want 1", got)
	}
	if s, e := zeroDur.EpochBounds(0); s != T0 || e != T0+DefaultEpochDurationSec {
		t.Fatalf("zeroDur.EpochBounds(0) = [%d, %d), want [%d, %d)", s, e, T0, T0+DefaultEpochDurationSec)
	}

	// Extreme epoch saturation: never wraps negative or back to small numbers.
	hugeEpoch := uint64(math.MaxUint64)/DefaultEpochDurationSec + 10
	for _, ep := range []uint64{hugeEpoch, math.MaxInt64, math.MaxUint64} {
		s, e := tk.EpochBounds(ep)
		if s != math.MaxUint64 || e != math.MaxUint64 {
			t.Fatalf("EpochBounds(%d) = (%d, %d), want (MaxUint64, MaxUint64)", ep, s, e)
		}
		si, ei := tk.EpochBoundsInt64(ep)
		if si != math.MaxInt64 || ei != math.MaxInt64 {
			t.Fatalf("EpochBoundsInt64(%d) = (%d, %d), want (MaxInt64, MaxInt64)", ep, si, ei)
		}
		if tk.IsEpochDue(ep, 3_600, math.MaxUint64) {
			t.Fatalf("IsEpochDue(%d, 3600, MaxUint64) = true, want false on overflow", ep)
		}
	}

	// IsEpochDue exact cutoff boundary and grace-addition overflow.
	cutoff0 := T0 + DefaultEpochDurationSec + 3_600
	if tk.IsEpochDue(0, 3_600, cutoff0-1) {
		t.Fatalf("IsEpochDue(0, 3600, cutoff0-1) = true, want false")
	}
	if !tk.IsEpochDue(0, 3_600, cutoff0) {
		t.Fatalf("IsEpochDue(0, 3600, cutoff0) = false, want true")
	}
	// Overflow specifically on end + graceSec (where T0 + (epoch+1)*D fits in uint64).
	nearEnd := Ticker{GenesisTs: math.MaxUint64 - DefaultEpochDurationSec - 10, EpochDuration: DefaultEpochDurationSec}
	if nearEnd.IsEpochDue(0, 11, math.MaxUint64) {
		t.Fatalf("IsEpochDue with end+grace overflow = true, want false")
	}
	if !nearEnd.IsEpochDue(0, 10, math.MaxUint64) {
		t.Fatalf("IsEpochDue with exact MaxUint64 cutoff = false, want true")
	}
}

// -----------------------------------------------------------------------------
// 3. SortPDByWeight Strict Total Order Tests
// -----------------------------------------------------------------------------

func TestSortPDByWeightStrictTotalOrder(t *testing.T) {
	items := []types.PillarDelegation{
		{Name: "charlie", Producing: makeTestAddress(1), Weight: common.FromUint64(100)},
		{Name: "alpha", Producing: makeTestAddress(2), Weight: common.FromUint64(100)},
		{Name: "bravo", Producing: makeTestAddress(3), Weight: common.FromUint64(250)},
		{Name: "delta", Producing: makeTestAddress(4), Weight: common.FromUint64(100)},
		{Name: "echo", Producing: makeTestAddress(5), Weight: common.FromUint64(0)},
		{Name: "Alpha", Producing: makeTestAddress(6), Weight: common.FromUint64(100)}, // uppercase < lowercase in byte order
	}
	SortPDByWeight(items)

	wantOrder := []string{"bravo", "Alpha", "alpha", "charlie", "delta", "echo"}
	for i, wantName := range wantOrder {
		if items[i].Name != wantName {
			t.Fatalf("index %d: got %q (weight=%s), want %q", i, items[i].Name, items[i].Weight.String(), wantName)
		}
	}

	// Verify strict total order axioms (irreflexive, asymmetric, transitive) over all triples.
	for i := range items {
		if types.ComparePDByWeight(items[i], items[i]) != 0 {
			t.Fatalf("ComparePDByWeight not reflexive for %q", items[i].Name)
		}
		for j := i + 1; j < len(items); j++ {
			if types.ComparePDByWeight(items[i], items[j]) >= 0 {
				t.Fatalf("expected items[%d] < items[%d]", i, j)
			}
			if types.ComparePDByWeight(items[j], items[i]) <= 0 {
				t.Fatalf("asymmetry violated for (%d, %d)", i, j)
			}
		}
	}
}

// -----------------------------------------------------------------------------
// 4. SelectProducers Exhaustive Coverage (P=0, 1, 5, 29, 30, 31, 90)
// -----------------------------------------------------------------------------

func TestSelectProducersEmptyAndInvalidParams(t *testing.T) {
	if _, _, err := SelectProducers(nil, 1, 30, 15); !errors.Is(err, ErrNoActivePillars) {
		t.Fatalf("P=0 err = %v, want ErrNoActivePillars", err)
	}
	ds := makeDelegations(5)
	if _, _, err := SelectProducers(ds, 1, 0, 0); !errors.Is(err, ErrInvalidElectionParams) {
		t.Fatalf("nodeCount=0 err = %v, want ErrInvalidElectionParams", err)
	}
	if _, _, err := SelectProducers(ds, 1, 30, 31); !errors.Is(err, ErrInvalidElectionParams) {
		t.Fatalf("randCount>nodeCount err = %v, want ErrInvalidElectionParams", err)
	}
	if _, _, err := SelectProducers(ds, 1, 30, -1); !errors.Is(err, ErrInvalidElectionParams) {
		t.Fatalf("randCount<0 err = %v, want ErrInvalidElectionParams", err)
	}
}

func TestSelectProducersDoesNotMutateInput(t *testing.T) {
	orig := []types.PillarDelegation{
		{Name: "z", Producing: makeTestAddress(1), Weight: common.FromUint64(10)},
		{Name: "a", Producing: makeTestAddress(2), Weight: common.FromUint64(50)},
		{Name: "m", Producing: makeTestAddress(3), Weight: common.FromUint64(30)},
	}
	snapshot := slices.Clone(orig)
	prods, sorted, err := SelectProducers(orig, 42, 30, 15)
	if err != nil {
		t.Fatalf("SelectProducers failed: %v", err)
	}
	if len(prods) != 30 {
		t.Fatalf("len(prods) = %d, want 30", len(prods))
	}
	if !slices.Equal(orig, snapshot) {
		t.Fatal("SelectProducers mutated caller's delegations slice")
	}
	if sorted[0].Name != "a" || sorted[1].Name != "m" || sorted[2].Name != "z" {
		t.Fatalf("sorted delegations out of order: %+v", sorted)
	}
}

func TestSelectProducersAllRegimesAndUnsortedGroupBTail(t *testing.T) {
	const height uint64 = 123_456
	const seed int64 = int64(height)

	for _, pCount := range []int{1, 5, 29, 30, 31, 90} {
		input := makeDelegations(pCount)
		prods, sorted, err := SelectProducers(input, height, 30, 15)
		if err != nil {
			t.Fatalf("P=%d: SelectProducers failed: %v", pCount, err)
		}
		if len(prods) != 30 {
			t.Fatalf("P=%d: len(prods) = %d, want 30", pCount, len(prods))
		}
		if len(sorted) != pCount {
			t.Fatalf("P=%d: len(sorted) = %d, want %d", pCount, len(sorted), pCount)
		}

		// Independent step-by-step verification against spec/04 §2.4.
		if pCount < 30 {
			// Verify fresh GoRand(seed) per outer iteration repeats the exact Perm(P).
			permP := gorand.NewGoRand(seed).Perm(pCount)
			expectedPool := make([]types.PillarDelegation, 0, 30)
			for len(expectedPool) < 30 {
				for _, idx := range permP {
					expectedPool = append(expectedPool, sorted[idx])
				}
			}
			expectedPool = expectedPool[:30]
			shuf := gorand.NewGoRand(seed).Perm(30)
			for k := 0; k < 30; k++ {
				if prods[k] != expectedPool[shuf[k]].Producing {
					t.Fatalf("P=%d slot %d mismatch: got %s, want %s", pCount, k, prods[k], expectedPool[shuf[k]].Producing)
				}
			}
			continue
		}

		// P >= 30: verify exact partition + unselected top-15 appended to tail of groupB WITHOUT re-sorting!
		groupA := slices.Clone(sorted[:30])
		groupB := slices.Clone(sorted[30:])
		topIdx := gorand.NewGoRand(seed).Perm(30)

		expectedPool := make([]types.PillarDelegation, 0, 30)
		for i := 0; i < 15; i++ {
			expectedPool = append(expectedPool, groupA[topIdx[i]])
		}
		for i := 15; i < 30; i++ {
			groupB = append(groupB, groupA[topIdx[i]])
		}
		randIdx := gorand.NewGoRand(seed + 1).Perm(len(groupB))
		for i := 0; i < 15; i++ {
			expectedPool = append(expectedPool, groupB[randIdx[i]])
		}
		shuf := gorand.NewGoRand(seed).Perm(30)
		for k := 0; k < 30; k++ {
			if prods[k] != expectedPool[shuf[k]].Producing {
				t.Fatalf("P=%d slot %d mismatch: got %s, want %s", pCount, k, prods[k], expectedPool[shuf[k]].Producing)
			}
		}

		// When P >= 30, every elected producer in the 30 slots must be distinct.
		seen := make(map[types.Address]bool, 30)
		for _, addr := range prods {
			if seen[addr] {
				t.Fatalf("P=%d: duplicate producer %s selected", pCount, addr)
			}
			seen[addr] = true
		}

		// Specifically confirm for P=90 that re-sorting groupB after append WOULD yield
		// a different schedule, proving the test discriminates `groupB-resorted-after-append`!
		if pCount == 90 {
			buggyGroupB := slices.Clone(groupB)
			SortPDByWeight(buggyGroupB)
			buggyPool := make([]types.PillarDelegation, 0, 30)
			for i := 0; i < 15; i++ {
				buggyPool = append(buggyPool, groupA[topIdx[i]])
			}
			for i := 0; i < 15; i++ {
				buggyPool = append(buggyPool, buggyGroupB[randIdx[i]])
			}
			buggyProds := make([]types.Address, 30)
			for k := 0; k < 30; k++ {
				buggyProds[k] = buggyPool[shuf[k]].Producing
			}
			if slices.Equal(prods, buggyProds) {
				t.Fatal("P=90 test did not distinguish unsorted tail append from re-sorted groupB")
			}
		}
	}
}

// -----------------------------------------------------------------------------
// 5. ElectionDataProto / PillarDelegationProto Codec & ElectionStore Tests
// -----------------------------------------------------------------------------

func TestElectionDataProtoRoundTripAndMinimalWeight(t *testing.T) {
	ed := &ElectionData{
		Producers: []types.Address{
			types.ZeroAddress,
			makeTestAddress(1),
			makeTestAddress(2),
		},
		Delegations: []types.PillarDelegation{
			{Name: "zero-weight", Producing: types.ZeroAddress, Weight: common.Uint256{}},
			{Name: "big-pillar", Producing: makeTestAddress(99), Weight: common.FromUint64(0x0102030405060708)},
			{Name: "", Producing: makeTestAddress(7), Weight: common.FromUint64(1)},
		},
	}

	// Verify zero-weight omits tag 3 on the wire (ToMinimalBytes() == empty).
	zeroRaw := EncodePillarDelegationProto(ed.Delegations[0])
	pos := 0
	for pos < len(zeroRaw) {
		num, typ, tn, err := proto.ConsumeTag(zeroRaw[pos:])
		if err != nil {
			t.Fatalf("ConsumeTag: %v", err)
		}
		pos += tn
		if num == 3 {
			t.Fatal("zero-weight PillarDelegationProto unexpectedly encoded tag 3")
		}
		skip, err := proto.SkipField(zeroRaw[pos:], num, typ)
		if err != nil {
			t.Fatalf("SkipField: %v", err)
		}
		pos += skip
	}

	// Verify non-zero weight uses minimal big-endian bytes (no leading zeros).
	oneRaw := EncodePillarDelegationProto(ed.Delegations[2])
	// tag 1 (1B) + len 20 (1B) + 20B addr + tag 3 (1B) + len 1 (1B) + 0x01 (1B) = 25B
	if len(oneRaw) != 25 || oneRaw[len(oneRaw)-1] != 0x01 || oneRaw[len(oneRaw)-2] != 0x01 {
		t.Fatalf("minimal weight encoding unexpected: len=%d hex=%x", len(oneRaw), oneRaw)
	}

	encoded := EncodeElectionDataProto(ed)
	decoded, err := DecodeElectionDataProto(encoded)
	if err != nil {
		t.Fatalf("DecodeElectionDataProto: %v", err)
	}
	if !slices.Equal(decoded.Producers, ed.Producers) {
		t.Fatalf("producers mismatch: got %v, want %v", decoded.Producers, ed.Producers)
	}
	if !slices.Equal(decoded.Delegations, ed.Delegations) {
		t.Fatalf("delegations mismatch: got %+v, want %+v", decoded.Delegations, ed.Delegations)
	}

	// Unknown tags are skipped cleanly for forward compatibility.
	withUnknown := append(slices.Clone(encoded), proto.AppendTagVarint(nil, 99, 12345)...)
	decUnknown, err := DecodeElectionDataProto(withUnknown)
	if err != nil || !slices.Equal(decUnknown.Producers, ed.Producers) || !slices.Equal(decUnknown.Delegations, ed.Delegations) {
		t.Fatalf("unknown tag skip failed: err=%v", err)
	}

	// Reject malformed producer length, malformed producingAddress, missing producingAddress, and >32B weight.
	badProducer := proto.AppendTagBytes(nil, 1, []byte{1, 2, 3})
	if _, err := DecodeElectionDataProto(badProducer); !errors.Is(err, ErrCorruptElectionData) {
		t.Fatalf("bad producer len err = %v, want ErrCorruptElectionData", err)
	}
	missingAddr := proto.AppendTagString(nil, 2, "orphan")
	if _, err := DecodePillarDelegationProto(missingAddr); !errors.Is(err, ErrCorruptElectionData) {
		t.Fatalf("missing producingAddress err = %v, want ErrCorruptElectionData", err)
	}
	var over33 [33]byte
	over33[0] = 1
	badWeight := proto.AppendTagBytes(nil, 1, types.ZeroAddress[:])
	badWeight = proto.AppendTagBytes(badWeight, 3, over33[:])
	if _, err := DecodePillarDelegationProto(badWeight); !errors.Is(err, ErrCorruptElectionData) {
		t.Fatalf("33B weight err = %v, want ErrCorruptElectionData", err)
	}
}

func TestElectionStorePersistenceLRUAndPrefix0x0a(t *testing.T) {
	if _, err := NewElectionStore(nil, 0); !errors.Is(err, ErrNilStorage) {
		t.Fatalf("NewElectionStore(nil) err = %v, want ErrNilStorage", err)
	}

	memDB := storage.NewMemEngine()
	defer memDB.Close()

	store, err := NewElectionStore(memDB, 4)
	if err != nil {
		t.Fatalf("NewElectionStore: %v", err)
	}

	ds := makeDelegations(35)
	prods, sorted, err := SelectProducers(ds, 100, 30, 15)
	if err != nil {
		t.Fatalf("SelectProducers: %v", err)
	}
	ed := &ElectionData{Producers: prods, Delegations: sorted}
	proofHash := makeTestHash(100)

	if err := store.Put(proofHash, nil); !errors.Is(err, ErrNilElectionData) {
		t.Fatalf("Put(nil) err = %v, want ErrNilElectionData", err)
	}
	if err := store.Put(proofHash, ed); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Verify exact physical key [0x0a] || proofHash[32] in KVEngine.
	key := ElectionKey(proofHash)
	if key[0] != 0x0a || len(key) != 33 || !bytes.Equal(key[1:], proofHash[:]) {
		t.Fatalf("ElectionKey malformed: %x", key)
	}
	rawDB, closer, err := memDB.Get(key[:])
	if err != nil {
		t.Fatalf("direct KVEngine.Get([0x0a]||hash): %v", err)
	}
	_ = closer.Close()
	if len(rawDB) == 0 {
		t.Fatal("expected non-empty persisted ElectionDataProto in KVEngine")
	}

	// Verify LRU hit returns defensive clone (caller mutation does not poison cache).
	got1, ok, err := store.Get(proofHash)
	if err != nil || !ok {
		t.Fatalf("Get hit = (%v, %v)", ok, err)
	}
	got1.Producers[0] = types.ZeroAddress
	got2, ok, err := store.Get(proofHash)
	if err != nil || !ok {
		t.Fatalf("Get hit #2 = (%v, %v)", ok, err)
	}
	if !slices.Equal(got2.Producers, prods) {
		t.Fatal("mutating returned ElectionData poisoned LRU cache")
	}

	// Clear RAM cache and verify transparent DB reload + LRU repopulation.
	store.ClearCache()
	if store.CacheLen() != 0 {
		t.Fatalf("CacheLen after ClearCache = %d, want 0", store.CacheLen())
	}
	got3, ok, err := store.Get(proofHash)
	if err != nil || !ok {
		t.Fatalf("Get after ClearCache = (%v, %v)", ok, err)
	}
	if !slices.Equal(got3.Producers, prods) || !slices.Equal(got3.Delegations, sorted) {
		t.Fatal("reloaded ElectionData from DB mismatched original")
	}
	if store.CacheLen() != 1 {
		t.Fatalf("CacheLen after DB reload = %d, want 1", store.CacheLen())
	}

	// Delete removes from both DB and LRU.
	if err := store.Delete(proofHash); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok, err := store.Get(proofHash); err != nil || ok {
		t.Fatalf("Get after Delete = (%v, %v), want (false, nil)", ok, err)
	}

	// Concurrent -race stress across Put, Get, Delete, ClearCache.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				h := makeTestHash(uint64((id*7 + i) % 8))
				switch i % 4 {
				case 0:
					_ = store.Put(h, ed)
				case 1, 2:
					_, _, _ = store.Get(h)
				case 3:
					if i%12 == 3 {
						store.ClearCache()
					} else {
						_ = store.Delete(h)
					}
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkLruCacheSteadyState(b *testing.B) {
	c := NewLruCache[uint64, uint64](DefaultLRUCap)
	for i := uint64(0); i < DefaultLRUCap; i++ {
		c.Put(i, i*3)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		k := uint64(i % (DefaultLRUCap + 64))
		if _, ok := c.Get(k); !ok {
			c.Put(k, k*3)
		}
	}
}

// -----------------------------------------------------------------------------
// 6. VerifySlotProducer Strict On-Grid Timestamp Tests
// -----------------------------------------------------------------------------

func TestVerifySlotProducerOnGridVsOffGrid(t *testing.T) {
	const T0 uint64 = 1_637_755_200
	tk := NewTicker(T0)

	ds := makeDelegations(40)
	prods, sorted, err := SelectProducers(ds, 500, 30, 15)
	if err != nil {
		t.Fatalf("SelectProducers: %v", err)
	}
	ed := &ElectionData{Producers: prods, Delegations: sorted}

	const tick uint64 = 7
	// Every exact slot start with its elected producer MUST succeed.
	for k := 0; k < 30; k++ {
		slotTs := tk.SlotStart(tick, k)
		if !VerifySlotProducer(ed, tk, tick, slotTs, prods[k]) {
			t.Fatalf("slot %d (ts=%d) valid producer rejected", k, slotTs)
		}
		// Wrong producer at valid timestamp MUST fail.
		wrongProd := prods[(k+1)%30]
		if VerifySlotProducer(ed, tk, tick, slotTs, wrongProd) {
			t.Fatalf("slot %d accepted wrong producer", k)
		}
		// Every off-grid offset +1..+9 MUST fail!
		for off := uint64(1); off < tk.BlockTime; off++ {
			if VerifySlotProducer(ed, tk, tick, slotTs+off, prods[k]) {
				t.Fatalf("slot %d accepted off-grid timestamp +%ds", k, off)
			}
		}
	}

	// Timestamps outside [TickStart, TickEnd) MUST fail even if on 10s grid.
	if VerifySlotProducer(ed, tk, tick, tk.TickStart(tick)-10, prods[0]) {
		t.Fatal("accepted timestamp before TickStart")
	}
	if VerifySlotProducer(ed, tk, tick, tk.TickEnd(tick), prods[0]) {
		t.Fatal("accepted timestamp at exclusive TickEnd")
	}
	if VerifySlotProducer(nil, tk, tick, tk.SlotStart(tick, 0), prods[0]) {
		t.Fatal("accepted nil ElectionData")
	}
}

func TestTickerUint64OverflowSaturation(t *testing.T) {
	const T0 uint64 = 1_637_755_200
	tk := NewTicker(T0)

	// Multiplication overflow in TickStart / TickEnd / GenProofTime saturates to MaxUint64.
	hugeTick := math.MaxUint64/tk.TickDuration + 5
	if got := tk.TickStart(hugeTick); got != math.MaxUint64 {
		t.Fatalf("TickStart(overflow) = %d, want MaxUint64", got)
	}
	if got := tk.TickEnd(hugeTick); got != math.MaxUint64 {
		t.Fatalf("TickEnd(overflow) = %d, want MaxUint64", got)
	}
	if got := tk.TickEnd(math.MaxUint64); got != math.MaxUint64 {
		t.Fatalf("TickEnd(MaxUint64) = %d, want MaxUint64 (must not wrap tick+1 to 0)", got)
	}
	if got := tk.GenProofTime(math.MaxUint64); got != math.MaxUint64 {
		t.Fatalf("GenProofTime(MaxUint64) = %d, want MaxUint64", got)
	}
	if s, e := tk.SlotBounds(math.MaxUint64, 10); s != math.MaxUint64 || e != math.MaxUint64 {
		t.Fatalf("SlotBounds(MaxUint64) = (%d, %d), want (MaxUint64, MaxUint64)", s, e)
	}

	// Addition overflow near MaxUint64 with GenesisTs.
	nearMaxTk := NewTicker(math.MaxUint64 - 100)
	if got := nearMaxTk.TickStart(1); got != math.MaxUint64 {
		t.Fatalf("nearMax TickStart(1) = %d, want MaxUint64", got)
	}
	maxGenTk := NewTicker(math.MaxUint64)
	if got := maxGenTk.GenProofTime(0); got != math.MaxUint64 {
		t.Fatalf("maxGen GenProofTime(0) = %d, want MaxUint64", got)
	}

	// EpochToTicks overflow saturates at MaxUint64 without wrapping epoch+1 or epoch*tpe.
	hugeEpoch := math.MaxUint64/tk.TicksPerEpoch() + 2
	st, en := tk.EpochToTicks(hugeEpoch)
	if st != math.MaxUint64 || en != math.MaxUint64 {
		t.Fatalf("EpochToTicks(hugeEpoch) = (%d, %d), want (MaxUint64, MaxUint64)", st, en)
	}
	stMax, enMax := tk.EpochToTicks(math.MaxUint64)
	if stMax != math.MaxUint64 || enMax != math.MaxUint64 {
		t.Fatalf("EpochToTicks(MaxUint64) = (%d, %d), want (MaxUint64, MaxUint64)", stMax, enMax)
	}
}
