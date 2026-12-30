package chain

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func TestAccountPoolPriceGraceAdmissionAndForkPriority(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := testUserAddr(101)
	bob := testUserAddr(102)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	// Exact testnet scenario: parent pF=1194 (25,074 fused for 21,000 base),
	// frontier pF=1240 (requires 26,040 fused).
	blk1194 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 25_074, 0, 21_000, 25_074, 1)

	// 1. Strict RPC path (no grace) MUST reject 25,074 at frontier pF=1240.
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: blk1194}, true, 1240, 1000); !errors.Is(err, pow.ErrBlockPriceTooSmall) {
		t.Fatalf("strict add err = %v, want pow.ErrBlockPriceTooSmall", err)
	}
	if ap.UncommittedAccountCount() != 0 {
		t.Fatalf("rejected strict block polluted pool: accounts=%d", ap.UncommittedAccountCount())
	}

	// 2. Block underpriced against BOTH frontier (1240, 1000) AND parent grace (1194, 1000) MUST reject.
	blkUnderBoth := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 25_073, 0, 21_000, 25_073, 2)
	grace := PriceGrace{FusionPrice: 1194, WorkPrice: 1000}
	if err := ap.AddAccountBlockTransactionWithGrace(&AccountBlockTransaction{Block: blkUnderBoth}, true, 1240, 1000, grace); !errors.Is(err, pow.ErrBlockPriceTooSmall) {
		t.Fatalf("underpriced against both frontier and parent err = %v, want pow.ErrBlockPriceTooSmall", err)
	}

	// 3. Opposing price move: frontier=(1240, 1000), parent=(1194, 1100).
	// A mixed block with F=12_537 (50% of 1194-price) and W=10_500 (50% of 1000-price)
	// would pass component-wise min (1194, 1000), but passes NEITHER (1240, 1000) NOR (1194, 1100)!
	mixedInvalid := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 12_537, 10_500*pow.PoWDifficultyPerPlasma, 21_000, 23_037, 3)
	if pow.ValidPrice(mixedInvalid.FusedPlasma, mixedInvalid.Difficulty, 21_000, 1240, 1000, true) ||
		pow.ValidPrice(mixedInvalid.FusedPlasma, mixedInvalid.Difficulty, 21_000, 1194, 1100, true) {
		t.Fatal("test setup failed: mixed block must fail both frontier and parent")
	}
	if err := ap.AddAccountBlockTransactionWithGrace(&AccountBlockTransaction{Block: mixedInvalid}, true, 1240, 1000, PriceGrace{FusionPrice: 1194, WorkPrice: 1100}); !errors.Is(err, pow.ErrBlockPriceTooSmall) {
		t.Fatalf("mixed block invalid on both frontier & parent err = %v, want pow.ErrBlockPriceTooSmall", err)
	}

	// 4. Gossip path with parent grace (1194, 1000) MUST admit 25,074 at frontier (1240, 1000).
	if err := ap.AddAccountBlockTransactionWithGrace(&AccountBlockTransaction{Block: blk1194}, true, 1240, 1000, grace); err != nil {
		t.Fatalf("parent-grace add failed: %v", err)
	}
	if !ap.HasUncommittedBlock(alice, blk1194.Identifier()) {
		t.Fatal("HasUncommittedBlock = false after parent-grace admission")
	}

	// 5. Case-2 competing fork replacement MUST evaluate HigherPrice strictly
	// against primary frontier (pF, pW), NOT against grace prices!
	// Frontier=(2000, 1000), parent grace=(1000, 2000).
	// Existing block at h=1 (carol): pure PoW W=30_000 (priceValue at frontier = 30_000 * 2000 = 60M; at grace = 30_000 * 1000 = 30M).
	// Competing block at h=1 (carol): pure Fusion F=45_000 (priceValue at frontier = 45_000 * 1000 = 45M < 60M; at grace = 45_000 * 2000 = 90M > 30M).
	// At primary frontier (2000, 1000), PoW (60M) beats Fusion (45M), so Fusion MUST lose with ErrBlockPriceWorse!
	carol := testUserAddr(103)
	powBlk := makePricedSendBlock(carol, bob, 1, types.ZeroHash, ma, 0, 30_000*pow.PoWDifficultyPerPlasma, 21_000, 30_000, 10)
	fusedBlk := makePricedSendBlock(carol, bob, 1, types.ZeroHash, ma, 45_000, 0, 21_000, 45_000, 11)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: powBlk}, true, 2000, 1000); err != nil {
		t.Fatalf("add powBlk: %v", err)
	}
	err := ap.AddAccountBlockTransactionWithGrace(&AccountBlockTransaction{Block: fusedBlk}, true, 2000, 1000, PriceGrace{FusionPrice: 1000, WorkPrice: 2000})
	if !errors.Is(err, pow.ErrBlockPriceWorse) {
		t.Fatalf("Case-2 competing fork with opposing grace err = %v, want pow.ErrBlockPriceWorse", err)
	}

	// 6. AdmitAccountBlockTransactionWithGrace respects LUP-196 reorg fence.
	dave := testUserAddr(104)
	daveBlk := makePricedSendBlock(dave, bob, 1, types.ZeroHash, ma, 25_074, 0, 21_000, 25_074, 20)
	snap := ap.BeginReorgWindow()
	err = ap.AdmitAccountBlockTransactionWithGrace(context.Background(), AdmissionWaitPolicy{NoWait: true}, func(admit AdmitWithGraceFunc) error {
		return admit(&AccountBlockTransaction{Block: daveBlk}, true, 1240, 1000, grace)
	})
	if !errors.Is(err, ErrAccountPoolReorgInProgress) {
		t.Fatalf("grace admission under open reorg window err = %v, want ErrAccountPoolReorgInProgress", err)
	}
	ap.EndReorgWindow(snap)
	err = ap.AdmitAccountBlockTransactionWithGrace(context.Background(), AdmissionWaitPolicy{NoWait: true}, func(admit AdmitWithGraceFunc) error {
		return admit(&AccountBlockTransaction{Block: daveBlk}, true, 1240, 1000, grace)
	})
	if err != nil {
		t.Fatalf("grace admission after EndReorgWindow failed: %v", err)
	}
	if !ap.HasUncommittedBlock(dave, daveBlk.Identifier()) {
		t.Fatal("dave block missing after fenced grace admission")
	}
}

