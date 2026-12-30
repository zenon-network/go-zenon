package crypto

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestBIP340ChallengeTagConstant(t *testing.T) {
	t.Parallel()

	// Verify against spec/03 §1.4.5 exact constant.
	const want = "7bb52d7a9fef58323eb1bf7a407db382d2f3f2d81bb1224f49fe518f6d48d37c"
	if got := hex.EncodeToString(bip340TagChallenge[:]); got != want {
		t.Fatalf("BIP0340/challenge tag hash = %s, want %s", got, want)
	}
}

func TestBIP340OfficialVectors(t *testing.T) {
	t.Parallel()

	// All 15 official 32-byte BIP-340 test vectors (indices 0..14) from bitcoin/bips/bip-0340/test-vectors.csv.
	vectors := []struct {
		index   int
		seckey  string
		pubkey  string
		auxRand string
		msg     string
		sig     string
		valid   bool
		comment string
	}{
		{
			index:   0,
			seckey:  "0000000000000000000000000000000000000000000000000000000000000003",
			pubkey:  "F9308A019258C31049344F85F89D5229B531C845836F99B08601F113BCE036F9",
			auxRand: "0000000000000000000000000000000000000000000000000000000000000000",
			msg:     "0000000000000000000000000000000000000000000000000000000000000000",
			sig:     "E907831F80848D1069A5371B402410364BDF1C5F8307B0084C55F1CE2DCA821525F66A4A85EA8B71E482A74F382D2CE5EBEEE8FDB2172F477DF4900D310536C0",
			valid:   true,
		},
		{
			index:   1,
			seckey:  "B7E151628AED2A6ABF7158809CF4F3C762E7160F38B4DA56A784D9045190CFEF",
			pubkey:  "DFF1D77F2A671C5F36183726DB2341BE58FEAE1DA2DECED843240F7B502BA659",
			auxRand: "0000000000000000000000000000000000000000000000000000000000000001",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "6896BD60EEAE296DB48A229FF71DFE071BDE413E6D43F917DC8DCF8C78DE33418906D11AC976ABCCB20B091292BFF4EA897EFCB639EA871CFA95F6DE339E4B0A",
			valid:   true,
		},
		{
			index:   2,
			seckey:  "C90FDAA22168C234C4C6628B80DC1CD129024E088A67CC74020BBEA63B14E5C9",
			pubkey:  "DD308AFEC5777E13121FA72B9CC1B7CC0139715309B086C960E18FD969774EB8",
			auxRand: "C87AA53824B4D7AE2EB035A2B5BBBCCC080E76CDC6D1692C4B0B62D798E6D906",
			msg:     "7E2D58D8B3BCDF1ABADEC7829054F90DDA9805AAB56C77333024B9D0A508B75C",
			sig:     "5831AAEED7B44BB74E5EAB94BA9D4294C49BCF2A60728D8B4C200F50DD313C1BAB745879A5AD954A72C45A91C3A51D3C7ADEA98D82F8481E0E1E03674A6F3FB7",
			valid:   true,
		},
		{
			index:   3,
			seckey:  "0B432B2677937381AEF05BB02A66ECD012773062CF3FA2549E44F58ED2401710",
			pubkey:  "25D1DFF95105F5253C4022F628A996AD3A0D95FBF21D468A1B33F8C160D8F517",
			auxRand: "FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF",
			msg:     "FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF",
			sig:     "7EB0509757E246F19449885651611CB965ECC1A187DD51B64FDA1EDC9637D5EC97582B9CB13DB3933705B32BA982AF5AF25FD78881EBB32771FC5922EFC66EA3",
			valid:   true,
			comment: "fails if msg reduced mod p or n",
		},
		{
			index:  4,
			pubkey: "D69C3509BB99E412E68B0FE8544E72837DFA30746D8BE2AA65975F29D22DC7B9",
			msg:    "4DF3C3F68FCC83B27E9D42C90431A72499F17875C81A599B566C9889B9696703",
			sig:    "00000000000000000000003B78CE563F89A0ED9414F5AA28AD0D96D6795F9C6376AFB1548AF603B3EB45C9F8207DEE1060CB71C04E80F593060B07D28308D7F4",
			valid:  true,
		},
		{
			index:   5,
			pubkey:  "EEFDEA4CDB677750A420FEE807EACF21EB9898AE79B9768766E4FAA04A2D4A34",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "6CFF5C3BA86C69EA4B7376F31A9BCB4F74C1976089B2D9963DA2E5543E17776969E89B4C5564D00349106B8497785DD7D1D713A8AE82B32FA79D5F7FC407D39B",
			valid:   false,
			comment: "pubkey not on curve",
		},
		{
			index:   6,
			pubkey:  "DFF1D77F2A671C5F36183726DB2341BE58FEAE1DA2DECED843240F7B502BA659",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "FFF97BD5755EEEA420453A14355235D382F6472F8568A18B2F057A14602975563CC27944640AC607CD107AE10923D9EF7A73C643E166BE5EBEAFA34B1AC553E2",
			valid:   false,
			comment: "has_even_y(R) is false",
		},
		{
			index:   7,
			pubkey:  "DFF1D77F2A671C5F36183726DB2341BE58FEAE1DA2DECED843240F7B502BA659",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "1FA62E331EDBC21C394792D2AB1100A7B432B013DF3F6FF4F99FCB33E0E1515F28890B3EDB6E7189B630448B515CE4F8622A954CFE545735AAEA5134FCCDB2BD",
			valid:   false,
			comment: "negated message",
		},
		{
			index:   8,
			pubkey:  "DFF1D77F2A671C5F36183726DB2341BE58FEAE1DA2DECED843240F7B502BA659",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "6CFF5C3BA86C69EA4B7376F31A9BCB4F74C1976089B2D9963DA2E5543E177769961764B3AA9B2FFCB6EF947B6887A226E8D7C93E00C5ED0C1834FF0D0C2E6DA6",
			valid:   false,
			comment: "negated s",
		},
		{
			index:   9,
			pubkey:  "DFF1D77F2A671C5F36183726DB2341BE58FEAE1DA2DECED843240F7B502BA659",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "0000000000000000000000000000000000000000000000000000000000000000123DDA8328AF9C23A94C1FEECFD123BA4FB73476F0D594DCB65C6425BD186051",
			valid:   false,
			comment: "sG - eP is infinite (r=0)",
		},
		{
			index:   10,
			pubkey:  "DFF1D77F2A671C5F36183726DB2341BE58FEAE1DA2DECED843240F7B502BA659",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "00000000000000000000000000000000000000000000000000000000000000017615FBAF5AE28864013C099742DEADB4DBA87F11AC6754F93780D5A1837CF197",
			valid:   false,
			comment: "sG - eP is infinite (r=1)",
		},
		{
			index:   11,
			pubkey:  "DFF1D77F2A671C5F36183726DB2341BE58FEAE1DA2DECED843240F7B502BA659",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "4A298DACAE57395A15D0795DDBFD1DCB564DA82B0F269BC70A74F8220429BA1D69E89B4C5564D00349106B8497785DD7D1D713A8AE82B32FA79D5F7FC407D39B",
			valid:   false,
			comment: "r not on curve",
		},
		{
			index:   12,
			pubkey:  "DFF1D77F2A671C5F36183726DB2341BE58FEAE1DA2DECED843240F7B502BA659",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEFFFFFC2F69E89B4C5564D00349106B8497785DD7D1D713A8AE82B32FA79D5F7FC407D39B",
			valid:   false,
			comment: "r == p",
		},
		{
			index:   13,
			pubkey:  "DFF1D77F2A671C5F36183726DB2341BE58FEAE1DA2DECED843240F7B502BA659",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "6CFF5C3BA86C69EA4B7376F31A9BCB4F74C1976089B2D9963DA2E5543E177769FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364141",
			valid:   false,
			comment: "s == n",
		},
		{
			index:   14,
			pubkey:  "FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEFFFFFC30",
			msg:     "243F6A8885A308D313198A2E03707344A4093822299F31D0082EFA98EC4E6C89",
			sig:     "6CFF5C3BA86C69EA4B7376F31A9BCB4F74C1976089B2D9963DA2E5543E17776969E89B4C5564D00349106B8497785DD7D1D713A8AE82B32FA79D5F7FC407D39B",
			valid:   false,
			comment: "pubkey > p",
		},
	}

	for _, tc := range vectors {
		pk, _ := hex.DecodeString(tc.pubkey)
		msg, _ := hex.DecodeString(tc.msg)
		sig, _ := hex.DecodeString(tc.sig)

		if got := VerifyBIP340(pk, msg, sig); got != tc.valid {
			t.Fatalf("vector %d (%s): VerifyBIP340 = %v, want %v", tc.index, tc.comment, got, tc.valid)
		}
		if got := VerifyBIP340Strict(pk, msg, sig); got != tc.valid {
			t.Fatalf("vector %d (%s): VerifyBIP340Strict = %v, want %v", tc.index, tc.comment, got, tc.valid)
		}

		if tc.seckey != "" {
			sk, _ := hex.DecodeString(tc.seckey)
			aux, _ := hex.DecodeString(tc.auxRand)

			gotPK, err := BIP340Pubkey(sk)
			if err != nil {
				t.Fatalf("vector %d BIP340Pubkey: %v", tc.index, err)
			}
			if hex.EncodeToString(gotPK[:]) != hex.EncodeToString(pk) {
				t.Fatalf("vector %d pubkey = %x, want %x", tc.index, gotPK, pk)
			}

			gotSig, err := SignBIP340(sk, msg, aux)
			if err != nil {
				t.Fatalf("vector %d SignBIP340: %v", tc.index, err)
			}
			if hex.EncodeToString(gotSig[:]) != hex.EncodeToString(sig) {
				t.Fatalf("vector %d sig = %x, want %x", tc.index, gotSig, sig)
			}
		}
	}
}

