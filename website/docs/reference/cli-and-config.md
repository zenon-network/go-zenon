---
id: cli-and-config
title: CLI, Config & libznn FFI
description: Complete znnd CLI flags, config.json schema, environment isolation rules, and libznn C-ABI shared library functions for Dart and Syrius integration.
sidebar_position: 3
---

# CLI, Configuration & `libznn` C-ABI

## `znnd` Command-Line Interface

```bash
znnd [FLAGS] [rollback | version | license | help [topic]]
```

| Flag | Default | Description |
|---|---|---|
| `--config <FILE>` | `<DataPath>/config.json` | Explicit path to `config.json` |
| `--data <DIR>` | Platform default (`~/.znn`, `~/Library/znn`, `%LOCALAPPDATA%\znn`) | Node data directory (Pebble v2 DBs) |
| `--wallet <DIR>` | `<DataPath>/wallet` | Wallet keyfiles directory |
| `--genesis <FILE>` | Embedded Alphanet genesis | Override genesis with a custom `genesis.json` |
| `--name <NAME>` | `"znn-node"` | Node name. Peers see it after the build version: `<version> <NAME>`, e.g. `v1.0.0 znn-node` |
| `--host <ADDR>` | `0.0.0.0` | P2P listen address |
| `--port <PORT>` | `35995` | P2P listen port |
| `--max-peers <N>` | `60` | Maximum connected P2P peers (`0` disables P2P) |
| `--max-pending-peers <N>` | `10` | Maximum pending inbound P2P handshakes |
| `--http` | `true` | Enable HTTP JSON-RPC server |
| `--http-addr <ADDR>` | `127.0.0.1` | HTTP JSON-RPC listen host |
| `--http-port <PORT>` | `35997` | HTTP JSON-RPC listen port |
| `--ws` | `true` | Enable WebSocket JSON-RPC server |
| `--ws-addr <ADDR>` | `127.0.0.1` | WebSocket JSON-RPC listen host |
| `--ws-port <PORT>` | `35998` | WebSocket JSON-RPC listen port |
| `--loglevel <LVL>` | `info` | Log level (`crit`, `error`, `warn`, `info`, `debug`, `trace`) |
| `--plasma-profile <NAME>` | `""` (`default`) | Fallback Dynamic Plasma profile for non-Alphanet testnets (`default`, `flat`, `stress`, `high`; refused on Alphanet) |
| `--pprof` | `false` | Enable `net/http/pprof` diagnostics server |
| `--pprof.addr <ADDR>` | `127.0.0.1` | `pprof` bind host |
| `--pprof.port <PORT>` | `6060` | `pprof` bind port |
| `--version`, `-v` | — | Print `znnd version <Version> (commit <Commit>)` and exit |
| `--help`, `-h` | — | Print CLI usage help and exit |

Explicit CLI flags override only the fields passed on the command line (`IsSet` discipline), preserving all other settings from `config.json`.

### Offline Rollback (`znnd rollback`)

Rewind a stopped node's canonical `nom` database to any earlier momentum height down to height `1` (genesis). `znnd rollback` acquires `<DataPath>/.lock` and refuses to run while `znnd` is active.

```bash
znnd [--config FILE] [--data DIR] rollback [OPTIONS]
```

| Flag | Default | Description |
|---|---|---|
| `--height <N>` | — | Exact target momentum height (`>= 1`; mutually exclusive with `--blocks`) |
| `--blocks <N>` | — | Number of momentums to roll back from the current frontier (`> 0`; mutually exclusive with `--height`) |
| `--data <DIR>` | Platform default / `config.json` | Node data directory (may be passed before or after `rollback`) |
| `--config <FILE>` | `<DataPath>/config.json` | Explicit path to `config.json` (may be passed before or after `rollback`) |
| `--chunk-size <N>` | `256` | Momentums popped per atomic `SyncWrites: true` Pebble batch (`1..65536`) |
| `--dry-run` | `false` | Open `nom`, `cache`, and `consensus` read-only, validate all rollback patches and metadata, and print the plan (including planned compaction) without modifying database contents (on Unix, acquiring `<DataPath>/.lock` may still create `.lock` and set `<DataPath>` permissions to `0700`) |
| `--rebuild-cache` | `false` | Backfill a behind `ChainCache` or rebuild an absent/non-poppable cache (including rollbacks exceeding the 100-block cache window); otherwise an unreachable `cache` is reset and rebuilt automatically on next `znnd` start |
| `--compact` | `false` | Compact Pebble databases after rollback to reclaim deleted key space (`nom` plus reconciled auxiliary DBs, or `nom` plus existing initialized auxiliary DBs on at-target retries; uninterruptible full-range compaction once started) |

