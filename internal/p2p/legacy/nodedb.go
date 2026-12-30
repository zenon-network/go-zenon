package legacy

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// Discovery v4 nodeDB schema constants (spec/08 §1.2).
const (
	NodeDBVersion    int64         = 4
	NodeDBMaxFails   int           = 5
	NodeDBExpiration time.Duration = 24 * time.Hour
)

// Discovery v4 nodeDB capacity bounds (LUP-169). Neither changes the on-disk
// schema: they only limit how many distinct NodeIDs may hold "n:<id>:*" keys.
const (
	// NodeDBMaxNodes bounds the distinct NodeIDs persisted in the nodeDB. It
	// equals a completely full Kademlia table (16 per bucket x 256 buckets), far
	// above the few hundred nodes of the real network.
	NodeDBMaxNodes = 4096
	// NodeDBMaxNodesPerIP bounds the persisted NodeIDs that share one public
	// IPv4 address or IPv6 /64, matching DefaultLegacyMaxInboundPerIP. Loopback,
	// private and link-local addresses and protected seeds are exempt.
	NodeDBMaxNodesPerIP = 16

	// nodeDBCompactAfterDeletes is the number of evicted or expired NodeIDs
	// after which ExpireNodes compacts the "n:" range to reclaim tombstones.
	nodeDBCompactAfterDeletes = 1024
	// nodeDBDeleteBatchSize bounds the NodeIDs deleted per atomic batch when
	// an oversized nodeDB is trimmed at open and when ExpireNodes deletes.
	nodeDBDeleteBatchSize = 1024
)

// ErrNodeDBFull is returned when a new NodeID cannot be persisted because the
// nodeDB is at capacity and every stored entry is a protected seed.
var ErrNodeDBFull = errors.New("legacy nodedb: at capacity with no evictable entry")

// NodeDBLimits bounds the persisted nodeDB. Zero or negative fields select
// NodeDBMaxNodes and NodeDBMaxNodesPerIP.
type NodeDBLimits struct {
	MaxNodes      int
	MaxNodesPerIP int
}

// NodeDBOptions configures OpenNodeDBWithOptions.
type NodeDBOptions struct {
	// Limits bounds the persisted nodeDB.
	Limits NodeDBLimits
	// ProtectedIDs are the configured seeds. They are protected before the
	// persisted index is loaded, so trimming an existing nodeDB at open never
	// deletes a seed's stored endpoint or bond. ProtectNode can add more later.
	ProtectedIDs []p2p.NodeID
}

var (
	nodeDBVersionKey     = []byte("version")
	nodeDBItemPrefix     = []byte("n:")
	nodeDBDiscoverRoot   = []byte(":discover")
	nodeDBLastPingSuffix = []byte(":lastping")
	nodeDBLastPongSuffix = []byte(":lastpong")
	nodeDBBondIPSuffix   = []byte(":bondip")
	nodeDBBondPortSuffix = []byte(":bondport")
	nodeDBPeerTCPSuffix  = []byte(":peertcp")
	nodeDBFindFailSuffix = []byte(":findfail")
)

func canonicalNodeIP(ip net.IP) net.IP {
	if len(ip) == 0 {
		return nil
	}
	if ip4 := ip.To4(); ip4 != nil {
		out := make(net.IP, net.IPv4len)
		copy(out, ip4)
		return out
	}
	if ip16 := ip.To16(); ip16 != nil {
		out := make(net.IP, net.IPv6len)
		copy(out, ip16)
		return out
	}
	return nil
}

// nodeDBNoIP is the per-IP key and origin group of NodeIDs persisted without
// any known IP (an unspecified address, or an orphan :lastping or :findfail
// record left by an older build).
const nodeDBNoIP = "none"

// nodeDBIPKey returns the per-IP accounting key of ip: the full IPv4 address,
// or the IPv6 /64 that a single host typically controls.
func nodeDBIPKey(ip net.IP) string {
	if ip == nil || ip.IsUnspecified() {
		return nodeDBNoIP
	}
	if ip4 := ip.To4(); ip4 != nil {
		return "4" + string(ip4)
	}
	if ip16 := ip.To16(); ip16 != nil {
		return "6" + string(ip16[:8])
	}
	return nodeDBNoIP
}

// nodeDBOriginGroup returns the eviction diversity group of ip: IPv4 /16 or
// IPv6 /48, the same grouping the libp2p PeerDB uses.
func nodeDBOriginGroup(ip net.IP) string {
	if ip == nil || ip.IsUnspecified() {
		return nodeDBNoIP
	}
	if ip4 := ip.To4(); ip4 != nil {
		return "4" + string(ip4[:2])
	}
	if ip16 := ip.To16(); ip16 != nil {
		return "6" + string(ip16[:6])
	}
	return nodeDBNoIP
}

// nodeDBEntry is the in-memory index record of one persisted NodeID. It mirrors
// the fields of its "n:<id>:*" keys that admission, eviction and expiry need.
type nodeDBEntry struct {
	id          p2p.NodeID
	nodeIP      net.IP // canonical IP of :discover, nil when absent or corrupt
	bondIP      net.IP // canonical :bondip, nil when absent
	hasDiscover bool
	lastPing    int64 // unix seconds; <= 0 when absent
	lastPong    int64 // unix seconds; <= 0 when absent
	seq         uint64

	// Derived by classifyLocked.
	protected bool
	capped    bool // counted against the per-IP limit
	ipKey     string
	group     string
}

// accountingIP is the IP the entry is charged to: the IP that completed its
// bond when known, otherwise its stored endpoint IP. An unspecified address
// (0.0.0.0 or ::) identifies no host, so it counts as unknown (nil) and the
// entry is charged to the capped unknown-IP bucket rather than exempted.
func (e *nodeDBEntry) accountingIP() net.IP {
	for _, ip := range []net.IP{e.bondIP, e.nodeIP} {
		if ip != nil && !ip.IsUnspecified() {
			return ip
		}
	}
	return nil
}

func (e *nodeDBEntry) lastActive() int64 {
	return max(e.lastPing, e.lastPong, 0)
}

// nodeDBOlder reports whether a was active less recently than b. Ties on the
// persisted second fall back to in-memory write order, then NodeID.
func nodeDBOlder(a, b *nodeDBEntry) bool {
	if la, lb := a.lastActive(), b.lastActive(); la != lb {
		return la < lb
	}
	if a.seq != b.seq {
		return a.seq < b.seq
	}
	return bytes.Compare(a.id[:], b.id[:]) < 0
}

