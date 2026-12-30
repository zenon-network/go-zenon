package cache

import (
	"bytes"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// Tests for the PrepareCoalescedBatch / Commit / Abort split (#76, LUP-140).
// MomentumPool prepares the cache batch before the NomStore commit and writes
// it after, so a prepared batch must change nothing a reader or a later
// rollback can observe until Commit.

var errPrepInjectedCommit = errors.New("test: injected cache batch commit failure")

// prepFaultEngine wraps a MemEngine. It counts batch commit attempts and fails
// them while failCommits is set.
type prepFaultEngine struct {
	*storage.MemEngine
	failCommits    atomic.Bool
	commitAttempts atomic.Int64
}

func (e *prepFaultEngine) NewBatch() storage.KVBatch {
	return &prepFaultBatch{KVBatch: e.MemEngine.NewBatch(), eng: e}
}

type prepFaultBatch struct {
	storage.KVBatch
	eng *prepFaultEngine
}

func (b *prepFaultBatch) Commit(sync bool) error {
	b.eng.commitAttempts.Add(1)
	if b.eng.failCommits.Load() {
		return errPrepInjectedCommit
	}
	return b.KVBatch.Commit(sync)
}

func dumpPrepEngine(t *testing.T, eng storage.KVEngine) [][2][]byte {
	t.Helper()
	it, err := eng.NewIter(nil, nil)
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}
	defer it.Close()
	var out [][2][]byte
	for ok := it.First(); ok; ok = it.Next() {
		out = append(out, [2][]byte{bytes.Clone(it.Key()), bytes.Clone(it.Value())})
	}
	if err := it.Error(); err != nil {
		t.Fatalf("iterate engine: %v", err)
	}
	return out
}

func samePrepDump(a, b [][2][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i][0], b[i][0]) || !bytes.Equal(a[i][1], b[i][1]) {
			return false
		}
	}
	return true
}

const (
	prepHistory  = 40  // heights committed before the batch
	prepBatchLen = 256 // more than RollbackCacheSize
	prepAckH     = 30  // the batch prunes prepAlice's rows below this height
)

var (
	prepAlice = makeAddr(71) // one ChainPlasma and one fused QSR row per history height
	prepBob   = makeAddr(72) // written by every batch height
)

