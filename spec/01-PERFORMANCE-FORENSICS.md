# 01 — Performance Forensics: `go-zenon` (`dev`) vs. `zenon-rs` & Path to 5×–10× Sync

## 1. Executive Summary

In live head-to-head Zenon Alphanet (`chainId = 1`) synchronization benchmarks from genesis (`h = 1`) past `h = 750,000+` (~87 epochs) with real-time field-by-field verification (`hash`, `previousHash`, `changesHash`, `content`, `producer`, `signature` — **0 mismatches**), the behavioral Rust port (`zenon-rs` at `64eb6a7`) sustains **~1,110–1,230 momentums/sec**, syncing **~1.86×–2.0× faster** than production `go-zenon` (`dev` branch `175f305` / `e67e01e`), which averages **~540–600 momentums/sec** and suffers periodic multi-second epoch/compaction stalls as the ledger grows past several hundred megabytes.

Crucially, `zenon-rs` achieved this **2× speedup despite being a strict 1:1 mechanical port** that deliberately preserved all of `go-zenon`'s single-threaded sync execution, per-momentum `WriteBatch` commits, per-tick full-table delegation scans, and arbitrary-precision heap integer allocations.

A forensic comparison of both codebases reveals two distinct tiers of bottlenecks in `go-zenon/dev`:

1. **Tier 1 — Storage, Wrapper, Runtime & Syscall Bottlenecks (Fixed in `zenon-rs`, yielding ~2× today)**:
   - **`syndtr/goleveldb` single-threaded compaction & missing Bloom filters**: `go-zenon` opens 5 separate LevelDB instances with **`Filter: nil` (zero Bloom filters)**, default **`8 MiB` block cache**, **`4 MiB` write buffer**, **`20`/`100` open file descriptors on macOS**, and `goleveldb`'s **single-threaded background compaction goroutine** (`tCompaction`) and **single-channel write serializer** (`writeLockC`).
   - **Coarse `ldbManager.changes` `sync.Mutex` on reads & writes**: Every snapshot acquisition, historical rollback lookup, and write acquires a single `sync.Mutex`, serializing even read-only callers onto one lock.
   - **Exponential `mergedDB` probe amplification (`2×–8×` redundant LSM lookups)**: `mergedDB.Get(key)` calls `Has(key)` before `Get(key)` across up to 3 nested `mergedDB` layers (`enableDeleteDB.Has` itself calls `Get`!), turning a single historical key lookup into up to **4–8 separate LSM/memtable probes**.
   - **Unbuffered synchronous log `write(2)` syscalls**: `log15` + `lumberjack.Logger` issues raw unbuffered `os.File.Write` syscalls under a mutex on every `INFO` log line (~15% of active sync CPU).
   - **Go heap & GC mark pressure**: `sha3.New256()` interface escape allocations on every hash, `*big.Int` heap allocations, `common.JoinBytes` slice allocations on every `subDB` / `enableDeleteDB` call, `mergedIterator` double key-cloning on every step, `simplelru` `interface{}` key boxing, and `accountPool` `MemDBManager` allocations.

2. **Tier 2 — Single-Threaded Sync & Algorithmic Bottlenecks (Present in BOTH `go-zenon` and `zenon-rs`, unlocking 5×–10× in `go-zenon-v1`)**:
   - **100% single-threaded sync verification & execution**: Both validators verify RLP/Protobuf framing, `ComputeHash()`, Ed25519 signatures, and PoW nonces **serially on a single thread** inside `chainBridge.insertMomentums` while holding `chain.AcquireInsert`.
   - **Zero parallel state prefetching**: During bulk sync, account frontiers, balances, and `FromBlockHash` send blocks are fetched from disk one key at a time on the single execution goroutine instead of issuing concurrent multi-goroutine MVCC snapshot prefetches.
   - **768 separate DB commits per 256-momentum sync batch**: Every individual momentum triggers separate synchronous writes + `RollbackPatch` disk reads across `cache`, `nom`, and `consensus`, plus a full `AccountPool` rebuild.
   - **Immortal `0x55` empty-slice tombstones**: `ldbManager` uses `fullDelete = false` (`Put([0x55]||k, [])`), meaning cancelled fusions, consumed pending mailbox entries, and expired HTLCs **never compact out of the frontier keyspace**.
   - **Full-scan consensus & spork queries**: `ComputePillarDelegations` scans every delegator and queries each delegator's ZNN balance every 300s tick; `MomentumStore.IsSporkActive` scans and ABI-unpacks all sporks on every momentum; `GetMomentumBeforeTime` binary-searches disk `MomentumProto` blobs instead of an in-memory timestamp array.

