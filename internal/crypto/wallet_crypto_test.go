package crypto

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"math"
	"strings"
	"testing"
)

func TestPBKDF2SHA512MultiBlock(t *testing.T) {
	t.Parallel()

	// Cross-check PBKDF2SHA512 directly against stdlib crypto/pbkdf2.Key across
	// single-block, multi-block, empty, and >128-byte (HMAC-hashed) passwords.
	cases := []struct {
		name     string
		password []byte
		salt     []byte
		iter     int
		keyLen   int
	}{
		{"empty_pw_salt", nil, nil, 1, 32},
		{"short_1B", []byte("pw"), []byte("salt"), 2, 1},
		{"exact_64B", []byte("password"), []byte("salt"), 2, 64},
		{"boundary_63B", []byte("password"), []byte("salt"), 3, 63},
		{"boundary_65B", []byte("password"), []byte("salt"), 3, 65},
		{"multi_100B", []byte("password"), []byte("salt"), 2, 100},
		{"multi_129B", []byte("password"), []byte("salt"), 4, 129},
		{"long_pw_gt_block", bytes.Repeat([]byte("a"), 200), []byte("mnemonicTREZOR"), 16, 64},
		{"bip39_2048", []byte("abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"), []byte("mnemonicTREZOR"), 2048, 64},
	}
	for _, tc := range cases {
		got := PBKDF2SHA512(tc.password, tc.salt, tc.iter, tc.keyLen)
		want, err := pbkdf2.Key(sha512.New, string(tc.password), tc.salt, tc.iter, tc.keyLen)
		if err != nil {
			t.Fatalf("%s: stdlib pbkdf2.Key: %v", tc.name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: PBKDF2SHA512 = %x, want %x", tc.name, got, want)
		}
	}

	// Verify multi-block prefix consistency and invalid-parameter guards (no panic).
	dk1 := PBKDF2SHA512([]byte("password"), []byte("salt"), 2, 100)
	dk2 := PBKDF2SHA512([]byte("password"), []byte("salt"), 2, 64)
	if len(dk1) != 100 || !bytes.Equal(dk1[:64], dk2) {
		t.Fatal("PBKDF2SHA512 prefix mismatch across keyLen=100 vs keyLen=64")
	}
	if PBKDF2SHA512([]byte("p"), []byte("s"), 0, 32) != nil {
		t.Fatal("expected nil for iter=0")
	}
	if PBKDF2SHA512([]byte("p"), []byte("s"), -1, 32) != nil {
		t.Fatal("expected nil for iter<0")
	}
	if PBKDF2SHA512([]byte("p"), []byte("s"), 1, 0) != nil {
		t.Fatal("expected nil for keyLen=0")
	}
	if PBKDF2SHA512([]byte("p"), []byte("s"), 1, -1) != nil {
		t.Fatal("expected nil for keyLen<0")
	}
	if PBKDF2SHA512([]byte("p"), []byte("s"), 1, math.MaxInt) != nil {
		t.Fatal("expected nil for keyLen=math.MaxInt")
	}
}

func TestSLIP0010OfficialEd25519Vectors(t *testing.T) {
	t.Parallel()

	type chainVec struct {
		path      string
		chainCode string
		priv      string
		pub       string // SLIP-0010 encodes Ed25519 pubkey as 0x00 || pub32
	}

	suites := []struct {
		name   string
		seed   string
		chains []chainVec
	}{
		{
			name: "Vector1",
			seed: "000102030405060708090a0b0c0d0e0f",
			chains: []chainVec{
				{"m", "90046a93de5380a72b5e45010748567d5ea02bbf6522f979e05c0d8d8ca9fffb", "2b4be7f19ee27bbf30c667b642d5f4aa69fd169872f8fc3059c08ebae2eb19e7", "00a4b2856bfec510abab89753fac1ac0e1112364e7d250545963f135f2a33188ed"},
				{"m/0'", "8b59aa11380b624e81507a27fedda59fea6d0b779a778918a2fd3590e16e9c69", "68e0fe46dfb67e368c75379acec591dad19df3cde26e63b93a8e704f1dade7a3", "008c8a13df77a28f3445213a0f432fde644acaa215fc72dcdf300d5efaa85d350c"},
				{"m/0'/1'", "a320425f77d1b5c2505a6b1b27382b37368ee640e3557c315416801243552f14", "b1d0bad404bf35da785a64ca1ac54b2617211d2777696fbffaf208f746ae84f2", "001932a5270f335bed617d5b935c80aedb1a35bd9fc1e31acafd5372c30f5c1187"},
				{"m/0'/1'/2'", "2e69929e00b5ab250f49c3fb1c12f252de4fed2c1db88387094a0f8c4c9ccd6c", "92a5b23c0b8a99e37d07df3fb9966917f5d06e02ddbd909c7e184371463e9fc9", "00ae98736566d30ed0e9d2f4486a64bc95740d89c7db33f52121f8ea8f76ff0fc1"},
				{"m/0'/1'/2'/2'", "8f6d87f93d750e0efccda017d662a1b31a266e4a6f5993b15f5c1f07f74dd5cc", "30d1dc7e5fc04c31219ab25a27ae00b50f6fd66622f6e9c913253d6511d1e662", "008abae2d66361c879b900d204ad2cc4984fa2aa344dd7ddc46007329ac76c429c"},
				{"m/0'/1'/2'/2'/1000000000'", "68789923a0cac2cd5a29172a475fe9e0fb14cd6adb5ad98a3fa70333e7afa230", "8f94d394a8e8fd6b1bc2f3f49f5c47e385281d5c17e65324b0f62483e37e8793", "003c24da049451555d51a7014a37337aa4e12d41e485abccfa46b47dfb2af54b7a"},
			},
		},
		{
			name: "Vector2",
			seed: "fffcf9f6f3f0edeae7e4e1dedbd8d5d2cfccc9c6c3c0bdbab7b4b1aeaba8a5a29f9c999693908d8a8784817e7b7875726f6c696663605d5a5754514e4b484542",
			chains: []chainVec{
				{"m", "ef70a74db9c3a5af931b5fe73ed8e1a53464133654fd55e7a66f8570b8e33c3b", "171cb88b1b3c1db25add599712e36245d75bc65a1a5c9e18d76f9f2b1eab4012", "008fe9693f8fa62a4305a140b9764c5ee01e455963744fe18204b4fb948249308a"},
				{"m/0'", "0b78a3226f915c082bf118f83618a618ab6dec793752624cbeb622acb562862d", "1559eb2bbec5790b0c65d8693e4d0875b1747f4970ae8b650486ed7470845635", "0086fab68dcb57aa196c77c5f264f215a112c22a912c10d123b0d03c3c28ef1037"},
				{"m/0'/2147483647'", "138f0b2551bcafeca6ff2aa88ba8ed0ed8de070841f0c4ef0165df8181eaad7f", "ea4f5bfe8694d8bb74b7b59404632fd5968b774ed545e810de9c32a4fb4192f4", "005ba3b9ac6e90e83effcd25ac4e58a1365a9e35a3d3ae5eb07b9e4d90bcf7506d"},
				{"m/0'/2147483647'/1'", "73bd9fff1cfbde33a1b846c27085f711c0fe2d66fd32e139d3ebc28e5a4a6b90", "3757c7577170179c7868353ada796c839135b3d30554bbb74a4b1e4a5a58505c", "002e66aa57069c86cc18249aecf5cb5a9cebbfd6fadeab056254763874a9352b45"},
				{"m/0'/2147483647'/1'/2147483646'", "0902fe8a29f9140480a00ef244bd183e8a13288e4412d8389d140aac1794825a", "5837736c89570de861ebc173b1086da4f505d4adb387c6a1b1342d5e4ac9ec72", "00e33c0f7d81d843c572275f287498e8d408654fdf0d1e065b84e2e6f157aab09b"},
				{"m/0'/2147483647'/1'/2147483646'/2'", "5d70af781f3a37b829f0d060924d5e960bdc02e85423494afc0b1a41bbe196d4", "551d333177df541ad876a60ea71f00447931c0a9da16f227c11ea080d7391b8d", "0047150c75db263559a70d5778bf36abbab30fb061ad69f69ece61a72b0cfa4fc0"},
			},
		},
	}

	for _, suite := range suites {
		seed, _ := hex.DecodeString(suite.seed)
		for _, tc := range suite.chains {
			k, err := DeriveSLIP0010Path(seed, tc.path)
			if err != nil {
				t.Fatalf("%s %s: %v", suite.name, tc.path, err)
			}
			if got := hex.EncodeToString(k.ChainCode[:]); got != tc.chainCode {
				t.Fatalf("%s %s chainCode = %s, want %s", suite.name, tc.path, got, tc.chainCode)
			}
			if got := hex.EncodeToString(k.Key[:]); got != tc.priv {
				t.Fatalf("%s %s priv = %s, want %s", suite.name, tc.path, got, tc.priv)
			}
			pub, _ := k.Ed25519KeyPair()
			slipPub := append([]byte{0x00}, pub...)
			if got := hex.EncodeToString(slipPub); got != tc.pub {
				t.Fatalf("%s %s pub = %s, want %s", suite.name, tc.path, got, tc.pub)
			}
		}
	}

	// Verify DeriveZenonKey matches m/44'/73404'/i' and non-hardened is rejected.
	seed, _ := hex.DecodeString("000102030405060708090a0b0c0d0e0f")
	z0, err := DeriveZenonKey(seed, 0)
	if err != nil {
		t.Fatal(err)
	}
	z0Path, err := DeriveSLIP0010Path(seed, "m/44'/73404'/0'")
	if err != nil {
		t.Fatal(err)
	}
	if z0 != z0Path {
		t.Fatal("DeriveZenonKey(seed, 0) != DeriveSLIP0010Path(\"m/44'/73404'/0'\")")
	}
	if _, err := DeriveSLIP0010Path(seed, "m/44'/73404'/0"); err != ErrSLIP0010NonHardened {
		t.Fatalf("non-hardened path err = %v", err)
	}
	z0.Zeroize()
	if z0 != (SLIP0010Key{}) {
		t.Fatal("Zeroize did not clear SLIP0010Key")
	}
}

func TestBIP39WordlistChecksumAndVectors(t *testing.T) {
	t.Parallel()

	// Cryptographically verify embedded 2048-word BIP-39 English wordlist matches official SHA-256.
	wl := BIP39WordList()
	rawList := strings.Join(wl[:], "\n") + "\n"
	sum := sha256.Sum256([]byte(rawList))
	const wantWordlistSHA256 = "2f5eed53a4727b4bf8880d8f3f199efc90e58503646d9ff8eff3a2ed3b24dbda"
	if got := hex.EncodeToString(sum[:]); got != wantWordlistSHA256 {
		t.Fatalf("BIP-39 wordlist SHA-256 = %s, want %s", got, wantWordlistSHA256)
	}

	// Verify BIP39Word and BIP39WordIndex on every word.
	for i := 0; i < BIP39WordCount; i++ {
		w, ok := BIP39Word(i)
		if !ok {
			t.Fatalf("BIP39Word(%d) failed", i)
		}
		idx, ok := BIP39WordIndex(w)
		if !ok || idx != i {
			t.Fatalf("BIP39WordIndex(%q) = (%d, %v), want (%d, true)", w, idx, ok, i)
		}
	}

	// Official BIP-39 test vectors (with passphrase "TREZOR").
	vectors := []struct {
		entropy  string
		mnemonic string
		seed     string
	}{
		{
			entropy:  "00000000000000000000000000000000",
			mnemonic: "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about",
			seed:     "c55257c360c07c72029aebc1b53c05ed0362ada38ead3e3e9efa3708e53495531f09a6987599d18264c1e1c92f2cf141630c7a3c4ab7c81b2f001698e7463b04",
		},
		{
			entropy:  "7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f",
			mnemonic: "legal winner thank year wave sausage worth useful legal winner thank yellow",
			seed:     "2e8905819b8723fe2c1d161860e5ee1830318dbf49a83bd451cfb8440c28bd6fa457fe1296106559a3c80937a1c1069be3a3a5bd381ee6260e8d9739fce1f607",
		},
		{
			entropy:  "ffffffffffffffffffffffffffffffff",
			mnemonic: "zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo wrong",
			seed:     "ac27495480225222079d7be181583751e86f571027b0497b5b5d11218e0a8a13332572917f0f8e5a589620c6f15b11c61dee327651a14c34e18231052e48c069",
		},
		{
			entropy:  "000000000000000000000000000000000000000000000000",
			mnemonic: "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon agent",
			seed:     "035895f2f481b1b0f01fcf8c289c794660b289981a78f8106447707fdd9666ca06da5a9a565181599b79f53b844d8a71dd9f439c52a3d7b3e8a79c906ac845fa",
		},
		{
			entropy:  "0000000000000000000000000000000000000000000000000000000000000000",
			mnemonic: "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon art",
			seed:     "bda85446c68413707090a52022edd26a1c9462295029f2e60cd7c4f2bbd3097170af7a4d73245cafa9c3cca8d561a7c3de6f5d4a10be8ed2a5e608d68f92fcc8",
		},
		{
			entropy:  "7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f",
			mnemonic: "legal winner thank year wave sausage worth useful legal winner thank year wave sausage worth useful legal winner thank year wave sausage worth title",
			seed:     "bc09fca1804f7e69da93c2f2028eb238c227f2e9dda30cd63699232578480a4021b146ad717fbb7e451ce9eb835f43620bf5c514db0f8add49f5d121449d3e87",
		},
	}

	for _, tc := range vectors {
		ent, _ := hex.DecodeString(tc.entropy)
		gotMnem, err := EntropyToMnemonic(ent)
		if err != nil {
			t.Fatalf("EntropyToMnemonic(%s): %v", tc.entropy, err)
		}
		if gotMnem != tc.mnemonic {
			t.Fatalf("mnemonic = %q, want %q", gotMnem, tc.mnemonic)
		}
		if !ValidateMnemonic(gotMnem) {
			t.Fatalf("ValidateMnemonic rejected %q", gotMnem)
		}
		backEnt, err := MnemonicToEntropy(gotMnem)
		if err != nil || !bytes.Equal(backEnt, ent) {
			t.Fatalf("MnemonicToEntropy round-trip failed: err=%v", err)
		}
		gotSeed := MnemonicToSeed(gotMnem, "TREZOR")
		if hex.EncodeToString(gotSeed) != tc.seed {
			t.Fatalf("seed = %x, want %s", gotSeed, tc.seed)
		}

		// P0-07: mutable byte-slice BIP-39 APIs match string APIs byte-for-byte.
		gotMnemBytes, err := EntropyToMnemonicBytes(ent)
		if err != nil || string(gotMnemBytes) != tc.mnemonic {
			t.Fatalf("EntropyToMnemonicBytes(%s) = (%q, %v), want %q", tc.entropy, gotMnemBytes, err, tc.mnemonic)
		}
		if !ValidateMnemonicBytes(gotMnemBytes) {
			t.Fatalf("ValidateMnemonicBytes rejected %q", gotMnemBytes)
		}
		backEntBytes, err := MnemonicBytesToEntropy(gotMnemBytes)
		if err != nil || !bytes.Equal(backEntBytes, ent) {
			t.Fatalf("MnemonicBytesToEntropy round-trip failed: err=%v", err)
		}
		gotSeedBytes := MnemonicBytesToSeed(gotMnemBytes, []byte("TREZOR"))
		if hex.EncodeToString(gotSeedBytes) != tc.seed {
			t.Fatalf("MnemonicBytesToSeed = %x, want %s", gotSeedBytes, tc.seed)
		}
		clear(gotMnemBytes)
		clear(backEntBytes)
	}

	// Verify all 5 valid BIP-39 entropy sizes (16, 20, 24, 28, 32 bytes -> 12, 15, 18, 21, 24 words).
	for _, entLen := range []int{16, 20, 24, 28, 32} {
		ent := make([]byte, entLen)
		for i := range ent {
			ent[i] = byte(i*13 + entLen)
		}
		mnemBytes, err := EntropyToMnemonicBytes(ent)
		if err != nil {
			t.Fatalf("EntropyToMnemonicBytes(len=%d): %v", entLen, err)
		}
		wantWords := (entLen*8 + entLen/4) / 11
		if gotWords := len(bytes.Fields(mnemBytes)); gotWords != wantWords {
			t.Fatalf("len=%d produced %d words, want %d", entLen, gotWords, wantWords)
		}
		back, err := MnemonicBytesToEntropy(mnemBytes)
		if err != nil || !bytes.Equal(back, ent) {
			t.Fatalf("len=%d MnemonicBytesToEntropy round-trip failed: err=%v", entLen, err)
		}
		clear(mnemBytes)
		clear(back)
	}

	// Verify Zenon devnet 24-word mnemonic from spec/08 §4.2.
	const devnetMnemonic = "abstract affair idle position alien fluid board ordinary exist afraid chapter wood wood guide sun walnut crew perfect place firm poverty model side million"
	if !ValidateMnemonic(devnetMnemonic) {
		t.Fatal("Zenon devnet mnemonic failed ValidateMnemonic")
	}
	devEnt, err := MnemonicToEntropy(devnetMnemonic)
	if err != nil || len(devEnt) != 32 {
		t.Fatalf("Zenon devnet MnemonicToEntropy: len=%d err=%v", len(devEnt), err)
	}
	devRoundtrip, err := EntropyToMnemonic(devEnt)
	if err != nil || devRoundtrip != devnetMnemonic {
		t.Fatalf("Zenon devnet round-trip mismatch")
	}

	// Error cases
	if _, err := EntropyToMnemonic(make([]byte, 15)); err != ErrInvalidBIP39Entropy {
		t.Fatalf("bad entropy len err = %v", err)
	}
	if _, err := MnemonicToEntropy("abandon abandon"); err != ErrInvalidBIP39Mnemonic {
		t.Fatalf("bad word count err = %v", err)
	}
	if _, err := MnemonicToEntropy("abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon notaword"); err != ErrInvalidBIP39Word {
		t.Fatalf("unknown word err = %v", err)
	}
	if _, err := MnemonicToEntropy("abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon"); err != ErrInvalidBIP39Checksum {
		t.Fatalf("bad checksum err = %v", err)
	}
}
