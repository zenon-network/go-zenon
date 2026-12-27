package storage

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Physical top-level key prefixes in VersionedStore (spec/03 §4.2).
const (
	PrefixFrontier byte = 0x55 // [0x55] || logicalKey
	PrefixPatch    byte = 0x66 // [0x66] || be_u64(height)
	PrefixRollback byte = 0x77 // [0x77] || be_u64(height)
	PrefixMetadata byte = 0x6d // [0x6d] || metaKey

	frontierLiveTag byte = 0x01 // tag prefix when PreserveEmptyValues is enabled

	viewStripeMask  = 31
	viewStripeCount = viewStripeMask + 1

	pendingDrainSoftLimit  = 256
	pendingDrainHardLimit  = 512
	pendingMaxYieldAttempt = 4

	idleCloserQuietPeriod    = 100 * time.Millisecond
	idleCloserRetryPeriod    = 25 * time.Millisecond
	idleCloserMaxRetryPeriod = 100 * time.Millisecond
)

// Internal metadata keys live under [PrefixMetadata, 0x00, ...] so they never
// collide with user metadata keys such as "genesis-spork-address".
var metaFrontierKey = []byte{PrefixMetadata, 0x00, 'f'}

func makeHeightKey(prefix byte, height uint64) [9]byte {
	var buf [9]byte
	buf[0] = prefix
	binary.BigEndian.PutUint64(buf[1:9], height)
	return buf
}

func makeHeightHashMetaKey(height uint64) [11]byte {
	var buf [11]byte
	buf[0] = PrefixMetadata
	buf[1] = 0x00
	buf[2] = 'h'
	binary.BigEndian.PutUint64(buf[3:11], height)
	return buf
}

// VersionedOptions configures a VersionedStore instance.
type VersionedOptions struct {
	// FullDelete translates logical Delete(k) into native physical
	// Batch.Delete([0x55]||k) so LSM compactions reclaim tombstones.
	// Default: true (via DefaultVersionedOptions).
	FullDelete bool

	// PreserveEmptyValues tags every live frontier value as [0x01 || payload]
	// while using native physical Delete([0x55]||k), making live 0-byte values
	// (such as ChainCache delete markers) 100% unambiguous from absent keys.
	PreserveEmptyValues bool

	// StoreForwardPatches persists [0x66]||be_u64(h) forward patches on Add.
	// Default: true (via DefaultVersionedOptions).
	StoreForwardPatches bool

	// RollbackLimit bounds how many trailing rollback patches [0x77] are kept
	// (0 keeps all patches/rollbacks for nom; 100 for ChainCache).
	RollbackLimit uint64

	// SyncWrites controls whether batch commits request fsync on the KVEngine.
	SyncWrites bool

	// HotCache is an optional write-through HotStateCache kept strictly
	// coherent across Add, Pop, and BatchCommitter.Commit.
	HotCache *HotStateCache

	// KnownNewKey, when non-nil, classifies logical keys guaranteed by the
	// caller's storage protocol to never exist in the committed store prior to
	// a Put mutation (such as Zenon's write-once hash/height indexes). For Put
	// mutations matching KnownNewKey (when not already staged in BatchCommitter),
	// Add and BatchCommitter.Stage record rollback Delete(k) directly without
	// probing HotStateCache or the backing KVEngine snapshot.
	//
	// The predicate must never match a key that can be overwritten: Pop would
	// then delete the key instead of restoring its prior value. A classifier is
	// therefore only valid for the key layout it was written for; the nom store
	// sets IsNomKnownNewKey explicitly.
	//
	// Add calls it while holding commitMu (BatchCommitter.Stage does not), so
	// it must be a pure predicate: it must not call SetFinalizedHeight or any
	// mutating method on the same VersionedStore, since commitMu is not
	// reentrant.
	// Default: nil (via DefaultVersionedOptions), so every Put reads the prior
	// value and the rollback patch is exact for any key layout.
	KnownNewKey func(logicalKey []byte) bool
}

// DefaultVersionedOptions returns the standard VersionedStore options (native
// physical deletes enabled, forward patches persisted, unlimited history).
//
// KnownNewKey stays nil: a layout-specific classifier would silently drop the
// prior value of any key it misclassifies (for example a 33-byte key starting
// with 0x05 in a non-nom store). The nom store opts in with
// KnownNewKey = IsNomKnownNewKey.
func DefaultVersionedOptions() VersionedOptions {
	return VersionedOptions{
		FullDelete:          true,
		StoreForwardPatches: true,
	}
}

// VersionedStore manages a height-indexed frontier ([0x55]), forward patches
// ([0x66]), inverse rollback patches ([0x77]), metadata ([0x6d]), finality
// watermark, optional write-through HotStateCache, and lock-free MVCC
// FrontierView snapshots over a KVEngine.
//
// Concurrency model (OWNERSHIP.tsv):
//   - Mutations (Add, Pop, PopTo, BatchCommitter.Commit, Prune*, ResetAll,
//     Close) and FinalityWatermark advancement (SetFinalizedHeight) serialize
//     on commitMu (lock rank L5).
//   - Readers call AcquireView() completely lock-free using atomic.Pointer and
//     per-P cache-line-padded acquire slots + striped refcounts (zero mutexes,
//     zero shared cache-line bouncing).
type VersionedStore struct {
	engine KVEngine
	opts   VersionedOptions

	commitMu sync.Mutex // lock rank L5: serializes writes & Pop
	closed   bool
	height   uint64
	hash     types.Hash
	current  *FrontierView // writer-owned mirror of frontierPtr under commitMu

	// Writer-only scratch buffers and deferred 2-phase QSBR retirement queues
	// guarded by commitMu (drained synchronously only in Close after closed=true).
	writeKeyBuf   [128]byte
	writeValBuf   [128]byte
	lookupScratch []byte
	heightKeyBuf  [9]byte
	hashMetaBuf   [11]byte
	hhBuf         [40]byte
	pending       [2][]*FrontierView

	// Read-mostly lock-free frontier publication & epoch state (own cache line).
	_               [64]byte
	frontierPtr     atomic.Pointer[FrontierView]
	curPhase        atomic.Uint64 // 0 or 1; flipped only under commitMu (or Close)
	closedFlag      atomic.Bool
	mutationSeq     atomic.Uint64 // even when quiescent, odd while updating HotCache + FrontierView
	finalizedHeight atomic.Uint64 // stored only under commitMu; lock-free loads
	_               [24]byte

	// Intrusive lock-free Treiber stack of retired views whose refcount reached 0
	// on a reader goroutine, paired with an idle-debounced TaskGroup closer so
	// active commits never contend with the closer on Pebble's DB mutex while
	// idle stores drain both pending QSBR views and readyClose promptly.
	readyClose      atomic.Pointer[FrontierView]
	lastPublishNano atomic.Int64 // monotonic ns since startTime (0 = no publish yet)
	activeWriters   atomic.Int32 // >0 while Add/Pop/PopTo/Commit is in flight
	hasPending      atomic.Bool  // true iff pending[0] or pending[1] non-empty
	startTime       time.Time
	closerTG        *common.TaskGroup
	closeNotify     chan struct{} // buffered(1), non-blocking wakeup for idleCloserLoop
	_               [12]byte

	// Per-P cache-line-padded two-phase reader acquire-section counters.
	slots [viewStripeCount]viewAcquireSlot

	// finalityTestHook is a test-only seam and is always nil in production.
	// In-package tests set it before sharing the store; SetFinalizedHeight
	// calls it at each finalityStage so tests can order a finality advance
	// against a concurrent commit without sleeping. Kept last so it does not
	// shift the padded hot fields above.
	finalityTestHook func(stage finalityStage, height uint64)
}

