# 06 — Embedded Contracts Specification (Part A: Shared Infrastructure, Plasma, Pillar, Token, Sentinel, Stake, Spork)

This document specifies the shared reward/update infrastructure (`ABICommon`) and the first 6 embedded contracts (`Plasma`, `Pillar`, `Token`, `Sentinel`, `Stake`, `Spork`) down to every ABI variable signature, 4-byte `SHA3-256` selector, plasma tier, storage key prefix, endianness rule, `ValidateSendBlock` check order, and `ReceiveBlock` state transition.

---

## 1. Shared Epoch Schedule & `ABICommon` Infrastructure

### 1.1 Epoch Emission Schedule (`RewardTickDurationInEpochs = 30`, `SecsInDay = 86,400`)
- Anchored at `genesisMomentum.Timestamp` ($T_0$, Unix seconds). Epoch $e \in \mathbb{N}_0$ spans $[T_0 + 86{,}400 e,\; T_0 + 86{,}400 (e + 1))$.
- `Ticker.ToEpochClamped(t)` (unified `election.Ticker`, where `ToTick` is reserved for 300s election periods): if $t \le T_0$, return `0`; else return $\lfloor (t - T_0) / 86{,}400 \rfloor$.
- Let $\text{tick} = \lfloor e / 30 \rfloor$.
  - **`NetworkZnnRewardConfig`** (11 entries; ticks $\ge 10$ stay at entry `10` forever; smallest ZNN units $10^{-8}$):
    - Tick `0` (`e = 0..29`): `1,440,000,000,000` (`14,400 ZNN`)
    - Tick `1` (`e = 30..59`): `864,000,000,000` (`8,640 ZNN`)
    - Tick `2` (`e = 60..89`): `720,000,000,000` (`7,200 ZNN`)
    - Tick `3` (`e = 90..119`): `1,008,000,000,000` (`10,080 ZNN`)
    - Tick `4` (`e = 120..149`): `720,000,000,000` (`7,200 ZNN`)
    - Tick `5` (`e = 150..179`): `576,000,000,000` (`5,760 ZNN`)
    - Tick `6` (`e = 180..209`): `1,008,000,000,000` (`10,080 ZNN`)
    - Tick `7` (`e = 210..239`): `576,000,000,000` (`5,760 ZNN`)
    - Tick `8` (`e = 240..269`): `432,000,000,000` (`4,320 ZNN`)
    - Tick `9` (`e = 270..299`): `1,008,000,000,000` (`10,080 ZNN`)
    - Tick `>= 10` (`e >= 300`): `432,000,000,000` (`4,320 ZNN`)
  - **`NetworkQsrRewardConfig`** (8 entries; ticks $\ge 7$ stay at entry `7` forever; smallest QSR units $10^{-8}$):
    - Ticks `0..3` (`e = 0..119`): `2,000,000,000,000` (`20,000 QSR`)
    - Ticks `4..6` (`e = 120..209`): `1,500,000,000,000` (`15,000 QSR`)
    - Tick `>= 7` (`e >= 210`): `500,000,000,000` (`5,000 QSR`)
  - **Per-Contract Pool Allocations for Epoch $e$** (`TruncDiv` toward `0`):
    - `PillarRewardPerMomentum(e)`: `delegationPerMom = ((ZnnEpoch(e) * 24) / 100) / 8640`, `producingPerMom = ((ZnnEpoch(e) * 50) / 100) / 8640`.
    - `SentinelRewardForEpoch(e)`: `znn = (ZnnEpoch(e) * 13) / 100`, `qsr = (QsrEpoch(e) * 25) / 100`.
    - `LiquidityRewardForEpoch(e)`: `znn = (ZnnEpoch(e) * 13) / 100`, `qsr = (QsrEpoch(e) * 25) / 100`.
    - `StakeQsrRewardPerEpoch(e)`: `qsr = (QsrEpoch(e) * 50) / 100`.

### 1.2 Shared Storage Keys & ABI Variables (`ABICommon`, Prefixes `0x80..0x88` inside `[0x04]`)

