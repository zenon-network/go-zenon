package types

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
)

func TestHashParseMarshalAndCompare(t *testing.T) {
	t.Parallel()

	if !ZeroHash.IsZero() {
		t.Fatal("ZeroHash.IsZero() must be true")
	}
	if got := ZeroHash.String(); got != strings.Repeat("00", 32) {
		t.Fatalf("ZeroHash.String() = %q", got)
	}

	const emptySHA3 = "a7ffc6f8bf1ed76651c14756a061d662f580ff4de43b49fa82d80a4b80f8434a"
	h := NewHash()
	if h.String() != emptySHA3 {
		t.Fatalf("NewHash() = %s, want %s", h.String(), emptySHA3)
	}
	if h.IsZero() {
		t.Fatal("non-zero hash reported IsZero()")
	}

	// ParseHash and HexToHash (lowercase and uppercase, no 0x prefix).
	p1, err := ParseHash(emptySHA3)
	if err != nil || p1 != h {
		t.Fatalf("ParseHash(lower) = (%v, %v)", p1, err)
	}
	p2, err := HexToHash(strings.ToUpper(emptySHA3))
	if err != nil || p2 != h {
		t.Fatalf("HexToHash(upper) = (%v, %v)", p2, err)
	}

	// Reject 0x prefix, wrong length, invalid hex.
	for _, bad := range []string{
		"",
		"0x" + emptySHA3,
		"0x" + emptySHA3[:62],
		emptySHA3[:63],
		emptySHA3 + "00",
		"zz" + emptySHA3[2:],
	} {
		if _, err := ParseHash(bad); err != ErrInvalidHashHex {
			t.Fatalf("ParseHash(%q) err = %v, want %v", bad, err, ErrInvalidHashHex)
		}
	}

	// Bytes() returns a defensive copy; BytesToHash validates length.
	b := h.Bytes()
	b[0] ^= 0xff
	if h[0] == b[0] {
		t.Fatal("mutating Hash.Bytes() mutated Hash")
	}
	back, err := BytesToHash(h[:])
	if err != nil || back != h {
		t.Fatalf("BytesToHash failed: %v", err)
	}
	if _, err := BytesToHash(make([]byte, 31)); err != ErrInvalidHashLength {
		t.Fatalf("BytesToHash(31) err = %v", err)
	}

	// Cmp ordering
	var lo, hi Hash
	lo[31] = 1
	hi[0] = 1
	if lo.Cmp(hi) >= 0 || hi.Cmp(lo) <= 0 || lo.Cmp(lo) != 0 {
		t.Fatal("Hash.Cmp ordering failed")
	}

	// Text and JSON round-trip (including map[Hash]int JSON keys and null).
	txt, err := h.MarshalText()
	if err != nil || string(txt) != emptySHA3 {
		t.Fatalf("MarshalText = (%q, %v)", txt, err)
	}
	var fromTxt Hash
	if err := fromTxt.UnmarshalText(txt); err != nil || fromTxt != h {
		t.Fatalf("UnmarshalText = (%v, %v)", fromTxt, err)
	}
	if err := fromTxt.UnmarshalText([]byte("bad")); err != ErrInvalidHashHex {
		t.Fatalf("UnmarshalText(bad) err = %v", err)
	}

	jb, err := json.Marshal(h)
	if err != nil || string(jb) != `"`+emptySHA3+`"` {
		t.Fatalf("MarshalJSON = (%s, %v)", jb, err)
	}
	var fromJSON Hash
	if err := json.Unmarshal(jb, &fromJSON); err != nil || fromJSON != h {
		t.Fatalf("UnmarshalJSON = (%v, %v)", fromJSON, err)
	}
	if err := json.Unmarshal([]byte("null"), &fromJSON); err != nil || fromJSON != h {
		t.Fatalf("UnmarshalJSON(null) should be no-op: err=%v val=%v", err, fromJSON)
	}
	if err := json.Unmarshal([]byte("123"), &fromJSON); err == nil {
		t.Fatal("UnmarshalJSON(123) should fail")
	}

	m := map[Hash]int{h: 7}
	mb, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("map[Hash]int Marshal: %v", err)
	}
	var mOut map[Hash]int
	if err := json.Unmarshal(mb, &mOut); err != nil || mOut[h] != 7 {
		t.Fatalf("map[Hash]int round-trip failed: err=%v out=%v", err, mOut)
	}
}

