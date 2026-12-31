package protocol

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
)

// StatusHandshakeTimeout is the simultaneous StatusMsg exchange deadline (spec/08 §2.1).
const StatusHandshakeTimeout = 5 * time.Second

// PeerBudgetCacheCap bounds persistent per-NodeID RequestBudget entries across reconnects.
const PeerBudgetCacheCap = 2048

// Deferred TxMsg admission bounds (LUP-196). The peer read loop never parks on
// the AccountPool reorg fence; TxMsg blocks that meet an open momentum reorg
// window are handed (in order, with the rest of their message) to the peer's
// deferred admission worker, within these bounds, or dropped without
// penalizing the peer.
const (
	// MaxDeferredTxBatchesPerPeer bounds the TxMsg tails queued for one peer's
	// deferred admission worker.
	MaxDeferredTxBatchesPerPeer = 4
	// MaxDeferredTxBytes bounds, across ALL peers, the TxMsg wire bytes
	// retained by deferred admission queues (each deferred tail is charged its
	// whole message payload size).
	MaxDeferredTxBytes = 32 << 20
)

// errGossipTxFiltered is the internal verdict for a TxMsg block skipped by the
// spec/08 §2.1 gossip filters: not admitted, not broadcast, no peer penalty.
var errGossipTxFiltered = errors.New("protocol: gossiped tx skipped by TxMsg admission filters")

// ProtocolManager sentinel errors.
var (
	ErrManagerNotConfigured = errors.New("protocol: MomentumPool and MomentumVM are required")
	ErrPeerQuarantined      = errors.New("protocol: peer is quarantined")
	ErrStatusTimeout        = errors.New("protocol: status handshake timeout")
	ErrStatusMismatch       = errors.New("protocol: status handshake mismatch")
	ErrDuplicatePeer        = errors.New("protocol: peer already registered")
)

// ManagerConfig configures a ProtocolManager.
type ManagerConfig struct {
	MomentumPool *chain.MomentumPool
	NomStore     *storage.VersionedStore // optional: enables coalesced Stage-4 BatchCommitter
	HotCache     *storage.HotStateCache  // optional: retained for config compatibility (updated strictly by VersionedStore under opMu/L1)
	AccountPool  *chain.AccountPool      // optional: defaults to MomentumPool.AccountPool()
	Supervisor   *supervisor.Supervisor  // optional: defaults to MomentumVM.Supervisor()
	MomentumVM   *supervisor.MomentumVM

	// SealVerifier is REQUIRED and is shared by the Stage 1..4 Pipeline and
	// the ReorgManager to authenticate every imported momentum's producer /
	// consensus seal. NewProtocolManager unconditionally rejects a nil or
	// typed-nil SealVerifier with engine.ErrSealVerifierRequired.
	SealVerifier engine.SealVerifier

	Params             *common.ProtocolParams
	GenesisHash        types.Hash // optional: loaded from MomentumPool height 1 if zero
	MinPeers           int
	StatusTimeout      time.Duration
	Clock              common.Clock
	Logger             common.Logger
	OnMomentumImported func(m *nom.Momentum)
	OnFatalError       func(error)
	// SpillDir is where the Downloader spills a staged reorg candidate
	// (DownloaderConfig.SpillDir). "" uses os.TempDir().
	SpillDir string
	// TxBroadcastFlushWindow configures outbound TxMsg coalescing window
	// (0 defaults to DefaultTxBroadcastFlushWindow = 25ms; < 0 disables
	// coalescing and enqueues each BroadcastTxs call immediately).
	TxBroadcastFlushWindow time.Duration
}

type peerBudgetEntry struct {
	id         p2p.NodeID
	budget     *RequestBudget
	remoteAddr string
}

// ProtocolManager owns Zenon's "eth"/61 P2P subprotocol handler, peer set,
// RequestBudget enforcement, BroadcastQueue gossip, ReorgManager, Downloader,
// Fetcher, Stage 1..4 Pipeline, and GossipMempoolV1 (spec/08 §2.1–§2.2,
// OWNERSHIP.tsv).
type ProtocolManager struct {
	mp            *chain.MomentumPool
	ap            *chain.AccountPool
	sup           *supervisor.Supervisor
	mvm           *supervisor.MomentumVM
	params        *common.ProtocolParams
	genesisHash   types.Hash
	statusTimeout time.Duration
	clock         common.Clock
	logger        common.Logger

	pipe       *pipeline.Pipeline
	reorg      *ReorgManager
	downloader *Downloader
	fetcher    *Fetcher
	mempool    *GossipMempoolV1

	peerSetMu sync.RWMutex // lock rank L3
	peers     map[p2p.NodeID]*ProtocolPeer

	budgetMu sync.Mutex // leaf LRU lock for persistent per-NodeID RequestBudget
	budgetLL *list.List
	budgets  map[p2p.NodeID]*list.Element

	tgMu sync.Mutex
	tg   *common.TaskGroup

	// rebroadcaster manages bounded, price-aware re-gossip of stuck uncommitted
	// user blocks on canonical momentum commits (owned by tg).
	rebroadcastWake     chan struct{}
	rebroadcastListener *rebroadcastMomentumListener
	rebroadcaster       *txRebroadcaster

	// txBatch coalesces outbound TxMsg frames over txFlushWindow (owned by tg).
	txFlushWindow time.Duration
	txBatch       *txBroadcaster
	txBatchActive atomic.Bool

	// deferredTxBytes is the TxMsg wire size currently retained by all peers'
	// deferred admission queues (bounded by MaxDeferredTxBytes).
	deferredTxBytes atomic.Int64

	// gossipPreverifySem caps total concurrent stateless Ed25519/PoW pre-verify
	// workers across all peers combined (manager-wide CPU DoS bound).
	gossipPreverifySem chan struct{}
}

