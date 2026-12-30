package common

import (
	"errors"
	"fmt"
	"math/bits"
)

// ErrInvalidProtocolParams is returned when ProtocolParamsConfig fails validation.
var ErrInvalidProtocolParams = errors.New("invalid protocol parameters")

// HeightWindow represents a half-open momentum height range [Start, End).
type HeightWindow struct {
	Start uint64
	End   uint64
}

// Contains reports whether height is within the half-open interval [Start, End).
func (w HeightWindow) Contains(height uint64) bool {
	return w.Start < w.End && height >= w.Start && height < w.End
}

// SporkDef pairs a human-readable spork name with its 32-byte SporkId.
type SporkDef struct {
	Name string
	ID   [32]byte
}

// ProtocolParamsConfig holds all configurable consensus, governance, PoW,
// plasma, spork, height-gate, and economic parameters as pure value types
// (zero slices, maps, or pointers) so copying it produces a fully isolated
// deep copy.
type ProtocolParamsConfig struct {
	// Chain & Genesis Identity
	ChainIdentifier            uint64
	AccountBlockVersion        uint64
	MomentumVersionV1          uint64
	MomentumVersionV2          uint64
	AlphanetGenesisHash        [32]byte
	GenesisTimestampSec        int64
	SporkAddress               [20]byte
	CommunitySporkAddress      [20]byte
	InitialBridgeAdministrator [20]byte

	// Historical Mainnet Height Gates (spec/05 §1.3)
	ReceiverMismatchEnforcementHeight     uint64
	ContractReceiveRulesEnforcementHeight uint64
	CommunitySporkWindows                 [2]HeightWindow

	// Spork Registry & Rules (spec/05 §1.1, spec/06 §7)
	ImplementedSporks         [8]SporkDef
	AcceleratorSporkID        [32]byte
	HtlcSporkID               [32]byte
	PtlcSporkID               [32]byte
	BridgeAndLiquiditySporkID [32]byte
	Libp2pSporkID             [32]byte
	DynamicPlasmaSporkID      [32]byte
	EmbeddedRefundSporkID     [32]byte
	EpochRewardTermsSporkID   [32]byte
	SporkEnforcementDelay     uint64
	SporkNameMinLength        int
	SporkNameMaxLength        int
	SporkDescriptionMaxLength int

	// Consensus & Chain Timing (spec/04 §2.1, §3.2, spec/08 §2.2)
	BlockTimeSec                   uint64
	NodeCount                      uint64
	RandCount                      uint64
	ElectionTickSec                uint64
	EpochDurationSec               uint64
	TicksPerEpoch                  uint64
	MomentumsPerEpoch              uint64
	RewardTickDurationInEpochs     uint64
	MaxSideChainRollback           uint64
	FinalityRollbackWindow         uint64
	RollbackCacheSize              uint64
	MaxFutureTimestampSec          int64
	MaxUncommittedBlocksPerAccount int
	MaxDescendantDepth             int
	MaxDataLength                  int
	MaxAmountDigits                int
	MaxMomentumContentPreDP        int
	MaxMomentumContentBytes        int
	MaxDetailedMomentumWireSize    int

	// PoW & Plasma Constants (spec/04 §1.1, §1.2, spec/06 §2)
	NonceSize                         int
	PoWDifficultyPerPlasma            uint64
	AccountBlockBasePlasma            uint64
	ABByteDataPlasma                  uint64
	EmbeddedSimplePlasma              uint64
	EmbeddedWResponsePlasma           uint64
	EmbeddedWDoubleResponsePlasma     uint64
	PillarRegisterPlasma              uint64
	CollectRewardPreAcceleratorPlasma uint64
	CostPerFusionUnit                 Uint256
	PlasmaPerFusionUnit               uint64
	FuseMinAmount                     Uint256
	FuseExpirationMomentums           uint64

	// Pre-DynamicPlasmaSpork Caps (spec/04 §1.2.1)
	PreDPMaxFusionUnitsPerAccount     uint64
	PreDPMaxFusionPlasmaForAccount    uint64
	PreDPMaxFusedAmountForAccount     Uint256
	PreDPMaxPoWPlasmaForAccountBlock  uint64
	PreDPMaxPlasmaForAccountBlock     uint64
	PreDPMaxDifficultyForAccountBlock uint64

	// Post-DynamicPlasmaSpork Caps (spec/04 §1.2.1)
	PostDPMaxFusionUnitsPerAccount     uint64
	PostDPMaxFusionPlasmaForAccount    uint64
	PostDPMaxFusedAmountForAccount     Uint256
	PostDPMaxPoWPlasmaForAccountBlock  uint64
	PostDPMaxPlasmaForAccountBlock     uint64
	PostDPMaxDifficultyForAccountBlock uint64

	// Dynamic Plasma Variables & Bounds (spec/04 §1.2.2, spec/06 §2.2)
	MinResourcePrice               uint64
	PriceScaleFactor               uint64
	DefaultMaxBasePlasmaInMomentum uint64
	MinMaxBasePlasmaInMomentum     uint64
	MaxMaxBasePlasmaInMomentum     uint64
	DefaultFusedPlasmaTarget       uint64
	DefaultPowPlasmaTarget         uint64
	DefaultMaxPriceChangePercent   uint8
	DefaultPriceChangeDenominator  uint8

	// Economic & Emission Schedule Constants (spec/06 §1.1, §1.3)
	CoinDecimals                uint8
	OneCoin                     Uint256
	UpdateMinMomentumHeightDiff uint64
	EpochUpdateGracePeriodSec   int64
	MaxRewardEpochsPerCall      int
	NetworkZnnRewardConfig      [11]Uint256
	NetworkQsrRewardConfig      [8]Uint256
	PillarDelegationZnnSharePct uint64
	PillarProducingZnnSharePct  uint64
	SentinelZnnSharePct         uint64
	SentinelQsrSharePct         uint64
	LiquidityZnnSharePct        uint64
	LiquidityQsrSharePct        uint64
	StakeQsrSharePct            uint64

	// Pillar Contract Constants (spec/06 §3.2)
	PillarRegisterZnnAmount     Uint256
	PillarRegisterQsrBaseAmount Uint256
	PillarRegisterQsrStepAmount Uint256
	PillarEpochLockTimeSec      int64
	PillarEpochRevokeTimeSec    int64
	PillarRevokeThresholdSec    int64
	PillarNameMaxLength         int

	// Token Contract Constants (spec/06 §4)
	TokenIssueFeeZnn     Uint256
	TokenNameMaxLength   int
	TokenSymbolMaxLength int
	TokenDomainMaxLength int
	TokenMaxDecimals     uint8

	// Sentinel Contract Constants (spec/06 §5)
	SentinelRegisterZnnAmount  Uint256
	SentinelRegisterQsrAmount  Uint256
	SentinelLockTimeSec        int64
	SentinelRevokeThresholdSec int64
	SentinelMinUptimePct       uint64

	// Stake Contract Constants (spec/06 §6)
	StakeMinZnnAmount Uint256
	StakeTimeUnitSec  int64
	StakeTimeMinSec   int64
	StakeTimeMaxSec   int64

	// Accelerator Contract Constants (spec/07 §1)
	AcceleratorDurationSec            int64
	AcceleratorProjectCreationFeeZnn  Uint256
	AcceleratorProjectVotingPeriodSec int64
	AcceleratorProjectMaxZnnFunds     Uint256
	AcceleratorProjectMaxQsrFunds     Uint256
	AcceleratorQuorumPct              uint64
	AcceleratorMaxBlocksPerUpdate     int

	// Swap, Bridge & Liquidity Constants (spec/06 §1.2, spec/07 §2, §5, §6)
	SwapDecayStartEpoch               uint64
	SwapDecayTickEpochs               uint64
	SwapDecayPercentPerTick           uint64
	DefaultAdministratorDelayMomentum uint64
	DefaultSoftDelayMomentum          uint64
	DefaultUnhaltDurationMomentum     uint64
	MinGuardians                      int
	MaxGuardiansPostDP                int
	BasisPointsDenominator            uint64
}

