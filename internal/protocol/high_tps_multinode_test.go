package protocol_test

import (
	"context"
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
)

func appendEmptyDPMomentum(t *testing.T, env *protoTestEnv, vars pow.PlasmaVariables) {
	t.Helper()
	env.mp.AcquireInsert()
	defer env.mp.ReleaseInsert()
	ms, rel := env.mp.GetFrontierMomentumStore()
	prev, err := ms.FrontierHeader()
	if err != nil || prev == nil {
		rel()
		t.Fatalf("FrontierHeader: (%v, %v)", prev, err)
	}
	pF, pW := pow.ActivePrices(prev.Version, prev.NextFusionPrice, prev.NextWorkPrice)
	cand := &nom.Momentum{
		Version:         env.params.Config().MomentumVersionV2,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    prev.Hash,
		Height:          prev.Height + 1,
		TimestampUnix:   prev.TimestampUnix + 10,
		NextFusionPrice: pow.NextResourcePrice(pF, 0, vars.FusedPlasmaTarget, vars),
		NextWorkPrice:   pow.NextResourcePrice(pW, 0, vars.PowPlasmaTarget, vars),
	}
	tx, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand}, supervisor.ApplyMomentumOptions{
		NowUnix:          cand.TimestampUnix,
		BuildChangesHash: true,
	})
	rel()
	if err != nil {
		t.Fatalf("ApplyMomentum empty V2: %v", err)
	}
	tx.Detailed.Momentum.Hash = tx.Detailed.Momentum.ComputeHash()
	if err := env.mp.AddMomentumTransaction(tx); err != nil {
		t.Fatalf("AddMomentumTransaction empty V2: %v", err)
	}
}

func makeUniquePKeys(n int, seedBase byte) []pKey {
	keys := make([]pKey, n)
	for i := 0; i < n; i++ {
		var b [32]byte
		b[0] = seedBase
		b[1] = byte(i >> 8)
		b[2] = byte(i)
		b[31] = 0x7a
		keys[i] = makePKeyFromSeed(b)
	}
	return keys
}

func makePKeyFromSeed(seed [32]byte) pKey {
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv.Public().(ed25519.PublicKey)
	return pKey{pub: pub, priv: priv, addr: types.PubKeyToAddress(pub)}
}

