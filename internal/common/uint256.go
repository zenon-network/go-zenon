package common

import (
	"encoding/binary"
	"errors"
	"math"
	"math/big"
	"math/bits"
)

// MaxAmountDigits is the maximum number of ASCII base-10 digits accepted for
// JSON-RPC amount strings before integer parsing (preventing CPU DoS).
// 2^255 - 1 has 77 decimal digits.
const MaxAmountDigits = 77

// Arithmetic and numeric parsing sentinel errors.
var (
	ErrUint256Overflow      = errors.New("uint256 overflow")
	ErrUint256Underflow     = errors.New("uint256 underflow")
	ErrDivisionByZero       = errors.New("division by zero")
	ErrInvalidUint256Bytes  = errors.New("invalid uint256 byte length")
	ErrInvalidDecimal       = errors.New("invalid decimal string")
	ErrDecimalTooManyDigits = errors.New("decimal string exceeds maximum digits")
	ErrNegativeUint256      = errors.New("negative value cannot be represented as uint256")
	ErrNilBigInt            = errors.New("nil big.Int")
	ErrInt64Overflow        = errors.New("int64 overflow")
	ErrNonPositiveDivisor   = errors.New("floor division requires positive divisor")
)

// Uint256 represents an unsigned 256-bit integer stored as 4 little-endian
// 64-bit limbs: value = u[0] + u[1]*2^64 + u[2]*2^128 + u[3]*2^192.
// It is a pointer-free value type suitable for zero-allocation stack math.
type Uint256 [4]uint64

// ZeroUint256 returns the additive identity 0.
func ZeroUint256() Uint256 {
	return Uint256{}
}

// OneUint256 returns the multiplicative identity 1.
func OneUint256() Uint256 {
	return Uint256{1, 0, 0, 0}
}

// MaxUint256 returns 2^256 - 1.
func MaxUint256() Uint256 {
	return Uint256{^uint64(0), ^uint64(0), ^uint64(0), ^uint64(0)}
}

// FromUint64 constructs a Uint256 from a uint64.
func FromUint64(v uint64) Uint256 {
	return Uint256{v, 0, 0, 0}
}

// FromBytes32 decodes a fixed 32-byte big-endian representation into a Uint256.
func FromBytes32(b [32]byte) Uint256 {
	return Uint256{
		binary.BigEndian.Uint64(b[24:32]),
		binary.BigEndian.Uint64(b[16:24]),
		binary.BigEndian.Uint64(b[8:16]),
		binary.BigEndian.Uint64(b[0:8]),
	}
}

// FromBytes decodes a big-endian byte slice of length 0..32 into a Uint256.
// An empty slice decodes as 0. Slices longer than 32 bytes return ErrInvalidUint256Bytes.
func FromBytes(b []byte) (Uint256, error) {
	if len(b) > 32 {
		return Uint256{}, ErrInvalidUint256Bytes
	}
	if len(b) == 0 {
		return Uint256{}, nil
	}
	var buf [32]byte
	copy(buf[32-len(b):], b)
	return FromBytes32(buf), nil
}

var bigUint256Mask = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))

// FromBigInt converts a non-negative *big.Int in [0, 2^256-1] into a Uint256.
func FromBigInt(v *big.Int) (Uint256, error) {
	if v == nil {
		return Uint256{}, ErrNilBigInt
	}
	if v.Sign() < 0 {
		return Uint256{}, ErrNegativeUint256
	}
	if v.BitLen() > 256 {
		return Uint256{}, ErrUint256Overflow
	}
	var buf [32]byte
	v.FillBytes(buf[:])
	return FromBytes32(buf), nil
}

// FromBigIntWrap converts v into (v mod 2^256) using two's-complement masking
// matching Ethereum/go-zenon math.U256 ABI packing, and reports whether v fell
// outside [0, 2^256-1] (negative or >= 2^256). A nil v returns (0, false).
func FromBigIntWrap(v *big.Int) (val Uint256, outOfRange bool) {
	if v == nil || v.Sign() == 0 {
		return Uint256{}, false
	}
	if v.Sign() > 0 && v.BitLen() <= 256 {
		var buf [32]byte
		v.FillBytes(buf[:])
		return FromBytes32(buf), false
	}
	masked := new(big.Int).And(v, bigUint256Mask)
	var buf [32]byte
	masked.FillBytes(buf[:])
	return FromBytes32(buf), true
}

