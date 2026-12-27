// Package cryptodiff cross-checks internal/crypto's pure-Go stdlib-only
// secp256k1 and BIP-340 implementations against github.com/decred/dcrd/dcrec/secp256k1/v4
// in CI without introducing any third-party dependency into internal/crypto.
package cryptodiff

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math/big"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
)

var (
	secpPBytes = mustHex32("fffffffffffffffffffffffffffffffffffffffffffffffffffffffefffffc2f")
	secpNBytes = mustHex32("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141")
	secpNBig   = new(big.Int).SetBytes(secpNBytes[:])
	secpPBig   = new(big.Int).SetBytes(secpPBytes[:])

	diffBIP340TagAux       = sha256.Sum256([]byte("BIP0340/aux"))
	diffBIP340TagNonce     = sha256.Sum256([]byte("BIP0340/nonce"))
	diffBIP340TagChallenge = sha256.Sum256([]byte("BIP0340/challenge"))
)

func mustHex32(s string) [32]byte {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		panic("invalid 32-byte hex constant: " + s)
	}
	var out [32]byte
	copy(out[:], b)
	return out
}

func detScalar(tag string, idx int) [32]byte {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(idx))
	for nonce := uint64(0); ; nonce++ {
		var nb [8]byte
		binary.BigEndian.PutUint64(nb[:], nonce)
		h := crypto.SHA3256([]byte(tag), buf[:], nb[:])
		var sc secp256k1.ModNScalar
		if ov := sc.SetBytes(&h); ov == 0 && !sc.IsZero() {
			return h
		}
	}
}

func privFromStrictBytes(b [32]byte) (*secp256k1.PrivateKey, bool) {
	var sc secp256k1.ModNScalar
	if ov := sc.SetBytes(&b); ov != 0 || sc.IsZero() {
		return nil, false
	}
	return secp256k1.NewPrivateKey(&sc), true
}

