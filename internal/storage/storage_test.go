package storage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func testHash(seed uint64) types.Hash {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], seed)
	return types.NewHash(buf[:])
}

// trackingCloserReader wraps a KVReader and verifies every Get closer is closed
// exactly once without leaking.
type trackingCloserReader struct {
	inner     KVReader
	opened    atomic.Int64
	closed    atomic.Int64
	injectErr error
}

type trackedCloser struct {
	parent *trackingCloserReader
	inner  io.Closer
	done   atomic.Bool
}

func (tc *trackedCloser) Close() error {
	if !tc.done.CompareAndSwap(false, true) {
		return errors.New("double close")
	}
	tc.parent.closed.Add(1)
	if tc.inner != nil {
		return tc.inner.Close()
	}
	return nil
}

func (r *trackingCloserReader) Get(key []byte) ([]byte, io.Closer, error) {
	if r.injectErr != nil {
		return nil, nil, r.injectErr
	}
	v, c, err := r.inner.Get(key)
	if err != nil {
		return nil, nil, err
	}
	r.opened.Add(1)
	return v, &trackedCloser{parent: r, inner: c}, nil
}

func (r *trackingCloserReader) NewIter(lower, upper []byte) (KVIterator, error) {
	return r.inner.NewIter(lower, upper)
}

func collectIter(t *testing.T, it KVIterator) [][2]string {
	t.Helper()
	var out [][2]string
	for ok := it.First(); ok; ok = it.Next() {
		out = append(out, [2]string{string(it.Key()), string(it.Value())})
	}
	if err := it.Error(); err != nil {
		t.Fatalf("iterator error: %v", err)
	}
	return out
}

func collectIterReverse(t *testing.T, it KVIterator) [][2]string {
	t.Helper()
	var out [][2]string
	for ok := it.Last(); ok; ok = it.Prev() {
		out = append(out, [2]string{string(it.Key()), string(it.Value())})
	}
	if err := it.Error(); err != nil {
		t.Fatalf("iterator error: %v", err)
	}
	return out
}

// -----------------------------------------------------------------------------
// 1. MemEngine: MVCC snapshots, atomic batches, DeleteRange, forward/reverse iter
// -----------------------------------------------------------------------------

func TestMemEngineMVCCBatchAndIterator(t *testing.T) {
	t.Parallel()

	eng := NewMemEngine()
	defer eng.Close()

	// Empty lookup returns ErrNotFound.
	if _, _, err := eng.Get([]byte("missing")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(missing) = %v, want ErrNotFound", err)
	}

	b := eng.NewBatch()
	for _, kv := range [][2]string{
		{"k1", "v1"},
		{"k2", "v2"},
		{"k3", "v3"},
		{"k4", "v4"},
		{"empty", ""},
	} {
		if err := b.Set([]byte(kv[0]), []byte(kv[1])); err != nil {
			t.Fatalf("Set(%s): %v", kv[0], err)
		}
	}
	if b.Count() != 5 {
		t.Fatalf("batch count = %d, want 5", b.Count())
	}
	if err := b.Commit(true); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("batch Close: %v", err)
	}
	if err := b.Set([]byte("x"), []byte("y")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Set on closed batch = %v, want ErrClosed", err)
	}

	// Empty live value is distinct from ErrNotFound.
	ev, closer, err := eng.Get([]byte("empty"))
	if err != nil {
		t.Fatalf("Get(empty): %v", err)
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if ev == nil || len(ev) != 0 {
		t.Fatalf("Get(empty) = %#v, want non-nil empty slice", ev)
	}

	// Capture MVCC snapshot before mutating with DeleteRange + re-Set.
	snap1 := eng.NewSnapshot()
	defer snap1.Close()

	b2 := eng.NewBatch()
	_ = b2.Set([]byte("temp"), []byte("discard"))
	b2.Reset()
	if b2.Count() != 0 {
		t.Fatalf("batch count after Reset = %d, want 0", b2.Count())
	}
	_ = b2.Set([]byte("k2"), []byte("v2-pre-range"))
	_ = b2.DeleteRange([]byte("k2"), []byte("k4")) // deletes k2, k3; preserves k4
	_ = b2.Set([]byte("k3"), []byte("v3-reborn"))  // chronological Set after DeleteRange survives
	_ = b2.Delete([]byte("k1"))
	if err := b2.Commit(false); err != nil {
		t.Fatalf("b2 Commit: %v", err)
	}
	_ = b2.Close()

	// snap1 must still observe the exact pre-b2 state.
	it1, err := snap1.NewIter(nil, nil)
	if err != nil {
		t.Fatalf("snap1.NewIter: %v", err)
	}
	got1 := collectIter(t, it1)
	_ = it1.Close()
	want1 := [][2]string{{"empty", ""}, {"k1", "v1"}, {"k2", "v2"}, {"k3", "v3"}, {"k4", "v4"}}
	if fmt.Sprint(got1) != fmt.Sprint(want1) {
		t.Fatalf("snap1 entries = %v, want %v", got1, want1)
	}

	// Current engine reflects b2.
	it2, err := eng.NewIter([]byte("k1"), []byte("k5"))
	if err != nil {
		t.Fatalf("eng.NewIter: %v", err)
	}
	got2 := collectIter(t, it2)
	want2 := [][2]string{{"k3", "v3-reborn"}, {"k4", "v4"}}
	if fmt.Sprint(got2) != fmt.Sprint(want2) {
		t.Fatalf("eng [k1,k5) = %v, want %v", got2, want2)
	}
	got2Rev := collectIterReverse(t, it2)
	want2Rev := [][2]string{{"k4", "v4"}, {"k3", "v3-reborn"}}
	if fmt.Sprint(got2Rev) != fmt.Sprint(want2Rev) {
		t.Fatalf("eng reverse [k1,k5) = %v, want %v", got2Rev, want2Rev)
	}
	if !it2.SeekGE([]byte("k3")) || string(it2.Key()) != "k3" {
		t.Fatalf("SeekGE(k3) failed")
	}
	if !it2.SeekLT([]byte("k4")) || string(it2.Key()) != "k3" {
		t.Fatalf("SeekLT(k4) failed")
	}
	if it2.Prev() {
		t.Fatalf("Prev() before first should return false")
	}
	if !it2.Next() || string(it2.Key()) != "k3" {
		t.Fatalf("Next() after Prev() off front should land on k3")
	}
	_ = it2.Close()

	// Empty upper bound []byte{} yields empty range.
	itEmpty, err := eng.NewIter(nil, []byte{})
	if err != nil {
		t.Fatalf("NewIter(nil, empty): %v", err)
	}
	if itEmpty.First() {
		t.Fatalf("expected empty range for upper=[]byte{}")
	}
	_ = itEmpty.Close()

	// Closed snapshot and engine return ErrClosed.
	_ = snap1.Close()
	if _, _, err := snap1.Get([]byte("k1")); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed snap Get = %v, want ErrClosed", err)
	}
	_ = eng.Close()
	if _, _, err := eng.Get([]byte("k3")); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed eng Get = %v, want ErrClosed", err)
	}
}

// -----------------------------------------------------------------------------
// 2. Patch: canonical Dump(), LEB128 encoding, PatchHash, DecodePatch hardening
// -----------------------------------------------------------------------------

func TestPatchDumpHashAndDecode(t *testing.T) {
	t.Parallel()

	// Empty patch hashes to SHA3-256("").
	empty := NewPatch()
	if dump := empty.Dump(); len(dump) != 0 {
		t.Fatalf("empty Dump len = %d, want 0", len(dump))
	}
	wantEmptyHash := types.Hash(crypto.SHA3256(nil))
	if got := empty.PatchHash(); got != wantEmptyHash {
		t.Fatalf("empty PatchHash = %s, want %s", got, wantEmptyHash)
	}

	// Exact binary encoding verification (Put=0x01, Delete=0x00, LEB128 uvarint, ascending key order).
	p1 := NewPatch()
	p1.Put([]byte("b"), []byte("old"))
	p1.Put([]byte("b"), []byte("val")) // last-write-wins dedup
	p1.Delete([]byte("a"))
	p1.Put([]byte("c"), []byte{}) // live 0-byte value

	p2 := NewPatch()
	p2.Put([]byte("c"), []byte{})
	p2.Put([]byte("a"), []byte("temp"))
	p2.Delete([]byte("a"))
	p2.Put([]byte("b"), []byte("val"))

	if !bytes.Equal(p1.Dump(), p2.Dump()) {
		t.Fatalf("insertion order affected Patch.Dump(): %x vs %x", p1.Dump(), p2.Dump())
	}
	if p1.PatchHash() != p2.PatchHash() {
		t.Fatalf("PatchHash mismatch across equivalent patches")
	}

	wantDump := []byte{
		0x00, 0x01, 'a', // Delete("a")
		0x01, 0x01, 'b', 0x03, 'v', 'a', 'l', // Put("b", "val")
		0x01, 0x01, 'c', 0x00, // Put("c", "")
	}
	if !bytes.Equal(p1.Dump(), wantDump) {
		t.Fatalf("Dump = %x, want %x", p1.Dump(), wantDump)
	}

	// Multi-byte uvarint (>= 128 bytes) round-trip.
	bigVal := bytes.Repeat([]byte{0xab}, 300)
	p1.Put([]byte("long"), bigVal)
	dec, err := DecodePatch(p1.Dump())
	if err != nil {
		t.Fatalf("DecodePatch: %v", err)
	}
	if !bytes.Equal(dec.Dump(), p1.Dump()) {
		t.Fatalf("round-trip Dump mismatch")
	}
	eLong, ok := dec.Get([]byte("long"))
	if !ok || eLong.Deleted || !bytes.Equal(eLong.Value, bigVal) {
		t.Fatalf("decoded long value mismatch")
	}
	eEmpty, ok := dec.Get([]byte("c"))
	if !ok || eEmpty.Deleted || eEmpty.Value == nil || len(eEmpty.Value) != 0 {
		t.Fatalf("decoded empty live value = %+v", eEmpty)
	}

	// ExcludeKeys leaves original untouched; RemoveKeys mutates in place.
	excl := p1.ExcludeKeys([]byte("a"), []byte("long"))
	if excl.Len() != 2 || excl.Has([]byte("a")) || excl.Has([]byte("long")) {
		t.Fatalf("ExcludeKeys failed: len=%d", excl.Len())
	}
	if !p1.Has([]byte("a")) || !p1.Has([]byte("long")) {
		t.Fatalf("ExcludeKeys mutated source patch")
	}
	cloned := p1.Clone()
	cloned.RemoveKeys([]byte("a"))
	if cloned.Has([]byte("a")) || !p1.Has([]byte("a")) {
		t.Fatalf("RemoveKeys on clone affected source")
	}

	// Corrupt, non-canonical, & OOM-bomb payloads must fail cleanly with ErrCorruptPatch.
	corruptCases := [][]byte{
		{0x02, 0x01, 'a'}, // invalid tag
		{0x00},            // missing key len
		{0x00, 0x80},      // truncated uvarint
		{0x00, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f},             // forged huge key len
		{0x00, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}, // varint overflow
		{0x00, 0x05, 'a', 'b'}, // truncated key bytes
		{0x01, 0x01, 'a'},      // missing value len
		{0x01, 0x01, 'a', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f}, // forged huge val len
		{0x01, 0x01, 'a', 0x05, 'x', 'y'},                                 // truncated val bytes
		{0x00, 0x80, 0x00},                                                // overlong uvarint (0) for key len
		{0x00, 0x81, 0x00, 'a'},                                           // overlong uvarint (1) for key len
		{0x01, 0x01, 'a', 0x80, 0x00},                                     // overlong uvarint (0) for val len
		{0x01, 0x01, 'a', 0x81, 0x00, 'v'},                                // overlong uvarint (1) for val len
		{0x01, 0x01, 'a', 0x01, '1', 0x01, 0x01, 'a', 0x01, '2'},          // duplicate key (Put+Put)
		{0x01, 0x01, 'a', 0x01, '1', 0x00, 0x01, 'a'},                     // duplicate key (Put+Delete)
		{0x01, 0x01, 'b', 0x01, '1', 0x01, 0x01, 'a', 0x01, '2'},          // unsorted keys ("b" before "a")
	}
	for i, bad := range corruptCases {
		if _, err := DecodePatch(bad); !errors.Is(err, ErrCorruptPatch) {
			t.Fatalf("corrupt case %d (%x): got %v, want ErrCorruptPatch", i, bad, err)
		}
	}
}

