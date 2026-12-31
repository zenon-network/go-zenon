package protocol_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// go-zenon up to v0.0.10 forwards a momentum before importing it. These tests
// connect such relays to a ProtocolManager and check chain, connection,
// quarantine and producer readiness separately.

// oneProducerSeal accepts momentums of a single elected producer.
type oneProducerSeal struct {
	pub  string
	gate atomic.Pointer[sealGate]
	down atomic.Bool // fail with errSealDown
}

var errSealDown = errors.New("local failure")

// sealGate holds up the verification of momentums of other producers.
type sealGate struct{ reached, open chan struct{} }

func (s *oneProducerSeal) VerifySeal(_ *chain.MomentumStore, m *nom.Momentum) error {
	if s.down.Load() {
		return errSealDown
	}
	if string(m.PublicKey) == s.pub {
		return nil
	}
	if g := s.gate.Load(); g != nil {
		select {
		case g.reached <- struct{}{}:
		default:
		}
		<-g.open
	}
	return engine.ErrMProducerInvalid
}

func (*oneProducerSeal) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}

// relayNode is a remote peer that serves the chain it holds, answers with an
// empty hash list above it, and passes on whatever it is told to.
type relayNode struct {
	id   p2p.NodeID
	peer *memPeer
	rw   *memMsgRW

	mu       sync.Mutex
	chain    []*nom.DetailedMomentum // ascending heights
	hashReqs []uint64                // first height of every hash request
}

func (r *relayNode) hold(dms ...*nom.DetailedMomentum) {
	r.mu.Lock()
	r.chain = append(r.chain, dms...)
	r.mu.Unlock()
}

func (r *relayNode) hashRequests() []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.hashReqs)
}

func (r *relayNode) connected() bool {
	r.peer.mu.Lock()
	defer r.peer.mu.Unlock()
	return !r.peer.closed
}

func (r *relayNode) send(code uint64, payload []byte) {
	_ = r.rw.WriteMsg(p2p.Msg{Code: code, Size: uint32(len(payload)), Payload: payload})
}

func (r *relayNode) relay(t *testing.T, dm *nom.DetailedMomentum) {
	t.Helper()
	payload, err := protocol.EncodeNewBlockMsg(protocol.NewBlockData{Momentum: dm.Momentum, AccountBlocks: dm.AccountBlocks})
	if err != nil {
		t.Fatalf("EncodeNewBlockMsg: %v", err)
	}
	r.send(protocol.NewBlockMsg, payload)
}

func (r *relayNode) serve() {
	for {
		msg, err := r.rw.ReadMsg()
		if err != nil {
			return
		}
		switch msg.Code {
		case protocol.GetBlockHashesFromNumberMsg:
			q, err := protocol.DecodeGetBlockHashesFromNumberMsg(msg.Payload)
			if err != nil {
				return
			}
			r.mu.Lock()
			r.hashReqs = append(r.hashReqs, q.Number)
			var hashes []types.Hash // newest first
			for _, dm := range slices.Backward(r.chain) {
				if h := dm.Momentum.Height; h >= q.Number && h-q.Number < q.Amount {
					hashes = append(hashes, dm.Momentum.Hash)
				}
			}
			r.mu.Unlock()
			payload, err := protocol.EncodeHashListMsg(hashes)
			if err != nil {
				return
			}
			r.send(protocol.BlockHashesMsg, payload)
		case protocol.GetBlocksMsg:
			want, err := protocol.DecodeHashListMsg(msg.Payload, protocol.MaxBlockFetch)
			if err != nil {
				return
			}
			var out []*nom.DetailedMomentum
			r.mu.Lock()
			for _, dm := range r.chain {
				if slices.Contains(want, dm.Momentum.Hash) {
					out = append(out, dm)
				}
			}
			r.mu.Unlock()
			payload, err := protocol.EncodeBlocksMsg(out)
			if err != nil {
				return
			}
			r.send(protocol.BlocksMsg, payload)
		}
	}
}

type relayNet struct {
	t    *testing.T
	env  *protoTestEnv
	pm   *protocol.ProtocolManager
	seal *oneProducerSeal
	next uint64
}

// newRelayNet starts a node that has imported local on top of genesis.
func newRelayNet(t *testing.T, minPeers int, local func(env *protoTestEnv) []*nom.DetailedMomentum) *relayNet {
	t.Helper()
	env := newProtoTestEnv(t, nil)
	t.Cleanup(env.close)
	seal := &oneProducerSeal{pub: string(env.producer.pub)}
	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		HotCache:     env.hotCache,
		AccountPool:  env.ap,
		Supervisor:   env.sup,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,
		MinPeers:     minPeers,
		SealVerifier: seal,
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}
	if local != nil {
		if _, err := pm.ReorgManager().ApplyBatch(context.Background(), p2p.NodeID{}, local(env)); err != nil {
			t.Fatalf("import local chain: %v", err)
		}
	}
	if err := pm.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(pm.Stop)
	return &relayNet{t: t, env: env, pm: pm, seal: seal, next: 100}
}

func (n *relayNet) extend(parent *nom.Momentum, count int, step uint64) []*nom.DetailedMomentum {
	return buildForkChain(n.t, n.env.producer, n.env.params.ChainIdentifier(), parent, count, step)
}

// connect adds a peer whose status advertises the tip of held (genesis if empty).
func (n *relayNet) connect(t *testing.T, held ...*nom.DetailedMomentum) *relayNode {
	t.Helper()
	tip := n.env.genesis
	if len(held) > 0 {
		tip = held[len(held)-1].Momentum
	}
	return n.connectClaiming(t, tip, held...)
}

// connectClaiming adds a peer that holds held and whose status advertises tip.
func (n *relayNet) connectClaiming(t *testing.T, tip *nom.Momentum, held ...*nom.DetailedMomentum) *relayNode {
	t.Helper()
	n.next++
	id := makeNodeID(n.next)
	_, rwNode, remote, rwPeer, _ := newMemPipe(makeNodeID(1), id)
	remote.remote = fmt.Sprintf("%d.%d.1.1:35995", 11+n.next%200, n.next%250)
	r := &relayNode{id: id, peer: remote, rw: rwPeer, chain: slices.Clone(held)}
	want := n.pm.PeerCount() + 1
	go func() { _ = n.pm.HandlePeer(remote, rwNode) }()
	r.send(protocol.StatusMsg, protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: 61,
		NetworkID:       uint32(n.env.params.ChainIdentifier()),
		TD:              tip.Height,
		CurrentBlock:    tip.Hash,
		GenesisBlock:    n.env.genesis.Hash,
	}))
	go r.serve()
	waitFor(t, "peer to connect", func() bool { return n.pm.PeerCount() == want || !r.connected() })
	return r
}

func (n *relayNet) quarantined(r *relayNode) bool {
	return n.pm.ReorgManager().Quarantine().IsQuarantined(r.id)
}

func (n *relayNet) atTip(m *nom.Momentum) bool {
	return n.env.mp.Height() == m.Height && n.env.mp.Hash() == m.Hash
}

