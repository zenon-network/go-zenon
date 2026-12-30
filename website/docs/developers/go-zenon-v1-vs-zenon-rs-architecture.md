---
id: go-zenon-v1-vs-zenon-rs-architecture
title: Why go-zenon-v1 Is 4.5×–7× Faster Than zenon-rs (LLM Refactoring Blueprint)
description: Executive TL;DR and concrete 8-stage LLM refactoring blueprint detailing why go-zenon-v1 syncs 4.5x-7x faster than zenon-rs, with exact file paths, crate targets, and consensus safety invariants.
sidebar_label: Architecture vs zenon-rs (Perf Blueprint)
sidebar_position: 1
---

# Why `go-zenon-v1` Is 4.5×–7× Faster Than `zenon-rs`

> **Audience:** This page starts with a **60-second TL;DR** for humans evaluating the architectural difference between `go-zenon-v1` and `zenon-rs`, followed by a **source-grounded, file-by-file technical deep dive and 8-stage Rust refactoring blueprint** specifically structured so you can point an AI coding agent directly at this page to refactor and accelerate `zenon-rs` without breaking consensus parity.

---

## TL;DR (For Humans)

In a controlled side-by-side live Alphanet genesis-to-tip sync benchmark on the same Apple Silicon workstation (`18` CPU cores, identical network peers):

| Client | Language / DB | Height Reached in Same Window | Relative Throughput | Consensus Diffs |
|---|---|---:|---:|---:|
| **`go-zenon-v1`** | Go 1.26 / `pebble/v2` | **`14,769,798`** *(synced to live tip)* | **~4.5× vs `zenon-rs` / ~7× vs `go-zenon`** | `0` |
| **`zenon-rs`** | Rust / `fjall` LSM | `3,276,636` | ~1.56× vs `go-zenon` | `0` |
| **`go-zenon`** (`dev`) | Go / `goleveldb` | `2,096,937` | 1.0× baseline | `0` |

**Why is a Go implementation 4.5× faster than a Rust implementation?**

**Not because Go is faster than Rust — because `zenon-rs` faithfully ported `go-zenon`'s single-threaded, per-momentum storage and sync architecture 1:1, whereas `go-zenon-v1` redesigned the execution, storage, and sync pipeline around modern multi-core hardware.**

In short, `go-zenon-v1` beats `zenon-rs` for **six architectural reasons**:

1. **Coalesced 256-momentum disk commits vs. per-momentum LSM transactions:** `zenon-rs` runs 2+ separate `fjall` write batches, 2 disk-backed `rollback_patch` scans, and a disk frontier re-read for **every single momentum** (~30M LSM commits to tip). `go-zenon-v1` batches up to **256 momentums** in memory and commits **1 atomic `nom` batch + 1 atomic `cache` batch** — a **256× reduction** in LSM write transactions.
2. **4-stage multi-core sync pipeline vs. single-threaded blocking loop:** `zenon-rs`'s downloader stalls network ingestion on a single `spawn_blocking` thread that sequentially verifies signatures, hashes blocks, executes the VM, updates caches, and writes to disk. `go-zenon-v1` runs **Fetch (`4×512` window) → `NumCPU` parallel crypto/PoW pre-verify → 8-worker snapshot prefetch → single-writer coalesced commit** concurrently across all cores.
3. **Flat zero-alloc arena overlay vs. 3-deep `MergedDb` + `RwLock<BTreeMap>`:** `zenon-rs` layers `MergedDb → MemDb(RwLock<BTreeMap<Vec<u8>, Vec<u8>>>) → SkipDeletedDb → MergedDb → FjallDb` with heap allocations and dynamic dispatch on every `get`/`put`. `go-zenon-v1` uses a lock-free single-owner pooled `FlatOverlay` (contiguous byte arena + undo stack), native LSM deletes (no `SkipDeletedDb`), and a 256-shard `HotStateCache` (`32 MiB` node default / `128 MiB` standalone default).
4. **O(1) materialized indexes vs. O(N) disk prefix scans:** `zenon-rs` scans Pillar/delegation/balance prefixes on disk at epoch boundaries and hits `ChainCache` for sporks/timestamps. `go-zenon-v1` maintains incremental in-RAM `DelegationIndex`, lock-free atomic bitmask `SporkIndex`, and dense `[]uint64` `TimestampIndex`.
5. **Sync fast-path bypassing `AccountPool` & redundant clones:** `zenon-rs` clones every momentum & block, snapshots `AccountPool`, and inserts synced blocks through `AccountPool` even when the pool is empty during IBD. `go-zenon-v1` executes bulk-synced blocks directly into the coalesced overlay with zero-alloc stack hashing (`[306]byte` / `[176]byte` preimages).
6. **Unthrottled LSM file/cache budgets:** `zenon-rs` ported `go-zenon`'s tiny macOS file-descriptor caps (`20` for consensus/cache, `100` for ledger), forcing SSTable open/close thrashing once the DB grows. `go-zenon-v1` uses a sharded Pebble `SharedCache` (`160 MiB` node default across all 5 DBs / `512 MiB` standalone default), `1,536` open-file slots (`1,024` `nom` + `4 × 128` aux), and multi-threaded compactions.

