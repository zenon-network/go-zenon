# 05 — Verifier, Spork Registry, Sentinel Errors & VM Execution Engine

This document specifies Layer 6 (`internal/vm/vmerr`, `internal/vm/verifier`, `internal/vm/abi_common`, `internal/vm/contracts/*`, `internal/vm/supervisor`): all protocol constants, spork IDs, historical mainnet height gates, all 159 sentinel errors (`84` VM/contract + `74` Verifier verdicts + `ErrVerifierInternal`), the exact ordered verification sequences for `AccountBlock` and `Momentum`, and the complete VM execution, rollback, refund, and descendant-chaining state machine.

---

## 1. Spork Registry, Implication Ladder & Historical Mainnet Height Gates

### 1.1 Implemented Sporks Registry (`ImplementedSporksMap` — 8 Sporks)

| Spork Name | `SporkId` (32-Byte Lowercase Hex) | Status |
|---|---|---|
| `AcceleratorSpork` | `6d2b1e6cb4025f2f45533f0fe22e9b7ce2014d91cc960471045fa64eee5a6ba3` | Active on Mainnet |
| `HtlcSpork` | `ceb7e3808ef17ea910adda2f3ab547be4cdfb54de8400ce3683258d06be1354b` | Active on Mainnet |
| `PtlcSpork` | `e59f1e97f1096a18c2bc8421345b2633b11b839adb153e96dc65034c95f83f8d` | Active on Mainnet |
| `BridgeAndLiquiditySpork` | `ddd43466769461c5b5d109c639da0f50a7eeb96ad6e7274b1928a35c431d7b1b` | Active on Mainnet |
| `Libp2pSpork` | `0000000000000000000000000000000000000000000000000000000000000001` | Placeholder (`dev`) |
| `DynamicPlasmaSpork` | `0000000000000000000000000000000000000000000000000000000000000002` | Placeholder (`dev`) |
| `EmbeddedRefundSpork` | `0000000000000000000000000000000000000000000000000000000000000004` | Placeholder (`dev`) |
| `EpochRewardTermsSpork` | `0000000000000000000000000000000000000000000000000000000000000007` | Placeholder (`dev`) |

### 1.2 5-Bit Spork Variant Implication Ladder (`sporkVariantKey`)
`embeddedVariants[32]` is indexed by a 5-bit mask evaluated at `block.MomentumAcknowledged` (**always `false`/`0` when `MomentumAcknowledged.Height == 1`**):
- Bit `0` (`1`): `AcceleratorSpork`
- Bit `1` (`2`): `BridgeAndLiquiditySpork`
- Bit `2` (`4`): `HtlcSpork`
- Bit `3` (`8`): `DynamicPlasmaSpork`
- Bit `4` (`16`): `PtlcSpork`
- **Mandatory Downward Closure** (preserving Mainnet history where `HtlcSpork` enforced slightly before `BridgeAndLiquiditySpork`):
  $$\text{if } (\text{mask} \mathbin{\&} 4) \ne 0 \implies \text{mask} \mathrel{|}= 2; \qquad \text{if } (\text{mask} \mathbin{\&} 2) \ne 0 \implies \text{mask} \mathrel{|}= 1$$
- **Per-Bit Contract Diffs**:
  - **Origin (`0`)**: `Plasma.{Fuse, CancelFuse}`, `Pillar` (all 10, `CollectReward=126,000`), `Token` (all 4), `Sentinel` (all 6, `CollectReward=126,000`), `Swap.{RetrieveAssets}`, `Stake` (all 4, `CollectReward=126,000`), `Spork.{CreateSpork, ActivateSpork}`, `Liquidity.{Update(legacy), Donate}`, `Accelerator.{Donate}`. (`Htlc`, `Ptlc`, `Bridge` absent $\implies$ `ErrContractDoesntExist`.)
  - **`+1` (`AcceleratorSpork`)**: Deploys full `Accelerator` (all 7 methods); adds `Liquidity.{Fund, BurnZnn}`; lowers `Pillar`, `Sentinel`, `Stake` `CollectReward` base plasma from `126,000` to `52,500`.
  - **`+2` (`BridgeAndLiquiditySpork`)**: Deploys `Bridge` (all 20 callable methods); adds `Liquidity.{SetTokenTuple, LiquidityStake, CancelLiquidityStake, UnlockLiquidityStakeEntries, CollectReward(94,500), SetIsHalted, SetAdditionalReward, ChangeAdministrator, ProposeAdministrator, NominateGuardians, Emergency}` and swaps `Liquidity.Update` to `UpdateRewardEmbeddedLiquidityMethod`.
  - **`+4` (`HtlcSpork`)**: Deploys `Htlc` (all 5 methods).
  - **`+8` (`DynamicPlasmaSpork`)**: Adds `Plasma.SetVariables`.
  - **`+16` (`PtlcSpork`)**: Deploys `Ptlc` (all 6 methods).

### 1.3 Historical Height Gates

