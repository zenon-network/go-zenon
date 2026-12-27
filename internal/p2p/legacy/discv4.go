package legacy

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/bits"
	"math/rand/v2"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// Discovery v4 protocol constants (spec/08 §1.2, OWNERSHIP.tsv line 12).
const (
	DiscV4Version             uint64 = 4
	DiscV4MinPacketSize       int    = 98
	DiscV4MaxPacketSize       int    = 1280
	DiscV4Expiration                 = 20 * time.Second
	DiscV4RespTimeout                = 500 * time.Millisecond
	DiscV4MaxNeighbors               = 12
	DiscV4BucketSize                 = 16
	DiscV4Alpha                      = 3
	DiscV4MaxInboundBonds            = 64
	DiscV4MaxBondingPingPongs        = 16
	DiscV4BondExpiration             = 24 * time.Hour
	DiscV4FindNodeCooldown           = 125 * time.Millisecond // 8/s steady refill rate (P6-12)
	DiscV4FindNodeBurst              = 8                      // 8 bonded FINDNODE burst capacity (P6-12)
	DiscV4MaxPreBondPings            = 1024
	DiscV4MaxFindNodeTrack           = 1024
	// DiscV4MaxReplacements bounds the per-bucket list of newcomers that arrived
	// while their bucket was full of entries this node verified (LUP-168).
	DiscV4MaxReplacements = 10
	// DiscV4MaxTailProbes bounds the number of full-bucket tail liveness probes
	// in flight across the whole table; each bucket has at most one (LUP-168).
	DiscV4MaxTailProbes = 16

	PacketPing      byte = 0x01
	PacketPong      byte = 0x02
	PacketFindNode  byte = 0x03
	PacketNeighbors byte = 0x04
)

var (
	ErrDiscPacketTooSmall = errors.New("discv4: packet smaller than 98 bytes")
	ErrDiscPacketTooLarge = errors.New("discv4: packet larger than 1280 bytes")
	ErrDiscBadMAC         = errors.New("discv4: invalid packet MAC")
	ErrDiscBadSig         = errors.New("discv4: invalid packet signature")
	ErrDiscExpired        = errors.New("discv4: packet expired")
	ErrDiscTimeout        = errors.New("discv4: response timed out")
	// ErrPongTimeout reports that a ping was written to the socket and no
	// matching pong arrived within DiscV4RespTimeout. It is the only Ping
	// outcome that is evidence the target is dead; failures to build or send
	// the ping, shutdown and cancellation are reported as other errors. It
	// matches ErrDiscTimeout under errors.Is.
	ErrPongTimeout       = fmt.Errorf("%w: no pong", ErrDiscTimeout)
	ErrDiscUnknownPacket = errors.New("discv4: unknown packet type")
)

type rpcEndpoint struct {
	IP  net.IP
	UDP uint16
	TCP uint16
}

type pingPacket struct {
	Version    uint64
	From       rpcEndpoint
	To         rpcEndpoint
	Expiration uint64
}

type pongPacket struct {
	To         rpcEndpoint
	ReplyTok   [32]byte
	Expiration uint64
}

type findNodePacket struct {
	Target     p2p.NodeID
	Expiration uint64
}

type neighborsPacket struct {
	Nodes      []*p2p.Enode
	Expiration uint64
}

func encodeEndpointRLP(ep rpcEndpoint) []byte {
	ipBytes := []byte(ep.IP)
	if ip4 := ep.IP.To4(); ip4 != nil {
		ipBytes = ip4
	}
	var body []byte
	body = rlp.AppendBytes(body, ipBytes)
	body = rlp.AppendUint64(body, uint64(ep.UDP))
	body = rlp.AppendUint64(body, uint64(ep.TCP))
	return rlp.AppendList(nil, body)
}

func decodeEndpointRLP(raw []byte) (rpcEndpoint, []byte, error) {
	list, rest, err := rlp.SplitList(raw)
	if err != nil {
		return rpcEndpoint{}, nil, err
	}
	ipBytes, list, err := rlp.SplitString(list)
	if err != nil {
		return rpcEndpoint{}, nil, err
	}
	udp, list, err := rlp.DecodeUint64(list)
	if err != nil || udp > 0xffff {
		return rpcEndpoint{}, nil, errors.New("discv4: invalid endpoint UDP port")
	}
	tcp, list, err := rlp.DecodeUint64(list)
	if err != nil || tcp > 0xffff {
		return rpcEndpoint{}, nil, errors.New("discv4: invalid endpoint TCP port")
	}
	if len(list) != 0 {
		return rpcEndpoint{}, nil, rlp.ErrTrailingBytes
	}
	ip := make(net.IP, len(ipBytes))
	copy(ip, ipBytes)
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	return rpcEndpoint{IP: ip, UDP: uint16(udp), TCP: uint16(tcp)}, rest, nil
}

func encodePingRLP(p pingPacket) []byte {
	var body []byte
	body = rlp.AppendUint64(body, p.Version)
	body = append(body, encodeEndpointRLP(p.From)...)
	body = append(body, encodeEndpointRLP(p.To)...)
	body = rlp.AppendUint64(body, p.Expiration)
	return rlp.AppendList(nil, body)
}

func decodePingRLP(raw []byte) (pingPacket, error) {
	var p pingPacket
	list, rest, err := rlp.SplitList(raw)
	if err != nil || len(rest) != 0 {
		return p, errors.New("discv4: invalid ping list")
	}
	p.Version, list, err = rlp.DecodeUint64(list)
	if err != nil {
		return p, err
	}
	p.From, list, err = decodeEndpointRLP(list)
	if err != nil {
		return p, err
	}
	p.To, list, err = decodeEndpointRLP(list)
	if err != nil {
		return p, err
	}
	p.Expiration, list, err = rlp.DecodeUint64(list)
	if err != nil {
		return p, err
	}
	for len(list) > 0 {
		if _, _, list, err = rlp.Split(list); err != nil {
			return p, err
		}
	}
	return p, nil
}

func encodePongRLP(p pongPacket) []byte {
	var body []byte
	body = append(body, encodeEndpointRLP(p.To)...)
	body = rlp.AppendBytes(body, p.ReplyTok[:])
	body = rlp.AppendUint64(body, p.Expiration)
	return rlp.AppendList(nil, body)
}

func decodePongRLP(raw []byte) (pongPacket, error) {
	var p pongPacket
	list, rest, err := rlp.SplitList(raw)
	if err != nil || len(rest) != 0 {
		return p, errors.New("discv4: invalid pong list")
	}
	p.To, list, err = decodeEndpointRLP(list)
	if err != nil {
		return p, err
	}
	tok, list, err := rlp.SplitString(list)
	if err != nil || len(tok) != 32 {
		return p, errors.New("discv4: invalid pong reply token")
	}
	copy(p.ReplyTok[:], tok)
	p.Expiration, list, err = rlp.DecodeUint64(list)
	if err != nil {
		return p, err
	}
	for len(list) > 0 {
		if _, _, list, err = rlp.Split(list); err != nil {
			return p, err
		}
	}
	return p, nil
}

func encodeFindNodeRLP(p findNodePacket) []byte {
	var body []byte
	body = rlp.AppendBytes(body, p.Target[:])
	body = rlp.AppendUint64(body, p.Expiration)
	return rlp.AppendList(nil, body)
}

func decodeFindNodeRLP(raw []byte) (findNodePacket, error) {
	var p findNodePacket
	list, rest, err := rlp.SplitList(raw)
	if err != nil || len(rest) != 0 {
		return p, errors.New("discv4: invalid findnode list")
	}
	targetBytes, list, err := rlp.SplitString(list)
	if err != nil || len(targetBytes) != 64 {
		return p, errors.New("discv4: invalid findnode target")
	}
	copy(p.Target[:], targetBytes)
	p.Expiration, list, err = rlp.DecodeUint64(list)
	if err != nil {
		return p, err
	}
	for len(list) > 0 {
		if _, _, list, err = rlp.Split(list); err != nil {
			return p, err
		}
	}
	return p, nil
}

func encodeNeighborsRLP(p neighborsPacket) []byte {
	var nodesBuf []byte
	for _, n := range p.Nodes {
		nodesBuf = append(nodesBuf, encodeEnodeRLP(n)...)
	}
	var body []byte
	body = rlp.AppendList(body, nodesBuf)
	body = rlp.AppendUint64(body, p.Expiration)
	return rlp.AppendList(nil, body)
}

func decodeNeighborsRLP(raw []byte) (neighborsPacket, error) {
	var p neighborsPacket
	list, rest, err := rlp.SplitList(raw)
	if err != nil || len(rest) != 0 {
		return p, errors.New("discv4: invalid neighbors list")
	}
	nodesList, list, err := rlp.SplitList(list)
	if err != nil {
		return p, err
	}
	for len(nodesList) > 0 {
		k, content, next, err := rlp.Split(nodesList)
		if err != nil || k != rlp.KindList {
			return p, errors.New("discv4: invalid neighbor entry")
		}
		// Reconstruct single list slice cleanly without copying
		entryLen := len(nodesList) - len(next)
		node, err := decodeEnodeRLP(nodesList[:entryLen])
		if err == nil && len(content) > 0 {
			p.Nodes = append(p.Nodes, node)
		}
		nodesList = next
	}
	p.Expiration, list, err = rlp.DecodeUint64(list)
	if err != nil {
		return p, err
	}
	for len(list) > 0 {
		if _, _, list, err = rlp.Split(list); err != nil {
			return p, err
		}
	}
	return p, nil
}

