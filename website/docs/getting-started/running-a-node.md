---
id: running-a-node
title: Running a Node
description: Run a go-zenon-v1 Alphanet full node in an isolated Pebble v2 data directory, verify JSON-RPC and WebSocket sync status, and manage graceful SIGINT/SIGTERM shutdown.
sidebar_position: 2
---

# Running a Full Node

`znnd` syncs the Zenon Network of Momentum (`Alphanet`, `chainId = 1`, genesis hash `9e204601...`) from genesis to live tip while verifying every momentum, account block, PoW/plasma proof, embedded contract transition, and `ChangesHash` independently.

:::warning Separate Data Directory Required
`go-zenon-v1` uses **CockroachDB `pebble/v2`** instead of `goleveldb` or `fjall`. **Never** point `znnd` at an existing `go-zenon` or `zenon-rs` data directory — always pass a dedicated `--data` path such as `~/.znn-v1`.
:::

## Quick Launch

```bash
./bin/znnd --data ~/.znn-v1
```

On first start, `znnd`:
1. Acquires an exclusive OS lock on `<DataPath>/.lock` (`flock` on Unix, `LockFileEx` on Windows). The OS releases it when the process exits, even after a crash or kill, so a leftover `.lock` file does not block the next start. See [DataPath Lock](#datapath-lock).
2. Opens the Pebble v2 databases (`nom`, `cache`, `consensus`, `network`, and `libp2p-peerstore`) with `SyncWrites: true` on `nom`.
3. Initializes Alphanet genesis (height `1`) and begins syncing over P2P (`0.0.0.0:35995`).
4. Exposes HTTP JSON-RPC on `127.0.0.1:35997` and WebSocket JSON-RPC on `127.0.0.1:35998`.

## Default Platform Paths & Ports

| Setting | Default |
|---|---|
| Data directory (Linux / Unix) | `$HOME/.znn` |
| Data directory (macOS) | `$HOME/Library/znn` |
| Data directory (Windows) | `%LOCALAPPDATA%\znn` (fallback `%USERPROFILE%\AppData\Local\znn`, then `znn` in the working directory) |
| P2P listen address | `0.0.0.0:35995` |
| HTTP JSON-RPC | `127.0.0.1:35997` |
| WebSocket JSON-RPC | `127.0.0.1:35998` |

## DataPath Lock

While it runs, `znnd`, or any application that embeds the node through `libznn`, holds an exclusive lock on `<DataPath>/.lock`. A second process started on the same DataPath fails with `ErrDataDirLocked` (`data directory is already locked by another process`).

- The lock belongs to the running process, not to the file. `.lock` stays on disk after every exit, clean or not, so its presence does not mean a node is running, and you do not need to delete it.
- After a crash, `kill -9`, **End task** or `taskkill /F`, a power loss or a forced reboot, the next start reuses the existing `.lock`.
- **Windows:** right after a forced kill, Windows can take a moment to finish closing the dead process's handles and releasing its lock, so an immediate restart (for example by a service manager) may briefly fail with `ErrDataDirLocked`. Wait a few seconds and start again, or give the service manager a restart delay.
- **Windows:** while the node runs, other programs can read `.lock` but cannot open it for writing, delete it or rename it. A `.lock` that is a symbolic link or a junction is refused; remove it and start again.

:::caution Rolling back to an earlier release on Windows
Windows builds from before the fix for issue #27 (LUP-161) used `.lock` as a marker file: they refuse to start whenever the file exists, and delete it only on a clean stop. Current releases never delete `.lock`, so an earlier release refuses to start on the same DataPath even after a clean stop. To roll back:

1. Stop every process that uses the DataPath: `znnd` and any application embedding the node through `libznn`.
2. Confirm none of them is still running, for example in Task Manager.
3. Delete `<DataPath>\.lock`.
4. Start the earlier release.

Never delete `.lock` while any of those processes is running. A current release refuses to start while an earlier release is running on the same DataPath.
:::

Linux and macOS builds have always used `flock` and need no extra step to roll back.

## Checking Sync Progress & Health

Query sync progress and the frontier momentum over HTTP JSON-RPC:

```bash
# Sync state and current vs target height
curl -s http://127.0.0.1:35997 \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"stats.syncInfo","params":[]}'

# Current frontier momentum
curl -s http://127.0.0.1:35997 \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":2,"method":"ledger.getFrontierMomentum","params":[]}'

# Connected peers
curl -s http://127.0.0.1:35997 \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":3,"method":"stats.networkInfo","params":[]}'
```

## Live Profiling, Offline Rollback & Graceful Shutdown

- Pass `--pprof` (default `127.0.0.1:6060`) to inspect goroutines, heap profiles, or CPU flamegraphs without recompiling.
- When `znnd` is stopped, rewind the canonical `nom` database offline to any earlier height down to genesis (`1`) with `znnd rollback` (for example `znnd rollback --data ~/.znn-v1 --height 100000 --dry-run`); see [Offline Rollback (`znnd rollback`)](../reference/cli-and-config#offline-rollback-znnd-rollback).
- Send a single `SIGINT` or `SIGTERM` for ordered reverse-topological shutdown (`Pillar → RPC (1s listener grace + full in-flight handler drain) → Protocol/P2P → Consensus → Wallet → Chain/Pebble → SharedCache → RingLogger → DataPath lock`).
- Sending a second `SIGINT`/`SIGTERM` forces immediate exit (`os.Exit(1)`). Because canonical `nom` commits run with `SyncWrites: true`, committed momentums remain intact across forced exits and `SIGKILL`.