// ToBigInt converts u into a newly allocated *big.Int.
func (u Uint256) ToBigInt() *big.Int {
	b := u.ToBytes32()
	return new(big.Int).SetBytes(b[:])
}

// ToBytes32 encodes u as a fixed 32-byte big-endian left-padded array
// (equivalent to BigIntToBytes; 0 encodes as 32 zero bytes).
func (u Uint256) ToBytes32() [32]byte {
	var out [32]byte
	binary.BigEndian.PutUint64(out[0:8], u[3])
	binary.BigEndian.PutUint64(out[8:16], u[2])
	binary.BigEndian.PutUint64(out[16:24], u[1])
	binary.BigEndian.PutUint64(out[24:32], u[0])
	return out
}

// ToMinimalBytes encodes u as minimal big-endian bytes without leading zero bytes
// (equivalent to big.Int.Bytes(); 0 encodes as an empty slice []byte{}).
func (u Uint256) ToMinimalBytes() []byte {
	if u.IsZero() {
		return []byte{}
	}
	b := u.ToBytes32()
	i := 0
	for i < 32 && b[i] == 0 {
		i++
	}
	out := make([]byte, 32-i)
	copy(out, b[i:])
	return out
}

// Uint64 returns the low 64 bits and reports whether u fits in uint64.
func (u Uint256) Uint64() (uint64, bool) {
	return u[0], (u[1] | u[2] | u[3]) == 0
}

// IsZero reports whether u == 0.
func (u Uint256) IsZero() bool {
	return (u[0] | u[1] | u[2] | u[3]) == 0
}

// BitLen returns the minimum number of bits required to represent u (0 for 0).
func (u Uint256) BitLen() int {
	if u[3] != 0 {
		return 192 + bits.Len64(u[3])
	}
	if u[2] != 0 {
		return 128 + bits.Len64(u[2])
	}
	if u[1] != 0 {
		return 64 + bits.Len64(u[1])
	}
	return bits.Len64(u[0])
}

// Cmp compares u and v and returns -1 if u < v, 0 if u == v, or +1 if u > v.
func (u Uint256) Cmp(v Uint256) int {
	for i := 3; i >= 0; i-- {
		if u[i] < v[i] {
			return -1
		}
		if u[i] > v[i] {
			return 1
		}
	}
	return 0
}

// Add returns (u + v) mod 2^256 and reports whether addition overflowed 256 bits.
func (u Uint256) Add(v Uint256) (sum Uint256, overflow bool) {
	var carry uint64
	sum[0], carry = bits.Add64(u[0], v[0], 0)
	sum[1], carry = bits.Add64(u[1], v[1], carry)
	sum[2], carry = bits.Add64(u[2], v[2], carry)
	sum[3], carry = bits.Add64(u[3], v[3], carry)
	return sum, carry != 0
}

// Sub returns (u - v) mod 2^256 and reports whether subtraction underflowed (< 0).
func (u Uint256) Sub(v Uint256) (diff Uint256, underflow bool) {
	var borrow uint64
	diff[0], borrow = bits.Sub64(u[0], v[0], 0)
	diff[1], borrow = bits.Sub64(u[1], v[1], borrow)
	diff[2], borrow = bits.Sub64(u[2], v[2], borrow)
	diff[3], borrow = bits.Sub64(u[3], v[3], borrow)
	return diff, borrow != 0
}

// Mul returns (u * v) mod 2^256 and reports whether multiplication overflowed 256 bits.
func (u Uint256) Mul(v Uint256) (prod Uint256, overflow bool) {
	p := mul512(u, v)
	return Uint256{p[0], p[1], p[2], p[3]}, (p[4] | p[5] | p[6] | p[7]) != 0
}

// mul512 computes the exact 512-bit product of u and v as 8 little-endian limbs.
func mul512(u, v Uint256) [8]uint64 {
	var p [8]uint64
	for i := 0; i < 4; i++ {
		if u[i] == 0 {
			continue
		}
		var carry uint64
		for j := 0; j < 4; j++ {
			hi, lo := bits.Mul64(u[i], v[j])
			var c1, c2 uint64
			lo, c1 = bits.Add64(lo, p[i+j], 0)
			lo, c2 = bits.Add64(lo, carry, 0)
			p[i+j] = lo
			carry = hi + c1 + c2
		}
		p[i+4] = carry
	}
	return p
}

