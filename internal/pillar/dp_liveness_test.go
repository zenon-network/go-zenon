package pillar

import (
	"context"
	"encoding/binary"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

type pillarPipePeer struct {
	id        p2p.NodeID
	name      string
	remote    string
	inbound   bool
	closeOnce sync.Once
	onClose   func()
}

func (p *pillarPipePeer) ID() p2p.NodeID     { return p.id }
func (p *pillarPipePeer) Name() string       { return p.name }
func (p *pillarPipePeer) RemoteAddr() string { return p.remote }
func (p *pillarPipePeer) Inbound() bool      { return p.inbound }
func (p *pillarPipePeer) Legacy() bool       { return false }
func (p *pillarPipePeer) Disconnect(_ p2p.DiscReason) {
	p.closeOnce.Do(func() {
		if p.onClose != nil {
			p.onClose()
		}
	})
}

type pillarPipeRW struct {
	in     <-chan p2p.Msg
	out    chan<- p2p.Msg
	closed <-chan struct{}
}

func (rw *pillarPipeRW) ReadMsg() (p2p.Msg, error) {
	select {
	case m, ok := <-rw.in:
		if !ok {
			return p2p.Msg{}, io.EOF
		}
		return m, nil
	case <-rw.closed:
		return p2p.Msg{}, io.EOF
	}
}

func (rw *pillarPipeRW) WriteMsg(m p2p.Msg) error {
	select {
	case <-rw.closed:
		return io.ErrClosedPipe
	case rw.out <- m:
		return nil
	}
}

func makePillarNodeID(n uint64) p2p.NodeID {
	var id p2p.NodeID
	id[0] = 0xcc
	binary.BigEndian.PutUint64(id[56:64], n)
	return id
}

func newPillarMemPipe(idA, idB p2p.NodeID) (p2p.Peer, p2p.MsgReadWriter, p2p.Peer, p2p.MsgReadWriter, func()) {
	a2b := make(chan p2p.Msg, 64)
	b2a := make(chan p2p.Msg, 64)
	done := make(chan struct{})
	var once sync.Once
	closeAll := func() { once.Do(func() { close(done) }) }

	pA := &pillarPipePeer{id: idA, name: "rpc", remote: "127.0.0.1:35995", onClose: closeAll}
	pB := &pillarPipePeer{id: idB, name: "pillar", remote: "127.0.0.1:35996", inbound: true, onClose: closeAll}
	return pA, &pillarPipeRW{in: b2a, out: a2b, closed: done}, pB, &pillarPipeRW{in: a2b, out: b2a, closed: done}, closeAll
}

type dpNodeHarness struct {
	nomEng   storage.KVEngine
	nomStore *storage.VersionedStore
	cacheEng storage.KVEngine
	cc       *cache.ChainCache
	ap       *chain.AccountPool
	mp       *chain.MomentumPool
	sup      *supervisor.Supervisor
	mvm      *supervisor.MomentumVM
	pm       *protocol.ProtocolManager
	cs       *ContentSelector
	params   *common.ProtocolParams
	clock    *common.MockClock
	producer *wallet.KeyPair
	genesis  *nom.Momentum
}

func newDPNodeHarness(t *testing.T, producer *wallet.KeyPair, funded []*wallet.KeyPair, vars pow.PlasmaVariables) *dpNodeHarness {
	t.Helper()
	const genTs uint64 = 1_700_000_000
	sporkKP := testKeyPair(t, 2)
	params := common.AlphanetParams().WithGenesis(int64(genTs), sporkKP.Address)

	nomEng := storage.NewMemEngine()
	cacheEng := storage.NewMemEngine()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	ap := chain.NewAccountPool(nomStore)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    nomStore,
		ChainCache:  cc,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}

	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Registry:   supervisor.NewFullRegistry(params),
		Params:     params,
		ChainCache: cc,
	})
	mvm := supervisor.NewMomentumVM(sup)

	genPatch := storage.NewPatch()
	plasmaPref := chain.AccountStorePrefix(types.PlasmaContract)
	for _, k := range funded {
		pref := chain.AccountStorePrefix(k.Address)
		balKey := make([]byte, len(pref)+1+types.ZTSSize)
		copy(balKey, pref[:])
		balKey[len(pref)] = chain.PrefixAccountBalance
		copy(balKey[len(pref)+1:], types.ZnnTokenStandard[:])
		bal32 := common.FromUint64(1_000_000_000_000).ToBytes32()
		genPatch.Put(balKey, bal32[:])

		zKey := chain.NomZnnBalanceKey(k.Address)
		genPatch.Put(zKey[:], bal32[:])

		fusedKey := make([]byte, len(plasmaPref)+2+types.AddressSize)
		copy(fusedKey, plasmaPref[:])
		fusedKey[len(plasmaPref)] = chain.PrefixAccountContractStorage
		fusedKey[len(plasmaPref)+1] = 0x02
		copy(fusedKey[len(plasmaPref)+2:], k.Address[:])
		genPatch.Put(fusedKey, bal32[:])
	}

	sporkRaw, err := chain.SporkRecord{
		ID:                types.DynamicPlasmaSpork,
		Name:              "DynamicPlasma",
		Description:       "DP liveness test",
		Activated:         true,
		EnforcementHeight: 0,
	}.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI spork: %v", err)
	}
	sporkKey := chain.NomSporkKey(types.DynamicPlasmaSpork)
	genPatch.Put(sporkKey[:], sporkRaw)

	k03 := plasma.PlasmaVariablesKey()
	varKey := make([]byte, len(plasmaPref)+1+len(k03))
	copy(varKey, plasmaPref[:])
	varKey[len(plasmaPref)] = chain.PrefixAccountContractStorage
	copy(varKey[len(plasmaPref)+1:], k03[:])
	genPatch.Put(varKey, vars.EncodeABI())

	genMom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   genTs,
		ChangesHash:     genPatch.PatchHash(),
		PublicKey:       append([]byte(nil), producer.Public...),
	}
	genMom.Hash = genMom.ComputeHash()
	sig, err := producer.Sign(genMom.Hash[:])
	if err != nil {
		t.Fatalf("sign genesis: %v", err)
	}
	genMom.Signature = sig[:]

	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: genMom},
		Changes:  genPatch,
	}); err != nil {
		t.Fatalf("commit genesis: %v", err)
	}

	clk := common.NewMockClock(time.Unix(int64(genTs)+100_000, 0).UTC())
	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: mp,
		NomStore:     nomStore,
		AccountPool:  ap,
		Supervisor:   sup,
		MomentumVM:   mvm,
		Params:       params,
		Clock:        clk,
		MinPeers:     1,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}

	cs := NewContentSelector(ContentSelectorConfig{
		MomentumPool: mp,
		AccountPool:  ap,
		MomentumVM:   mvm,
		Params:       params,
	})

	return &dpNodeHarness{
		nomEng:   nomEng,
		nomStore: nomStore,
		cacheEng: cacheEng,
		cc:       cc,
		ap:       ap,
		mp:       mp,
		sup:      sup,
		mvm:      mvm,
		pm:       pm,
		cs:       cs,
		params:   params,
		clock:    clk,
		producer: producer,
		genesis:  genMom,
	}
}

