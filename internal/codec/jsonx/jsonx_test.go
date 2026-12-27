package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

func TestCaseFoldingAndFieldMatching(t *testing.T) {
	t.Parallel()

	if !EqualFoldASCII("amount", "AMOUNT") || !EqualFoldASCII("ProjectID", "projectId") {
		t.Fatalf("EqualFoldASCII failed on ASCII case pairs")
	}
	if EqualFoldASCII("amount", "amounts") || EqualFoldASCII("amount", "amounx") {
		t.Fatalf("EqualFoldASCII matched unequal strings")
	}

	// Exact match wins even if a case-folded candidate appears earlier in declaration order.
	fields := []string{"Amount", "amount", "chainIdentifier", "descendantBlocks"}
	if got := MatchField("amount", fields); got != 1 {
		t.Fatalf("exact MatchField(amount) = %d, want 1", got)
	}
	// Case-folded fallback picks first matching field in declaration order.
	if got := MatchField("AMOUNT", fields); got != 0 {
		t.Fatalf("folded MatchField(AMOUNT) = %d, want 0", got)
	}
	if got := MatchField("CHAINIDENTIFIER", fields); got != 2 {
		t.Fatalf("folded MatchField(CHAINIDENTIFIER) = %d, want 2", got)
	}
	if got := MatchField("unknownField", fields); got != -1 {
		t.Fatalf("unknown MatchField = %d, want -1", got)
	}
}

func TestAmountMaxDigits77Vs78(t *testing.T) {
	t.Parallel()

	d76 := strings.Repeat("9", 76)
	d77 := strings.Repeat("9", 77)
	u, err := ParseAmountUint256(d77)
	if err != nil || u.String() != d77 {
		t.Fatalf("ParseAmountUint256(77 nines) = (%s, %v)", u, err)
	}
	bi, err := ParseAmountBigInt("-" + d77)
	if err != nil || bi.String() != "-"+d77 {
		t.Fatalf("ParseAmountBigInt(-77 nines) = (%v, %v)", bi, err)
	}
	// Leading '+' counts toward the 77-character cap: "+" + 76 digits (77 chars) passes,
	// while "+" + 77 digits (78 chars) is rejected!
	biPlus76, err := ParseAmountBigInt("+" + d76)
	if err != nil || biPlus76.String() != d76 {
		t.Fatalf("ParseAmountBigInt(+76 nines) = (%v, %v)", biPlus76, err)
	}
	uPlus76, err := ParseAmountUint256("+" + d76)
	if err != nil || uPlus76.String() != d76 {
		t.Fatalf("ParseAmountUint256(+76 nines) = (%s, %v)", uPlus76, err)
	}

	// Optional '+' and "-0" / "-00" accepted cleanly.
	for _, tc := range []struct {
		s    string
		want uint64
	}{
		{"+100", 100},
		{"+0", 0},
		{"-0", 0},
		{"-00", 0},
	} {
		if err := CheckAmountDigits(tc.s); err != nil {
			t.Fatalf("CheckAmountDigits(%q) = %v, want nil", tc.s, err)
		}
		gotU, err := ParseAmountUint256(tc.s)
		if err != nil || gotU != common.FromUint64(tc.want) {
			t.Fatalf("ParseAmountUint256(%q) = (%v, %v), want %d", tc.s, gotU, err, tc.want)
		}
		gotB, err := ParseAmountBigInt(tc.s)
		if err != nil || gotB.Uint64() != tc.want {
			t.Fatalf("ParseAmountBigInt(%q) = (%v, %v), want %d", tc.s, gotB, err, tc.want)
		}
	}

	// All over-cap strings (>77 chars without '-', '+' counting toward 77, >77 digits after '-')
	// must be rejected BEFORE integer parsing.
	tooLong := []string{
		strings.Repeat("0", 78),
		"1" + strings.Repeat("0", 77),
		strings.Repeat("9", 78),
		common.MaxUint256().String(), // 78 digits
		"+" + strings.Repeat("0", 77),
		"+" + d77,
		"+" + strings.Repeat("0", 78),
		"+" + strings.Repeat("9", 78),
		"-" + strings.Repeat("0", 78),
		"-" + strings.Repeat("9", 78),
	}
	for _, s := range tooLong {
		if err := CheckAmountDigits(s); !errors.Is(err, ErrAmountTooManyDigits) {
			t.Fatalf("CheckAmountDigits(%q) = %v, want ErrAmountTooManyDigits", s, err)
		}
		if _, err := ParseAmountUint256(s); !errors.Is(err, ErrAmountTooManyDigits) {
			t.Fatalf("ParseAmountUint256(%q) = %v, want ErrAmountTooManyDigits", s, err)
		}
		if _, err := ParseAmountBigInt(s); !errors.Is(err, ErrAmountTooManyDigits) {
			t.Fatalf("ParseAmountBigInt(%q) = %v, want ErrAmountTooManyDigits", s, err)
		}
	}

	// Negative non-zero valid-length string rejected by Uint256 parser, accepted by BigInt parser.
	if _, err := ParseAmountUint256("-1"); !errors.Is(err, common.ErrNegativeUint256) {
		t.Fatalf("ParseAmountUint256(-1) = %v, want ErrNegativeUint256", err)
	}

	// Malformed strings.
	for _, bad := range []string{"", "-", "+", "++1", "+-1", "-+1", "12a", " 1", "1 "} {
		if err := CheckAmountDigits(bad); !errors.Is(err, ErrInvalidAmount) {
			t.Fatalf("CheckAmountDigits(%q) = %v, want ErrInvalidAmount", bad, err)
		}
		if _, err := ParseAmountBigInt(bad); !errors.Is(err, ErrInvalidAmount) {
			t.Fatalf("ParseAmountBigInt(%q) = %v, want ErrInvalidAmount", bad, err)
		}
	}
}

