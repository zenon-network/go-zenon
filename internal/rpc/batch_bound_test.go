package rpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
)

// LUP-197 (#60): oversized batches must be rejected after O(maxBatch) work.
// Before the fix a 15 MiB `[0,0,…]` frame allocated ~976 MiB (7.9M mallocs)
// just to answer -32600; these tests pin the bounded behavior and the exact
// error codes, messages and precedence around it. The full-frame (5 MiB and
// 15 MiB) measurements live in the Benchmark* functions at the end.

// maxOversizedBatchAllocBytes bounds the bytes one oversized-batch rejection
// may allocate in the fixed-work tests. The bounded scan borrows its elements
// from the input and keeps at most MaxBatchCalls slice headers (~50 KiB), so
// 256 KiB leaves room for runtime noise while sitting 4x below the 1 MiB
// element a copying scan would duplicate and ~250x below the pre-fix figure
// for the 1 MiB `[0,0,…]` payload.
const maxOversizedBatchAllocBytes = 256 << 10

// maxOversizedBatchAllocs bounds mallocs per rejection (pre-fix: one or more
// per element, ~524K for the 1 MiB `[0,0,…]` payload).
const maxOversizedBatchAllocs = 10_000

// boundedAllocPayloadSize is the fixed-work payload size: big enough that a
// per-element or per-byte allocation blows the bounds above, small enough to
// stay fast under -race.
const boundedAllocPayloadSize = 1 << 20

// zeroArrayPayload returns `[0,0,…,0]` of at most size bytes.
func zeroArrayPayload(size int) []byte {
	k := (size - 3) / 2
	b := make([]byte, 0, 2*k+3)
	b = append(b, '[')
	for i := 0; i < k; i++ {
		b = append(b, '0', ',')
	}
	return append(b, '0', ']')
}

// zeroArrayOfLen returns `[0,0,…,0]` with exactly n elements.
func zeroArrayOfLen(n int) []byte {
	if n == 0 {
		return []byte("[]")
	}
	return []byte("[" + strings.Repeat("0,", n-1) + "0]")
}

// bigStringBatch returns a size-byte batch of n elements: element at is a
// JSON string filling the rest of the payload, every other element is `0`.
func bigStringBatch(size, n, at int) []byte {
	strLen := size - 2*n - 2 // '[' + ']' + (n-1) × "0," + the string's quotes
	b := make([]byte, 0, size)
	b = append(b, '[')
	for i := 0; i < n; i++ {
		if i > 0 {
			b = append(b, ',')
		}
		if i != at {
			b = append(b, '0')
			continue
		}
		b = append(b, '"')
		b = append(b, bytes.Repeat([]byte{'x'}, strLen)...)
		b = append(b, '"')
	}
	return append(b, ']')
}

// callBatch returns a batch of n calls to method with ids 1..n.
func callBatch(n int, method string) []byte {
	var b bytes.Buffer
	b.WriteByte('[')
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"jsonrpc":"2.0","id":%d,"method":%q}`, i, method)
	}
	b.WriteByte(']')
	return b.Bytes()
}

// notificationBatch returns a batch of n notifications (no ids) to method.
func notificationBatch(n int, method string) []byte {
	var b bytes.Buffer
	b.WriteByte('[')
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"jsonrpc":"2.0","method":%q}`, method)
	}
	b.WriteByte(']')
	return b.Bytes()
}

// decodeSingleError asserts raw is one JSON-RPC error object (not an array)
// with a null id and the given code and message.
func decodeSingleError(t *testing.T, raw []byte, wantCode int, wantMsg string) {
	t.Helper()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		head := trimmed
		if len(head) > 200 {
			head = head[:200]
		}
		t.Fatalf("response is not a single JSON object: %q", head)
	}
	var resp RPCResponse
	if err := json.Unmarshal(trimmed, &resp); err != nil {
		t.Fatalf("decode response %s: %v", trimmed, err)
	}
	if string(resp.ID) != "null" {
		t.Fatalf("response id = %s, want null (%s)", resp.ID, trimmed)
	}
	if resp.Error == nil || resp.Error.Code != wantCode {
		t.Fatalf("response = %s, want code %d", trimmed, wantCode)
	}
	if wantMsg != "" && resp.Error.Message != wantMsg {
		t.Fatalf("response message = %q, want %q", resp.Error.Message, wantMsg)
	}
}

// decodeArray asserts raw is a JSON array of exactly n responses.
func decodeArray(t *testing.T, raw []byte, n int) []RPCResponse {
	t.Helper()
	var out []RPCResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		head := raw
		if len(head) > 200 {
			head = head[:200]
		}
		t.Fatalf("decode batch response %q: %v", head, err)
	}
	if len(out) != n {
		t.Fatalf("batch response has %d elements, want %d", len(out), n)
	}
	return out
}