// finalityStage identifies where SetFinalizedHeight calls finalityTestHook.
type finalityStage uint8

const (
	// finalityStageLocking: past the lock-free no-op fast path, immediately
	// before commitMu.Lock.
	finalityStageLocking finalityStage = iota + 1
	// finalityStageDecided: holding commitMu, after the advance was applied
	// or ignored.
	finalityStageDecided
)

// NewVersionedStore opens or initializes a VersionedStore over engine.
// If frontier metadata already exists in engine, the committed height and hash
// are restored automatically.
func NewVersionedStore(engine KVEngine, opts VersionedOptions) (*VersionedStore, error) {
	if engine == nil {
		return nil, errors.New("storage: nil KVEngine")
	}
	// PreserveEmptyValues always relies on native physical Delete([0x55]||k).
	if opts.PreserveEmptyValues {
		opts.FullDelete = true
	}

	s := &VersionedStore{
		engine:        engine,
		opts:          opts,
		lookupScratch: make([]byte, 0, 128),
	}

	// Restore persisted frontier metadata if present.
	raw, closer, err := engine.Get(metaFrontierKey)
	if err == nil {
		hhBytes := cloneBytes(raw)
		closeErr := closer.Close()
		if closeErr != nil {
			return nil, closeErr
		}
		hh, decErr := types.HashHeightFromBytes(hhBytes)
		if decErr != nil {
			return nil, decErr
		}
		s.height = hh.Height
		s.hash = hh.Hash
	} else {
		if closer != nil {
			_ = closer.Close()
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}

	view := newFrontierView(s, s.height, s.hash, 0, engine.NewSnapshot(), opts.PreserveEmptyValues, opts.FullDelete)
	s.current = view
	s.frontierPtr.Store(view)
	s.startTime = time.Now()
	s.closeNotify = make(chan struct{}, 1)
	s.closerTG = common.NewTaskGroup(context.Background())
	s.closerTG.Go(s.idleCloserLoop)
	return s, nil
}

// HotCache returns the configured HotStateCache (may be nil).
func (s *VersionedStore) HotCache() *HotStateCache {
	return s.opts.HotCache
}

// HotEpochValid reports whether HotStateCache currently matches view's commit
// epoch and no store mutation is in progress.
func (s *VersionedStore) HotEpochValid(view *FrontierView) bool {
	if s == nil || view == nil || s.closedFlag.Load() {
		return false
	}
	seq := s.mutationSeq.Load()
	return seq == view.epoch && seq&1 == 0
}

// HotEpochCheck returns a closure reporting whether HotStateCache remains
// coherent with view's commit epoch (suitable for FlatOverlay.SetHotEpochCheck).
func (s *VersionedStore) HotEpochCheck(view *FrontierView) func() bool {
	return func() bool {
		return s.HotEpochValid(view)
	}
}

func (s *VersionedStore) beginHotMutation() uint64 {
	return s.mutationSeq.Add(1) + 1
}

func (s *VersionedStore) endHotMutation(nextEpoch uint64) {
	s.mutationSeq.Store(nextEpoch)
}

// AcquireView returns the current committed FrontierView with its striped
// reference count incremented. Completely lock-free: zero mutexes and zero
// shared atomic cache-line bouncing across cores. Callers MUST call
// view.Release() once finished. Returns nil if the store has been closed.
func (s *VersionedStore) AcquireView() *FrontierView {
	if s.closedFlag.Load() {
		return nil
	}
	idx := acquireStripeIdx(viewStripeMask)
	slot := &s.slots[idx]
	var p uint64
	for {
		p = s.curPhase.Load() & 1
		slot.active[p].Add(1)
		if s.curPhase.Load()&1 == p {
			break
		}
		slot.active[p].Add(-1)
		if s.closedFlag.Load() {
			return nil
		}
	}
	v := s.frontierPtr.Load()
	if v != nil {
		v.stripes[idx].count.Add(1)
	}
	slot.active[p].Add(-1)
	return v
}

// Frontier returns the current committed (Hash, Height) without taking commitMu.
func (s *VersionedStore) Frontier() types.HashHeight {
	v := s.frontierPtr.Load()
	if v == nil {
		return types.ZeroHashHeight
	}
	return types.HashHeight{Hash: v.Hash, Height: v.Height}
}

// Height returns the current committed frontier height.
func (s *VersionedStore) Height() uint64 {
	return s.Frontier().Height
}

// SetFinalizedHeight advances the monotonic FinalityWatermark (spec/02 §5.3
// Seam 4). Pop and PopTo refuse to roll back below this height with
// ErrBelowFinalizedHeight, and ResetAll refuses while it is non-zero.
//
// The watermark moves to height iff FinalizedHeight() < height <= Height(),
// evaluated atomically under commitMu; every other call is a no-op that keeps
// the current watermark (spec model Law 19, vs_set_finalized). Together with
// Pop/PopTo/ResetAll never moving the frontier below the watermark, this keeps
// FinalizedHeight() <= Height() for as long as the store is open, so a
// finalized height always names a committed momentum (HashAtHeight succeeds
// for it).
//
// Advancement serializes on commitMu (LUP-210, #83). Pop, PopTo and ResetAll
// check the watermark and commit their batch inside one commitMu critical
// section, so an advance can never land between that check and that commit.
// It is ordered either before the rollback, which is then refused if it would
// cross the new watermark, or after the rollback has committed, in which case
// it is checked against the rolled-back height. A finality notification
// computed from a frontier that a rollback has since removed is therefore
// ignored: if PopTo(95) wins commitMu at height 100 with the watermark at 90,
// a waiting SetFinalizedHeight(98) leaves the watermark at 90 instead of
// finalizing a height that no longer exists.
//
// Lock order (OWNERSHIP.tsv): this takes only commitMu (rank L5), so callers
// may hold locks ordered before it, such as chainInsertMu (L1) or
// MomentumPool.opMu. commitMu is not reentrant and is not the leaf: mutations
// take HotStateCache shard locks (rank L6, the leaf) while holding it, and Add
// also calls the configurable VersionedOptions.KnownNewKey while holding it.
// Code that runs under commitMu, KnownNewKey predicates included, must not
// call SetFinalizedHeight or any mutating method on the same store.
func (s *VersionedStore) SetFinalizedHeight(height uint64) {
	// Lock-free no-op fast path: the watermark only ever grows, so a height at
	// or below an observed value can never become an advance. Duplicate and
	// stale finality notifications therefore never wait behind a commit.
	if height <= s.finalizedHeight.Load() {
		return
	}
	hook := s.finalityTestHook
	if hook != nil {
		hook(finalityStageLocking, height)
	}
	s.commitMu.Lock()
	// All writers of finalizedHeight and s.height hold commitMu, so this check
	// and store are atomic with respect to every rollback and commit.
	if height > s.finalizedHeight.Load() && height <= s.height {
		s.finalizedHeight.Store(height)
	}
	if hook != nil {
		hook(finalityStageDecided, height)
	}
	s.commitMu.Unlock()
}

// FinalizedHeight returns the current FinalityWatermark height via a lock-free
// atomic load. The value is monotonic, but outside commitMu it is only a
// snapshot: Pop, PopTo and ResetAll re-check it under commitMu before mutating.
// It is not loaded atomically with Height(), so a lock-free caller comparing
// the two must allow for a concurrent commit between the loads.
func (s *VersionedStore) FinalizedHeight() uint64 {
	return s.finalizedHeight.Load()
}

func (s *VersionedStore) allSlotsZero(phase uint64) bool {
	for i := range s.slots {
		if s.slots[i].active[phase].Load() != 0 {
			return false
		}
	}
	return true
}

// stepDrainPendingLocked advances the non-blocking 2-phase QSBR retirement
// state machine with ZERO spinning, yielding, or reader-side mutex contention.
// Caller must hold commitMu (or own exclusive writer state in Close).
func (s *VersionedStore) stepDrainPendingLocked(dst []*FrontierView) []*FrontierView {
	p := s.curPhase.Load() & 1
	other := p ^ 1

	if s.allSlotsZero(other) {
		if len(s.pending[other]) > 0 {
			dst = append(dst, s.pending[other]...)
			clear(s.pending[other])
			if cap(s.pending[other]) > pendingDrainHardLimit*2 {
				s.pending[other] = nil
			} else {
				s.pending[other] = s.pending[other][:0]
			}
		}
		if len(s.pending[p]) > 0 {
			s.curPhase.Store(other)
			if s.allSlotsZero(p) {
				dst = append(dst, s.pending[p]...)
				clear(s.pending[p])
				if cap(s.pending[p]) > pendingDrainHardLimit*2 {
					s.pending[p] = nil
				} else {
					s.pending[p] = s.pending[p][:0]
				}
			}
		}
	}
	s.hasPending.Store(len(s.pending[0]) > 0 || len(s.pending[1]) > 0)
	return dst
}

func (s *VersionedStore) signalCloser() {
	if s.closeNotify != nil {
		select {
		case s.closeNotify <- struct{}{}:
		default:
		}
	}
}

func (s *VersionedStore) stampWriterActivity() {
	now := int64(time.Since(s.startTime))
	if now <= 0 {
		now = 1
	}
	s.lastPublishNano.Store(now)
}

func (s *VersionedStore) beginWriter() {
	s.activeWriters.Add(1)
	s.stampWriterActivity()
}

func (s *VersionedStore) endWriter() {
	s.stampWriterActivity()
	s.activeWriters.Add(-1)
}

func (s *VersionedStore) quietRemaining() time.Duration {
	last := s.lastPublishNano.Load()
	if last == 0 {
		return 0
	}
	elapsed := time.Duration(int64(time.Since(s.startTime)) - last)
	if elapsed >= idleCloserQuietPeriod {
		return 0
	}
	return idleCloserQuietPeriod - elapsed
}

// drainIdleOnce performs one non-blocking idle reclamation pass: proves no
// writer is actively committing via activeWriters + commitMu.TryLock() +
// quietRemaining(), steps quiescent QSBR pending views under commitMu (retiring
// them outside commitMu), and drains readyClose. Returns (moreWork, contended).
func (s *VersionedStore) drainIdleOnce() (moreWork, contended bool) {
	if s.closedFlag.Load() {
		return false, false
	}
	if s.activeWriters.Load() > 0 {
		return true, true
	}
	if !s.commitMu.TryLock() {
		return true, true
	}
	if s.closed {
		s.commitMu.Unlock()
		return false, false
	}
	if s.activeWriters.Load() > 0 || s.quietRemaining() > 0 {
		s.commitMu.Unlock()
		return true, true
	}

	var buf [8]*FrontierView
	var toRetire []*FrontierView
	if s.hasPending.Load() {
		toRetire = s.stepDrainPendingLocked(buf[:0])
		if len(s.pending[0]) > 0 || len(s.pending[1]) > 0 {
			toRetire = s.stepDrainPendingLocked(toRetire)
		}
	}
	stillPending := len(s.pending[0]) > 0 || len(s.pending[1]) > 0
	s.commitMu.Unlock()

	for _, v := range toRetire {
		v.retire()
	}
	s.drainReadyClose()
	return stillPending || s.hasPending.Load() || s.readyClose.Load() != nil, false
}

// idleCloserLoop runs under s.closerTG (common.TaskGroup) and reclaims deferred
// readyClose/pending snapshots ONLY when no writer is active and the store has
// been quiet for at least idleCloserQuietPeriod, backing off (25ms -> 50ms ->
// 100ms) while writers are active so it never contends on Pebble's DB mutex.
func (s *VersionedStore) idleCloserLoop(ctx context.Context) {
	var timer *time.Timer
	var timerC <-chan time.Time
	retryDelay := idleCloserRetryPeriod
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerC = nil
		}
	}
	armTimer := func(d time.Duration) {
		if timer == nil {
			timer = time.NewTimer(d)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d)
		}
		timerC = timer.C
	}
	nextBackoff := func() time.Duration {
		d := retryDelay
		if retryDelay < idleCloserMaxRetryPeriod {
			retryDelay *= 2
			if retryDelay > idleCloserMaxRetryPeriod {
				retryDelay = idleCloserMaxRetryPeriod
			}
		}
		return d
	}
	defer stopTimer()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.closeNotify:
			if timerC == nil {
				if s.activeWriters.Load() > 0 {
					armTimer(nextBackoff())
					continue
				}
				rem := s.quietRemaining()
				if rem <= 0 {
					more, contended := s.drainIdleOnce()
					if contended {
						armTimer(nextBackoff())
					} else {
						retryDelay = idleCloserRetryPeriod
						if more {
							armTimer(retryDelay)
						}
					}
				} else {
					armTimer(rem)
				}
			}
		case <-timerC:
			timerC = nil
			if s.activeWriters.Load() > 0 {
				armTimer(nextBackoff())
				continue
			}
			rem := s.quietRemaining()
			if rem > 0 {
				armTimer(rem)
				continue
			}
			more, contended := s.drainIdleOnce()
			if contended {
				armTimer(nextBackoff())
			} else {
				retryDelay = idleCloserRetryPeriod
				if more {
					armTimer(retryDelay)
				}
			}
		}
	}
}

