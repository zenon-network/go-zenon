package crypto

import (
	"encoding/binary"
	"math/bits"
	"sync"
)

const (
	secpPC uint64 = 0x1000003d1 // 2^256 - p = 2^32 + 977

	// 2^256 - n (129-bit constant: scNC2 == 1).
	scNC0 uint64 = 0x402da1732fc9bebf
	scNC1 uint64 = 0x4551231950b75fc4
)

// fe represents a canonical element of F_p (0 <= x < p) as 4 scalar uint64
// struct fields so Go's register ABI passes and returns values in GP registers
// (R0..R7 on arm64/amd64) rather than spilling [4]uint64 arrays to the stack.
type fe struct {
	d0, d1, d2, d3 uint64
}

// sc represents a canonical scalar mod n (0 <= x < n) in register-passed fields.
type sc struct {
	d0, d1, d2, d3 uint64
}

type affPt struct {
	x, y fe
}

type jacPt struct {
	x, y, z fe
}

var (
	feOne   = fe{1, 0, 0, 0}
	feSeven = fe{7, 0, 0, 0}
	feP     = fe{0xfffffffefffffc2f, 0xffffffffffffffff, 0xffffffffffffffff, 0xffffffffffffffff}
	feGx    = fe{0x59f2815b16f81798, 0x029bfcdb2dce28d9, 0x55a06295ce870b07, 0x79be667ef9dcbbac}
	feGy    = fe{0x9c47d08ffb10d4b8, 0xfd17b448a6855419, 0x5da4fbfc0e1108a8, 0x483ada7726a3c465}

	// GLV endomorphism constants for secp256k1 (y^2 = x^3 + 7):
	// phi(x, y) = (beta * x mod p, y) == [lambda](x, y), where
	// beta^3 ≡ 1 (mod p) and lambda^3 ≡ 1 (mod n).
	feBeta = fe{0xc1396c28719501ee, 0x9cf0497512f58995, 0x6e64479eac3434e9, 0x7ae96a2b657c0710}

	scN     = sc{0xbfd25e8cd0364141, 0xbaaedce6af48a03b, 0xfffffffffffffffe, 0xffffffffffffffff}
	scNm2   = sc{0xbfd25e8cd036413f, 0xbaaedce6af48a03b, 0xfffffffffffffffe, 0xffffffffffffffff}
	scHalfN = sc{0xdfe92f46681b20a0, 0x5d576e7357a4501d, 0xffffffffffffffff, 0x7fffffffffffffff}

	scLambda = sc{0xdf02967c1b23bd72, 0x122e22ea20816678, 0xa5261c028812645a, 0x5363ad4cc05c30e0}
	// Shortest GLV lattice basis: v1 = (a1, -b1Abs), v2 = (a2, b2) with b2 == a1,
	// satisfying a1 - b1Abs*lambda ≡ 0 (mod n), a2 + b2*lambda ≡ 0 (mod n), and a1*b2 + b1Abs*a2 == n.
	scB1Abs = sc{0x6f547fa90abfe4c3, 0xe4437ed6010e8828, 0, 0}
	scB2    = sc{0xe86c90e49284eb15, 0x3086d221a7d46bcd, 0, 0}
	// Precomputed Babai rounding constants: g1 = round(2^384 * b2 / n), g2 = round(2^384 * b1Abs / n).
	scG1 = sc{0xe893209a45dbb031, 0x3daa8a1471e8ca7f, 0xe86c90e49284eb15, 0x3086d221a7d46bcd}
	scG2 = sc{0x1571b4ae8ac47f71, 0x221208ac9df506c6, 0x6f547fa90abfe4c4, 0xe4437ed6010e8828}
)

// --- Constant-time selection & classification helpers ---

// ctIsZeroU64 returns 1 if v == 0 and 0 otherwise without branching.
func ctIsZeroU64(v uint64) uint64 {
	return ((v | -v) >> 63) ^ 1
}

// ctEqU64 returns 1 if a == b and 0 otherwise without branching.
func ctEqU64(a, b uint64) uint64 {
	return ctIsZeroU64(a ^ b)
}

func (a fe) isZero() bool    { return (a.d0 | a.d1 | a.d2 | a.d3) == 0 }
func (a fe) isOdd() bool     { return a.d0&1 == 1 }
func (a sc) isZero() bool    { return (a.d0 | a.d1 | a.d2 | a.d3) == 0 }
func (p *jacPt) isInf() bool { return (p.z.d0 | p.z.d1 | p.z.d2 | p.z.d3) == 0 }
func ctIsZeroFE(a fe) uint64 { return ctIsZeroU64(a.d0 | a.d1 | a.d2 | a.d3) }

func feCMov(dst *fe, src fe, choice uint64) {
	m := -(choice & 1)
	dst.d0 ^= m & (dst.d0 ^ src.d0)
	dst.d1 ^= m & (dst.d1 ^ src.d1)
	dst.d2 ^= m & (dst.d2 ^ src.d2)
	dst.d3 ^= m & (dst.d3 ^ src.d3)
}

func scCMov(dst *sc, src sc, choice uint64) {
	m := -(choice & 1)
	dst.d0 ^= m & (dst.d0 ^ src.d0)
	dst.d1 ^= m & (dst.d1 ^ src.d1)
	dst.d2 ^= m & (dst.d2 ^ src.d2)
	dst.d3 ^= m & (dst.d3 ^ src.d3)
}

func affPtCMov(dst, src *affPt, choice uint64) {
	m := -(choice & 1)
	dst.x.d0 ^= m & (dst.x.d0 ^ src.x.d0)
	dst.x.d1 ^= m & (dst.x.d1 ^ src.x.d1)
	dst.x.d2 ^= m & (dst.x.d2 ^ src.x.d2)
	dst.x.d3 ^= m & (dst.x.d3 ^ src.x.d3)
	dst.y.d0 ^= m & (dst.y.d0 ^ src.y.d0)
	dst.y.d1 ^= m & (dst.y.d1 ^ src.y.d1)
	dst.y.d2 ^= m & (dst.y.d2 ^ src.y.d2)
	dst.y.d3 ^= m & (dst.y.d3 ^ src.y.d3)
}

func jacPtCMov(dst, src *jacPt, choice uint64) {
	m := -(choice & 1)
	dst.x.d0 ^= m & (dst.x.d0 ^ src.x.d0)
	dst.x.d1 ^= m & (dst.x.d1 ^ src.x.d1)
	dst.x.d2 ^= m & (dst.x.d2 ^ src.x.d2)
	dst.x.d3 ^= m & (dst.x.d3 ^ src.x.d3)
	dst.y.d0 ^= m & (dst.y.d0 ^ src.y.d0)
	dst.y.d1 ^= m & (dst.y.d1 ^ src.y.d1)
	dst.y.d2 ^= m & (dst.y.d2 ^ src.y.d2)
	dst.y.d3 ^= m & (dst.y.d3 ^ src.y.d3)
	dst.z.d0 ^= m & (dst.z.d0 ^ src.z.d0)
	dst.z.d1 ^= m & (dst.z.d1 ^ src.z.d1)
	dst.z.d2 ^= m & (dst.z.d2 ^ src.z.d2)
	dst.z.d3 ^= m & (dst.z.d3 ^ src.z.d3)
}

// --- Register-ABI F_p arithmetic ---

func feFromLimbs(d0, d1, d2, d3 uint64) (fe, bool) {
	_, bw := bits.Sub64(d0, feP.d0, 0)
	_, bw = bits.Sub64(d1, feP.d1, bw)
	_, bw = bits.Sub64(d2, feP.d2, bw)
	_, bw = bits.Sub64(d3, feP.d3, bw)
	if bw == 0 {
		return fe{}, false
	}
	return fe{d0, d1, d2, d3}, true
}

func feFromBE32(b []byte) (fe, bool) {
	_ = b[31]
	return feFromLimbs(
		binary.BigEndian.Uint64(b[24:32]),
		binary.BigEndian.Uint64(b[16:24]),
		binary.BigEndian.Uint64(b[8:16]),
		binary.BigEndian.Uint64(b[0:8]),
	)
}

func (a fe) toBE32() [32]byte {
	var out [32]byte
	binary.BigEndian.PutUint64(out[0:8], a.d3)
	binary.BigEndian.PutUint64(out[8:16], a.d2)
	binary.BigEndian.PutUint64(out[16:24], a.d1)
	binary.BigEndian.PutUint64(out[24:32], a.d0)
	return out
}

func feAdd(a, b fe) fe {
	r0, cf := bits.Add64(a.d0, b.d0, 0)
	r1, cf := bits.Add64(a.d1, b.d1, cf)
	r2, cf := bits.Add64(a.d2, b.d2, cf)
	r3, cf := bits.Add64(a.d3, b.d3, cf)

	s0, sc := bits.Add64(r0, secpPC, 0)
	s1, sc := bits.Add64(r1, 0, sc)
	s2, sc := bits.Add64(r2, 0, sc)
	s3, sc := bits.Add64(r3, 0, sc)

	m := -(cf | sc)
	return fe{
		r0 ^ (m & (r0 ^ s0)),
		r1 ^ (m & (r1 ^ s1)),
		r2 ^ (m & (r2 ^ s2)),
		r3 ^ (m & (r3 ^ s3)),
	}
}