func (n *dpNodeHarness) close() {
	n.pm.Stop()
	_ = n.mp.Close()
	_ = n.cacheEng.Close()
	_ = n.nomEng.Close()
}

func (n *dpNodeHarness) produceNext(t *testing.T) (*BuildResult, *nom.DetailedMomentum) {
	t.Helper()
	n.mp.AcquireInsert()
	prev, err := n.mp.Frontier()
	if err != nil || prev == nil {
		n.mp.ReleaseInsert()
		t.Fatalf("Frontier: (%v, %v)", prev, err)
	}
	res, err := n.cs.SelectAndBuildMomentum(context.Background(), BuildRequest{
		SlotStartTime: time.Unix(int64(prev.TimestampUnix+10), 0).UTC(),
		ProducerKey:   n.producer,
		NowUnix:       uint64(n.clock.Now().Unix()),
	})
	if err != nil {
		n.mp.ReleaseInsert()
		t.Fatalf("SelectAndBuildMomentum height %d: %v", prev.Height+1, err)
	}
	ev, err := n.mp.AddMomentumTransactionDeferred(res.Tx)
	n.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("AddMomentumTransactionDeferred height %d: %v", res.Tx.Detailed.Momentum.Height, err)
	}
	ev.Notify()
	return res, res.Tx.Detailed
}

