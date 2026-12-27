package libp2p

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// PeerDB constants matching spec/08 §1.3 and spec/09 §3.7.
const (
	PeerDBSchemaVersion   = 1
	PeerDBDefaultMaxPeers = 2000
	PeerDBMaxFailCount    = 16
	PeerDBTenureThreshold = 24 * time.Hour

	DialBackoffBase   = 5 * time.Second
	DialBackoffMax    = 5 * time.Minute
	DialBackoffJitter = 0.30
)

var peerDBPrefix = []byte("p:")

// PeerRecord is the persistent JSON record stored per peer.ID in PeerDB (spec/08 §1.3).
type PeerRecord struct {
	Version   int      `json:"v"`
	Addrs     []string `json:"addrs"`
	LastSeen  int64    `json:"lastSeen"`
	FailCount int      `json:"failCount"`
	FirstSeen int64    `json:"firstSeen"`
	Origin    string   `json:"origin"`
}

// PeerEntry pairs a peer.ID with its PeerRecord for Seeds and diagnostics.
type PeerEntry struct {
	ID     peer.ID
	Record PeerRecord
}

// PeerDBConfig configures a libp2p PeerDB instance.
type PeerDBConfig struct {
	Engine     storage.KVEngine
	Clock      common.Clock
	MaxRecords int
}

// PeerDB persists discovered libp2p peers with two-tier Eclipse-resistant eviction
// (spec/08 §1.3, spec/09 §3.7) and round-robin origin seed selection.
type PeerDB struct {
	mu         sync.RWMutex
	engine     storage.KVEngine
	clock      common.Clock
	maxRecords int
	records    map[peer.ID]PeerRecord
	closed     bool

	// seedMu serializes Seeds calls and guards the origin rotation state
	// below. Lock order: seedMu, then mu. Seeds therefore needs only a read
	// lock on the record set, and concurrent callers still each advance the
	// rotation exactly once.
	seedMu sync.Mutex
	// seedLastOrigin is the origin group of the last entry Seeds returned.
	// The next call resumes at the first origin that sorts strictly after
	// it. Because the cursor is a key rather than an index, origins added or
	// removed between calls neither shift the rotation nor skip a group.
	seedLastOrigin string
	// seedHasLast reports whether seedLastOrigin is set. Until then the
	// first call starts at seedOffset (random per PeerDB instance), so
	// restarts do not always favor the same lexicographically smallest groups.
	// Calls that return no entries leave seedLastOrigin and seedHasLast as
	// they were.
	seedHasLast bool
	seedOffset  uint64
}

// NewPeerDB opens or creates a PeerDB over cfg.Engine (or an in-memory engine if nil).
func NewPeerDB(cfg PeerDBConfig) (*PeerDB, error) {
	eng := cfg.Engine
	if eng == nil {
		eng = storage.NewMemEngine()
	}
	clk := cfg.Clock
	if clk == nil {
		clk = common.NewRealClock()
	}
	maxRec := cfg.MaxRecords
	if maxRec <= 0 {
		maxRec = PeerDBDefaultMaxPeers
	}
	db := &PeerDB{
		engine:     eng,
		clock:      clk,
		maxRecords: maxRec,
		records:    make(map[peer.ID]PeerRecord),
		// Fairness only, not security: math/rand/v2 is self-seeded and
		// cannot fail, so there is no error path to handle.
		seedOffset: mrand.Uint64(),
	}
	if err := db.loadLocked(); err != nil {
		return nil, err
	}
	return db, nil
}

func peerDBKey(id peer.ID) []byte {
	s := id.String()
	k := make([]byte, len(peerDBPrefix)+len(s))
	copy(k, peerDBPrefix)
	copy(k[len(peerDBPrefix):], s)
	return k
}