// NewProtocolManager constructs a fully wired ProtocolManager.
//
// It unconditionally fails closed with engine.ErrSealVerifierRequired when
// cfg.SealVerifier is nil or typed-nil.
func NewProtocolManager(cfg ManagerConfig) (*ProtocolManager, error) {
	if cfg.MomentumPool == nil || cfg.MomentumVM == nil {
		return nil, ErrManagerNotConfigured
	}
	seal, err := engine.RequireSealVerifier(cfg.SealVerifier)
	if err != nil {
		return nil, fmt.Errorf("protocol: ProtocolManager: %w", err)
	}
	sup := cfg.Supervisor
	if sup == nil {
		sup = cfg.MomentumVM.Supervisor()
	}
	ap := cfg.AccountPool
	if ap == nil {
		ap = cfg.MomentumPool.AccountPool()
	}
	params := cfg.Params
	if params == nil && sup != nil {
		params = sup.Params()
	}
	if params == nil {
		params = common.AlphanetParams()
	}
	clk := cfg.Clock
	if clk == nil {
		clk = common.RealClock{}
	}
	statusTO := cfg.StatusTimeout
	if statusTO <= 0 {
		statusTO = StatusHandshakeTimeout
	}
	txFlush := cfg.TxBroadcastFlushWindow
	if txFlush == 0 {
		txFlush = DefaultTxBroadcastFlushWindow
	}

	genHash := cfg.GenesisHash
	if genHash == types.ZeroHash {
		ms, release := cfg.MomentumPool.GetFrontierMomentumStore()
		if ms != nil {
			if m1, err := ms.ByHeight(1); err == nil && m1 != nil {
				genHash = m1.Hash
			}
			release()
		}
	}

	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool:        cfg.MomentumPool,
		NomStore:            cfg.NomStore,
		HotCache:            cfg.HotCache,
		MomentumVM:          cfg.MomentumVM,
		SealVerifier:        seal,
		Params:              params,
		Clock:               clk,
		OnMomentumCommitted: cfg.OnMomentumImported,
	})
	if err != nil {
		return nil, err
	}

	var pm *ProtocolManager
	reorg, err := NewReorgManager(ReorgConfig{
		MomentumPool: cfg.MomentumPool,
		NomStore:     cfg.NomStore,
		AccountPool:  ap,
		MomentumVM:   cfg.MomentumVM,
		SealVerifier: seal,
		Pipeline:     pipe,
		PeerAddr: func(id p2p.NodeID) string {
			if pm == nil {
				return ""
			}
			return pm.peerRemoteAddr(id)
		},
		Params: params,
		Clock:  clk,
		Logger: cfg.Logger,
	})
	if err != nil {
		return nil, err
	}

	// Reserve half of available cores (clamped to [2, maxGossipPreverifyTotalWorkers])
	// for inbound gossip pre-verification so Pillar, consensus, RPC, and Pebble
	// always retain CPU headroom under multi-peer bursts.
	totalPreverifySlots := runtime.GOMAXPROCS(0) / 2
	if totalPreverifySlots > maxGossipPreverifyTotalWorkers {
		totalPreverifySlots = maxGossipPreverifyTotalWorkers
	}
	if totalPreverifySlots < 2 {
		totalPreverifySlots = 2
	}

	pm = &ProtocolManager{
		mp:                 cfg.MomentumPool,
		ap:                 ap,
		sup:                sup,
		mvm:                cfg.MomentumVM,
		params:             params,
		genesisHash:        genHash,
		statusTimeout:      statusTO,
		clock:              clk,
		logger:             cfg.Logger,
		pipe:               pipe,
		reorg:              reorg,
		peers:              make(map[p2p.NodeID]*ProtocolPeer, 16),
		budgetLL:           list.New(),
		budgets:            make(map[p2p.NodeID]*list.Element, 64),
		rebroadcastWake:    make(chan struct{}, 1),
		rebroadcaster:      newTxRebroadcaster(),
		txFlushWindow:      txFlush,
		txBatch:            newTxBroadcaster(),
		gossipPreverifySem: make(chan struct{}, totalPreverifySlots),
	}
	pm.rebroadcastListener = &rebroadcastMomentumListener{pm: pm}

	pm.downloader = NewDownloader(DownloaderConfig{
		CurrentHead:       pm.currentHead,
		HasMomentum:       pm.hasMomentum,
		ImportBatch:       reorg.ApplyAttributedBatch,
		PreverifyBatch:    pipe.Preverify,
		ImportPreverified: reorg.ApplyAttributedBatchPreverified,
		Quarantine:        reorg.Quarantine(),
		PeerAddr:          pm.peerRemoteAddr,
		MinPeers:          cfg.MinPeers,
		OnDropPeer:        pm.dropPeer,
		OnFatalError:      cfg.OnFatalError,
		Clock:             clk,
		Logger:            cfg.Logger,
		SpillDir:          cfg.SpillDir,
	})

	pm.fetcher = NewFetcher(FetcherConfig{
		IsSynced: func() bool {
			return pm.downloader.SyncInfo().State == SyncStateSyncDone
		},
		CurrentHead: pm.currentHead,
		HasMomentum: pm.hasMomentum,
		RequestBlocks: func(peerID p2p.NodeID, hashes []types.Hash) error {
			p := pm.getPeer(peerID)
			if p == nil {
				return errors.New("protocol: peer not found")
			}
			return p.RequestBlocks(hashes)
		},
		ImportBlock: func(ctx context.Context, origin p2p.NodeID, dm *nom.DetailedMomentum) error {
			_, err := reorg.ApplyBatch(ctx, origin, []*nom.DetailedMomentum{dm})
			return err
		},
		DropPeer:      pm.dropPeer,
		OnRelayFailed: pm.relayFailed,
		OnImported: func(dm *nom.DetailedMomentum) {
			pm.BroadcastMomentum(dm, true)
		},
		OnFatalError: cfg.OnFatalError,
		Clock:        clk,
	})

	pm.mempool = NewGossipMempoolV1(ap, pm.AdmitAccountBlock, pm.broadcastLocalTxs)
	return pm, nil
}

// broadcastLocalTxs disseminates freshly admitted local RPC blocks, clearing any
// stale per-peer KnownTxs entries first so identical signed bytes resubmitted
// after an earlier eviction propagate immediately.
func (pm *ProtocolManager) broadcastLocalTxs(blocks []*nom.AccountBlock) {
	for _, blk := range blocks {
		if blk != nil {
			pm.ForgetKnownTx(blk.Hash)
		}
	}
	pm.BroadcastTxs(blocks)
}

// Protocol returns the p2p.Protocol descriptor for "eth"/61 (Length 16).
func (pm *ProtocolManager) Protocol() p2p.Protocol {
	return p2p.Protocol{
		Name:    ProtocolName,
		Version: ProtocolVersion,
		Length:  ProtocolLength,
		Run:     pm.HandlePeer,
	}
}

// Start launches Pipeline, Downloader, Fetcher, and the bounded uncommitted-tx
// rebroadcaster under a parent TaskGroup.
func (pm *ProtocolManager) Start(ctx context.Context) error {
	pm.tgMu.Lock()
	defer pm.tgMu.Unlock()
	if pm.tg != nil {
		return nil
	}
	tg := common.NewTaskGroup(ctx)
	if err := pm.pipe.Start(tg.Context()); err != nil {
		tg.Stop()
		return err
	}
	pm.downloader.Start(tg.Context())
	pm.fetcher.Start(tg.Context())
	if pm.mp != nil && pm.rebroadcastListener != nil {
		pm.mp.RegisterListener(pm.rebroadcastListener)
	}
	tg.Go(pm.runTxRebroadcaster)
	if pm.txFlushWindow > 0 && pm.txBatch != nil {
		pm.txBatchActive.Store(true)
		tg.Go(pm.runTxBroadcaster)
	}
	pm.tg = tg
	return nil
}

// Stop shuts down ProtocolManager, disconnects active peers, and joins all
// Pipeline, Downloader, Fetcher, rebroadcaster, and per-peer writer goroutines cleanly.
func (pm *ProtocolManager) Stop() {
	pm.tgMu.Lock()
	tg := pm.tg
	pm.tg = nil
	pm.tgMu.Unlock()

	pm.txBatchActive.Store(false)
	if pm.mp != nil && pm.rebroadcastListener != nil {
		pm.mp.UnregisterListener(pm.rebroadcastListener)
	}

	// Disconnect active peers outside peerSetMu.
	for _, p := range pm.snapshotPeers() {
		p.Disconnect(p2p.DiscQuitting)
	}

	pm.fetcher.Stop()
	pm.downloader.Stop()
	pm.pipe.Stop()
	if tg != nil {
		tg.Stop()
	}
	if pm.txBatch != nil {
		pm.txBatch.clear()
	}
}

// Pipeline returns the manager's 4-stage sync Pipeline.
func (pm *ProtocolManager) Pipeline() *pipeline.Pipeline { return pm.pipe }

// ReorgManager returns the manager's ReorgManager.
func (pm *ProtocolManager) ReorgManager() *ReorgManager { return pm.reorg }

// Downloader returns the manager's Downloader.
func (pm *ProtocolManager) Downloader() *Downloader { return pm.downloader }

// Fetcher returns the manager's Fetcher.
func (pm *ProtocolManager) Fetcher() *Fetcher { return pm.fetcher }

// Mempool returns the manager's GossipMempoolV1 (engine.MempoolDisseminator).
func (pm *ProtocolManager) Mempool() *GossipMempoolV1 { return pm.mempool }

