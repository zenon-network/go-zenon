package pebble

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	cpebble "github.com/cockroachdb/pebble/v2"
)

func TestDefaultConfigAndOptionsValidation(t *testing.T) {
	shared := NewSharedCache(0)
	defer shared.Unref()

	if got := shared.MaxSize(); got != DefaultSharedCacheBytes {
		t.Fatalf("SharedCache.MaxSize() = %d, want %d", got, DefaultSharedCacheBytes)
	}

	cfg := DefaultConfig(shared)
	wantComp := runtime.NumCPU() / 2
	if wantComp < MinConcurrentCompactions {
		wantComp = MinConcurrentCompactions
	}
	if wantComp > MaxConcurrentCompactions {
		wantComp = MaxConcurrentCompactions
	}

	if cfg.MaxConcurrentCompactions != wantComp {
		t.Fatalf("MaxConcurrentCompactions = %d, want %d", cfg.MaxConcurrentCompactions, wantComp)
	}
	if cfg.MemTableSize != 64<<20 {
		t.Fatalf("MemTableSize = %d, want %d", cfg.MemTableSize, 64<<20)
	}
	if cfg.MemTableStopWritesThreshold != 4 {
		t.Fatalf("MemTableStopWritesThreshold = %d, want 4", cfg.MemTableStopWritesThreshold)
	}
	if cfg.L0CompactionThreshold != 4 {
		t.Fatalf("L0CompactionThreshold = %d, want 4", cfg.L0CompactionThreshold)
	}
	if cfg.L0StopWritesThreshold != 24 {
		t.Fatalf("L0StopWritesThreshold = %d, want 24", cfg.L0StopWritesThreshold)
	}
	if cfg.MaxOpenFiles != 2048 {
		t.Fatalf("MaxOpenFiles = %d, want 2048", cfg.MaxOpenFiles)
	}
	if cfg.BloomBitsPerKey != 10 {
		t.Fatalf("BloomBitsPerKey = %d, want 10", cfg.BloomBitsPerKey)
	}

	opts, cleanup, err := buildPebbleOptions(cfg, false)
	if err != nil {
		t.Fatalf("buildPebbleOptions(DefaultConfig): %v", err)
	}
	defer cleanup()

	lo, hi := opts.CompactionConcurrencyRange()
	if lo != wantComp || hi != wantComp {
		t.Fatalf("CompactionConcurrencyRange() = (%d, %d), want (%d, %d)", lo, hi, wantComp, wantComp)
	}
	if opts.Cache == nil {
		t.Fatal("opts.Cache is nil when SharedCache provided")
	}
	if opts.MemTableSize != 64<<20 || opts.MemTableStopWritesThreshold != 4 {
		t.Fatalf("unexpected memtable options: size=%d stop=%d", opts.MemTableSize, opts.MemTableStopWritesThreshold)
	}
	if opts.L0CompactionThreshold != 4 || opts.L0StopWritesThreshold != 24 {
		t.Fatalf("unexpected L0 options: compact=%d stop=%d", opts.L0CompactionThreshold, opts.L0StopWritesThreshold)
	}
	if opts.MaxOpenFiles != 2048 {
		t.Fatalf("opts.MaxOpenFiles = %d, want 2048", opts.MaxOpenFiles)
	}
	if len(opts.Levels) != 7 {
		t.Fatalf("len(opts.Levels) = %d, want 7", len(opts.Levels))
	}
	for i, lvl := range opts.Levels {
		if lvl.FilterPolicy == nil {
			t.Fatalf("L%d FilterPolicy is nil", i)
		}
		if lvl.FilterType != cpebble.TableFilter {
			t.Fatalf("L%d FilterType = %v, want TableFilter", i, lvl.FilterType)
		}
	}

	// Zero-value Config must also populate defaults and validate cleanly.
	zeroOpts, zeroCleanup, err := buildPebbleOptions(Config{}, true)
	if err != nil {
		t.Fatalf("buildPebbleOptions(Config{}): %v", err)
	}
	defer zeroCleanup()
	if zeroOpts.CacheSize != DefaultSharedCacheBytes {
		t.Fatalf("zero Config CacheSize = %d, want %d", zeroOpts.CacheSize, DefaultSharedCacheBytes)
	}
	for i, lvl := range zeroOpts.Levels {
		if lvl.FilterPolicy == nil || lvl.FilterType != cpebble.TableFilter {
			t.Fatalf("zero Config L%d filter not configured", i)
		}
	}

	// Invalid Pebble options must fail validation and release any borrowed SharedCache ref.
	badCfg := DefaultConfig(shared)
	badCfg.L0CompactionThreshold = 10
	badCfg.L0StopWritesThreshold = 2
	if _, err := OpenMemory(badCfg); err == nil {
		t.Fatal("OpenMemory with L0StopWritesThreshold < L0CompactionThreshold unexpectedly succeeded")
	}
}

