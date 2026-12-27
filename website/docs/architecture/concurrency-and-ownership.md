---
id: concurrency-and-ownership
title: Concurrency & Ownership
description: Strict L0-L5 lock ordering hierarchy, TaskGroup goroutine lifecycle ownership (OWNERSHIP.tsv), and deterministic reverse-order shutdown.
sidebar_position: 3
---

# Concurrency, Lock Hierarchy & Shutdown Order

Every mutex, bounded channel, cache cap, and goroutine lifetime in `go-zenon-v1` is specified in [`OWNERSHIP.tsv`](https://github.com/zenon-network/go-zenon-v1/blob/main/OWNERSHIP.tsv) and exercised under `go test -race` in CI.

## Strict Lock Hierarchy (`L0` → `L7`)

Locks may only be acquired in strictly ascending rank order (`L0` outermost → `L7` leaf). Callbacks and P2P network sends are **never** invoked while holding `L1` (`chainInsertMu`) — the **Unlock-Before-Callback Law**.

| Rank | Lock / Component | Role |
|---|---|---|
| **L0** | `lifecycleMu` (`Node`) | Serializes `Start()` / `Stop()` and guards `<DataPath>/.lock` OS `flock` |
| **L1** | `chainInsertMu` (`MomentumPool`) | Single-writer canonical chain mutation lock (insert, coalesced batch, rollback) |
| **L2** | `p2pMu` (`SwitcherServer`), `rpcSubMu` (`RPC`), `PillarWorker` | Subsystem coordination (note `PillarWorker` acquires `L2` then `L1` only during block assembly, releasing before broadcast) |
| **L3** | `peerSetMu` / `peerMu` (`P2P`, `Protocol`) | Peer registry, inbound semaphore, per-peer broadcast queue (`1024` msgs / `16 MiB`) |
| **L4** | `apMu` (`AccountPool`) | Uncommitted mempool state; **read misses return a zero-alloc `StableAccountView` without mutating maps** (immune to PR #351/#355/#357 RSS amplification) |
| **L5** | `storeCommitMu` (`VersionedStore`), `consensusMu` (`Consensus`) | Storage batch commits & consensus election/point LRU updates |
| **L6** | `HotStateCache`, `SporkIndex`, `TimestampIndex`, `DelegationIndex`, `WalletManager` | Leaf state indexes & keystore locks |
| **L7** | `RingLogger` | Leaf lock-free MPSC ring (`4,096` slots, `64 KiB` buffer, `250 ms` flush, immediate on `ERROR`/`CRIT`) |

## Structured Concurrency & Bounded Resources

- **Zero Detached Goroutines (`common.TaskGroup`):** Every background worker runs inside a parent-owned `TaskGroup` whose `Stop()` cancels its context and blocks until all goroutines exit cleanly.
- **Immutable `ProtocolParams`:** Replaces all legacy process-wide mutable globals (`SporkAddress`, `StakeTimeUnitSec`, etc.) with a per-`Node` read-only struct shared lock-free across all subsystems — enabling multiple isolated nodes inside a single test binary.
- **Explicit Memory Bounds:**
  - `AccountPool`: max `500` uncommitted user blocks per address; `360`-momentum post-`DynamicPlasmaSpork` stalled-head TTL; lock-free reorg admission fence (`LUP-196`); `1,024`-entry `oversizedReported` LRU; zero allocation on unseen-address RPC misses (`+0.2 MiB` delta across `6,000` unseen-address RPC probes).
  - `Consensus`: `3 × 2,016`-entry sharded generic LRUs (`elections`, `periodPoints`, `epochPoints`) + `4`-entry `epochDelegations` LRU.
  - `RPC`: `256` concurrent HTTP requests, `256` concurrent WS calls globally (`WSServer.callGate`), `1,024` HTTP/WS connections, `64` calls & `256` queued replies/WS, `64` subs/WS, `4,096` global subscriptions, `25 MiB` batch response cap, `25s` per-request context deadline (`DefaultRequestTimeout`), and `<= 5s` / `64`-slot `publishRawTransaction` reorg-fence parking cap.
  - `Wallet`: `KeyStore.Zeroize()` explicitly zeroes raw entropy, BIP-39 seed, and mutable mnemonic bytes (and `KeyPair.Zeroize()` zeroes Ed25519 private keys) on `Close()` / `Stop()`, while Argon2id key derivation calls `debug.FreeOSMemory()` immediately.

## Deterministic Reverse-Topological Shutdown

`Node.Start()` initializes subsystems in forward layer order and `Node.Stop()` tears them down in exact reverse order:

```text
Start: flock → RingLogger → Pebble/Storage → Genesis/Chain → Consensus → Wallet → RPC → Pillar → Protocol/P2P
Stop:  Pillar → RPC (1s grace + handler drain) → Protocol/P2P → Consensus → Wallet → Chain/Pebble → SharedCache.Unref → RingLogger → flock
```

Canceling the RPC shutdown context, closing listeners (`1s` HTTP grace window before force-closing stalled body readers), and awaiting `rpcLifecycle.wait()` before closing Pebble DBs guarantees in-flight HTTP/WS handlers never observe closed snapshots or freed `SharedCache` handles.
