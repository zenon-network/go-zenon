---
id: bend-formal-verification
title: Bend 2.0.40 Formal Verification
description: Six-step Bend 2.0.40 and Lean 4.34.0 formal verification pipeline covering 11 protocol suites, 163 universal laws, 1,709 proofs/lemmas, 196 witnessed mutants, and 48 Go overlay fault checks.
sidebar_position: 1
---

# Bend 2.0.40 + Lean 4.34.0 Formal Verification

`go-zenon-v1` integrates an end-to-end **6-step formal verification pipeline** in [`test/bend/`](https://github.com/zenon-network/go-zenon-v1/tree/main/test/bend) covering **11 protocol rule suites**, **163 universal laws**, **1,709 constructive Bend 2 proofs/lemmas**, **196 witnessed model mutants**, and **48 compile-time Go `-overlay` fault-injection checks**.

## The 6-Step Verification Pipeline (`test/bend/run.sh`)

| Step | Mechanism | What It Proves |
|---:|---|---|
| **0** | Version Pin & Escape-Hatch Audit | Verifies exact `bend 2.0.40` in runtime & verdict images; forbids any `@unsafe` or `?TODO` across all `.bend` files |
| **1** | Bend Typechecker (`--check-only`) | Checks all `PROOF.bend` files across all 11 suites + `common/arith.bend` (`ALL PROOFS CHECK`) |
| **2** | Offline Lean 4.34.0 Kernel (`--verdict`) | Independently re-verifies every proof inside `go-zenon-bend:2.0.40-verdict` with `--network none` and `:ro` bind mount |
| **3** | Witnessed Model Mutants (`mutants.py`) | Applies **196** semantic mutations to `model.bend` and confirms every mutant breaks `PROOF.bend` AND flips `witness.bend` (`196/196` caught) |
| **4** | Go Differential Traces (`-tags bendrules`) | Executes Bend-generated deterministic & randomized traces directly against `go-zenon-v1`'s real Go packages (`582` scenarios, `10,834` steps, `0` diffs) |
| **5** | Compile-Time Fault Injection (`node_faults.py`) | Uses `go test -overlay` to inject **48** real bugs into `go-zenon-v1` without shipping a single line of fault-injection code in production binaries (`48/48` caught) |
| **6** | Optional Sharded Exhaustive BFS (`DEPTH=1..4`) | Exhaustively enumerates bounded state-machine traces across `SHARDS` workers |

## All 11 Formal Suites

| Suite | Laws | Focus Area | Go Differential Driver |
|---|---:|---|---|
| `arith_abi` | 15 | `Uint256` limb arithmetic, `TruncDiv` vs `FloorDiv`, canonical Zenon ABI re-pack | `arith_abi_test.go` |
| `storage_overlay` | 14 | `FlatOverlay` reference-map & transaction refinement, `VersionedStore` MVCC & `Pop(N)`, replay determinism | `storage_overlay_test.go` |
| `plasma` | 24 | Dynamic Plasma pricing, Euclidean step-down, fusion conservation/preconditions, PR #346 PoW | `plasma_test.go` |
| `pool_recency` | 8 | `AccountPool` fork priority & immutability, FIFO sequencer, unified S-7b acknowledgment recency | `pool_recency_test.go` |
| `elections_index` | 13 | `DelegationIndex` incremental equivalence & multi-op rollback, election weights & points | `elections_index_test.go` |
| `ledger` | 17 | Value conservation (incl. refunds), receive soundness iff, spork-off v0.0.10 parity, verifier soundness, Token.Burn underflow | `ledger_test.go` |
| `rewards` | 29 | Cumulative emission bounds, shared pro-rata pool conservation, snapshot isolation, `EpochRewardTermsSpork`, AddReward overflow | `rewards_test.go` |
| `escrow` | 18 | Multi-step vault conservation, non-overlapping windows, unified pay-once, `MaxDescendantDepth` rollback, HTLC/PTLC/Stake | `escrow_test.go` |
| `bridge_swap` | 16 | Bridge wrap/unwrap/redeem conservation & pair/redeemable guards, overflow-safe TimeChallenge, Swap decay & Liquidity | `bridge_swap_test.go` |
| `sync_reorg` | 5 | Parallel pre-verification equivalence, 30-block & finality reorg iff spec, rollback atomicity, peer penalty attribution | `sync_reorg_test.go` |
| `selector_rpc` | 4 | Pillar `ContentSelector` spec, hash-tiebreak polarity, selector-passes-verifier soundness, descendant-inclusive work bounds | `selector_rpc_test.go` |
| **Total** | **163** | **1,709 `PROOF.bend` defs · 196 witnessed mutants · 48 Go `-overlay` faults** | **11 Go drivers** |

## Running Locally

```bash
# Fast Go differential trace gate (~6 seconds, no Docker required)
go test -tags bendrules -count=1 ./test/bend/...

# Build pinned Docker images and run the complete 6-step pipeline
docker build -t go-zenon-bend:2.0.40 -f test/bend/Dockerfile test/bend
docker build -t go-zenon-bend:2.0.40-verdict -f test/bend/Dockerfile.verdict test/bend
BEND_MODE=docker VERDICT=1 test/bend/run.sh
```
