#!/bin/sh
# Collect evidence and remove the L5 chain. Usage: mixed-down.sh <new-log-dir>
set -eu
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
COMPOSE_PROJECT_NAME=znnd-devnet-l5
DEVNET_EXPECT_PROJECT=znnd-devnet-l5
export COMPOSE_PROJECT_NAME DEVNET_EXPECT_PROJECT
L5_ASSETS="${L5_ASSETS:-$ROOT/build/l5-devnet}"
case "$L5_ASSETS" in /*) ;; *) L5_ASSETS="$ROOT/$L5_ASSETS" ;; esac
export L5_ASSETS
DEVNET_GENESIS="$L5_ASSETS/genesis.json"
export DEVNET_GENESIS
DEVNET_NODES="pillar rpc pillar2 pillar3 observer pillar4 pillar5 pillar6 pillar7 pillar8 pillar9 pillar10"
DEVNET_PINS="${DEVNET_PINS:-$ROOT/build/devnet-pins-l5}"
DEVNET_COMPOSE_EXTRA="test/devnet/compose.mixed.yml"
export DEVNET_NODES DEVNET_PINS DEVNET_COMPOSE_EXTRA
exec test/devnet/down.sh "$@"
