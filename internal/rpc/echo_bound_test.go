package rpc

// LUP-199 (#62): unknown method / subscription names and JSON literals quoted
// by encoding/json must be echoed in RPC error messages only up to
// maxEchoBytes, while every real Zenon name stays byte-for-byte unchanged.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// longestRealMethod is the longest real Zenon RPC method name (72 bytes).
const longestRealMethod = "embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId"

const maxBoundedResponseBytes = 1024

func TestTruncateForEchoLeavesShortStringsUntouched(t *testing.T) {
	if len(longestRealMethod) != 72 {
		t.Fatalf("longestRealMethod len = %d, want 72", len(longestRealMethod))
	}
	invalidShort := "bad\xff\xfe\xc3"
	cases := []string{
		"",
		"foo.bar",
		longestRealMethod,
		strings.Repeat("m", maxEchoBytes),
		strings.Repeat("<", maxEchoBytes),
		strings.Repeat("é", maxEchoBytes/2), // exactly 128 bytes of 2-byte runes
		invalidShort,                        // short invalid UTF-8 is not rewritten
	}
	for _, s := range cases {
		if got := truncateForEcho(s, maxEchoBytes); got != s {
			t.Fatalf("truncateForEcho(%q) = %q, want unchanged", s, got)
		}
	}
}

func TestTruncateForEchoBoundsLongASCII(t *testing.T) {
	s := strings.Repeat("a", maxEchoBytes+1)
	want := strings.Repeat("a", maxEchoBytes) + echoTruncationSuffix
	if got := truncateForEcho(s, maxEchoBytes); got != want {
		t.Fatalf("truncateForEcho(129 x 'a') = %q, want %q", got, want)
	}

	huge := strings.Repeat("<", 15<<20)
	got := truncateForEcho(huge, maxEchoBytes)
	if want := strings.Repeat("<", maxEchoBytes) + echoTruncationSuffix; got != want {
		t.Fatalf("truncateForEcho(15 MiB '<') len=%d, want %d", len(got), len(want))
	}
}

func TestTruncateForEchoNonPositiveMax(t *testing.T) {
	for _, maxBytes := range []int{0, -1, -1 << 30} {
		if got := truncateForEcho("", maxBytes); got != "" {
			t.Fatalf("truncateForEcho(\"\", %d) = %q, want \"\"", maxBytes, got)
		}
		if got := truncateForEcho("x", maxBytes); got != echoTruncationSuffix {
			t.Fatalf("truncateForEcho(\"x\", %d) = %q, want %q", maxBytes, got, echoTruncationSuffix)
		}
		if got := truncateForEcho("€uro", maxBytes); got != echoTruncationSuffix {
			t.Fatalf("truncateForEcho(\"€uro\", %d) = %q, want %q", maxBytes, got, echoTruncationSuffix)
		}
	}
}

// TestTruncateForEchoMultiByteBoundary places 2/3/4-byte runes at every
// offset around byte maxEchoBytes and checks that the cut never splits a rune
// and keeps the longest fitting prefix.
func TestTruncateForEchoMultiByteBoundary(t *testing.T) {
	for _, r := range []string{"é", "€", "😀"} {
		w := len(r)
		for pad := maxEchoBytes - w - 1; pad <= maxEchoBytes+1; pad++ {
			s := strings.Repeat("a", pad) + r + strings.Repeat("b", 8)
			got := truncateForEcho(s, maxEchoBytes)
			if !utf8.ValidString(got) {
				t.Fatalf("rune %q pad %d: invalid UTF-8 output %q", r, pad, got)
			}
			prefix, ok := strings.CutSuffix(got, echoTruncationSuffix)
			if !ok {
				t.Fatalf("rune %q pad %d: missing suffix in %q", r, pad, got)
			}
			if !strings.HasPrefix(s, prefix) {
				t.Fatalf("rune %q pad %d: %q is not a prefix of input", r, pad, prefix)
			}
			if len(prefix) > maxEchoBytes {
				t.Fatalf("rune %q pad %d: prefix len %d > %d", r, pad, len(prefix), maxEchoBytes)
			}
			// Longest fitting prefix: the next rune must not have fit.
			if next, size := utf8.DecodeRuneInString(s[len(prefix):]); next != utf8.RuneError && len(prefix)+size <= maxEchoBytes {
				t.Fatalf("rune %q pad %d: prefix len %d stopped early before %q", r, pad, len(prefix), next)
			}
			// A rune straddling the boundary is dropped whole.
			if pad < maxEchoBytes && pad+w > maxEchoBytes && len(prefix) != pad {
				t.Fatalf("rune %q pad %d: straddling rune kept partially (prefix len %d)", r, pad, len(prefix))
			}
		}
	}
}