---

## 2. Why LevelDB Is a Single-Threaded Sync Bottleneck in `go-zenon`

Operators and profiling runs consistently observe `go-zenon` pegging a single core or stalling in I/O wait during synchronization even on 8–32 core NVMe machines. This behavior stems from **four compounding single-threaded serialization points** in `go-zenon`'s storage stack:

```mermaid
flowchart TD
    subgraph SyncGoroutine["Single Downloader Import Goroutine"]
        IC["chainBridge.insertChain (max 256 momentums)"]
        AI["chain.AcquireInsert (Global sync.Mutex)"]
        IM["Sequential per-momentum Verify + VM + Commit"]
    end

    subgraph LdbManagerLock["Single-Threaded Manager Serialization"]
        LM["ldbManager.changes (sync.Mutex — blocks ALL Get, Frontier, Add, Pop)"]
        RP["RollbackPatch: 1,500–3,000 serial point Gets per momentum"]
    end

    subgraph GoLevelDB["syndtr/goleveldb Internal Bottlenecks"]
        WL["writeLockC (chan struct{}, cap 1) + 4 MiB WriteBuffer"]
        MC["mCompaction: 1 goroutine flushing memtable -> L0"]
        TC["tCompaction: ONLY 1 goroutine compacting L0..Ln SSTables!"]
        NF["Filter: nil (NO Bloom Filters!) + 8 MiB BlockCache + 20/100 FDs"]
    end

    IC --> AI --> IM --> LM --> RP --> NF
    LM --> WL --> MC --> TC
    TC -. "L0 >= 12 tables: cWritePause stalls writer!" .-> WL
```

### 2.1 `syndtr/goleveldb` Architectural Limits
1. **Single Compaction Thread (`tCompaction`)**: Unlike RocksDB, CockroachDB Pebble, or Rust's `fjall 3` (which runs 1–4 concurrent compaction worker threads), `syndtr/goleveldb` spawns **exactly one** table-compaction goroutine (`db.tCompaction()`) per DB. Every SSTable merge, Snappy block compression, and CRC32 checksum calculation runs on that single goroutine. Once L0 accumulates 8–12 tables (`WriteL0SlowdownTrigger = 8`, `WriteL0PauseTrigger = 12`) during fast sync, `goleveldb` injects artificial `1ms` sleeps and then **completely halts foreground `db.Write()`** until the single `tCompaction` goroutine drains L0.
2. **Tiny `4 MiB` Memtable & Single Write Channel (`writeLockC`)**: `go-zenon` leaves `WriteBuffer` unset (`0`), defaulting to `4 MiB`. High-volume momentum patches fill `4 MiB` rapidly, stalling `Write()` whenever `mCompaction` is still flushing the previous frozen memtable into L0.
3. **Zero Bloom Filters (`Filter: nil`)**: Across all 5 LevelDB databases (`nom`, `consensus`, `cache`, `network`, `libp2p-peerstore`), `go-zenon` passes `&opt.Options{OpenFilesCacheCapacity: ...}` with **`Filter: nil`**. Every negative point lookup must binary-search SSTable index blocks and read/decompress data blocks at **every level `L0..Ln`**.
   - During `ldbManager.Add`, `RollbackPatch(prevDB, patch)` queries the prior value of every key written by the momentum. Every newly created block hash index (`0x01 || hash`), height entry (`0x02 || height`), confirmation height (`0x05 || hash`), and header index (`0x09 || hash`) is guaranteed **not to exist** in `prevDB` — triggering thousands of guaranteed-miss full-LSM scans per momentum without Bloom filters!
4. **Tiny `8 MiB` Block Cache & `20`/`100` macOS File Handle Cap**: `BlockCacheCapacity` defaults to `8 MiB`, and on `darwin` `OpenFilesCacheCapacity` is hardcoded to `100` for `nom` and **`20`** for `consensus` and `cache`. Once `nom` exceeds ~100 MiB (`> 200,000` momentums), SSTable descriptors and index blocks thrash continuously in `open(2)`/`pread(2)`/`close(2)` syscalls.
5. **Coarse `ldbManager.changes` `sync.Mutex`**: `ldbManager.Frontier()`, `Get()`, `GetPatch()`, `Add()`, and `Pop()` all lock `m.changes` (`sync.Mutex`). Concurrent RPC readers, consensus election readers, and the sync writer all serialize behind a single mutex even when taking read-only MVCC snapshots.

