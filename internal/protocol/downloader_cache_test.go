package protocol

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Regression tests for LUP-185 (issue #48): the block cache byte cap must hold
// for every block at any cache size, eviction must loop until the block fits,
// the next block to import must never stall or be evicted, and blockCacheBytes
// must stay exact.

const mib = int64(1 << 20)

// cacheTestData backs the Data of every test block, so multi-MiB blocks share
// one lazily committed allocation.
var cacheTestData = sync.OnceValue(func() []byte {
	return make([]byte, BlockCacheMaxBytes+16*mib)
})

func cacheTestHash(i uint64) types.Hash {
	var h types.Hash
	h[0] = 0xcc
	binary.BigEndian.PutUint64(h[24:32], i)
	return h
}

func cacheTestNodeID(n byte) p2p.NodeID {
	var id p2p.NodeID
	id[0] = 0xdd
	id[63] = n
	return id
}

// cacheTestBlock returns a block for hash h that claims height and whose cache
// size estimate is exactly size bytes.
func cacheTestBlock(t testing.TB, h types.Hash, height uint64, size int64) *nom.DetailedMomentum {
	t.Helper()
	dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{
		Hash:   h,
		Height: height,
		Data:   cacheTestData()[:size-512],
	}}
	if got := estimateDetailedMomentumBytes(dm); got != size {
		t.Fatalf("estimate = %d, want %d", got, size)
	}
	return dm
}

// trustDeliveries turns off d's delivery check (LUP-184). The cache tests stand
// synthetic hashes in for momentum hashes, and a body may claim a height other
// than the one its hash is queued at, as a block listed at the wrong height by
// a lying origin does. Only cache budgeting is under test here;
// downloader_attribution_internal_test.go covers the delivery check.
func trustDeliveries(d *Downloader) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.verifyDelivered = func(*nom.DetailedMomentum) error { return nil }
}

// cacheHarness drives a Downloader's cache directly. Position i of the queue
// holds hashes[i] at height base+i.
type cacheHarness struct {
	t      *testing.T
	d      *Downloader
	clock  *common.MockClock
	peer   p2p.NodeID
	base   uint64
	hashes []types.Hash
	pos    map[types.Hash]int
}

func newCacheHarness(t *testing.T, n int) *cacheHarness {
	t.Helper()
	clock := common.NewMockClock(time.Unix(1_700_000_000, 0).UTC())
	c := &cacheHarness{
		t:     t,
		d:     NewDownloader(DownloaderConfig{Clock: clock}),
		clock: clock,
		peer:  cacheTestNodeID(1),
		base:  1_000,
		pos:   make(map[types.Hash]int, n),
	}
	for i := 0; i < n; i++ {
		h := cacheTestHash(uint64(i))
		c.hashes = append(c.hashes, h)
		c.pos[h] = i
	}
	trustDeliveries(c.d)
	c.d.mu.Lock()
	c.d.syncing = true
	c.d.sessionOrigin = c.peer
	c.d.mu.Unlock()
	c.queueHashes(c.base, c.hashes)
	c.check()
	return c
}

// queueHashes delivers hashes (ascending from height from) the way a peer
// answers GetBlockHashesFromNumber: newest first, to an open header slot.
func (c *cacheHarness) queueHashes(from uint64, hashes []types.Hash) int {
	c.t.Helper()
	c.d.mu.Lock()
	c.d.headerQueue = append(c.d.headerQueue, &headerSlot{
		fromHeight: from,
		count:      uint64(len(hashes)),
		peerID:     c.peer,
		sentAt:     c.d.clock.Now(),
	})
	c.d.mu.Unlock()
	newestFirst := slices.Clone(hashes)
	slices.Reverse(newestFirst)
	return c.d.DeliverHashes(c.peer, newestFirst)
}

// deliverClaiming hands the block at queue position pos to DeliverBlocks as
// the reply to a request for it, with a body that claims height claimed, and
// checks the cache invariants afterwards.
func (c *cacheHarness) deliverClaiming(pos int, claimed uint64, size int64) {
	c.t.Helper()
	h := c.hashes[pos]
	c.request(h)
	dm := cacheTestBlock(c.t, h, claimed, size)
	c.d.DeliverBlocks(c.peer, []*nom.DetailedMomentum{dm})
	c.check()
}

// request records a GetBlocksMsg for h to the harness peer, as the scheduler
// would, unless one is already in flight. DeliverBlocks then sees a reply that
// answers a request (#47 accepts nothing else).
func (c *cacheHarness) request(h types.Hash) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if req, ok := c.d.pendingBlocks[h]; ok && req.peerID == c.peer {
		return
	}
	req := &blockReq{peerID: c.peer, hashes: []types.Hash{h}, sentAt: c.d.clock.Now()}
	c.d.peerBlockReqs[c.peer] = append(c.d.peerBlockReqs[c.peer], req)
	c.d.pendingBlocks[h] = req
}

func (c *cacheHarness) deliver(pos int, size int64) {
	c.t.Helper()
	c.deliverClaiming(pos, c.base+uint64(pos), size)
}