// NodeDB persists Discovery v4 peer endpoints, ping/pong bond timestamps, and
// findnode failure counts over a storage.KVEngine (spec/08 §1.2).
//
// The number of persisted NodeIDs is bounded (LUP-169). An in-memory index,
// rebuilt from the "n:" keys at open, charges each NodeID to the IP that bonded
// it. A new NodeID on an IP already holding MaxNodesPerIP entries replaces that
// IP's least recently active entry, so one host churning fresh keys only
// recycles its own slots. When the nodeDB holds MaxNodes entries, a new NodeID
// replaces the least recently active entry of the largest origin group (IPv4
// /16, IPv6 /48), counting the newcomer, so a flood from one network evicts
// itself before peers elsewhere. Protected seeds are never evicted. Every
// eviction commits in the same atomic batch as the write that caused it.
//
// A port-verified bond (LUP-175) is the tuple written atomically by CommitBond:
// the ":discover" record plus ":lastpong", ":bondip" and ":bondport", the exact
// UDP endpoint a Pong came back from. BondedNode reports a live bond only while
// the stored record still names that endpoint. Records written by older
// versions have no ":bondport"; they load unchanged but count as unbonded until
// a fresh Ping->Pong, so no endpoint inherits a bond it never proved. NodeDB
// also keeps an in-memory bond generation per ID, bumped by every bond change,
// so callers can detect that a bond they read has since been replaced.
//
// Every write that can persist a NodeID, the bond writes included, goes through
// writeLocked, so no identity bypasses the bounds or the index, and every
// removal goes through dropLocked or deleteIDsLocked, so a bond generation
// never outlives its identity.
type NodeDB struct {
	mu     sync.RWMutex
	engine storage.KVEngine
	clock  common.Clock
	closed bool

	lastGen uint64 // last bond generation handed out (monotonic, never reused)
	// bondGens is the bond generation per NodeID; absent = 0 (no bond change
	// since open). It only holds NodeIDs present in entries, so it is bounded
	// by maxNodes.
	bondGens map[p2p.NodeID]uint64

	maxNodes      int
	maxNodesPerIP int

	entries   map[p2p.NodeID]*nodeDBEntry
	byIP      map[string]map[p2p.NodeID]*nodeDBEntry // capped entries per IP key
	byGroup   map[string]map[p2p.NodeID]*nodeDBEntry // unprotected entries per origin group
	protected map[p2p.NodeID]struct{}
	seq       uint64

	// deletesSinceCompact counts NodeIDs deleted since the "n:" range was last
	// compacted. compacting marks the single compaction allowed in flight, and
	// compactWG lets Close wait for it so the caller can close the engine.
	deletesSinceCompact int
	compacting          bool
	compactWG           sync.WaitGroup
}

// NewNodeDB opens or initializes a Discovery v4 nodeDB on engine with the
// default NodeDBMaxNodes and NodeDBMaxNodesPerIP limits.
// If engine is nil, an in-memory KVEngine is created.
func NewNodeDB(engine storage.KVEngine, clock common.Clock) (*NodeDB, error) {
	return NewNodeDBWithLimits(engine, clock, NodeDBLimits{})
}

// NewNodeDBWithLimits opens or initializes a Discovery v4 nodeDB on engine with
// explicit capacity limits. An existing nodeDB that exceeds them is trimmed
// with the same per-IP and origin-diverse policy before it is returned.
func NewNodeDBWithLimits(engine storage.KVEngine, clock common.Clock, limits NodeDBLimits) (*NodeDB, error) {
	return OpenNodeDBWithOptions(engine, clock, NodeDBOptions{Limits: limits})
}

// OpenNodeDBWithOptions opens or initializes a Discovery v4 nodeDB on engine.
// opts.ProtectedIDs are protected before the persisted index is loaded, so the
// trim of an existing nodeDB that exceeds opts.Limits never evicts them.
func OpenNodeDBWithOptions(engine storage.KVEngine, clock common.Clock, opts NodeDBOptions) (*NodeDB, error) {
	if engine == nil {
		engine = storage.NewMemEngine()
	}
	if clock == nil {
		clock = common.NewRealClock()
	}
	limits := opts.Limits
	if limits.MaxNodes <= 0 {
		limits.MaxNodes = NodeDBMaxNodes
	}
	if limits.MaxNodesPerIP <= 0 {
		limits.MaxNodesPerIP = NodeDBMaxNodesPerIP
	}
	db := &NodeDB{
		engine:        engine,
		clock:         clock,
		maxNodes:      limits.MaxNodes,
		maxNodesPerIP: limits.MaxNodesPerIP,
		bondGens:      make(map[p2p.NodeID]uint64),
		entries:       make(map[p2p.NodeID]*nodeDBEntry),
		byIP:          make(map[string]map[p2p.NodeID]*nodeDBEntry),
		byGroup:       make(map[string]map[p2p.NodeID]*nodeDBEntry),
		protected:     make(map[p2p.NodeID]struct{}, len(opts.ProtectedIDs)),
	}
	for _, id := range opts.ProtectedIDs {
		db.protected[id] = struct{}{}
	}
	if err := db.ensureVersion(); err != nil {
		return nil, err
	}
	if err := db.loadLocked(); err != nil {
		return nil, err
	}
	return db, nil
}

// ensureVersion writes the schema version to a new nodeDB. On a version
// mismatch it drops every stale "n:" record with a range deletion and writes
// the current version in the same atomic batch, so a crash never leaves stale
// records under the current version, then compacts the dropped range.
func (db *NodeDB) ensureVersion() error {
	upper := storage.PrefixUpperBound(nodeDBItemPrefix)
	reset := false
	val, closer, err := db.engine.Get(nodeDBVersionKey)
	if err == nil {
		ver, n := binary.Varint(val)
		_ = closer.Close()
		if n > 0 && ver == NodeDBVersion {
			return nil
		}
		reset = true
	} else if !errors.Is(err, storage.ErrNotFound) {
		return fmt.Errorf("legacy nodedb: reading version: %w", err)
	}

	var buf [binary.MaxVarintLen64]byte
	n := binary.PutVarint(buf[:], NodeDBVersion)
	batch := db.engine.NewBatch()
	defer func() { _ = batch.Close() }()
	if reset {
		if err := batch.DeleteRange(nodeDBItemPrefix, upper); err != nil {
			return err
		}
	}
	if err := batch.Set(nodeDBVersionKey, buf[:n]); err != nil {
		return err
	}
	if err := batch.Commit(false); err != nil {
		return fmt.Errorf("legacy nodedb: writing version: %w", err)
	}
	if reset {
		db.compactAtOpen(nodeDBCompactAfterDeletes)
	}
	return nil
}

// compactAtOpen compacts the "n:" range after open deleted records. A failure
// leaves the deletions counted so the first ExpireNodes retries it.
func (db *NodeDB) compactAtOpen(deleted int) {
	if err := db.engine.Compact(nodeDBItemPrefix, storage.PrefixUpperBound(nodeDBItemPrefix)); err != nil {
		db.deletesSinceCompact += max(deleted, nodeDBCompactAfterDeletes)
	}
}

// splitNodeKey parses "n:" || id[64] || ":<field>" into id and ":<field>".
func splitNodeKey(k []byte) (id p2p.NodeID, suffix []byte, ok bool) {
	idEnd := len(nodeDBItemPrefix) + len(id)
	if len(k) <= idEnd+1 || k[idEnd] != ':' || !bytes.HasPrefix(k, nodeDBItemPrefix) {
		return id, nil, false
	}
	copy(id[:], k[len(nodeDBItemPrefix):idEnd])
	return id, k[idEnd:], true
}

// applyField records one persisted "n:<id><suffix>" value in e.
func (e *nodeDBEntry) applyField(suffix, v []byte) {
	switch {
	case bytes.Equal(suffix, nodeDBDiscoverRoot):
		e.hasDiscover = true
		if n, err := decodeEnodeRLP(append([]byte(nil), v...)); err == nil {
			e.nodeIP = canonicalNodeIP(n.IP)
		}
	case bytes.Equal(suffix, nodeDBBondIPSuffix):
		e.bondIP = canonicalNodeIP(append([]byte(nil), v...))
	case bytes.Equal(suffix, nodeDBLastPingSuffix):
		if sec, n := binary.Varint(v); n > 0 {
			e.lastPing = sec
		}
	case bytes.Equal(suffix, nodeDBLastPongSuffix):
		if sec, n := binary.Varint(v); n > 0 {
			e.lastPong = sec
		}
	}
}

