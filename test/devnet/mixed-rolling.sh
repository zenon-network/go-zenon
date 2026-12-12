#!/bin/sh
# X-3: start twelve pillars on official v0.0.10, then replace each with the
# current dev image on the same volume. Every intermediate and the final check
# must pass; a written final.json is not itself a PASS.
# Usage: mixed-rolling.sh <new-empty-evidence-dir>
set -eu
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
COMPOSE_PROJECT_NAME=znnd-devnet-l5
export COMPOSE_PROJECT_NAME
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
current_height() {
  docker exec "$1" wget -qO- -T 10 --post-data '{"jsonrpc":"2.0","id":1,"method":"stats.syncInfo","params":[]}' \
    --header 'Content-Type: application/json' http://localhost:35997 |
    python3 -c 'import json,sys; r=json.load(sys.stdin); h=r["result"]["currentHeight"]; assert type(h) is int and h >= 1; print(h)'
}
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
# Formation is not steady-state cadence: observed startup gaps end by height 4.
# Exempt only pairs before height 5; producer coverage and chain agreement still
# cover the complete 60-row baseline, and every later gap remains fatal.
check "$OUT/step0-all-v0010.json" "" "$NODES" 5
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
  old_id="$(docker inspect -f '{{.Id}}' "$c")"
  last_before="$(current_height "$c")"
  # Archive and prove the complete old container generation before recreation.
  # On any failure the old stopped container, volume and pin stay in place.
  docker stop "$c" >/dev/null
  old_restarts="$(docker inspect -f '{{.RestartCount}}' "$c")"
  [ "$old_restarts" = 0 ] || { echo "mixed-rolling: $c restarted unexpectedly before replacement; preserving it" >&2; exit 1; }
  docker logs "$c" > "$OUT/step$i-$svc.previous.stdout" 2>&1
  docker cp "$c:/root/.znn/log" "$OUT/step$i-$svc.previous-logdir" >/dev/null
  python3 - "$OUT/step$i-$svc.previous-logdir" "$OUT/step$i-$svc.previous.stdout" \
    "$PINS/$c.pin" "$old_id" "$old_restarts" "$OUT/step$i-$svc.previous.log" <<'ARCHIVE'
import datetime, os, re, sys
logdir, stdout_path, pin_path, old_id, restarts, joined_path = sys.argv[1:]
pins = {}
with open(pin_path) as f:
    for line in f:
        key, sep, value = line.rstrip("\n").partition("=")
        if sep:
            pins[key] = value
if pins.get("id") != old_id or not pins.get("start"):
    sys.exit("old pin does not match the stopped container or lacks its first start")
names = os.listdir(logdir)
segments = sorted(f for f in names if re.fullmatch(r"zenon-.+\.log", f))
if "zenon.log" not in names:
    sys.exit("the archived log directory has no zenon.log")
logstarts = []
log_zone = None
first = True
with open(joined_path, "wb") as joined:
    for name in segments + ["zenon.log"]:
        with open(os.path.join(logdir, name), "rb") as src:
            for raw_line in src:
                joined.write(raw_line)
                line = raw_line.decode("utf-8", "replace")
                if first:
                    first = False
                    if 'msg="using znnd config"' not in line:
                        sys.exit("the joined old log does not begin with its first znnd start")
                if 'msg="using znnd config"' not in line:
                    continue
                m = re.match(r"t=(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)([+-]\d{4}) ", line)
                if not m:
                    sys.exit("cannot read a start timestamp in the archived log")
                if log_zone is None:
                    log_zone = m.group(2)
                logstarts.append(datetime.datetime.strptime(m.group(1) + m.group(2), "%Y-%m-%dT%H:%M:%S%z"))
if log_zone is None:
    sys.exit("the archived log has no znnd start line")
starts, raw = [], []
with open(stdout_path, "rb") as f:
    for raw_line in f:
        line = raw_line.decode("utf-8", "replace")
        m = re.match(r"current time is (\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)\s*$", line)
        if m:
            raw.append(m.group(1))
            starts.append(datetime.datetime.strptime(m.group(1) + log_zone, "%Y-%m-%d %H:%M:%S%z"))
if not starts or raw[0] != pins["start"]:
    sys.exit("the archived output does not begin with the pinned first start")
if restarts != "0":
    sys.exit("the retired generation had an unexpected restart")
if len(starts) != 1 or len(logstarts) != 1:
    sys.exit("a normal retired generation must have exactly one reconciled start")
for index, (printed, logged) in enumerate(zip(starts, logstarts), 1):
    if abs((printed - logged).total_seconds()) > 5:
        sys.exit("old output/log start %d differs by more than five seconds" % index)
ARCHIVE
  log "step $i: archived and reconciled old $svc generation at last reported height $last_before"
  # The reference must catch up through the stopped node's last reported height
  # before its frontier becomes the production boundary for the replacement.
  sleep 12
  ref=rpc; [ "$svc" != rpc ] || ref=observer
  ref="znnd-devnet-$ref"
  deadline=$(( $(date +%s) + 180 ))
  while :; do
    if ref_height="$(current_height "$ref")" && [ "$ref_height" -ge "$last_before" ]; then
      boundary="$ref_height"
      break
    fi
    [ "$(date +%s)" -lt "$deadline" ] || { echo "mixed-rolling: $ref did not reach stopped height $last_before" >&2; exit 1; }
    sleep 2
  done
  case "$boundary" in ''|*[!0-9]*) echo "mixed-rolling: invalid post-stop boundary $boundary" >&2; exit 1 ;; esac
  set_image "$svc" "$DEV_IMAGE"
  compose up --no-deps --no-start --no-build --force-recreate "$svc" >/dev/null
  got_id="$(docker inspect -f '{{.Image}}' "$c")"
  [ "$got_id" = "$DEV_ID" ] || { echo "mixed-rolling: $c runs image $got_id, want $DEV_ID" >&2; exit 1; }
  volume="$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/root/.znn"}}{{.Name}}{{end}}{{end}}' "$c")"
  [ -n "$volume" ] || { echo "mixed-rolling: $c has no chain volume" >&2; exit 1; }
  docker run --rm --network none --read-only --entrypoint rm \
    -v "$volume":/data "$DEV_ID" -rf /data/log
  mv "$PINS/$c.pin" "$OUT/step$i-$svc.previous.pin"
  docker start "$c" >/dev/null
  DEVNET_PINS="$PINS" test/devnet/pin-start.sh "$svc" >/dev/null
  RESTART_END="$(date +%s)"
  new_id="$(docker inspect -f '{{.Id}}' "$c")"
  printf '%s\t%s\t%s\t%s\n' "$svc" "$new_id" "$got_id" "$DEV_SHA" >> "$OUT/upgraded-containers.tsv"
  python3 test/devnet/mixed-check.py --exec wait-sync --node "$svc" --deadline 600 >> "$OUT/events.log" 2>&1
  python3 test/devnet/mixed-check.py --exec wait-producer --node "$svc" \
    --after-height "$boundary" --after-timestamp "$RESTART_END" --deadline 420 >> "$OUT/events.log" 2>&1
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
