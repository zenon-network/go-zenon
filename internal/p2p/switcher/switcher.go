package switcher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/legacy"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/libp2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Switcher backend mode strings (spec/08 §1.3, §4.1).
const (
	ModeAuto   = "auto"
	ModeLibp2p = "libp2p"
	ModeLegacy = "legacy"

	DefaultSporkPollInterval = 1 * time.Second
	DefaultSwapRetryBase     = 1 * time.Second
	DefaultSwapRetryMax      = 60 * time.Second
)

var (
	ErrInvalidBackendMode = errors.New("p2p switcher: invalid backend mode (want \"\", \"auto\", \"libp2p\", or \"legacy\")")
	ErrBackendSwapping    = errors.New("p2p switcher: backend cutover in progress")
)

// Config configures a SwitcherServer managing Legacy DevP2P -> Modern libp2p cutover
// gated on types.Libp2pSpork (spec/08 §1.3, OWNERSHIP.tsv line 11).
type Config struct {
	Key           *p2p.PrivateKey
	Backend       string // "", "auto", "libp2p", "legacy"
	Legacy        legacy.ServerConfig
	Libp2p        libp2p.ServerConfig
	IsSporkActive func(types.SporkId) bool
	PollInterval  time.Duration
	SwapRetryBase time.Duration
	SwapRetryMax  time.Duration
	Logger        common.Logger

	// Optional factory overrides (primarily for testing cutover retries without mock stubs).
	NewLegacy func() (p2p.Server, error)
	NewLibp2p func() (p2p.Server, error)
	// Optional notification invoked outside locks once live cutover succeeds.
	OnSwapped func(active p2p.Server)
}

// SwitcherServer implements p2p.Server with live Libp2pSpork cutover from
// legacy.LegacyServer to libp2p.Libp2pServer (OWNERSHIP.tsv line 11).
//
// Lock ordering (rank L2): stopMu -> mu.
// Network I/O (legacy.Stop / libp2p.Start) is ALWAYS performed outside mu.
type SwitcherServer struct {
	cfg    Config
	mode   string
	selfID p2p.NodeID
	logger common.Logger

	stopMu   sync.Mutex
	mu       sync.RWMutex
	active   p2p.Server
	backend  string
	started  bool
	stopped  bool
	tg       *common.TaskGroup
	swapOnce sync.Once
}

// NewServer constructs a SwitcherServer.
func NewServer(cfg Config) (*SwitcherServer, error) {
	if cfg.Key == nil {
		return nil, p2p.ErrInvalidPrivateKey
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.Backend))
	if mode == "" {
		mode = ModeAuto
	}
	switch mode {
	case ModeAuto, ModeLibp2p, ModeLegacy:
	default:
		return nil, fmt.Errorf("%w: %q", ErrInvalidBackendMode, cfg.Backend)
	}

	if cfg.Legacy.Key == nil {
		cfg.Legacy.Key = cfg.Key
	}
	if cfg.Libp2p.Key == nil {
		cfg.Libp2p.Key = cfg.Key
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultSporkPollInterval
	}
	if cfg.SwapRetryBase <= 0 {
		cfg.SwapRetryBase = DefaultSwapRetryBase
	}
	if cfg.SwapRetryMax <= 0 {
		cfg.SwapRetryMax = DefaultSwapRetryMax
	}
	if cfg.SwapRetryMax < cfg.SwapRetryBase {
		cfg.SwapRetryMax = cfg.SwapRetryBase
	}
	if cfg.NewLegacy == nil {
		legacyCfg := cfg.Legacy
		cfg.NewLegacy = func() (p2p.Server, error) {
			return legacy.NewServer(legacyCfg)
		}
	}

	return &SwitcherServer{
		cfg:    cfg,
		mode:   mode,
		selfID: cfg.Key.NodeID(),
		logger: cfg.Logger,
	}, nil
}

// LegacyEndpointToMultiaddr converts a (secp256k1 NodeID, literal IP, TCP listen port)
// tuple into a dialable libp2p /ip4/<ip>/tcp/<port>/p2p/<peerID> (or /ip6/...) multiaddr.
func LegacyEndpointToMultiaddr(id p2p.NodeID, ip net.IP, port uint16) (string, error) {
	if id.IsZero() {
		return "", p2p.ErrInvalidNodeID
	}
	if port == 0 {
		return "", errors.New("p2p switcher: zero listen port")
	}
	if len(ip) == 0 || ip.IsUnspecified() {
		return "", errors.New("p2p switcher: unspecified peer IP")
	}
	pid, err := libp2p.PeerIDFromNodeID(id)
	if err != nil {
		return "", err
	}
	if ip4 := ip.To4(); ip4 != nil {
		return fmt.Sprintf("/ip4/%s/tcp/%d/p2p/%s", ip4.String(), port, pid.String()), nil
	}
	if ip16 := ip.To16(); ip16 != nil {
		return fmt.Sprintf("/ip6/%s/tcp/%d/p2p/%s", ip16.String(), port, pid.String()), nil
	}
	return "", errors.New("p2p switcher: invalid peer IP")
}