func TestTruncateForEchoInvalidUTF8(t *testing.T) {
	cases := []string{
		strings.Repeat("\xff", 4*maxEchoBytes),
		strings.Repeat("a", maxEchoBytes-1) + "\xe2\x82" + strings.Repeat("b", 16), // truncated 3-byte rune at the boundary
		strings.Repeat("a", maxEchoBytes-2) + "\xff" + strings.Repeat("c", 16),     // U+FFFD would not fit
		strings.Repeat("x\x80", maxEchoBytes),
		strings.Repeat("\xf0\x9f\x98", maxEchoBytes), // repeated truncated 4-byte rune
	}
	for _, s := range cases {
		got := truncateForEcho(s, maxEchoBytes)
		if !utf8.ValidString(got) {
			t.Fatalf("truncateForEcho(%q...) produced invalid UTF-8 %q", s[:8], got)
		}
		if len(got) > maxEchoBytes+len(echoTruncationSuffix) {
			t.Fatalf("truncateForEcho(%q...) len %d > %d", s[:8], len(got), maxEchoBytes+len(echoTruncationSuffix))
		}
		if !strings.HasSuffix(got, echoTruncationSuffix) {
			t.Fatalf("truncateForEcho(%q...) = %q, want %q suffix", s[:8], got, echoTruncationSuffix)
		}
	}
	// Invalid bytes become U+FFFD at their 3-byte encoded width.
	if got, want := truncateForEcho(strings.Repeat("\xff", 200), maxEchoBytes), strings.Repeat("�", maxEchoBytes/3)+echoTruncationSuffix; got != want {
		t.Fatalf("truncateForEcho(200 x 0xff) = %q, want %q", got, want)
	}
}

func FuzzTruncateForEcho(f *testing.F) {
	f.Add("foo.bar", maxEchoBytes)
	f.Add(strings.Repeat("😀", 64), maxEchoBytes)
	f.Add(strings.Repeat("\xff", 300), 7)
	f.Add("abc", 0)
	f.Add("abc", -5)
	f.Add("", -5)
	f.Fuzz(func(t *testing.T, s string, maxBytes int) {
		got := truncateForEcho(s, maxBytes)
		limit := maxBytes
		if limit < 0 {
			limit = 0
		}
		if len(s) <= limit {
			if got != s {
				t.Fatalf("short input rewritten: %q -> %q", s, got)
			}
			return
		}
		if !utf8.ValidString(got) {
			t.Fatalf("invalid UTF-8 output %q", got)
		}
		prefix, ok := strings.CutSuffix(got, echoTruncationSuffix)
		if !ok || len(prefix) > limit {
			t.Fatalf("output %q exceeds bound %d or lacks suffix", got, limit)
		}
		if utf8.ValidString(s) && !strings.HasPrefix(s, prefix) {
			t.Fatalf("output prefix %q is not a prefix of valid input", prefix)
		}
	})
}

