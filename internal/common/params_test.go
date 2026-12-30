package common

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"testing"
)

func mustHex32(t *testing.T, s string) [32]byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		t.Fatalf("bad hex32 %q: %v", s, err)
	}
	var out [32]byte
	copy(out[:], b)
	return out
}

func mustHex20(t *testing.T, s string) [20]byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 20 {
		t.Fatalf("bad hex20 %q: %v", s, err)
	}
	var out [20]byte
	copy(out[:], b)
	return out
}

func TestAlphanetParamsExactSpecValues(t *testing.T) {
	t.Parallel()

	p := AlphanetParams()
	cfg := p.Config()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("AlphanetParams().Validate() failed: %v", err)
	}

	// Chain & identity constants (spec/03 §2.3, spec/04 §3.3).
	if cfg.ChainIdentifier != 1 {
		t.Fatalf("ChainIdentifier = %d, want 1", cfg.ChainIdentifier)
	}
	if cfg.AlphanetGenesisHash != mustHex32(t, "9e204601d1b7b1427fe12bc82622e610d8a6ad43c40abf020eb66e538bb8eeb0") {
		t.Fatalf("AlphanetGenesisHash mismatch")
	}
	if cfg.CommunitySporkAddress != mustHex20(t, "0018e109460781443adae5f0d6a06137d3820b07") ||
		p.CommunitySporkAddress() != cfg.CommunitySporkAddress {
		t.Fatalf("CommunitySporkAddress mismatch")
	}
	if cfg.InitialBridgeAdministrator != mustHex20(t, "00cac5ba091aa6f9c0df54d37d7e998025753932") {
		t.Fatalf("InitialBridgeAdministrator mismatch")
	}

	// All 8 implemented spork IDs (spec/05 §1.1).
	wantSporks := []struct {
		name string
		hex  string
	}{
		{"AcceleratorSpork", "6d2b1e6cb4025f2f45533f0fe22e9b7ce2014d91cc960471045fa64eee5a6ba3"},
		{"HtlcSpork", "ceb7e3808ef17ea910adda2f3ab547be4cdfb54de8400ce3683258d06be1354b"},
		{"PtlcSpork", "e59f1e97f1096a18c2bc8421345b2633b11b839adb153e96dc65034c95f83f8d"},
		{"BridgeAndLiquiditySpork", "ddd43466769461c5b5d109c639da0f50a7eeb96ad6e7274b1928a35c431d7b1b"},
		{"Libp2pSpork", "0000000000000000000000000000000000000000000000000000000000000001"},
		{"DynamicPlasmaSpork", "0000000000000000000000000000000000000000000000000000000000000002"},
		{"EmbeddedRefundSpork", "0000000000000000000000000000000000000000000000000000000000000004"},
		{"EpochRewardTermsSpork", "0000000000000000000000000000000000000000000000000000000000000007"},
	}
	sporks := p.ImplementedSporks()
	for i, w := range wantSporks {
		id := mustHex32(t, w.hex)
		if sporks[i].Name != w.name || sporks[i].ID != id {
			t.Fatalf("spork[%d] = (%q, %x), want (%q, %x)", i, sporks[i].Name, sporks[i].ID, w.name, id)
		}
		if !p.IsSporkImplemented(id) {
			t.Fatalf("IsSporkImplemented(%s) = false", w.name)
		}
	}
	if p.IsSporkImplemented([32]byte{31: 0xff}) {
		t.Fatalf("unknown spork reported as implemented")
	}

	// Height gates (spec/05 §1.3).
	if p.IsReceiverMismatchEnforced(10_109_239) {
		t.Fatalf("receiver mismatch should be tolerated at 10,109,239 on mainnet")
	}
	if !p.IsReceiverMismatchEnforced(10_109_240) {
		t.Fatalf("receiver mismatch must be enforced at 10,109,240 on mainnet")
	}
	if p.AreContractReceiveRulesEnforced(14_567_886) {
		t.Fatalf("contractReceiveRules should be false at 14,567,886")
	}
	if !p.AreContractReceiveRulesEnforced(14_567_887) {
		t.Fatalf("contractReceiveRules must be true at 14,567,887")
	}

	// CommunitySporkAddress half-open windows [10,109,240, 13,243,712) and [14,567,887, 19,791,986).
	windowChecks := []struct {
		height uint64
		want   bool
	}{
		{0, false},
		{10_109_239, false},
		{10_109_240, true},
		{13_243_711, true},
		{13_243_712, false},
		{14_567_886, false},
		{14_567_887, true},
		{19_791_985, true},
		{19_791_986, false},
	}
	for _, tc := range windowChecks {
		if got := p.IsCommunitySporkActive(tc.height); got != tc.want {
			t.Fatalf("IsCommunitySporkActive(%d) = %v, want %v", tc.height, got, tc.want)
		}
	}

	// Consensus, PoW, and Dynamic Plasma constants (spec/04 §1–2).
	if cfg.BlockTimeSec != 10 || cfg.NodeCount != 30 || cfg.RandCount != 15 ||
		cfg.ElectionTickSec != 300 || cfg.EpochDurationSec != 86_400 ||
		cfg.TicksPerEpoch != 288 || cfg.MomentumsPerEpoch != 8_640 ||
		cfg.MaxSideChainRollback != 30 || cfg.FinalityRollbackWindow != 360 ||
		cfg.RollbackCacheSize != 100 || cfg.MaxUncommittedBlocksPerAccount != 500 ||
		cfg.MaxDescendantDepth != 10_000 || cfg.MaxDataLength != 16_384 ||
		cfg.MaxAmountDigits != 77 || cfg.MaxMomentumContentBytes != 8_388_608 {
		t.Fatalf("consensus/chain constant mismatch: %+v", cfg)
	}
	if cfg.PoWDifficultyPerPlasma != 1_500 || cfg.AccountBlockBasePlasma != 21_000 ||
		cfg.ABByteDataPlasma != 68 || cfg.EmbeddedSimplePlasma != 52_500 ||
		cfg.EmbeddedWResponsePlasma != 73_500 || cfg.EmbeddedWDoubleResponsePlasma != 94_500 ||
		cfg.PillarRegisterPlasma != 105_000 || cfg.CollectRewardPreAcceleratorPlasma != 126_000 ||
		cfg.CostPerFusionUnit != FromUint64(100_000_000) || cfg.PlasmaPerFusionUnit != 2_100 ||
		cfg.FuseMinAmount != FromUint64(1_000_000_000) || cfg.FuseExpirationMomentums != 3_600 {
		t.Fatalf("plasma constant mismatch")
	}
	if cfg.PreDPMaxFusionUnitsPerAccount != 5_000 || cfg.PreDPMaxFusionPlasmaForAccount != 10_500_000 ||
		cfg.PreDPMaxFusedAmountForAccount != FromUint64(500_000_000_000) ||
		cfg.PreDPMaxPoWPlasmaForAccountBlock != 94_500 || cfg.PreDPMaxPlasmaForAccountBlock != 10_500_000 ||
		cfg.PreDPMaxDifficultyForAccountBlock != 141_750_000 {
		t.Fatalf("pre-DP cap mismatch")
	}
	if cfg.PostDPMaxFusionUnitsPerAccount != 100_000_000 || cfg.PostDPMaxFusionPlasmaForAccount != 210_000_000_000 ||
		cfg.PostDPMaxFusedAmountForAccount != FromUint64(10_000_000_000_000_000) ||
		cfg.PostDPMaxPoWPlasmaForAccountBlock != 210_000_000_000 || cfg.PostDPMaxPlasmaForAccountBlock != 210_000_000_000 ||
		cfg.PostDPMaxDifficultyForAccountBlock != 315_000_000_000_000 {
		t.Fatalf("post-DP cap mismatch")
	}
	if cfg.MinResourcePrice != 1_000 || cfg.PriceScaleFactor != 1_000 ||
		cfg.DefaultMaxBasePlasmaInMomentum != 4_200_000 ||
		cfg.MinMaxBasePlasmaInMomentum != 210_000 || cfg.MaxMaxBasePlasmaInMomentum != 2_100_000_000 ||
		cfg.DefaultFusedPlasmaTarget != 1_050_000 || cfg.DefaultPowPlasmaTarget != 1_050_000 ||
		cfg.DefaultMaxPriceChangePercent != 10 || cfg.DefaultPriceChangeDenominator != 20 {
		t.Fatalf("Dynamic Plasma defaults mismatch")
	}

	// Contract economic constants (spec/06, spec/07).
	if cfg.PillarRegisterZnnAmount != FromUint64(1_500_000_000_000) ||
		cfg.PillarRegisterQsrBaseAmount != FromUint64(15_000_000_000_000) ||
		cfg.PillarRegisterQsrStepAmount != FromUint64(1_000_000_000_000) ||
		cfg.PillarEpochLockTimeSec != 7_776_000 || cfg.PillarRevokeThresholdSec != 7_171_200 ||
		cfg.SentinelRegisterZnnAmount != FromUint64(500_000_000_000) ||
		cfg.SentinelRegisterQsrAmount != FromUint64(5_000_000_000_000) ||
		cfg.SentinelLockTimeSec != 2_592_000 || cfg.SentinelRevokeThresholdSec != 2_332_800 ||
		cfg.StakeTimeUnitSec != 2_592_000 || cfg.StakeTimeMinSec != 2_592_000 || cfg.StakeTimeMaxSec != 31_104_000 ||
		cfg.SporkEnforcementDelay != 6 || cfg.UpdateMinMomentumHeightDiff != 300 ||
		cfg.EpochUpdateGracePeriodSec != 3_600 || cfg.MaxRewardEpochsPerCall != 50 {
		t.Fatalf("contract economic constant mismatch")
	}
}

