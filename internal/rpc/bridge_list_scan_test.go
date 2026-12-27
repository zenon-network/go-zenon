package rpc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
)

// -----------------------------------------------------------------------------
// LUP-194 (#57): bounded, cancellable embedded.bridge list scans.
// -----------------------------------------------------------------------------

// Wrap toAddress values. lup194AddrSub is a strict substring of lup194AddrA,
// and lup194AddrAUpper differs from lup194AddrA only in case, so the raw-value
// prefilter passes entries the exact (case-sensitive) match must reject.
var (
	lup194AddrA      = "0x" + strings.Repeat("ab", 20)
	lup194AddrAUpper = "0x" + strings.Repeat("AB", 20)
	lup194AddrB      = "0x" + strings.Repeat("cd", 20)
	lup194AddrSub    = "0xabab"
	lup194AddrAbsent = "0x" + strings.Repeat("ef", 20)
)

type lup194WrapFixture struct {
	id                     types.Hash
	networkClass, chainID  uint32
	toAddress              string
	tokenAddress           string
	signature              string
	creationMomentumHeight uint64
}

type lup194UnwrapFixture struct {
	txHash         types.Hash
	logIndex       uint32
	toAddress      types.Address
	value          []byte
	decodable      bool
	extraKeySuffix []byte
}

type lup194Fixture struct {
	patch       *storage.Patch
	wraps       []lup194WrapFixture
	unwraps     []lup194UnwrapFixture
	unwrapAddrs []types.Address
	// tieTxHash is shared by two unwraps that also share their registration
	// height, so only the ascending logIndex tie-break orders them.
	tieTxHash types.Hash
}

func buildLUP194Fixture(t *testing.T) *lup194Fixture {
	t.Helper()
	f := &lup194Fixture{patch: storage.NewPatch()}
	put := func(subkey, value []byte) {
		f.patch.Put(contractStorageKey(types.BridgeContract, subkey), value)
	}

	// Two networks for getAllNetworks: (2, 1) has the active ZNN pair; (2, 3) has none.
	activePairRaw, err := bridge.ABI().PackVariable("tokenPair",
		types.ZnnTokenStandard, "0x"+strings.Repeat("22", 20),
		true, true, true, common.FromUint64(1), uint32(0), uint32(10), "{}",
	)
	if err != nil {
		t.Fatalf("pack tokenPair: %v", err)
	}
	for _, nc := range [][2]uint32{{2, 1}, {2, 3}} {
		var pairs [][]byte
		if nc[0] == 2 && nc[1] == 1 {
			pairs = [][]byte{activePairRaw}
		}
		raw, err := bridge.ABI().PackVariable("networkInfo", nc[0], nc[1], fmt.Sprintf("net-%d-%d", nc[0], nc[1]), "0xbridge", "{}", pairs)
		if err != nil {
			t.Fatalf("pack networkInfo: %v", err)
		}
		k := bridge.NetworkInfoKey(nc[0], nc[1])
		put(k[:], raw)
	}

	// 43 wrap requests: height ties (several requests per height, so the
	// unsigned id tie-break matters), heights whose MaxInt64-h decimal key
	// does not sort in height order (0, 1<<62, MaxUint64), mixed toAddress /
	// network / signature values, and non-toAddress fields containing other
	// requests' toAddress bytes.
	toAddrs := []string{lup194AddrA, lup194AddrAUpper, lup194AddrB, lup194AddrSub, lup194AddrA, "", lup194AddrB}
	nets := [][2]uint32{{2, 1}, {2, 3}, {1, 1}}
	extremeHeights := []uint64{0, 1 << 62, math.MaxUint64}
	for i := 0; i < 43; i++ {
		w := lup194WrapFixture{
			id:                     types.NewHash([]byte("lup194-wrap"), []byte{byte(i)}),
			networkClass:           nets[i%3][0],
			chainID:                nets[i%3][1],
			toAddress:              toAddrs[i%len(toAddrs)],
			tokenAddress:           "0x" + strings.Repeat("11", 20),
			creationMomentumHeight: uint64(3 + (i*7)%11),
		}
		if i < len(extremeHeights) {
			w.creationMomentumHeight = extremeHeights[i]
		}
		switch {
		case i%9 == 4:
			w.tokenAddress = lup194AddrB // candidate false positive for B
		case i%9 == 7:
			w.tokenAddress = lup194AddrA // candidate false positive for A
		}
		switch {
		case i%4 == 0:
			w.signature = fmt.Sprintf("sig-%d", i)
		case i%10 == 5:
			w.signature = lup194AddrB // signed, and contains B
		}
		raw, err := bridge.ABI().PackVariable("wrapRequest",
			w.networkClass, w.chainID, w.toAddress, types.ZnnTokenStandard, w.tokenAddress,
			common.FromUint64(uint64(1000+i)), common.FromUint64(uint64(i)), w.signature, w.creationMomentumHeight,
		)
		if err != nil {
			t.Fatalf("pack wrapRequest %d: %v", i, err)
		}
		put(bridge.WrapRequestKey(w.creationMomentumHeight, w.id), raw)
		f.wraps = append(f.wraps, w)
	}
	// A key under [0x01] too short to hold an id: skipped (never counted or
	// decoded) by both the legacy listing and the bounded scans.
	put([]byte{bridge.PrefixWrapRequest, '4', '2'}, []byte{0xde, 0xad})

	// 35 unwrap requests: registration height ties, pairs sharing a tx hash
	// (log index tie-break), three destination addresses.
	f.unwrapAddrs = []types.Address{makeKey(91).addr, makeKey(92).addr, makeKey(93).addr}
	for i := 0; i < 35; i++ {
		u := lup194UnwrapFixture{
			txHash:    types.NewHash([]byte("lup194-unwrap"), []byte{byte(i / 2)}),
			logIndex:  uint32((i % 2) * (i + 1)),
			toAddress: f.unwrapAddrs[i%3],
			decodable: true,
		}
		raw, err := bridge.ABI().PackVariable("unwrapRequest",
			uint64(20+(i*5)%9), uint32(2), uint32(1), u.toAddress, "0x"+strings.Repeat("22", 20),
			types.ZnnTokenStandard, common.FromUint64(uint64(500+i)), fmt.Sprintf("usig-%d", i), uint8(i%2), uint8((i/2)%2),
		)
		if err != nil {
			t.Fatalf("pack unwrapRequest %d: %v", i, err)
		}
		u.value = raw
		if i == 11 {
			// Key longer than 37 bytes: both implementations read the first 37.
			u.extraKeySuffix = []byte{0xee}
		}
		f.unwraps = append(f.unwraps, u)
	}
	// Two unwraps with the same registration height (24, shared with i=8,
	// 17, 26) AND the same transaction hash, differing only in log index:
	// reversing the logIndex comparison swaps them on a pageSize=1 walk.
	f.tieTxHash = types.NewHash([]byte("lup194-unwrap-logindex-tie"))
	for _, li := range []uint32{256, 9} {
		raw, err := bridge.ABI().PackVariable("unwrapRequest",
			uint64(24), uint32(2), uint32(1), f.unwrapAddrs[0], "0x"+strings.Repeat("22", 20),
			types.ZnnTokenStandard, common.FromUint64(uint64(7000+li)), fmt.Sprintf("tie-%d", li), uint8(0), uint8(0),
		)
		if err != nil {
			t.Fatalf("pack tie unwrapRequest %d: %v", li, err)
		}
		f.unwraps = append(f.unwraps, lup194UnwrapFixture{
			txHash: f.tieTxHash, logIndex: li, toAddress: f.unwrapAddrs[0], value: raw, decodable: true,
		})
	}
	// Two unwraps on networks without an active token pair ((2, 3) has no pairs;
	// (9, 9) is an unknown network): decoded when matching, excluded by #95
	// CheckNetworkAndPairExist active-pair filter.
	for idx, nc := range [][2]uint32{{2, 3}, {9, 9}} {
		raw, err := bridge.ABI().PackVariable("unwrapRequest",
			uint64(25+idx), nc[0], nc[1], f.unwrapAddrs[0], "0x"+strings.Repeat("22", 20),
			types.ZnnTokenStandard, common.FromUint64(uint64(8000+idx)), fmt.Sprintf("inactive-%d", idx), uint8(0), uint8(0),
		)
		if err != nil {
			t.Fatalf("pack inactive unwrapRequest %d: %v", idx, err)
		}
		f.unwraps = append(f.unwraps, lup194UnwrapFixture{
			txHash:    types.NewHash([]byte("lup194-unwrap-inactive"), []byte{byte(idx)}),
			logIndex:  uint32(idx),
			toAddress: f.unwrapAddrs[0],
			value:     raw,
			decodable: false, // inactive pair: not counted in active unwrap listings
		})
	}
	for _, u := range f.unwraps {
		k := bridge.UnwrapRequestKey(u.txHash, u.logIndex)
		put(append(k[:], u.extraKeySuffix...), u.value)
	}
	// A key under [0x02] too short to hold hash || logIndex: skipped.
	put([]byte{bridge.PrefixUnwrapRequest, 0x01, 0x02}, f.unwraps[0].value)
	return f
}

