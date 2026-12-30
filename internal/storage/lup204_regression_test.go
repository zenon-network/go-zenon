package storage

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// Regression tests for LUP-204 (#82): the sender-mailbox blockWhichReceives
// key [0x04] || addr[20] || [0x06] || sendHash[32] looks write-once but can be
// overwritten (two receives of one send on mainnet below height 10,109,240).
// Its rollback patch must restore the prior value instead of deleting the key.
//
// Generic VersionedStores (DefaultVersionedOptions) must restore the prior
// value of every key shape, so the nom classifier is opt-in. The HotStateCache
// must never serve a value older than the last Put or Delete of a key, because
// Add and BatchCommitter trust it when building rollback patches.

// lup204ReceivingBlockKey builds [0x04] || addr[20] || [0x06] || sendHash[32].
func lup204ReceivingBlockKey(addrType, seed byte) []byte {
	k := make([]byte, 54)
	k[0] = 0x04 // PrefixMomentumAccountMailbox
	k[1] = addrType
	for i := 2; i < 21; i++ {
		k[i] = seed
	}
	k[21] = 0x06 // PrefixMailboxReceivingBlock
	for i := 22; i < 54; i++ {
		k[i] = seed ^ byte(i)
	}
	return k
}

// lup204Header returns a distinct, binary-heavy stand-in for a serialized
// AccountHeaderProto (zero bytes, 0xff bytes, varying length).
func lup204Header(tag byte, n int) []byte {
	v := make([]byte, n)
	for i := range v {
		switch i % 3 {
		case 0:
			v[i] = tag
		case 1:
			v[i] = 0x00
		default:
			v[i] = 0xff ^ byte(i)
		}
	}
	return v
}

func lup204ConfHeightKey(seed byte) []byte {
	k := make([]byte, 33)
	k[0] = 0x05 // PrefixMomentumBlockConfHeight
	for i := 1; i < 33; i++ {
		k[i] = seed + byte(i)
	}
	return k
}

type lup204NamedKey struct {
	name string
	key  []byte
}