func TestProtocolParamsEmissionSchedules(t *testing.T) {
	t.Parallel()

	p := AlphanetParams()

	// ZNN emissions across ticks 0..12 (spec/06 §1.1).
	wantZnnByTick := []uint64{
		1_440_000_000_000, // 0
		864_000_000_000,   // 1
		720_000_000_000,   // 2
		1_008_000_000_000, // 3
		720_000_000_000,   // 4
		576_000_000_000,   // 5
		1_008_000_000_000, // 6
		576_000_000_000,   // 7
		432_000_000_000,   // 8
		1_008_000_000_000, // 9
		432_000_000_000,   // 10
		432_000_000_000,   // 11 (clamped to 10)
		432_000_000_000,   // 12 (clamped to 10)
	}
	for tick, want := range wantZnnByTick {
		epochStart := uint64(tick) * 30
		epochEnd := epochStart + 29
		if got := p.ZnnRewardForEpoch(epochStart); got != FromUint64(want) {
			t.Fatalf("ZnnRewardForEpoch(%d) = %s, want %d", epochStart, got, want)
		}
		if got := p.ZnnRewardForEpoch(epochEnd); got != FromUint64(want) {
			t.Fatalf("ZnnRewardForEpoch(%d) = %s, want %d", epochEnd, got, want)
		}
	}

	// QSR emissions across ticks 0..9 (spec/06 §1.1).
	wantQsrByTick := []uint64{
		2_000_000_000_000, // 0
		2_000_000_000_000, // 1
		2_000_000_000_000, // 2
		2_000_000_000_000, // 3
		1_500_000_000_000, // 4
		1_500_000_000_000, // 5
		1_500_000_000_000, // 6
		500_000_000_000,   // 7
		500_000_000_000,   // 8 (clamped to 7)
		500_000_000_000,   // 9 (clamped to 7)
	}
	for tick, want := range wantQsrByTick {
		epoch := uint64(tick) * 30
		if got := p.QsrRewardForEpoch(epoch); got != FromUint64(want) {
			t.Fatalf("QsrRewardForEpoch(%d) = %s, want %d", epoch, got, want)
		}
	}

	// Exact epoch-0 pool splits (spec/06 §1.1).
	delMom, prodMom := p.PillarRewardPerMomentum(0)
	if delMom != FromUint64(40_000_000) || prodMom != FromUint64(83_333_333) {
		t.Fatalf("PillarRewardPerMomentum(0) = (%s, %s), want (40000000, 83333333)", delMom, prodMom)
	}
	sentZnn, sentQsr := p.SentinelRewardForEpoch(0)
	if sentZnn != FromUint64(187_200_000_000) || sentQsr != FromUint64(500_000_000_000) {
		t.Fatalf("SentinelRewardForEpoch(0) = (%s, %s)", sentZnn, sentQsr)
	}
	liqZnn, liqQsr := p.LiquidityRewardForEpoch(0)
	if liqZnn != FromUint64(187_200_000_000) || liqQsr != FromUint64(500_000_000_000) {
		t.Fatalf("LiquidityRewardForEpoch(0) = (%s, %s)", liqZnn, liqQsr)
	}
	stakeQsr := p.StakeQsrRewardForEpoch(0)
	if stakeQsr != FromUint64(1_000_000_000_000) {
		t.Fatalf("StakeQsrRewardForEpoch(0) = %s", stakeQsr)
	}
}

func TestSporkVariantKeyImplicationLadder(t *testing.T) {
	t.Parallel()

	// Verify all 32 combinations obey downward closure:
	// HTLC (bit 2) => BridgeAndLiquidity (bit 1) => Accelerator (bit 0),
	// while DynamicPlasma (bit 3) and PTLC (bit 4) remain independent.
	for raw := uint8(0); raw < 32; raw++ {
		got := SporkVariantKey(
			raw&(1<<0) != 0,
			raw&(1<<1) != 0,
			raw&(1<<2) != 0,
			raw&(1<<3) != 0,
			raw&(1<<4) != 0,
		)
		want := raw
		if want&(1<<2) != 0 {
			want |= 1 << 1
		}
		if want&(1<<1) != 0 {
			want |= 1 << 0
		}
		if got != want {
			t.Fatalf("SporkVariantKey(raw=%05b) = %05b, want %05b", raw, got, want)
		}
	}
}

