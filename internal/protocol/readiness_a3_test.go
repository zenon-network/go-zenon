package protocol_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// staticHeadSyncPeer is a minimal SyncPeer with a mutable head height that
// serves no hashes or blocks (simulating honest peers at the tip or a lying
// peer advertising an unreachable height).
type staticHeadSyncPeer struct {
	mu     sync.Mutex
	id     p2p.NodeID
	hash   types.Hash
	height uint64
}

func (p *staticHeadSyncPeer) ID() p2p.NodeID { return p.id }
func (p *staticHeadSyncPeer) Head() (types.Hash, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hash, p.height
}
func (p *staticHeadSyncPeer) setHead(h types.Hash, height uint64) {
	p.mu.Lock()
	p.hash = h
	p.height = height
	p.mu.Unlock()
}
func (p *staticHeadSyncPeer) RequestHashesFromNumber(uint64, uint64) error { return nil }
func (p *staticHeadSyncPeer) RequestHashes(types.Hash, uint64) error       { return nil }
func (p *staticHeadSyncPeer) RequestBlocks([]types.Hash) error             { return nil }
func (p *staticHeadSyncPeer) Disconnect(p2p.DiscReason)                    {}

// TestDownloaderReadyToProduceNotBlockedByLyingPeerOnLiveChain reproduces A3:
// three honest peers advancing with the live chain every 10s plus one peer
// advertising height 5,000,000 and serving nothing. Neither gossip/frontier
// advances nor SyncInfo() calls may reset the 60s stall clock, so the pillar
// must become ready after ProducerStallWindow and stay ready for all remaining
// slots across 180 slots.
func TestDownloaderReadyToProduceNotBlockedByLyingPeerOnLiveChain(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		MinPeers:    1,
		Clock:       env.clock,
	})

	honest := []*staticHeadSyncPeer{
		{id: makeNodeID(7001), hash: env.genesis.Hash, height: 1},
		{id: makeNodeID(7002), hash: env.genesis.Hash, height: 1},
		{id: makeNodeID(7003), hash: env.genesis.Hash, height: 1},
	}
	for _, p := range honest {
		dl.RegisterPeer(p)
	}
	lying := &staticHeadSyncPeer{
		id:     makeNodeID(7099),
		hash:   types.Hash{0xde, 0xad},
		height: 5_000_000,
	}
	dl.RegisterPeer(lying)

	const totalSlots = 180
	readySlots := 0
	for slot := 1; slot <= totalSlots; slot++ {
		// Simulate the live chain advancing by one momentum every 10s via
		// gossip/local production (outside Downloader).
		env.clock.Advance(10 * time.Second)
		dm := env.appendEmptyMomentum(t, 10)
		for _, p := range honest {
			p.setHead(dm.Momentum.Hash, dm.Momentum.Height)
		}

		// Calling SyncInfo must NEVER reset the ReadyToProduce stall clock.
		info := dl.SyncInfo()
		if info.State != protocol.SyncStateSyncing || info.TargetHeight != 5_000_000 {
			t.Fatalf("slot %d: SyncInfo = %+v, want Syncing/5000000", slot, info)
		}
		if dl.ReadyToProduce() {
			readySlots++
		}
	}

	// Slots 1..5 (10s..50s) are within the initial 60s ProducerStallWindow;
	// slots 6..180 (60s..1800s) MUST all be ready (175/180 slots).
	if readySlots != 175 {
		t.Fatalf("readySlots = %d / %d, want 175 (A3 regression: gossip/frontier advances reset stall timer)", readySlots, totalSlots)
	}
}

