package common

import (
	"bytes"
	"errors"
	"math"
	"math/big"
	"math/rand"
	"strings"
	"testing"
)

func mustParseDec(t *testing.T, s string) Uint256 {
	t.Helper()
	u, err := ParseDecimal(s, 0)
	if err != nil {
		t.Fatalf("ParseDecimal(%q, 0) failed: %v", s, err)
	}
	return u
}

func TestUint256BasicAndSerialization(t *testing.T) {
	t.Parallel()

	z := ZeroUint256()
	if !z.IsZero() {
		t.Fatalf("expected zero")
	}
	if z.BitLen() != 0 {
		t.Fatalf("zero BitLen = %d, want 0", z.BitLen())
	}
	if z.String() != "0" {
		t.Fatalf("zero String = %q, want \"0\"", z.String())
	}
	b32 := z.ToBytes32()
	if b32 != ([32]byte{}) {
		t.Fatalf("zero ToBytes32 = %x, want 32 zero bytes", b32)
	}
	minZero := z.ToMinimalBytes()
	if minZero == nil || len(minZero) != 0 {
		t.Fatalf("zero ToMinimalBytes = %#v (len %d), want empty non-nil []byte{}", minZero, len(minZero))
	}
	if !bytes.Equal(minZero, new(big.Int).Bytes()) {
		t.Fatalf("zero ToMinimalBytes does not match big.Int.Bytes()")
	}

	gotFromEmpty, err := FromBytes(nil)
	if err != nil || !gotFromEmpty.IsZero() {
		t.Fatalf("FromBytes(nil) = (%v, %v), want (0, nil)", gotFromEmpty, err)
	}
	gotFromEmptySlice, err := FromBytes([]byte{})
	if err != nil || !gotFromEmptySlice.IsZero() {
		t.Fatalf("FromBytes([]) = (%v, %v), want (0, nil)", gotFromEmptySlice, err)
	}
	if _, err := FromBytes(make([]byte, 33)); !errors.Is(err, ErrInvalidUint256Bytes) {
		t.Fatalf("FromBytes(33B) err = %v, want ErrInvalidUint256Bytes", err)
	}

	one := OneUint256()
	if one.IsZero() || one.BitLen() != 1 || one.String() != "1" {
		t.Fatalf("unexpected OneUint256 properties: zero=%v bitlen=%d str=%q", one.IsZero(), one.BitLen(), one.String())
	}
	if !bytes.Equal(one.ToMinimalBytes(), []byte{0x01}) {
		t.Fatalf("one ToMinimalBytes = %x, want 01", one.ToMinimalBytes())
	}
	oneB32 := one.ToBytes32()
	if oneB32[31] != 1 {
		t.Fatalf("one ToBytes32[31] = %d, want 1", oneB32[31])
	}
	for i := 0; i < 31; i++ {
		if oneB32[i] != 0 {
			t.Fatalf("one ToBytes32[%d] = %d, want 0", i, oneB32[i])
		}
	}

	max := MaxUint256()
	wantMaxStr := "115792089237316195423570985008687907853269984665640564039457584007913129639935"
	if max.BitLen() != 256 {
		t.Fatalf("MaxUint256 BitLen = %d, want 256", max.BitLen())
	}
	if max.String() != wantMaxStr {
		t.Fatalf("MaxUint256 String = %q, want %q", max.String(), wantMaxStr)
	}
	maxB32 := max.ToBytes32()
	for i := 0; i < 32; i++ {
		if maxB32[i] != 0xff {
			t.Fatalf("MaxUint256 ToBytes32[%d] = %x, want ff", i, maxB32[i])
		}
	}
	if FromBytes32(maxB32) != max {
		t.Fatalf("FromBytes32 roundtrip failed for MaxUint256")
	}
	if !bytes.Equal(max.ToMinimalBytes(), maxB32[:]) {
		t.Fatalf("MaxUint256 ToMinimalBytes mismatch")
	}

	// Limb boundary BitLen checks.
	for bit := 0; bit < 256; bit++ {
		var u Uint256
		u[bit/64] = uint64(1) << uint(bit%64)
		if u.BitLen() != bit+1 {
			t.Fatalf("2^%d BitLen = %d, want %d", bit, u.BitLen(), bit+1)
		}
		b := u.ToMinimalBytes()
		if len(b) == 0 || b[0] == 0 {
			t.Fatalf("2^%d ToMinimalBytes has leading zero or empty: %x", bit, b)
		}
		rt, err := FromBytes(b)
		if err != nil || rt != u {
			t.Fatalf("2^%d FromBytes(ToMinimalBytes()) = (%v, %v), want %v", bit, rt, err, u)
		}
		b32 := u.ToBytes32()
		if FromBytes32(b32) != u {
			t.Fatalf("2^%d FromBytes32 roundtrip failed", bit)
		}
		v64, fits := u.Uint64()
		if (bit < 64) != fits || (fits && v64 != (uint64(1)<<uint(bit))) {
			t.Fatalf("2^%d Uint64() = (%d, %v)", bit, v64, fits)
		}
	}

	// FromBigInt checks.
	if _, err := FromBigInt(nil); !errors.Is(err, ErrNilBigInt) {
		t.Fatalf("FromBigInt(nil) err = %v, want ErrNilBigInt", err)
	}
	if _, err := FromBigInt(big.NewInt(-1)); !errors.Is(err, ErrNegativeUint256) {
		t.Fatalf("FromBigInt(-1) err = %v, want ErrNegativeUint256", err)
	}
	two256 := new(big.Int).Lsh(big.NewInt(1), 256)
	if _, err := FromBigInt(two256); !errors.Is(err, ErrUint256Overflow) {
		t.Fatalf("FromBigInt(2^256) err = %v, want ErrUint256Overflow", err)
	}
	maxBig := new(big.Int).Sub(two256, big.NewInt(1))
	gotMax, err := FromBigInt(maxBig)
	if err != nil || gotMax != max {
		t.Fatalf("FromBigInt(2^256-1) = (%v, %v)", gotMax, err)
	}
	if gotMax.ToBigInt().Cmp(maxBig) != 0 {
		t.Fatalf("ToBigInt mismatch")
	}
}