// EncodeDiscV4Packet signs and authenticates a Discovery v4 UDP packet using
// Legacy Keccak-256 MAC and 65-byte recoverable secp256k1 signature (spec/08 §1.2).
func EncodeDiscV4Packet(priv *p2p.PrivateKey, ptype byte, rlpPayload []byte) (packet []byte, mac [32]byte, err error) {
	headLen := 32 + 65 + 1
	total := headLen + len(rlpPayload)
	if total < DiscV4MinPacketSize {
		return nil, mac, ErrDiscPacketTooSmall
	}
	if total > DiscV4MaxPacketSize {
		return nil, mac, ErrDiscPacketTooLarge
	}
	rawKey := priv.Bytes()
	defer clear(rawKey[:])

	sigInput := crypto.Keccak256([]byte{ptype}, rlpPayload)
	sig, err := crypto.SignRecoverable(sigInput[:], rawKey[:])
	if err != nil {
		return nil, mac, err
	}
	mac = crypto.Keccak256(sig[:], []byte{ptype}, rlpPayload)

	packet = make([]byte, total)
	copy(packet[0:32], mac[:])
	copy(packet[32:97], sig[:])
	packet[97] = ptype
	copy(packet[98:], rlpPayload)
	return packet, mac, nil
}

// DecodeDiscV4Packet verifies packet length [98..1280], Legacy Keccak-256 MAC,
// and secp256k1 signature, returning sender NodeID, MAC, packet type, and RLP payload.
func DecodeDiscV4Packet(pkt []byte) (fromID p2p.NodeID, mac [32]byte, ptype byte, payload []byte, err error) {
	if len(pkt) < DiscV4MinPacketSize {
		return fromID, mac, 0, nil, ErrDiscPacketTooSmall
	}
	if len(pkt) > DiscV4MaxPacketSize {
		return fromID, mac, 0, nil, ErrDiscPacketTooLarge
	}
	wantMAC := crypto.Keccak256(pkt[32:])
	if subtle.ConstantTimeCompare(pkt[0:32], wantMAC[:]) != 1 {
		return fromID, mac, 0, nil, ErrDiscBadMAC
	}
	copy(mac[:], pkt[0:32])

	sigInput := crypto.Keccak256(pkt[97:])
	pub65, err := crypto.RecoverPubkey(sigInput[:], pkt[32:97])
	if err != nil {
		return fromID, mac, 0, nil, fmt.Errorf("%w: %v", ErrDiscBadSig, err)
	}
	copy(fromID[:], pub65[1:65])
	return fromID, mac, pkt[97], pkt[98:], nil
}

// LogDist returns the Kademlia logarithmic XOR distance (0..256) between two 32-byte Keccak256(NodeID) hashes.
func LogDist(a, b [32]byte) int {
	lz := 0
	for i := 0; i < 32; i++ {
		x := a[i] ^ b[i]
		if x == 0 {
			lz += 8
		} else {
			lz += bits.LeadingZeros8(x)
			break
		}
	}
	return 256 - lz
}

func distCmp(target, a, b [32]byte) int {
	for i := 0; i < 32; i++ {
		da := target[i] ^ a[i]
		db := target[i] ^ b[i]
		if da < db {
			return -1
		}
		if da > db {
			return 1
		}
	}
	return 0
}

type pendingReply struct {
	from   p2p.NodeID
	ptype  byte
	match  func(pkt any) bool
	doneCh chan struct{}
	err    error
}

type pongReply struct {
	pkt      pongPacket
	fromIP   net.IP
	fromPort int
}

// neighborsReply carries a decoded PacketNeighbors together with the canonical UDP source
// endpoint it arrived from. Pending replies are keyed by NodeID only, so the FindNode
// matcher needs the source to reject datagrams that did not come from the queried,
// Pong-verified endpoint: its IP (LUP-172) and its UDP port (LUP-175).
type neighborsReply struct {
	pkt      neighborsPacket
	fromIP   net.IP
	fromPort int
}

// packetWriter sends one discovery datagram. *net.UDPConn implements it; tests substitute
// a capturing writer so FindNode can be driven against non-loopback endpoints without
// emitting real traffic.
type packetWriter interface {
	WriteToUDP(b []byte, addr *net.UDPAddr) (int, error)
}

// tcpClaim is the TCP port a peer signed (From.TCP) in a PING it sent from the
// UDP endpoint (ip, udp) at time at.
type tcpClaim struct {
	ip  net.IP
	udp uint16
	tcp uint16
	at  time.Time
}

// DiscoveryV4 implements Legacy DevP2P UDP peer discovery (spec/08 §1.2).
type DiscoveryV4 struct {
	key              *p2p.PrivateKey
	selfID           p2p.NodeID
	selfHash         [32]byte
	selfTCP          uint16
	conn             *net.UDPConn
	out              packetWriter
	db               *NodeDB
	clock            common.Clock
	logger           common.Logger
	seedIDs          map[p2p.NodeID]struct{}
	seeds            []*p2p.Enode
	inboundSem       chan struct{}
	bondSem          chan struct{}
	tailProbeSem     chan struct{}
	findNodeCooldown time.Duration
	findNodeBurst    int
	// localPrefixes returns this host's attached IPv4 interface prefixes for the relay
	// directed-broadcast check (cached; see ifacePrefixCache). Tests may replace it before
	// Start.
	localPrefixes func() []netip.Prefix

	// Test hooks, nil in production. Tests set them before Start.
	//
	// tailProbe checks the liveness of a full bucket's least-recently-seen
	// entry n; nil means d.pingLiveness. since is n's bond generation when the
	// probe was reserved. Only an error matching ErrPongTimeout makes the
	// entry count as dead.
	tailProbe func(ctx context.Context, n *p2p.Enode, since uint64) error
	// tailProbeDone runs once a tail probe worker has finished all its work,
	// including releasing its global permit.
	tailProbeDone func(dist int)
	// replacementBondChecked runs after a replacement's bond was checked
	// without d.mu and before the result is applied.
	replacementBondChecked func(dist int, cand *p2p.Enode)

	mu sync.Mutex
	// buckets[dist] lists the table entries at log-distance dist, most
	// recently seen first. Entries (like replacements) are private copies and
	// are never modified in place; a refresh stores a new copy.
	buckets [257][]*p2p.Enode
	// rumours is the set of bucket entries (by pointer) that this node never
	// verified: records relayed in a NEIGHBORS reply and appended by
	// addCandidateNode. They are the only entries a full bucket gives up
	// without a failed liveness probe. Every other entry was verified when it
	// entered the table (it answered a Ping, or AddNode's caller vouched for
	// it), and stays verified however old its bond grows and whatever happens
	// to its nodeDB record (LUP-168). An entry leaves the set when it leaves
	// its bucket or is replaced by a verified copy, so the set never outgrows
	// the table.
	rumours map[*p2p.Enode]struct{}
	// replacements[dist] holds up to DiscV4MaxReplacements newcomers for a
	// bucket full of verified entries, in arrival order (oldest first). They
	// enter the bucket only through a slot freed by a failed tail probe, and
	// only while they hold a live bond. While replacements are queued the
	// bucket is full, and no ID is in both lists.
	replacements [257][]*p2p.Enode
	// replacing[dist] is set while a tail probe for that bucket is in flight.
	replacing [257]bool
	// probeTrigger[dist] is the ID of the newcomer whose arrival started the
	// in-flight probe of bucket dist. It cannot be displaced from the
	// replacement list while that probe runs.
	probeTrigger [257]p2p.NodeID
	pending      []*pendingReply
	preBondPings map[p2p.NodeID]time.Time
	tcpClaims    map[p2p.NodeID]tcpClaim
	lastFindNode map[p2p.NodeID]findNodeBucket
	started      bool
	stopped      bool

	tg *common.TaskGroup

	// probeHook, if set, is called when an asynchronous revalidation probe starts
	// (finished=false) and when it ends (finished=true, with the Ping error). It
	// is a test hook: it must be set before Start and stays nil in production.
	probeHook func(target *p2p.Enode, finished bool, err error)

	// testHookAfterBond, when set by tests, runs in ping after CommitBond
	// persisted a bond and before the peer is inserted into the table.
	testHookAfterBond func(n *p2p.Enode)
}

type findNodeBucket struct {
	tokens int
	rem    time.Duration
	last   time.Time
}

// DiscoveryV4Config configures a DiscoveryV4 UDP table.
type DiscoveryV4Config struct {
	Key              *p2p.PrivateKey
	ListenAddr       string
	TCPPort          uint16
	NodeDB           *NodeDB
	Seeds            []*p2p.Enode
	FindNodeCooldown time.Duration
	FindNodeBurst    int
	Clock            common.Clock
	Logger           common.Logger
}

