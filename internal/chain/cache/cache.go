package cache

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	backfillBatchChunkSize = 256
	maxLastPlasmaEntries   = 16384 // strictly bounds in-RAM dedup map (< ~1.5 MiB)
)

// seekBufPool recycles 64-byte seek buffers so reverse seeks in findValueView
// never heap-escape through KVIterator.SeekLT.
var seekBufPool = sync.Pool{
	New: func() any {
		return new([64]byte)
	},
}

// AccountAck identifies an account whose historical ChainCache entries
// <= AckHeight can be pruned (preserving the newest baseline <= AckHeight)
// atomically inside a momentum's cache patch.
type AccountAck struct {
	Address   types.Address
	AckHeight uint64
}

// MomentumSource supplies canonical nom momentum metadata and forward patches
// during ChainCache startup Init backfill and divergence recovery.
type MomentumSource interface {
	FrontierHeight() uint64
	HashAtHeight(height uint64) (types.Hash, error)
	ForwardPatchAtHeight(height uint64) (*storage.Patch, error)
}

// PruneTargetSource is an optional extension interface that a MomentumSource
// may implement to supply per-momentum AccountAck prune targets during Init
// backfill.
type PruneTargetSource interface {
	PruneTargetsAtHeight(height uint64) ([]AccountAck, error)
}

// ChainCache maintains height-versioned historical lookups for beneficiary
// fused QSR ([0x03, 0x00]), account cumulative ChainPlasma ([0x03, 0x01]), and
// spork state ([0x04, 0x00]) over a storage.VersionedStore with RollbackLimit=100
// and PreserveEmptyValues=true (spec/03 §4.2, spec/04 §3.2).
//
// Concurrency model (OWNERSHIP.tsv):
//   - Mutations (Init, Add, AddWithPrunes, AddCoalescedBatch, Pop, PopTo,
//     PruneAccountCache, Close) serialize on mu. PrepareCoalescedBatch keeps mu
//     held until the returned batch is committed or aborted.
//   - Readers (GetBeneficiaryFusedQsr, GetChainPlasma, GetSporkRaw, GetAllSporksRaw,
//     Height, Hash, HashAt) acquire lock-free MVCC FrontierViews without taking mu.
type ChainCache struct {
	engine     storage.KVEngine
	store      *storage.VersionedStore
	mu         sync.Mutex
	closed     bool
	lastPlasma map[types.Address][]byte // bounded latest ChainPlasma minimal bytes at committed frontier
}

// NewChainCache opens or initializes a ChainCache backed by engine.
func NewChainCache(engine storage.KVEngine) (*ChainCache, error) {
	if engine == nil {
		return nil, ErrNilEngine
	}
	store, err := storage.NewVersionedStore(engine, storage.VersionedOptions{
		FullDelete:          true,
		PreserveEmptyValues: true,
		StoreForwardPatches: false,
		RollbackLimit:       RollbackCacheSize,
	})
	if err != nil {
		return nil, err
	}
	return &ChainCache{
		engine:     engine,
		store:      store,
		lastPlasma: make(map[types.Address][]byte, 256),
	}, nil
}

// Height returns the current committed cache frontier height.
func (c *ChainCache) Height() uint64 {
	return c.store.Height()
}

// Hash returns the current committed cache frontier hash.
func (c *ChainCache) Hash() types.Hash {
	return c.store.Frontier().Hash
}

// HashAt returns the hash retained by ChainCache at height (within RollbackCacheSize
// of the frontier; returns types.ZeroHash for height 0).
func (c *ChainCache) HashAt(height uint64) (types.Hash, error) {
	return c.store.HashAtHeight(height)
}

// CoalescedCacheStep holds a sequential momentum height, hash, forward nom
// MomentumStore patch, and optional per-momentum account prune targets to
// extract and stage inside PrepareCoalescedBatch / AddCoalescedBatch.
type CoalescedCacheStep struct {
	Height       uint64
	Hash         types.Hash
	Patch        *storage.Patch
	PruneTargets []AccountAck
}