func TestUint256ParseDecimal(t *testing.T) {
	t.Parallel()

	// Exact 77-digit max (2^255 - 1 = 5789...967) and 77 nines (10^77 - 1 < 2^256 - 1).
	s255 := "57896044618658097711785492504343953926634992332820282019728792003956564819967"
	if len(s255) != 77 {
		t.Fatalf("expected 77 digits, got %d", len(s255))
	}
	u255, err := ParseDecimal(s255, MaxAmountDigits)
	if err != nil {
		t.Fatalf("ParseDecimal(2^255-1, 77) failed: %v", err)
	}
	if u255.String() != s255 {
		t.Fatalf("roundtrip mismatch: got %q, want %q", u255.String(), s255)
	}

	seventySixNines := strings.Repeat("9", 76)
	u76, err := ParseDecimal(seventySixNines, MaxAmountDigits)
	if err != nil {
		t.Fatalf("ParseDecimal(9*76, 77) failed: %v", err)
	}

	seventySevenNines := strings.Repeat("9", 77)
	u77, err := ParseDecimal(seventySevenNines, MaxAmountDigits)
	if err != nil {
		t.Fatalf("ParseDecimal(9*77, 77) failed: %v", err)
	}
	if u77.String() != seventySevenNines {
		t.Fatalf("9*77 roundtrip mismatch: got %q", u77.String())
	}

	// Reject >77 chars when maxDigits == 77 (leading '+' counts toward 77; '-' excluded).
	casesTooMany := []string{
		strings.Repeat("0", 78),
		"1" + strings.Repeat("0", 77),
		strings.Repeat("9", 78),
		MaxUint256().String(), // 78 digits
		"+" + strings.Repeat("0", 77),
		"+" + seventySevenNines,
		"+" + strings.Repeat("0", 78),
		"+" + strings.Repeat("9", 78),
		"-" + strings.Repeat("0", 78),
		"-" + strings.Repeat("9", 78),
	}
	for _, tc := range casesTooMany {
		if _, err := ParseDecimal(tc, MaxAmountDigits); !errors.Is(err, ErrDecimalTooManyDigits) {
			t.Fatalf("ParseDecimal(%q, 77) err = %v, want ErrDecimalTooManyDigits", tc, err)
		}
	}

	// Optional leading '+' (counting toward 77-char cap) and "-0" / "-00" within cap parse cleanly!
	validSigned := []struct {
		s    string
		want Uint256
	}{
		{"+0", ZeroUint256()},
		{"+00", ZeroUint256()},
		{"+100", FromUint64(100)},
		{"+" + seventySixNines, u76},
		{"-0", ZeroUint256()},
		{"-00", ZeroUint256()},
		{"-" + strings.Repeat("0", 77), ZeroUint256()},
	}
	for _, tc := range validSigned {
		got, err := ParseDecimal(tc.s, MaxAmountDigits)
		if err != nil || got != tc.want {
			t.Fatalf("ParseDecimal(%q, 77) = (%v, %v), want (%v, nil)", tc.s, got, err, tc.want)
		}
	}

	// With maxDigits == 0 or 78, full 78-digit MaxUint256 succeeds and MaxUint256+1 overflows.
	maxStr := MaxUint256().String()
	for _, capDigits := range []int{0, 78} {
		got, err := ParseDecimal(maxStr, capDigits)
		if err != nil || got != MaxUint256() {
			t.Fatalf("ParseDecimal(MaxUint256, %d) = (%v, %v)", capDigits, got, err)
		}
		overflowStr := "115792089237316195423570985008687907853269984665640564039457584007913129639936"
		if _, err := ParseDecimal(overflowStr, capDigits); !errors.Is(err, ErrUint256Overflow) {
			t.Fatalf("ParseDecimal(2^256, %d) err = %v, want ErrUint256Overflow", capDigits, err)
		}
	}

	// Invalid / negative strings.
	invalidCases := []struct {
		s       string
		max     int
		wantErr error
	}{
		{"", 77, ErrInvalidDecimal},
		{"-", 77, ErrInvalidDecimal},
		{"+", 77, ErrInvalidDecimal},
		{"++1", 77, ErrInvalidDecimal},
		{"+-0", 77, ErrInvalidDecimal},
		{"-+0", 77, ErrInvalidDecimal},
		{" 1", 77, ErrInvalidDecimal},
		{"1 ", 77, ErrInvalidDecimal},
		{"12a3", 77, ErrInvalidDecimal},
		{"-12a", 77, ErrInvalidDecimal},
		{"+12a", 77, ErrInvalidDecimal},
		{"0x10", 77, ErrInvalidDecimal},
		{"1", -1, ErrInvalidDecimal},
		{"-1", 77, ErrNegativeUint256},
		{"-001", 77, ErrNegativeUint256},
		{"-1234567890", 0, ErrNegativeUint256},
	}
	for _, tc := range invalidCases {
		if _, err := ParseDecimal(tc.s, tc.max); !errors.Is(err, tc.wantErr) {
			t.Fatalf("ParseDecimal(%q, %d) err = %v, want %v", tc.s, tc.max, err, tc.wantErr)
		}
	}

	// Leading zeros within digit limit parse cleanly.
	got, err := ParseDecimal("00000042", MaxAmountDigits)
	if err != nil || got != FromUint64(42) {
		t.Fatalf("ParseDecimal(\"00000042\", 77) = (%v, %v), want 42", got, err)
	}
}

