package verifier

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// LUP-223 (#73): PreverifiedBlock.matchesHash must snapshot every field that
// enters AccountBlock.ComputeHash, so changing any of them in place after
// PreverifyAccountBlock (without updating Hash) cannot reuse a stale HashOK.

// newHashInputsTestBlock returns a signed block with every hashed field set to
// a non-zero value, non-empty Data, a non-zero multi-limb Amount, and two
// descendants with distinct hashes. The hash step does not look at block
// semantics, so the field values only need to be distinct and non-zero.
func newHashInputsTestBlock() *nom.AccountBlock {
	alice := makeKeypair(0x71)
	bob := makeKeypair(0x72)

	d0 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		PreviousHash: types.Hash{0xd0}, Height: 5, Address: alice.addr,
	}
	d0.Hash = d0.ComputeHash()
	d1 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: 1, BlockType: nom.BlockTypeUserSend,
		PreviousHash: d0.Hash, Height: 6, Address: alice.addr,
	}
	d1.Hash = d1.ComputeHash()

	blk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         d1.Hash,
		Height:               7,
		MomentumAcknowledged: types.HashHeight{Hash: types.Hash{0xaa, 0xbb}, Height: 3},
		Address:              alice.addr,
		ToAddress:            bob.addr,
		Amount:               common.Uint256{1234, 0, 0, 5},
		TokenStandard:        types.ZnnTokenStandard,
		FromBlockHash:        types.Hash{0xfb},
		DescendantBlocks:     []*nom.AccountBlock{d0, d1},
		Data:                 []byte{0xde, 0xad, 0xbe, 0xef},
		FusedPlasma:          21_000,
		Difficulty:           8,
		Nonce:                nom.Nonce{Data: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}},
		BasePlasma:           21_000,
		TotalPlasma:          42_000,
		ChangesHash:          types.Hash{0xcc},
	}
	signAccountBlock(blk, alice)
	return blk
}

// hashStep runs §3.2 Step 3 exactly as VerifyAccountBlockTransaction does. A
// nil ctx has no preverified entries, so it always recomputes the hash.
func hashStep(ctx *Context, blk *nom.AccountBlock) error {
	v := accountBlockVerifier{ctx: ctx}
	return v.hash(blk)
}