| Prefix Byte | Key Layout | Exact ABI Variable Signature | Default When Absent |
|---|---|---|---|
| `0x80` (`128`) | `[0x80] \|\| address[20]` | `rewardDeposit(uint256 znn, uint256 qsr)` | `Znn = 0, Qsr = 0` |
| `0x81` (`129`) | `[0x81]` (1B singleton) | `lastUpdate(uint64 height)` | `Height = 0` |
| `0x82` (`130`) | `[0x82] \|\| address[20]` | `qsrDeposit(uint256 qsr)` | `Qsr = 0` |
| `0x83` (`131`) | `[0x83]` (1B singleton) | `lastEpochUpdate(int64 lastEpoch)` | **`LastEpoch = -1`** |
| `0x84` (`132`) | **`[0x84] \|\| address[20] \|\| le_u64(epoch)`** *(**Little-Endian `u64`**!)* | `rewardDepositHistory(uint256 znn, uint256 qsr)` | `Znn = 0, Qsr = 0` |
| `0x85` (`133`) | `[0x85] \|\| id[32] \|\| SHA3_256(name)[0..20]` | `pillarVote(hash id, string name, uint8 vote)` | `ErrDataNonExistent` |
| `0x86` (`134`) | `[0x86] \|\| id[32]` | `votableHash(bool exists)` *(always packs `true`)* | `ErrDataNonExistent` |
| `0x87` (`135`) | `[0x87] \|\| SHA3_256(methodName)[32]` | `timeChallengeInfo(string methodName, hash paramsHash, uint64 challengeStartHeight)` | `nil` |
| `0x88` (`136`) | `[0x88]` (1B singleton) | `securityInfo(address[] guardians, address[] guardiansVotes, uint64 administratorDelay, uint64 softDelay)` | `([], [], 17280, 8640)` |

### 1.3 Shared Helper & Method Transitions
- **`checkAndPerformUpdate(ctx)`**: Requires `lastUpdate.Height + 300 <= frontier.Height` (`ErrUpdateTooRecent`); writes `lastUpdate.Height = frontier.Height` to `[0x81]`.
- **`CheckAndPerformUpdateEpochRecord(ctx, lastEpoch)`**: Rejects `lastEpoch == nil || lastEpoch.LastEpoch < -1` (`ErrInvalidArguments`) and `lastEpoch.LastEpoch == math.MaxInt64` (`ErrEpochUpdateTooRecent`); requires `election.Ticker.IsEpochDue(uint64(lastEpoch.LastEpoch + 1), 3600, frontier.TimestampUnix)` (`ErrEpochUpdateTooRecent`, evaluated in overflow-free `uint64` arithmetic); increments `lastEpoch.LastEpoch += 1` (`-1 -> 0` on first epoch) and writes `[0x83]`.
- **`addReward(ctx, epoch, addr, znn, qsr)`**: Computes and validates all 4 additions (`dep.Znn`, `dep.Qsr`, `hist.Znn`, `hist.Qsr`) via `abi_common.AddUint256` (wrapping mod $2^{256}$ pre-`DynamicPlasmaSpork`, rejecting `uint256` overflow with `ErrInvalidTokenOrAmount` post-`DynamicPlasmaSpork`) **before** writing `[0x80] || addr[20]` (**written even when `znn == 0 && qsr == 0`!**) and `[0x84] || addr[20] || le_u64(epoch)`.
- **`CollectReward()`** (`0xaf43d3f0`):
  - *Send*: `UnpackEmptyMethod` (`ErrUnpackError`); `Amount != 0` $\implies$ `ErrInvalidTokenOrAmount`; repack.
  - *Receive*: Re-validate; load `[0x80] || sender` (`ErrNothingToWithdraw` if `Znn == 0 && Qsr == 0`); delete `[0x80] || sender`; emit up to 2 `ContractSend` descendants to `TokenContract` (`Amount = 0`, `TokenStandard = ZnnTokenStandard` on **both** blocks!):
    1. If `Znn > 0`: `Data = ABIToken.PackMethod("Mint", ZnnTokenStandard, Znn, sender)`.
    2. If `Qsr > 0`: `Data = ABIToken.PackMethod("Mint", QsrTokenStandard, Qsr, sender)`.
