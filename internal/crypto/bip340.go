package crypto

import (
	"crypto/sha256"
	"errors"
)

var (
	ErrInvalidBIP340Pubkey = errors.New("crypto: invalid BIP-340 x-only public key")
	ErrInvalidBIP340Aux    = errors.New("crypto: invalid BIP-340 auxiliary randomness length")
	ErrBIP340SignFailure   = errors.New("crypto: BIP-340 signing produced degenerate nonce")
)

var (
	bip340TagAux       = sha256.Sum256([]byte("BIP0340/aux"))
	bip340TagNonce     = sha256.Sum256([]byte("BIP0340/nonce"))
	bip340TagChallenge = sha256.Sum256([]byte("BIP0340/challenge"))
)

func bip340TaggedHash(tagHash [32]byte, parts ...[]byte) [32]byte {
	h := sha256.New()
	_, _ = h.Write(tagHash[:])
	_, _ = h.Write(tagHash[:])
	for _, p := range parts {
		_, _ = h.Write(p)
	}
	var out [32]byte
	h.Sum(out[:0])
	return out
}

func liftXPoint(pk32 []byte) (fe, fe, error) {
	if len(pk32) != 32 {
		return fe{}, fe{}, ErrInvalidBIP340Pubkey
	}
	x, ok := feFromBE32(pk32)
	if !ok {
		return fe{}, fe{}, ErrInvalidBIP340Pubkey
	}
	// Note: x == 0 yields 0^3 + 7 = 7 (non-residue mod p), rejected by secpLiftXParity.
	y, ok := secpLiftXParity(x, false)
	if !ok {
		return fe{}, fe{}, ErrInvalidBIP340Pubkey
	}
	return x, y, nil
}

// LiftX lifts a 32-byte BIP-340 x-only public key to the secp256k1 point (X, Y) with even Y.
func LiftX(pk32 []byte) (xBytes, yBytes [32]byte, err error) {
	x, y, err := liftXPoint(pk32)
	if err != nil {
		return xBytes, yBytes, err
	}
	return x.toBE32(), y.toBE32(), nil
}

// BIP340Pubkey returns the 32-byte x-only BIP-340 public key for a 32-byte secret scalar.
func BIP340Pubkey(priv32 []byte) ([32]byte, error) {
	var out [32]byte
	if len(priv32) != 32 {
		return out, ErrInvalidSecp256k1Scalar
	}
	d, ok := scFromBE32Strict(priv32)
	if !ok {
		return out, ErrInvalidSecp256k1Scalar
	}
	pt := fastScalarBaseMultCT(d)
	px, _, ok := pt.toAffine()
	if !ok {
		return out, ErrInvalidSecp256k1Scalar
	}
	return px.toBE32(), nil
}

// VerifyBIP340 verifies a 64-byte BIP-340 Schnorr signature against a 32-byte x-only
// public key and raw 32-byte message msg32 using legacy go-zenon / btcec/v2
// verification rules (rejecting challenge hashes >= secp256k1.N).
// Consensus rule: msg32 is hashed directly into BIP0340/challenge with NO extra SHA-256 pre-hash.
func VerifyBIP340(pk32, msg32, sig64 []byte) bool {
	if len(pk32) != 32 || len(msg32) != 32 || len(sig64) != 64 {
		return false
	}
	chalHash := bip340TaggedHash(bip340TagChallenge, sig64[0:32], pk32, msg32)
	return VerifyBIP340WithChallenge(pk32, sig64, chalHash, false)
}

// VerifyBIP340Strict verifies a 64-byte BIP-340 Schnorr signature reducing the
// 256-bit challenge hash modulo secp256k1.N per BIP-340 Step 5 (#163, enforced
// post-DynamicPlasmaSpork).
func VerifyBIP340Strict(pk32, msg32, sig64 []byte) bool {
	if len(pk32) != 32 || len(msg32) != 32 || len(sig64) != 64 {
		return false
	}
	chalHash := bip340TaggedHash(bip340TagChallenge, sig64[0:32], pk32, msg32)
	return VerifyBIP340WithChallenge(pk32, sig64, chalHash, true)
}

