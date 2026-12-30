package storage

import (
	"bytes"
	"errors"
	"slices"
	"sync"
)

const (
	defaultOverlayArenaCap = 4096
	maxPooledOverlayArena  = 1 << 20 // 1 MiB cap before dropping oversized pooled arena
	maxPooledOverlayUndo   = 4096
)

// OverlayEntry holds a single staged logical key mutation inside FlatOverlay.
// When Deleted is false, Value slices into the overlay's contiguous per-tx arena.
type OverlayEntry struct {
	Value   []byte
	Deleted bool
}

// UndoEntry records the previous overlay state of a key prior to a Put or Delete
// so Save/Reset can rewind in O(delta) without cloning the map.
type UndoEntry struct {
	Key       string
	HadPrev   bool
	PrevEntry OverlayEntry
}

// FlatOverlay is a single-pass, single-goroutine staging overlay over an
// optional (base KVReader, HotStateCache, keyPrefix) triple.
//
// It provides:
//   - Single map lookup on Get with strict Deleted tombstone masking (never
//     falling through to HotStateCache or base on a deleted key).
//   - Struct-embedded [128]byte key prefix assembly on read misses (zero heap
//     escape) and immediate io.Closer release.
//   - Contiguous per-tx byte arena for staged values.
//   - Ordered in-memory B-tree index so NewIter(lower, upper) runs in
//     O(log N + matches) instead of scanning all staged keys.
//   - Nested Save() / Reset() / Done() checkpoints via an append-only undo log,
//     where Reset() with no active Save() checkpoint is strictly a no-op so
//     pre-Save() writes (such as SequencerPopFront) survive Reset().
//   - Deterministic, canonically sorted Changes() / ChangesExcluding() Patch export.
type overlayCheckpoint struct {
	undoPos  int
	arenaPos int
}

type FlatOverlay struct {
	base        KVReader
	hot         *HotStateCache
	epochValid  func() bool
	keyPrefix   []byte
	keyScratch  [128]byte
	entries     map[string]OverlayEntry
	keyTree     overlayBTree
	arena       []byte
	undoLog     []UndoEntry
	checkpoints []overlayCheckpoint
}

// NewFlatOverlay creates a fresh FlatOverlay reading through hot and base
// under keyPrefix (all three may be nil).
func NewFlatOverlay(base KVReader, hot *HotStateCache, keyPrefix []byte) *FlatOverlay {
	o := &FlatOverlay{
		entries: make(map[string]OverlayEntry, 16),
		arena:   make([]byte, 0, defaultOverlayArenaCap),
	}
	o.keyTree.init()
	o.init(base, hot, keyPrefix)
	return o
}

func (o *FlatOverlay) init(base KVReader, hot *HotStateCache, keyPrefix []byte) {
	o.base = base
	o.hot = hot
	o.epochValid = nil
	if len(keyPrefix) > 0 {
		o.keyPrefix = append(o.keyPrefix[:0], keyPrefix...)
	} else {
		o.keyPrefix = o.keyPrefix[:0]
	}
}

// SetHotEpochCheck configures an optional seqlock/epoch predicate consulted on
// HotStateCache lookups in Get/GetInto/ViewValue. When fn is non-nil and
// returns false, reads skip HotStateCache and fall back to base so MVCC
// snapshot readers never observe torn post-acquisition HotStateCache mutations.
func (o *FlatOverlay) SetHotEpochCheck(fn func() bool) {
	o.epochValid = fn
}

func (o *FlatOverlay) assembleFullKey(key []byte) []byte {
	if len(o.keyPrefix) == 0 {
		return key
	}
	return AppendPrefixedKey(o.keyScratch[:0], o.keyPrefix, key)
}

