package libp2p

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	golibp2p "github.com/libp2p/go-libp2p"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	lp2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/event"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	lp2pproto "github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/core/sec"
	"github.com/libp2p/go-libp2p/p2p/host/eventbus"
	"github.com/libp2p/go-libp2p/p2p/muxer/yamux"
	"github.com/libp2p/go-libp2p/p2p/net/connmgr"
	"github.com/libp2p/go-libp2p/p2p/net/swarm"
	"github.com/libp2p/go-libp2p/p2p/protocol/identify"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

// Modern libp2p Zenon transport protocol identifiers and limits (spec/08 §1.3, OWNERSHIP.tsv line 13).
const (
	EthStreamProtocolID lp2pproto.ID = "/znn/eth/1"
	// TieBreakProtocolID is a marker protocol (never spoken): advertising it via
	// libp2p Identify tells remote peers that this node resolves simultaneous
	// dials using the deterministic NodeID tie-breaker. Peers without it (such as
	// reference go-zenon or older builds) use first-wins semantics instead.
	TieBreakProtocolID lp2pproto.ID = "/znn/eth/1/tiebreak"
	DHTProtocolPrefix  lp2pproto.ID = "/znn" // -> /znn/kad/1.0.0
	DHTBucketSize                   = 16
	PeerProtectionTag               = "zenon-peer"

	HandshakePayloadCap  uint32 = 2057
	InitialStreamBufSize        = 64 * 1024

	StreamReadTimeout             = 30 * time.Second
	StreamWriteTimeout            = 20 * time.Second
	StreamPingInterval            = 15 * time.Second
	DefaultLibp2pDialLoopInterval = 5 * time.Second
	DialLoopJitter                = 0.20 // ±20% jitter so restarting peers do not stay phase-locked
	simultaneousDialWindow        = 5 * time.Second
	simultaneousOpenRetryLowDelay = 20 * time.Millisecond
	simultaneousOpenRetryHiDelay  = 750 * time.Millisecond
	identifyTieBreakWait          = 500 * time.Millisecond
	discWriteTimeout              = 200 * time.Millisecond
	maxTrackedPeerDialStates      = 2048

	// DefaultDialHintTTL bounds how long unverified cutover dial hints stay maintain-loop
	// candidates (LUP-179). A hint that has not produced a verified outbound connection
	// within this window is dropped; verified peers live on in PeerDB.
	DefaultDialHintTTL = 10 * time.Minute

	libp2pWriteQueueSize = 64
	libp2pReadQueueSize  = 64
)

var (
	ErrLegacyEnodeSkipped = errors.New("libp2p: legacy enode:// address is not supported by libp2p backend")
	ErrInvalidMultiaddr   = errors.New("libp2p: invalid multiaddr peer address")
	ErrStreamPayloadCap   = errors.New("libp2p: stream payload exceeds maximum size")
)

// Secp256k1PrivKeyToLibp2p converts Zenon's shared 32-byte secp256k1 PrivateKey
// into a go-libp2p Secp256k1 private key (producing an identity multihash peer.ID).
func Secp256k1PrivKeyToLibp2p(k *p2p.PrivateKey) (lp2pcrypto.PrivKey, error) {
	if k == nil {
		return nil, p2p.ErrInvalidPrivateKey
	}
	scalar := k.Bytes()
	defer clear(scalar[:])
	return lp2pcrypto.UnmarshalSecp256k1PrivateKey(scalar[:])
}

// NodeIDFromPeerID extracts the 64-byte uncompressed secp256k1 NodeID directly
// from a libp2p secp256k1 identity-multihash peer.ID (spec/08 §1.1, §1.3).
func NodeIDFromPeerID(pid peer.ID) (p2p.NodeID, error) {
	var id p2p.NodeID
	pub, err := pid.ExtractPublicKey()
	if err != nil {
		return id, fmt.Errorf("libp2p: extracting public key from peer ID %s: %w", pid, err)
	}
	if pub.Type() != lp2pcrypto.Secp256k1 {
		return id, fmt.Errorf("libp2p: unsupported peer key type %v (want Secp256k1)", pub.Type())
	}
	raw33, err := pub.Raw()
	if err != nil {
		return id, fmt.Errorf("libp2p: raw secp256k1 public key: %w", err)
	}
	pub65, err := crypto.DecompressPubkey(raw33)
	if err != nil {
		return id, fmt.Errorf("libp2p: decompressing peer secp256k1 pubkey: %w", err)
	}
	copy(id[:], pub65[1:65])
	return id, nil
}

// PeerIDFromNodeID derives the libp2p secp256k1 identity-multihash peer.ID
// corresponding to a 64-byte uncompressed secp256k1 Zenon NodeID.
func PeerIDFromNodeID(id p2p.NodeID) (peer.ID, error) {
	comp33, err := id.Compressed33()
	if err != nil {
		return "", fmt.Errorf("libp2p: compressing node ID: %w", err)
	}
	pub, err := lp2pcrypto.UnmarshalSecp256k1PublicKey(comp33[:])
	if err != nil {
		return "", fmt.Errorf("libp2p: unmarshaling secp256k1 pubkey: %w", err)
	}
	pid, err := peer.IDFromPublicKey(pub)
	if err != nil {
		return "", fmt.Errorf("libp2p: deriving peer ID: %w", err)
	}
	return pid, nil
}

// WriteStreamFrame writes one /znn/eth/1 frame:
// be_u32(msgCode) || be_u32(payloadLen <= maxCap) || raw_RLP (spec/08 §1.3).
func WriteStreamFrame(w io.Writer, msg p2p.Msg, maxCap uint32) error {
	if msg.Code > 0xffffffff {
		return fmt.Errorf("libp2p: message code %d overflows uint32", msg.Code)
	}
	plen := uint64(len(msg.Payload))
	if plen > uint64(maxCap) || plen > uint64(p2p.MaxMsgSize) {
		return fmt.Errorf("%w: %d > %d", ErrStreamPayloadCap, plen, maxCap)
	}
	// Coalesce header + small payload (e.g. Disc, Ping/Pong, Handshake, GetBlocks)
	// into a single Write call so control frames are delivered atomically in one
	// Yamux/Noise frame without splitting header and body across writes.
	if len(msg.Payload) <= 4096 {
		var stackBuf [8 + 4096]byte
		n := 8 + len(msg.Payload)
		binary.BigEndian.PutUint32(stackBuf[0:4], uint32(msg.Code))
		binary.BigEndian.PutUint32(stackBuf[4:8], uint32(plen))
		copy(stackBuf[8:n], msg.Payload)
		if _, err := w.Write(stackBuf[:n]); err != nil {
			return err
		}
		return nil
	}
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(msg.Code))
	binary.BigEndian.PutUint32(hdr[4:8], uint32(plen))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(msg.Payload) > 0 {
		if _, err := w.Write(msg.Payload); err != nil {
			return err
		}
	}
	return nil
}

func readStreamFullDoubling(r io.Reader, n int) ([]byte, error) {
	if n == 0 {
		return nil, nil
	}
	initCap := n
	if initCap > InitialStreamBufSize {
		initCap = InitialStreamBufSize
	}
	buf := make([]byte, 0, initCap)
	var chunk [InitialStreamBufSize]byte
	for len(buf) < n {
		want := n - len(buf)
		if want > len(chunk) {
			want = len(chunk)
		}
		got, err := r.Read(chunk[:want])
		if got > 0 {
			if cap(buf) < len(buf)+got {
				nextCap := cap(buf) * 2
				if nextCap < len(buf)+got {
					nextCap = len(buf) + got
				}
				if nextCap > n {
					nextCap = n
				}
				grown := make([]byte, len(buf), nextCap)
				copy(grown, buf)
				buf = grown
			}
			buf = append(buf, chunk[:got]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) == n {
				break
			}
			return nil, err
		}
	}
	return buf, nil
}

// ReadStreamFrame reads one /znn/eth/1 frame enforcing maxCap before allocation.
func ReadStreamFrame(r io.Reader, maxCap uint32) (p2p.Msg, error) {
	code, plen, err := readStreamFrameHeader(r, maxCap)
	if err != nil {
		return p2p.Msg{}, err
	}
	return readStreamFramePayload(r, code, plen)
}

// readStreamFrameHeader reads the 8-byte /znn/eth/1 frame header and rejects a
// payload length over maxCap or p2p.MaxMsgSize before anything is allocated.
func readStreamFrameHeader(r io.Reader, maxCap uint32) (code, plen uint32, err error) {
	var hdr [8]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, err
	}
	code = binary.BigEndian.Uint32(hdr[0:4])
	plen = binary.BigEndian.Uint32(hdr[4:8])
	if plen > maxCap || plen > p2p.MaxMsgSize {
		return 0, 0, fmt.Errorf("%w: %d > %d", ErrStreamPayloadCap, plen, maxCap)
	}
	return code, plen, nil
}

// readStreamFramePayload reads exactly plen payload bytes following a header
// already validated by readStreamFrameHeader.
func readStreamFramePayload(r io.Reader, code, plen uint32) (p2p.Msg, error) {
	payload, err := readStreamFullDoubling(r, int(plen))
	if err != nil {
		return p2p.Msg{}, err
	}
	return p2p.Msg{
		Code:       uint64(code),
		Size:       plen,
		Payload:    payload,
		ReceivedAt: time.Now().UTC(),
	}, nil
}

