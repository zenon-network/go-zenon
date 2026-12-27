package chain

import (
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// TestMomentumPoolTentativeImportDefersFinalityWatermark verifies C34 at the
// MomentumPool layer for both single-momentum and coalesced commits: while
// BeginTentativeImport is active, FinalizedHeight never advances, so rolling
// back past what would have been finalized succeeds cleanly; EndTentativeImport(true)
// advances finality once settled.
func TestMomentumPoolTentativeImportDefersFinalityWatermark(t *testing.T) {
	nomStore, err := storage.NewVersionedStore(storage.NewMemEngine(), storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer nomStore.Close()

	mp, err := NewMomentumPool(MomentumPoolConfig{
		NomStore: nomStore,
		Params:   common.AlphanetParams(),
		FinalityHook: func(h uint64) uint64 {
			if h > 2 {
				return h - 2
			}
			return 0
		},
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer mp.Close()

	makeEmptyTx := func(prev *nom.Momentum, h uint64, ts uint64) *MomentumTransaction {
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          h,
			TimestampUnix:   ts,
		}
		if prev != nil {
			m.PreviousHash = prev.Hash
		}
		p := storage.NewPatch()
		m.ChangesHash = p.PatchHash()
		m.Hash = m.ComputeHash()
		return &MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  p,
		}
	}

	// Commit heights 1..3 normally -> FinalizedHeight = 1.
	var prev *nom.Momentum
	for h := uint64(1); h <= 3; h++ {
		tx := makeEmptyTx(prev, h, 1_700_000_000+h*10)
		if err := mp.AddMomentumTransaction(tx); err != nil {
			t.Fatalf("commit %d: %v", h, err)
		}
		prev = tx.Detailed.Momentum
	}
	if got := mp.FinalizedHeight(); got != 1 {
		t.Fatalf("FinalizedHeight after height 3 = %d, want 1", got)
	}

	// Open tentative import, commit heights 4..6 individually AND 7..9 coalesced:
	// without C34, FinalizedHeight would jump to 7, blocking rollback to height 3.
	mp.AcquireInsert()
	defer mp.ReleaseInsert()

	mp.BeginTentativeImport()
	for h := uint64(4); h <= 6; h++ {
		tx := makeEmptyTx(prev, h, 1_700_000_000+h*10)
		if _, err := mp.AddMomentumTransactionDeferred(tx); err != nil {
			t.Fatalf("tentative single commit %d: %v", h, err)
		}
		prev = tx.Detailed.Momentum
	}
	bc, err := nomStore.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	var items []CoalescedMomentumItem
	for h := uint64(7); h <= 9; h++ {
		tx := makeEmptyTx(prev, h, 1_700_000_000+h*10)
		m := tx.Detailed.Momentum
		fp, err := ensureMomentumFrontierPatch(m, tx.Changes)
		if err != nil {
			bc.Abort()
			t.Fatalf("ensureMomentumFrontierPatch(%d): %v", h, err)
		}
		if err := bc.Stage(h, m.Hash, fp); err != nil {
			bc.Abort()
			t.Fatalf("bc.Stage(%d): %v", h, err)
		}
		items = append(items, CoalescedMomentumItem{
			Detailed:  tx.Detailed,
			FullPatch: fp,
		})
		prev = m
	}
	if _, err := mp.CommitCoalescedBatch(bc, items); err != nil {
		t.Fatalf("tentative coalesced commit 7..9: %v", err)
	}
	if got := mp.FinalizedHeight(); got != 1 {
		t.Fatalf("FinalizedHeight during tentative import = %d, want 1", got)
	}

	// Roll back to height 3 MUST succeed (not ErrBelowFinalizedHeight).
	if _, err := mp.RollbackToDeferred(3); err != nil {
		t.Fatalf("RollbackToDeferred(3) during tentative import failed: %v", err)
	}
	mp.EndTentativeImport(false)
	if got := mp.FinalizedHeight(); got != 1 {
		t.Fatalf("FinalizedHeight after aborted tentative import = %d, want 1", got)
	}

	// Re-import heights 4..8 tentatively, also install a stricter finality hook
	// mid-tentative window (verifying SetFinalityHook respects tentativeImport),
	// and commit: FinalizedHeight MUST stay 1 until EndTentativeImport(true),
	// then advance using the newly installed hook (8 - 1 = 7).
	front, err := mp.Frontier()
	if err != nil {
		t.Fatalf("Frontier: %v", err)
	}
	prev = front
	mp.BeginTentativeImport()
	for h := uint64(4); h <= 8; h++ {
		tx := makeEmptyTx(prev, h, 1_700_000_000+h*10)
		if _, err := mp.AddMomentumTransactionDeferred(tx); err != nil {
			t.Fatalf("tentative winning commit %d: %v", h, err)
		}
		prev = tx.Detailed.Momentum
	}
	mp.SetFinalityHook(func(h uint64) uint64 {
		if h > 1 {
			return h - 1
		}
		return 0
	})
	if got := mp.FinalizedHeight(); got != 1 {
		t.Fatalf("FinalizedHeight after SetFinalityHook during tentative import = %d, want 1", got)
	}
	mp.EndTentativeImport(true)
	if got := mp.FinalizedHeight(); got != 7 {
		t.Fatalf("FinalizedHeight after EndTentativeImport(true) = %d, want 7", got)
	}
}
