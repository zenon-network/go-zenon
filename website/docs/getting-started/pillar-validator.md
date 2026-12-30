---
id: pillar-validator
title: Pillar Validator
description: Configure a Pillar producer keyfile, verify producer selection and election schedules, and operate a go-zenon-v1 Alphanet Pillar validator safely.
sidebar_position: 3
---

# Running a Pillar Validator

A `go-zenon-v1` node becomes an active Pillar momentum producer when a valid `"Producer"` block is configured in `config.json`, at least `MinPeers` peers are connected (`stats.syncInfo` is not `NotEnoughPeers`), and `Downloader.ReadyToProduce()` is satisfied (`SyncDone`, or `60s` `ProducerStallWindow` with zero active downloader import chunks).

:::caution Production Security & Key Safety
Keep encrypted producer keyfiles backed up offline, lock `config.json` to `0600` (`chmod 600 config.json`), and never expose HTTP/WS RPC to public interfaces without a reverse proxy and strict `HTTPVirtualHosts` / `HTTPCors` rules.
:::

## Validator `config.json`

```json
{
  "DataPath": "/var/lib/znn-v1",
  "WalletPath": "/var/lib/znn-v1/wallet",
  "Name": "pillar-v1-node",
  "LogLevel": "info",
  "Producer": {
    "Address": "z1q...",
    "Index": 0,
    "KeyFilePath": "producer-keyfile",
    "Password": "strong-keyfile-password"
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

`znnd` automatically checks `config.json` permissions at startup and emits a warning if `Producer.Password` is stored in a world- or group-readable file.

## Producer Lifecycle & Timing Discipline

`internal/pillar` enforces strict slot-deadline and lock discipline (documented in `OWNERSHIP.tsv`):

1. **Single-Slot Serialization:** `PillarWorker` runs at most one slot task at a time, driven by `LegacyDposV1` election slots (`10s` momentum cadence).
2. **Deterministic Content Selection:** `ContentSelector` orders candidate account blocks from `AccountPool`, executes embedded contracts & Dynamic Plasma pricing in a pooled `FlatOverlay`, and stops cleanly **250 ms before slot end** (`EndTime - 250ms` hard cancel).
3. **Lateness Cutoff & Lock Release:** `chainInsertMu` (`L1`) is held only to build the candidate momentum, check slot eligibility (`now <= StartTime + 3s` and `now < EndTime - 250ms`), and commit it. A momentum that misses the cutoff is dropped without touching the local chain. Chain-event notification and the P2P broadcast follow **after** `L1` is released, and every committed momentum is handed to the broadcaster, even if the cutoff passes during notification.
4. **Crash Durability (`SyncWrites: true`):** Every produced and received canonical momentum is flushed and fsynced to disk in Pebble v2 before broadcast, preventing silent rollback on OOM kill, `SIGKILL`, or sudden power loss.
5. **Unknown Spork Fail-Stop (`spec/02 §7`):** If an activated on-chain spork that this binary does not implement reaches its enforcement height, `znnd` refuses to cross the boundary and cleanly fail-stops with **exit code 2** so an outdated Pillar cannot fork onto invalid rules.

## Generating Devnet / Testnet Producer Keys

Use `devnet-keygen` to generate deterministic Argon2id/AES-256-GCM keyfiles for local or private testnets:

```bash
./bin/devnet-keygen --help
```