func (s *VersionedStore) pushReadyClose(v *FrontierView) {
	for {
		head := s.readyClose.Load()
		v.nextClose = head
		if s.readyClose.CompareAndSwap(head, v) {
			break
		}
	}
	s.signalCloser()
}

func (s *VersionedStore) drainReadyClose() {
	head := s.readyClose.Swap(nil)
	for head != nil {
		next := head.nextClose
		head.nextClose = nil
		if head.snap != nil {
			_ = head.snap.Close()
		}
		head = next
	}
}

func (s *VersionedStore) publishViewLocked(height uint64, hash types.Hash, epoch uint64) {
	s.stampWriterActivity()

	s.drainReadyClose()
	newView := newFrontierView(s, height, hash, epoch, s.engine.NewSnapshot(), s.opts.PreserveEmptyValues, s.opts.FullDelete)

	old := s.frontierPtr.Swap(newView)
	s.current = newView
	s.height = height
	s.hash = hash

	if old != nil {
		var buf [4]*FrontierView
		p := s.curPhase.Load() & 1
		s.pending[p] = append(s.pending[p], old)
		s.hasPending.Store(true)
		toRetire := s.stepDrainPendingLocked(buf[:0])
		for _, v := range toRetire {
			v.retire()
		}
		// P1-10: bound deferred-retirement backlog if an unusually long reader
		// preemption accumulated many views, without re-introducing unbounded
		// busy-yield stalls under oversubscription.
		if len(s.pending[0])+len(s.pending[1]) > pendingDrainSoftLimit {
			toRetire = s.stepDrainPendingLocked(buf[:0])
			for _, v := range toRetire {
				v.retire()
			}
			for attempts := 0; attempts < pendingMaxYieldAttempt && len(s.pending[0])+len(s.pending[1]) > pendingDrainHardLimit; attempts++ {
				runtime.Gosched()
				toRetire = s.stepDrainPendingLocked(buf[:0])
				for _, v := range toRetire {
					v.retire()
				}
			}
		}
		if len(s.pending[0]) > 0 || len(s.pending[1]) > 0 {
			s.signalCloser()
		}
	}
	s.drainReadyClose()
}

