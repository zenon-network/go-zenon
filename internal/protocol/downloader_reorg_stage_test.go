package protocol_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-185 regression: a valid longer fork whose blocks below the local tip do
// not fit in the block cache together. The downloader used to submit the part
// that fit, which the real ReorgManager rejects with ErrBatchInconclusive
// because its tail does not surpass the local tip, and then dropped the
// honest origin.
const (
	stageLocalTip    = 20             // local chain: heights 1..20
	stageForkParent  = 11             // fork: heights 12..21, rolling back 9 blocks
	stageForkLen     = 10             // its tail, 21, surpasses the local tip
	stageBlockBytes  = int64(7 << 20) // 10 x 7 MiB = 70 MiB > the 64 MiB cache; 9 fit
	stageTestTimeout = 20 * time.Second
)

// forkPeer serves a chain that shares the local chain up to stageForkParent
// and forks after it. It answers synchronously from inside the sync loop.
type forkPeer struct {
	id     p2p.NodeID
	dl     *protocol.Downloader
	byH    map[uint64]types.Hash
	blocks map[types.Hash]*nom.DetailedMomentum
	tip    types.Hash

	hashTip  func() uint64             // highest height listed in hash replies; nil lists up to the tip
	serve    func(types.Hash) bool     // whether a requested block is served; nil serves all
	perReply int                       // blocks per BlocksMsg; 0 sends every served block in one reply
	onBlocks func(hashes []types.Hash) // runs on each GetBlocksMsg before the reply
	after    func()                    // runs after each reply
	// alter returns what is served in place of a block; nil serves it as it is.
	alter func(*nom.DetailedMomentum) *nom.DetailedMomentum
	// emptyReply answers a request none of which is served with an empty
	// BlocksMsg, which completes the request, instead of not replying.
	emptyReply bool

	mu     sync.Mutex
	discon bool
}

func (p *forkPeer) ID() p2p.NodeID                         { return p.id }
func (p *forkPeer) Head() (types.Hash, uint64)             { return p.tip, stageForkParent + stageForkLen }
func (p *forkPeer) RequestHashes(types.Hash, uint64) error { return nil }
func (p *forkPeer) RequestHashesFromNumber(from, count uint64) error {
	top := uint64(stageForkParent + stageForkLen)
	if p.hashTip != nil {
		top = p.hashTip()
	}
	var out []types.Hash
	for h := from; h < from+count && h <= top; h++ {
		out = append(out, p.byH[h])
	}
	slices.Reverse(out)
	p.dl.DeliverHashes(p.id, out)
	return nil
}
func (p *forkPeer) RequestBlocks(hashes []types.Hash) error {
	if p.onBlocks != nil {
		p.onBlocks(hashes)
	}
	var out []*nom.DetailedMomentum
	for _, h := range hashes {
		if p.serve != nil && !p.serve(h) {
			continue
		}
		dm := p.blocks[h]
		if p.alter != nil {
			dm = p.alter(dm)
		}
		out = append(out, dm)
		if p.perReply > 0 && len(out) == p.perReply {
			break
		}
	}
	if len(out) == 0 {
		if p.emptyReply {
			p.dl.DeliverBlocks(p.id, nil)
		}
		return nil // otherwise no reply: the request stays in flight
	}
	p.dl.DeliverBlocks(p.id, out)
	if p.after != nil {
		p.after()
	}
	return nil
}
func (p *forkPeer) Disconnect(p2p.DiscReason) {
	p.mu.Lock()
	p.discon = true
	p.mu.Unlock()
}
func (p *forkPeer) disconnected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.discon
}

type stageSyncFixture struct {
	env   *protoTestEnv
	rm    *protocol.ReorgManager
	local []*nom.Momentum         // local[i] is at height i+1
	fork  []*nom.DetailedMomentum // fork[i] is at height stageForkParent+1+i
	dl    *protocol.Downloader
	peer  *forkPeer
	spill string
	// onImport, when set, sees every batch handed to ReorgManager.
	onImport func(attr protocol.BatchAttribution, batch []*nom.DetailedMomentum)

	mu      sync.Mutex
	dropped []p2p.NodeID
}

