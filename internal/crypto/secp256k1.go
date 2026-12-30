package crypto

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"math/bits"
)

var (
	ErrInvalidSecp256k1Pubkey    = errors.New("crypto: invalid secp256k1 public key")
	ErrInvalidSecp256k1Scalar    = errors.New("crypto: invalid secp256k1 scalar")
	ErrInvalidSecp256k1Signature = errors.New("crypto: invalid secp256k1 signature")
	ErrInvalidSecp256k1Digest    = errors.New("crypto: invalid secp256k1 32-byte digest")
)

func secpLiftXParity(x fe, odd bool) (fe, bool) {
	if x.isZero() {
		return fe{}, false
	}
	x2 := feSqr(x)
	rhs := feAdd(feMul(x2, x), feSeven)
	y, ok := feSqrt(rhs)
	if !ok {
		return fe{}, false
	}
	if y.isOdd() != odd {
		y = feNeg(y)
	}
	return y, true
}

func secpIsOnCurve(x, y fe) bool {
	if x.isZero() || y.isZero() {
		return false
	}
	lhs := feSqr(y)
	rhs := feAdd(feMul(feSqr(x), x), feSeven)
	return lhs == rhs
}

// --- Public secp256k1 API ---

// DecompressPubkeyCoords decompresses a 33-byte SEC1 compressed secp256k1 public key
// into canonical 32-byte big-endian (X, Y) coordinates.
func DecompressPubkeyCoords(pub33 []byte) (xBytes, yBytes [32]byte, err error) {
	if len(pub33) != 33 || (pub33[0] != 0x02 && pub33[0] != 0x03) {
		return xBytes, yBytes, ErrInvalidSecp256k1Pubkey
	}
	x, ok := feFromBE32(pub33[1:33])
	if !ok || x.isZero() {
		return xBytes, yBytes, ErrInvalidSecp256k1Pubkey
	}
	y, ok := secpLiftXParity(x, pub33[0]&1 == 1)
	if !ok {
		return xBytes, yBytes, ErrInvalidSecp256k1Pubkey
	}
	return x.toBE32(), y.toBE32(), nil
}

// DecompressPubkey decompresses a 33-byte compressed secp256k1 public key into a
// 65-byte padded uncompressed key (0x04 || BE_32(X) || BE_32(Y)).
func DecompressPubkey(pub33 []byte) ([65]byte, error) {
	var out [65]byte
	x, y, err := DecompressPubkeyCoords(pub33)
	if err != nil {
		return out, err
	}
	out[0] = 0x04
	copy(out[1:33], x[:])
	copy(out[33:65], y[:])
	return out, nil
}

// DecompressPubkeyLegacyMinimal decompresses a 33-byte compressed secp256k1 public key
// into the pre-DynamicPlasma PR #347 minimal big-endian format (0x04 || MinimalBE(X) || MinimalBE(Y)).
func DecompressPubkeyLegacyMinimal(pub33 []byte) ([]byte, error) {
	x, y, err := DecompressPubkeyCoords(pub33)
	if err != nil {
		return nil, err
	}
	xm := trimLeadingZeros32(x[:])
	ym := trimLeadingZeros32(y[:])
	out := make([]byte, 1+len(xm)+len(ym))
	out[0] = 0x04
	copy(out[1:], xm)
	copy(out[1+len(xm):], ym)
	return out, nil
}

func trimLeadingZeros32(b []byte) []byte {
	i := 0
	for i < len(b) && b[i] == 0 {
		i++
	}
	return b[i:]
}

// ValidateNodeID64 validates a 64-byte secp256k1 NodeID (BE_32(X) || BE_32(Y))
// ensuring 0 < X < p, 0 < Y < p, and Y^2 ≡ X^3 + 7 (mod p).
func ValidateNodeID64(pub64 []byte) error {
	if len(pub64) != 64 {
		return ErrInvalidSecp256k1Pubkey
	}
	x, okX := feFromBE32(pub64[0:32])
	y, okY := feFromBE32(pub64[32:64])
	if !okX || !okY || !secpIsOnCurve(x, y) {
		return ErrInvalidSecp256k1Pubkey
	}
	return nil
}

