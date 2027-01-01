// Package vmerr defines the canonical Layer 6 VM, embedded contract, and
// verifier sentinel errors, error wrappers, validation classification, and
// historical mainnet height gates (spec/05 §1.3, §2.1, §2.2, §4).
//
// This package is an intra-Layer-6 leaf: it imports only the Go standard
// library and lower-layer packages (internal/common, internal/types).
package vmerr

import (
	"errors"
	"fmt"

	"github.com/zenon-network/go-zenon/internal/pow"
)

// TokenBurnSelector is the 4-byte ABI selector for Token.Burn() (0x3395ab94),
// used for EmbeddedRefundSpork pre-spork recovery matching (spec/05 §3.1 #7).
var TokenBurnSelector = [4]byte{0x33, 0x95, 0xab, 0x94}

// VM & Embedded Contract error sentinels (spec/05 §2.1, JSON-RPC code -32000).
// Error strings are verbatim from spec/05 §2.1 (ErrReclaimNotDue and
// ErrRevokeNotDue carry the Err prefix per Go convention).
var (
	ErrVmRunPanic                           = errors.New("supervisor - VM panic")
	ErrAutoReceiveChangesHashMismatch       = errors.New("auto-received block has different changes-hash")
	ErrAutoReceiveHashMismatch              = errors.New("auto-received block has different hash")
	ErrNothingToWithdraw                    = errors.New("nothing to withdraw")
	ErrNotEnoughDepositedQsr                = errors.New("not enough deposited Qsr")
	ErrInvalidTokenOrAmount                 = errors.New("invalid token or amount")
	ErrNotContractAddress                   = errors.New("not a contract address")
	ErrContractDoesntExist                  = errors.New("contract doesn't exist")
	ErrContractMethodNotFound               = errors.New("method not found in the abi")
	ErrDataNonExistent                      = errors.New("data non existent")
	ErrUnpackError                          = errors.New("invalid unpack method data")
	ErrInsufficientBalance                  = errors.New("insufficient balance for transfer")
	ErrPermissionDenied                     = errors.New("address cannot call this method")
	ErrInvalidArguments                     = errors.New("invalid arguments")
	ErrInvalidB64Decode                     = errors.New("invalid b64 decode")
	ErrForbiddenParam                       = errors.New("forbidden parameter")
	ErrNotEnoughSlots                       = errors.New("not enough slots left")
	ErrReclaimNotDue                        = errors.New("entry is not expired")
	ErrInvalidExpirationTime                = errors.New("invalid expiration time")
	ErrExpired                              = errors.New("expired")
	ErrUpdateTooRecent                      = errors.New("last update was too recent")
	ErrEpochUpdateTooRecent                 = errors.New("epoch update was too recent")
	ErrAcceleratorEnded                     = errors.New("accelerator period ended")
	ErrAcceleratorInvalidFunds              = errors.New("invalid accelerator funds")
	ErrInvalidDescription                   = errors.New("invalid description")
	ErrInvalidName                          = errors.New("invalid name")
	ErrNotUnique                            = errors.New("name or producing address not unique")
	ErrNotActive                            = errors.New("pillar is not active")
	ErrIDNotUnique                          = errors.New("there is another token with the same id")
	ErrTokenInvalidText                     = errors.New("invalid token name/symbol/domain/decimals")
	ErrTokenInvalidAmount                   = errors.New("invalid token total/max supply")
	ErrRevokeNotDue                         = errors.New("staking period still active")
	ErrStakeAlreadyRevoked                  = errors.New("stake entry is already revoked")
	ErrInvalidStakingPeriod                 = errors.New("invalid staking period")
	ErrBlockPlasmaLimitReached              = errors.New("plasma limit for account-block reached")
	ErrNotEnoughPlasma                      = errors.New("not enough plasma on account")
	ErrNotEnoughTotalPlasma                 = errors.New("not enough TotalPlasma provided for account-block (PoW + Fused)")
	ErrInvalidSwapCode                      = errors.New("invalid swap code")
	ErrInvalidSignature                     = errors.New("invalid secp256k1 signature")
	ErrInvalidGuardians                     = errors.New("invalid guardians")
	ErrBridgeNotHalted                      = errors.New("bridge not halted")
	ErrInvalidRewards                       = errors.New("invalid liquidity stake rewards")
	ErrAlreadyRevoked                       = errors.New("sentinel is already revoked")
	ErrAlreadyRegistered                    = errors.New("sentinel is already registered")
	ErrAlreadyActivated                     = errors.New("spork is already activated")
	ErrInvalidHashType                      = errors.New("invalid hash type")
	ErrInvalidHashDigest                    = errors.New("invalid hash digest")
	ErrInvalidPreimage                      = errors.New("invalid preimage")
	ErrInvalidPointType                     = errors.New("invalid point type")
	ErrInvalidPointLock                     = errors.New("invalid point lock")
	ErrInvalidPointSignature                = errors.New("invalid signature")
	ErrInvalidPointScalar                   = errors.New("invalid scalar")
	ErrInvalidDestination                   = errors.New("invalid destination")
	ErrReclaimSignatureRequired             = errors.New("reclaim signature required")
	ErrNoReclaimLock                        = errors.New("no reclaim lock")
	ErrUnknownNetwork                       = errors.New("unknown network")
	ErrInvalidToAddress                     = errors.New("invalid destination address")
	ErrBridgeNotInitialized                 = errors.New("bridge info is not initialized")
	ErrOrchestratorNotInitialized           = errors.New("orchestrator info is not initialized")
	ErrTokenNotBridgeable                   = errors.New("token not bridgeable")
	ErrNotGuardian                          = errors.New("sender is not a guardian")
	ErrTokenNotRedeemable                   = errors.New("token not redeemable")
	ErrBridgeHalted                         = errors.New("bridge is halted")
	ErrInvalidRedeemPeriod                  = errors.New("invalid redeem period")
	ErrInvalidRedeemRequest                 = errors.New("invalid request")
	ErrInvalidTransactionHash               = errors.New("invalid transaction hash")
	ErrInvalidNetworkName                   = errors.New("invalid network name")
	ErrInvalidContractAddress               = errors.New("invalid contract address")
	ErrInvalidToken                         = errors.New("invalid token standard or token address")
	ErrTokenNotFound                        = errors.New("token not found")
	ErrInvalidEDDSASignature                = errors.New("invalid ed25519 signature")
	ErrInvalidEDDSAPubKey                   = errors.New("invalid eddsa public key")
	ErrInvalidECDSASignature                = errors.New("invalid secp256k1 signature")
	ErrInvalidDecompressedECDSAPubKeyLength = errors.New("invalid decompressed secp256k1 public key length")
	ErrInvalidCompressedECDSAPubKeyLength   = errors.New("invalid compressed secp256k1 public key length")
	ErrInvalidCompressedECDSAPubKey         = errors.New("invalid compressed secp256k1 public key")
	ErrNotAllowedToChangeTss                = errors.New("changing the tss public key is not allowed")
	ErrInvalidJsonContent                   = errors.New("metadata does not respect the JSON format")
	ErrInvalidMinAmount                     = errors.New("invalid min amount")
	ErrTimeChallengeNotDue                  = errors.New("time challenge not due")
	ErrNotEmergency                         = errors.New("bridge not in emergency")
	ErrSecurityNotInitialized               = errors.New("security not initialized")
	ErrInvalidPercentages                   = errors.New("invalid percentages")
	ErrABDataTrailingBytes                  = errors.New("account-block data has trailing bytes past ABI-encoded arguments")
)