// -----------------------------------------------------------------------------
// 3. FlatOverlay: tombstones, Save/Reset/Done (incl. Reset without Save),
//    canonical sorting, SetFrontier exclusion, merged iterator, closer hygiene
// -----------------------------------------------------------------------------

func TestFlatOverlaySemanticsAndUndoLog(t *testing.T) {
	t.Parallel()

	base := NewMemEngine()
	defer base.Close()

	b := base.NewBatch()
	_ = b.Set([]byte("p:base1"), []byte("b1"))
	_ = b.Set([]byte("p:base2"), []byte("b2"))
	_ = b.Set([]byte("p:base3"), []byte("b3"))
	_ = b.Set([]byte("q:other"), []byte("outside"))
	_ = b.Commit(false)
	_ = b.Close()

	hot := NewHotStateCache(64 << 10)
	hot.Put([]byte("p:base1"), []byte("b1"))
	hot.Put([]byte("p:base2"), []byte("b2"))

	tracker := &trackingCloserReader{inner: base}
	ov := NewFlatOverlay(tracker, hot, []byte("p:"))

	// Put/Get same key & other key.
	ov.Put([]byte("k1"), []byte("v1"))
	if v, ok, err := ov.Get([]byte("k1")); err != nil || !ok || string(v) != "v1" {
		t.Fatalf("Get(k1) = (%q, %v, %v)", v, ok, err)
	}
	// Hit HotStateCache for base1 (0 base calls).
	if v, ok, err := ov.Get([]byte("base1")); err != nil || !ok || string(v) != "b1" {
		t.Fatalf("Get(base1) = (%q, %v, %v)", v, ok, err)
	}
	if tracker.opened.Load() != 0 {
		t.Fatalf("expected HotStateCache hit, got %d base reads", tracker.opened.Load())
	}
	// Miss HotStateCache -> base3 reads from base and immediately closes io.Closer.
	if v, ok, err := ov.Get([]byte("base3")); err != nil || !ok || string(v) != "b3" {
		t.Fatalf("Get(base3) = (%q, %v, %v)", v, ok, err)
	}
	if tracker.opened.Load() != 1 || tracker.closed.Load() != 1 {
		t.Fatalf("closer leak check: opened=%d closed=%d", tracker.opened.Load(), tracker.closed.Load())
	}

	// Delete hides BOTH HotStateCache AND base (never falls through!).
	ov.Delete([]byte("base1"))
	ov.Delete([]byte("base3"))
	if v, ok, err := ov.Get([]byte("base1")); err != nil || ok || v != nil {
		t.Fatalf("deleted base1 fell through to hot cache: (%q, %v, %v)", v, ok, err)
	}
	if v, ok, err := ov.Get([]byte("base3")); err != nil || ok || v != nil {
		t.Fatalf("deleted base3 fell through to base: (%q, %v, %v)", v, ok, err)
	}

	// Put after Delete restores key cleanly (including empty slice).
	ov.Put([]byte("base1"), []byte{})
	if v, ok, err := ov.Get([]byte("base1")); err != nil || !ok || v == nil || len(v) != 0 {
		t.Fatalf("Put empty after Delete = (%#v, %v, %v)", v, ok, err)
	}

	// CRITICAL spec/09 §3.2 invariant: Reset() with NO active Save() MUST be a no-op!
	ov.Put([]byte("seq_cursor"), []byte("42"))
	ov.Reset()
	if v, ok, err := ov.Get([]byte("seq_cursor")); err != nil || !ok || string(v) != "42" {
		t.Fatalf("Reset without Save wiped pre-Save write: (%q, %v, %v)", v, ok, err)
	}

	// Save -> mutate -> Reset preserves pre-Save writes and restores exact prior values.
	ov.Save()
	ov.Put([]byte("seq_cursor"), []byte("99"))
	ov.Put([]byte("ephemeral"), []byte("gone"))
	ov.Delete([]byte("k1"))
	// Nested checkpoint: inner Done keeps writes until outer Reset unwinds both!
	ov.Save()
	ov.Put([]byte("nested"), []byte("inner"))
	ov.Done()
	ov.Reset()

	if v, ok, err := ov.Get([]byte("seq_cursor")); err != nil || !ok || string(v) != "42" {
		t.Fatalf("seq_cursor after Save/Reset = (%q, %v, %v), want 42", v, ok, err)
	}
	if v, ok, err := ov.Get([]byte("k1")); err != nil || !ok || string(v) != "v1" {
		t.Fatalf("k1 after Save/Reset = (%q, %v, %v), want v1", v, ok, err)
	}
	if _, ok, err := ov.Get([]byte("ephemeral")); err != nil || ok {
		t.Fatalf("ephemeral survived Reset")
	}
	if _, ok, err := ov.Get([]byte("nested")); err != nil || ok {
		t.Fatalf("nested write survived outer Reset")
	}

	// Save -> mutate -> Done commits writes; subsequent Reset without Save is no-op.
	ov.Save()
	ov.Put([]byte("committed"), []byte("yes"))
	ov.Done()
	ov.Reset()
	if v, ok, err := ov.Get([]byte("committed")); err != nil || !ok || string(v) != "yes" {
		t.Fatalf("committed write lost after Done+Reset")
	}

	// Merged iterator over base + overlay (respecting prefix, overwrites, and Delete tombstones).
	it, err := ov.NewIter(nil, nil)
	if err != nil {
		t.Fatalf("ov.NewIter: %v", err)
	}
	gotFwd := collectIter(t, it)
	wantFwd := [][2]string{
		{"base1", ""},
		{"base2", "b2"},
		{"committed", "yes"},
		{"k1", "v1"},
		{"seq_cursor", "42"},
	}
	if fmt.Sprint(gotFwd) != fmt.Sprint(wantFwd) {
		t.Fatalf("overlay forward iter = %v, want %v", gotFwd, wantFwd)
	}
	gotRev := collectIterReverse(t, it)
	for i := range wantFwd {
		if gotRev[i] != wantFwd[len(wantFwd)-1-i] {
			t.Fatalf("overlay reverse iter mismatch at %d: got %v want %v", i, gotRev, wantFwd)
		}
	}
	// Direction switches on overlay iterator.
	if !it.SeekGE([]byte("base2")) || string(it.Key()) != "base2" {
		t.Fatalf("overlay SeekGE(base2) failed")
	}
	if !it.Prev() || string(it.Key()) != "base1" {
		t.Fatalf("overlay Prev() after SeekGE failed: key=%q valid=%v", it.Key(), it.Valid())
	}
	if it.Prev() {
		t.Fatalf("overlay Prev() off front should be false")
	}
	if !it.Next() || string(it.Key()) != "base1" {
		t.Fatalf("overlay Next() after Prev off front should return base1")
	}
	_ = it.Close()
}

func TestFlatOverlayChangesSortingAndSetFrontierExclusion(t *testing.T) {
	t.Parallel()

	ov := NewFlatOverlay(nil, nil, nil)
	// Insert keys in non-sorted order including SetFrontier keys [0x00], [0x01||h], [0x02||be_u64].
	keys := [][]byte{
		{0x09, 'z'},
		{0x00},
		{0x03, 'b'},
		{0x01, 0xaa, 0xbb},
		{0x03, 'a'},
		{0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01},
		{0x05, 'm'},
	}
	for i, k := range keys {
		ov.Put(k, []byte{byte(i + 1)})
	}
	// Overwrite same key to ensure deduplication.
	ov.Put([]byte{0x03, 'a'}, []byte{0x99})

	all := ov.Changes()
	entries := all.Entries()
	if len(entries) != len(keys) {
		t.Fatalf("Changes len = %d, want %d", len(entries), len(keys))
	}
	for i := 1; i < len(entries); i++ {
		if bytes.Compare(entries[i-1].Key, entries[i].Key) >= 0 {
			t.Fatalf("Changes not strictly sorted at %d: %x >= %x", i, entries[i-1].Key, entries[i].Key)
		}
	}

	// AccountBlock ChangesHash excludes SetFrontier keys ([0x00], [0x01..], [0x02..]).
	excl := ov.ChangesExcludingPrefixes([]byte{0x00}, []byte{0x01}, []byte{0x02})
	if excl.Len() != 4 {
		t.Fatalf("ChangesExcludingPrefixes len = %d, want 4", excl.Len())
	}
	if excl.Has([]byte{0x00}) || excl.Has([]byte{0x01, 0xaa, 0xbb}) {
		t.Fatalf("SetFrontier key leaked into excluded patch")
	}
	// Exact key exclusion also matches.
	exclExact := ov.ChangesExcluding(keys[1], keys[3], keys[5])
	if !bytes.Equal(excl.Dump(), exclExact.Dump()) {
		t.Fatalf("ChangesExcluding and ChangesExcludingPrefixes diverged")
	}

	// OverlayPool cleanly resets state and drops oversized arena buffers.
	pool := NewOverlayPool()
	o1 := pool.Get(nil, nil, nil)
	o1.Put([]byte("big"), make([]byte, maxPooledOverlayArena+1024))
	o1.Save()
	pool.Put(o1)

	o2 := pool.Get(nil, nil, nil)
	if o2.Len() != 0 {
		t.Fatalf("pooled overlay retained %d entries", o2.Len())
	}
	if cap(o2.arena) > maxPooledOverlayArena {
		t.Fatalf("pooled overlay retained oversized arena cap=%d", cap(o2.arena))
	}
	pool.Put(o2)
}

// -----------------------------------------------------------------------------
// 4. HotStateCache: sharding, bounded eviction, concurrency under -race
// -----------------------------------------------------------------------------

func TestHotStateCacheBoundsAndConcurrency(t *testing.T) {
	t.Parallel()

	cache := NewHotStateCache(256 * 1024) // 1 KiB per shard
	// Put values exceeding single-shard cap to trigger eviction.
	for i := 0; i < 1000; i++ {
		k := []byte(fmt.Sprintf("key-%04d", i))
		v := bytes.Repeat([]byte{byte(i)}, 200)
		cache.Put(k, v)
	}
	st := cache.Stats()
	if st.Bytes > st.MaxBytes {
		t.Fatalf("HotStateCache exceeded budget: %d > %d", st.Bytes, st.MaxBytes)
	}
	if st.Evictions == 0 {
		t.Fatalf("expected non-zero evictions under tight budget")
	}

	// Returned slice copy must not mutate cache contents.
	cache.Put([]byte("immut"), []byte("hello"))
	got, ok := cache.Get([]byte("immut"))
	if !ok || string(got) != "hello" {
		t.Fatalf("Get(immut) = (%q, %v)", got, ok)
	}
	got[0] = 'X'
	got2, _ := cache.Get([]byte("immut"))
	if string(got2) != "hello" {
		t.Fatalf("caller mutation corrupted HotStateCache: got %q", got2)
	}

	// Oversized single entry must delete any stale previous value.
	cache.Put([]byte("huge"), bytes.Repeat([]byte{1}, 4096))
	if _, ok := cache.Get([]byte("huge")); ok {
		t.Fatalf("oversized entry should not be cached")
	}
	cache.Put([]byte("shrink"), []byte("old"))
	cache.Put([]byte("shrink"), bytes.Repeat([]byte{2}, 4096))
	if _, ok := cache.Get([]byte("shrink")); ok {
		t.Fatalf("stale value survived oversized overwrite")
	}

	// Concurrent 16-goroutine reads + writer updates under -race.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
					k := []byte(fmt.Sprintf("hot-%d", (id+i)%64))
					_, _ = cache.Get(k)
				}
			}
		}(g)
	}
	for step := 0; step < 500; step++ {
		k := []byte(fmt.Sprintf("hot-%d", step%64))
		if step%3 == 0 {
			cache.Delete(k)
		} else {
			cache.Put(k, []byte(fmt.Sprintf("val-%d", step)))
		}
	}
	close(stop)
	wg.Wait()
}

