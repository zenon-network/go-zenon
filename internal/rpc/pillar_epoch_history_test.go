package rpc_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
)

// LUP-191 / #54: embedded.pillar.getPillarEpochHistory must do a bounded
// amount of work per page, stop when the request context is canceled, and
// return exactly what go-zenon's PillarApi.GetPillarEpochHistory returns
// (count = lastEpoch+1, one entry per epoch newest first, zero-filled epochs,
// int64 page anchor).

// pehRecord is one stored [0x05] || le_u64(epoch) || name record.
type pehRecord struct {
	giveBlock    uint8
	giveDelegate uint8
	produced     int32
	expected     int32
	weight       uint64
}

// pehFixture is the in-memory model of the pillar contract's epoch history,
// used both to seed genesis storage and to drive the go-zenon reference.
type pehFixture struct {
	lastEpoch *int64 // nil: no lastEpochUpdate stored (go-zenon reads -1)
	records   map[uint64]map[string]pehRecord
}

func (f *pehFixture) add(epoch uint64, name string, r pehRecord) {
	if f.records == nil {
		f.records = make(map[uint64]map[string]pehRecord)
	}
	if f.records[epoch] == nil {
		f.records[epoch] = make(map[string]pehRecord)
	}
	f.records[epoch][name] = r
}

func (f *pehFixture) patch(t *testing.T) *storage.Patch {
	t.Helper()
	p := storage.NewPatch()
	for epoch, byName := range f.records {
		for name, r := range byName {
			raw, err := pillar.ABI().PackVariable("pillarEpochHistory",
				r.giveBlock, r.giveDelegate, r.produced, r.expected, common.FromUint64(r.weight))
			if err != nil {
				t.Fatalf("pack pillarEpochHistory: %v", err)
			}
			p.Put(contractStorageKey(types.PillarContract, pillar.PillarEpochHistoryKey(epoch, name)), raw)
		}
	}
	if f.lastEpoch != nil {
		raw, err := abi_common.CommonABI().PackVariable("lastEpochUpdate", *f.lastEpoch)
		if err != nil {
			t.Fatalf("pack lastEpochUpdate: %v", err)
		}
		k := abi_common.LastEpochUpdateKey()
		p.Put(contractStorageKey(types.PillarContract, k[:]), raw)
	}
	return p
}

// goZenonPillarEpochHistoryMarshal mirrors go-zenon's
// definition.PillarEpochHistoryMarshal field order and JSON tags.
type goZenonPillarEpochHistoryMarshal struct {
	Name                         string `json:"name"`
	Epoch                        uint64 `json:"epoch"`
	GiveBlockRewardPercentage    uint8  `json:"giveBlockRewardPercentage"`
	GiveDelegateRewardPercentage uint8  `json:"giveDelegateRewardPercentage"`
	ProducedBlockNum             int32  `json:"producedBlockNum"`
	ExpectedBlockNum             int32  `json:"expectedBlockNum"`
	Weight                       string `json:"weight"`
}

// goZenonPillarEpochHistoryList mirrors go-zenon's embedded.PillarEpochHistoryList.
type goZenonPillarEpochHistoryList struct {
	Count int64                               `json:"count"`
	List  []*goZenonPillarEpochHistoryMarshal `json:"list"`
}