func TestHighTPS_MultiNodeCoalescedGossipInboundPreverify(t *testing.T) {
	const (
		numAccounts   = 100
		blocksPerAcct = 12 // 1,200 blocks total (120 TPS for a 10s momentum)
		totalBlocks   = numAccounts * blocksPerAcct
	)
	vars, ok := pow.PlasmaVariablesForProfile(pow.PlasmaProfileFlat)
	if !ok {
		t.Fatal("missing flat plasma profile")
	}

	senders := makeUniquePKeys(numAccounts, 0x41)
	bob := makePKey(0xFE)
	funded := append(append([]pKey(nil), senders...), bob)

	envA := newProtoTestEnvWith(t, funded, protoTestEnvOptions{
		extraGenesis: withGenesisDPAndVars(t, vars),
	})
	defer envA.close()
	envB := newProtoTestEnvWith(t, funded, protoTestEnvOptions{
		extraGenesis: withGenesisDPAndVars(t, vars),
	})
	defer envB.close()

	pmA := newDPLivenessPM(t, envA)
	pmB := newDPLivenessPM(t, envB)

	// Advance both nodes to height 2 (DynamicPlasmaSpork active, V2 prices = 1000).
	dm2, _ := produceDPMomentumFromPool(t, envB, vars)
	importDMsToEnv(t, pmA, dm2)
	ma2 := dm2.Momentum.Identifier()

	ctx := context.Background()
	if err := pmA.Start(ctx); err != nil {
		t.Fatalf("pmA.Start: %v", err)
	}
	if err := pmB.Start(ctx); err != nil {
		t.Fatalf("pmB.Start: %v", err)
	}
	pA, rwA, pB, rwB, closePipe := newMemPipe(makeNodeID(9201), makeNodeID(9202))
	connTG := common.NewTaskGroup(ctx)
	connTG.Go(func(_ context.Context) { _ = pmA.HandlePeer(pB, rwA) })
	connTG.Go(func(_ context.Context) { _ = pmB.HandlePeer(pA, rwB) })
	defer func() {
		closePipe()
		pmA.Stop()
		pmB.Stop()
		connTG.Stop()
	}()

	waitCondition(t, 3*time.Second, "A<->B handshake", func() bool {
		return pmA.PeerCount() == 1 && pmB.PeerCount() == 1
	})

	// Submit 1,200 signed account blocks across 100 accounts on Node A and
	// propagate via outbound coalesced TxMsg frames -> Node B's parallel
	// handleTxMsg pre-verification and admission path.
	start := time.Now()
	prevs := make([]types.HashHeight, numAccounts)
	for step := 0; step < blocksPerAcct; step++ {
		for i := 0; i < numAccounts; i++ {
			blk := buildSignedUserSendAt(t, envA, senders[i], bob.addr, prevs[i], ma2, pow.AccountBlockBasePlasma, 1)
			prevs[i] = blk.Identifier()
			if err := pmA.AdmitAccountBlock(ctx, blk); err != nil {
				t.Fatalf("Node A admit acct=%d step=%d: %v", i, step, err)
			}
			pmA.BroadcastTxs([]*nom.AccountBlock{blk})
		}
	}

	waitCondition(t, 15*time.Second, "Node B admits all 1,200 coalesced gossiped blocks", func() bool {
		return envB.ap.UncommittedBlockCount() == totalBlocks
	})
	gossipDur := time.Since(start)

	if pmA.PeerCount() != 1 || pmB.PeerCount() != 1 {
		t.Fatalf("peers disconnected during 1,200-block gossip: A=%d B=%d", pmA.PeerCount(), pmB.PeerCount())
	}

	// Node B produces M3 containing all 1,200 gossiped blocks with 0 drops.
	dm3, _ := produceDPMomentumFromPool(t, envB, vars)
	if got := len(dm3.Momentum.Content); got != totalBlocks {
		t.Fatalf("Node B M3 Content = %d, want %d", got, totalBlocks)
	}
	t.Logf("Multi-node 1,200-block coalesced gossip + parallel inbound preverify + M3 build: gossip=%s", gossipDur.Round(time.Millisecond))
}