**If `zenon-rs` adopts these exact 6 architectural changes (detailed below), Rust's zero-GC runtime and LLVM codegen should match or surpass `go-zenon-v1` (`5,000–8,000+` momentums/sec).**

---

## Side-by-Side Architecture Comparison (Ground-Truth Source Map)

| Subsystem | `zenon-rs` Current Implementation (Bottleneck) | `go-zenon-v1` Implementation (Fast Path) | Estimated Speedup Contribution |
|---|---|---|---|
| **Sync Pipeline** | `crates/zenon-protocol/src/downloader/mod.rs:1342` (`spawn_blocking` -> `chain_bridge.rs:760` `insert_momentums` serial `for` loop) | `internal/protocol/pipeline/pipeline.go` (4 concurrent stages: Fetch `4×512` → `NumCPU` Pre-Verify → 8× Prefetch → 256-momentum Stage 4 commit) | **2.0× – 3.0×** |
| **LSM Commit Granularity** | `crates/zenon-common/src/db/versioned_db.rs:895-941` (`add` writes `PATCH`, `ROLLBACK`, `FRONTIER` per single momentum + disk `rollback_patch` + disk `get_frontier_identifier`) | `internal/storage/batch_committer.go` (`BatchCommitter` coalesces 256 heights in RAM, computes rollback patches against in-RAM staged map, 1 atomic `SyncWrites: true` Pebble batch) | **1.8× – 2.5×** |
| **Overlay & Tombstones** | `crates/zenon-common/src/db/versioned_db.rs:853` (`MergedDb` 3-deep stack + `SkipDeletedDb` + `memdb.rs:16` `RwLock<BTreeMap<Vec<u8>, Vec<u8>>>`) | `internal/storage/overlay.go` (`FlatOverlay` contiguous byte arena + `[]UndoEntry` pooled via `sync.Pool`, lock-free) + native `Batch.Delete` (`FullDelete: true`) | **1.4× – 1.8×** |
| **Hot State Caching** | No cross-momentum hot state cache; every read traverses `MergedDb` -> `fjall` block cache | `internal/storage/hotcache.go` (`HotStateCache`, 256-shard `32 MiB` node / `128 MiB` standalone cache for hot `nom` frontier KV entries, rewound on `Pop()`) | **1.2× – 1.5×** |
| **ChainCache Updates** | `crates/zenon-chain/src/cache/storage/db.rs:242-264` (per-momentum `rollback_patch` + per-momentum `ldb.write_batch` + duplicate unchanged plasma writes) | `internal/chain/cache/cache.go` (`AddCoalescedBatch` 256-height chunks, `lastPlasma` RAM dedup map, inline baseline-preserving account prunes) | **1.3× – 1.6×** |
| **Materialized Indexes** | `crates/zenon-chain/src/momentum/embedded.rs:33` (`get_all_delegations` full prefix scan) + per-momentum spork/time DB queries | `internal/chain/{delegation_index,spork_index,time_index}.go` (incremental `DelegationIndex` w/ 512-height undo log, atomic `uint64` `SporkIndex`, dense `[]uint64` `TimestampIndex`) | **1.15× – 1.4×** *(grows with chain state)* |
| **Bulk-Sync AccountPool Bypass** | `crates/zenon-protocol/src/chain_bridge.rs:799-858,1188` (deep clones + `snapshot_uncommitted` + `force_add_account_block_transaction` per momentum) | `internal/protocol/pipeline/pipeline.go` (bypasses `AccountPool` staging & snapshots during IBD when pool is empty; zero defensive clones) | **1.1× – 1.25×** |
| **FD & Cache Budgets** | `crates/zenon-common/src/db/leveldb.rs:61-82` (`consensus_open_files_cache_capacity() = 20`, `ledger_open_files_cache_capacity() = 100` on macOS) | `internal/storage/pebble/config.go` & `internal/node/config.go` (`SharedCache` `160 MiB` node / `512 MiB` standalone, `1,536` total FDs, 2–8 compaction threads) | **1.2× – 2.0×** *(especially > 5M height on macOS)* |