// TestDownloaderSyncInfoKeepsBackedOffPeersWhileBehind verifies that transient
// unproductive backoff (which also hits honest peers after a 9s block timeout
// during link stalls) does NOT collapse SyncInfo to SyncDone or skip the 60s
// ProducerStallWindow when the node is far behind its peers.
func TestDownloaderSyncInfoKeepsBackedOffPeersWhileBehind(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		MinPeers:    8,
		Clock:       env.clock,
	})

	peers := make([]*staticHeadSyncPeer, 8)
	for i := range peers {
		peers[i] = &staticHeadSyncPeer{
			id:     makeNodeID(uint64(7101 + i)),
			hash:   types.Hash{byte(i + 1)},
			height: 2_000,
		}
		dl.RegisterPeer(peers[i])
	}

	// Simulate a transient link stall putting all 8 honest peers into 1m backoff.
	for _, p := range peers {
		dl.MarkUnproductive(p.ID())
	}

	// SyncInfo MUST still report Syncing with TargetHeight=2000, and
	// ReadyToProduce MUST stay false until ProducerStallWindow (60s) elapses.
	if info := dl.SyncInfo(); info.State != protocol.SyncStateSyncing || info.TargetHeight != 2_000 {
		t.Fatalf("all peers transiently backed off: SyncInfo = %+v, want Syncing/2000", info)
	}
	if dl.ReadyToProduce() {
		t.Fatalf("node far behind with transiently backed-off honest peers must NOT skip ProducerStallWindow")
	}

	env.clock.Advance(59 * time.Second)
	if dl.ReadyToProduce() {
		t.Fatalf("at 59s stall, ReadyToProduce must still be false")
	}
	env.clock.Advance(1 * time.Second)
	if !dl.ReadyToProduce() {
		t.Fatalf("at 60s stall, ReadyToProduce must fall back to true")
	}
}

// TestDownloaderReadyToProduceMinPeersTransitionAndDownloaderProgress verifies:
//   - Transitioning from < MinPeers to >= MinPeers starts a fresh 60s stall window.
//   - Additional peers joining after MinPeers is met do NOT reset the stall window.
//   - Real downloader imports DO reset the stall window while sync progresses.
func TestDownloaderReadyToProduceMinPeersTransitionAndDownloaderProgress(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	validBatch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 4, 10)
	hashesByNum := make(map[uint64]types.Hash, len(validBatch))
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, len(validBatch))
	for _, dm := range validBatch {
		hashesByNum[dm.Momentum.Height] = dm.Momentum.Hash
		blocksByHash[dm.Momentum.Hash] = dm
	}

	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,
		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		HasMomentum: func(h types.Hash) bool {
			ms, rel := env.mp.GetFrontierMomentumStore()
			if ms == nil {
				return false
			}
			defer rel()
			m, err := ms.ByHash(h)
			return err == nil && m != nil
		},
		ImportBatch: rm.ApplyAttributedBatch,
		Quarantine:  rm.Quarantine(),
		MinPeers:    2,
		Clock:       env.clock,
	})

	// Spend 120s below MinPeers (partitioned node).
	env.clock.Advance(120 * time.Second)
	if dl.ReadyToProduce() {
		t.Fatalf("with 0 peers (< MinPeers=2), ReadyToProduce must be false")
	}

	// Register 2 peers -> crosses MinPeers=2, starting a fresh 60s stall window.
	p1 := &staticHeadSyncPeer{id: makeNodeID(7201), hash: validBatch[3].Momentum.Hash, height: 5}
	p2 := &mockSyncPeer{
		id:           makeNodeID(7202),
		headHash:     validBatch[3].Momentum.Hash,
		headHeight:   5,
		hashesByNum:  hashesByNum,
		blocksByHash: blocksByHash,
		dl:           dl,
	}
	dl.RegisterPeer(p1)
	if dl.ReadyToProduce() {
		t.Fatalf("with 1 peer (< MinPeers=2), ReadyToProduce must be false")
	}
	dl.RegisterPeer(p2)
	if dl.ReadyToProduce() {
		t.Fatalf("immediately after crossing MinPeers=2 with higher-TD peers, ReadyToProduce must be false")
	}

	// Adding a 3rd peer at +30s MUST NOT reset the stall timer.
	env.clock.Advance(30 * time.Second)
	p3 := &staticHeadSyncPeer{id: makeNodeID(7203), hash: types.Hash{0xcc}, height: 999}
	dl.RegisterPeer(p3)
	env.clock.Advance(29 * time.Second)
	if dl.ReadyToProduce() {
		t.Fatalf("at 59s since crossing MinPeers, ReadyToProduce must still be false")
	}
	env.clock.Advance(1 * time.Second)
	if !dl.ReadyToProduce() {
		t.Fatalf("at 60s since crossing MinPeers (ignoring 3rd peer arrival), ReadyToProduce must be true")
	}

	// Now run a genuine downloader sync against p2 (importing heights 2..5):
	// that real downloader import MUST reset lastSyncProgress so that while p3
	// still advertises height 999, ReadyToProduce goes back to false for 60s.
	if err := dl.SynchroniseWith(context.Background(), p2); err != nil {
		t.Fatalf("SynchroniseWith(p2): %v", err)
	}
	if env.mp.Height() != 5 {
		t.Fatalf("height after sync = %d, want 5", env.mp.Height())
	}
	if dl.ReadyToProduce() {
		t.Fatalf("right after genuine downloader import with higher peer still present, ReadyToProduce must be false")
	}
	env.clock.Advance(59 * time.Second)
	if dl.ReadyToProduce() {
		t.Fatalf("59s after downloader import, ReadyToProduce must still be false")
	}
	env.clock.Advance(1 * time.Second)
	if !dl.ReadyToProduce() {
		t.Fatalf("60s after last downloader import, ReadyToProduce must be true")
	}
}

