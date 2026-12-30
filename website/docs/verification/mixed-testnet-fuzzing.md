---
id: mixed-testnet-fuzzing
title: Mixed-Validator & Native Fuzzing
description: 10-phase 6-node mixed-validator adversarial testbed (2-way and 3-way with go-zenon and zenon-rs) plus 52.67M+ native Go fuzz executions with zero chain splits.
sidebar_position: 2
---

# Mixed-Validator Adversarial Fuzzing & Native Go Fuzzing

`go-zenon-v1` combines **12 native Go coverage-guided fuzz targets** (`test/fuzz/`) with a **10-phase, 6-node live mixed-validator adversarial testbed** (`cmd/mixed-testnet-fuzzer/`) capable of running both **2-way (`3 go-zenon + 3 go-zenon-v1`)** and **3-way (`2 go-zenon + 2 go-zenon-v1 + 2 zenon-rs`)** heterogeneous validator networks.

## 1. Native Go Coverage-Guided Fuzzing (`52.67M+` Execs · `0` Crashes)

All 12 `testing.F` targets in `test/fuzz/fuzz_test.go` and `test/fuzz/contracts_wire_fuzz_test.go`:

- `FuzzRLPDecode`, `FuzzProtobufDecode`, `FuzzJSONAccountBlock`, `FuzzZenonABI`
- `FuzzEnodeParse`, `FuzzDiscoveryV4PacketDecode`, `FuzzRLPxHandshakeAndFrameDecode`
- `FuzzCryptoVerify`, `FuzzVerifierAccountBlockAndMomentumStatic`
- `FuzzAll12EmbeddedContractsValidateSend` (all 12 contracts × all 32 spork activation masks)
- `FuzzProtocolWireAndLibp2pFrame` (all 9 `"eth"/61` wire decoders + `libp2p.ReadStreamFrame`)
- `FuzzRPCServerDispatch` (raw HTTP JSON-RPC requests against a live `rpc.Server`)

```bash
for fn in $(grep -oE '^func Fuzz[A-Za-z0-9_]+' test/fuzz/*_test.go | awk '{print $2}'); do
  go test -run=^$ -fuzz="^${fn}$" -fuzztime=20s ./test/fuzz/...
done
```

## 2. 10-Phase 6-Node Mixed-Validator Testbed (`cmd/mixed-testnet-fuzzer`)

Every phase enforces bit-for-bit momentum equality across all 6 validators, full embedded contract state parity, and log panic scanning:

| Phase | Adversarial Coverage |
|---|---|
| **1 · Bootstrap & Pre-Spork** | Legacy DevP2P 6-node mesh, cross-impl Pillar production, pre-DynamicPlasma `v1`/prices=0, PR #179 receive-with-data, pre-PTLC & non-spork refusals, PoW-only tx |
| **2 · Live Spork Ladder** | Live activation & enforcement of `Libp2pSpork` (live DevP2P → libp2p cutover), `DynamicPlasmaSpork` (`v1 → v2` + S-7/S-7b + PR #174/#179/#339/#346), `PTLCSpork`, `EmbeddedRefundSpork`, `EpochRewardTermsSpork` |
| **3 · All 12 Contracts + WS** | Brute-forces every contract & method across all 12 embedded contracts (incl. all 20 Bridge & 15 Liquidity methods) + `ledger.subscribe` WebSocket parity |
| **4 · Verifier, ABI & RPC Fuzz** | 28 verifier adversarial rules, deterministic ABI mutation fuzzer (all 12 contracts × 10 mutation classes incl. Issue #269 & PR #339), 72 RPC boundary probes + 500-call batch, PR #351/#355/#357 `accountPool` 2,000-unseen-addr RSS probe |
| **5 · Double-Spends & Burst** | Simultaneous cross-impl double-spend races, duplicate-token race, and 72-block chained 1-KiB Dynamic Plasma congestion burst (`nextFusionPrice 1000 → 1100`) |
| **6 · Rogue Libp2p Wire Fuzz** | Real `/znn/eth/1` rogue peer injecting PR #350 bad pubkeys (`1, 31, 33, 64` bytes), tampered `ChangesHash`, 1,024-hash `GetBlocksMsg`, bogus side-chains, corrupted protobufs, and raw TCP junk — verifying immediate quarantine on `go-zenon-v1` |
| **7 · Crash, Halt & Quorum** | Abrupt `SIGKILL` (`kill -9`) & WAL recovery, full 6-node halt & S-5 staggered restart, minority quorum loss (`2 < 3`) & rejoin |
| **8 · Bidirectional 3v3 Reorg** | Partitions `[0,1,2]` vs `[3,4,5]` with conflicting double-spends (`txA` vs `txB`) and forces competing-fork reorgs in **both** directions (`8A` & `8B`) |
| **9 · Cold Cross-Impl Sync** | Spawns `v1-cold ← ref1` and `ref-cold ← v1_1` from genesis and verifies every single momentum `1..tip` and embedded state bit-for-bit |
| **10 · Unknown Spork Halt** | Activates an unimplemented spork and verifies all 6 validators refuse to cross `enforcementHeight` + S-4c post-halt restart check |

## Running the Testbed

```bash
go build -o /tmp/znnd-v1 ./cmd/znnd
go build -o /tmp/mixed-testnet-fuzzer ./cmd/mixed-testnet-fuzzer

# 2-way (3 go-zenon + 3 go-zenon-v1)
/tmp/mixed-testnet-fuzzer \
  --ref-znnd /path/to/go-zenon/znnd \
  --v1-znnd /tmp/znnd-v1 \
  --work-dir /tmp/mixed-fuzz-2way

# 3-way (2 go-zenon + 2 go-zenon-v1 + 2 zenon-rs)
/tmp/mixed-testnet-fuzzer \
  --ref-znnd /path/to/go-zenon/znnd \
  --v1-znnd /tmp/znnd-v1 \
  --rs-znnd /path/to/zenon-rs/znnd \
  --work-dir /tmp/mixed-fuzz-3way
```

## Real Bugs Caught & Fixed by This Campaign

1. **Pebble v2 `SIGKILL` Crash Durability (`internal/node/node.go`):** Phase 8B caught Pebble v2's `LogWriter` holding up to ~25 quiet momentums in its 32 KiB user-space RAM buffer when `SyncWrites` was `false`. Fixed by enabling **`nomOpts.SyncWrites = true`** and guarded by subprocess `kill -9` test `TestNodeNomStoreCrashDurabilityUnderSIGKILL`.
2. **Live-Tip RPC Parity (`internal/rpc/`):** Caught and fixed `embedded.swap.getAssets` epoch decay, `embedded.accelerator` phase vote-object shape & sorting, and `ZeroTokenStandard` omission in `ledger.getAccountInfoByAddress` (`TestLiveTipRPCParityFixes`).

## Verified Campaign Results

- **2-Way (`3 go-zenon + 3 go-zenon-v1`, baseline `main`):** `10/10` phases PASS · `335` verified momentums (`ref=166, v1=168`) · `360/360` ABI mutations · `72/72` RPC probes (`0` diffs) · `+0.2 MiB` RSS · `20/20` double-spend races · **`0` findings, `0` splits**.
- **2-Way (`3 go-zenon + 3 go-zenon-v1`, `dev` `1c6e3d8` / `v0.1.0-rc1`):** `10/10` phases PASS (`3,327.2s`) · `282` verified momentums (`ref=139, v1=142`, halt at `289/290`) · `360/360` ABI mutations · `72/72` RPC probes (`0` diffs) · `+0.3 MiB` RSS · `20/20` double-spend races · `12/12` native Go fuzz targets (`20.60M` execs, `0` crashes) · live Alphanet sync `1 → 14,783,400` (~61m 15s, ~4,020 mom/s, `0` diffs) · **`0` findings, `0` splits** (full report in `docs/V0_1_0_RC1_VERIFICATION.md`).
- **3-Way (`2 go-zenon + 2 go-zenon-v1 + 2 zenon-rs`, unbroken run):** `10/10` phases PASS (`3,087.9s`) · `252` verified momentums (`ref=85, v1=84, rs=82`) · `+0.3 MiB` RSS · **`0` findings, `0` splits**.