// isEffectiveDelete reports whether e represents a logical deletion under the
// store's deletion/empty-value mode. In legacy tombstone mode
// (!FullDelete && !PreserveEmptyValues), 0-byte values are tombstones.
func (s *VersionedStore) isEffectiveDelete(e PatchEntry) bool {
	if e.Deleted {
		return true
	}
	return !s.opts.FullDelete && !s.opts.PreserveEmptyValues && len(e.Value) == 0
}

func (s *VersionedStore) applyHotCachePatch(p *Patch) {
	if s.opts.HotCache == nil || p == nil || p.Len() == 0 {
		return
	}
	for _, e := range p.rawEntries() {
		if s.isEffectiveDelete(e) {
			s.opts.HotCache.Delete(e.Key)
		} else {
			s.opts.HotCache.Put(e.Key, e.Value)
		}
	}
}

func (s *VersionedStore) heightKeyLocked(prefix byte, height uint64) []byte {
	s.heightKeyBuf[0] = prefix
	binary.BigEndian.PutUint64(s.heightKeyBuf[1:9], height)
	return s.heightKeyBuf[:]
}

func (s *VersionedStore) hashMetaKeyLocked(height uint64) []byte {
	s.hashMetaBuf[0] = PrefixMetadata
	s.hashMetaBuf[1] = 0x00
	s.hashMetaBuf[2] = 'h'
	binary.BigEndian.PutUint64(s.hashMetaBuf[3:11], height)
	return s.hashMetaBuf[:]
}

func (s *VersionedStore) hashHeightBytesLocked(hash types.Hash, height uint64) []byte {
	hh := (types.HashHeight{Hash: hash, Height: height}).Bytes()
	copy(s.hhBuf[:], hh[:])
	return s.hhBuf[:]
}

func (s *VersionedStore) pruneRollbackMetadata(dst KVBatch, height uint64) error {
	if s.opts.RollbackLimit == 0 {
		return nil
	}
	if height > s.opts.RollbackLimit {
		pruneH := height - s.opts.RollbackLimit
		if err := dst.Delete(s.heightKeyLocked(PrefixRollback, pruneH)); err != nil {
			return err
		}
	}
	// Retain heightHash for (height - RollbackLimit .. height) so popping all
	// RollbackLimit heights still recovers the boundary height's hash.
	if height > s.opts.RollbackLimit+1 {
		pruneHashH := height - s.opts.RollbackLimit - 1
		if err := dst.Delete(s.hashMetaKeyLocked(pruneHashH)); err != nil {
			return err
		}
	}
	return nil
}

func validateMetadataKey(key []byte) error {
	if len(key) == 0 || key[0] == 0x00 {
		return ErrInvalidMetadataKey
	}
	return nil
}

func (s *VersionedStore) writeFrontierEntry(dst KVBatch, logicalKey []byte, val []byte, deleted bool) error {
	physKey := append(s.writeKeyBuf[:0], PrefixFrontier)
	physKey = append(physKey, logicalKey...)
	if deleted {
		if s.opts.FullDelete || s.opts.PreserveEmptyValues {
			return dst.Delete(physKey)
		}
		return dst.Set(physKey, []byte{})
	}
	if s.opts.PreserveEmptyValues {
		tagged := append(s.writeValBuf[:0], frontierLiveTag)
		tagged = append(tagged, val...)
		return dst.Set(physKey, tagged)
	}
	return dst.Set(physKey, val)
}

