package chain

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func indexedUserAddr(i uint32) types.Address {
	var a types.Address
	a[0] = types.UserAddrByte
	binary.BigEndian.PutUint32(a[16:20], i)
	return a
}

func makePricedSendBlock(
	from, to types.Address,
	height uint64,
	prev types.Hash,
	ma types.HashHeight,
	fused, diff, base, total uint64,
	nonceSalt uint64,
) *nom.AccountBlock {
	b := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prev,
		Height:               height,
		MomentumAcknowledged: ma,
		Address:              from,
		ToAddress:            to,
		Amount:               common.FromUint64(1),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          fused,
		Difficulty:           diff,
		BasePlasma:           base,
		TotalPlasma:          total,
	}
	binary.BigEndian.PutUint64(b.Nonce.Data[:], nonceSalt)
	b.Hash = b.ComputeHash()
	return b
}

// -----------------------------------------------------------------------------
// 1. AccountPool: Zero-Alloc Read Misses & Bounded oversizedReported LRU
// -----------------------------------------------------------------------------

func TestAccountPoolZeroAllocReadMissesAndBoundedLRU(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	ap := NewAccountPool(vs)

	// 1,000 random unseen address queries across EVERY read-only API MUST NOT insert into ap.managers!
	for i := uint32(1); i <= 1000; i++ {
		addr := indexedUserAddr(i)

		fs, rel := ap.GetFrontierAccountStore(addr)
		hh, err := fs.Identifier()
		rel()
		if err != nil || !hh.IsZero() {
			t.Fatalf("unseen frontier(%d) = (%+v, %v)", i, hh, err)
		}

		as, rel2, err := ap.GetAccountStore(addr, types.ZeroHashHeight)
		if err != nil || as == nil || !as.ReadOnly() {
			rel2()
			t.Fatalf("GetAccountStore(%d, Zero) = (%v, %v)", i, as, err)
		}
		rel2()

		asMiss, rel3, err := ap.GetAccountStore(addr, types.HashHeight{Hash: testHash(byte(i)), Height: 5})
		rel3()
		if err != nil || asMiss != nil {
			t.Fatalf("GetAccountStore miss(%d) = (%v, %v), want (nil, nil)", i, asMiss, err)
		}

		if p, ok := ap.GetPatch(addr, types.HashHeight{Hash: testHash(byte(i)), Height: 1}); ok || p != nil {
			t.Fatalf("GetPatch miss(%d) = (%v, %v)", i, p, ok)
		}
		if blks := ap.GetUncommittedAccountBlocksByAddress(addr); len(blks) != 0 {
			t.Fatalf("GetUncommitted(%d) len = %d", i, len(blks))
		}
		if ap.HasUncommittedBlocks(addr) {
			t.Fatalf("HasUncommittedBlocks(%d) = true on miss", i)
		}
	}

	if cnt := ap.UncommittedAccountCount(); cnt != 0 {
		t.Fatalf("read misses polluted ap.managers: len = %d, want 0", cnt)
	}

	// Verify oversizedReported LRU stays strictly bounded at OversizedReportedLRUCap (1024).
	smallAP := NewAccountPoolWithLimit(vs, 1)
	bob := indexedUserAddr(999_999)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}
	for i := uint32(1); i <= 1200; i++ {
		addr := indexedUserAddr(i)
		b1 := makePricedSendBlock(addr, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, uint64(i))
		if err := smallAP.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1}, true, 1000, 1000); err != nil {
			t.Fatalf("add b1 for %d: %v", i, err)
		}
		b2 := makePricedSendBlock(addr, bob, 2, b1.Hash, ma, 21_000, 0, 21_000, 21_000, uint64(i))
		if err := smallAP.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b2}, true, 1000, 1000); !errors.Is(err, ErrUncommittedPoolFull) {
			t.Fatalf("add b2 for %d err = %v, want ErrUncommittedPoolFull", i, err)
		}
	}
	if lruLen := smallAP.OversizedReportedLen(); lruLen != OversizedReportedLRUCap {
		t.Fatalf("OversizedReportedLen = %d, want %d", lruLen, OversizedReportedLRUCap)
	}
	// Oldest address (1) must have been evicted; newest address (1200) must be present!
	if smallAP.IsOversizedReported(indexedUserAddr(1)) {
		t.Fatal("oldest address 1 should have been evicted from bounded LRU")
	}
	if !smallAP.IsOversizedReported(indexedUserAddr(1200)) {
		t.Fatal("newest address 1200 should be present in bounded LRU")
	}
}

// -----------------------------------------------------------------------------
// 2. AccountPool: MaxUncommittedBlocksPerAccount=500 Cap & Exemptions
// -----------------------------------------------------------------------------

func TestAccountPoolDepthCap500AndExemptions(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := testUserAddr(1)
	bob := testUserAddr(2)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	// User fast-forward: 500 blocks succeed; 501st fails with ErrUncommittedPoolFull!
	prev := types.ZeroHash
	for h := uint64(1); h <= MaxUncommittedBlocksPerAccount; h++ {
		b := makePricedSendBlock(alice, bob, h, prev, ma, 21_000, 0, 21_000, 21_000, h)
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b}, true, 1000, 1000); err != nil {
			t.Fatalf("user add height %d failed: %v", h, err)
		}
		prev = b.Hash
	}
	b501 := makePricedSendBlock(alice, bob, MaxUncommittedBlocksPerAccount+1, prev, ma, 21_000, 0, 21_000, 21_000, 501)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b501}, true, 1000, 1000); !errors.Is(err, ErrUncommittedPoolFull) {
		t.Fatalf("user 501st block err = %v, want ErrUncommittedPoolFull", err)
	}
	if !ap.IsOversizedReported(alice) {
		t.Fatal("alice should be marked in oversizedReported after hitting 500 cap")
	}

	// ForceAdd is EXEMPT from the 500-block depth cap!
	if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: b501}); err != nil {
		t.Fatalf("ForceAdd 501st block failed: %v", err)
	}
	if got := len(ap.GetUncommittedAccountBlocksByAddress(alice)); got != 501 {
		t.Fatalf("alice uncommitted len after ForceAdd = %d, want 501", got)
	}

	// Embedded contract accounts are EXEMPT from the 500-block depth cap!
	cPrev := types.ZeroHash
	for h := uint64(1); h <= MaxUncommittedBlocksPerAccount+5; h++ {
		cb := makeReceiveBlock(types.PlasmaContract, h, cPrev, ma, testHash(byte(h)))
		cb.ChangesHash = testHash(byte(h ^ 0xaa))
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: cb}, true, 1000, 1000); err != nil {
			t.Fatalf("embedded add height %d failed: %v", h, err)
		}
		cPrev = cb.Hash
	}
	if got := len(ap.GetUncommittedAccountBlocksByAddress(types.PlasmaContract)); got != 505 {
		t.Fatalf("embedded uncommitted len = %d, want 505", got)
	}
}

// -----------------------------------------------------------------------------
// 3. AccountPool: Fork Priority, Smaller-Hash Tie-Break & Embedded Immutability
// -----------------------------------------------------------------------------