func newStageSyncFixture(t *testing.T) *stageSyncFixture {
	t.Helper()
	env := newProtoTestEnv(t, nil)
	t.Cleanup(env.close)
	local := []*nom.Momentum{env.genesis}
	for len(local) < stageLocalTip {
		local = append(local, env.appendEmptyMomentum(t, 10).Momentum)
	}
	fork := buildForkChain(t, env.producer, env.params.ChainIdentifier(), local[stageForkParent-1], stageForkLen, 11)

	// The Pipeline and the ReorgManager must enforce one seal verification
	// policy (LUP-188): both get the very same verifier instance.
	seal := &staticAndProducerSealVerifier{expectedPub: env.producer.pub}
	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		HotCache:     env.hotCache,
		MomentumVM:   env.mvm,
		SealVerifier: seal,
		Params:       env.params,
		Clock:        env.clock,
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		AccountPool:  env.ap,
		MomentumVM:   env.mvm,
		Pipeline:     pipe,
		SealVerifier: seal,
		Params:       env.params,
		Clock:        env.clock,
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}

	f := &stageSyncFixture{env: env, rm: rm, local: local, fork: fork, spill: t.TempDir()}
	f.dl = protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.mp.Hash(), env.mp.Height() },
		HasMomentum: func(h types.Hash) bool {
			ms, release := env.mp.GetFrontierMomentumStore()
			if ms == nil {
				return false
			}
			defer release()
			m, err := ms.ByHash(h)
			return err == nil && m != nil
		},
		ImportBatch:    rm.ApplyAttributedBatch,
		PreverifyBatch: pipe.Preverify,
		ImportPreverified: func(ctx context.Context, attr protocol.BatchAttribution, pre []*pipeline.PreverifiedDetailed) (protocol.ReorgOutcome, error) {
			if f.onImport != nil {
				batch := make([]*nom.DetailedMomentum, len(pre))
				for i, it := range pre {
					batch[i] = it.Detailed
				}
				f.onImport(attr, batch)
			}
			return rm.ApplyAttributedBatchPreverified(ctx, attr, pre)
		},
		Quarantine: rm.Quarantine(),
		OnDropPeer: func(id p2p.NodeID, _ p2p.DiscReason) {
			f.mu.Lock()
			f.dropped = append(f.dropped, id)
			f.mu.Unlock()
		},
		Clock:    env.clock,
		SpillDir: f.spill,
	})
	protocol.SetBlockBytesForTest(f.dl, func(*nom.DetailedMomentum) int64 { return stageBlockBytes })

	f.peer = &forkPeer{
		id:     makeNodeID(185),
		dl:     f.dl,
		byH:    make(map[uint64]types.Hash),
		blocks: make(map[types.Hash]*nom.DetailedMomentum),
		tip:    fork[len(fork)-1].Momentum.Hash,
	}
	for _, m := range local[:stageForkParent] {
		f.peer.byH[m.Height] = m.Hash
	}
	for _, dm := range fork {
		f.peer.byH[dm.Momentum.Height] = dm.Momentum.Hash
		f.peer.blocks[dm.Momentum.Hash] = dm
	}
	f.dl.RegisterPeer(f.peer)
	return f
}

func (f *stageSyncFixture) droppedPeers() []p2p.NodeID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.dropped)
}

func (f *stageSyncFixture) stageFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(f.spill)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (f *stageSyncFixture) wantLocalChainUnchanged(t *testing.T) {
	t.Helper()
	if h, want := f.env.mp.Height(), uint64(stageLocalTip); h != want {
		t.Fatalf("local height = %d, want %d", h, want)
	}
	if got, want := f.env.mp.Hash(), f.local[stageLocalTip-1].Hash; got != want {
		t.Fatalf("local tip = %s, want the original tip %s", got, want)
	}
}