func listenAddrToMultiaddr(listenAddr string) (string, error) {
	if strings.HasPrefix(listenAddr, "/") {
		return listenAddr, nil
	}
	hostStr, portStr, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", fmt.Errorf("libp2p: invalid listen address %q: %w", listenAddr, err)
	}
	if _, err := strconv.ParseUint(portStr, 10, 16); err != nil {
		return "", fmt.Errorf("libp2p: invalid listen port %q: %w", portStr, err)
	}
	if hostStr == "" {
		hostStr = p2p.DefaultListenHost
	}
	ip := net.ParseIP(hostStr)
	if ip == nil {
		return "", fmt.Errorf("libp2p: listen host %q must be a literal IP", hostStr)
	}
	if ip4 := ip.To4(); ip4 != nil {
		return fmt.Sprintf("/ip4/%s/tcp/%s", ip4.String(), portStr), nil
	}
	return fmt.Sprintf("/ip6/%s/tcp/%s", ip.String(), portStr), nil
}

type peerDialState struct {
	failCount  int
	nextDialAt time.Time
}

// ServerConfig configures a Modern Libp2pServer (spec/08 §1.3).
type ServerConfig struct {
	Key        *p2p.PrivateKey
	Name       string
	ListenAddr string
	Protocols  []p2p.Protocol
	// BootstrapPeers are operator-configured libp2p multiaddrs. Their peer IDs are
	// trusted and permanently exempt from the inbound per-origin cap.
	BootstrapPeers []string
	// DialHints are untrusted libp2p multiaddrs (e.g. legacy peers migrated at
	// Libp2pSpork cutover). Their peer IDs are NOT added to the bootstrap exemption
	// set, so inbound connections from them remain subject to maxInboundPerOrigin
	// (LUP-179). Addresses are merged per peer ID with BootstrapPeers, so a hint can
	// supply the live endpoint of a configured peer whose configured address is stale.
	// Up to the outbound target are dialed at Start; the maintain loop retries the
	// rest, sharing its budget with PeerDB seeds, until DialHintTTL expires or a
	// handshake over a connection this node dialled verifies the peer. Hints are
	// never DHT bootstrap peers.
	DialHints []string
	// DialHintTTL bounds how long DialHints remain retry candidates
	// (DefaultDialHintTTL when <= 0).
	DialHintTTL              time.Duration
	MinConnectedPeers        int
	MaxPeers                 int
	DialLoopInterval         time.Duration
	NATPortMap               bool
	PeerDBEngine             storage.KVEngine
	PeerDBMaxRecords         int
	DisableDHT               bool
	EnforceLoopbackOriginCap bool // Testing toggle: apply per-origin cap even to loopback peers
	Clock                    common.Clock
	Logger                   common.Logger
}

// Libp2pServer implements p2p.Server over go-libp2p (TCP + Noise XX + Yamux + Kademlia DHT + /znn/eth/1).
type Libp2pServer struct {
	cfg                 ServerConfig
	selfID              p2p.NodeID
	caps                []p2p.Cap
	clock               common.Clock
	logger              common.Logger
	maxInbound          int
	maxInboundPerOrigin int
	inboundSem          chan struct{}

	mu                   sync.RWMutex
	host                 host.Host
	kdht                 *dht.IpfsDHT
	peerDB               *PeerDB
	bootstrapInfos       []peer.AddrInfo
	bootstrapIDs         map[peer.ID]struct{}
	dialHints            []dialHint
	peers                map[p2p.NodeID]*libp2pPeer
	inFlightHandshakes   map[peer.ID]struct{}
	outboundHandshaking  map[p2p.NodeID]int
	inFlightOriginCounts map[string]int
	originCounts         map[string]int
	dialingPeers         map[peer.ID]struct{}
	dialCooldowns        map[peer.ID]peerDialState
	started              bool
	stopped              bool
	tg                   *common.TaskGroup
	peerWG               sync.WaitGroup

	// maintMu serializes maintainPeersOnce and guards seedQueue. Lock order:
	// maintMu, then mu; and maintMu, then PeerDB.seedMu, then PeerDB.mu.
	// Nothing acquires maintMu while holding mu.
	maintMu sync.Mutex
	// seedQueue holds the PeerDB seeds from the latest PeerDB.Seeds batch
	// that maintainPeersOnce has not examined yet, in Seeds order. Each tick
	// resumes here and refills from Seeds only when the queue is empty, so a
	// tick that needs one dial does not discard the rest of the batch while
	// the PeerDB rotation moves past it. Cleared on Stop.
	seedQueue []peer.ID
}

// NewServer constructs a Libp2pServer ready to Start.
func NewServer(cfg ServerConfig) (*Libp2pServer, error) {
	if cfg.Key == nil {
		return nil, p2p.ErrInvalidPrivateKey
	}
	if cfg.Name == "" {
		cfg.Name = p2p.DefaultNodeName
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = fmt.Sprintf("%s:%d", p2p.DefaultListenHost, p2p.DefaultListenPort)
	}
	if cfg.MaxPeers <= 0 {
		cfg.MaxPeers = p2p.DefaultMaxPeers
	}
	if cfg.MinConnectedPeers <= 0 {
		cfg.MinConnectedPeers = p2p.DefaultMinConnectedPeers
	}
	if cfg.DialLoopInterval <= 0 {
		cfg.DialLoopInterval = DefaultLibp2pDialLoopInterval
	}
	if cfg.DialHintTTL <= 0 {
		cfg.DialHintTTL = DefaultDialHintTTL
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

	maxIn := MaxInbound(cfg.MinConnectedPeers, cfg.MaxPeers)
	if maxIn < 1 {
		maxIn = 1
	}
	maxPerOrigin := MaxInboundPerOrigin(maxIn)

	return &Libp2pServer{
		cfg:                  cfg,
		selfID:               cfg.Key.NodeID(),
		caps:                 caps,
		clock:                clock,
		logger:               cfg.Logger,
		maxInbound:           maxIn,
		maxInboundPerOrigin:  maxPerOrigin,
		inboundSem:           make(chan struct{}, maxIn),
		bootstrapIDs:         make(map[peer.ID]struct{}),
		peers:                make(map[p2p.NodeID]*libp2pPeer),
		inFlightHandshakes:   make(map[peer.ID]struct{}),
		outboundHandshaking:  make(map[p2p.NodeID]int),
		inFlightOriginCounts: make(map[string]int),
		originCounts:         make(map[string]int),
		dialingPeers:         make(map[peer.ID]struct{}),
		dialCooldowns:        make(map[peer.ID]peerDialState),
	}, nil
}

// Start creates the libp2p Host (TCP + Noise XX + Yamux), starts Kademlia Server DHT
// (/znn/kad/1.0.0), registers /znn/eth/1, and dials valid bootstrap peers and dial hints.
func (s *Libp2pServer) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return p2p.ErrServerRunning
	}
	if s.stopped {
		s.mu.Unlock()
		return p2p.ErrServerStopped
	}

	lp2pKey, err := Secp256k1PrivKeyToLibp2p(s.cfg.Key)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	listenMA, err := listenAddrToMultiaddr(s.cfg.ListenAddr)
	if err != nil {
		s.mu.Unlock()
		return err
	}

	lowWater := s.cfg.MaxPeers
	hiWater := s.cfg.MaxPeers + 32
	cm, err := connmgr.NewConnManager(lowWater, hiWater, connmgr.WithGracePeriod(30*time.Second))
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("libp2p: connmgr: %w", err)
	}

	opts := []golibp2p.Option{
		golibp2p.Identity(lp2pKey),
		golibp2p.ListenAddrStrings(listenMA),
		golibp2p.NoTransports,
		// Reuseport stays enabled: go-libp2p's observedaddrs manager only counts
		// external address observations from connections whose local address matches
		// a listen address, so dialing from ephemeral ports would prevent nodes
		// behind 1:1 NAT / port-forwarded routers from discovering their public
		// address. RFC 793 TCP simultaneous-open Noise XX collisions on a shared
		// listen port are resolved by the bounded NodeID-ordered retry in
		// dialAddrInfoClaimed.
		golibp2p.Transport(tcp.NewTCPTransport),
		golibp2p.Security(noise.ID, noise.New),
		golibp2p.Muxer("/yamux/1.0.0", yamux.DefaultTransport),
		golibp2p.ConnectionManager(cm),
		golibp2p.DisableRelay(),
	}
	if s.cfg.NATPortMap {
		opts = append(opts, golibp2p.NATPortMap())
	}

	h, err := golibp2p.New(opts...)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("libp2p: creating host: %w", err)
	}

	peerDB, err := NewPeerDB(PeerDBConfig{
		Engine:     s.cfg.PeerDBEngine,
		Clock:      s.clock,
		MaxRecords: s.cfg.PeerDBMaxRecords,
	})
	if err != nil {
		_ = h.Close()
		s.mu.Unlock()
		return err
	}

	// Parse bootstrap peers: legacy "enode://..." entries warn and skip without aborting boot!
	// Only these operator-configured identities join the per-origin exemption set.
	bootstrapInfos := mergeAddrInfosByID(s.parsePeerAddrList(s.cfg.BootstrapPeers, h.ID(), "bootstrap"))
	for _, ai := range bootstrapInfos {
		s.bootstrapIDs[ai.ID] = struct{}{}
	}
	// Dial hints are dialed but never granted the exemption. Keep at most MaxPeers of
	// them (the switcher lists connected legacy peers first): more could never be
	// connected at once.
	hintInfos := mergeAddrInfosByID(s.parsePeerAddrList(s.cfg.DialHints, h.ID(), "dial hint"))
	if len(hintInfos) > s.cfg.MaxPeers {
		if s.logger != nil {
			s.logger.Warn("libp2p: truncating dial hints", "hints", len(hintInfos), "kept", s.cfg.MaxPeers)
		}
		hintInfos = hintInfos[:s.cfg.MaxPeers]
	}
	hintExpiry := s.clock.Now().Add(s.cfg.DialHintTTL)
	dialHints := make([]dialHint, 0, len(hintInfos))
	for _, ai := range hintInfos {
		dialHints = append(dialHints, dialHint{info: ai, expiresAt: hintExpiry})
	}

	var kdht *dht.IpfsDHT
	if !s.cfg.DisableDHT {
		dhtOpts := []dht.Option{
			dht.ProtocolPrefix(DHTProtocolPrefix),
			dht.Mode(dht.ModeServer),
			dht.BucketSize(DHTBucketSize),
			dht.DisableProviders(),
			dht.DisableValues(),
		}
		// Only operator-configured peers are durable DHT bootstrap/recovery contacts.
		// Cutover dial hints reach the routing table only through the connections they
		// actually make, so dead hints cannot crowd out seeders when it runs empty.
		if len(bootstrapInfos) > 0 {
			dhtOpts = append(dhtOpts, dht.BootstrapPeers(bootstrapInfos...))
		}
		kdht, err = dht.New(h, dhtOpts...)
		if err != nil {
			_ = peerDB.Close()
			_ = h.Close()
			s.mu.Unlock()
			return fmt.Errorf("libp2p: creating Kademlia DHT: %w", err)
		}
	}

	s.host = h
	s.kdht = kdht
	s.peerDB = peerDB
	s.bootstrapInfos = bootstrapInfos
	s.dialHints = dialHints
	s.started = true
	s.tg = common.NewTaskGroup(ctx)
	s.mu.Unlock()

	// Register TieBreakProtocolID before EthStreamProtocolID so go-libp2p
	// Identify can never snapshot EthStreamProtocolID without TieBreakProtocolID
	// during host startup.
	h.SetStreamHandler(TieBreakProtocolID, func(st network.Stream) { _ = st.Reset() })
	h.SetStreamHandler(EthStreamProtocolID, s.handleInboundStream)

	if kdht != nil {
		s.tg.Go(func(bctx context.Context) {
			_ = kdht.Bootstrap(bctx)
		})
	}

	// One dial per peer ID: a configured peer's targets carry any hint addresses for the
	// same identity, so a stale configured endpoint cannot claim the per-ID dial slot and
	// hide the live one (LUP-179).
	bootTargets, hintOnly := bootstrapDialTargets(bootstrapInfos, hintInfos, peerDB)
	for _, ai := range bootTargets {
		s.dialAddrInfoAuto(ai)
	}
	// Dial live cutover hints immediately, bounded by the outbound target; the maintain
	// loop retries the rest within its shared budget until they expire.
	for _, ai := range hintOnly[:min(len(hintOnly), max(s.outboundTarget(), 1))] {
		s.dialAddrInfoAuto(ai)
	}

	// Dial persisted PeerDB seeds round-robin across origin groups.
	for _, seed := range peerDB.Seeds(s.cfg.MinConnectedPeers) {
		addrs := parseMultiaddrSlice(seed.Record.Addrs)
		if len(addrs) > 0 {
			s.dialAddrInfoAuto(peer.AddrInfo{ID: seed.ID, Addrs: addrs})
		}
	}

	s.tg.Go(s.maintainPeersLoop)

	return nil
}