// lup204WriteOnceKeys returns one key for each of the eight nom classes that
// IsNomKnownNewKey matches (every IsNomWriteOnceKey class except the
// sender-mailbox receiving-block key).
func lup204WriteOnceKeys(seed byte) []lup204NamedKey {
	addr := make([]byte, 20) // addr[0] is the address type (0x00)
	hash := make([]byte, 32)
	for i := 1; i < 20; i++ {
		addr[i] = seed + byte(i)
	}
	for i := range hash {
		hash[i] = seed ^ byte(i*7)
	}
	height := make([]byte, 8)
	binary.BigEndian.PutUint64(height, uint64(seed)+1)

	cat := func(parts ...[]byte) []byte {
		var out []byte
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	return []lup204NamedKey{
		{"momentum heightByHash", cat([]byte{0x01}, hash)},
		{"momentum entryByHeight", cat([]byte{0x02}, height)},
		{"account heightByHash", cat([]byte{0x03}, addr, []byte{0x01}, hash)},
		{"account entryByHeight", cat([]byte{0x03}, addr, []byte{0x02}, height)},
		{"account receivedBlock", cat([]byte{0x03}, addr, []byte{0x06}, hash)},
		{"mailbox unreceived", cat([]byte{0x04}, addr, []byte{0x04}, hash)},
		{"blockConfirmationHeight", cat([]byte{0x05}, hash)},
		{"accountHeaderByHash", cat([]byte{0x09}, hash)},
	}
}

func lup204Expect(t *testing.T, store *VersionedStore, stage string, key, want []byte) {
	t.Helper()
	v := store.AcquireView()
	defer v.Release()
	got, ok, err := v.GetBytes(key)
	if err != nil {
		t.Fatalf("%s: GetBytes(%x): %v", stage, key[:2], err)
	}
	if want == nil {
		if ok {
			t.Fatalf("%s: key present with %x, want absent", stage, got)
		}
		return
	}
	if !ok {
		t.Fatalf("%s: key absent, want %x", stage, want)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: value = %x, want %x", stage, got, want)
	}
}

// lup204ExpectHot fails if the store's HotStateCache would serve a value for
// key other than want. want == nil means the cache must not hold key at all.
func lup204ExpectHot(t *testing.T, store *VersionedStore, stage string, key, want []byte) {
	t.Helper()
	got, ok := store.HotCache().Get(key)
	if !ok {
		return
	}
	if want == nil {
		t.Fatalf("%s: HotStateCache serves %x for a key absent from the frontier", stage, got)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: HotStateCache serves stale %x, want %x", stage, got, want)
	}
}

// lup204Configs are the two VersionedStore configurations every overwrite
// regression runs against: the generic default and the production nom store.
var lup204Configs = []struct {
	name     string
	knownNew func([]byte) bool
}{
	{"generic", nil},
	{"nom", IsNomKnownNewKey},
}

func lup204NewStore(t *testing.T, eng KVEngine, knownNew func([]byte) bool) *VersionedStore {
	t.Helper()
	opts := DefaultVersionedOptions()
	opts.HotCache = NewHotStateCache(256 << 10)
	opts.KnownNewKey = knownNew
	store, err := NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	return store
}

func lup204Put(key, val []byte) *Patch {
	p := NewPatch()
	p.Put(key, val)
	return p
}

var lup204CommitModes = []string{"Add", "Stage", "StageOwned"}

// lup204Commit commits p at height through Add or a single-height
// BatchCommitter (Stage or StageOwned).
func lup204Commit(t *testing.T, store *VersionedStore, mode string, height uint64, p *Patch) {
	t.Helper()
	if mode == "Add" {
		if err := store.Add(height, testHash(height), p); err != nil {
			t.Fatalf("Add(%d): %v", height, err)
		}
		return
	}
	bc, err := store.NewBatchCommitter()
	if err != nil {
		t.Fatalf("NewBatchCommitter(%d): %v", height, err)
	}
	stage := bc.Stage
	if mode == "StageOwned" {
		stage = bc.StageOwned
	}
	if err := stage(height, testHash(height), p); err != nil {
		bc.Abort()
		t.Fatalf("%s(%d): %v", mode, height, err)
	}
	if err := bc.Commit(); err != nil {
		t.Fatalf("Commit(%d): %v", height, err)
	}
}

// lup204SameShardKey returns a key distinct from key that maps to key's shard.
func lup204SameShardKey(t *testing.T, key []byte) []byte {
	t.Helper()
	want := hotCacheShardIndex(key)
	for i := 0; i < 1<<16; i++ {
		k := []byte{0x7e, byte(i >> 8), byte(i)}
		if hotCacheShardIndex(k) == want && !bytes.Equal(k, key) {
			return k
		}
	}
	t.Fatalf("no key shares shard %d with %x", want, key)
	return nil
}

func TestLUP204_KnownNewKeyExcludesOverwritableReceivingBlock(t *testing.T) {
	t.Parallel()

	for _, addrType := range []byte{0x00, 0x01} {
		k := lup204ReceivingBlockKey(addrType, 0x5a)
		if !IsNomWriteOnceKey(k) || IsNomHotKey(k) {
			t.Fatalf("addrType %#x: receiving-block key must stay out of HotStateCache (write-once-shaped)", addrType)
		}
		if IsNomKnownNewKey(k) {
			t.Fatalf("addrType %#x: receiving-block key must not take the KnownNewKey rollback fast path", addrType)
		}
	}

	// Every other write-once class keeps the fast path.
	for _, nk := range lup204WriteOnceKeys(0x00) {
		if !IsNomWriteOnceKey(nk.key) || !IsNomKnownNewKey(nk.key) {
			t.Fatalf("%s (len=%d): IsNomWriteOnceKey=%v IsNomKnownNewKey=%v, want both true",
				nk.name, len(nk.key), IsNomWriteOnceKey(nk.key), IsNomKnownNewKey(nk.key))
		}
	}

	notNew := [][]byte{
		{0x00}, // momentum frontier
		append(append([]byte{0x03, 0x00}, make([]byte, 19)...), 0x00),                                         // account frontier
		append(append([]byte{0x04, 0x00}, make([]byte, 19)...), append([]byte{0x05}, make([]byte, 32)...)...), // pending mailbox
		append([]byte{0x08}, make([]byte, 20)...),                                                             // ZNN balance
		append(append([]byte{0x04, 0x02}, make([]byte, 19)...), append([]byte{0x04}, make([]byte, 32)...)...), // bad addr type
	}
	for i, k := range notNew {
		if IsNomKnownNewKey(k) {
			t.Fatalf("mutable case %d (len=%d): IsNomKnownNewKey=true, want false", i, len(k))
		}
	}

	// The nom classifier is opt-in: a generic store must read the prior value
	// of every key, whatever its shape.
	if DefaultVersionedOptions().KnownNewKey != nil {
		t.Fatalf("DefaultVersionedOptions().KnownNewKey must be nil; only the nom store may opt in")
	}
}

// TestLUP204_DefaultOptionsPreserveOverwrittenKeysOfAnyShape covers generic
// stores: with DefaultVersionedOptions verbatim, keys shaped like nom
// write-once classes (notably 33-byte keys starting with 0x05) are ordinary
// keys and an overwrite must be rolled back to the prior value.
func TestLUP204_DefaultOptionsPreserveOverwrittenKeysOfAnyShape(t *testing.T) {
	t.Parallel()

	keys := append(lup204WriteOnceKeys(0x31), lup204NamedKey{"mailbox receivingBlock", lup204ReceivingBlockKey(0x01, 0x31)})
	if keys[6].key[0] != 0x05 || len(keys[6].key) != 33 {
		t.Fatalf("test setup: keys[6] must be a 33-byte 0x05 key")
	}

	for _, mode := range lup204CommitModes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			rawEng := NewMemEngine()
			defer rawEng.Close()
			var probes atomic.Int64
			store, err := NewVersionedStore(&probeCountingEngine{KVEngine: rawEng, gets: &probes}, DefaultVersionedOptions())
			if err != nil {
				t.Fatalf("NewVersionedStore: %v", err)
			}
			defer store.Close()

			first := func(i int) []byte { return lup204Header(byte(0x10+i), 40+i) }
			second := func(i int) []byte { return lup204Header(byte(0x90+i), 17+i) }

			p1 := NewPatch()
			for i, nk := range keys {
				p1.Put(nk.key, first(i))
			}
			lup204Commit(t, store, mode, 1, p1)

			p2 := NewPatch()
			for i, nk := range keys {
				p2.Put(nk.key, second(i))
			}
			probes.Store(0)
			lup204Commit(t, store, mode, 2, p2)
			if got := probes.Load(); got != int64(len(keys)) {
				t.Fatalf("%s(2) performed %d prior-value reads, want %d (one per overwritten key)", mode, got, len(keys))
			}
			for i, nk := range keys {
				lup204Expect(t, store, "after overwrite: "+nk.name, nk.key, second(i))
			}

			if err := store.Pop(); err != nil {
				t.Fatalf("Pop(2->1): %v", err)
			}
			for i, nk := range keys {
				lup204Expect(t, store, "after Pop(2->1): "+nk.name, nk.key, first(i))
			}
			if err := store.Pop(); err != nil {
				t.Fatalf("Pop(1->0): %v", err)
			}
			for _, nk := range keys {
				lup204Expect(t, store, "after Pop(1->0): "+nk.name, nk.key, nil)
			}
		})
	}
}

