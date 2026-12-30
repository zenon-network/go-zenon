# 02 — Ground-Up Architecture, Multi-Threaded Sync, Hand-Rolled Crypto & Consensus Upgrade Seam

## 1. Architectural Design Principles

`go-zenon-v1` is a clean-room, ground-up re-architecture of the Zenon Network of Momentum validator in modern Go (`go 1.26+`), designed around seven non-negotiable engineering invariants:

1. **100% Clean-Room Implementation**: Written strictly from the formal mathematical, wire, storage, and behavioral specifications in this repository—never copying or translating code from `go-zenon` or `zenon-rs`.
2. **100% Wire, Storage-Hash & Consensus Compatibility**: Produces bit-identical Protobuf, RLP, Zenon ABI, `Patch.Dump()` (`ChangesHash`), JSON-RPC/WebSocket responses, wallet keyfiles, and consensus schedules across all historical mainnet height gates (`10,109,240`, `14,567,887`) and all 8 implemented sporks.
3. **Strictly Acyclic Package DAG (`L0`–`L9`)**: Enforced mechanically in CI over both production and `_test.go` import graphs. Zero circular dependencies, zero upward error-type imports.
4. **Zero Mutable Process-Global State**: Every configurable or spork-dependent constant (`SporkAddress`, `ImplementedSporks`, Genesis timestamp, consensus parameters, mock clock, enforcement heights) lives inside an immutable `*params.ProtocolParams` passed explicitly on construction, making parallel tests (`t.Parallel()`) 100% deterministic and data-race free.
5. **Hand-Rolled Consensus-Critical Cryptography & Codecs**: All cryptographic primitives and binary codecs whose edge-case behavior affects consensus (`SHA3-256`, `Keccak-256`, `RIPEMD-160`, `Ed25519`/ZIP-215 point validation, `secp256k1` decompression/recovery/scalar-mult, `BIP-340 Schnorr`, `Bech32`/`Bech32m`, `SLIP-0010`, `GoRandV1` 607-tap PRNG, `PoW`, `Zenon ABI`, `Zenon RLP`, `Zenon Protobuf`) are implemented in self-contained, dependency-free internal packages (`internal/crypto`, `internal/codec`) built solely on Go's standard library.
6. **Multi-Threaded Storage & 4-Stage Pipelined Sync**: Eliminates `goleveldb`'s single-threaded compaction/write ceiling and `go-zenon`'s single-threaded sync bottleneck via **CockroachDB `pebble/v2`**, parallel worker-pool stateless pre-verification, parallel MVCC snapshot state prefetching, a flat zero-allocation staging overlay, and coalesced batch group commits.
7. **Pluggable Consensus Upgrade Seam (Narwhal & Tusk Ready)**: Cleanly decouples mempool block dissemination, total ordering, finality rules, and producer metrics behind explicit engine interfaces (`ConsensusEngine`, `MempoolDisseminator`, `OrderingFinalizer`, `P2pSubprotocol`) so a DAG-based mempool + BFT consensus upgrade (such as **Narwhal & Tusk**, Bullshark, or Mysticeti) activates seamlessly at a future spork height—mirroring `Libp2pSpork`'s live P2P cutover—without rewriting the VM, embedded contracts, storage layer, or RPC surface.

---

## 2. Strictly Acyclic Go Package Topology (`L0`–`L9`)

In legacy `go-zenon`, `common/errors.go` imported `rpc/server`, `vm` and `chain` formed near-cycles broken only by scattering subpackages (`vm/constants`, `vm/abi`, `vm/embedded/definition`), and unit tests in `verifier` and `protocol` imported top-level `zenon/mock` and `rpc/api`.

`go-zenon-v1` enforces a strict 10-layer topological DAG (`module github.com/zenon-network/go-zenon-v1`):

```text
Layer 0:  internal/common        (Uint256, errors/CodedError, clock, taskgroup, ring-buffered logger, ProtocolParams)
          internal/crypto        (Hand-rolled consensus crypto + stdlib wrappers; depends ONLY on Go stdlib!)
Layer 1:  internal/types         (Hash, Address, ZTS, HashHeight, AccountHeader, SporkId; depends on L0)
          internal/storage       (Pebble v2 engine, FlatOverlay, Patch/ChangesHash codec, VersionedStore; depends on L0, types)
Layer 2:  internal/codec         (Iterative Protobuf, iterative RLP, Zenon ABI, case-folding JSON; depends on L0, types)
          internal/nom           (AccountBlock, Momentum, DetailedMomentum, ComputeHash; depends on L0, types, codec)
          internal/wallet        (Argon2id + AES-256-GCM KeyFile/Manager over L0 BIP-39/SLIP-0010; depends on L0, types)
          internal/p2p           (Discovery v4, RLPx, libp2p /znn/eth/1 + /znn/eth/1/tiebreak + /znn/kad/1.0.0, Switcher; depends on L0, types, storage, codec)
Layer 3:  internal/pow           (PoW target/nonce + Dynamic Plasma pricing/attribution; depends on L0..L2)
Layer 4:  internal/chain         (MomentumStore, AccountStore, Mailbox, SporkIndex, DelegationIndex, Pools, Cache; depends on L0..L3)
Layer 5:  internal/consensus     (ConsensusEngine seam, LegacyDposV1, GoRandV1, Points, Narwhal/Tusk seam; depends on L0..L4)
Layer 6:  internal/vm            (Verifier, VM context, Supervisor, all 12 Embedded Contracts; depends on L0..L5)
Layer 7:  internal/genesis       (GenesisConfig validation, deterministic height-1 builder, Alphanet genesis; depends on L0..L6)
          internal/protocol      (4-Stage Sync Pipeline, Downloader, Fetcher, Quarantine, ChainBridge; depends on L0..L6)
Layer 8:  internal/pillar        (Slot/Round Producer, ContentSelector, AutoReceive & Contract Updater; depends on L0..L7)
          internal/rpc           (HTTP/WS JSON-RPC 2.0 server, admission/limits, all 15 namespaces / 82 methods; depends on L0..L7, pillar)
Layer 9:  internal/node          (Lifecycle orchestrator, MockNode deterministic harness, Bend harness; depends on L0..L8)
          cmd/znnd               (Production validator daemon)
          cmd/devnet-keygen      (Deterministic multi-validator devnet generator)
          cmd/genesishash        (Genesis momentum hash verifier)
          cmd/plasma-setvars     (Dynamic Plasma on-chain variable query & update tool)
          cmd/mixed-testnet-fuzzer (Mixed-version go-zenon + go-zenon-v1 testnet traffic fuzzer)
          cmd/libznn             (C-ABI shared library: RunNode, RunNodeWithConfig, StopNode)
```