func cloneMinimal(src []byte) []byte {
	if len(src) == 0 {
		return []byte{}
	}
	cp := make([]byte, len(src))
	copy(cp, src)
	return cp
}

func (c *ChainCache) recordCommittedPlasmaLocked(updates map[types.Address][]byte) {
	if len(updates) == 0 {
		return
	}
	if len(c.lastPlasma)+len(updates) > maxLastPlasmaEntries {
		clear(c.lastPlasma)
	}
	for addr, val := range updates {
		c.lastPlasma[addr] = val
	}
}

func (c *ChainCache) lookupLatestPlasmaLocked(
	view *storage.FrontierView,
	batchOverlay map[types.Address][]byte,
	addr types.Address,
) ([]byte, bool, error) {
	if batchOverlay != nil {
		if v, ok := batchOverlay[addr]; ok {
			return v, true, nil
		}
	}
	if v, ok := c.lastPlasma[addr]; ok {
		return v, true, nil
	}
	pref := ChainPlasmaPrefix(addr)
	val, found, err := findValue(view, pref[:], math.MaxUint64)
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	return val, true, nil
}

// deduplicatePruneTargets collapses duplicate addresses to their maximum AckHeight.
func deduplicatePruneTargets(prunes []AccountAck) map[types.Address]uint64 {
	if len(prunes) == 0 {
		return nil
	}
	m := make(map[types.Address]uint64, len(prunes))
	for _, p := range prunes {
		if p.AckHeight == 0 {
			continue
		}
		if prev, ok := m[p.Address]; !ok || p.AckHeight > prev {
			m[p.Address] = p.AckHeight
		}
	}
	return m
}

// appendInlinePrunes appends baseline-preserving Delete mutations for all
// obsolete historical keys <= ackHeight under prefix into cachePatch.
// Because these deletes land inside height's forward cachePatch, VersionedStore
// automatically records their exact Put(key, oldVal) inverse in height's [0x77]
// rollback patch.
func appendInlinePrunes(
	view *storage.FrontierView,
	batchHeights map[[22]byte]map[uint64]bool,
	prefix [22]byte,
	ackHeight uint64,
	cachePatch *storage.Patch,
) error {
	it, err := view.NewPrefixIter(prefix[:])
	if err != nil {
		return err
	}

	wantLen := len(prefix) + 8
	var heights []uint64
	seen := make(map[uint64]struct{}, 4)

	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != wantLen {
			continue
		}
		h := binary.BigEndian.Uint64(k[len(prefix):])
		if h > ackHeight {
			break
		}
		if batchHeights != nil {
			if st, hasSt := batchHeights[prefix]; hasSt {
				if alive, touched := st[h]; touched && !alive {
					continue
				}
			}
		}
		heights = append(heights, h)
		seen[h] = struct{}{}
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return iterErr
	}
	if closeErr != nil {
		return closeErr
	}

	if batchHeights != nil {
		if st, hasSt := batchHeights[prefix]; hasSt {
			for h, alive := range st {
				if !alive || h > ackHeight {
					continue
				}
				if _, already := seen[h]; !already {
					heights = append(heights, h)
					seen[h] = struct{}{}
				}
			}
		}
	}

	if len(heights) <= 1 {
		return nil
	}
	slices.Sort(heights)

	var keyBuf [cacheKeyLenAccountHeight]byte
	copy(keyBuf[:22], prefix[:])
	for i := 0; i < len(heights)-1; i++ {
		h := heights[i]
		binary.BigEndian.PutUint64(keyBuf[22:30], h)
		cachePatch.Delete(keyBuf[:])
		if batchHeights != nil {
			st := batchHeights[prefix]
			if st == nil {
				st = make(map[uint64]bool, 4)
				batchHeights[prefix] = st
			}
			st[h] = false
		}
	}
	return nil
}

// Add extracts cache mutations from nomPatch at height == Height()+1 (skipping
// unchanged ChainPlasma rows) and commits them atomically to VersionedStore.
func (c *ChainCache) Add(height uint64, hash types.Hash, nomPatch *storage.Patch) error {
	return c.AddWithPrunes(height, hash, nomPatch, nil)
}