func TestUint256ArithmeticEdgesAndKnuthD6(t *testing.T) {
	t.Parallel()

	max := MaxUint256()
	one := OneUint256()
	zero := ZeroUint256()

	// Carry propagation across every limb boundary.
	limbCases := []struct {
		a, b         Uint256
		wantSum      Uint256
		wantOverflow bool
	}{
		{Uint256{^uint64(0), 0, 0, 0}, one, Uint256{0, 1, 0, 0}, false},
		{Uint256{^uint64(0), ^uint64(0), 0, 0}, one, Uint256{0, 0, 1, 0}, false},
		{Uint256{^uint64(0), ^uint64(0), ^uint64(0), 0}, one, Uint256{0, 0, 0, 1}, false},
		{max, one, zero, true},
		{max, max, Uint256{^uint64(0) - 1, ^uint64(0), ^uint64(0), ^uint64(0)}, true},
	}
	for _, tc := range limbCases {
		sum, ov := tc.a.Add(tc.b)
		if sum != tc.wantSum || ov != tc.wantOverflow {
			t.Fatalf("%v.Add(%v) = (%v, %v), want (%v, %v)", tc.a, tc.b, sum, ov, tc.wantSum, tc.wantOverflow)
		}
		if !ov {
			diff, uf := sum.Sub(tc.b)
			if uf || diff != tc.a {
				t.Fatalf("Add/Sub cancel failed: (%v, %v), want (%v, false)", diff, uf, tc.a)
			}
		}
	}

	// Borrow propagation across every limb boundary and underflow.
	subCases := []struct {
		a, b          Uint256
		wantDiff      Uint256
		wantUnderflow bool
	}{
		{Uint256{0, 1, 0, 0}, one, Uint256{^uint64(0), 0, 0, 0}, false},
		{Uint256{0, 0, 1, 0}, one, Uint256{^uint64(0), ^uint64(0), 0, 0}, false},
		{Uint256{0, 0, 0, 1}, one, Uint256{^uint64(0), ^uint64(0), ^uint64(0), 0}, false},
		{zero, one, max, true},
		{one, FromUint64(2), max, true},
	}
	for _, tc := range subCases {
		diff, uf := tc.a.Sub(tc.b)
		if diff != tc.wantDiff || uf != tc.wantUnderflow {
			t.Fatalf("%v.Sub(%v) = (%v, %v), want (%v, %v)", tc.a, tc.b, diff, uf, tc.wantDiff, tc.wantUnderflow)
		}
	}

	// Mul overflow detection including high-limb products.
	two128 := Uint256{0, 0, 1, 0}
	prod, ov := two128.Mul(two128)
	if !ov || !prod.IsZero() {
		t.Fatalf("2^128 * 2^128 = (%v, %v), want (0, true)", prod, ov)
	}
	prod, ov = Uint256{0, 0, 0, 1}.Mul(FromUint64(2))
	if ov || prod != (Uint256{0, 0, 0, 2}) {
		t.Fatalf("2^192 * 2 = (%v, %v)", prod, ov)
	}
	prod, ov = Uint256{0, 0, 0, 1 << 63}.Mul(FromUint64(2))
	if !ov || !prod.IsZero() {
		t.Fatalf("2^255 * 2 = (%v, %v), want (0, true)", prod, ov)
	}

	// DivMod zero divisor.
	if _, _, err := one.DivMod(zero); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("DivMod by zero err = %v, want ErrDivisionByZero", err)
	}
	if _, err := zero.MulDiv(zero, zero); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("MulDiv(0,0,0) err = %v, want ErrDivisionByZero", err)
	}

	// MulDiv exact 512-bit intermediate cases.
	// 1. (MaxUint256 * MaxUint256) / MaxUint256 == MaxUint256 (intermediate is ~2^512).
	md, err := max.MulDiv(max, max)
	if err != nil || md != max {
		t.Fatalf("MulDiv(max, max, max) = (%v, %v), want (max, nil)", md, err)
	}
	// 2. (MaxUint256 * MaxUint256) / (MaxUint256 - 1) == 2^256 -> ErrUint256Overflow!
	maxMinus1, _ := max.Sub(one)
	if _, err := max.MulDiv(max, maxMinus1); !errors.Is(err, ErrUint256Overflow) {
		t.Fatalf("MulDiv(max, max, max-1) err = %v, want ErrUint256Overflow", err)
	}
	// 3. ((MaxUint256) * (MaxUint256 - 1)) / MaxUint256 == MaxUint256 - 1.
	md, err = max.MulDiv(maxMinus1, max)
	if err != nil || md != maxMinus1 {
		t.Fatalf("MulDiv(max, max-1, max) = (%v, %v), want (max-1, nil)", md, err)
	}
	// 4. 2^200 * 2^200 / 2^200 == 2^200.
	two200 := Uint256{0, 0, 0, 1 << 8}
	md, err = two200.MulDiv(two200, two200)
	if err != nil || md != two200 {
		t.Fatalf("MulDiv(2^200, 2^200, 2^200) = (%v, %v)", md, err)
	}

	// Explicit Knuth Algorithm D Step D6 (add-back) trigger vectors!
	// Divisor v = (1<<63)*B^2 + (B-1)*B + (B-1) (normalized, shift == 0)
	// Dividend u = (1<<63)*B^3 + (B-1)*B^2 + 0*B + 0
	// Trial qhat = B-1, rhat = (1<<63)-1 + (B-1) overflows? Let's test classic D6 triggers directly:
	// v = [MaxUint64, MaxUint64, 1<<63, 0] (3 limbs)
	// u = [0, 0, (1<<63)-1, 1<<63] (4 limbs, uHi == vTop == 1<<63!)
	d6Cases := []struct {
		u, v Uint256
	}{
		{
			u: Uint256{0, 0, (1 << 63) - 1, 1 << 63},
			v: Uint256{^uint64(0), ^uint64(0), 1 << 63, 0},
		},
		{
			u: Uint256{0, 1, (1 << 63) - 1, 1 << 63},
			v: Uint256{^uint64(0) - 1, ^uint64(0), 1 << 63, 0},
		},
		{
			u: Uint256{0, ^uint64(0) - 1, (1 << 63) - 1, 1 << 63},
			v: Uint256{^uint64(0), ^uint64(0), 1 << 63, 0},
		},
		// Non-zero shift variant triggering D6 after normalization.
		{
			u: Uint256{0, 0, (1 << 62) - 1, 1 << 62},
			v: Uint256{^uint64(0), ^uint64(0), 1 << 62, 0},
		},
		// Classic Knuth exercise: v = [B-1, 0, B/2], u = [0, B-1, B/2-1, B/2] -> qhat = B-1 too large by 1!
		{
			u: Uint256{0, 0, 0, 1 << 63},
			v: Uint256{^uint64(0), 0, 1 << 63, 0},
		},
	}
	for idx, tc := range d6Cases {
		q, r, err := tc.u.DivMod(tc.v)
		if err != nil {
			t.Fatalf("d6Case[%d] DivMod err = %v", idx, err)
		}
		wantQ, wantR := new(big.Int).QuoRem(tc.u.ToBigInt(), tc.v.ToBigInt(), new(big.Int))
		if q.ToBigInt().Cmp(wantQ) != 0 || r.ToBigInt().Cmp(wantR) != 0 {
			t.Fatalf("d6Case[%d] mismatch:\n got q=%s r=%s\nwant q=%s r=%s",
				idx, q.String(), r.String(), wantQ.String(), wantR.String())
		}
	}

	// Explicit zero dividend in divMod512By256.
	qz, rz := divMod512By256([8]uint64{}, OneUint256())
	if qz != ([8]uint64{}) || !rz.IsZero() {
		t.Fatalf("divMod512By256(0, 1) = (%v, %v), want (0, 0)", qz, rz)
	}

	// Explicit 512/256 D6 trigger via divMod512By256 directly.
	u512 := [8]uint64{0, 0, 0, 0, 0, 0, 0, 1 << 63}
	v256 := Uint256{^uint64(0), 0, 1 << 63, 0}
	q512, r256 := divMod512By256(u512, v256)
	uBig := new(big.Int)
	for i := 7; i >= 0; i-- {
		uBig.Lsh(uBig, 64)
		uBig.Or(uBig, new(big.Int).SetUint64(u512[i]))
	}
	wantQ512, wantR512 := new(big.Int).QuoRem(uBig, v256.ToBigInt(), new(big.Int))
	gotQ512 := new(big.Int)
	for i := 7; i >= 0; i-- {
		gotQ512.Lsh(gotQ512, 64)
		gotQ512.Or(gotQ512, new(big.Int).SetUint64(q512[i]))
	}
	if gotQ512.Cmp(wantQ512) != 0 || r256.ToBigInt().Cmp(wantR512) != 0 {
		t.Fatalf("512-bit D6 mismatch:\n got q=%s r=%s\nwant q=%s r=%s",
			gotQ512.String(), r256.String(), wantQ512.String(), wantR512.String())
	}
}