func TestAddressConstantsAndSpecVectors(t *testing.T) {
	t.Parallel()

	// Every single constant from spec/03 §2.3 plus Alphanet DefaultSporkAddress.
	vectors := []struct {
		name     string
		addr     Address
		bech32   string
		rawHex   string
		embedded bool
	}{
		{"ZeroAddress", ZeroAddress, "z1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqsggv2f", "0000000000000000000000000000000000000000", false},
		{"PlasmaContract", PlasmaContract, "z1qxemdeddedxplasmaxxxxxxxxxxxxxxxxsctrp", "01b3b6e5adcb4c1ff61be98c6318c6318c6318c6", true},
		{"PillarContract", PillarContract, "z1qxemdeddedxpyllarxxxxxxxxxxxxxxxsy3fmg", "01b3b6e5adcb4c127ffd198c6318c6318c6318c6", true},
		{"TokenContract", TokenContract, "z1qxemdeddedxt0kenxxxxxxxxxxxxxxxxh9amk0", "01b3b6e5adcb4cb7db33318c6318c6318c6318c6", true},
		{"SentinelContract", SentinelContract, "z1qxemdeddedxsentynelxxxxxxxxxxxxxwy0r2r", "01b3b6e5adcb4d0ccd649e7e6318c6318c6318c6", true},
		{"SwapContract", SwapContract, "z1qxemdeddedxswapxxxxxxxxxxxxxxxxxxl4yww", "01b3b6e5adcb4d077426318c6318c6318c6318c6", true},
		{"StakeContract", StakeContract, "z1qxemdeddedxstakexxxxxxxxxxxxxxxxjv8v62", "01b3b6e5adcb4d05f6d9318c6318c6318c6318c6", true},
		{"SporkContract", SporkContract, "z1qxemdeddedxsp0rkxxxxxxxxxxxxxxxx956u48", "01b3b6e5adcb4d00bc76318c6318c6318c6318c6", true},
		{"LiquidityContract", LiquidityContract, "z1qxemdeddedxlyquydytyxxxxxxxxxxxxflaaae", "01b3b6e5adcb4df2038469164318c6318c6318c6", true},
		{"AcceleratorContract", AcceleratorContract, "z1qxemdeddedxaccelerat0rxxxxxxxxxxp4tk22", "01b3b6e5adcb4ddc633fc8fab78cc6318c6318c6", true},
		{"HtlcContract", HtlcContract, "z1qxemdeddedxhtlcxxxxxxxxxxxxxxxxxygecvw", "01b3b6e5adcb4d75ff06318c6318c6318c6318c6", true},
		{"PtlcContract", PtlcContract, "z1qxemdeddedxptlcxxxxxxxxxxxxxxxxx6lqady", "01b3b6e5adcb4c15ff06318c6318c6318c6318c6", true},
		{"BridgeContract", BridgeContract, "z1qxemdeddedxdrydgexxxxxxxxxxxxxxxmqgr0d", "01b3b6e5adcb4cd191a8c98c6318c6318c6318c6", true},
		{"InitialBridgeAdministrator", InitialBridgeAdministrator, "z1qr9vtwsfr2n0nsxl2nfh6l5esqjh2wfj85cfq9", "00cac5ba091aa6f9c0df54d37d7e998025753932", false},
		{"CommunitySporkAddress", CommunitySporkAddress, "z1qqvwzz2xq7q5gwk6uhcddgrpxlfcyzc8rsu82s", "0018e109460781443adae5f0d6a06137d3820b07", false},
		{"DefaultSporkAddress", DefaultSporkAddress, "z1qpxswrfnlll355wrx868xh58j7e2gu2n2u5czv", "004d070d33ffff1a51c331f4735e8797b2a47153", false},
	}

	for _, tc := range vectors {
		if gotHex := hex.EncodeToString(tc.addr[:]); gotHex != tc.rawHex {
			t.Fatalf("%s raw hex = %s, want %s", tc.name, gotHex, tc.rawHex)
		}
		if gotStr := tc.addr.String(); gotStr != tc.bech32 {
			t.Fatalf("%s String() = %s, want %s", tc.name, gotStr, tc.bech32)
		}
		if tc.addr.IsEmbeddedAddress() != tc.embedded || IsEmbeddedAddress(tc.addr) != tc.embedded {
			t.Fatalf("%s IsEmbeddedAddress = %v, want %v", tc.name, tc.addr.IsEmbeddedAddress(), tc.embedded)
		}
		if tc.addr.IsUserAddress() == tc.embedded {
			t.Fatalf("%s IsUserAddress mismatch", tc.name)
		}

		for _, s := range []string{tc.bech32, strings.ToUpper(tc.bech32)} {
			parsed, err := ParseAddress(s)
			if err != nil || parsed != tc.addr {
				t.Fatalf("%s ParseAddress(%s) = (%v, %v)", tc.name, s, parsed, err)
			}
		}

		// JSON & Text round-trip
		jb, err := json.Marshal(tc.addr)
		if err != nil || string(jb) != `"`+tc.bech32+`"` {
			t.Fatalf("%s MarshalJSON = (%s, %v)", tc.name, jb, err)
		}
		var out Address
		if err := json.Unmarshal(jb, &out); err != nil || out != tc.addr {
			t.Fatalf("%s UnmarshalJSON = (%v, %v)", tc.name, out, err)
		}
		tb, err := tc.addr.MarshalText()
		if err != nil || string(tb) != tc.bech32 {
			t.Fatalf("%s MarshalText = (%s, %v)", tc.name, tb, err)
		}
		var outTxt Address
		if err := outTxt.UnmarshalText(tb); err != nil || outTxt != tc.addr {
			t.Fatalf("%s UnmarshalText = (%v, %v)", tc.name, outTxt, err)
		}
	}

	// Verify exact slice contents, ordering, and defensive copy isolation for
	// EmbeddedContractsList() (12) and EmbeddedWUpdateList() (5).
	wantEmbedded := []Address{
		PlasmaContract, PillarContract, TokenContract, SentinelContract,
		SwapContract, StakeContract, SporkContract, LiquidityContract,
		AcceleratorContract, HtlcContract, PtlcContract, BridgeContract,
	}
	ecCopy := EmbeddedContractsList()
	if len(ecCopy) != len(wantEmbedded) {
		t.Fatalf("len(EmbeddedContractsList()) = %d, want %d", len(ecCopy), len(wantEmbedded))
	}
	for i, want := range wantEmbedded {
		if ecCopy[i] != want {
			t.Fatalf("EmbeddedContractsList()[%d] = %s, want %s", i, ecCopy[i], want)
		}
	}
	ecCopy[0] = ZeroAddress
	if embeddedContracts[0] != PlasmaContract || EmbeddedContractsList()[0] != PlasmaContract {
		t.Fatal("mutating EmbeddedContractsList() slice corrupted canonical list")
	}

	wantWUpdate := []Address{
		PillarContract, StakeContract, SentinelContract, LiquidityContract, AcceleratorContract,
	}
	wuCopy := EmbeddedWUpdateList()
	if len(wuCopy) != len(wantWUpdate) {
		t.Fatalf("len(EmbeddedWUpdateList()) = %d, want %d", len(wuCopy), len(wantWUpdate))
	}
	for i, want := range wantWUpdate {
		if wuCopy[i] != want {
			t.Fatalf("EmbeddedWUpdateList()[%d] = %s, want %s", i, wuCopy[i], want)
		}
	}
	wuCopy[0] = ZeroAddress
	if embeddedWUpdate[0] != PillarContract || EmbeddedWUpdateList()[0] != PillarContract {
		t.Fatal("mutating EmbeddedWUpdateList() slice corrupted canonical list")
	}

	// Cross-check against common.AlphanetParams() governance addresses.
	params := common.AlphanetParams()
	if Address(params.CommunitySporkAddress()) != CommunitySporkAddress {
		t.Fatal("CommunitySporkAddress diverges from common.AlphanetParams()")
	}
	if Address(params.Config().InitialBridgeAdministrator) != InitialBridgeAdministrator {
		t.Fatal("InitialBridgeAdministrator diverges from common.AlphanetParams()")
	}
}