// loadLocked rebuilds the in-memory index from the persisted "n:" keys and
// trims a nodeDB written without bounds (or with larger ones) down to the
// configured limits. Memory stays bounded while loading an oversized nodeDB:
// per-IP limits apply as each NodeID is read, and the index is trimmed back to
// maxNodes whenever it reaches twice that size.
//
// Trimmed NodeIDs are deleted in atomic batches of at most
// nodeDBDeleteBatchSize identities, so a failure or crash part-way leaves a
// valid nodeDB that the next open keeps trimming. Whenever a batch is due the
// scan stops at a NodeID boundary and closes its iterator before committing,
// then resumes from that key; the final compaction also runs with no iterator
// open. An open iterator pins the pre-trim LSM version, which would keep the
// deleted records' files on disk.
func (db *NodeDB) loadLocked() error {
	upper := storage.PrefixUpperBound(nodeDBItemPrefix)
	var (
		cur     *nodeDBEntry
		pending []p2p.NodeID
		deleted int
	)
	flush := func() error {
		for len(pending) > 0 {
			chunk := pending[:min(len(pending), nodeDBDeleteBatchSize)]
			n, err := db.deleteIDsLocked(chunk)
			deleted += n
			if err != nil {
				return fmt.Errorf("legacy nodedb: trimming at open: %w", err)
			}
			pending = pending[len(chunk):]
		}
		pending = nil
		return nil
	}
	finish := func() {
		if cur == nil {
			return
		}
		e := cur
		cur = nil
		db.seq++
		e.seq = db.seq
		db.classifyLocked(e)
		db.linkLocked(e)
		if e.capped {
			if set := db.byIP[e.ipKey]; len(set) > db.maxNodesPerIP {
				v := nodeDBOldestOf(set, nil, nil)
				db.unlinkLocked(v)
				pending = append(pending, v.id)
			}
		}
		if len(db.entries) >= 2*db.maxNodes {
			for _, v := range db.trimLocked(db.maxNodes) {
				pending = append(pending, v.id)
			}
		}
	}
	// scan indexes keys from lower until the end of the range (resume == nil)
	// or until a deletion batch is due at a NodeID boundary, returning the
	// first key of the next NodeID. Its iterator is closed when it returns.
	scan := func(lower []byte) (resume []byte, err error) {
		iter, err := db.engine.NewIter(lower, upper)
		if err != nil {
			return nil, err
		}
		defer func() { _ = iter.Close() }()
		for iter.First(); iter.Valid(); iter.Next() {
			k := iter.Key()
			id, suffix, ok := splitNodeKey(k)
			if !ok {
				continue
			}
			if cur == nil || cur.id != id {
				finish()
				if len(pending) >= nodeDBDeleteBatchSize {
					return append([]byte(nil), k...), nil
				}
				cur = &nodeDBEntry{id: id}
			}
			cur.applyField(suffix, iter.Value())
		}
		return nil, iter.Error()
	}

	for lower := nodeDBItemPrefix; lower != nil; {
		resume, err := scan(lower)
		if err != nil {
			return fmt.Errorf("legacy nodedb: loading index: %w", err)
		}
		if err := flush(); err != nil {
			return err
		}
		lower = resume
	}
	finish()
	for _, v := range db.trimLocked(db.maxNodes) {
		pending = append(pending, v.id)
	}
	if err := flush(); err != nil {
		return err
	}
	if deleted > 0 {
		db.compactAtOpen(deleted)
	}
	return nil
}

// classifyLocked derives e's protection, per-IP key and origin group. An entry
// without a usable IP, including one whose only IP is unspecified (0.0.0.0 or
// ::), is charged to the capped unknown-IP bucket; isLegacyExemptIP would
// otherwise exempt the unspecified addresses.
func (db *NodeDB) classifyLocked(e *nodeDBEntry) {
	_, e.protected = db.protected[e.id]
	ip := e.accountingIP() // nil for unspecified addresses
	e.ipKey = nodeDBIPKey(ip)
	e.group = nodeDBOriginGroup(ip)
	e.capped = !e.protected && (ip == nil || !isLegacyExemptIP(ip))
}

func (db *NodeDB) linkLocked(e *nodeDBEntry) {
	db.entries[e.id] = e
	if e.protected {
		return
	}
	g := db.byGroup[e.group]
	if g == nil {
		g = make(map[p2p.NodeID]*nodeDBEntry)
		db.byGroup[e.group] = g
	}
	g[e.id] = e
	if e.capped {
		s := db.byIP[e.ipKey]
		if s == nil {
			s = make(map[p2p.NodeID]*nodeDBEntry)
			db.byIP[e.ipKey] = s
		}
		s[e.id] = e
	}
}

func (db *NodeDB) unlinkLocked(e *nodeDBEntry) {
	if db.entries[e.id] == e {
		delete(db.entries, e.id)
	}
	if g := db.byGroup[e.group]; g != nil && g[e.id] == e {
		delete(g, e.id)
		if len(g) == 0 {
			delete(db.byGroup, e.group)
		}
	}
	if s := db.byIP[e.ipKey]; s != nil && s[e.id] == e {
		delete(s, e.id)
		if len(s) == 0 {
			delete(db.byIP, e.ipKey)
		}
	}
}

// dropLocked removes e, whose "n:<id>:*" keys were just deleted, from the index
// and forgets its bond generation. Capacity evictions and deletions go through
// it (expiry and the trim at open through deleteIDsLocked), so bondGens holds
// only indexed NodeIDs and cannot grow with identity churn (LUP-175). A later
// bond with the same NodeID gets a fresh generation from lastGen, never an old
// one, so a generation read before the removal can not match again.
func (db *NodeDB) dropLocked(e *nodeDBEntry) {
	db.unlinkLocked(e)
	delete(db.bondGens, e.id)
}

func nodeDBContains(list []*nodeDBEntry, e *nodeDBEntry) bool {
	for _, x := range list {
		if x == e {
			return true
		}
	}
	return false
}

// nodeDBOldestOf returns the least recently active member of set other than
// skip and the entries in exclude (nil if none remain).
func nodeDBOldestOf(set map[p2p.NodeID]*nodeDBEntry, skip *p2p.NodeID, exclude []*nodeDBEntry) *nodeDBEntry {
	var oldest *nodeDBEntry
	for id, m := range set {
		if (skip != nil && id == *skip) || nodeDBContains(exclude, m) {
			continue
		}
		if oldest == nil || nodeDBOlder(m, oldest) {
			oldest = m
		}
	}
	return oldest
}

// admitLocked returns the entries that must be evicted so that next, the
// post-write state of next.id (cur is its current state, nil if not yet
// persisted), fits the per-IP and global limits.
func (db *NodeDB) admitLocked(cur, next *nodeDBEntry) ([]*nodeDBEntry, error) {
	db.classifyLocked(next)
	var victims []*nodeDBEntry

	// Per-IP limit: only checked when next starts being charged to an IP.
	if next.capped && (cur == nil || !cur.capped || cur.ipKey != next.ipKey) {
		set := db.byIP[next.ipKey]
		others := len(set)
		if _, in := set[next.id]; in {
			others--
		}
		for others-len(victims) >= db.maxNodesPerIP {
			v := nodeDBOldestOf(set, &next.id, victims)
			if v == nil {
				break
			}
			victims = append(victims, v)
		}
	}

	// Global limit: only a new NodeID grows the nodeDB.
	if cur == nil {
		for len(db.entries)+1-len(victims) > db.maxNodes {
			v := db.selectGlobalVictimLocked(next, victims)
			if v == nil {
				return nil, ErrNodeDBFull
			}
			victims = append(victims, v)
		}
	}
	return victims, nil
}

// selectGlobalVictimLocked picks the least recently active entry of the
// largest origin group, counting the incoming entry in its own group and
// ignoring entries already chosen in exclude. Ties between equally large
// groups evict the least recently active candidate among them.
func (db *NodeDB) selectGlobalVictimLocked(incoming *nodeDBEntry, exclude []*nodeDBEntry) *nodeDBEntry {
	var (
		best     *nodeDBEntry
		bestSize int
	)
	for g, members := range db.byGroup {
		var oldest *nodeDBEntry
		size := 0
		for id, m := range members {
			if id == incoming.id || nodeDBContains(exclude, m) {
				continue
			}
			size++
			if oldest == nil || nodeDBOlder(m, oldest) {
				oldest = m
			}
		}
		if oldest == nil {
			continue
		}
		if !incoming.protected && g == incoming.group {
			size++
		}
		if best == nil || size > bestSize || (size == bestSize && nodeDBOlder(oldest, best)) {
			best = oldest
			bestSize = size
		}
	}
	return best
}

