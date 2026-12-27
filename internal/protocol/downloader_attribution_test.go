package protocol_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// LUP-184 end-to-end: a real Downloader importing through a real
// ReorgManager, an honest session origin listing and serving the genuine
// chain, and other peers whose replies the test scripts. Whatever a helper
// serves, the honest origin is never dropped, quarantined or backed off, and
// the node ends on the genuine chain.

type attrRun struct {
	t      *testing.T
	env    *protoTestEnv
	rm     *protocol.ReorgManager
	dl     *protocol.Downloader
	chain  []*nom.DetailedMomentum
	byNum  map[uint64]types.Hash
	byHash map[types.Hash]*nom.DetailedMomentum
	tip    *nom.Momentum

	mu          sync.Mutex
	dropped     []p2p.NodeID
	imports     []protocol.BatchAttribution
	importErrs  []error
	preverified int // imports that went through Stage-2 pre-verification
}

// attrRunConfig selects how an attrRun imports.
type attrRunConfig struct {
	// preverified wires the production path: a Pipeline with the seal
	// verifier, Stage-2 PreverifyBatch and ApplyAttributedBatchPreverified.
	preverified bool
	// beforeImport, when set, runs before each import with the batch about
	// to be applied; a non-nil error is returned in place of the import's.
	beforeImport func(call int, attr protocol.BatchAttribution, batch []*nom.DetailedMomentum) error
}

func newAttrRun(t *testing.T, length int) *attrRun {
	t.Helper()
	return newAttrRunWith(t, length, attrRunConfig{})
}

func newAttrRunWith(t *testing.T, length int, cfg attrRunConfig) *attrRun {
	t.Helper()
	env := newProtoTestEnv(t, nil)
	t.Cleanup(env.close)

	chain := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, length, 10)
	r := &attrRun{
		t:      t,
		env:    env,
		chain:  chain,
		byNum:  make(map[uint64]types.Hash, length),
		byHash: make(map[types.Hash]*nom.DetailedMomentum, length),
		tip:    chain[len(chain)-1].Momentum,
	}
	for _, dm := range chain {
		r.byNum[dm.Momentum.Height] = dm.Momentum.Hash
		r.byHash[dm.Momentum.Hash] = dm
	}
	env.clock.Set(time.Unix(int64(r.tip.TimestampUnix+5), 0).UTC())

	seal := &staticAndProducerSealVerifier{expectedPub: env.producer.pub}
	var pipe *pipeline.Pipeline
	if cfg.preverified {
		var err error
		pipe, err = pipeline.New(pipeline.Config{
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
	}
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		AccountPool:  env.ap,
		MomentumVM:   env.mvm,
		SealVerifier: seal,
		Pipeline:     pipe,
		Params:       env.params,
		Clock:        env.clock,
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}
	r.rm = rm

	// record notes an import and runs cfg.beforeImport.
	record := func(attr protocol.BatchAttribution, batch []*nom.DetailedMomentum) error {
		r.mu.Lock()
		call := len(r.imports)
		r.imports = append(r.imports, protocol.BatchAttribution{
			Session:    attr.Session,
			Deliverers: append([]p2p.NodeID(nil), attr.Deliverers...),
		})
		r.mu.Unlock()
		if cfg.beforeImport != nil {
			return cfg.beforeImport(call, attr, batch)
		}
		return nil
	}
	settle := func(outcome protocol.ReorgOutcome, err error) (protocol.ReorgOutcome, error) {
		r.mu.Lock()
		r.importErrs = append(r.importErrs, err)
		r.mu.Unlock()
		return outcome, err
	}
	dcfg := protocol.DownloaderConfig{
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
		ImportBatch: func(ctx context.Context, attr protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			if err := record(attr, batch); err != nil {
				return settle(protocol.ReorgOutcome{}, err)
			}
			return settle(rm.ApplyAttributedBatch(ctx, attr, batch))
		},
		Quarantine: rm.Quarantine(),
		OnDropPeer: func(id p2p.NodeID, _ p2p.DiscReason) {
			r.mu.Lock()
			r.dropped = append(r.dropped, id)
			r.mu.Unlock()
		},
		Clock: env.clock,
	}
	if cfg.preverified {
		dcfg.PreverifyBatch = pipe.Preverify
		dcfg.ImportPreverified = func(ctx context.Context, attr protocol.BatchAttribution, pre []*pipeline.PreverifiedDetailed) (protocol.ReorgOutcome, error) {
			batch := make([]*nom.DetailedMomentum, len(pre))
			for i, it := range pre {
				batch[i] = it.Detailed
			}
			r.mu.Lock()
			r.preverified++
			r.mu.Unlock()
			if err := record(attr, batch); err != nil {
				return settle(protocol.ReorgOutcome{}, err)
			}
			return settle(rm.ApplyAttributedBatchPreverified(ctx, attr, pre))
		}
	}
	r.dl = protocol.NewDownloader(dcfg)
	return r
}