func TestPreverifiedHashMissesAfterInPlaceHashedFieldChange(t *testing.T) {
	t.Parallel()
	base := newHashInputsTestBlock()
	other := base.DescendantBlocks[1].Copy()
	other.Height = 99
	other.Hash = other.ComputeHash()

	cases := []struct {
		name   string
		mutate func(b *nom.AccountBlock)
	}{
		{"Version", func(b *nom.AccountBlock) { b.Version++ }},
		{"ChainIdentifier", func(b *nom.AccountBlock) { b.ChainIdentifier++ }},
		{"BlockType", func(b *nom.AccountBlock) { b.BlockType = nom.BlockTypeUserReceive }},
		{"PreviousHash", func(b *nom.AccountBlock) { b.PreviousHash[0] ^= 1 }},
		{"Height", func(b *nom.AccountBlock) { b.Height++ }},
		{"MomentumAcknowledged.Hash", func(b *nom.AccountBlock) { b.MomentumAcknowledged.Hash[31] ^= 1 }},
		{"MomentumAcknowledged.Height", func(b *nom.AccountBlock) { b.MomentumAcknowledged.Height++ }},
		{"Address", func(b *nom.AccountBlock) { b.Address[1] ^= 1 }},
		{"ToAddress", func(b *nom.AccountBlock) { b.ToAddress[types.AddressSize-1] ^= 1 }},
		{"Amount reassigned", func(b *nom.AccountBlock) { b.Amount = common.FromUint64(1) }},
		{"Amount Add", func(b *nom.AccountBlock) { b.Amount, _ = b.Amount.Add(common.OneUint256()) }},
		{"Amount low limb in place", func(b *nom.AccountBlock) { b.Amount[0]++ }},
		{"Amount high limb in place", func(b *nom.AccountBlock) { b.Amount[3]++ }},
		{"Amount zeroed", func(b *nom.AccountBlock) { b.Amount = common.ZeroUint256() }},
		{"TokenStandard", func(b *nom.AccountBlock) { b.TokenStandard[0] ^= 1 }},
		{"FromBlockHash", func(b *nom.AccountBlock) { b.FromBlockHash[0] ^= 1 }},
		{"Data[0] in place", func(b *nom.AccountBlock) { b.Data[0] ^= 1 }},
		{"Data last byte in place", func(b *nom.AccountBlock) { b.Data[len(b.Data)-1] ^= 0x80 }},
		{"Data reassigned", func(b *nom.AccountBlock) { b.Data = []byte("other data") }},
		{"Data truncated", func(b *nom.AccountBlock) { b.Data = b.Data[:len(b.Data)-1] }},
		{"Data appended", func(b *nom.AccountBlock) { b.Data = append(b.Data, 0) }},
		{"Data nil", func(b *nom.AccountBlock) { b.Data = nil }},
		{"FusedPlasma", func(b *nom.AccountBlock) { b.FusedPlasma++ }},
		{"Difficulty", func(b *nom.AccountBlock) { b.Difficulty++ }},
		{"Nonce in place", func(b *nom.AccountBlock) { b.Nonce.Data[7] ^= 1 }},
		{"Nonce reassigned", func(b *nom.AccountBlock) { b.Nonce = nom.Nonce{} }},
		{"Descendant[0].Hash in place", func(b *nom.AccountBlock) { b.DescendantBlocks[0].Hash[0] ^= 1 }},
		{"Descendant[1].Hash in place", func(b *nom.AccountBlock) { b.DescendantBlocks[1].Hash[31] ^= 1 }},
		{"Descendant element replaced", func(b *nom.AccountBlock) { b.DescendantBlocks[1] = other }},
		{"Descendant element nil", func(b *nom.AccountBlock) { b.DescendantBlocks[0] = nil }},
		{"Descendants reordered", func(b *nom.AccountBlock) {
			b.DescendantBlocks[0], b.DescendantBlocks[1] = b.DescendantBlocks[1], b.DescendantBlocks[0]
		}},
		{"Descendants truncated", func(b *nom.AccountBlock) { b.DescendantBlocks = b.DescendantBlocks[:1] }},
		{"Descendants appended", func(b *nom.AccountBlock) { b.DescendantBlocks = append(b.DescendantBlocks, other) }},
		{"Descendants nil", func(b *nom.AccountBlock) { b.DescendantBlocks = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blk := base.Copy()
			pv := PreverifyAccountBlock(blk)
			if !pv.HashOK {
				t.Fatal("base block must preverify with HashOK")
			}
			if !pv.matchesHash(blk) {
				t.Fatal("unmodified preverified block must hit matchesHash")
			}
			ctx := (*Context)(nil).WithPreverified(pv)
			if err := hashStep(ctx, blk); err != nil {
				t.Fatalf("unmodified block hash step: %v", err)
			}

			hashBefore := blk.Hash
			tc.mutate(blk)
			if blk.Hash != hashBefore {
				t.Fatal("mutation must leave block.Hash unchanged")
			}
			if blk.ComputeHash() == blk.Hash {
				t.Fatal("mutation must change the ComputeHash result")
			}

			if pv.matchesHash(blk) {
				t.Fatal("matchesHash must miss after a hashed field changed in place")
			}
			got := hashStep(ctx, blk)
			if !errors.Is(got, vmerr.ErrABHashInvalid) {
				t.Fatalf("cached hash step: got %v, want ErrABHashInvalid", got)
			}
			if want := hashStep(nil, blk); !errorsEqual(got, want) {
				t.Fatalf("cached/uncached parity: cached=%v uncached=%v", got, want)
			}
		})
	}
}

