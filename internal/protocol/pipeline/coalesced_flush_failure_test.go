package pipeline_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// sporkBoundaryChain seeds an implemented spork at height 2 that is enforced
// at height 3 (so a coalesced chunk flushes mid-loop right after m3), and
// returns valid empty momentums m3 and m4 on top of it.
func sporkBoundaryChain(t *testing.T, node *testNode) (m2, m3, m4 *nom.Momentum) {
	t.Helper()
	var sporkKey [1 + types.AddressSize + 2 + types.HashSize]byte
	sporkKey[0] = chain.PrefixMomentumAccountStore
	copy(sporkKey[1:], types.SporkContract[:])
	sporkKey[1+types.AddressSize] = chain.PrefixAccountContractStorage
	sporkKey[1+types.AddressSize+1] = 0x01
	copy(sporkKey[1+types.AddressSize+2:], types.HtlcSpork[:])
	sporkVal, err := chain.SporkRecord{
		ID:                types.HtlcSpork,
		Name:              "Htlc",
		Description:       "coalesced-flush-failure-test",
		Activated:         true,
		EnforcementHeight: 3,
	}.EncodeABI()
	if err != nil {
		t.Fatalf("spork EncodeABI: %v", err)
	}
	p2 := storage.NewPatch()
	p2.Put(sporkKey[:], sporkVal)

	sign := func(m *nom.Momentum) *nom.Momentum {
		m.Version = 1
		m.ChainIdentifier = node.params.ChainIdentifier()
		m.PublicKey = append([]byte(nil), node.producer.pub...)
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(node.producer.priv, m.Hash[:])
		return m
	}
	m2 = sign(&nom.Momentum{
		Height:        2,
		PreviousHash:  node.genesis.Hash,
		TimestampUnix: node.genesis.TimestampUnix + 10,
		ChangesHash:   p2.PatchHash(),
	})
	if err := node.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  p2,
	}); err != nil {
		t.Fatalf("seed height 2 spork: %v", err)
	}
	empty := storage.NewPatch().PatchHash()
	m3 = sign(&nom.Momentum{
		Height:        3,
		PreviousHash:  m2.Hash,
		TimestampUnix: m2.TimestampUnix + 10,
		ChangesHash:   empty,
	})
	m4 = sign(&nom.Momentum{
		Height:        4,
		PreviousHash:  m3.Hash,
		TimestampUnix: m3.TimestampUnix + 10,
		ChangesHash:   empty,
	})
	return m2, m3, m4
}

func newFlushFailurePipeline(t *testing.T, node *testNode) *pipeline.Pipeline {
	t.Helper()
	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool:     node.mp,
		NomStore:         node.nomStore,
		MomentumVM:       node.mvm,
		Params:           node.params,
		Clock:            node.clock,
		MaxBatchSize:     8,
		PreverifyWorkers: 2,
		PrefetchWorkers:  4,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}
	return pipe
}

var (
	errInjectedCommit       = errors.New("test: injected batch commit failure")
	errInjectedRollbackRead = errors.New("test: injected rollback patch read failure")
)

// heightFaultEngine wraps a KVEngine. While failCommitHeight is non-zero it
// fails every batch commit that writes the VersionedStore rollback patch
// ([PrefixRollback] || be_u64(h)) of that height, i.e. commits of height h,
// and then runs onCommitFailed. While failRollbackReads is set it fails every
// Get of a rollback patch key (only Pop/PopTo read those during a commit).
type heightFaultEngine struct {
	storage.KVEngine
	failCommitHeight  atomic.Uint64
	failRollbackReads atomic.Bool
	onCommitFailed    func()
	commitAttempts    atomic.Int64
}

func rollbackPatchKey(h uint64) []byte {
	k := make([]byte, 9)
	k[0] = storage.PrefixRollback
	binary.BigEndian.PutUint64(k[1:], h)
	return k
}

