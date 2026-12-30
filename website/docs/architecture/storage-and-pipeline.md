---
id: storage-and-pipeline
title: Pebble v2 & Sync Pipeline
description: Crash-durable Pebble v2 VersionedStore, lock-free MVCC FrontierView snapshots, pooled FlatOverlay, HotStateCache, 256-momentum BatchCommitter coalescing, and 4-stage parallel sync pipeline.
sidebar_position: 2
---

# Storage Engine & 4-Stage Parallel Sync Pipeline

`go-zenon-v1` eliminates both `go-zenon`'s single-threaded `goleveldb` storage bottleneck and single-threaded block verification via CockroachDB `pebble/v2`, a pooled zero-allocation `FlatOverlay`, and a 4-stage concurrent sync pipeline.

## Pebble v2 Storage Architecture (`internal/storage`)

| Database | Directory | Role & Durability |
|---|---|---|
| **Canonical State (`nom`)** | `<DataPath>/nom` | Versioned account/momentum state, forward & rollback patches, **`SyncWrites: true`** crash durability |
| **Chain Cache (`cache`)** | `<DataPath>/cache` | Height-versioned `BeneficiaryFusedQsr`, `ChainPlasma`, and spork lookups (`RollbackCacheSize = 100`); auto-realigned from `nom` on startup |
| **Consensus (`consensus`)** | `<DataPath>/consensus` | Election schedules and consensus points; rebuilt/caught up cleanly from `MomentumPool` |
| **P2P Peerstores** | `<DataPath>/network/*` | DevP2P node table and libp2p peerstore |

### Key Design Properties

- **Multi-Threaded LSM Compactions & Bloom Filters:** All levels `L0..L6` use 10-bit split-block Bloom filters cached inside a shared sharded Pebble block cache (`SharedCache`, `160 MiB` node default across all 5 Pebble DBs / `512 MiB` standalone storage default, configurable via `SharedCacheBytes`), eliminating `goleveldb`'s unindexed lookup misses.
- **Lock-Free MVCC Readers + 2-Phase QSBR:** `VersionedStore` publishes an immutable `atomic.Pointer[FrontierView]` wrapping refcounted `*pebble.Snapshot` handles. Readers never take a write lock and release snapshots cleanly via an idle-debounced closer goroutine.
- **Zero-Alloc `FlatOverlay`:** Block execution and coalesced sync batches mutate a pooled contiguous `[]byte` arena with an `[]UndoEntry` checkpoint stack so failed VM calls roll back in nanoseconds without heap churn.
- **Sharded `HotStateCache`:** 256-shard `RWMutex` + lock-free MRU fast-slot cache (`32 MiB` node default / `128 MiB` standalone storage default, configurable via `HotCacheBytes`) accelerates hot `nom` frontier reads, rewinding deterministically on `Pop()` / reorgs.
- **`ChangesHash` Parity (`goleveldb.Batch.Dump()`):** Forward patches hash keys and values using the exact legacy LevelDB batch-dump serialization format so every momentum's `ChangesHash` matches `go-zenon` and `zenon-rs` byte-for-byte.
- **Verified `SIGKILL` Crash Durability:** Pebble v2's `record.LogWriter` buffers partial WAL records in a 32 KiB user-space block when `NoSync` is used. Setting **`nomOpts.SyncWrites = true`** on `nom` flushes and fsyncs every single canonical momentum commit (1 fsync per 10s at tip; 1 fsync per coalesced batch during bulk sync), verified by `TestNodeNomStoreCrashDurabilityUnderSIGKILL`.

## 4-Stage Concurrent Sync Pipeline (`internal/protocol/pipeline`)

```mermaid
flowchart LR
    S1["Stage 1 · Fetch\n4×512 header window\n4096 / 64 MiB blockCache"]
    S2["Stage 2 · Pre-Verify\nNumCPU workers\nEd25519 · PoW · Hashes"]
    S3["Stage 3 · Prefetch\n8 concurrent snapshot readers\nBatch Read-Ahead Cache"]
    S4["Stage 4 · Coalesced Commit\nSingle writer (L1)\n256-momentum BatchCommitter"]

    S1 --> S2 --> S3 --> S4
```

1. **Stage 1 (Fetch):** Maintains a bounded `4 × 512` header window (`8,192` lookahead cap) and `4,096`-entry / `64 MiB` block cache with peer quarantine on bad headers, malformed protobufs, or side-chain failures.
2. **Stage 2 (Parallel Pre-Verification):** `NumCPU` worker goroutines verify momentum & account-block hashes, Ed25519 signatures, and PoW nonces in parallel before touching canonical state, attaching snapshot-bound `PreverifiedMomentum` records and bounding `ContractReceive` descendant traversal to at most `64` depth-1 `ContractSend` leaves per root (`LUP-61`).
3. **Stage 3 (Concurrent State Prefetch):** 8 snapshot reader workers pre-warm required account and embedded-contract keys into Pebble's block cache and an immutable batch-scoped `ReadAheadCache` (never mutating `HotStateCache` outside `L1`).
4. **Stage 4 (Coalesced Group Commit):** Acquires `chainInsertMu` (`L1`), executes VM state transitions in a single pooled `FlatOverlay`, updates `SporkIndex`/`TimestampIndex`/`DelegationIndex`/`ChainCache`, and commits up to **256 momentums in one atomic, fsynced Pebble batch**.