func TestAccountPoolUncommittedUserBlockTTLEvictionAndProgress(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	// Commit heights 1..5 in NomStore.
	commitEmpty := func(h uint64) {
		t.Helper()
		var mh types.Hash
		mh[0] = 0x55
		mh[31] = byte(h)
		if err := vs.Add(h, mh, storage.NewPatch()); err != nil {
			t.Fatalf("vs.Add(%d): %v", h, err)
		}
	}
	for h := uint64(1); h <= 5; h++ {
		commitEmpty(h)
	}

	const testTTL = 10
	ap := NewAccountPoolWithConfig(AccountPoolConfig{
		Stable:                  vs,
		UncommittedUserBlockTTL: testTTL,
	})

	var evictedMu []types.Address
	var evictedHashes []types.Hash
	ap.RegisterListener(&funcAccountListener{
		onDelete: func(addr types.Address, blk *nom.AccountBlock) {
			evictedMu = append(evictedMu, addr)
			evictedHashes = append(evictedHashes, blk.Hash)
		},
	})

	alice := testUserAddr(201)
	carol := testUserAddr(202)
	bob := testUserAddr(203)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	// Read misses must never pollute ap.managers.
	if ap.HasAnyUncommitted() {
		t.Fatal("HasAnyUncommitted = true on empty pool")
	}
	if ap.HasUncommittedBlock(alice, types.HashHeight{Hash: testHash(9), Height: 1}) {
		t.Fatal("HasUncommittedBlock = true on miss")
	}
	if got := ap.SnapshotUncommittedUserBlocks(alice, 4); len(got) != 0 {
		t.Fatalf("SnapshotUncommittedUserBlocks miss len = %d", len(got))
	}
	if ap.UncommittedAccountCount() != 0 {
		t.Fatalf("read misses polluted ap.managers: %d", ap.UncommittedAccountCount())
	}

	// Admit at height 5:
	//   - alice: stalled chain h=1, h=2
	//   - carol: chain h=1, h=2 (will confirm h=1 at height 10!)
	//   - PlasmaContract (embedded): h=1 (must NEVER TTL-evict!)
	a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	a2 := makePricedSendBlock(alice, bob, 2, a1.Hash, ma, 21_000, 0, 21_000, 21_000, 2)
	c1 := makePricedSendBlock(carol, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 3)
	c2 := makePricedSendBlock(carol, bob, 2, c1.Hash, ma, 21_000, 0, 21_000, 21_000, 4)
	emb1 := makeReceiveBlock(types.PlasmaContract, 1, types.ZeroHash, ma, testHash(0xaa))

	for _, b := range []*nom.AccountBlock{a1, a2, c1, c2, emb1} {
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b}, false, 1000, 1000); err != nil {
			t.Fatalf("add %s@%d: %v", b.Address, b.Height, err)
		}
	}

	if !ap.HasAnyUncommitted() {
		t.Fatal("HasAnyUncommitted = false after inserts")
	}
	userAddrs := ap.GetAllUncommittedUserAddresses()
	if len(userAddrs) != 2 {
		t.Fatalf("GetAllUncommittedUserAddresses len = %d, want 2 (embedded excluded)", len(userAddrs))
	}
	aMeta := ap.SnapshotUncommittedUserBlocks(alice, 8)
	if len(aMeta) != 2 || aMeta[0].AdmittedAtHeight != 5 || aMeta[1].AdmittedAtHeight != 5 {
		t.Fatalf("alice meta = %+v, want 2 entries admitted at height 5", aMeta)
	}

	// Capture full snapshot before confirming carol h=1 so we can also test Snapshot/Restore.
	fullSnap := ap.SnapshotUncommitted()

	// At height 10: carol confirms h=1 -> carol's headSinceHeight advances from 5 to 10!
	for h := uint64(6); h <= 10; h++ {
		commitEmpty(h)
	}
	batches := ap.reconcileMomentumCommittedAt([]*nom.AccountBlock{c1}, 10)
	ap.notifyDeletionBatches(batches)
	evictedMu = nil
	evictedHashes = nil

	// Through height 14 (5 + 10 - 1): nothing expires yet.
	if n := ap.PruneExpiredUncommitted(14); n != 0 {
		t.Fatalf("PruneExpiredUncommitted(14) = %d, want 0", n)
	}

	// At height 15 (5 + 10): alice (headSince=5) MUST be evicted (a2, a1),
	// while carol (headSince=10 -> expires at 20) and PlasmaContract (embedded) MUST remain!
	if n := ap.PruneExpiredUncommitted(15); n != 2 {
		t.Fatalf("PruneExpiredUncommitted(15) = %d, want 2 (alice h=1,2)", n)
	}
	if ap.HasUncommittedBlocks(alice) {
		t.Fatal("alice should have been TTL-evicted at height 15")
	}
	if !ap.HasUncommittedBlock(carol, c2.Identifier()) {
		t.Fatal("carol h=2 should survive at height 15 because head advanced at height 10")
	}
	if !ap.HasUncommittedBlock(types.PlasmaContract, emb1.Identifier()) {
		t.Fatal("embedded PlasmaContract block must never be TTL-evicted")
	}
	if len(evictedMu) != 2 || evictedMu[0] != alice || evictedMu[1] != alice {
		t.Fatalf("evicted listener addrs = %v, want [alice, alice]", evictedMu)
	}
	if !bytes.Equal(evictedHashes[0][:], a2.Hash[:]) || !bytes.Equal(evictedHashes[1][:], a1.Hash[:]) {
		t.Fatalf("evicted listener hashes = %v, want [a2, a1]", evictedHashes)
	}

	// At height 19: carol still survives.
	if n := ap.PruneExpiredUncommitted(19); n != 0 {
		t.Fatalf("PruneExpiredUncommitted(19) = %d, want 0", n)
	}
	// At height 20 (10 + 10): carol expires; embedded PlasmaContract still survives even at height 500!
	if n := ap.PruneExpiredUncommitted(20); n != 1 {
		t.Fatalf("PruneExpiredUncommitted(20) = %d, want 1 (carol h=2)", n)
	}
	if ap.HasUncommittedBlocks(carol) {
		t.Fatal("carol should have been TTL-evicted at height 20")
	}
	if n := ap.PruneExpiredUncommitted(500); n != 0 {
		t.Fatalf("PruneExpiredUncommitted(500) = %d, want 0 (only embedded remains)", n)
	}
	if !ap.HasUncommittedBlock(types.PlasmaContract, emb1.Identifier()) {
		t.Fatal("embedded block disappeared at height 500")
	}

	// Restore fullSnap (captured at height 5) -> both alice and carol must have
	// headSinceHeight=5 restored and earliestExpiryHeight=15 recomputed!
	ap.RestoreUncommitted(fullSnap)
	if !ap.HasUncommittedBlock(alice, a1.Identifier()) || !ap.HasUncommittedBlock(carol, c1.Identifier()) {
		t.Fatal("RestoreUncommitted did not restore alice and carol")
	}
	if n := ap.PruneExpiredUncommitted(14); n != 0 {
		t.Fatalf("after restore, PruneExpiredUncommitted(14) = %d, want 0", n)
	}
	if n := ap.PruneExpiredUncommitted(15); n != 4 {
		t.Fatalf("after restore, PruneExpiredUncommitted(15) = %d, want 4 (alice 2 + carol 2)", n)
	}
}