func (s *VersionedStore) applyFrontierPatch(dst KVBatch, p *Patch) error {
	for _, e := range p.rawEntries() {
		if err := s.writeFrontierEntry(dst, e.Key, e.Value, e.Deleted); err != nil {
			return err
		}
	}
	return nil
}

// lookupFrontierLocked reads logicalKey from HotStateCache first, falling back
// to the current committed FrontierView snapshot into s.lookupScratch.
// Returned slice is valid until the next lookupFrontierLocked call (Patch.Put
// copies it immediately). Must be called under commitMu.
func (s *VersionedStore) lookupFrontierLocked(logicalKey []byte) ([]byte, bool, error) {
	if s.opts.HotCache != nil {
		if val, ok := s.opts.HotCache.GetInto(logicalKey, s.lookupScratch); ok {
			s.lookupScratch = val
			return val, true, nil
		}
	}
	val, ok, err := s.current.GetInto(logicalKey, s.lookupScratch)
	if err != nil || !ok {
		return nil, ok, err
	}
	s.lookupScratch = val
	return val, true, nil
}

// Add commits height == currentHeight + 1 with forward patch p, computing and
// storing the exact inverse rollback patch [0x77], optional forward patch [0x66],
// updating HotStateCache deterministically, and publishing a new FrontierView.
func (s *VersionedStore) Add(height uint64, hash types.Hash, patch *Patch) error {
	s.beginWriter()
	defer s.endWriter()

	s.commitMu.Lock()
	defer s.commitMu.Unlock()

	if s.closed {
		return ErrClosed
	}
	if height != s.height+1 {
		return ErrHeightMismatch
	}
	if patch == nil {
		patch = NewPatch()
	}

	entries := patch.rawEntries()
	rollback := NewPatchWithCap(len(entries))
	knownNew := s.opts.KnownNewKey
	for _, e := range entries {
		if s.isEffectiveDelete(e) {
			oldVal, existed, err := s.lookupFrontierLocked(e.Key)
			if err != nil {
				return err
			}
			if existed {
				rollback.Put(e.Key, oldVal)
			}
			// Deleting a nonexistent key leaves prior state unchanged (no-op rollback).
			continue
		}
		if knownNew != nil && knownNew(e.Key) {
			rollback.Delete(e.Key)
			continue
		}
		oldVal, existed, err := s.lookupFrontierLocked(e.Key)
		if err != nil {
			return err
		}
		if existed {
			rollback.Put(e.Key, oldVal)
		} else {
			rollback.Delete(e.Key)
		}
	}

	batch := s.engine.NewBatch()
	defer batch.Close()

	if err := s.applyFrontierPatch(batch, patch); err != nil {
		return err
	}
	if s.opts.StoreForwardPatches {
		if err := batch.Set(s.heightKeyLocked(PrefixPatch, height), patch.Dump()); err != nil {
			return err
		}
	}
	if err := batch.Set(s.heightKeyLocked(PrefixRollback, height), rollback.Dump()); err != nil {
		return err
	}
	if err := batch.Set(s.hashMetaKeyLocked(height), hash[:]); err != nil {
		return err
	}

	if err := s.pruneRollbackMetadata(batch, height); err != nil {
		return err
	}

	if err := batch.Set(metaFrontierKey, s.hashHeightBytesLocked(hash, height)); err != nil {
		return err
	}

	if err := batch.Commit(s.opts.SyncWrites); err != nil {
		return err
	}

	// Seqlock: odd during HotCache update + FrontierView swap, even once both
	// are coherent so concurrent BatchCommitter.Get never reads mid-mutation.
	nextEpoch := s.beginHotMutation()
	s.applyHotCachePatch(patch)
	s.publishViewLocked(height, hash, nextEpoch)
	s.endHotMutation(nextEpoch)
	return nil
}

// Pop reverts the current frontier height by one using its stored inverse
// rollback patch [0x77], deletes [0x66] and [0x77] for the reverted height,
// updates HotStateCache deterministically, and publishes the rolled-back view.
func (s *VersionedStore) Pop() error {
	s.beginWriter()
	defer s.endWriter()

	s.commitMu.Lock()
	defer s.commitMu.Unlock()

	if s.closed {
		return ErrClosed
	}
	return s.popLocked()
}

// PopTo reverts the store down to targetHeight in a single coalesced KVBatch
// and single FrontierView publication, atomically verifying FinalityWatermark
// and decoding every required rollback patch before mutating any state.
func (s *VersionedStore) PopTo(targetHeight uint64) error {
	s.beginWriter()
	defer s.endWriter()

	s.commitMu.Lock()
	defer s.commitMu.Unlock()

	if s.closed {
		return ErrClosed
	}
	if targetHeight > s.height {
		return ErrHeightMismatch
	}
	if targetHeight == s.height {
		return nil
	}
	return s.popToLocked(targetHeight)
}

func (s *VersionedStore) popLocked() error {
	if s.height == 0 {
		return ErrEmptyStore
	}
	return s.popToLocked(s.height - 1)
}

func (s *VersionedStore) readHeightHashMetaLocked(height uint64) (types.Hash, error) {
	if height == 0 {
		return types.ZeroHash, nil
	}
	rawHash, hCloser, hErr := s.engine.Get(s.hashMetaKeyLocked(height))
	if hErr != nil {
		if hCloser != nil {
			_ = hCloser.Close()
		}
		if errors.Is(hErr, ErrNotFound) {
			return types.ZeroHash, nil
		}
		return types.ZeroHash, hErr
	}
	hCopy := cloneBytes(rawHash)
	if closeErr := hCloser.Close(); closeErr != nil {
		return types.ZeroHash, closeErr
	}
	return types.BytesToHash(hCopy)
}