- **`DepositQsr()`** (`0xd49577f4`, `52,500`): `UnpackEmptyMethod` (`ErrUnpackError`); `TokenStandard != QsrTokenStandard || Amount <= 0` $\implies$ `ErrInvalidTokenOrAmount`; repack. On receive, adds `Amount` to `[0x82] || sender` via `abi_common.AddUint256` (mod-$2^{256}$ wrap pre-DP; `ErrInvalidTokenOrAmount` on overflow post-DP).
- **`WithdrawQsr()`** (`0xb3d658fd`, `73,500`): `UnpackEmptyMethod` (`ErrUnpackError`); `Amount != 0` $\implies$ `ErrInvalidTokenOrAmount`; repack. On receive, loads `[0x82] || sender` (`ErrNothingToWithdraw` if `0`), deletes `[0x82] || sender`, emits 1 `ContractSend` (`ToAddress = sender`, `Amount = Qsr`, `TokenStandard = QsrTokenStandard`, `Data = []`).
- **`checkAndConsumeQsr(ctx, owner, cost)`**: Loads `[0x82] || owner`; if `Qsr < cost` $\implies$ `ErrNotEnoughDepositedQsr`; subtracts `cost`; **deletes** `[0x82] || owner` if `Qsr == 0`, else saves.
- **Storage & Corrupt-Variable Fault Classification**: Across all 12 standardized contract packages (`internal/vm/contracts/<name>/{methods,storage,update}.go`), underlying KV I/O errors, iterator `Error()` faults, and corrupt stored ABI variable decode errors (`abi.ErrInvalidVariableData`) wrap as fatal `vmerr.InternalError` rather than emitting consensus status-2 rollback blocks.

---

## 2. `PlasmaContract` (`z1qxemdeddedxplasmaxxxxxxxxxxxxxxxxsctrp`)

### 2.1 Methods & Storage Schema
- `Fuse(address)` — `0x5ac942e8` — `52,500` — Genesis.
- `CancelFuse(hash)` — `0xf9ca9dc3` — `73,500` — Genesis.
- `SetVariables(uint64,uint64,uint64,uint8,uint8)` — `0x15db3894` — `52,500` — `DynamicPlasmaSpork`.

| Prefix | Key Layout | Exact ABI Variable Signature | Notes |
|---|---|---|---|
| `0x01` | `[0x01] \|\| owner[20] \|\| id[32]` | `fusionInfo(uint256 amount, uint64 expirationHeight, address beneficiary)` | `owner` & `id` recovered from key |
| `0x02` | `[0x02] \|\| beneficiary[20]` | `fusedAmount(uint256 amount)` | Always written by `Fuse` (mod-$2^{256}$ wrap); deleted by `CancelFuse` when `amount == 0`; mirrored to `ChainCache` `[0x03,0x00]`! |
| `0x03` | `[0x03]` (1B singleton) | `plasmaVariables(uint64 maxBasePlasmaInMomentum, uint64 fusedPlasmaTarget, uint64 powPlasmaTarget, uint8 maxPriceChangePercent, uint8 priceChangeDenominator)` | Defaults to `(4_200_000, 1_050_000, 1_050_000, 10, 20)` |

### 2.2 Ordered Transitions
1. **`Fuse(address beneficiary)`**:
   - *Send*: 1) Unpack `beneficiary` (`ErrUnpackError`), 2) `TokenStandard != QSR || Amount < 1_000_000_000` (`10 QSR`) $\implies$ `ErrInvalidTokenOrAmount`, 3) `Amount % 100_000_000 != 0` $\implies$ `ErrInvalidTokenOrAmount`, 4) repack.
   - *Receive*: Re-validate; save `fusionInfo(Amount, frontier.Height + 3600, beneficiary)` at `[0x01] || sender[20] || sendHash[32]`; add `Amount` (`WrapAddUint256` mod $2^{256}$) and write `[0x02] || beneficiary[20]` unconditionally.
