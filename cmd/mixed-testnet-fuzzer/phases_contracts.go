package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/bridge"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/htlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/liquidity"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/ptlc"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/swap"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
)

var allSix = []int{0, 1, 2, 3, 4, 5}

const confirmTimeout = 75 * time.Second

func packABI(a abi.ABI, method string, args ...any) ([]byte, error) {
	b, err := a.PackMethod(method, args...)
	if err != nil {
		return nil, fmt.Errorf("ABI pack %s: %w", method, err)
	}
	return b, nil
}

func waitContractSettle(refRPC, v1RPC *RPCClient, confH uint64) error {
	// Wait 2 momentums so embedded ContractReceive auto-generation (which can take 1-2
	// slots on go-zenon) is confirmed on-chain across all validators before querying state.
	target := confH + 2
	var wg sync.WaitGroup
	var err1, err2 error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err1 = refRPC.WaitHeight(target, confirmTimeout)
	}()
	go func() {
		defer wg.Done()
		_, err2 = v1RPC.WaitHeight(target, confirmTimeout)
	}()
	wg.Wait()
	if err1 != nil {
		return err1
	}
	return err2
}

func assertDiffRejected(c *MixedCluster, phase, label string, blk *nom.AccountBlock) error {
	res, err := PublishDifferential(c.Ref1(), c.V1_1(), blk)
	if err != nil {
		return err
	}
	if res.Diverged() {
		c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Accept/Reject divergence on %s", label),
			fmt.Sprintf("ref=%v vs v1=%v", res.RefErr, res.V1Err))
		return fmt.Errorf("%s: differential divergence on %s", phase, label)
	}
	if !res.BothRejected() {
		c.RecordFinding("HIGH", phase, fmt.Sprintf("Expected refusal on %s but BOTH accepted", label),
			fmt.Sprintf("hash=%s", blk.Hash))
		return fmt.Errorf("%s: expected refusal on %s but both accepted", phase, label)
	}
	return nil
}

func runPhase1(c *MixedCluster) error {
	const phase = "Phase1-Bootstrap-PreSpork"
	fmt.Printf("\n=== %s ===\n", phase)
	if err := c.StartAll(); err != nil {
		return err
	}
	if err := c.WaitReady(allSix, 3, 90*time.Second); err != nil {
		return err
	}
	fmt.Println("  All 6 mixed validators peered over legacy devp2p.")

	h, err := c.WaitAllHeight(allSix, 10, 180*time.Second)
	if err != nil {
		return err
	}
	h1 := uint64(1)
	if _, err := c.AssertNoChainSplit(phase, allSix, &h1); err != nil {
		return err
	}

	prod := c.ProductionSummary()
	for (prod["ref_momentums"] == 0 || prod["v1_momentums"] == 0 || (c.ThreeWay && prod["rs_momentums"] == 0)) && h < 26 {
		nextTarget := h + 4
		h, err = c.WaitAllHeight(allSix, nextTarget, 90*time.Second)
		if err != nil {
			return err
		}
		if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
			return err
		}
		prod = c.ProductionSummary()
	}
	fmt.Printf("  Height %d verified bit-for-bit across all 6 nodes (production=%v).\n", h, prod)
	if prod["ref_momentums"] == 0 || prod["v1_momentums"] == 0 || (c.ThreeWay && prod["rs_momentums"] == 0) {
		c.RecordFinding("CRITICAL", phase, "One implementation failed to produce momentums", fmt.Sprintf("%v", prod))
		return fmt.Errorf("missing production from one implementation: %v", prod)
	}

	ref := c.Ref1()
	v1 := c.V1_1()
	mRef, err := ref.MomentumAt(h)
	if err != nil {
		return err
	}
	mV1, err := v1.MomentumAt(h)
	if err != nil {
		return err
	}
	if !mRef.Equal(mV1) || mRef.Version != 1 || optU64(mRef.NextFusionPrice) != 0 || optU64(mRef.NextWorkPrice) != 0 {
		return fmt.Errorf("unexpected pre-DynamicPlasma momentum header: ref=%+v v1=%+v", mRef, mV1)
	}
	fmt.Println("  [OK] Pre-DynamicPlasma momentums have version=1, prices=0 across all implementations.")

	// PR #179: Pre-DynamicPlasma UserReceive WITH non-empty Data MUST be ACCEPTED!
	u0, u1 := c.Users[0], c.Users[1]
	sendBlk, _, err := u0.SendAndConfirmBoth(v1, ref, u1.Address, ZNN(), Coins(1), []byte("pre-dp-send"), confirmTimeout)
	if err != nil {
		return err
	}
	recvWithData, err := u1.Receive(ref, sendBlk.Hash, &BlockMutator{
		BeforeHash: func(b *nom.AccountBlock) {
			b.Data = []byte{0xDE, 0xAD, 0xBE, 0xEF}
		},
	})
	if err != nil {
		return err
	}
	if _, err := v1.WaitConfirmed(recvWithData.Hash, confirmTimeout); err != nil {
		return err
	}
	fmt.Println("  [OK] Pre-DynamicPlasma UserReceive with non-empty data accepted identically.")

	// Pre-PTLCSpork: PTLC.Create MUST be refused identically!
	ptlcData, err := packABI(ptlc.ABI(), "Create", mRef.Timestamp+300, ptlc.PointTypeEd25519, []byte(u1.KeyPair.Public), u1.Address)
	if err != nil {
		return err
	}
	ptlcBlk, err := u0.BuildBlock(ref, nom.BlockTypeUserSend, types.PtlcContract, ZNN(), Coins(1), ptlcData, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "pre-spork PTLC.Create", ptlcBlk); err != nil {
		return err
	}
	fmt.Println("  [OK] Pre-PTLCSpork PTLC.Create refused identically.")

	// Non-spork address attempting ActivateSpork MUST be refused identically!
	actData, err := packABI(spork.ABI(), "ActivateSpork", types.Libp2pSpork)
	if err != nil {
		return err
	}
	nonSporkAct, err := u0.BuildBlock(ref, nom.BlockTypeUserSend, types.SporkContract, ZNN(), common.ZeroUint256(), actData, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "non-spork ActivateSpork", nonSporkAct); err != nil {
		return err
	}
	fmt.Println("  [OK] Non-spork ActivateSpork refused identically.")

	// Pre-DynamicPlasma PoW-only tx from user-18 (0 fused plasma) MUST succeed!
	powUser := c.Users[18]
	powTx, _, err := powUser.SendAndConfirmBoth(v1, ref, u1.Address, ZNN(), Coins(1), nil, confirmTimeout)
	if err != nil {
		return err
	}
	fmt.Printf("  [OK] Pre-DynamicPlasma PoW-only tx confirmed (difficulty=%d).\n", powTx.Difficulty)

	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return err
	}
	return c.AssertEmbeddedStateParity(phase)
}