func (db *PeerDB) loadLocked() error {
	upper := storage.PrefixUpperBound(peerDBPrefix)
	iter, err := db.engine.NewIter(peerDBPrefix, upper)
	if err != nil {
		return fmt.Errorf("libp2p peerdb: creating iterator: %w", err)
	}
	defer func() { _ = iter.Close() }()

	for iter.First(); iter.Valid(); iter.Next() {
		k := iter.Key()
		if len(k) <= len(peerDBPrefix) {
			continue
		}
		pidStr := string(k[len(peerDBPrefix):])
		pid, err := peer.Decode(pidStr)
		if err != nil {
			continue
		}
		var rec PeerRecord
		if err := json.Unmarshal(iter.Value(), &rec); err != nil {
			continue
		}
		if rec.Version != PeerDBSchemaVersion {
			continue
		}
		if rec.Origin == "" {
			rec.Origin = OriginUnobserved
		}
		if rec.FailCount > PeerDBMaxFailCount {
			rec.FailCount = PeerDBMaxFailCount
		}
		db.records[pid] = rec
	}
	if err := iter.Error(); err != nil {
		return fmt.Errorf("libp2p peerdb: iterating records: %w", err)
	}
	return nil
}

func (db *PeerDB) persistRecordLocked(id peer.ID, rec PeerRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	batch := db.engine.NewBatch()
	defer func() { _ = batch.Close() }()
	if err := batch.Set(peerDBKey(id), raw); err != nil {
		return err
	}
	return batch.Commit(false)
}

func (db *PeerDB) deleteRecordLocked(id peer.ID) error {
	batch := db.engine.NewBatch()
	defer func() { _ = batch.Close() }()
	if err := batch.Delete(peerDBKey(id)); err != nil {
		return err
	}
	return batch.Commit(false)
}

// Len returns the number of peer records currently stored.
func (db *PeerDB) Len() int {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return len(db.records)
}

// Get returns the PeerRecord for id if present.
func (db *PeerDB) Get(id peer.ID) (PeerRecord, bool) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	rec, ok := db.records[id]
	if !ok {
		return PeerRecord{}, false
	}
	rec.Addrs = append([]string(nil), rec.Addrs...)
	return rec, true
}

// Upsert inserts or updates a peer record. If inserting a new peer would exceed
// maxRecords, the two-tier eviction policy selects and evicts one victim first
// (spec/08 §1.3, spec/09 §3.7):
//   - Tier 1: If any newcomer exists (now - firstSeen < 24h), evict the youngest
//     newcomer (largest firstSeen; never evicting any established >= 24h peer).
//   - Tier 2: When all peers are established (>= 24h), evict the oldest-seen
//     (smallest lastSeen) peer from the largest origin group.
//
// Updating a known peer with at least one dialable addr is a dial confirmation:
// it replaces Addrs and resets FailCount to 0. Entries that are not dialable
// TCP multiaddrs (see dialableAddr) are dropped first. An update left with no
// addrs refreshes LastSeen and Origin only and preserves FailCount and Addrs,
// because it proves nothing about whether the peer can be dialled (LUP-176).
// Inbound connections use TouchInbound.
func (db *PeerDB) Upsert(id peer.ID, addrs []string, origin string) (evicted peer.ID, didEvict bool, err error) {
	if id == "" {
		return "", false, errors.New("libp2p peerdb: empty peer ID")
	}
	if origin == "" {
		origin = OriginUnobserved
	}

	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return "", false, storage.ErrClosed
	}

	now := db.clock.Now().UTC()
	nowSec := now.Unix()
	cleanedAddrs := cleanDialAddrs(addrs)

	if existing, ok := db.records[id]; ok {
		existing.Version = PeerDBSchemaVersion
		existing.LastSeen = nowSec
		if len(cleanedAddrs) > 0 {
			existing.Addrs = cleanedAddrs
			existing.FailCount = 0
		}
		if origin != OriginUnobserved || existing.Origin == "" {
			existing.Origin = origin
		}
		if err := db.persistRecordLocked(id, existing); err != nil {
			return "", false, err
		}
		db.records[id] = existing
		return "", false, nil
	}

	// Capacity full: select and evict victim according to two-tier policy.
	if len(db.records) >= db.maxRecords {
		victim, ok := db.selectEvictionVictimLocked(now)
		if ok {
			if err := db.deleteRecordLocked(victim); err != nil {
				return "", false, err
			}
			delete(db.records, victim)
			evicted = victim
			didEvict = true
		}
	}

	rec := PeerRecord{
		Version:   PeerDBSchemaVersion,
		Addrs:     cleanedAddrs,
		LastSeen:  nowSec,
		FailCount: 0,
		FirstSeen: nowSec,
		Origin:    origin,
	}
	if err := db.persistRecordLocked(id, rec); err != nil {
		return evicted, didEvict, err
	}
	db.records[id] = rec
	return evicted, didEvict, nil
}

