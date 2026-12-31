package legacy

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// Default LegacyServer limits (spec/08 §1.1–§1.2, OWNERSHIP.tsv line 12).
const (
	DefaultLegacyMaxActiveDials   = 16
	DefaultLegacyMaxInboundPerIP  = 16
	DefaultLegacyDialLoopInterval = 5 * time.Second
	DefaultLegacySeedCooldownBase = 5 * time.Second
	DefaultLegacySeedCooldownMax  = 60 * time.Second
	maxTrackedLegacyDialStates    = 2048
	peerWriteQueueSize            = 64
	peerReadQueueSize             = 64
	discWriteTimeout              = 200 * time.Millisecond

	// legacyReadReservation is the budget readLoop reserves before reading each
	// RLPx frame: the largest payload RLPxConn.ReadMsg can return.
	legacyReadReservation = uint64(p2p.MaxMsgSize)
	// peerReadQueueBytes caps the decoded subprotocol payload bytes one legacy
	// peer may hold: messages queued for ReadMsg plus the frame being read
	// (LUP-171). It must be at least legacyReadReservation so that a single
	// max-size message is always admitted when the queue is empty. With 2x, one
	// max-size message can sit in the queue while the next one is read.
	peerReadQueueBytes = 2 * legacyReadReservation
)

// Inbound handshake admission limits (LUP-177).
const (
	// DefaultLegacyMaxPendingPerIP caps the inbound handshakes (running or
	// queued) from one non-loopback source (IPv4 address or IPv6 /64), so a
	// single host opening idle TCP sockets cannot occupy the shared pending pool.
	DefaultLegacyMaxPendingPerIP = 2
	// DefaultLegacyMaxAcceptConns is the pending inbound handshake capacity used
	// when MaxPendingPeers is unset (0), mirroring go-zenon's maxAcceptConns.
	DefaultLegacyMaxAcceptConns = 50
)

// unknownPendingOrigin is the shared origin key for inbound connections whose
// remote address carries no IP, so they are capped together instead of being
// exempt.
const unknownPendingOrigin = "unknown"

// MaxLegacyInbound returns the maximum number of inbound peers permitted while
// reserving outbound capacity: max(1, maxPeers - min(minPeers, maxPeers/2)).
func MaxLegacyInbound(minPeers, maxPeers int) int {
	if maxPeers <= 0 {
		return 1
	}
	if minPeers < 0 {
		minPeers = 0
	}
	reserved := min(minPeers, maxPeers/2)
	return max(1, maxPeers-reserved)
}

// LegacyDialBackoff computes the exponential per-node dial cooldown in [5s..60s].
func LegacyDialBackoff(fails int) time.Duration {
	if fails <= 0 {
		return 0
	}
	d := DefaultLegacySeedCooldownBase
	for i := 1; i < fails; i++ {
		if d >= DefaultLegacySeedCooldownMax/2 {
			return DefaultLegacySeedCooldownMax
		}
		d *= 2
	}
	if d > DefaultLegacySeedCooldownMax {
		return DefaultLegacySeedCooldownMax
	}
	return d
}

func isLegacyExemptIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified()
}

// isPendingExemptIP reports whether ip is exempt from the per-origin inbound
// handshake cap by default. Only loopback (127.0.0.0/8, ::1, ::ffff:127.0.0.0/104)
// is exempt, so single-host devnets and tests keep working; private (RFC 1918,
// fc00::/7) and link-local sources are counted like public ones, because one
// untrusted LAN/VPC host must not be able to hold every pending slot either.
func isPendingExemptIP(ip net.IP) bool {
	return ip != nil && ip.IsLoopback()
}

func extractRemoteIP(addr net.Addr) net.IP {
	if addr == nil {
		return nil
	}
	var ip net.IP
	if ta, ok := addr.(*net.TCPAddr); ok {
		ip = ta.IP
	} else if host, _, err := net.SplitHostPort(addr.String()); err == nil {
		ip = net.ParseIP(host)
	}
	if ip == nil {
		return nil
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4
	}
	return ip
}

type legacyDialState struct {
	fails     int
	nextRetry time.Time
}

const maxRecentLegacyPeers = 64

type recentLegacyPeer struct {
	info   p2p.PeerInfo
	seenAt time.Time
}

// ServerConfig configures a LegacyServer (DevP2P Discovery v4 + RLPx TCP).
type ServerConfig struct {
	Key                  *p2p.PrivateKey
	Name                 string
	ListenAddr           string
	Protocols            []p2p.Protocol
	Seeders              []string
	MinPeers             int
	MaxPeers             int
	MaxInboundPerIP      int
	EnforceLoopbackIPCap bool
	MaxActiveDials       int
	DialLoopInterval     time.Duration
	NodeDBEngine         storage.KVEngine
	NoDiscovery          bool
	Clock                common.Clock
	Logger               common.Logger

	// MaxPendingPeers bounds concurrent inbound handshakes (0 selects
	// DefaultLegacyMaxAcceptConns). When every slot is busy, up to
	// MaxPendingPeers more accepted connections wait in a bounded queue; beyond
	// that they are closed at once. Reserving capacity for more than one origin
	// requires MaxPendingPeers >= 2: with 1, a single source may hold the only
	// slot (see MaxPendingPerIP).
	MaxPendingPeers int
	// MaxPendingPerIP bounds the inbound handshakes, running or queued for a
	// slot, per source IPv4 address or IPv6 /64 (0 selects
	// DefaultLegacyMaxPendingPerIP). It is clamped to at most
	// MaxPendingPeers/2 (minimum 1) so that, with MaxPendingPeers >= 2, one
	// source can never hold every pending slot. With MaxPendingPeers = 1 the
	// clamp still yields 1, so that single slot cannot be reserved across
	// origins. Only loopback sources are exempt by default (single-host devnets
	// and tests); private (RFC 1918, fc00::/7) and link-local sources are
	// counted like public ones. EnforceLoopbackIPCap counts loopback too.
	MaxPendingPerIP int
	// HandshakeTimeout is the total budget for the encryption handshake plus
	// the base protocol handshake, inbound and outbound (0 selects
	// RLPxHandshakeTimeout).
	HandshakeTimeout time.Duration
}