// Stop disconnects all peers, unprotects streams, closes DHT & libp2p host, and joins all goroutines.
func (s *Libp2pServer) Stop() error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	h := s.host
	kdht := s.kdht
	peerDB := s.peerDB
	tg := s.tg
	activePeers := make([]*libp2pPeer, 0, len(s.peers))
	for _, p := range s.peers {
		activePeers = append(activePeers, p)
	}
	s.mu.Unlock()

	if h != nil {
		h.RemoveStreamHandler(EthStreamProtocolID)
		h.RemoveStreamHandler(TieBreakProtocolID)
	}
	for _, p := range activePeers {
		p.Disconnect(p2p.DiscQuitting)
	}
	if tg != nil {
		tg.Stop()
	}
	s.peerWG.Wait()
	if kdht != nil {
		_ = kdht.Close()
	}
	if h != nil {
		_ = h.Close()
	}
	if peerDB != nil {
		_ = peerDB.Close()
	}
	// tg.Stop joined maintainPeersLoop, so no tick runs after this point.
	s.maintMu.Lock()
	s.seedQueue = nil
	s.maintMu.Unlock()
	return nil
}

// SelfID returns this node's 64-byte secp256k1 NodeID.
func (s *Libp2pServer) SelfID() p2p.NodeID {
	return s.selfID
}

// PeerID returns the libp2p peer.ID (empty before Start).
func (s *Libp2pServer) PeerID() peer.ID {
	s.mu.RLock()
	h := s.host
	s.mu.RUnlock()
	if h == nil {
		return ""
	}
	return h.ID()
}

// Host returns the underlying go-libp2p Host (nil before Start).
func (s *Libp2pServer) Host() host.Host {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.host
}

// PeerDB returns the underlying PeerDB (nil before Start).
func (s *Libp2pServer) PeerDB() *PeerDB {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.peerDB
}

// ListenAddr returns the first bound TCP multiaddr (or host:port string) once started.
func (s *Libp2pServer) ListenAddr() string {
	s.mu.RLock()
	h := s.host
	s.mu.RUnlock()
	if h == nil {
		return ""
	}
	addrs := h.Addrs()
	if len(addrs) == 0 {
		return ""
	}
	return fmt.Sprintf("%s/p2p/%s", addrs[0].String(), h.ID().String())
}

// ListenMultiaddrs returns full /p2p/<id> multiaddr strings for every bound address.
func (s *Libp2pServer) ListenMultiaddrs() []string {
	s.mu.RLock()
	h := s.host
	s.mu.RUnlock()
	if h == nil {
		return nil
	}
	addrs := h.Addrs()
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, fmt.Sprintf("%s/p2p/%s", a.String(), h.ID().String()))
	}
	return out
}

// Peers returns a snapshot of connected peers.
func (s *Libp2pServer) Peers() []p2p.PeerInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]p2p.PeerInfo, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, p.info())
	}
	return out
}

// PeerCount returns the number of currently connected peers.
func (s *Libp2pServer) PeerCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.peers)
}

// AddPeer parses a libp2p multiaddr ("/ip4/.../tcp/.../p2p/<peerID>") and connects
// on /znn/eth/1. Legacy "enode://..." strings log a warning and return ErrLegacyEnodeSkipped.
func (s *Libp2pServer) AddPeer(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "enode://") {
		if s.logger != nil {
			s.logger.Warn("libp2p: ignoring legacy enode:// in AddPeer", "addr", trimmed)
		}
		return ErrLegacyEnodeSkipped
	}
	ai, err := peer.AddrInfoFromString(trimmed)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidMultiaddr, err)
	}
	s.mu.RLock()
	running := s.started && !s.stopped
	h := s.host
	tg := s.tg
	s.mu.RUnlock()
	if !running || h == nil {
		return p2p.ErrServerStopped
	}
	if ai.ID == h.ID() {
		return p2p.DiscSelf
	}
	tg.Go(func(ctx context.Context) {
		_ = s.dialAddrInfo(ctx, *ai)
	})
	return nil
}

// parsePeerAddrList parses "/.../p2p/<peerID>" multiaddr strings, warning on and
// skipping legacy "enode://" entries, invalid multiaddrs, and our own peer ID.
func (s *Libp2pServer) parsePeerAddrList(raws []string, self peer.ID, kind string) []peer.AddrInfo {
	var out []peer.AddrInfo
	for _, raw := range raws {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "enode://") {
			if s.logger != nil {
				s.logger.Warn("libp2p: skipping legacy enode "+kind+" entry", "addr", trimmed)
			}
			continue
		}
		ai, err := peer.AddrInfoFromString(trimmed)
		if err != nil {
			if s.logger != nil {
				s.logger.Warn("libp2p: ignoring invalid "+kind+" multiaddr", "addr", trimmed, "err", err)
			}
			continue
		}
		if ai.ID == self {
			continue
		}
		out = append(out, *ai)
	}
	return out
}

func parseMultiaddrSlice(rawAddrs []string) []ma.Multiaddr {
	if len(rawAddrs) == 0 {
		return nil
	}
	out := make([]ma.Multiaddr, 0, len(rawAddrs))
	for _, a := range rawAddrs {
		if parsed, err := ma.NewMultiaddr(a); err == nil {
			out = append(out, parsed)
		}
	}
	return out
}

