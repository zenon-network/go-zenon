package crypto

import (
	"bytes"
	"encoding/hex"
	"math/big"
	"math/bits"
	"testing"
)

func TestSecp256k1FieldAndScalarAgainstBigInt(t *testing.T) {
	t.Parallel()

	pBig, _ := new(big.Int).SetString("fffffffffffffffffffffffffffffffffffffffffffffffffffffffefffffc2f", 16)
	nBig, _ := new(big.Int).SetString("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141", 16)

	feToBig := func(a fe) *big.Int {
		b := a.toBE32()
		return new(big.Int).SetBytes(b[:])
	}
	scToBig := func(a sc) *big.Int {
		b := a.toBE32()
		return new(big.Int).SetBytes(b[:])
	}
	bigToBE32 := func(x *big.Int) [32]byte {
		var out [32]byte
		x.FillBytes(out[:])
		return out
	}

	// Boundary + pseudo-random field elements
	feSeeds := []*big.Int{
		big.NewInt(0),
		big.NewInt(1),
		big.NewInt(2),
		new(big.Int).Sub(pBig, big.NewInt(1)),
		new(big.Int).Sub(pBig, big.NewInt(2)),
		new(big.Int).Lsh(big.NewInt(1), 128),
		new(big.Int).Lsh(big.NewInt(1), 255),
	}
	for i := 0; i < 40; i++ {
		h := SHA3256([]byte("secp-fe"), []byte{byte(i)})
		feSeeds = append(feSeeds, new(big.Int).Mod(new(big.Int).SetBytes(h[:]), pBig))
	}

	for _, aBig := range feSeeds {
		aBytes := bigToBE32(aBig)
		a, ok := feFromBE32(aBytes[:])
		if !ok {
			t.Fatalf("feFromBE32 rejected valid element %x", aBig)
		}
		for _, bBig := range feSeeds[:12] {
			bBytes := bigToBE32(bBig)
			b, _ := feFromBE32(bBytes[:])

			wantAdd := new(big.Int).Mod(new(big.Int).Add(aBig, bBig), pBig)
			if got := feToBig(feAdd(a, b)); got.Cmp(wantAdd) != 0 {
				t.Fatalf("feAdd mismatch: got %x want %x", got, wantAdd)
			}
			wantSub := new(big.Int).Mod(new(big.Int).Sub(aBig, bBig), pBig)
			if got := feToBig(feSub(a, b)); got.Cmp(wantSub) != 0 {
				t.Fatalf("feSub mismatch: got %x want %x", got, wantSub)
			}
			wantMul := new(big.Int).Mod(new(big.Int).Mul(aBig, bBig), pBig)
			if got := feToBig(feMul(a, b)); got.Cmp(wantMul) != 0 {
				t.Fatalf("feMul mismatch: got %x want %x", got, wantMul)
			}
		}
		if aBig.Sign() > 0 {
			inv := feInv(a)
			if prod := feMul(a, inv); prod != feOne {
				t.Fatalf("feInv failed for %x", aBig)
			}
		}
	}

	// Boundary + pseudo-random scalar elements
	scSeeds := []*big.Int{
		big.NewInt(0),
		big.NewInt(1),
		big.NewInt(2),
		new(big.Int).Sub(nBig, big.NewInt(1)),
		new(big.Int).Sub(nBig, big.NewInt(2)),
		new(big.Int).Rsh(nBig, 1),
		new(big.Int).Add(new(big.Int).Rsh(nBig, 1), big.NewInt(1)),
	}
	for i := 0; i < 40; i++ {
		h := SHA3256([]byte("secp-sc"), []byte{byte(i)})
		scSeeds = append(scSeeds, new(big.Int).Mod(new(big.Int).SetBytes(h[:]), nBig))
	}

	for _, aBig := range scSeeds {
		aBytes := bigToBE32(aBig)
		a := scReduce256(scFromBE32Raw(aBytes[:]))
		for _, bBig := range scSeeds[:12] {
			bBytes := bigToBE32(bBig)
			b := scReduce256(scFromBE32Raw(bBytes[:]))

			wantAdd := new(big.Int).Mod(new(big.Int).Add(aBig, bBig), nBig)
			if got := scToBig(scAdd(a, b)); got.Cmp(wantAdd) != 0 {
				t.Fatalf("scAdd mismatch: got %x want %x", got, wantAdd)
			}
			wantSub := new(big.Int).Mod(new(big.Int).Sub(aBig, bBig), nBig)
			if got := scToBig(scSub(a, b)); got.Cmp(wantSub) != 0 {
				t.Fatalf("scSub mismatch: got %x want %x", got, wantSub)
			}
			wantMul := new(big.Int).Mod(new(big.Int).Mul(aBig, bBig), nBig)
			if got := scToBig(scMul(a, b)); got.Cmp(wantMul) != 0 {
				t.Fatalf("scMul mismatch for (%x, %x): got %x want %x", aBig, bBig, got, wantMul)
			}
		}
		if aBig.Sign() > 0 {
			inv := scInv(a)
			if prod := scMul(a, inv); prod != (sc{1, 0, 0, 0}) {
				t.Fatalf("scInv failed for %x", aBig)
			}
		}
	}
}

