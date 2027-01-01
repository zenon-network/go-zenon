// Refusal provenance for failed embedded-receive generation (issue #373).
//
// When a served ContractReceive block claims a successful call but the local
// deterministic re-execution refuses it (e.g. ErrPermissionDenied), the
// supervisor's mismatch arms can safely return the normal validation mismatch
// — the block is hash-authentic and every honest node reaches the same refusal
// for the same bytes — so the momentum is remembered and the serving peer is
// quarantined. Local faults (storage, ABI/corruption, unknown errors) never
// appear on this list and keep the soft failed-generation path (issue #239).

package vmerr

import "errors"

// deterministicContractRefusals is the positive allowlist of embedded contract
// and descendant-send refusal sentinels (spec/05 §2.1) whose outcome is a pure
// function of the block bytes and the committed state they execute against.
//
// Every sentinel declared in the "VM & Embedded Contract error sentinels" var
// block of errors.go belongs here except:
//   - ErrVmRunPanic: panic-recovery sentinel, not a contract refusal;
//   - ErrAutoReceiveChangesHashMismatch / ErrAutoReceiveHashMismatch: the
//     auto-receive comparison sentinels, not contract refusals.
//
// TestDeterministicContractRefusalsCoverEveryDeclaredSentinel keeps this list
// complete: a sentinel added to errors.go without an explicit decision fails
// that test.
var deterministicContractRefusals = [...]error{
	ErrNothingToWithdraw,
	ErrNotEnoughDepositedQsr,
	ErrInvalidTokenOrAmount,
	ErrNotContractAddress,
	ErrContractDoesntExist,
	ErrContractMethodNotFound,
	ErrDataNonExistent,
	ErrUnpackError,
	ErrInsufficientBalance,
	ErrPermissionDenied,
	ErrInvalidArguments,
	ErrInvalidB64Decode,
	ErrForbiddenParam,
	ErrNotEnoughSlots,
	ErrReclaimNotDue,
	ErrInvalidExpirationTime,
	ErrExpired,
	ErrUpdateTooRecent,
	ErrEpochUpdateTooRecent,
	ErrAcceleratorEnded,
	ErrAcceleratorInvalidFunds,
	ErrInvalidDescription,
	ErrInvalidName,
	ErrNotUnique,
	ErrNotActive,
	ErrIDNotUnique,
	ErrTokenInvalidText,
	ErrTokenInvalidAmount,
	ErrRevokeNotDue,
	ErrStakeAlreadyRevoked,
	ErrInvalidStakingPeriod,
	ErrBlockPlasmaLimitReached,
	ErrNotEnoughPlasma,
	ErrNotEnoughTotalPlasma,
	ErrInvalidSwapCode,
	ErrInvalidSignature,
	ErrInvalidGuardians,
	ErrBridgeNotHalted,
	ErrInvalidRewards,
	ErrAlreadyRevoked,
	ErrAlreadyRegistered,
	ErrAlreadyActivated,
	ErrInvalidHashType,
	ErrInvalidHashDigest,
	ErrInvalidPreimage,
	ErrInvalidPointType,
	ErrInvalidPointLock,
	ErrInvalidPointSignature,
	ErrInvalidPointScalar,
	ErrInvalidDestination,
	ErrReclaimSignatureRequired,
	ErrNoReclaimLock,
	ErrUnknownNetwork,
	ErrInvalidToAddress,
	ErrBridgeNotInitialized,
	ErrOrchestratorNotInitialized,
	ErrTokenNotBridgeable,
	ErrNotGuardian,
	ErrTokenNotRedeemable,
	ErrBridgeHalted,
	ErrInvalidRedeemPeriod,
	ErrInvalidRedeemRequest,
	ErrInvalidTransactionHash,
	ErrInvalidNetworkName,
	ErrInvalidContractAddress,
	ErrInvalidToken,
	ErrTokenNotFound,
	ErrInvalidEDDSASignature,
	ErrInvalidEDDSAPubKey,
	ErrInvalidECDSASignature,
	ErrInvalidDecompressedECDSAPubKeyLength,
	ErrInvalidCompressedECDSAPubKeyLength,
	ErrInvalidCompressedECDSAPubKey,
	ErrNotAllowedToChangeTss,
	ErrInvalidJsonContent,
	ErrInvalidMinAmount,
	ErrTimeChallengeNotDue,
	ErrNotEmergency,
	ErrSecurityNotInitialized,
	ErrInvalidPercentages,
	ErrABDataTrailingBytes,
}

// IsDeterministicContractRefusal reports whether err positively identifies a
// deterministic embedded contract refusal rather than a local execution fault.
// It returns false for nil, anything wrapping ErrVerifierInternal (local
// storage/I/O faults, issue #239), and every error not on the explicit
// allowlist: unknown errors fail closed to the soft failed-generation path.
func IsDeterministicContractRefusal(err error) bool {
	if err == nil || IsInternalError(err) {
		return false
	}
	for _, refusal := range deterministicContractRefusals {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// IsDeterministicRefusalMismatch reports whether err is an
// AutoReceiveMismatchError whose Refusal cause is a deterministic contract
// refusal (issue #373). The supervisor sets Refusal only after verifying that
// the served block is hash-authentic (external.Hash == external.ComputeHash()),
// so the momentum hash naming those bytes deterministically fails execution
// for every honest node and may be safely remembered as rejected. The lookup
// traverses UncommittedBodyError wrappers added on the momentum-import path.
func IsDeterministicRefusalMismatch(err error) bool {
	if err == nil {
		return false
	}
	var mismatch *AutoReceiveMismatchError
	if !errors.As(err, &mismatch) {
		return false
	}
	return IsDeterministicContractRefusal(mismatch.Refusal)
}