// settle lets protocol time pass in steps longer than RelayPendingBackoff, with
// time for several sync loop turns (250ms) in between.
func (n *relayNet) settle() {
	for range 3 {
		time.Sleep(300 * time.Millisecond)
		n.env.clock.Advance(protocol.RelayPendingBackoff + 100*time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
}

// waitPassing is waitFor with protocol time passing no faster than real time, so
// that a busy machine does not run into request timeouts.
func (n *relayNet) waitPassing(t *testing.T, what string, cond func() bool) {
	t.Helper()
	waitFor(t, what, func() bool {
		n.env.clock.Advance(time.Millisecond)
		return cond()
	})
}

// receive is <-ch with a time limit.
func receive[T any](t *testing.T, what string, ch <-chan T) (v T) {
	t.Helper()
	select {
	case v = <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	return v
}

func (n *relayNet) requireKept(t *testing.T, relays ...*relayNode) {
	t.Helper()
	for i, r := range relays {
		if !r.connected() || n.quarantined(r) {
			t.Fatalf("honest relay %d: connected=%v quarantined=%v, want connected and not quarantined", i, r.connected(), n.quarantined(r))
		}
	}
	if got := n.pm.PeerCount(); got < len(relays) {
		t.Fatalf("PeerCount = %d, want >= %d", got, len(relays))
	}
}

// invalidChildren are momentums on top of parent that must not import. salt
// makes distinct variants.
var invalidChildren = []struct {
	name string
	make func(n *relayNet, parent *nom.Momentum, salt uint64) *nom.DetailedMomentum
	// early: only ahead of the local clock, so no relay need be asked again.
	early bool
}{
	{name: "signature", make: func(n *relayNet, parent *nom.Momentum, salt uint64) *nom.DetailedMomentum {
		dm := n.extend(parent, 1, 10+salt)[0]
		dm.Momentum.Signature = slices.Clone(dm.Momentum.Signature)
		dm.Momentum.Signature[0] ^= 1
		return dm
	}},
	{name: "producer", make: func(n *relayNet, parent *nom.Momentum, salt uint64) *nom.DetailedMomentum {
		return buildForkChain(n.t, makePKey(99), n.env.params.ChainIdentifier(), parent, 1, 10+salt)[0]
	}},
	{name: "future timestamp", early: true, make: func(n *relayNet, parent *nom.Momentum, salt uint64) *nom.DetailedMomentum {
		return n.extend(parent, 1, uint64(n.env.clock.Now().Unix())+20+salt-parent.TimestampUnix)[0]
	}},
	{name: "changes hash", make: func(n *relayNet, parent *nom.Momentum, salt uint64) *nom.DetailedMomentum {
		dm := n.extend(parent, 1, 10+salt)[0]
		dm.Momentum.ChangesHash = makeHash(7)
		dm.Momentum.Hash = dm.Momentum.ComputeHash()
		dm.Momentum.Signature = ed25519.Sign(n.env.producer.priv, dm.Momentum.Hash[:])
		return dm
	}},
	{name: "hash", make: func(n *relayNet, parent *nom.Momentum, salt uint64) *nom.DetailedMomentum {
		dm := n.extend(parent, 1, 10+salt)[0]
		dm.Momentum.Hash = makeHash(1000 + salt)
		return dm
	}},
	{name: "body", make: func(n *relayNet, parent *nom.Momentum, salt uint64) *nom.DetailedMomentum {
		dm := n.extend(parent, 1, 10+salt)[0]
		dm.AccountBlocks = []*nom.AccountBlock{{Version: 1, BlockType: nom.BlockTypeUserSend, Height: 1}}
		return dm
	}},
	{name: "older parent", make: func(n *relayNet, parent *nom.Momentum, salt uint64) *nom.DetailedMomentum {
		dm := n.extend(parent, 1, 10+salt)[0]
		dm.Momentum.PreviousHash = parent.PreviousHash
		dm.Momentum.Hash = dm.Momentum.ComputeHash()
		dm.Momentum.Signature = ed25519.Sign(n.env.producer.priv, dm.Momentum.Hash[:])
		return dm
	}},
}

func TestRelayedInvalidMomentumCostsNoRelayItsConnection(t *testing.T) {
	for _, tc := range invalidChildren {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const relays = p2p.DefaultMinPeers + 2
			var base []*nom.DetailedMomentum
			n := newRelayNet(t, p2p.DefaultMinPeers, func(env *protoTestEnv) []*nom.DetailedMomentum {
				base = buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 2, 10)
				return base
			})
			tip := base[1].Momentum
			var rs []*relayNode
			for range relays {
				rs = append(rs, n.connect(t, base...))
			}
			if !n.pm.ReadyToProduce() {
				t.Fatal("not ready to produce before the relays")
			}

			// One after another, then all at once with another variant.
			bad := tc.make(n, tip, 0)
			for _, r := range rs {
				r.relay(t, bad)
				time.Sleep(5 * time.Millisecond)
				if !n.pm.ReadyToProduce() {
					t.Fatalf("not ready to produce: %+v", n.pm.SyncInfo())
				}
			}
			other := tc.make(n, tip, 1)
			var wg sync.WaitGroup
			for _, r := range rs {
				wg.Go(func() { r.relay(t, other) })
			}
			wg.Wait()
			// Relays may be asked whether they hold a valid momentum at that
			// height. None does, which is no fault either, and until one
			// delivers something the node stays ready.
			waitFor(t, "every relay to be asked", func() bool {
				if !n.pm.ReadyToProduce() {
					t.Fatalf("not ready to produce: %+v", n.pm.SyncInfo())
				}
				return tc.early || !slices.ContainsFunc(rs, func(r *relayNode) bool { return len(r.hashRequests()) == 0 })
			})
			n.settle()

			if !n.atTip(tip) {
				t.Fatalf("canonical head moved to (%d, %s)", n.env.mp.Height(), n.env.mp.Hash())
			}
			n.requireKept(t, rs...)
			if !n.pm.ReadyToProduce() {
				t.Fatalf("not ready to produce: %+v", n.pm.SyncInfo())
			}
			for i, r := range rs {
				const want = 2 * protocol.MaxRelayMisses // two momentums
				if reqs := r.hashRequests(); len(reqs) > want {
					t.Fatalf("relay %d was asked for hashes %v, want at most %d requests", i, reqs, want)
				}
			}

			// The relays stay useful: the valid child still imports from one.
			good := n.extend(tip, 1, 10)[0]
			rs[0].relay(t, good)
			waitFor(t, "valid child to import", func() bool { return n.atTip(good.Momentum) })
		})
	}
}

// A peer that announces a momentum and serves an invalid one on request answers
// for its own chain.
func TestInvalidMomentumServedOnRequestIsStillPenalized(t *testing.T) {
	n := newRelayNet(t, 0, nil)
	r := n.connect(t)
	bad := invalidChildren[0].make(n, n.env.genesis, 0)
	r.hold(bad)
	payload, err := protocol.EncodeHashListMsg([]types.Hash{bad.Momentum.Hash})
	if err != nil {
		t.Fatal(err)
	}
	r.send(protocol.NewBlockHashesMsg, payload)
	waitFor(t, "the server of an invalid momentum to be dropped", func() bool { return !r.connected() })
	if !n.quarantined(r) {
		t.Fatal("the server of an invalid momentum was not quarantined")
	}
	if !n.atTip(n.env.genesis) {
		t.Fatal("canonical head moved")
	}
}