func TestMomentumPoolAutomaticUncommittedTTLEviction(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	const ttl = 4
	ap := NewAccountPoolWithConfig(AccountPoolConfig{
		Stable:                  vs,
		UncommittedUserBlockTTL: ttl,
	})
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    vs,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	commitMom := func(h uint64, prev types.Hash, changes *storage.Patch) *nom.Momentum {
		t.Helper()
		if changes == nil {
			changes = storage.NewPatch()
		}
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			PreviousHash:    prev,
			Height:          h,
			TimestampUnix:   1_700_000_000 + h*10,
		}
		m.Hash = m.ComputeHash()
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  changes,
		}); err != nil {
			t.Fatalf("AddMomentumTransaction(%d): %v", h, err)
		}
		return m
	}

	m1 := commitMom(1, types.ZeroHash, nil)
	m2 := commitMom(2, m1.Hash, nil)

	var deletedAddrs []types.Address
	ap.RegisterListener(&funcAccountListener{
		onDelete: func(addr types.Address, _ *nom.AccountBlock) {
			// Verify Unlock-Before-Callback Law: listener may safely acquire
			// AccountPool.RLock without deadlocking!
			_ = ap.UncommittedBlockCount()
			deletedAddrs = append(deletedAddrs, addr)
		},
	})

	alice := testUserAddr(211)
	bob := testUserAddr(212)
	carol := testUserAddr(213)
	a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m1.Identifier(), 21_000, 0, 21_000, 21_000, 1)
	a2 := makePricedSendBlock(alice, bob, 2, a1.Hash, m1.Identifier(), 21_000, 0, 21_000, 21_000, 2)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a1}, false, 1000, 1000); err != nil {
		t.Fatalf("add a1: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a2}, false, 1000, 1000); err != nil {
		t.Fatalf("add a2: %v", err)
	}

	// Phase 1 (pre-DynamicPlasmaSpork): automatic TTL eviction MUST be disabled
	// even well past height 2 + ttl (heights 3..8).
	prev := m2.Hash
	for h := uint64(3); h <= 8; h++ {
		m := commitMom(h, prev, nil)
		prev = m.Hash
		if !ap.HasUncommittedBlock(alice, a1.Identifier()) || !ap.HasUncommittedBlock(alice, a2.Identifier()) {
			t.Fatalf("pre-DP alice evicted prematurely at height %d", h)
		}
	}
	if len(deletedAddrs) != 0 {
		t.Fatalf("pre-DP deleted events = %v, want empty", deletedAddrs)
	}

	// Phase 2 (post-DynamicPlasmaSpork via AddMomentumTransaction):
	// Activate DynamicPlasmaSpork with EnforcementHeight=10 at height 9.
	p9 := storage.NewPatch()
	rawDP, err := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 10}.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI DP spork: %v", err)
	}
	kDP := NomSporkKey(types.DynamicPlasmaSpork)
	p9.Put(kDP[:], rawDP)
	m9 := commitMom(9, prev, p9)
	if !ap.HasUncommittedBlock(alice, a1.Identifier()) {
		t.Fatal("alice evicted at height 9 before DP EnforcementHeight=10")
	}

	// Height 10: DynamicPlasmaSpork is active, and alice's headSinceHeight=2 (10-2 >= 4) -> auto-evicted!
	m10 := commitMom(10, m9.Hash, nil)
	if ap.HasUncommittedBlocks(alice) {
		t.Fatal("MomentumPool commit at height 10 (DP active, headSince=2, TTL=4) did not evict stalled alice chain")
	}
	if len(deletedAddrs) != 2 || deletedAddrs[0] != alice || deletedAddrs[1] != alice {
		t.Fatalf("deleted listener events = %v, want [alice, alice]", deletedAddrs)
	}

	// Phase 3 (post-DynamicPlasmaSpork via CommitCoalescedBatch):
	// Admit carol at height 10 (headSince=10 -> expires at height 14).
	deletedAddrs = nil
	c1 := makePricedSendBlock(carol, bob, 1, types.ZeroHash, m10.Identifier(), 21_000, 0, 21_000, 21_000, 3)
	c2 := makePricedSendBlock(carol, bob, 2, c1.Hash, m10.Identifier(), 21_000, 0, 21_000, 21_000, 4)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: c1}, true, 1000, 1000); err != nil {
		t.Fatalf("add c1: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: c2}, true, 1000, 1000); err != nil {
		t.Fatalf("add c2: %v", err)
	}

	// Commit heights 11..14 via CommitCoalescedBatch.
	mp.AcquireInsert()
	bc, err := vs.NewBatchCommitter()
	if err != nil {
		mp.ReleaseInsert()
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	var items []CoalescedMomentumItem
	prev = m10.Hash
	for h := uint64(11); h <= 14; h++ {
		m := &nom.Momentum{
			Version:         2,
			ChainIdentifier: 1,
			PreviousHash:    prev,
			Height:          h,
			TimestampUnix:   1_700_000_000 + h*10,
			NextFusionPrice: 1000,
			NextWorkPrice:   1000,
		}
		m.Hash = m.ComputeHash()
		fp, fpErr := ensureMomentumFrontierPatch(m, storage.NewPatch())
		if fpErr != nil {
			bc.Abort()
			mp.ReleaseInsert()
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", h, fpErr)
		}
		if stErr := bc.Stage(h, m.Hash, fp); stErr != nil {
			bc.Abort()
			mp.ReleaseInsert()
			t.Fatalf("bc.Stage(%d): %v", h, stErr)
		}
		items = append(items, CoalescedMomentumItem{
			Detailed:  &nom.DetailedMomentum{Momentum: m},
			FullPatch: fp,
		})
		prev = m.Hash
	}
	evBatch, err := mp.CommitCoalescedBatch(bc, items)
	if err != nil {
		mp.ReleaseInsert()
		t.Fatalf("CommitCoalescedBatch(11..14): %v", err)
	}
	// Unlock-Before-Callback Law: zero AccountPool delete callbacks while L1 is held!
	if len(deletedAddrs) != 0 {
		mp.ReleaseInsert()
		t.Fatalf("TTL delete callbacks fired while L1 held: %v", deletedAddrs)
	}
	mp.ReleaseInsert()

	if ap.HasUncommittedBlocks(carol) {
		t.Fatal("CommitCoalescedBatch(11..14) did not evict stalled carol chain at height 14")
	}
	evBatch.Notify()
	if len(deletedAddrs) != 2 || deletedAddrs[0] != carol || deletedAddrs[1] != carol {
		t.Fatalf("deferred coalesced TTL delete callbacks = %v, want [carol, carol]", deletedAddrs)
	}
}

func TestAccountPoolCase2UnderpricedHeadReplacementDoesNotExtendTTL(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	commitEmpty := func(h uint64) {
		t.Helper()
		var mh types.Hash
		mh[0] = 0x66
		mh[31] = byte(h)
		if err := vs.Add(h, mh, storage.NewPatch()); err != nil {
			t.Fatalf("vs.Add(%d): %v", h, err)
		}
	}
	for h := uint64(1); h <= 5; h++ {
		commitEmpty(h)
	}

	const testTTL = 10
	ap := NewAccountPoolWithConfig(AccountPoolConfig{
		Stable:                  vs,
		UncommittedUserBlockTTL: testTTL,
	})

	alice := testUserAddr(221)
	carol := testUserAddr(222)
	bob := testUserAddr(223)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	// Find two blocks with identical underpriced FusedPlasma=21,000 where bSmall.Hash < bOrig.Hash.
	bOrig := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	var bSmall *nom.AccountBlock
	for amt := uint64(2); amt < 500; amt++ {
		cand := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, amt)
		if bytes.Compare(cand.Hash[:], bOrig.Hash[:]) < 0 {
			bSmall = cand
			break
		}
		if bytes.Compare(bOrig.Hash[:], cand.Hash[:]) < 0 {
			bSmall = bOrig
			bOrig = cand
			break
		}
	}
	if bSmall == nil {
		t.Fatal("failed to construct smaller-hash tie-break block")
	}

	// Admit bOrig for alice and cOrig for carol at height 5 (valid at pF=1000).
	cOrig := makePricedSendBlock(carol, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: bOrig}, true, 1000, 1000); err != nil {
		t.Fatalf("add bOrig: %v", err)
	}
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: cOrig}, true, 1000, 1000); err != nil {
		t.Fatalf("add cOrig: %v", err)
	}

	// Advance frontier to height 10 with pF=1200 (both 21,000-fused blocks are now underpriced).
	for h := uint64(6); h <= 10; h++ {
		commitEmpty(h)
	}

	// Case-2 replacement on alice with an underpriced smaller-hash block (F=21,000 < 25,200 at pF=1200):
	// replacement succeeds via smaller-hash tie-break, but MUST NOT reset headSinceHeight (stays 5)!
	if err := ap.AddAccountBlockTransactionWithGrace(
		&AccountBlockTransaction{Block: bSmall},
		true, 1200, 1000, PriceGrace{FusionPrice: 1000, WorkPrice: 1000},
	); err != nil {
		t.Fatalf("Case-2 smaller-hash underpriced replacement failed: %v", err)
	}
	if !ap.HasUncommittedBlock(alice, bSmall.Identifier()) {
		t.Fatal("alice head was not replaced by bSmall")
	}

	// Case-2 replacement on carol with a FRONTIER-PRICE-VALID higher-priced block (F=25,200 at pF=1200):
	// replacement MUST advance carol's headSinceHeight from 5 to 10!
	cValid := makePricedSendBlock(carol, bob, 1, types.ZeroHash, ma, 25_200, 0, 21_000, 25_200, 2)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: cValid}, true, 1200, 1000); err != nil {
		t.Fatalf("Case-2 frontier-valid replacement failed: %v", err)
	}

	// At height 15 (5 + TTL=10): alice MUST expire despite the underpriced replacement at height 10,
	// whereas carol MUST survive until height 20 (10 + TTL=10)!
	if n := ap.PruneExpiredUncommitted(15); n != 1 {
		t.Fatalf("PruneExpiredUncommitted(15) = %d, want 1 (alice only)", n)
	}
	if ap.HasUncommittedBlocks(alice) {
		t.Fatal("underpriced Case-2 smaller-hash replacement wrongly extended alice's TTL")
	}
	if !ap.HasUncommittedBlock(carol, cValid.Identifier()) {
		t.Fatal("frontier-valid Case-2 replacement failed to advance carol's TTL")
	}
	if n := ap.PruneExpiredUncommitted(19); n != 0 {
		t.Fatalf("PruneExpiredUncommitted(19) = %d, want 0", n)
	}
	if n := ap.PruneExpiredUncommitted(20); n != 1 {
		t.Fatalf("PruneExpiredUncommitted(20) = %d, want 1 (carol)", n)
	}
}