func (c *cacheHarness) cachedPositions() []int {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	var out []int
	for h := range c.d.blockCache {
		out = append(out, c.pos[h])
	}
	slices.Sort(out)
	return out
}

func (c *cacheHarness) cacheBytes() int64 {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	return c.d.blockCacheBytes
}

func (c *cacheHarness) deferredPositions() []int {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	var out []int
	for h := range c.d.deferredFetchesLocked(len(c.d.blockOrder)) {
		out = append(out, c.pos[h])
	}
	slices.Sort(out)
	return out
}

func (c *cacheHarness) pop(limit int) []types.Hash {
	c.t.Helper()
	c.d.mu.Lock()
	ready := c.d.takeReadyPrefixLocked(limit)
	c.d.mu.Unlock()
	c.check()
	var hashes []types.Hash
	for _, rb := range ready {
		hashes = append(hashes, rb.hash)
	}
	return hashes
}

// schedule runs the block scheduler once with origin as the session origin,
// sends the planned requests outside mu as the sync loop does, and returns the
// queue positions requested, in request order.
func (c *cacheHarness) schedule(origin SyncPeer) []int {
	c.t.Helper()
	c.d.mu.Lock()
	jobs := c.d.scheduleBlockFetchesLocked(origin, c.d.clock.Now())
	c.d.mu.Unlock()
	var positions []int
	for _, job := range jobs {
		if err := job.peer.RequestBlocks(job.hashes); err != nil {
			c.t.Fatalf("RequestBlocks: %v", err)
		}
		for _, h := range job.hashes {
			positions = append(positions, c.pos[h])
		}
	}
	c.check()
	return positions
}

// recordingPeer records the hashes it is asked for and never replies.
type recordingPeer struct {
	id        p2p.NodeID
	requested [][]types.Hash
}

func (p *recordingPeer) ID() p2p.NodeID                               { return p.id }
func (p *recordingPeer) Head() (types.Hash, uint64)                   { return types.Hash{}, 1 << 40 }
func (p *recordingPeer) RequestHashes(types.Hash, uint64) error       { return nil }
func (p *recordingPeer) RequestHashesFromNumber(uint64, uint64) error { return nil }
func (p *recordingPeer) Disconnect(p2p.DiscReason)                    {}
func (p *recordingPeer) RequestBlocks(hashes []types.Hash) error {
	p.requested = append(p.requested, slices.Clone(hashes))
	return nil
}

func (c *cacheHarness) check() {
	c.t.Helper()
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if err := cacheInvariantErrLocked(c.d); err != nil {
		c.t.Fatal(err)
	}
}

// cacheInvariantErrLocked checks the cache accounting and admission
// invariants. The caller holds d.mu.
func cacheInvariantErrLocked(d *Downloader) error {
	var sum int64
	for h, cb := range d.blockCache {
		sum += cb.bytes
		if want := d.blockBytes(cb.dm); cb.bytes != want {
			return fmt.Errorf("cached %x charged %d bytes, estimate is %d", h[:4], cb.bytes, want)
		}
		if qh, ok := d.hashQueueSet[h]; !ok || qh != cb.height {
			return fmt.Errorf("cached %x at height %d is not queued at that height (queued=%v %d)", h[:4], cb.height, ok, qh)
		}
	}
	if sum != d.blockCacheBytes {
		return fmt.Errorf("blockCacheBytes = %d, sum of cached entries = %d", d.blockCacheBytes, sum)
	}
	if len(d.hashQueueSet) != len(d.blockOrder) {
		return fmt.Errorf("hashQueueSet has %d hashes, blockOrder has %d", len(d.hashQueueSet), len(d.blockOrder))
	}
	for _, qh := range d.blockOrder {
		if got, ok := d.hashQueueSet[qh.hash]; !ok || got != qh.height {
			return fmt.Errorf("blockOrder hash %x at %d missing from hashQueueSet (%v %d)", qh.hash[:4], qh.height, ok, got)
		}
	}
	for h := range d.uncachedSize {
		if _, ok := d.hashQueueSet[h]; !ok {
			return fmt.Errorf("uncachedSize holds unqueued hash %x", h[:4])
		}
		if _, ok := d.blockCache[h]; ok {
			return fmt.Errorf("uncachedSize holds cached hash %x", h[:4])
		}
	}
	if len(d.blockCache) > BlockCacheLimit {
		return fmt.Errorf("blockCache holds %d blocks, limit %d", len(d.blockCache), BlockCacheLimit)
	}
	if d.blockCacheBytes > BlockCacheMaxBytes {
		// Only the next block to import may exceed the cap, and only alone.
		if len(d.blockCache) != 1 || len(d.blockOrder) == 0 {
			return fmt.Errorf("blockCacheBytes %d > cap %d with %d cached blocks", d.blockCacheBytes, BlockCacheMaxBytes, len(d.blockCache))
		}
		if _, ok := d.blockCache[d.blockOrder[0].hash]; !ok {
			return fmt.Errorf("blockCacheBytes %d > cap %d held by a block other than the head of line", d.blockCacheBytes, BlockCacheMaxBytes)
		}
	}
	return nil
}