// goZenonGetPillarEpochHistory is a line-by-line port of go-zenon dev
// PillarApi.GetPillarEpochHistory (rpc/api/embedded/pillar.go) after its
// parameter checks, over the fixture model. GetPillarEpochHistoryList(epoch)
// is modelled as every record of that epoch in name byte order (storage-key
// order), and the first record whose name matches wins.
func goZenonGetPillarEpochHistory(f *pehFixture, pillarName string, pageIndex, pageSize uint32) *goZenonPillarEpochHistoryList {
	lastEpoch := int64(-1)
	if f.lastEpoch != nil {
		lastEpoch = *f.lastEpoch
	}
	epoch := lastEpoch - int64(pageIndex)*int64(pageSize)
	result := &goZenonPillarEpochHistoryList{
		Count: lastEpoch + 1,
		List:  make([]*goZenonPillarEpochHistoryMarshal, 0, pageSize),
	}
	for i := 0; i < int(pageSize); i += 1 {
		if epoch < 0 {
			break
		}
		names := make([]string, 0, len(f.records[uint64(epoch)]))
		for n := range f.records[uint64(epoch)] {
			names = append(names, n)
		}
		slices.Sort(names)
		found := false
		for _, n := range names {
			if n == pillarName {
				r := f.records[uint64(epoch)][n]
				result.List = append(result.List, &goZenonPillarEpochHistoryMarshal{
					Name:                         n,
					Epoch:                        uint64(epoch),
					GiveBlockRewardPercentage:    r.giveBlock,
					GiveDelegateRewardPercentage: r.giveDelegate,
					ProducedBlockNum:             r.produced,
					ExpectedBlockNum:             r.expected,
					Weight:                       fmt.Sprint(r.weight),
				})
				found = true
				break
			}
		}
		if !found {
			result.List = append(result.List, &goZenonPillarEpochHistoryMarshal{
				Name:   pillarName,
				Epoch:  uint64(epoch),
				Weight: "0",
			})
		}
		epoch -= 1
	}
	return result
}

func pehRec(epoch uint64) pehRecord {
	return pehRecord{
		giveBlock:    uint8(epoch + 1),
		giveDelegate: uint8(epoch + 50),
		produced:     int32(epoch*10 + 1),
		expected:     int32(epoch*10 + 2),
		weight:       epoch*1_000_000 + 7,
	}
}

// newSparsePEHFixture builds a 10-epoch history (lastEpoch 9) where "Late"
// registered in epoch 4 and skipped epochs 6 and 8, alongside names that share
// a key prefix with it, a pillar present in every epoch, 40 filler pillars and
// a stray record beyond lastEpoch.
func newSparsePEHFixture() *pehFixture {
	last := int64(9)
	f := &pehFixture{lastEpoch: &last}
	for _, e := range []uint64{4, 5, 7, 9} {
		f.add(e, "Late", pehRec(e))
	}
	// Same-prefix names in the epochs Late skipped: a point lookup for "Late"
	// must not pick them up.
	f.add(6, "LateX", pehRec(100))
	f.add(8, "LateX", pehRec(101))
	f.add(3, "Lat", pehRec(102))
	for e := uint64(0); e <= 9; e++ {
		f.add(e, "Full", pehRec(200+e))
		for i := 0; i < 40; i++ {
			f.add(e, fmt.Sprintf("Filler%02d", i), pehRec(300+e))
		}
	}
	// A record past lastEpoch is never reachable through go-zenon's walk.
	f.add(12, "Late", pehRec(12))
	return f
}

type pehEnv struct {
	d     *rpc.Dispatcher
	probe *storageProbe
	close func()
}

// newPEHEnv serves f through a Backend whose pillar VmContexts are wrapped by
// a storage probe that forbids iterators: getPillarEpochHistory must only do
// exact-key reads.
func newPEHEnv(t *testing.T, f *pehFixture) *pehEnv {
	t.Helper()
	env := newRPCTestEnv(t, nil, f.patch(t))
	probe := newStorageProbe(t, &env.backend, false)
	srv := rpc.NewServer(rpc.DefaultConfig(), env.backend)
	return &pehEnv{d: srv.Dispatcher(), probe: probe, close: env.close}
}

func pehRequest(name string, pageIndex, pageSize uint64) []byte {
	nameJSON, _ := json.Marshal(name)
	return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"embedded.pillar.getPillarEpochHistory","params":[%s,%d,%d]}`, nameJSON, pageIndex, pageSize))
}

func callPEH(t *testing.T, d *rpc.Dispatcher, ctx context.Context, name string, pageIndex, pageSize uint64) (json.RawMessage, *rpc.RPCError) {
	t.Helper()
	raw, ok := d.HandlePayload(ctx, pehRequest(name, pageIndex, pageSize))
	if !ok {
		t.Fatalf("getPillarEpochHistory(%q,%d,%d): no response", name, pageIndex, pageSize)
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *rpc.RPCError   `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	return env.Result, env.Error
}