// ProtocolParams is a strictly immutable container for all protocol constants.
// All fields are unexported so a *ProtocolParams can be shared freely across
// goroutines without locks after construction.
type ProtocolParams struct {
	cfg                ProtocolParamsConfig
	sporkAddrBound     bool
	communityAddrBound bool
}

// AlphanetParams constructs a fresh immutable *ProtocolParams with exact
// Zenon Alphanet values from spec/03, spec/04, spec/05, spec/06, spec/07, and spec/08.
func AlphanetParams() *ProtocolParams {
	accelID := [32]byte{
		0x6d, 0x2b, 0x1e, 0x6c, 0xb4, 0x02, 0x5f, 0x2f,
		0x45, 0x53, 0x3f, 0x0f, 0xe2, 0x2e, 0x9b, 0x7c,
		0xe2, 0x01, 0x4d, 0x91, 0xcc, 0x96, 0x04, 0x71,
		0x04, 0x5f, 0xa6, 0x4e, 0xee, 0x5a, 0x6b, 0xa3,
	}
	htlcID := [32]byte{
		0xce, 0xb7, 0xe3, 0x80, 0x8e, 0xf1, 0x7e, 0xa9,
		0x10, 0xad, 0xda, 0x2f, 0x3a, 0xb5, 0x47, 0xbe,
		0x4c, 0xdf, 0xb5, 0x4d, 0xe8, 0x40, 0x0c, 0xe3,
		0x68, 0x32, 0x58, 0xd0, 0x6b, 0xe1, 0x35, 0x4b,
	}
	ptlcID := [32]byte{
		0xe5, 0x9f, 0x1e, 0x97, 0xf1, 0x09, 0x6a, 0x18,
		0xc2, 0xbc, 0x84, 0x21, 0x34, 0x5b, 0x26, 0x33,
		0xb1, 0x1b, 0x83, 0x9a, 0xdb, 0x15, 0x3e, 0x96,
		0xdc, 0x65, 0x03, 0x4c, 0x95, 0xf8, 0x3f, 0x8d,
	}
	bridgeLiqID := [32]byte{
		0xdd, 0xd4, 0x34, 0x66, 0x76, 0x94, 0x61, 0xc5,
		0xb5, 0xd1, 0x09, 0xc6, 0x39, 0xda, 0x0f, 0x50,
		0xa7, 0xee, 0xb9, 0x6a, 0xd6, 0xe7, 0x27, 0x4b,
		0x19, 0x28, 0xa3, 0x5c, 0x43, 0x1d, 0x7b, 0x1b,
	}
	libp2pID := [32]byte{31: 0x01}
	dpID := [32]byte{31: 0x02}
	refundID := [32]byte{31: 0x04}
	epochTermsID := [32]byte{31: 0x07}

	cfg := ProtocolParamsConfig{
		ChainIdentifier:     1,
		AccountBlockVersion: 1,
		MomentumVersionV1:   1,
		MomentumVersionV2:   2,
		AlphanetGenesisHash: [32]byte{
			0x9e, 0x20, 0x46, 0x01, 0xd1, 0xb7, 0xb1, 0x42,
			0x7f, 0xe1, 0x2b, 0xc8, 0x26, 0x22, 0xe6, 0x10,
			0xd8, 0xa6, 0xad, 0x43, 0xc4, 0x0a, 0xbf, 0x02,
			0x0e, 0xb6, 0x6e, 0x53, 0x8b, 0xb8, 0xee, 0xb0,
		},
		CommunitySporkAddress: [20]byte{
			0x00, 0x18, 0xe1, 0x09, 0x46, 0x07, 0x81, 0x44, 0x3a, 0xda,
			0xe5, 0xf0, 0xd6, 0xa0, 0x61, 0x37, 0xd3, 0x82, 0x0b, 0x07,
		},
		InitialBridgeAdministrator: [20]byte{
			0x00, 0xca, 0xc5, 0xba, 0x09, 0x1a, 0xa6, 0xf9, 0xc0, 0xdf,
			0x54, 0xd3, 0x7d, 0x7e, 0x99, 0x80, 0x25, 0x75, 0x39, 0x32,
		},

		ReceiverMismatchEnforcementHeight:     10_109_240,
		ContractReceiveRulesEnforcementHeight: 14_567_887,
		CommunitySporkWindows: [2]HeightWindow{
			{Start: 10_109_240, End: 13_243_712},
			{Start: 14_567_887, End: 19_791_986},
		},

		ImplementedSporks: [8]SporkDef{
			{Name: "AcceleratorSpork", ID: accelID},
			{Name: "HtlcSpork", ID: htlcID},
			{Name: "PtlcSpork", ID: ptlcID},
			{Name: "BridgeAndLiquiditySpork", ID: bridgeLiqID},
			{Name: "Libp2pSpork", ID: libp2pID},
			{Name: "DynamicPlasmaSpork", ID: dpID},
			{Name: "EmbeddedRefundSpork", ID: refundID},
			{Name: "EpochRewardTermsSpork", ID: epochTermsID},
		},
		AcceleratorSporkID:        accelID,
		HtlcSporkID:               htlcID,
		PtlcSporkID:               ptlcID,
		BridgeAndLiquiditySporkID: bridgeLiqID,
		Libp2pSporkID:             libp2pID,
		DynamicPlasmaSporkID:      dpID,
		EmbeddedRefundSporkID:     refundID,
		EpochRewardTermsSporkID:   epochTermsID,
		SporkEnforcementDelay:     6,
		SporkNameMinLength:        5,
		SporkNameMaxLength:        40,
		SporkDescriptionMaxLength: 400,

		BlockTimeSec:                   10,
		NodeCount:                      30,
		RandCount:                      15,
		ElectionTickSec:                300,
		EpochDurationSec:               86_400,
		TicksPerEpoch:                  288,
		MomentumsPerEpoch:              8_640,
		RewardTickDurationInEpochs:     30,
		MaxSideChainRollback:           30,
		FinalityRollbackWindow:         360,
		RollbackCacheSize:              100,
		MaxFutureTimestampSec:          10,
		MaxUncommittedBlocksPerAccount: 500,
		MaxDescendantDepth:             10_000,
		MaxDataLength:                  16_384,
		MaxAmountDigits:                MaxAmountDigits,
		MaxMomentumContentPreDP:        100,
		MaxMomentumContentBytes:        8_388_608,
		MaxDetailedMomentumWireSize:    8_384_512,

		NonceSize:                         8,
		PoWDifficultyPerPlasma:            1_500,
		AccountBlockBasePlasma:            21_000,
		ABByteDataPlasma:                  68,
		EmbeddedSimplePlasma:              52_500,
		EmbeddedWResponsePlasma:           73_500,
		EmbeddedWDoubleResponsePlasma:     94_500,
		PillarRegisterPlasma:              105_000,
		CollectRewardPreAcceleratorPlasma: 126_000,
		CostPerFusionUnit:                 FromUint64(100_000_000),
		PlasmaPerFusionUnit:               2_100,
		FuseMinAmount:                     FromUint64(1_000_000_000),
		FuseExpirationMomentums:           3_600,

		PreDPMaxFusionUnitsPerAccount:     5_000,
		PreDPMaxFusionPlasmaForAccount:    10_500_000,
		PreDPMaxFusedAmountForAccount:     FromUint64(500_000_000_000),
		PreDPMaxPoWPlasmaForAccountBlock:  94_500,
		PreDPMaxPlasmaForAccountBlock:     10_500_000,
		PreDPMaxDifficultyForAccountBlock: 141_750_000,

		PostDPMaxFusionUnitsPerAccount:     100_000_000,
		PostDPMaxFusionPlasmaForAccount:    210_000_000_000,
		PostDPMaxFusedAmountForAccount:     FromUint64(10_000_000_000_000_000),
		PostDPMaxPoWPlasmaForAccountBlock:  210_000_000_000,
		PostDPMaxPlasmaForAccountBlock:     210_000_000_000,
		PostDPMaxDifficultyForAccountBlock: 315_000_000_000_000,

		MinResourcePrice:               1_000,
		PriceScaleFactor:               1_000,
		DefaultMaxBasePlasmaInMomentum: 4_200_000,
		MinMaxBasePlasmaInMomentum:     210_000,
		MaxMaxBasePlasmaInMomentum:     2_100_000_000,
		DefaultFusedPlasmaTarget:       1_050_000,
		DefaultPowPlasmaTarget:         1_050_000,
		DefaultMaxPriceChangePercent:   10,
		DefaultPriceChangeDenominator:  20,

		CoinDecimals:                8,
		OneCoin:                     FromUint64(100_000_000),
		UpdateMinMomentumHeightDiff: 300,
		EpochUpdateGracePeriodSec:   3_600,
		MaxRewardEpochsPerCall:      50,
		NetworkZnnRewardConfig: [11]Uint256{
			FromUint64(1_440_000_000_000),
			FromUint64(864_000_000_000),
			FromUint64(720_000_000_000),
			FromUint64(1_008_000_000_000),
			FromUint64(720_000_000_000),
			FromUint64(576_000_000_000),
			FromUint64(1_008_000_000_000),
			FromUint64(576_000_000_000),
			FromUint64(432_000_000_000),
			FromUint64(1_008_000_000_000),
			FromUint64(432_000_000_000),
		},
		NetworkQsrRewardConfig: [8]Uint256{
			FromUint64(2_000_000_000_000),
			FromUint64(2_000_000_000_000),
			FromUint64(2_000_000_000_000),
			FromUint64(2_000_000_000_000),
			FromUint64(1_500_000_000_000),
			FromUint64(1_500_000_000_000),
			FromUint64(1_500_000_000_000),
			FromUint64(500_000_000_000),
		},
		PillarDelegationZnnSharePct: 24,
		PillarProducingZnnSharePct:  50,
		SentinelZnnSharePct:         13,
		SentinelQsrSharePct:         25,
		LiquidityZnnSharePct:        13,
		LiquidityQsrSharePct:        25,
		StakeQsrSharePct:            50,

		PillarRegisterZnnAmount:     FromUint64(1_500_000_000_000),
		PillarRegisterQsrBaseAmount: FromUint64(15_000_000_000_000),
		PillarRegisterQsrStepAmount: FromUint64(1_000_000_000_000),
		PillarEpochLockTimeSec:      7_776_000,
		PillarEpochRevokeTimeSec:    604_800,
		PillarRevokeThresholdSec:    7_171_200,
		PillarNameMaxLength:         40,

		TokenIssueFeeZnn:     FromUint64(100_000_000),
		TokenNameMaxLength:   40,
		TokenSymbolMaxLength: 10,
		TokenDomainMaxLength: 128,
		TokenMaxDecimals:     18,

		SentinelRegisterZnnAmount:  FromUint64(500_000_000_000),
		SentinelRegisterQsrAmount:  FromUint64(5_000_000_000_000),
		SentinelLockTimeSec:        2_592_000,
		SentinelRevokeThresholdSec: 2_332_800,
		SentinelMinUptimePct:       90,

		StakeMinZnnAmount: FromUint64(100_000_000),
		StakeTimeUnitSec:  2_592_000,
		StakeTimeMinSec:   2_592_000,
		StakeTimeMaxSec:   31_104_000,

		AcceleratorDurationSec:            622_080_000,
		AcceleratorProjectCreationFeeZnn:  FromUint64(100_000_000),
		AcceleratorProjectVotingPeriodSec: 1_209_600,
		AcceleratorProjectMaxZnnFunds:     FromUint64(500_000_000_000),
		AcceleratorProjectMaxQsrFunds:     FromUint64(5_000_000_000_000),
		AcceleratorQuorumPct:              33,
		AcceleratorMaxBlocksPerUpdate:     40,

		SwapDecayStartEpoch:               90,
		SwapDecayTickEpochs:               30,
		SwapDecayPercentPerTick:           10,
		DefaultAdministratorDelayMomentum: 17_280,
		DefaultSoftDelayMomentum:          8_640,
		DefaultUnhaltDurationMomentum:     2_160,
		MinGuardians:                      5,
		MaxGuardiansPostDP:                30,
		BasisPointsDenominator:            10_000,
	}

	return &ProtocolParams{cfg: cfg}
}