func TestIsValidJSONMatchesGoEncodingJSON(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"empty_object", `{}`, true},
		{"empty_array", `[]`, true},
		{"empty_string_value", `""`, true},
		{"null", `null`, true},
		{"true", `true`, true},
		{"false", `false`, true},
		{"zero", `0`, true},
		{"neg_zero", `-0`, true},
		{"max_float64", `1.7976931348623157e+308`, true},
		{"neg_max_float64", `-1.7976931348623157e+308`, true},
		{"underflow_to_zero", `1e-400`, true},
		{"subnormal", `1e-324`, true},
		{"nested_bridge_meta", `{"name":"Ethereum","decimals":18,"tags":["evm","l1"],"active":true,"extra":null}`, true},
		{"escapes_and_unicode", `{"s":"a\"b\\c\/d\be\ff\ng\rh\ti\u0041\uD83D\uDE00"}`, true},
		{"lone_surrogate", `"\uD800"`, true},
		{"raw_high_byte", "\"\xff\"", true},
		{"overflow_pos_inf", `1e309`, false},
		{"overflow_neg_inf", `-1e309`, false},
		{"overflow_just_over_max_float64", `1.7976931348623159e+308`, false},
		{"overflow_nested_in_object", `{"fee": 1e309}`, false},
		{"empty_input", ``, false},
		{"whitespace_only", "   \t\r\n ", false},
		{"trailing_object", `{} {}`, false},
		{"trailing_number", `123 456`, false},
		{"trailing_keyword", `true false`, false},
		{"concat_keywords", `truefalse`, false},
		{"leading_zero", `01`, false},
		{"neg_leading_zero", `-01`, false},
		{"leading_plus", `+1`, false},
		{"trailing_dot", `1.`, false},
		{"leading_dot", `.1`, false},
		{"incomplete_exp", `1e`, false},
		{"incomplete_exp_sign", `1e+`, false},
		{"bare_minus", `-`, false},
		{"trailing_comma_arr", `[1,]`, false},
		{"trailing_comma_obj", `{"a":1,}`, false},
		{"missing_colon", `{"a" 1}`, false},
		{"unquoted_key", `{a:1}`, false},
		{"unescaped_newline", "\"a\nb\"", false},
		{"unescaped_nul", "\"a\x00b\"", false},
		{"bad_escape", `"\x41"`, false},
		{"bad_unicode_hex", `"\u123g"`, false},
		{"short_unicode_hex", `"\u123"`, false},
		{"unterminated_string", `"abc`, false},
		{"unterminated_array", `[1, 2`, false},
		{"unterminated_object", `{"a": 1`, false},
		{"mismatched_close", `{"a": [1}}`, false},
		{"nan", `NaN`, false},
		{"infinity", `Infinity`, false},
		{"neg_infinity", `-Infinity`, false},
		{"bad_true", `tru`, false},
		{"bad_false", `falsx`, false},
		{"bad_null", `nul`, false},
	}

	for _, tc := range cases {
		got := IsValidJSON(tc.in)
		if got != tc.want {
			t.Fatalf("IsValidJSON(%s %q) = %v, want %v", tc.name, tc.in, got, tc.want)
		}
		// Cross-check against Go stdlib encoding/json.Unmarshal into any.
		var v any
		goOK := json.Unmarshal([]byte(tc.in), &v) == nil
		if got != goOK {
			t.Fatalf("IsValidJSON(%s %q) = %v disagrees with encoding/json.Unmarshal (%v)", tc.name, tc.in, got, goOK)
		}
	}
}