func pehMarkerKey() []byte {
	k := abi_common.LastEpochUpdateKey()
	return k[:]
}

// pehReads is the exact read sequence of one page: the lastEpochUpdate
// marker, then one exact [0x05] || le_u64(epoch) || name key per epoch.
func pehReads(name string, epochs []uint64) [][]byte {
	out := [][]byte{pehMarkerKey()}
	for _, e := range epochs {
		out = append(out, pillar.PillarEpochHistoryKey(e, name))
	}
	return out
}

// describeReads renders storage keys for failure messages.
func describeReads(reads [][]byte) []string {
	out := make([]string, 0, len(reads))
	for _, k := range reads {
		switch {
		case bytes.Equal(k, pehMarkerKey()):
			out = append(out, "lastEpochUpdate")
		case len(k) >= 9 && k[0] == pillar.PrefixPillarEpochHistory:
			out = append(out, fmt.Sprintf("epoch %d %q", binary.LittleEndian.Uint64(k[1:9]), k[9:]))
		default:
			out = append(out, fmt.Sprintf("%x", k))
		}
	}
	return out
}

// expectReads checks that the requests since the last check acquired views
// views and read exactly want, in order.
func (e *pehEnv) expectReads(t *testing.T, label string, views int, want [][]byte) {
	t.Helper()
	s := e.probe.take()
	if s.iters != 0 || s.views != views || !slices.EqualFunc(s.reads, want, bytes.Equal) {
		t.Fatalf("%s: views %d, iterators %d, reads %v; want views %d, no iterators, reads %v",
			label, s.views, s.iters, describeReads(s.reads), views, describeReads(want))
	}
}

func epochRange(hi, lo int) []uint64 {
	var out []uint64
	for e := hi; e >= lo; e-- {
		out = append(out, uint64(e))
	}
	return out
}