// SyncInfo returns live sync progress matching stats.syncInfo.
func (pm *ProtocolManager) SyncInfo() SyncInfo { return pm.downloader.SyncInfo() }

// ReadyToProduce reports whether Pillar production may proceed (synced or >= 60s stall).
func (pm *ProtocolManager) ReadyToProduce() bool { return pm.downloader.ReadyToProduce() }

func (pm *ProtocolManager) currentHead() (types.Hash, uint64) {
	return pm.mp.Hash(), pm.mp.Height()
}

func (pm *ProtocolManager) hasMomentum(h types.Hash) bool {
	if h == types.ZeroHash {
		return false
	}
	ms, release := pm.mp.GetFrontierMomentumStore()
	if ms == nil {
		return false
	}
	defer release()
	m, err := ms.HeaderByHash(h)
	return err == nil && m != nil
}

func (pm *ProtocolManager) getPeer(id p2p.NodeID) *ProtocolPeer {
	pm.peerSetMu.RLock()
	p := pm.peers[id]
	pm.peerSetMu.RUnlock()
	return p
}

func (pm *ProtocolManager) snapshotPeers() []*ProtocolPeer {
	pm.peerSetMu.RLock()
	out := make([]*ProtocolPeer, 0, len(pm.peers))
	for _, p := range pm.peers {
		out = append(out, p)
	}
	pm.peerSetMu.RUnlock()
	return out
}

func (pm *ProtocolManager) dropPeer(id p2p.NodeID, reason p2p.DiscReason) {
	p := pm.getPeer(id)
	if p != nil {
		p.Disconnect(reason)
	}
}

// relayFailed handles a momentum that relay passed on and that did not import.
// relay is not at fault, and it may still hold a valid momentum at that height:
// the failed one can be an altered copy with the same hash, which relay will not
// send again. So the Downloader may ask for it, except when the momentum is
// valid and only early (ErrMomentumEarly).
func (pm *ProtocolManager) relayFailed(relay p2p.NodeID, m *nom.Momentum, err error) {
	if !errors.Is(err, ErrMomentumEarly) {
		if pp := pm.getPeer(relay); pp != nil {
			pp.SetRelayedUnimported(m.Height)
		}
	}
	if pm.logger != nil {
		pm.logger.Debug("relayed momentum not imported",
			"peer", relay.ShortHex(),
			"height", m.Height,
			"hash", m.Hash.String(),
			"err", err.Error(),
		)
	}
}

func (pm *ProtocolManager) getOrCreateBudget(id p2p.NodeID, remoteAddr string) *RequestBudget {
	if id.IsZero() {
		return NewRequestBudget(BudgetConfig{Clock: pm.clock})
	}
	pm.budgetMu.Lock()
	defer pm.budgetMu.Unlock()

	if elem, ok := pm.budgets[id]; ok {
		ent := elem.Value.(peerBudgetEntry)
		if remoteAddr != "" {
			ent.remoteAddr = remoteAddr
			elem.Value = ent
		}
		pm.budgetLL.MoveToFront(elem)
		return ent.budget
	}

	rb := NewRequestBudget(BudgetConfig{Clock: pm.clock})
	elem := pm.budgetLL.PushFront(peerBudgetEntry{
		id:         id,
		budget:     rb,
		remoteAddr: remoteAddr,
	})
	pm.budgets[id] = elem
	if pm.budgetLL.Len() > PeerBudgetCacheCap {
		if oldest := pm.budgetLL.Back(); oldest != nil {
			pm.budgetLL.Remove(oldest)
			delete(pm.budgets, oldest.Value.(peerBudgetEntry).id)
		}
	}
	return rb
}

func (pm *ProtocolManager) peerRemoteAddr(id p2p.NodeID) string {
	if id.IsZero() {
		return ""
	}
	if p := pm.getPeer(id); p != nil {
		if addr := p.RemoteAddr(); addr != "" {
			return addr
		}
	}
	pm.budgetMu.Lock()
	defer pm.budgetMu.Unlock()
	if elem, ok := pm.budgets[id]; ok {
		return elem.Value.(peerBudgetEntry).remoteAddr
	}
	return ""
}

func (pm *ProtocolManager) quarantinePeer(id p2p.NodeID, remoteAddr string, reason string) {
	if pm.reorg == nil || pm.reorg.Quarantine() == nil {
		return
	}
	if remoteAddr == "" {
		remoteAddr = pm.peerRemoteAddr(id)
	}
	if pm.logger != nil {
		pm.logger.Warn("peer quarantined",
			"peer", id.ShortHex(),
			"addr", remoteAddr,
			"reason", reason,
		)
	}
	pm.reorg.Quarantine().QuarantinePeer(id, remoteAddr, reason)
}

// PeerCount returns the number of active handshaked "eth"/61 peers.
func (pm *ProtocolManager) PeerCount() int {
	pm.peerSetMu.RLock()
	n := len(pm.peers)
	pm.peerSetMu.RUnlock()
	return n
}

func (pm *ProtocolManager) baseContext() context.Context {
	pm.tgMu.Lock()
	tg := pm.tg
	pm.tgMu.Unlock()
	if tg != nil {
		return tg.Context()
	}
	return context.Background()
}

// HandlePeer runs the "eth"/61 subprotocol session for peer over rw.
func (pm *ProtocolManager) HandlePeer(peer p2p.Peer, rw p2p.MsgReadWriter) error {
	if peer == nil || rw == nil {
		return p2p.DiscProtocolError
	}
	if pm.reorg != nil && pm.reorg.Quarantine() != nil && pm.reorg.Quarantine().IsQuarantined(peer.ID()) {
		peer.Disconnect(p2p.DiscUselessPeer)
		return p2p.DiscUselessPeer
	}

	pp := newProtocolPeerWithBudget(peer, rw, pm.getOrCreateBudget(peer.ID(), peer.RemoteAddr()))
	pp.deferredTxs = make(chan deferredTxBatch, MaxDeferredTxBatchesPerPeer)

	// Simultaneous StatusMsg (0x10) exchange with 5s timeout (spec/08 §2.1).
	remoteStatus, err := pm.exchangeStatus(pp)
	if err != nil {
		var disc p2p.DiscReason
		if errors.As(err, &disc) {
			peer.Disconnect(disc)
			return disc
		}
		peer.Disconnect(p2p.DiscProtocolError)
		return err
	}
	pp.SetHead(remoteStatus.CurrentBlock, remoteStatus.TD)

	// Register peer in peerSet.
	pm.peerSetMu.Lock()
	if _, dup := pm.peers[peer.ID()]; dup {
		pm.peerSetMu.Unlock()
		peer.Disconnect(p2p.DiscAlreadyConnected)
		return p2p.DiscAlreadyConnected
	}
	pm.peers[peer.ID()] = pp
	pm.peerSetMu.Unlock()

	pm.downloader.RegisterPeer(pp)

	// Spawn per-peer dedicated broadcast writer owned by a local TaskGroup so
	// HandlePeer ALWAYS drains and joins it before returning (zero leaks!).
	peerTG := common.NewTaskGroup(pm.baseContext())
	peerTG.Go(pp.runWriter)
	// Deferred TxMsg admission worker, bound to this peer session's context:
	// it (never the read loop) parks on the AccountPool reorg fence, and peer
	// disconnect / node shutdown releases it immediately (LUP-196).
	peerTG.Go(func(ctx context.Context) { pm.runDeferredTxAdmissions(ctx, pp) })

	defer func() {
		pp.queue.Close()
		peerTG.Stop()
		pm.releaseDeferredTxs(pp)
		pm.downloader.UnregisterPeer(peer.ID())
		pm.peerSetMu.Lock()
		delete(pm.peers, peer.ID())
		pm.peerSetMu.Unlock()
		// Re-ask hashes this peer announced but never delivered from
		// their other announcers (LUP-186).
		pm.fetcher.UnregisterPeer(peer.ID())
	}()

	for {
		msg, err := rw.ReadMsg()
		if err != nil {
			return err
		}
		if int(msg.Size) > MaxMessageSize || len(msg.Payload) > MaxMessageSize {
			if pm.logger != nil {
				pm.logger.Warn("dropping peer for oversized message",
					"peer", peer.ID().ShortHex(),
					"code", msg.Code,
					"size", msg.Size,
				)
			}
			peer.Disconnect(p2p.DiscProtocolError)
			return p2p.DiscProtocolError
		}
		if err := pm.handleMessage(peerTG.Context(), pp, msg); err != nil {
			if pm.logger != nil {
				pm.logger.Warn("dropping peer on protocol message error",
					"peer", peer.ID().ShortHex(),
					"addr", peer.RemoteAddr(),
					"code", msg.Code,
					"err", err.Error(),
				)
			}
			var disc p2p.DiscReason
			if errors.As(err, &disc) {
				peer.Disconnect(disc)
				return disc
			}
			peer.Disconnect(p2p.DiscSubprotocolError)
			return err
		}
	}
}