func (e *heightFaultEngine) Get(key []byte) ([]byte, io.Closer, error) {
	if e.failRollbackReads.Load() && len(key) == 9 && key[0] == storage.PrefixRollback {
		return nil, nil, errInjectedRollbackRead
	}
	return e.KVEngine.Get(key)
}

func (e *heightFaultEngine) NewBatch() storage.KVBatch {
	return &heightFaultBatch{KVBatch: e.KVEngine.NewBatch(), eng: e}
}

type heightFaultBatch struct {
	storage.KVBatch
	eng  *heightFaultEngine
	fail bool
}

func (b *heightFaultBatch) Set(key, value []byte) error {
	if h := b.eng.failCommitHeight.Load(); h != 0 && bytes.Equal(key, rollbackPatchKey(h)) {
		b.fail = true
	}
	return b.KVBatch.Set(key, value)
}

func (b *heightFaultBatch) Commit(sync bool) error {
	b.eng.commitAttempts.Add(1)
	if b.fail {
		if f := b.eng.onCommitFailed; f != nil {
			f()
		}
		return errInjectedCommit
	}
	return b.KVBatch.Commit(sync)
}

func listenerHeights(l *lockProbingChainListener) []uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]uint64(nil), l.inserted...)
}

// TestPipelineCoalescedFlushFailureIsNotMasked covers #76 (LUP-140) at the
// pipeline layer. A non-atomic chunk flushes at a spork boundary and
// CommitCoalescedBatch rejects the batch. The chunk must return that failure,
// not a spurious "coalesced batch length" ErrHeightMismatch from resubmitting
// the spent BatchCommitter, and must keep ErrCanonicalStateUncertain.
func TestPipelineCoalescedFlushFailureIsNotMasked(t *testing.T) {
	t.Run("local-index-failure-recovers", func(t *testing.T) {
		node := newTestNode(t, nil)
		defer node.close()
		m2, m3, m4 := sporkBoundaryChain(t, node)

		// Desynchronize the TimestampIndex with a stray height-3 entry. The
		// coalesced commit of m3 finds it off the base, rejects the batch before
		// publishing anything, and rebuilds it from NomStore.
		if err := node.mp.TimestampIndex().AppendWithHash(3, m2.TimestampUnix+5, types.Hash{0x7e}); err != nil {
			t.Fatalf("inject stray TimestampIndex entry: %v", err)
		}

		listener := &lockProbingChainListener{mp: node.mp}
		node.mp.RegisterListener(listener)
		pipe := newFlushFailurePipeline(t, node)
		chunk := []*nom.DetailedMomentum{{Momentum: m3}, {Momentum: m4}}
		nowUnix := uint64(node.clock.Now().Unix())

		res, err := pipe.ImportBatch(context.Background(), chunk, pipeline.ImportOptions{NowUnix: nowUnix})
		if err == nil {
			t.Fatalf("ImportBatch succeeded despite injected TimestampIndex fault")
		}
		if !errors.Is(err, chain.ErrLocalStateFailure) || !errors.Is(err, chain.ErrIndexOutOfSync) {
			t.Fatalf("err = %v, want a local ErrIndexOutOfSync failure", err)
		}
		if errors.Is(err, storage.ErrHeightMismatch) {
			t.Fatalf("err = %v: original failure masked by resubmitting the spent BatchCommitter", err)
		}
		if errors.Is(err, chain.ErrCanonicalStateUncertain) {
			t.Fatalf("err = %v: reported ErrCanonicalStateUncertain for a batch that was never published", err)
		}
		if res.Imported != 0 || res.FirstFailedIndex != 0 {
			t.Fatalf("Imported=%d FirstFailedIndex=%d, want 0 and 0", res.Imported, res.FirstFailedIndex)
		}
		if node.mp.Height() != 2 || node.mp.Hash() != m2.Hash {
			t.Fatalf("frontier = (%d,%s), want (2,%s)", node.mp.Height(), node.mp.Hash(), m2.Hash)
		}
		for name, got := range map[string]types.HashHeight{
			"TimestampIndex":  node.mp.TimestampIndex().Identifier(),
			"DelegationIndex": node.mp.DelegationIndex().Identifier(),
			"SporkIndex":      node.mp.SporkIndex().Identifier(),
			"ChainCache":      {Hash: node.cc.Hash(), Height: node.cc.Height()},
		} {
			if got != m2.Identifier() {
				t.Fatalf("%s identifier = %+v, want %+v", name, got, m2.Identifier())
			}
		}
		if leaked := listenerHeights(listener); len(leaked) != 0 {
			t.Fatalf("InsertMomentum fired for the rejected flush: %v", leaked)
		}

		// The resynced pool imports the same chunk cleanly.
		res, err = pipe.ImportBatch(context.Background(), chunk, pipeline.ImportOptions{NowUnix: nowUnix})
		if err != nil {
			t.Fatalf("re-import after resync: %v", err)
		}
		if res.Imported != 2 || node.mp.Height() != 4 || node.mp.Hash() != m4.Hash {
			t.Fatalf("re-import: Imported=%d frontier=(%d,%s), want 2 and (4,%s)", res.Imported, node.mp.Height(), node.mp.Hash(), m4.Hash)
		}
		if got := node.mp.TimestampIndex().Identifier(); got != m4.Identifier() {
			t.Fatalf("TimestampIndex identifier after re-import = %+v, want %+v", got, m4.Identifier())
		}
	})

	t.Run("uncertain-is-not-masked", func(t *testing.T) {
		node := newTestNode(t, nil)
		defer node.close()
		m2, m3, m4 := sporkBoundaryChain(t, node)

		// A closed ChainCache cannot be resynced, so rejecting the flush leaves
		// derived state uncertain.
		if err := node.cc.Close(); err != nil {
			t.Fatalf("ChainCache.Close: %v", err)
		}

		pipe := newFlushFailurePipeline(t, node)
		chunk := []*nom.DetailedMomentum{{Momentum: m3}, {Momentum: m4}}
		res, err := pipe.ImportBatch(context.Background(), chunk, pipeline.ImportOptions{
			NowUnix: uint64(node.clock.Now().Unix()),
		})
		if err == nil {
			t.Fatalf("ImportBatch succeeded with a closed ChainCache")
		}
		if !errors.Is(err, chain.ErrCanonicalStateUncertain) {
			t.Fatalf("err = %v: ErrCanonicalStateUncertain was lost", err)
		}
		if !errors.Is(err, storage.ErrClosed) {
			t.Fatalf("err = %v, want storage.ErrClosed cause", err)
		}
		if res.Imported != 0 {
			t.Fatalf("Imported = %d, want 0", res.Imported)
		}
		if node.mp.Height() != 2 || node.mp.Hash() != m2.Hash {
			t.Fatalf("frontier = (%d,%s), want unchanged (2,%s)", node.mp.Height(), node.mp.Hash(), m2.Hash)
		}
	})
}