func isBadPeerDiscReason(r p2p.DiscReason) bool {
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

func (s *Libp2pServer) recordPeerDialFailure(pid peer.ID) {
	if pid == "" {
		return
	}
	s.mu.RLock()
	peerDB := s.peerDB
	stopped := s.stopped
	s.mu.RUnlock()
	if stopped {
		return
	}
	dbFails := 0
	if peerDB != nil {
		if fc, err := peerDB.RecordDialFailure(pid); err == nil {
			dbFails = fc
		}
	}

	now := s.clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	st := s.dialCooldowns[pid]
	if len(s.dialCooldowns) >= maxTrackedPeerDialStates {
		if _, exists := s.dialCooldowns[pid]; !exists {
			for k, v := range s.dialCooldowns {
				if !now.Before(v.nextDialAt) {
					delete(s.dialCooldowns, k)
					break
				}
			}
			if len(s.dialCooldowns) >= maxTrackedPeerDialStates {
				for k := range s.dialCooldowns {
					delete(s.dialCooldowns, k)
					break
				}
			}
		}
	}
	st.failCount++
	if dbFails > st.failCount {
		st.failCount = dbFails
	}
	if st.failCount > PeerDBMaxFailCount {
		st.failCount = PeerDBMaxFailCount
	}
	st.nextDialAt = now.Add(RandomDialBackoff(st.failCount))
	s.dialCooldowns[pid] = st
}

func (s *Libp2pServer) dialAddrInfoAuto(ai peer.AddrInfo) bool {
	if ai.ID == "" || len(ai.Addrs) == 0 {
		return false
	}
	nodeID, err := NodeIDFromPeerID(ai.ID)
	if err != nil || nodeID == s.selfID {
		return false
	}
	now := s.clock.Now()

	s.mu.Lock()
	if !s.started || s.stopped || s.host == nil || ai.ID == s.host.ID() {
		s.mu.Unlock()
		return false
	}
	if _, connected := s.peers[nodeID]; connected {
		s.mu.Unlock()
		return false
	}
	if _, busy := s.dialingPeers[ai.ID]; busy {
		s.mu.Unlock()
		return false
	}
	if st, ok := s.dialCooldowns[ai.ID]; ok && now.Before(st.nextDialAt) {
		s.mu.Unlock()
		return false
	}
	claim := &dialClaim{id: ai.ID}
	s.dialingPeers[ai.ID] = struct{}{}
	tg := s.tg
	s.mu.Unlock()

	infoCopy := peer.AddrInfo{
		ID:    ai.ID,
		Addrs: append([]ma.Multiaddr(nil), ai.Addrs...),
	}
	if !tg.Go(func(dctx context.Context) {
		s.runClaimedDial(dctx, infoCopy, claim)
	}) {
		s.releaseDialClaim(claim)
		return false
	}
	return true
}

// dialClaim is the dialingPeers[id] marker that one dialAddrInfoAuto worker
// owns. Only that worker releases it: when the dialled peer is admitted (the
// dial is over even though the session is not) or when the worker exits,
// whichever comes first. Inbound admissions and AddPeer dials never touch it.
// released is guarded by s.mu, so the worker's exit cannot delete a marker
// that a newer dial claimed after this one was released at admission.
type dialClaim struct {
	id       peer.ID
	released bool
}

func (s *Libp2pServer) releaseDialClaimLocked(c *dialClaim) {
	if c == nil || c.released {
		return
	}
	c.released = true
	delete(s.dialingPeers, c.id)
}

func (s *Libp2pServer) releaseDialClaim(c *dialClaim) {
	s.mu.Lock()
	s.releaseDialClaimLocked(c)
	s.mu.Unlock()
}

// runClaimedDial dials ai on behalf of the dialAddrInfoAuto worker that owns
// claim, and releases the claim when the dial (and any admitted session) ends.
func (s *Libp2pServer) runClaimedDial(ctx context.Context, ai peer.AddrInfo, claim *dialClaim) {
	defer s.releaseDialClaim(claim)
	_ = s.dialAddrInfoClaimed(ctx, ai, claim)
}

// JitteredDialInterval applies symmetric jitter (±DialLoopJitter) to base for a
// unit sample in [-1, 1].
func JitteredDialInterval(base time.Duration, jitterUnit float64) time.Duration {
	if base <= 0 {
		return 0
	}
	if jitterUnit < -1 {
		jitterUnit = -1
	}
	if jitterUnit > 1 {
		jitterUnit = 1
	}
	d := time.Duration(math.Round(float64(base) * (1.0 + DialLoopJitter*jitterUnit)))
	if d < time.Millisecond {
		return time.Millisecond
	}
	return d
}

// RandomDialLoopInterval returns base with cryptographic ±20% jitter so peers
// started simultaneously do not stay phase-locked on a fixed redial cadence.
func RandomDialLoopInterval(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	var b [8]byte
	if _, err := crand.Read(b[:]); err != nil {
		return base
	}
	u := (float64(binary.BigEndian.Uint64(b[:]))/float64(math.MaxUint64))*2.0 - 1.0
	return JitteredDialInterval(base, u)
}

func (s *Libp2pServer) maintainPeersLoop(ctx context.Context) {
	timer := time.NewTimer(RandomDialLoopInterval(s.cfg.DialLoopInterval))
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.maintainPeersOnce(ctx)
			timer.Reset(RandomDialLoopInterval(s.cfg.DialLoopInterval))
		}
	}
}

func (s *Libp2pServer) maintainPeersOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	s.maintMu.Lock()
	defer s.maintMu.Unlock()

	now := s.clock.Now()
	s.mu.Lock()
	if s.stopped || s.host == nil {
		s.mu.Unlock()
		return
	}
	s.pruneDialHintsLocked(now)
	needed := s.outboundDeficitLocked()
	dialingCount := len(s.dialingPeers)
	h := s.host
	kdht := s.kdht
	peerDB := s.peerDB
	bootInfos := append([]peer.AddrInfo(nil), s.bootstrapInfos...)
	hintInfos := make([]peer.AddrInfo, 0, len(s.dialHints))
	for _, hint := range s.dialHints {
		hintInfos = append(hintInfos, hint.info)
	}
	s.mu.Unlock()

	if needed <= 0 {
		return
	}

	// Candidates are kept one per peer ID. A repeated ID adds its addresses to the
	// existing candidate rather than being dropped, so a stale address from one source
	// cannot hide a live one from another (LUP-179).
	cands := newDialCandidates(h.ID())
	bootTargets, hintOnly := bootstrapDialTargets(bootInfos, hintInfos, peerDB)
	var bootTier, hintTier []int
	for _, ai := range bootTargets {
		bootTier = cands.add(bootTier, ai)
	}
	for _, ai := range hintOnly {
		// Hint address first, then any PeerDB-verified addresses. PeerDB seeds are
		// drawn from seedQueue only as dial slots need them, so a hint's PeerDB
		// addresses are merged here rather than when its own seed comes up.
		ai.Addrs = appendUniqueAddrs(appendUniqueAddrs(nil, ai.Addrs...), peerDBAddrs(peerDB, ai.ID)...)
		hintTier = cands.add(hintTier, ai)
	}

	dialed := 0
	done := func() bool { return dialed >= needed }
	// dialNext dials the first eligible candidate of tier from *pos on, if any.
	dialNext := func(tier []int, pos *int) {
		for *pos < len(tier) {
			c := cands.infos[tier[*pos]]
			*pos++
			if s.dialAddrInfoAuto(c) {
				dialed++
				return
			}
		}
	}
	// dialNew dials ai if its peer ID is not a candidate yet this tick, and reports
	// whether a dial was scheduled. A repeated ID only adds ai's addresses to the
	// existing candidate, which is dialed in its own tier.
	dialNew := func(ai peer.AddrInfo) bool {
		tier := cands.add(nil, ai)
		if len(tier) == 0 || !s.dialAddrInfoAuto(cands.infos[tier[0]]) {
			return false
		}
		dialed++
		return true
	}

	var bootPos, hintPos int
	for !done() && bootPos < len(bootTier) {
		dialNext(bootTier, &bootPos)
	}
	// Unverified cutover hints share the remaining budget with origin-diverse PeerDB
	// seeds slot for slot (seed first), so dead hints cannot crowd PeerDB out. The
	// seeds come from seedQueue (LUP-174): every seed of a PeerDB.Seeds batch is
	// examined before the next batch is requested, and each seed dial hands the next
	// slot to a hint.
	if peerDB != nil && !done() {
		s.dialQueuedSeedsLocked(peerDB, max(s.outboundTarget()*2, 16), done, func(ai peer.AddrInfo) {
			if dialNew(ai) && !done() {
				dialNext(hintTier, &hintPos)
			}
		})
	}
	// No queued seed is left to dial this tick, so hints take the remaining slots.
	for !done() && hintPos < len(hintTier) {
		dialNext(hintTier, &hintPos)
	}
	// Then the DHT routing table and the peerstore.
	if kdht != nil && !done() {
		for _, pid := range kdht.RoutingTable().ListPeers() {
			if done() {
				break
			}
			dialNew(peer.AddrInfo{ID: pid, Addrs: h.Peerstore().Addrs(pid)})
		}
	}
	if !done() {
		for _, pid := range h.Peerstore().PeersWithAddrs() {
			if done() {
				break
			}
			dialNew(peer.AddrInfo{ID: pid, Addrs: h.Peerstore().Addrs(pid)})
		}
	}

	if kdht != nil && dialingCount+dialed < needed {
		kdht.RefreshRoutingTable()
	}
}

// dialQueuedSeedsLocked examines PeerDB seeds from s.seedQueue in order until
// done reports true. Each examined seed leaves the queue whether or not a dial
// was scheduled: a seed that is connected, already dialing, cooling down,
// seen earlier this tick, deleted from PeerDB or left without addresses is
// skipped. The queue is refilled with PeerDB.Seeds(batch) only when it is
// empty, at most once per call, so every seed in a batch is examined before
// the PeerDB rotation advances to the next batch, even when each tick needs a
// single dial. s.maintMu must be held.
func (s *Libp2pServer) dialQueuedSeedsLocked(peerDB *PeerDB, batch int, done func() bool, tryDial func(peer.AddrInfo)) {
	refilled := false
	for !done() {
		if len(s.seedQueue) == 0 {
			if refilled {
				return
			}
			refilled = true
			seeds := peerDB.Seeds(batch)
			if len(seeds) == 0 {
				return
			}
			queue := make([]peer.ID, len(seeds))
			for i, seed := range seeds {
				queue[i] = seed.ID
			}
			s.seedQueue = queue
		}
		id := s.seedQueue[0]
		s.seedQueue = s.seedQueue[1:]
		if len(s.seedQueue) == 0 {
			s.seedQueue = nil
		}
		// Use the current record: it may have been deleted or its
		// addresses updated since the batch was taken.
		rec, ok := peerDB.Get(id)
		if !ok {
			continue
		}
		if addrs := parseMultiaddrSlice(rec.Addrs); len(addrs) > 0 {
			tryDial(peer.AddrInfo{ID: id, Addrs: addrs})
		}
	}
}

