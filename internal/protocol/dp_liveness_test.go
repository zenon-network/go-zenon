package protocol_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
)

// withGenesisDPAndVars enables DynamicPlasmaSpork from height 0 and stores
// custom PlasmaVariables (low FusedPlasmaTarget = 21,000 so a few user sends
// cleanly drive real MomentumVM NextFusionPrice step-ups: 1000 -> 1100 -> 1210 -> 1331).
func withGenesisDPAndVars(t *testing.T, vars pow.PlasmaVariables) func(*storage.Patch) {
	t.Helper()
	if err := vars.Validate(); err != nil {
		t.Fatalf("invalid PlasmaVariables: %v", err)
	}
	dpPatch := withGenesisDynamicPlasma(t)
	plasmaPref := chain.AccountStorePrefix(types.PlasmaContract)
	k03 := plasma.PlasmaVariablesKey()
	varKey := make([]byte, len(plasmaPref)+1+len(k03))
	copy(varKey, plasmaPref[:])
	varKey[len(plasmaPref)] = chain.PrefixAccountContractStorage
	copy(varKey[len(plasmaPref)+1:], k03[:])
	encoded := vars.EncodeABI()

	return func(p *storage.Patch) {
		dpPatch(p)
		p.Put(varKey, encoded)
	}
}

func testDPVars() pow.PlasmaVariables {
	return pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: 210_000,
		FusedPlasmaTarget:       21_000,
		PowPlasmaTarget:         21_000,
		MaxPriceChangePercent:   10,
		PriceChangeDenominator:  20,
	}
}

func newDPLivenessPM(t *testing.T, env *protoTestEnv) *protocol.ProtocolManager {
	t.Helper()
	pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		HotCache:     env.hotCache,
		AccountPool:  env.ap,
		Supervisor:   env.sup,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,
		MinPeers:     1,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewProtocolManager: %v", err)
	}
	return pm
}

func buildSignedUserSendAt(
	t *testing.T,
	env *protoTestEnv,
	sender pKey,
	to types.Address,
	prev types.HashHeight,
	ma types.HashHeight,
	fusedPlasma uint64,
	amount uint64,
) *nom.AccountBlock {
	t.Helper()
	return signPUserBlock(t, sender, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prev.Hash,
		Height:               prev.Height + 1,
		MomentumAcknowledged: ma,
		Address:              sender.addr,
		ToAddress:            to,
		Amount:               common.FromUint64(amount),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          fusedPlasma,
	})
}

// produceDPMomentumFromPool mirrors ContentSelector's exact Dynamic Plasma
// ValidPrice gate and NextResourcePrice update at L7 (without importing L8
// internal/pillar), returning the committed DetailedMomentum and skipped addresses.
func produceDPMomentumFromPool(t *testing.T, env *protoTestEnv, vars pow.PlasmaVariables) (*nom.DetailedMomentum, map[types.Address]bool) {
	t.Helper()
	env.mp.AcquireInsert()
	ms, rel := env.mp.GetFrontierMomentumStore()
	prev, err := ms.Frontier()
	if err != nil || prev == nil {
		rel()
		env.mp.ReleaseInsert()
		t.Fatalf("frontier: (%v, %v)", prev, err)
	}

	isDP := prev.Height > 1 && ms.IsSporkActive(types.DynamicPlasmaSpork)
	pF, pW := pow.ActivePrices(prev.Version, prev.NextFusionPrice, prev.NextWorkPrice)

	skippedPrice := make(map[types.Address]bool)
	var selected []*nom.AccountBlock
	var usedFused, usedWork uint64

	for _, addr := range env.ap.GetAllUncommittedUserAddresses() {
		blocks := env.ap.GetUncommittedAccountBlocksByAddress(addr)
		for _, blk := range blocks {
			base := blk.BasePlasma
			if base == 0 {
				base = pow.AccountBlockBasePlasma
			}
			if isDP && !pow.ValidPrice(blk.FusedPlasma, blk.Difficulty, base, pF, pW, true) {
				skippedPrice[addr] = true
				break
			}
			selected = append(selected, blk)
			if isDP {
				bf, bw := pow.ComputeBasePlasma(false, blk.FusedPlasma, blk.Difficulty, base, pF, pW, true)
				usedFused += bf
				usedWork += bw
			}
		}
	}

	slices.SortStableFunc(selected, func(a, b *nom.AccountBlock) int {
		return a.Header().Cmp(b.Header())
	})
	content := make(nom.MomentumContent, len(selected))
	for i, b := range selected {
		content[i] = b.Header()
	}

	version := env.params.Config().MomentumVersionV1
	var nextF, nextW uint64
	if isDP {
		version = env.params.Config().MomentumVersionV2
		nextF = pow.NextResourcePrice(pF, usedFused, vars.FusedPlasmaTarget, vars)
		nextW = pow.NextResourcePrice(pW, usedWork, vars.PowPlasmaTarget, vars)
	}

	cand := &nom.Momentum{
		Version:         version,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    prev.Hash,
		Height:          prev.Height + 1,
		TimestampUnix:   prev.TimestampUnix + 10,
		Content:         content,
		NextFusionPrice: nextF,
		NextWorkPrice:   nextW,
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	tx, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{
		Momentum:      cand,
		AccountBlocks: selected,
	}, supervisor.ApplyMomentumOptions{
		NowUnix:          uint64(env.clock.Now().Unix()),
		BuildChangesHash: true,
		StoreLoader:      env.mp.GetMomentumStoreAt,
	})
	rel()
	if err != nil {
		env.mp.ReleaseInsert()
		t.Fatalf("ApplyMomentum height %d: %v", cand.Height, err)
	}
	m := tx.Detailed.Momentum
	m.Hash = m.ComputeHash()
	m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])

	ev, err := env.mp.AddMomentumTransactionDeferred(tx)
	env.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("AddMomentumTransactionDeferred height %d: %v", m.Height, err)
	}
	ev.Notify()
	return tx.Detailed, skippedPrice
}

func importDMsToEnv(t *testing.T, pm *protocol.ProtocolManager, dms ...*nom.DetailedMomentum) {
	t.Helper()
	outcome, err := pm.ReorgManager().ApplyBatch(context.Background(), makeNodeID(9999), dms)
	if err != nil {
		t.Fatalf("ApplyBatch: %v (outcome=%+v)", err, outcome)
	}
}

func waitCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func frontierOf(t *testing.T, env *protoTestEnv) *nom.Momentum {
	t.Helper()
	m, err := env.mp.Frontier()
	if err != nil || m == nil {
		t.Fatalf("Frontier: (%v, %v)", m, err)
	}
	return m
}

func committedAccountHeight(t *testing.T, env *protoTestEnv, addr types.Address) uint64 {
	t.Helper()
	ms, rel := env.mp.GetFrontierMomentumStore()
	defer rel()
	hh, err := ms.GetAccountStore(addr).Identifier()
	if err != nil {
		t.Fatalf("GetAccountStore(%s).Identifier: %v", addr, err)
	}
	return hh.Height
}

// TestDynamicPlasmaSingleMomentumBoundaryRace reproduces the exact single-momentum
// rising-price boundary race observed on testnet.zenon.info:
//   - Node A (RPC) is at M3 (pF = 1100); Node B (Pillar) has just produced M4 (pF = 1210, parent M3 pF = 1100).
//   - Node A admits & broadcasts Alice's 1.0x block h=2 (F=23,100) and chained h=3 (F=23,100).
//   - Node B admits both via 1-step parent-momentum gossip grace (while Node B's
//     local RPC path strictly rejects 1100-priced blocks at frontier 1210, and
//     gossip rejects blocks underpriced against both 1210 and 1100).
//   - Momentum selection STILL strictly enforces ValidPrice (skipping at
//     pF=1210 and pF=1149), then confirms h=2 and h=3 once pF drops <= 1100.
func TestDynamicPlasmaSingleMomentumBoundaryRace(t *testing.T) {
	alice := makePKey(201)
	bob := makePKey(202)
	fillers := []pKey{makePKey(203), makePKey(204), makePKey(205), makePKey(206), makePKey(207)}
	funded := append([]pKey{alice, bob}, fillers...)

	vars := testDPVars()
	envA := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDPAndVars(t, vars)})
	defer envA.close()
	envB := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDPAndVars(t, vars)})
	defer envB.close()

	pmA := newDPLivenessPM(t, envA)
	pmB := newDPLivenessPM(t, envB)

	// Build M2 (V1, height 2, confirms Alice h=1) and M3 (V2, height 3, pF: 1000 -> 1100) on Node B,
	// and sync both to Node A so both nodes start synchronized at M3 (pF = 1100).
	a1 := buildSignedUserSendAt(t, envB, alice, bob.addr, types.ZeroHashHeight, envB.genesis.Identifier(), 21_000, 1)
	if err := pmB.AdmitAccountBlock(context.Background(), a1); err != nil {
		t.Fatalf("admit a1: %v", err)
	}
	dm2, _ := produceDPMomentumFromPool(t, envB, vars)
	if dm2.Momentum.Height != 2 || committedAccountHeight(t, envB, alice.addr) != 1 {
		t.Fatalf("M2 failed to confirm Alice h=1: h=%d aliceH=%d", dm2.Momentum.Height, committedAccountHeight(t, envB, alice.addr))
	}

	// Fill M3 with 5 filler sends (usedFused = 105,000 > target 21,000 -> +10%: NextFusionPrice = 1100).
	for _, f := range fillers {
		blk := buildSignedUserSendAt(t, envB, f, bob.addr, types.ZeroHashHeight, dm2.Momentum.Identifier(), 21_000, 1)
		if err := pmB.AdmitAccountBlock(context.Background(), blk); err != nil {
			t.Fatalf("admit M3 filler: %v", err)
		}
	}
	dm3, _ := produceDPMomentumFromPool(t, envB, vars)
	if dm3.Momentum.NextFusionPrice != 1100 {
		t.Fatalf("M3 NextFusionPrice = %d, want 1100", dm3.Momentum.NextFusionPrice)
	}
	importDMsToEnv(t, pmA, dm2, dm3)
	if frontierOf(t, envA).Hash != dm3.Momentum.Hash || frontierOf(t, envA).NextFusionPrice != 1100 {
		t.Fatalf("Node A not synced to M3 (pF=1100)")
	}

	// Start ProtocolManagers and connect A <-> B over real "eth"/61 wire pipe.
	ctx := context.Background()
	if err := pmA.Start(ctx); err != nil {
		t.Fatalf("pmA.Start: %v", err)
	}
	if err := pmB.Start(ctx); err != nil {
		t.Fatalf("pmB.Start: %v", err)
	}
	pA, rwA, pB, rwB, closePipe := newMemPipe(makeNodeID(8101), makeNodeID(8102))
	connTG := common.NewTaskGroup(ctx)
	connTG.Go(func(_ context.Context) { _ = pmA.HandlePeer(pB, rwA) })
	connTG.Go(func(_ context.Context) { _ = pmB.HandlePeer(pA, rwB) })
	defer func() {
		closePipe()
		pmA.Stop()
		pmB.Stop()
		connTG.Stop()
	}()
	waitCondition(t, 3*time.Second, "A and B peer handshake", func() bool {
		return pmA.PeerCount() == 1 && pmB.PeerCount() == 1
	})

	// Pillar B advances locally to M4 (pF: 1100 -> 1210) BEFORE Node A receives M4!
	for _, f := range fillers {
		msB, relB := envB.mp.GetFrontierMomentumStore()
		prevHH, _ := msB.GetAccountStore(f.addr).Identifier()
		relB()
		blk := buildSignedUserSendAt(t, envB, f, bob.addr, prevHH, dm3.Momentum.Identifier(), 23_100, 1)
		if err := pmB.AdmitAccountBlock(context.Background(), blk); err != nil {
			t.Fatalf("admit M4 filler: %v", err)
		}
	}
	dm4, _ := produceDPMomentumFromPool(t, envB, vars)
	if dm4.Momentum.Height != 4 || dm4.Momentum.NextFusionPrice != 1210 {
		t.Fatalf("M4 = (h=%d, pF=%d), want (4, 1210)", dm4.Momentum.Height, dm4.Momentum.NextFusionPrice)
	}
	if frontierOf(t, envA).Height != 3 || frontierOf(t, envB).Height != 4 {
		t.Fatalf("heights = (A:%d, B:%d), want (3, 4)", frontierOf(t, envA).Height, frontierOf(t, envB).Height)
	}

	// Local RPC submission on Node B (at M4, pF=1210) MUST strictly reject an 1100-priced block.
	a2 := buildSignedUserSendAt(t, envA, alice, bob.addr, a1.Identifier(), dm3.Momentum.Identifier(), 23_100, 2)
	if err := pmB.AdmitAccountBlock(ctx, a2); !errors.Is(err, pow.ErrBlockPriceTooSmall) {
		t.Fatalf("Node B local RPC AdmitAccountBlock(1100-priced at pF=1210) err = %v, want pow.ErrBlockPriceTooSmall", err)
	}

	// Gossip of a block underpriced against BOTH M4 (1210) and parent M3 (1100) MUST still be rejected on Node B.
	badUnderBoth := buildSignedUserSendAt(t, envA, bob, alice.addr, types.ZeroHashHeight, dm3.Momentum.Identifier(), 23_099, 1)
	pmA.BroadcastTxs([]*nom.AccountBlock{badUnderBoth})
	time.Sleep(80 * time.Millisecond)
	if envB.ap.HasUncommittedBlocks(bob.addr) {
		t.Fatal("Node B admitted gossip block underpriced against both frontier (1210) and parent (1100)")
	}

	// Now the boundary race: Node A (still at M3, pF=1100) admits & gossips Alice h=2 (F=23,100)
	// and chained h=3 (F=23,100) while Node B is already at M4 (pF=1210, parent M3 pF=1100).
	if err := pmA.Mempool().DisseminateBlock(ctx, a2); err != nil {
		t.Fatalf("Node A DisseminateBlock(a2): %v", err)
	}
	a3 := buildSignedUserSendAt(t, envA, alice, bob.addr, a2.Identifier(), dm3.Momentum.Identifier(), 23_100, 3)
	if err := pmA.Mempool().DisseminateBlock(ctx, a3); err != nil {
		t.Fatalf("Node A DisseminateBlock(a3): %v", err)
	}

	// Node B MUST admit BOTH a2 and a3 via 1-step parent-momentum grace!
	waitCondition(t, 3*time.Second, "Node B admits a2 and a3 via parent grace", func() bool {
		return envB.ap.HasUncommittedBlock(alice.addr, a2.Identifier()) &&
			envB.ap.HasUncommittedBlock(alice.addr, a3.Identifier())
	})

	// Momentum selection on Node B at M4 (pF=1210) MUST STILL strictly enforce ValidPrice!
	dm5, skipped5 := produceDPMomentumFromPool(t, envB, vars)
	if !skipped5[alice.addr] || committedAccountHeight(t, envB, alice.addr) != 1 {
		t.Fatalf("M5 failed to skip underpriced Alice block: skipped=%v aliceH=%d", skipped5[alice.addr], committedAccountHeight(t, envB, alice.addr))
	}
	if dm5.Momentum.NextFusionPrice != 1149 {
		t.Fatalf("M5 NextFusionPrice = %d, want 1149", dm5.Momentum.NextFusionPrice)
	}

	// M6 at pF=1149: still skipped; empty momentum steps pF down 1149 -> 1091 (<= 1100!).
	dm6, skipped6 := produceDPMomentumFromPool(t, envB, vars)
	if !skipped6[alice.addr] || dm6.Momentum.NextFusionPrice != 1091 {
		t.Fatalf("M6: skipped=%v pF=%d, want true, 1091", skipped6[alice.addr], dm6.Momentum.NextFusionPrice)
	}

	// M7 at pF=1091 (<= 1100): BOTH a2 (h=2) and a3 (h=3) confirm cleanly!
	dm7, _ := produceDPMomentumFromPool(t, envB, vars)
	if committedAccountHeight(t, envB, alice.addr) != 3 {
		t.Fatalf("M7 alice committed height = %d, want 3 (a2 and a3 confirmed)", committedAccountHeight(t, envB, alice.addr))
	}

	// Sync M4..M7 to Node A -> Node A's AccountPool clears Alice completely.
	importDMsToEnv(t, pmA, dm4, dm5, dm6, dm7)
	if envA.ap.HasUncommittedBlocks(alice.addr) {
		t.Fatalf("Node A still holds uncommitted blocks for Alice after M7 sync")
	}
	if committedAccountHeight(t, envA, alice.addr) != 3 {
		t.Fatalf("Node A alice committed height = %d, want 3", committedAccountHeight(t, envA, alice.addr))
	}
}