func TestAccountPoolForkPriorityAndSmallerHashTieBreak(t *testing.T) {
	alice := testUserAddr(1)
	bob := testUserAddr(2)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	// --- Post-DP (isDP=true) ---
	ap := NewAccountPool(nil)
	// Base block at h=1, plus descendant h=2.
	b1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	b2 := makePricedSendBlock(alice, bob, 2, b1.Hash, ma, 21_000, 0, 21_000, 21_000, 2)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1}, true, 1000, 1000); err != nil {
		t.Fatalf("add b1: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b2}, true, 1000, 1000); err != nil {
		t.Fatalf("add b2: %v", err)
	}

	// Lower price at h=1 rejected with pow.ErrBlockPriceWorse.
	b1Lower := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 10_000, 0, 21_000, 10_000, 3)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1Lower}, true, 1000, 1000); !errors.Is(err, pow.ErrBlockPriceWorse) {
		t.Fatalf("lower price err = %v, want pow.ErrBlockPriceWorse", err)
	}

	// Equal price tie-break: find two blocks with equal price where one hash < other hash!
	candA := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 42_000, 0, 21_000, 42_000, 10)
	candB := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 42_000, 0, 21_000, 42_000, 11)
	smaller, larger := candA, candB
	if bytes.Compare(candB.Hash[:], candA.Hash[:]) < 0 {
		smaller, larger = candB, candA
	}

	// Higher price (42_000 > 21_000) installs `larger` and pops b2!
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: larger}, true, 1000, 1000); err != nil {
		t.Fatalf("higher price larger failed: %v", err)
	}
	uncomm := ap.GetUncommittedAccountBlocksByAddress(alice)
	if len(uncomm) != 1 || uncomm[0].Hash != larger.Hash {
		t.Fatalf("after higher-price replacement: got %d blocks (hash=%v), want [larger]", len(uncomm), uncomm)
	}

	// Equal price + STRICTLY SMALLER hash (`smaller` < `larger`) MUST win!
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: smaller}, true, 1000, 1000); err != nil {
		t.Fatalf("smaller hash tie-break should win, got err: %v", err)
	}
	uncomm = ap.GetUncommittedAccountBlocksByAddress(alice)
	if len(uncomm) != 1 || uncomm[0].Hash != smaller.Hash {
		t.Fatalf("after smaller-hash win: got %v, want smaller", uncomm)
	}

	// Equal price + LARGER hash (`larger` > `smaller`) MUST lose with ErrForkLostTieBreak!
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: larger}, true, 1000, 1000); !errors.Is(err, ErrForkLostTieBreak) {
		t.Fatalf("larger hash tie-break err = %v, want ErrForkLostTieBreak", err)
	}

	// --- Pre-DP (isDP=false) ---
	apPre := NewAccountPool(nil)
	if err := apPre.AddAccountBlockTransaction(&AccountBlockTransaction{Block: larger}, false, 0, 0); err != nil {
		t.Fatalf("pre-DP add larger: %v", err)
	}
	// Pre-DP tie: smaller hash wins, then larger loses!
	if err := apPre.AddAccountBlockTransaction(&AccountBlockTransaction{Block: smaller}, false, 0, 0); err != nil {
		t.Fatalf("pre-DP smaller hash should win: %v", err)
	}
	if err := apPre.AddAccountBlockTransaction(&AccountBlockTransaction{Block: larger}, false, 0, 0); !errors.Is(err, ErrForkLostTieBreak) {
		t.Fatalf("pre-DP larger hash err = %v, want ErrForkLostTieBreak", err)
	}

	// --- Embedded Immutability (ChangesHash != ZeroHash) & Stored SetFrontier Patch ---
	desc := makeSendBlock(types.PlasmaContract, bob, 1, types.ZeroHash, ma, types.QsrTokenStandard, 50)
	emb1 := makeReceiveBlock(types.PlasmaContract, 2, desc.Hash, ma, testHash(0x44))
	emb1.DescendantBlocks = []*nom.AccountBlock{desc}
	emb1.ChangesHash = testHash(0x99) // non-zero -> IMMUTABLE against uncommitted forks!
	emb1.Hash = emb1.ComputeHash()

	changes := storage.NewPatch()
	changes.Put([]byte{PrefixAccountContractStorage, 0x01}, []byte("state"))
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: emb1, Changes: changes}, true, 1000, 1000); err != nil {
		t.Fatalf("add embedded block: %v", err)
	}

	// Stored patch MUST contain SetFrontier keys for BOTH desc (h=1) AND emb1 (h=2)!
	storedPatch, ok := ap.GetPatch(types.PlasmaContract, emb1.Identifier())
	if !ok || storedPatch == nil {
		t.Fatal("GetPatch missing for emb1")
	}
	var h1Key, h2Key [9]byte
	h1Key[0], h2Key[0] = PrefixEntryByHeight, PrefixEntryByHeight
	binary.BigEndian.PutUint64(h1Key[1:9], 1)
	binary.BigEndian.PutUint64(h2Key[1:9], 2)
	if !storedPatch.Has([]byte{KeyFrontierIdentifier}) || !storedPatch.Has(h1Key[:]) || !storedPatch.Has(h2Key[:]) {
		t.Fatal("stored AccountPool patch missing SetFrontier keys for descendant or parent block")
	}

	// Competing embedded fork at same parent MUST fail with ErrEmbeddedBlockImmutable!
	embAlt := makeReceiveBlock(types.PlasmaContract, 1, types.ZeroHash, ma, testHash(0x45))
	embAlt.TotalPlasma = 999_999
	embAlt.FusedPlasma = 999_999
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: embAlt}, true, 1000, 1000); !errors.Is(err, ErrEmbeddedBlockImmutable) {
		t.Fatalf("replacing embedded block with non-zero ChangesHash err = %v, want ErrEmbeddedBlockImmutable", err)
	}

	// Embedded block with ChangesHash == ZeroHash CAN be replaced by smaller-hash fork!
	embZeroA := makeReceiveBlock(types.TokenContract, 1, types.ZeroHash, ma, testHash(0x51))
	embZeroB := makeReceiveBlock(types.TokenContract, 1, types.ZeroHash, ma, testHash(0x52))
	ezSmall, ezLarge := embZeroA, embZeroB
	if bytes.Compare(embZeroB.Hash[:], embZeroA.Hash[:]) < 0 {
		ezSmall, ezLarge = embZeroB, embZeroA
	}
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: ezLarge}, true, 1000, 1000); err != nil {
		t.Fatalf("add ezLarge: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: ezSmall}, true, 1000, 1000); err != nil {
		t.Fatalf("replacing zero-ChangesHash embedded block with smaller hash failed: %v", err)
	}
}

// -----------------------------------------------------------------------------
// 4. AccountPool: ForceAdd Unequal-Byte Replacement + Higher Replay
// -----------------------------------------------------------------------------

func TestAccountPoolForceAddUnequalBytesAndReplay(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := testUserAddr(1)
	bob := testUserAddr(2)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	b1Old := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	b1Old.Signature = bytes.Repeat([]byte{0x11}, 64)
	b2 := makePricedSendBlock(alice, bob, 2, b1Old.Hash, ma, 21_000, 0, 21_000, 21_000, 2)
	b3 := makePricedSendBlock(alice, bob, 3, b2.Hash, ma, 21_000, 0, 21_000, 21_000, 3)

	pOld := storage.NewPatch()
	pOld.Put([]byte{PrefixAccountContractStorage, 0x01}, []byte("old-val"))
	for _, tx := range []*AccountBlockTransaction{
		{Block: b1Old, Changes: pOld},
		{Block: b2},
		{Block: b3},
	} {
		if err := ap.AddAccountBlockTransaction(tx, true, 1000, 1000); err != nil {
			t.Fatalf("add height %d: %v", tx.Block.Height, err)
		}
	}

	// (a) Authoritative b1SameState with IDENTICAL (Hash, Height) (Signature is excluded from ComputeHash!),
	// different Signature bytes (!EqualBytes), and UNCHANGED state patch -> replays higher blocks h=2,3!
	b1SameState := b1Old.Copy()
	b1SameState.Signature = bytes.Repeat([]byte{0x22}, 64)
	if b1SameState.Hash != b1Old.Hash || b1SameState.EqualBytes(b1Old) {
		t.Fatal("test setup failed: expected same Hash with !EqualBytes")
	}
	if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: b1SameState, Changes: pOld}); err != nil {
		t.Fatalf("ForceAdd unequal bytes same state: %v", err)
	}
	blocks := ap.GetUncommittedAccountBlocksByAddress(alice)
	if len(blocks) != 3 {
		t.Fatalf("after ForceAdd replay (same state patch): got %d blocks, want 3", len(blocks))
	}
	if !bytes.Equal(blocks[0].Signature, b1SameState.Signature) {
		t.Fatal("ForceAdd did not replace height 1 with authoritative Signature bytes")
	}
	if blocks[1].Hash != b2.Hash || blocks[2].Hash != b3.Hash {
		t.Fatalf("ForceAdd did not replay higher blocks h=2,3: got %s, %s", blocks[1].Hash, blocks[2].Hash)
	}

	// (b) Authoritative b1New with IDENTICAL (Hash, Height) and CHANGED state patch (pNew != pOld) ->
	// replaces b1 in place and replays higher linked tail blocks h=2,3 (P2-13).
	b1New := b1SameState.Copy()
	b1New.Signature = bytes.Repeat([]byte{0x33}, 64)
	pNew := storage.NewPatch()
	pNew.Put([]byte{PrefixAccountContractStorage, 0x01}, []byte("new-val"))

	if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: b1New, Changes: pNew}); err != nil {
		t.Fatalf("ForceAdd changed state patch: %v", err)
	}
	blocks = ap.GetUncommittedAccountBlocksByAddress(alice)
	if len(blocks) != 3 || !bytes.Equal(blocks[0].Signature, b1New.Signature) || blocks[1].Hash != b2.Hash || blocks[2].Hash != b3.Hash {
		t.Fatalf("after ForceAdd changed state patch: got %d blocks, want 3 ([b1New, b2, b3])", len(blocks))
	}
	// Verify frontier store sees the updated patch value "new-val".
	fs, rel := ap.GetFrontierAccountStore(alice)
	val, ok, err := fs.GetStorage([]byte{0x01})
	rel()
	if err != nil || !ok || string(val) != "new-val" {
		t.Fatalf("GetStorage after ForceAdd = (%q, %v, %v), want \"new-val\"", val, ok, err)
	}

	// ForceAdd with DIFFERENT hash at h=1 pops h=2,3 (since they no longer link).
	b1Diff := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 999)
	if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: b1Diff}); err != nil {
		t.Fatalf("ForceAdd diff hash: %v", err)
	}
	blocks = ap.GetUncommittedAccountBlocksByAddress(alice)
	if len(blocks) != 1 || blocks[0].Hash != b1Diff.Hash {
		t.Fatalf("after ForceAdd diff hash: got %d blocks, want [b1Diff]", len(blocks))
	}
}

// -----------------------------------------------------------------------------
// 5. AccountPool: Snapshot/Restore, PruneStaleUncommitted & OnMomentumCommitted
// -----------------------------------------------------------------------------