// trimLocked unlinks and returns the entries to evict so that at most target
// NodeIDs remain. It keeps the most recently active entries of every origin
// group up to a common level, so the largest groups shrink first; this is the
// bulk form of the one-at-a-time policy of selectGlobalVictimLocked.
func (db *NodeDB) trimLocked(target int) []*nodeDBEntry {
	if len(db.entries) <= target {
		return nil
	}
	evictable := 0
	for _, g := range db.byGroup {
		evictable += len(g)
	}
	budget := max(target-(len(db.entries)-evictable), 0)
	if evictable <= budget {
		return nil
	}

	groups := make([][]*nodeDBEntry, 0, len(db.byGroup))
	maxSize := 0
	for _, g := range db.byGroup {
		ms := make([]*nodeDBEntry, 0, len(g))
		for _, e := range g {
			ms = append(ms, e)
		}
		sort.Slice(ms, func(i, j int) bool { return nodeDBOlder(ms[j], ms[i]) })
		groups = append(groups, ms)
		maxSize = max(maxSize, len(ms))
	}
	kept := func(level int) int {
		s := 0
		for _, g := range groups {
			s += min(len(g), level)
		}
		return s
	}
	// Largest level whose per-group allowance fits the budget; kept(0) == 0.
	level := sort.Search(maxSize+1, func(l int) bool { return kept(l) > budget }) - 1
	rem := budget - kept(level)

	var boundary, victims []*nodeDBEntry
	for _, g := range groups {
		if len(g) > level {
			boundary = append(boundary, g[level])
			victims = append(victims, g[level+1:]...)
		}
	}
	sort.Slice(boundary, func(i, j int) bool { return nodeDBOlder(boundary[j], boundary[i]) })
	victims = append(victims, boundary[rem:]...)
	for _, v := range victims {
		db.unlinkLocked(v)
	}
	return victims
}

// writeLocked applies mutate to a copy of id's index entry, evicts whatever the
// limits require, and commits those deletions together with the keys written
// by sets in one atomic batch. The index changes only after a successful
// commit. touch marks the write as activity for least-recently-active order.
func (db *NodeDB) writeLocked(id p2p.NodeID, touch bool, mutate func(e *nodeDBEntry), sets func(b storage.KVBatch) error) error {
	cur := db.entries[id]
	next := &nodeDBEntry{id: id}
	if cur != nil {
		*next = *cur
	}
	mutate(next)
	if touch || cur == nil {
		db.seq++
		next.seq = db.seq
	}
	victims, err := db.admitLocked(cur, next)
	if err != nil {
		return err
	}

	batch := db.engine.NewBatch()
	defer func() { _ = batch.Close() }()
	for _, v := range victims {
		if err := db.deleteKeysToBatchLocked(batch, v.id); err != nil {
			return err
		}
	}
	if err := sets(batch); err != nil {
		return err
	}
	if err := batch.Commit(false); err != nil {
		return err
	}

	for _, v := range victims {
		db.dropLocked(v)
	}
	db.deletesSinceCompact += len(victims)
	if cur != nil {
		db.unlinkLocked(cur)
	}
	db.linkLocked(next)
	return nil
}

func makeNodeKey(id p2p.NodeID, suffix []byte) []byte {
	k := make([]byte, len(nodeDBItemPrefix)+len(id)+len(suffix))
	pos := copy(k, nodeDBItemPrefix)
	pos += copy(k[pos:], id[:])
	copy(k[pos:], suffix)
	return k
}

func encodeEnodeRLP(n *p2p.Enode) []byte {
	ipBytes := []byte(n.IP)
	if ip4 := n.IP.To4(); ip4 != nil {
		ipBytes = ip4
	}
	var body []byte
	body = rlp.AppendBytes(body, ipBytes)
	body = rlp.AppendUint64(body, uint64(n.UDP))
	body = rlp.AppendUint64(body, uint64(n.TCP))
	body = rlp.AppendBytes(body, n.ID[:])
	return rlp.AppendList(nil, body)
}

func decodeEnodeRLP(raw []byte) (*p2p.Enode, error) {
	list, rest, err := rlp.SplitList(raw)
	if err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("legacy nodedb: corrupt enode RLP")
	}
	ipBytes, list, err := rlp.SplitString(list)
	if err != nil || (len(ipBytes) != net.IPv4len && len(ipBytes) != net.IPv6len) {
		return nil, fmt.Errorf("legacy nodedb: invalid IP bytes")
	}
	udp, list, err := rlp.DecodeUint64(list)
	if err != nil || udp > 0xffff {
		return nil, fmt.Errorf("legacy nodedb: invalid UDP port")
	}
	tcp, list, err := rlp.DecodeUint64(list)
	if err != nil || tcp > 0xffff {
		return nil, fmt.Errorf("legacy nodedb: invalid TCP port")
	}
	idBytes, list, err := rlp.SplitString(list)
	if err != nil || len(list) != 0 {
		return nil, fmt.Errorf("legacy nodedb: invalid NodeID field")
	}
	id, err := p2p.NodeIDFromBytes(idBytes)
	if err != nil {
		return nil, err
	}
	ip := make(net.IP, len(ipBytes))
	copy(ip, ipBytes)
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	return &p2p.Enode{
		ID:  id,
		IP:  ip,
		UDP: uint16(udp),
		TCP: uint16(tcp),
	}, nil
}

func (db *NodeDB) fetchInt64Locked(key []byte) int64 {
	val, closer, err := db.engine.Get(key)
	if err != nil {
		return 0
	}
	v, n := binary.Varint(val)
	_ = closer.Close()
	if n <= 0 {
		return 0
	}
	return v
}

func setInt64(b storage.KVBatch, key []byte, v int64) error {
	var buf [binary.MaxVarintLen64]byte
	n := binary.PutVarint(buf[:], v)
	return b.Set(key, buf[:n])
}

// Node retrieves a stored Enode by NodeID.
func (db *NodeDB) Node(id p2p.NodeID) (*p2p.Enode, bool) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, false
	}
	return db.nodeLocked(id)
}

func (db *NodeDB) nodeLocked(id p2p.NodeID) (*p2p.Enode, bool) {
	val, closer, err := db.engine.Get(makeNodeKey(id, nodeDBDiscoverRoot))
	if err != nil {
		return nil, false
	}
	raw := make([]byte, len(val))
	copy(raw, val)
	_ = closer.Close()

	n, err := decodeEnodeRLP(raw)
	if err != nil {
		return nil, false
	}
	return n, true
}

// Len returns the number of distinct NodeIDs persisted in the nodeDB.
func (db *NodeDB) Len() int {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return len(db.entries)
}

// ProtectNode exempts id (a configured seed) from capacity eviction and from
// the per-IP limit. Protected entries still count toward MaxNodes.
func (db *NodeDB) ProtectNode(id p2p.NodeID) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if _, ok := db.protected[id]; ok {
		return
	}
	db.protected[id] = struct{}{}
	if e := db.entries[id]; e != nil {
		db.unlinkLocked(e)
		db.classifyLocked(e)
		db.linkLocked(e)
	}
}

