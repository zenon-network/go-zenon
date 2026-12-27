package chain

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// MomentumPool sentinel errors.
var (
	ErrNilMomentumTransaction  = errors.New("chain: nil momentum transaction")
	ErrUnknownActiveSpork      = errors.New("chain: unknown active spork enforced at momentum height")
	ErrMomentumNotFound        = errors.New("chain: momentum not found")
	ErrMomentumPoolClosed      = errors.New("chain: momentum pool closed")
	ErrCanonicalStateUncertain = errors.New("chain: canonical state uncertain after failed rollback")
	// ErrLocalStateFailure classifies a rejected commit whose cause is a local
	// index, cache, or storage failure, or a stale or foreign batch committer,
	// rather than the momentums themselves.
	// The canonical state is unchanged (or fully restored), so it is not fatal,
	// and it must never be attributed to the peer that supplied the momentums.
	ErrLocalStateFailure = errors.New("chain: local index, cache, or storage update failed")
)

// localStateErr wraps err as an ErrLocalStateFailure (once).
func localStateErr(err error) error {
	if err == nil || errors.Is(err, ErrLocalStateFailure) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrLocalStateFailure, err)
}

// coalescedHookPoint names a step of CommitCoalescedBatch observable by tests.
type coalescedHookPoint int

const (
	// coalescedHookStaged: index updates staged privately, nothing published.
	coalescedHookStaged coalescedHookPoint = iota + 1
	// coalescedHookCachePrepared: ChainCache batch prepared in memory; neither
	// ChainCache nor NomStore has been written.
	coalescedHookCachePrepared
	// coalescedHookRejected: the batch is being rejected before bc.Commit();
	// called before any cleanup.
	coalescedHookRejected
	// coalescedHookCommitted: bc.Commit() published the batch; the staged
	// indexes are about to be published and the prepared ChainCache batch
	// written.
	coalescedHookCommitted
)

// MomentumTransaction pairs a verified DetailedMomentum with its momentum state
// patch. Changes may either already include the momentum's own 3 SetFrontier
// keys ([0x00], [0x01]||hash, [0x02]||be_u64(h)) (as returned by
// MomentumStore.FullChanges()) OR omit them (as returned by
// MomentumStore.MomentumChanges()); AddMomentumTransaction guarantees all 3
// momentum SetFrontier keys are written canonically before committing.
type MomentumTransaction struct {
	Detailed *nom.DetailedMomentum
	Changes  *storage.Patch
}

// ChainEventListener receives committed momentum insert and rollback events.
// Callbacks are ALWAYS invoked outside MomentumPool locks (spec/02 §6
// Unlock-Before-Callback Law).
type ChainEventListener interface {
	InsertMomentum(m *nom.Momentum)
	DeleteMomentum(m *nom.Momentum)
}

// DetailedChainEventListener is an optional extension of ChainEventListener for
// subscribers (such as RPC WebSocket SubscriptionManager) that also need the
// committed AccountBlocks and DescendantBlocks of each inserted momentum.
type DetailedChainEventListener interface {
	InsertDetailedMomentum(dm *nom.DetailedMomentum)
}

// MomentumPoolConfig configures a MomentumPool instance.
type MomentumPoolConfig struct {
	NomStore        *storage.VersionedStore
	ChainCache      *cache.ChainCache
	SporkIndex      *SporkIndex
	TimestampIndex  *TimestampIndex
	DelegationIndex *DelegationIndex
	AccountPool     *AccountPool
	Params          *common.ProtocolParams
	FinalityHook    func(frontierHeight uint64) uint64
}

// MomentumPool coordinates canonical momentum commits, rollbacks, finality
// watermarks, fail-closed unknown-spork halting, lock-free MVCC readers, and
// index/cache/account-pool synchronization (spec/02 §6–7, spec/04 §3.2).
//
// Concurrency model (OWNERSHIP.tsv):
//   - insertMu (L1): pipeline-level write serialization acquired via AcquireInsert/ReleaseInsert.
//   - opMu: internal mutation lock serializing AddMomentumTransaction, CommitCoalescedBatch,
//     Pop, RollbackTo, and Close. Never nests AccountPool.mu (L4).
//   - listenersMu (L2): copied under RLock and released BEFORE invoking listener callbacks.
//   - Readers (GetFrontierMomentumStore, GetMomentumStoreAt, OpenHistoricalStepper,
//     Frontier, Height, Hash) are completely lock-free via pinned MVCC FrontierViews.
type MomentumPool struct {
	nomStore    *storage.VersionedStore
	chainCache  *cache.ChainCache
	sporkIdx    *SporkIndex
	timeIdx     *TimestampIndex
	delegIdx    *DelegationIndex
	accountPool *AccountPool
	params      *common.ProtocolParams

	finalityHook atomic.Pointer[func(uint64) uint64]

	insertMu        sync.Mutex  // L1: external pipeline lock (AcquireInsert / ReleaseInsert)
	opMu            sync.Mutex  // internal mutation serializer (safe with or without AcquireInsert)
	tentativeImport atomic.Bool // defers finality watermark advancement during speculative reorgs (lock-free on panic/abort)
	closed          atomic.Bool

	// accountPoolNeedsPrune tracks whether a rollback/reorg or pre-populated
	// AccountPool requires one recency-prune pass on the next commit even when
	// no spork enforcement changed (P2-07).
	accountPoolNeedsPrune atomic.Bool

	// rollbackSeq is a monotonic seqlock counter (odd while a rollback/pop is in
	// flight across NomStore/SporkIndex/ChainCache, even at rest) preventing
	// torn or ABA ChainCache spork reads on concurrent pinned views.
	rollbackSeq atomic.Uint64

	// commitPublishSeq is a monotonic seqlock counter (odd while a commit has
	// provisionally mutated SporkIndex/NomStore before secondary indexes and
	// ChainCache succeed or compensating rollback completes, even at rest).
	// Live-frontier AccountPool prunes refuse to act while commitPublishSeq is
	// odd or changes mid-scan so a subsequently failed commit never causes false
	// eviction of valid pending blocks.
	commitPublishSeq atomic.Uint64

	// frontierHdrCache memoizes the latest decoded header-only frontier Momentum
	// (Content == nil) keyed by exact (Hash, Height) so lock-free readers across
	// AccountPool, verifier, Pillar, and MomentumVM avoid re-decoding O(|Content|)
	// protobuf headers on every block.
	frontierHdrCache atomic.Pointer[cachedMomentumHeader]

	listenersMu          sync.RWMutex
	listeners            []ChainEventListener
	hasListeners         atomic.Bool
	hasDetailedListeners atomic.Bool

	// coalescedHook, when set by tests before use, is invoked under opMu at
	// each coalescedHookPoint of CommitCoalescedBatch. Nil in production.
	coalescedHook func(coalescedHookPoint)
}

func (mp *MomentumPool) coalescedHookAt(p coalescedHookPoint) {
	if h := mp.coalescedHook; h != nil {
		h(p)
	}
}

// NewMomentumPool constructs a MomentumPool backed by cfg.NomStore and
// reconciles any nil or out-of-sync SporkIndex, TimestampIndex,
// DelegationIndex, and ChainCache against NomStore's committed frontier.
func NewMomentumPool(cfg MomentumPoolConfig) (*MomentumPool, error) {
	if cfg.NomStore == nil {
		return nil, ErrNilStore
	}
	params := cfg.Params
	if params == nil {
		params = common.AlphanetParams()
	}

	sporkIdx := cfg.SporkIndex
	if sporkIdx == nil {
		sporkIdx = NewSporkIndex(params)
	}
	timeIdx := cfg.TimestampIndex
	if timeIdx == nil {
		timeIdx = NewTimestampIndex()
	}
	delegIdx := cfg.DelegationIndex
	if delegIdx == nil {
		delegIdx = NewDelegationIndex()
	}
	// Scope DelegationIndex.znnBalances strictly to delegating addresses (P3-06)
	// before any RebuildFromStore so startup never scans non-delegating [0x08] keys.
	delegIdx.SetBalanceStore(cfg.NomStore)

	view := cfg.NomStore.AcquireView()
	if view == nil {
		return nil, storage.ErrClosed
	}
	if view.Height == 0 {
		if sporkIdx.Height() > 0 || len(sporkIdx.AllSporks()) > 0 {
			if err := sporkIdx.RebuildFromStore(view); err != nil {
				view.Release()
				return nil, err
			}
		}
		if timeIdx.Height() > 0 {
			timeIdx.Reset()
		}
		delegIdx.Reset()
	} else {
		frontierHH := types.HashHeight{Hash: view.Hash, Height: view.Height}
		if sporkIdx.Identifier() != frontierHH {
			if err := sporkIdx.RebuildFromStore(view); err != nil {
				view.Release()
				return nil, err
			}
		}
		if timeIdx.Identifier() != frontierHH {
			if err := timeIdx.RebuildFromReader(view, view.Height); err != nil {
				view.Release()
				return nil, err
			}
		}
		if delegIdx.Identifier() != frontierHH {
			if err := delegIdx.RebuildFromStore(view); err != nil {
				view.Release()
				return nil, err
			}
		}
		// Fail closed on startup if an unknown active spork is already enforced at frontier (spec/02 §7).
		if ok, unknownID := sporkIdx.GotAllActiveSporksImplemented(view.Height); !ok {
			h := view.Height
			view.Release()
			return nil, fmt.Errorf("%w: height=%d spork=%s", ErrUnknownActiveSpork, h, unknownID)
		}
	}
	view.Release()

	if cfg.ChainCache != nil {
		if cfg.ChainCache.Height() != cfg.NomStore.Height() || cfg.ChainCache.Hash() != cfg.NomStore.Frontier().Hash {
			if _, err := cfg.ChainCache.Init(&nomMomentumSource{store: cfg.NomStore}); err != nil {
				return nil, err
			}
		}
		if !sporkIdx.HasFullHistory() && cfg.NomStore.Height() > 0 {
			if err := sporkIdx.PopulateActivatedHeightsFromCache(cfg.ChainCache); err != nil {
				return nil, err
			}
		}
	}

	mp := &MomentumPool{
		nomStore:    cfg.NomStore,
		chainCache:  cfg.ChainCache,
		sporkIdx:    sporkIdx,
		timeIdx:     timeIdx,
		delegIdx:    delegIdx,
		accountPool: cfg.AccountPool,
		params:      params,
	}
	if cfg.AccountPool != nil {
		cfg.AccountPool.attachMomentumHelpersWithSeqs(sporkIdx, cfg.ChainCache, &mp.rollbackSeq, &mp.commitPublishSeq, &mp.frontierHdrCache)
	}
	if cfg.AccountPool != nil && cfg.AccountPool.UncommittedBlockCount() > 0 {
		mp.accountPoolNeedsPrune.Store(true)
	}
	if cfg.FinalityHook != nil {
		mp.SetFinalityHook(cfg.FinalityHook)
	}
	return mp, nil
}