// The mutation tests above would also pass if the hash step never consulted
// the cache. Forging HashOK on a block whose stored Hash is wrong makes a
// cache hit observable: the step returns nil only when it trusts the cache.
func TestPreverifiedHashCacheHitOnlyOnExactInputs(t *testing.T) {
	t.Parallel()
	blk := newHashInputsTestBlock()
	blk.Hash[0] ^= 1 // stored Hash no longer matches the preimage
	pv := PreverifyAccountBlock(blk)
	if pv.HashOK {
		t.Fatal("block with a wrong stored Hash must preverify with HashOK=false")
	}
	ctx := (*Context)(nil).WithPreverified(pv)
	if err := hashStep(ctx, blk); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("honest cached verdict: got %v, want ErrABHashInvalid", err)
	}

	pv.HashOK = true
	if !pv.matchesHash(blk) {
		t.Fatal("unmodified block must hit matchesHash")
	}
	if err := hashStep(ctx, blk); err != nil {
		t.Fatalf("hash step must use the cached verdict on an exact match, got %v", err)
	}

	// Replacing hashed slices and values with equal copies keeps the hit.
	blk.Data = bytes.Clone(blk.Data)
	blk.DescendantBlocks = []*nom.AccountBlock{blk.DescendantBlocks[0].Copy(), blk.DescendantBlocks[1].Copy()}
	blk.Amount = common.Uint256{blk.Amount[0], blk.Amount[1], blk.Amount[2], blk.Amount[3]}
	blk.PublicKey = nil // not hashed
	blk.Signature = nil // not hashed
	blk.BasePlasma++    // not hashed
	if err := hashStep(ctx, blk); err != nil {
		t.Fatalf("equal-content rewrites must keep the cache hit, got %v", err)
	}

	blk.FusedPlasma++
	if err := hashStep(ctx, blk); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("after a hashed field change the step must recompute: got %v, want ErrABHashInvalid", err)
	}
}

// ComputeHash hashes nil and empty Data identically and writes a nil
// descendant as ZeroHash. The snapshot mirrors that, so rewrites the hash
// cannot see keep the cached verdict, and the verdict stays correct.
func TestPreverifiedHashSnapshotMirrorsComputeHashEquivalences(t *testing.T) {
	t.Parallel()
	blk := newHashInputsTestBlock()
	blk.Data = nil
	zeroDesc := &nom.AccountBlock{} // Hash == ZeroHash
	blk.DescendantBlocks = []*nom.AccountBlock{zeroDesc, blk.DescendantBlocks[1]}
	blk.Hash = blk.ComputeHash()
	pv := PreverifyAccountBlock(blk)
	if !pv.HashOK {
		t.Fatal("base block must preverify with HashOK")
	}

	blk.Data = []byte{}
	blk.DescendantBlocks[0] = nil
	if blk.ComputeHash() != blk.Hash {
		t.Fatal("nil/empty Data and nil/zero-hash descendant must hash identically")
	}
	if !pv.matchesHash(blk) {
		t.Fatal("hash-equivalent rewrites must keep matchesHash")
	}
	ctx := (*Context)(nil).WithPreverified(pv)
	if err := hashStep(ctx, blk); err != nil {
		t.Fatalf("hash-equivalent rewrite: %v", err)
	}
}

