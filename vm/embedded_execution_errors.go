package vm

import (
	"errors"

	"github.com/zenon-network/go-zenon/vm/constants"
)

// deterministicEmbeddedExecutionErrors is the positive allowlist of embedded
// contract and descendant-send refusals. Raw storage, ABI/corruption and unknown
// errors are deliberately absent: they say nothing about whether another healthy
// node must produce the same result. TestDeterministicEmbeddedErrorsListsEverySentinel
// keeps this list complete for the sentinels declared in vm/constants/errors.go.
var deterministicEmbeddedExecutionErrors = []error{
	constants.ErrNothingToWithdraw,
	constants.ErrNotEnoughDepositedQsr,
	constants.ErrInvalidTokenOrAmount,
	constants.ErrNotContractAddress,
	constants.ErrContractDoesntExist,
	constants.ErrContractMethodNotFound,
	constants.ErrDataNonExistent,
	constants.ErrUnpackError,
	constants.ErrInsufficientBalance,
	constants.ErrPermissionDenied,
	constants.ErrInvalidArguments,
	constants.ErrInvalidB64Decode,
	constants.ErrForbiddenParam,
	constants.ErrNotEnoughSlots,
	constants.ReclaimNotDue,
	constants.ErrInvalidExpirationTime,
	constants.ErrExpired,
	constants.ErrUpdateTooRecent,
	constants.ErrEpochUpdateTooRecent,
	constants.ErrAcceleratorEnded,
	constants.ErrAcceleratorInvalidFunds,
	constants.ErrInvalidDescription,
	constants.ErrInvalidName,
	constants.ErrNotUnique,
	constants.ErrNotActive,
	constants.ErrIDNotUnique,
	constants.ErrTokenInvalidText,
	constants.ErrTokenInvalidAmount,
	constants.RevokeNotDue,
	constants.ErrStakeAlreadyRevoked,
	constants.ErrInvalidStakingPeriod,
	constants.ErrBlockPlasmaLimitReached,
	constants.ErrNotEnoughPlasma,
	constants.ErrNotEnoughTotalPlasma,
	constants.ErrInvalidSwapCode,
	constants.ErrInvalidSignature,
	constants.ErrAlreadyRevoked,
	constants.ErrAlreadyRegistered,
	constants.ErrAlreadyActivated,
	constants.ErrInvalidHashType,
	constants.ErrInvalidHashDigest,
	constants.ErrInvalidPreimage,
	constants.ErrInvalidPointType,
	constants.ErrInvalidPointLock,
	constants.ErrInvalidPointSignature,
	constants.ErrInvalidPointScalar,
	constants.ErrInvalidDestination,
	constants.ErrReclaimSignatureRequired,
	constants.ErrNoReclaimLock,
	constants.ErrUnknownNetwork,
	constants.ErrInvalidToAddress,
	constants.ErrBridgeNotInitialized,
	constants.ErrOrchestratorNotInitialized,
	constants.ErrTokenNotBridgeable,
	constants.ErrNotGuardian,
	constants.ErrTokenNotRedeemable,
	constants.ErrBridgeHalted,
	constants.ErrInvalidRedeemPeriod,
	constants.ErrInvalidRedeemRequest,
	constants.ErrInvalidTransactionHash,
	constants.ErrInvalidNetworkName,
	constants.ErrInvalidContractAddress,
	constants.ErrInvalidToken,
	constants.ErrTokenNotFound,
	constants.ErrInvalidEDDSASignature,
	constants.ErrInvalidEDDSAPubKey,
	constants.ErrInvalidECDSASignature,
	constants.ErrInvalidDecompressedECDSAPubKeyLength,
	constants.ErrInvalidCompressedECDSAPubKeyLength,
	constants.ErrInvalidCompressedECDSAPubKey,
	constants.ErrNotAllowedToChangeTss,
	constants.ErrInvalidJsonContent,
	constants.ErrInvalidMinAmount,
	constants.ErrTimeChallengeNotDue,
	constants.ErrNotEmergency,
	constants.ErrInvalidGuardians,
	constants.ErrSecurityNotInitialized,
	constants.ErrBridgeNotHalted,
	constants.ErrInvalidPercentages,
	constants.ErrInvalidRewards,
	constants.ErrABDataTrailingBytes,
}

// isDeterministicEmbeddedExecutionError reports whether err positively identifies
// a contract refusal rather than a local execution fault. Unknown errors return
// false so a mismatch stays on the retryable failed-generation path.
func isDeterministicEmbeddedExecutionError(err error) bool {
	if err == nil {
		return false
	}
	for _, verdict := range deterministicEmbeddedExecutionErrors {
		if errors.Is(err, verdict) {
			return true
		}
	}
	return false
}