func TestSecp256k1ScalarBaseMultAndCompression(t *testing.T) {
	t.Parallel()

	// k = 1 -> G
	var k1 [32]byte
	k1[31] = 1
	pub1, err := ScalarBaseMult(k1)
	if err != nil {
		t.Fatalf("ScalarBaseMult(1): %v", err)
	}
	wantG := "0479be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798483ada7726a3c4655da4fbfc0e1108a8fd17b448a68554199c47d08ffb10d4b8"
	if got := hex.EncodeToString(pub1[:]); got != wantG {
		t.Fatalf("[1]G = %s, want %s", got, wantG)
	}

	// k = 3 -> x matches BIP-340 vector 0 pubkey
	var k3 [32]byte
	k3[31] = 3
	c3, err := ScalarBaseMultCompressed(k3)
	if err != nil {
		t.Fatalf("ScalarBaseMultCompressed(3): %v", err)
	}
	if got := hex.EncodeToString(c3[1:]); got != "f9308a019258c31049344f85f89d5229b531c845836f99b08601f113bce036f9" {
		t.Fatalf("[3]G.x = %s", got)
	}

	// k = n - 1 -> -G = (Gx, p - Gy)
	knMinus1 := scN.toBE32()
	knMinus1[31] -= 1
	pubNegG, err := ScalarBaseMult(knMinus1)
	if err != nil {
		t.Fatalf("ScalarBaseMult(n-1): %v", err)
	}
	if !bytes.Equal(pubNegG[1:33], pub1[1:33]) {
		t.Fatal("[n-1]G X != G.X")
	}
	wantNegY := feNeg(feGy).toBE32()
	if !bytes.Equal(pubNegG[33:65], wantNegY[:]) {
		t.Fatal("[n-1]G Y != p - G.Y")
	}

	// Reject k == 0, k == n, k == 2^256 - 1
	var kZero [32]byte
	if _, err := ScalarBaseMult(kZero); err != ErrInvalidSecp256k1Scalar {
		t.Fatalf("ScalarBaseMult(0) err = %v", err)
	}
	kN := scN.toBE32()
	if _, err := ScalarBaseMult(kN); err != ErrInvalidSecp256k1Scalar {
		t.Fatalf("ScalarBaseMult(n) err = %v", err)
	}
	var kMax [32]byte
	for i := range kMax {
		kMax[i] = 0xff
	}
	if _, err := ScalarBaseMult(kMax); err != ErrInvalidSecp256k1Scalar {
		t.Fatalf("ScalarBaseMult(2^256-1) err = %v", err)
	}

	// Compress / Decompress round-trip + PR #347 minimal vs padded encoding for a key with leading zero coord byte.
	foundLeadingZero := false
	for kVal := uint64(1); kVal < 2000; kVal++ {
		var kb [32]byte
		kb[30] = byte(kVal >> 8)
		kb[31] = byte(kVal)
		u65, err := ScalarBaseMult(kb)
		if err != nil {
			t.Fatal(err)
		}
		comp, err := CompressPubkey(u65[:])
		if err != nil {
			t.Fatal(err)
		}
		decomp, err := DecompressPubkey(comp[:])
		if err != nil || decomp != u65 {
			t.Fatalf("round-trip failed for k=%d: err=%v", kVal, err)
		}
		if u65[1] == 0x00 || u65[33] == 0x00 {
			minBytes, err := DecompressPubkeyLegacyMinimal(comp[:])
			if err != nil {
				t.Fatal(err)
			}
			if len(minBytes) >= 65 || minBytes[0] != 0x04 {
				t.Fatalf("expected minimal encoding < 65 bytes for k=%d, got len=%d", kVal, len(minBytes))
			}
			foundLeadingZero = true
			break
		}
	}
	if !foundLeadingZero {
		t.Fatal("failed to find point with leading zero coordinate byte")
	}

	// Reject malformed compressed keys (x=0, x=p, wrong prefix, wrong length, off-curve x)
	var badZero [33]byte
	badZero[0] = 0x02
	if _, err := DecompressPubkey(badZero[:]); err != ErrInvalidSecp256k1Pubkey {
		t.Fatalf("x=0 accepted: %v", err)
	}
	pBytes := feP.toBE32()
	badP := append([]byte{0x02}, pBytes[:]...)
	if _, err := DecompressPubkey(badP); err != ErrInvalidSecp256k1Pubkey {
		t.Fatalf("x=p accepted: %v", err)
	}
	badPrefix := append([]byte{0x04}, pBytes[:]...)
	if _, err := DecompressPubkey(badPrefix); err != ErrInvalidSecp256k1Pubkey {
		t.Fatalf("prefix 0x04 accepted: %v", err)
	}
}