// assertOverloadArray asserts raw is n -32005 responses with ids 1..n.
func assertOverloadArray(t *testing.T, raw []byte, n int) {
	t.Helper()
	for i, r := range decodeArray(t, raw, n) {
		if string(r.ID) != fmt.Sprint(i+1) || r.Error == nil || r.Error.Code != ErrCodeLimitExceeded || r.Error.Message != wantWSOverloadMsg {
			t.Fatalf("%d calls: response[%d] = id %s err %+v", n, i, r.ID, r.Error)
		}
	}
}

// wantWSOverloadMsg pins the -32005 message text independently of the
// production wsOverloadMsg constant.
const wantWSOverloadMsg = "too many concurrent websocket calls"

func TestScanJSONArray(t *testing.T) {
	type want struct {
		elems []string
		over  bool
		err   bool
	}
	for _, tc := range []struct {
		name  string
		raw   string
		limit int
		want  want
	}{
		{"empty", `[]`, 3, want{elems: []string{}}},
		{"empty with whitespace", " [ \n\t ] ", 3, want{elems: []string{}}},
		{"one", `[1]`, 3, want{elems: []string{"1"}}},
		{"exactly limit", `[1,2,3]`, 3, want{elems: []string{"1", "2", "3"}}},
		{"limit plus one", `[1,2,3,4]`, 3, want{over: true}},
		{"limit zero rejects any element", `[1]`, 0, want{over: true}},
		{"limit zero accepts empty", `[]`, 0, want{elems: []string{}}},
		// A negative limit would never equal the element count and so would
		// silently disable the bound; it is rejected before any scanning.
		{"negative limit with element", `[1]`, -1, want{err: true}},
		{"negative limit with empty", `[]`, -1, want{err: true}},
		{"negative limit with oversized", `[1,2,3,4]`, -3, want{err: true}},
		{
			"elements preserved verbatim",
			`[ {"a":[1,{"b":"]"}]} , "x,]" ,null,[1, 2],-1.5e3,true ]`,
			10,
			want{elems: []string{`{"a":[1,{"b":"]"}]}`, `"x,]"`, `null`, `[1, 2]`, `-1.5e3`, `true`}},
		},
		// Whitespace around elements is dropped exactly as encoding/json drops it.
		{"whitespace around elements", "[ 0 ,\t\"a b\" \r\n, {} \n]", 3, want{elems: []string{"0", `"a b"`, "{}"}}},
		// The scan stops at element limit+1 and never sees what follows;
		// callers validate the whole value first (see HandlePayload tests).
		{"over stops before later syntax error", `[1,2,3,4,}`, 3, want{over: true}},
		{"trailing whitespace ok", "[1]  \n", 3, want{elems: []string{"1"}}},
		{"object is not an array", `{"a":1}`, 3, want{err: true}},
		{"scalar is not an array", `1`, 3, want{err: true}},
		{"empty input", ``, 3, want{err: true}},
		{"trailing comma", `[1,]`, 3, want{err: true}},
		{"leading comma", `[,1]`, 3, want{err: true}},
		{"missing comma", `[1 2]`, 3, want{err: true}},
		{"mismatched close", `[1}`, 3, want{err: true}},
		{"truncated", `[1,2`, 3, want{err: true}},
		{"trailing garbage", `[1] x`, 3, want{err: true}},
		{"trailing value", `[1] [2]`, 3, want{err: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			elems, over, err := scanJSONArray([]byte(tc.raw), tc.limit)
			if tc.want.err {
				if err == nil {
					t.Fatalf("scanJSONArray(%q) = (%q, %v, nil), want error", tc.raw, elems, over)
				}
				if elems != nil || over {
					t.Fatalf("scanJSONArray(%q) error result = (%q, %v), want (nil, false)", tc.raw, elems, over)
				}
				return
			}
			if err != nil {
				t.Fatalf("scanJSONArray(%q) error: %v", tc.raw, err)
			}
			if over != tc.want.over {
				t.Fatalf("scanJSONArray(%q) over = %v, want %v", tc.raw, over, tc.want.over)
			}
			if over {
				if elems != nil {
					t.Fatalf("scanJSONArray(%q) over with elems %q, want nil", tc.raw, elems)
				}
				return
			}
			if len(elems) != len(tc.want.elems) {
				t.Fatalf("scanJSONArray(%q) = %d elems %q, want %q", tc.raw, len(elems), elems, tc.want.elems)
			}
			for i := range elems {
				if string(elems[i]) != tc.want.elems[i] {
					t.Fatalf("scanJSONArray(%q)[%d] = %q, want %q", tc.raw, i, elems[i], tc.want.elems[i])
				}
			}
		})
	}

	// Elements are borrowed from the input, not copied.
	raw := []byte(`[0,"ab"]`)
	elems, _, err := scanJSONArray(raw, 3)
	if err != nil || len(elems) != 2 {
		t.Fatalf("scanJSONArray(%q) = (%q, %v)", raw, elems, err)
	}
	raw[4] = 'X'
	if string(elems[1]) != `"Xb"` {
		t.Fatalf("element %q does not alias the input", elems[1])
	}
}