// TestRealNamesFitEchoBound guards parity: every registered method and every
// subscription stream name must be echoed unchanged.
func TestRealNamesFitEchoBound(t *testing.T) {
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	enabled := make(map[string]bool)
	for _, ns := range AllNamespaces() {
		enabled[ns] = true
	}
	registerAllAPIs(d, &Backend{}, NewSubscriptionManager(4, 16), enabled, ledgerAPIOptions{
		publish: newPublishAdmissionLimits(0, 0),
	})
	names := d.MethodNames()
	if len(names) == 0 {
		t.Fatal("no registered methods")
	}
	foundLongest := false
	for _, name := range names {
		if name == longestRealMethod {
			foundLongest = true
		}
		if truncateForEcho(name, maxEchoBytes) != name {
			t.Fatalf("real method %q (%d bytes) would be truncated", name, len(name))
		}
	}
	if !foundLongest {
		t.Fatalf("%q is not registered", longestRealMethod)
	}
	for _, stream := range []string{SubStreamMomentums, SubStreamAllAccountBlocks, SubStreamAccountBlocksByAddr, SubStreamUnreceivedBlocksAddr} {
		if truncateForEcho(stream, maxEchoBytes) != stream {
			t.Fatalf("real stream %q would be truncated", stream)
		}
	}
}

func decodeBoundedErrorResponse(t *testing.T, raw []byte) RPCResponse {
	t.Helper()
	if !utf8.Valid(raw) {
		t.Fatalf("response is not valid UTF-8")
	}
	var resp RPCResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal response: %v (%d bytes)", err, len(raw))
	}
	if resp.Error == nil {
		t.Fatalf("response has no error: %s", raw)
	}
	if !utf8.ValidString(resp.Error.Message) {
		t.Fatalf("error message is not valid UTF-8: %q", resp.Error.Message)
	}
	return resp
}

func TestUnknownMethodMessageUnchangedForNormalNames(t *testing.T) {
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	for _, name := range []string{
		"foo.bar",
		longestRealMethod, // not registered on this dispatcher
		strings.Repeat("m", maxEchoBytes),
		strings.Repeat("é", maxEchoBytes/2),
	} {
		req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": name, "params": []any{}})
		raw, ok := d.HandlePayload(context.Background(), req)
		if !ok {
			t.Fatalf("%q: no response", name)
		}
		resp := decodeBoundedErrorResponse(t, raw)
		want := fmt.Sprintf("the method %s does not exist/is not available", name)
		if resp.Error.Code != ErrCodeMethodNotFound || resp.Error.Message != want {
			t.Fatalf("%q: got (%d, %q), want (%d, %q)", name, resp.Error.Code, resp.Error.Message, ErrCodeMethodNotFound, want)
		}
	}
}

func TestOversizedUnknownMethodBoundedResponse(t *testing.T) {
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	method := strings.Repeat("<", 5<<20)
	wantMsg := "the method " + strings.Repeat("<", maxEchoBytes) + echoTruncationSuffix + " does not exist/is not available"

	single := []byte(`{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":[]}`)
	raw, ok := d.HandlePayload(context.Background(), single)
	if !ok {
		t.Fatal("single: no response")
	}
	if len(raw) >= maxBoundedResponseBytes {
		t.Fatalf("single: response is %d bytes, want < %d", len(raw), maxBoundedResponseBytes)
	}
	resp := decodeBoundedErrorResponse(t, raw)
	if resp.Error.Code != ErrCodeMethodNotFound || resp.Error.Message != wantMsg {
		t.Fatalf("single: got (%d, %q), want (%d, %q)", resp.Error.Code, resp.Error.Message, ErrCodeMethodNotFound, wantMsg)
	}
	if string(resp.ID) != "1" {
		t.Fatalf("single: id = %s, want 1", resp.ID)
	}

	batch := []byte(`[{"jsonrpc":"2.0","id":2,"method":"` + method + `"}]`)
	raw, ok = d.HandlePayload(context.Background(), batch)
	if !ok {
		t.Fatal("batch: no response")
	}
	if len(raw) >= maxBoundedResponseBytes {
		t.Fatalf("batch: response is %d bytes, want < %d", len(raw), maxBoundedResponseBytes)
	}
	var out []RPCResponse
	if err := json.Unmarshal(raw, &out); err != nil || len(out) != 1 || out[0].Error == nil {
		t.Fatalf("batch: unmarshal %v, resp %s", err, raw)
	}
	if out[0].Error.Code != ErrCodeMethodNotFound || out[0].Error.Message != wantMsg {
		t.Fatalf("batch: got (%d, %q), want (%d, %q)", out[0].Error.Code, out[0].Error.Message, ErrCodeMethodNotFound, wantMsg)
	}

	// Notifications for unknown methods stay silent.
	if raw, ok := d.HandlePayload(context.Background(), []byte(`{"jsonrpc":"2.0","method":"`+method+`"}`)); ok {
		t.Fatalf("notification: unexpected response of %d bytes", len(raw))
	}
}

