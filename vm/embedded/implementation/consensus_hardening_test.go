package implementation

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"

	"github.com/zenon-network/go-zenon/chain/nom"
	"github.com/zenon-network/go-zenon/common"
	"github.com/zenon-network/go-zenon/common/types"
	"github.com/zenon-network/go-zenon/consensus/api"
	"github.com/zenon-network/go-zenon/vm/constants"
	"github.com/zenon-network/go-zenon/vm/embedded/definition"
)

func newHardeningTestContext(t *testing.T, enforced bool) *testEpochBoundContext {
	t.Helper()
	ctx := newTestEpochBoundContext(t, time.Unix(1_000, 0))
	ctx.dynPlasmaEnforced = enforced
	return ctx
}

func seedActiveBridge(t *testing.T, ctx *testEpochBoundContext) {
	t.Helper()
	guardians := make([]types.Address, constants.MinGuardians)
	for i := range guardians {
		guardians[i] = termsTestAddress(byte(100 + i))
	}
	common.FailIfErr(t, (&definition.BridgeInfoVariable{
		Administrator:              termsTestAddress(99),
		CompressedTssECDSAPubKey:   validCompressedPubKey,
		DecompressedTssECDSAPubKey: base64.StdEncoding.EncodeToString(make([]byte, constants.DecompressedECDSAPubKeyLength)),
		Halted:                     false,
		UnhaltedAt:                 0,
		UnhaltDurationInMomentums:  0,
	}).Save(ctx.Storage()))
	common.FailIfErr(t, (&definition.SecurityInfoVariable{
		Guardians: guardians,
	}).Save(ctx.Storage()))
	common.FailIfErr(t, (&definition.OrchestratorInfo{
		WindowSize:              1,
		KeyGenThreshold:         1,
		ConfirmationsToFinality: 1,
		EstimatedMomentumTime:   1,
	}).Save(ctx.Storage()))
	common.FailIfErr(t, ctx.SetBalance(types.ZnnTokenStandard, big.NewInt(1_000_000)))
	common.FailIfErr(t, ctx.SetBalance(types.QsrTokenStandard, big.NewInt(1_000_000)))
}

// #151: RemoveTokenPair rejects ZeroTokenStandard in ReceiveBlock once
// consensus hardening is enforced.
func TestConsensusHardening_BridgeRemoveTokenPairZeroZTS(t *testing.T) {
	admin := termsTestAddress(11)
	method := &RemoveTokenPairMethod{MethodName: definition.RemoveTokenPairMethodName}

	makeCtx := func(enforced bool) *testEpochBoundContext {
		ctx := newHardeningTestContext(t, enforced)
		common.FailIfErr(t, (&definition.BridgeInfoVariable{Administrator: admin}).Save(ctx.Storage()))
		return ctx
	}
	makeSend := func() *nom.AccountBlock {
		return &nom.AccountBlock{
			Address:       admin,
			ToAddress:     types.BridgeContract,
			TokenStandard: types.ZnnTokenStandard,
			Amount:        big.NewInt(0),
			Data: definition.ABIBridge.PackMethodPanic(
				definition.RemoveTokenPairMethodName,
				uint32(1),
				uint32(1),
				types.ZeroTokenStandard,
				"0x1111111111111111111111111111111111111111",
			),
		}
	}

	// Pre-spork: ZeroTokenStandard passes parameter validation and reaches network lookup.
	_, err := method.ReceiveBlock(makeCtx(false), makeSend())
	common.ExpectError(t, err, constants.ErrUnknownNetwork)

	// Post-spork: ZeroTokenStandard is rejected immediately with ErrForbiddenParam.
	_, err = method.ReceiveBlock(makeCtx(true), makeSend())
	common.ExpectError(t, err, constants.ErrForbiddenParam)
}