// The Fetcher holds a rejected momentum against the peer it asked for it, and
// against nobody when the momentum came unsolicited.
func TestFetcherBlamesOnlyTheServerOfARequest(t *testing.T) {
	peer := makeNodeID(5)
	for _, requested := range []bool{false, true} {
		t.Run(fmt.Sprintf("requested=%v", requested), func(t *testing.T) {
			cause := vmerr.ErrMSignatureInvalid
			type call struct{ culprit, dropped, relay p2p.NodeID }
			var got call
			done := make(chan call, 1)
			f := protocol.NewFetcher(protocol.FetcherConfig{
				IsSynced: func() bool { return true },
				ImportBlock: func(_ context.Context, origin p2p.NodeID, _ *nom.DetailedMomentum) error {
					got.culprit = origin
					return &protocol.SideChainRejected{OriginPeer: origin, Cause: cause}
				},
				DropPeer: func(id p2p.NodeID, _ p2p.DiscReason) { got.dropped = id; done <- got },
				OnRelayFailed: func(id p2p.NodeID, m *nom.Momentum, err error) {
					if m.Hash != makeHash(2) || !errors.Is(err, cause) {
						t.Errorf("OnRelayFailed(%s, %v)", m.Hash, err)
					}
					got.relay = id
					done <- got
				},
			})
			f.Start(context.Background())
			defer f.Stop()
			dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: 2, Hash: makeHash(2)}}
			enqueue, want := f.Enqueue, call{relay: peer}
			if requested {
				enqueue, want = f.EnqueueRequested, call{culprit: peer, dropped: peer}
			}
			if ok, err := enqueue(peer, dm); !ok || err != nil {
				t.Fatalf("enqueue = (%v, %v)", ok, err)
			}
			select {
			case c := <-done:
				if c != want {
					t.Fatalf("got %+v, want %+v", c, want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no verdict")
			}
		})
	}
}

// A peer that claims a head in its status answers for it.
func TestEmptyAnswerBelowKnownHeadIsStillPenalized(t *testing.T) {
	n := newRelayNet(t, 0, nil)
	claimed := n.extend(n.env.genesis, 3, 10)
	r := n.connectClaiming(t, claimed[2].Momentum)
	waitFor(t, "a peer without the head it claims to be dropped", func() bool { return !r.connected() })
	if !n.atTip(n.env.genesis) {
		t.Fatal("canonical head moved")
	}
}

// A node that missed a momentum must end at the tip, not one below it, although
// a relay is only known to hold the parent of what it passes on.
func TestCatchUpReachesTheRelayedMomentum(t *testing.T) {
	var ch []*nom.DetailedMomentum
	n := newRelayNet(t, 0, func(env *protoTestEnv) []*nom.DetailedMomentum {
		ch = buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 8, 10)
		return ch[:2]
	})
	r := n.connect(t, ch[:2]...)
	r.hold(ch[2:5]...)
	r.relay(t, ch[4]) // the node misses ch[2] and ch[3]
	waitFor(t, "catch-up to the relayed momentum", func() bool { return n.atTip(ch[4].Momentum) })

	// The relay holds the parents, but not the last momentum it passes on.
	r.hold(ch[5:7]...)
	r.relay(t, ch[7])
	waitFor(t, "catch-up to the relay's own head", func() bool { return n.atTip(ch[6].Momentum) })
	waitFor(t, "the session to end", func() bool { return n.pm.SyncInfo().State == protocol.SyncStateSyncDone })
	n.settle()
	n.requireKept(t, r)
	if !n.atTip(ch[6].Momentum) {
		t.Fatalf("height = %d, want %d", n.env.mp.Height(), ch[6].Momentum.Height)
	}
}

type hintingSyncPeer struct {
	*mockSyncPeer
	relayed protocol.RelayedMomentum
	onAsked func() bool // called when hashes are asked for; they are served if it returns true
}

func (p *hintingSyncPeer) HeadAndRelayed() (uint64, protocol.RelayedMomentum) {
	return p.headHeight, p.relayed
}
func (p *hintingSyncPeer) RequestHashesFromNumber(from, count uint64) error {
	if p.onAsked != nil && !p.onAsked() {
		return nil
	}
	return p.mockSyncPeer.RequestHashesFromNumber(from, count)
}

// A relayed momentum is worth a sync session only once the node is at the
// height the peer is known to hold and the Fetcher did not import it. It never
// counts as a height the node lags behind.
func TestSelectSyncPeerRelayedMomentum(t *testing.T) {
	const local = 5
	type hint struct {
		held, relayed uint64
		unimported    bool
	}
	for _, tc := range []struct {
		name     string
		peers    []hint
		wantPeer int // -1: none
		wantGoal uint64
		wantLag  bool
	}{
		{"with the Fetcher", []hint{{5, 6, false}}, -1, 0, false},
		{"not imported", []hint{{5, 6, true}}, 0, 6, false},
		{"already imported", []hint{{4, 5, true}}, -1, 0, false},
		{"not next to the known head", []hint{{5, 8, true}}, -1, 0, false},
		{"behind the known head", []hint{{7, 8, true}}, 0, 7, true},
		{"known holder first", []hint{{5, 6, true}, {6, 0, false}}, 1, 6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dl := protocol.NewDownloader(protocol.DownloaderConfig{
				CurrentHead: func() (types.Hash, uint64) { return makeHash(local), local },
			})
			for i, h := range tc.peers {
				dl.RegisterPeer(&hintingSyncPeer{
					mockSyncPeer: &mockSyncPeer{id: makeNodeID(uint64(i)), headHeight: h.held},
					relayed:      protocol.RelayedMomentum{Hash: makeHash(90), Height: h.relayed, Unimported: h.unimported},
				})
			}
			info := dl.SyncInfo()
			if lag := info.State == protocol.SyncStateSyncing; lag != tc.wantLag {
				t.Fatalf("SyncInfo = %+v, want lagging = %v", info, tc.wantLag)
			}
			p, goal, ok := dl.SelectSyncPeer()
			if ok != (tc.wantPeer >= 0) || goal != tc.wantGoal || (ok && p.ID() != makeNodeID(uint64(tc.wantPeer))) {
				t.Fatalf("SelectSyncPeer = (%v, %d, %v), want peer %d and goal %d", p, goal, ok, tc.wantPeer, tc.wantGoal)
			}
		})
	}
}

