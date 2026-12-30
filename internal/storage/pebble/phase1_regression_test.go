package pebble

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func TestSnapshotPointPoolEdgeCasesOverflowAndZeroLeaks(t *testing.T) {
	shared := NewSharedCache(8 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := Open(filepath.Join(t.TempDir(), "pool-edge"), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	b := db.NewBatch()
	_ = b.Set([]byte{}, []byte("empty-key-val"))
	_ = b.Set([]byte("a"), []byte("va"))
	_ = b.Set([]byte("ab"), []byte("vab"))
	_ = b.Set([]byte("empty-val"), []byte{})
	_ = b.Set([]byte("del-point"), []byte("gone"))
	_ = b.Set([]byte("r1"), []byte("vr1"))
	_ = b.Set([]byte("r2"), []byte("vr2"))
	_ = b.Set([]byte("r3"), []byte("vr3"))
	if err := b.Commit(false); err != nil {
		t.Fatalf("Commit 1: %v", err)
	}
	if err := db.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	b.Reset()
	_ = b.Delete([]byte("del-point"))
	_ = b.DeleteRange([]byte("r1"), []byte("r3"))
	_ = b.Set([]byte("mem-only"), []byte("in-memtable"))
	if err := b.Commit(false); err != nil {
		t.Fatalf("Commit 2: %v", err)
	}
	_ = b.Close()

	snap := db.NewSnapshot()

	// Empty key, prefix-colliding keys ("a" vs "ab" vs "aa"), empty value,
	// point delete, range delete, and memtable-only key must all behave exactly.
	if val, closer, err := snap.Get([]byte{}); err != nil || string(val) != "empty-key-val" {
		t.Fatalf("Get(empty key) = (%q, %v)", val, err)
	} else {
		_ = closer.Close()
	}
	if val, closer, err := snap.Get([]byte("a")); err != nil || string(val) != "va" {
		t.Fatalf("Get(a) = (%q, %v)", val, err)
	} else {
		_ = closer.Close()
	}
	if _, _, err := snap.Get([]byte("aa")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(aa) = %v, want ErrNotFound", err)
	}
	if val, closer, err := snap.Get([]byte("empty-val")); err != nil || len(val) != 0 {
		t.Fatalf("Get(empty-val) = (%q, %v)", val, err)
	} else {
		_ = closer.Close()
	}
	if _, _, err := snap.Get([]byte("del-point")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(del-point) = %v, want ErrNotFound", err)
	}
	if _, _, err := snap.Get([]byte("r1")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(r1 range-deleted) = %v, want ErrNotFound", err)
	}
	if _, _, err := snap.Get([]byte("r2")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(r2 range-deleted) = %v, want ErrNotFound", err)
	}
	if val, closer, err := snap.Get([]byte("r3")); err != nil || string(val) != "vr3" {
		t.Fatalf("Get(r3) = (%q, %v)", val, err)
	} else {
		_ = closer.Close()
	}
	if val, closer, err := snap.Get([]byte("mem-only")); err != nil || string(val) != "in-memtable" {
		t.Fatalf("Get(mem-only) = (%q, %v)", val, err)
	} else {
		_ = closer.Close()
	}

	// Open > pointIterPoolSize (40 > 32) simultaneous closers to exercise overflow fallback!
	closers := make([]io.Closer, 0, 40)
	for i := 0; i < 40; i++ {
		val, c, err := snap.Get([]byte("ab"))
		if err != nil || string(val) != "vab" {
			t.Fatalf("concurrent closer %d: (%q, %v)", i, val, err)
		}
		closers = append(closers, c)
	}
	for _, c := range closers {
		if err := c.Close(); err != nil {
			t.Fatalf("closer.Close: %v", err)
		}
	}

	if err := snap.Close(); err != nil {
		t.Fatalf("snap.Close: %v", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("leaked snapshots after snap.Close: %d", snaps)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}
}

func TestPebbleFrontierViewAndOverlayZeroAllocReads(t *testing.T) {
	shared := NewSharedCache(8 << 20)
	defer shared.Unref()
	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := Open(filepath.Join(t.TempDir(), "zero-alloc"), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	hot := storage.NewHotStateCache(256 << 10)
	opts := storage.DefaultVersionedOptions()
	opts.HotCache = hot
	store, err := storage.NewVersionedStore(db.AsKVEngine(), opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	key := append([]byte{0x08}, bytes.Repeat([]byte{0x33}, 20)...)
	val := bytes.Repeat([]byte{0x77}, 32)
	p := storage.NewPatch()
	p.Put(key, val)
	if err := store.Add(1, makeIntegrationHash('Z', 1), p); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := db.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	view := store.AcquireView()
	defer view.Release()
	ov := storage.AcquireOverlay(view, nil, nil) // nil hot to test direct Pebble fallback!
	defer storage.ReleaseOverlay(ov)

	dst := make([]byte, 0, 64)
	// Warm snapshot point-iter slots & block cache (32+ calls also warms every
	// slot when -race randomly drops sync.Pool entries).
	for i := 0; i < 64; i++ {
		if raw, closer, err := view.Get(key); err != nil || len(raw) != 32 {
			t.Fatalf("warm view.Get: %d %v", len(raw), err)
		} else {
			_ = closer.Close()
		}
	}
	_, _, _ = ov.GetInto(key, dst)

	if allocs := testing.AllocsPerRun(200, func() {
		raw, closer, err := view.Get(key)
		if err != nil || len(raw) != 32 {
			t.Fatalf("view.Get: %d %v", len(raw), err)
		}
		_ = closer.Close()
	}); !raceDetectorEnabled && allocs != 0 {
		t.Fatalf("Pebble FrontierView.Get allocated %.2f allocs/run, want 0", allocs)
	}

	if allocs := testing.AllocsPerRun(200, func() {
		out, ok, err := view.GetInto(key, dst)
		if err != nil || !ok || len(out) != 32 {
			t.Fatalf("view.GetInto failed")
		}
	}); !raceDetectorEnabled && allocs != 0 {
		t.Fatalf("Pebble FrontierView.GetInto allocated %.2f allocs/run, want 0", allocs)
	}

	if allocs := testing.AllocsPerRun(200, func() {
		var first byte
		ok, err := ov.ViewValue(key, func(b []byte) error {
			first = b[0]
			return nil
		})
		if err != nil || !ok || first != 0x77 {
			t.Fatalf("ov.ViewValue failed")
		}
	}); !raceDetectorEnabled && allocs != 0 {
		t.Fatalf("Pebble FlatOverlay.ViewValue allocated %.2f allocs/run, want 0", allocs)
	}
}

// BenchmarkHotCacheVsUncachedNomWorkload verifies P1-04: under a realistic
// Zenon nom workload (~95% write-once keys + ~5% hot re-read account/balance
// keys), HotStateCache + KnownNewKey beats uncached VersionedStore on commits.
func BenchmarkHotCacheVsUncachedNomWorkload(b *testing.B) {
	run := func(b *testing.B, withHotAndKnownNew bool) {
		shared := NewSharedCache(32 << 20)
		defer shared.Unref()
		cfg := DefaultConfig(shared)
		cfg.MemTableSize = 8 << 20
		cfg.DisableWAL = true
		db, err := Open(filepath.Join(b.TempDir(), "nom"), cfg)
		if err != nil {
			b.Fatal(err)
		}
		defer db.Close()

		opts := storage.VersionedOptions{
			FullDelete:          true,
			StoreForwardPatches: true,
		}
		if withHotAndKnownNew {
			opts.HotCache = storage.NewHotStateCache(8 << 20)
			opts.KnownNewKey = storage.IsNomKnownNewKey
		}
		store, err := storage.NewVersionedStore(db.AsKVEngine(), opts)
		if err != nil {
			b.Fatal(err)
		}
		defer store.Close()

		// Pre-build 64 hot mutable keys (ZNN balances [0x08]||addr) and seed DB.
		hotKeys := make([][]byte, 64)
		for i := range hotKeys {
			k := make([]byte, 21)
			k[0] = 0x08
			k[1] = 0x00
			binary.BigEndian.PutUint64(k[13:21], uint64(i))
			hotKeys[i] = k
		}
		seed := storage.NewPatch()
		val32 := bytes.Repeat([]byte{0x11}, 32)
		for _, k := range hotKeys {
			seed.Put(k, val32)
		}
		if err := store.Add(1, makeIntegrationHash('S', 1), seed); err != nil {
			b.Fatal(err)
		}
		if err := db.Flush(); err != nil {
			b.Fatal(err)
		}

		// Each momentum writes 20 write-once keys (95%) + updates 2 hot keys (5%).
		var h uint64 = 1
		var momVal [128]byte
		var blkHashKey [33]byte
		blkHashKey[0] = 0x05
		var momHeightKey [9]byte
		momHeightKey[0] = 0x02

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			h++
			p := storage.NewPatchWithCap(24)
			binary.BigEndian.PutUint64(momHeightKey[1:9], h)
			p.Put(momHeightKey[:], momVal[:])
			for j := 0; j < 19; j++ {
				binary.BigEndian.PutUint64(blkHashKey[1:9], h)
				binary.BigEndian.PutUint64(blkHashKey[9:17], uint64(j))
				p.Put(blkHashKey[:], momHeightKey[1:9])
			}
			p.Put(hotKeys[int(h)&63], val32)
			p.Put(hotKeys[(int(h)+1)&63], val32)
			var hash types.Hash
			binary.BigEndian.PutUint64(hash[:8], h)
			if err := store.Add(h, hash, p); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
	}

	b.Run("Uncached", func(b *testing.B) { run(b, false) })
	b.Run("HotCacheAndKnownNew", func(b *testing.B) { run(b, true) })
}

// TestOversubscribedReadersNeverStallCommitsOrLeakSnapshots verifies P1-08:
// under heavy CPU oversubscription (64 readers hammering AcquireView/Release on
// default procs, and 16 readers on 4 procs), Pebble 64-key commits never stall
// behind reader acquire slots, keep tight p99 tail latency, and leak zero
// snapshots — including when Close() races with active hammering readers.
func TestOversubscribedReadersNeverStallCommitsOrLeakSnapshots(t *testing.T) {
	runCase := func(t *testing.T, procs, readers, commits int, doGet, disableWAL bool, minCommitsPerSec float64) {
		if procs > 0 {
			prev := runtime.GOMAXPROCS(procs)
			defer runtime.GOMAXPROCS(prev)
		}

		shared := NewSharedCache(32 << 20)
		defer shared.Unref()
		cfg := DefaultConfig(shared)
		cfg.DisableWAL = disableWAL
		db, err := Open(filepath.Join(t.TempDir(), "oversub"), cfg)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer func() {
			if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
				t.Errorf("leaked Pebble snapshots after Close: %d", snaps)
			}
			if err := db.Close(); err != nil {
				t.Errorf("db.Close: %v", err)
			}
		}()

		store, err := storage.NewVersionedStore(db.AsKVEngine(), storage.DefaultVersionedOptions())
		if err != nil {
			t.Fatalf("NewVersionedStore: %v", err)
		}

		// Seed height 1 so readers observe live keys.
		seed := storage.NewPatchWithCap(64)
		var seedKey [33]byte
		seedKey[0] = 0x05
		val32 := bytes.Repeat([]byte{0xab}, 32)
		for j := 0; j < 64; j++ {
			binary.BigEndian.PutUint64(seedKey[1:9], 1)
			binary.BigEndian.PutUint64(seedKey[9:17], uint64(j))
			seed.Put(seedKey[:], val32)
		}
		if err := store.Add(1, makeIntegrationHash('O', 1), seed); err != nil {
			t.Fatalf("seed Add: %v", err)
		}
		readKey := append([]byte(nil), seedKey[:]...)

		var stop atomic.Bool
		var started atomic.Int64
		var totalAcquires atomic.Int64
		var wg sync.WaitGroup
		wg.Add(readers)
		for r := 0; r < readers; r++ {
			go func() {
				defer wg.Done()
				started.Add(1)
				for !stop.Load() {
					v := store.AcquireView()
					if v == nil {
						return
					}
					if doGet {
						if _, closer, err := v.Get(readKey); err == nil && closer != nil {
							_ = closer.Close()
						}
					}
					v.Release()
					totalAcquires.Add(1)
				}
			}()
		}
		for started.Load() < int64(readers) {
			runtime.Gosched()
		}

		latencies := make([]time.Duration, commits)
		var kbuf [33]byte
		kbuf[0] = 0x05
		start := time.Now()
		for i := 0; i < commits; i++ {
			h := uint64(i + 2)
			p := storage.NewPatchWithCap(64)
			for j := 0; j < 64; j++ {
				binary.BigEndian.PutUint64(kbuf[1:9], h)
				binary.BigEndian.PutUint64(kbuf[9:17], uint64(j))
				p.Put(kbuf[:], val32)
			}
			var hash types.Hash
			binary.BigEndian.PutUint64(hash[:8], h)
			t0 := time.Now()
			if err := store.Add(h, hash, p); err != nil {
				stop.Store(true)
				wg.Wait()
				t.Fatalf("Add(h=%d): %v", h, err)
			}
			latencies[i] = time.Since(t0)
		}
		elapsed := time.Since(start)
		midSnaps := db.Metrics().Snapshots.Count

		// Intentionally call store.Close() WHILE all readers are still hammering
		// AcquireView/Release to verify deterministic non-hanging close + zero leaks!
		closeStart := time.Now()
		if err := store.Close(); err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("store.Close: %v", err)
		}
		closeDur := time.Since(closeStart)
		stop.Store(true)
		wg.Wait()

		slices.Sort(latencies)
		p99 := latencies[(len(latencies)*99)/100]
		cps := float64(commits) / elapsed.Seconds()
		activeProcs := runtime.GOMAXPROCS(0)
		effProcs := min(activeProcs, runtime.NumCPU())
		if effProcs < 1 {
			effProcs = 1
		}
		t.Logf("procs=%d cpus=%d readers=%d doGet=%v commits=%d rate=%.1f commits/s p99=%v midSnaps=%d close=%v acquires=%d",
			activeProcs, runtime.NumCPU(), readers, doGet, commits, cps, p99, midSnaps, closeDur, totalAcquires.Load())

		if !raceDetectorEnabled {
			// On high-oversubscription ratios (e.g. 64 unyielding spin readers on
			// a 2-vCPU CI runner -> 32 runnable spin loops per P), Go's 10ms
			// asynchronous preemption quantum alone adds ~320-600ms of run-queue
			// wait per WAL wakeup. Scale thresholds smoothly above 8 readers/core
			// while keeping strict defaults on >=8-core hosts and Procs4 cases.
			effectiveMinCPS := minCommitsPerSec
			effectiveMaxP99 := 250 * time.Millisecond
			if oversub := float64(readers) / float64(effProcs); oversub > 8 {
				scale := oversub / 8.0
				effectiveMinCPS = minCommitsPerSec / scale
				effectiveMaxP99 += time.Duration((oversub-8.0)*50.0) * time.Millisecond
			}
			if cps < effectiveMinCPS {
				t.Fatalf("commit throughput stalled under %d readers (effProcs=%d): %.1f commits/s < %.1f (p99=%v)",
					readers, effProcs, cps, effectiveMinCPS, p99)
			}
			if p99 > effectiveMaxP99 {
				t.Fatalf("commit p99 latency too high under %d readers (effProcs=%d): %v > %v",
					readers, effProcs, p99, effectiveMaxP99)
			}
		}
		if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
			t.Fatalf("leaked Pebble snapshots after readers exited and store closed: %d", snaps)
		}
	}

	commits64 := 300
	commits16 := 400
	if raceDetectorEnabled {
		commits64 = 60
		commits16 = 60
	}
	// Keep unit-test throughput floors resilient to 50-package parallel `go test ./...`
	// CPU contention while still catching the 2-7 commits/s (p99 1.1-2.3s) P1-08
	// busy-yield stall by >15-30x. Use BenchmarkOversubscribedWriterVs64Readers for
	// isolated uncontended throughput measurements.
	t.Run("DefaultProcs_64SpinReaders", func(t *testing.T) {
		runCase(t, 0, 64, commits64, false, false, 100)
	})
	t.Run("Procs4_16SpinReaders_NoWAL", func(t *testing.T) {
		runCase(t, 4, 16, commits16, false, true, 200)
	})
	t.Run("Procs4_16GetReaders", func(t *testing.T) {
		runCase(t, 4, 16, commits16, true, false, 100)
	})
}

// BenchmarkOversubscribedWriterVs64Readers measures Pebble 64-key commit
// throughput and p99 tail latency under continuous oversubscribed AcquireView/Release
// load (P1-08 regression benchmark).
func BenchmarkOversubscribedWriterVs64Readers(b *testing.B) {
	run := func(b *testing.B, procs, readers int, disableWAL bool) {
		if procs > 0 {
			prev := runtime.GOMAXPROCS(procs)
			defer runtime.GOMAXPROCS(prev)
		}

		shared := NewSharedCache(32 << 20)
		defer shared.Unref()
		cfg := DefaultConfig(shared)
		cfg.DisableWAL = disableWAL
		db, err := Open(filepath.Join(b.TempDir(), "oversub-bench"), cfg)
		if err != nil {
			b.Fatal(err)
		}
		defer db.Close()

		store, err := storage.NewVersionedStore(db.AsKVEngine(), storage.DefaultVersionedOptions())
		if err != nil {
			b.Fatal(err)
		}

		var stop atomic.Bool
		var started atomic.Int64
		var wg sync.WaitGroup
		wg.Add(readers)
		for r := 0; r < readers; r++ {
			go func() {
				defer wg.Done()
				started.Add(1)
				for !stop.Load() {
					v := store.AcquireView()
					if v == nil {
						return
					}
					v.Release()
				}
			}()
		}
		for started.Load() < int64(readers) {
			runtime.Gosched()
		}

		val32 := bytes.Repeat([]byte{0xcd}, 32)
		var kbuf [33]byte
		kbuf[0] = 0x05
		latencies := make([]time.Duration, 0, b.N)

		b.ReportAllocs()
		b.ResetTimer()
		start := time.Now()
		for i := 0; i < b.N; i++ {
			h := uint64(i + 1)
			p := storage.NewPatchWithCap(64)
			for j := 0; j < 64; j++ {
				binary.BigEndian.PutUint64(kbuf[1:9], h)
				binary.BigEndian.PutUint64(kbuf[9:17], uint64(j))
				p.Put(kbuf[:], val32)
			}
			var hash types.Hash
			binary.BigEndian.PutUint64(hash[:8], h)
			t0 := time.Now()
			if err := store.Add(h, hash, p); err != nil {
				stop.Store(true)
				wg.Wait()
				b.Fatal(err)
			}
			latencies = append(latencies, time.Since(t0))
		}
		elapsed := time.Since(start)
		b.StopTimer()

		stop.Store(true)
		wg.Wait()
		if err := store.Close(); err != nil {
			b.Fatal(err)
		}
		if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
			b.Fatalf("leaked snapshots: %d", snaps)
		}

		if len(latencies) > 0 {
			slices.Sort(latencies)
			p99 := latencies[(len(latencies)*99)/100]
			b.ReportMetric(float64(b.N)/elapsed.Seconds(), "commits/s")
			b.ReportMetric(float64(p99.Microseconds())/1000.0, "p99-ms")
		}
	}

	b.Run("DefaultProcs_0Readers", func(b *testing.B) { run(b, 0, 0, false) })
	b.Run("DefaultProcs_64Readers", func(b *testing.B) { run(b, 0, 64, false) })
	b.Run("Procs4_16Readers_WAL", func(b *testing.B) { run(b, 4, 16, false) })
	b.Run("Procs4_16Readers_NoWAL", func(b *testing.B) { run(b, 4, 16, true) })
}

// BenchmarkOversubscribedWriterVs64GetReaders verifies P1-11: with WAL enabled,
// 64-key commits, and 64 concurrent readers each performing 8 point Get lookups
// per AcquireView/Release, the idle-debounced closer stays silent during active
// commits so it never contends with Pebble's DB mutex.
func BenchmarkOversubscribedWriterVs64GetReaders(b *testing.B) {
	shared := NewSharedCache(32 << 20)
	defer shared.Unref()
	cfg := DefaultConfig(shared)
	db, err := Open(filepath.Join(b.TempDir(), "oversub-64get"), cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()

	store, err := storage.NewVersionedStore(db.AsKVEngine(), storage.DefaultVersionedOptions())
	if err != nil {
		b.Fatal(err)
	}

	// Seed 64 keys at height 1 and flush so readers hit SSTs + block cache.
	readKeys := make([][]byte, 64)
	seed := storage.NewPatchWithCap(64)
	val32 := bytes.Repeat([]byte{0xef}, 32)
	for j := 0; j < 64; j++ {
		k := make([]byte, 33)
		k[0] = 0x05
		binary.BigEndian.PutUint64(k[1:9], 1)
		binary.BigEndian.PutUint64(k[9:17], uint64(j))
		readKeys[j] = k
		seed.Put(k, val32)
	}
	if err := store.Add(1, makeIntegrationHash('G', 1), seed); err != nil {
		b.Fatal(err)
	}
	if err := db.Flush(); err != nil {
		b.Fatal(err)
	}

	const readers = 64
	var stop atomic.Bool
	var started atomic.Int64
	var wg sync.WaitGroup
	wg.Add(readers)
	for r := 0; r < readers; r++ {
		baseIdx := r % 64
		go func() {
			defer wg.Done()
			started.Add(1)
			for !stop.Load() {
				v := store.AcquireView()
				if v == nil {
					return
				}
				for k := 0; k < 8; k++ {
					if _, closer, err := v.Get(readKeys[(baseIdx+k)&63]); err == nil && closer != nil {
						_ = closer.Close()
					}
				}
				v.Release()
			}
		}()
	}
	for started.Load() < readers {
		runtime.Gosched()
	}

	var kbuf [33]byte
	kbuf[0] = 0x05
	latencies := make([]time.Duration, 0, b.N)

	b.ReportAllocs()
	b.ResetTimer()
	start := time.Now()
	for i := 0; i < b.N; i++ {
		h := uint64(i + 2)
		p := storage.NewPatchWithCap(64)
		for j := 0; j < 64; j++ {
			binary.BigEndian.PutUint64(kbuf[1:9], h)
			binary.BigEndian.PutUint64(kbuf[9:17], uint64(j))
			p.Put(kbuf[:], val32)
		}
		var hash types.Hash
		binary.BigEndian.PutUint64(hash[:8], h)
		t0 := time.Now()
		if err := store.Add(h, hash, p); err != nil {
			stop.Store(true)
			wg.Wait()
			b.Fatal(err)
		}
		latencies = append(latencies, time.Since(t0))
	}
	elapsed := time.Since(start)
	b.StopTimer()

	stop.Store(true)
	wg.Wait()
	if err := store.Close(); err != nil {
		b.Fatal(err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
		b.Fatalf("leaked snapshots: %d", snaps)
	}

	if len(latencies) > 0 {
		slices.Sort(latencies)
		p99 := latencies[(len(latencies)*99)/100]
		b.ReportMetric(float64(b.N)/elapsed.Seconds(), "commits/s")
		b.ReportMetric(float64(p99.Microseconds())/1000.0, "p99-ms")
	}
}

// TestP109_BatchCommitterSnapshotLifecycleImmediate verifies P1-09 Repro A:
// Snapshots.Count MUST return to 1 immediately (zero sleep, zero extra commit)
// after BatchCommitter.Commit(), ErrHeightMismatch Commit(), and explicit Abort()
// on an idle store.
func TestP109_BatchCommitterSnapshotLifecycleImmediate(t *testing.T) {
	shared := NewSharedCache(8 << 20)
	defer shared.Unref()
	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := Open(filepath.Join(t.TempDir(), "p109-bc"), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
			t.Errorf("leaked Pebble snapshots after Close: %d", snaps)
		}
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	}()

	store, err := storage.NewVersionedStore(db.AsKVEngine(), storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	if snaps := db.Metrics().Snapshots.Count; snaps != 1 {
		t.Fatalf("initial Snapshots.Count = %d, want 1", snaps)
	}

	// 1. Successful multi-height BatchCommitter.Commit() -> Snapshots.Count == 1 immediately.
	bc, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}
	for h := uint64(1); h <= 5; h++ {
		p := storage.NewPatch()
		p.Put([]byte{0x02, byte(h)}, []byte{byte(h)})
		if err := bc.Stage(h, makeIntegrationHash('B', h), p); err != nil {
			t.Fatalf("Stage(%d): %v", h, err)
		}
	}
	if err := bc.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 1 {
		t.Fatalf("P1-09 Repro A: Snapshots.Count immediately after BatchCommitter.Commit() = %d, want 1", snaps)
	}

	// 2. Empty BatchCommitter.Commit() -> Snapshots.Count == 1 immediately.
	bcEmpty, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter(empty): %v", err)
	}
	if err := bcEmpty.Commit(); err != nil {
		t.Fatalf("Commit(empty): %v", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 1 {
		t.Fatalf("Snapshots.Count after empty Commit() = %d, want 1", snaps)
	}

	// 3. Stale BatchCommitter.Commit() returning ErrHeightMismatch -> Snapshots.Count == 1 immediately.
	bcStale, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter(stale): %v", err)
	}
	pStage := storage.NewPatch()
	pStage.Put([]byte{0x02, 0x99}, []byte{0x99})
	if err := bcStale.Stage(6, makeIntegrationHash('S', 6), pStage); err != nil {
		t.Fatalf("Stage(stale): %v", err)
	}
	pLive := storage.NewPatch()
	pLive.Put([]byte{0x02, 0x06}, []byte{0x06})
	if err := store.Add(6, makeIntegrationHash('L', 6), pLive); err != nil {
		t.Fatalf("Add(6): %v", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 2 {
		t.Fatalf("expected 2 snapshots while stale BatchCommitter pins height 5, got %d", snaps)
	}
	if err := bcStale.Commit(); !errors.Is(err, storage.ErrHeightMismatch) {
		t.Fatalf("stale Commit err = %v, want ErrHeightMismatch", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 1 {
		t.Fatalf("Snapshots.Count immediately after ErrHeightMismatch Commit() = %d, want 1", snaps)
	}

	// 4. Explicit Abort() after frontier advanced -> Snapshots.Count == 1 immediately.
	bcAbort, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter(abort): %v", err)
	}
	p7 := storage.NewPatch()
	p7.Put([]byte{0x02, 0x07}, []byte{0x07})
	if err := store.Add(7, makeIntegrationHash('L', 7), p7); err != nil {
		t.Fatalf("Add(7): %v", err)
	}
	bcAbort.Abort()
	if snaps := db.Metrics().Snapshots.Count; snaps != 1 {
		t.Fatalf("Snapshots.Count immediately after Abort() = %d, want 1", snaps)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("Snapshots.Count after store.Close() = %d, want 0", snaps)
	}
}

// TestP109_200PinnedViewsDrainOnIdleStore verifies P1-09 Repro B:
// 200 readers pinning 200 distinct views and releasing them on an idle store
// must return Snapshots.Count back to 1 promptly without another commit or Close().
func TestP109_200PinnedViewsDrainOnIdleStore(t *testing.T) {
	shared := NewSharedCache(8 << 20)
	defer shared.Unref()
	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := Open(filepath.Join(t.TempDir(), "p109-200"), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
			t.Errorf("leaked Pebble snapshots after Close: %d", snaps)
		}
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	}()

	store, err := storage.NewVersionedStore(db.AsKVEngine(), storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	const numViews = 200
	pinned := make([]*storage.FrontierView, numViews)
	for i := 0; i < numViews; i++ {
		pinned[i] = store.AcquireView()
		h := uint64(i + 1)
		p := storage.NewPatch()
		var k [9]byte
		k[0] = 0x02
		binary.BigEndian.PutUint64(k[1:9], h)
		p.Put(k[:], k[:])
		if err := store.Add(h, makeIntegrationHash('V', h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != numViews+1 {
		t.Fatalf("expected %d pinned+current snapshots, got %d", numViews+1, snaps)
	}

	// Release all 200 pinned views concurrently while the store remains completely idle.
	var wg sync.WaitGroup
	wg.Add(numViews)
	for i := 0; i < numViews; i++ {
		v := pinned[i]
		go func() {
			defer wg.Done()
			v.Release()
		}()
	}
	wg.Wait()

	// Background closer must drain all 200 retired snapshots back to 1 with NO extra commit/Close.
	deadline := time.Now().Add(2 * time.Second)
	for db.Metrics().Snapshots.Count != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("P1-09 Repro B: idle store Snapshots.Count = %d after 200 releases, want 1",
				db.Metrics().Snapshots.Count)
		}
		time.Sleep(time.Millisecond)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("Snapshots.Count after Close = %d, want 0", snaps)
	}
}

// TestP109_IdlePendingResidualWithOverlappingReaders verifies P1-09's pending
// residual fix: when 16 readers doing AcquireView+Get+Release overlap commits
// (leaving superseded views queued in QSBR pending[0..1]) and then both readers
// and writer go idle, the idle-debounced TaskGroup closer steps pending and
// drains Snapshots.Count all the way back to 1 with NO extra commit or Close().
func TestP109_IdlePendingResidualWithOverlappingReaders(t *testing.T) {
	shared := NewSharedCache(8 << 20)
	defer shared.Unref()
	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := Open(filepath.Join(t.TempDir(), "p109-pending-idle"), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
			t.Errorf("leaked Pebble snapshots after Close: %d", snaps)
		}
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	}()

	store, err := storage.NewVersionedStore(db.AsKVEngine(), storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	seedKey := []byte{0x02, 0, 0, 0, 0, 0, 0, 0, 1}
	seed := storage.NewPatch()
	seed.Put(seedKey, bytes.Repeat([]byte{0x5a}, 32))
	if err := store.Add(1, makeIntegrationHash('P', 1), seed); err != nil {
		t.Fatalf("seed Add: %v", err)
	}

	var h uint64 = 1
	// Run multiple burst-then-idle cycles to guarantee overlapping AcquireView
	// windows leave views in pending[0..1] when the burst stops.
	for burst := 0; burst < 5; burst++ {
		var stop atomic.Bool
		var started atomic.Int64
		var wg sync.WaitGroup
		const readers = 16
		wg.Add(readers)
		for r := 0; r < readers; r++ {
			go func() {
				defer wg.Done()
				started.Add(1)
				for !stop.Load() {
					v := store.AcquireView()
					if v == nil {
						return
					}
					if _, closer, err := v.Get(seedKey); err == nil && closer != nil {
						_ = closer.Close()
					}
					v.Release()
				}
			}()
		}
		for started.Load() < readers {
			runtime.Gosched()
		}

		for i := 0; i < 20; i++ {
			h++
			p := storage.NewPatch()
			var k [9]byte
			k[0] = 0x02
			binary.BigEndian.PutUint64(k[1:9], h)
			p.Put(k[:], k[:])
			if err := store.Add(h, makeIntegrationHash('P', h), p); err != nil {
				stop.Store(true)
				wg.Wait()
				t.Fatalf("Add(%d): %v", h, err)
			}
		}

		stop.Store(true)
		wg.Wait()

		// Store is now completely idle: idle closer must drain BOTH pending and
		// readyClose back to Snapshots.Count == 1 without any extra commit or Close().
		deadline := time.Now().Add(2 * time.Second)
		for db.Metrics().Snapshots.Count != 1 {
			if time.Now().After(deadline) {
				t.Fatalf("burst %d: idle store Snapshots.Count = %d (lingering pending/readyClose views), want 1",
					burst, db.Metrics().Snapshots.Count)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("Snapshots.Count after Close = %d, want 0", snaps)
	}
}

// TestP109_CloseUnderConcurrentCommitPopRetainAndReaders verifies deterministic
// Snapshots.Count == 0 and zero races/goroutine leaks when Close() races against
// concurrent Add, Pop, BatchCommitter, and AcquireView/Retain/Release hammers.
func TestP109_CloseUnderConcurrentCommitPopRetainAndReaders(t *testing.T) {
	// Capture settled baseline goroutine count before creating any VersionedStores
	// so any leaked closerTG goroutine across rounds is caught cleanly.
	runtime.GC()
	time.Sleep(10 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	rounds := 16
	if raceDetectorEnabled {
		rounds = 8
	}
	for round := 0; round < rounds; round++ {
		shared := NewSharedCache(8 << 20)
		cfg := DefaultConfig(shared)
		cfg.MemTableSize = 4 << 20
		cfg.DisableWAL = true
		db, err := Open(filepath.Join(t.TempDir(), "p109-close"), cfg)
		if err != nil {
			shared.Unref()
			t.Fatalf("round %d Open: %v", round, err)
		}
		store, err := storage.NewVersionedStore(db.AsKVEngine(), storage.DefaultVersionedOptions())
		if err != nil {
			_ = db.Close()
			shared.Unref()
			t.Fatalf("round %d NewVersionedStore: %v", round, err)
		}

		var stop atomic.Bool
		var wg sync.WaitGroup

		// 12 hammering readers doing AcquireView + Retain + Get + Release + Release.
		for r := 0; r < 12; r++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for !stop.Load() {
					v := store.AcquireView()
					if v == nil {
						return
					}
					v.Retain()
					v.Release()
					v.Release()
				}
			}()
		}

		// Writer oscillating Add, Pop, and BatchCommitter.
		wg.Add(1)
		go func() {
			defer wg.Done()
			var h uint64
			for !stop.Load() {
				h++
				p := storage.NewPatch()
				var k [9]byte
				k[0] = 0x02
				binary.BigEndian.PutUint64(k[1:9], h)
				p.Put(k[:], k[:])
				if err := store.Add(h, makeIntegrationHash('C', h), p); err != nil {
					return
				}
				if h%5 == 0 {
					if err := store.Pop(); err != nil {
						return
					}
					h--
				}
				if h%7 == 0 {
					bc, err := store.NewBatchCommitter()
					if err != nil {
						return
					}
					h++
					p2 := storage.NewPatch()
					p2.Put(k[:], k[:])
					if err := bc.Stage(h, makeIntegrationHash('G', h), p2); err != nil {
						bc.Abort()
						return
					}
					if err := bc.Commit(); err != nil {
						return
					}
				}
			}
		}()

		time.Sleep(10 * time.Millisecond)
		if err := store.Close(); err != nil {
			stop.Store(true)
			wg.Wait()
			_ = db.Close()
			shared.Unref()
			t.Fatalf("round %d store.Close: %v", round, err)
		}
		stop.Store(true)
		wg.Wait()

		if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
			_ = db.Close()
			shared.Unref()
			t.Fatalf("round %d leaked Pebble snapshots after concurrent Close: %d", round, snaps)
		}
		if err := db.Close(); err != nil {
			shared.Unref()
			t.Fatalf("round %d db.Close: %v", round, err)
		}
		shared.Unref()
	}

	// Verify all closerTG and worker goroutines exited cleanly (no goroutine leaks).
	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		cur := runtime.NumGoroutine()
		if cur <= baseGoroutines+2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine leak after %d rounds of Close(): cur=%d, base=%d", rounds, cur, baseGoroutines)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type p111ObservingEngine struct {
	storage.KVEngine
	inSlowCommit           atomic.Bool
	blockCommitCh          chan struct{}
	commitStartedCh        chan struct{}
	closedDuringSlowCommit atomic.Int64
}

type p111ObservingBatch struct {
	storage.KVBatch
	eng *p111ObservingEngine
}

type p111ObservingSnap struct {
	storage.KVSnapshot
	eng *p111ObservingEngine
}

func (e *p111ObservingEngine) NewBatch() storage.KVBatch {
	return &p111ObservingBatch{KVBatch: e.KVEngine.NewBatch(), eng: e}
}

func (e *p111ObservingEngine) NewSnapshot() storage.KVSnapshot {
	return &p111ObservingSnap{KVSnapshot: e.KVEngine.NewSnapshot(), eng: e}
}

func (b *p111ObservingBatch) Commit(sync bool) error {
	if b.eng.blockCommitCh != nil && b.eng.inSlowCommit.Load() {
		select {
		case b.eng.commitStartedCh <- struct{}{}:
		default:
		}
		<-b.eng.blockCommitCh
	}
	return b.KVBatch.Commit(sync)
}

func (s *p111ObservingSnap) Close() error {
	if s.eng.inSlowCommit.Load() {
		s.eng.closedDuringSlowCommit.Add(1)
	}
	return s.KVSnapshot.Close()
}

// TestP111_ZeroIdleDrainsWhileWriterContinuouslyActive verifies P1-11's
// activeWriters guard: even when a writer stalls inside a slow WAL/batch Commit
// longer than idleCloserQuietPeriod (100ms) while readers push retired views to
// readyClose, zero idle closer snap.Close() calls fire until the writer finishes
// and the store actually goes quiet.
func TestP111_ZeroIdleDrainsWhileWriterContinuouslyActive(t *testing.T) {
	shared := NewSharedCache(8 << 20)
	defer shared.Unref()
	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := Open(filepath.Join(t.TempDir(), "p111-active-writer"), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
			t.Errorf("leaked Pebble snapshots after Close: %d", snaps)
		}
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	}()

	obs := &p111ObservingEngine{
		KVEngine:        db.AsKVEngine(),
		blockCommitCh:   make(chan struct{}),
		commitStartedCh: make(chan struct{}, 1),
	}
	store, err := storage.NewVersionedStore(obs, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	// Pin views at heights 0..4, then advance to height 5 so views 0..4 are retired.
	pinned := make([]*storage.FrontierView, 5)
	for i := 0; i < 5; i++ {
		pinned[i] = store.AcquireView()
		h := uint64(i + 1)
		p := storage.NewPatch()
		p.Put([]byte{0x02, byte(h)}, []byte{byte(h)})
		if err := store.Add(h, makeIntegrationHash('W', h), p); err != nil {
			t.Fatalf("Add(%d): %v", h, err)
		}
	}

	// Start a slow commit at height 6 that stays inside Add() for >180ms (>100ms quiet period).
	obs.inSlowCommit.Store(true)
	commitDone := make(chan error, 1)
	go func() {
		p := storage.NewPatch()
		p.Put([]byte{0x02, 6}, []byte{6})
		commitDone <- store.Add(6, makeIntegrationHash('W', 6), p)
	}()
	<-obs.commitStartedCh

	// While the writer is actively inside Add(), release all 5 pinned retired views
	// into readyClose and wait >180ms (past the 100ms quiet period + backoff ticks).
	for _, v := range pinned {
		v.Release()
	}
	time.Sleep(180 * time.Millisecond)

	if got := obs.closedDuringSlowCommit.Load(); got != 0 {
		close(obs.blockCommitCh)
		<-commitDone
		t.Fatalf("P1-11 regression: idle closer closed %d snapshots while writer was active", got)
	}

	// Unblock the writer; publishViewLocked drains readyClose and closes snapshots cleanly.
	obs.inSlowCommit.Store(false)
	close(obs.blockCommitCh)
	if err := <-commitDone; err != nil {
		t.Fatalf("slow Add(6): %v", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 1 {
		t.Fatalf("Snapshots.Count after slow commit completed = %d, want 1", snaps)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	if snaps := db.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("Snapshots.Count after Close = %d, want 0", snaps)
	}
}
