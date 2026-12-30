package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// LUP-202 (#65): decodeParams must reject an oversized params array without
// materializing every element, and must keep returning exactly what the
// original decode-everything implementation returned.

// legacyDecodeParams is decodeParams as it was before LUP-202, kept verbatim as
// the reference for the differential tests.
func legacyDecodeParams(raw json.RawMessage, minCount, maxCount int) ([]json.RawMessage, error) {
	if isJSONNull(raw) {
		if minCount > 0 {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("too few arguments, want at least %d", minCount)}
		}
		return nil, nil
	}
	var params []json.RawMessage
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid params: expected JSON array"}
	}
	if len(params) < minCount {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("too few arguments, want at least %d", minCount)}
	}
	if maxCount >= 0 && len(params) > maxCount {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("too many arguments, want at most %d", maxCount)}
	}
	return params, nil
}

// decodeParamsBounds lists every (minCount, maxCount) pair the RPC handlers
// pass, plus an unbounded maximum and an inverted pair, which no handler uses
// but which must still behave as before.
var decodeParamsBounds = [][2]int{
	{0, 0}, {0, 1}, {1, 1}, {1, 2}, {2, 2}, {3, 3}, {5, 5},
	{0, -1}, {2, -1}, {3, 1},
}

// decodeParamsExtremeBounds are count bounds at the limits of int. No handler
// passes them, but they must neither panic nor change the result.
var decodeParamsExtremeBounds = [][2]int{
	{0, math.MaxInt}, {math.MaxInt, 0}, {math.MaxInt, math.MaxInt},
	{math.MaxInt, -1}, {math.MinInt, 0}, {math.MinInt, math.MaxInt}, {-1, -1},
}

// zeroArray returns a JSON array of n zeros.
func zeroArray(n int) []byte {
	if n == 0 {
		return []byte("[]")
	}
	return []byte("[" + strings.Repeat("0,", n-1) + "0]")
}

// oversizedZeroArray returns the largest `[0,0,…,0]` that fits in size bytes.
func oversizedZeroArray(size int) []byte {
	return zeroArray((size - 1) / 2)
}

func nested(depth int) string {
	return strings.Repeat("[", depth) + strings.Repeat("]", depth)
}

// decodeParamsCorpus covers null and empty params, non-arrays, malformed JSON,
// trailing tokens, element boundaries hidden in strings and nesting, the
// encoding/json depth limit, and malformed content after the count bound,
// where only a full syntax check keeps the legacy error message.
var decodeParamsCorpus = []string{
	"", " ", "\t\r\n", "null", " null\n", "nul", "nulll", "null x", "null null", "\vnull",
	"{}", `{"a":1}`, `"str"`, `""`, "0", "-1.5e3", "true", "false", `"[1]"`,
	"[", "]", "[]", " [ ] ", "[[]]", "[{}]", "[null]", "[null,null]", "[ null , 1 ]",
	"[1,]", "[,1]", "[1 2]", "[1,,2]", "[1:2]", "[1}", "{1]",
	"[1]x", "[1] [2]", "[1],", "[1]]", "[[1]", "[1]\x00", "\xef\xbb\xbf[1]", "[1]\v", "\v[1]",
	"[01]", "[1.]", "[.5]", "[-]", "[+1]", "[1e]", "[0x10]", "[NaN]", "[Infinity]", "[tru]", "[True]",
	`["a,]\"\\", {"k":"]","[":[1,{"x":"}"}]}, [[["]"]]], -0.0e+1]`,
	"\n[ 1 ,\t\"two\" , [3] ,{\"4\":4} ]\r\n",
	"[\"\xff\xfe\"]", "[\"a\x01b\"]", `["é😀"]`, `["\u12"]`, `["\x"]`,
	"[1e400]", "[123456789012345678901234567890]",
	"[0,0,0,0,0,0,0,0,x]", "[0,0,0,0,0,0,0,0", "[0,0,0,0,0,0,0,0] garbage", "[0,0,0,0,0,0,0,0]]",
	`[0,0,0,0,0,0,0,0,"unterminated]`, "[0,0,0,0,0,0,0,0,{]",
	"[" + nested(9999) + "]", "[" + nested(10000) + "]",
	"[0," + nested(9999) + "]", "[0,0,0,0,0,0," + nested(10000) + "]",
}