2. **`CancelFuse(hash id)`**:
   - *Send*: 1) Unpack `id` (`ErrUnpackError`), 2) `Amount > 0` $\implies$ `ErrInvalidTokenOrAmount`, 3) repack.
   - *Receive*: Re-validate; load `[0x01] || sender[20] || id[32]` (`ErrDataNonExistent`); require `frontier.Height >= ExpirationHeight` (`ErrRevokeNotDue`); subtract `Amount` from `[0x02] || beneficiary[20]` via `abi_common.SubUint256` (wrapping mod $2^{256}$ pre-DP, rejecting underflow with `ErrInsufficientBalance` post-DP; **deleting** `[0x02]` if `0` — which `cacheExtractor` records as a present `[]` entry at height $H$ in `ChainCache`!); delete `[0x01]` entry; emit 1 `ContractSend` (`ToAddress = sender`, `Amount`, `TokenStandard = QSR`, `Data = []`).
3. **`SetVariables(maxBase, fusedTarget, powTarget, maxPct, denom)`** (Post-`DynamicPlasmaSpork`):
   - *Send* (**exact order**): 1) `Address != *SporkAddress && Address != CommunitySporkAddress` (`ErrPermissionDenied`), 2) unpack (`ErrUnpackError`), 3) `Amount != 0` (`ErrInvalidTokenOrAmount`), 4) `maxBase < 210_000 || maxBase > 2_100_000_000` (`ErrForbiddenParam`), 5) `fusedTarget > maxBase || powTarget > maxBase - fusedTarget` (`ErrForbiddenParam`), 6) `fusedTarget < 1 || powTarget < 1` (`ErrForbiddenParam`), 7) `maxPct < 1 || maxPct > 100` (`ErrForbiddenParam`), 8) `denom < 1 || denom > 100` (`ErrForbiddenParam`), 9) repack.
   - *Receive*: Re-validate; if `CommunitySporkAddress`, verify active height window (`ErrPermissionDenied`); save `plasmaVariables` at `[0x03]`.

---

## 3. `PillarContract` (`z1qxemdeddedxpyllarxxxxxxxxxxxxxxxsy3fmg`)

### 3.1 Methods & Storage Schema (**Note `0x05` `le_u64` vs. `0x06` `be_u64`!**)
- `Register(string,address,address,uint8,uint8)` (`0x644de927`, `105,000`)
- `RegisterLegacy(string,address,address,uint8,uint8,string,string)` (`0xe4588207`, `105,000`)
- `UpdatePillar(string,address,address,uint8,uint8)` (`0xde0ae34b`, `52,500`)
- `Revoke(string)` (`0x95631306`, `73,500`)
- `Delegate(string)` (`0x7c2d5d6e`, `52,500`), `Undelegate()` (`0x7e8952c8`, `52,500`)
- `DepositQsr()` (`0xd49577f4`, `52,500`), `WithdrawQsr()` (`0xb3d658fd`, `73,500`), `CollectReward()` (`0xaf43d3f0`, `126,000` pre-`AcceleratorSpork` / `52,500` post), `Update()` (`0x20093ea6`, `52,500`).

| Prefix | Key Layout | Exact ABI Variable Signature | Notes |
|---|---|---|---|
| `0x01` | `[0x01] \|\| SHA3_256(name)[32]` | `pillarInfo(string name, address blockProducingAddress, address rewardWithdrawAddress, address stakeAddress, uint256 amount, int64 registrationTime, int64 revokeTime, uint8 giveBlockRewardPercentage, uint8 giveDelegateRewardPercentage, uint8 pillarType)` | `pillarType`: `1` Legacy, `2` Normal; active iff `revokeTime == 0`; never deleted |
| `0x02` | `[0x02] \|\| producingAddr[20]` | `producingPillarName(string name)` | **Never deleted**; address reusable only by same `name` |
| `0x03` | `[0x03] \|\| keyIdHash[32]` | `LegacyPillarEntry(uint8 pillarCount)` | Deleted when `pillarCount == 0` |
| `0x04` | `[0x04] \|\| backerAddr[20]` | `delegationInfo(string name)` | Deleted on `Undelegate` |
| `0x05` | **`[0x05] \|\| le_u64(epoch) \|\| raw_bytes(name)`** | `pillarEpochHistory(uint8 giveBlockRewardPercentage, uint8 giveDelegateRewardPercentage, int32 producedBlockNum, int32 expectedBlockNum, uint256 weight)` | **Little-Endian `u64` + raw unhashed `name`!** |
| `0x06` | **`[0x06] \|\| SHA3_256(name)[32] \|\| be_u64(effectiveEpoch)`** | `pillarEpochTerms(uint8 giveBlockRewardPercentage, uint8 giveDelegateRewardPercentage)` | **Big-Endian `u64` + `SHA3_256(name)`!** (`EpochRewardTermsSpork`) |