func feSub(a, b fe) fe {
	d0, bw := bits.Sub64(a.d0, b.d0, 0)
	d1, bw := bits.Sub64(a.d1, b.d1, bw)
	d2, bw := bits.Sub64(a.d2, b.d2, bw)
	d3, bw := bits.Sub64(a.d3, b.d3, bw)

	s0, sb := bits.Sub64(d0, secpPC, 0)
	s1, sb := bits.Sub64(d1, 0, sb)
	s2, sb := bits.Sub64(d2, 0, sb)
	s3, _ := bits.Sub64(d3, 0, sb)

	m := -bw
	return fe{
		d0 ^ (m & (d0 ^ s0)),
		d1 ^ (m & (d1 ^ s1)),
		d2 ^ (m & (d2 ^ s2)),
		d3 ^ (m & (d3 ^ s3)),
	}
}

func feNeg(a fe) fe {
	return feSub(fe{}, a)
}

// feMulPow2 computes (a * 2^k) mod p for k in {1, 2, 3} in constant time.
func feMulPow2(a fe, k uint) fe {
	sh := 64 - k
	hi := a.d3 >> sh
	r3 := (a.d3 << k) | (a.d2 >> sh)
	r2 := (a.d2 << k) | (a.d1 >> sh)
	r1 := (a.d1 << k) | (a.d0 >> sh)
	r0 := a.d0 << k

	r0, cf := bits.Add64(r0, hi*secpPC, 0)
	r1, cf = bits.Add64(r1, 0, cf)
	r2, cf = bits.Add64(r2, 0, cf)
	r3, cf = bits.Add64(r3, 0, cf)

	s0, sc := bits.Add64(r0, secpPC, 0)
	s1, sc := bits.Add64(r1, 0, sc)
	s2, sc := bits.Add64(r2, 0, sc)
	s3, sc := bits.Add64(r3, 0, sc)

	m := -(cf | sc)
	return fe{
		r0 ^ (m & (r0 ^ s0)),
		r1 ^ (m & (r1 ^ s1)),
		r2 ^ (m & (r2 ^ s2)),
		r3 ^ (m & (r3 ^ s3)),
	}
}

// feMul computes (a * b) mod p in a single register-passed leaf function
// (fused 4x4 schoolbook multiply + secp256k1 pseudo-Mersenne reduction).
func feMul(a, b fe) fe {
	a0, a1, a2, a3 := a.d0, a.d1, a.d2, a.d3
	b0, b1, b2, b3 := b.d0, b.d1, b.d2, b.d3

	// Row 0
	hi, t0 := bits.Mul64(a0, b0)
	c := hi
	hi, lo := bits.Mul64(a0, b1)
	t1, c1 := bits.Add64(lo, c, 0)
	c = hi + c1
	hi, lo = bits.Mul64(a0, b2)
	t2, c1 := bits.Add64(lo, c, 0)
	c = hi + c1
	hi, lo = bits.Mul64(a0, b3)
	t3, c1 := bits.Add64(lo, c, 0)
	t4 := hi + c1

	// Row 1
	hi, lo = bits.Mul64(a1, b0)
	t1, c1 = bits.Add64(t1, lo, 0)
	c = hi + c1
	hi, lo = bits.Mul64(a1, b1)
	lo, c1 = bits.Add64(lo, t2, 0)
	t2, c2 := bits.Add64(lo, c, 0)
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a1, b2)
	lo, c1 = bits.Add64(lo, t3, 0)
	t3, c2 = bits.Add64(lo, c, 0)
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a1, b3)
	lo, c1 = bits.Add64(lo, t4, 0)
	t4, c2 = bits.Add64(lo, c, 0)
	t5 := hi + c1 + c2

	// Row 2
	hi, lo = bits.Mul64(a2, b0)
	t2, c1 = bits.Add64(t2, lo, 0)
	c = hi + c1
	hi, lo = bits.Mul64(a2, b1)
	lo, c1 = bits.Add64(lo, t3, 0)
	t3, c2 = bits.Add64(lo, c, 0)
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a2, b2)
	lo, c1 = bits.Add64(lo, t4, 0)
	t4, c2 = bits.Add64(lo, c, 0)
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a2, b3)
	lo, c1 = bits.Add64(lo, t5, 0)
	t5, c2 = bits.Add64(lo, c, 0)
	t6 := hi + c1 + c2

	// Row 3
	hi, lo = bits.Mul64(a3, b0)
	t3, c1 = bits.Add64(t3, lo, 0)
	c = hi + c1
	hi, lo = bits.Mul64(a3, b1)
	lo, c1 = bits.Add64(lo, t4, 0)
	t4, c2 = bits.Add64(lo, c, 0)
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a3, b2)
	lo, c1 = bits.Add64(lo, t5, 0)
	t5, c2 = bits.Add64(lo, c, 0)
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a3, b3)
	lo, c1 = bits.Add64(lo, t6, 0)
	t6, c2 = bits.Add64(lo, c, 0)
	t7 := hi + c1 + c2

	// Reduce t[0..7] mod p = 2^256 - secpPC
	h0, l0 := bits.Mul64(t4, secpPC)
	h1, l1 := bits.Mul64(t5, secpPC)
	h2, l2 := bits.Mul64(t6, secpPC)
	h3, l3 := bits.Mul64(t7, secpPC)

	u0, c := bits.Add64(t0, l0, 0)
	u1, c := bits.Add64(t1, l1, c)
	u2, c := bits.Add64(t2, l2, c)
	u3, c := bits.Add64(t3, l3, c)
	u4 := c

	u1, c = bits.Add64(u1, h0, 0)
	u2, c = bits.Add64(u2, h1, c)
	u3, c = bits.Add64(u3, h2, c)
	u4 += h3 + c

	hi, lo = bits.Mul64(u4, secpPC)
	r0, cf := bits.Add64(u0, lo, 0)
	r1, cf := bits.Add64(u1, hi, cf)
	r2, cf := bits.Add64(u2, 0, cf)
	r3, cf := bits.Add64(u3, 0, cf)

	s0, sc := bits.Add64(r0, secpPC, 0)
	s1, sc := bits.Add64(r1, 0, sc)
	s2, sc := bits.Add64(r2, 0, sc)
	s3, sc := bits.Add64(r3, 0, sc)

	m := -(cf | sc)
	return fe{
		r0 ^ (m & (r0 ^ s0)),
		r1 ^ (m & (r1 ^ s1)),
		r2 ^ (m & (r2 ^ s2)),
		r3 ^ (m & (r3 ^ s3)),
	}
}

// feSqr computes a^2 mod p in a single register-passed leaf function
// (10 Mul64s + fused pseudo-Mersenne reduction).
func feSqr(a fe) fe {
	a0, a1, a2, a3 := a.d0, a.d1, a.d2, a.d3

	hi, t1 := bits.Mul64(a0, a1)
	c := hi
	hi, lo := bits.Mul64(a0, a2)
	t2, c1 := bits.Add64(lo, c, 0)
	c = hi + c1
	hi, lo = bits.Mul64(a0, a3)
	t3, c1 := bits.Add64(lo, c, 0)
	t4 := hi + c1

	hi, lo = bits.Mul64(a1, a2)
	t3, c1 = bits.Add64(t3, lo, 0)
	c = hi + c1
	hi, lo = bits.Mul64(a1, a3)
	t4, c1 = bits.Add64(t4, lo, 0)
	t4, c2 := bits.Add64(t4, c, 0)
	t5 := hi + c1 + c2

	hi, lo = bits.Mul64(a2, a3)
	t5, c1 = bits.Add64(t5, lo, 0)
	t6 := hi + c1

	t7 := t6 >> 63
	t6 = (t6 << 1) | (t5 >> 63)
	t5 = (t5 << 1) | (t4 >> 63)
	t4 = (t4 << 1) | (t3 >> 63)
	t3 = (t3 << 1) | (t2 >> 63)
	t2 = (t2 << 1) | (t1 >> 63)
	t1 = t1 << 1

	h0, t0 := bits.Mul64(a0, a0)
	h1, l1 := bits.Mul64(a1, a1)
	h2, l2 := bits.Mul64(a2, a2)
	h3, l3 := bits.Mul64(a3, a3)

	t1, c = bits.Add64(t1, h0, 0)
	t2, c = bits.Add64(t2, l1, c)
	t3, c = bits.Add64(t3, h1, c)
	t4, c = bits.Add64(t4, l2, c)
	t5, c = bits.Add64(t5, h2, c)
	t6, c = bits.Add64(t6, l3, c)
	t7 += h3 + c

	h0, l0 := bits.Mul64(t4, secpPC)
	h1, l1 = bits.Mul64(t5, secpPC)
	h2, l2 = bits.Mul64(t6, secpPC)
	h3, l3 = bits.Mul64(t7, secpPC)

	u0, c := bits.Add64(t0, l0, 0)
	u1, c := bits.Add64(t1, l1, c)
	u2, c := bits.Add64(t2, l2, c)
	u3, c := bits.Add64(t3, l3, c)
	u4 := c

	u1, c = bits.Add64(u1, h0, 0)
	u2, c = bits.Add64(u2, h1, c)
	u3, c = bits.Add64(u3, h2, c)
	u4 += h3 + c

	hi, lo = bits.Mul64(u4, secpPC)
	r0, cf := bits.Add64(u0, lo, 0)
	r1, cf := bits.Add64(u1, hi, cf)
	r2, cf := bits.Add64(u2, 0, cf)
	r3, cf := bits.Add64(u3, 0, cf)

	s0, sc := bits.Add64(r0, secpPC, 0)
	s1, sc := bits.Add64(r1, 0, sc)
	s2, sc := bits.Add64(r2, 0, sc)
	s3, sc := bits.Add64(r3, 0, sc)

	m := -(cf | sc)
	return fe{
		r0 ^ (m & (r0 ^ s0)),
		r1 ^ (m & (r1 ^ s1)),
		r2 ^ (m & (r2 ^ s2)),
		r3 ^ (m & (r3 ^ s3)),
	}
}