// Non-validation internal verifier sentinel (spec/05 §2.2).
// IsValidationError returns false for ErrVerifierInternal and InternalError(...).
var ErrVerifierInternal = errors.New("internal error while verifying")

// Account-block verifier verdict sentinels (49 ErrAB* verdicts, spec/05 §2.2).
// Note the historical swap: ErrABChainIdentifierMissing / ErrABChainIdentifierMismatch
// are emitted by the momentum verifier, while ErrMChainIdentifierMissing /
// ErrMChainIdentifierMismatch are emitted by the account-block verifier.
var (
	ErrABVersionMissing            = errors.New("account-block version is missing")
	ErrABVersionInvalid            = errors.New("account-block version is invalid")
	ErrABChainIdentifierMissing    = errors.New("account-block chain-identifier is missing")
	ErrABChainIdentifierMismatch   = errors.New("account-block chain-identifier mismatch (belongs to another chain)")
	ErrABTypeInvalidExternal       = errors.New("account-block type is invalid (batched blocks should not exist as stand-alone)")
	ErrABTypeMissing               = errors.New("account-block type is missing")
	ErrABTypeMustNotBeGenesis      = errors.New("account-block type must not be genesis")
	ErrABTypeUnsupported           = errors.New("account-block type is not supported")
	ErrABTypeMustBeContract        = errors.New("account-block type is not suitable for contracts")
	ErrABTypeMustBeUser            = errors.New("account-block type is not suitable for user-blocks")
	ErrABMHeightMissing            = errors.New("account-block height must be higher than 0")
	ErrABPrevHeightExists          = errors.New("account-block prevHeight is cemented but has different hash")
	ErrABPrevHasCementedOnTop      = errors.New("account-block prevHash exists but it has a cemented block on top of it")
	ErrABPrevHashMissing           = errors.New("account-block prevHash must not be zero")
	ErrABPrevHashMustBeZero        = errors.New("account-block prevHash must be zero")
	ErrABAmountNegative            = errors.New("account-block amount can't be negative")
	ErrABAmountTooBig              = errors.New("account-block amount is too big")
	ErrABAmountMustBeZero          = errors.New("account-block amount must be zero")
	ErrABZtsMissing                = errors.New("account-block zts is missing (non-zero amount)")
	ErrABZtsMustBeZero             = errors.New("account-block zts must be zero")
	ErrABToAddressMustBeZero       = errors.New("account-block to-address must be zero")
	ErrABHashMissing               = errors.New("account-block hash must not be zero")
	ErrABHashInvalid               = errors.New("account-block hash is different than the one computed")
	ErrABDataTooBig                = errors.New("account-block data field is too big")
	ErrABPublicKeyWrongAddress     = errors.New("account-block publicKey doesn't correspond to the address")
	ErrABPublicKeyMissing          = errors.New("account-block publicKey is missing")
	ErrABPublicKeyMustBeZero       = errors.New("account-block publicKey must be zero")
	ErrABSignatureInvalid          = errors.New("account-block signature is invalid")
	ErrABSignatureMissing          = errors.New("account-block signature is missing")
	ErrABSignatureMustBeZero       = errors.New("account-block signature must be zero")
	ErrABPoWInvalid                = errors.New("account-block nonce/difficulty is invalid")
	ErrABDescendantMustBeZero      = errors.New("account-block descendant blocks must be empty")
	ErrABDescendantVerify          = errors.New("account-block descendant block failed to pass verifications")
	ErrABPlasmaMustBeZero          = errors.New("account-block base/total plasma must be zero")
	ErrABPreviousMissing           = errors.New("account-block previous block is missing")
	ErrABMAGap                     = errors.New("account-block momentum-acknowledged points to an older momentum than previous")
	ErrABMAMustBeTheSame           = errors.New("account-block momentum-acknowledged must have the same value for batched blocks")
	ErrABMAInvalidForAutoGenerated = errors.New("account-block momentum-acknowledged points to invalid momentum for auto-generated blocks")
	ErrABMAMissing                 = errors.New("account-block momentum-acknowledged points to missing momentum")
	ErrABMAMustNotBeZero           = errors.New("account-block momentum-acknowledged missing")
	ErrABMAStale                   = errors.New("account-block momentum-acknowledged predates a spork enforced at the frontier momentum")
	ErrABFromBlockHashMissing      = errors.New("account-block from-block-hash is not provided")
	ErrABFromBlockHashMustBeZero   = errors.New("account-block from-block-hash must be zero")
	ErrABFromBlockMissing          = errors.New("account-block from-block doesn't exist")
	ErrABFromBlockAlreadyReceived  = errors.New("account-block from-block already received")
	ErrABFromBlockReceiverMismatch = errors.New("account-block from-block receiver mismatch")
	ErrABSequencerNothing          = errors.New("account-block failed to pass sequencer checks. Nothing to receive")
	ErrABSequencerNotNext          = errors.New("account-block failed to pass sequencer checks. Not next in line to receive")
	ErrABDataMustBeEmpty           = errors.New("account-block data must be empty on receive blocks")
)