func TestOpenCloseReopenPersistenceAndCompact(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nom")
	shared := NewSharedCache(8 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	db, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Compact on an empty DB must succeed as a no-op.
	if err := db.Compact(nil, nil); err != nil {
		t.Fatalf("Compact empty DB: %v", err)
	}

	// Single-key write + flush + Compact(nil, nil) tests s == e boundary.
	b := db.NewBatch()
	if err := b.Set([]byte("k000"), []byte("solo")); err != nil {
		t.Fatalf("Batch.Set solo: %v", err)
	}
	if err := b.Commit(true); err != nil {
		t.Fatalf("Batch.Commit solo: %v", err)
	}
	if err := db.Flush(); err != nil {
		t.Fatalf("Flush solo: %v", err)
	}
	if err := db.Compact(nil, nil); err != nil {
		t.Fatalf("Compact 1-key DB: %v", err)
	}

	// Reuse batch via Reset() to populate 200 keys, then delete point + range.
	b.Reset()
	if got := b.Count(); got != 0 {
		t.Fatalf("Count after Reset = %d, want 0", got)
	}
	for i := 0; i < 200; i++ {
		k := fmt.Sprintf("k%03d", i)
		v := fmt.Sprintf("val-%03d", i)
		if err := b.Set([]byte(k), []byte(v)); err != nil {
			t.Fatalf("Batch.Set %s: %v", k, err)
		}
	}
	if got := b.Count(); got != 200 {
		t.Fatalf("Count = %d, want 200", got)
	}
	if err := b.Delete([]byte("k010")); err != nil {
		t.Fatalf("Batch.Delete: %v", err)
	}
	// DeleteRange [k050, k060) removes k050..k059; inverted range must be a no-op.
	if err := b.DeleteRange([]byte("k050"), []byte("k060")); err != nil {
		t.Fatalf("Batch.DeleteRange: %v", err)
	}
	if err := b.DeleteRange([]byte("k090"), []byte("k080")); err != nil {
		t.Fatalf("Batch.DeleteRange inverted: %v", err)
	}
	if err := b.DeleteRange([]byte("k090"), []byte("k090")); err != nil {
		t.Fatalf("Batch.DeleteRange equal: %v", err)
	}
	if got := b.Count(); got != 202 {
		t.Fatalf("Count after Set+Delete+DeleteRange = %d, want 202", got)
	}
	if err := b.Commit(true); err != nil {
		t.Fatalf("Batch.Commit: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Batch.Close: %v", err)
	}

	if err := db.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := db.Compact([]byte("k000"), []byte("k100")); err != nil {
		t.Fatalf("Compact subrange: %v", err)
	}
	if err := db.Compact([]byte("k150"), []byte("k050")); err != nil {
		t.Fatalf("Compact inverted range: %v", err)
	}
	if err := db.Compact(nil, nil); err != nil {
		t.Fatalf("Compact full: %v", err)
	}

	verifyState := func(target *DB) {
		t.Helper()
		for i := 0; i < 200; i++ {
			k := []byte(fmt.Sprintf("k%03d", i))
			val, closer, err := target.Get(k)
			deleted := i == 10 || (i >= 50 && i < 60)
			if deleted {
				if !errors.Is(err, ErrNotFound) {
					if closer != nil {
						_ = closer.Close()
					}
					t.Fatalf("Get(%s) err = %v, want ErrNotFound", k, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("Get(%s): %v", k, err)
			}
			got := string(val)
			if closeErr := closer.Close(); closeErr != nil {
				t.Fatalf("closer.Close(%s): %v", k, closeErr)
			}
			want := fmt.Sprintf("val-%03d", i)
			if got != want {
				t.Fatalf("Get(%s) = %q, want %q", k, got, want)
			}
		}
	}

	verifyState(db)
	if db.Metrics() == nil {
		t.Fatal("Metrics() returned nil on open DB")
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen persistent DB and verify all mutations survived restart.
	reopened, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	verifyState(reopened)
	if err := reopened.Close(); err != nil {
		t.Fatalf("Reopen Close: %v", err)
	}

	// Reopen read-only and verify reads succeed.
	roCfg := cfg
	roCfg.ReadOnly = true
	roDB, err := Open(dir, roCfg)
	if err != nil {
		t.Fatalf("Open ReadOnly: %v", err)
	}
	verifyState(roDB)
	if err := roDB.Close(); err != nil {
		t.Fatalf("ReadOnly Close: %v", err)
	}

	// ErrorIfNotExists must fail with ErrDBDoesNotExist on missing or empty directories
	// without creating any directory or Pebble files.
	missingDir := filepath.Join(t.TempDir(), "nonexistent")
	errCfg := cfg
	errCfg.ErrorIfNotExists = true
	if _, err := Open(missingDir, errCfg); !errors.Is(err, ErrDBDoesNotExist) {
		t.Fatalf("Open(missing, ErrorIfNotExists) = %v, want ErrDBDoesNotExist", err)
	}
	if _, statErr := os.Stat(missingDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Open(ErrorIfNotExists) created missing dir %q", missingDir)
	}

	emptyDir := t.TempDir()
	if _, err := Open(emptyDir, errCfg); !errors.Is(err, ErrDBDoesNotExist) {
		t.Fatalf("Open(empty, ErrorIfNotExists) = %v, want ErrDBDoesNotExist", err)
	}
	if entries, rErr := os.ReadDir(emptyDir); rErr != nil || len(entries) != 0 {
		t.Fatalf("Open(empty, ErrorIfNotExists) created files: entries=%v err=%v", entries, rErr)
	}

	// An orphan MANIFEST-* file without an active manifest marker must NOT be
	// treated as an initialized database and must not create a LOCK file under
	// either ErrorIfNotExists or ReadOnly.
	orphanDir := t.TempDir()
	orphanPath := filepath.Join(orphanDir, "MANIFEST-000001")
	if err := os.WriteFile(orphanPath, []byte("orphan"), 0o600); err != nil {
		t.Fatalf("WriteFile orphan manifest: %v", err)
	}
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"ErrorIfNotExists", errCfg},
		{"ReadOnly", roCfg},
	} {
		if _, err := Open(orphanDir, tc.cfg); !errors.Is(err, ErrDBDoesNotExist) {
			t.Fatalf("Open(orphan, %s) = %v, want ErrDBDoesNotExist", tc.name, err)
		}
		entries, rErr := os.ReadDir(orphanDir)
		if rErr != nil || len(entries) != 1 || entries[0].Name() != "MANIFEST-000001" {
			t.Fatalf("Open(orphan, %s) modified directory: entries=%v err=%v", tc.name, entries, rErr)
		}
	}
}

func TestOpenMemoryBatchResetAndClosedHandleSafety(t *testing.T) {
	cfg := DefaultConfig(nil)
	cfg.CacheSizeBytes = 4 << 20
	cfg.MemTableSize = 4 << 20

	db, err := OpenMemory(cfg)
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}

	// Staged writes discarded by Reset() must not be persisted.
	b := db.NewBatch()
	if err := b.Set([]byte("ephemeral"), []byte("gone")); err != nil {
		t.Fatalf("Batch.Set: %v", err)
	}
	b.Reset()
	if err := b.Set([]byte("kept"), []byte("value")); err != nil {
		t.Fatalf("Batch.Set kept: %v", err)
	}
	if err := b.Commit(false); err != nil {
		t.Fatalf("Batch.Commit: %v", err)
	}

	// Verify closed Batch returns ErrClosed cleanly without panicking.
	if err := b.Close(); err != nil {
		t.Fatalf("Batch.Close: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Batch.Close second time: %v", err)
	}
	if !errors.Is(b.Set([]byte("x"), []byte("y")), ErrClosed) {
		t.Fatal("closed Batch.Set did not return ErrClosed")
	}
	if !errors.Is(b.Delete([]byte("x")), ErrClosed) {
		t.Fatal("closed Batch.Delete did not return ErrClosed")
	}
	if !errors.Is(b.DeleteRange([]byte("a"), []byte("z")), ErrClosed) {
		t.Fatal("closed Batch.DeleteRange did not return ErrClosed")
	}
	if !errors.Is(b.Commit(false), ErrClosed) {
		t.Fatal("closed Batch.Commit did not return ErrClosed")
	}
	b.Reset()
	if b.Count() != 0 {
		t.Fatalf("closed Batch.Count = %d, want 0", b.Count())
	}

	if _, _, err := db.Get([]byte("ephemeral")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ephemeral key err = %v, want ErrNotFound", err)
	}
	val, closer, err := db.Get([]byte("kept"))
	if err != nil {
		t.Fatalf("Get(kept): %v", err)
	}
	if !bytes.Equal(val, []byte("value")) {
		_ = closer.Close()
		t.Fatalf("Get(kept) = %q, want %q", val, "value")
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("closer.Close: %v", err)
	}

	// Verify closed Snapshot returns ErrClosed cleanly.
	snap := db.NewSnapshot()
	if err := snap.Close(); err != nil {
		t.Fatalf("Snapshot.Close: %v", err)
	}
	if err := snap.Close(); err != nil {
		t.Fatalf("Snapshot.Close second time: %v", err)
	}
	if _, _, err := snap.Get([]byte("kept")); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed Snapshot.Get err = %v, want ErrClosed", err)
	}
	if _, err := snap.NewIter(nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed Snapshot.NewIter err = %v, want ErrClosed", err)
	}

	// Verify closed Iterator returns false/nil cleanly.
	it, err := db.NewIter(nil, nil)
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}
	if err := it.Close(); err != nil {
		t.Fatalf("Iterator.Close: %v", err)
	}
	if err := it.Close(); err != nil {
		t.Fatalf("Iterator.Close second time: %v", err)
	}
	if it.First() || it.Last() || it.Next() || it.Prev() || it.SeekGE([]byte("a")) || it.SeekLT([]byte("z")) || it.Valid() {
		t.Fatal("closed Iterator returned true")
	}
	if it.Key() != nil || it.Value() != nil || it.Error() != nil {
		t.Fatal("closed Iterator returned non-nil Key/Value/Error")
	}

	// Close DB twice (idempotent) and verify closed DB safety.
	if err := db.Close(); err != nil {
		t.Fatalf("DB.Close: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("DB.Close second time: %v", err)
	}
	if _, _, err := db.Get([]byte("kept")); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed DB.Get err = %v, want ErrClosed", err)
	}
	if _, err := db.NewIter(nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed DB.NewIter err = %v, want ErrClosed", err)
	}
	if !errors.Is(db.Compact(nil, nil), ErrClosed) {
		t.Fatal("closed DB.Compact did not return ErrClosed")
	}
	if !errors.Is(db.Flush(), ErrClosed) {
		t.Fatal("closed DB.Flush did not return ErrClosed")
	}
	if db.Metrics() != nil {
		t.Fatal("closed DB.Metrics did not return nil")
	}
	closedSnap := db.NewSnapshot()
	if _, _, err := closedSnap.Get([]byte("kept")); !errors.Is(err, ErrClosed) {
		t.Fatalf("snapshot from closed DB err = %v, want ErrClosed", err)
	}
	_ = closedSnap.Close()

	closedBatch := db.NewBatch()
	if !errors.Is(closedBatch.Set([]byte("a"), []byte("b")), ErrClosed) {
		t.Fatal("batch from closed DB did not return ErrClosed")
	}
	_ = closedBatch.Close()

	// Nil receiver safety.
	var nilDB *DB
	var nilSnap *Snapshot
	var nilBatch *Batch
	var nilIter *Iterator
	var nilCache *SharedCache
	if !errors.Is(nilDB.Flush(), ErrClosed) || nilDB.Close() != nil {
		t.Fatal("nil DB unexpected behavior")
	}
	if _, _, err := nilSnap.Get(nil); !errors.Is(err, ErrClosed) || nilSnap.Close() != nil {
		t.Fatal("nil Snapshot unexpected behavior")
	}
	if !errors.Is(nilBatch.Commit(false), ErrClosed) || nilBatch.Close() != nil {
		t.Fatal("nil Batch unexpected behavior")
	}
	if nilIter.Valid() || nilIter.Close() != nil {
		t.Fatal("nil Iterator unexpected behavior")
	}
	nilCache.Unref()
	if nilCache.MaxSize() != 0 || nilCache.Metrics() != (CacheMetrics{}) {
		t.Fatal("nil SharedCache unexpected behavior")
	}
}

