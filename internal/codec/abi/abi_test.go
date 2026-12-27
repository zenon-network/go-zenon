package abi

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func TestABIZenonSelectorsAndSchemaValidation(t *testing.T) {
	t.Parallel()

	schema := `[
		{"type":"function","name":"Fuse","inputs":[{"name":"address","type":"address"}]},
		{"type":"function","name":"CancelFuse","inputs":[{"name":"id","type":"hash"}]},
		{"type":"function","name":"SetVariables","inputs":[{"name":"maxBase","type":"uint64"},{"name":"fusedTarget","type":"uint64"},{"name":"powTarget","type":"uint64"},{"name":"maxPct","type":"uint8"},{"name":"denom","type":"uint8"}]},
		{"type":"function","name":"Burn","inputs":[]},
		{"type":"function","name":"CollectReward","inputs":[]},
		{"type":"function","name":"Update","inputs":[]},
		{"type":"function","name":"Donate","inputs":[]},
		{"type":"function","name":"CreateSpork","inputs":[{"name":"name","type":"string"},{"name":"description","type":"string"}]},
		{"type":"function","name":"ActivateSpork","inputs":[{"name":"id","type":"hash"}]},
		{"type":"function","name":"WrapToken","inputs":[{"name":"networkClass","type":"uint32"},{"name":"chainId","type":"uint32"},{"name":"toAddress","type":"string"}]},
		{"type":"function","name":"Create","inputs":[{"name":"expirationTime","type":"int64"},{"name":"pointType","type":"uint8"},{"name":"pointLock","type":"bytes"},{"name":"destination","type":"address"}]},
		{"type":"function","name":"IssueToken","inputs":[{"name":"tokenName","type":"string"},{"name":"tokenSymbol","type":"string"},{"name":"tokenDomain","type":"string"},{"name":"totalSupply","type":"uint256"},{"name":"maxSupply","type":"uint256"},{"name":"decimals","type":"uint8"},{"name":"isMintable","type":"bool"},{"name":"isBurnable","type":"bool"},{"name":"isUtility","type":"bool"}]},
		{"type":"function","name":"Mint","inputs":[{"name":"tokenStandard","type":"tokenStandard"},{"name":"amount","type":"uint256"},{"name":"receiveAddress","type":"address"}]},
		{"type":"function","name":"RetrieveAssets","inputs":[{"name":"publicKey","type":"string"},{"name":"signature","type":"string"}]},
		{"type":"variable","name":"fusionInfo","inputs":[{"name":"amount","type":"uint256"},{"name":"expirationHeight","type":"uint64"},{"name":"beneficiary","type":"address"}]}
	]`

	parsed, err := JSON(strings.NewReader(schema))
	if err != nil {
		t.Fatalf("JSON parse failed: %v", err)
	}

	wantSelectors := map[string]string{
		"Fuse":           "5ac942e8",
		"CancelFuse":     "f9ca9dc3",
		"SetVariables":   "15db3894",
		"Burn":           "3395ab94",
		"CollectReward":  "af43d3f0",
		"Update":         "20093ea6",
		"Donate":         "cb7f8b2a",
		"CreateSpork":    "b602e311",
		"ActivateSpork":  "25c54e96",
		"WrapToken":      "61d224bc",
		"Create":         "22cec8ee",
		"IssueToken":     "bc410b91",
		"Mint":           "cd70f9bc",
		"RetrieveAssets": "47f12c81",
	}

	for name, wantHex := range wantSelectors {
		m, ok := parsed.Methods[name]
		if !ok {
			t.Fatalf("missing method %s", name)
		}
		id := m.Id()
		if got := hex.EncodeToString(id[:]); got != wantHex {
			t.Fatalf("%s selector = %s, want %s (sig=%s)", name, got, wantHex, m.Sig())
		}
		// Ensure FIPS-202 SHA3-256 selector differs from legacy Keccak-256.
		keccakSum := crypto.Keccak256([]byte(m.Sig()))
		if bytes.Equal(id[:], keccakSum[:4]) {
			t.Fatalf("%s selector unexpectedly matched legacy Keccak-256", name)
		}
		byID, err := parsed.MethodById(id[:])
		if err != nil || byID.Name != name {
			t.Fatalf("MethodById(%s) = (%v, %v)", name, byID, err)
		}
	}

	// Reject variable with 0 inputs with exact spec error message.
	_, err = ParseJSON([]byte(`[{"type":"variable","name":"emptyVar","inputs":[]}]`))
	if !errors.Is(err, ErrEmptyVariableInputs) || err.Error() != "abi: variable inputs should not be empty" {
		t.Fatalf("empty variable err = %v, want exact %q", err, "abi: variable inputs should not be empty")
	}

	// Reject unknown entry type.
	if _, err := ParseJSON([]byte(`[{"type":"event","name":"Foo","inputs":[]}]`)); err == nil {
		t.Fatal("expected error for unsupported entry type")
	}
}

func TestABITypeGrammarRejection(t *testing.T) {
	t.Parallel()

	invalid := []string{
		"",
		"uint",
		"int",
		"uint0",
		"int0",
		"uint08",
		"int016",
		"bytes0",
		"bytes33",
		"bytes01",
		"uint256[0]",
		"uint256[-1]",
		"uint256[][]",
		"string[2][3]",
		"bytes[1][]",
		"uint256[",
		"uint256]",
		"[2]",
		"uint256[2]extra",
		"uint256[999999999999999999999]",
		"uint256[1000000000000000000]",
		"unknown",
	}
	for _, s := range invalid {
		if _, err := NewType(s); err == nil {
			t.Fatalf("NewType(%q) unexpectedly succeeded", s)
		}
	}

	valid := []string{
		"bool", "address", "tokenStandard", "hash", "string", "bytes",
		"uint1", "uint7", "uint8", "uint16", "uint24", "uint32", "uint64", "uint128", "uint256", "uint257", "uint512",
		"int1", "int7", "int8", "int16", "int24", "int32", "int64", "int128", "int256", "int257", "int512",
		"bytes1", "bytes4", "bytes20", "bytes32",
		"address[]", "hash[]", "bytes[]", "string[]", "uint256[3]", "string[2]", "bytes[2]",
	}
	for _, s := range valid {
		typ, err := NewType(s)
		if err != nil {
			t.Fatalf("NewType(%q) failed: %v", s, err)
		}
		if typ.String() != s {
			t.Fatalf("NewType(%q).String() = %q", s, typ.String())
		}
	}
}

