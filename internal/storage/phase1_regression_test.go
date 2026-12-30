package storage

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
)

func TestFlatOverlayBTreeNewIterAndUndoCorrectness(t *testing.T) {
	t.Parallel()

	ov := NewFlatOverlay(nil, nil, nil)
	const totalKeys = 20000
	var keyBuf [16]byte
	var valBuf [8]byte
	for i := 0; i < totalKeys; i++ {
		binary.BigEndian.PutUint64(keyBuf[0:8], uint64(i/4))
		binary.BigEndian.PutUint64(keyBuf[8:16], uint64(i%4))
		binary.BigEndian.PutUint64(valBuf[:], uint64(i))
		ov.Put(keyBuf[:], valBuf[:])
	}
	if ov.Len() != totalKeys || ov.keyTree.count != totalKeys {
		t.Fatalf("overlay/btree count mismatch: map=%d btree=%d want=%d", ov.Len(), ov.keyTree.count, totalKeys)
	}

	// Verify 3-key prefix range after deleting 1 of the 4 keys under bucket 1234.
	var delKey [16]byte
	binary.BigEndian.PutUint64(delKey[0:8], 1234)
	binary.BigEndian.PutUint64(delKey[8:16], 2)
	ov.Delete(delKey[:])

	var pref [8]byte
	binary.BigEndian.PutUint64(pref[:], 1234)
	it, err := ov.NewIter(pref[:], PrefixUpperBound(pref[:]))
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}
	var got []uint64
	for ok := it.First(); ok; ok = it.Next() {
		got = append(got, binary.BigEndian.Uint64(it.Key()[8:16]))
	}
	if err := it.Error(); err != nil {
		t.Fatalf("it.Error: %v", err)
	}
	_ = it.Close()
	if fmt.Sprint(got) != "[0 1 3]" {
		t.Fatalf("prefix iter keys = %v, want [0 1 3]", got)
	}

	// Save + insert 500 keys + delete existing + Reset must restore exact B-tree state.
	ov.Save()
	for i := 0; i < 500; i++ {
		binary.BigEndian.PutUint64(keyBuf[0:8], 999999)
		binary.BigEndian.PutUint64(keyBuf[8:16], uint64(i))
		ov.Put(keyBuf[:], valBuf[:])
	}
	ov.Delete(delKey[:])
	ov.Reset()
	if ov.Len() != totalKeys || ov.keyTree.count != totalKeys {
		t.Fatalf("after Reset map=%d btree=%d want=%d", ov.Len(), ov.keyTree.count, totalKeys)
	}
	binary.BigEndian.PutUint64(pref[:], 999999)
	it2, err := ov.NewIter(pref[:], PrefixUpperBound(pref[:]))
	if err != nil {
		t.Fatalf("NewIter post-reset: %v", err)
	}
	if it2.First() {
		t.Fatalf("rewound B-tree key leaked into NewIter")
	}
	_ = it2.Close()
}