// outboundTarget is the number of outbound peers the dial loops aim for.
func (s *Libp2pServer) outboundTarget() int {
	return min(s.cfg.MinConnectedPeers, s.cfg.MaxPeers)
}

// outboundDeficitLocked reports how many more outbound peers the maintain loop should
// dial (upstream go-zenon p2p/libp2p outboundDeficit): MinConnectedPeers minus the
// peers this node dialed, limited to the free slots. Inbound peers do not count, so a
// node whose slots were taken inbound keeps replacing peers it chose. s.mu must be held.
func (s *Libp2pServer) outboundDeficitLocked() int {
	outbound := 0
	for _, p := range s.peers {
		if !p.inbound {
			outbound++
		}
	}
	deficit := s.cfg.MinConnectedPeers - outbound
	if free := s.cfg.MaxPeers - len(s.peers); deficit > free {
		deficit = free
	}
	return max(deficit, 0)
}

// pruneDialHintsLocked drops cutover dial hints whose DialHintTTL has expired. s.mu
// must be held.
func (s *Libp2pServer) pruneDialHintsLocked(now time.Time) {
	kept := s.dialHints[:0]
	for _, hint := range s.dialHints {
		if now.Before(hint.expiresAt) {
			kept = append(kept, hint)
		}
	}
	clear(s.dialHints[len(kept):])
	s.dialHints = kept
}

// dropDialHintLocked forgets the cutover dial hint for pid once a handshake over a
// connection this node dialled has verified the peer (PeerDB now records its address).
// s.mu must be held.
func (s *Libp2pServer) dropDialHintLocked(pid peer.ID) {
	for i, hint := range s.dialHints {
		if hint.info.ID == pid {
			s.dialHints = append(s.dialHints[:i], s.dialHints[i+1:]...)
			return
		}
	}
}

// dialHint is an unverified cutover dial hint that stays a retry candidate until
// expiresAt.
type dialHint struct {
	info      peer.AddrInfo
	expiresAt time.Time
}

// peerDBAddrs returns the addresses PeerDB holds for pid, if any.
func peerDBAddrs(peerDB *PeerDB, pid peer.ID) []ma.Multiaddr {
	if peerDB == nil {
		return nil
	}
	rec, ok := peerDB.Get(pid)
	if !ok {
		return nil
	}
	return parseMultiaddrSlice(rec.Addrs)
}

// dialCandidates collects maintain-loop dial candidates, one per peer ID.
type dialCandidates struct {
	self  peer.ID
	infos []peer.AddrInfo
	index map[peer.ID]int
}

func newDialCandidates(self peer.ID) *dialCandidates {
	return &dialCandidates{self: self, index: make(map[peer.ID]int)}
}

// add merges ai into the set and, when its peer ID is new, appends its index to tier.
// The addresses of a repeated peer ID are merged into the existing candidate.
func (c *dialCandidates) add(tier []int, ai peer.AddrInfo) []int {
	if ai.ID == "" || ai.ID == c.self || len(ai.Addrs) == 0 {
		return tier
	}
	if i, ok := c.index[ai.ID]; ok {
		c.infos[i].Addrs = appendUniqueAddrs(c.infos[i].Addrs, ai.Addrs...)
		return tier
	}
	if _, err := NodeIDFromPeerID(ai.ID); err != nil {
		return tier
	}
	c.index[ai.ID] = len(c.infos)
	c.infos = append(c.infos, peer.AddrInfo{ID: ai.ID, Addrs: appendUniqueAddrs(nil, ai.Addrs...)})
	return append(tier, len(c.infos)-1)
}

// bootstrapDialTargets returns one dial target per configured bootstrap peer ID, whose
// addresses are the cutover-hint addresses for that ID first (the endpoint observed live
// at cutover), then its configured addresses, then any PeerDB-verified addresses. Hints
// for other IDs are returned separately in hintOnly. Exemption from the origin cap stays
// keyed on the configured IDs alone; merging only adds addresses to try.
func bootstrapDialTargets(boot, hints []peer.AddrInfo, peerDB *PeerDB) (targets, hintOnly []peer.AddrInfo) {
	bootIDs := make(map[peer.ID]struct{}, len(boot))
	for _, b := range boot {
		bootIDs[b.ID] = struct{}{}
	}
	hintAddrs := make(map[peer.ID][]ma.Multiaddr, len(hints))
	for _, hint := range hints {
		if _, isBoot := bootIDs[hint.ID]; isBoot {
			hintAddrs[hint.ID] = appendUniqueAddrs(hintAddrs[hint.ID], hint.Addrs...)
			continue
		}
		hintOnly = append(hintOnly, hint)
	}
	targets = make([]peer.AddrInfo, 0, len(boot))
	for _, b := range boot {
		addrs := appendUniqueAddrs(nil, hintAddrs[b.ID]...)
		addrs = appendUniqueAddrs(addrs, b.Addrs...)
		if peerDB != nil {
			if rec, ok := peerDB.Get(b.ID); ok {
				addrs = appendUniqueAddrs(addrs, parseMultiaddrSlice(rec.Addrs)...)
			}
		}
		targets = append(targets, peer.AddrInfo{ID: b.ID, Addrs: addrs})
	}
	return targets, hintOnly
}

// mergeAddrInfosByID merges entries that share a peer ID into one, keeping the order in
// which IDs and addresses first appear.
func mergeAddrInfosByID(infos []peer.AddrInfo) []peer.AddrInfo {
	if len(infos) == 0 {
		return nil
	}
	index := make(map[peer.ID]int, len(infos))
	out := make([]peer.AddrInfo, 0, len(infos))
	for _, ai := range infos {
		if i, ok := index[ai.ID]; ok {
			out[i].Addrs = appendUniqueAddrs(out[i].Addrs, ai.Addrs...)
			continue
		}
		index[ai.ID] = len(out)
		out = append(out, peer.AddrInfo{ID: ai.ID, Addrs: appendUniqueAddrs(nil, ai.Addrs...)})
	}
	return out
}

// appendUniqueAddrs appends the addresses of src not already in dst.
func appendUniqueAddrs(dst []ma.Multiaddr, src ...ma.Multiaddr) []ma.Multiaddr {
	for _, a := range src {
		if a == nil {
			continue
		}
		dup := false
		for _, d := range dst {
			if d.Equal(a) {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, a)
		}
	}
	return dst
}

func (s *Libp2pServer) dialAddrInfo(ctx context.Context, ai peer.AddrInfo) error {
	return s.dialAddrInfoClaimed(ctx, ai, nil)
}

// dialAddrInfoClaimed connects to ai and runs the session. claim is the
// dialingPeers marker the caller owns (nil when it owns none); it is released
// as soon as the peer is admitted.
func (s *Libp2pServer) dialAddrInfoClaimed(ctx context.Context, ai peer.AddrInfo, claim *dialClaim) error {
	s.mu.RLock()
	h := s.host
	stopped := s.stopped
	s.mu.RUnlock()
	if stopped || h == nil {
		return p2p.ErrServerStopped
	}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	expectedNodeID, err := NodeIDFromPeerID(ai.ID)
	if err != nil {
		s.recordPeerDialFailure(ai.ID)
		return err
	}
	s.mu.RLock()
	_, alreadyConnected := s.peers[expectedNodeID]
	s.mu.RUnlock()
	if alreadyConnected {
		return nil
	}

	// Clear go-libp2p's internal wall-clock swarm backoff so our s.clock-driven
	// RandomDialBackoff ([5s..5m] ±30%) and explicit AddPeer calls are authoritative.
	if sw, ok := h.Network().(*swarm.Swarm); ok {
		sw.Backoff().Clear(ai.ID)
	}
	err = h.Connect(dialCtx, ai)
	if isSimultaneousOpenDialErr(err) {
		// RFC 793 TCP simultaneous open: both ends ran Noise XX as initiator on the
		// shared 4-tuple. Retry once with asymmetric NodeID-ordered delay so the
		// lower NodeID reconnects cleanly while the higher NodeID waits and avoids
		// re-colliding.
		delay := simultaneousOpenRetryLowDelay
		if !s.outboundWinsSimultaneousDial(expectedNodeID) {
			delay = simultaneousOpenRetryHiDelay
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-dialCtx.Done():
			timer.Stop()
			return dialCtx.Err()
		}
		s.mu.RLock()
		_, alreadyConnected = s.peers[expectedNodeID]
		_, inboundHandshaking := s.inFlightHandshakes[ai.ID]
		s.mu.RUnlock()
		if alreadyConnected || (!s.outboundWinsSimultaneousDial(expectedNodeID) && inboundHandshaking) {
			return nil
		}
		if sw, ok := h.Network().(*swarm.Swarm); ok {
			sw.Backoff().Clear(ai.ID)
		}
		err = h.Connect(dialCtx, ai)
	}
	if err != nil {
		s.recordPeerDialFailure(ai.ID)
		return err
	}
	// Learn whether the peer has the tie-breaker before opening the stream:
	// NewStream adds EthStreamProtocolID to the Peerstore itself, and after that a
	// v1 peer with a stale Identify snapshot looks like a legacy one.
	s.waitIdentifyForPeer(dialCtx, ai.ID)
	// If the peer connected inbound while Connect ran, skip opening a duplicate
	// stream and do not penalize a healthy peer as a dial failure. When an
	// inbound handshake is already in flight, yield unless both sides support
	// the tie-breaker and our outbound stream is the tie-breaker winner.
	s.mu.RLock()
	_, alreadyConnected = s.peers[expectedNodeID]
	_, inboundHandshaking := s.inFlightHandshakes[ai.ID]
	s.mu.RUnlock()
	if alreadyConnected ||
		(inboundHandshaking && (!s.peerHasTieBreaker(ai.ID) || !s.outboundWinsSimultaneousDial(expectedNodeID))) {
		return nil
	}
	stream, err := h.NewStream(dialCtx, ai.ID, EthStreamProtocolID)
	if err != nil {
		s.recordPeerDialFailure(ai.ID)
		return err
	}
	remoteMA := stream.Conn().RemoteMultiaddr()
	s.mu.RLock()
	_, isBootstrap := s.bootstrapIDs[ai.ID]
	s.mu.RUnlock()
	origin, exempt := OriginGroupFromAddrs([]ma.Multiaddr{remoteMA}, isBootstrap)
	if s.cfg.EnforceLoopbackOriginCap && !isBootstrap {
		exempt = false
	}
	if s.setupStream(stream, ai.ID, expectedNodeID, remoteMA, origin, exempt, false, claim) == setupFailed {
		s.recordPeerDialFailure(ai.ID)
	}
	return nil
}