func decodePEH(t *testing.T, raw json.RawMessage) goZenonPillarEpochHistoryList {
	t.Helper()
	var out goZenonPillarEpochHistoryList
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

func listEpochs(l *goZenonPillarEpochHistoryList) []uint64 {
	var out []uint64
	for _, item := range l.List {
		out = append(out, item.Epoch)
	}
	return out
}

// TestPillarEpochHistoryGoZenonParityGrid compares the handler byte-for-byte
// with the go-zenon reference over a grid of names and page parameters on a
// sparse history, and checks that each page reads the marker plus exactly the
// epochs it returns.
func TestPillarEpochHistoryGoZenonParityGrid(t *testing.T) {
	f := newSparsePEHFixture()
	e := newPEHEnv(t, f)
	defer e.close()

	names := []string{"Late", "LateX", "Lat", "Full", "Filler07", "Unknown", "", strings.Repeat("n", 40)}
	pageIndexes := []uint64{0, 1, 2, 3, 4, 9, 10, 11, 1 << 22, 1<<32 - 1}
	pageSizes := []uint64{0, 1, 3, 4, 7, 10, 11, 1024}
	for _, name := range names {
		for _, pIdx := range pageIndexes {
			for _, pSize := range pageSizes {
				label := fmt.Sprintf("(%q,%d,%d)", name, pIdx, pSize)
				got, rpcErr := callPEH(t, e.d, context.Background(), name, pIdx, pSize)
				if rpcErr != nil {
					t.Fatalf("%s: unexpected error %v", label, rpcErr)
				}
				ref := goZenonGetPillarEpochHistory(f, name, uint32(pIdx), uint32(pSize))
				want, err := json.Marshal(ref)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(want) {
					t.Fatalf("%s diverges from go-zenon:\n got  %s\n want %s", label, got, want)
				}
				e.expectReads(t, label, 1, pehReads(name, listEpochs(ref)))
			}
		}
	}
}

// TestPillarEpochHistorySparseGolden pins hand-checked results for a pillar
// registered after epoch 0 with gaps, independently of the reference port.
func TestPillarEpochHistorySparseGolden(t *testing.T) {
	f := newSparsePEHFixture()
	e := newPEHEnv(t, f)
	defer e.close()

	type want struct {
		epochs []uint64
		real   []uint64 // epochs that carry Late's stored record
	}
	cases := []struct {
		pIdx, pSize uint64
		want        want
	}{
		{0, 10, want{epochRange(9, 0), []uint64{9, 7, 5, 4}}},
		{0, 1024, want{epochRange(9, 0), []uint64{9, 7, 5, 4}}},
		{1, 4, want{epochRange(5, 2), []uint64{5, 4}}},
		{2, 4, want{epochRange(1, 0), nil}}, // partial last page
		{3, 4, want{nil, nil}},              // past epoch 0
		{0, 0, want{nil, nil}},
		{1 << 22, 1024, want{nil, nil}},   // go-zenon master wraps this to page 0
		{1<<32 - 1, 1024, want{nil, nil}}, // largest anchor
	}
	for _, tc := range cases {
		label := fmt.Sprintf("(Late,%d,%d)", tc.pIdx, tc.pSize)
		raw, rpcErr := callPEH(t, e.d, context.Background(), "Late", tc.pIdx, tc.pSize)
		if rpcErr != nil {
			t.Fatalf("%s: %v", label, rpcErr)
		}
		if len(tc.want.epochs) == 0 && !strings.HasSuffix(string(raw), `"list":[]}`) {
			t.Fatalf("%s = %s, want an empty list, not null", label, raw)
		}
		got := decodePEH(t, raw)
		if got.Count != 10 {
			t.Fatalf("%s count = %d, want lastEpoch+1 = 10", label, got.Count)
		}
		for _, item := range got.List {
			if item.Name != "Late" {
				t.Fatalf("%s entry name = %q", label, item.Name)
			}
			r, isReal := pehRecord{}, slices.Contains(tc.want.real, item.Epoch)
			if isReal {
				r = pehRec(item.Epoch)
			}
			wantItem := goZenonPillarEpochHistoryMarshal{
				Name:                         "Late",
				Epoch:                        item.Epoch,
				GiveBlockRewardPercentage:    r.giveBlock,
				GiveDelegateRewardPercentage: r.giveDelegate,
				ProducedBlockNum:             r.produced,
				ExpectedBlockNum:             r.expected,
				Weight:                       fmt.Sprint(r.weight),
			}
			if *item != wantItem {
				t.Fatalf("%s epoch %d = %+v, want %+v", label, item.Epoch, *item, wantItem)
			}
		}
		if gotEpochs := listEpochs(&got); !slices.Equal(gotEpochs, tc.want.epochs) {
			t.Fatalf("%s epochs = %v, want %v", label, gotEpochs, tc.want.epochs)
		}
		e.expectReads(t, label, 1, pehReads("Late", tc.want.epochs))
	}

	// An unknown pillar gets zero entries under the requested name.
	raw, rpcErr := callPEH(t, e.d, context.Background(), "Nobody", 0, 3)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	const zero = `"giveBlockRewardPercentage":0,"giveDelegateRewardPercentage":0,"producedBlockNum":0,"expectedBlockNum":0,"weight":"0"}`
	wantRaw := `{"count":10,"list":[` +
		`{"name":"Nobody","epoch":9,` + zero + `,` +
		`{"name":"Nobody","epoch":8,` + zero + `,` +
		`{"name":"Nobody","epoch":7,` + zero + `]}`
	if string(raw) != wantRaw {
		t.Fatalf("unknown pillar = %s, want %s", raw, wantRaw)
	}
	e.expectReads(t, "(Nobody,0,3)", 1, pehReads("Nobody", epochRange(9, 7)))
}

// TestPillarEpochHistoryLastEpochEdges covers the contract before its first
// epoch update (go-zenon reads lastEpoch -1), right after epoch 0, the
// largest marker and malformed negative markers.
func TestPillarEpochHistoryLastEpochEdges(t *testing.T) {
	t.Run("no lastEpochUpdate", func(t *testing.T) {
		f := &pehFixture{}
		// Records exist, but go-zenon never reads them without an epoch update.
		f.add(0, "Alpha", pehRec(0))
		f.add(3, "Alpha", pehRec(3))
		e := newPEHEnv(t, f)
		defer e.close()
		for _, pIdx := range []uint64{0, 1, 1<<32 - 1} {
			for _, pSize := range []uint64{0, 1, 1024} {
				label := fmt.Sprintf("(Alpha,%d,%d)", pIdx, pSize)
				raw, rpcErr := callPEH(t, e.d, context.Background(), "Alpha", pIdx, pSize)
				if rpcErr != nil || string(raw) != `{"count":0,"list":[]}` {
					t.Fatalf("%s = (%s, %v), want {\"count\":0,\"list\":[]}", label, raw, rpcErr)
				}
				// Only the marker is read.
				e.expectReads(t, label, 1, pehReads("Alpha", nil))
			}
		}
	})

	t.Run("lastEpoch 0", func(t *testing.T) {
		zeroEpoch := int64(0)
		f := &pehFixture{lastEpoch: &zeroEpoch}
		f.add(0, "Alpha", pehRec(0))
		f.add(1, "Alpha", pehRec(1)) // beyond lastEpoch
		e := newPEHEnv(t, f)
		defer e.close()
		for _, tc := range []struct {
			pIdx, pSize uint64
			wantLen     int
		}{
			{0, 1, 1}, {0, 1024, 1}, {1, 1, 0}, {1, 1024, 0}, {0, 0, 0}, {1<<32 - 1, 1024, 0},
		} {
			label := fmt.Sprintf("(Alpha,%d,%d)", tc.pIdx, tc.pSize)
			raw, rpcErr := callPEH(t, e.d, context.Background(), "Alpha", tc.pIdx, tc.pSize)
			if rpcErr != nil {
				t.Fatal(rpcErr)
			}
			want, _ := json.Marshal(goZenonGetPillarEpochHistory(f, "Alpha", uint32(tc.pIdx), uint32(tc.pSize)))
			if string(raw) != string(want) {
				t.Fatalf("%s = %s, want %s", label, raw, want)
			}
			got := decodePEH(t, raw)
			if got.Count != 1 || len(got.List) != tc.wantLen {
				t.Fatalf("%s = %s, want count 1 and %d entries", label, raw, tc.wantLen)
			}
			if tc.wantLen == 1 && (got.List[0].Epoch != 0 || got.List[0].ProducedBlockNum != pehRec(0).produced) {
				t.Fatalf("%s = %s, want the epoch-0 record", label, raw)
			}
			e.expectReads(t, label, 1, pehReads("Alpha", epochRange(tc.wantLen-1, 0)))
		}
	})

	// LastEpoch math.MaxInt64: the first page must start at math.MaxInt64
	// itself. An epoch+1 computed in int64 wraps to math.MinInt64 there and
	// would drop that row. count is lastEpoch+1 computed as go-zenon does, so
	// it wraps to math.MinInt64.
	t.Run("lastEpoch MaxInt64", func(t *testing.T) {
		const top = uint64(math.MaxInt64)
		last := int64(math.MaxInt64)
		f := &pehFixture{lastEpoch: &last}
		f.add(top, "Alpha", pehRec(1))
		f.add(top-1, "Alpha", pehRec(2))
		e := newPEHEnv(t, f)
		defer e.close()

		row := func(epoch uint64, r pehRecord) string {
			return fmt.Sprintf(`{"name":"Alpha","epoch":%d,"giveBlockRewardPercentage":%d,"giveDelegateRewardPercentage":%d,"producedBlockNum":%d,"expectedBlockNum":%d,"weight":"%d"}`,
				epoch, r.giveBlock, r.giveDelegate, r.produced, r.expected, r.weight)
		}
		golden := map[uint64]string{
			1: `{"count":-9223372036854775808,"list":[` + row(top, pehRec(1)) + `]}`,
			2: `{"count":-9223372036854775808,"list":[` + row(top, pehRec(1)) + `,` + row(top-1, pehRec(2)) + `]}`,
		}
		for _, tc := range []struct {
			pIdx, pSize uint64
			epochs      []uint64
		}{
			{0, 1, []uint64{top}},
			{0, 2, []uint64{top, top - 1}},
			{1, 1, []uint64{top - 1}},
			{1, 2, []uint64{top - 2, top - 3}},
			{0, 0, nil},
			{1<<32 - 1, 3, []uint64{top - (1<<32-1)*3, top - (1<<32-1)*3 - 1, top - (1<<32-1)*3 - 2}},
		} {
			label := fmt.Sprintf("(Alpha,%d,%d)", tc.pIdx, tc.pSize)
			raw, rpcErr := callPEH(t, e.d, context.Background(), "Alpha", tc.pIdx, tc.pSize)
			if rpcErr != nil {
				t.Fatalf("%s: %v", label, rpcErr)
			}
			if g, ok := golden[tc.pSize]; ok && tc.pIdx == 0 && string(raw) != g {
				t.Fatalf("%s = %s, want %s", label, raw, g)
			}
			ref := goZenonGetPillarEpochHistory(f, "Alpha", uint32(tc.pIdx), uint32(tc.pSize))
			want, _ := json.Marshal(ref)
			if string(raw) != string(want) {
				t.Fatalf("%s diverges from go-zenon:\n got  %s\n want %s", label, raw, want)
			}
			got := decodePEH(t, raw)
			if got.Count != math.MinInt64 || !slices.Equal(listEpochs(&got), tc.epochs) {
				t.Fatalf("%s = %s, want count %d and epochs %v", label, raw, int64(math.MinInt64), tc.epochs)
			}
			e.expectReads(t, label, 1, pehReads("Alpha", tc.epochs))
		}
	})

	// The contract only ever stores LastEpoch >= 0; -1 is how a missing
	// marker reads. Any other negative marker is malformed state. v1 returns
	// count LastEpoch+1 and an empty page without reading any epoch. go-zenon
	// returns the same unless LastEpoch - pageIndex*pageSize wraps below
	// math.MinInt64, where it walks zero-filled epochs near math.MaxInt64.
	t.Run("malformed negative markers", func(t *testing.T) {
		for _, last := range []int64{-1, -2, -1000, math.MinInt64 + 1, math.MinInt64} {
			f := &pehFixture{lastEpoch: &last}
			f.add(0, "Alpha", pehRec(0))
			e := newPEHEnv(t, f)
			for _, tc := range []struct{ pIdx, pSize uint64 }{
				{0, 0}, {0, 1}, {0, 1024}, {1, 1}, {2, 1}, {1<<32 - 1, 1024},
			} {
				label := fmt.Sprintf("lastEpoch %d (Alpha,%d,%d)", last, tc.pIdx, tc.pSize)
				raw, rpcErr := callPEH(t, e.d, context.Background(), "Alpha", tc.pIdx, tc.pSize)
				if rpcErr != nil {
					t.Fatalf("%s: %v", label, rpcErr)
				}
				wantRaw := fmt.Sprintf(`{"count":%d,"list":[]}`, last+1)
				if string(raw) != wantRaw {
					t.Fatalf("%s = %s, want %s", label, raw, wantRaw)
				}
				e.expectReads(t, label, 1, pehReads("Alpha", nil))

				ref := goZenonGetPillarEpochHistory(f, "Alpha", uint32(tc.pIdx), uint32(tc.pSize))
				goZenonWraps := last < math.MinInt64+int64(tc.pIdx)*int64(tc.pSize)
				if !goZenonWraps {
					if want, _ := json.Marshal(ref); string(raw) != string(want) {
						t.Fatalf("%s diverges from go-zenon:\n got  %s\n want %s", label, raw, want)
					}
				} else if len(ref.List) == 0 || ref.List[0].Epoch <= math.MaxInt64-(1<<42) {
					// Documented divergence: confirm the reference really wraps.
					t.Fatalf("%s: go-zenon reference did not wrap: %+v", label, ref)
				}
			}
			e.close()
		}
	})
}

// TestPillarEpochHistoryParamValidation checks the bounds and go-zenon dev's
// check order (pageSize before name length).
func TestPillarEpochHistoryParamValidation(t *testing.T) {
	f := newSparsePEHFixture()
	e := newPEHEnv(t, f)
	defer e.close()

	// The messages below are v1's existing -32000 texts for these bounds
	// (decodePageParams and MaxPillarNameLen); go-zenon dev words them
	// differently. What must match go-zenon dev is the error code and which
	// check fires first.
	cases := []struct {
		label   string
		name    string
		pSize   uint64
		wantMsg string
	}{
		{"pageSize 1025", "Late", 1025, "pageSize 1025 exceeds max 1024"},
		{"name 41 bytes", strings.Repeat("a", 41), 10, "pillar name exceeds 40 bytes"},
		{"both invalid: pageSize wins", strings.Repeat("a", 41), 1025, "pageSize 1025 exceeds max 1024"},
	}
	for _, tc := range cases {
		_, rpcErr := callPEH(t, e.d, context.Background(), tc.name, 0, tc.pSize)
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != tc.wantMsg {
			t.Fatalf("%s: got %v, want -32000 %q", tc.label, rpcErr, tc.wantMsg)
		}
		// Rejected before the view is acquired.
		e.expectReads(t, tc.label, 0, nil)
	}

	// 40 bytes is the longest accepted name.
	name40 := strings.Repeat("a", 40)
	if raw, rpcErr := callPEH(t, e.d, context.Background(), name40, 0, 2); rpcErr != nil || decodePEH(t, raw).Count != 10 {
		t.Fatalf("40-byte name = (%s, %v)", raw, rpcErr)
	}
	e.expectReads(t, "40-byte name", 1, pehReads(name40, epochRange(9, 8)))
}

// TestPillarEpochHistoryBoundedReads checks that a page costs one marker read
// plus exactly one exact-key read per returned epoch, and never an iterator
// scan, no matter how many records are stored.
func TestPillarEpochHistoryBoundedReads(t *testing.T) {
	f := newSparsePEHFixture()
	// 1,000 more epochs of history for 40 pillars past what the walk reaches.
	last := int64(1009)
	f.lastEpoch = &last
	for ep := uint64(10); ep <= 1009; ep++ {
		for i := 0; i < 40; i++ {
			f.add(ep, fmt.Sprintf("Filler%02d", i), pehRec(ep))
		}
	}
	e := newPEHEnv(t, f)
	defer e.close()

	cases := []struct {
		pIdx, pSize uint64
		want        []uint64
	}{
		{0, 3, epochRange(1009, 1007)},
		{335, 3, epochRange(4, 2)},
		{336, 3, epochRange(1, 0)},
		{337, 3, nil},
		{0, 1024, epochRange(1009, 0)},
		{1, 1024, nil},
		{1 << 22, 1024, nil},
		{1<<32 - 1, 1024, nil},
		{0, 0, nil},
	}
	for _, tc := range cases {
		label := fmt.Sprintf("(Late,%d,%d)", tc.pIdx, tc.pSize)
		raw, rpcErr := callPEH(t, e.d, context.Background(), "Late", tc.pIdx, tc.pSize)
		if rpcErr != nil {
			t.Fatalf("%s: %v", label, rpcErr)
		}
		if n := len(decodePEH(t, raw).List); n != len(tc.want) {
			t.Fatalf("%s returned %d entries, want %d", label, n, len(tc.want))
		}
		e.expectReads(t, label, 1, pehReads("Late", tc.want))
	}
}

// TestPillarEpochHistoryCancellation checks that a canceled or expired request
// context fails without touching storage, even for pages that would be empty,
// and that cancellation stops the per-epoch walk.
func TestPillarEpochHistoryCancellation(t *testing.T) {
	f := newSparsePEHFixture()
	e := newPEHEnv(t, f)
	defer e.close()

	canceled := func() context.Context {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}

	t.Run("canceled before the call", func(t *testing.T) {
		_, rpcErr := callPEH(t, e.d, canceled(), "Late", 0, 1024)
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != context.Canceled.Error() {
			t.Fatalf("got %v, want -32000 %q", rpcErr, context.Canceled)
		}
		e.expectReads(t, "canceled", 0, nil)
	})

	t.Run("deadline already passed", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		_, rpcErr := callPEH(t, e.d, ctx, "Late", 0, 1024)
		if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != context.DeadlineExceeded.Error() {
			t.Fatalf("got %v, want -32000 %q", rpcErr, context.DeadlineExceeded)
		}
		e.expectReads(t, "expired", 0, nil)
	})

	// These pages never enter the per-epoch walk. A canceled request must
	// still fail with ctx.Err() and acquire no view, instead of returning an
	// empty success page.
	t.Run("canceled, empty pages", func(t *testing.T) {
		noMarker := &pehFixture{}
		noMarker.add(0, "Late", pehRec(0))
		e2 := newPEHEnv(t, noMarker)
		defer e2.close()

		for _, tc := range []struct {
			label       string
			env         *pehEnv
			pIdx, pSize uint64
			liveRaw     string
		}{
			{"pageSize 0", e, 0, 0, `{"count":10,"list":[]}`},
			{"page past epoch 0", e, 3, 4, `{"count":10,"list":[]}`},
			{"largest pageIndex", e, 1<<32 - 1, 1024, `{"count":10,"list":[]}`},
			{"no lastEpochUpdate", e2, 0, 1024, `{"count":0,"list":[]}`},
			{"no lastEpochUpdate, pageSize 0", e2, 0, 0, `{"count":0,"list":[]}`},
		} {
			// A live request gets an empty page from one marker read...
			raw, rpcErr := callPEH(t, tc.env.d, context.Background(), "Late", tc.pIdx, tc.pSize)
			if rpcErr != nil || string(raw) != tc.liveRaw {
				t.Fatalf("%s live = (%s, %v), want %s", tc.label, raw, rpcErr, tc.liveRaw)
			}
			tc.env.expectReads(t, tc.label+" live", 1, pehReads("Late", nil))

			// ...a canceled one gets ctx.Err() and reads nothing.
			raw, rpcErr = callPEH(t, tc.env.d, canceled(), "Late", tc.pIdx, tc.pSize)
			if rpcErr == nil || rpcErr.Code != rpc.ErrCodeDefault || rpcErr.Message != context.Canceled.Error() {
				t.Fatalf("%s canceled = (%s, %v), want -32000 %q", tc.label, raw, rpcErr, context.Canceled)
			}
			tc.env.expectReads(t, tc.label+" canceled", 0, nil)
		}
	})

	t.Run("canceled mid-page", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// Read 1 is the marker; reads 2-4 are epochs 9, 8 and 7.
		e.probe.setOnRead(func(n int) {
			if n == 4 {
				cancel()
			}
		})
		defer e.probe.setOnRead(nil)
		_, rpcErr := callPEH(t, e.d, ctx, "Late", 0, 1024)
		if rpcErr == nil || rpcErr.Message != context.Canceled.Error() {
			t.Fatalf("got %v, want %q", rpcErr, context.Canceled)
		}
		// Cancel lands during the epoch-7 read; the walk stops before epoch 6.
		e.expectReads(t, "canceled mid-page", 1, pehReads("Late", epochRange(9, 7)))
	})

	t.Run("live context unaffected", func(t *testing.T) {
		raw, rpcErr := callPEH(t, e.d, context.Background(), "Late", 0, 1024)
		if rpcErr != nil || len(decodePEH(t, raw).List) != 10 {
			t.Fatalf("got (%s, %v), want 10 entries", raw, rpcErr)
		}
		e.expectReads(t, "live", 1, pehReads("Late", epochRange(9, 0)))
	})
}