// TestDynamicPlasmaMultiMomentumRaceRebroadcastRecovery reproduces the severe
// multi-momentum race where Node B is 2 momentums ahead (beyond 1-step parent grace):
//   - Node A is at M3 (pF = 1100); Node B is already at M5 (pF = 1331, parent M4 pF = 1210).
//   - Node A admits & broadcasts Alice's 1.0x h=2 (F=23,100), plus chained h=3, h=4.
//   - Node B rejects & drops h=2 (ErrBlockPriceTooSmall against both 1331 and 1210)
//     and drops h=3, h=4 (ErrAccountBlockGap); Node A's KnownTxs marks them sent!
//   - Node A catches up to M4, M5 (still underpriced), then Node B produces empty
//     momentums stepping pF back down: 1331 -> 1264 -> 1200 -> 1140 -> 1083 <= 1100.
//   - As soon as M9 (pF = 1083) commits on Node A, Node A's automatic rebroadcaster
//     wakes up, bypasses stale KnownTxs, re-broadcasts [h=2, h=3, h=4], Node B
//     admits ALL THREE, and M10 confirms h=2, h=3, h=4 without wedging!
func TestDynamicPlasmaMultiMomentumRaceRebroadcastRecovery(t *testing.T) {
	alice := makePKey(211)
	bob := makePKey(212)
	fillers := []pKey{makePKey(213), makePKey(214), makePKey(215), makePKey(216), makePKey(217)}
	funded := append([]pKey{alice, bob}, fillers...)

	vars := testDPVars()
	envA := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDPAndVars(t, vars)})
	defer envA.close()
	envB := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDPAndVars(t, vars)})
	defer envB.close()

	beforeG := runtime.NumGoroutine()

	pmA := newDPLivenessPM(t, envA)
	pmB := newDPLivenessPM(t, envB)

	// M2 (confirm Alice h=1) and M3 (pF -> 1100) shared by A and B.
	a1 := buildSignedUserSendAt(t, envB, alice, bob.addr, types.ZeroHashHeight, envB.genesis.Identifier(), 21_000, 1)
	if err := pmB.AdmitAccountBlock(context.Background(), a1); err != nil {
		t.Fatalf("admit a1: %v", err)
	}
	dm2, _ := produceDPMomentumFromPool(t, envB, vars)
	for _, f := range fillers {
		blk := buildSignedUserSendAt(t, envB, f, bob.addr, types.ZeroHashHeight, dm2.Momentum.Identifier(), 21_000, 1)
		if err := pmB.AdmitAccountBlock(context.Background(), blk); err != nil {
			t.Fatalf("admit M3 filler: %v", err)
		}
	}
	dm3, _ := produceDPMomentumFromPool(t, envB, vars)
	if dm3.Momentum.NextFusionPrice != 1100 {
		t.Fatalf("M3 pF = %d, want 1100", dm3.Momentum.NextFusionPrice)
	}
	importDMsToEnv(t, pmA, dm2, dm3)

	// Start both managers and connect A <-> B over real "eth"/61 wire pipe.
	ctx := context.Background()
	if err := pmA.Start(ctx); err != nil {
		t.Fatalf("pmA.Start: %v", err)
	}
	if err := pmB.Start(ctx); err != nil {
		t.Fatalf("pmB.Start: %v", err)
	}
	pA, rwA, pB, rwB, closePipe := newMemPipe(makeNodeID(8201), makeNodeID(8202))
	connTG := common.NewTaskGroup(ctx)
	connTG.Go(func(_ context.Context) { _ = pmA.HandlePeer(pB, rwA) })
	connTG.Go(func(_ context.Context) { _ = pmB.HandlePeer(pA, rwB) })
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			closePipe()
			pmA.Stop()
			pmB.Stop()
			connTG.Stop()
		})
	}
	defer cleanup()
	waitCondition(t, 3*time.Second, "A and B peer handshake", func() bool {
		return pmA.PeerCount() == 1 && pmB.PeerCount() == 1
	})

	// Node B advances TWO momentums ahead: M4 (pF: 1100 -> 1210) and M5 (pF: 1210 -> 1331)!
	admitFillers := func(ma types.HashHeight, fused uint64) {
		for _, f := range fillers {
			msB, relB := envB.mp.GetFrontierMomentumStore()
			prevHH, _ := msB.GetAccountStore(f.addr).Identifier()
			relB()
			blk := buildSignedUserSendAt(t, envB, f, bob.addr, prevHH, ma, fused, 1)
			if err := pmB.AdmitAccountBlock(ctx, blk); err != nil {
				t.Fatalf("admit filler at fused=%d: %v", fused, err)
			}
		}
	}
	admitFillers(dm3.Momentum.Identifier(), 23_100)
	dm4, _ := produceDPMomentumFromPool(t, envB, vars)
	admitFillers(dm4.Momentum.Identifier(), 25_410)
	dm5, _ := produceDPMomentumFromPool(t, envB, vars)
	if dm4.Momentum.NextFusionPrice != 1210 || dm5.Momentum.NextFusionPrice != 1331 {
		t.Fatalf("pF climb = (%d, %d), want (1210, 1331)", dm4.Momentum.NextFusionPrice, dm5.Momentum.NextFusionPrice)
	}

	// Node A (still at M3, pF=1100) admits & gossips Alice h=2, h=3, h=4 (all 1.0x at 1100 -> F=23,100).
	a2 := buildSignedUserSendAt(t, envA, alice, bob.addr, a1.Identifier(), dm3.Momentum.Identifier(), 23_100, 2)
	a3 := buildSignedUserSendAt(t, envA, alice, bob.addr, a2.Identifier(), dm3.Momentum.Identifier(), 23_100, 3)
	a4 := buildSignedUserSendAt(t, envA, alice, bob.addr, a3.Identifier(), dm3.Momentum.Identifier(), 23_100, 4)
	for _, blk := range []*nom.AccountBlock{a2, a3, a4} {
		if err := pmA.Mempool().DisseminateBlock(ctx, blk); err != nil {
			t.Fatalf("Node A DisseminateBlock h=%d: %v", blk.Height, err)
		}
	}

	// Give the initial TxMsg time to reach Node B and be rejected/dropped (23,100 < parent 1210 < frontier 1331).
	time.Sleep(100 * time.Millisecond)
	if envB.ap.HasUncommittedBlocks(alice.addr) {
		t.Fatal("Node B unexpectedly admitted 1100-priced blocks while at M5 (pF=1331, parent=1210)")
	}
	if got := len(envA.ap.GetUncommittedAccountBlocksByAddress(alice.addr)); got != 3 {
		t.Fatalf("Node A uncommitted count = %d, want 3", got)
	}

	// Deliver M4 (1210) and M5 (1331) to Node A: Alice's blocks remain underpriced,
	// so Node A must NOT prematurely heal Node B while pF > 1100.
	importDMsToEnv(t, pmA, dm4, dm5)
	time.Sleep(60 * time.Millisecond)
	if envB.ap.HasUncommittedBlocks(alice.addr) {
		t.Fatal("Node B unexpectedly received blocks while pF=1331 > 1100")
	}

	// Node B produces empty momentums stepping pF back down:
	// M6: 1331 -> 1264, M7: 1264 -> 1200, M8: 1200 -> 1140, M9: 1140 -> 1083 (<= 1100!).
	for step := 0; step < 4; step++ {
		dm, _ := produceDPMomentumFromPool(t, envB, vars)
		importDMsToEnv(t, pmA, dm)
	}
	if gotPF := frontierOf(t, envA).NextFusionPrice; gotPF > 1100 {
		t.Fatalf("after 4 empty momentums Node A pF = %d, want <= 1100", gotPF)
	}

	// Node A's automatic rebroadcaster MUST wake on M9's price drop, bypass stale
	// KnownTxs, and re-broadcast [a2, a3, a4] so Node B admits ALL THREE!
	waitCondition(t, 5*time.Second, "Node B admits re-broadcast [a2, a3, a4]", func() bool {
		return envB.ap.HasUncommittedBlock(alice.addr, a2.Identifier()) &&
			envB.ap.HasUncommittedBlock(alice.addr, a3.Identifier()) &&
			envB.ap.HasUncommittedBlock(alice.addr, a4.Identifier())
	})

	// Next momentum M10 MUST confirm ALL THREE (h=2, 3, 4)!
	dm10, _ := produceDPMomentumFromPool(t, envB, vars)
	if committedAccountHeight(t, envB, alice.addr) != 4 {
		t.Fatalf("M10 alice committed height = %d, want 4", committedAccountHeight(t, envB, alice.addr))
	}

	// Sync M10 back to Node A -> Node A's AccountPool clears Alice completely!
	importDMsToEnv(t, pmA, dm10)
	if envA.ap.HasUncommittedBlocks(alice.addr) {
		t.Fatalf("Node A still has uncommitted Alice blocks after M10 confirmation")
	}
	if committedAccountHeight(t, envA, alice.addr) != 4 {
		t.Fatalf("Node A alice committed height = %d, want 4", committedAccountHeight(t, envA, alice.addr))
	}

	// Clean teardown & zero-goroutine-leak verification.
	cleanup()

	runtime.Gosched()
	time.Sleep(40 * time.Millisecond)
	if afterG := runtime.NumGoroutine(); afterG > beforeG+2 {
		t.Fatalf("goroutine leak after Stop(): before=%d after=%d", beforeG, afterG)
	}
}

