package rlp

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad hex %q: %v", s, err)
	}
	return b
}

func TestRLPCanonicalVectors(t *testing.T) {
	t.Parallel()

	// Standard Ethereum Yellow Paper canonical RLP string vectors.
	strVectors := []struct {
		in   []byte
		want string
	}{
		{[]byte{}, "80"},
		{[]byte{0x00}, "00"},
		{[]byte{0x0f}, "0f"},
		{[]byte{0x7f}, "7f"},
		{[]byte{0x80}, "8180"},
		{[]byte{0xff}, "81ff"},
		{[]byte("dog"), "83646f67"},
		{bytes.Repeat([]byte{'a'}, 55), "b7" + hex.EncodeToString(bytes.Repeat([]byte{'a'}, 55))},
		{bytes.Repeat([]byte{'a'}, 56), "b838" + hex.EncodeToString(bytes.Repeat([]byte{'a'}, 56))},
		{bytes.Repeat([]byte{'b'}, 256), "b90100" + hex.EncodeToString(bytes.Repeat([]byte{'b'}, 256))},
	}
	for idx, tc := range strVectors {
		enc := AppendBytes(nil, tc.in)
		want := mustHex(t, tc.want)
		if !bytes.Equal(enc, want) {
			t.Fatalf("strVectors[%d]: got %x, want %x", idx, enc, want)
		}
		if BytesSize(tc.in) != len(enc) {
			t.Fatalf("strVectors[%d]: BytesSize=%d != len=%d", idx, BytesSize(tc.in), len(enc))
		}
		if err := Validate(enc); err != nil {
			t.Fatalf("strVectors[%d]: Validate failed: %v", idx, err)
		}
		got, rest, err := SplitString(enc)
		if err != nil || len(rest) != 0 || !bytes.Equal(got, tc.in) {
			t.Fatalf("strVectors[%d]: SplitString = (%x, %x, %v)", idx, got, rest, err)
		}
	}

	// Standard Ethereum list vectors: [], ["cat", "dog"], [ [], [[]], [ [], [[]] ] ].
	emptyList := AppendListHeader(nil, 0)
	if !bytes.Equal(emptyList, []byte{0xc0}) || ListSize(0) != 1 {
		t.Fatalf("empty list = %x, ListSize(0)=%d", emptyList, ListSize(0))
	}

	var catDogPayload []byte
	catDogPayload = AppendBytes(catDogPayload, []byte("cat"))
	catDogPayload = AppendBytes(catDogPayload, []byte("dog"))
	catDog := AppendList(nil, catDogPayload)
	if !bytes.Equal(catDog, mustHex(t, "c88363617483646f67")) || ListSize(uint64(len(catDogPayload))) != uint64(len(catDog)) {
		t.Fatalf("cat/dog list = %x", catDog)
	}
	if err := Validate(catDog); err != nil {
		t.Fatalf("Validate(catDog): %v", err)
	}

	// Set-theoretic representation of 3: [ [], [[]], [ [], [[]] ] ] -> c7c0c1c0c3c0c1c0.
	setThree := mustHex(t, "c7c0c1c0c3c0c1c0")
	if err := Validate(setThree); err != nil {
		t.Fatalf("Validate(setThree): %v", err)
	}

	// Long list (> 55 bytes payload) round-trip.
	longElem := AppendBytes(nil, bytes.Repeat([]byte{0xab}, 60))
	longList := AppendList(nil, longElem)
	if uint64(len(longList)) != ListSize(uint64(len(longElem))) {
		t.Fatalf("ListSize mismatch for long list")
	}
	if err := Validate(longList); err != nil {
		t.Fatalf("Validate(longList): %v", err)
	}
	inner, rest, err := SplitList(longList)
	if err != nil || len(rest) != 0 || !bytes.Equal(inner, longElem) {
		t.Fatalf("SplitList(longList) failed: %v", err)
	}
}