// reorgStageDripPeer triggers the Downloader's reorg rewind and then delivers
// blocks at/below the local frontier height into reorgStage while never
// delivering blocks above the frontier (exercising the A3 staged-reorg bypass).
type reorgStageDripPeer struct {
	id         p2p.NodeID
	headHeight uint64
	dl         *protocol.Downloader

	mu       sync.Mutex
	rewound  bool
	blocks   map[types.Hash]*nom.DetailedMomentum
	hashByH  map[uint64]types.Hash
	onStaged chan struct{}
	staged   bool
}

func (p *reorgStageDripPeer) ID() p2p.NodeID             { return p.id }
func (p *reorgStageDripPeer) Head() (types.Hash, uint64) { return types.Hash{0xee}, p.headHeight }
func (p *reorgStageDripPeer) Disconnect(p2p.DiscReason)  {}
func (p *reorgStageDripPeer) RequestHashes(types.Hash, uint64) error {
	return nil
}

func (p *reorgStageDripPeer) RequestHashesFromNumber(from uint64, count uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if from > 2 && !p.rewound {
		// First request at curH+1: return a single misplaced hash to trigger
		// ErrBatchMisplaced and force the reorg rewind to height 2.
		if h, ok := p.hashByH[from]; ok {
			go p.dl.DeliverHashes(p.id, []types.Hash{h})
		}
		return nil
	}
	p.rewound = true
	// After rewind: return heights [2..from+count-1] that exist in hashByH
	// (including a missing gap above curH so heights <= curH stay in reorgStage).
	var desc []types.Hash
	for h := from; h < from+count; h++ {
		if hash, ok := p.hashByH[h]; ok {
			desc = append([]types.Hash{hash}, desc...)
		} else {
			break
		}
	}
	if len(desc) > 0 {
		go p.dl.DeliverHashes(p.id, desc)
	}
	return nil
}

func (p *reorgStageDripPeer) RequestBlocks(hashes []types.Hash) error {
	p.mu.Lock()
	var reply []*nom.DetailedMomentum
	for _, h := range hashes {
		if dm, ok := p.blocks[h]; ok {
			reply = append(reply, dm)
		}
	}
	rewound := p.rewound
	p.mu.Unlock()
	if len(reply) > 0 {
		go func() {
			p.dl.DeliverBlocks(p.id, reply)
			if rewound {
				p.mu.Lock()
				if !p.staged && p.onStaged != nil {
					p.staged = true
					close(p.onStaged)
				}
				p.mu.Unlock()
			}
		}()
	}
	return nil
}

