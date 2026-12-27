package nom

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/codec/proto"
	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func sampleHash(b byte) types.Hash {
	var h types.Hash
	for i := range h {
		h[i] = b + byte(i)
	}
	return h
}

func sampleAddr(cls, b byte) types.Address {
	var a types.Address
	a[0] = cls
	for i := 1; i < len(a); i++ {
		a[i] = b + byte(i)
	}
	return a
}

func sampleAccountBlock() *AccountBlock {
	pub := bytes.Repeat([]byte{0xaa}, 32)
	sig := bytes.Repeat([]byte{0xbb}, 64)
	ab := &AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            BlockTypeUserSend,
		PreviousHash:         sampleHash(0x10),
		Height:               42,
		MomentumAcknowledged: types.HashHeight{Hash: sampleHash(0x20), Height: 14_567_887},
		Address:              sampleAddr(0x00, 0x30),
		ToAddress:            types.PlasmaContract,
		Amount:               common.FromUint64(1_000_000_000),
		TokenStandard:        types.QsrTokenStandard,
		FromBlockHash:        types.ZeroHash,
		Data:                 []byte{0x5a, 0xc9, 0x42, 0xe8, 0x01, 0x02},
		FusedPlasma:          52_500,
		Difficulty:           150_000,
		Nonce:                Nonce{Data: [8]byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}},
		BasePlasma:           52_500,
		TotalPlasma:          52_600,
		ChangesHash:          sampleHash(0x40),
		PublicKey:            pub,
		Signature:            sig,
	}
	ab.Hash = ab.ComputeHash()
	return ab
}

func TestNonceCodecsAndRLPQuirk(t *testing.T) {
	t.Parallel()

	n := Nonce{Data: [8]byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}}
	if n.Copy() != n {
		t.Fatalf("Copy mismatch")
	}
	if n.String() != "0123456789abcdef" {
		t.Fatalf("String() = %q", n.String())
	}
	if p, err := ParseNonce("0123456789abcdef"); err != nil || p != n {
		t.Fatalf("ParseNonce = (%v, %v)", p, err)
	}
	if _, err := ParseNonce("0x0123456789abcdef"); !errors.Is(err, ErrInvalidNonceHex) {
		t.Fatalf("ParseNonce with 0x err = %v", err)
	}
	if _, err := ParseNonce("zz23456789abcdef"); !errors.Is(err, ErrInvalidNonceHex) {
		t.Fatalf("ParseNonce invalid hex err = %v", err)
	}

	raw := n.Serialize()
	if len(raw) != 8 {
		t.Fatalf("Serialize len = %d, want 8", len(raw))
	}
	if d, err := DeserializeNonce(raw); err != nil || d != n {
		t.Fatalf("DeserializeNonce = (%v, %v)", d, err)
	}
	if _, err := DeserializeNonce(make([]byte, 7)); !errors.Is(err, ErrInvalidNonceLength) {
		t.Fatalf("DeserializeNonce(7B) err = %v", err)
	}

	// Text & JSON marshaling.
	txt, err := n.MarshalText()
	if err != nil || string(txt) != "0123456789abcdef" {
		t.Fatalf("MarshalText = (%q, %v)", txt, err)
	}
	var nTxt Nonce
	if err := nTxt.UnmarshalText(txt); err != nil || nTxt != n {
		t.Fatalf("UnmarshalText = (%v, %v)", nTxt, err)
	}
	if err := nTxt.UnmarshalText([]byte("short")); !errors.Is(err, ErrInvalidNonceHex) {
		t.Fatalf("UnmarshalText(short) err = %v", err)
	}

	js, err := n.MarshalJSON()
	if err != nil || string(js) != `"0123456789abcdef"` {
		t.Fatalf("MarshalJSON = (%s, %v)", js, err)
	}
	var nJSON Nonce
	if err := nJSON.UnmarshalJSON(js); err != nil || nJSON != n {
		t.Fatalf("UnmarshalJSON = (%v, %v)", nJSON, err)
	}
	if err := nJSON.UnmarshalJSON([]byte("null")); err != nil || nJSON != n {
		t.Fatalf("UnmarshalJSON(null) = (%v, %v)", nJSON, err)
	}

	// Exact Zenon RLP Nonce layout: [[Data(8B)]] == 0xc9 0x88 || Data[0..8] (10 bytes).
	rlpBytes := n.EncodeRLP()
	wantRLP := append([]byte{0xc9, 0x88}, n.Data[:]...)
	if len(rlpBytes) != 10 || !bytes.Equal(rlpBytes, wantRLP) {
		t.Fatalf("Nonce RLP = %x, want %x", rlpBytes, wantRLP)
	}
	gotRLP, rest, err := DecodeNonceRLP(rlpBytes)
	if err != nil || len(rest) != 0 || gotRLP != n {
		t.Fatalf("DecodeNonceRLP = (%v, rest=%d, err=%v)", gotRLP, len(rest), err)
	}
	// Reject flat 8-byte string (not wrapped in list) and 2-element list.
	if _, _, err := DecodeNonceRLP(rlp.AppendBytes(nil, n.Data[:])); !errors.Is(err, rlp.ErrExpectedList) {
		t.Fatalf("DecodeNonceRLP(flat string) err = %v, want ErrExpectedList", err)
	}
	extraList := rlp.AppendList(nil, append(rlp.AppendBytes(nil, n.Data[:]), 0x01))
	if _, _, err := DecodeNonceRLP(extraList); !errors.Is(err, ErrInvalidNonceRLP) {
		t.Fatalf("DecodeNonceRLP(extra elem) err = %v, want ErrInvalidNonceRLP", err)
	}
}

