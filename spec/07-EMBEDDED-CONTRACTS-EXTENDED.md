# 07 — Embedded Contracts Specification (Part B: Accelerator, Swap, HTLC, PTLC, Bridge, Liquidity)

This document specifies the remaining 6 embedded contracts (`Accelerator`, `Swap`, `HTLC`, `PTLC`, `Bridge`, and `Liquidity`) in 100% clean-room detail—every ABI method & storage variable signature, 4-byte `SHA3-256` selector, plasma tier, storage key layout, endianness rule, cryptographic signing preimage, spork gate, `ValidateSendBlock` check order, and `ReceiveBlock` state transition.

---

## 1. `AcceleratorContract` (`z1qxemdeddedxaccelerat0rxxxxxxxxxxp4tk22`)

### 1.1 Methods & Storage Variables (`AcceleratorSpork`, except `Donate` at Genesis)
- `Donate()` (`0xcb7f8b2a`, `52,500`), `Update()` (`0x20093ea6`, `73,500`), `CreateProject(string,string,string,uint256,uint256)` (`0x77c044b6`, `52,500`), `AddPhase(hash,string,string,string,uint256,uint256)` (`0xc7e13ddc`, `52,500`), `UpdatePhase(hash,string,string,string,uint256,uint256)` (`0xc1d7d323`, `52,500`), `VoteByName(hash,string,uint8)` (`0x5c6c1064`, `52,500`), `VoteByProdAddress(hash,uint8)` (`0x90ed001c`, `52,500`).
- **Storage**:
  - `[0x0c] || projectId[32]` $\to$ `project(hash id, address owner, string name, string description, string url, uint256 znnFundsNeeded, uint256 qsrFundsNeeded, int64 creationTimestamp, int64 lastUpdateTimestamp, uint8 status, hash[] phaseIds)`
  - `[0x0d] || phaseId[32]` $\to$ `phase(hash id, hash projectId, string name, string description, string url, uint256 znnFundsNeeded, uint256 qsrFundsNeeded, int64 creationTimestamp, int64 acceptedTimestamp, uint8 status)`
  - `ABICommon`: `[0x81]` (`lastUpdate`), `[0x85] || id[32] || SHA3_256(name)[0..20]` (`pillarVote`), `[0x86] || id[32]` (`votableHash`).
- **Enums**: Status `0` `Voting`, `1` `Active`, `2` `Paid`, `3` `Closed`, `4` `Completed`; Vote `0` `Yes`, `1` `No`, `2` `Abstain` (`>= 3` $\implies$ `ErrForbiddenParam`).

### 1.2 Ordered Checks & State Transitions
- **`IsAcceleratorRunning`**: `genesisTs + 622_080_000 >= frontierTs` (`ErrAcceleratorEnded` on `CreateProject`, `AddPhase`, `UpdatePhase`, `Update`).
- **`checkMetaDataStatic`** (order): 1) `1 <= len(name) <= 30` (`ErrInvalidName`), 2) `1 <= len(description) <= 240` (`ErrInvalidDescription`), 3) `len(url) > 0` matching `^([Hh][Tt][Tt][Pp][Ss]?://)?[a-zA-Z0-9]{2,60}\.[a-zA-Z]{1,6}([-a-zA-Z0-9()@:%_+.~#?&/=]{0,100})$` (`ErrForbiddenParam`), 4) `znnFundsNeeded <= 500_000_000_000 && qsrFundsNeeded <= 5_000_000_000_000` (`ErrAcceleratorInvalidFunds`).
- **Quorum (`checkAcceleratorVotes`)**: Pre-DP counts all stored votes under `[0x85] || id`; **post-DP counts only votes whose `Name` is in `activePillars`** (resolved via shared `pillar.ListActivePillarsFromStore` scanning `PillarContract` `[0x01] || SHA3_256(name)` in deterministic ascending KV key order, wrapping cross-contract storage/unpack faults as `vmerr.InternalError`). Accepted iff **`Yes > No && Total * 100 > N * 33`**.
- **`CreateProject`**: `checkMetaDataStatic` + `1 ZNN` fee (`ErrInvalidTokenOrAmount`); saves `project` (`Status = 0`) and `[0x86]`.
- **`AddPhase` / `UpdatePhase`**: **No token/amount check on send!** `AddPhase` checks `Owner == sender`, `project.Status == 1`, last phase `Status == 2` (if any), appends `sendBlock.Hash` to `PhaseIds`, updates `LastUpdateTimestamp`, writes `[0x86]`, and runs `checkPhaseFunds` (`ErrAcceleratorInvalidFunds`). `UpdatePhase` checks `Owner == sender`, `len(proj.PhaseIds) > 0` (`ErrDataNonExistent`), current phase `Status == 0`, replaces `PhaseIds[last]` (leaving `LastUpdateTimestamp` unchanged!), runs `checkPhaseFunds`, deletes all `[0x85]` votes & `[0x86]` of `oldPhase`, writes `[0x86]` for `newPhase`, and deletes `[0x0d] || oldPhase.Id`.
- **`Donate`**: `UnpackEmptyMethod`, `Amount > 0` (`ErrInvalidTokenOrAmount`).
- **`VoteByName` / `VoteByProdAddress`**: `vote < 3` (`ErrForbiddenParam`), `Amount == 0` (`ErrInvalidTokenOrAmount`), `[0x86] || id` exists (`ErrDataNonExistent`). **Post-DP**: if `id` is a `Project` with `CreationTimestamp + 1_209_600 < frontierTs` $\implies$ `ErrDataNonExistent`. Verifies active pillar (`Name + StakeAddress == sender` or first active pillar in `[0x01]` ascending key order matching `BlockProducingAddress == sender`, else `ErrForbiddenParam`) and saves `[0x85]`.
- **`Update`**: `IsAcceleratorRunning`, `checkAndPerformUpdate` (`300` momentums). Stable-sorts projects by `currentPhase.CreationTimestamp` ascending (`frontierTs` if phaseless). Never deletes `[0x86] || id` votable hashes (only `UpdatePhase` deletes `[0x86]`):
  - `Status == 0`: if `CreationTimestamp + 1_209_600 >= frontierTs` and quorum passes $\to$ `Status = 1, LastUpdateTimestamp = frontierTs`; else if expired (`< frontierTs`): **post-DP** runs final `checkAcceleratorVotes` (`1` + `LastUpdateTimestamp` if passed, else `3`), **pre-DP** unconditionally sets `Status = 3`.
  - `Status == 1` & current phase `Status == 0`: if quorum passes, `len(blocks) < 40`, `checkPhaseFunds == nil`, and contract ZNN & QSR balances cover phase: appends **2 `ContractSend` blocks** to `project.Owner` (`Data = phase.Id[32]`, ZNN then QSR, even if `0`!), sets `phase.Status = 2, AcceptedTimestamp = frontierTs`, sets `project.LastUpdateTimestamp = frontierTs`, and if remaining ZNN & QSR needed are `0`, sets `project.Status = 4`.