func posRange(lo, hi int) []int {
	var out []int
	for i := lo; i <= hi; i++ {
		out = append(out, i)
	}
	return out
}

func wantPositions(t *testing.T, what string, got, want []int) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

// Before the fix the byte cap was skipped while the cache held fewer than
// HeadOfLinePrioritySlots (512) blocks, so a few hundred large out-of-order
// blocks could retain gigabytes.
func TestBlockCacheByteCapHoldsBelowHeadOfLineSlotCount(t *testing.T) {
	const n = 300 // all deliveries stay well under HeadOfLinePrioritySlots
	const size = 8 * mib

	t.Run("ascending", func(t *testing.T) {
		c := newCacheHarness(t, n)
		for pos := 1; pos < n; pos++ { // position 0 never arrives: all out of order
			c.deliver(pos, size)
		}
		// 8 x 8 MiB is exactly the cap; nothing above position 8 can evict room.
		wantPositions(t, "cached", c.cachedPositions(), posRange(1, 8))
		if got := c.cacheBytes(); got != BlockCacheMaxBytes {
			t.Fatalf("blockCacheBytes = %d, want %d", got, BlockCacheMaxBytes)
		}
		// Refused blocks are not requested again until they could fit.
		wantPositions(t, "deferred", c.deferredPositions(), posRange(9, n-1))
	})

	t.Run("descending", func(t *testing.T) {
		c := newCacheHarness(t, n)
		for pos := n - 1; pos >= 1; pos-- {
			c.deliver(pos, size)
		}
		// Each lower block displaces the highest cached one.
		wantPositions(t, "cached", c.cachedPositions(), posRange(1, 8))
		if got := c.cacheBytes(); got != BlockCacheMaxBytes {
			t.Fatalf("blockCacheBytes = %d, want %d", got, BlockCacheMaxBytes)
		}
		// Evicted blocks are not requested again until they could fit.
		wantPositions(t, "deferred", c.deferredPositions(), posRange(9, n-1))
	})
}

// Before the fix one over-cap delivery evicted at most one block.
func TestBlockCacheEvictsInLoopUntilBlockFits(t *testing.T) {
	c := newCacheHarness(t, 200)
	for pos := 100; pos < 164; pos++ {
		c.deliver(pos, 1*mib)
	}
	wantPositions(t, "cached", c.cachedPositions(), posRange(100, 163))
	if got := c.cacheBytes(); got != BlockCacheMaxBytes {
		t.Fatalf("blockCacheBytes = %d, want %d", got, BlockCacheMaxBytes)
	}

	// 64 MiB - k MiB + (20 MiB + 1) <= 64 MiB needs k = 21 evictions, highest first.
	c.deliver(5, 20*mib+1)
	wantPositions(t, "cached", c.cachedPositions(), append([]int{5}, posRange(100, 142)...))
	if got, want := c.cacheBytes(), 43*mib+20*mib+1; got != want {
		t.Fatalf("blockCacheBytes = %d, want %d", got, want)
	}
	// 63 MiB + 1 is cached below each evicted 1 MiB block, so none can fit yet.
	wantPositions(t, "deferred", c.deferredPositions(), posRange(143, 163))
}

func TestBlockCacheRefusesWithoutEvictingWhenRoomCannotBeMade(t *testing.T) {
	c := newCacheHarness(t, 100)
	var even []int
	for pos := 10; pos <= 28; pos += 2 {
		c.deliver(pos, 6*mib)
		even = append(even, pos)
	}
	wantPositions(t, "cached", c.cachedPositions(), even)

	// Evicting 22..28 frees 24 MiB: 60 - 24 + 40 > 64, so nothing may be evicted.
	c.deliver(21, 40*mib)
	wantPositions(t, "cached after refusal", c.cachedPositions(), even)
	if got := c.cacheBytes(); got != 60*mib {
		t.Fatalf("blockCacheBytes = %d, want %d", got, 60*mib)
	}
	wantPositions(t, "deferred", c.deferredPositions(), []int{21})

	// Evicting only 28 frees enough for 9 MiB at 27: 60 - 6 + 9 <= 64.
	c.deliver(27, 9*mib)
	wantPositions(t, "cached after admission", c.cachedPositions(), []int{10, 12, 14, 16, 18, 20, 22, 24, 26, 27})
	if got := c.cacheBytes(); got != 63*mib {
		t.Fatalf("blockCacheBytes = %d, want %d", got, 63*mib)
	}
}