// listHashes answers a GetBlockHashesFromNumberMsg from the genuine chain,
// newest-first as canonical 0x18 replies are.
func (r *attrRun) listHashes(from p2p.NodeID) func(uint64, uint64) error {
	return func(start, count uint64) error {
		out := make([]types.Hash, 0, count)
		for i := uint64(0); i < count; i++ {
			if h, ok := r.byNum[start+i]; ok {
				out = append(out, h)
			}
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		r.dl.DeliverHashes(from, out)
		return nil
	}
}

// serve answers a GetBlocksMsg with what alter makes of each genuine momentum.
func (r *attrRun) serve(from p2p.NodeID, alter func(*nom.DetailedMomentum) *nom.DetailedMomentum) func([]types.Hash) error {
	return func(hs []types.Hash) error {
		out := make([]*nom.DetailedMomentum, 0, len(hs))
		for _, h := range hs {
			if dm, ok := r.byHash[h]; ok {
				out = append(out, alter(dm))
			}
		}
		r.dl.DeliverBlocks(from, out)
		return nil
	}
}

func genuine(dm *nom.DetailedMomentum) *nom.DetailedMomentum { return dm }

// otherPrevious keeps the listed hash on bytes that are a different momentum.
func otherPrevious(dm *nom.DetailedMomentum) *nom.DetailedMomentum {
	m := dm.Momentum.Copy()
	m.PreviousHash = types.Hash{0xde, 0xad, 0xbe, 0xef}
	return &nom.DetailedMomentum{Momentum: m}
}

// otherSignature keeps the genuine header, which hashes to the listed hash,
// under a signature the hash does not commit to.
func otherSignature(dm *nom.DetailedMomentum) *nom.DetailedMomentum {
	m := dm.Momentum.Copy()
	m.Signature = append([]byte(nil), m.Signature...)
	m.Signature[0] ^= 0xff
	return &nom.DetailedMomentum{Momentum: m}
}

func (r *attrRun) peer(n uint64, blocks func(p2p.NodeID) func([]types.Hash) error) *trackingSyncPeer {
	p := &trackingSyncPeer{id: makeNodeID(n), headHash: r.tip.Hash, headHeight: r.tip.Height}
	p.onReqHashes = r.listHashes(p.id)
	p.onReqBlocks = blocks(p.id)
	r.dl.RegisterPeer(p)
	return p
}

func (r *attrRun) expectHonest(p *trackingSyncPeer) {
	r.t.Helper()
	if disc, reason := p.isDisconnected(); disc {
		r.t.Fatalf("honest peer %s was disconnected (%v)", p.id.ShortHex(), reason)
	}
	if r.rm.Quarantine().IsQuarantined(p.id) {
		r.t.Fatalf("honest peer %s was quarantined", p.id.ShortHex())
	}
	if r.dl.IsUnproductive(p.id) {
		r.t.Fatalf("honest peer %s was backed off", p.id.ShortHex())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range r.dropped {
		if id == p.id {
			r.t.Fatalf("honest peer %s was dropped (dropped: %v)", p.id.ShortHex(), r.dropped)
		}
	}
}

func (r *attrRun) expectRejected(p *trackingSyncPeer) {
	r.t.Helper()
	if disc, reason := p.isDisconnected(); !disc || reason != p2p.DiscUselessPeer {
		r.t.Fatalf("peer %s that served altered bytes: disconnected = (%v, %v), want (true, DiscUselessPeer)", p.id.ShortHex(), disc, reason)
	}
	if !r.rm.Quarantine().IsQuarantined(p.id) {
		r.t.Fatalf("peer %s that served altered bytes was not quarantined", p.id.ShortHex())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.dropped) != 1 || r.dropped[0] != p.id {
		r.t.Fatalf("expected exactly the peer that served altered bytes to be dropped, got %v", r.dropped)
	}
}

func (r *attrRun) expectGenuineTip() {
	r.t.Helper()
	if r.env.mp.Height() != r.tip.Height || r.env.mp.Hash() != r.tip.Hash {
		r.t.Fatalf("frontier = %s@%d, want the genuine tip %s@%d", r.env.mp.Hash(), r.env.mp.Height(), r.tip.Hash, r.tip.Height)
	}
	for _, dm := range r.chain {
		if r.rm.Rejected().Contains(dm.Momentum.Hash) {
			r.t.Fatalf("genuine momentum %d (%s) was remembered as rejected", dm.Momentum.Height, dm.Momentum.Hash)
		}
	}
}

// Port of go-zenon TestDownload_AlteredBytesUnderAListedHashAreBlamedOnTheirDeliverer:
// the origin lists and serves the genuine chain; a helper answers the hashes
// it is asked for with bytes that carry each hash and a different previous
// hash. The altered bytes are refused on delivery and belong to the helper,
// not to the origin whose list was sound; the session goes on to the tip.
func TestDownloader_LUP184_AlteredBytesUnderListedHashAreBlamedOnTheirDeliverer(t *testing.T) {
	r := newAttrRun(t, 300)
	origin := r.peer(1001, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
	helper := r.peer(1002, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, otherPrevious) })

	if err := r.dl.SynchroniseWith(context.Background(), origin); err != nil {
		t.Fatalf("SynchroniseWith(origin) = %v, want nil", err)
	}
	if helper.blockReqCount() == 0 {
		t.Fatalf("helper was never asked for blocks; the test did not exercise a helper delivery")
	}
	r.expectRejected(helper)
	r.expectHonest(origin)
	r.expectGenuineTip()
}

// A helper that serves the genuine header, which is what its hash names,
// under a signature the hash does not commit to passes the delivery check
// and is refused at import. The import failure belongs to that helper: it is
// quarantined and dropped, the session ends without ErrSyncOriginRejected,
// and the next session with the same origin reaches the tip.
func TestDownloader_LUP184_HelperSignatureForgeryAtImportIsBlamedOnTheHelper(t *testing.T) {
	r := newAttrRun(t, 300)
	origin := r.peer(1101, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
	helper := r.peer(1102, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, otherSignature) })

	err := r.dl.SynchroniseWith(context.Background(), origin)
	if !errors.Is(err, protocol.ErrSyncPeerRejected) || errors.Is(err, protocol.ErrSyncOriginRejected) {
		t.Fatalf("SynchroniseWith(origin) = %v, want ErrSyncPeerRejected without ErrSyncOriginRejected", err)
	}
	rej, ok := protocol.IsSideChainRejected(err)
	if !ok || rej.OriginPeer != helper.id {
		t.Fatalf("import rejection = %v, want a SideChainRejected attributed to the helper", err)
	}
	r.expectRejected(helper)
	r.expectHonest(origin)

	if err := r.dl.SynchroniseWith(context.Background(), origin); err != nil {
		t.Fatalf("second SynchroniseWith(origin) = %v, want nil", err)
	}
	r.expectHonest(origin)
	r.expectGenuineTip()
}