// FuzzScanJSONArrayMatchesEncodingJSON pins what lets the borrowed jsonx scan
// keep the pre-LUP-197 json.Unmarshal behavior: (1) extractFirstJSONValue's
// jsonx grammar (jsonx.CheckDepth) accepts exactly the inputs encoding/json
// accepts, and (2) on an accepted array scanJSONArray returns json.Unmarshal's
// []json.RawMessage byte for byte, or over=true when it has more than limit
// elements. It also never returns a complete element list for input that
// encoding/json rejects. `go test` runs the seeds; `go test -fuzz` explores.
func FuzzScanJSONArrayMatchesEncodingJSON(f *testing.F) {
	for _, s := range []string{
		`[]`, " [ \n ] ", `[0]`, " [0 ]", `[1,2,3]`, `[1,2,3,4]`, `[[],{}]`,
		`[ {"a":[1,{"b":"]"}]} , "x,]" ,null,[1, 2],-1.5e3,true ]`,
		"[ 0 ,\t\"a b\" \r\n, {} \n]",
		"[\"\xff\xfe\"]", `["\ud800"]`, `["\u12G4"]`, `["\/"]`, `["\a"]`,
		"[\"\x7f\"]", "[\"\x1f\"]", "[\"\x00\"]",
		`[01]`, `[1.]`, `[.1]`, `[-]`, `[-0]`, `[1e+]`, `[1E5]`, `[-01]`,
		`[true,nul]`, `[truex]`, `[True]`,
		`[1,]`, `[,1]`, `[1 2]`, `[1}`, `[1,2`, `{"a" 1}`, `{,}`, `{"a":1,}`,
		`[1] x`, `[1] [2]`, "\v[]", "\xef\xbb\xbf[]", `null`, `{"a":1}`, `1`, ``,
		strings.Repeat("[", jsonx.MaxDescendantDepth) + strings.Repeat("]", jsonx.MaxDescendantDepth),
		strings.Repeat("[", jsonx.MaxDescendantDepth+1) + strings.Repeat("]", jsonx.MaxDescendantDepth+1),
	} {
		for _, limit := range []uint8{0, 1, 3} {
			f.Add([]byte(s), limit)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte, limit uint8) {
		lim := int(limit % 8)
		valid := json.Valid(data)
		if got := jsonx.CheckDepth(data, jsonx.MaxDescendantDepth) == nil; got != valid {
			t.Fatalf("jsonx.CheckDepth accepts=%v, json.Valid=%v for %q", got, valid, data)
		}
		elems, over, err := scanJSONArray(data, lim)
		if !valid {
			if err == nil && !over {
				t.Fatalf("scanJSONArray(%q) = %q for input encoding/json rejects", data, elems)
			}
			return
		}
		if trimmed := bytes.TrimLeft(data, " \t\r\n"); trimmed[0] != '[' {
			if err == nil {
				t.Fatalf("scanJSONArray(%q) = (%q, %v), want error for non-array", data, elems, over)
			}
			return
		}
		var want []json.RawMessage
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatalf("json.Unmarshal(%q): %v", data, err)
		}
		if err != nil {
			t.Fatalf("scanJSONArray(%q): %v", data, err)
		}
		if over != (len(want) > lim) {
			t.Fatalf("scanJSONArray(%q, %d) over = %v with %d elements", data, lim, over, len(want))
		}
		if over {
			return
		}
		if len(elems) != len(want) {
			t.Fatalf("scanJSONArray(%q) = %d elems, json.Unmarshal %d", data, len(elems), len(want))
		}
		for i := range want {
			if !bytes.Equal(elems[i], want[i]) {
				t.Fatalf("scanJSONArray(%q)[%d] = %q, json.Unmarshal %q", data, i, elems[i], want[i])
			}
		}
	})
}

func newBatchBoundDispatcher(maxBatch int, calls *atomic.Int64) *Dispatcher {
	d := NewDispatcher(maxBatch, MaxBatchResponseBytes)
	d.RegisterModule("test")
	d.RegisterMethod("test.ok", func(_ context.Context, _ json.RawMessage) (any, error) {
		calls.Add(1)
		return "ok", nil
	})
	return d
}

