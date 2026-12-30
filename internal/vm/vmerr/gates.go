package vmerr

import (
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Hardcoded mainnet height gates (spec/05 §1.3).
const (
	// ReceiverMismatchEnforcementHeight is the mainnet momentum height at which
	// block.Address != sendBlock.ToAddress on receives becomes strictly rejected
	// with ErrABFromBlockReceiverMismatch.
	ReceiverMismatchEnforcementHeight uint64 = 10_109_240

	// ContractReceiveRulesHeight is the momentum height at which
	// AccountBlockTransactionInMomentum enables contractReceiveRules = true
	// (zero BasePlasma/TotalPlasma on ContractReceive, full descendant verification).
	ContractReceiveRulesHeight uint64 = 14_567_887

	// CommunitySporkWindow1Start / End define mainnet half-open Window 1: [10,109,240, 13,243,712).
	CommunitySporkWindow1Start uint64 = 10_109_240
	CommunitySporkWindow1End   uint64 = 13_243_712

	// CommunitySporkWindow2Start / End define mainnet half-open Window 2: [14,567,887, 19,791,986).
	CommunitySporkWindow2Start uint64 = 14_567_887
	CommunitySporkWindow2End   uint64 = 19_791_986
)

// CommunitySporkAddress is the community governance address
// (z1qqvwzz2xq7q5gwk6uhcddgrpxlfcyzc8rsu82s) authorized in SporkContract and
// Plasma.SetVariables during the two mainnet CommunitySpork windows (spec/05 §1.3).
var CommunitySporkAddress = types.CommunitySporkAddress

// IsCommunitySporkWindowActive reports whether CommunitySporkAddress is active
// at height using the canonical half-open windows [10,109,240, 13,243,712) and
// [14,567,887, 19,791,986). Windows apply regardless of chainID.
func IsCommunitySporkWindowActive(chainID, height uint64) bool {
	_ = chainID
	return (height >= CommunitySporkWindow1Start && height < CommunitySporkWindow1End) ||
		(height >= CommunitySporkWindow2Start && height < CommunitySporkWindow2End)
}

// IsCommunitySporkWindowActiveWithParams reports whether CommunitySporkAddress
// is active at height using the injected ProtocolParams (falling back to
// Alphanet chainID == 1 defaults if params is nil).
func IsCommunitySporkWindowActiveWithParams(params *common.ProtocolParams, height uint64) bool {
	if params == nil {
		return IsCommunitySporkWindowActive(1, height)
	}
	return params.IsCommunitySporkActive(height)
}

// AllowReceiverMismatch reports whether block.Address != sendBlock.ToAddress is
// tolerated on receive blocks at frontierHeight on chainID (spec/05 §1.3:
// true only when chainID == 1 && frontierHeight < 10,109,240).
func AllowReceiverMismatch(chainID, frontierHeight uint64) bool {
	return chainID == 1 && frontierHeight < ReceiverMismatchEnforcementHeight
}

// AllowReceiverMismatchWithParams reports whether receiver mismatch is tolerated
// at frontierHeight using the injected ProtocolParams (falling back to Alphanet
// defaults if params is nil).
func AllowReceiverMismatchWithParams(params *common.ProtocolParams, frontierHeight uint64) bool {
	if params == nil {
		return AllowReceiverMismatch(1, frontierHeight)
	}
	return !params.IsReceiverMismatchEnforced(frontierHeight)
}

// ContractReceiveRulesActive reports whether post-14,567,887 contract receive
// and descendant verification rules apply at momentumHeight (spec/05 §1.3, §3.2).
func ContractReceiveRulesActive(momentumHeight uint64) bool {
	return momentumHeight >= ContractReceiveRulesHeight
}

// ContractReceiveRulesActiveWithParams reports whether contract receive rules
// apply at momentumHeight using the injected ProtocolParams (falling back to
// Alphanet defaults if params is nil).
func ContractReceiveRulesActiveWithParams(params *common.ProtocolParams, momentumHeight uint64) bool {
	if params == nil {
		return ContractReceiveRulesActive(momentumHeight)
	}
	return params.AreContractReceiveRulesEnforced(momentumHeight)
}
