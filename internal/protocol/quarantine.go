package protocol

import (
	"container/list"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Quarantine, rejected-candidate, and far-embedded-receive cache bounds
// (spec/08 §2.2, spec/02 §7).
const (
	PeerQuarantineTTL            = time.Hour
	PeerQuarantineCap            = 1024
	PeerQuarantineMaxPerSubnet   = 64
	RejectedCandidatesTTL        = time.Hour
	RejectedCandidatesCap        = 4096
	EmbeddedReceiveCacheCap      = 128
	EmbeddedReceiveCacheMaxBytes = 64 * 1024 // 64 KiB
	FarEmbeddedAckGap            = uint64(360)
	ImportDeferredCooldown       = 30 * time.Second
)

// ImportDeferredError represents a local transient deferral (such as a far
// embedded receive >= 360 momentums behind frontier or a temporary I/O condition)
// that MUST NOT quarantine the serving peer or permanently mark the momentum
// hash as rejected (spec/02 §7, spec/08 §2.2).
type ImportDeferredError struct {
	MomentumHash types.Hash
	RetryAfter   time.Duration
	Cause        error
}

func (e *ImportDeferredError) Error() string {
	if e == nil {
		return "protocol: import deferred"
	}
	if e.Cause != nil {
		return fmt.Sprintf("protocol: import deferred for %s (retry in %s): %v", e.MomentumHash, e.RetryAfter, e.Cause)
	}
	return fmt.Sprintf("protocol: import deferred for %s (retry in %s)", e.MomentumHash, e.RetryAfter)
}

func (e *ImportDeferredError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// IsImportDeferred reports whether err (or any wrapped error in its chain) is an
// *ImportDeferredError.
func IsImportDeferred(err error) bool {
	var target *ImportDeferredError
	return errors.As(err, &target)
}

// -----------------------------------------------------------------------------
// PeerQuarantine (1h TTL, cap 1,024)
// -----------------------------------------------------------------------------

type quarantineEntry struct {
	id        p2p.NodeID
	subnet    string
	subElem   *list.Element
	expiresAt time.Time
	reason    string
}

// extractQuarantineSubnet derives the canonical IPv4 /16 or IPv6 /48 subnet
// bucket key for remoteAddr (supporting host:port, bare IP, and multiaddr
// /ip4/... or /ip6/... strings). Returns "" when remoteAddr cannot be parsed.
func extractQuarantineSubnet(remoteAddr string) string {
	s := strings.TrimSpace(remoteAddr)
	if s == "" {
		return ""
	}
	var host string
	if strings.HasPrefix(s, "/") {
		parts := strings.Split(s, "/")
		for i := 1; i+1 < len(parts); i++ {
			if parts[i] == "ip4" || parts[i] == "ip6" {
				host = parts[i+1]
				break
			}
		}
		if host == "" {
			return ""
		}
	} else if h, _, err := net.SplitHostPort(s); err == nil {
		host = h
	} else {
		host = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	}
	if idx := strings.IndexByte(host, '%'); idx >= 0 {
		host = host[:idx]
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return netip.PrefixFrom(addr, 16).Masked().String()
	}
	if addr.Is6() {
		return netip.PrefixFrom(addr, 48).Masked().String()
	}
	return ""
}

// PeerQuarantine tracks peers quarantined for serving invalid momentums,
// side-chains, or exceeding request budgets (1h TTL, cap 1,024, max 64 per
// /16 IPv4 or /48 IPv6 subnet; spec/08 §2.2).
type PeerQuarantine struct {
	mu           sync.Mutex
	ttl          time.Duration
	cap          int
	maxPerSubnet int
	clock        common.Clock
	ll           *list.List
	items        map[p2p.NodeID]*list.Element
	subnets      map[string]*list.List
}

// NewPeerQuarantine constructs a PeerQuarantine with spec/08 §2.2 defaults.
func NewPeerQuarantine(ttl time.Duration, capacity int, clk common.Clock) *PeerQuarantine {
	if ttl <= 0 {
		ttl = PeerQuarantineTTL
	}
	if capacity <= 0 {
		capacity = PeerQuarantineCap
	}
	if clk == nil {
		clk = common.RealClock{}
	}
	return &PeerQuarantine{
		ttl:          ttl,
		cap:          capacity,
		maxPerSubnet: PeerQuarantineMaxPerSubnet,
		clock:        clk,
		ll:           list.New(),
		items:        make(map[p2p.NodeID]*list.Element, min(capacity, 64)),
		subnets:      make(map[string]*list.List),
	}
}

func (q *PeerQuarantine) removeElemLocked(elem *list.Element) {
	if elem == nil {
		return
	}
	ent := elem.Value.(quarantineEntry)
	q.ll.Remove(elem)
	delete(q.items, ent.id)
	if ent.subnet != "" && ent.subElem != nil {
		if subLL := q.subnets[ent.subnet]; subLL != nil {
			subLL.Remove(ent.subElem)
			if subLL.Len() == 0 {
				delete(q.subnets, ent.subnet)
			}
		}
	}
}

func (q *PeerQuarantine) pruneExpiredLocked(now time.Time) {
	for elem := q.ll.Back(); elem != nil; {
		prev := elem.Prev()
		ent := elem.Value.(quarantineEntry)
		if !now.Before(ent.expiresAt) {
			q.removeElemLocked(elem)
		}
		elem = prev
	}
}

// Quarantine adds or refreshes peerID in quarantine for the configured TTL.
// Zero NodeID is ignored so local/synthetic imports never poison the table.
func (q *PeerQuarantine) Quarantine(peerID p2p.NodeID, reason string) {
	q.QuarantinePeer(peerID, "", reason)
}

// QuarantinePeer adds or refreshes peerID in quarantine for the configured TTL,
// bounding any non-empty IPv4 /16 or IPv6 /48 subnet bucket to at most
// PeerQuarantineMaxPerSubnet (64) entries so single-subnet Sybil floods evict
// only their own oldest subnet entry rather than unrelated subnets.
func (q *PeerQuarantine) QuarantinePeer(peerID p2p.NodeID, remoteAddr string, reason string) {
	if peerID.IsZero() {
		return
	}
	subnet := extractQuarantineSubnet(remoteAddr)

	q.mu.Lock()
	defer q.mu.Unlock()

	now := q.clock.Now()
	q.pruneExpiredLocked(now)

	if existing, ok := q.items[peerID]; ok {
		oldEnt := existing.Value.(quarantineEntry)
		if subnet == "" && oldEnt.subnet != "" {
			subnet = oldEnt.subnet
		}
		q.removeElemLocked(existing)
	}

	var subElem *list.Element
	if subnet != "" {
		subLL := q.subnets[subnet]
		if subLL == nil {
			subLL = list.New()
			q.subnets[subnet] = subLL
		}
		subElem = subLL.PushFront(peerID)
	}

	ent := quarantineEntry{
		id:        peerID,
		subnet:    subnet,
		subElem:   subElem,
		expiresAt: now.Add(q.ttl),
		reason:    reason,
	}
	elem := q.ll.PushFront(ent)
	q.items[peerID] = elem

	if subnet != "" {
		if subLL := q.subnets[subnet]; subLL != nil && subLL.Len() > q.maxPerSubnet {
			if oldestSub := subLL.Back(); oldestSub != nil {
				oldestID := oldestSub.Value.(p2p.NodeID)
				if victim, ok := q.items[oldestID]; ok {
					q.removeElemLocked(victim)
				} else {
					subLL.Remove(oldestSub)
				}
			}
		}
	}

	if q.ll.Len() > q.cap {
		if oldest := q.ll.Back(); oldest != nil {
			q.removeElemLocked(oldest)
		}
	}
}

// IsQuarantined reports whether peerID is currently quarantined.
func (q *PeerQuarantine) IsQuarantined(peerID p2p.NodeID) bool {
	if peerID.IsZero() {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	elem, ok := q.items[peerID]
	if !ok {
		return false
	}
	ent := elem.Value.(quarantineEntry)
	if !q.clock.Now().Before(ent.expiresAt) {
		q.removeElemLocked(elem)
		return false
	}
	return true
}

// Len returns the number of active (non-expired) quarantined peers.
func (q *PeerQuarantine) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneExpiredLocked(q.clock.Now())
	return q.ll.Len()
}

// -----------------------------------------------------------------------------
// RejectedCandidates (cap 4,096, 1h TTL)
// -----------------------------------------------------------------------------

type rejectedEntry struct {
	hash      types.Hash
	expiresAt time.Time
}

// RejectedCandidates caches invalid candidate momentum hashes so repeat
// announcements are rejected in O(1) without redundant reorg work (cap 4,096,
// 1h TTL, spec/08 §2.2).
type RejectedCandidates struct {
	mu    sync.Mutex
	ttl   time.Duration
	cap   int
	clock common.Clock
	ll    *list.List
	items map[types.Hash]*list.Element
}

// NewRejectedCandidates constructs a RejectedCandidates cache with spec/08 §2.2 defaults.
func NewRejectedCandidates(ttl time.Duration, capacity int, clk common.Clock) *RejectedCandidates {
	if ttl <= 0 {
		ttl = RejectedCandidatesTTL
	}
	if capacity <= 0 {
		capacity = RejectedCandidatesCap
	}
	if clk == nil {
		clk = common.RealClock{}
	}
	return &RejectedCandidates{
		ttl:   ttl,
		cap:   capacity,
		clock: clk,
		ll:    list.New(),
		items: make(map[types.Hash]*list.Element, min(capacity, 128)),
	}
}

func (rc *RejectedCandidates) pruneExpiredLocked(now time.Time) {
	for elem := rc.ll.Back(); elem != nil; {
		prev := elem.Prev()
		ent := elem.Value.(rejectedEntry)
		if !now.Before(ent.expiresAt) {
			rc.ll.Remove(elem)
			delete(rc.items, ent.hash)
		}
		elem = prev
	}
}

// Add records h as a rejected candidate momentum hash.
func (rc *RejectedCandidates) Add(h types.Hash) {
	if h == types.ZeroHash {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()

	now := rc.clock.Now()
	rc.pruneExpiredLocked(now)

	ent := rejectedEntry{hash: h, expiresAt: now.Add(rc.ttl)}
	if elem, ok := rc.items[h]; ok {
		elem.Value = ent
		rc.ll.MoveToFront(elem)
		return
	}
	elem := rc.ll.PushFront(ent)
	rc.items[h] = elem
	if rc.ll.Len() > rc.cap {
		oldest := rc.ll.Back()
		if oldest != nil {
			rc.ll.Remove(oldest)
			delete(rc.items, oldest.Value.(rejectedEntry).hash)
		}
	}
}

// Contains reports whether h is currently marked as a rejected candidate.
func (rc *RejectedCandidates) Contains(h types.Hash) bool {
	if h == types.ZeroHash {
		return false
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()

	elem, ok := rc.items[h]
	if !ok {
		return false
	}
	ent := elem.Value.(rejectedEntry)
	if !rc.clock.Now().Before(ent.expiresAt) {
		rc.ll.Remove(elem)
		delete(rc.items, h)
		return false
	}
	return true
}

// Len returns the number of active (non-expired) rejected candidate hashes.
func (rc *RejectedCandidates) Len() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.pruneExpiredLocked(rc.clock.Now())
	return rc.ll.Len()
}

// -----------------------------------------------------------------------------
// EmbeddedReceiveCache (128 entries, <= 64 KiB, 360-gap 30s deferred cooldown)
// -----------------------------------------------------------------------------

type embeddedCacheItem struct {
	key   types.Hash
	value []byte
	size  int
}

type deferredCooldownEntry struct {
	hash      types.Hash
	expiresAt time.Time
}

// EmbeddedReceiveCache caches historical state lookups for far-acknowledged
// embedded contract receives (bounded at 128 entries and 64 KiB) and tracks
// 30-second transient ImportDeferredError cooldowns when frontier.Height -
// MA.Height >= 360 (spec/08 §2.2, spec/02 §7).
type EmbeddedReceiveCache struct {
	mu          sync.Mutex
	maxEntries  int
	maxBytes    int
	cooldownTTL time.Duration
	clock       common.Clock

	ll        *list.List
	items     map[types.Hash]*list.Element
	usedBytes int

	cooldownLL    *list.List
	cooldownItems map[types.Hash]*list.Element
}

// NewEmbeddedReceiveCache constructs an EmbeddedReceiveCache with spec/08 §2.2 defaults.
func NewEmbeddedReceiveCache(maxEntries, maxBytes int, cooldown time.Duration, clk common.Clock) *EmbeddedReceiveCache {
	if maxEntries <= 0 {
		maxEntries = EmbeddedReceiveCacheCap
	}
	if maxBytes <= 0 {
		maxBytes = EmbeddedReceiveCacheMaxBytes
	}
	if cooldown <= 0 {
		cooldown = ImportDeferredCooldown
	}
	if clk == nil {
		clk = common.RealClock{}
	}
	return &EmbeddedReceiveCache{
		maxEntries:    maxEntries,
		maxBytes:      maxBytes,
		cooldownTTL:   cooldown,
		clock:         clk,
		ll:            list.New(),
		items:         make(map[types.Hash]*list.Element, min(maxEntries, 32)),
		cooldownLL:    list.New(),
		cooldownItems: make(map[types.Hash]*list.Element, min(maxEntries, 32)),
	}
}

// IsFarEmbeddedAck reports whether an embedded block at ackHeight lags
// frontierHeight by at least FarEmbeddedAckGap (360) momentums.
func IsFarEmbeddedAck(frontierHeight, ackHeight uint64) bool {
	return frontierHeight >= ackHeight && frontierHeight-ackHeight >= FarEmbeddedAckGap
}

// Get retrieves a copy of cached bytes for key, refreshing LRU order.
func (c *EmbeddedReceiveCache) Get(key types.Hash) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.ll.MoveToFront(elem)
	ent := elem.Value.(embeddedCacheItem)
	out := make([]byte, len(ent.value))
	copy(out, ent.value)
	return out, true
}

// Put stores key -> val subject to both entry-count (128) and byte-size (64 KiB) caps.
// Oversized values (> maxBytes) are not stored (and evict any prior value for key).
func (c *EmbeddedReceiveCache) Put(key types.Hash, val []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if existing, ok := c.items[key]; ok {
		ent := existing.Value.(embeddedCacheItem)
		c.usedBytes -= ent.size
		c.ll.Remove(existing)
		delete(c.items, key)
	}

	sz := len(val)
	if sz > c.maxBytes {
		return false
	}
	for (c.ll.Len() >= c.maxEntries || c.usedBytes+sz > c.maxBytes) && c.ll.Len() > 0 {
		oldest := c.ll.Back()
		if oldest == nil {
			break
		}
		ent := oldest.Value.(embeddedCacheItem)
		c.usedBytes -= ent.size
		c.ll.Remove(oldest)
		delete(c.items, ent.key)
	}
	cp := make([]byte, sz)
	copy(cp, val)
	elem := c.ll.PushFront(embeddedCacheItem{key: key, value: cp, size: sz})
	c.items[key] = elem
	c.usedBytes += sz
	return true
}

// Stats returns the current entry count and payload byte usage.
func (c *EmbeddedReceiveCache) Stats() (entries int, usedBytes int) {
	c.mu.Lock()
	entries = c.ll.Len()
	usedBytes = c.usedBytes
	c.mu.Unlock()
	return entries, usedBytes
}

func (c *EmbeddedReceiveCache) pruneCooldownsLocked(now time.Time) {
	for elem := c.cooldownLL.Back(); elem != nil; {
		prev := elem.Prev()
		ent := elem.Value.(deferredCooldownEntry)
		if !now.Before(ent.expiresAt) {
			c.cooldownLL.Remove(elem)
			delete(c.cooldownItems, ent.hash)
		}
		elem = prev
	}
}

// MarkDeferred records a 30-second transient cooldown for momentumHash and
// returns the corresponding *ImportDeferredError (never quarantines peers).
func (c *EmbeddedReceiveCache) MarkDeferred(momentumHash types.Hash, cause error) *ImportDeferredError {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.clock.Now()
	c.pruneCooldownsLocked(now)

	ent := deferredCooldownEntry{
		hash:      momentumHash,
		expiresAt: now.Add(c.cooldownTTL),
	}
	if elem, ok := c.cooldownItems[momentumHash]; ok {
		elem.Value = ent
		c.cooldownLL.MoveToFront(elem)
	} else {
		elem := c.cooldownLL.PushFront(ent)
		c.cooldownItems[momentumHash] = elem
		if c.cooldownLL.Len() > c.maxEntries {
			oldest := c.cooldownLL.Back()
			if oldest != nil {
				c.cooldownLL.Remove(oldest)
				delete(c.cooldownItems, oldest.Value.(deferredCooldownEntry).hash)
			}
		}
	}

	return &ImportDeferredError{
		MomentumHash: momentumHash,
		RetryAfter:   c.cooldownTTL,
		Cause:        cause,
	}
}

// InCooldown reports whether momentumHash is currently inside its 30s deferral
// cooldown window, returning the remaining duration.
func (c *EmbeddedReceiveCache) InCooldown(momentumHash types.Hash) (bool, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.cooldownItems[momentumHash]
	if !ok {
		return false, 0
	}
	ent := elem.Value.(deferredCooldownEntry)
	now := c.clock.Now()
	if !now.Before(ent.expiresAt) {
		c.cooldownLL.Remove(elem)
		delete(c.cooldownItems, momentumHash)
		return false, 0
	}
	return true, ent.expiresAt.Sub(now)
}