// ValidateUncompressed65 validates a 65-byte uncompressed secp256k1 public key (0x04 || X || Y).
func ValidateUncompressed65(pub65 []byte) error {
	if len(pub65) != 65 || pub65[0] != 0x04 {
		return ErrInvalidSecp256k1Pubkey
	}
	return ValidateNodeID64(pub65[1:65])
}

// CompressPubkeyCoords validates (X, Y) on secp256k1 and returns the 33-byte compressed key.
func CompressPubkeyCoords(xBytes, yBytes [32]byte) ([33]byte, error) {
	var out [33]byte
	x, okX := feFromBE32(xBytes[:])
	y, okY := feFromBE32(yBytes[:])
	if !okX || !okY || !secpIsOnCurve(x, y) {
		return out, ErrInvalidSecp256k1Pubkey
	}
	out[0] = 0x02 + byte(y.d0&1)
	copy(out[1:33], xBytes[:])
	return out, nil
}

// CompressPubkey validates a 65-byte uncompressed secp256k1 public key and returns its 33-byte compressed form.
func CompressPubkey(pub65 []byte) ([33]byte, error) {
	var out [33]byte
	if err := ValidateUncompressed65(pub65); err != nil {
		return out, err
	}
	out[0] = 0x02 + (pub65[64] & 1)
	copy(out[1:33], pub65[1:33])
	return out, nil
}

// ScalarBaseMult computes [k]G as a 65-byte uncompressed secp256k1 public key, rejecting k == 0 or k >= n.
func ScalarBaseMult(k [32]byte) ([65]byte, error) {
	var out [65]byte
	s, ok := scFromBE32Strict(k[:])
	if !ok {
		return out, ErrInvalidSecp256k1Scalar
	}
	pt := fastScalarBaseMultCT(s)
	x, y, ok := pt.toAffine()
	if !ok {
		return out, ErrInvalidSecp256k1Scalar
	}
	xb := x.toBE32()
	yb := y.toBE32()
	out[0] = 0x04
	copy(out[1:33], xb[:])
	copy(out[33:65], yb[:])
	return out, nil
}

// ScalarBaseMultCompressed computes [k]G as a 33-byte compressed secp256k1 public key, rejecting k == 0 or k >= n.
func ScalarBaseMultCompressed(k [32]byte) ([33]byte, error) {
	var out [33]byte
	pub65, err := ScalarBaseMult(k)
	if err != nil {
		return out, err
	}
	out[0] = 0x02 + (pub65[64] & 1)
	copy(out[1:33], pub65[1:33])
	return out, nil
}

// ECDHX computes the 32-byte big-endian X coordinate of [priv]pub65 for RLPx ECIES key agreement.
func ECDHX(priv [32]byte, pub65 []byte) ([32]byte, error) {
	var out [32]byte
	s, ok := scFromBE32Strict(priv[:])
	if !ok {
		return out, ErrInvalidSecp256k1Scalar
	}
	if err := ValidateUncompressed65(pub65); err != nil {
		return out, err
	}
	px, _ := feFromBE32(pub65[1:33])
	py, _ := feFromBE32(pub65[33:65])

	pt := fastScalarMultAffineCT(s, px, py)
	sx, _, ok := pt.toAffine()
	if !ok {
		return out, ErrInvalidSecp256k1Pubkey
	}
	return sx.toBE32(), nil
}

