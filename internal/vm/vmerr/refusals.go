// Refusal classification for failed embedded-receive generation (issue #373).
//
// A served ContractReceive that locally re-executes to a refusal which is a
// pure function of the committed bytes (e.g. ErrPermissionDenied) carries a
// verdict every honest node reproduces; the supervisor may then surface the
// normal validation mismatch so protocol remembers the momentum and
// quarantines the server. Errors that can originate locally — storage/I/O
// faults (IsInternalError), decoding/corruption of uncommitted bytes, and
// anything unknown — never appear in this file and stay on the soft
// failed-generation path (issue #239), which blames no peer.

package vmerr

import "errors"

// deterministicContractRefusals collects the refusal sentinels — raised by
// embedded contracts and by descendant sends — whose outcome is fully decided
// by the block bytes together with the committed state they execute against.
// Membership is a per-sentinel decision, not a pattern match:
// TestDeterministicContractRefusalsCoverEveryDeclaredSentinel fails any
// sentinel added to the errors.go var block without an explicit yes/no here.
//
// Never listed:
//   - ErrVmRunPanic — the panic-recovery sentinel, not a contract decision;
//   - ErrAutoReceiveChangesHashMismatch / ErrAutoReceiveHashMismatch — the
//     auto-receive comparison sentinels, not contract refusals.
//
// Documented edges of the list:
//   - Missing-record reads. A sentinel that reports absent committed state
//     classifies as deterministic: ErrDataNonExistent for a lost contract
//     record, ErrForbiddenParam when findActivePillarByName in the
//     accelerator contract finds no pillar, ErrUnknownNetwork for a missing
//     bridge network, ErrInvalidECDSASignature for a stored TSS key that no
//     longer decodes. A node that has silently lost that state refuses an
//     honest block, remembers its momentum and quarantines its servers — the
//     price of treating a committed-state read as reproducible. Local storage
//     faults that still surface as errors (IsInternalError) stay soft; only
//     state that is genuinely absent (or a block committed against state this
//     node does not have) takes this arm.
//   - ErrUnpackError / ErrABDataTrailingBytes are ABI decoding errors, but
//     today they are only returned while decoding call Data — bytes every
//     honest node reads identically, because Data is committed in the account
//     block hash. They are safe on this list only under that invariant: a
//     future contract that returns either sentinel for its own stored state
//     would make the outcome state-dependent and must be removed here.
var deterministicContractRefusals = [...]error{
	ErrNothingToWithdraw,
	ErrNotEnoughDepositedQsr,
	ErrInvalidTokenOrAmount,
	ErrNotContractAddress,
	ErrContractDoesntExist,
	ErrContractMethodNotFound,
	ErrDataNonExistent, // see documented edge above: missing-record limit
	ErrUnpackError,     // see documented edge above: committed call data only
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

// IsDeterministicContractRefusal answers one question: is err a refusal whose
// outcome no honest node can dispute, as opposed to a fault this node may
// suffer alone? It returns false for nil and for anything wrapping
// ErrVerifierInternal (local storage/I/O, issue #239); errors outside the
// allowlist above are unknown and fail closed to the soft path.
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
	if !errors.As(err, &mismatch) || mismatch == nil {
		// errors.As also succeeds on a typed-nil *AutoReceiveMismatchError;
		// a nil target carries no Refusal to inspect.
		return false
	}
	return IsDeterministicContractRefusal(mismatch.Refusal)
}