---

## 2. `SwapContract` (`z1qxemdeddedxswapxxxxxxxxxxxxxxxxxxl4yww`)

- **Method**: `RetrieveAssets(string,string)` (`0x47f12c81`, `94,500`, Genesis).
- **Storage**: **Bare 32-byte key `keyIdHash[32]`** (no prefix inside `[0x04]`!) $\to$ `swapEntry(uint256 znn, uint256 qsr)` (overwritten with `(0, 0)` on claim, never deleted).
- **Ordered `CheckSwapSignature(1, sender, pubKeyStr, sigStr)`**:
  1. Base64-decode `pubKeyStr` (`StdEncoding`, stripping `\r`/`\n`, allowing non-zero pad bits) $\to$ `ErrInvalidB64Decode`; if `len != 65` $\to$ **`ErrInvalidB64Decode`**!
  2. Base64-decode `sigStr` $\to$ `ErrInvalidB64Decode`; if `len != 65` $\to$ **`ErrInvalidSignature`**!
  3. `body = "ZNN swap retrieve assets " + pubKeyStr + " " + sender.String()` (raw `pubKeyStr`); `preimage = [0x1a] || "Zenon secp256k1 signature:" || [uint8(len(body) & 0xff)] || body`; `digest = SHA256(SHA256(preimage))`.
  4. Require `31 <= sig[0] <= 34` (`ErrInvalidSignature`), recover 65B uncompressed secp256k1 pubkey from `(digest, sig[1..65] || [uint8(sig[0] - 31)])` (high-$S$ accepted), and require exact 65B match with `pubKeyBytes` (`ErrInvalidSignature`).
  5. `keyIdHash = SHA256(RIPEMD160(SHA256(CompressPubkey33(pubKeyBytes))))`.
- **Receive & Decay**: Run full `CheckSwapSignature` (base64 pubkey/signature validation) **before** checking `Amount == 0` (`ErrInvalidTokenOrAmount`) on send; load `deposit` at `keyIdHash[32]` (`ErrDataNonExistent` if missing or **pre-decay** `Znn == 0 && Qsr == 0`). For `e = currentEpoch`: if `e < 90`, `pct = 100`; else `numTicks = (e - 90 + 1) / 30`, `pct = max(0, 100 - 10 * numTicks)` (`90..118 -> 100%`, `119..148 -> 90%`, ..., `>= 389 -> 0%`). Scale `(Znn * pct)/100`, `(Qsr * pct)/100`, emit `ContractSend`s to `TokenContract` (`TokenStandard = ZNN` on both outer blocks!) calling `Mint` for `> 0` amounts, zero `deposit`, save.

---

## 3. `HtlcContract` (`z1qxemdeddedxhtlcxxxxxxxxxxxxxxxxxygecvw`)