func TestProtocolParamsImmutabilityAndValidation(t *testing.T) {
	t.Parallel()

	p1 := AlphanetParams()
	p2 := AlphanetParams()
	if p1 == p2 {
		t.Fatalf("AlphanetParams returned shared pointer instead of fresh instance")
	}

	// Mutating value copy returned by Config() must not affect p1.
	copyCfg := p1.Config()
	copyCfg.ChainIdentifier = 999
	copyCfg.NetworkZnnRewardConfig[0] = ZeroUint256()
	if p1.ChainIdentifier() != 1 || p1.ZnnRewardForEpoch(0) != FromUint64(1_440_000_000_000) {
		t.Fatalf("mutating Config() copy affected ProtocolParams")
	}

	// With() and WithGenesis() must return fresh instances without mutating p1.
	dev, err := p1.With(func(c *ProtocolParamsConfig) {
		c.ChainIdentifier = 42
		c.StakeTimeUnitSec = 60
		c.StakeTimeMinSec = 60
		c.StakeTimeMaxSec = 720
	})
	if err != nil {
		t.Fatalf("With() valid devnet overrides failed: %v", err)
	}
	if p1.ChainIdentifier() != 1 || p1.StakeTimeUnitSec() != 2_592_000 {
		t.Fatalf("With() mutated original ProtocolParams")
	}
	if dev.ChainIdentifier() != 42 || dev.StakeTimeUnitSec() != 60 {
		t.Fatalf("dev overrides not applied")
	}
	// Consistently updating both a named spork ID and ImplementedSporks passes Validate.
	customSpork := [32]byte{31: 0x42}
	devSpork, err := p1.With(func(c *ProtocolParamsConfig) {
		c.DynamicPlasmaSporkID = customSpork
		c.ImplementedSporks[5].ID = customSpork
	})
	if err != nil {
		t.Fatalf("consistent spork ID override failed: %v", err)
	}
	if !devSpork.IsSporkImplemented(customSpork) || p1.IsSporkImplemented(customSpork) {
		t.Fatalf("consistent spork ID override did not take effect cleanly")
	}
	// Non-mainnet always enforces receiver mismatch even at height 1.
	if !dev.IsReceiverMismatchEnforced(1) {
		t.Fatalf("devnet should enforce receiver mismatch at height 1")
	}

	sporkAddr := mustHex20(t, "000102030405060708090a0b0c0d0e0f10111213")
	bound := p1.WithGenesis(1_700_000_000, sporkAddr)
	if p1.GenesisTimestampSec() != 0 || p1.SporkAddress() != ([20]byte{}) {
		t.Fatalf("WithGenesis mutated original ProtocolParams")
	}
	if bound.GenesisTimestampSec() != 1_700_000_000 || bound.SporkAddress() != sporkAddr {
		t.Fatalf("WithGenesis did not bind values")
	}

	// Invalid overrides fail Validate().
	invalidMutators := []func(*ProtocolParamsConfig){
		func(c *ProtocolParamsConfig) { c.ChainIdentifier = 0 },
		func(c *ProtocolParamsConfig) { c.BlockTimeSec = 0 },
		func(c *ProtocolParamsConfig) { c.RandCount = c.NodeCount + 1 },
		func(c *ProtocolParamsConfig) { c.ElectionTickSec = 999 },
		func(c *ProtocolParamsConfig) { c.TicksPerEpoch = 1 },
		func(c *ProtocolParamsConfig) { c.MomentumsPerEpoch = 1 },
		func(c *ProtocolParamsConfig) { c.DefaultFusedPlasmaTarget = c.DefaultMaxBasePlasmaInMomentum },
		func(c *ProtocolParamsConfig) { c.DefaultMaxPriceChangePercent = 0 },
		func(c *ProtocolParamsConfig) { c.DefaultPriceChangeDenominator = 101 },
		func(c *ProtocolParamsConfig) { c.PillarDelegationZnnSharePct = 99 },
		func(c *ProtocolParamsConfig) { c.StakeQsrSharePct = 10 },
		func(c *ProtocolParamsConfig) { c.StakeTimeMaxSec = c.StakeTimeMinSec - 1 },
		func(c *ProtocolParamsConfig) { c.MinGuardians = 0 },
		func(c *ProtocolParamsConfig) { c.CostPerFusionUnit = ZeroUint256() },
		func(c *ProtocolParamsConfig) { c.FuseMinAmount = ZeroUint256() },
		func(c *ProtocolParamsConfig) { c.MinResourcePrice = 0 },
		func(c *ProtocolParamsConfig) { c.MinMaxBasePlasmaInMomentum = c.MaxMaxBasePlasmaInMomentum + 1 },
		func(c *ProtocolParamsConfig) { c.DefaultMaxBasePlasmaInMomentum = 1 },
		func(c *ProtocolParamsConfig) { c.DefaultFusedPlasmaTarget = 0 },
		func(c *ProtocolParamsConfig) { c.PillarRevokeThresholdSec = c.PillarEpochLockTimeSec },
		func(c *ProtocolParamsConfig) { c.PillarEpochRevokeTimeSec = 0 },
		func(c *ProtocolParamsConfig) { c.PillarEpochRevokeTimeSec = -1 },
		func(c *ProtocolParamsConfig) { c.PillarEpochRevokeTimeSec = 100 },
		func(c *ProtocolParamsConfig) { c.SentinelRevokeThresholdSec = c.SentinelLockTimeSec },
		func(c *ProtocolParamsConfig) { c.BasisPointsDenominator = 0 },
		func(c *ProtocolParamsConfig) { c.RewardTickDurationInEpochs = 0 },
		func(c *ProtocolParamsConfig) { c.EpochDurationSec = 0 },
		func(c *ProtocolParamsConfig) { c.PoWDifficultyPerPlasma = 0 },
		// Spork ID consistency, zero-ID, duplicate-ID, and name checks.
		func(c *ProtocolParamsConfig) { c.DynamicPlasmaSporkID = [32]byte{31: 0x99} },
		func(c *ProtocolParamsConfig) { c.ImplementedSporks[0].ID = [32]byte{31: 0x99} },
		func(c *ProtocolParamsConfig) { c.ImplementedSporks[0].Name = "WrongName" },
		func(c *ProtocolParamsConfig) {
			c.DynamicPlasmaSporkID = [32]byte{}
			c.ImplementedSporks[5].ID = [32]byte{}
		},
		func(c *ProtocolParamsConfig) {
			c.DynamicPlasmaSporkID = c.Libp2pSporkID
			c.ImplementedSporks[5].ID = c.Libp2pSporkID
		},
	}
	for idx, fn := range invalidMutators {
		if _, err := p1.With(fn); !errors.Is(err, ErrInvalidProtocolParams) {
			t.Fatalf("invalidMutators[%d] err = %v, want ErrInvalidProtocolParams", idx, err)
		}
	}
}