func TestUint256DifferentialAgainstBigInt(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(20261201))
	two256 := new(big.Int).Lsh(big.NewInt(1), 256)
	mask256 := new(big.Int).Sub(two256, big.NewInt(1))

	randU256 := func() Uint256 {
		switch rng.Intn(8) {
		case 0:
			return ZeroUint256()
		case 1:
			return OneUint256()
		case 2:
			return MaxUint256()
		case 3:
			return FromUint64(rng.Uint64())
		case 4:
			return Uint256{rng.Uint64(), rng.Uint64(), 0, 0}
		case 5:
			return Uint256{rng.Uint64(), rng.Uint64(), rng.Uint64(), 0}
		case 6:
			// Sparse high-bit / limb-boundary values
			return Uint256{
				uint64(rng.Intn(3)) - 1,
				uint64(rng.Intn(3)) - 1,
				uint64(rng.Intn(3)) - 1,
				uint64(rng.Intn(3)) - 1,
			}
		default:
			return Uint256{rng.Uint64(), rng.Uint64(), rng.Uint64(), rng.Uint64()}
		}
	}

	const iterations = 10_000
	for i := 0; i < iterations; i++ {
		a := randU256()
		b := randU256()
		c := randU256()

		ab := a.ToBigInt()
		bb := b.ToBigInt()
		cb := c.ToBigInt()

		// Cmp & BitLen & String & ParseDecimal
		if a.Cmp(b) != ab.Cmp(bb) {
			t.Fatalf("iter %d Cmp mismatch", i)
		}
		if a.BitLen() != ab.BitLen() {
			t.Fatalf("iter %d BitLen mismatch", i)
		}
		if a.String() != ab.String() {
			t.Fatalf("iter %d String mismatch: %q vs %q", i, a.String(), ab.String())
		}
		parsed, err := ParseDecimal(a.String(), 0)
		if err != nil || parsed != a {
			t.Fatalf("iter %d ParseDecimal roundtrip failed: (%v, %v)", i, parsed, err)
		}

		// ToMinimalBytes vs big.Int.Bytes
		if !bytes.Equal(a.ToMinimalBytes(), ab.Bytes()) {
			t.Fatalf("iter %d ToMinimalBytes mismatch", i)
		}

		// Add
		sum, ov := a.Add(b)
		wantSum := new(big.Int).Add(ab, bb)
		wantOv := wantSum.Cmp(two256) >= 0
		wantSumMod := new(big.Int).And(wantSum, mask256)
		if ov != wantOv || sum.ToBigInt().Cmp(wantSumMod) != 0 {
			t.Fatalf("iter %d Add mismatch", i)
		}

		// Sub
		diff, uf := a.Sub(b)
		wantDiff := new(big.Int).Sub(ab, bb)
		wantUf := wantDiff.Sign() < 0
		if wantUf {
			wantDiff.Add(wantDiff, two256)
		}
		if uf != wantUf || diff.ToBigInt().Cmp(wantDiff) != 0 {
			t.Fatalf("iter %d Sub mismatch", i)
		}

		// Mul
		prod, mov := a.Mul(b)
		wantProd := new(big.Int).Mul(ab, bb)
		wantMov := wantProd.Cmp(two256) >= 0
		wantProdMod := new(big.Int).And(wantProd, mask256)
		if mov != wantMov || prod.ToBigInt().Cmp(wantProdMod) != 0 {
			t.Fatalf("iter %d Mul mismatch", i)
		}

		// DivMod
		if !b.IsZero() {
			q, r, err := a.DivMod(b)
			if err != nil {
				t.Fatalf("iter %d DivMod err: %v", i, err)
			}
			wantQ, wantR := new(big.Int).QuoRem(ab, bb, new(big.Int))
			if q.ToBigInt().Cmp(wantQ) != 0 || r.ToBigInt().Cmp(wantR) != 0 {
				t.Fatalf("iter %d DivMod mismatch: a=%s b=%s got=(%s,%s) want=(%s,%s)",
					i, a, b, q, r, wantQ, wantR)
			}
		}

		// MulDiv
		if !c.IsZero() {
			md, err := a.MulDiv(b, c)
			wantMD := new(big.Int).Mul(ab, bb)
			wantMD.Quo(wantMD, cb)
			if wantMD.Cmp(two256) >= 0 {
				if !errors.Is(err, ErrUint256Overflow) {
					t.Fatalf("iter %d MulDiv expected overflow, got (%v, %v)", i, md, err)
				}
			} else {
				if err != nil || md.ToBigInt().Cmp(wantMD) != 0 {
					t.Fatalf("iter %d MulDiv mismatch: a=%s b=%s c=%s got=(%s,%v) want=%s",
						i, a, b, c, md, err, wantMD)
				}
			}
		}
	}
}