func TestProtoHelpersAndAccountHeaderNestedRLP(t *testing.T) {
	t.Parallel()

	// AddressProto always encodes 20 bytes even for ZeroAddress.
	apZero := AppendAddressProto(nil, types.ZeroAddress)
	if len(apZero) != 22 {
		t.Fatalf("ZeroAddress AddressProto len = %d, want 22", len(apZero))
	}
	if a, err := DecodeAddressProto(apZero); err != nil || a != types.ZeroAddress {
		t.Fatalf("DecodeAddressProto(zero) = (%v, %v)", a, err)
	}
	if _, err := DecodeAddressProto(nil); !errors.Is(err, ErrInvalidAddressProto) {
		t.Fatalf("DecodeAddressProto(nil) err = %v", err)
	}

	// HashProto always encodes 32 bytes even for ZeroHash.
	hpZero := AppendHashProto(nil, types.ZeroHash)
	if len(hpZero) != 34 {
		t.Fatalf("ZeroHash HashProto len = %d, want 34", len(hpZero))
	}
	if h, err := DecodeHashProto(hpZero); err != nil || h != types.ZeroHash {
		t.Fatalf("DecodeHashProto(zero) = (%v, %v)", h, err)
	}
	if _, err := DecodeHashProto(nil); !errors.Is(err, ErrInvalidHashProto) {
		t.Fatalf("DecodeHashProto(nil) err = %v", err)
	}

	// HashHeightProto omits height == 0, encodes height > 0, skips unknown tags.
	hh0 := types.HashHeight{Hash: sampleHash(0x01), Height: 0}
	hh0Bytes := SerializeHashHeightProto(hh0)
	if len(hh0Bytes) != 36 { // tag 1 (1B) + len 34 (1B) + HashProto (34B)
		t.Fatalf("HashHeightProto(height=0) len = %d, want 36", len(hh0Bytes))
	}
	if got, err := DeserializeHashHeightProto(proto.AppendTagVarint(hh0Bytes, 99, 1)); err != nil || got != hh0 {
		t.Fatalf("DeserializeHashHeightProto(zero+unknown) = (%v, %v)", got, err)
	}

	hh1 := types.HashHeight{Hash: sampleHash(0x02), Height: 14_567_887}
	if got, err := DeserializeHashHeightProto(SerializeHashHeightProto(hh1)); err != nil || got != hh1 {
		t.Fatalf("HashHeightProto roundtrip = (%v, %v)", got, err)
	}
	if _, err := DeserializeHashHeightProto(nil); !errors.Is(err, ErrInvalidHashHeightProto) {
		t.Fatalf("empty HashHeightProto err = %v", err)
	}

	// AccountHeaderProto roundtrip.
	ah := types.AccountHeader{Address: types.PillarContract, HashHeight: hh1}
	ahProto := SerializeAccountHeaderProto(ah)
	if got, err := DeserializeAccountHeaderProto(ahProto); err != nil || got != ah {
		t.Fatalf("AccountHeaderProto roundtrip = (%v, %v)", got, err)
	}
	if _, err := DeserializeAccountHeaderProto(nil); !errors.Is(err, ErrInvalidAccountHeaderProto) {
		t.Fatalf("empty AccountHeaderProto err = %v", err)
	}

	// AccountHeader NESTED 2-element RLP list check: [Address(20B), [Hash(32B), Height]]!
	ahRLP := AppendAccountHeaderRLP(nil, ah)
	outer, rest, err := rlp.SplitList(ahRLP)
	if err != nil || len(rest) != 0 {
		t.Fatalf("AccountHeader outer SplitList failed: %v", err)
	}
	addrBytes, rem, err := rlp.SplitString(outer)
	if err != nil || len(addrBytes) != 20 {
		t.Fatalf("AccountHeader elem 0 not 20B address: len=%d err=%v", len(addrBytes), err)
	}
	// Element 1 MUST be a nested list (NOT a flat 32B string!).
	hhInner, rem, err := rlp.SplitList(rem)
	if err != nil || len(rem) != 0 {
		t.Fatalf("AccountHeader elem 1 must be nested HashHeight list: rem=%d err=%v", len(rem), err)
	}
	hashBytes, hhRem, err := rlp.SplitString(hhInner)
	if err != nil || len(hashBytes) != 32 {
		t.Fatalf("AccountHeader nested hash: len=%d err=%v", len(hashBytes), err)
	}
	gotHeight, hhRem, err := rlp.DecodeUint64(hhRem)
	if err != nil || len(hhRem) != 0 || gotHeight != ah.Height {
		t.Fatalf("AccountHeader nested height = (%d, %v)", gotHeight, err)
	}
	gotAH, rest, err := DecodeAccountHeaderRLP(ahRLP)
	if err != nil || len(rest) != 0 || gotAH != ah {
		t.Fatalf("DecodeAccountHeaderRLP = (%v, %v)", gotAH, err)
	}

	// Verify flat 3-element list [Address, Hash, Height] is REJECTED!
	var flatPayload []byte
	flatPayload = rlp.AppendBytes(flatPayload, ah.Address[:])
	flatPayload = rlp.AppendBytes(flatPayload, ah.Hash[:])
	flatPayload = rlp.AppendUint64(flatPayload, ah.Height)
	flatRLP := rlp.AppendList(nil, flatPayload)
	if _, _, err := DecodeAccountHeaderRLP(flatRLP); !errors.Is(err, rlp.ErrExpectedList) {
		t.Fatalf("flat AccountHeader RLP err = %v, want ErrExpectedList", err)
	}
}