// TestBatchCountBoundaries pins the exact behavior at 0, 1, maxBatch and
// maxBatch+1 calls, for both the default cap and a configured one.
func TestBatchCountBoundaries(t *testing.T) {
	ctx := context.Background()
	for _, maxBatch := range []int{MaxBatchCalls, 5} {
		t.Run(fmt.Sprintf("max=%d", maxBatch), func(t *testing.T) {
			var calls atomic.Int64
			d := newBatchBoundDispatcher(maxBatch, &calls)
			overMsg := fmt.Sprintf("batch exceeds maximum of %d calls", maxBatch)

			// 0 calls -> single -32600, null id.
			for _, empty := range []string{`[]`, "[ \n ]"} {
				raw, ok := d.HandlePayload(ctx, []byte(empty))
				if !ok {
					t.Fatalf("%q: no response", empty)
				}
				decodeSingleError(t, raw, ErrCodeInvalidRequest, "empty batch request")
			}

			// 1, maxBatch-1 and maxBatch calls -> every call runs, ids echoed in order.
			for _, n := range []int{1, maxBatch - 1, maxBatch} {
				calls.Store(0)
				raw, ok := d.HandlePayload(ctx, callBatch(n, "test.ok"))
				if !ok {
					t.Fatalf("%d calls: no response", n)
				}
				out := decodeArray(t, raw, n)
				for i, r := range out {
					if r.Error != nil || string(r.ID) != fmt.Sprint(i+1) {
						t.Fatalf("%d calls: response[%d] = id %s err %+v", n, i, r.ID, r.Error)
					}
				}
				if got := calls.Load(); got != int64(n) {
					t.Fatalf("%d calls: handler ran %d times", n, got)
				}
			}

			// maxBatch+1 calls or notifications -> single -32600 and no handler runs.
			calls.Store(0)
			raw, _ := d.HandlePayload(ctx, callBatch(maxBatch+1, "test.ok"))
			decodeSingleError(t, raw, ErrCodeInvalidRequest, overMsg)
			raw, _ = d.HandlePayload(ctx, notificationBatch(maxBatch+1, "test.ok"))
			decodeSingleError(t, raw, ErrCodeInvalidRequest, overMsg)
			if got := calls.Load(); got != 0 {
				t.Fatalf("over-cap batch ran %d handlers, want 0", got)
			}

			// Non-object elements count toward the cap the same way.
			raw, _ = d.HandlePayload(ctx, zeroArrayOfLen(maxBatch))
			for i, r := range decodeArray(t, raw, maxBatch) {
				if r.Error == nil || r.Error.Code != ErrCodeInvalidRequest || r.Error.Message != "invalid batch element" {
					t.Fatalf("zero element %d = %+v, want -32600 invalid batch element", i, r.Error)
				}
			}
			raw, _ = d.HandlePayload(ctx, zeroArrayOfLen(maxBatch+1))
			decodeSingleError(t, raw, ErrCodeInvalidRequest, overMsg)
		})
	}
}