// UpdateNode persists or updates n in the nodeDB unconditionally, admitting a
// new NodeID under the per-IP and global limits. If n names a different
// endpoint than a port-verified bond, that bond stops counting (see
// BondedNode). Discovery uses UpdateNodeIfUnbonded so that an unverified record
// never displaces a bonded one.
func (db *NodeDB) UpdateNode(n *p2p.Enode) error {
	if n == nil {
		return errors.New("legacy nodedb: nil node")
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return storage.ErrClosed
	}
	return db.setDiscoverLocked(n)
}

// setDiscoverLocked writes n as the ":discover" record of n.ID through
// writeLocked, so a new NodeID is admitted under the limits.
func (db *NodeDB) setDiscoverLocked(n *p2p.Enode) error {
	return db.writeLocked(n.ID, true, func(e *nodeDBEntry) {
		e.hasDiscover = true
		e.nodeIP = canonicalNodeIP(n.IP)
	}, func(b storage.KVBatch) error {
		return b.Set(makeNodeKey(n.ID, nodeDBDiscoverRoot), encodeEnodeRLP(n))
	})
}

// RecordBond atomically persists a completed ping->pong bond with n: its
// endpoint (:discover), :lastping, :lastpong, the bonding IP (:bondip, when
// bondIP is non-nil) and a reset :findfail counter. A new NodeID is admitted
// under the per-IP and global limits in the same batch.
//
// Like UpdateLastPongFromIP it proves no UDP port, so it clears any ":bondport"
// and bumps the bond generation: the result is the IP-only bond that builds
// before LUP-175 wrote, which BondedNode does not treat as port-verified.
// Discovery records Pongs with CommitBond.
func (db *NodeDB) RecordBond(n *p2p.Enode, bondIP net.IP, pingAt, pongAt time.Time) error {
	if n == nil {
		return errors.New("legacy nodedb: nil node")
	}
	cip := canonicalNodeIP(bondIP)
	pingSec := pingAt.UTC().Unix()
	pongSec := pongAt.UTC().Unix()
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return storage.ErrClosed
	}
	if err := db.writeLocked(n.ID, true, func(e *nodeDBEntry) {
		e.hasDiscover = true
		e.nodeIP = canonicalNodeIP(n.IP)
		e.lastPing = pingSec
		e.lastPong = pongSec
		if cip != nil {
			e.bondIP = cip
		}
	}, func(b storage.KVBatch) error {
		if err := b.Set(makeNodeKey(n.ID, nodeDBDiscoverRoot), encodeEnodeRLP(n)); err != nil {
			return err
		}
		if err := setInt64(b, makeNodeKey(n.ID, nodeDBLastPingSuffix), pingSec); err != nil {
			return err
		}
		if err := setInt64(b, makeNodeKey(n.ID, nodeDBLastPongSuffix), pongSec); err != nil {
			return err
		}
		if err := setInt64(b, makeNodeKey(n.ID, nodeDBFindFailSuffix), 0); err != nil {
			return err
		}
		if cip != nil {
			if err := b.Set(makeNodeKey(n.ID, nodeDBBondIPSuffix), cip); err != nil {
				return err
			}
		}
		return b.Delete(makeNodeKey(n.ID, nodeDBBondPortSuffix))
	}); err != nil {
		return err
	}
	db.bumpGenLocked(n.ID)
	return nil
}

// DeleteNode deletes all nodeDB records associated with id.
func (db *NodeDB) DeleteNode(id p2p.NodeID) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return storage.ErrClosed
	}
	return db.deleteNodeLocked(id)
}

// deleteKeysToBatchLocked adds a deletion of every "n:<id>:*" key to batch.
func (db *NodeDB) deleteKeysToBatchLocked(batch storage.KVBatch, id p2p.NodeID) error {
	prefix := makeNodeKey(id, []byte(":"))
	upper := storage.PrefixUpperBound(prefix)
	iter, err := db.engine.NewIter(prefix, upper)
	if err != nil {
		return err
	}
	defer func() { _ = iter.Close() }()
	for iter.First(); iter.Valid(); iter.Next() {
		k := make([]byte, len(iter.Key()))
		copy(k, iter.Key())
		if err := batch.Delete(k); err != nil {
			return err
		}
	}
	return iter.Error()
}

func (db *NodeDB) deleteNodeLocked(id p2p.NodeID) error {
	batch := db.engine.NewBatch()
	defer func() { _ = batch.Close() }()
	if err := db.deleteKeysToBatchLocked(batch, id); err != nil {
		return err
	}
	if batch.Count() > 0 {
		if err := batch.Commit(false); err != nil {
			return err
		}
	}
	if e := db.entries[id]; e != nil {
		db.dropLocked(e)
		db.deletesSinceCompact++
	}
	return nil
}

// deleteIDsLocked deletes every key of ids in atomic batches of at most
// nodeDBDeleteBatchSize NodeIDs, unlinking each batch's entries from the index
// (when still linked) and forgetting their bond generations once it commits.
// It returns how many NodeIDs were deleted before any error; each batch removes
// whole identities, so a failure part-way never leaves a partial one. The
// caller accounts the deletions.
func (db *NodeDB) deleteIDsLocked(ids []p2p.NodeID) (int, error) {
	deleted := 0
	for len(ids) > 0 {
		chunk := ids[:min(len(ids), nodeDBDeleteBatchSize)]
		if err := db.deleteBatchLocked(chunk); err != nil {
			return deleted, err
		}
		for _, id := range chunk {
			if e := db.entries[id]; e != nil {
				db.unlinkLocked(e)
			}
			delete(db.bondGens, id)
		}
		deleted += len(chunk)
		ids = ids[len(chunk):]
	}
	return deleted, nil
}

func (db *NodeDB) deleteBatchLocked(ids []p2p.NodeID) error {
	batch := db.engine.NewBatch()
	defer func() { _ = batch.Close() }()
	for _, id := range ids {
		if err := db.deleteKeysToBatchLocked(batch, id); err != nil {
			return err
		}
	}
	if batch.Count() == 0 {
		return nil
	}
	return batch.Commit(false)
}

// LastPing returns the last recorded ping time for id (zero if absent).
func (db *NodeDB) LastPing(id p2p.NodeID) time.Time {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return time.Time{}
	}
	sec := db.fetchInt64Locked(makeNodeKey(id, nodeDBLastPingSuffix))
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// UpdateLastPing stores the last ping timestamp for id if id is persisted. It
// never admits a new NodeID: a ping to an unknown, evicted or expired peer is
// not stored, so a late ping cannot recreate an identity as an orphan
// :lastping record and evict another one from the unknown-IP bucket.
func (db *NodeDB) UpdateLastPing(id p2p.NodeID, t time.Time) error {
	_, err := db.touchLastPing(id, t)
	return err
}

// touchLastPing is UpdateLastPing that also reports whether id was persisted.
func (db *NodeDB) touchLastPing(id p2p.NodeID, t time.Time) (bool, error) {
	sec := t.UTC().Unix()
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return false, storage.ErrClosed
	}
	if db.entries[id] == nil {
		return false, nil
	}
	return true, db.writeLocked(id, true, func(e *nodeDBEntry) {
		e.lastPing = sec
	}, func(b storage.KVBatch) error {
		return setInt64(b, makeNodeKey(id, nodeDBLastPingSuffix), sec)
	})
}

// LastPong returns the last recorded pong time for id (zero if absent).
func (db *NodeDB) LastPong(id p2p.NodeID) time.Time {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return time.Time{}
	}
	sec := db.fetchInt64Locked(makeNodeKey(id, nodeDBLastPongSuffix))
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// UpdateLastPong stores the last pong timestamp for id and resets findnode failure count.
// Like UpdateLastPongFromIP it records no UDP port; see CommitBond.
func (db *NodeDB) UpdateLastPong(id p2p.NodeID, t time.Time) error {
	return db.UpdateLastPongFromIP(id, nil, t)
}

