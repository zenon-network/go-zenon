package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/points"
	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/legacy"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/libp2p"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/switcher"
	"github.com/zenon-network/go-zenon-v1/internal/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/storage/pebble"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

// Default build metadata (overridable via Options or ldflags).
const (
	DefaultVersion       = "0.0.1-v1"
	DefaultCommit        = "clean-room"
	plasmaProfileMetaKey = "node:plasma_profile"
)

// Node lifecycle sentinel errors.
var (
	ErrNodeAlreadyRunning             = errors.New("node: already running")
	ErrNodeStopped                    = errors.New("node: stopped")
	ErrMissingGenesis                 = errors.New("node: genesis config or GenesisFile required for fresh data directory")
	ErrMissingGenesisSporkAddress     = errors.New("node: persisted genesis spork address metadata is missing or invalid")
	ErrGenesisMismatch                = errors.New("node: supplied genesis config does not match persisted height-1 genesis")
	ErrAlphanetPlasmaProfileForbidden = errors.New("node: non-default PlasmaProfile is forbidden on Alphanet mainnet")
	ErrPlasmaProfileMismatch          = errors.New("node: PlasmaProfile does not match persisted store metadata")
	ErrPlasmaProfileConflict          = errors.New("node: non-default PlasmaProfile cannot be combined with explicit Options.Params")
)

// ResolveBuildCommit returns explicit when it is non-empty and differs from
// DefaultCommit; otherwise it extracts the Go VCS revision embedded by
// `go build` (12-char hex + "-dirty" when modified), falling back to
// DefaultCommit when VCS build metadata is unavailable.
func ResolveBuildCommit(explicit string) string {
	trimmed := strings.TrimSpace(explicit)
	if trimmed != "" && trimmed != DefaultCommit {
		return trimmed
	}
	info, ok := debug.ReadBuildInfo()
	if !ok || info == nil {
		return DefaultCommit
	}
	var rev string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = strings.TrimSpace(s.Value)
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return DefaultCommit
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if dirty {
		rev += "-dirty"
	}
	return rev
}

// Options configures optional runtime overrides when constructing a Node.
type Options struct {
	// GenesisConfig optionally supplies an in-memory genesis config instead of
	// reading Config.GenesisFile from disk.
	GenesisConfig *genesis.GenesisConfig
	// Params optionally overrides protocol parameters (defaults to AlphanetParams
	// adjusted for genesis ChainIdentifier / Timestamp / SporkAddress).
	Params *common.ProtocolParams
	// ProducerKey optionally supplies an already-unlocked Ed25519 producer KeyPair
	// (useful for deterministic tests and devnets).
	ProducerKey *wallet.KeyPair
	// NetKey optionally supplies an in-memory secp256k1 P2P PrivateKey instead of
	// loading/creating <DataPath>/network-private-key.
	NetKey *p2p.PrivateKey
	// Clock supplies deterministic or wall-clock time (defaults to RealClock).
	Clock common.Clock
	// LogWriter is the destination for RingLogger (defaults to os.Stderr).
	LogWriter io.Writer
	// SharedCacheBytes configures Pebble SharedCache capacity (defaults to 160 MiB;
	// overrides Config.SharedCacheBytes when > 0).
	SharedCacheBytes int64
	// HotCacheBytes configures HotStateCache capacity (defaults to 32 MiB;
	// overrides Config.HotCacheBytes when > 0 and is capped by effective SharedCacheBytes).
	HotCacheBytes int64
	// PebbleMemTableBytes configures the primary nom DB Pebble memtable size
	// (defaults to 32 MiB) and clamps auxiliary DB memtables (default 4 MiB) when smaller.
	PebbleMemTableBytes uint64
	// DisableDiscovery disables UDP Discovery v4 and libp2p Kademlia DHT (ideal for local tests).
	DisableDiscovery bool
	// DisableP2P skips starting the P2P SwitcherServer (keeps ProtocolManager active).
	DisableP2P bool
	// DisableAutoSlotLoop disables the background wall-clock Pillar slot timer loop
	// (slots can still be driven explicitly via PillarWorker.ProduceSlot / SubmitSlot).
	DisableAutoSlotLoop bool
	// SporkPollInterval overrides P2P SwitcherServer's Libp2pSpork poll cadence (default 1s).
	SporkPollInterval time.Duration
	// UncommittedUserBlockTTL configures AccountPool's post-DynamicPlasmaSpork
	// stalled uncommitted user-block head TTL in momentums:
	//   - 0 (default): uses chain.DefaultUncommittedUserBlockTTL (360 momentums).
	//   - < 0: disables automatic TTL eviction.
	//   - > 0: explicit momentum TTL threshold.
	UncommittedUserBlockTTL int
	// Version and Commit populate stats.processInfo.
	Version string
	Commit  string
}

// Node is the Layer 9 Zenon full-node orchestrator (OWNERSHIP.tsv line 23).
//
// Lock discipline:
//   - lifecycleMu (L0): serializes Start() and Stop() transitions ONLY.
//   - stateMu (leaf): held ONLY briefly to read, publish, or clear subsystem
//     pointers; NEVER held across any blocking Start()/Stop()/Close()/Unref()
//     call so in-flight HTTP/WS RPC handlers never deadlock with Node.Stop().
//
// Strict Start() order (spec/02 §6):
//
//	flock -> RingLogger -> Pebble/Storage -> Genesis/Chain -> Consensus -> Wallet -> RPC -> Pillar -> Protocol/P2P
//
// Strict idempotent reverse-topological Stop() order (OWNERSHIP.tsv line 23):
//
//	Pillar -> RPC (5s graceful) -> Protocol/P2P -> Consensus -> Wallet -> Chain/Pebble -> SharedCache.Unref -> RingLogger -> flock
type Node struct {
	cfg     *Config
	opts    Options
	clock   common.Clock
	version string
	commit  string

	lifecycleMu sync.Mutex   // L0: serializes Start/Stop transitions only
	stateMu     sync.RWMutex // leaf: guards pointer reads/writes only (never held across blocking calls)
	started     bool
	stopped     bool

	fatalOnce sync.Once
	fatalCh   chan struct{}
	fatalErr  error

	// Owned subsystems in startup order:
	dirLock       *dirLock
	logger        *common.RingLogger
	sharedCache   *pebble.SharedCache
	hotCache      *storage.HotStateCache
	nomDB         *pebble.DB
	cacheDB       *pebble.DB
	consensusDB   *pebble.DB
	networkDB     *pebble.DB
	peerstoreDB   *pebble.DB
	nomStore      *storage.VersionedStore
	chainCache    *cache.ChainCache
	params        *common.ProtocolParams
	sporkIdx      *chain.SporkIndex
	timeIdx       *chain.TimestampIndex
	delegIdx      *chain.DelegationIndex
	accountPool   *chain.AccountPool
	momentumPool  *chain.MomentumPool
	genesisHash   types.Hash
	electionStore *election.ElectionStore
	pointStore    *points.PointStore
	legacyDpos    *engine.LegacyDposV1
	consensus     *engine.ConsensusSwitcher
	supervisor    *supervisor.Supervisor
	momentumVM    *supervisor.MomentumVM
	walletMgr     *wallet.Manager
	producerKey   *wallet.KeyPair
	ownsProdKey   bool
	netKey        *p2p.PrivateKey
	ownsNetKey    bool
	selfNodeID    p2p.NodeID
	protoMgr      *protocol.ProtocolManager
	p2pServer     *switcher.SwitcherServer
	rpcServer     *rpc.Server
	pillarWorker  *pillar.PillarWorker
	slotTG        *common.TaskGroup
}