// NewProtocolParams validates cfg and constructs a fresh immutable *ProtocolParams.
func NewProtocolParams(cfg ProtocolParamsConfig) (*ProtocolParams, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &ProtocolParams{
		cfg:                cfg,
		sporkAddrBound:     cfg.SporkAddress != [20]byte{},
		communityAddrBound: true,
	}, nil
}

// Validate enforces structural and mathematical invariants on ProtocolParamsConfig.
func (c ProtocolParamsConfig) Validate() error {
	if c.ChainIdentifier == 0 {
		return ErrInvalidProtocolParams
	}
	if c.GenesisTimestampSec < 0 {
		return fmt.Errorf("%w: GenesisTimestampSec %d must be >= 0", ErrInvalidProtocolParams, c.GenesisTimestampSec)
	}
	if c.BlockTimeSec == 0 || c.NodeCount == 0 || c.RandCount > c.NodeCount {
		return ErrInvalidProtocolParams
	}
	// ElectionTickSec is used as a divisor below, so it must be non-zero and
	// equal the exact BlockTimeSec*NodeCount product. The product is computed
	// in 128 bits so an overflowing pair cannot wrap onto ElectionTickSec
	// (to zero, panicking on the modulo below, or to a small non-zero value
	// that would otherwise be accepted) (LUP-147).
	if c.ElectionTickSec == 0 {
		return fmt.Errorf("%w: ElectionTickSec must be non-zero", ErrInvalidProtocolParams)
	}
	if hi, lo := bits.Mul64(c.BlockTimeSec, c.NodeCount); hi != 0 || lo != c.ElectionTickSec {
		return fmt.Errorf("%w: ElectionTickSec must equal BlockTimeSec*NodeCount without overflow", ErrInvalidProtocolParams)
	}
	if c.EpochDurationSec == 0 || c.EpochDurationSec%c.ElectionTickSec != 0 || c.EpochDurationSec%c.BlockTimeSec != 0 {
		return ErrInvalidProtocolParams
	}
	if c.TicksPerEpoch != c.EpochDurationSec/c.ElectionTickSec {
		return ErrInvalidProtocolParams
	}
	if c.MomentumsPerEpoch != c.EpochDurationSec/c.BlockTimeSec {
		return ErrInvalidProtocolParams
	}
	if c.RewardTickDurationInEpochs == 0 {
		return ErrInvalidProtocolParams
	}
	// A non-positive post-DynamicPlasmaSpork batch size makes pillar, sentinel
	// and stake Update() settle zero epochs per call, stalling reward
	// settlement permanently (LUP-150).
	if c.MaxRewardEpochsPerCall <= 0 {
		return fmt.Errorf("%w: MaxRewardEpochsPerCall must be > 0, got %d",
			ErrInvalidProtocolParams, c.MaxRewardEpochsPerCall)
	}
	// The momentum verifier converts this bound with uint64(MaxFutureTimestampSec);
	// a negative value converts to a huge unsigned allowance (from 1<<63 for
	// math.MinInt64 up to 1<<64-1 for -1), effectively neutralising the
	// future-timestamp check. Zero is valid and means no future drift is tolerated.
	if c.MaxFutureTimestampSec < 0 {
		return fmt.Errorf("%w: MaxFutureTimestampSec %d must be >= 0", ErrInvalidProtocolParams, c.MaxFutureTimestampSec)
	}
	// The post-DP momentum size caps are signed ints, and each is consumed
	// differently (LUP-149):
	//   - MaxMomentumContentBytes is the only cap the verifier reads. It casts
	//     it straight to uint64 (verifier/momentum.go), so 0 rejects every
	//     non-empty post-DP momentum and a negative value wraps to an
	//     effectively unlimited cap, while the producer's selector falls back
	//     to the compile-time default for any value <= 0 (pillar/selector.go).
	//     Producer and verifier would then enforce different limits.
	//   - MaxDetailedMomentumWireSize is never read by the verifier; it only
	//     sets the producer's RLP wire budget in the selector
	//     (pillar/selector.go), which silently falls back to the compile-time
	//     default when the value is <= 0, ignoring the configured cap.
	// Require both to be strictly positive so the configured caps are the ones
	// actually enforced.
	if c.MaxMomentumContentBytes <= 0 {
		return fmt.Errorf("%w: MaxMomentumContentBytes must be > 0, got %d",
			ErrInvalidProtocolParams, c.MaxMomentumContentBytes)
	}
	if c.MaxDetailedMomentumWireSize <= 0 {
		return fmt.Errorf("%w: MaxDetailedMomentumWireSize must be > 0, got %d",
			ErrInvalidProtocolParams, c.MaxDetailedMomentumWireSize)
	}
	// Signed sizing caps must be strictly positive. Per field:
	//   - MaxMomentumContentPreDP is converted with uint64(...) by the pre-DP
	//     verifier (verifyMomentumContent): a negative value wraps to an
	//     effectively unbounded cap, and zero rejects every non-empty momentum
	//     (empty momentums still pass). The block selector ignores values <= 0
	//     and falls back to PreDPMaxAccountBlocks (100), so a non-positive value
	//     would also split selector and verifier.
	//   - MaxDescendantDepth is compared directly against len(descendants) in
	//     the VM, so a non-positive value rejects every embedded call that emits
	//     a descendant.
	//   - MaxUncommittedBlocksPerAccount and MaxDataLength are validated for
	//     config consistency; their runtime paths currently use package
	//     constants (chain.MaxUncommittedBlocksPerAccount, pow.MaxDataLength).
	for _, f := range [...]struct {
		name  string
		value int
	}{
		{"MaxUncommittedBlocksPerAccount", c.MaxUncommittedBlocksPerAccount},
		{"MaxDescendantDepth", c.MaxDescendantDepth},
		{"MaxDataLength", c.MaxDataLength},
		{"MaxMomentumContentPreDP", c.MaxMomentumContentPreDP},
	} {
		if f.value <= 0 {
			return fmt.Errorf("%w: %s must be > 0, got %d", ErrInvalidProtocolParams, f.name, f.value)
		}
	}
	if c.PoWDifficultyPerPlasma == 0 || c.AccountBlockBasePlasma == 0 || c.PlasmaPerFusionUnit == 0 {
		return ErrInvalidProtocolParams
	}
	if c.CostPerFusionUnit.IsZero() || c.FuseMinAmount.IsZero() {
		return ErrInvalidProtocolParams
	}
	if c.MinResourcePrice == 0 || c.PriceScaleFactor == 0 {
		return ErrInvalidProtocolParams
	}
	if c.MinMaxBasePlasmaInMomentum == 0 || c.MinMaxBasePlasmaInMomentum > c.MaxMaxBasePlasmaInMomentum {
		return ErrInvalidProtocolParams
	}
	if c.DefaultMaxBasePlasmaInMomentum < c.MinMaxBasePlasmaInMomentum || c.DefaultMaxBasePlasmaInMomentum > c.MaxMaxBasePlasmaInMomentum {
		return ErrInvalidProtocolParams
	}
	if c.DefaultFusedPlasmaTarget < 1 || c.DefaultPowPlasmaTarget < 1 {
		return ErrInvalidProtocolParams
	}
	if c.DefaultFusedPlasmaTarget > c.DefaultMaxBasePlasmaInMomentum ||
		c.DefaultPowPlasmaTarget > c.DefaultMaxBasePlasmaInMomentum-c.DefaultFusedPlasmaTarget {
		return ErrInvalidProtocolParams
	}
	if c.DefaultMaxPriceChangePercent < 1 || c.DefaultMaxPriceChangePercent > 100 {
		return ErrInvalidProtocolParams
	}
	if c.DefaultPriceChangeDenominator < 1 || c.DefaultPriceChangeDenominator > 100 {
		return ErrInvalidProtocolParams
	}
	if c.StakeTimeUnitSec <= 0 || c.StakeTimeMinSec <= 0 || c.StakeTimeMaxSec < c.StakeTimeMinSec {
		return ErrInvalidProtocolParams
	}
	if c.StakeTimeMinSec%c.StakeTimeUnitSec != 0 || c.StakeTimeMaxSec%c.StakeTimeUnitSec != 0 {
		return ErrInvalidProtocolParams
	}
	if c.PillarEpochLockTimeSec <= 0 || c.PillarEpochRevokeTimeSec <= 0 ||
		c.PillarRevokeThresholdSec <= 0 || c.PillarRevokeThresholdSec >= c.PillarEpochLockTimeSec ||
		c.PillarEpochRevokeTimeSec != c.PillarEpochLockTimeSec-c.PillarRevokeThresholdSec {
		return ErrInvalidProtocolParams
	}
	if c.SentinelLockTimeSec <= 0 || c.SentinelRevokeThresholdSec <= 0 || c.SentinelRevokeThresholdSec >= c.SentinelLockTimeSec {
		return ErrInvalidProtocolParams
	}
	// Bound each ZNN share before summing: the shares are uint64, so an
	// unbounded field could wrap the sum modulo 2^64 back to exactly 100
	// (e.g. MaxUint64 + 101 + 0 + 0). With every share <= 100 the sum is at
	// most 400 and cannot overflow.
	znnShares := [...]struct {
		name string
		pct  uint64
	}{
		{"PillarDelegationZnnSharePct", c.PillarDelegationZnnSharePct},
		{"PillarProducingZnnSharePct", c.PillarProducingZnnSharePct},
		{"SentinelZnnSharePct", c.SentinelZnnSharePct},
		{"LiquidityZnnSharePct", c.LiquidityZnnSharePct},
	}
	for _, s := range znnShares {
		if s.pct > 100 {
			return fmt.Errorf("%w: %s = %d exceeds 100", ErrInvalidProtocolParams, s.name, s.pct)
		}
	}
	if c.PillarDelegationZnnSharePct+c.PillarProducingZnnSharePct+c.SentinelZnnSharePct+c.LiquidityZnnSharePct != 100 {
		return ErrInvalidProtocolParams
	}
	// Bound each QSR share before summing: the fields are uint64, so an
	// unchecked sum can wrap modulo 2^64 back to exactly 100 (LUP-145).
	for _, share := range [...]struct {
		name string
		pct  uint64
	}{
		{"SentinelQsrSharePct", c.SentinelQsrSharePct},
		{"LiquidityQsrSharePct", c.LiquidityQsrSharePct},
		{"StakeQsrSharePct", c.StakeQsrSharePct},
	} {
		if share.pct > 100 {
			return fmt.Errorf("%w: %s %d exceeds 100", ErrInvalidProtocolParams, share.name, share.pct)
		}
	}
	if c.SentinelQsrSharePct+c.LiquidityQsrSharePct+c.StakeQsrSharePct != 100 {
		return ErrInvalidProtocolParams
	}
	if c.BasisPointsDenominator == 0 {
		return ErrInvalidProtocolParams
	}
	if c.MinGuardians <= 0 || c.MaxGuardiansPostDP < c.MinGuardians {
		return ErrInvalidProtocolParams
	}

	expectedSporks := [8]SporkDef{
		{Name: "AcceleratorSpork", ID: c.AcceleratorSporkID},
		{Name: "HtlcSpork", ID: c.HtlcSporkID},
		{Name: "PtlcSpork", ID: c.PtlcSporkID},
		{Name: "BridgeAndLiquiditySpork", ID: c.BridgeAndLiquiditySporkID},
		{Name: "Libp2pSpork", ID: c.Libp2pSporkID},
		{Name: "DynamicPlasmaSpork", ID: c.DynamicPlasmaSporkID},
		{Name: "EmbeddedRefundSpork", ID: c.EmbeddedRefundSporkID},
		{Name: "EpochRewardTermsSpork", ID: c.EpochRewardTermsSporkID},
	}
	var zeroSporkID [32]byte
	for i, exp := range expectedSporks {
		if exp.ID == zeroSporkID {
			return ErrInvalidProtocolParams
		}
		if c.ImplementedSporks[i].Name != exp.Name || c.ImplementedSporks[i].ID != exp.ID {
			return ErrInvalidProtocolParams
		}
		for j := 0; j < i; j++ {
			if expectedSporks[j].ID == exp.ID {
				return ErrInvalidProtocolParams
			}
		}
	}
	return nil
}