// LegacyServer implements p2p.Server over Pre-EIP-8 RLPx TCP + Discovery v4 UDP.
type LegacyServer struct {
	cfg        ServerConfig
	selfID     p2p.NodeID
	caps       []p2p.Cap
	clock      common.Clock
	logger     common.Logger
	maxInbound int

	pendingSem      chan struct{}
	maxPendingPerIP int
	maxQueued       int
	dialSem         chan struct{}

	// listenerHook, when set before Start, wraps the TCP listener (tests only).
	listenerHook func(net.Listener) net.Listener

	mu              sync.RWMutex
	listener        net.Listener
	disc            *DiscoveryV4
	nodeDB          *NodeDB
	parsedSeeds     []*p2p.Enode
	peers           map[p2p.NodeID]*legacyPeer
	recentPeers     map[p2p.NodeID]recentLegacyPeer
	inboundCount    int
	inboundIPCounts map[string]int
	pendingByIP     map[string]int
	queued          map[net.Conn]struct{}
	dialing         map[p2p.NodeID]struct{}
	dialState       map[p2p.NodeID]legacyDialState
	handshaking     map[net.Conn]struct{}
	started         bool
	stopped         bool
	tg              *common.TaskGroup
	peerWG          sync.WaitGroup
}

// NewServer constructs a LegacyServer ready to Start.
func NewServer(cfg ServerConfig) (*LegacyServer, error) {
	if cfg.Key == nil {
		return nil, p2p.ErrInvalidPrivateKey
	}
	if cfg.Name == "" {
		cfg.Name = p2p.DefaultNodeName
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = net.JoinHostPort(p2p.DefaultListenHost, strconv.Itoa(p2p.DefaultListenPort))
	}
	if cfg.MinPeers <= 0 {
		cfg.MinPeers = p2p.DefaultMinPeers
	}
	if cfg.MaxPeers <= 0 {
		cfg.MaxPeers = p2p.DefaultMaxPeers
	}
	if cfg.MaxInboundPerIP <= 0 {
		cfg.MaxInboundPerIP = DefaultLegacyMaxInboundPerIP
	}
	if cfg.MaxPendingPeers <= 0 {
		cfg.MaxPendingPeers = DefaultLegacyMaxAcceptConns
	}
	if cfg.MaxPendingPerIP <= 0 {
		cfg.MaxPendingPerIP = DefaultLegacyMaxPendingPerIP
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = RLPxHandshakeTimeout
	}
	if cfg.MaxActiveDials <= 0 {
		cfg.MaxActiveDials = DefaultLegacyMaxActiveDials
	}
	if cfg.DialLoopInterval <= 0 {
		cfg.DialLoopInterval = DefaultLegacyDialLoopInterval
	}
	clock := cfg.Clock
	if clock == nil {
		clock = common.NewRealClock()
	}

	caps := make([]p2p.Cap, 0, len(cfg.Protocols))
	for _, proto := range cfg.Protocols {
		caps = append(caps, p2p.Cap{Name: proto.Name, Version: proto.Version})
	}
	if len(caps) == 0 {
		caps = []p2p.Cap{{Name: "eth", Version: 61}}
	}

	maxIn := MaxLegacyInbound(cfg.MinPeers, cfg.MaxPeers)
	// MaxPendingPeers/2 is 0 for MaxPendingPeers = 1, so the floor of 1 lets
	// one origin hold the only slot; per-origin reservation needs >= 2 slots.
	maxPendingPerIP := max(1, min(cfg.MaxPendingPerIP, cfg.MaxPendingPeers/2))

	return &LegacyServer{
		cfg:             cfg,
		selfID:          cfg.Key.NodeID(),
		caps:            caps,
		clock:           clock,
		logger:          cfg.Logger,
		maxInbound:      maxIn,
		pendingSem:      make(chan struct{}, cfg.MaxPendingPeers),
		maxPendingPerIP: maxPendingPerIP,
		maxQueued:       cfg.MaxPendingPeers,
		dialSem:         make(chan struct{}, cfg.MaxActiveDials),
		peers:           make(map[p2p.NodeID]*legacyPeer),
		recentPeers:     make(map[p2p.NodeID]recentLegacyPeer),
		inboundIPCounts: make(map[string]int),
		pendingByIP:     make(map[string]int),
		queued:          make(map[net.Conn]struct{}),
		dialing:         make(map[p2p.NodeID]struct{}),
		dialState:       make(map[p2p.NodeID]legacyDialState),
		handshaking:     make(map[net.Conn]struct{}),
	}, nil
}