func TestProtocolParamsGenesisTimestampSecBounds(t *testing.T) {
	t.Parallel()

	base := AlphanetParams()
	if got := base.GenesisTimestampSec(); got != 0 {
		t.Fatalf("Alphanet unbound GenesisTimestampSec = %d, want 0", got)
	}

	for _, v := range []int64{-1, -60, math.MinInt64} {
		cfg := base.Config()
		cfg.GenesisTimestampSec = v
		if err := cfg.Validate(); !errors.Is(err, ErrInvalidProtocolParams) {
			t.Fatalf("Validate() with GenesisTimestampSec=%d err = %v, want ErrInvalidProtocolParams", v, err)
		}
		if p, err := NewProtocolParams(cfg); !errors.Is(err, ErrInvalidProtocolParams) || p != nil {
			t.Fatalf("NewProtocolParams() with GenesisTimestampSec=%d = (%v, %v), want (nil, ErrInvalidProtocolParams)", v, p, err)
		}
		if p, err := base.With(func(c *ProtocolParamsConfig) { c.GenesisTimestampSec = v }); !errors.Is(err, ErrInvalidProtocolParams) || p != nil {
			t.Fatalf("With() GenesisTimestampSec=%d = (%v, %v), want (nil, ErrInvalidProtocolParams)", v, p, err)
		}
	}

	for _, v := range []int64{0, 1, 1_637_755_200, math.MaxInt64} {
		cfg := base.Config()
		cfg.GenesisTimestampSec = v
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() with GenesisTimestampSec=%d err = %v, want nil", v, err)
		}
		p, err := base.With(func(c *ProtocolParamsConfig) { c.GenesisTimestampSec = v })
		if err != nil {
			t.Fatalf("With() GenesisTimestampSec=%d err = %v, want nil", v, err)
		}
		if got := p.GenesisTimestampSec(); got != v {
			t.Fatalf("GenesisTimestampSec() = %d, want %d", got, v)
		}
	}
}

// TestProtocolParamsMaxFutureTimestampSecBounds covers LUP-146 (#14): the
// momentum verifier computes uint64(MaxFutureTimestampSec), so a negative value
// becomes a huge unsigned allowance (1<<63 for math.MinInt64, 1<<64-1 for -1)
// that effectively neutralises the future-timestamp check; Validate must reject
// it. Zero (no future drift tolerated) and positive values stay valid.
func TestProtocolParamsMaxFutureTimestampSecBounds(t *testing.T) {
	t.Parallel()

	base := AlphanetParams()
	if got := base.Config().MaxFutureTimestampSec; got != 10 {
		t.Fatalf("Alphanet MaxFutureTimestampSec = %d, want 10", got)
	}

	for _, v := range []int64{-1, math.MinInt64} {
		cfg := base.Config()
		cfg.MaxFutureTimestampSec = v
		if err := cfg.Validate(); !errors.Is(err, ErrInvalidProtocolParams) {
			t.Fatalf("Validate() with MaxFutureTimestampSec=%d err = %v, want ErrInvalidProtocolParams", v, err)
		}
		if p, err := NewProtocolParams(cfg); !errors.Is(err, ErrInvalidProtocolParams) || p != nil {
			t.Fatalf("NewProtocolParams() with MaxFutureTimestampSec=%d = (%v, %v), want (nil, ErrInvalidProtocolParams)", v, p, err)
		}
		if p, err := base.With(func(c *ProtocolParamsConfig) { c.MaxFutureTimestampSec = v }); !errors.Is(err, ErrInvalidProtocolParams) || p != nil {
			t.Fatalf("With() MaxFutureTimestampSec=%d = (%v, %v), want (nil, ErrInvalidProtocolParams)", v, p, err)
		}
	}

	for _, v := range []int64{0, 1, 10, math.MaxInt64} {
		cfg := base.Config()
		cfg.MaxFutureTimestampSec = v
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() with MaxFutureTimestampSec=%d err = %v, want nil", v, err)
		}
		p, err := base.With(func(c *ProtocolParamsConfig) { c.MaxFutureTimestampSec = v })
		if err != nil {
			t.Fatalf("With() MaxFutureTimestampSec=%d err = %v, want nil", v, err)
		}
		if got := p.Config().MaxFutureTimestampSec; got != v {
			t.Fatalf("With() MaxFutureTimestampSec = %d, want %d", got, v)
		}
	}
}

// TestProtocolParamsMaxRewardEpochsPerCallValidation pins LUP-150: a
// non-positive post-DynamicPlasmaSpork reward batch size would make every
// pillar/sentinel/stake Update() settle zero epochs, so Validate must reject it.
func TestProtocolParamsMaxRewardEpochsPerCallValidation(t *testing.T) {
	t.Parallel()

	base := AlphanetParams()
	if got := base.Config().MaxRewardEpochsPerCall; got != 50 {
		t.Fatalf("Alphanet MaxRewardEpochsPerCall = %d, want 50", got)
	}
	if err := base.Config().Validate(); err != nil {
		t.Fatalf("Alphanet defaults failed Validate: %v", err)
	}

	for _, v := range []int{1, 50, math.MaxInt32, math.MaxInt} {
		cfg := base.Config()
		cfg.MaxRewardEpochsPerCall = v
		if err := cfg.Validate(); err != nil {
			t.Fatalf("MaxRewardEpochsPerCall=%d: Validate err = %v, want nil", v, err)
		}
		p, err := NewProtocolParams(cfg)
		if err != nil || p == nil {
			t.Fatalf("MaxRewardEpochsPerCall=%d: NewProtocolParams = (%v, %v), want valid params", v, p, err)
		}
		if got := p.Config().MaxRewardEpochsPerCall; got != v {
			t.Fatalf("MaxRewardEpochsPerCall=%d: stored %d", v, got)
		}
	}

	for _, v := range []int{0, -1, math.MinInt} {
		cfg := base.Config()
		cfg.MaxRewardEpochsPerCall = v
		err := cfg.Validate()
		if !errors.Is(err, ErrInvalidProtocolParams) {
			t.Fatalf("MaxRewardEpochsPerCall=%d: Validate err = %v, want ErrInvalidProtocolParams", v, err)
		}
		// Pin the rejection to this check rather than an unrelated invariant.
		if !strings.Contains(err.Error(), "MaxRewardEpochsPerCall") {
			t.Fatalf("MaxRewardEpochsPerCall=%d: err %q does not name the field", v, err)
		}
		if p, err := NewProtocolParams(cfg); p != nil || !errors.Is(err, ErrInvalidProtocolParams) {
			t.Fatalf("MaxRewardEpochsPerCall=%d: NewProtocolParams = (%v, %v), want (nil, ErrInvalidProtocolParams)", v, p, err)
		}
		if p, err := base.With(func(c *ProtocolParamsConfig) { c.MaxRewardEpochsPerCall = v }); p != nil || !errors.Is(err, ErrInvalidProtocolParams) {
			t.Fatalf("MaxRewardEpochsPerCall=%d: With = (%v, %v), want (nil, ErrInvalidProtocolParams)", v, p, err)
		}
	}
	if got := base.Config().MaxRewardEpochsPerCall; got != 50 {
		t.Fatalf("rejected overrides mutated base params: MaxRewardEpochsPerCall = %d", got)
	}
}

