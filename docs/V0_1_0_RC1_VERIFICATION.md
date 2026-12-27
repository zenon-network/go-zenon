# `go-zenon-v1` `dev` / `v0.1.0-rc1` Sync, Fuzzing & CI Verification Report

**Date:** 2026-12-05  
**Tested Commits:**
- `1c6e3d8` (`dev` tip after merging 55 security/correctness PRs `fix/issue-*` / `LUP-*` since `main` `124b4ce`) — live Alphanet genesis-to-tip sync, native Go fuzzing, and 10-phase 6-node mixed-validator adversarial fuzzing.
- `17e2411` (`dev`, `release/v0.1.0-rc1`, tag `v0.1.0-rc1`) — test-only Linux `SO_RCVBUF` adjustment in `internal/rpc/rpc_test.go` (`0` production code changes from `1c6e3d8`).

**Reference Implementations Used:**
- `go-zenon` (`dev` at `175f30560fa7347880f0c98cabb1ad27ba849f06`)
- Live Zenon Alphanet (`chainId = 1`) public nodes (`https://my.hc1node.com:35997`, `https://node.zenonhub.io:35997`) and previously captured local `go-zenon` / `zenon-rs` Alphanet sync checkpoints.

---

## Executive Summary

**Zero consensus splits, zero protocol/state diffs, zero panics, and zero production bugs** were found across the post-55-PR `dev` branch and `v0.1.0-rc1` release build. Two **test-only** issues surfaced during Linux CI (one fixed in `17e2411`, one intermittent test-harness timing race documented below for follow-up).

| Verification Layer | Scope | Result | Findings |
|---|---|---|---|
| **Live Alphanet Genesis-to-Tip Sync** | `h = 1 → 14,783,382` (followed live to `14,783,400`) + differential parity + graceful stop/restart | **PASS** (~61m 15s, ~4,020 mom/s avg, `0` diffs) | **0** |
| **Native Go Fuzzing (`test/fuzz`)** | All **12/12** `testing.F` targets (`20s` each × 18 workers) | **PASS** (`20,596,272` execs, `0` crashes) | **0** |
| **Mixed-Validator Adversarial Fuzzer** | **10/10** phases, 2-way cluster (`3 go-zenon + 3 go-zenon-v1`, `--seed 1337`, `360` ABI rounds, `20` double-spend rounds) | **PASS** (`3,327.2s`, `282` verified momentums + halt at `289/290`, `0` splits) | **0** |
| **GitHub Release CI (`znn_builder.yml`)** | Full test/lint gate, `govulncheck`, 6 platform targets (`znnd` + `libznn` + universal Darwin + `SHA256CHECKSUMS.txt`) | **PASS** (`10/10` jobs green, `v0.1.0-rc1` published) | **1 test-only** *(fixed in `17e2411`)* |
| **Branch Test CI (`test.yml`)** | `gofmt`, `go vet`, DAG, Windows lock tests, full + `-race` suite, `govulncheck`, version-script tests | **PASS** (`6/6` jobs green on `17e2411`) | **1 test-only flake** *(documented below)* |
| **Formal Verification CI (`bend.yml`)** | Bend 2.0.40 + Lean 4.34.0 (11 suites, `300` laws, `195` mutants, `48` Go `-overlay` faults) | **PASS** (`2/2` jobs green on `17e2411`) | **0** |

> **Scope Note:** The mixed-validator adversarial run in this campaign exercised the full **2-way** 6-node cluster (`3 go-zenon + 3 go-zenon-v1`, all 10 phases). A **3-way** run (`2 go-zenon + 2 go-zenon-v1 + 2 zenon-rs`) against `zenon-rs`'s `refactor/v2-architecture` branch was not part of this pass.

---

## 1. Live Alphanet Genesis-to-Tip Sync & Parity (`1c6e3d8`)