// TestPipelineAtomicChunkFinalFlushFailureRollsBackBoundaryFlush covers the
// final flush of an AtomicChunk: height 3 flushes at a spork boundary, then the
// final height-4 flush is rejected. The chunk must roll height 3 back, report
// Imported=0 and FirstFailedIndex=1, and fire no height-3 callbacks.
func TestPipelineAtomicChunkFinalFlushFailureRollsBackBoundaryFlush(t *testing.T) {
	nomEng := &heightFaultEngine{KVEngine: storage.NewMemEngine()}
	node := newTestNodeWithEngines(t, nil, nomEng, storage.NewMemEngine())
	defer node.close()
	m2, m3, m4 := sporkBoundaryChain(t, node)

	listener := &lockProbingChainListener{mp: node.mp}
	node.mp.RegisterListener(listener)
	var committed atomic.Int64
	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool:        node.mp,
		NomStore:            node.nomStore,
		MomentumVM:          node.mvm,
		Params:              node.params,
		Clock:               node.clock,
		MaxBatchSize:        8,
		PreverifyWorkers:    2,
		PrefetchWorkers:     4,
		OnMomentumCommitted: func(*nom.Momentum) { committed.Add(1) },

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}
	chunk := []*nom.DetailedMomentum{{Momentum: m3}, {Momentum: m4}}
	opts := pipeline.ImportOptions{NowUnix: uint64(node.clock.Now().Unix()), AtomicChunk: true}

	nomEng.failCommitHeight.Store(4)
	res, err := pipe.ImportBatch(context.Background(), chunk, opts)
	nomEng.failCommitHeight.Store(0)

	if !errors.Is(err, errInjectedCommit) || !errors.Is(err, chain.ErrLocalStateFailure) {
		t.Fatalf("err = %v, want the local height-4 commit failure", err)
	}
	if errors.Is(err, chain.ErrCanonicalStateUncertain) {
		t.Fatalf("err = %v: rollback of the boundary flush should have succeeded", err)
	}
	if res.Imported != 0 || res.FirstFailedIndex != 1 || res.LastHeight != 0 {
		t.Fatalf("result = Imported %d FirstFailedIndex %d LastHeight %d, want 0, 1, 0", res.Imported, res.FirstFailedIndex, res.LastHeight)
	}
	if node.mp.Height() != 2 || node.mp.Hash() != m2.Hash {
		t.Fatalf("frontier = (%d,%s), want the boundary flush rolled back to (2,%s)", node.mp.Height(), node.mp.Hash(), m2.Hash)
	}
	if got := listenerHeights(listener); len(got) != 0 {
		t.Fatalf("InsertMomentum fired for the rolled-back atomic chunk: %v", got)
	}
	if n := committed.Load(); n != 0 {
		t.Fatalf("OnMomentumCommitted fired %d times for the rolled-back atomic chunk", n)
	}

	res, err = pipe.ImportBatch(context.Background(), chunk, opts)
	if err != nil || res.Imported != 2 || node.mp.Height() != 4 || node.mp.Hash() != m4.Hash {
		t.Fatalf("re-import: (Imported=%d, err=%v) frontier (%d,%s), want 2 and (4,%s)", res.Imported, err, node.mp.Height(), node.mp.Hash(), m4.Hash)
	}
	if got := listenerHeights(listener); len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Fatalf("InsertMomentum after re-import = %v, want [3 4]", got)
	}
}