// feSqrN computes a^(2^n) mod p in a tight leaf loop with zero nested calls.
func feSqrN(a fe, n int) fe {
	a0, a1, a2, a3 := a.d0, a.d1, a.d2, a.d3
	for i := 0; i < n; i++ {
		hi, t1 := bits.Mul64(a0, a1)
		c := hi
		hi, lo := bits.Mul64(a0, a2)
		t2, c1 := bits.Add64(lo, c, 0)
		c = hi + c1
		hi, lo = bits.Mul64(a0, a3)
		t3, c1 := bits.Add64(lo, c, 0)
		t4 := hi + c1

		hi, lo = bits.Mul64(a1, a2)
		t3, c1 = bits.Add64(t3, lo, 0)
		c = hi + c1
		hi, lo = bits.Mul64(a1, a3)
		t4, c1 = bits.Add64(t4, lo, 0)
		t4, c2 := bits.Add64(t4, c, 0)
		t5 := hi + c1 + c2

		hi, lo = bits.Mul64(a2, a3)
		t5, c1 = bits.Add64(t5, lo, 0)
		t6 := hi + c1

		t7 := t6 >> 63
		t6 = (t6 << 1) | (t5 >> 63)
		t5 = (t5 << 1) | (t4 >> 63)
		t4 = (t4 << 1) | (t3 >> 63)
		t3 = (t3 << 1) | (t2 >> 63)
		t2 = (t2 << 1) | (t1 >> 63)
		t1 = t1 << 1

		h0, t0 := bits.Mul64(a0, a0)
		h1, l1 := bits.Mul64(a1, a1)
		h2, l2 := bits.Mul64(a2, a2)
		h3, l3 := bits.Mul64(a3, a3)

		t1, c = bits.Add64(t1, h0, 0)
		t2, c = bits.Add64(t2, l1, c)
		t3, c = bits.Add64(t3, h1, c)
		t4, c = bits.Add64(t4, l2, c)
		t5, c = bits.Add64(t5, h2, c)
		t6, c = bits.Add64(t6, l3, c)
		t7 += h3 + c

		h0, l0 := bits.Mul64(t4, secpPC)
		h1, l1 = bits.Mul64(t5, secpPC)
		h2, l2 = bits.Mul64(t6, secpPC)
		h3, l3 = bits.Mul64(t7, secpPC)

		u0, c := bits.Add64(t0, l0, 0)
		u1, c := bits.Add64(t1, l1, c)
		u2, c := bits.Add64(t2, l2, c)
		u3, c := bits.Add64(t3, l3, c)
		u4 := c

		u1, c = bits.Add64(u1, h0, 0)
		u2, c = bits.Add64(u2, h1, c)
		u3, c = bits.Add64(u3, h2, c)
		u4 += h3 + c

		hi, lo = bits.Mul64(u4, secpPC)
		r0, cf := bits.Add64(u0, lo, 0)
		r1, cf := bits.Add64(u1, hi, cf)
		r2, cf := bits.Add64(u2, 0, cf)
		r3, cf := bits.Add64(u3, 0, cf)

		s0, sc := bits.Add64(r0, secpPC, 0)
		s1, sc := bits.Add64(r1, 0, sc)
		s2, sc := bits.Add64(r2, 0, sc)
		s3, sc := bits.Add64(r3, 0, sc)

		m := -(cf | sc)
		a0 = r0 ^ (m & (r0 ^ s0))
		a1 = r1 ^ (m & (r1 ^ s1))
		a2 = r2 ^ (m & (r2 ^ s2))
		a3 = r3 ^ (m & (r3 ^ s3))
	}
	return fe{a0, a1, a2, a3}
}

// feChain223 computes x2 = a^(2^2-1), x22 = a^(2^22-1), x223 = a^(2^223-1)
// in 222 squarings + 11 multiplications (shared constant-time prefix for p-2 and (p+1)/4).
func feChain223(a fe) (x2, x22, x223 fe) {
	x2 = feMul(feSqr(a), a)
	x3 := feMul(feSqr(x2), a)
	x6 := feMul(feSqrN(x3, 3), x3)
	x9 := feMul(feSqrN(x6, 3), x3)
	x11 := feMul(feSqrN(x9, 2), x2)
	x22 = feMul(feSqrN(x11, 11), x11)
	x44 := feMul(feSqrN(x22, 22), x22)
	x88 := feMul(feSqrN(x44, 44), x44)
	x176 := feMul(feSqrN(x88, 88), x88)
	x220 := feMul(feSqrN(x176, 44), x44)
	x223 = feMul(feSqrN(x220, 3), x3)
	return x2, x22, x223
}

// feInv computes a^(p-2) mod p using a 255-squaring, 15-multiplication constant-time addition chain.
func feInv(a fe) fe {
	x2, x22, x223 := feChain223(a)
	t := feMul(feSqrN(x223, 23), x22)
	t = feMul(feSqrN(t, 5), a)
	t = feMul(feSqrN(t, 3), x2)
	return feMul(feSqrN(t, 2), a)
}

// feSqrt computes a^((p+1)/4) mod p using a 253-squaring, 13-multiplication constant-time addition chain.
func feSqrt(a fe) (fe, bool) {
	x2, x22, x223 := feChain223(a)
	t := feMul(feSqrN(x223, 23), x22)
	t = feMul(feSqrN(t, 6), x2)
	y := feSqrN(t, 2)
	if feSqr(y) != a {
		return fe{}, false
	}
	return y, true
}

// feBatchInv computes out[i] = zs[i]^-1 mod p using Montgomery's trick (1 feInv + 3*(n-1) feMul).
func feBatchInv(zs, out []fe) {
	n := len(zs)
	if n == 0 {
		return
	}
	out[0] = zs[0]
	for i := 1; i < n; i++ {
		out[i] = feMul(out[i-1], zs[i])
	}
	acc := feInv(out[n-1])
	for i := n - 1; i > 0; i-- {
		out[i] = feMul(acc, out[i-1])
		acc = feMul(acc, zs[i])
	}
	out[0] = acc
}

