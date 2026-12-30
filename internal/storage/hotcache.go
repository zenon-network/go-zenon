package storage

import (
	"sync"
	"sync/atomic"
)

const (
	// DefaultHotCacheBytes is the default total memory budget for HotStateCache (128 MiB).
	DefaultHotCacheBytes int64 = 128 << 20
	hotCacheNumShards          = 256
	hotCacheCounterMask        = 63
	hotCacheCounterCount       = hotCacheCounterMask + 1
	minShardBytes        int64 = 1024
)

// IsNomWriteOnceKey reports whether logicalKey matches one of Zenon's canonical
// write-once-shaped historical MomentumStore key layouts (spec/03 §4.2). It is
// the HotStateCache residency classifier: these keys are rarely re-read, so they
// stay out of the cache and reads fall through to the snapshot.
//
// Not every class here is strictly write-once: the sender-mailbox
// blockWhichReceives entry can be overwritten (see IsNomKnownNewKey). Use
// IsNomKnownNewKey, not this function, to decide whether a Put may skip reading
// the prior value when recording a rollback patch.
//
// Classes:
//   - [0x01] || momHash[32]                        (33B: momentum heightByHash)
//   - [0x02] || be_u64(momHeight)                  ( 9B: momentum entryByHeight)
//   - [0x03] || addr[20] || [0x01] || blkHash[32]  (54B: account heightByHash)
//   - [0x03] || addr[20] || [0x02] || be_u64(h)    (30B: account entryByHeight)
//   - [0x03] || addr[20] || [0x06] || sendHash[32] (54B: receivedBlockPrefix)
//   - [0x04] || addr[20] || [0x04] || sendHash[32] (54B: mailbox unreceivedBlockPrefix)
//   - [0x04] || addr[20] || [0x06] || sendHash[32] (54B: mailbox blockWhichReceives)
//   - [0x05] || blkHash[32]                        (33B: blockConfirmationHeightPrefix)
//   - [0x09] || blkHash[32]                        (33B: accountHeaderByHashPrefix)
//
// Mutable hot state ([0x00], [0x03]||addr||[0x00]/[0x03]/[0x04]/[0x05]/[0x07],
// [0x04]||addr||[0x05]/[0x07]/[0x08], [0x08]||addr) and non-nom keys return false.
func IsNomWriteOnceKey(logicalKey []byte) bool {
	switch len(logicalKey) {
	case 9:
		return logicalKey[0] == 0x02
	case 30:
		return logicalKey[0] == 0x03 && logicalKey[1] <= 0x01 && logicalKey[21] == 0x02
	case 33:
		b := logicalKey[0]
		return b == 0x01 || b == 0x05 || b == 0x09
	case 54:
		if logicalKey[1] > 0x01 {
			return false
		}
		if logicalKey[0] == 0x03 {
			return logicalKey[21] == 0x01 || logicalKey[21] == 0x06
		}
		if logicalKey[0] == 0x04 {
			return logicalKey[21] == 0x04 || logicalKey[21] == 0x06
		}
	}
	return false
}

// IsNomKnownNewKey reports whether logicalKey is a nom key that the protocol
// guarantees is absent from the committed store every time it is Put. For these
// keys VersionedStore records rollback Delete(k) without reading the prior value
// (VersionedOptions.KnownNewKey). A false positive would drop the prior value
// from the rollback patch, so the classifier must be exact.
//
// It is IsNomWriteOnceKey minus [0x04] || addr[20] || [0x06] || sendHash[32]
// (sender-mailbox blockWhichReceives). On mainnet below
// ReceiverMismatchEnforcementHeight (10,109,240) a send may be received by an
// account other than its ToAddress, and the double-receive guard is per
// receiving account. Two receives of one send therefore both write this key in
// the sender's mailbox, and the second write overwrites the first.
func IsNomKnownNewKey(logicalKey []byte) bool {
	if len(logicalKey) == 54 && logicalKey[0] == 0x04 && logicalKey[21] == 0x06 {
		return false
	}
	return IsNomWriteOnceKey(logicalKey)
}

// IsNomHotKey reports whether logicalKey belongs to a frequently re-read
// mutable state class suitable for HotStateCache residency (skipping write-once
// historical blobs/indexes so HotStateCache stays hot and compact).
func IsNomHotKey(logicalKey []byte) bool {
	return !IsNomWriteOnceKey(logicalKey)
}

// HotCacheStats reports point-in-time usage and lifetime counters for HotStateCache.
type HotCacheStats struct {
	Entries   int64
	Bytes     int64
	MaxBytes  int64
	Hits      uint64
	Misses    uint64
	Evictions uint64
}