func TestRLPZenonQuirksNonceAccountHeaderAndIntegers(t *testing.T) {
	t.Parallel()

	// Zenon Nonce RLP quirk (spec/03 §3.2): [[Data(8B)]] == 0xc9 0x88 || Data[0..8] (10 bytes).
	nonceData := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
	noncePayload := AppendBytes(nil, nonceData)
	nonceRLP := AppendList(nil, noncePayload)
	wantNonce := append([]byte{0xc9, 0x88}, nonceData...)
	if len(nonceRLP) != 10 || !bytes.Equal(nonceRLP, wantNonce) {
		t.Fatalf("Nonce RLP = %x, want %x", nonceRLP, wantNonce)
	}
	nInner, rest, err := SplitList(nonceRLP)
	if err != nil || len(rest) != 0 {
		t.Fatalf("SplitList(nonce): %v", err)
	}
	nBytes, nRest, err := SplitString(nInner)
	if err != nil || len(nRest) != 0 || !bytes.Equal(nBytes, nonceData) {
		t.Fatalf("SplitString(nonce): %v", err)
	}

	// Zenon AccountHeader RLP nested list quirk (spec/03 §3.2): [Address(20B), [Hash(32B), Height(uint64)]].
	addr := bytes.Repeat([]byte{0x11}, 20)
	hash := bytes.Repeat([]byte{0x22}, 32)
	height := uint64(14_567_887)
	hhPayload := AppendBytes(nil, hash)
	hhPayload = AppendUint64(hhPayload, height)
	hdrPayload := AppendBytes(nil, addr)
	hdrPayload = AppendList(hdrPayload, hhPayload)
	hdrRLP := AppendList(nil, hdrPayload)
	if err := Validate(hdrRLP); err != nil {
		t.Fatalf("Validate(AccountHeader): %v", err)
	}
	outer, rest, err := SplitList(hdrRLP)
	if err != nil || len(rest) != 0 {
		t.Fatalf("SplitList(header): %v", err)
	}
	gotAddr, rem, err := SplitString(outer)
	if err != nil || !bytes.Equal(gotAddr, addr) {
		t.Fatalf("header addr: %v", err)
	}
	hhRaw, rem, err := SplitList(rem)
	if err != nil || len(rem) != 0 {
		t.Fatalf("header nested HashHeight: %v", err)
	}
	gotHash, hhRem, err := SplitString(hhRaw)
	if err != nil || !bytes.Equal(gotHash, hash) {
		t.Fatalf("header hash: %v", err)
	}
	gotHeight, hhRem, err := DecodeUint64(hhRem)
	if err != nil || len(hhRem) != 0 || gotHeight != height {
		t.Fatalf("header height = (%d, %v)", gotHeight, err)
	}

	// Uint64 canonical encoding & decoding.
	u64s := []struct {
		v    uint64
		want string
	}{
		{0, "80"},
		{1, "01"},
		{127, "7f"},
		{128, "8180"},
		{256, "820100"},
		{1024, "820400"},
		{math.MaxUint64, "88ffffffffffffffff"},
	}
	for _, tc := range u64s {
		enc := AppendUint64(nil, tc.v)
		if !bytes.Equal(enc, mustHex(t, tc.want)) {
			t.Fatalf("AppendUint64(%d) = %x, want %s", tc.v, enc, tc.want)
		}
		got, rest, err := DecodeUint64(enc)
		if err != nil || len(rest) != 0 || got != tc.v {
			t.Fatalf("DecodeUint64(%d) = (%d, %v)", tc.v, got, err)
		}
	}

	// Uint256 canonical encoding & decoding (0 -> 0x80, bounded 2^255-1 vs 2^255).
	two255Minus1 := common.Uint256{^uint64(0), ^uint64(0), ^uint64(0), (1 << 63) - 1}
	two255 := common.Uint256{0, 0, 0, 1 << 63}
	u256s := []common.Uint256{
		common.ZeroUint256(),
		common.OneUint256(),
		common.FromUint64(127),
		common.FromUint64(128),
		common.FromUint64(math.MaxUint64),
		two255Minus1,
		two255,
		common.MaxUint256(),
	}
	for _, u := range u256s {
		enc := AppendUint256(nil, u)
		if u.IsZero() && !bytes.Equal(enc, []byte{0x80}) {
			t.Fatalf("AppendUint256(0) = %x, want 80", enc)
		}
		got, rest, err := DecodeUint256(enc)
		if err != nil || len(rest) != 0 || got != u {
			t.Fatalf("DecodeUint256(%s) = (%s, %v)", u, got, err)
		}
	}

	// Bounded 255-bit check (AccountBlock.Amount < 2^255).
	if got, _, err := DecodeUint256Bounded(AppendUint256(nil, two255Minus1), 255); err != nil || got != two255Minus1 {
		t.Fatalf("DecodeUint256Bounded(2^255-1, 255) = (%v, %v)", got, err)
	}
	if _, _, err := DecodeUint256Bounded(AppendUint256(nil, two255), 255); !errors.Is(err, ErrUintOverflow) {
		t.Fatalf("DecodeUint256Bounded(2^255, 255) err = %v, want ErrUintOverflow", err)
	}
	if _, _, err := DecodeUint256Bounded([]byte{0x80}, -1); !errors.Is(err, ErrInvalidBound) {
		t.Fatalf("invalid bound -1 err = %v", err)
	}
	if _, _, err := DecodeUint256Bounded([]byte{0x80}, 257); !errors.Is(err, ErrInvalidBound) {
		t.Fatalf("invalid bound 257 err = %v", err)
	}
}