// feInvPublic computes a^-1 mod p for PUBLIC non-zero field elements (RecoverPubkey,
// VerifyBIP340, public table normalization) using Stein's binary extended GCD
// (zero multiplications, zero allocations; ~7x faster than Fermat addition chain).
// NEVER call on secret field elements; use constant-time feInv instead.
func feInvPublic(a fe) fe {
	if a.isZero() {
		return fe{}
	}
	const p0 = 0xfffffffefffffc2f
	const pHi = ^uint64(0)

	u := a
	v := fe{p0, pHi, pHi, pHi}
	x1 := fe{1, 0, 0, 0}
	x2 := fe{}

	for (u.d0 != 1 || (u.d1|u.d2|u.d3) != 0) && (v.d0 != 1 || (v.d1|v.d2|v.d3) != 0) {
		for u.d0&1 == 0 {
			u.d0 = (u.d0 >> 1) | (u.d1 << 63)
			u.d1 = (u.d1 >> 1) | (u.d2 << 63)
			u.d2 = (u.d2 >> 1) | (u.d3 << 63)
			u.d3 >>= 1
			if x1.d0&1 == 0 {
				x1.d0 = (x1.d0 >> 1) | (x1.d1 << 63)
				x1.d1 = (x1.d1 >> 1) | (x1.d2 << 63)
				x1.d2 = (x1.d2 >> 1) | (x1.d3 << 63)
				x1.d3 >>= 1
			} else {
				var c uint64
				x1.d0, c = bits.Add64(x1.d0, p0, 0)
				x1.d1, c = bits.Add64(x1.d1, pHi, c)
				x1.d2, c = bits.Add64(x1.d2, pHi, c)
				x1.d3, c = bits.Add64(x1.d3, pHi, c)
				x1.d0 = (x1.d0 >> 1) | (x1.d1 << 63)
				x1.d1 = (x1.d1 >> 1) | (x1.d2 << 63)
				x1.d2 = (x1.d2 >> 1) | (x1.d3 << 63)
				x1.d3 = (x1.d3 >> 1) | (c << 63)
			}
		}
		for v.d0&1 == 0 {
			v.d0 = (v.d0 >> 1) | (v.d1 << 63)
			v.d1 = (v.d1 >> 1) | (v.d2 << 63)
			v.d2 = (v.d2 >> 1) | (v.d3 << 63)
			v.d3 >>= 1
			if x2.d0&1 == 0 {
				x2.d0 = (x2.d0 >> 1) | (x2.d1 << 63)
				x2.d1 = (x2.d1 >> 1) | (x2.d2 << 63)
				x2.d2 = (x2.d2 >> 1) | (x2.d3 << 63)
				x2.d3 >>= 1
			} else {
				var c uint64
				x2.d0, c = bits.Add64(x2.d0, p0, 0)
				x2.d1, c = bits.Add64(x2.d1, pHi, c)
				x2.d2, c = bits.Add64(x2.d2, pHi, c)
				x2.d3, c = bits.Add64(x2.d3, pHi, c)
				x2.d0 = (x2.d0 >> 1) | (x2.d1 << 63)
				x2.d1 = (x2.d1 >> 1) | (x2.d2 << 63)
				x2.d2 = (x2.d2 >> 1) | (x2.d3 << 63)
				x2.d3 = (x2.d3 >> 1) | (c << 63)
			}
		}
		d0, bw := bits.Sub64(u.d0, v.d0, 0)
		d1, bw := bits.Sub64(u.d1, v.d1, bw)
		d2, bw := bits.Sub64(u.d2, v.d2, bw)
		d3, bw := bits.Sub64(u.d3, v.d3, bw)
		if bw == 0 {
			u = fe{d0, d1, d2, d3}
			x1 = feSub(x1, x2)
		} else {
			v.d0, bw = bits.Sub64(v.d0, u.d0, 0)
			v.d1, bw = bits.Sub64(v.d1, u.d1, bw)
			v.d2, bw = bits.Sub64(v.d2, u.d2, bw)
			v.d3, _ = bits.Sub64(v.d3, u.d3, bw)
			x2 = feSub(x2, x1)
		}
	}
	if u.d0 == 1 && (u.d1|u.d2|u.d3) == 0 {
		return x1
	}
	return x2
}

// --- Register-ABI scalar F_n arithmetic ---

func scFromBE32Raw(b []byte) sc {
	_ = b[31]
	return sc{
		binary.BigEndian.Uint64(b[24:32]),
		binary.BigEndian.Uint64(b[16:24]),
		binary.BigEndian.Uint64(b[8:16]),
		binary.BigEndian.Uint64(b[0:8]),
	}
}

// scFromBE32 parses a canonical scalar 0 <= x < n.
func scFromBE32(b []byte) (sc, bool) {
	v := scFromBE32Raw(b)
	_, bw := bits.Sub64(v.d0, scN.d0, 0)
	_, bw = bits.Sub64(v.d1, scN.d1, bw)
	_, bw = bits.Sub64(v.d2, scN.d2, bw)
	_, bw = bits.Sub64(v.d3, scN.d3, bw)
	if bw == 0 {
		return sc{}, false
	}
	return v, true
}

// scFromBE32Strict parses a non-zero canonical scalar 1 <= x < n.
func scFromBE32Strict(b []byte) (sc, bool) {
	v, ok := scFromBE32(b)
	if !ok || v.isZero() {
		return sc{}, false
	}
	return v, true
}

func (a sc) toBE32() [32]byte {
	var out [32]byte
	binary.BigEndian.PutUint64(out[0:8], a.d3)
	binary.BigEndian.PutUint64(out[8:16], a.d2)
	binary.BigEndian.PutUint64(out[16:24], a.d1)
	binary.BigEndian.PutUint64(out[24:32], a.d0)
	return out
}

// scIsOverHalfN returns 1 if a > floor(n/2) and 0 otherwise without branching.
func scIsOverHalfN(a sc) uint64 {
	_, bw := bits.Sub64(scHalfN.d0, a.d0, 0)
	_, bw = bits.Sub64(scHalfN.d1, a.d1, bw)
	_, bw = bits.Sub64(scHalfN.d2, a.d2, bw)
	_, bw = bits.Sub64(scHalfN.d3, a.d3, bw)
	return bw
}

func scAdd(a, b sc) sc {
	r0, cf := bits.Add64(a.d0, b.d0, 0)
	r1, cf := bits.Add64(a.d1, b.d1, cf)
	r2, cf := bits.Add64(a.d2, b.d2, cf)
	r3, cf := bits.Add64(a.d3, b.d3, cf)

	s0, bw := bits.Sub64(r0, scN.d0, 0)
	s1, bw := bits.Sub64(r1, scN.d1, bw)
	s2, bw := bits.Sub64(r2, scN.d2, bw)
	s3, bw := bits.Sub64(r3, scN.d3, bw)

	m := -(cf | (bw ^ 1))
	return sc{
		r0 ^ (m & (r0 ^ s0)),
		r1 ^ (m & (r1 ^ s1)),
		r2 ^ (m & (r2 ^ s2)),
		r3 ^ (m & (r3 ^ s3)),
	}
}

func scSub(a, b sc) sc {
	d0, bw := bits.Sub64(a.d0, b.d0, 0)
	d1, bw := bits.Sub64(a.d1, b.d1, bw)
	d2, bw := bits.Sub64(a.d2, b.d2, bw)
	d3, bw := bits.Sub64(a.d3, b.d3, bw)

	s0, cf := bits.Add64(d0, scN.d0, 0)
	s1, cf := bits.Add64(d1, scN.d1, cf)
	s2, cf := bits.Add64(d2, scN.d2, cf)
	s3, _ := bits.Add64(d3, scN.d3, cf)

	m := -bw
	return sc{
		d0 ^ (m & (d0 ^ s0)),
		d1 ^ (m & (d1 ^ s1)),
		d2 ^ (m & (d2 ^ s2)),
		d3 ^ (m & (d3 ^ s3)),
	}
}

func scNeg(a sc) sc {
	r0, bw := bits.Sub64(scN.d0, a.d0, 0)
	r1, bw := bits.Sub64(scN.d1, a.d1, bw)
	r2, bw := bits.Sub64(scN.d2, a.d2, bw)
	r3, _ := bits.Sub64(scN.d3, a.d3, bw)
	m := -(ctIsZeroU64(a.d0|a.d1|a.d2|a.d3) ^ 1)
	return sc{r0 & m, r1 & m, r2 & m, r3 & m}
}

func scReduce256(a sc) sc {
	s0, bw := bits.Sub64(a.d0, scN.d0, 0)
	s1, bw := bits.Sub64(a.d1, scN.d1, bw)
	s2, bw := bits.Sub64(a.d2, scN.d2, bw)
	s3, bw := bits.Sub64(a.d3, scN.d3, bw)
	m := -(bw ^ 1)
	return sc{
		a.d0 ^ (m & (a.d0 ^ s0)),
		a.d1 ^ (m & (a.d1 ^ s1)),
		a.d2 ^ (m & (a.d2 ^ s2)),
		a.d3 ^ (m & (a.d3 ^ s3)),
	}
}