### CI DAG Enforcement Rule (`test/dag/dag_test.go`)
- Enforced mechanically across all `54` Go packages (`55` with `-tags bendrules`) over both production and `_test.go` imports: a package at Layer $k$ may import **only** packages at Layers $< k$, plus the four explicitly acyclic same-layer edges (`storage` $\to$ `types` in `L1`, `nom` $\to$ `codec` and `p2p` $\to$ `codec` in `L2`, and `rpc` $\to$ `pillar` in `L8`).
- Cross-layer integration and differential tests (requiring `MockNode`, `rpc`, or external reference libraries) **must** reside in `internal/node` (`*_test.go`, Layer 9) or top-level `test/{bend,cryptodiff,dag,devnet,integration,prop,sim}`, never as cyclic `_test.go` imports inside Layers 0–7.

---

## 3. Hand-Rolled Consensus Cryptography Architecture (`internal/crypto`)

### 3.1 Why Hand-Roll Consensus-Critical Cryptography?
In a blockchain validator, delegating consensus cryptography to sprawling third-party libraries (`go-ethereum`, `btcec/v2`, `btcutil`, `x/crypto/ripemd160`, `go-bip39`) creates two severe risks:
1. **Silent Consensus Split Risk**: Minor library upgrades routinely tighten or alter edge-case acceptance rules—such as rejecting high-$S$ ECDSA signatures, rejecting Bech32m checksums or `pad=true` 5-bit padding, changing Ed25519 cofactor vs. cofactorless verification (ZIP-215 vs. RFC 8032 strict), or SHA-256-hashing inputs before BIP-340 Schnorr verification. Any single divergence forks the validator off mainnet.
2. **Supply-Chain & CGo Attack Surface**: Pulling in `go-ethereum` + `btcec` adds hundreds of transitive packages and optional CGo FFI bindings for ~1,500 lines of elliptic-curve and hash mathematics.

### 3.2 Exact Dependency Boundary for `go-zenon-v1`