// TestPipelineCanonicalStateUncertainSkipsChunkRollback covers the fail-stop
// contract: once the final flush of an AtomicChunk returns
// ErrCanonicalStateUncertain, the chunk performs no further canonical write and
// in particular does not roll back the earlier spork-boundary flush.
func TestPipelineCanonicalStateUncertainSkipsChunkRollback(t *testing.T) {
	nomEng := &heightFaultEngine{KVEngine: storage.NewMemEngine()}
	cacheEng := &heightFaultEngine{KVEngine: storage.NewMemEngine()}
	node := newTestNodeWithEngines(t, nil, nomEng, cacheEng)
	defer node.close()
	_, m3, m4 := sporkBoundaryChain(t, node)

	pipe := newFlushFailurePipeline(t, node)
	chunk := []*nom.DetailedMomentum{{Momentum: m3}, {Momentum: m4}}
	opts := pipeline.ImportOptions{NowUnix: uint64(node.clock.Now().Unix()), AtomicChunk: true}

	// The final flush publishes height 4 in NomStore, and the ChainCache engine
	// write for it (prepared before, written after the NomStore commit) then
	// fails. CommitCoalescedBatch rolls its own batch back to height 3 and
	// reports ErrCanonicalStateUncertain.
	var nomAttemptsAtFailure atomic.Int64
	cacheEng.onCommitFailed = func() {
		nomAttemptsAtFailure.CompareAndSwap(0, nomEng.commitAttempts.Load()) // first failure only
	}
	cacheEng.failCommitHeight.Store(4)
	res, err := pipe.ImportBatch(context.Background(), chunk, opts)
	cacheEng.failCommitHeight.Store(0)

	if !errors.Is(err, chain.ErrCanonicalStateUncertain) || !errors.Is(err, errInjectedCommit) {
		t.Fatalf("err = %v, want ErrCanonicalStateUncertain joining the ChainCache write failure", err)
	}
	if errors.Is(err, chain.ErrLocalStateFailure) {
		t.Fatalf("err = %v: a failure after the NomStore commit reported as a clean local rejection", err)
	}
	if nomAttemptsAtFailure.Load() == 0 {
		t.Fatalf("the height-4 ChainCache write was never attempted")
	}
	// Exactly one NomStore write follows the failure: CommitCoalescedBatch
	// rolling back the height-4 batch it had just published. A chunk rollback
	// of the boundary flush would add another and move the frontier to height 2.
	if extra := nomEng.commitAttempts.Load() - nomAttemptsAtFailure.Load(); extra != 1 {
		t.Fatalf("%d NomStore writes after the ChainCache write failed, want 1 (the rejected batch's own rollback, no chunk rollback)", extra)
	}
	if node.mp.Height() != 3 || node.mp.Hash() != m3.Hash {
		t.Fatalf("frontier = (%d,%s), want the boundary flush left in place at (3,%s)", node.mp.Height(), node.mp.Hash(), m3.Hash)
	}
	if got := (types.HashHeight{Hash: node.cc.Hash(), Height: node.cc.Height()}); got != m3.Identifier() {
		t.Fatalf("ChainCache frontier = %+v, want %+v (never ahead of NomStore)", got, m3.Identifier())
	}
	if res.Imported != 1 || res.FirstFailedIndex != 1 {
		t.Fatalf("Imported=%d FirstFailedIndex=%d, want the committed height 3 reported (1, 1)", res.Imported, res.FirstFailedIndex)
	}
}