func scMul512(a, b sc) [8]uint64 {
	var t [8]uint64
	a0, a1, a2, a3 := a.d0, a.d1, a.d2, a.d3
	b0, b1, b2, b3 := b.d0, b.d1, b.d2, b.d3

	// Row 0
	hi, lo := bits.Mul64(a0, b0)
	t[0] = lo
	c := hi
	hi, lo = bits.Mul64(a0, b1)
	lo, c1 := bits.Add64(lo, c, 0)
	t[1] = lo
	c = hi + c1
	hi, lo = bits.Mul64(a0, b2)
	lo, c1 = bits.Add64(lo, c, 0)
	t[2] = lo
	c = hi + c1
	hi, lo = bits.Mul64(a0, b3)
	lo, c1 = bits.Add64(lo, c, 0)
	t[3] = lo
	t[4] = hi + c1

	// Row 1
	hi, lo = bits.Mul64(a1, b0)
	lo, c1 = bits.Add64(lo, t[1], 0)
	t[1] = lo
	c = hi + c1
	hi, lo = bits.Mul64(a1, b1)
	lo, c1 = bits.Add64(lo, t[2], 0)
	lo, c2 := bits.Add64(lo, c, 0)
	t[2] = lo
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a1, b2)
	lo, c1 = bits.Add64(lo, t[3], 0)
	lo, c2 = bits.Add64(lo, c, 0)
	t[3] = lo
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a1, b3)
	lo, c1 = bits.Add64(lo, t[4], 0)
	lo, c2 = bits.Add64(lo, c, 0)
	t[4] = lo
	t[5] = hi + c1 + c2

	// Row 2
	hi, lo = bits.Mul64(a2, b0)
	lo, c1 = bits.Add64(lo, t[2], 0)
	t[2] = lo
	c = hi + c1
	hi, lo = bits.Mul64(a2, b1)
	lo, c1 = bits.Add64(lo, t[3], 0)
	lo, c2 = bits.Add64(lo, c, 0)
	t[3] = lo
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a2, b2)
	lo, c1 = bits.Add64(lo, t[4], 0)
	lo, c2 = bits.Add64(lo, c, 0)
	t[4] = lo
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a2, b3)
	lo, c1 = bits.Add64(lo, t[5], 0)
	lo, c2 = bits.Add64(lo, c, 0)
	t[5] = lo
	t[6] = hi + c1 + c2

	// Row 3
	hi, lo = bits.Mul64(a3, b0)
	lo, c1 = bits.Add64(lo, t[3], 0)
	t[3] = lo
	c = hi + c1
	hi, lo = bits.Mul64(a3, b1)
	lo, c1 = bits.Add64(lo, t[4], 0)
	lo, c2 = bits.Add64(lo, c, 0)
	t[4] = lo
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a3, b2)
	lo, c1 = bits.Add64(lo, t[5], 0)
	lo, c2 = bits.Add64(lo, c, 0)
	t[5] = lo
	c = hi + c1 + c2
	hi, lo = bits.Mul64(a3, b3)
	lo, c1 = bits.Add64(lo, t[6], 0)
	lo, c2 = bits.Add64(lo, c, 0)
	t[6] = lo
	t[7] = hi + c1 + c2

	return t
}

func scSqr512(a sc) [8]uint64 {
	a0, a1, a2, a3 := a.d0, a.d1, a.d2, a.d3

	hi, t1 := bits.Mul64(a0, a1)
	c := hi
	hi, lo := bits.Mul64(a0, a2)
	t2, c1 := bits.Add64(lo, c, 0)
	c = hi + c1
	hi, lo = bits.Mul64(a0, a3)
	t3, c1 := bits.Add64(lo, c, 0)
	t4 := hi + c1

	hi, lo = bits.Mul64(a1, a2)
	t3, c1 = bits.Add64(t3, lo, 0)
	c = hi + c1
	hi, lo = bits.Mul64(a1, a3)
	t4, c1 = bits.Add64(t4, lo, 0)
	t4, c2 := bits.Add64(t4, c, 0)
	t5 := hi + c1 + c2

	hi, lo = bits.Mul64(a2, a3)
	t5, c1 = bits.Add64(t5, lo, 0)
	t6 := hi + c1

	t7 := t6 >> 63
	t6 = (t6 << 1) | (t5 >> 63)
	t5 = (t5 << 1) | (t4 >> 63)
	t4 = (t4 << 1) | (t3 >> 63)
	t3 = (t3 << 1) | (t2 >> 63)
	t2 = (t2 << 1) | (t1 >> 63)
	t1 = t1 << 1

	h0, t0 := bits.Mul64(a0, a0)
	h1, l1 := bits.Mul64(a1, a1)
	h2, l2 := bits.Mul64(a2, a2)
	h3, l3 := bits.Mul64(a3, a3)

	t1, c = bits.Add64(t1, h0, 0)
	t2, c = bits.Add64(t2, l1, c)
	t3, c = bits.Add64(t3, h1, c)
	t4, c = bits.Add64(t4, l2, c)
	t5, c = bits.Add64(t5, h2, c)
	t6, c = bits.Add64(t6, l3, c)
	t7 += h3 + c

	return [8]uint64{t0, t1, t2, t3, t4, t5, t6, t7}
}

func scReduce512(t [8]uint64) sc {
	// Step 1: u[0..6] = t[0..3] + t[4..7] * (2^256 - n)
	var u [7]uint64
	copy(u[:4], t[:4])
	for i := 0; i < 4; i++ {
		ti := t[i+4]
		hi, lo := bits.Mul64(ti, scNC0)
		lo, c1 := bits.Add64(lo, u[i], 0)
		u[i] = lo
		carry := hi + c1

		hi, lo = bits.Mul64(ti, scNC1)
		lo, c1 = bits.Add64(lo, u[i+1], 0)
		lo, c2 := bits.Add64(lo, carry, 0)
		u[i+1] = lo
		carry = hi + c1 + c2

		// scNC2 == 1
		lo, c1 = bits.Add64(u[i+2], ti, 0)
		lo, c2 = bits.Add64(lo, carry, 0)
		u[i+2] = lo
		carry = c1 + c2

		for k := i + 3; k < 7; k++ {
			u[k], carry = bits.Add64(u[k], carry, 0)
		}
	}

	// Step 2: v[0..4] = u[0..3] + u[4..6] * (2^256 - n)
	var v [5]uint64
	copy(v[:4], u[:4])
	for i := 0; i < 3; i++ {
		ui := u[i+4]
		hi, lo := bits.Mul64(ui, scNC0)
		lo, c1 := bits.Add64(lo, v[i], 0)
		v[i] = lo
		carry := hi + c1

		hi, lo = bits.Mul64(ui, scNC1)
		lo, c1 = bits.Add64(lo, v[i+1], 0)
		lo, c2 := bits.Add64(lo, carry, 0)
		v[i+1] = lo
		carry = hi + c1 + c2

		// scNC2 == 1
		lo, c1 = bits.Add64(v[i+2], ui, 0)
		lo, c2 = bits.Add64(lo, carry, 0)
		v[i+2] = lo
		carry = c1 + c2

		for k := i + 3; k < 5; k++ {
			v[k], carry = bits.Add64(v[k], carry, 0)
		}
	}

	// Step 3: w + cf*2^256 = v[0..3] + v[4] * (2^256 - n) < 2*n; branchless final reduction.
	v4 := v[4]
	hi0, p0 := bits.Mul64(v4, scNC0)
	hi1, lo1 := bits.Mul64(v4, scNC1)
	p1, c1 := bits.Add64(lo1, hi0, 0)
	p2, c2 := bits.Add64(v4, hi1+c1, 0)
	p3 := c2

	w0, cf := bits.Add64(v[0], p0, 0)
	w1, cf := bits.Add64(v[1], p1, cf)
	w2, cf := bits.Add64(v[2], p2, cf)
	w3, cf := bits.Add64(v[3], p3, cf)

	s0, bw := bits.Sub64(w0, scN.d0, 0)
	s1, bw := bits.Sub64(w1, scN.d1, bw)
	s2, bw := bits.Sub64(w2, scN.d2, bw)
	s3, bw := bits.Sub64(w3, scN.d3, bw)

	m := -(cf | (bw ^ 1))
	return sc{
		w0 ^ (m & (w0 ^ s0)),
		w1 ^ (m & (w1 ^ s1)),
		w2 ^ (m & (w2 ^ s2)),
		w3 ^ (m & (w3 ^ s3)),
	}
}

func scMul(a, b sc) sc {
	return scReduce512(scMul512(a, b))
}

func scSqr(a sc) sc {
	return scReduce512(scSqr512(a))
}

func scSqrN(a sc, n int) sc {
	for i := 0; i < n; i++ {
		a = scSqr(a)
	}
	return a
}

// scInv computes a^(n-2) mod n in constant time in a using an addition chain
// for the top 128 bits (2^128 - 2) and a 4-bit fixed window over the public
// bottom 128 bits of n - 2 (255 squarings + 55 multiplications).
func scInv(a sc) sc {
	var p [16]sc
	p[0] = sc{1, 0, 0, 0}
	p[1] = a
	for i := 2; i < 16; i++ {
		p[i] = scMul(p[i-1], a)
	}

	x3 := p[7]
	x6 := scMul(scSqrN(x3, 3), x3)
	x7 := scMul(scSqr(x6), a)
	x14 := scMul(scSqrN(x7, 7), x7)
	x28 := scMul(scSqrN(x14, 14), x14)
	x56 := scMul(scSqrN(x28, 28), x28)
	x63 := scMul(scSqrN(x56, 7), x7)
	x126 := scMul(scSqrN(x63, 63), x63)
	x127 := scMul(scSqr(x126), a)
	t := scSqr(x127)

	// Bottom 128 bits of n - 2 (public fixed nibbles, zero secret-dependent branches).
	for _, word := range [2]uint64{scNm2.d1, scNm2.d0} {
		for shift := 60; shift >= 0; shift -= 4 {
			t = scSqrN(t, 4)
			if nib := (word >> uint(shift)) & 0xf; nib != 0 {
				t = scMul(t, p[nib])
			}
		}
	}
	return t
}