func TestAccountPoolSnapshotRestorePruneAndMomentumReconcile(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	defer vs.Close()

	sporkIdx := NewSporkIndex(nil)
	timeIdx := NewTimestampIndex()

	// Commit 15 momentums with DP enforced at 8 and EmbeddedRefund enforced at 12.
	var moms []*nom.Momentum
	var prevM types.Hash
	for h := uint64(1); h <= 15; h++ {
		view := vs.AcquireView()
		ov := storage.NewFlatOverlay(view, nil, nil)
		ms := NewMomentumStoreOverlay(ov, nil, nil)
		if h == 2 {
			raw, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 8}.EncodeABI()
			k := NomSporkKey(types.DynamicPlasmaSpork)
			ov.Put(k[:], raw)
		}
		if h == 6 {
			raw, _ := SporkRecord{ID: types.EmbeddedRefundSpork, Name: "ref", Activated: true, EnforcementHeight: 12}.EncodeABI()
			k := NomSporkKey(types.EmbeddedRefundSpork)
			ov.Put(k[:], raw)
		}
		m := makeMomentum(h, 1000+h*10, prevM, ms.MomentumChangesHash())
		_ = ms.SetFrontier(m)
		view.Release()
		full := ms.FullChanges()
		_ = vs.Add(h, m.Hash, full)
		_ = sporkIdx.ApplyPatch(h, full)
		_ = timeIdx.Append(h, m.TimestampUnix)
		moms = append(moms, m)
		prevM = m.Hash
	}

	ap := NewAccountPool(vs)
	ap.attachMomentumHelpers(sporkIdx, nil)
	alice := testUserAddr(1)
	bob := testUserAddr(2)
	carol := testUserAddr(3)

	// Alice: h=1 (MA=12 ok), h=2 (MA=11 stale!), h=3 (MA=15 fresh, descends from h=2 -> must evict!).
	// P2-07: non-forced AddAccountBlockTransaction rejects stale a2 & c1 with ErrABMAStale;
	// ForceAddAccountBlockTransaction admits them so PruneStaleUncommitted can be exercised.
	a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, moms[11].Identifier(), 21_000, 0, 21_000, 21_000, 1)
	a2 := makePricedSendBlock(alice, bob, 2, a1.Hash, moms[10].Identifier(), 21_000, 0, 21_000, 21_000, 2)
	a3 := makePricedSendBlock(alice, bob, 3, a2.Hash, moms[14].Identifier(), 21_000, 0, 21_000, 21_000, 3)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a1}, true, 1000, 1000); err != nil {
		t.Fatalf("add alice 1: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a2}, true, 1000, 1000); !errors.Is(err, ErrABMAStale) {
		t.Fatalf("non-forced stale alice 2 err = %v, want ErrABMAStale", err)
	}
	if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: a2}); err != nil {
		t.Fatalf("force-add alice 2: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a3}, true, 1000, 1000); err != nil {
		t.Fatalf("add alice 3: %v", err)
	}
	// Carol: h=1 (MA=10 stale -> rejected by non-forced Add, admitted by ForceAdd, then evicted!).
	c1 := makePricedSendBlock(carol, bob, 1, types.ZeroHash, moms[9].Identifier(), 21_000, 0, 21_000, 21_000, 4)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: c1}, true, 1000, 1000); !errors.Is(err, ErrABMAStale) {
		t.Fatalf("non-forced stale carol err = %v, want ErrABMAStale", err)
	}
	if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: c1}); err != nil {
		t.Fatalf("force-add carol: %v", err)
	}
	// Embedded PlasmaContract: h=1 (MA=1 -> EXEMPT from recency pruning!).
	emb1 := makeReceiveBlock(types.PlasmaContract, 1, types.ZeroHash, moms[0].Identifier(), testHash(0x88))
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: emb1}, true, 1000, 1000); err != nil {
		t.Fatalf("add embedded: %v", err)
	}

	// Targeted SnapshotUncommitted(alice, bob) where bob is absent!
	snapPartial := ap.SnapshotUncommitted(alice, bob)
	// Full SnapshotUncommitted() of entire pool!
	snapFull := ap.SnapshotUncommitted()

	// Mutate bob (add block) and prune stale blocks across pool!
	b1 := makePricedSendBlock(bob, alice, 1, types.ZeroHash, moms[14].Identifier(), 21_000, 0, 21_000, 21_000, 5)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1}, true, 1000, 1000); err != nil {
		t.Fatalf("add bob: %v", err)
	}

	view15 := vs.AcquireView()
	req, err := NewAcknowledgementRequirement(NewMomentumStoreReader(view15, nil, sporkIdx, timeIdx))
	if err != nil {
		view15.Release()
		t.Fatalf("NewAcknowledgementRequirement: %v", err)
	}
	evicted := ap.PruneStaleUncommitted(req)
	view15.Release()

	if evicted != 3 { // a2, a3, c1
		t.Fatalf("PruneStaleUncommitted evicted = %d, want 3 (a2, a3, c1)", evicted)
	}
	if len(ap.GetUncommittedAccountBlocksByAddress(alice)) != 1 {
		t.Fatal("alice should retain only a1 after pruning")
	}
	if ap.HasUncommittedBlocks(carol) {
		t.Fatal("carol manager should be deleted after all blocks evicted")
	}
	if !ap.HasUncommittedBlocks(types.PlasmaContract) {
		t.Fatal("embedded contract block must be exempt from recency pruning")
	}

	// Targeted RestoreUncommitted(snapPartial): restores alice (3 blocks) AND deletes bob, while carol remains pruned!
	ap.RestoreUncommitted(snapPartial)
	if len(ap.GetUncommittedAccountBlocksByAddress(alice)) != 3 {
		t.Fatalf("partial restore alice len = %d, want 3", len(ap.GetUncommittedAccountBlocksByAddress(alice)))
	}
	if ap.HasUncommittedBlocks(bob) {
		t.Fatal("partial restore should remove bob (which was absent at snapshot time)")
	}
	if ap.HasUncommittedBlocks(carol) {
		t.Fatal("partial restore should not touch carol")
	}

	// Full RestoreUncommitted(snapFull): restores carol too!
	ap.RestoreUncommitted(snapFull)
	if !ap.HasUncommittedBlocks(carol) || len(ap.GetUncommittedAccountBlocksByAddress(alice)) != 3 {
		t.Fatal("full restore did not restore exact pool state")
	}

	// OnMomentumCommitted: confirm a1 for alice (keeps a2, a3!), confirm competing block for carol (evicts c1!).
	c1Alt := makePricedSendBlock(carol, alice, 1, types.ZeroHash, moms[14].Identifier(), 21_000, 0, 21_000, 21_000, 99)
	ap.OnMomentumCommitted([]*nom.AccountBlock{a1, c1Alt})
	aliceAfter := ap.GetUncommittedAccountBlocksByAddress(alice)
	if len(aliceAfter) != 2 || aliceAfter[0].Hash != a2.Hash || aliceAfter[1].Hash != a3.Hash {
		t.Fatalf("after OnMomentumCommitted(a1): alice = %d blocks, want [a2, a3]", len(aliceAfter))
	}
	if ap.HasUncommittedBlocks(carol) {
		t.Fatal("carol should be deleted after competing c1Alt committed")
	}
}

// -----------------------------------------------------------------------------
// 6. MomentumPool: Fail-Closed Unknown Spork Rollback, Finality, Historical View & Listener Safety
// -----------------------------------------------------------------------------

type testChainListener struct {
	mp       *MomentumPool
	inserted atomic.Int64
	deleted  atomic.Int64
	deadlock atomic.Bool
}

func (l *testChainListener) InsertMomentum(m *nom.Momentum) {
	// Proves Unlock-Before-Callback Law: listener safely queries MomentumPool without deadlock!
	ms, rel := l.mp.GetFrontierMomentumStore()
	if ms == nil {
		l.deadlock.Store(true)
		return
	}
	_, _ = ms.Identifier()
	rel()
	_ = l.mp.Height()
	l.inserted.Add(1)
}

func (l *testChainListener) DeleteMomentum(m *nom.Momentum) {
	ms, rel := l.mp.GetFrontierMomentumStore()
	if ms == nil {
		l.deadlock.Store(true)
		return
	}
	_, _ = ms.Identifier()
	rel()
	_ = l.mp.Height()
	l.deleted.Add(1)
}

func TestMomentumPoolFailClosedSporkFinalityHistoricalAndListeners(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}

	cacheEng := storage.NewMemEngine()
	defer cacheEng.Close()
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}

	ap := NewAccountPool(nomStore)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    nomStore,
		ChainCache:  cc,
		AccountPool: ap,
		Params:      common.AlphanetParams(),
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	listener := &testChainListener{mp: mp}
	mp.RegisterListener(listener)

	alice := testUserAddr(1)
	unknownSpork := testHash(0xfe)

	var moms []*nom.Momentum
	var prev types.Hash

	// Hold AcquireInsert() around commits to prove listeners + AddMomentumTransaction never deadlock!
	mp.AcquireInsert()
	for h := uint64(1); h <= 9; h++ {
		wView := nomStore.AcquireView()
		ov := storage.NewFlatOverlay(wView, nil, nil)
		wMS := NewMomentumStoreOverlay(ov, nil, nil)
		if err := wMS.SetZnnBalance(alice, common.FromUint64(h*100)); err != nil {
			wView.Release()
			mp.ReleaseInsert()
			t.Fatalf("SetZnnBalance(%d): %v", h, err)
		}
		if h == 4 {
			// Activate an UNIMPLEMENTED spork with EnforcementHeight = 10!
			raw, _ := SporkRecord{
				ID:                unknownSpork,
				Name:              "unknown-future-spork",
				Activated:         true,
				EnforcementHeight: 10,
			}.EncodeABI()
			k := NomSporkKey(unknownSpork)
			ov.Put(k[:], raw)
		}
		m := makeMomentum(h, 1000+h*10, prev, wMS.MomentumChangesHash())
		changes := wMS.MomentumChanges() // deliberately omit momentum SetFrontier to test ensureMomentumFrontierPatch!
		wView.Release()

		err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  changes,
		})
		if err != nil {
			mp.ReleaseInsert()
			t.Fatalf("AddMomentumTransaction(%d): %v", h, err)
		}
		moms = append(moms, m)
		prev = m.Hash
	}

	// Height 10 enforces unknownSpork -> MUST fail closed with ErrUnknownActiveSpork AND Pop() back to 9!
	m10 := makeMomentum(10, 1100, prev, types.ZeroHash)
	err = mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m10},
		Changes:  storage.NewPatch(),
	})
	mp.ReleaseInsert()

	if !errors.Is(err, ErrUnknownActiveSpork) {
		t.Fatalf("AddMomentumTransaction(10) err = %v, want ErrUnknownActiveSpork", err)
	}
	if mp.Height() != 9 || mp.Hash() != moms[8].Hash {
		t.Fatalf("after fail-closed unknown spork: frontier = (%d, %s), want (9, %s)", mp.Height(), mp.Hash(), moms[8].Hash)
	}
	if mp.SporkIndex().Height() != 9 || mp.TimestampIndex().Height() != 9 || cc.Height() != 9 {
		t.Fatalf("indexes diverged after unknown-spork rollback: spork=%d time=%d cache=%d, want 9",
			mp.SporkIndex().Height(), mp.TimestampIndex().Height(), cc.Height())
	}
	if listener.inserted.Load() != 9 || listener.deleted.Load() != 0 || listener.deadlock.Load() {
		t.Fatalf("listener counts = (ins=%d del=%d deadlock=%v), want (9, 0, false)",
			listener.inserted.Load(), listener.deleted.Load(), listener.deadlock.Load())
	}

	// Non-matching PreviousHash at height curH+1 MUST fail closed with storage.ErrHeightMismatch!
	mBadPrev := makeMomentum(10, 1100, testHash(0x99), types.ZeroHash)
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: mBadPrev},
		Changes:  storage.NewPatch(),
	}); !errors.Is(err, storage.ErrHeightMismatch) {
		t.Fatalf("bad PreviousHash err = %v, want storage.ErrHeightMismatch", err)
	}

	// Historical GetMomentumStoreAt(height 5) must read Alice's height-5 ZNN balance (500, NOT 900)!
	histMS, histRel, err := mp.GetMomentumStoreAt(moms[4].Identifier())
	if err != nil {
		t.Fatalf("GetMomentumStoreAt(5): %v", err)
	}
	znn5, err := histMS.GetZnnBalance(alice)
	histHH, errHH := histMS.Identifier()
	histRel()
	if err != nil || errHH != nil || znn5 != common.FromUint64(500) || histHH != moms[4].Identifier() {
		t.Fatalf("historical store(5): znn=%s hh=%+v errs=(%v,%v), want znn=500", znn5.String(), histHH, err, errHH)
	}
	if _, _, err := mp.GetMomentumStoreAt(types.HashHeight{Hash: testHash(0xaa), Height: 5}); !errors.Is(err, ErrMomentumNotFound) {
		t.Fatalf("non-canonical GetMomentumStoreAt err = %v, want ErrMomentumNotFound", err)
	}

	// FinalityWatermark enforcement: set finalized=7 -> RollbackTo(6) refused; RollbackTo(7) ok; Pop() at 7 refused!
	mp.SetFinalizedHeight(7)
	if mp.FinalizedHeight() != 7 {
		t.Fatalf("FinalizedHeight = %d, want 7", mp.FinalizedHeight())
	}
	if err := mp.RollbackTo(6); !errors.Is(err, storage.ErrBelowFinalizedHeight) {
		t.Fatalf("RollbackTo(6) below finalized=7 err = %v, want ErrBelowFinalizedHeight", err)
	}
	if mp.Height() != 9 {
		t.Fatalf("failed RollbackTo mutated height to %d, want 9", mp.Height())
	}
	if err := mp.RollbackTo(7); err != nil {
		t.Fatalf("RollbackTo(7): %v", err)
	}
	if mp.Height() != 7 || mp.SporkIndex().Height() != 7 || mp.TimestampIndex().Height() != 7 || cc.Height() != 7 {
		t.Fatalf("after RollbackTo(7): mp=%d spork=%d time=%d cache=%d",
			mp.Height(), mp.SporkIndex().Height(), mp.TimestampIndex().Height(), cc.Height())
	}
	if listener.deleted.Load() != 2 {
		t.Fatalf("DeleteMomentum listener calls = %d, want 2", listener.deleted.Load())
	}
	if err := mp.Pop(); !errors.Is(err, storage.ErrBelowFinalizedHeight) {
		t.Fatalf("Pop() at finalized height 7 err = %v, want ErrBelowFinalizedHeight", err)
	}
}

