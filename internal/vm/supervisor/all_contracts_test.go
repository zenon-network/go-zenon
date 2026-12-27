package supervisor

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math/big"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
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
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 1. NewFullRegistry: All 12 Contracts & Every Method Selector Across 32 Variants
// -----------------------------------------------------------------------------

func TestFullRegistryAll12Contracts32Variants(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	reg := NewFullRegistry(params)

	// Nil params must compile cleanly with Alphanet/Mainnet defaults.
	nilReg := NewFullRegistry(nil)
	if _, err := nilReg.GetMethod(uint8(pow.SporkBitPtlc), types.PtlcContract, ptlc.SelectorCreate[:]); err != nil {
		t.Fatalf("NewFullRegistry(nil) Ptlc.Create: %v", err)
	}

	type contractSelectors struct {
		addr      types.Address
		name      string
		selectors [][4]byte
	}

	originAlwaysPresent := []contractSelectors{
		{
			addr:      types.PlasmaContract,
			name:      "Plasma",
			selectors: [][4]byte{plasma.SelectorFuse, plasma.SelectorCancelFuse},
		},
		{
			addr: types.PillarContract,
			name: "Pillar",
			selectors: [][4]byte{
				pillar.SelectorRegister, pillar.SelectorRegisterLegacy, pillar.SelectorUpdatePillar,
				pillar.SelectorRevoke, pillar.SelectorDelegate, pillar.SelectorUndelegate,
				pillar.SelectorDepositQsr, pillar.SelectorWithdrawQsr, pillar.SelectorCollectReward,
				pillar.SelectorUpdate,
			},
		},
		{
			addr: types.TokenContract,
			name: "Token",
			selectors: [][4]byte{
				token.SelectorIssueToken, token.SelectorMint, token.SelectorBurn, token.SelectorUpdateToken,
			},
		},
		{
			addr: types.SentinelContract,
			name: "Sentinel",
			selectors: [][4]byte{
				sentinel.SelectorRegister, sentinel.SelectorRevoke, sentinel.SelectorUpdate,
				sentinel.SelectorDepositQsr, sentinel.SelectorWithdrawQsr, sentinel.SelectorCollectReward,
			},
		},
		{
			addr: types.StakeContract,
			name: "Stake",
			selectors: [][4]byte{
				stake.SelectorStake, stake.SelectorCancel, stake.SelectorUpdate, stake.SelectorCollectReward,
			},
		},
		{
			addr:      types.SporkContract,
			name:      "Spork",
			selectors: [][4]byte{spork.SelectorCreateSpork, spork.SelectorActivateSpork},
		},
		{
			addr:      types.SwapContract,
			name:      "Swap",
			selectors: [][4]byte{swap.SelectorRetrieveAssets},
		},
	}

	accelSporkMethods := [][4]byte{
		accelerator.SelectorUpdate,
		accelerator.SelectorCreateProject,
		accelerator.SelectorAddPhase,
		accelerator.SelectorUpdatePhase,
		accelerator.SelectorVoteByName,
		accelerator.SelectorVoteByProdAddress,
	}

	liqAccelMethods := [][4]byte{
		liquidity.SelectorFund,
		liquidity.SelectorBurnZnn,
	}

	liqBridgeMethods := [][4]byte{
		liquidity.SelectorSetTokenTuple,
		liquidity.SelectorLiquidityStake,
		liquidity.SelectorCancelLiquidityStake,
		liquidity.SelectorUnlockLiquidityStakeEntries,
		liquidity.SelectorSetAdditionalReward,
		liquidity.SelectorCollectReward,
		liquidity.SelectorSetIsHalted,
		liquidity.SelectorChangeAdministrator,
		liquidity.SelectorProposeAdministrator,
		liquidity.SelectorNominateGuardians,
		liquidity.SelectorEmergency,
	}

	bridgeAll20Methods := [][4]byte{
		bridge.SelectorWrapToken,
		bridge.SelectorUpdateWrapRequest,
		bridge.SelectorSetNetwork,
		bridge.SelectorRemoveNetwork,
		bridge.SelectorSetTokenPair,
		bridge.SelectorSetNetworkMetadata,
		bridge.SelectorRemoveTokenPair,
		bridge.SelectorHalt,
		bridge.SelectorUnhalt,
		bridge.SelectorEmergency,
		bridge.SelectorChangeTssECDSAPubKey,
		bridge.SelectorChangeAdministrator,
		bridge.SelectorProposeAdministrator,
		bridge.SelectorSetAllowKeyGen,
		bridge.SelectorSetBridgeMetadata,
		bridge.SelectorUnwrapToken,
		bridge.SelectorRevokeUnwrapRequest,
		bridge.SelectorRedeem,
		bridge.SelectorNominateGuardians,
		bridge.SelectorSetOrchestratorInfo,
	}

	htlcAll5Methods := [][4]byte{
		htlc.SelectorCreate,
		htlc.SelectorReclaim,
		htlc.SelectorUnlock,
		htlc.SelectorDenyProxyUnlock,
		htlc.SelectorAllowProxyUnlock,
	}

	ptlcAll6Methods := [][4]byte{
		ptlc.SelectorCreate,
		ptlc.SelectorCreateWithReclaimLock,
		ptlc.SelectorUnlock,
		ptlc.SelectorProxyUnlock,
		ptlc.SelectorReclaim,
		ptlc.SelectorReclaimWithSignature,
	}

	userAddr := newKP(0xb0).addr
	htlc256Data, err := htlc.ABI().PackMethod("Unlock", types.Hash{1}, make([]byte, 256))
	if err != nil {
		t.Fatalf("PackMethod Htlc.Unlock(256B): %v", err)
	}

	for raw := uint8(0); raw < NumSporkVariants; raw++ {
		norm := pow.NormalizeSporkMask(raw)
		hasAccel := norm&uint8(pow.SporkBitAccelerator) != 0
		hasBridge := norm&uint8(pow.SporkBitBridgeAndLiquidity) != 0
		hasHtlc := norm&uint8(pow.SporkBitHtlc) != 0
		hasDP := norm&uint8(pow.SporkBitDynamicPlasma) != 0
		hasPtlc := norm&uint8(pow.SporkBitPtlc) != 0

		// Verify downward closure invariant explicitly:
		// Htlc (4) => BridgeAndLiquidity (2) => Accelerator (1).
		if hasHtlc && (!hasBridge || !hasAccel) {
			t.Fatalf("raw=%d norm=%d violated downward closure Htlc => BridgeAndLiquidity => Accelerator", raw, norm)
		}
		if hasBridge && !hasAccel {
			t.Fatalf("raw=%d norm=%d violated downward closure BridgeAndLiquidity => Accelerator", raw, norm)
		}

		// 1. All 7 origin-complete contracts always exist.
		for _, chk := range originAlwaysPresent {
			for _, sel := range chk.selectors {
				if _, err := reg.GetMethod(raw, chk.addr, sel[:]); err != nil {
					t.Fatalf("mask=%d (norm=%d): %s selector %x missing: %v", raw, norm, chk.name, sel, err)
				}
			}
		}

		// 2. Plasma.SetVariables gated strictly by DynamicPlasmaSpork.
		_, err := reg.GetMethod(raw, types.PlasmaContract, plasma.SelectorSetVariables[:])
		if hasDP && err != nil {
			t.Fatalf("mask=%d: Plasma.SetVariables should exist, got %v", raw, err)
		}
		if !hasDP && !errors.Is(err, vmerr.ErrContractMethodNotFound) {
			t.Fatalf("mask=%d: Plasma.SetVariables should be absent, got %v", raw, err)
		}

		// 3. Accelerator: Donate always exists; 6 full methods exist IFF hasAccel.
		if _, err := reg.GetMethod(raw, types.AcceleratorContract, accelerator.SelectorDonate[:]); err != nil {
			t.Fatalf("mask=%d: Accelerator.Donate missing: %v", raw, err)
		}
		for _, sel := range accelSporkMethods {
			_, err := reg.GetMethod(raw, types.AcceleratorContract, sel[:])
			if hasAccel && err != nil {
				t.Fatalf("mask=%d (norm=%d): Accelerator selector %x should exist: %v", raw, norm, sel, err)
			}
			if !hasAccel && !errors.Is(err, vmerr.ErrContractMethodNotFound) {
				t.Fatalf("mask=%d (norm=%d): Accelerator selector %x should be absent, got %v", raw, norm, sel, err)
			}
		}

		// 4. Liquidity: Donate + Update always exist; Update swaps LegacyUpdateMethod -> UpdateMethod on hasBridge!
		if _, err := reg.GetMethod(raw, types.LiquidityContract, liquidity.SelectorDonate[:]); err != nil {
			t.Fatalf("mask=%d: Liquidity.Donate missing: %v", raw, err)
		}
		updMethod, err := reg.GetMethod(raw, types.LiquidityContract, liquidity.SelectorUpdate[:])
		if err != nil {
			t.Fatalf("mask=%d: Liquidity.Update missing: %v", raw, err)
		}
		if hasBridge {
			if _, ok := updMethod.(*liquidity.UpdateMethod); !ok {
				t.Fatalf("mask=%d (norm=%d): Liquidity.Update type = %T, want *liquidity.UpdateMethod", raw, norm, updMethod)
			}
		} else {
			if _, ok := updMethod.(*liquidity.LegacyUpdateMethod); !ok {
				t.Fatalf("mask=%d (norm=%d): Liquidity.Update type = %T, want *liquidity.LegacyUpdateMethod", raw, norm, updMethod)
			}
		}
		for _, sel := range liqAccelMethods {
			_, err := reg.GetMethod(raw, types.LiquidityContract, sel[:])
			if hasAccel && err != nil {
				t.Fatalf("mask=%d: Liquidity accel selector %x missing: %v", raw, sel, err)
			}
			if !hasAccel && !errors.Is(err, vmerr.ErrContractMethodNotFound) {
				t.Fatalf("mask=%d: Liquidity accel selector %x should be absent, got %v", raw, sel, err)
			}
		}
		for _, sel := range liqBridgeMethods {
			_, err := reg.GetMethod(raw, types.LiquidityContract, sel[:])
			if hasBridge && err != nil {
				t.Fatalf("mask=%d: Liquidity bridge selector %x missing: %v", raw, sel, err)
			}
			if !hasBridge && !errors.Is(err, vmerr.ErrContractMethodNotFound) {
				t.Fatalf("mask=%d: Liquidity bridge selector %x should be absent, got %v", raw, sel, err)
			}
		}

		// 5. Bridge: deployed IFF hasBridge (20 active methods); SetRedeemDelay ALWAYS unwired!
		if !hasBridge {
			if _, err := reg.GetContract(raw, types.BridgeContract); !errors.Is(err, vmerr.ErrContractDoesntExist) {
				t.Fatalf("mask=%d: Bridge should be absent, got %v", raw, err)
			}
		} else {
			for _, sel := range bridgeAll20Methods {
				if _, err := reg.GetMethod(raw, types.BridgeContract, sel[:]); err != nil {
					t.Fatalf("mask=%d: Bridge selector %x missing: %v", raw, sel, err)
				}
			}
			if _, err := reg.GetMethod(raw, types.BridgeContract, bridge.SelectorSetRedeemDelay[:]); !errors.Is(err, vmerr.ErrContractMethodNotFound) {
				t.Fatalf("mask=%d: Bridge.SetRedeemDelay MUST remain unwired (ErrContractMethodNotFound), got %v", raw, err)
			}
		}

		// 6. Htlc: deployed IFF hasHtlc (5 methods; Unlock 256B send gate active IFF hasDP).
		if !hasHtlc {
			if _, err := reg.GetContract(raw, types.HtlcContract); !errors.Is(err, vmerr.ErrContractDoesntExist) {
				t.Fatalf("mask=%d: Htlc should be absent, got %v", raw, err)
			}
		} else {
			for _, sel := range htlcAll5Methods {
				if _, err := reg.GetMethod(raw, types.HtlcContract, sel[:]); err != nil {
					t.Fatalf("mask=%d: Htlc selector %x missing: %v", raw, sel, err)
				}
			}
			unlockM, _ := reg.GetMethod(raw, types.HtlcContract, htlc.SelectorUnlock[:])
			send256 := &nom.AccountBlock{Address: userAddr, ToAddress: types.HtlcContract, Data: append([]byte(nil), htlc256Data...)}
			err256 := unlockM.ValidateSendBlock(send256)
			if hasDP && !errors.Is(err256, vmerr.ErrInvalidPreimage) {
				t.Fatalf("mask=%d (DP): Htlc.Unlock(256B) got %v, want ErrInvalidPreimage", raw, err256)
			}
			if !hasDP && err256 != nil {
				t.Fatalf("mask=%d (pre-DP): Htlc.Unlock(256B) should pass ValidateSendBlock, got %v", raw, err256)
			}
		}

		// 7. Ptlc: deployed IFF hasPtlc (6 methods; NO Allow/DenyProxyUnlock!).
		if !hasPtlc {
			if _, err := reg.GetContract(raw, types.PtlcContract); !errors.Is(err, vmerr.ErrContractDoesntExist) {
				t.Fatalf("mask=%d: Ptlc should be absent, got %v", raw, err)
			}
		} else {
			for _, sel := range ptlcAll6Methods {
				if _, err := reg.GetMethod(raw, types.PtlcContract, sel[:]); err != nil {
					t.Fatalf("mask=%d: Ptlc selector %x missing: %v", raw, sel, err)
				}
			}
			for _, forbidden := range [][4]byte{htlc.SelectorDenyProxyUnlock, htlc.SelectorAllowProxyUnlock} {
				if _, err := reg.GetMethod(raw, types.PtlcContract, forbidden[:]); !errors.Is(err, vmerr.ErrContractMethodNotFound) {
					t.Fatalf("mask=%d: Ptlc must NOT expose selector %x, got %v", raw, forbidden, err)
				}
			}
		}
	}

	// Cross-check plasma tiers against pow.GetBasePlasmaForAccountBlock on full-spork mask (0x1f).
	fullMask := uint8(0x1f)
	plasmaChecks := []struct {
		to   types.Address
		sel  [4]byte
		want uint64
	}{
		{types.SwapContract, swap.SelectorRetrieveAssets, pow.EmbeddedWDoubleResponsePlasma},
		{types.AcceleratorContract, accelerator.SelectorUpdate, pow.EmbeddedWResponsePlasma},
		{types.LiquidityContract, liquidity.SelectorCollectReward, pow.EmbeddedWDoubleResponsePlasma},
		{types.BridgeContract, bridge.SelectorRedeem, pow.EmbeddedWResponsePlasma},
		{types.HtlcContract, htlc.SelectorUnlock, pow.EmbeddedWResponsePlasma},
		{types.PtlcContract, ptlc.SelectorProxyUnlock, pow.EmbeddedWResponsePlasma},
	}
	for _, pc := range plasmaChecks {
		got, err := pow.GetBasePlasmaForAccountBlock(&nom.AccountBlock{
			BlockType: nom.BlockTypeUserSend,
			Address:   userAddr,
			ToAddress: pc.to,
			Data:      pc.sel[:],
		}, fullMask)
		if err != nil || got != pc.want {
			t.Fatalf("GetBasePlasmaForAccountBlock(%s, %x) = (%d, %v), want (%d, nil)", pc.to, pc.sel, got, err, pc.want)
		}
	}
}