func TestDownloaderReorgsOntoForkLargerThanBlockCache(t *testing.T) {
	for _, tc := range []struct {
		name     string
		perReply int
	}{
		{"bulk replies", 0},
		{"one block per reply", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStageSyncFixture(t)
			f.peer.perReply = tc.perReply
			var (
				peak      int64
				sawSpill  bool
				tipHeight = uint64(stageForkParent + stageForkLen)
			)
			f.peer.after = func() {
				peak = max(peak, protocol.BlockCacheBytesForTest(f.dl))
			}
			f.peer.onBlocks = func(hashes []types.Hash) {
				// The fork tip is requested while the blocks below it wait,
				// spilled, in the stage.
				if slices.Contains(hashes, f.peer.tip) && len(f.stageFiles(t)) == 1 {
					sawSpill = true
				}
			}

			ctx, cancel := context.WithTimeout(context.Background(), stageTestTimeout)
			defer cancel()
			if err := f.dl.SynchroniseWith(ctx, f.peer); err != nil {
				t.Fatalf("SynchroniseWith: %v", err)
			}

			if h := f.env.mp.Height(); h != tipHeight {
				t.Fatalf("local height = %d, want the fork tip %d", h, tipHeight)
			}
			if got := f.env.mp.Hash(); got != f.peer.tip {
				t.Fatalf("local tip = %s, want the fork tip %s", got, f.peer.tip)
			}
			if f.peer.disconnected() || len(f.droppedPeers()) != 0 {
				t.Fatalf("honest origin was dropped (disconnected=%v dropped=%v)", f.peer.disconnected(), f.droppedPeers())
			}
			if f.rm.Quarantine().IsQuarantined(f.peer.id) {
				t.Fatal("honest origin was quarantined")
			}
			if peak <= 0 || peak > protocol.BlockCacheMaxBytes {
				t.Fatalf("blockCacheBytes peaked at %d, cap %d", peak, protocol.BlockCacheMaxBytes)
			}
			if !sawSpill {
				t.Fatal("the reorg candidate was never spilled to disk while the fork tip was fetched")
			}
			if names := f.stageFiles(t); len(names) != 0 {
				t.Fatalf("stage files left behind: %v", names)
			}
		})
	}
}

// A candidate that never surpasses the local tip is still submitted once the
// session has nothing more to fetch, and fails as before: ErrBatchInconclusive
// drops the origin, and the spill file is removed.
func TestDownloaderSubmitsInconclusiveReorgCandidateWhenHashesRunOut(t *testing.T) {
	f := newStageSyncFixture(t)
	f.peer.perReply = 1
	hashReplies := 0
	f.peer.hashTip = func() uint64 {
		// The first reply lists the fork tip, so the downloader backs up to look
		// for the fork point. After that the peer lists nothing above our tip.
		hashReplies++
		if hashReplies == 1 {
			return stageForkParent + stageForkLen
		}
		return stageLocalTip
	}
	sawSpill := false
	f.peer.onBlocks = func([]types.Hash) {
		if len(f.stageFiles(t)) == 1 {
			sawSpill = true
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), stageTestTimeout)
	defer cancel()
	err := f.dl.SynchroniseWith(ctx, f.peer)
	if !errors.Is(err, protocol.ErrSyncOriginRejected) || !errors.Is(err, protocol.ErrBatchInconclusive) {
		t.Fatalf("SynchroniseWith = %v, want ErrSyncOriginRejected wrapping ErrBatchInconclusive", err)
	}
	if !f.peer.disconnected() {
		t.Fatal("origin whose candidate never surpassed the local tip was not dropped")
	}
	f.wantLocalChainUnchanged(t)
	if !sawSpill {
		t.Fatal("the candidate was never spilled to disk")
	}
	if names := f.stageFiles(t); len(names) != 0 {
		t.Fatalf("stage files left behind: %v", names)
	}
}