func TestDiffScalarBaseMultAndPointEncoding(t *testing.T) {
	t.Parallel()

	nMinus1 := secpNBytes
	nMinus1[31] -= 1
	nMinus2 := secpNBytes
	nMinus2[31] -= 2
	halfN := new(big.Int).Rsh(secpNBig, 1)
	var halfNBytes, halfNPlus1Bytes [32]byte
	halfN.FillBytes(halfNBytes[:])
	new(big.Int).Add(halfN, big.NewInt(1)).FillBytes(halfNPlus1Bytes[:])

	scalars := [][32]byte{
		mustHex32("0000000000000000000000000000000000000000000000000000000000000001"),
		mustHex32("0000000000000000000000000000000000000000000000000000000000000002"),
		mustHex32("0000000000000000000000000000000000000000000000000000000000000003"),
		mustHex32("0000000000000000000000000000000000000000000000000000000000000007"),
		mustHex32("0000000000000000000000000000000000000000000000000000000000000008"),
		mustHex32("00000000000000000000000000000000ffffffffffffffffffffffffffffffff"),
		mustHex32("0000000000000000000000000000000100000000000000000000000000000000"),
		mustHex32("0000000000000000000000000000000100000000000000000000000000000001"),
		mustHex32("5363ad4cc05c30e0a5261c028812645a122e22ea20816678df02967c1b23bd72"), // GLV lambda
		mustHex32("ac9c52b33fa3cf1f5ad9e3fd77ed9ba4a880b9fc8ec739c2e0cfc810b51283ce"), // lambda^2
		halfNBytes,
		halfNPlus1Bytes,
		nMinus2,
		nMinus1,
	}
	for i := 0; i < 512; i++ {
		scalars = append(scalars, detScalar("diff-base-mult", i))
	}

	for i, k := range scalars {
		dPriv, ok := privFromStrictBytes(k)
		if !ok {
			t.Fatalf("scalar[%d] unexpectedly invalid", i)
		}
		dPub := dPriv.PubKey()
		wantUncomp := dPub.SerializeUncompressed()
		wantComp := dPub.SerializeCompressed()

		gotUncomp, err := crypto.ScalarBaseMult(k)
		if err != nil {
			t.Fatalf("scalar[%d] ScalarBaseMult: %v", i, err)
		}
		if !bytes.Equal(gotUncomp[:], wantUncomp) {
			t.Fatalf("scalar[%d] ScalarBaseMult mismatch:\ngot  %x\nwant %x", i, gotUncomp, wantUncomp)
		}

		gotComp, err := crypto.ScalarBaseMultCompressed(k)
		if err != nil {
			t.Fatalf("scalar[%d] ScalarBaseMultCompressed: %v", i, err)
		}
		if !bytes.Equal(gotComp[:], wantComp) {
			t.Fatalf("scalar[%d] ScalarBaseMultCompressed mismatch:\ngot  %x\nwant %x", i, gotComp, wantComp)
		}

		gotDecomp, err := crypto.DecompressPubkey(wantComp)
		if err != nil || !bytes.Equal(gotDecomp[:], wantUncomp) {
			t.Fatalf("scalar[%d] DecompressPubkey mismatch: err=%v", i, err)
		}

		gotX, gotY, err := crypto.DecompressPubkeyCoords(wantComp)
		if err != nil || !bytes.Equal(gotX[:], wantUncomp[1:33]) || !bytes.Equal(gotY[:], wantUncomp[33:65]) {
			t.Fatalf("scalar[%d] DecompressPubkeyCoords mismatch: err=%v", i, err)
		}

		gotCompCoords, err := crypto.CompressPubkeyCoords(gotX, gotY)
		if err != nil || !bytes.Equal(gotCompCoords[:], wantComp) {
			t.Fatalf("scalar[%d] CompressPubkeyCoords mismatch: err=%v", i, err)
		}

		gotMinimal, err := crypto.DecompressPubkeyLegacyMinimal(wantComp)
		if err != nil {
			t.Fatalf("scalar[%d] DecompressPubkeyLegacyMinimal: %v", i, err)
		}
		wantXMin := new(big.Int).SetBytes(wantUncomp[1:33]).Bytes()
		wantYMin := new(big.Int).SetBytes(wantUncomp[33:65]).Bytes()
		wantMinimal := make([]byte, 0, 1+len(wantXMin)+len(wantYMin))
		wantMinimal = append(wantMinimal, 0x04)
		wantMinimal = append(wantMinimal, wantXMin...)
		wantMinimal = append(wantMinimal, wantYMin...)
		if !bytes.Equal(gotMinimal, wantMinimal) {
			t.Fatalf("scalar[%d] DecompressPubkeyLegacyMinimal mismatch:\ngot  %x\nwant %x", i, gotMinimal, wantMinimal)
		}

		gotComp2, err := crypto.CompressPubkey(wantUncomp)
		if err != nil || !bytes.Equal(gotComp2[:], wantComp) {
			t.Fatalf("scalar[%d] CompressPubkey mismatch: err=%v", i, err)
		}

		if err := crypto.ValidateUncompressed65(wantUncomp); err != nil {
			t.Fatalf("scalar[%d] ValidateUncompressed65 rejected valid point: %v", i, err)
		}
		if err := crypto.ValidateNodeID64(wantUncomp[1:65]); err != nil {
			t.Fatalf("scalar[%d] ValidateNodeID64 rejected valid point: %v", i, err)
		}

		// Tampered Y must be rejected by both implementations.
		badUncomp := append([]byte(nil), wantUncomp...)
		badUncomp[64] ^= 0x01
		if _, dErr := secp256k1.ParsePubKey(badUncomp); dErr == nil {
			t.Fatalf("scalar[%d] dcrec unexpectedly accepted tampered Y", i)
		}
		if err := crypto.ValidateUncompressed65(badUncomp); err == nil {
			t.Fatalf("scalar[%d] internal/crypto accepted tampered Y", i)
		}
	}

	// Reject invalid scalars (0, n, n+1, 2^256-1).
	nPlus1 := secpNBytes
	nPlus1[31] += 1
	invalidScalars := [][32]byte{
		{},
		secpNBytes,
		nPlus1,
		mustHex32("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"),
	}
	for i, k := range invalidScalars {
		if _, ok := privFromStrictBytes(k); ok {
			t.Fatalf("invalidScalar[%d] accepted by dcrec strict check", i)
		}
		if _, err := crypto.ScalarBaseMult(k); err != crypto.ErrInvalidSecp256k1Scalar {
			t.Fatalf("invalidScalar[%d] ScalarBaseMult err = %v", i, err)
		}
		if _, err := crypto.ScalarBaseMultCompressed(k); err != crypto.ErrInvalidSecp256k1Scalar {
			t.Fatalf("invalidScalar[%d] ScalarBaseMultCompressed err = %v", i, err)
		}
	}

	// Differential invalid compressed/uncompressed public key checks.
	dPubG := secp256k1.PrivKeyFromBytes(scalars[0][:]).PubKey()
	gUncomp := dPubG.SerializeUncompressed()
	hybridEven := append([]byte{0x06}, gUncomp[1:]...)
	if _, err := secp256k1.ParsePubKey(hybridEven); err != nil {
		t.Fatalf("expected dcrec ParsePubKey to accept hybrid 0x06: %v", err)
	}
	// Zenon strictly rejects ANSI X9.62 hybrid prefixes 0x06/0x07.
	if err := crypto.ValidateUncompressed65(hybridEven); err != crypto.ErrInvalidSecp256k1Pubkey {
		t.Fatalf("Zenon must reject hybrid 0x06 pubkey, got err = %v", err)
	}

	// All 256 compressed prefix bytes on valid curve X (Gx): ONLY 0x02 and 0x03 may succeed.
	for pfx := 0; pfx <= 0xff; pfx++ {
		var comp [33]byte
		comp[0] = byte(pfx)
		copy(comp[1:], gUncomp[1:33])
		wantOK := pfx == 0x02 || pfx == 0x03
		_, dErr := secp256k1.ParsePubKey(comp[:])
		_, gErr := crypto.DecompressPubkey(comp[:])
		_, _, cErr := crypto.DecompressPubkeyCoords(comp[:])
		_, mErr := crypto.DecompressPubkeyLegacyMinimal(comp[:])
		if (dErr == nil) != wantOK || (gErr == nil) != wantOK || (cErr == nil) != wantOK || (mErr == nil) != wantOK {
			t.Fatalf("prefix 0x%02x validity mismatch: wantOK=%v dcrec=%v decomp=%v coords=%v minimal=%v",
				pfx, wantOK, dErr, gErr, cErr, mErr)
		}
	}

	// CompressPubkeyCoords & ValidateNodeID64 must reject off-curve, zero, and >= p coordinates
	// (including x = p + 1 and y = p + 1 for valid curve points (1, y1) and (x1, 1), which catch
	// any mutant that reduces coordinates mod p instead of rejecting >= p).
	var gx, gy, gyBad [32]byte
	copy(gx[:], gUncomp[1:33])
	copy(gy[:], gUncomp[33:65])
	gyBad = gy
	gyBad[31] ^= 0x01
	var zero32 [32]byte
	pPlus1 := secpPBytes
	pPlus1[31] += 1
	xOne := mustHex32("0000000000000000000000000000000000000000000000000000000000000001")
	yForXOne := mustHex32("4218f20ae6c646b363db68605822fb14264ca8d2587fdd6fbc750d587e76a7ee")
	xForYOne := mustHex32("1fe1e5ef3fceb5c135ab7741333ce5a6e80d68167653f6b2b24bcbcfaaaff507")
	// Sanity-check that both base points (1, yForXOne) and (xForYOne, 1) are valid on secp256k1.
	if _, err := crypto.CompressPubkeyCoords(xOne, yForXOne); err != nil {
		t.Fatalf("CompressPubkeyCoords(1, yForXOne) failed: %v", err)
	}
	if _, err := crypto.CompressPubkeyCoords(xForYOne, xOne); err != nil {
		t.Fatalf("CompressPubkeyCoords(xForYOne, 1) failed: %v", err)
	}
	for _, tc := range []struct {
		name string
		x, y [32]byte
	}{
		{"off-curve y^1", gx, gyBad},
		{"x=0", zero32, gy},
		{"y=0", gx, zero32},
		{"x=p", secpPBytes, gy},
		{"y=p", gx, secpPBytes},
		{"x=p+1 (mod p valid)", pPlus1, yForXOne},
		{"y=p+1 (mod p valid)", xForYOne, pPlus1},
	} {
		if _, err := crypto.CompressPubkeyCoords(tc.x, tc.y); err != crypto.ErrInvalidSecp256k1Pubkey {
			t.Fatalf("CompressPubkeyCoords(%s) err = %v, want ErrInvalidSecp256k1Pubkey", tc.name, err)
		}
		var raw64 [64]byte
		copy(raw64[0:32], tc.x[:])
		copy(raw64[32:64], tc.y[:])
		if err := crypto.ValidateNodeID64(raw64[:]); err != crypto.ErrInvalidSecp256k1Pubkey {
			t.Fatalf("ValidateNodeID64(%s) err = %v, want ErrInvalidSecp256k1Pubkey", tc.name, err)
		}
	}

	// Exhaustive small-x decompression differential check (x = 0..255 + p-2..p+2).
	testXs := make([][32]byte, 0, 265)
	for x := uint64(0); x < 256; x++ {
		var xb [32]byte
		binary.BigEndian.PutUint64(xb[24:32], x)
		testXs = append(testXs, xb)
	}
	for delta := int64(-2); delta <= 2; delta++ {
		v := new(big.Int).Add(secpPBig, big.NewInt(delta))
		var xb [32]byte
		v.FillBytes(xb[:])
		testXs = append(testXs, xb)
	}
	for _, xb := range testXs {
		for _, prefix := range []byte{0x02, 0x03} {
			var comp [33]byte
			comp[0] = prefix
			copy(comp[1:], xb[:])
			dPub, dErr := secp256k1.ParsePubKey(comp[:])
			got, gErr := crypto.DecompressPubkey(comp[:])
			if (dErr == nil) != (gErr == nil) {
				t.Fatalf("DecompressPubkey(%x) validity mismatch: dcrec=%v internal=%v", comp, dErr, gErr)
			}
			if dErr == nil && !bytes.Equal(got[:], dPub.SerializeUncompressed()) {
				t.Fatalf("DecompressPubkey(%x) output mismatch", comp)
			}
		}
		// LiftX parity on the same small and near-p x values (even-Y lift).
		refX, refY, okRef := refBIP340LiftX(xb[:])
		gotX, gotY, errLift := crypto.LiftX(xb[:])
		if okRef != (errLift == nil) {
			t.Fatalf("LiftX(%x) validity mismatch: dcrec=%v internal=%v", xb, okRef, errLift)
		}
		if okRef && (gotX != *refX.Bytes() || gotY != *refY.Bytes()) {
			t.Fatalf("LiftX(%x) coordinate mismatch", xb)
		}
	}
}