// TestPeriodicRebroadcastHealsMissedPeerWithoutPriceDrop verifies that even when
// prices stay constant at MinResourcePrice (1000) and a peer connects AFTER initial
// broadcast (so no price drop ever occurs), periodic cadence re-broadcast delivers
// the stuck head once it has been pending >= RebroadcastMinPendingMomentums.
func TestPeriodicRebroadcastHealsMissedPeerWithoutPriceDrop(t *testing.T) {
	alice := makePKey(221)
	bob := makePKey(222)
	funded := []pKey{alice, bob}

	vars := pow.DefaultPlasmaVariables()
	envA := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
	defer envA.close()
	envB := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
	defer envB.close()

	pmA := newDPLivenessPM(t, envA)
	pmB := newDPLivenessPM(t, envB)

	// Advance both to M3 (V2, pF=1000 constant).
	dm2, _ := produceDPMomentumFromPool(t, envB, vars)
	dm3, _ := produceDPMomentumFromPool(t, envB, vars)
	importDMsToEnv(t, pmA, dm2, dm3)

	ctx := context.Background()
	if err := pmA.Start(ctx); err != nil {
		t.Fatalf("pmA.Start: %v", err)
	}
	if err := pmB.Start(ctx); err != nil {
		t.Fatalf("pmB.Start: %v", err)
	}

	// Admit a1 on Node A BEFORE Node B connects (0 peers -> initial broadcast reaches nobody).
	a1 := buildSignedUserSendAt(t, envA, alice, bob.addr, types.ZeroHashHeight, dm3.Momentum.Identifier(), 21_000, 1)
	if err := pmA.Mempool().DisseminateBlock(ctx, a1); err != nil {
		t.Fatalf("Node A DisseminateBlock(a1): %v", err)
	}

	// Connect A <-> B now.
	pA, rwA, pB, rwB, closePipe := newMemPipe(makeNodeID(8301), makeNodeID(8302))
	connTG := common.NewTaskGroup(ctx)
	connTG.Go(func(_ context.Context) { _ = pmA.HandlePeer(pB, rwA) })
	connTG.Go(func(_ context.Context) { _ = pmB.HandlePeer(pA, rwB) })
	defer func() {
		closePipe()
		pmA.Stop()
		pmB.Stop()
		connTG.Stop()
	}()
	waitCondition(t, 3*time.Second, "A and B peer handshake", func() bool {
		return pmA.PeerCount() == 1 && pmB.PeerCount() == 1
	})

	// Commit M4 (age = 4-3 = 1 < RebroadcastMinPendingMomentums=2, no price drop):
	// Node A must NOT re-broadcast yet.
	dm4, _ := produceDPMomentumFromPool(t, envB, vars)
	importDMsToEnv(t, pmA, dm4)
	time.Sleep(80 * time.Millisecond)
	if envB.ap.HasUncommittedBlocks(alice.addr) {
		t.Fatal("Node A re-broadcast prematurely after only 1 pending momentum with no price drop")
	}

	// Commit M5 (age = 5-3 = 2 >= RebroadcastMinPendingMomentums):
	// Node A's periodic cadence MUST automatically re-broadcast a1 to Node B!
	dm5, _ := produceDPMomentumFromPool(t, envB, vars)
	importDMsToEnv(t, pmA, dm5)

	waitCondition(t, 5*time.Second, "Node B admits periodically re-broadcast a1", func() bool {
		return envB.ap.HasUncommittedBlock(alice.addr, a1.Identifier())
	})

	// M6 confirms a1 on Node B.
	dm6, _ := produceDPMomentumFromPool(t, envB, vars)
	if committedAccountHeight(t, envB, alice.addr) != 1 {
		t.Fatalf("M6 alice committed height = %d, want 1", committedAccountHeight(t, envB, alice.addr))
	}
	importDMsToEnv(t, pmA, dm6)
	if envA.ap.HasUncommittedBlocks(alice.addr) {
		t.Fatal("Node A still holds a1 after M6 confirmation")
	}
}

// TestRebroadcastBoundsFairnessBackoffAndPeerHeadroom verifies:
//   - Per-account cap (MaxRebroadcastBlocksPerAccount = 8) and per-pass cap
//     (MaxRebroadcastBlocksPerPass = 64) with round-robin fairness across accounts.
//   - Per-block exponential backoff cooldown (3 momentums after attempt 1).
//   - Duplicate TxMsg for a user block already in AccountPool is dropped in O(1)
//     with zero re-broadcast echo back on the wire.
func TestRebroadcastBoundsFairnessBackoffAndPeerHeadroom(t *testing.T) {
	const numAccounts = 12
	const blocksPerAccount = 10
	bob := makePKey(250)
	senders := make([]pKey, numAccounts)
	for i := 0; i < numAccounts; i++ {
		senders[i] = makePKey(byte(10 + i))
	}
	funded := append([]pKey{bob}, senders...)

	env := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
	defer env.close()
	pm := newDPLivenessPM(t, env)

	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M2: %v", err)
	}
	m3, err := importNextDPMomentum(env, 10)
	if err != nil {
		t.Fatalf("M3: %v", err)
	}

	ctx := context.Background()
	for _, s := range senders {
		prev := types.ZeroHashHeight
		for h := 0; h < blocksPerAccount; h++ {
			blk := buildSignedUserSendAt(t, env, s, bob.addr, prev, m3.Identifier(), 21_000, 1)
			if err := pm.AdmitAccountBlock(ctx, blk); err != nil {
				t.Fatalf("admit %s@%d: %v", s.addr, blk.Height, err)
			}
			prev = blk.Identifier()
		}
	}

	chIn := make(chan p2p.Msg, 64)
	chOut := make(chan p2p.Msg, 64)
	done := make(chan struct{})
	peer := &memPeer{id: makeNodeID(8401), name: "probe", remote: "127.0.0.1:35995"}
	rw := &memMsgRW{in: chIn, out: chOut, closed: done}

	peerTG := common.NewTaskGroup(ctx)
	peerTG.Go(func(_ context.Context) { _ = pm.HandlePeer(peer, rw) })
	defer func() {
		close(done)
		pm.Stop()
		peerTG.Stop()
	}()

	headH, headHeight := env.mp.Hash(), env.mp.Height()
	stPayload := protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: uint32(protocol.ProtocolVersion),
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              headHeight,
		CurrentBlock:    headH,
		GenesisBlock:    env.genesis.Hash,
	})
	chIn <- p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(stPayload)), Payload: stPayload}
	select {
	case msg := <-chOut:
		if msg.Code != protocol.StatusMsg {
			t.Fatalf("handshake got code %#x, want StatusMsg", msg.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StatusMsg")
	}
	waitCondition(t, 2*time.Second, "probe peer registered", func() bool { return pm.PeerCount() == 1 })

	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M4: %v", err)
	}
	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M5: %v", err)
	}

	// Pass 1 at M5: MUST cap at MaxRebroadcastBlocksPerPass (64 = 8 accounts * 8 blocks/account).
	sent1 := pm.RebroadcastEligibleTxs()
	if sent1 != protocol.MaxRebroadcastBlocksPerPass {
		t.Fatalf("pass 1 sent = %d blocks, want %d", sent1, protocol.MaxRebroadcastBlocksPerPass)
	}
	var msg1 p2p.Msg
	select {
	case msg1 = <-chOut:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pass 1 TxMsg")
	}
	blks1, err := protocol.DecodeTxMsg(msg1.Payload)
	if err != nil {
		t.Fatalf("DecodeTxMsg pass 1: %v", err)
	}
	perAcct1 := make(map[types.Address]int)
	for _, b := range blks1 {
		perAcct1[b.Address]++
	}
	if len(perAcct1) != 8 {
		t.Fatalf("pass 1 covered %d accounts, want 8", len(perAcct1))
	}
	for addr, cnt := range perAcct1 {
		if cnt != protocol.MaxRebroadcastBlocksPerAccount {
			t.Fatalf("pass 1 addr %s got %d blocks, want %d", addr, cnt, protocol.MaxRebroadcastBlocksPerAccount)
		}
	}

	// Pass 2 at M6 (next momentum): round-robin cursor MUST immediately serve the remaining
	// 4 accounts (4 * 8 = 32 blocks), while the first 8 accounts are in backoff cooldown!
	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M6: %v", err)
	}
	sent2 := pm.RebroadcastEligibleTxs()
	if sent2 != 4*protocol.MaxRebroadcastBlocksPerAccount {
		t.Fatalf("pass 2 sent = %d blocks, want %d (remaining 4 accounts)", sent2, 4*protocol.MaxRebroadcastBlocksPerAccount)
	}
	var msg2 p2p.Msg
	select {
	case msg2 = <-chOut:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pass 2 TxMsg")
	}
	blks2, err := protocol.DecodeTxMsg(msg2.Payload)
	if err != nil {
		t.Fatalf("DecodeTxMsg pass 2: %v", err)
	}
	for _, b := range blks2 {
		if perAcct1[b.Address] > 0 {
			t.Fatalf("pass 2 re-sent account %s during backoff cooldown instead of rotating to unserved accounts", b.Address)
		}
	}

	// Pass 3 at M7: all 12 accounts are in backoff cooldown (M5 + 3 = M8; M6 + 3 = M9) -> 0 sent!
	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M7: %v", err)
	}
	if sent3 := pm.RebroadcastEligibleTxs(); sent3 != 0 {
		t.Fatalf("pass 3 (all in cooldown) sent = %d, want 0", sent3)
	}

	// Pass 4 at M8 (M5 + 3 = M8): first 8 accounts' cooldown elapsed -> 64 blocks eligible again!
	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M8: %v", err)
	}
	if sent4 := pm.RebroadcastEligibleTxs(); sent4 != protocol.MaxRebroadcastBlocksPerPass {
		t.Fatalf("pass 4 (after 3-momentum cooldown) sent = %d, want %d", sent4, protocol.MaxRebroadcastBlocksPerPass)
	}
	select {
	case <-chOut:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pass 4 TxMsg")
	}

	// Duplicate TxMsg inbound for blocks already in AccountPool MUST NOT trigger any outbound echo!
	dupPayload, err := protocol.EncodeTxMsg(blks1[:2])
	if err != nil {
		t.Fatalf("EncodeTxMsg dup: %v", err)
	}
	chIn <- p2p.Msg{Code: protocol.TxMsg, Size: uint32(len(dupPayload)), Payload: dupPayload}
	select {
	case unexpected := <-chOut:
		t.Fatalf("duplicate TxMsg caused unexpected outbound msg code=%#x", unexpected.Code)
	case <-time.After(80 * time.Millisecond):
	}

	peer.mu.Lock()
	closed := peer.closed
	peer.mu.Unlock()
	if closed {
		t.Fatal("probe peer was unexpectedly disconnected during re-broadcast test")
	}
}