func TestRLPRejectsNonCanonicalMalformedAndTrailing(t *testing.T) {
	t.Parallel()

	badRLP := []struct {
		name string
		raw  []byte
		want error
	}{
		{"empty", nil, ErrTruncated},
		{"single_byte_0x00_as_short_str", []byte{0x81, 0x00}, ErrNonCanonicalSize},
		{"single_byte_0x05_as_short_str", []byte{0x81, 0x05}, ErrNonCanonicalSize},
		{"single_byte_0x7f_as_short_str", []byte{0x81, 0x7f}, ErrNonCanonicalSize},
		{"long_str_len_55", append([]byte{0xb8, 55}, make([]byte, 55)...), ErrNonCanonicalSize},
		{"long_str_leading_zero_len", append([]byte{0xb9, 0x00, 56}, make([]byte, 56)...), ErrNonCanonicalSize},
		{"long_str_zero_len", []byte{0xb8, 0x00}, ErrNonCanonicalSize},
		{"long_list_len_55", append([]byte{0xf8, 55}, make([]byte, 55)...), ErrNonCanonicalSize},
		{"long_list_leading_zero_len", append([]byte{0xf9, 0x00, 56}, make([]byte, 56)...), ErrNonCanonicalSize},
		{"short_str_truncated", []byte{0x83, 0x01, 0x02}, ErrTruncated},
		{"long_str_len_truncated", []byte{0xb9, 0x01}, ErrTruncated},
		{"long_str_payload_truncated", append([]byte{0xb8, 60}, make([]byte, 59)...), ErrTruncated},
		{"long_str_u64_max_len", []byte{0xbf, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, ErrTruncated},
		{"short_list_truncated", []byte{0xc2, 0x01}, ErrTruncated},
		{"long_list_len_truncated", []byte{0xf9, 0x01}, ErrTruncated},
		{"long_list_u64_max_len", []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, ErrTruncated},
		{"inner_item_overflows_list", []byte{0xc2, 0x82, 0x01}, ErrTruncated},
		{"trailing_garbage_after_str", []byte{0x80, 0x00}, ErrTrailingBytes},
		{"trailing_garbage_after_list", []byte{0xc0, 0x80}, ErrTrailingBytes},
		{"non_canonical_inside_list", []byte{0xc2, 0x81, 0x05}, ErrNonCanonicalSize},
	}
	for _, tc := range badRLP {
		if err := Validate(tc.raw); !errors.Is(err, tc.want) {
			t.Fatalf("Validate(%s, %x) = %v, want %v", tc.name, tc.raw, err, tc.want)
		}
	}

	// Non-canonical integers (0x00 for zero, leading zero bytes, oversized bytes).
	if _, _, err := DecodeUint64([]byte{0x00}); !errors.Is(err, ErrNonCanonicalInt) {
		t.Fatalf("DecodeUint64(0x00) err = %v, want ErrNonCanonicalInt", err)
	}
	if _, _, err := DecodeUint64([]byte{0x82, 0x00, 0x01}); !errors.Is(err, ErrNonCanonicalInt) {
		t.Fatalf("DecodeUint64(00 01) err = %v, want ErrNonCanonicalInt", err)
	}
	if _, _, err := DecodeUint64(AppendBytes(nil, []byte{1, 0, 0, 0, 0, 0, 0, 0, 0})); !errors.Is(err, ErrUintOverflow) {
		t.Fatalf("DecodeUint64(9B) err = %v, want ErrUintOverflow", err)
	}
	if _, _, err := DecodeUint256([]byte{0x00}); !errors.Is(err, ErrNonCanonicalInt) {
		t.Fatalf("DecodeUint256(0x00) err = %v, want ErrNonCanonicalInt", err)
	}
	if _, _, err := DecodeUint256([]byte{0x82, 0x00, 0xff}); !errors.Is(err, ErrNonCanonicalInt) {
		t.Fatalf("DecodeUint256(00 ff) err = %v, want ErrNonCanonicalInt", err)
	}
	if _, _, err := DecodeUint256(AppendBytes(nil, append([]byte{1}, make([]byte, 32)...))); !errors.Is(err, ErrUintOverflow) {
		t.Fatalf("DecodeUint256(33B) err = %v, want ErrUintOverflow", err)
	}

	// Kind mismatch errors.
	if _, _, err := SplitString([]byte{0xc0}); !errors.Is(err, ErrExpectedString) {
		t.Fatalf("SplitString(list) err = %v, want ErrExpectedString", err)
	}
	if _, _, err := SplitList([]byte{0x80}); !errors.Is(err, ErrExpectedList) {
		t.Fatalf("SplitList(str) err = %v, want ErrExpectedList", err)
	}
	if err := ValidateWithLimit([]byte{0xc0}, 0); !errors.Is(err, ErrMaxDepthExceeded) {
		t.Fatalf("ValidateWithLimit(list, 0) err = %v", err)
	}
	if err := ValidateWithLimit([]byte{0x80}, -1); !errors.Is(err, ErrInvalidDepthLimit) {
		t.Fatalf("ValidateWithLimit(-1) err = %v", err)
	}
}

func TestRLPIterativeDepth10000RoundTrip(t *testing.T) {
	t.Parallel()

	// Build 10,000-deep nested RLP lists iteratively (zero recursion).
	const depth = 10_000
	cur := AppendUint64(nil, 42)
	for i := 0; i < depth; i++ {
		cur = AppendList(nil, cur)
	}

	if err := Validate(cur); err != nil {
		t.Fatalf("Validate at depth %d failed: %v", depth, err)
	}

	// Unwrap all 10,000 list layers iteratively and verify leaf value 42.
	walk := cur
	for i := 0; i < depth; i++ {
		inner, rest, err := SplitList(walk)
		if err != nil || len(rest) != 0 {
			t.Fatalf("SplitList at level %d failed: rest=%d err=%v", i, len(rest), err)
		}
		walk = inner
	}
	leaf, rest, err := DecodeUint64(walk)
	if err != nil || len(rest) != 0 || leaf != 42 {
		t.Fatalf("leaf = (%d, rest=%d, err=%v), want 42", leaf, len(rest), err)
	}

	// Depth 10,001 MUST fail with ErrMaxDepthExceeded.
	tooDeep := AppendList(nil, cur)
	if err := Validate(tooDeep); !errors.Is(err, ErrMaxDepthExceeded) {
		t.Fatalf("Validate at depth %d err = %v, want ErrMaxDepthExceeded", depth+1, err)
	}
}

var (
	benchRLPSinkB    []byte
	benchRLPSinkU64  uint64
	benchRLPSinkU256 common.Uint256
)

func BenchmarkRLPAppendUint256(b *testing.B) {
	u := common.Uint256{0xdeadbeefcafe0001, 0x1122334455667788, 0xaabbccddeeff0011, 0x0102030405060708}
	buf := make([]byte, 0, 64)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchRLPSinkB = AppendUint256(buf[:0], u)
	}
}

func BenchmarkRLPDecodeUint256(b *testing.B) {
	u := common.Uint256{0xdeadbeefcafe0001, 0x1122334455667788, 0xaabbccddeeff0011, 0x0102030405060708}
	raw := AppendUint256(nil, u)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchRLPSinkU256, _, _ = DecodeUint256(raw)
	}
}

func BenchmarkRLPDecodeUint64(b *testing.B) {
	raw := AppendUint64(nil, 14_567_887)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchRLPSinkU64, _, _ = DecodeUint64(raw)
	}
}