func TestABIQuirk1ArrayTyDynamicNoOuterOffset(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[
		{"type":"function","name":"SetNames","inputs":[{"name":"names","type":"string[2]"}]},
		{"type":"function","name":"SetBlobs","inputs":[{"name":"blobs","type":"bytes[2]"}]},
		{"type":"function","name":"StaticArr","inputs":[{"name":"a","type":"uint256"},{"name":"arr","type":"address[2]"},{"name":"tag","type":"string"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	// Quirk 1: string[2] MUST NOT emit an outer offset word (0x20)!
	// First 32B word after 4B selector must be element 0 offset = 64 (0x40 = 32*2).
	packed, err := parsed.PackMethod("SetNames", [2]string{"ab", "cd"})
	if err != nil {
		t.Fatalf("PackMethod(SetNames): %v", err)
	}
	if len(packed) != 4+192 {
		t.Fatalf("SetNames packed len = %d, want %d (4 selector + 2*32 offsets + 2*64 strings)", len(packed), 4+192)
	}
	off0, err := readOffsetOrLen(packed[4:36])
	if err != nil || off0 != 64 {
		t.Fatalf("Quirk 1 violated: first word = %d, want 64 (no outer 0x20 offset word!)", off0)
	}
	off1, err := readOffsetOrLen(packed[36:68])
	if err != nil || off1 != 128 {
		t.Fatalf("second element offset = %d, want 128", off1)
	}

	var outNames [2]string
	if err := parsed.UnpackMethod(&outNames, "SetNames", packed); err != nil {
		t.Fatalf("UnpackMethod(SetNames): %v", err)
	}
	if outNames != [2]string{"ab", "cd"} {
		t.Fatalf("SetNames unpacked = %v", outNames)
	}

	// Same for bytes[2]
	blobs := [2][]byte{{0x01, 0x02}, {0xaa, 0xbb, 0xcc}}
	packedBlobs, err := parsed.PackMethod("SetBlobs", blobs)
	if err != nil {
		t.Fatal(err)
	}
	var outBlobs [2][]byte
	if err := parsed.UnpackMethod(&outBlobs, "SetBlobs", packedBlobs); err != nil {
		t.Fatalf("UnpackMethod(SetBlobs): %v", err)
	}
	if !bytes.Equal(outBlobs[0], blobs[0]) || !bytes.Equal(outBlobs[1], blobs[1]) {
		t.Fatalf("SetBlobs mismatch: %v", outBlobs)
	}

	// Static array address[2] inside a tuple with trailing dynamic string
	type staticArrParam struct {
		A   common.Uint256
		Arr [2]types.Address
		Tag string
	}
	in := staticArrParam{
		A:   common.FromUint64(99),
		Arr: [2]types.Address{types.PlasmaContract, types.PillarContract},
		Tag: "zenon",
	}
	pStatic, err := parsed.PackMethod("StaticArr", in.A, in.Arr, in.Tag)
	if err != nil {
		t.Fatal(err)
	}
	var out staticArrParam
	if err := parsed.UnpackMethod(&out, "StaticArr", pStatic); err != nil {
		t.Fatalf("UnpackMethod(StaticArr): %v", err)
	}
	if out != in {
		t.Fatalf("StaticArr mismatch: got %+v want %+v", out, in)
	}
}

func TestABIQuirk2Int256UnpacksUnsigned(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[
		{"type":"function","name":"Signed256","inputs":[{"name":"x","type":"int256"}]},
		{"type":"function","name":"Signed64","inputs":[{"name":"x","type":"int64"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	// Pack int256(-1) -> 32 bytes of 0xff.
	packed, err := parsed.PackMethod("Signed256", big.NewInt(-1))
	if err != nil {
		t.Fatalf("PackMethod(Signed256, -1): %v", err)
	}
	if !bytes.Equal(packed[4:], bytes.Repeat([]byte{0xff}, 32)) {
		t.Fatalf("int256(-1) encoding = %x, want 32*0xff", packed[4:])
	}

	// Quirk 2: Unpack int256 MUST return unsigned 2^256 - 1!
	var gotBig *big.Int
	if err := parsed.UnpackMethod(&gotBig, "Signed256", packed); err != nil {
		t.Fatalf("UnpackMethod(Signed256): %v", err)
	}
	if gotBig.Cmp(maxU256) != 0 {
		t.Fatalf("Quirk 2 violated: int256(0xff*32) unpacked as %s, want 2^256-1", gotBig.String())
	}

	// Also works into common.Uint256 and repacks identically (PL-8 idempotence).
	var gotU256 common.Uint256
	if err := parsed.UnpackMethod(&gotU256, "Signed256", packed); err != nil {
		t.Fatalf("UnpackMethod(Signed256 -> Uint256): %v", err)
	}
	if gotU256 != common.MaxUint256() {
		t.Fatalf("Uint256 mismatch: %v", gotU256)
	}
	repacked, err := parsed.PackMethod("Signed256", gotBig)
	if err != nil || !bytes.Equal(repacked, packed) {
		t.Fatalf("int256 repack not idempotent: err=%v", err)
	}

	// Meanwhile int64(-42) unpacks signed (-42).
	p64, err := parsed.PackMethod("Signed64", int64(-42))
	if err != nil {
		t.Fatal(err)
	}
	var got64 int64
	if err := parsed.UnpackMethod(&got64, "Signed64", p64); err != nil || got64 != -42 {
		t.Fatalf("int64(-42) unpack = (%d, %v)", got64, err)
	}
}

func TestABIQuirk3StrictBoolVsLaxScalarPadding(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[
		{"type":"function","name":"Flag","inputs":[{"name":"b","type":"bool"}]},
		{"type":"function","name":"Scalars","inputs":[{"name":"u","type":"uint8"},{"name":"a","type":"address"},{"name":"z","type":"tokenStandard"},{"name":"fb","type":"bytes4"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	// Strict bool: reject dirty high byte and reject value 2.
	pBool, err := parsed.PackMethod("Flag", true)
	if err != nil {
		t.Fatal(err)
	}
	var gotBool bool
	if err := parsed.UnpackMethod(&gotBool, "Flag", pBool); err != nil || !gotBool {
		t.Fatalf("valid bool failed: got=%v err=%v", gotBool, err)
	}

	dirtyHigh := append([]byte(nil), pBool...)
	dirtyHigh[4] = 0x01 // byte 0 of word is non-zero
	if err := parsed.UnpackMethod(&gotBool, "Flag", dirtyHigh); !errors.Is(err, ErrInvalidBool) || !strings.Contains(err.Error(), "abi: improperly encoded boolean value") {
		t.Fatalf("dirty high bool byte err = %v, want ErrInvalidBool", err)
	}

	valTwo := append([]byte(nil), pBool...)
	valTwo[35] = 0x02
	if err := parsed.UnpackMethod(&gotBool, "Flag", valTwo); !errors.Is(err, ErrInvalidBool) {
		t.Fatalf("bool=2 err = %v, want ErrInvalidBool", err)
	}

	// Lax scalar padding: dirty high bytes in uint8, address, tokenStandard and trailing bytes in bytes4
	// MUST unpack cleanly, and canonical repack clears dirty bytes!
	type scalarArgs struct {
		U  uint8
		A  types.Address
		Z  types.ZenonTokenStandard
		FB [4]byte
	}
	in := scalarArgs{U: 7, A: types.PillarContract, Z: types.ZnnTokenStandard, FB: [4]byte{1, 2, 3, 4}}
	pScalars, err := parsed.PackMethod("Scalars", in.U, in.A, in.Z, in.FB)
	if err != nil {
		t.Fatal(err)
	}
	dirty := append([]byte(nil), pScalars...)
	dirty[4] = 0xaa      // uint8 high byte 0
	dirty[4+32] = 0xbb   // address high byte 0 (in 12B pad)
	dirty[4+64] = 0xcc   // tokenStandard high byte 0 (in 22B pad)
	dirty[4+96+4] = 0xdd // bytes4 trailing byte 4 (in 28B pad)

	var out scalarArgs
	if err := parsed.UnpackMethod(&out, "Scalars", dirty); err != nil {
		t.Fatalf("Quirk 3 violated: dirty scalar padding rejected: %v", err)
	}
	if out != in {
		t.Fatalf("dirty scalar unpack mismatch: got %+v want %+v", out, in)
	}
	repacked, err := parsed.PackMethod("Scalars", out.U, out.A, out.Z, out.FB)
	if err != nil || !bytes.Equal(repacked, pScalars) || bytes.Equal(repacked, dirty) {
		t.Fatal("canonical repack must strip dirty scalar padding")
	}
}

func TestABIQuirk4RawStringBytesNoUTF8Mangling(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[{"type":"function","name":"Echo","inputs":[{"name":"s","type":"string"}]}]`))
	if err != nil {
		t.Fatal(err)
	}

	raw := string([]byte{0xff, 0xfe, 0x00, 0x80, 0xc3, 0x28, 0xf0, 0x28, 0x8c, 0xbc})
	packed, err := parsed.PackMethod("Echo", raw)
	if err != nil {
		t.Fatal(err)
	}
	var out string
	if err := parsed.UnpackMethod(&out, "Echo", packed); err != nil {
		t.Fatalf("UnpackMethod(raw string): %v", err)
	}
	if out != raw {
		t.Fatalf("Quirk 4 violated: raw string mangled: got %x want %x", []byte(out), []byte(raw))
	}
}

func TestABIQuirk5AntiAliasingBudgetGuard(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[
		{"type":"function","name":"ManyStrings","inputs":[{"name":"ss","type":"string[]"}]},
		{"type":"function","name":"ManyBytes","inputs":[{"name":"bs","type":"bytes[]"}]},
		{"type":"function","name":"FixedStrings","inputs":[{"name":"ss","type":"string[4]"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	// Disjoint string[] and bytes[] succeed.
	pOK, err := parsed.PackMethod("ManyStrings", []string{"alpha", "beta", "", "gamma"})
	if err != nil {
		t.Fatal(err)
	}
	var outStrings []string
	if err := parsed.UnpackMethod(&outStrings, "ManyStrings", pOK); err != nil {
		t.Fatalf("disjoint string[] failed: %v", err)
	}
	if len(outStrings) != 4 || outStrings[0] != "alpha" || outStrings[2] != "" || outStrings[3] != "gamma" {
		t.Fatalf("disjoint string[] mismatch: %v", outStrings)
	}

	// Craft Issue #269 aliasing attack on string[]:
	// 16 elements all pointing to the same 64-byte string at offset 16*32 = 512.
	// Total sub-buffer length = 512 + 32 + 64 = 608 bytes, but 16 * 64 = 1024 > 608!
	mStr := parsed.Methods["ManyStrings"]
	var attack []byte
	id := mStr.Id()
	attack = append(attack, id[:]...)
	w32 := packWordUint64(32)
	attack = append(attack, w32[:]...) // outer offset = 32
	w16 := packWordUint64(16)
	attack = append(attack, w16[:]...) // slice length = 16
	w512 := packWordUint64(512)
	for i := 0; i < 16; i++ {
		attack = append(attack, w512[:]...) // all 16 point to same payload!
	}
	w64 := packWordUint64(64)
	attack = append(attack, w64[:]...)
	attack = append(attack, bytes.Repeat([]byte{'A'}, 64)...)

	if err := parsed.UnpackMethod(&outStrings, "ManyStrings", attack); !errors.Is(err, ErrAliasedDynamicElements) {
		t.Fatalf("Quirk 5 violated: aliased string[] err = %v, want ErrAliasedDynamicElements", err)
	}

	// Same aliasing attack on bytes[]
	mBytes := parsed.Methods["ManyBytes"]
	attackBytes := append([]byte(nil), attack...)
	idB := mBytes.Id()
	copy(attackBytes[:4], idB[:])
	var outBytes [][]byte
	if err := parsed.UnpackMethod(&outBytes, "ManyBytes", attackBytes); !errors.Is(err, ErrAliasedDynamicElements) {
		t.Fatalf("Quirk 5 violated: aliased bytes[] err = %v, want ErrAliasedDynamicElements", err)
	}

	// Same aliasing attack on fixed array string[4]:
	// 4 elements pointing to same 96-byte string at offset 128; total output = 128+32+96 = 256, 4*96 = 384 > 256!
	mFixed := parsed.Methods["FixedStrings"]
	var attackFixed []byte
	idF := mFixed.Id()
	attackFixed = append(attackFixed, idF[:]...)
	w128 := packWordUint64(128)
	for i := 0; i < 4; i++ {
		attackFixed = append(attackFixed, w128[:]...)
	}
	w96 := packWordUint64(96)
	attackFixed = append(attackFixed, w96[:]...)
	attackFixed = append(attackFixed, bytes.Repeat([]byte{'B'}, 96)...)
	var outFixed [4]string
	if err := parsed.UnpackMethod(&outFixed, "FixedStrings", attackFixed); !errors.Is(err, ErrAliasedDynamicElements) {
		t.Fatalf("Quirk 5 violated: aliased string[4] err = %v, want ErrAliasedDynamicElements", err)
	}
}

func TestABIQuirk6MethodVariableGuardsAndTrailingBytes(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[
		{"type":"function","name":"Donate","inputs":[]},
		{"type":"function","name":"Fuse","inputs":[{"name":"beneficiary","type":"address"}]},
		{"type":"function","name":"Pair","inputs":[{"name":"a","type":"string"},{"name":"b","type":"string"}]},
		{"type":"variable","name":"networkInfo","inputs":[{"name":"networkClass","type":"uint32"},{"name":"id","type":"uint32"},{"name":"name","type":"string"},{"name":"contractAddress","type":"string"},{"name":"metadata","type":"string"},{"name":"tokenPairs","type":"bytes[]"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	// Empty method guards
	donateData, err := parsed.PackMethod("Donate")
	if err != nil || len(donateData) != 4 {
		t.Fatalf("PackMethod(Donate) = (%x, %v)", donateData, err)
	}
	if err := parsed.UnpackEmptyMethod("Donate", donateData); err != nil {
		t.Fatalf("UnpackEmptyMethod(Donate): %v", err)
	}
	if err := parsed.UnpackEmptyMethod("Donate", append(donateData, 0x00)); err == nil {
		t.Fatal("UnpackEmptyMethod must reject len != 4")
	}
	var unused any
	if err := parsed.UnpackMethod(&unused, "Donate", append(append([]byte(nil), donateData...), make([]byte, 32)...)); err == nil {
		t.Fatal("UnpackMethod must reject 0-input methods")
	}
	mDonate := parsed.Methods["Donate"]
	if trailing, err := HasTrailingBytes(&mDonate, donateData); err != nil || trailing {
		t.Fatalf("HasTrailingBytes(Donate canonical) = (%v, %v)", trailing, err)
	}
	if trailing, err := HasTrailingBytes(&mDonate, append(donateData, 0x00)); err != nil || !trailing {
		t.Fatalf("HasTrailingBytes(Donate +1B) = (%v, %v), want (true, nil)", trailing, err)
	}

	// Non-empty method guards (len <= 4 rejected)
	fuseData, err := parsed.PackMethod("Fuse", types.PillarContract)
	if err != nil {
		t.Fatal(err)
	}
	var ben types.Address
	if err := parsed.UnpackMethod(&ben, "Fuse", fuseData[:4]); err == nil {
		t.Fatal("UnpackMethod must reject len == 4")
	}
	if err := parsed.UnpackMethod(&ben, "Fuse", fuseData); err != nil || ben != types.PillarContract {
		t.Fatalf("UnpackMethod(Fuse) = (%v, %v)", ben, err)
	}

	// Trailing bytes detection on canonical vs +32B trailing words
	mFuse := parsed.Methods["Fuse"]
	if trailing, err := HasTrailingBytes(&mFuse, fuseData); err != nil || trailing {
		t.Fatalf("HasTrailingBytes(Fuse canonical) = (%v, %v)", trailing, err)
	}
	fuseTrailing := append(append([]byte(nil), fuseData...), make([]byte, 32)...)
	if trailing, err := HasTrailingBytes(&mFuse, fuseTrailing); err != nil || !trailing {
		t.Fatalf("HasTrailingBytes(Fuse +32B) = (%v, %v), want (true, nil)", trailing, err)
	}

	// Overlapping tuple strings (a and b point to same tail): canonical repack lengthens -> detected!
	mPair := parsed.Methods["Pair"]
	var aliasedPair []byte
	idPair := mPair.Id()
	aliasedPair = append(aliasedPair, idPair[:]...)
	w64 := packWordUint64(64)
	aliasedPair = append(aliasedPair, w64[:]...)
	aliasedPair = append(aliasedPair, w64[:]...)
	w5 := packWordUint64(5)
	aliasedPair = append(aliasedPair, w5[:]...)
	aliasedPair = append(aliasedPair, padRight32([]byte("hello"))...)
	if trailing, err := HasTrailingBytes(&mPair, aliasedPair); err != nil || !trailing {
		t.Fatalf("HasTrailingBytes(aliased pair) = (%v, %v), want (true, nil)", trailing, err)
	}

	// Variable pack/unpack + empty data rejection
	type netInfo struct {
		NetworkClass    uint32
		ID              uint32
		Name            string
		ContractAddress string
		Metadata        string
		TokenPairs      [][]byte
	}
	inNet := netInfo{
		NetworkClass:    2,
		ID:              1,
		Name:            "Ethereum",
		ContractAddress: "0x1234",
		Metadata:        "{}",
		TokenPairs:      [][]byte{{0x01, 0x02}, {}, {0xff}},
	}
	vBytes, err := parsed.PackVariable("networkInfo", inNet.NetworkClass, inNet.ID, inNet.Name, inNet.ContractAddress, inNet.Metadata, inNet.TokenPairs)
	if err != nil {
		t.Fatalf("PackVariable: %v", err)
	}
	var outNet netInfo
	if err := parsed.UnpackVariable(&outNet, "networkInfo", nil); err == nil {
		t.Fatal("UnpackVariable must reject empty data")
	}
	if err := parsed.UnpackVariable(&outNet, "networkInfo", vBytes); err != nil {
		t.Fatalf("UnpackVariable(networkInfo): %v", err)
	}
	if outNet.NetworkClass != inNet.NetworkClass || outNet.ID != inNet.ID ||
		outNet.Name != inNet.Name || len(outNet.TokenPairs) != 3 ||
		!bytes.Equal(outNet.TokenPairs[0], inNet.TokenPairs[0]) ||
		len(outNet.TokenPairs[1]) != 0 ||
		!bytes.Equal(outNet.TokenPairs[2], inNet.TokenPairs[2]) {
		t.Fatalf("networkInfo round-trip mismatch: got %+v", outNet)
	}
}

func TestABIDynamicArrayMultiArgTuples(t *testing.T) {
	t.Parallel()

	// Helper to build expected ABI words cleanly.
	uword := func(v uint64) []byte {
		w := packWordUint64(v)
		return w[:]
	}
	pstr := func(s string) []byte {
		out := append([]byte(nil), uword(uint64(len(s)))...)
		return append(out, padRight32([]byte(s))...)
	}
	pbytes := func(b []byte) []byte {
		out := append([]byte(nil), uword(uint64(len(b)))...)
		return append(out, padRight32(b)...)
	}
	concat := func(chunks ...[]byte) []byte {
		var out []byte
		for _, c := range chunks {
			out = append(out, c...)
		}
		return out
	}
	addrWord := func(a types.Address) []byte {
		var w [32]byte
		copy(w[12:32], a[:])
		return w[:]
	}

	parsed, err := ParseJSON([]byte(`[
		{"type":"function","name":"S1_SingleStrArr","inputs":[{"name":"arr","type":"string[2]"}]},
		{"type":"function","name":"S2_SingleBytesArr","inputs":[{"name":"arr","type":"bytes[2]"}]},
		{"type":"function","name":"S3_ScalarStrArr","inputs":[{"name":"a","type":"uint256"},{"name":"b","type":"string[2]"}]},
		{"type":"function","name":"S4_StrArrScalar","inputs":[{"name":"b","type":"string[2]"},{"name":"x","type":"uint256"}]},
		{"type":"function","name":"S5_StrArrStr","inputs":[{"name":"b","type":"string[2]"},{"name":"tail","type":"string"}]},
		{"type":"function","name":"S6_StrStrArr","inputs":[{"name":"head","type":"string"},{"name":"b","type":"string[2]"}]},
		{"type":"function","name":"S7_ScalarBytesArrAddr","inputs":[{"name":"tag","type":"uint8"},{"name":"blobs","type":"bytes[2]"},{"name":"addr","type":"address"}]},
		{"type":"function","name":"S8_ScalarBytesArrStr","inputs":[{"name":"a","type":"uint256"},{"name":"blobs","type":"bytes[2]"},{"name":"s","type":"string"}]},
		{"type":"function","name":"S9_TwoDynArrs","inputs":[{"name":"ss","type":"string[2]"},{"name":"bs","type":"bytes[2]"}]},
		{"type":"function","name":"S10_ScalarStaticArrStr","inputs":[{"name":"a","type":"uint256"},{"name":"arr","type":"address[2]"},{"name":"s","type":"string"}]},
		{"type":"function","name":"S11_DynSliceScalar","inputs":[{"name":"ss","type":"string[]"},{"name":"x","type":"uint256"}]},
		{"type":"function","name":"S12_ScalarDynSliceBytes","inputs":[{"name":"a","type":"uint256"},{"name":"ss","type":"string[]"},{"name":"b","type":"bytes"}]},
		{"type":"function","name":"S13_EmptyDynArr","inputs":[{"name":"bs","type":"bytes[3]"}]},
		{"type":"function","name":"PrefixAlias","inputs":[{"name":"x","type":"uint256"},{"name":"arr","type":"string[4]"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	s33 := strings.Repeat("a", 33) // padded payload = 64B => total element = 96B
	p33 := pstr(s33)
	if len(p33) != 96 {
		t.Fatalf("expected 96B packed 33-byte string, got %d", len(p33))
	}

	// Fixed byte vectors for all 13 shapes verifying Quirk 1 canonical Pack layout:
	// T[N] of dynamic elements writes N array-relative offsets starting at 32*N followed
	// inline in head by its N elements, while later length-prefixed args compute offsets
	// as if T[N] occupied 32*N bytes.
	shapes := []struct {
		name      string
		args      []any
		wantBody  []byte
		roundTrip bool
	}{
		{
			name:      "S1_SingleStrArr",
			args:      []any{[2]string{"ab", "cd"}},
			wantBody:  concat(uword(64), uword(128), pstr("ab"), pstr("cd")),
			roundTrip: true,
		},
		{
			name:      "S2_SingleBytesArr",
			args:      []any{[2][]byte{{0x01, 0x02}, {0xaa, 0xbb, 0xcc}}},
			wantBody:  concat(uword(64), uword(128), pbytes([]byte{0x01, 0x02}), pbytes([]byte{0xaa, 0xbb, 0xcc})),
			roundTrip: true,
		},
		{
			// Exact P0-03 vector: (uint256 a, string[2] b) -> [a][64][160][len0][e0...][len1][e1...]
			name:     "S3_ScalarStrArr",
			args:     []any{common.FromUint64(42), [2]string{s33, "bb"}},
			wantBody: concat(uword(42), uword(64), uword(160), p33, pstr("bb")),
		},
		{
			// (string[2], uint256) -> inline array followed immediately by scalar in head
			name:     "S4_StrArrScalar",
			args:     []any{[2]string{"foo", "barbaz"}, common.FromUint64(999999)},
			wantBody: concat(uword(64), uword(128), pstr("foo"), pstr("barbaz"), uword(999999)),
		},
		{
			// (string[2], string) -> inline array, then offset=96 (64 + 32, NOT len(head)), then tail string
			name:     "S5_StrArrStr",
			args:     []any{[2]string{"one", "two"}, "three"},
			wantBody: concat(uword(64), uword(128), pstr("one"), pstr("two"), uword(96), pstr("three")),
		},
		{
			// (string, string[2]) -> offset=96 (32 + 64), inline array in head, first string in tail
			name:     "S6_StrStrArr",
			args:     []any{"head", [2]string{"x", "y"}},
			wantBody: concat(uword(96), uword(64), uword(128), pstr("x"), pstr("y"), pstr("head")),
		},
		{
			// (uint8, bytes[2], address) -> [tag][64][128][b0][b1][addr]
			name: "S7_ScalarBytesArrAddr",
			args: []any{uint8(7), [2][]byte{{0xde, 0xad}, {0xbe, 0xef, 0x01}}, types.BridgeContract},
			wantBody: concat(
				uword(7),
				uword(64), uword(128), pbytes([]byte{0xde, 0xad}), pbytes([]byte{0xbe, 0xef, 0x01}),
				addrWord(types.BridgeContract),
			),
		},
		{
			// (uint256, bytes[2], string) -> [a][64][128][b0][b1][offset=128][s]
			name: "S8_ScalarBytesArrStr",
			args: []any{common.FromUint64(5), [2][]byte{{0x11}, {0x22, 0x33}}, "tail"},
			wantBody: concat(
				uword(5),
				uword(64), uword(128), pbytes([]byte{0x11}), pbytes([]byte{0x22, 0x33}),
				uword(128), pstr("tail"),
			),
		},
		{
			// (string[2], bytes[2]) -> two inline dynamic fixed arrays back-to-back in head
			name: "S9_TwoDynArrs",
			args: []any{[2]string{"a", "b"}, [2][]byte{{0x01}, {0x02}}},
			wantBody: concat(
				uword(64), uword(128), pstr("a"), pstr("b"),
				uword(64), uword(128), pbytes([]byte{0x01}), pbytes([]byte{0x02}),
			),
		},
		{
			// (uint256, address[2], string) -> static fixed array occupies 64B, string offset = 128
			name: "S10_ScalarStaticArrStr",
			args: []any{common.FromUint64(99), [2]types.Address{types.PlasmaContract, types.PillarContract}, "zenon"},
			wantBody: concat(
				uword(99),
				addrWord(types.PlasmaContract), addrWord(types.PillarContract),
				uword(128), pstr("zenon"),
			),
			roundTrip: true,
		},
		{
			// (string[], uint256) -> length-prefixed slice offset=64, scalar, then slice len+offsets+elems
			name: "S11_DynSliceScalar",
			args: []any{[]string{"aa", "bb"}, common.FromUint64(7)},
			wantBody: concat(
				uword(64), uword(7),
				uword(2), uword(64), uword(128), pstr("aa"), pstr("bb"),
			),
			roundTrip: true,
		},
		{
			// (uint256, string[], bytes) -> [a][96][96+len(slice)][slice][bytes]
			name: "S12_ScalarDynSliceBytes",
			args: []any{common.FromUint64(1), []string{"k"}, []byte{0xab, 0xcd}},
			wantBody: concat(
				uword(1), uword(96), uword(96+128),
				uword(1), uword(32), pstr("k"),
				pbytes([]byte{0xab, 0xcd}),
			),
			roundTrip: true,
		},
		{
			// (bytes[3]) with empty elements -> empty element takes 32B (length word only)
			name: "S13_EmptyDynArr",
			args: []any{[3][]byte{{}, {0x42}, {}}},
			wantBody: concat(
				uword(96), uword(128), uword(192),
				pbytes(nil), pbytes([]byte{0x42}), pbytes(nil),
			),
			roundTrip: true,
		},
	}

	for _, tc := range shapes {
		packed, err := parsed.PackMethod(tc.name, tc.args...)
		if err != nil {
			t.Fatalf("%s PackMethod failed: %v", tc.name, err)
		}
		m := parsed.Methods[tc.name]
		id := m.Id()
		wantFull := concat(id[:], tc.wantBody)
		if !bytes.Equal(packed, wantFull) {
			t.Fatalf("%s packed mismatch:\n got (%dB): %x\nwant (%dB): %x", tc.name, len(packed), packed, len(wantFull), wantFull)
		}
		if tc.roundTrip {
			var vals []any
			if err := parsed.UnpackMethod(&vals, tc.name, packed); err != nil {
				t.Fatalf("%s UnpackMethod failed: %v", tc.name, err)
			}
			repacked, err := parsed.PackMethod(tc.name, vals...)
			if err != nil || !bytes.Equal(repacked, packed) {
				t.Fatalf("%s canonical repack mismatch: err=%v", tc.name, err)
			}
			if tr, err := HasTrailingBytes(&m, packed); err != nil || tr {
				t.Fatalf("%s HasTrailingBytes(canonical) = (%v, %v)", tc.name, tr, err)
			}
		}
	}

	// Quirk 5 aliasing attack inside (uint256, string[4]):
	// head = 1*32 + 4*32 = 160; payload at 160 has len=96 + 96B body => total output 288B, 4*96 = 384 > 288!
	mAlias := parsed.Methods["PrefixAlias"]
	idA := mAlias.Id()
	var attack []byte
	attack = append(attack, idA[:]...)
	w1 := packWordUint64(1)
	attack = append(attack, w1[:]...)
	w160 := packWordUint64(160)
	for i := 0; i < 4; i++ {
		attack = append(attack, w160[:]...)
	}
	w96 := packWordUint64(96)
	attack = append(attack, w96[:]...)
	attack = append(attack, bytes.Repeat([]byte{'X'}, 96)...)
	var outAlias struct {
		X   common.Uint256
		Arr [4]string
	}
	if err := parsed.UnpackMethod(&outAlias, "PrefixAlias", attack); !errors.Is(err, ErrAliasedDynamicElements) {
		t.Fatalf("PrefixAlias err = %v, want ErrAliasedDynamicElements", err)
	}
}

func TestABIPhase0Regressions(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[
		{"type":"function","name":"U64","inputs":[{"name":"x","type":"uint64"}]},
		{"type":"function","name":"Str","inputs":[{"name":"s","type":"string"}]},
		{"type":"function","name":"Byt","inputs":[{"name":"b","type":"bytes"}]},
		{"type":"function","name":"StrSlice","inputs":[{"name":"ss","type":"string[]"}]},
		{"type":"function","name":"U256","inputs":[{"name":"x","type":"uint256"}]},
		{"type":"function","name":"I256","inputs":[{"name":"x","type":"int256"}]},
		{"type":"function","name":"OddWidths","inputs":[{"name":"a","type":"uint7"},{"name":"b","type":"int257"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	// P0-01: Remove len%32 != 0 precondition so decoding succeeds whenever all read words/payloads
	// exist and HasTrailingBytes returns (true, nil) on 1..31 stray bytes and truncated tail padding.
	mU64 := parsed.Methods["U64"]
	u64Canon, err := parsed.PackMethod("U64", uint64(0x123456789abcdef0))
	if err != nil {
		t.Fatal(err)
	}
	// Every stray trailing length 1..31 (including exact 33-byte argument input) must unpack and flag trailing!
	for extra := 1; extra <= 31; extra++ {
		withStray := append(append([]byte(nil), u64Canon...), bytes.Repeat([]byte{0xaa}, extra)...)
		var got uint64
		if err := parsed.UnpackMethod(&got, "U64", withStray); err != nil || got != 0x123456789abcdef0 {
			t.Fatalf("U64 +%dB unpack = (%x, %v)", extra, got, err)
		}
		if tr, err := HasTrailingBytes(&mU64, withStray); err != nil || !tr {
			t.Fatalf("HasTrailingBytes(U64 +%dB) = (%v, %v), want (true, nil)", extra, tr, err)
		}
	}
	// Truncated word (31 argument bytes) must still fail cleanly.
	if _, err := HasTrailingBytes(&mU64, u64Canon[:len(u64Canon)-1]); err == nil {
		t.Fatal("HasTrailingBytes(truncated 31B word) unexpectedly succeeded")
	}

	// Truncated tail padding on dynamic string ("a" = 1B payload, 31 padding bytes omitted -> 4+32+32+1 = 69B).
	mStr := parsed.Methods["Str"]
	strCanon, err := parsed.PackMethod("Str", "a")
	if err != nil || len(strCanon) != 4+96 {
		t.Fatalf("Str canonical = (%dB, %v)", len(strCanon), err)
	}
	strTruncPad := strCanon[:4+64+1]
	var gotStr string
	if err := parsed.UnpackMethod(&gotStr, "Str", strTruncPad); err != nil || gotStr != "a" {
		t.Fatalf("Str truncated padding unpack = (%q, %v)", gotStr, err)
	}
	if tr, err := HasTrailingBytes(&mStr, strTruncPad); err != nil || !tr {
		t.Fatalf("HasTrailingBytes(Str truncated tail padding) = (%v, %v), want (true, nil)", tr, err)
	}
	// Missing actual payload byte (4+64+0 bytes when declared length == 1) must fail.
	if err := parsed.UnpackMethod(&gotStr, "Str", strCanon[:4+64]); err == nil {
		t.Fatal("Str missing payload byte unexpectedly succeeded")
	}

	// Truncated tail padding on bytes and string[].
	mByt := parsed.Methods["Byt"]
	bytCanon, _ := parsed.PackMethod("Byt", []byte{1, 2, 3})
	bytTruncPad := bytCanon[:4+64+3]
	if tr, err := HasTrailingBytes(&mByt, bytTruncPad); err != nil || !tr {
		t.Fatalf("HasTrailingBytes(Byt truncated padding) = (%v, %v), want (true, nil)", tr, err)
	}
	mSlice := parsed.Methods["StrSlice"]
	sliceCanon, _ := parsed.PackMethod("StrSlice", []string{"ab", "c"})
	// Last element "c" has 31 trailing zero padding bytes; strip 31 bytes so payload ends right after 'c'.
	sliceTruncPad := sliceCanon[:len(sliceCanon)-31]
	var gotSlice []string
	if err := parsed.UnpackMethod(&gotSlice, "StrSlice", sliceTruncPad); err != nil || len(gotSlice) != 2 || gotSlice[0] != "ab" || gotSlice[1] != "c" {
		t.Fatalf("StrSlice truncated padding unpack = (%v, %v)", gotSlice, err)
	}
	if tr, err := HasTrailingBytes(&mSlice, sliceTruncPad); err != nil || !tr {
		t.Fatalf("HasTrailingBytes(StrSlice truncated padding) = (%v, %v), want (true, nil)", tr, err)
	}

	// P0-09: Signed/big integer packing wraps mod 2^256 cleanly (uint256(-1) -> 32*0xff, etc.).
	allFF := bytes.Repeat([]byte{0xff}, 32)
	allZero := make([]byte, 32)
	two256 := new(big.Int).Lsh(big.NewInt(1), 256)
	two256Plus7 := new(big.Int).Add(two256, big.NewInt(7))
	negTwo255Minus1 := new(big.Int).Sub(new(big.Int).Neg(new(big.Int).Lsh(big.NewInt(1), 255)), big.NewInt(1))

	if p, err := parsed.PackMethod("U256", big.NewInt(-1)); err != nil || !bytes.Equal(p[4:], allFF) {
		t.Fatalf("U256(-1) = (%x, %v), want 32*0xff", p, err)
	}
	if p, err := parsed.PackMethod("U256", big.NewInt(-2)); err != nil || p[35] != 0xfe || !bytes.Equal(p[4:35], allFF[:31]) {
		t.Fatalf("U256(-2) = (%x, %v)", p, err)
	}
	if p, err := parsed.PackMethod("U256", two256); err != nil || !bytes.Equal(p[4:], allZero) {
		t.Fatalf("U256(2^256) = (%x, %v), want 32*0x00", p, err)
	}
	if p, err := parsed.PackMethod("U256", two256Plus7); err != nil || p[35] != 7 || !bytes.Equal(p[4:35], allZero[:31]) {
		t.Fatalf("U256(2^256+7) = (%x, %v)", p, err)
	}
	wantNegWrap := append([]byte{0x7f}, bytes.Repeat([]byte{0xff}, 31)...)
	if p, err := parsed.PackMethod("I256", negTwo255Minus1); err != nil || !bytes.Equal(p[4:], wantNegWrap) {
		t.Fatalf("I256(-2^255-1) = (%x, %v), want %x", p, err, wantNegWrap)
	}

	// P0-10: Any non-zero uintM/intM (e.g. uint7, int257) parses, computes selector, packs & unpacks cleanly.
	mOdd := parsed.Methods["OddWidths"]
	if mOdd.Sig() != "OddWidths(uint7,int257)" {
		t.Fatalf("OddWidths sig = %q", mOdd.Sig())
	}
	pOdd, err := parsed.PackMethod("OddWidths", big.NewInt(77), big.NewInt(-1))
	if err != nil {
		t.Fatalf("PackMethod(OddWidths): %v", err)
	}
	var oddOut struct {
		A *big.Int
		B *big.Int
	}
	if err := parsed.UnpackMethod(&oddOut, "OddWidths", pOdd); err != nil {
		t.Fatalf("UnpackMethod(OddWidths): %v", err)
	}
	if oddOut.A.Cmp(big.NewInt(77)) != 0 || oddOut.B.Cmp(maxU256) != 0 {
		t.Fatalf("OddWidths unpacked = (%s, %s), want (77, 2^256-1)", oddOut.A, oddOut.B)
	}
}

func TestABINarrowIntegerBigIntAndUint256Bounds(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[
		{"type":"function","name":"U8","inputs":[{"name":"v","type":"uint8"}]},
		{"type":"function","name":"U64","inputs":[{"name":"v","type":"uint64"}]},
		{"type":"function","name":"I8","inputs":[{"name":"v","type":"int8"}]},
		{"type":"function","name":"I64","inputs":[{"name":"v","type":"int64"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	// uint8 bounds: [0, 255]
	if p, err := parsed.PackMethod("U8", big.NewInt(255)); err != nil || p[35] != 255 || p[34] != 0 {
		t.Fatalf("U8(big 255) = (%x, %v)", p, err)
	}
	if p, err := parsed.PackMethod("U8", common.FromUint64(255)); err != nil || p[35] != 255 {
		t.Fatalf("U8(Uint256 255) = (%x, %v)", p, err)
	}
	for _, bad := range []any{big.NewInt(-1), big.NewInt(256), big.NewInt(300), common.FromUint64(256), common.FromUint64(300)} {
		if _, err := parsed.PackMethod("U8", bad); err == nil {
			t.Fatalf("U8 unexpectedly accepted out-of-range value %T(%v)", bad, bad)
		}
	}

	// uint64 bounds: [0, 2^64-1]
	u64Max := new(big.Int).SetUint64(math.MaxUint64)
	if _, err := parsed.PackMethod("U64", u64Max); err != nil {
		t.Fatalf("U64(MaxUint64 big): %v", err)
	}
	if _, err := parsed.PackMethod("U64", common.FromUint64(math.MaxUint64)); err != nil {
		t.Fatalf("U64(MaxUint64 Uint256): %v", err)
	}
	u64Over := new(big.Int).Add(u64Max, big.NewInt(1))
	if _, err := parsed.PackMethod("U64", u64Over); err == nil {
		t.Fatal("U64 accepted 2^64 *big.Int")
	}
	if _, err := parsed.PackMethod("U64", common.Uint256{0, 1, 0, 0}); err == nil {
		t.Fatal("U64 accepted 2^64 Uint256")
	}

	// int8 bounds: [-128, 127]
	if p, err := parsed.PackMethod("I8", big.NewInt(-128)); err != nil || p[4] != 0xff || p[35] != 0x80 {
		t.Fatalf("I8(-128) = (%x, %v)", p, err)
	}
	if p, err := parsed.PackMethod("I8", big.NewInt(127)); err != nil || p[35] != 127 {
		t.Fatalf("I8(127) = (%x, %v)", p, err)
	}
	if _, err := parsed.PackMethod("I8", common.FromUint64(127)); err != nil {
		t.Fatalf("I8(Uint256 127): %v", err)
	}
	for _, bad := range []any{big.NewInt(-129), big.NewInt(-200), big.NewInt(128), big.NewInt(200), common.FromUint64(128), common.FromUint64(200)} {
		if _, err := parsed.PackMethod("I8", bad); err == nil {
			t.Fatalf("I8 unexpectedly accepted out-of-range value %T(%v)", bad, bad)
		}
	}

	// int64 bounds: [-2^63, 2^63-1]
	if _, err := parsed.PackMethod("I64", big.NewInt(math.MinInt64)); err != nil {
		t.Fatalf("I64(MinInt64): %v", err)
	}
	if _, err := parsed.PackMethod("I64", big.NewInt(math.MaxInt64)); err != nil {
		t.Fatalf("I64(MaxInt64): %v", err)
	}
	i64Over := new(big.Int).Add(big.NewInt(math.MaxInt64), big.NewInt(1))
	i64Under := new(big.Int).Sub(big.NewInt(math.MinInt64), big.NewInt(1))
	if _, err := parsed.PackMethod("I64", i64Over); err == nil {
		t.Fatal("I64 accepted MaxInt64+1")
	}
	if _, err := parsed.PackMethod("I64", i64Under); err == nil {
		t.Fatal("I64 accepted MinInt64-1")
	}
	if _, err := parsed.PackMethod("I64", common.FromUint64(uint64(math.MaxInt64)+1)); err == nil {
		t.Fatal("I64 accepted Uint256(MaxInt64+1)")
	}
}

func TestABIUnpackRejectsNonEmptyInterfaceSliceWithoutPanic(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[{"type":"function","name":"Fuse","inputs":[{"name":"beneficiary","type":"address"}]}]`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := parsed.PackMethod("Fuse", types.PlasmaContract)
	if err != nil {
		t.Fatal(err)
	}

	// *[]any succeeds
	var anySlice []any
	if err := parsed.UnpackMethod(&anySlice, "Fuse", data); err != nil || len(anySlice) != 1 || anySlice[0] != types.PlasmaContract {
		t.Fatalf("UnpackMethod(*[]any) = (%v, %v)", anySlice, err)
	}

	// *[]fmt.Stringer and *[]error must return an error cleanly without panicking!
	var stringers []fmt.Stringer
	if err := parsed.UnpackMethod(&stringers, "Fuse", data); err == nil {
		t.Fatal("expected error when unpacking into *[]fmt.Stringer")
	}
	var errs []error
	if err := parsed.UnpackMethod(&errs, "Fuse", data); err == nil {
		t.Fatal("expected error when unpacking into *[]error")
	}
}

func TestABIVariableErrorsWrapErrInvalidVariableData(t *testing.T) {
	t.Parallel()

	parsed, err := ParseJSON([]byte(`[
		{"type":"function","name":"Fuse","inputs":[{"name":"beneficiary","type":"address"}]},
		{"type":"variable","name":"fusedAmount","inputs":[{"name":"amount","type":"uint256"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	var amt common.Uint256
	if err := parsed.UnpackVariable(&amt, "fusedAmount", []byte{0xde, 0xad, 0xbe, 0xef}); !errors.Is(err, ErrInvalidVariableData) {
		t.Fatalf("UnpackVariable(corrupt) = %v, want ErrInvalidVariableData", err)
	}
	if _, err := parsed.PackVariable("fusedAmount", "not-a-uint256"); !errors.Is(err, ErrInvalidVariableData) {
		t.Fatalf("PackVariable(bad arg) = %v, want ErrInvalidVariableData", err)
	}
	if err := parsed.UnpackVariable(&amt, "doesNotExist", []byte{0x01}); !errors.Is(err, ErrVariableNotFound) {
		t.Fatalf("UnpackVariable(missing) = %v, want ErrVariableNotFound", err)
	}

	// Method unpack failures MUST NOT wrap ErrInvalidVariableData (user calldata != corrupt DB).
	var addr types.Address
	fuseID := parsed.Methods["Fuse"].id
	badCall := append([]byte(nil), fuseID[:]...)
	badCall = append(badCall, 0x01, 0x02)
	if err := parsed.UnpackMethod(&addr, "Fuse", badCall); err == nil || errors.Is(err, ErrInvalidVariableData) {
		t.Fatalf("UnpackMethod(corrupt) = %v, must fail without ErrInvalidVariableData", err)
	}
}