func TestDiffECDHX(t *testing.T) {
	t.Parallel()

	nMinus1 := secpNBytes
	nMinus1[31] -= 1
	edgeKeys := [][32]byte{
		mustHex32("0000000000000000000000000000000000000000000000000000000000000001"),
		mustHex32("5363ad4cc05c30e0a5261c028812645a122e22ea20816678df02967c1b23bd72"), // lambda
		mustHex32("00000000000000000000000000000000ffffffffffffffffffffffffffffffff"), // 2^128 - 1
		mustHex32("0000000000000000000000000000000100000000000000000000000000000000"), // 2^128
		nMinus1,
	}

	for i := 0; i < 256; i++ {
		var privA, privB [32]byte
		if i < len(edgeKeys) {
			privA = edgeKeys[i]
			privB = edgeKeys[(i+1)%len(edgeKeys)]
		} else {
			privA = detScalar("diff-ecdh-a", i)
			privB = detScalar("diff-ecdh-b", i)
		}

		dPrivA, _ := privFromStrictBytes(privA)
		dPrivB, _ := privFromStrictBytes(privB)
		pubB := dPrivB.PubKey().SerializeUncompressed()
		pubA := dPrivA.PubKey().SerializeUncompressed()

		want := secp256k1.GenerateSharedSecret(dPrivA, dPrivB.PubKey())
		gotAB, err := crypto.ECDHX(privA, pubB)
		if err != nil {
			t.Fatalf("pair[%d] ECDHX(A, B): %v", i, err)
		}
		if !bytes.Equal(gotAB[:], want) {
			t.Fatalf("pair[%d] ECDHX mismatch:\ngot  %x\nwant %x", i, gotAB, want)
		}
		gotBA, err := crypto.ECDHX(privB, pubA)
		if err != nil || gotBA != gotAB {
			t.Fatalf("pair[%d] ECDHX commutativity failure: err=%v", i, err)
		}
	}

	// Reject invalid private scalars and malformed/off-curve peer public keys.
	validPub := secp256k1.PrivKeyFromBytes(edgeKeys[0][:]).PubKey().SerializeUncompressed()
	for _, badPriv := range [][32]byte{
		{},
		secpNBytes,
		mustHex32("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"),
	} {
		if _, err := crypto.ECDHX(badPriv, validPub); err != crypto.ErrInvalidSecp256k1Scalar {
			t.Fatalf("ECDHX accepted invalid scalar %x: err=%v", badPriv, err)
		}
	}
	offCurvePub := append([]byte(nil), validPub...)
	offCurvePub[64] ^= 0x01
	hybridPub := append([]byte{0x06}, validPub[1:]...)
	for _, badPub := range [][]byte{
		nil,
		validPub[:64],
		offCurvePub,
		hybridPub,
	} {
		if _, err := crypto.ECDHX(edgeKeys[0], badPub); err != crypto.ErrInvalidSecp256k1Pubkey {
			t.Fatalf("ECDHX accepted invalid pubkey (len=%d): err=%v", len(badPub), err)
		}
	}
}

