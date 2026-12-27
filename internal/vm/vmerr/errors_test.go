package vmerr

import (
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func TestAllVMSentinelsVerbatim(t *testing.T) {
	t.Parallel()

	wantVM := []struct {
		name string
		err  error
		text string
	}{
		{"ErrVmRunPanic", ErrVmRunPanic, "supervisor - VM panic"},
		{"ErrAutoReceiveChangesHashMismatch", ErrAutoReceiveChangesHashMismatch, "auto-received block has different changes-hash"},
		{"ErrAutoReceiveHashMismatch", ErrAutoReceiveHashMismatch, "auto-received block has different hash"},
		{"ErrNothingToWithdraw", ErrNothingToWithdraw, "nothing to withdraw"},
		{"ErrNotEnoughDepositedQsr", ErrNotEnoughDepositedQsr, "not enough deposited Qsr"},
		{"ErrInvalidTokenOrAmount", ErrInvalidTokenOrAmount, "invalid token or amount"},
		{"ErrNotContractAddress", ErrNotContractAddress, "not a contract address"},
		{"ErrContractDoesntExist", ErrContractDoesntExist, "contract doesn't exist"},
		{"ErrContractMethodNotFound", ErrContractMethodNotFound, "method not found in the abi"},
		{"ErrDataNonExistent", ErrDataNonExistent, "data non existent"},
		{"ErrUnpackError", ErrUnpackError, "invalid unpack method data"},
		{"ErrInsufficientBalance", ErrInsufficientBalance, "insufficient balance for transfer"},
		{"ErrPermissionDenied", ErrPermissionDenied, "address cannot call this method"},
		{"ErrInvalidArguments", ErrInvalidArguments, "invalid arguments"},
		{"ErrInvalidB64Decode", ErrInvalidB64Decode, "invalid b64 decode"},
		{"ErrForbiddenParam", ErrForbiddenParam, "forbidden parameter"},
		{"ErrNotEnoughSlots", ErrNotEnoughSlots, "not enough slots left"},
		{"ErrReclaimNotDue", ErrReclaimNotDue, "entry is not expired"},
		{"ErrInvalidExpirationTime", ErrInvalidExpirationTime, "invalid expiration time"},
		{"ErrExpired", ErrExpired, "expired"},
		{"ErrUpdateTooRecent", ErrUpdateTooRecent, "last update was too recent"},
		{"ErrEpochUpdateTooRecent", ErrEpochUpdateTooRecent, "epoch update was too recent"},
		{"ErrAcceleratorEnded", ErrAcceleratorEnded, "accelerator period ended"},
		{"ErrAcceleratorInvalidFunds", ErrAcceleratorInvalidFunds, "invalid accelerator funds"},
		{"ErrInvalidDescription", ErrInvalidDescription, "invalid description"},
		{"ErrInvalidName", ErrInvalidName, "invalid name"},
		{"ErrNotUnique", ErrNotUnique, "name or producing address not unique"},
		{"ErrNotActive", ErrNotActive, "pillar is not active"},
		{"ErrIDNotUnique", ErrIDNotUnique, "there is another token with the same id"},
		{"ErrTokenInvalidText", ErrTokenInvalidText, "invalid token name/symbol/domain/decimals"},
		{"ErrTokenInvalidAmount", ErrTokenInvalidAmount, "invalid token total/max supply"},
		{"ErrRevokeNotDue", ErrRevokeNotDue, "staking period still active"},
		{"ErrStakeAlreadyRevoked", ErrStakeAlreadyRevoked, "stake entry is already revoked"},
		{"ErrInvalidStakingPeriod", ErrInvalidStakingPeriod, "invalid staking period"},
		{"ErrBlockPlasmaLimitReached", ErrBlockPlasmaLimitReached, "plasma limit for account-block reached"},
		{"ErrNotEnoughPlasma", ErrNotEnoughPlasma, "not enough plasma on account"},
		{"ErrNotEnoughTotalPlasma", ErrNotEnoughTotalPlasma, "not enough TotalPlasma provided for account-block (PoW + Fused)"},
		{"ErrInvalidSwapCode", ErrInvalidSwapCode, "invalid swap code"},
		{"ErrInvalidSignature", ErrInvalidSignature, "invalid secp256k1 signature"},
		{"ErrInvalidGuardians", ErrInvalidGuardians, "invalid guardians"},
		{"ErrBridgeNotHalted", ErrBridgeNotHalted, "bridge not halted"},
		{"ErrInvalidRewards", ErrInvalidRewards, "invalid liquidity stake rewards"},
		{"ErrAlreadyRevoked", ErrAlreadyRevoked, "sentinel is already revoked"},
		{"ErrAlreadyRegistered", ErrAlreadyRegistered, "sentinel is already registered"},
		{"ErrAlreadyActivated", ErrAlreadyActivated, "spork is already activated"},
		{"ErrInvalidHashType", ErrInvalidHashType, "invalid hash type"},
		{"ErrInvalidHashDigest", ErrInvalidHashDigest, "invalid hash digest"},
		{"ErrInvalidPreimage", ErrInvalidPreimage, "invalid preimage"},
		{"ErrInvalidPointType", ErrInvalidPointType, "invalid point type"},
		{"ErrInvalidPointLock", ErrInvalidPointLock, "invalid point lock"},
		{"ErrInvalidPointSignature", ErrInvalidPointSignature, "invalid signature"},
		{"ErrInvalidPointScalar", ErrInvalidPointScalar, "invalid scalar"},
		{"ErrInvalidDestination", ErrInvalidDestination, "invalid destination"},
		{"ErrReclaimSignatureRequired", ErrReclaimSignatureRequired, "reclaim signature required"},
		{"ErrNoReclaimLock", ErrNoReclaimLock, "no reclaim lock"},
		{"ErrUnknownNetwork", ErrUnknownNetwork, "unknown network"},
		{"ErrInvalidToAddress", ErrInvalidToAddress, "invalid destination address"},
		{"ErrBridgeNotInitialized", ErrBridgeNotInitialized, "bridge info is not initialized"},
		{"ErrOrchestratorNotInitialized", ErrOrchestratorNotInitialized, "orchestrator info is not initialized"},
		{"ErrTokenNotBridgeable", ErrTokenNotBridgeable, "token not bridgeable"},
		{"ErrNotGuardian", ErrNotGuardian, "sender is not a guardian"},
		{"ErrTokenNotRedeemable", ErrTokenNotRedeemable, "token not redeemable"},
		{"ErrBridgeHalted", ErrBridgeHalted, "bridge is halted"},
		{"ErrInvalidRedeemPeriod", ErrInvalidRedeemPeriod, "invalid redeem period"},
		{"ErrInvalidRedeemRequest", ErrInvalidRedeemRequest, "invalid request"},
		{"ErrInvalidTransactionHash", ErrInvalidTransactionHash, "invalid transaction hash"},
		{"ErrInvalidNetworkName", ErrInvalidNetworkName, "invalid network name"},
		{"ErrInvalidContractAddress", ErrInvalidContractAddress, "invalid contract address"},
		{"ErrInvalidToken", ErrInvalidToken, "invalid token standard or token address"},
		{"ErrTokenNotFound", ErrTokenNotFound, "token not found"},
		{"ErrInvalidEDDSASignature", ErrInvalidEDDSASignature, "invalid ed25519 signature"},
		{"ErrInvalidEDDSAPubKey", ErrInvalidEDDSAPubKey, "invalid eddsa public key"},
		{"ErrInvalidECDSASignature", ErrInvalidECDSASignature, "invalid secp256k1 signature"},
		{"ErrInvalidDecompressedECDSAPubKeyLength", ErrInvalidDecompressedECDSAPubKeyLength, "invalid decompressed secp256k1 public key length"},
		{"ErrInvalidCompressedECDSAPubKeyLength", ErrInvalidCompressedECDSAPubKeyLength, "invalid compressed secp256k1 public key length"},
		{"ErrInvalidCompressedECDSAPubKey", ErrInvalidCompressedECDSAPubKey, "invalid compressed secp256k1 public key"},
		{"ErrNotAllowedToChangeTss", ErrNotAllowedToChangeTss, "changing the tss public key is not allowed"},
		{"ErrInvalidJsonContent", ErrInvalidJsonContent, "metadata does not respect the JSON format"},
		{"ErrInvalidMinAmount", ErrInvalidMinAmount, "invalid min amount"},
		{"ErrTimeChallengeNotDue", ErrTimeChallengeNotDue, "time challenge not due"},
		{"ErrNotEmergency", ErrNotEmergency, "bridge not in emergency"},
		{"ErrSecurityNotInitialized", ErrSecurityNotInitialized, "security not initialized"},
		{"ErrInvalidPercentages", ErrInvalidPercentages, "invalid percentages"},
		{"ErrABDataTrailingBytes", ErrABDataTrailingBytes, "account-block data has trailing bytes past ABI-encoded arguments"},
	}

	if len(wantVM) != 84 {
		t.Fatalf("expected 84 spec/05 §2.1 table entries, got %d", len(wantVM))
	}
	for _, tc := range wantVM {
		if tc.err == nil {
			t.Fatalf("%s is nil", tc.name)
		}
		if tc.err.Error() != tc.text {
			t.Fatalf("%s = %q, want %q", tc.name, tc.err.Error(), tc.text)
		}
	}

	if TokenBurnSelector != [4]byte{0x33, 0x95, 0xab, 0x94} {
		t.Fatalf("TokenBurnSelector = %x, want 3395ab94", TokenBurnSelector)
	}
}

func TestAllVerifierVerdictsVerbatimAndCount(t *testing.T) {
	t.Parallel()

	wantVerdicts := []struct {
		name string
		err  error
		text string
	}{
		// 49 ErrAB* verdicts.
		{"ErrABVersionMissing", ErrABVersionMissing, "account-block version is missing"},
		{"ErrABVersionInvalid", ErrABVersionInvalid, "account-block version is invalid"},
		{"ErrABChainIdentifierMissing", ErrABChainIdentifierMissing, "account-block chain-identifier is missing"},
		{"ErrABChainIdentifierMismatch", ErrABChainIdentifierMismatch, "account-block chain-identifier mismatch (belongs to another chain)"},
		{"ErrABTypeInvalidExternal", ErrABTypeInvalidExternal, "account-block type is invalid (batched blocks should not exist as stand-alone)"},
		{"ErrABTypeMissing", ErrABTypeMissing, "account-block type is missing"},
		{"ErrABTypeMustNotBeGenesis", ErrABTypeMustNotBeGenesis, "account-block type must not be genesis"},
		{"ErrABTypeUnsupported", ErrABTypeUnsupported, "account-block type is not supported"},
		{"ErrABTypeMustBeContract", ErrABTypeMustBeContract, "account-block type is not suitable for contracts"},
		{"ErrABTypeMustBeUser", ErrABTypeMustBeUser, "account-block type is not suitable for user-blocks"},
		{"ErrABMHeightMissing", ErrABMHeightMissing, "account-block height must be higher than 0"},
		{"ErrABPrevHeightExists", ErrABPrevHeightExists, "account-block prevHeight is cemented but has different hash"},
		{"ErrABPrevHasCementedOnTop", ErrABPrevHasCementedOnTop, "account-block prevHash exists but it has a cemented block on top of it"},
		{"ErrABPrevHashMissing", ErrABPrevHashMissing, "account-block prevHash must not be zero"},
		{"ErrABPrevHashMustBeZero", ErrABPrevHashMustBeZero, "account-block prevHash must be zero"},
		{"ErrABAmountNegative", ErrABAmountNegative, "account-block amount can't be negative"},
		{"ErrABAmountTooBig", ErrABAmountTooBig, "account-block amount is too big"},
		{"ErrABAmountMustBeZero", ErrABAmountMustBeZero, "account-block amount must be zero"},
		{"ErrABZtsMissing", ErrABZtsMissing, "account-block zts is missing (non-zero amount)"},
		{"ErrABZtsMustBeZero", ErrABZtsMustBeZero, "account-block zts must be zero"},
		{"ErrABToAddressMustBeZero", ErrABToAddressMustBeZero, "account-block to-address must be zero"},
		{"ErrABHashMissing", ErrABHashMissing, "account-block hash must not be zero"},
		{"ErrABHashInvalid", ErrABHashInvalid, "account-block hash is different than the one computed"},
		{"ErrABDataTooBig", ErrABDataTooBig, "account-block data field is too big"},
		{"ErrABPublicKeyWrongAddress", ErrABPublicKeyWrongAddress, "account-block publicKey doesn't correspond to the address"},
		{"ErrABPublicKeyMissing", ErrABPublicKeyMissing, "account-block publicKey is missing"},
		{"ErrABPublicKeyMustBeZero", ErrABPublicKeyMustBeZero, "account-block publicKey must be zero"},
		{"ErrABSignatureInvalid", ErrABSignatureInvalid, "account-block signature is invalid"},
		{"ErrABSignatureMissing", ErrABSignatureMissing, "account-block signature is missing"},
		{"ErrABSignatureMustBeZero", ErrABSignatureMustBeZero, "account-block signature must be zero"},
		{"ErrABPoWInvalid", ErrABPoWInvalid, "account-block nonce/difficulty is invalid"},
		{"ErrABDescendantMustBeZero", ErrABDescendantMustBeZero, "account-block descendant blocks must be empty"},
		{"ErrABDescendantVerify", ErrABDescendantVerify, "account-block descendant block failed to pass verifications"},
		{"ErrABPlasmaMustBeZero", ErrABPlasmaMustBeZero, "account-block base/total plasma must be zero"},
		{"ErrABPreviousMissing", ErrABPreviousMissing, "account-block previous block is missing"},
		{"ErrABMAGap", ErrABMAGap, "account-block momentum-acknowledged points to an older momentum than previous"},
		{"ErrABMAMustBeTheSame", ErrABMAMustBeTheSame, "account-block momentum-acknowledged must have the same value for batched blocks"},
		{"ErrABMAInvalidForAutoGenerated", ErrABMAInvalidForAutoGenerated, "account-block momentum-acknowledged points to invalid momentum for auto-generated blocks"},
		{"ErrABMAMissing", ErrABMAMissing, "account-block momentum-acknowledged points to missing momentum"},
		{"ErrABMAMustNotBeZero", ErrABMAMustNotBeZero, "account-block momentum-acknowledged missing"},
		{"ErrABMAStale", ErrABMAStale, "account-block momentum-acknowledged predates a spork enforced at the frontier momentum"},
		{"ErrABFromBlockHashMissing", ErrABFromBlockHashMissing, "account-block from-block-hash is not provided"},
		{"ErrABFromBlockHashMustBeZero", ErrABFromBlockHashMustBeZero, "account-block from-block-hash must be zero"},
		{"ErrABFromBlockMissing", ErrABFromBlockMissing, "account-block from-block doesn't exist"},
		{"ErrABFromBlockAlreadyReceived", ErrABFromBlockAlreadyReceived, "account-block from-block already received"},
		{"ErrABFromBlockReceiverMismatch", ErrABFromBlockReceiverMismatch, "account-block from-block receiver mismatch"},
		{"ErrABSequencerNothing", ErrABSequencerNothing, "account-block failed to pass sequencer checks. Nothing to receive"},
		{"ErrABSequencerNotNext", ErrABSequencerNotNext, "account-block failed to pass sequencer checks. Not next in line to receive"},
		{"ErrABDataMustBeEmpty", ErrABDataMustBeEmpty, "account-block data must be empty on receive blocks"},
		// 25 ErrM* verdicts.
		{"ErrMMissing", ErrMMissing, "missing momentum"},
		{"ErrMVersionMissing", ErrMVersionMissing, "momentum version is missing"},
		{"ErrMVersionInvalid", ErrMVersionInvalid, "momentum version is invalid"},
		{"ErrMChainIdentifierMissing", ErrMChainIdentifierMissing, "momentum chain-identifier is missing"},
		{"ErrMChainIdentifierMismatch", ErrMChainIdentifierMismatch, "momentum chain-identifier mismatch (belongs to another chain)"},
		{"ErrMDataMustBeZero", ErrMDataMustBeZero, "momentum data must be zero"},
		{"ErrMChangesHashInvalid", ErrMChangesHashInvalid, "momentum changes-hash is different than the one computed"},
		{"ErrMHashInvalid", ErrMHashInvalid, "momentum hash is different than the one computed"},
		{"ErrMContentTooBig", ErrMContentTooBig, "momentum content is too big"},
		{"ErrMTimestampMissing", ErrMTimestampMissing, "momentum timestamp is missing"},
		{"ErrMTimestampInTheFuture", ErrMTimestampInTheFuture, "momentum timestamp is in the future (more than 10 seconds)"},
		{"ErrMTimestampNotIncreasing", ErrMTimestampNotIncreasing, "momentum timestamp is lower than previous timestamp"},
		{"ErrMSignatureMissing", ErrMSignatureMissing, "momentum signature is missing"},
		{"ErrMPublicKeyMissing", ErrMPublicKeyMissing, "momentum publicKey is missing"},
		{"ErrMSignatureInvalid", ErrMSignatureInvalid, "momentum signature is invalid"},
		{"ErrMPrevHashMissing", ErrMPrevHashMissing, "momentum prevHash must not be zero"},
		{"ErrMNotGenesis", ErrMNotGenesis, "momentum is not genesis-momentum"},
		{"ErrMProducerInvalid", ErrMProducerInvalid, "momentum producer is invalid"},
		{"ErrMPreviousMissing", ErrMPreviousMissing, "momentum previous momentum is missing"},
		{"ErrMMinimumValueInvalid", ErrMMinimumValueInvalid, "momentum minimum value is invalid"},
		{"ErrMStaleAcknowledgement", ErrMStaleAcknowledgement, "momentum content has an account-block whose momentum-acknowledged predates a spork enforced at the parent momentum"},
		{"ErrMContractBlocksTooMany", ErrMContractBlocksTooMany, "exceeded maximum allowed contract account blocks in momentum"},
		{"ErrMBlockPriceTooSmall", ErrMBlockPriceTooSmall, "block price is too small"},
		{"ErrMFusionPriceMismatch", ErrMFusionPriceMismatch, "mismatch in momentum fusion price"},
		{"ErrMWorkPriceMismatch", ErrMWorkPriceMismatch, "mismatch in momentum work price"},
	}

	all := AllVerifierVerdicts()
	if len(wantVerdicts) != 74 || len(all) != 74 {
		t.Fatalf("verdict count mismatch: want 74, got wantVerdicts=%d AllVerifierVerdicts=%d", len(wantVerdicts), len(all))
	}

	for _, tc := range wantVerdicts {
		if tc.err.Error() != tc.text {
			t.Fatalf("%s = %q, want %q", tc.name, tc.err.Error(), tc.text)
		}
		if !IsValidationError(tc.err) {
			t.Fatalf("IsValidationError(%s) = false, want true", tc.name)
		}
		wrapped := fmt.Errorf("context: %w", tc.err)
		if !IsValidationError(wrapped) {
			t.Fatalf("IsValidationError(wrapped %s) = false, want true", tc.name)
		}
	}

	if ErrVerifierInternal.Error() != "internal error while verifying" {
		t.Fatalf("ErrVerifierInternal = %q", ErrVerifierInternal.Error())
	}
}

func TestWrappersAndIsValidationErrorTruthTable(t *testing.T) {
	t.Parallel()

	dbErr := errors.New("pebble disk i/o fault")

	// InternalError formatting & non-validation classification.
	ie := InternalError(dbErr)
	if ie.Error() != "internal error while verifying - pebble disk i/o fault" {
		t.Fatalf("InternalError.Error() = %q", ie.Error())
	}
	if !errors.Is(ie, ErrVerifierInternal) || !errors.Is(ie, dbErr) {
		t.Fatalf("InternalError must unwrap to both ErrVerifierInternal and cause")
	}
	if IsValidationError(nil) || IsValidationError(ErrVerifierInternal) || IsValidationError(ie) {
		t.Fatalf("nil, ErrVerifierInternal, and InternalError must NOT be validation errors")
	}
	if IsValidationError(InternalError(nil)) {
		t.Fatalf("InternalError(nil) must NOT be a validation error")
	}
	if IsValidationError(InternalError(ErrABHashInvalid)) {
		t.Fatalf("InternalError wrapping a validation sentinel must STILL be non-validation")
	}
	if IsValidationError(io.EOF) || IsValidationError(dbErr) || IsValidationError(ErrInsufficientBalance) {
		t.Fatalf("arbitrary IO/DB/VM errors must NOT be validation errors")
	}
	if IsInternalError(nil) || IsInternalError(io.EOF) || IsInternalError(ErrInsufficientBalance) || IsInternalError(ErrABHashInvalid) {
		t.Fatalf("non-internal errors must return IsInternalError == false")
	}
	if !IsInternalError(ErrVerifierInternal) || !IsInternalError(ie) || !IsInternalError(fmt.Errorf("wrap: %w", ie)) {
		t.Fatalf("ErrVerifierInternal and InternalError must return IsInternalError == true")
	}
	if InternalError(ie) != ie {
		t.Fatalf("InternalError on an existing InternalError must be idempotent")
	}

	// DescendantVerifyError dual-unwrapping & classification.
	de := DescendantVerifyError(ErrABPlasmaMustBeZero)
	wantDesc := "account-block descendant block failed to pass verifications - account-block base/total plasma must be zero"
	if de.Error() != wantDesc {
		t.Fatalf("DescendantVerifyError.Error() = %q, want %q", de.Error(), wantDesc)
	}
	if !errors.Is(de, ErrABDescendantVerify) || !errors.Is(de, ErrABPlasmaMustBeZero) {
		t.Fatalf("DescendantVerifyError must dual-unwrap to ErrABDescendantVerify and inner error")
	}
	if !IsValidationError(de) {
		t.Fatalf("IsValidationError(DescendantVerifyError(validation)) = false, want true")
	}
	if !IsValidationError(DescendantVerifyError(nil)) {
		t.Fatalf("IsValidationError(DescendantVerifyError(nil)) = false, want true")
	}
	if IsValidationError(DescendantVerifyError(InternalError(dbErr))) {
		t.Fatalf("DescendantVerifyError wrapping InternalError must NOT be a validation error")
	}

	// AutoReceiveMismatchError (validation == true).
	amChanges := NewAutoReceiveMismatchError(ErrAutoReceiveChangesHashMismatch, "got != want")
	if !errors.Is(amChanges, ErrAutoReceiveChangesHashMismatch) {
		t.Fatalf("AutoReceiveMismatchError did not unwrap to ErrAutoReceiveChangesHashMismatch")
	}
	if !IsValidationError(amChanges) || !IsValidationError(fmt.Errorf("wrap: %w", amChanges)) {
		t.Fatalf("AutoReceiveMismatchError (changes-hash) must be a validation error")
	}
	amHash := NewAutoReceiveMismatchError(ErrAutoReceiveHashMismatch, "")
	if !errors.Is(amHash, ErrAutoReceiveHashMismatch) || !IsValidationError(amHash) {
		t.Fatalf("AutoReceiveMismatchError (hash) must unwrap and be a validation error")
	}

	// AutoReceiveFailedGenerationMismatchError (Issue #239: validation == false!).
	failedGen := NewAutoReceiveFailedGenerationMismatchError(ErrAutoReceiveHashMismatch, dbErr)
	if !errors.Is(failedGen, dbErr) {
		t.Fatalf("AutoReceiveFailedGenerationMismatchError must unwrap to ExecutionErr")
	}
	if IsValidationError(failedGen) || IsValidationError(fmt.Errorf("wrap: %w", failedGen)) {
		t.Fatalf("AutoReceiveFailedGenerationMismatchError MUST NOT be a validation error (Issue #239)")
	}
}

func TestMainnetHeightGatesAndParamsInjection(t *testing.T) {
	t.Parallel()

	// Exact constants (spec/05 §1.3).
	if ReceiverMismatchEnforcementHeight != 10_109_240 {
		t.Fatalf("ReceiverMismatchEnforcementHeight = %d", ReceiverMismatchEnforcementHeight)
	}
	if ContractReceiveRulesHeight != 14_567_887 {
		t.Fatalf("ContractReceiveRulesHeight = %d", ContractReceiveRulesHeight)
	}
	if CommunitySporkAddress.String() != "z1qqvwzz2xq7q5gwk6uhcddgrpxlfcyzc8rsu82s" {
		t.Fatalf("CommunitySporkAddress = %s", CommunitySporkAddress.String())
	}
	if CommunitySporkAddress != types.CommunitySporkAddress {
		t.Fatalf("CommunitySporkAddress does not match types.CommunitySporkAddress")
	}

	// AllowReceiverMismatch.
	if !AllowReceiverMismatch(1, 0) || !AllowReceiverMismatch(1, 10_109_239) {
		t.Fatalf("mainnet < 10,109,240 must allow receiver mismatch")
	}
	if AllowReceiverMismatch(1, 10_109_240) || AllowReceiverMismatch(1, 20_000_000) {
		t.Fatalf("mainnet >= 10,109,240 must reject receiver mismatch")
	}
	if AllowReceiverMismatch(2, 0) || AllowReceiverMismatch(321, 100) {
		t.Fatalf("non-mainnet chainID must always reject receiver mismatch")
	}
	if !AllowReceiverMismatchWithParams(nil, 10_109_239) || AllowReceiverMismatchWithParams(nil, 10_109_240) {
		t.Fatalf("AllowReceiverMismatchWithParams(nil) mismatch")
	}

	// ContractReceiveRulesActive.
	if ContractReceiveRulesActive(0) || ContractReceiveRulesActive(14_567_886) {
		t.Fatalf("height < 14,567,887 must have contractReceiveRules = false")
	}
	if !ContractReceiveRulesActive(14_567_887) || !ContractReceiveRulesActive(20_000_000) {
		t.Fatalf("height >= 14,567,887 must have contractReceiveRules = true")
	}
	if ContractReceiveRulesActiveWithParams(nil, 14_567_886) || !ContractReceiveRulesActiveWithParams(nil, 14_567_887) {
		t.Fatalf("ContractReceiveRulesActiveWithParams(nil) mismatch")
	}

	// CommunitySpork half-open windows [10,109,240, 13,243,712) and [14,567,887, 19,791,986).
	cases := []struct {
		chainID uint64
		height  uint64
		want    bool
	}{
		{1, 10_109_239, false},
		{1, 10_109_240, true},
		{1, 13_243_711, true},
		{1, 13_243_712, false},
		{1, 14_567_886, false},
		{1, 14_567_887, true},
		{1, 19_791_985, true},
		{1, 19_791_986, false},
		{2, 10_109_240, true},
		{321, 14_567_887, true},
		{2, 10_109_239, false},
		{321, 19_791_986, false},
	}
	for _, tc := range cases {
		if got := IsCommunitySporkWindowActive(tc.chainID, tc.height); got != tc.want {
			t.Fatalf("IsCommunitySporkWindowActive(%d, %d) = %v, want %v", tc.chainID, tc.height, got, tc.want)
		}
	}

	// ProtocolParams injection overrides.
	customParams, err := common.AlphanetParams().With(func(c *common.ProtocolParamsConfig) {
		c.ReceiverMismatchEnforcementHeight = 50
		c.ContractReceiveRulesEnforcementHeight = 100
		c.CommunitySporkWindows = [2]common.HeightWindow{
			{Start: 10, End: 20},
			{Start: 30, End: 40},
		}
	})
	if err != nil {
		t.Fatalf("With custom params: %v", err)
	}
	if !AllowReceiverMismatchWithParams(customParams, 49) || AllowReceiverMismatchWithParams(customParams, 50) {
		t.Fatalf("custom ReceiverMismatchEnforcementHeight not honored")
	}
	if ContractReceiveRulesActiveWithParams(customParams, 99) || !ContractReceiveRulesActiveWithParams(customParams, 100) {
		t.Fatalf("custom ContractReceiveRulesEnforcementHeight not honored")
	}
	if IsCommunitySporkWindowActiveWithParams(customParams, 9) ||
		!IsCommunitySporkWindowActiveWithParams(customParams, 10) ||
		!IsCommunitySporkWindowActiveWithParams(customParams, 19) ||
		IsCommunitySporkWindowActiveWithParams(customParams, 20) ||
		!IsCommunitySporkWindowActiveWithParams(customParams, 30) ||
		IsCommunitySporkWindowActiveWithParams(customParams, 40) {
		t.Fatalf("custom CommunitySporkWindows not honored")
	}
}

func TestUncommittedBodyErrorAndIsBodyDeliveryError(t *testing.T) {
	t.Parallel()

	if UncommittedBodyError(nil) != nil {
		t.Fatalf("UncommittedBodyError(nil) must return nil")
	}
	if IsBodyDeliveryError(nil) {
		t.Fatalf("IsBodyDeliveryError(nil) must be false")
	}

	// Wrapping a validation verdict preserves Error(), Unwrap(), and IsValidationError().
	wrapped := UncommittedBodyError(ErrABSignatureInvalid)
	if wrapped.Error() != ErrABSignatureInvalid.Error() {
		t.Fatalf("Error() = %q, want %q", wrapped.Error(), ErrABSignatureInvalid.Error())
	}
	if !errors.Is(wrapped, ErrABSignatureInvalid) {
		t.Fatalf("UncommittedBodyError must unwrap to cause")
	}
	if !IsValidationError(wrapped) {
		t.Fatalf("IsValidationError(UncommittedBodyError(verdict)) must remain true")
	}
	if !IsBodyDeliveryError(wrapped) {
		t.Fatalf("IsBodyDeliveryError(UncommittedBodyError(verdict)) must be true")
	}
	// Idempotent double-wrap.
	if UncommittedBodyError(wrapped) != wrapped {
		t.Fatalf("UncommittedBodyError should not double-wrap")
	}

	// Plain non-verdict body mismatch keeps IsValidationError == false and sets IsBodyDeliveryError == true.
	plain := UncommittedBodyError(errors.New("detailed momentum content mismatch"))
	if IsValidationError(plain) || !IsBodyDeliveryError(plain) {
		t.Fatalf("plain body error: IsValidationError=%v IsBodyDeliveryError=%v, want false/true",
			IsValidationError(plain), IsBodyDeliveryError(plain))
	}

	// Internal errors and AutoReceiveFailedGenerationMismatchError pass through unwrapped.
	dbErr := InternalError(errors.New("pebble I/O fault"))
	if got := UncommittedBodyError(dbErr); got != dbErr || IsBodyDeliveryError(got) || !IsInternalError(got) {
		t.Fatalf("InternalError must not be marked body delivery: got=%v body=%v internal=%v",
			got, IsBodyDeliveryError(got), IsInternalError(got))
	}
	genErr := NewAutoReceiveFailedGenerationMismatchError(ErrAutoReceiveHashMismatch, errors.New("io"))
	if got := UncommittedBodyError(genErr); got != genErr || IsBodyDeliveryError(got) || IsValidationError(got) {
		t.Fatalf("AutoReceiveFailedGenerationMismatchError must not be marked body delivery")
	}

	// Header-committed verdicts are NOT body delivery errors.
	for _, hdrErr := range []error{ErrMVersionInvalid, ErrMSignatureInvalid, ErrMHashInvalid, ErrMChangesHashInvalid} {
		if IsBodyDeliveryError(hdrErr) {
			t.Fatalf("unwrapped header verdict %v must have IsBodyDeliveryError == false", hdrErr)
		}
	}
}
