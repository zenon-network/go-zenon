package pebble

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func makeIntegrationHash(tag byte, height uint64) types.Hash {
	var h types.Hash
	h[0] = tag
	binary.BigEndian.PutUint64(h[1:9], height)
	binary.BigEndian.PutUint64(h[24:32], ^height)
	return h
}

func dumpRawPrefix(t *testing.T, db *DB, prefix []byte) map[string][]byte {
	t.Helper()
	upper := storage.PrefixUpperBound(prefix)
	it, err := db.NewIter(prefix, upper)
	if err != nil {
		t.Fatalf("NewIter(%x): %v", prefix, err)
	}
	out := make(map[string][]byte)
	for ok := it.First(); ok; ok = it.Next() {
		k := string(it.Key())
		v := append([]byte{}, it.Value()...)
		out[k] = v
	}
	if err := it.Error(); err != nil {
		_ = it.Close()
		t.Fatalf("Iterator(%x).Error: %v", prefix, err)
	}
	if err := it.Close(); err != nil {
		t.Fatalf("Iterator(%x).Close: %v", prefix, err)
	}
	return out
}

func TestKVEngineAdapterErrorTranslationAndNilSafety(t *testing.T) {
	if AsKVEngine(nil) != nil {
		t.Fatal("AsKVEngine(nil) must return nil")
	}
	var nilDB *DB
	if nilDB.AsKVEngine() != nil {
		t.Fatal("(*DB)(nil).AsKVEngine() must return nil")
	}

	// Nil adapter receivers must return storage.ErrClosed / false / nil without panicking.
	var nilEng *kvEngineAdapter
	var nilSnap *kvSnapshotAdapter
	var nilBatch *kvBatchAdapter
	var nilIter *kvIteratorAdapter
	if _, _, err := nilEng.Get([]byte("k")); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("nilEng.Get err = %v, want storage.ErrClosed", err)
	}
	if _, err := nilEng.NewIter(nil, nil); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("nilEng.NewIter err = %v, want storage.ErrClosed", err)
	}
	if !errors.Is(nilEng.Flush(), storage.ErrClosed) || !errors.Is(nilEng.Compact(nil, nil), storage.ErrClosed) || nilEng.Close() != nil {
		t.Fatal("nilEng lifecycle methods behaved unexpectedly")
	}
	if _, _, err := nilSnap.Get([]byte("k")); !errors.Is(err, storage.ErrClosed) || nilSnap.Close() != nil {
		t.Fatal("nilSnap behaved unexpectedly")
	}
	if !errors.Is(nilBatch.Set([]byte("k"), []byte("v")), storage.ErrClosed) ||
		!errors.Is(nilBatch.Delete([]byte("k")), storage.ErrClosed) ||
		!errors.Is(nilBatch.DeleteRange([]byte("a"), []byte("z")), storage.ErrClosed) ||
		!errors.Is(nilBatch.Commit(false), storage.ErrClosed) ||
		nilBatch.Count() != 0 || nilBatch.Close() != nil {
		t.Fatal("nilBatch behaved unexpectedly")
	}
	nilBatch.Reset()
	if nilIter.First() || nilIter.Last() || nilIter.Next() || nilIter.Prev() ||
		nilIter.SeekGE([]byte("a")) || nilIter.SeekLT([]byte("z")) || nilIter.Valid() ||
		nilIter.Key() != nil || nilIter.Value() != nil || nilIter.Error() != nil || nilIter.Close() != nil {
		t.Fatal("nilIter behaved unexpectedly")
	}

	cfg := DefaultConfig(nil)
	cfg.CacheSizeBytes = 4 << 20
	cfg.MemTableSize = 4 << 20
	db, err := OpenMemory(cfg)
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	eng := db.AsKVEngine()

	// Missing key translates pebble.ErrNotFound -> storage.ErrNotFound.
	if _, _, err := eng.Get([]byte("absent")); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("eng.Get(absent) err = %v, want storage.ErrNotFound", err)
	}

	b := eng.NewBatch()
	if err := b.Set([]byte("k1"), []byte("v1")); err != nil {
		t.Fatalf("Batch.Set: %v", err)
	}
	b.Reset()
	if b.Count() != 0 {
		t.Fatalf("Count after Reset = %d, want 0", b.Count())
	}
	for i := 0; i < 10; i++ {
		if err := b.Set([]byte(fmt.Sprintf("k%02d", i)), []byte(fmt.Sprintf("v%02d", i))); err != nil {
			t.Fatalf("Batch.Set %d: %v", i, err)
		}
	}
	if err := b.Delete([]byte("k02")); err != nil {
		t.Fatalf("Batch.Delete: %v", err)
	}
	if err := b.DeleteRange([]byte("k05"), []byte("k08")); err != nil {
		t.Fatalf("Batch.DeleteRange: %v", err)
	}
	if err := b.Commit(false); err != nil {
		t.Fatalf("Batch.Commit: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Batch.Close: %v", err)
	}
	if !errors.Is(b.Set([]byte("x"), []byte("y")), storage.ErrClosed) {
		t.Fatal("closed Batch.Set did not return storage.ErrClosed")
	}

	if err := eng.Flush(); err != nil {
		t.Fatalf("eng.Flush: %v", err)
	}
	if err := eng.Compact(nil, nil); err != nil {
		t.Fatalf("eng.Compact: %v", err)
	}

	snap := eng.NewSnapshot()
	if _, _, err := snap.Get([]byte("k02")); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("snap.Get(deleted) err = %v, want storage.ErrNotFound", err)
	}
	val, closer, err := snap.Get([]byte("k03"))
	if err != nil {
		t.Fatalf("snap.Get(k03): %v", err)
	}
	if string(val) != "v03" {
		_ = closer.Close()
		t.Fatalf("snap.Get(k03) = %q, want v03", val)
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("closer.Close: %v", err)
	}

	it, err := snap.NewIter([]byte("k00"), []byte("k10"))
	if err != nil {
		t.Fatalf("snap.NewIter: %v", err)
	}
	var got []string
	for ok := it.First(); ok; ok = it.Next() {
		got = append(got, string(it.Key()))
	}
	if len(got) != 6 || got[0] != "k00" || got[len(got)-1] != "k09" {
		_ = it.Close()
		t.Fatalf("forward keys = %v, want 6 surviving keys", got)
	}
	if !it.SeekGE([]byte("k04")) || string(it.Key()) != "k04" || !it.SeekLT([]byte("k09")) || string(it.Key()) != "k08" {
		_ = it.Close()
		t.Fatal("adapter iterator SeekGE/SeekLT mismatch")
	}
	if !it.Last() || string(it.Key()) != "k09" || !it.Prev() || string(it.Key()) != "k08" || !it.Valid() {
		_ = it.Close()
		t.Fatal("adapter iterator Last/Prev mismatch")
	}
	if err := it.Error(); err != nil {
		_ = it.Close()
		t.Fatalf("it.Error: %v", err)
	}
	if err := it.Close(); err != nil {
		t.Fatalf("it.Close: %v", err)
	}

	if err := snap.Close(); err != nil {
		t.Fatalf("snap.Close: %v", err)
	}
	if _, _, err := snap.Get([]byte("k03")); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("closed snap.Get err = %v, want storage.ErrClosed", err)
	}
	if _, err := snap.NewIter(nil, nil); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("closed snap.NewIter err = %v, want storage.ErrClosed", err)
	}

	if err := eng.Close(); err != nil {
		t.Fatalf("eng.Close: %v", err)
	}
	if _, _, err := eng.Get([]byte("k03")); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("closed eng.Get err = %v, want storage.ErrClosed", err)
	}
	if _, err := eng.NewIter(nil, nil); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("closed eng.NewIter err = %v, want storage.ErrClosed", err)
	}
	if !errors.Is(eng.Flush(), storage.ErrClosed) || !errors.Is(eng.Compact(nil, nil), storage.ErrClosed) {
		t.Fatal("closed eng.Flush/Compact did not return storage.ErrClosed")
	}
	closedSnap := eng.NewSnapshot()
	if _, _, err := closedSnap.Get([]byte("k03")); !errors.Is(err, storage.ErrClosed) {
		t.Fatalf("snapshot from closed eng err = %v, want storage.ErrClosed", err)
	}
	_ = closedSnap.Close()
	closedBatch := eng.NewBatch()
	if !errors.Is(closedBatch.Commit(false), storage.ErrClosed) {
		t.Fatal("batch from closed eng did not return storage.ErrClosed")
	}
	_ = closedBatch.Close()
}