// New constructs an unstarted Node validated against cfg and opts.
func New(cfg *Config, opts Options) (*Node, error) {
	if cfg == nil {
		cfg = DefaultConfig()
	} else {
		cfg = cfg.Clone()
	}
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	clk := opts.Clock
	if clk == nil {
		clk = common.NewRealClock()
	}
	ver := opts.Version
	if ver == "" {
		ver = DefaultVersion
	}
	commit := ResolveBuildCommit(opts.Commit)

	return &Node{
		cfg:     cfg,
		opts:    opts,
		clock:   clk,
		version: ver,
		commit:  commit,
		fatalCh: make(chan struct{}),
	}, nil
}

// Start initializes and launches every Zenon subsystem in strict topological
// order (protocol/P2P ALWAYS starts last). On any error, all partially started
// resources are torn down in reverse topological order before returning.
func (n *Node) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	n.lifecycleMu.Lock()
	defer n.lifecycleMu.Unlock()

	if n.started {
		return ErrNodeAlreadyRunning
	}
	if n.stopped {
		return ErrNodeStopped
	}

	if err := n.startLocked(ctx); err != nil {
		_ = n.stopLocked()
		return err
	}
	n.started = true
	return nil
}

func (n *Node) startLocked(ctx context.Context) error {
	// 1. Acquire singleton DataPath .lock flock.
	lk, err := acquireDirLock(n.cfg.DataPath)
	if err != nil {
		return err
	}
	n.dirLock = lk

	// 2. Initialize RingLogger and raise RLIMIT_NOFILE toward 2048 FDs.
	lvl, err := parseNodeLogLevel(n.cfg.LogLevel)
	if err != nil {
		return err
	}
	logOut := n.opts.LogWriter
	if logOut == nil {
		logOut = os.Stderr
	}
	ringLog := common.NewRingLogger(logOut, lvl)
	n.stateMu.Lock()
	n.logger = ringLog
	n.stateMu.Unlock()
	_, _ = pebble.RaiseNoFileLimit(pebble.DefaultMaxOpenFiles)
	ringLog.Info("starting zenon node", "name", n.cfg.Name, "dataPath", n.cfg.DataPath)

	// 3. Open Pebble v2 SharedCache + separately sized nom and auxiliary DBs (P7-16).
	pebbleLogger := &pebble.FuncLogger{
		Error: func(format string, args ...interface{}) {
			if ringLog != nil {
				ringLog.Error("pebble error", "msg", fmt.Sprintf(format, args...))
			}
		},
		Fatal: func(format string, args ...interface{}) {
			msg := fmt.Sprintf(format, args...)
			if ringLog != nil {
				ringLog.Crit("pebble fatal", "msg", msg)
			}
			n.recordFatalError(fmt.Errorf("%w: pebble fatal: %s", chain.ErrCanonicalStateUncertain, msg))
		},
	}

	sizing := resolvePebbleSizing(n.cfg, n.opts, nil, pebbleLogger)
	n.sharedCache = pebble.NewSharedCache(sizing.sharedCacheBytes)
	sizing.nomCfg.SharedCache = n.sharedCache
	sizing.auxCfg.SharedCache = n.sharedCache

	n.nomDB, err = pebble.Open(filepath.Join(n.cfg.DataPath, "nom"), sizing.nomCfg)
	if err != nil {
		return fmt.Errorf("node: open nom pebble DB: %w", err)
	}
	n.cacheDB, err = pebble.Open(filepath.Join(n.cfg.DataPath, "cache"), sizing.auxCfg)
	if err != nil {
		return fmt.Errorf("node: open cache pebble DB: %w", err)
	}
	n.consensusDB, err = pebble.Open(filepath.Join(n.cfg.DataPath, "consensus"), sizing.auxCfg)
	if err != nil {
		return fmt.Errorf("node: open consensus pebble DB: %w", err)
	}
	if peerDir := n.cfg.EffectivePeerstoreDir(); peerDir != "" {
		n.networkDB, err = pebble.Open(peerDir, sizing.auxCfg)
		if err != nil {
			return fmt.Errorf("node: open network pebble DB: %w", err)
		}
	}
	if lp2pDir := n.cfg.EffectiveLibp2pPeerstoreDir(); lp2pDir != "" {
		n.peerstoreDB, err = pebble.Open(lp2pDir, sizing.auxCfg)
		if err != nil {
			return fmt.Errorf("node: open libp2p-peerstore pebble DB: %w", err)
		}
	}

	n.hotCache = storage.NewHotStateCache(sizing.hotCacheBytes)

	nomStore, err := storage.NewVersionedStore(n.nomDB.AsKVEngine(), nomVersionedOptions(n.hotCache))
	if err != nil {
		return fmt.Errorf("node: open nom VersionedStore: %w", err)
	}
	n.stateMu.Lock()
	n.nomStore = nomStore
	n.stateMu.Unlock()

	chainCache, err := cache.NewChainCache(n.cacheDB.AsKVEngine())
	if err != nil {
		return fmt.Errorf("node: open ChainCache: %w", err)
	}
	n.stateMu.Lock()
	n.chainCache = chainCache
	n.stateMu.Unlock()

	// 4. Resolve Genesis + ProtocolParams + Chain pools & O(1) materialized indexes.
	genCfg, err := n.loadGenesisConfig()
	if err != nil {
		return err
	}
	params, err := n.resolveParams(genCfg)
	if err != nil {
		return err
	}
	n.stateMu.Lock()
	n.params = params
	n.stateMu.Unlock()

	if err := n.initGenesisIfNeeded(genCfg, params); err != nil {
		return err
	}

	sporkIdx := chain.NewSporkIndex(params)
	timeIdx := chain.NewTimestampIndex()
	delegIdx := chain.NewDelegationIndex()
	accountPool := chain.NewAccountPoolWithConfig(chain.AccountPoolConfig{
		Stable:                  nomStore,
		UncommittedUserBlockTTL: n.opts.UncommittedUserBlockTTL,
	})

	momentumPool, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:        nomStore,
		ChainCache:      chainCache,
		SporkIndex:      sporkIdx,
		TimestampIndex:  timeIdx,
		DelegationIndex: delegIdx,
		AccountPool:     accountPool,
		Params:          params,
	})
	if err != nil {
		return fmt.Errorf("node: init MomentumPool: %w", err)
	}

	// Resolve height-1 genesis hash from canonical store.
	var genesisHash types.Hash
	if m1Store, rel := momentumPool.GetFrontierMomentumStore(); m1Store != nil {
		m1, m1Err := m1Store.ByHeight(1)
		rel()
		if m1Err != nil {
			_ = momentumPool.Close()
			return fmt.Errorf("node: load height-1 genesis momentum: %w", m1Err)
		}
		if m1 != nil {
			genesisHash = m1.Hash
		}
	}

	n.stateMu.Lock()
	n.sporkIdx = sporkIdx
	n.timeIdx = timeIdx
	n.delegIdx = delegIdx
	n.accountPool = accountPool
	n.momentumPool = momentumPool
	n.genesisHash = genesisHash
	n.stateMu.Unlock()

	// 5. Consensus (ElectionStore, PointStore, LegacyDposV1, ConsensusSwitcher) + Full VM.
	ticker := election.NewTickerFromParams(params)
	electionStore, err := election.NewElectionStore(n.consensusDB.AsKVEngine(), election.DefaultLRUCap)
	if err != nil {
		return fmt.Errorf("node: init ElectionStore: %w", err)
	}
	pointStore, err := points.NewPointStore(
		n.consensusDB.AsKVEngine(),
		electionStore,
		ticker,
		delegIdx,
		momentumPool,
		election.DefaultLRUCap,
	)
	if err != nil {
		return fmt.Errorf("node: init PointStore: %w", err)
	}
	legacyDpos, err := engine.NewLegacyDposV1(
		electionStore,
		pointStore,
		ticker,
		delegIdx,
		delegIdx,
		momentumPool,
	)
	if err != nil {
		return fmt.Errorf("node: init LegacyDposV1: %w", err)
	}
	cons, err := engine.NewConsensusSwitcher(legacyDpos, types.ZeroHash, sporkIdx)
	if err != nil {
		return fmt.Errorf("node: init ConsensusSwitcher: %w", err)
	}
	if err := cons.Start(ctx); err != nil {
		return fmt.Errorf("node: start ConsensusSwitcher: %w", err)
	}

	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Registry:   supervisor.NewFullRegistry(params),
		Params:     params,
		EpochStats: cons,
		ChainCache: chainCache,
	})
	mvm := supervisor.NewMomentumVM(sup)

	n.stateMu.Lock()
	n.electionStore = electionStore
	n.pointStore = pointStore
	n.legacyDpos = legacyDpos
	n.consensus = cons
	n.supervisor = sup
	n.momentumVM = mvm
	n.stateMu.Unlock()

	// 6. Wallet & optional Producer Key unlocking.
	if err := os.MkdirAll(n.cfg.WalletPath, 0o700); err != nil {
		return fmt.Errorf("node: create wallet dir %q: %w", n.cfg.WalletPath, err)
	}
	n.walletMgr = wallet.NewManager(n.cfg.WalletPath)
	if err := n.initProducerKey(); err != nil {
		return err
	}

	// Load or generate shared secp256k1 P2P key before building RPC & ProtocolManager.
	var (
		nk         *p2p.PrivateKey
		ownsNetKey bool
	)
	if n.opts.NetKey != nil {
		nk = n.opts.NetKey
	} else {
		keyPath := filepath.Join(n.cfg.DataPath, p2p.NetworkPrivateKeyFilename)
		nk, err = p2p.LoadOrGeneratePrivateKey(keyPath)
		if err != nil {
			return fmt.Errorf("node: load/generate network key: %w", err)
		}
		ownsNetKey = true
	}

	// Construct ProtocolManager (unstarted!) so RPC SubmitTx and PillarWorker can hold
	// direct references while protocol/P2P strictly starts LAST (spec/02 §6).
	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: momentumPool,
		NomStore:     nomStore,
		AccountPool:  accountPool,
		Supervisor:   sup,
		MomentumVM:   mvm,
		SealVerifier: cons,
		Params:       params,
		GenesisHash:  genesisHash,
		MinPeers:     n.cfg.Net.MinPeers,
		Clock:        n.clock,
		Logger:       n.logger,
		OnFatalError: n.recordFatalError,
		// Spill sync reorg candidates next to the chain data, not into a
		// /tmp that may be RAM-backed. The DataPath lock makes it ours alone.
		SpillDir: n.cfg.DataPath,
	})
	if err != nil {
		if ownsNetKey {
			nk.Zeroize()
		}
		return fmt.Errorf("node: init ProtocolManager: %w", err)
	}
	n.stateMu.Lock()
	n.netKey = nk
	n.ownsNetKey = ownsNetKey
	n.selfNodeID = nk.NodeID()
	n.protoMgr = pm
	n.stateMu.Unlock()

	// 7. RPC server (HTTP + RFC 6455 WS).
	rpcCfg := n.cfg.RPC.ToServerConfig()
	rpcCfg.Logger = n.logger
	rpcSrv := rpc.NewServer(rpcCfg, n.buildRPCBackend())
	if err := rpcSrv.Start(ctx); err != nil {
		return fmt.Errorf("node: start RPC server: %w", err)
	}
	n.stateMu.Lock()
	n.rpcServer = rpcSrv
	n.stateMu.Unlock()

	// 8. Pillar worker (if Producer key is configured).
	if n.producerKey != nil {
		pw, err := pillar.NewPillarWorker(pillar.WorkerConfig{
			MomentumPool:   momentumPool,
			AccountPool:    accountPool,
			MomentumVM:     mvm,
			Supervisor:     sup,
			ProducerKey:    n.producerKey,
			Params:         params,
			EpochStats:     cons,
			SealVerifier:   cons,
			Broadcaster:    pm,
			TxBroadcaster:  pm,
			ReadyToProduce: pm.ReadyToProduce,
			Clock:          n.clock,
			OnFatalError:   n.recordFatalError,
		})
		if err != nil {
			return fmt.Errorf("node: init PillarWorker: %w", err)
		}
		if err := pw.Start(ctx, nil); err != nil {
			return fmt.Errorf("node: start PillarWorker: %w", err)
		}
		n.stateMu.Lock()
		n.pillarWorker = pw
		n.stateMu.Unlock()
		if !n.opts.DisableAutoSlotLoop {
			n.startSlotSchedulerLocked(ctx, ticker)
		}
	}

	// 9. Protocol & P2P SwitcherServer — ALWAYS STARTS LAST!
	if err := pm.Start(ctx); err != nil {
		return fmt.Errorf("node: start ProtocolManager: %w", err)
	}
	if !n.opts.DisableP2P {
		if err := n.startP2PLocked(ctx); err != nil {
			return fmt.Errorf("node: start P2P SwitcherServer: %w", err)
		}
	}

	n.logger.Info("zenon node started",
		"height", momentumPool.Height(),
		"genesis", genesisHash.String(),
		"producer", n.producerKey != nil,
	)
	return nil
}

