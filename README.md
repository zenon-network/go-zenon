# `go-zenon`

[![Test](https://github.com/zenon-network/go-zenon/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/zenon-network/go-zenon/actions/workflows/test.yml?query=branch%3Amain)
[![Bend laws](https://github.com/zenon-network/go-zenon/actions/workflows/bend.yml/badge.svg?branch=main)](https://github.com/zenon-network/go-zenon/actions/workflows/bend.yml?query=branch%3Amain)
[![Docs](https://github.com/zenon-network/go-zenon/actions/workflows/docs.yml/badge.svg?branch=main)](https://github.com/zenon-network/go-zenon/actions/workflows/docs.yml?query=branch%3Amain)

A clean-room, ground-up modern Go (`Go 1.26+`) full-node and Pillar validator implementation of the **Zenon Network of Momentum (`Alphanet`, `chainId = 1`)** — engineered for multi-core sync throughput, minimal dependencies, crash-safe Pebble v2 storage, Bend 2.0.40 + Lean 4.34.0 formal verification, and byte-for-byte consensus parity with [the original node, `go-zenon v0.0.x`](https://github.com/zenon-network/go-zenon/tree/dev-0.0.x) and [`0x3639/zenon-rs`](https://github.com/0x3639/zenon-rs).

> **Release Candidate Status:** `go-zenon` is a release candidate (`v1.0.0-rc2`). It has synced live Zenon Alphanet end-to-end (`14.77M+` momentums), passed 3-way local differential hashing against both `go-zenon v0.0.x` and `zenon-rs`, passed `163` machine-checked Bend 2.0.40 + Lean 4.34.0 laws, and cleared 10-phase mixed-validator adversarial fuzzing in both 2-way and 3-way clusters with `0` splits. Exercise standard operator caution and keep verified cold backups before deploying production Pillar keys.

> **Repository Note:** This repository holds two implementations. The `main` and `dev` branches are the current node, described here (`v1.0.0-rc1` and later, MIT). The `master` and `dev-0.0.x` branches are the original node (GPL-3.0), called `go-zenon v0.0.x` here.

> **Go Library Users:** The current node has no public Go packages. If your project imports `github.com/zenon-network/go-zenon`, pin a `v0.0.x` version: `go get github.com/zenon-network/go-zenon@v0.0.10-alphanet`. `go get github.com/zenon-network/go-zenon@latest` selects the current node and your build will fail, and so will a new project that hasn't pinned a version.

---

## Highlights

- **1:1 Protocol, Wire & State Parity with Alphanet (`chainId = 1`)**
  - Byte-identical Protobuf, RLP, Zenon ABI, JSON-RPC 2.0, WebSocket subscription, Argon2id/AES-256-GCM wallet keyfile, PoW (`CheckPoWNonce` & legacy PR #346), Dynamic Plasma, and `ChangesHash` (`goleveldb.Batch.Dump()`) encodings.
  - Dual-transport P2P stack supporting legacy DevP2P/RLPx (`Discovery v4`) and modern `libp2p` (`/znn/eth/1`, `/znn/eth/1/tiebreak`, `/znn/kad/1.0.0`) with live `Libp2pSpork` cutover and direct `"P2PBackend": "libp2p"` cold joins.
  - All **12 embedded contracts** (`Plasma`, `Pillar`, `Token`, `Sentinel`, `Swap`, `Stake`, `Accelerator`, `Spork`, `HTLC`, `PTLC`, `Bridge`, `Liquidity`) and all **8 implemented sporks** (including `DynamicPlasmaSpork`, `PTLCSpork`, `EmbeddedRefundSpork`, and `EpochRewardTermsSpork`).
- **High-Throughput Multi-Core Storage & 4-Stage Sync Pipeline**
  - **CockroachDB `pebble/v2`** with multi-threaded compactions, 10-bit split-block Bloom filters, sharded block cache, lock-free MVCC `*pebble.Snapshot` readers, and **`SyncWrites: true`** crash durability on the canonical `nom` DB (verified under abrupt `SIGKILL`).
  - Zero-allocation **`FlatOverlay`** with contiguous arena + undo-log checkpoints, sharded **`HotStateCache`**, and a **4-stage concurrent sync pipeline** (`NumCPU` parallel Ed25519/PoW/hash pre-verification + concurrent snapshot state prefetching + 256-momentum coalesced group commits).
- **Hand-Rolled Pure-Go Consensus Cryptography & Minimal Dependency Surface**
  - Only **6 direct dependencies** in [`go.mod`](go.mod): `cockroachdb/pebble/v2`, `go-libp2p`, `go-libp2p-kad-dht`, `go-multiaddr`, `golang.org/x/crypto` (for non-consensus wallet keyfile `argon2.IDKey`, paired with immediate `debug.FreeOSMemory()`), and `dcrec/secp256k1/v4` (already pulled in by `go-libp2p`, promoted to direct for CI differential testing in [`test/cryptodiff`](test/cryptodiff); `internal/crypto` remains 100% Go stdlib-only).
  - Zero `go-ethereum`, `btcec/v2`, `btcutil`, or sprawling third-party consensus crates — Go stdlib `crypto/ed25519` + auditable pure-Go implementations of Keccak-f[1600] (`SHA3-256` & `Keccak-256`), `RIPEMD-160`, Edwards25519 point decompression & `[8]P != O` torsion checks, `secp256k1` (including high-S `RecoverPubkey`), `BIP-340 Schnorr`, `Bech32`/`Bech32m`, `GoRandV1` (all 607 `RNG_COOKED` constants), and stack-safe iterative Protobuf, RLP, JSON, and Zenon ABI codecs.
- **Pluggable Consensus Upgrade Seam (Narwhal & Tusk Ready)**
  - `LegacyDposV1` is isolated behind `ConsensusSwitcher` and explicit engine interfaces in `internal/consensus`, ready for a future spork-gated DAG/BFT upgrade without rewriting the VM, embedded contracts, storage layer, or RPC API.
- **Four Layers of Independent Verification**
  - **Live Alphanet Sync:** Synced live Alphanet genesis-to-tip (`14,769,798` momentums), with `2,096,937` consecutive momentums (`872,264` tx headers) independently hash-verified 3-way locally against `go-zenon v0.0.x` and `zenon-rs` (`0` diffs), plus `1,752/1,752` sampled momentums across `1 → 14,769,776` verified against live peers (`0` diffs).
  - **Bend 2.0.40 + Lean 4.34.0 Formal Verification:** **11 suites**, **163 universal laws**, **1,709 proofs/lemmas**, **196 witnessed mutants** (`196/196` caught), and **48 Go `-overlay` fault-injection checks** (`48/48` caught; zero fault code shipped in production binaries).
  - **Native Go Coverage-Guided Fuzzing:** **12 `testing.F` fuzz targets** across wire codecs, crypto, verifier, all 12 embedded contracts × 32 spork masks, `"eth"/61` + libp2p frames, and live HTTP JSON-RPC dispatch (`52.67M+` executions, `0` crashes).
  - **6-Node Mixed-Validator Adversarial Fuzzing:** Passed **10/10 phases** with `0` findings and `0` chain splits in both **2-way (`3 go-zenon v0.0.x + 3 go-zenon`)** and unbroken **3-way (`2 go-zenon v0.0.x + 2 go-zenon + 2 zenon-rs`)** clusters.

---

## Package Architecture (`L0`–`L9` Acyclic DAG)

Every package under `internal/` and `cmd/` obeys a strict, machine-checked acyclic layer graph enforced by [`test/dag`](test/dag) and documented in [`OWNERSHIP.tsv`](OWNERSHIP.tsv):

```text
Layer 0:  internal/common      internal/crypto
Layer 1:  internal/types       internal/storage{,/pebble}
Layer 2:  internal/codec/{abi,jsonx,proto,rlp}     internal/nom     internal/wallet     internal/p2p{,/legacy,/libp2p,/switcher}
Layer 3:  internal/pow
Layer 4:  internal/chain{,/cache}
Layer 5:  internal/consensus/{gorand,election,points,engine}
Layer 6:  internal/vm/{vmerr,abi_common,verifier,contracts/*,supervisor}
Layer 7:  internal/genesis    internal/protocol{,/pipeline}
Layer 8:  internal/pillar     internal/rpc
Layer 9:  internal/node       cmd/{znnd,libznn,devnet-keygen,genesishash,plasma-setvars,mixed-testnet-fuzzer}
```

| Layer | Packages | Core Responsibility |
|---:|---|---|
| **L0** | `internal/common`, `internal/crypto` | `Uint256`, `ProtocolParams`, `RingLogger`, `TaskGroup`, stdlib `crypto/ed25519` + hand-rolled SHA3/Keccak/RIPEMD160/Edwards25519/secp256k1/BIP-340/Bech32/BIP-39/SLIP-0010 |
| **L1** | `internal/types`, `internal/storage{,/pebble}` | `Address`, `Hash`, `HashHeight`, `ZTS`, `AccountHeader`, `SporkId`, Pebble v2 KV engine, `VersionedStore` (MVCC + QSBR + `SyncWrites`), `FlatOverlay`, `HotStateCache` |
| **L2** | `internal/codec/*`, `internal/nom`, `internal/wallet`, `internal/p2p/*` | Stack-safe iterative Protobuf/RLP/JSON/Zenon ABI codecs, `AccountBlock`, `Momentum`, `DetailedMomentum`, Argon2id/AES-256-GCM keyfiles, DevP2P/RLPx, libp2p (`/znn/eth/1`, `/znn/eth/1/tiebreak`, `/znn/kad/1.0.0`), live spork transport switcher |
| **L3** | `internal/pow` | PoW target/nonce verification (`CheckPoWNonce` & PR #346 legacy) and Dynamic Plasma resource pricing |
| **L4** | `internal/chain{,/cache}` | `MomentumStore`, `AccountStore`, `MomentumPool`, `AccountPool`, `ChainCache` (`RollbackCacheSize = 100`), `SporkIndex`, `TimestampIndex`, `DelegationIndex` |
| **L5** | `internal/consensus/*` | `GoRandV1` (all 607 taps), `ElectionStore`, `PointStore`, `LegacyDposV1`, `ConsensusSwitcher` (Narwhal & Tusk upgrade seam) |
| **L6** | `internal/vm/*` | Ordered static/contextual `Verifier` (159 sentinel errors across VM & verifier), `Supervisor` / `MomentumVM`, `ABICommon`, and all 12 embedded contracts |
| **L7** | `internal/genesis`, `internal/protocol{,/pipeline}` | Embedded Alphanet genesis (`9e204601...`), custom `genesis.json` loader, `"eth"/61` protocol handler, 4-stage parallel sync pipeline, 30-block reorg & peer quarantine |
| **L8** | `internal/pillar`, `internal/rpc` | Pillar `ContentSelector` & producer worker, HTTP (`35997`) & WebSocket (`35998`) JSON-RPC 2.0 server across all 15 namespaces / 82 methods |
| **L9** | `internal/node`, `cmd/*` | Node orchestration & `flock`, `znnd`, `libznn` C-ABI shared library, `devnet-keygen`, `genesishash`, `plasma-setvars`, and `mixed-testnet-fuzzer` |

---

## Quick Start

### Prerequisites

- **Go `1.26.0+`** (pure-Go builds for `znnd` require `CGO_ENABLED=0`; building the `libznn` C-ABI shared library requires a C compiler with `CGO_ENABLED=1`). If yours is older than the `toolchain` line in [`go.mod`](go.mod), the `go` command downloads that release, which our own builds use.

### Build from Source

```sh
git clone --branch main https://github.com/zenon-network/go-zenon.git
cd go-zenon

# Build full-node / Pillar validator daemon (pure Go)
CGO_ENABLED=0 go build -trimpath -o ./bin/znnd ./cmd/znnd

# Build helper CLI utilities
go build -trimpath -o ./bin/devnet-keygen ./cmd/devnet-keygen
go build -trimpath -o ./bin/genesishash ./cmd/genesishash
go build -trimpath -o ./bin/plasma-setvars ./cmd/plasma-setvars
go build -trimpath -o ./bin/mixed-testnet-fuzzer ./cmd/mixed-testnet-fuzzer

# Optional: build C-ABI shared library (libznn)
CGO_ENABLED=1 go build -trimpath -buildmode=c-shared -o ./bin/libznn.so ./cmd/libznn
```

| Artifact | Description |
|---|---|
| `znnd` | Zenon Network of Momentum full node and Pillar validator daemon |
| `libznn.{so,dylib,dll}` | C-ABI shared library exporting `RunNode`, `RunNodeWithConfig`, and `StopNode` |
| `devnet-keygen` | Deterministic devnet keyfile and Pillar producer key generator |
| `genesishash` | Computes the canonical height-1 genesis momentum hash for any `genesis.json` |
| `plasma-setvars` | Queries or updates on-chain Dynamic Plasma controller variables (`Plasma.SetVariables`) over HTTP(S)/WS(S) JSON-RPC |
| `mixed-testnet-fuzzer` | 10-phase 6-node mixed-validator adversarial fuzzing & consensus-split testbed |

### Run a Mainnet Full Node

```sh
./bin/znnd --data ~/.znn-pebble
```

By default, `znnd` uses the same platform defaults and ports as `go-zenon v0.0.x`:

| Setting | Default |
|---|---|
| Data directory (Linux / Unix) | `$HOME/.znn` |
| Data directory (macOS) | `$HOME/Library/znn` |
| Data directory (Windows) | `%LOCALAPPDATA%\znn` (fallback `%USERPROFILE%\AppData\Local\znn`) |
| P2P listen address | `0.0.0.0:35995` |
| HTTP JSON-RPC | `127.0.0.1:35997` |
| WebSocket JSON-RPC | `127.0.0.1:35998` |

> **Storage Format Note:** `go-zenon` persists chain state in **CockroachDB `pebble/v2`** rather than `goleveldb`. Always point `--data` at a fresh directory separate from an existing `go-zenon v0.0.x` or `zenon-rs` data directory (for example `--data ~/.znn-pebble`).

### Configuration (`config.json`)

`znnd` reads `<DataPath>/config.json` (or `--config <path>`) with full schema compatibility with `go-zenon v0.0.x`:

```json
{
  "DataPath": "/path/to/znn-data",
  "Name": "my-go-zenon-node",
  "LogLevel": "info",
  "Producer": {
    "Address": "z1...",
    "Index": 0,
    "KeyFilePath": "producer-keyfile",
    "Password": "your-keyfile-password"
  },
  "RPC": {
    "EnableHTTP": true,
    "EnableWS": true,
    "HTTPHost": "127.0.0.1",
    "HTTPPort": 35997,
    "WSHost": "127.0.0.1",
    "WSPort": 35998,
    "HTTPVirtualHosts": ["localhost"]
  },
  "Net": {
    "ListenHost": "0.0.0.0",
    "ListenPort": 35995,
    "P2PBackend": "",
    "MinPeers": 8,
    "MinConnectedPeers": 16,
    "MaxPeers": 60
  }
}
```

- Omit `"Producer"` (or set it to `null`) to run a non-producing full node.
- To cold-sync a network where `Libp2pSpork` is already enforced and peers no longer accept legacy DevP2P connections, set `"P2PBackend": "libp2p"` under `"Net"`. `"Seeders"` are not used in this mode; the node joins through `"BootstrapPeers"`, which defaults to the 12 Alphanet seeders and four public nodes. To use other peers, set `"BootstrapPeers"` to addresses such as `"/ip4/203.0.113.10/tcp/35995/p2p/<peer ID>"`, which replaces the defaults. Chains other than Alphanet have no default, so list at least one reachable peer there.
- Keep `config.json` permissions at `0600` whenever `Producer.Password` is present (`znnd` warns on permissive modes).

### CLI Flags & Subcommands

```sh
znnd [FLAGS] [rollback | version | license | help]
```

| Flag | Description |
|---|---|
| `--config <FILE>` | Path to `config.json` (default: `DataPath/config.json`) |
| `--data <DIR>` | Node data directory |
| `--wallet <DIR>` | Wallet keyfiles directory (default: `DataPath/wallet`) |
| `--genesis <FILE>` | Override embedded Alphanet genesis with a custom `genesis.json` |
| `--name <NAME>` | Node identity advertised on the P2P network |
| `--host <ADDR>` / `--port <PORT>` | P2P listen host and port (default: `0.0.0.0:35995`) |
| `--max-peers <N>` / `--max-pending-peers <N>` | Maximum connected peers and concurrent inbound handshakes |
| `--http`, `--http-addr`, `--http-port` | Enable and bind HTTP JSON-RPC (default: `127.0.0.1:35997`) |
| `--ws`, `--ws-addr`, `--ws-port` | Enable and bind WebSocket JSON-RPC (default: `127.0.0.1:35998`) |
| `--loglevel <LVL>` | Log verbosity (`crit`, `error`, `warn`, `info`, `debug`, `trace`) |
| `--plasma-profile <NAME>` | Fallback Dynamic Plasma profile for non-Alphanet testnets (`default`, `flat`, `stress`, `high`; refused on Alphanet) |
| `--pprof`, `--pprof.addr`, `--pprof.port` | Optional `net/http/pprof` diagnostics endpoint (default: `127.0.0.1:6060`) |
| `--version`, `-v` / `--help`, `-h` | Print version/commit or usage help |

#### Offline Chain Rollback

Stop `znnd` first (enforced via `<DataPath>/.lock`), then rewind the canonical `nom` database to any earlier height down to genesis (`1`):

```sh
znnd rollback --data ~/.znn-pebble --height 100000 --dry-run
znnd rollback --data ~/.znn-pebble --height 100000
znnd rollback --data ~/.znn-pebble --blocks 50 --compact
```

`znnd rollback` bypasses the runtime in-memory finality watermark, validates the logical frontier, height-hash metadata, and canonical inverse rollback patches (`[0x77]`) read-only before opening `nom` writable or committing the first canonical rollback batch (note: acquiring `<DataPath>/.lock` on Unix may still create `.lock` and set `<DataPath>` mode to `0700` even if preflight validation rejects the rollback), rolls back `nom` in bounded atomic chunks (`--chunk-size`, default `256`), reconciles `cache` (popping in place within `100` blocks, keeping a valid prefix, resetting for automatic rebuild on next start, or backfilling/rebuilding immediately with `--rebuild-cache`), and prunes stale post-target period/epoch entries from `consensus`. If interrupted, re-run with `--height <target>` (not `--blocks`, which counts from the new intermediate frontier); re-running at the target height also completes any pending cache/consensus reconciliation or compaction. Note that `--compact` runs a synchronous full-range Pebble compaction that is uninterruptible until it finishes.

---

## JSON-RPC & WebSocket API

`znnd` exposes the complete Zenon JSON-RPC 2.0 API (15 namespaces, 82 methods) over HTTP (`35997`) and WebSocket (`35998`):

```sh
curl -s http://127.0.0.1:35997 \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"ledger.getFrontierMomentum","params":[]}'
```

Supported namespaces:

- `rpc.modules` — advertises all enabled JSON-RPC module versions.
- `ledger.*` — momentums, account blocks, account info, unreceived/unconfirmed blocks, transaction publishing, and WebSocket `ledger.subscribe` streams (`momentums`, `allAccountBlocks`, `accountBlocksByAddress`, `unreceivedAccountBlocksByAddress`).
- `stats.*` — `syncInfo`, `networkInfo`, `osInfo`, `processInfo`.
- `embedded.*` — `plasma`, `pillar`, `token`, `sentinel`, `swap`, `stake`, `accelerator`, `spork`, `htlc`, `ptlc`, `bridge`, and `liquidity`.

---

## Testing, Fuzzing & Formal Verification

### Unit, DAG & Race Detector Suites

```sh
# Format, vet, acyclic package DAG, and all 54 packages
test -z "$(gofmt -l .)"
go vet ./...
go test -count=1 ./test/dag/...
go test -count=1 ./...

# Race detector on concurrent & stateful subsystems
go test -race -count=1 \
  ./internal/storage/... ./internal/chain/... ./internal/consensus/... \
  ./internal/p2p/... ./internal/protocol/... ./internal/pillar/... \
  ./internal/rpc/... ./internal/node/... ./cmd/mixed-testnet-fuzzer/...
```

### Bend 2.0.40 + Lean 4.34.0 Formal Verification (`test/bend/`)

`test/bend/` implements **11 phase-gated formal verification suites** (`arith_abi`, `storage_overlay`, `plasma`, `pool_recency`, `elections_index`, `ledger`, `rewards`, `escrow`, `bridge_swap`, `sync_reorg`, `selector_rpc`) covering **163 universal laws**, **1,709 proofs/lemmas**, **196 witnessed model mutants**, and **48 compile-time Go `-overlay` fault-injection checks** (zero fault-injection code ever compiles into production binaries):

```sh
# Fast Go differential trace execution (all 11 suites, 582 scenarios, 10,834 steps)
go test -tags bendrules -count=1 ./test/bend/...

# Full 6-step pipeline (version pin, Bend proofs, Lean 4.34.0 --verdict,
# 196 witnessed mutants, Go differential traces, 48 -overlay faults)
test/bend/run.sh
```

### Native Go Coverage-Guided Fuzzing (`test/fuzz/`)

All 12 `testing.F` fuzz targets cover RLP, Protobuf, JSON, Zenon ABI, Discovery v4, RLPx, Ed25519/secp256k1/BIP-340 crypto, verifier static checks, all 12 embedded contracts across all 32 spork masks, `"eth"/61` + libp2p framing, and live HTTP JSON-RPC dispatch:

```sh
for fn in $(grep -oE '^func Fuzz[A-Za-z0-9_]+' test/fuzz/*_test.go | awk '{print $2}'); do
  go test -run=^$ -fuzz="^${fn}$" -fuzztime=20s ./test/fuzz/...
done
```

### 6-Node Mixed-Validator Adversarial Fuzzing (`cmd/mixed-testnet-fuzzer/`)

Actively attacks `go-zenon` alongside the reference `go-zenon v0.0.x` (and optionally `zenon-rs` in 3-way `2+2+2` mode) across 10 phases: live DevP2P → libp2p cutover, all 8 sporks, all 12 embedded contracts, 28 verifier regressions, ABI mutation fuzzing, 72 RPC boundary probes, `accountPool` RSS probes, simultaneous cross-impl double-spend races, Dynamic Plasma congestion bursts, rogue libp2p wire attacks, `SIGKILL`/halt/quorum recovery, bidirectional 3v3 competing-fork reorgs, cold cross-impl genesis sync, and unknown-spork emergency halts. See [`docs/MIXED_TESTNET_FUZZING.md`](docs/MIXED_TESTNET_FUZZING.md).

---

## Verification Summary

| Layer | Scope | Verified Result |
|---|---|---|
| **Live Alphanet Sync** | Genesis-to-tip sync (`14,769,798` momentums) + 3-way local hash check against `go-zenon v0.0.x` & `zenon-rs` + sampled live tip check | `2,096,937` consecutive 3-way momentums (`872,264` tx headers) + `1,752/1,752` sampled across `1 → 14.77M` · **`0` diffs** |
| **Bend 2.0.40 + Lean 4.34.0** | 11 formal protocol suites, witnessed mutants, Go `-tags bendrules` traces, and compile-time `-overlay` fault injection | **`163` laws · `1,709` proofs · `196/196` mutants · `48/48` Go faults** |
| **Go Native Fuzzing** | 12 coverage-guided `testing.F` targets (`test/fuzz`) | **`52.67M+` execs · `0` crashes** |
| **Mixed-Validator Adversarial Fuzzing** | 10-phase 6-node clusters: 2-way (`3 go-zenon v0.0.x + 3 go-zenon`, `335` momentums) & unbroken 3-way (`2 go-zenon v0.0.x + 2 go-zenon + 2 zenon-rs`, `252` momentums) | **`10/10` phases PASS · `0` findings · `0` chain splits** |

---

## CI/CD Workflows & Documentation Site

- **GitHub Actions (`.github/workflows/`):** All workflows enforce full 40-char SHA-pinned actions via `harden_security`:
  - [`test.yml`](.github/workflows/test.yml) — `gofmt`, `go vet`, acyclic DAG test, full & `c-shared` build, all 54 test packages, `-race` suite, `govulncheck` (fails on any known vulnerability the code calls, unless [`govulncheck.sh`](.github/scripts/govulncheck.sh) lists it as having no fix), and release-script tests.
  - [`bend.yml`](.github/workflows/bend.yml) — Pinned Bend 2.0.40 & Lean 4.34.0 `--verdict` Docker containers running all 11 suites, 196 mutants, Go differential traces, and 48 `-overlay` faults.
  - [`docs.yml`](.github/workflows/docs.yml) — Builds and deploys the Syrius-styled Docusaurus site (`website/`) to GitHub Pages.
  - [`znn_builder.yml`](.github/workflows/znn_builder.yml) — Tag / manual cross-platform release builder (`linux-amd64/arm64`, `darwin-amd64/arm64/universal`, `windows-amd64`) for `znnd` + `libznn` with `SHA256CHECKSUMS.txt`.
- **Docusaurus Documentation Site (`website/`):**
  ```sh
  cd website && npm ci && npm start
  ```

---

## Clean-Room Specification Index

| Document | Scope & Contents |
|---|---|
| [`spec/01-PERFORMANCE-FORENSICS.md`](spec/01-PERFORMANCE-FORENSICS.md) | Root-cause sync forensics (`go-zenon v0.0.x` vs `zenon-rs`) and the Pebble v2 + 4-stage parallel sync throughput model. |
| [`spec/02-ARCHITECTURE-AND-SECURITY.md`](spec/02-ARCHITECTURE-AND-SECURITY.md) | Strictly acyclic `L0`–`L9` package DAG, hand-rolled crypto boundaries, Narwhal & Tusk consensus seam, lock hierarchy, and DoS hardening. |
| [`spec/03-CRYPTO-TYPES-AND-ENCODINGS.md`](spec/03-CRYPTO-TYPES-AND-ENCODINGS.md) | Mathematical specs for hand-rolled crypto, wallets, `Uint256`, Protobuf/RLP/JSON/Zenon ABI, and Master Storage Key / `ChangesHash` table. |
| [`spec/04-CONSENSUS-POW-AND-CHAIN.md`](spec/04-CONSENSUS-POW-AND-CHAIN.md) | PoW (incl. PR #346), Dynamic Plasma, `GoRandV1` (607 `RNG_COOKED` constants), elections, points, chain pools/cache, and Alphanet Genesis. |
| [`spec/05-VERIFIER-AND-VM.md`](spec/05-VERIFIER-AND-VM.md) | All 8 spork IDs, height gates, 159 sentinel errors, ordered block/momentum verification, and VM supervisor/refund execution. |
| [`spec/06-EMBEDDED-CONTRACTS-CORE.md`](spec/06-EMBEDDED-CONTRACTS-CORE.md) | Byte-exact specs for `Plasma`, `Pillar`, `Token`, `Sentinel`, `Stake`, and `Spork`. |
| [`spec/07-EMBEDDED-CONTRACTS-EXTENDED.md`](spec/07-EMBEDDED-CONTRACTS-EXTENDED.md) | Byte-exact specs for `Accelerator`, `Swap`, `HTLC`, `PTLC`, `Bridge` (20 methods), and `Liquidity` (15 methods). |
| [`spec/08-NETWORK-SYNC-PILLAR-RPC-CLI.md`](spec/08-NETWORK-SYNC-PILLAR-RPC-CLI.md) | DevP2P, libp2p, live switcher, `"eth"/61` wire protocol, 4-stage downloader, Pillar producer, 15 RPC namespaces, CLI, and `libznn` C-ABI. |
| [`spec/09-BEND-FORMAL-VERIFICATION.md`](spec/09-BEND-FORMAL-VERIFICATION.md) | 6-step Bend 2.0.40 + Lean 4.34.0 verification architecture across all 11 suites (`163` laws, `196` mutants, `48` Go `-overlay` faults). |
| [`spec/10-CLEAN-ROOM-REWRITE-PLAYBOOK.md`](spec/10-CLEAN-ROOM-REWRITE-PLAYBOOK.md) | Clean-room workflow, adversarial review gates, and the 8-phase / 24-work-package implementation record. |
| [`OWNERSHIP.tsv`](OWNERSHIP.tsv) | Concurrency ownership, lock ranks (`L0`–`L7`), memory/channel bounds, and shutdown invariants across every subsystem. |
| [`docs/MIXED_TESTNET_FUZZING.md`](docs/MIXED_TESTNET_FUZZING.md) | Reproducible 2-way & 3-way 6-node mixed-validator adversarial fuzzing guide and bug-discovery log. |

---

## License

[MIT](LICENSE) (`znnd license`). Protocol-compatible clean-room implementation of the Zenon Network of Momentum (`Alphanet`); see [Clean-Room "Chinese Wall" Protocol (`spec/10` §1)](spec/10-CLEAN-ROOM-REWRITE-PLAYBOOK.md#1-clean-room-chinese-wall-protocol) for clean-room provenance relative to the GPL-3.0 reference client (`go-zenon v0.0.x`).
