# Mixed-Validator Adversarial Fuzzing & Consensus-Split Testbed (`go-zenon-v1`)

This document describes the reproducible multi-node adversarial fuzzing harness (`cmd/mixed-testnet-fuzzer`) and expanded Go coverage-guided fuzz targets (`test/fuzz`) built to try to **break, crash, desync, or fork `go-zenon-v1`** in live mixed-validator clusters alongside reference `go-zenon` — and optionally `zenon-rs` in a **3-way (`2 + 2 + 2`)** heterogeneous network.

---

## 1. Quickstart

### Build the binaries

```bash
go build -o /tmp/znnd-v1 ./cmd/znnd
go build -o /tmp/mixed-testnet-fuzzer ./cmd/mixed-testnet-fuzzer
```

### Run a 2-way mixed cluster (`3 go-zenon + 3 go-zenon-v1`)

```bash
/tmp/mixed-testnet-fuzzer \
  --ref-znnd /path/to/go-zenon/znnd \
  --v1-znnd /tmp/znnd-v1 \
  --work-dir /tmp/mixed-fuzz-2way \
  --seed 1337 \
  --abi-fuzz-rounds 360 \
  --double-spend-rounds 20 \
  --base-port 39200
```

### Run a 3-way heterogeneous cluster (`2 go-zenon + 2 go-zenon-v1 + 2 zenon-rs`)

```bash
/tmp/mixed-testnet-fuzzer \
  --ref-znnd /path/to/go-zenon/znnd \
  --v1-znnd /tmp/znnd-v1 \
  --rs-znnd /path/to/zenon-rs/znnd \
  --work-dir /tmp/mixed-fuzz-3way \
  --seed 9001 \
  --abi-fuzz-rounds 120 \
  --double-spend-rounds 8 \
  --base-port 39400
```

### CLI flags

| Flag | Default | Description |
|---|---|---|
| `--ref-znnd` | *(required)* | Path to reference `go-zenon` `znnd` binary |
| `--v1-znnd` | *(required)* | Path to `go-zenon-v1` `znnd` binary |
| `--rs-znnd` | `""` | Optional `zenon-rs` `znnd` binary (switches topology to 3-way `2+2+2`) |
| `--work-dir` | `./mixed-fuzz-workdir` | Isolated directory for configs, keyfiles, DBs, logs, and `report.json` |
| `--seed` | `1337` | Deterministic PRNG seed for ABI mutations and fuzzing |
| `--abi-fuzz-rounds` | `360` | Number of deterministic ABI mutation rounds across all 12 contracts |
| `--double-spend-rounds` | `20` | Number of simultaneous cross-implementation double-spend races |
| `--base-port` | `39200` | Base localhost port (reserves 90 ports for 6 validators + 2 cold sync nodes) |
| `--start-phase` | `1` | Start or resume an existing `--work-dir` cluster at phase `1..10` |
| `--max-phase` | `10` | Stop cleanly after phase `1..10` |

> **Safety:** All node configs, datadirs, wallets, and genesis files live exclusively under `--work-dir` (`ChainID=69`, localhost-only, `NATPortMap=false`, zero external seeders). No live user datadir is ever touched.

---

## 2. Ten-Phase Adversarial Test Matrix

Every phase enforces bit-for-bit momentum equality across all 6 validators (`Height`, `Hash`, `PreviousHash`, `Timestamp`, `Version`, `ChangesHash`, `NextFusionPrice`, `NextWorkPrice`, `Content` headers, `Producer`), embedded contract state parity across all 12 contracts, and scans every node log for panics/fatal runtime errors.