| Height Gate | Exact Value | Consensus Rule |
|---|---|---|
| `ReceiverMismatchEnforcementHeight` | `10,109,240` | `block.Address != sendBlock.ToAddress` on receives is tolerated **only** when `ChainIdentifier == 1 && frontierHeight < 10,109,240`; rejected with `ErrABFromBlockReceiverMismatch` otherwise. |
| `CommunitySporkAddress` Window 1 | `[10,109,240, 13,243,712)` | Half-open `[Start, End)` where `z1qqvwzz2xq7q5gwk6uhcddgrpxlfcyzc8rsu82s` is authorized in `SporkContract` & `Plasma.SetVariables` (applies regardless of `ChainIdentifier`). |
| `ContractReceiveRules` Gate & `CommunitySporkAddress` Window 2 | `[14,567,887, 19,791,986)` | 1) Window 2 for `CommunitySporkAddress` (applies regardless of `ChainIdentifier`).<br>2) At `momentumHeight >= 14,567,887`, `AccountBlockTransactionInMomentum` enables `contractReceiveRules = true` (zero `BasePlasma`/`TotalPlasma` on `ContractReceive`, full descendant hash/sig/producer/zero-changes/zero-plasma checks). |

---

## 2. Complete Sentinel Error Catalog

### 2.1 VM & Embedded Contract Error Sentinels (`84` Sentinels, JSON-RPC Code `-32000`)

| Constant | Exact Error String | Constant | Exact Error String |
|---|---|---|---|
| `ErrVmRunPanic` | `"supervisor - VM panic"` | `ErrAlreadyRevoked` | `"sentinel is already revoked"` |
| `ErrAutoReceiveChangesHashMismatch` | `"auto-received block has different changes-hash"` | `ErrAlreadyRegistered` | `"sentinel is already registered"` |
| `ErrAutoReceiveHashMismatch` | `"auto-received block has different hash"` | `ErrAlreadyActivated` | `"spork is already activated"` |
| `ErrNothingToWithdraw` | `"nothing to withdraw"` | `ErrInvalidHashType` | `"invalid hash type"` |
| `ErrNotEnoughDepositedQsr` | `"not enough deposited Qsr"` | `ErrInvalidHashDigest` | `"invalid hash digest"` |
| `ErrInvalidTokenOrAmount` | `"invalid token or amount"` | `ErrInvalidPreimage` | `"invalid preimage"` |
| `ErrNotContractAddress` | `"not a contract address"` | `ErrInvalidPointType` | `"invalid point type"` |
| `ErrContractDoesntExist` | `"contract doesn't exist"` | `ErrInvalidPointLock` | `"invalid point lock"` |
| `ErrContractMethodNotFound` | `"method not found in the abi"` | `ErrInvalidPointSignature` | `"invalid signature"` |
| `ErrDataNonExistent` | `"data non existent"` | `ErrInvalidPointScalar` | `"invalid scalar"` |
| `ErrUnpackError` | `"invalid unpack method data"` | `ErrInvalidDestination` | `"invalid destination"` |
| `ErrInsufficientBalance` | `"insufficient balance for transfer"` | `ErrReclaimSignatureRequired` | `"reclaim signature required"` |
| `ErrPermissionDenied` | `"address cannot call this method"` | `ErrNoReclaimLock` | `"no reclaim lock"` |
| `ErrInvalidArguments` | `"invalid arguments"` | `ErrUnknownNetwork` | `"unknown network"` |
| `ErrInvalidB64Decode` | `"invalid b64 decode"` | `ErrInvalidToAddress` | `"invalid destination address"` |
| `ErrForbiddenParam` | `"forbidden parameter"` | `ErrBridgeNotInitialized` | `"bridge info is not initialized"` |
| `ErrNotEnoughSlots` | `"not enough slots left"` | `ErrOrchestratorNotInitialized` | `"orchestrator info is not initialized"` |
| `ErrReclaimNotDue` | `"entry is not expired"` | `ErrTokenNotBridgeable` | `"token not bridgeable"` |
| `ErrInvalidExpirationTime` | `"invalid expiration time"` | `ErrNotGuardian` | `"sender is not a guardian"` |
| `ErrExpired` | `"expired"` | `ErrTokenNotRedeemable` | `"token not redeemable"` |
| `ErrUpdateTooRecent` | `"last update was too recent"` | `ErrBridgeHalted` | `"bridge is halted"` |
| `ErrEpochUpdateTooRecent` | `"epoch update was too recent"` | `ErrInvalidRedeemPeriod` | `"invalid redeem period"` |
| `ErrAcceleratorEnded` | `"accelerator period ended"` | `ErrInvalidRedeemRequest` | `"invalid request"` |
| `ErrAcceleratorInvalidFunds` | `"invalid accelerator funds"` | `ErrInvalidTransactionHash` | `"invalid transaction hash"` |
| `ErrInvalidDescription` | `"invalid description"` | `ErrInvalidNetworkName` | `"invalid network name"` |
| `ErrInvalidName` | `"invalid name"` | `ErrInvalidContractAddress` | `"invalid contract address"` |
| `ErrNotUnique` | `"name or producing address not unique"` | `ErrInvalidToken` | `"invalid token standard or token address"` |
| `ErrNotActive` | `"pillar is not active"` | `ErrTokenNotFound` | `"token not found"` |
| `ErrIDNotUnique` | `"there is another token with the same id"` | `ErrInvalidEDDSASignature` | `"invalid ed25519 signature"` |
| `ErrTokenInvalidText` | `"invalid token name/symbol/domain/decimals"` | `ErrInvalidEDDSAPubKey` | `"invalid eddsa public key"` |
| `ErrTokenInvalidAmount` | `"invalid token total/max supply"` | `ErrInvalidECDSASignature` | `"invalid secp256k1 signature"` |
| `ErrRevokeNotDue` | `"staking period still active"` | `ErrInvalidDecompressedECDSAPubKeyLength` | `"invalid decompressed secp256k1 public key length"` |
| `ErrStakeAlreadyRevoked` | `"stake entry is already revoked"` | `ErrInvalidCompressedECDSAPubKeyLength` | `"invalid compressed secp256k1 public key length"` |
| `ErrInvalidStakingPeriod` | `"invalid staking period"` | `ErrInvalidCompressedECDSAPubKey` | `"invalid compressed secp256k1 public key"` |
| `ErrBlockPlasmaLimitReached` | `"plasma limit for account-block reached"` | `ErrNotAllowedToChangeTss` | `"changing the tss public key is not allowed"` |
| `ErrNotEnoughPlasma` | `"not enough plasma on account"` | `ErrInvalidJsonContent` | `"metadata does not respect the JSON format"` |
| `ErrNotEnoughTotalPlasma` | `"not enough TotalPlasma provided for account-block (PoW + Fused)"` | `ErrInvalidMinAmount` | `"invalid min amount"` |
| `ErrInvalidSwapCode` | `"invalid swap code"` | `ErrTimeChallengeNotDue` | `"time challenge not due"` |
| `ErrInvalidSignature` | `"invalid secp256k1 signature"` | `ErrNotEmergency` | `"bridge not in emergency"` |
| `ErrInvalidGuardians` | `"invalid guardians"` | `ErrSecurityNotInitialized` | `"security not initialized"` |
| `ErrBridgeNotHalted` | `"bridge not halted"` | `ErrInvalidPercentages` | `"invalid percentages"` |
| `ErrInvalidRewards` | `"invalid liquidity stake rewards"` | `ErrABDataTrailingBytes` | `"account-block data has trailing bytes past ABI-encoded arguments"` |