// TouchInbound refreshes an already-known peer after it completed an inbound
// handshake. It advances LastSeen and updates Origin under the same rule as
// Upsert (OriginUnobserved never overwrites an observed origin), but preserves
// Addrs and FailCount: an inbound connection exposes only the peer's ephemeral
// source port and proves nothing about whether we can dial it (LUP-176).
//
// An unknown peer is ignored, never inserted as an addressless record, so
// refreshed is false and err is nil. The lookup and the write happen under one
// lock, so a concurrent eviction cannot turn the refresh into an insert.
func (db *PeerDB) TouchInbound(id peer.ID, origin string) (refreshed bool, err error) {
	if origin == "" {
		origin = OriginUnobserved
	}

	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return false, storage.ErrClosed
	}

	existing, ok := db.records[id]
	if !ok {
		return false, nil
	}
	existing.Version = PeerDBSchemaVersion
	existing.LastSeen = db.clock.Now().UTC().Unix()
	if origin != OriginUnobserved || existing.Origin == "" {
		existing.Origin = origin
	}
	if err := db.persistRecordLocked(id, existing); err != nil {
		return false, err
	}
	db.records[id] = existing
	return true, nil
}

// UpsertAt inserts or updates a peer with explicit firstSeen/lastSeen timestamps
// (used for deterministic testing and recovery).
func (db *PeerDB) UpsertAt(id peer.ID, addrs []string, origin string, firstSeen, lastSeen time.Time) (peer.ID, bool, error) {
	if id == "" {
		return "", false, errors.New("libp2p peerdb: empty peer ID")
	}
	if origin == "" {
		origin = OriginUnobserved
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return "", false, storage.ErrClosed
	}

	cleanedAddrs := cleanDialAddrs(addrs)
	var evicted peer.ID
	var didEvict bool
	if prev, exists := db.records[id]; exists {
		if len(cleanedAddrs) == 0 {
			cleanedAddrs = prev.Addrs
		}
	} else if len(db.records) >= db.maxRecords {
		victim, ok := db.selectEvictionVictimLocked(db.clock.Now().UTC())
		if ok {
			if err := db.deleteRecordLocked(victim); err != nil {
				return "", false, err
			}
			delete(db.records, victim)
			evicted = victim
			didEvict = true
		}
	}

	rec := PeerRecord{
		Version:   PeerDBSchemaVersion,
		Addrs:     cleanedAddrs,
		LastSeen:  lastSeen.UTC().Unix(),
		FailCount: 0,
		FirstSeen: firstSeen.UTC().Unix(),
		Origin:    origin,
	}
	if err := db.persistRecordLocked(id, rec); err != nil {
		return evicted, didEvict, err
	}
	db.records[id] = rec
	return evicted, didEvict, nil
}

// SelectEvictionVictim returns the peer.ID that would be evicted at time now
// without mutating PeerDB.
func (db *PeerDB) SelectEvictionVictim(now time.Time) (peer.ID, bool) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.selectEvictionVictimLocked(now.UTC())
}

func (db *PeerDB) selectEvictionVictimLocked(now time.Time) (peer.ID, bool) {
	if len(db.records) == 0 {
		return "", false
	}
	nowSec := now.Unix()
	tenureSec := int64(PeerDBTenureThreshold / time.Second)

	// Tier 1: Look for newcomers (now - firstSeen < 24h).
	// Evict the YOUNGEST newcomer (largest firstSeen; ties broken by largest lastSeen, then peer.ID).
	var (
		hasNewcomer bool
		youngestID  peer.ID
		youngestRec PeerRecord
	)
	for id, rec := range db.records {
		age := nowSec - rec.FirstSeen
		if age < tenureSec {
			if !hasNewcomer ||
				rec.FirstSeen > youngestRec.FirstSeen ||
				(rec.FirstSeen == youngestRec.FirstSeen && rec.LastSeen > youngestRec.LastSeen) ||
				(rec.FirstSeen == youngestRec.FirstSeen && rec.LastSeen == youngestRec.LastSeen && id.String() > youngestID.String()) {
				hasNewcomer = true
				youngestID = id
				youngestRec = rec
			}
		}
	}
	if hasNewcomer {
		return youngestID, true
	}

	// Tier 2: All peers are established (>= 24h).
	// Count peers per origin group and evict the oldest-seen peer from the largest origin group.
	originCounts := make(map[string]int, len(db.records))
	maxCount := 0
	for _, rec := range db.records {
		orig := rec.Origin
		if orig == "" {
			orig = OriginUnobserved
		}
		c := originCounts[orig] + 1
		originCounts[orig] = c
		if c > maxCount {
			maxCount = c
		}
	}

	var (
		hasVictim bool
		victimID  peer.ID
		victimRec PeerRecord
	)
	for id, rec := range db.records {
		orig := rec.Origin
		if orig == "" {
			orig = OriginUnobserved
		}
		if originCounts[orig] != maxCount {
			continue
		}
		if !hasVictim ||
			rec.LastSeen < victimRec.LastSeen ||
			(rec.LastSeen == victimRec.LastSeen && rec.FirstSeen < victimRec.FirstSeen) ||
			(rec.LastSeen == victimRec.LastSeen && rec.FirstSeen == victimRec.FirstSeen && id.String() < victimID.String()) {
			hasVictim = true
			victimID = id
			victimRec = rec
		}
	}
	return victimID, hasVictim
}