// AcquireInsert acquires the L1 pipeline write lock.
func (mp *MomentumPool) AcquireInsert() {
	mp.insertMu.Lock()
}

// ReleaseInsert releases the L1 pipeline write lock.
func (mp *MomentumPool) ReleaseInsert() {
	mp.insertMu.Unlock()
}

// RegisterListener registers l for momentum insert and delete notifications.
func (mp *MomentumPool) RegisterListener(l ChainEventListener) {
	if l == nil {
		return
	}
	mp.listenersMu.Lock()
	mp.listeners = append(mp.listeners, l)
	mp.updateListenerFlagsLocked()
	mp.listenersMu.Unlock()
}

// UnregisterListener removes l from the registered listeners list.
func (mp *MomentumPool) UnregisterListener(l ChainEventListener) {
	if l == nil {
		return
	}
	mp.listenersMu.Lock()
	for i := len(mp.listeners) - 1; i >= 0; i-- {
		if mp.listeners[i] == l {
			mp.listeners = append(mp.listeners[:i], mp.listeners[i+1:]...)
		}
	}
	mp.updateListenerFlagsLocked()
	mp.listenersMu.Unlock()
}

func (mp *MomentumPool) updateListenerFlagsLocked() {
	mp.hasListeners.Store(len(mp.listeners) > 0)
	hasDetailed := false
	for _, l := range mp.listeners {
		if _, ok := l.(DetailedChainEventListener); ok {
			hasDetailed = true
			break
		}
	}
	mp.hasDetailedListeners.Store(hasDetailed)
}

func (mp *MomentumPool) snapshotListeners() []ChainEventListener {
	mp.listenersMu.RLock()
	if len(mp.listeners) == 0 {
		mp.listenersMu.RUnlock()
		return nil
	}
	out := make([]ChainEventListener, len(mp.listeners))
	copy(out, mp.listeners)
	mp.listenersMu.RUnlock()
	return out
}

func cloneDetailedMomentum(dm *nom.DetailedMomentum) *nom.DetailedMomentum {
	if dm == nil {
		return nil
	}
	var momCopy *nom.Momentum
	if dm.Momentum != nil {
		momCopy = dm.Momentum.Copy()
	}
	var blocksCopy []*nom.AccountBlock
	if len(dm.AccountBlocks) > 0 {
		blocksCopy = make([]*nom.AccountBlock, len(dm.AccountBlocks))
		for i, blk := range dm.AccountBlocks {
			if blk != nil {
				blocksCopy[i] = blk.Copy()
			}
		}
	}
	return &nom.DetailedMomentum{
		Momentum:      momCopy,
		AccountBlocks: blocksCopy,
	}
}

func (mp *MomentumPool) notifyInsert(m *nom.Momentum) {
	if m == nil {
		return
	}
	for _, l := range mp.snapshotListeners() {
		l.InsertMomentum(m.Copy())
	}
}

func (mp *MomentumPool) notifyInsertDetailed(dm *nom.DetailedMomentum) {
	if dm == nil || dm.Momentum == nil {
		return
	}
	for _, l := range mp.snapshotListeners() {
		if dl, ok := l.(DetailedChainEventListener); ok {
			dl.InsertDetailedMomentum(cloneDetailedMomentum(dm))
		}
	}
}

func (mp *MomentumPool) notifyDelete(m *nom.Momentum) {
	if m == nil {
		return
	}
	for _, l := range mp.snapshotListeners() {
		l.DeleteMomentum(m.Copy())
	}
}

// SporkIndex returns mp's height-indexed SporkIndex.
func (mp *MomentumPool) SporkIndex() *SporkIndex {
	return mp.sporkIdx
}

// TimestampIndex returns mp's in-memory TimestampIndex.
func (mp *MomentumPool) TimestampIndex() *TimestampIndex {
	return mp.timeIdx
}

// DelegationIndex returns mp's incrementally maintained DelegationIndex.
func (mp *MomentumPool) DelegationIndex() *DelegationIndex {
	return mp.delegIdx
}

// AccountPool returns mp's attached AccountPool (may be nil).
func (mp *MomentumPool) AccountPool() *AccountPool {
	return mp.accountPool
}

// ChainCache returns mp's attached ChainCache (may be nil).
func (mp *MomentumPool) ChainCache() *cache.ChainCache {
	return mp.chainCache
}

// Height returns the current committed frontier momentum height (lock-free).
func (mp *MomentumPool) Height() uint64 {
	return mp.nomStore.Height()
}

// Hash returns the current committed frontier momentum hash (lock-free).
func (mp *MomentumPool) Hash() types.Hash {
	return mp.nomStore.Frontier().Hash
}

// SetFinalityHook installs (or clears when fn == nil) an engine-owned finality
// calculator invoked on every committed momentum height to advance NomStore's
// monotonic FinalityWatermark (spec/02 §7, P3-04). When fn != nil and mp already
// has committed momentums, advances the watermark immediately for Height().
func (mp *MomentumPool) SetFinalityHook(fn func(frontierHeight uint64) uint64) {
	if mp == nil {
		return
	}
	if fn == nil {
		mp.finalityHook.Store(nil)
		return
	}
	mp.finalityHook.Store(&fn)
	mp.opMu.Lock()
	if !mp.tentativeImport.Load() && !mp.closed.Load() {
		mp.advanceFinalityLocked(mp.nomStore.Height())
	}
	mp.opMu.Unlock()
}

// BeginTentativeImport defers finality watermark advancement across speculative
// side-chain commits until the matching EndTentativeImport settles the reorg.
// Callers MUST hold L1 AcquireInsert().
func (mp *MomentumPool) BeginTentativeImport() {
	if mp == nil {
		return
	}
	mp.tentativeImport.Store(true)
}

// EndTentativeImport closes the tentative import window opened by
// BeginTentativeImport. When commit is true, advances the finality watermark
// against the settled canonical frontier height. When commit is false, clears
// the flag lock-free without touching opMu so panic recovery never deadlocks
// if a commit panicked while holding opMu. Callers MUST hold L1 AcquireInsert().
func (mp *MomentumPool) EndTentativeImport(commit bool) {
	if mp == nil {
		return
	}
	mp.tentativeImport.Store(false)
	if !commit {
		return
	}
	mp.opMu.Lock()
	if !mp.tentativeImport.Load() && !mp.closed.Load() {
		mp.advanceFinalityLocked(mp.nomStore.Height())
	}
	mp.opMu.Unlock()
}

func (mp *MomentumPool) advanceFinalityLocked(frontierHeight uint64) {
	if frontierHeight == 0 || mp.tentativeImport.Load() {
		return
	}
	if p := mp.finalityHook.Load(); p != nil && *p != nil {
		if fin := (*p)(frontierHeight); fin > 0 {
			mp.nomStore.SetFinalizedHeight(fin)
		}
	}
}

// SetFinalizedHeight advances the monotonic FinalityWatermark on NomStore. A
// height at or below the current watermark, or above the committed frontier
// (for example one a concurrent rollback has just removed), is ignored.
func (mp *MomentumPool) SetFinalizedHeight(height uint64) {
	mp.nomStore.SetFinalizedHeight(height)
}

// FinalizedHeight returns the current FinalityWatermark height.
func (mp *MomentumPool) FinalizedHeight() uint64 {
	return mp.nomStore.FinalizedHeight()
}

// Frontier returns the current committed frontier Momentum, or (nil, nil) if empty.
func (mp *MomentumPool) Frontier() (*nom.Momentum, error) {
	ms, release := mp.GetFrontierMomentumStore()
	if ms == nil {
		return nil, ErrMomentumPoolClosed
	}
	defer release()
	return ms.Frontier()
}

// GetFrontierMomentumStore acquires a lock-free MVCC FrontierView snapshot and
// returns a read-only MomentumStore along with its release function.
// Never acquires insertMu or opMu. Callers MUST call release() promptly.
func (mp *MomentumPool) GetFrontierMomentumStore() (*MomentumStore, func()) {
	if mp.closed.Load() {
		return nil, func() {}
	}
	view := mp.nomStore.AcquireView()
	if view == nil {
		return nil, func() {}
	}
	// Pass nil HotStateCache so pinned MVCC snapshots stay 100% isolated from
	// concurrent Add/Pop mutations on live HotStateCache.
	ms := NewMomentumStoreReaderWithIndexes(view, nil, mp.sporkIdx, mp.timeIdx, mp.delegIdx)
	ms.SetChainCache(mp.chainCache)
	ms.SetCanonicalStore(mp.nomStore)
	ms.SetRollbackSeq(&mp.rollbackSeq)
	ms.setFrontierHeaderCache(&mp.frontierHdrCache)
	return ms, view.Release
}