func TestAccountPoolReorgWindowTTLAndUserBlockCountInvariants(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	for h := uint64(1); h <= 5; h++ {
		var mh types.Hash
		mh[0] = 0x77
		mh[31] = byte(h)
		if err := vs.Add(h, mh, storage.NewPatch()); err != nil {
			t.Fatalf("vs.Add(%d): %v", h, err)
		}
	}

	ap := NewAccountPoolWithConfig(AccountPoolConfig{
		Stable:                  vs,
		UncommittedUserBlockTTL: 10,
	})
	alice := testUserAddr(231)
	bob := testUserAddr(232)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	// Embedded-only pool: HasAnyUncommitted() == true, HasAnyUncommittedUserBlocks() == false.
	emb := makeReceiveBlock(types.PillarContract, 1, types.ZeroHash, ma, testHash(0xbb))
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: emb}, false, 1000, 1000); err != nil {
		t.Fatalf("add emb: %v", err)
	}
	if !ap.HasAnyUncommitted() {
		t.Fatal("HasAnyUncommitted = false with embedded block")
	}
	if ap.HasAnyUncommittedUserBlocks() {
		t.Fatal("HasAnyUncommittedUserBlocks = true when only embedded blocks exist")
	}

	// Add user block a1 at height 5 -> headSince=5, expires at 15.
	a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a1}, false, 1000, 1000); err != nil {
		t.Fatalf("add a1: %v", err)
	}
	if !ap.HasAnyUncommittedUserBlocks() {
		t.Fatal("HasAnyUncommittedUserBlocks = false after user block insert")
	}

	// Failed reorg: BeginReorgWindow snapshots state, side-chain prunes alice, then EndReorgWindow(snap) restores!
	snap := ap.BeginReorgWindow()
	if n := ap.PruneExpiredUncommitted(15); n != 1 {
		t.Fatalf("during reorg PruneExpiredUncommitted(15) = %d, want 1", n)
	}
	if ap.HasAnyUncommittedUserBlocks() {
		t.Fatal("HasAnyUncommittedUserBlocks = true after pruning only user block during reorg")
	}
	ap.EndReorgWindow(snap)
	if !ap.HasAnyUncommittedUserBlocks() || !ap.HasUncommittedBlock(alice, a1.Identifier()) {
		t.Fatal("failed reorg EndReorgWindow(snap) did not restore user block and userBlocksAtomic")
	}
	if ap.earliestExpiryHeight.Load() != 15 {
		t.Fatalf("earliestExpiryHeight after failed reorg restore = %d, want 15", ap.earliestExpiryHeight.Load())
	}

	// Winning reorg: BeginReorgWindow -> prune alice -> EndReorgWindow(nil) keeps post-reorg state!
	_ = ap.BeginReorgWindow()
	if n := ap.PruneExpiredUncommitted(15); n != 1 {
		t.Fatalf("winning reorg PruneExpiredUncommitted(15) = %d, want 1", n)
	}
	ap.EndReorgWindow(nil)
	if ap.HasAnyUncommittedUserBlocks() || ap.HasUncommittedBlocks(alice) {
		t.Fatal("winning reorg EndReorgWindow(nil) did not preserve pruned state")
	}
	if ap.earliestExpiryHeight.Load() != 0 {
		t.Fatalf("earliestExpiryHeight after winning reorg = %d, want 0", ap.earliestExpiryHeight.Load())
	}
	if !ap.HasAnyUncommitted() {
		t.Fatal("embedded block lost across winning reorg")
	}
}