// TestBatchParseErrorPrecedence pins -32700 over -32600 and the P7-18
// trailing-token rule around the bounded scan.
func TestBatchParseErrorPrecedence(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int64
	d := newBatchBoundDispatcher(MaxBatchCalls, &calls)
	overMsg := fmt.Sprintf("batch exceeds maximum of %d calls", MaxBatchCalls)
	big := string(zeroArrayOfLen(3 * MaxBatchCalls))
	bigOpen := big[:len(big)-1] // drop the closing ']'
	largeFirst := string(bigStringBatch(64<<10, MaxBatchCalls+1, 0))
	largeFirstOpen := largeFirst[:len(largeFirst)-1]

	for _, tc := range []struct {
		name string
		body string
	}{
		// A syntax error anywhere, even far past element maxBatch+1, wins.
		{"oversized with bad tail", bigOpen + `,}`},
		{"oversized with trailing comma", bigOpen + `,]`},
		{"oversized unterminated string", bigOpen + `,"abc]`},
		{"oversized missing comma", bigOpen + ` 0]`},
		{"large first element with bad tail", largeFirstOpen + `,}`},
		{"large first element with control char", strings.Replace(largeFirst, "xx", "x\x01", 1)},
		{"small trailing comma", `[{"jsonrpc":"2.0","id":1,"method":"test.ok"},]`},
		{"small leading comma", `[,{"jsonrpc":"2.0","id":1,"method":"test.ok"}]`},
		{"small bare word", `[{"jsonrpc":"2.0","id":1,"method":"test.ok"},xxx]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls.Store(0)
			raw, ok := d.HandlePayload(ctx, []byte(tc.body))
			if !ok {
				t.Fatalf("no response")
			}
			decodeSingleError(t, raw, ErrCodeParseError, "")
			var resp RPCResponse
			_ = json.Unmarshal(raw, &resp)
			if !strings.HasPrefix(resp.Error.Message, "parse error: ") {
				t.Fatalf("message = %q, want parse error: …", resp.Error.Message)
			}
			if got := calls.Load(); got != 0 {
				t.Fatalf("malformed batch ran %d handlers", got)
			}
		})
	}

	// P7-18: tokens after the first complete value are ignored, so an
	// oversized batch followed by garbage is still -32600 ...
	raw, _ := d.HandlePayload(ctx, []byte(big+` trailing}`))
	decodeSingleError(t, raw, ErrCodeInvalidRequest, overMsg)
	raw, _ = d.HandlePayload(ctx, []byte(largeFirst+`,}`))
	decodeSingleError(t, raw, ErrCodeInvalidRequest, overMsg)
	// ... a full-size batch followed by garbage still runs every call ...
	calls.Store(0)
	raw, _ = d.HandlePayload(ctx, append(callBatch(MaxBatchCalls, "test.ok"), " ]]garbage"...))
	decodeArray(t, raw, MaxBatchCalls)
	if got := calls.Load(); got != MaxBatchCalls {
		t.Fatalf("full batch with trailing garbage ran %d handlers, want %d", got, MaxBatchCalls)
	}
	// ... and an empty batch followed by garbage is still "empty batch request".
	raw, _ = d.HandlePayload(ctx, []byte(`[] {"x":1}`))
	decodeSingleError(t, raw, ErrCodeInvalidRequest, "empty batch request")
}

// allocsPerRun runs f once to warm up, then runs more times with
// GOMAXPROCS=1 (as testing.AllocsPerRun does) and returns the mean mallocs
// and heap bytes allocated per run.
func allocsPerRun(runs int, f func()) (allocs, bytes uint64) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	f()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < runs; i++ {
		f()
	}
	runtime.ReadMemStats(&after)
	return (after.Mallocs - before.Mallocs) / uint64(runs), (after.TotalAlloc - before.TotalAlloc) / uint64(runs)
}

// TestOversizedBatchRejectedWithBoundedAlloc is the fixed-work LUP-197
// regression: a 1 MiB oversized batch is rejected with -32600 by the
// dispatcher (and by the WS overload reply) without allocating per element or
// copying a large element, whether that element comes first or is the first
// one past the cap. BenchmarkRejectOversizedBatch measures the full 5 MiB and
// 15 MiB frames.
func TestOversizedBatchRejectedWithBoundedAlloc(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int64
	d := newBatchBoundDispatcher(MaxBatchCalls, &calls)
	overMsg := fmt.Sprintf("batch exceeds maximum of %d calls", MaxBatchCalls)

	for _, tc := range []struct {
		name    string
		payload []byte
	}{
		{"zeros", zeroArrayPayload(boundedAllocPayloadSize)},
		{"large first element", bigStringBatch(boundedAllocPayloadSize, MaxBatchCalls+1, 0)},
		{"large first excluded element", bigStringBatch(boundedAllocPayloadSize, MaxBatchCalls+1, MaxBatchCalls)},
	} {
		if n := len(tc.payload); n > boundedAllocPayloadSize || n < boundedAllocPayloadSize-2 {
			t.Fatalf("%s: payload size %d, want ~%d", tc.name, n, boundedAllocPayloadSize)
		}
		for _, path := range []struct {
			name     string
			run      func() ([]byte, bool)
			wantCode int
		}{
			{"dispatcher", func() ([]byte, bool) { return d.HandlePayload(ctx, tc.payload) }, ErrCodeInvalidRequest},
			{"ws overload", func() ([]byte, bool) { return marshalWSOverloadError(d, tc.payload) }, ErrCodeInvalidRequest},
		} {
			t.Run(tc.name+"/"+path.name, func(t *testing.T) {
				raw, ok := path.run()
				if !ok {
					t.Fatalf("no response")
				}
				decodeSingleError(t, raw, path.wantCode, overMsg)

				allocs, allocBytes := allocsPerRun(3, func() { _, _ = path.run() })
				t.Logf("%d B payload: %d B/op, %d allocs/op", len(tc.payload), allocBytes, allocs)
				if allocBytes > maxOversizedBatchAllocBytes {
					t.Fatalf("rejecting oversized batch allocated %d B/op, want <= %d", allocBytes, maxOversizedBatchAllocBytes)
				}
				if allocs > maxOversizedBatchAllocs {
					t.Fatalf("rejecting oversized batch made %d allocs/op, want <= %d", allocs, maxOversizedBatchAllocs)
				}
			})
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("oversized batches ran %d handlers", got)
	}
}

// TestOversizedBatchOverHTTPReturns32600 drives the 5 MiB `[0,0,…]` body
// through the real HTTP handler.
func TestOversizedBatchOverHTTPReturns32600(t *testing.T) {
	var calls atomic.Int64
	d := newBatchBoundDispatcher(MaxBatchCalls, &calls)
	cfg := DefaultConfig()
	cfg.HTTPVirtualHosts = []string{"localhost"}
	h := NewHTTPServer(cfg, d).Handler()

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(zeroArrayPayload(MaxHTTPBodySize)))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	decodeSingleError(t, rec.Body.Bytes(), ErrCodeInvalidRequest, fmt.Sprintf("batch exceeds maximum of %d calls", MaxBatchCalls))
}

// TestWSOverloadErrorBatchBounds pins the overload reply for the default cap
// and a configured one: a batch the dispatcher rejects whole (empty or over
// its cap) gets the dispatcher's exact -32600 reply, and an admissible batch
// gets -32005 per call and the dispatcher's -32600 per non-object element.
func TestWSOverloadErrorBatchBounds(t *testing.T) {
	ctx := context.Background()
	for _, maxBatch := range []int{MaxBatchCalls, 5} {
		t.Run(fmt.Sprintf("max=%d", maxBatch), func(t *testing.T) {
			var calls atomic.Int64
			d := newBatchBoundDispatcher(maxBatch, &calls)
			overMsg := fmt.Sprintf("batch exceeds maximum of %d calls", maxBatch)

			for _, tc := range []struct {
				name    string
				payload []byte
				msg     string
			}{
				{"empty", []byte(`[]`), "empty batch request"},
				{"empty with trailing data", []byte(`[ ] {"x":1}`), "empty batch request"},
				{"over by one call", callBatch(maxBatch+1, "test.ok"), overMsg},
				{"over by one notification", notificationBatch(maxBatch+1, "test.ok"), overMsg},
				{"over by one zero", zeroArrayOfLen(maxBatch + 1), overMsg},
			} {
				t.Run(tc.name, func(t *testing.T) {
					raw, ok := marshalWSOverloadError(d, tc.payload)
					if !ok {
						t.Fatalf("no response")
					}
					decodeSingleError(t, raw, ErrCodeInvalidRequest, tc.msg)
					if want, _ := d.HandlePayload(ctx, tc.payload); !bytes.Equal(raw, want) {
						t.Fatalf("overload reply %s differs from dispatcher reply %s", raw, want)
					}
				})
			}

			// 1 and maxBatch calls -> one -32005 per call, exact ids.
			for _, n := range []int{1, maxBatch} {
				raw, ok := marshalWSOverloadError(d, callBatch(n, "test.ok"))
				if !ok {
					t.Fatalf("%d calls: no response", n)
				}
				assertOverloadArray(t, raw, n)
			}

			// maxBatch non-object elements are not calls, so none of them
			// would have run: each gets the dispatcher's own null-id -32600,
			// and the whole reply equals the dispatcher's (LUP-205).
			raw, _ := marshalWSOverloadError(d, zeroArrayOfLen(maxBatch))
			for i, r := range decodeArray(t, raw, maxBatch) {
				if string(r.ID) != "null" || r.Error == nil || r.Error.Code != ErrCodeInvalidRequest || r.Error.Message != "invalid batch element" {
					t.Fatalf("zero element %d = id %s err %+v", i, r.ID, r.Error)
				}
			}
			if want, _ := d.HandlePayload(ctx, zeroArrayOfLen(maxBatch)); !bytes.Equal(raw, want) {
				t.Fatalf("overload reply to non-object elements differs from the dispatcher reply")
			}

			// Notifications only, up to the cap -> no response, as before.
			if raw, ok := marshalWSOverloadError(d, notificationBatch(maxBatch, "test.ok")); ok {
				t.Fatalf("notification-only batch = %s, want no response", raw)
			}
			if got := calls.Load(); got != 0 {
				t.Fatalf("overload replies ran %d handlers", got)
			}
		})
	}
}

// wsBatchHarness is a real WS connection to a server whose dispatcher has a
// configurable batch cap, a "test.ok" method, and a "test.hold" method that
// blocks until release so a test can saturate every per-connection call slot.
type wsBatchHarness struct {
	t          *testing.T
	conn       net.Conn
	br         *bufio.Reader
	inHandler  atomic.Int64
	allBlocked chan struct{}
	release    func()
}

func newWSBatchHarness(t *testing.T, maxBatch int) *wsBatchHarness {
	t.Helper()
	origTimeout := wsCallBackpressureTimeout
	wsCallBackpressureTimeout = 40 * time.Millisecond
	t.Cleanup(func() { wsCallBackpressureTimeout = origTimeout })

	h := &wsBatchHarness{t: t, allBlocked: make(chan struct{})}
	releaseGate := make(chan struct{})
	var releaseOnce, blockedOnce sync.Once
	h.release = func() { releaseOnce.Do(func() { close(releaseGate) }) }
	t.Cleanup(h.release)

	disp := NewDispatcher(maxBatch, MaxBatchResponseBytes)
	disp.RegisterModule("test")
	disp.RegisterMethod("test.ok", func(_ context.Context, _ json.RawMessage) (any, error) {
		return "ok", nil
	})
	disp.RegisterMethod("test.hold", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if h.inHandler.Add(1) == MaxWSCallsPerConn {
			blockedOnce.Do(func() { close(h.allBlocked) })
		}
		select {
		case <-releaseGate:
			return "released", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})

	cfg := DefaultConfig()
	cfg.EnableHTTP = false
	cfg.WSPort = 0
	wsSrv := NewWSServer(cfg, disp, NewSubscriptionManager(DefaultMaxSubsPerConn, DefaultMaxSubsGlobal))
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("WSServer.Start: %v", err)
	}
	t.Cleanup(func() { _ = wsSrv.Stop() })

	conn, err := net.DialTimeout("tcp", wsSrv.Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial WS: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	handshake := "GET / HTTP/1.1\r\n" +
		"Host: " + wsSrv.Addr() + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(handshake)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	h.conn = conn
	h.br = bufio.NewReader(conn)
	resp, err := http.ReadResponse(h.br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("WS upgrade failed: resp=%v err=%v", resp, err)
	}
	return h
}

func (h *wsBatchHarness) send(payload []byte) {
	h.t.Helper()
	_ = h.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := writeWSFrame(h.conn, wsOpText, payload, true); err != nil {
		h.t.Fatalf("write frame: %v", err)
	}
}

func (h *wsBatchHarness) readFrame() []byte {
	h.t.Helper()
	_ = h.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := readWSMessageMode(h.br, MaxWSFrameSize, false, nil, nil, nil)
	if err != nil {
		h.t.Fatalf("read frame: %v", err)
	}
	return data
}

// roundTrip sends payload and returns the next frame.
func (h *wsBatchHarness) roundTrip(payload []byte) []byte {
	h.t.Helper()
	h.send(payload)
	return h.readFrame()
}

// saturate holds every per-connection call slot with "test.hold" calls
// carrying ids 1..MaxWSCallsPerConn.
func (h *wsBatchHarness) saturate() {
	h.t.Helper()
	for i := 1; i <= MaxWSCallsPerConn; i++ {
		h.send([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"test.hold"}`, i)))
	}
	select {
	case <-h.allBlocked:
	case <-time.After(5 * time.Second):
		h.t.Fatalf("timed out saturating %d WS slots (got %d)", MaxWSCallsPerConn, h.inHandler.Load())
	}
}