// UpdateLastPongFromIP stores the last pong timestamp, resets findnode failure count,
// and records the UDP sender IP that completed the bond (when ip is non-nil).
//
// It proves no UDP port, so it clears any ":bondport": the result is an IP-only
// bond (HasBondWithIP) that BondedNode does not treat as port-verified. Discovery
// records Pongs with CommitBond.
func (db *NodeDB) UpdateLastPongFromIP(id p2p.NodeID, ip net.IP, t time.Time) error {
	cip := canonicalNodeIP(ip)
	sec := t.UTC().Unix()
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return storage.ErrClosed
	}
	if err := db.writeLocked(id, true, func(e *nodeDBEntry) {
		e.lastPong = sec
		if cip != nil {
			e.bondIP = cip
		}
	}, func(b storage.KVBatch) error {
		if err := setInt64(b, makeNodeKey(id, nodeDBLastPongSuffix), sec); err != nil {
			return err
		}
		if err := setInt64(b, makeNodeKey(id, nodeDBFindFailSuffix), 0); err != nil {
			return err
		}
		if cip != nil {
			if err := b.Set(makeNodeKey(id, nodeDBBondIPSuffix), cip); err != nil {
				return err
			}
		}
		return b.Delete(makeNodeKey(id, nodeDBBondPortSuffix))
	}); err != nil {
		return err
	}
	db.bumpGenLocked(id)
	return nil
}

// bumpGenLocked gives id a fresh bond generation. It must only be called after
// a successful writeLocked for id, which guarantees id is indexed.
func (db *NodeDB) bumpGenLocked(id p2p.NodeID) uint64 {
	db.lastGen++
	db.bondGens[id] = db.lastGen
	return db.lastGen
}

// fetchPortLocked returns the port stored under key, or 0 if absent or invalid.
func (db *NodeDB) fetchPortLocked(key []byte) uint16 {
	v := db.fetchInt64Locked(key)
	if v <= 0 || v > 0xffff {
		return 0
	}
	return uint16(v)
}

// bondEndpointLocked returns the UDP endpoint and time of id's last recorded
// Pong. port is 0 for IP-only bonds, including every bond written before
// ":bondport" existed.
func (db *NodeDB) bondEndpointLocked(id p2p.NodeID) (ip net.IP, port uint16, lastPong time.Time) {
	if sec := db.fetchInt64Locked(makeNodeKey(id, nodeDBLastPongSuffix)); sec > 0 {
		lastPong = time.Unix(sec, 0).UTC()
	}
	if val, closer, err := db.engine.Get(makeNodeKey(id, nodeDBBondIPSuffix)); err == nil {
		ip = canonicalNodeIP(val)
		_ = closer.Close()
	}
	return ip, db.fetchPortLocked(makeNodeKey(id, nodeDBBondPortSuffix)), lastPong
}

// sameIP reports whether a and b are the same valid IP, in any encoding.
func sameIP(a, b net.IP) bool {
	ca := canonicalNodeIP(a)
	return ca != nil && ca.Equal(canonicalNodeIP(b))
}

// endpointIs reports whether n is the UDP endpoint (ip, port).
func endpointIs(n *p2p.Enode, ip net.IP, port uint16) bool {
	return port != 0 && n.UDP == port && sameIP(n.IP, ip)
}

// bondedLocked returns id's stored record if it is still the exact (IP, UDP)
// endpoint of a port-verified Pong received within maxAge.
func (db *NodeDB) bondedLocked(id p2p.NodeID, maxAge time.Duration) (*p2p.Enode, bool) {
	rec, ok := db.nodeLocked(id)
	if !ok {
		return nil, false
	}
	ip, port, lastPong := db.bondEndpointLocked(id)
	if lastPong.IsZero() || !endpointIs(rec, ip, port) {
		return nil, false
	}
	if age := db.clock.Now().Sub(lastPong); age < 0 || age >= maxAge {
		return nil, false
	}
	return rec, true
}

// bondIsLocked reports whether gen is id's current bond generation and the
// stored record and bond still name the endpoint (ip, port).
func (db *NodeDB) bondIsLocked(id p2p.NodeID, ip net.IP, port uint16, gen uint64) bool {
	if db.bondGens[id] != gen {
		return false
	}
	rec, ok := db.nodeLocked(id)
	if !ok || !endpointIs(rec, ip, port) {
		return false
	}
	bip, bport, _ := db.bondEndpointLocked(id)
	return bport == port && sameIP(bip, ip)
}

// BondedNode returns id's stored record and bond generation when the record is
// the exact (IP, UDP) endpoint of a port-verified Pong received within maxAge.
// That record is the only endpoint a cached bond vouches for.
func (db *NodeDB) BondedNode(id p2p.NodeID, maxAge time.Duration) (*p2p.Enode, uint64, bool) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, 0, false
	}
	rec, ok := db.bondedLocked(id, maxAge)
	if !ok {
		return nil, 0, false
	}
	return rec, db.bondGens[id], true
}

// HasBondWithEndpoint reports whether id holds a port-verified bond, received
// within maxAge, at exactly the UDP endpoint (ip, port).
func (db *NodeDB) HasBondWithEndpoint(id p2p.NodeID, ip net.IP, port uint16, maxAge time.Duration) bool {
	rec, _, ok := db.BondedNode(id, maxAge)
	return ok && endpointIs(rec, ip, port)
}

// BondCurrent reports whether gen is still id's bond generation and the stored
// record and bond still name the endpoint (ip, port), i.e. whether a bond read
// earlier through BondedNode has not been replaced or evicted since.
func (db *NodeDB) BondCurrent(id p2p.NodeID, ip net.IP, port uint16, gen uint64) bool {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return !db.closed && db.bondIsLocked(id, ip, port, gen)
}

// PeerTCP returns the TCP port id last confirmed in its own signed PING, or 0.
func (db *NodeDB) PeerTCP(id p2p.NodeID) uint16 {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return 0
	}
	return db.fetchPortLocked(makeNodeKey(id, nodeDBPeerTCPSuffix))
}

// CommitBond records a completed Ping->Pong with n's UDP endpoint. In one batch
// it stores the record, the Ping time (unless pingAt is zero), the Pong time,
// the bonded IP and UDP port, and a zero findnode failure count; it then bumps
// id's bond generation. It returns the stored record and new generation.
//
// The batch goes through writeLocked: a new NodeID is admitted under the per-IP
// and global limits, any identity it displaces is deleted in the same batch,
// and ErrNodeDBFull (or a storage error) records nothing and leaves an existing
// bond and its generation untouched.
//
// The UDP endpoint is what the Pong proved. The TCP port is not proven by a
// Pong, so it is taken from n only when tcpConfirmed (n.TCP comes from the
// peer's own signed PING) or when no peer-confirmed TCP port is stored yet.
// Otherwise the peer-confirmed port is kept, so a third party's record cannot
// redirect TCP dials. A zero TCP port falls back to the UDP port.
func (db *NodeDB) CommitBond(n *p2p.Enode, tcpConfirmed bool, pingAt, pongAt time.Time) (*p2p.Enode, uint64, error) {
	rec, gen, _, err := db.commitBond(n, tcpConfirmed, pingAt, pongAt, nil)
	return rec, gen, err
}

// BondGeneration returns id's current bond generation: 0 when id's bond has
// not changed since the nodeDB was opened, or id is not persisted. A caller
// about to probe an endpoint it verified earlier reads it first and passes it
// to RefreshBond.
func (db *NodeDB) BondGeneration(id p2p.NodeID) uint64 {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.bondGens[id]
}

