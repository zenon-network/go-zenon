package pebble

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"

	cpebble "github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/vfs"
	"github.com/cockroachdb/pebble/v2/vfs/atomicfs"
)

var (
	// ErrNotFound is returned when a key does not exist in the DB or Snapshot.
	ErrNotFound = errors.New("pebble: key not found")
	// ErrClosed is returned when an operation is attempted on a closed DB, Snapshot, Batch, or Iterator.
	ErrClosed = errors.New("pebble: closed")
	// ErrDBDoesNotExist is returned by Open when ReadOnly or ErrorIfNotExists is set
	// and the target directory does not contain an initialized Pebble database.
	ErrDBDoesNotExist = cpebble.ErrDBDoesNotExist
)

const (
	pointIterPoolSize = 32
	pointIterPoolMask = pointIterPoolSize - 1

	slotIdle   int32 = 0
	slotBusy   int32 = 1
	slotClosed int32 = 2
)

var (
	staticPointSlotIDs [pointIterPoolSize]uint32
	nextPointSlotHint  atomic.Uint32
	pointSlotHintPool  = sync.Pool{
		New: func() any {
			id := nextPointSlotHint.Add(1) - 1
			return &staticPointSlotIDs[id&pointIterPoolMask]
		},
	}
)

func init() {
	for i := range staticPointSlotIDs {
		staticPointSlotIDs[i] = uint32(i)
	}
}

func acquirePointSlotStart() uint32 {
	p := pointSlotHintPool.Get().(*uint32)
	start := *p & pointIterPoolMask
	pointSlotHintPool.Put(p)
	return start
}

// DB wraps a CockroachDB Pebble v2 database with lock-free MVCC snapshot creation,
// zero-copy point reads, atomic batches, and safe idempotent lifecycle closing.
type DB struct {
	raw    *cpebble.DB
	closed atomic.Bool
}

// Open opens or creates a persistent Pebble v2 database at dir with cfg.
func Open(dir string, cfg Config) (*DB, error) {
	if !cfg.ReadOnly && !cfg.ErrorIfNotExists {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	if cfg.ErrorIfNotExists || cfg.ReadOnly {
		// Pebble creates a LOCK file in dir before checking ErrorIfNotExists/ReadOnly.
		// Match Pebble v2's active manifest-marker requirement upfront so neither
		// ErrorIfNotExists nor ReadOnly creates a stray LOCK file on missing, empty,
		// or orphan-MANIFEST directories.
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("%w: dirname=%q", ErrDBDoesNotExist, dir)
			}
			return nil, err
		}
		ls := make([]string, len(entries))
		hasLegacyCurrent := false
		for i, e := range entries {
			name := e.Name()
			ls[i] = name
			if name == "CURRENT" {
				hasLegacyCurrent = true
			}
		}
		if !hasLegacyCurrent {
			marker, manifestFilename, err := atomicfs.LocateMarkerInListing(vfs.Default, dir, "manifest", ls)
			if marker != nil {
				_ = marker.Close()
			}
			if err != nil {
				return nil, err
			}
			if manifestFilename == "" {
				return nil, fmt.Errorf("%w: dirname=%q", ErrDBDoesNotExist, dir)
			}
		}
	}
	opts, cleanup, err := buildPebbleOptions(cfg, false)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	raw, err := cpebble.Open(dir, opts)
	if err != nil {
		return nil, err
	}
	return &DB{raw: raw}, nil
}

// OpenMemory opens an in-memory Pebble v2 database backed by vfs.NewMem() for deterministic tests.
func OpenMemory(cfg Config) (*DB, error) {
	opts, cleanup, err := buildPebbleOptions(cfg, true)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	raw, err := cpebble.Open("", opts)
	if err != nil {
		return nil, err
	}
	return &DB{raw: raw}, nil
}