// A session for a relayed momentum holds production back once the relay
// delivered it, not while it is only asked for.
func TestNotReadyToProduceWhileImportingRelayedMomentum(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()
	dm := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 1, 10)[0]
	importing, proceed := make(chan struct{}), make(chan struct{})
	var height atomic.Uint64
	height.Store(1)
	dl := protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return env.genesis.Hash, height.Load() },
		ImportBatch: func(context.Context, protocol.BatchAttribution, []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			close(importing)
			<-proceed
			height.Store(2)
			return protocol.ReorgOutcome{Imported: 1, NewHeight: 2, NewHash: dm.Momentum.Hash}, nil
		},
		Clock: env.clock,
	})
	p := &hintingSyncPeer{
		mockSyncPeer: &mockSyncPeer{
			id: makeNodeID(3), headHeight: 1, dl: dl,
			hashesByNum:  map[uint64]types.Hash{2: dm.Momentum.Hash},
			blocksByHash: map[types.Hash]*nom.DetailedMomentum{dm.Momentum.Hash: dm},
		},
		relayed: protocol.RelayedMomentum{Hash: dm.Momentum.Hash, Height: 2, Unimported: true},
	}
	p.onAsked = func() bool {
		if info := dl.SyncInfo(); !dl.ReadyToProduce() || info.State != protocol.SyncStateSyncDone {
			t.Errorf("ready = %v, SyncInfo = %+v while asking", dl.ReadyToProduce(), info)
		}
		return true
	}
	dl.RegisterPeer(p)
	if !dl.ReadyToProduce() {
		t.Fatal("a relayed momentum alone holds production back")
	}
	done := make(chan error, 1)
	go func() { done <- dl.SynchroniseWith(context.Background(), p) }()
	receive(t, "the import", importing)
	if info := dl.SyncInfo(); dl.ReadyToProduce() || info.State != protocol.SyncStateSyncing || info.TargetHeight != 2 {
		t.Fatalf("ready = %v, SyncInfo = %+v during the import", dl.ReadyToProduce(), info)
	}
	close(proceed)
	if err := receive(t, "the session to end", done); err != nil {
		t.Fatalf("SynchroniseWith: %v", err)
	}
	if !dl.ReadyToProduce() {
		t.Fatal("not ready after the import")
	}
}

// A relay may deliver a valid child of the head that the Fetcher does not
// import. It will not send it again, so the node must ask for it.
func TestRelayedMomentumNotImportedIsAskedFor(t *testing.T) {
	setup := func(t *testing.T) (n *relayNet, r *relayNode, tip *nom.Momentum, child *nom.DetailedMomentum) {
		var ch []*nom.DetailedMomentum
		n = newRelayNet(t, 0, func(env *protoTestEnv) []*nom.DetailedMomentum {
			ch = buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 3, 10)
			return ch[:2]
		})
		return n, n.connect(t, ch[:2]...), ch[1].Momentum, ch[2]
	}
	t.Run("refused behind invalid ones", func(t *testing.T) {
		n, r, tip, child := setup(t)
		gate := &sealGate{reached: make(chan struct{}, 1), open: make(chan struct{})}
		defer close(gate.open)
		n.seal.gate.Store(gate)
		invalid := invalidChildren[1].make // of another producer
		r.relay(t, invalid(n, tip, 0))
		receive(t, "the first import", gate.reached) // the Fetcher is busy with this one
		r.relay(t, invalid(n, tip, 1))
		r.hold(child)
		r.relay(t, child) // refused: one child per peer is queued already
		n.waitPassing(t, "the valid child to import", func() bool { return n.atTip(child.Momentum) })
		n.requireKept(t, r)
	})

	for name, alter := range map[string]func(*nom.Momentum){
		"altered signature": func(m *nom.Momentum) { m.Signature[0] ^= 1 },
		"altered timestamp": func(m *nom.Momentum) { m.TimestampUnix += 600 },
	} {
		t.Run(name, func(t *testing.T) {
			n, r, _, child := setup(t)
			altered := &nom.DetailedMomentum{Momentum: child.Momentum.Copy(), AccountBlocks: child.AccountBlocks}
			alter(altered.Momentum)
			r.relay(t, altered)
			waitFor(t, "the relay to be asked", func() bool { return len(r.hashRequests()) > 0 })
			if n.env.mp.Height() != child.Momentum.Height-1 {
				t.Fatal("altered momentum imported")
			}
			r.hold(child)
			n.waitPassing(t, "the valid child to import", func() bool { return n.atTip(child.Momentum) })
			n.requireKept(t, r)
		})
	}
}

// On a losing fork, a relayed momentum one above the local head is reason to
// sync at once, and to give up quietly when the relay does not hold it.
func TestRelayedMomentumOnAnotherForkIsSynced(t *testing.T) {
	setup := func(t *testing.T) (n *relayNet, r *relayNode, local, winner []*nom.DetailedMomentum) {
		n = newRelayNet(t, 0, func(env *protoTestEnv) []*nom.DetailedMomentum {
			local = buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 3, 10)
			return local
		})
		winner = append(slices.Clone(local[:2]), n.extend(local[1].Momentum, 2, 11)...)
		return n, n.connect(t, winner[:3]...), local, winner
	}

	t.Run("held", func(t *testing.T) {
		n, r, _, winner := setup(t)
		r.hold(winner[3])
		r.relay(t, winner[3])
		waitFor(t, "reorg to the relayed fork", func() bool { return n.atTip(winner[3].Momentum) })
		n.requireKept(t, r)
	})

	t.Run("never held", func(t *testing.T) {
		n, r, local, winner := setup(t)
		r.relay(t, winner[3])
		waitFor(t, "the relay to be asked", func() bool { return len(r.hashRequests()) > 0 })
		time.Sleep(700 * time.Millisecond) // sync loop turns, but no protocol time
		if got := len(r.hashRequests()); got != 1 {
			t.Fatalf("relay asked %d times within RelayPendingBackoff, want 1", got)
		}
		if n.pm.Downloader().IsUnproductive(r.id) {
			t.Fatal("relay is passed over for what it is known to hold")
		}
		n.waitPassing(t, "the relay to be asked again", func() bool { return len(r.hashRequests()) > 1 })
		n.settle()
		n.requireKept(t, r)
		if !n.atTip(local[2].Momentum) {
			t.Fatal("canonical head moved")
		}
		if got := len(r.hashRequests()); got != protocol.MaxRelayMisses {
			t.Fatalf("relay asked %d times for a momentum it does not hold, want %d", got, protocol.MaxRelayMisses)
		}
		if st := n.pm.SyncInfo().State; st != protocol.SyncStateSyncDone {
			t.Fatalf("state = %v, want SyncDone", st)
		}
	})

	// An early momentum that arrives before the Fetcher gets to the relayed one
	// must not hide that the relayed one was not imported.
	t.Run("followed by an early one", func(t *testing.T) {
		n, r, local, winner := setup(t)
		r.hold(winner[3])
		gate := &sealGate{reached: make(chan struct{}, 1), open: make(chan struct{})}
		n.seal.gate.Store(gate)
		tip := local[2].Momentum
		n.connect(t, local...).relay(t, buildForkChain(t, makePKey(99), n.env.params.ChainIdentifier(), tip, 1, 10)[0])
		receive(t, "the first import", gate.reached) // the Fetcher is busy with this one
		early := n.extend(tip, 1, uint64(n.env.clock.Now().Unix())+20-tip.TimestampUnix)[0]
		r.relay(t, winner[3])
		r.relay(t, early)
		waitFor(t, "both to be queued", func() bool { return n.pm.Fetcher().QueuedLen() == 2 })
		close(gate.open)
		waitFor(t, "reorg to the relayed fork", func() bool { return n.atTip(winner[3].Momentum) })
		n.requireKept(t, r)
	})

	t.Run("held later", func(t *testing.T) {
		n, r, _, winner := setup(t)
		r.relay(t, winner[3])
		waitFor(t, "the relay to be asked", func() bool { return len(r.hashRequests()) > 0 })
		r.hold(winner[3])
		n.waitPassing(t, "reorg to the relayed fork", func() bool { return n.atTip(winner[3].Momentum) })
		n.requireKept(t, r)
	})
}

