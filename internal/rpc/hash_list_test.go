package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// legacyDecodePillarVoteHashes is the embedded.accelerator.getPillarVotes
// hash-list decoding that decodeHashListArg replaced, kept verbatim as a parity
// oracle. It decodes every element into a json.RawMessage before checking the
// cap, which is the LUP-203 (#66) allocation bug.
func legacyDecodePillarVoteHashes(params []json.RawMessage) ([]types.Hash, error) {
	rawHashes, err := decodeArg[[]json.RawMessage](params, 1)
	if err != nil {
		return nil, err
	}
	if len(rawHashes) > MaxPillarVoteHashes {
		return nil, &RPCError{Code: ErrCodeDefault, Message: fmt.Sprintf("hashes count %d exceeds max %d", len(rawHashes), MaxPillarVoteHashes)}
	}
	hashes := make([]types.Hash, len(rawHashes))
	for i, rh := range rawHashes {
		if isJSONNull(rh) {
			hashes[i] = types.ZeroHash
			continue
		}
		var hs string
		if err := json.Unmarshal(rh, &hs); err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 1: %s", sanitizeJSONErr(err))}
		}
		h, err := types.HexToHash(hs)
		if err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 1: invalid hash at index %d: %v", i, err)}
		}
		hashes[i] = h
	}
	return hashes, nil
}

func hashListTestHash(i int) types.Hash {
	var h types.Hash
	h[0] = 0xab
	h[28], h[29], h[30], h[31] = byte(i>>24), byte(i>>16), byte(i>>8), byte(i)
	return h
}

// hashListJSON builds a JSON array of n entries, entry i rendered by elem(i).
func hashListJSON(n int, elem func(i int) string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(elem(i))
	}
	b.WriteByte(']')
	return b.String()
}

func quotedTestHash(i int) string { return `"` + hashListTestHash(i).String() + `"` }

// escapedHashToken spells h as a JSON string with every hex digit written as a
// six-byte \u00XX escape. That is the longest JSON spelling of a valid hash:
// maxQuotedHashLen (386) bytes.
func escapedHashToken(h types.Hash) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range h.String() {
		fmt.Fprintf(&b, `\u%04x`, c)
	}
	b.WriteByte('"')
	return b.String()
}

// repeatedArrayJSON returns a JSON array of n copies of elem.
func repeatedArrayJSON(elem string, n int) string {
	return "[" + strings.Repeat(elem+",", n-1) + elem + "]"
}

// fillArrayJSON returns the longest JSON array of copies of elem that fits in
// size bytes, and its element count.
func fillArrayJSON(size int, elem string) (string, int) {
	n := (size - 1) / (len(elem) + 1)
	return repeatedArrayJSON(elem, n), n
}

func nestedArrayJSON(depth int) string {
	return strings.Repeat("[", depth) + strings.Repeat("]", depth)
}

func hashListParams(arg string) []json.RawMessage {
	return []json.RawMessage{json.RawMessage(`"Alpha"`), json.RawMessage(arg)}
}

func rpcErrorOf(t testing.TB, err error) *RPCError {
	t.Helper()
	if err == nil {
		return nil
	}
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error %T %v is not an *RPCError", err, err)
	}
	return rpcErr
}

func assertSameHashListResult(t *testing.T, name string, got []types.Hash, gotErr error, want []types.Hash, wantErr error) {
	t.Helper()
	g, w := rpcErrorOf(t, gotErr), rpcErrorOf(t, wantErr)
	switch {
	case g == nil && w == nil:
	case g == nil || w == nil:
		t.Fatalf("%s: error = %v, legacy error = %v", name, gotErr, wantErr)
	case g.Code != w.Code || g.Message != w.Message:
		t.Fatalf("%s: error = (%d, %q), legacy = (%d, %q)", name, g.Code, g.Message, w.Code, w.Message)
	}
	if len(got) != len(want) {
		t.Fatalf("%s: decoded %d hashes, legacy decoded %d", name, len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: hash %d = %s, legacy = %s", name, i, got[i], want[i])
		}
	}
}