func TestAccountBlockComputeHashExactPreimageAndZeroAllocs(t *testing.T) {
	ab := sampleAccountBlock()

	// Check BlockType predicates.
	if !ab.IsSendBlock() || ab.IsReceiveBlock() {
		t.Fatalf("UserSend predicates wrong")
	}
	for _, bt := range []uint64{BlockTypeGenesisReceive, BlockTypeUserReceive, BlockTypeContractReceive} {
		if IsSendBlockType(bt) || !IsReceiveBlockType(bt) {
			t.Fatalf("receive blockType %d predicates wrong", bt)
		}
	}
	if !IsSendBlockType(BlockTypeContractSend) || IsReceiveBlockType(BlockTypeContractSend) {
		t.Fatalf("ContractSend predicates wrong")
	}

	// Independently construct the exact 306-byte preimage from spec/03 §2.3.
	emptySHA3, _ := hex.DecodeString("a7ffc6f8bf1ed76651c14756a061d662f580ff4de43b49fa82d80a4b80f8434a")
	buildRefPreimage := func(b *AccountBlock) []byte {
		var buf []byte
		be8 := func(v uint64) []byte {
			var x [8]byte
			binary.BigEndian.PutUint64(x[:], v)
			return x[:]
		}
		buf = append(buf, be8(b.Version)...)
		buf = append(buf, be8(b.ChainIdentifier)...)
		buf = append(buf, be8(b.BlockType)...)
		buf = append(buf, b.PreviousHash[:]...)
		buf = append(buf, be8(b.Height)...)
		buf = append(buf, b.MomentumAcknowledged.Hash[:]...)
		buf = append(buf, be8(b.MomentumAcknowledged.Height)...)
		buf = append(buf, b.Address[:]...)
		buf = append(buf, b.ToAddress[:]...)
		amt := b.Amount.ToBytes32()
		buf = append(buf, amt[:]...)
		buf = append(buf, b.TokenStandard[:]...)
		buf = append(buf, b.FromBlockHash[:]...)
		if len(b.DescendantBlocks) == 0 {
			buf = append(buf, emptySHA3...)
		} else {
			var allDesc []byte
			for _, d := range b.DescendantBlocks {
				allDesc = append(allDesc, d.Hash[:]...)
			}
			dh := crypto.SHA3256(allDesc)
			buf = append(buf, dh[:]...)
		}
		dataH := crypto.SHA3256(b.Data)
		buf = append(buf, dataH[:]...)
		buf = append(buf, be8(b.FusedPlasma)...)
		buf = append(buf, be8(b.Difficulty)...)
		buf = append(buf, b.Nonce.Data[:]...)
		return buf
	}

	ref := buildRefPreimage(ab)
	if len(ref) != 306 {
		t.Fatalf("reference preimage len = %d, want 306", len(ref))
	}
	wantHash := types.Hash(crypto.SHA3256(ref))
	gotHash := ab.ComputeHash()
	if gotHash != wantHash {
		t.Fatalf("ComputeHash() = %s, want %s", gotHash, wantHash)
	}

	// Prove empty DescendantBlocks does NOT hash ZeroHash.
	wrongRef := append([]byte(nil), ref...)
	copy(wrongRef[218:250], types.ZeroHash[:])
	if gotHash == types.Hash(crypto.SHA3256(wrongRef)) {
		t.Fatalf("empty DescendantBlocks matched ZeroHash instead of SHA3-256(\"\")")
	}

	// Verify excluded fields do NOT change ComputeHash.
	mut := ab.Copy()
	mut.Hash = sampleHash(0x99)
	mut.BasePlasma = 999
	mut.TotalPlasma = 888
	mut.ChangesHash = sampleHash(0x88)
	mut.PublicKey = []byte{1, 2, 3}
	mut.Signature = []byte{4, 5, 6}
	if mut.ComputeHash() != gotHash {
		t.Fatalf("excluded fields changed AccountBlock.ComputeHash()")
	}

	// Verify non-empty DescendantBlocks hashes concatenation of child hashes.
	child1 := sampleAccountBlock()
	child1.Height = 1
	child1.Hash = child1.ComputeHash()
	child2 := sampleAccountBlock()
	child2.Height = 2
	child2.Hash = child2.ComputeHash()
	parent := ab.Copy()
	parent.BlockType = BlockTypeContractReceive
	parent.DescendantBlocks = []*AccountBlock{child1, child2}
	wantParentHash := types.Hash(crypto.SHA3256(buildRefPreimage(parent)))
	if parent.ComputeHash() != wantParentHash {
		t.Fatalf("ComputeHash with descendants mismatch")
	}

	// Verify 0 allocs/op on ComputeHash.
	if allocs := testing.AllocsPerRun(500, func() { _ = ab.ComputeHash() }); allocs != 0 {
		t.Fatalf("AccountBlock.ComputeHash allocated %.2f allocs/op, want 0", allocs)
	}
}