// The test above takes the snapshot with a non-nil descendant and swaps in a
// nil one afterwards. This one takes the snapshot with a nil descendant
// already in place, so PreverifyAccountBlock itself (not just matchesHash)
// must handle the nil entry and record it as ZeroHash.
func TestPreverifiedHashSnapshotTakenWithNilDescendant(t *testing.T) {
	t.Parallel()
	blk := newHashInputsTestBlock()
	blk.DescendantBlocks = []*nom.AccountBlock{nil, blk.DescendantBlocks[1]}
	blk.Hash = blk.ComputeHash()
	pv := PreverifyAccountBlock(blk)
	if !pv.HashOK {
		t.Fatal("block with a nil descendant must preverify with HashOK")
	}
	if !pv.matchesHash(blk) {
		t.Fatal("unmodified block with a nil descendant must hit matchesHash")
	}

	blk.DescendantBlocks[0] = &nom.AccountBlock{} // Hash == ZeroHash
	if blk.ComputeHash() != blk.Hash {
		t.Fatal("nil and zero-hash descendants must hash identically")
	}
	if !pv.matchesHash(blk) {
		t.Fatal("swapping a nil descendant for a zero-hash one must keep matchesHash")
	}
	ctx := (*Context)(nil).WithPreverified(pv)
	if err := hashStep(ctx, blk); err != nil {
		t.Fatalf("hash-equivalent descendant swap: %v", err)
	}

	blk.DescendantBlocks[0] = &nom.AccountBlock{Hash: types.Hash{0x01}}
	if blk.ComputeHash() == blk.Hash {
		t.Fatal("a non-zero descendant hash must change the ComputeHash result")
	}
	if pv.matchesHash(blk) {
		t.Fatal("matchesHash must miss once the nil slot holds a non-zero hash")
	}
	if err := hashStep(ctx, blk); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("got %v, want ErrABHashInvalid", err)
	}
}

// A PreverifiedBlock not built by PreverifyAccountBlock has no hash snapshot,
// so its exported HashOK is never trusted.
func TestHandBuiltPreverifiedBlockNeverReusesHashOK(t *testing.T) {
	t.Parallel()
	blk := newHashInputsTestBlock()
	blk.Hash[0] ^= 1
	pv := &PreverifiedBlock{
		Block:     blk,
		BlockHash: blk.Hash,
		ValidMask: PreverifyHash,
		HashOK:    true,
	}
	if pv.matchesHash(blk) {
		t.Fatal("hand-built PreverifiedBlock without a hash snapshot must not match")
	}
	if err := hashStep((*Context)(nil).WithPreverified(pv), blk); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("got %v, want ErrABHashInvalid", err)
	}
}

// matchesSig and matchesPoW already snapshot their inputs by value or by
// private copy. Lock that in against byte-level in-place changes, which an
// aliased snapshot would not see.
func TestPreverifiedSigAndPoWSnapshotsAreNotAliased(t *testing.T) {
	t.Parallel()
	base := newHashInputsTestBlock()
	base.DescendantBlocks = nil
	base.Difficulty = 8
	nonce, err := pow.MinePoWNonce(context.Background(), base.Address, base.PreviousHash, base.Difficulty)
	if err != nil {
		t.Fatalf("MinePoWNonce: %v", err)
	}
	base.Nonce = nonce
	signAccountBlock(base, makeKeypair(0x71))

	sigCases := []struct {
		name   string
		mutate func(b *nom.AccountBlock)
	}{
		{"PublicKey[0] in place", func(b *nom.AccountBlock) { b.PublicKey[0] ^= 1 }},
		{"PublicKey last byte in place", func(b *nom.AccountBlock) { b.PublicKey[len(b.PublicKey)-1] ^= 1 }},
		{"Signature[0] in place", func(b *nom.AccountBlock) { b.Signature[0] ^= 1 }},
		{"Signature last byte in place", func(b *nom.AccountBlock) { b.Signature[len(b.Signature)-1] ^= 1 }},
	}
	for _, tc := range sigCases {
		t.Run(tc.name, func(t *testing.T) {
			blk := base.Copy()
			pv := PreverifyAccountBlock(blk)
			if !pv.SigOK || !pv.matchesSig(blk) {
				t.Fatal("base block must preverify with a matching SigOK")
			}
			tc.mutate(blk)
			if pv.matchesSig(blk) {
				t.Fatal("matchesSig must miss after an in-place byte change")
			}
			v := accountBlockVerifier{ctx: (*Context)(nil).WithPreverified(pv)}
			if err := v.signature(blk); !errors.Is(err, vmerr.ErrABSignatureInvalid) {
				t.Fatalf("got %v, want ErrABSignatureInvalid", err)
			}
		})
	}

	// Each case flips bits until the block fails PoW, so the expected verdict
	// is fixed. At Difficulty 8 a flip passes PoW with probability ~1/8, so a
	// few flips suffice; the cap only stops a broken CheckPoWNonce (one that
	// always passes) from hanging the test until the package timeout.
	const maxPoWFlips = 256
	flipUntilPoWFails := func(t *testing.T, b *nom.AccountBlock, flip func(i int)) {
		t.Helper()
		for i := 0; pow.CheckPoWNonce(b); i++ {
			if i == maxPoWFlips {
				t.Fatalf("block still passes PoW after %d bit flips; CheckPoWNonce looks broken", maxPoWFlips)
			}
			flip(i)
		}
	}
	powCases := []struct {
		name   string
		mutate func(t *testing.T, b *nom.AccountBlock)
	}{
		{"Nonce bytes in place", func(t *testing.T, b *nom.AccountBlock) {
			flipUntilPoWFails(t, b, func(i int) {
				b.Nonce.Data[i%nom.NonceSize] ^= byte(1 << (i / nom.NonceSize % 8))
			})
		}},
		{"Address in place", func(t *testing.T, b *nom.AccountBlock) {
			flipUntilPoWFails(t, b, func(i int) {
				b.Address[1+i%(types.AddressSize-1)] ^= byte(1 << (i / types.AddressSize % 8))
			})
		}},
		{"PreviousHash in place", func(t *testing.T, b *nom.AccountBlock) {
			flipUntilPoWFails(t, b, func(i int) {
				b.PreviousHash[i%types.HashSize] ^= byte(1 << (i / types.HashSize % 8))
			})
		}},
	}
	for _, tc := range powCases {
		t.Run(tc.name, func(t *testing.T) {
			blk := base.Copy()
			pv := PreverifyAccountBlock(blk)
			if !pv.PoWOK || !pv.matchesPoW(blk) {
				t.Fatal("base block must preverify with a matching PoWOK")
			}
			tc.mutate(t, blk)
			if pv.matchesPoW(blk) {
				t.Fatal("matchesPoW must miss after an in-place change")
			}
			v := accountBlockVerifier{ctx: (*Context)(nil).WithPreverified(pv)}
			if err := v.pow(blk); !errors.Is(err, vmerr.ErrABPoWInvalid) {
				t.Fatalf("got %v, want ErrABPoWInvalid", err)
			}
		})
	}
}