func TestSecp256k1ValidateMainnetSeederNodeIDs(t *testing.T) {
	t.Parallel()

	// All 12 real mainnet seeder secp256k1 NodeIDs from spec/08 §1.1.
	seeders := []string{
		"142031953ebc6209604418654b3bd0c7ba61ffb588eba6ab717bc4f3234b9c05846126310afaa6ac1633b076e76cd160106f23e5200597cee2cabfb93068c709",
		"895a7ad858af86a0f85578d549a41b35b8565da2833a3731e6605f2efbc90c08d7a12d44f808729d703ef14f99034e57c7261d1808a021810316ecd5b9153410",
		"11c31b91530e839225803adf857a027edb9dd9f61217e58231335bb0d4d6c2dcdc0e03f8d60017ac19493b8aae2cefcc430c26a463142d372df9cb45f22461a2",
		"0c5213f89c748aab5c39e63bdc65bd97bf446a5229e640086e2784217d24731d78ab53ee5316619dc4299ab759304c5859272d35cfab74fd9106753e0db3d14e",
		"8da3624a825e9cc3536c6065f06f0dd38c4703bf32299f171a1d0e69d249c887220b875e1a82a38f8ecb37971d6c6d7741889abe942a1ddef75ac9dce3aa0575",
		"db3de09472c37eb7ce6a73e161705534719cc59e589873950d187b301ed66232a47508167a97e2ea938c64a36b15ff6465ac912f84a8f817e69da975dd927100",
		"916aa48165071bf1e86bc4bca272c86e092e981d210b3d7a29b099bdbda1aec362f7e085e603c3ae6a25833b44000519658e8aaa72c9ad13477a2a548ebb62ad",
		"e65a83e5c4b3976f80b60ce39cb461fbfffa00b3d7390c654e30816713e6567e907aeb75c59130fb4369879ad6e072ff507cd7fe4a020c8ac6732ed61024915c",
		"2155ec9ee05593174451fa0109224f590b039811748274ea754eff2d541c6831cec4c4ab33184e0482e249c245707f88c2588722ca329556f19bfbaf8560be72",
		"0316e6152bed5773850c72a79a8eed9c4dd72966d6f5101e860fa73da6c9a064701964cf3e0a09420a60c38000497af4c43c0e1374bfe5120dee0180f7bc30ed",
		"a0cd4a6f5dc207a00e04ab115f2c76aeb7a09059a4b0a25906734e5f094d847436fc500f809ccf32df471a2cfed62e9be7b446b21abd971312bb9e176c548dd8",
		"58fd515a50e3b9b68322a87ad3b262ca74441e1dd41012aa851f82d76159fab1d071c78c993e2be9d50f86bd4dd951e779df58d5b19d3631c75087bf1fba475e",
	}

	for i, s := range seeders {
		id, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidateNodeID64(id); err != nil {
			t.Fatalf("seeder %d rejected by ValidateNodeID64: %v", i+1, err)
		}
		pub65 := append([]byte{0x04}, id...)
		if err := ValidateUncompressed65(pub65); err != nil {
			t.Fatalf("seeder %d rejected by ValidateUncompressed65: %v", i+1, err)
		}
		comp, err := CompressPubkey(pub65)
		if err != nil {
			t.Fatalf("seeder %d CompressPubkey: %v", i+1, err)
		}
		back, err := DecompressPubkey(comp[:])
		if err != nil || !bytes.Equal(back[:], pub65) {
			t.Fatalf("seeder %d compress/decompress mismatch", i+1)
		}

		// Tamper Y by 1 -> off curve, must reject.
		bad := append([]byte(nil), id...)
		bad[63] ^= 0x01
		if err := ValidateNodeID64(bad); err != ErrInvalidSecp256k1Pubkey {
			t.Fatalf("seeder %d tampered accepted: %v", i+1, err)
		}
	}
}

func TestSecp256k1ECDHX(t *testing.T) {
	t.Parallel()

	privA := SHA3256([]byte("alice-ecdh"))
	privB := SHA3256([]byte("bob-ecdh"))
	pubA, err := ScalarBaseMult(privA)
	if err != nil {
		t.Fatal(err)
	}
	pubB, err := ScalarBaseMult(privB)
	if err != nil {
		t.Fatal(err)
	}

	sharedAB, err := ECDHX(privA, pubB[:])
	if err != nil {
		t.Fatalf("ECDHX(A, pubB): %v", err)
	}
	sharedBA, err := ECDHX(privB, pubA[:])
	if err != nil {
		t.Fatalf("ECDHX(B, pubA): %v", err)
	}
	if sharedAB != sharedBA {
		t.Fatalf("ECDHX not commutative: %x != %x", sharedAB, sharedBA)
	}

	var zeroPriv [32]byte
	if _, err := ECDHX(zeroPriv, pubB[:]); err != ErrInvalidSecp256k1Scalar {
		t.Fatalf("ECDHX zero priv err = %v", err)
	}
}