// znnShareFields lists the ZNN reward share fields in the order Validate
// bounds them, so the first oversized field is the one the error names.
var znnShareFields = [4]string{
	"PillarDelegationZnnSharePct",
	"PillarProducingZnnSharePct",
	"SentinelZnnSharePct",
	"LiquidityZnnSharePct",
}

func setZnnShares(s [4]uint64) func(*ProtocolParamsConfig) {
	return func(c *ProtocolParamsConfig) {
		c.PillarDelegationZnnSharePct = s[0]
		c.PillarProducingZnnSharePct = s[1]
		c.SentinelZnnSharePct = s[2]
		c.LiquidityZnnSharePct = s[3]
	}
}

// TestValidateRejectsWrappedZnnShareTotals covers LUP-144 (#12): the four ZNN
// reward shares are uint64, so without per-field bounds a combination such as
// MaxUint64 + 101 + 0 + 0 wraps modulo 2^64 to exactly 100 and passes the
// sum check.
func TestValidateRejectsWrappedZnnShareTotals(t *testing.T) {
	t.Parallel()

	base := AlphanetParams()
	baseCfg := base.Config()
	alphanet := [4]uint64{
		baseCfg.PillarDelegationZnnSharePct,
		baseCfg.PillarProducingZnnSharePct,
		baseCfg.SentinelZnnSharePct,
		baseCfg.LiquidityZnnSharePct,
	}
	if alphanet != [4]uint64{24, 50, 13, 13} {
		t.Fatalf("Alphanet ZNN shares = %v, want [24 50 13 13]", alphanet)
	}
	if err := baseCfg.Validate(); err != nil {
		t.Fatalf("Alphanet defaults rejected: %v", err)
	}

	valid := []struct {
		name   string
		shares [4]uint64
	}{
		{"alphanet 24/50/13/13", [4]uint64{24, 50, 13, 13}},
		{"boundary 100/0/0/0", [4]uint64{100, 0, 0, 0}},
		{"boundary 0/100/0/0", [4]uint64{0, 100, 0, 0}},
		{"boundary 0/0/100/0", [4]uint64{0, 0, 100, 0}},
		{"boundary 0/0/0/100", [4]uint64{0, 0, 0, 100}},
		{"even 25/25/25/25", [4]uint64{25, 25, 25, 25}},
	}
	for _, tc := range valid {
		cfg := base.Config()
		setZnnShares(tc.shares)(&cfg)
		if err := cfg.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v, want nil", tc.name, err)
		}
		if _, err := NewProtocolParams(cfg); err != nil {
			t.Errorf("%s: NewProtocolParams() = %v, want nil", tc.name, err)
		}
		if _, err := base.With(setZnnShares(tc.shares)); err != nil {
			t.Errorf("%s: With() = %v, want nil", tc.name, err)
		}
	}

	const maxU64 = uint64(math.MaxUint64)
	type invalidCase struct {
		name      string
		shares    [4]uint64
		wantField string
	}
	invalid := []invalidCase{
		{"MaxUint64+101+0+0", [4]uint64{maxU64, 101, 0, 0}, znnShareFields[0]},
		{"101+MaxUint64+0+0", [4]uint64{101, maxU64, 0, 0}, znnShareFields[0]},
		{"0+0+101+MaxUint64", [4]uint64{0, 0, 101, maxU64}, znnShareFields[2]},
		{"four-field 2^62 wrap", [4]uint64{1 << 62, 1 << 62, 1 << 62, 1<<62 + 100}, znnShareFields[0]},
		{"four-field MaxUint64 wrap", [4]uint64{maxU64, maxU64, maxU64, 103}, znnShareFields[0]},
	}
	// Each field on its own exceeds 100 while the other three stay within
	// bounds and the total still wraps to exactly 100.
	for i, field := range znnShareFields {
		var s [4]uint64
		s[i] = maxU64
		s[(i+1)%4] = 100
		s[(i+2)%4] = 1
		invalid = append(invalid, invalidCase{fmt.Sprintf("only %s = MaxUint64", field), s, field})

		var spread [4]uint64
		for j := range spread {
			spread[j] = 100
		}
		spread[i] = maxU64 - 199
		invalid = append(invalid, invalidCase{fmt.Sprintf("only %s = MaxUint64-199", field), spread, field})
	}

	for _, tc := range invalid {
		// Guard the vectors themselves: each must wrap to exactly 100 and have
		// at least one field above 100, otherwise it does not exercise LUP-144.
		if sum := tc.shares[0] + tc.shares[1] + tc.shares[2] + tc.shares[3]; sum != 100 {
			t.Fatalf("%s: test vector sums (mod 2^64) to %d, want 100", tc.name, sum)
		}
		oversized := false
		for _, v := range tc.shares {
			oversized = oversized || v > 100
		}
		if !oversized {
			t.Fatalf("%s: test vector has no field above 100", tc.name)
		}

		cfg := base.Config()
		setZnnShares(tc.shares)(&cfg)
		check := func(path string, err error) {
			t.Helper()
			if !errors.Is(err, ErrInvalidProtocolParams) {
				t.Errorf("%s: %s err = %v, want ErrInvalidProtocolParams", tc.name, path, err)
				return
			}
			if !strings.Contains(err.Error(), tc.wantField) {
				t.Errorf("%s: %s err = %q, want it to name %s", tc.name, path, err, tc.wantField)
			}
		}
		check("Validate()", cfg.Validate())
		_, err := NewProtocolParams(cfg)
		check("NewProtocolParams()", err)
		_, err = base.With(setZnnShares(tc.shares))
		check("With()", err)

		// A rejected override must not leak into the source params: every
		// field, including all four ZNN shares, must still match the
		// snapshot taken before any With() call.
		if got := base.Config(); got != baseCfg {
			t.Fatalf("%s: rejected With() mutated base params: ZNN shares = [%d %d %d %d], want %v",
				tc.name,
				got.PillarDelegationZnnSharePct, got.PillarProducingZnnSharePct,
				got.SentinelZnnSharePct, got.LiquidityZnnSharePct, alphanet)
		}
	}
}