// -----------------------------------------------------------------------------
// 2. End-to-End Supervisor + MomentumVM Integration Across All 6 Extended Contracts
//    (Accelerator, Swap, HTLC, PTLC, Bridge, Liquidity)
// -----------------------------------------------------------------------------

func signTestSwapHighS(t *testing.T, priv32 [32]byte, sender types.Address) (pubStr, sigStr string, keyIdHash types.Hash) {
	t.Helper()
	pub65, err := crypto.ScalarBaseMult(priv32)
	if err != nil {
		t.Fatalf("ScalarBaseMult: %v", err)
	}
	pubStr = base64.StdEncoding.EncodeToString(pub65[:])
	const hdr = "Zenon secp256k1 signature:"
	body := "ZNN swap retrieve assets " + pubStr + " " + sender.String()
	pre := make([]byte, 0, 1+len(hdr)+1+len(body))
	pre = append(pre, byte(len(hdr)))
	pre = append(pre, hdr...)
	pre = append(pre, uint8(len(body)&0xff))
	pre = append(pre, body...)
	h1 := sha256.Sum256(pre)
	digest := sha256.Sum256(h1[:])

	recSig, err := crypto.SignRecoverable(digest[:], priv32[:])
	if err != nil {
		t.Fatalf("SignRecoverable: %v", err)
	}
	// Flip to high-S to exercise high-S secp256k1 acceptance through the full VM!
	secpN, _ := new(big.Int).SetString("FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364141", 16)
	s := new(big.Int).SetBytes(recSig[32:64])
	new(big.Int).Sub(secpN, s).FillBytes(recSig[32:64])
	recSig[64] ^= 1

	var wire [65]byte
	wire[0] = recSig[64] + 31
	copy(wire[1:65], recSig[0:64])
	sigStr = base64.StdEncoding.EncodeToString(wire[:])

	comp33, err := crypto.CompressPubkey(pub65[:])
	if err != nil {
		t.Fatalf("CompressPubkey: %v", err)
	}
	h160 := crypto.Hash160(comp33[:])
	keyIdHash = types.Hash(sha256.Sum256(h160[:]))
	return pubStr, sigStr, keyIdHash
}

