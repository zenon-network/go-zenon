package abi_common_test

import (
	"math/big"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
)

// TestEmissionPoolSharesExactOnMultiplesOf100 verifies every named ZNN (50/24/13/13%)
// and QSR (25/25/50%) emission allocation through the exact ProtocolParams methods
// called by Pillar/Sentinel/Liquidity/Stake contracts, against independent big.Int
// expectations, and checks that the epoch-pool shares sum exactly to the emission budget.
func TestEmissionPoolSharesExactOnMultiplesOf100(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	cfg := params.Config()
	big100 := big.NewInt(100)
	bigMoms := new(big.Int).SetUint64(cfg.MomentumsPerEpoch)

	pctOf := func(total common.Uint256, pct uint64) common.Uint256 {
		n := new(big.Int).Mul(total.ToBigInt(), new(big.Int).SetUint64(pct))
		n.Quo(n, big100)
		u, err := common.FromBigInt(n)
		if err != nil {
			t.Fatalf("FromBigInt: %v", err)
		}
		return u
	}
	perMomOf := func(pool common.Uint256) common.Uint256 {
		q := new(big.Int).Quo(pool.ToBigInt(), bigMoms)
		u, err := common.FromBigInt(q)
		if err != nil {
			t.Fatalf("FromBigInt: %v", err)
		}
		return u
	}

	for tick := uint64(0); tick <= 12; tick++ {
		epoch := tick * cfg.RewardTickDurationInEpochs

		znn := params.ZnnRewardForEpoch(epoch)
		wantProdPool := pctOf(znn, 50)
		wantDelegPool := pctOf(znn, 24)
		wantSentZ := pctOf(znn, 13)
		wantLiqZ := pctOf(znn, 13)
		wantDelegMom := perMomOf(wantDelegPool)
		wantProdMom := perMomOf(wantProdPool)

		// Production ProtocolParams contract paths:
		gotDelegMom, gotProdMom := params.PillarRewardPerMomentum(epoch)
		if gotDelegMom != wantDelegMom || gotProdMom != wantProdMom {
			t.Fatalf("epoch %d PillarRewardPerMomentum = (%s, %s), want (%s, %s)",
				epoch, gotDelegMom, gotProdMom, wantDelegMom, wantProdMom)
		}
		gotSentZ, gotSentQ := params.SentinelRewardForEpoch(epoch)
		if gotSentZ != wantSentZ {
			t.Fatalf("epoch %d Sentinel ZNN = %s, want %s", epoch, gotSentZ, wantSentZ)
		}
		gotLiqZ, gotLiqQ := params.LiquidityRewardForEpoch(epoch)
		if gotLiqZ != wantLiqZ {
			t.Fatalf("epoch %d Liquidity ZNN = %s, want %s", epoch, gotLiqZ, wantLiqZ)
		}

		// Cross-check abi_common package wrappers agree with ProtocolParams.
		wDel, wProd := abi_common.PillarRewardPerMomentum(epoch)
		wSentZ, wSentQ := abi_common.SentinelRewardForEpoch(epoch)
		wLiqZ, wLiqQ := abi_common.LiquidityRewardForEpoch(epoch)
		if wDel != gotDelegMom || wProd != gotProdMom || wSentZ != gotSentZ || wSentQ != gotSentQ || wLiqZ != gotLiqZ || wLiqQ != gotLiqQ {
			t.Fatalf("epoch %d abi_common wrappers diverged from ProtocolParams", epoch)
		}

		// Production-only epoch-pool conservation check: reconstructing full-epoch
		// Pillar emissions from PillarRewardPerMomentum plus Sentinel and Liquidity
		// ZNN must never exceed the epoch budget, and rounding loss is bounded by
		// 2*(MomentumsPerEpoch-1) from the two per-momentum floor divisions.
		uMoms := common.FromUint64(cfg.MomentumsPerEpoch)
		gotProdEpoch, ovP := gotProdMom.Mul(uMoms)
		gotDelegEpoch, ovD := gotDelegMom.Mul(uMoms)
		s1, ov1 := gotProdEpoch.Add(gotDelegEpoch)
		s2, ov2 := s1.Add(gotSentZ)
		totalZ, ov3 := s2.Add(gotLiqZ)
		if ovP || ovD || ov1 || ov2 || ov3 || totalZ.Cmp(znn) > 0 {
			t.Fatalf("epoch %d ZNN production emissions %s exceed budget %s", epoch, totalZ, znn)
		}
		dustZ, ufZ := znn.Sub(totalZ)
		maxDust := common.FromUint64(2 * (cfg.MomentumsPerEpoch - 1))
		if ufZ || dustZ.Cmp(maxDust) > 0 {
			t.Fatalf("epoch %d ZNN production rounding dust %s > max %s", epoch, dustZ, maxDust)
		}

		qsr := params.QsrRewardForEpoch(epoch)
		wantSentQ := pctOf(qsr, 25)
		wantLiqQ := pctOf(qsr, 25)
		wantStakeQ := pctOf(qsr, 50)

		if gotSentQ != wantSentQ {
			t.Fatalf("epoch %d Sentinel QSR = %s, want %s", epoch, gotSentQ, wantSentQ)
		}
		if gotLiqQ != wantLiqQ {
			t.Fatalf("epoch %d Liquidity QSR = %s, want %s", epoch, gotLiqQ, wantLiqQ)
		}
		gotStakeQ := params.StakeQsrRewardForEpoch(epoch)
		if gotStakeQ != wantStakeQ {
			t.Fatalf("epoch %d Stake QSR = %s, want %s", epoch, gotStakeQ, wantStakeQ)
		}
		if abi_common.StakeQsrRewardPerEpoch(epoch) != gotStakeQ {
			t.Fatalf("epoch %d abi_common.StakeQsrRewardPerEpoch diverged from ProtocolParams", epoch)
		}

		// Separate epoch-pool conservation check (25% + 25% + 50% == 100%).
		qs1, _ := gotSentQ.Add(gotLiqQ)
		totalQ, qov := qs1.Add(gotStakeQ)
		if qov || totalQ != qsr {
			t.Fatalf("epoch %d QSR pools sum %s != budget %s", epoch, totalQ, qsr)
		}
	}

	// Verify PillarRewardPerMomentum applies share percentage BEFORE dividing by
	// MomentumsPerEpoch (catches order-of-operations mutations that survive on Alphanet):
	//   Znn = 43_100 (multiple of 100), MomentumsPerEpoch = 8640, PillarDelegationZnnSharePct = 24
	//   correct: floor(floor(43_100 * 24 / 100) / 8640) = floor(10_344 / 8640) = 1
	//   wrong  : floor(floor(43_100 / 8640) * 24 / 100) = floor(4 * 24 / 100)  = 0
	orderParams, err := params.With(func(c *common.ProtocolParamsConfig) {
		c.NetworkZnnRewardConfig[0] = common.FromUint64(43_100)
	})
	if err != nil {
		t.Fatalf("custom orderParams: %v", err)
	}
	gotDelOrd, gotProdOrd := orderParams.PillarRewardPerMomentum(0)
	if gotDelOrd != common.FromUint64(1) || gotProdOrd != common.FromUint64(2) {
		t.Fatalf("order-of-ops PillarRewardPerMomentum(0) = (%s, %s), want (1, 2)", gotDelOrd, gotProdOrd)
	}
}