// TestProtocolParamsRejectsNonPositiveMomentumSizeCaps covers LUP-149: the
// signed post-DP momentum size caps must be strictly positive.
//
// MaxMomentumContentBytes is the only cap the verifier reads, casting it to
// uint64: a 0 cap makes the verifier reject every non-empty post-DP momentum
// and a negative cap wraps to an effectively unlimited limit, while the
// producer's selector falls back to the compile-time default, so producer and
// verifier would disagree.
//
// MaxDetailedMomentumWireSize only sets the producer's RLP wire budget in the
// selector, which silently falls back to the compile-time default when the
// value is <= 0, ignoring the configured cap.
func TestProtocolParamsRejectsNonPositiveMomentumSizeCaps(t *testing.T) {
	t.Parallel()

	fields := []struct {
		name string
		get  func(ProtocolParamsConfig) int
		set  func(*ProtocolParamsConfig, int)
	}{
		{
			name: "MaxMomentumContentBytes",
			get:  func(c ProtocolParamsConfig) int { return c.MaxMomentumContentBytes },
			set:  func(c *ProtocolParamsConfig, v int) { c.MaxMomentumContentBytes = v },
		},
		{
			name: "MaxDetailedMomentumWireSize",
			get:  func(c ProtocolParamsConfig) int { return c.MaxDetailedMomentumWireSize },
			set:  func(c *ProtocolParamsConfig, v int) { c.MaxDetailedMomentumWireSize = v },
		},
	}

	base := AlphanetParams()
	baseCfg := base.Config()
	if err := baseCfg.Validate(); err != nil {
		t.Fatalf("Alphanet defaults must validate: %v", err)
	}

	for _, f := range fields {
		if got := f.get(baseCfg); got <= 0 {
			t.Fatalf("Alphanet default %s = %d, want > 0", f.name, got)
		}

		for _, v := range []int{0, -1, math.MinInt} {
			t.Run(fmt.Sprintf("%s=%d/rejected", f.name, v), func(t *testing.T) {
				t.Parallel()

				cfg := base.Config()
				f.set(&cfg, v)
				err := cfg.Validate()
				if !errors.Is(err, ErrInvalidProtocolParams) {
					t.Fatalf("Validate() err = %v, want ErrInvalidProtocolParams", err)
				}
				// The wrapped message must name the offending field so the
				// rejection is attributable to this check and not another one.
				if !strings.Contains(err.Error(), f.name) {
					t.Fatalf("Validate() err = %q, want it to name %s", err, f.name)
				}

				if p, err := NewProtocolParams(cfg); p != nil || !errors.Is(err, ErrInvalidProtocolParams) {
					t.Fatalf("NewProtocolParams() = (%v, %v), want (nil, ErrInvalidProtocolParams)", p, err)
				}
				if p, err := base.With(func(c *ProtocolParamsConfig) { f.set(c, v) }); p != nil || !errors.Is(err, ErrInvalidProtocolParams) {
					t.Fatalf("With() = (%v, %v), want (nil, ErrInvalidProtocolParams)", p, err)
				}
				if got := f.get(base.Config()); got != f.get(baseCfg) {
					t.Fatalf("rejected With() mutated base %s: got %d, want %d", f.name, got, f.get(baseCfg))
				}
			})
		}

		for _, v := range []int{1, f.get(baseCfg), math.MaxInt} {
			t.Run(fmt.Sprintf("%s=%d/accepted", f.name, v), func(t *testing.T) {
				t.Parallel()

				cfg := base.Config()
				f.set(&cfg, v)
				if err := cfg.Validate(); err != nil {
					t.Fatalf("Validate() err = %v, want nil", err)
				}
				p, err := base.With(func(c *ProtocolParamsConfig) { f.set(c, v) })
				if err != nil {
					t.Fatalf("With() err = %v, want nil", err)
				}
				if got := f.get(p.Config()); got != v {
					t.Fatalf("With() %s = %d, want %d", f.name, got, v)
				}
			})
		}
	}
}

// TestValidateRejectsWrappedQsrShareTotals covers LUP-145 (#13): the three
// uint64 QSR share fields must each be bounded by 100, otherwise a sum that
// wraps modulo 2^64 back to exactly 100 slips past the total check.
func TestValidateRejectsWrappedQsrShareTotals(t *testing.T) {
	t.Parallel()

	const maxU64 = math.MaxUint64
	base := AlphanetParams()

	wrapped := []struct {
		name                       string
		sentinel, liquidity, stake uint64
		// wantAnyField lists every field over 100. With several offenders the
		// error may name any of them, so the test does not depend on check
		// order; single-offender cases pin the exact field.
		wantAnyField []string
	}{
		{"MaxUint64+101+0", maxU64, 101, 0, []string{"SentinelQsrSharePct", "LiquidityQsrSharePct"}},
		{"0+MaxUint64+101", 0, maxU64, 101, []string{"LiquidityQsrSharePct", "StakeQsrSharePct"}},
		{"101+0+MaxUint64", 101, 0, maxU64, []string{"SentinelQsrSharePct", "StakeQsrSharePct"}},
		{"0+101+MaxUint64", 0, 101, maxU64, []string{"LiquidityQsrSharePct", "StakeQsrSharePct"}},
		{"three-field MaxUint64+MaxUint64+102", maxU64, maxU64, 102, []string{"SentinelQsrSharePct", "LiquidityQsrSharePct", "StakeQsrSharePct"}},
		{"three-field 2^63+(2^63-1)+101", 1 << 63, 1<<63 - 1, 101, []string{"SentinelQsrSharePct", "LiquidityQsrSharePct", "StakeQsrSharePct"}},
		{"only sentinel over 100", maxU64 - 99, 100, 100, []string{"SentinelQsrSharePct"}},
		{"only liquidity over 100", 100, maxU64 - 99, 100, []string{"LiquidityQsrSharePct"}},
		{"only stake over 100", 100, 100, maxU64 - 99, []string{"StakeQsrSharePct"}},
		{"only stake over 100 (MaxUint64)", 50, 51, maxU64, []string{"StakeQsrSharePct"}},
	}
	for _, tc := range wrapped {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Guard the fixture: each case must wrap to exactly 100 so the
			// legacy sum-only check would have accepted it.
			if sum := tc.sentinel + tc.liquidity + tc.stake; sum != 100 {
				t.Fatalf("fixture sum = %d, want wrapped total of 100", sum)
			}
			set := func(c *ProtocolParamsConfig) {
				c.SentinelQsrSharePct = tc.sentinel
				c.LiquidityQsrSharePct = tc.liquidity
				c.StakeQsrSharePct = tc.stake
			}

			cfg := base.Config()
			set(&cfg)
			err := cfg.Validate()
			if !errors.Is(err, ErrInvalidProtocolParams) {
				t.Fatalf("Validate() err = %v, want ErrInvalidProtocolParams", err)
			}
			if !slices.ContainsFunc(tc.wantAnyField, func(f string) bool { return strings.Contains(err.Error(), f) }) {
				t.Fatalf("Validate() err = %q, want it to name one of %v", err, tc.wantAnyField)
			}
			if p, err := NewProtocolParams(cfg); p != nil || !errors.Is(err, ErrInvalidProtocolParams) {
				t.Fatalf("NewProtocolParams() = (%v, %v), want (nil, ErrInvalidProtocolParams)", p, err)
			}
			if p, err := base.With(set); p != nil || !errors.Is(err, ErrInvalidProtocolParams) {
				t.Fatalf("With() = (%v, %v), want (nil, ErrInvalidProtocolParams)", p, err)
			}
		})
	}

	// Alphanet defaults and single-pool boundary splits must remain valid.
	alpha := base.Config()
	if alpha.SentinelQsrSharePct != 25 || alpha.LiquidityQsrSharePct != 25 || alpha.StakeQsrSharePct != 50 {
		t.Fatalf("Alphanet QSR shares = %d/%d/%d, want 25/25/50",
			alpha.SentinelQsrSharePct, alpha.LiquidityQsrSharePct, alpha.StakeQsrSharePct)
	}
	valid := []struct {
		name                       string
		sentinel, liquidity, stake uint64
	}{
		{"alphanet 25/25/50", 25, 25, 50},
		{"boundary 100/0/0", 100, 0, 0},
		{"boundary 0/100/0", 0, 100, 0},
		{"boundary 0/0/100", 0, 0, 100},
	}
	for _, tc := range valid {
		cfg := base.Config()
		cfg.SentinelQsrSharePct = tc.sentinel
		cfg.LiquidityQsrSharePct = tc.liquidity
		cfg.StakeQsrSharePct = tc.stake
		if err := cfg.Validate(); err != nil {
			t.Fatalf("%s: Validate() err = %v, want nil", tc.name, err)
		}
		if _, err := NewProtocolParams(cfg); err != nil {
			t.Fatalf("%s: NewProtocolParams() err = %v, want nil", tc.name, err)
		}
	}

	// Non-wrapping totals keep failing the existing sum check.
	for _, shares := range [][3]uint64{{101, 0, 0}, {100, 1, 0}, {33, 33, 33}} {
		cfg := base.Config()
		cfg.SentinelQsrSharePct, cfg.LiquidityQsrSharePct, cfg.StakeQsrSharePct = shares[0], shares[1], shares[2]
		if err := cfg.Validate(); !errors.Is(err, ErrInvalidProtocolParams) {
			t.Fatalf("shares %v: Validate() err = %v, want ErrInvalidProtocolParams", shares, err)
		}
	}
}