func TestAccountBlockProtoRLPJSONAndTag16Skip(t *testing.T) {
	t.Parallel()

	ab := sampleAccountBlock()
	child := sampleAccountBlock()
	child.BlockType = BlockTypeContractSend
	child.Amount = common.ZeroUint256() // test 0 amount: 32 zero bytes in proto, 0x80 in RLP, "0" in JSON!
	child.Data = nil
	child.PublicKey = nil
	child.Signature = nil
	child.Hash = child.ComputeHash()
	ab.DescendantBlocks = []*AccountBlock{child}
	ab.Hash = ab.ComputeHash()

	// 1. Protobuf round-trip + verify tag 16 is never emitted + unknown tag 16 is skipped on decode.
	pb, err := ab.SerializeProto()
	if err != nil {
		t.Fatalf("SerializeProto: %v", err)
	}
	pos := 0
	var sawTag10Len32 bool
	for pos < len(pb) {
		num, typ, tn, err := proto.ConsumeTag(pb[pos:])
		if err != nil {
			t.Fatalf("ConsumeTag: %v", err)
		}
		if num == 16 {
			t.Fatalf("AccountBlockProto must skip tag 16")
		}
		pos += tn
		if num == 10 {
			raw, vn, err := proto.ConsumeBytes(pb[pos:])
			if err != nil {
				t.Fatalf("tag 10 bytes: %v", err)
			}
			if len(raw) != 32 {
				t.Fatalf("tag 10 amount len = %d, want 32", len(raw))
			}
			sawTag10Len32 = true
			pos += vn
			continue
		}
		sn, err := proto.SkipField(pb[pos:], num, typ)
		if err != nil {
			t.Fatalf("SkipField: %v", err)
		}
		pos += sn
	}
	if !sawTag10Len32 {
		t.Fatalf("tag 10 not emitted")
	}

	// Inject unknown tag 16 and verify DeserializeAccountBlockProto skips it cleanly.
	pbWithTag16 := proto.AppendTagVarint(append([]byte(nil), pb...), 16, 12345)
	gotPB, err := DeserializeAccountBlockProto(pbWithTag16)
	if err != nil {
		t.Fatalf("DeserializeAccountBlockProto: %v", err)
	}
	if !gotPB.EqualBytes(ab) {
		t.Fatalf("Proto roundtrip mismatch")
	}
	// Reject amount > 32 bytes in protobuf.
	badAmtPB := proto.AppendTagBytes(append([]byte(nil), pb...), 10, make([]byte, 33))
	if _, err := DeserializeAccountBlockProto(badAmtPB); !errors.Is(err, common.ErrInvalidUint256Bytes) {
		t.Fatalf("proto 33B amount err = %v, want ErrInvalidUint256Bytes", err)
	}

	// 2. RLP round-trip + Amount >= 2^255 rejection.
	rlpBytes, err := ab.EncodeRLP()
	if err != nil {
		t.Fatalf("EncodeRLP: %v", err)
	}
	if err := rlp.Validate(rlpBytes); err != nil {
		t.Fatalf("rlp.Validate(AccountBlock): %v", err)
	}
	gotRLP, err := DecodeAccountBlockRLP(rlpBytes)
	if err != nil {
		t.Fatalf("DecodeAccountBlockRLP: %v", err)
	}
	if !gotRLP.EqualBytes(ab) {
		t.Fatalf("RLP roundtrip mismatch")
	}
	if _, err := DecodeAccountBlockRLP(append(append([]byte(nil), rlpBytes...), 0x00)); !errors.Is(err, rlp.ErrTrailingBytes) {
		t.Fatalf("RLP trailing byte err = %v", err)
	}
	// Amount == 2^255 decodes on RLP wire (matching go-zenon go-ethereum/rlp;
	// consensus MaxAmount 2^255-1 is enforced in verifier, not RLP decode).
	badAmtBlk := sampleAccountBlock()
	badAmtBlk.Amount = common.Uint256{0, 0, 0, 1 << 63}
	badAmtRLP, err := badAmtBlk.EncodeRLP()
	if err != nil {
		t.Fatalf("EncodeRLP(2^255): %v", err)
	}
	dec255, err := DecodeAccountBlockRLP(badAmtRLP)
	if err != nil || dec255.Amount != badAmtBlk.Amount {
		t.Fatalf("DecodeAccountBlockRLP(2^255) = (%v, %v), want exact round-trip", dec255, err)
	}
	// Null elements inside descendantBlocks JSON array are rejected (matching go-zenon).
	if err := (&AccountBlock{}).UnmarshalJSON([]byte(`{"nonce":"0123456789abcdef","descendantBlocks":[null]}`)); err == nil {
		t.Fatal("UnmarshalJSON accepted null descendantBlock")
	}

	// 3. JSON round-trip + schema checks (nil vs empty []byte, proto->null vs RLP->"", usedPlasma, required nonce, >77 digits, case-folding).
	js, err := ab.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	if !jsonx.IsValidJSONBytes(js) {
		t.Fatalf("AccountBlock JSON is invalid: %s", js)
	}
	// Verify child with nil Data/PublicKey/Signature marshals null (Go encoding/json semantics).
	childJS, err := child.MarshalJSON()
	if err != nil {
		t.Fatalf("child MarshalJSON: %v", err)
	}
	if !strings.Contains(string(childJS), `"data":null`) {
		t.Fatalf("nil Data must marshal as null, got: %s", childJS)
	}
	if !strings.Contains(string(childJS), `"publicKey":null`) || !strings.Contains(string(childJS), `"signature":null`) {
		t.Fatalf("nil PublicKey/Signature must marshal as null, got: %s", childJS)
	}
	if !strings.Contains(string(childJS), `"usedPlasma":52600`) {
		t.Fatalf("TotalPlasma must marshal as usedPlasma, got: %s", childJS)
	}
	// Proto round-trip of empty Data/PublicKey/Signature leaves nil -> marshals null.
	childPB, err := child.SerializeProto()
	if err != nil {
		t.Fatalf("child.SerializeProto: %v", err)
	}
	childFromPB, err := DeserializeAccountBlockProto(childPB)
	if err != nil {
		t.Fatalf("DeserializeAccountBlockProto(child): %v", err)
	}
	childFromPBJS, err := childFromPB.MarshalJSON()
	if err != nil {
		t.Fatalf("childFromPB.MarshalJSON: %v", err)
	}
	if !strings.Contains(string(childFromPBJS), `"data":null`) ||
		!strings.Contains(string(childFromPBJS), `"publicKey":null`) ||
		!strings.Contains(string(childFromPBJS), `"signature":null`) {
		t.Fatalf("proto empty byte slices must marshal null, got: %s", childFromPBJS)
	}
	// RLP round-trip of empty Data/PublicKey/Signature yields []byte{} -> marshals "".
	childRLP, err := child.EncodeRLP()
	if err != nil {
		t.Fatalf("child.EncodeRLP: %v", err)
	}
	childFromRLP, err := DecodeAccountBlockRLP(childRLP)
	if err != nil {
		t.Fatalf("DecodeAccountBlockRLP(child): %v", err)
	}
	childFromRLPJS, err := childFromRLP.MarshalJSON()
	if err != nil {
		t.Fatalf("childFromRLP.MarshalJSON: %v", err)
	}
	if !strings.Contains(string(childFromRLPJS), `"data":""`) ||
		!strings.Contains(string(childFromRLPJS), `"publicKey":""`) ||
		!strings.Contains(string(childFromRLPJS), `"signature":""`) {
		t.Fatalf("RLP empty byte slices must marshal \"\", got: %s", childFromRLPJS)
	}
	// Empty non-nil Data/PublicKey/Signature marshal as "".
	emptySliceBlk := child.Copy()
	emptySliceBlk.Data = []byte{}
	emptySliceBlk.PublicKey = []byte{}
	emptySliceBlk.Signature = []byte{}
	emptySliceJS, _ := emptySliceBlk.MarshalJSON()
	if !strings.Contains(string(emptySliceJS), `"data":""`) ||
		!strings.Contains(string(emptySliceJS), `"publicKey":""`) ||
		!strings.Contains(string(emptySliceJS), `"signature":""`) {
		t.Fatalf("empty slice Data/PublicKey/Signature must marshal as \"\", got: %s", emptySliceJS)
	}

	var gotJSON AccountBlock
	if err := gotJSON.UnmarshalJSON(js); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	if !gotJSON.EqualBytes(ab) {
		t.Fatalf("JSON roundtrip mismatch")
	}

	// Case-insensitive keys, duplicate last-wins, required nonce, and >77-char amount rejection.
	foldedJSON := []byte(`{"VERSION": 1, "version": 2, "AMOUNT": "10", "amount": "99", "USEDPLASMA": 777, "NONCE": "0123456789abcdef", "unknownField": {"a":1}}`)
	var folded AccountBlock
	if err := folded.UnmarshalJSON(foldedJSON); err != nil {
		t.Fatalf("folded UnmarshalJSON: %v", err)
	}
	if folded.Version != 2 || folded.Amount != common.FromUint64(99) || folded.TotalPlasma != 777 || folded.Nonce.String() != "0123456789abcdef" {
		t.Fatalf("folded block = (v=%d, amt=%s, total=%d, nonce=%s)", folded.Version, folded.Amount, folded.TotalPlasma, folded.Nonce)
	}
	// P0-08: Require nonce on AccountBlock.UnmarshalJSON (missing/null nonce, {}, null, {} descendant).
	badNonceJSONs := []string{
		`{}`,
		`null`,
		`{"version":1}`,
		`{"nonce":null}`,
		`{"nonce":"0123456789abcdef","nonce":null}`,
		`{"nonce":"0123456789abcdef","descendantBlocks":[{}]}`,
		`{"nonce":"0123456789abcdef","descendantBlocks":[{"nonce":null}]}`,
	}
	for _, raw := range badNonceJSONs {
		if err := (&AccountBlock{}).UnmarshalJSON([]byte(raw)); !errors.Is(err, ErrInvalidNonceHex) {
			t.Fatalf("AccountBlock.UnmarshalJSON(%s) err = %v, want ErrInvalidNonceHex", raw, err)
		}
	}
	// Leading '+' counts toward 77-char MaxAmountDigits cap.
	plus76 := []byte(`{"nonce":"0000000000000000","amount":"+` + strings.Repeat("9", 76) + `"}`)
	var okPlus AccountBlock
	if err := okPlus.UnmarshalJSON(plus76); err != nil || okPlus.Amount.String() != strings.Repeat("9", 76) {
		t.Fatalf("+76 nines UnmarshalJSON = (%s, %v)", okPlus.Amount, err)
	}
	plus77 := []byte(`{"nonce":"0000000000000000","amount":"+` + strings.Repeat("9", 77) + `"}`)
	if err := (&AccountBlock{}).UnmarshalJSON(plus77); !errors.Is(err, jsonx.ErrAmountTooManyDigits) {
		t.Fatalf("+77 nines amount err = %v, want ErrAmountTooManyDigits", err)
	}
	tooManyDigits := []byte(`{"nonce":"0000000000000000","amount":"` + strings.Repeat("9", 78) + `"}`)
	if err := (&AccountBlock{}).UnmarshalJSON(tooManyDigits); !errors.Is(err, jsonx.ErrAmountTooManyDigits) {
		t.Fatalf("78-digit amount err = %v, want ErrAmountTooManyDigits", err)
	}
}