- **Methods (`HtlcSpork`)**: `Create(address,int64,uint8,uint8,bytes)` (`0x5c7e7110`, `52,500`), `Reclaim(hash)` (`0x7e003c8d`, `73,500`), `Unlock(hash,bytes)` (`0xd33791d3`, `73,500`), `DenyProxyUnlock()` (`0xe17c39ed`, `52,500`), `AllowProxyUnlock()` (`0x57758f10`, `52,500`).
- **Storage**:
  - `[0x01] || id[32]` $\to$ `htlcInfo(address timeLocked, address hashLocked, tokenStandard tokenStandard, uint256 amount, int64 expirationTime, uint8 hashType, uint8 keyMaxSize, bytes hashLock)`
  - `[0x02] || address[20]` $\to$ `htlcProxyUnlockInfo(bool allowed)` (missing $\to$ `true`; never deleted).
- **Transitions**:
  - `Create`: *Send*: `hashType in {0 (SHA3-256), 1 (SHA-256)}` (`ErrInvalidHashType`), `len(hashLock) == 32` (`ErrInvalidHashDigest`), `Amount > 0` (`ErrInvalidTokenOrAmount`). *Receive*: `now < ExpirationTime` (`ErrInvalidExpirationTime`); saves at `[0x01] || sendBlock.Hash`.
  - `Reclaim`: `Amount == 0`; `TimeLocked == sender` (`ErrPermissionDenied`), `now >= ExpirationTime` (`ErrReclaimNotDue`); deletes `[0x01] || id`, sends `Amount` to `TimeLocked`.
  - `Unlock`: `Amount == 0`; **post-DP send gate**: `len(preimage) <= 255` (`ErrInvalidPreimage`). *Receive* (order): 1) load `[0x01] || id` (`ErrDataNonExistent`), 2) `!allowProxy && sender != HashLocked` (`ErrPermissionDenied`), 3) `now < ExpirationTime` (`ErrExpired`), 4) `len(preimage) <= KeyMaxSize` (`ErrInvalidPreimage`), 5) `Hash(preimage) == HashLock` (`ErrInvalidPreimage`), 6) delete `[0x01] || id` and send `Amount` to `HashLocked`.
  - `DenyProxyUnlock` / `AllowProxyUnlock`: `Amount == 0`; writes `false` / `true` to `[0x02] || sender[20]`.

---

## 4. `PtlcContract` (`z1qxemdeddedxptlcxxxxxxxxxxxxxxxxx6lqady`)

- **Methods (`PtlcSpork`, 6 total — NO `Allow/DenyProxyUnlock`)**: `Create(int64,uint8,bytes,address)` (`0x22cec8ee`, `52,500`), `CreateWithReclaimLock(int64,uint8,bytes,address,uint8,bytes)` (`0x589d760a`, `52,500`), `Unlock(hash,bytes)` (`0xd33791d3`, `73,500`), `ProxyUnlock(hash,address,bytes)` (`0x8bffc216`, `73,500`), `Reclaim(hash)` (`0x7e003c8d`, `73,500`), `ReclaimWithSignature(hash,bytes)` (`0x985e594e`, `73,500`).
- **Storage**:
  - `[0x01] || id[32]` $\to$ `ptlcInfo(address timeLocked, tokenStandard tokenStandard, uint256 amount, int64 expirationTime, uint8 pointType, bytes pointLock, address destination)`
  - `[0x02] || id[32]` $\to$ `ptlcReclaimLock(uint8 pointType, bytes pointLock)`