// -----------------------------------------------------------------------------
// 5. VersionedStore: Rollback left-inverse, native Delete, PreserveEmptyValues,
//    Pop cleanup & HotStateCache coherence, RollbackLimit, FinalityWatermark
// -----------------------------------------------------------------------------

func TestVersionedStoreRollbackNativeDeleteAndHotCache(t *testing.T) {
	t.Parallel()

	eng := NewMemEngine()
	defer eng.Close()
	hot := NewHotStateCache(1 << 20)

	opts := DefaultVersionedOptions()
	opts.HotCache = hot
	store, err := NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	// Height mismatch rejected.
	if err := store.Add(2, testHash(2), NewPatch()); !errors.Is(err, ErrHeightMismatch) {
		t.Fatalf("Add(2) on empty store = %v, want ErrHeightMismatch", err)
	}
	// Pop on empty store returns ErrEmptyStore.
	if err := store.Pop(); !errors.Is(err, ErrEmptyStore) {
		t.Fatalf("Pop on empty store = %v, want ErrEmptyStore", err)
	}

	// Height 1: insert a, b, c.
	p1 := NewPatch()
	p1.Put([]byte("a"), []byte("a1"))
	p1.Put([]byte("b"), []byte("b1"))
	p1.Put([]byte("c"), []byte("c1"))
	if err := store.Add(1, testHash(1), p1); err != nil {
		t.Fatalf("Add(1): %v", err)
	}

	// Height 2: overwrite a, delete b, insert d, delete nonexistent ghost.
	p2 := NewPatch()
	p2.Put([]byte("a"), []byte("a2"))
	p2.Delete([]byte("b"))
	p2.Put([]byte("d"), []byte("d2"))
	p2.Delete([]byte("ghost"))
	if err := store.Add(2, testHash(2), p2); err != nil {
		t.Fatalf("Add(2): %v", err)
	}

	// Native physical Delete: [0x55]||"b" MUST be absent in underlying KVEngine!
	if _, _, err := eng.Get(append([]byte{PrefixFrontier}, []byte("b")...)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("native Delete failed: [0x55]||b returned %v, want ErrNotFound", err)
	}
	// Deleting nonexistent "ghost" must NOT create an entry in rollback[2].
	rb2, err := store.GetRollbackPatch(2)
	if err != nil {
		t.Fatalf("GetRollbackPatch(2): %v", err)
	}
	if rb2.Has([]byte("ghost")) {
		t.Fatalf("rollback[2] wrongly recorded nonexistent deleted key ghost")
	}

	// Check HotStateCache reflects height 2.
	if v, ok := hot.Get([]byte("a")); !ok || string(v) != "a2" {
		t.Fatalf("hot[a] = (%q, %v), want a2", v, ok)
	}
	if _, ok := hot.Get([]byte("b")); ok {
		t.Fatalf("hot[b] still present after Delete at h=2")
	}
	if v, ok := hot.Get([]byte("d")); !ok || string(v) != "d2" {
		t.Fatalf("hot[d] = (%q, %v), want d2", v, ok)
	}

	// Pop height 2 -> exact restoration of height 1 + cleanup of [0x66]/[0x77] + HotStateCache rewind!
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop(2->1): %v", err)
	}
	if f := store.Frontier(); f.Height != 1 || f.Hash != testHash(1) {
		t.Fatalf("frontier after Pop = %+v, want height=1 hash=%s", f, testHash(1))
	}
	// Forward and rollback patches for height 2 MUST be deleted!
	if _, err := store.GetForwardPatch(2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetForwardPatch(2) after Pop = %v, want ErrNotFound", err)
	}
	if _, err := store.GetRollbackPatch(2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRollbackPatch(2) after Pop = %v, want ErrNotFound", err)
	}
	// HotStateCache MUST NOT serve stale height-2 values!
	if v, ok := hot.Get([]byte("a")); !ok || string(v) != "a1" {
		t.Fatalf("hot[a] after Pop = (%q, %v), want a1", v, ok)
	}
	if v, ok := hot.Get([]byte("b")); !ok || string(v) != "b1" {
		t.Fatalf("hot[b] after Pop = (%q, %v), want b1", v, ok)
	}
	if _, ok := hot.Get([]byte("d")); ok {
		t.Fatalf("hot[d] served stale key after Pop!")
	}

	// FrontierView verifies exact height-1 state and native physical Delete of "d".
	view := store.AcquireView()
	for _, kv := range [][2]string{{"a", "a1"}, {"b", "b1"}, {"c", "c1"}} {
		v, ok, err := view.GetBytes([]byte(kv[0]))
		if err != nil || !ok || string(v) != kv[1] {
			t.Fatalf("view[%s] = (%q, %v, %v), want %q", kv[0], v, ok, err, kv[1])
		}
	}
	if _, ok, err := view.GetBytes([]byte("d")); err != nil || ok {
		t.Fatalf("view[d] survived Pop")
	}
	view.Release()
	if _, _, err := eng.Get(append([]byte{PrefixFrontier}, []byte("d")...)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Pop did not physically delete [0x55]||d: %v", err)
	}

	// Metadata lives directly at [0x6d]||metaKey and survives reopen cleanly.
	sporkAddr := bytes.Repeat([]byte{0x42}, 20)
	if err := store.PutMetadata([]byte("genesis-spork-address"), sporkAddr); err != nil {
		t.Fatalf("PutMetadata: %v", err)
	}
	gotMeta, err := store.GetMetadata([]byte("genesis-spork-address"))
	if err != nil || !bytes.Equal(gotMeta, sporkAddr) {
		t.Fatalf("GetMetadata = (%x, %v)", gotMeta, err)
	}
	rawMeta, closer, err := eng.Get(append([]byte{PrefixMetadata}, []byte("genesis-spork-address")...))
	if err != nil || !bytes.Equal(rawMeta, sporkAddr) {
		t.Fatalf("raw [0x6d] metadata mismatch: (%x, %v)", rawMeta, err)
	}
	_ = closer.Close()

	// Reserved/empty metadata keys (empty or starting with 0x00) MUST be rejected.
	for _, badKey := range [][]byte{nil, {}, {0x00}, {0x00, 'f'}, {0x00, 'h', 0, 0, 0, 0, 0, 0, 0, 1}} {
		if _, err := store.GetMetadata(badKey); !errors.Is(err, ErrInvalidMetadataKey) {
			t.Fatalf("GetMetadata(%x) = %v, want ErrInvalidMetadataKey", badKey, err)
		}
		if err := store.PutMetadata(badKey, []byte("evil")); !errors.Is(err, ErrInvalidMetadataKey) {
			t.Fatalf("PutMetadata(%x) = %v, want ErrInvalidMetadataKey", badKey, err)
		}
		if err := store.DeleteMetadata(badKey); !errors.Is(err, ErrInvalidMetadataKey) {
			t.Fatalf("DeleteMetadata(%x) = %v, want ErrInvalidMetadataKey", badKey, err)
		}
	}

	// Close and reopen over the same engine: frontier height, hash, and metadata persist.
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := store.GetMetadata([]byte("genesis-spork-address")); !errors.Is(err, ErrClosed) {
		t.Fatalf("GetMetadata after Close = %v, want ErrClosed", err)
	}

	reopened, err := NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("reopen NewVersionedStore: %v", err)
	}
	defer reopened.Close()
	if f := reopened.Frontier(); f.Height != 1 || f.Hash != testHash(1) {
		t.Fatalf("reopened frontier = %+v, want height=1 hash=%s", f, testHash(1))
	}
	if err := reopened.DeleteMetadata([]byte("genesis-spork-address")); err != nil {
		t.Fatalf("DeleteMetadata: %v", err)
	}
	if _, err := reopened.GetMetadata([]byte("genesis-spork-address")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetMetadata after Delete = %v, want ErrNotFound", err)
	}
}