func TestDiffSignRecoverableAndRecoverPubkey(t *testing.T) {
	t.Parallel()

	nMinus1 := secpNBytes
	nMinus1[31] -= 1
	edgeMsgs := [][32]byte{
		{}, // all zero
		secpNBytes,
		mustHex32("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364142"), // n + 1
		mustHex32("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"), // 2^256 - 1
	}

	for i := 0; i < 256; i++ {
		var priv, msg [32]byte
		switch i {
		case 0:
			priv = mustHex32("0000000000000000000000000000000000000000000000000000000000000001")
			msg = edgeMsgs[0]
		case 1:
			priv = nMinus1
			msg = edgeMsgs[1]
		case 2, 3:
			priv = detScalar("diff-ecdsa-priv", i)
			msg = edgeMsgs[i]
		default:
			priv = detScalar("diff-ecdsa-priv", i)
			msg = crypto.SHA3256([]byte("diff-ecdsa-msg"), []byte{byte(i >> 8), byte(i)})
		}

		dPriv, _ := privFromStrictBytes(priv)
		wantPub := dPriv.PubKey().SerializeUncompressed()

		// 1. Byte-for-byte RFC 6979 low-S signing parity against dcrec/ecdsa.SignCompact.
		// Note: RFC 6979 §2.3.4 bits2octets reduces h1 mod N before HMAC-DRBG, whereas
		// dcrec's NonceRFC6979 feeds raw hash bytes directly (matching libsecp256k1).
		// Comparing against msgModN exercises identical ECDSA signing across both < N and >= N digests.
		var msgScalar secp256k1.ModNScalar
		overflowMsg := msgScalar.SetBytes(&msg)
		var msgModN [32]byte
		msgScalar.PutBytes(&msgModN)

		dCompact := ecdsa.SignCompact(dPriv, msgModN[:], false) // [27+v || R || S]
		var wantZenonSig [65]byte
		copy(wantZenonSig[0:32], dCompact[1:33])
		copy(wantZenonSig[32:64], dCompact[33:65])
		wantZenonSig[64] = dCompact[0] - 27

		gotSig, err := crypto.SignRecoverable(msg[:], priv[:])
		if err != nil {
			t.Fatalf("case[%d] SignRecoverable: %v", i, err)
		}
		if gotSig != wantZenonSig {
			t.Fatalf("case[%d] SignRecoverable diverged from RFC6979:\ngot  %x\nwant %x", i, gotSig, wantZenonSig)
		}
		if overflowMsg == 0 {
			rawCompact := ecdsa.SignCompact(dPriv, msg[:], false)
			if !bytes.Equal(rawCompact, dCompact) {
				t.Fatalf("case[%d] unexpected dcrec mismatch on msg < N", i)
			}
		}

		// 2. Low-S RecoverPubkey parity against dcrec/ecdsa.RecoverCompact.
		dRecPub, _, err := ecdsa.RecoverCompact(dCompact, msg[:])
		if err != nil {
			t.Fatalf("case[%d] dcrec RecoverCompact(low-S): %v", i, err)
		}
		gotRecPub, err := crypto.RecoverPubkey(msg[:], gotSig[:])
		if err != nil {
			t.Fatalf("case[%d] internal RecoverPubkey(low-S): %v", i, err)
		}
		if !bytes.Equal(gotRecPub[:], wantPub) || !bytes.Equal(gotRecPub[:], dRecPub.SerializeUncompressed()) {
			t.Fatalf("case[%d] RecoverPubkey(low-S) mismatch", i)
		}

		// 3. Consensus high-S twin (r, n - s, v ^ 1) parity against dcrec/ecdsa.RecoverCompact.
		var sScalar secp256k1.ModNScalar
		sScalar.SetByteSlice(gotSig[32:64])
		sScalar.Negate()
		var sHighBytes [32]byte
		sScalar.PutBytes(&sHighBytes)

		highSig := gotSig
		copy(highSig[32:64], sHighBytes[:])
		highSig[64] ^= 1

		highCompact := make([]byte, 65)
		highCompact[0] = 27 + highSig[64]
		copy(highCompact[1:33], highSig[0:32])
		copy(highCompact[33:65], highSig[32:64])

		dHighPub, _, err := ecdsa.RecoverCompact(highCompact, msg[:])
		if err != nil {
			t.Fatalf("case[%d] dcrec RecoverCompact(high-S): %v", i, err)
		}
		gotHighPub, err := crypto.RecoverPubkey(msg[:], highSig[:])
		if err != nil {
			t.Fatalf("case[%d] internal RecoverPubkey(high-S): %v", i, err)
		}
		if !bytes.Equal(gotHighPub[:], wantPub) || !bytes.Equal(gotHighPub[:], dHighPub.SerializeUncompressed()) {
			t.Fatalf("case[%d] RecoverPubkey(high-S) mismatch", i)
		}
	}

	// 4. Consensus recid v in {2, 3} (R.x = r + n < p) parity against dcrec/ecdsa.RecoverCompact.
	msg := crypto.SHA3256([]byte("diff-v23-msg"))
	testedV23 := 0
	var firstValidV23R, firstValidV23S [32]byte
	for rVal := uint64(1); rVal < 50 && testedV23 < 10; rVal++ {
		var rBytes, sBytes [32]byte
		binary.BigEndian.PutUint64(rBytes[24:32], rVal)
		binary.BigEndian.PutUint64(sBytes[24:32], 0x9e3779b97f4a7c15+rVal)
		for _, v := range []byte{2, 3} {
			var zSig [65]byte
			copy(zSig[0:32], rBytes[:])
			copy(zSig[32:64], sBytes[:])
			zSig[64] = v

			dCompact := make([]byte, 65)
			dCompact[0] = 27 + v
			copy(dCompact[1:33], rBytes[:])
			copy(dCompact[33:65], sBytes[:])

			dPub, _, dErr := ecdsa.RecoverCompact(dCompact, msg[:])
			gPub, gErr := crypto.RecoverPubkey(msg[:], zSig[:])
			if (dErr == nil) != (gErr == nil) {
				t.Fatalf("v=%d r=%d validity mismatch: dcrec=%v internal=%v", v, rVal, dErr, gErr)
			}
			if dErr == nil {
				if !bytes.Equal(gPub[:], dPub.SerializeUncompressed()) {
					t.Fatalf("v=%d r=%d recovered pubkey mismatch", v, rVal)
				}
				if testedV23 == 0 {
					firstValidV23R = rBytes
					firstValidV23S = sBytes
				}
				testedV23++
			}
		}
	}
	if testedV23 < 10 {
		t.Fatalf("expected >= 10 v in {2,3} differential hits, got %d", testedV23)
	}

	// 4b. Out-of-range recovery IDs (v >= 4) using a small r where r + n < p IS a valid curve X,
	// so removing the v > 3 guard would otherwise recover a valid point via v >= 2.
	for _, badV := range []byte{4, 5, 6, 7, 27, 28, 255} {
		var badVSig [65]byte
		copy(badVSig[0:32], firstValidV23R[:])
		copy(badVSig[32:64], firstValidV23S[:])
		badVSig[64] = badV
		if _, err := crypto.RecoverPubkey(msg[:], badVSig[:]); err != crypto.ErrInvalidSecp256k1Signature {
			t.Fatalf("RecoverPubkey(small-r, v=%d) err = %v, want ErrInvalidSecp256k1Signature", badV, err)
		}
	}

	// 4c. Exact uint256 carry overflow in r + n for v in {2, 3}:
	// Pick a valid small curve X (x >= 1) and set r = 2^256 + x - n (1 <= r < n), so
	// (r + n) wraps mod 2^256 to the valid on-curve x with carry == 1. Removing the carry check
	// would lift x and forge a recovered public key.
	two256 := new(big.Int).Lsh(big.NewInt(1), 256)
	var wrapOverflowR [32]byte
	foundWrapX := false
	for xVal := uint64(1); xVal < 100; xVal++ {
		var xb [32]byte
		binary.BigEndian.PutUint64(xb[24:32], xVal)
		if _, _, ok := refBIP340LiftX(xb[:]); !ok {
			continue
		}
		rBig := new(big.Int).Sub(new(big.Int).Add(two256, big.NewInt(int64(xVal))), secpNBig)
		if rBig.Sign() <= 0 || rBig.Cmp(secpNBig) >= 0 {
			continue
		}
		rBig.FillBytes(wrapOverflowR[:])
		foundWrapX = true
		break
	}
	if !foundWrapX {
		t.Fatal("failed to construct r = 2^256 + x - n carry-overflow vector")
	}
	for _, v := range []byte{2, 3} {
		var zSig [65]byte
		copy(zSig[0:32], wrapOverflowR[:])
		copy(zSig[32:64], firstValidV23S[:])
		zSig[64] = v

		dCompact := make([]byte, 65)
		dCompact[0] = 27 + v
		copy(dCompact[1:33], wrapOverflowR[:])
		copy(dCompact[33:65], firstValidV23S[:])

		if _, _, dErr := ecdsa.RecoverCompact(dCompact, msg[:]); dErr == nil {
			t.Fatalf("dcrec unexpectedly accepted r+n carry-overflow vector (v=%d)", v)
		}
		if _, gErr := crypto.RecoverPubkey(msg[:], zSig[:]); gErr != crypto.ErrInvalidSecp256k1Signature {
			t.Fatalf("RecoverPubkey(r+n carry-overflow, v=%d) err = %v, want ErrInvalidSecp256k1Signature", v, gErr)
		}
	}

	// 5. Differential rejection of malformed signatures (r=0, s=0, r=n, s=n, v=2 overflow, Q==O).
	var gxBytes [32]byte
	kOne := mustHex32("0000000000000000000000000000000000000000000000000000000000000001")
	dPubG := secp256k1.PrivKeyFromBytes(kOne[:]).PubKey()
	copy(gxBytes[:], dPubG.SerializeUncompressed()[1:33])

	badCases := []struct {
		name string
		msg  [32]byte
		r    [32]byte
		s    [32]byte
		v    byte
	}{
		{"r=0", msg, [32]byte{}, mustHex32("0000000000000000000000000000000000000000000000000000000000000001"), 0},
		{"s=0", msg, mustHex32("0000000000000000000000000000000000000000000000000000000000000001"), [32]byte{}, 0},
		{"r=n", msg, secpNBytes, mustHex32("0000000000000000000000000000000000000000000000000000000000000001"), 0},
		{"s=n", msg, mustHex32("0000000000000000000000000000000000000000000000000000000000000001"), secpNBytes, 0},
		{"v=2 overflow", msg, mustHex32("7fffffffffffffffffffffffffffffff5d576e7357a4501ddfe92f46681b20a0"), mustHex32("0000000000000000000000000000000000000000000000000000000000000001"), 2},
		{"Q==O", mustHex32("0000000000000000000000000000000000000000000000000000000000000001"), gxBytes, mustHex32("0000000000000000000000000000000000000000000000000000000000000001"), 0},
	}
	for _, bc := range badCases {
		var zSig [65]byte
		copy(zSig[0:32], bc.r[:])
		copy(zSig[32:64], bc.s[:])
		zSig[64] = bc.v

		dCompact := make([]byte, 65)
		dCompact[0] = 27 + bc.v
		copy(dCompact[1:33], bc.r[:])
		copy(dCompact[33:65], bc.s[:])

		if _, _, dErr := ecdsa.RecoverCompact(dCompact, bc.msg[:]); dErr == nil {
			t.Fatalf("bad case %q unexpectedly accepted by dcrec", bc.name)
		}
		if _, gErr := crypto.RecoverPubkey(bc.msg[:], zSig[:]); gErr == nil {
			t.Fatalf("bad case %q unexpectedly accepted by internal/crypto", bc.name)
		}
	}

	// Reject malformed SignRecoverable arguments.
	if _, err := crypto.SignRecoverable(msg[:31], kOne[:]); err != crypto.ErrInvalidSecp256k1Digest {
		t.Fatalf("SignRecoverable(short msg) err = %v", err)
	}
	if _, err := crypto.SignRecoverable(msg[:], kOne[:31]); err != crypto.ErrInvalidSecp256k1Scalar {
		t.Fatalf("SignRecoverable(short priv) err = %v", err)
	}
	var zeroKey [32]byte
	if _, err := crypto.SignRecoverable(msg[:], zeroKey[:]); err != crypto.ErrInvalidSecp256k1Scalar {
		t.Fatalf("SignRecoverable(zero priv) err = %v", err)
	}
	if _, err := crypto.SignRecoverable(msg[:], secpNBytes[:]); err != crypto.ErrInvalidSecp256k1Scalar {
		t.Fatalf("SignRecoverable(priv=n) err = %v", err)
	}
}