// -----------------------------------------------------------------------------
// 7. Concurrent -race Stress Test Across MomentumPool & AccountPool
// -----------------------------------------------------------------------------

func TestMomentumPoolAndAccountPoolConcurrentRace(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	cacheEng := storage.NewMemEngine()
	defer cacheEng.Close()
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	ap := NewAccountPool(nomStore)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    nomStore,
		ChainCache:  cc,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	alice := testUserAddr(1)
	bob := testUserAddr(2)

	// Commit initial genesis momentum.
	m1 := makeMomentum(1, 1000, types.ZeroHash, types.ZeroHash)
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("add genesis: %v", err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// 4 concurrent lock-free readers hammering MomentumPool & AccountPool simultaneously.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			unseen := indexedUserAddr(uint32(10_000 + id))
			for {
				select {
				case <-stop:
					return
				default:
					ms, rel := mp.GetFrontierMomentumStore()
					if ms != nil {
						_, _ = ms.Frontier()
						_, _ = ms.GetMomentumBeforeTime(1050)
						_ = ms.SporkMask()
						rel()
					}
					if histMS, hRel, hErr := mp.GetMomentumStoreAt(m1.Identifier()); hErr == nil && histMS != nil {
						_, _ = histMS.Identifier()
						hRel()
					}
					fs, fRel := ap.GetFrontierAccountStore(alice)
					_, _ = fs.Identifier()
					fRel()
					uFS, uRel := ap.GetFrontierAccountStore(unseen)
					_, _ = uFS.Identifier()
					uRel()
					_ = ap.HasUncommittedBlocks(unseen)
				}
			}
		}(r)
	}

	// Writer repeatedly advances momentums 2..6, adds/replaces uncommitted blocks, and rolls back to 1.
	for round := 0; round < 15; round++ {
		prev := m1.Hash
		for h := uint64(2); h <= 6; h++ {
			b := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m1.Identifier(), 21_000+uint64(round), 0, 21_000, 21_000+uint64(round), uint64(round*100+int(h)))
			_ = ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b}, true, 1000, 1000)

			m := makeMomentum(h, 1000+h*10, prev, types.ZeroHash)
			if err := mp.AddMomentumTransaction(&MomentumTransaction{
				Detailed: &nom.DetailedMomentum{Momentum: m},
				Changes:  storage.NewPatch(),
			}); err != nil {
				t.Fatalf("round %d add(%d): %v", round, h, err)
			}
			prev = m.Hash
		}
		if err := mp.RollbackTo(1); err != nil {
			t.Fatalf("round %d RollbackTo(1): %v", round, err)
		}
	}

	close(stop)
	wg.Wait()
}

// -----------------------------------------------------------------------------
// 8. Regression Tests for #83 Review Findings (Defects #1–#5)
// -----------------------------------------------------------------------------

type historicalQueryAccountListener struct {
	mp       *MomentumPool
	histHH   types.HashHeight
	deleted  atomic.Int64
	verified atomic.Bool
}

func (l *historicalQueryAccountListener) InsertAccountBlock(_ types.Address, _ *nom.AccountBlock) {}

func (l *historicalQueryAccountListener) DeleteAccountBlock(_ types.Address, _ *nom.AccountBlock) {
	// Acquires mp.opMu internally via GetMomentumStoreAt(< frontier): would immediately
	// deadlock if MomentumPool held mp.opMu across AccountPool listener callbacks!
	ms, rel, err := l.mp.GetMomentumStoreAt(l.histHH)
	if err == nil && ms != nil {
		id, idErr := ms.Identifier()
		rel()
		if idErr == nil && id == l.histHH {
			l.verified.Store(true)
		}
	}
	l.deleted.Add(1)
}

func TestAccountEventListenerCallsHistoricalMomentumStoreNoDeadlock(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	ap := NewAccountPool(nomStore)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    nomStore,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	m1 := makeMomentum(1, 1000, types.ZeroHash, types.ZeroHash)
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("add m1: %v", err)
	}

	alice := testUserAddr(1)
	bob := testUserAddr(2)
	b1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m1.Identifier(), 21_000, 0, 21_000, 21_000, 1)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1}, true, 1000, 1000); err != nil {
		t.Fatalf("add b1 to pool: %v", err)
	}

	listener := &historicalQueryAccountListener{mp: mp, histHH: m1.Identifier()}
	ap.RegisterListener(listener)

	// Momentum 2 confirms b1 -> triggers DeleteAccountBlock -> calls mp.GetMomentumStoreAt(m1) (historical < 2)!
	m2 := makeMomentum(2, 1010, m1.Hash, types.ZeroHash)
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{
			Momentum:      m2,
			AccountBlocks: []*nom.AccountBlock{b1},
		},
		Changes: storage.NewPatch(),
	}); err != nil {
		t.Fatalf("add m2: %v", err)
	}

	if listener.deleted.Load() != 1 || !listener.verified.Load() {
		t.Fatalf("listener deleted=%d verified=%v, want (1, true)", listener.deleted.Load(), listener.verified.Load())
	}
	if ap.HasUncommittedBlocks(alice) {
		t.Fatal("alice uncommitted b1 should have been pruned after momentum 2")
	}
}