func signHarnessSend(t *testing.T, chainID uint64, sender *wallet.KeyPair, to types.Address, prev, ma types.HashHeight, fused, amt uint64) *nom.AccountBlock {
	t.Helper()
	blk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      chainID,
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prev.Hash,
		Height:               prev.Height + 1,
		MomentumAcknowledged: ma,
		Address:              sender.Address,
		ToAddress:            to,
		Amount:               common.FromUint64(amt),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          fused,
		PublicKey:            append([]byte(nil), sender.Public...),
	}
	blk.Hash = blk.ComputeHash()
	sig, err := sender.Sign(blk.Hash[:])
	if err != nil {
		t.Fatalf("sign send: %v", err)
	}
	blk.Signature = sig[:]
	return blk
}

// TestTwoNodeContentSelectorDynamicPlasmaLiveness exercises the real Layer-8
// Pillar ContentSelector alongside Layer-7 ProtocolManager across BOTH the
// single-momentum rising-price boundary race (healed immediately via parent
// grace, strictly gated by ContentSelector SkipPrice while pF is elevated) AND
// the multi-momentum rising-price race (healed via bounded automatic re-gossip
// once pF drops back down).
func TestTwoNodeContentSelectorDynamicPlasmaLiveness(t *testing.T) {
	producer := testKeyPair(t, 1)
	alice := testKeyPair(t, 11)
	carol := testKeyPair(t, 12)
	bob := testKeyPair(t, 13)
	fillers := []*wallet.KeyPair{
		testKeyPair(t, 21), testKeyPair(t, 22), testKeyPair(t, 23), testKeyPair(t, 24), testKeyPair(t, 25),
	}
	funded := append([]*wallet.KeyPair{alice, carol, bob}, fillers...)

	vars := pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: 210_000,
		FusedPlasmaTarget:       21_000,
		PowPlasmaTarget:         21_000,
		MaxPriceChangePercent:   10,
		PriceChangeDenominator:  20,
	}

	rpcNode := newDPNodeHarness(t, producer, funded, vars)
	defer rpcNode.close()
	pillarNode := newDPNodeHarness(t, producer, funded, vars)
	defer pillarNode.close()

	ctx := context.Background()
	chainID := rpcNode.params.ChainIdentifier()

	// M2 (confirms Alice h=1 and Carol h=1) and M3 (pF: 1000 -> 1100).
	a1 := signHarnessSend(t, chainID, alice, bob.Address, types.ZeroHashHeight, pillarNode.genesis.Identifier(), 21_000, 1)
	c1 := signHarnessSend(t, chainID, carol, bob.Address, types.ZeroHashHeight, pillarNode.genesis.Identifier(), 21_000, 1)
	if err := pillarNode.pm.AdmitAccountBlock(ctx, a1); err != nil {
		t.Fatalf("admit a1: %v", err)
	}
	if err := pillarNode.pm.AdmitAccountBlock(ctx, c1); err != nil {
		t.Fatalf("admit c1: %v", err)
	}
	_, dm2 := pillarNode.produceNext(t)

	for _, f := range fillers {
		blk := signHarnessSend(t, chainID, f, bob.Address, types.ZeroHashHeight, dm2.Momentum.Identifier(), 21_000, 1)
		if err := pillarNode.pm.AdmitAccountBlock(ctx, blk); err != nil {
			t.Fatalf("admit M3 filler: %v", err)
		}
	}
	_, dm3 := pillarNode.produceNext(t)
	if dm3.Momentum.NextFusionPrice != 1100 {
		t.Fatalf("M3 pF = %d, want 1100", dm3.Momentum.NextFusionPrice)
	}
	if _, err := rpcNode.pm.ReorgManager().ApplyBatch(ctx, makePillarNodeID(1), []*nom.DetailedMomentum{dm2, dm3}); err != nil {
		t.Fatalf("sync M2..M3 to rpcNode: %v", err)
	}

	// Start both ProtocolManagers and wire them over a live "eth"/61 pipe.
	if err := rpcNode.pm.Start(ctx); err != nil {
		t.Fatalf("rpcNode.pm.Start: %v", err)
	}
	if err := pillarNode.pm.Start(ctx); err != nil {
		t.Fatalf("pillarNode.pm.Start: %v", err)
	}
	pA, rwA, pB, rwB, closePipe := newPillarMemPipe(makePillarNodeID(101), makePillarNodeID(102))
	connTG := common.NewTaskGroup(ctx)
	connTG.Go(func(_ context.Context) { _ = rpcNode.pm.HandlePeer(pB, rwA) })
	connTG.Go(func(_ context.Context) { _ = pillarNode.pm.HandlePeer(pA, rwB) })
	defer func() {
		closePipe()
		rpcNode.pm.Stop()
		pillarNode.pm.Stop()
		connTG.Stop()
	}()

	waitFor := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}
	waitFor("peer handshake", func() bool {
		return rpcNode.pm.PeerCount() == 1 && pillarNode.pm.PeerCount() == 1
	})

	// Pillar produces M4 (pF: 1100 -> 1210) BEFORE RPC receives M4.
	for _, f := range fillers {
		ms, rel := pillarNode.mp.GetFrontierMomentumStore()
		prevHH, _ := ms.GetAccountStore(f.Address).Identifier()
		rel()
		blk := signHarnessSend(t, chainID, f, bob.Address, prevHH, dm3.Momentum.Identifier(), 23_100, 1)
		if err := pillarNode.pm.AdmitAccountBlock(ctx, blk); err != nil {
			t.Fatalf("admit M4 filler: %v", err)
		}
	}
	_, dm4 := pillarNode.produceNext(t)
	if dm4.Momentum.NextFusionPrice != 1210 {
		t.Fatalf("M4 pF = %d, want 1210", dm4.Momentum.NextFusionPrice)
	}

	// Part A (1-momentum race): RPC (still at M3, pF=1100) admits & broadcasts Alice h=2 (F=23,100).
	// Pillar (at M4, pF=1210, parent M3 pF=1100) admits Alice h=2 via parent grace.
	a2 := signHarnessSend(t, chainID, alice, bob.Address, a1.Identifier(), dm3.Momentum.Identifier(), 23_100, 2)
	if err := rpcNode.pm.Mempool().DisseminateBlock(ctx, a2); err != nil {
		t.Fatalf("rpcNode DisseminateBlock(a2): %v", err)
	}
	waitFor("pillar admits a2 via parent grace", func() bool {
		return pillarNode.ap.HasUncommittedBlock(alice.Address, a2.Identifier())
	})

	// Pillar produces M5 (pF: 1210 -> 1331): real ContentSelector MUST strictly skip Alice with SkipPrice!
	for _, f := range fillers {
		ms, rel := pillarNode.mp.GetFrontierMomentumStore()
		prevHH, _ := ms.GetAccountStore(f.Address).Identifier()
		rel()
		blk := signHarnessSend(t, chainID, f, bob.Address, prevHH, dm4.Momentum.Identifier(), 25_410, 1)
		if err := pillarNode.pm.AdmitAccountBlock(ctx, blk); err != nil {
			t.Fatalf("admit M5 filler: %v", err)
		}
	}
	res5, dm5 := pillarNode.produceNext(t)
	if got := res5.Selection.SkippedAddresses[alice.Address]; got != SkipPrice {
		t.Fatalf("M5 ContentSelector skipped alice with %q, want %q", got, SkipPrice)
	}
	if dm5.Momentum.NextFusionPrice != 1331 {
		t.Fatalf("M5 pF = %d, want 1331", dm5.Momentum.NextFusionPrice)
	}

	// Part B (2-momentum race): RPC (still at M3, pF=1100!) admits & broadcasts Carol h=2, h=3 (F=23,100)
	// while Pillar is at M5 (pF=1331, parent M4 pF=1210): Pillar drops BOTH!
	c2 := signHarnessSend(t, chainID, carol, bob.Address, c1.Identifier(), dm3.Momentum.Identifier(), 23_100, 2)
	c3 := signHarnessSend(t, chainID, carol, bob.Address, c2.Identifier(), dm3.Momentum.Identifier(), 23_100, 3)
	if err := rpcNode.pm.Mempool().DisseminateBlock(ctx, c2); err != nil {
		t.Fatalf("rpcNode DisseminateBlock(c2): %v", err)
	}
	if err := rpcNode.pm.Mempool().DisseminateBlock(ctx, c3); err != nil {
		t.Fatalf("rpcNode DisseminateBlock(c3): %v", err)
	}
	// FIFO barrier on the same peer connection: send a Bob block priced at M4 (1210 -> F=25,410)
	// strictly AFTER c2 and c3. Once Pillar admits it via M4 parent grace while still at M5,
	// Pillar's read loop has deterministically already processed and rejected both c2 and c3!
	barrier := signHarnessSend(t, chainID, bob, alice.Address, types.ZeroHashHeight, dm3.Momentum.Identifier(), 25_410, 1)
	if err := rpcNode.pm.Mempool().DisseminateBlock(ctx, barrier); err != nil {
		t.Fatalf("rpcNode DisseminateBlock(barrier): %v", err)
	}
	waitFor("pillar processes FIFO barrier at M5 after c2 and c3", func() bool {
		return pillarNode.ap.HasUncommittedBlock(bob.Address, barrier.Identifier())
	})
	if pillarNode.ap.HasUncommittedBlocks(carol.Address) {
		t.Fatal("pillar unexpectedly admitted Carol's 1100-priced blocks at M5 (pF=1331, parent=1210)")
	}

	// Sync M4, M5 to RPC, then produce momentums stepping pF back down <= 1100.
	if _, err := rpcNode.pm.ReorgManager().ApplyBatch(ctx, makePillarNodeID(1), []*nom.DetailedMomentum{dm4, dm5}); err != nil {
		t.Fatalf("sync M4..M5: %v", err)
	}
	for step := 0; step < 8; step++ {
		fMom, fErr := pillarNode.mp.Frontier()
		if fErr != nil || fMom == nil {
			t.Fatalf("pillar frontier: (%v, %v)", fMom, fErr)
		}
		if fMom.NextFusionPrice <= 1100 {
			break
		}
		res, dm := pillarNode.produceNext(t)
		if got := res.Selection.SkippedAddresses[alice.Address]; got != SkipPrice {
			t.Fatalf("step %d ContentSelector skipped alice with %q, want %q", step, got, SkipPrice)
		}
		if _, err := rpcNode.pm.ReorgManager().ApplyBatch(ctx, makePillarNodeID(1), []*nom.DetailedMomentum{dm}); err != nil {
			t.Fatalf("sync step %d: %v", step, err)
		}
	}
	if fMom, _ := pillarNode.mp.Frontier(); fMom.NextFusionPrice > 1100 {
		t.Fatalf("pillar pF did not step down <= 1100: got %d", fMom.NextFusionPrice)
	}

	// RPC's automatic rebroadcaster MUST heal Carol [c2, c3] on Pillar once pF <= 1100!
	waitFor("pillar receives re-broadcast [c2, c3]", func() bool {
		return pillarNode.ap.HasUncommittedBlock(carol.Address, c2.Identifier()) &&
			pillarNode.ap.HasUncommittedBlock(carol.Address, c3.Identifier())
	})

	// Next Pillar momentum M10 via real ContentSelector MUST confirm Alice h=2 AND Carol h=2, h=3!
	_, dm10 := pillarNode.produceNext(t)
	if _, err := rpcNode.pm.ReorgManager().ApplyBatch(ctx, makePillarNodeID(1), []*nom.DetailedMomentum{dm10}); err != nil {
		t.Fatalf("sync M10: %v", err)
	}

	checkHeight := func(label string, n *dpNodeHarness, addr types.Address, want uint64) {
		t.Helper()
		ms, rel := n.mp.GetFrontierMomentumStore()
		hh, err := ms.GetAccountStore(addr).Identifier()
		rel()
		if err != nil || hh.Height != want {
			t.Fatalf("%s committed height = (%d, %v), want %d", label, hh.Height, err, want)
		}
		if n.ap.HasUncommittedBlocks(addr) {
			t.Fatalf("%s still has uncommitted blocks after confirmation", label)
		}
	}
	checkHeight("pillar/alice", pillarNode, alice.Address, 2)
	checkHeight("rpc/alice", rpcNode, alice.Address, 2)
	checkHeight("pillar/carol", pillarNode, carol.Address, 3)
	checkHeight("rpc/carol", rpcNode, carol.Address, 3)
}