func TestPebbleVersionedStoreAddPopCrashReopenAndPhysicalDelete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nom")
	shared := NewSharedCache(16 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	hot := storage.NewHotStateCache(4 << 20)
	opts := storage.DefaultVersionedOptions()
	opts.HotCache = hot
	opts.SyncWrites = true

	store, err := storage.NewVersionedStore(db.AsKVEngine(), opts)
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewVersionedStore: %v", err)
	}

	// Track expected logical frontier state at every height 1..12 for verification.
	expectedByHeight := make([]map[string]string, 13)
	expectedByHeight[0] = make(map[string]string)

	for h := uint64(1); h <= 12; h++ {
		view := store.AcquireView()
		ov := storage.NewFlatOverlay(view, hot, nil)

		// Exercise FlatOverlay Save/Reset/Done undo log: speculative mutations must not leak.
		ov.Save()
		ov.Put([]byte("speculative-tx-key"), []byte("must-rewind"))
		ov.Delete([]byte("acct/00"))
		ov.Reset()

		ov.Save()
		nextState := make(map[string]string, len(expectedByHeight[h-1]))
		for k, v := range expectedByHeight[h-1] {
			nextState[k] = v
		}

		// Populate and update keys across heights 1..12; physically delete acct/00..07 at heights 8..12.
		for i := 0; i < 16; i++ {
			if (i+int(h))%3 == 0 || h == 1 {
				k := fmt.Sprintf("acct/%02d", i)
				v := fmt.Sprintf("bal-h%02d-i%02d", h, i)
				ov.Put([]byte(k), []byte(v))
				nextState[k] = v
			}
		}
		if h >= 8 {
			delIdx := int(h - 8)
			for _, idx := range []int{delIdx, delIdx + 3} {
				if idx < 8 {
					k := fmt.Sprintf("acct/%02d", idx)
					ov.Delete([]byte(k))
					delete(nextState, k)
				}
			}
		}
		// Add height-unique key so rollback verifies deletion of newly created keys too.
		hk := fmt.Sprintf("only-h%02d", h)
		hv := fmt.Sprintf("created-%02d", h)
		ov.Put([]byte(hk), []byte(hv))
		nextState[hk] = hv
		ov.Done()

		patch := ov.Changes()
		view.Release()

		if err := store.Add(h, makeIntegrationHash('N', h), patch); err != nil {
			t.Fatalf("Add(h=%d): %v", h, err)
		}
		expectedByHeight[h] = nextState
	}

	// Flush + Compact on-disk Pebble DB and inspect raw [0x55] frontier keyspace directly.
	if err := db.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := db.Compact(nil, nil); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	rawFrontier := dumpRawPrefix(t, db, []byte{storage.PrefixFrontier})
	for i := 0; i < 8; i++ {
		logical := fmt.Sprintf("acct/%02d", i)
		_, stillExpected := expectedByHeight[12][logical]
		_, physicallyPresent := rawFrontier[string(append([]byte{storage.PrefixFrontier}, logical...))]
		if !stillExpected && physicallyPresent {
			t.Fatalf("deleted key %q still physically present in Pebble [0x55] after FullDelete+Compact", logical)
		}
	}
	if len(rawFrontier) != len(expectedByHeight[12]) {
		t.Fatalf("raw Pebble [0x55] count = %d, want %d (native physical deletes must reclaim tombstones)",
			len(rawFrontier), len(expectedByHeight[12]))
	}

	verifyFrontier := func(s *storage.VersionedStore, hc *storage.HotStateCache, wantHeight uint64) {
		t.Helper()
		wantHH := types.HashHeight{Hash: makeIntegrationHash('N', wantHeight), Height: wantHeight}
		if gotHH := s.Frontier(); gotHH != wantHH {
			t.Fatalf("Frontier() = %+v, want %+v", gotHH, wantHH)
		}
		view := s.AcquireView()
		defer view.Release()

		wantMap := expectedByHeight[wantHeight]
		for i := 0; i < 16; i++ {
			k := fmt.Sprintf("acct/%02d", i)
			gotVal, ok, err := view.GetBytes([]byte(k))
			if err != nil {
				t.Fatalf("view.GetBytes(%s): %v", k, err)
			}
			wantVal, wantOK := wantMap[k]
			if ok != wantOK || (wantOK && string(gotVal) != wantVal) {
				t.Fatalf("height %d key %s: view got (%q, %v), want (%q, %v)", wantHeight, k, gotVal, ok, wantVal, wantOK)
			}
			if hc != nil {
				if hcVal, hcOK := hc.Get([]byte(k)); hcOK {
					if !wantOK || string(hcVal) != wantVal {
						t.Fatalf("height %d key %s: stale HotStateCache hit (%q), want (%q, %v)", wantHeight, k, hcVal, wantVal, wantOK)
					}
				}
			}
		}
		for h := uint64(1); h <= 12; h++ {
			k := fmt.Sprintf("only-h%02d", h)
			gotVal, ok, err := view.GetBytes([]byte(k))
			if err != nil {
				t.Fatalf("view.GetBytes(%s): %v", k, err)
			}
			wantVal, wantOK := wantMap[k]
			if ok != wantOK || (wantOK && string(gotVal) != wantVal) {
				t.Fatalf("height %d key %s: view got (%q, %v), want (%q, %v)", wantHeight, k, gotVal, ok, wantVal, wantOK)
			}
			if hc != nil && !wantOK {
				if hcVal, hcOK := hc.Get([]byte(k)); hcOK {
					t.Fatalf("height %d key %s: stale HotStateCache hit (%q) for rolled-back key", wantHeight, k, hcVal)
				}
			}
		}
	}

	verifyFrontier(store, hot, 12)

	// Pop 12 -> 11 -> 10 via Pop(), then PopTo(7), checking both FrontierView and HotStateCache.
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop 12->11: %v", err)
	}
	verifyFrontier(store, hot, 11)
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop 11->10: %v", err)
	}
	verifyFrontier(store, hot, 10)
	if err := store.PopTo(7); err != nil {
		t.Fatalf("PopTo(7): %v", err)
	}
	verifyFrontier(store, hot, 7)

	// Close store and DB, then simulate crash reopen from on-disk Pebble state.
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	reopenedDB, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("Reopen Pebble: %v", err)
	}
	reopenedHot := storage.NewHotStateCache(4 << 20)
	reopenedOpts := storage.DefaultVersionedOptions()
	reopenedOpts.HotCache = reopenedHot
	reopenedStore, err := storage.NewVersionedStore(reopenedDB.AsKVEngine(), reopenedOpts)
	if err != nil {
		_ = reopenedDB.Close()
		t.Fatalf("Reopen VersionedStore: %v", err)
	}

	verifyFrontier(reopenedStore, reopenedHot, 7)
	// Forward patches for 1..7 must survive restart; 8..12 must be gone.
	if _, err := reopenedStore.GetForwardPatch(7); err != nil {
		t.Fatalf("GetForwardPatch(7) after reopen: %v", err)
	}
	if _, err := reopenedStore.GetForwardPatch(8); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("GetForwardPatch(8) after reopen err = %v, want storage.ErrNotFound", err)
	}

	// Verify FinalityWatermark and post-reopen Pop(7 -> 6).
	reopenedStore.SetFinalizedHeight(5)
	if err := reopenedStore.PopTo(4); !errors.Is(err, storage.ErrBelowFinalizedHeight) {
		t.Fatalf("PopTo(4) below finalized 5 err = %v, want ErrBelowFinalizedHeight", err)
	}
	if err := reopenedStore.Pop(); err != nil {
		t.Fatalf("post-reopen Pop 7->6: %v", err)
	}
	verifyFrontier(reopenedStore, reopenedHot, 6)

	if err := reopenedStore.Close(); err != nil {
		t.Fatalf("reopenedStore.Close: %v", err)
	}
	if err := reopenedDB.Close(); err != nil {
		t.Fatalf("reopenedDB.Close: %v", err)
	}
}