// Config returns a deep value copy of the underlying ProtocolParamsConfig.
// Mutating the returned copy cannot affect p.
func (p *ProtocolParams) Config() ProtocolParamsConfig {
	return p.cfg
}

// With returns a new validated *ProtocolParams produced by applying fn to a
// copy of p's configuration. p itself is never mutated.
func (p *ProtocolParams) With(fn func(*ProtocolParamsConfig)) (*ProtocolParams, error) {
	next := p.cfg
	if fn != nil {
		fn(&next)
	}
	params, err := NewProtocolParams(next)
	if err != nil {
		return nil, err
	}
	if p.sporkAddrBound && next.SporkAddress == p.cfg.SporkAddress {
		params.sporkAddrBound = true
	}
	return params, nil
}

// WithGenesis returns a new immutable *ProtocolParams bound to the given
// genesis timestamp and genesis spork address without mutating p.
func (p *ProtocolParams) WithGenesis(genesisTimestampSec int64, sporkAddress [20]byte) *ProtocolParams {
	next := p.cfg
	next.GenesisTimestampSec = genesisTimestampSec
	next.SporkAddress = sporkAddress
	return &ProtocolParams{
		cfg:                next,
		sporkAddrBound:     true,
		communityAddrBound: p.communityAddrBound,
	}
}