func init() {
	for n := 0; n <= 8; n++ {
		decodeParamsCorpus = append(decodeParamsCorpus,
			string(zeroArray(n)),
			strings.ReplaceAll(string(zeroArray(n)), "0", ` "0" `),
			strings.ReplaceAll(string(zeroArray(n)), "0", `{"a":[0,"]"]}`))
	}
}

// checkDecodeParamsParity fails if decodeParams and legacyDecodeParams differ
// on raw for any bound pair: params (contents and nil-ness), error code or
// error message.
func checkDecodeParamsParity(t *testing.T, raw []byte) {
	t.Helper()
	for _, bounds := range [][][2]int{decodeParamsBounds, decodeParamsExtremeBounds} {
		for _, b := range bounds {
			gotP, gotErr := decodeParams(raw, b[0], b[1])
			wantP, wantErr := legacyDecodeParams(raw, b[0], b[1])
			if !reflect.DeepEqual(gotErr, wantErr) {
				t.Fatalf("decodeParams(%.80q, %d, %d) error = %v, legacy = %v", raw, b[0], b[1], gotErr, wantErr)
			}
			if !reflect.DeepEqual(gotP, wantP) {
				t.Fatalf("decodeParams(%.80q, %d, %d) = %q, legacy = %q", raw, b[0], b[1], gotP, wantP)
			}
		}
	}
}

func TestDecodeParamsMatchesLegacyOnCorpus(t *testing.T) {
	for _, raw := range decodeParamsCorpus {
		checkDecodeParamsParity(t, []byte(raw))
	}
	checkDecodeParamsParity(t, nil)
}

// The returned params must not alias the caller's buffer, as before.
func TestDecodeParamsCopiesElements(t *testing.T) {
	raw := []byte(`[ "abc" , {"k":[1,2]} ]`)
	params, err := decodeParams(raw, 2, 2)
	if err != nil {
		t.Fatalf("decodeParams: %v", err)
	}
	want := []json.RawMessage{json.RawMessage(`"abc"`), json.RawMessage(`{"k":[1,2]}`)}
	if !reflect.DeepEqual(params, want) {
		t.Fatalf("decodeParams = %q, want %q", params, want)
	}
	for i := range raw {
		raw[i] = 'X'
	}
	if !reflect.DeepEqual(params, want) {
		t.Fatalf("params changed with the request buffer: %q", params)
	}
}

func TestDecodeParamsCountBoundaries(t *testing.T) {
	tooFew := func(n int) string { return fmt.Sprintf("too few arguments, want at least %d", n) }
	tooMany := func(n int) string { return fmt.Sprintf("too many arguments, want at most %d", n) }
	for _, b := range decodeParamsBounds {
		minCount, maxCount := b[0], b[1]
		if maxCount >= 0 && minCount > maxCount {
			continue // inverted pair: covered by the legacy differential
		}
		top := max(minCount, maxCount) + 2
		for n := 0; n <= top; n++ {
			params, err := decodeParams(zeroArray(n), minCount, maxCount)
			var want string
			switch {
			case n < minCount:
				want = tooFew(minCount)
			case maxCount >= 0 && n > maxCount:
				want = tooMany(maxCount)
			}
			if want == "" {
				if err != nil || len(params) != n {
					t.Fatalf("(%d,%d) with %d args: params=%q err=%v, want %d args", minCount, maxCount, n, params, err, n)
				}
				continue
			}
			rpcErr, ok := err.(*RPCError)
			if !ok || rpcErr.Code != ErrCodeInvalidParams || rpcErr.Message != want || params != nil {
				t.Fatalf("(%d,%d) with %d args: params=%q err=%v, want -32602 %q", minCount, maxCount, n, params, err, want)
			}
		}
	}
}

