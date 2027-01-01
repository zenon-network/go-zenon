// Package node implements Layer 9 full-node orchestration, configuration overlay
// and secret redaction, OS data-directory flock locking, reverse-topological
// lifecycle management, and deterministic multi-node integration harnesses
// (spec/02 §6–§7, spec/08 §4.1, OWNERSHIP.tsv line 23).
package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/zenon-network/go-zenon/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/p2p"
	"github.com/zenon-network/go-zenon/internal/p2p/switcher"
	"github.com/zenon-network/go-zenon/internal/pow"
	"github.com/zenon-network/go-zenon/internal/rpc"
)

const (
	// DefaultConfigFilename is the default node configuration file under DataPath.
	DefaultConfigFilename = "config.json"

	// RedactedSecret is emitted in place of Producer.Password whenever a Config
	// or ProducerConfig is formatted or logged (spec/08 §4.1).
	RedactedSecret = "[redacted]"

	// DefaultNodeSharedCacheBytes is the default Pebble SharedCache capacity for a
	// full node (160 MiB, keeping steady-state RSS comfortably under 400 MB; P7-16).
	DefaultNodeSharedCacheBytes int64 = 160 << 20
	// DefaultNodeHotCacheBytes is the default HotStateCache capacity for a full node (32 MiB; P7-16).
	DefaultNodeHotCacheBytes int64 = 32 << 20

	// Primary nom DB Pebble defaults (P7-16).
	DefaultNomMemTableBytes               uint64 = 32 << 20
	DefaultNomMemTableStopWritesThreshold        = 3
	DefaultNomMaxOpenFiles                       = 1024

	// Auxiliary DB Pebble defaults for cache, consensus, network, and libp2p-peerstore (P7-16).
	// Total MaxOpenFiles across nom + 4 aux DBs = 1024 + 4*128 = 1536 < 2048 RLIMIT_NOFILE.
	DefaultAuxMemTableBytes               uint64 = 4 << 20
	DefaultAuxMemTableStopWritesThreshold        = 2
	DefaultAuxMaxOpenFiles                       = 128

	maxConfigJSONDepth = 32
)

// Config sentinel errors.
var (
	ErrInvalidConfigJSON = errors.New("node: invalid config JSON")
	ErrInvalidConfig     = errors.New("node: invalid configuration")
)

// ProducerConfig configures Pillar block production key unlocking (spec/08 §4.1).
// Password is ALWAYS masked as "[redacted]" in String() and GoString().
type ProducerConfig struct {
	Address     string `json:"Address"`
	Index       uint32 `json:"Index"`
	KeyFilePath string `json:"KeyFilePath"`
	Password    string `json:"Password"`
}

// String formats ProducerConfig with Password strictly redacted as "[redacted]".
func (p ProducerConfig) String() string {
	pw := ""
	if p.Password != "" {
		pw = RedactedSecret
	}
	return fmt.Sprintf("ProducerConfig{Address:%q Index:%d KeyFilePath:%q Password:%q}",
		p.Address, p.Index, p.KeyFilePath, pw)
}

// GoString implements fmt.GoStringer so %#v never leaks Password.
func (p ProducerConfig) GoString() string {
	return p.String()
}

// RPCConfig configures HTTP and WebSocket JSON-RPC 2.0 endpoints (spec/08 §4.1).
type RPCConfig struct {
	EnableHTTP                bool     `json:"EnableHTTP"`
	EnableWS                  bool     `json:"EnableWS"`
	HTTPHost                  string   `json:"HTTPHost"`
	HTTPPort                  int      `json:"HTTPPort"`
	WSHost                    string   `json:"WSHost"`
	WSPort                    int      `json:"WSPort"`
	Endpoints                 []string `json:"Endpoints"`
	HTTPVirtualHosts          []string `json:"HTTPVirtualHosts"`
	HTTPCors                  []string `json:"HTTPCors"`
	WSOrigins                 []string `json:"WSOrigins"`
	MaxSubscriptionsPerConn   int      `json:"MaxSubscriptionsPerConn"`
	MaxSubscriptions          int      `json:"MaxSubscriptions"`
	MaxWSConnectionsPerIP     int      `json:"MaxWSConnectionsPerIP"`
	MaxConcurrentHTTPRequests int      `json:"MaxConcurrentHTTPRequests"`
	MaxConcurrentWSRequests   int      `json:"MaxConcurrentWSRequests"`
	MaxHTTPConnections        int      `json:"MaxHTTPConnections"`
	MaxWSConnections          int      `json:"MaxWSConnections"`
}