### 3.2 Ordered Validation & Transitions
- **Name & Percentages**: `1 <= len(name) <= 40` matching `^([a-zA-Z0-9]+[-._]?)*[a-zA-Z0-9]$` (`ErrInvalidName`); `GiveBlock <= 100 && GiveDelegate <= 100` (`ErrForbiddenParam`).
- **Dynamic QSR Cost**: `150,000 * 10^8 + N_active_normal * 10,000 * 10^8` (where `RevokeTime == 0 && PillarType == 2`, scanned via shared `ListActivePillars` in deterministic ascending `[0x01] || SHA3_256(name)` KV key order).
- **Revoke Window**: `((frontier.Timestamp - RegistrationTime) % 7,776,000) >= 7,171,200` (last 7d of 90d cycle; else `ErrRevokeNotDue`).
1. **`Register`**: *Send*: unpack, name & `%` check, `TokenStandard == ZNN && Amount == 15_000 * 10^8` (`ErrInvalidTokenOrAmount`), repack. *Receive*: compute `QsrCost` *before* saving; check `[0x01]` absent (`ErrNotUnique`) and `[0x02]` absent or `Name == param.Name` (`ErrNotUnique`); `checkAndConsumeQsr(sender, QsrCost)`; save `pillarInfo` (`PillarType = 2`) & `[0x02]`; emit 1 `ContractSend` burning `QsrCost` QSR at `TokenContract` (`0x3395ab94`).
2. **`RegisterLegacy`**: *Send*: unpack, name & `%` check, verify `CheckSwapSignature(2, sender, pubKeyStr, sigStr)` (`"ZNN swap retrieve legacy pillar"`, requiring `31 <= sigBytes[0] <= 34`, `ErrInvalidB64Decode` / `ErrInvalidSignature`), `15_000 ZNN` check, repack. *Receive*: load `[0x03] || keyIdHash` (`ErrNotEnoughSlots` if absent; if `PillarCount == 0`, reject with `ErrNotEnoughSlots` post-DP vs. `uint8(0) - 1 -> 255` wrap pre-DP), verify `[0x01]` absent (`ErrNotUnique`) and `[0x02]` absent or `Name == param.Name` (`ErrNotUnique`), consume flat `150,000 * 10^8` QSR via `checkAndConsumeQsr`, decrement/delete `[0x03]`, save `pillarInfo` (`PillarType = 1`) & `[0x02]`, and emit `Burn`.
3. **`Revoke(name)`**: *Send*: unpack, name check, `Amount == 0`, repack. *Receive*: load `pillar` (`ErrDataNonExistent`), check `RevokeTime == 0` (`ErrNotActive`), `StakeAddress == sender` (`ErrPermissionDenied`), `PillarGetRevokeStatus` (`ErrRevokeNotDue`); set `RevokeTime = now, Amount = 0`, save (`[0x02]` & `[0x04]` untouched!); emit 1 `ContractSend` refunding `15,000 ZNN` to `StakeAddress`.
4. **`UpdatePillar`**: *Send*: unpack, name & `%` check, `Amount == 0`, repack. *Receive*: load `pillar` (`ErrDataNonExistent`), `StakeAddress == sender` (`ErrPermissionDenied`), `RevokeTime == 0` (`ErrNotActive`). If `ProducerAddress` changed, check `[0x02]` availability (`ErrNotUnique`) and write new `[0x02]` (keeping old `[0x02]`). If percentages changed and `EpochRewardTermsSpork` is active: write baseline old terms at `EffectiveEpoch = 0` if empty, else delete records strictly older than the governing record at `lastEpoch + 1`, and save new terms at `EffectiveEpoch = currentEpoch + 1`. Save updated `pillarInfo`.
5. **`Delegate(name)` / `Undelegate()`**: `Delegate` checks `CheckPillarName(name)` (`ErrInvalidName`) then `Amount == 0` on send, and on receive verifies pillar exists (`ErrDataNonExistent`) & active (`ErrNotActive`) and saves `[0x04] || sender[20]`. `Undelegate` checks `Amount == 0`, `[0x04] || sender[20]` exists (`ErrDataNonExistent`), deletes it.
6. **`Update()`**: `checkAndPerformUpdate` (`ErrUpdateTooRecent`); settles up to `MaxInt32` (pre-DP) or `50` (post-DP) due epochs (wrapping `EpochStats` / `GetPillarDelegationsByEpoch` provider errors as fatal `vmerr.InternalError`; `(nil, nil)` `EpochStats` returns `vmerr.InternalError` pre-DP vs. status-2 validation rollback post-DP):
   - Per-pillar reward for epoch $e$ (`E_p == 0 => 0`):
     $$\text{BlockReward}_p = P_{\text{mom}} \cdot B_p, \qquad \text{DelegationReward}_p = \begin{cases} 0 & W_{\text{total}} == 0 \\ \left\lfloor \dfrac{\lfloor D_{\text{mom}} \cdot B_p \cdot W_p \cdot B_{\text{exp,total}} / E_p \rfloor}{W_{\text{total}}} \right\rfloor & W_{\text{total}} > 0 \end{cases}$$
   - Resolve `(giveBlock, giveDelegate)` (from `PillarEpochTerms <= e` if spork active, pruning older records), save `[0x05] || le_u64(e) || name`, credit `TotalReward_p - toGive_p` to `RewardWithdrawAddress` (`toGive_p = (giveBlock*BlockReward_p + giveDelegate*DelegationReward_p)/100`), and distribute `toGive_p` across `GetPillarDelegationsByEpoch(e)` (`288`-tick `TruncDiv(..., 288)` average per backer, calling `addReward` for every sorted backer even if `0`; when `backersTotal == 0`, credit `toGive_p` to `RewardWithdrawAddress` — note pre-DP refunds only when a non-nil `delegations[name]` entry exists with `backersTotal == 0`, whereas post-DP also refunds when `delegations[name]` is absent or `nil`!).