// Get retrieves key by checking the overlay once, then HotStateCache (when
// epochValid is nil or returns true), then base. Returns (val, true, nil) if
// present, (nil, false, nil) if absent or deleted, or (nil, false, err) on
// backing store error.
func (o *FlatOverlay) Get(key []byte) ([]byte, bool, error) {
	if entry, ok := o.entries[string(key)]; ok {
		if entry.Deleted {
			return nil, false, nil
		}
		return cloneBytes(entry.Value), true, nil
	}

	fullKey := o.assembleFullKey(key)

	if o.hot != nil && (o.epochValid == nil || o.epochValid()) {
		if val, ok := o.hot.Get(fullKey); ok {
			if o.epochValid == nil || o.epochValid() {
				return val, true, nil
			}
		}
	}

	if o.base == nil {
		return nil, false, nil
	}

	raw, closer, err := o.base.Get(fullKey)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}

	val := cloneBytes(raw)
	closeErr := closer.Close()
	if closeErr != nil {
		return nil, false, closeErr
	}
	return val, true, nil
}

// GetInto retrieves key into dst[:0] without allocating when cap(dst) fits the
// value and the key fits in FlatOverlay's 128-byte scratch buffer.
func (o *FlatOverlay) GetInto(key, dst []byte) ([]byte, bool, error) {
	if entry, ok := o.entries[string(key)]; ok {
		if entry.Deleted {
			return nil, false, nil
		}
		return copyInto(dst, entry.Value), true, nil
	}

	fullKey := o.assembleFullKey(key)

	if o.hot != nil && (o.epochValid == nil || o.epochValid()) {
		if val, ok := o.hot.GetInto(fullKey, dst); ok {
			if o.epochValid == nil || o.epochValid() {
				return val, true, nil
			}
		}
	}

	if o.base == nil {
		return nil, false, nil
	}

	if fv, ok := o.base.(*FrontierView); ok {
		return fv.GetInto(fullKey, dst)
	}

	raw, closer, err := o.base.Get(fullKey)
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
	closeErr := closer.Close()
	if closeErr != nil {
		return nil, false, closeErr
	}
	return out, true, nil
}