// HasBoundSporkAddress reports whether SporkAddress was explicitly bound via
// WithGenesis or a non-zero ProtocolParamsConfig.SporkAddress.
func (p *ProtocolParams) HasBoundSporkAddress() bool { return p.sporkAddrBound }

// HasBoundCommunitySporkAddress reports whether CommunitySporkAddress was
// explicitly configured via NewProtocolParams / With.
func (p *ProtocolParams) HasBoundCommunitySporkAddress() bool { return p.communityAddrBound }

// ChainIdentifier returns the chain ID (1 for Alphanet).
func (p *ProtocolParams) ChainIdentifier() uint64 { return p.cfg.ChainIdentifier }

// GenesisTimestampSec returns the bound genesis Unix timestamp in seconds.
func (p *ProtocolParams) GenesisTimestampSec() int64 { return p.cfg.GenesisTimestampSec }

// SporkAddress returns the bound genesis spork address.
func (p *ProtocolParams) SporkAddress() [20]byte { return p.cfg.SporkAddress }

// CommunitySporkAddress returns the community spork address.
func (p *ProtocolParams) CommunitySporkAddress() [20]byte { return p.cfg.CommunitySporkAddress }

// StakeTimeUnitSec returns the stake duration unit in seconds (2,592,000 on Alphanet).
func (p *ProtocolParams) StakeTimeUnitSec() int64 { return p.cfg.StakeTimeUnitSec }