// Start binds TCP (and optionally UDP Discovery v4) and begins accepting/dialing peers.
func (s *LegacyServer) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return p2p.ErrServerRunning
	}
	if s.stopped {
		s.mu.Unlock()
		return p2p.ErrServerStopped
	}

	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("legacy p2p: listen TCP %q: %w", s.cfg.ListenAddr, err)
	}
	if s.listenerHook != nil {
		ln = s.listenerHook(ln)
	}

	var parsedSeeds []*p2p.Enode
	for _, raw := range s.cfg.Seeders {
		en, err := p2p.ParseEnode(raw)
		if err != nil {
			if s.logger != nil {
				s.logger.Warn("legacy p2p: ignoring invalid seeder", "raw", raw, "err", err)
			}
			continue
		}
		parsedSeeds = append(parsedSeeds, en)
	}

	var disc *DiscoveryV4
	var nodeDB *NodeDB
	if !s.cfg.NoDiscovery {
		// Seeds are protected before the persisted nodeDB is loaded, so its
		// trim to the capacity bounds at open never evicts a seed's bond.
		nodeDB, err = OpenNodeDBWithOptions(s.cfg.NodeDBEngine, s.clock, NodeDBOptions{
			ProtectedIDs: seedNodeIDs(parsedSeeds, s.selfID),
		})
		if err != nil {
			_ = ln.Close()
			s.mu.Unlock()
			return err
		}
		tcpAddr, _ := ln.Addr().(*net.TCPAddr)
		tcpPort := uint16(tcpAddr.Port)
		discHost := ""
		if cfgHost, _, splitErr := net.SplitHostPort(s.cfg.ListenAddr); splitErr == nil {
			discHost = cfgHost
		} else if tcpAddr != nil && tcpAddr.IP != nil {
			discHost = tcpAddr.IP.String()
		}
		discAddr := net.JoinHostPort(discHost, strconv.Itoa(int(tcpPort)))
		disc, err = NewDiscoveryV4(DiscoveryV4Config{
			Key:        s.cfg.Key,
			ListenAddr: discAddr,
			TCPPort:    tcpPort,
			NodeDB:     nodeDB,
			Seeds:      parsedSeeds,
			Clock:      s.clock,
			Logger:     s.logger,
		})
		if err != nil {
			if _, cfgPort, splitErr := net.SplitHostPort(s.cfg.ListenAddr); splitErr == nil && cfgPort == "0" {
				disc, err = NewDiscoveryV4(DiscoveryV4Config{
					Key:        s.cfg.Key,
					ListenAddr: net.JoinHostPort(discHost, "0"),
					TCPPort:    tcpPort,
					NodeDB:     nodeDB,
					Seeds:      parsedSeeds,
					Clock:      s.clock,
					Logger:     s.logger,
				})
			}
		}
		if err != nil {
			_ = nodeDB.Close()
			_ = ln.Close()
			s.mu.Unlock()
			return err
		}
	}

	s.listener = ln
	s.disc = disc
	s.nodeDB = nodeDB
	s.parsedSeeds = parsedSeeds
	s.started = true
	s.tg = common.NewTaskGroup(ctx)
	s.mu.Unlock()

	if disc != nil {
		if err := disc.Start(s.tg.Context()); err != nil {
			_ = s.Stop()
			return err
		}
	}
	s.tg.Go(s.acceptLoop)

	for _, seed := range parsedSeeds {
		seedCopy := seed
		s.dialEnodeWithPolicy(seedCopy, true)
	}
	if !s.cfg.NoDiscovery || len(parsedSeeds) > 0 {
		s.tg.Go(s.maintainPeersLoop)
	}
	return nil
}

// Stop shuts down listeners, disconnects all peers with DiscQuitting, and joins all goroutines.
func (s *LegacyServer) Stop() error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	ln := s.listener
	disc := s.disc
	nodeDB := s.nodeDB
	tg := s.tg
	activePeers := make([]*legacyPeer, 0, len(s.peers))
	for _, p := range s.peers {
		activePeers = append(activePeers, p)
	}
	hsConns := make([]net.Conn, 0, len(s.handshaking)+len(s.queued))
	for c := range s.handshaking {
		hsConns = append(hsConns, c)
	}
	for c := range s.queued {
		hsConns = append(hsConns, c)
	}
	s.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	if disc != nil {
		_ = disc.Stop()
	}
	for _, c := range hsConns {
		_ = c.Close()
	}
	for _, p := range activePeers {
		p.Disconnect(p2p.DiscQuitting)
	}
	if tg != nil {
		tg.Stop()
	}
	s.peerWG.Wait()
	if nodeDB != nil {
		_ = nodeDB.Close()
	}
	return nil
}

// SelfID returns this server's 64-byte secp256k1 NodeID.
func (s *LegacyServer) SelfID() p2p.NodeID {
	return s.selfID
}

// ListenAddr returns the bound TCP address string (empty before Start).
func (s *LegacyServer) ListenAddr() string {
	s.mu.RLock()
	ln := s.listener
	s.mu.RUnlock()
	if ln == nil {
		return ""
	}
	return ln.Addr().String()
}

// SelfEnode returns the node's own enode:// endpoint string once started.
func (s *LegacyServer) SelfEnode() string {
	s.mu.RLock()
	ln := s.listener
	disc := s.disc
	s.mu.RUnlock()
	if ln == nil {
		return ""
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)
	ip := tcpAddr.IP
	if ip == nil || ip.IsUnspecified() {
		ip = net.IPv4(127, 0, 0, 1)
	}
	udpPort := uint16(tcpAddr.Port)
	if disc != nil {
		udpPort = uint16(disc.LocalAddr().Port)
	}
	return (&p2p.Enode{
		ID:  s.selfID,
		IP:  ip,
		TCP: uint16(tcpAddr.Port),
		UDP: udpPort,
	}).String()
}

// Discovery returns the running DiscoveryV4 instance (nil if NoDiscovery).
func (s *LegacyServer) Discovery() *DiscoveryV4 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.disc
}

// Peers returns a snapshot of currently connected peers.
func (s *LegacyServer) Peers() []p2p.PeerInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]p2p.PeerInfo, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, p.info())
	}
	return out
}

// RecentPeers returns recently connected peers seen within maxAge (excluding
// peers dropped for protocol/uselessness errors) so simultaneous Libp2pSpork
// cutovers retain peer hints even when remote peers disconnect milliseconds
// before the local spork watcher fires.
func (s *LegacyServer) RecentPeers(maxAge time.Duration) []p2p.PeerInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.recentPeers) == 0 {
		return nil
	}
	now := s.clock.Now()
	out := make([]p2p.PeerInfo, 0, len(s.recentPeers))
	for _, rec := range s.recentPeers {
		if maxAge > 0 && now.Sub(rec.seenAt) > maxAge {
			continue
		}
		out = append(out, rec.info)
	}
	return out
}