func TestDecodeParamsNullEmptyNonArrayMalformedTrailing(t *testing.T) {
	const notArray = "invalid params: expected JSON array"
	cases := []struct {
		raw      string
		min, max int
		want     string // "" = success with no params
	}{
		{"", 0, 1, ""},
		{"null", 0, 1, ""},
		{" null ", 0, 0, ""},
		{"null", 1, 1, "too few arguments, want at least 1"},
		{"", 2, 2, "too few arguments, want at least 2"},
		{"[]", 0, 1, ""},
		{"[]", 1, 1, "too few arguments, want at least 1"},
		{"{}", 0, 1, notArray},
		{`"x"`, 1, 1, notArray},
		{"7", 1, 1, notArray},
		{"true", 1, 1, notArray},
		{"[1,", 1, 1, notArray},
		{"[1 2]", 2, 2, notArray},
		{"[1]x", 1, 1, notArray},
		{"[1] [2]", 1, 1, notArray},
		{"null x", 0, 1, notArray},
		// Malformed or trailing content after the count bound still reports
		// the syntax error, as the full decode did, not "too many".
		{"[0,0,0,x]", 0, 1, notArray},
		{"[0,0,0] x", 0, 1, notArray},
		{"[0,0,0", 0, 1, notArray},
		{"[0,0,0," + nested(10001) + "]", 0, 1, notArray},
	}
	for _, tc := range cases {
		params, err := decodeParams(json.RawMessage(tc.raw), tc.min, tc.max)
		if tc.want == "" {
			if err != nil || len(params) != 0 {
				t.Fatalf("decodeParams(%q, %d, %d) = %q, %v; want no params", tc.raw, tc.min, tc.max, params, err)
			}
			continue
		}
		rpcErr, ok := err.(*RPCError)
		if !ok || rpcErr.Code != ErrCodeInvalidParams || rpcErr.Message != tc.want || params != nil {
			t.Fatalf("decodeParams(%q, %d, %d) = %q, %v; want -32602 %q", tc.raw, tc.min, tc.max, params, err, tc.want)
		}
	}
}

// Count bounds at the limits of int must not panic when sizing the result, and
// `[]` must still come back as a non-nil empty slice, as json.Unmarshal
// returned it.
func TestDecodeParamsExtremeCountBounds(t *testing.T) {
	tooFew := fmt.Sprintf("too few arguments, want at least %d", math.MaxInt)
	cases := []struct {
		raw      string
		min, max int
		wantN    int
		wantErr  string
	}{
		{"[]", 0, math.MaxInt, 0, ""},
		{"[]", math.MaxInt, 0, 0, tooFew},
		{"[]", math.MaxInt, math.MaxInt, 0, tooFew},
		{"[]", math.MinInt, 0, 0, ""},
		{"[1,2,3]", 0, math.MaxInt, 3, ""},
		{"[1,2,3]", math.MaxInt, 0, 0, tooFew},
		{"[1,2,3]", math.MinInt, math.MaxInt, 3, ""},
		{"[" + strings.Repeat("0,", 99) + "0]", 0, math.MaxInt, 100, ""},
	}
	for _, tc := range cases {
		params, err := decodeParams(json.RawMessage(tc.raw), tc.min, tc.max)
		if tc.wantErr != "" {
			rpcErr, ok := err.(*RPCError)
			if !ok || rpcErr.Code != ErrCodeInvalidParams || rpcErr.Message != tc.wantErr || params != nil {
				t.Fatalf("decodeParams(%.20q, %d, %d) = %q, %v; want -32602 %q", tc.raw, tc.min, tc.max, params, err, tc.wantErr)
			}
			continue
		}
		if err != nil || params == nil || len(params) != tc.wantN {
			t.Fatalf("decodeParams(%.20q, %d, %d) = %#v, %v; want %d non-nil params", tc.raw, tc.min, tc.max, params, err, tc.wantN)
		}
	}

	for _, limit := range []int{math.MaxInt, -1, 0} {
		elems, over, err := splitJSONArray([]byte("[]"), limit)
		if err != nil || over || elems == nil || len(elems) != 0 {
			t.Fatalf("splitJSONArray(`[]`, %d) = %#v, %v, %v; want non-nil empty", limit, elems, over, err)
		}
	}
}