// #156: UpdateWrapRequest and UnwrapToken enforce CheckSignatureStringLength
// in ReceiveBlock once consensus hardening is enforced.
func TestConsensusHardening_BridgeReceiveSignatureStringLength(t *testing.T) {
	// 88 valid base64 chars followed by trailing whitespace: valid base64 of 65
	// bytes in Go's StdEncoding (which ignores \r/\n) or >88 chars overall.
	sigBytes := make([]byte, 65)
	longSig := base64.StdEncoding.EncodeToString(sigBytes) + strings.Repeat("\n", 8)

	updateMethod := &UpdateWrapRequestMethod{MethodName: definition.UpdateWrapRequestMethodName}
	updateSend := func() *nom.AccountBlock {
		return &nom.AccountBlock{
			Address:       termsTestAddress(12),
			ToAddress:     types.BridgeContract,
			TokenStandard: types.ZnnTokenStandard,
			Amount:        big.NewInt(0),
			Data: definition.ABIBridge.PackMethodPanic(
				definition.UpdateWrapRequestMethodName,
				types.HexToHashPanic("01aab631b44daf47f68810a416bea4ed3695e89c0ab9668a0ab8acb834dfb900"),
				longSig,
			),
		}
	}

	// Pre-spork: proceeds past length check into storage lookup (ErrDataNonExistent).
	ctxPreUpdate := newHardeningTestContext(t, false)
	seedActiveBridge(t, ctxPreUpdate)
	_, err := updateMethod.ReceiveBlock(ctxPreUpdate, updateSend())
	common.ExpectError(t, err, constants.ErrDataNonExistent)

	// Post-spork: rejected immediately with ErrInvalidECDSASignature.
	_, err = updateMethod.ReceiveBlock(newHardeningTestContext(t, true), updateSend())
	common.ExpectError(t, err, constants.ErrInvalidECDSASignature)

	unwrapMethod := &UnwrapTokenMethod{MethodName: definition.UnwrapTokenMethodName}
	unwrapSend := func() *nom.AccountBlock {
		return &nom.AccountBlock{
			Address:       termsTestAddress(12),
			ToAddress:     types.BridgeContract,
			TokenStandard: types.ZnnTokenStandard,
			Amount:        big.NewInt(0),
			Data: definition.ABIBridge.PackMethodPanic(
				definition.UnwrapTokenMethodName,
				uint32(1),
				uint32(1),
				types.HexToHashPanic("02aab631b44daf47f68810a416bea4ed3695e89c0ab9668a0ab8acb834dfb900"),
				uint32(0),
				termsTestAddress(13),
				"0x1111111111111111111111111111111111111111",
				big.NewInt(100),
				longSig,
			),
		}
	}

	// Pre-spork: proceeds past length check into network lookup (ErrUnknownNetwork).
	ctxPre := newHardeningTestContext(t, false)
	seedActiveBridge(t, ctxPre)
	_, err = unwrapMethod.ReceiveBlock(ctxPre, unwrapSend())
	common.ExpectError(t, err, constants.ErrUnknownNetwork)

	// Post-spork: rejected immediately with ErrInvalidECDSASignature.
	_, err = unwrapMethod.ReceiveBlock(newHardeningTestContext(t, true), unwrapSend())
	common.ExpectError(t, err, constants.ErrInvalidECDSASignature)
}