// TestLUP204_NomStoreRestoresReceivingBlockAndKeepsWriteOnceFastPath covers
// the production nom store (KnownNewKey = IsNomKnownNewKey): the overwritable
// receiving-block key reads its prior value, while the eight write-once
// classes still skip it.
func TestLUP204_NomStoreRestoresReceivingBlockAndKeepsWriteOnceFastPath(t *testing.T) {
	t.Parallel()

	for _, mode := range lup204CommitModes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			rawEng := NewMemEngine()
			defer rawEng.Close()
			var probes atomic.Int64
			store := lup204NewStore(t, &probeCountingEngine{KVEngine: rawEng, gets: &probes}, IsNomKnownNewKey)
			defer store.Close()

			writeOnce := lup204WriteOnceKeys(0x52)
			mailbox := lup204ReceivingBlockKey(0x00, 0x52)
			first := lup204Header(0xa7, 70)
			second := lup204Header(0xb8, 35)

			p1 := NewPatch()
			for i, nk := range writeOnce {
				p1.Put(nk.key, []byte{byte(i), 0xee})
			}
			p1.Put(mailbox, first)
			probes.Store(0)
			lup204Commit(t, store, mode, 1, p1)
			if got := probes.Load(); got != 1 {
				t.Fatalf("%s(1) performed %d prior-value reads, want 1 (receiving block only; 8 write-once classes skip)", mode, got)
			}

			probes.Store(0)
			lup204Commit(t, store, mode, 2, lup204Put(mailbox, second))
			if got := probes.Load(); got != 1 {
				t.Fatalf("%s(2) performed %d prior-value reads, want 1 (receiving-block overwrite)", mode, got)
			}
			lup204Expect(t, store, "after overwrite", mailbox, second)

			if err := store.Pop(); err != nil {
				t.Fatalf("Pop(2->1): %v", err)
			}
			lup204Expect(t, store, "after Pop(2->1)", mailbox, first)
			for i, nk := range writeOnce {
				lup204Expect(t, store, "after Pop(2->1): "+nk.name, nk.key, []byte{byte(i), 0xee})
			}

			if err := store.Pop(); err != nil {
				t.Fatalf("Pop(1->0): %v", err)
			}
			lup204Expect(t, store, "after Pop(1->0)", mailbox, nil)
			for _, nk := range writeOnce {
				lup204Expect(t, store, "after Pop(1->0): "+nk.name, nk.key, nil)
			}
		})
	}
}