// minAllocBytes returns the fewest bytes the process allocated during any of
// runs calls of measured, after one unmeasured call of warm.
//
// warm must take the same code path as measured, on an input small enough to
// be cheap. The runtime.GC below empties every sync.Pool, and the first use of
// a pool after that allocates a fresh per-P array of 128 bytes per P: 32 KiB
// per pool at GOMAXPROCS=256, and this path uses at least json's scanner pool
// and fmt's printer pool. warm pays for those refills so measured is not
// charged for them. A GC between measured calls can empty the pools again,
// which is why the minimum is taken. A copy of the payload, or an allocation
// per element, happens on every call, so it still shows in the minimum.
func minAllocBytes(runs int, warm, measured func()) uint64 {
	runtime.GC()
	warm()
	best := uint64(math.MaxUint64)
	var before, after runtime.MemStats
	for range runs {
		runtime.ReadMemStats(&before)
		measured()
		runtime.ReadMemStats(&after)
		best = min(best, after.TotalAlloc-before.TotalAlloc)
	}
	return best
}

// decodeParamsAllocCeiling bounds what decodeParams may allocate for a
// rejected array of any size. It is far below every payload in these tests,
// so one copy of the payload, or one allocation per element, exceeds it.
const decodeParamsAllocCeiling = 64 << 10

// Before LUP-202 a 15 MiB `[0,0,…]` (the WebSocket frame cap) allocated about
// 976 MiB, one RawMessage per element, before returning "too many arguments".
func TestDecodeParamsOversizedArrayBoundedAlloc(t *testing.T) {
	raw := oversizedZeroArray(MaxWSFrameSize)
	const want = "too many arguments, want at most 1"
	check := func(err error) {
		t.Helper()
		if rpcErr, ok := err.(*RPCError); !ok || rpcErr.Code != ErrCodeInvalidParams || rpcErr.Message != want {
			t.Fatalf("decodeParams(oversized array, 0, 1) = %v, want -32602 %q", err, want)
		}
	}
	var err error
	got := minAllocBytes(2,
		func() { _, err := decodeParams(zeroArray(3), 0, 1); check(err) },
		func() { _, err = decodeParams(raw, 0, 1) })
	check(err)
	if got > decodeParamsAllocCeiling {
		t.Fatalf("decodeParams(%d-byte array, 0, 1) allocated %d bytes, want <= %d (legacy: ~976 MiB)", len(raw), got, decodeParamsAllocCeiling)
	}
	t.Logf("%d-byte oversized params: %d bytes allocated", len(raw), got)
}