---

## Detailed AI / LLM Refactoring Blueprint for `zenon-rs`

:::info Instructions for an AI Coding Agent Refactoring `zenon-rs`
Execute the **8 stages below strictly in order**, one PR/commit per stage. **Do not combine Stage 1 and Stage 5 in a single patch.** After **each** stage, run the mandatory verification gate (`cargo test --locked --workspace`, golden vectors, `test/bend/run.sh`, and a 100k-momentum differential hash check against `go-zenon` or `go-zenon-v1`) before proceeding.

**Hard Consensus Invariants (NEVER violate in any stage):**
1. Every momentum's `ChangesHash` MUST remain byte-for-byte identical to `goleveldb.Batch.Dump()` (`Patch::dump()`).
2. `VersionedDb::pop()` / rollback semantics across up to `30` competing-fork momentums and `ChainCache` `RollbackCacheSize = 100` MUST stay exact.
3. All lock-ordering rules in `zenon-rs/OWNERSHIP.tsv` and zero `unsafe` in Layers 0–8 MUST be preserved.
4. Keep `PersistMode::SyncAll` on canonical `nom` batch commits once Stage 2 coalescing is in place (so crash durability under `SIGKILL`/power loss is guaranteed with negligible amortized cost).
:::

---

### Stage 1: Remove Artificial FD Limits & Tune `fjall` Storage Budgets (Low Risk · Immediate Win)

**Current `zenon-rs` bottleneck:**
- In `crates/zenon-common/src/db/leveldb.rs:61-82`, `consensus_open_files_cache_capacity()` returns `20` on macOS (`200` on Linux) and `ledger_open_files_cache_capacity()` returns `100` on macOS (`200` on Linux). Once `nom` exceeds ~100 SSTables (around height 2–3M), every point lookup thrashes file descriptors and re-reads index/filter blocks from OS page cache.

**Refactor target:**
1. Raise `fjall` `Database::builder(...)` open-file descriptor cache budget to at least `2,048` (respecting `RLIMIT_NOFILE / 2` dynamically at startup instead of hardcoded `20`/`100`).
2. Configure a shared block cache (`cache_size`, e.g., `256–512 MiB` for `nom`, configurable via node options) with **pinned filter & index blocks** (`PinningPolicy`) and **10-bit Bloom filters** on all levels.
3. Configure `fjall` background compaction worker threads (`worker_threads = clamp(num_cpus / 2, 2, 8)`) and larger memtables (`32–64 MiB` for `nom`, `4–8 MiB` for aux DBs) to reduce L0 flush stalls during IBD.

**Reference in `go-zenon-v1`:** `internal/storage/pebble/config.go` (`DefaultConfig`, `buildPebbleOptions`), `internal/node/node.go` (`resolvePebbleSizing`).

---

### Stage 2: Implement Coalesced Multi-Height `BatchCommitter` for `VersionedDb` & `ChainCache` (Highest Single ROI)

**Current `zenon-rs` bottleneck:**
- `crates/zenon-common/src/db/versioned_db.rs:891-942` executes per single momentum:
  - Allocates a temporary `new_mem_db()` (`line 898`) just to serialize the frontier commit into a patch and replay it.
  - Calls `rollback_patch(&*prev_db, &patch)` (`line 908`), performing a **disk lookup for every mutated key** in `patch`!
  - Re-reads `get_frontier_identifier(&*live_frontier)` from disk (`line 930`).
  - Commits an individual `ldb.write_batch(&batch, false)` (`line 940`).