func TestVersionedStorePreserveEmptyValuesAndLegacyTombstoneEquivalence(t *testing.T) {
	t.Parallel()

	// Mode A: PreserveEmptyValues = true (ChainCache 0x01 tag + native Delete)
	engA := NewMemEngine()
	defer engA.Close()
	hotA := NewHotStateCache(64 << 10)
	storeA, err := NewVersionedStore(engA, VersionedOptions{
		FullDelete:          true,
		PreserveEmptyValues: true,
		StoreForwardPatches: false,
		RollbackLimit:       3,
		HotCache:            hotA,
	})
	if err != nil {
		t.Fatalf("NewVersionedStore(A): %v", err)
	}
	defer storeA.Close()

	p1 := NewPatch()
	p1.Put([]byte("marker"), []byte{}) // live 0-byte value!
	p1.Put([]byte("val"), []byte{0x07})
	if err := storeA.Add(1, testHash(1), p1); err != nil {
		t.Fatalf("Add(1): %v", err)
	}

	// Verify on-disk physical tag [0x01] for empty live value.
	rawTag, c, err := engA.Get(append([]byte{PrefixFrontier}, []byte("marker")...))
	if err != nil || !bytes.Equal(rawTag, []byte{frontierLiveTag}) {
		t.Fatalf("expected physical [0x01] tag for empty live value, got (%x, %v)", rawTag, err)
	}
	_ = c.Close()

	// Verify FrontierView.Get and NewIter decode empty live value cleanly.
	v1 := storeA.AcquireView()
	mv, ok, err := v1.GetBytes([]byte("marker"))
	if err != nil || !ok || mv == nil || len(mv) != 0 {
		t.Fatalf("GetBytes(marker) = (%#v, %v, %v), want non-nil empty slice", mv, ok, err)
	}
	it, err := v1.NewPrefixIter(nil)
	if err != nil {
		t.Fatalf("NewPrefixIter: %v", err)
	}
	gotIt := collectIter(t, it)
	_ = it.Close()
	v1.Release()
	if len(gotIt) != 2 || gotIt[0][0] != "marker" || gotIt[0][1] != "" || gotIt[1][0] != "val" {
		t.Fatalf("PreserveEmptyValues iter = %v", gotIt)
	}

	// Height 2 overwrites marker with non-empty; Pop must restore live empty []byte{} (not ErrNotFound!).
	p2 := NewPatch()
	p2.Put([]byte("marker"), []byte{0x99})
	p2.Delete([]byte("val"))
	if err := storeA.Add(2, testHash(2), p2); err != nil {
		t.Fatalf("Add(2): %v", err)
	}
	// Native Delete removed [0x55]||val physically.
	if _, _, err := engA.Get(append([]byte{PrefixFrontier}, []byte("val")...)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected physical deletion of val, got %v", err)
	}
	if err := storeA.Pop(); err != nil {
		t.Fatalf("Pop(2->1): %v", err)
	}
	vRestored := storeA.AcquireView()
	mv2, ok2, err := vRestored.GetBytes([]byte("marker"))
	vRestored.Release()
	if err != nil || !ok2 || mv2 == nil || len(mv2) != 0 {
		t.Fatalf("marker after Pop = (%#v, %v, %v), want live empty slice", mv2, ok2, err)
	}

	// Verify RollbackLimit = 3 prunes rollbacks older than 3 heights AND prunes
	// unreachable height-hash metadata (< h - RollbackLimit) while retaining boundary hash.
	for h := uint64(2); h <= 6; h++ {
		p := NewPatch()
		p.Put([]byte(fmt.Sprintf("k%d", h)), []byte{byte(h)})
		if err := storeA.Add(h, testHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}
	for h := uint64(1); h <= 3; h++ {
		if _, err := storeA.GetRollbackPatch(h); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected rollback[%d] pruned (RollbackLimit=3), got %v", h, err)
		}
	}
	for h := uint64(4); h <= 6; h++ {
		if _, err := storeA.GetRollbackPatch(h); err != nil {
			t.Fatalf("expected rollback[%d] retained, got %v", h, err)
		}
	}
	// Height-hash metadata for heights 1..2 (< 6 - 3 = 3) MUST be pruned; 3..6 retained!
	for h := uint64(1); h <= 2; h++ {
		hk := makeHeightHashMetaKey(h)
		if _, _, err := engA.Get(hk[:]); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected heightHash[%d] pruned, got %v", h, err)
		}
	}
	for h := uint64(3); h <= 6; h++ {
		hk := makeHeightHashMetaKey(h)
		raw, c, err := engA.Get(hk[:])
		if err != nil {
			t.Fatalf("expected heightHash[%d] retained, got %v", h, err)
		}
		_ = c.Close()
		if len(raw) != types.HashSize {
			t.Fatalf("heightHash[%d] len = %d, want %d", h, len(raw), types.HashSize)
		}
	}
	// PopTo(2) requires rollback[3] which was pruned -> must fail atomically leaving height=6!
	if err := storeA.PopTo(2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("PopTo(2) beyond RollbackLimit = %v, want ErrNotFound", err)
	}
	if storeA.Height() != 6 {
		t.Fatalf("failed PopTo(2) mutated height to %d, want 6", storeA.Height())
	}
	// Popping all 3 retained heights (6 -> 3) must succeed and recover exact boundary hash(3)!
	if err := storeA.PopTo(3); err != nil {
		t.Fatalf("PopTo(3) within RollbackLimit: %v", err)
	}
	if f := storeA.Frontier(); f.Height != 3 || f.Hash != testHash(3) {
		t.Fatalf("frontier after PopTo(3) = %+v, want height=3 hash=%s", f, testHash(3))
	}
	// StoreForwardPatches=false: [0x66] must not be written.
	if _, err := storeA.GetForwardPatch(3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected no forward patch when StoreForwardPatches=false, got %v", err)
	}

	// Mode B: FullDelete=true vs FullDelete=false (legacy empty tombstone) logical equivalence.
	engNative := NewMemEngine()
	defer engNative.Close()
	engLegacy := NewMemEngine()
	defer engLegacy.Close()
	sNative, _ := NewVersionedStore(engNative, VersionedOptions{FullDelete: true, StoreForwardPatches: true})
	defer sNative.Close()
	sLegacy, _ := NewVersionedStore(engLegacy, VersionedOptions{FullDelete: false, StoreForwardPatches: true})
	defer sLegacy.Close()

	seq := []*Patch{
		func() *Patch {
			p := NewPatch()
			p.Put([]byte("a"), []byte("1"))
			p.Put([]byte("b"), []byte("2"))
			return p
		}(),
		func() *Patch { p := NewPatch(); p.Delete([]byte("a")); p.Put([]byte("c"), []byte("3")); return p }(),
		func() *Patch { p := NewPatch(); p.Put([]byte("a"), []byte("4")); p.Delete([]byte("b")); return p }(),
	}
	for i, p := range seq {
		h := uint64(i + 1)
		if err := sNative.Add(h, testHash(h), p); err != nil {
			t.Fatalf("sNative.Add(%d): %v", h, err)
		}
		if err := sLegacy.Add(h, testHash(h), p); err != nil {
			t.Fatalf("sLegacy.Add(%d): %v", h, err)
		}
	}
	for step := 0; step < 3; step++ {
		vn := sNative.AcquireView()
		vl := sLegacy.AcquireView()
		itN, _ := vn.NewIter(nil, nil)
		itL, _ := vl.NewIter(nil, nil)
		gotN := collectIter(t, itN)
		gotL := collectIter(t, itL)
		_ = itN.Close()
		_ = itL.Close()
		vn.Release()
		vl.Release()
		if fmt.Sprint(gotN) != fmt.Sprint(gotL) {
			t.Fatalf("native vs legacy tombstone mismatch at pop step %d: %v vs %v", step, gotN, gotL)
		}
		if err := sNative.Pop(); err != nil {
			t.Fatalf("sNative.Pop: %v", err)
		}
		if err := sLegacy.Pop(); err != nil {
			t.Fatalf("sLegacy.Pop: %v", err)
		}
	}
}

