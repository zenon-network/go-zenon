#!/bin/sh
# X-3: start twelve pillars on official v0.0.10, then replace each with the
# current dev image on the same volume. Every intermediate and the final check
# must pass; a written final.json is not itself a PASS.
# Usage: mixed-rolling.sh <new-empty-evidence-dir>
set -eu
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
OUT="${1:?usage: test/devnet/mixed-rolling.sh <new-empty-evidence-dir>}"
case "$OUT" in /*) ;; *) OUT="$ROOT/$OUT" ;; esac
mkdir -p "$OUT"
[ -z "$(ls -A "$OUT")" ] || { echo "mixed-rolling: $OUT is not empty" >&2; exit 1; }
NODES="pillar rpc pillar2 pillar3 observer pillar4 pillar5 pillar6 pillar7 pillar8 pillar9 pillar10"
L5_ASSETS="${L5_ASSETS:-$ROOT/build/l5-devnet}"
case "$L5_ASSETS" in /*) ;; *) L5_ASSETS="$ROOT/$L5_ASSETS" ;; esac
DEVNET_GENESIS="$L5_ASSETS/genesis.json"
DEV_IMAGE="${DEV_IMAGE:-go-zenon-devnet:latest}"
V0010_IMAGE="${V0010_IMAGE:-go-zenon-devnet:v0.0.10}"
DEV_COMMIT="${DEV_COMMIT:-$(git rev-parse HEAD)}"
PINS="${DEVNET_PINS:-$ROOT/build/devnet-pins-l5}"
export L5_ASSETS DEVNET_GENESIS DEV_COMMIT DEV_IMAGE V0010_IMAGE
DEV_ID="$(docker image inspect -f '{{.Id}}' "$DEV_IMAGE")"
DEV_SHA="$(sha256sum "$ROOT/build/linux/znnd" | cut -d' ' -f1)"
IMAGE_SHA="$(docker run --rm --entrypoint sha256sum "$DEV_IMAGE" /usr/local/bin/znnd | cut -d' ' -f1)"
[ "$IMAGE_SHA" = "$DEV_SHA" ] || { echo "mixed-rolling: dev image binary does not match build/linux/znnd" >&2; exit 1; }
printf 'devCommit=%s\ndevImage=%s\ndevImageId=%s\ndevZnndSha256=%s\n' "$DEV_COMMIT" "$DEV_IMAGE" "$DEV_ID" "$DEV_SHA" > "$OUT/dev-build.txt"

log() { echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) $*" | tee -a "$OUT/events.log"; }
assert_ok() { python3 test/devnet/mixed-check.py verdict "$1"; }
set_image() {
  var="$(printf '%s_IMAGE' "$1" | tr 'a-z' 'A-Z')"
  eval "$var=\"$2\""
  export "$var"
}
compose() { docker compose -f docker-compose.yml -f test/devnet/compose.mixed.yml "$@"; }
check() {
  file="$1"; dev="$2"; old="$3"; gap_after="$4"
  if [ -n "${RESTART_NODE:-}" ]; then
    python3 test/devnet/mixed-check.py --exec check --window 60 --dev-nodes "$dev" --v0010-nodes "$old" \
      --gap-after-height "$gap_after" --restart-node "$RESTART_NODE" --restart-start "$RESTART_START" --restart-end "$RESTART_END" > "$file"
  else
    python3 test/devnet/mixed-check.py --exec check --window 60 --dev-nodes "$dev" --v0010-nodes "$old" \
      --gap-after-height "$gap_after" > "$file"
  fi
  assert_ok "$file"
  LAST_HEIGHT="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["commonHeight"])' "$file")"
}

for n in $NODES; do set_image "$n" "$V0010_IMAGE"; done
MIXED_START=all-v0010 DEV_IMAGE="$DEV_IMAGE" V0010_IMAGE="$V0010_IMAGE" DEV_COMMIT="$DEV_COMMIT" \
  L5_ASSETS="$L5_ASSETS" DEVNET_PINS="$PINS" test/devnet/mixed-up.sh "$OUT/start-manifest.json" >> "$OUT/events.log" 2>&1
log "all twelve nodes started on official v0.0.10"
python3 test/devnet/mixed-check.py --exec wait --height 60 --deadline 1200 >> "$OUT/events.log" 2>&1
check "$OUT/step0-all-v0010.json" "" "$NODES" 0
log "baseline PASS: twelve v0.0.10 producers at height $LAST_HEIGHT"

upgraded=""
remaining="$NODES"
i=0
for svc in $NODES; do
  i=$((i + 1))
  log "step $i: replace $svc with dev $DEV_COMMIT"
  c="znnd-devnet-$svc"
  RESTART_NODE="$svc"
  RESTART_START="$(date +%s)"
  # Archive the complete old container generation before recreation. The new
  # generation gets a fresh log directory only after that archive succeeds,
  # so down.sh can still reconcile stdout, logs and pins per container.
  docker stop "$c" >/dev/null
  docker logs "$c" > "$OUT/step$i-$svc.previous.stdout" 2>&1
  docker cp "$c:/root/.znn/log" "$OUT/step$i-$svc.previous-logdir" >/dev/null
  # Let any already-gossipped old-generation production arrive, then take the
  # boundary while this producer is stopped. Only the new process can be
  # credited with a canonical production after this height.
  sleep 12
  ref=rpc; [ "$svc" != rpc ] || ref=observer
  boundary="$(docker exec "znnd-devnet-$ref" wget -qO- -T 10 --post-data '{"jsonrpc":"2.0","id":1,"method":"stats.syncInfo","params":[]}' --header 'Content-Type: application/json' http://localhost:35997 | python3 -c 'import json,sys; print(json.load(sys.stdin)["result"]["currentHeight"])')"
  case "$boundary" in ''|*[!0-9]*) echo "mixed-rolling: invalid post-stop boundary $boundary" >&2; exit 1 ;; esac
  set_image "$svc" "$DEV_IMAGE"
  compose up --no-deps --no-start --no-build --force-recreate "$svc" >/dev/null
  got_id="$(docker inspect -f '{{.Image}}' "$c")"
  [ "$got_id" = "$DEV_ID" ] || { echo "mixed-rolling: $c runs image $got_id, want $DEV_ID" >&2; exit 1; }
  volume="$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/root/.znn"}}{{.Name}}{{end}}{{end}}' "$c")"
  [ -n "$volume" ] || { echo "mixed-rolling: $c has no chain volume" >&2; exit 1; }
  docker run --rm -v "$volume":/data alpine:latest rm -rf /data/log
  mv "$PINS/$c.pin" "$OUT/step$i-$svc.previous.pin"
  docker start "$c" >/dev/null
  DEVNET_PINS="$PINS" test/devnet/pin-start.sh "$svc" >/dev/null
  RESTART_END="$(date +%s)"
  new_id="$(docker inspect -f '{{.Id}}' "$c")"
  printf '%s\t%s\t%s\t%s\n' "$svc" "$new_id" "$got_id" "$DEV_SHA" >> "$OUT/upgraded-containers.tsv"
  python3 test/devnet/mixed-check.py --exec wait-sync --node "$svc" --deadline 600 >> "$OUT/events.log" 2>&1
  python3 test/devnet/mixed-check.py --exec wait-producer --node "$svc" --after-height "$boundary" --deadline 420 >> "$OUT/events.log" 2>&1
  python3 test/devnet/mixed-check.py --exec wait --height "$((boundary + 2))" --deadline 300 >> "$OUT/events.log" 2>&1

  upgraded="$upgraded $svc"
  next=""
  for n in $remaining; do [ "$n" = "$svc" ] || next="$next $n"; done
  remaining="$next"
  check "$OUT/step$i-$svc.json" "$upgraded" "$remaining" "$LAST_HEIGHT"
  RESTART_NODE=""
  log "step $i PASS: $svc on dev and producing after stopped-boundary $boundary; one chain and all twelve producers"
done

python3 test/devnet/mixed-check.py --exec wait --height "$((LAST_HEIGHT + 2))" --deadline 300 >> "$OUT/events.log" 2>&1
check "$OUT/final.json" "$NODES" "" "$LAST_HEIGHT"
log "rolling upgrade PASS: all twelve nodes on dev, advancing height $LAST_HEIGHT, final verdict checked (evidence $OUT)"
