#!/bin/sh
# Build the v0.0.10 devnet image (go-zenon-devnet:v0.0.10) from the OFFICIAL
# v0.0.10 release binary (zenon-network/go-zenon-releases, GPG-verified) plus
# this repository's docker/devnet directory, so a v0.0.10 node runs with
# exactly the devnet constants of the dev image (test plan L5: "Both images
# need the same devnet constants").
#
#   test/devnet/build-image-v0010.sh /path/to/znnd <expected-sha256>
#
# The official binary is dynamically linked against glibc (xgo build), so
# the base is debian:trixie-slim, not the alpine of build-image.sh. wget is
# installed so test/devnet/mixed-check.py can query the node through
# docker exec the same way smoke.py does for the alpine image.
set -eu
BIN="${1:?usage: build-image-v0010.sh <znnd-binary> <expected-sha256>}"
WANT="${2:?usage: build-image-v0010.sh <znnd-binary> <expected-sha256>}"
IMAGE="${IMAGE:-go-zenon-devnet:v0.0.10}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
CTX="$(mktemp -d)"
trap 'rm -rf "$CTX"' EXIT
# Check the exact staged bytes Docker will copy, not a replaceable source path.
cp "$BIN" "$CTX/znnd"
GOT="$(sha256sum "$CTX/znnd" | awk '{print $1}')"
[ "$GOT" = "$WANT" ] || { echo "sha256 mismatch in staged binary: got $GOT, want $WANT" >&2; exit 1; }
cp -R "$ROOT/docker/devnet" "$CTX/devnet"
cat > "$CTX/Dockerfile" <<'DOCKER'
FROM debian:trixie-slim
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends wget ca-certificates >/dev/null \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /root
RUN mkdir -p /root/.znn
COPY znnd /usr/local/bin/znnd
COPY devnet /devnet
COPY devnet/entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh /usr/local/bin/znnd
EXPOSE 35995 35997 35998
ENTRYPOINT ["/entrypoint.sh"]
DOCKER
docker build -q -t "$IMAGE" "$CTX"
echo "image $IMAGE built from $BIN"
sha256sum "$CTX/znnd"
docker run --rm --entrypoint znnd "$IMAGE" version | grep -E 'Version|Commit'