// NewDiscoveryV4 constructs a DiscoveryV4 instance ready to Start.
func NewDiscoveryV4(cfg DiscoveryV4Config) (*DiscoveryV4, error) {
	if cfg.Key == nil {
		return nil, p2p.ErrInvalidPrivateKey
	}
	clock := cfg.Clock
	if clock == nil {
		clock = common.NewRealClock()
	}
	seeds := make([]*p2p.Enode, 0, len(cfg.Seeds))
	for _, s := range cfg.Seeds {
		if s == nil || s.ID == cfg.Key.NodeID() {
			continue
		}
		seeds = append(seeds, s)
	}
	db := cfg.NodeDB
	if db == nil {
		var err error
		db, err = OpenNodeDBWithOptions(nil, clock, NodeDBOptions{ProtectedIDs: seedNodeIDs(seeds, cfg.Key.NodeID())})
		if err != nil {
			return nil, err
		}
	}
	listenAddr := cfg.ListenAddr
	if listenAddr == "" {
		listenAddr = net.JoinHostPort(p2p.DefaultListenHost, strconv.Itoa(p2p.DefaultListenPort))
	}
	udpAddr, err := net.ResolveUDPAddr("udp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("discv4: resolving listen addr %q: %w", listenAddr, err)
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, fmt.Errorf("discv4: listening UDP %q: %w", listenAddr, err)
	}

	seedIDs := make(map[p2p.NodeID]struct{}, len(seeds))
	for _, s := range seeds {
		seedIDs[s.ID] = struct{}{}
		// Configured seeds are never evicted by the nodeDB capacity bounds. A
		// caller-supplied NodeDB must also have been opened with them in
		// NodeDBOptions.ProtectedIDs, or its trim at open may already have
		// evicted them; protecting them here covers later writes.
		db.ProtectNode(s.ID)
		// A configured seed is not proof of its endpoint: it must not replace a
		// port-verified bond from an earlier run, and a seed whose port differs
		// from a stored bond is never treated as bonded (LUP-175). Bonding with
		// the seed's endpoint needs a fresh Ping->Pong.
		_, _ = db.UpdateNodeIfUnbonded(s, DiscV4BondExpiration)
	}

	fnCooldown := cfg.FindNodeCooldown
	fnBurst := cfg.FindNodeBurst
	if fnCooldown <= 0 {
		fnCooldown = DiscV4FindNodeCooldown
		if fnBurst <= 0 {
			fnBurst = DiscV4FindNodeBurst
		}
	} else if fnBurst <= 0 {
		// Explicit FindNodeCooldown without FindNodeBurst preserves strict 1-per-cooldown pacing.
		fnBurst = 1
	}

	d := &DiscoveryV4{
		key:              cfg.Key,
		selfID:           cfg.Key.NodeID(),
		selfHash:         cfg.Key.NodeID().KeccakHash(),
		selfTCP:          cfg.TCPPort,
		conn:             conn,
		out:              conn,
		db:               db,
		clock:            clock,
		logger:           cfg.Logger,
		seedIDs:          seedIDs,
		seeds:            seeds,
		inboundSem:       make(chan struct{}, DiscV4MaxInboundBonds),
		bondSem:          make(chan struct{}, DiscV4MaxBondingPingPongs),
		tailProbeSem:     make(chan struct{}, DiscV4MaxTailProbes),
		findNodeCooldown: fnCooldown,
		findNodeBurst:    fnBurst,
		localPrefixes:    newIfacePrefixCache(clock.Now).get,
		rumours:          make(map[*p2p.Enode]struct{}),
		preBondPings:     make(map[p2p.NodeID]time.Time),
		tcpClaims:        make(map[p2p.NodeID]tcpClaim),
		lastFindNode:     make(map[p2p.NodeID]findNodeBucket),
	}
	if d.selfTCP == 0 {
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			d.selfTCP = uint16(addr.Port)
		}
	}
	return d, nil
}

// LocalAddr returns the bound UDP address.
func (d *DiscoveryV4) LocalAddr() *net.UDPAddr {
	return d.conn.LocalAddr().(*net.UDPAddr)
}

// SelfEnode returns this node's Enode endpoint.
func (d *DiscoveryV4) SelfEnode() *p2p.Enode {
	addr := d.LocalAddr()
	ip := addr.IP
	if ip == nil || ip.IsUnspecified() {
		ip = net.IPv4(127, 0, 0, 1)
	}
	return &p2p.Enode{
		ID:  d.selfID,
		IP:  ip,
		UDP: uint16(addr.Port),
		TCP: d.selfTCP,
	}
}

// Start launches the UDP read loop and periodic table maintenance under a TaskGroup.
func (d *DiscoveryV4) Start(ctx context.Context) error {
	d.mu.Lock()
	if d.started {
		d.mu.Unlock()
		return p2p.ErrServerRunning
	}
	if d.stopped {
		d.mu.Unlock()
		return p2p.ErrServerStopped
	}
	d.started = true
	d.tg = common.NewTaskGroup(ctx)
	d.mu.Unlock()

	d.tg.Go(d.readLoop)
	d.tg.Go(d.expireLoop)
	return nil
}

// Stop closes the UDP socket, cancels pending replies, and waits for all goroutines to exit.
func (d *DiscoveryV4) Stop() error {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return nil
	}
	d.stopped = true
	tg := d.tg
	pending := d.pending
	d.pending = nil
	d.mu.Unlock()

	for _, p := range pending {
		p.err = p2p.ErrServerStopped
		close(p.doneCh)
	}
	_ = d.conn.Close()
	if tg != nil {
		tg.Stop()
	}
	return nil
}