---

## 4. `TokenContract` (`z1qxemdeddedxt0kenxxxxxxxxxxxxxxxxh9amk0`)

- **Storage**: `[0x01] || zts[10]` $\to$ `tokenInfo(address owner, string tokenName, string tokenSymbol, string tokenDomain, uint256 totalSupply, uint256 maxSupply, uint8 decimals, bool isMintable, bool isBurnable, bool isUtility)`.
- **Ordered `checkToken` (on `IssueToken` Send)**:
  1. `len(TokenName) == 0 || len(TokenName) > 40` $\implies$ `ErrTokenInvalidText`.
  2. `len(TokenSymbol) == 0 || len(TokenSymbol) > 10` $\implies$ `ErrTokenInvalidText`.
  3. `len(TokenDomain) > 128` $\implies$ `ErrTokenInvalidText`.
  4. `TokenName` fails `^([a-zA-Z0-9]+[-._]?)*[a-zA-Z0-9]$` $\implies$ `ErrTokenInvalidText`.
  5. `TokenSymbol` fails `^[A-Z0-9]+$` $\implies$ `ErrTokenInvalidText`.
  6. `len(TokenDomain) != 0` and fails `^([A-Za-z0-9][A-Za-z0-9-]{0,61}[A-Za-z0-9]\.)+[A-Za-z]{2,}$` $\implies$ `ErrTokenInvalidText`.
  7. `TokenSymbol == "ZNN" || TokenSymbol == "QSR"` $\implies$ `ErrTokenInvalidText`.
  8. `Decimals > 18` $\implies$ `ErrTokenInvalidText`.
  9. `MaxSupply == 0 || MaxSupply > 2^255 - 1` $\implies$ `ErrTokenInvalidAmount`.
  10. `MaxSupply < TotalSupply` $\implies$ `ErrTokenInvalidAmount`.
  11. `!IsMintable && MaxSupply != TotalSupply` $\implies$ `ErrTokenInvalidAmount`.