// #154 & #155: Redeem enforces exact (TokenStandard && TokenAddress) pair
// matching, Redeemable == true, safe height-delta comparison, and pays
// request.TokenStandard once consensus hardening is enforced.
func TestConsensusHardening_BridgeRedeemChecks(t *testing.T) {
	recipient := termsTestAddress(20)
	ztsA := types.ZnnTokenStandard
	ztsB := types.QsrTokenStandard
	addrX := "0x1111111111111111111111111111111111111111"
	txHash := types.HexToHashPanic("11aab631b44daf47f68810a416bea4ed3695e89c0ab9668a0ab8acb834dfb900")
	method := &RedeemMethod{MethodName: definition.RedeemUnwrapMethodName}

	makeSend := func() *nom.AccountBlock {
		return &nom.AccountBlock{
			Address:       recipient,
			ToAddress:     types.BridgeContract,
			TokenStandard: types.ZnnTokenStandard,
			Amount:        big.NewInt(0),
			Data:          definition.ABIBridge.PackMethodPanic(definition.RedeemUnwrapMethodName, txHash, uint32(0)),
		}
	}

	saveNet := func(ctx *testEpochBoundContext, pair definition.TokenPair) {
		if pair.MinAmount == nil {
			pair.MinAmount = big.NewInt(0)
		}
		nv, err := definition.EncodeNetworkInfo(&definition.NetworkInfo{
			NetworkClass: 1,
			Id:           1,
			Name:         "eth",
			TokenPairs:   []definition.TokenPair{pair},
		})
		common.FailIfErr(t, err)
		common.FailIfErr(t, nv.Save(ctx.Storage()))
	}

	t.Run("redeemable_flag", func(t *testing.T) {
		for _, enforced := range []bool{false, true} {
			ctx := newHardeningTestContext(t, enforced)
			ctx.momentum.Height = 20
			seedActiveBridge(t, ctx)
			saveNet(ctx, definition.TokenPair{
				TokenStandard: ztsA,
				TokenAddress:  addrX,
				Bridgeable:    true,
				Redeemable:    false,
				Owned:         false,
				RedeemDelay:   5,
			})
			common.FailIfErr(t, (&definition.UnwrapTokenRequest{
				RegistrationMomentumHeight: 10,
				NetworkClass:               1,
				ChainId:                    1,
				TransactionHash:            txHash,
				LogIndex:                   0,
				ToAddress:                  recipient,
				TokenAddress:               addrX,
				TokenStandard:              ztsA,
				Amount:                     big.NewInt(500),
				Signature:                  base64.StdEncoding.EncodeToString(make([]byte, 65)),
			}).Save(ctx.Storage()))

			blocks, err := method.ReceiveBlock(ctx, makeSend())
			if !enforced {
				common.FailIfErr(t, err)
				if len(blocks) != 1 || blocks[0].TokenStandard != ztsA {
					t.Fatalf("pre-spork expected payout in %v, got %+v", ztsA, blocks)
				}
			} else {
				common.ExpectError(t, err, constants.ErrTokenNotRedeemable)
			}
		}
	})

	t.Run("exact_pair_match_and_payout_zts", func(t *testing.T) {
		for _, enforced := range []bool{false, true} {
			ctx := newHardeningTestContext(t, enforced)
			ctx.momentum.Height = 20
			seedActiveBridge(t, ctx)
			saveNet(ctx, definition.TokenPair{
				TokenStandard: ztsA,
				TokenAddress:  addrX,
				Bridgeable:    true,
				Redeemable:    true,
				Owned:         false,
				RedeemDelay:   5,
			})
			// Request specifies ztsB with addrX (mismatched ZTS vs current pair).
			common.FailIfErr(t, (&definition.UnwrapTokenRequest{
				RegistrationMomentumHeight: 10,
				NetworkClass:               1,
				ChainId:                    1,
				TransactionHash:            txHash,
				LogIndex:                   0,
				ToAddress:                  recipient,
				TokenAddress:               addrX,
				TokenStandard:              ztsB,
				Amount:                     big.NewInt(500),
				Signature:                  base64.StdEncoding.EncodeToString(make([]byte, 65)),
			}).Save(ctx.Storage()))

			blocks, err := method.ReceiveBlock(ctx, makeSend())
			if !enforced {
				common.FailIfErr(t, err)
				if len(blocks) != 1 || blocks[0].TokenStandard != ztsA {
					t.Fatalf("pre-spork expected || match paying pair.TokenStandard %v, got %+v", ztsA, blocks)
				}
			} else {
				common.ExpectError(t, err, constants.ErrTokenNotFound)
			}
		}
	})

	t.Run("height_underflow_guard", func(t *testing.T) {
		for _, enforced := range []bool{false, true} {
			ctx := newHardeningTestContext(t, enforced)
			ctx.momentum.Height = 5 // < RegistrationMomentumHeight (10), > UnhaltedAt+0 (0)
			seedActiveBridge(t, ctx)
			saveNet(ctx, definition.TokenPair{
				TokenStandard: ztsA,
				TokenAddress:  addrX,
				Bridgeable:    true,
				Redeemable:    true,
				Owned:         false,
				RedeemDelay:   5,
			})
			common.FailIfErr(t, (&definition.UnwrapTokenRequest{
				RegistrationMomentumHeight: 10,
				NetworkClass:               1,
				ChainId:                    1,
				TransactionHash:            txHash,
				LogIndex:                   0,
				ToAddress:                  recipient,
				TokenAddress:               addrX,
				TokenStandard:              ztsA,
				Amount:                     big.NewInt(500),
				Signature:                  base64.StdEncoding.EncodeToString(make([]byte, 65)),
			}).Save(ctx.Storage()))

			_, err := method.ReceiveBlock(ctx, makeSend())
			if !enforced {
				common.FailIfErr(t, err)
			} else {
				common.ExpectError(t, err, constants.ErrInvalidRedeemPeriod)
			}
		}
	})
	t.Run("owned_mint_payout", func(t *testing.T) {
		ctx := newHardeningTestContext(t, true)
		ctx.momentum.Height = 20
		seedActiveBridge(t, ctx)
		saveNet(ctx, definition.TokenPair{
			TokenStandard: ztsA,
			TokenAddress:  addrX,
			Bridgeable:    true,
			Redeemable:    true,
			Owned:         true,
			RedeemDelay:   5,
		})
		common.FailIfErr(t, (&definition.UnwrapTokenRequest{
			RegistrationMomentumHeight: 10,
			NetworkClass:               1,
			ChainId:                    1,
			TransactionHash:            txHash,
			LogIndex:                   0,
			ToAddress:                  recipient,
			TokenAddress:               addrX,
			TokenStandard:              ztsA,
			Amount:                     big.NewInt(500),
			Signature:                  base64.StdEncoding.EncodeToString(make([]byte, 65)),
		}).Save(ctx.Storage()))

		blocks, err := method.ReceiveBlock(ctx, makeSend())
		common.FailIfErr(t, err)
		if len(blocks) != 1 || blocks[0].ToAddress != types.TokenContract || blocks[0].TokenStandard != ztsA {
			t.Fatalf("post-spork owned Redeem expected mint block to TokenContract for %v, got %+v", ztsA, blocks)
		}
	})
}