// TestDownloaderReadyToProduceNotPinnedByStagedReorgBlocks verifies that
// unverified blocks parked in reorgStage (which populate inFlightImportSet for
// delivery-claim tracking) do NOT hold ReadyToProduce() false once
// ProducerStallWindow has elapsed with zero chunks handed to the importer.
func TestDownloaderReadyToProduceNotPinnedByStagedReorgBlocks(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	// Canonical chain heights 1..6.
	moms := []*nom.Momentum{env.genesis}
	for i := 0; i < 5; i++ {
		moms = append(moms, env.appendEmptyMomentum(t, 10).Momentum)
	}

	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,
		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		HasMomentum: func(h types.Hash) bool {
			ms, rel := env.mp.GetFrontierMomentumStore()
			if ms == nil {
				return false
			}
			defer rel()
			m, err := ms.ByHash(h)
			return err == nil && m != nil
		},
		ImportBatch: rm.ApplyAttributedBatch,
		Quarantine:  rm.Quarantine(),
		MinPeers:    1,
		Clock:       env.clock,
	})

	// Build a bogus fork from genesis (heights 2..7): serve height 7 first to
	// trigger ErrBatchMisplaced, then serve heights 2..5 (<= curH=6) while
	// withholding height 6 so 2..5 remain parked in reorgStage!
	fakeFork := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 6, 13)
	hashByH := make(map[uint64]types.Hash)
	blocks := make(map[types.Hash]*nom.DetailedMomentum)
	for _, dm := range fakeFork {
		hashByH[dm.Momentum.Height] = dm.Momentum.Hash
		if dm.Momentum.Height != 6 { // withhold height 6 so 2..5 stay staged
			blocks[dm.Momentum.Hash] = dm
		}
	}
	// Ensure height 7 is misplaced relative to canonical height 6.
	peer := &reorgStageDripPeer{
		id:         makeNodeID(7301),
		headHeight: 20,
		dl:         dl,
		blocks:     blocks,
		hashByH:    hashByH,
		onStaged:   make(chan struct{}),
	}
	dl.RegisterPeer(peer)

	// Advance past ProducerStallWindow so only an active importer chunk could
	// hold ReadyToProduce() false.
	env.clock.Advance(protocol.ProducerStallWindow)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- dl.SynchroniseWith(ctx, peer)
	}()

	select {
	case <-peer.onStaged:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for staged reorg blocks to be delivered")
	}

	// Wait until Downloader moves heights 2..5 out of blockCache into reorgStage
	// (visible as InFlightImportCount > 0 with zero chunks submitted to importer).
	deadline := time.Now().Add(5 * time.Second)
	for dl.InFlightImportCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := dl.InFlightImportCount(); got == 0 {
		t.Fatal("expected staged reorg blocks to populate inFlightImportSet")
	}
	if !dl.ReadyToProduce() {
		t.Fatalf("ReadyToProduce() = false while blocks are only parked in reorgStage (InFlightImportCount=%d); staged blocks must not block production", dl.InFlightImportCount())
	}

	cancel()
	<-done
}

// TestDownloaderEarlySessionExitPreservesCommittedSyncProgress verifies that
// recording sync progress inside the importer goroutine preserves progress even
// when SynchroniseWith exits early (e.g., cancellation or header-send failure)
// before drainImportResults ever drains imp.resCh.
func TestDownloaderEarlySessionExitPreservesCommittedSyncProgress(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	validBatch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 4, 10)
	hashesByNum := make(map[uint64]types.Hash, len(validBatch))
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, len(validBatch))
	for _, dm := range validBatch {
		hashesByNum[dm.Momentum.Height] = dm.Momentum.Hash
		blocksByHash[dm.Momentum.Hash] = dm
	}

	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,
		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		HasMomentum: func(h types.Hash) bool {
			ms, rel := env.mp.GetFrontierMomentumStore()
			if ms == nil {
				return false
			}
			defer rel()
			m, err := ms.ByHash(h)
			return err == nil && m != nil
		},
		ImportBatch: func(ictx context.Context, attr protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			out, aerr := rm.ApplyAttributedBatch(ictx, attr, batch)
			if out.Imported > 0 {
				// Cancel session immediately after commit so SynchroniseWith
				// exits without draining imp.resCh.
				cancel()
			}
			return out, aerr
		},
		Quarantine: rm.Quarantine(),
		MinPeers:   1,
		Clock:      env.clock,
	})

	// Advertise headHeight 10 (> committed height 5) via partialSilentPeer so
	// curH < targetH holds even if drainImportResults drains the completed chunk
	// before ctx.Err() is checked, guaranteeing ErrSyncCancelled deterministically.
	origin := &partialSilentPeer{
		id:           makeNodeID(7401),
		headHash:     types.Hash{0xfc},
		headHeight:   10,
		hashesByNum:  hashesByNum,
		blocksByHash: blocksByHash,
		dl:           dl,
	}
	higherPeer := &staticHeadSyncPeer{
		id:     makeNodeID(7402),
		hash:   types.Hash{0xfe},
		height: 1_000,
	}
	dl.RegisterPeer(origin)
	dl.RegisterPeer(higherPeer)

	// Make initial lastSyncProgress stale (> 60s old) before the session starts.
	env.clock.Advance(65 * time.Second)
	if !dl.ReadyToProduce() {
		t.Fatalf("before session starts (>60s stale), ReadyToProduce expected true")
	}

	// SynchroniseWith commits heights 2..5 in the importer goroutine, then exits
	// immediately on cancellation without draining resCh while still far behind 1000.
	if err := dl.SynchroniseWith(ctx, origin); !errors.Is(err, protocol.ErrSyncCancelled) {
		t.Fatalf("SynchroniseWith = %v, want ErrSyncCancelled", err)
	}
	if env.mp.Height() != 5 {
		t.Fatalf("height after partial session = %d, want 5", env.mp.Height())
	}

	// Because the importer goroutine recorded lastSyncProgress immediately upon
	// committing heights 2..5, ReadyToProduce MUST be false for the next 60s.
	if dl.ReadyToProduce() {
		t.Fatalf("ReadyToProduce() = true immediately after committing heights 2..5 (progress lost on early session exit)")
	}
	env.clock.Advance(59 * time.Second)
	if dl.ReadyToProduce() {
		t.Fatalf("at 59s after committed import, ReadyToProduce must still be false")
	}
	env.clock.Advance(1 * time.Second)
	if !dl.ReadyToProduce() {
		t.Fatalf("at 60s after committed import, ReadyToProduce must return true")
	}
}