func (s *LegacyServer) recordRecentPeerLocked(info p2p.PeerInfo, now time.Time) {
	if _, exists := s.recentPeers[info.ID]; !exists && len(s.recentPeers) >= maxRecentLegacyPeers {
		var (
			oldestID   p2p.NodeID
			oldestTime time.Time
			hasOldest  bool
		)
		for id, rec := range s.recentPeers {
			if !hasOldest || rec.seenAt.Before(oldestTime) {
				oldestID = id
				oldestTime = rec.seenAt
				hasOldest = true
			}
		}
		if hasOldest {
			delete(s.recentPeers, oldestID)
		}
	}
	s.recentPeers[info.ID] = recentLegacyPeer{info: info, seenAt: now}
}

// PeerCount returns the number of currently connected peers.
func (s *LegacyServer) PeerCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.peers)
}

// AddPeer parses an enode:// URL and initiates an outbound RLPx connection.
func (s *LegacyServer) AddPeer(raw string) error {
	en, err := p2p.ParseEnode(raw)
	if err != nil {
		return err
	}
	if en.ID == s.selfID {
		return p2p.DiscSelf
	}
	s.mu.RLock()
	running := s.started && !s.stopped
	s.mu.RUnlock()
	if !running {
		return p2p.ErrServerStopped
	}
	s.dialEnode(en)
	return nil
}

func (s *LegacyServer) dialEnode(en *p2p.Enode) {
	s.dialEnodeWithPolicy(en, false)
}

func (s *LegacyServer) dialEnodeWithPolicy(en *p2p.Enode, respectCooldown bool) bool {
	if en == nil || en.ID == s.selfID || en.ID.IsZero() {
		return false
	}
	now := s.clock.Now()
	s.mu.Lock()
	if !s.started || s.stopped {
		s.mu.Unlock()
		return false
	}
	if _, connected := s.peers[en.ID]; connected {
		s.mu.Unlock()
		return false
	}
	if _, busy := s.dialing[en.ID]; busy {
		s.mu.Unlock()
		return false
	}
	if respectCooldown {
		if st, ok := s.dialState[en.ID]; ok && now.Before(st.nextRetry) {
			s.mu.Unlock()
			return false
		}
	}
	s.dialing[en.ID] = struct{}{}
	tg := s.tg
	s.mu.Unlock()

	spawned := tg.Go(func(ctx context.Context) {
		admitted := false
		defer func() {
			s.mu.Lock()
			delete(s.dialing, en.ID)
			if !admitted && !s.stopped {
				s.recordDialFailureLocked(en.ID, s.clock.Now())
			}
			s.mu.Unlock()
		}()
		select {
		case s.dialSem <- struct{}{}:
			defer func() { <-s.dialSem }()
		case <-ctx.Done():
			return
		}
		var d net.Dialer
		d.Timeout = 10 * time.Second
		conn, err := d.DialContext(ctx, "tcp", en.TCPAddr().String())
		if err != nil {
			return
		}
		admitted = s.setupConn(ctx, conn, en.ID, false, time.Now().Add(s.cfg.HandshakeTimeout), nil)
	})
	if !spawned {
		s.mu.Lock()
		delete(s.dialing, en.ID)
		s.mu.Unlock()
		return false
	}
	return true
}

func (s *LegacyServer) recordDialFailureLocked(id p2p.NodeID, now time.Time) {
	st := s.dialState[id]
	if len(s.dialState) >= maxTrackedLegacyDialStates {
		if _, exists := s.dialState[id]; !exists {
			s.evictOneDialStateLocked(now)
		}
	}
	st.fails++
	st.nextRetry = now.Add(LegacyDialBackoff(st.fails))
	s.dialState[id] = st
}

func isBadLegacyDiscReason(r p2p.DiscReason) bool {
	switch r {
	case p2p.DiscProtocolError,
		p2p.DiscUselessPeer,
		p2p.DiscTooManyPeers,
		p2p.DiscIncompatibleVersion,
		p2p.DiscInvalidIdentity,
		p2p.DiscUnexpectedIdentity:
		return true
	default:
		return false
	}
}

func (s *LegacyServer) recordDialAdmittedLocked(id p2p.NodeID) {
	delete(s.dialState, id)
}

func (s *LegacyServer) evictOneDialStateLocked(now time.Time) {
	for k, st := range s.dialState {
		if !now.Before(st.nextRetry) {
			delete(s.dialState, k)
			return
		}
	}
	for k := range s.dialState {
		delete(s.dialState, k)
		return
	}
}

func randomLookupTarget() p2p.NodeID {
	if k, err := p2p.GeneratePrivateKey(); err == nil {
		id := k.NodeID()
		k.Zeroize()
		return id
	}
	var id p2p.NodeID
	_, _ = rand.Read(id[:])
	return id
}

func (s *LegacyServer) maintainPeersLoop(ctx context.Context) {
	s.maintainPeersOnce(ctx)

	ticker := time.NewTicker(s.cfg.DialLoopInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.maintainPeersOnce(ctx)
		}
	}
}