// validateNoPanic runs cfg.Validate and turns a panic into a test failure, so a
// regression of LUP-147 names the offending case instead of crashing the whole
// (parallel) test binary.
func validateNoPanic(t *testing.T, cfg ProtocolParamsConfig) (err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Validate panicked: %v", r)
		}
	}()
	return cfg.Validate()
}

// electionTickConfig returns Alphanet params with the election/epoch timing
// fields replaced. RandCount is clamped to NodeCount so the RandCount bound is
// never the reason a case is rejected.
func electionTickConfig(blockTime, nodeCount, electionTick, epochDuration, ticksPerEpoch, momentumsPerEpoch uint64) ProtocolParamsConfig {
	cfg := AlphanetParams().Config()
	cfg.BlockTimeSec = blockTime
	cfg.NodeCount = nodeCount
	cfg.RandCount = min(cfg.RandCount, nodeCount)
	cfg.ElectionTickSec = electionTick
	cfg.EpochDurationSec = epochDuration
	cfg.TicksPerEpoch = ticksPerEpoch
	cfg.MomentumsPerEpoch = momentumsPerEpoch
	return cfg
}

// TestProtocolParamsValidateElectionTickOverflow covers LUP-147 (#15):
// BlockTimeSec*NodeCount must not wrap uint64 onto ElectionTickSec, and a zero
// ElectionTickSec must be rejected before it is used as a divisor.
func TestProtocolParamsValidateElectionTickOverflow(t *testing.T) {
	t.Parallel()

	const (
		two32 = uint64(1) << 32
		max64 = uint64(math.MaxUint64)
	)

	rejected := []struct {
		name string
		cfg  ProtocolParamsConfig
	}{
		{
			// Issue repro: 2^32 * 2^32 wraps to 0 == ElectionTickSec, so the
			// pre-fix code reached EpochDurationSec % 0 and panicked.
			name: "product wraps to zero with zero election tick",
			cfg:  electionTickConfig(two32, two32, 0, 86_400, 288, 8_640),
		},
		{
			name: "product wraps to zero with zero election tick and zero epoch counts",
			cfg:  electionTickConfig(two32, two32, 0, two32, 0, 1),
		},
		{
			// 2^32 * (2^32+1) wraps to 2^32. Every other timing invariant holds
			// for the wrapped value, so the pre-fix code accepted this config.
			name: "product wraps to non-zero with otherwise consistent epoch",
			cfg:  electionTickConfig(two32, two32+1, two32, two32, 1, 1),
		},
		{
			// (2^64-1)^2 wraps to 1; also accepted by the pre-fix code.
			name: "max uint64 squared wraps to one",
			cfg:  electionTickConfig(max64, max64, 1, max64, max64, 1),
		},
		{
			// (2^32+1) * 2^32 wraps to 2^32.
			name: "product (2^32+1)*2^32 wraps to 2^32",
			cfg:  electionTickConfig(two32+1, two32, two32, two32, 1, 0),
		},
		{
			// (2^63+1) * 2 wraps to 2.
			name: "product (MaxUint64/2+2)*2 wraps to 2",
			cfg:  electionTickConfig(max64/2+2, 2, 2, max64/2+2, (max64/2+2)/2, 1),
		},
		{
			name: "zero election tick with unit factors",
			cfg:  electionTickConfig(1, 1, 0, 86_400, 0, 86_400),
		},
		{
			name: "zero election tick with Alphanet factors",
			cfg:  electionTickConfig(10, 30, 0, 86_400, 0, 8_640),
		},
	}
	for _, tc := range rejected {
		if err := validateNoPanic(t, tc.cfg); !errors.Is(err, ErrInvalidProtocolParams) {
			t.Errorf("%s: Validate() err = %v, want ErrInvalidProtocolParams", tc.name, err)
		}
	}

	accepted := []struct {
		name string
		cfg  ProtocolParamsConfig
	}{
		{name: "Alphanet defaults", cfg: AlphanetParams().Config()},
		{
			// (2^32-1)*(2^32+1) == 2^64-1 exactly: the largest product that
			// does not overflow must still be accepted.
			name: "largest exact product with both factors above one",
			cfg:  electionTickConfig(two32-1, two32+1, max64, max64, 1, two32+1),
		},
		{
			name: "max uint64 block time times one node",
			cfg:  electionTickConfig(max64, 1, max64, max64, 1, 1),
		},
		{
			name: "one second block time times max uint64 nodes",
			cfg:  electionTickConfig(1, max64, max64, max64, 1, max64),
		},
	}
	for _, tc := range accepted {
		if err := validateNoPanic(t, tc.cfg); err != nil {
			t.Errorf("%s: Validate() err = %v, want nil", tc.name, err)
		}
	}

	// The public constructors route through Validate and must not panic either.
	p := AlphanetParams()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("With() panicked on overflowing election tick: %v", r)
			}
		}()
		if _, err := p.With(func(c *ProtocolParamsConfig) {
			c.BlockTimeSec = two32
			c.NodeCount = two32
			c.ElectionTickSec = 0
		}); !errors.Is(err, ErrInvalidProtocolParams) {
			t.Errorf("With() err = %v, want ErrInvalidProtocolParams", err)
		}
	}()
}