// BuildCutoverBootstrapPeers converts the operator-configured legacy enode://
// Seeders into deduplicated libp2p bootstrap multiaddrs. Bootstrap peer IDs are
// permanently exempt from libp2p's inbound per-origin cap, so only these
// operator-chosen, key-authenticated identities may be routed here.
func BuildCutoverBootstrapPeers(selfID p2p.NodeID, seeders []string) []string {
	return cutoverMultiaddrs(selfID, nil, seeders, nil)
}

// BuildCutoverDialHints converts connected or recently seen LegacyPeer snapshots
// and Discovery v4 routing-table entries into deduplicated libp2p dial hints.
// These identities are dynamic (an inbound legacy peer or a discovery entry may be
// adversarial), so they are dialed at cutover but are NOT bootstrap peers: they
// stay subject to libp2p's per-origin caps (LUP-179).
func BuildCutoverDialHints(selfID p2p.NodeID, peers []p2p.PeerInfo, discNodes []*p2p.Enode) []string {
	return cutoverMultiaddrs(selfID, peers, nil, discNodes)
}

// cutoverMultiaddrs converts legacy peer snapshots, enode:// strings and
// discovery entries into deduplicated libp2p multiaddrs, using each inbound
// peer's advertised listen port rather than its ephemeral source port (inbound
// peers that advertise no listen port are skipped).
func cutoverMultiaddrs(
	selfID p2p.NodeID,
	peers []p2p.PeerInfo,
	seeders []string,
	discNodes []*p2p.Enode,
) []string {
	seen := make(map[string]struct{}, len(peers)+len(seeders)+len(discNodes))
	var out []string
	add := func(id p2p.NodeID, ip net.IP, port uint16) {
		if id.IsZero() || id == selfID {
			return
		}
		maddr, err := LegacyEndpointToMultiaddr(id, ip, port)
		if err != nil {
			return
		}
		if _, dup := seen[maddr]; dup {
			return
		}
		seen[maddr] = struct{}{}
		out = append(out, maddr)
	}

	for _, pi := range peers {
		if pi.ID.IsZero() || pi.ID == selfID {
			continue
		}
		hostStr, portStr, err := net.SplitHostPort(pi.RemoteAddr)
		if err != nil {
			continue
		}
		ip := net.ParseIP(hostStr)
		if ip == nil {
			continue
		}
		parsedPort, _ := strconv.ParseUint(portStr, 10, 16)
		var listenPort uint16
		if pi.Inbound {
			// An inbound peer's RemoteAddr port is its ephemeral source port, never a
			// listener, so only its advertised listen port is dialable. Skip it without one.
			listenPort = pi.ListenPort
		} else if parsedPort > 0 {
			listenPort = uint16(parsedPort)
		} else {
			listenPort = pi.ListenPort
		}
		if listenPort == 0 {
			continue
		}
		add(pi.ID, ip, listenPort)
	}

	for _, raw := range seeders {
		en, err := p2p.ParseEnode(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		add(en.ID, en.IP, en.TCP)
	}

	for _, en := range discNodes {
		if en == nil {
			continue
		}
		add(en.ID, en.IP, en.TCP)
	}

	return out
}

func mergeUniqueStrings(existing, extra []string) []string {
	if len(extra) == 0 {
		return existing
	}
	seen := make(map[string]struct{}, len(existing)+len(extra))
	out := make([]string, 0, len(existing)+len(extra))
	for _, s := range existing {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, s)
	}
	for _, s := range extra {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

// withoutStrings returns the entries of list whose trimmed value is not in exclude.
func withoutStrings(list, exclude []string) []string {
	if len(list) == 0 || len(exclude) == 0 {
		return list
	}
	drop := make(map[string]struct{}, len(exclude))
	for _, s := range exclude {
		drop[strings.TrimSpace(s)] = struct{}{}
	}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if _, skip := drop[strings.TrimSpace(s)]; skip {
			continue
		}
		out = append(out, s)
	}
	return out
}

func (s *SwitcherServer) buildLibp2pServer() (p2p.Server, error) {
	if s.cfg.NewLibp2p != nil {
		return s.cfg.NewLibp2p()
	}
	s.mu.RLock()
	lpCfg := s.cfg.Libp2p
	lpCfg.BootstrapPeers = append([]string(nil), s.cfg.Libp2p.BootstrapPeers...)
	lpCfg.DialHints = append([]string(nil), s.cfg.Libp2p.DialHints...)
	s.mu.RUnlock()
	return libp2p.NewServer(lpCfg)
}

func (s *SwitcherServer) isLibp2pSporkActive() bool {
	if s.cfg.IsSporkActive == nil {
		return false
	}
	return s.cfg.IsSporkActive(types.Libp2pSpork)
}

// Start starts the initial backend according to Backend mode and Libp2pSpork state.
// In "auto" mode when Libp2pSpork is not yet active, starts legacy.Server and launches
// a 1s spork watcher inside TaskGroup for live cutover.
func (s *SwitcherServer) Start(ctx context.Context) error {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()

	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return p2p.ErrServerRunning
	}
	if s.stopped {
		s.mu.Unlock()
		return p2p.ErrServerStopped
	}
	tg := common.NewTaskGroup(ctx)
	s.tg = tg
	s.mu.Unlock()

	startLibp2p := s.mode == ModeLibp2p || (s.mode == ModeAuto && s.isLibp2pSporkActive())
	var (
		srv         p2p.Server
		backendName string
		err         error
	)
	if startLibp2p {
		if s.mode == ModeAuto && len(s.cfg.Legacy.Seeders) > 0 {
			// Configured Seeders are operator-chosen, so they may join the exempt bootstrap set.
			migrated := BuildCutoverBootstrapPeers(s.selfID, s.cfg.Legacy.Seeders)
			if len(migrated) > 0 {
				s.mu.Lock()
				s.cfg.Libp2p.BootstrapPeers = mergeUniqueStrings(s.cfg.Libp2p.BootstrapPeers, migrated)
				s.mu.Unlock()
			}
		}
		backendName = ModeLibp2p
		srv, err = s.buildLibp2pServer()
	} else {
		backendName = ModeLegacy
		srv, err = s.cfg.NewLegacy()
	}
	if err != nil {
		tg.Stop()
		return err
	}
	if err := srv.Start(tg.Context()); err != nil {
		tg.Stop()
		return err
	}

	s.mu.Lock()
	s.active = srv
	s.backend = backendName
	s.started = true
	s.mu.Unlock()

	if s.mode == ModeAuto && backendName == ModeLegacy {
		tg.Go(s.watchSporkLoop)
	}
	return nil
}