// newPreparedCache returns a cache with prepHistory committed heights, each of
// which wrote prepAlice's ChainPlasma (100+h) and fused QSR (200+h).
func newPreparedCache(t *testing.T) (*ChainCache, *prepFaultEngine) {
	t.Helper()
	eng := &prepFaultEngine{MemEngine: storage.NewMemEngine()}
	t.Cleanup(func() { _ = eng.Close() })
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	pk, qk := NomChainPlasmaKey(prepAlice), NomBeneficiaryQsrKey(prepAlice)
	for h := uint64(1); h <= prepHistory; h++ {
		p := storage.NewPatch()
		p.Put(pk[:], u256Bytes32(100+h))
		p.Put(qk[:], u256Bytes32(200+h))
		if err := cc.Add(h, makeHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}
	return cc, eng
}

// prepBatchSteps builds prepBatchLen steps on top of prepHistory. Each writes
// prepBob's ChainPlasma, and the first prunes prepAlice up to prepAckH.
func prepBatchSteps() []CoalescedCacheStep {
	bk := NomChainPlasmaKey(prepBob)
	steps := make([]CoalescedCacheStep, prepBatchLen)
	for i := range steps {
		h := uint64(prepHistory + i + 1)
		p := storage.NewPatch()
		p.Put(bk[:], u256Bytes32(7000+h))
		steps[i] = CoalescedCacheStep{Height: h, Hash: makeHash(h), Patch: p}
	}
	steps[0].PruneTargets = []AccountAck{{Address: prepAlice, AckHeight: prepAckH}}
	return steps
}

// assertPreBatchState requires the cache frontier and every prepAlice row to be
// exactly as newPreparedCache left them, read through the lock-free API.
func assertPreBatchState(t *testing.T, label string, cc *ChainCache) {
	t.Helper()
	if cc.Height() != prepHistory || cc.Hash() != makeHash(prepHistory) {
		t.Fatalf("%s: frontier = (%d,%s), want (%d,%s)", label, cc.Height(), cc.Hash(), prepHistory, makeHash(prepHistory))
	}
	for h := uint64(1); h <= prepHistory; h++ {
		cp, err := cc.GetChainPlasma(prepAlice, h)
		if err != nil || cp != common.FromUint64(100+h) {
			t.Fatalf("%s: ChainPlasma(alice,%d) = (%s, %v), want %d", label, h, cp.String(), err, 100+h)
		}
		fq, err := cc.GetBeneficiaryFusedQsr(prepAlice, h)
		if err != nil || fq != common.FromUint64(200+h) {
			t.Fatalf("%s: FusedQsr(alice,%d) = (%s, %v), want %d", label, h, fq.String(), err, 200+h)
		}
	}
	if cp, err := cc.GetChainPlasma(prepBob, prepHistory+prepBatchLen); err != nil || !cp.IsZero() {
		t.Fatalf("%s: ChainPlasma(bob) = (%s, %v), want 0", label, cp.String(), err)
	}
}

// TestPrepareCoalescedBatchWritesNothingUntilCommit prepares a batch longer
// than the rollback window that also prunes pre-batch rows. While it is only
// prepared, and after Abort, the engine is byte-for-byte unchanged, readers see
// the pre-batch state, and the whole rollback window is still poppable.
func TestPrepareCoalescedBatchWritesNothingUntilCommit(t *testing.T) {
	cc, eng := newPreparedCache(t)
	before := dumpPrepEngine(t, eng.MemEngine)
	attempts0 := eng.commitAttempts.Load()

	p, err := cc.PrepareCoalescedBatch(prepBatchSteps())
	if err != nil {
		t.Fatalf("PrepareCoalescedBatch: %v", err)
	}
	if p.Len() != prepBatchLen {
		t.Fatalf("prepared Len = %d, want %d", p.Len(), prepBatchLen)
	}
	if n := eng.commitAttempts.Load() - attempts0; n != 0 {
		t.Fatalf("PrepareCoalescedBatch attempted %d engine commits, want 0", n)
	}
	if !samePrepDump(dumpPrepEngine(t, eng.MemEngine), before) {
		t.Fatalf("PrepareCoalescedBatch changed the engine contents")
	}
	assertPreBatchState(t, "prepared", cc)

	p.Abort()
	p.Abort() // idempotent
	if p.Len() != 0 {
		t.Fatalf("aborted Len = %d, want 0", p.Len())
	}
	if err := p.Commit(); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("Commit after Abort = %v, want storage.ErrClosed", err)
	}
	if n := eng.commitAttempts.Load() - attempts0; n != 0 {
		t.Fatalf("an aborted batch attempted %d engine commits, want 0", n)
	}
	if !samePrepDump(dumpPrepEngine(t, eng.MemEngine), before) {
		t.Fatalf("an aborted batch changed the engine contents")
	}
	assertPreBatchState(t, "aborted", cc)

	// Abort released the mutation lock and consumed none of the rollback
	// window: the cache pops 30 heights with its retained patches.
	if err := cc.PopTo(prepHistory - 30); err != nil {
		t.Fatalf("PopTo(%d) after an aborted %d-height batch: %v", prepHistory-30, prepBatchLen, err)
	}
	if cc.Height() != prepHistory-30 || cc.Hash() != makeHash(prepHistory-30) {
		t.Fatalf("frontier after PopTo = (%d,%s), want (%d,%s)", cc.Height(), cc.Hash(), prepHistory-30, makeHash(prepHistory-30))
	}
}