// A large argument that is within bounds costs one copy of itself. A large
// argument in an array rejected as too long, or as too short, costs no copy.
func TestDecodeParamsLargeArgumentAlloc(t *testing.T) {
	big := `"` + strings.Repeat("a", 4<<20) + `"`
	const tooMany1 = "too many arguments, want at most 1"
	const tooFew2 = "too few arguments, want at least 2"
	cases := []struct {
		name               string
		small, raw         string
		minCount, maxCount int
		wantErr            string
		minAlloc, maxAlloc uint64
	}{
		{"in bounds", `["a"]`, "[" + big + "]", 1, 1, "", uint64(len(big)), uint64(len(big)) + decodeParamsAllocCeiling},
		{"too many", `["a",0]`, "[" + big + ",0]", 1, 1, tooMany1, 0, decodeParamsAllocCeiling},
		{"too few", `["a"]`, "[" + big + "]", 2, 2, tooFew2, 0, decodeParamsAllocCeiling},
		{"too few, unbounded", `["a"]`, "[" + big + "]", 2, -1, tooFew2, 0, decodeParamsAllocCeiling},
	}
	for _, tc := range cases {
		check := func(params []json.RawMessage, err error) {
			t.Helper()
			if tc.wantErr == "" {
				if err != nil || len(params) != 1 {
					t.Fatalf("%s: decodeParams = %d params, %v; want 1 param", tc.name, len(params), err)
				}
				return
			}
			if rpcErr, ok := err.(*RPCError); !ok || rpcErr.Code != ErrCodeInvalidParams || rpcErr.Message != tc.wantErr || params != nil {
				t.Fatalf("%s: decodeParams = %d params, %v; want -32602 %q", tc.name, len(params), err, tc.wantErr)
			}
		}
		raw := []byte(tc.raw)
		var params []json.RawMessage
		var err error
		got := minAllocBytes(2,
			func() { check(decodeParams([]byte(tc.small), tc.minCount, tc.maxCount)) },
			func() { params, err = decodeParams(raw, tc.minCount, tc.maxCount) })
		check(params, err)
		if got < tc.minAlloc || got > tc.maxAlloc {
			t.Fatalf("%s: decodeParams([%d-byte string ...], %d, %d) allocated %d bytes, want %d..%d", tc.name, len(big), tc.minCount, tc.maxCount, got, tc.minAlloc, tc.maxAlloc)
		}
	}
}

// The full request path, as a WebSocket frame would take it: the envelope
// decode keeps its own copy of params, and decodeParams must add almost
// nothing on top of that.
func TestHandlePayloadOversizedParamsBoundedAlloc(t *testing.T) {
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	d.RegisterMethod("test.oneArg", func(_ context.Context, raw json.RawMessage) (any, error) {
		if _, err := decodeParams(raw, 0, 1); err != nil {
			return nil, err
		}
		return "ok", nil
	})
	request := func(params []byte) []byte {
		return fmt.Appendf(nil, `{"jsonrpc":"2.0","id":1,"method":"test.oneArg","params":%s}`, params)
	}
	payload := request(oversizedZeroArray(MaxWSFrameSize - len(request(nil))))
	if len(payload) > MaxWSFrameSize {
		t.Fatalf("request is %d bytes, want <= %d", len(payload), MaxWSFrameSize)
	}

	const want = `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"too many arguments, want at most 1"}}`
	check := func(resp []byte, ok bool) {
		t.Helper()
		if !ok || string(resp) != want {
			t.Fatalf("HandlePayload(oversized params) = %s, want %s", resp, want)
		}
	}
	var resp []byte
	var ok bool
	delta := minAllocBytes(1,
		func() { check(d.HandlePayload(context.Background(), request(zeroArray(3)))) },
		func() { resp, ok = d.HandlePayload(context.Background(), payload) })
	check(resp, ok)
	if limit := uint64(len(payload)) + 1<<20; delta > limit {
		t.Fatalf("HandlePayload(%d-byte request) allocated %d bytes, want <= %d (legacy: ~976 MiB)", len(payload), delta, limit)
	}
	t.Logf("%d-byte request with oversized params: %d bytes allocated", len(payload), delta)
}

// BenchmarkDecodeParamsOversizedArray measures rejecting a WebSocket-frame-
// sized `[0,0,…]` against a one-argument handler. Legacy: ~976 MiB/op.
func BenchmarkDecodeParamsOversizedArray(b *testing.B) {
	raw := oversizedZeroArray(MaxWSFrameSize)
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		if _, err := decodeParams(raw, 0, 1); err == nil {
			b.Fatal("decodeParams accepted an oversized array")
		}
	}
}

func FuzzDecodeParamsMatchesLegacy(f *testing.F) {
	for _, raw := range decodeParamsCorpus {
		if len(raw) < 4096 {
			f.Add([]byte(raw))
		}
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		checkDecodeParamsParity(t, raw)
	})
}