// The issue's scenario: while the honest origin is being asked for blocks, a
// stranger that was asked for nothing pushes altered bytes under every
// queued hash, and a helper pads its replies with altered bytes under hashes
// it was not asked for. None of it is cached, nobody is blamed for it, and
// the session imports the genuine chain.
func TestDownloader_LUP184_UnsolicitedAlteredBlocksCannotPoisonSync(t *testing.T) {
	r := newAttrRun(t, 300)
	stranger := &trackingSyncPeer{id: makeNodeID(1203), headHash: r.tip.Hash, headHeight: r.tip.Height}
	r.dl.RegisterPeer(stranger)
	// The stranger is registered, so the downloader may ask it for blocks;
	// when it does, it answers like the helper.

	var pushed sync.Once
	spamAll := func() {
		var forged []*nom.DetailedMomentum
		for _, dm := range r.chain {
			forged = append(forged, otherPrevious(dm))
		}
		if n := r.dl.DeliverBlocks(stranger.id, forged); n != 0 {
			t.Errorf("unsolicited altered blocks: DeliverBlocks = %d, want 0", n)
		}
		if n := r.dl.DeliverBlocks(stranger.id, r.chain); n != 0 {
			t.Errorf("unsolicited genuine blocks: DeliverBlocks = %d, want 0", n)
		}
	}
	origin := r.peer(1201, func(id p2p.NodeID) func([]types.Hash) error {
		serveGenuine := r.serve(id, genuine)
		return func(hs []types.Hash) error {
			pushed.Do(spamAll)
			return serveGenuine(hs)
		}
	})
	padded := func(id p2p.NodeID) func([]types.Hash) error {
		return func(hs []types.Hash) error {
			asked := make(map[types.Hash]bool, len(hs))
			out := make([]*nom.DetailedMomentum, 0, len(hs)+len(r.chain))
			for _, h := range hs {
				asked[h] = true
				out = append(out, r.byHash[h])
			}
			for _, dm := range r.chain {
				if !asked[dm.Momentum.Hash] {
					out = append(out, otherPrevious(dm))
				}
			}
			r.dl.DeliverBlocks(id, out)
			return nil
		}
	}
	helper := r.peer(1202, padded)
	stranger.onReqBlocks = padded(stranger.id)

	if err := r.dl.SynchroniseWith(context.Background(), origin); err != nil {
		t.Fatalf("SynchroniseWith(origin) = %v, want nil", err)
	}
	r.expectHonest(origin)
	r.expectHonest(helper)
	r.expectHonest(stranger)
	r.mu.Lock()
	dropped := append([]p2p.NodeID(nil), r.dropped...)
	r.mu.Unlock()
	if len(dropped) != 0 {
		t.Fatalf("nobody served altered bytes under a hash it was asked for, yet %v were dropped", dropped)
	}
	r.expectGenuineTip()
}