// ToServerConfig converts RPCConfig into internal/rpc.Config.
func (r RPCConfig) ToServerConfig() rpc.Config {
	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = r.EnableHTTP
	cfg.EnableWS = r.EnableWS
	if r.HTTPHost != "" {
		cfg.HTTPHost = r.HTTPHost
	}
	cfg.HTTPPort = r.HTTPPort
	if r.WSHost != "" {
		cfg.WSHost = r.WSHost
	}
	cfg.WSPort = r.WSPort
	if r.Endpoints != nil {
		cfg.Endpoints = slices.Clone(r.Endpoints)
	}
	if r.HTTPVirtualHosts != nil {
		cfg.HTTPVirtualHosts = slices.Clone(r.HTTPVirtualHosts)
	}
	if r.HTTPCors != nil {
		cfg.HTTPCors = slices.Clone(r.HTTPCors)
	}
	if r.WSOrigins != nil {
		cfg.WSOrigins = slices.Clone(r.WSOrigins)
	}
	if r.MaxSubscriptionsPerConn > 0 {
		cfg.MaxSubscriptionsPerConn = r.MaxSubscriptionsPerConn
	}
	if r.MaxSubscriptions > 0 {
		cfg.MaxSubscriptions = r.MaxSubscriptions
	}
	cfg.MaxWSConnectionsPerIP = r.MaxWSConnectionsPerIP
	if r.MaxConcurrentHTTPRequests > 0 {
		cfg.MaxConcurrentHTTPRequest = r.MaxConcurrentHTTPRequests
	}
	if r.MaxConcurrentWSRequests > 0 {
		cfg.MaxConcurrentWSRequests = r.MaxConcurrentWSRequests
	}
	if r.MaxHTTPConnections > 0 {
		cfg.MaxHTTPConnections = r.MaxHTTPConnections
	}
	if r.MaxWSConnections > 0 {
		cfg.MaxWSConnections = r.MaxWSConnections
	}
	return cfg
}

// NetConfig configures Legacy DevP2P and Modern libp2p networking (spec/08 §4.1).
type NetConfig struct {
	ListenHost        string   `json:"ListenHost"`
	ListenPort        int      `json:"ListenPort"`
	P2PBackend        string   `json:"P2PBackend"`
	MinPeers          int      `json:"MinPeers"`
	MinConnectedPeers int      `json:"MinConnectedPeers"`
	MaxPeers          int      `json:"MaxPeers"`
	MaxPendingPeers   int      `json:"MaxPendingPeers"`
	Seeders           []string `json:"Seeders"`
	BootstrapPeers    []string `json:"BootstrapPeers"`
	NATPortMap        bool     `json:"NATPortMap"`
	// PeerstoreDir configures the persistent peerstore DB path.
	// Nil defaults to <DataPath>/network; pointer to "" disables disk persistence.
	PeerstoreDir *string `json:"PeerstoreDir,omitempty"`
}

// Config is the complete Zenon full-node configuration schema (spec/08 §4.1).
type Config struct {
	DataPath         string          `json:"DataPath"`
	WalletPath       string          `json:"WalletPath"`
	GenesisFile      string          `json:"GenesisFile"`
	Name             string          `json:"Name"`
	LogLevel         string          `json:"LogLevel"`
	PlasmaProfile    string          `json:"PlasmaProfile,omitempty"`
	SharedCacheBytes int64           `json:"SharedCacheBytes,omitempty"`
	HotCacheBytes    int64           `json:"HotCacheBytes,omitempty"`
	Producer         *ProducerConfig `json:"Producer"`
	RPC              RPCConfig       `json:"RPC"`
	Net              NetConfig       `json:"Net"`
}

// DefaultDataPath returns the platform-native default Zenon data directory
// (spec/08 §4.1):
//   - darwin:  ~/Library/znn
//   - windows: %LOCALAPPDATA%\znn
//   - linux/other: ~/.znn
func DefaultDataPath() string {
	return defaultDataPathForOS(runtime.GOOS, os.UserHomeDir, os.Getenv)
}