func writeStreamDisc(stream network.Stream, reason p2p.DiscReason, timeout time.Duration) {
	_ = stream.SetWriteDeadline(time.Now().Add(timeout))
	_ = WriteStreamFrame(stream, p2p.Msg{
		Code:    p2p.DiscMsgCode,
		Payload: p2p.EncodeDiscReason(reason),
	}, HandshakePayloadCap)
}

func rejectStreamWithReason(stream network.Stream, reason p2p.DiscReason) {
	writeStreamDisc(stream, reason, discWriteTimeout)
	_ = stream.Close()
}

// streamOverOutboundConn reports whether stream runs on a connection this host
// dialled. A stream we open is not enough: it may ride an inbound connection.
func streamOverOutboundConn(stream network.Stream) bool {
	conn := stream.Conn()
	return conn != nil && conn.Stat().Direction == network.DirOutbound
}

func (s *Libp2pServer) closeConnIfDisconnected(stream network.Stream, id p2p.NodeID) {
	s.mu.RLock()
	_, connected := s.peers[id]
	s.mu.RUnlock()
	if !connected {
		if conn := stream.Conn(); conn != nil {
			_ = conn.Close()
		}
	}
}

// outboundWinsSimultaneousDial defines a strict, antisymmetric tie-breaker for
// simultaneous dials between two distinct peers: for any a != b, exactly one
// side satisfies bytes.Compare(selfID[:], remoteID[:]) < 0 and keeps its
// outbound stream, while the other yields its concurrent outbound stream to the
// peer's inbound stream so both sides converge to the same single stream within
// simultaneousDialWindow.
func (s *Libp2pServer) outboundWinsSimultaneousDial(remoteID p2p.NodeID) bool {
	return bytes.Compare(s.selfID[:], remoteID[:]) < 0
}

// canInboundSupersedeLocked reports whether an incoming stream from remoteID
// may replace an existing peer entry as the winner of a simultaneous dial.
// Restricted strictly to outbound peers admitted within simultaneousDialWindow
// on the localID > remoteID side that are not disconnecting for a bad-peer
// reason, so once superseded (now inbound), failing as a bad peer, or after
// the grace window expires, a remote peer can never churn the session or escape
// a disconnect penalty. s.mu must be held.
func (s *Libp2pServer) canInboundSupersedeLocked(existing *libp2pPeer, remoteID p2p.NodeID, now time.Time) bool {
	if existing == nil || existing.inbound || existing.isDisconnectingBadPeer() {
		return false
	}
	if s.outboundWinsSimultaneousDial(remoteID) {
		return false
	}
	age := now.Sub(existing.admittedAt)
	return age >= 0 && age <= simultaneousDialWindow
}

// canOutboundSupersedeLocked reports whether our own outbound stream to remoteID
// may replace an inbound peer admitted during a simultaneous dial race on the
// localID < remoteID side (unless already disconnecting as a bad peer).
// s.mu must be held.
func (s *Libp2pServer) canOutboundSupersedeLocked(existing *libp2pPeer, remoteID p2p.NodeID, now time.Time) bool {
	if existing == nil || !existing.inbound || existing.isDisconnectingBadPeer() {
		return false
	}
	if !s.outboundWinsSimultaneousDial(remoteID) {
		return false
	}
	age := now.Sub(existing.admittedAt)
	return age >= 0 && age <= simultaneousDialWindow
}

type setupOutcome uint8

const (
	setupFailed setupOutcome = iota
	setupAdmitted
	setupAlreadyConnected
)

// isSimultaneousOpenDialErr reports whether a Host.Connect error matches an
// RFC 793 TCP simultaneous-open collision during Noise XX negotiation. With
// SO_REUSEPORT enabled, two peers listening on fixed ports that dial each other
// at the same instant can join on one 4-tuple with both sides acting as Noise
// XX initiator, failing security negotiation with noise.ErrShortMessage (or
// EOF / ECONNRESET when the remote side closes the colliding socket first).
// Distinct security failures (timeouts, peer ID mismatch, invalid signature,
// unsupported protocols) return false so they are not retried.
func isSimultaneousOpenDialErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var dialErr *swarm.DialError
	if !errors.As(err, &dialErr) {
		return isSimultaneousOpenSecurityCause(err)
	}
	for i := range dialErr.DialErrors {
		if isSimultaneousOpenSecurityCause(dialErr.DialErrors[i].Cause) {
			return true
		}
	}
	return false
}

func isSimultaneousOpenSecurityCause(cause error) bool {
	if cause == nil || errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		return false
	}
	var peerMismatch sec.ErrPeerIDMismatch
	if errors.As(cause, &peerMismatch) {
		return false
	}
	msg := cause.Error()
	if !strings.Contains(msg, "failed to negotiate security protocol") {
		return false
	}
	if strings.Contains(msg, "noise: message is too short") {
		return true
	}
	return errors.Is(cause, io.EOF) ||
		errors.Is(cause, io.ErrUnexpectedEOF) ||
		errors.Is(cause, syscall.ECONNRESET)
}

func (s *Libp2pServer) peerHasTieBreaker(pid peer.ID) bool {
	s.mu.RLock()
	h := s.host
	s.mu.RUnlock()
	if h == nil {
		return false
	}
	ps, err := h.Peerstore().SupportsProtocols(pid, TieBreakProtocolID)
	return err == nil && len(ps) > 0
}

func peerIdentifyProtocolsReady(h host.Host, pid peer.ID) bool {
	ps, err := h.Peerstore().SupportsProtocols(pid, TieBreakProtocolID, EthStreamProtocolID)
	return err == nil && len(ps) > 0
}

func (s *Libp2pServer) serverContext() context.Context {
	s.mu.RLock()
	tg := s.tg
	s.mu.RUnlock()
	if tg != nil {
		return tg.Context()
	}
	return context.Background()
}

// waitIdentifyForTieBreaker waits briefly for go-libp2p Identify (and any
// immediate post-startup IdentifyPush) to populate Peerstore protocol metadata
// on conn before deciding whether a colliding stream may use the NodeID
// tie-breaker. Bounded by identifyTieBreakWait and server shutdown, and never
// called under s.mu.
func (s *Libp2pServer) waitIdentifyForTieBreaker(conn network.Conn, pid peer.ID) {
	if conn == nil || conn.IsClosed() || s.peerHasTieBreaker(pid) {
		return
	}
	s.waitIdentifyConns(s.serverContext(), pid, []network.Conn{conn})
}

func (s *Libp2pServer) waitIdentifyForPeer(ctx context.Context, pid peer.ID) {
	if s.peerHasTieBreaker(pid) {
		return
	}
	s.mu.RLock()
	h := s.host
	s.mu.RUnlock()
	if h == nil {
		return
	}
	if ctx == nil {
		ctx = s.serverContext()
	}
	s.waitIdentifyConns(ctx, pid, h.Network().ConnsToPeer(pid))
}