// Legitimate multi-peer sync: every momentum is imported attributed to a
// peer that was asked for it and delivered it, the work fans out across
// peers, and nobody is dropped.
func TestDownloader_LUP184_MultiPeerSyncAttributesEachMomentumToItsDeliverer(t *testing.T) {
	r := newAttrRun(t, 300)
	origin := r.peer(1301, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
	h1 := r.peer(1302, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
	h2 := r.peer(1303, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
	peers := map[p2p.NodeID]*trackingSyncPeer{origin.id: origin, h1.id: h1, h2.id: h2}

	if err := r.dl.SynchroniseWith(context.Background(), origin); err != nil {
		t.Fatalf("SynchroniseWith(origin) = %v, want nil", err)
	}
	r.expectGenuineTip()
	for _, p := range peers {
		r.expectHonest(p)
	}

	asked := make(map[p2p.NodeID]map[types.Hash]bool, len(peers))
	for id, p := range peers {
		asked[id] = make(map[types.Hash]bool)
		p.mu.Lock()
		for _, req := range p.blockReqs {
			for _, h := range req {
				asked[id][h] = true
			}
		}
		p.mu.Unlock()
	}

	r.mu.Lock()
	imports := append([]protocol.BatchAttribution(nil), r.imports...)
	r.mu.Unlock()
	deliverers := make(map[p2p.NodeID]int)
	next := 0
	for _, attr := range imports {
		if attr.Session != origin.id {
			t.Fatalf("import attributed to session %s, want origin %s", attr.Session.ShortHex(), origin.id.ShortHex())
		}
		for _, id := range attr.Deliverers {
			if next >= len(r.chain) {
				t.Fatalf("more momentums imported than the chain holds")
			}
			h := r.chain[next].Momentum.Hash
			if !asked[id][h] {
				t.Fatalf("height %d attributed to %s, which was never asked for it", r.chain[next].Momentum.Height, id.ShortHex())
			}
			deliverers[id]++
			next++
		}
	}
	if next != len(r.chain) {
		t.Fatalf("imports attributed %d momentums, want %d", next, len(r.chain))
	}
	if len(deliverers) < 2 {
		t.Fatalf("expected the work to fan out across peers, deliverers = %v", deliverers)
	}
}

// ReorgManager holds each rejection of an attributed batch against the peer
// it belongs to: bytes the hash does not fix belong to their deliverer, a
// verdict the hash decides belongs to the session peer that listed it.
func TestReorgManager_LUP184_AttributedBatchRejectsTheCulprit(t *testing.T) {
	session, helper := makeNodeID(1401), makeNodeID(1402)

	t.Run("uncommitted-signature-belongs-to-its-deliverer", func(t *testing.T) {
		r := newAttrRun(t, 3)
		batch := []*nom.DetailedMomentum{r.chain[0], otherSignature(r.chain[1]), r.chain[2]}
		attr := protocol.BatchAttribution{Session: session, Deliverers: []p2p.NodeID{session, helper, session}}
		_, err := r.rm.ApplyAttributedBatch(context.Background(), attr, batch)
		rej, ok := protocol.IsSideChainRejected(err)
		if !ok || rej.OriginPeer != helper {
			t.Fatalf("ApplyAttributedBatch = %v, want a SideChainRejected attributed to the helper", err)
		}
		if !r.rm.Quarantine().IsQuarantined(helper) || r.rm.Quarantine().IsQuarantined(session) {
			t.Fatalf("quarantine: helper=%v session=%v, want helper only",
				r.rm.Quarantine().IsQuarantined(helper), r.rm.Quarantine().IsQuarantined(session))
		}
		if r.rm.Rejected().Contains(r.chain[1].Momentum.Hash) {
			t.Fatalf("a forged signature must not get the genuine hash remembered as rejected")
		}
	})

	t.Run("hash-committed-verdict-belongs-to-the-session", func(t *testing.T) {
		r := newAttrRun(t, 3)
		bad := r.chain[1].Momentum.Copy()
		bad.Data = []byte{0x01}
		bad.Hash = bad.ComputeHash()
		bad.Signature = ed25519.Sign(r.env.producer.priv, bad.Hash[:])
		batch := []*nom.DetailedMomentum{r.chain[0], {Momentum: bad}}
		attr := protocol.BatchAttribution{Session: session, Deliverers: []p2p.NodeID{session, helper}}
		_, err := r.rm.ApplyAttributedBatch(context.Background(), attr, batch)
		rej, ok := protocol.IsSideChainRejected(err)
		if !ok || rej.OriginPeer != session {
			t.Fatalf("ApplyAttributedBatch = %v, want a SideChainRejected attributed to the session", err)
		}
		if !r.rm.Quarantine().IsQuarantined(session) || r.rm.Quarantine().IsQuarantined(helper) {
			t.Fatalf("quarantine: helper=%v session=%v, want session only",
				r.rm.Quarantine().IsQuarantined(helper), r.rm.Quarantine().IsQuarantined(session))
		}
		if !r.rm.Rejected().Contains(bad.Hash) {
			t.Fatalf("a hash-committed verdict must remember the listed hash as rejected")
		}
	})
}

// ReorgManager imports a batch in pieces: the fast path segment by segment
// around deferred-import cooldowns (LUP-193), the side-chain path without the
// canonical lead of the batch. A rejection inside a piece still belongs to
// the deliverer of that momentum, counted from the start of the batch.
func TestReorgManager_LUP184_AttributionFollowsBatchOffsets(t *testing.T) {
	session := makeNodeID(1700)
	deliverers := func(n int) []p2p.NodeID {
		out := make([]p2p.NodeID, n)
		for i := range out {
			out[i] = makeNodeID(uint64(1701 + i))
		}
		return out
	}
	expectOnly := func(t *testing.T, r *attrRun, err error, peers []p2p.NodeID, culprit int) {
		t.Helper()
		rej, ok := protocol.IsSideChainRejected(err)
		if !ok {
			t.Fatalf("ApplyAttributedBatch = %v, want a SideChainRejected", err)
		}
		if rej.OriginPeer != peers[culprit] {
			at := "a peer that delivered nothing"
			for i, id := range peers {
				if id == rej.OriginPeer {
					at = fmt.Sprintf("the deliverer of batch[%d]", i)
				}
			}
			if rej.OriginPeer == session {
				at = "the session peer"
			}
			t.Fatalf("rejection attributed to %s, want the deliverer of batch[%d]", at, culprit)
		}
		for i, id := range peers {
			if got := r.rm.Quarantine().IsQuarantined(id); got != (i == culprit) {
				t.Fatalf("deliverer of batch[%d] quarantined = %v, want %v", i, got, i == culprit)
			}
		}
		if r.rm.Quarantine().IsQuarantined(session) {
			t.Fatalf("the session peer was quarantined for bytes it did not deliver")
		}
	}

	t.Run("fast-path segment after a cooldown", func(t *testing.T) {
		// With a Pipeline, Stage-2 runs before L1 over the prefix ahead of the
		// cooled-down candidate only. The cooldown expires before L1 is
		// taken, so the rest of the batch imports as a second segment.
		r := newAttrRunWith(t, 6, attrRunConfig{preverified: true})
		peers := deliverers(6)
		batch := append([]*nom.DetailedMomentum(nil), r.chain...)
		batch[4] = otherSignature(r.chain[4])
		r.rm.EmbeddedReceiveCache().MarkDeferred(r.chain[2].Momentum.Hash, errors.New("far embedded receive"))
		r.rm.SetTestHookBeforeInsertLock(func() { r.env.clock.Advance(protocol.ImportDeferredCooldown) })

		outcome, err := r.rm.ApplyAttributedBatch(context.Background(),
			protocol.BatchAttribution{Session: session, Deliverers: peers}, batch)
		expectOnly(t, r, err, peers, 4)
		if outcome.Imported < 2 || r.env.mp.Height() < r.chain[1].Momentum.Height {
			t.Fatalf("outcome = %+v at height %d: the segment ahead of the cooldown did not commit", outcome, r.env.mp.Height())
		}
		if r.env.mp.Height() >= r.chain[4].Momentum.Height {
			t.Fatalf("height = %d: the momentum with the forged signature was imported", r.env.mp.Height())
		}
	})

	t.Run("side chain behind a canonical lead", func(t *testing.T) {
		r := newAttrRun(t, 4)
		if _, err := r.rm.ApplyBatch(context.Background(), session, r.chain[:3]); err != nil {
			t.Fatalf("ApplyBatch(canonical chain) = %v, want nil", err)
		}
		// A longer branch on top of chain[0], listed from chain[0] on.
		fork := buildForkChain(t, r.env.producer, r.env.params.ChainIdentifier(), r.chain[0].Momentum, 4, 7)
		batch := []*nom.DetailedMomentum{r.chain[0], fork[0], fork[1], otherSignature(fork[2]), fork[3]}
		peers := deliverers(len(batch))

		_, err := r.rm.ApplyAttributedBatch(context.Background(),
			protocol.BatchAttribution{Session: session, Deliverers: peers}, batch)
		expectOnly(t, r, err, peers, 3)
		if r.env.mp.Height() != r.chain[2].Momentum.Height || r.env.mp.Hash() != r.chain[2].Momentum.Hash {
			t.Fatalf("frontier = %s@%d, want the canonical chain untouched at %d",
				r.env.mp.Hash(), r.env.mp.Height(), r.chain[2].Momentum.Height)
		}
	})
}

// expectNobodyDropped asserts no peer was dropped, quarantined or backed off.
func (r *attrRun) expectNobodyDropped(peers ...*trackingSyncPeer) {
	r.t.Helper()
	for _, p := range peers {
		r.expectHonest(p)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.dropped) != 0 {
		r.t.Fatalf("nobody is answerable, yet %v were dropped", r.dropped)
	}
}

func (r *attrRun) importErrors() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error(nil), r.importErrs...)
}

// A chunk the node imported meanwhile from gossip (the Fetcher racing the
// Downloader) is already canonical when the Downloader imports it. That is
// completed progress, not a failure of the origin whose list was sound: the
// session goes on to the tip and nobody is dropped. Before LUP-184 review
// finding 1 the session ended ErrSyncOriginRejected and dropped the origin.
func TestDownloader_LUP184_AlreadyCanonicalChunkIsProgressNotOriginFault(t *testing.T) {
	for _, preverified := range []bool{false, true} {
		t.Run(fmt.Sprintf("preverified=%v", preverified), func(t *testing.T) {
			var r *attrRun
			gossip := makeNodeID(1599)
			r = newAttrRunWith(t, 300, attrRunConfig{
				preverified: preverified,
				beforeImport: func(call int, _ protocol.BatchAttribution, batch []*nom.DetailedMomentum) error {
					if call == 0 {
						// The Fetcher imports the same momentums first.
						if _, err := r.rm.ApplyBatch(context.Background(), gossip, batch); err != nil {
							t.Errorf("gossip import of the first chunk: %v", err)
						}
					}
					return nil
				},
			})
			origin := r.peer(1501, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })

			if err := r.dl.SynchroniseWith(context.Background(), origin); err != nil {
				t.Fatalf("SynchroniseWith(origin) = %v, want nil", err)
			}
			errs := r.importErrors()
			if len(errs) == 0 || !errors.Is(errs[0], protocol.ErrBatchAlreadyCanonical) {
				t.Fatalf("first import = %v, want ErrBatchAlreadyCanonical; the race was not exercised", errs)
			}
			r.expectNobodyDropped(origin)
			r.expectGenuineTip()
		})
	}
}