// TestRebroadcastBytesCapAndCongestedPeerNotDisconnected verifies:
//   - MaxRebroadcastBytesPerPass (256 KiB) caps a pass carrying large-Data user blocks.
//   - A peer whose BroadcastQueue is congested past 50% capacity is skipped by
//     RebroadcastTxs WITHOUT disconnecting (no DiscUselessPeer!).
func TestRebroadcastBytesCapAndCongestedPeerNotDisconnected(t *testing.T) {
	const numSenders = 24
	bob := makePKey(251)
	senders := make([]pKey, numSenders)
	for i := 0; i < numSenders; i++ {
		senders[i] = makePKey(byte(40 + i))
	}
	funded := append([]pKey{bob}, senders...)

	env := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
	defer env.close()
	pm := newDPLivenessPM(t, env)

	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M2: %v", err)
	}
	m3, err := importNextDPMomentum(env, 10)
	if err != nil {
		t.Fatalf("M3: %v", err)
	}

	bigData := make([]byte, 16_384)
	for i := range bigData {
		bigData[i] = byte(i)
	}
	ctx := context.Background()
	var allBlocks []*nom.AccountBlock
	for _, s := range senders {
		blk := signPUserBlock(t, s, &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      env.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			PreviousHash:         types.ZeroHash,
			Height:               1,
			MomentumAcknowledged: m3.Identifier(),
			Address:              s.addr,
			ToAddress:            bob.addr,
			Amount:               common.FromUint64(1),
			TokenStandard:        types.ZnnTokenStandard,
			Data:                 bigData,
			FusedPlasma:          1_200_000,
		})
		if err := pm.AdmitAccountBlock(ctx, blk); err != nil {
			t.Fatalf("admit big block: %v", err)
		}
		allBlocks = append(allBlocks, blk)
	}

	chIn := make(chan p2p.Msg, 16)
	chOut := make(chan p2p.Msg) // unbuffered: blocks writer when we stop draining
	done := make(chan struct{})
	peer := &memPeer{id: makeNodeID(8501), name: "congested", remote: "127.0.0.1:35995"}
	rw := &memMsgRW{in: chIn, out: chOut, closed: done}

	peerTG := common.NewTaskGroup(ctx)
	peerTG.Go(func(_ context.Context) { _ = pm.HandlePeer(peer, rw) })
	defer func() {
		close(done)
		pm.Stop()
		peerTG.Stop()
	}()

	headH, headHeight := env.mp.Hash(), env.mp.Height()
	stPayload := protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: uint32(protocol.ProtocolVersion),
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              headHeight,
		CurrentBlock:    headH,
		GenesisBlock:    env.genesis.Hash,
	})
	chIn <- p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(stPayload)), Payload: stPayload}
	select {
	case msg := <-chOut:
		if msg.Code != protocol.StatusMsg {
			t.Fatalf("handshake got code %#x", msg.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handshake timeout")
	}
	waitCondition(t, 2*time.Second, "peer registered", func() bool { return pm.PeerCount() == 1 })

	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M4: %v", err)
	}
	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M5: %v", err)
	}

	sent1 := pm.RebroadcastEligibleTxs()
	if sent1 == 0 || sent1 >= numSenders {
		t.Fatalf("byte-capped pass 1 sent = %d blocks, want in (0, %d)", sent1, numSenders)
	}
	select {
	case msg := <-chOut:
		if len(msg.Payload) > protocol.MaxRebroadcastBytesPerPass {
			t.Fatalf("pass 1 payload = %d B > MaxRebroadcastBytesPerPass (%d B)", len(msg.Payload), protocol.MaxRebroadcastBytesPerPass)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pass 1 TxMsg")
	}

	congestedSkips := 0
	for i := 0; i < protocol.BroadcastQueueMaxMsgs; i++ {
		if pm.RebroadcastTxs(allBlocks[:1]) == 0 {
			congestedSkips++
			break
		}
	}
	if congestedSkips == 0 {
		t.Fatal("RebroadcastTxs never hit 50% soft headroom cap on stalled peer")
	}
	peer.mu.Lock()
	closed := peer.closed
	peer.mu.Unlock()
	if closed || pm.PeerCount() != 1 {
		t.Fatalf("congested peer was disconnected by best-effort RebroadcastTxs: closed=%v peers=%d", closed, pm.PeerCount())
	}
}

type probePeerHandle struct {
	peer   *memPeer
	in     chan p2p.Msg
	out    chan p2p.Msg
	done   chan struct{}
	connTG *common.TaskGroup
}

func attachProbePeer(t *testing.T, pm *protocol.ProtocolManager, env *protoTestEnv, nodeSeed uint64, outBuf int) *probePeerHandle {
	t.Helper()
	in := make(chan p2p.Msg, 64)
	out := make(chan p2p.Msg, outBuf)
	done := make(chan struct{})
	peer := &memPeer{id: makeNodeID(nodeSeed), name: "probe", remote: "127.0.0.1:35995"}
	rw := &memMsgRW{in: in, out: out, closed: done}
	tg := common.NewTaskGroup(context.Background())
	wantPeers := pm.PeerCount() + 1
	tg.Go(func(_ context.Context) { _ = pm.HandlePeer(peer, rw) })

	headH, headHeight := env.mp.Hash(), env.mp.Height()
	stPayload := protocol.EncodeStatusMsg(protocol.StatusData{
		ProtocolVersion: uint32(protocol.ProtocolVersion),
		NetworkID:       uint32(env.params.ChainIdentifier()),
		TD:              headHeight,
		CurrentBlock:    headH,
		GenesisBlock:    env.genesis.Hash,
	})
	in <- p2p.Msg{Code: protocol.StatusMsg, Size: uint32(len(stPayload)), Payload: stPayload}
	select {
	case msg := <-out:
		if msg.Code != protocol.StatusMsg {
			t.Fatalf("handshake got code %#x, want StatusMsg", msg.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StatusMsg")
	}
	waitCondition(t, 2*time.Second, "probe peer registered", func() bool { return pm.PeerCount() >= wantPeers })
	return &probePeerHandle{peer: peer, in: in, out: out, done: done, connTG: tg}
}

func (h *probePeerHandle) close() {
	close(h.done)
	h.connTG.Stop()
}

func readNextTxMsg(t *testing.T, ch <-chan p2p.Msg) []*nom.AccountBlock {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case msg := <-ch:
			if msg.Code != protocol.TxMsg {
				continue
			}
			blks, err := protocol.DecodeTxMsg(msg.Payload)
			if err != nil {
				t.Fatalf("DecodeTxMsg: %v", err)
			}
			return blks
		case <-deadline:
			t.Fatal("timed out waiting for TxMsg")
			return nil
		}
	}
}

func drainTxMsgs(ch <-chan p2p.Msg) []*nom.AccountBlock {
	var out []*nom.AccountBlock
	for {
		select {
		case msg := <-ch:
			if msg.Code == protocol.TxMsg {
				if blks, err := protocol.DecodeTxMsg(msg.Payload); err == nil {
					out = append(out, blks...)
				}
			}
		default:
			return out
		}
	}
}