// TestUint256Full256BitProperties exercises Uint256 algebraic and codec laws
// across the full 256-bit domain (well beyond Bend's < 2^48 runtime trace bound)
// differentially against math/big, including carry/borrow chains across all 4 limbs.
func TestUint256Full256BitProperties(t *testing.T) {
	t.Parallel()

	two256 := new(big.Int).Lsh(big.NewInt(1), 256)
	rng := rand.New(rand.NewSource(20261208))

	// Boundary corpus: 0, 1, 2^k - 1, 2^k, 2^k + 1 at every 64-bit limb seam and 2^256-1.
	boundaries := []Uint256{
		ZeroUint256(),
		OneUint256(),
		MaxUint256(),
		{math.MaxUint64, 0, 0, 0},
		{0, 1, 0, 0},
		{1, 1, 0, 0},
		{math.MaxUint64, math.MaxUint64, 0, 0},
		{0, 0, 1, 0},
		{1, 0, 1, 0},
		{math.MaxUint64, math.MaxUint64, math.MaxUint64, 0},
		{0, 0, 0, 1},
		{1, 0, 0, 1},
		{math.MaxUint64 - 1, math.MaxUint64, math.MaxUint64, math.MaxUint64},
		{1, 0, 0, math.MaxUint64},
		{0, 0, 0, 1 << 63},
	}

	// Build an independent *big.Int reference directly from the 4 little-endian limbs
	// (without calling Uint256.ToBigInt() / ToBytes32()) so byte-encoding bugs cannot hide.
	limbsToBig := func(u Uint256) *big.Int {
		out := new(big.Int)
		var tmp big.Int
		for i := 3; i >= 0; i-- {
			out.Lsh(out, 64)
			tmp.SetUint64(u[i])
			out.Or(out, &tmp)
		}
		return out
	}

	checkPair := func(a, b Uint256) {
		ab, bb := limbsToBig(a), limbsToBig(b)
		if a.ToBigInt().Cmp(ab) != 0 {
			t.Fatalf("ToBigInt(%s) mismatch against limb oracle", a)
		}

		// 1. Add overflow iff a+b >= 2^256, and Add/Sub exact cancellation when no carry.
		sum, carry := a.Add(b)
		bigSum := new(big.Int).Add(ab, bb)
		if carry != (bigSum.Cmp(two256) >= 0) {
			t.Fatalf("Add carry mismatch for a=%s b=%s: got %v", a, b, carry)
		}
		if !carry {
			if limbsToBig(sum).Cmp(bigSum) != 0 {
				t.Fatalf("Add sum mismatch for a=%s b=%s", a, b)
			}
			back, borrow := sum.Sub(b)
			if borrow || back != a {
				t.Fatalf("Add/Sub cancel failed for a=%s b=%s: back=%s borrow=%v", a, b, back, borrow)
			}
		}

		// 2. Sub underflow iff a < b, and Sub/Add exact inverse when no borrow.
		diff, borrow := a.Sub(b)
		if borrow != (ab.Cmp(bb) < 0) {
			t.Fatalf("Sub borrow mismatch for a=%s b=%s: got %v", a, b, borrow)
		}
		if !borrow {
			back, c2 := diff.Add(b)
			if c2 || back != a {
				t.Fatalf("Sub/Add cancel failed for a=%s b=%s: back=%s carry=%v", a, b, back, c2)
			}
		}

		// 3. Mul overflow iff a*b >= 2^256, and exact product when no overflow.
		prod, mulOv := a.Mul(b)
		bigProd := new(big.Int).Mul(ab, bb)
		if mulOv != (bigProd.Cmp(two256) >= 0) {
			t.Fatalf("Mul overflow mismatch for a=%s b=%s: got %v", a, b, mulOv)
		}
		if !mulOv && limbsToBig(prod).Cmp(bigProd) != 0 {
			t.Fatalf("Mul exactness mismatch for a=%s b=%s", a, b)
		}

		// 4. Bytes32 & MinimalBytes canonical roundtrips against independent limb-built oracle.
		b32 := a.ToBytes32()
		var want32 [32]byte
		ab.FillBytes(want32[:])
		if b32 != want32 {
			t.Fatalf("ToBytes32(%s) = %x, want %x", a, b32, want32)
		}
		if FromBytes32(b32) != a {
			t.Fatalf("ToBytes32/FromBytes32 roundtrip failed for a=%s", a)
		}
		minB := a.ToMinimalBytes()
		if a.IsZero() {
			if len(minB) != 0 {
				t.Fatalf("ToMinimalBytes(0) not empty: %x", minB)
			}
		} else if len(minB) == 0 || minB[0] == 0 {
			t.Fatalf("ToMinimalBytes(%s) invalid leading zero: %x", a, minB)
		}
		if !bytes.Equal(minB, ab.Bytes()) {
			t.Fatalf("ToMinimalBytes(%s) = %x, want %x", a, minB, ab.Bytes())
		}
	}

	for _, a := range boundaries {
		for _, b := range boundaries {
			checkPair(a, b)
		}
	}
	for i := 0; i < 20_000; i++ {
		a := Uint256{rng.Uint64(), rng.Uint64(), rng.Uint64(), rng.Uint64()}
		b := Uint256{rng.Uint64(), rng.Uint64(), rng.Uint64(), rng.Uint64()}
		// Bias half of samples into no-overflow/limb-crossing regime so cancel paths get heavy coverage.
		if i%2 == 0 {
			a[3] >>= uint(rng.Intn(4) + 1)
			b[3] >>= uint(rng.Intn(4) + 1)
		}
		checkPair(a, b)
	}
}