// --- Independent BIP-340 reference built on dcrec/secp256k1/v4 primitives ---

func refTaggedHash(tag [32]byte, parts ...[]byte) [32]byte {
	h := sha256.New()
	_, _ = h.Write(tag[:])
	_, _ = h.Write(tag[:])
	for _, p := range parts {
		_, _ = h.Write(p)
	}
	var out [32]byte
	h.Sum(out[:0])
	return out
}

func refBIP340LiftX(pk32 []byte) (*secp256k1.FieldVal, *secp256k1.FieldVal, bool) {
	if len(pk32) != 32 {
		return nil, nil, false
	}
	var x, y secp256k1.FieldVal
	if overflow := x.SetByteSlice(pk32); overflow {
		return nil, nil, false
	}
	if !secp256k1.DecompressY(&x, false, &y) {
		return nil, nil, false
	}
	y.Normalize()
	if y.IsOdd() {
		return nil, nil, false
	}
	return &x, &y, true
}

func refBIP340Sign(priv32, msg32, aux32 [32]byte) ([32]byte, [64]byte, bool) {
	var pk [32]byte
	var sig [64]byte

	var d secp256k1.ModNScalar
	if ov := d.SetBytes(&priv32); ov != 0 || d.IsZero() {
		return pk, sig, false
	}
	var P secp256k1.JacobianPoint
	secp256k1.ScalarBaseMultNonConst(&d, &P)
	P.ToAffine()
	if P.Y.IsOdd() {
		d.Negate()
	}
	P.X.PutBytesUnchecked(pk[:])

	var dBytes [32]byte
	d.PutBytes(&dBytes)
	auxHash := refTaggedHash(diffBIP340TagAux, aux32[:])
	var t [32]byte
	for i := range t {
		t[i] = dBytes[i] ^ auxHash[i]
	}
	nonceHash := refTaggedHash(diffBIP340TagNonce, t[:], pk[:], msg32[:])
	var k secp256k1.ModNScalar
	k.SetBytes(&nonceHash)
	if k.IsZero() {
		return pk, sig, false
	}
	var R secp256k1.JacobianPoint
	secp256k1.ScalarBaseMultNonConst(&k, &R)
	R.ToAffine()
	if R.Y.IsOdd() {
		k.Negate()
	}
	var rx [32]byte
	R.X.PutBytesUnchecked(rx[:])

	chalHash := refTaggedHash(diffBIP340TagChallenge, rx[:], pk[:], msg32[:])
	var e secp256k1.ModNScalar
	e.SetBytes(&chalHash)

	var s secp256k1.ModNScalar
	s.Mul2(&e, &d).Add(&k)
	copy(sig[0:32], rx[:])
	s.PutBytesUnchecked(sig[32:64])
	return pk, sig, true
}