An isolated `znnd` instance (`-port 47995 -http-port 47997 -ws-port 47998`, fresh Pebble v2 data directory, default 12 Alphanet seeders) synced live Zenon Alphanet (`chainId = 1`) from genesis (`h = 1`, `9e204601d1b7b1427fe12bc82622e610d8a6ad43c40abf020eb66e538bb8eeb0`) to live tip:

### Throughput & Resource Profile

| Elapsed | Height / Target | Progress | Avg Rate | Peers | RSS | Disk |
|---:|---|---:|---:|---:|---:|---:|
| `16s` | `44,033 / 14,783,126` | `0.30%` | `2,752 mom/s` | `15` | — | — |
| `3m 39s` | `799,873 / 14,783,139` | `5.41%` | `3,657 mom/s` | `15` | `564 MiB` | `1.0 GB` |
| `13m 51s` | `3,419,777 / 14,783,178` | `23.13%` | `4,115 mom/s` | `16` | `682 MiB` | `3.5 GB` |
| `29m 11s` | `7,440,385 / 14,783,243` | `50.33%` | `4,248 mom/s` | `16` | `707 MiB` | `7.1 GB` |
| `44m 24s` | `11,025,921 / 14,783,309` | `74.58%` | `4,139 mom/s` | `16` | `1,017 MiB` | `10 GB` |
| `59m 40s` | `14,398,081 / 14,783,371` | `97.39%` | `4,022 mom/s` | `16` | `1,257 MiB` | `13 GB` |
| `~61m 15s` *(confirmed at `62m 25s`)* | **`14,783,382 / 14,783,382`** (`state = 2`) | **`100%`** | **`~4,020 mom/s`** | `16` | **`978 MiB`** | **`14 GB`** |

### Differential Hash & Embedded State Verification

- **Exact `go-zenon` `h = 10,835,383` checkpoint:** `hash` (`281603a906e8f4da0194c2402eebdc197f8b2cbf7031afde02204529d5140a98`) and `changesHash` (`a7ffc6f8bf1ed76651c14756a061d662f580ff4de43b49fa82d80a4b80f8434a`) matched bit-for-bit.
- **`go-zenon` log differential sweep (`h = 50 .. 10,836,750`):** **1,014 / 1,014** sampled checkpoints matched (`hash`, `timestamp`, `producer`, `tx count` — **0 mismatches**).
- **`zenon-rs` log differential sweep (`h = 10,835,350 .. 14,760,256`):** **511 / 511** sampled checkpoints matched (**0 mismatches**).
- **Live Public Alphanet RPC (`https://my.hc1node.com:35997`, `h = 1 .. 14,783,400`):** **12 / 12** sampled heights (including genesis, million-height boundaries, `14,760,256`, and live tip) matched on `hash`, `previousHash`, and `changesHash` (**0 mismatches**).
- **Live Embedded Contract State Parity at Tip:**
  - Exact JSON match against `https://my.hc1node.com:35997` for `embedded.spork.getAll` (`7`, 3 active: AcceleratorZ `1241273`, HTLC `4188199`, Multiverse `4188207`), `embedded.sentinel.getAllActive` (`226`), `embedded.token.getAll` (`330`), `embedded.bridge.getBridgeInfo`, `embedded.liquidity.getLiquidityInfo`, and `embedded.accelerator.getAll` (`201`).
  - `embedded.pillar.getAll` (`98` pillars) matched `https://node.zenonhub.io:35997` and a direct raw-momentum scan of Epoch `1836` (`14,778,208 .. 14,783,388`) on every field including `currentStats`. *(Note: `my.hc1node.com` and `node.atsocy.com` exhibited local consensus-stats lag on their non-consensus `currentStats` cache, whereas `go-zenon-v1` and `node.zenonhub.io` matched ground-truth momentum counts exactly.)*