// Momentum verifier verdict sentinels (25 ErrM* verdicts, spec/05 §2.2 & §3.3).
var (
	ErrMMissing                 = errors.New("missing momentum")
	ErrMVersionMissing          = errors.New("momentum version is missing")
	ErrMVersionInvalid          = errors.New("momentum version is invalid")
	ErrMChainIdentifierMissing  = errors.New("momentum chain-identifier is missing")
	ErrMChainIdentifierMismatch = errors.New("momentum chain-identifier mismatch (belongs to another chain)")
	ErrMDataMustBeZero          = errors.New("momentum data must be zero")
	ErrMChangesHashInvalid      = errors.New("momentum changes-hash is different than the one computed")
	ErrMHashInvalid             = errors.New("momentum hash is different than the one computed")
	ErrMContentTooBig           = errors.New("momentum content is too big")
	ErrMTimestampMissing        = errors.New("momentum timestamp is missing")
	ErrMTimestampInTheFuture    = errors.New("momentum timestamp is in the future (more than 10 seconds)")
	ErrMTimestampNotIncreasing  = errors.New("momentum timestamp is lower than previous timestamp")
	ErrMSignatureMissing        = errors.New("momentum signature is missing")
	ErrMPublicKeyMissing        = errors.New("momentum publicKey is missing")
	ErrMSignatureInvalid        = errors.New("momentum signature is invalid")
	ErrMPrevHashMissing         = errors.New("momentum prevHash must not be zero")
	ErrMNotGenesis              = errors.New("momentum is not genesis-momentum")
	ErrMProducerInvalid         = errors.New("momentum producer is invalid")
	ErrMPreviousMissing         = errors.New("momentum previous momentum is missing")
	ErrMMinimumValueInvalid     = errors.New("momentum minimum value is invalid")
	ErrMStaleAcknowledgement    = errors.New("momentum content has an account-block whose momentum-acknowledged predates a spork enforced at the parent momentum")
	ErrMContractBlocksTooMany   = errors.New("exceeded maximum allowed contract account blocks in momentum")
	ErrMBlockPriceTooSmall      = pow.ErrBlockPriceTooSmall
	ErrMFusionPriceMismatch     = errors.New("mismatch in momentum fusion price")
	ErrMWorkPriceMismatch       = errors.New("mismatch in momentum work price")
)

