---
id: intro
title: Overview
description: Architecture, verification scorecard, repository layout, and safety guarantees for go-zenon-v1, a clean-room Go 1.26 Zenon Network of Momentum full node and Pillar validator.
sidebar_position: 1
---

# `go-zenon-v1`

**`go-zenon-v1`** is a ground-up, clean-room modern Go (`Go 1.26+`) full-node and Pillar validator implementation of the **Zenon Network of Momentum (`Alphanet`, `chainId = 1`)** — built for multi-core sync throughput, minimal dependencies, crash-durable Pebble v2 storage, formal verification in Bend 2.0.40 + Lean 4.34.0, and bit-for-bit consensus parity with [the original `go-zenon`](https://github.com/zenon-network/go-zenon/tree/dev-0.0.x) and [`0x3639/zenon-rs`](https://github.com/0x3639/zenon-rs).

:::warning Release Candidate
`go-zenon-v1` is a **release candidate** (`v1.0.0-rc2`) intended for testing, syncing, auditing, and heterogeneous mixed-validator validation. Do not deploy production Pillar keys without independent review and verified cold backups.
:::

## Why `go-zenon-v1`?

- **Multi-Core Sync & Storage Architecture:** Replaces single-threaded `goleveldb` with **CockroachDB `pebble/v2`** (multi-threaded compactions, 10-bit split-block Bloom filters, sharded block cache, lock-free MVCC `*pebble.Snapshot` reads, and `SyncWrites: true` crash durability) paired with a zero-allocation `FlatOverlay` and a **4-stage concurrent sync pipeline**.
- **Hand-Rolled Pure-Go Consensus Cryptography (6 Direct Dependencies):** Only **6 direct dependencies** in `go.mod` (`cockroachdb/pebble/v2`, `go-libp2p`, `go-libp2p-kad-dht`, `go-multiaddr`, `golang.org/x/crypto` for non-consensus wallet keyfile Argon2id, plus `dcrec/secp256k1/v4` for CI differential testing in `test/cryptodiff`). Consensus-critical cryptography (`SHA3-256`, `Keccak-256`, `RIPEMD-160`, Edwards25519 torsion checks, `secp256k1`, `BIP-340 Schnorr`, `Bech32`/`Bech32m`, `GoRandV1` with all 607 taps) and codecs (`Protobuf`, `RLP`, `JSON`, `Zenon ABI`) are hand-rolled on Go's standard library (with `crypto/ed25519`, `crypto/sha256`, and `crypto/sha512` from stdlib).
- **Pluggable Consensus Seam (Narwhal & Tusk Ready):** `LegacyDposV1` sits behind `ConsensusSwitcher` and explicit engine interfaces in `internal/consensus`, isolating future DAG/BFT upgrades from the VM, embedded contracts, storage layer, and RPC server.
- **Four Layers of Verification:** Independently verified via live Alphanet genesis-to-tip sync (`14.77M+` momentums, `2,096,937` consecutive 3-way local hashes = `0` diffs), **11 Bend 2.0.40 + Lean 4.34.0 formal suites** (`163` laws, `1,709` proofs, `196` mutants, `48` Go `-overlay` faults), **`52.67M+` native Go fuzz executions**, and **10-phase 6-node mixed-validator adversarial fuzzing** (both 2-way and unbroken 3-way `go-zenon + go-zenon-v1 + zenon-rs`).

## Feature & Parity Matrix

| Subsystem | Coverage | Notes |
|---|---|---|
| **P2P Transports** | DevP2P/RLPx + libp2p (`/znn/eth/1`, `/znn/eth/1/tiebreak`, `/znn/kad/1.0.0`) | Live `Libp2pSpork` cutover and direct `"P2PBackend": "libp2p"` cold joins |
| **Storage Engine** | CockroachDB `pebble/v2` + `FlatOverlay` + `HotStateCache` | `SyncWrites: true` crash durability on canonical `nom` DB (`SIGKILL`-verified) |
| **Embedded Contracts** | `12 / 12` | Plasma, Pillar, Token, Sentinel, Swap, Stake, Accelerator, Spork, HTLC, PTLC, Bridge, Liquidity |
| **Sporks** | `8 / 8` | Accelerator, HTLC, Bridge & Liquidity, Libp2p, Dynamic Plasma, PTLC, Embedded Refund, Epoch Reward Terms |
| **JSON-RPC & WS** | HTTP `35997`, WebSocket `35998` | 15 namespaces / 82 methods + `ledger.subscribe` streaming parity |
| **Binaries & FFI** | `znnd`, `libznn`, `devnet-keygen`, `genesishash`, `plasma-setvars`, `mixed-testnet-fuzzer` | Drop-in CLI flags, `znnd rollback`, `config.json` schema, and `libznn` C-ABI parity |

## Where to Go Next

- **[Installation](./getting-started/installation)** — Build pure-Go `znnd`, `libznn`, and helper CLIs with Go 1.26+.
- **[Running a Node](./getting-started/running-a-node)** — Sync Zenon Alphanet into a fresh Pebble v2 data directory.
- **[Acyclic Package DAG](./architecture/package-dag)** — Inspect the strictly acyclic `L0`–`L9` Go module layout.
- **[Pebble v2 & Sync Pipeline](./architecture/storage-and-pipeline)** — Deep dive into `VersionedStore`, `FlatOverlay`, and the 4-stage pipeline.
- **[Why `go-zenon-v1` Beats `zenon-rs` 4.5×–7×](./developers/go-zenon-v1-vs-zenon-rs-architecture)** — TL;DR & deep LLM refactoring blueprint for bringing this architecture to `zenon-rs`.
- **[Clean-Room Validator Rewrite Spec (`spec/01`–`10`)](/spec/01-PERFORMANCE-FORENSICS)** — Complete 10-chapter clean-room specification (crypto, codecs, storage keys, consensus, VM, 12 embedded contracts, P2P, Bend proofs, and 24-WP playbook) used to rewrite the validator from scratch.
- **[Bend 2.0.40 Formal Verification](./verification/bend-formal-verification)** — Run the 163 laws, 1,709 proofs, 196 mutants, and 48 Go `-overlay` faults.
- **[Mixed-Validator Fuzzing](./verification/mixed-testnet-fuzzing)** — Reproduce the 2-way and 3-way 6-node adversarial consensus-split testbed.