// End to end: before LUP-223 a block preverified by Stage 2 and then changed
// in place passed VerifyAccountBlockTransaction, because the stale HashOK and
// the still-valid signature over the unchanged Hash were both reused.
func TestVerifyAccountBlockTransactionRejectsInPlaceChangeAfterPreverify(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, nil)
	alice := makeKeypair(0x61)
	bob := makeKeypair(0x62)

	base := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m2.Identifier(), 10, types.ZnnTokenStandard, []byte{1, 2, 3})
	base.Difficulty = 8
	nonce, err := pow.MinePoWNonce(context.Background(), base.Address, base.PreviousHash, base.Difficulty)
	if err != nil {
		t.Fatalf("MinePoWNonce: %v", err)
	}
	base.Nonce = nonce
	signAccountBlock(base, alice)

	cases := []struct {
		name      string
		mutate    func(b *nom.AccountBlock)
		reachHash bool // false: getContext rejects the changed block before the hash step
	}{
		{"Version", func(b *nom.AccountBlock) { b.Version++ }, true},
		{"ChainIdentifier", func(b *nom.AccountBlock) { b.ChainIdentifier++ }, true},
		{"BlockType", func(b *nom.AccountBlock) { b.BlockType = nom.BlockTypeUserReceive }, true},
		{"MomentumAcknowledged", func(b *nom.AccountBlock) { b.MomentumAcknowledged.Height++ }, true},
		{"ToAddress", func(b *nom.AccountBlock) { b.ToAddress[5] ^= 1 }, true},
		{"Amount", func(b *nom.AccountBlock) { b.Amount, _ = b.Amount.Add(common.FromUint64(1_000_000)) }, true},
		{"TokenStandard", func(b *nom.AccountBlock) { b.TokenStandard = types.QsrTokenStandard }, true},
		{"FromBlockHash", func(b *nom.AccountBlock) { b.FromBlockHash[0] ^= 1 }, true},
		{"Data in place", func(b *nom.AccountBlock) { b.Data[0] ^= 1 }, true},
		{"FusedPlasma", func(b *nom.AccountBlock) { b.FusedPlasma++ }, true},
		{"Difficulty", func(b *nom.AccountBlock) { b.Difficulty++ }, true},
		{"Nonce", func(b *nom.AccountBlock) { b.Nonce.Data[0] ^= 1 }, true},
		{"Height", func(b *nom.AccountBlock) { b.Height++ }, false},
		{"PreviousHash", func(b *nom.AccountBlock) { b.PreviousHash[0] ^= 1 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blk := base.Copy()
			pvCtx := h.ctx().WithPreverified(PreverifyAccountBlock(blk))
			tx := &chain.AccountBlockTransaction{Block: blk}
			if err := VerifyAccountBlockTransaction(pvCtx, tx, true, true); err != nil {
				t.Fatalf("unmodified block: %v", err)
			}
			tc.mutate(blk)
			got := VerifyAccountBlockTransaction(pvCtx, tx, true, true)
			want := VerifyAccountBlockTransaction(h.ctx(), tx, true, true)
			if !errorsEqual(got, want) {
				t.Fatalf("cached/uncached parity: cached=%v uncached=%v", got, want)
			}
			if got == nil {
				t.Fatal("changed block must not verify")
			}
			if tc.reachHash && !errors.Is(got, vmerr.ErrABHashInvalid) {
				t.Fatalf("got %v, want ErrABHashInvalid", got)
			}
		})
	}
}