// RecoverPubkey recovers the 65-byte uncompressed secp256k1 public key from a 32-byte digest
// and a 65-byte recoverable signature (R[32] || S[32] || V[1]).
// Consensus rule: accepts BOTH low-S and high-S (1 <= s < n) and v in {0, 1, 2, 3}.
func RecoverPubkey(msg32, sig65 []byte) ([65]byte, error) {
	var out [65]byte
	if len(msg32) != 32 {
		return out, ErrInvalidSecp256k1Digest
	}
	if len(sig65) != 65 {
		return out, ErrInvalidSecp256k1Signature
	}

	r, okR := scFromBE32Strict(sig65[0:32])
	s, okS := scFromBE32Strict(sig65[32:64])
	v := sig65[64]
	if !okR || !okS || v > 3 {
		return out, ErrInvalidSecp256k1Signature
	}

	// x = r + (v >> 1) * n
	x0, x1, x2, x3 := r.d0, r.d1, r.d2, r.d3
	if v >= 2 {
		var carry uint64
		x0, carry = bits.Add64(x0, scN.d0, 0)
		x1, carry = bits.Add64(x1, scN.d1, carry)
		x2, carry = bits.Add64(x2, scN.d2, carry)
		x3, carry = bits.Add64(x3, scN.d3, carry)
		if carry != 0 {
			return out, ErrInvalidSecp256k1Signature
		}
	}
	rx, okX := feFromLimbs(x0, x1, x2, x3)
	if !okX {
		return out, ErrInvalidSecp256k1Signature
	}
	ry, ok := secpLiftXParity(rx, v&1 == 1)
	if !ok {
		return out, ErrInvalidSecp256k1Signature
	}

	e := scReduce256(scFromBE32Raw(msg32))
	rInv := scInvPublic(r)
	u1 := scMul(scNeg(e), rInv)
	u2 := scMul(s, rInv)

	qPt := fastMulAddPublic(u1, u2, rx, ry)
	qx, qy, ok := qPt.toAffinePublic()
	if !ok {
		return out, ErrInvalidSecp256k1Signature
	}

	xb := qx.toBE32()
	yb := qy.toBE32()
	out[0] = 0x04
	copy(out[1:33], xb[:])
	copy(out[33:65], yb[:])
	return out, nil
}

// SignRecoverable produces a deterministic RFC 6979 (HMAC-SHA256) low-S recoverable ECDSA
// signature (R[32] || S[32] || V[1] with v in {0..3}) over a 32-byte digest.
func SignRecoverable(msg32, priv32 []byte) ([65]byte, error) {
	var sig [65]byte
	if len(msg32) != 32 {
		return sig, ErrInvalidSecp256k1Digest
	}
	if len(priv32) != 32 {
		return sig, ErrInvalidSecp256k1Scalar
	}
	d, ok := scFromBE32Strict(priv32)
	if !ok {
		return sig, ErrInvalidSecp256k1Scalar
	}

	z := scReduce256(scFromBE32Raw(msg32))
	bxH1 := z.toBE32()

	var v [32]byte
	for i := range v {
		v[i] = 0x01
	}
	var kKey [32]byte
	defer clear(kKey[:])
	defer clear(v[:])
	defer clear(bxH1[:])

	mac := func(key []byte, parts ...[]byte) [32]byte {
		h := hmac.New(sha256.New, key)
		for _, p := range parts {
			_, _ = h.Write(p)
		}
		var out [32]byte
		h.Sum(out[:0])
		return out
	}

	kKey = mac(kKey[:], v[:], []byte{0x00}, priv32, bxH1[:])
	v = mac(kKey[:], v[:])
	kKey = mac(kKey[:], v[:], []byte{0x01}, priv32, bxH1[:])
	v = mac(kKey[:], v[:])

	for {
		v = mac(kKey[:], v[:])
		k, okK := scFromBE32Strict(v[:])
		if okK {
			pt := fastScalarBaseMultCT(k)
			rx, ry, okPt := pt.toAffine()
			if okPt {
				s0, bw := bits.Sub64(rx.d0, scN.d0, 0)
				s1, bw := bits.Sub64(rx.d1, scN.d1, bw)
				s2, bw := bits.Sub64(rx.d2, scN.d2, bw)
				s3, bw := bits.Sub64(rx.d3, scN.d3, bw)
				overflow := bw ^ 1
				r := sc(rx)
				scCMov(&r, sc{s0, s1, s2, s3}, overflow)
				recID := byte(ry.d0&1) | byte(overflow<<1)

				if !r.isZero() {
					kInv := scInv(k)
					s := scMul(kInv, scAdd(z, scMul(r, d)))
					if !s.isZero() {
						high := scIsOverHalfN(s)
						scCMov(&s, scNeg(s), high)
						recID ^= byte(high)

						rb := r.toBE32()
						sb := s.toBE32()
						copy(sig[0:32], rb[:])
						copy(sig[32:64], sb[:])
						sig[64] = recID
						return sig, nil
					}
				}
			}
		}
		kKey = mac(kKey[:], v[:], []byte{0x00})
		v = mac(kKey[:], v[:])
	}
}