// VerifyBIP340WithChallenge verifies a 64-byte BIP-340 signature against an
// explicit 32-byte BIP0340/challenge hash, either rejecting challenge >= N
// (!strictModN, pre-spork btcec/v2 compatibility) or reducing modulo N
// (strictModN, BIP-340 Step 5).
func VerifyBIP340WithChallenge(pk32, sig64 []byte, chalHash [32]byte, strictModN bool) bool {
	if len(pk32) != 32 || len(sig64) != 64 {
		return false
	}
	px, py, err := liftXPoint(pk32)
	if err != nil {
		return false
	}

	r, okR := feFromBE32(sig64[0:32])
	if !okR {
		return false
	}
	s, okS := scFromBE32(sig64[32:64])
	if !okS {
		return false
	}

	var e sc
	if !strictModN {
		var okE bool
		e, okE = scFromBE32(chalHash[:])
		if !okE {
			return false
		}
	} else {
		e = scReduce256(scFromBE32Raw(chalHash[:]))
	}

	R := fastMulAddPublic(s, scNeg(e), px, py)
	if R.isInf() {
		return false
	}
	// Fast Jacobian X check (R.x == r * R.z^2) rejects invalid signatures without a field inversion.
	z2 := feSqr(R.z)
	if feMul(r, z2) != R.x {
		return false
	}
	zInv := feInvPublic(R.z)
	zInv3 := feMul(feSqr(zInv), zInv)
	ry := feMul(R.y, zInv3)
	return !ry.isOdd()
}

// SignBIP340 computes a BIP-340 Schnorr signature over a raw 32-byte message msg32
// using secret key priv32 and 32-byte auxiliary randomness auxRand32.
func SignBIP340(priv32, msg32, auxRand32 []byte) ([64]byte, error) {
	var sig [64]byte
	if len(priv32) != 32 {
		return sig, ErrInvalidSecp256k1Scalar
	}
	if len(msg32) != 32 {
		return sig, ErrInvalidSecp256k1Digest
	}
	if len(auxRand32) != 32 {
		return sig, ErrInvalidBIP340Aux
	}

	dPrime, ok := scFromBE32Strict(priv32)
	if !ok {
		return sig, ErrInvalidSecp256k1Scalar
	}
	ptP := fastScalarBaseMultCT(dPrime)
	px, py, ok := ptP.toAffine()
	if !ok {
		return sig, ErrInvalidSecp256k1Scalar
	}
	d := dPrime
	scCMov(&d, scNeg(dPrime), py.d0&1)

	dBytes := d.toBE32()
	defer clear(dBytes[:])
	pxBytes := px.toBE32()

	auxHash := bip340TaggedHash(bip340TagAux, auxRand32)
	var t [32]byte
	defer clear(t[:])
	for i := 0; i < 32; i++ {
		t[i] = dBytes[i] ^ auxHash[i]
	}

	nonceHash := bip340TaggedHash(bip340TagNonce, t[:], pxBytes[:], msg32)
	defer clear(nonceHash[:])
	kPrime := scReduce256(scFromBE32Raw(nonceHash[:]))
	if kPrime.isZero() {
		return sig, ErrBIP340SignFailure
	}

	ptR := fastScalarBaseMultCT(kPrime)
	rx, ry, ok := ptR.toAffine()
	if !ok {
		return sig, ErrBIP340SignFailure
	}
	k := kPrime
	scCMov(&k, scNeg(kPrime), ry.d0&1)

	rxBytes := rx.toBE32()
	chalHash := bip340TaggedHash(bip340TagChallenge, rxBytes[:], pxBytes[:], msg32)
	e, okE := scFromBE32(chalHash[:])
	if !okE {
		return sig, ErrBIP340SignFailure
	}

	s := scAdd(k, scMul(e, d))
	sBytes := s.toBE32()

	copy(sig[0:32], rxBytes[:])
	copy(sig[32:64], sBytes[:])

	if !VerifyBIP340(pxBytes[:], msg32, sig[:]) {
		return [64]byte{}, ErrBIP340SignFailure
	}
	return sig, nil
}