func TestBlockCacheHeadOfLineLiveness(t *testing.T) {
	t.Run("large next block evicts above it and imports", func(t *testing.T) {
		c := newCacheHarness(t, 100)
		for pos := 1; pos <= 60; pos++ {
			c.deliver(pos, 1*mib)
		}
		// A 10 MiB block at position 1 would be refused: only 2..60 are above it
		// and 4 MiB is free, but the refusal must not stall the next block.
		c.deliver(0, 10*mib)
		wantPositions(t, "cached", c.cachedPositions(), posRange(0, 54))
		if got := c.cacheBytes(); got != BlockCacheMaxBytes {
			t.Fatalf("blockCacheBytes = %d, want %d", got, BlockCacheMaxBytes)
		}
		popped := c.pop(MaxBlockProcess)
		if want := c.hashes[:55]; !slices.Equal(popped, want) {
			t.Fatalf("popped %d hashes, want positions 0..54 in order", len(popped))
		}
		if got := c.cacheBytes(); got != 0 {
			t.Fatalf("blockCacheBytes after pop = %d, want 0", got)
		}
	})

	t.Run("next block larger than the whole cap is admitted alone", func(t *testing.T) {
		c := newCacheHarness(t, 20)
		for pos := 1; pos <= 10; pos++ {
			c.deliver(pos, 1*mib)
		}
		huge := BlockCacheMaxBytes + 1*mib
		c.deliver(0, huge)
		wantPositions(t, "cached", c.cachedPositions(), []int{0})
		if got := c.cacheBytes(); got != huge {
			t.Fatalf("blockCacheBytes = %d, want %d", got, huge)
		}

		// Nothing else fits beside it, and it is never evicted. Refused 1 and
		// evicted 2..10 all wait for it to drain.
		c.deliver(1, 1*mib)
		wantPositions(t, "cached", c.cachedPositions(), []int{0})
		wantPositions(t, "deferred", c.deferredPositions(), posRange(1, 10))

		if popped := c.pop(MaxBlockProcess); !slices.Equal(popped, c.hashes[:1]) {
			t.Fatalf("popped %d hashes, want only position 0", len(popped))
		}
		// Position 1 is now next in line: no longer deferred, and admitted.
		wantPositions(t, "deferred after pop", c.deferredPositions(), nil)
		c.deliver(1, 1*mib)
		wantPositions(t, "cached after pop", c.cachedPositions(), []int{1})
	})

	t.Run("deferred successor above the whole cap is requested once it is next", func(t *testing.T) {
		c := newCacheHarness(t, 4)
		origin := &recordingPeer{id: c.peer}
		c.d.mu.Lock()
		c.d.originVerified = true
		c.d.mu.Unlock()

		huge := BlockCacheMaxBytes + 1*mib
		c.deliver(0, 1*mib)
		c.deliver(1, huge) // refused: not next, and 1 MiB is cached below it
		wantPositions(t, "cached", c.cachedPositions(), []int{0})
		wantPositions(t, "deferred", c.deferredPositions(), []int{1})
		wantPositions(t, "requested while deferred", c.schedule(origin), []int{2, 3})

		// Position 0 imports; position 1 becomes the next block to import. Its
		// recorded size can never fit beside anything, yet it must be requested.
		if popped := c.pop(MaxBlockProcess); !slices.Equal(popped, c.hashes[:1]) {
			t.Fatalf("popped %d hashes, want only position 0", len(popped))
		}
		wantPositions(t, "deferred after pop", c.deferredPositions(), nil)
		wantPositions(t, "requested once next", c.schedule(origin), []int{1})
		if n := len(origin.requested); n != 2 || !slices.Equal(origin.requested[n-1], c.hashes[1:2]) {
			t.Fatalf("RequestBlocks calls = %v, want the last one to ask for position 1 alone", origin.requested)
		}

		c.deliver(1, huge)
		wantPositions(t, "cached once delivered", c.cachedPositions(), []int{1})
		if got := c.cacheBytes(); got != huge {
			t.Fatalf("blockCacheBytes = %d, want %d", got, huge)
		}
	})

	t.Run("peer-claimed height cannot evict the next block", func(t *testing.T) {
		c := newCacheHarness(t, 100)
		c.deliver(0, 30*mib)
		below := c.base - 1 // claims to sit below the next needed block

		c.deliverClaiming(50, below, 40*mib)
		wantPositions(t, "cached", c.cachedPositions(), []int{0})

		c.deliverClaiming(40, below, 10*mib)
		wantPositions(t, "cached", c.cachedPositions(), []int{0, 40})
		c.d.mu.Lock()
		got := c.d.blockCache[c.hashes[40]].height
		c.d.mu.Unlock()
		if want := c.base + 40; got != want {
			t.Fatalf("cached height = %d, want queued height %d", got, want)
		}

		// A real lower block still displaces it.
		c.deliver(1, 30*mib)
		wantPositions(t, "cached", c.cachedPositions(), []int{0, 1})
	})
}