func TestVersionedStoreFinalityWatermark(t *testing.T) {
	t.Parallel()

	eng := NewMemEngine()
	defer eng.Close()
	store, err := NewVersionedStore(eng, DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	for h := uint64(1); h <= 6; h++ {
		p := NewPatch()
		p.Put([]byte(fmt.Sprintf("k%d", h)), []byte{byte(h)})
		if err := store.Add(h, testHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}

	store.SetFinalizedHeight(5)
	store.SetFinalizedHeight(2) // monotonic: must NOT move backwards
	if got := store.FinalizedHeight(); got != 5 {
		t.Fatalf("FinalizedHeight = %d, want 5", got)
	}

	// PopTo(4) must fail atomically BEFORE popping height 6!
	if err := store.PopTo(4); !errors.Is(err, ErrBelowFinalizedHeight) {
		t.Fatalf("PopTo(4) = %v, want ErrBelowFinalizedHeight", err)
	}
	if store.Height() != 6 {
		t.Fatalf("failed PopTo(4) mutated height to %d, want 6", store.Height())
	}

	// Pop 6 -> 5 is allowed (5 >= finalizedHeight 5).
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop(6->5): %v", err)
	}
	// Pop 5 -> 4 is refused.
	if err := store.Pop(); !errors.Is(err, ErrBelowFinalizedHeight) {
		t.Fatalf("Pop(5->4) = %v, want ErrBelowFinalizedHeight", err)
	}
	if store.Height() != 5 {
		t.Fatalf("height after refused Pop = %d, want 5", store.Height())
	}
}

func TestVersionedStorePruneHashAtHeightAndResetAll(t *testing.T) {
	t.Parallel()

	eng := NewMemEngine()
	defer eng.Close()
	hot := NewHotStateCache(256 << 10)
	opts := DefaultVersionedOptions()
	opts.PreserveEmptyValues = true
	opts.HotCache = hot
	store, err := NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	for h := uint64(1); h <= 3; h++ {
		p := NewPatch()
		p.Put([]byte(fmt.Sprintf("k%d", h)), []byte{byte(h)})
		if err := store.Add(h, testHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}

	// HashAtHeight returns exact hashes for 0..3 and ErrNotFound above frontier.
	if h0, err := store.HashAtHeight(0); err != nil || h0 != types.ZeroHash {
		t.Fatalf("HashAtHeight(0) = (%s, %v), want ZeroHash", h0, err)
	}
	for h := uint64(1); h <= 3; h++ {
		got, err := store.HashAtHeight(h)
		if err != nil || got != testHash(h) {
			t.Fatalf("HashAtHeight(%d) = (%s, %v), want %s", h, got, err, testHash(h))
		}
	}
	if _, err := store.HashAtHeight(4); !errors.Is(err, ErrNotFound) {
		t.Fatalf("HashAtHeight(4) = %v, want ErrNotFound", err)
	}

	// PruneFrontierKeys removes k1 & k2 while keeping k3, height, hash, and updating HotCache.
	if err := store.PruneFrontierKeys([][]byte{[]byte("k1"), []byte("k2")}); err != nil {
		t.Fatalf("PruneFrontierKeys: %v", err)
	}
	if f := store.Frontier(); f.Height != 3 || f.Hash != testHash(3) {
		t.Fatalf("frontier changed after PruneFrontierKeys: %+v", f)
	}
	if _, ok := hot.Get([]byte("k1")); ok {
		t.Fatalf("HotCache served pruned key k1")
	}
	v := store.AcquireView()
	if _, ok, err := v.GetBytes([]byte("k1")); err != nil || ok {
		t.Fatalf("FrontierView still has pruned k1")
	}
	if val, ok, err := v.GetBytes([]byte("k3")); err != nil || !ok || !bytes.Equal(val, []byte{3}) {
		t.Fatalf("FrontierView[k3] = (%x, %v, %v), want [3]", val, ok, err)
	}
	v.Release()

	// Preserve user metadata across ResetAll, wipe frontier/patches/height back to 0.
	if err := store.PutMetadata([]byte("user-meta"), []byte("keep")); err != nil {
		t.Fatalf("PutMetadata: %v", err)
	}
	if err := store.ResetAll(); err != nil {
		t.Fatalf("ResetAll: %v", err)
	}
	if f := store.Frontier(); f.Height != 0 || f.Hash != types.ZeroHash {
		t.Fatalf("frontier after ResetAll = %+v, want zero", f)
	}
	if _, ok := hot.Get([]byte("k3")); ok {
		t.Fatalf("HotCache not cleared by ResetAll")
	}
	if gotMeta, err := store.GetMetadata([]byte("user-meta")); err != nil || string(gotMeta) != "keep" {
		t.Fatalf("user metadata lost in ResetAll: (%q, %v)", gotMeta, err)
	}
	// Finalizing a height the store does not have is ignored (finality never
	// exceeds the frontier), so it cannot block ResetAll.
	store.SetFinalizedHeight(1)
	if got := store.FinalizedHeight(); got != 0 {
		t.Fatalf("SetFinalizedHeight(1) at height 0 set FinalizedHeight = %d, want 0", got)
	}

	// ResetAll must refuse when FinalityWatermark > 0: commit height 1 and
	// finalize it, so the watermark names a real committed height.
	p1 := NewPatch()
	p1.Put([]byte("k1"), []byte{0x11})
	if err := store.Add(1, testHash(101), p1); err != nil {
		t.Fatalf("Add(1) after ResetAll: %v", err)
	}
	store.SetFinalizedHeight(1)
	if got := store.FinalizedHeight(); got != 1 {
		t.Fatalf("FinalizedHeight = %d, want 1", got)
	}
	if err := store.ResetAll(); !errors.Is(err, ErrBelowFinalizedHeight) {
		t.Fatalf("ResetAll with FinalityWatermark=1 = %v, want ErrBelowFinalizedHeight", err)
	}
	if f := store.Frontier(); f.Height != 1 || f.Hash != testHash(101) {
		t.Fatalf("frontier after refused ResetAll = %+v, want height 1", f)
	}
	if val, ok := hot.Get([]byte("k1")); !ok || !bytes.Equal(val, []byte{0x11}) {
		t.Fatalf("refused ResetAll cleared HotCache[k1] = (%x, %v)", val, ok)
	}
}

// -----------------------------------------------------------------------------
// 6. BatchCommitter bit-for-bit equivalence vs single-height VersionedStore.Add
// -----------------------------------------------------------------------------

func TestBatchCommitterBitEquivalence(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(1337))
	keys := [][]byte{
		[]byte("k0"), []byte("k1"), []byte("k2"), []byte("k3"),
		[]byte("k4"), []byte("k5"), []byte("k6"), []byte("k7"),
	}

	const totalHeights = 25
	patches := make([]*Patch, totalHeights)
	for i := 0; i < totalHeights; i++ {
		p := NewPatch()
		ops := 1 + rng.Intn(6)
		for j := 0; j < ops; j++ {
			k := keys[rng.Intn(len(keys))]
			switch rng.Intn(3) {
			case 0:
				p.Delete(k)
			case 1:
				p.Put(k, []byte{})
			default:
				p.Put(k, []byte(fmt.Sprintf("h%d-op%d", i+1, j)))
			}
		}
		patches[i] = p
	}

	for _, preserveEmpty := range []bool{false, true} {
		engSerial := NewMemEngine()
		engBatch := NewMemEngine()
		hotSerial := NewHotStateCache(256 << 10)
		hotBatch := NewHotStateCache(256 << 10)

		optsSerial := DefaultVersionedOptions()
		optsSerial.PreserveEmptyValues = preserveEmpty
		optsSerial.RollbackLimit = 10
		optsSerial.HotCache = hotSerial

		optsBatch := DefaultVersionedOptions()
		optsBatch.PreserveEmptyValues = preserveEmpty
		optsBatch.RollbackLimit = 10
		optsBatch.HotCache = hotBatch

		sSerial, err := NewVersionedStore(engSerial, optsSerial)
		if err != nil {
			t.Fatalf("serial store: %v", err)
		}
		sBatch, err := NewVersionedStore(engBatch, optsBatch)
		if err != nil {
			t.Fatalf("batch store: %v", err)
		}

		// Commit height-by-height to sSerial.
		for i, p := range patches {
			h := uint64(i + 1)
			if err := sSerial.Add(h, testHash(h), p); err != nil {
				t.Fatalf("serial Add(%d): %v", h, err)
			}
		}

		// Commit in coalesced chunks (1, 5, 10, 9 = 25) to sBatch.
		chunks := []int{1, 5, 10, 9}
		cur := 0
		for _, sz := range chunks {
			bc, err := sBatch.NewBatchCommitter()
			if err != nil {
				t.Fatalf("NewBatchCommitter: %v", err)
			}
			for j := 0; j < sz; j++ {
				h := uint64(cur + 1)
				if err := bc.Stage(h, testHash(h), patches[cur]); err != nil {
					t.Fatalf("Stage(%d): %v", h, err)
				}
				cur++
			}
			if err := bc.Commit(); err != nil {
				t.Fatalf("BatchCommitter.Commit: %v", err)
			}
		}

		// Raw underlying KVEngine contents ([0x55], [0x66], [0x77], [0x6d]) MUST be 100% bit-identical!
		itS, _ := engSerial.NewIter(nil, nil)
		itB, _ := engBatch.NewIter(nil, nil)
		rawS := collectIter(t, itS)
		rawB := collectIter(t, itB)
		_ = itS.Close()
		_ = itB.Close()
		if fmt.Sprint(rawS) != fmt.Sprint(rawB) {
			t.Fatalf("preserveEmpty=%v: raw KVEngine diverged!\nserial=%v\nbatch=%v", preserveEmpty, rawS, rawB)
		}

		// HotStateCache contents MUST match for every key.
		for _, k := range keys {
			vs, oks := hotSerial.Get(k)
			vb, okb := hotBatch.Get(k)
			if oks != okb || !bytes.Equal(vs, vb) {
				t.Fatalf("preserveEmpty=%v HotCache[%s] mismatch: (%q,%v) vs (%q,%v)", preserveEmpty, k, vs, oks, vb, okb)
			}
		}

		// Pop last 10 heights (RollbackLimit=10) on both stores and assert exact state match at every height!
		for step := 0; step < 10; step++ {
			if err := sSerial.Pop(); err != nil {
				t.Fatalf("serial Pop(%d): %v", step, err)
			}
			if err := sBatch.Pop(); err != nil {
				t.Fatalf("batch Pop(%d): %v", step, err)
			}
			if sSerial.Frontier() != sBatch.Frontier() {
				t.Fatalf("frontier mismatch after Pop %d: %+v vs %+v", step, sSerial.Frontier(), sBatch.Frontier())
			}
			vs := sSerial.AcquireView()
			vb := sBatch.AcquireView()
			it1, _ := vs.NewIter(nil, nil)
			it2, _ := vb.NewIter(nil, nil)
			g1 := collectIter(t, it1)
			g2 := collectIter(t, it2)
			_ = it1.Close()
			_ = it2.Close()
			vs.Release()
			vb.Release()
			if fmt.Sprint(g1) != fmt.Sprint(g2) {
				t.Fatalf("frontier iter mismatch after Pop %d: %v vs %v", step, g1, g2)
			}
		}

		_ = sSerial.Close()
		_ = sBatch.Close()
		_ = engSerial.Close()
		_ = engBatch.Close()
	}
}

// TestBatchCommitterBaseAndStagedIdentifiers covers the read-only accessors
// MomentumPool.CommitCoalescedBatch uses to verify a batch against its items
// (LUP-141): Base is the anchored frontier, StagedIdentifiers is a private copy
// of the staged (hash, height) sequence, and both are safe on nil or closed
// committers.
func TestBatchCommitterBaseAndStagedIdentifiers(t *testing.T) {
	t.Parallel()

	var nilBC *BatchCommitter
	if !nilBC.IsClosed() {
		t.Fatalf("nil BatchCommitter IsClosed = false, want true")
	}
	if got := nilBC.Base(); got != types.ZeroHashHeight {
		t.Fatalf("nil BatchCommitter Base = %+v, want zero", got)
	}
	if got := nilBC.StagedIdentifiers(); got != nil {
		t.Fatalf("nil BatchCommitter StagedIdentifiers = %+v, want nil", got)
	}

	eng := NewMemEngine()
	defer eng.Close()
	store, err := NewVersionedStore(eng, DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	// Anchor on the empty store: Base is the zero frontier.
	bc0, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter(empty store): %v", err)
	}
	if got := bc0.Base(); got != store.Frontier() || got.Height != 0 {
		t.Fatalf("empty-store Base = %+v, want frontier %+v at height 0", got, store.Frontier())
	}
	bc0.Abort()

	p1 := NewPatch()
	p1.Put([]byte("k"), []byte("v1"))
	if err := store.Add(1, testHash(1), p1); err != nil {
		t.Fatalf("Add(1): %v", err)
	}
	anchor := types.HashHeight{Hash: testHash(1), Height: 1}

	bc, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	defer bc.Abort()

	// Empty batch: open, anchored on the frontier, nothing staged.
	if bc.IsClosed() {
		t.Fatalf("fresh BatchCommitter IsClosed = true, want false")
	}
	if got := bc.Base(); got != anchor {
		t.Fatalf("Base = %+v, want %+v", got, anchor)
	}
	if got := bc.StagedIdentifiers(); len(got) != 0 {
		t.Fatalf("empty batch StagedIdentifiers = %+v, want none", got)
	}

	// Multi-item batch: identifiers come back in staging order.
	want := make([]types.HashHeight, 0, 3)
	for h := uint64(2); h <= 4; h++ {
		p := NewPatch()
		p.Put([]byte("k"), []byte(fmt.Sprintf("v%d", h)))
		if err := bc.Stage(h, testHash(100+h), p); err != nil {
			t.Fatalf("Stage(%d): %v", h, err)
		}
		want = append(want, types.HashHeight{Hash: testHash(100 + h), Height: h})
	}
	assertIDs := func(ctx string, got []types.HashHeight) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: StagedIdentifiers len = %d, want %d (%+v)", ctx, len(got), len(want), got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: StagedIdentifiers[%d] = %+v, want %+v", ctx, i, got[i], want[i])
			}
		}
	}
	ids := bc.StagedIdentifiers()
	assertIDs("after staging 2..4", ids)
	if got := bc.Base(); got != anchor {
		t.Fatalf("Base after staging = %+v, want unchanged %+v", got, anchor)
	}

	// Mutating a returned slice must not leak into bc or later results.
	ids[0].Hash = testHash(999)
	ids[1].Height = 77
	ids[2] = types.ZeroHashHeight
	again := bc.StagedIdentifiers()
	assertIDs("after mutating an earlier result", again)
	if &again[0] == &ids[0] {
		t.Fatalf("StagedIdentifiers returned the same backing array twice")
	}

	// A rejected Stage leaves the staged sequence unchanged.
	if err := bc.Stage(9, testHash(9), NewPatch()); !errors.Is(err, ErrHeightMismatch) {
		t.Fatalf("Stage(9) err = %v, want ErrHeightMismatch", err)
	}
	assertIDs("after rejected Stage", bc.StagedIdentifiers())

	// After Commit: closed, staged heights discarded, Base still the original
	// anchor while the store frontier moved to the last staged height.
	if err := bc.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if !bc.IsClosed() {
		t.Fatalf("IsClosed after Commit = false, want true")
	}
	if got := bc.StagedIdentifiers(); got != nil {
		t.Fatalf("StagedIdentifiers after Commit = %+v, want nil", got)
	}
	if got := bc.Base(); got != anchor {
		t.Fatalf("Base after Commit = %+v, want original anchor %+v", got, anchor)
	}
	if f := store.Frontier(); f != want[len(want)-1] {
		t.Fatalf("store frontier after Commit = %+v, want %+v", f, want[len(want)-1])
	}

	// After Abort: closed and empty; Abort stays idempotent.
	bc2, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter(2): %v", err)
	}
	if err := bc2.Stage(5, testHash(105), NewPatch()); err != nil {
		t.Fatalf("bc2.Stage(5): %v", err)
	}
	if got := bc2.StagedIdentifiers(); len(got) != 1 || got[0] != (types.HashHeight{Hash: testHash(105), Height: 5}) {
		t.Fatalf("bc2 StagedIdentifiers = %+v, want [(105, 5)]", got)
	}
	bc2.Abort()
	bc2.Abort()
	if !bc2.IsClosed() {
		t.Fatalf("IsClosed after Abort = false, want true")
	}
	if got := bc2.StagedIdentifiers(); got != nil {
		t.Fatalf("StagedIdentifiers after Abort = %+v, want nil", got)
	}
	if got, wantBase := bc2.Base(), want[len(want)-1]; got != wantBase {
		t.Fatalf("Base after Abort = %+v, want %+v", got, wantBase)
	}
}