### 2.2 Verifier Verdict Sentinels (`74` Validation Verdicts + `ErrVerifierInternal`)
- **Non-Validation Internal Sentinel**: `ErrVerifierInternal` (`"internal error while verifying"`, wrapped via `InternalError(err)` $\to$ `"internal error while verifying - <err>"`; **`IsValidationError` returns `false`**!).
- **Dual-Unwrapping Descendant Wrapper**: `DescendantVerifyError(err)` formats `"account-block descendant block failed to pass verifications - <err>"` and unwraps to `[ErrABDescendantVerify, err]`.
- **49 `ErrAB*` Verdicts**:
  - `ErrABVersionMissing`: `"account-block version is missing"`
  - `ErrABVersionInvalid`: `"account-block version is invalid"`
  - `ErrABChainIdentifierMissing`: `"account-block chain-identifier is missing"` *(emitted by **momentum** verifier!)*
  - `ErrABChainIdentifierMismatch`: `"account-block chain-identifier mismatch (belongs to another chain)"` *(emitted by **momentum** verifier!)*
  - `ErrABTypeInvalidExternal`: `"account-block type is invalid (batched blocks should not exist as stand-alone)"`
  - `ErrABTypeMissing`: `"account-block type is missing"`
  - `ErrABTypeMustNotBeGenesis`: `"account-block type must not be genesis"`
  - `ErrABTypeUnsupported`: `"account-block type is not supported"`
  - `ErrABTypeMustBeContract`: `"account-block type is not suitable for contracts"`
  - `ErrABTypeMustBeUser`: `"account-block type is not suitable for user-blocks"`
  - `ErrABMHeightMissing`: `"account-block height must be higher than 0"`
  - `ErrABPrevHeightExists`: `"account-block prevHeight is cemented but has different hash"`
  - `ErrABPrevHasCementedOnTop`: `"account-block prevHash exists but it has a cemented block on top of it"`
  - `ErrABPrevHashMissing`: `"account-block prevHash must not be zero"`
  - `ErrABPrevHashMustBeZero`: `"account-block prevHash must be zero"`
  - `ErrABAmountNegative`: `"account-block amount can't be negative"`
  - `ErrABAmountTooBig`: `"account-block amount is too big"`
  - `ErrABAmountMustBeZero`: `"account-block amount must be zero"`
  - `ErrABZtsMissing`: `"account-block zts is missing (non-zero amount)"`
  - `ErrABZtsMustBeZero`: `"account-block zts must be zero"`
  - `ErrABToAddressMustBeZero`: `"account-block to-address must be zero"`
  - `ErrABHashMissing`: `"account-block hash must not be zero"`
  - `ErrABHashInvalid`: `"account-block hash is different than the one computed"`
  - `ErrABDataTooBig`: `"account-block data field is too big"`
  - `ErrABPublicKeyWrongAddress`: `"account-block publicKey doesn't correspond to the address"`
  - `ErrABPublicKeyMissing`: `"account-block publicKey is missing"`
  - `ErrABPublicKeyMustBeZero`: `"account-block publicKey must be zero"`
  - `ErrABSignatureInvalid`: `"account-block signature is invalid"`
  - `ErrABSignatureMissing`: `"account-block signature is missing"`
  - `ErrABSignatureMustBeZero`: `"account-block signature must be zero"`
  - `ErrABPoWInvalid`: `"account-block nonce/difficulty is invalid"`
  - `ErrABDescendantMustBeZero`: `"account-block descendant blocks must be empty"`
  - `ErrABDescendantVerify`: `"account-block descendant block failed to pass verifications"`
  - `ErrABPlasmaMustBeZero`: `"account-block base/total plasma must be zero"`
  - `ErrABPreviousMissing`: `"account-block previous block is missing"`
  - `ErrABMAGap`: `"account-block momentum-acknowledged points to an older momentum than previous"`
  - `ErrABMAMustBeTheSame`: `"account-block momentum-acknowledged must have the same value for batched blocks"`
  - `ErrABMAInvalidForAutoGenerated`: `"account-block momentum-acknowledged points to invalid momentum for auto-generated blocks"`
  - `ErrABMAMissing`: `"account-block momentum-acknowledged points to missing momentum"`
  - `ErrABMAMustNotBeZero`: `"account-block momentum-acknowledged missing"`
  - `ErrABMAStale`: `"account-block momentum-acknowledged predates a spork enforced at the frontier momentum"`
  - `ErrABFromBlockHashMissing`: `"account-block from-block-hash is not provided"`
  - `ErrABFromBlockHashMustBeZero`: `"account-block from-block-hash must be zero"`
  - `ErrABFromBlockMissing`: `"account-block from-block doesn't exist"`
  - `ErrABFromBlockAlreadyReceived`: `"account-block from-block already received"`
  - `ErrABFromBlockReceiverMismatch`: `"account-block from-block receiver mismatch"`
  - `ErrABSequencerNothing`: `"account-block failed to pass sequencer checks. Nothing to receive"`
  - `ErrABSequencerNotNext`: `"account-block failed to pass sequencer checks. Not next in line to receive"`
  - `ErrABDataMustBeEmpty`: `"account-block data must be empty on receive blocks"`