func TestAccountPoolEarliestExpiryAndCountsRandomizedProperty(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	curHeight := uint64(1)
	commitNext := func() {
		t.Helper()
		var mh types.Hash
		mh[0] = 0x88
		mh[24] = byte(curHeight >> 24)
		mh[25] = byte(curHeight >> 16)
		mh[26] = byte(curHeight >> 8)
		mh[27] = byte(curHeight)
		if err := vs.Add(curHeight, mh, storage.NewPatch()); err != nil {
			t.Fatalf("vs.Add(%d): %v", curHeight, err)
		}
		curHeight++
	}
	for i := 0; i < 5; i++ {
		commitNext()
	}

	const testTTL = 12
	ap := NewAccountPoolWithConfig(AccountPoolConfig{
		Stable:                  vs,
		UncommittedUserBlockTTL: testTTL,
	})

	users := make([]types.Address, 12)
	for i := range users {
		users[i] = testUserAddr(byte(120 + i))
	}
	embAddrs := []types.Address{types.PlasmaContract, types.PillarContract}
	recipient := testUserAddr(240)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	rng := rand.New(rand.NewPCG(0x5a656e6f6e, 0x20261205))
	var savedSnap *AccountPoolSnapshot
	var seq uint64 = 1

	assertInvariants := func(step int) {
		t.Helper()
		ap.mu.RLock()
		var exactTotal, exactUsers int
		var exactMinExp uint64
		for addr, mgr := range ap.managers {
			n := len(mgr.entries)
			exactTotal += n
			if !types.IsEmbeddedAddress(addr) {
				exactUsers += n
				if n > 0 {
					exp := mgr.headSinceHeight + uint64(ap.uncommittedUserTTL)
					if exactMinExp == 0 || exp < exactMinExp {
						exactMinExp = exp
					}
				}
			}
		}
		gotTotal := ap.totalBlocks
		gotUsers := ap.userBlocks
		gotTotalAtomic := int(ap.totalBlocksAtomic.Load())
		gotUsersAtomic := int(ap.userBlocksAtomic.Load())
		gotEarliest := ap.earliestExpiryHeight.Load()
		ap.mu.RUnlock()

		if gotTotal != exactTotal || gotTotalAtomic != exactTotal {
			t.Fatalf("step %d: totalBlocks=%d atomic=%d, want %d", step, gotTotal, gotTotalAtomic, exactTotal)
		}
		if gotUsers != exactUsers || gotUsersAtomic != exactUsers {
			t.Fatalf("step %d: userBlocks=%d atomic=%d, want %d", step, gotUsers, gotUsersAtomic, exactUsers)
		}
		if ap.HasAnyUncommittedUserBlocks() != (exactUsers > 0) {
			t.Fatalf("step %d: HasAnyUncommittedUserBlocks()=%v, want %v", step, ap.HasAnyUncommittedUserBlocks(), exactUsers > 0)
		}
		if exactMinExp == 0 {
			// When no user accounts exist, earliestExpiryHeight is either 0 or stale
			// from prior deletions until next prune, NEVER blocking real expirations.
		} else if gotEarliest == 0 || gotEarliest > exactMinExp {
			t.Fatalf("step %d: earliestExpiryHeight=%d > exactMinExp=%d (would miss TTL expiry!)", step, gotEarliest, exactMinExp)
		}
	}

	for step := 0; step < 600; step++ {
		op := rng.IntN(100)
		switch {
		case op < 10:
			// Advance chain height.
			commitNext()
		case op < 45:
			// Append next block for a random user or embedded account.
			var addr types.Address
			isEmb := rng.IntN(6) == 0
			if isEmb {
				addr = embAddrs[rng.IntN(len(embAddrs))]
			} else {
				addr = users[rng.IntN(len(users))]
			}
			existing := ap.GetUncommittedAccountBlocksByAddress(addr)
			var prevHash types.Hash
			nextH := uint64(1)
			if len(existing) > 0 {
				last := existing[len(existing)-1]
				prevHash = last.Hash
				nextH = last.Height + 1
			}
			seq++
			var blk *nom.AccountBlock
			if isEmb {
				blk = makeReceiveBlock(addr, nextH, prevHash, ma, testHash(byte(seq)))
			} else {
				fused := uint64(21_000 + rng.IntN(4)*5_000)
				blk = makePricedSendBlock(addr, recipient, nextH, prevHash, ma, fused, 0, 21_000, fused, seq)
			}
			_ = ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: blk}, true, 1000, 1000)
		case op < 60:
			// Attempt a Case-2 replacement at slot 0 (either higher frontier-valid price or underpriced).
			addr := users[rng.IntN(len(users))]
			existing := ap.GetUncommittedAccountBlocksByAddress(addr)
			if len(existing) > 0 {
				seq++
				head := existing[0]
				fused := head.FusedPlasma
				pF := uint64(1200)
				if rng.IntN(2) == 0 {
					fused += 10_000
				}
				repl := makePricedSendBlock(addr, recipient, head.Height, head.PreviousHash, ma, fused, 0, 21_000, fused, seq)
				_ = ap.AddAccountBlockTransactionWithGrace(
					&AccountBlockTransaction{Block: repl},
					true, pF, 1000, PriceGrace{FusionPrice: 1000, WorkPrice: 1000},
				)
			}
		case op < 72:
			// Confirm head of a random account (partial confirmation advancing headSinceHeight).
			addr := users[rng.IntN(len(users))]
			existing := ap.GetUncommittedAccountBlocksByAddress(addr)
			if len(existing) > 0 {
				frontH := curHeight - 1
				_ = ap.reconcileMomentumCommittedAt([]*nom.AccountBlock{existing[0]}, frontH)
			}
		case op < 84:
			// PruneExpiredUncommitted at current height and verify exact set evicted
			// (both block count AND per-account due vs retained membership)!
			frontH := curHeight - 1
			var wantExpired int
			dueAddrs := make(map[types.Address]bool)
			keepAddrs := make(map[types.Address]int)
			ap.mu.RLock()
			for addr, mgr := range ap.managers {
				if len(mgr.entries) == 0 {
					continue
				}
				if !types.IsEmbeddedAddress(addr) &&
					frontH > mgr.headSinceHeight && frontH-mgr.headSinceHeight >= uint64(ap.uncommittedUserTTL) {
					wantExpired += len(mgr.entries)
					dueAddrs[addr] = true
				} else {
					keepAddrs[addr] = len(mgr.entries)
				}
			}
			ap.mu.RUnlock()
			gotExpired := ap.PruneExpiredUncommitted(frontH)
			if gotExpired != wantExpired {
				t.Fatalf("step %d: PruneExpiredUncommitted(%d) = %d, want %d", step, frontH, gotExpired, wantExpired)
			}
			for addr := range dueAddrs {
				if ap.HasUncommittedBlocks(addr) {
					t.Fatalf("step %d: due account %s was NOT evicted at height %d", step, addr, frontH)
				}
			}
			for addr, wantCount := range keepAddrs {
				if got := len(ap.GetUncommittedAccountBlocksByAddress(addr)); got != wantCount {
					t.Fatalf("step %d: non-due account %s retained %d blocks, want %d", step, addr, got, wantCount)
				}
			}
		case op < 92:
			// Snapshot or restore.
			if savedSnap == nil || rng.IntN(2) == 0 {
				savedSnap = ap.SnapshotUncommitted()
			} else {
				ap.RestoreUncommitted(savedSnap)
			}
		default:
			// Fully confirm a random user account (emptying its manager) or ForceAdd its head.
			addr := users[rng.IntN(len(users))]
			existing := ap.GetUncommittedAccountBlocksByAddress(addr)
			if len(existing) > 0 {
				if rng.IntN(2) == 0 {
					_ = ap.reconcileMomentumCommittedAt(existing, curHeight-1)
				} else {
					head := existing[0].Copy()
					head.Signature = []byte{byte(seq), 0xaa}
					_ = ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: head})
				}
			}
		}
		assertInvariants(step)
	}
}