func TestSignedDivisionTruncVsFloor(t *testing.T) {
	t.Parallel()

	// Exact Dynamic Plasma step-down test vectors from spec/03 §2.2, spec/04 §1.2.2, spec/10 §3.
	vectors := []struct {
		a, b      int64
		wantTrunc int64
		wantFloor int64
	}{
		{0, 20, 0, 0},
		{1, 20, 0, 0},
		{19, 20, 0, 0},
		{20, 20, 1, 1},
		{21, 20, 1, 1},
		{-1, 20, 0, -1},
		{-7, 20, 0, -1},
		{-19, 20, 0, -1},
		{-20, 20, -1, -1},
		{-21, 20, -1, -2},
		{-39, 20, -1, -2},
		{-40, 20, -2, -2},
		{-41, 20, -2, -3},
		{math.MaxInt64, 1, math.MaxInt64, math.MaxInt64},
		{math.MinInt64, 1, math.MinInt64, math.MinInt64},
		{math.MinInt64, 2, math.MinInt64 / 2, math.MinInt64 / 2},
		{math.MinInt64, 3, math.MinInt64 / 3, math.MinInt64/3 - 1},
		{math.MinInt64, 20, math.MinInt64 / 20, math.MinInt64/20 - 1},
		{math.MinInt64, math.MaxInt64, -1, -2},
	}
	for _, tc := range vectors {
		gt, err := TruncDivInt64(tc.a, tc.b)
		if err != nil || gt != tc.wantTrunc {
			t.Fatalf("TruncDivInt64(%d, %d) = (%d, %v), want (%d, nil)", tc.a, tc.b, gt, err, tc.wantTrunc)
		}
		gf, err := FloorDivInt64(tc.a, tc.b)
		if err != nil || gf != tc.wantFloor {
			t.Fatalf("FloorDivInt64(%d, %d) = (%d, %v), want (%d, nil)", tc.a, tc.b, gf, err, tc.wantFloor)
		}

		// Cross-check against big.Int Quo and Div AND TruncDivBig / FloorDivBig.
		ba, bb := big.NewInt(tc.a), big.NewInt(tc.b)
		bt, err := TruncDivBig(ba, bb)
		if err != nil || bt.Cmp(big.NewInt(tc.wantTrunc)) != 0 {
			t.Fatalf("TruncDivBig(%d, %d) = (%v, %v), want %d", tc.a, tc.b, bt, err, tc.wantTrunc)
		}
		bf, err := FloorDivBig(ba, bb)
		if err != nil || bf.Cmp(big.NewInt(tc.wantFloor)) != 0 {
			t.Fatalf("FloorDivBig(%d, %d) = (%v, %v), want %d", tc.a, tc.b, bf, err, tc.wantFloor)
		}
		if bt.Cmp(new(big.Int).Quo(ba, bb)) != 0 {
			t.Fatalf("TruncDivBig != big.Int.Quo")
		}
		if bf.Cmp(new(big.Int).Div(ba, bb)) != 0 {
			t.Fatalf("FloorDivBig != big.Int.Div")
		}
	}

	// Negative divisor handling.
	if q, err := TruncDivInt64(-21, -20); err != nil || q != 1 {
		t.Fatalf("TruncDivInt64(-21, -20) = (%d, %v), want (1, nil)", q, err)
	}
	if q, err := TruncDivInt64(21, -20); err != nil || q != -1 {
		t.Fatalf("TruncDivInt64(21, -20) = (%d, %v), want (-1, nil)", q, err)
	}
	if _, err := TruncDivInt64(math.MinInt64, -1); !errors.Is(err, ErrInt64Overflow) {
		t.Fatalf("TruncDivInt64(MinInt64, -1) err = %v, want ErrInt64Overflow", err)
	}
	if _, err := TruncDivInt64(1, 0); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("TruncDivInt64(1, 0) err = %v, want ErrDivisionByZero", err)
	}
	if _, err := FloorDivInt64(1, 0); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("FloorDivInt64(1, 0) err = %v, want ErrDivisionByZero", err)
	}
	if _, err := FloorDivInt64(1, -20); !errors.Is(err, ErrNonPositiveDivisor) {
		t.Fatalf("FloorDivInt64(1, -20) err = %v, want ErrNonPositiveDivisor", err)
	}

	// Big error & non-mutation checks.
	if _, err := TruncDivBig(nil, big.NewInt(1)); !errors.Is(err, ErrNilBigInt) {
		t.Fatalf("TruncDivBig(nil, 1) err = %v, want ErrNilBigInt", err)
	}
	if _, err := TruncDivBig(big.NewInt(1), nil); !errors.Is(err, ErrNilBigInt) {
		t.Fatalf("TruncDivBig(1, nil) err = %v, want ErrNilBigInt", err)
	}
	if _, err := TruncDivBig(big.NewInt(1), big.NewInt(0)); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("TruncDivBig(1, 0) err = %v, want ErrDivisionByZero", err)
	}
	if _, err := FloorDivBig(nil, big.NewInt(1)); !errors.Is(err, ErrNilBigInt) {
		t.Fatalf("FloorDivBig(nil, 1) err = %v, want ErrNilBigInt", err)
	}
	if _, err := FloorDivBig(big.NewInt(1), big.NewInt(0)); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("FloorDivBig(1, 0) err = %v, want ErrDivisionByZero", err)
	}
	if _, err := FloorDivBig(big.NewInt(1), big.NewInt(-20)); !errors.Is(err, ErrNonPositiveDivisor) {
		t.Fatalf("FloorDivBig(1, -20) err = %v, want ErrNonPositiveDivisor", err)
	}

	// Large negative big.Int (e.g. Dynamic Plasma 256-bit negative delta).
	bigNeg := new(big.Int).Neg(new(big.Int).Lsh(big.NewInt(1), 200))
	bigNeg.Sub(bigNeg, big.NewInt(1)) // -(2^200 + 1)
	div := big.NewInt(20)
	aCopy := new(big.Int).Set(bigNeg)
	dCopy := new(big.Int).Set(div)

	qf, err := FloorDivBig(bigNeg, div)
	if err != nil {
		t.Fatalf("FloorDivBig large neg err: %v", err)
	}
	qt, err := TruncDivBig(bigNeg, div)
	if err != nil {
		t.Fatalf("TruncDivBig large neg err: %v", err)
	}
	// Since 20 does not divide 2^200 + 1, FloorDiv == TruncDiv - 1.
	if new(big.Int).Sub(qt, big.NewInt(1)).Cmp(qf) != 0 {
		t.Fatalf("expected FloorDiv == TruncDiv - 1 for non-divisible negative numerator")
	}
	// Verify inputs were not mutated.
	if bigNeg.Cmp(aCopy) != 0 || div.Cmp(dCopy) != 0 {
		t.Fatalf("TruncDivBig/FloorDivBig mutated inputs")
	}
}