type lup194Env struct {
	env  *rpcTestEnv
	d    *rpc.Dispatcher
	vctx abi_common.VmContext
	rel  func()
	fix  *lup194Fixture
}

func newLUP194Env(t *testing.T) *lup194Env {
	t.Helper()
	fix := buildLUP194Fixture(t)
	env := newRPCTestEnv(t, nil, fix.patch)
	env.commitMomentumWithBlocks(t, nil, 10)
	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	ms, rel := env.mp.GetFrontierMomentumStore()
	vctx, err := rpc.NewBridgeVmContextForTest(ms, env.params)
	if err != nil {
		rel()
		env.close()
		t.Fatalf("NewBridgeVmContextForTest: %v", err)
	}
	e := &lup194Env{env: env, d: srv.Dispatcher(), vctx: vctx, rel: rel, fix: fix}
	t.Cleanup(func() {
		e.rel()
		e.env.close()
	})
	return e
}

// lup194Call is one bridge list RPC call plus its pre-LUP-194 reference.
type lup194Call struct {
	method string
	params []any
	legacy func(vctx abi_common.VmContext) (any, error)
	pSize  uint32
}

func (c lup194Call) String() string {
	b, _ := json.Marshal(c.params)
	return c.method + string(b)
}

func lup194WrapAll(pIdx, pSize uint32) lup194Call {
	return lup194Call{"embedded.bridge.getAllWrapTokenRequests", []any{pIdx, pSize}, func(v abi_common.VmContext) (any, error) {
		return rpc.LegacyGetAllWrapTokenRequests(v, pIdx, pSize)
	}, pSize}
}

func lup194WrapByTo(to string, pIdx, pSize uint32) lup194Call {
	return lup194Call{"embedded.bridge.getAllWrapTokenRequestsByToAddress", []any{to, pIdx, pSize}, func(v abi_common.VmContext) (any, error) {
		return rpc.LegacyGetAllWrapTokenRequestsByToAddress(v, to, pIdx, pSize)
	}, pSize}
}

func lup194WrapByToNet(to string, nc, cid, pIdx, pSize uint32) lup194Call {
	return lup194Call{"embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId", []any{to, nc, cid, pIdx, pSize}, func(v abi_common.VmContext) (any, error) {
		return rpc.LegacyGetAllWrapTokenRequestsByToAddressNetworkClassAndChainId(v, to, nc, cid, pIdx, pSize)
	}, pSize}
}

func lup194WrapUnsigned(pIdx, pSize uint32) lup194Call {
	return lup194Call{"embedded.bridge.getAllUnsignedWrapTokenRequests", []any{pIdx, pSize}, func(v abi_common.VmContext) (any, error) {
		return rpc.LegacyGetAllUnsignedWrapTokenRequests(v, pIdx, pSize)
	}, pSize}
}

func lup194UnwrapAll(pIdx, pSize uint32) lup194Call {
	return lup194Call{"embedded.bridge.getAllUnwrapTokenRequests", []any{pIdx, pSize}, func(v abi_common.VmContext) (any, error) {
		return rpc.LegacyGetAllUnwrapTokenRequests(v, pIdx, pSize)
	}, pSize}
}

func lup194UnwrapByTo(to string, pIdx, pSize uint32) lup194Call {
	return lup194Call{"embedded.bridge.getAllUnwrapTokenRequestsByToAddress", []any{to, pIdx, pSize}, func(v abi_common.VmContext) (any, error) {
		return rpc.LegacyGetAllUnwrapTokenRequestsByToAddress(v, to, pIdx, pSize)
	}, pSize}
}

type lup194Page struct {
	Count int               `json:"count"`
	List  []json.RawMessage `json:"list"`
}

// lup194SortedMethods are the bridge list handlers whose page is chosen by
// selectSortedPage (their response order is not storage order).
var lup194SortedMethods = map[string]bool{
	"embedded.bridge.getAllUnsignedWrapTokenRequests":      true,
	"embedded.bridge.getAllUnwrapTokenRequests":            true,
	"embedded.bridge.getAllUnwrapTokenRequestsByToAddress": true,
}