// #160: Token.Burn, Plasma.CancelFuse, DepositQsr, and addReward check
// supply/balance underflow and uint256 overflow once consensus hardening is enforced.
func TestConsensusHardening_SupplyUnderflowAndUint256Overflow(t *testing.T) {
	owner := termsTestAddress(30)
	mod256 := new(big.Int).Lsh(big.NewInt(1), 256)
	maxUint256 := new(big.Int).Sub(mod256, big.NewInt(1))

	t.Run("token_burn_underflow", func(t *testing.T) {
		zts := types.ZnnTokenStandard
		method := &BurnMethod{MethodName: definition.BurnMethodName}
		for _, enforced := range []bool{false, true} {
			ctx := newHardeningTestContext(t, enforced)
			common.FailIfErr(t, (&definition.TokenInfo{
				TokenName:     "Test",
				TokenSymbol:   "TST",
				TokenDomain:   "example.com",
				TotalSupply:   big.NewInt(50),
				MaxSupply:     big.NewInt(100),
				Decimals:      8,
				IsMintable:    false,
				IsBurnable:    true,
				IsUtility:     false,
				Owner:         owner,
				TokenStandard: zts,
			}).Save(ctx.Storage()))

			send := &nom.AccountBlock{
				Address:       owner,
				ToAddress:     types.TokenContract,
				TokenStandard: zts,
				Amount:        big.NewInt(60), // > TotalSupply (50)
				Data:          definition.ABIToken.PackMethodPanic(definition.BurnMethodName),
			}
			_, err := method.ReceiveBlock(ctx, send)
			if !enforced {
				common.FailIfErr(t, err)
				info, getErr := definition.GetTokenInfo(ctx.Storage(), zts)
				common.FailIfErr(t, getErr)
				wantWrapped := new(big.Int).Sub(mod256, big.NewInt(10))
				if info.TotalSupply.Cmp(wantWrapped) != 0 {
					t.Fatalf("pre-spork TotalSupply = %v, want 2^256-10 (%v)", info.TotalSupply, wantWrapped)
				}
			} else {
				common.ExpectError(t, err, constants.ErrTokenInvalidAmount)
			}
		}
	})

	t.Run("plasma_cancel_fuse_underflow", func(t *testing.T) {
		beneficiary := termsTestAddress(31)
		entryID := types.HexToHashPanic("21aab631b44daf47f68810a416bea4ed3695e89c0ab9668a0ab8acb834dfb900")
		method := &CancelFuseMethod{MethodName: definition.CancelFuseMethodName}
		for _, enforced := range []bool{false, true} {
			ctx := newHardeningTestContext(t, enforced)
			ctx.momentum.Height = 100
			common.FailIfErr(t, (&definition.FusionInfo{
				Owner:            owner,
				Id:               entryID,
				Amount:           big.NewInt(100),
				ExpirationHeight: 10,
				Beneficiary:      beneficiary,
			}).Save(ctx.Storage()))
			common.FailIfErr(t, (&definition.FusedAmount{
				Beneficiary: beneficiary,
				Amount:      big.NewInt(50), // < FusionInfo.Amount (100)
			}).Save(ctx.Storage()))

			send := &nom.AccountBlock{
				Address:       owner,
				ToAddress:     types.PlasmaContract,
				TokenStandard: types.ZnnTokenStandard,
				Amount:        big.NewInt(0),
				Data:          definition.ABIPlasma.PackMethodPanic(definition.CancelFuseMethodName, entryID),
			}
			_, err := method.ReceiveBlock(ctx, send)
			if !enforced {
				common.FailIfErr(t, err)
				fused, getErr := definition.GetFusedAmount(ctx.Storage(), beneficiary)
				common.FailIfErr(t, getErr)
				wantWrapped := new(big.Int).Sub(mod256, big.NewInt(50))
				if fused.Amount.Cmp(wantWrapped) != 0 {
					t.Fatalf("pre-spork FusedAmount = %v, want 2^256-50 (%v)", fused.Amount, wantWrapped)
				}
			} else {
				common.ExpectError(t, err, constants.ErrInsufficientBalance)
			}
		}
	})

	t.Run("deposit_qsr_and_add_reward_uint256_overflow", func(t *testing.T) {
		depositMethod := &DepositQsrMethod{MethodName: definition.DepositQsrMethodName}
		for _, enforced := range []bool{false, true} {
			ctx := newHardeningTestContext(t, enforced)
			common.FailIfErr(t, (&definition.QsrDeposit{
				Address: &owner,
				Qsr:     new(big.Int).Set(maxUint256),
			}).Save(ctx.Storage()))

			send := &nom.AccountBlock{
				Address:       owner,
				ToAddress:     types.SentinelContract,
				TokenStandard: types.QsrTokenStandard,
				Amount:        big.NewInt(1),
				Data:          definition.ABISentinel.PackMethodPanic(definition.DepositQsrMethodName),
			}
			_, err := depositMethod.ReceiveBlock(ctx, send)
			if !enforced {
				common.FailIfErr(t, err)
				dep, getErr := definition.GetQsrDeposit(ctx.Storage(), &owner)
				common.FailIfErr(t, getErr)
				if dep.Qsr.Sign() != 0 {
					t.Fatalf("pre-spork QsrDeposit wrapped = %v, want 0", dep.Qsr)
				}
			} else {
				common.ExpectError(t, err, constants.ErrInvalidTokenOrAmount)
			}

			// Deposit ZNN overflow
			common.FailIfErr(t, (&definition.RewardDeposit{
				Address: &owner,
				Znn:     new(big.Int).Set(maxUint256),
				Qsr:     big.NewInt(0),
			}).Save(ctx.Storage()))
			err = addReward(ctx, 1, definition.RewardDeposit{
				Address: &owner,
				Znn:     big.NewInt(1),
				Qsr:     big.NewInt(0),
			})
			if !enforced {
				common.FailIfErr(t, err)
				dep, getErr := definition.GetRewardDeposit(ctx.Storage(), &owner)
				common.FailIfErr(t, getErr)
				if dep.Znn.Sign() != 0 {
					t.Fatalf("pre-spork RewardDeposit.Znn wrapped = %v, want 0", dep.Znn)
				}
			} else {
				common.ExpectError(t, err, constants.ErrInvalidTokenOrAmount)
			}

			// History-only QSR overflow (RewardDeposit stays in range, RewardDepositHistory overflows)
			histAddr := termsTestAddress(32)
			common.FailIfErr(t, (&definition.RewardDeposit{
				Address: &histAddr,
				Znn:     big.NewInt(0),
				Qsr:     big.NewInt(0),
			}).Save(ctx.Storage()))
			common.FailIfErr(t, (&definition.RewardDepositHistory{
				Address: &histAddr,
				Epoch:   2,
				Znn:     big.NewInt(0),
				Qsr:     new(big.Int).Set(maxUint256),
			}).Save(ctx.Storage()))
			err = addReward(ctx, 2, definition.RewardDeposit{
				Address: &histAddr,
				Znn:     big.NewInt(0),
				Qsr:     big.NewInt(1),
			})
			if !enforced {
				common.FailIfErr(t, err)
			} else {
				common.ExpectError(t, err, constants.ErrInvalidTokenOrAmount)
				// Ensure RewardDeposit was not mutated before history overflow check failed.
				dep, getErr := definition.GetRewardDeposit(ctx.Storage(), &histAddr)
				common.FailIfErr(t, getErr)
				if dep.Qsr.Sign() != 0 {
					t.Fatalf("post-spork RewardDeposit.Qsr mutated on history overflow: got %v, want 0", dep.Qsr)
				}
			}
		}
	})
}