func TestAccountPoolZeroAllocFastPaths(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := testUserAddr(241)
	missAddr := testUserAddr(242)
	bob := testUserAddr(243)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a1}, false, 1000, 1000); err != nil {
		t.Fatalf("add a1: %v", err)
	}
	idHit := a1.Identifier()
	idMiss := types.HashHeight{Hash: testHash(99), Height: 1}

	cases := []struct {
		name string
		fn   func()
	}{
		{"PeekUncommittedUserHead/hit", func() {
			p, ok := ap.PeekUncommittedUserHead(alice)
			if !ok || p.Hash != a1.Hash {
				panic("unexpected peek miss")
			}
		}},
		{"PeekUncommittedUserHead/miss", func() {
			if _, ok := ap.PeekUncommittedUserHead(missAddr); ok {
				panic("unexpected peek hit")
			}
		}},
		{"HasUncommittedBlock/hit", func() {
			if !ap.HasUncommittedBlock(alice, idHit) {
				panic("unexpected miss")
			}
		}},
		{"HasUncommittedBlock/miss", func() {
			if ap.HasUncommittedBlock(missAddr, idMiss) {
				panic("unexpected hit")
			}
		}},
		{"HasUncommittedBlocks/miss", func() {
			if ap.HasUncommittedBlocks(missAddr) {
				panic("unexpected hit")
			}
		}},
		{"HasAnyUncommittedUserBlocks", func() {
			if !ap.HasAnyUncommittedUserBlocks() {
				panic("unexpected false")
			}
		}},
	}

	for _, tc := range cases {
		allocs := testing.AllocsPerRun(200, tc.fn)
		if allocs != 0 {
			t.Fatalf("%s allocated %.1f allocs/op, want 0", tc.name, allocs)
		}
	}
}

func TestAccountPoolHasUncommittedBlockDirectOffsetAndGappedFallback(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := testUserAddr(244)
	bob := testUserAddr(245)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	// 1. 500-block contiguous user chain (MaxUncommittedBlocksPerAccount):
	//    direct height-offset lookup must hit head, mid, and tail with 0 allocs.
	blocks := make([]*nom.AccountBlock, MaxUncommittedBlocksPerAccount)
	prevHash := types.ZeroHash
	for i := 0; i < MaxUncommittedBlocksPerAccount; i++ {
		blk := makePricedSendBlock(alice, bob, uint64(i+1), prevHash, ma, 21_000, 0, 21_000, 21_000, uint64(i+1))
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: blk}, false, 1000, 1000); err != nil {
			t.Fatalf("add h=%d: %v", i+1, err)
		}
		blocks[i] = blk
		prevHash = blk.Hash
	}
	for _, idx := range []int{0, 249, MaxUncommittedBlocksPerAccount - 1} {
		if !ap.HasUncommittedBlock(alice, blocks[idx].Identifier()) {
			t.Fatalf("HasUncommittedBlock missed contiguous entry h=%d", idx+1)
		}
	}
	tail := blocks[MaxUncommittedBlocksPerAccount-1]
	wrongHashAtTail := types.HashHeight{Hash: testHash(0xfe), Height: tail.Height}
	if ap.HasUncommittedBlock(alice, wrongHashAtTail) {
		t.Fatal("HasUncommittedBlock matched wrong hash at tail height")
	}
	if ap.HasUncommittedBlock(alice, types.HashHeight{Hash: tail.Hash, Height: tail.Height + 1}) {
		t.Fatal("HasUncommittedBlock matched out-of-range height")
	}
	if allocs := testing.AllocsPerRun(200, func() {
		if !ap.HasUncommittedBlock(alice, tail.Identifier()) {
			panic("tail miss")
		}
	}); allocs != 0 {
		t.Fatalf("HasUncommittedBlock tail hit allocated %.1f allocs/op, want 0", allocs)
	}

	// 2. Gapped embedded chain (DescendantBlocks precede their parent block in height):
	//    entries stored at parent heights 3 (descendants 1, 2), 5 (descendant 4), and 6 (no descendants).
	makeEmbeddedWithDescendants := func(startH uint64, prev types.Hash, numDesc int, tag byte) *nom.AccountBlock {
		var descs []*nom.AccountBlock
		curPrev := prev
		curH := startH
		for d := 0; d < numDesc; d++ {
			desc := makeSendBlock(types.PlasmaContract, bob, curH, curPrev, ma, types.ZnnTokenStandard, uint64(d+1))
			desc.BlockType = nom.BlockTypeContractSend
			desc.Hash = desc.ComputeHash()
			descs = append(descs, desc)
			curPrev = desc.Hash
			curH++
		}
		parent := makeReceiveBlock(types.PlasmaContract, curH, curPrev, ma, testHash(tag))
		parent.DescendantBlocks = descs
		parent.Hash = parent.ComputeHash()
		return parent
	}
	e3 := makeEmbeddedWithDescendants(1, types.ZeroHash, 2, 0xc3) // parent height 3 (desc 1, 2)
	e5 := makeEmbeddedWithDescendants(4, e3.Hash, 1, 0xc5)        // parent height 5 (desc 4)
	e6 := makeEmbeddedWithDescendants(6, e5.Hash, 0, 0xc6)        // parent height 6
	for _, eb := range []*nom.AccountBlock{e3, e5, e6} {
		if err := ap.ForceAddAccountBlockTransaction(&AccountBlockTransaction{Block: eb}); err != nil {
			t.Fatalf("ForceAdd embedded h=%d: %v", eb.Height, err)
		}
	}
	for _, eb := range []*nom.AccountBlock{e3, e5, e6} {
		if !ap.HasUncommittedBlock(types.PlasmaContract, eb.Identifier()) {
			t.Fatalf("gapped fallback missed embedded parent h=%d", eb.Height)
		}
	}
	for _, gapH := range []uint64{1, 2, 4, 7} {
		if ap.HasUncommittedBlock(types.PlasmaContract, types.HashHeight{Hash: e5.Hash, Height: gapH}) {
			t.Fatalf("gapped fallback falsely matched absent height %d", gapH)
		}
	}
}