// RefreshBond is CommitBond for the Pong that answered a liveness probe of n,
// a UDP endpoint the caller verified earlier and still holds in its routing
// table. since is id's bond generation (BondGeneration) read before the probe's
// Ping was sent.
//
// The probed endpoint may be older than the nodeDB's. If id's bond changed
// after since, because another Pong re-bonded the peer or migrated it to
// another endpoint while the probe was in flight, that newer bond is left
// untouched and refreshed is false. Generations are never reused, so a bond
// made after since is always detected, also when id was deleted in between.
//
// Otherwise the Pong is recorded exactly as CommitBond records one, with n.TCP
// not peer-confirmed: one atomic batch through writeLocked that stores the
// endpoint, the times, ":bondip" and ":bondport" and bumps the generation. A
// bond that merely aged out is thus renewed in place, and a NodeID that
// ExpireNodes or a capacity eviction removed is admitted again under the
// per-IP and global limits. The refreshed bond is always indexed, so it expires
// by its new Pong time and never leaves keys the index does not know.
func (db *NodeDB) RefreshBond(n *p2p.Enode, since uint64, pingAt, pongAt time.Time) (stored *p2p.Enode, gen uint64, refreshed bool, err error) {
	return db.commitBond(n, false, pingAt, pongAt, &since)
}

// commitBond implements CommitBond and, with a non-nil since, RefreshBond. It
// reports whether the bond was written.
func (db *NodeDB) commitBond(n *p2p.Enode, tcpConfirmed bool, pingAt, pongAt time.Time, since *uint64) (*p2p.Enode, uint64, bool, error) {
	var ip net.IP
	if n != nil {
		ip = canonicalNodeIP(n.IP)
	}
	if ip == nil || n.UDP == 0 {
		return nil, 0, false, errors.New("legacy nodedb: invalid bond endpoint")
	}
	id := n.ID
	pongSec := pongAt.UTC().Unix()
	var pingSec int64 // <= 0: no Ping time to record
	if !pingAt.IsZero() {
		pingSec = pingAt.UTC().Unix()
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil, 0, false, storage.ErrClosed
	}
	if since != nil && db.bondGens[id] > *since {
		return nil, 0, false, nil
	}
	tcp := n.TCP
	if tcp == 0 {
		tcp = n.UDP
	}
	if !tcpConfirmed {
		if peerTCP := db.fetchPortLocked(makeNodeKey(id, nodeDBPeerTCPSuffix)); peerTCP != 0 {
			tcp = peerTCP
		}
	}
	rec := &p2p.Enode{ID: id, IP: ip, UDP: n.UDP, TCP: tcp}

	if err := db.writeLocked(id, true, func(e *nodeDBEntry) {
		e.hasDiscover = true
		e.nodeIP = ip
		e.bondIP = ip
		e.lastPong = pongSec
		if pingSec > 0 {
			e.lastPing = pingSec
		}
	}, func(b storage.KVBatch) error {
		if err := b.Set(makeNodeKey(id, nodeDBDiscoverRoot), encodeEnodeRLP(rec)); err != nil {
			return err
		}
		if pingSec > 0 {
			if err := setInt64(b, makeNodeKey(id, nodeDBLastPingSuffix), pingSec); err != nil {
				return err
			}
		}
		if err := setInt64(b, makeNodeKey(id, nodeDBLastPongSuffix), pongSec); err != nil {
			return err
		}
		if err := setInt64(b, makeNodeKey(id, nodeDBFindFailSuffix), 0); err != nil {
			return err
		}
		if err := b.Set(makeNodeKey(id, nodeDBBondIPSuffix), ip); err != nil {
			return err
		}
		if err := setInt64(b, makeNodeKey(id, nodeDBBondPortSuffix), int64(n.UDP)); err != nil {
			return err
		}
		if tcpConfirmed {
			return setInt64(b, makeNodeKey(id, nodeDBPeerTCPSuffix), int64(tcp))
		}
		return nil
	}); err != nil {
		return nil, 0, false, err
	}
	return rec, db.bumpGenLocked(id), true, nil
}

// ConfirmPeerTCP records tcp as id's peer-confirmed TCP port, seen in a signed
// PING from the bonded endpoint (ip, port). It does nothing unless that bond,
// at generation gen, is still current and its record already carries tcp. It
// therefore never admits a NodeID: one evicted or expired since the bond was
// read has no current bond, and is not recreated as an orphan ":peertcp".
func (db *NodeDB) ConfirmPeerTCP(id p2p.NodeID, ip net.IP, port uint16, gen uint64, tcp uint16) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return storage.ErrClosed
	}
	if tcp == 0 || db.entries[id] == nil || !db.bondIsLocked(id, ip, port, gen) {
		return nil
	}
	if rec, ok := db.nodeLocked(id); !ok || rec.TCP != tcp {
		return nil
	}
	key := makeNodeKey(id, nodeDBPeerTCPSuffix)
	if db.fetchPortLocked(key) == tcp {
		return nil
	}
	// Not activity of its own: the PING that carried tcp already refreshed
	// id's :lastping.
	return db.writeLocked(id, false, func(*nodeDBEntry) {}, func(b storage.KVBatch) error {
		return setInt64(b, key, int64(tcp))
	})
}

// UpdateNodeIfUnbonded stores n unless n.ID holds a live port-verified bond
// (see BondedNode); the check and the write happen under one lock. It reports
// whether n was stored. A bonded record changes only through CommitBond. Like
// UpdateNode it admits a new NodeID under the per-IP and global limits.
func (db *NodeDB) UpdateNodeIfUnbonded(n *p2p.Enode, maxAge time.Duration) (bool, error) {
	if n == nil {
		return false, errors.New("legacy nodedb: nil node")
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return false, storage.ErrClosed
	}
	if _, bonded := db.bondedLocked(n.ID, maxAge); bonded {
		return false, nil
	}
	if err := db.setDiscoverLocked(n); err != nil {
		return false, err
	}
	return true, nil
}

// BondedIP returns the canonical IP recorded when id last completed a Pong bond (nil if absent).
func (db *NodeDB) BondedIP(id p2p.NodeID) net.IP {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil
	}
	val, closer, err := db.engine.Get(makeNodeKey(id, nodeDBBondIPSuffix))
	if err != nil {
		return nil
	}
	cip := canonicalNodeIP(val)
	_ = closer.Close()
	return cip
}

// HasBond reports whether id completed a ping->pong bond within maxAge.
func (db *NodeDB) HasBond(id p2p.NodeID, maxAge time.Duration) bool {
	lp := db.LastPong(id)
	if lp.IsZero() {
		return false
	}
	age := db.clock.Now().Sub(lp)
	return age >= 0 && age < maxAge
}

// HasBondWithIP reports whether id completed a ping->pong bond from ip within maxAge.
// It does not check the UDP port: it also holds for a bond verified at another
// port of ip and for an IP-only bond written before ":bondport" existed.
// Discovery uses BondedNode and HasBondWithEndpoint to trust an endpoint, and
// HasBondWithIP only to decide whether a changed port is worth revalidating.
func (db *NodeDB) HasBondWithIP(id p2p.NodeID, ip net.IP, maxAge time.Duration) bool {
	wantIP := canonicalNodeIP(ip)
	if wantIP == nil {
		return false
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return false
	}
	sec := db.fetchInt64Locked(makeNodeKey(id, nodeDBLastPongSuffix))
	if sec <= 0 {
		return false
	}
	age := db.clock.Now().Sub(time.Unix(sec, 0).UTC())
	if age < 0 || age >= maxAge {
		return false
	}
	val, closer, err := db.engine.Get(makeNodeKey(id, nodeDBBondIPSuffix))
	if err != nil {
		return false
	}
	gotIP := canonicalNodeIP(val)
	_ = closer.Close()
	return gotIP != nil && wantIP.Equal(gotIP)
}