// scInvPublic computes a^-1 mod n for PUBLIC non-zero scalars (RecoverPubkey)
// using Stein's binary extended GCD (zero multiplications, zero allocations).
// NEVER call on secret scalars; use constant-time scInv instead.
func scInvPublic(a sc) sc {
	if a.isZero() {
		return sc{}
	}
	u := a
	v := scN
	x1 := sc{1, 0, 0, 0}
	x2 := sc{}

	for (u.d0 != 1 || (u.d1|u.d2|u.d3) != 0) && (v.d0 != 1 || (v.d1|v.d2|v.d3) != 0) {
		for u.d0&1 == 0 {
			u.d0 = (u.d0 >> 1) | (u.d1 << 63)
			u.d1 = (u.d1 >> 1) | (u.d2 << 63)
			u.d2 = (u.d2 >> 1) | (u.d3 << 63)
			u.d3 >>= 1
			if x1.d0&1 == 0 {
				x1.d0 = (x1.d0 >> 1) | (x1.d1 << 63)
				x1.d1 = (x1.d1 >> 1) | (x1.d2 << 63)
				x1.d2 = (x1.d2 >> 1) | (x1.d3 << 63)
				x1.d3 >>= 1
			} else {
				var c uint64
				x1.d0, c = bits.Add64(x1.d0, scN.d0, 0)
				x1.d1, c = bits.Add64(x1.d1, scN.d1, c)
				x1.d2, c = bits.Add64(x1.d2, scN.d2, c)
				x1.d3, c = bits.Add64(x1.d3, scN.d3, c)
				x1.d0 = (x1.d0 >> 1) | (x1.d1 << 63)
				x1.d1 = (x1.d1 >> 1) | (x1.d2 << 63)
				x1.d2 = (x1.d2 >> 1) | (x1.d3 << 63)
				x1.d3 = (x1.d3 >> 1) | (c << 63)
			}
		}
		for v.d0&1 == 0 {
			v.d0 = (v.d0 >> 1) | (v.d1 << 63)
			v.d1 = (v.d1 >> 1) | (v.d2 << 63)
			v.d2 = (v.d2 >> 1) | (v.d3 << 63)
			v.d3 >>= 1
			if x2.d0&1 == 0 {
				x2.d0 = (x2.d0 >> 1) | (x2.d1 << 63)
				x2.d1 = (x2.d1 >> 1) | (x2.d2 << 63)
				x2.d2 = (x2.d2 >> 1) | (x2.d3 << 63)
				x2.d3 >>= 1
			} else {
				var c uint64
				x2.d0, c = bits.Add64(x2.d0, scN.d0, 0)
				x2.d1, c = bits.Add64(x2.d1, scN.d1, c)
				x2.d2, c = bits.Add64(x2.d2, scN.d2, c)
				x2.d3, c = bits.Add64(x2.d3, scN.d3, c)
				x2.d0 = (x2.d0 >> 1) | (x2.d1 << 63)
				x2.d1 = (x2.d1 >> 1) | (x2.d2 << 63)
				x2.d2 = (x2.d2 >> 1) | (x2.d3 << 63)
				x2.d3 = (x2.d3 >> 1) | (c << 63)
			}
		}
		d0, bw := bits.Sub64(u.d0, v.d0, 0)
		d1, bw := bits.Sub64(u.d1, v.d1, bw)
		d2, bw := bits.Sub64(u.d2, v.d2, bw)
		d3, bw := bits.Sub64(u.d3, v.d3, bw)
		if bw == 0 {
			u = sc{d0, d1, d2, d3}
			x1 = scSub(x1, x2)
		} else {
			v.d0, bw = bits.Sub64(v.d0, u.d0, 0)
			v.d1, bw = bits.Sub64(v.d1, u.d1, bw)
			v.d2, bw = bits.Sub64(v.d2, u.d2, bw)
			v.d3, _ = bits.Sub64(v.d3, u.d3, bw)
			x2 = scSub(x2, x1)
		}
	}
	if u.d0 == 1 && (u.d1|u.d2|u.d3) == 0 {
		return x1
	}
	return x2
}

// --- In-place pointer-receiver Jacobian operations (zero 96-byte struct copies) ---

func (p *jacPt) toAffine() (fe, fe, bool) {
	if p.isInf() {
		return fe{}, fe{}, false
	}
	zInv := feInv(p.z)
	zInv2 := feSqr(zInv)
	zInv3 := feMul(zInv2, zInv)
	return feMul(p.x, zInv2), feMul(p.y, zInv3), true
}

// toAffinePublic converts a PUBLIC Jacobian point to affine using variable-time feInvPublic.
func (p *jacPt) toAffinePublic() (fe, fe, bool) {
	if p.isInf() {
		return fe{}, fe{}, false
	}
	zInv := feInvPublic(p.z)
	zInv2 := feSqr(zInv)
	zInv3 := feMul(zInv2, zInv)
	return feMul(p.x, zInv2), feMul(p.y, zInv3), true
}

// double doubles p in place in Jacobian coordinates (3M + 4S for a=0, branchless).
// Preserves infinity (z == 0 => z3 = 2*y*z = 0).
func (p *jacPt) double() {
	yy := feSqr(p.y)
	s := feMulPow2(feMul(p.x, yy), 2) // 4 * X * Y^2

	xx := feSqr(p.x)
	m := feAdd(feMulPow2(xx, 1), xx) // 3 * X^2

	x3 := feSub(feSqr(m), feMulPow2(s, 1))
	yyyy8 := feMulPow2(feSqr(yy), 3) // 8 * Y^4
	y3 := feSub(feMul(m, feSub(s, x3)), yyyy8)
	z3 := feMulPow2(feMul(p.y, p.z), 1)

	p.x = x3
	p.y = y3
	p.z = z3
}

// jacAddMixedCT computes *out = *p1 + *p2 in constant time without secret-dependent branches.
func jacAddMixedCT(out, p1 *jacPt, p2 *affPt) {
	z1z1 := feSqr(p1.z)
	u2 := feMul(p2.x, z1z1)
	s2 := feMul(p2.y, feMul(p1.z, z1z1))

	h := feSub(u2, p1.x)
	r := feSub(s2, p1.y)

	hh := feSqr(h)
	hhh := feMul(h, hh)
	u1hh := feMul(p1.x, hh)

	x3 := feSub(feSub(feSqr(r), hhh), feAdd(u1hh, u1hh))
	y3 := feSub(feMul(r, feSub(u1hh, x3)), feMul(p1.y, hhh))
	z3 := feMul(h, p1.z)

	out.x = x3
	out.y = y3
	out.z = z3

	z1Zero := ctIsZeroFE(p1.z)
	hZero := ctIsZeroFE(h)
	rZero := ctIsZeroFE(r)

	dbl := jacPt{x: p2.x, y: p2.y, z: feOne}
	dbl.double()
	jacPtCMov(out, &dbl, (z1Zero^1)&hZero&rZero)

	aff := jacPt{x: p2.x, y: p2.y, z: feOne}
	jacPtCMov(out, &aff, z1Zero)
}

// addAffine adds affine (x2, y2) into p in place (variable-time, public ops only).
func (p *jacPt) addAffine(x2, y2 fe) {
	if p.isInf() {
		p.x = x2
		p.y = y2
		p.z = feOne
		return
	}
	z1z1 := feSqr(p.z)
	u2 := feMul(x2, z1z1)
	s2 := feMul(y2, feMul(p.z, z1z1))

	h := feSub(u2, p.x)
	r := feSub(s2, p.y)
	if h.isZero() {
		if r.isZero() {
			p.double()
			return
		}
		*p = jacPt{}
		return
	}

	hh := feSqr(h)
	hhh := feMul(h, hh)
	u1hh := feMul(p.x, hh)

	x3 := feSub(feSub(feSqr(r), hhh), feAdd(u1hh, u1hh))
	y3 := feSub(feMul(r, feSub(u1hh, x3)), feMul(p.y, hhh))
	z3 := feMul(h, p.z)

	p.x = x3
	p.y = y3
	p.z = z3
}

// addJac adds q into p in place (variable-time, table construction only).
func (p *jacPt) addJac(q *jacPt) {
	if p.isInf() {
		*p = *q
		return
	}
	if q.isInf() {
		return
	}
	z1z1 := feSqr(p.z)
	z2z2 := feSqr(q.z)
	u1 := feMul(p.x, z2z2)
	u2 := feMul(q.x, z1z1)
	s1 := feMul(p.y, feMul(q.z, z2z2))
	s2 := feMul(q.y, feMul(p.z, z1z1))

	h := feSub(u2, u1)
	r := feSub(s2, s1)
	if h.isZero() {
		if r.isZero() {
			p.double()
			return
		}
		*p = jacPt{}
		return
	}

	hh := feSqr(h)
	hhh := feMul(h, hh)
	u1hh := feMul(u1, hh)

	p.x = feSub(feSub(feSqr(r), hhh), feAdd(u1hh, u1hh))
	p.y = feSub(feMul(r, feSub(u1hh, p.x)), feMul(s1, hhh))
	p.z = feMul(h, feMul(p.z, q.z))
}