- **25 `ErrM*` Verdicts**:
  - `ErrMMissing`: `"missing momentum"`
  - `ErrMVersionMissing`: `"momentum version is missing"`
  - `ErrMVersionInvalid`: `"momentum version is invalid"`
  - `ErrMChainIdentifierMissing`: `"momentum chain-identifier is missing"` *(emitted by **account-block** verifier!)*
  - `ErrMChainIdentifierMismatch`: `"momentum chain-identifier mismatch (belongs to another chain)"` *(emitted by **account-block** verifier!)*
  - `ErrMDataMustBeZero`: `"momentum data must be zero"`
  - `ErrMChangesHashInvalid`: `"momentum changes-hash is different than the one computed"`
  - `ErrMHashInvalid`: `"momentum hash is different than the one computed"`
  - `ErrMContentTooBig`: `"momentum content is too big"`
  - `ErrMTimestampMissing`: `"momentum timestamp is missing"`
  - `ErrMTimestampInTheFuture`: `"momentum timestamp is in the future (more than 10 seconds)"`
  - `ErrMTimestampNotIncreasing`: `"momentum timestamp is lower than previous timestamp"`
  - `ErrMSignatureMissing`: `"momentum signature is missing"`
  - `ErrMPublicKeyMissing`: `"momentum publicKey is missing"`
  - `ErrMSignatureInvalid`: `"momentum signature is invalid"`
  - `ErrMPrevHashMissing`: `"momentum prevHash must not be zero"`
  - `ErrMNotGenesis`: `"momentum is not genesis-momentum"`
  - `ErrMProducerInvalid`: `"momentum producer is invalid"`
  - `ErrMPreviousMissing`: `"momentum previous momentum is missing"`
  - `ErrMMinimumValueInvalid`: `"momentum minimum value is invalid"`
  - `ErrMStaleAcknowledgement`: `"momentum content has an account-block whose momentum-acknowledged predates a spork enforced at the parent momentum"`
  - `ErrMContractBlocksTooMany`: `"exceeded maximum allowed contract account blocks in momentum"`
  - `ErrMBlockPriceTooSmall`: `"block price is too small"`
  - `ErrMFusionPriceMismatch`: `"mismatch in momentum fusion price"`
  - `ErrMWorkPriceMismatch`: `"mismatch in momentum work price"`

---

## 3. Exact Ordered Verification Sequences

