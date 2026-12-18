#!/bin/sh
# Start a fresh L5 network: twelve elected pillars, six on this checkout's dev
# image and six on the official v0.0.10 image. Assets and evidence are external
# to the committed source. Usage: mixed-up.sh [manifest.json]
set -eu
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
# L5 never inherits the checkout's stock Compose project.
COMPOSE_PROJECT_NAME=znnd-devnet-l5
export COMPOSE_PROJECT_NAME
NODES="pillar rpc pillar2 pillar3 observer pillar4 pillar5 pillar6 pillar7 pillar8 pillar9 pillar10"
DEV_NODES="pillar rpc pillar3 pillar4 pillar5 pillar6"
V0010_NODES="pillar2 observer pillar7 pillar8 pillar9 pillar10"
START="${MIXED_START:-mixed}"
case "$START" in
  mixed) ;;
  all-v0010) DEV_NODES=""; V0010_NODES="$NODES" ;;
  *) echo "mixed-up: MIXED_START must be mixed or all-v0010" >&2; exit 2 ;;
esac
L5_ASSETS="${L5_ASSETS:-$ROOT/build/l5-devnet}"
case "$L5_ASSETS" in /*) ;; *) L5_ASSETS="$ROOT/$L5_ASSETS" ;; esac
export L5_ASSETS
DEV_IMAGE="${DEV_IMAGE:-go-zenon-devnet:latest}"
V0010_IMAGE="${V0010_IMAGE:-go-zenon-devnet:v0.0.10}"
DEV_COMMIT="${DEV_COMMIT:-$(git rev-parse HEAD)}"
V0010_SHA256="${V0010_SHA256:-8c6c2bad66a632be9ae67d53c4cceffab5b2422ae800bd9cfe1ee4315beacd66}"
PINS="${DEVNET_PINS:-$ROOT/build/devnet-pins-l5}"
MANIFEST="${1:-}"

# Generation is idempotent; --force is deliberately never implied here.
go run ./cmd/devnet-keygen --topology=l5 --out="$L5_ASSETS"
go run ./cmd/devnet-keygen --topology=l5 --verify-genesis="$L5_ASSETS/genesis.json"
DEVNET_GENESIS="$L5_ASSETS/genesis.json"
export DEVNET_GENESIS DEV_COMMIT

for n in $DEV_NODES; do
  var="$(printf '%s_IMAGE' "$n" | tr 'a-z' 'A-Z')"
  eval "$var=\"$DEV_IMAGE\""
  export "$var"
done
for n in $V0010_NODES; do
  var="$(printf '%s_IMAGE' "$n" | tr 'a-z' 'A-Z')"
  eval "$var=\"$V0010_IMAGE\""
  export "$var"
done
DEV_ID="$(docker image inspect -f '{{.Id}}' "$DEV_IMAGE")"
V10_ID="$(docker image inspect -f '{{.Id}}' "$V0010_IMAGE")"
[ -f "$ROOT/build/linux/znnd" ] || { echo "mixed-up: build/linux/znnd missing; run IMAGE=$DEV_IMAGE test/devnet/build-image.sh" >&2; exit 1; }
DEV_SHA="$(sha256sum "$ROOT/build/linux/znnd" | cut -d' ' -f1)"
DEV_IMAGE_SHA="$(docker run --rm --entrypoint sha256sum "$DEV_IMAGE" /usr/local/bin/znnd | cut -d' ' -f1)"
V10_IMAGE_SHA="$(docker run --rm --entrypoint sha256sum "$V0010_IMAGE" /usr/local/bin/znnd | cut -d' ' -f1)"
[ "$DEV_IMAGE_SHA" = "$DEV_SHA" ] || { echo "mixed-up: dev image znnd does not match build/linux/znnd" >&2; exit 1; }
[ "$V10_IMAGE_SHA" = "$V0010_SHA256" ] || { echo "mixed-up: v0.0.10 image is not the official release binary" >&2; exit 1; }
GENESIS_SHA="$(sha256sum "$DEVNET_GENESIS" | cut -d' ' -f1)"
# Genesis construction emits account-block logs on stdout; the last line is the
# hash. Check the generator separately from tail, and validate before any chain
# operation, so a failed helper can never authorize a fresh start.
GENESIS_OUTPUT="$(go run ./test/devnet/genesishash "$DEVNET_GENESIS")"
GENESIS_MOMENTUM="$(printf '%s\n' "$GENESIS_OUTPUT" | tail -1)"
case "$GENESIS_MOMENTUM" in
  ''|*[!0-9a-f]*) echo "mixed-up: genesishash returned no lowercase-hex hash" >&2; exit 1 ;;
esac
[ "${#GENESIS_MOMENTUM}" -eq 64 ] || { echo "mixed-up: genesis hash has ${#GENESIS_MOMENTUM} characters, want 64" >&2; exit 1; }
[ "$GENESIS_MOMENTUM" != "0000000000000000000000000000000000000000000000000000000000000000" ] || { echo "mixed-up: genesis hash is zero" >&2; exit 1; }

# Fixed znnd-devnet-* names are a deliberate single-devnet lock. Startup is
# intentionally non-destructive: a complete old L5 run must go through
# mixed-down.sh, while --partial preserves and clears a failed initial start.
# A stock/foreign run is never stopped or removed by this script.
for n in $NODES syncnode explorer; do
  c="znnd-devnet-$n"
  if owner="$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' "$c" 2>&1)"; then
    if [ "$owner" != "$COMPOSE_PROJECT_NAME" ]; then
      echo "mixed-up: $c belongs to project '$owner', not '$COMPOSE_PROJECT_NAME'; leaving it untouched" >&2
      exit 1
    fi
    echo "mixed-up: $c is an existing L5 container; use mixed-down.sh <dir>, or mixed-down.sh --partial <dir> after failed initial provisioning" >&2
    exit 1
  else
    case "$owner" in
      *"No such object"*|*"No such container"*|*"no such object"*|*"no such container"*) ;;
      *) echo "mixed-up: cannot inspect $c: $owner" >&2; exit 1 ;;
    esac
  fi
done
PROJECT="$(docker compose -f docker-compose.yml -f test/devnet/compose.mixed.yml config --format json | python3 -c 'import json,sys; print(json.load(sys.stdin)["name"])')"
[ "$PROJECT" = "$COMPOSE_PROJECT_NAME" ] || { echo "mixed-up: Compose resolved project $PROJECT, want $COMPOSE_PROJECT_NAME" >&2; exit 1; }
for n in $NODES; do
  if docker volume inspect "${PROJECT}_${n}-data" >/dev/null 2>&1; then
    echo "mixed-up: volume ${PROJECT}_${n}-data survives; use mixed-down.sh <dir>, or mixed-down.sh --partial <dir> after failed initial provisioning" >&2
    exit 1
  fi
done
mkdir -p "$PINS"
for n in $NODES syncnode; do rm -f "$PINS/znnd-devnet-$n.pin"; done

docker compose -f docker-compose.yml -f test/devnet/compose.mixed.yml up -d --no-build $NODES
for n in $NODES; do
  DEVNET_PINS="$PINS" test/devnet/pin-start.sh "$n" >/dev/null
done

rpc() { docker exec "znnd-devnet-$1" wget -qO- -T 5 --post-data "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"$2\",\"params\":$3}" --header 'Content-Type: application/json' http://localhost:35997 2>/dev/null; }
field() { python3 -c '
import json, sys
r = json.load(sys.stdin)
if not isinstance(r, dict) or r.get("error") is not None or "result" not in r: sys.exit(1)
r = r["result"]
for k in sys.argv[1:]: r = r[int(k)] if isinstance(r, list) else r[k]
if isinstance(r, (dict, list)) or r is None or isinstance(r, bool): sys.exit(1)
print(r)' "$@" 2>/dev/null; }

deadline=$(( $(date +%s) + 240 ))
for n in $NODES; do
  until rpc "$n" stats.processInfo '[]' | field version >/dev/null; do
    [ "$(date +%s)" -lt "$deadline" ] || { echo "mixed-up: $n did not answer RPC; see docker logs znnd-devnet-$n" >&2; exit 1; }
    sleep 2
  done
done

REPORT="${MANIFEST:-$ROOT/build/l5-manifest.json}"
TMP="$ROOT/build/l5-manifest.tsv"
: > "$TMP"
for n in $NODES; do
  c="znnd-devnet-$n"
  case " $DEV_NODES " in *" $n "*) kind=dev; want_id="$DEV_ID"; want_sha="$DEV_SHA" ;; *) kind=v0.0.10; want_id="$V10_ID"; want_sha="$V0010_SHA256" ;; esac
  got_id="$(docker inspect -f '{{.Image}}' "$c")"
  [ "$got_id" = "$want_id" ] || { echo "mixed-up: $c image $got_id, want $want_id" >&2; exit 1; }
  got_sha="$(docker exec "$c" sha256sum /usr/local/bin/znnd | cut -d' ' -f1)"
  [ "$got_sha" = "$want_sha" ] || { echo "mixed-up: $c znnd sha256 $got_sha, want $want_sha" >&2; exit 1; }
  got_genesis="$(docker exec "$c" sha256sum /root/.znn/genesis.json | cut -d' ' -f1)"
  [ "$got_genesis" = "$GENESIS_SHA" ] || { echo "mixed-up: $c has wrong genesis" >&2; exit 1; }
  first="$(rpc "$n" ledger.getMomentumsByHeight '[1,1]')"
  got_momentum="$(printf '%s' "$first" | field list 0 hash)" || { echo "mixed-up: $n has no genesis momentum" >&2; exit 1; }
  [ "$got_momentum" = "$GENESIS_MOMENTUM" ] || { echo "mixed-up: $n genesis $got_momentum, want $GENESIS_MOMENTUM" >&2; exit 1; }
  frontier="$(rpc "$n" ledger.getFrontierMomentum '[]')"
  fh="$(printf '%s' "$frontier" | field height)"
  fx="$(printf '%s' "$frontier" | field hash)"
  case "$fh" in ''|*[!0-9]*) echo "mixed-up: $n has invalid frontier height $fh" >&2; exit 1 ;; esac
  [ "$fh" -ge 1 ] && [ "$fh" -le 30 ] || { echo "mixed-up: $n starts at old-chain height $fh" >&2; exit 1; }
  own="$(rpc "$n" ledger.getMomentumsByHeight "[$fh,1]")"
  [ "$(printf '%s' "$own" | field list 0 hash)" = "$fx" ] || { echo "mixed-up: $n frontier is not its own served momentum" >&2; exit 1; }
  parent="$(printf '%s' "$frontier" | field previousHash)"
  if [ "$fh" = 1 ]; then
    [ "$fx" = "$GENESIS_MOMENTUM" ] && [ "$parent" = "0000000000000000000000000000000000000000000000000000000000000000" ] || { echo "mixed-up: $n has an invalid genesis frontier" >&2; exit 1; }
  else
    below="$(rpc "$n" ledger.getMomentumsByHeight "[$((fh - 1)),1]")"
    [ "$(printf '%s' "$below" | field list 0 hash)" = "$parent" ] || { echo "mixed-up: $n frontier does not link to height $((fh - 1))" >&2; exit 1; }
  fi
  info="$(rpc "$n" stats.processInfo '[]')"
  version="$(printf '%s' "$info" | field version)"
  commit="$(printf '%s' "$info" | field commit)"
  if [ "$kind" = dev ]; then
    [ "$commit" = "$DEV_COMMIT" ] && [ "$version" != "v0.0.10" ] || { echo "mixed-up: $n is not the expected dev build: $info" >&2; exit 1; }
  else
    [ "$version" = "v0.0.10" ] && [ -z "$commit" ] || { echo "mixed-up: $n is not official v0.0.10: $info" >&2; exit 1; }
  fi
  cid="$(docker inspect -f '{{.Id}}' "$c")"
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$n" "$kind" "$cid" "$got_id" "$got_sha" "$version" "$commit" >> "$TMP"
done
mkdir -p "$(dirname "$REPORT")"
python3 - "$TMP" "$REPORT" "$DEVNET_GENESIS" "$GENESIS_SHA" "$GENESIS_MOMENTUM" "$DEV_COMMIT" "$DEV_IMAGE" "$DEV_ID" "$DEV_SHA" "$V0010_IMAGE" "$V10_ID" "$V0010_SHA256" <<'PY'
import json, sys
rows, out, genesis, genesis_sha, genesis_momentum, dev_commit, dev_image, dev_id, dev_sha, old_image, old_id, old_sha = sys.argv[1:]
nodes = []
with open(rows) as f:
    for line in f:
        name, kind, cid, image, binary, version, commit = line.rstrip("\n").split("\t")
        nodes.append({"node": name, "kind": kind, "container": cid, "image": image,
                      "znndSha256": binary, "version": version, "commit": commit})
report = {"topology": "l5", "nodes": nodes, "genesis": genesis,
          "genesisSha256": genesis_sha, "genesisMomentum": genesis_momentum,
          "devCommit": dev_commit,
          "devBuild": {"image": dev_image, "imageId": dev_id, "znndSha256": dev_sha},
          "v0010Build": {"image": old_image, "imageId": old_id, "znndSha256": old_sha}}
with open(out, "w") as f:
    json.dump(report, f, indent=2)
    f.write("\n")
PY
rm -f "$TMP"
echo "L5 devnet up ($START): $DEV_NODES | $V0010_NODES"
echo "  assets: $L5_ASSETS"
echo "  manifest: $REPORT"
echo "  next: L5_ASSETS='$L5_ASSETS' DEVNET_GENESIS='$DEVNET_GENESIS' DEV_COMMIT='$DEV_COMMIT' python3 test/devnet/mixed-check.py --exec wait --height 60"