// TestRebroadcastResubmissionAfterTTLEvictionPropagates reproduces review finding M1:
// a block exhausts all 16 re-broadcast attempts, is TTL-evicted at height+360,
// and the wallet resubmits the exact identical signed bytes. Both immediate
// propagation (via ForgetKnownTx in broadcastLocalTxs) and subsequent periodic
// re-broadcasts (via DeleteAccountBlock history cleanup and AdmittedAtHeight
// reset) MUST succeed.
func TestRebroadcastResubmissionAfterTTLEvictionPropagates(t *testing.T) {
	alice := makePKey(231)
	bob := makePKey(232)
	env := newProtoTestEnvWith(t, []pKey{alice, bob}, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
	defer env.close()

	pm := newDPLivenessPM(t, env)
	ctx := context.Background()
	if err := pm.Start(ctx); err != nil {
		t.Fatalf("pm.Start: %v", err)
	}
	probe := attachProbePeer(t, pm, env, 8601, 256)
	defer func() {
		pm.Stop()
		probe.close()
	}()

	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M2: %v", err)
	}
	m3, err := importNextDPMomentum(env, 10)
	if err != nil {
		t.Fatalf("M3: %v", err)
	}

	a1 := buildSignedUserSendAt(t, env, alice, bob.addr, types.ZeroHashHeight, m3.Identifier(), 21_000, 1)
	if err := pm.Mempool().DisseminateBlock(ctx, a1); err != nil {
		t.Fatalf("initial DisseminateBlock(a1): %v", err)
	}
	select {
	case msg := <-probe.out:
		if msg.Code != protocol.TxMsg {
			t.Fatalf("initial msg code = %#x, want TxMsg", msg.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial TxMsg")
	}

	// Advance through heights 4..363 (3 + DefaultUncommittedUserBlockTTL=360),
	// driving all 16 rebroadcasts and triggering automatic post-DP TTL eviction.
	rebroadcasts := 0
	for h := uint64(4); h <= 3+uint64(chain.DefaultUncommittedUserBlockTTL); h++ {
		if _, err := importNextDPMomentum(env, 10); err != nil {
			t.Fatalf("M%d: %v", h, err)
		}
		if n := pm.RebroadcastEligibleTxs(); n > 0 {
			rebroadcasts += n
		}
		for _, blk := range drainTxMsgs(probe.out) {
			if blk.Hash == a1.Hash {
				// Drained async/direct rebroadcast frames cleanly.
			}
		}
	}
	// Let any queued async wake settle and drain.
	time.Sleep(40 * time.Millisecond)
	_ = drainTxMsgs(probe.out)

	if env.ap.HasUncommittedBlocks(alice.addr) {
		t.Fatalf("a1 was not TTL-evicted at height %d", env.mp.Height())
	}
	if rebroadcasts == 0 {
		t.Logf("note: async rebroadcaster handled attempts before direct calls (OK)")
	}

	// Advance to M364 and resubmit the EXACT identical signed bytes of a1.
	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M364: %v", err)
	}
	if err := pm.Mempool().DisseminateBlock(ctx, a1.Copy()); err != nil {
		t.Fatalf("resubmit DisseminateBlock(a1): %v", err)
	}
	select {
	case msg := <-probe.out:
		if msg.Code != protocol.TxMsg {
			t.Fatalf("resubmit msg code = %#x, want TxMsg", msg.Code)
		}
		blks, decErr := protocol.DecodeTxMsg(msg.Payload)
		if decErr != nil || len(blks) != 1 || blks[0].Hash != a1.Hash {
			t.Fatalf("resubmit TxMsg = (%v, %v), want [a1]", blks, decErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("M1 regression: identical resubmitted block after TTL eviction was NOT immediately propagated")
	}

	// Advance 2 more momentums (M365, M366): rebroadcaster MUST also treat a1 as
	// fresh (attempts reset to 0) and re-broadcast it again!
	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M365: %v", err)
	}
	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M366: %v", err)
	}
	waitCondition(t, 3*time.Second, "resubmitted a1 re-broadcast after eviction", func() bool {
		if pm.RebroadcastEligibleTxs() > 0 {
			return true
		}
		for _, blk := range drainTxMsgs(probe.out) {
			if blk.Hash == a1.Hash {
				return true
			}
		}
		return false
	})

	// Also verify defensive AdmittedAtHeight reset on an UNSTARTED ProtocolManager
	// (where DeleteAccountBlock listener was never registered).
	env2 := newProtoTestEnvWith(t, []pKey{alice, bob}, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
	defer env2.close()
	pm2 := newDPLivenessPM(t, env2)
	probe2 := attachProbePeer(t, pm2, env2, 8602, 256)
	defer func() {
		pm2.Stop()
		probe2.close()
	}()
	if _, err := importNextDPMomentum(env2, 10); err != nil {
		t.Fatalf("env2 M2: %v", err)
	}
	m3b, err := importNextDPMomentum(env2, 10)
	if err != nil {
		t.Fatalf("env2 M3: %v", err)
	}
	a1b := buildSignedUserSendAt(t, env2, alice, bob.addr, types.ZeroHashHeight, m3b.Identifier(), 21_000, 1)
	if err := pm2.AdmitAccountBlock(ctx, a1b); err != nil {
		t.Fatalf("env2 admit a1b: %v", err)
	}
	totalAttempts := 0
	for h := uint64(4); h <= 3+uint64(chain.DefaultUncommittedUserBlockTTL); h++ {
		if _, err := importNextDPMomentum(env2, 10); err != nil {
			t.Fatalf("env2 M%d: %v", h, err)
		}
		totalAttempts += pm2.RebroadcastEligibleTxs()
		_ = drainTxMsgs(probe2.out)
	}
	if totalAttempts != int(protocol.MaxRebroadcastAttempts) {
		t.Fatalf("env2 total attempts = %d, want %d", totalAttempts, protocol.MaxRebroadcastAttempts)
	}
	if env2.ap.HasUncommittedBlocks(alice.addr) {
		t.Fatal("env2 a1b not TTL-evicted")
	}
	if _, err := importNextDPMomentum(env2, 10); err != nil {
		t.Fatalf("env2 M364: %v", err)
	}
	if err := pm2.AdmitAccountBlock(ctx, a1b.Copy()); err != nil {
		t.Fatalf("env2 re-admit a1b: %v", err)
	}
	if _, err := importNextDPMomentum(env2, 10); err != nil {
		t.Fatalf("env2 M365: %v", err)
	}
	if _, err := importNextDPMomentum(env2, 10); err != nil {
		t.Fatalf("env2 M366: %v", err)
	}
	if got := pm2.RebroadcastEligibleTxs(); got != 1 {
		t.Fatalf("unstarted PM defensive re-admission reset: RebroadcastEligibleTxs() = %d, want 1", got)
	}
}

// TestRebroadcastZeroCopyScreeningForIneligibleAccounts verifies review finding M2:
// screening many user accounts whose heads are underpriced/ineligible does NOT
// deep-copy their AccountBlock chains or large Data slices.
func TestRebroadcastZeroCopyScreeningForIneligibleAccounts(t *testing.T) {
	const numAccounts = 64
	const blocksPerAcct = 8
	bob := makePKey(252)
	fillers := []pKey{makePKey(240), makePKey(241), makePKey(242), makePKey(243), makePKey(244)}
	senders := make([]pKey, numAccounts)
	for i := 0; i < numAccounts; i++ {
		senders[i] = makePKey(byte(80 + i))
	}
	funded := append(append([]pKey{bob}, fillers...), senders...)

	vars := testDPVars()
	env := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDPAndVars(t, vars)})
	defer env.close()
	pm := newDPLivenessPM(t, env)

	// M2 (V1, pF=1000).
	dm2, _ := produceDPMomentumFromPool(t, env, vars)
	ctx := context.Background()

	// Admit 64 accounts * 8 blocks each with 4 KiB Data (~2 MiB total) priced at 1.0x (pF=1000).
	payload4K := make([]byte, 4096)
	for i := range payload4K {
		payload4K[i] = byte(i)
	}
	// Exact base plasma for 4096B user send = 21,000 + 4096*68 = 299,528.
	const fusedAt1000 = pow.AccountBlockBasePlasma + 4096*pow.ABByteDataPlasma
	for _, s := range senders {
		prev := types.ZeroHashHeight
		for h := 0; h < blocksPerAcct; h++ {
			blk := signPUserBlock(t, s, &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      env.params.ChainIdentifier(),
				BlockType:            nom.BlockTypeUserSend,
				PreviousHash:         prev.Hash,
				Height:               prev.Height + 1,
				MomentumAcknowledged: dm2.Momentum.Identifier(),
				Address:              s.addr,
				ToAddress:            bob.addr,
				Amount:               common.FromUint64(1),
				TokenStandard:        types.ZnnTokenStandard,
				Data:                 payload4K,
				FusedPlasma:          fusedAt1000,
			})
			if err := pm.AdmitAccountBlock(ctx, blk); err != nil {
				t.Fatalf("admit %s@%d: %v", s.addr, blk.Height, err)
			}
			prev = blk.Identifier()
		}
	}

	// Now raise pF to 1100 via M3 so all 64 accounts are underpriced at frontier!
	for _, f := range fillers {
		blk := buildSignedUserSendAt(t, env, f, bob.addr, types.ZeroHashHeight, dm2.Momentum.Identifier(), 21_000, 1)
		if err := pm.AdmitAccountBlock(ctx, blk); err != nil {
			t.Fatalf("admit filler: %v", err)
		}
	}
	// Produce M3 directly with only the 5 fillers so the 64 accounts stay uncommitted and become underpriced at pF=1100.
	env.mp.AcquireInsert()
	ms, rel := env.mp.GetFrontierMomentumStore()
	prevMom, _ := ms.Frontier()
	var fillerBlks []*nom.AccountBlock
	for _, f := range fillers {
		fillerBlks = append(fillerBlks, env.ap.GetUncommittedAccountBlocksByAddress(f.addr)...)
	}
	slices.SortStableFunc(fillerBlks, func(a, b *nom.AccountBlock) int { return a.Header().Cmp(b.Header()) })
	content := make(nom.MomentumContent, len(fillerBlks))
	for i, b := range fillerBlks {
		content[i] = b.Header()
	}
	cand := &nom.Momentum{
		Version:         env.params.Config().MomentumVersionV2,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    prevMom.Hash,
		Height:          prevMom.Height + 1,
		TimestampUnix:   prevMom.TimestampUnix + 10,
		Content:         content,
		NextFusionPrice: pow.NextResourcePrice(1000, uint64(len(fillerBlks))*21_000, vars.FusedPlasmaTarget, vars),
		NextWorkPrice:   1000,
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	tx3, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand, AccountBlocks: fillerBlks}, supervisor.ApplyMomentumOptions{
		NowUnix: uint64(env.clock.Now().Unix()), BuildChangesHash: true, StoreLoader: env.mp.GetMomentumStoreAt,
	})
	rel()
	if err != nil {
		env.mp.ReleaseInsert()
		t.Fatalf("ApplyMomentum M3: %v", err)
	}
	m3 := tx3.Detailed.Momentum
	m3.Hash = m3.ComputeHash()
	m3.Signature = ed25519.Sign(env.producer.priv, m3.Hash[:])
	ev3, err := env.mp.AddMomentumTransactionDeferred(tx3)
	env.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("commit M3: %v", err)
	}
	ev3.Notify()
	if m3.NextFusionPrice != 1100 {
		t.Fatalf("M3 pF = %d, want 1100", m3.NextFusionPrice)
	}

	probe := attachProbePeer(t, pm, env, 8610, 64)
	defer func() {
		pm.Stop()
		probe.close()
	}()

	// Warm one pass, then measure TotalAlloc across 10 screening passes.
	if sent := pm.RebroadcastEligibleTxs(); sent != 0 {
		t.Fatalf("warmup sent = %d, want 0 (all 64 accounts underpriced at pF=1100)", sent)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	const passes = 10
	for i := 0; i < passes; i++ {
		if sent := pm.RebroadcastEligibleTxs(); sent != 0 {
			t.Fatalf("pass %d sent = %d, want 0", i, sent)
		}
	}
	runtime.ReadMemStats(&after)
	bytesPerPass := (after.TotalAlloc - before.TotalAlloc) / passes
	// Without zero-copy screening, copying 64 * 8 * 4 KiB > 2,097,152 B/pass!
	// With zero-copy PeekUncommittedUserHead screening, a pass allocates only the
	// tiny sorted []types.Address slice (< 32 KiB/pass).
	if bytesPerPass > 64*1024 {
		t.Fatalf("M2 regression: zero-copy screening allocated %d B/pass across 64 ineligible accounts (want <= 64 KiB/pass)", bytesPerPass)
	}
}

// TestRebroadcastTailBlocksPreserveFreshAttemptBudget verifies review finding L1:
// tail blocks piggybacking behind an uncommitted head do NOT consume their own
// attempt budget, so once head confirms, the promoted tail gets a fresh budget
// and is not throttled by the old head's exponential backoff cooldown.
func TestRebroadcastTailBlocksPreserveFreshAttemptBudget(t *testing.T) {
	alice := makePKey(233)
	bob := makePKey(234)
	vars := pow.DefaultPlasmaVariables()
	env := newProtoTestEnvWith(t, []pKey{alice, bob}, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
	defer env.close()

	pm := newDPLivenessPM(t, env)
	probe := attachProbePeer(t, pm, env, 8620, 128)
	defer func() {
		pm.Stop()
		probe.close()
	}()

	if _, err := importNextDPMomentum(env, 10); err != nil {
		t.Fatalf("M2: %v", err)
	}
	m3, err := importNextDPMomentum(env, 10)
	if err != nil {
		t.Fatalf("M3: %v", err)
	}

	ctx := context.Background()
	a1 := buildSignedUserSendAt(t, env, alice, bob.addr, types.ZeroHashHeight, m3.Identifier(), 21_000, 1)
	a2 := buildSignedUserSendAt(t, env, alice, bob.addr, a1.Identifier(), m3.Identifier(), 21_000, 2)
	if err := pm.AdmitAccountBlock(ctx, a1); err != nil {
		t.Fatalf("admit a1: %v", err)
	}
	if err := pm.AdmitAccountBlock(ctx, a2); err != nil {
		t.Fatalf("admit a2: %v", err)
	}

	// Drive a1 through 4 rebroadcast attempts (heights 5, 8, 14, 26 -> cooldown now 24!).
	attempts := 0
	for h := uint64(4); h <= 26; h++ {
		if _, err := importNextDPMomentum(env, 10); err != nil {
			t.Fatalf("M%d: %v", h, err)
		}
		if n := pm.RebroadcastEligibleTxs(); n > 0 {
			if n != 2 {
				t.Fatalf("height %d sent %d blocks, want 2 ([a1, a2])", h, n)
			}
			attempts++
			_ = readNextTxMsg(t, probe.out)
		}
	}
	if attempts != 4 {
		t.Fatalf("expected 4 rebroadcast passes for [a1, a2] by height 26, got %d", attempts)
	}

	// Confirm ONLY a1 in M27 so a2 becomes the new uncommitted head!
	env.mp.AcquireInsert()
	ms, rel := env.mp.GetFrontierMomentumStore()
	prev, _ := ms.Frontier()
	cand := &nom.Momentum{
		Version:         env.params.Config().MomentumVersionV2,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    prev.Hash,
		Height:          prev.Height + 1,
		TimestampUnix:   prev.TimestampUnix + 10,
		Content:         nom.MomentumContent{a1.Header()},
		NextFusionPrice: pow.NextResourcePrice(1000, 21_000, vars.FusedPlasmaTarget, vars),
		NextWorkPrice:   1000,
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	tx27, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand, AccountBlocks: []*nom.AccountBlock{a1}}, supervisor.ApplyMomentumOptions{
		NowUnix: uint64(env.clock.Now().Unix()), BuildChangesHash: true, StoreLoader: env.mp.GetMomentumStoreAt,
	})
	rel()
	if err != nil {
		env.mp.ReleaseInsert()
		t.Fatalf("ApplyMomentum M27: %v", err)
	}
	m27 := tx27.Detailed.Momentum
	m27.Hash = m27.ComputeHash()
	m27.Signature = ed25519.Sign(env.producer.priv, m27.Hash[:])
	ev27, err := env.mp.AddMomentumTransactionDeferred(tx27)
	env.mp.ReleaseInsert()
	if err != nil {
		t.Fatalf("commit M27: %v", err)
	}
	ev27.Notify()

	// At height 27, a2 (admitted at height 3) has attempts==0 and age 24 >= 2,
	// so it MUST be immediately eligible (NOT trapped in a1's 24-momentum cooldown)!
	if got := pm.RebroadcastEligibleTxs(); got != 1 {
		t.Fatalf("L1 regression: promoted tail a2 sent = %d at height 27, want 1 (fresh budget)", got)
	}
	blks := readNextTxMsg(t, probe.out)
	if len(blks) != 1 || blks[0].Hash != a2.Hash {
		t.Fatalf("promoted tail TxMsg = %v, want [a2]", blks)
	}
}

