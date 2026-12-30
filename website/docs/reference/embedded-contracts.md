---
id: embedded-contracts
title: Embedded Contracts
description: Complete reference for all 12 embedded Network of Momentum smart contracts, deterministic VM execution, and consensus quirks.
sidebar_position: 2
---

# Embedded Contracts (`12 / 12`)

All **12 Zenon Network of Momentum embedded contracts** live under `internal/vm/contracts/<name>/` with a standardized layout (`methods.go`, `storage.go`, optional `update.go`, plus `bridge/methods_admin.go`) and are dispatched by `internal/vm/supervisor` with strict ABI canonical re-pack validation (PR #339), deterministic `FlatOverlay` rollback on validation failure, fatal `vmerr.InternalError` propagation on storage/corrupt-variable faults, and `EmbeddedRefundSpork` refunds.

## Contract Matrix

| # | Contract | Address | Key Methods |
|---:|---|---|---|
| 1 | **Plasma** | `z1qxemdeddedxplasmaxxxxxxxxxxxxxxxxsctrp` | `Fuse`, `CancelFuse`, `SetVariables` (PR #174 `SporkAddress`-governed) |
| 2 | **Pillar** | `z1qxemdeddedxpyllarxxxxxxxxxxxxxxxsy3fmg` | `Register`, `RegisterLegacy`, `Revoke`, `UpdatePillar` (PR #288), `Delegate`, `Undelegate`, `DepositQsr`, `WithdrawQsr`, `CollectReward`, `Update` |
| 3 | **Token** | `z1qxemdeddedxt0kenxxxxxxxxxxxxxxxxh9amk0` | `IssueToken`, `Mint`, `Burn`, `UpdateToken` |
| 4 | **Sentinel** | `z1qxemdeddedxsentynelxxxxxxxxxxxxxwy0r2r` | `Register`, `Revoke`, `DepositQsr`, `WithdrawQsr`, `CollectReward`, `Update` |
| 5 | **Swap** | `z1qxemdeddedxswapxxxxxxxxxxxxxxxxxxl4yww` | `RetrieveAssets` (`"Zenon secp256k1 signature:"`, double-SHA256, epoch decay) |
| 6 | **Stake** | `z1qxemdeddedxstakexxxxxxxxxxxxxxxxjv8v62` | `Stake` (1–12 months), `Cancel`, `CollectReward`, `Update` |
| 7 | **Spork** | `z1qxemdeddedxsp0rkxxxxxxxxxxxxxxxx956u48` | `CreateSpork`, `ActivateSpork` (`SporkAddress`-gated) |
| 8 | **Accelerator** | `z1qxemdeddedxaccelerat0rxxxxxxxxxxp4tk22` | `CreateProject`, `AddPhase`, `UpdatePhase`, `Donate`, `VoteByName`, `VoteByProdAddress`, `Update` |
| 9 | **HTLC** | `z1qxemdeddedxhtlcxxxxxxxxxxxxxxxxxygecvw` | `Create`, `Unlock` (SHA3-256 & SHA-256), `Reclaim`, `DenyProxyUnlock`, `AllowProxyUnlock` |
| 10 | **PTLC** | `z1qxemdeddedxptlcxxxxxxxxxxxxxxxxx6lqady` | `Create`, `CreateWithReclaimLock`, `Unlock`, `ProxyUnlock`, `Reclaim`, `ReclaimWithSignature` (Ed25519, BIP-340 Schnorr, secp256k1, PR #162, PR #216) |
| 11 | **Bridge** | `z1qxemdeddedxdrydgexxxxxxxxxxxxxxxmqgr0d` | All **20** active methods: `WrapToken`, `UpdateWrapRequest`, `SetNetwork`, `RemoveNetwork`, `SetTokenPair`, `SetNetworkMetadata`, `RemoveTokenPair`, `Halt`, `Unhalt`, `Emergency`, `ChangeTssECDSAPubKey` (PR #347), `ChangeAdministrator`, `ProposeAdministrator`, `SetAllowKeyGen`, `SetBridgeMetadata`, `UnwrapToken`, `RevokeUnwrapRequest`, `Redeem`, `NominateGuardians`, `SetOrchestratorInfo` |
| 12 | **Liquidity** | `z1qxemdeddedxlyquydytyxxxxxxxxxxxxflaaae` | All **15** methods: `Update`, `Donate`, `Fund`, `BurnZnn`, `SetTokenTuple` (PR #210), `LiquidityStake`, `CancelLiquidityStake`, `UnlockLiquidityStakeEntries`, `SetAdditionalReward`, `CollectReward`, `SetIsHalted`, `ChangeAdministrator`, `ProposeAdministrator`, `NominateGuardians`, `Emergency` |

## Shared Security & Determinism Guarantees

- **Strict Canonical ABI Re-Packing (PR #339) & `0.0.11` Hardening:** After `DynamicPlasmaSpork`, embedded call payloads with non-canonical padding, aliased dynamic slice offsets (Issue #269), or trailing garbage are rejected deterministically, and `IsConsensusHardeningEnforced` activates `Uint256` overflow/underflow checks (`go-zenon` #359), `Bridge.Redeem`/`RemoveTokenPair`/`TimeChallenge` guards, `PTLC` BIP-340 `mod n` challenge reduction, and `Pillar` `RegisterLegacy`/zero-backer refund rules while preserving byte-for-byte pre-spork Alphanet parity.
- **Verifier Error Parity:** All **159 canonical sentinel errors** (`84` VM/contract + `74` Verifier verdicts + `ErrVerifierInternal`) preserve exact validation ordering across all 32 spork-mask combinations, while storage/corrupt-variable faults abort fatally via `vmerr.InternalError` instead of emitting status-2 rollback blocks.
- **Exhaustive Fuzz & Multi-Node Testing:** Every single contract method above is covered by both native Go coverage-guided fuzzing (`FuzzAll12EmbeddedContractsValidateSend`, 3.81M+ execs) and live Phase 3 brute-force execution in `cmd/mixed-testnet-fuzzer`.