// seedNodeIDs returns the NodeIDs of seeds other than self, for protecting
// them in the nodeDB before it is loaded.
func seedNodeIDs(seeds []*p2p.Enode, self p2p.NodeID) []p2p.NodeID {
	ids := make([]p2p.NodeID, 0, len(seeds))
	for _, s := range seeds {
		if s != nil && s.ID != self {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

// AddNode inserts or refreshes a node in the Kademlia routing table (16/bucket)
// and persists its endpoint in the nodeDB, admitting it under the nodeDB bounds
// if it is new.
//
// A live bond vouches only for its stored, Pong-verified endpoint, so n never
// replaces it: for an ID with a live bond AddNode refreshes the stored record
// instead (LUP-175).
//
// AddNode's caller vouches for n, so n enters the table as a verified entry (see
// upsertTable): in a full bucket it takes the slot of a never-verified rumour,
// or else waits in the replacement list for a tail that fails its liveness
// probe (LUP-168). AddNode never blocks on the network.
func (d *DiscoveryV4) AddNode(n *p2p.Enode) {
	if n == nil || n.ID == d.selfID || n.ID.IsZero() {
		return
	}
	if stored, gen, ok := d.db.BondedNode(n.ID, DiscV4BondExpiration); ok {
		d.refreshBonded(stored, gen)
		return
	}
	if d.upsertTable(n, func() bool { return d.unbonded(n.ID) }) {
		_, _ = d.db.UpdateNodeIfUnbonded(n, DiscV4BondExpiration)
	}
}

// unbonded reports whether id holds no live port-verified bond.
func (d *DiscoveryV4) unbonded(id p2p.NodeID) bool {
	_, _, bonded := d.db.BondedNode(id, DiscV4BondExpiration)
	return !bonded
}

// refreshBonded records fresh evidence that stored, the NodeDB record of a live
// bond read at bond generation gen, is alive: it moves stored to the front of
// its bucket, or queues it for a full one (see upsertTable). It changes nothing
// (and writes nothing to NodeDB, which already holds stored) once the bond has
// moved on, e.g. when a concurrent Pong migrated the peer to another port, so a
// stale cached refresh can never put an old endpoint back (LUP-175). It reports
// whether the bond was still current.
func (d *DiscoveryV4) refreshBonded(stored *p2p.Enode, gen uint64) bool {
	return d.upsertTable(stored, func() bool {
		return d.db.BondCurrent(stored.ID, stored.IP, stored.UDP, gen)
	})
}

// isBondedEntry reports whether n is the endpoint of a live bond.
func (d *DiscoveryV4) isBondedEntry(n *p2p.Enode) bool {
	return d.db.HasBondWithEndpoint(n.ID, n.IP, n.UDP, DiscV4BondExpiration)
}

// upsertTable records n, an endpoint this node verified (or that AddNode's
// caller vouches for), in its bucket: it moves n to the front, replacing any
// entry with the same ID, or inserts it there while the bucket has room.
//
// In a full bucket n takes the slot of a never-verified rumour (see
// DiscoveryV4.rumours), searching from the tail. When every entry is verified,
// none is evicted here: n is queued in the bucket's bounded replacement list
// and the least-recently-seen entry (the tail) is pinged asynchronously. A tail
// that answers is kept and moved to the front; only a tail whose ping goes
// unanswered is evicted, and a bonded replacement takes its place in the same
// step (LUP-168, upstream go-zenon pingreplace).
//
// Whether an entry still holds a live bond plays no part in that choice. A bond
// ages out after DiscV4BondExpiration and the hourly ExpireNodes then deletes
// its nodeDB record, while the peer may be as alive as ever: a verified entry
// whose bond lapsed is probed like any other, and its bond is recorded again
// when it answers (see pingLiveness).
//
// valid is evaluated under d.mu right before the change, which is dropped if it
// returns false. upsertTable reports whether valid held, that is whether n was
// applied, queued, or turned away by a full replacement list. Because valid may
// read NodeDB, the lock order is d.mu then NodeDB.mu; NodeDB never calls back
// into DiscoveryV4.
//
// upsertTable never blocks on the network: it is called from the UDP read loop,
// which must stay free to read the probe's pong. The probe worker is registered
// with the TaskGroup before d.mu is released, so Stop never returns while a
// call still holds an unregistered probe reservation.
func (d *DiscoveryV4) upsertTable(n *p2p.Enode, valid func() bool) bool {
	dist := LogDist(d.selfHash, n.ID.KeccakHash())
	if dist <= 0 || dist >= len(d.buckets) {
		return false
	}
	// Table entries are private copies, so a pending tail probe can tell by
	// pointer identity whether the tail was refreshed while it was in flight.
	n = copyEnode(n)

	d.mu.Lock()
	defer d.mu.Unlock()
	if !valid() {
		return false
	}
	if d.bumpLocked(dist, n) {
		return true
	}
	b := d.buckets[dist]
	for i := len(b) - 1; i >= 0; i-- {
		if _, rumour := d.rumours[b[i]]; rumour {
			delete(d.rumours, b[i])
			copy(b[1:i+1], b[0:i])
			b[0] = n
			d.removeReplacementLocked(dist, n.ID)
			return true
		}
	}
	// Every entry was verified: never evict one without a failed liveness probe.
	if d.addReplacementLocked(dist, n) {
		d.startTailProbeLocked(dist, n.ID)
	}
	return true
}

// copyEnode returns a deep copy of n.
func copyEnode(n *p2p.Enode) *p2p.Enode {
	cpy := *n
	cpy.IP = append(net.IP(nil), n.IP...)
	return &cpy
}

// bumpLocked moves n's ID to the front of bucket dist with n as its verified
// entry, or inserts n at the front if the bucket has room. It reports whether
// it did either; n is then in the bucket and no longer a queued replacement.
// d.mu must be held.
func (d *DiscoveryV4) bumpLocked(dist int, n *p2p.Enode) bool {
	b := d.buckets[dist]
	for i, existing := range b {
		if existing.ID == n.ID {
			delete(d.rumours, existing)
			copy(b[1:i+1], b[0:i])
			b[0] = n
			d.removeReplacementLocked(dist, n.ID)
			return true
		}
	}
	if len(b) < DiscV4BucketSize {
		d.buckets[dist] = append([]*p2p.Enode{n}, b...)
		d.removeReplacementLocked(dist, n.ID)
		return true
	}
	return false
}

// addReplacementLocked queues n for bucket dist, which is full of verified
// entries, and reports whether n is queued. The list keeps arrival order,
// oldest first, and a node already queued keeps its place with n's endpoint.
// A full list keeps its older replacements, so a burst of newcomers cannot
// flush them: n displaces only the newest replacement, and not even that one
// while it is the trigger of the bucket's in-flight probe. The caller must
// hold d.mu.
func (d *DiscoveryV4) addReplacementLocked(dist int, n *p2p.Enode) bool {
	r := d.replacements[dist]
	for i, existing := range r {
		if existing.ID == n.ID {
			r[i] = n
			return true
		}
	}
	if len(r) < DiscV4MaxReplacements {
		d.replacements[dist] = append(r, n)
		return true
	}
	last := len(r) - 1
	if d.replacing[dist] && r[last].ID == d.probeTrigger[dist] {
		return false
	}
	r[last] = n
	return true
}

// replacementIndexLocked returns the index of id in bucket dist's replacement
// list, or -1. The caller must hold d.mu.
func (d *DiscoveryV4) replacementIndexLocked(dist int, id p2p.NodeID) int {
	for i, existing := range d.replacements[dist] {
		if existing.ID == id {
			return i
		}
	}
	return -1
}

// removeReplacementLocked drops id from its bucket's replacement list. The
// caller must hold d.mu.
func (d *DiscoveryV4) removeReplacementLocked(dist int, id p2p.NodeID) {
	if i := d.replacementIndexLocked(dist, id); i >= 0 {
		r := d.replacements[dist]
		copy(r[i:], r[i+1:])
		r[len(r)-1] = nil
		d.replacements[dist] = r[:len(r)-1]
	}
}

// startTailProbeLocked starts a liveness probe of bucket dist's tail on the
// TaskGroup, with trigger as the newcomer that caused it. It does nothing when
// discovery is not running, a probe for the bucket is already in flight, or
// every global probe permit is taken; queued newcomers then just wait. It
// never blocks.
//
// The reservation and the TaskGroup registration happen together under d.mu
// (TaskGroup.Go does not block and never takes d.mu). Stop sets d.stopped
// under d.mu before it stops the TaskGroup, so it either waits for the
// registered worker or finds no reservation at all. The caller must hold d.mu.
func (d *DiscoveryV4) startTailProbeLocked(dist int, trigger p2p.NodeID) {
	b := d.buckets[dist]
	if d.tg == nil || d.stopped || d.replacing[dist] || len(b) < DiscV4BucketSize {
		return
	}
	select {
	case d.tailProbeSem <- struct{}{}:
	default:
		return
	}
	oldest := b[len(b)-1]
	// Read under d.mu, together with the entry: any bond made from here on has
	// a later generation, so the probe can tell that its pong is the older
	// news (see pingLiveness).
	since := d.db.BondGeneration(oldest.ID)
	d.replacing[dist] = true
	d.probeTrigger[dist] = trigger
	if !d.tg.Go(func(ctx context.Context) { d.probeTail(ctx, dist, oldest, since) }) {
		d.replacing[dist] = false
		d.probeTrigger[dist] = p2p.NodeID{}
		<-d.tailProbeSem
	}
}

// probeTail pings oldest, the tail of bucket dist when the probe started (its
// bond generation was since then), and applies the outcome to the bucket as it
// is afterwards:
//   - A tail that answers stays and moves to the front (markTailAlive).
//   - A tail whose ping went out but got no pong in time (ErrPongTimeout) is
//     evicted, if it is still the same, unrefreshed entry, and a bonded
//     replacement takes its slot (replaceDeadTail).
//   - Any other failure (building or sending the ping, shutdown,
//     cancellation) says nothing about the tail's liveness and changes
//     nothing.
//
// It runs on the TaskGroup, never on the UDP read loop.
func (d *DiscoveryV4) probeTail(ctx context.Context, dist int, oldest *p2p.Enode, since uint64) {
	defer func() {
		d.mu.Lock()
		d.replacing[dist] = false
		d.probeTrigger[dist] = p2p.NodeID{}
		d.mu.Unlock()
		<-d.tailProbeSem
		if done := d.tailProbeDone; done != nil {
			done(dist)
		}
	}()

	probe := d.tailProbe
	if probe == nil {
		probe = d.pingLiveness
	}
	err := probe(ctx, oldest, since)
	switch {
	case err == nil:
		d.markTailAlive(dist, oldest)
	case errors.Is(err, ErrPongTimeout) && ctx.Err() == nil:
		d.replaceDeadTail(dist, oldest)
	}
}

// markTailAlive applies a successful liveness probe of oldest: the bucket's
// current entry for oldest.ID moves to the front, as it is now. The probe
// (see pingLiveness) recorded the bond again without touching the table, and
// an entry refreshed while the probe was in flight holds a newer endpoint than
// oldest, which is kept.
func (d *DiscoveryV4) markTailAlive(dist int, oldest *p2p.Enode) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped {
		return
	}
	d.moveToFrontLocked(dist, oldest.ID)
}

// moveToFrontLocked moves the entry for id in bucket dist, as it is now, to
// the front. It reports whether the bucket holds id. The caller must hold
// d.mu.
func (d *DiscoveryV4) moveToFrontLocked(dist int, id p2p.NodeID) bool {
	b := d.buckets[dist]
	for i, existing := range b {
		if existing.ID == id {
			copy(b[1:i+1], b[0:i])
			b[0] = existing
			return true
		}
	}
	return false
}

// replaceDeadTail evicts oldest, whose ping went unanswered, and in the same
// critical section moves a bonded replacement into the freed slot, so the
// bucket is never left with a free slot while a bonded replacement waits.
//
// The candidate is picked at random among the queued replacements (as geth
// does), so arrival timing alone cannot win the slot. Its bond is checked
// without d.mu, for its exact UDP endpoint, and the result is applied to its
// current record, matched by NodeID: a bonded record refreshed at the same
// endpoint meanwhile is promoted as refreshed, one refreshed with a new
// endpoint (or after a failed check) is checked again, and one without a live
// bond is dropped and another candidate is tried. With no replacement left the
// dead tail is just evicted. If oldest was refreshed or removed meanwhile,
// nothing is evicted.
func (d *DiscoveryV4) replaceDeadTail(dist int, oldest *p2p.Enode) {
	// Each round promotes, drops a candidate, or retries one that was
	// refreshed during its check. The bound only stops a peer that keeps
	// refreshing; the dead tail then stays until the next probe, and the
	// bucket stays full.
	for round := 0; round <= 2*DiscV4MaxReplacements; round++ {
		d.mu.Lock()
		if d.stopped || entryIndex(d.buckets[dist], oldest) < 0 {
			d.mu.Unlock()
			return
		}
		r := d.replacements[dist]
		if len(r) == 0 {
			d.removeEntryLocked(dist, oldest)
			d.mu.Unlock()
			return
		}
		cand := r[rand.IntN(len(r))]
		d.mu.Unlock()

		bonded := d.isBondedEntry(cand)
		if hook := d.replacementBondChecked; hook != nil {
			hook(dist, cand)
		}

		d.mu.Lock()
		if d.stopped || entryIndex(d.buckets[dist], oldest) < 0 {
			d.mu.Unlock()
			return
		}
		var cur *p2p.Enode
		if i := d.replacementIndexLocked(dist, cand.ID); i >= 0 {
			cur = d.replacements[dist][i]
		}
		switch {
		case cur == nil:
			// Promoted or dropped meanwhile; pick again.
		case cur != cand && !sameUDPEndpoint(cur, cand):
			// Refreshed with a new endpoint; its bond must be checked for it.
		case !bonded && cur != cand:
			// Refreshed since the check, possibly by a new bond; check again.
		case !bonded:
			d.removeReplacementLocked(dist, cand.ID)
		default:
			d.removeReplacementLocked(dist, cur.ID)
			d.removeEntryLocked(dist, oldest)
			d.buckets[dist] = append([]*p2p.Enode{cur}, d.buckets[dist]...)
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()
	}
}

// isTableEntry reports whether e itself (by pointer identity) is still an entry
// of its bucket, i.e. whether it was neither refreshed nor removed since the
// caller read it from the table.
func (d *DiscoveryV4) isTableEntry(e *p2p.Enode) bool {
	dist := LogDist(d.selfHash, e.ID.KeccakHash())
	if dist <= 0 || dist >= len(d.buckets) {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return entryIndex(d.buckets[dist], e) >= 0
}

// entryIndex returns the index of the entry e (by pointer identity) in b, or -1.
func entryIndex(b []*p2p.Enode, e *p2p.Enode) int {
	for i, existing := range b {
		if existing == e {
			return i
		}
	}
	return -1
}

// removeEntryLocked removes the entry e (by pointer identity) from bucket
// dist. The caller must hold d.mu.
func (d *DiscoveryV4) removeEntryLocked(dist int, e *p2p.Enode) {
	b := d.buckets[dist]
	if i := entryIndex(b, e); i >= 0 {
		delete(d.rumours, e)
		copy(b[i:], b[i+1:])
		b[len(b)-1] = nil
		d.buckets[dist] = b[:len(b)-1]
	}
}

// addCandidateNode records a third-party Enode learned via PacketNeighbors ONLY if its
// Kademlia bucket has free space, appending at the tail without evicting any existing
// entry or writing unverified rumors into persistent NodeDB. sender is the IP of the
// discovery peer that relayed n; records failing checkRelayNode are dropped.
//
// The entry is a rumour: this node never verified it, so a full bucket gives it up to a
// verified newcomer without a liveness probe (see upsertTable).
func (d *DiscoveryV4) addCandidateNode(sender net.IP, n *p2p.Enode) {
	if n == nil || checkRelayNode(sender, n, d.localIPv4Prefixes()) != nil {
		return
	}
	d.appendCandidate(n, true)
}

// appendCandidate appends a copy of n at the tail of its Kademlia bucket if the bucket
// has free space and holds no entry for n.ID. It evicts nothing, reorders nothing and
// writes nothing to NodeDB. Replacements queued for the bucket take precedence, so
// nothing is appended while any is queued, and no ID ends up in both lists.
//
// rumour marks the entry as never verified by this node. Callers pass true for a
// relayed record that passed checkRelayNode (addCandidateNode), and false only for an
// endpoint this node verified itself, the stored record of a live bond. appendCandidate
// applies no relay filter of its own.
func (d *DiscoveryV4) appendCandidate(n *p2p.Enode, rumour bool) {
	if n == nil || n.ID == d.selfID || n.ID.IsZero() {
		return
	}
	if len(n.IP) == 0 || n.IP.IsUnspecified() || n.UDP == 0 {
		return
	}
	dist := LogDist(d.selfHash, n.ID.KeccakHash())
	if dist <= 0 || dist >= len(d.buckets) {
		return
	}
	n = copyEnode(n)
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.replacements[dist]) > 0 {
		return
	}
	b := d.buckets[dist]
	for _, existing := range b {
		if existing.ID == n.ID {
			return
		}
	}
	if len(b) < DiscV4BucketSize {
		d.buckets[dist] = append(b, n)
		if rumour {
			d.rumours[n] = struct{}{}
		}
	}
}

// Closest returns copies of up to limit known nodes closest to targetHash by
// Keccak256(NodeID) XOR distance.
func (d *DiscoveryV4) Closest(targetHash [32]byte, limit int) []*p2p.Enode {
	if limit <= 0 {
		return nil
	}
	d.mu.Lock()
	var all []*p2p.Enode
	for _, b := range d.buckets {
		all = append(all, b...)
	}
	d.mu.Unlock()

	sort.Slice(all, func(i, j int) bool {
		return distCmp(targetHash, all[i].ID.KeccakHash(), all[j].ID.KeccakHash()) < 0
	})
	if len(all) > limit {
		all = all[:limit]
	}
	// Entries are never modified in place, so copying after unlocking is
	// safe; callers get copies and cannot reach the table's own entries.
	for i, n := range all {
		all[i] = copyEnode(n)
	}
	return all
}

// TableSize returns the number of nodes currently held across all Kademlia buckets.
func (d *DiscoveryV4) TableSize() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, b := range d.buckets {
		n += len(b)
	}
	return n
}

func (d *DiscoveryV4) selfEndpoint() rpcEndpoint {
	addr := d.LocalAddr()
	ip := addr.IP
	if ip == nil {
		ip = net.IPv4zero
	}
	return rpcEndpoint{IP: ip, UDP: uint16(addr.Port), TCP: d.selfTCP}
}

func (d *DiscoveryV4) sendPacket(to *net.UDPAddr, ptype byte, rlpPayload []byte) ([32]byte, error) {
	pkt, mac, err := EncodeDiscV4Packet(d.key, ptype, rlpPayload)
	if err != nil {
		return [32]byte{}, err
	}
	_, err = d.out.WriteToUDP(pkt, to)
	return mac, err
}

func (d *DiscoveryV4) registerPending(from p2p.NodeID, ptype byte, match func(any) bool) *pendingReply {
	pr := &pendingReply{
		from:   from,
		ptype:  ptype,
		match:  match,
		doneCh: make(chan struct{}),
	}
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		pr.err = p2p.ErrServerStopped
		close(pr.doneCh)
		return pr
	}
	d.pending = append(d.pending, pr)
	d.mu.Unlock()
	return pr
}

func (d *DiscoveryV4) cancelPending(pr *pendingReply) {
	d.mu.Lock()
	for i, p := range d.pending {
		if p == pr {
			d.pending = append(d.pending[:i], d.pending[i+1:]...)
			break
		}
	}
	d.mu.Unlock()
}

func (d *DiscoveryV4) dispatchReply(from p2p.NodeID, ptype byte, pkt any) {
	d.mu.Lock()
	var matched []*pendingReply
	kept := d.pending[:0]
	for _, p := range d.pending {
		if p.from == from && p.ptype == ptype && p.match(pkt) {
			matched = append(matched, p)
		} else {
			kept = append(kept, p)
		}
	}
	d.pending = kept
	d.mu.Unlock()

	for _, p := range matched {
		close(p.doneCh)
	}
}

func (d *DiscoveryV4) recordPreBondPing(id p2p.NodeID, now time.Time, dedupWindow time.Duration) (shouldProbe bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if prev, ok := d.preBondPings[id]; ok && dedupWindow > 0 {
		if age := now.Sub(prev); age >= 0 && age < dedupWindow {
			return false
		}
	}
	if len(d.preBondPings) >= DiscV4MaxPreBondPings {
		if _, exists := d.preBondPings[id]; !exists {
			var oldestID p2p.NodeID
			var oldestTime time.Time
			first := true
			for k, ts := range d.preBondPings {
				if now.Sub(ts) >= DiscV4BondExpiration {
					oldestID = k
					first = false
					break
				}
				if first || ts.Before(oldestTime) {
					oldestID = k
					oldestTime = ts
					first = false
				}
			}
			if !first {
				delete(d.preBondPings, oldestID)
			}
		}
	}
	d.preBondPings[id] = now
	return true
}

func (d *DiscoveryV4) clearPreBondPing(id p2p.NodeID) {
	d.mu.Lock()
	delete(d.preBondPings, id)
	d.mu.Unlock()
}

// noteTCPClaim remembers the TCP port sender signed in a PING from its UDP
// endpoint. Such a PING can race the commit of our own Ping to that endpoint:
// it may arrive before the bond is visible, when the probe it would start is
// deduplicated against that very Ping. So handlePacket notes the claim before it
// reads NodeDB, and ping re-reads the claims after it commits; one of the two
// always applies the claim. Claims expire after DiscV4Expiration, a PING's own
// lifetime, and at most DiscV4MaxPreBondPings are kept.
func (d *DiscoveryV4) noteTCPClaim(sender *p2p.Enode, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.tcpClaims[sender.ID]; !ok && len(d.tcpClaims) >= DiscV4MaxPreBondPings {
		var oldestID p2p.NodeID
		var oldest time.Time
		first := true
		for id, c := range d.tcpClaims {
			if now.Sub(c.at) >= DiscV4Expiration {
				oldestID, first = id, false
				break
			}
			if first || c.at.Before(oldest) {
				oldestID, oldest, first = id, c.at, false
			}
		}
		delete(d.tcpClaims, oldestID)
	}
	d.tcpClaims[sender.ID] = tcpClaim{ip: canonicalNodeIP(sender.IP), udp: sender.UDP, tcp: sender.TCP, at: now}
}

// claimedTCP returns the TCP port ep.ID signed in a PING from ep's UDP endpoint
// within DiscV4Expiration, if any.
func (d *DiscoveryV4) claimedTCP(ep *p2p.Enode, now time.Time) (uint16, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.tcpClaims[ep.ID]
	if !ok || !endpointIs(ep, c.ip, c.udp) {
		return 0, false
	}
	if age := now.Sub(c.at); age < 0 || age >= DiscV4Expiration {
		return 0, false
	}
	return c.tcp, true
}

// applyTCPClaim applies a PING's signed TCP port to the bond just committed at
// stored (generation gen) if that PING came from the same UDP endpoint (see
// noteTCPClaim): it confirms a matching port, and revalidates a different one
// with a probe, just as handlePacket does for a bonded sender.
func (d *DiscoveryV4) applyTCPClaim(stored *p2p.Enode, gen uint64) {
	tcp, ok := d.claimedTCP(stored, d.clock.Now())
	if !ok {
		return
	}
	if tcp == stored.TCP {
		_ = d.db.ConfirmPeerTCP(stored.ID, stored.IP, stored.UDP, gen, tcp)
		return
	}
	d.probe(&p2p.Enode{ID: stored.ID, IP: stored.IP, UDP: stored.UDP, TCP: tcp}, true)
}

func (d *DiscoveryV4) allowFindNodeReply(id p2p.NodeID, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.lastFindNode[id]
	if !ok {
		if len(d.lastFindNode) >= DiscV4MaxFindNodeTrack {
			var oldestID p2p.NodeID
			var oldestTime time.Time
			first := true
			fullRefill := d.findNodeCooldown * time.Duration(d.findNodeBurst)
			for k, ent := range d.lastFindNode {
				if now.Sub(ent.last) >= fullRefill {
					oldestID = k
					first = false
					break
				}
				if first || ent.last.Before(oldestTime) {
					oldestID = k
					oldestTime = ent.last
					first = false
				}
			}
			if !first {
				delete(d.lastFindNode, oldestID)
			}
		}
		b = findNodeBucket{tokens: d.findNodeBurst, last: now}
	} else {
		if elapsed := now.Sub(b.last); elapsed > 0 {
			if b.tokens < d.findNodeBurst {
				acc := b.rem + elapsed
				added := int(acc / d.findNodeCooldown)
				b.rem = acc % d.findNodeCooldown
				b.tokens += added
				if b.tokens >= d.findNodeBurst {
					b.tokens = d.findNodeBurst
					b.rem = 0
				}
			} else {
				b.rem = 0
			}
			b.last = now
		}
	}
	if b.tokens <= 0 {
		d.lastFindNode[id] = b
		return false
	}
	b.tokens--
	d.lastFindNode[id] = b
	return true
}

// Ping sends a Discovery v4 ping to n and awaits the matching pong within 500ms.
// On success it records a port-verified bond with n's UDP endpoint in NodeDB
// (see NodeDB.CommitBond) and adds that endpoint to the routing table. The TCP
// port in n is not trusted over a peer-confirmed one. A bond the nodeDB cannot
// record (ErrNodeDBFull or a storage error) fails the ping: n is neither
// treated as bonded nor added. A pong that does not arrive in time is reported
// as ErrPongTimeout.
func (d *DiscoveryV4) Ping(ctx context.Context, n *p2p.Enode) error {
	_, _, err := d.ping(ctx, n, false)
	return err
}

// ping implements Ping and returns the stored record and bond generation that
// the Pong committed. tcpConfirmed reports that n.TCP comes from n's own signed
// PING (From.TCP), not from a caller or a relayed record; only then may it
// replace a peer-confirmed TCP port.
//
// It does three things in order: the port-strict Pong match (pingPong), one
// atomic indexed nodeDB write (CommitBond), and the table insert, which goes
// through upsertTable's replacement list and tail probe and writes nothing more
// to the nodeDB.
func (d *DiscoveryV4) ping(ctx context.Context, n *p2p.Enode, tcpConfirmed bool) (*p2p.Enode, uint64, error) {
	bondIP, pingSentAt, err := d.pingPong(ctx, n)
	if err != nil {
		return nil, 0, err
	}
	// One atomic write admits a new NodeID under the nodeDB per-IP and
	// global bounds together with its verified endpoint, ping, pong, bond IP
	// and bond port.
	stored, gen, err := d.db.CommitBond(&p2p.Enode{ID: n.ID, IP: bondIP, UDP: n.UDP, TCP: n.TCP}, tcpConfirmed, pingSentAt, d.clock.Now())
	if err != nil {
		return nil, 0, fmt.Errorf("discv4: recording bond with %s: %w", n.ID.ShortHex(), err)
	}
	// Clear the probe dedup entry only once the bond is visible, then pick up
	// any PING from this endpoint that the entry deduplicated meanwhile.
	d.clearPreBondPing(n.ID)
	if hook := d.testHookAfterBond; hook != nil {
		hook(stored)
	}
	// CommitBond already persisted the endpoint, so the table insert writes
	// nothing to NodeDB. It only applies while this bond is still current. If
	// a concurrent bond has replaced it (a port migration), the newer
	// endpoint owns the table entry. If a concurrent bond evicted it from the
	// bounded nodeDB, the endpoint that just answered still belongs in the
	// in-memory table, as an unbonded entry: re-persisting it would evict
	// that newer bond and leave n with only :discover.
	if !d.refreshBonded(stored, gen) {
		d.upsertTable(stored, func() bool { return d.unbonded(stored.ID) })
	}
	d.applyTCPClaim(stored, gen)
	return stored, gen, nil
}

// pingLiveness is the default tail liveness probe: it reports whether n, a
// table entry this node verified earlier, still answers a ping at its endpoint.
// since is n's bond generation when the probe was reserved. It leaves the
// routing table to its caller (see markTailAlive), because the probed record
// may be older than the table's by the time the pong arrives.
//
// A pong proves n's UDP endpoint exactly as Ping's does, so the bond is
// recorded again through the same atomic, indexed nodeDB write (see
// NodeDB.RefreshBond): a tail whose bond aged out, or whose record the hourly
// ExpireNodes deleted, is bonded again by answering, under the nodeDB bounds
// like any other NodeID.
//
// The pong is the older news, and records nothing, when the peer was re-bonded
// or migrated to another endpoint around the probe: when its bond changed
// after since, or when n is no longer the table's entry because a refresh
// replaced it while the probe was in flight. That newer bond is left untouched.
//
// It returns ErrPongTimeout only for an unanswered ping. A nodeDB that cannot
// record the bond does not make a peer that answered count as dead.
func (d *DiscoveryV4) pingLiveness(ctx context.Context, n *p2p.Enode, since uint64) error {
	bondIP, pingSentAt, err := d.pingPong(ctx, n)
	if err != nil {
		return err
	}
	if !d.isTableEntry(n) {
		return nil
	}
	stored, gen, refreshed, err := d.db.RefreshBond(&p2p.Enode{ID: n.ID, IP: bondIP, UDP: n.UDP, TCP: n.TCP}, since, pingSentAt, d.clock.Now())
	if err != nil {
		return nil
	}
	// As in ping: the bond is visible, so stop deduplicating probes against
	// this ping and pick up a PING it deduplicated meanwhile.
	d.clearPreBondPing(n.ID)
	if refreshed {
		d.applyTCPClaim(stored, gen)
	}
	return nil
}

// pingPong sends a ping to n and waits for the matching pong. It returns the IP
// the pong came from and the time the ping was sent; the bond, NodeDB's
// endpoint record and the routing table are left to its caller. Before the pong
// it only refreshes the ping time of a NodeID that is already persisted.
//
// The Pong must come back from exactly the pinged (IP, UDP) endpoint: its
// source IP and port are required, and must equal n's (if n.IP is unspecified,
// the caller's bond records the IP the Pong came from). Requiring the port is
// stricter than upstream discv4, which matches Pongs on ID and IP only, and it
// means a peer behind a NAT that rewrites its reply source port cannot bond at
// the port it advertised. We accept that so a completed Ping proves the whole
// UDP endpoint a bond later vouches for, and a valid reply token arriving from
// another port proves nothing (LUP-175).
//
// It returns ErrPongTimeout only when the ping was written to the socket and no
// matching pong arrived within DiscV4RespTimeout; a failure to build or send
// the ping, shutdown and ctx cancellation return other errors.
func (d *DiscoveryV4) pingPong(ctx context.Context, n *p2p.Enode) (net.IP, time.Time, error) {
	if n == nil || n.ID == d.selfID || n.UDP == 0 {
		return nil, time.Time{}, errors.New("discv4: invalid ping target")
	}
	now := d.clock.Now()
	exp := uint64(now.Add(DiscV4Expiration).Unix())
	req := pingPacket{
		Version:    DiscV4Version,
		From:       d.selfEndpoint(),
		To:         rpcEndpoint{IP: n.IP, UDP: n.UDP, TCP: n.TCP},
		Expiration: exp,
	}
	rlpBody := encodePingRLP(req)
	pkt, mac, err := EncodeDiscV4Packet(d.key, PacketPing, rlpBody)
	if err != nil {
		return nil, time.Time{}, err
	}

	wantIP := canonicalNodeIP(n.IP)
	wantPort := int(n.UDP)
	var pongIPMu sync.Mutex
	var matchedIP net.IP

	pr := d.registerPending(n.ID, PacketPong, func(v any) bool {
		rep, ok := v.(pongReply)
		if !ok || !bytes.Equal(rep.pkt.ReplyTok[:], mac[:]) {
			return false
		}
		if rep.fromIP == nil || (wantIP != nil && !wantIP.IsUnspecified() && !wantIP.Equal(rep.fromIP)) {
			return false
		}
		if rep.fromPort == 0 || rep.fromPort != wantPort {
			return false
		}
		pongIPMu.Lock()
		matchedIP = rep.fromIP
		pongIPMu.Unlock()
		return true
	})
	defer d.cancelPending(pr)

	if _, err := d.out.WriteToUDP(pkt, n.UDPAddr()); err != nil {
		return nil, time.Time{}, err
	}
	pingSentAt := d.clock.Now()
	// Only a NodeID still persisted gets its :lastping refreshed; one that is
	// unknown, or evicted since the Node lookup, is tracked in bounded memory
	// until its pong, exactly like a first ping.
	known := false
	if _, ok := d.db.Node(n.ID); ok {
		known, _ = d.db.touchLastPing(n.ID, pingSentAt)
	}
	if !known {
		d.recordPreBondPing(n.ID, pingSentAt, 0)
	}

	timer := time.NewTimer(DiscV4RespTimeout)
	defer timer.Stop()

	select {
	case <-pr.doneCh:
		if pr.err != nil {
			return nil, time.Time{}, pr.err
		}
		pongIPMu.Lock()
		bondIP := matchedIP
		pongIPMu.Unlock()
		return bondIP, pingSentAt, nil
	case <-timer.C:
		if err := ctx.Err(); err != nil {
			return nil, time.Time{}, err
		}
		return nil, time.Time{}, ErrPongTimeout
	case <-ctx.Done():
		return nil, time.Time{}, ctx.Err()
	}
}

// sameUDPEndpoint reports whether a and b name the same discovery endpoint (ID, IP, UDP port).
func sameUDPEndpoint(a, b *p2p.Enode) bool {
	return a.ID == b.ID && endpointIs(a, b.IP, b.UDP)
}

// Bond ensures a valid IP-bound ping->pong bond exists with n, guarded by DiscV4MaxBondingPingPongs (16).
//
// A cached bond is reused only when n names the stored bonded endpoint (same ID,
// IP and UDP port). Only the stored record, never the caller-supplied one, can
// then reach the routing table, so a relayed record cannot rewrite a bonded
// node's UDP or TCP port. Any other endpoint must answer a fresh Ping with a
// Pong from that endpoint before it can replace the stored one (LUP-175).
//
// A cached bond only authorizes talking to the stored endpoint; it is no
// evidence that the node is alive now. Bond therefore never moves an entry to
// the front of its bucket on the strength of one: a dead tail must not be
// rotated away from its liveness probe. It only appends the stored record to a
// bucket that has room and no entry for the ID yet. FindNode refreshes the
// entry once the node answers (LUP-168).
//
// Bond may block on a Ping round trip, so it must never run on readLoop.
func (d *DiscoveryV4) Bond(ctx context.Context, n *p2p.Enode) error {
	_, _, _, err := d.bond(ctx, n)
	return err
}

// bond implements Bond. It returns the verified endpoint callers must address,
// its bond generation, and whether a fresh Ping->Pong just completed.
func (d *DiscoveryV4) bond(ctx context.Context, n *p2p.Enode) (*p2p.Enode, uint64, bool, error) {
	if n == nil || n.ID == d.selfID {
		return nil, 0, false, errors.New("discv4: invalid bond target")
	}
	if stored, gen, ok := d.db.BondedNode(n.ID, DiscV4BondExpiration); ok && sameUDPEndpoint(stored, n) {
		d.appendCandidate(stored, false)
		return stored, gen, false, nil
	}
	select {
	case d.bondSem <- struct{}{}:
		defer func() { <-d.bondSem }()
	case <-ctx.Done():
		return nil, 0, false, ctx.Err()
	}
	stored, gen, err := d.ping(ctx, n, false)
	if err != nil {
		return nil, 0, false, err
	}
	return stored, gen, true, nil
}

// probe starts an asynchronous revalidation Ping of target, a UDP endpoint that
// was claimed for target.ID but not yet verified: the source of the ID's own
// inbound PING (tcpConfirmed, as target.TCP is then the peer-signed From.TCP), or
// a port advertised for a bonded ID in a NEIGHBORS record. Only a Pong from
// target lets it replace the stored endpoint. Probes run in the TaskGroup, off
// readLoop (a synchronous Ping there could never read its own Pong), are
// deduplicated per ID for DiscV4RespTimeout through preBondPings, and are bounded
// by inboundSem; excess probes are dropped. It reports whether a probe started.
func (d *DiscoveryV4) probe(target *p2p.Enode, tcpConfirmed bool) bool {
	d.mu.Lock()
	tg, stopped := d.tg, d.stopped
	d.mu.Unlock()
	if tg == nil || stopped {
		return false
	}
	if !d.recordPreBondPing(target.ID, d.clock.Now(), DiscV4RespTimeout) {
		return false
	}
	select {
	case d.inboundSem <- struct{}{}:
	default:
		return false // inbound bond capacity full; drop the probe
	}
	hook := d.probeHook
	if hook != nil {
		hook(target, false, nil)
	}
	if !tg.Go(func(ctx context.Context) {
		_, _, err := d.ping(ctx, target, tcpConfirmed)
		<-d.inboundSem
		if hook != nil {
			hook(target, true, err)
		}
	}) {
		<-d.inboundSem
		if hook != nil {
			hook(target, true, p2p.ErrServerStopped)
		}
		return false
	}
	return true
}

// FindNode queries n for nodes closest to target, bonding first if needed.
// Records findnode failures and evicts from NodeDB at >= 5 consecutive failures.
//
// Only NEIGHBORS datagrams from the Pong-verified (IP, UDP port) endpoint that
// FINDNODE went to are matched. Collection ends once DiscV4BucketSize records
// have been received (accepted or filtered), when that endpoint sends an empty
// NEIGHBORS, or after DiscV4RespTimeout. Relayed records are filtered by
// checkRelayNode, with the queried endpoint as the sender, before anything else
// looks at them.
func (d *DiscoveryV4) FindNode(ctx context.Context, n *p2p.Enode, target p2p.NodeID) ([]*p2p.Enode, error) {
	if n == nil || n.ID == d.selfID {
		return nil, errors.New("discv4: invalid bond target")
	}
	// Address FINDNODE only to a Pong-verified endpoint: the stored bonded one, or n
	// after a fresh Ping->Pong. A relayed record that reuses a bonded ID and IP with
	// other ports therefore never redirects FINDNODE, and the findfail count that a
	// timeout records, to an unverified port.
	ep, gen, freshBond, err := d.bond(ctx, n)
	if err != nil {
		return nil, err
	}
	n = ep
	// Replies must come from the endpoint we query. Interface prefixes are fetched here,
	// outside the matcher, because dispatchReply runs matchers under d.mu.
	wantIP := canonicalNodeIP(n.IP)
	wantPort := int(n.UDP)
	localPrefixes := d.localIPv4Prefixes()

	exp := uint64(d.clock.Now().Add(DiscV4Expiration).Unix())
	req := encodeFindNodeRLP(findNodePacket{
		Target:     target,
		Expiration: exp,
	})

	var (
		colMu     sync.Mutex
		collected []*p2p.Enode
		seen      = make(map[p2p.NodeID]struct{})
		nreceived int
		gotReply  = make(chan struct{}, 1)
		replied   bool
	)
	pr := d.registerPending(n.ID, PacketNeighbors, func(v any) bool {
		rep, ok := v.(neighborsReply)
		if !ok {
			return false
		}
		// Pending replies are keyed by NodeID, so check the canonical UDP source against
		// the queried endpoint before touching any state, as geth's UDPv4 reply matcher
		// does for the IP (LUP-172); the UDP port must match too, because the bond only
		// vouches for the exact endpoint FINDNODE went to (LUP-175). A signed NEIGHBORS
		// from any other (IP, port) must not mark the request answered, suppress the
		// fresh-bond retry, contribute records, or complete the matcher. sameIP is false
		// for an unusable wantIP.
		if rep.fromPort != wantPort || !sameIP(wantIP, rep.fromIP) {
			return false
		}
		select {
		case gotReply <- struct{}{}:
		default:
		}
		colMu.Lock()
		defer colMu.Unlock()
		replied = true
		// Count every record the peer sent, accepted or not (geth's nreceived). A reply of
		// up to DiscV4BucketSize records is split into datagrams of at most
		// DiscV4MaxNeighbors that may arrive in any order, so neither a short datagram nor
		// one whose records were all filtered out marks the end of the reply.
		nreceived += len(rep.pkt.Nodes)
		for _, node := range rep.pkt.Nodes {
			if node == nil || node.ID == d.selfID {
				continue
			}
			// LUP-172: drop relays the queried peer may not name (rep.fromIP == wantIP).
			// This runs on the record as relayed, before the bonded-endpoint handling
			// below can substitute or probe anything for it.
			if checkRelayNode(wantIP, node, localPrefixes) != nil {
				continue
			}
			if _, dup := seen[node.ID]; !dup {
				seen[node.ID] = struct{}{}
				collected = append(collected, node)
			}
		}
		// An empty datagram is the explicit "my table is empty" answer (see the
		// PacketFindNode handler); otherwise wait for a full bucket or the timeout.
		return nreceived >= DiscV4BucketSize || len(rep.pkt.Nodes) == 0
	})
	defer d.cancelPending(pr)

	if _, err := d.sendPacket(n.UDPAddr(), PacketFindNode, req); err != nil {
		d.chargeFindFail(n, gen)
		return nil, err
	}

	// If we just completed a fresh outbound Ping->Pong bond, n's asynchronous reciprocal
	// Ping->Pong may still be settling when the first FindNode datagram arrives. Retry
	// once after 40ms if no Neighbors reply has arrived yet.
	if freshBond {
		retryTimer := time.NewTimer(40 * time.Millisecond)
		select {
		case <-gotReply:
			retryTimer.Stop()
		case <-pr.doneCh:
			retryTimer.Stop()
		case <-ctx.Done():
			retryTimer.Stop()
			return nil, ctx.Err()
		case <-retryTimer.C:
			_, _ = d.sendPacket(n.UDPAddr(), PacketFindNode, req)
		}
	}

	timer := time.NewTimer(DiscV4RespTimeout)
	defer timer.Stop()

	select {
	case <-pr.doneCh:
		if pr.err != nil {
			return nil, pr.err
		}
	case <-timer.C:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	colMu.Lock()
	gotAnyReply := replied
	out := make([]*p2p.Enode, len(collected))
	copy(out, collected)
	colMu.Unlock()

	if !gotAnyReply {
		d.chargeFindFail(n, gen)
		return nil, ErrDiscTimeout
	}
	// n answered with signed NEIGHBORS from its bonded endpoint: fresh evidence
	// that it is alive, which a cached bond alone is not (see Bond). The refresh
	// applies only while that bond is still current.
	d.refreshBonded(n, gen)
	for i, node := range out {
		// Every record in out passed checkRelayNode in the matcher above, as relayed by
		// n. That check comes first: a record this peer may not name (a loopback or LAN
		// address from a public peer, say) is dropped there even when it names a node we
		// hold a bond with, so it is never swapped for the stored endpoint and never
		// starts a probe.
		//
		// A relayed record for a node we hold a live bond with is only a rumour. Use
		// our stored endpoint instead, so the table, Lookup results and peer dials
		// never pick up ports (or an IP) that the relaying peer made up. If it
		// advertises another UDP port on the bonded IP, the peer may have moved:
		// probe that port in the background, and adopt it only if it answers.
		if stored, _, ok := d.db.BondedNode(node.ID, DiscV4BondExpiration); ok {
			if node.UDP != stored.UDP && sameIP(stored.IP, node.IP) {
				d.probe(&p2p.Enode{ID: node.ID, IP: stored.IP, UDP: node.UDP, TCP: node.TCP}, false)
			}
			out[i] = stored
			// The stored endpoint is one this node verified itself, not a relayed
			// claim, so the relay filter does not apply to it a second time and
			// its entry is not a rumour.
			d.appendCandidate(stored, false)
			continue
		}
		d.addCandidateNode(wantIP, node)
	}
	return out, nil
}

// revalidateFindNodeSender handles a FINDNODE from (ip, port) that holds no
// port-verified bond there. The request is never answered: NEIGHBORS only goes
// to an endpoint that returned a Pong.
//
// If id holds a live bond on that same IP, though, the sender is most likely a
// peer we already bonded with whose endpoint we can no longer match: its NAT
// rebound its UDP source port, or its bond was persisted by a build that
// recorded no ":bondport" and so loads as IP-only. Such a peer has no reason to
// PING first (it still holds its bond with us), so dropping silently would cost
// it a findnode failure on every query until it drops us from its table. Start
// the bounded revalidation probe instead: a Pong from (ip, port) migrates the
// bond there, and the peer's next FINDNODE is answered.
//
// A sender with no live bond on ip gets nothing, not even the probe, so this
// adds no traffic towards addresses that never completed a Ping->Pong. The
// probe is one PING, no larger than the FINDNODE that triggered it, at most one
// per NodeID per DiscV4RespTimeout and DiscV4MaxInboundBonds in flight.
func (d *DiscoveryV4) revalidateFindNodeSender(id p2p.NodeID, ip net.IP, port uint16) {
	if port == 0 || !d.db.HasBondWithIP(id, ip, DiscV4BondExpiration) {
		return
	}
	// FINDNODE carries no TCP port. Carry the stored one over when the record is
	// on this IP; CommitBond prefers a peer-confirmed TCP port in any case and
	// falls back to the UDP port.
	target := &p2p.Enode{ID: id, IP: ip, UDP: port}
	if rec, ok := d.db.Node(id); ok && sameIP(rec.IP, ip) {
		target.TCP = rec.TCP
	}
	d.probe(target, false)
}

// chargeFindFail records a FINDNODE failure against ep, the bonded endpoint the
// request went to at bond generation gen. NodeDB charges it only if ep and gen
// are still current, so a timeout that predates a port migration or re-bond
// never counts against, or evicts, the peer's newer endpoint.
func (d *DiscoveryV4) chargeFindFail(ep *p2p.Enode, gen uint64) {
	_, _, _ = d.db.RecordFindFailIfCurrent(ep.ID, ep.IP, ep.UDP, gen)
}

// Lookup performs an iterative Kademlia (alpha=3) lookup for target.
func (d *DiscoveryV4) Lookup(ctx context.Context, target p2p.NodeID) []*p2p.Enode {
	targetHash := target.KeccakHash()
	asked := make(map[p2p.NodeID]bool)
	asked[d.selfID] = true

	// Seed candidate set from routing table and configured seeds
	candidates := d.Closest(targetHash, DiscV4BucketSize)
	if len(candidates) == 0 {
		candidates = append(candidates, d.seeds...)
	}

	for round := 0; round < 3; round++ {
		var batch []*p2p.Enode
		for _, c := range candidates {
			if len(batch) >= DiscV4Alpha {
				break
			}
			if !asked[c.ID] {
				asked[c.ID] = true
				batch = append(batch, c)
			}
		}
		if len(batch) == 0 {
			break
		}
		for _, peer := range batch {
			if ctx.Err() != nil {
				break
			}
			found, err := d.FindNode(ctx, peer, target)
			if err != nil {
				continue
			}
			candidates = append(candidates, found...)
		}
		sort.Slice(candidates, func(i, j int) bool {
			return distCmp(targetHash, candidates[i].ID.KeccakHash(), candidates[j].ID.KeccakHash()) < 0
		})
		// Deduplicate
		dedup := candidates[:0]
		seen := make(map[p2p.NodeID]struct{}, len(candidates))
		for _, c := range candidates {
			if _, ok := seen[c.ID]; !ok {
				seen[c.ID] = struct{}{}
				dedup = append(dedup, c)
			}
		}
		if len(dedup) > DiscV4BucketSize {
			dedup = dedup[:DiscV4BucketSize]
		}
		candidates = dedup
	}
	return candidates
}

func (d *DiscoveryV4) readLoop(ctx context.Context) {
	buf := make([]byte, DiscV4MaxPacketSize+1)
	for {
		n, fromAddr, err := d.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			d.mu.Lock()
			stopped := d.stopped
			d.mu.Unlock()
			if stopped {
				return
			}
			continue
		}
		pktCopy := make([]byte, n)
		copy(pktCopy, buf[:n])
		d.handlePacket(ctx, fromAddr, pktCopy)
	}
}

func (d *DiscoveryV4) expireLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := d.db.ExpireNodes(NodeDBExpiration, d.seedIDs); err != nil && d.logger != nil {
				d.logger.Warn("discv4: expiring nodeDB", "err", err)
			}
		}
	}
}