// hashListParityCases covers boundaries, null and [] handling, element errors,
// escaped and over-long string entries, non-arrays, malformed JSON, trailing
// tokens, nesting depth and precedence between those errors.
func hashListParityCases() []struct{ name, arg string } {
	over := hashListJSON(MaxPillarVoteHashes+1, quotedTestHash)
	escaped := escapedHashToken(hashListTestHash(7))
	return []struct{ name, arg string }{
		{"empty raw", ``},
		{"whitespace raw", " \t\n"},
		{"null", `null`},
		{"padded null", " null\n"},
		{"empty array", `[]`},
		{"padded empty array", " [ \n ] "},
		{"one null", `[null]`},
		{"padded null entry", "[ null\t]"},
		{"one hash", `[` + quotedTestHash(1) + `]`},
		{"uppercase hash", `["` + strings.ToUpper(hashListTestHash(2).String()) + `"]`},
		{"one unicode-escaped digit", `["\u0030` + strings.Repeat("0", 63) + `"]`},
		{"escaped uppercase digit", `["\u0041` + strings.Repeat("0", 63) + `"]`},
		{"fully escaped hash, 386 bytes", `[` + escaped + `]`},
		{"fully escaped hash padded", "[ \n" + escaped + "\t ]"},
		{"fully escaped hash among others", `[` + quotedTestHash(1) + `,` + escaped + `,null]`},
		{"387 bytes: 64 escapes and a digit", `[` + strings.TrimSuffix(escaped, `"`) + `0"]`},
		{"387 bytes: escapes then a bad hash", `[null,` + strings.TrimSuffix(escaped, `"`) + `g"]`},
		{"387 bytes: 62 escapes, a surrogate pair and a digit", `["` + strings.Repeat(`\u0030`, 62) + `\ud83d\ude00` + `0"]`},
		{"escaped non-hex", `["` + strings.Repeat(`\u0067`, 64) + `"]`},
		{"escaped short escapes", `["` + strings.Repeat(`\/`, 64) + `"]`},
		{"long string entry", `["` + strings.Repeat("a", 3000) + `"]`},
		{"long string entry after valid", `[` + quotedTestHash(0) + `,null,"` + strings.Repeat("0", 1000) + `"]`},
		{"long string entry then number", `["` + strings.Repeat("0", 1000) + `",5]`},
		{"number then long string entry", `[5,"` + strings.Repeat("0", 1000) + `"]`},
		{"long escaped string entry", `["` + strings.Repeat(`\"[,{`, 200) + `"]`},
		{"mixed with whitespace", "\n[ " + quotedTestHash(1) + " ,\tnull , " + quotedTestHash(2) + " ]\r\n"},
		{"0 elements built", hashListJSON(0, quotedTestHash)},
		{"1 element built", hashListJSON(1, quotedTestHash)},
		{"1023 elements", hashListJSON(MaxPillarVoteHashes-1, quotedTestHash)},
		{"1024 elements", hashListJSON(MaxPillarVoteHashes, quotedTestHash)},
		{"1024 nulls", hashListJSON(MaxPillarVoteHashes, func(int) string { return "null" })},
		{"1025 elements", over},
		{"1025 numbers", hashListJSON(MaxPillarVoteHashes+1, func(int) string { return "0" })},
		{"2000 nested arrays", hashListJSON(2000, func(int) string { return "[[]]" })},
		{"1025 nested objects", hashListJSON(MaxPillarVoteHashes+1, func(int) string { return `{"a":[{"b":"],"}]}` })},
		// The count error outranks entry errors: a local compatibility choice,
		// see decodeHashListArg and TestGetPillarVotesMixedErrorPrecedence.
		{"1025 with bad first entry", hashListJSON(MaxPillarVoteHashes+1, func(i int) string {
			if i == 0 {
				return `"nothex"`
			}
			return quotedTestHash(i)
		})},
		{"1024 with bad last entry", hashListJSON(MaxPillarVoteHashes, func(i int) string {
			if i == MaxPillarVoteHashes-1 {
				return `"nothex"`
			}
			return quotedTestHash(i)
		})},
		{"1025 then trailing token", over + ` x`},
		{"syntax error past the cap", strings.TrimSuffix(hashListJSON(2000, quotedTestHash), "]") + ",]"},
		{"string with brackets and escapes", `["a,b]\"[,{"]`},
		{"1100 strings with escaped quotes", hashListJSON(1100, func(int) string { return `"\",[{\\"` })},
		{"invalid hash short", `["abcd"]`},
		{"invalid hash 0x prefix", `["0x` + hashListTestHash(3).String() + `"]`},
		{"invalid hash non-hex", `["` + strings.Repeat("g", 64) + `"]`},
		{"invalid hash at index 2", `[` + quotedTestHash(0) + `,null,"zz",7]`},
		{"invalid utf-8 in entry", "[\"\xff" + strings.Repeat("0", 63) + "\"]"},
		{"number entry", `[1]`},
		{"negative number entry", `[-1.5e3]`},
		{"bool entry", `[true]`},
		{"false entry", `[false]`},
		{"object entry", `[{}]`},
		{"array entry", `[[]]`},
		{"deep array entry", `[` + nestedArrayJSON(500) + `]`},
		{"number entry after valid", `[` + quotedTestHash(0) + `,null,5]`},
		{"non-array string", `"abc"`},
		{"padded non-array string", " \n\"abc\"\t"},
		{"long non-array string", `"` + strings.Repeat("a", 3000) + `"`},
		{"non-array hash string", quotedTestHash(4)},
		{"non-array number", `5`},
		{"non-array negative number", `-0.5`},
		{"non-array bool", `false`},
		{"non-array true", ` true`},
		{"non-array object", `{"a":[1,2]}`},
		{"malformed open", `[`},
		{"malformed trailing comma", `[1,]`},
		{"malformed leading comma", `[,1]`},
		{"malformed missing comma", `[1 2]`},
		{"malformed unterminated string", `["abc`},
		{"malformed literal", `[nul]`},
		{"malformed object", `{`},
		{"malformed non-array", `tru`},
		{"bad escape", `["\x"]`},
		{"control char in string", "[\"a\x01\"]"},
		{"trailing array", `[] []`},
		{"trailing garbage", `[]x`},
		{"trailing number", `[` + quotedTestHash(0) + `] 1`},
		{"double null", `null null`},
		{"depth 10000 entry", `[` + nestedArrayJSON(9999) + `]`},
		{"depth 10001", `[` + nestedArrayJSON(10000) + `]`},
	}
}