// Stopping the downloader while a spilled candidate waits for its tail
// removes the spill file.
func TestDownloaderStopRemovesStagedReorgSpill(t *testing.T) {
	f := newStageSyncFixture(t)
	tipServed := 0
	f.peer.serve = func(h types.Hash) bool {
		if h != f.peer.tip {
			return true
		}
		// Serve the tip once, so the downloader backs up to the fork point,
		// then withhold it.
		tipServed++
		return tipServed == 1
	}
	tipRequested := make(chan struct{})
	var once sync.Once
	f.peer.onBlocks = func(hashes []types.Hash) {
		if tipServed > 0 && slices.Equal(hashes, []types.Hash{f.peer.tip}) {
			once.Do(func() { close(tipRequested) })
		}
	}

	f.dl.Start(context.Background())
	deadline := time.After(stageTestTimeout)
	select {
	case <-tipRequested:
	case <-deadline:
		f.dl.Stop()
		t.Fatal("the withheld fork tip was never requested after backing up")
	}
	// The blocks below the tip are staged right after that request goes out.
	for len(f.stageFiles(t)) != 1 {
		select {
		case <-deadline:
			f.dl.Stop()
			t.Fatal("the candidate below the withheld tip was never spilled")
		case <-time.After(time.Millisecond):
		}
	}
	f.dl.Stop()

	if names := f.stageFiles(t); len(names) != 0 {
		t.Fatalf("Stop left stage files behind: %v", names)
	}
	f.wantLocalChainUnchanged(t)
	if f.peer.disconnected() {
		t.Fatal("Stop dropped the origin")
	}
}