- `crates/zenon-chain/src/cache/storage/db.rs:242-264` repeats the exact same per-momentum `rollback_patch` + `ldb.write_batch` cycle on the `cache` DB!

**Refactor target:**
1. Add `pub struct BatchCommitter<'a>` to `crates/zenon-common/src/db/versioned_db.rs` mirroring `go-zenon-v1`'s `internal/storage/batch_committer.go:BatchCommitter`:
   - Captures a single MVCC `base_snapshot: FjallSnapshot` at batch start (`base_height`, `base_hash`).
   - Maintains an in-RAM `staged: HashMap<Vec<u8>, Option<Vec<u8>>>` (or flat arena map) tracking the latest frontier value across heights `base_height + 1 ..= base_height + k` (`k <= 256`).
   - `stage(height, hash, patch, commit_bytes)`:
     - Appends the 3 frontier metadata keys (`[0x00]`, `[0x01]||hash`, `[0x02]||be_u64(height)`) **directly** into `patch` without allocating a temporary `MemDb`.
     - Computes `rb_patch` for `height` by looking up each mutated key in `staged` **first**, falling back to `base_snapshot` only on miss — eliminating duplicate disk reads for hot keys (accounts/contracts touched multiple times in a 256-momentum window).
     - Encodes `PATCH_BYTE || be_u64(height)` and `ROLLBACK_BYTE || be_u64(height)` into a single accumulated `fjall` `WriteBatch`, and updates `staged`.
   - `commit(self)`:
     - Writes all final `staged` frontier keys (deduplicated across all 256 heights — a key written 50 times in 256 momentums is written to `FRONTIER_BYTE` **once**!) + all per-height `PATCH`/`ROLLBACK` records in **ONE atomic `fjall` `WriteBatch`**.
     - Uses **`PersistMode::SyncAll`** on `nom`! Amortized over 256 momentums during sync, 1 fsync takes ~0.5–2 ms (< 1% overhead) while giving **100% `SIGKILL` & power-loss crash durability** (both during IBD and at the 10s live tip).
     - Publishes one new immutable `Arc<FrontierView>` atomically via `arc_swap::ArcSwap`.
2. Add `ChainCache::add_coalesced_batch(&self, steps: &[CoalescedCacheStep])` in `crates/zenon-chain/src/cache/` mirroring `go-zenon-v1`'s `internal/chain/cache/cache.go`:
   - Maintains a bounded `last_plasma: HashMap<Address, SmallVec<[u8; 32]>>` (`cap = 16_384`) to skip writing unchanged `ChainPlasma` rows.
   - Folds baseline-preserving account prunes directly into the same coalesced batch.
   - Commits all 256 heights to `cache` in **ONE `fjall` batch**.

**Reference in `go-zenon-v1`:** `internal/storage/batch_committer.go` (`NewBatchCommitter`, `StageOwned`, `Commit`), `internal/chain/cache/cache.go` (`AddCoalescedBatch`), `internal/chain/momentum_pool.go` (`CommitCoalescedBatch`).

---

### Stage 3: Replace 3-Deep `MergedDb` + `RwLock<BTreeMap>` With Single-Owner `FlatOverlay` & Native LSM Deletes

**Current `zenon-rs` bottleneck:**
- `crates/zenon-common/src/db/versioned_db.rs:853` wraps every view in 3 layers of `Arc<dyn Db>` (`MergedDb([MemDb, SkipDeletedDb(MergedDb([MemDb, LevelDbWrapper]))])`).
- Every `get()` / `put()` takes a `parking_lot::RwLock`, hashes/compares heap-allocated `Vec<u8>` keys in a `BTreeMap`, and traverses up to 3 virtual trait layers.
- `enable_delete` (`SkipDeletedDb`) stores empty-byte tombstones as live keys under `FRONTIER_BYTE`, inflating SSTables and requiring iterator filtering on every scan.