// DivMod computes the exact quotient q and remainder r such that u = q*v + r
// with 0 <= r < v. Returns ErrDivisionByZero if v == 0.
func (u Uint256) DivMod(v Uint256) (q, r Uint256, err error) {
	if v.IsZero() {
		return Uint256{}, Uint256{}, ErrDivisionByZero
	}
	cmp := u.Cmp(v)
	if cmp < 0 {
		return Uint256{}, u, nil
	}
	if cmp == 0 {
		return Uint256{1, 0, 0, 0}, Uint256{}, nil
	}
	if (v[1] | v[2] | v[3]) == 0 {
		if (u[1] | u[2] | u[3]) == 0 {
			return Uint256{u[0] / v[0]}, Uint256{u[0] % v[0]}, nil
		}
		var rem uint64
		q[3], rem = bits.Div64(rem, u[3], v[0])
		q[2], rem = bits.Div64(rem, u[2], v[0])
		q[1], rem = bits.Div64(rem, u[1], v[0])
		q[0], rem = bits.Div64(rem, u[0], v[0])
		return q, Uint256{rem}, nil
	}
	q512, rem := divMod512By256([8]uint64{u[0], u[1], u[2], u[3]}, v)
	return Uint256{q512[0], q512[1], q512[2], q512[3]}, rem, nil
}

// MulDivWrap computes floor((u * v) / d) using an exact 512-bit intermediate
// product, returning (quotient mod 2^256) and whether the exact quotient
// overflowed 256 bits. Returns ErrDivisionByZero if d == 0.
func (u Uint256) MulDivWrap(v, d Uint256) (quot Uint256, overflow bool, err error) {
	if d.IsZero() {
		return Uint256{}, false, ErrDivisionByZero
	}
	if u.IsZero() || v.IsZero() {
		return Uint256{}, false, nil
	}
	prod := mul512(u, v)
	q, _ := divMod512By256(prod, d)
	return Uint256{q[0], q[1], q[2], q[3]}, (q[4] | q[5] | q[6] | q[7]) != 0, nil
}

// MulDiv computes floor((u * v) / d) using an exact 512-bit intermediate product.
// Returns ErrDivisionByZero if d == 0, or ErrUint256Overflow if the quotient >= 2^256.
func (u Uint256) MulDiv(v, d Uint256) (Uint256, error) {
	q, ov, err := u.MulDivWrap(v, d)
	if err != nil {
		return Uint256{}, err
	}
	if ov {
		return Uint256{}, ErrUint256Overflow
	}
	return q, nil
}