func TestHotStateCacheWriteOnceFilterAndZeroAllocReads(t *testing.T) {
	t.Parallel()

	// Verify exact Zenon write-once key classification vs hot mutable keys.
	writeOnceKeys := [][]byte{
		append([]byte{0x01}, bytes.Repeat([]byte{0xaa}, 32)...),                                               // 33B momentum heightByHash
		append([]byte{0x02}, make([]byte, 8)...),                                                              // 9B momentum entryByHeight
		append(append([]byte{0x03, 0x00}, make([]byte, 19)...), append([]byte{0x01}, make([]byte, 32)...)...), // 54B acct heightByHash
		append(append([]byte{0x03, 0x01}, make([]byte, 19)...), append([]byte{0x02}, make([]byte, 8)...)...),  // 30B acct entryByHeight
		append(append([]byte{0x03, 0x00}, make([]byte, 19)...), append([]byte{0x06}, make([]byte, 32)...)...), // 54B receivedBlock
		append(append([]byte{0x04, 0x00}, make([]byte, 19)...), append([]byte{0x04}, make([]byte, 32)...)...), // 54B mailbox unreceived
		append(append([]byte{0x04, 0x01}, make([]byte, 19)...), append([]byte{0x06}, make([]byte, 32)...)...), // 54B mailbox blockWhichReceives
		append([]byte{0x05}, make([]byte, 32)...),                                                             // 33B blockConfirmationHeight
		append([]byte{0x09}, make([]byte, 32)...),                                                             // 33B accountHeaderByHash
	}
	for i, k := range writeOnceKeys {
		if !IsNomWriteOnceKey(k) || IsNomHotKey(k) {
			t.Fatalf("case %d (len=%d prefix=%x): expected write-once=true hot=false", i, len(k), k[0])
		}
	}

	hotKeys := [][]byte{
		{0x00}, // 1B momentum frontier
		append(append([]byte{0x03, 0x00}, make([]byte, 19)...), 0x00),                                         // 22B account frontier
		append(append([]byte{0x03, 0x00}, make([]byte, 19)...), append([]byte{0x03}, make([]byte, 10)...)...), // 32B token balance
		append(append([]byte{0x03, 0x01}, make([]byte, 19)...), 0x04, 0x01, 0x02),                             // contract storage
		append(append([]byte{0x03, 0x00}, make([]byte, 19)...), 0x05),                                         // 22B chainPlasma
		append(append([]byte{0x04, 0x00}, make([]byte, 19)...), append([]byte{0x05}, make([]byte, 32)...)...), // 54B pending mailbox
		append([]byte{0x08}, make([]byte, 20)...),                                                             // 21B cached ZNN balance
		make([]byte, 8), // 8B Bend storageModelKey
	}
	for i, k := range hotKeys {
		if IsNomWriteOnceKey(k) || !IsNomHotKey(k) {
			t.Fatalf("hot case %d (len=%d): expected write-once=false hot=true", i, len(k))
		}
	}

	hc := NewHotStateCache(256 << 10)
	for _, k := range writeOnceKeys {
		hc.Put(k, []byte("historical-blob"))
	}
	if st := hc.Stats(); st.Entries != 0 {
		t.Fatalf("write-once keys polluted HotStateCache: entries=%d", st.Entries)
	}
	for _, k := range hotKeys {
		hc.Put(k, []byte("hot-val"))
	}
	if st := hc.Stats(); st.Entries != int64(len(hotKeys)) {
		t.Fatalf("hot keys missing from HotStateCache: entries=%d want=%d", st.Entries, len(hotKeys))
	}
}

func TestVersionedStoreKnownNewKeyFastPathAndStageOwned(t *testing.T) {
	t.Parallel()

	rawEng := NewMemEngine()
	defer rawEng.Close()
	var getProbes atomic.Int64
	probeEng := &probeCountingEngine{KVEngine: rawEng, gets: &getProbes}

	hot := NewHotStateCache(256 << 10)
	opts := DefaultVersionedOptions()
	opts.HotCache = hot
	opts.KnownNewKey = IsNomKnownNewKey // nom store wiring (internal/node)
	store, err := NewVersionedStore(probeEng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	// Build a patch with 10 write-once nom keys (KnownNewKey=true) and 1 hot key.
	p1 := NewPatch()
	var woKeys [][]byte
	for i := 0; i < 10; i++ {
		k := make([]byte, 33)
		k[0] = 0x01
		k[32] = byte(i + 1)
		woKeys = append(woKeys, k)
		p1.Put(k, []byte{byte(i)})
	}
	hotKey := append([]byte{0x08}, make([]byte, 20)...)
	p1.Put(hotKey, bytes.Repeat([]byte{0x11}, 32))

	getProbes.Store(0)
	if err := store.Add(1, testHash(1), p1); err != nil {
		t.Fatalf("Add(1): %v", err)
	}
	// Only the 1 hotKey (cold on first write) should probe the backing snapshot;
	// all 10 KnownNew write-once keys must skip probing!
	if got := getProbes.Load(); got != 1 {
		t.Fatalf("Add(1) performed %d DB Get probes, want strictly 1 (10 KnownNew skipped)", got)
	}

	// Verify StageOwned produces bit-identical rollback and skips probes on KnownNew + cached hotKey!
	p2 := NewPatch()
	k2 := make([]byte, 9)
	k2[0] = 0x02
	binary.BigEndian.PutUint64(k2[1:], 2)
	p2.Put(k2, []byte("mom-2"))
	p2.Put(hotKey, bytes.Repeat([]byte{0x22}, 32)) // hits HotStateCache -> 0 DB probes!

	getProbes.Store(0)
	bc, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	if err := bc.StageOwned(2, testHash(2), p2); err != nil {
		bc.Abort()
		t.Fatalf("StageOwned(2): %v", err)
	}
	if err := bc.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if got := getProbes.Load(); got != 0 {
		t.Fatalf("StageOwned(2) performed %d DB Get probes, want 0 (KnownNew + HotCache hit)", got)
	}

	// Pop 2 -> 1 -> 0 must still cleanly delete all KnownNew keys and restore hotKey!
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop(2->1): %v", err)
	}
	v := store.AcquireView()
	if _, ok, err := v.GetBytes(k2); err != nil || ok {
		v.Release()
		t.Fatalf("k2 survived Pop(2->1)")
	}
	if got, ok, err := v.GetBytes(hotKey); err != nil || !ok || !bytes.Equal(got, bytes.Repeat([]byte{0x11}, 32)) {
		v.Release()
		t.Fatalf("hotKey after Pop(2->1) = (%x, %v, %v)", got, ok, err)
	}
	v.Release()

	if err := store.Pop(); err != nil {
		t.Fatalf("Pop(1->0): %v", err)
	}
	v0 := store.AcquireView()
	for _, k := range woKeys {
		if _, ok, err := v0.GetBytes(k); err != nil || ok {
			v0.Release()
			t.Fatalf("write-once key %x survived Pop(1->0)", k)
		}
	}
	v0.Release()
}