func TestUint256ZeroAllocs(t *testing.T) {
	a := mustParseDec(t, "98765432109876543210987654321098765432109876543210")
	b := mustParseDec(t, "1234567890123456789012345678901234567890")
	c := mustParseDec(t, "555555555555555555555555555555")
	decStr := "57896044618658097711785492504343953926634992332820282019728792003956564819967"
	raw := a.ToBytes32()

	checks := []struct {
		name string
		fn   func()
	}{
		{"Add", func() { _, _ = a.Add(b) }},
		{"Sub", func() { _, _ = a.Sub(b) }},
		{"Mul", func() { _, _ = a.Mul(b) }},
		{"DivMod", func() { _, _, _ = a.DivMod(b) }},
		{"MulDiv", func() { _, _ = a.MulDiv(b, c) }},
		{"Cmp", func() { _ = a.Cmp(b) }},
		{"BitLen", func() { _ = a.BitLen() }},
		{"ToBytes32", func() { _ = a.ToBytes32() }},
		{"FromBytes32", func() { _ = FromBytes32(raw) }},
		{"FromBytes", func() { _, _ = FromBytes(raw[:]) }},
		{"ParseDecimal", func() { _, _ = ParseDecimal(decStr, MaxAmountDigits) }},
		{"FloorDivInt64", func() { _, _ = FloorDivInt64(-21, 20) }},
		{"TruncDivInt64", func() { _, _ = TruncDivInt64(-21, 20) }},
	}

	for _, tc := range checks {
		allocs := testing.AllocsPerRun(1000, tc.fn)
		if allocs != 0 {
			t.Fatalf("%s allocated %.2f allocs/op, want 0", tc.name, allocs)
		}
	}
}

var (
	benchSinkU256  Uint256
	benchSinkB32   [32]byte
	benchSinkBool  bool
	benchSinkInt64 int64
)

func BenchmarkUint256Add(b *testing.B) {
	x := Uint256{0xdeadbeefcafe0001, 0x1122334455667788, 0xaabbccddeeff0011, 0x0102030405060708}
	y := Uint256{0xffffffffffffffff, 0x8877665544332211, 0x1100ffeeddccbbaa, 0x0807060504030201}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchSinkU256, benchSinkBool = x.Add(y)
	}
}