func TestHighTPS_RebroadcastScalesWithMaxBasePlasmaInMomentum(t *testing.T) {
	// With MaxBasePlasmaInMomentum = 25,200,000 (6x default 4,200,000),
	// rebroadcastPassLimits scales MaxRebroadcastBlocksPerPass (64 * 6 = 384)
	// and chunks outbound rebroadcasts into <= 64-block TxMsg frames.
	const (
		numAccounts   = 50
		blocksPerAcct = 10                                       // 500 eligible uncommitted blocks
		wantScaled    = protocol.MaxRebroadcastBlocksPerPass * 6 // 384
	)
	vars, ok := pow.PlasmaVariablesForProfile(pow.PlasmaProfileFlat)
	if !ok {
		t.Fatal("missing flat plasma profile")
	}

	senders := makeUniquePKeys(numAccounts, 0x62)
	bob := makePKey(0xFD)
	funded := append(append([]pKey(nil), senders...), bob)

	env := newProtoTestEnvWith(t, funded, protoTestEnvOptions{
		extraGenesis: withGenesisDPAndVars(t, vars),
	})
	defer env.close()
	pm := newDPLivenessPM(t, env)

	// Advance to M2 (DP active, pF=1000).
	dm2, _ := produceDPMomentumFromPool(t, env, vars)
	ma2 := dm2.Momentum.Identifier()

	// Admit 500 user sends at M2.
	for i := 0; i < numAccounts; i++ {
		var prev types.HashHeight
		for step := 0; step < blocksPerAcct; step++ {
			blk := buildSignedUserSendAt(t, env, senders[i], bob.addr, prev, ma2, pow.AccountBlockBasePlasma, 1)
			prev = blk.Identifier()
			if err := pm.AdmitAccountBlock(context.Background(), blk); err != nil {
				t.Fatalf("admit acct=%d step=%d: %v", i, step, err)
			}
		}
	}

	// Advance 2 empty V2 momentums (M3, M4) so blocks meet RebroadcastMinPendingMomentums=2.
	appendEmptyDPMomentum(t, env, vars)
	appendEmptyDPMomentum(t, env, vars)

	// Attach one recording peer to capture rebroadcast TxMsg frames.
	rw := newGatedPeerRW(64, false)
	peer := &mockBurstPeer{id: makeNodeID(9301), onClose: rw.close}
	ctx := context.Background()
	if err := pm.Start(ctx); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	defer pm.Stop()

	curFrontier := frontierOf(t, env)
	headHash, headH := curFrontier.Hash, curFrontier.Height
	genHash := dm2.Momentum.PreviousHash
	peerTG := common.NewTaskGroup(ctx)
	statusRW := &statusThenGateRW{
		statusPayload: protocol.EncodeStatusMsg(protocol.StatusData{
			ProtocolVersion: uint32(protocol.ProtocolVersion),
			NetworkID:       uint32(env.params.ChainIdentifier()),
			TD:              headH,
			CurrentBlock:    headHash,
			GenesisBlock:    genHash,
		}),
		gated: rw,
	}
	peerTG.Go(func(_ context.Context) { _ = pm.HandlePeer(peer, statusRW) })
	defer func() {
		rw.close()
		pm.Stop()
		peerTG.Stop()
	}()
	waitCondition(t, 3*time.Second, "peer connected", func() bool {
		return pm.PeerCount() == 1
	})

	// Drain initial StatusMsg frame.
	select {
	case <-rw.frames:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StatusMsg")
	}

	sent := pm.RebroadcastEligibleTxs()
	if sent != wantScaled {
		t.Fatalf("RebroadcastEligibleTxs() = %d blocks, want %d (6x scaled for 25.2M MaxBasePlasmaInMomentum)", sent, wantScaled)
	}

	// Collect all emitted TxMsg chunks and verify every chunk respects <= 64 blocks
	// and total delivered blocks == wantScaled.
	gotBlocks := 0
	txFrames := 0
	deadline := time.After(3 * time.Second)
	for gotBlocks < wantScaled {
		select {
		case msg := <-rw.frames:
			if msg.Code != protocol.TxMsg {
				continue
			}
			blks, err := protocol.DecodeTxMsg(msg.Payload)
			if err != nil {
				t.Fatalf("DecodeTxMsg: %v", err)
			}
			if len(blks) == 0 || len(blks) > protocol.TxBroadcastMaxBatchBlocks {
				t.Fatalf("rebroadcast TxMsg frame had %d blocks, want 1..%d", len(blks), protocol.TxBroadcastMaxBatchBlocks)
			}
			gotBlocks += len(blks)
			txFrames++
		case <-deadline:
			t.Fatalf("timed out collecting rebroadcast frames: got %d/%d blocks in %d frames", gotBlocks, wantScaled, txFrames)
		}
	}
	if txFrames != wantScaled/protocol.TxBroadcastMaxBatchBlocks {
		t.Fatalf("rebroadcast TxMsg frame count = %d, want %d", txFrames, wantScaled/protocol.TxBroadcastMaxBatchBlocks)
	}
}