func TestOversizedMultiByteUnknownMethodValidUTF8(t *testing.T) {
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	for _, r := range []string{"é", "€", "😀"} {
		method := "a" + strings.Repeat(r, (1<<20)/len(r)) // offsets the rune grid so a rune straddles byte 128
		req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 3, "method": method})
		raw, ok := d.HandlePayload(context.Background(), req)
		if !ok {
			t.Fatalf("%q: no response", r)
		}
		if len(raw) >= maxBoundedResponseBytes {
			t.Fatalf("%q: response is %d bytes, want < %d", r, len(raw), maxBoundedResponseBytes)
		}
		resp := decodeBoundedErrorResponse(t, raw)
		want := "the method " + truncateForEcho(method, maxEchoBytes) + " does not exist/is not available"
		if resp.Error.Code != ErrCodeMethodNotFound || resp.Error.Message != want {
			t.Fatalf("%q: got (%d, %q), want %q", r, resp.Error.Code, resp.Error.Message, want)
		}
	}
}

func TestLedgerSubscribeUnknownStreamBounded(t *testing.T) {
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	registerLedgerAPI(d, &Backend{}, NewSubscriptionManager(4, 16), ledgerAPIOptions{
		publish: newPublishAdmissionLimits(0, 0),
	})
	ctx := withWSConn(context.Background(), &wsConn{id: 1})

	call := func(stream string) []byte {
		t.Helper()
		req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 9, "method": "ledger.subscribe", "params": []any{stream}})
		raw, ok := d.HandlePayload(ctx, req)
		if !ok {
			t.Fatalf("ledger.subscribe(%.16q): no response", stream)
		}
		return raw
	}

	for _, stream := range []string{"bogusStream", "", strings.Repeat("s", maxEchoBytes)} {
		resp := decodeBoundedErrorResponse(t, call(stream))
		// The existing v1 wording "the subscription %s does not exist/is not available"
		// is preserved unchanged; this PR only bounds the echoed stream name.
		want := fmt.Sprintf("the subscription %s does not exist/is not available", stream)
		if resp.Error.Code != ErrCodeMethodNotFound || resp.Error.Message != want {
			t.Fatalf("stream %q: got (%d, %q), want (%d, %q)", stream, resp.Error.Code, resp.Error.Message, ErrCodeMethodNotFound, want)
		}
	}

	// 1 MiB of '<' marshals to ~6 MiB of < escapes in the request built by
	// call, keeping the payload under the 15 MiB WS frame limit.
	for _, stream := range []string{strings.Repeat("<", 1<<20), "x" + strings.Repeat("😀", 1<<18)} {
		raw := call(stream)
		if len(raw) >= maxBoundedResponseBytes {
			t.Fatalf("oversized stream: response is %d bytes, want < %d", len(raw), maxBoundedResponseBytes)
		}
		resp := decodeBoundedErrorResponse(t, raw)
		want := "the subscription " + truncateForEcho(stream, maxEchoBytes) + " does not exist/is not available"
		if resp.Error.Code != ErrCodeMethodNotFound || resp.Error.Message != want {
			t.Fatalf("oversized stream: got (%d, %q), want (%d, %q)", resp.Error.Code, resp.Error.Message, ErrCodeMethodNotFound, want)
		}
	}
}