func (n *Node) startP2PLocked(ctx context.Context) error {
	listenAddr := net.JoinHostPort(n.cfg.Net.ListenHost, strconv.Itoa(n.cfg.Net.ListenPort))
	var netEngine storage.KVEngine
	if n.networkDB != nil {
		netEngine = n.networkDB.AsKVEngine()
	}
	var peerDBEngine storage.KVEngine
	if n.peerstoreDB != nil {
		peerDBEngine = n.peerstoreDB.AsKVEngine()
	}

	protos := []p2p.Protocol{n.protoMgr.Protocol()}

	swCfg := switcher.Config{
		Key:     n.netKey,
		Backend: n.cfg.Net.P2PBackend,
		Legacy: legacy.ServerConfig{
			Key:             n.netKey,
			Name:            n.cfg.Name,
			ListenAddr:      listenAddr,
			Protocols:       protos,
			Seeders:         append([]string(nil), n.cfg.Net.Seeders...),
			MinPeers:        n.cfg.Net.MinPeers,
			MaxPeers:        n.cfg.Net.MaxPeers,
			MaxPendingPeers: n.cfg.Net.MaxPendingPeers,
			NodeDBEngine:    netEngine,
			NoDiscovery:     n.opts.DisableDiscovery,
			Clock:           n.clock,
			Logger:          n.logger,
		},
		Libp2p: libp2p.ServerConfig{
			Key:               n.netKey,
			Name:              n.cfg.Name,
			ListenAddr:        listenAddr,
			Protocols:         protos,
			BootstrapPeers:    append([]string(nil), n.cfg.Net.BootstrapPeers...),
			MinConnectedPeers: n.cfg.Net.MinConnectedPeers,
			MaxPeers:          n.cfg.Net.MaxPeers,
			NATPortMap:        n.cfg.Net.NATPortMap,
			PeerDBEngine:      peerDBEngine,
			DisableDHT:        n.opts.DisableDiscovery,
			Clock:             n.clock,
			Logger:            n.logger,
		},
		IsSporkActive: n.isSporkActiveLive,
		PollInterval:  n.opts.SporkPollInterval,
		Logger:        n.logger,
	}

	sw, err := switcher.NewServer(swCfg)
	if err != nil {
		return err
	}
	if err := sw.Start(ctx); err != nil {
		return err
	}
	n.stateMu.Lock()
	n.p2pServer = sw
	n.stateMu.Unlock()
	return nil
}