// FindFails returns the recorded consecutive findnode failure count for id.
func (db *NodeDB) FindFails(id p2p.NodeID) int {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return 0
	}
	return int(db.fetchInt64Locked(makeNodeKey(id, nodeDBFindFailSuffix)))
}

// RecordFindFail increments id's findnode failure counter and evicts id from
// NodeDB when failures reach >= NodeDBMaxFails (5) (spec/08 §1.2). A failure
// for a NodeID that is not persisted (never bonded, or evicted or expired
// while the findnode was in flight) is not stored: recreating it as an orphan
// :findfail record could evict another identity from the unknown-IP bucket.
func (db *NodeDB) RecordFindFail(id p2p.NodeID) (evicted bool, err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return false, storage.ErrClosed
	}
	evicted, _, err = db.recordFindFailLocked(id)
	return evicted, err
}

// RecordFindFailIfCurrent is RecordFindFail for a FINDNODE sent to the bonded
// endpoint (ip, port) at bond generation gen. Under one lock it charges the
// failure only if that is still id's stored, bonded endpoint and generation, so
// a timeout from before a port migration, re-bond or eviction can never count
// against, or evict, the newer endpoint. charged reports whether a failure was
// recorded.
func (db *NodeDB) RecordFindFailIfCurrent(id p2p.NodeID, ip net.IP, port uint16, gen uint64) (evicted, charged bool, err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return false, false, storage.ErrClosed
	}
	if !db.bondIsLocked(id, ip, port, gen) {
		return false, false, nil
	}
	return db.recordFindFailLocked(id)
}

// recordFindFailLocked charges one findnode failure to id if it is persisted,
// deleting id at NodeDBMaxFails. charged reports whether it was.
func (db *NodeDB) recordFindFailLocked(id p2p.NodeID) (evicted, charged bool, err error) {
	if db.entries[id] == nil {
		return false, false, nil
	}
	fails := int(db.fetchInt64Locked(makeNodeKey(id, nodeDBFindFailSuffix))) + 1
	if fails >= NodeDBMaxFails {
		if err := db.deleteNodeLocked(id); err != nil {
			return false, false, err
		}
		return true, true, nil
	}
	// A failure is not activity: it must not refresh id's eviction order.
	if err := db.writeLocked(id, false, func(*nodeDBEntry) {}, func(b storage.KVBatch) error {
		return setInt64(b, makeNodeKey(id, nodeDBFindFailSuffix), int64(fails))
	}); err != nil {
		return false, false, err
	}
	return false, true, nil
}

// ExpireNodes removes any node whose last pong (or unbonded orphan last ping) is
// older than maxAge (24h), covering every NodeID with "n:<id>:*" keys including
// orphan entries without ":discover", while preserving unbonded seeds (spec/08 §1.2).
// It decides from the bounded in-memory index, deletes in atomic batches of at
// most nodeDBDeleteBatchSize whole identities, and compacts the "n:" range once
// enough NodeIDs have been deleted since the last compaction.
//
// It returns the number of NodeIDs deleted even with a non-nil error: a failed
// deletion batch keeps the batches committed before it, and a failed
// compaction keeps every deletion and is retried by the next call.
func (db *NodeDB) ExpireNodes(maxAge time.Duration, seedIDs map[p2p.NodeID]struct{}) (int, error) {
	n, err := db.expireNodes(maxAge, seedIDs)
	if err != nil {
		return n, err
	}
	return n, db.compactIfNeeded()
}

func (db *NodeDB) expireNodes(maxAge time.Duration, seedIDs map[p2p.NodeID]struct{}) (int, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return 0, storage.ErrClosed
	}
	now := db.clock.Now()
	expired := func(sec int64) bool { return now.Sub(time.Unix(sec, 0).UTC()) > maxAge }

	var toDelete []*nodeDBEntry
	for id, e := range db.entries {
		if e.lastPong <= 0 {
			if _, isSeed := seedIDs[id]; isSeed {
				continue // Preserve unbonded seeds
			}
			if e.lastPing > 0 {
				if expired(e.lastPing) {
					toDelete = append(toDelete, e)
				}
				continue
			}
			// No :lastpong and no :lastping: if :discover is also absent, clean up orphan metadata.
			if !e.hasDiscover {
				toDelete = append(toDelete, e)
			}
			continue
		}
		if expired(e.lastPong) {
			toDelete = append(toDelete, e)
		}
	}
	if len(toDelete) == 0 {
		return 0, nil
	}
	ids := make([]p2p.NodeID, len(toDelete))
	for i, e := range toDelete {
		ids[i] = e.id
	}
	n, err := db.deleteIDsLocked(ids)
	db.deletesSinceCompact += n
	return n, err
}

// compactIfNeeded compacts the "n:" range once nodeDBCompactAfterDeletes NodeIDs
// have been deleted since the last compaction, so eviction churn does not leave
// the backing store growing with tombstones. The compaction itself runs without
// holding db.mu so discovery lookups are not blocked by it. At most one
// compaction runs at a time (a call while one is in flight returns at once),
// Close waits for it to finish, and a failed compaction keeps its deletions
// counted so the next call retries it.
func (db *NodeDB) compactIfNeeded() error {
	db.mu.Lock()
	if db.closed || db.compacting || db.deletesSinceCompact < nodeDBCompactAfterDeletes {
		db.mu.Unlock()
		return nil
	}
	claimed := db.deletesSinceCompact
	db.deletesSinceCompact = 0
	db.compacting = true
	db.compactWG.Add(1)
	db.mu.Unlock()

	err := db.engine.Compact(nodeDBItemPrefix, storage.PrefixUpperBound(nodeDBItemPrefix))

	db.mu.Lock()
	db.compacting = false
	if err != nil {
		db.deletesSinceCompact += claimed
	}
	db.mu.Unlock()
	db.compactWG.Done()
	if err != nil {
		return fmt.Errorf("legacy nodedb: compacting: %w", err)
	}
	return nil
}

// QuerySeeds returns up to n recently bonded nodes from NodeDB.
func (db *NodeDB) QuerySeeds(n int, maxAge time.Duration) []*p2p.Enode {
	if n <= 0 {
		return nil
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil
	}
	now := db.clock.Now()
	upper := storage.PrefixUpperBound(nodeDBItemPrefix)
	iter, err := db.engine.NewIter(nodeDBItemPrefix, upper)
	if err != nil {
		return nil
	}
	defer func() { _ = iter.Close() }()

	var out []*p2p.Enode
	for iter.First(); iter.Valid() && len(out) < n; iter.Next() {
		k := iter.Key()
		if len(k) != len(nodeDBItemPrefix)+64+len(nodeDBDiscoverRoot) || !bytes.HasSuffix(k, nodeDBDiscoverRoot) {
			continue
		}
		var id p2p.NodeID
		copy(id[:], k[len(nodeDBItemPrefix):len(nodeDBItemPrefix)+64])
		lastPongSec := db.fetchInt64Locked(makeNodeKey(id, nodeDBLastPongSuffix))
		if lastPongSec <= 0 {
			continue
		}
		if now.Sub(time.Unix(lastPongSec, 0).UTC()) > maxAge {
			continue
		}
		raw := make([]byte, len(iter.Value()))
		copy(raw, iter.Value())
		node, err := decodeEnodeRLP(raw)
		if err != nil {
			continue
		}
		out = append(out, node)
	}
	return out
}

// Close marks the NodeDB closed and waits for an in-flight compaction to
// finish, so the caller may close its KVEngine as soon as Close returns. It
// never closes the caller-owned KVEngine.
func (db *NodeDB) Close() error {
	db.mu.Lock()
	db.closed = true
	db.mu.Unlock()
	// compactWG.Add only runs under db.mu while the nodeDB is open, so no new
	// compaction can start once closed is set.
	db.compactWG.Wait()
	return nil
}