### 3.1 `AccountBlock` (`strictPoW=true`) & `AccountBlockInMomentum` (`strictPoW=false`)
1. Reject external `BlockTypeContractSend (4)` $\implies$ `ErrABTypeInvalidExternal`.
2. **`getContext(block)`**:
   - `Height == 0` $\implies$ `ErrABMHeightMissing`.
   - `Height == 1 && PreviousHash != ZeroHash` $\implies$ `ErrABPrevHashMustBeZero`.
   - `Height != 1 && PreviousHash == ZeroHash` $\implies$ `ErrABPrevHashMissing`.
   - `MomentumAcknowledged == ZeroHashHeight` $\implies$ `ErrABMAMustNotBeZero`.
   - Load `frontierStore`; if `IsEmbeddedAddress(Address)`, verify `MomentumAcknowledged` is canonical in `frontierStore` (`ErrABMAMissing`).
   - Load `accountStore = GetAccountStore(Address, anchorPrev)` where `anchorPrev = block.DescendantBlocks[0].Previous()` when `len(block.DescendantBlocks) > 0` (else `(PreviousHash, Height-1)`); if `nil`:
     - Read `globalStore = frontierStore.GetAccountStore(Address)`, `globalFrontier = globalStore.Frontier()`.
     - If `globalFrontier != nil && globalFrontier.Height > anchorPrev.Height`: if `globalStore.ByHash(anchorPrev.Hash) != nil` $\implies$ `ErrABPrevHasCementedOnTop`, else $\implies$ `ErrABPrevHeightExists`.
     - Else $\implies$ `ErrABPreviousMissing`.