- **Graceful Shutdown & Restart Recovery:**
  - Sent `SIGTERM` at `h = 14,783,394` (`f093ce4b...`) → clean exit.
  - Reopened Pebble DB in **7.5s** at exact height `14,783,394` (**0 lost momentums**), re-peered (`15` peers), and caught up live to `h = 14,783,400` (`d03b77c0...`, `state = 2`), matching `my.hc1node.com` bit-for-bit.

---

## 2. Native Go Coverage-Guided Fuzzing (`./test/fuzz/...`)

Ran all **12/12** `testing.F` targets sequentially (`-fuzztime=20s` each × 18 workers) on `1c6e3d8`:

| Target | Source File | Executions | Result |
|---|---|---:|---|
| `FuzzAll12EmbeddedContractsValidateSend` | `test/fuzz/contracts_wire_fuzz_test.go` | 3,272,497 | PASS |
| `FuzzEnodeParse` | `test/fuzz/fuzz_test.go` | 2,857,182 | PASS |
| `FuzzRLPxHandshakeAndFrameDecode` | `test/fuzz/fuzz_test.go` | 2,357,853 | PASS |
| `FuzzCryptoVerify` | `test/fuzz/fuzz_test.go` | 2,181,752 | PASS |
| `FuzzRLPDecode` | `test/fuzz/fuzz_test.go` | 1,979,660 | PASS |
| `FuzzJSONAccountBlock` | `test/fuzz/fuzz_test.go` | 1,940,208 | PASS |
| `FuzzZenonABI` | `test/fuzz/fuzz_test.go` | 1,850,954 | PASS |
| `FuzzVerifierAccountBlockAndMomentumStatic` | `test/fuzz/fuzz_test.go` | 1,696,593 | PASS |
| `FuzzProtobufDecode` | `test/fuzz/fuzz_test.go` | 1,156,531 | PASS |
| `FuzzProtocolWireAndLibp2pFrame` | `test/fuzz/contracts_wire_fuzz_test.go` | 1,145,224 | PASS |
| `FuzzRPCServerDispatch` | `test/fuzz/contracts_wire_fuzz_test.go` | 130,255 | PASS |
| `FuzzDiscoveryV4PacketDecode` | `test/fuzz/fuzz_test.go` | 27,563 | PASS |
| **Total (12 targets)** | | **20,596,272** | **12/12 PASS (0 crashes)** |

---

## 3. 10-Phase 6-Node Mixed-Validator Adversarial Fuzzer (`cmd/mixed-testnet-fuzzer`)

**Configuration:** `3 go-zenon (175f305) + 3 go-zenon-v1 (1c6e3d8)`, `--seed 1337`, `--abi-fuzz-rounds 360`, `--double-spend-rounds 20`, `--base-port 39200`, genesis hash `494e188a0534bd039ec7c060ca873bddac2bfca9c6a5c3c79cc8739b449cc428`.

**Overall Outcome:** **`COMPLETED` in `3,327.2s` (55m 27s) · `10/10` phases PASS · `0` findings · `0` panics · `0` chain splits**  
**Verified Chain:** `h = 1 .. 282` (`ref_momentums = 139`, `v1_momentums = 142`) + unknown-spork halt at `h = 289 / 290`.