func TestBIP340RawDigestNoDoubleHashAndLiftX(t *testing.T) {
	t.Parallel()

	sk := SHA3256([]byte("ptlc-bip340-sk"))
	aux := SHA3256([]byte("ptlc-bip340-aux"))
	rawMsg32 := SHA3256([]byte("zenon-ptlc-unlock:v1"), []byte("payload"))

	pk, err := BIP340Pubkey(sk[:])
	if err != nil {
		t.Fatal(err)
	}
	x, y, err := LiftX(pk[:])
	if err != nil {
		t.Fatalf("LiftX valid pk: %v", err)
	}
	if x != pk || y[31]&1 != 0 {
		t.Fatalf("LiftX did not return matching X and even Y")
	}

	sig, err := SignBIP340(sk[:], rawMsg32[:], aux[:])
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyBIP340(pk[:], rawMsg32[:], sig[:]) {
		t.Fatal("VerifyBIP340 rejected valid raw 32-byte digest signature")
	}

	// Double-hashing msg32 with SHA-256 MUST fail verification (proving raw msg32 is used directly).
	doubleHashed := sha256.Sum256(rawMsg32[:])
	if VerifyBIP340(pk[:], doubleHashed[:], sig[:]) {
		t.Fatal("VerifyBIP340 unexpectedly accepted SHA-256(msg32)")
	}

	// LiftX rejects x == 0, x == p, wrong length.
	var zero [32]byte
	if _, _, err := LiftX(zero[:]); err != ErrInvalidBIP340Pubkey {
		t.Fatalf("LiftX(0) err = %v", err)
	}
	pBytes := feP.toBE32()
	if _, _, err := LiftX(pBytes[:]); err != ErrInvalidBIP340Pubkey {
		t.Fatalf("LiftX(p) err = %v", err)
	}
	if _, _, err := LiftX(zero[:31]); err != ErrInvalidBIP340Pubkey {
		t.Fatalf("LiftX(len=31) err = %v", err)
	}
	if VerifyBIP340(pk[:], rawMsg32[:31], sig[:]) {
		t.Fatal("VerifyBIP340 accepted 31-byte message")
	}
}