// GetMomentumStoreAt returns a read-only MomentumStore positioned at historical
// canonical momentum hh together with its release function.
//
// Completely lock-free: acquires an immutable MVCC FrontierView snapshot and
// reads inverse rollback patches [0x77] directly from view.GetRollbackPatch(h)
// without acquiring insertMu or opMu.
func (mp *MomentumPool) GetMomentumStoreAt(hh types.HashHeight) (*MomentumStore, func(), error) {
	if mp.closed.Load() {
		return nil, func() {}, ErrMomentumPoolClosed
	}
	if hh.Height == 0 || hh.Hash == types.ZeroHash {
		return nil, func() {}, ErrMomentumNotFound
	}
	view := mp.nomStore.AcquireView()
	if view == nil {
		return nil, func() {}, ErrMomentumPoolClosed
	}

	if view.Height == hh.Height && view.Hash == hh.Hash {
		ms := NewMomentumStoreReaderWithIndexes(view, nil, mp.sporkIdx, mp.timeIdx, mp.delegIdx)
		ms.SetChainCache(mp.chainCache)
		ms.SetCanonicalStore(mp.nomStore)
		ms.SetRollbackSeq(&mp.rollbackSeq)
		ms.setFrontierHeaderCache(&mp.frontierHdrCache)
		return ms, view.Release, nil
	}

	liveMS := NewMomentumStoreReader(view, nil, nil, nil)
	canon, err := liveMS.IsCanonical(hh)
	if err != nil {
		view.Release()
		return nil, func() {}, err
	}
	if !canon {
		view.Release()
		return nil, func() {}, ErrMomentumNotFound
	}

	ov := storage.NewFlatOverlay(view, nil, nil)
	for h := view.Height; h > hh.Height; h-- {
		rb, err := view.GetRollbackPatch(h)
		if err != nil {
			view.Release()
			return nil, func() {}, fmt.Errorf("chain: reconstruct historical store at height %d (rollback %d): %w", hh.Height, h, err)
		}
		applyPatchToOverlay(ov, rb)
	}

	histMS := NewMomentumStoreReaderWithIndexes(&overlayKVReader{ov: ov}, nil, mp.sporkIdx, mp.timeIdx, mp.delegIdx)
	histMS.SetChainCache(mp.chainCache)
	histMS.SetAnchorTip(types.HashHeight{Hash: view.Hash, Height: view.Height})
	histMS.SetCanonicalStore(mp.nomStore)
	histMS.SetPinnedView(view)
	histMS.SetRollbackSeq(&mp.rollbackSeq)
	histID, err := histMS.Identifier()
	if err != nil {
		view.Release()
		return nil, func() {}, err
	}
	if histID != hh {
		view.Release()
		return nil, func() {}, ErrMomentumNotFound
	}
	return histMS, view.Release, nil
}

// HistoricalStepper pins an immutable MVCC FrontierView (or delegates to ms's
// staged storeLoader) and steps a single FlatOverlay monotonically backwards
// via view.GetRollbackPatch(h) in O(Delta H) total work across multi-tick queries.
//
// Callers MUST invoke Close() when finished to release the pinned FrontierView.
type HistoricalStepper struct {
	mp          *MomentumPool
	originMS    *MomentumStore
	originHH    types.HashHeight
	useLoader   bool
	stepRelease func()

	view      *storage.FrontierView
	liveMS    *MomentumStore
	ov        *storage.FlatOverlay
	curHeight uint64
	curHH     types.HashHeight
	curMS     *MomentumStore
}

// OpenHistoricalStepper opens an incremental backward historical store stepper
// anchored to ms's MVCC snapshot (or to mp's current FrontierView if ms is not
// directly backed by a FrontierView). If ms has a custom storeLoader attached,
// StepTo delegates to ms.LoadStoreAt cleanly.
func (mp *MomentumPool) OpenHistoricalStepper(ms *MomentumStore) (*HistoricalStepper, error) {
	if ms != nil && ms.HasStoreLoader() {
		originHH, err := ms.Identifier()
		if err != nil {
			return nil, err
		}
		return &HistoricalStepper{
			mp:        mp,
			originMS:  ms,
			originHH:  originHH,
			useLoader: true,
		}, nil
	}
	if mp == nil || mp.closed.Load() {
		return nil, ErrMomentumPoolClosed
	}

	var view *storage.FrontierView
	if ms != nil && ms.overlay == nil {
		if v, ok := ms.reader.(*storage.FrontierView); ok && v != nil {
			v.Retain()
			view = v
		}
	}
	if view == nil {
		view = mp.nomStore.AcquireView()
		if view == nil {
			return nil, ErrMomentumPoolClosed
		}
	}

	liveMS := NewMomentumStoreReaderWithIndexes(view, nil, mp.sporkIdx, mp.timeIdx, mp.delegIdx)
	liveMS.SetChainCache(mp.chainCache)
	liveMS.SetCanonicalStore(mp.nomStore)
	liveMS.SetRollbackSeq(&mp.rollbackSeq)
	return &HistoricalStepper{
		mp:        mp,
		originMS:  ms,
		view:      view,
		liveMS:    liveMS,
		curHeight: view.Height,
		curHH:     types.HashHeight{Hash: view.Hash, Height: view.Height},
		curMS:     liveMS,
	}, nil
}

// UseLoader reports whether s delegates historical lookups to a custom storeLoader
// rather than stepping rollback patches over a pinned MVCC FrontierView.
func (s *HistoricalStepper) UseLoader() bool {
	return s == nil || s.useLoader || s.view == nil
}

// ViewIdentifier returns the pinned FrontierView's (Hash, Height) identifier
// (or ZeroHashHeight when using a custom storeLoader or closed).
func (s *HistoricalStepper) ViewIdentifier() types.HashHeight {
	if s == nil || s.view == nil {
		return types.ZeroHashHeight
	}
	return types.HashHeight{Hash: s.view.Hash, Height: s.view.Height}
}

// GetRollbackPatch returns the inverse rollback patch [0x77] for height from
// s's pinned MVCC FrontierView without allocating a FlatOverlay.
func (s *HistoricalStepper) GetRollbackPatch(height uint64) (*storage.Patch, error) {
	if s == nil || s.view == nil {
		return nil, ErrMomentumPoolClosed
	}
	return s.view.GetRollbackPatch(height)
}

// IsCanonical reports whether hh is canonical in s's pinned MVCC snapshot.
func (s *HistoricalStepper) IsCanonical(hh types.HashHeight) (bool, error) {
	if s == nil || s.liveMS == nil {
		return false, ErrMomentumPoolClosed
	}
	return s.liveMS.IsCanonical(hh)
}

// StepTo positions the stepper at canonical historical momentum hh and returns
// a read-only MomentumStore valid until the next StepTo or Close call.
func (s *HistoricalStepper) StepTo(hh types.HashHeight) (*MomentumStore, error) {
	if s == nil {
		return nil, ErrMomentumPoolClosed
	}
	if hh.Height == 0 || hh.Hash == types.ZeroHash {
		return nil, ErrMomentumNotFound
	}
	if s.useLoader {
		if s.stepRelease != nil {
			s.stepRelease()
			s.stepRelease = nil
		}
		if s.originMS != nil && hh == s.originHH {
			return s.originMS, nil
		}
		loadedMS, rel, ok, err := s.originMS.LoadStoreAt(hh)
		if !ok {
			if s.mp == nil {
				return nil, ErrMomentumNotFound
			}
			loadedMS, rel, err = s.mp.GetMomentumStoreAt(hh)
		}
		if err != nil {
			if rel != nil {
				rel()
			}
			return nil, err
		}
		s.stepRelease = rel
		return loadedMS, nil
	}

	if s.view == nil {
		return nil, ErrMomentumPoolClosed
	}
	if s.curMS != nil && s.curHH == hh {
		return s.curMS, nil
	}
	if hh.Height == s.view.Height && hh.Hash == s.view.Hash {
		return s.liveMS, nil
	}

	canon, err := s.liveMS.IsCanonical(hh)
	if err != nil {
		return nil, err
	}
	if !canon {
		return nil, ErrMomentumNotFound
	}

	if s.ov == nil || hh.Height > s.curHeight {
		s.ov = storage.NewFlatOverlay(s.view, nil, nil)
		s.curHeight = s.view.Height
	}
	for h := s.curHeight; h > hh.Height; h-- {
		rb, err := s.view.GetRollbackPatch(h)
		if err != nil {
			s.ov = nil
			s.curHeight = s.view.Height
			s.curHH = types.ZeroHashHeight
			s.curMS = nil
			return nil, fmt.Errorf("chain: step historical store to height %d (rollback %d): %w", hh.Height, h, err)
		}
		applyPatchToOverlay(s.ov, rb)
	}
	s.curHeight = hh.Height

	histMS := NewMomentumStoreReaderWithIndexes(&overlayKVReader{ov: s.ov}, nil, s.mp.sporkIdx, s.mp.timeIdx, s.mp.delegIdx)
	histMS.SetChainCache(s.mp.chainCache)
	histMS.SetAnchorTip(types.HashHeight{Hash: s.view.Hash, Height: s.view.Height})
	histMS.SetCanonicalStore(s.mp.nomStore)
	histMS.SetPinnedView(s.view)
	histMS.SetRollbackSeq(&s.mp.rollbackSeq)
	histID, err := histMS.Identifier()
	if err != nil {
		return nil, err
	}
	if histID != hh {
		return nil, ErrMomentumNotFound
	}
	s.curHH = hh
	s.curMS = histMS
	return histMS, nil
}