- **Methods**:
  - `IssueToken(string,string,string,uint256,uint256,uint8,bool,bool,bool)` (`0xbc410b91`, `73,500`): `checkToken` + `1 ZNN` fee (`ErrInvalidTokenOrAmount`). Derives `zts = SHA3_256(sendBlock.Hash)[0..10]` (`ErrIDNotUnique`), saves `[0x01] || zts`, `AddBalance(zts, TotalSupply)`, emits 1 `ContractSend` (`ToAddress = sender`, `Amount = TotalSupply`, `TokenStandard = zts`, `Data = []`, emitted even if `TotalSupply == 0`!).
  - `Mint(tokenStandard,uint256,address)` (`0xcd70f9bc`, `73,500`): `param.Amount > 0 && block.Amount == 0` (`ErrInvalidTokenOrAmount`). Requires `IsMintable` (`ErrPermissionDenied`), `MaxSupply - TotalSupply >= param.Amount` (`ErrTokenInvalidAmount`), and caller check (**`IsEmbeddedAddress(sender)` for ZNN/QSR**, `Owner == sender` for issued ZTS, else `ErrPermissionDenied`). Increments `TotalSupply` & `AddBalance`, emits 1 `ContractSend` (`Data = PackMethod("Donate")` `0xcb7f8b2a` if `ReceiveAddress` is embedded, else `[]`).
  - `Burn()` (`0x3395ab94`, `52,500`): `block.Amount > 0` (`ErrInvalidTokenOrAmount`); requires `IsBurnable || Owner == sender` (`ErrPermissionDenied`); decrements `TotalSupply` (and `MaxSupply` if `!IsMintable`) via `abi_common.SubUint256` (mod-$2^{256}$ wrap pre-DP; `ErrTokenInvalidAmount` on underflow post-DP) and `SubBalance`.
  - `UpdateToken(tokenStandard,address,bool,bool)` (`0x2a3cf32c`, `52,500`): `block.Amount == 0`; `Owner == sender` (`ErrPermissionDenied`); `!tokenInfo.IsMintable && param.IsMintable` $\implies$ `ErrForbiddenParam`; if `IsMintable` flips `true -> false`, sets `MaxSupply = TotalSupply`.

---

## 5. `SentinelContract` (`z1qxemdeddedxsentynelxxxxxxxxxxxxxwy0r2r`)

- **Storage**: `[0x01] || owner[20]` $\to$ `sentinelInfo(address owner, int64 registrationTimestamp, int64 revokeTimestamp, uint256 znnAmount, uint256 qsrAmount)` (never deleted!).
- `Register()` (`0x4dd23517`, `52,500`): `TokenStandard == ZNN && Amount == 5,000 * 10^8` (`ErrInvalidTokenOrAmount`). Rejects if `[0x01] || sender[20]` exists **even if revoked** (`ErrAlreadyRegistered`); consumes `50,000 * 10^8` QSR via `checkAndConsumeQsr` (kept in contract, not burned).
- `Revoke()` (`0x58363e24`, `94,500`): `Amount == 0`; checks exists (`ErrDataNonExistent`), `RevokeTimestamp == 0` (`ErrAlreadyRevoked`), and `((now - RegistrationTimestamp) % 2,592,000) >= 2,332,800` (`ErrRevokeNotDue`); sets `RevokeTimestamp = now, ZnnAmount = 0, QsrAmount = 0`, emits 2 `ContractSend`s (`5,000 ZNN` + `50,000 QSR`).
- `Update()` (`0x20093ea6`, `52,500`): Up to `MaxInt32` (pre-DP) / `50` (post-DP) epochs. Eligible (`w = 1`) iff $s < t$ and `86,400 * 90 < (t - s) * 100` (**strict `>` 90%**, i.e. $\ge 77{,}761\text{ s}$!). Credits `(Z_tot / C, Q_tot / C)` to each eligible sentinel in key order.