func TestDecodeHashListArgMatchesLegacy(t *testing.T) {
	for _, tc := range hashListParityCases() {
		params := hashListParams(tc.arg)
		got, gotErr := decodeHashListArg(params, 1, MaxPillarVoteHashes)
		want, wantErr := legacyDecodePillarVoteHashes(params)
		assertSameHashListResult(t, tc.name, got, gotErr, want, wantErr)
	}

	// An absent argument decodes like null in both.
	got, gotErr := decodeHashListArg([]json.RawMessage{json.RawMessage(`"Alpha"`)}, 1, MaxPillarVoteHashes)
	want, wantErr := legacyDecodePillarVoteHashes([]json.RawMessage{json.RawMessage(`"Alpha"`)})
	assertSameHashListResult(t, "absent", got, gotErr, want, wantErr)
}

// TestDecodeHashListArgExactResults pins the codes, messages and values on
// their own, so they do not rest only on the legacy oracle.
func TestDecodeHashListArgExactResults(t *testing.T) {
	invalidHash := func(i int) string {
		return fmt.Sprintf("invalid argument 1: invalid hash at index %d: %v", i, types.ErrInvalidHashHex)
	}
	escaped := escapedHashToken(hashListTestHash(0))
	if len(escaped) != maxQuotedHashLen || maxQuotedHashLen != 386 {
		t.Fatalf("fully escaped hash token is %d bytes, maxQuotedHashLen is %d, want both 386", len(escaped), maxQuotedHashLen)
	}
	cases := []struct {
		name    string
		arg     string
		wantLen int
		wantNil bool
		code    int
		msg     string
	}{
		{name: "null", arg: `null`, wantNil: true},
		{name: "empty array", arg: `[]`, wantLen: 0},
		{name: "0 elements", arg: hashListJSON(0, quotedTestHash), wantLen: 0},
		{name: "1 element", arg: hashListJSON(1, quotedTestHash), wantLen: 1},
		{name: "1024 elements", arg: hashListJSON(MaxPillarVoteHashes, quotedTestHash), wantLen: MaxPillarVoteHashes},
		// Real \u0030-style JSON escapes, not literal digits: the 386-byte
		// token is the longest valid spelling, and it must decode to the hash.
		{name: "fully escaped hash, 386 bytes", arg: `[` + escaped + `]`, wantLen: 1},
		{name: "fully escaped hash padded", arg: "[\n\t" + escaped + "  ,\r\n" + escapedHashToken(hashListTestHash(1)) + " ]", wantLen: 2},
		{name: "1025 elements", arg: hashListJSON(MaxPillarVoteHashes+1, quotedTestHash),
			code: ErrCodeDefault, msg: "hashes count 1025 exceeds max 1024"},
		{name: "4096 nested entries", arg: hashListJSON(4096, func(int) string { return `[{"a":[",]"]}]` }),
			code: ErrCodeDefault, msg: "hashes count 4096 exceeds max 1024"},
		// Local compatibility choice: upstream decodes every entry before
		// checking the count, so it would report the bad entry here instead.
		// See decodeHashListArg and TestGetPillarVotesMixedErrorPrecedence.
		{name: "1025 with bad first entry", arg: hashListJSON(MaxPillarVoteHashes+1, func(int) string { return `"nothex"` }),
			code: ErrCodeDefault, msg: "hashes count 1025 exceeds max 1024"},
		{name: "387 bytes: 64 escapes and a digit", arg: `[` + strings.TrimSuffix(escaped, `"`) + `0"]`,
			code: ErrCodeInvalidParams, msg: invalidHash(0)},
		{name: "387-byte token at index 1", arg: `[null,` + strings.TrimSuffix(escaped, `"`) + `0"]`,
			code: ErrCodeInvalidParams, msg: invalidHash(1)},
		{name: "invalid hash at index 2", arg: `[` + quotedTestHash(0) + `,null,"zz"]`,
			code: ErrCodeInvalidParams, msg: invalidHash(2)},
		{name: "number entry", arg: `[null,7]`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: cannot unmarshal number into expected type"},
		{name: "bool entry", arg: `[false]`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: cannot unmarshal bool into expected type"},
		{name: "array entry", arg: `[[1]]`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: cannot unmarshal array into expected type"},
		{name: "object entry", arg: `[{"a":1}]`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: cannot unmarshal object into expected type"},
		{name: "non-array string", arg: `"abc"`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: cannot unmarshal string into expected type"},
		{name: "non-array object", arg: `{}`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: cannot unmarshal object into expected type"},
		{name: "non-array number", arg: ` -1`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: cannot unmarshal number into expected type"},
		{name: "non-array bool", arg: `true`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: cannot unmarshal bool into expected type"},
		{name: "malformed", arg: `[1,]`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: invalid JSON syntax"},
		{name: "trailing garbage", arg: `[] []`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: invalid JSON syntax"},
		{name: "trailing garbage after 1025", arg: hashListJSON(MaxPillarVoteHashes+1, quotedTestHash) + `}`,
			code: ErrCodeInvalidParams, msg: "invalid argument 1: invalid JSON syntax"},
	}
	for _, tc := range cases {
		got, err := decodeHashListArg(hashListParams(tc.arg), 1, MaxPillarVoteHashes)
		if tc.msg != "" {
			rpcErr := rpcErrorOf(t, err)
			if rpcErr == nil || rpcErr.Code != tc.code || rpcErr.Message != tc.msg {
				t.Fatalf("%s: error = %v, want (%d, %q)", tc.name, err, tc.code, tc.msg)
			}
			if got != nil {
				t.Fatalf("%s: got %d hashes alongside an error", tc.name, len(got))
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected error %v", tc.name, err)
		}
		if tc.wantNil != (got == nil) || len(got) != tc.wantLen {
			t.Fatalf("%s: got nil=%v len=%d, want nil=%v len=%d", tc.name, got == nil, len(got), tc.wantNil, tc.wantLen)
		}
		for i, h := range got {
			if h != hashListTestHash(i) {
				t.Fatalf("%s: hash %d = %s, want %s", tc.name, i, h, hashListTestHash(i))
			}
		}
	}

	// A null entry decodes to ZeroHash in place.
	got, err := decodeHashListArg(hashListParams(`[`+quotedTestHash(5)+`,null]`), 1, MaxPillarVoteHashes)
	if err != nil || len(got) != 2 || got[0] != hashListTestHash(5) || got[1] != types.ZeroHash {
		t.Fatalf("[hash,null] = (%v, %v), want [hash, ZeroHash]", got, err)
	}

	// Other caps: 0 admits only an empty list, and a negative cap is a caller
	// bug, rejected before the argument is looked at.
	if got, err := decodeHashListArg(hashListParams(`[]`), 1, 0); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("cap 0, [] = (%v, %v), want empty", got, err)
	}
	if _, err := decodeHashListArg(hashListParams(`[null]`), 1, 0); rpcErrorOf(t, err) == nil || rpcErrorOf(t, err).Message != "hashes count 1 exceeds max 0" {
		t.Fatalf("cap 0, [null] = %v, want hashes count 1 exceeds max 0", err)
	}
	for _, arg := range []string{`null`, `[]`, `[null]`} {
		got, err := decodeHashListArg(hashListParams(arg), 1, -1)
		if rpcErr := rpcErrorOf(t, err); rpcErr == nil || rpcErr.Code != ErrCodeInternalError || rpcErr.Message != "hash list cap -1 is negative" || got != nil {
			t.Fatalf("cap -1, %s = (%v, %v), want (nil, -32603 hash list cap -1 is negative)", arg, got, err)
		}
	}
}

// TestGetPillarVotesMixedErrorPrecedence pins v1's order for requests with
// more than one error: pillar name, then hash count, then entries. Upstream
// go-zenon decodes the whole []types.Hash before GetPillarVotes checks the name
// or the count, so for these requests it reports the bad entry instead. v1 had
// this order before LUP-203 (#66) and keeps it as a local compatibility
// choice. The order only matters for requests with more than one error.
func TestGetPillarVotesMixedErrorPrecedence(t *testing.T) {
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	registerEmbeddedAcceleratorAPI(d, &Backend{})
	badFirst := hashListJSON(MaxPillarVoteHashes+1, func(i int) string {
		if i == 0 {
			return `"zz"`
		}
		return quotedTestHash(i)
	})
	for _, tc := range []struct {
		name, params string
		code         int
		msg          string
	}{
		{"long name beats bad entry", `["` + strings.Repeat("p", MaxPillarNameLen+1) + `",["zz"]]`,
			ErrCodeDefault, "pillar name exceeds 40 bytes"},
		{"long name beats count", `["` + strings.Repeat("p", MaxPillarNameLen+1) + `",` + badFirst + `]`,
			ErrCodeDefault, "pillar name exceeds 40 bytes"},
		{"count beats bad entry", `["Alpha",` + badFirst + `]`,
			ErrCodeDefault, "hashes count 1025 exceeds max 1024"},
	} {
		payload := `{"jsonrpc":"2.0","id":1,"method":"embedded.accelerator.getPillarVotes","params":` + tc.params + `}`
		out, ok := d.HandlePayload(context.Background(), []byte(payload))
		want := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"error":{"code":%d,"message":%q}}`, tc.code, tc.msg)
		if !ok || string(out) != want {
			t.Fatalf("%s: response = %s, want %s", tc.name, out, want)
		}
	}
}

func TestScanValidJSONArray(t *testing.T) {
	inputs := []string{
		`[]`,
		" [ \n\t ] ",
		`[0]`,
		`[ null ]`,
		`[[]]`,
		`[{}, []]`,
		`[1,2,3]`,
		`["a,b", "c]", "\"[,"]`,
		`["\\", "\\\"", ","]`,
		`[[1,2],[3,[4,5]],{"a":1}]`,
		`[{"a":[1,2],"b":{"c":3}}]`,
		"[\n0\n,\n1\n]",
		`["\"", 1]`,
		`["a\"b,c", 2, 3]`,
		" [ \"\\u0030\" ,\t-1.5e3 , true,false,null ,{\"]\":\"[\"} ] \n",
		`[` + nestedArrayJSON(300) + `,` + nestedArrayJSON(2) + `]`,
		repeatedArrayJSON(`{"k":["]",{}]}`, 50),
	}
	for _, in := range inputs {
		if !json.Valid([]byte(in)) {
			t.Fatalf("test input %q is not valid JSON", in)
		}
		var want []json.RawMessage
		if err := json.Unmarshal([]byte(in), &want); err != nil {
			t.Fatalf("encoding/json rejects %q: %v", in, err)
		}
		for _, limit := range []int{0, 1, 2, len(want), len(want) + 1} {
			spans, count := scanValidJSONArray([]byte(in), nil, limit)
			if count != len(want) {
				t.Fatalf("scanValidJSONArray(%.60q) count = %d, encoding/json found %d elements", in, count, len(want))
			}
			if wantKept := min(limit, len(want)); len(spans) != wantKept {
				t.Fatalf("scanValidJSONArray(%.60q, limit %d) kept %d spans, want %d", in, limit, len(spans), wantKept)
			}
			for i, span := range spans {
				if string(span) != string(want[i]) {
					t.Fatalf("scanValidJSONArray(%.60q) span %d = %q, encoding/json element = %q", in, i, span, want[i])
				}
			}
		}
	}
}

type hashListAllocCase struct {
	name string
	// fullFrame marks the shapes TestDecodeHashListArgBoundedAllocations also
	// checks at the 15 MiB frame limit. The benchmarks run every shape there.
	fullFrame bool
	// build returns an argument of at most size bytes and the error it must get.
	build func(size int) (arg, wantMsg string, wantCode int)
}

// hashListAllocCases lists oversized getPillarVotes hash-list arguments that
// decodeHashListArg must reject in O(MaxPillarVoteHashes) memory: element
// counts far past the cap, elements nested thousands deep, and single huge
// strings and numbers, in and out of an array.
func hashListAllocCases() []hashListAllocCase {
	countErr := func(n int) (string, int) {
		return fmt.Sprintf("hashes count %d exceeds max %d", n, MaxPillarVoteHashes), ErrCodeDefault
	}
	argErr := func(msg string) (string, int) { return "invalid argument 1: " + msg, ErrCodeInvalidParams }
	invalidHashAt := func(i int) (string, int) {
		return argErr(fmt.Sprintf("invalid hash at index %d: %v", i, types.ErrInvalidHashHex))
	}
	filled := func(elem string) func(int) (string, string, int) {
		return func(size int) (string, string, int) {
			arg, n := fillArrayJSON(size, elem)
			msg, code := countErr(n)
			return arg, msg, code
		}
	}
	// n elements, each nested as deep as size allows, up to 5,000 levels.
	nested := func(n int, msg string, code int) func(int) (string, string, int) {
		return func(size int) (string, string, int) {
			depth := min(5000, (size-2)/(2*n+1))
			return repeatedArrayJSON(nestedArrayJSON(depth), n), msg, code
		}
	}
	wrapped := func(prefix, fill, suffix string, msg string, code int) func(int) (string, string, int) {
		return func(size int) (string, string, int) {
			n := (size - len(prefix) - len(suffix)) / len(fill)
			return prefix + strings.Repeat(fill, n) + suffix, msg, code
		}
	}
	overCountMsg, overCountCode := countErr(MaxPillarVoteHashes + 1)
	arrayMsg, arrayCode := argErr("cannot unmarshal array into expected type")
	hash0Msg, hash0Code := invalidHashAt(0)
	hash1Msg, hash1Code := invalidHashAt(1)
	numberMsg, numberCode := argErr("cannot unmarshal number into expected type")
	stringMsg, stringCode := argErr("cannot unmarshal string into expected type")
	objectMsg, objectCode := argErr("cannot unmarshal object into expected type")
	return []hashListAllocCase{
		// Element counts in the millions; "zeros" is the LUP-203 (#66) reproduction.
		{"zeros", true, filled("0")},
		{"hash strings", false, filled(quotedTestHash(9))},
		{"empty arrays", false, filled("[]")},
		{"nested objects", false, filled(`{"a":[{}]}`)},
		// Just over and at the count cap, with every element deeply nested.
		{"1025 deeply nested elements", true, nested(MaxPillarVoteHashes+1, overCountMsg, overCountCode)},
		{"1024 deeply nested elements", false, nested(MaxPillarVoteHashes, arrayMsg, arrayCode)},
		// One huge value, in an array within the count cap or on its own.
		{"single-element string", true, wrapped(`["`, "a", `"]`, hash0Msg, hash0Code)},
		{"escaped string after null", false, wrapped(`[null,"`, `\u0030`, `"]`, hash1Msg, hash1Code)},
		{"single-element number", false, wrapped(`[`, "1", `]`, numberMsg, numberCode)},
		{"non-array string", true, wrapped(`"`, "a", `"`, stringMsg, stringCode)},
		// The classic encoding/json decoder (Go 1.26, as in CI) unescapes a
		// string before reporting that it is not an array, so json.Unmarshal
		// would copy this one; the jsonv2-backed one (Go 1.27) skips it.
		{"non-array escaped string", true, wrapped(`"`, `\u0061`, `"`, stringMsg, stringCode)},
		{"non-array number", false, wrapped(``, "1", ``, numberMsg, numberCode)},
		{"non-array object", false, wrapped(`{"a":"`, "a", `"}`, objectMsg, objectCode)},
	}
}

// measureAllocs calls f runs times, after one unmeasured warm-up call if warm
// is set, and returns the mean bytes and heap objects each measured call
// allocated. Like testing.AllocsPerRun it pins GOMAXPROCS to 1 while measuring.
func measureAllocs(warm bool, runs int, f func()) (bytesPerRun, objectsPerRun uint64) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	if warm {
		f()
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < runs; i++ {
		f()
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / uint64(runs), (after.Mallocs - before.Mallocs) / uint64(runs)
}

// TestDecodeHashListArgBoundedAllocations is the LUP-203 (#66) regression: an
// oversized hash-list argument must cost O(MaxPillarVoteHashes) memory however
// it is shaped. The legacy decoder allocated about 976 MiB and 7.86M objects
// for the 15 MiB "zeros" case.
//
// Every shape is checked at 256 KiB, averaged over a few calls, and the
// fullFrame shapes again at the 15 MiB frame limit with one cold call each,
// against the same bounds, which shows nothing scales with the argument. That
// keeps this fast under -race; BenchmarkDecodeHashListArg15MiB runs every shape
// at 15 MiB with as many iterations as it needs.
func TestDecodeHashListArgBoundedAllocations(t *testing.T) {
	// The fixed costs are json.Valid's pooled scanner (sync.Pool drops items
	// at random under -race, and its depth stack grows with nesting, here up
	// to 5,000 levels), the span list (24 B per kept element) and one error.
	const (
		maxBytes   = 256 << 10 // 256 KiB, against about 976 MiB before the fix
		maxObjects = 64        // against 7.86M before the fix
	)
	check := func(tier string, size int, warm bool, runs int, tc hashListAllocCase) {
		t.Helper()
		arg, wantMsg, wantCode := tc.build(size)
		params := hashListParams(arg)
		var err error
		bytesPerRun, objectsPerRun := measureAllocs(warm, runs, func() {
			_, err = decodeHashListArg(params, 1, MaxPillarVoteHashes)
		})
		if rpcErr := rpcErrorOf(t, err); rpcErr == nil || rpcErr.Code != wantCode || rpcErr.Message != wantMsg {
			t.Fatalf("%s/%s: error = %v, want (%d, %q)", tier, tc.name, err, wantCode, wantMsg)
		}
		t.Logf("%s/%s: %d B argument: %d B, %d objects per call", tier, tc.name, len(arg), bytesPerRun, objectsPerRun)
		if bytesPerRun > maxBytes || objectsPerRun > maxObjects {
			t.Errorf("%s/%s: %d B and %d objects per call on a %d B argument, want <= %d B and <= %d objects",
				tier, tc.name, bytesPerRun, objectsPerRun, len(arg), maxBytes, maxObjects)
		}
	}
	for _, tc := range hashListAllocCases() {
		check("256KiB", 256<<10, true, 3, tc)
	}
	for _, tc := range hashListAllocCases() {
		if tc.fullFrame {
			check("15MiB", MaxWSFrameSize-64, false, 1, tc)
		}
	}
}

// getPillarVotesZerosPayload returns a getPillarVotes request of at most size
// bytes whose hash list is a `[0,0,...]` array, and that array's length.
func getPillarVotesZerosPayload(size int) ([]byte, int) {
	const prefix = `{"jsonrpc":"2.0","id":1,"method":"embedded.accelerator.getPillarVotes","params":["Alpha",`
	arg, n := fillArrayJSON(size-len(prefix)-2, "0")
	return []byte(prefix + arg + `]}`), n
}

// TestGetPillarVotesOversizedHashListBoundedEndToEnd sends a 2 MiB hash list
// through the dispatcher. The request is rejected before any chain access, so
// a bare Backend suffices. What remains allocated is the request envelope and
// the outer params array, both linear in the payload size, against about 64
// times the payload before the fix. BenchmarkGetPillarVotesOversizedHashList15MiB
// runs the same request at the 15 MiB frame limit.
func TestGetPillarVotesOversizedHashListBoundedEndToEnd(t *testing.T) {
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	registerEmbeddedAcceleratorAPI(d, &Backend{})
	payload, n := getPillarVotesZerosPayload(2 << 20)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	out, ok := d.HandlePayload(context.Background(), payload)
	runtime.ReadMemStats(&after)

	want := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"hashes count %d exceeds max %d"}}`,
		n, MaxPillarVoteHashes)
	if !ok || string(out) != want {
		t.Fatalf("response = %s, want %s", out, want)
	}
	alloc := after.TotalAlloc - before.TotalAlloc
	limit := 4 * uint64(len(payload)) // the legacy path allocated about 64x the payload
	t.Logf("%d B payload: %d B allocated (limit %d)", len(payload), alloc, limit)
	if alloc > limit {
		t.Fatalf("%d B payload allocated %d B, want <= %d", len(payload), alloc, limit)
	}
}

// FuzzDecodeHashListArgMatchesLegacy checks decodeHashListArg against the
// legacy decoder on arbitrary arguments. Plain go test runs the seed corpus.
func FuzzDecodeHashListArgMatchesLegacy(f *testing.F) {
	for _, tc := range hashListParityCases() {
		if len(tc.arg) <= 4096 {
			f.Add(tc.arg)
		}
	}
	f.Fuzz(func(t *testing.T, arg string) {
		params := hashListParams(arg)
		got, gotErr := decodeHashListArg(params, 1, MaxPillarVoteHashes)
		want, wantErr := legacyDecodePillarVoteHashes(params)
		assertSameHashListResult(t, fmt.Sprintf("%q", arg), got, gotErr, want, wantErr)
	})
}

// BenchmarkDecodeHashListArg15MiB runs every hashListAllocCases shape at the
// 15 MiB frame limit: go test -run '^$' -bench DecodeHashListArg -benchmem ./internal/rpc/
func BenchmarkDecodeHashListArg15MiB(b *testing.B) {
	for _, tc := range hashListAllocCases() {
		b.Run(tc.name, func(b *testing.B) {
			arg, _, _ := tc.build(MaxWSFrameSize - 64)
			params := hashListParams(arg)
			b.SetBytes(int64(len(arg)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, _ = decodeHashListArg(params, 1, MaxPillarVoteHashes)
			}
		})
	}
}

// BenchmarkLegacyDecodePillarVoteHashes15MiB measures the pre-fix decoder on
// the 15 MiB `[0,0,...]` reproduction for comparison (about 976 MiB/op). Run it
// only on purpose: go test -run '^$' -bench LegacyDecodePillarVoteHashes -benchmem ./internal/rpc/
func BenchmarkLegacyDecodePillarVoteHashes15MiB(b *testing.B) {
	arg, _ := fillArrayJSON(MaxWSFrameSize-64, "0")
	params := hashListParams(arg)
	b.SetBytes(int64(len(arg)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = legacyDecodePillarVoteHashes(params)
	}
}

// BenchmarkGetPillarVotesOversizedHashList15MiB sends a full-frame `[0,0,...]`
// getPillarVotes request through the dispatcher.
func BenchmarkGetPillarVotesOversizedHashList15MiB(b *testing.B) {
	d := NewDispatcher(MaxBatchCalls, MaxBatchResponseBytes)
	registerEmbeddedAcceleratorAPI(d, &Backend{})
	payload, _ := getPillarVotesZerosPayload(MaxWSFrameSize)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = d.HandlePayload(context.Background(), payload)
	}
}