var verifierVerdicts = [...]error{
	// 49 ErrAB* verdicts.
	ErrABVersionMissing,
	ErrABVersionInvalid,
	ErrABChainIdentifierMissing,
	ErrABChainIdentifierMismatch,
	ErrABTypeInvalidExternal,
	ErrABTypeMissing,
	ErrABTypeMustNotBeGenesis,
	ErrABTypeUnsupported,
	ErrABTypeMustBeContract,
	ErrABTypeMustBeUser,
	ErrABMHeightMissing,
	ErrABPrevHeightExists,
	ErrABPrevHasCementedOnTop,
	ErrABPrevHashMissing,
	ErrABPrevHashMustBeZero,
	ErrABAmountNegative,
	ErrABAmountTooBig,
	ErrABAmountMustBeZero,
	ErrABZtsMissing,
	ErrABZtsMustBeZero,
	ErrABToAddressMustBeZero,
	ErrABHashMissing,
	ErrABHashInvalid,
	ErrABDataTooBig,
	ErrABPublicKeyWrongAddress,
	ErrABPublicKeyMissing,
	ErrABPublicKeyMustBeZero,
	ErrABSignatureInvalid,
	ErrABSignatureMissing,
	ErrABSignatureMustBeZero,
	ErrABPoWInvalid,
	ErrABDescendantMustBeZero,
	ErrABDescendantVerify,
	ErrABPlasmaMustBeZero,
	ErrABPreviousMissing,
	ErrABMAGap,
	ErrABMAMustBeTheSame,
	ErrABMAInvalidForAutoGenerated,
	ErrABMAMissing,
	ErrABMAMustNotBeZero,
	ErrABMAStale,
	ErrABFromBlockHashMissing,
	ErrABFromBlockHashMustBeZero,
	ErrABFromBlockMissing,
	ErrABFromBlockAlreadyReceived,
	ErrABFromBlockReceiverMismatch,
	ErrABSequencerNothing,
	ErrABSequencerNotNext,
	ErrABDataMustBeEmpty,
	// 25 ErrM* verdicts.
	ErrMMissing,
	ErrMVersionMissing,
	ErrMVersionInvalid,
	ErrMChainIdentifierMissing,
	ErrMChainIdentifierMismatch,
	ErrMDataMustBeZero,
	ErrMChangesHashInvalid,
	ErrMHashInvalid,
	ErrMContentTooBig,
	ErrMTimestampMissing,
	ErrMTimestampInTheFuture,
	ErrMTimestampNotIncreasing,
	ErrMSignatureMissing,
	ErrMPublicKeyMissing,
	ErrMSignatureInvalid,
	ErrMPrevHashMissing,
	ErrMNotGenesis,
	ErrMProducerInvalid,
	ErrMPreviousMissing,
	ErrMMinimumValueInvalid,
	ErrMStaleAcknowledgement,
	ErrMContractBlocksTooMany,
	ErrMBlockPriceTooSmall,
	ErrMFusionPriceMismatch,
	ErrMWorkPriceMismatch,
}