func TestBlockCacheBytesExactAcrossInsertEvictPopReset(t *testing.T) {
	const n = 400
	c := newCacheHarness(t, n)
	rng := rand.New(rand.NewPCG(48, 185))
	popped := 0
	for step := 0; step < 3_000 && popped < n; step++ {
		switch r := rng.IntN(100); {
		case r < 8:
			got := c.pop(1 + rng.IntN(MaxBlockProcess))
			if want := c.hashes[popped : popped+len(got)]; !slices.Equal(got, want) {
				t.Fatalf("step %d: pop returned a non-contiguous prefix", step)
			}
			popped += len(got)
			c.d.mu.Lock()
			for _, h := range got {
				if _, ok := c.d.inFlightImportSet[h]; !ok {
					c.d.mu.Unlock()
					t.Fatalf("step %d: popped hash not marked in flight", step)
				}
			}
			c.d.mu.Unlock()
		case r < 12 && popped < n:
			// Head of line, sometimes far larger than the cap.
			c.deliver(popped, 512+rng.Int64N(BlockCacheMaxBytes+8*mib))
		default:
			if popped >= n {
				continue
			}
			pos := popped + rng.IntN(n-popped)
			before := c.cacheBytes()
			wasCached := slices.Contains(c.cachedPositions(), pos)
			c.deliver(pos, 512+rng.Int64N(12*mib))
			if wasCached && c.cacheBytes() != before {
				t.Fatalf("step %d: duplicate delivery changed blockCacheBytes %d -> %d", step, before, c.cacheBytes())
			}
		}
	}

	// Overwrite refunds the replaced entry.
	c.d.mu.Lock()
	if len(c.d.blockOrder) > 0 {
		h := c.d.blockOrder[len(c.d.blockOrder)-1].hash
		qh := c.d.hashQueueSet[h]
		for _, size := range []int64{3 * mib, 512, 7*mib + 3} {
			before := c.d.blockCacheBytes
			old := c.d.blockCache[h].bytes
			c.d.cacheBlockLocked(h, cachedBlock{dm: cacheTestBlock(t, h, qh, size), height: qh, bytes: size})
			if got, want := c.d.blockCacheBytes, before-old+size; got != want {
				c.d.mu.Unlock()
				t.Fatalf("overwrite: blockCacheBytes = %d, want %d", got, want)
			}
		}
		c.d.uncacheBlockLocked(h)
	}
	c.d.mu.Unlock()
	c.check()

	c.d.mu.Lock()
	c.d.resetSessionLocked()
	empty := c.d.blockCacheBytes == 0 && len(c.d.blockCache) == 0 && len(c.d.uncachedSize) == 0 &&
		len(c.d.hashQueueSet) == 0 && len(c.d.blockOrder) == 0
	c.d.mu.Unlock()
	if !empty {
		t.Fatal("session reset left cache state behind")
	}
}

// A hash for an already-queued height used to enter hashQueueSet without a
// blockOrder slot. Once cached it was never popped, pinning its bytes.
func TestBlockCacheIgnoresHashesWithoutQueueSlot(t *testing.T) {
	c := newCacheHarness(t, 16)
	var rivals []types.Hash
	for i := 0; i < 16; i++ {
		rivals = append(rivals, cacheTestHash(10_000+uint64(i)))
	}
	c.queueHashes(c.base, rivals)
	c.check()

	// The reply answers a request, so only the missing queue slot keeps the
	// block out of the cache (an unsolicited reply is ignored outright).
	c.request(rivals[3])
	c.d.DeliverBlocks(c.peer, []*nom.DetailedMomentum{cacheTestBlock(t, rivals[3], c.base+3, 4*mib)})
	c.check()
	if got := c.cacheBytes(); got != 0 {
		t.Fatalf("blockCacheBytes = %d after delivering an unqueued hash, want 0", got)
	}
}

// cacheTestPeer serves a fixed chain synchronously from inside the sync loop.
type cacheTestPeer struct {
	id     p2p.NodeID
	d      *Downloader
	chain  []*nom.DetailedMomentum // chain[i] has height firstHeight+i
	first  uint64
	byHash map[types.Hash]*nom.DetailedMomentum
	// onReq runs on each GetBlocksMsg before the reply.
	onReq func(hashes []types.Hash)
	// reply picks the requested hashes the reply carries; nil means all.
	reply func(hashes []types.Hash) []types.Hash
	// after runs once the reply has been delivered.
	after func()
}

func (p *cacheTestPeer) ID() p2p.NodeID { return p.id }
func (p *cacheTestPeer) Head() (types.Hash, uint64) {
	tip := p.chain[len(p.chain)-1].Momentum
	return tip.Hash, tip.Height
}
func (p *cacheTestPeer) RequestHashes(types.Hash, uint64) error { return nil }
func (p *cacheTestPeer) RequestHashesFromNumber(from, count uint64) error {
	var out []types.Hash
	for h := from; h < from+count; h++ {
		if h >= p.first && h-p.first < uint64(len(p.chain)) {
			out = append(out, p.chain[h-p.first].Momentum.Hash)
		}
	}
	slices.Reverse(out)
	p.d.DeliverHashes(p.id, out)
	return nil
}
func (p *cacheTestPeer) RequestBlocks(hashes []types.Hash) error {
	if p.onReq != nil {
		p.onReq(hashes)
	}
	served := hashes
	if p.reply != nil {
		served = p.reply(hashes)
	}
	var out []*nom.DetailedMomentum
	for _, h := range served {
		out = append(out, p.byHash[h])
	}
	p.d.DeliverBlocks(p.id, out)
	if p.after != nil {
		p.after()
	}
	return nil
}
func (p *cacheTestPeer) Disconnect(p2p.DiscReason) {}