// Whether a timestamp is too far ahead depends on the local clock: no peer pays
// for it, whether it relayed the momentum or served it on request.
func TestFutureTimestampPenalizesNobody(t *testing.T) {
	n := newRelayNet(t, 0, nil)
	now := uint64(n.env.clock.Now().Unix())
	ahead := n.extend(n.env.genesis, 1, now+60-n.env.genesis.TimestampUnix)

	rm := n.pm.ReorgManager()
	server := makeNodeID(77)
	_, err := rm.ApplyBatch(context.Background(), server, ahead)
	if !errors.Is(err, vmerr.ErrMTimestampInTheFuture) || !errors.Is(err, protocol.ErrMomentumEarly) {
		t.Fatalf("ApplyBatch = %v, want ErrMTimestampInTheFuture marked ErrMomentumEarly", err)
	}
	if _, rejected := protocol.IsSideChainRejected(err); rejected || rm.Quarantine().IsQuarantined(server) || rm.Rejected().Contains(ahead[0].Momentum.Hash) {
		t.Fatalf("a clock-dependent verdict was held against the server or the hash: %v", err)
	}

	relay := n.connect(t)
	relay.relay(t, ahead[0])
	time.Sleep(600 * time.Millisecond) // sync loop turns
	if got := relay.hashRequests(); len(got) != 0 {
		t.Fatalf("relay was asked for hashes %v of a momentum that is only early", got)
	}

	r := n.connect(t, ahead...) // advertises the momentum, so it is synced
	waitFor(t, "the sync origin to be backed off", func() bool { return n.pm.Downloader().IsUnproductive(r.id) })
	n.requireKept(t, relay, r)
	asked := len(r.hashRequests())
	time.Sleep(600 * time.Millisecond)
	if got := len(r.hashRequests()); got != asked {
		t.Fatalf("origin asked again during its backoff (%d -> %d requests)", asked, got)
	}

	n.env.clock.Advance(61 * time.Second)
	waitFor(t, "the momentum to import once the clock caught up", func() bool { return n.atTip(ahead[0].Momentum) })
	n.requireKept(t, r)
}

// A future timestamp excuses only what the elected producer signed. Anything
// else is a forgery on any clock, and its server is penalized.
func TestForgedFutureTimestampIsPenalized(t *testing.T) {
	const genuine = "nothing forged"
	for name, forge := range map[string]func(dm *nom.DetailedMomentum){
		genuine:                     func(*nom.DetailedMomentum) {},
		"timestamp of another hash": func(dm *nom.DetailedMomentum) { dm.Momentum.TimestampUnix += 60 },
		"another producer": func(dm *nom.DetailedMomentum) {
			m := dm.Momentum
			other := makePKey(99)
			m.PublicKey, m.Signature = other.pub, ed25519.Sign(other.priv, m.Hash[:])
		},
		"no signature": func(dm *nom.DetailedMomentum) { dm.Momentum.Signature = nil },
		"short key":    func(dm *nom.DetailedMomentum) { dm.Momentum.PublicKey = []byte{1} },
		"own, tampered": func(dm *nom.DetailedMomentum) {
			dm.Momentum.Data = []byte("x")
			dm.Momentum.Hash = dm.Momentum.ComputeHash()
		},
		"price outside the hash": func(dm *nom.DetailedMomentum) { dm.Momentum.NextFusionPrice = 1 },
		"unlisted account block": func(dm *nom.DetailedMomentum) { dm.AccountBlocks = []*nom.AccountBlock{{Version: 1}} },
	} {
		for _, height := range []uint64{1, 2} { // the child of the head, the start of a side chain
			t.Run(fmt.Sprintf("%s at height %d", name, height), func(t *testing.T) {
				n := newRelayNet(t, 0, nil)
				if height == 2 {
					if _, err := n.pm.ReorgManager().ApplyBatch(context.Background(), p2p.NodeID{}, n.extend(n.env.genesis, 1, 10)); err != nil {
						t.Fatal(err)
					}
				}
				ahead := uint64(n.env.clock.Now().Unix()) + 60 - n.env.genesis.TimestampUnix
				forged := n.extend(n.env.genesis, 1, ahead)[0]
				forge(forged)
				batch := append([]*nom.DetailedMomentum{forged}, n.extend(forged.Momentum, 1, 10)...)
				forger := makeNodeID(78)
				_, err := n.pm.ReorgManager().ApplyBatch(context.Background(), forger, batch)
				_, rejected := protocol.IsSideChainRejected(err)
				quarantined := n.quarantined(&relayNode{id: forger})
				if want := name != genuine; rejected != want || quarantined != want || errors.Is(err, protocol.ErrMomentumEarly) == want {
					t.Fatalf("err = %v, quarantined = %v", err, quarantined)
				}
			})
		}
	}
}

// When the producer cannot be looked up, a future timestamp proves nothing about
// the momentum, and nobody pays for that either.
func TestFutureTimestampWithoutProducerLookup(t *testing.T) {
	n := newRelayNet(t, 0, nil)
	n.seal.down.Store(true)
	ahead := n.extend(n.env.genesis, 1, uint64(n.env.clock.Now().Unix())+60-n.env.genesis.TimestampUnix)
	server := makeNodeID(78)
	_, err := n.pm.ReorgManager().ApplyBatch(context.Background(), server, ahead)
	if !errors.Is(err, errSealDown) || errors.Is(err, protocol.ErrMomentumEarly) || n.quarantined(&relayNode{id: server}) {
		t.Fatalf("ApplyBatch = %v, quarantined = %v, want only errSealDown", err, n.quarantined(&relayNode{id: server}))
	}
}