func TestLUP204_AddOverwriteThenPopRestoresPriorValue(t *testing.T) {
	t.Parallel()

	for _, cfg := range lup204Configs {
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()

			rawEng := NewMemEngine()
			defer rawEng.Close()
			var probes atomic.Int64
			store := lup204NewStore(t, &probeCountingEngine{KVEngine: rawEng, gets: &probes}, cfg.knownNew)
			defer store.Close()

			k := lup204ReceivingBlockKey(0x00, 0x11)
			first := lup204Header(0xa1, 91)  // receive by mismatched account Y
			second := lup204Header(0xb2, 64) // receive by the real recipient X
			conf := lup204ConfHeightKey(0x40)

			p1 := lup204Put(k, first)
			p1.Put(conf, []byte{0, 0, 0, 0, 0, 0, 0, 1})
			if err := store.Add(1, testHash(1), p1); err != nil {
				t.Fatalf("Add(1): %v", err)
			}

			probes.Store(0)
			if err := store.Add(2, testHash(2), lup204Put(k, second)); err != nil {
				t.Fatalf("Add(2): %v", err)
			}
			// The overwrite must read the committed value to build its rollback.
			if got := probes.Load(); got != 1 {
				t.Fatalf("Add(2) performed %d snapshot probes, want 1 (prior value read)", got)
			}
			lup204Expect(t, store, "after overwrite", k, second)

			if err := store.Pop(); err != nil {
				t.Fatalf("Pop(2->1): %v", err)
			}
			lup204Expect(t, store, "after Pop(2->1)", k, first)
			lup204Expect(t, store, "conf after Pop(2->1)", conf, []byte{0, 0, 0, 0, 0, 0, 0, 1})

			if err := store.Pop(); err != nil {
				t.Fatalf("Pop(1->0): %v", err)
			}
			lup204Expect(t, store, "after Pop(1->0)", k, nil)
			lup204Expect(t, store, "conf after Pop(1->0)", conf, nil)
		})
	}
}