// accountBlockHashedFields is the set of AccountBlock fields that ComputeHash
// reads. TestPreverifiedHashSnapshotCoversComputeHash discovers the set by
// mutation, so adding a field to ComputeHash fails the test until both this
// list and accountBlockHashSnapshot are updated.
var accountBlockHashedFields = []string{
	"Address", "Amount", "BlockType", "ChainIdentifier", "Data", "DescendantBlocks",
	"Difficulty", "FromBlockHash", "FusedPlasma", "Height", "MomentumAcknowledged",
	"Nonce", "PreviousHash", "TokenStandard", "ToAddress", "Version",
}

type fieldMutation struct {
	field  string // top-level AccountBlock field
	path   string
	mutate func(b *nom.AccountBlock)
}

// accountBlockFieldMutations derives in-place mutations for every leaf of
// every AccountBlock field by reflection, so a field added later is mutated
// without editing this test.
func accountBlockFieldMutations(t *testing.T) []fieldMutation {
	t.Helper()
	var out []fieldMutation
	abType := reflect.TypeFor[nom.AccountBlock]()
	for i := range abType.NumField() {
		f := abType.Field(i)
		get := func(b *nom.AccountBlock) reflect.Value { return reflect.ValueOf(b).Elem().Field(i) }
		out = appendLeafMutations(t, out, f.Name, f.Name, f.Type, get)
	}
	return out
}