func (n *Node) isSporkActiveLive(id types.SporkId) bool {
	n.stateMu.RLock()
	mp := n.momentumPool
	n.stateMu.RUnlock()
	if mp == nil {
		return false
	}
	ms, rel := mp.GetFrontierMomentumStore()
	if ms == nil {
		return false
	}
	defer rel()
	return ms.IsSporkActive(id)
}

func (n *Node) startSlotSchedulerLocked(ctx context.Context, ticker election.Ticker) {
	tg := common.NewTaskGroup(ctx)
	n.stateMu.Lock()
	n.slotTG = tg
	n.stateMu.Unlock()

	mp := n.momentumPool
	ps := n.pointStore
	pw := n.pillarWorker
	prodAddr := n.producerKey.Address

	tg.Go(func(loopCtx context.Context) {
		var lastSubmittedSlot uint64
		poll := time.NewTicker(250 * time.Millisecond)
		defer poll.Stop()

		for {
			select {
			case <-loopCtx.Done():
				return
			case <-poll.C:
				now := n.clock.Now()
				nowSec := now.Unix()
				if nowSec < 0 || uint64(nowSec) < ticker.GenesisTs || ticker.BlockTime == 0 {
					continue
				}
				nowUnix := uint64(nowSec)
				tick, err := ticker.ToTick(nowUnix)
				if err != nil {
					continue
				}
				tickStart := ticker.TickStart(tick)
				slotIdx := int((nowUnix - tickStart) / ticker.BlockTime)
				slotStartUnix, slotEndUnix := ticker.SlotBounds(tick, slotIdx)
				if slotStartUnix <= lastSubmittedSlot {
					continue
				}

				ms, rel := mp.GetFrontierMomentumStore()
				if ms == nil {
					continue
				}
				ed, proofBlk, rErr := ps.ResolveElection(ms, tick)
				rel()
				if rErr != nil || ed == nil || proofBlk == nil || slotIdx >= len(ed.Producers) {
					continue
				}
				elected := ed.Producers[slotIdx]
				if elected != prodAddr {
					continue
				}

				lastSubmittedSlot = slotStartUnix
				pw.SubmitSlot(pillar.SlotEvent{
					Producer:  elected,
					StartTime: time.Unix(int64(slotStartUnix), 0).UTC(),
					EndTime:   time.Unix(int64(slotEndUnix), 0).UTC(),
				})
			}
		}
	})
}

// nomVersionedOptions returns the VersionedOptions for the canonical nom store.
func nomVersionedOptions(hot *storage.HotStateCache) storage.VersionedOptions {
	opts := storage.DefaultVersionedOptions()
	opts.FullDelete = true
	opts.StoreForwardPatches = true
	// Flush & fsync every canonical nom commit out of Pebble v2's 32 KiB
	// LogWriter partial-block buffer so confirmed momentums survive SIGKILL,
	// OOM kill, forced exit, and sudden power loss without rolling back.
	opts.SyncWrites = true
	opts.HotCache = hot
	// Skip the rollback prior-value read for nom keys the protocol guarantees
	// are new. DefaultVersionedOptions leaves this nil because the classifier
	// is only valid for the nom key layout.
	opts.KnownNewKey = storage.IsNomKnownNewKey
	return opts
}

type pebbleSizing struct {
	sharedCacheBytes int64
	hotCacheBytes    int64
	nomCfg           pebble.Config
	auxCfg           pebble.Config
}