var errInjectedCacheRead = errors.New("test: injected ChainCache snapshot read failure")

// snapshotReadFaultEngine wraps a KVEngine. While failReads is set, every Get
// and NewIter on a snapshot it handed out fails. VersionedStore serves all
// FrontierView reads from such snapshots, so this faults ChainCache reads
// without touching any write. It also counts batch commit attempts.
type snapshotReadFaultEngine struct {
	storage.KVEngine
	failReads      atomic.Bool
	readFaults     atomic.Int64
	commitAttempts atomic.Int64
}

func (e *snapshotReadFaultEngine) NewSnapshot() storage.KVSnapshot {
	return &readFaultSnapshot{KVSnapshot: e.KVEngine.NewSnapshot(), eng: e}
}

func (e *snapshotReadFaultEngine) NewBatch() storage.KVBatch {
	return &countingBatch{KVBatch: e.KVEngine.NewBatch(), attempts: &e.commitAttempts}
}

type readFaultSnapshot struct {
	storage.KVSnapshot
	eng *snapshotReadFaultEngine
}

func (s *readFaultSnapshot) Get(key []byte) ([]byte, io.Closer, error) {
	if s.eng.failReads.Load() {
		s.eng.readFaults.Add(1)
		return nil, nil, errInjectedCacheRead
	}
	return s.KVSnapshot.Get(key)
}

func (s *readFaultSnapshot) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if s.eng.failReads.Load() {
		s.eng.readFaults.Add(1)
		return nil, errInjectedCacheRead
	}
	return s.KVSnapshot.NewIter(lower, upper)
}

type countingBatch struct {
	storage.KVBatch
	attempts *atomic.Int64
}

func (b *countingBatch) Commit(sync bool) error {
	b.attempts.Add(1)
	return b.KVBatch.Commit(sync)
}