// Close releases any pinned FrontierView or staged loader resources held by s.
func (s *HistoricalStepper) Close() {
	if s == nil {
		return
	}
	if s.stepRelease != nil {
		s.stepRelease()
		s.stepRelease = nil
	}
	if s.view != nil {
		s.view.Release()
		s.view = nil
	}
	s.ov = nil
	s.liveMS = nil
	s.curMS = nil
}

// CoalescedMomentumItem holds one staged momentum and its complete frontier
// state patch (including Store Version Keys) for MomentumPool.CommitCoalescedBatch.
type CoalescedMomentumItem struct {
	Detailed  *nom.DetailedMomentum
	FullPatch *storage.Patch
}

// DeferredChainEvents captures MomentumPool and AccountPool listener
// notifications produced while L1 AcquireInsert() is held so callers can
// invoke Notify() strictly AFTER releasing L1 (Unlock-Before-Callback Law,
// spec/02 §6) and discard tentative side-chain notifications if a reorg rolls back.
type DeferredChainEvents struct {
	mp               *MomentumPool
	deleted          []*nom.Momentum
	inserted         []*nom.Momentum
	insertedDetailed []*nom.DetailedMomentum
	apBatches        []accountDeletionBatch
}

// Append merges other's captured events into d. Safe on nil receiver or argument.
func (d *DeferredChainEvents) Append(other *DeferredChainEvents) {
	if d == nil || other == nil {
		return
	}
	if d.mp == nil {
		d.mp = other.mp
	}
	d.deleted = append(d.deleted, other.deleted...)
	d.apBatches = append(d.apBatches, other.apBatches...)
	d.inserted = append(d.inserted, other.inserted...)
	d.insertedDetailed = append(d.insertedDetailed, other.insertedDetailed...)
}

// Notify delivers all captured DeleteMomentum, AccountPool deletion,
// InsertMomentum, and InsertDetailedMomentum notifications in order. Callers
// MUST NOT hold opMu or L1 AcquireInsert(). Safe on nil receiver.
func (d *DeferredChainEvents) Notify() {
	if d == nil || d.mp == nil {
		return
	}
	for _, m := range d.deleted {
		d.mp.notifyDelete(m)
	}
	if d.mp.accountPool != nil && len(d.apBatches) > 0 {
		d.mp.accountPool.notifyDeletionBatches(d.apBatches)
	}
	for i, m := range d.inserted {
		d.mp.notifyInsert(m)
		if i < len(d.insertedDetailed) && d.insertedDetailed[i] != nil {
			d.mp.notifyInsertDetailed(d.insertedDetailed[i])
		}
	}
	for i := len(d.inserted); i < len(d.insertedDetailed); i++ {
		if d.insertedDetailed[i] != nil {
			d.mp.notifyInsertDetailed(d.insertedDetailed[i])
		}
	}
}

// AddMomentumTransaction commits tx atomically at height == Height() + 1,
// updates SporkIndex, enforces fail-closed GotAllActiveSporksImplemented
// (immediately Pop()-ing back to h-1 on any unknown active spork; spec/04 §3.2),
// updates TimestampIndex and ChainCache, reconciles AccountPool, and notifies
// InsertMomentum listeners outside all locks.
func (mp *MomentumPool) AddMomentumTransaction(tx *MomentumTransaction) error {
	ev, err := mp.AddMomentumTransactionDeferred(tx)
	if err != nil {
		return err
	}
	ev.Notify()
	return nil
}

// AddMomentumTransactionDeferred performs the exact same atomic state commit as
// AddMomentumTransaction under opMu, returning DeferredChainEvents so callers
// holding L1 AcquireInsert() can fire listeners strictly after ReleaseInsert().
func (mp *MomentumPool) AddMomentumTransactionDeferred(tx *MomentumTransaction) (*DeferredChainEvents, error) {
	if tx == nil || tx.Detailed == nil || tx.Detailed.Momentum == nil {
		return nil, ErrNilMomentumTransaction
	}
	m := tx.Detailed.Momentum.Copy()
	if m.Height == 0 {
		return nil, ErrInvalidHeight
	}

	fullPatch, err := ensureMomentumFrontierPatch(m, tx.Changes)
	if err != nil {
		return nil, err
	}

	mp.opMu.Lock()
	if mp.closed.Load() {
		mp.opMu.Unlock()
		return nil, ErrMomentumPoolClosed
	}

	curFrontier := mp.nomStore.Frontier()
	curH := curFrontier.Height
	if m.Height != curH+1 {
		mp.opMu.Unlock()
		return nil, fmt.Errorf("%w: momentum height %d, want %d", storage.ErrHeightMismatch, m.Height, curH+1)
	}
	if m.PreviousHash != curFrontier.Hash {
		mp.opMu.Unlock()
		return nil, fmt.Errorf("%w: momentum previous hash %s != frontier hash %s", storage.ErrHeightMismatch, m.PreviousHash, curFrontier.Hash)
	}

	// Pre-commit fail-closed unknown spork guard (P2-05, spec/02 §7, spec/04 §3.2):
	// validate spork mutations and GotAllActiveSporksImplemented BEFORE publishing
	// to NomStore so concurrent MVCC readers NEVER observe an unknown active spork.
	hadSporkMut := patchHasSporkKey(fullPatch)
	if err := mp.validateSingleSporkBeforeCommitLocked(m.Height, fullPatch, hadSporkMut); err != nil {
		mp.opMu.Unlock()
		return nil, err
	}

	preView := mp.nomStore.AcquireView()
	if preView == nil {
		mp.opMu.Unlock()
		return nil, ErrMomentumPoolClosed
	}

	// Mark provisional commit publication in flight (odd) across SporkIndex,
	// NomStore, secondary indexes, ChainCache, and any compensating rollback so
	// live-frontier AccountPool prunes never evict blocks against a commit that
	// subsequently fails and rolls back.
	mp.commitPublishSeq.Add(1)
	publishOpen := true
	finishPublish := func() {
		if publishOpen {
			publishOpen = false
			mp.commitPublishSeq.Add(1)
		}
	}
	defer finishPublish()

	// P2-01/P2-16 Case A: advance SporkIndex BEFORE publishing to NomStore so
	// concurrent lock-free readers NEVER observe a published frontier ahead of
	// SporkIndex (readers still on curH hit recentHashes; readers on m.Height
	// hit the new snapshot lock-free). Revert SporkIndex if NomStore.Add fails.
	if err := mp.sporkIdx.ApplyPatch(m.Height, fullPatch); err != nil {
		preView.Release()
		finishPublish()
		mp.opMu.Unlock()
		return nil, err
	}

	if err := mp.nomStore.Add(m.Height, m.Hash, fullPatch); err != nil {
		rbSporkErr := mp.sporkIdx.RollbackToView(preView)
		if rbSporkErr == nil && mp.chainCache != nil && !mp.sporkIdx.HasFullHistory() && curH > 0 {
			rbSporkErr = mp.sporkIdx.PopulateActivatedHeightsFromCache(mp.chainCache)
		}
		preView.Release()
		finishPublish()
		mp.opMu.Unlock()
		if rbSporkErr != nil {
			return nil, errors.Join(ErrCanonicalStateUncertain, err, rbSporkErr)
		}
		return nil, localStateErr(err)
	}

	if err := mp.delegIdx.ApplyPatchWithReader(m.Height, fullPatch, preView); err != nil {
		preView.Release()
		rbErr := mp.rollbackNomAndIndexesLocked()
		finishPublish()
		mp.opMu.Unlock()
		return nil, joinRollbackErr(err, rbErr)
	}
	preView.Release()

	if err := mp.timeIdx.AppendWithHash(m.Height, m.TimestampUnix, m.Hash); err != nil {
		rbErr := mp.rollbackNomAndIndexesLocked()
		finishPublish()
		mp.opMu.Unlock()
		return nil, joinRollbackErr(err, rbErr)
	}

	if mp.chainCache != nil {
		prunes := extractAccountAcks(tx.Detailed.AccountBlocks)
		if err := mp.chainCache.AddWithPrunes(m.Height, m.Hash, fullPatch, prunes); err != nil {
			rbErr := mp.rollbackNomAndIndexesLocked()
			finishPublish()
			mp.opMu.Unlock()
			return nil, joinRollbackErr(err, rbErr)
		}
	}

	mp.advanceFinalityLocked(m.Height)
	needSporkPrune := mp.sporkIdx.EnforcedSporksChangedBetween(curH, m.Height, hadSporkMut)
	finishPublish()
	mp.opMu.Unlock()

	var apBatches []accountDeletionBatch
	if mp.accountPool != nil {
		if len(tx.Detailed.AccountBlocks) > 0 {
			apBatches = mp.accountPool.reconcileMomentumCommittedAt(tx.Detailed.AccountBlocks, m.Height)
		}
		if mp.accountPool.ReorgWindowOpen() {
			if needSporkPrune {
				mp.accountPool.MarkPruneDirty()
			}
		} else {
			hadRollback := mp.accountPoolNeedsPrune.Swap(false)
			if mp.accountPool.consumeRollbackPruneDirty() {
				hadRollback = true
			}
			if hadRollback {
				mp.accountPool.consumeForceAddDirty()
				if pruned := mp.pruneAccountPoolAfterRollback(); len(pruned) > 0 {
					apBatches = append(apBatches, pruned...)
				}
			} else if needSporkPrune || mp.accountPool.consumeForceAddDirty() {
				if pruned := mp.pruneStaleAccountPoolAfterCommit(m.Height); len(pruned) > 0 {
					apBatches = append(apBatches, pruned...)
				}
			}
		}
		if expired := mp.pruneExpiredAccountPoolAfterCommit(); len(expired) > 0 {
			apBatches = append(apBatches, expired...)
		}
	}

	var inserted []*nom.Momentum
	if mp.hasListeners.Load() {
		inserted = []*nom.Momentum{m}
	}
	var insertedDetailed []*nom.DetailedMomentum
	if mp.hasDetailedListeners.Load() {
		dmCopy := cloneDetailedMomentum(tx.Detailed)
		dmCopy.Momentum = m.Copy()
		insertedDetailed = []*nom.DetailedMomentum{dmCopy}
	}

	return &DeferredChainEvents{
		mp:               mp,
		inserted:         inserted,
		insertedDetailed: insertedDetailed,
		apBatches:        apBatches,
	}, nil
}