func TestPebbleVersionedStorePreserveEmptyValuesFlushCompactReopenPop(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	shared := NewSharedCache(8 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	openStore := func(target *DB) (*storage.VersionedStore, *storage.HotStateCache) {
		t.Helper()
		hc := storage.NewHotStateCache(2 << 20)
		s, err := storage.NewVersionedStore(target.AsKVEngine(), storage.VersionedOptions{
			FullDelete:          true,
			PreserveEmptyValues: true,
			StoreForwardPatches: true,
			SyncWrites:          true,
			HotCache:            hc,
		})
		if err != nil {
			t.Fatalf("NewVersionedStore: %v", err)
		}
		return s, hc
	}

	store, _ := openStore(db)

	// Height 1: live non-empty value and live empty-slice value.
	p1 := storage.NewPatch()
	p1.Put([]byte("bal/alice"), []byte("1000"))
	p1.Put([]byte("empty/init"), []byte{})
	if err := store.Add(1, makeIntegrationHash('C', 1), p1); err != nil {
		t.Fatalf("Add 1: %v", err)
	}

	// Height 2: overwrite alice with empty-slice zero-balance marker; physically delete empty/init.
	p2 := storage.NewPatch()
	p2.Put([]byte("bal/alice"), []byte{})
	p2.Delete([]byte("empty/init"))
	if err := store.Add(2, makeIntegrationHash('C', 2), p2); err != nil {
		t.Fatalf("Add 2: %v", err)
	}

	// Height 3: add bob; physically delete alice after its empty marker.
	p3 := storage.NewPatch()
	p3.Put([]byte("bal/bob"), []byte("500"))
	p3.Delete([]byte("bal/alice"))
	if err := store.Add(3, makeIntegrationHash('C', 3), p3); err != nil {
		t.Fatalf("Add 3: %v", err)
	}

	if err := db.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := db.Compact(nil, nil); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	// Verify physical Pebble [0x55] contains ONLY bal/bob with leading 0x01 live tag.
	raw := dumpRawPrefix(t, db, []byte{storage.PrefixFrontier})
	if len(raw) != 1 {
		t.Fatalf("raw Pebble [0x55] len = %d, want 1", len(raw))
	}
	if got := raw[string(append([]byte{storage.PrefixFrontier}, "bal/bob"...))]; !bytes.Equal(got, append([]byte{0x01}, "500"...)) {
		t.Fatalf("raw Pebble bal/bob = %x, want 01||500", got)
	}

	// Reopen at height 3.
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	db, err = Open(dir, cfg)
	if err != nil {
		t.Fatalf("Reopen height 3: %v", err)
	}
	store, hot := openStore(db)

	assertPresent := func(s *storage.VersionedStore, hc *storage.HotStateCache, key string, want []byte) {
		t.Helper()
		view := s.AcquireView()
		defer view.Release()
		rawVal, closer, err := view.Get([]byte(key))
		if err != nil {
			t.Fatalf("view.Get(%s): %v", key, err)
		}
		got := append([]byte{}, rawVal...)
		if closeErr := closer.Close(); closeErr != nil {
			t.Fatalf("closer.Close(%s): %v", key, closeErr)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("view.Get(%s) = %x, want %x", key, got, want)
		}
		if hc != nil {
			if hcVal, ok := hc.Get([]byte(key)); ok && !bytes.Equal(hcVal, want) {
				t.Fatalf("HotCache(%s) = %x, want %x", key, hcVal, want)
			}
		}
	}
	assertAbsent := func(s *storage.VersionedStore, hc *storage.HotStateCache, key string) {
		t.Helper()
		view := s.AcquireView()
		defer view.Release()
		_, closer, err := view.Get([]byte(key))
		if !errors.Is(err, storage.ErrNotFound) {
			if closer != nil {
				_ = closer.Close()
			}
			t.Fatalf("view.Get(%s) err = %v, want storage.ErrNotFound", key, err)
		}
		if hc != nil {
			if hcVal, ok := hc.Get([]byte(key)); ok {
				t.Fatalf("HotCache(%s) returned stale value %x for absent key", key, hcVal)
			}
		}
	}

	assertAbsent(store, hot, "bal/alice")
	assertAbsent(store, hot, "empty/init")
	assertPresent(store, hot, "bal/bob", []byte("500"))

	// Pop 3 -> 2: bal/alice MUST reappear as a PRESENT 0-byte live empty slice (not ErrNotFound).
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop 3->2: %v", err)
	}
	assertPresent(store, hot, "bal/alice", []byte{})
	assertAbsent(store, hot, "bal/bob")
	assertAbsent(store, hot, "empty/init")

	// Flush + Compact + Reopen at height 2 and verify empty slice survives SSTable persistence and iteration.
	if err := db.Flush(); err != nil {
		t.Fatalf("Flush h2: %v", err)
	}
	if err := db.Compact(nil, nil); err != nil {
		t.Fatalf("Compact h2: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close h2: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close h2: %v", err)
	}

	db, err = Open(dir, cfg)
	if err != nil {
		t.Fatalf("Reopen height 2: %v", err)
	}
	store, hot = openStore(db)
	assertPresent(store, hot, "bal/alice", []byte{})

	// Verify FrontierView.NewIter also yields the present 0-byte empty slice cleanly.
	view := store.AcquireView()
	it, err := view.NewPrefixIter([]byte("bal/"))
	if err != nil {
		view.Release()
		t.Fatalf("NewPrefixIter: %v", err)
	}
	if !it.First() || string(it.Key()) != "bal/alice" || len(it.Value()) != 0 || it.Next() {
		_ = it.Close()
		view.Release()
		t.Fatal("FrontierView.NewPrefixIter did not yield solely bal/alice with empty value")
	}
	if err := it.Close(); err != nil {
		view.Release()
		t.Fatalf("it.Close: %v", err)
	}
	view.Release()

	// Pop 2 -> 1: bal/alice -> "1000" and empty/init -> present empty slice [].
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop 2->1: %v", err)
	}
	assertPresent(store, hot, "bal/alice", []byte("1000"))
	assertPresent(store, hot, "empty/init", []byte{})
	assertAbsent(store, hot, "bal/bob")

	if err := store.Close(); err != nil {
		t.Fatalf("final store.Close: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("final db.Close: %v", err)
	}
}