func defaultDataPathForOS(goos string, homeFn func() (string, error), getenv func(string) string) string {
	home, _ := homeFn()
	switch goos {
	case "darwin":
		if home != "" {
			return filepath.Join(home, "Library", "znn")
		}
		return filepath.Join("Library", "znn")
	case "windows":
		if local := getenv("LOCALAPPDATA"); local != "" {
			return filepath.Join(local, "znn")
		}
		if home != "" {
			return filepath.Join(home, "AppData", "Local", "znn")
		}
		return "znn"
	default:
		if home != "" {
			return filepath.Join(home, ".znn")
		}
		return ".znn"
	}
}

// ExpandPath expands a leading "~" or "~/" against the current user's home
// directory without mutating non-tilde paths.
func ExpandPath(p string) string {
	if p == "" {
		return ""
	}
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// DefaultConfig returns a Config populated with every canonical spec/08 §4.1 default.
func DefaultConfig() *Config {
	dataPath := DefaultDataPath()
	seeders := make([]string, len(p2p.DefaultSeeders))
	copy(seeders, p2p.DefaultSeeders)
	return &Config{
		DataPath:   dataPath,
		WalletPath: filepath.Join(dataPath, "wallet"),
		Name:       p2p.DefaultNodeName,
		LogLevel:   "info",
		Producer:   nil,
		RPC: RPCConfig{
			EnableHTTP:                true,
			EnableWS:                  true,
			HTTPHost:                  rpc.DefaultHTTPHost,
			HTTPPort:                  rpc.DefaultHTTPPort,
			WSHost:                    rpc.DefaultWSHost,
			WSPort:                    rpc.DefaultWSPort,
			HTTPVirtualHosts:          []string{"localhost"},
			HTTPCors:                  nil,
			WSOrigins:                 nil,
			MaxSubscriptionsPerConn:   rpc.DefaultMaxSubsPerConn,
			MaxSubscriptions:          rpc.DefaultMaxSubsGlobal,
			MaxWSConnectionsPerIP:     0,
			MaxConcurrentHTTPRequests: rpc.DefaultMaxConcurrentHTTPRequests,
			MaxConcurrentWSRequests:   rpc.DefaultMaxConcurrentWSRequests,
			MaxHTTPConnections:        rpc.DefaultMaxHTTPConnections,
			MaxWSConnections:          rpc.DefaultMaxWSConnections,
		},
		Net: NetConfig{
			ListenHost:        p2p.DefaultListenHost,
			ListenPort:        p2p.DefaultListenPort,
			P2PBackend:        "",
			MinPeers:          p2p.DefaultMinPeers,
			MinConnectedPeers: p2p.DefaultMinConnectedPeers,
			MaxPeers:          p2p.DefaultMaxPeers,
			MaxPendingPeers:   p2p.DefaultMaxPendingPeers,
			Seeders:           seeders,
			BootstrapPeers:    slices.Clone(p2p.DefaultBootstrapPeers),
			NATPortMap:        false,
			PeerstoreDir:      nil,
		},
	}
}

// Clone returns a deep copy of c.
func (c *Config) Clone() *Config {
	if c == nil {
		return DefaultConfig()
	}
	cp := *c
	if c.Producer != nil {
		p := *c.Producer
		cp.Producer = &p
	}
	if c.RPC.Endpoints != nil {
		cp.RPC.Endpoints = slices.Clone(c.RPC.Endpoints)
	}
	if c.RPC.HTTPVirtualHosts != nil {
		cp.RPC.HTTPVirtualHosts = slices.Clone(c.RPC.HTTPVirtualHosts)
	}
	if c.RPC.HTTPCors != nil {
		cp.RPC.HTTPCors = slices.Clone(c.RPC.HTTPCors)
	}
	if c.RPC.WSOrigins != nil {
		cp.RPC.WSOrigins = slices.Clone(c.RPC.WSOrigins)
	}
	if c.Net.Seeders != nil {
		cp.Net.Seeders = append([]string(nil), c.Net.Seeders...)
	}
	if c.Net.BootstrapPeers != nil {
		cp.Net.BootstrapPeers = append([]string(nil), c.Net.BootstrapPeers...)
	}
	if c.Net.PeerstoreDir != nil {
		s := *c.Net.PeerstoreDir
		cp.Net.PeerstoreDir = &s
	}
	return &cp
}

// Redacted returns a deep copy of c with Producer.Password replaced by "[redacted]"
// (when non-empty) so it is safe to marshal or log.
func (c *Config) Redacted() *Config {
	cp := c.Clone()
	if cp.Producer != nil && cp.Producer.Password != "" {
		cp.Producer.Password = RedactedSecret
	}
	return cp
}

// String renders c as a JSON summary with Producer.Password redacted as "[redacted]".
func (c *Config) String() string {
	if c == nil {
		return "<nil>"
	}
	b, err := json.Marshal(c.Redacted())
	if err != nil {
		return fmt.Sprintf("Config{Name:%q DataPath:%q}", c.Name, c.DataPath)
	}
	return string(b)
}

// GoString implements fmt.GoStringer so %#v never leaks Producer.Password.
func (c *Config) GoString() string {
	return c.String()
}

// OverlayConfigJSON parses raw JSON (case-insensitive keys) and overlays any
// present fields onto base without clobbering unspecified defaults.
func OverlayConfigJSON(base *Config, raw []byte) error {
	if base == nil {
		return fmt.Errorf("%w: nil base config", ErrInvalidConfig)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fmt.Errorf("%w: empty config JSON", ErrInvalidConfigJSON)
	}
	if err := jsonx.CheckDepth(trimmed, maxConfigJSONDepth); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidConfigJSON, err)
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("%w: config JSON must be an object", ErrInvalidConfigJSON)
	}

	origDataPath := base.DataPath
	origWalletPath := base.WalletPath

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(base); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidConfigJSON, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("%w: unexpected trailing data", ErrInvalidConfigJSON)
	}

	// If DataPath changed in the overlay while WalletPath stayed at the old default,
	// keep WalletPath anchored under the new DataPath unless explicitly overridden.
	if base.DataPath != origDataPath && base.WalletPath == origWalletPath {
		base.WalletPath = filepath.Join(base.DataPath, "wallet")
	}
	base.Normalize()
	return base.Validate()
}