func TestAccountBlockDepth10000IterativeAllCodecs(t *testing.T) {
	t.Parallel()

	// Build a chain of depth == MaxDescendantDepth (10,000) iteratively.
	const depth = MaxDescendantDepth
	buildChain := func(d int) *AccountBlock {
		leaf := &AccountBlock{
			Version:         1,
			ChainIdentifier: 1,
			BlockType:       BlockTypeContractSend,
			Height:          uint64(d),
			TokenStandard:   types.ZnnTokenStandard,
		}
		leaf.Hash = leaf.ComputeHash()
		cur := leaf
		for level := d - 1; level >= 0; level-- {
			p := &AccountBlock{
				Version:          1,
				ChainIdentifier:  1,
				BlockType:        BlockTypeContractReceive,
				Height:           uint64(level),
				TokenStandard:    types.ZeroTokenStandard,
				DescendantBlocks: []*AccountBlock{cur},
			}
			p.Hash = p.ComputeHash()
			cur = p
		}
		return cur
	}

	root := buildChain(depth)

	// 1. Iterative Copy + EqualBytes at depth 10,000.
	copied := root.Copy()
	if !copied.EqualBytes(root) {
		t.Fatalf("Copy/EqualBytes failed at depth %d", depth)
	}

	// 2. Iterative Protobuf round-trip at depth 10,000.
	pb, err := root.SerializeProto()
	if err != nil {
		t.Fatalf("SerializeProto depth %d: %v", depth, err)
	}
	gotPB, err := DeserializeAccountBlockProto(pb)
	if err != nil {
		t.Fatalf("DeserializeAccountBlockProto depth %d: %v", depth, err)
	}
	if !gotPB.EqualBytes(root) {
		t.Fatalf("Proto depth %d roundtrip mismatch", depth)
	}

	// 3. Iterative RLP round-trip at depth 10,000.
	rlpBytes, err := root.EncodeRLP()
	if err != nil {
		t.Fatalf("EncodeRLP depth %d: %v", depth, err)
	}
	gotRLP, err := DecodeAccountBlockRLP(rlpBytes)
	if err != nil {
		t.Fatalf("DecodeAccountBlockRLP depth %d: %v", depth, err)
	}
	if !gotRLP.EqualBytes(root) {
		t.Fatalf("RLP depth %d roundtrip mismatch", depth)
	}

	// 4. Iterative JSON round-trip at depth 10,000.
	js, err := root.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON depth %d: %v", depth, err)
	}
	var gotJSON AccountBlock
	if err := gotJSON.UnmarshalJSON(js); err != nil {
		t.Fatalf("UnmarshalJSON depth %d: %v", depth, err)
	}
	if !gotJSON.EqualBytes(root) {
		t.Fatalf("JSON depth %d roundtrip mismatch", depth)
	}

	// 5. Depth 10,001 MUST be rejected across ALL codecs!
	tooDeep := &AccountBlock{
		Version:          1,
		ChainIdentifier:  1,
		BlockType:        BlockTypeContractReceive,
		DescendantBlocks: []*AccountBlock{root},
	}
	if _, err := tooDeep.SerializeProto(); !errors.Is(err, ErrMaxDescendantDepth) {
		t.Fatalf("SerializeProto depth 10001 err = %v, want ErrMaxDescendantDepth", err)
	}
	if _, err := tooDeep.EncodeRLP(); !errors.Is(err, ErrMaxDescendantDepth) {
		t.Fatalf("EncodeRLP depth 10001 err = %v, want ErrMaxDescendantDepth", err)
	}
	if _, err := tooDeep.MarshalJSON(); !errors.Is(err, ErrMaxDescendantDepth) {
		t.Fatalf("MarshalJSON depth 10001 err = %v, want ErrMaxDescendantDepth", err)
	}

	// Also verify decoders reject depth 10,001 when given wire bytes directly.
	pb10001 := proto.AppendTagBytes(append([]byte(nil), pb...), 13, pb)
	if _, err := DeserializeAccountBlockProto(pb10001); !errors.Is(err, ErrMaxDescendantDepth) {
		t.Fatalf("DeserializeAccountBlockProto depth 10001 err = %v, want ErrMaxDescendantDepth", err)
	}
	// Construct a depth-10,001 RLP AccountBlock wrapping rlpBytes (depth 10,000) as its descendant.
	var wrapPayload []byte
	wrapPayload = rlp.AppendUint64(wrapPayload, 1)
	wrapPayload = rlp.AppendUint64(wrapPayload, 1)
	wrapPayload = rlp.AppendUint64(wrapPayload, BlockTypeContractReceive)
	wrapPayload = rlp.AppendBytes(wrapPayload, types.ZeroHash[:])
	wrapPayload = rlp.AppendBytes(wrapPayload, types.ZeroHash[:])
	wrapPayload = rlp.AppendUint64(wrapPayload, 0)
	wrapPayload = AppendHashHeightRLP(wrapPayload, types.ZeroHashHeight)
	wrapPayload = rlp.AppendBytes(wrapPayload, types.ZeroAddress[:])
	wrapPayload = rlp.AppendBytes(wrapPayload, types.ZeroAddress[:])
	wrapPayload = rlp.AppendUint256(wrapPayload, common.ZeroUint256())
	wrapPayload = rlp.AppendBytes(wrapPayload, types.ZeroTokenStandard[:])
	wrapPayload = rlp.AppendBytes(wrapPayload, types.ZeroHash[:])
	wrapPayload = rlp.AppendList(wrapPayload, rlpBytes) // depth-10,000 child => total depth 10,001
	wrapPayload = rlp.AppendBytes(wrapPayload, nil)
	wrapPayload = rlp.AppendUint64(wrapPayload, 0)
	wrapPayload = rlp.AppendUint64(wrapPayload, 0)
	wrapPayload = (Nonce{}).AppendRLP(wrapPayload)
	wrapPayload = rlp.AppendUint64(wrapPayload, 0)
	wrapPayload = rlp.AppendUint64(wrapPayload, 0)
	wrapPayload = rlp.AppendBytes(wrapPayload, types.ZeroHash[:])
	wrapPayload = rlp.AppendBytes(wrapPayload, nil)
	wrapPayload = rlp.AppendBytes(wrapPayload, nil)
	rlp10001 := rlp.AppendList(nil, wrapPayload)
	if _, err := DecodeAccountBlockRLP(rlp10001); !errors.Is(err, ErrMaxDescendantDepth) {
		t.Fatalf("DecodeAccountBlockRLP depth 10001 err = %v, want ErrMaxDescendantDepth", err)
	}
	js10001 := append(append([]byte(`{"version":1,"descendantBlocks":[`), js...), []byte(`]}`)...)
	if err := (&AccountBlock{}).UnmarshalJSON(js10001); !errors.Is(err, ErrMaxDescendantDepth) {
		t.Fatalf("UnmarshalJSON depth 10001 err = %v, want ErrMaxDescendantDepth", err)
	}
}