func TestLUP204_RollbackSurvivesReopen(t *testing.T) {
	t.Parallel()

	for _, cfg := range lup204Configs {
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()

			eng := NewMemEngine()
			defer eng.Close()

			k := lup204ReceivingBlockKey(0x01, 0x22)
			first := lup204Header(0xc3, 77)
			second := lup204Header(0xd4, 77)

			store := lup204NewStore(t, eng, cfg.knownNew)
			if err := store.Add(1, testHash(1), lup204Put(k, first)); err != nil {
				t.Fatalf("Add(1): %v", err)
			}
			if err := store.Add(2, testHash(2), lup204Put(k, second)); err != nil {
				t.Fatalf("Add(2): %v", err)
			}
			if err := store.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			// The persisted [0x77] rollback patch, not in-memory state, drives the Pop.
			reopened := lup204NewStore(t, eng, cfg.knownNew)
			defer reopened.Close()
			lup204Expect(t, reopened, "reopened", k, second)
			if err := reopened.Pop(); err != nil {
				t.Fatalf("Pop(2->1): %v", err)
			}
			lup204Expect(t, reopened, "reopened after Pop(2->1)", k, first)
		})
	}
}

func TestLUP204_BatchCommitterOverwriteAcrossCommitsRestoresPriorValue(t *testing.T) {
	t.Parallel()

	for _, cfg := range lup204Configs {
		for _, mode := range []string{"Stage", "StageOwned"} {
			t.Run(cfg.name+"/"+mode, func(t *testing.T) {
				t.Parallel()

				eng := NewMemEngine()
				defer eng.Close()
				store := lup204NewStore(t, eng, cfg.knownNew)
				defer store.Close()

				k := lup204ReceivingBlockKey(0x00, 0x33)
				first := lup204Header(0xe5, 50)
				second := lup204Header(0xf6, 120)

				lup204Commit(t, store, mode, 1, lup204Put(k, first))
				lup204Commit(t, store, mode, 2, lup204Put(k, second))
				lup204Expect(t, store, "after overwrite", k, second)

				if err := store.Pop(); err != nil {
					t.Fatalf("Pop(2->1): %v", err)
				}
				lup204Expect(t, store, "after Pop(2->1)", k, first)
				if err := store.Pop(); err != nil {
					t.Fatalf("Pop(1->0): %v", err)
				}
				lup204Expect(t, store, "after Pop(1->0)", k, nil)
			})
		}
	}
}

func TestLUP204_BatchCommitterOverwriteOfCommittedAndStagedValues(t *testing.T) {
	t.Parallel()

	for _, cfg := range lup204Configs {
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()

			eng := NewMemEngine()
			defer eng.Close()
			store := lup204NewStore(t, eng, cfg.knownNew)
			defer store.Close()

			k := lup204ReceivingBlockKey(0x01, 0x44)
			first := lup204Header(0x17, 40)
			second := lup204Header(0x28, 41)
			third := lup204Header(0x39, 42)

			if err := store.Add(1, testHash(1), lup204Put(k, first)); err != nil {
				t.Fatalf("Add(1): %v", err)
			}
			bc, err := store.NewBatchCommitter()
			if err != nil {
				t.Fatalf("NewBatchCommitter: %v", err)
			}
			// Height 2 overwrites the committed value; height 3 overwrites the staged one.
			if err := bc.Stage(2, testHash(2), lup204Put(k, second)); err != nil {
				bc.Abort()
				t.Fatalf("Stage(2): %v", err)
			}
			if err := bc.Stage(3, testHash(3), lup204Put(k, third)); err != nil {
				bc.Abort()
				t.Fatalf("Stage(3): %v", err)
			}
			if err := bc.Commit(); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			lup204Expect(t, store, "after commit", k, third)

			for _, step := range []struct {
				stage string
				want  []byte
			}{
				{"after Pop(3->2)", second},
				{"after Pop(2->1)", first},
				{"after Pop(1->0)", nil},
			} {
				if err := store.Pop(); err != nil {
					t.Fatalf("%s: %v", step.stage, err)
				}
				lup204Expect(t, store, step.stage, k, step.want)
			}
		})
	}
}