// expectNoReplyTo sends payload, which must produce no frame, then a
// sentinel call whose -32005 overload reply must be the very next frame.
// Overload replies are written in order by the read loop, so any reply to
// payload would arrive first.
func (h *wsBatchHarness) expectNoReplyTo(payload []byte) {
	h.t.Helper()
	h.send(payload)
	f := h.roundTrip([]byte(`{"jsonrpc":"2.0","id":"sentinel","method":"test.hold"}`))
	var r RPCResponse
	if err := json.Unmarshal(f, &r); err != nil || string(r.ID) != `"sentinel"` || r.Error == nil || r.Error.Code != ErrCodeLimitExceeded {
		h.t.Fatalf("frame after a no-reply batch = %s, want the sentinel's -32005", f)
	}
}

// releaseAndCheckHeld releases the held calls and checks that ids
// 1..MaxWSCallsPerConn each complete exactly once.
func (h *wsBatchHarness) releaseAndCheckHeld() {
	h.t.Helper()
	h.release()
	seen := make(map[int]int, MaxWSCallsPerConn)
	for i := 0; i < MaxWSCallsPerConn; i++ {
		f := h.readFrame()
		var r struct {
			ID     int    `json:"id"`
			Result string `json:"result"`
		}
		if err := json.Unmarshal(f, &r); err != nil || r.Result != "released" {
			h.t.Fatalf("held response %d = %s (err=%v)", i, f, err)
		}
		if r.ID < 1 || r.ID > MaxWSCallsPerConn {
			h.t.Fatalf("held response %d has id %d outside 1..%d: %s", i, r.ID, MaxWSCallsPerConn, f)
		}
		seen[r.ID]++
	}
	for id := 1; id <= MaxWSCallsPerConn; id++ {
		if seen[id] != 1 {
			h.t.Fatalf("held call id %d completed %d times, want exactly once", id, seen[id])
		}
	}
}