// popToLocked must be called with commitMu held. SetFinalizedHeight also takes
// commitMu, so the watermark checked here cannot advance before the rollback
// batch below commits (LUP-210).
func (s *VersionedStore) popToLocked(targetHeight uint64) error {
	if targetHeight < s.finalizedHeight.Load() {
		return ErrBelowFinalizedHeight
	}

	var coalescedRollback *Patch
	var targetHash types.Hash
	for h := s.height; h > targetHeight; h-- {
		rawRollback, closer, err := s.engine.Get(s.heightKeyLocked(PrefixRollback, h))
		if err != nil {
			if closer != nil {
				_ = closer.Close()
			}
			return err
		}
		rollbackBytes := cloneBytes(rawRollback)
		if closeErr := closer.Close(); closeErr != nil {
			return closeErr
		}
		rollbackPatch, err := DecodePatch(rollbackBytes)
		if err != nil {
			return err
		}
		if coalescedRollback == nil {
			coalescedRollback = rollbackPatch
		} else {
			coalescedRollback.Merge(rollbackPatch)
		}

		prevH := h - 1
		if prevH > 0 {
			parsedHash, hashErr := s.readHeightHashMetaLocked(prevH)
			if hashErr != nil {
				return hashErr
			}
			if prevH == targetHeight {
				targetHash = parsedHash
			}
		}
	}

	batch := s.engine.NewBatch()
	defer batch.Close()

	if err := s.applyFrontierPatch(batch, coalescedRollback); err != nil {
		return err
	}
	for h := targetHeight + 1; h <= s.height; h++ {
		if err := batch.Delete(s.heightKeyLocked(PrefixPatch, h)); err != nil {
			return err
		}
		if err := batch.Delete(s.heightKeyLocked(PrefixRollback, h)); err != nil {
			return err
		}
		if err := batch.Delete(s.hashMetaKeyLocked(h)); err != nil {
			return err
		}
	}

	if targetHeight == 0 {
		if err := batch.Delete(metaFrontierKey); err != nil {
			return err
		}
	} else {
		if err := batch.Set(metaFrontierKey, s.hashHeightBytesLocked(targetHash, targetHeight)); err != nil {
			return err
		}
	}

	if err := batch.Commit(s.opts.SyncWrites); err != nil {
		return err
	}

	// Rewind HotStateCache BEFORE publishing rolled-back FrontierView under a
	// single seqlock epoch pair so no caller observes intermediate heights or
	// stale post-Pop cache entries.
	nextEpoch := s.beginHotMutation()
	s.applyHotCachePatch(coalescedRollback)
	s.publishViewLocked(targetHeight, targetHash, nextEpoch)
	s.endHotMutation(nextEpoch)
	return nil
}

// GetForwardPatch retrieves and decodes [PrefixPatch] || be_u64(height).
func (s *VersionedStore) GetForwardPatch(height uint64) (*Patch, error) {
	return s.getPatchByPrefix(PrefixPatch, height)
}

// GetRollbackPatch retrieves and decodes [PrefixRollback] || be_u64(height).
func (s *VersionedStore) GetRollbackPatch(height uint64) (*Patch, error) {
	return s.getPatchByPrefix(PrefixRollback, height)
}

// RollbackPatchCheck validates a single height's inverse rollback patch raw
// bytes (already verified as canonical Patch.Dump() wire format) against its
// recorded hash curHash and immediate predecessor hash prevHash (ZeroHash when
// height == 1). rawPatch aliases the iterator buffer and must not be retained.
type RollbackPatchCheck func(height uint64, curHash, prevHash types.Hash, rawPatch []byte) error

// VerifyRollbackRange checks without mutating any state that the store holds
// every inverse rollback patch [PrefixRollback] for (targetHeight, Height()]
// with valid canonical patch encoding and every height-hash metadata record for
// [max(1, targetHeight), Height()-1] with valid 32-byte hashes.
//
// Callers (such as offline CLI rollback and dry-run verification) can invoke
// this before mutating the store to detect missing/pruned rollback history or
// corrupt patches atomically upfront.
func (s *VersionedStore) VerifyRollbackRange(ctx context.Context, targetHeight uint64) error {
	return s.VerifyRollbackRangeWithCheck(ctx, targetHeight, nil)
}

// VerifyRollbackRangeWithCheck runs VerifyRollbackRange and, when check is
// non-nil, invokes check in ascending height order for every height in
// (targetHeight, Height()] with its validated raw rollback patch and adjacent
// hashes (curHash, prevHash).
func (s *VersionedStore) VerifyRollbackRangeWithCheck(ctx context.Context, targetHeight uint64, check RollbackPatchCheck) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	view := s.AcquireView()
	if view == nil {
		return ErrClosed
	}
	defer view.Release()

	if targetHeight > view.Height {
		return ErrHeightMismatch
	}
	if targetHeight < s.finalizedHeight.Load() {
		return ErrBelowFinalizedHeight
	}
	if targetHeight == view.Height {
		return nil
	}

	// Open rollback-patch iterator for [targetHeight+1, view.Height].
	rbLower := makeHeightKey(PrefixRollback, targetHeight+1)
	var rbUpper []byte
	if view.Height == math.MaxUint64 {
		rbUpper = []byte{PrefixRollback + 1}
	} else {
		u := makeHeightKey(PrefixRollback, view.Height+1)
		rbUpper = u[:]
	}

	rbIt, err := view.snap.NewIter(rbLower[:], rbUpper)
	if err != nil {
		return err
	}
	defer func() {
		if rbIt != nil {
			_ = rbIt.Close()
		}
	}()

	// Open height-hash metadata iterator for [max(1, targetHeight), view.Height-1]
	// when needed (every height in this range is required to restore metaFrontierKey
	// across chunked PopTo and to supply adjacent hashes to check).
	startHashH := targetHeight
	if startHashH == 0 {
		startHashH = 1
	}
	var hIt KVIterator
	var hStarted bool
	if startHashH < view.Height {
		hLower := makeHeightHashMetaKey(startHashH)
		hUpper := makeHeightHashMetaKey(view.Height)
		hIt, err = view.snap.NewIter(hLower[:], hUpper[:])
		if err != nil {
			return err
		}
		defer func() {
			if hIt != nil {
				_ = hIt.Close()
			}
		}()
	}

	nextHashMeta := func(wantH uint64) (types.Hash, error) {
		var ok bool
		if !hStarted {
			hStarted = true
			ok = hIt.First()
		} else {
			ok = hIt.Next()
		}
		for ok {
			k := hIt.Key()
			if len(k) == 11 && k[0] == PrefixMetadata && k[1] == 0x00 && k[2] == 'h' {
				got := binary.BigEndian.Uint64(k[3:11])
				if got != wantH {
					return types.ZeroHash, fmt.Errorf("%w: missing height hash metadata at height %d", ErrNotFound, wantH)
				}
				val := hIt.Value()
				if len(val) != types.HashSize {
					return types.ZeroHash, fmt.Errorf("%w: invalid height hash metadata at height %d (len=%d)", types.ErrInvalidHashLength, wantH, len(val))
				}
				var out types.Hash
				copy(out[:], val)
				return out, nil
			}
			ok = hIt.Next()
		}
		if err := hIt.Error(); err != nil {
			return types.ZeroHash, err
		}
		return types.ZeroHash, fmt.Errorf("%w: missing height hash metadata at height %d", ErrNotFound, wantH)
	}

	var prevHash types.Hash
	if targetHeight > 0 {
		prevHash, err = nextHashMeta(targetHeight)
		if err != nil {
			return err
		}
	}

	expected := targetHeight + 1
	wantCount := view.Height - targetHeight
	rbStarted := false
	for verified := uint64(0); verified < wantCount; verified++ {
		if verified&0x3ff == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}

		var ok bool
		if !rbStarted {
			rbStarted = true
			ok = rbIt.First()
		} else {
			ok = rbIt.Next()
		}
		var rawPatch []byte
		found := false
		for ok {
			k := rbIt.Key()
			if len(k) == 9 && k[0] == PrefixRollback {
				got := binary.BigEndian.Uint64(k[1:9])
				if got != expected {
					return fmt.Errorf("%w: missing rollback patch at height %d", ErrNotFound, expected)
				}
				rawPatch = rbIt.Value()
				found = true
				break
			}
			ok = rbIt.Next()
		}
		if !found {
			if err := rbIt.Error(); err != nil {
				return err
			}
			return fmt.Errorf("%w: missing rollback patch at height %d", ErrNotFound, expected)
		}

		if err := ValidatePatchBytes(rawPatch); err != nil {
			return fmt.Errorf("%w: corrupt rollback patch at height %d", err, expected)
		}

		var curHash types.Hash
		if expected == view.Height {
			curHash = view.Hash
		} else {
			curHash, err = nextHashMeta(expected)
			if err != nil {
				return err
			}
		}

		if check != nil {
			if err := check(expected, curHash, prevHash, rawPatch); err != nil {
				return err
			}
		}

		prevHash = curHash
		expected++
	}

	if err := rbIt.Error(); err != nil {
		return err
	}
	rbCloseErr := rbIt.Close()
	rbIt = nil
	if rbCloseErr != nil {
		return rbCloseErr
	}
	if hIt != nil {
		if err := hIt.Error(); err != nil {
			return err
		}
		hCloseErr := hIt.Close()
		hIt = nil
		if hCloseErr != nil {
			return hCloseErr
		}
	}
	return nil
}