// CommitCoalescedBatch atomically commits a staged VersionedStore.BatchCommitter
// and updates SporkIndex, DelegationIndex, TimestampIndex, and ChainCache under
// opMu, reconciles AccountPool outside opMu (respecting OWNERSHIP.tsv lock rank),
// and returns DeferredChainEvents so callers invoke Notify() outside both opMu
// and L1 AcquireInsert() (Unlock-Before-Callback Law, spec/02 §6).
//
// What is verified (LUP-141), before any index is touched or bc is committed:
//   - bc is anchored on the pool's own NomStore at its current frontier
//     publication (bc.AnchoredOn of a freshly acquired view: same store, same
//     commit epoch, same (height, hash)), so a committer from another store, or
//     one that predates a Pop and re-add of the same momentum, is rejected
//     before spork validation or SporkIndex mutation;
//   - bc's staged (height, hash) sequence equals
//     items[i].Detailed.Momentum.Identifier() for every i, and items is a
//     contiguous chain extending that frontier.
//
// Mismatches return a wrapped storage.ErrHeightMismatch classified as
// ErrLocalStateFailure: bc and items are both built by the local caller, so a
// stale or foreign committer is a local condition and says nothing about the
// peer that supplied the momentums. Only identifiers and the anchor are
// compared, not patch contents: the caller must stage into bc exactly the
// VM-produced FullPatch it passes as items[i].FullPatch, since NomStore commits
// bc's staged patches while the indexes and ChainCache are fed
// items[i].FullPatch.
//
// bc.Commit() is the canonical publication step (#76, LUP-140). Everything that
// can fail for a deterministic reason is resolved before it, against the pinned
// pre-batch frontier, without changing anything a reader can observe:
//
//  1. DelegationIndex and TimestampIndex updates are applied to private stages.
//  2. The ChainCache batch is prepared (cache.PrepareCoalescedBatch): extracted,
//     validated and staged in memory. Nothing is written to the cache store.
//  3. SporkIndex advances (already validated on a probe clone), so readers
//     never see a published frontier ahead of it (P2-01/P2-16 Case A).
//  4. bc.Commit() writes and publishes the NomStore frontier.
//  5. The staged DelegationIndex and TimestampIndex are published (pointer
//     swaps that fail only if an invariant was broken under opMu), and the
//     prepared ChainCache batch is written (only the engine write can fail).
//
// ChainCache is written after NomStore, never before. It retains rollback
// patches for cache.RollbackCacheSize (100) heights while a batch may hold more
// (the pipeline stages up to 256), so a cache that led a NomStore commit that
// then failed, or a crash between the two writes, could not be popped back and
// would have to be wiped and rebuilt from height 1. Written second, a crash
// between the two leaves the cache behind NomStore, and startup backfills just
// the missing heights (ChainCache.Init).
//
// If anything in steps 1–4 fails, the batch is rejected without writing
// NomStore frontier metadata or publishing a FrontierView, so lock-free readers,
// AccountPool admission, and the finality watermark never observe it, and
// ChainCache is untouched. The cause is returned wrapped in
// ErrLocalStateFailure. A stage that found an index out of sync with the pinned
// frontier resyncs that index so a retry of the same batch can succeed. Undoing
// step 3 after a failed bc.Commit(), or any such resync, escalates to
// ErrCanonicalStateUncertain only if it fails.
//
// A step-5 failure happens after the batch was visible. The batch is rolled
// back to the pre-batch frontier, and ErrCanonicalStateUncertain is always
// returned (fail-stop) because readers may have acted on the rejected batch.
//
// Ownership: CommitCoalescedBatch consumes a non-nil bc on every return. bc is
// either committed or aborted, and its anchored snapshot is released, so the
// caller must not reuse or retry it.
//
// No listener events, finality advance, or AccountPool reconciliation are
// produced for a rejected batch.
func (mp *MomentumPool) CommitCoalescedBatch(
	bc *storage.BatchCommitter,
	items []CoalescedMomentumItem,
) (*DeferredChainEvents, error) {
	if len(items) == 0 {
		if bc == nil || bc.IsClosed() {
			return nil, nil
		}
		staged := bc.Len()
		bc.Abort()
		if staged != 0 {
			return nil, staleCommitterErr(fmt.Errorf("%w: coalesced batch has no items but %d staged heights", storage.ErrHeightMismatch, staged))
		}
		return nil, nil
	}
	if bc == nil {
		return nil, ErrNilMomentumTransaction
	}
	if err := verifyCoalescedItemsMatchStaged(bc, items); err != nil {
		bc.Abort()
		return nil, staleCommitterErr(err)
	}

	mp.opMu.Lock()
	if mp.closed.Load() {
		bc.Abort()
		mp.opMu.Unlock()
		return nil, ErrMomentumPoolClosed
	}

	preView := mp.nomStore.AcquireView()
	if preView == nil {
		bc.Abort()
		mp.opMu.Unlock()
		return nil, ErrMomentumPoolClosed
	}

	// bc must be anchored on this exact NomStore publication, not merely on an
	// equal (height, hash): a committer from another VersionedStore would
	// commit there while the indexes below advance, and a same-store Pop plus
	// re-add of the identical momentum leaves (height, hash) equal but makes
	// bc.Commit() fail only after SporkIndex.ApplyPatch has run (LUP-141).
	if !bc.AnchoredOn(preView) {
		anchor := bc.Base()
		bc.Abort()
		preView.Release()
		mp.opMu.Unlock()
		return nil, staleCommitterErr(fmt.Errorf("%w: coalesced batch committer anchored at (%d,%s) is not anchored on the current NomStore frontier (%d,%s) (other store, or the frontier was republished since)",
			storage.ErrHeightMismatch, anchor.Height, anchor.Hash, preView.Height, preView.Hash))
	}
	base := types.HashHeight{Hash: preView.Hash, Height: preView.Height}
	first := items[0].Detailed.Momentum
	if first.Height != base.Height+1 || first.PreviousHash != base.Hash {
		bc.Abort()
		preView.Release()
		mp.opMu.Unlock()
		return nil, staleCommitterErr(fmt.Errorf("%w: coalesced batch starts at (%d,%s), frontier (%d,%s)",
			storage.ErrHeightMismatch, first.Height, first.PreviousHash, base.Height, base.Hash))
	}

	// Pre-commit fail-closed unknown spork guard (P2-05): validate every item
	// in the coalesced batch BEFORE bc.Commit() so concurrent MVCC readers NEVER
	// transiently observe any height >= an unknown active spork's enforcement height.
	hasSporkMut, err := mp.validateBatchSporksBeforeCommitLocked(items)
	if err != nil {
		bc.Abort()
		preView.Release()
		mp.opMu.Unlock()
		return nil, err
	}

	// cachePrep is the prepared, unwritten ChainCache batch (step 2). It holds
	// the cache's mutation lock until it is committed or aborted.
	var cachePrep *cache.PreparedCoalescedBatch
	publishOpen := false
	finishPublish := func() {
		if publishOpen {
			publishOpen = false
			mp.commitPublishSeq.Add(1)
		}
	}
	defer finishPublish()

	// reject discards a batch that was never published. sporkApplied says
	// whether SporkIndex (step 3) must be rolled back.
	reject := func(cause error, sporkApplied bool) (*DeferredChainEvents, error) {
		mp.coalescedHookAt(coalescedHookRejected)
		bc.Abort()
		// Drop the prepared cache batch first: it wrote nothing, and a resync
		// below may need the cache's mutation lock.
		cachePrep.Abort()
		var undoErr error
		if sporkApplied {
			undoErr = mp.undoSporkBatchLocked(preView)
		} else if errors.Is(cause, ErrIndexOutOfSync) {
			undoErr = mp.resyncIndexesToViewLocked(preView)
		}
		preView.Release()
		finishPublish()
		mp.opMu.Unlock()
		if undoErr != nil {
			return nil, errors.Join(ErrCanonicalStateUncertain, undoErr, cause)
		}
		return nil, localStateErr(cause)
	}

	// Step 1: stage DelegationIndex and TimestampIndex privately on base.
	delegStage, err := mp.delegIdx.BeginStage(base)
	if err != nil {
		return reject(err, false)
	}
	timeStage, err := mp.timeIdx.BeginStage(base)
	if err != nil {
		return reject(err, false)
	}
	if mp.chainCache != nil && (mp.chainCache.Height() != base.Height || mp.chainCache.Hash() != base.Hash) {
		return reject(fmt.Errorf("%w: chain cache at (%d,%s), want base (%d,%s)", ErrIndexOutOfSync,
			mp.chainCache.Height(), mp.chainCache.Hash(), base.Height, base.Hash), false)
	}

	wantBasic := mp.hasListeners.Load()
	wantDetailed := mp.hasDetailedListeners.Load()
	var inserted []*nom.Momentum
	if wantBasic {
		inserted = make([]*nom.Momentum, 0, len(items))
	}
	var insertedDetailed []*nom.DetailedMomentum
	if wantDetailed {
		insertedDetailed = make([]*nom.DetailedMomentum, 0, len(items))
	}
	var cacheSteps []cache.CoalescedCacheStep
	if mp.chainCache != nil {
		cacheSteps = make([]cache.CoalescedCacheStep, 0, len(items))
	}

	var batchZnn *batchZnnKVReader
	if len(items) > 1 {
		batchZnn = &batchZnnKVReader{base: preView}
	}

	var allBlocks []committedAccountBlock
	lastH := items[len(items)-1].Detailed.Momentum.Height
	for i, item := range items {
		m := item.Detailed.Momentum
		var delegReader storage.KVReader = preView
		if batchZnn != nil {
			delegReader = batchZnn
		}
		if err := delegStage.ApplyPatchWithReader(m.Height, item.FullPatch, delegReader); err != nil {
			return reject(err, false)
		}
		if batchZnn != nil && i+1 < len(items) {
			batchZnn.recordPatch(item.FullPatch)
		}
		if err := timeStage.Append(m.Height, m.TimestampUnix, m.Hash); err != nil {
			return reject(err, false)
		}
		if mp.chainCache != nil {
			cacheSteps = append(cacheSteps, cache.CoalescedCacheStep{
				Height:       m.Height,
				Hash:         m.Hash,
				Patch:        item.FullPatch,
				PruneTargets: extractAccountAcks(item.Detailed.AccountBlocks),
			})
		}
		for _, blk := range item.Detailed.AccountBlocks {
			allBlocks = append(allBlocks, committedAccountBlock{
				block:          blk,
				momentumHeight: m.Height,
			})
		}
		if wantBasic {
			inserted = append(inserted, m.Copy())
		}
		if wantDetailed {
			insertedDetailed = append(insertedDetailed, cloneDetailedMomentum(item.Detailed))
		}
	}
	mp.coalescedHookAt(coalescedHookStaged)

	// Step 2: prepare the ChainCache batch. Extraction, validation, prune
	// computation and rollback staging all run here and write nothing, so a
	// failure rejects the batch with the cache and NomStore both untouched.
	if mp.chainCache != nil && len(cacheSteps) > 0 {
		prep, err := mp.chainCache.PrepareCoalescedBatch(cacheSteps)
		if err != nil {
			return reject(err, false)
		}
		cachePrep = prep
	}
	mp.coalescedHookAt(coalescedHookCachePrepared)

	// Step 3: advance SporkIndex before bc.Commit() so concurrent lock-free
	// readers NEVER observe a committed frontier ahead of SporkIndex (P2-01/P2-16
	// Case A). Mark commitPublishSeq odd across steps 3..5 (including any
	// compensating rollback) so live-frontier AccountPool prunes cannot evict
	// blocks against a provisional batch that subsequently fails.
	mp.commitPublishSeq.Add(1)
	publishOpen = true
	for _, item := range items {
		m := item.Detailed.Momentum
		if err := mp.sporkIdx.ApplyPatch(m.Height, item.FullPatch); err != nil {
			return reject(err, true)
		}
	}

	// Step 4: canonical publication.
	if err := bc.Commit(); err != nil {
		return reject(err, true)
	}
	preView.Release()
	mp.coalescedHookAt(coalescedHookCommitted)

	// Step 5: publish the staged in-memory indexes, then write the prepared
	// ChainCache batch. NomStore has published the batch, so a failure of
	// either is no longer a clean rejection.
	postErr := errors.Join(delegStage.Publish(), timeStage.Publish())
	if postErr == nil {
		postErr = cachePrep.Commit()
	}
	if postErr != nil {
		// Release the cache's mutation lock (a no-op once Commit ran) before
		// the rollback resyncs the cache.
		cachePrep.Abort()
		rbErr := mp.rollbackCoalescedBatchLocked(base.Height)
		finishPublish()
		mp.opMu.Unlock()
		return nil, errors.Join(ErrCanonicalStateUncertain, postErr, rbErr)
	}

	mp.advanceFinalityLocked(lastH)
	needSporkPrune := mp.sporkIdx.EnforcedSporksChangedBetween(base.Height, lastH, hasSporkMut)
	finishPublish()
	mp.opMu.Unlock()

	var apBatches []accountDeletionBatch
	if mp.accountPool != nil {
		if len(allBlocks) > 0 {
			apBatches = mp.accountPool.reconcileMomentumCommittedBlocks(allBlocks)
		}
		if mp.accountPool.ReorgWindowOpen() {
			if needSporkPrune {
				mp.accountPool.MarkPruneDirty()
			}
		} else {
			hadRollback := mp.accountPoolNeedsPrune.Swap(false)
			if mp.accountPool.consumeRollbackPruneDirty() {
				hadRollback = true
			}
			if hadRollback {
				mp.accountPool.consumeForceAddDirty()
				if pruned := mp.pruneAccountPoolAfterRollback(); len(pruned) > 0 {
					apBatches = append(apBatches, pruned...)
				}
			} else if needSporkPrune || mp.accountPool.consumeForceAddDirty() {
				if pruned := mp.pruneStaleAccountPoolAfterCommit(lastH); len(pruned) > 0 {
					apBatches = append(apBatches, pruned...)
				}
			}
		}
		if expired := mp.pruneExpiredAccountPoolAfterCommit(); len(expired) > 0 {
			apBatches = append(apBatches, expired...)
		}
	}

	return &DeferredChainEvents{
		mp:               mp,
		inserted:         inserted,
		insertedDetailed: insertedDetailed,
		apBatches:        apBatches,
	}, nil
}