func (pm *ProtocolManager) exchangeStatus(pp *ProtocolPeer) (StatusData, error) {
	headHash, headHeight := pm.currentHead()
	genHash := pm.genesisHash
	if genHash == types.ZeroHash && headHeight >= 1 {
		ms, rel := pm.mp.GetFrontierMomentumStore()
		if ms != nil {
			if m1, err := ms.ByHeight(1); err == nil && m1 != nil {
				genHash = m1.Hash
			}
			rel()
		}
	}

	localStatus := StatusData{
		ProtocolVersion: uint32(ProtocolVersion),
		NetworkID:       uint32(pm.params.ChainIdentifier()),
		TD:              headHeight,
		CurrentBlock:    headHash,
		GenesisBlock:    genHash,
	}
	localPayload := EncodeStatusMsg(localStatus)

	ctx, cancel := context.WithTimeout(pm.baseContext(), pm.statusTimeout)
	defer cancel()

	tg := common.NewTaskGroup(ctx)
	sendErrCh := make(chan error, 1)
	recvCh := make(chan struct {
		status StatusData
		err    error
	}, 1)

	tg.Go(func(_ context.Context) {
		sendErrCh <- pp.writeMsg(StatusMsg, localPayload)
	})
	tg.Go(func(_ context.Context) {
		msg, err := pp.rw.ReadMsg()
		if err != nil {
			recvCh <- struct {
				status StatusData
				err    error
			}{err: err}
			return
		}
		if msg.Code != StatusMsg || int(msg.Size) > MaxMessageSize || len(msg.Payload) > MaxMessageSize {
			recvCh <- struct {
				status StatusData
				err    error
			}{err: p2p.DiscProtocolError}
			return
		}
		st, err := DecodeStatusMsg(msg.Payload)
		recvCh <- struct {
			status StatusData
			err    error
		}{status: st, err: err}
	})

	var (
		sendDone bool
		recvDone bool
		sendErr  error
		remote   StatusData
		recvErr  error
	)
	for !sendDone || !recvDone {
		select {
		case <-ctx.Done():
			pp.peer.Disconnect(p2p.DiscReadTimeout)
			tg.Stop()
			return StatusData{}, p2p.DiscReadTimeout
		case sendErr = <-sendErrCh:
			sendDone = true
			if sendErr != nil {
				pp.peer.Disconnect(p2p.DiscNetworkError)
				tg.Stop()
				return StatusData{}, sendErr
			}
		case r := <-recvCh:
			recvDone = true
			remote, recvErr = r.status, r.err
			if recvErr != nil {
				var disc p2p.DiscReason
				if errors.As(recvErr, &disc) {
					pp.peer.Disconnect(disc)
				} else {
					pp.peer.Disconnect(p2p.DiscProtocolError)
				}
				tg.Stop()
				return StatusData{}, recvErr
			}
		}
	}
	tg.Stop()

	if remote.ProtocolVersion != uint32(ProtocolVersion) {
		return StatusData{}, p2p.DiscIncompatibleVersion
	}
	if remote.NetworkID != localStatus.NetworkID {
		return StatusData{}, p2p.DiscProtocolError
	}
	if localStatus.GenesisBlock != types.ZeroHash && remote.GenesisBlock != localStatus.GenesisBlock {
		return StatusData{}, p2p.DiscProtocolError
	}
	return remote, nil
}