| Primitive / Module | Consensus Critical? | Implementation Policy in `go-zenon-v1` |
|---|---|---|
| **Keccak-$f[1600]$ Sponge (`SHA3-256` `0x06` & `Keccak-256` `0x01`)** | **YES** (Every block, momentum, address, ZTS, ABI selector, PoW, Bridge EVM digest) | **Hand-rolled zero-alloc `[25]uint64` value-type sponge** in `internal/crypto/keccak.go` (cross-checked in CI against Go 1.24+ stdlib `crypto/sha3`). Supports non-destructive `CloneSum()` for RLPx MACs and stack-only hashing with zero heap escapes. |
| **SHA-256, SHA-512, HMAC, AES-GCM, CSPRNG** | **YES** (HTLC, Swap, PTLC/BIP-340 tagged hashes, SLIP-0010, Wallet, RLPx) | **Go Standard Library ONLY** (`crypto/sha256`, `crypto/sha512`, `crypto/hmac`, `crypto/aes`, `crypto/cipher`, `crypto/rand`, `crypto/subtle`). Zero third-party packages. |
| **Ed25519 Signatures & Twisted Edwards Point Validation** | **YES** (Every user AccountBlock, every Momentum, PTLC `PointTypeED25519`) | **Go stdlib `crypto/ed25519`** for RFC 8032 cofactorless signing/verification (wrapped with explicit `len(pub) == 32 && len(sig) == 64` non-panicking guards) + **hand-rolled GF($2^{255}-19$) extended Twisted Edwards point decompression & cofactor `[8]P != O` check** (`internal/crypto/ed25519.go`, ~220 lines) for PTLC point locks. |
| **secp256k1 Field, Group, ECDSA Recovery & Scalar Mult** | **YES** (`Swap.RetrieveAssets`, `Pillar.RegisterLegacy`, `Bridge` TSS/guardian sigs & PR #347 curve check, `PTLC` scalar lock, DevP2P) | **100% Hand-Rolled Pure-Go `internal/crypto/secp256k1*.go`** (single register-ABI `fe`/`sc`/`affPt`/`jacPt` representation): constant-time Booth/GLV scalar multiplication & Fermat inversion for secret-key ops, Stein's binary GCD + 4-way GLV wNAF for public verification, `CompressPubkey`, `DecompressPubkey` (rejecting $x \ge p$ and non-residues), `RecoverPubkey` (accepting high-$S \in [1, n-1]$ and `recid` $\in \{0..3\}$), and `ScalarBaseMult` ($0 < k < n$). Cross-checked continuously in CI against `dcrec/secp256k1/v4` via `test/cryptodiff`. |
| **BIP-340 Schnorr Verification** | **YES** (`PTLC` `PointTypeBIP340` unlock & reclaim locks) | **100% Hand-Rolled Pure-Go `internal/crypto/bip340.go`** (on top of `internal/crypto/secp256k1*.go`): `lift_x` even-$y$ lift, tagged hash `SHA256(SHA256("BIP0340/challenge") \|\| SHA256("BIP0340/challenge") \|\| r \|\| P \|\| m)` over **raw 32-byte message `m`** (preventing double-hash bugs!), verifying $R = sG - eP$ has even $y$ and $R.x = r$ (pre-`DynamicPlasmaSpork` `VerifyBIP340` $e \ge n$ rejection vs. post-`DynamicPlasmaSpork` `VerifyBIP340Strict` $e \bmod n$). Cross-checked continuously in CI via `test/cryptodiff`. |
| **RIPEMD-160** | **YES** (`Swap` & `RegisterLegacy` Bitcoin `KeyId = RIPEMD160(SHA256(pub33))`) | **100% Hand-Rolled Pure-Go `internal/crypto/ripemd160.go`** (~180 lines): exact two-parallel-5-round 80-step compression function. Eliminates deprecated `golang.org/x/crypto/ripemd160`. |
| **Bech32 / Bech32m & 5-Bit Regrouping** | **YES** (`Address` `"z1..."`, `ZTS` `"zts1..."`, Swap signed message strings) | **100% Hand-Rolled Pure-Go `internal/crypto/bech32.go`** (~130 lines): BIP-173 encode (`const = 1`) + dual BIP-173/BIP-350 checksum decode (`1` or `0x2bc830a3`) + `ConvertBits(5, 8, pad=true)`. |
| **SLIP-0010, BIP-39 & Argon2id** | Wallet / Keygen | **Hand-rolled SLIP-0010 (`internal/crypto/slip0010.go`) + BIP-39 (`internal/crypto/bip39.go`, zeroizable `[]byte` `PBKDF2SHA512` in `internal/crypto/pbkdf2.go` over stdlib `crypto/hmac` + `crypto/sha512` + embedded 2048-word table) + `golang.org/x/crypto/argon2.IDKey`** (`t=1, m=65536, p=4`, isolated to non-consensus `internal/wallet` with `debug.FreeOSMemory()` immediately returning the 64 MiB Argon2id arena to the OS). |
| **`GoRandV1` 607-Tap Consensus PRNG** | **YES** (Every 300s Pillar election schedule!) | **100% Hand-Rolled Pure-Go `internal/consensus/gorand`** (~140 lines + 607 `RNG_COOKED` constants). Completely immune to Go stdlib `math/rand` changes. |
| **Zenon ABI, RLP & Protobuf Wire Codecs** | **YES** (Every wire frame, block hash, contract call, DB entry) | **100% Hand-Rolled Iterative Stack-Safe Codecs in `internal/codec`** (explicit heap work-stacks, zero reflection on hot paths, exact Zenon padding/tag quirks). |
| **Non-Consensus P2P Transport (`libp2p`)** | Transport only (post-`Libp2pSpork`) | Uses standard `github.com/libp2p/go-libp2p` + `go-libp2p-kad-dht` + `github.com/multiformats/go-multiaddr` strictly isolated inside `internal/p2p/libp2p` (Noise XX + Yamux + Kademlia DHT; `go.mod` has only `6` direct dependencies total). |

*(Full bit-level mathematical formulas, constants, and test vectors for every hand-rolled primitive above are specified in [03-CRYPTO-TYPES-AND-ENCODINGS.md](./03-CRYPTO-TYPES-AND-ENCODINGS.md) and [04-CONSENSUS-POW-AND-CHAIN.md](./04-CONSENSUS-POW-AND-CHAIN.md).)*

### 3.3 Cryptographic Verification, Side-Channel & External Audit Policy

1. **Single-Representation `secp256k1` & P2P Secret-Key Posture**:
   - `internal/crypto/secp256k1_arith.go`, `internal/crypto/secp256k1.go`, and `internal/crypto/bip340.go` share a single register-ABI representation (`fe`, `sc`, `affPt`, `jacPt`) with zero heap allocations across verification, `ScalarBaseMult`, `ECDHX`, and `SignBIP340`.
   - Consensus-path callers (`Swap`, `Pillar.RegisterLegacy`, `Bridge`, `PTLC`) execute public-input verification only. Pillar block/momentum consensus signing uses Ed25519 via Go's standard library (`crypto/ed25519`), not `secp256k1`.
   - The shared P2P node identity key (`internal/p2p/key.go`, which persists across `Libp2pSpork` per `spec/08`) is used by two transports with different timing profiles:
     - **Legacy DevP2P/RLPx/DiscV4 (`internal/p2p/legacy`, scheduled for removal after `Libp2pSpork`):** intentionally retains `internal/crypto`'s branchless constant-time Booth/GLV scalar multiplication and Fermat addition-chain inversion (`ScalarBaseMult`, `ECDHX`, `SignRecoverable`) rather than switching to `github.com/decred/dcrd/dcrec/secp256k1/v4`, whose `PrivateKey.PubKey`, `GenerateSharedSecret`, and `ecdsa.SignCompact` call variable-time `ScalarBaseMultNonConst`, `ScalarMultNonConst`, and `InverseValNonConst`.
     - **Modern `libp2p` (`internal/p2p/libp2p`, persists post-`Libp2pSpork`):** delegates Noise handshake and signed-peer-record identity signing to upstream `go-libp2p`, which calls `dcrec/secp256k1/v4`'s variable-time `ecdsa.Sign` (`ScalarBaseMultNonConst` and `InverseValNonConst`). This is an accepted upstream transport-layer risk confined to the P2P peer-identity key (never Pillar consensus or wallet keys), pending an upstream constant-time `go-libp2p` secp256k1 signer or future Ed25519 peer-identity migration.
2. **Mandatory CI Differential Testing (`test/cryptodiff`)**:
   - `test/cryptodiff` continuously cross-checks `internal/crypto` (`ScalarBaseMult`, `ScalarBaseMultCompressed`, `DecompressPubkey*`, `CompressPubkey*`, `Validate*`, `ECDHX`, `SignRecoverable`, `RecoverPubkey` including high-$S$ and `recid` $\in \{2,3\}$, `LiftX`, `BIP340Pubkey`, `SignBIP340`, `VerifyBIP340`, `VerifyBIP340Strict`, and `VerifyBIP340WithChallenge`) against `github.com/decred/dcrd/dcrec/secp256k1/v4` on every CI run (`go test -count=1 ./...`) while keeping `internal/crypto` strictly Go-stdlib-only under `test/dag`.
3. **External Audit Gate for New & Post-Quantum Cryptography**:
   - No new custom cryptographic primitive—especially future post-quantum schemes (e.g., ML-DSA, SLH-DSA, ML-KEM) or custom threshold/zero-knowledge constructions—may ship to production without either using Go's standard library / an independently audited upstream implementation, or completing an independent external cryptographic and side-channel audit accompanied by continuous CI differential tests against a reference implementation.

---

## 4. Multi-Threaded Storage & 4-Stage Sync Architecture

### 4.1 Multi-Threaded Storage Engine (`internal/storage` on CockroachDB `pebble/v2`)

To permanently eliminate `goleveldb`'s single-threaded sync bottleneck while staying 100% pure Go (zero CGo), `go-zenon-v1` standardizes on **`github.com/cockroachdb/pebble/v2`** configured as follows:

1. **Shared Sharded Block Cache (`160 MiB` `Node` default across 5 DBs; `512 MiB` standalone `storage/pebble` default)**:
   - One process-wide `pebble.NewCache` (`DefaultNodeSharedCacheBytes = 160 MiB` in `Node`, paired with `DefaultNodeHotCacheBytes = 32 MiB`; `512 MiB` / `128 MiB` in standalone `storage/pebble`) shared across all 5 Pebble DB instances (`nom`, `cache`, `consensus`, `network`, and `libp2p-peerstore`). Pebble shards its ClockPro/Sieve cache across CPU cores, allowing dozens of concurrent reader and prefetcher goroutines to hit cached SSTable blocks with zero global LRU lock contention.
2. **Multi-Threaded Parallel Compactions & Tuned Write Buffers**:
   - `CompactionConcurrencyRange: func() (int, int) { return 1, clamp(runtime.NumCPU()/2, 2, 8) }`
   - In `Node`: `nom` configures `32 MiB × 3` memtables (`SyncWrites: true`, `MaxOpenFiles: 1024`), while the 4 auxiliary DBs (`cache`, `consensus`, `network`, `libp2p-peerstore`) configure `4 MiB × 2` memtables (`MaxOpenFiles: 128` each = `1,536` total FDs across all 5 DBs; standalone `storage/pebble` defaults to `64 MiB × 4` and `2,048` FDs). `znnd` raises the process `RLIMIT_NOFILE` soft limit toward the hard limit at startup on macOS/Linux, eliminating `go-zenon`'s 20-FD thrashing.
   - `L0CompactionThreshold: 4`, `L0StopWritesThreshold: 24`.
3. **Mandatory 10-Bit Split-Block Bloom Filters & Cached Index/Filter Blocks**:
   - Every level `L0..L6` configures `pebble/bloom.FilterPolicy(10)` (~0.8% false positive rate) with `FilterType: pebble.TableFilter`, keeping SSTable index and Bloom filter blocks resident in the shared sharded block cache.
4. **Lock-Free Concurrent MVCC Reads (`*pebble.Snapshot`)**:
   - `VersionedStore` (cleanly split across `versioned_store{,_view,_commit,_rollback}.go`) maintains an atomic pointer (`atomic.Pointer[FrontierView]`) to the current committed `*pebble.Snapshot` + frontier `HashHeight`.
   - **Readers (`AcquireView()`, `Frontier()`, RPC handlers, Stage-3 prefetchers, consensus readers) NEVER acquire the writer mutex!** `AcquireView()` uses a 2-phase load-increment-reload QSBR protocol so snapshots are closed only after the last concurrent reader calls `Release()`.
5. **Decoupled Consensus `ChangesHash` vs. Physical Frontier Storage**:
   - **Consensus Invariant Preserved**: Every `AccountBlock.ChangesHash` and `Momentum.ChangesHash` is computed over the exact canonical `Patch.Dump()` format (`[0x01] || uvarint(|k|) || k || uvarint(|v|) || v` for `Put`, `[0x00] || uvarint(|k|) || k` for `Delete`, sorted lexicographically by logical key) and persisted verbatim in `[0x66] || be_u64(height)` (forward patch) and `[0x77] || be_u64(height)` (inverse rollback patch).
   - **Physical Tombstone Fix**: Unlike `go-zenon` (which wrote immortal `Put([0x55]||k, [])` empty values into the frontier so deleted keys accumulated forever), `go-zenon-v1` translates logical `Put(k, v)` into physical `pebbleBatch.Set([0x55]||k, v)` (no `[0x00]` prefix copy needed!) and logical `Delete(k)` into physical **`pebbleBatch.Delete([0x55]||k)`**, allowing Pebble's multi-threaded compactions to physically reclaim deleted fusions, stakes, HTLCs, and consumed mailbox entries!
   - *(Note on empty present values)*: For the `cache` DB (`PreserveEmptyValues: true`), where `ChainCache` `cacheExtractor.Delete` stores a live 0-byte `[]` payload at height `h`, a 1-byte presence tag (`0x01 || payload` vs physical `Delete`) keeps `NotFound` vs `EmptySlice` 100% unambiguous while `Pop()` physical deletes still compact cleanly.
6. **Flat Single-Pass Staging Overlay (`FlatOverlay`)**:
   - Replaces `go-zenon`'s 5-layer `enableDeleteDB -> mergedDB -> skipDeletedDb -> subDB -> memDB` decorator chain with a single flat structure:
     ```go
     type OverlayEntry struct {
         Value   []byte // slice into contiguous per-tx byte arena
         Deleted bool
     }
     ```
   - Backed by an `entries` hash map for $O(1)$ point lookups paired with an `overlayBTree` for ordered range iteration over stack-formatted full keys (`[0x03] || addr[20] || subkey`); `NewIter(lower, upper)` enforces the universal `KVReader` invariant that a non-nil empty upper bound (`upper != nil && len(upper) == 0`) yields an empty iterator (`[lower, "")` contains no byte keys).
   - Reading a key checks the flat overlay map **once**; if absent, checks the **Hot State Cache** / **Batch Read-Ahead Cache**; if absent, issues **at most one** `snapshot.Get(stackKey[:n])`.
   - `Save()`, `Reset()`, and `Done()` inside `AccountVmContext` use an **append-only undo log (`[]UndoEntry`)** on the flat overlay (recording `(undoPos, arenaPos)` on `Save()`, rewinding both the undo log and byte arena in $O(\Delta)$ on `Reset()`, and popping the checkpoint marker in $O(1)$ on `Done()`—zero map cloning!).

### 4.2 4-Stage Multi-Threaded Sync Pipeline (`internal/protocol/pipeline`)

```mermaid
flowchart LR
    subgraph S1["Stage 1: Multi-Peer Windowed Fetcher"]
        P1["Pipelined Header Window (4 x 512 hashes ahead)"]
        P2["Adaptive Multi-Peer Block Dispatcher (up to 4,096 momentums)"]
    end

    subgraph S2["Stage 2: Parallel Pre-Verifier (GOMAXPROCS Workers)"]
        W1["Iterative RLP/Proto Decode"]
        W2["ComputeHash (Momentum + Blocks + Descendants)"]
        W3["Ed25519 Verify (Momentum + User Blocks)"]
        W4["PoW SHA3 Nonce Verify + Static ABI Check"]
    end

    subgraph S3["Stage 3: Parallel MVCC State Prefetcher (4-8 Workers)"]
        PF1["Snapshot.Get Account Frontiers & Balances"]
        PF2["Snapshot.Get FromBlockHash Sends & Confirmations"]
        PF3["Populate Batch Read-Ahead Cache"]
    end

    subgraph S4["Stage 4: Deterministic Single-Writer Commit Actor"]
        EX["Sequential VM + Verifier State Checks (100% RAM hits)"]
        IDX["O(1) Spork & Delegation Index Updates"]
        GC["Coalesced Pebble Batch Commit (up to 256 Momentums)"]
    end

    S1 -->|"Raw Wire Frames"| S2
    S2 -->|"PreverifiedMomentum Batch"| S3
    S3 -->|"Warm State + Batch"| S4
```

1. **Stage 1 — Multi-Peer Windowed Header & Block Fetcher**:
   - Pipelines up to 4 concurrent `GetBlockHashesFromNumberMsg` requests (`4 × 512 = 2,048` hashes per RTT window) instead of waiting serially per 512-hash chunk, while preserving the 1-second random parent cross-check and peer scoring.
   - Dispatches `GetBlocksMsg` across all healthy peers proportional to measured bandwidth/RTT (`capacity` `1..128`).
2. **Stage 2 — Parallel Stateless Pre-Verification Pool (`GOMAXPROCS` workers)**:
   - Operates completely **outside** `chain.AcquireInsert` with zero DB locks.
   - Each worker takes raw `DetailedMomentum` items and verifies:
     - Structural header-to-block correspondence (`validatePrefetchedBlocks`, duplicate check, nil check).
     - Canonical `Momentum.ComputeHash() == Momentum.Hash` and Ed25519 signature over `Momentum.Hash` (flagging bad pubkey length as `ErrMSignatureInvalid` per PR #350).
     - For every non-`ContractSend` `AccountBlock` (and up to `maxStageDescendantsPerRoot = 64` depth-1 `ContractSend` descendants per root on post-`14,567,887` blocks, bounding adversarial `10,000`-descendant allocations before Stage 4's contextual checks per LUP-61): `AccountBlock.ComputeHash() == Block.Hash`, user Ed25519 signature + `PubKeyToAddress(PublicKey) == Address`, and `CheckPoWNonce` (for `0 < Difficulty < 2^63`).
   - Wraps the private `DetailedMomentum` copy in an immutable `PreverifiedMomentum` carrying unexported, snapshot-bound pre-verification verdicts so Stage 4 never repeats SHA3-256 or Ed25519 math!
   - **Critical Consensus Error-Precedence Rule**: If a block fails stateless hash/signature/PoW verification in Stage 2, Stage 2 **records the pre-verification verdict on the wrapper** rather than aborting out-of-order! Stage 4 still evaluates context/version/chainId checks in the exact specification order (see `05-VERIFIER-AND-VM.md`) and consults the pre-computed crypto verdict at the exact step where `verifier` checks `pow()`, `hash()`, or `signature()` — guaranteeing **100% identical error codes and peer quarantine attribution** to single-threaded execution!
3. **Stage 3 — Parallel MVCC Snapshot State Prefetcher (`4..8` reader goroutines)**:
   - Given a contiguous batch of up to `256` pre-verified momentums, extracts the deduplicated set of touched `Address`es and referenced `FromBlockHash`es (also capped at `maxStageDescendantsPerRoot = 64` depth-1 descendants per root).
   - Fans out across `4..8` reader goroutines against the current lock-free `*pebble.Snapshot`, concurrently loading account frontiers, ZNN/ZTS balances, mailbox sequencer cursors, and referenced `sendBlock`s into a batch-scoped **Read-Ahead Cache** (never mutating the shared `HotStateCache` off `L1`).
   - **Fixes the "LevelDB only accesses one thread on sync" bottleneck on the read side**: NVMe I/O queue depth (`iodepth = 8`) and multi-core block decompression are fully saturated!
4. **Stage 4 — Deterministic Single-Writer State Execution & Coalesced Group Commit**:
   - Executes state transitions strictly sequentially in height order (`h, h+1, ..., h+k`) against an in-memory **Batch Staging Overlay** seeded from the Read-Ahead Cache:
     - Virtually 100% of state reads hit L1/L2 CPU cache with zero disk stalls.
     - At each height $h$, computes the exact sorted momentum `Patch.Dump()`, verifies `SHA3_256(dump) == momentum.ChangesHash`, computes the exact `RollbackPatch` from the in-memory prior values (**zero disk `Get` misses!**), checks `GotAllActiveSporksImplemented` (halting immediately at `enforcementHeight - 1` if an unknown spork activates mid-batch!), and appends `[0x66]||be_u64(h)`, `[0x77]||be_u64(h)`, and `ChainCache` updates into a coalesced `pebble.Batch`.
   - At the end of the batch (or immediately before any spork activation boundary or on single gossiped tip momentums), commits **one coalesced `pebble.Batch`** to `nom` and `cache`, atomically publishes the new `FrontierView` snapshot, and reconciles `AccountPool` once for the batch!
   - **Publish-last ordering (#76)**: `CommitCoalescedBatch` stages the `DelegationIndex` and `TimestampIndex` updates privately against the pinned pre-batch frontier, prepares the `cache` batch in memory (extraction, validation, prune computation, rollback staging; nothing is written), and advances `SporkIndex` *before* the `nom` `BatchCommitter.Commit()`, which is the canonical publication step; the staged in-memory indexes are then published by pointer swap and the prepared `cache` batch is written. `cache` is never written ahead of `nom`: it retains rollback patches for only 100 heights while a batch may span 256, so a crash between the two writes must leave `cache` behind `nom` (startup backfills just the missing heights) rather than ahead of it (which would force a wipe and rebuild from height 1). Any index, timestamp, or cache-preparation failure rejects the batch with `ErrLocalStateFailure` before `nom` frontier metadata is written or a `FrontierView` is published, so readers, `AccountPool` admission, and finality never observe it, `cache` is untouched, and the origin peer is not penalized. Only a failure after `Commit()` (a broken index invariant, or the `cache` engine write itself) can expose a rejected batch; it is rolled back and always reported as `ErrCanonicalStateUncertain`.

### 4.3 Incremental Materialized Consensus & Spork Indexes

1. **O(1) Height-Indexed Spork Table (`internal/chain/spork_index.go`)**:
   - Maintains an in-memory immutable copy-on-write slice of `(SporkId, Activated, EnforcementHeight)` entries updated only when `SporkContract` storage (`0x01 || id`) changes (which happens `< 20` times in the entire history of mainnet!).
   - `IsSporkActiveAt(height, spork)` becomes a **3-nanosecond in-memory check** (`height > 1 && activated && enfHeight <= height`) — eliminating thousands of LevelDB/Pebble iterators and `NewMemDB()` allocations per second.
2. **O(1) Materialized Timestamp Index (`internal/chain/time_index.go`)**:
   - Stores `timestamps []uint64` indexed by momentum height `1..H_frontier` (`8 bytes × 15M = 120 MiB` flat `noscan` slice, populated lazily/incrementally and truncated on `Pop()`).
   - `GetMomentumBeforeTime(t)` performs a standard binary search over `timestamps[1 : storeHeight+1]` in **~40 nanoseconds with zero DB reads**, fetching only the single winning `MomentumProto`!
3. **Incremental Delegation & ZNN Weight Index (`internal/chain/delegation_index.go`)**:
   - Tracks in memory:
     - `activePillars: map[string]PillarMeta` (`ProducingAddress`, `TotalWeight Uint256`)
     - `backerToPillar: map[Address]string`
     - `znnBalances: map[Address]Uint256` (for delegating addresses)
   - Updated incrementally during momentum commit whenever `[0x08 || addr]` (ZNN balance) or `[0x03 || PillarContract || 0x04 || 0x01/0x04]` (`PillarInfo` / `DelegationInfo`) mutates in a momentum's `Patch`, recording per-height inverse deltas for `RollbackTo` (up to `DefaultDelegationUndoWindow = 512` heights, with fallback to snapshot scan for deeper historical queries).
   - `ComputePillarDelegations()` at election ticks drops from **thousands of DB reads + $O(P^2)$ scans** to cloning ~90 `PillarDelegation` structs from RAM and sorting in **< 20 microseconds**!
   - *(Formally proven equivalent to full-scan `ComputePillarDelegations` in Bend Suite `elections_index` — see `09-BEND-FORMAL-VERIFICATION.md`!)*

---

## 5. Pluggable Consensus Upgrade Seam: Preparing for Narwhal & Tusk (DAG-BFT)

### 5.1 Architectural Goal
We **do not implement** Narwhal & Tusk in `go-zenon-v1` v1.0, which must run Alphanet's exact DPoS 30-slot election consensus (`LegacyDposV1`). However, `go-zenon-v1` MUST be architected from Day 1 so that replacing `LegacyDposV1` with **Narwhal & Tusk** (or Bullshark / Mysticeti DAG-BFT) at a future spork (`ConsensusV2Spork`) requires **zero architectural surgery** to `internal/chain`, `internal/vm`, `internal/storage`, or `internal/rpc`.

### 5.2 Why Narwhal & Tusk Maps Naturally onto Zenon's Dual Ledger
Zenon's Network of Momentum **already separates transaction execution on asynchronous per-account chains from global ordering in Momentums**:
- User transactions (`AccountBlock`s) already chain per-account (`Address`, `Height`, `PreviousHash`) and execute their own state patches (`AccountBlockTransaction`).
- A `Momentum` is **already an ordering & state-root block** whose `Content` is simply a deterministic list of confirmed `AccountHeader`s plus the resulting global `ChangesHash`!

In `go-zenon` today, this natural separation is obscured because `consensus`, `pillar`, `protocol/downloader`, `protocol/fetcher`, and `verifier/momentum.go` hardcode single-leader 10-second time slots (`VerifyMomentumProducer`, `ReadyToProduce`, `maxSideChainRollback = 30`, and `eth/61` block gossip).

### 5.3 The Four Explicit Consensus Seams in `go-zenon-v1`

```mermaid
flowchart TB
    subgraph Network["P2P Transport & Multiplexer (internal/p2p)"]
        ETH["/znn/eth/1 (Legacy Gossip & Sync)"]
        NW["/znn/narwhal/worker/1 (Future Batch Availability)"]
        NP["/znn/narwhal/primary/1 (Future DAG Certificates)"]
    end

    subgraph Dissem["Seam 1: MempoolDisseminator"]
        GossipV1["GossipMempoolV1 (TxMsg + AccountPool)"]
        NarwhalV2["Future NarwhalWorkerPrimary (Batches + 2f+1 Certs)"]
    end

    subgraph Order["Seam 2: ConsensusEngine & Switcher (Spork-Gated at Height H_cutover)"]
        Switch["ConsensusSwitcher (mirrors p2p/switcher)"]
        DposV1["LegacyDposV1 (300s Tick Elections, 10s Slots, Longest-Chain <=30 Reorg)"]
        TuskV2["Future TuskDagBftV2 (Zero-Overhead Async DAG Commit -> Certified Momentum)"]
    end

    subgraph Exec["Seam 3 & 4: Deterministic Execution & Finality (Unchanged Across Upgrade!)"]
        Synth["OrderedBatch -> DetailedMomentum Synthesizer"]
        VM["Supervisor + MomentumVM + 12 Embedded Contracts"]
        Store["Pebble VersionedStore + FinalityWatermark (Reorg=30 -> Reorg=0)"]
        Metrics["EpochStatsAdapter -> Pillar/Sentinel/Stake Rewards"]
    end

    ETH --> GossipV1 --> Switch
    NW -.-> NarwhalV2 -.-> Switch
    NP -.-> TuskV2
    Switch --> DposV1 --> Synth
    Switch -. "At ConsensusV2Spork EnforcementHeight" .-> TuskV2 -.-> Synth
    Synth --> VM --> Store
    Store --> Metrics
```

#### Seam 1: `ConsensusEngine` & `ConsensusSwitcher` (`internal/consensus/engine/seam.go`)
Instead of `verifier`, `protocol`, and `pillar` calling concrete DPoS election methods directly, all callers depend on version-agnostic interfaces owned by a spork-aware **`ConsensusSwitcher`** (modeled directly on `p2p/switcher`). All momentum-importing constructors (`pipeline.New`, `protocol.NewReorgManager`, `protocol.NewProtocolManager`) enforce fail-closed **`engine.RequireSealVerifier` / `engine.IsNilSealVerifier`** (rejecting both `nil` and typed-nil `SealVerifier` values and verifying policy identity via `SameSealVerifier`):

```go
// SealVerifier validates the consensus-layer authority of a Momentum extending parent.
type SealVerifier interface {
    // VerifySeal validates producer eligibility / quorum certificate for m extending parent.
    // Pre-ConsensusV2Spork: checks 10s slot timestamp == ProducerEvent.StartTime and single Ed25519 producer.
    // Post-ConsensusV2Spork: verifies 2f+1 stake-weighted Narwhal/Tusk Quorum Certificate in Momentum seal.
    VerifySeal(parent *chain.MomentumStore, m *nom.Momentum) error

    // MaxReorgDepth returns the maximum side-chain rollback depth allowed at (frontierHeight, finalizedHeight).
    // LegacyDposV1: EffectiveMaxReorgDepth = min(30, frontierHeight - finalizedHeight).
    // NarwhalTuskV2: MaxReorgDepth = 0 (instant BFT finality once QC is verified!).
    MaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64
}

// EpochStatsProvider decouples PillarContract / SentinelContract reward math from slot mechanics.
type EpochStatsProvider interface {
    EpochTicker() election.Ticker
    GetPillarWeights(ms *chain.MomentumStore) (map[string]common.Uint256, error)
    EpochStats(ms *chain.MomentumStore, epoch uint64) (*EpochStats, error)
    GetPillarDelegationsByEpoch(ms *chain.MomentumStore, epoch uint64) (map[string]*PillarDelegationDetail, error)
}
```

#### Seam 2: `MempoolDisseminator` (`internal/protocol/mempool.go`)
- **In `LegacyDposV1`**: `GossipMempoolV1` broadcasts individual `AccountBlock`s via `TxMsg` (`0x12`), validates them into `AccountPool`, and exposes `ContentSelector` to the elected slot's `Pillar` worker.
- **In Future `NarwhalV2`**:
  - **Narwhal Workers** pull pre-verified `AccountBlock`s from `AccountPool`, pack non-conflicting account-chain segments into **Worker Batches** (`BatchDigest = SHA3_256(...)`), stream them over libp2p protocol `"/znn/narwhal/worker/1"`, and collect `2f + 1` stake-weighted Pillar availability signatures.
  - **Narwhal Primaries** form round-indexed DAG headers referencing `2f + 1` round-$(r-1)$ Certificates + Worker Batch digests over `"/znn/narwhal/primary/1"`, decoupling high-throughput data dissemination (hundreds of MB/s across all Pillars simultaneously) from consensus ordering!

#### Seam 3: `OrderedSubDag -> DetailedMomentum` Determinism Adapter
- When Tusk (at even DAG rounds using a threshold/certificate shared coin at round $r+2$) commits a leader certificate at round $r$:
  1. Every validator deterministically topologically traverses the committed causal sub-DAG of Narwhal Certificates, resolving the Referenced Worker Batches into an ordered sequence of `AccountBlock`s.
  2. Duplicate or conflicting same-account blocks across parallel worker batches are deterministically deduplicated by `(Address, Height)` keeping the first in canonical DAG traversal order (or highest Dynamic Plasma priority).
  3. The adapter invokes the **exact same `MomentumVM` + `Supervisor` + `DynamicPlasma`** pipeline to synthesize one deterministic `DetailedMomentum` (`Version = 3`), setting `TimestampUnix` to the committed leader certificate's median/certified timestamp and storing the serialized **Tusk Commit Certificate (`QC`)** in `Momentum`'s v3 seal extension!
  4. Downstream consumers (`ledger.*` RPCs, `ledger.subscribe`, `ChainCache`, block explorers, SDK wallets, `ChangesHash` verification, and Bend `ledger`/`escrow`/`plasma`/`rewards` laws) **continue working unchanged** because the external ledger abstraction remains a sequence of `DetailedMomentum`s!

#### Seam 4: `FinalityWatermark` & Storage Pruning Hook + Consensus Key Slot
- **`FinalityWatermark` in `VersionedStore`**: `VersionedStore` exposes `SetFinalizedHeight(h uint64)`. Under `LegacyDposV1`, `finalizedHeight = max(1, frontierHeight - 360)` (retaining rollback patches `[0x77]` as required). Under `NarwhalTuskV2`, `finalizedHeight = frontierHeight` immediately on commit—forbidding side-chain rollbacks past the spork cutover height (`MaxReorgDepth == 0`) and allowing instant pruning of transient uncommitted fork state!
- **Pillar Key & Epoch Stats Generalization**:
  - `Wallet` / `KeyStore` reserves a domain-separated derivation path (`m/44'/73404'/1'/<index>'` or BLS12-381 key derivation alongside Ed25519) and `PillarContract` can add a spork-gated `RegisterConsensusKey` method without altering `BlockProducingAddress`.
  - `EpochStats` (`ProducedBlockNum` / `ExpectedBlockNum`) maps 1:1 to **committed Narwhal Certificate participation** (`CertificatesIncludedInSubDag` / `RoundsInEpoch`), preserving `PillarContract`'s exact two-pool `(produced / expected)` reward formula (`06-EMBEDDED-CONTRACTS-CORE.md`)!
- **Live Cutover Protocol (`ConsensusV2Spork`)**:
  1. `Spork.ActivateSpork(ConsensusV2Spork)` schedules `enforcementHeight = H_cut`.
  2. Up to height `H_cut - 1`, `ConsensusSwitcher` runs `LegacyDposV1`. During epochs leading up to `H_cut`, `libp2p.Server` pre-registers `/znn/narwhal/worker/1` and `/znn/narwhal/primary/1` stream handlers in standby mode.
  3. The instant height `H_cut - 1` commits, `FinalityWatermark` pins `H_cut - 1` (once finalized) or `Narwhal` round `0` anchors its genesis certificate directly to `Momentum(H_cut - 1).Hash`, producing `Momentum(H_cut)` (`Version = 3`) under Narwhal & Tusk! Nodes synced from genesis later replay `1 .. H_cut - 1` with `LegacyDposV1.VerifySeal` and `H_cut .. tip` with `TuskDagBftV2.VerifySeal`.

---

## 6. Concurrency Discipline, Lifecycle & Lock Hierarchy

All stateful structs, goroutine lifecycles, and lock orderings are cataloged in [`OWNERSHIP.tsv`](../OWNERSHIP.tsv). Core rules:

1. **Structured Goroutine Ownership (`internal/common/taskgroup`)**:
   - **Zero detached `go fn()` calls anywhere in the codebase.** Every background loop is spawned via a parent `taskgroup.Group` bound to a cancellable `context.Context` and awaited deterministically on `Stop()`.
   - Startup order in `Node.Start()`: `.lock -> RingLogger -> SharedCache -> Pebble DBs & Chain/Genesis -> Wallet -> Consensus -> Protocol/P2P -> RPC -> Pillar`.
   - Shutdown order in `Node.Stop()` (idempotent exact reverse order): `Pillar -> RPC (1s graceful HTTP/WS close + in-flight handler drain) -> Protocol/P2P -> Consensus -> Wallet (zeroize unlocked keystores) -> Chain & Pebble DBs -> SharedCache.Unref -> RingLogger -> .lock`.
2. **Strict Partial Order on Locks (`L0`–`L7`, Deadlock-Free by Construction)**:
   ```text
   L0: node.lifecycleMu
   L1: chain.insertMu (held ONLY by Stage-4 commit actor / local tx admission / Pillar slot build+commit)
     -> L2: momentumPool.mu
       -> L3: accountPool.opMu -> accountPool.mu (and reorgFenceMu)
         -> L4: sporkIndex.mu | timeIndex.mu | delegationIndex.mu | chainCache.mu
           -> L5: versionedStore.writeMu
   Independent Transport & RPC Hierarchies (never call back into L1 while held):
   L6: switcher.mu -> p2pServer.mu -> peerSet.mu -> peer.writeMu -> peerDB.mu
   L7: rpc.Server.mu -> SubscriptionManager.mu -> wsSubClient.mu
   ```
   - **Unlock-Before-Callback Law**: No lock in `momentumPool`, `accountPool`, `broadcaster`, or `peerSet` may ever be held while invoking listener callbacks (`chain.broadcaster.mu` copies listener slices under `RLock` and always releases before dispatch), writing to network sockets, or blocking on bounded channels.

---

## 7. Security-by-Construction Hardening Matrix

| Threat / Attack Surface | `go-zenon-v1` Defense-in-Depth Control |
|---|---|
| **Stack-Overflow DoS via Deeply Nested Wire Payloads** | Protobuf, RLP, and JSON codecs for `AccountBlock.DescendantBlocks` use **explicit heap work-stacks (O(1) Go call-stack depth)** enforcing exact `MaxDescendantDepth = 10,000` without recursive function calls. |
| **ABI Dynamic-Slice Aliasing Memory Bomb (Issue #269)** | `internal/codec/abi` tracks cumulative `decodedBytes += elemLen` when unpacking `string[]`, `bytes[]`, `string[N]`, `bytes[N]`; aborts with `ErrAliasedDynamicElements` the instant `elemLen > remainingInputBudget` **before** allocating! |
| **Non-Canonical ABI Padding & Trailing-Bytes Malleability (PR #339)** | Post-`DynamicPlasmaSpork` `CheckNoTrailingBytes` rejects trailing bytes (`ErrABDataTrailingBytes`); `ValidateSendBlock` canonically re-packs `block.Data`; `Supervisor` asserts `postExecHash == preExecHash` (`ErrABHashInvalid`). |
| **Oversized P2P Pre-Handshake Allocation Bomb (Issue #108)** | RLPx enforces `handshakeFrameSize = 2,057 B` (and verified header MAC **before** decrypting frame length!) until `protoHandshake` + `checkPeer` succeed; post-handshake frames strictly capped at `10,485,760 B` (`initialPayloadBuffer = 64 KiB` doubling up to declared length). |
| **Bad Ed25519 PubKey & Uncommitted-Field Momentum Quarantine / Anti-Poisoning (PR #350)** | `MomentumStatic` maps any non-32-byte Ed25519 public key directly to validation verdict `ErrMSignatureInvalid` (never `ErrVerifierInternal`), quarantining the serving peer for `1h`. `rejectedCandidates` enforces a **strict allow-list** recording a momentum hash **ONLY** for pure, timeless header verdicts committed to by `ComputeHash() == Hash` — explicitly excluding clock-dependent `ErrMTimestampInTheFuture`, fields outside the version's hash preimage (such as V1 `NextFusionPrice`/`NextWorkPrice` wrapped via `UncommittedBodyError`), hash-mismatch, signature/pubkey/producer, body-delivery, and batch-shape defects (these still quarantine a peer that served the momentum **on request**; a peer that only relayed it is never penalized, and `ErrMTimestampInTheFuture` over a momentum signed by the producer elected for its slot penalizes nobody, see [spec/08 §2.2](./08-NETWORK-SYNC-PILLAR-RPC-CLI.md)). |
| **AccountPool Read-Miss Memory Exhaustion (PRs #351, #355, #357)** | All read-only `AccountPool` and RPC paths are strictly **zero-mutation** (`lookupAccountManager`) and read directly from lock-free MVCC `FrontierView` snapshots without allocating `MemDB` or `AccountManager` instances. |
| **Far-Acknowledgement Historical Replay DoS** | Peer-gossiped embedded blocks with `frontier - MA >= 360` are refused in `AddAccountBlocks`; in-momentum far embedded receives use bounded `embeddedReceiveCache` + `30s` `ImportDeferredError` cooldown without falsely quarantining peers on local transient errors (Issue #239). |
| **Eclipse & Sybil Inbound Flooding (`libp2p`)** | Reserves `min(MinConnectedPeers, MaxPeers/2)` outbound slots; caps inbound per `/16` IPv4 or `/48` IPv6 origin group (`max(maxInbound/4, 2)`), with 6to4/Teredo sources grouped by their tunneled IPv4 `/16`, whose embedded IPv4 never grants an address-based exemption (configured bootstrap identities stay exempt); two-tier `peerDB` eviction protects `>= 24h` tenured peers over newcomers. |
| **Per-Peer Request Amplification DoS** | Dual token buckets per peer (`8,192 lookups/s`, `32,768` burst with `8×` miss penalty; `16 MiB/s` reply rate, `64 MiB` burst). |
| **JSON-RPC Batch / Memory / Slowloris DoS** | `5 MiB` HTTP body cap (`413`), `25s` per-request/per-call context deadline (`DefaultRequestTimeout`, anchored at HTTP handler entry including body read and WS call start; expired batch tails return `-32000` `"context deadline exceeded"` without running remaining handlers), `256` max concurrent HTTP calls (`503` / `-32005` *before* body read) and `256` max concurrent WS calls (`MaxConcurrentWSRequests`, `64` calls/conn, `256` reply slots/conn), bounded `publishRawTransaction` reorg wait (`<= 5s`, `64` waiters), `1,000` max batch calls, `25 MB` max batch response (`-32003`), `MaxAmountDigits = 77` pre-BigInt guard, `15 MiB` WS frame cap, `64` subs/conn, `4,096` subs global. |
| **Wallet Secret Leakage & Corrupt Keyfiles** | `KeyStore` scrubs `Entropy`, `Seed`, `Mnemonic`, and derived `PrivateKey` buffers via `crypto/subtle` / explicit byte zeroing on lock and shutdown (including zeroizable `[]byte` `PBKDF2SHA512`), and calls `debug.FreeOSMemory()` immediately after `argon2.IDKey` to return the 64 MiB Argon2id arena to the OS; `KeyFile` validates 12-byte GCM nonce before Argon2id and writes atomically (`0600` `.tmp` $\to$ `fsync` $\to$ `rename` $\to$ `dir.Sync()`). |
| **Unknown Spork, Missing SealVerifier & Partial Rollback Split-Brain** | `"genesis-spork-address"` is bound before height-1 commit and verified fail-closed (`ErrMissingGenesisSporkAddress` / `ErrSporkAddressMismatch`) on every reopen; `RequireSealVerifier` forbids `nil`/typed-nil seal verifiers; `BeginTentativeImport`/`EndTentativeImport` defers finality promotion until speculative batch/reorg validation completes (retaining winning side-chain prefixes while fencing concurrent `AccountPool` admission via `BeginReorg`/`FinishReorg`); startup and `AddMomentumTransaction` fail closed if any enforced spork is absent from `ImplementedSporks`; any `ErrCanonicalStateUncertain` triggers immediate fail-stop (`os.Exit(2)` in `znnd`) before any chunk rollback or side-chain restore. |