// RecordDialFailure increments id's FailCount (capped at PeerDBMaxFailCount = 16).
func (db *PeerDB) RecordDialFailure(id peer.ID) (int, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return 0, storage.ErrClosed
	}
	rec, ok := db.records[id]
	if !ok {
		return 0, storage.ErrNotFound
	}
	if rec.FailCount < PeerDBMaxFailCount {
		rec.FailCount++
	}
	if err := db.persistRecordLocked(id, rec); err != nil {
		return 0, err
	}
	db.records[id] = rec
	return rec.FailCount, nil
}

// Delete removes id from PeerDB.
func (db *PeerDB) Delete(id peer.ID) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return storage.ErrClosed
	}
	if _, ok := db.records[id]; !ok {
		return nil
	}
	if err := db.deleteRecordLocked(id); err != nil {
		return err
	}
	delete(db.records, id)
	return nil
}

// Seeds selects up to n peers round-robin across origin groups so dial seeds
// maximize network diversity (spec/08 §1.3). Origins are visited in sorted
// order, but each call starts just after the origin of the last entry the
// previous call returned. Repeated calls with n smaller than the number of
// origins therefore cycle through every group (higher IPv4 prefixes, ipv6:,
// relayed, unobserved) instead of always taking the lowest-sorting ones.
// A single call never returns the same peer twice.
//
// Seeds returns nil when n <= 0 or the DB is empty, and a non-nil empty slice
// when records exist but none has an address. None of these calls moves the
// rotation cursor.
func (db *PeerDB) Seeds(n int) []PeerEntry {
	if n <= 0 {
		return nil
	}
	db.seedMu.Lock()
	defer db.seedMu.Unlock()
	db.mu.RLock()
	defer db.mu.RUnlock()
	if len(db.records) == 0 {
		return nil
	}

	byOrigin := make(map[string][]PeerEntry)
	for id, rec := range db.records {
		if len(rec.Addrs) == 0 {
			continue
		}
		orig := rec.Origin
		if orig == "" {
			orig = OriginUnobserved
		}
		recCopy := rec
		recCopy.Addrs = append([]string(nil), rec.Addrs...)
		byOrigin[orig] = append(byOrigin[orig], PeerEntry{ID: id, Record: recCopy})
	}

	origins := make([]string, 0, len(byOrigin))
	for orig, list := range byOrigin {
		origins = append(origins, orig)
		sort.Slice(list, func(i, j int) bool {
			if list[i].Record.FailCount != list[j].Record.FailCount {
				return list[i].Record.FailCount < list[j].Record.FailCount
			}
			if list[i].Record.LastSeen != list[j].Record.LastSeen {
				return list[i].Record.LastSeen > list[j].Record.LastSeen
			}
			return list[i].ID.String() < list[j].ID.String()
		})
		byOrigin[orig] = list
	}
	if len(origins) == 0 {
		// Every record lacks addresses. Match the pre-rotation result (a
		// non-nil empty slice) and leave the cursor untouched.
		return make([]PeerEntry, 0)
	}
	sort.Strings(origins)

	start := db.seedStartLocked(origins)
	out := make([]PeerEntry, 0, min(n, len(db.records)))
	cursors := make([]int, len(origins))
	last := -1
	for len(out) < n {
		progressed := false
		for k := 0; k < len(origins) && len(out) < n; k++ {
			i := (start + k) % len(origins)
			list := byOrigin[origins[i]]
			if cursors[i] >= len(list) {
				continue
			}
			out = append(out, list[cursors[i]])
			cursors[i]++
			last = i
			progressed = true
		}
		if !progressed {
			break
		}
	}
	if last >= 0 {
		db.seedLastOrigin = origins[last]
		db.seedHasLast = true
	}
	return out
}