### 2.2 Live Profiling Confirmation from `zenon-rs` (`h = 661,667`)
When `zenon-rs` initially ported `go-zenon`'s exact `MergedDb` logic and left `fjall` at its `32 MiB` cache and `worker_threads(1)` defaults, live mainnet sync slowed from `~670 momentums/s` down to `60–180 momentums/s` once the DB passed `300 MB`, with `15–20s` stalls at every epoch boundary (`8,640` momentums). A 5-second CPU profile at `h = 661,667` proved:
- **79% of `EnableDeleteDb::get` CPU** was wasted in `MergedDb::get` calling `layer.has()` before `layer.get()` across 3 nested overlay layers (`4×` LSM probes per read).
- **76% of total active CPU** was spent in `pread(2)` + SSTable block checksums due to unpinned L2+ index/filter blocks, a `32 MiB` block cache, and `worker_threads(1)`.
- **15% of total active CPU** was spent in raw `write(2)` syscalls from unbuffered `INFO` logging.

Fixing **only** those storage/wrapper/logging items in `zenon-rs` commit `64eb6a7` (zero protocol changes) eliminated epoch stalls completely and boosted throughput to **`1,110–1,230 momentums/s` (~1.86×–2.0× faster than `go-zenon`)**.

---

## 3. Side-by-Side Subsystem Comparison Matrix

| Subsystem / Hot Path | `go-zenon` (`dev` @ `e67e01e`) | `zenon-rs` (`main` @ `64eb6a7`) | `go-zenon-v1` Clean-Room Target |
|---|---|---|---|
| **LSM Engine** | `syndtr/goleveldb` (1 compaction goroutine, 4 MiB memtable, 8 MiB cache, **no Bloom filters**, 20–200 FDs) | `fjall 3.1.13` (1–4 compaction threads, 64 MiB write buffer, 256 MiB cache, pinned L0–L3 Bloom/index) | **CockroachDB `pebble/v2`** (pure Go, 2–8 concurrent compactions, `160 MiB` node / `512 MiB` standalone sharded cache, `32 MiB × 3` `nom` & `4 MiB × 2` aux memtables in `Node` / `64 MiB × 4` standalone, cached 10-bit split-block Bloom & index blocks, `1,536` FDs across 5 DBs) |
| **Overlay `Get(key)`** | Nested `mergedDB`: `Has` before `Get` $\implies$ **$2\times\text{–}8\times$ probes** + 3 `JoinBytes` heap allocs | Single `get` per layer (`NotFound` fallthrough), still 3 `Vec<u8>` prefix allocs + slice clone | **Flat Single-Pass Arena Overlay** + `[128]byte` stack key assembly $\implies$ **1 map lookup + $\le 1$ Bloom-filtered Pebble zero-copy `Get` (0 heap allocs)** |
| **Frontier Tombstones (`0x55`)** | `Put([0x55]\|\|k, [])` (`fullDelete=false`) — dead keys **never compact away** | Same `[]` sentinel (`fullDelete=false`) | **Native `Batch.Delete([0x55]\|\|k)`** on frontier (rollback inverse still recorded cleanly in `0x77` via write-through state cache!) |
| **Sync Crypto & Decode** | 100% sequential on 1 goroutine inside `AcquireInsert` | 100% sequential on 1 thread inside `insert_lock` | **Stage-2 Parallel Worker Pool (`GOMAXPROCS`)**: concurrent RLP/Proto decode, `ComputeHash`, Ed25519 verify, PoW verify |
| **Sync State Reads** | Serial single-thread `Get`s during VM execution | Serial single-thread `Get`s during VM execution | **Stage-3 Parallel MVCC Snapshot Prefetcher**: concurrent worker pool warms account/mailbox/send state for the next 256-momentum batch |
| **Sync DB Commits** | 3 separate DB writes **per momentum** (`cache`, `nom`, `consensus`) = 768 writes / 256 batch | 3 separate `fjall` writes **per momentum** | **Coalesced Batch Group Commit**: 1 atomic batched flush per sync chunk (preserving exact per-height `0x66`/`0x77` patches & spork-halt boundaries) |
| **256-bit Numerics** | `*big.Int` heap alloc on every op/field | `num_bigint::BigInt` (`Vec<u32>` heap alloc on every non-zero value) | **Stack-allocated `Uint256` (`[4]uint64`)** + stack `Int512` wide intermediates (0 heap allocs) |
| **SHA3-256 / Keccak-256** | `sha3.New256()` interface escape $\implies$ heap sponge + `JoinBytes` slice alloc | Stack `Sha3_256` struct (0 sponge allocs; still 1 `join_bytes` in `ComputeHash`) | **Hand-rolled value-type `crypto.KeccakSponge` (`[25]uint64` + `[136]byte` state on stack)** streaming fixed `[306]byte` (`AccountBlock`) and `[160]byte`/`[176]byte` (`Momentum`) stack buffers (**0 heap allocs**) |
| **Consensus Cryptography** | Mix of stdlib + heavy 3rd-party (`go-ethereum`, `btcec/v2`, `btcutil`, `x/crypto/ripemd160`) | Pure-Rust crates (`ed25519-dalek`, `k256`, `sha3`, `ripemd`, `bech32`) | **100% Hand-Rolled Consensus Crypto (`internal/crypto`) + Go stdlib** — zero 3rd-party consensus crypto dependencies |
| **`ComputePillarDelegations`** | Full scan of all delegations + $N$ DB reads + $O(P^2)$ loop every 300s tick | Same full scan + $O(P^2)$ loop every 300s tick | **Incremental Materialized Delegation & ZNN Weight Index** updated in $O(1)$ on ZNN delta / `Delegate` / `Undelegate` / `Revoke` (with rollback log) |
| **`IsSporkActive`** | `MomentumStore` scans all sporks from DB; `CacheStore` allocates `MemDB` + iterator | Same DB scan / `CacheStore` `MemDb` + iterator | **In-Memory Height-Indexed Atomic Spork Snapshot (`atomic.Pointer[sporkSnapshot]`)** $\implies$ $O(1)$ lock-free check, 0 allocs |
| **`GetMomentumBeforeTime`** | Interpolation (`1s` step bug) + disk `MomentumProto` binary search | Same disk `MomentumProto` binary search | **Contiguous In-Memory Timestamp Ring/Slice (`[]uint64`, 8B/momentum = 118 MiB for 15M momentums)** $\implies$ $O(\log N)$ RAM binary search, 0 DB reads |
| **Logging** | Unbuffered `lumberjack` `os.File.Write` syscall on every `INFO` line | `64 KiB` `BufWriter` + `250ms` auto-flush | **Lock-free Ring-Buffered Async Writer (`64 KiB` buffer, `4,096`-slot ring, `250ms` ticker, sync flush on `ERROR`/`CRIT`)** + batch-level sync progress logs |