// A batch the chain already holds in full is reported as such and is nobody's
// fault: nothing is quarantined and no hash is remembered as rejected.
func TestReorgManager_LUP184_AlreadyCanonicalBatchBlamesNobody(t *testing.T) {
	r := newAttrRun(t, 3)
	session, helper := makeNodeID(1511), makeNodeID(1512)
	if _, err := r.rm.ApplyBatch(context.Background(), session, r.chain); err != nil {
		t.Fatalf("first ApplyBatch = %v, want nil", err)
	}
	attr := protocol.BatchAttribution{Session: session, Deliverers: []p2p.NodeID{session, helper, session}}
	outcome, err := r.rm.ApplyAttributedBatch(context.Background(), attr, r.chain)
	if !errors.Is(err, protocol.ErrBatchAlreadyCanonical) || !errors.Is(err, protocol.ErrBatchInconclusive) {
		t.Fatalf("re-applying a canonical batch = %v, want ErrBatchAlreadyCanonical (an ErrBatchInconclusive)", err)
	}
	if _, rejected := protocol.IsSideChainRejected(err); rejected {
		t.Fatalf("an already-canonical batch was rejected against a peer: %v", err)
	}
	if outcome.Imported != 0 || outcome.NewHeight != r.tip.Height || outcome.NewHash != r.tip.Hash {
		t.Fatalf("outcome = %+v, want nothing imported at the tip %d", outcome, r.tip.Height)
	}
	if r.rm.Quarantine().IsQuarantined(session) || r.rm.Quarantine().IsQuarantined(helper) {
		t.Fatalf("an already-canonical batch quarantined a peer")
	}
	r.expectGenuineTip()
}