// TestDownloaderPreverifiedImportRecordsSyncProgress exercises the production
// PreverifyBatch + ImportPreverified path (used by ProtocolManager) and verifies
// that recordSyncProgress() runs immediately on commit even if the session exits
// before draining resCh.
func TestDownloaderPreverifiedImportRecordsSyncProgress(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	validBatch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 4, 10)
	hashesByNum := make(map[uint64]types.Hash, len(validBatch))
	blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, len(validBatch))
	for _, dm := range validBatch {
		hashesByNum[dm.Momentum.Height] = dm.Momentum.Hash
		blocksByHash[dm.Momentum.Hash] = dm
	}

	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool:     env.mp,
		NomStore:         env.nomStore,
		HotCache:         env.hotCache,
		MomentumVM:       env.mvm,
		Params:           env.params,
		Clock:            env.clock,
		MaxBatchSize:     16,
		PreverifyWorkers: 2,
		PrefetchWorkers:  2,
		SealVerifier:     nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		MomentumVM:   env.mvm,
		Pipeline:     pipe,
		Params:       env.params,
		Clock:        env.clock,
		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		HasMomentum: func(h types.Hash) bool {
			ms, rel := env.mp.GetFrontierMomentumStore()
			if ms == nil {
				return false
			}
			defer rel()
			m, err := ms.ByHash(h)
			return err == nil && m != nil
		},
		PreverifyBatch: pipe.Preverify,
		ImportPreverified: func(ictx context.Context, attr protocol.BatchAttribution, pre []*pipeline.PreverifiedDetailed) (protocol.ReorgOutcome, error) {
			out, aerr := rm.ApplyAttributedBatchPreverified(ictx, attr, pre)
			if out.Imported > 0 {
				cancel()
			}
			return out, aerr
		},
		Quarantine: rm.Quarantine(),
		MinPeers:   1,
		Clock:      env.clock,
	})

	// Advertise headHeight 10 (> committed height 5) via partialSilentPeer so
	// curH < targetH holds even if drainImportResults drains the completed chunk
	// before ctx.Err() is checked, guaranteeing ErrSyncCancelled deterministically.
	origin := &partialSilentPeer{
		id:           makeNodeID(7451),
		headHash:     types.Hash{0xfb},
		headHeight:   10,
		hashesByNum:  hashesByNum,
		blocksByHash: blocksByHash,
		dl:           dl,
	}
	higherPeer := &staticHeadSyncPeer{
		id:     makeNodeID(7452),
		hash:   types.Hash{0xfd},
		height: 1_000,
	}
	dl.RegisterPeer(origin)
	dl.RegisterPeer(higherPeer)

	env.clock.Advance(65 * time.Second)
	if !dl.ReadyToProduce() {
		t.Fatalf("before session starts (>60s stale), ReadyToProduce expected true")
	}

	if err := dl.SynchroniseWith(ctx, origin); !errors.Is(err, protocol.ErrSyncCancelled) {
		t.Fatalf("SynchroniseWith = %v, want ErrSyncCancelled", err)
	}
	if env.mp.Height() != 5 {
		t.Fatalf("height after preverified commit = %d, want 5", env.mp.Height())
	}
	if dl.ReadyToProduce() {
		t.Fatalf("ReadyToProduce() = true right after ImportPreverified commit")
	}
	env.clock.Advance(59 * time.Second)
	if dl.ReadyToProduce() {
		t.Fatalf("at 59s after ImportPreverified commit, ReadyToProduce must still be false")
	}
	env.clock.Advance(1 * time.Second)
	if !dl.ReadyToProduce() {
		t.Fatalf("at 60s after ImportPreverified commit, ReadyToProduce must return true")
	}
}

