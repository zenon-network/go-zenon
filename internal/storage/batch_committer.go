package storage

import (
	"bytes"
	"slices"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// -----------------------------------------------------------------------------
// Coalesced Multi-Height BatchCommitter (Stage-4 Sync Pipeline Group Commit)
// -----------------------------------------------------------------------------

type stagedHeight struct {
	height      uint64
	hash        types.Hash
	forwardDump []byte // serialized only when StoreForwardPatches == true
	rollback    *Patch
}

// BatchCommitter stages sequential heights (h+1 .. h+k) in memory and commits
// them in a single coalesced KVBatch, producing bit-identical frontier state,
// forward patches, rollback patches, metadata, and HotStateCache updates as
// committing each height individually via VersionedStore.Add.
type BatchCommitter struct {
	store         *VersionedStore
	baseView      *FrontierView
	startHeight   uint64
	startHash     types.Hash
	startSeq      uint64
	curHeight     uint64
	curHash       types.Hash
	staged        map[string]OverlayEntry
	heights       []stagedHeight
	lookupScratch []byte
	done          bool
}

// NewBatchCommitter begins a coalesced group commit anchored at the store's
// current frontier height and commit epoch. Callers must invoke Commit() or
// Abort() to release the anchored FrontierView snapshot.
func (s *VersionedStore) NewBatchCommitter() (*BatchCommitter, error) {
	view := s.AcquireView()
	if view == nil {
		return nil, ErrClosed
	}
	return &BatchCommitter{
		store:         s,
		baseView:      view,
		startHeight:   view.Height,
		startHash:     view.Hash,
		startSeq:      view.epoch,
		curHeight:     view.Height,
		curHash:       view.Hash,
		staged:        make(map[string]OverlayEntry, 64),
		lookupScratch: make([]byte, 0, 128),
	}, nil
}

// Len returns the number of heights currently staged in the batch.
func (bc *BatchCommitter) Len() int {
	return len(bc.heights)
}

// CurrentHeight returns the latest staged height (or startHeight if empty).
func (bc *BatchCommitter) CurrentHeight() uint64 {
	return bc.curHeight
}

// IsClosed reports whether bc can no longer be staged into or committed: it
// is nil, or Commit or Abort has already run and released the anchored
// snapshot.
func (bc *BatchCommitter) IsClosed() bool {
	return bc == nil || bc.done
}

// Base returns the (Hash, Height) of the committed frontier bc was anchored on
// by NewBatchCommitter, i.e. the parent of the first staged height. The anchor
// is fixed for bc's lifetime, so it is still the original anchor (not the new
// frontier) after Commit or Abort. A nil bc returns types.ZeroHashHeight.
func (bc *BatchCommitter) Base() types.HashHeight {
	if bc == nil {
		return types.ZeroHashHeight
	}
	return types.HashHeight{Hash: bc.startHash, Height: bc.startHeight}
}

// StagedIdentifiers returns the (Hash, Height) of every staged height in
// staging order, i.e. exactly the per-height hash metadata Commit would write.
// The slice is freshly allocated on each call, so callers may mutate it
// without affecting bc. It returns nil when nothing is staged, when bc is nil,
// or when bc is closed (Commit and Abort discard the staged heights).
func (bc *BatchCommitter) StagedIdentifiers() []types.HashHeight {
	if bc == nil || bc.done || len(bc.heights) == 0 {
		return nil
	}
	ids := make([]types.HashHeight, len(bc.heights))
	for i := range bc.heights {
		ids[i] = types.HashHeight{Hash: bc.heights[i].hash, Height: bc.heights[i].height}
	}
	return ids
}

// AnchoredOn reports whether bc is open and was anchored on exactly the
// committed frontier publication that view captures: the same VersionedStore,
// the same commit epoch (mutationSeq), and the same (Hash, Height). This is
// the precondition Commit itself enforces against the live store, so a caller
// holding a freshly acquired view (store.AcquireView()) can check it before
// doing any work that depends on Commit succeeding.
//
// Matching (Hash, Height) alone is not enough. A committer created on a
// different store at the same (Hash, Height) would commit to that other store,
// and a Pop followed by re-adding the identical momentum restores (Hash,
// Height) while bumping the epoch, so Commit would reject the committer. Every
// frontier publication on a store bumps its epoch, so a fresh view has the
// same epoch as bc's base only when nothing has been published since bc was
// anchored. A nil view, a nil bc, or a closed bc never matches.
func (bc *BatchCommitter) AnchoredOn(view *FrontierView) bool {
	if bc == nil || bc.done || view == nil {
		return false
	}
	return view.store == bc.store &&
		view.epoch == bc.startSeq &&
		view.Height == bc.startHeight &&
		view.Hash == bc.startHash
}

// BaseView returns the immutable MVCC FrontierView snapshot anchored when this
// BatchCommitter was created (nil after Commit/Abort). Callers MUST NOT call
// Release on the returned view (owned by BatchCommitter).
func (bc *BatchCommitter) BaseView() *FrontierView {
	if bc.done {
		return nil
	}
	return bc.baseView
}

func (bc *BatchCommitter) getFromBaseInto(logicalKey []byte) ([]byte, bool, error) {
	if bc.store.opts.HotCache != nil {
		if seq1 := bc.store.mutationSeq.Load(); seq1 == bc.startSeq && seq1&1 == 0 {
			if val, ok := bc.store.opts.HotCache.GetInto(logicalKey, bc.lookupScratch); ok {
				if bc.store.mutationSeq.Load() == bc.startSeq {
					bc.lookupScratch = val
					return val, true, nil
				}
			}
		}
	}
	val, ok, err := bc.baseView.GetInto(logicalKey, bc.lookupScratch)
	if err != nil || !ok {
		return nil, ok, err
	}
	bc.lookupScratch = val
	return val, true, nil
}

// Get reads logicalKey from the cumulative staged state, falling back to the
// store's HotStateCache (only when mutationSeq matches startSeq before and
// after the lookup, preventing mid-commit or Pop+Add ABA dirty reads) and then
// to the immutable anchored base FrontierView snapshot.
func (bc *BatchCommitter) Get(logicalKey []byte) ([]byte, bool, error) {
	if bc.done {
		return nil, false, ErrClosed
	}
	if entry, ok := bc.staged[string(logicalKey)]; ok {
		if entry.Deleted {
			return nil, false, nil
		}
		return cloneBytes(entry.Value), true, nil
	}
	val, ok, err := bc.getFromBaseInto(logicalKey)
	if err != nil || !ok {
		return nil, ok, err
	}
	return cloneBytes(val), true, nil
}

// Stage appends height == CurrentHeight()+1 with its forward patch, computing
// its exact per-height inverse rollback patch against cumulative staged state.
// Safe if the caller mutates patch after Stage returns.
func (bc *BatchCommitter) Stage(height uint64, hash types.Hash, patch *Patch) error {
	return bc.stageInternal(height, hash, patch, false)
}

// StageOwned appends height == CurrentHeight()+1 when the caller transfers
// read-only ownership of patch (will not mutate patch before Commit/Abort),
// avoiding redundant value cloning into the cumulative staged map.
func (bc *BatchCommitter) StageOwned(height uint64, hash types.Hash, patch *Patch) error {
	return bc.stageInternal(height, hash, patch, true)
}

func (bc *BatchCommitter) stageInternal(height uint64, hash types.Hash, patch *Patch, owned bool) error {
	if bc.done {
		return ErrClosed
	}
	if height != bc.curHeight+1 {
		return ErrHeightMismatch
	}
	if patch == nil {
		patch = NewPatch()
	}

	entries := patch.rawEntries()
	rollback := NewPatchWithCap(len(entries))
	knownNew := bc.store.opts.KnownNewKey
	for _, e := range entries {
		if bc.store.isEffectiveDelete(e) {
			if entry, inStaged := bc.staged[string(e.Key)]; inStaged {
				if !entry.Deleted {
					rollback.Put(e.Key, entry.Value)
				}
				continue
			}
			oldVal, existed, err := bc.getFromBaseInto(e.Key)
			if err != nil {
				return err
			}
			if existed {
				rollback.Put(e.Key, oldVal)
			}
			continue
		}
		if entry, inStaged := bc.staged[string(e.Key)]; inStaged {
			if entry.Deleted {
				rollback.Delete(e.Key)
			} else {
				rollback.Put(e.Key, entry.Value)
			}
			continue
		}
		if knownNew != nil && knownNew(e.Key) {
			rollback.Delete(e.Key)
			continue
		}
		oldVal, existed, err := bc.getFromBaseInto(e.Key)
		if err != nil {
			return err
		}
		if existed {
			rollback.Put(e.Key, oldVal)
		} else {
			rollback.Delete(e.Key)
		}
	}

	// Update cumulative staged frontier map after computing rollback.
	for _, e := range entries {
		kStr := string(e.Key)
		if bc.store.isEffectiveDelete(e) {
			bc.staged[kStr] = OverlayEntry{Value: nil, Deleted: true}
		} else if owned {
			bc.staged[kStr] = OverlayEntry{Value: e.Value, Deleted: false}
		} else {
			bc.staged[kStr] = OverlayEntry{Value: cloneBytes(e.Value), Deleted: false}
		}
	}

	var fwdDump []byte
	if bc.store.opts.StoreForwardPatches {
		fwdDump = patch.Dump()
	}
	bc.heights = append(bc.heights, stagedHeight{
		height:      height,
		hash:        hash,
		forwardDump: fwdDump,
		rollback:    rollback,
	})
	bc.curHeight = height
	bc.curHash = hash
	return nil
}

// Commit writes all staged frontier mutations, per-height forward/rollback
// patches, and metadata in one coalesced KVBatch, updates HotStateCache, and
// publishes the final FrontierView atomically. Always releases the base view.
func (bc *BatchCommitter) Commit() error {
	if bc.done {
		return ErrClosed
	}
	defer bc.Abort()

	if len(bc.heights) == 0 {
		return nil
	}

	s := bc.store
	s.beginWriter()
	defer s.endWriter()

	s.commitMu.Lock()
	defer s.commitMu.Unlock()

	if s.closed {
		return ErrClosed
	}
	if s.height != bc.startHeight || s.hash != bc.startHash || s.mutationSeq.Load() != bc.startSeq {
		return ErrHeightMismatch
	}

	// Sort coalesced frontier keys canonically for deterministic batch writes.
	coalesced := make([]PatchEntry, 0, len(bc.staged))
	for k, e := range bc.staged {
		pe := PatchEntry{
			Key:     []byte(k),
			Deleted: e.Deleted,
		}
		if !e.Deleted {
			pe.Value = e.Value
		}
		coalesced = append(coalesced, pe)
	}
	slices.SortFunc(coalesced, func(a, b PatchEntry) int {
		return bytes.Compare(a.Key, b.Key)
	})
	coalescedPatch := newPreorderedPatch(coalesced)

	batch := s.engine.NewBatch()
	defer batch.Close()

	if err := s.applyFrontierPatch(batch, coalescedPatch); err != nil {
		return err
	}

	for i := range bc.heights {
		sh := &bc.heights[i]
		if s.opts.StoreForwardPatches {
			if err := batch.Set(s.heightKeyLocked(PrefixPatch, sh.height), sh.forwardDump); err != nil {
				return err
			}
		}
		if err := batch.Set(s.heightKeyLocked(PrefixRollback, sh.height), sh.rollback.Dump()); err != nil {
			return err
		}
		if err := batch.Set(s.hashMetaKeyLocked(sh.height), sh.hash[:]); err != nil {
			return err
		}
		if err := s.pruneRollbackMetadata(batch, sh.height); err != nil {
			return err
		}
	}

	if err := batch.Set(metaFrontierKey, s.hashHeightBytesLocked(bc.curHash, bc.curHeight)); err != nil {
		return err
	}

	if err := batch.Commit(s.opts.SyncWrites); err != nil {
		return err
	}

	// Release bc.baseView before publishing the new frontier so publishViewLocked
	// retires and closes the superseded snapshot synchronously (ensuring
	// Snapshots.Count == 1 immediately when Commit returns on an idle store).
	if bc.baseView != nil {
		bc.baseView.Release()
		bc.baseView = nil
	}

	nextEpoch := s.beginHotMutation()
	s.applyHotCachePatch(coalescedPatch)
	s.publishViewLocked(bc.curHeight, bc.curHash, nextEpoch)
	s.endHotMutation(nextEpoch)
	return nil
}

// Abort discards any uncommitted staged heights and releases the anchored view.
// Safe to call multiple times (including after Commit).
func (bc *BatchCommitter) Abort() {
	if bc.done {
		return
	}
	bc.done = true
	if bc.baseView != nil {
		bc.baseView.releaseDirect()
		bc.baseView = nil
	}
	clear(bc.staged)
	bc.staged = nil
	bc.heights = nil
}