// AllVerifierVerdicts returns a fresh slice containing all 74 verifier verdict
// sentinels (49 ErrAB* + 25 ErrM*).
func AllVerifierVerdicts() []error {
	out := make([]error, len(verifierVerdicts))
	copy(out, verifierVerdicts[:])
	return out
}

type internalErr struct {
	err error
}

func (e *internalErr) Error() string {
	return ErrVerifierInternal.Error() + " - " + e.err.Error()
}

func (e *internalErr) Unwrap() []error {
	return []error{ErrVerifierInternal, e.err}
}

// InternalError wraps an unexpected storage, I/O, or runtime failure as a
// non-validation ErrVerifierInternal error ("internal error while verifying - <err>").
// IsValidationError always returns false for the returned error.
func InternalError(err error) error {
	if err == nil {
		return ErrVerifierInternal
	}
	if IsInternalError(err) {
		return err
	}
	return &internalErr{err: err}
}

// IsInternalError reports whether err is or wraps ErrVerifierInternal (including
// any error constructed via InternalError).
func IsInternalError(err error) bool {
	return err != nil && errors.Is(err, ErrVerifierInternal)
}

type descendantVerifyErr struct {
	err error
}

func (e *descendantVerifyErr) Error() string {
	return ErrABDescendantVerify.Error() + " - " + e.err.Error()
}

func (e *descendantVerifyErr) Unwrap() []error {
	return []error{ErrABDescendantVerify, e.err}
}

// DescendantVerifyError wraps a descendant verification failure with dual
// unwrapping to both ErrABDescendantVerify and err (spec/05 §2.2).
func DescendantVerifyError(err error) error {
	if err == nil {
		return ErrABDescendantVerify
	}
	return &descendantVerifyErr{err: err}
}