// largeSync syncs a chain of n blocks of size bytes each from one peer that
// answers synchronously, and watches the block cache after every reply.
type largeSync struct {
	t       *testing.T
	dl      *Downloader
	peer    *cacheTestPeer
	genesis uint64
	n       int

	headMu sync.Mutex
	curH   uint64
	cancel context.CancelFunc // ends the sync early once an invariant fails

	requested    int   // hashes requested
	deferredReqs int   // requested hashes the byte cap was certain to refuse
	sawDeferred  bool  // some fetch was deferred during the sync
	maxBytes     int64 // peak blockCacheBytes
	firstErr     error // first violated invariant

	// planned holds every request of the scheduling passes seen so far, and
	// refusals the hashes certain to be refused when the latest pass ran.
	planned  map[*blockReq]bool
	refusals map[types.Hash]bool
}

func newLargeSync(t *testing.T, n int, size int64) *largeSync {
	t.Helper()
	const genesisH = uint64(1)
	s := &largeSync{t: t, genesis: genesisH, n: n, curH: genesisH, planned: map[*blockReq]bool{}}
	genesis := cacheTestHash(1 << 40)
	curHash := genesis

	s.dl = NewDownloader(DownloaderConfig{
		Clock: common.NewMockClock(time.Unix(1_700_000_000, 0).UTC()),
		CurrentHead: func() (types.Hash, uint64) {
			s.headMu.Lock()
			defer s.headMu.Unlock()
			return curHash, s.curH
		},
		ImportBatch: func(_ context.Context, _ BatchAttribution, batch []*nom.DetailedMomentum) (ReorgOutcome, error) {
			s.headMu.Lock()
			defer s.headMu.Unlock()
			for _, dm := range batch {
				if dm.Momentum.Height != s.curH+1 || dm.Momentum.PreviousHash != curHash {
					return ReorgOutcome{}, ErrBatchNonContiguous
				}
				s.curH, curHash = dm.Momentum.Height, dm.Momentum.Hash
			}
			return ReorgOutcome{Imported: len(batch), NewHeight: s.curH, NewHash: curHash}, nil
		},
	})

	trustDeliveries(s.dl)

	s.peer = &cacheTestPeer{id: cacheTestNodeID(2), d: s.dl, first: genesisH + 1, byHash: map[types.Hash]*nom.DetailedMomentum{}}
	prev := genesis
	for i := 0; i < n; i++ {
		h := cacheTestHash(uint64(i))
		dm := cacheTestBlock(t, h, genesisH+1+uint64(i), size)
		dm.Momentum.PreviousHash = prev
		s.peer.chain = append(s.peer.chain, dm)
		s.peer.byHash[h] = dm
		prev = h
	}
	s.peer.onReq = s.onRequest
	s.peer.after = s.afterReply
	s.dl.RegisterPeer(s.peer)
	return s
}

// onRequest counts requests for hashes the byte cap was certain to refuse when
// the scheduler planned them, judged independently of deferredFetchesLocked.
// The peer answers synchronously, so replies to earlier requests of the same
// scheduling pass change the cache before later ones are sent; the judgement
// therefore uses the cache as the first request of each pass found it.
func (s *largeSync) onRequest(hashes []types.Hash) {
	s.requested += len(hashes)
	s.dl.mu.Lock()
	defer s.dl.mu.Unlock()
	if req := s.dl.pendingBlocks[hashes[0]]; !s.planned[req] {
		s.refusals = certainRefusalsLocked(s.dl)
		for _, r := range s.dl.peerBlockReqs[s.peer.id] {
			s.planned[r] = true
		}
	}
	for _, h := range hashes {
		if s.refusals[h] {
			s.deferredReqs++
		}
	}
}

// certainRefusalsLocked returns the queued hashes a delivery would certainly
// be refused for: not next in line, and their last refused size cannot fit
// beside the blocks cached below them.
func certainRefusalsLocked(d *Downloader) map[types.Hash]bool {
	out := make(map[types.Hash]bool)
	var cachedBelow int64
	for i, qh := range d.blockOrder {
		if cb, ok := d.blockCache[qh.hash]; ok {
			cachedBelow += cb.bytes
			continue
		}
		if size, ok := d.uncachedSize[qh.hash]; ok && i > 0 && cachedBelow+size > BlockCacheMaxBytes {
			out[qh.hash] = true
		}
	}
	return out
}