// ViewValue invokes fn directly on key's value bytes with zero value copying
// and zero heap allocations (when key fits in FlatOverlay's 128-byte scratch
// buffer). The slice passed to fn is read-only and valid only during fn.
func (o *FlatOverlay) ViewValue(key []byte, fn func([]byte) error) (bool, error) {
	if entry, ok := o.entries[string(key)]; ok {
		if entry.Deleted {
			return false, nil
		}
		return true, fn(entry.Value)
	}

	fullKey := o.assembleFullKey(key)

	if o.hot != nil && (o.epochValid == nil || o.epochValid()) {
		if o.epochValid == nil {
			found, err := o.hot.ViewValue(fullKey, fn)
			if found || err != nil {
				return found, err
			}
		} else {
			// Guard against mid-mutation HotStateCache invalidation by checking
			// epochValid before invoking caller callback fn.
			var hitVal []byte
			hit, _ := o.hot.ViewValue(fullKey, func(v []byte) error {
				hitVal = v
				return nil
			})
			if hit && o.epochValid() {
				return true, fn(hitVal)
			}
		}
	}

	if o.base == nil {
		return false, nil
	}

	if fv, ok := o.base.(*FrontierView); ok {
		return fv.ViewValue(fullKey, fn)
	}

	raw, closer, err := o.base.Get(fullKey)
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

// Put stages key -> value in the overlay, copying value bytes into the
// contiguous per-tx byte arena and appending an undo record.
func (o *FlatOverlay) Put(key, value []byte) {
	kStr := string(key)
	prev, hadPrev := o.entries[kStr]
	o.undoLog = append(o.undoLog, UndoEntry{
		Key:       kStr,
		HadPrev:   hadPrev,
		PrevEntry: prev,
	})
	if !hadPrev {
		o.keyTree.Insert(kStr)
	}

	var stored []byte
	if len(value) == 0 {
		stored = []byte{}
	} else {
		start := len(o.arena)
		o.arena = append(o.arena, value...)
		stored = o.arena[start:len(o.arena):len(o.arena)]
	}
	o.entries[kStr] = OverlayEntry{
		Value:   stored,
		Deleted: false,
	}
}

// Delete stages a tombstone for key in the overlay and appends an undo record.
func (o *FlatOverlay) Delete(key []byte) {
	kStr := string(key)
	prev, hadPrev := o.entries[kStr]
	o.undoLog = append(o.undoLog, UndoEntry{
		Key:       kStr,
		HadPrev:   hadPrev,
		PrevEntry: prev,
	})
	if !hadPrev {
		o.keyTree.Insert(kStr)
	}
	o.entries[kStr] = OverlayEntry{
		Value:   nil,
		Deleted: true,
	}
}

// Save pushes the current undo-log and byte-arena positions as a checkpoint
// and returns the undo-log index.
func (o *FlatOverlay) Save() int {
	cp := overlayCheckpoint{
		undoPos:  len(o.undoLog),
		arenaPos: len(o.arena),
	}
	o.checkpoints = append(o.checkpoints, cp)
	return cp.undoPos
}

// Reset pops the most recent Save() checkpoint and rewinds all staged mutations
// recorded since that checkpoint in O(delta).
//
// If no checkpoint is active (len(checkpoints) == 0), Reset is strictly a no-op
// so pre-Save() writes survive Reset() (spec/09 §3.2).
func (o *FlatOverlay) Reset() {
	if len(o.checkpoints) == 0 {
		return
	}
	cp := o.checkpoints[len(o.checkpoints)-1]
	o.checkpoints = o.checkpoints[:len(o.checkpoints)-1]

	for i := len(o.undoLog) - 1; i >= cp.undoPos; i-- {
		u := o.undoLog[i]
		if u.HadPrev {
			o.entries[u.Key] = u.PrevEntry
		} else {
			delete(o.entries, u.Key)
			o.keyTree.Delete(u.Key)
		}
		o.undoLog[i] = UndoEntry{}
	}
	o.undoLog = o.undoLog[:cp.undoPos]
	if cp.arenaPos < len(o.arena) {
		clear(o.arena[cp.arenaPos:])
		o.arena = o.arena[:cp.arenaPos]
	}
}

// Done commits the most recent Save() checkpoint in O(1), keeping all writes
// staged since Save(). No-op when no checkpoint is active.
func (o *FlatOverlay) Done() {
	if len(o.checkpoints) == 0 {
		return
	}
	o.checkpoints = o.checkpoints[:len(o.checkpoints)-1]
}

// Len returns the number of unique keys currently staged in the overlay.
func (o *FlatOverlay) Len() int {
	return len(o.entries)
}

// Changes exports all staged overlay mutations as a canonically sorted Patch
// ordered strictly ascending by bytes.Compare(keyA, keyB).
func (o *FlatOverlay) Changes() *Patch {
	if len(o.entries) == 0 {
		return NewPatch()
	}
	ordered := make([]PatchEntry, 0, len(o.entries))
	for k, e := range o.entries {
		pe := PatchEntry{
			Key:     []byte(k),
			Deleted: e.Deleted,
		}
		if !e.Deleted {
			pe.Value = cloneBytes(e.Value)
		}
		ordered = append(ordered, pe)
	}
	slices.SortFunc(ordered, func(a, b PatchEntry) int {
		return bytes.Compare(a.Key, b.Key)
	})
	return newPreorderedPatch(ordered)
}

// ChangesExcluding exports all staged overlay mutations except the listed exact
// keys (for example, SetFrontier keys excluded from ChangesHash), sorted
// strictly ascending by bytes.Compare.
func (o *FlatOverlay) ChangesExcluding(exclude ...[]byte) *Patch {
	if len(o.entries) == 0 {
		return NewPatch()
	}
	if len(exclude) == 0 {
		return o.Changes()
	}
	excl := make(map[string]struct{}, len(exclude))
	for _, k := range exclude {
		excl[string(k)] = struct{}{}
	}
	ordered := make([]PatchEntry, 0, len(o.entries))
	o.keyTree.Range(nil, nil, func(k string) bool {
		if _, skip := excl[k]; skip {
			return true
		}
		e := o.entries[k]
		pe := PatchEntry{
			Key:     []byte(k),
			Deleted: e.Deleted,
		}
		if !e.Deleted {
			pe.Value = cloneBytes(e.Value)
		}
		ordered = append(ordered, pe)
		return true
	})
	return newPreorderedPatch(ordered)
}

// ChangesExcludingPrefixes exports all staged overlay mutations except those
// matching any prefix in prefixes, sorted strictly ascending by bytes.Compare.
func (o *FlatOverlay) ChangesExcludingPrefixes(prefixes ...[]byte) *Patch {
	if len(o.entries) == 0 {
		return NewPatch()
	}
	if len(prefixes) == 0 {
		return o.Changes()
	}
	ordered := make([]PatchEntry, 0, len(o.entries))
	o.keyTree.Range(nil, nil, func(k string) bool {
		kb := []byte(k)
		for _, pref := range prefixes {
			if bytes.HasPrefix(kb, pref) {
				return true
			}
		}
		e := o.entries[k]
		pe := PatchEntry{
			Key:     kb,
			Deleted: e.Deleted,
		}
		if !e.Deleted {
			pe.Value = cloneBytes(e.Value)
		}
		ordered = append(ordered, pe)
		return true
	})
	return newPreorderedPatch(ordered)
}

// Clear resets the overlay map, ordered key index, zeroes and truncates the
// byte arena and undo log, clears checkpoints, and detaches base/hot/epochValid
// references before reuse.
func (o *FlatOverlay) Clear() {
	clear(o.entries)
	o.keyTree.reset()
	clear(o.arena)
	o.arena = o.arena[:0]
	clear(o.undoLog)
	o.undoLog = o.undoLog[:0]
	o.checkpoints = o.checkpoints[:0]
	o.base = nil
	o.hot = nil
	o.epochValid = nil
	o.keyPrefix = o.keyPrefix[:0]
}

// OverlayPool manages reusable FlatOverlay instances via sync.Pool, cleanly
// resetting and bounding retained arena/undo buffers on Put.
type OverlayPool struct {
	pool sync.Pool
}

// NewOverlayPool constructs a reusable pool of FlatOverlay instances.
func NewOverlayPool() *OverlayPool {
	return &OverlayPool{
		pool: sync.Pool{
			New: func() any {
				o := &FlatOverlay{
					entries: make(map[string]OverlayEntry, 16),
					arena:   make([]byte, 0, defaultOverlayArenaCap),
				}
				o.keyTree.init()
				return o
			},
		},
	}
}

// Get retrieves a clean FlatOverlay initialized for (base, hot, keyPrefix).
func (p *OverlayPool) Get(base KVReader, hot *HotStateCache, keyPrefix []byte) *FlatOverlay {
	o := p.pool.Get().(*FlatOverlay)
	o.init(base, hot, keyPrefix)
	return o
}

// Put clears o and returns it to the pool, dropping oversized buffers so a
// single large transaction cannot pin excessive memory.
func (p *OverlayPool) Put(o *FlatOverlay) {
	if o == nil {
		return
	}
	o.Clear()
	if cap(o.arena) > maxPooledOverlayArena {
		o.arena = make([]byte, 0, defaultOverlayArenaCap)
	}
	if cap(o.undoLog) > maxPooledOverlayUndo {
		o.undoLog = nil
	}
	p.pool.Put(o)
}

// defaultOverlayPool provides process-wide zero-alloc FlatOverlay reuse via
// AcquireOverlay / ReleaseOverlay.
var defaultOverlayPool = NewOverlayPool()

// AcquireOverlay borrows a clean FlatOverlay from the package default OverlayPool.
func AcquireOverlay(base KVReader, hot *HotStateCache, keyPrefix []byte) *FlatOverlay {
	return defaultOverlayPool.Get(base, hot, keyPrefix)
}

// ReleaseOverlay resets o and returns it to the package default OverlayPool.
func ReleaseOverlay(o *FlatOverlay) {
	defaultOverlayPool.Put(o)
}

// NewIter returns a lexicographical KVIterator over logical keys in [lower, upper)
// merging staged overlay entries (including Deleted tombstones) over base.
// Runs in O(log N + matches) over the staged B-tree without scanning or cloning
// out-of-range keys.
func (o *FlatOverlay) NewIter(lower, upper []byte) (KVIterator, error) {
	if upper != nil && (len(upper) == 0 || (lower != nil && bytes.Compare(lower, upper) >= 0)) {
		return &overlayIterator{ovIdx: -1}, nil
	}
	var baseIter KVIterator
	if o.base != nil {
		var physLower, physUpper []byte
		if len(o.keyPrefix) > 0 || lower != nil {
			physLower = AppendPrefixedKey(nil, o.keyPrefix, lower)
		}
		if upper != nil {
			physUpper = AppendPrefixedKey(nil, o.keyPrefix, upper)
		} else if len(o.keyPrefix) > 0 {
			physUpper = PrefixUpperBound(o.keyPrefix)
		}
		var err error
		baseIter, err = o.base.NewIter(physLower, physUpper)
		if err != nil {
			return nil, err
		}
	}

	var ov []PatchEntry
	if o.keyTree.count > 0 {
		o.keyTree.Range(lower, upper, func(k string) bool {
			e := o.entries[k]
			pe := PatchEntry{
				Key:     []byte(k),
				Deleted: e.Deleted,
			}
			if !e.Deleted {
				pe.Value = cloneBytes(e.Value)
			}
			ov = append(ov, pe)
			return true
		})
	}

	var pref []byte
	if len(o.keyPrefix) > 0 {
		pref = cloneBytes(o.keyPrefix)
	}
	return &overlayIterator{
		baseIter: baseIter,
		prefix:   pref,
		ov:       ov,
		ovIdx:    -1,
	}, nil
}

type iterDir uint8

const (
	iterDirNone iterDir = iota
	iterDirForward
	iterDirBackward
)

type overlayIterator struct {
	baseIter    KVIterator
	prefix      []byte
	seekScratch [128]byte
	ov          []PatchEntry
	ovIdx       int
	dir         iterDir
	valid       bool
	curKey      []byte
	curVal      []byte
	closed      bool
	err         error
}

func (it *overlayIterator) stripPrefix(k []byte) []byte {
	if len(it.prefix) == 0 {
		return k
	}
	if len(k) < len(it.prefix) {
		return nil
	}
	return k[len(it.prefix):]
}

func (it *overlayIterator) baseValid() bool {
	if it.baseIter == nil || !it.baseIter.Valid() {
		return false
	}
	if len(it.prefix) > 0 && !bytes.HasPrefix(it.baseIter.Key(), it.prefix) {
		return false
	}
	return true
}

func (it *overlayIterator) captureBaseErr() {
	if it.baseIter != nil && it.err == nil {
		if err := it.baseIter.Error(); err != nil {
			it.err = err
		}
	}
}

func (it *overlayIterator) stepForward() bool {
	it.dir = iterDirForward
	for {
		bOK := it.baseValid()
		oOK := it.ovIdx >= 0 && it.ovIdx < len(it.ov)
		if !bOK && !oOK {
			it.captureBaseErr()
			it.valid = false
			it.curKey = nil
			it.curVal = nil
			return false
		}

		var takeBase, takeOv bool
		switch {
		case bOK && !oOK:
			takeBase = true
		case !bOK && oOK:
			takeOv = true
		default:
			cmp := bytes.Compare(it.stripPrefix(it.baseIter.Key()), it.ov[it.ovIdx].Key)
			if cmp < 0 {
				takeBase = true
			} else if cmp > 0 {
				takeOv = true
			} else {
				takeBase = true
				takeOv = true
			}
		}

		if takeBase && !takeOv {
			it.curKey = cloneBytes(it.stripPrefix(it.baseIter.Key()))
			it.curVal = cloneBytes(it.baseIter.Value())
			it.valid = true
			it.baseIter.Next()
			return true
		}

		e := it.ov[it.ovIdx]
		it.ovIdx++
		if takeBase {
			it.baseIter.Next()
		}
		if e.Deleted {
			continue
		}
		it.curKey = e.Key
		it.curVal = e.Value
		it.valid = true
		return true
	}
}

func (it *overlayIterator) stepBackward() bool {
	it.dir = iterDirBackward
	for {
		bOK := it.baseValid()
		oOK := it.ovIdx >= 0 && it.ovIdx < len(it.ov)
		if !bOK && !oOK {
			it.captureBaseErr()
			it.valid = false
			it.curKey = nil
			it.curVal = nil
			return false
		}

		var takeBase, takeOv bool
		switch {
		case bOK && !oOK:
			takeBase = true
		case !bOK && oOK:
			takeOv = true
		default:
			cmp := bytes.Compare(it.stripPrefix(it.baseIter.Key()), it.ov[it.ovIdx].Key)
			if cmp > 0 {
				takeBase = true
			} else if cmp < 0 {
				takeOv = true
			} else {
				takeBase = true
				takeOv = true
			}
		}

		if takeBase && !takeOv {
			it.curKey = cloneBytes(it.stripPrefix(it.baseIter.Key()))
			it.curVal = cloneBytes(it.baseIter.Value())
			it.valid = true
			it.baseIter.Prev()
			return true
		}

		e := it.ov[it.ovIdx]
		it.ovIdx--
		if takeBase {
			it.baseIter.Prev()
		}
		if e.Deleted {
			continue
		}
		it.curKey = e.Key
		it.curVal = e.Value
		it.valid = true
		return true
	}
}

func (it *overlayIterator) First() bool {
	if it.closed {
		return false
	}
	if it.baseIter != nil {
		it.baseIter.First()
	}
	it.ovIdx = 0
	return it.stepForward()
}

func (it *overlayIterator) Last() bool {
	if it.closed {
		return false
	}
	if it.baseIter != nil {
		it.baseIter.Last()
	}
	it.ovIdx = len(it.ov) - 1
	return it.stepBackward()
}

func (it *overlayIterator) SeekGE(key []byte) bool {
	if it.closed {
		return false
	}
	if it.baseIter != nil {
		if len(it.prefix) == 0 {
			it.baseIter.SeekGE(key)
		} else {
			it.baseIter.SeekGE(AppendPrefixedKey(it.seekScratch[:0], it.prefix, key))
		}
	}
	idx, _ := slices.BinarySearchFunc(it.ov, key, func(e PatchEntry, target []byte) int {
		return bytes.Compare(e.Key, target)
	})
	it.ovIdx = idx
	return it.stepForward()
}

func (it *overlayIterator) SeekLT(key []byte) bool {
	if it.closed {
		return false
	}
	if it.baseIter != nil {
		if len(it.prefix) == 0 {
			it.baseIter.SeekLT(key)
		} else {
			it.baseIter.SeekLT(AppendPrefixedKey(it.seekScratch[:0], it.prefix, key))
		}
	}
	idx, _ := slices.BinarySearchFunc(it.ov, key, func(e PatchEntry, target []byte) int {
		return bytes.Compare(e.Key, target)
	})
	it.ovIdx = idx - 1
	return it.stepBackward()
}

func (it *overlayIterator) Next() bool {
	if it.closed {
		return false
	}
	if it.dir == iterDirBackward {
		if !it.valid {
			return it.First()
		}
		nextKey := make([]byte, len(it.curKey)+1)
		copy(nextKey, it.curKey)
		nextKey[len(it.curKey)] = 0x00
		return it.SeekGE(nextKey)
	}
	if it.dir == iterDirNone {
		return it.First()
	}
	return it.stepForward()
}

func (it *overlayIterator) Prev() bool {
	if it.closed {
		return false
	}
	if it.dir == iterDirForward {
		if !it.valid {
			return it.Last()
		}
		target := cloneBytes(it.curKey)
		return it.SeekLT(target)
	}
	if it.dir == iterDirNone {
		return it.Last()
	}
	return it.stepBackward()
}

func (it *overlayIterator) Valid() bool {
	return !it.closed && it.valid
}

func (it *overlayIterator) Key() []byte {
	if !it.Valid() {
		return nil
	}
	return it.curKey
}

func (it *overlayIterator) Value() []byte {
	if !it.Valid() {
		return nil
	}
	return it.curVal
}

func (it *overlayIterator) Error() error {
	return it.err
}

func (it *overlayIterator) Close() error {
	if it.closed {
		return nil
	}
	it.closed = true
	it.valid = false
	it.curKey = nil
	it.curVal = nil
	it.ov = nil
	if it.baseIter != nil {
		err := it.baseIter.Close()
		it.baseIter = nil
		return err
	}
	return nil
}