func (s *LegacyServer) maintainPeersOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	effectiveMin := min(s.cfg.MinPeers, s.cfg.MaxPeers)
	if effectiveMin <= 0 {
		return
	}
	// In production configs (MinPeers >= DefaultMinPeers, MaxPeers >= DefaultMinConnectedPeers),
	// proactively dial up to DefaultMinConnectedPeers (16) for healthy multi-peer sync fanout.
	if s.cfg.MinPeers >= p2p.DefaultMinPeers && s.cfg.MaxPeers >= p2p.DefaultMinConnectedPeers && effectiveMin < p2p.DefaultMinConnectedPeers {
		effectiveMin = p2p.DefaultMinConnectedPeers
	}

	s.mu.RLock()
	if s.stopped {
		s.mu.RUnlock()
		return
	}
	activeCount := len(s.peers)
	dialingCount := len(s.dialing)
	seeds := append([]*p2p.Enode(nil), s.parsedSeeds...)
	nodeDB := s.nodeDB
	disc := s.disc
	s.mu.RUnlock()

	if activeCount >= effectiveMin || activeCount >= s.cfg.MaxPeers {
		return
	}

	seen := make(map[p2p.NodeID]struct{}, len(seeds)+effectiveMin*2)
	var candidates []*p2p.Enode
	addCandidate := func(en *p2p.Enode) {
		if en == nil || en.ID == s.selfID || en.ID.IsZero() {
			return
		}
		if _, dup := seen[en.ID]; dup {
			return
		}
		seen[en.ID] = struct{}{}
		candidates = append(candidates, en)
	}

	for _, seed := range seeds {
		addCandidate(seed)
	}
	if nodeDB != nil {
		for _, n := range nodeDB.QuerySeeds(max(effectiveMin*2, 16), NodeDBExpiration) {
			addCandidate(n)
		}
	}
	if disc != nil {
		target := randomLookupTarget()
		for _, n := range disc.Closest(target.KeccakHash(), DiscV4BucketSize) {
			addCandidate(n)
		}
	}

	needed := effectiveMin - activeCount
	dialed := 0
	for _, c := range candidates {
		if dialed >= needed {
			break
		}
		if s.dialEnodeWithPolicy(c, true) {
			dialed++
		}
	}

	// When candidate seeds are scarce and we still haven't satisfied effectiveMin,
	// trigger an iterative Discovery v4 lookup on a random NodeID target.
	if disc != nil && ctx.Err() == nil && activeCount+dialingCount+dialed < effectiveMin {
		found := disc.Lookup(ctx, randomLookupTarget())
		for _, n := range found {
			if dialed >= needed || ctx.Err() != nil {
				break
			}
			addCandidate(n)
			if s.dialEnodeWithPolicy(n, true) {
				dialed++
			}
		}
	}
}

// acceptLoop admits inbound TCP connections into the handshake phase. It never
// blocks on handshake capacity: every accepted socket is started, queued or
// closed at once by admitInbound, so the listen backlog keeps draining and an
// over-cap source is rejected even while every pending slot is busy.
func (s *LegacyServer) acceptLoop(ctx context.Context) {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.mu.RLock()
			stopped := s.stopped
			s.mu.RUnlock()
			if stopped {
				return
			}
			continue
		}
		s.admitInbound(conn, time.Now())
	}
}

// admitInbound routes one accepted connection without blocking (LUP-177):
//   - per source: at most maxPendingPerIP handshakes, running or queued, per
//     IPv4 address / IPv6 /64 (only loopback is exempt, unless
//     EnforceLoopbackIPCap). Excess connections are closed immediately, so one
//     host opening idle sockets can hold only its own share of the pool;
//   - globally: MaxPendingPeers concurrent handshakes. When every slot is busy
//     the connection waits in a bounded queue of maxQueued entries (go-zenon
//     listenLoop waits rather than drops); when the queue is full too it is
//     closed at once.
//
// The HandshakeTimeout budget is measured from acceptedAt, so time spent queued
// counts against it and a queued socket can never outlive one budget.
func (s *LegacyServer) admitInbound(conn net.Conn, acceptedAt time.Time) {
	originKey, counted := s.pendingOriginKey(conn.RemoteAddr())
	if counted && !s.reservePendingOrigin(originKey) {
		_ = conn.Close()
		return
	}
	releaseOrigin := func() { s.releasePendingOrigin(originKey, counted) }
	deadline := acceptedAt.Add(s.cfg.HandshakeTimeout)

	select {
	case s.pendingSem <- struct{}{}:
		if !s.tg.Go(func(ctx context.Context) {
			s.runInboundHandshake(ctx, conn, deadline, releaseOrigin)
		}) {
			<-s.pendingSem
			releaseOrigin()
			_ = conn.Close()
		}
		return
	default:
	}

	if !s.enqueueInbound(conn) {
		releaseOrigin()
		_ = conn.Close()
		return
	}
	if !s.tg.Go(func(ctx context.Context) {
		s.awaitPendingSlot(ctx, conn, deadline, releaseOrigin)
	}) {
		s.dequeueInbound(conn)
		releaseOrigin()
		_ = conn.Close()
	}
}

// awaitPendingSlot holds a queued inbound connection until a pending slot frees
// up, its handshake deadline passes, or the server stops.
func (s *LegacyServer) awaitPendingSlot(ctx context.Context, conn net.Conn, deadline time.Time, releaseOrigin func()) {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	acquired := false
	select {
	case s.pendingSem <- struct{}{}:
		acquired = true
	case <-timer.C:
	case <-ctx.Done():
	}
	s.dequeueInbound(conn)
	if acquired && time.Now().Before(deadline) {
		s.runInboundHandshake(ctx, conn, deadline, releaseOrigin)
		return
	}
	if acquired {
		<-s.pendingSem
	}
	releaseOrigin()
	_ = conn.Close()
}

// runInboundHandshake runs setupConn on a connection that holds a pending slot
// and an origin reservation, releasing both once the peer is admitted or the
// handshake fails.
func (s *LegacyServer) runInboundHandshake(ctx context.Context, conn net.Conn, deadline time.Time, releaseOrigin func()) {
	var once sync.Once
	release := func() {
		once.Do(func() {
			<-s.pendingSem
			releaseOrigin()
		})
	}
	defer release()
	_ = s.setupConn(ctx, conn, p2p.NodeID{}, true, deadline, release)
}