// #161: RegisterLegacy rejects PillarCount == 0 with ErrNotEnoughSlots once
// consensus hardening is enforced, instead of wrapping uint8(0)-1 to 255.
func TestConsensusHardening_RegisterLegacyZeroPillarCount(t *testing.T) {
	caller := termsTestAddress(40)
	producer := termsTestAddress(41)
	rewardAddr := termsTestAddress(42)

	privKey, err := btcec.NewPrivateKey()
	common.FailIfErr(t, err)
	pubUncompressed := privKey.PubKey().SerializeUncompressed()
	pubB64 := base64.StdEncoding.EncodeToString(pubUncompressed)
	sigB64, err := SignLegacyPillarMessage(caller, privKey.Serialize(), pubB64)
	common.FailIfErr(t, err)
	keyIDHash := PubKeyToKeyIdHash(pubUncompressed)

	method := &LegacyRegisterMethod{MethodName: definition.LegacyRegisterMethodName}
	makeSend := func() *nom.AccountBlock {
		return &nom.AccountBlock{
			Address:       caller,
			ToAddress:     types.PillarContract,
			TokenStandard: types.ZnnTokenStandard,
			Amount:        new(big.Int).Set(constants.PillarStakeAmount),
			Data: definition.ABIPillars.PackMethodPanic(
				definition.LegacyRegisterMethodName,
				"legacyzero",
				producer,
				rewardAddr,
				uint8(0),
				uint8(0),
				pubB64,
				sigB64,
			),
		}
	}

	for _, enforced := range []bool{false, true} {
		ctx := newHardeningTestContext(t, enforced)
		common.FailIfErr(t, (&definition.LegacyPillarEntry{
			KeyIdHash:   keyIDHash,
			PillarCount: 0,
		}).Save(ctx.Storage()))
		common.FailIfErr(t, (&definition.QsrDeposit{
			Address: &caller,
			Qsr:     new(big.Int).Set(constants.PillarQsrStakeBaseAmount),
		}).Save(ctx.Storage()))

		_, err := method.ReceiveBlock(ctx, makeSend())
		if !enforced {
			common.FailIfErr(t, err)
			updated, getErr := definition.GetLegacyPillarEntry(ctx.Storage(), keyIDHash)
			common.FailIfErr(t, getErr)
			if updated.PillarCount != 255 {
				t.Fatalf("pre-spork expected uint8 underflow to 255, got %d", updated.PillarCount)
			}
		} else {
			common.ExpectError(t, err, constants.ErrNotEnoughSlots)
		}
	}
}