func (d *DiscoveryV4) isExpired(ts uint64) bool {
	return int64(ts) < d.clock.Now().Unix()
}

func (d *DiscoveryV4) handlePacket(ctx context.Context, fromAddr *net.UDPAddr, raw []byte) {
	fromID, mac, ptype, payload, err := DecodeDiscV4Packet(raw)
	if err != nil || fromID == d.selfID {
		return
	}

	switch ptype {
	case PacketPing:
		req, err := decodePingRLP(payload)
		if err != nil || req.Version < DiscV4Version || d.isExpired(req.Expiration) {
			return
		}
		fromIP := canonicalNodeIP(fromAddr.IP)
		now := d.clock.Now()
		senderNode := &p2p.Enode{
			ID:  fromID,
			IP:  fromIP,
			UDP: uint16(fromAddr.Port),
			TCP: req.From.TCP,
		}
		if senderNode.TCP == 0 {
			senderNode.TCP = senderNode.UDP
		}

		// Require a live port-verified bond with this exact endpoint before
		// persisting LastPing or refreshing the routing table: the sender's IP, UDP
		// source port and signed TCP port must all match the stored bonded record.
		// That signed TCP port then counts as peer-confirmed.
		//
		// Otherwise this is an unbonded sender, or a bonded ID whose endpoint
		// changed (a replayed ping from a spoofed source port, or a peer that
		// genuinely moved). Revalidate senderNode with a reciprocal Ping->Pong before
		// it can enter or overwrite the table and NodeDB (LUP-175). Its TCP port is
		// the one the sender signed.
		//
		// Either way the PING's effects are in place before our Pong leaves, so a
		// sender that sees the Pong never observes them missing. (UDP never ordered
		// our Pong ahead of the probe's PING at the receiver anyway.) The signed TCP
		// port is noted first, in case our own Ping to this endpoint is committing
		// concurrently (see noteTCPClaim).
		d.noteTCPClaim(senderNode, now)
		stored, gen, bonded := d.db.BondedNode(fromID, DiscV4BondExpiration)
		if bonded && sameUDPEndpoint(stored, senderNode) && stored.TCP == senderNode.TCP {
			_ = d.db.UpdateLastPing(fromID, now)
			_ = d.db.ConfirmPeerTCP(fromID, stored.IP, stored.UDP, gen, senderNode.TCP)
			d.refreshBonded(stored, gen)
		} else {
			d.probe(senderNode, true)
		}

		pong := pongPacket{
			To: rpcEndpoint{
				IP:  fromIP,
				UDP: uint16(fromAddr.Port),
				TCP: req.From.TCP,
			},
			ReplyTok:   mac,
			Expiration: uint64(now.Add(DiscV4Expiration).Unix()),
		}
		_, _ = d.sendPacket(fromAddr, PacketPong, encodePongRLP(pong))

	case PacketPong:
		req, err := decodePongRLP(payload)
		if err != nil || d.isExpired(req.Expiration) {
			return
		}
		d.dispatchReply(fromID, PacketPong, pongReply{
			pkt:      req,
			fromIP:   canonicalNodeIP(fromAddr.IP),
			fromPort: fromAddr.Port,
		})

	case PacketFindNode:
		req, err := decodeFindNodeRLP(payload)
		if err != nil || d.isExpired(req.Expiration) {
			return
		}
		// Mandatory spec/08 §1.2 bond rule: findnode REQUIRES a live 24h ping->pong
		// bond with the exact UDP endpoint (IP and source port) it comes from.
		fromIP := canonicalNodeIP(fromAddr.IP)
		fromPort := uint16(fromAddr.Port)
		if !d.db.HasBondWithEndpoint(fromID, fromIP, fromPort, DiscV4BondExpiration) {
			d.revalidateFindNodeSender(fromID, fromIP, fromPort)
			return
		}
		if !d.allowFindNodeReply(fromID, d.clock.Now()) {
			return
		}
		closest := d.Closest(req.Target.KeccakHash(), DiscV4BucketSize)
		exp := uint64(d.clock.Now().Add(DiscV4Expiration).Unix())
		for i := 0; i < len(closest); i += DiscV4MaxNeighbors {
			end := i + DiscV4MaxNeighbors
			if end > len(closest) {
				end = len(closest)
			}
			chunk := neighborsPacket{
				Nodes:      closest[i:end],
				Expiration: exp,
			}
			_, _ = d.sendPacket(fromAddr, PacketNeighbors, encodeNeighborsRLP(chunk))
		}
		if len(closest) == 0 {
			// Send empty neighbors reply so bonded peer distinguishes empty table from timeout.
			_, _ = d.sendPacket(fromAddr, PacketNeighbors, encodeNeighborsRLP(neighborsPacket{Expiration: exp}))
		}

	case PacketNeighbors:
		req, err := decodeNeighborsRLP(payload)
		if err != nil || d.isExpired(req.Expiration) {
			return
		}
		d.dispatchReply(fromID, PacketNeighbors, neighborsReply{
			pkt:      req,
			fromIP:   canonicalNodeIP(fromAddr.IP),
			fromPort: fromAddr.Port,
		})
	}
}
