package cache

import (
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// TestChainCacheP101PruneUndoAnchoredToFrontierHeight verifies the exact P1-01
// Fable vector:
//   - h=5: QSR(A)=100
//   - h=10: QSR(A)=200
//   - h=20: PruneAccountCache(A, 15) -> Pop() to h=19 -> QSR(A, 7) MUST return 100!
//   - PopTo(9) -> QSR(A, 7) MUST return 100, QSR(A, 10) MUST return 100!
//   - PopTo(4) -> QSR(A, 7) MUST return 0!
func TestChainCacheP101PruneUndoAnchoredToFrontierHeight(t *testing.T) {
	t.Parallel()

	eng := newCompactTrackingEngine()
	defer eng.Close()
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	alice := makeAddr(0xA1)
	qAlice := NomBeneficiaryQsrKey(alice)

	for h := uint64(1); h <= 20; h++ {
		p := storage.NewPatch()
		switch h {
		case 5:
			p.Put(qAlice[:], u256Bytes32(100))
		case 10:
			p.Put(qAlice[:], u256Bytes32(200))
		}
		if err := cc.Add(h, makeHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}

	if err := cc.PruneAccountCache(alice, 15); err != nil {
		t.Fatalf("PruneAccountCache(alice, 15): %v", err)
	}
	// Before Pop: h=5 was pruned while baseline h=10 remains.
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 7); err != nil || !q.IsZero() {
		t.Fatalf("before Pop: QSR(alice, 7) = (%s, %v), want 0", q.String(), err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 10); err != nil || q != common.FromUint64(200) {
		t.Fatalf("before Pop: QSR(alice, 10) = (%s, %v), want 200", q.String(), err)
	}

	// Pop 20 -> 19: rollback[20] MUST restore pruned h=5 so QSR(alice, 7) == 100!
	if err := cc.Pop(); err != nil {
		t.Fatalf("Pop(20->19): %v", err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 7); err != nil || q != common.FromUint64(100) {
		t.Fatalf("after Pop(20->19): QSR(alice, 7) = (%s, %v), want 100", q.String(), err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 10); err != nil || q != common.FromUint64(200) {
		t.Fatalf("after Pop(20->19): QSR(alice, 10) = (%s, %v), want 200", q.String(), err)
	}

	// PopTo(9): removes h=10, keeps restored h=5!
	if err := cc.PopTo(9); err != nil {
		t.Fatalf("PopTo(9): %v", err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 7); err != nil || q != common.FromUint64(100) {
		t.Fatalf("after PopTo(9): QSR(alice, 7) = (%s, %v), want 100", q.String(), err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 10); err != nil || q != common.FromUint64(100) {
		t.Fatalf("after PopTo(9): QSR(alice, 10) = (%s, %v), want 100", q.String(), err)
	}

	// PopTo(4): removes h=5 cleanly via rollback[5]!
	if err := cc.PopTo(4); err != nil {
		t.Fatalf("PopTo(4): %v", err)
	}
	if q, err := cc.GetBeneficiaryFusedQsr(alice, 7); err != nil || !q.IsZero() {
		t.Fatalf("after PopTo(4): QSR(alice, 7) = (%s, %v), want 0", q.String(), err)
	}
}

type prunableMockSource struct {
	*mockMomentumSource
	prunes map[uint64][]AccountAck
}

func (s *prunableMockSource) PruneTargetsAtHeight(height uint64) ([]AccountAck, error) {
	return s.prunes[height], nil
}

// TestChainCacheP102UnchangedChainPlasmaDedupAndInlinePrunes verifies P1-02:
//  1. 10 consecutive blocks with unchanged ChainPlasma write strictly 1 physical row.
//  2. AddWithPrunes, CoalescedCacheStep.PruneTargets, and Init PruneTargetSource
//     prune inline inside each momentum's patch and roll back identically on Pop/PopTo.
func TestChainCacheP102UnchangedChainPlasmaDedupAndInlinePrunes(t *testing.T) {
	t.Parallel()

	alice := makeAddr(0xC1)
	pAlice := NomChainPlasmaKey(alice)
	qAlice := NomBeneficiaryQsrKey(alice)

	countPrefixRows := func(eng storage.KVEngine, pref []byte) int {
		t.Helper()
		lower := storage.AppendPrefixedKey(nil, []byte{storage.PrefixFrontier}, pref)
		upper := storage.PrefixUpperBound(lower)
		it, err := eng.NewIter(lower, upper)
		if err != nil {
			t.Fatalf("NewIter: %v", err)
		}
		defer it.Close()
		n := 0
		for ok := it.First(); ok; ok = it.Next() {
			n++
		}
		return n
	}

	// 1. Sequential Add: 10 consecutive blocks with ChainPlasma=21000 -> strictly 1 row!
	//    Followed by 5 blocks with 0 -> 1 zero-marker row (total 2 rows, not 15!).
	eng := newCompactTrackingEngine()
	defer eng.Close()
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	for h := uint64(1); h <= 10; h++ {
		p := storage.NewPatch()
		p.Put(pAlice[:], u256Bytes32(21000))
		if err := cc.Add(h, makeHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}
	plasmaPref := ChainPlasmaPrefix(alice)
	if rows := countPrefixRows(eng, plasmaPref[:]); rows != 1 {
		t.Fatalf("10 unchanged ChainPlasma blocks wrote %d rows, want strictly 1", rows)
	}
	for h := uint64(11); h <= 15; h++ {
		p := storage.NewPatch()
		p.Put(pAlice[:], u256Bytes32(0))
		if err := cc.Add(h, makeHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}
	if rows := countPrefixRows(eng, plasmaPref[:]); rows != 2 {
		t.Fatalf("10x21000 + 5x0 ChainPlasma blocks wrote %d rows, want strictly 2", rows)
	}
	if got, err := cc.GetChainPlasma(alice, 10); err != nil || got != common.FromUint64(21000) {
		t.Fatalf("ChainPlasma(10) = (%s, %v), want 21000", got.String(), err)
	}
	if got, err := cc.GetChainPlasma(alice, 11); err != nil || !got.IsZero() {
		t.Fatalf("ChainPlasma(11) = (%s, %v), want 0", got.String(), err)
	}

	// 2. AddWithPrunes inline pruning + Pop recovery (exact P1-01 vector inline!).
	engInline := newCompactTrackingEngine()
	defer engInline.Close()
	ccInline, err := NewChainCache(engInline)
	if err != nil {
		t.Fatalf("NewChainCache(inline): %v", err)
	}
	defer ccInline.Close()

	for h := uint64(1); h <= 19; h++ {
		p := storage.NewPatch()
		switch h {
		case 5:
			p.Put(qAlice[:], u256Bytes32(100))
		case 10:
			p.Put(qAlice[:], u256Bytes32(200))
		}
		if err := ccInline.Add(h, makeHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}
	if err := ccInline.AddWithPrunes(20, makeHash(20), storage.NewPatch(), []AccountAck{{Address: alice, AckHeight: 15}}); err != nil {
		t.Fatalf("AddWithPrunes(20): %v", err)
	}
	if q, err := ccInline.GetBeneficiaryFusedQsr(alice, 7); err != nil || !q.IsZero() {
		t.Fatalf("inline prune before Pop: QSR(7) = (%s, %v), want 0", q.String(), err)
	}
	if err := ccInline.Pop(); err != nil {
		t.Fatalf("Pop(20->19): %v", err)
	}
	if q, err := ccInline.GetBeneficiaryFusedQsr(alice, 7); err != nil || q != common.FromUint64(100) {
		t.Fatalf("inline prune after Pop(20->19): QSR(7) = (%s, %v), want 100", q.String(), err)
	}

	// 3. AddCoalescedBatch with unchanged ChainPlasma dedup + inline PruneTargets.
	engBatch := newCompactTrackingEngine()
	defer engBatch.Close()
	ccBatch, err := NewChainCache(engBatch)
	if err != nil {
		t.Fatalf("NewChainCache(batch): %v", err)
	}
	defer ccBatch.Close()

	steps := make([]CoalescedCacheStep, 0, 20)
	for h := uint64(1); h <= 20; h++ {
		p := storage.NewPatch()
		p.Put(pAlice[:], u256Bytes32(42000)) // 20 unchanged writes -> must dedup to 1 row!
		switch h {
		case 5:
			p.Put(qAlice[:], u256Bytes32(100))
		case 10:
			p.Put(qAlice[:], u256Bytes32(200))
		}
		var prunes []AccountAck
		if h == 20 {
			prunes = []AccountAck{{Address: alice, AckHeight: 15}}
		}
		steps = append(steps, CoalescedCacheStep{
			Height:       h,
			Hash:         makeHash(h),
			Patch:        p,
			PruneTargets: prunes,
		})
	}
	if err := ccBatch.AddCoalescedBatch(steps); err != nil {
		t.Fatalf("AddCoalescedBatch: %v", err)
	}
	if rows := countPrefixRows(engBatch, plasmaPref[:]); rows != 1 {
		t.Fatalf("batch 20 unchanged ChainPlasma blocks wrote %d rows, want 1", rows)
	}
	qsrPref := BeneficiaryQsrPrefix(alice)
	if rows := countPrefixRows(engBatch, qsrPref[:]); rows != 1 {
		t.Fatalf("batch inline prune left %d QSR rows, want 1 (baseline h=10)", rows)
	}
	if err := ccBatch.Pop(); err != nil {
		t.Fatalf("batch Pop(20->19): %v", err)
	}
	if q, err := ccBatch.GetBeneficiaryFusedQsr(alice, 7); err != nil || q != common.FromUint64(100) {
		t.Fatalf("batch inline prune after Pop(20->19): QSR(7) = (%s, %v), want 100", q.String(), err)
	}

	// 4. Init backfill with PruneTargetSource matches batch inline pruning & dedup!
	src := &prunableMockSource{
		mockMomentumSource: newMockMomentumSource(),
		prunes: map[uint64][]AccountAck{
			20: {{Address: alice, AckHeight: 15}},
		},
	}
	for _, st := range steps {
		src.Append(st.Hash, st.Patch)
	}
	engInit := newCompactTrackingEngine()
	defer engInit.Close()
	ccInit, err := NewChainCache(engInit)
	if err != nil {
		t.Fatalf("NewChainCache(init): %v", err)
	}
	defer ccInit.Close()

	if _, err := ccInit.Init(src); err != nil {
		t.Fatalf("Init(prunable): %v", err)
	}
	if rows := countPrefixRows(engInit, plasmaPref[:]); rows != 1 {
		t.Fatalf("Init dedup ChainPlasma wrote %d rows, want 1", rows)
	}
	if rows := countPrefixRows(engInit, qsrPref[:]); rows != 1 {
		t.Fatalf("Init inline prune left %d QSR rows, want 1", rows)
	}
	if err := ccInit.Pop(); err != nil {
		t.Fatalf("Init Pop(20->19): %v", err)
	}
	if q, err := ccInit.GetBeneficiaryFusedQsr(alice, 7); err != nil || q != common.FromUint64(100) {
		t.Fatalf("Init inline prune after Pop: QSR(7) = (%s, %v), want 100", q.String(), err)
	}
}

// Verify zero-value ChainPlasma write on unseen address does not write a row,
// and Pop correctly invalidates cached lastPlasma so subsequent Add writes cleanly.
func TestChainCacheChainPlasmaPopCacheCoherence(t *testing.T) {
	t.Parallel()

	eng := newCompactTrackingEngine()
	defer eng.Close()
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer cc.Close()

	bob := makeAddr(0xB9)
	pBob := NomChainPlasmaKey(bob)

	// Height 1: write 0 on unseen account -> skipped (no row needed, reads 0).
	p1 := storage.NewPatch()
	p1.Put(pBob[:], u256Bytes32(0))
	if err := cc.Add(1, makeHash(1), p1); err != nil {
		t.Fatalf("Add(1): %v", err)
	}
	if got, err := cc.GetChainPlasma(bob, 1); err != nil || !got.IsZero() {
		t.Fatalf("ChainPlasma(1) = (%s, %v), want 0", got.String(), err)
	}

	// Height 2: write 50000 -> recorded.
	p2 := storage.NewPatch()
	p2.Put(pBob[:], u256Bytes32(50000))
	if err := cc.Add(2, makeHash(2), p2); err != nil {
		t.Fatalf("Add(2): %v", err)
	}
	// Pop 2 -> 1 must clear lastPlasma so re-adding 50000 at height 2 writes it again!
	if err := cc.Pop(); err != nil {
		t.Fatalf("Pop(2->1): %v", err)
	}
	if err := cc.Add(2, makeHash(22), p2); err != nil {
		t.Fatalf("re-Add(2): %v", err)
	}
	if got, err := cc.GetChainPlasma(bob, 2); err != nil || got != common.FromUint64(50000) {
		t.Fatalf("ChainPlasma(2) after Pop+re-Add = (%s, %v), want 50000", got.String(), err)
	}
}