// lup194SelectStats records the stats selectSortedPage reports through the
// select hook for the latest call.
type lup194SelectStats struct {
	mu           sync.Mutex
	calls        int
	passes, peak int
}

func (s *lup194SelectStats) install(t *testing.T) {
	t.Helper()
	t.Cleanup(rpc.SetBridgeListSelectHook(func(passes, peak int) {
		s.mu.Lock()
		s.calls++
		s.passes, s.peak = passes, peak
		s.mu.Unlock()
	}))
}

func (s *lup194SelectStats) take() (calls, passes, peak int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls, passes, peak = s.calls, s.passes, s.peak
	s.calls, s.passes, s.peak = 0, 0, 0
	return calls, passes, peak
}

// TestLUP194BridgeListPaginationParity compares every bounded bridge list
// handler, through the dispatcher, byte for byte against the pre-LUP-194
// full-materialization implementation on the same committed state, across
// first/middle/last/out-of-range pages and page-size edge cases (0, 1 at
// every index, non-divisors, exactly count, count±1, MaxPageSize) and every
// filter value class (exact, case variant, substring, empty, absent,
// invalid). It runs under the production window cap and under tiny caps
// that force the sorted lists to walk many windows before deep pages, and
// checks those never hold more than max(cap, pageSize) entries.
func TestLUP194BridgeListPaginationParity(t *testing.T) {
	e := newLUP194Env(t)
	t.Cleanup(rpc.SetBridgeListWindowCapForTest(0)) // restores the cap even if the test fails midway
	var stats lup194SelectStats
	stats.install(t)

	sizes := []uint32{0, 1, 2, 3, 4, 7, 10, 16, 31, 32, 33, 34, 35, 37, 38, 43, 44, 1024}
	indexes := []uint32{0, 1, 2, 3, 4, 5, 10, 11, 14, 21, 34, 42, 43, 44, 1000, 1_000_000, math.MaxUint32}
	smallSizes := []uint32{0, 1, 2, 3, 5, 7, 1024}
	smallIndexes := []uint32{0, 1, 2, 3, 4, 9, 1_000_000, math.MaxUint32}

	var calls []lup194Call
	for _, s := range sizes {
		for _, i := range indexes {
			calls = append(calls, lup194WrapAll(i, s), lup194WrapUnsigned(i, s), lup194UnwrapAll(i, s))
		}
	}
	wrapTos := []string{lup194AddrA, lup194AddrAUpper, lup194AddrB, lup194AddrSub, "", lup194AddrAbsent, "ab"}
	unwrapTos := []string{
		e.fix.unwrapAddrs[0].String(), e.fix.unwrapAddrs[1].String(), e.fix.unwrapAddrs[2].String(),
		makeKey(99).addr.String(), "", "nonsense", strings.ToUpper(e.fix.unwrapAddrs[0].String()),
	}
	for _, s := range smallSizes {
		for _, i := range smallIndexes {
			for _, to := range wrapTos {
				calls = append(calls, lup194WrapByTo(to, i, s))
				for _, nc := range [][2]uint32{{2, 1}, {2, 3}, {1, 1}, {9, 9}} {
					calls = append(calls, lup194WrapByToNet(to, nc[0], nc[1], i, s))
				}
			}
			for _, to := range unwrapTos {
				calls = append(calls, lup194UnwrapByTo(to, i, s))
			}
		}
	}
	// pageSize 1 at every index through one past the end.
	for i := uint32(0); i <= uint32(len(e.fix.wraps)+1); i++ {
		calls = append(calls,
			lup194WrapAll(i, 1), lup194WrapUnsigned(i, 1), lup194UnwrapAll(i, 1),
			lup194WrapByTo(lup194AddrA, i, 1), lup194UnwrapByTo(e.fix.unwrapAddrs[0].String(), i, 1),
		)
	}

	for _, wcap := range []int{0, 1, 2, 5, 16} {
		rpc.SetBridgeListWindowCapForTest(wcap)
		limit := rpc.BridgeListWindowCap()
		nonEmpty := map[string]int{}
		deepWalks := map[string]int{}
		for _, c := range calls {
			stats.take()
			got, rpcErr := callRPC(t, e.d, c.method, c.params)
			if rpcErr != nil {
				t.Fatalf("cap=%d %s: unexpected error %v", wcap, c, rpcErr)
			}
			selects, passes, peak := stats.take()
			legacy, err := c.legacy(e.vctx)
			if err != nil {
				t.Fatalf("cap=%d %s: legacy reference error %v", wcap, c, err)
			}
			want, err := json.Marshal(legacy)
			if err != nil {
				t.Fatalf("cap=%d %s: marshal legacy: %v", wcap, c, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("cap=%d %s: bounded scan diverges from full-list reference\n got: %s\nwant: %s", wcap, c, got, want)
			}
			var page lup194Page
			if err := json.Unmarshal(got, &page); err != nil {
				t.Fatalf("cap=%d %s: decode page: %v", wcap, c, err)
			}
			if page.List == nil {
				t.Fatalf("cap=%d %s: list must be [] not null: %s", wcap, c, got)
			}
			if len(page.List) > 0 {
				nonEmpty[c.method]++
			}
			if !lup194SortedMethods[c.method] {
				if selects != 0 {
					t.Fatalf("cap=%d %s: storage-order listing ran %d sorted selections", wcap, c, selects)
				}
				continue
			}
			if selects > 1 {
				t.Fatalf("cap=%d %s: %d sorted selections for one call", wcap, c, selects)
			}
			if bound := max(limit, int(c.pSize)); peak > bound {
				t.Fatalf("cap=%d %s: retained %d decoded entries at once, bound max(cap, pageSize) = %d", wcap, c, peak, bound)
			}
			if passes > 2 {
				deepWalks[c.method]++
			}
		}

		// Guard against a vacuous fixture: every handler returned real pages,
		// and under the tiny caps (each listing holds >5 matches) every
		// sorted listing walked windows.
		for _, m := range []string{
			"embedded.bridge.getAllWrapTokenRequests",
			"embedded.bridge.getAllWrapTokenRequestsByToAddress",
			"embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId",
			"embedded.bridge.getAllUnsignedWrapTokenRequests",
			"embedded.bridge.getAllUnwrapTokenRequests",
			"embedded.bridge.getAllUnwrapTokenRequestsByToAddress",
		} {
			if nonEmpty[m] == 0 {
				t.Fatalf("cap=%d: %s never returned a non-empty page; fixture is vacuous", wcap, m)
			}
			if wcap != 0 && wcap <= 5 && lup194SortedMethods[m] && deepWalks[m] == 0 {
				t.Fatalf("cap=%d: %s never walked a window before its page; deep path untested", wcap, m)
			}
		}
	}
	wantUnsigned := 0
	for _, w := range e.fix.wraps {
		if w.signature == "" {
			wantUnsigned++
		}
	}
	wantUnwrap := 0
	for _, u := range e.fix.unwraps {
		if u.decodable {
			wantUnwrap++
		}
	}
	for _, tc := range []struct {
		method string
		want   int
	}{
		{"embedded.bridge.getAllWrapTokenRequests", len(e.fix.wraps)},
		{"embedded.bridge.getAllUnsignedWrapTokenRequests", wantUnsigned},
		{"embedded.bridge.getAllUnwrapTokenRequests", wantUnwrap},
	} {
		res, rpcErr := callRPC(t, e.d, tc.method, []any{0, 1})
		if rpcErr != nil {
			t.Fatalf("%s: %v", tc.method, rpcErr)
		}
		var page lup194Page
		_ = json.Unmarshal(res, &page)
		if page.Count != tc.want {
			t.Fatalf("%s count = %d, want %d", tc.method, page.Count, tc.want)
		}
	}
}

// TestLUP194UnwrapLogIndexTieBreakAcrossPageBoundary walks the unwrap
// listings one entry per page and checks the two requests sharing both
// registration height and transaction hash come out adjacent, in ascending
// log index order, under the production and tiny window caps.
func TestLUP194UnwrapLogIndexTieBreakAcrossPageBoundary(t *testing.T) {
	e := newLUP194Env(t)
	t.Cleanup(rpc.SetBridgeListWindowCapForTest(0)) // restores the cap even if the test fails midway
	tie := e.fix.tieTxHash.String()
	for _, wcap := range []int{0, 1, 2} {
		rpc.SetBridgeListWindowCapForTest(wcap)
		for _, method := range []string{"embedded.bridge.getAllUnwrapTokenRequests", "embedded.bridge.getAllUnwrapTokenRequestsByToAddress"} {
			var positions []int
			var logIndexes []uint32
			for i := 0; ; i++ {
				params := []any{i, 1}
				if strings.HasSuffix(method, "ByToAddress") {
					params = []any{e.fix.unwrapAddrs[0].String(), i, 1}
				}
				res, rpcErr := callRPC(t, e.d, method, params)
				if rpcErr != nil {
					t.Fatalf("cap=%d %s page %d: %v", wcap, method, i, rpcErr)
				}
				var page struct {
					Count int `json:"count"`
					List  []struct {
						TransactionHash            string `json:"transactionHash"`
						LogIndex                   uint32 `json:"logIndex"`
						RegistrationMomentumHeight uint64 `json:"registrationMomentumHeight"`
					} `json:"list"`
				}
				if err := json.Unmarshal(res, &page); err != nil {
					t.Fatalf("cap=%d %s page %d: %v", wcap, method, i, err)
				}
				if len(page.List) == 0 {
					if i != page.Count {
						t.Fatalf("cap=%d %s: empty page %d of %d", wcap, method, i, page.Count)
					}
					break
				}
				if r := page.List[0]; r.TransactionHash == tie {
					if r.RegistrationMomentumHeight != 24 {
						t.Fatalf("cap=%d %s: tie entry has height %d", wcap, method, r.RegistrationMomentumHeight)
					}
					positions = append(positions, i)
					logIndexes = append(logIndexes, r.LogIndex)
				}
			}
			if len(positions) != 2 || positions[1] != positions[0]+1 || logIndexes[0] != 9 || logIndexes[1] != 256 {
				t.Fatalf("cap=%d %s: tie pair at pages %v with log indexes %v, want adjacent pages with [9 256]", wcap, method, positions, logIndexes)
			}
		}
	}
}

// TestLUP194DeepPageRetentionBoundedAtDefaultCap seeds more matching
// requests than the production window cap and checks, for every sorted
// listing, that a page far past the end is answered with one counting pass
// that never holds more than the cap (before the fix it held every matching
// request), and that valid pages ending past the cap match the
// full-materialization reference byte for byte while holding at most the
// cap.
func TestLUP194DeepPageRetentionBoundedAtDefaultCap(t *testing.T) {
	wcap := rpc.BridgeListWindowCap()
	n := wcap + 904
	to := makeKey(94).addr
	p := storage.NewPatch()
	activePairRaw, err := bridge.ABI().PackVariable("tokenPair",
		types.ZnnTokenStandard, "0x"+strings.Repeat("22", 20),
		true, true, true, common.FromUint64(1), uint32(0), uint32(10), "{}",
	)
	if err != nil {
		t.Fatalf("pack tokenPair: %v", err)
	}
	netRaw, err := bridge.ABI().PackVariable("networkInfo", uint32(2), uint32(1), "net-2-1", "0xbridge", "{}", [][]byte{activePairRaw})
	if err != nil {
		t.Fatalf("pack networkInfo: %v", err)
	}
	netKey := bridge.NetworkInfoKey(2, 1)
	p.Put(contractStorageKey(types.BridgeContract, netKey[:]), netRaw)
	for i := 0; i < n; i++ {
		h := uint64(100 + (i*37)%(n/3)) // heavy height ties
		id := types.NewHash([]byte("lup194-deep-wrap"), []byte{byte(i), byte(i >> 8)})
		raw, err := bridge.ABI().PackVariable("wrapRequest", uint32(2), uint32(1), lup194AddrA, types.ZnnTokenStandard,
			"0x"+strings.Repeat("11", 20), common.FromUint64(uint64(i)), common.FromUint64(1), "", h)
		if err != nil {
			t.Fatalf("pack wrap %d: %v", i, err)
		}
		p.Put(contractStorageKey(types.BridgeContract, bridge.WrapRequestKey(h, id)), raw)
		tx := types.NewHash([]byte("lup194-deep-unwrap"), []byte{byte(i / 2), byte(i >> 9)})
		raw, err = bridge.ABI().PackVariable("unwrapRequest", h, uint32(2), uint32(1), to, "0x"+strings.Repeat("22", 20),
			types.ZnnTokenStandard, common.FromUint64(uint64(i)), "", uint8(0), uint8(0))
		if err != nil {
			t.Fatalf("pack unwrap %d: %v", i, err)
		}
		k := bridge.UnwrapRequestKey(tx, uint32(i%2))
		p.Put(contractStorageKey(types.BridgeContract, k[:]), raw)
	}
	env := newRPCTestEnv(t, nil, p)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()
	ms, rel := env.mp.GetFrontierMomentumStore()
	defer rel()
	vctx, err := rpc.NewBridgeVmContextForTest(ms, env.params)
	if err != nil {
		t.Fatalf("vctx: %v", err)
	}
	var stats lup194SelectStats
	stats.install(t)

	type listing func(pIdx, pSize uint32) lup194Call
	for _, mk := range []listing{
		lup194WrapUnsigned,
		lup194UnwrapAll,
		func(pIdx, pSize uint32) lup194Call { return lup194UnwrapByTo(to.String(), pIdx, pSize) },
	} {
		for _, tc := range []struct {
			pIdx, pSize uint32
			passes      int
		}{
			{1_000_000, 1024, 1},
			{math.MaxUint32, 1024, 1},
			{uint32(n/1024) + 1, 1024, 1}, // first page past the end
			{3, 1024, 1},                  // ends exactly at the cap
			{4, 1024, 2},                  // starts at the cap: last, partial page
			{4, 1000, 2},                  // straddles the cap
		} {
			c := mk(tc.pIdx, tc.pSize)
			stats.take()
			got, rpcErr := callRPC(t, d, c.method, c.params)
			selects, passes, peak := stats.take()
			if rpcErr != nil {
				t.Fatalf("%s: %v", c, rpcErr)
			}
			legacy, err := c.legacy(vctx)
			if err != nil {
				t.Fatalf("%s: legacy: %v", c, err)
			}
			want, _ := json.Marshal(legacy)
			if !bytes.Equal(got, want) {
				t.Fatalf("%s: diverges from full-list reference (got %d bytes, want %d)", c, len(got), len(want))
			}
			var page lup194Page
			if err := json.Unmarshal(got, &page); err != nil || page.Count != n {
				t.Fatalf("%s: count %d (%v), want %d", c, page.Count, err, n)
			}
			if selects != 1 || passes != tc.passes {
				t.Fatalf("%s: %d selections, %d passes; want 1, %d", c, selects, passes, tc.passes)
			}
			if peak > wcap {
				t.Fatalf("%s: retained %d decoded entries at once, more than the %d cap (of %d matching)", c, peak, wcap, n)
			}
		}
	}
}

type lup194DecodeLog struct {
	mu  sync.Mutex
	ids []types.Hash
}

func (l *lup194DecodeLog) install(t *testing.T, prefix byte) {
	t.Helper()
	restore := rpc.SetBridgeListDecodeHook(func(p byte, id types.Hash) {
		if p != prefix {
			return
		}
		l.mu.Lock()
		l.ids = append(l.ids, id)
		l.mu.Unlock()
	})
	t.Cleanup(restore)
}

func (l *lup194DecodeLog) take() []types.Hash {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.ids
	l.ids = nil
	return out
}

// TestLUP194GetAllWrapTokenRequestsDecodesOnlyPage proves the unfiltered
// wrap listing ABI-decodes exactly the entries on the requested page (in
// page order) and counts the rest by key, and that the filtered listings skip
// decoding every value the raw toAddress prefilter rejects.
func TestLUP194GetAllWrapTokenRequestsDecodesOnlyPage(t *testing.T) {
	e := newLUP194Env(t)
	var log lup194DecodeLog
	log.install(t, bridge.PrefixWrapRequest)
	total := len(e.fix.wraps)

	for _, tc := range []struct{ pIdx, pSize uint32 }{
		{0, 1}, {0, 10}, {2, 5}, {4, 10}, {6, 7}, {0, 1024}, {1, uint32(total)}, {0, 0}, {7, 0}, {100, 10}, {math.MaxUint32, 1024},
	} {
		log.take()
		res, rpcErr := callRPC(t, e.d, "embedded.bridge.getAllWrapTokenRequests", []any{tc.pIdx, tc.pSize})
		if rpcErr != nil {
			t.Fatalf("page %+v: %v", tc, rpcErr)
		}
		decoded := log.take()
		var page struct {
			Count int `json:"count"`
			List  []struct {
				ID string `json:"id"`
			} `json:"list"`
		}
		if err := json.Unmarshal(res, &page); err != nil {
			t.Fatalf("page %+v: %v", tc, err)
		}
		if page.Count != total {
			t.Fatalf("page %+v: count = %d, want %d (off-page entries must still be counted)", tc, page.Count, total)
		}
		if len(decoded) != len(page.List) {
			t.Fatalf("page %+v: decoded %d entries for a %d-entry page; off-page entries must not be unpacked", tc, len(decoded), len(page.List))
		}
		for i := range decoded {
			if decoded[i].String() != page.List[i].ID {
				t.Fatalf("page %+v: decode #%d was %s, page entry is %s", tc, i, decoded[i], page.List[i].ID)
			}
		}
	}

	// Filtered listings decode only values containing the toAddress bytes.
	for _, to := range []string{lup194AddrA, lup194AddrB, lup194AddrSub, lup194AddrAbsent} {
		wantDecodes := 0
		for _, w := range e.fix.wraps {
			if strings.Contains(w.toAddress, to) || strings.Contains(w.tokenAddress, to) || strings.Contains(w.signature, to) {
				wantDecodes++
			}
		}
		for _, call := range []lup194Call{lup194WrapByTo(to, 0, 3), lup194WrapByToNet(to, 2, 1, 0, 3)} {
			log.take()
			if _, rpcErr := callRPC(t, e.d, call.method, call.params); rpcErr != nil {
				t.Fatalf("%s: %v", call, rpcErr)
			}
			if got := len(log.take()); got != wantDecodes || got >= total {
				t.Fatalf("%s: decoded %d values, want exactly the %d (of %d) containing %q", call, got, wantDecodes, total, to)
			}
		}
	}

	// Unwrap by address: only values containing the 20 address bytes decode.
	var ulog lup194DecodeLog
	ulog.install(t, bridge.PrefixUnwrapRequest)
	for _, addr := range e.fix.unwrapAddrs {
		wantDecodes := 0
		for _, u := range e.fix.unwraps {
			if bytes.Contains(u.value, addr[:]) {
				wantDecodes++
			}
		}
		call := lup194UnwrapByTo(addr.String(), 0, 2)
		ulog.take()
		if _, rpcErr := callRPC(t, e.d, call.method, call.params); rpcErr != nil {
			t.Fatalf("%s: %v", call, rpcErr)
		}
		if got := len(ulog.take()); got != wantDecodes || got >= len(e.fix.unwraps) {
			t.Fatalf("%s: decoded %d values, want exactly the %d (of %d) containing the address", call, got, wantDecodes, len(e.fix.unwraps))
		}
	}
}

// lup194PollCtx reports no error for its first allow Err() polls and
// context.Canceled from then on, so a scan is cancelled at a deterministic
// point mid-iteration.
type lup194PollCtx struct {
	context.Context
	allow   int64
	polls   atomic.Int64
	flipped atomic.Bool
}

func (c *lup194PollCtx) Err() error {
	if c.polls.Add(1) > c.allow {
		c.flipped.Store(true)
		return context.Canceled
	}
	return nil
}

func lup194Dispatch(t *testing.T, d *rpc.Dispatcher, ctx context.Context, method string, params []any) (json.RawMessage, *rpc.RPCError) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": method, "params": params})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	out, ok := d.HandlePayload(ctx, raw)
	if !ok {
		t.Fatalf("%s: no response", method)
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *rpc.RPCError   `json:"error"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("%s: unmarshal %s: %v", method, out, err)
	}
	return env.Result, env.Error
}

// TestLUP194BridgeListHandlersHonorContextCancellation checks every bridge
// list handler stops its storage scan as soon as the request context is
// cancelled or past its deadline — before the scan, and at a deterministic
// point mid-iteration — and reports the context error as a regular -32000
// JSON-RPC error.
func TestLUP194BridgeListHandlersHonorContextCancellation(t *testing.T) {
	e := newLUP194Env(t)
	unwrapTo := e.fix.unwrapAddrs[0].String()

	type handler struct {
		call      lup194Call
		prefix    byte // decode hook prefix; 0 when the handler decodes nothing via the hook
		decodeAll bool // decodes from the first entry on, so a mid-scan cancel must follow some decodes
	}
	handlers := []handler{
		{lup194WrapAll(0, 1024), bridge.PrefixWrapRequest, true},
		{lup194WrapByTo(lup194AddrA, 0, 1024), bridge.PrefixWrapRequest, false},
		{lup194WrapByTo("", 0, 1024), bridge.PrefixWrapRequest, true},
		{lup194WrapByToNet(lup194AddrA, 2, 1, 0, 1024), bridge.PrefixWrapRequest, false},
		{lup194WrapByToNet("", 2, 1, 0, 1024), bridge.PrefixWrapRequest, true},
		{lup194WrapUnsigned(0, 1024), bridge.PrefixWrapRequest, true},
		{lup194UnwrapAll(0, 1024), bridge.PrefixUnwrapRequest, true},
		{lup194UnwrapByTo(unwrapTo, 0, 1024), bridge.PrefixUnwrapRequest, false},
		{lup194Call{method: "embedded.bridge.getAllNetworks", params: []any{0, 1024}}, 0, false},
	}

	var decodes, decodesAfterFlip atomic.Int64
	var current atomic.Pointer[lup194PollCtx]
	restore := rpc.SetBridgeListDecodeHook(func(byte, types.Hash) {
		decodes.Add(1)
		if c := current.Load(); c != nil && c.flipped.Load() {
			decodesAfterFlip.Add(1)
		}
	})
	defer restore()

	expectCtxErr := func(t *testing.T, name string, rpcErr *rpc.RPCError, res json.RawMessage, want error) {
		t.Helper()
		if rpcErr == nil {
			t.Fatalf("%s: want %v error, got result %s", name, want, res)
		}
		if rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != want.Error() {
			t.Fatalf("%s: error = {%d %q}, want {%d %q}", name, rpcErr.Code, rpcErr.Message, rpc.ErrCodeDefault, want.Error())
		}
	}

	for _, h := range handlers {
		name := h.call.String()

		// Sanity: the live context succeeds.
		if _, rpcErr := lup194Dispatch(t, e.d, context.Background(), h.call.method, h.call.params); rpcErr != nil {
			t.Fatalf("%s: live ctx: %v", name, rpcErr)
		}

		// Already cancelled: no entry is decoded.
		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		decodes.Store(0)
		res, rpcErr := lup194Dispatch(t, e.d, cctx, h.call.method, h.call.params)
		expectCtxErr(t, name+" (cancelled)", rpcErr, res, context.Canceled)
		if n := decodes.Load(); n != 0 {
			t.Fatalf("%s: decoded %d entries under an already-cancelled ctx", name, n)
		}

		// Past deadline.
		dctx, dcancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		decodes.Store(0)
		res, rpcErr = lup194Dispatch(t, e.d, dctx, h.call.method, h.call.params)
		dcancel()
		expectCtxErr(t, name+" (deadline)", rpcErr, res, context.DeadlineExceeded)
		if n := decodes.Load(); n != 0 {
			t.Fatalf("%s: decoded %d entries under an expired ctx", name, n)
		}

		// Cancelled mid-scan, after a handful of entries.
		allow := int64(6)
		if h.prefix == 0 {
			allow = 1 // two networks
		}
		pctx := &lup194PollCtx{Context: context.Background(), allow: allow}
		current.Store(pctx)
		decodes.Store(0)
		decodesAfterFlip.Store(0)
		res, rpcErr = lup194Dispatch(t, e.d, pctx, h.call.method, h.call.params)
		current.Store(nil)
		expectCtxErr(t, name+" (mid-scan)", rpcErr, res, context.Canceled)
		if !pctx.flipped.Load() {
			t.Fatalf("%s: ctx was never polled past its allowance", name)
		}
		if n := decodesAfterFlip.Load(); n != 0 {
			t.Fatalf("%s: decoded %d entries after the ctx was cancelled", name, n)
		}
		if extra := pctx.polls.Load() - allow; extra > 2 {
			t.Fatalf("%s: ctx polled %d more times after cancellation; scan did not stop promptly", name, extra)
		}
		if h.decodeAll && decodes.Load() == 0 {
			t.Fatalf("%s: no entry decoded before the mid-scan cancel; cancellation was not mid-iteration", name)
		}
	}
}

// TestLUP194CorruptWrapValueFailsOnlyWhenDecoded pins the one intentional
// behaviour change, shared with upstream go-zenon's scanWrapRequests and only
// reachable with corrupted contract storage (every [0x01] value the bridge
// writes is a valid wrapRequest pack): a non-empty undecodable wrap value now
// fails a listing only when that listing actually decodes it — the
// unfiltered list counts off-page entries by key, and the toAddress listings
// skip values that cannot contain the requested address. Listings that must
// decode it still fail exactly as the full-materialization implementation
// did. (An empty value fails every listing: see
// TestLUP194EmptyWrapValueFailsEveryWrapListing.)
func TestLUP194CorruptWrapValueFailsOnlyWhenDecoded(t *testing.T) {
	p := storage.NewPatch()
	for _, h := range []uint64{10, 11, 13, 14} {
		raw, err := bridge.ABI().PackVariable("wrapRequest", uint32(2), uint32(1), lup194AddrA, types.ZnnTokenStandard,
			"0x"+strings.Repeat("11", 20), common.FromUint64(h), common.FromUint64(1), "", h)
		if err != nil {
			t.Fatalf("pack: %v", err)
		}
		p.Put(contractStorageKey(types.BridgeContract, bridge.WrapRequestKey(h, types.NewHash([]byte("lup194-corrupt"), []byte{byte(h)}))), raw)
	}
	// Key order is newest first, so the corrupt entry (height 12) is position 2.
	corrupt := []byte("not-a-wrap-request:" + lup194AddrA)
	p.Put(contractStorageKey(types.BridgeContract, bridge.WrapRequestKey(12, types.NewHash([]byte("lup194-corrupt-bad")))), corrupt)

	env := newRPCTestEnv(t, nil, p)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()
	ms, rel := env.mp.GetFrontierMomentumStore()
	defer rel()
	vctx, err := rpc.NewBridgeVmContextForTest(ms, env.params)
	if err != nil {
		t.Fatalf("vctx: %v", err)
	}

	// The full-materialization reference fails every one of these calls.
	type outcome struct {
		call  lup194Call
		ok    bool
		count int
	}
	for _, tc := range []outcome{
		{lup194WrapAll(0, 2), true, 5},                // page = positions 0,1: corrupt entry only counted
		{lup194WrapAll(2, 2), true, 5},                // positions 4..: corrupt entry only counted
		{lup194WrapAll(1, 2), false, 0},               // positions 2,3: decodes the corrupt entry
		{lup194WrapAll(0, 1024), false, 0},            // decodes the corrupt entry
		{lup194WrapByTo(lup194AddrB, 0, 10), true, 0}, // corrupt value cannot contain B: skipped
		{lup194WrapByTo(lup194AddrA, 0, 10), false, 0},
		{lup194WrapByTo("", 0, 10), false, 0},
		{lup194WrapByToNet(lup194AddrB, 2, 1, 0, 10), true, 0},
		{lup194WrapByToNet(lup194AddrA, 2, 1, 0, 10), false, 0},
		{lup194WrapUnsigned(0, 10), false, 0},
	} {
		res, rpcErr := callRPC(t, d, tc.call.method, tc.call.params)
		_, legacyErr := tc.call.legacy(vctx)
		if legacyErr == nil {
			t.Fatalf("%s: legacy reference unexpectedly succeeded", tc.call)
		}
		if !tc.ok {
			if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != legacyErr.Error() {
				t.Fatalf("%s: got (%s, %v), want the legacy decode error %q", tc.call, res, rpcErr, legacyErr)
			}
			continue
		}
		if rpcErr != nil {
			t.Fatalf("%s: unexpected error %v", tc.call, rpcErr)
		}
		var page lup194Page
		if err := json.Unmarshal(res, &page); err != nil || page.Count != tc.count {
			t.Fatalf("%s: got %s (%v), want count %d", tc.call, res, err, tc.count)
		}
	}
}

// lup194ListHandlers returns one call per embedded.bridge list handler whose
// work is a storage scan (an invalid unwrap toAddress short-circuits without
// touching storage, so it is not one).
func lup194ListHandlers(unwrapTo string) []lup194Call {
	return []lup194Call{
		lup194WrapAll(0, 10),
		lup194WrapByTo(lup194AddrA, 0, 10),
		lup194WrapByTo("", 0, 10),
		lup194WrapByToNet(lup194AddrA, 2, 1, 0, 10),
		lup194WrapByToNet("", 2, 1, 0, 10),
		lup194WrapUnsigned(0, 10),
		lup194UnwrapAll(0, 10),
		lup194UnwrapByTo(unwrapTo, 0, 10),
		{method: "embedded.bridge.getAllNetworks", params: []any{0, 10}},
	}
}

// TestLUP194BridgeListHandlersCancelledOnEmptyStore checks every bridge list
// handler reports an already-cancelled or expired request context as an
// error even when the bridge holds no entry under the listing's prefix, so
// the scan would visit nothing: the context is polled before the iterator is
// opened, not only per entry.
func TestLUP194BridgeListHandlersCancelledOnEmptyStore(t *testing.T) {
	env := newRPCTestEnv(t, nil, storage.NewPatch())
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()
	for _, c := range lup194ListHandlers(makeKey(95).addr.String()) {
		res, rpcErr := lup194Dispatch(t, d, context.Background(), c.method, c.params)
		if rpcErr != nil {
			t.Fatalf("%s: live ctx: %v", c, rpcErr)
		}
		var page lup194Page
		if err := json.Unmarshal(res, &page); err != nil || page.Count != 0 || len(page.List) != 0 {
			t.Fatalf("%s: store is not empty for this listing: %s (%v)", c, res, err)
		}

		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		res, rpcErr = lup194Dispatch(t, d, cctx, c.method, c.params)
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != context.Canceled.Error() {
			t.Fatalf("%s: cancelled ctx over an empty prefix returned (%s, %v), want %q", c, res, rpcErr, context.Canceled)
		}
		dctx, dcancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		res, rpcErr = lup194Dispatch(t, d, dctx, c.method, c.params)
		dcancel()
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != context.DeadlineExceeded.Error() {
			t.Fatalf("%s: expired ctx over an empty prefix returned (%s, %v), want %q", c, res, rpcErr, context.DeadlineExceeded)
		}
	}
}

// TestLUP194BridgeListHandlersCancelledAfterLastDecode cancels the request
// context from inside the decode of the very last entry a listing decodes —
// after which its storage walk may poll no more — and checks the handler
// reports the cancellation instead of sorting and returning the page, on
// single-pass and multi-pass (tiny window cap) selections. getAllNetworks,
// which decodes nothing through the hook, is cancelled at the poll after its
// last entry instead.
func TestLUP194BridgeListHandlersCancelledAfterLastDecode(t *testing.T) {
	e := newLUP194Env(t)
	t.Cleanup(rpc.SetBridgeListWindowCapForTest(0)) // restores the cap even if the test fails midway
	unwrapTo := e.fix.unwrapAddrs[0].String()

	var decodes atomic.Int64
	var cancelAt atomic.Int64 // cancel on this decode; 0 = never
	var cancelFn atomic.Pointer[context.CancelFunc]
	t.Cleanup(rpc.SetBridgeListDecodeHook(func(byte, types.Hash) {
		if n := decodes.Add(1); n == cancelAt.Load() {
			if f := cancelFn.Load(); f != nil {
				(*f)()
			}
		}
	}))

	calls := []lup194Call{
		lup194WrapAll(0, 1024),
		lup194WrapAll(4, 10),
		lup194WrapByTo(lup194AddrA, 0, 1024),
		lup194WrapByTo("", 0, 1024),
		lup194WrapByToNet(lup194AddrA, 2, 1, 0, 1024),
		lup194WrapUnsigned(0, 1024),
		lup194WrapUnsigned(5, 2),
		lup194UnwrapAll(0, 1024),
		lup194UnwrapAll(7, 3),
		lup194UnwrapByTo(unwrapTo, 0, 1024),
		lup194UnwrapByTo(unwrapTo, 3, 2),
	}
	for _, wcap := range []int{0, 2} {
		rpc.SetBridgeListWindowCapForTest(wcap)
		for _, c := range calls {
			cancelAt.Store(0)
			decodes.Store(0)
			res, rpcErr := lup194Dispatch(t, e.d, context.Background(), c.method, c.params)
			if rpcErr != nil {
				t.Fatalf("cap=%d %s: live ctx: %v", wcap, c, rpcErr)
			}
			var page lup194Page
			if err := json.Unmarshal(res, &page); err != nil || len(page.List) == 0 {
				t.Fatalf("cap=%d %s: want a non-empty live page, got %s (%v)", wcap, c, res, err)
			}
			last := decodes.Load()
			if last == 0 {
				t.Fatalf("cap=%d %s: live call decoded nothing", wcap, c)
			}

			ctx, cancel := context.WithCancel(context.Background())
			cancelFn.Store(&cancel)
			cancelAt.Store(last)
			decodes.Store(0)
			res, rpcErr = lup194Dispatch(t, e.d, ctx, c.method, c.params)
			cancelFn.Store(nil)
			cancel()
			if ctx.Err() == nil || decodes.Load() != last {
				t.Fatalf("cap=%d %s: cancelled run decoded %d entries, live run %d", wcap, c, decodes.Load(), last)
			}
			if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != context.Canceled.Error() {
				t.Fatalf("cap=%d %s: cancelled during its last decode, returned (%s, %v); want %q", wcap, c, res, rpcErr, context.Canceled)
			}
		}
	}

	// getAllNetworks: one poll before the walk, one per network (two), then
	// one after the walk. Cancelling at that last poll must still fail.
	pctx := &lup194PollCtx{Context: context.Background(), allow: 3}
	res, rpcErr := lup194Dispatch(t, e.d, pctx, "embedded.bridge.getAllNetworks", []any{0, 10})
	if rpcErr == nil || rpcErr.Message != context.Canceled.Error() || pctx.polls.Load() != 4 {
		t.Fatalf("getAllNetworks cancelled after its last entry: (%s, %v) after %d polls; want %q at poll 4", res, rpcErr, pctx.polls.Load(), context.Canceled)
	}
}

// TestLUP194EmptyWrapValueFailsEveryWrapListing pins that an empty stored
// [0x01] value — never written by the bridge, and rejected by upstream
// go-zenon's scanEntries for every listing — fails every wrap listing with
// the error the full-materialization implementation returned for it, also
// when it lies off the requested page (the unfiltered list would otherwise
// count it by key) or cannot contain the requested toAddress.
func TestLUP194EmptyWrapValueFailsEveryWrapListing(t *testing.T) {
	p := storage.NewPatch()
	for _, h := range []uint64{10, 11, 13, 14} {
		raw, err := bridge.ABI().PackVariable("wrapRequest", uint32(2), uint32(1), lup194AddrA, types.ZnnTokenStandard,
			"0x"+strings.Repeat("11", 20), common.FromUint64(h), common.FromUint64(1), "", h)
		if err != nil {
			t.Fatalf("pack: %v", err)
		}
		p.Put(contractStorageKey(types.BridgeContract, bridge.WrapRequestKey(h, types.NewHash([]byte("lup194-empty"), []byte{byte(h)}))), raw)
	}
	// Key order is newest first, so the empty entry (height 12) is position 2.
	p.Put(contractStorageKey(types.BridgeContract, bridge.WrapRequestKey(12, types.NewHash([]byte("lup194-empty-value")))), []byte{})

	env := newRPCTestEnv(t, nil, p)
	defer env.close()
	d := rpc.NewServer(rpc.DefaultConfig(), env.backend).Dispatcher()
	ms, rel := env.mp.GetFrontierMomentumStore()
	defer rel()
	vctx, err := rpc.NewBridgeVmContextForTest(ms, env.params)
	if err != nil {
		t.Fatalf("vctx: %v", err)
	}
	const wantMsg = "abi: invalid variable data: empty data for variable wrapRequest"
	for _, c := range []lup194Call{
		lup194WrapAll(0, 2), // positions 0,1: the empty entry is off-page
		lup194WrapAll(2, 2), // positions 4..: off-page
		lup194WrapAll(0, 1),
		lup194WrapAll(1, 2), // positions 2,3: on the page
		lup194WrapAll(0, 0),
		lup194WrapAll(1_000_000, 1024),
		lup194WrapByTo(lup194AddrB, 0, 10), // an empty value cannot contain B
		lup194WrapByTo(lup194AddrA, 0, 10),
		lup194WrapByTo("", 0, 10),
		lup194WrapByToNet(lup194AddrB, 2, 1, 0, 10),
		lup194WrapByToNet(lup194AddrA, 2, 1, 0, 10),
		lup194WrapUnsigned(0, 10),
		lup194WrapUnsigned(1_000_000, 1024),
	} {
		res, rpcErr := callRPC(t, d, c.method, c.params)
		_, legacyErr := c.legacy(vctx)
		if legacyErr == nil || legacyErr.Error() != wantMsg {
			t.Fatalf("%s: legacy reference error %v, want %q", c, legacyErr, wantMsg)
		}
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != wantMsg {
			t.Fatalf("%s: got (%s, %v), want the legacy error %q", c, res, rpcErr, wantMsg)
		}
	}
	// Unwrap and network listings do not read [0x01].
	for _, c := range []lup194Call{lup194UnwrapAll(0, 10), {method: "embedded.bridge.getAllNetworks", params: []any{0, 10}}} {
		if _, rpcErr := callRPC(t, d, c.method, c.params); rpcErr != nil {
			t.Fatalf("%s: %v", c, rpcErr)
		}
	}
}