func resolvePebbleSizing(cfg *Config, opts Options, shared *pebble.SharedCache, logger *pebble.FuncLogger) pebbleSizing {
	// SharedCacheBytes: Options.SharedCacheBytes > Config.SharedCacheBytes > 160 MiB default.
	cacheBytes := DefaultNodeSharedCacheBytes
	if cfg != nil && cfg.SharedCacheBytes > 0 {
		cacheBytes = cfg.SharedCacheBytes
	}
	if opts.SharedCacheBytes > 0 {
		cacheBytes = opts.SharedCacheBytes
	}

	// HotCacheBytes: Options.HotCacheBytes > Config.HotCacheBytes > 32 MiB default,
	// capped at effective SharedCacheBytes whenever SharedCacheBytes is smaller.
	hotBytes := DefaultNodeHotCacheBytes
	if cfg != nil && cfg.HotCacheBytes > 0 {
		hotBytes = cfg.HotCacheBytes
	}
	if opts.HotCacheBytes > 0 {
		hotBytes = opts.HotCacheBytes
	}
	if cacheBytes > 0 && cacheBytes < hotBytes {
		hotBytes = cacheBytes
	}

	// Primary nom DB: 32 MiB memtable (overridable via Options.PebbleMemTableBytes),
	// stop-writes threshold 3, MaxOpenFiles 1024.
	nomCfg := pebble.DefaultConfig(shared)
	nomCfg.MemTableSize = DefaultNomMemTableBytes
	if opts.PebbleMemTableBytes > 0 {
		nomCfg.MemTableSize = opts.PebbleMemTableBytes
	}
	nomCfg.MemTableStopWritesThreshold = DefaultNomMemTableStopWritesThreshold
	nomCfg.MaxOpenFiles = DefaultNomMaxOpenFiles
	if logger != nil {
		nomCfg.Logger = logger
	}

	// Auxiliary DBs (cache, consensus, network, libp2p-peerstore): 4 MiB memtable
	// (clamped when Options.PebbleMemTableBytes is smaller), stop-writes threshold 2,
	// MaxOpenFiles 128 each (total 1024 + 4*128 = 1536 < 2048 RLIMIT_NOFILE).
	auxCfg := pebble.DefaultConfig(shared)
	auxCfg.MemTableSize = DefaultAuxMemTableBytes
	if opts.PebbleMemTableBytes > 0 && opts.PebbleMemTableBytes < auxCfg.MemTableSize {
		auxCfg.MemTableSize = opts.PebbleMemTableBytes
	}
	auxCfg.MemTableStopWritesThreshold = DefaultAuxMemTableStopWritesThreshold
	auxCfg.MaxOpenFiles = DefaultAuxMaxOpenFiles
	if logger != nil {
		auxCfg.Logger = logger
	}

	return pebbleSizing{
		sharedCacheBytes: cacheBytes,
		hotCacheBytes:    hotBytes,
		nomCfg:           nomCfg,
		auxCfg:           auxCfg,
	}
}

func (n *Node) loadGenesisConfig() (*genesis.GenesisConfig, error) {
	if n.opts.GenesisConfig != nil {
		return n.opts.GenesisConfig, nil
	}
	if n.cfg.GenesisFile != "" {
		return genesis.LoadGenesisFile(n.cfg.GenesisFile)
	}
	// If nomStore already has height >= 1 on disk, GenesisFile is optional on restart.
	if n.nomStore != nil && n.nomStore.Height() >= 1 {
		return nil, nil
	}
	// Fresh DataPath with neither GenesisConfig nor GenesisFile configured:
	// fall back to the embedded canonical Alphanet genesis (do NOT silently
	// auto-load <DataPath>/genesis.json unless explicitly configured; P7-14).
	genCfg, err := genesis.LoadEmbeddedAlphanetGenesis()
	if err != nil {
		return nil, fmt.Errorf("node: load embedded alphanet genesis: %w", err)
	}
	return genCfg, nil
}

func canonicalPlasmaProfile(raw string) (string, error) {
	prof := strings.ToLower(strings.TrimSpace(raw))
	if prof == "" {
		return pow.PlasmaProfileDefault, nil
	}
	if _, ok := pow.PlasmaVariablesForProfile(prof); !ok {
		return "", fmt.Errorf("%w: unsupported PlasmaProfile %q", ErrInvalidConfig, raw)
	}
	return prof, nil
}

func (n *Node) resolveParams(genCfg *genesis.GenesisConfig) (*common.ProtocolParams, error) {
	prof, err := canonicalPlasmaProfile(n.cfg.PlasmaProfile)
	if err != nil {
		return nil, err
	}
	if genCfg != nil && genCfg.GenesisTimestampSec < 0 {
		return nil, fmt.Errorf("%w: GenesisTimestampSec %d must be >= 0", common.ErrInvalidProtocolParams, genCfg.GenesisTimestampSec)
	}
	if n.opts.Params != nil {
		if prof != pow.PlasmaProfileDefault {
			return nil, fmt.Errorf("%w: PlasmaProfile %q", ErrPlasmaProfileConflict, n.cfg.PlasmaProfile)
		}
		if err := n.opts.Params.Config().Validate(); err != nil {
			return nil, err
		}
		return n.opts.Params, nil
	}
	pCfg := common.AlphanetParams().Config()
	var (
		sporkBound   bool
		genesisSpork types.Address
	)
	if genCfg != nil {
		if genCfg.ChainIdentifier != 0 {
			pCfg.ChainIdentifier = genCfg.ChainIdentifier
		}
		if genCfg.GenesisTimestampSec > 0 {
			pCfg.GenesisTimestampSec = genCfg.GenesisTimestampSec
		}
		genesisSpork = genesis.EffectiveSporkAddress(genCfg)
		pCfg.SporkAddress = genesisSpork
		sporkBound = true
	} else if n.nomStore != nil && n.nomStore.Height() >= 1 {
		// Restore persisted genesis metadata when reopening an existing DB without GenesisFile.
		// Fail closed if the persisted spork-address binding is missing, unreadable,
		// or malformed rather than silently falling back to Alphanet's default authority.
		rawSpork, sporkErr := n.nomStore.GetMetadata([]byte(genesis.GenesisSporkAddressMetaKey))
		if sporkErr != nil {
			if errors.Is(sporkErr, storage.ErrNotFound) {
				return nil, fmt.Errorf("%w: key %q not found on height-%d store (restart once with the original GenesisFile to verify and re-bind)", ErrMissingGenesisSporkAddress, genesis.GenesisSporkAddressMetaKey, n.nomStore.Height())
			}
			return nil, fmt.Errorf("node: read persisted genesis spork address: %w", sporkErr)
		}
		if len(rawSpork) != types.AddressSize {
			return nil, fmt.Errorf("%w: key %q has invalid length %d (want %d; restore from backup or resync)", ErrMissingGenesisSporkAddress, genesis.GenesisSporkAddressMetaKey, len(rawSpork), types.AddressSize)
		}
		copy(genesisSpork[:], rawSpork)
		pCfg.SporkAddress = genesisSpork
		sporkBound = true

		view := n.nomStore.AcquireView()
		if view != nil {
			ms := chain.NewMomentumStoreReader(view, nil, nil, nil)
			m1, m1Err := ms.ByHeight(1)
			view.Release()
			if m1Err == nil && m1 != nil {
				if m1.ChainIdentifier != 0 {
					pCfg.ChainIdentifier = m1.ChainIdentifier
				}
				if m1.TimestampUnix > math.MaxInt64 {
					return nil, fmt.Errorf("%w: persisted genesis timestamp %d exceeds int64 max", common.ErrInvalidProtocolParams, m1.TimestampUnix)
				}
				if m1.TimestampUnix > 0 {
					pCfg.GenesisTimestampSec = int64(m1.TimestampUnix)
				}
			}
		}
	}
	isAlphanet := pCfg.ChainIdentifier == common.AlphanetParams().ChainIdentifier()
	if prof != pow.PlasmaProfileDefault && isAlphanet {
		return nil, fmt.Errorf("%w: PlasmaProfile %q is not allowed on Alphanet (chainIdentifier=%d); use on-chain Plasma.SetVariables",
			ErrAlphanetPlasmaProfileForbidden, n.cfg.PlasmaProfile, pCfg.ChainIdentifier)
	}
	// On non-Alphanet chains, bind PlasmaProfile to store metadata so restarting
	// a node without the same --plasma-profile flag fails closed instead of
	// silently diverging on fallback Dynamic Plasma consensus parameters.
	if !isAlphanet && n.nomStore != nil && n.nomStore.Height() >= 1 {
		stored := pow.PlasmaProfileDefault
		if rawProf, err := n.nomStore.GetMetadata([]byte(plasmaProfileMetaKey)); err == nil {
			if s := strings.ToLower(strings.TrimSpace(string(rawProf))); s != "" {
				stored = s
			}
		} else if !errors.Is(err, storage.ErrNotFound) {
			return nil, fmt.Errorf("node: read persisted plasma profile: %w", err)
		}
		if stored != prof {
			return nil, fmt.Errorf("%w: configured=%q persisted=%q", ErrPlasmaProfileMismatch, prof, stored)
		}
	}
	if prof != pow.PlasmaProfileDefault {
		vars, _ := pow.PlasmaVariablesForProfile(prof)
		pCfg.DefaultMaxBasePlasmaInMomentum = vars.MaxBasePlasmaInMomentum
		pCfg.DefaultFusedPlasmaTarget = vars.FusedPlasmaTarget
		pCfg.DefaultPowPlasmaTarget = vars.PowPlasmaTarget
		pCfg.DefaultMaxPriceChangePercent = vars.MaxPriceChangePercent
		pCfg.DefaultPriceChangeDenominator = vars.PriceChangeDenominator
		if n.logger != nil {
			n.logger.Info("using non-default Dynamic Plasma fallback profile for non-Alphanet chain",
				"profile", prof,
				"chainIdentifier", pCfg.ChainIdentifier,
				"maxBasePlasma", vars.MaxBasePlasmaInMomentum,
				"fusedTarget", vars.FusedPlasmaTarget,
			)
		}
	}
	params, err := common.NewProtocolParams(pCfg)
	if err != nil {
		return nil, err
	}
	if sporkBound {
		params = params.WithGenesis(pCfg.GenesisTimestampSec, genesisSpork)
	}
	return params, nil
}