// TestBatchCommitterAnchoredOn pins AnchoredOn to the precondition Commit
// enforces (LUP-141): the same store, the same commit epoch, and the same
// (hash, height). It rejects a committer from another store that sits at an
// identical frontier, and a committer whose store was rolled back and re-added
// the identical momentum since it was anchored. In both cases Base() still
// equals the frontier's (hash, height).
func TestBatchCommitterAnchoredOn(t *testing.T) {
	t.Parallel()

	newStoreAt1 := func(t *testing.T) *VersionedStore {
		t.Helper()
		eng := NewMemEngine()
		t.Cleanup(func() { _ = eng.Close() })
		s, err := NewVersionedStore(eng, DefaultVersionedOptions())
		if err != nil {
			t.Fatalf("NewVersionedStore: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		p := NewPatch()
		p.Put([]byte("k"), []byte("v1"))
		if err := s.Add(1, testHash(1), p); err != nil {
			t.Fatalf("Add(1): %v", err)
		}
		return s
	}
	anchor := types.HashHeight{Hash: testHash(1), Height: 1}
	acquire := func(t *testing.T, s *VersionedStore) *FrontierView {
		t.Helper()
		v := s.AcquireView()
		if v == nil {
			t.Fatalf("AcquireView returned nil")
		}
		t.Cleanup(v.Release)
		return v
	}

	t.Run("nil and closed", func(t *testing.T) {
		s := newStoreAt1(t)
		v := acquire(t, s)
		var nilBC *BatchCommitter
		if nilBC.AnchoredOn(v) {
			t.Fatalf("nil BatchCommitter AnchoredOn = true")
		}
		bc, err := s.NewBatchCommitter()
		if err != nil {
			t.Fatalf("NewBatchCommitter: %v", err)
		}
		if bc.AnchoredOn(nil) {
			t.Fatalf("AnchoredOn(nil view) = true")
		}
		if !bc.AnchoredOn(v) {
			t.Fatalf("fresh committer AnchoredOn(current view) = false")
		}
		bc.Abort()
		if bc.AnchoredOn(v) {
			t.Fatalf("aborted committer AnchoredOn = true")
		}
	})

	t.Run("same store, nothing published since", func(t *testing.T) {
		s := newStoreAt1(t)
		bc, err := s.NewBatchCommitter()
		if err != nil {
			t.Fatalf("NewBatchCommitter: %v", err)
		}
		if err := bc.Stage(2, testHash(2), NewPatch()); err != nil {
			t.Fatalf("Stage(2): %v", err)
		}
		if !bc.AnchoredOn(acquire(t, s)) {
			t.Fatalf("AnchoredOn(current view) = false with no intervening publish")
		}
		if err := bc.Commit(); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	})

	t.Run("other store at identical frontier", func(t *testing.T) {
		mine := newStoreAt1(t)
		other := newStoreAt1(t)
		bc, err := other.NewBatchCommitter()
		if err != nil {
			t.Fatalf("NewBatchCommitter: %v", err)
		}
		defer bc.Abort()
		if got := bc.Base(); got != mine.Frontier() || got != anchor {
			t.Fatalf("setup: Base = %+v, want mine frontier %+v", got, mine.Frontier())
		}
		if bc.AnchoredOn(acquire(t, mine)) {
			t.Fatalf("committer from another store AnchoredOn = true at identical (hash, height)")
		}
		if !bc.AnchoredOn(acquire(t, other)) {
			t.Fatalf("committer AnchoredOn(its own store view) = false")
		}
	})

	t.Run("pop and re-add identical momentum", func(t *testing.T) {
		s := newStoreAt1(t)
		bc, err := s.NewBatchCommitter()
		if err != nil {
			t.Fatalf("NewBatchCommitter: %v", err)
		}
		defer bc.Abort()
		if err := bc.Stage(2, testHash(2), NewPatch()); err != nil {
			t.Fatalf("Stage(2): %v", err)
		}
		if err := s.Pop(); err != nil {
			t.Fatalf("Pop: %v", err)
		}
		p := NewPatch()
		p.Put([]byte("k"), []byte("v1"))
		if err := s.Add(1, testHash(1), p); err != nil {
			t.Fatalf("re-Add(1): %v", err)
		}
		if got := bc.Base(); got != s.Frontier() {
			t.Fatalf("setup: Base = %+v, frontier = %+v, want equal", got, s.Frontier())
		}
		if bc.AnchoredOn(acquire(t, s)) {
			t.Fatalf("AnchoredOn = true after Pop + re-Add of the identical momentum")
		}
		// AnchoredOn agrees with Commit's own anchor check.
		if err := bc.Commit(); !errors.Is(err, ErrHeightMismatch) {
			t.Fatalf("Commit after Pop + re-Add err = %v, want ErrHeightMismatch", err)
		}
		if f := s.Frontier(); f != anchor {
			t.Fatalf("frontier after rejected Commit = %+v, want %+v", f, anchor)
		}
	})
}

func TestBatchCommitterPopAddABAAndDirtyHotCacheGuard(t *testing.T) {
	t.Parallel()

	eng := NewMemEngine()
	defer eng.Close()
	hot := NewHotStateCache(256 << 10)
	opts := DefaultVersionedOptions()
	opts.HotCache = hot
	store, err := NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	// Branch A at height 1.
	pA := NewPatch()
	pA.Put([]byte("k"), []byte("branchA"))
	if err := store.Add(1, testHash(101), pA); err != nil {
		t.Fatalf("Add(1, A): %v", err)
	}

	// Open BatchCommitter anchored on Branch A (height 1, hash 101).
	bc, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	defer bc.Abort()

	// Concurrent reorg: Pop (1->0) then Add Branch B at the SAME height 1.
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop: %v", err)
	}
	pB := NewPatch()
	pB.Put([]byte("k"), []byte("branchB"))
	if err := store.Add(1, testHash(202), pB); err != nil {
		t.Fatalf("Add(1, B): %v", err)
	}

	// bc.Get MUST NOT read branchB from HotStateCache; it must read branchA from baseView!
	val, ok, err := bc.Get([]byte("k"))
	if err != nil || !ok || string(val) != "branchA" {
		t.Fatalf("bc.Get(k) after Pop+Add ABA = (%q, %v, %v), want branchA", val, ok, err)
	}

	// Staging and committing bc MUST fail with ErrHeightMismatch without corrupting Branch B!
	p2 := NewPatch()
	p2.Put([]byte("k"), []byte("branchA-2"))
	if err := bc.Stage(2, testHash(102), p2); err != nil {
		t.Fatalf("Stage(2): %v", err)
	}
	if err := bc.Commit(); !errors.Is(err, ErrHeightMismatch) {
		t.Fatalf("bc.Commit() after Pop+Add ABA = %v, want ErrHeightMismatch", err)
	}
	if f := store.Frontier(); f.Height != 1 || f.Hash != testHash(202) {
		t.Fatalf("Branch B frontier corrupted: %+v", f)
	}
	vCur := store.AcquireView()
	gotK, okK, errK := vCur.GetBytes([]byte("k"))
	vCur.Release()
	if errK != nil || !okK || string(gotK) != "branchB" {
		t.Fatalf("Branch B value corrupted: (%q, %v, %v)", gotK, okK, errK)
	}

	// Pure epoch ABA: even Pop + Add with IDENTICAL height and IDENTICAL hash must reject stale bc!
	bc2, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter(2): %v", err)
	}
	defer bc2.Abort()
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop(2): %v", err)
	}
	if err := store.Add(1, testHash(202), pB); err != nil {
		t.Fatalf("Add(1, B again): %v", err)
	}
	if err := bc2.Stage(2, testHash(203), p2); err != nil {
		t.Fatalf("bc2.Stage(2): %v", err)
	}
	if err := bc2.Commit(); !errors.Is(err, ErrHeightMismatch) {
		t.Fatalf("bc2.Commit() after identical-hash Pop+Add ABA = %v, want ErrHeightMismatch", err)
	}
}

func TestVersionedStoreLegacyTombstoneWithHotCache(t *testing.T) {
	t.Parallel()

	engSerial := NewMemEngine()
	defer engSerial.Close()
	engBatch := NewMemEngine()
	defer engBatch.Close()

	hotSerial := NewHotStateCache(256 << 10)
	hotBatch := NewHotStateCache(256 << 10)

	// Legacy tombstone mode: FullDelete=false, PreserveEmptyValues=false, HotCache != nil.
	optsSerial := VersionedOptions{FullDelete: false, PreserveEmptyValues: false, StoreForwardPatches: true, HotCache: hotSerial}
	optsBatch := VersionedOptions{FullDelete: false, PreserveEmptyValues: false, StoreForwardPatches: true, HotCache: hotBatch}

	sSerial, err := NewVersionedStore(engSerial, optsSerial)
	if err != nil {
		t.Fatalf("sSerial: %v", err)
	}
	defer sSerial.Close()
	sBatch, err := NewVersionedStore(engBatch, optsBatch)
	if err != nil {
		t.Fatalf("sBatch: %v", err)
	}
	defer sBatch.Close()

	// Height 1: live a="v1", b="v2".
	p1 := NewPatch()
	p1.Put([]byte("a"), []byte("v1"))
	p1.Put([]byte("b"), []byte("v2"))

	// Height 2: Put("a", []byte{}) (legacy empty tombstone!), Put("ghost", []byte{}) (nonexistent empty tombstone), Put("c", "v3").
	p2 := NewPatch()
	p2.Put([]byte("a"), []byte{})
	p2.Put([]byte("ghost"), []byte{})
	p2.Put([]byte("c"), []byte("v3"))

	// Height 3: overwrite tombstoned "a" back to "v1-reborn", Delete("b").
	p3 := NewPatch()
	p3.Put([]byte("a"), []byte("v1-reborn"))
	p3.Delete([]byte("b"))

	for i, p := range []*Patch{p1, p2, p3} {
		if err := sSerial.Add(uint64(i+1), testHash(uint64(i+1)), p); err != nil {
			t.Fatalf("sSerial.Add(%d): %v", i+1, err)
		}
	}

	bc, err := sBatch.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	for i, p := range []*Patch{p1, p2, p3} {
		if err := bc.Stage(uint64(i+1), testHash(uint64(i+1)), p); err != nil {
			t.Fatalf("Stage(%d): %v", i+1, err)
		}
	}
	if err := bc.Commit(); err != nil {
		t.Fatalf("bc.Commit: %v", err)
	}

	// Verify rollback[2] restores a="v1" and does NOT contain nonexistent "ghost".
	for name, st := range map[string]*VersionedStore{"serial": sSerial, "batch": sBatch} {
		rb2, err := st.GetRollbackPatch(2)
		if err != nil {
			t.Fatalf("%s GetRollbackPatch(2): %v", name, err)
		}
		ea, oka := rb2.Get([]byte("a"))
		if !oka || ea.Deleted || string(ea.Value) != "v1" {
			t.Fatalf("%s rollback[2][a] = (%+v, %v), want Put(v1)", name, ea, oka)
		}
		if rb2.Has([]byte("ghost")) {
			t.Fatalf("%s rollback[2] wrongly recorded nonexistent empty-value key ghost", name)
		}
		// Rollback[3] must delete "a" (since "a" was tombstoned at height 2!) and restore "b"="v2".
		rb3, err := st.GetRollbackPatch(3)
		if err != nil {
			t.Fatalf("%s GetRollbackPatch(3): %v", name, err)
		}
		ea3, oka3 := rb3.Get([]byte("a"))
		if !oka3 || !ea3.Deleted {
			t.Fatalf("%s rollback[3][a] = (%+v, %v), want Delete (was tombstoned at h=2)", name, ea3, oka3)
		}
	}

	// Pop 3 -> 2 on both: "a" must be absent from BOTH FrontierView and HotStateCache!
	if err := sSerial.Pop(); err != nil {
		t.Fatalf("sSerial.Pop(3->2): %v", err)
	}
	if err := sBatch.Pop(); err != nil {
		t.Fatalf("sBatch.Pop(3->2): %v", err)
	}
	for name, hc := range map[string]*HotStateCache{"serial": hotSerial, "batch": hotBatch} {
		if v, ok := hc.Get([]byte("a")); ok {
			t.Fatalf("%s HotCache[a] = %q after Pop to tombstoned h=2, want miss", name, v)
		}
		if v, ok := hc.Get([]byte("ghost")); ok {
			t.Fatalf("%s HotCache[ghost] = %q at h=2, want miss", name, v)
		}
		if v, ok := hc.Get([]byte("b")); !ok || string(v) != "v2" {
			t.Fatalf("%s HotCache[b] = (%q, %v) at h=2, want v2", name, v, ok)
		}
	}

	// Pop 2 -> 1 on both: "a" must be restored to "v1" in BOTH FrontierView and HotStateCache!
	if err := sSerial.Pop(); err != nil {
		t.Fatalf("sSerial.Pop(2->1): %v", err)
	}
	if err := sBatch.Pop(); err != nil {
		t.Fatalf("sBatch.Pop(2->1): %v", err)
	}
	for name, st := range map[string]*VersionedStore{"serial": sSerial, "batch": sBatch} {
		v := st.AcquireView()
		va, oka, err := v.GetBytes([]byte("a"))
		v.Release()
		if err != nil || !oka || string(va) != "v1" {
			t.Fatalf("%s FrontierView[a] at h=1 = (%q, %v, %v), want v1", name, va, oka, err)
		}
		if hv, hok := st.HotCache().Get([]byte("a")); !hok || string(hv) != "v1" {
			t.Fatalf("%s HotCache[a] at h=1 = (%q, %v), want v1", name, hv, hok)
		}
	}
}