// AddWithPrunes extracts cache mutations from nomPatch at height == Height()+1,
// folds baseline-preserving prune deletes for prunes directly into the same
// momentum's cache patch (so height's [0x77] rollback patch automatically
// restores pruned keys on Pop/PopTo), and commits atomically.
func (c *ChainCache) AddWithPrunes(height uint64, hash types.Hash, nomPatch *storage.Patch, prunes []AccountAck) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return storage.ErrClosed
	}
	if height != c.store.Height()+1 {
		return storage.ErrHeightMismatch
	}

	view := c.store.AcquireView()
	if view == nil {
		return storage.ErrClosed
	}
	defer view.Release()

	var plasmaUpdates map[types.Address][]byte
	var stepHeights map[[22]byte]map[uint64]bool
	dedupPrunes := deduplicatePruneTargets(prunes)
	if len(dedupPrunes) > 0 {
		stepHeights = make(map[[22]byte]map[uint64]bool, 4)
	}

	cachePatch, err := extractPatch(
		height,
		nomPatch,
		func(addr types.Address) ([]byte, bool, error) {
			return c.lookupLatestPlasmaLocked(view, nil, addr)
		},
		func(addr types.Address, minimal []byte) {
			if plasmaUpdates == nil {
				plasmaUpdates = make(map[types.Address][]byte, 4)
			}
			plasmaUpdates[addr] = cloneMinimal(minimal)
		},
		func(pref [22]byte, h uint64) {
			if stepHeights == nil {
				return
			}
			st := stepHeights[pref]
			if st == nil {
				st = make(map[uint64]bool, 2)
				stepHeights[pref] = st
			}
			st[h] = true
		},
	)
	if err != nil {
		return err
	}

	for addr, ackH := range dedupPrunes {
		if err := appendInlinePrunes(view, stepHeights, BeneficiaryQsrPrefix(addr), ackH, cachePatch); err != nil {
			return err
		}
		if err := appendInlinePrunes(view, stepHeights, ChainPlasmaPrefix(addr), ackH, cachePatch); err != nil {
			return err
		}
	}

	if err := c.store.Add(height, hash, cachePatch); err != nil {
		return err
	}
	c.recordCommittedPlasmaLocked(plasmaUpdates)
	return nil
}

// AddCoalescedBatch extracts cache mutations (and any per-step PruneTargets)
// for each sequential step in order and commits all steps to VersionedStore in
// a single coalesced KVBatch. It is PrepareCoalescedBatch followed immediately
// by Commit.
func (c *ChainCache) AddCoalescedBatch(steps []CoalescedCacheStep) error {
	p, err := c.PrepareCoalescedBatch(steps)
	if err != nil {
		return err
	}
	return p.Commit()
}

// PreparedCoalescedBatch is a coalesced ChainCache batch that
// PrepareCoalescedBatch has fully extracted, validated and staged in private
// memory, but not written. Until Commit, the cache is exactly as it was: no
// engine write, no published frontier, nothing a reader can observe, and no
// rollback patch or hash metadata pruned from the RollbackCacheSize window.
//
// A prepared batch holds the cache's mutation lock, so no other mutation
// (Add, Pop, PopTo, PruneAccountCache, Init, Close) can run until it is
// released by exactly one Commit or Abort. Lock-free readers are not blocked.
// It is not safe for concurrent use.
type PreparedCoalescedBatch struct {
	c      *ChainCache // nil for an empty batch (no lock held, nothing staged)
	bc     *storage.BatchCommitter
	plasma map[types.Address][]byte
	done   bool
}

// PrepareCoalescedBatch runs every deterministic part of AddCoalescedBatch for
// steps against the current cache frontier: the height sequence check, nom
// patch extraction and value validation, unchanged-ChainPlasma dedup, inline
// prune computation, and per-height rollback staging. It writes nothing. Any
// failure returns an error and leaves the cache untouched and unlocked.
//
// On success the caller must call Commit or Abort on the result exactly once.
// Commit can then fail only on the engine write itself, because the cache
// cannot move between Prepare and Commit.
func (c *ChainCache) PrepareCoalescedBatch(steps []CoalescedCacheStep) (*PreparedCoalescedBatch, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, storage.ErrClosed
	}
	if len(steps) == 0 {
		c.mu.Unlock()
		return &PreparedCoalescedBatch{}, nil
	}
	p, err := c.stageCoalescedBatchLocked(steps)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	return p, nil // c.mu stays held until p.Commit or p.Abort
}