func TestLUP204_PopToOverwriteRestoresPriorValue(t *testing.T) {
	t.Parallel()

	for _, cfg := range lup204Configs {
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()

			eng := NewMemEngine()
			defer eng.Close()
			store := lup204NewStore(t, eng, cfg.knownNew)
			defer store.Close()

			k := lup204ReceivingBlockKey(0x00, 0x55)
			first := lup204Header(0x4a, 66)
			second := lup204Header(0x5b, 66)
			third := lup204Header(0x6c, 33)
			hot := append([]byte{0x08}, bytes.Repeat([]byte{0x77}, 20)...)
			balance := func(height uint64) []byte {
				var bal [32]byte
				binary.BigEndian.PutUint64(bal[24:], height)
				return bal[:]
			}

			for h, val := range [][]byte{first, second, third} {
				height := uint64(h + 1)
				p := lup204Put(k, val)
				p.Put(hot, balance(height))
				if err := store.Add(height, testHash(height), p); err != nil {
					t.Fatalf("Add(%d): %v", height, err)
				}
			}
			if err := store.Add(4, testHash(4), lup204Put(lup204ConfHeightKey(0x01), []byte{4})); err != nil {
				t.Fatalf("Add(4): %v", err)
			}

			// The hot key must be cached (and own its shard's fast slot) before
			// PopTo, so the checks below exercise invalidation, not a cold miss.
			if v, ok := store.HotCache().Get(hot); !ok || !bytes.Equal(v, balance(3)) {
				t.Fatalf("before PopTo: HotStateCache hot = (%x, %v), want (%x, true)", v, ok, balance(3))
			}

			// One coalesced PopTo across two overwrites must land on the first value.
			if err := store.PopTo(1); err != nil {
				t.Fatalf("PopTo(1): %v", err)
			}
			lup204Expect(t, store, "after PopTo(1)", k, first)
			lup204Expect(t, store, "hot after PopTo(1)", hot, balance(1))
			lup204ExpectHot(t, store, "hot after PopTo(1)", hot, balance(1))

			if err := store.PopTo(0); err != nil {
				t.Fatalf("PopTo(0): %v", err)
			}
			lup204Expect(t, store, "after PopTo(0)", k, nil)
			lup204Expect(t, store, "hot after PopTo(0)", hot, nil)
			lup204ExpectHot(t, store, "hot after PopTo(0)", hot, nil)
		})
	}
}

func TestLUP204_SetFilterEvictsEntriesTheNewFilterRejects(t *testing.T) {
	t.Parallel()

	hc := NewHotStateCacheWithFilter(256<<10, nil)
	hot := append([]byte{0x08}, bytes.Repeat([]byte{0x66}, 20)...)
	k := lup204ReceivingBlockKey(0x00, 0x66)
	hc.Put(hot, []byte("hot"))
	hc.Put(k, []byte("stale")) // last Put also owns its shard's fast slot

	hc.SetFilter(IsNomHotKey)
	if st := hc.Stats(); st.Entries != 1 || st.Bytes != hotCacheEntrySize(len(hot), len("hot")) {
		t.Fatalf("after SetFilter(IsNomHotKey): entries=%d bytes=%d, want 1 entry for the hot key", st.Entries, st.Bytes)
	}
	hc.Put(k, []byte("fresh")) // not cached while the filter rejects k

	hc.SetFilter(nil)
	if v, ok := hc.Get(k); ok {
		t.Fatalf("stale value %q served after the filter admitted the key again", v)
	}
	if v, ok := hc.Get(hot); !ok || string(v) != "hot" {
		t.Fatalf("hot key = (%q, %v), want (\"hot\", true)", v, ok)
	}
}