func (pm *ProtocolManager) handleMessage(ctx context.Context, pp *ProtocolPeer, msg p2p.Msg) error {
	switch msg.Code {
	case StatusMsg:
		return p2p.DiscProtocolError

	case NewBlockHashesMsg:
		hashes, err := DecodeHashListMsg(msg.Payload, MaxHashFetch)
		if err != nil {
			return p2p.DiscProtocolError
		}
		for _, h := range hashes {
			pp.queue.MarkKnownBlock(h)
		}
		pm.fetcher.Notify(pp.ID(), hashes)
		return nil

	case TxMsg:
		blocks, err := DecodeTxMsg(msg.Payload)
		if err != nil {
			return p2p.DiscProtocolError
		}
		pm.handleTxMsg(ctx, pp, blocks, len(msg.Payload))
		return nil

	case GetBlockHashesMsg:
		q, err := DecodeGetBlockHashesMsg(msg.Payload)
		if err != nil {
			return p2p.DiscProtocolError
		}
		amount := q.Amount
		if amount > MaxHashFetch {
			amount = MaxHashFetch
		}
		// P6-07: admit/pace lookup budget BEFORE performing store reads.
		if err := pp.budget.AdmitOrPace(ctx, 1+amount, 0); err != nil {
			if errors.Is(err, ErrRequestBudgetExceeded) {
				pm.quarantinePeer(pp.ID(), pp.RemoteAddr(), err.Error())
				return p2p.DiscUselessPeer
			}
			return err
		}
		ms, release := pm.mp.GetFrontierMomentumStore()
		if ms == nil {
			return p2p.DiscQuitting
		}
		hashes, err := CollectBlockHashesBackward(ms, q.Origin, amount)
		release()
		if err != nil {
			return err
		}
		if err := pp.budget.SettlePostWork(ctx, 0, uint64(len(hashes))*HashRLPByteCost); err != nil {
			if errors.Is(err, ErrRequestBudgetExceeded) {
				pm.quarantinePeer(pp.ID(), pp.RemoteAddr(), err.Error())
				return p2p.DiscUselessPeer
			}
			return err
		}
		payload, err := EncodeHashListMsg(hashes)
		if err != nil {
			return err
		}
		return pp.writeMsg(BlockHashesMsg, payload)

	case BlockHashesMsg:
		hashes, err := DecodeHashListMsg(msg.Payload, MaxHashFetch)
		if err != nil {
			return p2p.DiscProtocolError
		}
		pm.downloader.DeliverHashes(pp.ID(), hashes)
		return nil

	case GetBlocksMsg:
		hashes, err := DecodeHashListMsg(msg.Payload, MaxBlockFetch)
		if err != nil {
			return p2p.DiscProtocolError
		}
		dedup := deduplicateHashes(hashes)
		// P6-07: admit/pace base lookup budget BEFORE performing store reads.
		if err := pp.budget.AdmitOrPace(ctx, 1+uint64(len(dedup)), 0); err != nil {
			if errors.Is(err, ErrRequestBudgetExceeded) {
				pm.quarantinePeer(pp.ID(), pp.RemoteAddr(), err.Error())
				return p2p.DiscUselessPeer
			}
			return err
		}
		ms, release := pm.mp.GetFrontierMomentumStore()
		if ms == nil {
			return p2p.DiscQuitting
		}
		payload, _, _, missCount, err := BuildBlocksResponse(ms, dedup)
		release()
		if err != nil {
			return err
		}
		if err := pp.budget.SettlePostWork(ctx, LookupMissExtraCost*missCount, uint64(len(payload))); err != nil {
			if errors.Is(err, ErrRequestBudgetExceeded) {
				pm.quarantinePeer(pp.ID(), pp.RemoteAddr(), err.Error())
				return p2p.DiscUselessPeer
			}
			return err
		}
		return pp.writeMsg(BlocksMsg, payload)

	case BlocksMsg:
		items, err := DecodeBlocksMsg(msg.Payload)
		if err != nil {
			return p2p.DiscProtocolError
		}
		// The Downloader is offered every reply first. It caches the momentums
		// it asked pp for and claims every momentum of the reply its sync
		// session holds, cached from this reply or not. Of the others, those
		// answering a fetch the Fetcher made from pp for an announcement go
		// to it one by one, however many the reply carries (upstream
		// handler.go BlocksMsg, LUP-186).
		//
		// The order matters. Offered a reply first, the Fetcher took every
		// momentum whose hash any peer had announced, so a peer announcing
		// the hashes a syncing node was about to download had the sync
		// origin's replies imported by the Fetcher instead: the session's
		// requests timed out, and its retried batch, canonical by then, got
		// the honest origin dropped.
		//
		// Nothing else in the reply is imported (LUP-184). A sync reply the
		// Downloader did not take, or a block nobody asked pp for, never
		// reaches import attributed to pp, nor moves pp's advertised head.
		_, claimed := pm.downloader.DeliverBlocksClaimed(pp.ID(), items)
		requested, _ := pm.fetcher.Filter(pp.ID(), items, claimed)
		for _, dm := range requested {
			pp.queue.MarkKnownBlock(dm.Momentum.Hash)
			pp.SetHead(dm.Momentum.Hash, dm.Momentum.Height)
			_, _ = pm.fetcher.EnqueueRequested(pp.ID(), dm)
		}
		return nil

	case NewBlockMsg:
		nb, err := DecodeNewBlockMsg(msg.Payload)
		if err != nil {
			return p2p.DiscProtocolError
		}
		if nb.Momentum == nil {
			return p2p.DiscProtocolError
		}
		pp.queue.MarkKnownBlock(nb.Momentum.Hash)
		pp.SetRelayed(nb.Momentum)
		dm := &nom.DetailedMomentum{
			Momentum:      nb.Momentum,
			AccountBlocks: nb.AccountBlocks,
		}
		if _, err := pm.fetcher.Enqueue(pp.ID(), dm); err != nil {
			pp.SetRelayedUnimported(nb.Momentum.Height)
		}
		return nil

	case GetBlockHashesFromNumberMsg:
		q, err := DecodeGetBlockHashesFromNumberMsg(msg.Payload)
		if err != nil {
			return p2p.DiscProtocolError
		}
		amount := q.Amount
		if amount > MaxHashFetch {
			amount = MaxHashFetch
		}
		lookupAmount := amount
		if q.Number == 0 && amount == 1 {
			lookupAmount = MaxHashFetch
		}
		// P6-07: admit/pace lookup budget BEFORE performing store reads.
		if err := pp.budget.AdmitOrPace(ctx, 1+lookupAmount, 0); err != nil {
			if errors.Is(err, ErrRequestBudgetExceeded) {
				pm.quarantinePeer(pp.ID(), pp.RemoteAddr(), err.Error())
				return p2p.DiscUselessPeer
			}
			return err
		}
		ms, release := pm.mp.GetFrontierMomentumStore()
		if ms == nil {
			return p2p.DiscQuitting
		}
		hashes, err := CollectBlockHashesFromNumber(ms, q.Number, amount)
		release()
		if err != nil {
			return err
		}
		if err := pp.budget.SettlePostWork(ctx, 0, uint64(len(hashes))*HashRLPByteCost); err != nil {
			if errors.Is(err, ErrRequestBudgetExceeded) {
				pm.quarantinePeer(pp.ID(), pp.RemoteAddr(), err.Error())
				return p2p.DiscUselessPeer
			}
			return err
		}
		payload, err := EncodeHashListMsg(hashes)
		if err != nil {
			return err
		}
		return pp.writeMsg(BlockHashesMsg, payload)

	default:
		return p2p.DiscProtocolError
	}
}