// stageCoalescedBatchLocked stages steps into a BatchCommitter anchored on the
// current frontier without committing it. Caller holds c.mu.
func (c *ChainCache) stageCoalescedBatchLocked(steps []CoalescedCacheStep) (*PreparedCoalescedBatch, error) {
	bc, err := c.store.NewBatchCommitter()
	if err != nil {
		return nil, err
	}
	staged := false
	defer func() {
		if !staged {
			bc.Abort()
		}
	}()

	baseView := bc.BaseView()
	batchPlasma := make(map[types.Address][]byte, 16)
	hasAnyPrunes := false
	for i := range steps {
		if len(steps[i].PruneTargets) > 0 {
			hasAnyPrunes = true
			break
		}
	}
	var batchHeights map[[22]byte]map[uint64]bool
	if hasAnyPrunes {
		batchHeights = make(map[[22]byte]map[uint64]bool, 32)
	}

	for _, step := range steps {
		if step.Height != bc.CurrentHeight()+1 {
			return nil, storage.ErrHeightMismatch
		}
		cachePatch, err := extractPatch(
			step.Height,
			step.Patch,
			func(addr types.Address) ([]byte, bool, error) {
				return c.lookupLatestPlasmaLocked(baseView, batchPlasma, addr)
			},
			func(addr types.Address, minimal []byte) {
				batchPlasma[addr] = cloneMinimal(minimal)
			},
			func(pref [22]byte, h uint64) {
				if batchHeights == nil {
					return
				}
				st := batchHeights[pref]
				if st == nil {
					st = make(map[uint64]bool, 4)
					batchHeights[pref] = st
				}
				st[h] = true
			},
		)
		if err != nil {
			return nil, err
		}
		if len(step.PruneTargets) > 0 {
			for addr, ackH := range deduplicatePruneTargets(step.PruneTargets) {
				if err := appendInlinePrunes(baseView, batchHeights, BeneficiaryQsrPrefix(addr), ackH, cachePatch); err != nil {
					return nil, err
				}
				if err := appendInlinePrunes(baseView, batchHeights, ChainPlasmaPrefix(addr), ackH, cachePatch); err != nil {
					return nil, err
				}
			}
		}
		if err := bc.StageOwned(step.Height, step.Hash, cachePatch); err != nil {
			return nil, err
		}
	}
	staged = true
	return &PreparedCoalescedBatch{c: c, bc: bc, plasma: batchPlasma}, nil
}

// Len returns the number of heights staged in p (0 once committed or aborted).
func (p *PreparedCoalescedBatch) Len() int {
	if p == nil || p.done || p.bc == nil {
		return 0
	}
	return p.bc.Len()
}

// Commit writes the prepared batch in a single coalesced KVBatch, publishes
// the new cache frontier, and releases the cache's mutation lock. Everything
// deterministic was resolved by PrepareCoalescedBatch, so an error here is an
// engine write failure and the cache is left at its pre-batch frontier. p is
// consumed either way. Commit on a nil or empty batch is a no-op, and on a
// batch that was already committed or aborted it returns storage.ErrClosed.
func (p *PreparedCoalescedBatch) Commit() error {
	if p == nil {
		return nil
	}
	if p.done {
		return storage.ErrClosed
	}
	p.done = true
	c := p.c
	if c == nil {
		return nil
	}
	defer c.mu.Unlock()
	if err := p.bc.Commit(); err != nil {
		return err
	}
	c.recordCommittedPlasmaLocked(p.plasma)
	return nil
}

// Abort discards the prepared batch and releases the cache's mutation lock.
// The cache is exactly as it was before PrepareCoalescedBatch. Safe on a nil
// batch and after Commit or Abort (no-op).
func (p *PreparedCoalescedBatch) Abort() {
	if p == nil || p.done {
		return
	}
	p.done = true
	if p.c == nil {
		return
	}
	p.bc.Abort()
	p.c.mu.Unlock()
}