func TestBIP340ChallengeModNParity(t *testing.T) {
	t.Parallel()

	// Construct P = d*G and R = k*G with even Y coordinates, and challenge = secp256k1.N + 1
	// (so challenge >= N, and challenge mod N == 1).
	var dBytes [32]byte
	dBytes[31] = 3
	d, _ := scFromBE32Strict(dBytes[:])
	ptP := fastScalarBaseMultCT(d)
	px, py, _ := ptP.toAffine()
	if py.isOdd() {
		d = scNeg(d)
		ptP = fastScalarBaseMultCT(d)
		px, _, _ = ptP.toAffine()
	}
	pk := px.toBE32()

	var kBytes [32]byte
	kBytes[31] = 7
	k, _ := scFromBE32Strict(kBytes[:])
	ptR := fastScalarBaseMultCT(k)
	rx, ry, _ := ptR.toAffine()
	if ry.isOdd() {
		k = scNeg(k)
		ptR = fastScalarBaseMultCT(k)
		rx, _, _ = ptR.toAffine()
	}

	nPlusOneBytes, err := hex.DecodeString("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364142")
	if err != nil {
		t.Fatal(err)
	}
	var chalHash [32]byte
	copy(chalHash[:], nPlusOneBytes)
	e := scReduce256(scFromBE32Raw(chalHash[:]))
	s := scAdd(k, scMul(e, d))
	sBytes := s.toBE32()
	rBytes := rx.toBE32()

	var sig [64]byte
	copy(sig[0:32], rBytes[:])
	copy(sig[32:64], sBytes[:])

	if VerifyBIP340WithChallenge(pk[:], sig[:], chalHash, false) {
		t.Fatal("pre-spork VerifyBIP340WithChallenge(strictModN=false) accepted challenge >= N")
	}
	if !VerifyBIP340WithChallenge(pk[:], sig[:], chalHash, true) {
		t.Fatal("post-spork VerifyBIP340WithChallenge(strictModN=true) rejected valid challenge >= N")
	}
}

var benchBIP340Bool bool

func BenchmarkBIP340Verify(b *testing.B) {
	sk := SHA3256([]byte("bench-bip340-sk"))
	aux := SHA3256([]byte("bench-bip340-aux"))
	msg := SHA3256([]byte("bench-bip340-msg"))
	pk, err := BIP340Pubkey(sk[:])
	if err != nil {
		b.Fatal(err)
	}
	sig, err := SignBIP340(sk[:], msg[:], aux[:])
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchBIP340Bool = VerifyBIP340(pk[:], msg[:], sig[:])
	}
}