| Phase | Verified Outcome |
|---|---|
| **1 · Bootstrap & Pre-Spork** | All 6 mixed validators peered over legacy DevP2P; bit-for-bit parity at `h = 10` (`ref=3, v1=6`); pre-DynamicPlasma `v1`/prices=0, PR #179 receive-with-data accepted, pre-PTLC & non-spork `ActivateSpork` refused, PoW-only tx (`difficulty=31500000`) confirmed identically. |
| **2 · Live Spork Ladder** | All 8 implemented sporks live & enforced identically (`libp2p@21` live DevP2P → libp2p cutover across all 6 nodes, `dp@32` exact `v1 → v2` boundary at `h=32→33`, `ptlc@46`, `refund@55`, `epoch-terms@64`); S-7/S-7b recency, PR #174/#179/#339/#346 all matched 100%. |
| **3 · All 12 Embedded Contracts + WS** | 12/12 embedded contracts (`Plasma`, `Token`, `Pillar` incl. PR #288, `Sentinel`, `Stake`, `Accelerator`, `HTLC`, `PTLC` incl. PR #162/#216, `Swap`, `Spork`, `Bridge` + `Liquidity` incl. PR #210/#347 & all 32 methods) + WebSocket `ledger.subscribe` (`ref=2, v1=2, overlap=2`) matched 100%. |
| **4 · Verifier, ABI Fuzz, RPC Fuzz & RSS** | `28/28` verifier adversarial rules matched 100%; `360/360` ABI mutation rounds matched 100% (`both_rejected=338, both_accepted=22`); `72/72` RPC probes (`0` err-class diffs; 500-call batch HTTP `200`/`200`); PR #351/#355/#357 `accountPool` 2,000-unseen-addr RSS probe: `v1_1` `140.4 → 140.8 MiB` (**`+0.3 MiB`** `<= 30.0 MiB`). |
| **5 · Double-Spends & Congestion** | `20/20` simultaneous cross-impl double-spend races resolved identically (`1-winner=20, neither=0`); duplicate-token race settled cleanly; 72-block chained 1-KiB Dynamic Plasma burst confirmed `46/72` with `nextFusionPrice 1000 → 1100` identically (`0` splits). |
| **6 · Rogue Libp2p Wire Fuzzer** | Rogue `/znn/eth/1` peer injecting bad Ed25519 pubkeys, tampered fusion price (`have 1000, want 10000`), oversized `GetBlocksMsg`, bogus side-chains, corrupted protobufs, and TCP junk immediately dropped/quarantined on `v1_1` (`peer_dropped=true, still_connected=false`) with `0` panics and `0` splits. |
| **7 · Crash, Halt & Quorum Recovery** | `7A`: mid-flight `SIGKILL` of `ref2` & `v1_2` → WAL recovered & converged at `h=252`; `7B`: full 6-node halt (25s) & staggered restart preserved S-5 spork table; `7C`: minority quorum loss (`2 < 3`) & rejoin converged cleanly at `h=259`. |
| **8 · Bidirectional 3v3 Partition Reorg** | `8A`: true competing fork at `h=262` (`f7700b7a..` vs `786177c4..`) → all 6 reorged onto Island A (`ref`) at `h=271` (`txA=true, txB=false`); `8B`: true competing fork at `h=273` (`cb1a2fd5..` vs `0015297d..`) → all 6 reorged onto Island B (`v1`) at `h=282` (`txA=false, txB=true`). |
| **9 · Cold Cross-Impl Genesis Sync** | `v1-cold` (peering **only** with `ref1`) and `ref-cold` (peering **only** with `v1_1`) both synced `1..282` **100% bit-for-bit identical** (momentums & embedded state). |
| **10 · Unknown Spork Emergency Halt** | Unknown spork `f1d7d24f...` scheduled for `h=290` halted all 6 validators cleanly at `h=289` (`v1_1` fail-stopped on `ErrUnknownActiveSpork`); S-4c post-halt restart check verified identically (`h=289`). |

**Validator Log Audit:** Inspected `v1_1.log`, `v1_2.log`, `v1_3.log`, and `v1-cold.log` in full — zero unexpected errors, zero panics. The only warnings/critical entries were the intentional Phase 6 rogue-peer rejection (`have 1000, want 10000: mismatch in momentum fusion price`), the intentional Phase 10 unknown-spork fail-stop (`height=290`), and the expected `0644` config-permission advisory on fuzzer-generated test configs.

---

## 4. Findings From Release CI (`v0.1.0-rc1`)

No production bugs were found. Two **test-only** Linux CI findings were identified during the `v0.1.0-rc1` release cut:

### Finding 1 (Fixed in `17e2411`) — Linux TCP Silly Window Syndrome Stall in `TestWSSlowReadersDoNotStarveGlobalCallSlots`

- **Location:** `internal/rpc/rpc_test.go:2836`
- **Symptom:** Passed on macOS (`1.71s`), failed deterministically on Linux `ubuntu-latest` (`11.88s` / `11.92s`, `slow conn 0 did not resume after its client started reading`) in initial CI runs `47512340081` and `47512338640`.
- **Root Cause:** The test called `tc.SetReadBuffer(4096)` on the client socket while Linux loopback auto-tuned the server's `SO_SNDBUF` to ~2.5 MiB (~157 queued 16 KiB replies). Clamping `SO_RCVBUF` to 4 KiB (far below Linux loopback's 64 KiB MSS and the 16 KiB reply frame size) triggered Silly Window Syndrome + 40 ms delayed-ACK throttling (~415 ms/frame in Linux Docker diagnostics). Draining enough of `SO_SNDBUF` (~1/3) for Linux `sk_stream_write_space()` to unblock `Write()` took ~18–20s, exceeding the test's 10s resume timeout even though the server itself resumed properly once drained.
- **Fix (`17e2411`):** Raised the test client socket buffer to `tc.SetReadBuffer(64 * 1024)` (still far below `callsPerConn * responseBytes = 32 MiB`, ensuring reliable backpressure stalls at `~420–518` calls while avoiding Linux loopback SWS).
- **Verification:** Passed **5/5** under `-race` in Linux Docker (`golang:1.26`, `~2.0s` each), **3/3** under `-race` on macOS (`1.71s`), full Linux Docker `-race ./internal/rpc` (`84.8s`), and GitHub Actions `znn_builder.yml` + `test.yml`.