// TestPipelineChainCachePrepareFailureIsLocalAndWritesNothing covers the
// prepare half of the ChainCache split at the pipeline layer. Preparing the
// cache batch (here: reading the cache's own frontier snapshot to compute an
// account's inline prunes) fails before NomStore commits, so the flush is a
// clean local rejection: ErrLocalStateFailure, no NomStore or ChainCache write,
// nothing published, and the same chunk imports once the fault clears.
func TestPipelineChainCachePrepareFailureIsLocalAndWritesNothing(t *testing.T) {
	alice, bob := makeKey(10), makeKey(11)
	funded := []testKey{alice, bob}
	// Heights 2..5: user sends and receives, each acknowledging its parent
	// momentum, so every block is a ChainCache prune target.
	chunk := buildSyntheticChain(t, 4, funded)

	nomEng := &snapshotReadFaultEngine{KVEngine: storage.NewMemEngine()}
	cacheEng := &snapshotReadFaultEngine{KVEngine: storage.NewMemEngine()}
	node := newTestNodeWithEngines(t, funded, nomEng, cacheEng)
	defer node.close()
	base := node.genesis.Identifier()

	listener := &lockProbingChainListener{mp: node.mp}
	node.mp.RegisterListener(listener)
	pipe := newFlushFailurePipeline(t, node)
	opts := pipeline.ImportOptions{NowUnix: uint64(node.clock.Now().Unix())}

	nomAttempts0, cacheAttempts0 := nomEng.commitAttempts.Load(), cacheEng.commitAttempts.Load()
	cacheEng.failReads.Store(true)
	res, err := pipe.ImportBatch(context.Background(), chunk, opts)
	cacheEng.failReads.Store(false)

	if cacheEng.readFaults.Load() == 0 {
		t.Fatalf("the ChainCache snapshot was never read (err = %v): the prepare fault did not fire", err)
	}
	if !errors.Is(err, chain.ErrLocalStateFailure) || !errors.Is(err, errInjectedCacheRead) {
		t.Fatalf("err = %v, want a local failure wrapping the ChainCache prepare read fault", err)
	}
	if errors.Is(err, chain.ErrCanonicalStateUncertain) {
		t.Fatalf("err = %v: a ChainCache failure before the NomStore commit reported as ErrCanonicalStateUncertain", err)
	}
	if n := nomEng.commitAttempts.Load() - nomAttempts0; n != 0 {
		t.Fatalf("%d NomStore batch commits attempted for a flush rejected while preparing the ChainCache batch, want 0", n)
	}
	if n := cacheEng.commitAttempts.Load() - cacheAttempts0; n != 0 {
		t.Fatalf("%d ChainCache batch commits attempted by a failed prepare, want 0", n)
	}
	if res.Imported != 0 || res.CoalescedCommits != 0 {
		t.Fatalf("res = %+v, want nothing imported", res)
	}
	for name, got := range map[string]types.HashHeight{
		"NomStore":        node.nomStore.Frontier(),
		"TimestampIndex":  node.mp.TimestampIndex().Identifier(),
		"DelegationIndex": node.mp.DelegationIndex().Identifier(),
		"SporkIndex":      node.mp.SporkIndex().Identifier(),
		"ChainCache":      {Hash: node.cc.Hash(), Height: node.cc.Height()},
	} {
		if got != base {
			t.Fatalf("%s identifier = %+v, want the pre-chunk frontier %+v", name, got, base)
		}
	}
	if leaked := listenerHeights(listener); len(leaked) != 0 {
		t.Fatalf("InsertMomentum fired for the rejected flush: %v", leaked)
	}

	// The failed prepare released the cache: the same chunk imports cleanly.
	res, err = pipe.ImportBatch(context.Background(), chunk, opts)
	tip := chunk[len(chunk)-1].Momentum.Identifier()
	if err != nil || res.Imported != len(chunk) || node.nomStore.Frontier() != tip {
		t.Fatalf("re-import: (res=%+v, err=%v) frontier %+v, want %d imported and %+v", res, err, node.nomStore.Frontier(), len(chunk), tip)
	}
	if got := (types.HashHeight{Hash: node.cc.Hash(), Height: node.cc.Height()}); got != tip {
		t.Fatalf("ChainCache frontier after re-import = %+v, want %+v", got, tip)
	}
}