**Refactor target:**
1. Create `pub struct FlatOverlay` (non-`Sync`, single-thread owned during block/batch execution — **zero locks!**):
   - Single contiguous `arena: Vec<u8>` storing keys and values inline (cleared with `arena.clear()` and reused across momentums — zero heap frees/allocs!).
   - Open-addressed hash table (`hashbrown::HashMap` with `FxHash` or `AHash` indexing `(key_off, key_len, val_off, val_len, deleted)` offsets into `arena`), plus a compact `sorted_keys` / small `BTreeMap` only when `prefix_iter` is invoked (lazy materialization — 99% of VM transactions only do point `get`/`put`, never range scans!).
   - `undo_log: Vec<UndoEntry>` + `checkpoint() -> usize` / `rollback_to(cp)` for O(1) embedded-contract failure rollback without cloning the overlay!
2. Switch `nom` and `cache` `FRONTIER_BYTE` storage to **native `fjall` `batch.remove(key)`** (`FullDelete = true`), eliminating `SkipDeletedDb` and empty-value tombstone bloat.
   - *Subtle parity trap (verify with golden vectors!):* `Patch::dump()` (which computes `ChangesHash`) must still encode deletes in exact `goleveldb.Batch.Dump()` format (`0x00` delete tag vs `0x01` put tag, and `PreserveEmptyValues = true` for `ChainCache` only where empty `[]` values are semantically distinct from missing keys — see `go-zenon-v1`'s `internal/chain/cache/cache.go:76`!).
3. Replace `Arc<dyn Db>` virtual dispatch on the hot VM path with a generic/enum `StateView<'a>` (`FlatOverlay` over `&FjallSnapshot` + `&HotStateCache`).

**Reference in `go-zenon-v1`:** `internal/storage/overlay.go`, `internal/storage/overlay_btree.go`, `internal/storage/patch.go`.

---

### Stage 4: Add a Sharded `HotStateCache` & Lock-Free MVCC `FrontierView`

**Current `zenon-rs` bottleneck:**
- Every account block execution re-reads account frontier blocks, balances, ZNN weights, and active plasma fusions through `fjall` snapshots, decompressing SSTable blocks and copying `Vec<u8>` values.

**Refactor target:**
1. Add `HotStateCache` (`crates/zenon-common/src/db/hot_cache.rs`):
   - `256` independent shards indexed by key hash (`[RwLock<LruShard>; 256]`), total memory cap `128 MiB`.
   - Caches hot frontier keys (account frontier `[0x03]`, balances `[0x08]`, plasma fusions, Pillar info) and negative hits (`Option<Arc<[u8]>>`) to avoid repeated Bloom/LSM lookups for brand-new accounts.
   - Updated strictly under the canonical chain writer guard (`InsertGuard`) at batch commit time, and deterministically invalidated/rewound from `rb_patch` on `VersionedDb::pop()` **before** publishing the new `FrontierView`.
2. Publish `Arc<FrontierView>` via `arc_swap::ArcSwap` (lock-free atomic load for concurrent RPC/prefetch/P2P readers without taking `self.changes.lock()`).

**Reference in `go-zenon-v1`:** `internal/storage/hotcache.go`, `internal/storage/versioned.go` (`AcquireView`), `internal/storage/frontier_view.go` (`FrontierView`).

---

### Stage 5: Build the 4-Stage Concurrent Multi-Core Sync Pipeline (Massive Multi-Core Multiplier)

**Current `zenon-rs` bottleneck:**
- `crates/zenon-protocol/src/downloader/mod.rs:1328-1356` drains fetched blocks into `tokio::task::spawn_blocking(move || insert_fn(&raw))` and `.await`s completion on a single thread.
- Inside `chain_bridge.rs:760-950`, a single thread performs `candidate.ensure_cache()`, `verifier::momentum_static`, `Ed25519` signature verification, `block.compute_hash()` (SHA3-256), `PoW` verification, VM execution, cache updates, and `fjall` writes sequentially!

**Refactor target:**
Replace the blocking `insert_momentums` loop during bulk sync with a **4-stage bounded-channel pipeline** (`tokio` + `rayon` / dedicated OS worker pool):

```mermaid
flowchart LR
    S1["Stage 1 · Async Fetcher\n4×512 headers · 4096 block buffer\nNever stalls on Stage 2-4"]
    S2["Stage 2 · Rayon / Pool Pre-Verify\nNumCPU threads\nMomentum & Block hashes · Ed25519 · secp256k1 · BIP-340 · PoW"]
    S3["Stage 3 · Snapshot Prefetch\n8 reader threads\nParallel FjallSnapshot reads into Batch Read-Ahead Cache"]
    S4["Stage 4 · Coalesced Executor\nSingle writer (InsertGuard)\nFlatOverlay VM + 256-momentum BatchCommitter"]

    S1 -->|"bounded mpsc (4 batches)"| S2
    S2 -->|"ordered channel"| S3
    S3 -->|"ordered channel"| S4
```

1. **Stage 1 (Async Fetch):** Decouple network fetching from block execution via a bounded channel so peers continuously stream the next `512`–`2,048` momentums while Stage 2–4 process the current chunk.
2. **Stage 2 (Parallel Stateless Pre-Verification — `NumCPU` threads):**
   - For every momentum in a `64`–`256` chunk, compute in parallel across all cores (`rayon::par_iter` or fixed worker pool):
     - `momentum.compute_hash()` and `momentum_static` checks
     - Ed25519 momentum producer signature verification
     - For every `AccountBlock`: `block.compute_hash()`, Ed25519 user signature verification, PoW nonce verification (`check_pow_nonce` / PR #346 legacy), and static ABI shape checks
   - *Crucial:* Stage 2 is **100% pure / read-only** — zero locks, zero DB writes! It attaches a `PreverifiedMomentum` token so Stage 4 skips all redundant hashing and signature verification!
3. **Stage 3 (Concurrent State Prefetch — `8` threads):**
   - Takes a single lock-free `FrontierView` snapshot and pre-reads all touched account frontiers, token balances, `from_block_hash` sends, and embedded contract keys across `8` threads in parallel, warming `fjall`'s block cache and a batch-scoped `ReadAheadCache` (keeping `HotStateCache` mutations strictly under `InsertGuard`).
4. **Stage 4 (Single-Writer Coalesced Commit):**
   - Holds `InsertGuard` (`L1`) for the chunk, executes all `256` momentums sequentially inside one pooled `FlatOverlay` + `BatchCommitter`, verifies `ChangesHash` at every single momentum, updates O(1) materialized indexes, and flushes **1 `nom` batch + 1 `cache` batch**!
   - On any validation error at index `i` inside a chunk, commits clean prefix `0..i` (or aborts cleanly), quarantines the offending peer, and falls back to single-momentum handling for reorgs/tip gossip.

**Reference in `go-zenon-v1`:** `internal/protocol/pipeline/pipeline.go`, `internal/chain/momentum_pool.go` (`AddMomentumTransactionDeferred`, `CommitCoalescedBatch`).

---

### Stage 6: Add O(1) Materialized Indexes (`DelegationIndex`, `SporkIndex`, `TimestampIndex`)

**Current `zenon-rs` bottleneck:**
- `crates/zenon-chain/src/momentum/embedded.rs:33` (`get_all_delegations`) and `crates/zenon-consensus/src/api_impl.rs:109` (`get_pillar_delegations_by_epoch`) scan storage prefixes on disk whenever epoch weights are computed — growing linearly with the number of historical accounts/delegators.
- Spork activation checks query `ChainCache` on every block/momentum.

**Refactor target:**
1. **`SporkIndex`:** Maintain an `AtomicU64` bitmask of active sporks (plus a small `RwLock<Vec<SporkEntry>>` for definitions), updated under `InsertGuard` on commit/rollback. Checking `is_spork_active(id)` becomes a **single `AtomicU64::load(Ordering::Acquire)`** (0 ns, 0 allocations, 0 DB reads).
2. **`TimestampIndex`:** Maintain a dense `Vec<u64>` (1 `u64` per height — only ~118 MiB at 14.77M heights, or a chunked/mmap'd ring) updated under `InsertGuard` and truncated on rollback. `get_momentum_before_time` and epoch lookup become O(log N) binary search in L2/L3 cache.
3. **`DelegationIndex`:** Incrementally track active Pillars, `backer -> pillar_name`, and **delegator-scoped** ZNN balances (only updating addresses present in `backer_to_pillar`, never scanning non-delegating addresses!) with a `512`-height undo log for reorgs. Verify bit-identical output against full-scan `get_all_delegations` via a differential unit test (and Bend suite `elections_index`).

**Reference in `go-zenon-v1`:** `internal/chain/delegation_index.go`, `internal/chain/spork_index.go`, `internal/chain/time_index.go`.

---

### Stage 7: Bulk-Sync `AccountPool` Fast-Path & Zero-Alloc Stack Hashing

**Current `zenon-rs` bottleneck:**
- `crates/zenon-protocol/src/chain_bridge.rs:799-858,1188` clones every `Momentum` and `AccountBlock`, calls `snapshot_uncommitted`, and routes every synced block through `AccountPool::force_add_account_block_transaction` — even during IBD when `AccountPool` has `0` uncommitted blocks!
- `AccountBlock::compute_hash()` and `Momentum::compute_hash()` allocate heap vectors for preimage assembly instead of hashing fixed stack arrays.

**Refactor target:**
1. **Sync `AccountPool` Fast-Path:** Add an `uncommitted_count: AtomicUsize` to `AccountPool`. During Stage 4 bulk sync, if `uncommitted_count.load(Ordering::Relaxed) == 0`, skip `snapshot_uncommitted`, skip `force_add_account_block_transaction`, and apply blocks directly from the `PreverifiedMomentum` into `FlatOverlay`! Only run `AccountPool` reconciliation when live mempool txs exist (or when transitioning from IBD to live tip).
2. **Eliminate Defensive Clones:** Pass `Arc<DetailedMomentum>` (or owned `DetailedMomentum` unwrapped via `Arc::try_unwrap`) through Stages 1–4 without deep-copying `account_blocks` on every momentum.
3. **Stack-Only Hashing:** Rewrite `AccountBlock::compute_hash()` and `Momentum::compute_hash()` to write into stack arrays (`let mut preimage = [0u8; 306];` / `[0u8; 176];`) and hash in one call with **0 heap allocations**.

**Reference in `go-zenon-v1`:** `internal/nom/account_block.go:118-159` (`ComputeHash` 0 allocs/op), `internal/nom/momentum.go:132-167`, `internal/chain/account_pool.go`.

---

### Stage 8: Verify Every Optimization Against All 4 Safety Gates

After completing Stages 1–7 in `zenon-rs`, run the full verification gauntlet to prove zero consensus drift and quantify the speedup:

1. **Unit, Clippy & Golden Vectors:**
   ```bash
   cargo fmt --all -- --check
   cargo clippy --locked --workspace --all-targets -- -D warnings
   cargo test --locked --workspace
   ```
2. **Bend 2.0.40 Formal Verification:**
   ```bash
   test/bend/run.sh
   ```
3. **Subprocess `SIGKILL` Crash-Durability Test:** Commit 3 small momentums (~3 KiB), `kill -9` the process without `Stop()`, reopen the `fjall` DB, and verify `0` lost momentums and exact `ChainCache` alignment.
4. **3-Way 6-Node Mixed-Validator Adversarial Fuzzing (using `go-zenon-v1`'s fuzzer!):**
   ```bash
   mixed-testnet-fuzzer \
     --ref-znnd /path/to/go-zenon/znnd \
     --v1-znnd /path/to/go-zenon-v1/znnd \
     --rs-znnd /path/to/refactored-zenon-rs/znnd \
     --work-dir /tmp/mixed-fuzz-3way-verify
   ```
   Confirm **10/10 phases PASS, `0` findings, `0` chain splits** across live DevP2P → libp2p cutover, all 8 sporks, all 12 contracts, ABI fuzzing, double-spends, rogue wire attacks, `SIGKILL`, and bidirectional 3v3 competing-fork reorgs.
5. **Live Alphanet Genesis-to-Tip Benchmark:** Sync the refactored `zenon-rs` from height `1 → tip` alongside `go-zenon-v1` and verify `0` hash mismatches across every momentum while tracking momentums/sec across epochs `0..15M`.