type probeCountingEngine struct {
	KVEngine
	gets *atomic.Int64
}

type probeCountingSnap struct {
	KVSnapshot
	gets *atomic.Int64
}

func (e *probeCountingEngine) NewSnapshot() KVSnapshot {
	return &probeCountingSnap{KVSnapshot: e.KVEngine.NewSnapshot(), gets: e.gets}
}

func (s *probeCountingSnap) Get(key []byte) ([]byte, io.Closer, error) {
	s.gets.Add(1)
	return s.KVSnapshot.Get(key)
}

func (s *probeCountingSnap) GetPrefixed(prefix byte, key []byte) ([]byte, io.Closer, error) {
	s.gets.Add(1)
	if pr, ok := s.KVSnapshot.(PrefixedKVReader); ok {
		return pr.GetPrefixed(prefix, key)
	}
	return s.KVSnapshot.Get(append([]byte{prefix}, key...))
}

func TestPatchMemoizedRawEntriesConcurrentAndForEach(t *testing.T) {
	t.Parallel()

	p := NewPatch()
	for i := 50; i >= 0; i-- {
		k := []byte(fmt.Sprintf("k-%03d", i))
		if i%7 == 0 {
			p.Delete(k)
		} else {
			p.Put(k, []byte(fmt.Sprintf("v-%03d", i)))
		}
	}

	wantHash := p.PatchHash()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for iter := 0; iter < 50; iter++ {
				if h := p.PatchHash(); h != wantHash {
					t.Errorf("concurrent PatchHash mismatch: %s != %s", h, wantHash)
					return
				}
				var count int
				_ = p.ForEach(func(k, v []byte, del bool) error {
					count++
					return nil
				})
				if count != 51 {
					t.Errorf("ForEach count = %d, want 51", count)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestZeroAllocHotReadPaths(t *testing.T) {
	// Not t.Parallel(): testing.AllocsPerRun requires no concurrent test allocations.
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

	key := append([]byte{0x08}, bytes.Repeat([]byte{0x42}, 20)...)
	val := bytes.Repeat([]byte{0x99}, 32)
	p := NewPatch()
	p.Put(key, val)
	if err := store.Add(1, testHash(1), p); err != nil {
		t.Fatalf("Add: %v", err)
	}

	// Warm pools/stripes once.
	v := store.AcquireView()
	defer v.Release()
	dst := make([]byte, 0, 64)
	_, _ = hot.GetInto(key, dst)
	_, _, _ = v.GetInto(key, dst)
	ov := AcquireOverlay(v, hot, nil)
	defer ReleaseOverlay(ov)
	_, _, _ = ov.GetInto(key, dst)
	_ = p.PatchHash()

	checkZero := func(name string, fn func()) {
		t.Helper()
		allocs := testing.AllocsPerRun(100, fn)
		if allocs != 0 {
			t.Fatalf("%s allocated %.2f allocs/run, want 0", name, allocs)
		}
	}

	checkZero("VersionedStore.AcquireView+Release", func() {
		vw := store.AcquireView()
		vw.Release()
	})
	checkZero("FrontierView.Get", func() {
		raw, closer, err := v.Get(key)
		if err != nil || len(raw) != 32 {
			t.Fatalf("v.Get failed: %d %v", len(raw), err)
		}
		_ = closer.Close()
	})
	checkZero("FrontierView.GetInto", func() {
		out, ok, err := v.GetInto(key, dst)
		if err != nil || !ok || len(out) != 32 {
			t.Fatalf("v.GetInto failed")
		}
	})
	checkZero("FrontierView.ViewValue", func() {
		var sum byte
		ok, err := v.ViewValue(key, func(b []byte) error {
			sum = b[0]
			return nil
		})
		if err != nil || !ok || sum != 0x99 {
			t.Fatalf("v.ViewValue failed")
		}
	})
	checkZero("HotStateCache.GetInto", func() {
		out, ok := hot.GetInto(key, dst)
		if !ok || len(out) != 32 {
			t.Fatalf("hot.GetInto failed")
		}
	})
	checkZero("HotStateCache.ViewValue", func() {
		var sum byte
		ok, err := hot.ViewValue(key, func(b []byte) error {
			sum = b[0]
			return nil
		})
		if err != nil || !ok || sum != 0x99 {
			t.Fatalf("hot.ViewValue failed")
		}
	})
	// Writer-side invalidation misses stay allocation-free: a Put the filter
	// rejects and a Delete of an uncached key only probe the shard map.
	rejected := append([]byte{0x05}, bytes.Repeat([]byte{0x42}, 32)...) // IsNomHotKey rejects
	checkZero("HotStateCache.Put(filter-rejected miss)", func() {
		hot.Put(rejected, val)
	})
	missing := append([]byte{0x08}, bytes.Repeat([]byte{0x43}, 20)...)
	checkZero("HotStateCache.Delete(miss)", func() {
		hot.Delete(missing)
	})
	checkZero("FlatOverlay.GetInto(hot hit)", func() {
		out, ok, err := ov.GetInto(key, dst)
		if err != nil || !ok || len(out) != 32 {
			t.Fatalf("ov.GetInto failed")
		}
	})
	checkZero("FlatOverlay.ViewValue(hot hit)", func() {
		var sum byte
		ok, err := ov.ViewValue(key, func(b []byte) error {
			sum = b[0]
			return nil
		})
		if err != nil || !ok || sum != 0x99 {
			t.Fatalf("ov.ViewValue failed")
		}
	})
	checkZero("Patch.PatchHash(preordered)", func() {
		_ = p.PatchHash()
	})
	checkZero("Patch.ForEach(preordered)", func() {
		_ = p.ForEach(func(k, v []byte, del bool) error { return nil })
	})
}

// TestP110_PendingBacklogSoftHardDrainAndSliceCompaction directly exercises the
// P1-10 pending soft/hard drain limits (>256 / >512) and backing-slice compaction
// (cap > 1024 -> nil) in VersionedStore.publishViewLocked and stepDrainPendingLocked.
func TestP110_PendingBacklogSoftHardDrainAndSliceCompaction(t *testing.T) {
	eng := NewMemEngine()
	defer eng.Close()

	store, err := NewVersionedStore(eng, DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	// Pin both phases transiently by holding phase `p` open across >1024 commits
	// so pending[other] grows past pendingDrainSoftLimit (256), pendingDrainHardLimit (512),
	// and pendingDrainHardLimit*2 (1024). Bounded pendingMaxYieldAttempt ensures
	// Add() never hangs while the slot stays pinned.
	pinnedPhase := store.curPhase.Load() & 1
	store.slots[0].active[pinnedPhase].Add(1)

	const totalCommits = pendingDrainHardLimit*2 + 64
	var key [9]byte
	key[0] = 0x02
	for h := uint64(1); h <= totalCommits; h++ {
		p := NewPatch()
		binary.BigEndian.PutUint64(key[1:9], h)
		p.Put(key[:], key[:])
		if err := store.Add(h, testHash(h), p); err != nil {
			store.slots[0].active[pinnedPhase].Add(-1)
			t.Fatalf("Add(%d): %v", h, err)
		}
	}

	// Verify backlog accumulated past hard limit and slice capacity exceeded 2*hardLimit.
	store.commitMu.Lock()
	totalPending := len(store.pending[0]) + len(store.pending[1])
	maxCap := max(cap(store.pending[0]), cap(store.pending[1]))
	store.commitMu.Unlock()
	if totalPending <= pendingDrainHardLimit {
		store.slots[0].active[pinnedPhase].Add(-1)
		t.Fatalf("expected pending backlog > %d while slot pinned, got %d", pendingDrainHardLimit, totalPending)
	}
	if maxCap <= pendingDrainHardLimit*2 {
		store.slots[0].active[pinnedPhase].Add(-1)
		t.Fatalf("expected pending backing cap > %d, got %d", pendingDrainHardLimit*2, maxCap)
	}

	// Release the pinned acquire slot and commit 2 more heights to trigger drain +
	// backing-slice compaction across both phases.
	store.slots[0].active[pinnedPhase].Add(-1)
	for h := uint64(totalCommits + 1); h <= totalCommits+2; h++ {
		p := NewPatch()
		binary.BigEndian.PutUint64(key[1:9], h)
		p.Put(key[:], key[:])
		if err := store.Add(h, testHash(h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}

	store.commitMu.Lock()
	rem0, cap0 := len(store.pending[0]), cap(store.pending[0])
	rem1, cap1 := len(store.pending[1]), cap(store.pending[1])
	store.commitMu.Unlock()
	if rem0 != 0 || rem1 != 0 {
		t.Fatalf("expected drained pending queues after slot release, got len=(%d, %d)", rem0, rem1)
	}
	if cap0 > pendingDrainHardLimit*2 || cap1 > pendingDrainHardLimit*2 {
		t.Fatalf("expected backing-slice compaction (cap <= %d), got cap=(%d, %d)",
			pendingDrainHardLimit*2, cap0, cap1)
	}
}

func BenchmarkFlatOverlayNewIterPrefix50k(b *testing.B) {
	ov := NewFlatOverlay(nil, nil, nil)
	var k [16]byte
	var v [32]byte
	for i := 0; i < 50000; i++ {
		binary.BigEndian.PutUint64(k[0:8], uint64(i/3))
		binary.BigEndian.PutUint64(k[8:16], uint64(i%3))
		ov.Put(k[:], v[:])
	}
	var pref [8]byte
	binary.BigEndian.PutUint64(pref[:], 8000)
	upper := PrefixUpperBound(pref[:])

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		it, err := ov.NewIter(pref[:], upper)
		if err != nil {
			b.Fatal(err)
		}
		cnt := 0
		for ok := it.First(); ok; ok = it.Next() {
			cnt++
		}
		_ = it.Close()
		if cnt != 3 {
			b.Fatalf("cnt = %d, want 3", cnt)
		}
	}
}

func BenchmarkHotStateCacheSingleHotKeyParallel16(b *testing.B) {
	hc := NewHotStateCache(4 << 20)
	key := append([]byte{0x08}, bytes.Repeat([]byte{0x77}, 20)...)
	hc.Put(key, bytes.Repeat([]byte{0x55}, 32))

	b.SetParallelism(16)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var dst [64]byte
		for pb.Next() {
			if _, ok := hc.GetInto(key, dst[:0]); !ok {
				b.Fatal("unexpected miss")
			}
		}
	})
}

func BenchmarkAcquireReleaseViewParallel16(b *testing.B) {
	eng := NewMemEngine()
	defer eng.Close()
	store, err := NewVersionedStore(eng, DefaultVersionedOptions())
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()

	b.SetParallelism(16)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			v := store.AcquireView()
			v.Release()
		}
	})
}