// HashAtHeight returns the committed hash recorded for height if still retained
// (always available for the current frontier height and for heights within
// RollbackLimit of the frontier; returns types.ZeroHash for height 0).
func (s *VersionedStore) HashAtHeight(height uint64) (types.Hash, error) {
	view := s.AcquireView()
	if view == nil {
		return types.ZeroHash, ErrClosed
	}
	defer view.Release()

	if height == 0 {
		return types.ZeroHash, nil
	}
	if height > view.Height {
		return types.ZeroHash, ErrNotFound
	}
	if height == view.Height {
		return view.Hash, nil
	}

	buf := borrowKeyBuf()
	buf[0] = PrefixMetadata
	buf[1] = 0x00
	buf[2] = 'h'
	binary.BigEndian.PutUint64(buf[3:11], height)
	raw, closer, err := view.snap.Get(buf[:11])
	releaseKeyBuf(buf)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		return types.ZeroHash, err
	}
	var out types.Hash
	validLen := len(raw) == types.HashSize
	if validLen {
		copy(out[:], raw)
	}
	if closeErr := closer.Close(); closeErr != nil {
		return types.ZeroHash, closeErr
	}
	if !validLen {
		return types.ZeroHash, types.ErrInvalidHashLength
	}
	return out, nil
}

// PruneFrontierKeys physically removes obsolete logical keys from the frontier
// without advancing height or recording rollback entries (used by ChainCache
// baseline-preserving pruning). HotStateCache is invalidated and a fresh
// FrontierView at the same (height, hash) is published atomically under the
// mutation seqlock.
func (s *VersionedStore) PruneFrontierKeys(keys [][]byte) error {
	s.commitMu.Lock()
	defer s.commitMu.Unlock()

	if s.closed {
		return ErrClosed
	}
	if len(keys) == 0 {
		return nil
	}

	batch := s.engine.NewBatch()
	defer batch.Close()

	for _, k := range keys {
		if err := s.writeFrontierEntry(batch, k, nil, true); err != nil {
			return err
		}
	}
	if err := batch.Commit(s.opts.SyncWrites); err != nil {
		return err
	}

	nextEpoch := s.beginHotMutation()
	if s.opts.HotCache != nil {
		for _, k := range keys {
			s.opts.HotCache.Delete(k)
		}
	}
	s.publishViewLocked(s.height, s.hash, nextEpoch)
	s.endHotMutation(nextEpoch)
	return nil
}

// PruneFrontierEntry describes an obsolete logical frontier key to delete along
// with its current Value so the current frontier height's rollback patch
// ([0x77] || be_u64(s.height)) can restore Key -> Value on Pop / PopTo.
type PruneFrontierEntry struct {
	Key          []byte
	Value        []byte
	SupersededAt uint64 // deprecated: undo is always anchored to current frontier s.height
}

// PruneFrontierKeysWithUndo atomically deletes obsolete logical keys from the
// frontier AND anchors their restoration into the current frontier height
// s.height's on-disk rollback patch ([0x77] || be_u64(s.height)) in the same
// KVEngine batch (preserving any pre-existing entry in rollback[s.height]).
// Thus Pop / PopTo from s.height restores pruned keys immediately, while
// deeper PopTo past a key's creation height cleanly applies that height's
// rollback Delete(key).
func (s *VersionedStore) PruneFrontierKeysWithUndo(entries []PruneFrontierEntry) error {
	s.commitMu.Lock()
	defer s.commitMu.Unlock()

	if s.closed {
		return ErrClosed
	}
	if len(entries) == 0 {
		return nil
	}

	var frontierRollback *Patch
	if s.height > 0 {
		rawRollback, closer, err := s.engine.Get(s.heightKeyLocked(PrefixRollback, s.height))
		if err != nil {
			if closer != nil {
				_ = closer.Close()
			}
			if !errors.Is(err, ErrNotFound) {
				return err
			}
		} else {
			rollbackBytes := cloneBytes(rawRollback)
			if closeErr := closer.Close(); closeErr != nil {
				return closeErr
			}
			decoded, err := DecodePatch(rollbackBytes)
			if err != nil {
				return err
			}
			frontierRollback = decoded
		}
	}

	if frontierRollback != nil {
		for _, e := range entries {
			// Never overwrite an existing rollback entry at s.height (which
			// already captures the exact pre-s.height state of e.Key).
			if !frontierRollback.Has(e.Key) {
				frontierRollback.Put(e.Key, e.Value)
			}
		}
	}

	batch := s.engine.NewBatch()
	defer batch.Close()

	if frontierRollback != nil {
		dumped := frontierRollback.Dump()
		if dumped == nil {
			dumped = []byte{}
		}
		if err := batch.Set(s.heightKeyLocked(PrefixRollback, s.height), dumped); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if err := s.writeFrontierEntry(batch, e.Key, nil, true); err != nil {
			return err
		}
	}
	if err := batch.Commit(s.opts.SyncWrites); err != nil {
		return err
	}

	nextEpoch := s.beginHotMutation()
	if s.opts.HotCache != nil {
		for _, e := range entries {
			s.opts.HotCache.Delete(e.Key)
		}
	}
	s.publishViewLocked(s.height, s.hash, nextEpoch)
	s.endHotMutation(nextEpoch)
	return nil
}

