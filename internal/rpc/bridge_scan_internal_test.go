package rpc

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
)

// TestLUP194PageWindowMatchesPaginateSlice checks that selecting the list
// positions pageWindow contains picks exactly the elements paginateSlice
// returns, for every page index/size combination around the list edges.
func TestLUP194PageWindowMatchesPaginateSlice(t *testing.T) {
	sizes := []uint32{0, 1, 2, 3, 5, 7, 8, 9, 16, 1024, math.MaxUint32}
	indexes := []uint32{0, 1, 2, 3, 4, 7, 8, 9, 100, math.MaxUint32}
	for n := 0; n <= 17; n++ {
		all := make([]int, n)
		for i := range all {
			all[i] = i
		}
		for _, s := range sizes {
			for _, idx := range indexes {
				want, _ := paginateSlice(all, idx, s)
				w := newPageWindow(idx, s)
				got := []int{}
				for pos, v := range all {
					if w.contains(pos) {
						got = append(got, v)
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("n=%d idx=%d size=%d: window picked %v, paginateSlice %v", n, idx, s, got, want)
				}
				if w.empty() != (s == 0) {
					t.Fatalf("idx=%d size=%d: empty()=%v", idx, s, w.empty())
				}
			}
		}
	}
}

type lup194Item struct {
	key int // duplicates allowed: seq breaks ties, as in the bridge comparators
	seq int
}

func compareLUP194Items(a, b lup194Item) int {
	if c := cmp.Compare(a.key, b.key); c != 0 {
		return c
	}
	return cmp.Compare(a.seq, b.seq)
}

// lup194Selection is one selectSortedPage call over an in-memory stream.
type lup194Selection struct {
	page          []lup194Item
	count, passes int
	peak          int
	err           error
}

// lup194Select runs selectSortedPage over stream with window cap wcap
// (0 = production default). afterPass, when set, runs at the end of every
// scan pass with the 1-based pass number.
func lup194Select(t *testing.T, ctx context.Context, wcap int, stream []lup194Item, pageIndex, pageSize uint32, afterPass func(pass int)) lup194Selection {
	t.Helper()
	prevCap := bridgeListWindowOverride.Swap(int64(wcap))
	defer bridgeListWindowOverride.Store(prevCap)
	var res lup194Selection
	hook := func(passes, peak int) { res.passes, res.peak = passes, peak }
	prevHook := bridgeListSelectHook.Swap(&hook)
	defer bridgeListSelectHook.Store(prevHook)

	scans := 0
	scan := func(yield func(lup194Item)) error {
		scans++
		for _, it := range stream {
			if err := listCtxErr(ctx); err != nil {
				return err
			}
			yield(it)
		}
		if afterPass != nil {
			afterPass(scans)
		}
		return nil
	}
	res.page, res.count, res.err = selectSortedPage(ctx, newPageWindow(pageIndex, pageSize), compareLUP194Items, scan)
	if res.passes != scans {
		t.Fatalf("hook reported %d passes, scan ran %d times", res.passes, scans)
	}
	return res
}

// lup194WantPasses is how many storage passes selectSortedPage must make
// for page pageIndex/pageSize of an n-item stream with window cap wcap.
func lup194WantPasses(n int, wcap uint64, pageIndex, pageSize uint32) int {
	w := newPageWindow(pageIndex, pageSize)
	if w.empty() || w.start >= uint64(n) || w.end <= wcap {
		return 1
	}
	skip := int((w.start + wcap - 1) / wcap) // windows walked before the page
	return max(skip, 1) + 1
}

// TestLUP194SelectSortedPageMatchesSortThenPaginate drives selectSortedPage
// with random streams (heavy key duplication, random stream order) under
// tiny window caps, so deep pages walk many windows, and checks the page
// equals sorting the whole stream and applying paginateSlice, that count is
// the stream length, that the heap never holds more than
// max(window cap, pageSize) items whatever the page index, and the pass
// count.
func TestLUP194SelectSortedPageMatchesSortThenPaginate(t *testing.T) {
	rng := rand.New(rand.NewPCG(194, 57))
	sizes := []uint32{0, 1, 2, 3, 4, 5, 8, 13, 64, 1024}
	caps := []int{1, 2, 3, 4, 5, 7, 16, 0}
	deepWalks := 0
	for iter := 0; iter < 250; iter++ {
		n := rng.IntN(90)
		keySpace := 1 + rng.IntN(12)
		stream := make([]lup194Item, n)
		for i := range stream {
			stream[i] = lup194Item{key: rng.IntN(keySpace), seq: i}
		}
		rng.Shuffle(len(stream), func(i, j int) { stream[i], stream[j] = stream[j], stream[i] })
		sorted := slices.Clone(stream)
		slices.SortFunc(sorted, compareLUP194Items)
		for _, wcap := range caps {
			limit := uint64(wcap)
			if wcap == 0 {
				limit = defaultBridgeListWindowCap
			}
			for _, s := range sizes {
				for _, idx := range []uint32{0, 1, 2, 3, 5, 11, uint32(rng.IntN(40)), 1_000_000, math.MaxUint32} {
					want, _ := paginateSlice(sorted, idx, s)
					got := lup194Select(t, context.Background(), wcap, stream, idx, s, nil)
					if got.err != nil {
						t.Fatalf("iter=%d cap=%d idx=%d size=%d: %v", iter, wcap, idx, s, got.err)
					}
					if got.count != n {
						t.Fatalf("iter=%d cap=%d idx=%d size=%d: count=%d, want %d", iter, wcap, idx, s, got.count, n)
					}
					if got.page == nil || !slices.Equal(got.page, want) {
						t.Fatalf("iter=%d n=%d cap=%d idx=%d size=%d:\n got %v\nwant %v", iter, n, wcap, idx, s, got.page, want)
					}
					if bound := max(limit, uint64(s)); uint64(got.peak) > bound {
						t.Fatalf("iter=%d cap=%d idx=%d size=%d: heap held %d items, bound max(cap, size) = %d", iter, wcap, idx, s, got.peak, bound)
					}
					if s == 0 && got.peak != 0 {
						t.Fatalf("iter=%d cap=%d idx=%d: size-0 page retained %d items", iter, wcap, idx, got.peak)
					}
					if wantP := lup194WantPasses(n, limit, idx, s); got.passes != wantP {
						t.Fatalf("iter=%d n=%d cap=%d idx=%d size=%d: %d passes, want %d", iter, n, wcap, idx, s, got.passes, wantP)
					}
					if got.passes > 2 {
						deepWalks++
					}
				}
			}
		}
	}
	if deepWalks == 0 {
		t.Fatal("no selection walked more than one window before its page; the deep path is untested")
	}
}

// TestLUP194SelectSortedPageRetentionIndependentOfPageIndex pins the
// production window cap: on a stream longer than the cap, a page far past
// the end is answered after one counting pass that keeps at most the cap,
// and a valid page ending past the cap is selected exactly while the heap
// never holds more than the cap. Before the fix the first case retained the
// whole stream.
func TestLUP194SelectSortedPageRetentionIndependentOfPageIndex(t *testing.T) {
	if defaultBridgeListWindowCap < MaxPageSize {
		t.Fatalf("window cap %d is below MaxPageSize %d", defaultBridgeListWindowCap, MaxPageSize)
	}
	const n = defaultBridgeListWindowCap*2 + 1500
	rng := rand.New(rand.NewPCG(57, 194))
	stream := make([]lup194Item, n)
	for i := range stream {
		stream[i] = lup194Item{key: rng.IntN(n / 3), seq: i}
	}
	sorted := slices.Clone(stream)
	slices.SortFunc(sorted, compareLUP194Items)

	// n = 9692: windows of 4096 before the page, then the page itself.
	for _, tc := range []struct {
		idx, size  uint32
		wantPasses int
	}{
		{1_000_000, 1024, 1},      // far past the end: the counting pass only
		{math.MaxUint32, 1024, 1}, // likewise
		{3, 1024, 1},              // ends exactly at the cap: single pass
		{4, 1024, 2},              // starts exactly at the cap: 1 window + page
		{4, 1000, 2},              // straddles the cap: 1 window (4000) + page
		{8, 1024, 3},              // 2 windows + page
		{9, 1000, 4},              // 4096 + 4096 + 808, then the page
		{9, 1024, 4},              // last, partial page: 4096 + 4096 + 1024, then the page
	} {
		want, _ := paginateSlice(sorted, tc.idx, tc.size)
		got := lup194Select(t, context.Background(), 0, stream, tc.idx, tc.size, nil)
		if got.err != nil || got.count != n || !slices.Equal(got.page, want) {
			t.Fatalf("idx=%d size=%d: count=%d err=%v, page diverges from sort-then-paginate (got %d items, want %d)", tc.idx, tc.size, got.count, got.err, len(got.page), len(want))
		}
		if got.peak > defaultBridgeListWindowCap {
			t.Fatalf("idx=%d size=%d: heap held %d items, more than the %d cap", tc.idx, tc.size, got.peak, defaultBridgeListWindowCap)
		}
		if got.passes != tc.wantPasses || lup194WantPasses(n, defaultBridgeListWindowCap, tc.idx, tc.size) != tc.wantPasses {
			t.Fatalf("idx=%d size=%d: %d passes, want %d", tc.idx, tc.size, got.passes, tc.wantPasses)
		}
	}
}

// TestLUP194SelectSortedPageCancelledAfterLastItem cancels the context at
// the very end of each pass in turn — after the pass's last item was
// yielded, where the scan itself polls no more — and checks the selection
// reports the context error instead of sorting and returning a page, for
// the single-pass, past-the-end and multi-pass paths.
func TestLUP194SelectSortedPageCancelledAfterLastItem(t *testing.T) {
	stream := make([]lup194Item, 40)
	for i := range stream {
		stream[i] = lup194Item{key: (i * 7) % 13, seq: i}
	}
	for _, tc := range []struct {
		wcap      int
		idx, size uint32
	}{
		{0, 0, 10},   // single pass
		{0, 100, 10}, // past the end
		{0, 0, 0},    // count only
		{3, 5, 4},    // deep: several windows then the page
		{4, 1, 4},    // deep: one window then the page
		{2, 0, 5},    // page wider than the cap
		{5, 1_000_000, 1024},
	} {
		live := lup194Select(t, context.Background(), tc.wcap, stream, tc.idx, tc.size, nil)
		if live.err != nil {
			t.Fatalf("%+v: live: %v", tc, live.err)
		}
		for cancelAt := 1; cancelAt <= live.passes; cancelAt++ {
			ctx, cancel := context.WithCancel(context.Background())
			got := lup194Select(t, ctx, tc.wcap, stream, tc.idx, tc.size, func(pass int) {
				if pass == cancelAt {
					cancel()
				}
			})
			cancel()
			if !errors.Is(got.err, context.Canceled) || got.page != nil || got.count != 0 {
				t.Fatalf("%+v cancelled after pass %d/%d: page=%v count=%d err=%v, want context.Canceled", tc, cancelAt, live.passes, got.page, got.count, got.err)
			}
			if got.passes != cancelAt {
				t.Fatalf("%+v cancelled after pass %d: ran %d passes", tc, cancelAt, got.passes)
			}
		}
	}

	// Already cancelled: an empty stream still reports the context error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := lup194Select(t, ctx, 0, nil, 0, 10, nil); !errors.Is(got.err, context.Canceled) {
		t.Fatalf("empty stream, cancelled ctx: page=%v count=%d err=%v", got.page, got.count, got.err)
	}
}