// Pop reverts the cache frontier by one momentum height.
func (c *ChainCache) Pop() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return storage.ErrClosed
	}
	if err := c.store.Pop(); err != nil {
		return err
	}
	clear(c.lastPlasma)
	return nil
}

// PopTo reverts the cache frontier down to targetHeight atomically.
func (c *ChainCache) PopTo(targetHeight uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return storage.ErrClosed
	}
	if err := c.store.PopTo(targetHeight); err != nil {
		return err
	}
	clear(c.lastPlasma)
	return nil
}

// VerifyRollbackRange checks without mutating state whether ChainCache holds
// all rollback patches and height-hash metadata needed to pop to targetHeight.
func (c *ChainCache) VerifyRollbackRange(ctx context.Context, targetHeight uint64) error {
	return c.store.VerifyRollbackRange(ctx, targetHeight)
}

// Reset wipes all persisted ChainCache state back to height 0 and clears the
// in-RAM plasma dedup map so the cache can be cleanly rebuilt on demand or at
// next startup.
func (c *ChainCache) Reset() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return storage.ErrClosed
	}
	if err := c.store.ResetAll(); err != nil {
		return err
	}
	clear(c.lastPlasma)
	return nil
}

// Close releases the ChainCache's VersionedStore frontier view reference
// (idempotent; does not close the caller-owned KVEngine).
func (c *ChainCache) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	clear(c.lastPlasma)
	return c.store.Close()
}

// findValueView reverse-searches keys under prefix for the newest entry whose
// trailing big-endian uint64 height is <= targetHeight, passing the raw value
// slice directly to fn before closing the iterator (zero value copy, zero
// seek-buffer heap escape). Never returns an entry with height > targetHeight.
func findValueView(view *storage.FrontierView, prefix []byte, targetHeight uint64, fn func(val []byte) error) (bool, error) {
	it, err := view.NewPrefixIter(prefix)
	if err != nil {
		return false, err
	}
	defer it.Close()

	var ok bool
	if targetHeight == math.MaxUint64 {
		ok = it.Last()
	} else {
		sb := seekBufPool.Get().(*[64]byte)
		seekKey := append(sb[:0], prefix...)
		var hBuf [8]byte
		binary.BigEndian.PutUint64(hBuf[:], targetHeight+1)
		seekKey = append(seekKey, hBuf[:]...)
		ok = it.SeekLT(seekKey)
		seekBufPool.Put(sb)
	}

	wantLen := len(prefix) + 8
	for ; ok; ok = it.Prev() {
		k := it.Key()
		if len(k) != wantLen {
			continue
		}
		h := binary.BigEndian.Uint64(k[len(prefix):])
		if h <= targetHeight {
			if err := fn(it.Value()); err != nil {
				return true, err
			}
			return true, nil
		}
	}

	if err := it.Error(); err != nil {
		return false, err
	}
	return false, nil
}

// findValue reverse-searches keys under prefix for the newest entry whose
// trailing big-endian uint64 height is <= targetHeight, returning an owned copy.
func findValue(view *storage.FrontierView, prefix []byte, targetHeight uint64) ([]byte, bool, error) {
	var out []byte
	found, err := findValueView(view, prefix, targetHeight, func(v []byte) error {
		if len(v) == 0 {
			out = []byte{}
			return nil
		}
		out = make([]byte, len(v))
		copy(out, v)
		return nil
	})
	if err != nil || !found {
		return nil, false, err
	}
	return out, true, nil
}