// divMod512By256 divides a non-negative 512-bit dividend u by a non-zero 256-bit
// divisor v using stack-only Knuth Algorithm D. Caller must guarantee v != 0.
func divMod512By256(u [8]uint64, v Uint256) (q [8]uint64, r Uint256) {
	uLen := 8
	for uLen > 0 && u[uLen-1] == 0 {
		uLen--
	}
	if uLen == 0 {
		return q, r
	}

	n := 4
	for n > 0 && v[n-1] == 0 {
		n--
	}
	if uLen < n {
		for i := 0; i < uLen; i++ {
			r[i] = u[i]
		}
		return q, r
	}

	if n == 1 {
		var rem uint64
		for i := uLen - 1; i >= 0; i-- {
			q[i], rem = bits.Div64(rem, u[i], v[0])
		}
		r[0] = rem
		return q, r
	}

	// Knuth Algorithm D (TAOCP Vol. 2, 4.3.1), n >= 2, uLen >= n.
	m := uLen - n
	shift := uint(bits.LeadingZeros64(v[n-1]))

	var vn [4]uint64
	var un [9]uint64
	if shift == 0 {
		for i := 0; i < n; i++ {
			vn[i] = v[i]
		}
		for i := 0; i < uLen; i++ {
			un[i] = u[i]
		}
	} else {
		invShift := 64 - shift
		for i := n - 1; i > 0; i-- {
			vn[i] = (v[i] << shift) | (v[i-1] >> invShift)
		}
		vn[0] = v[0] << shift

		un[uLen] = u[uLen-1] >> invShift
		for i := uLen - 1; i > 0; i-- {
			un[i] = (u[i] << shift) | (u[i-1] >> invShift)
		}
		un[0] = u[0] << shift
	}

	vTop := vn[n-1]
	vNext := vn[n-2]

	for j := m; j >= 0; j-- {
		uHi := un[j+n]
		uLo := un[j+n-1]

		var qhat, rhat, rhatOverflow uint64
		if uHi >= vTop {
			qhat = ^uint64(0)
			rhat, rhatOverflow = bits.Add64(uLo, vTop, 0)
		} else {
			qhat, rhat = bits.Div64(uHi, uLo, vTop)
		}

		for rhatOverflow == 0 {
			pHi, pLo := bits.Mul64(qhat, vNext)
			if pHi < rhat || (pHi == rhat && pLo <= un[j+n-2]) {
				break
			}
			qhat--
			rhat, rhatOverflow = bits.Add64(rhat, vTop, 0)
		}

		// Multiply and subtract: un[j..j+n] -= qhat * vn[0..n-1].
		var mulCarry, subBorrow uint64
		for i := 0; i < n; i++ {
			pHi, pLo := bits.Mul64(qhat, vn[i])
			var c uint64
			pLo, c = bits.Add64(pLo, mulCarry, 0)
			mulCarry = pHi + c
			un[j+i], subBorrow = bits.Sub64(un[j+i], pLo, subBorrow)
		}
		var finalBorrow uint64
		un[j+n], finalBorrow = bits.Sub64(un[j+n], mulCarry, subBorrow)

		// D6: add back if trial quotient was 1 too large.
		if finalBorrow != 0 {
			qhat--
			var addCarry uint64
			for i := 0; i < n; i++ {
				un[j+i], addCarry = bits.Add64(un[j+i], vn[i], addCarry)
			}
			un[j+n] += addCarry
		}

		q[j] = qhat
	}

	// D8: unnormalize remainder.
	if shift == 0 {
		for i := 0; i < n; i++ {
			r[i] = un[i]
		}
	} else {
		invShift := 64 - shift
		for i := 0; i < n-1; i++ {
			r[i] = (un[i] >> shift) | (un[i+1] << invShift)
		}
		r[n-1] = un[n-1] >> shift
	}
	return q, r
}

// pow10Table holds 10^k for k in 0..19 (all fit in uint64).
var pow10Table = [20]uint64{
	1,
	10,
	100,
	1_000,
	10_000,
	100_000,
	1_000_000,
	10_000_000,
	100_000_000,
	1_000_000_000,
	10_000_000_000,
	100_000_000_000,
	1_000_000_000_000,
	10_000_000_000_000,
	100_000_000_000_000,
	1_000_000_000_000_000,
	10_000_000_000_000_000,
	100_000_000_000_000_000,
	1_000_000_000_000_000_000,
	10_000_000_000_000_000_000,
}

// mulAddUint64 computes u*mul + add and reports whether the result overflowed 256 bits.
func (u Uint256) mulAddUint64(mul, add uint64) (out Uint256, overflow bool) {
	carry := add
	for i := 0; i < 4; i++ {
		hi, lo := bits.Mul64(u[i], mul)
		var c uint64
		lo, c = bits.Add64(lo, carry, 0)
		out[i] = lo
		carry = hi + c
	}
	return out, carry != 0
}

// ParseDecimal parses an ASCII base-10 string (with optional leading '+' or '-')
// into a Uint256 with zero heap allocations. Leading '+' is accepted ("+100" -> 100,
// "+0" -> 0, rejecting "+" alone), and "-0" / "-00" parse as 0 while negative
// non-zero values return ErrNegativeUint256. When maxDigits > 0, an optional
// leading '-' is excluded from the length cap while an optional leading '+'
// counts toward maxDigits (checked before parsing, including leading zeros),
// rejecting over-length inputs with ErrDecimalTooManyDigits. When maxDigits == 0,
// no digit-length cap is imposed beyond 256-bit overflow.
func ParseDecimal(s string, maxDigits int) (Uint256, error) {
	if maxDigits < 0 || len(s) == 0 {
		return Uint256{}, ErrInvalidDecimal
	}
	if s[0] == '-' {
		rest := s[1:]
		if len(rest) == 0 {
			return Uint256{}, ErrInvalidDecimal
		}
		if maxDigits > 0 && len(rest) > maxDigits {
			return Uint256{}, ErrDecimalTooManyDigits
		}
		nonZero := false
		for i := 0; i < len(rest); i++ {
			if rest[i] < '0' || rest[i] > '9' {
				return Uint256{}, ErrInvalidDecimal
			}
			if rest[i] != '0' {
				nonZero = true
			}
		}
		if !nonZero {
			return Uint256{}, nil
		}
		return Uint256{}, ErrNegativeUint256
	}
	if maxDigits > 0 && len(s) > maxDigits {
		return Uint256{}, ErrDecimalTooManyDigits
	}
	if s[0] == '+' {
		s = s[1:]
		if len(s) == 0 {
			return Uint256{}, ErrInvalidDecimal
		}
	}

	var acc Uint256
	i := 0
	for i < len(s) {
		end := i + 19
		if end > len(s) {
			end = len(s)
		}
		var chunk uint64
		for j := i; j < end; j++ {
			c := s[j]
			if c < '0' || c > '9' {
				return Uint256{}, ErrInvalidDecimal
			}
			chunk = chunk*10 + uint64(c-'0')
		}
		var overflow bool
		acc, overflow = acc.mulAddUint64(pow10Table[end-i], chunk)
		if overflow {
			return Uint256{}, ErrUint256Overflow
		}
		i = end
	}
	return acc, nil
}