// TestRebroadcastNewlyEligiblePriceDropBypassesCooldownWithoutSpam verifies review
// finding L2: a head already in cooldown (attempts > 0) that becomes underpriced
// and then transitions back to price-eligible MUST re-broadcast immediately on the
// transition, while subsequent consecutive step-downs when already eligible MUST NOT
// bypass cooldown.
func TestRebroadcastNewlyEligiblePriceDropBypassesCooldownWithoutSpam(t *testing.T) {
	alice := makePKey(235)
	bob := makePKey(236)
	fillers := []pKey{makePKey(245), makePKey(246), makePKey(247), makePKey(248), makePKey(249)}
	funded := append([]pKey{alice, bob}, fillers...)

	vars := testDPVars()
	env := newProtoTestEnvWith(t, funded, protoTestEnvOptions{extraGenesis: withGenesisDPAndVars(t, vars)})
	defer env.close()
	pm := newDPLivenessPM(t, env)

	// Build M2 (V1) and M3 (V2, pF=1000).
	dm2, _ := produceDPMomentumFromPool(t, env, vars)
	dm3, _ := produceDPMomentumFromPool(t, env, vars)
	if dm3.Momentum.NextFusionPrice != 1000 {
		t.Fatalf("M3 pF = %d, want 1000", dm3.Momentum.NextFusionPrice)
	}

	probe := attachProbePeer(t, pm, env, 8630, 128)
	defer func() {
		pm.Stop()
		probe.close()
	}()

	// Admit Alice's 1.1x block (F=23,100 -> valid at pF <= 1100, underpriced at pF > 1100) at M3.
	ctx := context.Background()
	a1 := buildSignedUserSendAt(t, env, alice, bob.addr, types.ZeroHashHeight, dm3.Momentum.Identifier(), 23_100, 1)
	if err := pm.AdmitAccountBlock(ctx, a1); err != nil {
		t.Fatalf("admit a1: %v", err)
	}

	commitWithOnlyFillers := func(numFillers int, fused uint64) *nom.Momentum {
		t.Helper()
		env.mp.AcquireInsert()
		ms, rel := env.mp.GetFrontierMomentumStore()
		prev, _ := ms.Frontier()
		pF, pW := pow.ActivePrices(prev.Version, prev.NextFusionPrice, prev.NextWorkPrice)
		var fBlks []*nom.AccountBlock
		for i := 0; i < numFillers; i++ {
			f := fillers[i]
			prevHH, _ := ms.GetAccountStore(f.addr).Identifier()
			blk := buildSignedUserSendAt(t, env, f, bob.addr, prevHH, prev.Identifier(), fused, 1)
			fBlks = append(fBlks, blk)
		}
		slices.SortStableFunc(fBlks, func(a, b *nom.AccountBlock) int { return a.Header().Cmp(b.Header()) })
		content := make(nom.MomentumContent, len(fBlks))
		for i, b := range fBlks {
			content[i] = b.Header()
		}
		cand := &nom.Momentum{
			Version:         env.params.Config().MomentumVersionV2,
			ChainIdentifier: env.params.ChainIdentifier(),
			PreviousHash:    prev.Hash,
			Height:          prev.Height + 1,
			TimestampUnix:   prev.TimestampUnix + 10,
			Content:         content,
			NextFusionPrice: pow.NextResourcePrice(pF, uint64(len(fBlks))*21_000, vars.FusedPlasmaTarget, vars),
			NextWorkPrice:   pow.NextResourcePrice(pW, 0, vars.PowPlasmaTarget, vars),
			PublicKey:       append([]byte(nil), env.producer.pub...),
		}
		tx, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand, AccountBlocks: fBlks}, supervisor.ApplyMomentumOptions{
			NowUnix: uint64(env.clock.Now().Unix()), BuildChangesHash: true, StoreLoader: env.mp.GetMomentumStoreAt,
		})
		rel()
		if err != nil {
			env.mp.ReleaseInsert()
			t.Fatalf("ApplyMomentum h=%d: %v", cand.Height, err)
		}
		m := tx.Detailed.Momentum
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])
		ev, err := env.mp.AddMomentumTransactionDeferred(tx)
		env.mp.ReleaseInsert()
		if err != nil {
			t.Fatalf("commit h=%d: %v", m.Height, err)
		}
		ev.Notify()
		return m
	}

	// M4 (pF=1000 -> 1100): age=1 < 2 -> 0 sent.
	m4 := commitWithOnlyFillers(5, 21_000)
	if m4.NextFusionPrice != 1100 {
		t.Fatalf("M4 pF = %d, want 1100", m4.NextFusionPrice)
	}
	if got := pm.RebroadcastEligibleTxs(); got != 0 {
		t.Fatalf("M4 sent = %d, want 0", got)
	}

	// M5 (empty -> pF drops 1100 -> 1045): attempt 1 fires (lastSentHeight=5, cooldown=3 -> normally blocked until M8)!
	m5 := commitWithOnlyFillers(0, 0)
	if m5.NextFusionPrice != 1045 {
		t.Fatalf("M5 pF = %d, want 1045", m5.NextFusionPrice)
	}
	if got := pm.RebroadcastEligibleTxs(); got != 1 {
		t.Fatalf("M5 attempt 1 sent = %d, want 1", got)
	}
	_ = drainTxMsgs(probe.out)

	// M6 (5 fillers -> pF climbs 1045 -> 1149 > 1100): a1 becomes UNDERPRICED!
	m6 := commitWithOnlyFillers(5, 23_100)
	if m6.NextFusionPrice <= 1100 {
		t.Fatalf("M6 pF = %d, want > 1100", m6.NextFusionPrice)
	}
	if got := pm.RebroadcastEligibleTxs(); got != 0 {
		t.Fatalf("M6 (underpriced) sent = %d, want 0", got)
	}

	// M7 (empty -> pF drops 1149 -> 1091 <= 1100): STILL inside M5's 3-momentum cooldown
	// (7 - 5 = 2 < 3), BUT a1 just transitioned from underpriced -> eligible!
	// L2 fix: MUST bypass cooldown and re-broadcast immediately!
	m7 := commitWithOnlyFillers(0, 0)
	if m7.NextFusionPrice > 1100 {
		t.Fatalf("M7 pF = %d, want <= 1100", m7.NextFusionPrice)
	}
	if got := pm.RebroadcastEligibleTxs(); got != 1 {
		t.Fatalf("L2 regression: M7 newly-eligible transition during cooldown sent = %d, want 1", got)
	}
	_ = drainTxMsgs(probe.out)

	// M8 (empty -> pF steps down 1091 -> 1036): a1 was ALREADY eligible at parent M7 (1091)
	// and at lastHeight (7), and is now in cooldown (attempts=2, cooldown=6).
	// MUST NOT spam on consecutive already-eligible step-downs!
	m8 := commitWithOnlyFillers(0, 0)
	if m8.NextFusionPrice >= m7.NextFusionPrice {
		t.Fatalf("M8 pF = %d did not step down from %d", m8.NextFusionPrice, m7.NextFusionPrice)
	}
	if got := pm.RebroadcastEligibleTxs(); got != 0 {
		t.Fatalf("L2 spam regression: M8 already-eligible step-down during cooldown sent = %d, want 0", got)
	}
	_ = dm2
}