// ResetAll wipes all frontier, forward-patch, rollback-patch, and internal
// store metadata entries and resets the store to height 0 (used by ChainCache
// startup Init when divergence exceeds RollbackLimit). Refuses with
// ErrBelowFinalizedHeight if a non-zero FinalityWatermark is active.
func (s *VersionedStore) ResetAll() error {
	s.commitMu.Lock()
	defer s.commitMu.Unlock()

	if s.closed {
		return ErrClosed
	}
	if s.finalizedHeight.Load() > 0 {
		return ErrBelowFinalizedHeight
	}

	batch := s.engine.NewBatch()
	defer batch.Close()

	if err := batch.DeleteRange([]byte{PrefixFrontier}, []byte{PrefixFrontier + 1}); err != nil {
		return err
	}
	if err := batch.DeleteRange([]byte{PrefixPatch}, []byte{PrefixPatch + 1}); err != nil {
		return err
	}
	if err := batch.DeleteRange([]byte{PrefixRollback}, []byte{PrefixRollback + 1}); err != nil {
		return err
	}
	if err := batch.DeleteRange([]byte{PrefixMetadata, 0x00}, []byte{PrefixMetadata, 0x01}); err != nil {
		return err
	}
	if err := batch.Commit(s.opts.SyncWrites); err != nil {
		return err
	}

	nextEpoch := s.beginHotMutation()
	if s.opts.HotCache != nil {
		s.opts.HotCache.Clear()
	}
	s.publishViewLocked(0, types.ZeroHash, nextEpoch)
	s.endHotMutation(nextEpoch)
	return nil
}

func (s *VersionedStore) getPatchByPrefix(prefix byte, height uint64) (*Patch, error) {
	view := s.AcquireView()
	if view == nil {
		return nil, ErrClosed
	}
	defer view.Release()
	return view.getPatchByPrefix(prefix, height)
}

// GetMetadata reads an unversioned metadata entry at [PrefixMetadata] || key.
// Keys must be non-empty and must not start with 0x00 (reserved for internal store metadata).
func (s *VersionedStore) GetMetadata(key []byte) ([]byte, error) {
	if err := validateMetadataKey(key); err != nil {
		return nil, err
	}
	if s.closedFlag.Load() {
		return nil, ErrClosed
	}
	var raw []byte
	var closer io.Closer
	var err error
	if pr, ok := s.engine.(PrefixedKVReader); ok {
		raw, closer, err = pr.GetPrefixed(PrefixMetadata, key)
	} else {
		buf := borrowKeyBuf()
		fullKey := append(buf[:0], PrefixMetadata)
		fullKey = append(fullKey, key...)
		raw, closer, err = s.engine.Get(fullKey)
		releaseKeyBuf(buf)
	}
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		return nil, err
	}
	out := cloneBytes(raw)
	if closeErr := closer.Close(); closeErr != nil {
		return nil, closeErr
	}
	return out, nil
}

// PutMetadata writes an unversioned metadata entry at [PrefixMetadata] || key.
// Keys must be non-empty and must not start with 0x00 (reserved for internal store metadata).
func (s *VersionedStore) PutMetadata(key, val []byte) error {
	if err := validateMetadataKey(key); err != nil {
		return err
	}
	s.commitMu.Lock()
	defer s.commitMu.Unlock()
	if s.closed {
		return ErrClosed
	}
	fullKey := append(s.writeKeyBuf[:0], PrefixMetadata)
	fullKey = append(fullKey, key...)
	batch := s.engine.NewBatch()
	defer batch.Close()
	if err := batch.Set(fullKey, val); err != nil {
		return err
	}
	return batch.Commit(s.opts.SyncWrites)
}

// DeleteMetadata removes an unversioned metadata entry at [PrefixMetadata] || key.
// Keys must be non-empty and must not start with 0x00 (reserved for internal store metadata).
func (s *VersionedStore) DeleteMetadata(key []byte) error {
	if err := validateMetadataKey(key); err != nil {
		return err
	}
	s.commitMu.Lock()
	defer s.commitMu.Unlock()
	if s.closed {
		return ErrClosed
	}
	fullKey := append(s.writeKeyBuf[:0], PrefixMetadata)
	fullKey = append(fullKey, key...)
	batch := s.engine.NewBatch()
	defer batch.Close()
	if err := batch.Delete(fullKey); err != nil {
		return err
	}
	return batch.Commit(s.opts.SyncWrites)
}

// Close detaches and releases the store's own reference to its FrontierView.
// Any active reader FrontierViews remain valid until their callers invoke
// Release(), at which point the last snapshot closes cleanly. Does not close
// the underlying KVEngine (owned by caller/Node lifecycle).
func (s *VersionedStore) Close() error {
	s.commitMu.Lock()
	if s.closed {
		s.commitMu.Unlock()
		return nil
	}
	s.closed = true
	s.closedFlag.Store(true)
	old := s.frontierPtr.Swap(nil)
	s.current = nil
	s.commitMu.Unlock()

	// Deterministically stop and join the TaskGroup-managed idle closer goroutine
	// before Close()'s final synchronous drain so zero goroutines remain active
	// when Close() returns.
	if s.closerTG != nil {
		s.closerTG.Stop()
	}

	// After closed=true under commitMu, no writer can mutate s.pending and
	// closedFlag prevents any new reader from entering AcquireView slots.
	// Synchronously drain both phases so Snapshots.Count == 0 is deterministic.
	if old != nil {
		p := s.curPhase.Load() & 1
		s.pending[p] = append(s.pending[p], old)
	}
	var buf [8]*FrontierView
	for len(s.pending[0]) > 0 || len(s.pending[1]) > 0 {
		toRetire := s.stepDrainPendingLocked(buf[:0])
		for _, v := range toRetire {
			v.retire()
		}
		if len(s.pending[0]) > 0 || len(s.pending[1]) > 0 {
			runtime.Gosched()
		}
	}
	s.drainReadyClose()
	return nil
}