func (s *SwitcherServer) watchSporkLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.isLibp2pSporkActive() {
				s.swapOnce.Do(func() {
					s.swap(ctx)
				})
				return
			}
		}
	}
}

// swap migrates configured legacy Seeders into exempt Libp2pServer BootstrapPeers and
// snapshots connected, recently seen and discovery-table LegacyServer peers into
// non-exempt Libp2pServer DialHints (LUP-179), stops legacy.Server OUTSIDE mu, and binds
// & starts libp2p.Server with exponential retry backoff (1s..60s) (OWNERSHIP.tsv line 11,
// spec/08 §1.3).
func (s *SwitcherServer) swap(ctx context.Context) {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()

	s.mu.Lock()
	if s.stopped || s.backend == ModeLibp2p {
		s.mu.Unlock()
		return
	}
	oldSrv := s.active
	s.active = nil
	seedersSnap := append([]string(nil), s.cfg.Legacy.Seeders...)
	s.mu.Unlock()

	// Only operator-configured Seeders become (origin-cap exempt) bootstrap peers.
	migratedSeeders := BuildCutoverBootstrapPeers(s.selfID, seedersSnap)
	var migratedHints []string
	if oldSrv != nil {
		peerSnap := oldSrv.Peers()
		var discNodes []*p2p.Enode
		if legSrv, ok := oldSrv.(*legacy.LegacyServer); ok {
			peerSnap = append(peerSnap, legSrv.RecentPeers(2*time.Minute)...)
			if disc := legSrv.Discovery(); disc != nil {
				discNodes = disc.Closest(s.selfID.KeccakHash(), legacy.DiscV4BucketSize)
			}
		}
		// Dynamic legacy peers (including inbound ones) are dialed but never exempt.
		migratedHints = BuildCutoverDialHints(s.selfID, peerSnap, discNodes)
		if s.logger != nil {
			s.logger.Info("p2p switcher: Libp2pSpork active; stopping legacy server before libp2p cutover",
				"migratedPeers", len(migratedHints), "migratedSeeders", len(migratedSeeders))
		}
		_ = oldSrv.Stop()
	}

	if len(migratedSeeders) > 0 || len(migratedHints) > 0 {
		s.mu.Lock()
		s.cfg.Libp2p.BootstrapPeers = mergeUniqueStrings(s.cfg.Libp2p.BootstrapPeers, migratedSeeders)
		s.cfg.Libp2p.DialHints = mergeUniqueStrings(s.cfg.Libp2p.DialHints,
			withoutStrings(migratedHints, s.cfg.Libp2p.BootstrapPeers))
		s.mu.Unlock()
	}

	backoff := s.cfg.SwapRetryBase
	for {
		if ctx.Err() != nil {
			return
		}
		s.mu.RLock()
		stopped := s.stopped
		s.mu.RUnlock()
		if stopped {
			return
		}

		newSrv, err := s.buildLibp2pServer()
		if err == nil {
			err = newSrv.Start(ctx)
		}
		if err == nil {
			s.mu.Lock()
			if s.stopped {
				s.mu.Unlock()
				_ = newSrv.Stop()
				return
			}
			s.active = newSrv
			s.backend = ModeLibp2p
			s.mu.Unlock()

			if s.logger != nil {
				s.logger.Info("p2p switcher: libp2p cutover complete", "listen", newSrv.ListenAddr())
			}
			if s.cfg.OnSwapped != nil {
				s.cfg.OnSwapped(newSrv)
			}
			return
		}

		if s.logger != nil {
			s.logger.Warn("p2p switcher: libp2p start failed during cutover; retrying", "backoff", backoff, "err", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > s.cfg.SwapRetryMax {
			backoff = s.cfg.SwapRetryMax
		}
	}
}

// Stop is idempotent and joins the spork watcher goroutine and active P2P backend cleanly.
func (s *SwitcherServer) Stop() error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	tg := s.tg
	s.mu.Unlock()

	// Cancel and join watcher / in-flight swap BEFORE taking stopMu so Stop never blocks on backoff.
	if tg != nil {
		tg.Stop()
	}

	s.stopMu.Lock()
	s.mu.Lock()
	active := s.active
	s.active = nil
	s.mu.Unlock()
	s.stopMu.Unlock()

	if active != nil {
		return active.Stop()
	}
	return nil
}

// ActiveBackend returns the currently active backend name ("legacy", "libp2p", or "").
func (s *SwitcherServer) ActiveBackend() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.backend
}