func (s *Libp2pServer) waitIdentifyConns(ctx context.Context, pid peer.ID, conns []network.Conn) {
	if s.peerHasTieBreaker(pid) {
		return
	}
	s.mu.RLock()
	h := s.host
	s.mu.RUnlock()
	if h == nil {
		return
	}
	idHost, ok := h.(interface{ IDService() identify.IDService })
	if !ok || idHost.IDService() == nil {
		return
	}
	hasOpenConn := false
	for _, c := range conns {
		if c != nil && !c.IsClosed() {
			hasOpenConn = true
			break
		}
	}
	if !hasOpenConn {
		return
	}
	if ctx == nil {
		ctx = s.serverContext()
	}
	waitCtx, cancel := context.WithTimeout(ctx, identifyTieBreakWait)
	defer cancel()

	// Subscribe before waiting on IdentifyWait so an immediate post-startup
	// IdentifyPush (sent after the remote's identify loop processes its
	// SetStreamHandler calls) cannot be missed in the window after IdentifyWait.
	sub, subErr := h.EventBus().Subscribe(new(event.EvtPeerProtocolsUpdated), eventbus.BufSize(64))
	if subErr == nil {
		defer sub.Close()
	}

	for _, c := range conns {
		if c == nil || c.IsClosed() {
			continue
		}
		select {
		case <-idHost.IDService().IdentifyWait(c):
		case <-waitCtx.Done():
			return
		}
		if s.peerHasTieBreaker(pid) {
			return
		}
	}
	if subErr != nil {
		return
	}
	if peerIdentifyProtocolsReady(h, pid) {
		return
	}
	for {
		select {
		case raw, ok := <-sub.Out():
			if !ok {
				return
			}
			evt, ok := raw.(event.EvtPeerProtocolsUpdated)
			if !ok || evt.Peer != pid {
				continue
			}
			if peerIdentifyProtocolsReady(h, pid) {
				return
			}
		case <-waitCtx.Done():
			return
		}
	}
}

func (s *Libp2pServer) handleInboundStream(stream network.Stream) {
	remotePeerID := stream.Conn().RemotePeer()
	expectedNodeID, err := NodeIDFromPeerID(remotePeerID)
	if err != nil {
		rejectStreamWithReason(stream, p2p.DiscInvalidIdentity)
		return
	}
	if expectedNodeID == s.selfID {
		rejectStreamWithReason(stream, p2p.DiscSelf)
		return
	}

	remoteMA := stream.Conn().RemoteMultiaddr()
	s.mu.RLock()
	_, isBootstrap := s.bootstrapIDs[remotePeerID]
	s.mu.RUnlock()
	origin, exempt := OriginGroupFromAddrs([]ma.Multiaddr{remoteMA}, isBootstrap)
	if s.cfg.EnforceLoopbackOriginCap && !isBootstrap {
		exempt = false
	}

	identified := false
	for {
		tieBreak := s.peerHasTieBreaker(remotePeerID)
		now := s.clock.Now()
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			rejectStreamWithReason(stream, p2p.DiscQuitting)
			return
		}
		// Only wait for Identify when a simultaneous-dial collision is active and
		// knowing TieBreakProtocolID could actually allow this inbound stream.
		tieBreakCouldAllow := (s.outboundHandshaking[expectedNodeID] > 0 && !s.outboundWinsSimultaneousDial(expectedNodeID)) ||
			(s.peers[expectedNodeID] != nil && s.canInboundSupersedeLocked(s.peers[expectedNodeID], expectedNodeID, now))
		if tieBreakCouldAllow && !tieBreak && !identified {
			s.mu.Unlock()
			s.waitIdentifyForTieBreaker(stream.Conn(), remotePeerID)
			identified = true
			continue
		}
		// A peer without the tie-breaker (go-zenon, older builds) keeps whichever
		// stream it adopts first, so our in-flight outbound handshake must win.
		if s.outboundHandshaking[expectedNodeID] > 0 && (!tieBreak || s.outboundWinsSimultaneousDial(expectedNodeID)) {
			s.mu.Unlock()
			rejectStreamWithReason(stream, p2p.DiscAlreadyConnected)
			return
		}
		replacingOutbound := false
		if existing, exists := s.peers[expectedNodeID]; exists {
			if !tieBreak || !s.canInboundSupersedeLocked(existing, expectedNodeID, now) {
				s.mu.Unlock()
				rejectStreamWithReason(stream, p2p.DiscAlreadyConnected)
				return
			}
			replacingOutbound = true
		}
		if _, inflight := s.inFlightHandshakes[remotePeerID]; inflight {
			s.mu.Unlock()
			rejectStreamWithReason(stream, p2p.DiscAlreadyConnected)
			return
		}
		if !replacingOutbound && len(s.peers) >= s.cfg.MaxPeers {
			s.mu.Unlock()
			rejectStreamWithReason(stream, p2p.DiscTooManyPeers)
			return
		}
		if !exempt && s.originCounts[origin]+s.inFlightOriginCounts[origin] >= s.maxInboundPerOrigin {
			s.mu.Unlock()
			rejectStreamWithReason(stream, p2p.DiscTooManyPeers)
			return
		}
		select {
		case s.inboundSem <- struct{}{}:
		default:
			s.mu.Unlock()
			rejectStreamWithReason(stream, p2p.DiscTooManyPeers)
			return
		}
		s.inFlightHandshakes[remotePeerID] = struct{}{}
		if !exempt {
			s.inFlightOriginCounts[origin]++
		}
		s.mu.Unlock()
		break
	}

	s.setupStreamWithInboundRelease(stream, remotePeerID, expectedNodeID, remoteMA, origin, exempt)
}

func (s *Libp2pServer) setupStreamWithInboundRelease(
	stream network.Stream,
	remotePeerID peer.ID,
	expectedNodeID p2p.NodeID,
	remoteMA ma.Multiaddr,
	origin string,
	exempt bool,
) {
	defer func() { <-s.inboundSem }()
	_ = s.setupStream(stream, remotePeerID, expectedNodeID, remoteMA, origin, exempt, true, nil)
}