func TestAccountPoolOrphanPruningAcrossReorgRollbackAndDescendantOverlap(t *testing.T) {
	alice := testUserAddr(1)
	bob := testUserAddr(2)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	commitBlockToStore := func(t *testing.T, vs *storage.VersionedStore, momH uint64, blk *nom.AccountBlock) {
		t.Helper()
		view := vs.AcquireView()
		acctPref := AccountStorePrefix(blk.Address)
		acctOv := storage.NewFlatOverlay(view, nil, acctPref[:])
		as := NewAccountStoreOverlay(blk.Address, acctOv)
		if err := as.SetFrontier(blk); err != nil {
			view.Release()
			t.Fatalf("SetFrontier: %v", err)
		}
		momOv := storage.NewFlatOverlay(view, nil, nil)
		ms := NewMomentumStoreOverlay(momOv, nil, nil)
		if err := ms.ApplyAccountBlockCommit(blk, acctOv.Changes(), momH); err != nil {
			view.Release()
			t.Fatalf("ApplyAccountBlockCommit: %v", err)
		}
		m := makeMomentum(momH, 1000+momH*10, view.Hash, ms.MomentumChangesHash())
		if err := ms.SetFrontier(m); err != nil {
			view.Release()
			t.Fatalf("ms.SetFrontier: %v", err)
		}
		view.Release()
		if err := vs.Add(momH, m.Hash, ms.FullChanges()); err != nil {
			t.Fatalf("vs.Add(%d): %v", momH, err)
		}
	}

	// Scenario A (Reorg): B2(h=2, prev=B1_A) is in pool with HUGE price; reorg replaces B1_A with B1_B.
	// Both OnMomentumCommitted(B1_B) and lazy prune on Add(B2_new{prev=B1_B}) must evict orphan B2!
	{
		eng := storage.NewMemEngine()
		defer eng.Close()
		vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
		defer vs.Close()

		b1A := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
		commitBlockToStore(t, vs, 1, b1A)

		ap := NewAccountPool(vs)
		b2Orphan := makePricedSendBlock(alice, bob, 2, b1A.Hash, ma, 999_000, 0, 21_000, 999_000, 2)
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b2Orphan}, true, 1000, 1000); err != nil {
			t.Fatalf("add b2Orphan: %v", err)
		}

		// Reorg: pop B1_A and commit competing B1_B at height 1!
		if err := vs.Pop(); err != nil {
			t.Fatalf("vs.Pop: %v", err)
		}
		b1B := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 99)
		commitBlockToStore(t, vs, 1, b1B)

		// First verify lazy prune on AddAccountBlockTransaction (even with MUCH LOWER price than b2Orphan!).
		b2New := makePricedSendBlock(alice, bob, 2, b1B.Hash, ma, 21_000, 0, 21_000, 21_000, 3)
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b2New}, true, 1000, 1000); err != nil {
			t.Fatalf("Add(b2New) after reorg failed (orphan b2 survived!): %v", err)
		}
		uncomm := ap.GetUncommittedAccountBlocksByAddress(alice)
		if len(uncomm) != 1 || uncomm[0].Hash != b2New.Hash {
			t.Fatalf("after reorg add: got %v, want [b2New]", uncomm)
		}

		// Also verify OnMomentumCommitted directly evicts orphan B2 when B1_C commits at height 1!
		b1C := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 100)
		ap.OnMomentumCommitted([]*nom.AccountBlock{b1C})
		if ap.HasUncommittedBlocks(alice) {
			t.Fatal("OnMomentumCommitted with competing height-1 block left orphaned height-2 block in pool")
		}
	}

	// Scenario B (Rollback to height 0): B1 committed, B2(h=2, prev=B1) in pool, vs.Pop() -> height 0.
	// Adding B1_new(h=1, prev=ZeroHash) must evict orphaned B2 and succeed!
	{
		eng := storage.NewMemEngine()
		defer eng.Close()
		vs, _ := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
		defer vs.Close()

		b1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
		commitBlockToStore(t, vs, 1, b1)

		ap := NewAccountPool(vs)
		b2Orphan := makePricedSendBlock(alice, bob, 2, b1.Hash, ma, 21_000, 0, 21_000, 21_000, 2)
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b2Orphan}, true, 1000, 1000); err != nil {
			t.Fatalf("add b2Orphan: %v", err)
		}

		// Roll back store all the way to height 0 (committedHH == ZeroHashHeight).
		if err := vs.Pop(); err != nil {
			t.Fatalf("vs.Pop to 0: %v", err)
		}
		b1New := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 77)
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1New}, true, 1000, 1000); err != nil {
			t.Fatalf("Add(b1New) after height-0 rollback failed: %v", err)
		}
		uncomm := ap.GetUncommittedAccountBlocksByAddress(alice)
		if len(uncomm) != 1 || uncomm[0].Hash != b1New.Hash {
			t.Fatalf("after height-0 rollback: got %v, want [b1New]", uncomm)
		}
	}

	// Scenario C (Descendant overlap): uncommitted ContractReceive spanning [1..2] when height 1 commits on-chain!
	{
		ap := NewAccountPool(nil)
		desc := makeSendBlock(types.PlasmaContract, bob, 1, types.ZeroHash, ma, types.QsrTokenStandard, 50)
		cr := makeReceiveBlock(types.PlasmaContract, 2, desc.Hash, ma, testHash(0x41))
		cr.DescendantBlocks = []*nom.AccountBlock{desc}
		cr.Hash = cr.ComputeHash()
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: cr}, true, 1000, 1000); err != nil {
			t.Fatalf("add cr: %v", err)
		}

		competingH1 := makeReceiveBlock(types.PlasmaContract, 1, types.ZeroHash, ma, testHash(0x42))
		ap.OnMomentumCommitted([]*nom.AccountBlock{competingH1})
		if ap.HasUncommittedBlocks(types.PlasmaContract) {
			t.Fatal("overlapping ContractReceive [1..2] survived competing height-1 commit!")
		}
	}
}

func TestAccountPoolDuplicateWrongPrevHashAndDescendantAddressCheck(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := testUserAddr(1)
	bob := testUserAddr(2)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	b1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1}, true, 1000, 1000); err != nil {
		t.Fatalf("add b1: %v", err)
	}

	// Same (Hash, Height) with WRONG PreviousHash MUST return ErrAccountBlockGap (matching Bend model!), NOT ErrBlockAlreadyInPool!
	b1WrongPrev := b1.Copy()
	b1WrongPrev.PreviousHash = testHash(0xde)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1WrongPrev}, true, 1000, 1000); !errors.Is(err, ErrAccountBlockGap) {
		t.Fatalf("duplicate hash with wrong PreviousHash err = %v, want ErrAccountBlockGap", err)
	}

	// Same (Hash, Height) with matching PreviousHash returns ErrBlockAlreadyInPool.
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1.Copy()}, true, 1000, 1000); !errors.Is(err, ErrBlockAlreadyInPool) {
		t.Fatalf("true duplicate err = %v, want ErrBlockAlreadyInPool", err)
	}

	// Descendant with mismatched Address MUST be rejected with ErrAccountAddressMismatch by both Add and ForceAdd!
	badDesc := makeSendBlock(types.TokenContract, bob, 1, types.ZeroHash, ma, types.QsrTokenStandard, 10)
	badParent := makeReceiveBlock(types.PlasmaContract, 2, badDesc.Hash, ma, testHash(0x55))
	badParent.DescendantBlocks = []*nom.AccountBlock{badDesc}
	badParent.Hash = badParent.ComputeHash()
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: badParent}, true, 1000, 1000); !errors.Is(err, ErrAccountAddressMismatch) {
		t.Fatalf("Add mismatched descendant addr err = %v, want ErrAccountAddressMismatch", err)
	}
	if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: badParent}); !errors.Is(err, ErrAccountAddressMismatch) {
		t.Fatalf("ForceAdd mismatched descendant addr err = %v, want ErrAccountAddressMismatch", err)
	}
}

func TestNewMomentumPoolResetsStaleIndexesAtHeightZero(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}

	// Pre-populate stale SporkIndex, TimestampIndex, and ChainCache while NomStore is at height 0!
	staleSpork := NewSporkIndex(nil)
	p, err := makeSporkPatch(SporkRecord{
		ID: types.AcceleratorSpork, Name: "stale", Activated: true, EnforcementHeight: 2,
	})
	if err != nil {
		t.Fatalf("makeSporkPatch: %v", err)
	}
	if err := staleSpork.ApplyPatch(2, p); err != nil {
		t.Fatalf("staleSpork.ApplyPatch: %v", err)
	}

	staleTime := NewTimestampIndex()
	_ = staleTime.Append(1, 1000)
	_ = staleTime.Append(2, 1010)

	staleDeleg := NewDelegationIndex()
	dp := storage.NewPatch()
	testPutFrontier(dp, 1, testHash(1))
	testPutPillar(t, dp, PillarInfoRecord{Name: "StalePillar", BlockProducingAddress: testUserAddr(99)})
	testPutDelegation(t, dp, testUserAddr(100), "StalePillar")
	testPutZnn(dp, testUserAddr(100), common.FromUint64(500))
	if err := staleDeleg.ApplyPatch(1, dp); err != nil {
		t.Fatalf("staleDeleg.ApplyPatch: %v", err)
	}

	cacheEng := storage.NewMemEngine()
	defer cacheEng.Close()
	staleCache, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	if err := staleCache.Add(1, testHash(1), storage.NewPatch()); err != nil {
		t.Fatalf("staleCache.Add(1): %v", err)
	}

	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:        nomStore,
		ChainCache:      staleCache,
		SporkIndex:      staleSpork,
		TimestampIndex:  staleTime,
		DelegationIndex: staleDeleg,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool(height=0 with stale indexes): %v", err)
	}
	defer mp.Close()

	if mp.SporkIndex().Height() != 0 || len(mp.SporkIndex().AllSporks()) != 0 {
		t.Fatalf("stale SporkIndex not reset at height 0: h=%d sporks=%d", mp.SporkIndex().Height(), len(mp.SporkIndex().AllSporks()))
	}
	if mp.TimestampIndex().Height() != 0 {
		t.Fatalf("stale TimestampIndex not reset at height 0: h=%d", mp.TimestampIndex().Height())
	}
	if mp.DelegationIndex().Height() != 0 || mp.DelegationIndex().ActivePillarCount() != 0 || mp.DelegationIndex().BackerCount() != 0 {
		t.Fatalf("stale DelegationIndex not reset at height 0: h=%d active=%d backers=%d",
			mp.DelegationIndex().Height(), mp.DelegationIndex().ActivePillarCount(), mp.DelegationIndex().BackerCount())
	}
	if mp.ChainCache().Height() != 0 {
		t.Fatalf("stale ChainCache not reset at height 0: h=%d", mp.ChainCache().Height())
	}
}