type hotCacheNode struct {
	key      string
	val      []byte // immutable once inserted
	size     int64
	accessed atomic.Bool
	prev     *hotCacheNode
	next     *hotCacheNode
}

type hotCacheShard struct {
	// Lock-free hot slot checked before RLock so concurrent reads of shared
	// hot keys avoid even RWMutex readerCount cache-line bouncing.
	fast atomic.Pointer[hotCacheNode]
	_    [56]byte // isolate fast slot onto its own 64B cache line

	mu       sync.RWMutex // lock rank L6 (leaf); Get uses RLock-only
	maxBytes int64
	used     int64
	entries  map[string]*hotCacheNode
	head     *hotCacheNode // clock-sweep hand / oldest entry
	tail     *hotCacheNode // newest entry
	_        [16]byte      // pad shard away from adjacent shard's fast slot
}

type hotCounterStripe struct {
	hits      atomic.Uint64
	misses    atomic.Uint64
	evictions atomic.Uint64
	_         [40]byte // 64-byte cache-line padding
}

// HotStateCache is a 256-shard write-through cache for hot frontier state
// (account frontiers, balances, ZNN weights, active fusions, pending mailboxes)
// with bounded memory usage and write-once key filtering.
//
// Concurrency model (OWNERSHIP.tsv):
//   - Get / GetInto / ViewValue NEVER take an exclusive shard Lock: repeated
//     shared-key hits read a lock-free per-shard atomic pointer (zero mutexes),
//     and other hits use shard RLock + clock-sweep accessed bit (written only on
//     false -> true) with 64-stripe cache-line-padded stats counters.
//   - Put / Delete / ApplyPatch are driven by the single writer under L1/L5 and
//     rewind deterministically on VersionedStore.Pop() before publishing the
//     rolled-back FrontierView so stale values are never served after Pop().
type HotStateCache struct {
	shards   [hotCacheNumShards]hotCacheShard
	counters [hotCacheCounterCount]hotCounterStripe
	maxBytes int64
	filter   atomic.Pointer[func([]byte) bool]
}

// NewHotStateCache constructs a 256-shard HotStateCache capped at maxBytes with
// the default IsNomHotKey filter (skipping write-once historical nom keys while
// caching all hot mutable state and generic/test keys).
// When maxBytes <= 0, DefaultHotCacheBytes (128 MiB) is used.
func NewHotStateCache(maxBytes int64) *HotStateCache {
	return NewHotStateCacheWithFilter(maxBytes, IsNomHotKey)
}

// NewHotStateCacheWithFilter constructs a 256-shard HotStateCache capped at
// maxBytes with a custom admissibility predicate (nil caches all keys).
func NewHotStateCacheWithFilter(maxBytes int64, filter func([]byte) bool) *HotStateCache {
	if maxBytes <= 0 {
		maxBytes = DefaultHotCacheBytes
	}
	shardCap := maxBytes / hotCacheNumShards
	if shardCap < minShardBytes {
		shardCap = minShardBytes
	}
	c := &HotStateCache{
		maxBytes: shardCap * hotCacheNumShards,
	}
	for i := range c.shards {
		c.shards[i].maxBytes = shardCap
		c.shards[i].entries = make(map[string]*hotCacheNode)
	}
	c.SetFilter(filter)
	return c
}

// SetFilter updates the key-admissibility predicate (nil caches all keys).
// Should be configured before concurrent use.
//
// SetFilter evicts every entry the new filter rejects, since Get never serves
// such an entry and it would only occupy the memory budget. Correctness does
// not depend on this eviction: Put of a rejected key and every Delete
// invalidate any cached entry for the key, so an entry that survives a filter
// change has tracked every write since it was cached.
//
// fn runs with no shard lock held and may call back into the cache (for
// example Stats). It must not call Get, Put or SetFilter on this cache, since
// those consult the filter and would recurse into fn.
func (c *HotStateCache) SetFilter(fn func([]byte) bool) {
	if c == nil {
		return
	}
	if fn == nil {
		c.filter.Store(nil)
		return
	}
	f := fn
	c.filter.Store(&f)
	c.evictRejected(fn)
}

