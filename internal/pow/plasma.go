package pow

import (
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Plasma era-gated constants (spec/04 §1.2.1, spec/06, spec/07).
const (
	AccountBlockBasePlasma        uint64 = 21_000
	ABByteDataPlasma              uint64 = 68
	EmbeddedSimplePlasma          uint64 = 52_500
	EmbeddedWResponsePlasma       uint64 = 73_500
	EmbeddedWDoubleResponsePlasma uint64 = 94_500
	PillarRegisterPlasma          uint64 = 105_000
	PreSporkCollectRewardPlasma   uint64 = 126_000

	CostPerFusionUnit   uint64 = 100_000_000   // 1 QSR (10^8 base units)
	PlasmaPerFusionUnit uint64 = 2_100         // 2,100 plasma per fused QSR unit
	FuseMinAmount       uint64 = 1_000_000_000 // 10 QSR minimum fusion
	FuseExpiration      uint64 = 3_600         // 3,600 momentums (~10 hours)
	MaxDataLength              = 16_384        // 16 KiB max AccountBlock data payload

	// Pre-DynamicPlasmaSpork caps (spec/04 §1.2.1).
	PreDPMaxFusionUnitsPerAccount     uint64 = 5_000
	PreDPMaxFusionPlasmaForAccount    uint64 = 10_500_000
	PreDPMaxFusedAmountForAccount     uint64 = 500_000_000_000
	PreDPMaxPoWPlasmaForAccountBlock  uint64 = 94_500
	PreDPMaxPlasmaForAccountBlock     uint64 = 10_500_000
	PreDPMaxDifficultyForAccountBlock uint64 = 141_750_000

	// Post-DynamicPlasmaSpork caps (spec/04 §1.2.1).
	PostDPMaxFusionUnitsPerAccount     uint64 = 100_000_000
	PostDPMaxFusionPlasmaForAccount    uint64 = 210_000_000_000
	PostDPMaxFusedAmountForAccount     uint64 = 10_000_000_000_000_000
	PostDPMaxPoWPlasmaForAccountBlock  uint64 = 210_000_000_000
	PostDPMaxPlasmaForAccountBlock     uint64 = 210_000_000_000
	PostDPMaxDifficultyForAccountBlock uint64 = 315_000_000_000_000
)

// SporkMask is the 5-bit embedded variant key evaluated at MomentumAcknowledged (spec/05 §1.2).
type SporkMask uint8

const (
	SporkBitAccelerator        SporkMask = 1 << 0 // 1
	SporkBitBridgeAndLiquidity SporkMask = 1 << 1 // 2
	SporkBitHtlc               SporkMask = 1 << 2 // 4
	SporkBitDynamicPlasma      SporkMask = 1 << 3 // 8
	SporkBitPtlc               SporkMask = 1 << 4 // 16

	sporkMaskAll uint8 = 0x1f
)

// Exact VM/Verifier sentinel errors matching spec/05 §2.1 & §2.2.
var (
	ErrContractDoesntExist    = errors.New("contract doesn't exist")
	ErrContractMethodNotFound = errors.New("method not found in the abi")
	ErrABDataTooBig           = errors.New("account-block data field is too big")
	ErrABTypeUnsupported      = errors.New("account-block type is not supported")
)

// NormalizeSporkMask masks unused high bits and enforces the mandatory 5-bit
// spork implication ladder downward closure (spec/05 §1.2):
//   - HtlcSpork (4) implies BridgeAndLiquiditySpork (2)
//   - BridgeAndLiquiditySpork (2) implies AcceleratorSpork (1)
func NormalizeSporkMask(mask uint8) uint8 {
	mask &= sporkMaskAll
	if mask&uint8(SporkBitHtlc) != 0 {
		mask |= uint8(SporkBitBridgeAndLiquidity)
	}
	if mask&uint8(SporkBitBridgeAndLiquidity) != 0 {
		mask |= uint8(SporkBitAccelerator)
	}
	return mask
}

// MaxFusionUnitsPerAccount returns the era-gated maximum QSR fusion units per account.
func MaxFusionUnitsPerAccount(isDP bool) uint64 {
	if isDP {
		return PostDPMaxFusionUnitsPerAccount
	}
	return PreDPMaxFusionUnitsPerAccount
}

// MaxFusionPlasmaForAccount returns the era-gated maximum fusion plasma per account.
func MaxFusionPlasmaForAccount(isDP bool) uint64 {
	if isDP {
		return PostDPMaxFusionPlasmaForAccount
	}
	return PreDPMaxFusionPlasmaForAccount
}

// MaxFusedAmountForAccount returns the era-gated maximum fused QSR amount per account.
func MaxFusedAmountForAccount(isDP bool) uint64 {
	if isDP {
		return PostDPMaxFusedAmountForAccount
	}
	return PreDPMaxFusedAmountForAccount
}

// MaxPoWPlasmaForAccountBlock returns the era-gated maximum PoW plasma per account block.
func MaxPoWPlasmaForAccountBlock(isDP bool) uint64 {
	if isDP {
		return PostDPMaxPoWPlasmaForAccountBlock
	}
	return PreDPMaxPoWPlasmaForAccountBlock
}

// MaxPlasmaForAccountBlock returns the era-gated maximum total plasma per account block.
func MaxPlasmaForAccountBlock(isDP bool) uint64 {
	if isDP {
		return PostDPMaxPlasmaForAccountBlock
	}
	return PreDPMaxPlasmaForAccountBlock
}

// MaxDifficultyForAccountBlock returns the era-gated maximum PoW difficulty per account block.
func MaxDifficultyForAccountBlock(isDP bool) uint64 {
	if isDP {
		return PostDPMaxDifficultyForAccountBlock
	}
	return PreDPMaxDifficultyForAccountBlock
}

// FusionPlasmaForQsr computes min(MaxFusionPlasmaForAccount(isDP), floor(fusedQsr / CostPerFusionUnit) * PlasmaPerFusionUnit)
// without overflow even for arbitrary 256-bit fusedQsr values.
func FusionPlasmaForQsr(fusedQsr common.Uint256, isDP bool) uint64 {
	units, _, _ := fusedQsr.DivMod(common.FromUint64(CostPerFusionUnit))
	maxUnits := MaxFusionUnitsPerAccount(isDP)
	u, ok := units.Uint64()
	if !ok || u >= maxUnits {
		return MaxFusionPlasmaForAccount(isDP)
	}
	return u * PlasmaPerFusionUnit
}

// AvailableFusionPlasma returns the remaining fusion plasma available to an account
// given its beneficiary fused QSR and already-spent rolling chain plasma (saturated at 0).
func AvailableFusionPlasma(fusedQsr, usedChainPlasma common.Uint256, isDP bool) uint64 {
	maxPlasma := FusionPlasmaForQsr(fusedQsr, isDP)
	used, ok := usedChainPlasma.Uint64()
	if !ok || used >= maxPlasma {
		return 0
	}
	return maxPlasma - used
}

// PoWPlasma converts a PoW difficulty into capped PoW plasma:
// min(MaxPoWPlasmaForAccountBlock(isDP), difficulty / PoWDifficultyPerPlasma).
func PoWPlasma(difficulty uint64, isDP bool) uint64 {
	p := difficulty / PoWDifficultyPerPlasma
	capVal := MaxPoWPlasmaForAccountBlock(isDP)
	if p > capVal {
		return capVal
	}
	return p
}

// Canonical 4-byte FIPS-202 SHA3-256 method selectors across all 12 embedded contracts
// (spec/06 and spec/07). Every constant is verified against crypto.SHA3256 in pow_test.go.
var (
	// Shared ABICommon methods
	selCollectReward = [4]byte{0xaf, 0x43, 0xd3, 0xf0} // CollectReward()
	selDepositQsr    = [4]byte{0xd4, 0x95, 0x77, 0xf4} // DepositQsr()
	selWithdrawQsr   = [4]byte{0xb3, 0xd6, 0x58, 0xfd} // WithdrawQsr()
	selUpdate        = [4]byte{0x20, 0x09, 0x3e, 0xa6} // Update()
	selDonate        = [4]byte{0xcb, 0x7f, 0x8b, 0x2a} // Donate()

	// PlasmaContract
	selPlasmaFuse         = [4]byte{0x5a, 0xc9, 0x42, 0xe8} // Fuse(address)
	selPlasmaCancelFuse   = [4]byte{0xf9, 0xca, 0x9d, 0xc3} // CancelFuse(hash)
	selPlasmaSetVariables = [4]byte{0x15, 0xdb, 0x38, 0x94} // SetVariables(uint64,uint64,uint64,uint8,uint8)

	// PillarContract
	selPillarRegister       = [4]byte{0x64, 0x4d, 0xe9, 0x27} // Register(string,address,address,uint8,uint8)
	selPillarRegisterLegacy = [4]byte{0xe4, 0x58, 0x82, 0x07} // RegisterLegacy(string,address,address,uint8,uint8,string,string)
	selPillarUpdatePillar   = [4]byte{0xde, 0x0a, 0xe3, 0x4b} // UpdatePillar(string,address,address,uint8,uint8)
	selPillarRevoke         = [4]byte{0x95, 0x63, 0x13, 0x06} // Revoke(string)
	selPillarDelegate       = [4]byte{0x7c, 0x2d, 0x5d, 0x6e} // Delegate(string)
	selPillarUndelegate     = [4]byte{0x7e, 0x89, 0x52, 0xc8} // Undelegate()

	// TokenContract
	selTokenIssue  = [4]byte{0xbc, 0x41, 0x0b, 0x91} // IssueToken(string,string,string,uint256,uint256,uint8,bool,bool,bool)
	selTokenMint   = [4]byte{0xcd, 0x70, 0xf9, 0xbc} // Mint(tokenStandard,uint256,address)
	selTokenBurn   = [4]byte{0x33, 0x95, 0xab, 0x94} // Burn()
	selTokenUpdate = [4]byte{0x2a, 0x3c, 0xf3, 0x2c} // UpdateToken(tokenStandard,address,bool,bool)

	// SentinelContract
	selSentinelRegister = [4]byte{0x4d, 0xd2, 0x35, 0x17} // Register()
	selSentinelRevoke   = [4]byte{0x58, 0x36, 0x3e, 0x24} // Revoke()

	// StakeContract
	selStakeStake  = [4]byte{0xd8, 0x02, 0x84, 0x5a} // Stake(int64)
	selStakeCancel = [4]byte{0x5a, 0x92, 0xfe, 0x32} // Cancel(hash)

	// SporkContract
	selSporkCreate   = [4]byte{0xb6, 0x02, 0xe3, 0x11} // CreateSpork(string,string)
	selSporkActivate = [4]byte{0x25, 0xc5, 0x4e, 0x96} // ActivateSpork(hash)

	// SwapContract
	selSwapRetrieveAssets = [4]byte{0x47, 0xf1, 0x2c, 0x81} // RetrieveAssets(string,string)

	// AcceleratorContract
	selAccelCreateProject     = [4]byte{0x77, 0xc0, 0x44, 0xb6} // CreateProject(string,string,string,uint256,uint256)
	selAccelAddPhase          = [4]byte{0xc7, 0xe1, 0x3d, 0xdc} // AddPhase(hash,string,string,string,uint256,uint256)
	selAccelUpdatePhase       = [4]byte{0xc1, 0xd7, 0xd3, 0x23} // UpdatePhase(hash,string,string,string,uint256,uint256)
	selAccelVoteByName        = [4]byte{0x5c, 0x6c, 0x10, 0x64} // VoteByName(hash,string,uint8)
	selAccelVoteByProdAddress = [4]byte{0x90, 0xed, 0x00, 0x1c} // VoteByProdAddress(hash,uint8)

	// HtlcContract & shared Reclaim/Unlock selectors
	selHtlcCreate           = [4]byte{0x5c, 0x7e, 0x71, 0x10} // Create(address,int64,uint8,uint8,bytes)
	selReclaim              = [4]byte{0x7e, 0x00, 0x3c, 0x8d} // Reclaim(hash)
	selUnlock               = [4]byte{0xd3, 0x37, 0x91, 0xd3} // Unlock(hash,bytes)
	selHtlcDenyProxyUnlock  = [4]byte{0xe1, 0x7c, 0x39, 0xed} // DenyProxyUnlock()
	selHtlcAllowProxyUnlock = [4]byte{0x57, 0x75, 0x8f, 0x10} // AllowProxyUnlock()

	// PtlcContract
	selPtlcCreate                = [4]byte{0x22, 0xce, 0xc8, 0xee} // Create(int64,uint8,bytes,address)
	selPtlcCreateWithReclaimLock = [4]byte{0x58, 0x9d, 0x76, 0x0a} // CreateWithReclaimLock(int64,uint8,bytes,address,uint8,bytes)
	selPtlcProxyUnlock           = [4]byte{0x8b, 0xff, 0xc2, 0x16} // ProxyUnlock(hash,address,bytes)
	selPtlcReclaimWithSignature  = [4]byte{0x98, 0x5e, 0x59, 0x4e} // ReclaimWithSignature(hash,bytes)

	// BridgeContract & shared Security/Governance selectors
	selBridgeWrapToken            = [4]byte{0x61, 0xd2, 0x24, 0xbc} // WrapToken(uint32,uint32,string)
	selBridgeUpdateWrapRequest    = [4]byte{0xd4, 0xbb, 0x11, 0xc0} // UpdateWrapRequest(hash,string)
	selBridgeSetNetwork           = [4]byte{0xe4, 0xf0, 0xc6, 0x39} // SetNetwork(uint32,uint32,string,string,string)
	selBridgeRemoveNetwork        = [4]byte{0x3d, 0x36, 0xaa, 0xc1} // RemoveNetwork(uint32,uint32)
	selBridgeSetTokenPair         = [4]byte{0xd5, 0x29, 0x24, 0x76} // SetTokenPair(uint32,uint32,tokenStandard,string,bool,bool,bool,uint256,uint32,uint32,string)
	selBridgeSetNetworkMetadata   = [4]byte{0xeb, 0xea, 0x44, 0x02} // SetNetworkMetadata(uint32,uint32,string)
	selBridgeRemoveTokenPair      = [4]byte{0xb4, 0x97, 0xbf, 0x39} // RemoveTokenPair(uint32,uint32,tokenStandard,string)
	selBridgeHalt                 = [4]byte{0x72, 0x33, 0x4d, 0x21} // Halt(string)
	selBridgeUnhalt               = [4]byte{0x3a, 0x16, 0xf2, 0x0e} // Unhalt()
	selEmergency                  = [4]byte{0xfa, 0x4b, 0xa1, 0x5f} // Emergency()
	selBridgeChangeTssECDSAPubKey = [4]byte{0x15, 0xa0, 0xc6, 0x41} // ChangeTssECDSAPubKey(string,string,string)
	selChangeAdministrator        = [4]byte{0x4f, 0x6b, 0xef, 0x7c} // ChangeAdministrator(address)
	selProposeAdministrator       = [4]byte{0x1c, 0xa3, 0x13, 0xbd} // ProposeAdministrator(address)
	selBridgeSetAllowKeyGen       = [4]byte{0x4b, 0x9b, 0x3e, 0xcb} // SetAllowKeyGen(bool)
	selBridgeSetBridgeMetadata    = [4]byte{0x96, 0xbe, 0x29, 0xe3} // SetBridgeMetadata(string)
	selBridgeUnwrapToken          = [4]byte{0xb6, 0x06, 0x94, 0x01} // UnwrapToken(uint32,uint32,hash,uint32,address,string,uint256,string)
	selBridgeRevokeUnwrapRequest  = [4]byte{0xfa, 0x7c, 0x7f, 0x3d} // RevokeUnwrapRequest(hash,uint32)
	selBridgeRedeem               = [4]byte{0xd4, 0xe0, 0x6c, 0x79} // Redeem(hash,uint32)
	selNominateGuardians          = [4]byte{0x68, 0x8a, 0xc6, 0x08} // NominateGuardians(address[])
	selBridgeSetOrchestratorInfo  = [4]byte{0xee, 0xd6, 0x98, 0x56} // SetOrchestratorInfo(uint64,uint32,uint32,uint32)

	// LiquidityContract
	selLiquidityFund               = [4]byte{0x91, 0x2f, 0x3c, 0x3f} // Fund(uint256,uint256)
	selLiquidityBurnZnn            = [4]byte{0x09, 0x6b, 0x75, 0xa4} // BurnZnn(uint256)
	selLiquiditySetTokenTuple      = [4]byte{0xf0, 0xad, 0x68, 0xdb} // SetTokenTuple(string[],uint32[],uint32[],uint256[])
	selLiquidityStake              = [4]byte{0x07, 0x1f, 0xa1, 0x16} // LiquidityStake(int64)
	selLiquidityCancelStake        = [4]byte{0xb8, 0xef, 0xc3, 0x7c} // CancelLiquidityStake(hash)
	selLiquidityUnlockStakeEntries = [4]byte{0x61, 0x66, 0x43, 0xca} // UnlockLiquidityStakeEntries()
	selLiquiditySetAdditionalRew   = [4]byte{0xa8, 0xfb, 0xfe, 0x56} // SetAdditionalReward(uint256,uint256)
	selLiquiditySetIsHalted        = [4]byte{0x46, 0x49, 0xfe, 0x91} // SetIsHalted(bool)
)

// GetBasePlasmaForAccountBlock computes the canonical base plasma required for block
// under the given 5-bit sporkMask (normalized via NormalizeSporkMask per spec/05 §1.2).
//
// Rules (spec/04 §1.2.1, spec/05 §1.2, spec/06, spec/07, P2-11):
//   - Embedded sender (types.IsEmbeddedAddress(block.Address)): 0.
//   - Receive blocks (block.IsReceiveBlock(), types 1, 3, 5): AccountBlockBasePlasma (21,000).
//   - Non-receive to user address: 21,000 + len(Data)*68 (ErrABDataTooBig if len(Data) > 16,384).
//   - Non-receive to embedded contract: resolve contract & method tier FIRST under
//     normalized sporkMask, then enforce len(Data) <= 16,384 and add (len(Data)-4)*68
//     when DynamicPlasmaSpork (bit 8) is active and len(Data) > 4.
func GetBasePlasmaForAccountBlock(block *nom.AccountBlock, sporkMask uint8) (uint64, error) {
	if block == nil {
		return 0, nom.ErrNilAccountBlock
	}
	if types.IsEmbeddedAddress(block.Address) {
		return 0, nil
	}
	if block.IsReceiveBlock() {
		return AccountBlockBasePlasma, nil
	}

	if !types.IsEmbeddedAddress(block.ToAddress) {
		if len(block.Data) > MaxDataLength {
			return 0, ErrABDataTooBig
		}
		return AccountBlockBasePlasma + uint64(len(block.Data))*ABByteDataPlasma, nil
	}

	norm := NormalizeSporkMask(sporkMask)
	isDP := norm&uint8(SporkBitDynamicPlasma) != 0

	// Resolve contract deployment and method selector BEFORE checking post-DP MaxDataLength.
	base, err := embeddedMethodBasePlasma(block.ToAddress, block.Data, norm)
	if err != nil {
		return 0, err
	}
	if isDP && len(block.Data) > MaxDataLength {
		return 0, ErrABDataTooBig
	}
	if isDP && len(block.Data) > 4 {
		base += uint64(len(block.Data)-4) * ABByteDataPlasma
	}
	return base, nil
}

func embeddedMethodBasePlasma(contract types.Address, data []byte, normMask uint8) (uint64, error) {
	hasAccel := normMask&uint8(SporkBitAccelerator) != 0
	hasBridgeLiq := normMask&uint8(SporkBitBridgeAndLiquidity) != 0
	hasHtlc := normMask&uint8(SporkBitHtlc) != 0
	hasDP := normMask&uint8(SporkBitDynamicPlasma) != 0
	hasPtlc := normMask&uint8(SporkBitPtlc) != 0

	// Validate contract deployment status before inspecting method selector so
	// absent or unactivated contracts always return ErrContractDoesntExist.
	switch contract {
	case types.PlasmaContract,
		types.PillarContract,
		types.TokenContract,
		types.SentinelContract,
		types.StakeContract,
		types.SporkContract,
		types.SwapContract,
		types.AcceleratorContract,
		types.LiquidityContract:
		// Deployed from Genesis.
	case types.HtlcContract:
		if !hasHtlc {
			return 0, ErrContractDoesntExist
		}
	case types.PtlcContract:
		if !hasPtlc {
			return 0, ErrContractDoesntExist
		}
	case types.BridgeContract:
		if !hasBridgeLiq {
			return 0, ErrContractDoesntExist
		}
	default:
		return 0, ErrContractDoesntExist
	}

	if len(data) < 4 {
		return 0, ErrContractMethodNotFound
	}
	var sel [4]byte
	copy(sel[:], data[:4])

	switch contract {
	case types.PlasmaContract:
		switch sel {
		case selPlasmaFuse:
			return EmbeddedSimplePlasma, nil
		case selPlasmaCancelFuse:
			return EmbeddedWResponsePlasma, nil
		case selPlasmaSetVariables:
			if hasDP {
				return EmbeddedSimplePlasma, nil
			}
		}

	case types.PillarContract:
		switch sel {
		case selPillarRegister, selPillarRegisterLegacy:
			return PillarRegisterPlasma, nil
		case selPillarRevoke, selWithdrawQsr:
			return EmbeddedWResponsePlasma, nil
		case selCollectReward:
			if hasAccel {
				return EmbeddedSimplePlasma, nil
			}
			return PreSporkCollectRewardPlasma, nil
		case selPillarUpdatePillar, selPillarDelegate, selPillarUndelegate, selDepositQsr, selUpdate:
			return EmbeddedSimplePlasma, nil
		}

	case types.TokenContract:
		switch sel {
		case selTokenIssue, selTokenMint:
			return EmbeddedWResponsePlasma, nil
		case selTokenBurn, selTokenUpdate:
			return EmbeddedSimplePlasma, nil
		}

	case types.SentinelContract:
		switch sel {
		case selSentinelRevoke:
			return EmbeddedWDoubleResponsePlasma, nil
		case selWithdrawQsr:
			return EmbeddedWResponsePlasma, nil
		case selCollectReward:
			if hasAccel {
				return EmbeddedSimplePlasma, nil
			}
			return PreSporkCollectRewardPlasma, nil
		case selSentinelRegister, selDepositQsr, selUpdate:
			return EmbeddedSimplePlasma, nil
		}

	case types.StakeContract:
		switch sel {
		case selStakeCancel:
			return EmbeddedWResponsePlasma, nil
		case selCollectReward:
			if hasAccel {
				return EmbeddedSimplePlasma, nil
			}
			return PreSporkCollectRewardPlasma, nil
		case selStakeStake, selUpdate:
			return EmbeddedSimplePlasma, nil
		}

	case types.SporkContract:
		switch sel {
		case selSporkCreate, selSporkActivate:
			return EmbeddedSimplePlasma, nil
		}

	case types.SwapContract:
		if sel == selSwapRetrieveAssets {
			return EmbeddedWDoubleResponsePlasma, nil
		}

	case types.AcceleratorContract:
		if sel == selDonate {
			return EmbeddedSimplePlasma, nil
		}
		if hasAccel {
			switch sel {
			case selUpdate:
				return EmbeddedWResponsePlasma, nil
			case selAccelCreateProject, selAccelAddPhase, selAccelUpdatePhase,
				selAccelVoteByName, selAccelVoteByProdAddress:
				return EmbeddedSimplePlasma, nil
			}
		}

	case types.HtlcContract:
		switch sel {
		case selReclaim, selUnlock:
			return EmbeddedWResponsePlasma, nil
		case selHtlcCreate, selHtlcDenyProxyUnlock, selHtlcAllowProxyUnlock:
			return EmbeddedSimplePlasma, nil
		}

	case types.PtlcContract:
		switch sel {
		case selUnlock, selPtlcProxyUnlock, selReclaim, selPtlcReclaimWithSignature:
			return EmbeddedWResponsePlasma, nil
		case selPtlcCreate, selPtlcCreateWithReclaimLock:
			return EmbeddedSimplePlasma, nil
		}

	case types.BridgeContract:
		switch sel {
		case selBridgeRedeem:
			return EmbeddedWResponsePlasma, nil
		case selBridgeWrapToken, selBridgeUpdateWrapRequest, selBridgeSetNetwork,
			selBridgeRemoveNetwork, selBridgeSetTokenPair, selBridgeSetNetworkMetadata,
			selBridgeRemoveTokenPair, selBridgeHalt, selBridgeUnhalt, selEmergency,
			selBridgeChangeTssECDSAPubKey, selChangeAdministrator, selProposeAdministrator,
			selBridgeSetAllowKeyGen, selBridgeSetBridgeMetadata, selBridgeUnwrapToken,
			selBridgeRevokeUnwrapRequest, selNominateGuardians, selBridgeSetOrchestratorInfo:
			return EmbeddedSimplePlasma, nil
		}

	case types.LiquidityContract:
		switch sel {
		case selUpdate, selDonate:
			return EmbeddedSimplePlasma, nil
		case selLiquidityFund, selLiquidityBurnZnn:
			if hasAccel {
				return EmbeddedSimplePlasma, nil
			}
		case selLiquidityCancelStake:
			if hasBridgeLiq {
				return EmbeddedWResponsePlasma, nil
			}
		case selCollectReward:
			if hasBridgeLiq {
				return EmbeddedWDoubleResponsePlasma, nil
			}
		case selLiquiditySetTokenTuple, selLiquidityStake, selLiquidityUnlockStakeEntries,
			selLiquiditySetAdditionalRew, selLiquiditySetIsHalted, selChangeAdministrator,
			selProposeAdministrator, selNominateGuardians, selEmergency:
			if hasBridgeLiq {
				return EmbeddedSimplePlasma, nil
			}
		}
	}

	return 0, ErrContractMethodNotFound
}