func (s *Libp2pServer) localProtoHandshake() p2p.ProtoHandshake {
	var port uint64
	if s.host != nil {
		for _, a := range s.host.Addrs() {
			if pStr, err := a.ValueForProtocol(ma.P_TCP); err == nil {
				if pNum, err := strconv.ParseUint(pStr, 10, 16); err == nil {
					port = pNum
					break
				}
			}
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

func (s *Libp2pServer) matchProtocols(remoteCaps []p2p.Cap) []p2p.Protocol {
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

func (s *Libp2pServer) setupStream(
	stream network.Stream,
	remotePeerID peer.ID,
	expectedNodeID p2p.NodeID,
	remoteMA ma.Multiaddr,
	origin string,
	exempt bool,
	inbound bool,
	claim *dialClaim,
) setupOutcome {
	// inbound says who opened this stream; dialConfirmed says whether we dialled
	// the connection under it. Host.Connect returns early when any connection to
	// the peer exists, so a stream we open can ride the peer's inbound TCP
	// connection. Only a connection we dialled proves the peer is dialable and
	// exposes its listen address rather than an ephemeral source port (LUP-176).
	dialConfirmed := !inbound && streamOverOutboundConn(stream)

	inFlightCleared := false
	clearInFlightLocked := func() {
		if !inbound || inFlightCleared {
			return
		}
		inFlightCleared = true
		delete(s.inFlightHandshakes, remotePeerID)
		if !exempt && s.inFlightOriginCounts[origin] > 0 {
			s.inFlightOriginCounts[origin]--
			if s.inFlightOriginCounts[origin] == 0 {
				delete(s.inFlightOriginCounts, origin)
			}
		}
	}
	outHSMarked := false
	clearOutHSLocked := func() {
		if !outHSMarked {
			return
		}
		outHSMarked = false
		if n := s.outboundHandshaking[expectedNodeID]; n <= 1 {
			delete(s.outboundHandshaking, expectedNodeID)
		} else {
			s.outboundHandshaking[expectedNodeID] = n - 1
		}
	}
	defer func() {
		if (inbound && !inFlightCleared) || outHSMarked {
			s.mu.Lock()
			clearInFlightLocked()
			clearOutHSLocked()
			s.mu.Unlock()
		}
	}()

	if expectedNodeID == s.selfID {
		writeStreamDisc(stream, p2p.DiscSelf, discWriteTimeout)
		_ = stream.Reset()
		return setupFailed
	}

	// Simultaneous base P2P handshake (0x00) under pre-handshake cap (2,057B).
	_ = stream.SetDeadline(time.Now().Add(StreamWriteTimeout))
	ourHS := s.localProtoHandshake()
	writeErrCh := make(chan error, 1)
	var tg *common.TaskGroup
	var h host.Host
	var stopped bool
	yield := false
	identified := false
	for {
		outTieBreak := !inbound && s.peerHasTieBreaker(remotePeerID)
		s.mu.Lock()
		tg = s.tg
		h = s.host
		stopped = s.stopped
		if !inbound && !stopped && tg != nil && h != nil {
			_, inboundHandshaking := s.inFlightHandshakes[remotePeerID]
			_, connected := s.peers[expectedNodeID]
			if (inboundHandshaking || connected) && !outTieBreak && !identified {
				s.mu.Unlock()
				s.waitIdentifyForTieBreaker(stream.Conn(), remotePeerID)
				identified = true
				continue
			}
			if !outTieBreak && (inboundHandshaking || connected) {
				yield = true
			} else {
				s.outboundHandshaking[expectedNodeID]++
				outHSMarked = true
			}
		}
		s.mu.Unlock()
		break
	}
	if yield {
		_ = stream.Reset()
		return setupAlreadyConnected
	}
	if stopped || tg == nil || h == nil {
		_ = stream.Reset()
		return setupFailed
	}
	if !tg.Go(func(context.Context) {
		writeErrCh <- WriteStreamFrame(stream, p2p.Msg{
			Code:    p2p.HandshakeMsgCode,
			Payload: p2p.EncodeProtoHandshake(ourHS),
		}, HandshakePayloadCap)
	}) {
		_ = stream.Reset()
		return setupFailed
	}
	firstMsg, readErr := ReadStreamFrame(stream, HandshakePayloadCap)
	writeErr := <-writeErrCh
	_ = stream.SetDeadline(time.Time{})
	if readErr != nil || writeErr != nil {
		_ = stream.Reset()
		if !inbound {
			s.mu.RLock()
			_, connected := s.peers[expectedNodeID]
			_, inFlight := s.inFlightHandshakes[remotePeerID]
			s.mu.RUnlock()
			if connected || inFlight {
				return setupAlreadyConnected
			}
		}
		return setupFailed
	}
	if firstMsg.Code == p2p.DiscMsgCode {
		_ = stream.Reset()
		if !inbound {
			s.mu.RLock()
			_, connected := s.peers[expectedNodeID]
			_, inFlight := s.inFlightHandshakes[remotePeerID]
			s.mu.RUnlock()
			if connected || inFlight {
				return setupAlreadyConnected
			}
		}
		return setupFailed
	}
	if firstMsg.Code != p2p.HandshakeMsgCode {
		writeStreamDisc(stream, p2p.DiscProtocolError, discWriteTimeout)
		_ = stream.Reset()
		s.closeConnIfDisconnected(stream, expectedNodeID)
		return setupFailed
	}
	remoteHS, err := p2p.DecodeProtoHandshake(firstMsg.Payload)
	if err != nil {
		writeStreamDisc(stream, p2p.DiscProtocolError, discWriteTimeout)
		_ = stream.Reset()
		s.closeConnIfDisconnected(stream, expectedNodeID)
		return setupFailed
	}

	if remoteHS.Version != p2p.BaseProtocolVersion {
		writeStreamDisc(stream, p2p.DiscIncompatibleVersion, discWriteTimeout)
		_ = stream.Reset()
		s.closeConnIfDisconnected(stream, expectedNodeID)
		return setupFailed
	}
	// Mandatory spec/08 §1.3 check: phs.ID == nodeIDFromPeerID(remotePeer) != selfID
	if remoteHS.ID != expectedNodeID {
		writeStreamDisc(stream, p2p.DiscUnexpectedIdentity, discWriteTimeout)
		_ = stream.Reset()
		s.closeConnIfDisconnected(stream, expectedNodeID)
		return setupFailed
	}
	if remoteHS.ID == s.selfID {
		writeStreamDisc(stream, p2p.DiscSelf, discWriteTimeout)
		_ = stream.Reset()
		return setupFailed
	}

	matched := s.matchProtocols(remoteHS.Caps)
	if len(s.cfg.Protocols) > 0 && len(matched) == 0 {
		writeStreamDisc(stream, p2p.DiscUselessPeer, discWriteTimeout)
		_ = stream.Reset()
		s.closeConnIfDisconnected(stream, expectedNodeID)
		return setupFailed
	}

	remoteAddrStr := ""
	if remoteMA != nil {
		remoteAddrStr = remoteMA.String()
	}

	countedOrigin := inbound && !exempt
	lp := newLibp2pPeer(tg.Context(), stream, remotePeerID, remoteHS, remoteAddrStr, inbound, origin, matched)
	lp.countedOrigin = countedOrigin
	lp.clock = s.clock
	lp.canCloseConn = func() bool {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if lp.superseded.Load() {
			return false
		}
		if cur, ok := s.peers[remoteHS.ID]; ok && cur != lp {
			return false
		}
		if _, inFlight := s.inFlightHandshakes[remotePeerID]; inFlight {
			return false
		}
		if s.outboundHandshaking[remoteHS.ID] > 0 {
			return false
		}
		return true
	}

	if !s.peerHasTieBreaker(remotePeerID) {
		nowCheck := s.clock.Now()
		s.mu.RLock()
		existing := s.peers[remoteHS.ID]
		couldSupersede := false
		if existing != nil {
			if inbound {
				couldSupersede = s.canInboundSupersedeLocked(existing, remoteHS.ID, nowCheck)
			} else {
				couldSupersede = s.canOutboundSupersedeLocked(existing, remoteHS.ID, nowCheck)
			}
		}
		s.mu.RUnlock()
		if couldSupersede {
			s.waitIdentifyForTieBreaker(stream.Conn(), remotePeerID)
		}
	}
	tieBreak := s.peerHasTieBreaker(remotePeerID)
	now := s.clock.Now()
	var supersededPeer *libp2pPeer

	// Admission under mu (L3): atomically transition from inFlightHandshakes /
	// outboundHandshaking -> peers, resolving simultaneous-dial races via
	// deterministic NodeID tie-breaking when the remote advertises support.
	s.mu.Lock()
	clearInFlightLocked()
	clearOutHSLocked()
	if s.stopped {
		s.mu.Unlock()
		writeStreamDisc(stream, p2p.DiscQuitting, discWriteTimeout)
		_ = stream.Reset()
		return setupFailed
	}
	if existing, exists := s.peers[remoteHS.ID]; exists {
		canReplace := false
		if tieBreak {
			if inbound {
				canReplace = s.canInboundSupersedeLocked(existing, remoteHS.ID, now)
			} else {
				canReplace = s.canOutboundSupersedeLocked(existing, remoteHS.ID, now)
			}
		}
		if !canReplace {
			s.mu.Unlock()
			writeStreamDisc(stream, p2p.DiscAlreadyConnected, discWriteTimeout)
			_ = stream.Reset()
			return setupAlreadyConnected
		}
		if countedOrigin && s.originCounts[origin]+s.inFlightOriginCounts[origin] >= s.maxInboundPerOrigin {
			s.mu.Unlock()
			writeStreamDisc(stream, p2p.DiscTooManyPeers, discWriteTimeout)
			_ = stream.Reset()
			return setupFailed
		}
		if existing.countedOrigin && s.originCounts[existing.origin] > 0 {
			s.originCounts[existing.origin]--
			if s.originCounts[existing.origin] == 0 {
				delete(s.originCounts, existing.origin)
			}
		}
		existing.superseded.Store(true)
		supersededPeer = existing
	} else {
		if len(s.peers) >= s.cfg.MaxPeers {
			s.mu.Unlock()
			writeStreamDisc(stream, p2p.DiscTooManyPeers, discWriteTimeout)
			_ = stream.Reset()
			return setupFailed
		}
		if countedOrigin && s.originCounts[origin]+s.inFlightOriginCounts[origin] >= s.maxInboundPerOrigin {
			s.mu.Unlock()
			writeStreamDisc(stream, p2p.DiscTooManyPeers, discWriteTimeout)
			_ = stream.Reset()
			return setupFailed
		}
	}
	if countedOrigin {
		s.originCounts[origin]++
	}
	// Only a completed outbound dial proves we can reach the peer, so only it
	// clears the dial backoff. An inbound connection says nothing about
	// dialability; clearing here would let an unreachable peer that keeps
	// dialing in reset its own backoff (LUP-176).
	if dialConfirmed {
		delete(s.dialCooldowns, remotePeerID)
		// The dial verified this endpoint and PeerDB records it below, so the
		// unverified cutover hint for this identity is no longer needed. A stream
		// we opened over the peer's inbound connection verifies no endpoint and
		// TouchInbound stores no address, so that hint is kept (LUP-179).
		s.dropDialHintLocked(remotePeerID)
	}
	// The dial that owns the dialingPeers marker is over. Any other admission
	// (inbound, or an unclaimed AddPeer dial) leaves the owner's marker alone.
	s.releaseDialClaimLocked(claim)
	lp.admittedAt = now
	s.peers[remoteHS.ID] = lp
	// Protect under s.mu so Protect/Unprotect stay strictly serialized per peer
	// across simultaneous-dial replacements (BasicConnMgr.Protect is a leaf map
	// insert with no callbacks).
	h.ConnManager().Protect(remotePeerID, PeerProtectionTag)
	s.peerWG.Add(1)
	peerDB := s.peerDB
	s.mu.Unlock()

	defer func() {
		if lp.superseded.Load() {
			_ = stream.Close()
		} else {
			_ = stream.Reset()
		}
		s.mu.Lock()
		if cur, ok := s.peers[remoteHS.ID]; ok && cur == lp {
			delete(s.peers, remoteHS.ID)
			if countedOrigin && s.originCounts[origin] > 0 {
				s.originCounts[origin]--
				if s.originCounts[origin] == 0 {
					delete(s.originCounts, origin)
				}
			}
			h.ConnManager().Unprotect(remotePeerID, PeerProtectionTag)
		}
		s.mu.Unlock()
		close(lp.done)
		if isBadPeerDiscReason(p2p.DiscReason(lp.discReason.Load())) {
			_ = h.Network().ClosePeer(remotePeerID)
			s.recordPeerDialFailure(remotePeerID)
		}
		s.peerWG.Done()
	}()

	if supersededPeer != nil {
		// Retire only the losing stream (preserving any shared Yamux connection)
		// and wait for its protocol Run callbacks to finish tearing down before
		// starting lp.run() so upper layers never observe duplicate NodeIDs.
		supersededPeer.closeStreamOnly(p2p.DiscAlreadyConnected)
		<-supersededPeer.done
	}

	if lp.superseded.Load() {
		lp.closeStreamOnly(p2p.DiscAlreadyConnected)
		return setupAdmitted
	}

	// Record in PeerDB without poisoning PeerDB with inbound ephemeral TCP client
	// ports (OWNERSHIP.tsv line 13). A peer on a connection we did not dial only
	// refreshes an existing record: TouchInbound keeps Addrs and FailCount and
	// never inserts an unknown peer (LUP-176).
	if peerDB != nil {
		if !dialConfirmed {
			_, _ = peerDB.TouchInbound(remotePeerID, origin)
		} else if remoteAddrStr != "" {
			_, _, _ = peerDB.Upsert(remotePeerID, []string{remoteAddrStr}, origin)
		}
	}

	lp.run()
	return setupAdmitted
}