// evictRejected removes every cached entry whose key filter rejects. It runs
// filter with no shard lock held: it snapshots each shard's nodes under the
// read lock, evaluates filter unlocked, then evicts a rejected node only if the
// shard still maps its key to that same node. An entry replaced or removed
// while filter ran is left alone, since the replacing Put applied the filter.
func (c *HotStateCache) evictRejected(filter func([]byte) bool) {
	var nodes []*hotCacheNode
	for i := range c.shards {
		s := &c.shards[i]
		nodes = nodes[:0]
		s.mu.RLock()
		for _, node := range s.entries {
			nodes = append(nodes, node)
		}
		s.mu.RUnlock()

		rejected := nodes[:0]
		for _, node := range nodes {
			if !filter([]byte(node.key)) {
				rejected = append(rejected, node)
			}
		}
		if len(rejected) == 0 {
			continue
		}

		s.mu.Lock()
		for _, node := range rejected {
			if s.entries[node.key] == node {
				s.removeEntryLocked(node)
			}
		}
		s.mu.Unlock()
	}
}

func (c *HotStateCache) allowsKey(key []byte) bool {
	fp := c.filter.Load()
	if fp == nil {
		return true
	}
	return (*fp)(key)
}

// shardIndex computes a fast FNV-1a hash distributing keys evenly across all
// 256 shards even when keys share common prefixes.
func hotCacheShardIndex(key []byte) uint8 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for _, b := range key {
		h ^= uint64(b)
		h *= prime64
	}
	return uint8((h >> 32) ^ h)
}

func hotCacheEntrySize(keyLen, valLen int) int64 {
	// Include approximate per-node struct & map overhead (64 bytes).
	return int64(keyLen) + int64(valLen) + 64
}

func (c *HotStateCache) recordHit() {
	c.counters[acquireStripeIdx(hotCacheCounterMask)].hits.Add(1)
}

func (c *HotStateCache) recordMiss() {
	c.counters[acquireStripeIdx(hotCacheCounterMask)].misses.Add(1)
}

func (c *HotStateCache) recordEviction() {
	c.counters[acquireStripeIdx(hotCacheCounterMask)].evictions.Add(1)
}

// lookupNode returns the immutable cached node for key without ever acquiring
// an exclusive shard lock. Returns nil on miss or filtered-out key.
func (c *HotStateCache) lookupNode(key []byte) *hotCacheNode {
	if c == nil || !c.allowsKey(key) {
		return nil
	}
	s := &c.shards[hotCacheShardIndex(key)]

	// Lock-free fast path for the shard's hot slot (0 mutexes, 0 shared writes
	// once accessed is set).
	if n := s.fast.Load(); n != nil && len(n.key) == len(key) && n.key == string(key) {
		if !n.accessed.Load() {
			n.accessed.Store(true)
		}
		c.recordHit()
		return n
	}

	s.mu.RLock()
	node, ok := s.entries[string(key)]
	if !ok {
		s.mu.RUnlock()
		c.recordMiss()
		return nil
	}
	if !node.accessed.Load() {
		node.accessed.Store(true)
		// Promote to lock-free fast slot once per clock cycle to avoid bouncing.
		s.fast.Store(node)
	}
	s.mu.RUnlock()
	c.recordHit()
	return node
}

// Get retrieves an independent copy of key's cached value if present.
func (c *HotStateCache) Get(key []byte) ([]byte, bool) {
	node := c.lookupNode(key)
	if node == nil {
		return nil, false
	}
	return cloneBytes(node.val), true
}

// GetInto retrieves key's cached value into dst[:0] without allocating when
// cap(dst) >= len(value).
func (c *HotStateCache) GetInto(key, dst []byte) ([]byte, bool) {
	node := c.lookupNode(key)
	if node == nil {
		return nil, false
	}
	return copyInto(dst, node.val), true
}

// ViewValue invokes fn directly on key's immutable cached value bytes with
// zero value copies and zero heap allocations. Callers MUST NOT mutate the
// slice passed to fn.
func (c *HotStateCache) ViewValue(key []byte, fn func([]byte) error) (bool, error) {
	node := c.lookupNode(key)
	if node == nil {
		return false, nil
	}
	return true, fn(node.val)
}