func deduplicateHashes(hashes []types.Hash) []types.Hash {
	if len(hashes) <= 1 {
		return hashes
	}
	seen := make(map[types.Hash]struct{}, len(hashes))
	out := make([]types.Hash, 0, len(hashes))
	for _, h := range hashes {
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	return out
}

const (
	// minParallelGossipPreverifyBlocks is the minimum number of unseen
	// candidate blocks in a coalesced inbound TxMsg frame before handleTxMsg
	// fans out stateless SHA3/Ed25519/PoW pre-verification across workers.
	minParallelGossipPreverifyBlocks = 8
	// maxParallelGossipPreverifyBlocks bounds per-message parallel pre-verify
	// work on inbound TxMsg frames.
	maxParallelGossipPreverifyBlocks = 256
	// maxGossipPreverifyWorkers caps worker goroutines per inbound TxMsg frame.
	maxGossipPreverifyWorkers = 8
	// maxGossipPreverifyTotalWorkers caps total concurrent inbound gossip
	// pre-verification workers across all peers combined.
	maxGossipPreverifyTotalWorkers = 16
)

func (pm *ProtocolManager) tryAcquireGossipPreverifySlots(want int) int {
	if pm.gossipPreverifySem == nil || want <= 0 {
		return 0
	}
	acquired := 0
	for acquired < want {
		select {
		case pm.gossipPreverifySem <- struct{}{}:
			acquired++
		default:
			return acquired
		}
	}
	return acquired
}

func (pm *ProtocolManager) releaseGossipPreverifySlots(n int) {
	for i := 0; i < n; i++ {
		<-pm.gossipPreverifySem
	}
}

// preverifyGossipTxBatch screens out duplicate hashes, malformed structure,
// already-committed/pooled blocks, far embedded acks, and underpriced post-DP
// spam before fanning out stateless SHA3/Ed25519/PoW pre-verification across a
// manager-wide bounded worker semaphore.
func (pm *ProtocolManager) preverifyGossipTxBatch(ctx context.Context, blocks []*nom.AccountBlock) map[*nom.AccountBlock]*verifier.PreverifiedBlock {
	workers := runtime.GOMAXPROCS(0)
	if workers <= 1 || len(blocks) < minParallelGossipPreverifyBlocks || pm.mp == nil || pm.ap == nil {
		return nil
	}
	if pm.ap.ReorgWindowOpen() {
		return nil
	}

	ms, release := pm.mp.GetFrontierMomentumStore()
	if ms == nil {
		return nil
	}
	frontier, fErr := ms.FrontierHeader()
	if fErr != nil {
		frontier = nil
	}
	var (
		isDP            bool
		pF, pW          uint64 = pow.MinResourcePrice, pow.MinResourcePrice
		grace           chain.PriceGrace
		expectedChainID uint64
	)
	if frontier != nil {
		expectedChainID = frontier.ChainIdentifier
		if sporkIdx := pm.mp.SporkIndex(); sporkIdx != nil {
			isDP = sporkIdx.IsSporkActiveAt(frontier.Height, pm.dpSporkID())
		}
		pF, pW = pow.ActivePrices(frontier.Version, frontier.NextFusionPrice, frontier.NextWorkPrice)
		if isDP && frontier.Height > 1 {
			if pPF, pPW, ok, pErr := ms.FrontierParentPrices(); pErr == nil && ok {
				grace.FusionPrice, grace.WorkPrice = pPF, pPW
			}
		}
	}
	if expectedChainID == 0 && pm.params != nil {
		expectedChainID = pm.params.ChainIdentifier()
	}

	var targets []*nom.AccountBlock
	seenHashes := make(map[types.Hash]struct{}, min(len(blocks), maxParallelGossipPreverifyBlocks))
	for _, blk := range blocks {
		if blk == nil || blk.BlockType == nom.BlockTypeContractSend || blk.Hash == types.ZeroHash {
			continue
		}
		if blk.Version == 0 || blk.Height == 0 {
			continue
		}
		if expectedChainID != 0 && blk.ChainIdentifier != expectedChainID {
			continue
		}
		if _, dup := seenHashes[blk.Hash]; dup {
			continue
		}
		isEmbedded := types.IsEmbeddedAddress(blk.Address)
		if !isEmbedded && (len(blk.PublicKey) != 32 || len(blk.Signature) != 64) {
			continue
		}
		if gossipTxFilteredAt(ms, frontier, blk) {
			continue
		}
		if !isEmbedded {
			if pm.ap.HasUncommittedBlock(blk.Address, blk.Identifier()) {
				continue
			}
			// Cheap post-DP price lower-bound screen matching admitAccountBlockWithPreverified
			// so underpriced gossip spam is dropped before spending Ed25519/PoW CPU.
			if isDP && pF >= pow.MinResourcePrice && pW >= pow.MinResourcePrice && !pm.ap.HasUncommittedBlocks(blk.Address) {
				minBase := minUserBlockBasePlasma(blk)
				valid := pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, minBase, pF, pW, true)
				if !valid && grace.FusionPrice >= pow.MinResourcePrice && grace.WorkPrice >= pow.MinResourcePrice {
					valid = pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, minBase, grace.FusionPrice, grace.WorkPrice, true)
				}
				if !valid {
					continue
				}
			}
		}
		seenHashes[blk.Hash] = struct{}{}
		targets = append(targets, blk)
		if len(targets) >= maxParallelGossipPreverifyBlocks {
			break
		}
	}
	release()

	if len(targets) < minParallelGossipPreverifyBlocks {
		return nil
	}
	if workers > maxGossipPreverifyWorkers {
		workers = maxGossipPreverifyWorkers
	}
	if maxUseful := len(targets) / 4; maxUseful < workers {
		workers = maxUseful
	}
	if workers <= 1 {
		return nil
	}
	acquired := pm.tryAcquireGossipPreverifySlots(workers)
	if acquired <= 1 {
		pm.releaseGossipPreverifySlots(acquired)
		return nil
	}
	defer pm.releaseGossipPreverifySlots(acquired)
	workers = acquired

	verdicts := make([]*verifier.PreverifiedBlock, len(targets))
	tg, err := common.NewBoundedTaskGroup(ctx, workers)
	if err != nil {
		return nil
	}
	chunkSize := (len(targets) + workers - 1) / workers
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		start := w * chunkSize
		if start >= len(targets) {
			break
		}
		end := start + chunkSize
		if end > len(targets) {
			end = len(targets)
		}
		wg.Add(1)
		if !tg.Go(func(wctx context.Context) {
			defer wg.Done()
			for i := start; i < end; i++ {
				if wctx.Err() != nil {
					return
				}
				verdicts[i] = verifier.PreverifyAccountBlock(targets[i])
			}
		}) {
			wg.Done()
		}
	}
	wg.Wait()
	tg.Stop()

	out := make(map[*nom.AccountBlock]*verifier.PreverifiedBlock, len(targets))
	for i, pv := range verdicts {
		if pv != nil {
			out[targets[i]] = pv
		}
	}
	return out
}

// handleTxMsg admits gossiped TxMsg blocks on the peer read loop WITHOUT ever
// parking on the AccountPool reorg fence (LUP-196): admissions use a NoWait
// policy, and the first block that meets an open momentum reorg window is,
// together with the rest of its message, handed to the peer's bounded
// deferred admission worker (or dropped once those bounds are exhausted). The
// read loop therefore keeps serving sync requests/replies (e.g. BlocksMsg for
// the downloader) while a reorg is in flight. Filter verdicts, refusals and
// drops never penalize the peer.
func (pm *ProtocolManager) handleTxMsg(ctx context.Context, pp *ProtocolPeer, blocks []*nom.AccountBlock, wireBytes int) {
	for _, blk := range blocks {
		if blk != nil {
			pp.queue.MarkKnownTx(blk.Hash)
		}
	}
	var preverified map[*nom.AccountBlock]*verifier.PreverifiedBlock
	if pp.deferredPending.Load() == 0 {
		preverified = pm.preverifyGossipTxBatch(ctx, blocks)
	}
	var accepted []*nom.AccountBlock
	for i, blk := range blocks {
		if blk == nil || blk.BlockType == nom.BlockTypeContractSend {
			continue
		}
		if pp.deferredPending.Load() > 0 {
			// Earlier blocks from this peer are still awaiting deferred
			// admission: queue behind them to preserve gossip order.
			pm.deferTxs(pp, blocks[i:], wireBytes)
			break
		}
		var pv *verifier.PreverifiedBlock
		if preverified != nil {
			pv = preverified[blk]
		}
		err := pm.admitGossipTxWithPreverified(ctx, blk, chain.AdmissionWaitPolicy{NoWait: true}, pv)
		if errors.Is(err, chain.ErrAccountPoolReorgInProgress) {
			pm.deferTxs(pp, blocks[i:], wireBytes)
			break
		}
		if err == nil {
			accepted = append(accepted, blk)
		}
	}
	if len(accepted) > 0 {
		pm.BroadcastTxs(accepted)
	}
}

// deferTxs queues blocks (a TxMsg tail) for pp's deferred admission worker,
// charging wireBytes against the global MaxDeferredTxBytes budget. Over budget,
// with a full per-peer queue, or without a worker, the blocks are dropped
// (gossip is best-effort; the peer is not penalized). Read-loop only.
func (pm *ProtocolManager) deferTxs(pp *ProtocolPeer, blocks []*nom.AccountBlock, wireBytes int) {
	if pp.deferredTxs == nil || len(blocks) == 0 {
		return
	}
	charge := int64(wireBytes)
	if charge <= 0 {
		charge = 1
	}
	if pm.deferredTxBytes.Add(charge) > MaxDeferredTxBytes {
		pm.deferredTxBytes.Add(-charge)
		pm.logDeferredTxDrop(pp, len(blocks), "global deferred TxMsg byte budget exhausted")
		return
	}
	pp.deferredPending.Add(1)
	select {
	case pp.deferredTxs <- deferredTxBatch{blocks: blocks, charge: charge}:
	default:
		pp.deferredPending.Add(-1)
		pm.deferredTxBytes.Add(-charge)
		pm.logDeferredTxDrop(pp, len(blocks), "per-peer deferred TxMsg queue full")
	}
}

func (pm *ProtocolManager) logDeferredTxDrop(pp *ProtocolPeer, n int, reason string) {
	if pm.logger != nil {
		pm.logger.Debug("dropping gossiped txs deferred by momentum reorg",
			"peer", pp.ID().ShortHex(),
			"txs", n,
			"reason", reason,
		)
	}
}