---

## 4. Detailed Root-Cause Forensics in `go-zenon/dev`

### 4.1 Wrapper Stack & Memory Allocation Multiplication
In `go-zenon`, `common/db` composes five interface decorators (`DB`, `db`, `enableDeleteDB`, `subDB`, `mergedDB`, `skipDeletedDb`, `disableNotFound`). Tracing a single embedded-contract storage read during `ContractReceive` verification or `ComputePillarDelegations` at a historical `HashHeight`:
1. `MomentumStore.GetAccountStore(addr)` wraps `db` in `Subset([0x03 || addr[20]])` (`subDB` #1).
2. `AccountStore.Storage()` wraps that in `Subset([0x04])` (`subDB` #2) + `DisableNotFound`.
3. Underneath sits `ldbManager.Get(id)`, which builds:
   `enableDeleteDB(mergedDB[memDB_top, skipDeletedDb(mergedDB[rawChanges, subDB_0x55(mergedDB[memDB_snap, levelDBSnapshot])])])`.
4. Calling `Storage().Get(k)` allocates 3 concatenated key slices (`JoinBytes`), calls `enableDeleteDB.Get`, which calls `mergedDB#1.Get`, which calls `Has` then `Get` on `skipDeletedDb` $\to$ `mergedDB#2` (`Has` then `Get`) $\to$ `subDB_0x55` (`JoinBytes` again!) $\to$ `mergedDB#3` (`Has` then `Get`) $\to$ `levelDBSnapshot`!
5. Even on iteration (`GetPillarsList`, `GetDelegationsList`, `GetStakeList`), `mergedIterator.step()` executes `make([]byte, len(iterator.Key()))` inside the inner loop across **every active sub-iterator on every single key step**.

### 4.2 `AccountPool` Allocation & Rebuild Churn
- **Read-Miss Manager Pollution (Fixed in `upstream/dev` PRs #351, #355, #357)**: Prior to `e67e01e`, read-only methods (`GetPatch`, `GetAccountStore`, `GetFrontierAccountStore`, `GetUncommittedAccountBlocksByAddress`) called `getAccountManager`, allocating an empty `accountManager` + `memdbManager` and inserting it into `ap.managers` on every lookup for an unseen address (+5.5 MiB RSS per 1,500 random RPC/verifier queries).
- **Remaining `getStableAccountStore` Waste (Still in `e67e01e` and `zenon-rs`)**: On every lookup miss and every `checkUncommittedBlocksCount` check, `getStableAccountStore` still instantiates `db.NewMemDBManager(ap.stable.GetStableAccountDB(address)).Frontier()`, allocating two `MemDB` skip-lists and three Go maps just to read a read-only committed account view and immediately garbage-collect it.
- **Per-Momentum Pool Rebuild During Bulk Sync**: During historical chain sync (`InsertChain`), every momentum forces its `AccountBlocks` into `AccountPool` via `ForceAddAccountBlockTransaction` (cloning blocks and replaying patches into per-account `MemDB`s), commits the momentum, and then fires `InsertMomentum` listeners where `AccountPool` rebuilds/cleans its managers map — work that is completely redundant when the local node has zero conflicting user mempool transactions for those accounts.

### 4.3 Go Escape Analysis & GC Scanning Overhead
- **`crypto.Hash` Heap Escapes**: `golang.org/x/crypto/sha3.New256()` returns `hash.Hash` (an interface). Calling `d.Write(item)` through an interface forces Go's compiler to heap-allocate the `sha3.state` struct (~208 bytes) on every hash call, and `d.Sum(nil)` allocates another 32-byte slice. Across a 100-block momentum (computing block hashes, data hashes, descendant hashes, PoW hashes, ABI selectors, and `PatchHash`), `crypto.Hash` alone triggers **600–1,000+ heap allocations per momentum**.
- **Pointer-Rich Block Cache**: `downloader.queue.blockCache` holds up to `4,096` `*nom.DetailedMomentum` structs, each pointing to slices of `*nom.AccountBlock`, each holding `*big.Int` (`[]big.Word`), `[]byte` slices, `*time.Time`, and `*types.Address`. Every Go GC cycle must traverse hundreds of thousands of live pointers in the download queue. Using flat value-oriented structs (`Uint256` `[4]uint64`, `Hash` `[32]byte`, `Address` `[20]byte`, arena-backed byte buffers) makes large caches nearly **pointer-free (`noscan`)** for the Go garbage collector.

---

## 5. Quantitative Throughput Model for `go-zenon-v1`

Measuring per-momentum work on an average populated momentum (10 user blocks + 2 embedded contract receives, ~180 KV mutations) on an 8-core Apple Silicon / modern x86_64 validator:

| Pipeline Component | `go-zenon/dev` (Serial, 1 Core) | `zenon-rs` (Serial, 1 Core + Tuned `fjall`) | `go-zenon-v1` (Pipelined Multi-Core + Pebble) |
|---|---:|---:|---:|
| RLP/Protobuf Decode + `ComputeHash` + PoW | `180 µs` | `85 µs` | **`22 µs` effective** (8-core Stage-2 worker pool) |
| Ed25519 Signature Verification (11 sigs) | `440 µs` | `290 µs` | **`45 µs` effective** (8-core Stage-2 worker pool) |
| State Reads (`AccountStore`, `Mailbox`, `Spork`, `Cache`) | `520 µs` (no Bloom, 4× `mergedDB`) | `140 µs` (`fjall` pinned cache) | **`35 µs`** (Stage-3 parallel MVCC prefetch + flat RAM cache) |
| VM Execution + `Uint256` Math + `ChangesHash` | `210 µs` (`*big.Int`, `MemDB`) | `110 µs` (`BigInt`, `BTreeMap`) | **`40 µs`** (stack `Uint256`, flat sorted arena overlay) |
| `RollbackPatch` + LSM Commit (`nom` + `cache` + `consensus`) | `410 µs` (3 writes + miss scans + log syscalls) | `195 µs` (3 buffered `fjall` writes) | **`30 µs` amortized** (write-through inverse + 256-momentum group commit) |
| **Total Effective Time / Momentum** | **~1,760 µs (~568 mom/s)** | **~820 µs (~1,220 mom/s)** | **~172 µs (~5,800 mom/s; 3,500–6,000+ mom/s target)** |

For minimal/empty momentums (which constitute a large fraction of early Zenon mainnet history), removing per-momentum synchronous DB flushes, `IsSporkActive` iterators, and unbuffered `INFO` syscalls raises `go-zenon-v1` historical sync throughput to **8,000–15,000+ momentums/sec**, syncing the entire 14.76M-momentum Alphanet chain in **under 30–45 minutes** on modern NVMe hardware while remaining 100% bit-for-bit consensus identical.