// Put inserts or replaces key -> value in the cache (if accepted by the key
// filter), evicting cold entries via second-chance clock sweep if needed to
// remain within the shard memory budget.
//
// When the filter rejects key, Put removes any entry already cached for it:
// the entry predates this write, and a filter that later admits key again
// (a stateful filter, or SetFilter) would otherwise serve the older value.
func (c *HotStateCache) Put(key, value []byte) {
	if c == nil {
		return
	}
	if !c.allowsKey(key) {
		c.invalidate(key)
		return
	}
	s := &c.shards[hotCacheShardIndex(key)]
	kStr := string(key)
	valCopy := cloneBytes(value)
	sz := hotCacheEntrySize(len(kStr), len(valCopy))

	s.mu.Lock()
	defer s.mu.Unlock()

	if existing, ok := s.entries[kStr]; ok {
		s.removeEntryLocked(existing)
	}

	if sz > s.maxBytes {
		// Never retain a stale older value and never exceed shard memory cap.
		return
	}

	// Second-chance clock-sweep eviction: entries accessed since the last sweep
	// get their accessed bit cleared and move to the tail; unaccessed entries at
	// head are evicted immediately.
	for s.used+sz > s.maxBytes && s.head != nil {
		victim := s.head
		if victim.accessed.Load() {
			victim.accessed.Store(false)
			if victim != s.tail {
				s.removeNodeLocked(victim)
				s.appendTailLocked(victim)
			}
			continue
		}
		s.removeEntryLocked(victim)
		c.recordEviction()
	}

	node := &hotCacheNode{
		key:  kStr,
		val:  valCopy,
		size: sz,
	}
	s.appendTailLocked(node)
	s.entries[kStr] = node
	s.used += sz
	s.fast.Store(node)
}

// Delete removes key from the cache so subsequent reads fall through to the
// underlying snapshot (preventing stale values after Delete or Pop). It does
// not consult the filter: an entry cached while the filter admitted key must
// be removed even if the filter rejects key now.
func (c *HotStateCache) Delete(key []byte) {
	if c == nil {
		return
	}
	c.invalidate(key)
}

// invalidate removes any cached entry for key, including the shard's
// lock-free fast slot, independently of the filter. A miss takes only the
// shard read lock and does not allocate. The fast slot only ever holds a node
// that is also in the shard map, so a map miss means the fast slot cannot hold
// key either.
func (c *HotStateCache) invalidate(key []byte) {
	s := &c.shards[hotCacheShardIndex(key)]
	s.mu.RLock()
	_, ok := s.entries[string(key)]
	s.mu.RUnlock()
	if !ok {
		return
	}
	s.mu.Lock()
	if node, ok := s.entries[string(key)]; ok {
		s.removeEntryLocked(node)
	}
	s.mu.Unlock()
}

// ApplyPatch updates the cache deterministically with all Put and Delete
// mutations in p.
func (c *HotStateCache) ApplyPatch(p *Patch) {
	if c == nil || p == nil || p.Len() == 0 {
		return
	}
	for _, e := range p.rawEntries() {
		if e.Deleted {
			c.Delete(e.Key)
		} else {
			c.Put(e.Key, e.Value)
		}
	}
}

// Clear removes every entry from all shards.
func (c *HotStateCache) Clear() {
	if c == nil {
		return
	}
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		s.fast.Store(nil)
		clear(s.entries)
		s.head = nil
		s.tail = nil
		s.used = 0
		s.mu.Unlock()
	}
}

// Stats returns a consistent snapshot of cache entries, memory usage, and
// lifetime hit/miss/eviction counters.
func (c *HotStateCache) Stats() HotCacheStats {
	if c == nil {
		return HotCacheStats{}
	}
	var entries, used int64
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.RLock()
		entries += int64(len(s.entries))
		used += s.used
		s.mu.RUnlock()
	}
	var hits, misses, evictions uint64
	for i := range c.counters {
		hits += c.counters[i].hits.Load()
		misses += c.counters[i].misses.Load()
		evictions += c.counters[i].evictions.Load()
	}
	return HotCacheStats{
		Entries:   entries,
		Bytes:     used,
		MaxBytes:  c.maxBytes,
		Hits:      hits,
		Misses:    misses,
		Evictions: evictions,
	}
}

func (s *hotCacheShard) appendTailLocked(n *hotCacheNode) {
	n.prev = s.tail
	n.next = nil
	if s.tail != nil {
		s.tail.next = n
	} else {
		s.head = n
	}
	s.tail = n
}

// removeEntryLocked unlinks n from the clock list and the shard map, releases
// its bytes and clears the fast slot if it holds n. n must be s.entries[n.key].
func (s *hotCacheShard) removeEntryLocked(n *hotCacheNode) {
	s.removeNodeLocked(n)
	delete(s.entries, n.key)
	s.used -= n.size
	if s.fast.Load() == n {
		s.fast.Store(nil)
	}
}

func (s *hotCacheShard) removeNodeLocked(n *hotCacheNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		s.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		s.tail = n.prev
	}
	n.prev = nil
	n.next = nil
}