// FuzzProtocolParamsValidateElectionTick checks that Validate never panics on
// arbitrary election/epoch timing values and accepts them exactly when the
// mathematically exact (unbounded) product BlockTimeSec*NodeCount equals
// ElectionTickSec and the epoch divides evenly by both periods.
func FuzzProtocolParamsValidateElectionTick(f *testing.F) {
	const (
		two32 = uint64(1) << 32
		max64 = uint64(math.MaxUint64)
	)
	seeds := [][4]uint64{
		{10, 30, 300, 86_400},
		{two32, two32, 0, 86_400},
		{two32, two32 + 1, two32, two32},
		{max64, max64, 1, max64},
		{two32 + 1, two32, two32, two32},
		{max64/2 + 2, 2, 2, max64/2 + 2},
		{two32 - 1, two32 + 1, max64, max64},
		{1, 1, 0, 86_400},
		{0, 0, 0, 0},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1], s[2], s[3])
	}

	f.Fuzz(func(t *testing.T, blockTime, nodeCount, electionTick, epochDuration uint64) {
		// Derive the dependent counts the way a consistent config would, so the
		// election-tick and divisibility checks are what decide the outcome.
		var ticks, momentums uint64
		if electionTick != 0 {
			ticks = epochDuration / electionTick
		}
		if blockTime != 0 {
			momentums = epochDuration / blockTime
		}
		cfg := electionTickConfig(blockTime, nodeCount, electionTick, epochDuration, ticks, momentums)
		err := validateNoPanic(t, cfg)
		if err != nil && !errors.Is(err, ErrInvalidProtocolParams) {
			t.Fatalf("Validate() err = %v, want nil or ErrInvalidProtocolParams", err)
		}

		exact := new(big.Int).Mul(new(big.Int).SetUint64(blockTime), new(big.Int).SetUint64(nodeCount))
		wantOK := blockTime != 0 && nodeCount != 0 && electionTick != 0 &&
			exact.Cmp(new(big.Int).SetUint64(electionTick)) == 0 &&
			epochDuration != 0 && epochDuration%electionTick == 0 && epochDuration%blockTime == 0
		if gotOK := err == nil; gotOK != wantOK {
			t.Fatalf("Validate(BlockTimeSec=%d, NodeCount=%d, ElectionTickSec=%d, EpochDurationSec=%d) ok = %v, want %v (err = %v)",
				blockTime, nodeCount, electionTick, epochDuration, gotOK, wantOK, err)
		}
	})
}

// TestValidateRejectsNonPositiveSizingCaps covers LUP-151 (#19): the signed
// int sizing caps must be strictly positive. Zero would reject every non-empty
// pre-DP momentum, and negative values wrap to an unbounded cap via uint64().
func TestValidateRejectsNonPositiveSizingCaps(t *testing.T) {
	t.Parallel()

	fields := []struct {
		name string
		want int
		ptr  func(*ProtocolParamsConfig) *int
	}{
		{"MaxMomentumContentPreDP", 100, func(c *ProtocolParamsConfig) *int { return &c.MaxMomentumContentPreDP }},
		{"MaxUncommittedBlocksPerAccount", 500, func(c *ProtocolParamsConfig) *int { return &c.MaxUncommittedBlocksPerAccount }},
		{"MaxDescendantDepth", 10_000, func(c *ProtocolParamsConfig) *int { return &c.MaxDescendantDepth }},
		{"MaxDataLength", 16_384, func(c *ProtocolParamsConfig) *int { return &c.MaxDataLength }},
	}

	// Alphanet defaults are positive and must pass validation.
	base := AlphanetParams()
	cfg := base.Config()
	for _, f := range fields {
		if got := *f.ptr(&cfg); got != f.want {
			t.Fatalf("Alphanet %s = %d, want %d", f.name, got, f.want)
		}
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Alphanet defaults Validate() = %v, want nil", err)
	}
	if _, err := NewProtocolParams(cfg); err != nil {
		t.Fatalf("NewProtocolParams(Alphanet defaults) = %v, want nil", err)
	}

	for _, f := range fields {
		for _, bad := range []int{0, -1, math.MinInt} {
			t.Run(fmt.Sprintf("%s=%d", f.name, bad), func(t *testing.T) {
				t.Parallel()

				c := AlphanetParams().Config()
				*f.ptr(&c) = bad

				err := c.Validate()
				if !errors.Is(err, ErrInvalidProtocolParams) {
					t.Fatalf("Validate() = %v, want ErrInvalidProtocolParams", err)
				}
				if !strings.Contains(err.Error(), f.name) {
					t.Fatalf("Validate() = %q, want error naming %s", err, f.name)
				}
				if p, err := NewProtocolParams(c); p != nil || !errors.Is(err, ErrInvalidProtocolParams) {
					t.Fatalf("NewProtocolParams() = (%v, %v), want (nil, ErrInvalidProtocolParams)", p, err)
				}
				if _, err := base.With(func(cc *ProtocolParamsConfig) { *f.ptr(cc) = bad }); !errors.Is(err, ErrInvalidProtocolParams) {
					t.Fatalf("With() = %v, want ErrInvalidProtocolParams", err)
				}
			})
		}

		// The smallest and largest positive values remain valid.
		for _, ok := range []int{1, math.MaxInt} {
			t.Run(fmt.Sprintf("%s=%d", f.name, ok), func(t *testing.T) {
				t.Parallel()

				c := AlphanetParams().Config()
				*f.ptr(&c) = ok
				if err := c.Validate(); err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
			})
		}
	}
}

func TestProtocolParamsWithPreservesZeroSporkBinding(t *testing.T) {
	t.Parallel()

	var zeroAddr [20]byte

	boundZero := AlphanetParams().WithGenesis(1_700_000_000, zeroAddr)
	if !boundZero.HasBoundSporkAddress() {
		t.Fatalf("WithGenesis(zero) HasBoundSporkAddress() = false, want true")
	}

	derived, err := boundZero.With(func(c *ProtocolParamsConfig) {
		c.ChainIdentifier = 42
	})
	if err != nil {
		t.Fatalf("With() error: %v", err)
	}
	if !derived.HasBoundSporkAddress() {
		t.Fatalf("With() dropped explicit zero sporkAddrBound")
	}
	if got := derived.SporkAddress(); got != zeroAddr {
		t.Fatalf("SporkAddress after With() = %x, want zero address", got)
	}

	// Changing SporkAddress to a non-zero address still binds the new address.
	explicit := mustHex20(t, "2222222222222222222222222222222222222222")
	rebound, err := boundZero.With(func(c *ProtocolParamsConfig) {
		c.SporkAddress = explicit
	})
	if err != nil {
		t.Fatalf("With(explicit) error: %v", err)
	}
	if !rebound.HasBoundSporkAddress() || rebound.SporkAddress() != explicit {
		t.Fatalf("With(explicit) binding mismatch: bound=%v sporkAddr=%x", rebound.HasBoundSporkAddress(), rebound.SporkAddress())
	}

	// Unbound params with zero SporkAddress remain unbound across With().
	unbound, err := AlphanetParams().With(func(c *ProtocolParamsConfig) {
		c.ChainIdentifier = 42
	})
	if err != nil {
		t.Fatalf("AlphanetParams().With() error: %v", err)
	}
	if unbound.HasBoundSporkAddress() {
		t.Fatalf("unbound With() unexpectedly set sporkAddrBound=true")
	}
	if got := unbound.SporkAddress(); got != zeroAddr {
		t.Fatalf("unbound SporkAddress = %x, want zero address", got)
	}
}