// --- Recoding, GLV decomposition & precomputed generator tables ---

// boothRecode4 recodes a 256-bit unsigned integer k into 64 signed radix-16 digits
// in [-8, +7] plus a final carry in {0, 1} such that sum(digits[i]*16^i) + carry*2^256 == k.
// Completely branchless and constant-time.
func boothRecode4(k sc) (digits [64]int8, carry uint64) {
	limbs := [4]uint64{k.d0, k.d1, k.d2, k.d3}
	for i := 0; i < 64; i++ {
		nib := (limbs[i>>4] >> uint((i&15)*4)) & 0xf
		v := nib + carry
		carry = (v + 8) >> 4
		digits[i] = int8(int64(v) - int64(carry<<4))
	}
	return digits, carry
}

// boothRecode4_128 recodes a 128-bit unsigned integer into 32 signed radix-16 digits
// in [-8, +7] plus a final carry in {0, 1} without branching (constant-time).
func boothRecode4_128(k [2]uint64) (digits [32]int8, carry uint64) {
	for i := 0; i < 32; i++ {
		nib := (k[i>>4] >> uint((i&15)*4)) & 0xf
		v := nib + carry
		carry = (v + 8) >> 4
		digits[i] = int8(int64(v) - int64(carry<<4))
	}
	return digits, carry
}

// glvSplitCT decomposes canonical scalar k < n into signed 128-bit scalars
// (k1, neg1), (k2, neg2) such that (±k1) + (±k2)*lambda ≡ k (mod n) and k1, k2 < 2^128,
// in constant time (no secret-dependent branches).
func glvSplitCT(k sc) (k1 [2]uint64, neg1 uint64, k2 [2]uint64, neg2 uint64) {
	p1 := scMul512(k, scG1)
	c1Lo, c := bits.Add64(p1[6], p1[5]>>63, 0)
	c1Hi := p1[7] + c

	p2 := scMul512(k, scG2)
	c2Lo, c := bits.Add64(p2[6], p2[5]>>63, 0)
	c2Hi := p2[7] + c

	c1Sc := sc{c1Lo, c1Hi, 0, 0}
	c2Sc := sc{c2Lo, c2Hi, 0, 0}
	k2Sc := scSub(scMul(c1Sc, scB1Abs), scMul(c2Sc, scB2))
	k1Sc := scSub(k, scMul(k2Sc, scLambda))

	neg1 = ctIsZeroU64(k1Sc.d2|k1Sc.d3) ^ 1
	nk1 := scNeg(k1Sc)
	m1 := -neg1
	k1 = [2]uint64{
		k1Sc.d0 ^ (m1 & (k1Sc.d0 ^ nk1.d0)),
		k1Sc.d1 ^ (m1 & (k1Sc.d1 ^ nk1.d1)),
	}

	neg2 = ctIsZeroU64(k2Sc.d2|k2Sc.d3) ^ 1
	nk2 := scNeg(k2Sc)
	m2 := -neg2
	k2 = [2]uint64{
		k2Sc.d0 ^ (m2 & (k2Sc.d0 ^ nk2.d0)),
		k2Sc.d1 ^ (m2 & (k2Sc.d1 ^ nk2.d1)),
	}
	return k1, neg1, k2, neg2
}

// wnaf128 computes the width-w signed non-adjacent form of a 128-bit unsigned integer,
// returning the length up to the highest non-zero digit (0..129). Variable-time (public scalars only).
func wnaf128(k [2]uint64, w uint, out *[129]int16) int {
	half := uint64(1) << (w - 1)
	mask := (uint64(1) << w) - 1
	lo, hi := k[0], k[1]
	var carry uint64
	i := 0
	highest := 0
	for lo != 0 || hi != 0 || carry != 0 {
		if lo&1 == 1 {
			d := lo & mask
			if d >= half {
				out[i] = int16(d) - int16(uint64(1)<<w)
				add := (uint64(1) << w) - d
				var c uint64
				lo, c = bits.Add64(lo, add, 0)
				hi, c = bits.Add64(hi, 0, c)
				carry += c
			} else {
				out[i] = int16(d)
				lo -= d
			}
			highest = i + 1
		} else {
			out[i] = 0
		}
		lo = (lo >> 1) | (hi << 63)
		hi = (hi >> 1) | (carry << 63)
		carry >>= 1
		i++
	}
	return highest
}

var (
	fastTablesOnce sync.Once
	fastGTable     [64][8]affPt
	fastG256       affPt
	fastWnafG      [256]affPt // [1, 3, ..., 511]G for wG = 10
	fastWnafPhiG   [256]affPt // phi([1, 3, ..., 511]G)
)

func initFastTables() {
	const (
		fixedCount = 64 * 8 // 512
		g256Idx    = fixedCount
		wnafBase   = g256Idx + 1 // 513
		wnafCount  = 256
		totalPts   = wnafBase + wnafCount
	)

	var pts [totalPts]jacPt
	var zs [totalPts]fe
	var invs [totalPts]fe

	gJac := jacPt{x: feGx, y: feGy, z: feOne}
	base := gJac
	for i := 0; i < 64; i++ {
		p := base
		pts[i*8] = p
		for j := 1; j < 8; j++ {
			p.addJac(&base)
			pts[i*8+j] = p
		}
		base = pts[i*8+7]
		base.double()
	}
	pts[g256Idx] = base

	g2 := gJac
	g2.double()
	pts[wnafBase] = gJac
	for j := 1; j < wnafCount; j++ {
		p := pts[wnafBase+j-1]
		p.addJac(&g2)
		pts[wnafBase+j] = p
	}

	for i := 0; i < totalPts; i++ {
		zs[i] = pts[i].z
	}
	feBatchInv(zs[:], invs[:])

	toAff := func(idx int) affPt {
		zi := invs[idx]
		zi2 := feSqr(zi)
		zi3 := feMul(zi2, zi)
		return affPt{
			x: feMul(pts[idx].x, zi2),
			y: feMul(pts[idx].y, zi3),
		}
	}

	for i := 0; i < 64; i++ {
		for j := 0; j < 8; j++ {
			fastGTable[i][j] = toAff(i*8 + j)
		}
	}
	fastG256 = toAff(g256Idx)
	for j := 0; j < wnafCount; j++ {
		p := toAff(wnafBase + j)
		fastWnafG[j] = p
		fastWnafPhiG[j] = affPt{x: feMul(p.x, feBeta), y: p.y}
	}
}

// fastScalarBaseMultCT computes [k]G in constant time using the 64x8 precomputed
// radix-16 signed Booth table (0 doublings, 65 constant-time mixed additions).
func fastScalarBaseMultCT(k sc) jacPt {
	fastTablesOnce.Do(initFastTables)

	digits, carry := boothRecode4(k)
	var res, cand jacPt
	for i := 0; i < 64; i++ {
		d := int64(digits[i])
		signMask := d >> 63
		neg := uint64(signMask) & 1
		absDigit := uint64((d ^ signMask) - signMask)

		var pt affPt
		row := &fastGTable[i]
		affPtCMov(&pt, &row[0], ctEqU64(absDigit, 1))
		affPtCMov(&pt, &row[1], ctEqU64(absDigit, 2))
		affPtCMov(&pt, &row[2], ctEqU64(absDigit, 3))
		affPtCMov(&pt, &row[3], ctEqU64(absDigit, 4))
		affPtCMov(&pt, &row[4], ctEqU64(absDigit, 5))
		affPtCMov(&pt, &row[5], ctEqU64(absDigit, 6))
		affPtCMov(&pt, &row[6], ctEqU64(absDigit, 7))
		affPtCMov(&pt, &row[7], ctEqU64(absDigit, 8))

		feCMov(&pt.y, feNeg(pt.y), neg)
		jacAddMixedCT(&cand, &res, &pt)
		jacPtCMov(&res, &cand, ctIsZeroU64(absDigit)^1)
	}

	jacAddMixedCT(&cand, &res, &fastG256)
	jacPtCMov(&res, &cand, carry)
	return res
}