- **Point & Witness Rules**:
  - `0` `ED25519` (`32B` lock, `64B` sig, reclaim allowed): `Point.SetBytes` + `[8]P != O` (`ErrInvalidPointLock`); `ed25519.Verify` (`ErrInvalidPointSignature`).
  - `1` `BIP340` (`32B` lock, `64B` sig, reclaim allowed): `lift_x` (`ErrInvalidPointLock`); BIP-340 Schnorr over **raw 32B `SHA3-256` message** (`ErrInvalidPointSignature` checked on `sig` parse before `lift_x` `ErrInvalidPointLock`; pre-`DynamicPlasmaSpork` `VerifyBIP340` rejects challenge hashes $\ge n$, post-`DynamicPlasmaSpork` `VerifyBIP340Strict` reduces challenge $\bmod n$).
  - `2` `Secp256k1Point` (`33B` `0x02`/`0x03` lock, `32B` scalar, **forbidden as reclaim lock** $\to$ `ErrInvalidPointType`, requires payable user `Destination` on `Create`/`CreateWithReclaimLock` $\to$ `ErrInvalidDestination`): $0 < k < n$ & `Compress([k]G) == PointLock` (**`ErrInvalidPointScalar`** on any wrong witness length, zero/overflow, or mismatch!).
  - Payable destination: `addr[0] == 0x00 && addr != ZeroAddress` (`ErrInvalidDestination`; `ED25519`/`BIP340` `Create`/`CreateWithReclaimLock` allow `ZeroAddress` or payable user destination, rejecting embedded contract addresses, and enforce `now < ExpirationTime` $\to$ `ErrInvalidExpirationTime` on receive).
  - **Unlock Preimage (101B $\to$ `SHA3-256`)**: `"zenon-ptlc-unlock:v1" || be_u64(chainId) || PtlcContract[20] || [pointType] || id[32] || destination[20]`.
  - **Reclaim Preimage (`SHA3-256`)**: `"zenon-ptlc-reclaim:v1" || be_u64(chainId) || PtlcContract[20] || [reclaimPointType] || TimeLocked[20] || Destination[20] || TokenStandard[10] || BigIntToBytes(Amount)[32] || be_u64(uint64(ExpirationTime))[8] || [entry.PointType] || entry.PointLock`.
  - `Unlock`/`ProxyUnlock`: send checks `Amount == 0`, `len(sig) in {32, 64}` (`ErrInvalidPointSignature`), and payable `destination` on `ProxyUnlock`. Receive checks `isPayableDestination(dest)` (`ErrInvalidDestination`), `Destination == Zero || dest == Destination` (`ErrPermissionDenied`), `now < ExpirationTime` (`ErrExpired`), witness, deletes `[0x01]` (and `[0x02]` if present), sends `Amount` to `dest`.
  - `Reclaim` and `ReclaimWithSignature` (`len(sig) == 64` on send) enforce exact check order: entry exists (`ErrDataNonExistent`) $\to$ `TimeLocked == sender` (`ErrPermissionDenied`) $\to$ reclaim-lock presence (`Reclaim` fails with `ErrReclaimSignatureRequired` if `[0x02]` exists; `ReclaimWithSignature` fails with `ErrNoReclaimLock` if `[0x02]` is absent) $\to$ `now >= ExpirationTime` (`ErrReclaimNotDue`).

---

## 5. `BridgeContract` (`z1qxemdeddedxdrydgexxxxxxxxxxxxxxxmqgr0d`)

### 5.1 All 20 Active Methods & Storage Variables (`BridgeAndLiquiditySpork`)
- **Selectors (`52,500` plasma, except `Redeem = 73,500`; `SetRedeemDelay(uint64)` `0xfd2411ec` is unwired $\to$ `ErrContractMethodNotFound`)**:
  - `WrapToken(uint32,uint32,string)` `0x61d224bc`
  - `UpdateWrapRequest(hash,string)` `0xd4bb11c0`
  - `SetNetwork(uint32,uint32,string,string,string)` `0xe4f0c639`
  - `RemoveNetwork(uint32,uint32)` `0x3d36aac1`
  - `SetTokenPair(uint32,uint32,tokenStandard,string,bool,bool,bool,uint256,uint32,uint32,string)` `0xd5292476`
  - `SetNetworkMetadata(uint32,uint32,string)` `0xebea4402`
  - `RemoveTokenPair(uint32,uint32,tokenStandard,string)` `0xb497bf39`
  - `Halt(string)` `0x72334d21`, `Unhalt()` `0x3a16f20e`, `Emergency()` `0xfa4ba15f`
  - `ChangeTssECDSAPubKey(string,string,string)` `0x15a0c641`
  - `ChangeAdministrator(address)` `0x4f6bef7c`, `ProposeAdministrator(address)` `0x1ca313bd`
  - `SetAllowKeyGen(bool)` `0x4b9b3ecb`, `SetBridgeMetadata(string)` `0x96be29e3`
  - `UnwrapToken(uint32,uint32,hash,uint32,address,string,uint256,string)` `0xb6069401`
  - `RevokeUnwrapRequest(hash,uint32)` `0xfa7c7f3d`, `Redeem(hash,uint32)` `0xd4e06c79`
  - `NominateGuardians(address[])` `0x688ac608`, `SetOrchestratorInfo(uint64,uint32,uint32,uint32)` `0xeed69856`.