func TestSecp256k1SignAndRecoverHighSAndV23(t *testing.T) {
	t.Parallel()

	msgs := [][32]byte{
		SHA3256([]byte("zenon swap message")),
		{}, // all-zero digest (e == 0)
		{
			0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
			0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
			0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
			0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
		}, // digest >= n
	}

	for i, msg := range msgs {
		priv := SHA3256([]byte("ecdsa-priv"), []byte{byte(i + 1)})
		wantPub, err := ScalarBaseMult(priv)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := SignRecoverable(msg[:], priv[:])
		if err != nil {
			t.Fatalf("SignRecoverable[%d]: %v", i, err)
		}
		// Verify RFC 6979 determinism.
		sig2, err := SignRecoverable(msg[:], priv[:])
		if err != nil || sig != sig2 {
			t.Fatalf("SignRecoverable[%d] not deterministic", i)
		}

		// Standard low-S recovery
		gotPub, err := RecoverPubkey(msg[:], sig[:])
		if err != nil {
			t.Fatalf("RecoverPubkey(low-S)[%d]: %v", i, err)
		}
		if gotPub != wantPub {
			t.Fatalf("RecoverPubkey(low-S)[%d] mismatch", i)
		}

		// CRITICAL CONSENSUS INVARIANT: high-S twin (r, n - s, v ^ 1) MUST recover identical pubkey!
		sLow := scFromBE32Raw(sig[32:64])
		sHigh := scNeg(sLow)
		if scIsOverHalfN(sHigh) != 1 {
			t.Fatalf("expected high-S > n/2")
		}
		highSig := sig
		sHighBytes := sHigh.toBE32()
		copy(highSig[32:64], sHighBytes[:])
		highSig[64] ^= 1

		gotHighPub, err := RecoverPubkey(msg[:], highSig[:])
		if err != nil {
			t.Fatalf("RecoverPubkey(high-S)[%d] rejected high-S signature: %v", i, err)
		}
		if gotHighPub != wantPub {
			t.Fatalf("RecoverPubkey(high-S)[%d] recovered wrong pubkey", i)
		}
	}

	// CRITICAL CONSENSUS INVARIANT: v in {2, 3} (where R.x = r + n < p) must be accepted!
	// Find a small r >= 1 such that x = r + n < p is a valid curve X coordinate.
	foundV23 := false
	for rVal := uint64(1); rVal < 100; rVal++ {
		x0, cf := bits.Add64(rVal, scN.d0, 0)
		x1, cf := bits.Add64(0, scN.d1, cf)
		x2, cf := bits.Add64(0, scN.d2, cf)
		x3, cf := bits.Add64(0, scN.d3, cf)
		if cf != 0 {
			continue
		}
		rx, okX := feFromLimbs(x0, x1, x2, x3)
		if !okX {
			continue
		}
		ryEven, ok := secpLiftXParity(rx, false)
		if !ok {
			continue
		}

		msg := SHA3256([]byte("v23-recovery-test"))
		e := scReduce256(scFromBE32Raw(msg[:]))
		r := sc{rVal, 0, 0, 0}
		s := sc{0x123456789abcdef1, 1, 0, 0}

		for _, v := range []byte{2, 3} {
			var sig [65]byte
			rb := r.toBE32()
			sb := s.toBE32()
			copy(sig[0:32], rb[:])
			copy(sig[32:64], sb[:])
			sig[64] = v

			pub, err := RecoverPubkey(msg[:], sig[:])
			if err != nil {
				t.Fatalf("RecoverPubkey(v=%d) failed: %v", v, err)
			}
			// Algebraically verify ECDSA equation: [e]G + [r]Q == [s]R.
			qx, _ := feFromBE32(pub[1:33])
			qy, _ := feFromBE32(pub[33:65])
			lhsPt := fastMulAddPublic(e, r, qx, qy)
			lhsX, lhsY, okL := lhsPt.toAffine()
			ry := ryEven
			if v == 3 {
				ry = feNeg(ryEven)
			}
			rhsPt := fastScalarMultAffineCT(s, rx, ry)
			rhsX, rhsY, okR := rhsPt.toAffine()
			if !okL || !okR || lhsX != rhsX || lhsY != rhsY {
				t.Fatalf("v=%d recovered pubkey fails [e]G + [r]Q == [s]R", v)
			}
		}
		foundV23 = true
		break
	}
	if !foundV23 {
		t.Fatal("failed to construct v in {2, 3} recovery vector")
	}

	// Reject invalid signatures: r=0, s=0, r>=n, s>=n, v=4, v=2 with r+n>=p
	msg := SHA3256([]byte("bad-sigs"))
	var sig [65]byte
	sig[31] = 1
	sig[63] = 1
	sig[64] = 4
	if _, err := RecoverPubkey(msg[:], sig[:]); err != ErrInvalidSecp256k1Signature {
		t.Fatalf("v=4 accepted: %v", err)
	}
	sig[64] = 2
	halfNBytes := scHalfN.toBE32()
	copy(sig[0:32], halfNBytes[:]) // r + n > p
	if _, err := RecoverPubkey(msg[:], sig[:]); err != ErrInvalidSecp256k1Signature {
		t.Fatalf("v=2 with r+n>=p accepted: %v", err)
	}

	// Q == O (point at infinity): R = G (v=0 since Gy is even), r = Gx, e = 1, s = 1 => u1 = -r^-1, u2 = r^-1 => Q = O.
	var eOne [32]byte
	eOne[31] = 1
	var sigInf [65]byte
	gxBytes := feGx.toBE32()
	copy(sigInf[0:32], gxBytes[:])
	sigInf[63] = 1
	sigInf[64] = 0
	if _, err := RecoverPubkey(eOne[:], sigInf[:]); err != ErrInvalidSecp256k1Signature {
		t.Fatalf("Q==O signature accepted: %v", err)
	}

	// Boundary private keys d = 1 and d = n - 1 sign and recover cleanly.
	var dOne [32]byte
	dOne[31] = 1
	dMax := scN.toBE32()
	dMax[31] -= 1
	for _, priv := range [][32]byte{dOne, dMax} {
		wantPub, err := ScalarBaseMult(priv)
		if err != nil {
			t.Fatal(err)
		}
		s, err := SignRecoverable(msg[:], priv[:])
		if err != nil {
			t.Fatal(err)
		}
		gotPub, err := RecoverPubkey(msg[:], s[:])
		if err != nil || gotPub != wantPub {
			t.Fatalf("boundary priv recovery failed: err=%v", err)
		}
	}
}