// ImplementedSporks returns a copy of all 8 implemented spork definitions.
func (p *ProtocolParams) ImplementedSporks() [8]SporkDef { return p.cfg.ImplementedSporks }

// IsSporkImplemented reports whether id is present in the implemented sporks registry.
func (p *ProtocolParams) IsSporkImplemented(id [32]byte) bool {
	for i := range p.cfg.ImplementedSporks {
		if p.cfg.ImplementedSporks[i].ID == id {
			return true
		}
	}
	return false
}

// IsCommunitySporkActive reports whether CommunitySporkAddress is authorized at height.
func (p *ProtocolParams) IsCommunitySporkActive(height uint64) bool {
	for i := range p.cfg.CommunitySporkWindows {
		if p.cfg.CommunitySporkWindows[i].Contains(height) {
			return true
		}
	}
	return false
}

// IsReceiverMismatchEnforced reports whether block.Address == sendBlock.ToAddress
// is enforced at frontierHeight (spec/05 §1.3: tolerated only on ChainIdentifier == 1
// strictly below ReceiverMismatchEnforcementHeight).
func (p *ProtocolParams) IsReceiverMismatchEnforced(frontierHeight uint64) bool {
	if p.cfg.ChainIdentifier == 1 && frontierHeight < p.cfg.ReceiverMismatchEnforcementHeight {
		return false
	}
	return true
}