// LoadConfig loads configuration starting from DefaultConfig() and overlaying:
//   - explicit configPath if non-empty (must exist and be valid JSON), OR
//   - <dataPathOverride>/config.json (or <DefaultDataPath>/config.json) if present on disk.
func LoadConfig(configPath, dataPathOverride string) (*Config, error) {
	cfg := DefaultConfig()
	if dataPathOverride != "" {
		cfg.DataPath = ExpandPath(dataPathOverride)
		cfg.WalletPath = filepath.Join(cfg.DataPath, "wallet")
	}

	if configPath != "" {
		p := ExpandPath(configPath)
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("node: reading config %q: %w", p, err)
		}
		if err := OverlayConfigJSON(cfg, raw); err != nil {
			return nil, err
		}
		return cfg, nil
	}

	defaultFile := filepath.Join(cfg.DataPath, DefaultConfigFilename)
	raw, err := os.ReadFile(defaultFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg.Normalize()
			return cfg, cfg.Validate()
		}
		return nil, fmt.Errorf("node: reading config %q: %w", defaultFile, err)
	}
	if err := OverlayConfigJSON(cfg, raw); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Normalize expands "~" prefixes and applies structural path defaults.
func (c *Config) Normalize() {
	if c == nil {
		return
	}
	if c.DataPath == "" {
		c.DataPath = DefaultDataPath()
	}
	c.DataPath = filepath.Clean(ExpandPath(c.DataPath))

	if c.WalletPath == "" {
		c.WalletPath = filepath.Join(c.DataPath, "wallet")
	} else {
		c.WalletPath = filepath.Clean(ExpandPath(c.WalletPath))
	}

	if c.GenesisFile != "" {
		c.GenesisFile = filepath.Clean(ExpandPath(c.GenesisFile))
	}
	if c.Producer != nil && c.Producer.KeyFilePath != "" {
		c.Producer.KeyFilePath = filepath.Clean(ExpandPath(c.Producer.KeyFilePath))
	}
	if c.Net.PeerstoreDir != nil && *c.Net.PeerstoreDir != "" {
		expanded := filepath.Clean(ExpandPath(*c.Net.PeerstoreDir))
		c.Net.PeerstoreDir = &expanded
	}
	if c.Name == "" {
		c.Name = p2p.DefaultNodeName
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
}

// parseNodeLogLevel parses a node config LogLevel string, accepting all
// common.ParseLogLevel levels plus "trace" (case-insensitive, mapped to
// common.LevelDebug; P7-33) and gracefully defaulting unknown names (e.g.
// "verbose", "nonsense") to common.LevelInfo instead of failing startup (P7-39).
func parseNodeLogLevel(s string) (common.LogLevel, error) {
	if strings.EqualFold(strings.TrimSpace(s), "trace") {
		return common.LevelDebug, nil
	}
	lvl, err := common.ParseLogLevel(s)
	if err != nil {
		return common.LevelInfo, nil
	}
	return lvl, nil
}

// Validate checks configuration bounds and enum values.
func (c *Config) Validate() error {
	if c == nil {
		return fmt.Errorf("%w: nil config", ErrInvalidConfig)
	}
	if _, err := parseNodeLogLevel(c.LogLevel); err != nil {
		return fmt.Errorf("%w: log level %q: %v", ErrInvalidConfig, c.LogLevel, err)
	}
	backend := strings.ToLower(strings.TrimSpace(c.Net.P2PBackend))
	switch backend {
	case "", switcher.ModeAuto, switcher.ModeLegacy, switcher.ModeLibp2p:
	default:
		return fmt.Errorf("%w: unsupported P2PBackend %q", ErrInvalidConfig, c.Net.P2PBackend)
	}
	if c.Net.ListenPort < 0 || c.Net.ListenPort > 65535 {
		return fmt.Errorf("%w: invalid Net.ListenPort %d", ErrInvalidConfig, c.Net.ListenPort)
	}
	if c.RPC.HTTPPort < 0 || c.RPC.HTTPPort > 65535 {
		return fmt.Errorf("%w: invalid RPC.HTTPPort %d", ErrInvalidConfig, c.RPC.HTTPPort)
	}
	if c.RPC.WSPort < 0 || c.RPC.WSPort > 65535 {
		return fmt.Errorf("%w: invalid RPC.WSPort %d", ErrInvalidConfig, c.RPC.WSPort)
	}
	if c.Net.MaxPeers < 0 || c.Net.MaxPendingPeers < 0 || c.Net.MinPeers < 0 || c.Net.MinConnectedPeers < 0 {
		return fmt.Errorf("%w: negative peer limit", ErrInvalidConfig)
	}
	if c.SharedCacheBytes < 0 || c.HotCacheBytes < 0 {
		return fmt.Errorf("%w: negative cache size", ErrInvalidConfig)
	}
	if prof := strings.TrimSpace(c.PlasmaProfile); prof != "" {
		if _, ok := pow.PlasmaVariablesForProfile(prof); !ok {
			return fmt.Errorf("%w: unsupported PlasmaProfile %q (want default, flat, stress, or high)", ErrInvalidConfig, c.PlasmaProfile)
		}
	}
	return nil
}

// EffectivePeerstoreDir returns the resolved Legacy nodeDB directory, or "" when
// disk peerstore persistence is explicitly disabled via PeerstoreDir == "".
func (c *Config) EffectivePeerstoreDir() string {
	if c == nil {
		return ""
	}
	if c.Net.PeerstoreDir != nil {
		return *c.Net.PeerstoreDir
	}
	return filepath.Join(c.DataPath, "network")
}

// EffectiveLibp2pPeerstoreDir returns the resolved libp2p peerDB directory
// (<DataPath>/network/libp2p-peerstore by default per spec/08 §1.3), or "" when
// disk peerstore persistence is explicitly disabled via PeerstoreDir == "".
func (c *Config) EffectiveLibp2pPeerstoreDir() string {
	base := c.EffectivePeerstoreDir()
	if base == "" {
		return ""
	}
	return filepath.Join(base, "libp2p-peerstore")
}