// TestWSOversizedBatchEndToEnd sends a 15 MiB `[0,0,…]` frame and an empty
// batch over a real WS connection, first with a free call slot (dispatcher
// path) and then with every slot held (read-loop overload path). Both paths
// must give the same -32600 reply, an admissible batch under overload still
// gets -32005 per call, and every held call still completes exactly once.
func TestWSOversizedBatchEndToEnd(t *testing.T) {
	h := newWSBatchHarness(t, MaxBatchCalls)
	big := zeroArrayPayload(MaxWSFrameSize)
	overMsg := fmt.Sprintf("batch exceeds maximum of %d calls", MaxBatchCalls)

	// 1. Free slot: the dispatcher answers -32600 and the connection stays open.
	freeOver := h.roundTrip(big)
	decodeSingleError(t, freeOver, ErrCodeInvalidRequest, overMsg)
	freeEmpty := h.roundTrip([]byte(`[]`))
	decodeSingleError(t, freeEmpty, ErrCodeInvalidRequest, "empty batch request")
	if f := h.roundTrip([]byte(`{"jsonrpc":"2.0","id":"after-dispatch","method":"test.ok"}`)); !strings.Contains(string(f), `"id":"after-dispatch"`) || !strings.Contains(string(f), `"result":"ok"`) {
		t.Fatalf("call after oversized batch = %s", f)
	}

	// 2. Every slot held: the read loop gives the same -32600 replies ...
	h.saturate()
	if f := h.roundTrip(big); !bytes.Equal(f, freeOver) {
		t.Fatalf("oversized batch under overload = %s, want %s", f, freeOver)
	}
	if f := h.roundTrip([]byte(`[]`)); !bytes.Equal(f, freeEmpty) {
		t.Fatalf("empty batch under overload = %s, want %s", f, freeEmpty)
	}
	// ... while an admissible batch and a single call still get -32005.
	assertOverloadArray(t, h.roundTrip(callBatch(2, "test.hold")), 2)
	if f := h.roundTrip([]byte(`{"jsonrpc":"2.0","id":"after-overload","method":"test.hold"}`)); !strings.Contains(string(f), `"id":"after-overload"`) || !strings.Contains(string(f), fmt.Sprintf(`"code":%d`, ErrCodeLimitExceeded)) {
		t.Fatalf("overload reply after oversized batch = %s", f)
	}

	// 3. Release the held calls; ids 1..64 each complete exactly once.
	h.releaseAndCheckHeld()
}