func TestSubscriptionManagerUnknownStreamBounded(t *testing.T) {
	sm := NewSubscriptionManager(4, 16)
	send := func([]byte) {}

	_, err := sm.Subscribe(1, "bogus", types.ZeroAddress, send)
	re, ok := err.(*RPCError)
	if !ok || re.Code != ErrCodeMethodNotFound || re.Message != `unknown subscription stream "bogus"` {
		t.Fatalf("Subscribe(bogus) = %v", err)
	}

	_, err = sm.Subscribe(1, strings.Repeat("<", 5<<20), types.ZeroAddress, send)
	re, ok = err.(*RPCError)
	want := fmt.Sprintf("unknown subscription stream %q", strings.Repeat("<", maxEchoBytes)+echoTruncationSuffix)
	if !ok || re.Code != ErrCodeMethodNotFound || re.Message != want {
		t.Fatalf("Subscribe(5 MiB) = %v, want %q", err, want)
	}
}

func TestSanitizeJSONErrBoundsNumberLiteral(t *testing.T) {
	// Normal overflowing literals keep their exact message.
	_, err := decodeArg[uint64]([]json.RawMessage{json.RawMessage("18446744073709551616")}, 0)
	if want := "invalid argument 0: cannot unmarshal number 18446744073709551616 into expected type"; err == nil || err.(*RPCError).Message != want {
		t.Fatalf("decodeArg(2^64) = %v, want %q", err, want)
	}

	huge := strings.Repeat("9", 5<<20)
	_, err = decodeArg[uint64]([]json.RawMessage{json.RawMessage(huge)}, 0)
	re, ok := err.(*RPCError)
	if !ok || re.Code != ErrCodeInvalidParams {
		t.Fatalf("decodeArg(5 MiB number) = %v, want -32602", err)
	}
	wantValue := truncateForEcho("number "+huge, maxEchoBytes)
	if want := "invalid argument 0: cannot unmarshal " + wantValue + " into expected type"; re.Message != want {
		t.Fatalf("decodeArg(5 MiB number) message len %d = %.200q, want %q", len(re.Message), re.Message, want)
	}

	// Struct-field path (ledger.publishRawTransaction wire block).
	_, err = ParseIncomingAccountBlockJSON(json.RawMessage(`{"height":` + huge + `}`))
	re, ok = err.(*RPCError)
	if !ok || re.Code != ErrCodeInvalidParams {
		t.Fatalf("ParseIncomingAccountBlockJSON(huge height) = %v, want -32602", err)
	}
	if want := "invalid argument 0: cannot unmarshal " + wantValue + " into field height"; re.Message != want {
		t.Fatalf("ParseIncomingAccountBlockJSON(huge height) message len %d = %.200q, want %q", len(re.Message), re.Message, want)
	}

	// End to end through the dispatcher.
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	d.RegisterMethod("test.uint", func(_ context.Context, raw json.RawMessage) (any, error) {
		params, err := decodeParams(raw, 1, 1)
		if err != nil {
			return nil, err
		}
		v, err := decodeArg[uint64](params, 0)
		return v, err
	})
	raw, ok := d.HandlePayload(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"test.uint","params":[`+huge+`]}`))
	if !ok || len(raw) >= maxBoundedResponseBytes {
		t.Fatalf("test.uint(5 MiB number): ok=%v len=%d, want bounded response", ok, len(raw))
	}
	if resp := decodeBoundedErrorResponse(t, raw); resp.Error.Code != ErrCodeInvalidParams {
		t.Fatalf("test.uint(5 MiB number): code %d, want -32602", resp.Error.Code)
	}
}