func TestMomentumPoolDelegationIndexLifecycleRollbackSporkAndRestart(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer nomStore.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{NomStore: nomStore})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}

	prodA := testUserAddr(10)
	prodB := testUserAddr(11)
	prodG := testUserAddr(12)
	backer1 := testUserAddr(20)
	backer2 := testUserAddr(21)
	allPillars := []string{"Alpha", "Beta", "Gamma"}

	checkParity := func(label string) {
		t.Helper()
		ms, rel := mp.GetFrontierMomentumStore()
		defer rel()
		if ms.DelegationIndex() != mp.DelegationIndex() {
			t.Fatalf("%s: GetFrontierMomentumStore did not wire mp.DelegationIndex()", label)
		}
		hh, err := ms.Identifier()
		if err != nil {
			t.Fatalf("%s: Identifier: %v", label, err)
		}
		full, err := ComputePillarDelegationsFullScan(ms)
		if err != nil {
			t.Fatalf("%s: ComputePillarDelegationsFullScan: %v", label, err)
		}
		viaMS, err := ms.ComputePillarDelegations()
		if err != nil {
			t.Fatalf("%s: ms.ComputePillarDelegations: %v", label, err)
		}
		assertDelegationsEqual(t, label+" ms vs full", viaMS, full)
		if hh.Height > 0 {
			fast, matched := mp.DelegationIndex().DelegationsForFrontier(hh)
			if !matched {
				t.Fatalf("%s: DelegationsForFrontier(%+v) missed (idx=%+v)", label, hh, mp.DelegationIndex().Identifier())
			}
			assertDelegationsEqual(t, label+" fast vs full", fast, full)
		}
		for _, name := range allPillars {
			fullB, err := ComputePillarBackersFullScan(ms, name)
			if err != nil {
				t.Fatalf("%s: ComputePillarBackersFullScan(%q): %v", label, name, err)
			}
			viaB, err := ms.ComputePillarBackers(name)
			if err != nil {
				t.Fatalf("%s: ms.ComputePillarBackers(%q): %v", label, name, err)
			}
			assertBackersEqual(t, fmt.Sprintf("%s backers(%q)", label, name), viaB, fullB)
		}
	}

	makeMom := func(h uint64, prev types.Hash, ts uint64) *nom.Momentum {
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          h,
			PreviousHash:    prev,
			TimestampUnix:   ts,
		}
		m.Hash = m.ComputeHash()
		return m
	}

	// Height 1: Register Alpha & Beta, fund backer1=1000 ZNN, delegate backer1 -> Alpha.
	m1 := makeMom(1, types.ZeroHash, 1000)
	p1 := storage.NewPatch()
	testPutPillar(t, p1, PillarInfoRecord{Name: "Alpha", BlockProducingAddress: prodA, RevokeTime: 0})
	testPutPillar(t, p1, PillarInfoRecord{Name: "Beta", BlockProducingAddress: prodB, RevokeTime: 0})
	testPutZnn(p1, backer1, common.FromUint64(1000))
	testPutDelegation(t, p1, backer1, "Alpha")
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  p1,
	}); err != nil {
		t.Fatalf("Add h1: %v", err)
	}
	checkParity("h1")

	// Height 2: Fund backer2=2500 ZNN, delegate backer2 -> Beta.
	m2 := makeMom(2, m1.Hash, 1010)
	p2 := storage.NewPatch()
	testPutZnn(p2, backer2, common.FromUint64(2500))
	testPutDelegation(t, p2, backer2, "Beta")
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  p2,
	}); err != nil {
		t.Fatalf("Add h2: %v", err)
	}
	checkParity("h2")

	// Height 3: Re-delegate backer1 Alpha -> Beta (Beta=3500, Alpha=0).
	m3 := makeMom(3, m2.Hash, 1020)
	p3 := storage.NewPatch()
	testPutDelegation(t, p3, backer1, "Beta")
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m3},
		Changes:  p3,
	}); err != nil {
		t.Fatalf("Add h3: %v", err)
	}
	checkParity("h3")

	// Pin MVCC frontier view at height 3 before advancing & rolling back.
	pinnedMS3, relPinned3 := mp.GetFrontierMomentumStore()
	defer relPinned3()
	wantH3, err := pinnedMS3.ComputePillarDelegations()
	if err != nil {
		t.Fatalf("pinnedMS3 initial ComputePillarDelegations: %v", err)
	}

	// Height 4: Revoke Beta (only Alpha remains active with weight 0).
	m4 := makeMom(4, m3.Hash, 1030)
	p4 := storage.NewPatch()
	testPutPillar(t, p4, PillarInfoRecord{Name: "Beta", BlockProducingAddress: prodB, RevokeTime: 1030})
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m4},
		Changes:  p4,
	}); err != nil {
		t.Fatalf("Add h4: %v", err)
	}
	checkParity("h4-revoke-beta")

	// Historical GetMomentumStoreAt(m2) must match height-2 delegations while frontier is at height 4!
	histMS2, relHist2, err := mp.GetMomentumStoreAt(m2.Identifier())
	if err != nil {
		t.Fatalf("GetMomentumStoreAt(m2): %v", err)
	}
	histDels2, err := histMS2.ComputePillarDelegations()
	relHist2()
	if err != nil {
		t.Fatalf("histMS2.ComputePillarDelegations: %v", err)
	}
	if len(histDels2) != 2 || histDels2[0].Name != "Beta" || histDels2[0].Weight != common.FromUint64(2500) ||
		histDels2[1].Name != "Alpha" || histDels2[1].Weight != common.FromUint64(1000) {
		t.Fatalf("historical h2 delegations = %+v, want [Beta(2500), Alpha(1000)]", histDels2)
	}

	// Height 5: Unknown active spork enforced at height 5 ALSO mutating pillars/delegations/ZNN!
	// Must fail closed with ErrUnknownActiveSpork AND cleanly roll mp.DelegationIndex() back to height 4!
	m5 := makeMom(5, m4.Hash, 1040)
	p5, err := makeSporkPatch(SporkRecord{
		ID:                testHash(0xee),
		Name:              "unknown-future-spork",
		Activated:         true,
		EnforcementHeight: 5,
	})
	if err != nil {
		t.Fatalf("makeSporkPatch: %v", err)
	}
	testPutPillar(t, p5, PillarInfoRecord{Name: "Gamma", BlockProducingAddress: prodG, RevokeTime: 0})
	testPutDelegation(t, p5, backer1, "Gamma")
	testPutZnn(p5, backer1, common.FromUint64(9999))
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m5},
		Changes:  p5,
	}); !errors.Is(err, ErrUnknownActiveSpork) {
		t.Fatalf("Add h5 (unknown spork) err = %v, want ErrUnknownActiveSpork", err)
	}
	if mp.Height() != 4 || mp.DelegationIndex().Height() != 4 || mp.DelegationIndex().ActivePillarCount() != 1 {
		t.Fatalf("post unknown-spork rollback state: mpH=%d delegH=%d active=%d",
			mp.Height(), mp.DelegationIndex().Height(), mp.DelegationIndex().ActivePillarCount())
	}
	checkParity("h4-after-unknown-spork-rollback")

	// Pop() 4 -> 3 (un-revokes Beta with exact 3,500 weight!).
	if err := mp.Pop(); err != nil {
		t.Fatalf("Pop(4->3): %v", err)
	}
	checkParity("h3-after-pop")

	// RollbackTo(1) (3 -> 1: restores Alpha=1000, Beta=0).
	if err := mp.RollbackTo(1); err != nil {
		t.Fatalf("RollbackTo(1): %v", err)
	}
	checkParity("h1-after-rollback-to-1")

	// Pinned pre-reorg MVCC MomentumStore at height 3 MUST STILL see exact height-3 delegations!
	gotPinned3, err := pinnedMS3.ComputePillarDelegations()
	if err != nil {
		t.Fatalf("pinnedMS3 ComputePillarDelegations post-rollback: %v", err)
	}
	assertDelegationsEqual(t, "pinnedMS3 MVCC isolation", gotPinned3, wantH3)

	// Re-open fresh MomentumPool over existing height-1 NomStore -> auto-rebuilds DelegationIndex!
	mpRestart, err := NewMomentumPool(MomentumPoolConfig{NomStore: nomStore})
	if err != nil {
		t.Fatalf("NewMomentumPool(restart at h1): %v", err)
	}
	if mpRestart.DelegationIndex().Identifier() != m1.Identifier() {
		t.Fatalf("restarted DelegationIndex identifier = %+v, want %+v", mpRestart.DelegationIndex().Identifier(), m1.Identifier())
	}
	msR, relR := mpRestart.GetFrontierMomentumStore()
	delsR, err := msR.ComputePillarDelegations()
	fullR, errFull := ComputePillarDelegationsFullScan(msR)
	relR()
	if err != nil || errFull != nil {
		t.Fatalf("restarted compute err=%v fullErr=%v", err, errFull)
	}
	assertDelegationsEqual(t, "restarted-h1", delsR, fullR)

	// RollbackTo(0) -> resets DelegationIndex cleanly to height 0!
	if err := mpRestart.RollbackTo(0); err != nil {
		t.Fatalf("RollbackTo(0): %v", err)
	}
	if mpRestart.DelegationIndex().Height() != 0 || mpRestart.DelegationIndex().ActivePillarCount() != 0 || mpRestart.DelegationIndex().BackerCount() != 0 {
		t.Fatalf("after RollbackTo(0): h=%d active=%d backers=%d",
			mpRestart.DelegationIndex().Height(), mpRestart.DelegationIndex().ActivePillarCount(), mpRestart.DelegationIndex().BackerCount())
	}
}

type insertLockProbeChainListener struct {
	mp       *MomentumPool
	mu       sync.Mutex
	inserted []uint64
	deleted  []uint64
}

func (l *insertLockProbeChainListener) InsertMomentum(m *nom.Momentum) {
	// Proves L1 AcquireInsert() is NOT held inside the callback (would deadlock if held!).
	l.mp.AcquireInsert()
	l.mp.ReleaseInsert()
	l.mu.Lock()
	l.inserted = append(l.inserted, m.Height)
	l.mu.Unlock()
}

func (l *insertLockProbeChainListener) DeleteMomentum(m *nom.Momentum) {
	l.mp.AcquireInsert()
	l.mp.ReleaseInsert()
	l.mu.Lock()
	l.deleted = append(l.deleted, m.Height)
	l.mu.Unlock()
}