// TestRebroadcastRotatingFanoutAndEdgeScenarios verifies:
//   - Rotating MomentumBroadcastFanout(N) subset when > 10 peers are connected (L5).
//   - Pre-DP 6-momentum periodic cadence (L5).
//   - Chain > MaxRebroadcastBlocksPerAccount (8) draining across partial confirmations.
//   - Three-node relay (A <-> B <-> C) where duplicate holder B suppresses A's echo
//     and heals C via B's own rebroadcaster (L6).
//   - Rollback below lastSentHeight recovery.
func TestRebroadcastRotatingFanoutAndEdgeScenarios(t *testing.T) {
	t.Run("RotatingFanoutOver10Peers", func(t *testing.T) {
		alice := makePKey(237)
		bob := makePKey(238)
		env := newProtoTestEnvWith(t, []pKey{alice, bob}, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
		defer env.close()
		pm := newDPLivenessPM(t, env)

		const numPeers = 14 // > MinFullBroadcastPeers (10); MomentumBroadcastFanout(14) = 12.
		probes := make([]*probePeerHandle, numPeers)
		for i := 0; i < numPeers; i++ {
			probes[i] = attachProbePeer(t, pm, env, uint64(8700+i), 16)
		}
		defer func() {
			pm.Stop()
			for _, p := range probes {
				p.close()
			}
		}()

		a1 := buildSignedUserSendAt(t, env, alice, bob.addr, types.ZeroHashHeight, env.genesis.Identifier(), 21_000, 1)
		wantFanout := protocol.MomentumBroadcastFanout(numPeers)
		if wantFanout >= numPeers {
			t.Fatalf("test setup: wantFanout=%d >= numPeers=%d", wantFanout, numPeers)
		}

		// Two consecutive RebroadcastTxs calls MUST each target exactly wantFanout peers
		// and rotate so the union covers every single one of the 14 peers!
		sent1 := pm.RebroadcastTxs([]*nom.AccountBlock{a1})
		if sent1 != wantFanout {
			t.Fatalf("pass 1 fanout = %d, want %d", sent1, wantFanout)
		}
		sent2 := pm.RebroadcastTxs([]*nom.AccountBlock{a1})
		if sent2 != wantFanout {
			t.Fatalf("pass 2 fanout = %d, want %d", sent2, wantFanout)
		}
		gotPerPeer := make([]int, numPeers)
		totalFrames := 0
		waitCondition(t, 2*time.Second, "all rotating fanout TxMsgs delivered", func() bool {
			for i, p := range probes {
				if blks := drainTxMsgs(p.out); len(blks) > 0 {
					gotPerPeer[i] += len(blks)
					totalFrames += len(blks)
				}
			}
			return totalFrames >= 2*wantFanout
		})
		reached := 0
		for i, c := range gotPerPeer {
			if c > 0 {
				reached++
			} else {
				t.Logf("peer %d not reached", i)
			}
		}
		if reached != numPeers {
			t.Fatalf("rotating fanout union reached %d/%d peers, want all %d", reached, numPeers, numPeers)
		}
	})

	t.Run("PreDPCadence6", func(t *testing.T) {
		alice := makePKey(239)
		bob := makePKey(240)
		// No DynamicPlasmaSpork in genesis -> pure pre-DP!
		env := newProtoTestEnvWith(t, []pKey{alice, bob}, protoTestEnvOptions{})
		defer env.close()
		pm := newDPLivenessPM(t, env)
		probe := attachProbePeer(t, pm, env, 8750, 32)
		defer func() {
			pm.Stop()
			probe.close()
		}()

		commitPreDP := func() *nom.Momentum {
			t.Helper()
			env.mp.AcquireInsert()
			ms, rel := env.mp.GetFrontierMomentumStore()
			prev, _ := ms.Frontier()
			cand := &nom.Momentum{
				Version:         env.params.Config().MomentumVersionV1,
				ChainIdentifier: env.params.ChainIdentifier(),
				PreviousHash:    prev.Hash,
				Height:          prev.Height + 1,
				TimestampUnix:   prev.TimestampUnix + 10,
				PublicKey:       append([]byte(nil), env.producer.pub...),
			}
			tx, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand}, supervisor.ApplyMomentumOptions{
				NowUnix: uint64(env.clock.Now().Unix()), BuildChangesHash: true, StoreLoader: env.mp.GetMomentumStoreAt,
			})
			rel()
			if err != nil {
				env.mp.ReleaseInsert()
				t.Fatalf("ApplyMomentum pre-DP: %v", err)
			}
			m := tx.Detailed.Momentum
			m.Hash = m.ComputeHash()
			m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])
			ev, err := env.mp.AddMomentumTransactionDeferred(tx)
			env.mp.ReleaseInsert()
			if err != nil {
				t.Fatalf("commit pre-DP: %v", err)
			}
			ev.Notify()
			return m
		}

		m2 := commitPreDP()
		a1 := buildSignedUserSendAt(t, env, alice, bob.addr, types.ZeroHashHeight, m2.Identifier(), 21_000, 1)
		if err := pm.AdmitAccountBlock(context.Background(), a1); err != nil {
			t.Fatalf("admit pre-DP a1: %v", err)
		}

		// Ages 1..5 (heights 3..7): MUST NOT re-broadcast before RebroadcastMinPendingMomentumsPreDP (6).
		for age := uint64(1); age < protocol.RebroadcastMinPendingMomentumsPreDP; age++ {
			_ = commitPreDP()
			if got := pm.RebroadcastEligibleTxs(); got != 0 {
				t.Fatalf("pre-DP age %d sent = %d, want 0 (cadence=%d)", age, got, protocol.RebroadcastMinPendingMomentumsPreDP)
			}
		}
		// Age 6 (height 8): MUST re-broadcast!
		_ = commitPreDP()
		if got := pm.RebroadcastEligibleTxs(); got != 1 {
			t.Fatalf("pre-DP age %d sent = %d, want 1", protocol.RebroadcastMinPendingMomentumsPreDP, got)
		}
	})

	t.Run("ChainOver8DrainAndRollbackRecovery", func(t *testing.T) {
		alice := makePKey(241)
		bob := makePKey(242)
		vars := pow.DefaultPlasmaVariables()
		env := newProtoTestEnvWith(t, []pKey{alice, bob}, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
		defer env.close()
		pm := newDPLivenessPM(t, env)
		probe := attachProbePeer(t, pm, env, 8760, 64)
		defer func() {
			pm.Stop()
			probe.close()
		}()

		if _, err := importNextDPMomentum(env, 10); err != nil {
			t.Fatalf("M2: %v", err)
		}
		m3, err := importNextDPMomentum(env, 10)
		if err != nil {
			t.Fatalf("M3: %v", err)
		}
		ctx := context.Background()
		chainBlks := make([]*nom.AccountBlock, 12)
		prev := types.ZeroHashHeight
		for i := 0; i < 12; i++ {
			b := buildSignedUserSendAt(t, env, alice, bob.addr, prev, m3.Identifier(), 21_000, uint64(i+1))
			if err := pm.AdmitAccountBlock(ctx, b); err != nil {
				t.Fatalf("admit h=%d: %v", i+1, err)
			}
			chainBlks[i] = b
			prev = b.Identifier()
		}

		// Advance M4, M5 -> Pass 1 sends blocks 1..8 (MaxRebroadcastBlocksPerAccount).
		if _, err := importNextDPMomentum(env, 10); err != nil {
			t.Fatalf("M4: %v", err)
		}
		if _, err := importNextDPMomentum(env, 10); err != nil {
			t.Fatalf("M5: %v", err)
		}
		if got := pm.RebroadcastEligibleTxs(); got != protocol.MaxRebroadcastBlocksPerAccount {
			t.Fatalf("pass 1 sent = %d, want %d", got, protocol.MaxRebroadcastBlocksPerAccount)
		}
		sent1 := readNextTxMsg(t, probe.out)
		if len(sent1) != 8 || sent1[0].Height != 1 || sent1[7].Height != 8 {
			t.Fatalf("pass 1 heights = %d..%d (len %d), want 1..8", sent1[0].Height, sent1[len(sent1)-1].Height, len(sent1))
		}

		// Confirm blocks 1..8 in M6 -> blocks 9..12 become the new prefix and drain on next pass!
		env.mp.AcquireInsert()
		ms, rel := env.mp.GetFrontierMomentumStore()
		prevM, _ := ms.Frontier()
		first8 := chainBlks[:8]
		content := make(nom.MomentumContent, len(first8))
		for i, b := range first8 {
			content[i] = b.Header()
		}
		cand := &nom.Momentum{
			Version:         env.params.Config().MomentumVersionV2,
			ChainIdentifier: env.params.ChainIdentifier(),
			PreviousHash:    prevM.Hash,
			Height:          prevM.Height + 1,
			TimestampUnix:   prevM.TimestampUnix + 10,
			Content:         content,
			NextFusionPrice: pow.NextResourcePrice(1000, 8*21_000, vars.FusedPlasmaTarget, vars),
			NextWorkPrice:   1000,
			PublicKey:       append([]byte(nil), env.producer.pub...),
		}
		tx6, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand, AccountBlocks: first8}, supervisor.ApplyMomentumOptions{
			NowUnix: uint64(env.clock.Now().Unix()), BuildChangesHash: true, StoreLoader: env.mp.GetMomentumStoreAt,
		})
		rel()
		if err != nil {
			env.mp.ReleaseInsert()
			t.Fatalf("ApplyMomentum M6: %v", err)
		}
		m6 := tx6.Detailed.Momentum
		m6.Hash = m6.ComputeHash()
		m6.Signature = ed25519.Sign(env.producer.priv, m6.Hash[:])
		ev6, err := env.mp.AddMomentumTransactionDeferred(tx6)
		env.mp.ReleaseInsert()
		if err != nil {
			t.Fatalf("commit M6: %v", err)
		}
		ev6.Notify()

		if got := pm.RebroadcastEligibleTxs(); got != 4 {
			t.Fatalf("after confirming 1..8, sent = %d, want 4 (blocks 9..12)", got)
		}
		sent2 := readNextTxMsg(t, probe.out)
		if len(sent2) != 4 || sent2[0].Height != 9 || sent2[3].Height != 12 {
			t.Fatalf("pass 2 heights = %d..%d (len %d), want 9..12", sent2[0].Height, sent2[len(sent2)-1].Height, len(sent2))
		}

		// Now advance M7, M8, then roll back below lastSentHeight (to M5, height 5 < 6)
		// via a shorter rollback on env.mp to verify rollback recovery!
		if _, err := importNextDPMomentum(env, 10); err != nil {
			t.Fatalf("M7: %v", err)
		}
		// Rollback M7 and M6 back to M5? Instead keep M6 (so blocks 9..12 remain head with
		// lastSentHeight=9 after another send) and roll back from height 9 -> height 8:
		// M6 sent at height 6 (attempts=1, cooldown=3 -> next due at 9).
		if _, err := importNextDPMomentum(env, 10); err != nil {
			t.Fatalf("M8: %v", err)
		}
		if _, err := importNextDPMomentum(env, 10); err != nil {
			t.Fatalf("M9: %v", err)
		}
		if got := pm.RebroadcastEligibleTxs(); got != 4 {
			t.Fatalf("M9 sent = %d, want 4 (lastSentHeight now 9, cooldown=6)", got)
		}
		_ = readNextTxMsg(t, probe.out)

		// Roll back M9 -> M8 (frontierHeight=8 < lastSentHeight=9; age = 8-3 = 5 >= 2):
		// RebroadcastEligibleTxs MUST recover immediately instead of uint64-underflowing!
		env.mp.AcquireInsert()
		if err := env.mp.RollbackTo(8); err != nil {
			env.mp.ReleaseInsert()
			t.Fatalf("RollbackTo(8): %v", err)
		}
		env.mp.ReleaseInsert()

		if got := pm.RebroadcastEligibleTxs(); got != 4 {
			t.Fatalf("rollback below lastSentHeight: RebroadcastEligibleTxs() = %d, want 4", got)
		}
	})

	t.Run("ThreeNodeDuplicateHolderHealsC", func(t *testing.T) {
		alice := makePKey(243)
		bob := makePKey(244)
		vars := pow.DefaultPlasmaVariables()
		envA := newProtoTestEnvWith(t, []pKey{alice, bob}, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
		defer envA.close()
		envB := newProtoTestEnvWith(t, []pKey{alice, bob}, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
		defer envB.close()
		envC := newProtoTestEnvWith(t, []pKey{alice, bob}, protoTestEnvOptions{extraGenesis: withGenesisDynamicPlasma(t)})
		defer envC.close()

		pmA := newDPLivenessPM(t, envA)
		pmB := newDPLivenessPM(t, envB)
		pmC := newDPLivenessPM(t, envC)

		dm2, _ := produceDPMomentumFromPool(t, envB, vars)
		dm3, _ := produceDPMomentumFromPool(t, envB, vars)
		importDMsToEnv(t, pmA, dm2, dm3)
		importDMsToEnv(t, pmC, dm2, dm3)

		ctx := context.Background()
		if err := pmA.Start(ctx); err != nil {
			t.Fatalf("pmA.Start: %v", err)
		}
		if err := pmB.Start(ctx); err != nil {
			t.Fatalf("pmB.Start: %v", err)
		}
		if err := pmC.Start(ctx); err != nil {
			t.Fatalf("pmC.Start: %v", err)
		}

		// Both A and B already hold a1 BEFORE C connects (C missed initial gossip).
		a1 := buildSignedUserSendAt(t, envB, alice, bob.addr, types.ZeroHashHeight, dm3.Momentum.Identifier(), 21_000, 1)
		if err := pmA.AdmitAccountBlock(ctx, a1); err != nil {
			t.Fatalf("pmA admit a1: %v", err)
		}
		if err := pmB.AdmitAccountBlock(ctx, a1.Copy()); err != nil {
			t.Fatalf("pmB admit a1: %v", err)
		}

		// Connect A <-> B and B <-> C (linear topology; A and C are NOT directly connected).
		pAB1, rwAB1, pAB2, rwAB2, closeAB := newMemPipe(makeNodeID(8801), makeNodeID(8802))
		pBC1, rwBC1, pBC2, rwBC2, closeBC := newMemPipe(makeNodeID(8803), makeNodeID(8804))
		tg := common.NewTaskGroup(ctx)
		tg.Go(func(_ context.Context) { _ = pmA.HandlePeer(pAB2, rwAB1) })
		tg.Go(func(_ context.Context) { _ = pmB.HandlePeer(pAB1, rwAB2) })
		tg.Go(func(_ context.Context) { _ = pmB.HandlePeer(pBC2, rwBC1) })
		tg.Go(func(_ context.Context) { _ = pmC.HandlePeer(pBC1, rwBC2) })
		defer func() {
			closeAB()
			closeBC()
			pmA.Stop()
			pmB.Stop()
			pmC.Stop()
			tg.Stop()
		}()
		waitCondition(t, 3*time.Second, "A<->B<->C handshakes", func() bool {
			return pmA.PeerCount() == 1 && pmB.PeerCount() == 2 && pmC.PeerCount() == 1
		})

		// A sends duplicate a1 to B -> B suppresses it without relaying immediately to C.
		pmA.BroadcastTxs([]*nom.AccountBlock{a1})
		time.Sleep(80 * time.Millisecond)
		if envC.ap.HasUncommittedBlocks(alice.addr) {
			t.Fatal("B unexpectedly echoed already-held duplicate a1 to C")
		}

		// Advance EMPTY M4 and M5 (produced by C which does not hold a1 yet; age = 2 >= RebroadcastMinPendingMomentums):
		// B's own rebroadcaster wakes and heals C automatically!
		dm4, _ := produceDPMomentumFromPool(t, envC, vars)
		dm5, _ := produceDPMomentumFromPool(t, envC, vars)
		importDMsToEnv(t, pmA, dm4, dm5)
		importDMsToEnv(t, pmB, dm4, dm5)

		waitCondition(t, 5*time.Second, "B's rebroadcaster heals C with a1", func() bool {
			return envC.ap.HasUncommittedBlock(alice.addr, a1.Identifier())
		})
	})
}

// TestRebroadcastLifetimeAttemptCapAcrossHighAccountCount verifies that storing
// lifetime attempt counters directly on AccountPool uncommitted entries enforces
// MaxRebroadcastAttempts (16) even when >4,096 distinct uncommitted user accounts
// are present without TTL eviction (pre-DP), preventing attempt-budget erasure.
func TestRebroadcastLifetimeAttemptCapAcrossHighAccountCount(t *testing.T) {
	const numAccounts = 5000 // > former MaxRebroadcastTrackedTxs (4096)

	// Pure pre-DP env (no DynamicPlasmaSpork -> no automatic TTL eviction).
	env := newProtoTestEnvWith(t, nil, protoTestEnvOptions{})
	defer env.close()
	pm := newDPLivenessPM(t, env)
	probe := attachProbePeer(t, pm, env, 8850, 2048)
	defer func() {
		pm.Stop()
		probe.close()
	}()

	var bob types.Address
	bob[0], bob[19] = types.UserAddrByte, 0xee
	ma := env.genesis.Identifier()

	// Seed 5,000 distinct 1-block uncommitted user accounts directly into AccountPool.
	addrs := make([]types.Address, numAccounts)
	for i := 0; i < numAccounts; i++ {
		var addr types.Address
		addr[0] = types.UserAddrByte
		addr[18] = byte((i + 1) >> 8)
		addr[19] = byte(i + 1)
		addrs[i] = addr
		blk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      env.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			Height:               1,
			MomentumAcknowledged: ma,
			Address:              addr,
			ToAddress:            bob,
			Amount:               common.FromUint64(1),
			TokenStandard:        types.ZnnTokenStandard,
			FusedPlasma:          pow.AccountBlockBasePlasma,
			BasePlasma:           pow.AccountBlockBasePlasma,
			TotalPlasma:          pow.AccountBlockBasePlasma,
		}
		blk.Hash = blk.ComputeHash()
		if err := env.ap.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: blk}, false, 1000, 1000); err != nil {
			t.Fatalf("seed account %d: %v", i, err)
		}
	}

	// Pre-populate 15 lifetime attempts on every account head (just 1 attempt short
	// of MaxRebroadcastAttempts=16), then advance past both RebroadcastMinPendingMomentumsPreDP
	// and RebroadcastMaxCooldownMomentums so all 5,000 accounts are eligible for their
	// 16th and FINAL attempt across 5000/64 = 79 rotating passes!
	refs := make([]chain.UncommittedHeadRef, numAccounts)
	for i, addr := range addrs {
		p, ok := env.ap.PeekUncommittedUserHead(addr)
		if !ok {
			t.Fatalf("missing seeded head for account %d", i)
		}
		refs[i] = chain.UncommittedHeadRef{Address: addr, Hash: p.Hash}
	}
	for attempt := 0; attempt < int(protocol.MaxRebroadcastAttempts)-1; attempt++ {
		env.ap.RecordUncommittedHeadRebroadcasts(refs, 1, protocol.MaxRebroadcastAttempts)
	}

	// Advance 25 pre-DP momentums (> MaxCooldown=24 and > MinPendingPreDP=6).
	for h := 0; h < int(protocol.RebroadcastMaxCooldownMomentums)+2; h++ {
		env.mp.AcquireInsert()
		ms, rel := env.mp.GetFrontierMomentumStore()
		prev, _ := ms.Frontier()
		cand := &nom.Momentum{
			Version:         env.params.Config().MomentumVersionV1,
			ChainIdentifier: env.params.ChainIdentifier(),
			PreviousHash:    prev.Hash,
			Height:          prev.Height + 1,
			TimestampUnix:   prev.TimestampUnix + 10,
			PublicKey:       append([]byte(nil), env.producer.pub...),
		}
		tx, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand}, supervisor.ApplyMomentumOptions{
			NowUnix: uint64(env.clock.Now().Unix()), BuildChangesHash: true, StoreLoader: env.mp.GetMomentumStoreAt,
		})
		rel()
		if err != nil {
			env.mp.ReleaseInsert()
			t.Fatalf("ApplyMomentum h=%d: %v", cand.Height, err)
		}
		m := tx.Detailed.Momentum
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])
		ev, err := env.mp.AddMomentumTransactionDeferred(tx)
		env.mp.ReleaseInsert()
		if err != nil {
			t.Fatalf("commit h=%d: %v", m.Height, err)
		}
		ev.Notify()
	}

	// Rotate through all 5,000 accounts (64/pass -> 79 passes total).
	// Total blocks sent across the entire rotation MUST equal EXACTLY 5,000
	// (one final 16th attempt each), and subsequent passes MUST send 0 forever!
	totalSent := 0
	for pass := 0; pass < 90; pass++ {
		n := pm.RebroadcastEligibleTxs()
		totalSent += n
		// Wait for the peer writer goroutine to drain this pass's frames from
		// BroadcastQueue so tight consecutive pre-DP passes (64 single-block
		// frames/pass) do not transiently saturate the 50% soft headroom cap on
		// slow CI runners.
		got := 0
		drainDeadline := time.After(5 * time.Second)
		for got < n {
			select {
			case msg := <-probe.out:
				if msg.Code == protocol.TxMsg {
					blks, err := protocol.DecodeTxMsg(msg.Payload)
					if err != nil {
						t.Fatalf("pass %d DecodeTxMsg: %v", pass, err)
					}
					got += len(blks)
				}
			case <-drainDeadline:
				t.Fatalf("pass %d timed out draining rebroadcast frames: got %d/%d", pass, got, n)
			}
		}
		if n == 0 {
			break
		}
	}
	if totalSent != numAccounts {
		t.Fatalf("total 16th-attempt blocks sent across %d accounts = %d, want exact %d", numAccounts, totalSent, numAccounts)
	}

	// Advance another 30 momentums (past max cooldown) and confirm ZERO blocks are
	// ever re-broadcast again (no budget erasure across 5,000 accounts)!
	for h := 0; h < 30; h++ {
		env.mp.AcquireInsert()
		ms, rel := env.mp.GetFrontierMomentumStore()
		prev, _ := ms.Frontier()
		cand := &nom.Momentum{
			Version:         env.params.Config().MomentumVersionV1,
			ChainIdentifier: env.params.ChainIdentifier(),
			PreviousHash:    prev.Hash,
			Height:          prev.Height + 1,
			TimestampUnix:   prev.TimestampUnix + 10,
			PublicKey:       append([]byte(nil), env.producer.pub...),
		}
		tx, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand}, supervisor.ApplyMomentumOptions{
			NowUnix: uint64(env.clock.Now().Unix()), BuildChangesHash: true, StoreLoader: env.mp.GetMomentumStoreAt,
		})
		rel()
		if err != nil {
			env.mp.ReleaseInsert()
			t.Fatalf("ApplyMomentum post-cap: %v", err)
		}
		m := tx.Detailed.Momentum
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])
		ev, err := env.mp.AddMomentumTransactionDeferred(tx)
		env.mp.ReleaseInsert()
		if err != nil {
			t.Fatalf("commit post-cap: %v", err)
		}
		ev.Notify()
	}
	if got := pm.RebroadcastEligibleTxs(); got != 0 {
		t.Fatalf("post-cap RebroadcastEligibleTxs() across %d accounts = %d, want 0 (attempt cap violated!)", numAccounts, got)
	}
}