// TestLUP204_SetFilterPredicateMayReadStats guards against evaluating the
// SetFilter predicate under a shard lock: a predicate that calls Stats() would
// then block on that shard's read lock forever.
func TestLUP204_SetFilterPredicateMayReadStats(t *testing.T) {
	t.Parallel()

	hc := NewHotStateCacheWithFilter(256<<10, nil)
	const n = 64
	var keep, drop [][]byte
	for i := 0; i < n; i++ {
		kk := []byte(fmt.Sprintf("keep-%03d", i))
		kd := []byte(fmt.Sprintf("drop-%03d", i))
		hc.Put(kk, []byte("k"))
		hc.Put(kd, []byte("d"))
		keep = append(keep, kk)
		drop = append(drop, kd)
	}

	var calls atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		hc.SetFilter(func(key []byte) bool {
			calls.Add(1)
			_ = hc.Stats()
			return !bytes.HasPrefix(key, []byte("drop-"))
		})
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("SetFilter deadlocked: predicate calling Stats() blocked on a shard lock")
	}

	if got := calls.Load(); got != 2*n {
		t.Fatalf("predicate ran %d times, want %d (once per cached entry)", got, 2*n)
	}
	st := hc.Stats()
	if st.Entries != n || st.Bytes != n*hotCacheEntrySize(len(keep[0]), 1) {
		t.Fatalf("after SetFilter: entries=%d bytes=%d, want %d entries / %d bytes", st.Entries, st.Bytes, n, n*hotCacheEntrySize(len(keep[0]), 1))
	}
	for i := range keep {
		if v, ok := hc.Get(keep[i]); !ok || string(v) != "k" {
			t.Fatalf("admitted key %q = (%q, %v), want (\"k\", true)", keep[i], v, ok)
		}
	}
	hc.SetFilter(nil)
	for i := range drop {
		if v, ok := hc.Get(drop[i]); ok {
			t.Fatalf("rejected key %q still cached with %q", drop[i], v)
		}
	}
}

// TestLUP204_SetFilterSkipsEntriesChangedWhilePredicateRuns checks the node
// identity re-check: the predicate runs unlocked, so an entry it rejects may
// already be gone by the time SetFilter re-locks the shard. Evicting the
// detached node would corrupt the shard's list and byte accounting.
func TestLUP204_SetFilterSkipsEntriesChangedWhilePredicateRuns(t *testing.T) {
	t.Parallel()

	hc := NewHotStateCacheWithFilter(256<<10, nil)
	gone := []byte("gone")
	neighbour := lup204SameShardKey(t, gone)
	hc.Put(neighbour, []byte("n"))
	hc.Put(gone, []byte("g"))

	hc.SetFilter(func(key []byte) bool {
		if bytes.Equal(key, gone) {
			hc.Delete(gone) // Delete does not consult the filter
			return false
		}
		return true
	})

	st := hc.Stats()
	if st.Entries != 1 || st.Bytes != hotCacheEntrySize(len(neighbour), 1) {
		t.Fatalf("after SetFilter: entries=%d bytes=%d, want 1 entry / %d bytes", st.Entries, st.Bytes, hotCacheEntrySize(len(neighbour), 1))
	}
	if v, ok := hc.Get(neighbour); !ok || string(v) != "n" {
		t.Fatalf("same-shard neighbour = (%q, %v), want (\"n\", true)", v, ok)
	}
	// The shard list must still be intact: replacing and deleting the
	// neighbour must leave the shard empty with zero bytes.
	hc.Put(neighbour, []byte("n2"))
	hc.Delete(neighbour)
	if st := hc.Stats(); st.Entries != 0 || st.Bytes != 0 {
		t.Fatalf("after deleting neighbour: entries=%d bytes=%d, want 0/0", st.Entries, st.Bytes)
	}
}

// TestLUP204_StatefulFilterPutRejectInvalidatesCachedValue: a Put the filter
// rejects must drop the value cached for that key, whether it sits in the
// shard's fast slot or only in the shard map.
func TestLUP204_StatefulFilterPutRejectInvalidatesCachedValue(t *testing.T) {
	t.Parallel()

	for _, inFastSlot := range []bool{true, false} {
		t.Run(fmt.Sprintf("fastSlot=%v", inFastSlot), func(t *testing.T) {
			t.Parallel()

			var admit atomic.Bool
			admit.Store(true)
			hc := NewHotStateCacheWithFilter(256<<10, func([]byte) bool { return admit.Load() })
			k := []byte("lup204/stateful/put")
			other := lup204SameShardKey(t, k)

			hc.Put(k, []byte("A"))
			if v, ok := hc.Get(k); !ok || string(v) != "A" {
				t.Fatalf("setup: Get = (%q, %v), want (\"A\", true)", v, ok)
			}
			if !inFastSlot {
				// Takes over the shard's fast slot; k stays only in the map.
				hc.Put(other, []byte("other"))
			}

			admit.Store(false)
			hc.Put(k, []byte("B")) // rejected: must not leave A behind

			admit.Store(true)
			if v, ok := hc.Get(k); ok {
				t.Fatalf("stale value %q served after a rejected overwrite", v)
			}
			wantEntries, wantBytes := int64(0), int64(0)
			if !inFastSlot {
				wantEntries, wantBytes = 1, hotCacheEntrySize(len(other), len("other"))
			}
			if st := hc.Stats(); st.Entries != wantEntries || st.Bytes != wantBytes {
				t.Fatalf("after rejected Put: entries=%d bytes=%d, want %d/%d", st.Entries, st.Bytes, wantEntries, wantBytes)
			}
		})
	}
}