// runDeferredTxAdmissions admits TxMsg tails the read loop deferred because
// they met an open momentum reorg window. Unlike the read loop it may park on
// the fence, bounded by one MaxAdmissionReorgWait budget per batch and by the
// peer session ctx (disconnect / node shutdown wake it immediately).
func (pm *ProtocolManager) runDeferredTxAdmissions(ctx context.Context, pp *ProtocolPeer) {
	for {
		select {
		case <-ctx.Done():
			return
		case batch := <-pp.deferredTxs:
			pm.admitDeferredTxBatch(ctx, batch)
			pm.deferredTxBytes.Add(-batch.charge)
			pp.deferredPending.Add(-1)
		}
	}
}

func (pm *ProtocolManager) admitDeferredTxBatch(ctx context.Context, batch deferredTxBatch) {
	deadline := time.Now().Add(chain.MaxAdmissionReorgWait)
	var accepted []*nom.AccountBlock
	for _, blk := range batch.blocks {
		if ctx.Err() != nil {
			return
		}
		if blk == nil || blk.BlockType == nom.BlockTypeContractSend {
			continue
		}
		// One parking budget per batch: once spent, remaining blocks are
		// still admitted when no window is open, but never park again.
		policy := chain.AdmissionWaitPolicy{NoWait: true}
		if remaining := time.Until(deadline); remaining > 0 {
			policy = chain.AdmissionWaitPolicy{MaxWait: remaining}
		}
		if err := pm.admitGossipTx(ctx, blk, policy); err == nil {
			accepted = append(accepted, blk)
		}
	}
	if len(accepted) > 0 {
		pm.BroadcastTxs(accepted)
	}
}

// releaseDeferredTxs discards batches still queued for pp once both its read
// loop and its deferred admission worker have stopped, returning their bytes
// to the global budget.
func (pm *ProtocolManager) releaseDeferredTxs(pp *ProtocolPeer) {
	if pp.deferredTxs == nil {
		return
	}
	for {
		select {
		case batch := <-pp.deferredTxs:
			pm.deferredTxBytes.Add(-batch.charge)
			pp.deferredPending.Add(-1)
		default:
			return
		}
	}
}

// admitGossipTx applies the exact spec/08 §2.1 TxMsg admission filters and
// admits blk under policy:
//  1. Skip ContractSend (blockType == 4),
//  2. Skip blocks already committed in MomentumStore,
//  3. Skip embedded contract blocks with frontier.Height - MA.Height >= 360.
//
// Filters 2 and 3 read chain state, so they run INSIDE the same AccountPool
// admission attempt and against the same pinned frontier view as validation
// (LUP-196): a skip verdict reached against a losing side chain or a
// rolled-back frontier is discarded and re-evaluated after the reorg window,
// exactly like a validation verdict. Returns errGossipTxFiltered when skipped.
func (pm *ProtocolManager) admitGossipTx(ctx context.Context, blk *nom.AccountBlock, policy chain.AdmissionWaitPolicy) error {
	return pm.admitGossipTxWithPreverified(ctx, blk, policy, nil)
}

func (pm *ProtocolManager) admitGossipTxWithPreverified(ctx context.Context, blk *nom.AccountBlock, policy chain.AdmissionWaitPolicy, pv *verifier.PreverifiedBlock) error {
	if blk == nil || blk.BlockType == nom.BlockTypeContractSend {
		return errGossipTxFiltered
	}
	return pm.admitAccountBlockWithPreverified(ctx, blk, policy, true, pv)
}

// gossipTxFilteredAt reports whether filters 2-3 of admitGossipTx skip blk at
// the pinned frontier view ms (frontier may be nil if unreadable).
func gossipTxFilteredAt(ms *chain.MomentumStore, frontier *nom.Momentum, blk *nom.AccountBlock) bool {
	if hdr, err := ms.GetAccountHeaderByHash(blk.Hash); err == nil && hdr != nil {
		return true
	}
	if types.IsEmbeddedAddress(blk.Address) {
		var frontierH uint64
		if frontier != nil {
			frontierH = frontier.Height
		}
		if IsFarEmbeddedAck(frontierH, blk.MomentumAcknowledged.Height) {
			return true
		}
	}
	return false
}

// AdmitAccountBlock verifies and inserts a single AccountBlock into AccountPool
// via Supervisor.ApplyBlock (RPC SubmitTx / mempool path).
//
// Validation and insertion run inside AccountPool.AdmitAccountBlockTransaction
// so the block is never validated against transient momentum-reorg state and
// never reported admitted and then silently discarded by a failed reorg's
// AccountPool restore (LUP-196). Holds no lock while waiting on the fence.
// Under a ctx carrying an enclosing admission (AccountPool.ContextWithAdmission)
// it joins that attempt instead of taking its own ticket.
func (pm *ProtocolManager) AdmitAccountBlock(ctx context.Context, blk *nom.AccountBlock) error {
	return pm.admitAccountBlock(ctx, blk, chain.AdmissionWaitPolicy{}, false)
}

func (pm *ProtocolManager) admitAccountBlock(ctx context.Context, blk *nom.AccountBlock, policy chain.AdmissionWaitPolicy, gossip bool) error {
	return pm.admitAccountBlockWithPreverified(ctx, blk, policy, gossip, nil)
}

func (pm *ProtocolManager) admitAccountBlockWithPreverified(ctx context.Context, blk *nom.AccountBlock, policy chain.AdmissionWaitPolicy, gossip bool, pv *verifier.PreverifiedBlock) error {
	if blk == nil {
		return ErrNilBlock
	}
	if pm.ap == nil || pm.sup == nil {
		return fmt.Errorf("protocol: AccountPool and Supervisor required for tx admission")
	}
	runAttempt := func(admit chain.AdmitWithGraceFunc) error {
		ms, release := pm.mp.GetFrontierMomentumStore()
		if ms == nil {
			return chain.ErrMomentumPoolClosed
		}
		defer release()

		frontier, fErr := ms.FrontierHeader()
		if fErr != nil {
			frontier = nil
		}
		if gossip {
			if gossipTxFilteredAt(ms, frontier, blk) {
				return errGossipTxFiltered
			}
			// O(1) duplicate suppression for user blocks already in AccountPool
			// (avoids redundant Ed25519/PoW/VM work on periodic re-broadcasts).
			if !types.IsEmbeddedAddress(blk.Address) && pm.ap.HasUncommittedBlock(blk.Address, blk.Identifier()) {
				return errGossipTxFiltered
			}
		}

		var (
			isDP   bool
			pF, pW uint64 = pow.MinResourcePrice, pow.MinResourcePrice
			grace  chain.PriceGrace
		)
		if frontier != nil {
			isDP = pm.mp.SporkIndex().IsSporkActiveAt(frontier.Height, pm.dpSporkID())
			pF, pW = pow.ActivePrices(frontier.Version, frontier.NextFusionPrice, frontier.NextWorkPrice)
			// Allow a 1-step parent-momentum price grace window on P2P TxMsg
			// gossip admission to eliminate the single-momentum rising-price
			// boundary drop race; ContentSelector and momentum verification
			// still strictly enforce ValidPrice against the exact momentum prices.
			if gossip && isDP && frontier.Height > 1 && !types.IsEmbeddedAddress(blk.Address) {
				if pPF, pPW, ok, pErr := ms.FrontierParentPrices(); pErr == nil && ok {
					grace.FusionPrice, grace.WorkPrice = pPF, pPW
				}
			}
		}

		// Cheap pre-verification price reject for gossiped user blocks on
		// accounts with no uncommitted entries (guaranteed not to be a Case-2
		// competing fork replacement): drops underpriced gossip spam before
		// Ed25519/PoW/VM work using a strict lower bound on canonical BasePlasma.
		if gossip && isDP && pF >= pow.MinResourcePrice && pW >= pow.MinResourcePrice &&
			!types.IsEmbeddedAddress(blk.Address) && !pm.ap.HasUncommittedBlocks(blk.Address) {
			minBase := minUserBlockBasePlasma(blk)
			valid := pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, minBase, pF, pW, true)
			if !valid && grace.FusionPrice >= pow.MinResourcePrice && grace.WorkPrice >= pow.MinResourcePrice {
				valid = pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, minBase, grace.FusionPrice, grace.WorkPrice, true)
			}
			if !valid {
				return pow.ErrBlockPriceTooSmall
			}
		}

		vctx := verifier.NewPoolContext(pm.mp, pm.ap, pm.params)
		if pv != nil {
			vctx = vctx.WithPreverified(pv)
		}
		tx, err := pm.sup.ApplyBlock(vctx, blk, supervisor.ApplyOptions{
			StrictPoW:            true,
			ContractReceiveRules: true,
			External:             true,
			MomentumStore:        ms,
			StoreLoader:          pm.mp.GetMomentumStoreAt,
		})
		if err != nil {
			return err
		}
		return admit(tx, isDP, pF, pW, grace)
	}
	if gossip {
		return pm.ap.AdmitAccountBlockTransactionWithGrace(ctx, policy, runAttempt)
	}
	return pm.ap.AdmitAccountBlockTransactionWith(ctx, policy, func(admit chain.AdmitFunc) error {
		return runAttempt(func(tx *chain.AccountBlockTransaction, isDP bool, pF, pW uint64, _ chain.PriceGrace) error {
			return admit(tx, isDP, pF, pW)
		})
	})
}