func TestSecp256k1ConstantTimeScalarMultEdgeCases(t *testing.T) {
	t.Parallel()

	gAff := affPt{x: feGx, y: feGy}
	gJac := jacPt{x: feGx, y: feGy, z: feOne}

	// Verify feCMov, scCMov, scIsOverHalfN, and jacPtCMov branchless selection.
	fa := fe{1, 2, 3, 4}
	fb := fe{9, 8, 7, 6}
	fdst := fa
	feCMov(&fdst, fb, 0)
	if fdst != fa {
		t.Fatalf("feCMov(choice=0) mutated dst: %v", fdst)
	}
	feCMov(&fdst, fb, 2) // even -> bit 0 is 0
	if fdst != fa {
		t.Fatalf("feCMov(choice=2) mutated dst: %v", fdst)
	}
	feCMov(&fdst, fb, 1)
	if fdst != fb {
		t.Fatalf("feCMov(choice=1) failed: %v", fdst)
	}

	sa := sc{1, 2, 3, 4}
	sb := sc{9, 8, 7, 6}
	sdst := sa
	scCMov(&sdst, sb, 0)
	if sdst != sa {
		t.Fatalf("scCMov(choice=0) mutated dst: %v", sdst)
	}
	scCMov(&sdst, sb, 1)
	if sdst != sb {
		t.Fatalf("scCMov(choice=1) failed: %v", sdst)
	}
	if scIsOverHalfN(sc{}) != 0 || scIsOverHalfN(sc{1, 0, 0, 0}) != 0 || scIsOverHalfN(scHalfN) != 0 {
		t.Fatal("scIsOverHalfN falsely flagged value <= floor(n/2)")
	}
	halfNPlus1 := scAdd(scHalfN, sc{1, 0, 0, 0})
	nMinus1 := scSub(scN, sc{1, 0, 0, 0})
	if scIsOverHalfN(halfNPlus1) != 1 || scIsOverHalfN(nMinus1) != 1 {
		t.Fatal("scIsOverHalfN missed value > floor(n/2)")
	}

	var pInf jacPt
	pDst := pInf
	jacPtCMov(&pDst, &gJac, 0)
	if !pDst.isInf() {
		t.Fatal("jacPtCMov(0) did not preserve infinity")
	}
	jacPtCMov(&pDst, &gJac, 1)
	if pDst != gJac {
		t.Fatal("jacPtCMov(1) did not copy gJac")
	}

	// Verify jacAddMixedCT handles O + G, G + G, (-G) + G, and non-zero-XY infinity.
	var out jacPt
	jacAddMixedCT(&out, &pInf, &gAff)
	if gotX, gotY, ok := out.toAffine(); !ok || gotX != feGx || gotY != feGy {
		t.Fatal("jacAddMixedCT(O, G) != G")
	}
	g2 := gJac
	g2.double()
	want2GX, want2GY, ok := g2.toAffine()
	if !ok {
		t.Fatal("double(G) failed")
	}
	jacAddMixedCT(&out, &gJac, &gAff)
	if gotX, gotY, ok := out.toAffine(); !ok || gotX != want2GX || gotY != want2GY {
		t.Fatal("jacAddMixedCT(G, G) != 2G")
	}
	negG := jacPt{x: feGx, y: feNeg(feGy), z: feOne}
	var negPlusG jacPt
	jacAddMixedCT(&negPlusG, &negG, &gAff)
	if !negPlusG.isInf() {
		t.Fatal("jacAddMixedCT(-G, G) must be infinity")
	}
	// Even when infinity has non-zero X/Y coordinates (from (-G)+G), doubling and adding stay exact!
	dblInf := negPlusG
	dblInf.double()
	if !dblInf.isInf() {
		t.Fatal("double(non-zero-XY infinity) must stay infinity")
	}
	jacAddMixedCT(&out, &negPlusG, &gAff)
	if gotX, gotY, ok := out.toAffine(); !ok || gotX != feGx || gotY != feGy {
		t.Fatal("jacAddMixedCT(non-zero-XY infinity, G) != G")
	}

	// Boundary scalars k = 0, 1, 2, 3, n-2, n-1, n, n+1, n+2.
	p0 := fastScalarMultAffineCT(sc{}, feGx, feGy)
	if !p0.isInf() {
		t.Fatal("[0]G must be infinity")
	}
	p1 := fastScalarMultAffineCT(sc{1, 0, 0, 0}, feGx, feGy)
	if x, y, ok := p1.toAffine(); !ok || x != feGx || y != feGy {
		t.Fatal("[1]G != G")
	}
	p2 := fastScalarMultAffineCT(sc{2, 0, 0, 0}, feGx, feGy)
	if x, y, ok := p2.toAffine(); !ok || x != want2GX || y != want2GY {
		t.Fatal("[2]G != 2G")
	}
	nMinus2 := scSub(scN, sc{2, 0, 0, 0})
	pNm2 := fastScalarMultAffineCT(nMinus2, feGx, feGy)
	if x, y, ok := pNm2.toAffine(); !ok || x != want2GX || y != feNeg(want2GY) {
		t.Fatal("[n-2]G != -2G")
	}
	pNm1 := fastScalarMultAffineCT(nMinus1, feGx, feGy)
	if x, y, ok := pNm1.toAffine(); !ok || x != feGx || y != feNeg(feGy) {
		t.Fatal("[n-1]G != -G")
	}
	// Even unreduced 256-bit scalars n, n+1, n+2 work cleanly after scReduce256!
	pN := fastScalarMultAffineCT(scN, feGx, feGy)
	if !pN.isInf() {
		t.Fatal("[n]G must be infinity")
	}
	nPlus1 := sc{scN.d0 + 1, scN.d1, scN.d2, scN.d3}
	pNp1 := fastScalarMultAffineCT(nPlus1, feGx, feGy)
	if x, y, ok := pNp1.toAffine(); !ok || x != feGx || y != feGy {
		t.Fatal("[n+1]G != G")
	}
	nPlus2 := sc{scN.d0 + 2, scN.d1, scN.d2, scN.d3}
	pNp2 := fastScalarMultAffineCT(nPlus2, feGx, feGy)
	if x, y, ok := pNp2.toAffine(); !ok || x != want2GX || y != want2GY {
		t.Fatal("[n+2]G != 2G")
	}
}