func TestMomentumPoolCoalescedBatchPreservesActualConfirmationHeight(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	const ttl = 4
	ap := NewAccountPoolWithConfig(AccountPoolConfig{
		Stable:                  vs,
		UncommittedUserBlockTTL: ttl,
	})
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    vs,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	// Commit genesis M1 with DynamicPlasmaSpork active from height 0, plus M2.
	p1 := storage.NewPatch()
	rawDP, err := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 0}.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI DP: %v", err)
	}
	kDP := NomSporkKey(types.DynamicPlasmaSpork)
	p1.Put(kDP[:], rawDP)
	m1 := &nom.Momentum{Version: 1, ChainIdentifier: 1, Height: 1, TimestampUnix: 1_700_000_010}
	m1.Hash = m1.ComputeHash()
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m1},
		Changes:  p1,
	}); err != nil {
		t.Fatalf("M1: %v", err)
	}
	m2 := &nom.Momentum{Version: 2, ChainIdentifier: 1, PreviousHash: m1.Hash, Height: 2, TimestampUnix: 1_700_000_020, NextFusionPrice: 1000, NextWorkPrice: 1000}
	m2.Hash = m2.ComputeHash()
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("M2: %v", err)
	}

	alice := testUserAddr(246)
	carol := testUserAddr(247)
	bob := testUserAddr(248)
	a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m2.Identifier(), 21_000, 0, 21_000, 21_000, 1)
	a2 := makePricedSendBlock(alice, bob, 2, a1.Hash, m2.Identifier(), 21_000, 0, 21_000, 21_000, 2)
	c1 := makePricedSendBlock(carol, bob, 1, types.ZeroHash, m2.Identifier(), 21_000, 0, 21_000, 21_000, 3)
	c2 := makePricedSendBlock(carol, bob, 2, c1.Hash, m2.Identifier(), 21_000, 0, 21_000, 21_000, 4)
	for _, b := range []*nom.AccountBlock{a1, a2, c1, c2} {
		if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: b}, true, 1000, 1000); err != nil {
			t.Fatalf("admit %s@%d: %v", b.Address, b.Height, err)
		}
	}

	// Single coalesced batch spanning heights 3..7:
	//   - a1 confirms at height 3 -> alice's remaining suffix a2 has headSinceHeight = 3.
	//     At batch tail height 7: 7 - 3 = 4 >= ttl(4), so a2 MUST expire immediately!
	//   - c1 confirms at height 5 -> carol's remaining suffix c2 has headSinceHeight = 5.
	//     At batch tail height 7: 7 - 5 = 2 < ttl(4), so c2 survives until height 9 (5 + 4),
	//     NOT height 11 (7 + 4)!
	mp.AcquireInsert()
	bc, err := vs.NewBatchCommitter()
	if err != nil {
		mp.ReleaseInsert()
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	var items []CoalescedMomentumItem
	prev := m2.Hash
	for h := uint64(3); h <= 7; h++ {
		var blks []*nom.AccountBlock
		if h == 3 {
			blks = []*nom.AccountBlock{a1}
		} else if h == 5 {
			blks = []*nom.AccountBlock{c1}
		}
		m := &nom.Momentum{
			Version:         2,
			ChainIdentifier: 1,
			PreviousHash:    prev,
			Height:          h,
			TimestampUnix:   1_700_000_000 + h*10,
			NextFusionPrice: 1000,
			NextWorkPrice:   1000,
		}
		m.Hash = m.ComputeHash()
		fp, fpErr := ensureMomentumFrontierPatch(m, storage.NewPatch())
		if fpErr != nil {
			bc.Abort()
			mp.ReleaseInsert()
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", h, fpErr)
		}
		if stErr := bc.Stage(h, m.Hash, fp); stErr != nil {
			bc.Abort()
			mp.ReleaseInsert()
			t.Fatalf("bc.Stage(%d): %v", h, stErr)
		}
		items = append(items, CoalescedMomentumItem{
			Detailed:  &nom.DetailedMomentum{Momentum: m, AccountBlocks: blks},
			FullPatch: fp,
		})
		prev = m.Hash
	}
	evBatch, err := mp.CommitCoalescedBatch(bc, items)
	mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("CommitCoalescedBatch(3..7): %v", err)
	}
	evBatch.Notify()

	if ap.HasUncommittedBlocks(alice) {
		t.Fatal("alice suffix a2 (confirmed head a1 at height 3, ttl=4) was NOT evicted at batch tail height 7")
	}
	if !ap.HasUncommittedBlock(carol, c2.Identifier()) {
		t.Fatal("carol suffix c2 (confirmed head c1 at height 5, ttl=4) was evicted prematurely at height 7")
	}

	// Height 8 (8 - 5 = 3 < 4): carol still survives.
	m8 := &nom.Momentum{Version: 2, ChainIdentifier: 1, PreviousHash: prev, Height: 8, TimestampUnix: 1_700_000_080, NextFusionPrice: 1000, NextWorkPrice: 1000}
	m8.Hash = m8.ComputeHash()
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m8},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("M8: %v", err)
	}
	if !ap.HasUncommittedBlock(carol, c2.Identifier()) {
		t.Fatal("carol suffix c2 evicted prematurely at height 8")
	}

	// Height 9 (9 - 5 = 4 >= 4): carol MUST expire now (NOT at 7 + 4 = 11)!
	m9 := &nom.Momentum{Version: 2, ChainIdentifier: 1, PreviousHash: m8.Hash, Height: 9, TimestampUnix: 1_700_000_090, NextFusionPrice: 1000, NextWorkPrice: 1000}
	m9.Hash = m9.ComputeHash()
	if err := mp.AddMomentumTransaction(&MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m9},
		Changes:  storage.NewPatch(),
	}); err != nil {
		t.Fatalf("M9: %v", err)
	}
	if ap.HasUncommittedBlocks(carol) {
		t.Fatal("carol suffix c2 (confirmed head c1 at height 5, ttl=4) was NOT evicted at height 9; batch tail wrongly extended TTL")
	}
}

func TestAccountPoolRebroadcastAttemptsLifecycleAndSnapshot(t *testing.T) {
	ap := NewAccountPool(nil)
	alice := testUserAddr(249)
	bob := testUserAddr(250)
	ma := types.HashHeight{Hash: testHash(1), Height: 1}

	a1 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 21_000, 0, 21_000, 21_000, 1)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a1}, true, 1000, 1000); err != nil {
		t.Fatalf("add a1: %v", err)
	}
	ap.RecordUncommittedHeadRebroadcasts([]UncommittedHeadRef{{Address: alice, Hash: a1.Hash}}, 10, 3)
	ap.RecordUncommittedHeadRebroadcasts([]UncommittedHeadRef{{Address: alice, Hash: a1.Hash}}, 15, 3)
	ap.RecordUncommittedHeadRebroadcasts([]UncommittedHeadRef{{Address: alice, Hash: a1.Hash}}, 20, 3)
	ap.RecordUncommittedHeadRebroadcasts([]UncommittedHeadRef{{Address: alice, Hash: a1.Hash}}, 25, 3) // capped at 3

	peek, ok := ap.PeekUncommittedUserHead(alice)
	if !ok || peek.RebroadcastAttempts != 3 || peek.RebroadcastLastSent != 25 {
		t.Fatalf("peek after 4 records (cap=3) = (%+v, %v), want attempts=3 lastSent=25", peek, ok)
	}

	// Snapshot/Restore preserves per-entry rebroadcast state across failed reorgs.
	snap := ap.SnapshotUncommitted()
	a1Better := makePricedSendBlock(alice, bob, 1, types.ZeroHash, ma, 42_000, 0, 21_000, 42_000, 2)
	if err := ap.AddAccountBlockTransaction(&AccountBlockTransaction{Block: a1Better}, true, 1000, 1000); err != nil {
		t.Fatalf("Case-2 replacement: %v", err)
	}
	// Case-2 replacement resets attempts for the new head!
	peekRepl, ok := ap.PeekUncommittedUserHead(alice)
	if !ok || peekRepl.Hash != a1Better.Hash || peekRepl.RebroadcastAttempts != 0 || peekRepl.RebroadcastLastSent != 0 {
		t.Fatalf("peek after Case-2 replacement = (%+v, %v), want fresh attempts=0", peekRepl, ok)
	}

	// Restoring snapshot brings back original a1 with its preserved attempts=3, lastSent=25.
	ap.RestoreUncommitted(snap)
	peekRestored, ok := ap.PeekUncommittedUserHead(alice)
	if !ok || peekRestored.Hash != a1.Hash || peekRestored.RebroadcastAttempts != 3 || peekRestored.RebroadcastLastSent != 25 {
		t.Fatalf("peek after restore = (%+v, %v), want a1 attempts=3 lastSent=25", peekRestored, ok)
	}
}