// enqueueInbound registers conn as waiting for a pending slot, so Stop closes
// it. It fails when the queue is full or the server is stopping.
func (s *LegacyServer) enqueueInbound(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || len(s.queued) >= s.maxQueued {
		return false
	}
	s.queued[conn] = struct{}{}
	return true
}

func (s *LegacyServer) dequeueInbound(conn net.Conn) {
	s.mu.Lock()
	delete(s.queued, conn)
	s.mu.Unlock()
}

// pendingOriginKey returns the key that inbound handshake concurrency is
// limited by: the IPv4 address, or the /64 prefix for IPv6 (a single host
// usually controls a whole /64). counted is false only for loopback sources,
// unless EnforceLoopbackIPCap is set. Addresses without an IP share one key.
func (s *LegacyServer) pendingOriginKey(addr net.Addr) (key string, counted bool) {
	ip := extractRemoteIP(addr)
	if ip == nil {
		return unknownPendingOrigin, true
	}
	if !s.cfg.EnforceLoopbackIPCap && isPendingExemptIP(ip) {
		return "", false
	}
	if ip.To4() == nil {
		return ip.Mask(net.CIDRMask(64, 128)).String() + "/64", true
	}
	return ip.String(), true
}

func (s *LegacyServer) reservePendingOrigin(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pendingByIP[key] >= s.maxPendingPerIP {
		return false
	}
	s.pendingByIP[key]++
	return true
}

func (s *LegacyServer) releasePendingOrigin(key string, counted bool) {
	if !counted {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pendingByIP[key] <= 1 {
		delete(s.pendingByIP, key)
		return
	}
	s.pendingByIP[key]--
}

func (s *LegacyServer) localProtoHandshake() p2p.ProtoHandshake {
	var port uint64
	if ln := s.listener; ln != nil {
		if ta, ok := ln.Addr().(*net.TCPAddr); ok {
			port = uint64(ta.Port)
		}
	}
	return p2p.ProtoHandshake{
		Version:    p2p.BaseProtocolVersion,
		Name:       s.cfg.Name,
		Caps:       s.caps,
		ListenPort: port,
		ID:         s.selfID,
	}
}

func (s *LegacyServer) matchProtocols(remoteCaps []p2p.Cap) []p2p.Protocol {
	if len(s.cfg.Protocols) == 0 {
		return nil
	}
	var matched []p2p.Protocol
	for _, proto := range s.cfg.Protocols {
		for _, rc := range remoteCaps {
			if proto.Name == rc.Name && proto.Version == rc.Version {
				matched = append(matched, proto)
				break
			}
		}
	}
	return matched
}

// setupConn runs the encryption and base protocol handshakes under the one
// shared hsDeadline (HandshakeTimeout after Accept for inbound, after the dial
// for outbound) and, on success, registers and runs the peer until it
// disconnects. onAdmitted (may be nil) is invoked once the peer has been
// admitted, so the caller can release its pending-handshake slot instead of
// holding it for the lifetime of the session.
func (s *LegacyServer) setupConn(ctx context.Context, conn net.Conn, dialTarget p2p.NodeID, inbound bool, hsDeadline time.Time, onAdmitted func()) bool {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		_ = conn.Close()
		return false
	}
	s.handshaking[conn] = struct{}{}
	s.mu.Unlock()
	untrackHandshake := func() {
		s.mu.Lock()
		delete(s.handshaking, conn)
		s.mu.Unlock()
	}
	defer untrackHandshake()

	// One total deadline for the encryption handshake AND the base protocol
	// handshake (go-zenon handshakeTimeout parity); lifted by SetHandshakeComplete.
	var (
		rc  *RLPxConn
		err error
	)
	if inbound {
		rc, err = doEncHandshakeServer(conn, s.cfg.Key, hsDeadline)
	} else {
		rc, err = doEncHandshakeClient(conn, s.cfg.Key, dialTarget, hsDeadline)
	}
	if err != nil {
		_ = conn.Close()
		return false
	}

	// Base P2P handshake (0x00) while pre-handshake frame cap (2,057B) is enforced.
	ourHS := s.localProtoHandshake()
	hsErrCh := make(chan error, 1)
	if !s.tg.Go(func(context.Context) {
		hsErrCh <- rc.WriteMsg(p2p.Msg{
			Code:    p2p.HandshakeMsgCode,
			Payload: p2p.EncodeProtoHandshake(ourHS),
		})
	}) {
		_ = rc.Close()
		return false
	}
	firstMsg, readErr := rc.ReadMsg()
	writeErr := <-hsErrCh
	if readErr != nil || writeErr != nil {
		_ = rc.Close()
		return false
	}
	if firstMsg.Code == p2p.DiscMsgCode {
		_ = rc.Close()
		return false
	}
	if firstMsg.Code != p2p.HandshakeMsgCode {
		_ = rc.WriteDisc(p2p.DiscProtocolError, discWriteTimeout)
		_ = rc.Close()
		return false
	}
	remoteHS, err := p2p.DecodeProtoHandshake(firstMsg.Payload)
	if err != nil {
		_ = rc.WriteDisc(p2p.DiscProtocolError, discWriteTimeout)
		_ = rc.Close()
		return false
	}

	// Check peer identity, version, caps, and limits before lifting pre-handshake cap.
	if remoteHS.Version != p2p.BaseProtocolVersion {
		_ = rc.WriteDisc(p2p.DiscIncompatibleVersion, discWriteTimeout)
		_ = rc.Close()
		return false
	}
	if remoteHS.ID != rc.RemoteID() {
		_ = rc.WriteDisc(p2p.DiscUnexpectedIdentity, discWriteTimeout)
		_ = rc.Close()
		return false
	}
	if remoteHS.ID == s.selfID {
		_ = rc.WriteDisc(p2p.DiscSelf, discWriteTimeout)
		_ = rc.Close()
		return false
	}

	matched := s.matchProtocols(remoteHS.Caps)
	if len(s.cfg.Protocols) > 0 && len(matched) == 0 {
		_ = rc.WriteDisc(p2p.DiscUselessPeer, discWriteTimeout)
		_ = rc.Close()
		return false
	}

	remoteIP := extractRemoteIP(conn.RemoteAddr())
	countedIP := inbound && remoteIP != nil && (s.cfg.EnforceLoopbackIPCap || !isLegacyExemptIP(remoteIP))
	var ipKey string
	if countedIP {
		ipKey = remoteIP.String()
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		_ = rc.WriteDisc(p2p.DiscQuitting, discWriteTimeout)
		_ = rc.Close()
		return false
	}
	if _, exists := s.peers[remoteHS.ID]; exists {
		s.mu.Unlock()
		_ = rc.WriteDisc(p2p.DiscAlreadyConnected, discWriteTimeout)
		_ = rc.Close()
		return false
	}
	if len(s.peers) >= s.cfg.MaxPeers {
		s.mu.Unlock()
		_ = rc.WriteDisc(p2p.DiscTooManyPeers, discWriteTimeout)
		_ = rc.Close()
		return false
	}
	if inbound {
		if s.inboundCount >= s.maxInbound {
			s.mu.Unlock()
			_ = rc.WriteDisc(p2p.DiscTooManyPeers, discWriteTimeout)
			_ = rc.Close()
			return false
		}
		if countedIP && s.inboundIPCounts[ipKey] >= s.cfg.MaxInboundPerIP {
			s.mu.Unlock()
			_ = rc.WriteDisc(p2p.DiscTooManyPeers, discWriteTimeout)
			_ = rc.Close()
			return false
		}
		s.inboundCount++
		if countedIP {
			s.inboundIPCounts[ipKey]++
		}
	}
	// Every admission check has passed. Only now create the peer: its TaskGroup
	// is a child context of ctx, and a rejected peer would otherwise stay
	// registered on the server's context until shutdown.
	peer := newLegacyPeer(ctx, rc, remoteHS, conn.RemoteAddr().String(), inbound, matched)
	// Handshake & checkPeer succeeded: lift 2,057B frame cap to 10,485,769B!
	rc.SetHandshakeComplete()
	delete(s.handshaking, conn)
	delete(s.dialing, remoteHS.ID)
	if !inbound && !dialTarget.IsZero() {
		delete(s.dialing, dialTarget)
	}
	s.recordDialAdmittedLocked(remoteHS.ID)
	s.peers[remoteHS.ID] = peer
	s.recordRecentPeerLocked(peer.info(), s.clock.Now())
	s.peerWG.Add(1)
	s.mu.Unlock()
	if onAdmitted != nil {
		onAdmitted()
	}

	defer func() {
		s.mu.Lock()
		if cur, ok := s.peers[remoteHS.ID]; ok && cur == peer {
			delete(s.peers, remoteHS.ID)
			if inbound && s.inboundCount > 0 {
				s.inboundCount--
			}
			if countedIP && s.inboundIPCounts[ipKey] > 0 {
				s.inboundIPCounts[ipKey]--
				if s.inboundIPCounts[ipKey] == 0 {
					delete(s.inboundIPCounts, ipKey)
				}
			}
		}
		badDisc := isBadLegacyDiscReason(p2p.DiscReason(peer.discReason.Load()))
		if badDisc {
			delete(s.recentPeers, remoteHS.ID)
		} else {
			s.recordRecentPeerLocked(peer.info(), s.clock.Now())
		}
		if !s.stopped && badDisc {
			s.recordDialFailureLocked(remoteHS.ID, s.clock.Now())
		}
		s.mu.Unlock()
		s.peerWG.Done()
	}()

	peer.run()
	return true
}