// TestDownloaderActiveImportChunksLifecycle exercises all three transitions of
// activeImportChunks:
//  1. Increment on chunk handoff holds ReadyToProduce() false while an importer
//     chunk is executing even after ProducerStallWindow has elapsed.
//  2. Decrement on drain releases ReadyToProduce() back to true when the chunk
//     made zero new imports (ErrBatchAlreadyCanonical) while the session stays active.
//  3. Reset inside handleImportDeferred releases ReadyToProduce() back to true
//     during the deferral cooldown while the session stays active.
func TestDownloaderActiveImportChunksLifecycle(t *testing.T) {
	t.Run("increment_and_drain_decrement", func(t *testing.T) {
		env := newProtoTestEnv(t, nil)
		defer env.close()

		batch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 2, 10)
		hashesByNum := map[uint64]types.Hash{
			2: batch[0].Momentum.Hash,
			3: batch[1].Momentum.Hash,
		}
		blocksByHash := map[types.Hash]*nom.DetailedMomentum{
			batch[0].Momentum.Hash: batch[0],
			batch[1].Momentum.Hash: batch[1],
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var dl *protocol.Downloader
		dl = protocol.NewDownloader(protocol.DownloaderConfig{
			CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
			HasMomentum: func(types.Hash) bool { return false },
			ImportBatch: func(context.Context, protocol.BatchAttribution, []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
				select {
				case <-entered:
				default:
					close(entered)
				}
				<-release
				// Zero new imports (already canonical) -> lastSyncProgress stays stale,
				// session stays open waiting for remaining heights up to headHeight=10.
				return protocol.ReorgOutcome{Imported: 0, NewHeight: 1}, protocol.ErrBatchAlreadyCanonical
			},
			MinPeers: 1,
			Clock:    env.clock,
		})

		// Peer serves heights 2..3 and ignores higher requests so session stays alive.
		silentOrigin := &partialSilentPeer{
			id:           makeNodeID(7501),
			headHash:     types.Hash{0xaa},
			headHeight:   10,
			hashesByNum:  hashesByNum,
			blocksByHash: blocksByHash,
			dl:           dl,
		}
		dl.RegisterPeer(silentOrigin)

		env.clock.Advance(protocol.ProducerStallWindow)
		if !dl.ReadyToProduce() {
			t.Fatalf("precondition: ReadyToProduce expected true after 60s stall")
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- dl.SynchroniseWith(ctx, silentOrigin)
		}()

		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for importer chunk to enter ImportBatch")
		}

		// 1. While chunk is actively inside ImportBatch, activeImportChunks > 0
		//    MUST hold ReadyToProduce() false even past ProducerStallWindow.
		if dl.ReadyToProduce() {
			t.Fatalf("ReadyToProduce() = true while importer chunk is actively executing")
		}

		// 2. Release chunk (Imported=0, ErrBatchAlreadyCanonical): once drained,
		//    activeImportChunks MUST decrement to 0 so ReadyToProduce() returns
		//    true again while the session is still running.
		close(release)
		deadline := time.Now().Add(5 * time.Second)
		for !dl.ReadyToProduce() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !dl.ReadyToProduce() {
			t.Fatalf("ReadyToProduce() stayed false after active importer chunk drained (activeImportChunks leaked)")
		}

		cancel()
		<-done
	})

	t.Run("reset_on_deferral", func(t *testing.T) {
		env := newProtoTestEnv(t, nil)
		defer env.close()

		// Build MaxBlockProcess+1 (257) momentums so Downloader submits TWO
		// chunks (256 + 1) to imp.readyCh concurrently (ImportPipelineDepth=2).
		// Chunk 1 waits until chunk 2 is also in flight (InFlightImportCount==257)
		// before returning *ImportDeferredError; drainImportResults decrements
		// activeImportChunks from 2 to 1, so ONLY handleImportDeferred's reset
		// brings activeImportChunks to 0.
		const total = protocol.MaxBlockProcess + 1
		batch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, total, 10)
		hashesByNum := make(map[uint64]types.Hash, total)
		blocksByHash := make(map[types.Hash]*nom.DetailedMomentum, total)
		for _, dm := range batch {
			hashesByNum[dm.Momentum.Height] = dm.Momentum.Hash
			blocksByHash[dm.Momentum.Hash] = dm
		}

		deferredOnce := make(chan struct{})
		var once sync.Once
		var dl *protocol.Downloader
		dl = protocol.NewDownloader(protocol.DownloaderConfig{
			CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
			HasMomentum: func(types.Hash) bool { return false },
			ImportBatch: func(ictx context.Context, _ protocol.BatchAttribution, _ []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
				// Wait for chunk 2 to also be submitted before deferring chunk 1.
				waitDeadline := time.Now().Add(5 * time.Second)
				for dl.InFlightImportCount() < total && time.Now().Before(waitDeadline) && ictx.Err() == nil {
					time.Sleep(5 * time.Millisecond)
				}
				defer once.Do(func() { close(deferredOnce) })
				return protocol.ReorgOutcome{Imported: 0, NewHeight: 1}, &protocol.ImportDeferredError{
					MomentumHash: batch[0].Momentum.Hash,
					RetryAfter:   30 * time.Second,
				}
			},
			MinPeers: 1,
			Clock:    env.clock,
		})

		silentOrigin := &partialSilentPeer{
			id:           makeNodeID(7502),
			headHash:     types.Hash{0xbb},
			headHeight:   1_000,
			hashesByNum:  hashesByNum,
			blocksByHash: blocksByHash,
			dl:           dl,
		}
		dl.RegisterPeer(silentOrigin)

		env.clock.Advance(protocol.ProducerStallWindow)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- dl.SynchroniseWith(ctx, silentOrigin)
		}()

		select {
		case <-deferredOnce:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for deferred import result")
		}

		// After handleImportDeferred stops the importer (with chunk 2 still
		// queued) and pauses for RetryAfter, activeImportChunks MUST be 0 so
		// ReadyToProduce() returns true while waiting out the deferral cooldown.
		deadline := time.Now().Add(5 * time.Second)
		for !dl.ReadyToProduce() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !dl.ReadyToProduce() {
			t.Fatalf("ReadyToProduce() stayed false during deferral wait (activeImportChunks not reset on deferral)")
		}

		cancel()
		<-done
	})
}