// Nobody answers for a relayed momentum, so the work on its account blocks does
// not start before it is known that the elected producer signed it.
func TestRelayedMomentumIsCheckedBeforeItsBody(t *testing.T) {
	setup := func(t *testing.T) (n *relayNet, child func(producer pKey, timestamp uint64) *nom.DetailedMomentum, started *bool) {
		n = newRelayNet(t, 0, nil)
		started = new(bool)
		n.pm.ReorgManager().SetTestHookBeforeInsertLock(func() { *started = true }) // after the work outside the lock
		return n, func(producer pKey, timestamp uint64) *nom.DetailedMomentum {
			return buildForkChain(t, producer, n.env.params.ChainIdentifier(), n.env.genesis, 1, timestamp-n.env.genesis.TimestampUnix)[0]
		}, started
	}
	apply := func(n *relayNet, dm *nom.DetailedMomentum) error {
		_, err := n.pm.ReorgManager().ApplyBatch(context.Background(), p2p.NodeID{}, []*nom.DetailedMomentum{dm})
		return err
	}

	for _, tc := range []struct {
		name string
		make func(n *relayNet, child func(pKey, uint64) *nom.DetailedMomentum) *nom.DetailedMomentum
		want error // nil: any body-delivery error
	}{
		{"another producer", func(n *relayNet, child func(pKey, uint64) *nom.DetailedMomentum) *nom.DetailedMomentum {
			return child(makePKey(99), n.env.genesis.TimestampUnix+10)
		}, engine.ErrMProducerInvalid},
		{"before the parent", func(n *relayNet, child func(pKey, uint64) *nom.DetailedMomentum) *nom.DetailedMomentum {
			return child(n.env.producer, 1)
		}, vmerr.ErrMTimestampNotIncreasing},
		{"far ahead", func(n *relayNet, child func(pKey, uint64) *nom.DetailedMomentum) *nom.DetailedMomentum {
			n.seal.down.Store(true) // not to be asked
			return child(n.env.producer, uint64(n.env.clock.Now().Add(protocol.RelayedMaxAhead).Unix())+1)
		}, vmerr.ErrMTimestampInTheFuture},
		{"no producer lookup", func(n *relayNet, child func(pKey, uint64) *nom.DetailedMomentum) *nom.DetailedMomentum {
			n.seal.down.Store(true)
			return child(n.env.producer, n.env.genesis.TimestampUnix+10)
		}, errSealDown},
		{"unlisted account block", func(n *relayNet, child func(pKey, uint64) *nom.DetailedMomentum) *nom.DetailedMomentum {
			dm := child(n.env.producer, n.env.genesis.TimestampUnix+10)
			dm.AccountBlocks = []*nom.AccountBlock{{Version: 1}}
			return dm
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, child, started := setup(t)
			err := apply(n, tc.make(n, child))
			if tc.want == nil && !vmerr.IsBodyDeliveryError(err) || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("ApplyBatch = %v, want %v", err, tc.want)
			}
			if *started {
				t.Fatal("the import went on past the check")
			}
			if errors.Is(err, protocol.ErrMomentumEarly) {
				t.Fatalf("ApplyBatch = %v, marked as early", err)
			}
		})
	}

	t.Run("the head moves to its parent", func(t *testing.T) {
		n, child, _ := setup(t)
		rm := n.pm.ReorgManager()
		parent := child(n.env.producer, n.env.genesis.TimestampUnix+10)
		far := n.extend(parent.Momentum, 1, uint64(n.env.clock.Now().Add(protocol.RelayedMaxAhead).Unix())+1-parent.Momentum.TimestampUnix)[0]
		rm.SetTestHookBeforeInsertLock(func() {
			rm.SetTestHookBeforeInsertLock(nil)
			if err := apply(n, parent); err != nil {
				t.Errorf("import the parent: %v", err)
			}
		})
		// Only the check for relayed momentums rejects it outright.
		if err := apply(n, far); !errors.Is(err, vmerr.ErrMTimestampInTheFuture) || errors.Is(err, protocol.ErrMomentumEarly) {
			t.Fatalf("ApplyBatch = %v, want ErrMTimestampInTheFuture that is not marked as early", err)
		}
	})
}

// clockFunc is a clock that runs a function each time it is read.
type clockFunc func() time.Time

func (f clockFunc) Now() time.Time { return f() }

// The head may move while a relayed momentum is checked. The import then decides
// what the momentum is, as if the head had moved before.
func TestHeadMovesWhileRelayedMomentumIsChecked(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()
	child := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 1, 10)
	var rm *protocol.ReorgManager
	moved := false
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp, NomStore: env.nomStore, AccountPool: env.ap, MomentumVM: env.mvm, Params: env.params,
		SealVerifier: nopSealVerifier{},
		Clock: clockFunc(func() time.Time {
			if !moved {
				moved = true
				if _, err := rm.ApplyBatch(context.Background(), p2p.NodeID{}, child); err != nil {
					t.Errorf("import: %v", err)
				}
			}
			return env.clock.Now()
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rm.ApplyBatch(context.Background(), p2p.NodeID{}, child); !errors.Is(err, protocol.ErrBatchAlreadyCanonical) {
		t.Fatalf("ApplyBatch = %v, want ErrBatchAlreadyCanonical", err)
	}
}

// An unsolicited momentum must not cancel the fetch of an announced one with the
// same hash: it may be an altered copy. If it is announced while such a copy is
// being imported, it is fetched if and only if that import fails.
func TestUnsolicitedMomentumKeepsAnnouncedFetch(t *testing.T) {
	announcer, other := makeNodeID(1), makeNodeID(2)
	dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: 2, Hash: makeHash(2)}}
	for _, tc := range []struct {
		name      string
		importErr error
		wanted    bool
	}{
		{"failed import", errors.New("altered"), true},
		{"import", nil, false},
	} {
		for _, announcedFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, announced first=%v", tc.name, announcedFirst), func(t *testing.T) {
				importing, proceed := make(chan struct{}), make(chan struct{})
				failed, imported := make(chan struct{}, 1), make(chan struct{}, 1)
				asked := make(chan p2p.NodeID, 1)
				f := protocol.NewFetcher(protocol.FetcherConfig{
					IsSynced:      func() bool { return true },
					RequestBlocks: func(id p2p.NodeID, _ []types.Hash) error { asked <- id; return nil },
					ImportBlock: func(ctx context.Context, _ p2p.NodeID, _ *nom.DetailedMomentum) error {
						close(importing)
						select {
						case <-proceed:
						case <-ctx.Done():
						}
						return tc.importErr
					},
					OnRelayFailed: func(p2p.NodeID, *nom.Momentum, error) { failed <- struct{}{} },
					OnImported:    func(*nom.DetailedMomentum) { imported <- struct{}{} },
				})
				f.Start(context.Background())
				defer f.Stop()
				if announcedFirst {
					f.Notify(announcer, []types.Hash{dm.Momentum.Hash})
				}
				if ok, err := f.Enqueue(other, dm); !ok || err != nil {
					t.Fatalf("Enqueue = (%v, %v)", ok, err)
				}
				receive(t, "the import", importing)
				if !announcedFirst {
					if n := f.Notify(announcer, []types.Hash{dm.Momentum.Hash}); n != 0 {
						t.Fatalf("Notify during the import scheduled %d requests, want 0", n)
					}
					close(proceed)
				}
				if announcedFirst || tc.importErr != nil {
					if id := receive(t, "the request", asked); id != announcer {
						t.Fatalf("asked %s, want the announcer", id)
					}
				}
				if announcedFirst {
					close(proceed)
				}
				select {
				case <-failed:
				case <-imported:
				}
				requested, _ := f.Filter(announcer, []*nom.DetailedMomentum{dm}, nil)
				if got := len(requested) == 1; got != tc.wanted {
					t.Fatalf("announcer's reply wanted = %v, want %v", got, tc.wanted)
				}
				f.Stop()
				if len(asked) != 0 {
					t.Fatalf("asked %s as well", <-asked)
				}
			})
		}
	}
}

