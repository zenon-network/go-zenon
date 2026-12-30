# 10 — Clean-Room Rewrite Playbook, Phased Work Packages & Bun-Inspired Engineering Loops

This document defines the complete engineering methodology, **8 Build Phases (`Phase 0` – `Phase 7`)**, **24 granular Work Packages (`WP-0.1` – `WP-7.3`)**, Bend law exit gates, and agentic workflow guardrails to build `go-zenon-v1` from the ground up **without looking at a single line of `go-zenon` or `zenon-rs` source code**, drawing directly on the lessons from [*Rewriting Bun in Rust* (`bun.com/blog/bun-in-rust`)](https://bun.com/blog/bun-in-rust).

---

## 1. Clean-Room "Chinese Wall" Protocol

To guarantee `go-zenon-v1` is a 100% clean-room implementation (licensed under the root MIT `LICENSE`, verified byte-identical to `znnd license`, and free of GPL-3.0 code derivation and legacy structural debt):

1. **Strict Context Isolation**:
   - **Specification & Black-Box Vector Team (Completed / External)**: Produces only this specification (`spec/01..10` + `OWNERSHIP.tsv`) and language-neutral black-box JSON/hex conformance test vectors (e.g., RPC request/response fixtures, RLP/Protobuf byte hex strings, mainnet momentum hashes, and Bend `.bend` mathematical laws).
   - **Clean-Room Implementation Agents / Engineers**: Work **exclusively** inside `/Users/user/Github/go-zenon-v1` with **zero read access** to `go-zenon` or `zenon-rs` source trees. Every package, struct, algorithm, and test is authored fresh from `spec/01..10` and `OWNERSHIP.tsv`.
2. **Why Ground-Up Topological Build Beats Incremental Refactoring** *(Bun Lesson #1)*:
   - Incrementally retrofitting `pebble/v2`, `Uint256`, `FlatOverlay`, multi-core sync, and a `ConsensusEngine` seam into `go-zenon` would require months of throwaway adapter glue across circular packages (`common <-> rpc`, `chain <-> vm`) while breaking live assumptions. Building cleanly layer-by-layer (`L0` $\to$ `L9`) produces zero temporary scaffolding.

---

## 2. Applying *Rewriting Bun in Rust* to `go-zenon-v1`

| Lesson from *Rewriting Bun in Rust* | Concrete Rule in `go-zenon-v1` |
|---|---|
| **1. De-risk up front with `PORTING.md` + `LIFETIMES.tsv` before writing code** | `spec/01..10` + root [OWNERSHIP.tsv](https://github.com/zenon-network/go-zenon-v1/blob/main/OWNERSHIP.tsv) + Bend `LAWS.bend` lock down every byte layout, goroutine owner, channel bound, snapshot lifetime, and mutex lock rank **before** `WP-0.1` writes line 1 of Go. |
| **2. Trial run on 3 modules before fanning out** | Run `Phase 0` (`WP-0.1`..`WP-0.3`: `Uint256`, `Keccak`, `Zenon ABI`) end-to-end through Implementer $\to$ 2 Adversarial Reviewers $\to$ Fixer $\to$ `arith_abi` Bend `--verdict` before parallelizing higher phases. |
| **3. Split-context adversarial review (`1 Implementer + 2+ Adversarial Reviewers + 1 Fixer`)** | Every Work Package runs in separate agent contexts: the Implementer writes code; **two independent Adversarial Reviewers** (whose **only** mandate is finding spec divergences, race conditions, snapshot leaks, or consensus edge cases against `spec/*` and `OWNERSHIP.tsv`) critique the diff; a Fixer applies verified fixes. Implementers never review their own code; reviewers never edit code. |
| **4. Ban stubs & paragraph-long workaround comments** | Enforce Bun's exact reviewer rejection rule:<br>> *"If you need a paragraph-long comment to justify why the workaround is OK, the code is wrong — fix the code."*<br>Zero `TODO`s, zero `panic("unimplemented")`, zero placeholder constants (like Bun's `BSS_OVERFLOW_BLOCK_SIZE = 64` regression), and **0 skipped or deleted tests**. |
| **5. Prevent agents from stepping on each other (`git` & IOPS discipline)** | Never run `git stash`, `git reset --hard`, `git checkout -- .`, or uncoordinated repo-wide `go test ./...` inside shared checkouts. Parallelize across **at most 4 isolated git worktrees** aligned with independent DAG branches (`crypto`, `storage`, `codec`, `p2p`), provision high-IOPS NVMe storage, and run `rg` / targeted package tests only. |
| **6. Turn compiler, `-race`, Bend, and vector failures into deterministic work queues** | After each phase's initial implementation: capture `go build`, `golangci-lint`, `go test -race`, `test/bend/run.sh PHASE=k`, and conformance vector diffs into per-file work items; dispatch `1 Implementer + 2 Reviewers + 1 Fixer` per item. |
| **7. Isolate heavy stress/network tests in cgroups/containers** | Run multi-peer sync, socket-exhaustion, and 3-validator chaos tests inside Docker / Linux cgroup memory & PID caps so runaway tests never OOM or exhaust host ephemeral ports. |
| **8. Post-merge 24/7 continuous fuzzing + multi-round security review before v1.0** | Run 24/7 `go test -fuzz` on all 12 `test/fuzz` untrusted wire/crypto/ABI/contract/RPC surfaces (auto-filing reproducer + fix PRs) and complete multiple dedicated adversarial security audit rounds before cutting `v1.0.0`. |

---

## 3. Catalog of Go Consensus Footguns (Preventing "Syntactically Similar, Semantically Different" Bugs)

In Bun's rewrite, almost all 19 regressions came from code that looked syntactically identical but differed semantically. Adversarial reviewers MUST check every PR against these 10 Go/Zenon traps:

1. **`TruncDiv` (`Quo`) vs. Euclidean `FloorDiv` (`Div`) on Negative Numerators**: Dynamic Plasma `NextResourcePrice` **must** round toward $-\infty$ when $U < T$ ($\operatorname{FloorDiv}(-1, 20) = -1$, whereas Go `/` or `Quo` gives `0`!).
2. **`stdlib ed25519.Verify` Panics on `len(pub) != 32`**: Always route through `crypto.VerifyEd25519` which checks `len(pub) == 32 && len(sig) == 64` and returns `false` (`ErrMSignatureInvalid` / `ErrABSignatureInvalid`, PR #350).
3. **Pebble Zero-Copy `io.Closer` Lifetime Leaks**: `snapshot.Get(k)` returns `(val, closer, err)` where `val` is invalid the instant `closer.Close()` runs! Never retain `val` past `closer.Close()`; parse into value-type `Uint256`/struct or copy into the per-tx arena immediately, and **never** put `defer closer.Close()` inside a loop!
4. **Go Map Iteration Order Entering `Patch.Dump()`**: Iterating a Go `map` directly into a `Patch` randomizes `ChangesHash`! `FlatOverlay.Changes()` **must** emit keys in strict ascending `bytes.Compare` order.
5. **32-Byte Padded `ToBytes32()` vs. Minimal `ToMinimalBytes()`**: `[0x08] || addr` (ZNN balance), `[0x03] || zts` (token balance), `[0x05]` (`chainPlasma`), and `AccountBlockProto.amount` **must** write 32 zero bytes for `0`, whereas RLP `Amount`, `ChainCache`, and `ConsensusPointProto` write `[]` (0 bytes) for `0`!
6. **Little-Endian vs. Big-Endian `uint64` Storage Keys**: `ABICommon` `rewardDepositHistory` (`0x84`) and `Pillar` `pillarEpochHistory` (`0x05`) use **`le_u64(epoch)`**, whereas `Pillar` `pillarEpochTerms` (`0x06`) and all `chain/*`, `consensus/*`, and `cache/*` heights use **`be_u64`**!
7. **Account Mailbox `[0x04]` & `[0x05]` Values**: Must be 8-byte `be_u64(1)` (`[0,0,0,0,0,0,0,1]`), **not** 1-byte `[0x00]`!
8. **`AccountHeader` RLP vs. `Bytes()` vs. JSON**:
   - `Bytes()` (60B hash preimage & `MomentumContent` sort): `Address[20] || be_u64(Height)[8] || Hash[32]` (`Height` before `Hash`!).
   - RLP: **nested 2-element list** `[Address[20], [Hash[32], Height]]`!
   - JSON: flat object `{"address": ..., "hash": ..., "height": ...}`.
9. **Fork Tie-Breaker Polarity**: `AccountPool` uncommitted fork replacement prefers **smaller `Hash`** (`<`), whereas Pillar `ContentSelector` cross-account emission prefers **larger `Hash`** (`>`).
10. **BIP-340 Raw 32-Byte Digest & Spork-Gated Challenge Reduction**: Pass the 32-byte `SHA3-256` PTLC message **directly** into `BIP0340/challenge` without an extra `SHA-256` pre-hash, reject challenge hashes $\ge n$ pre-`DynamicPlasmaSpork` (`VerifyBIP340`) vs. reduce $\bmod n$ post-`DynamicPlasmaSpork` (`VerifyBIP340Strict`), and accept high-$S$ signatures in `secp256k1.RecoverPubkey`.

---

## 4. Recommended 8 Build Phases & 24 Work Packages (With Per-Phase Bend Laws!)

Each phase strictly follows the topological package DAG (`L0` $\to$ `L9`). Every Work Package is sized to **1,000–3,500 LOC** so you can build, review, benchmark, and formally verify one small unit at a time.

```mermaid
flowchart TD
    P0["Phase 0 (WP 0.1–0.3): Foundation, Uint256 & Hand-Rolled Crypto/Codecs\nBend Gate: arith_abi (15 laws, 12 mutants)"]
    P1["Phase 1 (WP 1.1–1.3): Pebble v2 Engine, FlatOverlay & ChainCache\nBend Gate: storage_overlay (14 laws, 16 mutants)"]
    P2["Phase 2 (WP 2.1–2.3): PoW, Dynamic Plasma, Chain, Mailbox, Pools & Genesis\nBend Gate: plasma (24) + pool_recency (8) = 32 laws"]
    P3["Phase 3 (WP 3.1–3.3): Consensus Seam, GoRandV1, Points & DelegationIndex\nBend Gate: elections_index (13 laws, 14 mutants)"]
    P4["Phase 4 (WP 4.1–4.3): Verifier, VM Supervisor & 6 Core Embedded Contracts\nBend Gate: ledger (17) + rewards (29) = 46 laws"]
    P5["Phase 5 (WP 5.1–5.3): 6 Extended Contracts (Accelerator, Swap, HTLC, PTLC, Bridge, Liquidity)\nBend Gate: escrow (18) + bridge_swap (16) = 34 laws"]
    P6["Phase 6 (WP 6.1–6.3): DevP2P, libp2p, Switcher & 4-Stage Parallel Sync Pipeline\nBend Gate: sync_reorg (5 laws, 9 mutants)"]
    P7["Phase 7 (WP 7.1–7.3): Pillar Producer, 82 JSON-RPCs, CLI/libznn & Mainnet Replay\nBend Gate: selector_rpc (4 laws) + All 163 Laws / 196 Mutants"]

    P0 --> P1 --> P2 --> P3 --> P4 --> P5 --> P6 --> P7
```

---

### Phase 0 — Foundation, Zero-Alloc `Uint256`, Hand-Rolled Crypto & Wire Codecs (`L0`–`L2`)
*Goal: Zero third-party consensus dependencies; 100% stack-allocated hashing, math, curves, and iterative codecs.*

- **`WP-0.1` (`internal/common`, `internal/types`)**:
  - Implement `Uint256` (`[4]uint64` limbs, `ToBytes32`, `ToMinimalBytes`, `TruncDiv`, `FloorDiv`), `ErrorWCode`, mockable `Clock`, structured `TaskGroup`, lock-free ring-buffered logger (`64 KiB` buffered writer), immutable `*ProtocolParams`, and `Hash`, `Address`, `ZTS`, `HashHeight`, `AccountHeader` (`60B` vs `40B`), `SporkId` + all 12 embedded contract constants.
- **`WP-0.2` (`internal/crypto`, `internal/wallet`)**:
  - Hand-roll stdlib-only `internal/crypto` primitives: value-type Keccak-$f[1600]$ (`SHA3-256` `0x06` & `Keccak-256` `0x01`), `RIPEMD-160`, safe `VerifyEd25519` + `edwards25519` `Point.SetBytes` & `[8]P != O` torsion check, `secp256k1` (`Compress`, `Decompress`, high-$S$-accepting `RecoverPubkey`, `ScalarBaseMult`, CI-verified against `dcrec/secp256k1/v4` in `test/cryptodiff`), `BIP-340 Schnorr` (`lift_x`, raw-32B challenge), `Bech32`/`Bech32m` (`pad=true`), `BIP-39` (zeroizable `[]byte` `PBKDF2SHA512`), and `SLIP-0010` (`m/44'/73404'/i'`), plus `internal/wallet` (`golang.org/x/crypto/argon2.IDKey` + immediate `debug.FreeOSMemory()` + `AES-256-GCM` `aad="zenon"` keyfiles; 6 direct dependencies total in `go.mod`).
- **`WP-0.3` (`internal/codec`, `internal/nom`)**:
  - Hand-roll iterative stack-safe Protobuf v3 (`AccountBlockProto` skipping tag `16`, `MomentumProto`, `ConsensusPointProto` with `fixed32` tags `2,3`, `ElectionDataProto`), iterative RLP (`AccountHeader` nested `[Addr, [Hash, Height]]`, `Nonce` `[[8B]]`, `Momentum` optional 11..13 trim, depth `10,000`), case-folding JSON (`MaxAmountDigits = 77`), and Zenon ABI (all 6 quirks + Issue #269 aliasing guard), plus `AccountBlock.ComputeHash` (`306B` fixed preimage streamed directly into stack `SHA3-256` with `0` heap allocs!) and `Momentum.ComputeHash` (`160B` v1 / `176B` v2).
- **Phase 0 Exit Gate & Bend Suite (`test/bend/arith_abi/` — 15 Laws, 12 Mutants, 4 Go Faults)**:
  - `RULES=arith_abi test/bend/run.sh` passes Steps 1–6 (`ALL PROOFS CHECK` + Lean `--verdict` + 12/12 mutants `caught` + 4/4 `-overlay` faults `caught`).
  - Benchmark gate: `SHA3-256` + `AccountBlock.ComputeHash` = **`0 allocs/op`**.

---

### Phase 1 — Multi-Threaded Pebble v2 Storage, `FlatOverlay` & `ChainCache` (`L1`, `L4`)
*Goal: Permanently eliminate LevelDB's single-threaded compaction/write bottleneck and `mergedDB` probe amplification.*

- **`WP-1.1` (`internal/storage/pebble`)**:
  - Configure `cockroachdb/pebble/v2` with sharded `SharedCache` (`160 MiB` `Node` default across 5 DBs / `512 MiB` standalone default), `CompactionConcurrencyRange` (`2..8` threads), `32 MiB × 3` (`nom`, `SyncWrites: true`) & `4 MiB × 2` (aux) memtables in `Node` (`64 MiB × 4` standalone), 10-bit split-block Bloom filters (`L0..L6`) cached in block cache, `RLIMIT_NOFILE` raise (`2,048` FDs), and lock-free refcounted `atomic.Pointer[FrontierView]` MVCC snapshots.
- **`WP-1.2` (`internal/storage`)**:
  - Implement `Patch` (`0x01` Put / `0x00` Delete LEB128 `Dump()` & `PatchHash`), `FlatOverlay` (`[128]byte` stack key assembly, per-tx byte arena, `Save()`/`Reset()`/`Done()` append-only `[]UndoEntry` log), write-through `HotStateCache` (zero-disk-read `RollbackPatch` generation!), and `VersionedStore` (`0x55` frontier with **native `Batch.Delete`**, `0x66` forward patch, `0x77` inverse rollback patch, `0x6d` metadata, and coalesced multi-momentum `BatchCommitter`).
- **`WP-1.3` (`internal/chain/cache`)**:
  - Implement `ChainCache` (`rollbackCacheSize = 100`, `[0x03,0x00]` beneficiary QSR, `[0x03,0x01]` `chainPlasma`, `[0x04,0x00]` sporks, empty-slice zero-balance marker on `Delete`, `pruneAccountCache` preserving `<= ackHeight` baseline, and startup `Init()` backfill + single post-backfill `Compact()`).
- **Phase 1 Exit Gate & Bend Suite (`test/bend/storage_overlay/` — 14 Laws, 16 Mutants, 5 Go Faults)**:
  - `RULES=storage_overlay test/bend/run.sh` passes Steps 1–6 (proving `FlatOverlay` undo-log equivalence, canonical sorted `Patch.Dump()`, `RollbackPatch` left-invertibility across native `Delete`, and `ChainCache` pruning preservation).
  - Benchmark gate: Concurrent 16-goroutine `Snapshot.Get` scales linearly (`0` writer-mutex stalls); negative Bloom lookup `< 200 ns`.

---

### Phase 2 — PoW, Dynamic Plasma, Chain Stores, Mailbox, Pools & Genesis (`L3`–`L4`, `L7`)
*Goal: Exact dual-ledger state model, O(1) materialized spork/timestamp indexes, and deterministic Alphanet genesis.*

- **`WP-2.1` (`internal/pow`)**:
  - Implement `CheckPoWNonce`, `CheckPoWNonceLegacy` (PR #346 signed wrap for $D \ge 2^{63}$), mining worker, `GetBasePlasmaForAccountBlock` (all 12 contracts' method tiers + spork overrides), `PlasmaVariables`, `ValidPrice`, `HigherPrice`, `ComputeBasePlasma`, and Euclidean `NextResourcePrice`.
- **`WP-2.2` (`internal/chain`)**:
  - Implement `MomentumStore` (including in-memory `[]uint64` timestamp index for 0-IO `GetMomentumBeforeTime` and atomic `SporkBitmask` for $O(1)$ `IsSporkActive`), `AccountStore`, `AccountMailbox` & embedded FIFO sequencer, `AcknowledgementRequirement` (Issue #227), `AccountPool` (depth `500`, smaller-hash fork tie-break, zero-alloc `StableAccountView` read misses, `ForceAdd` unequal-byte replay, `SnapshotUncommitted`/`RestoreUncommitted`), and `MomentumPool` (`GotAllActiveSporksImplemented` fail-closed `Pop`).
- **`WP-2.3` (`internal/genesis`, `cmd/genesishash`)**:
  - Implement `GenesisConfig` parser, `CheckGenesis` conservation checks (and non-negative `GenesisTimestampSec` validation), deterministic height-1 `Momentum` builder, pre-height-1 `"genesis-spork-address"` metadata binding (verified fail-closed on DB reopen), and `cmd/genesishash` CLI; verify embedded Alphanet genesis produces exact hash **`9e204601d1b7b1427fe12bc82622e610d8a6ad43c40abf020eb66e538bb8eeb0`**.
- **Phase 2 Exit Gate & Bend Suites (`plasma` [24 Laws, 35 Mutants] + `pool_recency` [8 Laws, 12 Mutants])**:
  - `RULES="plasma pool_recency" test/bend/run.sh` passes Steps 1–6 (32 laws, 47 witnessed mutants, 7 Go `-overlay` faults).

---

### Phase 3 — Consensus Engine Seam, `GoRandV1`, Elections, Points & `DelegationIndex` (`L5`)
*Goal: Bit-identical Pillar schedules, O(1) incremental delegation weights, and clean Narwhal & Tusk spork upgrade seam.*

- **`WP-3.1` (`internal/consensus/gorand`, `internal/consensus/election`)**:
  - Implement `GoRandV1` with all 607 `RNG_COOKED` constants, `SortPDByWeight`, `genProofTime`, and `SelectProducers` (`[0x0a] || proofHash` in `consensus` DB).
- **`WP-3.2` (`internal/chain` `delegation_index.go`, `internal/consensus/points`)**:
  - Implement incremental write-through `DelegationIndex` ($O(1)$ updates on ZNN balance / `Delegate` / `Undelegate` / `Register` / `Revoke` + reorg undo), `PeriodPoints` (`[0x00] || be_u64(tick)`), and `CompoundPoints` (`[0x01] || be_u64(epoch)`, backwards `LeftAppend`, `TruncDiv` weight average, unfinished cache guard).
- **`WP-3.3` (`internal/consensus/engine` — Narwhal & Tusk Seam)**:
  - Define `ConsensusEngine`, `MempoolDisseminator`, `OrderingFinalizer`, `FinalityWatermark`, and `ConsensusSwitcher` (activating `LegacyDposV1` today and wiring the spork-gated `NarwhalTuskEngine` cutover + `SubDag -> DetailedMomentum` synthesizer contract from `spec/02` §5 & `spec/04` §2.5).
- **Phase 3 Exit Gate & Bend Suite (`test/bend/elections_index/` — 13 Laws, 14 Mutants, 4 Go Faults)**:
  - `RULES=elections_index test/bend/run.sh` passes Steps 1–6, proving `delegation_index_matches_full_scan` across arbitrary transfers, re-delegations, revocations, and reorgs!

---

### Phase 4 — Verifier, VM Execution Engine & 6 Core Embedded Contracts (`L6`)
*Goal: Exact 159 sentinel errors, ordered verifier checks, VM rollback/refund lifecycle, and core economic contracts.*

- **`WP-4.1` (`internal/vm/verifier`)**:
  - Implement all 74 `ErrAB*`/`ErrM*` verdicts (preserving the historical `ChainIdentifier` name swap & PR #350 `ErrMSignatureInvalid`), `EmbeddedRefundRecoveryHeight` binary search, and ordered `AccountBlock`, `AccountBlockTransaction` (`14,567,887` gate), `MomentumStatic`, `Momentum`, and `MomentumTransaction` verifiers.
- **`WP-4.2` (`internal/vm/vmerr`, `internal/vm/abi_common`, `internal/vm/supervisor`)**:
  - Implement `AccountVmContext` over `FlatOverlay`, `sporkVariantKey` 5-bit implication ladder, `enoughPlasma`, `applySend` (`CheckNoTrailingBytes`, canonical `block.Data` repack + post-exec hash check, all 6 `checkSporkGatedSendRules`), `generateEmbeddedReceive` (historical `targetMA` store anchor + centralized fatal `vmerr.InternalError` storage/corrupt-variable fault wrapping), `rollbackEmbedded` (`EmbeddedRefundSpork`), `finalizeEmbedded`, `AutoReceiveMismatchError`, and shared `ABICommon` (`0x80..0x88`).
- **`WP-4.3` (`internal/vm/contracts/{plasma,pillar,token,sentinel,stake,spork}`)**:
  - Implement all 6 core embedded contracts (`spec/06`), paying strict attention to `le_u64` (`0x84`, `Pillar` `0x05`) vs `be_u64` (`Pillar` `0x06`), Sentinel strict `> 90%` (`77,761s`), `EpochRewardTermsSpork`, and `CreateSpork` (`ErrForbiddenParam`) vs `ActivateSpork` (`ErrUnpackError`).
- **Phase 4 Exit Gate & Bend Suites (`ledger` [17 Laws, 24 Mutants] + `rewards` [29 Laws, 32 Mutants])**:
  - `RULES="ledger rewards" test/bend/run.sh` passes Steps 1–6 (46 laws, 56 witnessed mutants, 10 Go `-overlay` faults).

---

### Phase 5 — Extended Embedded Contracts: Accelerator, Swap, HTLC, PTLC, Bridge & Liquidity (`L6`)
*Goal: Complete all 12 embedded contracts across every historical spork and cryptographic preimage.*

- **`WP-5.1` (`Accelerator`, `Swap`, `HTLC`)**:
  - Implement `Accelerator` (`0x0c`/`0x0d`, strict `Yes > No` & `Total*100 > N*33`, post-DP active-only tally & final expiry tally), `Swap` (bare 32B key, `"Zenon secp256k1 signature:"` 1-byte length prefix, double-SHA256, `header - 31`, `ApplyDecay`), and `HTLC` (SHA3-256/SHA-256, 3-state proxy unlock, post-DP `<= 255B` send gate).
- **`WP-5.2` (`PTLC`)**:
  - Implement all 6 `PTLC` methods (`Create`, `CreateWithReclaimLock`, `Unlock`, `ProxyUnlock`, `Reclaim`, `ReclaimWithSignature`) over `Ed25519`, `BIP-340` (raw 32B digest), and `secp256k1` scalar (`0 < k < n`), 101B/141B+ `SHA3-256` domain preimages, and payable user destination checks.
- **`WP-5.3` (`Bridge`, `Liquidity`)**:
  - Implement all 20 active `Bridge` methods (`0x01` complemented ASCII height key, Solidity ABI + `EvmClass` `Keccak-256` personal-sign preimages, PR #347 curve & 65B vs minimal coordinate encoding, `TimeChallenge`, guardian Bech32 sort & majority tally) and all 15 `Liquidity` methods / 16 implementations (legacy 11th-epoch skip vs post-spork 1-epoch reward distributor, linear `1x..12x` stake weights, post-DP `10,000`-bps `uint64` tuple check).
- **Phase 5 Exit Gate & Bend Suites (`escrow` [18 Laws, 17 Mutants] + `bridge_swap` [16 Laws, 18 Mutants])**:
  - `RULES="escrow bridge_swap" test/bend/run.sh` passes Steps 1–6 (34 laws, 35 witnessed mutants, 11 Go `-overlay` faults).

---

### Phase 6 — P2P Transports, Live `Libp2pSpork` Switcher & 4-Stage Parallel Sync Pipeline (`L2`, `L7`)
*Goal: Wire-compatible Legacy DevP2P + Modern libp2p networking and 5×–10× multi-core sync throughput.*

- **`WP-6.1` (`internal/p2p/legacy`, `internal/p2p/libp2p`, `internal/p2p/switcher`)**:
  - Implement Discovery v4 UDP (PR #353 `enode://` validation, endpoint-strict `(NodeID, IP, UDP)` bond gate, `nodeDB`), pre-EIP-8 RLPx TCP (`ECIES_AES128_SHA256`, Keccak-256 KDF + SHA3-256 running frame MACs, `0x0c` `DiscSubprotocolError`), Modern libp2p (`/znn/eth/1`, `/znn/eth/1/tiebreak` `500ms` Identify wait + `5s` antisymmetric `NodeID` tie-breaker, `/znn/kad/1.0.0`, `/16` & `/48` origin caps, two-tier `peerDB`), and atomic `Libp2pSpork` live switcher.
- **`WP-6.2` (`internal/protocol`: Subprotocol, Budgets, Gossip, Downloader, Fetcher, Quarantine)**:
  - Implement `"eth"/61` (`0x10..0x18`, Genesis height-1 empty-content wire rule on `BlocksMsg`), mandatory `SealVerifier`, `requestBudget`, `broadcastQueue` + post-DP `txBroadcaster` & scaled `txRebroadcaster`, multi-peer windowed header/block `Downloader`, `Fetcher`, `peerQuarantine` (`1h`), `rejectedCandidates`, `embeddedReceiveCache` (`360`-gap `30s` cooldown), and 30-block strict `>` longest-chain reorg manager (with tentative finality & winning-prefix retention).
- **`WP-6.3` (`internal/protocol/pipeline` — 4-Stage Multi-Threaded Sync Engine)**:
  - Wire Stage 1 (pipelined 4×512 header window + concurrent block fetchers) $\to$ Stage 2 (`NumCPU()` worker pool pre-verifying RLP/Protobuf, `ComputeHash`, Ed25519 sigs, PoW nonces, `<= 64` depth-1 `ContractSend` descendants per `ContractReceive` root) $\to$ Stage 3 (4–8 concurrent `*pebble.Snapshot` state prefetchers populating an immutable batch-scoped `ReadAheadCache`) $\to$ Stage 4 (deterministic batch execution over `FlatOverlay` + coalesced 256-momentum Pebble group commit).
- **Phase 6 Exit Gate & Bend Suite (`test/bend/sync_reorg/` — 5 Laws, 9 Mutants, 4 Go Faults)**:
  - `RULES=sync_reorg test/bend/run.sh` passes Steps 1–6 (proving parallel pre-verification equivalence, 30-block reorg & rollback restoration, and peer penalty attribution).

---

### Phase 7 — Pillar Producer, 82 JSON-RPCs, CLI/FFI, Continuous Fuzzing & Mainnet Replay (`L8`–`L9`)
*Goal: Full production validator daemon (`znnd`), `libznn`, 100% RPC compatibility, and verified 5×–10× mainnet sync.*

- **`WP-7.1` (`internal/pillar`)**:
  - Implement slot supervisor (`EndTime - 250ms` deadline, `StartTime + 3s` commit lateness cutoff: late builds are dropped uncommitted, committed momentums are always broadcast), `ContentSelector` (atomic contract batches, max-heap K-way user merge with larger-hash tie-break, `skippedAddresses` contiguity), round-robin auto-receive generator, and Dynamic Plasma auto-updater (`2x` fusion headroom + underpriced replacement).
- **`WP-7.2` (`internal/rpc`)**:
  - Implement HTTP (`35997`, `256` concurrency cap, `5 MiB` body, `25s` `DefaultRequestTimeout`, vhosts, CORS, gzip) & WebSocket (`35998`, `15 MiB` frame, `256` global `MaxConcurrentWSRequests`, `64` calls & `256` queued replies/conn, `64` subs/conn, `4096` global) JSON-RPC 2.0 server (`1000` batch cap, `25 MB` batch response cap) and all 15 namespaces / 82 methods (`spec/08` §3, matching every PascalCase/camelCase/`null`/`omitempty` rule and context-bounded single-decode bridge scans).
- **`WP-7.3` (`internal/node`, `cmd/{znnd,devnet-keygen,genesishash,plasma-setvars,mixed-testnet-fuzzer,libznn}` & Final Verification)**:
  - Wire `Node` lifecycle (`.lock` `flock`, offline `znnd rollback`, `znnd license`, `--plasma-profile`, `MockNode` deterministic test harness), `devnet-keygen`, `genesishash`, `plasma-setvars`, `mixed-testnet-fuzzer`, and `libznn` C-ABI (`RunNode`, `RunNodeWithConfig`, `StopNode`).
- **Phase 7 Final Release Gates**:
  1. **All 11 Bend 2.0.40 Suites (`163` Laws, `1,709` Proofs/Lemmas, `196` Witnessed Mutants, `48` Go `-overlay` Faults, `DEPTH=4` Exhaustive)**: `test/bend/run.sh` passes 100% including Lean 4.34.0 `--verdict`.
  2. **24/7 Fuzzing Campaign (`go test -fuzz`, 12 `test/fuzz` Targets)**: Zero panics/mismatches across RLP, Protobuf, JSON, Zenon ABI, `enode://`/multiaddr, Discovery v4, RLPx, `secp256k1`/BIP-340/Ed25519, Verifier, all 12 Embedded Contracts × 32 spork masks, `"eth"/61` + libp2p frames, and live HTTP JSON-RPC dispatch.
  3. **3-Implementation Mixed-Validator Chaos Testnet**: 3-Pillar + observer network mixing `go-zenon/dev`, `zenon-rs`, and `go-zenon-v1` across live `DynamicPlasmaSpork`, `EmbeddedRefundSpork`, `EpochRewardTermsSpork`, and `Libp2pSpork` activations with **0 consensus divergences**.
  4. **Full Alphanet Mainnet Sync Benchmark (`h = 1` $\to$ tip)**: **0 hash/`ChangesHash` mismatches** at **`3,000–6,000+` momentums/sec** (`5×–10×` faster than `go-zenon/dev`, `2.5×–5×` faster than `zenon-rs`), flat RSS, and zero L0 compaction stalls.