func BenchmarkUint256Sub(b *testing.B) {
	x := Uint256{0x0000000000000001, 0x1122334455667788, 0xaabbccddeeff0011, 0x0902030405060708}
	y := Uint256{0xffffffffffffffff, 0x8877665544332211, 0x1100ffeeddccbbaa, 0x0807060504030201}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchSinkU256, benchSinkBool = x.Sub(y)
	}
}

func BenchmarkUint256Mul(b *testing.B) {
	x := Uint256{0xdeadbeefcafe0001, 0x1122334455667788, 0, 0}
	y := Uint256{0xfeedface12345678, 0x8877665544332211, 0, 0}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchSinkU256, benchSinkBool = x.Mul(y)
	}
}

func BenchmarkUint256DivMod(b *testing.B) {
	x := Uint256{0xdeadbeefcafe0001, 0x1122334455667788, 0xaabbccddeeff0011, 0x0902030405060708}
	y := Uint256{0xfeedface12345678, 0x8877665544332211, 0x0011223344556677, 0}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchSinkU256, _, _ = x.DivMod(y)
	}
}

func BenchmarkUint256MulDiv(b *testing.B) {
	x := Uint256{0xdeadbeefcafe0001, 0x1122334455667788, 0xaabbccddeeff0011, 0x0102030405060708}
	y := Uint256{0xfeedface12345678, 0x8877665544332211, 0x1100ffeeddccbbaa, 0x0007060504030201}
	d := Uint256{0x123456789abcdef0, 0x0fedcba987654321, 0x5555555555555555, 0x0202020202020202}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchSinkU256, _ = x.MulDiv(y, d)
	}
}

func BenchmarkUint256ToBytes32(b *testing.B) {
	x := Uint256{0xdeadbeefcafe0001, 0x1122334455667788, 0xaabbccddeeff0011, 0x0102030405060708}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchSinkB32 = x.ToBytes32()
	}
}

func BenchmarkUint256ParseDecimal(b *testing.B) {
	s := "57896044618658097711785492504343953926634992332820282019728792003956564819967"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchSinkU256, _ = ParseDecimal(s, MaxAmountDigits)
	}
}

func BenchmarkFloorDivInt64(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchSinkInt64, _ = FloorDivInt64(-int64(i)-1, 20)
	}
}

func TestUint256FromBigIntWrapAndMulDivWrap(t *testing.T) {
	t.Parallel()

	two256 := new(big.Int).Lsh(big.NewInt(1), 256)
	maxU := MaxUint256()

	// nil and 0
	if got, out := FromBigIntWrap(nil); got != ZeroUint256() || out {
		t.Fatalf("FromBigIntWrap(nil) = (%s, %v), want (0, false)", got, out)
	}
	if got, out := FromBigIntWrap(big.NewInt(0)); got != ZeroUint256() || out {
		t.Fatalf("FromBigIntWrap(0) = (%s, %v), want (0, false)", got, out)
	}
	// Exact upper bound 2^256 - 1
	if got, out := FromBigIntWrap(maxU.ToBigInt()); got != maxU || out {
		t.Fatalf("FromBigIntWrap(MaxUint256) = (%s, %v), want (MaxUint256, false)", got, out)
	}
	// Overflow 2^256 -> 0, outOfRange=true
	if got, out := FromBigIntWrap(two256); got != ZeroUint256() || !out {
		t.Fatalf("FromBigIntWrap(2^256) = (%s, %v), want (0, true)", got, out)
	}
	// Overflow 2^256 + 42 -> 42, outOfRange=true
	if got, out := FromBigIntWrap(new(big.Int).Add(two256, big.NewInt(42))); got != FromUint64(42) || !out {
		t.Fatalf("FromBigIntWrap(2^256+42) = (%s, %v), want (42, true)", got, out)
	}
	// Negative -1 -> MaxUint256, outOfRange=true (two's-complement math.U256)
	if got, out := FromBigIntWrap(big.NewInt(-1)); got != maxU || !out {
		t.Fatalf("FromBigIntWrap(-1) = (%s, %v), want (MaxUint256, true)", got, out)
	}
	// Negative -5 -> 2^256 - 5, outOfRange=true
	wantNeg5, _ := maxU.Sub(FromUint64(4))
	if got, out := FromBigIntWrap(big.NewInt(-5)); got != wantNeg5 || !out {
		t.Fatalf("FromBigIntWrap(-5) = (%s, %v), want (%s, true)", got, out, wantNeg5)
	}

	// MulDivWrap: division by zero
	if _, _, err := OneUint256().MulDivWrap(OneUint256(), ZeroUint256()); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("MulDivWrap(/0) err = %v, want ErrDivisionByZero", err)
	}
	// MulDivWrap: exact quotient overflow wraps mod 2^256.
	// ((2^255 - 1) * 21) / 10 exceeds 2^256 - 1.
	max255 := Uint256{^uint64(0), ^uint64(0), ^uint64(0), (uint64(1) << 63) - 1}
	gotQ, ov, err := max255.MulDivWrap(FromUint64(21), FromUint64(10))
	if err != nil || !ov {
		t.Fatalf("MulDivWrap overflow = (%s, ov=%v, err=%v), want ov=true, err=nil", gotQ, ov, err)
	}
	exactQ := new(big.Int).Quo(new(big.Int).Mul(max255.ToBigInt(), big.NewInt(21)), big.NewInt(10))
	wantQ, wantOut := FromBigIntWrap(exactQ)
	if !wantOut || gotQ != wantQ {
		t.Fatalf("MulDivWrap wrapped quotient = %s, want %s", gotQ, wantQ)
	}
}