func TestCheckDepthAndIterativeNesting10000(t *testing.T) {
	t.Parallel()

	// Exact depth 10,000 nested arrays passes without stack overflow.
	const depth = MaxDescendantDepth
	deepArr := make([]byte, 0, depth*2+1)
	deepArr = append(deepArr, bytes.Repeat([]byte{'['}, depth)...)
	deepArr = append(deepArr, '1')
	deepArr = append(deepArr, bytes.Repeat([]byte{']'}, depth)...)

	if err := CheckDepth(deepArr, depth); err != nil {
		t.Fatalf("CheckDepth at %d failed: %v", depth, err)
	}
	if !IsValidJSONBytes(deepArr) {
		t.Fatalf("IsValidJSONBytes failed at depth %d", depth)
	}

	// Depth 10,001 MUST fail with ErrMaxDepthExceeded.
	tooDeepArr := make([]byte, 0, (depth+1)*2)
	tooDeepArr = append(tooDeepArr, bytes.Repeat([]byte{'['}, depth+1)...)
	tooDeepArr = append(tooDeepArr, bytes.Repeat([]byte{']'}, depth+1)...)
	if err := CheckDepth(tooDeepArr, depth); !errors.Is(err, ErrMaxDepthExceeded) {
		t.Fatalf("CheckDepth at %d err = %v, want ErrMaxDepthExceeded", depth+1, err)
	}
	if IsValidJSONBytes(tooDeepArr) {
		t.Fatalf("IsValidJSONBytes unexpectedly accepted depth %d", depth+1)
	}

	// Build a 10,000-deep AccountBlock-like descendantBlocks JSON tree and unwrap iteratively in O(N) via Cursor.
	var sb strings.Builder
	for i := 0; i < depth; i++ {
		sb.WriteString(`{"height":1,"unknown":{"skip":true},"descendantBlocks":[`)
	}
	sb.WriteString(`{"height":99999,"descendantBlocks":[]}`)
	for i := 0; i < depth; i++ {
		sb.WriteString(`]}`)
	}
	deepBlocks := []byte(sb.String())

	// Total container nesting is 2*depth + 2 ({ + [ per level, plus leaf {} and []).
	maxContainerDepth := 2*depth + 2
	if err := CheckDepth(deepBlocks, maxContainerDepth); err != nil {
		t.Fatalf("CheckDepth on 10,000-deep descendantBlocks failed: %v", err)
	}

	// Unwrap all 10,000 levels in a single O(N) streaming pass using Cursor (zero recursion).
	cur, err := NewCursor(deepBlocks, maxContainerDepth)
	if err != nil {
		t.Fatalf("NewCursor: %v", err)
	}
	blockFields := []string{"height", "descendantBlocks"}
	if err := cur.BeginObject(); err != nil {
		t.Fatalf("BeginObject root: %v", err)
	}
	levels := 0
	var leafHeight string
	for cur.Depth() > 0 {
		if cur.Depth()%2 == 1 {
			// Inside a block object.
			key, ok, err := cur.NextKey()
			if err != nil {
				t.Fatalf("NextKey at depth %d: %v", cur.Depth(), err)
			}
			if !ok {
				continue
			}
			switch MatchField(key, blockFields) {
			case 0:
				raw, err := cur.ReadRawValue()
				if err != nil {
					t.Fatalf("ReadRawValue height: %v", err)
				}
				leafHeight = string(raw)
			case 1:
				if err := cur.BeginArray(); err != nil {
					t.Fatalf("BeginArray descendantBlocks: %v", err)
				}
			default:
				if err := cur.SkipValue(); err != nil {
					t.Fatalf("SkipValue unknown: %v", err)
				}
			}
		} else {
			// Inside a descendantBlocks array.
			more, err := cur.MoreArray()
			if err != nil {
				t.Fatalf("MoreArray at depth %d: %v", cur.Depth(), err)
			}
			if !more {
				continue
			}
			levels++
			if err := cur.BeginObject(); err != nil {
				t.Fatalf("BeginObject child: %v", err)
			}
		}
	}
	if err := cur.Finish(); err != nil {
		t.Fatalf("Cursor.Finish: %v", err)
	}
	if levels != depth || leafHeight != "99999" {
		t.Fatalf("streaming unwrap: levels=%d (want %d), leafHeight=%q (want 99999)", levels, depth, leafHeight)
	}

	// Cursor error & depth-budget checks.
	if _, err := NewCursor([]byte(`{}`), -1); !errors.Is(err, ErrInvalidDepthLimit) {
		t.Fatalf("NewCursor(-1) err = %v", err)
	}
	cOver, _ := NewCursor([]byte(`{"a":{"b":1}}`), 1)
	if err := cOver.BeginObject(); err != nil {
		t.Fatalf("cOver BeginObject: %v", err)
	}
	if _, ok, err := cOver.NextKey(); err != nil || !ok {
		t.Fatalf("cOver NextKey: (%v, %v)", ok, err)
	}
	if err := cOver.SkipValue(); !errors.Is(err, ErrMaxDepthExceeded) {
		t.Fatalf("cOver SkipValue exceeding remaining budget err = %v, want ErrMaxDepthExceeded", err)
	}
	cTrail, _ := NewCursor([]byte(`{} {}`), 4)
	if b, err := cTrail.Peek(); err != nil || b != '{' {
		t.Fatalf("cTrail Peek = (%q, %v)", b, err)
	}
	_ = cTrail.BeginObject()
	_, _, _ = cTrail.NextKey()
	if err := cTrail.Finish(); !errors.Is(err, ErrTrailingTokens) {
		t.Fatalf("cTrail Finish err = %v, want ErrTrailingTokens", err)
	}

	// Depth limit errors.
	if err := CheckDepth([]byte(`{}`), 0); !errors.Is(err, ErrMaxDepthExceeded) {
		t.Fatalf("CheckDepth({}, 0) err = %v", err)
	}
	if err := CheckDepth([]byte(`1`), -1); !errors.Is(err, ErrInvalidDepthLimit) {
		t.Fatalf("CheckDepth(-1) err = %v", err)
	}
}