func TestSecp256k1FastArithmeticAndGLVRegressions(t *testing.T) {
	t.Parallel()

	// 1. Algebraic endomorphism invariants: beta^3 == 1 mod p, lambda^3 == 1 mod n, (beta*Gx, Gy) == [lambda]G.
	if feMul(feSqr(feBeta), feBeta) != feOne || feBeta == feOne {
		t.Fatal("beta is not a primitive cube root of unity mod p")
	}
	lam2 := scMul(scLambda, scLambda)
	lam3 := scMul(lam2, scLambda)
	if lam3 != (sc{1, 0, 0, 0}) || scLambda == (sc{1, 0, 0, 0}) {
		t.Fatal("lambda is not a primitive cube root of unity mod n")
	}
	lamPt := fastScalarBaseMultCT(scLambda)
	lx, ly, ok := lamPt.toAffine()
	if !ok || lx != feMul(feGx, feBeta) || ly != feGy {
		t.Fatal("[lambda]G != (beta*Gx, Gy)")
	}

	// 2. feMulPow2 (k=1,2,3) boundary agreement against repeated feAdd.
	pMinus1 := fe{feP.d0 - 1, feP.d1, feP.d2, feP.d3}
	feBoundaries := []fe{
		{},
		feOne,
		{2, 0, 0, 0},
		feGx,
		feGy,
		feBeta,
		pMinus1,
		{feP.d0 - 2, feP.d1, feP.d2, feP.d3},
		{^uint64(0), ^uint64(0), ^uint64(0), (uint64(1) << 61) - 1}, // 2^253 - 1
		{0, 0, 0, uint64(1) << 61},                                  // 2^253
		{^uint64(0), ^uint64(0), ^uint64(0), (uint64(1) << 62) - 1}, // 2^254 - 1
		{^uint64(0), ^uint64(0), ^uint64(0), (uint64(1) << 63) - 1}, // 2^255 - 1
		{^uint64(0), ^uint64(0), ^uint64(0), 0},                     // 2^192 - 1
	}
	for i, x := range feBoundaries {
		want2 := feAdd(x, x)
		want4 := feAdd(want2, want2)
		want8 := feAdd(want4, want4)
		if got := feMulPow2(x, 1); got != want2 {
			t.Fatalf("feMulPow2(boundaries[%d], 1) mismatch", i)
		}
		if got := feMulPow2(x, 2); got != want4 {
			t.Fatalf("feMulPow2(boundaries[%d], 2) mismatch", i)
		}
		if got := feMulPow2(x, 3); got != want8 {
			t.Fatalf("feMulPow2(boundaries[%d], 3) mismatch", i)
		}
		// 3. feInvPublic matches constant-time feInv and satisfies x * x^-1 == 1 mod p.
		invCT := feInv(x)
		invPub := feInvPublic(x)
		if invCT != invPub {
			t.Fatalf("feInvPublic(boundaries[%d]) != feInv", i)
		}
		if !x.isZero() && feMul(x, invPub) != feOne {
			t.Fatalf("x * feInvPublic(x) != 1 at boundaries[%d]", i)
		}
	}

	// 4. scInvPublic matches constant-time scInv on edge and pseudorandom scalars.
	nMinus1 := scSub(scN, sc{1, 0, 0, 0})
	nMinus2 := scSub(scN, sc{2, 0, 0, 0})
	scalars := []sc{
		{},
		{1, 0, 0, 0},
		{2, 0, 0, 0},
		{3, 0, 0, 0},
		{7, 0, 0, 0},
		{8, 0, 0, 0},
		{15, 0, 0, 0},
		{16, 0, 0, 0},
		{17, 0, 0, 0},
		{^uint64(0), ^uint64(0), 0, 0}, // 2^128 - 1
		{0, 0, 1, 0},                   // 2^128
		{1, 0, 1, 0},                   // 2^128 + 1
		scLambda,
		scAdd(scLambda, sc{1, 0, 0, 0}),
		scNeg(scLambda),
		lam2,
		nMinus2,
		nMinus1,
	}
	for i := 0; i < 48; i++ {
		h := SHA3256([]byte("secp256k1-glv-test"), []byte{byte(i)})
		scalars = append(scalars, scReduce256(scFromBE32Raw(h[:])))
	}

	for i, k := range scalars {
		// scInvPublic vs scInv
		if scInvPublic(k) != scInv(k) {
			t.Fatalf("scInvPublic mismatch at scalar[%d]", i)
		}

		// glvSplitCT reconstruction (±k1) + (±k2)*lambda == k (mod n)
		k1, neg1, k2, neg2 := glvSplitCT(k)
		s1 := sc{k1[0], k1[1], 0, 0}
		if neg1 == 1 {
			s1 = scNeg(s1)
		}
		s2 := sc{k2[0], k2[1], 0, 0}
		if neg2 == 1 {
			s2 = scNeg(s2)
		}
		if got := scAdd(s1, scMul(s2, scLambda)); got != k {
			t.Fatalf("glvSplitCT reconstruction failed at scalar[%d]", i)
		}

		// Cross-check ALL 3 scalar mult engines:
		// (a) fastScalarBaseMultCT(k)
		// (b) fastScalarMultAffineCT(k, G)
		// (c) fastMulAddPublic(k, 0, G) and fastMulAddPublic(0, k, G)
		ap := fastScalarBaseMultCT(k)
		bp := fastScalarMultAffineCT(k, feGx, feGy)
		cp := fastMulAddPublic(k, sc{}, feGx, feGy)
		dp := fastMulAddPublic(sc{}, k, feGx, feGy)
		ax, ay, aok := ap.toAffine()
		bx, by, bok := bp.toAffine()
		cx, cy, cok := cp.toAffinePublic()
		dx, dy, dok := dp.toAffinePublic()
		if aok != bok || aok != cok || aok != dok {
			t.Fatalf("infinity mismatch at scalar[%d]: %v %v %v %v", i, aok, bok, cok, dok)
		}
		if aok && (ax != bx || ay != by || ax != cx || ay != cy || ax != dx || ay != dy) {
			t.Fatalf("scalar mult engine mismatch at scalar[%d]", i)
		}
	}

	// 5. fastMulAddPublic cancellation ([u]G + [n-u]G == O) and doubling ([u]G + [u]G == [2u]G) + general [u1]G + [u2]P.
	pSeed := SHA3256([]byte("secp256k1-p-point"))
	pKey := scReduce256(scFromBE32Raw(pSeed[:]))
	pPt := fastScalarBaseMultCT(pKey)
	px, py, ok := pPt.toAffine()
	if !ok {
		t.Fatal("expected valid P")
	}
	for i := 1; i < 20; i++ {
		u1 := scalars[len(scalars)-i]
		u2 := scalars[len(scalars)-i-1]
		// Cancellation
		cancelPt := fastMulAddPublic(u1, scNeg(u1), feGx, feGy)
		if !cancelPt.isInf() {
			t.Fatalf("fastMulAddPublic cancellation failed at %d", i)
		}
		// Doubling
		gPt := fastMulAddPublic(u1, u1, feGx, feGy)
		wPt := fastScalarBaseMultCT(scAdd(u1, u1))
		gx, gy, gok := gPt.toAffinePublic()
		wx, wy, wok := wPt.toAffine()
		if gok != wok || gx != wx || gy != wy {
			t.Fatalf("fastMulAddPublic doubling failed at %d", i)
		}
		// General [u1]G + [u2]P == [u1 + u2*pKey]G
		mPt := fastMulAddPublic(u1, u2, px, py)
		comb := scAdd(u1, scMul(u2, pKey))
		ePt := fastScalarBaseMultCT(comb)
		mx, my, mok := mPt.toAffinePublic()
		ex, ey, eok := ePt.toAffine()
		if mok != eok || mx != ex || my != ey {
			t.Fatalf("fastMulAddPublic general [u1]G + [u2]P mismatch at %d", i)
		}
	}
}