// GetBeneficiaryFusedQsr returns the fused QSR amount for beneficiary addr at
// targetHeight (returning 0 if absent or if a zero-balance delete marker applies).
func (c *ChainCache) GetBeneficiaryFusedQsr(addr types.Address, height uint64) (common.Uint256, error) {
	view := c.store.AcquireView()
	if view == nil {
		return common.ZeroUint256(), storage.ErrClosed
	}
	defer view.Release()

	pref := BeneficiaryQsrPrefix(addr)
	var out common.Uint256
	found, err := findValueView(view, pref[:], height, func(v []byte) error {
		if len(v) == 0 {
			return nil
		}
		parsed, pErr := common.FromBytes(v)
		if pErr != nil {
			return pErr
		}
		out = parsed
		return nil
	})
	if err != nil || !found {
		return common.ZeroUint256(), err
	}
	return out, nil
}

// GetChainPlasma returns the cumulative ChainPlasma spent by addr at height
// (returning 0 if absent or if an empty-slice zero-marker applies).
func (c *ChainCache) GetChainPlasma(addr types.Address, height uint64) (common.Uint256, error) {
	view := c.store.AcquireView()
	if view == nil {
		return common.ZeroUint256(), storage.ErrClosed
	}
	defer view.Release()

	pref := ChainPlasmaPrefix(addr)
	var out common.Uint256
	found, err := findValueView(view, pref[:], height, func(v []byte) error {
		if len(v) == 0 {
			return nil
		}
		parsed, pErr := common.FromBytes(v)
		if pErr != nil {
			return pErr
		}
		out = parsed
		return nil
	})
	if err != nil || !found {
		return common.ZeroUint256(), err
	}
	return out, nil
}

// GetSporkRaw returns the ABI-packed SporkInfo bytes for spork id at height,
// reporting (nil, false, nil) if absent or overridden by a delete marker.
func (c *ChainCache) GetSporkRaw(id types.Hash, height uint64) ([]byte, bool, error) {
	view := c.store.AcquireView()
	if view == nil {
		return nil, false, storage.ErrClosed
	}
	defer view.Release()

	pref := SporkPrefix(id)
	val, found, err := findValue(view, pref[:], height)
	if err != nil || !found || len(val) == 0 {
		return nil, false, err
	}
	return val, true, nil
}

// GetAllSporksRaw returns the latest non-deleted raw SporkInfo bytes at or
// before height for every spork present in the cache.
func (c *ChainCache) GetAllSporksRaw(height uint64) (map[types.Hash][]byte, error) {
	view := c.store.AcquireView()
	if view == nil {
		return nil, storage.ErrClosed
	}
	defer view.Release()

	it, err := view.NewPrefixIter(PrefixSpork[:])
	if err != nil {
		return nil, err
	}
	defer it.Close()

	out := make(map[types.Hash][]byte)
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != cacheKeyLenSporkHeight {
			continue
		}
		h := binary.BigEndian.Uint64(k[2+types.HashSize:])
		if h > height {
			continue
		}
		var id types.Hash
		copy(id[:], k[2:2+types.HashSize])
		v := it.Value()
		if len(v) == 0 {
			delete(out, id)
		} else {
			cp := make([]byte, len(v))
			copy(cp, v)
			out[id] = cp
		}
	}
	if err := it.Error(); err != nil {
		return nil, err
	}
	return out, nil
}

// collectPruneEntries scans keys <= ackHeight under prefix and returns the
// obsolete entries strictly preserving the single newest baseline entry
// <= ackHeight (found[:len(found)-1]).
func collectPruneEntries(view *storage.FrontierView, prefix []byte, ackHeight uint64, dst []storage.PruneFrontierEntry) ([]storage.PruneFrontierEntry, error) {
	it, err := view.NewPrefixIter(prefix)
	if err != nil {
		return dst, err
	}

	type rawHeightEntry struct {
		key    []byte
		val    []byte
		height uint64
	}
	wantLen := len(prefix) + 8
	var found []rawHeightEntry
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != wantLen {
			continue
		}
		h := binary.BigEndian.Uint64(k[len(prefix):])
		if h > ackHeight {
			break
		}
		kc := make([]byte, len(k))
		copy(kc, k)
		v := it.Value()
		vc := make([]byte, len(v))
		copy(vc, v)
		found = append(found, rawHeightEntry{key: kc, val: vc, height: h})
	}
	iterErr := it.Error()
	closeErr := it.Close()

	if iterErr != nil {
		return dst, iterErr
	}
	if closeErr != nil {
		return dst, closeErr
	}
	pruneCount := len(found) - 1
	if pruneCount <= 0 {
		return dst, nil
	}

	for i := 0; i < pruneCount; i++ {
		dst = append(dst, storage.PruneFrontierEntry{
			Key:   found[i].key,
			Value: found[i].val,
		})
	}
	return dst, nil
}