type legacyPeer struct {
	rc         *RLPxConn
	id         p2p.NodeID
	name       string
	remoteAddr string
	listenPort uint16
	inbound    bool
	caps       []p2p.Cap
	protocols  []p2p.Protocol

	tg      *common.TaskGroup
	writeCh chan p2p.Msg
	readCh  chan p2p.Msg
	// readBudget bounds the payload bytes in readCh plus the frame readLoop is
	// reading. readLoop acquires before every socket read, and ReadMsg and
	// drainReadQueue release each message's payload length when they dequeue it.
	readBudget *readByteBudget
	discOnce   sync.Once
	discReason atomic.Uint32
}

func newLegacyPeer(
	parent context.Context,
	rc *RLPxConn,
	hs p2p.ProtoHandshake,
	remoteAddr string,
	inbound bool,
	protocols []p2p.Protocol,
) *legacyPeer {
	var lp uint16
	if hs.ListenPort <= 0xffff {
		lp = uint16(hs.ListenPort)
	}
	p := &legacyPeer{
		rc:         rc,
		id:         hs.ID,
		name:       hs.Name,
		remoteAddr: remoteAddr,
		listenPort: lp,
		inbound:    inbound,
		caps:       append([]p2p.Cap(nil), hs.Caps...),
		protocols:  protocols,
		tg:         common.NewTaskGroup(parent),
		writeCh:    make(chan p2p.Msg, peerWriteQueueSize),
		readCh:     make(chan p2p.Msg, peerReadQueueSize),
		readBudget: newReadByteBudget(peerReadQueueBytes),
	}
	p.discReason.Store(uint32(p2p.DiscRequested))
	return p
}

func (p *legacyPeer) ID() p2p.NodeID     { return p.id }
func (p *legacyPeer) Name() string       { return p.name }
func (p *legacyPeer) RemoteAddr() string { return p.remoteAddr }
func (p *legacyPeer) Inbound() bool      { return p.inbound }
func (p *legacyPeer) Legacy() bool       { return true }