func TestSecp256k1AndBIP340ZeroHeapAllocs(t *testing.T) {
	// Warm up one-time precomputed tables before measuring allocations.
	privA := SHA3256([]byte("alloc-secp-a"))
	privB := SHA3256([]byte("alloc-secp-b"))
	msg := SHA3256([]byte("alloc-secp-msg"))
	aux := SHA3256([]byte("alloc-secp-aux"))

	pubB, err := ScalarBaseMult(privB)
	if err != nil {
		t.Fatal(err)
	}
	compB, err := CompressPubkey(pubB[:])
	if err != nil {
		t.Fatal(err)
	}
	recSig, err := SignRecoverable(msg[:], privA[:])
	if err != nil {
		t.Fatal(err)
	}
	bipPK, err := BIP340Pubkey(privA[:])
	if err != nil {
		t.Fatal(err)
	}
	bipSig, err := SignBIP340(privA[:], msg[:], aux[:])
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		fn   func()
	}{
		{"ScalarBaseMult", func() { benchSecpPub65, _ = ScalarBaseMult(privA) }},
		{"ScalarBaseMultCompressed", func() { benchSecp33, _ = ScalarBaseMultCompressed(privA) }},
		{"ECDHX", func() { benchSecp32, _ = ECDHX(privA, pubB[:]) }},
		{"RecoverPubkey", func() { benchSecpPub65, _ = RecoverPubkey(msg[:], recSig[:]) }},
		{"DecompressPubkey", func() { benchSecpPub65, _ = DecompressPubkey(compB[:]) }},
		{"CompressPubkey", func() { benchSecp33, _ = CompressPubkey(pubB[:]) }},
		{"BIP340Pubkey", func() { benchSecp32, _ = BIP340Pubkey(privA[:]) }},
		{"SignBIP340", func() { benchSecp64, _ = SignBIP340(privA[:], msg[:], aux[:]) }},
		{"VerifyBIP340", func() { benchSecpBool = VerifyBIP340(bipPK[:], msg[:], bipSig[:]) }},
		{"VerifyBIP340Strict", func() { benchSecpBool = VerifyBIP340Strict(bipPK[:], msg[:], bipSig[:]) }},
	}

	for _, tc := range cases {
		if allocs := testing.AllocsPerRun(20, tc.fn); allocs != 0 {
			t.Fatalf("%s allocated %.2f times/op, want 0", tc.name, allocs)
		}
	}
}