// TestPreparedCoalescedBatchCommitEqualsAddCoalescedBatch commits a prepared
// batch and compares the engine with a cache that ran AddCoalescedBatch.
func TestPreparedCoalescedBatchCommitEqualsAddCoalescedBatch(t *testing.T) {
	cc, eng := newPreparedCache(t)
	control, controlEng := newPreparedCache(t)
	if err := control.AddCoalescedBatch(prepBatchSteps()); err != nil {
		t.Fatalf("control AddCoalescedBatch: %v", err)
	}

	p, err := cc.PrepareCoalescedBatch(prepBatchSteps())
	if err != nil {
		t.Fatalf("PrepareCoalescedBatch: %v", err)
	}
	attempts0 := eng.commitAttempts.Load()
	if err := p.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if n := eng.commitAttempts.Load() - attempts0; n != 1 {
		t.Fatalf("Commit ran %d engine commits, want exactly 1", n)
	}
	if err := p.Commit(); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("second Commit = %v, want storage.ErrClosed", err)
	}
	p.Abort() // no-op after Commit; must not unlock twice

	tip := uint64(prepHistory + prepBatchLen)
	if cc.Height() != tip || cc.Hash() != makeHash(tip) {
		t.Fatalf("frontier = (%d,%s), want (%d,%s)", cc.Height(), cc.Hash(), tip, makeHash(tip))
	}
	if !samePrepDump(dumpPrepEngine(t, eng.MemEngine), dumpPrepEngine(t, controlEng.MemEngine)) {
		t.Fatalf("prepared+committed engine contents differ from AddCoalescedBatch")
	}
	// The inline prune is now visible: only the baseline at prepAckH is left.
	if cp, err := cc.GetChainPlasma(prepAlice, prepAckH-1); err != nil || !cp.IsZero() {
		t.Fatalf("ChainPlasma(alice,%d) = (%s, %v), want 0 (pruned)", prepAckH-1, cp.String(), err)
	}
	if cp, err := cc.GetChainPlasma(prepAlice, prepAckH); err != nil || cp != common.FromUint64(100+prepAckH) {
		t.Fatalf("ChainPlasma(alice,%d) = (%s, %v), want baseline %d", prepAckH, cp.String(), err, 100+prepAckH)
	}
	// ChainPlasma dedup still holds on top of a prepared commit: rewriting the
	// unchanged value adds no row.
	bk := NomChainPlasmaKey(prepBob)
	same := storage.NewPatch()
	same.Put(bk[:], u256Bytes32(7000+tip))
	if err := cc.Add(tip+1, makeHash(tip+1), same); err != nil {
		t.Fatalf("Add(%d): %v", tip+1, err)
	}
	key := ChainPlasmaKey(prepBob, tip+1)
	for _, kv := range dumpPrepEngine(t, eng.MemEngine) {
		if bytes.HasSuffix(kv[0], key[:]) {
			t.Fatalf("unchanged ChainPlasma was rewritten at height %d after a prepared commit", tip+1)
		}
	}
}

// TestPreparedCoalescedBatchCommitFailureLeavesCacheAtBase fails the engine
// write of a prepared batch: Commit returns that error, the cache stays at its
// pre-batch frontier, and the mutation lock is released.
func TestPreparedCoalescedBatchCommitFailureLeavesCacheAtBase(t *testing.T) {
	cc, eng := newPreparedCache(t)
	before := dumpPrepEngine(t, eng.MemEngine)

	p, err := cc.PrepareCoalescedBatch(prepBatchSteps())
	if err != nil {
		t.Fatalf("PrepareCoalescedBatch: %v", err)
	}
	eng.failCommits.Store(true)
	err = p.Commit()
	eng.failCommits.Store(false)
	if !errors.Is(err, errPrepInjectedCommit) {
		t.Fatalf("Commit = %v, want the injected engine failure", err)
	}
	if !samePrepDump(dumpPrepEngine(t, eng.MemEngine), before) {
		t.Fatalf("a failed Commit changed the engine contents")
	}
	assertPreBatchState(t, "commit-failed", cc)

	// The lock is free and the same batch can be committed.
	if err := cc.AddCoalescedBatch(prepBatchSteps()); err != nil {
		t.Fatalf("AddCoalescedBatch after a failed prepared Commit: %v", err)
	}
	if tip := uint64(prepHistory + prepBatchLen); cc.Height() != tip {
		t.Fatalf("height = %d, want %d", cc.Height(), tip)
	}
}