// fastScalarMultAffineCT computes [k](px, py) in constant time using branchless GLV
// decomposition + 2D signed 4-bit Booth recoding over batch-inverted affine tables
// [1..8]P and [1..8]phi(P) (128 doublings + 64 CT mixed additions).
func fastScalarMultAffineCT(k sc, px, py fe) jacPt {
	k = scReduce256(k)
	k1, neg1, k2, neg2 := glvSplitCT(k)

	var pTable, phiTable [8]affPt
	pTable[0] = affPt{x: px, y: py}

	var jPts [7]jacPt // [2]P..[8]P
	pJac := jacPt{x: px, y: py, z: feOne}
	jPts[0] = pJac
	jPts[0].double()
	for j := 1; j < 7; j++ {
		jacAddMixedCT(&jPts[j], &jPts[j-1], &pTable[0])
	}

	var zs, invs [7]fe
	for j := 0; j < 7; j++ {
		zs[j] = jPts[j].z
	}
	feBatchInv(zs[:], invs[:])
	for j := 0; j < 7; j++ {
		zi := invs[j]
		zi2 := feSqr(zi)
		zi3 := feMul(zi2, zi)
		pTable[j+1] = affPt{
			x: feMul(jPts[j].x, zi2),
			y: feMul(jPts[j].y, zi3),
		}
	}

	// Build phiTable[j] = (beta * pTable[j].x, ±pTable[j].y) and apply neg1/neg2 in CT.
	for j := 0; j < 8; j++ {
		phiY := pTable[j].y
		feCMov(&phiY, feNeg(phiY), neg2)
		phiTable[j] = affPt{
			x: feMul(pTable[j].x, feBeta),
			y: phiY,
		}
		feCMov(&pTable[j].y, feNeg(pTable[j].y), neg1)
	}

	digits1, carry1 := boothRecode4_128(k1)
	digits2, carry2 := boothRecode4_128(k2)

	var res, cand jacPt
	p1Jac := jacPt{x: pTable[0].x, y: pTable[0].y, z: feOne}
	jacPtCMov(&res, &p1Jac, carry1)
	jacAddMixedCT(&cand, &res, &phiTable[0])
	jacPtCMov(&res, &cand, carry2)

	for i := 31; i >= 0; i-- {
		res.double()
		res.double()
		res.double()
		res.double()

		d1 := int64(digits1[i])
		s1 := d1 >> 63
		n1 := uint64(s1) & 1
		a1 := uint64((d1 ^ s1) - s1)
		var pt1 affPt
		affPtCMov(&pt1, &pTable[0], ctEqU64(a1, 1))
		affPtCMov(&pt1, &pTable[1], ctEqU64(a1, 2))
		affPtCMov(&pt1, &pTable[2], ctEqU64(a1, 3))
		affPtCMov(&pt1, &pTable[3], ctEqU64(a1, 4))
		affPtCMov(&pt1, &pTable[4], ctEqU64(a1, 5))
		affPtCMov(&pt1, &pTable[5], ctEqU64(a1, 6))
		affPtCMov(&pt1, &pTable[6], ctEqU64(a1, 7))
		affPtCMov(&pt1, &pTable[7], ctEqU64(a1, 8))
		feCMov(&pt1.y, feNeg(pt1.y), n1)
		jacAddMixedCT(&cand, &res, &pt1)
		jacPtCMov(&res, &cand, ctIsZeroU64(a1)^1)

		d2 := int64(digits2[i])
		s2 := d2 >> 63
		n2 := uint64(s2) & 1
		a2 := uint64((d2 ^ s2) - s2)
		var pt2 affPt
		affPtCMov(&pt2, &phiTable[0], ctEqU64(a2, 1))
		affPtCMov(&pt2, &phiTable[1], ctEqU64(a2, 2))
		affPtCMov(&pt2, &phiTable[2], ctEqU64(a2, 3))
		affPtCMov(&pt2, &phiTable[3], ctEqU64(a2, 4))
		affPtCMov(&pt2, &phiTable[4], ctEqU64(a2, 5))
		affPtCMov(&pt2, &phiTable[5], ctEqU64(a2, 6))
		affPtCMov(&pt2, &phiTable[6], ctEqU64(a2, 7))
		affPtCMov(&pt2, &phiTable[7], ctEqU64(a2, 8))
		feCMov(&pt2.y, feNeg(pt2.y), n2)
		jacAddMixedCT(&cand, &res, &pt2)
		jacPtCMov(&res, &cand, ctIsZeroU64(a2)^1)
	}
	return res
}

// buildOddMultiplesAffinePublic computes true affine [1,3,5,7,9,11,13,15]P and
// phi([1..15]P) for a PUBLIC point P using Co-Z frame chaining + a single fast
// feInvPublic, so the Shamir main loop adds both G and P in true Z=1 affine.
func buildOddMultiplesAffinePublic(px, py fe, preP, prePhiP *[8]affPt) {
	p2 := jacPt{x: px, y: py, z: feOne}
	p2.double()
	zGlobal := p2.z

	z2_2 := feSqr(zGlobal)
	z2_3 := feMul(z2_2, zGlobal)
	p1x := feMul(px, z2_2)
	p1y := feMul(py, z2_3)

	var xs, ys [8]fe
	var zs [7]fe
	xs[0] = p1x
	ys[0] = p1y

	dx, dy := p2.x, p2.y
	curX, curY := p1x, p1y
	for j := 1; j < 8; j++ {
		h := feSub(dx, curX)
		r := feSub(dy, curY)
		hh := feSqr(h)
		hhh := feMul(h, hh)
		u1hh := feMul(curX, hh)
		x3 := feSub(feSub(feSqr(r), hhh), feMulPow2(u1hh, 1))
		y3 := feSub(feMul(r, feSub(u1hh, x3)), feMul(curY, hhh))

		zs[j-1] = h
		zGlobal = feMul(zGlobal, h)
		xs[j] = x3
		ys[j] = y3
		curX = x3
		curY = y3

		if j < 7 {
			dx = feMul(dx, hh)
			dy = feMul(dy, hhh)
		}
	}

	zAcc := feInvPublic(zGlobal)
	z2 := feSqr(zAcc)
	z3 := feMul(z2, zAcc)
	x7 := feMul(xs[7], z2)
	y7 := feMul(ys[7], z3)
	preP[7] = affPt{x: x7, y: y7}
	prePhiP[7] = affPt{x: feMul(x7, feBeta), y: y7}
	for j := 6; j >= 0; j-- {
		zAcc = feMul(zAcc, zs[j])
		z2 = feSqr(zAcc)
		z3 = feMul(z2, zAcc)
		x := feMul(xs[j], z2)
		y := feMul(ys[j], z3)
		preP[j] = affPt{x: x, y: y}
		prePhiP[j] = affPt{x: feMul(x, feBeta), y: y}
	}
}

// fastMulAddPublic computes [u1]G + [u2]P for PUBLIC scalars u1, u2 (RecoverPubkey, VerifyBIP340)
// using GLV endomorphism + 4-way wNAF Shamir's trick (wG=10, wP=5, max 129 doublings).
func fastMulAddPublic(u1, u2 sc, px, py fe) jacPt {
	fastTablesOnce.Do(initFastTables)

	u1 = scReduce256(u1)
	u2 = scReduce256(u2)

	k1, n1, k2, n2 := glvSplitCT(u1)
	k3, n3, k4, n4 := glvSplitCT(u2)
	neg1, neg2, neg3, neg4 := n1 == 1, n2 == 1, n3 == 1, n4 == 1

	var naf1, naf2, naf3, naf4 [129]int16
	l1 := wnaf128(k1, 10, &naf1)
	l2 := wnaf128(k2, 10, &naf2)
	l3 := wnaf128(k3, 5, &naf3)
	l4 := wnaf128(k4, 5, &naf4)

	maxLen := l1
	if l2 > maxLen {
		maxLen = l2
	}
	if l3 > maxLen {
		maxLen = l3
	}
	if l4 > maxLen {
		maxLen = l4
	}
	if maxLen == 0 {
		return jacPt{}
	}

	var preP, prePhiP [8]affPt
	if l3 > 0 || l4 > 0 {
		buildOddMultiplesAffinePublic(px, py, &preP, &prePhiP)
	}

	var r jacPt
	for i := maxLen - 1; i >= 0; i-- {
		if !r.isInf() {
			r.double()
		}
		if d := naf1[i]; d != 0 {
			var pt affPt
			flip := neg1
			if d > 0 {
				pt = fastWnafG[d>>1]
			} else {
				pt = fastWnafG[(-d)>>1]
				flip = !flip
			}
			if flip {
				r.addAffine(pt.x, feNeg(pt.y))
			} else {
				r.addAffine(pt.x, pt.y)
			}
		}
		if d := naf2[i]; d != 0 {
			var pt affPt
			flip := neg2
			if d > 0 {
				pt = fastWnafPhiG[d>>1]
			} else {
				pt = fastWnafPhiG[(-d)>>1]
				flip = !flip
			}
			if flip {
				r.addAffine(pt.x, feNeg(pt.y))
			} else {
				r.addAffine(pt.x, pt.y)
			}
		}
		if d := naf3[i]; d != 0 {
			var pt affPt
			flip := neg3
			if d > 0 {
				pt = preP[d>>1]
			} else {
				pt = preP[(-d)>>1]
				flip = !flip
			}
			if flip {
				r.addAffine(pt.x, feNeg(pt.y))
			} else {
				r.addAffine(pt.x, pt.y)
			}
		}
		if d := naf4[i]; d != 0 {
			var pt affPt
			flip := neg4
			if d > 0 {
				pt = prePhiP[d>>1]
			} else {
				pt = prePhiP[(-d)>>1]
				flip = !flip
			}
			if flip {
				r.addAffine(pt.x, feNeg(pt.y))
			} else {
				r.addAffine(pt.x, pt.y)
			}
		}
	}
	return r
}