func appendLeafMutations(
	t *testing.T,
	out []fieldMutation,
	field, path string,
	typ reflect.Type,
	get func(*nom.AccountBlock) reflect.Value,
) []fieldMutation {
	t.Helper()
	add := func(suffix string, fn func(v reflect.Value)) {
		out = append(out, fieldMutation{field: field, path: path + suffix, mutate: func(b *nom.AccountBlock) { fn(get(b)) }})
	}
	switch typ.Kind() {
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		add(" += 1", func(v reflect.Value) { v.SetUint(v.Uint() + 1) })
	case reflect.Array:
		idx := []int{0}
		if typ.Len() > 1 {
			idx = append(idx, typ.Len()-1)
		}
		for _, j := range idx {
			elem := func(b *nom.AccountBlock) reflect.Value { return get(b).Index(j) }
			out = appendLeafMutations(t, out, field, fmt.Sprintf("%s[%d]", path, j), typ.Elem(), elem)
		}
	case reflect.Struct:
		for k := range typ.NumField() {
			sub := func(b *nom.AccountBlock) reflect.Value { return get(b).Field(k) }
			out = appendLeafMutations(t, out, field, path+"."+typ.Field(k).Name, typ.Field(k).Type, sub)
		}
	case reflect.Slice:
		switch {
		case typ.Elem().Kind() == reflect.Uint8:
			add("[0] in place", func(v reflect.Value) { v.Index(0).SetUint(v.Index(0).Uint() ^ 1) })
			add("[last] in place", func(v reflect.Value) {
				e := v.Index(v.Len() - 1)
				e.SetUint(e.Uint() ^ 0x80)
			})
			add(" appended", func(v reflect.Value) { v.Set(reflect.Append(v, reflect.ValueOf(uint8(0)))) })
			add(" truncated", func(v reflect.Value) { v.Set(v.Slice(0, v.Len()-1)) })
			add(" nil", func(v reflect.Value) { v.Set(reflect.Zero(typ)) })
		case typ == reflect.TypeFor[[]*nom.AccountBlock]():
			ds := func(v reflect.Value) []*nom.AccountBlock { return v.Interface().([]*nom.AccountBlock) }
			add("[0].Hash in place", func(v reflect.Value) { ds(v)[0].Hash[0] ^= 1 })
			add("[last].Hash in place", func(v reflect.Value) { d := ds(v); d[len(d)-1].Hash[31] ^= 1 })
			add("[0] nil", func(v reflect.Value) { ds(v)[0] = nil })
			add(" reordered", func(v reflect.Value) { d := ds(v); d[0], d[len(d)-1] = d[len(d)-1], d[0] })
			add(" appended", func(v reflect.Value) {
				v.Set(reflect.ValueOf(append(ds(v), &nom.AccountBlock{Hash: types.Hash{0xee}})))
			})
			add(" truncated", func(v reflect.Value) { v.Set(reflect.ValueOf(ds(v)[:v.Len()-1])) })
			add(" nil", func(v reflect.Value) { v.Set(reflect.Zero(typ)) })
		default:
			t.Fatalf("%s: unsupported slice type %v; extend appendLeafMutations", path, typ)
		}
	default:
		t.Fatalf("%s: unsupported kind %v; extend appendLeafMutations", path, typ.Kind())
	}
	return out
}

func TestPreverifiedHashSnapshotCoversComputeHash(t *testing.T) {
	t.Parallel()
	base := newHashInputsTestBlock()
	hashed := map[string]bool{}
	for _, m := range accountBlockFieldMutations(t) {
		blk := base.Copy()
		pv := PreverifyAccountBlock(blk)
		if !pv.HashOK || !pv.matchesHash(blk) {
			t.Fatalf("%s: base block must preverify with a matching HashOK", m.path)
		}
		ctx := (*Context)(nil).WithPreverified(pv)
		before := blk.ComputeHash()
		m.mutate(blk)
		changesHash := blk.ComputeHash() != before
		if changesHash {
			hashed[m.field] = true
		}
		matched := pv.matchesHash(blk)
		switch {
		case m.field == "Hash":
			if matched {
				t.Errorf("%s: changing Hash must miss matchesHash", m.path)
			}
		case changesHash:
			if matched {
				t.Errorf("%s: changes ComputeHash but matchesHash still trusts HashOK", m.path)
			}
		}
		got, want := hashStep(ctx, blk), hashStep(nil, blk)
		if !errorsEqual(got, want) {
			t.Errorf("%s: cached/uncached parity: cached=%v uncached=%v", m.path, got, want)
		}
	}

	var gotFields []string
	for f := range hashed {
		gotFields = append(gotFields, f)
	}
	sort.Strings(gotFields)
	wantFields := append([]string(nil), accountBlockHashedFields...)
	sort.Strings(wantFields)
	if strings.Join(gotFields, ",") != strings.Join(wantFields, ",") {
		t.Fatalf("fields that change ComputeHash = %v, want %v; update accountBlockHashSnapshot and accountBlockHashedFields", gotFields, wantFields)
	}
}
