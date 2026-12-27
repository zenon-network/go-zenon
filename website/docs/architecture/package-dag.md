---
id: package-dag
title: Acyclic Package DAG
description: Strictly acyclic L0-L9 Go package layering enforced by test/dag/dag_test.go, with only 6 direct module dependencies and stdlib-only consensus cryptography.
sidebar_position: 1
---

# Strictly Acyclic `L0`–`L9` Package DAG

`go-zenon-v1` organizes all **54 Go packages** into ten strict dependency layers (`L0`–`L9`). Upward or sideways cyclic imports are forbidden and verified automatically in CI by [`test/dag`](https://github.com/zenon-network/go-zenon-v1/tree/main/test/dag).

## Layer Topology

```mermaid
flowchart TD
    L0["L0 · common · crypto"]
    L1["L1 · types · storage{,/pebble}"]
    L2["L2 · codec/{abi,jsonx,proto,rlp} · nom · wallet · p2p{,/legacy,/libp2p,/switcher}"]
    L3["L3 · pow (PoW & Dynamic Plasma)"]
    L4["L4 · chain{,/cache}"]
    L5["L5 · consensus/{gorand,election,points,engine}"]
    L6["L6 · vm/{vmerr,abi_common,verifier,contracts/*,supervisor}"]
    L7A["L7 · genesis"]
    L7B["L7 · protocol{,/pipeline}"]
    L8["L8 · pillar · rpc"]
    L9["L9 · node · cmd/{znnd,libznn,devnet-keygen,genesishash,plasma-setvars,mixed-testnet-fuzzer}"]

    L0 --> L1 --> L2 --> L3 --> L4 --> L5 --> L6
    L6 --> L7A & L7B
    L2 --> L7B
    L7A & L7B --> L8 --> L9
```

Only four acyclic same-layer edges exist across distinct subsystems (`storage → types` at `L1`, `nom → codec` and `p2p → codec` at `L2`, and `rpc → pillar` at `L8`); all other same-layer cross-subsystem and upward imports (including `_test.go` imports) are rejected by `test/dag/dag_test.go`.

## Minimal Dependency Surface (6 Direct Dependencies)

[`go.mod`](https://github.com/zenon-network/go-zenon-v1/blob/main/go.mod) declares only **6 direct external dependencies**:

| Dependency | Purpose |
|---|---|
| `github.com/cockroachdb/pebble/v2` | Multi-threaded LSM storage engine with MVCC snapshots & split-block Bloom filters |
| `github.com/decred/dcrd/dcrec/secp256k1/v4` | CI differential test oracle in `test/cryptodiff` (already present via `go-libp2p`; `internal/crypto` remains stdlib-only) |
| `github.com/libp2p/go-libp2p` | Modern P2P transport (`/znn/eth/1`, `/znn/eth/1/tiebreak`) |
| `github.com/libp2p/go-libp2p-kad-dht` | Kademlia DHT peer discovery (`/znn/kad/1.0.0`) |
| `github.com/multiformats/go-multiaddr` | Multiaddr parsing & dialing |
| `golang.org/x/crypto` | Standard Argon2id keyfile KDF (`argon2.IDKey` + immediate `debug.FreeOSMemory()`, isolated to `internal/wallet`) |

Every consensus-critical cryptographic primitive and binary codec uses only **Go's standard library plus hand-rolled pure-Go implementations**:

- **Crypto (`internal/crypto`):** Go stdlib `crypto/ed25519` + hand-rolled Keccak-f[1600] (`SHA3-256` & `Keccak-256`), `RIPEMD-160`, `GF(2^255-19)` Edwards25519 decompression & `[8]P != O` torsion check, `secp256k1` (`Compress`, `Decompress`, high-S `RecoverPubkey`, `ScalarBaseMult`), `BIP-340 Schnorr` (raw 32-byte challenge), `Bech32`/`Bech32m`, and `SLIP-0010`/`BIP-39` (zeroizable `[]byte` `PBKDF2-HMAC-SHA512`). Wallet keyfile encryption (`internal/wallet`) uses `golang.org/x/crypto/argon2.IDKey` (releasing the 64 MiB work buffer via `debug.FreeOSMemory()`) + stdlib `AES-256-GCM`.
- **Codecs (`internal/codec/*`):** Stack-safe iterative Protobuf (tag `16` skip, `fixed32`), RLP (`AccountHeader` & `Nonce` nested lists), JSON (`jsonx`), and Zenon ABI (with strict canonical re-pack validation per PR #339).

## Complete Layer Breakdown

| Layer | Packages | Responsibilities |
|---:|---|---|
| **L0** | `internal/common`, `internal/crypto` | `Uint256` (`TruncDiv`/`FloorDiv`/mod-2^256 helpers), `ProtocolParams`, `RingLogger`, `TaskGroup`, hand-rolled cryptography & BIP-39/SLIP-0010 |
| **L1** | `internal/types`, `internal/storage{,/pebble}` | `Address`, `Hash`, `HashHeight`, `ZTS`, `AccountHeader`, `SporkId`, Pebble v2 KV engine, `VersionedStore` (MVCC + QSBR), `FlatOverlay`, `HotStateCache` |
| **L2** | `internal/codec/*`, `internal/nom`, `internal/wallet`, `internal/p2p/*` | Protobuf/RLP/JSON/ABI codecs, `AccountBlock`, `Momentum`, `DetailedMomentum`, keystore manager, DevP2P/RLPx, libp2p, live `Libp2pSpork` switcher |
| **L3** | `internal/pow` | `CheckPoWNonce`, PR #346 `CheckPoWNonceLegacy`, Dynamic Plasma pricing & Euclidean step-down |
| **L4** | `internal/chain{,/cache}` | `MomentumStore`, `AccountStore`, `MomentumPool`, `AccountPool`, `ChainCache` (`RollbackCacheSize = 100`), `SporkIndex`, `TimestampIndex`, `DelegationIndex` |
| **L5** | `internal/consensus/*` | `GoRandV1` (all 607 `RNG_COOKED` constants), `ElectionStore`, `PointStore`, `LegacyDposV1`, `ConsensusSwitcher` |
| **L6** | `internal/vm/*` | Ordered `Verifier` (159 sentinel errors), `Supervisor`/`MomentumVM`, `ABICommon`, all 12 embedded contracts |
| **L7** | `internal/genesis`, `internal/protocol{,/pipeline}` | Embedded Alphanet genesis, custom `genesis.json`, `"eth"/61` protocol handler, 4-stage parallel sync pipeline, 30-block reorg & quarantine |
| **L8** | `internal/pillar`, `internal/rpc` | Pillar `ContentSelector` & producer worker, HTTP (`35997`) & WebSocket (`35998`) JSON-RPC 2.0 server (15 namespaces / 82 methods) |
| **L9** | `internal/node`, `cmd/*` | Node orchestration, `znnd`, `libznn`, `devnet-keygen`, `genesishash`, `plasma-setvars`, `mixed-testnet-fuzzer` |