// -----------------------------------------------------------------------------
// 7. 16-goroutine concurrent AcquireView() racing against active Add/Pop (-race)
// -----------------------------------------------------------------------------

func TestVersionedStoreConcurrentReadersRacingAddPop(t *testing.T) {
	t.Parallel()

	eng := NewMemEngine()
	defer eng.Close()
	hot := NewHotStateCache(256 << 10)
	opts := DefaultVersionedOptions()
	opts.HotCache = hot
	store, err := NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	// Seed height 1 with paired keys kA and kB holding the exact same height tag.
	seedHeight := func(h uint64) *Patch {
		var buf [8]byte
		binary.BigEndian.PutUint64(buf[:], h)
		p := NewPatch()
		p.Put([]byte("pairA"), buf[:])
		p.Put([]byte("pairB"), buf[:])
		return p
	}
	if err := store.Add(1, testHash(1), seedHeight(1)); err != nil {
		t.Fatalf("Add(1): %v", err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	errCh := make(chan error, 16)

	for r := 0; r < 16; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					view := store.AcquireView()
					if view == nil {
						return
					}
					va, oka, erra := view.GetBytes([]byte("pairA"))
					vb, okb, errb := view.GetBytes([]byte("pairB"))
					h := view.Height
					view.Release()

					if erra != nil || errb != nil {
						errCh <- fmt.Errorf("read err: %v / %v", erra, errb)
						return
					}
					if h == 0 {
						if oka || okb {
							errCh <- fmt.Errorf("height 0 had pair keys")
							return
						}
						continue
					}
					if !oka || !okb || !bytes.Equal(va, vb) {
						errCh <- fmt.Errorf("torn MVCC read at h=%d: A=(%x,%v) B=(%x,%v)", h, va, oka, vb, okb)
						return
					}
					gotH := binary.BigEndian.Uint64(va)
					if gotH != h {
						errCh <- fmt.Errorf("snapshot height %d had pair value %d", h, gotH)
						return
					}
				}
			}
		}()
	}

	// Single writer oscillating Add and Pop + BatchCommitter while 16 readers hammer AcquireView().
	curH := uint64(1)
	for cycle := 0; cycle < 40; cycle++ {
		for j := 0; j < 4; j++ {
			curH++
			if err := store.Add(curH, testHash(curH), seedHeight(curH)); err != nil {
				t.Fatalf("Add(%d): %v", curH, err)
			}
		}
		for j := 0; j < 2; j++ {
			if err := store.Pop(); err != nil {
				t.Fatalf("Pop(%d): %v", curH, err)
			}
			curH--
		}
		bc, err := store.NewBatchCommitter()
		if err != nil {
			t.Fatalf("NewBatchCommitter: %v", err)
		}
		for j := 0; j < 2; j++ {
			curH++
			if err := bc.Stage(curH, testHash(curH), seedHeight(curH)); err != nil {
				t.Fatalf("Stage(%d): %v", curH, err)
			}
		}
		if err := bc.Commit(); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	}

	close(stop)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

type batchCountingEngine struct {
	KVEngine
	commits atomic.Int64
}

type countingBatch struct {
	KVBatch
	parent *batchCountingEngine
}

func (e *batchCountingEngine) NewBatch() KVBatch {
	return &countingBatch{KVBatch: e.KVEngine.NewBatch(), parent: e}
}

func (b *countingBatch) Commit(sync bool) error {
	b.parent.commits.Add(1)
	return b.KVBatch.Commit(sync)
}

func TestVersionedStorePopToCoalescedAtomicAndByteEquivalence(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(20261202))
	keys := [][]byte{
		[]byte("k0"), []byte("k1"), []byte("k2"), []byte("k3"),
		[]byte("k4"), []byte("k5"), []byte("k6"), []byte("k7"),
	}

	const (
		totalHeights = 25
		targetHeight = 5 // 20-height PopTo (25 -> 5)
	)

	patches := make([]*Patch, totalHeights)
	for i := 0; i < totalHeights; i++ {
		h := uint64(i + 1)
		p := NewPatch()
		var hBuf [8]byte
		binary.BigEndian.PutUint64(hBuf[:], h)
		p.Put([]byte("heightTag"), hBuf[:])
		ops := 2 + rng.Intn(6)
		for j := 0; j < ops; j++ {
			k := keys[rng.Intn(len(keys))]
			switch rng.Intn(3) {
			case 0:
				p.Delete(k)
			case 1:
				p.Put(k, []byte{})
			default:
				p.Put(k, []byte(fmt.Sprintf("h%02d-op%d", h, j)))
			}
		}
		patches[i] = p
	}

	for _, mode := range []struct {
		name          string
		fullDelete    bool
		preserveEmpty bool
	}{
		{"native", true, false},
		{"preserveEmpty", true, true},
		{"legacyTombstone", false, false},
	} {
		rawPopTo := NewMemEngine()
		cntPopTo := &batchCountingEngine{KVEngine: rawPopTo}
		rawSeq := NewMemEngine()
		hotPopTo := NewHotStateCache(256 << 10)
		hotSeq := NewHotStateCache(256 << 10)

		optsPopTo := VersionedOptions{
			FullDelete:          mode.fullDelete,
			PreserveEmptyValues: mode.preserveEmpty,
			StoreForwardPatches: true,
			HotCache:            hotPopTo,
		}
		optsSeq := VersionedOptions{
			FullDelete:          mode.fullDelete,
			PreserveEmptyValues: mode.preserveEmpty,
			StoreForwardPatches: true,
			HotCache:            hotSeq,
		}

		sPopTo, err := NewVersionedStore(cntPopTo, optsPopTo)
		if err != nil {
			t.Fatalf("%s sPopTo: %v", mode.name, err)
		}
		sSeq, err := NewVersionedStore(rawSeq, optsSeq)
		if err != nil {
			t.Fatalf("%s sSeq: %v", mode.name, err)
		}

		for i, p := range patches {
			h := uint64(i + 1)
			if err := sPopTo.Add(h, testHash(h), p); err != nil {
				t.Fatalf("%s sPopTo.Add(%d): %v", mode.name, h, err)
			}
			if err := sSeq.Add(h, testHash(h), p); err != nil {
				t.Fatalf("%s sSeq.Add(%d): %v", mode.name, h, err)
			}
		}

		// Launch 16 concurrent AcquireView() readers during the 20-height PopTo(5).
		// Readers MUST observe ONLY pre-pop height 25 or final targetHeight 5, NEVER 6..24!
		stop := make(chan struct{})
		ready := make(chan struct{}, 16)
		errCh := make(chan error, 16)
		var wg sync.WaitGroup
		for r := 0; r < 16; r++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ready <- struct{}{}
				for {
					select {
					case <-stop:
						return
					default:
						v := sPopTo.AcquireView()
						if v == nil {
							return
						}
						h := v.Height
						tag, ok, gErr := v.GetBytes([]byte("heightTag"))
						v.Release()
						if gErr != nil {
							errCh <- gErr
							return
						}
						if h != totalHeights && h != targetHeight {
							errCh <- fmt.Errorf("%s reader observed torn intermediate height %d during PopTo(%d)", mode.name, h, targetHeight)
							return
						}
						if !ok || len(tag) != 8 || binary.BigEndian.Uint64(tag) != h {
							errCh <- fmt.Errorf("%s heightTag mismatch at h=%d: (%x, %v)", mode.name, h, tag, ok)
							return
						}
					}
				}
			}()
		}
		for r := 0; r < 16; r++ {
			<-ready
		}

		commitsBefore := cntPopTo.commits.Load()
		if err := sPopTo.PopTo(targetHeight); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("%s PopTo(%d): %v", mode.name, targetHeight, err)
		}
		commitsDelta := cntPopTo.commits.Load() - commitsBefore
		close(stop)
		wg.Wait()
		close(errCh)
		for rErr := range errCh {
			t.Fatal(rErr)
		}

		if commitsDelta != 1 {
			t.Fatalf("%s PopTo(%d) performed %d batch commits, want strictly 1", mode.name, targetHeight, commitsDelta)
		}

		// Perform 20 sequential Pop() calls on sSeq (25 -> 5) and compare byte-for-byte!
		for step := 0; step < totalHeights-targetHeight; step++ {
			if err := sSeq.Pop(); err != nil {
				t.Fatalf("%s sequential Pop(%d): %v", mode.name, step, err)
			}
		}

		if sPopTo.Frontier() != sSeq.Frontier() {
			t.Fatalf("%s frontier mismatch: PopTo=%+v vs Seq=%+v", mode.name, sPopTo.Frontier(), sSeq.Frontier())
		}

		it1, _ := rawPopTo.NewIter(nil, nil)
		it2, _ := rawSeq.NewIter(nil, nil)
		dump1 := collectIter(t, it1)
		dump2 := collectIter(t, it2)
		_ = it1.Close()
		_ = it2.Close()
		if fmt.Sprint(dump1) != fmt.Sprint(dump2) {
			t.Fatalf("%s raw KVEngine mismatch after 20-height PopTo:\nPopTo=%v\nSeq=%v", mode.name, dump1, dump2)
		}

		for _, k := range append(keys, []byte("heightTag")) {
			v1, ok1 := hotPopTo.Get(k)
			v2, ok2 := hotSeq.Get(k)
			if ok1 != ok2 || !bytes.Equal(v1, v2) {
				t.Fatalf("%s HotCache[%s] mismatch: PopTo=(%x,%v) vs Seq=(%x,%v)", mode.name, k, v1, ok1, v2, ok2)
			}
		}

		_ = sPopTo.Close()
		_ = sSeq.Close()
		_ = rawPopTo.Close()
		_ = rawSeq.Close()
	}

	// Verify corrupt rollback patch at an intermediate height fails atomically
	// BEFORE committing any batch or mutating state.
	engCorrupt := &batchCountingEngine{KVEngine: NewMemEngine()}
	defer engCorrupt.Close()
	sCorrupt, err := NewVersionedStore(engCorrupt, DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("sCorrupt: %v", err)
	}
	defer sCorrupt.Close()
	for h := uint64(1); h <= 5; h++ {
		p := NewPatch()
		p.Put([]byte("x"), []byte{byte(h)})
		if err := sCorrupt.Add(h, testHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}
	// Inject corrupt rollback payload at height 3 (existing key, invalid tag 0xff).
	badRK := makeHeightKey(PrefixRollback, 3)
	bBad := engCorrupt.KVEngine.NewBatch()
	_ = bBad.Set(badRK[:], []byte{0xff, 0x01, 'x'})
	_ = bBad.Commit(false)
	_ = bBad.Close()

	beforeBad := engCorrupt.commits.Load()
	if err := sCorrupt.PopTo(1); !errors.Is(err, ErrCorruptPatch) {
		t.Fatalf("PopTo(1) with corrupt rk(3) = %v, want ErrCorruptPatch", err)
	}
	if engCorrupt.commits.Load() != beforeBad || sCorrupt.Height() != 5 {
		t.Fatalf("corrupt PopTo mutated state: commits=%d (was %d), height=%d", engCorrupt.commits.Load(), beforeBad, sCorrupt.Height())
	}
}