// String formats u as a canonical unsigned base-10 ASCII string.
func (u Uint256) String() string {
	if u.IsZero() {
		return "0"
	}
	const base = uint64(10_000_000_000_000_000_000) // 10^19
	var buf [78]byte
	pos := len(buf)
	cur := u
	for !cur.IsZero() {
		var rem uint64
		cur[3], rem = bits.Div64(rem, cur[3], base)
		cur[2], rem = bits.Div64(rem, cur[2], base)
		cur[1], rem = bits.Div64(rem, cur[1], base)
		cur[0], rem = bits.Div64(rem, cur[0], base)

		if !cur.IsZero() {
			for k := 0; k < 19; k++ {
				pos--
				buf[pos] = byte('0' + rem%10)
				rem /= 10
			}
		} else {
			for rem > 0 {
				pos--
				buf[pos] = byte('0' + rem%10)
				rem /= 10
			}
		}
	}
	return string(buf[pos:])
}

// TruncDivInt64 computes truncated integer division a / b rounding toward zero
// (matching Go's / operator and big.Int.Quo).
// Returns ErrDivisionByZero if b == 0, or ErrInt64Overflow if a == MinInt64 && b == -1.
func TruncDivInt64(a, b int64) (int64, error) {
	if b == 0 {
		return 0, ErrDivisionByZero
	}
	if a == math.MinInt64 && b == -1 {
		return 0, ErrInt64Overflow
	}
	return a / b, nil
}

// FloorDivInt64 computes Euclidean floor division floor(a / b) rounding toward
// -infinity for a strictly positive divisor b > 0 (matching Go's big.Int.Div
// and Dynamic Plasma NextResourcePrice step-down).
// For example: FloorDivInt64(-1, 20) == -1, FloorDivInt64(-20, 20) == -1,
// FloorDivInt64(-21, 20) == -2.
// Returns ErrDivisionByZero if b == 0, or ErrNonPositiveDivisor if b < 0.
func FloorDivInt64(a, b int64) (int64, error) {
	if b == 0 {
		return 0, ErrDivisionByZero
	}
	if b < 0 {
		return 0, ErrNonPositiveDivisor
	}
	q := a / b
	if a%b < 0 {
		q--
	}
	return q, nil
}

// TruncDivBig computes truncated integer division of a by b rounding toward zero
// (matching big.Int.Quo) without mutating a or b.
func TruncDivBig(a, b *big.Int) (*big.Int, error) {
	if a == nil || b == nil {
		return nil, ErrNilBigInt
	}
	if b.Sign() == 0 {
		return nil, ErrDivisionByZero
	}
	return new(big.Int).Quo(a, b), nil
}

// FloorDivBig computes Euclidean floor division of a by a strictly positive
// divisor b > 0 rounding toward -infinity (matching big.Int.Div for b > 0)
// without mutating a or b.
func FloorDivBig(a, b *big.Int) (*big.Int, error) {
	if a == nil || b == nil {
		return nil, ErrNilBigInt
	}
	if b.Sign() == 0 {
		return nil, ErrDivisionByZero
	}
	if b.Sign() < 0 {
		return nil, ErrNonPositiveDivisor
	}
	return new(big.Int).Div(a, b), nil
}
