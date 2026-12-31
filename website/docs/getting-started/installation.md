---
id: installation
title: Installation
description: Build znnd, libznn C-ABI shared library, devnet-keygen, genesishash, plasma-setvars, and mixed-testnet-fuzzer from source with Go 1.26+, or download pre-built release binaries.
sidebar_position: 1
---

# Installation

`go-zenon-v1` builds cleanly from source with **Go 1.26.0+** and ships cross-platform Early Beta release binaries via GitHub Releases.

## Prerequisites

- **Go `1.26.0` or newer** (`go version`). If yours is older than the `toolchain` line in `go.mod`, the `go` command downloads that release, which our own builds use.
- **C compiler (`gcc` / `clang`)** — only required if building the `libznn` C-ABI shared library (`-buildmode=c-shared`) or running `-race` tests. The primary `znnd` validator binary builds with **`CGO_ENABLED=0`** (100% pure Go).

## Build from Source

```bash
git clone --branch main https://github.com/zenon-network/go-zenon.git
cd go-zenon

# Pure-Go full node & Pillar validator binary
CGO_ENABLED=0 go build -trimpath -o ./bin/znnd ./cmd/znnd

# Helper utilities & adversarial fuzzer
go build -trimpath -o ./bin/devnet-keygen ./cmd/devnet-keygen
go build -trimpath -o ./bin/genesishash ./cmd/genesishash
go build -trimpath -o ./bin/plasma-setvars ./cmd/plasma-setvars
go build -trimpath -o ./bin/mixed-testnet-fuzzer ./cmd/mixed-testnet-fuzzer
```

Verify the build:

```bash
./bin/znnd version
```

This prints the version and the commit it was built from. A build from an untagged commit shows a Go pseudo-version such as `v0.0.0-20261231093117-22b084988a1d`, and `+dirty` marks local changes. `devel (commit unknown)` means that Go could not read the Git details, for example in a source archive.

### Building the `libznn` C-ABI Shared Library

`cmd/libznn` exports the `go-zenon`-compatible C FFI (`RunNode`, `RunNodeWithConfig`, `StopNode`):

```bash
# Linux
CGO_ENABLED=1 go build -trimpath -buildmode=c-shared -o ./bin/libznn.so ./cmd/libznn

# macOS (native architecture)
CGO_ENABLED=1 go build -trimpath -buildmode=c-shared -o ./bin/libznn.dylib ./cmd/libznn

# Windows (MinGW-w64)
CGO_ENABLED=1 go build -trimpath -buildmode=c-shared -o ./bin/libznn.dll ./cmd/libznn
```

## Pre-Built Release Artifacts

Tagged releases (`v*`) and Early Beta builds publish platform archives and a `SHA256CHECKSUMS.txt` manifest on [GitHub Releases](https://github.com/zenon-network/go-zenon/releases). `go-zenon-v1` releases are `v0.1.0` and later; `v0.0.x` releases are the original `go-zenon`. The `v0.1.0-rc1` and `v0.1.0-rc2` pre-releases are in the [previous repository](https://github.com/zenon-network/go-zenon-v1/releases):

| Target | Daemon Archive | Shared Library Archive |
|---|---|---|
| Linux `amd64` | `znnd-linux-amd64.tar.gz` | `libznn-linux-amd64.tar.gz` |
| Linux `arm64` | `znnd-linux-arm64.tar.gz` | `libznn-linux-arm64.tar.gz` |
| macOS `arm64` | `znnd-darwin-arm64.tar.gz` | `libznn-darwin-arm64.tar.gz` |
| macOS `amd64` | `znnd-darwin-amd64.tar.gz` | `libznn-darwin-amd64.tar.gz` |
| macOS Universal (`lipo`) | `znnd-darwin-universal.tar.gz` | `libznn-darwin-universal.tar.gz` |
| Windows `amd64` | `znnd-windows-amd64.zip` | `libznn-windows-amd64.zip` |

Always verify downloaded archives against `SHA256CHECKSUMS.txt` before executing:

```bash
shasum -a 256 -c SHA256CHECKSUMS.txt --ignore-missing
```