// afterReply checks the cache invariants and that no hash is left pending on
// a request that is no longer in flight: such a hash is never requested again
// before BlockHardTTL, which stalls a sync whose clock does not move.
func (s *largeSync) afterReply() {
	s.dl.mu.Lock()
	defer s.dl.mu.Unlock()
	if s.firstErr != nil {
		return
	}
	fail := func(err error) {
		s.firstErr = err
		s.cancel()
	}
	if err := cacheInvariantErrLocked(s.dl); err != nil {
		fail(err)
		return
	}
	for h, req := range s.dl.pendingBlocks {
		if !slices.Contains(s.dl.peerBlockReqs[req.peerID], req) {
			fail(fmt.Errorf("hash %x is pending on a request that is no longer in flight", h[:4]))
			return
		}
	}
	s.maxBytes = max(s.maxBytes, s.dl.blockCacheBytes)
	if len(s.dl.deferredFetchesLocked(len(s.dl.blockOrder))) > 0 {
		s.sawDeferred = true
	}
}

// nextToImport returns the hash at the front of the download queue.
func (s *largeSync) nextToImport() (types.Hash, bool) {
	s.dl.mu.Lock()
	defer s.dl.mu.Unlock()
	if len(s.dl.blockOrder) == 0 {
		return types.Hash{}, false
	}
	return s.dl.blockOrder[0].hash, true
}

func (s *largeSync) run() {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s.cancel = cancel
	err := s.dl.SynchroniseWith(ctx, s.peer)
	if s.firstErr != nil {
		s.t.Fatalf("invariant violated during sync: %v", s.firstErr)
	}
	if err != nil {
		s.t.Fatalf("SynchroniseWith: %v (imported to height %d of %d)", err, s.curH, s.genesis+uint64(s.n))
	}
	if want := s.genesis + uint64(s.n); s.curH != want {
		s.t.Fatalf("synced to height %d, want %d", s.curH, want)
	}
	if s.maxBytes > BlockCacheMaxBytes {
		s.t.Fatalf("blockCacheBytes peaked at %d, cap %d", s.maxBytes, BlockCacheMaxBytes)
	}
	if s.deferredReqs != 0 {
		s.t.Fatalf("requested %d blocks that the byte cap was certain to refuse", s.deferredReqs)
	}
}

// End to end: a chain of blocks that only fit a few at a time syncs without
// stalling, the cache stays within its cap, and refused blocks are not
// requested again before they could fit. The peer answers every request in
// full, in one reply.
func TestDownloaderSyncsLargeBlocksWithinByteCap(t *testing.T) {
	const size = 9 * mib // 7 fit in 64 MiB
	s := newLargeSync(t, 64, size)
	s.run()
	if !s.sawDeferred {
		t.Fatal("no fetch was ever deferred: the test did not exercise the byte cap")
	}
	t.Logf("synced %d x %d MiB blocks; %d hashes requested; peak cache %d MiB", s.n, size/mib, s.requested, s.maxBytes/mib)
}

// End to end with wire-sized replies: a 9 MiB block exceeds SoftResponseLimit,
// so a real peer answers each GetBlocksMsg with one block and the rest of the
// request must be reclaimed. The peer also holds back the next block to import
// for a while, so out-of-order blocks fill the cache and later ones are
// refused and deferred while requests keep completing partially.
func TestDownloaderSyncsLargeBlocksFromPartialReplies(t *testing.T) {
	const (
		size       = 9 * mib
		headDelays = 12 // > 7 blocks fit, so later out-of-order blocks are refused
	)
	if size <= SoftResponseLimit || size > int64(MaxMessageSize) {
		t.Fatalf("block size %d must exceed SoftResponseLimit and fit in one message", size)
	}
	s := newLargeSync(t, 64, size)
	delayed := 0
	s.peer.reply = func(hashes []types.Hash) []types.Hash {
		head, ok := s.nextToImport()
		pick := hashes[0]
		if ok && pick == head && delayed < headDelays && len(hashes) > 1 {
			delayed++
			pick = hashes[1]
		}
		return []types.Hash{pick}
	}
	s.run()
	if delayed != headDelays {
		t.Fatalf("held back the next block %d times, want %d", delayed, headDelays)
	}
	if !s.sawDeferred {
		t.Fatal("no fetch was ever deferred: the test did not exercise the byte cap")
	}
	t.Logf("synced %d x %d MiB blocks one per reply; %d hashes requested; peak cache %d MiB", s.n, size/mib, s.requested, s.maxBytes/mib)
}

// A hash for a height that already holds another hash is tolerated like a
// duplicate, but it is not progress: a reply of nothing else must neither
// refresh sessionProgress nor drop the origin.
func TestDownloaderHashHeightConflictsAreNotProgress(t *testing.T) {
	c := newCacheHarness(t, 16)
	c.d.mu.Lock()
	start := c.d.sessionProgress
	c.d.mu.Unlock()

	c.clock.Advance(10 * time.Second)
	var rivals []types.Hash
	for i := 0; i < 16; i++ {
		rivals = append(rivals, cacheTestHash(20_000+uint64(i)))
	}
	if added := c.queueHashes(c.base, rivals); added != 0 {
		t.Fatalf("all-conflict reply added %d hashes, want 0", added)
	}
	c.check()
	c.d.mu.Lock()
	progress, rejected := c.d.sessionProgress, c.d.originRejected
	c.d.mu.Unlock()
	if !progress.Equal(start) {
		t.Fatalf("all-conflict reply moved sessionProgress from %v to %v", start, progress)
	}
	if rejected {
		t.Fatal("all-conflict reply rejected the origin")
	}

	// A reply that also queues a new height is progress.
	c.clock.Advance(time.Second)
	fresh := cacheTestHash(30_000)
	if added := c.queueHashes(c.base+15, []types.Hash{rivals[15], fresh}); added != 1 {
		t.Fatalf("mixed reply added %d hashes, want 1", added)
	}
	c.check()
	c.d.mu.Lock()
	progress = c.d.sessionProgress
	c.d.mu.Unlock()
	if now := c.clock.Now(); !progress.Equal(now) {
		t.Fatalf("sessionProgress = %v after a reply with a new height, want %v", progress, now)
	}
}

