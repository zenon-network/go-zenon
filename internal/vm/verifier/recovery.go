// Package verifier implements the Layer 6 consensus verifiers for AccountBlock,
// AccountBlockTransaction, MomentumStatic, Momentum, and MomentumTransaction,
// plus EmbeddedRefundSpork recovery height resolution and Stage-2 stateless
// cryptographic pre-verification caches (spec/02 §4.2, spec/05 §3).
package verifier

import (
	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// sporkInfoStoragePrefix is the 1-byte key prefix for SporkInfo inside
// SporkContract storage ([0x01] || sporkId[32], spec/06 §7).
const sporkInfoStoragePrefix byte = 0x01

var defaultAlphanetParams = common.AlphanetParams()

// isSporkActiveAtHeight reports whether sporkID is active and enforced at
// canonical momentum height h according to ms (requiring BOTH that the spork
// activation landed at or before h AND EnforcementHeight <= h; Phase 2 Finding 3).
//
// Per spec/05 §1.2, sporks are NEVER active at height <= 1.
func isSporkActiveAtHeight(ms *chain.MomentumStore, height uint64, sporkID types.Hash) (bool, error) {
	if height <= 1 || ms == nil {
		return false, nil
	}
	return ms.IsSporkActiveAtHeight(sporkID, height)
}

// sporkMaskAtHeight computes the canonical 5-bit embedded contract variant mask
// with downward closure at canonical momentum height h (spec/05 §1.2), routing
// spork IDs through params and evaluating spork state as of height h (Phase 2
// Finding 3). Always returns 0 when height <= 1.
func sporkMaskAtHeight(ms *chain.MomentumStore, height uint64, params *common.ProtocolParams) (uint8, error) {
	if height <= 1 || ms == nil {
		return 0, nil
	}
	if params == nil {
		params = defaultAlphanetParams
	}
	return ms.SporkMaskAtHeight(height, params)
}

// EmbeddedRefundRecoveryHeight performs a binary search over canonical momentum
// heights [sendConfHeight .. frontier] in ms to find the earliest height at
// which EmbeddedRefundSpork is active (spec/05 §3.1 #7).
//
// Used to validate the MomentumAcknowledged height of a ContractReceive that
// recovers an embedded Token.Burn() (0x3395ab94) call confirmed prior to
// EmbeddedRefundSpork activation.
//
// Returns (0, false, nil) if sendConfHeight == 0, sendConfHeight > frontier, or
// EmbeddedRefundSpork is not yet active at frontier.
func EmbeddedRefundRecoveryHeight(ms *chain.MomentumStore, sendConfHeight uint64) (uint64, bool, error) {
	return EmbeddedRefundRecoveryHeightWithParams(ms, sendConfHeight, nil)
}

// EmbeddedRefundRecoveryHeightWithParams performs the same recovery-height
// binary search using the EmbeddedRefundSporkID configured in params.
func EmbeddedRefundRecoveryHeightWithParams(ms *chain.MomentumStore, sendConfHeight uint64, params *common.ProtocolParams) (uint64, bool, error) {
	if ms == nil {
		return 0, false, chain.ErrNilStore
	}
	if params == nil {
		params = defaultAlphanetParams
	}
	refundSporkID := types.Hash(params.Config().EmbeddedRefundSporkID)
	frontierHH, err := ms.Identifier()
	if err != nil {
		return 0, false, err
	}
	if frontierHH.Height == 0 || sendConfHeight == 0 || sendConfHeight > frontierHH.Height {
		return 0, false, nil
	}
	return EmbeddedRefundRecoveryHeightWithChecker(sendConfHeight, frontierHH.Height, func(h uint64) (bool, error) {
		return isSporkActiveAtHeight(ms, h, refundSporkID)
	})
}

// EmbeddedRefundRecoveryHeightWithChecker executes the exact monotonic binary
// search over [sendConfHeight .. frontierHeight] using isActive(height) to find
// the smallest height h in [sendConfHeight .. frontierHeight] where isActive(h)
// is true.
func EmbeddedRefundRecoveryHeightWithChecker(
	sendConfHeight, frontierHeight uint64,
	isActive func(height uint64) (bool, error),
) (uint64, bool, error) {
	if isActive == nil {
		return 0, false, chain.ErrNilStore
	}
	if frontierHeight == 0 || sendConfHeight == 0 || sendConfHeight > frontierHeight {
		return 0, false, nil
	}

	// Fast fail if EmbeddedRefundSpork is not yet active at the frontier.
	activeAtFrontier, err := isActive(frontierHeight)
	if err != nil {
		return 0, false, err
	}
	if !activeAtFrontier {
		return 0, false, nil
	}

	lo := sendConfHeight
	hi := frontierHeight
	var earliest uint64
	found := false

	for lo <= hi {
		mid := lo + (hi-lo)/2
		active, err := isActive(mid)
		if err != nil {
			return 0, false, err
		}
		if active {
			earliest = mid
			found = true
			if mid == 0 {
				break
			}
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	return earliest, found, nil
}