// PruneAccountCache prunes redundant historical entries <= ackHeight for addr
// across both BeneficiaryFusedQsr ([0x03, 0x00]) and ChainPlasma ([0x03, 0x01])
// in a single atomic batch while strictly preserving each prefix's newest
// baseline entry <= ackHeight and anchoring restoration into the current
// frontier height's [0x77] rollback patch so Pop / PopTo restores pruned rows.
func (c *ChainCache) PruneAccountCache(addr types.Address, ackHeight uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return storage.ErrClosed
	}

	view := c.store.AcquireView()
	if view == nil {
		return storage.ErrClosed
	}

	var pruneEntries []storage.PruneFrontierEntry
	qsrPref := BeneficiaryQsrPrefix(addr)
	var err error
	pruneEntries, err = collectPruneEntries(view, qsrPref[:], ackHeight, pruneEntries)
	if err != nil {
		view.Release()
		return err
	}
	plasmaPref := ChainPlasmaPrefix(addr)
	pruneEntries, err = collectPruneEntries(view, plasmaPref[:], ackHeight, pruneEntries)
	view.Release()
	if err != nil {
		return err
	}
	if len(pruneEntries) == 0 {
		return nil
	}
	return c.store.PruneFrontierKeysWithUndo(pruneEntries)
}

// Init reconciles ChainCache against src at startup (spec/04 §3.2):
//  1. If cache height == 0: backfills 1 .. src.FrontierHeight().
//  2. If cache height > 0: walks backward up to RollbackCacheSize (100) heights
//     to locate the highest common ancestor with src; if found within <= 100
//     rollbacks, pops to that ancestor and backfills forward.
//  3. If divergence exceeds 100 heights (or a required rollback patch is absent),
//     wipes the cache cleanly via ResetAll() and rebuilds from height 1.
//  4. If backfilled > 0, invokes engine.Compact(nil, nil) strictly once (PR #344).
func (c *ChainCache) Init(src MomentumSource) (uint64, error) {
	return c.InitContext(context.Background(), src)
}

// InitContext behaves identically to Init while honoring ctx cancellation
// between 256-momentum backfill chunks and before final compaction.
func (c *ChainCache) InitContext(ctx context.Context, src MomentumSource) (uint64, error) {
	return c.initContext(ctx, src, true)
}

// InitContextNoCompact behaves identically to InitContext but skips the final
// c.engine.Compact call so offline callers (such as znnd rollback --compact)
// can close ChainCache to drain all pending MVCC snapshots before compacting
// the backing Pebble database.
func (c *ChainCache) InitContextNoCompact(ctx context.Context, src MomentumSource) (uint64, error) {
	return c.initContext(ctx, src, false)
}