// AreContractReceiveRulesEnforced reports whether post-14,567,887 contract receive
// and descendant verification rules apply at momentumHeight (spec/05 §1.3, §3.2).
func (p *ProtocolParams) AreContractReceiveRulesEnforced(momentumHeight uint64) bool {
	return momentumHeight >= p.cfg.ContractReceiveRulesEnforcementHeight
}

// SporkVariantKey computes the canonical 5-bit embedded contract variant index
// with downward closure (spec/05 §1.2):
// bit 0 = Accelerator, bit 1 = BridgeAndLiquidity, bit 2 = Htlc,
// bit 3 = DynamicPlasma, bit 4 = Ptlc.
// Htlc implies BridgeAndLiquidity, and BridgeAndLiquidity implies Accelerator.
func SporkVariantKey(accelerator, bridgeAndLiquidity, htlc, dynamicPlasma, ptlc bool) uint8 {
	var mask uint8
	if accelerator {
		mask |= 1 << 0
	}
	if bridgeAndLiquidity {
		mask |= 1 << 1
	}
	if htlc {
		mask |= 1 << 2
	}
	if dynamicPlasma {
		mask |= 1 << 3
	}
	if ptlc {
		mask |= 1 << 4
	}
	if mask&(1<<2) != 0 {
		mask |= 1 << 1
	}
	if mask&(1<<1) != 0 {
		mask |= 1 << 0
	}
	return mask
}