3. **`accountBlockVerifier.all()`** (exact order `1..12`):
   1. **`version`**: `== 0` $\implies$ `ErrABVersionMissing`; `!= 1` $\implies$ `ErrABVersionInvalid`.
   2. **`chainIdentifier`**: `== 0` $\implies$ `ErrMChainIdentifierMissing`; `!= frontier.ChainIdentifier()` $\implies$ wrap `ErrMChainIdentifierMismatch`.
   3. **`blockType`**: `== 0` $\implies$ `ErrABTypeMissing`; `== 1` $\implies$ `ErrABTypeMustNotBeGenesis`; $\notin \{2..5\}$ $\implies$ `ErrABTypeUnsupported`; contract $\notin \{4,5\}$ $\implies$ `ErrABTypeMustBeContract`; user $\notin \{2,3\}$ $\implies$ `ErrABTypeMustBeUser`.
   4. **`amounts`**:
      - Send (`{2,4}`): `Amount >= 2^255` (`ErrABAmountTooBig`; negative JSON amounts are rejected at decode while `ErrABAmountNegative` is retained in `vmerr` for sentinel parity), `Amount > 0 && TokenStandard == Zero` (`ErrABZtsMissing`), `FromBlockHash != ZeroHash` (`ErrABFromBlockHashMustBeZero`).
      - Receive (`{3,5}`): `Amount != 0` (`ErrABAmountMustBeZero`), `TokenStandard != Zero` (`ErrABZtsMustBeZero`), `ToAddress != ZeroAddress` (`ErrABToAddressMustBeZero`), `FromBlockHash == ZeroHash` (`ErrABFromBlockHashMissing`).
   5. **`pow`**: If `Difficulty != 0`: embedded $\implies$ `ErrABPoWInvalid`; `strictPoW && Difficulty > 315_000_000_000_000` $\implies$ `ErrABPoWInvalid`; `Difficulty < (1<<63) && !CheckPoWNonce` $\implies$ `ErrABPoWInvalid`.
   6. **`previous`**: Re-verify height/prevHash, `accountStore.Identifier() == anchorPrev` (`ErrABPreviousMissing`), and gap-free descendant contiguity `accountStore -> d_0 -> ... -> d_{k-1} -> block` with `d_i.Address == block.Address`.
   7. **`momentumAcknowledged`**:
      - Verify `MomentumAcknowledged` is canonical in `frontierStore` (`ErrABMAMissing`).
      - If `ContractReceive`: all `DescendantBlocks` must share `MomentumAcknowledged` (`ErrABMAMustBeTheSame`); `confHeight` of `FromBlockHash` must equal `MA.Height`, OR equal `EmbeddedRefundRecoveryHeight` when recovering an embedded `Token.Burn()` call (`0x3395ab94`) confirmed before `EmbeddedRefundSpork` (`ErrABMAInvalidForAutoGenerated`).
      - If user block with `Height > 1`: `prevBlock.MA.Height <= block.MA.Height` (`ErrABMAGap`).
   8. **`powSporkRules` (PR #346)**: If `Difficulty > 315_000_000_000_000`: if `strictPoW` or `DynamicPlasmaSpork` active at `MA` $\implies$ `ErrABPoWInvalid`; if `Difficulty >= (1<<63)` and `!CheckPoWNonceLegacy` $\implies$ `ErrABPoWInvalid`.
   9. **`acknowledgementRecency`**: For user blocks, run `AcknowledgementRequirement.Check(block)` at `frontierStore` (`ErrABMAMissing` if zero/ahead/non-canonical; `ErrABMAStale` if older than 360 momentums or predating an enforced spork).
   10. **`fromHash`**: For receives, verify `sendBlock` exists and `confHeight <= MA.Height` (`ErrABFromBlockMissing`), `Address == sendBlock.ToAddress` (unless `ChainId == 1 && frontierHeight < 10_109_240`, else `ErrABFromBlockReceiverMismatch`), and `!accountStore.IsReceived(FromBlockHash)` (`ErrABFromBlockAlreadyReceived`).
   11. **`sequencer`**: For `ContractReceive`, verify `SequencerFront` exists and was confirmed at `<= MA.Height` (`ErrABSequencerNothing`) and equals `sendBlock.Header()` (`ErrABSequencerNotNext`).
   12. **`receiveData`**: For `UserReceive` with `len(Data) > 0`, if `DynamicPlasmaSpork` active at `MA` $\implies$ `ErrABDataMustBeEmpty`.

### 3.2 `AccountBlockTransaction` (`contractReceiveRules=true`) & `InMomentum` (`contractReceiveRules = momHeight >= 14_567_887`)
1. Reject external `BlockTypeContractSend` (`ErrABTypeInvalidExternal`).
2. `getContext(tx.Block)`.
3. **`hash`**: `Hash == ZeroHash` (`ErrABHashMissing`); `ComputeHash() != Hash` (`ErrABHashInvalid`).
4. **`signature`**: Embedded must have empty `PublicKey` (`ErrABPublicKeyMustBeZero`) & `Signature` (`ErrABSignatureMustBeZero`). User requires non-empty `Signature` (`ErrABSignatureMissing`), non-empty `PublicKey` (`ErrABPublicKeyMissing`), `len(PublicKey) == 32 && VerifyEd25519(PublicKey, Hash, Signature)` (`ErrABSignatureInvalid`).
5. **`producer`**: User `PubKeyToAddress(PublicKey) == Address` (`ErrABPublicKeyWrongAddress`).
6. **`plasmaFields`**: If `contractReceiveRules && isContractReceive && (BasePlasma != 0 || TotalPlasma != 0)` $\implies$ `ErrABPlasmaMustBeZero`.
7. **`descendantBlocks`**: Non-`ContractReceive` must have 0 descendants (`ErrABDescendantMustBeZero`). Each descendant must have `BlockType == BlockTypeContractSend` (`DescendantVerifyError(ErrABTypeMustBeContract)`), `ChangesHash == ZeroHash`, match `MA` (`ErrABMAMustBeTheSame`), pass `accountBlockVerifier.all()` against its chained intermediate overlay view, and when `contractReceiveRules == true` also pass `hash()`, `signature()`, `producer()`, `BasePlasma == 0 && TotalPlasma == 0`, and empty grandchildren (wrapping any failure in `DescendantVerifyError`).

### 3.3 `MomentumStatic`, `Momentum` & `MomentumTransaction`
- **`MomentumStatic(m)` (with PR #350)**:
  1. `m == nil` $\implies$ `ErrMMissing` (`"missing momentum"`).
  2. `m.ComputeHash() != m.Hash` $\implies$ `ErrMHashInvalid`.
  3. `len(m.Signature) == 0` $\implies$ `ErrMSignatureMissing`.
  4. `len(m.PublicKey) == 0` $\implies$ `ErrMPublicKeyMissing`.
  5. `len(m.PublicKey) != 32 || !VerifyEd25519(m.PublicKey, m.Hash, m.Signature)` $\implies$ **`ErrMSignatureInvalid`** (NEVER `ErrVerifierInternal`!).
- **`Momentum(detailed)`** (exact order):
  1. `getContext`: `Height == 1` (`ErrMNotGenesis`), `PreviousHash == ZeroHash` (`ErrMPrevHashMissing`), load `momentumStore` at `(PreviousHash, Height-1)` (`ErrMPreviousMissing`).
  2. Check `isDP = momentumStore.IsSporkActive(DynamicPlasmaSpork)`.
  3. `chainIdentifier` (`ErrABChainIdentifierMissing` / `ErrABChainIdentifierMismatch`).
  4. `version`: `== 0` (`ErrMVersionMissing`); `isDP ? Version == 2 : Version == 1` (`ErrMVersionInvalid`).
  5. `timestamp`: `== 0` (`ErrMTimestampMissing`), `> Now() + 10s` (`ErrMTimestampInTheFuture`), `<= prev.Timestamp` (`ErrMTimestampNotIncreasing`).
  6. `previous` (`ErrMPreviousMissing`).
  7. `data`: `len(Data) != 0` (`ErrMDataMustBeZero`).
  8. `nextFusionPrice` & `nextWorkPrice`: if `Version < 2`, `!= 0` $\implies$ `UncommittedBodyError(ErrMDataMustBeZero)` (since V1 price fields are outside `Momentum.ComputeHash()`); if `Version >= 2`, `< 1000` $\implies$ `ErrMMinimumValueInvalid`.
  9. `content`: check `len(Content) <= maxContent` (`ErrMContentTooBig`, where `maxContent = 100` pre-DP and `MaxBasePlasmaInMomentum / 21_000 + MaxBasePlasmaInMomentum / 52_500` post-DP, `280` at defaults); verify exact positional equality `AccountBlocks[i].Header() == Content[i]` before any other body work (returning a non-verdict body-delivery error `IsBodyDeliveryError == true, IsValidationError == false` on size/order/header mismatch so peers cannot poison a canonical momentum hash); wire-body-dependent failures on uncommitted `AccountBlocks` bytes (`MomentumVM` commitment/block/commit/non-empty `ChangesHash` mismatches, post-DP 8 MiB encoded-size overflow, and body-tampered Step 9/10 errors) are similarly marked with `UncommittedBodyError` (`IsBodyDeliveryError == true`). `rejectedCandidates` enforces a **strict allow-list** recording a momentum hash **ONLY** for pure, timeless header verdicts committed to by `ComputeHash() == Hash` — explicitly excluding clock-dependent `ErrMTimestampInTheFuture`, fields outside the version's hash preimage (such as V1 `NextFusionPrice`/`NextWorkPrice`), hash-mismatch, signature/pubkey/producer, body-delivery, and batch-shape defects (these still quarantine a peer that served the momentum **on request**; a peer that only relayed it is never penalized, and `ErrMTimestampInTheFuture` over a momentum signed by the producer elected for its slot penalizes nobody, see [spec/08 §2.2](./08-NETWORK-SYNC-PILLAR-RPC-CLI.md)). If `isDP`, `VerifyMomentum` checks cumulative lower-bound `blk.ProtoSizeMinExecuted() <= 8_388_608` (so peer-inflated uncommitted `BasePlasma`/`TotalPlasma` varints cannot trigger false pre-execution rejections, while `MomentumVM.ApplyMomentum` enforces exact post-execution `len(execBlk.SerializeProto()) <= 8_388_608` via `UncommittedBodyError(ErrMContentTooBig)`), verifies `contractBlockCount <= MaxBasePlasmaInMomentum / 52_500` (`ErrMContractBlocksTooMany`), verifies `ValidPrice` (`ErrMBlockPriceTooSmall`) using **recomputed `CanonicalBasePlasma`** (never trusting wire `BasePlasma`!), verifies total attributed user base plasma `<= MaxBasePlasmaInMomentum` (`ErrMContentTooBig`), verifies `NextFusionPrice` (`have <locallyComputed>, want <momentumCarried>: %w` wrapping `ErrMFusionPriceMismatch`) & `NextWorkPrice` (`have <locallyComputed>, want <momentumCarried>: %w` wrapping `ErrMWorkPriceMismatch`), and verifies per-address gap-free `Previous()` contiguity strictly in `Content` order.
  10. `acknowledgementRecency`: check all `AccountBlocks` against `AcknowledgementRequirement` built at `momentumStore` (`ErrMStaleAcknowledgement`).
- **`MomentumTransaction(tx)`**:
  1. `PatchHash(tx.Changes) == tx.Momentum.ChangesHash` (`ErrMChangesHashInvalid`).
  2. `MomentumStatic(tx.Momentum)`.
  3. `sealVerifier.VerifySeal(parentStore, tx.Momentum)` (`ErrMProducerInvalid`; maps `ErrElectionBeforeGenesis` to `vmerr.InternalError`).

---

## 4. VM Execution, Rollback, Refund & Descendant Chaining (`internal/vm`)

1. **`enoughPlasma(ctx, block)`**:
   - Embedded sender: `0` plasma, no-op.
   - User sender: verify `FusedPlasma <= available` (`ErrNotEnoughPlasma`), compute `TotalPlasma = min(MaxPoWPlasma, Difficulty/1500) + FusedPlasma <= MaxPlasmaForAccountBlock` (`ErrBlockPlasmaLimitReached`), compute `BasePlasma = GetBasePlasmaForAccountBlock` (`ErrNotEnoughTotalPlasma` if `TotalPlasma < BasePlasma`), and unconditionally write `AddChainPlasma(FusedPlasma)` to `[0x05]` (even when `FusedPlasma == 0`).
2. **`applySend(block)`**:
   - If `IsEmbeddedAddress(ToAddress)`: resolve `GetEmbeddedMethod` (`ErrContractDoesntExist` / `ErrContractMethodNotFound`); if post-DP run `CheckNoTrailingBytes` (`ErrABDataTrailingBytes`); run `method.ValidateSendBlock(block)` (**which re-packs `block.Data` canonically!**); if post-DP run `checkSporkGatedSendRules` (all 6 rules):
     - `Liquidity.SetTokenTuple`: any token `% > 10_000` or (when `len > 0`) `sumZnn != 10_000 || sumQsr != 10_000` $\implies$ `ErrInvalidPercentages`.
     - `Htlc.Unlock`: `len(preimage) > 255` $\implies$ `ErrInvalidPreimage`.
     - `Bridge.UpdateWrapRequest` / `Bridge.UnwrapToken`: `len(sigStr) > 88` $\implies$ `ErrInvalidECDSASignature`.
     - `Bridge.NominateGuardians` / `Liquidity.NominateGuardians`: `len < 5 || len > 30 || duplicate` $\implies$ `ErrInvalidGuardians`.
     - `Bridge.ChangeTssECDSAPubKey` (PR #347): 33B `PubKey` not on `secp256k1` $\implies$ `ErrInvalidCompressedECDSAPubKey`.
     - `Bridge.RemoveTokenPair`: `TokenStandard == ZeroTokenStandard` $\implies$ `ErrForbiddenParam` (accepted on send pre-DP).
   - `applyTransfer(block)`: if `TokenStandard != Zero`, check `balance >= Amount` (`ErrInsufficientBalance`); ALWAYS write `SubBalance(TokenStandard, Amount)` (writing exact 32-byte BE balance entry—32 zero bytes even when `TokenStandard == Zero` or `Amount == 0`!).
   - *External Block Verification & Hash Re-Check*: `Supervisor` runs transaction-level verification (hash, signature, producer) BEFORE building the VM context and executing send validation. After VM execution, only if `block.ComputeHash() != preHash` (e.g. canonical ABI repacking mutated `block.Data`), `Supervisor` re-runs `verify(tx)` and rejects with `ErrABHashInvalid`!
3. **`applyReceive(block)` (`UserReceive`)**: `MarkAsReceived(FromBlockHash)` (`[0x06] || hash -> be_u64(1)`) + unconditional `AddBalance(sendBlock.TokenStandard, sendBlock.Amount)` (writing 32 zero bytes even when `TokenStandard == Zero`).
4. **`generateEmbeddedReceive(fromBlockHash)` (`ContractReceive`)**:
   - **Step 0 (Historical `targetMA` Anchor & Fatal `vmerr.InternalError` Classification)**: Compute `targetMA = max(accountFrontierMA, sendMA)` and load the exact historical `MomentumStore` at `targetMA` (failing closed with `vmerr.InternalError` if unavailable — never substituting a newer frontier `MomentumStore`). Any underlying KV read/iteration error (`!= storage.ErrNotFound`), corrupt balance or `abi.ErrInvalidVariableData` unpack error, `Pillar.Update` `EpochStats` error, or context cancellation wraps `vmerr.InternalError`, aborting `GenerateEmbeddedReceive` fatally **without** emitting a status-2 rollback block. Receive-side `0.0.11` consensus hardening (`abi_common.IsConsensusHardeningEnforced(ctx)` $\iff$ `DynamicPlasmaSpork`) gates post-spork `Uint256` overflow/underflow checks (`AddReward`, `DepositQsr`, `Token.Burn`, `Plasma.CancelFuse`, `Liquidity.Update` shares), overflow-safe `TimeChallenge`, `PTLC` `VerifyBIP340Strict` (`mod n`), `Bridge.Redeem`/`RemoveTokenPair`, and `Pillar` `RegisterLegacy`/`Update` zero-backer refunds.
   - **Step 1**: `SequencerPopFront()` (**before `Save()`**, so `[0x07]` advances even on validation rollback!).
   - **Step 2**: Post-`EmbeddedRefundSpork` contract-to-contract empty-data refund deposit: unconditional `AddBalance(sendBlock.TokenStandard, sendBlock.Amount)` and `finalizeEmbedded(nil, nil)`.
   - **Step 3**: `GetEmbeddedMethod` (`ErrContractMethodNotFound` $\implies$ `rollbackEmbedded` before `Save()`).
   - **Step 4**: `Save()`, unconditional `AddBalance(sendBlock.TokenStandard, sendBlock.Amount)` (even for `ZeroTokenStandard`), run `(descendants, err) = method.ReceiveBlock(ctx, sendBlock)`. On validation error (not `vmerr.InternalError`), call `rollbackEmbedded`.
   - **Step 5**: Apply `vm.applySend(dblock)` on each descendant in order; if **any** descendant fails validation, call `rollbackEmbedded` (rolling back `ReceiveBlock` AND all prior descendants!).
   - **Step 6**: `Done()` and `finalizeEmbedded(descendants, nil)`.
5. **`rollbackEmbedded(fromBlockHash, methodErr)`**:
   - `Reset()` (rewinds to `Save()`, keeping `SequencerPopFront()`), unconditional `AddBalance(sendBlock.TokenStandard, sendBlock.Amount)` (even for `ZeroTokenStandard`).
   - If `sendBlock.Amount > 0`: build refund `ContractSend` (`ToAddress = sendBlock.Address`, `Amount = sendBlock.Amount`, `TokenStandard = sendBlock.TokenStandard`, `Data = []`).
     - Pre-`EmbeddedRefundSpork` (or user `ToAddress`): run `vm.applySend(dBlock)` *(if `ToAddress` is a contract pre-spork, `applySend` fails with `ErrContractMethodNotFound`, stalling the contract's mailbox until `EmbeddedRefundSpork`!)*.
     - Post-`EmbeddedRefundSpork` when `IsEmbeddedAddress(ToAddress)`: run `vm.applyTransfer(dBlock)` directly.
   - Return `finalizeEmbedded(descendants, methodErr)`.
6. **`finalizeEmbedded` & `AutoReceiveMismatch` (Issue #239)**:
   - Descendants `dblock_0 .. dblock_{k-1}` occupy heights `prevHeight + 1 .. prevHeight + k` (`ChangesHash = ZeroHash`), and parent `ContractReceive` occupies `prevHeight + k + 1` with 8-byte `Data = be_u64(1)` (success) or `be_u64(2)` (rolled-back failure).
   - When verifying an external `ContractReceive` whose `ChangesHash` or `Hash` differs from local `generated`: if local generation encountered an execution or rollback fault (`execErr != nil || rbCause != nil`), return `AutoReceiveFailedGenerationMismatchError` (treated as transient/non-validation so peers are not falsely penalized on local DB faults); otherwise return `AutoReceiveMismatchError` unwrapping to `ErrAutoReceiveChangesHashMismatch` or `ErrAutoReceiveHashMismatch`.