func TestMomentumPoolCommitCoalescedBatchAndDeferredEvents(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	ap := NewAccountPool(nomStore)
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    nomStore,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	l := &insertLockProbeChainListener{mp: mp}
	mp.RegisterListener(l)

	// Commit genesis height 1 via AddMomentumTransactionDeferred while holding L1.
	m1 := makeMomentum(1, 1000, types.ZeroHash, types.ZeroHash)
	mp.AcquireInsert()
	ev1, err := mp.AddMomentumTransactionDeferred(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  storage.NewPatch(),
	})
	if err != nil {
		mp.ReleaseInsert()
		t.Fatalf("AddMomentumTransactionDeferred(1): %v", err)
	}
	// Listener MUST NOT have fired yet while L1 is held!
	l.mu.Lock()
	if len(l.inserted) != 0 {
		l.mu.Unlock()
		mp.ReleaseInsert()
		t.Fatalf("InsertMomentum fired before Notify/ReleaseInsert: %v", l.inserted)
	}
	l.mu.Unlock()
	mp.ReleaseInsert()
	ev1.Notify()

	// Seed an uncommitted block in AccountPool and confirm it via CommitCoalescedBatch(2..4).
	alice := testUserAddr(10)
	bob := testUserAddr(11)
	b1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m1.Identifier(), 21_000, 0, 21_000, 21_000, 1)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b1}, true, 1000, 1000); err != nil {
		t.Fatalf("AddAccountBlockTransaction: %v", err)
	}
	apListener := &historicalQueryAccountListener{mp: mp, histHH: m1.Identifier()}
	ap.RegisterListener(apListener)

	mp.AcquireInsert()
	bc, err := nomStore.NewBatchCommitter()
	if err != nil {
		mp.ReleaseInsert()
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	var items []CoalescedMomentumItem
	prev := m1.Hash
	for h := uint64(2); h <= 4; h++ {
		m := makeMomentum(h, 1000+h*10, prev, types.ZeroHash)
		var blocks []*nom.AccountBlock
		if h == 3 {
			blocks = []*nom.AccountBlock{b1}
		}
		fp, err := ensureMomentumFrontierPatch(m, storage.NewPatch())
		if err != nil {
			bc.Abort()
			mp.ReleaseInsert()
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", h, err)
		}
		if err := bc.Stage(h, m.Hash, fp); err != nil {
			bc.Abort()
			mp.ReleaseInsert()
			t.Fatalf("bc.Stage(%d): %v", h, err)
		}
		items = append(items, CoalescedMomentumItem{
			Detailed:  &nom.DetailedMomentum{Momentum: m, AccountBlocks: blocks},
			FullPatch: fp,
		})
		prev = m.Hash
	}

	evBatch, err := mp.CommitCoalescedBatch(bc, items)
	if err != nil {
		mp.ReleaseInsert()
		t.Fatalf("CommitCoalescedBatch: %v", err)
	}
	// ZERO callbacks fired while L1 is held!
	if apListener.deleted.Load() != 0 {
		mp.ReleaseInsert()
		t.Fatalf("AccountPool listener fired while L1 held")
	}
	mp.ReleaseInsert()

	// Fire deferred callbacks strictly outside L1 & opMu.
	evBatch.Notify()

	if mp.Height() != 4 || ap.HasUncommittedBlocks(alice) {
		t.Fatalf("post CommitCoalescedBatch: height=%d hasUncommitted=%v", mp.Height(), ap.HasUncommittedBlocks(alice))
	}
	if apListener.deleted.Load() != 1 || !apListener.verified.Load() {
		t.Fatalf("apListener deleted=%d verified=%v, want (1, true)", apListener.deleted.Load(), apListener.verified.Load())
	}
	l.mu.Lock()
	wantIns := []uint64{1, 2, 3, 4}
	if len(l.inserted) != len(wantIns) {
		l.mu.Unlock()
		t.Fatalf("inserted = %v, want %v", l.inserted, wantIns)
	}
	for i := range wantIns {
		if l.inserted[i] != wantIns[i] {
			l.mu.Unlock()
			t.Fatalf("inserted = %v, want %v", l.inserted, wantIns)
		}
	}
	l.mu.Unlock()

	// Deferred rollback while holding L1 -> fires descending deletes ONLY after Notify!
	mp.AcquireInsert()
	evDel, err := mp.RollbackToDeferred(2)
	if err != nil {
		mp.ReleaseInsert()
		t.Fatalf("RollbackToDeferred: %v", err)
	}
	l.mu.Lock()
	if len(l.deleted) != 0 {
		l.mu.Unlock()
		mp.ReleaseInsert()
		t.Fatalf("DeleteMomentum fired before Notify")
	}
	l.mu.Unlock()
	mp.ReleaseInsert()

	evDel.Notify()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.deleted) != 2 || l.deleted[0] != 4 || l.deleted[1] != 3 {
		t.Fatalf("deleted = %v, want [4 3]", l.deleted)
	}
}

type detailedEventProbeListener struct {
	mu       sync.Mutex
	inserted []uint64
	detailed []*nom.DetailedMomentum
}

func (l *detailedEventProbeListener) InsertMomentum(m *nom.Momentum) {
	l.mu.Lock()
	l.inserted = append(l.inserted, m.Height)
	l.mu.Unlock()
}

func (l *detailedEventProbeListener) DeleteMomentum(_ *nom.Momentum) {}

func (l *detailedEventProbeListener) InsertDetailedMomentum(dm *nom.DetailedMomentum) {
	l.mu.Lock()
	l.detailed = append(l.detailed, dm)
	l.mu.Unlock()
}

func TestMomentumPoolHistoricalStepperDetailedEventsAndCoalescedCache(t *testing.T) {
	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	cacheEng := storage.NewMemEngine()
	defer cacheEng.Close()
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}

	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:   nomStore,
		ChainCache: cc,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	dl := &detailedEventProbeListener{}
	mp.RegisterListener(dl)

	alice := testUserAddr(1)
	bob := testUserAddr(2)

	// Height 1 via AddMomentumTransaction with an AccountBlock + DescendantBlock.
	m1 := makeMomentum(1, 1000, types.ZeroHash, types.ZeroHash)
	desc1 := makeSendBlock(types.PlasmaContract, bob, 1, types.ZeroHash, types.ZeroHashHeight, types.QsrTokenStandard, 50)
	blk1 := makeReceiveBlock(types.PlasmaContract, 2, desc1.Hash, types.ZeroHashHeight, testHash(0x31))
	blk1.DescendantBlocks = []*nom.AccountBlock{desc1}
	blk1.Hash = blk1.ComputeHash()
	p1 := storage.NewPatch()
	testPutZnn(p1, alice, common.FromUint64(100))

	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{
			Momentum:      m1,
			AccountBlocks: []*nom.AccountBlock{blk1},
		},
		Changes: p1,
	}); err != nil {
		t.Fatalf("AddMomentumTransaction(1): %v", err)
	}

	// Heights 2..8 via CommitCoalescedBatch with ChainCache attached!
	bc, err := nomStore.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	moms := []*nom.Momentum{m1}
	prev := m1.Hash
	var items []CoalescedMomentumItem
	for h := uint64(2); h <= 8; h++ {
		p := storage.NewPatch()
		testPutZnn(p, alice, common.FromUint64(h*100))
		// Also write ChainPlasma on alice so ChainCache.AddCoalescedBatch extracts real entries!
		acctPref := AccountStorePrefix(alice)
		var cpKey [1 + types.AddressSize + 1]byte
		copy(cpKey[:21], acctPref[:])
		cpKey[21] = KeyAccountChainPlasma
		b32 := common.FromUint64(h * 21_000).ToBytes32()
		p.Put(cpKey[:], b32[:])

		m := makeMomentum(h, 1000+h*10, prev, types.ZeroHash)
		fp, err := ensureMomentumFrontierPatch(m, p)
		if err != nil {
			bc.Abort()
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", h, err)
		}
		if err := bc.Stage(h, m.Hash, fp); err != nil {
			bc.Abort()
			t.Fatalf("bc.Stage(%d): %v", h, err)
		}
		items = append(items, CoalescedMomentumItem{
			Detailed:  &nom.DetailedMomentum{Momentum: m},
			FullPatch: fp,
		})
		moms = append(moms, m)
		prev = m.Hash
	}

	ev, err := mp.CommitCoalescedBatch(bc, items)
	if err != nil {
		t.Fatalf("CommitCoalescedBatch: %v", err)
	}
	ev.Notify()

	if cc.Height() != 8 {
		t.Fatalf("ChainCache height after coalesced batch = %d, want 8", cc.Height())
	}
	for h := uint64(2); h <= 8; h++ {
		gotCP, err := cc.GetChainPlasma(alice, h)
		if err != nil || gotCP != common.FromUint64(h*21_000) {
			t.Fatalf("ChainCache.GetChainPlasma(%d) = (%s, %v), want %d", h, gotCP.String(), err, h*21_000)
		}
	}

	// Verify DetailedChainEventListener received all 8 DetailedMomentums including blk1 + desc1!
	dl.mu.Lock()
	if len(dl.detailed) != 8 || len(dl.inserted) != 8 {
		dl.mu.Unlock()
		t.Fatalf("detailed=%d inserted=%d, want 8 each", len(dl.detailed), len(dl.inserted))
	}
	if len(dl.detailed[0].AccountBlocks) != 1 || len(dl.detailed[0].AccountBlocks[0].DescendantBlocks) != 1 {
		dl.mu.Unlock()
		t.Fatalf("detailed[0] missing AccountBlocks or DescendantBlocks: %+v", dl.detailed[0])
	}
	dl.mu.Unlock()

	// Verify HistoricalStepper steps monotonically 8 -> 7 -> ... -> 1 (plus repeated height + upward jump)!
	frontierMS, relF := mp.GetFrontierMomentumStore()
	defer relF()
	stepper, err := mp.OpenHistoricalStepper(frontierMS)
	if err != nil {
		t.Fatalf("OpenHistoricalStepper: %v", err)
	}
	defer stepper.Close()

	for _, h := range []uint64{8, 7, 7, 5, 3, 1, 6, 2} {
		hh := moms[h-1].Identifier()
		stMS, err := stepper.StepTo(hh)
		if err != nil {
			t.Fatalf("StepTo(%d): %v", h, err)
		}
		gotBal, err := stMS.GetZnnBalance(alice)
		if err != nil || gotBal != common.FromUint64(h*100) {
			t.Fatalf("StepTo(%d) balance = (%s, %v), want %d", h, gotBal.String(), err, h*100)
		}
	}
	if _, err := stepper.StepTo(types.HashHeight{Hash: testHash(0xde), Height: 4}); !errors.Is(err, ErrMomentumNotFound) {
		t.Fatalf("non-canonical StepTo err = %v, want ErrMomentumNotFound", err)
	}
}