`znnd rollback` bypasses the runtime in-memory finality watermark and validates the logical frontier, target momentum, height-hash metadata, and every canonical `[0x77]` inverse rollback patch read-only before opening `nom` writable or committing the first canonical rollback batch (note: on Unix, lock acquisition may still create `<DataPath>/.lock` and set `<DataPath>` mode to `0700` even if preflight rejects the rollback). Interrupting a multi-chunk rollback (`SIGINT`/`SIGTERM`) stops cleanly at the last committed chunk boundary so re-running with `--height <target>` resumes cleanly (avoid re-running `--blocks`, which counts from the new intermediate frontier). Re-running at the target height after a non-fatal late failure also completes any pending cache reconciliation, consensus pruning, or compaction.

## `config.json` Schema

`<DataPath>/config.json` (or `--config <FILE>`) uses case-insensitive JSON key overlay onto canonical defaults (`Producer.Password` is always redacted as `"[redacted]"` in logs):

- **Top-level:** `DataPath`, `WalletPath`, `GenesisFile`, `Name` (`"znn-node"`), `LogLevel` (`"info"`), `PlasmaProfile` (`"" | "default" | "flat" | "stress" | "high"`, non-Alphanet only), `SharedCacheBytes` (`160 MiB` default across all 5 Pebble DBs), `HotCacheBytes` (`32 MiB` default), `Producer` (`{Address, Index, KeyFilePath, Password}` or `null`).
- **`RPC`:** `EnableHTTP` (`true`), `EnableWS` (`true`), `HTTPHost` (`"127.0.0.1"`), `HTTPPort` (`35997`), `WSHost` (`"127.0.0.1"`), `WSPort` (`35998`), `Endpoints` (optional namespace allowlist), `HTTPVirtualHosts` (`["localhost"]`), `HTTPCors`, `WSOrigins`, `MaxSubscriptionsPerConn` (`64`), `MaxSubscriptions` (`4096`), `MaxWSConnectionsPerIP` (`0`), `MaxConcurrentHTTPRequests` (`256`), `MaxConcurrentWSRequests` (`256`), `MaxHTTPConnections` (`1024`), `MaxWSConnections` (`1024`).
- **`Net`:** `ListenHost` (`"0.0.0.0"`), `ListenPort` (`35995`), `P2PBackend` (`"" | "auto" | "libp2p" | "legacy"`), `MinPeers` (`8`), `MinConnectedPeers` (`16`), `MaxPeers` (`60`), `MaxPendingPeers` (`10`), `Seeders` (12 Alphanet seeders), `BootstrapPeers` (16 Alphanet peers; none on other chains), `NATPortMap` (`false`), `PeerstoreDir` (`null` $\to$ `<DataPath>/network`; `""` disables disk persistence). When `P2PBackend` is `"libp2p"`, `Seeders` are not used and the node joins through `BootstrapPeers`. Setting `BootstrapPeers` replaces the defaults; write each peer as a libp2p address such as `"/ip4/203.0.113.10/tcp/35995/p2p/<peer ID>"`.

## Helper Binaries

| Binary | Package | Purpose |
|---|---|---|
| `devnet-keygen` | `cmd/devnet-keygen` | Generates deterministic Argon2id keyfiles, `genesis.json` (incl. `--plasma-profile`), and Pillar configs for local devnets |
| `genesishash` | `cmd/genesishash` | Computes the canonical height-1 genesis momentum hash for any `genesis.json` |
| `plasma-setvars` | `cmd/plasma-setvars` | Queries (`--get`) or updates on-chain `Plasma.SetVariables` over HTTP(S)/WS(S) JSON-RPC (`--profile stress\|flat\|high\|default`) |
| `mixed-testnet-fuzzer` | `cmd/mixed-testnet-fuzzer` | Runs the 10-phase 6-node mixed-validator adversarial fuzzing suite |

## `libznn` C-ABI Shared Library (`cmd/libznn`)

Built with `CGO_ENABLED=1 go build -buildmode=c-shared ./cmd/libznn`, `libznn` exports three non-blocking C functions for embedded wallet/desktop integration (such as Syrius) without ever calling `os.Exit`:

```c
// Start a Zenon full node using the platform default configuration.
void RunNode(void);

// Overlay configJSON onto defaults and start non-blockingly.
// Returns 0 on success, 1 on NULL/empty/invalid JSON, already-running, or startup error.
int RunNodeWithConfig(const char* configJSON);

// Gracefully stop the active node, blocking until full teardown completes
// and printing "znnd successfully stopped\n". Safe idempotent no-op if stopped.
void StopNode(void);
```