// TestLUP194SelectSortedPageUnstableScanFails checks that a deep-page walk
// whose later passes stop yielding items fails instead of looping forever.
func TestLUP194SelectSortedPageUnstableScanFails(t *testing.T) {
	restore := bridgeListWindowOverride.Swap(2)
	defer bridgeListWindowOverride.Store(restore)
	calls := 0
	scan := func(yield func(lup194Item)) error {
		calls++
		if calls == 1 {
			for i := 0; i < 20; i++ {
				yield(lup194Item{key: i, seq: i})
			}
		}
		return nil
	}
	page, count, err := selectSortedPage(context.Background(), newPageWindow(3, 4), compareLUP194Items, scan)
	if !errors.Is(err, errBridgeListScanUnstable) || page != nil || count != 0 {
		t.Fatalf("page=%v count=%d err=%v, want errBridgeListScanUnstable", page, count, err)
	}
	if calls > 3 {
		t.Fatalf("walked %d passes over a stream that vanished after the first", calls)
	}
}

func TestLUP65ABIHeaderExtractorsMatchFullUnpack(t *testing.T) {
	// WrapRequest: empty/non-empty signatures, extreme heights, dirty high uint64 padding.
	for _, tc := range []struct {
		name   string
		sig    string
		height uint64
		dirty  bool
	}{
		{"unsigned_zero_height", "", 0, false},
		{"unsigned_max_height", "", math.MaxUint64, false},
		{"signed_normal", "deadbeef", 12345, false},
		{"unsigned_dirty_height_padding", "", 42, true},
	} {
		t.Run("wrap_"+tc.name, func(t *testing.T) {
			raw, err := bridge.ABI().PackVariable("wrapRequest",
				uint32(2), uint32(1), "0x"+strings.Repeat("ab", 20), types.ZnnTokenStandard,
				"0x"+strings.Repeat("11", 20), common.FromUint64(100), common.FromUint64(1), tc.sig, tc.height,
			)
			if err != nil {
				t.Fatalf("pack wrapRequest: %v", err)
			}
			if tc.dirty {
				// Quirk 3: dirty high padding bytes on uint64 are ignored by UnpackVariable.
				raw[8*abiWordSize] = 0xff
			}
			dec, err := bridge.DecodeWrapTokenRequest(types.ZeroHash, raw)
			if err != nil {
				t.Fatalf("DecodeWrapTokenRequest: %v", err)
			}
			h, sigEmpty, ok := extractWrapUnsignedHeader(raw)
			if !ok {
				t.Fatalf("extractWrapUnsignedHeader returned ok=false")
			}
			if h != dec.CreationMomentumHeight || sigEmpty != (dec.Signature == "") {
				t.Fatalf("extracted=(%d, %v), decoded=(%d, %v)", h, sigEmpty, dec.CreationMomentumHeight, dec.Signature == "")
			}
		})
	}

	// UnwrapRequest: normal, extreme heights, dirty high padding on uint64/uint32/address.
	var addr types.Address
	for i := range addr {
		addr[i] = byte(i + 1)
	}
	for _, tc := range []struct {
		name    string
		height  uint64
		tokAddr string
		dirty   bool
	}{
		{"normal", 99, "0x" + strings.Repeat("22", 20), false},
		{"max_height_empty_tok", math.MaxUint64, "", false},
		{"dirty_padding", 777, "0xabcd", true},
	} {
		t.Run("unwrap_"+tc.name, func(t *testing.T) {
			raw, err := bridge.ABI().PackVariable("unwrapRequest",
				tc.height, uint32(2), uint32(7), addr, tc.tokAddr,
				types.ZnnTokenStandard, common.FromUint64(500), "sig", uint8(0), uint8(0),
			)
			if err != nil {
				t.Fatalf("pack unwrapRequest: %v", err)
			}
			if tc.dirty {
				raw[0] = 0xaa               // dirty uint64 padding
				raw[1*abiWordSize] = 0xbb   // dirty uint32 networkClass padding
				raw[2*abiWordSize] = 0xcc   // dirty uint32 chainId padding
				raw[3*abiWordSize+5] = 0xdd // dirty address padding
			}
			dec, err := bridge.DecodeUnwrapTokenRequest(types.ZeroHash, 3, raw)
			if err != nil {
				t.Fatalf("DecodeUnwrapTokenRequest: %v", err)
			}
			h, okH := extractUnwrapHeight(raw)
			if !okH || h != dec.RegistrationMomentumHeight {
				t.Fatalf("extractUnwrapHeight = (%d, %v), want (%d, true)", h, okH, dec.RegistrationMomentumHeight)
			}
			nc, cid, gotAddr, tokBytes, okF := extractUnwrapFilterFields(raw)
			if !okF {
				t.Fatalf("extractUnwrapFilterFields returned ok=false")
			}
			if nc != dec.NetworkClass || cid != dec.ChainId || gotAddr != dec.ToAddress || string(tokBytes) != dec.TokenAddress {
				t.Fatalf("extracted=(%d, %d, %s, %q), decoded=(%d, %d, %s, %q)",
					nc, cid, gotAddr, tokBytes, dec.NetworkClass, dec.ChainId, dec.ToAddress, dec.TokenAddress)
			}
		})
	}

	// Malformed inputs must fail cleanly (ok=false, never panic) for every case.
	commonBad := [][]byte{
		nil,
		{},
		make([]byte, 32),
		make([]byte, wrapRequestHeadBytes-1),
		bytes.Repeat([]byte{0xff}, unwrapRequestHeadBytes),
	}
	for i, bad := range commonBad {
		if _, _, ok := extractWrapUnsignedHeader(bad); ok {
			t.Fatalf("commonBad[%d] unexpectedly accepted by extractWrapUnsignedHeader", i)
		}
		if _, _, _, _, ok := extractUnwrapFilterFields(bad); ok {
			t.Fatalf("commonBad[%d] unexpectedly accepted by extractUnwrapFilterFields", i)
		}
		if len(bad) < unwrapRequestHeadBytes {
			if _, ok := extractUnwrapHeight(bad); ok {
				t.Fatalf("commonBad[%d] (len=%d) unexpectedly accepted by extractUnwrapHeight", i, len(bad))
			}
		}
	}

	// Boundary-exact offset and length-overflow cases for wrapRequest (word 7)
	// and unwrapRequest (word 4), including offsets landing in the last 31 bytes.
	makeOffsetCase := func(totalLen, wordIdx int, off, strLen uint64) []byte {
		buf := make([]byte, totalLen)
		binary.BigEndian.PutUint64(buf[wordIdx*abiWordSize+24:(wordIdx+1)*abiWordSize], off)
		if off+abiWordSize <= uint64(len(buf)) {
			binary.BigEndian.PutUint64(buf[off+24:off+abiWordSize], strLen)
		}
		return buf
	}
	for _, tc := range []struct {
		name string
		buf  []byte
	}{
		{"offset_in_last_31_bytes", makeOffsetCase(wrapRequestHeadBytes+64, 7, uint64(wrapRequestHeadBytes+33), 0)},
		{"offset_at_last_byte", makeOffsetCase(wrapRequestHeadBytes+64, 7, uint64(wrapRequestHeadBytes+63), 0)},
		{"offset_at_len", makeOffsetCase(wrapRequestHeadBytes+64, 7, uint64(wrapRequestHeadBytes+64), 0)},
		{"length_past_end", makeOffsetCase(wrapRequestHeadBytes+64, 7, uint64(wrapRequestHeadBytes), 33)},
		{"length_overflow", makeOffsetCase(wrapRequestHeadBytes+64, 7, uint64(wrapRequestHeadBytes), math.MaxUint64)},
	} {
		if _, _, ok := extractWrapUnsignedHeader(tc.buf); ok {
			t.Fatalf("wrap %s unexpectedly accepted", tc.name)
		}
	}
	for _, tc := range []struct {
		name string
		buf  []byte
	}{
		{"offset_in_last_31_bytes", makeOffsetCase(unwrapRequestHeadBytes+64, 4, uint64(unwrapRequestHeadBytes+33), 0)},
		{"offset_at_last_byte", makeOffsetCase(unwrapRequestHeadBytes+64, 4, uint64(unwrapRequestHeadBytes+63), 0)},
		{"offset_at_len", makeOffsetCase(unwrapRequestHeadBytes+64, 4, uint64(unwrapRequestHeadBytes+64), 0)},
		{"length_past_end", makeOffsetCase(unwrapRequestHeadBytes+64, 4, uint64(unwrapRequestHeadBytes), 33)},
		{"length_overflow", makeOffsetCase(unwrapRequestHeadBytes+64, 4, uint64(unwrapRequestHeadBytes), math.MaxUint64)},
	} {
		if _, _, _, _, ok := extractUnwrapFilterFields(tc.buf); ok {
			t.Fatalf("unwrap %s unexpectedly accepted", tc.name)
		}
	}
}