// LUP-184 x LUP-185: a reorg candidate is staged, and spilled to disk, while
// its tail downloads. A helper delivers one of the staged blocks: the genuine
// header, which is what its hash names and so passes the delivery check, under
// a signature the hash does not commit to. The candidate fails at import on
// that block after it was spilled and read back. The failure belongs to the
// helper that delivered those bytes: the honest origin, whose hash list was
// sound, is neither dropped nor quarantined, and the next session with it
// completes the reorg.
func TestDownloaderBlamesDelivererOfSpilledReorgBlock(t *testing.T) {
	f := newStageSyncFixture(t)
	origin := f.peer
	const targetIdx = 3 // fork[3], height 15: staged after fork[0] took the RAM budget, so spilled
	target := f.fork[targetIdx].Momentum.Hash
	if h := f.fork[targetIdx].Momentum.Height; h > stageLocalTip {
		t.Fatalf("target height %d is above the local tip %d: it would not be staged", h, stageLocalTip)
	}

	// The helper serves the target, altered, and nothing else. The origin
	// serves every block but the target, and holds the fork tip back until the
	// target has been delivered, so the target is staged below the tip.
	var (
		forged          *nom.DetailedMomentum
		originServesAll bool
		tipServed       int
	)
	origin.emptyReply = true
	origin.serve = func(h types.Hash) bool {
		switch {
		case originServesAll:
			return true
		case h == target:
			return false
		case h == origin.tip:
			// Served once so the downloader backs up to the fork point.
			tipServed++
			return tipServed == 1 || forged != nil
		}
		return true
	}
	helper := &forkPeer{
		id:         makeNodeID(186),
		dl:         f.dl,
		blocks:     origin.blocks,
		tip:        origin.tip,
		emptyReply: true,
		serve:      func(h types.Hash) bool { return h == target },
	}
	helper.alter = func(dm *nom.DetailedMomentum) *nom.DetailedMomentum {
		forged = otherSignature(dm)
		return forged
	}
	f.dl.RegisterPeer(helper)

	type importCall struct {
		attr  protocol.BatchAttribution
		batch []*nom.DetailedMomentum
	}
	var imports []importCall
	f.onImport = func(attr protocol.BatchAttribution, batch []*nom.DetailedMomentum) {
		imports = append(imports, importCall{
			attr:  protocol.BatchAttribution{Session: attr.Session, Deliverers: slices.Clone(attr.Deliverers)},
			batch: slices.Clone(batch),
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), stageTestTimeout)
	defer cancel()
	err := f.dl.SynchroniseWith(ctx, origin)
	if !errors.Is(err, protocol.ErrSyncPeerRejected) || errors.Is(err, protocol.ErrSyncOriginRejected) {
		t.Fatalf("SynchroniseWith = %v, want ErrSyncPeerRejected without ErrSyncOriginRejected", err)
	}
	rej, ok := protocol.IsSideChainRejected(err)
	if !ok || rej.OriginPeer != helper.id || rej.MomentumHash != target {
		t.Fatalf("import rejection = %v, want a SideChainRejected of the target attributed to the helper", err)
	}
	if forged == nil {
		t.Fatal("the helper was never asked for the target block")
	}

	// The rejected batch is the whole candidate: the staged blocks, then the tip.
	if len(imports) == 0 {
		t.Fatal("no batch reached import")
	}
	failed := imports[len(imports)-1]
	if len(failed.batch) != stageForkLen {
		t.Fatalf("rejected batch holds %d momentums, want the %d of the fork", len(failed.batch), stageForkLen)
	}
	if failed.attr.Session != origin.id {
		t.Fatalf("rejected batch session = %s, want the origin", failed.attr.Session.ShortHex())
	}
	if len(failed.attr.Deliverers) != len(failed.batch) {
		t.Fatalf("rejected batch names %d deliverers for %d momentums", len(failed.attr.Deliverers), len(failed.batch))
	}
	for i, dm := range failed.batch {
		if dm.Momentum.Hash != f.fork[i].Momentum.Hash {
			t.Fatalf("rejected batch[%d] is not fork block %d", i, i)
		}
		want := origin.id
		if i == targetIdx {
			want = helper.id
		}
		// Deliverers[i] itself, not DelivererAt, which would hide a lost
		// deliverer behind its fallback to the session peer.
		if got := failed.attr.Deliverers[i]; got != want {
			t.Fatalf("rejected batch[%d] (height %d) attributed to %s, want its deliverer %s",
				i, dm.Momentum.Height, got.ShortHex(), want.ShortHex())
		}
	}
	// Block 0 stayed in RAM; the target was spilled and read back from disk,
	// still carrying the bytes the helper delivered.
	if failed.batch[0] != f.fork[0] {
		t.Fatal("fork block 0 was expected to be staged in RAM")
	}
	if got := failed.batch[targetIdx]; got == forged || got == f.fork[targetIdx] {
		t.Fatal("the target block was never spilled to disk and read back")
	} else if !slices.Equal(got.Momentum.Signature, forged.Momentum.Signature) {
		t.Fatal("the target block read back from the spill is not what the helper delivered")
	}

	if !helper.disconnected() || !f.rm.Quarantine().IsQuarantined(helper.id) {
		t.Fatalf("helper that delivered the altered block: disconnected=%v quarantined=%v, want both",
			helper.disconnected(), f.rm.Quarantine().IsQuarantined(helper.id))
	}
	if got := f.droppedPeers(); !slices.Equal(got, []p2p.NodeID{helper.id}) {
		t.Fatalf("dropped peers = %v, want only the helper", got)
	}
	if origin.disconnected() || f.rm.Quarantine().IsQuarantined(origin.id) || f.dl.IsUnproductive(origin.id) {
		t.Fatalf("honest origin penalized for the helper's bytes: disconnected=%v quarantined=%v unproductive=%v",
			origin.disconnected(), f.rm.Quarantine().IsQuarantined(origin.id), f.dl.IsUnproductive(origin.id))
	}
	if f.rm.Rejected().Contains(target) {
		t.Fatal("a forged signature got the genuine hash remembered as rejected")
	}
	f.wantLocalChainUnchanged(t)
	if names := f.stageFiles(t); len(names) != 0 {
		t.Fatalf("stage files left behind: %v", names)
	}

	// The origin was never at fault: the next session with it reorgs onto the fork.
	originServesAll = true
	if err := f.dl.SynchroniseWith(ctx, origin); err != nil {
		t.Fatalf("second SynchroniseWith(origin) = %v, want nil", err)
	}
	if h, want := f.env.mp.Height(), uint64(stageForkParent+stageForkLen); h != want || f.env.mp.Hash() != origin.tip {
		t.Fatalf("frontier = %s@%d, want the fork tip %s@%d", f.env.mp.Hash(), h, origin.tip, want)
	}
	if origin.disconnected() || f.rm.Quarantine().IsQuarantined(origin.id) {
		t.Fatal("honest origin penalized after the reorg")
	}
	if got := f.droppedPeers(); !slices.Equal(got, []p2p.NodeID{helper.id}) {
		t.Fatalf("dropped peers = %v, want only the helper", got)
	}
	if names := f.stageFiles(t); len(names) != 0 {
		t.Fatalf("stage files left behind: %v", names)
	}
}