func TestAddressPubKeyDerivationDualBech32mAndPadTrue(t *testing.T) {
	t.Parallel()

	pub := make([]byte, 32)
	for i := range pub {
		pub[i] = byte(i + 1)
	}
	addr := PubKeyToAddress(pub)
	wantDigest := crypto.SHA3256(pub)
	if addr[0] != UserAddrByte {
		t.Fatalf("PubKeyToAddress class byte = %#x, want 0x00", addr[0])
	}
	if !bytes.Equal(addr[1:], wantDigest[:19]) {
		t.Fatalf("PubKeyToAddress payload = %x, want %x", addr[1:], wantDigest[:19])
	}
	if addr.IsEmbeddedAddress() {
		t.Fatal("user address must not report IsEmbeddedAddress")
	}

	// Dual Bech32/Bech32m decode acceptance: Bech32m encoding of valid 20B address MUST parse.
	data5, err := crypto.ConvertBits(addr[:], 8, 5, true)
	if err != nil {
		t.Fatal(err)
	}
	bech32mStr, err := crypto.EncodeBech32m(AddressHRP, data5)
	if err != nil {
		t.Fatal(err)
	}
	parsedM, err := ParseAddress(bech32mStr)
	if err != nil || parsedM != addr {
		t.Fatalf("ParseAddress rejected valid Bech32m address: err=%v", err)
	}

	// pad=true extra trailing 5-bit zero group lengthens payload to 21B -> MUST be rejected!
	extra5 := append(append([]byte(nil), data5...), 0)
	extraStr, err := crypto.EncodeBech32(AddressHRP, extra5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAddress(extraStr); err != ErrInvalidAddressLength {
		t.Fatalf("ParseAddress with extra 5-bit group err = %v, want %v", err, ErrInvalidAddressLength)
	}

	// Reject ZTS HRP as address.
	if _, err := ParseAddress(ZnnTokenStandard.String()); err != ErrInvalidAddressHRP {
		t.Fatalf("ParseAddress(ZTS) err = %v, want %v", err, ErrInvalidAddressHRP)
	}

	// Defensive copy on Bytes() and null JSON no-op.
	cp := addr.Bytes()
	cp[0] = 0xff
	if addr[0] == 0xff {
		t.Fatal("mutating Address.Bytes() mutated Address")
	}
	out := addr
	if err := json.Unmarshal([]byte("null"), &out); err != nil || out != addr {
		t.Fatalf("Address UnmarshalJSON(null) failed: err=%v", err)
	}
}

func TestZTSVectorsDerivationAndDualBech32m(t *testing.T) {
	t.Parallel()

	vectors := []struct {
		name   string
		zts    ZenonTokenStandard
		bech32 string
		rawHex string
	}{
		{"ZeroTokenStandard", ZeroTokenStandard, "zts1qqqqqqqqqqqqqqqqtq587y", "00000000000000000000"},
		{"ZnnTokenStandard", ZnnTokenStandard, "zts1znnxxxxxxxxxxxxx9z4ulx", "14e66318c6318c6318c6"},
		{"QsrTokenStandard", QsrTokenStandard, "zts1qsrxxxxxxxxxxxxxmrhjll", "04066318c6318c6318c6"},
	}

	for _, tc := range vectors {
		if gotHex := hex.EncodeToString(tc.zts[:]); gotHex != tc.rawHex {
			t.Fatalf("%s raw hex = %s, want %s", tc.name, gotHex, tc.rawHex)
		}
		if gotStr := tc.zts.String(); gotStr != tc.bech32 {
			t.Fatalf("%s String() = %s, want %s", tc.name, gotStr, tc.bech32)
		}
		parsed, err := ParseZTS(tc.bech32)
		if err != nil || parsed != tc.zts {
			t.Fatalf("%s ParseZTS = (%v, %v)", tc.name, parsed, err)
		}
		parsedUpper, err := ParseZTS(strings.ToUpper(tc.bech32))
		if err != nil || parsedUpper != tc.zts {
			t.Fatalf("%s ParseZTS(upper) = (%v, %v)", tc.name, parsedUpper, err)
		}

		jb, err := json.Marshal(tc.zts)
		if err != nil || string(jb) != `"`+tc.bech32+`"` {
			t.Fatalf("%s MarshalJSON = (%s, %v)", tc.name, jb, err)
		}
		var out ZenonTokenStandard
		if err := json.Unmarshal(jb, &out); err != nil || out != tc.zts {
			t.Fatalf("%s UnmarshalJSON = (%v, %v)", tc.name, out, err)
		}
	}

	if !ZeroTokenStandard.IsZero() || ZnnTokenStandard.IsZero() {
		t.Fatal("ZTS IsZero mismatch")
	}

	// Issued ZTS = SHA3-256(parts)[0:10]
	sendHash := NewHash([]byte("issuing-send-block"))
	issued := NewZenonTokenStandard(sendHash[:])
	wantDigest := crypto.SHA3256(sendHash[:])
	if !bytes.Equal(issued[:], wantDigest[:10]) {
		t.Fatalf("NewZenonTokenStandard = %x, want %x", issued[:], wantDigest[:10])
	}

	// Dual Bech32m acceptance & pad=true 11-byte rejection.
	data5, err := crypto.ConvertBits(issued[:], 8, 5, true)
	if err != nil {
		t.Fatal(err)
	}
	ztsM, err := crypto.EncodeBech32m(ZTSHRP, data5)
	if err != nil {
		t.Fatal(err)
	}
	if parsed, err := ParseZTS(ztsM); err != nil || parsed != issued {
		t.Fatalf("ParseZTS rejected valid Bech32m: err=%v", err)
	}
	extra5 := append(append([]byte(nil), data5...), 0)
	extraStr, err := crypto.EncodeBech32(ZTSHRP, extra5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseZTS(extraStr); err != ErrInvalidZTSLength {
		t.Fatalf("ParseZTS extra 5-bit group err = %v, want %v", err, ErrInvalidZTSLength)
	}
	if _, err := ParseZTS(ZeroAddress.String()); err != ErrInvalidZTSHRP {
		t.Fatalf("ParseZTS(Address) err = %v, want %v", err, ErrInvalidZTSHRP)
	}

	// Map key text marshaling (balanceInfoMap).
	balances := map[ZenonTokenStandard]string{ZnnTokenStandard: "100", QsrTokenStandard: "200"}
	mb, err := json.Marshal(balances)
	if err != nil {
		t.Fatal(err)
	}
	var balancesOut map[ZenonTokenStandard]string
	if err := json.Unmarshal(mb, &balancesOut); err != nil || balancesOut[ZnnTokenStandard] != "100" || balancesOut[QsrTokenStandard] != "200" {
		t.Fatalf("map[ZenonTokenStandard]string round-trip failed: err=%v out=%v", err, balancesOut)
	}
}

func TestHashHeightAndAccountHeaderOppositeByteOrders(t *testing.T) {
	t.Parallel()

	h := NewHash([]byte("block-hash"))
	const height uint64 = 0x0102030405060708
	hh := HashHeight{Hash: h, Height: height}

	// HashHeight.Bytes(): Hash[0..32] || be_u64(Height)[32..40]
	hhBytes := hh.Bytes()
	if !bytes.Equal(hhBytes[0:32], h[:]) {
		t.Fatal("HashHeight.Bytes() did not place Hash first")
	}
	if gotH := binary.BigEndian.Uint64(hhBytes[32:40]); gotH != height {
		t.Fatalf("HashHeight.Bytes() height = %#x, want %#x", gotH, height)
	}
	hhBack, err := HashHeightFromBytes(hhBytes[:])
	if err != nil || hhBack != hh {
		t.Fatalf("HashHeightFromBytes = (%v, %v)", hhBack, err)
	}
	if _, err := HashHeightFromBytes(hhBytes[:39]); err != ErrInvalidHashHeightBytes {
		t.Fatalf("HashHeightFromBytes(39) err = %v", err)
	}

	// HashHeight JSON
	hhJSON, err := json.Marshal(hh)
	if err != nil {
		t.Fatal(err)
	}
	wantHHJSON := `{"hash":"` + h.String() + `","height":72623859790382856}`
	if string(hhJSON) != wantHHJSON {
		t.Fatalf("HashHeight JSON = %s, want %s", hhJSON, wantHHJSON)
	}
	var hhParsed HashHeight
	if err := json.Unmarshal(hhJSON, &hhParsed); err != nil || hhParsed != hh {
		t.Fatalf("HashHeight JSON round-trip failed: err=%v out=%v", err, hhParsed)
	}

	// AccountHeader.Bytes(): Address[0..20] || be_u64(Height)[20..28] || Hash[28..60] (Height BEFORE Hash!)
	ah := AccountHeader{Address: PillarContract, HashHeight: hh}
	if ah.Identifier() != hh {
		t.Fatal("AccountHeader.Identifier() mismatch")
	}
	ahBytes := ah.Bytes()
	if !bytes.Equal(ahBytes[0:20], PillarContract[:]) {
		t.Fatal("AccountHeader.Bytes() address mismatch")
	}
	if gotH := binary.BigEndian.Uint64(ahBytes[20:28]); gotH != height {
		t.Fatalf("AccountHeader.Bytes() height at [20:28] = %#x, want %#x", gotH, height)
	}
	if !bytes.Equal(ahBytes[28:60], h[:]) {
		t.Fatal("AccountHeader.Bytes() hash at [28:60] mismatch")
	}
	ahBack, err := AccountHeaderFromBytes(ahBytes[:])
	if err != nil || ahBack != ah {
		t.Fatalf("AccountHeaderFromBytes = (%v, %v)", ahBack, err)
	}
	if _, err := AccountHeaderFromBytes(ahBytes[:59]); err != ErrInvalidAccountHeaderBytes {
		t.Fatalf("AccountHeaderFromBytes(59) err = %v", err)
	}

	// AccountHeader flattened JSON: {"address":"...","hash":"...","height":...}
	ahJSON, err := json.Marshal(ah)
	if err != nil {
		t.Fatal(err)
	}
	wantAHJSON := `{"address":"` + PillarContract.String() + `","hash":"` + h.String() + `","height":72623859790382856}`
	if string(ahJSON) != wantAHJSON {
		t.Fatalf("AccountHeader JSON = %s, want %s", ahJSON, wantAHJSON)
	}
	var ahParsed AccountHeader
	if err := json.Unmarshal(ahJSON, &ahParsed); err != nil || ahParsed != ah {
		t.Fatalf("AccountHeader JSON round-trip failed: err=%v out=%v", err, ahParsed)
	}

	// AccountHeader.Cmp sorts by Address, then Height (BEFORE Hash!), then Hash.
	var hashSmall, hashLarge Hash
	hashSmall[0] = 0x01
	hashLarge[0] = 0xff
	a1 := AccountHeader{Address: PillarContract, HashHeight: HashHeight{Hash: hashLarge, Height: 1}}
	a2 := AccountHeader{Address: PillarContract, HashHeight: HashHeight{Hash: hashSmall, Height: 2}}
	if a1.Cmp(a2) >= 0 {
		t.Fatal("AccountHeader.Cmp must order Height before Hash (height 1 with larger hash < height 2 with smaller hash)")
	}
	// Whereas HashHeight.Cmp orders Hash BEFORE Height!
	if a1.HashHeight.Cmp(a2.HashHeight) <= 0 {
		t.Fatal("HashHeight.Cmp must order Hash before Height")
	}
}

func TestSporkRegistryMatchesSpecAndCommonParams(t *testing.T) {
	t.Parallel()

	wantHex := []struct {
		name string
		id   SporkId
		hex  string
	}{
		{"AcceleratorSpork", AcceleratorSpork, "6d2b1e6cb4025f2f45533f0fe22e9b7ce2014d91cc960471045fa64eee5a6ba3"},
		{"HtlcSpork", HtlcSpork, "ceb7e3808ef17ea910adda2f3ab547be4cdfb54de8400ce3683258d06be1354b"},
		{"PtlcSpork", PtlcSpork, "e59f1e97f1096a18c2bc8421345b2633b11b839adb153e96dc65034c95f83f8d"},
		{"BridgeAndLiquiditySpork", BridgeAndLiquiditySpork, "ddd43466769461c5b5d109c639da0f50a7eeb96ad6e7274b1928a35c431d7b1b"},
		{"Libp2pSpork", Libp2pSpork, "0000000000000000000000000000000000000000000000000000000000000001"},
		{"DynamicPlasmaSpork", DynamicPlasmaSpork, "0000000000000000000000000000000000000000000000000000000000000002"},
		{"EmbeddedRefundSpork", EmbeddedRefundSpork, "0000000000000000000000000000000000000000000000000000000000000004"},
		{"EpochRewardTermsSpork", EpochRewardTermsSpork, "0000000000000000000000000000000000000000000000000000000000000007"},
	}

	if len(implementedSporks) != len(wantHex) {
		t.Fatalf("len(implementedSporks) = %d, want %d", len(implementedSporks), len(wantHex))
	}

	params := common.AlphanetParams()
	paramSporks := params.ImplementedSporks()

	for i, tc := range wantHex {
		if tc.id.String() != tc.hex {
			t.Fatalf("%s hex = %s, want %s", tc.name, tc.id.String(), tc.hex)
		}
		if implementedSporks[i] != tc.id {
			t.Fatalf("implementedSporks[%d] mismatch", i)
		}
		if !IsImplementedSpork(tc.id) {
			t.Fatalf("IsImplementedSpork(%s) = false", tc.name)
		}
		if Hash(paramSporks[i].ID) != tc.id || paramSporks[i].Name != tc.name {
			t.Fatalf("common.AlphanetParams().ImplementedSporks()[%d] diverges from types.%s", i, tc.name)
		}
	}

	if IsImplementedSpork(ZeroHash) {
		t.Fatal("ZeroHash must not be an implemented spork")
	}
	if IsImplementedSpork(Hash{31: 0x03}) || IsImplementedSpork(Hash{31: 0x08}) {
		t.Fatal("unknown spork IDs must not be accepted")
	}

	sporksCopy := ImplementedSporksList()
	if len(sporksCopy) != len(wantHex) {
		t.Fatalf("len(ImplementedSporksList()) = %d, want %d", len(sporksCopy), len(wantHex))
	}
	for i, tc := range wantHex {
		if sporksCopy[i] != tc.id {
			t.Fatalf("ImplementedSporksList()[%d] mismatch", i)
		}
		if !IsImplementedSporkIn(tc.id, sporksCopy) {
			t.Fatalf("IsImplementedSporkIn(%s, sporksCopy) = false", tc.name)
		}
	}
	sporksCopy[0] = ZeroHash
	if implementedSporks[0] != AcceleratorSpork || ImplementedSporksList()[0] != AcceleratorSpork {
		t.Fatal("mutating ImplementedSporksList() slice corrupted canonical list")
	}
	customSpork := SporkId{31: 0x99}
	if IsImplementedSporkIn(customSpork, nil) || IsImplementedSporkIn(customSpork, ImplementedSporksList()) {
		t.Fatal("IsImplementedSporkIn accepted absent spork")
	}
	if !IsImplementedSporkIn(customSpork, []SporkId{Libp2pSpork, customSpork}) {
		t.Fatal("IsImplementedSporkIn rejected present custom spork")
	}
}

func TestSortPDByWeight(t *testing.T) {
	t.Parallel()

	bigW := common.Uint256{0, 1, 0, 0}    // 2^64
	biggerW := common.Uint256{0, 0, 1, 0} // 2^128
	w100 := common.FromUint64(100)
	w0 := common.ZeroUint256()

	list := []PillarDelegation{
		{Name: "zebra", Producing: PillarContract, Weight: w100},
		{Name: "alpha", Producing: PlasmaContract, Weight: w0},
		{Name: "beta", Producing: StakeContract, Weight: bigW},
		{Name: "Alpha", Producing: TokenContract, Weight: w100}, // 'A' (0x41) < 'a' (0x61) in byte order
		{Name: "alpha", Producing: SwapContract, Weight: w100},
		{Name: "gamma", Producing: BridgeContract, Weight: biggerW},
		{Name: "alpha2", Producing: HtlcContract, Weight: w100},
	}

	SortPDByWeight(list)

	wantOrder := []struct {
		name   string
		weight common.Uint256
	}{
		{"gamma", biggerW},
		{"beta", bigW},
		{"Alpha", w100},
		{"alpha", w100},
		{"alpha2", w100},
		{"zebra", w100},
		{"alpha", w0},
	}
	for i, want := range wantOrder {
		if list[i].Name != want.name || list[i].Weight != want.weight {
			t.Fatalf("idx %d: got (%q, %v), want (%q, %v)", i, list[i].Name, list[i].Weight, want.name, want.weight)
		}
	}

	// Verify strict total order properties: antireflexivity, antisymmetry, transitivity.
	for i := range list {
		if ComparePDByWeight(list[i], list[i]) != 0 {
			t.Fatalf("not reflexive at %d", i)
		}
		for j := i + 1; j < len(list); j++ {
			if ComparePDByWeight(list[i], list[j]) >= 0 {
				t.Fatalf("order violated between %d and %d", i, j)
			}
			if ComparePDByWeight(list[j], list[i]) <= 0 {
				t.Fatalf("antisymmetry violated between %d and %d", i, j)
			}
		}
	}
}

func TestTypesZeroAllocs(t *testing.T) {
	pub := make([]byte, 32)
	hh := HashHeight{Hash: AcceleratorSpork, Height: 12345678}
	ah := AccountHeader{Address: PillarContract, HashHeight: hh}

	if allocs := testing.AllocsPerRun(100, func() {
		_ = hh.Bytes()
	}); allocs != 0 {
		t.Fatalf("HashHeight.Bytes allocated %.1f allocs/op, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		_ = ah.Bytes()
	}); allocs != 0 {
		t.Fatalf("AccountHeader.Bytes allocated %.1f allocs/op, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		_ = PubKeyToAddress(pub)
	}); allocs != 0 {
		t.Fatalf("PubKeyToAddress allocated %.1f allocs/op, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		_ = ah.Cmp(ah)
	}); allocs != 0 {
		t.Fatalf("AccountHeader.Cmp allocated %.1f allocs/op, want 0", allocs)
	}
}

var (
	benchHHBytes [HashHeightSize]byte
	benchAHBytes [AccountHeaderSize]byte
	benchAddr    Address
)

func BenchmarkHashHeightBytes(b *testing.B) {
	hh := HashHeight{Hash: AcceleratorSpork, Height: 14_567_887}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchHHBytes = hh.Bytes()
	}
}

func BenchmarkAccountHeaderBytes(b *testing.B) {
	ah := AccountHeader{
		Address:    PillarContract,
		HashHeight: HashHeight{Hash: AcceleratorSpork, Height: 14_567_887},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchAHBytes = ah.Bytes()
	}
}

func BenchmarkPubKeyToAddress(b *testing.B) {
	pub := make([]byte, 32)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchAddr = PubKeyToAddress(pub)
	}
}