| Prefix | Key Layout | Exact ABI Variable Signature | Defaults / Notes |
|---|---|---|---|
| `0x01` | `[0x01] \|\| ASCII_base10(int64(9223372036854775807 - creationMomentumHeight)) \|\| id[32]` | `wrapRequest(uint32 networkClass, uint32 chainId, string toAddress, tokenStandard tokenStandard, string tokenAddress, uint256 amount, uint256 fee, string signature, uint64 creationMomentumHeight)` | 52B key; newest-first lexicographic order |
| `0x02` | `[0x02] \|\| transactionHash[32] \|\| be_u32(logIndex)[4]` | `unwrapRequest(uint64 registrationMomentumHeight, uint32 networkClass, uint32 chainId, address toAddress, string tokenAddress, tokenStandard tokenStandard, uint256 amount, string signature, uint8 redeemed, uint8 revoked)` | 37B key (`be_u32`!) |
| `0x03` | `[0x03]` | `bridgeInfo(address administrator, string compressedTssECDSAPubKey, string decompressedTssECDSAPubKey, bool allowKeyGen, bool halted, uint64 unhaltedAt, uint64 unhaltDurationInMomentums, uint64 tssNonce, string metadata)` | `(InitialBridgeAdmin, "", "", false, false, 0, 2160, 0, "{}")` |
| `0x04` | `[0x04]` | `orchestratorInfo(uint64 windowSize, uint32 keyGenThreshold, uint32 confirmationsToFinality, uint32 estimatedMomentumTime, uint64 allowKeyGenHeight)` | `(0, 0, 0, 0, 0)` |
| `0x05` | `[0x05] \|\| be_u32(networkClass)[4] \|\| be_u32(chainId)[4]` | `networkInfo(uint32 networkClass, uint32 id, string name, string contractAddress, string metadata, bytes[] tokenPairs)` | Inner `tokenPair(tokenStandard tokenStandard, string tokenAddress, bool bridgeable, bool redeemable, bool owned, uint256 minAmount, uint32 feePercentage, uint32 redeemDelay, string metadata)` |
| `0x06` | `[0x06] \|\| id[32]` | `requestPair(uint64 creationMomentumHeight)` | Index `id -> creationMomentumHeight` |
| `0x07` | `[0x07] \|\| zts[10]` | `feeTokenPair(uint256 accumulatedFee)` | Default `0` |

### 5.2 Readiness Gates, TSS Ethereum-ABI Preimages & Method Transitions
- **`CanPerformAction` Order**: 1) `CompressedTssECDSAPubKey != "" && Administrator != Zero` (`ErrBridgeNotInitialized`), 2) `len(Guardians) >= 5` (`ErrSecurityNotInitialized`), 3) `!Halted && frontierHeight > UnhaltedAt && frontierHeight - UnhaltedAt > UnhaltDuration` (`ErrBridgeHalted`, overflow-safe subtraction), 4) all 4 orchestrator fields `!= 0` (`ErrOrchestratorNotInitialized`).
- **`TimeChallenge(methodName, paramsHash, delay)`**: Loads `[0x87] || SHA3_256(methodName)`. If `info.ParamsHash != paramsHash`: sets `ParamsHash = paramsHash, ChallengeStartHeight = frontierHeight`, saves, returns non-zero (caller returns `nil` after starting challenge). If `==`: pre-`DynamicPlasmaSpork` requires wrapping `uint64` `ChallengeStartHeight + delay < frontierHeight`, whereas post-`DynamicPlasmaSpork` requires overflow-safe `frontierHeight > ChallengeStartHeight && frontierHeight - ChallengeStartHeight > delay` (else `ErrTimeChallengeNotDue`), zeroes `ParamsHash`, saves, and caller executes action!
- **TSS Message Preimages (Solidity `abi.encode`)**:
  - `HashByNetworkClass(b, class)`: `class == 1` $\to$ `SHA3-256(b)`; **`class == 2` $\to$ `Keccak256("\x19Ethereum Signed Message:\n32" || Keccak256(b))`** (raw 32B inner digest!).
  - **Wrap (224B)**: `(uint256(networkClass), uint256(chainId), evmAddr(network.ContractAddress), uint256(id), evmAddr(req.ToAddress), evmAddr(req.TokenAddress), uint256(req.Amount - req.Fee))` $\to$ `HashByNetworkClass`.
  - **Unwrap (224B)**: `(uint256(networkClass), uint256(chainId), uint256(txHash), uint256(logIndex), uint256(be_u256(toAddress[20])), evmAddr(tokenAddress), uint256(amount))` $\to$ `HashByNetworkClass`.
  - **Halt**: `("Halt", uint256(1), uint256(chainIdentifier), uint256(tssNonce))` $\to$ `SHA3-256`.
  - **ChangeTssECDSAPubKey**: `("ChangeTssECDSAPubKey", uint256(1), uint256(chainIdentifier), uint256(tssNonce), uint256(pubKey33[1..33]))` $\to$ `SHA3-256`.
  - **`TokenPairParam.Hash()`**: `SHA3-256(be_u32(NetworkClass) || be_u32(ChainId) || ZTS[10] || lower(TokenAddress) || [Bridgeable, Redeemable, Owned] || BigIntToBytes(MinAmount) || be_u32(FeePct) || be_u32(RedeemDelay) || SHA3-256(Metadata))`.