// The answer to a request is imported even if it arrives while an unsolicited
// copy is queued, unless that copy turns out to be good.
func TestRequestedMomentumIsQueuedBehindUnsolicitedCopy(t *testing.T) {
	relay, server := makeNodeID(1), makeNodeID(2)
	dm := &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: 2, Hash: makeHash(2)}}
	next := &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: 3, Hash: makeHash(3), PreviousHash: makeHash(9)}}
	for name, want := range map[string][]p2p.NodeID{
		"altered copy": {{}, server, server},
		"good copy":    {{}, server},
	} {
		t.Run(name, func(t *testing.T) {
			var imported atomic.Bool
			importing, proceed, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var got []p2p.NodeID // origins of the imports
			var f *protocol.Fetcher
			f = protocol.NewFetcher(protocol.FetcherConfig{
				IsSynced:    func() bool { return true },
				HasMomentum: func(h types.Hash) bool { return h == dm.Momentum.Hash && imported.Load() },
				ImportBlock: func(ctx context.Context, origin p2p.NodeID, m *nom.DetailedMomentum) error {
					got = append(got, origin)
					switch {
					case m == next:
						close(done)
					case len(got) > 1:
						if _, err := f.Enqueue(relay, dm); !errors.Is(err, protocol.ErrFetcherDuplicateBlock) {
							t.Errorf("copy of the momentum being imported: %v, want ErrFetcherDuplicateBlock", err)
						}
					default:
						close(importing)
						select {
						case <-proceed:
						case <-ctx.Done():
						}
						if name == "altered copy" {
							return errors.New("altered")
						}
						imported.Store(true)
					}
					return nil
				},
			})
			f.Start(context.Background())
			defer f.Stop()
			if ok, err := f.Enqueue(relay, dm); !ok || err != nil {
				t.Fatalf("Enqueue = (%v, %v)", ok, err)
			}
			receive(t, "the import", importing)
			if ok, err := f.EnqueueRequested(server, dm); !ok || err != nil {
				t.Fatalf("EnqueueRequested = (%v, %v)", ok, err)
			}
			for _, enqueue := range []func(p2p.NodeID, *nom.DetailedMomentum) (bool, error){f.Enqueue, f.EnqueueRequested} {
				if _, err := enqueue(relay, dm); !errors.Is(err, protocol.ErrFetcherDuplicateBlock) {
					t.Fatalf("third copy: %v, want ErrFetcherDuplicateBlock", err)
				}
			}
			if ok, err := f.EnqueueRequested(server, next); !ok || err != nil {
				t.Fatalf("EnqueueRequested = (%v, %v)", ok, err)
			}
			close(proceed)
			receive(t, "the last import", done)
			if !slices.Equal(got, want) {
				t.Fatalf("imports held against %v, want %v", got, want)
			}
		})
	}
}

func TestFetcherCapsUnsolicitedMomentumsPerPeer(t *testing.T) {
	f := protocol.NewFetcher(protocol.FetcherConfig{IsSynced: func() bool { return true }})
	child := func(i uint64) *nom.DetailedMomentum {
		return &nom.DetailedMomentum{Momentum: &nom.Momentum{Height: 2, Hash: makeHash(1000 + i), PreviousHash: makeHash(5000 + i)}}
	}
	for i := range uint64(protocol.FetcherMaxRelayedPerPeer) {
		if ok, err := f.Enqueue(makeNodeID(1), child(i)); !ok || err != nil {
			t.Fatalf("Enqueue %d = (%v, %v)", i, ok, err)
		}
	}
	if _, err := f.Enqueue(makeNodeID(1), child(100)); !errors.Is(err, protocol.ErrFetcherRelayCapPerPr) {
		t.Fatalf("Enqueue above the cap = %v, want ErrFetcherRelayCapPerPr", err)
	}
	if ok, err := f.EnqueueRequested(makeNodeID(1), child(100)); !ok || err != nil {
		t.Fatalf("EnqueueRequested = (%v, %v)", ok, err)
	}
	if ok, err := f.Enqueue(makeNodeID(2), child(101)); !ok || err != nil {
		t.Fatalf("Enqueue of another peer = (%v, %v)", ok, err)
	}
	f.Start(context.Background())
	defer f.Stop()
	waitFor(t, "the queue to empty", func() bool { return f.QueuedLen() == 0 })
	if ok, err := f.Enqueue(makeNodeID(1), child(102)); !ok || err != nil {
		t.Fatalf("Enqueue after the queue emptied = (%v, %v)", ok, err)
	}
}

// relayProbe runs a sync session with a peer for the momentum it relayed on top
// of a local chain of height 4.
type relayProbe struct {
	env    *protoTestEnv
	dl     *protocol.Downloader
	peer   *hintingSyncPeer
	height atomic.Uint64
	result chan error
}

func newRelayProbe(t *testing.T, mod func(p *relayProbe, cfg *protocol.DownloaderConfig)) *relayProbe {
	t.Helper()
	p := &relayProbe{env: newProtoTestEnv(t, nil), result: make(chan error, 1)}
	t.Cleanup(p.env.close)
	p.height.Store(4)
	ch := buildForkChain(t, p.env.producer, p.env.params.ChainIdentifier(), p.env.genesis, 4, 10)
	p.peer = &hintingSyncPeer{
		mockSyncPeer: &mockSyncPeer{
			id: makeNodeID(3), headHeight: 4,
			hashesByNum:  map[uint64]types.Hash{},
			blocksByHash: map[types.Hash]*nom.DetailedMomentum{},
		},
		relayed: protocol.RelayedMomentum{Hash: ch[3].Momentum.Hash, Height: 5, Unimported: true},
	}
	for _, dm := range ch {
		p.peer.hashesByNum[dm.Momentum.Height] = dm.Momentum.Hash
		p.peer.blocksByHash[dm.Momentum.Hash] = dm
	}
	cfg := protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) { return makeHash(4), p.height.Load() },
		Clock:       p.env.clock,
	}
	mod(p, &cfg)
	p.dl = protocol.NewDownloader(cfg)
	p.peer.dl = p.dl
	p.dl.RegisterPeer(p.peer)
	p.dl.RegisterPeer(&staticHeadSyncPeer{id: makeNodeID(4), height: 4})
	return p
}

func (p *relayProbe) start() {
	go func() { p.result <- p.dl.SynchroniseWith(context.Background(), p.peer) }()
}