// staleCommitterErr classifies a storage.ErrHeightMismatch between a coalesced
// batch's committer, its items and the NomStore frontier as ErrLocalStateFailure.
// The committer and item list are assembled locally, so such a mismatch is never
// evidence against the peer that supplied the momentums. Other errors (nil
// items, zero heights) are returned unchanged.
func staleCommitterErr(err error) error {
	if errors.Is(err, storage.ErrHeightMismatch) {
		return localStateErr(err)
	}
	return err
}

// verifyCoalescedItemsMatchStaged checks that items is a well-formed,
// contiguous momentum sequence and that it is exactly the (height, hash)
// sequence staged in bc, so NomStore and the indexes are fed the same chain.
// It only reads bc and items; anchoring bc on the live frontier is checked
// separately under opMu.
func verifyCoalescedItemsMatchStaged(bc *storage.BatchCommitter, items []CoalescedMomentumItem) error {
	if bc.IsClosed() {
		return fmt.Errorf("%w: coalesced batch committer is already committed or aborted: %w",
			storage.ErrHeightMismatch, storage.ErrClosed)
	}
	staged := bc.StagedIdentifiers()
	if len(staged) != len(items) {
		return fmt.Errorf("%w: coalesced batch length %d != staged %d", storage.ErrHeightMismatch, len(items), len(staged))
	}
	for i, item := range items {
		if item.Detailed == nil || item.Detailed.Momentum == nil {
			return ErrNilMomentumTransaction
		}
		m := item.Detailed.Momentum
		if m.Height == 0 {
			return ErrInvalidHeight
		}
		if i > 0 {
			prev := items[i-1].Detailed.Momentum
			if m.Height != prev.Height+1 || m.PreviousHash != prev.Hash {
				return fmt.Errorf("%w: coalesced item %d does not extend %d", storage.ErrHeightMismatch, i, i-1)
			}
		}
		if id := m.Identifier(); id != staged[i] {
			return fmt.Errorf("%w: coalesced item %d is (%d,%s) but batch committer staged (%d,%s)",
				storage.ErrHeightMismatch, i, id.Height, id.Hash, staged[i].Height, staged[i].Hash)
		}
	}
	return nil
}

func patchHasSporkKey(p *storage.Patch) bool {
	if p == nil || p.Len() == 0 {
		return false
	}
	for _, entry := range p.Entries() {
		if _, ok := parseNomSporkKey(entry.Key); ok {
			return true
		}
	}
	return false
}

func (mp *MomentumPool) validateSingleSporkBeforeCommitLocked(height uint64, fullPatch *storage.Patch, hasSporkMut bool) error {
	if !hasSporkMut {
		if ok, unknownID := mp.sporkIdx.GotAllActiveSporksImplemented(height); !ok {
			return fmt.Errorf("%w: height=%d spork=%s", ErrUnknownActiveSpork, height, unknownID)
		}
		return nil
	}
	probe := mp.sporkIdx.Clone()
	if err := probe.ApplyPatch(height, fullPatch); err != nil {
		return err
	}
	if ok, unknownID := probe.GotAllActiveSporksImplemented(height); !ok {
		return fmt.Errorf("%w: height=%d spork=%s", ErrUnknownActiveSpork, height, unknownID)
	}
	return nil
}

func (mp *MomentumPool) validateBatchSporksBeforeCommitLocked(items []CoalescedMomentumItem) (bool, error) {
	hasSporkMut := false
	for _, item := range items {
		if patchHasSporkKey(item.FullPatch) {
			hasSporkMut = true
			break
		}
	}
	if !hasSporkMut {
		for _, item := range items {
			h := item.Detailed.Momentum.Height
			if ok, unknownID := mp.sporkIdx.GotAllActiveSporksImplemented(h); !ok {
				return false, fmt.Errorf("%w: height=%d spork=%s", ErrUnknownActiveSpork, h, unknownID)
			}
		}
		return false, nil
	}
	probe := mp.sporkIdx.Clone()
	for _, item := range items {
		h := item.Detailed.Momentum.Height
		if err := probe.ApplyPatch(h, item.FullPatch); err != nil {
			return true, err
		}
		if ok, unknownID := probe.GotAllActiveSporksImplemented(h); !ok {
			return true, fmt.Errorf("%w: height=%d spork=%s", ErrUnknownActiveSpork, h, unknownID)
		}
	}
	return true, nil
}