type uncommittedBodyErr struct {
	cause error
}

func (e *uncommittedBodyErr) Error() string {
	return e.cause.Error()
}

func (e *uncommittedBodyErr) Unwrap() error {
	return e.cause
}

// UncommittedBodyError marks a failure that depends on wire-delivered,
// header-uncommitted DetailedMomentum body bytes (AccountBlocks fields or
// execution over them) so callers such as ReorgManager can reject and
// quarantine the serving peer without blacklisting the canonical momentum hash
// (spec/05 §3.3 #9, P4-04).
//
// Error() and Unwrap() preserve cause identically. Nil, ErrVerifierInternal,
// and AutoReceiveFailedGenerationMismatchError are returned unchanged so local
// transient faults are never classified as peer body delivery errors.
func UncommittedBodyError(cause error) error {
	if cause == nil || IsInternalError(cause) {
		return cause
	}
	var failedGen *AutoReceiveFailedGenerationMismatchError
	if errors.As(cause, &failedGen) {
		return cause
	}
	var existing *uncommittedBodyErr
	if errors.As(cause, &existing) {
		return cause
	}
	return &uncommittedBodyErr{cause: cause}
}

// IsBodyDeliveryError reports whether err was wrapped with UncommittedBodyError
// as a wire-body delivery defect on a DetailedMomentum (as opposed to a defect
// in header fields committed by Momentum.Hash or its producer seal).
func IsBodyDeliveryError(err error) bool {
	if err == nil || IsInternalError(err) {
		return false
	}
	var bodyErr *uncommittedBodyErr
	return errors.As(err, &bodyErr)
}

// AutoReceiveMismatchError reports a consensus validation mismatch between an
// external ContractReceive block and the deterministically generated local block
// (spec/05 §4 #6, Issue #239, issue #373).
//
// Cause must be ErrAutoReceiveChangesHashMismatch or ErrAutoReceiveHashMismatch.
// Refusal is nil unless the mismatch was classified from a hash-authentic
// external block whose local deterministic re-execution refused with a
// deterministicContractRefusals sentinel (issue #373); IsDeterministicContractRefusal
// defines the set. IsValidationError returns true for AutoReceiveMismatchError.
type AutoReceiveMismatchError struct {
	Cause  error
	Detail string
	// Refusal is the deterministic contract refusal that caused local
	// generation to roll back, or nil when local execution succeeded and the
	// mismatch is a plain hash/changes-hash difference.
	Refusal error
}

// NewAutoReceiveMismatchError constructs an AutoReceiveMismatchError wrapping cause.
func NewAutoReceiveMismatchError(cause error, detail string) *AutoReceiveMismatchError {
	if cause == nil {
		cause = ErrAutoReceiveHashMismatch
	}
	return &AutoReceiveMismatchError{Cause: cause, Detail: detail}
}

// Error returns "<nil>" for a nil receiver, matching what fmt already prints
// for a nil pointer whose Error method panics.
func (e *AutoReceiveMismatchError) Error() string {
	if e == nil {
		return "<nil>"
	}
	cause := e.Cause
	if cause == nil {
		cause = ErrAutoReceiveHashMismatch
	}
	if e.Detail != "" {
		return fmt.Sprintf("%s - %s", cause.Error(), e.Detail)
	}
	return cause.Error()
}

// Unwrap returns nil for a nil receiver, so errors.Is / errors.As traversal
// of a typed-nil *AutoReceiveMismatchError does not dereference it.
func (e *AutoReceiveMismatchError) Unwrap() error {
	if e == nil {
		return nil
	}
	if e.Cause == nil {
		return ErrAutoReceiveHashMismatch
	}
	return e.Cause
}

// AutoReceiveFailedGenerationMismatchError reports a mismatch between an
// external ContractReceive block and local generation when local execution
// itself returned a non-nil error (spec/05 §4 #6, Issue #239).
//
// It is treated as transient / non-validation (IsValidationError returns false)
// so peers are not falsely penalized on local database or I/O faults.
type AutoReceiveFailedGenerationMismatchError struct {
	Cause        error
	ExecutionErr error
}