func TestMomentumComputeHashOptionalRLPAndGenesisWireStrip(t *testing.T) {
	// Verify MomentumContent sorts ascending by 60B AccountHeader.Bytes() (Address || Height || Hash).
	b1 := sampleAccountBlock()
	b1.Address = sampleAddr(0x00, 0x02)
	b1.Height = 10
	b1.Hash = sampleHash(0x01)

	b2 := sampleAccountBlock()
	b2.Address = sampleAddr(0x00, 0x01)
	b2.Height = 20
	b2.Hash = sampleHash(0x02)

	b3 := sampleAccountBlock()
	b3.Address = sampleAddr(0x00, 0x01)
	b3.Height = 5
	b3.Hash = sampleHash(0xff) // larger hash but smaller height -> MUST precede b2!

	content := NewMomentumContent([]*AccountBlock{b1, b2, b3})
	if len(content) != 3 || content[0] != b3.Header() || content[1] != b2.Header() || content[2] != b1.Header() {
		t.Fatalf("MomentumContent sort order wrong: %+v", content)
	}
	if len(content.Bytes()) != 3*types.AccountHeaderSize {
		t.Fatalf("MomentumContent.Bytes() len = %d", len(content.Bytes()))
	}

	m := &Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    sampleHash(0x50),
		Height:          100,
		TimestampUnix:   1_700_000_000,
		Data:            nil,
		Content:         content,
		ChangesHash:     sampleHash(0x60),
		PublicKey:       bytes.Repeat([]byte{0x11}, 32),
		Signature:       bytes.Repeat([]byte{0x22}, 64),
	}
	m.Hash = m.ComputeHash()

	// Verify exact 160B (v1) and 176B (v2) ComputeHash preimages.
	refMomHash := func(mm *Momentum) types.Hash {
		be8 := func(v uint64) []byte {
			var x [8]byte
			binary.BigEndian.PutUint64(x[:], v)
			return x[:]
		}
		var buf []byte
		buf = append(buf, be8(mm.Version)...)
		buf = append(buf, be8(mm.ChainIdentifier)...)
		buf = append(buf, mm.PreviousHash[:]...)
		buf = append(buf, be8(mm.Height)...)
		buf = append(buf, be8(mm.TimestampUnix)...)
		dh := crypto.SHA3256(mm.Data)
		buf = append(buf, dh[:]...)
		ch := crypto.SHA3256(mm.Content.Bytes())
		buf = append(buf, ch[:]...)
		buf = append(buf, mm.ChangesHash[:]...)
		if mm.Version >= 2 {
			buf = append(buf, be8(mm.NextFusionPrice)...)
			buf = append(buf, be8(mm.NextWorkPrice)...)
			if len(buf) != 176 {
				t.Fatalf("v2 preimage len = %d, want 176", len(buf))
			}
		} else if len(buf) != 160 {
			t.Fatalf("v1 preimage len = %d, want 160", len(buf))
		}
		return types.Hash(crypto.SHA3256(buf))
	}

	if m.Hash != refMomHash(m) {
		t.Fatalf("v1 Momentum.ComputeHash mismatch")
	}
	mV2 := m.Copy()
	mV2.Version = 2
	mV2.NextFusionPrice = 1_100
	mV2.NextWorkPrice = 1_200
	mV2.Hash = mV2.ComputeHash()
	if mV2.Hash != refMomHash(mV2) || mV2.Hash == m.Hash {
		t.Fatalf("v2 Momentum.ComputeHash mismatch")
	}

	// Verify 0 allocs/op on Momentum.ComputeHash (v1 and v2).
	if allocs := testing.AllocsPerRun(500, func() { _ = m.ComputeHash() }); allocs != 0 {
		t.Fatalf("v1 Momentum.ComputeHash allocated %.2f allocs/op, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(500, func() { _ = mV2.ComputeHash() }); allocs != 0 {
		t.Fatalf("v2 Momentum.ComputeHash allocated %.2f allocs/op, want 0", allocs)
	}

	// Protobuf round-trip (v1 and v2).
	for _, tc := range []*Momentum{m, mV2} {
		pb, err := tc.SerializeProto()
		if err != nil {
			t.Fatalf("Momentum.SerializeProto: %v", err)
		}
		got, err := DeserializeMomentumProto(proto.AppendTagVarint(pb, 99, 1))
		if err != nil {
			t.Fatalf("DeserializeMomentumProto: %v", err)
		}
		if got.Hash != tc.Hash || got.Version != tc.Version ||
			got.NextFusionPrice != tc.NextFusionPrice || got.NextWorkPrice != tc.NextWorkPrice ||
			len(got.Content) != len(tc.Content) || got.Timestamp() != tc.Timestamp() {
			t.Fatalf("Momentum proto roundtrip mismatch")
		}
	}

	// RLP 11 / 12 / 13 trailing-zero optional trim checks (spec/03 §3.2).
	countRLPListElems := func(raw []byte) int {
		inner, rest, err := rlp.SplitList(raw)
		if err != nil || len(rest) != 0 {
			t.Fatalf("SplitList failed: %v", err)
		}
		count := 0
		for len(inner) > 0 {
			_, _, next, err := rlp.Split(inner)
			if err != nil {
				t.Fatalf("Split elem %d: %v", count, err)
			}
			inner = next
			count++
		}
		return count
	}

	rlpCases := []struct {
		fusion, work uint64
		wantElems    int
	}{
		{0, 0, 11},
		{1_000, 0, 12},
		{0, 1_000, 13},
		{1_100, 1_200, 13},
	}
	for _, tc := range rlpCases {
		mm := mV2.Copy()
		mm.NextFusionPrice = tc.fusion
		mm.NextWorkPrice = tc.work
		enc, err := mm.EncodeRLP()
		if err != nil {
			t.Fatalf("Momentum.EncodeRLP: %v", err)
		}
		if gotElems := countRLPListElems(enc); gotElems != tc.wantElems {
			t.Fatalf("(fusion=%d, work=%d) RLP element count = %d, want %d", tc.fusion, tc.work, gotElems, tc.wantElems)
		}
		dec, err := DecodeMomentumRLP(enc)
		if err != nil {
			t.Fatalf("DecodeMomentumRLP: %v", err)
		}
		if dec.NextFusionPrice != tc.fusion || dec.NextWorkPrice != tc.work || len(dec.Content) != len(mm.Content) {
			t.Fatalf("DecodeMomentumRLP mismatch for (%d, %d)", tc.fusion, tc.work)
		}
	}
	// Reject 14-element Momentum RLP list.
	enc13, _ := mV2.EncodeRLP()
	inner13, _, _ := rlp.SplitList(enc13)
	enc14 := rlp.AppendList(nil, rlp.AppendUint64(append([]byte(nil), inner13...), 1))
	if _, err := DecodeMomentumRLP(enc14); !errors.Is(err, ErrInvalidMomentumRLP) {
		t.Fatalf("14-element Momentum RLP err = %v, want ErrInvalidMomentumRLP", err)
	}

	// Momentum JSON round-trip (P0-05: always emit nextFusionPrice/nextWorkPrice, nil vs []byte{} parity).
	mJS, err := mV2.MarshalJSON()
	if err != nil {
		t.Fatalf("Momentum.MarshalJSON: %v", err)
	}
	if !strings.Contains(string(mJS), `"timestamp":1700000000`) || !strings.Contains(string(mJS), `"data":null`) {
		t.Fatalf("Momentum JSON formatting: %s", mJS)
	}
	// v1 Momentum with 0 prices MUST still emit "nextFusionPrice":0 and "nextWorkPrice":0!
	mV1JS, err := m.MarshalJSON()
	if err != nil {
		t.Fatalf("v1 Momentum.MarshalJSON: %v", err)
	}
	if !strings.Contains(string(mV1JS), `"nextFusionPrice":0`) || !strings.Contains(string(mV1JS), `"nextWorkPrice":0`) {
		t.Fatalf("v1 Momentum JSON must always emit 0 prices, got: %s", mV1JS)
	}
	// Proto vs RLP empty byte slice round-trip parity on Momentum.
	mEmpty := m.Copy()
	mEmpty.Data = nil
	mEmpty.PublicKey = nil
	mEmpty.Signature = nil
	mEmptyPB, _ := mEmpty.SerializeProto()
	mFromPB, err := DeserializeMomentumProto(mEmptyPB)
	if err != nil {
		t.Fatalf("DeserializeMomentumProto(empty): %v", err)
	}
	mFromPBJS, _ := mFromPB.MarshalJSON()
	if !strings.Contains(string(mFromPBJS), `"data":null`) ||
		!strings.Contains(string(mFromPBJS), `"publicKey":null`) ||
		!strings.Contains(string(mFromPBJS), `"signature":null`) {
		t.Fatalf("Momentum proto empty bytes must marshal null, got: %s", mFromPBJS)
	}
	mEmptyRLP, _ := mEmpty.EncodeRLP()
	mFromRLP, err := DecodeMomentumRLP(mEmptyRLP)
	if err != nil {
		t.Fatalf("DecodeMomentumRLP(empty): %v", err)
	}
	mFromRLPJS, _ := mFromRLP.MarshalJSON()
	if !strings.Contains(string(mFromRLPJS), `"data":""`) ||
		!strings.Contains(string(mFromRLPJS), `"publicKey":""`) ||
		!strings.Contains(string(mFromRLPJS), `"signature":""`) {
		t.Fatalf("Momentum RLP empty bytes must marshal \"\", got: %s", mFromRLPJS)
	}
	var mFromJS Momentum
	if err := mFromJS.UnmarshalJSON(mJS); err != nil {
		t.Fatalf("Momentum.UnmarshalJSON: %v", err)
	}
	if mFromJS.Hash != mV2.Hash || mFromJS.TimestampUnix != mV2.TimestampUnix ||
		mFromJS.NextFusionPrice != mV2.NextFusionPrice || len(mFromJS.Content) != len(mV2.Content) {
		t.Fatalf("Momentum JSON roundtrip mismatch")
	}

	// DetailedMomentum RLP + JSON + Genesis Height-1 BlocksMsg wire strip check.
	dm := &DetailedMomentum{
		Momentum:      mV2.Copy(),
		AccountBlocks: []*AccountBlock{b3, b2, b1},
	}
	dmJSON, err := json.Marshal(dm)
	if err != nil || !strings.Contains(string(dmJSON), `"blocks":`) || !strings.Contains(string(dmJSON), `"momentum":`) {
		t.Fatalf("DetailedMomentum JSON = (%s, %v)", dmJSON, err)
	}
	dmRLP, err := dm.EncodeRLP()
	if err != nil {
		t.Fatalf("DetailedMomentum.EncodeRLP: %v", err)
	}
	gotDM, err := DecodeDetailedMomentumRLP(dmRLP)
	if err != nil {
		t.Fatalf("DecodeDetailedMomentumRLP: %v", err)
	}
	if gotDM.Momentum.Hash != dm.Momentum.Hash || len(gotDM.AccountBlocks) != 3 {
		t.Fatalf("DetailedMomentum RLP roundtrip mismatch")
	}

	// Genesis Height-1 wire rule: strips Content and AccountBlocks on wire WITHOUT mutating dm!
	genDM := &DetailedMomentum{
		Momentum:      m.Copy(),
		AccountBlocks: []*AccountBlock{b3, b2, b1},
	}
	genDM.Momentum.Height = 1
	genWire, err := genDM.EncodeBlocksMsgWireRLP()
	if err != nil {
		t.Fatalf("EncodeBlocksMsgWireRLP(height=1): %v", err)
	}
	// Original genDM must NOT have been mutated.
	if len(genDM.Momentum.Content) != 3 || len(genDM.AccountBlocks) != 3 {
		t.Fatalf("EncodeBlocksMsgWireRLP mutated original Genesis DetailedMomentum")
	}
	decodedGenWire, err := DecodeDetailedMomentumRLP(genWire)
	if err != nil {
		t.Fatalf("DecodeDetailedMomentumRLP(genesis wire): %v", err)
	}
	if len(decodedGenWire.Momentum.Content) != 0 || len(decodedGenWire.AccountBlocks) != 0 {
		t.Fatalf("Genesis BlocksMsg wire did not strip content/blocks: content=%d blocks=%d",
			len(decodedGenWire.Momentum.Content), len(decodedGenWire.AccountBlocks))
	}

	// Non-genesis (Height == 2) preserves Content and AccountBlocks on EncodeBlocksMsgWireRLP.
	nonGenDM := &DetailedMomentum{
		Momentum:      m.Copy(),
		AccountBlocks: []*AccountBlock{b3},
	}
	nonGenDM.Momentum.Height = 2
	nonGenWire, err := nonGenDM.EncodeBlocksMsgWireRLP()
	if err != nil {
		t.Fatalf("EncodeBlocksMsgWireRLP(height=2): %v", err)
	}
	decodedNonGen, err := DecodeDetailedMomentumRLP(nonGenWire)
	if err != nil || len(decodedNonGen.Momentum.Content) != 3 || len(decodedNonGen.AccountBlocks) != 1 {
		t.Fatalf("Height=2 wire unexpectedly stripped content/blocks: %v", err)
	}
}