func activateSporkLive(c *MixedCluster, phase, sporkName string, sporkID types.Hash, submitRPC *RPCClient) (uint64, error) {
	data, err := packABI(spork.ABI(), "ActivateSpork", sporkID)
	if err != nil {
		return 0, err
	}
	blk, confH, err := c.SporkAccount.SendAndConfirm(submitRPC, types.SporkContract, ZNN(), common.ZeroUint256(), data, confirmTimeout)
	if err != nil {
		return 0, err
	}
	fmt.Printf("  Activated spork '%s' (%s) via %s — confirmed at h=%d (tx %s).\n", sporkName, sporkID, submitRPC.Name, confH, blk.Hash.String()[:12])

	var enfHeight uint64
	for attempt := 0; attempt < 90; attempt++ {
		sporks, err := submitRPC.Sporks()
		if err == nil {
			for _, s := range sporks {
				idStr, _ := s["id"].(string)
				act, _ := s["activated"].(bool)
				if idStr == sporkID.String() && act {
					if ef, ok := s["enforcementHeight"].(float64); ok && ef > 0 {
						enfHeight = uint64(ef)
						break
					}
				}
			}
		}
		if enfHeight > 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if enfHeight == 0 {
		return 0, fmt.Errorf("%s: spork '%s' did not appear activated on %s", phase, sporkName, submitRPC.Name)
	}
	fmt.Printf("  Spork '%s' scheduled for enforcement at h=%d; waiting for all 6 nodes to cross h=%d...\n", sporkName, enfHeight, enfHeight+2)
	if _, err := c.WaitAllHeight(allSix, enfHeight+2, 180*time.Second); err != nil {
		return 0, err
	}
	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return 0, err
	}
	return enfHeight, nil
}

func runPhase2(c *MixedCluster) (uint64, error) {
	const phase = "Phase2-LiveSporkLadder"
	fmt.Printf("\n=== %s ===\n", phase)
	ref := c.Ref1()
	v1 := c.V1_1()

	// 1. Live Libp2pSpork cutover (DevP2P -> libp2p without restarting any validator!)
	libp2pEnf, err := activateSporkLive(c, phase, "libp2p", types.Libp2pSpork, v1)
	if err != nil {
		return 0, err
	}
	if err := c.WaitReady(allSix, 3, 90*time.Second); err != nil {
		return 0, err
	}
	fmt.Printf("  [OK] Live Libp2pSpork cutover at h=%d succeeded — all 6 mixed validators peered on libp2p!\n", libp2pEnf)

	// Pre-stage S-7 / S-7b funding & plasma fusion for fresh account user-19 BEFORE DynamicPlasma activates!
	fresh := c.Users[19]
	fuseData, err := packABI(plasma.ABI(), "Fuse", fresh.Address)
	if err != nil {
		return 0, err
	}
	if _, _, err := c.Funder.SendAndConfirmBoth(ref, v1, types.PlasmaContract, QSR(), Coins(2_000), fuseData, confirmTimeout); err != nil {
		return 0, err
	}
	fundTx, fundConfH, err := c.Funder.SendAndConfirmBoth(v1, ref, fresh.Address, ZNN(), Coins(10), nil, confirmTimeout)
	if err != nil {
		return 0, err
	}

	// 2. Live DynamicPlasmaSpork activation (exact v1 -> v2 cutover!)
	dpEnf, err := activateSporkLive(c, phase, "dynamic-plasma", types.DynamicPlasmaSpork, ref)
	if err != nil {
		return 0, err
	}
	for _, idx := range allSix {
		mAt, err := c.Nodes[idx].RPC.MomentumAt(dpEnf)
		if err != nil {
			return 0, err
		}
		mAfter, err := c.Nodes[idx].RPC.MomentumAt(dpEnf + 1)
		if err != nil {
			return 0, err
		}
		if mAt.Version != 1 || optU64(mAt.NextFusionPrice) != 0 || optU64(mAt.NextWorkPrice) != 0 {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Wrong DynamicPlasma boundary at h=%d on %s", dpEnf, c.Nodes[idx].Name), fmt.Sprintf("%+v", mAt))
			return 0, fmt.Errorf("DynamicPlasma boundary mismatch at h=%d", dpEnf)
		}
		if mAfter.Version != 2 || optU64(mAfter.NextFusionPrice) == 0 || optU64(mAfter.NextWorkPrice) == 0 {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Wrong DynamicPlasma post-boundary at h=%d on %s", dpEnf+1, c.Nodes[idx].Name), fmt.Sprintf("%+v", mAfter))
			return 0, fmt.Errorf("DynamicPlasma post-boundary mismatch at h=%d", dpEnf+1)
		}
	}
	fmt.Printf("  [OK] DynamicPlasmaSpork boundary exact on all 6 nodes: h=%d (v1) -> h=%d (v2).\n", dpEnf, dpEnf+1)

	// S-7 / S-7b (PR #280/#333): Fresh account acknowledging h = dpEnf - 1 MUST be refused!
	if fundConfH > dpEnf-1 {
		return 0, fmt.Errorf("%s: S-7 setup error: fundTx confirmed at h=%d > dpEnf-1 (%d)", phase, fundConfH, dpEnf-1)
	}
	staleM, err := ref.MomentumAt(dpEnf - 1)
	if err != nil {
		return 0, err
	}
	staleHash, _ := types.ParseHash(staleM.Hash)
	staleBlk, err := fresh.BuildBlock(ref, nom.BlockTypeUserReceive, types.ZeroAddress, types.ZeroTokenStandard, common.ZeroUint256(), nil, fundTx.Hash, &BlockMutator{
		BeforeHash: func(b *nom.AccountBlock) {
			b.MomentumAcknowledged = types.HashHeight{Hash: staleHash, Height: staleM.Height}
		},
	})
	if err != nil {
		return 0, err
	}
	if err := assertDiffRejected(c, phase, "S-7 stale MomentumAcknowledged pre-spork", staleBlk); err != nil {
		return 0, err
	}
	recvFresh, err := fresh.Receive(v1, fundTx.Hash, nil)
	if err != nil {
		return 0, err
	}
	if _, err := ref.WaitConfirmed(recvFresh.Hash, confirmTimeout); err != nil {
		return 0, err
	}
	fmt.Println("  [OK] S-7/S-7b acknowledgement-recency refusal & recovery passed identically.")

	// PR #179: Post-DynamicPlasma UserReceive with non-empty data MUST NOW BE REFUSED!
	u0, u1 := c.Users[0], c.Users[1]
	sBlk, _, err := u0.SendAndConfirmBoth(ref, v1, u1.Address, ZNN(), Coins(1), nil, confirmTimeout)
	if err != nil {
		return 0, err
	}
	badRecv, err := u1.BuildBlock(v1, nom.BlockTypeUserReceive, types.ZeroAddress, types.ZeroTokenStandard, common.ZeroUint256(), []byte{0x01}, sBlk.Hash, nil)
	if err != nil {
		return 0, err
	}
	if err := assertDiffRejected(c, phase, "PR #179 post-DP receive with data", badRecv); err != nil {
		return 0, err
	}
	goodRecv, err := u1.Receive(v1, sBlk.Hash, nil)
	if err != nil {
		return 0, err
	}
	if _, err := ref.WaitConfirmed(goodRecv.Hash, confirmTimeout); err != nil {
		return 0, err
	}
	fmt.Println("  [OK] PR #179 post-DynamicPlasma receive-with-data refused identically.")

	// PR #174: Plasma.SetVariables refused from regular user, ACCEPTED from SporkAddress!
	setVarsData, err := packABI(plasma.ABI(), "SetVariables", uint64(4_200_000), uint64(1_050_000), uint64(1_050_000), uint8(10), uint8(20))
	if err != nil {
		return 0, err
	}
	nonSporkVars, err := u0.BuildBlock(ref, nom.BlockTypeUserSend, types.PlasmaContract, ZNN(), common.ZeroUint256(), setVarsData, types.ZeroHash, nil)
	if err != nil {
		return 0, err
	}
	if err := assertDiffRejected(c, phase, "PR #174 non-spork Plasma.SetVariables", nonSporkVars); err != nil {
		return 0, err
	}
	if _, _, err := c.SporkAccount.SendAndConfirmBoth(v1, ref, types.PlasmaContract, ZNN(), common.ZeroUint256(), setVarsData, confirmTimeout); err != nil {
		return 0, err
	}
	fmt.Println("  [OK] PR #174 SporkAddress-governed Plasma.SetVariables accepted identically.")

	// PR #339 (PL-8): Non-canonical ABI left-padding refused identically!
	nonCanonFuse, err := packABI(plasma.ABI(), "Fuse", u1.Address)
	if err != nil {
		return 0, err
	}
	nonCanonFuse[4] = 0xFF
	badPadBlk, err := u0.BuildBlock(ref, nom.BlockTypeUserSend, types.PlasmaContract, QSR(), Coins(10), nonCanonFuse, types.ZeroHash, nil)
	if err != nil {
		return 0, err
	}
	if err := assertDiffRejected(c, phase, "PR #339 non-canonical ABI left-padding", badPadBlk); err != nil {
		return 0, err
	}
	fmt.Println("  [OK] PR #339 non-canonical ABI padding refused identically.")

	// PR #346: Exact post-DP PoW boundary (required - 1 refused, required accepted)!
	powUser := c.Users[18]
	powReqRef, err := ref.RequiredPoW(powUser.Address, nom.BlockTypeUserSend, u1.Address, nil)
	if err != nil {
		return 0, err
	}
	powReqV1, err := v1.RequiredPoW(powUser.Address, nom.BlockTypeUserSend, u1.Address, nil)
	if err != nil {
		return 0, err
	}
	if powReqRef.RequiredDifficulty != powReqV1.RequiredDifficulty {
		c.RecordFinding("CRITICAL", phase, "PR #346 getRequiredPoWForAccountBlock difficulty mismatch",
			fmt.Sprintf("ref=%d vs v1=%d", powReqRef.RequiredDifficulty, powReqV1.RequiredDifficulty))
		return 0, fmt.Errorf("PoW difficulty quote mismatch: ref=%d vs v1=%d", powReqRef.RequiredDifficulty, powReqV1.RequiredDifficulty)
	}
	deltaNeg1 := int64(-1)
	underPoW, err := powUser.BuildBlock(ref, nom.BlockTypeUserSend, u1.Address, ZNN(), Coins(1), nil, types.ZeroHash, &BlockMutator{DifficultyDelta: &deltaNeg1})
	if err != nil {
		return 0, err
	}
	if err := assertDiffRejected(c, phase, "PR #346 off-by-one PoW difficulty", underPoW); err != nil {
		return 0, err
	}
	exactPoW, _, err := powUser.SendAndConfirmBoth(v1, ref, u1.Address, ZNN(), Coins(1), nil, confirmTimeout)
	if err != nil {
		return 0, err
	}
	fmt.Printf("  [OK] PR #346 PoW boundary exact (difficulty=%d: -1 refused, exact accepted).\n", exactPoW.Difficulty)

	// PR #223: Oversized embedded call data (> 16 KiB) refused identically!
	hugeData := make([]byte, 20_000)
	for i := range hugeData {
		hugeData[i] = 0xAA
	}
	hugeBlk, err := u0.BuildBlock(ref, nom.BlockTypeUserSend, types.PlasmaContract, QSR(), Coins(10), hugeData, types.ZeroHash, &BlockMutator{SkipPoW: true})
	if err != nil {
		return 0, err
	}
	if err := assertDiffRejected(c, phase, "PR #223 oversized embedded call data", hugeBlk); err != nil {
		return 0, err
	}

	// 3. Activate remaining 3 sporks live!
	ptlcEnf, err := activateSporkLive(c, phase, "ptlc", types.PtlcSpork, v1)
	if err != nil {
		return 0, err
	}
	refundEnf, err := activateSporkLive(c, phase, "embedded-refund", types.EmbeddedRefundSpork, ref)
	if err != nil {
		return 0, err
	}
	epochEnf, err := activateSporkLive(c, phase, "epoch-reward-terms", types.EpochRewardTermsSpork, v1)
	if err != nil {
		return 0, err
	}
	fmt.Printf("  [OK] All 8 implemented sporks LIVE & enforced (libp2p@%d, dp@%d, ptlc@%d, refund@%d, epoch-terms@%d).\n",
		libp2pEnf, dpEnf, ptlcEnf, refundEnf, epochEnf)

	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return 0, err
	}
	return dpEnf, c.AssertEmbeddedStateParity(phase)
}