func TestSnapshotMVCCIsolationAndConcurrentWriters(t *testing.T) {
	shared := NewSharedCache(8 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := OpenMemory(cfg)
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	}()

	const numKeys = 100
	initBatch := db.NewBatch()
	for i := 0; i < numKeys; i++ {
		if err := initBatch.Set([]byte(fmt.Sprintf("key-%03d", i)), []byte(fmt.Sprintf("v1-%03d", i))); err != nil {
			t.Fatalf("init Set: %v", err)
		}
	}
	if err := initBatch.Commit(false); err != nil {
		t.Fatalf("init Commit: %v", err)
	}
	if err := initBatch.Close(); err != nil {
		t.Fatalf("init Batch.Close: %v", err)
	}

	snap1 := db.NewSnapshot()
	defer func() {
		if err := snap1.Close(); err != nil {
			t.Errorf("snap1.Close: %v", err)
		}
	}()

	// Launch 16 concurrent reader goroutines on snap1 while a writer overwrites,
	// deletes, adds keys, and flushes continuously.
	var wg sync.WaitGroup
	errCh := make(chan error, 17)

	wg.Add(1)
	go func() {
		defer wg.Done()
		wb := db.NewBatch()
		defer func() { _ = wb.Close() }()
		for round := 2; round <= 40; round++ {
			wb.Reset()
			for i := 0; i < numKeys; i++ {
				k := []byte(fmt.Sprintf("key-%03d", i))
				if i%5 == 0 {
					if err := wb.Delete(k); err != nil {
						errCh <- err
						return
					}
				} else {
					if err := wb.Set(k, []byte(fmt.Sprintf("v%d-%03d", round, i))); err != nil {
						errCh <- err
						return
					}
				}
			}
			if err := wb.Set([]byte(fmt.Sprintf("added-%03d", round)), []byte("new")); err != nil {
				errCh <- err
				return
			}
			if err := wb.Commit(false); err != nil {
				errCh <- err
				return
			}
			if round%10 == 0 {
				if err := db.Flush(); err != nil {
					errCh <- err
					return
				}
			}
		}
	}()

	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := 0; iter < 100; iter++ {
				kIdx := (id*17 + iter) % numKeys
				k := []byte(fmt.Sprintf("key-%03d", kIdx))
				want := []byte(fmt.Sprintf("v1-%03d", kIdx))
				val, closer, err := snap1.Get(k)
				if err != nil {
					errCh <- fmt.Errorf("reader %d snap1.Get(%s): %w", id, k, err)
					return
				}
				same := bytes.Equal(val, want)
				closeErr := closer.Close()
				if closeErr != nil {
					errCh <- fmt.Errorf("reader %d closer.Close: %w", id, closeErr)
					return
				}
				if !same {
					errCh <- fmt.Errorf("reader %d snap1.Get(%s) mutated under MVCC", id, k)
					return
				}

				if _, _, err := snap1.Get([]byte("added-002")); !errors.Is(err, ErrNotFound) {
					errCh <- fmt.Errorf("reader %d saw future key added-002: %v", id, err)
					return
				}
			}

			// Also verify snapshot iteration sees exact original count and values.
			it, err := snap1.NewIter([]byte("key-"), []byte("key."))
			if err != nil {
				errCh <- err
				return
			}
			count := 0
			for ok := it.First(); ok; ok = it.Next() {
				wantV := fmt.Sprintf("v1-%03d", count)
				if string(it.Value()) != wantV {
					_ = it.Close()
					errCh <- fmt.Errorf("reader %d iter[%d] = %q, want %q", id, count, it.Value(), wantV)
					return
				}
				count++
			}
			if err := it.Error(); err != nil {
				_ = it.Close()
				errCh <- err
				return
			}
			if err := it.Close(); err != nil {
				errCh <- err
				return
			}
			if count != numKeys {
				errCh <- fmt.Errorf("reader %d iter count = %d, want %d", id, count, numKeys)
				return
			}
		}(g)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Verify a fresh snapshot sees the final v40 mutations and deletions.
	snap2 := db.NewSnapshot()
	defer func() {
		if err := snap2.Close(); err != nil {
			t.Errorf("snap2.Close: %v", err)
		}
	}()

	for i := 0; i < numKeys; i++ {
		k := []byte(fmt.Sprintf("key-%03d", i))
		val, closer, err := snap2.Get(k)
		if i%5 == 0 {
			if !errors.Is(err, ErrNotFound) {
				if closer != nil {
					_ = closer.Close()
				}
				t.Fatalf("snap2.Get(%s) err = %v, want ErrNotFound", k, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("snap2.Get(%s): %v", k, err)
		}
		got := string(val)
		if err := closer.Close(); err != nil {
			t.Fatalf("closer.Close: %v", err)
		}
		want := fmt.Sprintf("v40-%03d", i)
		if got != want {
			t.Fatalf("snap2.Get(%s) = %q, want %q", k, got, want)
		}
	}
}

func TestIteratorForwardReverseAndBounds(t *testing.T) {
	cfg := DefaultConfig(nil)
	cfg.CacheSizeBytes = 4 << 20
	cfg.MemTableSize = 4 << 20
	db, err := OpenMemory(cfg)
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer func() { _ = db.Close() }()

	// Write half before Flush and half after so iteration spans SSTable + memtable.
	b := db.NewBatch()
	for i := 0; i < 50; i++ {
		if err := b.Set([]byte(fmt.Sprintf("k%03d", i)), []byte(fmt.Sprintf("v%03d", i))); err != nil {
			t.Fatalf("Set: %v", err)
		}
	}
	if err := b.Commit(false); err != nil {
		t.Fatalf("Commit 1: %v", err)
	}
	if err := db.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	b.Reset()
	for i := 50; i < 100; i++ {
		if err := b.Set([]byte(fmt.Sprintf("k%03d", i)), []byte(fmt.Sprintf("v%03d", i))); err != nil {
			t.Fatalf("Set: %v", err)
		}
	}
	if err := b.Commit(false); err != nil {
		t.Fatalf("Commit 2: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Batch.Close: %v", err)
	}

	snap := db.NewSnapshot()
	defer func() { _ = snap.Close() }()

	checkBounds := func(name string, newIter func(lower, upper []byte) (*Iterator, error)) {
		t.Helper()

		// Bounded [k020, k050) forward and reverse, mutating caller slices immediately.
		lo := []byte("k020")
		hi := []byte("k050")
		it, err := newIter(lo, hi)
		if err != nil {
			t.Fatalf("%s NewIter: %v", name, err)
		}
		lo[3] = '9'
		hi[3] = '9'

		var fwd []string
		for ok := it.First(); ok; ok = it.Next() {
			if !it.Valid() {
				t.Fatalf("%s iterator not Valid during forward scan", name)
			}
			fwd = append(fwd, string(it.Key()))
		}
		if len(fwd) != 30 || fwd[0] != "k020" || fwd[29] != "k049" {
			t.Fatalf("%s forward scan len=%d first=%q last=%q", name, len(fwd), fwd[0], fwd[len(fwd)-1])
		}

		var rev []string
		for ok := it.Last(); ok; ok = it.Prev() {
			rev = append(rev, string(it.Key()))
		}
		if len(rev) != 30 || rev[0] != "k049" || rev[29] != "k020" {
			t.Fatalf("%s reverse scan len=%d first=%q last=%q", name, len(rev), rev[0], rev[len(rev)-1])
		}

		if !it.SeekGE([]byte("k035")) || string(it.Key()) != "k035" || string(it.Value()) != "v035" {
			t.Fatalf("%s SeekGE(k035) got (%q, %q)", name, it.Key(), it.Value())
		}
		if !it.SeekGE([]byte("k035a")) || string(it.Key()) != "k036" {
			t.Fatalf("%s SeekGE(k035a) got %q, want k036", name, it.Key())
		}
		if it.SeekGE([]byte("k050")) {
			t.Fatalf("%s SeekGE(k050) should be out of [k020,k050)", name)
		}
		if !it.SeekLT([]byte("k035")) || string(it.Key()) != "k034" {
			t.Fatalf("%s SeekLT(k035) got %q, want k034", name, it.Key())
		}
		if it.SeekLT([]byte("k020")) {
			t.Fatalf("%s SeekLT(k020) should be out of [k020,k050)", name)
		}
		if err := it.Error(); err != nil {
			t.Fatalf("%s Error: %v", name, err)
		}
		if err := it.Close(); err != nil {
			t.Fatalf("%s Close: %v", name, err)
		}

		// Empty bounds: lower == upper, lower > upper, and non-nil empty upper bound.
		for _, pair := range [][2][]byte{
			{[]byte("k030"), []byte("k030")},
			{[]byte("k040"), []byte("k030")},
			{nil, []byte{}},
		} {
			emptyIt, err := newIter(pair[0], pair[1])
			if err != nil {
				t.Fatalf("%s empty NewIter: %v", name, err)
			}
			if emptyIt.First() || emptyIt.Last() || emptyIt.SeekGE(pair[0]) || emptyIt.SeekLT(pair[0]) || emptyIt.Valid() {
				t.Fatalf("%s empty iterator yielded entry", name)
			}
			if err := emptyIt.Error(); err != nil {
				t.Fatalf("%s empty Error: %v", name, err)
			}
			if err := emptyIt.Close(); err != nil {
				t.Fatalf("%s empty Close: %v", name, err)
			}
		}
	}

	checkBounds("DB", db.NewIter)
	checkBounds("Snapshot", snap.NewIter)
}

func TestRaiseNoFileLimit(t *testing.T) {
	got, err := RaiseNoFileLimit(DefaultMaxOpenFiles)
	if err != nil {
		t.Fatalf("RaiseNoFileLimit(%d): %v", DefaultMaxOpenFiles, err)
	}
	if got == 0 {
		t.Fatal("RaiseNoFileLimit returned 0")
	}

	gotDefault, err := RaiseNoFileLimit(0)
	if err != nil {
		t.Fatalf("RaiseNoFileLimit(0): %v", err)
	}
	if gotDefault == 0 {
		t.Fatal("RaiseNoFileLimit(0) returned 0")
	}
}

func TestSharedCacheAcrossThreeDBs(t *testing.T) {
	baseDir := t.TempDir()
	shared := NewSharedCache(16 << 20)
	if shared.MaxSize() != 16<<20 {
		t.Fatalf("MaxSize = %d, want %d", shared.MaxSize(), 16<<20)
	}

	names := []string{"nom", "cache", "consensus"}
	dbs := make([]*DB, len(names))
	for i, name := range names {
		cfg := DefaultConfig(shared)
		cfg.MemTableSize = 4 << 20
		db, err := Open(filepath.Join(baseDir, name), cfg)
		if err != nil {
			t.Fatalf("Open(%s): %v", name, err)
		}
		dbs[i] = db

		b := db.NewBatch()
		for k := 0; k < 500; k++ {
			key := []byte(fmt.Sprintf("%s-%05d", name, k))
			val := bytes.Repeat([]byte{byte('a' + i)}, 128)
			if err := b.Set(key, val); err != nil {
				t.Fatalf("%s Set: %v", name, err)
			}
		}
		if err := b.Commit(false); err != nil {
			t.Fatalf("%s Commit: %v", name, err)
		}
		if err := b.Close(); err != nil {
			t.Fatalf("%s Batch.Close: %v", name, err)
		}
		if err := db.Flush(); err != nil {
			t.Fatalf("%s Flush: %v", name, err)
		}
	}

	// Perform repeated reads across all 3 DBs to populate and hit the shared cache.
	for pass := 0; pass < 3; pass++ {
		for i, name := range names {
			for k := 0; k < 100; k++ {
				key := []byte(fmt.Sprintf("%s-%05d", name, k))
				val, closer, err := dbs[i].Get(key)
				if err != nil {
					t.Fatalf("%s Get(%s): %v", name, key, err)
				}
				if len(val) != 128 || val[0] != byte('a'+i) {
					_ = closer.Close()
					t.Fatalf("%s Get(%s) corrupted value", name, key)
				}
				if err := closer.Close(); err != nil {
					t.Fatalf("%s closer.Close: %v", name, err)
				}
			}
		}
	}

	m := shared.Metrics()
	if m.Hits == 0 || m.Size == 0 || m.Count == 0 {
		t.Fatalf("expected non-zero shared cache activity across 3 DBs, got %+v", m)
	}

	// Close all 3 DBs before Unref(), then verify Unref() is idempotent and blocks new Opens.
	for i, db := range dbs {
		if err := db.Close(); err != nil {
			t.Fatalf("Close(%s): %v", names[i], err)
		}
	}
	shared.Unref()
	shared.Unref()

	if shared.MaxSize() != 0 || shared.Metrics() != (CacheMetrics{}) {
		t.Fatalf("unreferenced SharedCache still reporting metrics: max=%d metrics=%+v", shared.MaxSize(), shared.Metrics())
	}
	if _, err := OpenMemory(DefaultConfig(shared)); !errors.Is(err, ErrCacheClosed) {
		t.Fatalf("OpenMemory on unreferenced cache err = %v, want ErrCacheClosed", err)
	}
	if _, err := Open(filepath.Join(baseDir, "late"), DefaultConfig(shared)); !errors.Is(err, ErrCacheClosed) {
		t.Fatalf("Open on unreferenced cache err = %v, want ErrCacheClosed", err)
	}
}

func TestBloomFilterEffectiveness(t *testing.T) {
	shared := NewSharedCache(32 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 8 << 20
	db, err := Open(filepath.Join(t.TempDir(), "bloom"), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	const populated = 20000
	b := db.NewBatch()
	var key [32]byte
	var val [64]byte
	for i := 0; i < populated; i++ {
		makeBenchKey(&key, 0x01, uint64(i))
		binary.BigEndian.PutUint64(val[:8], uint64(i))
		if err := b.Set(key[:], val[:]); err != nil {
			t.Fatalf("Set: %v", err)
		}
	}
	if err := b.Commit(false); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Batch.Close: %v", err)
	}
	if err := db.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	snap := db.NewSnapshot()
	defer func() { _ = snap.Close() }()

	const probes = 2000
	for i := 0; i < probes; i++ {
		// Use domain 0x01 with disjoint indices so probes fall inside the flushed L0
		// SSTable's [min, max] key range and must consult the 10-bit Bloom filter.
		makeBenchKey(&key, 0x01, uint64(populated+100000+i))
		_, closer, err := snap.Get(key[:])
		if !errors.Is(err, ErrNotFound) {
			if closer != nil {
				_ = closer.Close()
			}
			t.Fatalf("probe %d err = %v, want ErrNotFound", i, err)
		}
	}

	fm := db.Metrics().Filter
	// A 10-bit split-block Bloom filter has ~0.8% FPR (>99% filter hit rate).
	if fm.Hits < probes*95/100 {
		t.Fatalf("Bloom filter hits = %d / %d (misses=%d), want >= 95%%", fm.Hits, probes, fm.Misses)
	}
}

func makeBenchKey(dst *[32]byte, domain byte, idx uint64) {
	dst[0] = domain
	// SplitMix64 mixing so keys spread uniformly across SSTable blocks while
	// preserving strictly disjoint domain prefixes (0x01 present, 0x02 absent).
	x := idx + 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	x ^= x >> 31
	binary.BigEndian.PutUint64(dst[1:9], x)
	binary.BigEndian.PutUint64(dst[9:17], x^0xa5a5a5a55a5a5a5a)
	binary.BigEndian.PutUint64(dst[17:25], idx)
	for i := 0; i < 7; i++ {
		dst[25+i] = byte((^x) >> (i * 8))
	}
}

func BenchmarkSnapshotGet1(b *testing.B) {
	benchmarkSnapshotGet(b, 1)
}

func BenchmarkConcurrentSnapshotGet16(b *testing.B) {
	benchmarkSnapshotGet(b, 16)
}

func benchmarkSnapshotGet(b *testing.B, workers int) {
	shared := NewSharedCache(64 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	// Keep 16 non-overlapping flushed SSTables in L0 sublevel 0 so concurrent reader
	// goroutines exercise distinct FileCache and Clock-PRO cache shards.
	cfg.L0CompactionThreshold = 32
	cfg.L0StopWritesThreshold = 64
	db, err := Open(filepath.Join(b.TempDir(), "snap"), cfg)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	const (
		shards   = 16
		perShard = 1024
		numKeys  = shards * perShard
	)
	keys := make([][32]byte, numKeys)
	val := bytes.Repeat([]byte{0x5a}, 128)

	wb := db.NewBatch()
	for s := 0; s < shards; s++ {
		wb.Reset()
		for i := 0; i < perShard; i++ {
			idx := s*perShard + i
			makeBenchKey(&keys[idx], byte(s), uint64(i))
			if err := wb.Set(keys[idx][:], val); err != nil {
				b.Fatalf("Set: %v", err)
			}
		}
		if err := wb.Commit(false); err != nil {
			b.Fatalf("Commit: %v", err)
		}
		if err := db.Flush(); err != nil {
			b.Fatalf("Flush shard %d: %v", s, err)
		}
	}
	if err := wb.Close(); err != nil {
		b.Fatalf("Batch.Close: %v", err)
	}

	snap := db.NewSnapshot()
	defer func() { _ = snap.Close() }()

	// Warm the shared Clock-PRO block cache before timing steady-state snapshot reads.
	for i := 0; i < numKeys; i++ {
		_, closer, err := snap.Get(keys[i][:])
		if err != nil {
			b.Fatalf("warm Get: %v", err)
		}
		if err := closer.Close(); err != nil {
			b.Fatalf("warm Close: %v", err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()

	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	base := b.N / workers
	rem := b.N % workers

	for w := 0; w < workers; w++ {
		iters := base
		if w < rem {
			iters++
		}
		if iters == 0 {
			continue
		}
		wg.Add(1)
		go func(id, n int) {
			defer wg.Done()
			mask := numKeys - 1
			offset := id * perShard
			for i := 0; i < n; i++ {
				v, closer, err := snap.Get(keys[(offset+i)&mask][:])
				if err != nil {
					errCh <- err
					return
				}
				if len(v) != 128 {
					_ = closer.Close()
					errCh <- fmt.Errorf("unexpected value len %d", len(v))
					return
				}
				if err := closer.Close(); err != nil {
					errCh <- err
					return
				}
			}
		}(w, iters)
	}
	wg.Wait()
	b.StopTimer()
	close(errCh)
	for err := range errCh {
		b.Fatal(err)
	}
}

func BenchmarkNegativeBloomLookup(b *testing.B) {
	shared := NewSharedCache(64 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	db, err := Open(filepath.Join(b.TempDir(), "negbloom"), cfg)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	const numKeys = 50000
	wb := db.NewBatch()
	var k [32]byte
	var v [64]byte
	for i := 0; i < numKeys; i++ {
		makeBenchKey(&k, 0x01, uint64(i))
		binary.BigEndian.PutUint64(v[:8], uint64(i))
		if err := wb.Set(k[:], v[:]); err != nil {
			b.Fatalf("Set: %v", err)
		}
	}
	if err := wb.Commit(false); err != nil {
		b.Fatalf("Commit: %v", err)
	}
	if err := wb.Close(); err != nil {
		b.Fatalf("Batch.Close: %v", err)
	}
	if err := db.Flush(); err != nil {
		b.Fatalf("Flush: %v", err)
	}

	snap := db.NewSnapshot()
	defer func() { _ = snap.Close() }()

	// Precompute missing keys within the same key-range envelope (domain 0x01)
	// so Pebble must consult the flushed SSTable's 10-bit Bloom filter rather than
	// short-circuiting on table min/max bounds alone.
	const numProbes = 4096
	missing := make([][32]byte, numProbes)
	for i := 0; i < numProbes; i++ {
		makeBenchKey(&missing[i], 0x01, uint64(numKeys+100000+i))
	}

	// Warm index & Bloom filter blocks into the shared cache.
	for i := 0; i < 64; i++ {
		_, closer, err := snap.Get(missing[i][:])
		if !errors.Is(err, ErrNotFound) {
			if closer != nil {
				_ = closer.Close()
			}
			b.Fatalf("warm negative Get: %v", err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, closer, err := snap.Get(missing[i&(numProbes-1)][:])
		if err != ErrNotFound {
			if closer != nil {
				_ = closer.Close()
			}
			b.Fatalf("negative lookup returned err = %v, want ErrNotFound", err)
		}
	}
	b.StopTimer()
	fm := db.Metrics().Filter
	if fm.Hits == 0 {
		b.Fatalf("expected non-zero Bloom filter hits during BenchmarkNegativeBloomLookup, got %+v", fm)
	}
}

func TestNoopLoggerAndFuncLoggerFailClosed(t *testing.T) {
	t.Parallel()

	// 1. noopLogger.Fatalf must panic fail-closed instead of returning normally.
	noopLogger{}.Infof("ignored %d", 1)
	noopLogger{}.Errorf("ignored %d", 2)
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("noopLogger.Fatalf returned normally instead of panicking")
			}
			if got, want := fmt.Sprint(r), "pebble fatal: wal corrupt seq=42"; got != want {
				t.Fatalf("noopLogger.Fatalf panic = %q, want %q", got, want)
			}
		}()
		noopLogger{}.Fatalf("wal corrupt seq=%d", 42)
	}()

	// 2. FuncLogger routes Infof/Errorf and panics fail-closed on Fatalf even when
	// Fatal is nil (after invoking Error hook) or when Fatal returns normally.
	var infoLog, errLog, fatalLog string
	fl := FuncLogger{
		Info:  func(format string, args ...interface{}) { infoLog = fmt.Sprintf(format, args...) },
		Error: func(format string, args ...interface{}) { errLog = fmt.Sprintf(format, args...) },
	}
	fl.Infof("compacted %s", "L0")
	fl.Errorf("checksum %d", 7)
	if infoLog != "compacted L0" || errLog != "checksum 7" {
		t.Fatalf("FuncLogger Infof/Errorf = (%q, %q)", infoLog, errLog)
	}

	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("FuncLogger.Fatalf with nil Fatal returned normally")
			}
			if got, want := fmt.Sprint(r), "pebble fatal: manifest err=9"; got != want {
				t.Fatalf("FuncLogger.Fatalf panic = %q, want %q", got, want)
			}
		}()
		fl.Fatalf("manifest err=%d", 9)
	}()
	if errLog != "manifest err=9" {
		t.Fatalf("expected Error hook called when Fatal is nil, got %q", errLog)
	}

	fl.Fatal = func(format string, args ...interface{}) { fatalLog = fmt.Sprintf(format, args...) }
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("FuncLogger.Fatalf with non-panicking Fatal hook returned normally")
			}
			if got, want := fmt.Sprint(r), "pebble fatal: disk io=5"; got != want {
				t.Fatalf("FuncLogger.Fatalf panic = %q, want %q", got, want)
			}
		}()
		fl.Fatalf("disk io=%d", 5)
	}()
	if fatalLog != "disk io=5" {
		t.Fatalf("expected Fatal hook called before panic, got %q", fatalLog)
	}
}