// TestPrepareCoalescedBatchFailureLeavesCacheUnlocked covers every
// deterministic rejection: the cache is untouched and not left locked.
func TestPrepareCoalescedBatchFailureLeavesCacheUnlocked(t *testing.T) {
	cc, eng := newPreparedCache(t)
	before := dumpPrepEngine(t, eng.MemEngine)
	attempts0 := eng.commitAttempts.Load()

	gap := prepBatchSteps()
	gap[3].Height++ // not contiguous
	if p, err := cc.PrepareCoalescedBatch(gap); !errors.Is(err, storage.ErrHeightMismatch) || p != nil {
		t.Fatalf("PrepareCoalescedBatch(gap) = (%v, %v), want (nil, ErrHeightMismatch)", p, err)
	}
	bad := prepBatchSteps()
	qk := NomBeneficiaryQsrKey(prepBob)
	bad[prepBatchLen-1].Patch.Put(qk[:], []byte{0x01}) // amounts must be 32 bytes
	if p, err := cc.PrepareCoalescedBatch(bad); !errors.Is(err, ErrInvalidNomValue) || p != nil {
		t.Fatalf("PrepareCoalescedBatch(bad value) = (%v, %v), want (nil, ErrInvalidNomValue)", p, err)
	}
	if n := eng.commitAttempts.Load() - attempts0; n != 0 {
		t.Fatalf("failed prepares attempted %d engine commits, want 0", n)
	}
	if !samePrepDump(dumpPrepEngine(t, eng.MemEngine), before) {
		t.Fatalf("a failed PrepareCoalescedBatch changed the engine contents")
	}
	assertPreBatchState(t, "prepare-failed", cc)

	// An empty batch holds no lock and commits nothing.
	empty, err := cc.PrepareCoalescedBatch(nil)
	if err != nil || empty.Len() != 0 {
		t.Fatalf("PrepareCoalescedBatch(nil) = (Len %d, %v), want an empty batch", empty.Len(), err)
	}
	// A nil batch is a no-op on both paths.
	var none *PreparedCoalescedBatch
	none.Abort()
	if err := none.Commit(); err != nil || none.Len() != 0 {
		t.Fatalf("nil batch: Commit = %v, Len = %d, want nil and 0", err, none.Len())
	}

	// Nothing above left the mutation lock held (empty is still open here).
	if err := cc.Pop(); err != nil {
		t.Fatalf("Pop after failed and empty prepares: %v", err)
	}
	if err := empty.Commit(); err != nil {
		t.Fatalf("Commit(empty) = %v, want nil", err)
	}
	if n := eng.commitAttempts.Load() - attempts0; n != 1 {
		t.Fatalf("engine commits = %d, want only the Pop", n)
	}

	if err := cc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if p, err := cc.PrepareCoalescedBatch(prepBatchSteps()); !errors.Is(err, storage.ErrClosed) || p != nil {
		t.Fatalf("PrepareCoalescedBatch on a closed cache = (%v, %v), want (nil, ErrClosed)", p, err)
	}
}

// TestPreparedCoalescedBatchExcludesOtherMutations checks that the cache cannot
// move under a prepared batch (which is what makes Commit fail only on the
// engine write): a concurrent Pop waits for Abort, and readers do not.
func TestPreparedCoalescedBatchExcludesOtherMutations(t *testing.T) {
	cc, _ := newPreparedCache(t)
	p, err := cc.PrepareCoalescedBatch(prepBatchSteps())
	if err != nil {
		t.Fatalf("PrepareCoalescedBatch: %v", err)
	}

	popped := make(chan error, 1)
	go func() { popped <- cc.Pop() }()
	select {
	case err := <-popped:
		p.Abort()
		t.Fatalf("Pop ran under a prepared batch (err = %v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	// Readers are lock-free and unaffected while the batch is prepared.
	assertPreBatchState(t, "prepared, Pop waiting", cc)

	p.Abort()
	select {
	case err := <-popped:
		if err != nil {
			t.Fatalf("Pop after Abort: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("Pop still blocked after the prepared batch was aborted")
	}
	if cc.Height() != prepHistory-1 || cc.Hash() != makeHash(prepHistory-1) {
		t.Fatalf("frontier after Pop = (%d,%s), want (%d,%s)", cc.Height(), cc.Hash(), prepHistory-1, makeHash(prepHistory-1))
	}
}