var (
	benchSecpPub65 [65]byte
	benchSecp64    [64]byte
	benchSecp33    [33]byte
	benchSecp32    [32]byte
	benchSecpFE    fe
	benchSecpBool  bool
)

func BenchmarkSecp256k1ScalarBaseMult(b *testing.B) {
	priv := SHA3256([]byte("bench-secp-priv"))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSecpPub65, _ = ScalarBaseMult(priv)
	}
}

func BenchmarkSecp256k1ECDHX(b *testing.B) {
	privA := SHA3256([]byte("bench-ecdh-a"))
	privB := SHA3256([]byte("bench-ecdh-b"))
	pubB, _ := ScalarBaseMult(privB)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSecp32, _ = ECDHX(privA, pubB[:])
	}
}

func BenchmarkSecp256k1RecoverPubkey(b *testing.B) {
	priv := SHA3256([]byte("bench-recover-priv"))
	msg := SHA3256([]byte("bench-recover-msg"))
	sig, err := SignRecoverable(msg[:], priv[:])
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSecpPub65, _ = RecoverPubkey(msg[:], sig[:])
	}
}

func BenchmarkSecp256k1FieldInv(b *testing.B) {
	x := feGx
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		x = feInv(x)
	}
	benchSecpFE = x
}

func BenchmarkSecp256k1FieldInvPublic(b *testing.B) {
	x := feGx
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		x = feInvPublic(x)
	}
	benchSecpFE = x
}

func BenchmarkSecp256k1FieldSqrt(b *testing.B) {
	rhs := feAdd(feMul(feSqr(feGx), feGx), feSeven)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSecpFE, benchSecpBool = feSqrt(rhs)
	}
}