func (mp *MomentumPool) pruneStaleAccountPoolAfterCommit(newFrontierH uint64) []accountDeletionBatch {
	if mp.accountPool == nil || newFrontierH <= 1 || mp.accountPool.UncommittedBlockCount() == 0 {
		return nil
	}
	if !mp.sporkIdx.IsSporkActiveAt(newFrontierH, types.DynamicPlasmaSpork) {
		return nil
	}
	batches, _ := mp.accountPool.pruneStaleAtLiveFrontierDeferred(mp.GetFrontierMomentumStore)
	return batches
}

func (mp *MomentumPool) pruneAccountPoolAfterRollback() []accountDeletionBatch {
	if mp.accountPool == nil || mp.accountPool.UncommittedBlockCount() == 0 {
		return nil
	}
	batches, _ := mp.accountPool.pruneAfterRollbackAtLiveFrontierDeferred(mp.GetFrontierMomentumStore)
	return batches
}

// pruneExpiredAccountPoolAfterCommit prunes expired stalled user-block heads
// using the live canonical frontier height observed when pruning runs, so even
// an un-fenced concurrent RollbackTo cannot cause pruning against a stale height.
func (mp *MomentumPool) pruneExpiredAccountPoolAfterCommit() []accountDeletionBatch {
	if mp.accountPool == nil || !mp.accountPool.HasAnyUncommittedUserBlocks() {
		return nil
	}
	earliest := mp.accountPool.earliestExpiryHeight.Load()
	if earliest == 0 {
		return nil
	}
	view := mp.nomStore.AcquireView()
	if view == nil {
		return nil
	}
	curH := view.Height
	view.Release()
	if curH <= 1 || curH < earliest || !mp.sporkIdx.IsSporkActiveAt(curH, types.DynamicPlasmaSpork) {
		return nil
	}
	batches, _ := mp.accountPool.pruneExpiredAtLiveFrontierDeferred(mp.sporkIdx)
	return batches
}

func extractAccountAcks(blocks []*nom.AccountBlock) []cache.AccountAck {
	if len(blocks) == 0 {
		return nil
	}
	var out []cache.AccountAck
	for _, blk := range blocks {
		if blk == nil || types.IsEmbeddedAddress(blk.Address) || blk.MomentumAcknowledged.Height == 0 {
			continue
		}
		out = append(out, cache.AccountAck{
			Address:   blk.Address,
			AckHeight: blk.MomentumAcknowledged.Height,
		})
	}
	return out
}

type batchZnnKVReader struct {
	base      *storage.FrontierView
	overrides map[types.Address]common.Uint256
}

func (b *batchZnnKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	if addr, ok := parseNomZnnBalanceKey(key); ok && b.overrides != nil {
		if bal, has := b.overrides[addr]; has {
			if bal.IsZero() {
				return nil, nil, storage.ErrNotFound
			}
			b32 := bal.ToBytes32()
			return b32[:], sharedNopCloser, nil
		}
	}
	return b.base.Get(key)
}

func (b *batchZnnKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return b.base.NewIter(lower, upper)
}

func (b *batchZnnKVReader) recordPatch(p *storage.Patch) {
	if p == nil || p.Len() == 0 {
		return
	}
	for _, entry := range p.Entries() {
		addr, ok := parseNomZnnBalanceKey(entry.Key)
		if !ok {
			continue
		}
		if b.overrides == nil {
			b.overrides = make(map[types.Address]common.Uint256, 8)
		}
		if entry.Deleted {
			b.overrides[addr] = common.ZeroUint256()
			continue
		}
		if bal, err := decodeZnnBalance32(entry.Value); err == nil {
			b.overrides[addr] = bal
		}
	}
}

// joinRollbackErr reports origErr as a local failure when the compensating
// rollback (rbErr == nil) restored the pre-commit state, and escalates to
// ErrCanonicalStateUncertain when it did not.
func joinRollbackErr(origErr, rbErr error) error {
	if rbErr == nil {
		return localStateErr(origErr)
	}
	return errors.Join(ErrCanonicalStateUncertain, rbErr, origErr)
}

func (mp *MomentumPool) rollbackNomAndIndexesLocked() error {
	mp.rollbackSeq.Add(1)
	defer mp.rollbackSeq.Add(1)
	if err := mp.nomStore.Pop(); err != nil {
		return err
	}
	view := mp.nomStore.AcquireView()
	if view == nil {
		return storage.ErrClosed
	}
	defer view.Release()
	sporkErr := mp.sporkIdx.RollbackToView(view)
	delegErr := mp.delegIdx.RollbackToView(view)
	timeErr := mp.timeIdx.ResyncTo(view, types.HashHeight{Hash: view.Hash, Height: view.Height})
	return errors.Join(sporkErr, delegErr, timeErr)
}

// rollbackCoalescedBatchLocked reverts a coalesced batch that bc.Commit() has
// already published when publishing its staged indexes or writing its prepared
// ChainCache batch failed. It pops NomStore back to baseHeight (the pre-batch
// frontier) in one PopTo and resyncs SporkIndex, DelegationIndex,
// TimestampIndex, and ChainCache to that view. ChainCache is never written
// ahead of NomStore, so it is at most at the batch tip and usually still at
// baseHeight.
// CommitCoalescedBatch has not advanced finality for the batch yet. If the
// watermark is past baseHeight anyway, PopTo fails. Caller holds opMu and has
// released any pre-commit FrontierView, and reports ErrCanonicalStateUncertain
// whatever this returns.
func (mp *MomentumPool) rollbackCoalescedBatchLocked(baseHeight uint64) error {
	return mp.popAndSyncLocked(baseHeight, false)
}

// undoSporkBatchLocked reverts the SporkIndex advance CommitCoalescedBatch made
// before a failed bc.Commit() (the only derived update applied in place before
// publication), back to view, the unchanged NomStore frontier. Caller holds
// opMu.
func (mp *MomentumPool) undoSporkBatchLocked(view *storage.FrontierView) error {
	mp.rollbackSeq.Add(1)
	defer mp.rollbackSeq.Add(1)
	return mp.resyncSporkIndexLocked(view)
}

// resyncIndexesToViewLocked resyncs every derived index and the ChainCache to
// view (the unchanged NomStore frontier) after a batch found one of them out
// of sync, so a retry of the same batch can commit. Caller holds opMu.
func (mp *MomentumPool) resyncIndexesToViewLocked(view *storage.FrontierView) error {
	mp.rollbackSeq.Add(1)
	defer mp.rollbackSeq.Add(1)
	frontier := types.HashHeight{Hash: view.Hash, Height: view.Height}
	delegErr := mp.delegIdx.RollbackToView(view)
	timeErr := mp.timeIdx.ResyncTo(view, frontier)
	cacheErr := mp.resyncChainCacheLocked(frontier)
	var sporkErr error
	if cacheErr == nil {
		sporkErr = mp.resyncSporkIndexLocked(view)
	}
	return errors.Join(delegErr, timeErr, cacheErr, sporkErr)
}

// resyncSporkIndexLocked rolls SporkIndex back (or rebuilds it) to view and
// restores spork activation heights from ChainCache when the rebuilt index
// lost its full history. ChainCache must already be at view.
func (mp *MomentumPool) resyncSporkIndexLocked(view *storage.FrontierView) error {
	if err := mp.sporkIdx.RollbackToView(view); err != nil {
		return err
	}
	if mp.chainCache != nil && !mp.sporkIdx.HasFullHistory() && view.Height > 0 {
		return mp.sporkIdx.PopulateActivatedHeightsFromCache(mp.chainCache)
	}
	return nil
}

// resyncChainCacheLocked brings ChainCache to exactly target, the current
// NomStore frontier: a PopTo when ChainCache is ahead on the same chain, and a
// ChainCache.Init (common-ancestor search, then backfill or rebuild from
// NomStore) otherwise. It fails unless ChainCache ends at target.
func (mp *MomentumPool) resyncChainCacheLocked(target types.HashHeight) error {
	cc := mp.chainCache
	if cc == nil {
		return nil
	}
	if cc.Height() == target.Height && cc.Hash() == target.Hash {
		return nil
	}
	if cc.Height() > target.Height {
		if err := cc.PopTo(target.Height); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return err
		}
		if cc.Height() == target.Height && cc.Hash() == target.Hash {
			return nil
		}
	}
	if _, err := cc.Init(&nomMomentumSource{store: mp.nomStore}); err != nil {
		return err
	}
	if cc.Height() != target.Height || cc.Hash() != target.Hash {
		return fmt.Errorf("%w: chain cache resynced to (%d,%s), want (%d,%s)",
			ErrIndexOutOfSync, cc.Height(), cc.Hash(), target.Height, target.Hash)
	}
	return nil
}

func (mp *MomentumPool) popAndSyncLocked(targetHeight uint64, singlePop bool) error {
	mp.rollbackSeq.Add(1)
	defer mp.rollbackSeq.Add(1)
	if singlePop {
		if err := mp.nomStore.Pop(); err != nil {
			return err
		}
	} else {
		if err := mp.nomStore.PopTo(targetHeight); err != nil {
			return err
		}
	}
	if err := mp.syncIndexesAfterPopLocked(targetHeight); err != nil {
		return errors.Join(ErrCanonicalStateUncertain, err)
	}
	mp.accountPoolNeedsPrune.Store(true)
	return nil
}