// A head-of-line chunk used to keep collecting past position 511, so blocks
// beyond the head-of-line window were requested while the byte cache was full.
func TestBlockSchedulerStopsHeadOfLineScanAtBoundary(t *testing.T) {
	const n = HeadOfLinePrioritySlots + 200
	c := newCacheHarness(t, n)
	origin := &recordingPeer{id: c.peer}
	c.d.mu.Lock()
	c.d.originVerified = true
	c.d.mu.Unlock()

	// 8 x 8 MiB fills the byte cache.
	for pos := 0; pos < 8; pos++ {
		c.deliver(pos, 8*mib)
	}
	if got := c.cacheBytes(); got != BlockCacheMaxBytes {
		t.Fatalf("blockCacheBytes = %d, want %d", got, BlockCacheMaxBytes)
	}
	// Positions 8..499 are in flight with another peer, so the first
	// requestable position, 500, is close to the end of the window.
	other := cacheTestNodeID(9)
	c.d.mu.Lock()
	inFlight := &blockReq{peerID: other, hashes: slices.Clone(c.hashes[8:500]), sentAt: c.d.clock.Now()}
	c.d.peerBlockReqs[other] = []*blockReq{inFlight}
	for _, h := range inFlight.hashes {
		c.d.pendingBlocks[h] = inFlight
	}
	c.d.mu.Unlock()

	wantPositions(t, "requested with a full cache", c.schedule(origin), posRange(500, HeadOfLinePrioritySlots-1))

	// Once the cache drains, positions past the window are requested again.
	c.pop(MaxBlockProcess)
	got := c.schedule(origin)
	if len(got) == 0 || got[0] != HeadOfLinePrioritySlots {
		t.Fatalf("after the cache drained, requested %v; want a request starting at position %d", got, HeadOfLinePrioritySlots)
	}
}

// LUP-189 lets a block's size estimate saturate at math.MaxInt64. The LUP-185
// admission and deferral checks must then refuse or defer the block: a
// near-max sum must never wrap negative and pass for room.
func TestBlockCacheSaturatedSizeCannotWrapAdmissionOrDeferral(t *testing.T) {
	c := newCacheHarness(t, 10)
	saturated := map[types.Hash]bool{c.hashes[0]: true, c.hashes[3]: true}
	c.d.mu.Lock()
	c.d.blockBytes = func(dm *nom.DetailedMomentum) int64 {
		if saturated[dm.Momentum.Hash] {
			return math.MaxInt64
		}
		return estimateDetailedMomentumBytes(dm)
	}
	c.d.mu.Unlock()

	c.deliver(1, 1*mib)
	c.deliver(5, 1*mib)

	// Position 3 is not next in line and 1 MiB stays cached below it, so no
	// eviction can make room: 1 MiB + MaxInt64 must not wrap into an admission
	// that evicts position 5.
	c.deliver(3, 1*mib)
	wantPositions(t, "cached after saturated refusal", c.cachedPositions(), []int{1, 5})
	if got := c.cacheBytes(); got != 2*mib {
		t.Fatalf("blockCacheBytes = %d, want %d", got, 2*mib)
	}
	wantPositions(t, "deferred", c.deferredPositions(), []int{3})

	// The next block to import is admitted alone whatever its size.
	c.deliver(0, 1*mib)
	wantPositions(t, "cached", c.cachedPositions(), []int{0})
	if got := c.cacheBytes(); got != math.MaxInt64 {
		t.Fatalf("blockCacheBytes = %d, want saturation at math.MaxInt64", got)
	}

	// Nothing fits beside it: MaxInt64 + 1 MiB must not wrap either check.
	c.deliver(1, 1*mib)
	wantPositions(t, "cached beside saturated head", c.cachedPositions(), []int{0})
	wantPositions(t, "deferred behind saturated head", c.deferredPositions(), []int{1, 3, 5})

	if popped := c.pop(MaxBlockProcess); !slices.Equal(popped, c.hashes[:1]) {
		t.Fatalf("popped %d hashes, want only position 0", len(popped))
	}
	if got := c.cacheBytes(); got != 0 {
		t.Fatalf("blockCacheBytes after pop = %d, want 0", got)
	}
}