// Get retrieves key directly from the DB. The returned slice is only valid until closer.Close() is called.
// Callers MUST close closer immediately after copying/parsing; never defer closer.Close() inside a loop.
func (d *DB) Get(key []byte) ([]byte, io.Closer, error) {
	if d == nil || d.closed.Load() {
		return nil, nil, ErrClosed
	}
	val, closer, err := d.raw.Get(key)
	if err != nil {
		if errors.Is(err, cpebble.ErrNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	return val, closer, nil
}

// NewSnapshot returns a lock-free point-in-time MVCC snapshot. Callers MUST call Close() when finished.
func (d *DB) NewSnapshot() *Snapshot {
	if d == nil || d.closed.Load() {
		s := &Snapshot{}
		s.closed.Store(true)
		return s
	}
	return &Snapshot{raw: d.raw.NewSnapshot()}
}

// NewBatch allocates a new atomic write batch. Callers MUST call Close() when finished.
func (d *DB) NewBatch() *Batch {
	if d == nil || d.closed.Load() {
		b := &Batch{}
		b.closed.Store(true)
		return b
	}
	return &Batch{raw: d.raw.NewBatch()}
}

// NewIter creates a lexicographical iterator bounded to [lower, upper) (nil omits a bound).
func (d *DB) NewIter(lower, upper []byte) (*Iterator, error) {
	if d == nil || d.closed.Load() {
		return nil, ErrClosed
	}
	if upper != nil && (len(upper) == 0 || (lower != nil && bytes.Compare(lower, upper) >= 0)) {
		return &Iterator{empty: true}, nil
	}
	iterOpts := makeIterOptions(lower, upper)
	raw, err := d.raw.NewIter(iterOpts)
	if err != nil {
		return nil, err
	}
	return &Iterator{raw: raw}, nil
}

// Compact manually compacts keys in [start, end]. Passing nil for start or end compacts from
// the first key and/or through the last key in the database (no-op on an empty DB).
func (d *DB) Compact(start, end []byte) error {
	if d == nil || d.closed.Load() {
		return ErrClosed
	}
	s := start
	e := end
	if s == nil || e == nil {
		it, err := d.raw.NewIter(nil)
		if err != nil {
			return err
		}
		if s == nil {
			if !it.First() {
				return it.Close()
			}
			s = append([]byte(nil), it.Key()...)
		}
		if e == nil {
			if !it.Last() {
				return it.Close()
			}
			e = append(append([]byte(nil), it.Key()...), 0x00)
		}
		if err := it.Close(); err != nil {
			return err
		}
	}
	cmp := bytes.Compare(s, e)
	if cmp > 0 {
		return nil
	}
	if cmp == 0 {
		e = append(append([]byte(nil), e...), 0x00)
	}
	return d.raw.Compact(context.Background(), s, e, true)
}

// Flush flushes the active memtable to an L0 SSTable.
func (d *DB) Flush() error {
	if d == nil || d.closed.Load() {
		return ErrClosed
	}
	return d.raw.Flush()
}

// Metrics returns Pebble's live operational metrics, or nil if the DB is closed.
func (d *DB) Metrics() *cpebble.Metrics {
	if d == nil || d.closed.Load() {
		return nil
	}
	return d.raw.Metrics()
}

// Close closes the underlying Pebble DB. Idempotent; callers must close all outstanding
// snapshots, batches, and iterators prior to closing the DB.
func (d *DB) Close() error {
	if d == nil {
		return nil
	}
	if d.closed.Swap(true) {
		return nil
	}
	return d.raw.Close()
}

// pointIterCloser is embedded directly inside pointIterSlot so returning
// slot.closerIface from Snapshot.Get allocates zero heap objects.
type pointIterCloser struct {
	slot *pointIterSlot
}

func (c *pointIterCloser) Close() error {
	return c.slot.release()
}

type pointIterSlot struct {
	state       atomic.Int32
	snap        *Snapshot
	it          *cpebble.Iterator
	closer      pointIterCloser
	closerIface io.Closer
	keyBuf      [128]byte
	_           [64]byte // prevent cross-core false sharing between adjacent slots
}

func (slot *pointIterSlot) release() error {
	// Dekker protocol paired with Snapshot.Close: transition Busy -> Idle first,
	// then check snap.closed so Snapshot.Close and release never leak or double-close.
	slot.state.Store(slotIdle)
	if slot.snap.closed.Load() {
		if slot.state.CompareAndSwap(slotIdle, slotClosed) {
			it := slot.it
			slot.it = nil
			if it != nil {
				return it.Close()
			}
		}
	}
	return nil
}

type pointIterPool struct {
	slots [pointIterPoolSize]pointIterSlot
}

// Snapshot is an immutable, lock-free MVCC point-in-time reader over a Pebble DB.
// It maintains a lazily allocated, Snapshot-owned bounded pool of reusable
// point-lookup iterators (SeekPrefixGE + UseL6Filters) so repeated point and
// negative Bloom lookups bypass DB.loadReadState lock/atomic contention and
// per-call fileCache/twoLevelIterator creation, while deterministically closing
// every pooled iterator inside Snapshot.Close().
type Snapshot struct {
	raw    *cpebble.Snapshot
	pool   atomic.Pointer[pointIterPool]
	closed atomic.Bool
}

func (s *Snapshot) getOrInitPool() *pointIterPool {
	if p := s.pool.Load(); p != nil {
		return p
	}
	p := new(pointIterPool)
	for i := range p.slots {
		sl := &p.slots[i]
		sl.snap = s
		sl.closer.slot = sl
		sl.closerIface = &sl.closer
	}
	if s.pool.CompareAndSwap(nil, p) {
		return p
	}
	return s.pool.Load()
}

func (s *Snapshot) acquirePointSlot() *pointIterSlot {
	p := s.getOrInitPool()
	start := acquirePointSlotStart()
	for i := uint32(0); i < pointIterPoolSize; i++ {
		sl := &p.slots[(start+i)&pointIterPoolMask]
		if sl.state.CompareAndSwap(slotIdle, slotBusy) {
			if s.closed.Load() {
				it := sl.it
				sl.it = nil
				sl.state.Store(slotClosed)
				if it != nil {
					_ = it.Close()
				}
				return nil
			}
			return sl
		}
	}
	return nil
}

var pointLookupIterOpts = cpebble.IterOptions{
	KeyTypes:     cpebble.IterKeyTypePointsOnly,
	UseL6Filters: true,
}

func (s *Snapshot) getWithSlot(slot *pointIterSlot, key []byte) ([]byte, io.Closer, error) {
	if slot.it == nil {
		opts := pointLookupIterOpts
		it, err := s.raw.NewIter(&opts)
		if err != nil {
			_ = slot.release()
			return nil, nil, err
		}
		slot.it = it
	}
	if !slot.it.SeekPrefixGE(key) {
		err := slot.it.Error()
		_ = slot.release()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, ErrNotFound
	}
	if !bytes.Equal(slot.it.Key(), key) {
		_ = slot.release()
		return nil, nil, ErrNotFound
	}
	return slot.it.Value(), slot.closerIface, nil
}

// Get retrieves key from the snapshot with zero locks and zero byte-slice copy.
// The returned slice is only valid until closer.Close() is called.
func (s *Snapshot) Get(key []byte) ([]byte, io.Closer, error) {
	if s == nil || s.closed.Load() {
		return nil, nil, ErrClosed
	}
	// Empty keys and overflow past pointIterPoolSize concurrent open closers
	// fall back cleanly to raw Pebble Get.
	if len(key) > 0 {
		if slot := s.acquirePointSlot(); slot != nil {
			return s.getWithSlot(slot, key)
		}
		if s.closed.Load() {
			return nil, nil, ErrClosed
		}
	}
	val, closer, err := s.raw.Get(key)
	if err != nil {
		if errors.Is(err, cpebble.ErrNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	return val, closer, nil
}

// GetPrefixed retrieves [prefix] || key from the snapshot with zero heap
// allocations (assembling the prefixed key inside the borrowed slot's keyBuf).
func (s *Snapshot) GetPrefixed(prefix byte, key []byte) ([]byte, io.Closer, error) {
	if s == nil || s.closed.Load() {
		return nil, nil, ErrClosed
	}
	if slot := s.acquirePointSlot(); slot != nil {
		physKey := append(slot.keyBuf[:0], prefix)
		physKey = append(physKey, key...)
		return s.getWithSlot(slot, physKey)
	}
	if s.closed.Load() {
		return nil, nil, ErrClosed
	}
	physKey := make([]byte, 1+len(key))
	physKey[0] = prefix
	copy(physKey[1:], key)
	val, closer, err := s.raw.Get(physKey)
	if err != nil {
		if errors.Is(err, cpebble.ErrNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	return val, closer, nil
}

// NewIter creates an MVCC iterator over [lower, upper) against this snapshot.
func (s *Snapshot) NewIter(lower, upper []byte) (*Iterator, error) {
	if s == nil || s.closed.Load() {
		return nil, ErrClosed
	}
	if upper != nil && (len(upper) == 0 || (lower != nil && bytes.Compare(lower, upper) >= 0)) {
		return &Iterator{empty: true}, nil
	}
	iterOpts := makeIterOptions(lower, upper)
	raw, err := s.raw.NewIter(iterOpts)
	if err != nil {
		return nil, err
	}
	return &Iterator{raw: raw}, nil
}

// Close releases all pooled point-lookup iterators and closes the underlying
// Pebble snapshot. Idempotent.
func (s *Snapshot) Close() error {
	if s == nil {
		return nil
	}
	if s.closed.Swap(true) {
		return nil
	}
	var firstErr error
	if p := s.pool.Load(); p != nil {
		for i := range p.slots {
			sl := &p.slots[i]
			if sl.state.CompareAndSwap(slotIdle, slotClosed) {
				it := sl.it
				sl.it = nil
				if it != nil {
					if err := it.Close(); err != nil && firstErr == nil {
						firstErr = err
					}
				}
			}
		}
	}
	if s.raw == nil {
		return firstErr
	}
	if err := s.raw.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// Batch buffers atomic Set, Delete, and DeleteRange mutations against a Pebble DB.
type Batch struct {
	raw    *cpebble.Batch
	closed atomic.Bool
}

// Set stages a key-value write into the batch.
func (b *Batch) Set(k, v []byte) error {
	if b == nil || b.closed.Load() {
		return ErrClosed
	}
	return b.raw.Set(k, v, nil)
}

// Delete stages a physical point deletion into the batch.
func (b *Batch) Delete(k []byte) error {
	if b == nil || b.closed.Load() {
		return ErrClosed
	}
	return b.raw.Delete(k, nil)
}

// DeleteRange stages a deletion of all keys in [start, end). No-op when start >= end.
func (b *Batch) DeleteRange(start, end []byte) error {
	if b == nil || b.closed.Load() {
		return ErrClosed
	}
	if bytes.Compare(start, end) >= 0 {
		return nil
	}
	return b.raw.DeleteRange(start, end, nil)
}

// Commit atomically applies the batch to its parent DB.
func (b *Batch) Commit(sync bool) error {
	if b == nil || b.closed.Load() {
		return ErrClosed
	}
	if sync {
		return b.raw.Commit(cpebble.Sync)
	}
	return b.raw.Commit(cpebble.NoSync)
}

// Reset clears all staged operations in the batch so it can be reused.
func (b *Batch) Reset() {
	if b == nil || b.closed.Load() {
		return
	}
	b.raw.Reset()
}

// Count returns the number of staged mutations in the batch.
func (b *Batch) Count() int {
	if b == nil || b.closed.Load() {
		return 0
	}
	return int(b.raw.Count())
}

// Close releases the batch's internal buffers. Idempotent.
func (b *Batch) Close() error {
	if b == nil {
		return nil
	}
	if b.closed.Swap(true) {
		return nil
	}
	if b.raw == nil {
		return nil
	}
	return b.raw.Close()
}

// Iterator iterates over key-value pairs in lexicographical order.
// Not goroutine-safe; create one Iterator per goroutine.
type Iterator struct {
	raw    *cpebble.Iterator
	empty  bool
	closed atomic.Bool
}

func makeIterOptions(lower, upper []byte) *cpebble.IterOptions {
	if lower == nil && upper == nil {
		return nil
	}
	opts := &cpebble.IterOptions{}
	if lower != nil {
		opts.LowerBound = append([]byte(nil), lower...)
	}
	if upper != nil {
		opts.UpperBound = append([]byte(nil), upper...)
	}
	return opts
}

// First positions the iterator at the first key within bounds.
func (it *Iterator) First() bool {
	if it == nil || it.empty || it.closed.Load() {
		return false
	}
	return it.raw.First()
}

// Last positions the iterator at the last key within bounds.
func (it *Iterator) Last() bool {
	if it == nil || it.empty || it.closed.Load() {
		return false
	}
	return it.raw.Last()
}

// Next advances the iterator to the next key.
func (it *Iterator) Next() bool {
	if it == nil || it.empty || it.closed.Load() {
		return false
	}
	return it.raw.Next()
}

// Prev moves the iterator to the previous key.
func (it *Iterator) Prev() bool {
	if it == nil || it.empty || it.closed.Load() {
		return false
	}
	return it.raw.Prev()
}

// SeekGE positions the iterator at the first key >= k within bounds.
func (it *Iterator) SeekGE(k []byte) bool {
	if it == nil || it.empty || it.closed.Load() {
		return false
	}
	return it.raw.SeekGE(k)
}

// SeekLT positions the iterator at the last key < k within bounds.
func (it *Iterator) SeekLT(k []byte) bool {
	if it == nil || it.empty || it.closed.Load() {
		return false
	}
	return it.raw.SeekLT(k)
}

// Valid reports whether the iterator is positioned at a valid entry.
func (it *Iterator) Valid() bool {
	if it == nil || it.empty || it.closed.Load() {
		return false
	}
	return it.raw.Valid()
}

// Key returns the current key slice (valid only until the next positioning call or Close).
func (it *Iterator) Key() []byte {
	if it == nil || it.empty || it.closed.Load() {
		return nil
	}
	return it.raw.Key()
}

// Value returns the current value slice (valid only until the next positioning call or Close).
func (it *Iterator) Value() []byte {
	if it == nil || it.empty || it.closed.Load() {
		return nil
	}
	return it.raw.Value()
}

// Error returns any accumulated iterator error.
func (it *Iterator) Error() error {
	if it == nil || it.empty || it.closed.Load() {
		return nil
	}
	return it.raw.Error()
}

// Close closes the iterator and returns any accumulated error. Idempotent.
func (it *Iterator) Close() error {
	if it == nil {
		return nil
	}
	if it.closed.Swap(true) {
		return nil
	}
	if it.empty || it.raw == nil {
		return nil
	}
	return it.raw.Close()
}
