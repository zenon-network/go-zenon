package storage

import (
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

type viewRefStripe struct {
	count atomic.Int64
	_     [56]byte // 64-byte cache-line padding
}

type viewAcquireSlot struct {
	active [2]atomic.Int64
	_      [48]byte // 64-byte cache-line padding
}

// FrontierView is a lock-free striped-refcount MVCC read view over a committed
// frontier height of VersionedStore. Readers acquire a view via AcquireView()
// with zero mutexes and zero cross-core cache-line bouncing, and MUST call
// Release() promptly (never defer Release() inside a loop).
//
// FrontierView implements KVReader over the logical frontier keyspace
// (transparently prepending PrefixFrontier and decoding PreserveEmptyValues tags).
type FrontierView struct {
	Height              uint64
	Hash                types.Hash
	epoch               uint64
	snap                KVSnapshot
	prefReader          PrefixedKVReader
	prefViewer          PrefixedKVViewer
	store               *VersionedStore // back-pointer for writer-side snapshot close handoff
	nextClose           *FrontierView   // intrusive lock-free stack link on store.readyClose
	preserveEmptyValues bool
	fullDelete          bool

	// Isolated read-mostly retirement flags (written once when superseded).
	_          [64]byte
	retired    atomic.Bool
	closedFlag atomic.Bool
	closeMu    sync.Mutex // touched ONLY after retirement or on explicit Retain
	closed     bool
	_          [40]byte

	// Per-P cache-line-padded reader reference count deltas.
	stripes [viewStripeCount]viewRefStripe
}

func newFrontierView(store *VersionedStore, height uint64, hash types.Hash, epoch uint64, snap KVSnapshot, preserveEmpty, fullDelete bool) *FrontierView {
	v := &FrontierView{
		Height:              height,
		Hash:                hash,
		epoch:               epoch,
		snap:                snap,
		store:               store,
		preserveEmptyValues: preserveEmpty,
		fullDelete:          fullDelete,
	}
	if pr, ok := snap.(PrefixedKVReader); ok {
		v.prefReader = pr
	}
	if pv, ok := snap.(PrefixedKVViewer); ok {
		v.prefViewer = pv
	}
	return v
}

// Epoch returns the monotonic commit epoch of this FrontierView (0 if nil).
// Every frontier publication (Commit or Pop) on a VersionedStore bumps its epoch.
func (v *FrontierView) Epoch() uint64 {
	if v == nil {
		return 0
	}
	return v.epoch
}

// Retain increments the reference count on v. Callers must already hold a live
// reference to v.
func (v *FrontierView) Retain() {
	if v == nil {
		panic("storage: Retain called on nil FrontierView")
	}
	v.closeMu.Lock()
	if v.closed {
		v.closeMu.Unlock()
		panic("storage: Retain called on released FrontierView")
	}
	if v.retired.Load() {
		var sum int64
		for i := range v.stripes {
			sum += v.stripes[i].count.Load()
		}
		if sum <= 0 {
			v.closeMu.Unlock()
			panic("storage: Retain called on released FrontierView")
		}
	}
	v.stripes[0].count.Add(1)
	v.closeMu.Unlock()
}

// Release decrements the reference count on v and hands its underlying
// KVSnapshot off for closing once retired and the last reader reference drops
// to zero. Handing off to the writer's lock-free readyClose stack while the
// store is open prevents preempted readers from holding Pebble's DB mutex
// across scheduler quanta.
func (v *FrontierView) Release() {
	if v == nil {
		return
	}
	idx := acquireStripeIdx(viewStripeMask)
	v.stripes[idx].count.Add(-1)
	if !v.retired.Load() {
		return
	}
	v.tryCloseRetired(true)
}

// releaseDirect decrements v's refcount and closes v.snap synchronously if v
// is already retired and this was the final reference. Used by BatchCommitter
// so single-goroutine Commit/Abort error paths drop Snapshots.Count immediately.
func (v *FrontierView) releaseDirect() {
	if v == nil {
		return
	}
	idx := acquireStripeIdx(viewStripeMask)
	v.stripes[idx].count.Add(-1)
	if !v.retired.Load() {
		return
	}
	v.tryCloseRetired(false)
}

// retire marks v as superseded by a newer view (or store Close) after all
// in-flight AcquireView slots have drained, then closes v.snap if no readers
// remain.
func (v *FrontierView) retire() {
	v.retired.Swap(true)
	v.tryCloseRetired(false)
}

func (v *FrontierView) tryCloseRetired(fromReader bool) {
	if v.closedFlag.Load() {
		return
	}
	// Lock-free pre-check avoids closeMu contention when many readers release a
	// newly retired view simultaneously. Safe because every Release decrements
	// its stripe before scanning, so the final releasing goroutine observes sum == 0.
	var fastSum int64
	for i := range v.stripes {
		fastSum += v.stripes[i].count.Load()
	}
	if fastSum > 0 {
		return
	}
	v.closeMu.Lock()
	var sum int64
	for i := range v.stripes {
		sum += v.stripes[i].count.Load()
	}
	if sum < 0 {
		v.closeMu.Unlock()
		panic("storage: FrontierView released more times than retained")
	}
	if v.closed || sum > 0 {
		v.closeMu.Unlock()
		return
	}
	v.closed = true
	v.closedFlag.Store(true)
	snap := v.snap
	v.closeMu.Unlock()
	if snap == nil {
		return
	}
	if fromReader {
		if s := v.store; s != nil && !s.closedFlag.Load() {
			s.pushReadyClose(v)
			if s.closedFlag.Load() {
				s.drainReadyClose()
			}
			return
		}
	}
	_ = snap.Close()
}

func (v *FrontierView) rawGetFrontier(logicalKey []byte) ([]byte, io.Closer, error) {
	if v.prefReader != nil {
		return v.prefReader.GetPrefixed(PrefixFrontier, logicalKey)
	}
	buf := borrowKeyBuf()
	physKey := append(buf[:0], PrefixFrontier)
	physKey = append(physKey, logicalKey...)
	raw, closer, err := v.snap.Get(physKey)
	releaseKeyBuf(buf)
	return raw, closer, err
}

// Get retrieves logicalKey from [PrefixFrontier] || logicalKey on this snapshot
// with zero heap allocations on Pebble and MemEngine snapshots.
// Callers MUST close the returned io.Closer promptly.
func (v *FrontierView) Get(logicalKey []byte) ([]byte, io.Closer, error) {
	if v == nil || v.snap == nil || v.closedFlag.Load() {
		return nil, nil, ErrClosed
	}
	raw, closer, err := v.rawGetFrontier(logicalKey)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		return nil, nil, err
	}
	if v.preserveEmptyValues {
		if len(raw) == 0 || raw[0] != frontierLiveTag {
			_ = closer.Close()
			return nil, nil, ErrNotFound
		}
		return raw[1:], closer, nil
	}
	if !v.fullDelete && len(raw) == 0 {
		_ = closer.Close()
		return nil, nil, ErrNotFound
	}
	return raw, closer, nil
}