func TestExtendedContractsEndToEndSupervisorAndMomentumVM(t *testing.T) {
	t.Parallel()

	h := newSupHarness(t, nil)
	cfg := h.params.Config()

	alice := newKP(0xc1)
	bob := newKP(0xc2)
	relayer := newKP(0xc3)
	pillarKP := newKP(0xc4)

	// Prepare real Swap key + high-S signature for Alice.
	var swapPriv [32]byte
	swapPriv[31] = 0x37
	swapPubStr, swapSigStr, swapKeyIdHash := signTestSwapHighS(t, swapPriv, alice.addr)
	swapZnnAmt := common.FromUint64(2_500_000_000) // 25 ZNN
	swapQsrAmt := common.FromUint64(7_500_000_000) // 75 QSR

	// Prepare real BIP-340 keypair for PTLC.
	var ptlcPriv [32]byte
	ptlcPriv[31] = 0x45
	ptlcPubXOnly, err := crypto.BIP340Pubkey(ptlcPriv[:])
	if err != nil {
		t.Fatalf("BIP340Pubkey: %v", err)
	}

	// Prepare Bridge compressed TSS key + 5 guardians.
	var tssPriv [32]byte
	tssPriv[31] = 0x51
	tssComp33, err := crypto.ScalarBaseMultCompressed(tssPriv)
	if err != nil {
		t.Fatalf("ScalarBaseMultCompressed: %v", err)
	}
	tssDecomp65, err := crypto.DecompressPubkey(tssComp33[:])
	if err != nil {
		t.Fatalf("DecompressPubkey: %v", err)
	}
	guardians := make([]types.Address, 5)
	for i := range guardians {
		guardians[i] = newKP(byte(0xd0 + i)).addr
	}

	initAliceZnn := common.FromUint64(100_000_000_000) // 1,000 ZNN
	initAliceQsr := common.FromUint64(100_000_000_000) // 1,000 QSR
	maxSupply := common.FromUint64(100_000_000_000_000)

	// Height 1 (Genesis): seed balances, fused QSR, ZNN/QSR TokenInfo, active Pillar,
	// Swap entry at bare keyIdHash[32], Bridge ready config, Liquidity tuple, and
	// activate Accelerator/BridgeAndLiquidity/Htlc/Ptlc sporks at height 2!
	m1 := h.commitGenesis(func(ms *chain.MomentumStore) {
		seedBalance(t, ms, alice.addr, types.ZnnTokenStandard, initAliceZnn)
		seedBalance(t, ms, alice.addr, types.QsrTokenStandard, initAliceQsr)

		for _, addr := range []types.Address{alice.addr, bob.addr, relayer.addr, pillarKP.addr} {
			fk := plasma.FusedAmountKey(addr)
			fv := common.FromUint64(200_000_000_000).ToBytes32() // 2,000 QSR = 4,200,000 plasma
			if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(fk[:], fv[:]); err != nil {
				t.Fatalf("seed fused QSR: %v", err)
			}
		}

		seedTokenInfo(t, ms, token.TokenInfo{
			TokenStandard: types.ZnnTokenStandard,
			Owner:         types.TokenContract,
			TokenName:     "Zenon",
			TokenSymbol:   "ZNN",
			TokenDomain:   "zenon.network",
			TotalSupply:   initAliceZnn,
			MaxSupply:     maxSupply,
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
			MaxSupply:     maxSupply,
			Decimals:      8,
			IsMintable:    true,
			IsBurnable:    true,
			IsUtility:     true,
		})

		// Activate all 4 extended contract sporks at height 2!
		seedSpork(t, ms, types.AcceleratorSpork, "AcceleratorSpork", true, 2)
		seedSpork(t, ms, types.BridgeAndLiquiditySpork, "BridgeAndLiquiditySpork", true, 2)
		seedSpork(t, ms, types.HtlcSpork, "HtlcSpork", true, 2)
		seedSpork(t, ms, types.PtlcSpork, "PtlcSpork", true, 2)

		// Seed 1 active Pillar in PillarContract so Accelerator VoteByName succeeds.
		pInfoPacked, err := pillar.ABI().PackVariable(
			"pillarInfo",
			"AccelPillar",
			pillarKP.addr,
			pillarKP.addr,
			pillarKP.addr,
			cfg.PillarRegisterZnnAmount,
			int64(1_700_000_000),
			int64(0),
			uint8(0),
			uint8(0),
			pillar.PillarTypeNormal,
		)
		if err != nil {
			t.Fatalf("PackVariable pillarInfo: %v", err)
		}
		pk := pillar.PillarInfoKey("AccelPillar")
		if err := ms.GetAccountStore(types.PillarContract).SetStorage(pk[:], pInfoPacked); err != nil {
			t.Fatalf("seed pillarInfo: %v", err)
		}

		// Seed Swap entry at BARE 32-byte keyIdHash[32] (ZERO prefix byte!).
		swapPacked, err := swap.ABI().PackVariable("swapEntry", swapZnnAmt, swapQsrAmt)
		if err != nil {
			t.Fatalf("PackVariable swapEntry: %v", err)
		}
		if err := ms.GetAccountStore(types.SwapContract).SetStorage(swapKeyIdHash[:], swapPacked); err != nil {
			t.Fatalf("seed swapEntry: %v", err)
		}

		// Seed Bridge ready state (BridgeInfo, OrchestratorInfo, SecurityInfo, EVM NetworkInfo + ZNN pair).
		bridgeCtx := NewAccountVmContext(AccountVmContextConfig{
			Address:       types.BridgeContract,
			MomentumStore: ms,
			Params:        h.params,
		})
		if err := bridge.SaveBridgeInfo(bridgeCtx, &bridge.BridgeInfo{
			Administrator:              alice.addr,
			CompressedTssECDSAPubKey:   base64.StdEncoding.EncodeToString(tssComp33[:]),
			DecompressedTssECDSAPubKey: base64.StdEncoding.EncodeToString(tssDecomp65[:]),
			AllowKeyGen:                false,
			Halted:                     false,
			UnhaltedAt:                 0,
			UnhaltDurationInMomentums:  1,
			TssNonce:                   0,
			Metadata:                   "{}",
		}); err != nil {
			t.Fatalf("SaveBridgeInfo: %v", err)
		}
		if err := bridge.SaveOrchestratorInfo(bridgeCtx, &bridge.OrchestratorInfo{
			WindowSize:              10,
			KeyGenThreshold:         3,
			ConfirmationsToFinality: 6,
			EstimatedMomentumTime:   10,
		}); err != nil {
			t.Fatalf("SaveOrchestratorInfo: %v", err)
		}
		if err := abi_common.SaveSecurityInfo(bridgeCtx, &abi_common.SecurityInfo{
			Guardians:          guardians,
			GuardiansVotes:     make([]types.Address, len(guardians)),
			AdministratorDelay: cfg.DefaultAdministratorDelayMomentum,
			SoftDelay:          cfg.DefaultSoftDelayMomentum,
		}); err != nil {
			t.Fatalf("SaveSecurityInfo bridge: %v", err)
		}
		if err := bridge.SaveNetworkInfo(bridgeCtx, &bridge.NetworkInfo{
			NetworkClass:    bridge.NetworkClassEVM,
			Id:              1,
			Name:            "Ethereum",
			ContractAddress: "0x1111111111111111111111111111111111111111",
			Metadata:        "{}",
			TokenPairs: []bridge.TokenPair{{
				TokenStandard: types.ZnnTokenStandard,
				TokenAddress:  "0x2222222222222222222222222222222222222222",
				Bridgeable:    true,
				Redeemable:    true,
				Owned:         false,
				MinAmount:     common.FromUint64(100_000_000), // 1 ZNN
				FeePercentage: 100,                            // 1% (100 bps)
				RedeemDelay:   10,
				Metadata:      "{}",
			}},
		}); err != nil {
			t.Fatalf("SaveNetworkInfo: %v", err)
		}
		for _, e := range bridgeCtx.Changes().Entries() {
			if e.Deleted {
				_ = ms.GetAccountStore(types.BridgeContract).DeleteStorage(e.Key[1:])
			} else if len(e.Key) > 1 && e.Key[0] == chain.PrefixAccountContractStorage {
				if err := ms.GetAccountStore(types.BridgeContract).SetStorage(e.Key[1:], e.Value); err != nil {
					t.Fatalf("apply bridge seed: %v", err)
				}
			}
		}

		// Seed LiquidityInfo with a ZNN staking tuple so Liquidity.LiquidityStake executes live.
		liqCtx := NewAccountVmContext(AccountVmContextConfig{
			Address:       types.LiquidityContract,
			MomentumStore: ms,
			Params:        h.params,
		})
		if err := liquidity.SaveLiquidityInfo(liqCtx, &liquidity.LiquidityInfo{
			Administrator: alice.addr,
			IsHalted:      false,
			TokenTuples: []liquidity.TokenTuple{{
				TokenStandard: types.ZnnTokenStandard.String(),
				ZnnPercentage: 10_000,
				QsrPercentage: 10_000,
				MinAmount:     common.FromUint64(100_000_000), // 1 ZNN
			}},
		}); err != nil {
			t.Fatalf("SaveLiquidityInfo: %v", err)
		}
		for _, e := range liqCtx.Changes().Entries() {
			if len(e.Key) > 1 && e.Key[0] == chain.PrefixAccountContractStorage {
				if err := ms.GetAccountStore(types.LiquidityContract).SetStorage(e.Key[1:], e.Value); err != nil {
					t.Fatalf("apply liquidity seed: %v", err)
				}
			}
		}
	})

	// Height 2: empty momentum so all 4 sporks enforced at height 2 are active at MA = m2!
	m2 := h.commitCustomMomentum(1_700_000_010, 1, 0, 0, nil)
	_ = m1

	sup := NewSupervisor(SupervisorConfig{
		Registry:   NewFullRegistry(h.params),
		Params:     h.params,
		ChainCache: h.chainCache,
	})
	mvm := NewMomentumVM(sup)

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

	genAndVerifyRecv := func(contractAddr types.Address, sendHash types.Hash, targetMA types.HashHeight) *nom.AccountBlock {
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
	// Momentum 3 (h=3): Alice submits UserSends hitting ALL 6 extended contracts!
	//   #1: Swap.RetrieveAssets (high-S secp256k1 sig!)
	//   #2: Htlc.Create (10 ZNN, SHA3-256)
	//   #3: Ptlc.Create (5 ZNN, BIP-340 x-only, wildcard dest)
	//   #4: Accelerator.CreateProject (1 ZNN fee)
	//   #5: Bridge.WrapToken (100 ZNN, EVM class 2 chain 1 -> 1 ZNN fee)
	//   #6: Liquidity.LiquidityStake (20 ZNN, 3 months -> 60 ZNN weighted)
	// -------------------------------------------------------------------------
	swapData, err := swap.ABI().PackMethod("RetrieveAssets", swapPubStr, swapSigStr)
	if err != nil {
		t.Fatalf("PackMethod Swap.RetrieveAssets: %v", err)
	}
	b1Swap := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m2.Identifier(),
		Address: alice.addr, ToAddress: types.SwapContract,
		Data: swapData, FusedPlasma: 120_000,
	}
	signAB(b1Swap, alice)

	htlcSecret := []byte("phase5-htlc-secret")
	htlcHashLock := crypto.SHA3256(htlcSecret)
	htlcAmt := common.FromUint64(1_000_000_000) // 10 ZNN
	htlcCreateData, err := htlc.ABI().PackMethod("Create", bob.addr, int64(1_700_010_000), htlc.HashTypeSHA3, uint8(32), htlcHashLock[:])
	if err != nil {
		t.Fatalf("PackMethod Htlc.Create: %v", err)
	}
	b2Htlc := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserSend,
		Height: 2, PreviousHash: b1Swap.Hash, MomentumAcknowledged: m2.Identifier(),
		Address: alice.addr, ToAddress: types.HtlcContract,
		Amount: htlcAmt, TokenStandard: types.ZnnTokenStandard,
		Data: htlcCreateData, FusedPlasma: 100_000,
	}
	signAB(b2Htlc, alice)

	ptlcAmt := common.FromUint64(500_000_000) // 5 ZNN
	ptlcCreateData, err := ptlc.ABI().PackMethod("Create", int64(1_700_010_000), ptlc.PointTypeBIP340, ptlcPubXOnly[:], types.ZeroAddress)
	if err != nil {
		t.Fatalf("PackMethod Ptlc.Create: %v", err)
	}
	b3Ptlc := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserSend,
		Height: 3, PreviousHash: b2Htlc.Hash, MomentumAcknowledged: m2.Identifier(),
		Address: alice.addr, ToAddress: types.PtlcContract,
		Amount: ptlcAmt, TokenStandard: types.ZnnTokenStandard,
		Data: ptlcCreateData, FusedPlasma: 100_000,
	}
	signAB(b3Ptlc, alice)

	accelProjData, err := accelerator.ABI().PackMethod("CreateProject", "Phase5Proj", "Full registry integration", "https://zenon.network", common.FromUint64(5_000_000_000), common.ZeroUint256())
	if err != nil {
		t.Fatalf("PackMethod Accelerator.CreateProject: %v", err)
	}
	b4Accel := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserSend,
		Height: 4, PreviousHash: b3Ptlc.Hash, MomentumAcknowledged: m2.Identifier(),
		Address: alice.addr, ToAddress: types.AcceleratorContract,
		Amount: cfg.AcceleratorProjectCreationFeeZnn, TokenStandard: types.ZnnTokenStandard,
		Data: accelProjData, FusedPlasma: 100_000,
	}
	signAB(b4Accel, alice)

	wrapAmt := common.FromUint64(10_000_000_000) // 100 ZNN -> 1% fee = 1 ZNN
	wrapData, err := bridge.ABI().PackMethod("WrapToken", bridge.NetworkClassEVM, uint32(1), "0x3333333333333333333333333333333333333333")
	if err != nil {
		t.Fatalf("PackMethod Bridge.WrapToken: %v", err)
	}
	b5Bridge := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserSend,
		Height: 5, PreviousHash: b4Accel.Hash, MomentumAcknowledged: m2.Identifier(),
		Address: alice.addr, ToAddress: types.BridgeContract,
		Amount: wrapAmt, TokenStandard: types.ZnnTokenStandard,
		Data: wrapData, FusedPlasma: 100_000,
	}
	signAB(b5Bridge, alice)

	liqStakeAmt := common.FromUint64(2_000_000_000) // 20 ZNN x 3 months = 60 ZNN weighted!
	liqStakeData, err := liquidity.ABI().PackMethod("LiquidityStake", int64(3)*cfg.StakeTimeUnitSec)
	if err != nil {
		t.Fatalf("PackMethod Liquidity.LiquidityStake: %v", err)
	}
	b6Liq := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserSend,
		Height: 6, PreviousHash: b5Bridge.Hash, MomentumAcknowledged: m2.Identifier(),
		Address: alice.addr, ToAddress: types.LiquidityContract,
		Amount: liqStakeAmt, TokenStandard: types.ZnnTokenStandard,
		Data: liqStakeData, FusedPlasma: 100_000,
	}
	signAB(b6Liq, alice)

	// Standalone strict ApplyBlock check on Swap.RetrieveAssets before momentum inclusion.
	vctx2 := verifier.NewPoolContext(h.mp, h.ap, h.params).WithMomentumStoreLoader(h.mp.GetMomentumStoreAt)
	optsStrict := DefaultApplyOptions()
	optsStrict.StoreLoader = h.mp.GetMomentumStoreAt
	if _, err := sup.ApplyBlock(vctx2, b1Swap, optsStrict); err != nil {
		t.Fatalf("standalone ApplyBlock(Swap.RetrieveAssets): %v", err)
	}

	m3 := commitMomentum(m2, 1_700_000_020, []*nom.AccountBlock{
		b1Swap, b2Htlc, b3Ptlc, b4Accel, b5Bridge, b6Liq,
	})

	// -------------------------------------------------------------------------
	// Momentum 4 (h=4): ContractReceives across ALL 6 extended contracts!
	// -------------------------------------------------------------------------
	recvSwap := genAndVerifyRecv(types.SwapContract, b1Swap.Hash, m3.Identifier())
	if len(recvSwap.DescendantBlocks) != 2 {
		t.Fatalf("Swap.RetrieveAssets emitted %d descendants, want 2 (ZNN + QSR Token.Mint)", len(recvSwap.DescendantBlocks))
	}
	recvHtlcCreate := genAndVerifyRecv(types.HtlcContract, b2Htlc.Hash, m3.Identifier())
	recvPtlcCreate := genAndVerifyRecv(types.PtlcContract, b3Ptlc.Hash, m3.Identifier())
	recvAccelCreate := genAndVerifyRecv(types.AcceleratorContract, b4Accel.Hash, m3.Identifier())
	recvBridgeWrap := genAndVerifyRecv(types.BridgeContract, b5Bridge.Hash, m3.Identifier())
	recvLiqStake := genAndVerifyRecv(types.LiquidityContract, b6Liq.Hash, m3.Identifier())

	m4 := commitMomentum(m3, 1_700_000_030, []*nom.AccountBlock{
		recvSwap, recvHtlcCreate, recvPtlcCreate, recvAccelCreate, recvBridgeWrap, recvLiqStake,
	})

	// -------------------------------------------------------------------------
	// Momentum 5 (h=5): Follow-up cross-party actions!
	//   - Relayer #1: Htlc.Unlock(b2Htlc.Hash, htlcSecret) -> proxy-unlocks 10 ZNN to Bob!
	//   - Relayer #2: Ptlc.ProxyUnlock(b3Ptlc.Hash, bob, bip340Sig) -> proxy-unlocks 5 ZNN to Bob!
	//   - PillarKP #1: Accelerator.VoteByName(b4Accel.Hash, "AccelPillar", VoteYes)
	//   - TokenContract receives Swap's first Token.Mint descendant (ZNN)
	// -------------------------------------------------------------------------
	htlcUnlockData, err := htlc.ABI().PackMethod("Unlock", b2Htlc.Hash, htlcSecret)
	if err != nil {
		t.Fatalf("PackMethod Htlc.Unlock: %v", err)
	}
	bRel1HtlcUnlock := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m4.Identifier(),
		Address: relayer.addr, ToAddress: types.HtlcContract,
		Data: htlcUnlockData, FusedPlasma: 100_000,
	}
	signAB(bRel1HtlcUnlock, relayer)

	ptlcMsg32 := ptlc.UnlockMessageHash(h.params.ChainIdentifier(), ptlc.PointTypeBIP340, b3Ptlc.Hash, bob.addr)
	var auxRand [32]byte
	auxRand[0] = 0x99
	ptlcSig64, err := crypto.SignBIP340(ptlcPriv[:], ptlcMsg32[:], auxRand[:])
	if err != nil {
		t.Fatalf("SignBIP340: %v", err)
	}
	ptlcProxyData, err := ptlc.ABI().PackMethod("ProxyUnlock", b3Ptlc.Hash, bob.addr, ptlcSig64[:])
	if err != nil {
		t.Fatalf("PackMethod Ptlc.ProxyUnlock: %v", err)
	}
	bRel2PtlcProxy := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserSend,
		Height: 2, PreviousHash: bRel1HtlcUnlock.Hash, MomentumAcknowledged: m4.Identifier(),
		Address: relayer.addr, ToAddress: types.PtlcContract,
		Data: ptlcProxyData, FusedPlasma: 100_000,
	}
	signAB(bRel2PtlcProxy, relayer)

	voteData, err := accelerator.ABI().PackMethod("VoteByName", b4Accel.Hash, "AccelPillar", accelerator.VoteYes)
	if err != nil {
		t.Fatalf("PackMethod Accelerator.VoteByName: %v", err)
	}
	bPillarVote := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserSend,
		Height: 1, MomentumAcknowledged: m4.Identifier(),
		Address: pillarKP.addr, ToAddress: types.AcceleratorContract,
		Data: voteData, FusedPlasma: 100_000,
	}
	signAB(bPillarVote, pillarKP)

	recvTokenMintZnn := genAndVerifyRecv(types.TokenContract, recvSwap.DescendantBlocks[0].Hash, m4.Identifier())
	if len(recvTokenMintZnn.DescendantBlocks) != 1 || recvTokenMintZnn.DescendantBlocks[0].Amount != swapZnnAmt {
		t.Fatalf("Token.Mint(Swap ZNN) unexpected descendants: %+v", recvTokenMintZnn.DescendantBlocks)
	}

	m5 := commitMomentum(m4, 1_700_000_040, []*nom.AccountBlock{
		bRel1HtlcUnlock, bRel2PtlcProxy, bPillarVote, recvTokenMintZnn,
	})

	// -------------------------------------------------------------------------
	// Momentum 6 (h=6): Execute ContractReceives for HTLC unlock, PTLC proxy-unlock,
	// Accelerator vote, and Swap's second Token.Mint (QSR)!
	// -------------------------------------------------------------------------
	recvHtlcUnlock := genAndVerifyRecv(types.HtlcContract, bRel1HtlcUnlock.Hash, m5.Identifier())
	if len(recvHtlcUnlock.DescendantBlocks) != 1 || recvHtlcUnlock.DescendantBlocks[0].ToAddress != bob.addr || recvHtlcUnlock.DescendantBlocks[0].Amount != htlcAmt {
		t.Fatalf("Htlc.Unlock payout mismatch: %+v", recvHtlcUnlock.DescendantBlocks)
	}
	recvPtlcUnlock := genAndVerifyRecv(types.PtlcContract, bRel2PtlcProxy.Hash, m5.Identifier())
	if len(recvPtlcUnlock.DescendantBlocks) != 1 || recvPtlcUnlock.DescendantBlocks[0].ToAddress != bob.addr || recvPtlcUnlock.DescendantBlocks[0].Amount != ptlcAmt {
		t.Fatalf("Ptlc.ProxyUnlock payout mismatch: %+v", recvPtlcUnlock.DescendantBlocks)
	}
	recvAccelVote := genAndVerifyRecv(types.AcceleratorContract, bPillarVote.Hash, m5.Identifier())
	recvTokenMintQsr := genAndVerifyRecv(types.TokenContract, recvSwap.DescendantBlocks[1].Hash, m4.Identifier())
	if len(recvTokenMintQsr.DescendantBlocks) != 1 || recvTokenMintQsr.DescendantBlocks[0].Amount != swapQsrAmt {
		t.Fatalf("Token.Mint(Swap QSR) unexpected descendants: %+v", recvTokenMintQsr.DescendantBlocks)
	}

	m6 := commitMomentum(m5, 1_700_000_050, []*nom.AccountBlock{
		recvHtlcUnlock, recvPtlcUnlock, recvAccelVote, recvTokenMintQsr,
	})

	// -------------------------------------------------------------------------
	// Momentum 7 (h=7): Bob receives HTLC (10 ZNN) + PTLC (5 ZNN) payouts!
	// -------------------------------------------------------------------------
	bBob1 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserReceive,
		Height: 1, FromBlockHash: recvHtlcUnlock.DescendantBlocks[0].Hash,
		MomentumAcknowledged: m6.Identifier(), Address: bob.addr, FusedPlasma: 21_000,
	}
	signAB(bBob1, bob)
	bBob2 := &nom.AccountBlock{
		Version: 1, ChainIdentifier: h.params.ChainIdentifier(), BlockType: nom.BlockTypeUserReceive,
		Height: 2, PreviousHash: bBob1.Hash, FromBlockHash: recvPtlcUnlock.DescendantBlocks[0].Hash,
		MomentumAcknowledged: m6.Identifier(), Address: bob.addr, FusedPlasma: 21_000,
	}
	signAB(bBob2, bob)
	m7 := commitMomentum(m6, 1_700_000_060, []*nom.AccountBlock{bBob1, bBob2})

	// -------------------------------------------------------------------------
	// Final End-to-End State Verification Across All 6 Extended Contracts!
	// -------------------------------------------------------------------------
	ms7, rel7 := h.mp.GetFrontierMomentumStore()
	defer rel7()
	mkReadCtx := func(addr types.Address) *AccountVmContext {
		return NewAccountVmContext(AccountVmContextConfig{
			Address:       addr,
			MomentumStore: ms7,
			SporkHeight:   m7.Height,
			Params:        h.params,
			ChainCache:    h.chainCache,
		})
	}

	// 1. Swap: bare keyIdHash[32] zeroed (0, 0), NOT deleted; TokenContract minted 25 ZNN + 75 QSR!
	swapEntry, err := swap.GetSwapEntry(mkReadCtx(types.SwapContract), swapKeyIdHash)
	if err != nil || !swapEntry.Znn.IsZero() || !swapEntry.Qsr.IsZero() {
		t.Fatalf("Swap entry after claim = (%+v, %v), want (0, 0)", swapEntry, err)
	}

	// 2 & 3. HTLC & PTLC: both entries deleted after unlock; Bob holds 10 + 5 = 15 ZNN!
	if _, err := htlc.GetHtlcInfo(mkReadCtx(types.HtlcContract), b2Htlc.Hash); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("Htlc entry should be deleted after Unlock, got %v", err)
	}
	if _, err := ptlc.GetPtlcInfo(mkReadCtx(types.PtlcContract), b3Ptlc.Hash); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("Ptlc entry should be deleted after ProxyUnlock, got %v", err)
	}
	bobZnn, err := ms7.GetAccountStore(bob.addr).GetBalance(types.ZnnTokenStandard)
	wantBobZnn, _ := htlcAmt.Add(ptlcAmt) // 15 ZNN
	if err != nil || bobZnn != wantBobZnn {
		t.Fatalf("Bob ZNN balance after HTLC+PTLC unlock = (%s, %v), want %s", bobZnn, err, wantBobZnn)
	}

	// 4. Accelerator: Project saved + AccelPillar VoteYes persisted!
	accelCtx := mkReadCtx(types.AcceleratorContract)
	proj, err := accelerator.GetProject(accelCtx, b4Accel.Hash)
	if err != nil || proj.Name != "Phase5Proj" || proj.Status != accelerator.StatusVoting {
		t.Fatalf("Accelerator project = (%+v, %v), want Phase5Proj StatusVoting", proj, err)
	}
	vote, err := abi_common.GetPillarVote(accelCtx, b4Accel.Hash, "AccelPillar")
	if err != nil || vote.Vote != accelerator.VoteYes {
		t.Fatalf("Accelerator pillarVote = (%+v, %v), want VoteYes", vote, err)
	}

	// 5. Bridge: WrapRequest stored under 52B complemented ASCII [0x01] + 1 ZNN fee in [0x07]!
	bridgeCtx := mkReadCtx(types.BridgeContract)
	wrapReq, err := bridge.GetWrapTokenRequestById(bridgeCtx, b5Bridge.Hash)
	wantFee := common.FromUint64(100_000_000) // 1% of 100 ZNN = 1 ZNN
	if err != nil || wrapReq.Amount != wrapAmt || wrapReq.Fee != wantFee || wrapReq.ToAddress != "0x3333333333333333333333333333333333333333" {
		t.Fatalf("Bridge WrapTokenRequest = (%+v, %v), want amt=%s fee=%s", wrapReq, err, wrapAmt, wantFee)
	}
	feePair, err := bridge.GetFeeTokenPair(bridgeCtx, types.ZnnTokenStandard)
	if err != nil || feePair.AccumulatedFee != wantFee {
		t.Fatalf("Bridge FeeTokenPair = (%+v, %v), want %s", feePair, err, wantFee)
	}

	// 6. Liquidity: LiquidityStakeEntry saved with 3x linear weight (60 ZNN)!
	liqEntry, err := liquidity.GetLiquidityStakeEntry(mkReadCtx(types.LiquidityContract), alice.addr, b6Liq.Hash)
	wantWeighted := common.FromUint64(6_000_000_000) // 20 ZNN * 3
	if err != nil || liqEntry.Amount != liqStakeAmt || liqEntry.WeightedAmount != wantWeighted {
		t.Fatalf("LiquidityStakeEntry = (%+v, %v), want amt=%s weighted=%s", liqEntry, err, liqStakeAmt, wantWeighted)
	}
}