func TestDeserializeMomentumHeaderProto(t *testing.T) {
	content := make(MomentumContent, 1_200)
	for i := range content {
		var h types.Hash
		h[0] = byte(i)
		h[1] = byte(i >> 8)
		var addr types.Address
		addr[0] = byte(i % 200)
		content[i] = types.AccountHeader{
			Address:    addr,
			HashHeight: types.HashHeight{Hash: h, Height: uint64(i + 1)},
		}
	}
	m := &Momentum{
		Version:         2,
		ChainIdentifier: 73404,
		PreviousHash:    sampleHash(0x11),
		Height:          42,
		TimestampUnix:   1_770_000_000,
		Data:            []byte("high-tps"),
		Content:         content,
		ChangesHash:     sampleHash(0x22),
		PublicKey:       bytes.Repeat([]byte{0xab}, 32),
		Signature:       bytes.Repeat([]byte{0xcd}, 64),
		NextFusionPrice: 1_070,
		NextWorkPrice:   1_010,
	}
	m.Hash = m.ComputeHash()

	raw, err := m.SerializeProto()
	if err != nil {
		t.Fatalf("SerializeProto: %v", err)
	}
	full, err := DeserializeMomentumProto(raw)
	if err != nil {
		t.Fatalf("DeserializeMomentumProto: %v", err)
	}
	hdr, err := DeserializeMomentumHeaderProto(raw)
	if err != nil {
		t.Fatalf("DeserializeMomentumHeaderProto: %v", err)
	}
	if len(hdr.Content) != 0 {
		t.Fatalf("DeserializeMomentumHeaderProto populated Content len=%d, want 0", len(hdr.Content))
	}
	if hdr.Version != full.Version ||
		hdr.ChainIdentifier != full.ChainIdentifier ||
		hdr.Hash != full.Hash ||
		hdr.PreviousHash != full.PreviousHash ||
		hdr.Height != full.Height ||
		hdr.TimestampUnix != full.TimestampUnix ||
		!bytes.Equal(hdr.Data, full.Data) ||
		hdr.ChangesHash != full.ChangesHash ||
		!bytes.Equal(hdr.PublicKey, full.PublicKey) ||
		!bytes.Equal(hdr.Signature, full.Signature) ||
		hdr.NextFusionPrice != full.NextFusionPrice ||
		hdr.NextWorkPrice != full.NextWorkPrice {
		t.Fatalf("DeserializeMomentumHeaderProto header mismatch: got %+v, want %+v", hdr, full)
	}

	// Malformed wire type for field 8 (varint instead of bytes) must still fail closed.
	bad := append([]byte(nil), raw...)
	bad = append(bad, (8<<3)|byte(0), 0x01) // field 8 with WireVarint
	if _, err := DeserializeMomentumHeaderProto(bad); !errors.Is(err, ErrInvalidWireType) {
		t.Fatalf("bad field 8 wire type: got err=%v, want %v", err, ErrInvalidWireType)
	}
}

var benchNomHashSink types.Hash

func BenchmarkAccountBlockComputeHash(b *testing.B) {
	ab := sampleAccountBlock()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchNomHashSink = ab.ComputeHash()
	}
}

func BenchmarkMomentumComputeHashV1(b *testing.B) {
	m := &Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    sampleHash(0x50),
		Height:          100,
		TimestampUnix:   1_700_000_000,
		Content:         NewMomentumContent([]*AccountBlock{sampleAccountBlock()}),
		ChangesHash:     sampleHash(0x60),
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchNomHashSink = m.ComputeHash()
	}
}

func BenchmarkMomentumComputeHashV2(b *testing.B) {
	m := &Momentum{
		Version:         2,
		ChainIdentifier: 1,
		PreviousHash:    sampleHash(0x50),
		Height:          15_000_000,
		TimestampUnix:   1_700_000_000,
		Content:         NewMomentumContent([]*AccountBlock{sampleAccountBlock()}),
		ChangesHash:     sampleHash(0x60),
		NextFusionPrice: 1_050,
		NextWorkPrice:   1_100,
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchNomHashSink = m.ComputeHash()
	}
}