// GetBytes reads logicalKey, copies its value bytes, and immediately closes the
// underlying io.Closer. Returns (val, true, nil) when found or (nil, false, nil)
// when absent.
func (v *FrontierView) GetBytes(logicalKey []byte) ([]byte, bool, error) {
	raw, closer, err := v.Get(logicalKey)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := cloneBytes(raw)
	if closeErr := closer.Close(); closeErr != nil {
		return nil, false, closeErr
	}
	return out, true, nil
}

// GetInto reads logicalKey into dst[:0] with zero heap allocations when
// cap(dst) fits the value, and immediately closes the underlying io.Closer.
func (v *FrontierView) GetInto(logicalKey, dst []byte) ([]byte, bool, error) {
	if v == nil || v.snap == nil || v.closedFlag.Load() {
		return nil, false, ErrClosed
	}
	raw, closer, err := v.Get(logicalKey)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := copyInto(dst, raw)
	if closeErr := closer.Close(); closeErr != nil {
		return nil, false, closeErr
	}
	return out, true, nil
}

// ViewValue invokes fn directly on logicalKey's value bytes under the
// snapshot's closer with zero value copies and zero heap allocations. The slice
// passed to fn is read-only and valid only during fn.
func (v *FrontierView) ViewValue(logicalKey []byte, fn func([]byte) error) (bool, error) {
	if v == nil || v.snap == nil || v.closedFlag.Load() {
		return false, ErrClosed
	}
	raw, closer, err := v.Get(logicalKey)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	fnErr := fn(raw)
	closeErr := closer.Close()
	if fnErr != nil {
		return true, fnErr
	}
	if closeErr != nil {
		return true, closeErr
	}
	return true, nil
}

// NewIter opens a lexicographical iterator over logical keys in [lower, upper),
// stripping PrefixFrontier and decoding PreserveEmptyValues tags transparently.
func (v *FrontierView) NewIter(lower, upper []byte) (KVIterator, error) {
	if v == nil || v.snap == nil || v.closedFlag.Load() {
		return nil, ErrClosed
	}
	physLower := make([]byte, 1+len(lower))
	physLower[0] = PrefixFrontier
	copy(physLower[1:], lower)
	var physUpper []byte
	if upper != nil {
		physUpper = make([]byte, 1+len(upper))
		physUpper[0] = PrefixFrontier
		copy(physUpper[1:], upper)
	} else {
		physUpper = []byte{PrefixFrontier + 1}
	}
	inner, err := v.snap.NewIter(physLower, physUpper)
	if err != nil {
		return nil, err
	}
	return &frontierIterator{
		inner:               inner,
		preserveEmptyValues: v.preserveEmptyValues,
		fullDelete:          v.fullDelete,
	}, nil
}

// NewPrefixIter opens a lexicographical iterator over all logical keys starting
// with prefix.
func (v *FrontierView) NewPrefixIter(prefix []byte) (KVIterator, error) {
	return v.NewIter(prefix, PrefixUpperBound(prefix))
}

// GetForwardPatch retrieves and decodes [PrefixPatch] || be_u64(height) directly
// from this pinned MVCC FrontierView snapshot (lock-free, immune to concurrent reorgs).
func (v *FrontierView) GetForwardPatch(height uint64) (*Patch, error) {
	return v.getPatchByPrefix(PrefixPatch, height)
}

// GetRollbackPatch retrieves and decodes [PrefixRollback] || be_u64(height)
// directly from this pinned MVCC FrontierView snapshot (lock-free, immune to
// concurrent reorgs).
func (v *FrontierView) GetRollbackPatch(height uint64) (*Patch, error) {
	return v.getPatchByPrefix(PrefixRollback, height)
}

func (v *FrontierView) getPatchByPrefix(prefix byte, height uint64) (*Patch, error) {
	if v == nil || v.snap == nil || v.closedFlag.Load() {
		return nil, ErrClosed
	}
	buf := borrowKeyBuf()
	buf[0] = prefix
	binary.BigEndian.PutUint64(buf[1:9], height)
	raw, closer, err := v.snap.Get(buf[:9])
	releaseKeyBuf(buf)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		return nil, err
	}
	decoded, decErr := DecodePatch(raw)
	closeErr := closer.Close()
	if decErr != nil {
		return nil, decErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return decoded, nil
}