func TestPebbleBatchCommitter256BitIdentical(t *testing.T) {
	baseDir := t.TempDir()
	shared := NewSharedCache(16 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20

	dbSeq, err := Open(filepath.Join(baseDir, "seq"), cfg)
	if err != nil {
		t.Fatalf("Open seq: %v", err)
	}
	defer func() { _ = dbSeq.Close() }()

	dbBatch, err := Open(filepath.Join(baseDir, "batch"), cfg)
	if err != nil {
		t.Fatalf("Open batch: %v", err)
	}
	defer func() { _ = dbBatch.Close() }()

	hotSeq := storage.NewHotStateCache(4 << 20)
	hotBatch := storage.NewHotStateCache(4 << 20)

	optsSeq := storage.DefaultVersionedOptions()
	optsSeq.HotCache = hotSeq
	storeSeq, err := storage.NewVersionedStore(dbSeq.AsKVEngine(), optsSeq)
	if err != nil {
		t.Fatalf("NewVersionedStore seq: %v", err)
	}
	defer func() { _ = storeSeq.Close() }()

	optsBatch := storage.DefaultVersionedOptions()
	optsBatch.HotCache = hotBatch
	storeBatch, err := storage.NewVersionedStore(dbBatch.AsKVEngine(), optsBatch)
	if err != nil {
		t.Fatalf("NewVersionedStore batch: %v", err)
	}
	defer func() { _ = storeBatch.Close() }()

	bc, err := storeBatch.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter: %v", err)
	}

	const totalHeights = 256
	const keySpace = 64

	// Deterministic pseudo-random workload across 256 heights exercising puts, overwrites,
	// deletes, re-inserts after deletes, and empty-vs-non-empty payloads.
	var prng uint64 = 0x5a3639123456789a
	nextRand := func() uint64 {
		prng ^= prng << 13
		prng ^= prng >> 7
		prng ^= prng << 17
		return prng
	}

	for h := uint64(1); h <= totalHeights; h++ {
		p := storage.NewPatch()
		ops := int(nextRand()%12) + 4
		for j := 0; j < ops; j++ {
			kIdx := nextRand() % keySpace
			key := []byte(fmt.Sprintf("state/%03d", kIdx))
			action := nextRand() % 5
			if action == 0 {
				p.Delete(key)
			} else {
				val := []byte(fmt.Sprintf("h%03d-r%x", h, nextRand()&0xffff))
				p.Put(key, val)
			}
		}
		hash := makeIntegrationHash('B', h)

		if err := storeSeq.Add(h, hash, p); err != nil {
			bc.Abort()
			t.Fatalf("storeSeq.Add(%d): %v", h, err)
		}
		if err := bc.Stage(h, hash, p); err != nil {
			bc.Abort()
			t.Fatalf("bc.Stage(%d): %v", h, err)
		}
	}

	if err := bc.Commit(); err != nil {
		t.Fatalf("bc.Commit: %v", err)
	}

	if err := dbSeq.Flush(); err != nil {
		t.Fatalf("dbSeq.Flush: %v", err)
	}
	if err := dbBatch.Flush(); err != nil {
		t.Fatalf("dbBatch.Flush: %v", err)
	}

	// Compare every raw physical key-value in [0x55], [0x66], [0x77], and [0x6d] byte-for-byte.
	compareRawPrefix := func(label string, prefix byte) {
		t.Helper()
		mSeq := dumpRawPrefix(t, dbSeq, []byte{prefix})
		mBatch := dumpRawPrefix(t, dbBatch, []byte{prefix})
		if len(mSeq) != len(mBatch) {
			t.Fatalf("prefix %s (0x%02x) count mismatch: seq=%d batch=%d", label, prefix, len(mSeq), len(mBatch))
		}
		for k, vSeq := range mSeq {
			vBatch, ok := mBatch[k]
			if !ok {
				t.Fatalf("prefix %s missing key %x in batch DB", label, []byte(k))
			}
			if !bytes.Equal(vSeq, vBatch) {
				t.Fatalf("prefix %s key %x value mismatch: seq=%x batch=%x", label, []byte(k), vSeq, vBatch)
			}
		}
	}

	compareRawPrefix("frontier", storage.PrefixFrontier)
	compareRawPrefix("patch", storage.PrefixPatch)
	compareRawPrefix("rollback", storage.PrefixRollback)
	compareRawPrefix("metadata", storage.PrefixMetadata)

	// Verify HotStateCache contents match across all 64 keys.
	for i := 0; i < keySpace; i++ {
		k := []byte(fmt.Sprintf("state/%03d", i))
		v1, ok1 := hotSeq.Get(k)
		v2, ok2 := hotBatch.Get(k)
		if ok1 != ok2 || !bytes.Equal(v1, v2) {
			t.Fatalf("HotStateCache mismatch for %s: seq=(%x,%v) batch=(%x,%v)", k, v1, ok1, v2, ok2)
		}
	}

	// Verify rolling both stores back from 256 -> 200 stays byte-for-byte identical.
	if err := storeSeq.PopTo(200); err != nil {
		t.Fatalf("storeSeq.PopTo(200): %v", err)
	}
	if err := storeBatch.PopTo(200); err != nil {
		t.Fatalf("storeBatch.PopTo(200): %v", err)
	}
	compareRawPrefix("frontier-after-pop200", storage.PrefixFrontier)
	compareRawPrefix("patch-after-pop200", storage.PrefixPatch)
	compareRawPrefix("rollback-after-pop200", storage.PrefixRollback)
	compareRawPrefix("metadata-after-pop200", storage.PrefixMetadata)
}

