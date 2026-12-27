package supervisor

import (
	"errors"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 1. NewCoreRegistry: All 6 Phase 4 Core Contracts Across All 32 Spork Variants
// -----------------------------------------------------------------------------

func TestCoreRegistryAll6Contracts32Variants(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	reg := NewCoreRegistry(params)

	// Nil params must also construct cleanly using canonical Mainnet defaults.
	nilReg := NewCoreRegistry(nil)
	if _, err := nilReg.GetMethod(0, types.PillarContract, pillar.SelectorRegister[:]); err != nil {
		t.Fatalf("NewCoreRegistry(nil) Pillar.Register: %v", err)
	}

	type selectorCheck struct {
		addr      types.Address
		name      string
		selectors [][4]byte
	}

	alwaysPresent := []selectorCheck{
		{
			addr: types.PlasmaContract,
			name: "Plasma",
			selectors: [][4]byte{
				plasma.SelectorFuse,
				plasma.SelectorCancelFuse,
			},
		},
		{
			addr: types.PillarContract,
			name: "Pillar",
			selectors: [][4]byte{
				pillar.SelectorRegister,
				pillar.SelectorRegisterLegacy,
				pillar.SelectorUpdatePillar,
				pillar.SelectorRevoke,
				pillar.SelectorDelegate,
				pillar.SelectorUndelegate,
				pillar.SelectorDepositQsr,
				pillar.SelectorWithdrawQsr,
				pillar.SelectorCollectReward,
				pillar.SelectorUpdate,
			},
		},
		{
			addr: types.TokenContract,
			name: "Token",
			selectors: [][4]byte{
				token.SelectorIssueToken,
				token.SelectorMint,
				token.SelectorBurn,
				token.SelectorUpdateToken,
			},
		},
		{
			addr: types.SentinelContract,
			name: "Sentinel",
			selectors: [][4]byte{
				sentinel.SelectorRegister,
				sentinel.SelectorRevoke,
				sentinel.SelectorUpdate,
				sentinel.SelectorDepositQsr,
				sentinel.SelectorWithdrawQsr,
				sentinel.SelectorCollectReward,
			},
		},
		{
			addr: types.StakeContract,
			name: "Stake",
			selectors: [][4]byte{
				stake.SelectorStake,
				stake.SelectorCancel,
				stake.SelectorUpdate,
				stake.SelectorCollectReward,
			},
		},
		{
			addr: types.SporkContract,
			name: "Spork",
			selectors: [][4]byte{
				spork.SelectorCreateSpork,
				spork.SelectorActivateSpork,
			},
		},
	}

	phase5Unregistered := []types.Address{
		types.SwapContract,
		types.AcceleratorContract,
		types.LiquidityContract,
		types.BridgeContract,
		types.HtlcContract,
		types.PtlcContract,
	}

	unknownSel := [4]byte{0xde, 0xad, 0xbe, 0xef}
	userAddr := newKP(0x70).addr

	for raw := uint8(0); raw < NumSporkVariants; raw++ {
		norm := pow.NormalizeSporkMask(raw)
		hasDP := norm&uint8(pow.SporkBitDynamicPlasma) != 0
		hasAccel := norm&uint8(pow.SporkBitAccelerator) != 0

		// All 6 core contracts and their origin methods must exist in every variant.
		for _, chk := range alwaysPresent {
			if _, err := reg.GetContract(raw, chk.addr); err != nil {
				t.Fatalf("mask=%d (norm=%d): %s GetContract failed: %v", raw, norm, chk.name, err)
			}
			for _, sel := range chk.selectors {
				m, err := reg.GetMethod(raw, chk.addr, sel[:])
				if err != nil || m == nil {
					t.Fatalf("mask=%d (norm=%d): %s selector %x missing: m=%v err=%v", raw, norm, chk.name, sel, m, err)
				}
			}
			if _, err := reg.GetMethod(raw, chk.addr, unknownSel[:]); !errors.Is(err, vmerr.ErrContractMethodNotFound) {
				t.Fatalf("mask=%d: %s unknown selector got %v, want ErrContractMethodNotFound", raw, chk.name, err)
			}
		}

		// Plasma.SetVariables must be gated strictly by DynamicPlasmaSpork.
		_, err := reg.GetMethod(raw, types.PlasmaContract, plasma.SelectorSetVariables[:])
		if hasDP && err != nil {
			t.Fatalf("mask=%d (norm=%d): Plasma.SetVariables should exist, got %v", raw, norm, err)
		}
		if !hasDP && !errors.Is(err, vmerr.ErrContractMethodNotFound) {
			t.Fatalf("mask=%d (norm=%d): Plasma.SetVariables should be absent, got %v", raw, norm, err)
		}

		// CollectReward canonical base plasma drops from 126,000 -> 52,500 on AcceleratorSpork
		// (including downward closure from BridgeAndLiquidity or Htlc).
		wantCollectBase := pow.PreSporkCollectRewardPlasma
		if hasAccel {
			wantCollectBase = pow.EmbeddedSimplePlasma
		}
		for _, rewardAddr := range []types.Address{types.PillarContract, types.SentinelContract, types.StakeContract} {
			blk := &nom.AccountBlock{
				BlockType: nom.BlockTypeUserSend,
				Address:   userAddr,
				ToAddress: rewardAddr,
				Data:      abi_common.SelectorCollectReward[:],
			}
			gotBase, err := pow.GetBasePlasmaForAccountBlock(blk, raw)
			if err != nil {
				t.Fatalf("mask=%d: GetBasePlasmaForAccountBlock(%s CollectReward): %v", raw, rewardAddr, err)
			}
			if gotBase != wantCollectBase {
				t.Fatalf("mask=%d (norm=%d): %s CollectReward base plasma = %d, want %d", raw, norm, rewardAddr, gotBase, wantCollectBase)
			}
		}

		// Phase 5 extended contracts are not yet registered in the Phase 4 core registry.
		for _, extAddr := range phase5Unregistered {
			if _, err := reg.GetContract(raw, extAddr); !errors.Is(err, vmerr.ErrContractDoesntExist) {
				t.Fatalf("mask=%d: unregistered contract %s got %v, want ErrContractDoesntExist", raw, extAddr, err)
			}
		}

		// Non-contract address -> ErrNotContractAddress.
		if _, err := reg.GetContract(raw, userAddr); !errors.Is(err, vmerr.ErrNotContractAddress) {
			t.Fatalf("mask=%d: user address got %v, want ErrNotContractAddress", raw, err)
		}
	}

	// Verify NewCoreRegistryBuilder allows appending Phase 5 contracts cleanly.
	b := NewCoreRegistryBuilder(params)
	customMethod := &mockMethod{name: "RetrieveAssets", selector: [4]byte{0x47, 0xf1, 0x2c, 0x81}}
	b.RegisterMethod(types.SwapContract, 0, customMethod)
	extReg := b.Build()
	if _, err := extReg.GetMethod(0, types.SwapContract, customMethod.selector[:]); err != nil {
		t.Fatalf("extended core builder missing appended Swap method: %v", err)
	}
	if _, err := extReg.GetMethod(0, types.StakeContract, stake.SelectorStake[:]); err != nil {
		t.Fatalf("extended core builder lost Stake.Stake: %v", err)
	}
}

// -----------------------------------------------------------------------------
// 2. End-to-End Integration Across All 6 Core Contracts via Supervisor +
//    MomentumVM + Real MomentumPool + ChainCache
// -----------------------------------------------------------------------------

func TestCoreContractsEndToEndMomentumPoolAndChainCache(t *testing.T) {
	t.Parallel()

	h := newSupHarness(t, nil)
	cfg := h.params.Config()

	alice := newKP(0xa1)
	bob := newKP(0xa2)
	pillarProd := newKP(0xa3)
	pillarRew := newKP(0xa4)

	initAliceZnn := common.FromUint64(10_000_000_000_000) // 100,000 ZNN
	initAliceQsr := common.FromUint64(50_000_000_000_000) // 500,000 QSR
	qsrMaxSupply := common.FromUint64(100_000_000_000_000)
	fuseAmt := common.FromUint64(2_000_000_000)  // 20 QSR -> 42,000 plasma for Bob
	stakeAmt := common.FromUint64(1_000_000_000) // 10 ZNN
	stakeMonths := uint64(3)
	stakeDurSec := int64(stakeMonths) * cfg.StakeTimeUnitSec

	// Height 1 (Genesis): seed Alice ZNN/QSR, initial fused QSR for Alice & SporkAddress
	// (avoiding slow PoW mining under -race), and canonical ZNN & QSR TokenInfo (QSR burnable!).
	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, initAliceZnn)
		seedBalance(t, ms, alice.addr, types.QsrTokenStandard, initAliceQsr)

		aliceFusedKey := plasma.FusedAmountKey(alice.addr)
		aliceFusedVal := common.FromUint64(200_000_000_000).ToBytes32() // 2,000 QSR = 4,200,000 plasma
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(aliceFusedKey[:], aliceFusedVal[:]); err != nil {
			t.Fatalf("seed alice fused QSR: %v", err)
		}
		sporkFusedKey := plasma.FusedAmountKey(h.sporkKP.addr)
		sporkFusedVal := common.FromUint64(50_000_000_000).ToBytes32() // 500 QSR = 1,050,000 plasma
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(sporkFusedKey[:], sporkFusedVal[:]); err != nil {
			t.Fatalf("seed sporkKP fused QSR: %v", err)
		}

		seedTokenInfo(t, ms, token.TokenInfo{
			TokenStandard: types.ZnnTokenStandard,
			Owner:         types.TokenContract,
			TokenName:     "Zenon",
			TokenSymbol:   "ZNN",
			TokenDomain:   "zenon.network",
			TotalSupply:   initAliceZnn,
			MaxSupply:     qsrMaxSupply,
			Decimals:      8,
			IsMintable:    true,
			IsBurnable:    true,
			IsUtility:     true,
		})
		seedTokenInfo(t, ms, token.TokenInfo{
			TokenStandard: types.QsrTokenStandard,
			Owner:         types.TokenContract,
			TokenName:     "Quasar",
			TokenSymbol:   "QSR",
			TokenDomain:   "zenon.network",
			TotalSupply:   initAliceQsr,
			MaxSupply:     qsrMaxSupply,
			Decimals:      8,
			IsMintable:    true,
			IsBurnable:    true,
			IsUtility:     true,
		})
	})

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewCoreRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

	// Helper: execute a Momentum candidate through MomentumVM.ApplyMomentum and
	// commit into the real MomentumPool (+ ChainCache, SporkIndex, DelegationIndex).
	commitMomentum := func(prev *nom.Momentum, ts uint64, blocks []*nom.AccountBlock) *nom.Momentum {
		t.Helper()
		ms, rel := h.mp.GetFrontierMomentumStore()
		defer rel()
		ordered := sortAccountBlocks(blocks)
		cand := &nom.Momentum{
			Version:         1,
			ChainIdentifier: h.params.ChainIdentifier(),
			PreviousHash:    prev.Hash,
			Height:          prev.Height + 1,
			TimestampUnix:   ts,
			Content:         nom.NewMomentumContent(ordered),
		}
		tx, err := mvm.ApplyMomentum(ms, &nom.DetailedMomentum{
			Momentum:      cand,
			AccountBlocks: ordered,
		}, ApplyMomentumOptions{
			NowUnix:          ts + 5,
			BuildChangesHash: true,
			StoreLoader:      h.mp.GetMomentumStoreAt,
		})
		if err != nil {
			t.Fatalf("ApplyMomentum(h=%d): %v", cand.Height, err)
		}
		signMom(tx.Detailed.Momentum, h.producer)
		if err := h.mp.AddMomentumTransaction(tx); err != nil {
			t.Fatalf("AddMomentumTransaction(h=%d): %v", cand.Height, err)
		}
		return tx.Detailed.Momentum
	}

	// Helper: generate a ContractReceive via Supervisor.GenerateContractReceive and
	// independently verify it via Supervisor.VerifyAndApplyContractReceive.
	generateAndVerifyContractReceive := func(contractAddr types.Address, sendHash types.Hash, targetMA types.HashHeight) *nom.AccountBlock {
		t.Helper()
		vctx := verifier.NewPoolContext(h.mp, h.ap, h.params).WithMomentumStoreLoader(h.mp.GetMomentumStoreAt)
		genTx, methodErr, err := sup.GenerateContractReceive(vctx, contractAddr, sendHash, targetMA, nil)
		if err != nil || methodErr != nil {
			t.Fatalf("GenerateContractReceive(%s, %s): methodErr=%v err=%v", contractAddr, sendHash, methodErr, err)
		}
		opts := DefaultApplyOptions()
		opts.StoreLoader = h.mp.GetMomentumStoreAt
		if _, err := sup.VerifyAndApplyContractReceive(vctx, genTx.Block, opts); err != nil {
			t.Fatalf("VerifyAndApplyContractReceive(%s, %s): %v", contractAddr, sendHash, err)
		}
		return genTx.Block
	}

	// -------------------------------------------------------------------------
	// Momentum 2 (h=2): Stage-1 UserSends hitting all 6 core contracts!
	//   - Alice #1: Plasma.Fuse(bob) (20 QSR)
	//   - Alice #2: Pillar.DepositQsr() (150,000 QSR)
	//   - Alice #3: Sentinel.DepositQsr() (50,000 QSR)
	//   - Alice #4: Stake.Stake(3 months) (10 ZNN)
	//   - Alice #5: Token.IssueToken("CoreToken", "CORE", ...) (1 ZNN)
	//   - SporkKP #1: Spork.CreateSpork("CoreTestSpork", ...) (0 amount)
	// -------------------------------------------------------------------------
	fuseData, err := plasma.ABI().PackMethod("Fuse", bob.addr)
	if err != nil {
		t.Fatalf("PackMethod Plasma.Fuse: %v", err)
	}
	bAlice1Fuse := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m1.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.PlasmaContract,
		Amount:               fuseAmt,
		TokenStandard:        types.QsrTokenStandard,
		Data:                 fuseData,
		FusedPlasma:          60_000,
	}
	signAB(bAlice1Fuse, alice)

	depositQsrData := abi_common.SelectorDepositQsr[:]
	bAlice2PillarDep := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               2,
		PreviousHash:         bAlice1Fuse.Hash,
		MomentumAcknowledged: m1.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.PillarContract,
		Amount:               cfg.PillarRegisterQsrBaseAmount,
		TokenStandard:        types.QsrTokenStandard,
		Data:                 append([]byte(nil), depositQsrData...),
		FusedPlasma:          60_000,
	}
	signAB(bAlice2PillarDep, alice)

	bAlice3SentinelDep := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               3,
		PreviousHash:         bAlice2PillarDep.Hash,
		MomentumAcknowledged: m1.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.SentinelContract,
		Amount:               cfg.SentinelRegisterQsrAmount,
		TokenStandard:        types.QsrTokenStandard,
		Data:                 append([]byte(nil), depositQsrData...),
		FusedPlasma:          60_000,
	}
	signAB(bAlice3SentinelDep, alice)

	stakeData, err := stake.ABI().PackMethod("Stake", stakeDurSec)
	if err != nil {
		t.Fatalf("PackMethod Stake.Stake: %v", err)
	}
	bAlice4Stake := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               4,
		PreviousHash:         bAlice3SentinelDep.Hash,
		MomentumAcknowledged: m1.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.StakeContract,
		Amount:               stakeAmt,
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 stakeData,
		FusedPlasma:          60_000,
	}
	signAB(bAlice4Stake, alice)

	issueData, err := token.ABI().PackMethod(
		"IssueToken",
		"CoreToken",
		"CORE",
		"zenon.network",
		common.FromUint64(1_000_000),
		common.FromUint64(10_000_000),
		uint8(8),
		true,
		true,
		true,
	)
	if err != nil {
		t.Fatalf("PackMethod Token.IssueToken: %v", err)
	}
	bAlice5Issue := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               5,
		PreviousHash:         bAlice4Stake.Hash,
		MomentumAcknowledged: m1.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.TokenContract,
		Amount:               cfg.TokenIssueFeeZnn,
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 issueData,
		FusedPlasma:          150_000,
	}
	signAB(bAlice5Issue, alice)

	createSporkData, err := spork.ABI().PackMethod("CreateSpork", "CoreTestSpork", "Phase 4 end-to-end verification spork")
	if err != nil {
		t.Fatalf("PackMethod Spork.CreateSpork: %v", err)
	}
	bSpork1Create := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m1.Identifier(),
		Address:              h.sporkKP.addr,
		ToAddress:            types.SporkContract,
		Data:                 createSporkData,
		FusedPlasma:          100_000,
	}
	signAB(bSpork1Create, h.sporkKP)
	sporkID := bSpork1Create.Hash

	// Standalone strict ApplyBlock admission check before momentum inclusion.
	vctx1 := verifier.NewPoolContext(h.mp, h.ap, h.params).WithMomentumStoreLoader(h.mp.GetMomentumStoreAt)
	standaloneOpts := DefaultApplyOptions()
	standaloneOpts.StoreLoader = h.mp.GetMomentumStoreAt
	if _, err := sup.ApplyBlock(vctx1, bAlice1Fuse, standaloneOpts); err != nil {
		t.Fatalf("standalone ApplyBlock(Plasma.Fuse): %v", err)
	}
	if _, err := sup.ApplyBlock(vctx1, bSpork1Create, standaloneOpts); err != nil {
		t.Fatalf("standalone ApplyBlock(Spork.CreateSpork): %v", err)
	}

	m2 := commitMomentum(m1, 1_700_000_010, []*nom.AccountBlock{
		bAlice1Fuse,
		bAlice2PillarDep,
		bAlice3SentinelDep,
		bAlice4Stake,
		bAlice5Issue,
		bSpork1Create,
	})

	// -------------------------------------------------------------------------
	// Momentum 3 (h=3): ContractReceives for all 6 Stage-1 sends!
	// -------------------------------------------------------------------------
	recvPlasmaFuse := generateAndVerifyContractReceive(types.PlasmaContract, bAlice1Fuse.Hash, m2.Identifier())
	recvPillarDep := generateAndVerifyContractReceive(types.PillarContract, bAlice2PillarDep.Hash, m2.Identifier())
	recvSentinelDep := generateAndVerifyContractReceive(types.SentinelContract, bAlice3SentinelDep.Hash, m2.Identifier())
	recvStake := generateAndVerifyContractReceive(types.StakeContract, bAlice4Stake.Hash, m2.Identifier())
	recvTokenIssue := generateAndVerifyContractReceive(types.TokenContract, bAlice5Issue.Hash, m2.Identifier())
	recvSporkCreate := generateAndVerifyContractReceive(types.SporkContract, bSpork1Create.Hash, m2.Identifier())

	if len(recvTokenIssue.DescendantBlocks) != 1 {
		t.Fatalf("Token.IssueToken emitted %d descendants, want 1 mint ContractSend", len(recvTokenIssue.DescendantBlocks))
	}
	mintDesc := recvTokenIssue.DescendantBlocks[0]
	coreZTS := types.NewZenonTokenStandard(bAlice5Issue.Hash[:])
	if mintDesc.ToAddress != alice.addr || mintDesc.TokenStandard != coreZTS || mintDesc.Amount != common.FromUint64(1_000_000) {
		t.Fatalf("unexpected Token.IssueToken mint descendant: to=%s zts=%s amt=%s", mintDesc.ToAddress, mintDesc.TokenStandard, mintDesc.Amount)
	}

	m3 := commitMomentum(m2, 1_700_000_020, []*nom.AccountBlock{
		recvPlasmaFuse,
		recvPillarDep,
		recvSentinelDep,
		recvStake,
		recvTokenIssue,
		recvSporkCreate,
	})

	// -------------------------------------------------------------------------
	// Momentum 4 (h=4): Stage-2 UserSends & UserReceive:
	//   - Alice #6: Pillar.Register("AlphaPillar", pillarProd, pillarRew, 25, 50) (15,000 ZNN)
	//   - Alice #7: Sentinel.Register() (5,000 ZNN)
	//   - Alice #8: UserReceive of Token.IssueToken's mint descendant (1,000,000 CORE)
	//   - Bob #1:   UserSend using Bob's NEWLY FUSED plasma from Alice's Plasma.Fuse!
	//   - SporkKP #2: Spork.ActivateSpork(sporkID)
	// -------------------------------------------------------------------------
	pillarRegData, err := pillar.ABI().PackMethod("Register", "AlphaPillar", pillarProd.addr, pillarRew.addr, uint8(25), uint8(50))
	if err != nil {
		t.Fatalf("PackMethod Pillar.Register: %v", err)
	}
	bAlice6PillarReg := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               6,
		PreviousHash:         bAlice5Issue.Hash,
		MomentumAcknowledged: m3.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.PillarContract,
		Amount:               cfg.PillarRegisterZnnAmount,
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 pillarRegData,
		FusedPlasma:          150_000,
	}
	signAB(bAlice6PillarReg, alice)

	sentinelRegData := sentinel.SelectorRegister[:]
	bAlice7SentinelReg := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               7,
		PreviousHash:         bAlice6PillarReg.Hash,
		MomentumAcknowledged: m3.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.SentinelContract,
		Amount:               cfg.SentinelRegisterZnnAmount,
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 append([]byte(nil), sentinelRegData...),
		FusedPlasma:          60_000,
	}
	signAB(bAlice7SentinelReg, alice)

	bAlice8RecvMint := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserReceive,
		Height:               8,
		PreviousHash:         bAlice7SentinelReg.Hash,
		FromBlockHash:        mintDesc.Hash,
		MomentumAcknowledged: m3.Identifier(),
		Address:              alice.addr,
		FusedPlasma:          21_000,
	}
	signAB(bAlice8RecvMint, alice)

	// Bob had 0 fused QSR at genesis; this block MUST succeed using the 20 QSR fused in m3!
	bBob1Ping := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: m3.Identifier(),
		Address:              bob.addr,
		ToAddress:            alice.addr,
		FusedPlasma:          21_000,
	}
	signAB(bBob1Ping, bob)

	activateSporkData, err := spork.ABI().PackMethod("ActivateSpork", sporkID)
	if err != nil {
		t.Fatalf("PackMethod Spork.ActivateSpork: %v", err)
	}
	bSpork2Activate := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      h.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               2,
		PreviousHash:         bSpork1Create.Hash,
		MomentumAcknowledged: m3.Identifier(),
		Address:              h.sporkKP.addr,
		ToAddress:            types.SporkContract,
		Data:                 activateSporkData,
		FusedPlasma:          60_000,
	}
	signAB(bSpork2Activate, h.sporkKP)

	// Standalone strict ApplyBlock checks on m3 frontier before momentum inclusion.
	vctx3 := verifier.NewPoolContext(h.mp, h.ap, h.params).WithMomentumStoreLoader(h.mp.GetMomentumStoreAt)
	if _, err := sup.ApplyBlock(vctx3, bAlice6PillarReg, standaloneOpts); err != nil {
		t.Fatalf("standalone ApplyBlock(Pillar.Register): %v", err)
	}
	if _, err := sup.ApplyBlock(vctx3, bBob1Ping, standaloneOpts); err != nil {
		t.Fatalf("standalone ApplyBlock(Bob newly fused plasma): %v", err)
	}
	if _, err := sup.ApplyBlock(vctx3, bSpork2Activate, standaloneOpts); err != nil {
		t.Fatalf("standalone ApplyBlock(Spork.ActivateSpork): %v", err)
	}

	m4 := commitMomentum(m3, 1_700_000_030, []*nom.AccountBlock{
		bAlice6PillarReg,
		bAlice7SentinelReg,
		bAlice8RecvMint,
		bBob1Ping,
		bSpork2Activate,
	})

	// -------------------------------------------------------------------------
	// Momentum 5 (h=5): Stage-2 ContractReceives:
	//   - Pillar.Register -> saves PillarInfo + emits 150,000 QSR Token.Burn() descendant!
	//   - Sentinel.Register -> saves SentinelInfo + retains 50,000 QSR (0 descendants)
	//   - Spork.ActivateSpork -> sets Activated=true, EnforcementHeight = m4.Height + 6 = 10!
	// -------------------------------------------------------------------------
	recvPillarReg := generateAndVerifyContractReceive(types.PillarContract, bAlice6PillarReg.Hash, m4.Identifier())
	if len(recvPillarReg.DescendantBlocks) != 1 {
		t.Fatalf("Pillar.Register emitted %d descendants, want 1 Token.Burn ContractSend", len(recvPillarReg.DescendantBlocks))
	}
	burnDesc := recvPillarReg.DescendantBlocks[0]
	if burnDesc.ToAddress != types.TokenContract ||
		burnDesc.TokenStandard != types.QsrTokenStandard ||
		burnDesc.Amount != cfg.PillarRegisterQsrBaseAmount ||
		string(burnDesc.Data) != string(abi_common.PackTokenBurn()) {
		t.Fatalf("unexpected Pillar.Register Token.Burn descendant: to=%s zts=%s amt=%s data=%x",
			burnDesc.ToAddress, burnDesc.TokenStandard, burnDesc.Amount, burnDesc.Data)
	}

	recvSentinelReg := generateAndVerifyContractReceive(types.SentinelContract, bAlice7SentinelReg.Hash, m4.Identifier())
	if len(recvSentinelReg.DescendantBlocks) != 0 {
		t.Fatalf("Sentinel.Register emitted %d descendants, want 0", len(recvSentinelReg.DescendantBlocks))
	}

	recvSporkActivate := generateAndVerifyContractReceive(types.SporkContract, bSpork2Activate.Hash, m4.Identifier())
	if len(recvSporkActivate.DescendantBlocks) != 0 {
		t.Fatalf("Spork.ActivateSpork emitted %d descendants, want 0", len(recvSporkActivate.DescendantBlocks))
	}

	m5 := commitMomentum(m4, 1_700_000_040, []*nom.AccountBlock{
		recvPillarReg,
		recvSentinelReg,
		recvSporkActivate,
	})

	// -------------------------------------------------------------------------
	// Momentum 6 (h=6): Cross-contract Token.Burn() receive of Pillar.Register's
	// emitted 150,000 QSR ContractSend descendant!
	// -------------------------------------------------------------------------
	recvTokenBurn := generateAndVerifyContractReceive(types.TokenContract, burnDesc.Hash, m5.Identifier())
	if len(recvTokenBurn.DescendantBlocks) != 0 {
		t.Fatalf("Token.Burn emitted %d descendants, want 0", len(recvTokenBurn.DescendantBlocks))
	}
	m6 := commitMomentum(m5, 1_700_000_050, []*nom.AccountBlock{recvTokenBurn})

	// -------------------------------------------------------------------------
	// Final End-to-End State Verification Across All 6 Contracts, MomentumPool
	// Indices (SporkIndex, DelegationIndex), Account Balances & ChainCache!
	// -------------------------------------------------------------------------
	ms6, rel6 := h.mp.GetFrontierMomentumStore()
	defer rel6()
	mkReadCtx := func(addr types.Address) *AccountVmContext {
		return NewAccountVmContext(AccountVmContextConfig{
			Address:       addr,
			MomentumStore: ms6,
			SporkHeight:   m6.Height,
			Params:        h.params,
			ChainCache:    h.chainCache,
		})
	}

	// 1. PlasmaContract state + ChainCache rolling plasma record for Bob.
	plasmaCtx := mkReadCtx(types.PlasmaContract)
	bobFused, err := plasma.GetFusedAmount(plasmaCtx, bob.addr)
	if err != nil || bobFused != fuseAmt {
		t.Fatalf("Plasma.GetFusedAmount(bob) = (%s, %v), want %s", bobFused, err, fuseAmt)
	}
	fusionInfo, err := plasma.GetFusionInfo(plasmaCtx, alice.addr, bAlice1Fuse.Hash)
	if err != nil {
		t.Fatalf("Plasma.GetFusionInfo: %v", err)
	}
	wantExpHeight := m2.Height + cfg.FuseExpirationMomentums
	if fusionInfo.Amount != fuseAmt || fusionInfo.Beneficiary != bob.addr || fusionInfo.ExpirationHeight != wantExpHeight {
		t.Fatalf("unexpected FusionInfo: %+v (want exp=%d)", fusionInfo, wantExpHeight)
	}
	bobCP, err := h.chainCache.GetChainPlasma(bob.addr, m4.Height)
	if err != nil || bobCP != common.FromUint64(21_000) {
		t.Fatalf("ChainCache.GetChainPlasma(bob, h=%d) = (%s, %v), want 21000", m4.Height, bobCP, err)
	}

	// 2. PillarContract state + MomentumPool DelegationIndex live mirror.
	pillarCtx := mkReadCtx(types.PillarContract)
	pInfo, err := pillar.GetPillarInfo(pillarCtx, "AlphaPillar")
	if err != nil {
		t.Fatalf("Pillar.GetPillarInfo: %v", err)
	}
	if !pInfo.IsActive() ||
		pInfo.BlockProducingAddress != pillarProd.addr ||
		pInfo.RewardWithdrawAddress != pillarRew.addr ||
		pInfo.StakeAddress != alice.addr ||
		pInfo.Amount != cfg.PillarRegisterZnnAmount ||
		pInfo.GiveBlockRewardPercentage != 25 ||
		pInfo.GiveDelegateRewardPercentage != 50 ||
		pInfo.PillarType != pillar.PillarTypeNormal {
		t.Fatalf("unexpected PillarInfo: %+v", pInfo)
	}
	prodName, prodFound, err := pillar.GetProducingPillarName(pillarCtx, pillarProd.addr)
	if err != nil || !prodFound || prodName != "AlphaPillar" {
		t.Fatalf("Pillar.GetProducingPillarName = (%q, %v, %v), want (AlphaPillar, true, nil)", prodName, prodFound, err)
	}
	if dep, err := abi_common.GetQsrDeposit(pillarCtx, alice.addr); err != nil || !dep.Qsr.IsZero() {
		t.Fatalf("Pillar QsrDeposit(alice) = (%s, %v), want 0 after consume", dep.Qsr, err)
	}
	if h.mp.DelegationIndex().ActivePillarCount() != 1 {
		t.Fatalf("MomentumPool.DelegationIndex().ActivePillarCount() = %d, want 1", h.mp.DelegationIndex().ActivePillarCount())
	}

	// 3. SentinelContract state (50,000 QSR retained, 5,000 ZNN locked).
	sentinelCtx := mkReadCtx(types.SentinelContract)
	sentInfo, err := sentinel.GetSentinelInfo(sentinelCtx, alice.addr)
	if err != nil {
		t.Fatalf("Sentinel.GetSentinelInfo: %v", err)
	}
	if sentInfo.Owner != alice.addr ||
		sentInfo.ZnnAmount != cfg.SentinelRegisterZnnAmount ||
		sentInfo.QsrAmount != cfg.SentinelRegisterQsrAmount ||
		sentInfo.RevokeTimestamp != 0 {
		t.Fatalf("unexpected SentinelInfo: %+v", sentInfo)
	}
	if dep, err := abi_common.GetQsrDeposit(sentinelCtx, alice.addr); err != nil || !dep.Qsr.IsZero() {
		t.Fatalf("Sentinel QsrDeposit(alice) = (%s, %v), want 0 after consume", dep.Qsr, err)
	}
	if qsrBal, err := ms6.GetAccountStore(types.SentinelContract).GetBalance(types.QsrTokenStandard); err != nil || qsrBal != cfg.SentinelRegisterQsrAmount {
		t.Fatalf("SentinelContract QSR balance = (%s, %v), want %s", qsrBal, err, cfg.SentinelRegisterQsrAmount)
	}

	// 4. StakeContract state (weightedAmount = ((9 + 3) * 10 ZNN) / 10 = 12 ZNN).
	stakeCtx := mkReadCtx(types.StakeContract)
	stInfo, err := stake.GetStakeInfo(stakeCtx, alice.addr, bAlice4Stake.Hash)
	if err != nil {
		t.Fatalf("Stake.GetStakeInfo: %v", err)
	}
	wantWeighted := common.FromUint64(1_200_000_000) // 12 ZNN
	if stInfo.Amount != stakeAmt ||
		stInfo.WeightedAmount != wantWeighted ||
		stInfo.StartTime != int64(m2.TimestampUnix) ||
		stInfo.ExpirationTime != int64(m2.TimestampUnix)+stakeDurSec ||
		stInfo.RevokeTime != 0 {
		t.Fatalf("unexpected StakeInfo: %+v", stInfo)
	}

	// 5. TokenContract state (CORE issued & minted to Alice + 150,000 QSR burned from QSR TotalSupply!).
	tokenCtx := mkReadCtx(types.TokenContract)
	coreInfo, err := token.GetTokenInfo(tokenCtx, coreZTS)
	if err != nil {
		t.Fatalf("Token.GetTokenInfo(CORE): %v", err)
	}
	if coreInfo.Owner != alice.addr || coreInfo.TokenName != "CoreToken" || coreInfo.TokenSymbol != "CORE" || coreInfo.TotalSupply != common.FromUint64(1_000_000) {
		t.Fatalf("unexpected CORE TokenInfo: %+v", coreInfo)
	}
	aliceCoreBal, err := ms6.GetAccountStore(alice.addr).GetBalance(coreZTS)
	if err != nil || aliceCoreBal != common.FromUint64(1_000_000) {
		t.Fatalf("Alice CORE balance = (%s, %v), want 1000000", aliceCoreBal, err)
	}
	qsrInfo, err := token.GetTokenInfo(tokenCtx, types.QsrTokenStandard)
	if err != nil {
		t.Fatalf("Token.GetTokenInfo(QSR): %v", err)
	}
	wantQsrSupply, _ := initAliceQsr.Sub(cfg.PillarRegisterQsrBaseAmount)
	if qsrInfo.TotalSupply != wantQsrSupply {
		t.Fatalf("QSR TotalSupply after Pillar.Register burn = %s, want %s", qsrInfo.TotalSupply, wantQsrSupply)
	}
	if tokQsrBal, err := ms6.GetAccountStore(types.TokenContract).GetBalance(types.QsrTokenStandard); err != nil || !tokQsrBal.IsZero() {
		t.Fatalf("TokenContract QSR balance after Burn = (%s, %v), want 0", tokQsrBal, err)
	}

	// 6. SporkContract state + MomentumPool SporkIndex live mirror.
	sporkCtx := mkReadCtx(types.SporkContract)
	spInfo, err := spork.GetSporkInfo(sporkCtx, sporkID)
	if err != nil {
		t.Fatalf("Spork.GetSporkInfo: %v", err)
	}
	wantEnforcement := m4.Height + cfg.SporkEnforcementDelay // 4 + 6 = 10
	if !spInfo.Activated || spInfo.EnforcementHeight != wantEnforcement || spInfo.Name != "CoreTestSpork" {
		t.Fatalf("unexpected SporkInfo: %+v (want Activated=true EnforcementHeight=%d)", spInfo, wantEnforcement)
	}
	idxRec, idxFound := h.mp.SporkIndex().GetSpork(sporkID)
	if !idxFound || !idxRec.Activated || idxRec.EnforcementHeight != wantEnforcement {
		t.Fatalf("MomentumPool.SporkIndex().GetSpork = (%+v, %v), want Activated=true EnforcementHeight=%d", idxRec, idxFound, wantEnforcement)
	}
	if h.mp.SporkIndex().IsSporkActiveAt(wantEnforcement-1, sporkID) {
		t.Fatalf("spork must NOT be active at height %d (< %d)", wantEnforcement-1, wantEnforcement)
	}
	if !h.mp.SporkIndex().IsSporkActiveAt(wantEnforcement, sporkID) {
		t.Fatalf("spork MUST be active at height %d", wantEnforcement)
	}

	// 7. Alice's remaining native balances reflect every single core contract debit.
	//    ZNN: 100,000 - 15,000 (Pillar) - 5,000 (Sentinel) - 10 (Stake) - 1 (Token) = 79,989 ZNN
	//    QSR: 500,000 - 20 (Fuse) - 150,000 (Pillar) - 50,000 (Sentinel) = 299,980 QSR
	wantAliceZnn := common.FromUint64(7_998_900_000_000)
	wantAliceQsr := common.FromUint64(29_998_000_000_000)
	aliceAS := ms6.GetAccountStore(alice.addr)
	if gotZnn, err := aliceAS.GetBalance(types.ZnnTokenStandard); err != nil || gotZnn != wantAliceZnn {
		t.Fatalf("Alice final ZNN balance = (%s, %v), want %s", gotZnn, err, wantAliceZnn)
	}
	if gotQsr, err := aliceAS.GetBalance(types.QsrTokenStandard); err != nil || gotQsr != wantAliceQsr {
		t.Fatalf("Alice final QSR balance = (%s, %v), want %s", gotQsr, err, wantAliceQsr)
	}
}