// TestHighTPS_RebroadcastPartialChunkDeliveryOnlyChargesDeliveredHeads verifies L3:
// when a paused peer's soft queue headroom admits chunk 0 (64 blocks) and
// rejects subsequent chunks in a multi-chunk high-TPS rebroadcast pass,
// RebroadcastEligibleTxs reports only the delivered blocks and charges attempt
// budgets strictly on the delivered chunk's heads (leaving undelivered heads at
// 0 attempts for the next pass).
func TestHighTPS_RebroadcastPartialChunkDeliveryOnlyChargesDeliveredHeads(t *testing.T) {
	vars, ok := pow.PlasmaVariablesForProfile(pow.PlasmaProfileFlat)
	if !ok {
		t.Fatal("missing flat profile")
	}

	const (
		numAccounts   = 16
		blocksPerAcct = 8 // 128 blocks total -> 2 chunks of 64 blocks each
	)
	senders := makeUniquePKeys(numAccounts, 0x72)
	bob := makePKey(0xFE)
	allKeys := append(append([]pKey(nil), senders...), bob)

	env := newProtoTestEnvWith(t, allKeys, protoTestEnvOptions{
		extraGenesis: withGenesisDPAndVars(t, vars),
	})
	defer env.close()
	pm := newDPLivenessPM(t, env)

	dm2, _ := produceDPMomentumFromPool(t, env, vars)
	ma2 := dm2.Momentum.Identifier()

	for i := 0; i < numAccounts; i++ {
		prev := types.ZeroHashHeight
		for step := 0; step < blocksPerAcct; step++ {
			blk := buildSignedUserSendAt(t, env, senders[i], bob.addr, prev, ma2, pow.AccountBlockBasePlasma, 1)
			prev = blk.Identifier()
			if err := pm.AdmitAccountBlock(context.Background(), blk); err != nil {
				t.Fatalf("admit acct=%d step=%d: %v", i, step, err)
			}
		}
	}
	appendEmptyDPMomentum(t, env, vars)
	appendEmptyDPMomentum(t, env, vars)

	// Attach a paused peer and pre-fill its broadcast queue so exactly 1 more
	// message fits under the 50% soft headroom cap (BroadcastQueueMaxMsgs/2 = 512):
	// chunk 0 succeeds (message #512), chunk 1 fails headroom check!
	rw := newGatedPeerRW(1024, true)
	peer := &mockBurstPeer{id: makeNodeID(9302), onClose: rw.close}
	ctx := context.Background()
	if err := pm.Start(ctx); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	defer pm.Stop()

	curFrontier := frontierOf(t, env)
	peerTG := common.NewTaskGroup(ctx)
	statusRW := &statusThenGateRW{
		statusPayload: protocol.EncodeStatusMsg(protocol.StatusData{
			ProtocolVersion: uint32(protocol.ProtocolVersion),
			NetworkID:       uint32(env.params.ChainIdentifier()),
			TD:              curFrontier.Height,
			CurrentBlock:    curFrontier.Hash,
			GenesisBlock:    dm2.Momentum.PreviousHash,
		}),
		gated: rw,
	}
	peerTG.Go(func(_ context.Context) { _ = pm.HandlePeer(peer, statusRW) })
	defer func() {
		rw.close()
		pm.Stop()
		peerTG.Stop()
	}()
	waitCondition(t, 3*time.Second, "peer connected", func() bool {
		return pm.PeerCount() == 1
	})
	<-rw.frames // drain StatusMsg

	// Pre-fill peer queue via single-block RebroadcastTxs calls up to 511 queued
	// messages (soft limit = 512, so exactly 1 chunk of our 2-chunk pass fits).
	// Wait briefly for the first message to block in WriteMsg on the paused peer,
	// so the queue itself holds softMsgs - 1 = 511 items.
	softLimit := protocol.BroadcastQueueMaxMsgs / 2
	dummyFill := makeDummyTxBlock(7000)
	if pm.RebroadcastTxs([]*nom.AccountBlock{dummyFill}) != 1 {
		t.Fatal("initial dummy fill failed")
	}
	// Give runWriter a moment to pop that first message and park on gated.WriteMsg.
	time.Sleep(25 * time.Millisecond)
	for i := 0; i < softLimit-1; i++ {
		blk := makeDummyTxBlock(7001 + i)
		if pm.RebroadcastTxs([]*nom.AccountBlock{blk}) != 1 {
			t.Fatalf("queue pre-fill stalled early at %d/%d", i, softLimit-1)
		}
	}

	sent := pm.RebroadcastEligibleTxs()
	if sent != protocol.TxBroadcastMaxBatchBlocks {
		t.Fatalf("partial-delivery RebroadcastEligibleTxs() = %d blocks, want %d (only chunk 0 delivered)", sent, protocol.TxBroadcastMaxBatchBlocks)
	}

	// Count heads charged an attempt vs left at 0 attempts: exactly half (8 accounts)
	// should have RebroadcastAttempts == 1 and the remaining 8 MUST stay at 0.
	charged, uncharged := 0, 0
	for i := 0; i < numAccounts; i++ {
		peek, ok := env.ap.PeekUncommittedUserHead(senders[i].addr)
		if !ok {
			t.Fatalf("missing head for sender %d", i)
		}
		switch peek.RebroadcastAttempts {
		case 1:
			charged++
		case 0:
			uncharged++
		default:
			t.Fatalf("sender %d unexpected RebroadcastAttempts = %d", i, peek.RebroadcastAttempts)
		}
	}
	if charged != 8 || uncharged != 8 {
		t.Fatalf("head attempt attribution: charged=%d uncharged=%d, want 8 and 8", charged, uncharged)
	}
}