---

## 6. `StakeContract` (`z1qxemdeddedxstakexxxxxxxxxxxxxxxxjv8v62`)

- **Storage**: `[0x01] || stakeAddress[20] || id[32]` $\to$ `stakeInfo(uint256 amount, uint256 weightedAmount, int64 startTime, int64 revokeTime, int64 expirationTime)`.
- `Stake(int64)` (`0xd802845a`, `52,500`): `Amount >= 10^8 && TokenStandard == ZNN` (`ErrInvalidTokenOrAmount`); `2_592_000 <= dur <= 31_104_000 && dur % 2_592_000 == 0` (`ErrInvalidStakingPeriod`). `WeightedAmount = ((9 + dur/2_592_000) * Amount) / 10` (512-bit intermediate quotient reduced mod $2^{256}$ via `WrapMulDivUint256`).
- `Cancel(hash)` (`0x5a92fe32`, `73,500`): `Amount == 0`; loads `[0x01] || sender[20] || id[32]` (`ErrDataNonExistent`). **Post-DP**: `RevokeTime != 0` $\implies$ `ErrStakeAlreadyRevoked` (pre-DP overwrites `RevokeTime` and emits `0 ZNN` block!). Requires `now >= ExpirationTime` (`ErrRevokeNotDue`); sets `RevokeTime = now, Amount = 0`, emits 1 `ContractSend` refunding ZNN.
- `Update()` (`0x20093ea6`, `52,500`): Up to `MaxInt32` (pre-DP) / `50` (post-DP) epochs. $w_i = \max(0, \min(E, \text{RevokeTime or } E) - \max(S, \text{StartTime})) \times \text{WeightedAmount}$. If $\sum w_i == 0$: post-DP deletes entries with `RevokeTime != 0 && RevokeTime < E` (pre-DP no-op). If $\sum w_i > 0$: calls `addReward(e, StakeAddress, 0, (Q_tot * w_i) / sum_w)` for **every** entry (even `0`) and deletes entries with `RevokeTime != 0 && RevokeTime < E`.

---

## 7. `SporkContract` (`z1qxemdeddedxsp0rkxxxxxxxxxxxxxxxx956u48`)

- **Storage**: `[0x01] || id[32]` $\to$ `sporkInfo(hash id, string name, string description, bool activated, uint64 enforcementHeight)` (mirrored to `ChainCache` `[0x04, 0x00] || id[32] || be_u64(H)`).
- **Authorization**: `*SporkAddress` (all heights) or `CommunitySporkAddress` (`z1qqvwzz2xq7q5gwk6uhcddgrpxlfcyzc8rsu82s`, statically allowed on send; dynamically checked on receive against `[10,109,240, 13,243,712)` or `[14,567,887, 19,791,986)`, else `ErrPermissionDenied`).
- **`CreateSpork(string,string)` (`0xb602e311`, `52,500`)**:
  - *Exact Send Check Order*: 1) sender check (`ErrPermissionDenied`), 2) `Amount != 0` $\implies$ `ErrInvalidTokenOrAmount` (*before* unpack!), 3) ABI unpack (**returns `ErrForbiddenParam` on unpack failure, NOT `ErrUnpackError`!**), 4) repack, 5) `len(name) < 5 || len(name) > 40 || len(description) > 400` $\implies$ `ErrForbiddenParam`.
  - *Receive*: Check community window if applicable; save `sporkInfo(sendBlock.Hash, name, description, false, 0)` at `[0x01] || sendBlock.Hash[32]`.
- **`ActivateSpork(hash)` (`0x25c54e96`, `52,500`)**:
  - *Exact Send Check Order*: 1) sender check (`ErrPermissionDenied`), 2) ABI unpack (**returns `ErrUnpackError` on failure!**), 3) `Amount != 0` $\implies$ `ErrInvalidTokenOrAmount`, 4) repack.
  - *Receive*: Check community window; load `[0x01] || id[32]` (`ErrDataNonExistent`); if `Activated` $\implies$ `ErrAlreadyActivated`; set `Activated = true, EnforcementHeight = frontier.Height + 6`, save.