- **All 20 Method Rules** *(TSS signatures in `UpdateWrapRequest`, `UnwrapToken`, `Halt`, and `ChangeTssECDSAPubKey` verify strictly against the 65-byte base64-decoded `DecompressedTssECDSAPubKey`, rejecting 64-byte pre-DP leading-zero encodings and empty keys with `ErrInvalidECDSASignature`!)*:
  1. `WrapToken`: `IsHexAddress(toAddress)` (`ErrForbiddenParam`), `Amount > 0`. `CanPerformAction`, network (`ErrUnknownNetwork`) & pair (`ErrTokenNotFound`), `Bridgeable` (`ErrTokenNotBridgeable`), `Amount >= MinAmount` (`ErrInvalidMinAmount`). `fee = (Amount * FeePct) / 10_000` added mod $2^{256}$ (`WrapAddUint256`) to `[0x07]`; saves `[0x01]` & `[0x06]` (`toAddress` lowercased). If `Owned`, **always** emits `ContractSend` burning `Amount - fee` at `TokenContract` (so 100% fee `net == 0` fails burn validation and rolls back with refund!).
  2. `UpdateWrapRequest`: `Amount != 0` $\to$ **`ErrTokenInvalidAmount`**! Post-DP checks `len(sig) <= 88` (`ErrInvalidECDSASignature`) on both send and receive. `CanPerformAction`, verifies pair still exists (`ErrInvalidToken`) and TSS sig against strict 65B `DecompressedTssECDSAPubKey` (`ErrInvalidECDSASignature`), updates `Signature`.
  3. `UnwrapToken`: `IsHexAddress(tokenAddr)` (`ErrInvalidToAddress`), `param.Amount > 0 && block.Amount == 0`, post-DP `len(sig) <= 88` (`ErrInvalidECDSASignature`) on both send and receive. `CanPerformAction`, `[0x02]` absent (`ErrInvalidTransactionHash`), network exists (`ErrUnknownNetwork`), pair exists by `strings.ToLower(tokenAddr)` (`ErrTokenNotFound`), `Redeemable` (`ErrTokenNotRedeemable`), TSS sig against strict 65B `DecompressedTssECDSAPubKey`, saves `[0x02]` (`Redeemed=0, Revoked=0`).
  4. `RevokeUnwrapRequest`: `Amount == 0`; loads `[0x02]` (`ErrDataNonExistent`) *before* `Administrator == sender` (`ErrPermissionDenied`); sets `Revoked = 1` unconditionally (succeeding idempotently even if already revoked or redeemed!).
  5. `Redeem`: `Amount == 0`; `CanPerformAction`, loads `[0x02]` (`ErrDataNonExistent`), `Redeemed == 0 && Revoked == 0` (`ErrInvalidRedeemRequest`), network exists (`ErrUnknownNetwork`), pair lookup (`ErrTokenNotFound`: pre-DP matches `TokenStandard || TokenAddress`, post-DP requires `TokenStandard && TokenAddress`), post-DP `pair.Redeemable` (`ErrTokenNotRedeemable`, unchecked pre-DP), `RedeemDelay` check (`ErrInvalidRedeemPeriod`: pre-DP wrapping unsigned `frontierHeight - RegistrationHeight >= RedeemDelay`, post-DP guarding `frontierHeight >= RegistrationHeight` first), sets `Redeemed = 1`, mints (if `Owned`, emitting `ContractSend` to `TokenContract` with `Amount = 0` using **`pair.TokenStandard` pre-DP vs. `req.TokenStandard` post-DP**!) or sends from balance (`ErrInsufficientBalance` if `!Owned`, likewise using `pair.TokenStandard` pre-DP vs. `req.TokenStandard` post-DP).
  6. `SetNetwork` / `RemoveNetwork` / `SetNetworkMetadata`: Admin only; `SetNetwork` checks `3 <= len(name) <= 32` (`ErrInvalidNetworkName`), `class >= 1 && chainId >= 1` (`ErrForbiddenParam`), `IsHexAddress` (`ErrInvalidContractAddress`), `IsJSON` (`ErrInvalidJsonContent`), and **resets `TokenPairs = []`**!
  7. `SetTokenPair` / `RemoveTokenPair`: Admin only; `SetTokenPair` rejects `Owned` ZNN/QSR, `!IsHexAddress`, `ZeroTokenStandard`, `feePct > 10_000`, `redeemDelay == 0` (`ErrForbiddenParam`), `!IsJSON` (`ErrInvalidJsonContent`), verifies network exists (`ErrUnknownNetwork`) **before** running `SoftDelay` `TimeChallenge`, and forbids bridging two distinct existing pairs (`ErrForbiddenParam`). `RemoveTokenPair` accepts `ZeroTokenStandard` on send pre-DP (rejecting `TokenStandard == ZeroTokenStandard` with `ErrForbiddenParam` on both send and receive post-DP) and matches `TokenAddress` **case-sensitively** against stored lowercased hex (`ErrTokenNotFound`).
  8. `Halt` / `Unhalt` / `Emergency`: `Halt` rejects if already `Halted` (`ErrBridgeHalted`); non-admin verifies TSS `Halt` sig against strict 65B `DecompressedTssECDSAPubKey` (returning `ErrInvalidECDSASignature` if empty/64B) and increments `TssNonce`. `Unhalt` requires `Halted` (`ErrBridgeNotHalted`) & admin, sets `UnhaltedAt = frontierHeight, Halted = false`. `Emergency` requires `CheckSecurityInitialized` & admin, zeroes admin & TSS keys and sets `Halted = true`.
  9. `ChangeTssECDSAPubKey` (**PR #347**): Send checks 33B base64 (`ErrInvalidB64Decode` / `ErrInvalidCompressedECDSAPubKeyLength`) **before** `Amount == 0` (`ErrInvalidTokenOrAmount`), plus post-DP curve check (`ErrInvalidCompressedECDSAPubKey`). Receive checks curve first (`ErrInvalidCompressedECDSAPubKey`), `CheckSecurityInitialized`, `CheckOrchestratorInfoInitialized`. Decompressed bytes: **post-DP** `[0x04] || LeftPad32(X) || LeftPad32(Y)` (65B); **pre-DP** `[0x04] || MinimalBE(X) || MinimalBE(Y)`. Non-admin requires `AllowKeyGen` (`ErrNotAllowedToChangeTss`), ALWAYS verifies old TSS sig against strict 65B stored `DecompressedTssECDSAPubKey` (never skipped even when empty!) and new TSS sig against strict 65B `dPubKeyBytes`, then `TssNonce++`; admin runs `SoftDelay` `TimeChallenge` over `SHA3-256(dPubKeyBytes)`. Sets `AllowKeyGen = false`.
  10. `SetAllowKeyGen` / `SetOrchestratorInfo` / `SetBridgeMetadata`: `SetAllowKeyGen` enforces exact order: `CheckSecurityInitialized` $\to$ `!Halted`/unhalt cooldown $\to$ `CheckOrchestratorInfoInitialized` $\to$ `Administrator == sender`, stamping `AllowKeyGenHeight = frontierHeight` when `true`; `SetOrchestratorInfo` validates all 4 args `!= 0` (`ErrForbiddenParam`) **before** `Amount == 0` (`ErrInvalidTokenOrAmount`) on send and requires admin on receive.
  11. `ChangeAdministrator`: Admin check *before* `CheckSecurityInitialized`; `AdministratorDelay` `TimeChallenge` over `SHA3-256(addr[20])`.
  12. `NominateGuardians`: `len >= 5` (post-DP `5..30` & unique $\to$ `ErrInvalidGuardians` on both send and receive), non-zero addresses (`ErrForbiddenParam`), **sorts ascending by Bech32 `addr.String()`**, `AdministratorDelay` `TimeChallenge` over `SHA3-256(sorted_20B_concat)`, zeroes `GuardiansVotes`.
  13. `ProposeAdministrator`: Requires `Administrator == ZeroAddress` (`ErrNotEmergency`), first matching guardian slot (`ErrNotGuardian`), strict majority `votes > len(Guardians) / 2` (`uint8` pre-DP, `int` post-DP).

---

## 6. `LiquidityContract` (`z1qxemdeddedxlyquydytyxxxxxxxxxxxxflaaae`)

- **Methods (`15` active, `16` implementations)** & **Storage**:
  - `[0x01]` $\to$ `liquidityInfo(address administrator, bool isHalted, uint256 znnReward, uint256 qsrReward, bytes[] tokenTuples)` (inner `tokenTuple(string tokenStandard, uint32 znnPercentage, uint32 qsrPercentage, uint256 minAmount)`).
  - `[0x02] || stakeAddress[20] || id[32]` $\to$ `liquidityStakeEntry(uint256 amount, tokenStandard tokenStandard, uint256 weightedAmount, int64 startTime, int64 revokeTime, int64 expirationTime)`.
  - Selectors: `Update` `0x20093ea6` (`52,500`), `Donate` `0xcb7f8b2a`, `Fund` `0x912f3c3f`, `BurnZnn` `0x096b75a4`, `SetTokenTuple` `0xf0ad68db`, `LiquidityStake` `0x071fa116`, `CancelLiquidityStake` `0xb8efc37c` (`73,500`), `UnlockLiquidityStakeEntries` `0x616643ca`, `SetAdditionalReward` `0xa8fbfe56`, `CollectReward` `0xaf43d3f0` (**`94,500`**), `SetIsHalted` `0x4649fe91`, `ChangeAdministrator` `0x4f6bef7c`, `ProposeAdministrator` `0x1ca313bd`, `NominateGuardians` `0x688ac608`, `Emergency` `0xfa4ba15f`.
- **Method Transitions**:
  - `Donate()`: Checks `UnpackEmptyMethod` (`ErrUnpackError`) and `Amount > 0` (`ErrInvalidTokenOrAmount` if `Amount == 0`; verifier rejects standalone `Amount > 0 && ZeroTokenStandard` via `ErrABZtsMissing`).
  - `Fund(znn, qsr)` / `BurnZnn(amt)`: `*SporkAddress` only (`ErrPermissionDenied` before unpack!; **no `Amount == 0` send restriction!**). If `IsAcceleratorSporkEnforced()` is `false`, returns `[]`; else checks contract balance (`ErrInvalidTokenOrAmount`) and unconditionally emits **both** `Donate` blocks (`ZNN` + `QSR`) to `AcceleratorContract` / `Burn` to `TokenContract` (so any zero component fails descendant validation and rolls back!).
  - **Legacy `Update()` (pre-`BridgeAndLiquiditySpork`)**: Calls `checkAndPerformUpdateEpoch` **before** checking `len(result) >= 20`, permanently skipping an 11th due epoch; mints `13%` ZNN & `25%` QSR to `LiquidityContract` (`TokenStandard = ZeroTokenStandard` on outer `ContractSend`).
  - **Post-Spork `Update()`**: Settles **at most 1 epoch** per call. If `IsHalted`, mints `100%` to `LiquidityContract`. Else if contract holds **both** `>= ZnnReward` and `>= QsrReward`, adds them and emits `Burn` descendants for non-zero components (`ZnnReward > 0`, `QsrReward > 0`). Computes `znnRewards[ztsStr] = (totalZnn * znnPct)/10_000`, `qsrRewards[ztsStr] = (totalQsr * qsrPct)/10_000`, matching stake entries to configured tuples strictly by **exact byte-for-byte string equality** (`entry.TokenStandard.String() == tuple.TokenStandard`, so non-canonically spelled stored tuples match zero stake entries and route their whole pool to remainder mints while their revoked entries behave like removed/unconfigured tuples). Weights `entryWeight = (e - s) * (Amount * units)` (`1x..12x`!). For every configured tuple with non-zero total weight, invokes `AddReward` (with `FromBigIntUint256`: mod-$2^{256}$ wrap pre-DP, `ErrInvalidTokenOrAmount` on overflow post-DP) unconditionally for **every** matching stake entry (writing `[0x80]` & `[0x84]` even when both ZNN & QSR shares floor to `0`; skipped only when tuple total weight is `0`), deletes entries with `RevokeTime != 0 && RevokeTime < endTime` (post-DP also on removed/unmatched/zero-weight tuples), verifies `totalFunds <= totalAmount` (`ErrInvalidRewards`), and mints non-zero unallocated remainders (`rem > 0`, `WrapFromBigIntUint256`) to `LiquidityContract`.
  - `SetTokenTuple`: `L == 0` allowed! Requires equal array lengths `len(ZnnPercentages) == L && len(QsrPercentages) == L && len(MinAmounts) == L` (`ErrForbiddenParam`). For `L > 0`, validates each entry via `ParseZTS` (returning raw parser error on invalid Bech32 ZTS), rejects `ZeroTokenStandard` or duplicates by parsed `ZenonTokenStandard` value (`ErrForbiddenParam`), and **stores & hashes the exact incoming as-sent `tokenStandard` string** (without canonicalizing case/Bech32 encoding!) in both `TimeChallenge` `ParamsHash` (`SHA3-256(packed_0 || ...)`) and persisted `LiquidityInfo.TokenTuples`; pre-DP checks `uint32` wrapping sum `== 10_000`, **post-DP checks each `% <= 10_000` and `uint64` sum `== 10_000` on both send and receive** (`ErrInvalidPercentages`); runs `CheckSecurityInitialized` *before* admin check, then `SoftDelay` `TimeChallenge`.
  - `LiquidityStake(dur)`: Send validates **only** duration `1..12 * 2_592_000` (`ErrInvalidStakingPeriod`, accepting `Amount == 0` / `ZeroTokenStandard` at send); receive checks tuple exists (`ErrInvalidToken`) **before** `Amount >= MinAmount` (`ErrInvalidTokenOrAmount`), `WeightedAmount = Amount * units` (`WrapMulUint256` mod $2^{256}$).
  - `CancelLiquidityStake(id)`: `[0x02] || sender[20] || id[32]` (`ErrDataNonExistent`); post-DP `RevokeTime != 0` $\to$ `ErrStakeAlreadyRevoked`; `now >= ExpirationTime` (`ErrRevokeNotDue`); sets `RevokeTime = now, Amount = 0`, refunds `TokenStandard`.
  - `UnlockLiquidityStakeEntries()`: Send requires only `Amount == 0` (accepting `TokenStandard == ZeroTokenStandard` on send; target ZTS passed via `block.TokenStandard`!), admin only, sets `ExpirationTime = now` on all entries matching `TokenStandard` with `ExpirationTime > now`.
  - `SetAdditionalReward(znn, qsr)`: Admin only, `SoftDelay` `TimeChallenge` over `SHA3-256(be_u256(znn) || be_u256(qsr))`.
  - `SetIsHalted`, `ChangeAdministrator`, `NominateGuardians`, `ProposeAdministrator`, `Emergency`: Note `Liquidity.{ChangeAdministrator, SetTokenTuple, Emergency}` check `CheckSecurityInitialized` **before** `Administrator == sender`!