func refBIP340VerifyWithChallenge(pk32, sig64 []byte, chalHash [32]byte, strictModN bool) bool {
	if len(pk32) != 32 || len(sig64) != 64 {
		return false
	}
	px, py, ok := refBIP340LiftX(pk32)
	if !ok {
		return false
	}
	var r secp256k1.FieldVal
	if r.SetByteSlice(sig64[0:32]) {
		return false
	}
	var s secp256k1.ModNScalar
	if s.SetByteSlice(sig64[32:64]) {
		return false
	}
	var e secp256k1.ModNScalar
	ov := e.SetBytes(&chalHash)
	if !strictModN && ov != 0 {
		return false
	}

	var negE secp256k1.ModNScalar
	negE.NegateVal(&e)

	var P, sG, negEP, R secp256k1.JacobianPoint
	P.X.Set(px)
	P.Y.Set(py)
	P.Z.SetInt(1)

	secp256k1.ScalarBaseMultNonConst(&s, &sG)
	secp256k1.ScalarMultNonConst(&negE, &P, &negEP)
	secp256k1.AddNonConst(&sG, &negEP, &R)
	if R.Z.IsZero() {
		return false
	}
	R.ToAffine()
	return !R.Y.IsOdd() && R.X.Equals(&r)
}

func TestDiffBIP340AgainstDcrecReference(t *testing.T) {
	t.Parallel()

	for i := 0; i < 256; i++ {
		sk := detScalar("diff-bip340-sk", i)
		msg := crypto.SHA3256([]byte("diff-bip340-msg"), []byte{byte(i >> 8), byte(i)})
		aux := crypto.SHA3256([]byte("diff-bip340-aux"), []byte{byte(i >> 8), byte(i)})

		refPK, refSig, ok := refBIP340Sign(sk, msg, aux)
		if !ok {
			t.Fatalf("case[%d] refBIP340Sign failed", i)
		}

		gotPK, err := crypto.BIP340Pubkey(sk[:])
		if err != nil || gotPK != refPK {
			t.Fatalf("case[%d] BIP340Pubkey mismatch: err=%v", i, err)
		}

		gotX, gotY, err := crypto.LiftX(gotPK[:])
		if err != nil {
			t.Fatalf("case[%d] LiftX: %v", i, err)
		}
		refX, refY, okLift := refBIP340LiftX(refPK[:])
		if !okLift || gotX != *refX.Bytes() || gotY != *refY.Bytes() {
			t.Fatalf("case[%d] LiftX mismatch vs dcrec", i)
		}

		gotSig, err := crypto.SignBIP340(sk[:], msg[:], aux[:])
		if err != nil {
			t.Fatalf("case[%d] SignBIP340: %v", i, err)
		}
		if gotSig != refSig {
			t.Fatalf("case[%d] SignBIP340 mismatch:\ngot  %x\nwant %x", i, gotSig, refSig)
		}

		chal := refTaggedHash(diffBIP340TagChallenge, gotSig[0:32], gotPK[:], msg[:])
		if !crypto.VerifyBIP340(gotPK[:], msg[:], gotSig[:]) || !refBIP340VerifyWithChallenge(gotPK[:], gotSig[:], chal, false) {
			t.Fatalf("case[%d] valid signature rejected", i)
		}
		if !crypto.VerifyBIP340Strict(gotPK[:], msg[:], gotSig[:]) || !refBIP340VerifyWithChallenge(gotPK[:], gotSig[:], chal, true) {
			t.Fatalf("case[%d] valid signature rejected in strict mode", i)
		}

		// Negative mutations must be rejected identically by both implementations.
		if i < 32 {
			mutations := []struct {
				name string
				pk   []byte
				msg  []byte
				sig  []byte
			}{
				{"flip-r", gotPK[:], msg[:], func() []byte { b := append([]byte(nil), gotSig[:]...); b[0] ^= 1; return b }()},
				{"flip-s", gotPK[:], msg[:], func() []byte { b := append([]byte(nil), gotSig[:]...); b[63] ^= 1; return b }()},
				{"flip-msg", gotPK[:], func() []byte { b := append([]byte(nil), msg[:]...); b[15] ^= 1; return b }(), gotSig[:]},
				{"r=p", gotPK[:], msg[:], func() []byte { b := append([]byte(nil), gotSig[:]...); copy(b[0:32], secpPBytes[:]); return b }()},
				{"s=n", gotPK[:], msg[:], func() []byte { b := append([]byte(nil), gotSig[:]...); copy(b[32:64], secpNBytes[:]); return b }()},
				{"pk=p", secpPBytes[:], msg[:], gotSig[:]},
			}
			for _, mut := range mutations {
				mChal := refTaggedHash(diffBIP340TagChallenge, mut.sig[0:32], mut.pk, mut.msg)
				gPre := crypto.VerifyBIP340(mut.pk, mut.msg, mut.sig)
				rPre := refBIP340VerifyWithChallenge(mut.pk, mut.sig, mChal, false)
				gPost := crypto.VerifyBIP340Strict(mut.pk, mut.msg, mut.sig)
				rPost := refBIP340VerifyWithChallenge(mut.pk, mut.sig, mChal, true)
				if gPre != rPre || gPost != rPost || gPre || gPost {
					t.Fatalf("case[%d] mutation %s mismatch: pre=(%v,%v) post=(%v,%v)", i, mut.name, gPre, rPre, gPost, rPost)
				}
			}
		}
	}

	// Explicit pre-spork (e >= N rejected) vs post-spork (e mod N accepted) parity.
	dRaw := detScalar("diff-bip340-chal-d", 1)
	kRaw := detScalar("diff-bip340-chal-k", 2)
	var d, k secp256k1.ModNScalar
	d.SetBytes(&dRaw)
	k.SetBytes(&kRaw)
	var P, R secp256k1.JacobianPoint
	secp256k1.ScalarBaseMultNonConst(&d, &P)
	P.ToAffine()
	if P.Y.IsOdd() {
		d.Negate()
	}
	secp256k1.ScalarBaseMultNonConst(&k, &R)
	R.ToAffine()
	if R.Y.IsOdd() {
		k.Negate()
	}
	var pk, rx [32]byte
	P.X.PutBytesUnchecked(pk[:])
	R.X.PutBytesUnchecked(rx[:])

	overflowChallenges := [][32]byte{
		secpNBytes, // e == N -> e mod N == 0
		mustHex32("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364142"), // N + 1
		mustHex32("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"), // 2^256 - 1
	}
	for i, chal := range overflowChallenges {
		var e, s secp256k1.ModNScalar
		if ov := e.SetBytes(&chal); ov == 0 {
			t.Fatalf("overflowChallenges[%d] did not overflow N", i)
		}
		s.Mul2(&e, &d).Add(&k)
		var sig [64]byte
		copy(sig[0:32], rx[:])
		s.PutBytesUnchecked(sig[32:64])

		if crypto.VerifyBIP340WithChallenge(pk[:], sig[:], chal, false) != refBIP340VerifyWithChallenge(pk[:], sig[:], chal, false) {
			t.Fatalf("overflowChallenges[%d] pre-spork mismatch", i)
		}
		if crypto.VerifyBIP340WithChallenge(pk[:], sig[:], chal, false) {
			t.Fatalf("overflowChallenges[%d] pre-spork accepted e >= N", i)
		}
		if crypto.VerifyBIP340WithChallenge(pk[:], sig[:], chal, true) != refBIP340VerifyWithChallenge(pk[:], sig[:], chal, true) {
			t.Fatalf("overflowChallenges[%d] post-spork mismatch", i)
		}
		if !crypto.VerifyBIP340WithChallenge(pk[:], sig[:], chal, true) {
			t.Fatalf("overflowChallenges[%d] post-spork rejected valid e mod N", i)
		}
	}

	// Non-canonical wrapped r + p (< 2^256), wrapped s + n (< 2^256), odd-Y R, and R == O:
	// Pick a valid small curve point R = (rx, ry) with even ry and rx < 2^32 + 977 so rx + p < 2^256.
	// With s = 1, solve for P with even Y and e in {1, n-1} such that s*G - e*P == R.
	var smallR [32]byte
	var smallRx, smallRy *secp256k1.FieldVal
	for xVal := uint64(1); xVal < 100; xVal++ {
		var xb [32]byte
		binary.BigEndian.PutUint64(xb[24:32], xVal)
		if fx, fy, ok := refBIP340LiftX(xb[:]); ok {
			smallR = xb
			smallRx, smallRy = fx, fy
			break
		}
	}
	if smallRx == nil {
		t.Fatal("failed to find small on-curve X for BIP-340 r+p wrap test")
	}

	var oneScalar secp256k1.ModNScalar
	oneScalar.SetInt(1)
	var negOneScalar secp256k1.ModNScalar
	negOneScalar.NegateVal(&oneScalar)

	var gPt, negGPt, rPt, qPt secp256k1.JacobianPoint
	secp256k1.ScalarBaseMultNonConst(&oneScalar, &gPt)
	negGPt = gPt
	negGPt.Y.Negate(1).Normalize()
	rPt.X.Set(smallRx)
	rPt.Y.Set(smallRy)
	rPt.Z.SetInt(1)
	// Q = R - G
	secp256k1.AddNonConst(&rPt, &negGPt, &qPt)
	qPt.ToAffine()

	var pWrapPK [32]byte
	var eWrapChal [32]byte
	if !qPt.Y.IsOdd() {
		// P = Q = R - G, e = n - 1 => 1*G - (n-1)*P = G + (R - G) = R (even Y).
		qPt.X.PutBytesUnchecked(pWrapPK[:])
		negOneScalar.PutBytes(&eWrapChal)
	} else {
		// P = -Q = G - R (even Y), e = 1 => 1*G - 1*P = G - (G - R) = R (even Y).
		qPt.X.PutBytesUnchecked(pWrapPK[:])
		oneScalar.PutBytes(&eWrapChal)
	}

	var validWrapSig [64]byte
	copy(validWrapSig[0:32], smallR[:])
	oneScalar.PutBytesUnchecked(validWrapSig[32:64]) // s = 1

	// Baseline: valid (P, rx, s=1, e) MUST verify in both modes and in reference.
	for _, strict := range []bool{false, true} {
		if !crypto.VerifyBIP340WithChallenge(pWrapPK[:], validWrapSig[:], eWrapChal, strict) ||
			!refBIP340VerifyWithChallenge(pWrapPK[:], validWrapSig[:], eWrapChal, strict) {
			t.Fatalf("baseline small-r/s=1 BIP-340 vector failed (strict=%v)", strict)
		}
	}

	// (a) r + p (< 2^256, reduces mod p to valid rx): MUST be rejected.
	rPlusPBig := new(big.Int).Add(new(big.Int).SetBytes(smallR[:]), secpPBig)
	var rPlusPBytes [32]byte
	rPlusPBig.FillBytes(rPlusPBytes[:])
	sigRWrap := validWrapSig
	copy(sigRWrap[0:32], rPlusPBytes[:])
	for _, strict := range []bool{false, true} {
		if crypto.VerifyBIP340WithChallenge(pWrapPK[:], sigRWrap[:], eWrapChal, strict) ||
			refBIP340VerifyWithChallenge(pWrapPK[:], sigRWrap[:], eWrapChal, strict) {
			t.Fatalf("r+p wrapped BIP-340 signature accepted (strict=%v)", strict)
		}
	}

	// (b) s + n (< 2^256, reduces mod n to valid s=1): MUST be rejected.
	sPlusNBig := new(big.Int).Add(big.NewInt(1), secpNBig)
	var sPlusNBytes [32]byte
	sPlusNBig.FillBytes(sPlusNBytes[:])
	sigSWrap := validWrapSig
	copy(sigSWrap[32:64], sPlusNBytes[:])
	for _, strict := range []bool{false, true} {
		if crypto.VerifyBIP340WithChallenge(pWrapPK[:], sigSWrap[:], eWrapChal, strict) ||
			refBIP340VerifyWithChallenge(pWrapPK[:], sigSWrap[:], eWrapChal, strict) {
			t.Fatalf("s+n wrapped BIP-340 signature accepted (strict=%v)", strict)
		}
	}

	// (c) Odd-Y R: solve for P_odd with even Y so 1*G - e_odd*P_odd == -R = (rx, p - ry).
	negRPt := rPt
	negRPt.Y.Negate(1).Normalize()
	var qOddPt secp256k1.JacobianPoint
	secp256k1.AddNonConst(&negRPt, &negGPt, &qOddPt)
	qOddPt.ToAffine()
	var pOddPK, eOddChal [32]byte
	qOddPt.X.PutBytesUnchecked(pOddPK[:])
	if !qOddPt.Y.IsOdd() {
		negOneScalar.PutBytes(&eOddChal)
	} else {
		oneScalar.PutBytes(&eOddChal)
	}
	for _, strict := range []bool{false, true} {
		if crypto.VerifyBIP340WithChallenge(pOddPK[:], validWrapSig[:], eOddChal, strict) ||
			refBIP340VerifyWithChallenge(pOddPK[:], validWrapSig[:], eOddChal, strict) {
			t.Fatalf("odd-Y R BIP-340 signature accepted (strict=%v)", strict)
		}
	}

	// (d) R == O (infinity): P = G (even Y), s = 1, e = 1 => 1*G - 1*G == O.
	var gPK, eOneChal [32]byte
	gPt.ToAffine()
	gPt.X.PutBytesUnchecked(gPK[:])
	oneScalar.PutBytes(&eOneChal)
	var sigInf [64]byte
	oneScalar.PutBytesUnchecked(sigInf[32:64]) // r = 0 (or any r < p), s = 1
	for _, strict := range []bool{false, true} {
		if crypto.VerifyBIP340WithChallenge(gPK[:], sigInf[:], eOneChal, strict) ||
			refBIP340VerifyWithChallenge(gPK[:], sigInf[:], eOneChal, strict) {
			t.Fatalf("R==O BIP-340 signature accepted (strict=%v)", strict)
		}
	}

	// Reject malformed SignBIP340 arguments.
	var z32 [32]byte
	if _, err := crypto.SignBIP340(z32[:], z32[:], z32[:]); err != crypto.ErrInvalidSecp256k1Scalar {
		t.Fatalf("SignBIP340(zero priv) err = %v", err)
	}
	if _, err := crypto.SignBIP340(secpNBytes[:], z32[:], z32[:]); err != crypto.ErrInvalidSecp256k1Scalar {
		t.Fatalf("SignBIP340(priv=n) err = %v", err)
	}
	if _, err := crypto.SignBIP340(dRaw[:], z32[:31], z32[:]); err != crypto.ErrInvalidSecp256k1Digest {
		t.Fatalf("SignBIP340(short msg) err = %v", err)
	}
	if _, err := crypto.SignBIP340(dRaw[:], z32[:], z32[:31]); err != crypto.ErrInvalidBIP340Aux {
		t.Fatalf("SignBIP340(short aux) err = %v", err)
	}
}