func (c *ChainCache) initContext(ctx context.Context, src MomentumSource, compact bool) (uint64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if src == nil {
		return 0, ErrNilSource
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, storage.ErrClosed
	}

	srcHeight := src.FrontierHeight()
	cacheHeight := c.store.Height()

	var ancestor uint64
	if cacheHeight > 0 {
		found := false
		startH := cacheHeight
		if srcHeight < startH {
			startH = srcHeight
		}
		var minReachable uint64
		if cacheHeight > RollbackCacheSize {
			minReachable = cacheHeight - RollbackCacheSize
		}

		if startH >= minReachable {
			for h := startH; ; h-- {
				if err := ctx.Err(); err != nil {
					return 0, err
				}
				if h == 0 {
					ancestor = 0
					found = true
					break
				}
				cacheHash, errC := c.store.HashAtHeight(h)
				if errC != nil && !errors.Is(errC, storage.ErrNotFound) {
					return 0, errC
				}
				srcHash, errS := src.HashAtHeight(h)
				if errS != nil {
					return 0, errS
				}
				if errC == nil && cacheHash == srcHash {
					ancestor = h
					found = true
					break
				}
				if h == minReachable {
					break
				}
			}
		}

		if found && ancestor < cacheHeight {
			if err := c.store.PopTo(ancestor); err != nil {
				if errors.Is(err, storage.ErrNotFound) {
					found = false
				} else {
					return 0, err
				}
			} else {
				clear(c.lastPlasma)
			}
		}

		if !found {
			if err := c.store.ResetAll(); err != nil {
				return 0, err
			}
			clear(c.lastPlasma)
			ancestor = 0
		}
	}

	var backfilled uint64
	if srcHeight > ancestor {
		var err error
		backfilled, err = c.backfillLocked(ctx, src, ancestor+1, srcHeight)
		if err != nil {
			return backfilled, err
		}
	}

	if compact && backfilled > 0 {
		if err := ctx.Err(); err != nil {
			return backfilled, err
		}
		if err := c.engine.Compact(nil, nil); err != nil {
			return backfilled, err
		}
	}
	return backfilled, nil
}

func (c *ChainCache) backfillLocked(ctx context.Context, src MomentumSource, fromHeight, toHeight uint64) (uint64, error) {
	pruneSrc, hasPruneSrc := src.(PruneTargetSource)
	var backfilled uint64
	h := fromHeight
	for h <= toHeight {
		if err := ctx.Err(); err != nil {
			return backfilled, err
		}
		bc, err := c.store.NewBatchCommitter()
		if err != nil {
			return backfilled, err
		}
		baseView := bc.BaseView()
		batchPlasma := make(map[types.Address][]byte, 32)
		var batchHeights map[[22]byte]map[uint64]bool
		if hasPruneSrc {
			batchHeights = make(map[[22]byte]map[uint64]bool, 32)
		}

		chunkEnd := h + backfillBatchChunkSize - 1
		if chunkEnd > toHeight {
			chunkEnd = toHeight
		}
		for cur := h; cur <= chunkEnd; cur++ {
			hash, err := src.HashAtHeight(cur)
			if err != nil {
				bc.Abort()
				return backfilled, err
			}
			nomPatch, err := src.ForwardPatchAtHeight(cur)
			if err != nil {
				bc.Abort()
				return backfilled, err
			}
			cachePatch, err := extractPatch(
				cur,
				nomPatch,
				func(addr types.Address) ([]byte, bool, error) {
					return c.lookupLatestPlasmaLocked(baseView, batchPlasma, addr)
				},
				func(addr types.Address, minimal []byte) {
					batchPlasma[addr] = cloneMinimal(minimal)
				},
				func(pref [22]byte, ht uint64) {
					if batchHeights == nil {
						return
					}
					st := batchHeights[pref]
					if st == nil {
						st = make(map[uint64]bool, 4)
						batchHeights[pref] = st
					}
					st[ht] = true
				},
			)
			if err != nil {
				bc.Abort()
				return backfilled, err
			}
			if hasPruneSrc {
				prunes, err := pruneSrc.PruneTargetsAtHeight(cur)
				if err != nil {
					bc.Abort()
					return backfilled, err
				}
				if len(prunes) > 0 {
					for addr, ackH := range deduplicatePruneTargets(prunes) {
						if err := appendInlinePrunes(baseView, batchHeights, BeneficiaryQsrPrefix(addr), ackH, cachePatch); err != nil {
							bc.Abort()
							return backfilled, err
						}
						if err := appendInlinePrunes(baseView, batchHeights, ChainPlasmaPrefix(addr), ackH, cachePatch); err != nil {
							bc.Abort()
							return backfilled, err
						}
					}
				}
			}
			if err := bc.StageOwned(cur, hash, cachePatch); err != nil {
				bc.Abort()
				return backfilled, err
			}
		}
		if err := bc.Commit(); err != nil {
			return backfilled, err
		}
		c.recordCommittedPlasmaLocked(batchPlasma)
		backfilled += chunkEnd - h + 1
		h = chunkEnd + 1
	}
	return backfilled, nil
}