func (p *legacyPeer) info() p2p.PeerInfo {
	return p2p.PeerInfo{
		ID:         p.id,
		Name:       p.name,
		RemoteAddr: p.remoteAddr,
		ListenPort: p.listenPort,
		Inbound:    p.inbound,
		Caps:       append([]p2p.Cap(nil), p.caps...),
	}
}

func (p *legacyPeer) Disconnect(reason p2p.DiscReason) {
	p.discOnce.Do(func() {
		p.discReason.Store(uint32(reason))
		p.tg.Cancel()
		// Non-blocking best-effort disconnect frame: skips if writeLoop is already blocked
		// holding writeMu so Disconnect/Stop never stalls behind a 20s socket write.
		p.rc.TryWriteDisc(reason, discWriteTimeout)
		_ = p.rc.Close()
	})
}

func (p *legacyPeer) WriteMsg(msg p2p.Msg) error {
	if uint64(len(msg.Payload)) > uint64(p2p.MaxMsgSize) {
		return p2p.ErrMsgTooLarge
	}
	select {
	case p.writeCh <- msg:
		return nil
	case <-p.tg.Context().Done():
		return p2p.ErrServerStopped
	}
}

func (p *legacyPeer) ReadMsg() (p2p.Msg, error) {
	select {
	case msg := <-p.readCh:
		p.readBudget.release(uint64(len(msg.Payload)))
		return msg, nil
	case <-p.tg.Context().Done():
		return p2p.Msg{}, p2p.ErrServerStopped
	}
}

// drainReadQueue discards every message still queued in readCh and refunds its
// bytes, so a closed peer holds no payloads and its budget returns to zero.
func (p *legacyPeer) drainReadQueue() {
	for {
		select {
		case msg := <-p.readCh:
			p.readBudget.release(uint64(len(msg.Payload)))
		default:
			return
		}
	}
}

func (p *legacyPeer) run() {
	p.tg.Go(p.readLoop)
	p.tg.Go(p.writeLoop)
	p.tg.Go(p.pingLoop)

	for _, proto := range p.protocols {
		pr := proto
		if pr.Run == nil {
			continue
		}
		p.tg.Go(func(context.Context) {
			err := pr.Run(p, p)
			reason := p2p.DiscSubprotocolError
			var dr p2p.DiscReason
			if err == nil {
				reason = p2p.DiscRequested
			} else if errors.As(err, &dr) {
				reason = dr
			}
			p.Disconnect(reason)
		})
	}

	<-p.tg.Context().Done()
	_ = p.rc.Close()
	p.tg.Stop()
	// Every readLoop and protocol goroutine has exited; drop what is still queued.
	p.drainReadQueue()
}

// readLoop reads RLPx frames and queues subprotocol messages for ReadMsg.
//
// Before each socket read it reserves legacyReadReservation bytes from
// readBudget. When consumers fall behind and the queue is too full to take
// another max-size frame, readLoop stops reading and TCP flow control pushes
// back on the remote sender (LUP-171), as upstream's unbuffered handoff does.
// After the read, readLoop keeps only the payload length of a queued message
// and refunds the rest. ReadMsg refunds the payload length on dequeue.
func (p *legacyPeer) readLoop(ctx context.Context) {
	// held is the part of readBudget this loop owns and must refund on exit.
	var held uint64
	defer func() { p.readBudget.release(held) }()

	for {
		if err := p.readBudget.acquire(ctx, legacyReadReservation); err != nil {
			return
		}
		held = legacyReadReservation

		msg, err := p.rc.ReadMsg()
		if err != nil {
			p.Disconnect(p2p.DiscNetworkError)
			return
		}
		size := uint64(len(msg.Payload))
		if size > held {
			// Unreachable: RLPxConn.ReadMsg rejects payloads above p2p.MaxMsgSize.
			p.Disconnect(p2p.DiscProtocolError)
			return
		}
		// Only subprotocol messages are queued. Control messages are handled
		// inline, so their whole reservation is refunded now.
		var keep uint64
		if msg.Code >= p2p.BaseProtocolLength {
			keep = size
		}
		p.readBudget.release(held - keep)
		held = keep

		switch msg.Code {
		case p2p.DiscMsgCode:
			reason, _ := p2p.DecodeDiscReason(msg.Payload)
			p.discOnce.Do(func() {
				p.discReason.Store(uint32(reason))
				p.tg.Cancel()
				_ = p.rc.Close()
			})
			return
		case p2p.PingMsgCode:
			select {
			case p.writeCh <- p2p.Msg{Code: p2p.PongMsgCode, Payload: p2p.EmptyListRLP}:
			case <-ctx.Done():
				return
			}
		case p2p.PongMsgCode:
			// Pong received; keepalive verified.
		default:
			if msg.Code < p2p.BaseProtocolLength {
				p.Disconnect(p2p.DiscProtocolError)
				return
			}
			select {
			case p.readCh <- msg:
				// The queued message's bytes now belong to ReadMsg or drainReadQueue.
				held = 0
			case <-ctx.Done():
				return
			}
		}
	}
}

func (p *legacyPeer) writeLoop(ctx context.Context) {
	for {
		select {
		case msg := <-p.writeCh:
			if err := p.rc.WriteMsg(msg); err != nil {
				p.Disconnect(p2p.DiscNetworkError)
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func (p *legacyPeer) pingLoop(ctx context.Context) {
	ticker := time.NewTicker(RLPxPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			select {
			case p.writeCh <- p2p.Msg{Code: p2p.PingMsgCode, Payload: p2p.EmptyListRLP}:
			case <-ctx.Done():
				return
			}
		case <-ctx.Done():
			return
		}
	}
}