// #162: TimeChallenge guards uint64 overflow on ChallengeStartHeight + delay
// and frontier.Height <= ChallengeStartHeight once consensus hardening is enforced.
func TestConsensusHardening_TimeChallengeOverflowGuard(t *testing.T) {
	paramsHash := types.HexToHashPanic("31aab631b44daf47f68810a416bea4ed3695e89c0ab9668a0ab8acb834dfb900")

	for _, enforced := range []bool{false, true} {
		ctx := newHardeningTestContext(t, enforced)
		ctx.momentum.Height = 10
		common.FailIfErr(t, (&definition.TimeChallengeInfo{
			MethodName:           "SetTokenPair",
			ParamsHash:           paramsHash,
			ChallengeStartHeight: math.MaxUint64 - 2, // + 5 wraps to 2 < 10 in uint64
		}).Save(ctx.Storage()))

		_, err := TimeChallenge(ctx, "SetTokenPair", paramsHash.Bytes(), 5)
		if !enforced {
			common.FailIfErr(t, err)
		} else {
			common.ExpectError(t, err, constants.ErrTimeChallengeNotDue)
		}
	}
}

// #163: BIP-340 challenge commitments >= secp256k1.N are rejected pre-spork
// (matching btcec/v2) and reduced mod N post-spork per BIP-340 Step 5.
func TestConsensusHardening_PtlcBIP340ChallengeModN(t *testing.T) {
	var d btcec.ModNScalar
	d.SetInt(3)
	var P btcec.JacobianPoint
	btcec.ScalarBaseMultNonConst(&d, &P)
	P.ToAffine()
	if P.Y.IsOdd() {
		d.Negate()
		btcec.ScalarBaseMultNonConst(&d, &P)
		P.ToAffine()
	}
	pk := btcec.NewPublicKey(&P.X, &P.Y)

	var k btcec.ModNScalar
	k.SetInt(7)
	var R btcec.JacobianPoint
	btcec.ScalarBaseMultNonConst(&k, &R)
	R.ToAffine()
	if R.Y.IsOdd() {
		k.Negate()
		btcec.ScalarBaseMultNonConst(&k, &R)
		R.ToAffine()
	}

	// commitment = secp256k1.N + 1 => commitment >= N, and commitment mod N == 1.
	nPlusOneBytes, err := hex.DecodeString("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364142")
	common.FailIfErr(t, err)
	var commitment [32]byte
	copy(commitment[:], nPlusOneBytes)

	var e btcec.ModNScalar
	overflow := e.SetBytes(&commitment)
	if overflow == 0 {
		t.Fatalf("expected commitment = N + 1 to set overflow")
	}

	// s = k + e*d (mod N)
	var s btcec.ModNScalar
	s.Mul2(&e, &d).Add(&k)

	var sig [64]byte
	R.X.PutBytesUnchecked(sig[0:32])
	s.PutBytesUnchecked(sig[32:64])

	// Pre-spork: rejected because commitment >= N.
	err = verifyBIP340WithChallenge(pk, sig[:], commitment, false)
	common.ExpectError(t, err, constants.ErrInvalidPointSignature)

	// Post-spork: accepted via e = commitment mod N.
	err = verifyBIP340WithChallenge(pk, sig[:], commitment, true)
	common.FailIfErr(t, err)

	// Official BIP-340 vector #0 also verifies identically under both modes.
	vecPK, _ := hex.DecodeString("F9308A019258C31049344F85F89D5229B531C845836F99B08601F113BCE036F9")
	vecMsg, _ := hex.DecodeString("0000000000000000000000000000000000000000000000000000000000000000")
	vecSig, _ := hex.DecodeString("E907831F80848D1069A5371B402410364BDF1C5F8307B0084C55F1CE2DCA821525F66A4A85EA8B71E482A74F382D2CE5EBEEE8FDB2172F477DF4900D310536C0")
	if _, parseErr := schnorr.ParsePubKey(vecPK); parseErr != nil {
		t.Fatal(parseErr)
	}
	common.FailIfErr(t, verifyBIP340SignatureWithMode(vecMsg, vecPK, vecSig, false))
	common.FailIfErr(t, verifyBIP340SignatureWithMode(vecMsg, vecPK, vecSig, true))

	// Error precedence: signature with r >= p + invalid pubkey must return
	// ErrInvalidPointSignature in both legacy and strict modes (matching go-zenon-v1).
	badSigRGeP, _ := hex.DecodeString("FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEFFFFFC2F69E89B4C5564D00349106B8497785DD7D1D713A8AE82B32FA79D5F7FC407D39B")
	badPubKey, _ := hex.DecodeString("EEFDEA4CDB677750A420FEE807EACF21EB9898AE79B9768766E4FAA04A2D4A34")
	common.ExpectError(t, verifyBIP340SignatureWithMode(vecMsg, badPubKey, badSigRGeP, false), constants.ErrInvalidPointSignature)
	common.ExpectError(t, verifyBIP340SignatureWithMode(vecMsg, badPubKey, badSigRGeP, true), constants.ErrInvalidPointSignature)
}