func TestPebbleVersionedStoreConcurrentReaders16AndFlushCompact(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "concurrent")
	shared := NewSharedCache(16 << 20)
	defer shared.Unref()

	cfg := DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20
	db, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	hot := storage.NewHotStateCache(4 << 20)
	opts := storage.DefaultVersionedOptions()
	opts.HotCache = hot
	store, err := storage.NewVersionedStore(db.AsKVEngine(), opts)
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewVersionedStore: %v", err)
	}

	const numKeys = 32
	buildHeightPatch := func(h uint64, branch byte) *storage.Patch {
		p := storage.NewPatch()
		for i := 0; i < numKeys; i++ {
			k := []byte(fmt.Sprintf("k%02d", i))
			v := []byte(fmt.Sprintf("h%03d-b%c-i%02d", h, branch, i))
			p.Put(k, v)
		}
		return p
	}

	// Seed height 1 before starting concurrent readers.
	if err := store.Add(1, makeIntegrationHash('A', 1), buildHeightPatch(1, 'A')); err != nil {
		t.Fatalf("seed Add 1: %v", err)
	}

	var writerDone atomic.Bool
	var wg sync.WaitGroup
	errCh := make(chan error, 17)

	// Writer goroutine advances heights 2..80 with periodic Pop+re-Add reorgs, Flush, and Compact.
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer writerDone.Store(true)
		for h := uint64(2); h <= 80; h++ {
			if err := store.Add(h, makeIntegrationHash('A', h), buildHeightPatch(h, 'A')); err != nil {
				errCh <- fmt.Errorf("Add(%d): %w", h, err)
				return
			}
			if h%10 == 0 {
				if err := db.Flush(); err != nil {
					errCh <- fmt.Errorf("Flush(%d): %w", h, err)
					return
				}
			}
			if h%15 == 0 {
				// Reorg last 2 heights onto branch B and back so MVCC snapshots span Pop + Add.
				if err := store.PopTo(h - 2); err != nil {
					errCh <- fmt.Errorf("PopTo(%d): %w", h-2, err)
					return
				}
				for rh := h - 1; rh <= h; rh++ {
					if err := store.Add(rh, makeIntegrationHash('B', rh), buildHeightPatch(rh, 'B')); err != nil {
						errCh <- fmt.Errorf("reorg Add(%d): %w", rh, err)
						return
					}
				}
			}
			if h%25 == 0 {
				if err := db.Compact(nil, nil); err != nil {
					errCh <- fmt.Errorf("Compact(%d): %w", h, err)
					return
				}
			}
		}
	}()

	// 16 concurrent reader goroutines calling AcquireView() and verifying point-in-time
	// MVCC coherence across all 32 keys via both Get and NewIter, releasing every view promptly.
	for r := 0; r < 16; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			reads := 0
			for !writerDone.Load() || reads < 40 {
				view := store.AcquireView()
				if view == nil {
					errCh <- fmt.Errorf("reader %d acquired nil FrontierView while store open", id)
					return
				}
				h := view.Height
				wantPrefix := fmt.Sprintf("h%03d-", h)

				// Point-read several keys and assert identical height + branch across the view.
				var branch byte
				for step := 0; step < 8; step++ {
					idx := (id*3 + reads + step) % numKeys
					k := []byte(fmt.Sprintf("k%02d", idx))
					val, closer, err := view.Get(k)
					if err != nil {
						view.Release()
						errCh <- fmt.Errorf("reader %d view.Get(%s) at h=%d: %w", id, k, h, err)
						return
					}
					valCopy := string(val)
					closeErr := closer.Close()
					if closeErr != nil {
						view.Release()
						errCh <- fmt.Errorf("reader %d closer.Close: %w", id, closeErr)
						return
					}
					if len(valCopy) < 8 || valCopy[:5] != wantPrefix {
						view.Release()
						errCh <- fmt.Errorf("reader %d torn MVCC read at h=%d key=%s val=%q", id, h, k, valCopy)
						return
					}
					if branch == 0 {
						branch = valCopy[6]
					} else if valCopy[6] != branch {
						view.Release()
						errCh <- fmt.Errorf("reader %d mixed branches %c vs %c in single FrontierView h=%d", id, branch, valCopy[6], h)
						return
					}
				}

				// Periodically scan full frontier via NewIter to exercise MVCC iterator cleanup.
				if reads%10 == 0 {
					it, err := view.NewIter([]byte("k00"), []byte("k99"))
					if err != nil {
						view.Release()
						errCh <- fmt.Errorf("reader %d view.NewIter: %w", id, err)
						return
					}
					count := 0
					for ok := it.First(); ok; ok = it.Next() {
						v := string(it.Value())
						if len(v) < 8 || v[:5] != wantPrefix || v[6] != branch {
							_ = it.Close()
							view.Release()
							errCh <- fmt.Errorf("reader %d torn iter read at h=%d val=%q", id, h, v)
							return
						}
						count++
					}
					if err := it.Error(); err != nil {
						_ = it.Close()
						view.Release()
						errCh <- fmt.Errorf("reader %d it.Error: %w", id, err)
						return
					}
					if err := it.Close(); err != nil {
						view.Release()
						errCh <- fmt.Errorf("reader %d it.Close: %w", id, err)
						return
					}
					if count != numKeys {
						view.Release()
						errCh <- fmt.Errorf("reader %d iter count=%d want=%d at h=%d", id, count, numKeys, h)
						return
					}
				}

				view.Release()
				reads++
			}
		}(r)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if got := store.Height(); got != 80 {
		t.Fatalf("final store.Height() = %d, want 80", got)
	}

	// Closing VersionedStore releases its own FrontierView; zero Pebble snapshots must remain open.
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	if openSnaps := db.Metrics().Snapshots.Count; openSnaps != 0 {
		t.Fatalf("leaked Pebble snapshots after VersionedStore.Close: got %d, want 0", openSnaps)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}
}