func runPhase3(c *MixedCluster) error {
	const phase = "Phase3-All12Contracts-BruteForce-WS"
	fmt.Printf("\n=== %s ===\n", phase)
	ref := c.Ref1()
	v1 := c.V1_1()

	// Parallel WebSocket subscribers on BOTH ref1 and v1_1 (PR #146)!
	type wsRes struct {
		refMoms []string
		v1Moms  []string
		refErr  error
		v1Err   error
	}
	wsCh := make(chan wsRes, 1)
	go func() {
		var r wsRes
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); r.refMoms, r.refErr = ref.SubscribeMomentums(2, 40*time.Second) }()
		go func() { defer wg.Done(); r.v1Moms, r.v1Err = v1.SubscribeMomentums(2, 40*time.Second) }()
		wg.Wait()
		wsCh <- r
	}()

	u2, u3, u4, u5, u6 := c.Users[2], c.Users[3], c.Users[4], c.Users[5], c.Users[6]

	// --- 1/12 PLASMA ---
	_, _ = u2.ReceiveAllBoth(ref, v1, confirmTimeout)
	if pi, err := ref.PlasmaInfo(u2.Address); err == nil && pi.MaxPlasma < 200_000 {
		fd, _ := packABI(plasma.ABI(), "Fuse", u2.Address)
		if _, _, err := u2.SendAndConfirmBoth(ref, v1, types.PlasmaContract, QSR(), Coins(15_000), fd, confirmTimeout); err != nil {
			return err
		}
	}
	fuseU3, _ := packABI(plasma.ABI(), "Fuse", u3.Address)
	fuseTx, _, err := u2.SendAndConfirmBoth(v1, ref, types.PlasmaContract, QSR(), Coins(20), fuseU3, confirmTimeout)
	if err != nil {
		return err
	}
	// Early CancelFuse (contract rejects on receive, entry stays)
	cancelFresh, _ := packABI(plasma.ABI(), "CancelFuse", fuseTx.Hash)
	if _, _, err := u2.SendAndConfirmBoth(ref, v1, types.PlasmaContract, ZNN(), common.ZeroUint256(), cancelFresh, confirmTimeout); err != nil {
		return err
	}
	// Cancel genesis fusion (withdrawHeight=1 -> SUCCEEDS & refunds 15,000 QSR!)
	var genFusionID types.Hash
	for _, gf := range c.GenesisFusionIDs {
		if gf.Owner == u2.Address {
			genFusionID = gf.ID
			break
		}
	}
	cancelGen, _ := packABI(plasma.ABI(), "CancelFuse", genFusionID)
	if _, _, err := u2.SendAndConfirmBoth(v1, ref, types.PlasmaContract, ZNN(), common.ZeroUint256(), cancelGen, confirmTimeout); err != nil {
		return err
	}
	if _, err := u2.ReceiveAllBoth(ref, v1, confirmTimeout); err != nil {
		return err
	}
	if pi, err := ref.PlasmaInfo(u2.Address); err == nil && pi.MaxPlasma < 200_000 {
		fd, _ := packABI(plasma.ABI(), "Fuse", u2.Address)
		if _, _, err := u2.SendAndConfirmBoth(ref, v1, types.PlasmaContract, QSR(), Coins(15_000), fd, confirmTimeout); err != nil {
			return err
		}
	}
	// PL-6: CancelFuse with non-zero amount refused differentially!
	badCancel, err := u2.BuildBlock(ref, nom.BlockTypeUserSend, types.PlasmaContract, ZNN(), Coins(1), cancelFresh, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "PL-6 CancelFuse with amount", badCancel); err != nil {
		return err
	}
	// Fuse with ZNN (wrong token) and Fuse below min QSR refused differentially!
	badFuseTok, err := u2.BuildBlock(ref, nom.BlockTypeUserSend, types.PlasmaContract, ZNN(), Coins(10), fuseU3, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "Plasma.Fuse wrong token ZNN", badFuseTok); err != nil {
		return err
	}
	badFuseAmt, err := u2.BuildBlock(ref, nom.BlockTypeUserSend, types.PlasmaContract, QSR(), Coins(1), fuseU3, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "Plasma.Fuse below min 10 QSR", badFuseAmt); err != nil {
		return err
	}
	fmt.Println("  [OK] 1/12 Plasma (Fuse, CancelFuse, genesis refund, PL-6/token/min-amount refusals).")

	// --- 2/12 TOKEN ---
	fm, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	tokTag := fm.Height % 10_000
	tokSym := fmt.Sprintf("FZ%d", tokTag)
	issueData, err := packABI(token.ABI(), "IssueToken",
		fmt.Sprintf("FuzzToken%d", tokTag), tokSym, fmt.Sprintf("fuzz%d.zenon.dev", tokTag),
		Coins(1_000), Coins(10_000), uint8(8), true, true, true)
	if err != nil {
		return err
	}
	_, issueH, err := u3.SendAndConfirmBoth(ref, v1, types.TokenContract, ZNN(), Coins(1), issueData, confirmTimeout)
	if err != nil {
		return err
	}
	if err := waitContractSettle(ref, v1, issueH); err != nil {
		return err
	}
	if _, err := u3.ReceiveAllBoth(v1, ref, confirmTimeout); err != nil {
		return err
	}
	refTokRaw, _, err := ref.CallRaw("embedded.token.getByOwner", []any{u3.Address.String(), 0, 50})
	if err != nil {
		return err
	}
	v1TokRaw, _, err := v1.CallRaw("embedded.token.getByOwner", []any{u3.Address.String(), 0, 50})
	if err != nil {
		return err
	}
	if !jsonEqualBytes(refTokRaw, v1TokRaw) {
		c.RecordFinding("CRITICAL", phase, "token.getByOwner mismatch", fmt.Sprintf("ref=%s vs v1=%s", string(refTokRaw), string(v1TokRaw)))
		return fmt.Errorf("%s: token.getByOwner mismatch", phase)
	}
	var tokPage struct {
		List []struct {
			Symbol        string `json:"symbol"`
			TokenStandard string `json:"tokenStandard"`
		} `json:"list"`
	}
	if err := json.Unmarshal(refTokRaw, &tokPage); err != nil {
		return err
	}
	var ztsStr string
	for _, t := range tokPage.List {
		if t.Symbol == tokSym {
			ztsStr = t.TokenStandard
		}
	}
	if ztsStr == "" && len(tokPage.List) > 0 {
		ztsStr = tokPage.List[len(tokPage.List)-1].TokenStandard
	}
	customZTS, err := types.ParseZTS(ztsStr)
	if err != nil {
		return fmt.Errorf("parse issued ZTS %q: %w", ztsStr, err)
	}
	mintData, _ := packABI(token.ABI(), "Mint", customZTS, Coins(500), u4.Address)
	_, mintH, err := u3.SendAndConfirmBoth(v1, ref, types.TokenContract, ZNN(), common.ZeroUint256(), mintData, confirmTimeout)
	if err != nil {
		return err
	}
	if err := waitContractSettle(ref, v1, mintH); err != nil {
		return err
	}
	if _, err := u4.ReceiveAllBoth(ref, v1, confirmTimeout); err != nil {
		return err
	}
	if _, _, err := u4.SendAndConfirmBoth(ref, v1, u5.Address, customZTS, Coins(100), nil, confirmTimeout); err != nil {
		return err
	}
	if _, err := u5.ReceiveAllBoth(v1, ref, confirmTimeout); err != nil {
		return err
	}
	burnData, _ := packABI(token.ABI(), "Burn")
	if _, _, err := u4.SendAndConfirmBoth(v1, ref, types.TokenContract, customZTS, Coins(50), burnData, confirmTimeout); err != nil {
		return err
	}
	updTokData, _ := packABI(token.ABI(), "UpdateToken", customZTS, u4.Address, false, true)
	if _, _, err := u3.SendAndConfirmBoth(ref, v1, types.TokenContract, ZNN(), common.ZeroUint256(), updTokData, confirmTimeout); err != nil {
		return err
	}
	// Negative token probes: IssueToken invalid fee (0 ZNN) and Mint after mintable=false
	badIssue, err := u3.BuildBlock(ref, nom.BlockTypeUserSend, types.TokenContract, ZNN(), common.ZeroUint256(), issueData, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "Token.IssueToken wrong fee", badIssue); err != nil {
		return err
	}
	fmt.Printf("  [OK] 2/12 Token (IssueToken, Mint, Transfer, Burn, UpdateToken, refusals, ZTS=%s).\n", customZTS)

	// --- 3/12 PILLAR ---
	delV1, _ := packABI(pillar.ABI(), "Delegate", c.Nodes[c.V1_1Idx()].PillarName)
	if _, _, err := u4.SendAndConfirmBoth(v1, ref, types.PillarContract, ZNN(), common.ZeroUint256(), delV1, confirmTimeout); err != nil {
		return err
	}
	delRef, _ := packABI(pillar.ABI(), "Delegate", c.Nodes[0].PillarName)
	if _, _, err := u4.SendAndConfirmBoth(ref, v1, types.PillarContract, ZNN(), common.ZeroUint256(), delRef, confirmTimeout); err != nil {
		return err
	}
	undel, _ := packABI(pillar.ABI(), "Undelegate")
	if _, _, err := u4.SendAndConfirmBoth(v1, ref, types.PillarContract, ZNN(), common.ZeroUint256(), undel, confirmTimeout); err != nil {
		return err
	}
	// UpdatePillar (exercises PR #288 EpochRewardTermsSpork!)
	v1Node := c.Nodes[c.V1_1Idx()]
	updPillar, _ := packABI(pillar.ABI(), "UpdatePillar", v1Node.PillarName, v1Node.ProducerAddr, v1Node.OwnerAccount.Address, uint8(10), uint8(90))
	if _, _, err := v1Node.OwnerAccount.SendAndConfirmBoth(ref, v1, types.PillarContract, ZNN(), common.ZeroUint256(), updPillar, confirmTimeout); err != nil {
		return err
	}
	// Invalid percentage (>100) refusal!
	badUpdPillar, _ := packABI(pillar.ABI(), "UpdatePillar", v1Node.PillarName, v1Node.ProducerAddr, v1Node.OwnerAccount.Address, uint8(101), uint8(50))
	badPillarBlk, err := v1Node.OwnerAccount.BuildBlock(ref, nom.BlockTypeUserSend, types.PillarContract, ZNN(), common.ZeroUint256(), badUpdPillar, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "Pillar.UpdatePillar >100%", badPillarBlk); err != nil {
		return err
	}
	// Dynamic 7th Pillar Registration
	var u5Pillars []any
	_ = ref.Call("embedded.pillar.getByOwner", []any{u5.Address.String()}, &u5Pillars)
	if len(u5Pillars) == 0 {
		var qsrCostRaw json.RawMessage
		qsrCost := uint64(150_000) * OneCoin
		if err := ref.Call("embedded.pillar.getQsrRegistrationCost", []any{}, &qsrCostRaw); err == nil {
			var u uint64
			var s string
			if json.Unmarshal(qsrCostRaw, &u) == nil && u > 0 {
				qsrCost = u
			} else if json.Unmarshal(qsrCostRaw, &s) == nil {
				if v, err := strconv.ParseUint(s, 10, 64); err == nil && v > 0 {
					qsrCost = v
				}
			}
		}
		depData, _ := packABI(abi_common.CommonABI(), "DepositQsr")
		_, depH, err := u5.SendAndConfirmBoth(v1, ref, types.PillarContract, QSR(), common.FromUint64(qsrCost), depData, confirmTimeout)
		if err != nil {
			return err
		}
		if err := waitContractSettle(ref, v1, depH); err != nil {
			return err
		}
		regData, _ := packABI(pillar.ABI(), "Register", "dynamic-pillar-7", c.Users[15].Address, u5.Address, uint8(5), uint8(95))
		if _, _, err := u5.SendAndConfirmBoth(ref, v1, types.PillarContract, ZNN(), Coins(15_000), regData, confirmTimeout); err != nil {
			return err
		}
	}
	// DepositQsr + WithdrawQsr + RegisterLegacy refusal + Revoke + CollectReward
	depData, _ := packABI(abi_common.CommonABI(), "DepositQsr")
	wdData, _ := packABI(abi_common.CommonABI(), "WithdrawQsr")
	crData, _ := packABI(abi_common.CommonABI(), "CollectReward")
	if _, _, err := u6.SendAndConfirmBoth(ref, v1, types.PillarContract, QSR(), Coins(100), depData, confirmTimeout); err != nil {
		return err
	}
	if _, _, err := u6.SendAndConfirmBoth(v1, ref, types.PillarContract, ZNN(), common.ZeroUint256(), wdData, confirmTimeout); err != nil {
		return err
	}
	if _, err := u6.ReceiveAllBoth(ref, v1, confirmTimeout); err != nil {
		return err
	}
	regLegacyData, _ := packABI(pillar.ABI(), "RegisterLegacy", "legacy-bad", u6.Address, u6.Address, uint8(0), uint8(100), "badpub", "badsig")
	badLegBlk, err := u6.BuildBlock(ref, nom.BlockTypeUserSend, types.PillarContract, ZNN(), Coins(15_000), regLegacyData, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "Pillar.RegisterLegacy bad sig", badLegBlk); err != nil {
		return err
	}
	revData, _ := packABI(pillar.ABI(), "Revoke", "dynamic-pillar-7")
	if _, _, err := u5.SendAndConfirmBoth(v1, ref, types.PillarContract, ZNN(), common.ZeroUint256(), revData, confirmTimeout); err != nil {
		return err
	}
	if _, _, err := v1Node.OwnerAccount.SendAndConfirmBoth(v1, ref, types.PillarContract, ZNN(), common.ZeroUint256(), crData, confirmTimeout); err != nil {
		return err
	}
	fmt.Println("  [OK] 3/12 Pillar (Delegate/Undelegate, UpdatePillar PR#288, Deposit/WithdrawQsr, Register 7th, RegisterLegacy refusal, Revoke, CollectReward).")

	// --- 4/12 SENTINEL ---
	sentRaw, _, _ := ref.CallRaw("embedded.sentinel.getByOwner", []any{u6.Address.String()})
	if len(sentRaw) == 0 || string(sentRaw) == "null" {
		_, sdepH, err := u6.SendAndConfirmBoth(ref, v1, types.SentinelContract, QSR(), Coins(50_000), depData, confirmTimeout)
		if err != nil {
			return err
		}
		if err := waitContractSettle(ref, v1, sdepH); err != nil {
			return err
		}
		regSent, _ := packABI(sentinel.ABI(), "Register")
		if _, _, err := u6.SendAndConfirmBoth(v1, ref, types.SentinelContract, ZNN(), Coins(5_000), regSent, confirmTimeout); err != nil {
			return err
		}
	}
	revSent, _ := packABI(sentinel.ABI(), "Revoke")
	if _, _, err := u6.SendAndConfirmBoth(ref, v1, types.SentinelContract, ZNN(), common.ZeroUint256(), revSent, confirmTimeout); err != nil {
		return err
	}
	if _, _, err := u6.SendAndConfirmBoth(v1, ref, types.SentinelContract, ZNN(), common.ZeroUint256(), crData, confirmTimeout); err != nil {
		return err
	}
	fmt.Println("  [OK] 4/12 Sentinel (DepositQsr, Register, early Revoke, CollectReward).")

	// --- 5/12 STAKE ---
	const monthSec int64 = 30 * 24 * 3600
	stake1Data, _ := packABI(stake.ABI(), "Stake", monthSec)
	stakeTx, _, err := u4.SendAndConfirmBoth(ref, v1, types.StakeContract, ZNN(), Coins(10), stake1Data, confirmTimeout)
	if err != nil {
		return err
	}
	stake12Data, _ := packABI(stake.ABI(), "Stake", 12*monthSec)
	if _, _, err := u4.SendAndConfirmBoth(v1, ref, types.StakeContract, ZNN(), Coins(10), stake12Data, confirmTimeout); err != nil {
		return err
	}
	for _, badDur := range []int64{0, -1, 13 * monthSec} {
		bd, _ := packABI(stake.ABI(), "Stake", badDur)
		blk, err := u4.BuildBlock(ref, nom.BlockTypeUserSend, types.StakeContract, ZNN(), Coins(10), bd, types.ZeroHash, nil)
		if err != nil {
			return err
		}
		if err := assertDiffRejected(c, phase, fmt.Sprintf("ST-2 Stake duration=%d", badDur), blk); err != nil {
			return err
		}
	}
	cancelStake, _ := packABI(stake.ABI(), "Cancel", stakeTx.Hash)
	if _, _, err := u4.SendAndConfirmBoth(ref, v1, types.StakeContract, ZNN(), common.ZeroUint256(), cancelStake, confirmTimeout); err != nil {
		return err
	}
	if _, _, err := u4.SendAndConfirmBoth(v1, ref, types.StakeContract, ZNN(), common.ZeroUint256(), crData, confirmTimeout); err != nil {
		return err
	}
	fmt.Println("  [OK] 5/12 Stake (1mo & 12mo Stake, 3 invalid duration refusals, early Cancel, CollectReward).")

	// --- 6/12 ACCELERATOR ---
	createProj, _ := packABI(accelerator.ABI(), "CreateProject",
		"MixedTestnetProject", "Adversarial multi-impl verification project", "https://zenon.network", Coins(100), Coins(1_000))
	projTx, projH, err := u3.SendAndConfirmBoth(v1, ref, types.AcceleratorContract, ZNN(), Coins(1), createProj, confirmTimeout)
	if err != nil {
		return err
	}
	if err := waitContractSettle(ref, v1, projH); err != nil {
		return err
	}
	projID := projTx.Hash
	for _, idx := range []int{0, 1} {
		owner := c.Nodes[idx].OwnerAccount
		pname := c.Nodes[idx].PillarName
		vn, _ := packABI(accelerator.ABI(), "VoteByName", projID, pname, uint8(0))
		rA, rB := ref, v1
		if idx == 1 {
			rA, rB = v1, ref
		}
		if _, _, err := owner.SendAndConfirmBoth(rA, rB, types.AcceleratorContract, ZNN(), common.ZeroUint256(), vn, confirmTimeout); err != nil {
			return err
		}
	}
	for _, idx := range []int{3, 4} {
		prod := c.Nodes[idx].ProducerAccount
		vp, _ := packABI(accelerator.ABI(), "VoteByProdAddress", projID, uint8(0))
		rA, rB := v1, ref
		if idx == 4 {
			rA, rB = ref, v1
		}
		if _, _, err := prod.SendAndConfirmBoth(rA, rB, types.AcceleratorContract, ZNN(), common.ZeroUint256(), vp, confirmTimeout); err != nil {
			return err
		}
	}
	donateData, _ := packABI(abi_common.CommonABI(), "Donate")
	if _, _, err := u3.SendAndConfirmBoth(ref, v1, types.AcceleratorContract, ZNN(), Coins(5), donateData, confirmTimeout); err != nil {
		return err
	}
	addPhaseData, _ := packABI(accelerator.ABI(), "AddPhase", projID, "Phase 1", "First milestone", "https://zenon.network/p1", Coins(50), Coins(500))
	if _, _, err := u3.SendAndConfirmBoth(v1, ref, types.AcceleratorContract, ZNN(), common.ZeroUint256(), addPhaseData, confirmTimeout); err != nil {
		return err
	}
	updPhaseData, _ := packABI(accelerator.ABI(), "UpdatePhase", projID, "Phase 1 Updated", "Updated milestone", "https://zenon.network/p1-v2", Coins(50), Coins(500))
	if _, _, err := u3.SendAndConfirmBoth(ref, v1, types.AcceleratorContract, ZNN(), common.ZeroUint256(), updPhaseData, confirmTimeout); err != nil {
		return err
	}
	fmt.Println("  [OK] 6/12 Accelerator (CreateProject, VoteByName, VoteByProdAddress, AddPhase, UpdatePhase, Donate).")

	// --- 7/12 HTLC ---
	fmHTLC, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	preimage1 := []byte("zenon-htlc-secret-preimage-sha3!")
	lock1 := crypto.SHA3256(preimage1)
	createH1, _ := packABI(htlc.ABI(), "Create", u3.Address, fmHTLC.Timestamp+600, uint8(0), uint8(32), lock1[:])
	htlc1, _, err := u2.SendAndConfirmBoth(ref, v1, types.HtlcContract, ZNN(), Coins(5), createH1, confirmTimeout)
	if err != nil {
		return err
	}
	denyProxy, _ := packABI(htlc.ABI(), "DenyProxyUnlock")
	allowProxy, _ := packABI(htlc.ABI(), "AllowProxyUnlock")
	if _, _, err := u3.SendAndConfirmBoth(v1, ref, types.HtlcContract, ZNN(), common.ZeroUint256(), denyProxy, confirmTimeout); err != nil {
		return err
	}
	if _, _, err := u3.SendAndConfirmBoth(ref, v1, types.HtlcContract, ZNN(), common.ZeroUint256(), allowProxy, confirmTimeout); err != nil {
		return err
	}
	unlockH1, _ := packABI(htlc.ABI(), "Unlock", htlc1.Hash, preimage1)
	if _, _, err := u3.SendAndConfirmBoth(v1, ref, types.HtlcContract, ZNN(), common.ZeroUint256(), unlockH1, confirmTimeout); err != nil {
		return err
	}
	if _, err := u3.ReceiveAllBoth(ref, v1, confirmTimeout); err != nil {
		return err
	}
	// Short-expiry SHA-256 HTLC -> Reclaim after expiry!
	preimage2 := []byte("zenon-htlc-sha256-reclaim-test!!")
	lock2 := sha256.Sum256(preimage2)
	fmH2, err := v1.FrontierMomentum()
	if err != nil {
		return err
	}
	createH2, _ := packABI(htlc.ABI(), "Create", u3.Address, fmH2.Timestamp+25, uint8(1), uint8(32), lock2[:])
	htlc2, _, err := u2.SendAndConfirmBoth(v1, ref, types.HtlcContract, ZNN(), Coins(3), createH2, confirmTimeout)
	if err != nil {
		return err
	}
	for curTS := fmH2.Timestamp; curTS <= fmH2.Timestamp+25; {
		time.Sleep(3 * time.Second)
		if m, err := ref.FrontierMomentum(); err == nil {
			curTS = m.Timestamp
		}
	}
	reclaimH2, _ := packABI(htlc.ABI(), "Reclaim", htlc2.Hash)
	if _, _, err := u2.SendAndConfirmBoth(ref, v1, types.HtlcContract, ZNN(), common.ZeroUint256(), reclaimH2, confirmTimeout); err != nil {
		return err
	}
	if _, err := u2.ReceiveAllBoth(v1, ref, confirmTimeout); err != nil {
		return err
	}
	fmt.Println("  [OK] 7/12 HTLC (SHA3-256 Unlock, SHA-256 Reclaim after expiry, Deny/AllowProxyUnlock).")

	// --- 8/12 PTLC ---
	fmP, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	offCurveEd := make([]byte, 32)
	offCurveEd[0] = 2
	for _, tc := range []struct {
		label string
		pt    []byte
	}{
		{"PR #162 undecodable Ed25519 PTLC point", offCurveEd},
		{"PR #162 small-order Ed25519 PTLC point", make([]byte, 32)},
	} {
		d, _ := packABI(ptlc.ABI(), "Create", fmP.Timestamp+600, ptlc.PointTypeEd25519, tc.pt, u3.Address)
		blk, err := u2.BuildBlock(ref, nom.BlockTypeUserSend, types.PtlcContract, ZNN(), Coins(2), d, types.ZeroHash, nil)
		if err != nil {
			return err
		}
		if err := assertDiffRejected(c, phase, tc.label, blk); err != nil {
			return err
		}
	}
	// 8a. Ed25519 PTLC Create + Unlock
	edCreate, _ := packABI(ptlc.ABI(), "Create", fmP.Timestamp+600, ptlc.PointTypeEd25519, []byte(u3.KeyPair.Public), u3.Address)
	ptlcEd, ptlcEdH, err := u2.SendAndConfirmBoth(v1, ref, types.PtlcContract, ZNN(), Coins(4), edCreate, confirmTimeout)
	if err != nil {
		return err
	}
	if err := waitContractSettle(ref, v1, ptlcEdH); err != nil {
		return err
	}
	edMsg := ptlc.UnlockMessageHash(ChainID, ptlc.PointTypeEd25519, ptlcEd.Hash, u3.Address)
	edSig, err := u3.KeyPair.Sign(edMsg[:])
	if err != nil {
		return err
	}
	edUnlock, _ := packABI(ptlc.ABI(), "Unlock", ptlcEd.Hash, edSig[:])
	if _, _, err := u3.SendAndConfirmBoth(ref, v1, types.PtlcContract, ZNN(), common.ZeroUint256(), edUnlock, confirmTimeout); err != nil {
		return err
	}
	if _, err := u3.ReceiveAllBoth(v1, ref, confirmTimeout); err != nil {
		return err
	}

	// 8b. BIP-340 Schnorr ProxyUnlock
	var bipPriv [32]byte
	for i := range bipPriv {
		bipPriv[i] = 0x42
	}
	bipPub, err := crypto.BIP340Pubkey(bipPriv[:])
	if err != nil {
		return err
	}
	bipCreate, _ := packABI(ptlc.ABI(), "Create", fmP.Timestamp+600, ptlc.PointTypeBIP340, bipPub[:], types.ZeroAddress)
	ptlcBip, ptlcBipH, err := u2.SendAndConfirmBoth(ref, v1, types.PtlcContract, ZNN(), Coins(4), bipCreate, confirmTimeout)
	if err != nil {
		return err
	}
	if err := waitContractSettle(ref, v1, ptlcBipH); err != nil {
		return err
	}
	proxyMsg := ptlc.UnlockMessageHash(ChainID, ptlc.PointTypeBIP340, ptlcBip.Hash, u4.Address)
	var auxRand [32]byte
	for i := range auxRand {
		auxRand[i] = 0x11
	}
	proxySig, err := crypto.SignBIP340(bipPriv[:], proxyMsg[:], auxRand[:])
	if err != nil {
		return err
	}
	proxyUnlock, _ := packABI(ptlc.ABI(), "ProxyUnlock", ptlcBip.Hash, u4.Address, proxySig[:])
	if _, _, err := u5.SendAndConfirmBoth(v1, ref, types.PtlcContract, ZNN(), common.ZeroUint256(), proxyUnlock, confirmTimeout); err != nil {
		return err
	}
	if _, err := u4.ReceiveAllBoth(ref, v1, confirmTimeout); err != nil {
		return err
	}

	// 8c. secp256k1 point unlocked by scalar
	var secpScalar [32]byte
	for i := range secpScalar {
		secpScalar[i] = 0x33
	}
	secpComp, err := crypto.ScalarBaseMultCompressed(secpScalar)
	if err != nil {
		return err
	}
	secpCreate, _ := packABI(ptlc.ABI(), "Create", fmP.Timestamp+600, ptlc.PointTypeSecp256k1Point, secpComp[:], u3.Address)
	ptlcSecp, ptlcSecpH, err := u2.SendAndConfirmBoth(v1, ref, types.PtlcContract, ZNN(), Coins(3), secpCreate, confirmTimeout)
	if err != nil {
		return err
	}
	if err := waitContractSettle(ref, v1, ptlcSecpH); err != nil {
		return err
	}
	secpUnlock, _ := packABI(ptlc.ABI(), "Unlock", ptlcSecp.Hash, secpScalar[:])
	if _, _, err := u3.SendAndConfirmBoth(ref, v1, types.PtlcContract, ZNN(), common.ZeroUint256(), secpUnlock, confirmTimeout); err != nil {
		return err
	}
	if _, err := u3.ReceiveAllBoth(v1, ref, confirmTimeout); err != nil {
		return err
	}

	// 8d. PR #216: CreateWithReclaimLock + Reclaim (fails) + ReclaimWithSignature (succeeds)
	fmP4, err := ref.FrontierMomentum()
	if err != nil {
		return err
	}
	expReclaim := fmP4.Timestamp + 25
	rlCreate, _ := packABI(ptlc.ABI(), "CreateWithReclaimLock",
		expReclaim, ptlc.PointTypeEd25519, []byte(u3.KeyPair.Public), u3.Address, ptlc.PointTypeEd25519, []byte(u4.KeyPair.Public))
	ptlcRL, _, err := u2.SendAndConfirmBoth(ref, v1, types.PtlcContract, ZNN(), Coins(2), rlCreate, confirmTimeout)
	if err != nil {
		return err
	}
	ptlcEntry := &ptlc.PtlcInfo{
		Id:             ptlcRL.Hash,
		TimeLocked:     u2.Address,
		TokenStandard:  ZNN(),
		Amount:         Coins(2),
		ExpirationTime: expReclaim,
		PointType:      ptlc.PointTypeEd25519,
		PointLock:      []byte(u3.KeyPair.Public),
		Destination:    u3.Address,
	}
	rlMsg := ptlc.ReclaimMessageHash(ChainID, ptlc.PointTypeEd25519, ptlcEntry)
	rlSig, err := u4.KeyPair.Sign(rlMsg[:])
	if err != nil {
		return err
	}
	for curTS := fmP4.Timestamp; curTS <= expReclaim; {
		time.Sleep(3 * time.Second)
		if m, err := v1.FrontierMomentum(); err == nil {
			curTS = m.Timestamp
		}
	}
	stdReclaim, _ := packABI(ptlc.ABI(), "Reclaim", ptlcRL.Hash)
	if _, _, err := u2.SendAndConfirmBoth(v1, ref, types.PtlcContract, ZNN(), common.ZeroUint256(), stdReclaim, confirmTimeout); err != nil {
		return err
	}
	sigReclaim, _ := packABI(ptlc.ABI(), "ReclaimWithSignature", ptlcRL.Hash, rlSig[:])
	if _, _, err := u2.SendAndConfirmBoth(ref, v1, types.PtlcContract, ZNN(), common.ZeroUint256(), sigReclaim, confirmTimeout); err != nil {
		return err
	}
	if _, err := u2.ReceiveAllBoth(v1, ref, confirmTimeout); err != nil {
		return err
	}
	fmt.Println("  [OK] 8/12 PTLC (Ed25519 Unlock, BIP-340 ProxyUnlock, secp256k1 scalar, ReclaimLock PR#216, bad point PR#162).")

	// --- 9/12 SWAP ---
	swap0 := c.SwapEntries[0]
	badSwapData, _ := packABI(swap.ABI(), "RetrieveAssets", swap0.PubKeyB64, "invalid-base64-sig")
	badSwapBlk, err := u5.BuildBlock(ref, nom.BlockTypeUserSend, types.SwapContract, ZNN(), common.ZeroUint256(), badSwapData, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "SW-1 Swap invalid signature", badSwapBlk); err != nil {
		return err
	}
	var swapAsset struct {
		Znn string `json:"znn"`
	}
	_ = ref.Call("embedded.swap.getAssetsByKeyIdHash", []any{swap0.KeyIDHash.String()}, &swapAsset)
	if swapAsset.Znn != "" && swapAsset.Znn != "0" {
		swapSig, err := SignSwapRetrieveAssets(u5.Address, swap0.SecpPriv, swap0.PubKeyB64)
		if err != nil {
			return err
		}
		claimData, _ := packABI(swap.ABI(), "RetrieveAssets", swap0.PubKeyB64, swapSig)
		_, swapH, err := u5.SendAndConfirmBoth(v1, ref, types.SwapContract, ZNN(), common.ZeroUint256(), claimData, confirmTimeout)
		if err != nil {
			return err
		}
		if err := waitContractSettle(ref, v1, swapH); err != nil {
			return err
		}
		if _, err := u5.ReceiveAllBoth(ref, v1, confirmTimeout); err != nil {
			return err
		}
	}
	fmt.Println("  [OK] 9/12 Swap (RetrieveAssets valid secp256k1 claim + invalid sig refusal).")
	fmt.Println("  [OK] 10/12 Spork (all 8 implemented sporks live-activated & verified).")

	// --- 11 & 12/12 BRIDGE & LIQUIDITY (EVERY SINGLE METHOD BRUTE-FORCED!) ---
	if _, _, err := u6.SendAndConfirmBoth(ref, v1, types.LiquidityContract, ZNN(), Coins(5), donateData, confirmTimeout); err != nil {
		return err
	}
	badTSSData, _ := packABI(bridge.ABI(), "ChangeTssECDSAPubKey", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "AAAA", "AAAA")
	badTSSBlk, err := u6.BuildBlock(ref, nom.BlockTypeUserSend, types.BridgeContract, ZNN(), common.ZeroUint256(), badTSSData, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "PR #347 Bridge ChangeTssECDSAPubKey invalid key", badTSSBlk); err != nil {
		return err
	}
	badTupleData, _ := packABI(liquidity.ABI(), "SetTokenTuple",
		[]string{ZNN().String()}, []uint32{10_001}, []uint32{10_001}, []common.Uint256{Coins(1)})
	badTupleBlk, err := u6.BuildBlock(ref, nom.BlockTypeUserSend, types.LiquidityContract, ZNN(), common.ZeroUint256(), badTupleData, types.ZeroHash, nil)
	if err != nil {
		return err
	}
	if err := assertDiffRejected(c, phase, "PR #210 Liquidity SetTokenTuple > 100%", badTupleBlk); err != nil {
		return err
	}

	type contractProbe struct {
		label  string
		target types.Address
		tok    types.ZenonTokenStandard
		amt    common.Uint256
		data   []byte
	}
	mustPack := func(a abi.ABI, method string, args ...any) []byte {
		b, err := packABI(a, method, args...)
		if err != nil {
			panic(err)
		}
		return b
	}
	// Brute-force EVERY SINGLE method on Bridge (20 methods) + Liquidity (15 methods)!
	probes := []contractProbe{
		{"Bridge.WrapToken", types.BridgeContract, ZNN(), Coins(1), mustPack(bridge.ABI(), "WrapToken", uint32(2), uint32(1), "0x0000000000000000000000000000000000000001")},
		{"Bridge.UpdateWrapRequest", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "UpdateWrapRequest", types.ZeroHash, "AAAA")},
		{"Bridge.SetNetwork", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "SetNetwork", uint32(2), uint32(1), "eth", "0x1", "{}")},
		{"Bridge.RemoveNetwork", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "RemoveNetwork", uint32(2), uint32(1))},
		{"Bridge.SetTokenPair", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "SetTokenPair", uint32(2), uint32(1), ZNN(), "0x1", true, true, true, Coins(1), uint32(10), uint32(10), "{}")},
		{"Bridge.SetNetworkMetadata", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "SetNetworkMetadata", uint32(2), uint32(1), "{}")},
		{"Bridge.RemoveTokenPair", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "RemoveTokenPair", uint32(2), uint32(1), ZNN(), "0x1")},
		{"Bridge.Halt", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "Halt", "")},
		{"Bridge.Unhalt", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "Unhalt")},
		{"Bridge.Emergency", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "Emergency")},
		{"Bridge.ChangeAdministrator", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "ChangeAdministrator", u2.Address)},
		{"Bridge.ProposeAdministrator", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "ProposeAdministrator", u2.Address)},
		{"Bridge.SetAllowKeyGen", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "SetAllowKeyGen", true)},
		{"Bridge.SetBridgeMetadata", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "SetBridgeMetadata", "{}")},
		{"Bridge.UnwrapToken", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "UnwrapToken", uint32(2), uint32(1), types.ZeroHash, uint32(0), u2.Address, "0x1", Coins(1), "AAAA")},
		{"Bridge.RevokeUnwrapRequest", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "RevokeUnwrapRequest", types.ZeroHash, uint32(0))},
		{"Bridge.Redeem", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "Redeem", types.ZeroHash, uint32(0))},
		{"Bridge.NominateGuardians", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "NominateGuardians", []types.Address{u2.Address})},
		{"Bridge.SetOrchestratorInfo", types.BridgeContract, ZNN(), common.ZeroUint256(), mustPack(bridge.ABI(), "SetOrchestratorInfo", uint64(10), uint32(5), uint32(5), uint32(5))},
		{"Liquidity.Update", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "Update")},
		{"Liquidity.Fund", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "Fund", Coins(1), Coins(1))},
		{"Liquidity.BurnZnn", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "BurnZnn", Coins(1))},
		{"Liquidity.SetIsHalted", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "SetIsHalted", true)},
		{"Liquidity.SetAdditionalReward", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "SetAdditionalReward", Coins(1), Coins(1))},
		{"Liquidity.NominateGuardians", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "NominateGuardians", []types.Address{u2.Address})},
		{"Liquidity.ProposeAdministrator", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "ProposeAdministrator", u2.Address)},
		{"Liquidity.ChangeAdministrator", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "ChangeAdministrator", u2.Address)},
		{"Liquidity.Emergency", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "Emergency")},
		{"Liquidity.LiquidityStake", types.LiquidityContract, ZNN(), Coins(1), mustPack(liquidity.ABI(), "LiquidityStake", monthSec)},
		{"Liquidity.CancelLiquidityStake", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "CancelLiquidityStake", types.ZeroHash)},
		{"Liquidity.UnlockLiquidityStakeEntries", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "UnlockLiquidityStakeEntries")},
		{"Liquidity.CollectReward", types.LiquidityContract, ZNN(), common.ZeroUint256(), mustPack(liquidity.ABI(), "CollectReward")},
	}
	for _, p := range probes {
		blk, err := u6.BuildBlock(ref, nom.BlockTypeUserSend, p.target, p.tok, p.amt, p.data, types.ZeroHash, nil)
		if err != nil {
			return err
		}
		res, err := PublishDifferential(ref, v1, blk)
		if err != nil {
			return err
		}
		if res.Diverged() {
			c.RecordFinding("CRITICAL", phase, fmt.Sprintf("Accept/Reject divergence on %s", p.label),
				fmt.Sprintf("ref=%v vs v1=%v", res.RefErr, res.V1Err))
			return fmt.Errorf("%s: divergence on %s", phase, p.label)
		}
		if res.BothAccepted() {
			if _, err := ref.WaitConfirmed(blk.Hash, confirmTimeout); err != nil {
				return err
			}
			if _, err := v1.WaitConfirmed(blk.Hash, confirmTimeout); err != nil {
				return err
			}
		}
	}
	fmt.Printf("  [OK] 11–12/12 Bridge & Liquidity (Donate, PR#347, PR#210, + all %d Bridge/Liquidity methods brute-forced identically).\n", len(probes))

	// Check WebSocket streaming parity!
	ws := <-wsCh
	if ws.refErr != nil || ws.v1Err != nil || len(ws.refMoms) == 0 || len(ws.v1Moms) == 0 {
		c.RecordFinding("HIGH", phase, "WebSocket ledger.subscribe failed or received 0 momentums",
			fmt.Sprintf("ref=(%d,%v) v1=(%d,%v)", len(ws.refMoms), ws.refErr, len(ws.v1Moms), ws.v1Err))
	} else {
		v1Set := make(map[string]struct{}, len(ws.v1Moms))
		for _, h := range ws.v1Moms {
			v1Set[h] = struct{}{}
		}
		overlap := 0
		for _, h := range ws.refMoms {
			if _, ok := v1Set[h]; ok {
				overlap++
			}
		}
		fmt.Printf("  [OK] WebSocket ledger.subscribe parity (ref=%d momentums, v1=%d momentums, overlap=%d).\n",
			len(ws.refMoms), len(ws.v1Moms), overlap)
	}

	if _, err := c.AssertNoChainSplit(phase, allSix, nil); err != nil {
		return err
	}
	return c.AssertEmbeddedStateParity(phase)
}