// TestWSSaturatedConnectionHonorsConfiguredBatchCap runs a WS connection with
// a configured cap of 5 calls: six calls or six notifications get the
// dispatcher's "maximum of 5" -32600 whether or not a call slot is free, while
// five calls under overload get -32005 each and five notifications get no
// reply.
func TestWSSaturatedConnectionHonorsConfiguredBatchCap(t *testing.T) {
	const maxBatch = 5
	h := newWSBatchHarness(t, maxBatch)
	overMsg := fmt.Sprintf("batch exceeds maximum of %d calls", maxBatch)
	sixCalls := callBatch(maxBatch+1, "test.ok")
	sixNotifications := notificationBatch(maxBatch+1, "test.ok")

	// Free slot: the dispatcher rejects both batches whole.
	freeCalls := h.roundTrip(sixCalls)
	decodeSingleError(t, freeCalls, ErrCodeInvalidRequest, overMsg)
	freeNotifications := h.roundTrip(sixNotifications)
	decodeSingleError(t, freeNotifications, ErrCodeInvalidRequest, overMsg)

	// Every slot held: the same replies, byte for byte.
	h.saturate()
	if f := h.roundTrip(sixCalls); !bytes.Equal(f, freeCalls) {
		t.Fatalf("%d calls under overload = %s, want %s", maxBatch+1, f, freeCalls)
	}
	if f := h.roundTrip(sixNotifications); !bytes.Equal(f, freeNotifications) {
		t.Fatalf("%d notifications under overload = %s, want %s", maxBatch+1, f, freeNotifications)
	}
	// An admissible batch is still answered per call.
	assertOverloadArray(t, h.roundTrip(callBatch(maxBatch, "test.hold")), maxBatch)
	h.expectNoReplyTo(notificationBatch(maxBatch, "test.hold"))

	h.releaseAndCheckHeld()
}

// BenchmarkRejectOversizedBatch measures rejecting full-size oversized
// batches through the dispatcher: `[0,0,…]` at the HTTP (5 MiB) and WS
// (15 MiB) size caps, and a 15 MiB batch whose first element is one ~15 MiB
// string (no copy is made of it).
func BenchmarkRejectOversizedBatch(b *testing.B) {
	ctx := context.Background()
	var calls atomic.Int64
	d := newBatchBoundDispatcher(MaxBatchCalls, &calls)
	for _, bc := range oversizedBatchBenchCases() {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(bc.payload)))
			for i := 0; i < b.N; i++ {
				_, _ = d.HandlePayload(ctx, bc.payload)
			}
		})
	}
}

// BenchmarkWSOverloadOversizedBatch measures the WS read loop's overload
// reply to the same full-size oversized batches.
func BenchmarkWSOverloadOversizedBatch(b *testing.B) {
	var calls atomic.Int64
	d := newBatchBoundDispatcher(MaxBatchCalls, &calls)
	for _, bc := range oversizedBatchBenchCases() {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(bc.payload)))
			for i := 0; i < b.N; i++ {
				_, _ = marshalWSOverloadError(d, bc.payload)
			}
		})
	}
}

func oversizedBatchBenchCases() []struct {
	name    string
	payload []byte
} {
	return []struct {
		name    string
		payload []byte
	}{
		{"zeros_5MiB", zeroArrayPayload(MaxHTTPBodySize)},
		{"zeros_15MiB", zeroArrayPayload(MaxWSFrameSize)},
		{"large_first_element_15MiB", bigStringBatch(MaxWSFrameSize, MaxBatchCalls+1, 0)},
	}
}