// seedStartLocked returns the index in the sorted origins slice where this
// Seeds call begins: the first origin sorting strictly after seedLastOrigin,
// wrapping to 0. seedLastOrigin may no longer exist; SearchStrings then
// yields its successor. Before any call has returned an entry, it uses the
// random seedOffset. db.seedMu must be held.
func (db *PeerDB) seedStartLocked(origins []string) int {
	if !db.seedHasLast {
		return int(db.seedOffset % uint64(len(origins)))
	}
	i := sort.SearchStrings(origins, db.seedLastOrigin)
	if i < len(origins) && origins[i] == db.seedLastOrigin {
		i++
	}
	return i % len(origins)
}

// DialBackoff computes exponential dial backoff in [5s..5m] with ±30% jitter
// controlled by jitterUnit in [-1, +1] (spec/08 §1.3).
func DialBackoff(failCount int, jitterUnit float64) time.Duration {
	if failCount <= 0 {
		return 0
	}
	if failCount > PeerDBMaxFailCount {
		failCount = PeerDBMaxFailCount
	}
	if jitterUnit < -1 {
		jitterUnit = -1
	}
	if jitterUnit > 1 {
		jitterUnit = 1
	}
	base := DialBackoffBase
	for i := 1; i < failCount; i++ {
		if base >= DialBackoffMax/2 {
			base = DialBackoffMax
			break
		}
		base *= 2
	}
	if base > DialBackoffMax {
		base = DialBackoffMax
	}
	factor := 1.0 + DialBackoffJitter*jitterUnit
	return time.Duration(math.Round(float64(base) * factor))
}

// RandomDialBackoff computes exponential dial backoff in [5s..5m] with cryptographic ±30% jitter.
func RandomDialBackoff(failCount int) time.Duration {
	if failCount <= 0 {
		return 0
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return DialBackoff(failCount, 0)
	}
	// Map uint64 uniformly to [-1.0, +1.0]
	u := (float64(binary.BigEndian.Uint64(b[:]))/float64(math.MaxUint64))*2.0 - 1.0
	return DialBackoff(failCount, u)
}

// Close marks PeerDB closed.
func (db *PeerDB) Close() error {
	db.mu.Lock()
	db.closed = true
	db.mu.Unlock()
	return nil
}

// cleanDialAddrs returns the distinct dialable addrs in in, in input order and
// canonical multiaddr form. It returns nil when none is dialable, so a malformed
// or unusable entry can never count as a dial confirmation in Upsert (LUP-176).
func cleanDialAddrs(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		addr, ok := dialableAddr(raw)
		if !ok {
			continue
		}
		if _, dup := seen[addr]; dup {
			continue
		}
		seen[addr] = struct{}{}
		out = append(out, addr)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// dialableAddr reports whether raw is an address this node's TCP-only libp2p
// host can dial, returning its canonical form. It must be exactly
// /{ip4,ip6,dns,dns4,dns6}/<host>/tcp/<port>, with a non-zero port and a
// specified IP. That is the shape of the RemoteMultiaddr of an outbound TCP
// connection, which is the only address the server stores (no /p2p suffix).
func dialableAddr(raw string) (string, bool) {
	m, err := ma.NewMultiaddr(raw)
	if err != nil || len(m) != 2 {
		return "", false
	}
	switch m[0].Code() {
	case ma.P_IP4, ma.P_IP6:
		if manet.IsIPUnspecified(m) {
			return "", false
		}
	case ma.P_DNS, ma.P_DNS4, ma.P_DNS6:
	default:
		return "", false
	}
	if m[1].Code() != ma.P_TCP {
		return "", false
	}
	if port, err := strconv.ParseUint(m[1].Value(), 10, 16); err != nil || port == 0 {
		return "", false
	}
	return m.String(), true
}