// TestLUP204_StatefulFilterDeleteInvalidatesCachedValue: Delete must drop the
// cached value even while the filter rejects the key.
func TestLUP204_StatefulFilterDeleteInvalidatesCachedValue(t *testing.T) {
	t.Parallel()

	for _, inFastSlot := range []bool{true, false} {
		t.Run(fmt.Sprintf("fastSlot=%v", inFastSlot), func(t *testing.T) {
			t.Parallel()

			var admit atomic.Bool
			admit.Store(true)
			hc := NewHotStateCacheWithFilter(256<<10, func([]byte) bool { return admit.Load() })
			k := []byte("lup204/stateful/delete")
			other := lup204SameShardKey(t, k)

			hc.Put(k, []byte("A"))
			if !inFastSlot {
				hc.Put(other, []byte("other"))
			}

			admit.Store(false)
			hc.Delete(k)

			admit.Store(true)
			if v, ok := hc.Get(k); ok {
				t.Fatalf("stale value %q served after Delete", v)
			}
			wantEntries := int64(0)
			if !inFastSlot {
				wantEntries = 1
			}
			if st := hc.Stats(); st.Entries != wantEntries {
				t.Fatalf("after Delete: entries=%d, want %d", st.Entries, wantEntries)
			}
		})
	}
}

// TestLUP204_StatefulFilterNeverCorruptsRollback runs the stale-cache bug end
// to end: Add and BatchCommitter read the prior value from HotStateCache, so a
// stale cached value would be written into the rollback patch and Pop would
// restore it.
func TestLUP204_StatefulFilterNeverCorruptsRollback(t *testing.T) {
	t.Parallel()

	for _, op := range []string{"overwrite", "delete"} {
		for _, mode := range lup204CommitModes {
			t.Run(op+"/"+mode, func(t *testing.T) {
				t.Parallel()

				var admit atomic.Bool
				admit.Store(true)
				eng := NewMemEngine()
				defer eng.Close()
				opts := DefaultVersionedOptions()
				opts.HotCache = NewHotStateCacheWithFilter(256<<10, func([]byte) bool { return admit.Load() })
				store, err := NewVersionedStore(eng, opts)
				if err != nil {
					t.Fatalf("NewVersionedStore: %v", err)
				}
				defer store.Close()

				k := []byte("lup204/stateful/rollback")
				lup204Commit(t, store, mode, 1, lup204Put(k, []byte("A")))
				if v, ok := store.HotCache().Get(k); !ok || string(v) != "A" {
					t.Fatalf("setup: A not cached: (%q, %v)", v, ok)
				}

				admit.Store(false)
				var want2 []byte
				p2 := NewPatch()
				if op == "overwrite" {
					p2.Put(k, []byte("B"))
					want2 = []byte("B")
				} else {
					p2.Delete(k)
				}
				lup204Commit(t, store, mode, 2, p2)

				admit.Store(true)
				lup204ExpectHot(t, store, "after height 2", k, want2)
				lup204Commit(t, store, mode, 3, lup204Put(k, []byte("C")))

				if err := store.Pop(); err != nil {
					t.Fatalf("Pop(3->2): %v", err)
				}
				lup204Expect(t, store, "after Pop(3->2)", k, want2)
				lup204ExpectHot(t, store, "after Pop(3->2)", k, want2)
			})
		}
	}
}