// #165: Nil EpochStats returns clean error post-spork (and panics cleanly pre-spork
// matching v0.0.10.x / go-zenon-v1), and missing or nil PillarDelegationDetail
// refunds toGive to RewardWithdrawAddress once consensus hardening is enforced.
func TestConsensusHardening_PillarMissingDelegationDetailAndNilEpochStats(t *testing.T) {
	t.Run("nil_epoch_stats_pre_and_post_spork", func(t *testing.T) {
		ctxPost := newHardeningTestContext(t, true)
		ctxPost.epochStats = map[uint64]*api.EpochStats{1: nil}
		rewards, err := computePillarsRewardForEpoch(ctxPost, 1)
		if err == nil || len(rewards) != 0 {
			t.Fatalf("post-spork expected error and empty rewards for nil epochStats, got rewards=%+v err=%v", rewards, err)
		}

		ctxPre := newHardeningTestContext(t, false)
		ctxPre.epochStats = map[uint64]*api.EpochStats{1: nil}
		panicked := false
		func() {
			defer func() {
				if recover() != nil {
					panicked = true
				}
			}()
			_, _ = computePillarsRewardForEpoch(ctxPre, 1)
		}()
		if !panicked {
			t.Fatal("pre-spork expected DealWithErr panic on nil epochStats matching v0.0.10.x")
		}
	})

	t.Run("missing_and_nil_delegation_detail_refunds_post_spork", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			delegations map[string]*types.PillarDelegationDetail
		}{
			{"missing_key", map[string]*types.PillarDelegationDetail{}},
			{"nil_entry", map[string]*types.PillarDelegationDetail{termsPillarName: nil}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, enforced := range []bool{false, true} {
					h := newTermsHarness(t, false, 100, 100, 1)
					h.ctx.dynPlasmaEnforced = enforced
					h.ctx.pillarDelegations[1] = tc.delegations

					common.FailIfErr(t, computeDetailedPillarReward(h.ctx, 1))
					dep, err := definition.GetRewardDeposit(h.ctx.Storage(), &termsRewardAddr)
					common.FailIfErr(t, err)
					hist, histErr := definition.GetRewardDepositHistory(h.ctx.Storage(), 1, &termsRewardAddr)
					common.FailIfErr(t, histErr)
					if !enforced {
						if dep.Znn.Sign() != 0 || dep.Qsr.Sign() != 0 || hist.Znn.Sign() != 0 || hist.Qsr.Sign() != 0 {
							t.Fatalf("pre-spork expected 0 reward when detail is %s, got dep=(%v,%v) hist=(%v,%v)",
								tc.name, dep.Znn, dep.Qsr, hist.Znn, hist.Qsr)
						}
						// Verify the underlying 64-byte zero ABI records were actually written
						// (not merely synthesized by GetRewardDeposit/GetRewardDepositHistory),
						// since record presence affects ChangesHash parity.
						zeroRec := make([]byte, 64)
						depKey := append([]byte{128}, termsRewardAddr.Bytes()...)
						depRaw, rawErr := h.ctx.Storage().Get(depKey)
						common.FailIfErr(t, rawErr)
						if !bytes.Equal(depRaw, zeroRec) {
							t.Fatalf("pre-spork (%s) expected 64 zero bytes written for RewardDeposit, got len=%d (%x)", tc.name, len(depRaw), depRaw)
						}
						var epBuf [8]byte
						binary.LittleEndian.PutUint64(epBuf[:], 1)
						histKey := common.JoinBytes([]byte{132}, termsRewardAddr.Bytes(), epBuf[:])
						histRaw, rawHistErr := h.ctx.Storage().Get(histKey)
						common.FailIfErr(t, rawHistErr)
						if !bytes.Equal(histRaw, zeroRec) {
							t.Fatalf("pre-spork (%s) expected 64 zero bytes written for RewardDepositHistory, got len=%d (%x)", tc.name, len(histRaw), histRaw)
						}
					} else {
						// BlockReward (833333330) + DelegationReward (400000000) = 1233333330
						wantTotal := big.NewInt(1233333330)
						if dep.Znn.Cmp(wantTotal) != 0 || hist.Znn.Cmp(wantTotal) != 0 {
							t.Fatalf("post-spork (%s) expected exact %v in deposit (%v) and history (%v)", tc.name, wantTotal, dep.Znn, hist.Znn)
						}
					}
				}
			})
		}
	})
}