func TestAccountPoolAdmissionFrontierBindsGraceAndCase2TTLReset(t *testing.T) {
	eng := storage.NewMemEngine()
	defer eng.Close()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer vs.Close()

	const ttl = 4
	ap := NewAccountPoolWithConfig(AccountPoolConfig{
		Stable:                  vs,
		UncommittedUserBlockTTL: ttl,
	})
	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore:    vs,
		AccountPool: ap,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	commitV2 := func(h uint64, prev types.Hash, pF uint64, extra *storage.Patch) *nom.Momentum {
		t.Helper()
		if extra == nil {
			extra = storage.NewPatch()
		}
		m := &nom.Momentum{
			Version:         2,
			ChainIdentifier: 1,
			PreviousHash:    prev,
			Height:          h,
			TimestampUnix:   1_700_000_000 + h*10,
			NextFusionPrice: pF,
			NextWorkPrice:   1000,
		}
		if h == 1 {
			m.Version = 1
			m.NextFusionPrice = 0
			m.NextWorkPrice = 0
		}
		m.Hash = m.ComputeHash()
		if err := mp.AddMomentumTransaction(&MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  extra,
		}); err != nil {
			t.Fatalf("commit M%d: %v", h, err)
		}
		return m
	}

	p1 := storage.NewPatch()
	rawDP, _ := SporkRecord{ID: types.DynamicPlasmaSpork, Name: "dp", Activated: true, EnforcementHeight: 0}.EncodeABI()
	kDP := NomSporkKey(types.DynamicPlasmaSpork)
	p1.Put(kDP[:], rawDP)
	m1 := commitV2(1, types.ZeroHash, 0, p1)
	m2 := commitV2(2, m1.Hash, 1000, nil)
	m3 := commitV2(3, m2.Hash, 1100, nil)
	m4 := commitV2(4, m3.Hash, 1210, nil)

	alice := testUserAddr(251)
	carol := testUserAddr(252)
	bob := testUserAddr(253)

	// 1. Stale 2-step parent grace MUST NOT pass Case 1:
	//    Live frontier is M4 (pF=1210, immediate parent M3 pF=1100).
	//    Caller passes stale M3 prices (1100) + stale M2 grace (1000) as if M4
	//    committed concurrently after validation. A block priced only at 1000
	//    (F=21,000) fails both live M4 (1210) and live immediate parent M3 (1100),
	//    so AccountPool MUST reject it with pow.ErrBlockPriceTooSmall!
	staleOnlyAtM2 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m4.Identifier(), 21_000, 0, 21_000, 21_000, 1)
	err = ap.AddAccountBlockTransactionWithGrace(
		&AccountBlockTransaction{Block: staleOnlyAtM2},
		true, 1100, 1000, PriceGrace{FusionPrice: 1000, WorkPrice: 1000},
	)
	if !errors.Is(err, pow.ErrBlockPriceTooSmall) {
		t.Fatalf("stale 2-step grace err = %v, want pow.ErrBlockPriceTooSmall", err)
	}

	// A block priced at M3 (1100 -> F=23,100) STILL qualifies under M4's live immediate parent M3!
	validAtM3 := makePricedSendBlock(alice, bob, 1, types.ZeroHash, m4.Identifier(), 23_100, 0, 21_000, 23_100, 2)
	if err := ap.AddAccountBlockTransactionWithGrace(
		&AccountBlockTransaction{Block: validAtM3},
		true, 1100, 1000, PriceGrace{FusionPrice: 1000, WorkPrice: 1000},
	); err != nil {
		t.Fatalf("live 1-step parent (M3=1100) grace rejected: %v", err)
	}

	// 2. Stale Case-2 TTL reset MUST use live admission frontier M4 (pF=1210):
	//    Seed carol at height 4 with F=21,000 (headSinceHeight=4), then commit M5
	//    (pF=1210) and M6 (pF=1210) so height is 6. Now pass a Case-2 replacement
	//    with F=23,100 (valid at stale pF=1100, UNDERPRICED at live M6 pF=1210!)
	//    using stale caller pF=1100: it beats 21,000 by price, but MUST NOT reset
	//    headSinceHeight from 4 to 6!
	cOrig := makePricedSendBlock(carol, bob, 1, types.ZeroHash, m4.Identifier(), 23_100, 0, 21_000, 23_100, 10)
	if err := ap.AddAccountBlockTransactionWithGrace(
		&AccountBlockTransaction{Block: cOrig},
		true, 1210, 1000, PriceGrace{FusionPrice: 1100, WorkPrice: 1000},
	); err != nil {
		t.Fatalf("seed carol at M4: %v", err)
	}
	m5 := commitV2(5, m4.Hash, 1210, nil)
	m6 := commitV2(6, m5.Hash, 1210, nil)

	// Higher than 23,100 (F=24,000), valid at stale pF=1100, STILL underpriced at live M6 pF=1210 (requires 25,410)!
	cRepl := makePricedSendBlock(carol, bob, 1, types.ZeroHash, m6.Identifier(), 24_000, 0, 21_000, 24_000, 11)
	if err := ap.AddAccountBlockTransaction(
		&AccountBlockTransaction{Block: cRepl},
		true, 1100, 1000,
	); err != nil {
		t.Fatalf("Case-2 replacement with stale caller pF: %v", err)
	}
	// Because live M6 pF=1210 > 24,000/21,000, headSinceHeight MUST remain 4 (NOT 6):
	// carol expires at height 8 (4 + TTL=4), NOT height 10 (6 + TTL=4)!
	m7 := commitV2(7, m6.Hash, 1210, nil)
	if !ap.HasUncommittedBlock(carol, cRepl.Identifier()) {
		t.Fatal("carol evicted prematurely at height 7")
	}
	_ = commitV2(8, m7.Hash, 1210, nil)
	if ap.HasUncommittedBlocks(carol) {
		t.Fatal("stale caller pF wrongly reset carol's headSinceHeight to 6 instead of checking live M6 pF=1210")
	}
}