// SelfID returns the shared 64-byte secp256k1 NodeID (identical across Legacy and libp2p).
func (s *SwitcherServer) SelfID() p2p.NodeID {
	return s.selfID
}

// ListenAddr delegates to the active backend (empty while stopped or mid-swap).
func (s *SwitcherServer) ListenAddr() string {
	s.mu.RLock()
	active := s.active
	s.mu.RUnlock()
	if active == nil {
		return ""
	}
	return active.ListenAddr()
}

// Peers delegates to the active backend.
func (s *SwitcherServer) Peers() []p2p.PeerInfo {
	s.mu.RLock()
	active := s.active
	s.mu.RUnlock()
	if active == nil {
		return nil
	}
	return active.Peers()
}

// PeerCount delegates to the active backend.
func (s *SwitcherServer) PeerCount() int {
	s.mu.RLock()
	active := s.active
	s.mu.RUnlock()
	if active == nil {
		return 0
	}
	return active.PeerCount()
}

// AddPeer delegates to the active backend.
func (s *SwitcherServer) AddPeer(raw string) error {
	s.mu.RLock()
	active := s.active
	stopped := s.stopped
	s.mu.RUnlock()
	if stopped {
		return p2p.ErrServerStopped
	}
	if active == nil {
		return ErrBackendSwapping
	}
	return active.AddPeer(raw)
}

// BootstrapPeers returns a snapshot of the Libp2pServer bootstrap peer multiaddrs:
// operator-configured libp2p bootstrap peers plus configured legacy Seeders migrated
// during spork cutover. These identities are exempt from per-origin inbound caps.
func (s *SwitcherServer) BootstrapPeers() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.cfg.Libp2p.BootstrapPeers...)
}

// DialHints returns a snapshot of the Libp2pServer dial-hint multiaddrs: connected,
// recently seen and discovery-table legacy peers migrated during spork cutover. They
// are dialed but remain subject to per-origin inbound caps (LUP-179).
func (s *SwitcherServer) DialHints() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.cfg.Libp2p.DialHints...)
}