func TestIterObjectDuplicateKeysAndErrors(t *testing.T) {
	t.Parallel()

	// Duplicate keys: last occurrence wins; unknown keys ignored; escaped keys decoded.
	raw := []byte(`{"Amount": "10", "unknown": {"nested": [1,2,3]}, "amount": "20", "a\u006dount": "30"}`)
	fields := []string{"amount"}
	var finalAmount string
	err := IterObject(raw, 16, func(key string, rawVal []byte) error {
		if MatchField(key, fields) == 0 {
			finalAmount = string(rawVal)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("IterObject: %v", err)
	}
	if finalAmount != `"30"` {
		t.Fatalf("last-key-wins amount = %q, want \"30\"", finalAmount)
	}

	// Empty object and empty array.
	if err := IterObject([]byte(` { } `), 1, func(string, []byte) error {
		t.Fatalf("callback invoked on empty object")
		return nil
	}); err != nil {
		t.Fatalf("empty IterObject: %v", err)
	}
	if err := IterArray([]byte(` [ ] `), 1, func(int, []byte) error {
		t.Fatalf("callback invoked on empty array")
		return nil
	}); err != nil {
		t.Fatalf("empty IterArray: %v", err)
	}

	// Error cases.
	if err := IterObject([]byte(`[]`), 1, nil); !errors.Is(err, ErrExpectedObject) {
		t.Fatalf("IterObject([]) err = %v", err)
	}
	if err := IterArray([]byte(`{}`), 1, nil); !errors.Is(err, ErrExpectedArray) {
		t.Fatalf("IterArray({}) err = %v", err)
	}
	if err := IterObject([]byte(`{} {}`), 1, nil); !errors.Is(err, ErrTrailingTokens) {
		t.Fatalf("IterObject trailing err = %v", err)
	}
	if err := IterObject([]byte(`{"a":1} {}`), 1, nil); !errors.Is(err, ErrTrailingTokens) {
		t.Fatalf("IterObject trailing after kv err = %v", err)
	}
	if err := IterArray([]byte(`[] []`), 1, nil); !errors.Is(err, ErrTrailingTokens) {
		t.Fatalf("IterArray trailing err = %v", err)
	}
	if err := IterArray([]byte(`[1] 2`), 1, nil); !errors.Is(err, ErrTrailingTokens) {
		t.Fatalf("IterArray trailing after elem err = %v", err)
	}
	if err := IterObject([]byte(`{"a":1,}`), 1, nil); !errors.Is(err, ErrInvalidJSON) {
		t.Fatalf("IterObject trailing comma err = %v", err)
	}
	if err := IterArray([]byte(`[1,]`), 1, nil); !errors.Is(err, ErrInvalidJSON) {
		t.Fatalf("IterArray trailing comma err = %v", err)
	}
	if err := IterObject([]byte(`{}`), -1, nil); !errors.Is(err, ErrInvalidDepthLimit) {
		t.Fatalf("IterObject(-1) err = %v", err)
	}
	if err := IterArray([]byte(`[]`), -1, nil); !errors.Is(err, ErrInvalidDepthLimit) {
		t.Fatalf("IterArray(-1) err = %v", err)
	}

	stopErr := errors.New("stop early")
	if err := IterObject([]byte(`{"a":1,"b":2}`), 1, func(string, []byte) error { return stopErr }); !errors.Is(err, stopErr) {
		t.Fatalf("IterObject callback err = %v, want stopErr", err)
	}
	if err := IterArray([]byte(`[1,2]`), 1, func(int, []byte) error { return stopErr }); !errors.Is(err, stopErr) {
		t.Fatalf("IterArray callback err = %v, want stopErr", err)
	}
}

var (
	benchJSONSinkBool bool
	benchJSONSinkInt  int
	benchJSONSinkU256 common.Uint256
)

func BenchmarkIsValidJSON(b *testing.B) {
	s := `{"name":"Ethereum","chainId":1,"contract":"0x1234567890abcdef1234567890abcdef12345678","active":true}`
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchJSONSinkBool = IsValidJSON(s)
	}
}

func BenchmarkMatchField(b *testing.B) {
	fields := []string{"version", "chainIdentifier", "blockType", "hash", "previousHash", "height", "amount", "descendantBlocks"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchJSONSinkInt = MatchField("DESCENDANTBLOCKS", fields)
	}
}

func BenchmarkParseAmountUint256(b *testing.B) {
	s := "57896044618658097711785492504343953926634992332820282019728792003956564819967"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchJSONSinkU256, _ = ParseAmountUint256(s)
	}
}