func TestAccountPoolGlobalBoundsDynamicPlasmaPriceGateAndEmbeddedCanonicalize(t *testing.T) {
	// 1. Global MaxUncommittedAccounts & MaxUncommittedBlocksTotal eviction + embedded protection.
	ap := NewAccountPoolWithConfig(AccountPoolConfig{
		MaxUncommittedPerAccount:  10,
		MaxUncommittedAccounts:    3,
		MaxUncommittedBlocksTotal: 4,
	})
	evictedAddrs := make([]types.Address, 0)
	ap.RegisterListener(&funcAccountListener{
		onDelete: func(addr types.Address, _ *nom.AccountBlock) {
			evictedAddrs = append(evictedAddrs, addr)
		},
	})

	ma := types.HashHeight{Hash: testHash(1), Height: 1}
	bob := indexedUserAddr(999)

	// Add 1 embedded contract block -> must NEVER be evicted by user spam!
	emb := makeReceiveBlock(types.PlasmaContract, 1, types.ZeroHash, ma, testHash(0x11))
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: emb}, true, 1000, 1000); err != nil {
		t.Fatalf("add embedded: %v", err)
	}

	// Fill remaining 2 account slots with u1 (2 blocks) and u2 (1 block) -> 3 accounts, 4 total blocks.
	u1, u2, u3 := indexedUserAddr(1), indexedUserAddr(2), indexedUserAddr(3)
	u1b1 := makePricedSendBlock(u1, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	u1b2 := makePricedSendBlock(u1, bob, 2, u1b1.Hash, ma, 21_000, 0, 21_000, 21_000, 2)
	u2b1 := makePricedSendBlock(u2, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 3)
	for _, b := range []*nom.AccountBlock{u1b1, u1b2, u2b1} {
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b}, true, 1000, 1000); err != nil {
			t.Fatalf("seed block: %v", err)
		}
	}
	if ap.UncommittedAccountCount() != 3 || ap.UncommittedBlockCount() != 4 {
		t.Fatalf("counts = (%d, %d), want (3, 4)", ap.UncommittedAccountCount(), ap.UncommittedBlockCount())
	}

	// Adding u3b1 overflows both MaxUncommittedAccounts(3) and MaxUncommittedBlocksTotal(4) ->
	// MUST evict oldest non-embedded manager u1 (2 blocks) while preserving PlasmaContract and u2!
	u3b1 := makePricedSendBlock(u3, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 4)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: u3b1}, true, 1000, 1000); err != nil {
		t.Fatalf("add u3b1 with eviction: %v", err)
	}
	if ap.HasUncommittedBlocks(u1) {
		t.Fatal("oldest user manager u1 should have been evicted")
	}
	if !ap.HasUncommittedBlocks(types.PlasmaContract) || !ap.HasUncommittedBlocks(u2) || !ap.HasUncommittedBlocks(u3) {
		t.Fatal("PlasmaContract, u2, and u3 must all be present")
	}
	if ap.UncommittedAccountCount() != 3 || ap.UncommittedBlockCount() != 3 {
		t.Fatalf("post-eviction counts = (%d, %d), want (3, 3)", ap.UncommittedAccountCount(), ap.UncommittedBlockCount())
	}
	if len(evictedAddrs) != 2 || evictedAddrs[0] != u1 || evictedAddrs[1] != u1 {
		t.Fatalf("evicted listener events = %v, want [u1, u1]", evictedAddrs)
	}

	// Non-evictable pool (MaxUncommittedAccounts=1 occupied by embedded contract) rejects user block cleanly.
	apOnlyEmb := NewAccountPoolWithConfig(AccountPoolConfig{
		MaxUncommittedAccounts:    1,
		MaxUncommittedBlocksTotal: 10,
	})
	if err := apOnlyEmb.AddAccountBlockTransaction(&AccountBlockTransaction{Block: emb}, true, 1000, 1000); err != nil {
		t.Fatalf("apOnlyEmb add emb: %v", err)
	}
	if err := apOnlyEmb.AddAccountBlockTransaction(&AccountBlockTransaction{Block: u1b1}, true, 1000, 1000); !errors.Is(err, ErrUncommittedPoolFull) {
		t.Fatalf("non-evictable pool err = %v, want ErrUncommittedPoolFull", err)
	}
	if !apOnlyEmb.HasUncommittedBlocks(types.PlasmaContract) {
		t.Fatal("embedded manager must never be evicted")
	}

	// 2. Dynamic Plasma fast-forward ValidPrice gate in AddAccountBlockTransaction Case 1.
	apPrice := NewAccountPool(nil)
	underpriced := makePricedSendBlock(u1, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 77)
	// At pF=2000, pW=1000, BasePlasma=21_000 requires FusedPlasma >= 42_000 -> 21_000 must fail with ErrBlockPriceTooSmall!
	err := apPrice.AddAccountBlockTransaction(&AccountBlockTransaction{Block: underpriced}, true, 2000, 1000)
	if !errors.Is(err, pow.ErrBlockPriceTooSmall) {
		t.Fatalf("underpriced DP block err = %v, want pow.ErrBlockPriceTooSmall", err)
	}
	if apPrice.UncommittedAccountCount() != 0 {
		t.Fatal("rejected underpriced block polluted ap.managers")
	}
	validPriced := makePricedSendBlock(u1, bob, 1, types.ZeroHash, ma, 42_000, 0, 21_000, 42_000, 78)
	if err := apPrice.AddAccountBlockTransaction(&AccountBlockTransaction{Block: validPriced}, true, 2000, 1000); err != nil {
		t.Fatalf("valid-priced DP block failed: %v", err)
	}

	// 3. Same-hash embedded ContractReceive canonicalization of poisoned plasma fields.
	apCanon := NewAccountPool(nil)
	crCanonical := makeReceiveBlock(types.TokenContract, 1, types.ZeroHash, ma, testHash(0x61))
	crCanonical.ChangesHash = testHash(0xab)
	crCanonical.BasePlasma = 0
	crCanonical.TotalPlasma = 0
	crCanonical.Hash = crCanonical.ComputeHash()

	crPoisoned := crCanonical.Copy()
	crPoisoned.BasePlasma = 21_000
	crPoisoned.TotalPlasma = 21_000
	// BasePlasma & TotalPlasma are unhashed, so crPoisoned.Hash == crCanonical.Hash!
	if crPoisoned.ComputeHash() != crCanonical.Hash {
		t.Fatal("expected identical hash on unhashed plasma fields")
	}

	crNext := makeReceiveBlock(types.TokenContract, 2, crCanonical.Hash, ma, testHash(0x62))
	crNext.ChangesHash = testHash(0xac)
	crNext.Hash = crNext.ComputeHash()

	if err := apCanon.AddAccountBlockTransaction(&AccountBlockTransaction{Block: crPoisoned}, true, 1000, 1000); err != nil {
		t.Fatalf("add crPoisoned: %v", err)
	}
	if err := apCanon.AddAccountBlockTransaction(&AccountBlockTransaction{Block: crNext}, true, 1000, 1000); err != nil {
		t.Fatalf("add crNext: %v", err)
	}

	// Adding crCanonical at replaceIdx=0 MUST canonicalize BasePlasma/TotalPlasma to 0 WITHOUT dropping crNext!
	if err := apCanon.AddAccountBlockTransaction(&AccountBlockTransaction{Block: crCanonical}, true, 1000, 1000); err != nil {
		t.Fatalf("canonicalize crCanonical failed: %v", err)
	}
	gotToken := apCanon.GetUncommittedAccountBlocksByAddress(types.TokenContract)
	if len(gotToken) != 2 || gotToken[0].BasePlasma != 0 || gotToken[0].TotalPlasma != 0 || gotToken[1].Hash != crNext.Hash {
		t.Fatalf("after canonicalize: len=%d h1=(base=%d,total=%d) h2=%s",
			len(gotToken), gotToken[0].BasePlasma, gotToken[0].TotalPlasma, gotToken[1].Hash)
	}
	fsTok, relTok := apCanon.GetFrontierAccountStore(types.TokenContract)
	storedH1, err := fsTok.ByHeight(1)
	relTok()
	if err != nil || storedH1 == nil || storedH1.BasePlasma != 0 || storedH1.TotalPlasma != 0 {
		t.Fatalf("stored AccountStore ByHeight(1) still had non-zero plasma: (%+v, %v)", storedH1, err)
	}
	// Repeating crCanonical now returns ErrBlockAlreadyInPool idempotently.
	if err := apCanon.AddAccountBlockTransaction(&AccountBlockTransaction{Block: crCanonical}, true, 1000, 1000); !errors.Is(err, ErrBlockAlreadyInPool) {
		t.Fatalf("second canonical add err = %v, want ErrBlockAlreadyInPool", err)
	}
}

type funcAccountListener struct {
	onInsert func(types.Address, *nom.AccountBlock)
	onDelete func(types.Address, *nom.AccountBlock)
}

func (l *funcAccountListener) InsertAccountBlock(a types.Address, b *nom.AccountBlock) {
	if l.onInsert != nil {
		l.onInsert(a, b)
	}
}

func (l *funcAccountListener) DeleteAccountBlock(a types.Address, b *nom.AccountBlock) {
	if l.onDelete != nil {
		l.onDelete(a, b)
	}
}