func TestHotStateCacheTrueLRUPromotion(t *testing.T) {
	t.Parallel()

	// 256 shards * 1024 B/shard -> each shard holds maxBytes = 1024.
	cache := NewHotStateCache(256 * 1024)

	// Locate 3 distinct keys mapping to shard 0.
	var sameShardKeys [3][]byte
	found := 0
	for i := 0; found < 3; i++ {
		cand := []byte(fmt.Sprintf("lru-cand-%06d", i))
		if hotCacheShardIndex(cand) == 0 {
			sameShardKeys[found] = cand
			found++
		}
	}

	// Each entry uses len(key)=15 + len(val)=350 + 64 = 429 bytes:
	// 2 entries fit (858 <= 1024), 3rd entry (1287 > 1024) evicts exactly 1 victim.
	val1 := bytes.Repeat([]byte{'A'}, 350)
	val2 := bytes.Repeat([]byte{'B'}, 350)
	val3 := bytes.Repeat([]byte{'C'}, 350)

	cache.Put(sameShardKeys[0], val1)
	cache.Put(sameShardKeys[1], val2)

	// Touch sameShardKeys[0] via Get -> promotes [0] to MRU tail, making [1] the LRU head!
	if got, ok := cache.Get(sameShardKeys[0]); !ok || !bytes.Equal(got, val1) {
		t.Fatalf("Get(k0) failed before eviction")
	}

	// Inserting sameShardKeys[2] MUST evict LRU [1], keeping MRU [0]!
	cache.Put(sameShardKeys[2], val3)

	if got, ok := cache.Get(sameShardKeys[0]); !ok || !bytes.Equal(got, val1) {
		t.Fatalf("LRU failed: recently accessed k0 was evicted instead of k1")
	}
	if _, ok := cache.Get(sameShardKeys[1]); ok {
		t.Fatalf("LRU failed: least-recently-used k1 survived eviction")
	}
	if got, ok := cache.Get(sameShardKeys[2]); !ok || !bytes.Equal(got, val3) {
		t.Fatalf("newly inserted k2 missing")
	}
}

func TestFlatOverlaySetHotEpochCheckAndPoolClear(t *testing.T) {
	t.Parallel()

	eng := NewMemEngine()
	defer eng.Close()
	hot := NewHotStateCache(64 << 10)
	opts := DefaultVersionedOptions()
	opts.HotCache = hot
	store, err := NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	p1 := NewPatch()
	p1.Put([]byte("acct:bal"), []byte("100"))
	if err := store.Add(1, testHash(1), p1); err != nil {
		t.Fatalf("Add(1): %v", err)
	}

	// Reader acquires MVCC view at height 1 and attaches store.HotEpochCheck(view1).
	view1 := store.AcquireView()
	defer view1.Release()

	tracker := &trackingCloserReader{inner: view1}
	pool := NewOverlayPool()
	ov := pool.Get(tracker, hot, []byte("acct:"))
	ov.SetHotEpochCheck(store.HotEpochCheck(view1))

	// Epoch matches view1 -> hits HotStateCache (0 base snapshot reads).
	val, ok, err := ov.Get([]byte("bal"))
	if err != nil || !ok || string(val) != "100" {
		t.Fatalf("ov.Get(bal) epoch valid = (%q, %v, %v), want 100", val, ok, err)
	}
	if tracker.opened.Load() != 0 {
		t.Fatalf("expected HotStateCache hit when epochValid=true, got %d base reads", tracker.opened.Load())
	}

	// Save + Reset checkpoint rewind must preserve SetHotEpochCheck.
	ov.Save()
	ov.Put([]byte("temp"), []byte("x"))
	ov.Reset()

	// Writer commits height 2, mutating HotStateCache("acct:bal") -> "999"!
	p2 := NewPatch()
	p2.Put([]byte("acct:bal"), []byte("999"))
	if err := store.Add(2, testHash(2), p2); err != nil {
		t.Fatalf("Add(2): %v", err)
	}

	// Epoch check now returns false -> FlatOverlay.Get MUST bypass HotStateCache
	// and fall back to base (view1), returning MVCC-consistent "100" instead of "999"!
	valAfter, okAfter, errAfter := ov.Get([]byte("bal"))
	if errAfter != nil || !okAfter || string(valAfter) != "100" {
		t.Fatalf("ov.Get(bal) after HotCache mutation = (%q, %v, %v), want 100 from base", valAfter, okAfter, errAfter)
	}
	if tracker.opened.Load() != 1 || tracker.closed.Load() != 1 {
		t.Fatalf("expected fallback to base with clean closer release, opened=%d closed=%d", tracker.opened.Load(), tracker.closed.Load())
	}

	// Returning overlay to OverlayPool clears epochValid so reuse starts clean.
	pool.Put(ov)
	ovReused := pool.Get(tracker, hot, []byte("acct:"))
	valReused, okReused, errReused := ovReused.Get([]byte("bal"))
	if errReused != nil || !okReused || string(valReused) != "999" {
		t.Fatalf("reused overlay after pool.Put did not clear epochValid: got (%q, %v, %v), want 999", valReused, okReused, errReused)
	}
	pool.Put(ovReused)
}

func TestFlatOverlayNewIterEmptyUpperBound(t *testing.T) {
	t.Parallel()

	for _, keyPrefix := range [][]byte{nil, []byte{}, []byte("p:")} {
		name := "empty_prefix"
		if keyPrefix == nil {
			name = "nil_prefix"
		} else if len(keyPrefix) > 0 {
			name = "nonempty_prefix"
		}
		t.Run(name, func(t *testing.T) {
			eng := NewMemEngine()
			defer eng.Close()

			wb := eng.NewBatch()
			_ = wb.Set(AppendPrefixedKey(nil, keyPrefix, []byte{}), []byte("empty-base"))
			_ = wb.Set(AppendPrefixedKey(nil, keyPrefix, []byte("a")), []byte("a-base"))
			_ = wb.Set(AppendPrefixedKey(nil, keyPrefix, []byte("b")), []byte("b-base"))
			_ = wb.Set(AppendPrefixedKey(nil, keyPrefix, []byte("c")), []byte("c-base"))
			if err := wb.Commit(false); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			_ = wb.Close()

			ov := NewFlatOverlay(eng, nil, keyPrefix)
			ov.Put([]byte("a"), []byte("a-overlay"))
			ov.Delete([]byte("b"))
			ov.Put([]byte("d"), []byte("d-overlay"))

			emptyCases := []struct {
				name  string
				lower []byte
				upper []byte
			}{
				{name: "nil_lower_empty_upper", lower: nil, upper: []byte{}},
				{name: "empty_lower_empty_upper", lower: []byte{}, upper: []byte{}},
				{name: "nonempty_lower_empty_upper", lower: []byte("a"), upper: []byte{}},
				{name: "equal_bounds", lower: []byte("a"), upper: []byte("a")},
				{name: "inverted_bounds", lower: []byte("c"), upper: []byte("a")},
			}
			for _, tc := range emptyCases {
				t.Run(tc.name, func(t *testing.T) {
					it, err := ov.NewIter(tc.lower, tc.upper)
					if err != nil {
						t.Fatalf("NewIter(%v, %v): %v", tc.lower, tc.upper, err)
					}
					defer it.Close()
					if it.First() {
						t.Fatalf("First() = true (key=%q, val=%q), want false", it.Key(), it.Value())
					}
					if it.Last() {
						t.Fatalf("Last() = true (key=%q, val=%q), want false", it.Key(), it.Value())
					}
					if it.Next() {
						t.Fatalf("Next() = true, want false")
					}
					if it.Prev() {
						t.Fatalf("Prev() = true, want false")
					}
					if it.SeekGE(nil) {
						t.Fatalf("SeekGE(nil) = true, want false")
					}
					if it.SeekGE([]byte("a")) {
						t.Fatalf("SeekGE(a) = true, want false")
					}
					if it.SeekLT([]byte("z")) {
						t.Fatalf("SeekLT(z) = true, want false")
					}
					if it.Valid() {
						t.Fatalf("Valid() = true, want false")
					}
					if err := it.Error(); err != nil {
						t.Fatalf("Error() = %v, want nil", err)
					}
				})
			}

			// Verify nil upper remains unbounded and reflects staged overwrites/deletes.
			for _, lower := range [][]byte{nil, {}} {
				it, err := ov.NewIter(lower, nil)
				if err != nil {
					t.Fatalf("NewIter(%v, nil): %v", lower, err)
				}
				var got []string
				for ok := it.First(); ok; ok = it.Next() {
					got = append(got, fmt.Sprintf("%s=%s", it.Key(), it.Value()))
				}
				if err := it.Error(); err != nil {
					t.Fatalf("it.Error: %v", err)
				}
				_ = it.Close()
				want := "[=empty-base a=a-overlay c=c-base d=d-overlay]"
				if fmt.Sprint(got) != want {
					t.Fatalf("unbounded iter (lower=%v) = %v, want %s", lower, got, want)
				}
			}
		})
	}
}

// -----------------------------------------------------------------------------
// Benchmarks
// -----------------------------------------------------------------------------

func BenchmarkFlatOverlayGetPut(b *testing.B) {
	hot := NewHotStateCache(1 << 20)
	var keys [32][]byte
	val := bytes.Repeat([]byte{0x11}, 32)
	for i := range keys {
		keys[i] = []byte(fmt.Sprintf("acct-%02d-bal", i))
		hot.Put(keys[i], val)
	}
	pool := NewOverlayPool()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ov := pool.Get(nil, hot, nil)
		k := keys[i&31]
		_, _, _ = ov.Get(k)
		ov.Put(k, val)
		_, _, _ = ov.Get(k)
		pool.Put(ov)
	}
}

func BenchmarkFlatOverlaySaveReset(b *testing.B) {
	ov := NewFlatOverlay(nil, nil, nil)
	k1 := []byte("seq")
	k2 := []byte("bal")
	v := bytes.Repeat([]byte{0x22}, 32)
	ov.Put(k1, v)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ov.Save()
		ov.Put(k2, v)
		ov.Delete(k1)
		ov.Reset()
	}
}

func BenchmarkPatchDumpHash(b *testing.B) {
	p := NewPatchWithCap(16)
	v := bytes.Repeat([]byte{0x55}, 32)
	for i := 0; i < 16; i++ {
		p.Put([]byte(fmt.Sprintf("k%02d", i)), v)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = p.PatchHash()
	}
}

func BenchmarkHotStateCacheGetParallel16(b *testing.B) {
	cache := NewHotStateCache(4 << 20)
	var keys [256][]byte
	val := bytes.Repeat([]byte{0x77}, 32)
	for i := range keys {
		keys[i] = []byte(fmt.Sprintf("hot-key-%03d", i))
		cache.Put(keys[i], val)
	}

	b.SetParallelism(16)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_, _ = cache.Get(keys[i&255])
			i++
		}
	})
}

func BenchmarkVersionedStoreAcquireView16(b *testing.B) {
	eng := NewMemEngine()
	defer eng.Close()
	store, err := NewVersionedStore(eng, DefaultVersionedOptions())
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()

	p := NewPatch()
	val := bytes.Repeat([]byte{0xaa}, 32)
	for i := 0; i < 64; i++ {
		p.Put([]byte(fmt.Sprintf("key-%02d", i)), val)
	}
	if err := store.Add(1, testHash(1), p); err != nil {
		b.Fatal(err)
	}

	b.SetParallelism(16)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var k [6]byte
		copy(k[:], "key-00")
		for pb.Next() {
			v := store.AcquireView()
			raw, closer, err := v.Get(k[:])
			if err != nil || len(raw) != 32 {
				b.Fatalf("unexpected Get: %d, %v", len(raw), err)
			}
			_ = closer.Close()
			v.Release()
		}
	})
}