// Pop reverts the frontier momentum by 1 height, enforcing FinalityWatermark
// across NomStore, SporkIndex, TimestampIndex, and ChainCache, and notifying
// DeleteMomentum listeners outside all locks.
func (mp *MomentumPool) Pop() error {
	mp.opMu.Lock()
	if mp.closed.Load() {
		mp.opMu.Unlock()
		return ErrMomentumPoolClosed
	}

	curH := mp.nomStore.Height()
	if curH == 0 {
		mp.opMu.Unlock()
		return storage.ErrEmptyStore
	}
	if curH <= mp.nomStore.FinalizedHeight() {
		mp.opMu.Unlock()
		return storage.ErrBelowFinalizedHeight
	}

	popped, err := mp.loadMomentumAtLocked(curH)
	if err != nil {
		mp.opMu.Unlock()
		return err
	}

	targetH := curH - 1
	if err := mp.popAndSyncLocked(targetH, true); err != nil {
		mp.opMu.Unlock()
		return err
	}
	mp.opMu.Unlock()

	var apBatches []accountDeletionBatch
	if mp.accountPool != nil && !mp.accountPool.ReorgWindowOpen() {
		mp.accountPoolNeedsPrune.Store(false)
		mp.accountPool.consumeRollbackPruneDirty()
		mp.accountPool.consumeForceAddDirty()
		apBatches = mp.pruneAccountPoolAfterRollback()
	}
	mp.notifyDelete(popped)
	if mp.accountPool != nil && len(apBatches) > 0 {
		mp.accountPool.notifyDeletionBatches(apBatches)
	}
	return nil
}

// RollbackTo reverts the canonical chain down to targetHeight, enforcing
// FinalityWatermark before mutating any state, synchronizing SporkIndex,
// TimestampIndex, and ChainCache, and notifying DeleteMomentum listeners in
// descending height order outside all locks.
func (mp *MomentumPool) RollbackTo(targetHeight uint64) error {
	ev, err := mp.RollbackToDeferred(targetHeight)
	if err != nil {
		return err
	}
	ev.Notify()
	return nil
}

// RollbackToDeferred performs the exact same canonical rollback as RollbackTo
// under opMu, returning DeferredChainEvents so callers holding L1 AcquireInsert()
// can fire listeners strictly after ReleaseInsert() or discard them if the
// rollback is subsequently reversed.
func (mp *MomentumPool) RollbackToDeferred(targetHeight uint64) (*DeferredChainEvents, error) {
	mp.opMu.Lock()
	if mp.closed.Load() {
		mp.opMu.Unlock()
		return nil, ErrMomentumPoolClosed
	}

	curH := mp.nomStore.Height()
	if targetHeight >= curH {
		mp.opMu.Unlock()
		return nil, nil
	}
	if targetHeight < mp.nomStore.FinalizedHeight() {
		mp.opMu.Unlock()
		return nil, storage.ErrBelowFinalizedHeight
	}

	popped := make([]*nom.Momentum, 0, curH-targetHeight)
	for h := curH; h > targetHeight; h-- {
		m, err := mp.loadMomentumAtLocked(h)
		if err != nil {
			mp.opMu.Unlock()
			return nil, err
		}
		popped = append(popped, m)
	}

	if err := mp.popAndSyncLocked(targetHeight, false); err != nil {
		mp.opMu.Unlock()
		return nil, err
	}
	mp.opMu.Unlock()

	var apBatches []accountDeletionBatch
	if mp.accountPool != nil && !mp.accountPool.ReorgWindowOpen() {
		mp.accountPoolNeedsPrune.Store(false)
		mp.accountPool.consumeRollbackPruneDirty()
		mp.accountPool.consumeForceAddDirty()
		apBatches = mp.pruneAccountPoolAfterRollback()
	}

	return &DeferredChainEvents{
		mp:        mp,
		deleted:   popped,
		apBatches: apBatches,
	}, nil
}

func (mp *MomentumPool) loadMomentumAtLocked(height uint64) (*nom.Momentum, error) {
	view := mp.nomStore.AcquireView()
	if view == nil {
		return nil, ErrMomentumPoolClosed
	}
	defer view.Release()
	ms := NewMomentumStoreReader(view, nil, nil, nil)
	return ms.ByHeight(height)
}

func (mp *MomentumPool) syncIndexesAfterPopLocked(targetHeight uint64) error {
	mp.frontierHdrCache.Store(nil)
	view := mp.nomStore.AcquireView()
	if view == nil {
		return ErrMomentumPoolClosed
	}
	defer view.Release()
	if view.Height != targetHeight {
		return fmt.Errorf("%w: store frontier %d after pop, want %d", ErrIndexOutOfSync, view.Height, targetHeight)
	}
	frontier := types.HashHeight{Hash: view.Hash, Height: view.Height}
	delegErr := mp.delegIdx.RollbackToView(view)
	// Verify the full (Height, Hash) identifier, rebuilding from NomStore when
	// the index is behind or its retained hash history cannot vouch for it.
	timeErr := mp.timeIdx.ResyncTo(view, frontier)
	if err := errors.Join(delegErr, timeErr); err != nil {
		return err
	}
	if err := mp.resyncChainCacheLocked(frontier); err != nil {
		return err
	}
	return mp.resyncSporkIndexLocked(view)
}

// Close marks mp closed and releases underlying VersionedStore / ChainCache
// snapshot references idempotently (without closing caller-owned KVEngines).
func (mp *MomentumPool) Close() error {
	mp.opMu.Lock()
	defer mp.opMu.Unlock()
	if mp.closed.Swap(true) {
		return nil
	}
	var firstErr error
	if mp.chainCache != nil {
		if err := mp.chainCache.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if mp.nomStore != nil {
		if err := mp.nomStore.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ensureMomentumFrontierPatch clones changes (or allocates an empty patch) and
// writes the momentum's 3 canonical Store Version Keys ([0x00], [0x01]||hash,
// [0x02]||be_u64(height)) so VersionedStore.Add always persists complete state.
func ensureMomentumFrontierPatch(m *nom.Momentum, changes *storage.Patch) (*storage.Patch, error) {
	p := storage.NewPatch()
	if changes != nil {
		p = changes.Clone()
	}

	momBytes, err := m.SerializeProto()
	if err != nil {
		return nil, err
	}
	hhBytes := nom.SerializeHashHeightProto(m.Identifier())

	var hashKey [1 + types.HashSize]byte
	hashKey[0] = PrefixHeightByHash
	copy(hashKey[1:], m.Hash[:])

	var heightVal [8]byte
	binary.BigEndian.PutUint64(heightVal[:], m.Height)

	var heightKey [9]byte
	heightKey[0] = PrefixEntryByHeight
	copy(heightKey[1:9], heightVal[:])

	p.Put([]byte{KeyFrontierIdentifier}, hhBytes)
	p.Put(hashKey[:], heightVal[:])
	p.Put(heightKey[:], momBytes)
	return p, nil
}

// NewNomMomentumSource returns a cache.MomentumSource (also implementing
// cache.PruneTargetSource) backed by store for offline/startup ChainCache
// reconciliation and backfill. Returns nil when store is nil.
func NewNomMomentumSource(store *storage.VersionedStore) cache.MomentumSource {
	if store == nil {
		return nil
	}
	return &nomMomentumSource{store: store}
}

// nomMomentumSource adapts *storage.VersionedStore to cache.MomentumSource.
type nomMomentumSource struct {
	store *storage.VersionedStore
}

func (s *nomMomentumSource) FrontierHeight() uint64 {
	return s.store.Height()
}

func (s *nomMomentumSource) HashAtHeight(height uint64) (types.Hash, error) {
	return s.store.HashAtHeight(height)
}

func (s *nomMomentumSource) ForwardPatchAtHeight(height uint64) (*storage.Patch, error) {
	return s.store.GetForwardPatch(height)
}

// PruneTargetsAtHeight implements cache.PruneTargetSource so ChainCache.Init()
// backfill folds per-account baseline-preserving prunes inline at every height
// (P1-02).
func (s *nomMomentumSource) PruneTargetsAtHeight(height uint64) ([]cache.AccountAck, error) {
	view := s.store.AcquireView()
	if view == nil {
		return nil, storage.ErrClosed
	}
	defer view.Release()

	ms := NewMomentumStoreReader(view, nil, nil, nil)
	m, err := ms.ByHeight(height)
	if err != nil || m == nil || len(m.Content) == 0 {
		return nil, err
	}
	var out []cache.AccountAck
	for _, hdr := range m.Content {
		if types.IsEmbeddedAddress(hdr.Address) {
			continue
		}
		blk, err := ms.GetAccountStore(hdr.Address).ByHash(hdr.Hash)
		if err != nil {
			return nil, err
		}
		if blk != nil && blk.MomentumAcknowledged.Height > 0 {
			out = append(out, cache.AccountAck{
				Address:   blk.Address,
				AckHeight: blk.MomentumAcknowledged.Height,
			})
		}
	}
	return out, nil
}

// overlayKVReader adapts a *storage.FlatOverlay into a read-only storage.KVReader
// so reconstructed historical or uncommitted views cannot be mutated by callers.
type overlayKVReader struct {
	ov *storage.FlatOverlay
}

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

var sharedNopCloser io.Closer = nopCloser{}

func (r *overlayKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	val, ok, err := r.ov.Get(key)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, storage.ErrNotFound
	}
	return val, sharedNopCloser, nil
}

func (r *overlayKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return r.ov.NewIter(lower, upper)
}