### Finding 2 (Intermittent Test-Only Flake — Follow-up Candidate) — Timing Race in `TestPhase6_P6_05_DuplicateHashesDoNotDropHonestOrigin`

- **Location:** `internal/protocol/phase6_regression_test.go:410-451`
- **Symptom:** Failed once on `test.yml` run `47513316413` (`duplicate queued hashes falsely rejected/dropped honest origin: protocol: sync session origin peer rejected`), passed on `znn_builder.yml` (`47513319936`) and on `test.yml` rerun (`47513316413`).
- **Root Cause:** The test's mock `onReqHashes` injects a duplicate copy of Slot 1's hashes (`2..513`) when Slot 2 (`from = 514`) is requested, expecting `Downloader.DeliverHashes` to classify them as `dupQueued > 0`. Because `onReqBlocks` delivers and imports Slot 1's blocks concurrently, on a fast scheduler run Slot 1 (`2..513`) can finish importing into `canon` before Slot 2's duplicate hash reply is delivered—causing `dupQueued == 0` with `matchedFrom (514) > localHeight (513)` and legitimately triggering `originRejected` (`internal/protocol/downloader.go:618-626`).
- **Impact:** Test-harness race only (no protocol or downloader bug). Follow-up fix can hold Slot 1's block delivery behind a gate until after the duplicate hash reply is processed.

---

## 5. Published Release & Passing CI Runs (`17e2411`)

- **GitHub Pre-Release:** https://github.com/zenon-network/go-zenon-v1/releases/tag/v0.1.0-rc1 (13 artifacts: `znnd` + `libznn` for `linux-amd64/arm64`, `darwin-amd64/arm64/universal`, `windows-amd64`, and `SHA256CHECKSUMS.txt`)
- **Build & Release (`znn_builder.yml`):** https://github.com/zenon-network/go-zenon-v1/actions/runs/47513319936 (`10/10` jobs green)
- **Full & Race Test Suite (`test.yml`):** https://github.com/zenon-network/go-zenon-v1/actions/runs/47513316413 (`6/6` jobs green)
- **Bend 2.0.40 + Lean 4.34.0 Formal Verification (`bend.yml`):** https://github.com/zenon-network/go-zenon-v1/actions/runs/47513316405 (`2/2` jobs green)