// TestRebroadcastOversizedHeadDoesNotStarveOtherAccounts verifies that an
// oversized pre-DP head block (> MaxRebroadcastBytesPerPass = 256 KiB, e.g.
// large Bridge.SetNetwork JSON metadata) ordered first is skipped without
// prematurely ending the pass or starving smaller eligible accounts behind it.
func TestRebroadcastOversizedHeadDoesNotStarveOtherAccounts(t *testing.T) {
	env := newProtoTestEnvWith(t, nil, protoTestEnvOptions{})
	defer env.close()
	pm := newDPLivenessPM(t, env)
	probe := attachProbePeer(t, pm, env, 8860, 32)
	defer func() {
		pm.Stop()
		probe.close()
	}()

	var bigAddr, smallAddr, bob types.Address
	bigAddr[0], bigAddr[19] = types.UserAddrByte, 0x01 // sorts BEFORE smallAddr!
	smallAddr[0], smallAddr[19] = types.UserAddrByte, 0x02
	bob[0], bob[19] = types.UserAddrByte, 0xee
	ma := env.genesis.Identifier()

	hugeData := make([]byte, protocol.MaxRebroadcastBytesPerPass+1024)
	hugeBlk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: ma,
		Address:              bigAddr,
		ToAddress:            types.BridgeContract,
		Data:                 hugeData,
		FusedPlasma:          pow.EmbeddedSimplePlasma,
		BasePlasma:           pow.EmbeddedSimplePlasma,
		TotalPlasma:          pow.EmbeddedSimplePlasma,
	}
	hugeBlk.Hash = hugeBlk.ComputeHash()

	smallBlk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: ma,
		Address:              smallAddr,
		ToAddress:            bob,
		Amount:               common.FromUint64(1),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          pow.AccountBlockBasePlasma,
		BasePlasma:           pow.AccountBlockBasePlasma,
		TotalPlasma:          pow.AccountBlockBasePlasma,
	}
	smallBlk.Hash = smallBlk.ComputeHash()

	if err := env.ap.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: hugeBlk}, false, 1000, 1000); err != nil {
		t.Fatalf("seed hugeBlk: %v", err)
	}
	if err := env.ap.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: smallBlk}, false, 1000, 1000); err != nil {
		t.Fatalf("seed smallBlk: %v", err)
	}

	// Advance past RebroadcastMinPendingMomentumsPreDP (6).
	for h := uint64(0); h < protocol.RebroadcastMinPendingMomentumsPreDP; h++ {
		env.mp.AcquireInsert()
		ms, rel := env.mp.GetFrontierMomentumStore()
		prev, _ := ms.Frontier()
		cand := &nom.Momentum{
			Version:         env.params.Config().MomentumVersionV1,
			ChainIdentifier: env.params.ChainIdentifier(),
			PreviousHash:    prev.Hash,
			Height:          prev.Height + 1,
			TimestampUnix:   prev.TimestampUnix + 10,
			PublicKey:       append([]byte(nil), env.producer.pub...),
		}
		tx, err := env.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{Momentum: cand}, supervisor.ApplyMomentumOptions{
			NowUnix: uint64(env.clock.Now().Unix()), BuildChangesHash: true, StoreLoader: env.mp.GetMomentumStoreAt,
		})
		rel()
		if err != nil {
			env.mp.ReleaseInsert()
			t.Fatalf("ApplyMomentum: %v", err)
		}
		m := tx.Detailed.Momentum
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(env.producer.priv, m.Hash[:])
		ev, err := env.mp.AddMomentumTransactionDeferred(tx)
		env.mp.ReleaseInsert()
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
		ev.Notify()
	}

	// Oversized bigAddr MUST be skipped without terminating the pass; smallAddr MUST be sent!
	if got := pm.RebroadcastEligibleTxs(); got != 1 {
		t.Fatalf("RebroadcastEligibleTxs() with oversized leading head = %d, want 1 (smallBlk)", got)
	}
	blks := readNextTxMsg(t, probe.out)
	if len(blks) != 1 || blks[0].Hash != smallBlk.Hash {
		t.Fatalf("re-broadcast blocks = %v, want [smallBlk]", blks)
	}
}