// ZnnRewardForEpoch returns total network ZNN emission for epoch (spec/06 §1.1).
func (p *ProtocolParams) ZnnRewardForEpoch(epoch uint64) Uint256 {
	tick := epoch / p.cfg.RewardTickDurationInEpochs
	last := uint64(len(p.cfg.NetworkZnnRewardConfig) - 1)
	if tick > last {
		tick = last
	}
	return p.cfg.NetworkZnnRewardConfig[tick]
}

// QsrRewardForEpoch returns total network QSR emission for epoch (spec/06 §1.1).
func (p *ProtocolParams) QsrRewardForEpoch(epoch uint64) Uint256 {
	tick := epoch / p.cfg.RewardTickDurationInEpochs
	last := uint64(len(p.cfg.NetworkQsrRewardConfig) - 1)
	if tick > last {
		tick = last
	}
	return p.cfg.NetworkQsrRewardConfig[tick]
}

// PillarRewardPerMomentum returns (delegationPerMom, producingPerMom) for epoch
// using exact truncated division (spec/06 §1.1).
func (p *ProtocolParams) PillarRewardPerMomentum(epoch uint64) (delegation, producing Uint256) {
	znn := p.ZnnRewardForEpoch(epoch)
	hundred := FromUint64(100)
	moms := FromUint64(p.cfg.MomentumsPerEpoch)

	delPool, _ := znn.MulDiv(FromUint64(p.cfg.PillarDelegationZnnSharePct), hundred)
	delegation, _, _ = delPool.DivMod(moms)

	prodPool, _ := znn.MulDiv(FromUint64(p.cfg.PillarProducingZnnSharePct), hundred)
	producing, _, _ = prodPool.DivMod(moms)
	return delegation, producing
}

// SentinelRewardForEpoch returns (znn, qsr) sentinel pool allocation for epoch (spec/06 §1.1).
func (p *ProtocolParams) SentinelRewardForEpoch(epoch uint64) (znn, qsr Uint256) {
	hundred := FromUint64(100)
	znn, _ = p.ZnnRewardForEpoch(epoch).MulDiv(FromUint64(p.cfg.SentinelZnnSharePct), hundred)
	qsr, _ = p.QsrRewardForEpoch(epoch).MulDiv(FromUint64(p.cfg.SentinelQsrSharePct), hundred)
	return znn, qsr
}

// LiquidityRewardForEpoch returns (znn, qsr) liquidity pool allocation for epoch (spec/06 §1.1).
func (p *ProtocolParams) LiquidityRewardForEpoch(epoch uint64) (znn, qsr Uint256) {
	hundred := FromUint64(100)
	znn, _ = p.ZnnRewardForEpoch(epoch).MulDiv(FromUint64(p.cfg.LiquidityZnnSharePct), hundred)
	qsr, _ = p.QsrRewardForEpoch(epoch).MulDiv(FromUint64(p.cfg.LiquidityQsrSharePct), hundred)
	return znn, qsr
}

// StakeQsrRewardForEpoch returns total QSR staking reward pool for epoch (spec/06 §1.1).
func (p *ProtocolParams) StakeQsrRewardForEpoch(epoch uint64) Uint256 {
	qsr, _ := p.QsrRewardForEpoch(epoch).MulDiv(FromUint64(p.cfg.StakeQsrSharePct), FromUint64(100))
	return qsr
}