// minUserBlockBasePlasma returns a strict, spork-independent lower bound on
// canonical BasePlasma for a non-embedded user AccountBlock so underpriced
// gossip spam can be rejected before running Ed25519/PoW/VM verification.
func minUserBlockBasePlasma(blk *nom.AccountBlock) uint64 {
	if blk == nil || blk.IsReceiveBlock() {
		return pow.AccountBlockBasePlasma
	}
	if types.IsEmbeddedAddress(blk.ToAddress) {
		return pow.EmbeddedSimplePlasma
	}
	if len(blk.Data) > pow.MaxDataLength {
		return pow.AccountBlockBasePlasma
	}
	return pow.AccountBlockBasePlasma + uint64(len(blk.Data))*pow.ABByteDataPlasma
}

// BroadcastMomentum propagates dm across connected peers that do not yet know
// dm.Momentum.Hash (spec/08 §2.2):
//   - propagate == true: sends NewBlockMsg (0x17) to min(N, 10+floor(sqrt(N-10)))
//     peers and NewBlockHashesMsg (0x11) to the remaining peers. Legacy DevP2P
//     peers selected for the NewBlockMsg are sent the NewBlockHashesMsg after
//     it, also when only the latter still fits in the queue.
//   - propagate == false: sends NewBlockHashesMsg (0x11) to all eligible peers.
//
// Overflow drops silently WITHOUT marking dm.Momentum.Hash known on that peer.
func (pm *ProtocolManager) BroadcastMomentum(dm *nom.DetailedMomentum, propagate bool) {
	if dm == nil || dm.Momentum == nil {
		return
	}
	mHash := dm.Momentum.Hash
	peers := pm.snapshotPeers()
	eligible := make([]*ProtocolPeer, 0, len(peers))
	for _, p := range peers {
		if !p.queue.KnownBlocks().Has(mHash) {
			eligible = append(eligible, p)
		}
	}
	if len(eligible) == 0 {
		return
	}

	hashPayload, err := EncodeHashListMsg([]types.Hash{mHash})
	if err != nil {
		return
	}

	if !propagate {
		for _, p := range eligible {
			p.queue.EnqueueMomentum(NewBlockHashesMsg, mHash, hashPayload)
		}
		return
	}

	fullPayload, err := EncodeNewBlockMsg(NewBlockData{
		Momentum:      dm.Momentum,
		AccountBlocks: dm.AccountBlocks,
	})
	if err != nil {
		return
	}

	fullPeers, hashPeers := SelectMomentumBroadcastTargets(eligible)
	for _, p := range fullPeers {
		p.queue.EnqueueMomentum(NewBlockMsg, mHash, fullPayload)
		// go-zenon v0.0.10 ignores a NewBlockMsg while it does not consider
		// itself synced, because a peer advertises a height above its own or
		// it has too few peers, but it handles an announcement regardless. It
		// sends the momentums it produces both ways itself.
		if p.peer.Legacy() {
			p.queue.EnqueueMomentum(NewBlockHashesMsg, mHash, hashPayload)
		}
	}
	for _, p := range hashPeers {
		p.queue.EnqueueMomentum(NewBlockHashesMsg, mHash, hashPayload)
	}
}

// dpSporkID returns the configured DynamicPlasmaSpork ID for pm.
func (pm *ProtocolManager) dpSporkID() types.Hash {
	if pm != nil && pm.params != nil {
		return types.Hash(pm.params.Config().DynamicPlasmaSporkID)
	}
	return types.DynamicPlasmaSpork
}

// isDynamicPlasmaActiveAtFrontier reports whether DynamicPlasmaSpork is active
// at the current canonical frontier momentum.
func (pm *ProtocolManager) isDynamicPlasmaActiveAtFrontier() bool {
	if pm == nil || pm.mp == nil {
		return false
	}
	sporkIdx := pm.mp.SporkIndex()
	if sporkIdx == nil {
		return false
	}
	ms, release := pm.mp.GetFrontierMomentumStore()
	if ms == nil {
		return false
	}
	frontier, err := ms.FrontierHeader()
	release()
	if err != nil || frontier == nil {
		return false
	}
	return sporkIdx.IsSporkActiveAt(frontier.Height, pm.dpSporkID())
}

// BroadcastTxs propagates blocks via TxMsg (0x12) to peers that do not yet know
// them, disconnecting any peer hitting ErrTxQueueOverflow with DiscUselessPeer
// (spec/08 §2.2, OWNERSHIP.tsv).
//
// While DynamicPlasmaSpork is inactive at the frontier (pre-DP Alphanet
// mainnet), outbound coalescing is bypassed and each block is sent in its own
// single-block TxMsg frame so legacy go-zenon peers (whose AddAccountBlocks
// aborts a multi-block frame on the first failing block while marking every
// hash in the frame known) never silently drop valid trailing blocks.
//
// Once DynamicPlasmaSpork is active and outbound coalescing is enabled, blocks
// are batched across a short flush window (default 25ms, flushing immediately
// at 64 blocks or 512 KiB) so 100–200+ TPS bursts do not flood
// BroadcastQueueMaxMsgs (1,024) with single-block frames.
func (pm *ProtocolManager) BroadcastTxs(blocks []*nom.AccountBlock) {
	if len(blocks) == 0 || pm.PeerCount() == 0 {
		return
	}
	if !pm.isDynamicPlasmaActiveAtFrontier() {
		if pm.txBatch != nil && pm.txBatchActive.Load() {
			pm.broadcastPreDPSerialized(blocks)
			return
		}
		pm.broadcastTxsSingleFrames(blocks)
		return
	}
	if pm.txBatchActive.Load() && pm.txBatch != nil {
		pm.enqueueTxBatch(blocks)
		return
	}
	pm.broadcastTxsNow(blocks)
}