// TestPreDPRebroadcastEmitsSingleBlockFrames verifies H1 on the rebroadcast
// path: while DynamicPlasmaSpork is inactive at the frontier (pre-DP mainnet),
// RebroadcastTxs emits strictly 1 block per TxMsg frame so legacy go-zenon
// peers never abort trailing blocks in a shared rebroadcast frame.
func TestPreDPRebroadcastEmitsSingleBlockFrames(t *testing.T) {
	env := newProtoTestEnv(t, nil) // pre-DP
	defer env.close()

	pm := newDPLivenessPM(t, env)
	rw := newGatedPeerRW(64, false)
	peer := &mockBurstPeer{id: makeNodeID(9305), onClose: rw.close}
	ctx := context.Background()
	if err := pm.Start(ctx); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	defer pm.Stop()

	peerTG := common.NewTaskGroup(ctx)
	statusRW := &statusThenGateRW{
		statusPayload: protocol.EncodeStatusMsg(protocol.StatusData{
			ProtocolVersion: uint32(protocol.ProtocolVersion),
			NetworkID:       uint32(env.params.ChainIdentifier()),
			TD:              1,
			CurrentBlock:    env.genesis.Hash,
			GenesisBlock:    env.genesis.Hash,
		}),
		gated: rw,
	}
	peerTG.Go(func(_ context.Context) { _ = pm.HandlePeer(peer, statusRW) })
	defer func() {
		rw.close()
		pm.Stop()
		peerTG.Stop()
	}()
	waitCondition(t, 3*time.Second, "peer connected", func() bool {
		return pm.PeerCount() == 1
	})
	<-rw.frames // drain StatusMsg

	blks := make([]*nom.AccountBlock, 6)
	for i := range blks {
		blks[i] = makeDummyTxBlock(8800 + i)
	}
	if sent := pm.RebroadcastTxs(blks); sent != 1 {
		t.Fatalf("RebroadcastTxs pre-DP = %d peers, want 1", sent)
	}
	for i := 0; i < len(blks); i++ {
		select {
		case msg := <-rw.frames:
			if msg.Code != protocol.TxMsg {
				t.Fatalf("frame %d code = %#x, want TxMsg", i, msg.Code)
			}
			dec, err := protocol.DecodeTxMsg(msg.Payload)
			if err != nil {
				t.Fatalf("DecodeTxMsg: %v", err)
			}
			if len(dec) != 1 || dec[0].Hash != blks[i].Hash {
				t.Fatalf("pre-DP rebroadcast frame %d = %d blocks, want 1 block (%s)", i, len(dec), blks[i].Hash)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for pre-DP rebroadcast frame %d/%d", i, len(blks))
		}
	}
}

type statusThenGateRW struct {
	statusPayload []byte
	statusRead    bool
	gated         *gatedPeerRW
}

func (r *statusThenGateRW) ReadMsg() (p2p.Msg, error) {
	if !r.statusRead {
		r.statusRead = true
		return p2p.Msg{
			Code:    protocol.StatusMsg,
			Size:    uint32(len(r.statusPayload)),
			Payload: r.statusPayload,
		}, nil
	}
	return r.gated.ReadMsg()
}

func (r *statusThenGateRW) WriteMsg(m p2p.Msg) error {
	return r.gated.WriteMsg(m)
}