| Phase | Coverage & Attack Surface |
|---|---|
| **Phase 1: Bootstrap & Pre-Spork** | Legacy DevP2P 6-node mesh; verifies every active implementation produces momentums; pre-DynamicPlasma `version=1` / `prices=0`; pre-spork `UserReceive` with non-empty `Data` accepted (PR #179); pre-`PTLCSpork` `PTLC.Create` refused; non-`SporkAddress` `ActivateSpork` refused; pre-DynamicPlasma PoW-only tx confirmed. |
| **Phase 2: Live Spork Activation Ladder** | Live activation & enforcement of all 5 remaining sporks (`Libp2pSpork` live DevP2P → libp2p cutover across all 6 mixed validators, `DynamicPlasmaSpork` exact `v1 → v2` boundary + S-7/S-7b recency + PR #174/#179/#339/#346, `PTLCSpork`, `EmbeddedRefundSpork`, `EpochRewardTermsSpork`) — all 8 implemented sporks live & enforced. |
| **Phase 3: All 12 Embedded Contracts + WebSocket** | Brute-forces every contract & method across all 12 embedded contracts: `Plasma`, `Token`, `Pillar` (incl. PR #288), `Sentinel`, `Stake`, `Accelerator`, `HTLC` (SHA3-256 Unlock + SHA-256 Reclaim + proxy toggle), `PTLC` (Ed25519 + BIP-340 ProxyUnlock + secp256k1 scalar + PR #216 `ReclaimLock` + PR #162 bad point), `Swap` (valid secp256k1 claim + invalid sig refusal), `Spork`, `Bridge` (all 20 methods + PR #347), `Liquidity` (all 15 methods + PR #210), plus `ledger.subscribe` WebSocket streaming parity. |
| **Phase 4: Verifier PR Regressions, ABI Fuzz, RPC Fuzz & RSS Probe** | 28 verifier adversarial account-block attacks (B-2..B-14, PR #182/#248/#327); deterministic ABI mutation fuzzer across all 12 contracts × 10 mutation classes (PR #339 non-canonical padding, truncations, trailing garbage, bit flips, PR #205/#273 `0x7fff...` offset bombs, unknown selectors, empty/short calldata, invalid UTF-8, Issue #269 aliased dynamic slices); 72 all-RPC boundary/extreme-paging probes + PR #190 null descendant + PR #251 1000-digit amount + PR #89 500-call JSON-RPC batch; PR #351/#355/#357 `accountPool` lookup-miss RSS amplification probe (2,000 unseen addresses × 3 RPCs). |
| **Phase 5: Chaos, Double-Spend Races & Dynamic Plasma Congestion** | Simultaneous cross-implementation double-spend races (same account, same height, different hashes published concurrently to opposing implementations); concurrent duplicate token issuance race; 72-block chained 1-KiB Dynamic Plasma congestion burst driving `nextFusionPrice` upward identically across all 6 validators. |
| **Phase 6: Rogue Libp2p Wire Fuzzer** | Connects a real adversarial libp2p peer speaking `/znn/eth/1` directly to `v1_1` and `ref1`, delivering PR #350 bad Ed25519 pubkey lengths (`1, 31, 33, 64` bytes), tampered `ChangesHash`, PR #84/#129 1,024-hash `GetBlocksMsg`, PR #83/#175/#244 bogus side-chain `NewBlockHashesMsg`, PR #141/#154 corrupted protobuf payloads, and PR #252 raw TCP junk; verifies `go-zenon-v1` immediately quarantines/drops the rogue peer with 0 panics and 0 splits. |
| **Phase 7: Crash, Halt & Quorum Recovery** | `7A`: abrupt `SIGKILL` (`kill -9`) of active validators mid-flight & WAL recovery; `7B`: full 6-node halt skipping election slots + staggered cold restart preserving the S-5 spork table; `7C`: minority quorum loss (`2 < MinConnectedPeers=3`) & full rejoin. |
| **Phase 8: Bidirectional 3v3 Network Partition & Competing-Fork Reorg** | `8A`: partitions validators into Island A `[0,1,2]` vs Island B `[3,4,5]` with conflicting double-spends (`txA` vs `txB`), advances Island A ahead by +6 momentums, heals, and verifies all 6 reorg onto Island A (`txA=true, txB=false`); `8B`: repeats in the reverse direction with Island B (`go-zenon-v1` / `zenon-rs`) winning by +6 momentums and verifies all 6 reorg onto Island B (`txA=false, txB=true`). |
| **Phase 9: Cold Cross-Implementation Genesis Sync** | Launches two brand-new cold nodes from genesis: `v1-cold` peering **only** with `ref1`, and `ref-cold` peering **only** with `v1_1`; verifies every single momentum `1..tip` and embedded contract state bit-for-bit. |
| **Phase 10: Unknown Spork Emergency Halt** | Creates and activates an unimplemented spork on-chain; verifies all 6 validators refuse to cross `enforcementHeight` (halting at `enforcementHeight - 1`, with `go-zenon-v1` fail-stopping cleanly on `ErrUnknownActiveSpork` per `spec/02 §7`) and verifies S-4c post-halt restart refusal. |

---

## 3. Native Go Coverage-Guided Fuzzing (`test/fuzz`)

In addition to live 6-node adversarial testing, `test/fuzz` provides 12 coverage-guided `testing.F` targets (9 existing wire/codec/crypto/verifier targets in `test/fuzz/fuzz_test.go` plus 3 new full-surface targets in `test/fuzz/contracts_wire_fuzz_test.go`):

- `FuzzAll12EmbeddedContractsValidateSend` — fuzzes `ValidateSend` across all 12 embedded contracts and all 32 spork-activation bitmasks.
- `FuzzProtocolWireAndLibp2pFrame` — fuzzes all 9 `"eth"/61` protocol wire decoders plus `libp2p.ReadStreamFrame`.
- `FuzzRPCServerDispatch` — fuzzes raw HTTP JSON-RPC request dispatch against a live `rpc.Server`.

Running all 12 targets (`20s` each × 18 workers) executed **`52.67 million`** inputs with **`0` crashes or panics**:

```bash
for fn in $(grep -oE '^func Fuzz[A-Za-z0-9_]+' test/fuzz/*_test.go | awk '{print $2}'); do
  go test -run=^$ -fuzz="^${fn}$" -fuzztime=20s ./test/fuzz/...
done
```

---

## 4. Real Bugs Discovered & Fixed by This Fuzzing Campaign

1. **CRITICAL — Pebble v2 Crash Durability (`internal/node/node.go`):**
   - **Discovery:** In Phase 8B (`3 go-zenon + 3 go-zenon-v1`), Island B (`v1_1..v1_3`) confirmed 10 momentums (`h=286..295`, ~13 KiB total over 4 minutes) and then received an ungraceful immediate exit. All 3 `go-zenon-v1` validators reopened at `h=285`, silently losing all 10 confirmed momentums and rolling the network back to Island A's losing fork.
   - **Root Cause:** `nomOpts.SyncWrites` was `false` (`pebble.NoSync`). CockroachDB Pebble v2's `record.LogWriter` buffers partial WAL records in a **32 KiB user-space RAM block** and does not even `write()` to the OS until 32 KiB accumulates (~25 quiet momentums / ~4.5 minutes) or `Sync` is requested.
   - **Fix:** Enabled `nomOpts.SyncWrites = true` on the canonical `nom` `VersionedStore` in `internal/node/node.go` (1 fsync per 10s momentum at tip; 1 fsync per coalesced batch during bulk sync; `ChainCache` auto-aligns on startup).
   - **Regression Test:** `TestNodeNomStoreCrashDurabilityUnderSIGKILL` in `internal/node/crash_durability_test.go` commits 3 small momentums (~3 KiB), kills the child subprocess with `SIGKILL` without calling `Stop()`, reopens the DB, and verifies zero lost momentums and exact `ChainCache` alignment.

2. **Live-Tip RPC Parity Fixes (`internal/rpc/`):**
   - `embedded.swap.getAssets` (`internal/rpc/api_swap.go`): now applies `swap.ApplyDecay(curEpoch, ...)` matching `getAssetsByKeyIdHash` and `go-zenon`.
   - `embedded.accelerator.getAll` & `getProjectById` (`internal/rpc/api_accelerator.go`): returns `phases` as `[]rpcPhaseWithVotes` (`{"phase": ..., "votes": ...}`) and sorts `getAll` by `LastUpdateTimestamp` DESC with `ID` ASC tie-breaker.
   - `ledger.getAccountInfoByAddress` (`internal/rpc/api_ledger.go`): omits `types.ZeroTokenStandard` from `balanceInfoMap` while retaining real zero-balance ZTS entries.
   - **Regression Test:** `TestLiveTipRPCParityFixes` in `internal/rpc/phase7_regression_test.go`.

---

## 5. Verification Summary

- **2-Way Mixed Cluster (`3 go-zenon + 3 go-zenon-v1`, baseline `main`):**
  - All **10/10 phases PASS**, **`0` findings**, **`0` panics**, **`0` chain splits** across **335 verified momentums** (`ref=166, v1=168`), `360/360` ABI fuzz rounds, `72/72` RPC probes (`0` err-class diffs), `20/20` double-spend races, `+0.2 MiB` `accountPool` RSS delta, rogue libp2p quarantine confirmed, both bidirectional 3v3 reorgs (`8A` & `8B`) converged onto the exact expected winner, cold cross-sync `1..335` bit-for-bit identical in both directions, and unknown-spork halt + S-4c restart verified at `h=342/343`.
- **2-Way Mixed Cluster (`3 go-zenon + 3 go-zenon-v1`, post-55-PR `dev` `1c6e3d8` / `v0.1.0-rc1`):**
  - All **10/10 phases PASS (`3,327.2s`, exit code `0`)**, **`0` findings**, **`0` panics**, **`0` chain splits** across **282 verified momentums** (`ref=139, v1=142`), `360/360` ABI fuzz rounds (`338` rejected / `22` accepted), `72/72` RPC probes (`0` err-class diffs), `20/20` double-spend races, `+0.3 MiB` `accountPool` RSS delta, Dynamic Plasma congestion burst (`46/72`, `1000 → 1100`), rogue libp2p wire quarantine, `SIGKILL`/halt/quorum recovery, both bidirectional 3v3 competing-fork reorgs (`8A` & `8B`), cold cross-impl genesis sync (`1..282` bit-for-bit in both directions), and unknown-spork halt + S-4c restart verified at `h=289/290`. Followed a full live Alphanet genesis-to-tip sync (`1 → 14,783,400` in ~61m 15s, ~4,020 mom/s, `0` diffs) and `12/12` native Go fuzz targets (`20.60M` execs, `0` crashes). See [`docs/V0_1_0_RC1_VERIFICATION.md`](V0_1_0_RC1_VERIFICATION.md).
- **3-Way Heterogeneous Cluster (`2 go-zenon + 2 go-zenon-v1 + 2 zenon-rs`, fixed `znnd-v1`, unbroken 10/10 run):**
  - **10/10 phases PASS (`3,087.9s`, exit code `0`)**, **`0` findings**, **`0` panics**, **`0` chain splits** across **252 verified momentums** (`ref=85, v1=84, rs=82`): all 3 independent implementations peered over DevP2P, switched live to libp2p, enforced all 8 sporks, brute-forced all 12 contracts + WebSocket, passed `28/28` verifier rules, `120/120` ABI fuzz rounds (`+240/240` on prior 3-way run), `72/72` RPC probes (`0` diffs), `+0.3 MiB` `accountPool` RSS delta, `8/8` (`+15/15`) double-spend races, `46/72` Dynamic Plasma congestion burst (`1000 → 1100`), rogue libp2p wire quarantine, `SIGKILL` / full-halt / quorum recovery, both bidirectional 3v3 competing-fork reorgs (`8A` & `8B`), cold cross-impl genesis sync (`1..252` bit-for-bit in both directions), and unknown-spork halt + S-4c post-halt restart check at `h=259/260`.
- **Native Go Fuzzing (`test/fuzz`):** `12/12` targets, `52.67M+` execs (baseline) + `20.60M` execs (`dev` / `v0.1.0-rc1`), `0` crashes.
- **Bend 2.0.40 Formal Verification (`test/bend`):** `go test -tags bendrules -count=1 ./test/bend/...` **PASS** (11/11 suites, 582 scenarios, 10,834 steps, 0 diffs; `bend.yml` CI green on `v0.1.0-rc1`).