// A local import failure (store or I/O error, ErrVerifierInternal) says
// nothing about any peer: even when the origin delivered the whole chunk it
// is not dropped, quarantined or backed off, and the next session with it
// reaches the tip.
func TestDownloader_LUP184_LocalImportFailureDropsNobody(t *testing.T) {
	failures := []struct {
		name string
		err  error
	}{
		{"store-io", fmt.Errorf("pebble: commit: %w", io.ErrUnexpectedEOF)},
		{"verifier-internal", fmt.Errorf("apply momentum: %w", vmerr.ErrVerifierInternal)},
	}
	for _, fc := range failures {
		t.Run(fc.name, func(t *testing.T) {
			var originID p2p.NodeID
			var failedAttr protocol.BatchAttribution
			r := newAttrRunWith(t, 300, attrRunConfig{
				beforeImport: func(call int, attr protocol.BatchAttribution, _ []*nom.DetailedMomentum) error {
					if call == 0 {
						failedAttr = attr
						return fc.err
					}
					return nil
				},
			})
			origin := r.peer(1521, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
			helper := r.peer(1522, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
			originID = origin.id

			err := r.dl.SynchroniseWith(context.Background(), origin)
			if !errors.Is(err, fc.err) || errors.Is(err, protocol.ErrSyncOriginRejected) || errors.Is(err, protocol.ErrSyncPeerRejected) {
				t.Fatalf("SynchroniseWith(origin) = %v, want the local failure without a peer rejection", err)
			}
			if len(failedAttr.Deliverers) == 0 {
				t.Fatalf("the failing chunk recorded no deliverers")
			}
			for i := range failedAttr.Deliverers {
				if failedAttr.DelivererAt(i) != originID {
					t.Fatalf("failing chunk item %d delivered by %s, want the origin alone", i, failedAttr.DelivererAt(i).ShortHex())
				}
			}
			r.expectNobodyDropped(origin, helper)

			if err := r.dl.SynchroniseWith(context.Background(), origin); err != nil {
				t.Fatalf("second SynchroniseWith(origin) = %v, want nil", err)
			}
			r.expectNobodyDropped(origin, helper)
			r.expectGenuineTip()
		})
	}
}

// The production import path: Stage-2 pre-verification through a Pipeline
// with the seal verifier, then ApplyAttributedBatchPreverified. A helper
// serving the genuine header under a signature the hash does not commit to
// lands in a batch mixed with the origin's deliveries; the rejection belongs
// to the helper alone, and the next session with the origin reaches the tip.
func TestDownloader_LUP184_PreverifiedHelperSignatureForgeryIsBlamedOnTheHelper(t *testing.T) {
	r := newAttrRunWith(t, 300, attrRunConfig{preverified: true})
	origin := r.peer(1531, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
	helper := r.peer(1532, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, otherSignature) })

	err := r.dl.SynchroniseWith(context.Background(), origin)
	if !errors.Is(err, protocol.ErrSyncPeerRejected) || errors.Is(err, protocol.ErrSyncOriginRejected) {
		t.Fatalf("SynchroniseWith(origin) = %v, want ErrSyncPeerRejected without ErrSyncOriginRejected", err)
	}
	rej, ok := protocol.IsSideChainRejected(err)
	if !ok || rej.OriginPeer != helper.id {
		t.Fatalf("import rejection = %v, want a SideChainRejected attributed to the helper", err)
	}

	r.mu.Lock()
	imports := append([]protocol.BatchAttribution(nil), r.imports...)
	errs := append([]error(nil), r.importErrs...)
	preverified := r.preverified
	r.mu.Unlock()
	if preverified == 0 || preverified != len(imports) {
		t.Fatalf("%d of %d imports went through Stage-2 pre-verification, want all", preverified, len(imports))
	}
	failed := -1
	for i, e := range errs {
		if e != nil {
			failed = i
			break
		}
	}
	if failed < 0 {
		t.Fatalf("no import failed: %v", errs)
	}
	from := map[p2p.NodeID]int{}
	for i := range imports[failed].Deliverers {
		from[imports[failed].DelivererAt(i)]++
	}
	if from[origin.id] == 0 || from[helper.id] == 0 || len(from) != 2 {
		t.Fatalf("rejected batch deliverers = %v, want a batch mixing the origin's and the helper's deliveries", from)
	}
	if dm, ok := r.byHash[rej.MomentumHash]; !ok || dm.Momentum.Height != rej.Height {
		t.Fatalf("rejection names %s@%d, not a listed momentum", rej.MomentumHash, rej.Height)
	}
	r.expectRejected(helper)
	r.expectHonest(origin)
	if r.rm.Rejected().Contains(rej.MomentumHash) {
		t.Fatalf("a forged signature got the genuine hash remembered as rejected")
	}

	if err := r.dl.SynchroniseWith(context.Background(), origin); err != nil {
		t.Fatalf("second SynchroniseWith(origin) = %v, want nil", err)
	}
	r.expectHonest(origin)
	r.expectGenuineTip()
}

// A momentum retained across a local import deferral (LUP-193) goes back into
// the block cache and is imported again later. It keeps the peer that
// delivered it on the way: the retried chunk is attributed to the same
// deliverers as the deferred one, not to the session origin, and no momentum
// of it is fetched a second time.
func TestDownloader_LUP184_DeferredRequeueKeepsDeliverers(t *testing.T) {
	helperID := makeNodeID(1562)
	var (
		mu      sync.Mutex
		first   map[types.Hash]p2p.NodeID // deliverer of each momentum of the deferred chunk
		retried int
		wrong   string
	)
	r := newAttrRunWith(t, 300, attrRunConfig{
		beforeImport: func(_ int, attr protocol.BatchAttribution, batch []*nom.DetailedMomentum) error {
			mu.Lock()
			defer mu.Unlock()
			if first == nil {
				// Defer the first chunk that carries a helper delivery.
				mixed := false
				for i := range batch {
					if attr.DelivererAt(i) == helperID {
						mixed = true
						break
					}
				}
				if !mixed {
					return nil
				}
				first = make(map[types.Hash]p2p.NodeID, len(batch))
				for i, dm := range batch {
					first[dm.Momentum.Hash] = attr.DelivererAt(i)
				}
				// No RetryAfter: the session retains the chunk and submits
				// it again at once, so the test waits on no clock.
				return &protocol.ImportDeferredError{MomentumHash: batch[0].Momentum.Hash}
			}
			for i, dm := range batch {
				want, ok := first[dm.Momentum.Hash]
				if !ok {
					continue
				}
				retried++
				if got := attr.DelivererAt(i); got != want && wrong == "" {
					wrong = fmt.Sprintf("height %d delivered by %s is attributed to %s after the deferral",
						dm.Momentum.Height, want.ShortHex(), got.ShortHex())
				}
			}
			return nil
		},
	})
	origin := r.peer(1561, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
	helper := r.peer(1562, func(id p2p.NodeID) func([]types.Hash) error { return r.serve(id, genuine) })
	if helper.id != helperID {
		t.Fatalf("helper id = %s, want %s", helper.id.ShortHex(), helperID.ShortHex())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := r.dl.SynchroniseWith(ctx, origin); err != nil {
		t.Fatalf("SynchroniseWith(origin) = %v, want nil: the deferred chunk imports on its retry", err)
	}

	mu.Lock()
	defer mu.Unlock()
	from := map[p2p.NodeID]int{}
	for _, id := range first {
		from[id]++
	}
	if from[origin.id] == 0 || from[helper.id] == 0 || len(from) != 2 {
		t.Fatalf("deferred chunk deliverers = %v, want a chunk mixing the origin's and the helper's deliveries", from)
	}
	if wrong != "" {
		t.Fatal(wrong)
	}
	if retried != len(first) {
		t.Fatalf("%d of the %d deferred momentums were imported again", retried, len(first))
	}
	requests := map[types.Hash]int{}
	for _, p := range []*trackingSyncPeer{origin, helper} {
		p.mu.Lock()
		for _, req := range p.blockReqs {
			for _, h := range req {
				requests[h]++
			}
		}
		p.mu.Unlock()
	}
	for h := range first {
		if requests[h] != 1 {
			t.Fatalf("momentum %s of the deferred chunk was requested %d times, want once (retained, not re-fetched)", h, requests[h])
		}
	}
	r.expectHonest(origin)
	r.expectHonest(helper)
	r.expectGenuineTip()
}

// The Fetcher takes from a BlocksMsg only what it asked that peer for, one
// item per hash, and only until the fetch is answered. A peer that merely
// announced the hash too, and waits as an alternate, was not asked.
func TestFetcher_LUP184_FilterTakesOnlyWhatItAskedThePeerFor(t *testing.T) {
	asker, alternate, other := makeNodeID(1541), makeNodeID(1542), makeNodeID(1543)
	a := authenticHeader(2, makeHash(1))
	b := authenticHeader(3, a.Momentum.Hash)
	stray := authenticHeader(4, b.Momentum.Hash)
	f := protocol.NewFetcher(protocol.FetcherConfig{
		IsSynced:      func() bool { return true },
		RequestBlocks: func(p2p.NodeID, []types.Hash) error { return nil },
	})
	hashes := []types.Hash{a.Momentum.Hash, b.Momentum.Hash}
	if n := f.Notify(asker, hashes); n != 2 {
		t.Fatalf("Notify(asker) = %d, want 2", n)
	}
	if n := f.Notify(alternate, hashes); n != 0 {
		t.Fatalf("Notify(alternate) = %d, want 0: the hashes are being fetched from the asker", n)
	}
	for _, from := range []p2p.NodeID{other, alternate} {
		requested, rest := f.Filter(from, []*nom.DetailedMomentum{a, b}, nil)
		if len(requested) != 0 {
			t.Fatalf("items fetched from another peer: Filter(%s) requested %d items, want 0", from.ShortHex(), len(requested))
		}
		if len(rest) != 2 || rest[0] != a || rest[1] != b {
			t.Fatalf("Filter(%s) rest = %v, want [a b]", from.ShortHex(), rest)
		}
	}
	requested, rest := f.Filter(asker, []*nom.DetailedMomentum{stray, a, nil, a}, nil)
	if len(requested) != 1 || requested[0] != a {
		t.Fatalf("Filter(stray, a, nil, a) requested = %v, want [a]", requested)
	}
	if len(rest) != 2 || rest[0] != stray || rest[1] != nil {
		t.Fatalf("Filter(stray, a, nil, a) rest = %v, want [stray nil]", rest)
	}
	if ok, err := f.EnqueueRequested(asker, a); !ok || err != nil {
		t.Fatalf("EnqueueRequested(a) = (%v, %v), want (true, nil)", ok, err)
	}
	if requested, _ := f.Filter(asker, []*nom.DetailedMomentum{a}, nil); len(requested) != 0 {
		t.Fatalf("an answered fetch was taken again: %d items", len(requested))
	}
	// The unanswered fetch is still the asker's alone.
	if requested, _ := f.Filter(alternate, []*nom.DetailedMomentum{b}, nil); len(requested) != 0 {
		t.Fatalf("Filter(alternate, b) requested %d items, want 0", len(requested))
	}
	if requested, _ := f.Filter(asker, []*nom.DetailedMomentum{b}, nil); len(requested) != 1 || requested[0] != b {
		t.Fatalf("Filter(b) requested = %v, want [b]", requested)
	}
}

// Through the ProtocolManager: a BlocksMsg nobody asked the peer for is not
// imported (not even a single direct child of the head) and does not move the
// peer's advertised head, while the reply to a fetch the Fetcher made after a
// NewBlockHashesMsg announcement is imported.
func TestProtocolManager_LUP184_BlocksMsgFallbackOnlyForFetcherRequests(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()
	m2 := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 1, 10)[0]
	env.clock.Set(time.Unix(int64(m2.Momentum.TimestampUnix+5), 0).UTC())

	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		HotCache:     env.hotCache,
		AccountPool:  env.ap,
		Supervisor:   env.sup,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}
	if err := pm.Start(context.Background()); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	defer pm.Stop()

	_, rwServer, peerRemote, rwClient, closePipe := newMemPipe(makeNodeID(1551), makeNodeID(1552))
	watchdog := time.AfterFunc(20*time.Second, closePipe)
	tg := common.NewTaskGroup(context.Background())
	defer func() {
		watchdog.Stop()
		closePipe() // ends HandlePeer before its task group is joined
		tg.Stop()
	}()
	tg.Go(func(_ context.Context) { _ = pm.HandlePeer(peerRemote, rwServer) })

	send := func(code uint64, payload []byte) {
		t.Helper()
		if err := rwClient.WriteMsg(p2p.Msg{Code: code, Size: uint32(len(payload)), Payload: payload}); err != nil {
			t.Fatalf("write 0x%x: %v", code, err)
		}
	}
	readUntil := func(code uint64) p2p.Msg {
		t.Helper()
		for {
			msg, err := rwClient.ReadMsg()
			if err != nil {
				t.Fatalf("waiting for 0x%x: %v", code, err)
			}
			if msg.Code == code {
				return msg
			}
		}
	}
	hashList := func(hs ...types.Hash) []byte {
		t.Helper()
		b, err := protocol.EncodeHashListMsg(hs)
		if err != nil {
			t.Fatalf("EncodeHashListMsg: %v", err)
		}
		return b
	}
	blocks, err := protocol.EncodeBlocksMsg([]*nom.DetailedMomentum{m2})
	if err != nil {
		t.Fatalf("EncodeBlocksMsg: %v", err)
	}

	send(protocol.StatusMsg, protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: 61,
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              1,
		CurrentBlock:    env.genesis.Hash,
		GenesisBlock:    env.genesis.Hash,
	}))
	readUntil(protocol.StatusMsg)

	// Unsolicited: a valid direct child of the head nobody asked for.
	send(protocol.BlocksMsg, blocks)
	// Barrier: the handler processes this peer's messages in order.
	send(protocol.GetBlocksMsg, hashList(env.genesis.Hash))
	readUntil(protocol.BlocksMsg)
	time.Sleep(300 * time.Millisecond) // give a wrongly enqueued block time to import
	if h := env.mp.Height(); h != 1 {
		t.Fatalf("unsolicited BlocksMsg was imported: height = %d, want 1", h)
	}
	if n := pm.Fetcher().QueuedLen(); n != 0 {
		t.Fatalf("unsolicited BlocksMsg reached the Fetcher: %d queued", n)
	}
	if info := pm.Downloader().SyncInfo(); info.TargetHeight != 1 {
		t.Fatalf("unsolicited BlocksMsg moved the peer's advertised head: target height = %d, want 1", info.TargetHeight)
	}

	// Announced, fetched by the Fetcher, answered: imported.
	send(protocol.NewBlockHashesMsg, hashList(m2.Momentum.Hash))
	req := readUntil(protocol.GetBlocksMsg)
	asked, err := protocol.DecodeHashListMsg(req.Payload, protocol.MaxBlockFetch)
	if err != nil || len(asked) != 1 || asked[0] != m2.Momentum.Hash {
		t.Fatalf("Fetcher GetBlocksMsg = (%v, %v), want [%s]", asked, err, m2.Momentum.Hash)
	}
	send(protocol.BlocksMsg, blocks)
	deadline := time.Now().Add(10 * time.Second)
	for env.mp.Height() != 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if env.mp.Height() != 2 || env.mp.Hash() != m2.Momentum.Hash {
		t.Fatalf("fetched momentum not imported: frontier %s@%d, want %s@2", env.mp.Hash(), env.mp.Height(), m2.Momentum.Hash)
	}
	peerRemote.mu.Lock()
	closed, reason := peerRemote.closed, peerRemote.disc
	peerRemote.mu.Unlock()
	if closed {
		t.Fatalf("honest peer was disconnected (%v)", reason)
	}
}
