package cache_test

import (
	"bytes"
	"encoding/binary"
	"math"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/storage/pebble"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

type nomVersionedSource struct {
	store *storage.VersionedStore
}

func (s *nomVersionedSource) FrontierHeight() uint64 {
	return s.store.Height()
}

func (s *nomVersionedSource) HashAtHeight(height uint64) (types.Hash, error) {
	return s.store.HashAtHeight(height)
}

func (s *nomVersionedSource) ForwardPatchAtHeight(height uint64) (*storage.Patch, error) {
	return s.store.GetForwardPatch(height)
}

type countingKVEngine struct {
	storage.KVEngine
	compacts atomic.Int64
}

func (c *countingKVEngine) Compact(start, end []byte) error {
	c.compacts.Add(1)
	return c.KVEngine.Compact(start, end)
}

func testAddr(tag byte) types.Address {
	var a types.Address
	a[0] = 0x00 // user address prefix
	for i := 1; i < len(a); i++ {
		a[i] = tag
	}
	return a
}

func testHash(branch byte, height uint64) types.Hash {
	var h types.Hash
	h[0] = branch
	binary.BigEndian.PutUint64(h[1:9], height)
	binary.BigEndian.PutUint64(h[24:32], ^height)
	return h
}

func amountBytes32(v uint64) []byte {
	b := common.FromUint64(v).ToBytes32()
	return b[:]
}

func assertUint256(t *testing.T, label string, got common.Uint256, want uint64) {
	t.Helper()
	w := common.FromUint64(want)
	if got.Cmp(w) != 0 {
		t.Fatalf("%s = %s, want %d", label, got.String(), want)
	}
}

func TestChainCachePebbleInitBackfillAndQueries(t *testing.T) {
	baseDir := t.TempDir()
	shared := pebble.NewSharedCache(16 << 20)
	defer shared.Unref()

	cfg := pebble.DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20

	nomDB, err := pebble.Open(filepath.Join(baseDir, "nom"), cfg)
	if err != nil {
		t.Fatalf("Open nom Pebble DB: %v", err)
	}
	cacheDB, err := pebble.Open(filepath.Join(baseDir, "cache"), cfg)
	if err != nil {
		_ = nomDB.Close()
		t.Fatalf("Open cache Pebble DB: %v", err)
	}

	nomStore, err := storage.NewVersionedStore(nomDB.AsKVEngine(), storage.DefaultVersionedOptions())
	if err != nil {
		_ = cacheDB.Close()
		_ = nomDB.Close()
		t.Fatalf("NewVersionedStore(nom): %v", err)
	}

	alice := testAddr(0xA1)
	bob := testAddr(0xB2)
	sporkA := testHash('S', 1)
	sporkB := testHash('S', 2)

	qsrAlice := cache.NomBeneficiaryQsrKey(alice)
	qsrBob := cache.NomBeneficiaryQsrKey(bob)
	plasmaAlice := cache.NomChainPlasmaKey(alice)
	plasmaBob := cache.NomChainPlasmaKey(bob)
	nomSporkA := cache.NomSporkKey(sporkA)
	nomSporkB := cache.NomSporkKey(sporkB)

	for h := uint64(1); h <= 15; h++ {
		p := storage.NewPatch()
		// Include an unrelated nom key on every height to verify the extractor ignores it.
		p.Put([]byte{0x01, byte(h)}, []byte("momentum-meta"))

		switch h {
		case 1:
			p.Put(qsrAlice[:], amountBytes32(1000))
			p.Put(plasmaAlice[:], amountBytes32(21000))
		case 2:
			p.Put(nomSporkA[:], []byte("sporkA-v1"))
		case 4:
			p.Put(qsrBob[:], amountBytes32(5000))
			p.Put(nomSporkB[:], []byte("sporkB-v1"))
		case 5:
			p.Put(qsrAlice[:], amountBytes32(2500))
			p.Put(plasmaBob[:], amountBytes32(42000))
		case 7:
			p.Put(nomSporkA[:], []byte("sporkA-v2"))
			p.Put(plasmaAlice[:], amountBytes32(63000))
		case 9:
			// Full fusion cancel on alice -> Delete becomes empty-slice zero-marker.
			p.Delete(qsrAlice[:])
		case 10:
			p.Put(nomSporkB[:], []byte("sporkB-v2"))
		case 12:
			p.Delete(nomSporkA[:])
			p.Delete(plasmaBob[:])
		case 14:
			p.Put(qsrAlice[:], amountBytes32(750))
		}

		if err := nomStore.Add(h, testHash('M', h), p); err != nil {
			t.Fatalf("nomStore.Add(%d): %v", h, err)
		}
	}
	if err := nomDB.Flush(); err != nil {
		t.Fatalf("nomDB.Flush: %v", err)
	}

	countingEng := &countingKVEngine{KVEngine: cacheDB.AsKVEngine()}
	cc, err := cache.NewChainCache(countingEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}

	src := &nomVersionedSource{store: nomStore}
	backfilled, err := cc.Init(src)
	if err != nil {
		t.Fatalf("ChainCache.Init: %v", err)
	}
	if backfilled != 15 {
		t.Fatalf("backfilled = %d, want 15", backfilled)
	}
	if got := countingEng.compacts.Load(); got != 1 {
		t.Fatalf("Compact() count after Init backfill = %d, want 1", got)
	}
	if cc.Height() != 15 || cc.Hash() != testHash('M', 15) {
		t.Fatalf("ChainCache frontier = (%d, %x), want (15, %x)", cc.Height(), cc.Hash(), testHash('M', 15))
	}

	// Second Init when already synced must backfill 0 heights and perform 0 additional compactions.
	backfilled2, err := cc.Init(src)
	if err != nil {
		t.Fatalf("second ChainCache.Init: %v", err)
	}
	if backfilled2 != 0 || countingEng.compacts.Load() != 1 {
		t.Fatalf("synced Init backfilled=%d compacts=%d, want 0 and 1", backfilled2, countingEng.compacts.Load())
	}

	// Verify BeneficiaryFusedQsr across exact historical heights and MaxUint64.
	qsrChecks := []struct {
		addr types.Address
		h    uint64
		want uint64
	}{
		{alice, 0, 0},
		{alice, 1, 1000},
		{alice, 4, 1000},
		{alice, 5, 2500},
		{alice, 8, 2500},
		{alice, 9, 0}, // empty-slice zero-marker stops lookup instead of returning 2500
		{alice, 13, 0},
		{alice, 14, 750},
		{alice, math.MaxUint64, 750},
		{bob, 3, 0},
		{bob, 4, 5000},
		{bob, 15, 5000},
	}
	for _, tc := range qsrChecks {
		got, err := cc.GetBeneficiaryFusedQsr(tc.addr, tc.h)
		if err != nil {
			t.Fatalf("GetBeneficiaryFusedQsr(h=%d): %v", tc.h, err)
		}
		assertUint256(t, "GetBeneficiaryFusedQsr", got, tc.want)
	}

	// Verify ChainPlasma across heights including deletion marker at h=12.
	plasmaChecks := []struct {
		addr types.Address
		h    uint64
		want uint64
	}{
		{alice, 0, 0},
		{alice, 1, 21000},
		{alice, 6, 21000},
		{alice, 7, 63000},
		{bob, 4, 0},
		{bob, 5, 42000},
		{bob, 11, 42000},
		{bob, 12, 0},
		{bob, 15, 0},
	}
	for _, tc := range plasmaChecks {
		got, err := cc.GetChainPlasma(tc.addr, tc.h)
		if err != nil {
			t.Fatalf("GetChainPlasma(h=%d): %v", tc.h, err)
		}
		assertUint256(t, "GetChainPlasma", got, tc.want)
	}

	// Verify GetSporkRaw and GetAllSporksRaw across create/update/delete transitions.
	raw, ok, err := cc.GetSporkRaw(sporkA, 6)
	if err != nil || !ok || !bytes.Equal(raw, []byte("sporkA-v1")) {
		t.Fatalf("GetSporkRaw(sporkA, 6) = (%q, %v, %v), want sporkA-v1", raw, ok, err)
	}
	raw, ok, err = cc.GetSporkRaw(sporkA, 11)
	if err != nil || !ok || !bytes.Equal(raw, []byte("sporkA-v2")) {
		t.Fatalf("GetSporkRaw(sporkA, 11) = (%q, %v, %v), want sporkA-v2", raw, ok, err)
	}
	if raw, ok, err := cc.GetSporkRaw(sporkA, 12); err != nil || ok || raw != nil {
		t.Fatalf("GetSporkRaw(sporkA, 12) = (%q, %v, %v), want absent", raw, ok, err)
	}

	allAt11, err := cc.GetAllSporksRaw(11)
	if err != nil {
		t.Fatalf("GetAllSporksRaw(11): %v", err)
	}
	if len(allAt11) != 2 || !bytes.Equal(allAt11[sporkA], []byte("sporkA-v2")) || !bytes.Equal(allAt11[sporkB], []byte("sporkB-v2")) {
		t.Fatalf("GetAllSporksRaw(11) = %v, want sporkA-v2 and sporkB-v2", allAt11)
	}

	allAt15, err := cc.GetAllSporksRaw(15)
	if err != nil {
		t.Fatalf("GetAllSporksRaw(15): %v", err)
	}
	if len(allAt15) != 1 || !bytes.Equal(allAt15[sporkB], []byte("sporkB-v2")) {
		t.Fatalf("GetAllSporksRaw(15) = %v, want only sporkB-v2", allAt15)
	}

	// Clean lifecycle shutdown and zero leaked Pebble snapshots.
	if err := cc.Close(); err != nil {
		t.Fatalf("cc.Close: %v", err)
	}
	if err := nomStore.Close(); err != nil {
		t.Fatalf("nomStore.Close: %v", err)
	}
	if snaps := cacheDB.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("leaked cacheDB snapshots before Close: %d", snaps)
	}
	if snaps := nomDB.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("leaked nomDB snapshots before Close: %d", snaps)
	}
	if err := cacheDB.Close(); err != nil {
		t.Fatalf("cacheDB.Close: %v", err)
	}
	if err := nomDB.Close(); err != nil {
		t.Fatalf("nomDB.Close: %v", err)
	}
}