// NewAutoReceiveFailedGenerationMismatchError constructs a non-validation
// auto-receive mismatch error caused by a failing local execution.
func NewAutoReceiveFailedGenerationMismatchError(cause, executionErr error) *AutoReceiveFailedGenerationMismatchError {
	return &AutoReceiveFailedGenerationMismatchError{
		Cause:        cause,
		ExecutionErr: executionErr,
	}
}

// Error returns "<nil>" for a nil receiver, matching what fmt already prints
// for a nil pointer whose Error method panics.
func (e *AutoReceiveFailedGenerationMismatchError) Error() string {
	if e == nil {
		return "<nil>"
	}
	switch {
	case e.Cause != nil && e.ExecutionErr != nil:
		return fmt.Sprintf("%s (local generation failed: %s)", e.Cause.Error(), e.ExecutionErr.Error())
	case e.ExecutionErr != nil:
		return fmt.Sprintf("auto-received block mismatch (local generation failed: %s)", e.ExecutionErr.Error())
	case e.Cause != nil:
		return fmt.Sprintf("%s (local generation failed)", e.Cause.Error())
	default:
		return "auto-received block mismatch (local generation failed)"
	}
}

// Unwrap returns nil for a nil receiver, so errors.Is / errors.As traversal
// of a typed-nil *AutoReceiveFailedGenerationMismatchError does not
// dereference it.
func (e *AutoReceiveFailedGenerationMismatchError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.ExecutionErr
}

// IsValidationError reports whether err is a consensus validation verdict that
// justifies rejecting a block/momentum (and penalizing/quarantining a serving peer).
//
// It returns true for all 74 Verifier verdicts (49 ErrAB* + 25 ErrM*),
// DescendantVerifyError (unless wrapping ErrVerifierInternal), and
// AutoReceiveMismatchError (including ErrAutoReceiveChangesHashMismatch and
// ErrAutoReceiveHashMismatch).
//
// It returns false for nil, ErrVerifierInternal / InternalError(...),
// AutoReceiveFailedGenerationMismatchError (Issue #239), and arbitrary DB/IO errors.
//
// Classification never hashes or map-indexes err, nor the cause of an
// UncommittedBodyError wrapper, so error values whose dynamic type is not
// comparable or not hashable (slices, maps, funcs, or structs holding one,
// directly or through an interface field) are classified without a
// "hash of unhashable type" panic (Issue #75, LUP-226). This is not a blanket
// no-panic guarantee: classification walks err with errors.Is / errors.As,
// which call any custom Is, As, and Unwrap methods in err's chain, and a
// panic raised by one of those methods propagates to the caller.
// *AutoReceiveMismatchError and *AutoReceiveFailedGenerationMismatchError
// guard their nil receivers, so a typed nil of either type is classified by
// its type (true and false respectively) instead of panicking.
func IsValidationError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrVerifierInternal) {
		return false
	}
	var failedGen *AutoReceiveFailedGenerationMismatchError
	if errors.As(err, &failedGen) {
		return false
	}
	var mismatch *AutoReceiveMismatchError
	if errors.As(err, &mismatch) {
		return true
	}
	if errors.Is(err, ErrAutoReceiveChangesHashMismatch) || errors.Is(err, ErrAutoReceiveHashMismatch) {
		return true
	}
	// errors.Is is used rather than a map[error] lookup: indexing a map with an
	// arbitrary error panics ("hash of unhashable type") when its dynamic type,
	// or any interface field nested inside it, is not comparable (Issue #75,
	// LUP-226). Every verdict target is a pointer, so errors.Is's own ==
	// check against err (or anything in its chain) never panics; any custom
	// Is or Unwrap methods in the chain are still called.
	for _, v := range verifierVerdicts {
		if errors.Is(err, v) {
			return true
		}
	}
	return false
}