func checkGenesisConfigUnimplementedSporks(genCfg *genesis.GenesisConfig, params *common.ProtocolParams) error {
	if genCfg == nil || genCfg.SporkConfig == nil || len(genCfg.SporkConfig.Sporks) == 0 {
		return nil
	}
	implemented := chain.ImplementedSporksMapFromParams(params)
	var unknown []string
	for _, sp := range genCfg.SporkConfig.Sporks {
		if sp == nil {
			continue
		}
		if sp.Activated && sp.EnforcementHeight <= 1 && !implemented[sp.Id] {
			unknown = append(unknown, fmt.Sprintf("%s(height=%d)", sp.Id, sp.EnforcementHeight))
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("node: detected unimplemented spork(s) pre-activated in genesis: %s", strings.Join(unknown, ", "))
	}
	return nil
}

func checkPersistedGenesisUnimplementedSporks(store *storage.VersionedStore, params *common.ProtocolParams) error {
	if store == nil {
		return nil
	}
	view := store.AcquireView()
	if view == nil {
		return ErrNodeStopped
	}
	defer view.Release()

	idx := chain.NewSporkIndex(params)
	if err := idx.RebuildFromStore(view); err != nil {
		return fmt.Errorf("node: scan persisted sporks: %w", err)
	}
	var unknown []string
	for _, rec := range idx.AllSporks() {
		if rec.Activated && rec.EnforcementHeight <= 1 && !idx.IsImplemented(rec.ID) {
			unknown = append(unknown, fmt.Sprintf("%s(height=%d)", rec.ID, rec.EnforcementHeight))
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("node: detected unimplemented spork(s) pre-activated in genesis: %s", strings.Join(unknown, ", "))
	}
	return nil
}

func (n *Node) initGenesisIfNeeded(genCfg *genesis.GenesisConfig, params *common.ProtocolParams) error {
	if n.nomStore.Height() >= 1 {
		// Existing chain: fail closed if an explicit GenesisConfig/GenesisFile
		// disagrees with persisted height-1 genesis hash, ChainIdentifier,
		// GenesisTimestampSec, or bound SporkAddress.
		if genCfg != nil {
			if err := genesis.CheckGenesis(genCfg); err != nil {
				return fmt.Errorf("%w: check genesis: %v", ErrGenesisMismatch, err)
			}
			res, err := genesis.BuildGenesis(genCfg)
			if err != nil {
				return fmt.Errorf("%w: build genesis: %v", ErrGenesisMismatch, err)
			}
			view := n.nomStore.AcquireView()
			if view == nil {
				return ErrNodeStopped
			}
			ms := chain.NewMomentumStoreReader(view, nil, nil, nil)
			m1, m1Err := ms.ByHeight(1)
			view.Release()
			if m1Err != nil {
				return fmt.Errorf("node: read persisted height-1 momentum: %w", m1Err)
			}
			if m1 == nil || m1.Hash != res.GenesisHash || m1.ChainIdentifier != genCfg.ChainIdentifier || int64(m1.TimestampUnix) != genCfg.GenesisTimestampSec {
				var persistedHash types.Hash
				if m1 != nil {
					persistedHash = m1.Hash
				}
				return fmt.Errorf("%w: supplied=%s persisted=%s", ErrGenesisMismatch, res.GenesisHash, persistedHash)
			}
			if err := genesis.BindGenesisSporkAddress(n.nomStore, genesis.EffectiveSporkAddress(genCfg)); err != nil {
				return err
			}
		}
		// Fail closed on existing-DB reopen (even at height == 1) if genesis
		// pre-activated an unimplemented spork at height 0 or 1 (P7-17).
		if err := checkPersistedGenesisUnimplementedSporks(n.nomStore, params); err != nil {
			return err
		}
		return nil
	}

	if genCfg == nil {
		return ErrMissingGenesis
	}
	if err := genesis.CheckGenesis(genCfg); err != nil {
		return fmt.Errorf("node: check genesis: %w", err)
	}
	// Fail closed on fresh genesis init if genesis pre-activates an unimplemented
	// spork at height 0 or 1 (P7-17).
	if err := checkGenesisConfigUnimplementedSporks(genCfg, params); err != nil {
		return err
	}
	res, err := genesis.BuildGenesis(genCfg)
	if err != nil {
		return fmt.Errorf("node: build genesis: %w", err)
	}
	// Persist non-Alphanet PlasmaProfile BEFORE committing genesis height 1 so a
	// crash between height-1 commit and PutMetadata can never leave an unpinned
	// non-default datadir that later reopens as "default" (N-L1).
	if params.ChainIdentifier() != common.AlphanetParams().ChainIdentifier() {
		prof, err := canonicalPlasmaProfile(n.cfg.PlasmaProfile)
		if err != nil {
			return err
		}
		if err := n.nomStore.PutMetadata([]byte(plasmaProfileMetaKey), []byte(prof)); err != nil {
			return fmt.Errorf("node: persist plasma profile: %w", err)
		}
	}
	// Persist genesis spork-address binding BEFORE committing genesis height 1
	// so a crash between commits can never leave Height() == 1 on disk without
	// "genesis-spork-address" metadata (mirrors N-L1 for plasmaProfileMetaKey).
	if err := genesis.BindGenesisSporkAddress(n.nomStore, genesis.EffectiveSporkAddress(genCfg)); err != nil {
		return fmt.Errorf("node: bind genesis spork address: %w", err)
	}
	if err := n.nomStore.Add(1, res.GenesisHash, res.MomentumPatch); err != nil {
		return fmt.Errorf("node: commit genesis height 1: %w", err)
	}
	return nil
}

func (n *Node) initProducerKey() error {
	if n.opts.ProducerKey != nil {
		n.producerKey = n.opts.ProducerKey
		return nil
	}
	if n.cfg.Producer == nil {
		return nil
	}
	pc := n.cfg.Producer
	if pc.KeyFilePath == "" {
		return fmt.Errorf("%w: Producer.KeyFilePath is required when Producer is configured", ErrInvalidConfig)
	}
	ks, err := n.walletMgr.Open(pc.KeyFilePath, pc.Password)
	if err != nil {
		return fmt.Errorf("node: open producer keyfile %q: %w", pc.KeyFilePath, err)
	}

	var kp *wallet.KeyPair
	if pc.Address != "" {
		targetAddr, err := types.ParseAddress(pc.Address)
		if err != nil {
			return fmt.Errorf("node: invalid Producer.Address %q: %w", pc.Address, err)
		}
		kp, err = ks.DeriveForIndexPath(pc.Index)
		if err != nil {
			return fmt.Errorf("node: derive producer index %d: %w", pc.Index, err)
		}
		if kp.Address != targetAddr {
			kp.Zeroize()
			found, _, findErr := ks.FindAddress(targetAddr, wallet.MaxSearchIndex)
			if findErr != nil {
				return fmt.Errorf("node: producer address %s not found in keyfile: %w", targetAddr, findErr)
			}
			kp = found
		}
	} else {
		kp, err = ks.DeriveForIndexPath(pc.Index)
		if err != nil {
			return fmt.Errorf("node: derive producer index %d: %w", pc.Index, err)
		}
	}

	n.producerKey = kp
	n.ownsProdKey = true
	return nil
}

// Stop executes the strict reverse-topological idempotent teardown
// (OWNERSHIP.tsv line 23):
//
//	Pillar -> RPC (5s graceful) -> Protocol/P2P -> Consensus -> Wallet ->
//	Chain/Pebble -> SharedCache.Unref -> RingLogger -> flock
func (n *Node) Stop() error {
	n.lifecycleMu.Lock()
	defer n.lifecycleMu.Unlock()

	if n.stopped {
		return nil
	}
	n.stopped = true
	n.started = false
	return n.stopLocked()
}

func (n *Node) stopLocked() error {
	var errs []error

	// 1. Pillar (slot scheduler + PillarWorker).
	// NOTE: stateMu is NEVER held across blocking Stop()/Close() calls so
	// in-flight HTTP/WS RPC handlers and spork polls finish cleanly with zero
	// deadlock (lock order: lifecycleMu -> stateMu leaf only).
	n.stateMu.Lock()
	slotTG := n.slotTG
	n.slotTG = nil
	pw := n.pillarWorker
	n.pillarWorker = nil
	n.stateMu.Unlock()

	if slotTG != nil {
		slotTG.Stop()
	}
	if pw != nil {
		pw.Stop()
	}

	// 2. RPC (5s graceful shutdown before Protocol/P2P/Consensus/Chain/Storage close!).
	n.stateMu.Lock()
	rpcSrv := n.rpcServer
	n.rpcServer = nil
	n.stateMu.Unlock()

	if rpcSrv != nil {
		if err := rpcSrv.Stop(); err != nil {
			errs = append(errs, err)
		}
	}

	// 3. Protocol / P2P.
	n.stateMu.Lock()
	p2pSrv := n.p2pServer
	n.p2pServer = nil
	n.stateMu.Unlock()

	if p2pSrv != nil {
		if err := p2pSrv.Stop(); err != nil {
			errs = append(errs, err)
		}
	}

	n.stateMu.Lock()
	pm := n.protoMgr
	n.protoMgr = nil
	netKey := n.netKey
	ownsNetKey := n.ownsNetKey
	n.netKey = nil
	n.ownsNetKey = false
	n.selfNodeID = p2p.NodeID{}
	n.stateMu.Unlock()

	if pm != nil {
		pm.Stop()
	}
	if netKey != nil && ownsNetKey {
		netKey.Zeroize()
	}

	// 4. Consensus & VM references.
	n.stateMu.Lock()
	cons := n.consensus
	n.consensus = nil
	n.legacyDpos = nil
	n.pointStore = nil
	n.electionStore = nil
	n.supervisor = nil
	n.momentumVM = nil
	n.stateMu.Unlock()

	if cons != nil {
		if err := cons.Stop(); err != nil {
			errs = append(errs, err)
		}
	}

	// 5. Wallet & Producer key scrubbing.
	if n.producerKey != nil {
		if n.ownsProdKey {
			n.producerKey.Zeroize()
		}
		n.producerKey = nil
		n.ownsProdKey = false
	}
	if n.walletMgr != nil {
		n.walletMgr.Stop()
		n.walletMgr = nil
	}

	// 6. Chain & Pebble DBs.
	n.stateMu.Lock()
	mp := n.momentumPool
	n.momentumPool = nil
	n.accountPool = nil
	n.sporkIdx = nil
	n.timeIdx = nil
	n.delegIdx = nil
	cc := n.chainCache
	n.chainCache = nil
	ns := n.nomStore
	n.nomStore = nil
	n.stateMu.Unlock()

	if mp != nil {
		if err := mp.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if cc != nil {
		if err := cc.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if ns != nil {
		if err := ns.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if n.hotCache != nil {
		n.hotCache.Clear()
		n.hotCache = nil
	}
	for _, dbPtr := range []**pebble.DB{&n.peerstoreDB, &n.networkDB, &n.consensusDB, &n.cacheDB, &n.nomDB} {
		if *dbPtr != nil {
			if err := (*dbPtr).Close(); err != nil {
				errs = append(errs, err)
			}
			*dbPtr = nil
		}
	}

	// 7. SharedCache.Unref (ONLY after every Pebble DB has closed!).
	if n.sharedCache != nil {
		n.sharedCache.Unref()
		n.sharedCache = nil
	}

	// 8. RingLogger flush & close (last active goroutine!).
	n.stateMu.Lock()
	lg := n.logger
	n.logger = nil
	n.stateMu.Unlock()
	if lg != nil {
		if err := lg.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	// 9. DataPath flock release (VERY LAST!).
	if n.dirLock != nil {
		if err := n.dirLock.Release(); err != nil {
			errs = append(errs, err)
		}
		n.dirLock = nil
	}

	return errors.Join(errs...)
}

// -----------------------------------------------------------------------------
// Subsystem Accessors
// -----------------------------------------------------------------------------

// Config returns a redacted copy of the node's effective configuration.
func (n *Node) Config() *Config { return n.cfg.Redacted() }

// Params returns the node's immutable ProtocolParams.
func (n *Node) Params() *common.ProtocolParams {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.params
}

// GenesisHash returns the committed height-1 genesis momentum hash.
func (n *Node) GenesisHash() types.Hash {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.genesisHash
}

// MomentumPool returns the live MomentumPool (nil if stopped).
func (n *Node) MomentumPool() *chain.MomentumPool {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.momentumPool
}

// AccountPool returns the live AccountPool (nil if stopped).
func (n *Node) AccountPool() *chain.AccountPool {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.accountPool
}

// NomStore returns the live nom VersionedStore (nil if stopped).
func (n *Node) NomStore() *storage.VersionedStore {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.nomStore
}

// ChainCache returns the live ChainCache (nil if stopped).
func (n *Node) ChainCache() *cache.ChainCache {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.chainCache
}

// Consensus returns the live ConsensusSwitcher (nil if stopped).
func (n *Node) Consensus() *engine.ConsensusSwitcher {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.consensus
}

// PointStore returns the live consensus PointStore (nil if stopped).
func (n *Node) PointStore() *points.PointStore {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.pointStore
}

// Supervisor returns the live full-registry Supervisor (nil if stopped).
func (n *Node) Supervisor() *supervisor.Supervisor {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.supervisor
}

// MomentumVM returns the live MomentumVM (nil if stopped).
func (n *Node) MomentumVM() *supervisor.MomentumVM {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.momentumVM
}

// ProtocolManager returns the live ProtocolManager (nil if stopped).
func (n *Node) ProtocolManager() *protocol.ProtocolManager {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.protoMgr
}

// P2P returns the live SwitcherServer (nil if DisableP2P or stopped).
func (n *Node) P2P() *switcher.SwitcherServer {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.p2pServer
}

// RPC returns the live JSON-RPC Server (nil if stopped).
func (n *Node) RPC() *rpc.Server {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.rpcServer
}

// PillarWorker returns the live PillarWorker (nil if non-producing observer or stopped).
func (n *Node) PillarWorker() *pillar.PillarWorker {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.pillarWorker
}

// HTTPAddr returns the bound HTTP JSON-RPC listen address (empty if disabled/stopped).
func (n *Node) HTTPAddr() string {
	n.stateMu.RLock()
	srv := n.rpcServer
	n.stateMu.RUnlock()
	if srv == nil || srv.HTTPServer() == nil {
		return ""
	}
	return srv.HTTPServer().Addr()
}

// WSAddr returns the bound WebSocket JSON-RPC listen address (empty if disabled/stopped).
func (n *Node) WSAddr() string {
	n.stateMu.RLock()
	srv := n.rpcServer
	n.stateMu.RUnlock()
	if srv == nil || srv.WSServer() == nil {
		return ""
	}
	return srv.WSServer().Addr()
}

// P2PListenAddr returns the active P2P listen address (empty if disabled/stopped).
func (n *Node) P2PListenAddr() string {
	n.stateMu.RLock()
	srv := n.p2pServer
	n.stateMu.RUnlock()
	if srv == nil {
		return ""
	}
	return srv.ListenAddr()
}

// SelfEnode constructs the enode:// URL for this node when running the Legacy
// DevP2P backend (or "" if P2P is stopped or listen address has no port).
func (n *Node) SelfEnode() string {
	n.stateMu.RLock()
	srv := n.p2pServer
	n.stateMu.RUnlock()
	if srv == nil || srv.ActiveBackend() != switcher.ModeLegacy {
		return ""
	}
	addr := srv.ListenAddr()
	if addr == "" {
		return ""
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		return ""
	}
	return fmt.Sprintf("enode://%s@%s", srv.SelfID().Hex(), net.JoinHostPort(host, strconv.Itoa(port)))
}

// SelfDialAddr returns the dialable peer address for the currently active P2P
// backend: an enode:// URL under Legacy DevP2P or a /p2p/<peerID> multiaddr
// under Modern libp2p.
func (n *Node) SelfDialAddr() string {
	n.stateMu.RLock()
	srv := n.p2pServer
	n.stateMu.RUnlock()
	if srv == nil {
		return ""
	}
	if srv.ActiveBackend() == switcher.ModeLibp2p {
		return srv.ListenAddr()
	}
	return n.SelfEnode()
}

func (n *Node) recordFatalError(err error) {
	if err == nil {
		return
	}
	n.fatalOnce.Do(func() {
		n.stateMu.Lock()
		n.fatalErr = err
		lg := n.logger
		n.stateMu.Unlock()
		if lg != nil {
			lg.Crit("fatal runtime node error; initiating fail-stop", "err", err)
		}
		close(n.fatalCh)
	})
}

// FatalDone returns a channel closed when an unrecoverable runtime state or
// unknown enforced spork error requires the host process to fail-stop.
func (n *Node) FatalDone() <-chan struct{} {
	return n.fatalCh
}

// FatalError returns the first fatal runtime error recorded on n, or nil.
func (n *Node) FatalError() error {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	return n.fatalErr
}

// IsFatalStateError reports whether err indicates an unrecoverable canonical
// chain state or unknown active spork failure requiring process exit code 2 (spec/02 §7).
func IsFatalStateError(err error) bool {
	return errors.Is(err, chain.ErrCanonicalStateUncertain) || errors.Is(err, chain.ErrUnknownActiveSpork)
}