// Once the relay delivered the momentum it passed on, the node knows it is on a
// losing fork, and stays syncing while it goes back for the rest of the other one.
func TestStaysSyncingDuringReorgToRelayedMomentum(t *testing.T) {
	var imports, asked atomic.Int64
	p := newRelayProbe(t, func(p *relayProbe, cfg *protocol.DownloaderConfig) {
		cfg.ImportBatch = func(_ context.Context, _ protocol.BatchAttribution, batch []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
			if imports.Add(1) == 1 {
				return protocol.ReorgOutcome{}, protocol.ErrBatchMisplaced
			}
			p.height.Store(5)
			return protocol.ReorgOutcome{Imported: len(batch), Reorged: true, NewHeight: 5}, nil
		}
		p.peer.onAsked = func() bool {
			syncing := p.dl.SyncInfo().State == protocol.SyncStateSyncing && !p.dl.ReadyToProduce()
			if first := asked.Add(1) == 1; syncing == first {
				t.Errorf("request %d: syncing = %v", asked.Load(), syncing)
			}
			return true
		}
	})
	p.start()
	if err := receive(t, "the session to end", p.result); err != nil {
		t.Fatalf("SynchroniseWith: %v", err)
	}
	if asked.Load() < 2 || imports.Load() < 2 {
		t.Fatalf("asked %d times, imported %d times: no reorg", asked.Load(), imports.Load())
	}
}

// A peer that is slow to answer, or does not answer, for a momentum it relayed
// must not keep the one sync session busy.
func TestSlowRelayDoesNotOccupySync(t *testing.T) {
	setup := func(t *testing.T) *relayProbe {
		asked := make(chan struct{})
		p := newRelayProbe(t, func(p *relayProbe, _ *protocol.DownloaderConfig) {
			p.peer.onAsked = func() bool { close(asked); return false }
		})
		p.start()
		receive(t, "the request", asked)
		return p
	}

	t.Run("late empty answer", func(t *testing.T) {
		p := setup(t)
		p.env.clock.Advance(4 * time.Second)
		p.dl.DeliverHashes(p.peer.id, nil)
		if err := receive(t, "the session to end", p.result); err != nil {
			t.Fatalf("SynchroniseWith: %v", err)
		}
		if off, _ := p.peer.isDisconnected(); off || p.dl.IsUnproductive(p.peer.id) {
			t.Fatalf("disconnected = %v, unproductive = %v", off, p.dl.IsUnproductive(p.peer.id))
		}
		p.env.clock.Advance(40 * time.Second)
		if _, _, ok := p.dl.SelectSyncPeer(); ok {
			t.Fatal("peer is asked again after ten times the time it took")
		}
		p.env.clock.Advance(2 * time.Second)
		if _, _, ok := p.dl.SelectSyncPeer(); !ok {
			t.Fatal("peer is not asked again")
		}
	})

	t.Run("no answer", func(t *testing.T) {
		p := setup(t)
		p.env.clock.Advance(protocol.HashTTL)
		if err := receive(t, "the session to end", p.result); !errors.Is(err, protocol.ErrSyncStalled) {
			t.Fatalf("SynchroniseWith = %v, want ErrSyncStalled", err)
		}
		if off, _ := p.peer.isDisconnected(); off || !p.dl.IsUnproductive(p.peer.id) {
			t.Fatalf("disconnected = %v, unproductive = %v, want only the backoff", off, p.dl.IsUnproductive(p.peer.id))
		}
	})
}

// The listed momentum may be imported from gossip while the answer is processed.
func TestRelayListingMomentumImportedMeanwhileIsKept(t *testing.T) {
	p := newRelayProbe(t, func(p *relayProbe, cfg *protocol.DownloaderConfig) {
		cfg.HasMomentum = func(types.Hash) bool { p.height.Store(5); return true }
	})
	p.start()
	if err := receive(t, "the session to end", p.result); err != nil {
		t.Fatalf("SynchroniseWith: %v", err)
	}
	if off, _ := p.peer.isDisconnected(); off {
		t.Fatal("peer dropped for listing a momentum that was just imported")
	}
}

// An early momentum passes its server over for a while, but never cuts a longer
// backoff short.
func TestEarlyMomentumBackoff(t *testing.T) {
	for _, unproductive := range []bool{false, true} {
		t.Run(fmt.Sprintf("unproductive=%v", unproductive), func(t *testing.T) {
			p := newRelayProbe(t, func(_ *relayProbe, cfg *protocol.DownloaderConfig) {
				cfg.ImportBatch = func(context.Context, protocol.BatchAttribution, []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
					return protocol.ReorgOutcome{}, protocol.ErrMomentumEarly
				}
			})
			if unproductive {
				p.dl.MarkUnproductive(p.peer.id)
			}
			p.start()
			if err := receive(t, "the session to end", p.result); !errors.Is(err, protocol.ErrMomentumEarly) {
				t.Fatalf("SynchroniseWith = %v, want ErrMomentumEarly", err)
			}
			if off, _ := p.peer.isDisconnected(); off || !p.dl.IsUnproductive(p.peer.id) {
				t.Fatalf("disconnected = %v, unproductive = %v", off, p.dl.IsUnproductive(p.peer.id))
			}
			p.env.clock.Advance(protocol.ImportDeferredCooldown)
			if got := p.dl.IsUnproductive(p.peer.id); got != unproductive {
				t.Fatalf("still passed over = %v, want %v", got, unproductive)
			}
		})
	}
}

func TestProtocolPeerSetRelayed(t *testing.T) {
	peer, rw, _, _, _ := newMemPipe(makeNodeID(1), makeNodeID(2))
	pp := protocol.NewProtocolPeer(peer, rw, nil)
	pp.SetHead(makeHash(5), 5)
	check := func(step string, headHash types.Hash, head, relayed uint64) {
		t.Helper()
		if h, ht := pp.Head(); h != headHash || ht != head {
			t.Fatalf("%s: Head = (%s, %d), want (%s, %d)", step, h, ht, headHash, head)
		}
		if held, r := pp.HeadAndRelayed(); held != head || r.Height != relayed {
			got := r.Height
			t.Fatalf("%s: Relayed height = %d, want %d", step, got, relayed)
		}
	}
	pp.SetRelayed(nil)
	pp.SetRelayed(&nom.Momentum{Height: 0, Hash: makeHash(9)})
	check("nil and height 0", makeHash(5), 5, 0)
	pp.SetRelayed(&nom.Momentum{Height: 6, Hash: makeHash(6), PreviousHash: makeHash(50)})
	check("child of the head", makeHash(5), 5, 6)
	pp.SetRelayed(&nom.Momentum{Height: 9, Hash: makeHash(9), PreviousHash: makeHash(8)})
	check("gap", makeHash(8), 8, 9)
	pp.SetRelayed(&nom.Momentum{Height: 3, Hash: makeHash(3), PreviousHash: makeHash(2)})
	check("older momentum", makeHash(8), 8, 9)
	unimported := func(step string, want bool) {
		t.Helper()
		if _, r := pp.HeadAndRelayed(); r.Unimported != want {
			t.Fatalf("%s: Unimported = %v, want %v", step, r.Unimported, want)
		}
	}
	pp.SetRelayedUnimported(8)
	unimported("another height failed", false)
	pp.SetRelayedUnimported(9)
	unimported("failed", true)
	pp.SetRelayed(&nom.Momentum{Height: 9, Hash: makeHash(99), PreviousHash: makeHash(8)})
	unimported("another one of the same height", true)
	pp.SetRelayed(&nom.Momentum{Height: 10, Hash: makeHash(10), PreviousHash: makeHash(9)})
	unimported("a higher one", false)
}