func TestChainCachePebbleDeleteMarkersPruneReopenPopAndDivergenceRebuild(t *testing.T) {
	baseDir := t.TempDir()
	nomDir := filepath.Join(baseDir, "nom")
	cacheDir := filepath.Join(baseDir, "cache")

	shared := pebble.NewSharedCache(16 << 20)
	defer shared.Unref()

	cfg := pebble.DefaultConfig(shared)
	cfg.MemTableSize = 4 << 20

	nomDB, err := pebble.Open(nomDir, cfg)
	if err != nil {
		t.Fatalf("Open nomDB: %v", err)
	}
	cacheDB, err := pebble.Open(cacheDir, cfg)
	if err != nil {
		_ = nomDB.Close()
		t.Fatalf("Open cacheDB: %v", err)
	}

	nomStore, err := storage.NewVersionedStore(nomDB.AsKVEngine(), storage.DefaultVersionedOptions())
	if err != nil {
		_ = cacheDB.Close()
		_ = nomDB.Close()
		t.Fatalf("NewVersionedStore(nom): %v", err)
	}

	cc, err := cache.NewChainCache(cacheDB.AsKVEngine())
	if err != nil {
		_ = nomStore.Close()
		_ = cacheDB.Close()
		_ = nomDB.Close()
		t.Fatalf("NewChainCache: %v", err)
	}

	alice := testAddr(0x11)
	bob := testAddr(0x22)
	qsrAlice := cache.NomBeneficiaryQsrKey(alice)
	qsrBob := cache.NomBeneficiaryQsrKey(bob)
	plasmaAlice := cache.NomChainPlasmaKey(alice)

	// Populate heights 1..10 onto both nomStore and ChainCache.
	for h := uint64(1); h <= 10; h++ {
		p := storage.NewPatch()
		switch h {
		case 1:
			p.Put(qsrAlice[:], amountBytes32(100))
			p.Put(qsrBob[:], amountBytes32(111))
		case 2:
			p.Put(plasmaAlice[:], amountBytes32(20))
		case 3:
			p.Put(qsrAlice[:], amountBytes32(300))
		case 4:
			p.Put(plasmaAlice[:], amountBytes32(40))
			p.Put(qsrBob[:], amountBytes32(444))
		case 5:
			p.Put(qsrAlice[:], amountBytes32(500))
		case 6:
			p.Put(plasmaAlice[:], amountBytes32(60))
		case 7:
			p.Delete(qsrAlice[:]) // empty-slice zero-marker at h=7
		case 8:
			p.Delete(plasmaAlice[:]) // empty-slice zero-marker at h=8
			p.Put(qsrBob[:], amountBytes32(888))
		case 9:
			p.Put(qsrAlice[:], amountBytes32(900))
		}
		hash := testHash('A', h)
		if err := nomStore.Add(h, hash, p); err != nil {
			t.Fatalf("nomStore.Add(%d): %v", h, err)
		}
		if err := cc.Add(h, hash, p); err != nil {
			t.Fatalf("cc.Add(%d): %v", h, err)
		}
	}

	// Prune alice with ackHeight=5: must drop QSR {1,3} while keeping baseline 5 (500)
	// and >5 {7,9}, drop ChainPlasma {2} while keeping baseline 4 (40) and >5 {6,8},
	// and leave bob untouched.
	if err := cc.PruneAccountCache(alice, 5); err != nil {
		t.Fatalf("PruneAccountCache(alice, 5): %v", err)
	}

	// Advance both stores through empty heights 11..105 via AddCoalescedBatch.
	emptySteps := make([]cache.CoalescedCacheStep, 0, 95)
	for h := uint64(11); h <= 105; h++ {
		hash := testHash('A', h)
		p := storage.NewPatch()
		if err := nomStore.Add(h, hash, p); err != nil {
			t.Fatalf("nomStore.Add(%d): %v", h, err)
		}
		emptySteps = append(emptySteps, cache.CoalescedCacheStep{Height: h, Hash: hash, Patch: p})
	}
	if err := cc.AddCoalescedBatch(emptySteps); err != nil {
		t.Fatalf("cc.AddCoalescedBatch(11..105): %v", err)
	}

	// Persist through Flush + Compact + full Close & Reopen on disk.
	if err := cacheDB.Flush(); err != nil {
		t.Fatalf("cacheDB.Flush: %v", err)
	}
	if err := cacheDB.Compact(nil, nil); err != nil {
		t.Fatalf("cacheDB.Compact: %v", err)
	}
	if err := cc.Close(); err != nil {
		t.Fatalf("cc.Close before reopen: %v", err)
	}
	if snaps := cacheDB.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("leaked cacheDB snapshots before reopen: %d", snaps)
	}
	if err := cacheDB.Close(); err != nil {
		t.Fatalf("cacheDB.Close before reopen: %v", err)
	}

	cacheDB, err = pebble.Open(cacheDir, cfg)
	if err != nil {
		t.Fatalf("Reopen cacheDB: %v", err)
	}
	countingEng := &countingKVEngine{KVEngine: cacheDB.AsKVEngine()}
	cc, err = cache.NewChainCache(countingEng)
	if err != nil {
		t.Fatalf("Reopen ChainCache: %v", err)
	}

	if cc.Height() != 105 || cc.Hash() != testHash('A', 105) {
		t.Fatalf("reopened ChainCache frontier = (%d, %x), want (105, %x)", cc.Height(), cc.Hash(), testHash('A', 105))
	}

	// Verify baseline preservation, pruned history, delete markers, and bob isolation after reopen.
	got, err := cc.GetBeneficiaryFusedQsr(alice, 3)
	if err != nil {
		t.Fatalf("alice QSR h=3: %v", err)
	}
	assertUint256(t, "pruned alice QSR h=3", got, 0)

	got, err = cc.GetBeneficiaryFusedQsr(alice, 5)
	if err != nil {
		t.Fatalf("alice QSR h=5: %v", err)
	}
	assertUint256(t, "preserved baseline alice QSR h=5", got, 500)

	got, err = cc.GetBeneficiaryFusedQsr(alice, 7)
	if err != nil {
		t.Fatalf("alice QSR h=7: %v", err)
	}
	assertUint256(t, "delete-marker alice QSR h=7", got, 0)

	got, err = cc.GetBeneficiaryFusedQsr(alice, 9)
	if err != nil {
		t.Fatalf("alice QSR h=9: %v", err)
	}
	assertUint256(t, "post-readd alice QSR h=9", got, 900)

	got, err = cc.GetChainPlasma(alice, 2)
	if err != nil {
		t.Fatalf("alice plasma h=2: %v", err)
	}
	assertUint256(t, "pruned alice plasma h=2", got, 0)

	got, err = cc.GetChainPlasma(alice, 4)
	if err != nil {
		t.Fatalf("alice plasma h=4: %v", err)
	}
	assertUint256(t, "preserved baseline alice plasma h=4", got, 40)

	got, err = cc.GetChainPlasma(alice, 8)
	if err != nil {
		t.Fatalf("alice plasma h=8: %v", err)
	}
	assertUint256(t, "delete-marker alice plasma h=8", got, 0)

	for _, pair := range [][2]uint64{{1, 111}, {4, 444}, {8, 888}} {
		got, err := cc.GetBeneficiaryFusedQsr(bob, pair[0])
		if err != nil {
			t.Fatalf("bob QSR h=%d: %v", pair[0], err)
		}
		assertUint256(t, "unpruned bob QSR", got, pair[1])
	}

	// Pop 10 -> 8 (reverting alice's h=9 re-add): h=7 zero-marker must hold at h=8.
	if err := cc.PopTo(8); err != nil {
		t.Fatalf("cc.PopTo(8): %v", err)
	}
	got, err = cc.GetBeneficiaryFusedQsr(alice, 10)
	if err != nil {
		t.Fatalf("alice QSR after PopTo(8): %v", err)
	}
	assertUint256(t, "alice QSR after PopTo(8)", got, 0)

	// Pop 8 -> 6 (reverting h=7 QSR delete and h=8 ChainPlasma delete): prior non-zero values restore!
	if err := cc.PopTo(6); err != nil {
		t.Fatalf("cc.PopTo(6): %v", err)
	}
	got, err = cc.GetBeneficiaryFusedQsr(alice, 10)
	if err != nil {
		t.Fatalf("alice QSR after PopTo(6): %v", err)
	}
	assertUint256(t, "alice QSR restored after PopTo(6)", got, 500)

	got, err = cc.GetChainPlasma(alice, 10)
	if err != nil {
		t.Fatalf("alice plasma after PopTo(6): %v", err)
	}
	assertUint256(t, "alice plasma restored after PopTo(6)", got, 60)

	// Build > 100-height divergence: common ancestor is height 6; cc advances on forkB to 115 (109 > 100),
	// while nomStore reorgs to canonC from height 7..120.
	if err := nomStore.PopTo(6); err != nil {
		t.Fatalf("nomStore.PopTo(6): %v", err)
	}
	for h := uint64(7); h <= 115; h++ {
		p := storage.NewPatch()
		if h == 50 {
			p.Put(qsrAlice[:], amountBytes32(999999))
		}
		if err := cc.Add(h, testHash('B', h), p); err != nil {
			t.Fatalf("forkB cc.Add(%d): %v", h, err)
		}
	}
	for h := uint64(7); h <= 120; h++ {
		p := storage.NewPatch()
		switch h {
		case 15:
			p.Put(qsrAlice[:], amountBytes32(1500))
		case 60:
			p.Delete(qsrAlice[:])
		case 120:
			p.Put(qsrBob[:], amountBytes32(12000))
		}
		if err := nomStore.Add(h, testHash('C', h), p); err != nil {
			t.Fatalf("canonC nomStore.Add(%d): %v", h, err)
		}
	}

	// Init() must detect >100-height divergence, wipe cache via ResetAll(), rebuild 1..120,
	// and call Compact(nil, nil) strictly once on disk.
	src := &nomVersionedSource{store: nomStore}
	backfilled, err := cc.Init(src)
	if err != nil {
		t.Fatalf("divergence Init: %v", err)
	}
	if backfilled != 120 {
		t.Fatalf("divergence backfilled = %d, want 120", backfilled)
	}
	if got := countingEng.compacts.Load(); got != 1 {
		t.Fatalf("divergence Compact() count = %d, want 1", got)
	}
	if cc.Height() != 120 || cc.Hash() != testHash('C', 120) {
		t.Fatalf("post-rebuild frontier = (%d, %x), want (120, %x)", cc.Height(), cc.Hash(), testHash('C', 120))
	}

	// Verify full rebuild restored canonical heights (including previously pruned h=1/h=3) and erased forkB (h=50).
	for _, tc := range []struct {
		addr types.Address
		h    uint64
		want uint64
	}{
		{alice, 1, 100},
		{alice, 3, 300},
		{alice, 15, 1500},
		{alice, 50, 1500}, // forkB's 999999 must be completely gone
		{alice, 60, 0},    // canonC delete marker at h=60
		{alice, 120, 0},
		{bob, 119, 444},
		{bob, 120, 12000},
	} {
		got, err := cc.GetBeneficiaryFusedQsr(tc.addr, tc.h)
		if err != nil {
			t.Fatalf("post-rebuild QSR(h=%d): %v", tc.h, err)
		}
		assertUint256(t, "post-rebuild QSR", got, tc.want)
	}

	// Clean shutdown and strict zero leaked snapshot checks before Close() + SharedCache.Unref().
	if err := cc.Close(); err != nil {
		t.Fatalf("final cc.Close: %v", err)
	}
	if err := nomStore.Close(); err != nil {
		t.Fatalf("final nomStore.Close: %v", err)
	}
	if snaps := cacheDB.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("leaked cacheDB snapshots at end: %d", snaps)
	}
	if snaps := nomDB.Metrics().Snapshots.Count; snaps != 0 {
		t.Fatalf("leaked nomDB snapshots at end: %d", snaps)
	}
	if err := cacheDB.Close(); err != nil {
		t.Fatalf("final cacheDB.Close: %v", err)
	}
	if err := nomDB.Close(); err != nil {
		t.Fatalf("final nomDB.Close: %v", err)
	}
}
