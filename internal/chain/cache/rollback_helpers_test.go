package cache

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

type sliceMomentumSource struct {
	hashes  []types.Hash
	patches []*storage.Patch
}

func (s *sliceMomentumSource) FrontierHeight() uint64 { return uint64(len(s.hashes)) }
func (s *sliceMomentumSource) HashAtHeight(h uint64) (types.Hash, error) {
	if h == 0 || h > uint64(len(s.hashes)) {
		return types.ZeroHash, storage.ErrNotFound
	}
	return s.hashes[h-1], nil
}
func (s *sliceMomentumSource) ForwardPatchAtHeight(h uint64) (*storage.Patch, error) {
	if h == 0 || h > uint64(len(s.patches)) {
		return nil, storage.ErrNotFound
	}
	return s.patches[h-1], nil
}

func TestChainCacheResetVerifyRollbackRangeAndInitContext(t *testing.T) {
	eng := storage.NewMemEngine()
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer func() { _ = cc.Close() }()

	// Populate 105 heights (exceeds RollbackCacheSize=100).
	src := &sliceMomentumSource{
		hashes:  make([]types.Hash, 105),
		patches: make([]*storage.Patch, 105),
	}
	for h := uint64(1); h <= 105; h++ {
		var hash types.Hash
		binary.BigEndian.PutUint64(hash[24:], h)
		p := storage.NewPatch()
		src.hashes[h-1] = hash
		src.patches[h-1] = p
		if err := cc.Add(h, hash, p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}

	// VerifyRollbackRange succeeds at height 5 (100 rollback steps) and fails at 4 (101 steps).
	if err := cc.VerifyRollbackRange(context.Background(), 5); err != nil {
		t.Fatalf("VerifyRollbackRange(5): %v", err)
	}
	if err := cc.VerifyRollbackRange(context.Background(), 4); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("VerifyRollbackRange(4) = %v, want ErrNotFound", err)
	}

	// Reset clears ChainCache cleanly to height 0.
	if err := cc.Reset(); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if cc.Height() != 0 || cc.Hash() != types.ZeroHash {
		t.Fatalf("after Reset: height=%d hash=%s, want (0, zero)", cc.Height(), cc.Hash())
	}

	// InitContext honors pre-canceled context before doing any backfill work.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if n, err := cc.InitContext(canceled, src); !errors.Is(err, context.Canceled) || n != 0 {
		t.Fatalf("InitContext(canceled) = (%d, %v), want (0, context.Canceled)", n, err)
	}
	if cc.Height() != 0 {
		t.Fatalf("canceled InitContext mutated height to %d", cc.Height())
	}

	// InitContext with active context backfills all 105 heights cleanly.
	n, err := cc.InitContext(context.Background(), src)
	if err != nil {
		t.Fatalf("InitContext: %v", err)
	}
	if n != 105 || cc.Height() != 105 || cc.Hash() != src.hashes[104] {
		t.Fatalf("InitContext result: backfilled=%d height=%d hash=%s", n, cc.Height(), cc.Hash())
	}

	if err := cc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := cc.Reset(); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("Reset after Close = %v, want ErrClosed", err)
	}
}

type cancelingMomentumSource struct {
	*sliceMomentumSource
	onForwardPatch func(height uint64)
}

func (s *cancelingMomentumSource) ForwardPatchAtHeight(h uint64) (*storage.Patch, error) {
	if s.onForwardPatch != nil {
		s.onForwardPatch(h)
	}
	return s.sliceMomentumSource.ForwardPatchAtHeight(h)
}

type compactCountingEngine struct {
	storage.KVEngine
	compacts int
}

func (e *compactCountingEngine) Compact(start, end []byte) error {
	e.compacts++
	return e.KVEngine.Compact(start, end)
}

func TestChainCacheInitContextCancelsBetweenChunksAndResumes(t *testing.T) {
	eng := storage.NewMemEngine()
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer func() { _ = cc.Close() }()

	const total = 257 // 1 full 256-height chunk + 1 height in chunk 2
	base := &sliceMomentumSource{
		hashes:  make([]types.Hash, total),
		patches: make([]*storage.Patch, total),
	}
	for h := uint64(1); h <= total; h++ {
		var hash types.Hash
		binary.BigEndian.PutUint64(hash[24:], h)
		base.hashes[h-1] = hash
		base.patches[h-1] = storage.NewPatch()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	src := &cancelingMomentumSource{
		sliceMomentumSource: base,
		onForwardPatch: func(h uint64) {
			if h == 1 {
				// Cancel during chunk 1 so chunk 1 (1..256) commits and chunk 2 (257) stops before starting.
				cancel()
			}
		},
	}

	n, err := cc.InitContext(ctx, src)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("InitContext err = %v, want context.Canceled", err)
	}
	if n != 256 || cc.Height() != 256 || cc.Hash() != base.hashes[255] {
		t.Fatalf("after between-chunk cancel: backfilled=%d height=%d hash=%s, want (256, 256, %s)",
			n, cc.Height(), cc.Hash(), base.hashes[255])
	}

	// Retrying with a live context must backfill ONLY height 257.
	n2, err := cc.InitContext(context.Background(), base)
	if err != nil {
		t.Fatalf("retry InitContext: %v", err)
	}
	if n2 != 1 || cc.Height() != 257 || cc.Hash() != base.hashes[256] {
		t.Fatalf("after retry: backfilled=%d height=%d hash=%s, want (1, 257, %s)",
			n2, cc.Height(), cc.Hash(), base.hashes[256])
	}
}

func TestChainCacheInitContextNoCompactSkipsEngineCompact(t *testing.T) {
	eng := &compactCountingEngine{KVEngine: storage.NewMemEngine()}
	cc, err := NewChainCache(eng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	defer func() { _ = cc.Close() }()

	src := &sliceMomentumSource{
		hashes:  make([]types.Hash, 10),
		patches: make([]*storage.Patch, 10),
	}
	for h := uint64(1); h <= 10; h++ {
		var hash types.Hash
		binary.BigEndian.PutUint64(hash[24:], h)
		src.hashes[h-1] = hash
		src.patches[h-1] = storage.NewPatch()
	}

	n, err := cc.InitContextNoCompact(context.Background(), src)
	if err != nil {
		t.Fatalf("InitContextNoCompact: %v", err)
	}
	if n != 10 || cc.Height() != 10 || eng.compacts != 0 {
		t.Fatalf("InitContextNoCompact: n=%d height=%d compacts=%d, want (10, 10, 0)", n, cc.Height(), eng.compacts)
	}

	if err := cc.Reset(); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	n2, err := cc.InitContext(context.Background(), src)
	if err != nil {
		t.Fatalf("InitContext: %v", err)
	}
	if n2 != 10 || eng.compacts != 1 {
		t.Fatalf("InitContext: n=%d compacts=%d, want (10, 1)", n2, eng.compacts)
	}
}