// partialSilentPeer answers requests for known heights/hashes and stays silent
// on requests beyond its map so the sync session stays open without triggering
// an unverified-origin empty-reply rejection.
type partialSilentPeer struct {
	id           p2p.NodeID
	headHash     types.Hash
	headHeight   uint64
	hashesByNum  map[uint64]types.Hash
	blocksByHash map[types.Hash]*nom.DetailedMomentum
	dl           *protocol.Downloader
}

func (p *partialSilentPeer) ID() p2p.NodeID                         { return p.id }
func (p *partialSilentPeer) Head() (types.Hash, uint64)             { return p.headHash, p.headHeight }
func (p *partialSilentPeer) Disconnect(p2p.DiscReason)              {}
func (p *partialSilentPeer) RequestHashes(types.Hash, uint64) error { return nil }

func (p *partialSilentPeer) RequestHashesFromNumber(from uint64, count uint64) error {
	var out []types.Hash
	for i := uint64(0); i < count; i++ {
		h, ok := p.hashesByNum[from+i]
		if !ok {
			break
		}
		out = append([]types.Hash{h}, out...)
	}
	if len(out) > 0 {
		go p.dl.DeliverHashes(p.id, out)
	}
	return nil
}

func (p *partialSilentPeer) RequestBlocks(hashes []types.Hash) error {
	var out []*nom.DetailedMomentum
	for _, h := range hashes {
		if dm, ok := p.blocksByHash[h]; ok {
			out = append(out, dm)
		}
	}
	if len(out) > 0 {
		go p.dl.DeliverBlocks(p.id, out)
	}
	return nil
}
