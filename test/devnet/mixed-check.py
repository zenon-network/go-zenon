#!/usr/bin/env python3
"""Checks for the twelve-pillar mixed-version devnet (test-plan L5).

Subcommands:
  wait --height N             wait for the dev rpc node to reach N
  wait-sync --node NAME      wait for one node to rejoin the frontier
  wait-producer --node NAME --after-height H
                             wait for NAME's producer after historical height H
  check                      one chain, all twelve producers, sync state,
                             container health and the expected version split
  diff                       X-2 selected read-only RPC comparison (dev rpc
                             versus official-v0.0.10 observer; not complete
                             RPC coverage)
  soak --minutes M           repeated checks plus an optional traffic command

The default split is six dev producers (pillar, rpc, pillar3, pillar4..6) and
six official-v0.0.10 producers (pillar2, observer, pillar7..10). Rolling X-3
passes explicit --dev-nodes/--v0010-nodes sets as it upgrades the network.
Only the Python standard library is used.
"""
import argparse
import hashlib
import json
import math
import os
import re
import signal
import subprocess
import sys
import tempfile
import time
import urllib.request

NODES = [
    "pillar", "rpc", "pillar2", "pillar3", "observer", "pillar4",
    "pillar5", "pillar6", "pillar7", "pillar8", "pillar9", "pillar10",
]
DEFAULT_DEV = ["pillar", "rpc", "pillar3", "pillar4", "pillar5", "pillar6"]
DEFAULT_V0010 = [n for n in NODES if n not in DEFAULT_DEV]
ASSETS = os.environ.get("L5_ASSETS", os.path.join(os.getcwd(), "build", "l5-devnet"))
GENESIS = os.environ.get("DEVNET_GENESIS", os.path.join(ASSETS, "genesis.json"))

GETTERS = [
    ("embedded.pillar.getAll", [0, 20]),
    ("embedded.pillar.getQsrRegistrationCost", []),
    ("embedded.plasma.get", ["z1qp3yph55qgresyytz83anynr2f4z39x2z3ej3e"]),
    ("embedded.plasma.getVariables", []),
    ("embedded.token.getAll", [0, 10]),
    ("embedded.sentinel.getAllActive", [0, 10]),
    ("embedded.stake.getEntriesByAddress", ["z1qp3yph55qgresyytz83anynr2f4z39x2z3ej3e", 0, 10]),
    ("embedded.spork.getAll", [0, 20]),
    # getAccountInfoByAddress includes uncommitted account-pool state. Do not
    # compare the traffic address while a driver may be sending from it.
    ("ledger.getMomentumsByHeight", None),  # fixed common-height range in cmd_diff
    ("stats.osInfo", []),
    ("stats.networkInfo", []),
]
EXCLUDED_FIELDS = {
    "embedded.plasma.get": {
        "currentPlasma": "available plasma subtracts node-local unconfirmed account blocks",
    },
}
NODE_LOCAL_ROOT_FIELDS = {
    "stats.osInfo": {
        "os", "platform", "platformFamily", "platformVersion",
        "kernelVersion", "memoryTotal", "memoryFree", "numCPU",
        "numGoroutine",
    },
    "stats.networkInfo": {"numPeers", "peers", "self"},
    "embedded.plasma.get": set(EXCLUDED_FIELDS["embedded.plasma.get"]),
}
PILLAR_CACHE_FIELDS = {"currentStats", "rank", "weight"}
MOMENTUM_DEV_FIELDS = {"nextWorkPrice", "nextFusionPrice"}
DRIVER_CLEANUP_TIMEOUT = 5.0
METHOD_GAPS = {"embedded.plasma.getVariables": "v0.0.10"}
EXCLUDED_GETTERS = {
    "ledger.getAccountInfoByAddress":
        "frontier account state includes node-local uncommitted account-pool blocks",
}


def rpc_url(node):
    out = subprocess.run(
        ["docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}",
         f"znnd-devnet-{node}"], capture_output=True, text=True, timeout=15)
    ip = out.stdout.strip()
    if not ip:
        raise RuntimeError(f"no container IP for {node}: {out.stderr.strip()}")
    return f"http://{ip}:35997"


def call(node, method, params=None, exec_mode=False, timeout=15):
    body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params or []})
    if exec_mode:
        out = subprocess.run(
            ["docker", "exec", f"znnd-devnet-{node}", "wget", "-qO-", "-T", str(timeout),
             "--post-data", body, "--header", "Content-Type: application/json",
             "http://localhost:35997"], capture_output=True, text=True, timeout=timeout + 5)
        if out.returncode != 0:
            raise RuntimeError(f"docker exec failed: {out.stderr.strip()}")
        return json.loads(out.stdout) if out.stdout else {"error": "empty RPC answer"}
    req = urllib.request.Request(rpc_url(node), body.encode(), {"Content-Type": "application/json"})
    return json.load(urllib.request.urlopen(req, timeout=timeout))


class RPCError(RuntimeError):
    """A JSON-RPC error whose structured code survives exception rendering."""
    def __init__(self, node, method, error):
        self.node = node
        self.method = method
        self.error = error
        self.code = error.get("code") if isinstance(error, dict) else None
        super().__init__(f"{node} {method}: {error}")


def result(node, method, params=None, exec_mode=False):
    answer = call(node, method, params, exec_mode)
    if answer.get("error") is not None:
        raise RPCError(node, method, answer["error"])
    if "result" not in answer:
        raise RuntimeError(f"{node} {method}: no result in {answer}")
    return answer["result"]


def frontier(node, exec_mode=False):
    return result(node, "stats.syncInfo", exec_mode=exec_mode)


def momentum_at(node, height, exec_mode=False):
    page = result(node, "ledger.getMomentumsByHeight", [height, 1], exec_mode) or {}
    rows = page.get("list") or []
    return rows[0] if rows else None


def momentum_history(first, last, exec_mode=False):
    """Read an inclusive range within the RPC's 1024-row page limit."""
    rows = []
    errors = []
    next_height = first
    while next_height <= last:
        count = min(1024, last - next_height + 1)
        try:
            page = result("rpc", "ledger.getMomentumsByHeight",
                          [next_height, count], exec_mode) or {}
        except Exception as e:
            errors.append(f"momentum history query at {next_height} failed: {e}")
            break
        if not isinstance(page, dict):
            errors.append(f"momentum history page at {next_height} is not an object")
            break
        part = page.get("list")
        if not isinstance(part, list):
            errors.append(f"momentum history list at {next_height} is not an array")
            break
        rows.extend(part)
        if len(part) != count:
            errors.append(f"momentum history page at {next_height} has {len(part)} rows, want {count}")
            break
        next_height += count
    return rows, errors


def restarts(node):
    out = subprocess.run(
        ["docker", "inspect", "-f", "{{.RestartCount}} {{.State.Status}} {{.State.ExitCode}}",
         f"znnd-devnet-{node}"], capture_output=True, text=True, timeout=15)
    parts = out.stdout.split()
    if out.returncode != 0 or len(parts) != 3:
        raise RuntimeError(f"cannot inspect {node}: {out.stderr.strip()}")
    return {"restartCount": int(parts[0]), "status": parts[1], "exitCode": int(parts[2])}


def expected_producers():
    with open(GENESIS) as f:
        genesis = json.load(f)
    rows = genesis.get("PillarConfig", {}).get("Pillars", [])
    producers = {p.get("BlockProducingAddress") for p in rows}
    if len(rows) != 12 or len(producers) != 12 or None in producers:
        raise RuntimeError(f"L5 genesis must name twelve distinct producers, got {len(rows)}/{len(producers)}")
    return producers


def linkage_errors(rows):
    """Check previousHash linkage across every supplied row and page join."""
    errors = []
    for previous, current in zip(rows, rows[1:]):
        if not isinstance(previous, dict) or not isinstance(current, dict):
            continue
        previous_hash = previous.get("hash")
        current_parent = current.get("previousHash")
        if not isinstance(previous_hash, str) or not previous_hash or not isinstance(current_parent, str) or not current_parent:
            errors.append(f"missing previousHash linkage at momentum height "
                          f"{current.get('height')!r}")
        elif current_parent != previous_hash:
            errors.append(f"broken previousHash linkage at momentum height "
                          f"{current.get('height')!r}")
    return errors


def production_errors(rows, expected, first_height=None, last_height=None, check_linkage=True):
    """Validate the exact requested history window, not just producer names."""
    expected = set(expected)
    counts = {}
    errors = []
    seen_hashes = {}
    heights = []
    for index, m in enumerate(rows):
        if not isinstance(m, dict):
            errors.append(f"momentum row {index} is not an object")
            heights.append(None)
            continue
        height = m.get("height")
        heights.append(height)
        if not isinstance(height, int) or isinstance(height, bool) or height < 1:
            errors.append(f"momentum row {index} has invalid height {height!r}")
        if height != 1:  # genesis has no elected producer
            address = m.get("producer")
            try:
                counts[address] = counts.get(address, 0) + 1
            except TypeError:
                errors.append(f"momentum height {height!r} has invalid producer {address!r}")
        hash_ = m.get("hash")
        if not isinstance(hash_, str) or not hash_:
            errors.append(f"momentum height {height!r} has no valid hash")
        elif hash_ in seen_hashes:
            errors.append(f"duplicate momentum hash {hash_} at heights "
                          f"{seen_hashes[hash_]!r} and {height!r}")
        else:
            seen_hashes[hash_] = height

    if first_height is None and heights and isinstance(heights[0], int) and not isinstance(heights[0], bool):
        first_height = heights[0]
    if last_height is None and first_height is not None:
        last_height = first_height + len(rows) - 1
    if first_height is None or last_height is None or last_height < first_height:
        errors.append("cannot establish the expected momentum height window")
    else:
        expected_heights = list(range(first_height, last_height + 1))
        if heights != expected_heights:
            errors.append(f"momentum heights must be exactly contiguous "
                          f"{first_height}..{last_height}; got {heights}")

    if check_linkage:
        errors.extend(linkage_errors(rows))

    actual = set(counts)
    if len(rows) < 30:
        errors.append(f"only {len(rows)} momentums, need at least one full 30-slot election tick")
    missing = sorted(expected - actual)
    extra = sorted(actual - expected, key=str)
    if missing:
        errors.append("missing producers: " + ",".join(missing))
    if extra:
        errors.append("unexpected producers: " + ",".join(str(p) for p in extra))
    return counts, missing, extra, errors


def dev_commit():
    expected = os.environ.get("DEV_COMMIT")
    if expected:
        return expected
    out = subprocess.run(["git", "rev-parse", "HEAD"], capture_output=True, text=True, timeout=10)
    if out.returncode != 0:
        raise RuntimeError("DEV_COMMIT is not set and git rev-parse HEAD failed")
    return out.stdout.strip()


def version_kind(info, expected_dev_commit):
    version = info.get("version")
    commit = info.get("commit", info.get("gitCommit", ""))
    if version == "v0.0.10" and not commit:
        return "v0.0.10"
    if commit == expected_dev_commit and version != "v0.0.10":
        return "dev"
    return "unknown"


def version_errors(kinds, dev_nodes, v0010_nodes):
    expected = {n: "dev" for n in dev_nodes}
    expected.update({n: "v0.0.10" for n in v0010_nodes})
    errors = []
    if set(expected) != set(NODES) or len(expected) != len(dev_nodes) + len(v0010_nodes):
        return ["version map must assign every node exactly once"]
    for n in NODES:
        if kinds.get(n) != expected[n]:
            errors.append(f"{n}: got {kinds.get(n)}, want {expected[n]}")
    return errors


def parse_node_set(value):
    """Accept both comma-separated and shell-style whitespace role lists."""
    return [n for n in re.split(r"[,\s]+", value.strip()) if n]


def cadence_gaps(rows, gap_after_height=None, restart_window=None):
    """Classify valid rows; restart_window is (node, start, end).

    A restart excuses only the scheduled ten-second slots missing inside its
    own interval, never an entire momentum interval that merely overlaps it.
    """
    pairs = []
    errors = []
    for index, (a, b) in enumerate(zip(rows, rows[1:])):
        valid = True
        for side, row in (("previous", a), ("next", b)):
            if not isinstance(row, dict):
                errors.append(f"cadence pair {index} {side} row is not an object")
                valid = False
                continue
            if type(row.get("height")) is not int or row["height"] < 1:
                errors.append(f"cadence pair {index} {side} height is invalid: {row.get('height')!r}")
                valid = False
            if type(row.get("timestamp")) is not int:
                errors.append(f"cadence pair {index} {side} timestamp is invalid: {row.get('timestamp')!r}")
                valid = False
        if valid:
            if b["height"] != a["height"] + 1:
                errors.append(f"cadence pair {index} is not height-contiguous")
            elif b["timestamp"] < a["timestamp"]:
                errors.append(f"cadence pair {index} moves time backwards")
            else:
                pairs.append((a, b))
    gaps = [(a["height"], b["timestamp"] - a["timestamp"]) for a, b in pairs]
    over15 = [g for g in gaps if g[1] > 15]
    over45 = [g for g in gaps if g[0] > 2 and g[1] > 45]
    allowed = []
    fatal = []
    for a, b in pairs:
        height = a["height"]
        seconds = b["timestamp"] - a["timestamp"]
        if height <= 2 or seconds <= 15:
            continue
        if gap_after_height is not None and height < gap_after_height:
            continue
        missed_count = (seconds - 1) // 10
        first_missed = a["timestamp"] + 10
        last_missed = a["timestamp"] + 10 * missed_count
        # Check coverage arithmetically before allocating details. An absurd
        # exemption is fatal rather than an unbounded list allocation.
        if (restart_window is not None and seconds % 10 == 0
                and 0 < missed_count <= 1000
                and restart_window[1] <= first_missed
                and last_missed <= restart_window[2]):
            missed_slots = list(range(first_missed, b["timestamp"], 10))
            allowed.append({"height": height, "seconds": seconds,
                            "previousTimestamp": a["timestamp"],
                            "nextTimestamp": b["timestamp"],
                            "missedSlots": missed_slots,
                            "missedSlotCount": missed_count,
                            "restartNode": restart_window[0]})
        else:
            fatal.append((height, seconds))
    return over15, over45, allowed, fatal, errors


def snapshot(window, exec_mode, dev_nodes=None, v0010_nodes=None,
             gap_after_height=None, restart_window=None, checkpoint_hash=None):
    dev_nodes = DEFAULT_DEV if dev_nodes is None else dev_nodes
    v0010_nodes = DEFAULT_V0010 if v0010_nodes is None else v0010_nodes
    fronts = {n: frontier(n, exec_mode) for n in NODES}
    heights = {n: int(f["currentHeight"]) for n, f in fronts.items()}
    # The common heights are now observed; later validation is not clock time.
    read_time = time.time()
    common = min(heights.values())

    # Comparing only the lowest frontier misses a fork among nodes that have
    # already advanced beyond it. Check every observable frontier height.
    hashes_by_height = {}
    chain_errors = []
    for height in sorted(set(heights.values()) | {common}):
        served = {}
        for n in NODES:
            if heights[n] < height:
                continue
            try:
                m = momentum_at(n, height, exec_mode)
                hash_ = m.get("hash") if isinstance(m, dict) else None
                if not hash_ or m.get("height") != height:
                    chain_errors.append(f"height {height}: {n} did not serve that momentum hash")
                    hash_ = None
            except Exception as e:
                hash_ = None
                chain_errors.append(f"height {height}: {n} momentum query failed: {e}")
            served[n] = hash_
        hashes_by_height[str(height)] = served
        present = {h for h in served.values() if h is not None}
        if len(present) > 1:
            chain_errors.append(f"height {height}: contradictory momentum hashes: {served}")
    hashes = hashes_by_height[str(common)]

    window_errors = []
    if window < 1:
        window_errors.append(f"history window must be positive, got {window}")
    if common < window:
        window_errors.append(f"common height {common} is below requested full window {window}")
    if gap_after_height is not None and gap_after_height < 0:
        window_errors.append(f"cadence checkpoint must be nonnegative, got {gap_after_height}")
    if gap_after_height is not None and gap_after_height > common:
        window_errors.append(f"cadence checkpoint {gap_after_height} exceeds common height {common}")

    first = max(1, common - window + 1)
    history_first = first
    if gap_after_height is not None and 1 <= gap_after_height < first:
        # Include the pair crossing the last accepted checkpoint.
        history_first = gap_after_height
    raw_rows, history_read_errors = momentum_history(history_first, common, exec_mode)
    rows = raw_rows[first - history_first:]
    counts, missing, extra, producer_errors = production_errors(
        rows, expected_producers(), first, common, check_linkage=False)
    history_linkage = linkage_errors(raw_rows)

    history_errors = []
    if checkpoint_hash is not None:
        if gap_after_height is None:
            history_errors.append("a checkpoint hash requires its height")
        else:
            checkpoint_rows = [m for m in raw_rows if isinstance(m, dict)
                               and m.get("height") == gap_after_height]
            if (len(checkpoint_rows) != 1
                    or checkpoint_rows[0].get("hash") != checkpoint_hash):
                history_errors.append(f"history does not contain accepted checkpoint "
                                      f"{gap_after_height} hash {checkpoint_hash}")
    common_hashes = {h for h in hashes.values() if h is not None}
    if len(common_hashes) == 1:
        common_hash = next(iter(common_hashes))
        if not raw_rows:
            history_errors.append(f"history has no row for agreed height {common} hash {common_hash}")
        else:
            last = raw_rows[-1]
            if (not isinstance(last, dict) or last.get("height") != common
                    or last.get("hash") != common_hash):
                history_errors.append(f"history does not end at agreed height {common} hash {common_hash}")
    one_chain = not chain_errors and not history_errors and not history_linkage

    # Genesis and the first two produced momentums include process startup.
    # Afterwards, gaps over 15s fail unless every missed slot belongs to the
    # recorded rolling restart interval. Cadence starts at the last checkpoint.
    big_gaps, over45_gaps, allowed_restart_gaps, fatal_gaps, cadence_errors = cadence_gaps(
        raw_rows, gap_after_height, restart_window)
    gap_errors = [f"momentum gap at height {h} is {seconds}s, over 15s"
                  for h, seconds in fatal_gaps]
    containers = {n: restarts(n) for n in NODES}
    states = {n: int(fronts[n]["state"]) for n in NODES}
    infos = {n: result(n, "stats.processInfo", exec_mode=exec_mode) for n in NODES}
    commit = dev_commit()
    kinds = {n: version_kind(infos[n], commit) for n in NODES}
    versions_bad = version_errors(kinds, dev_nodes, v0010_nodes)
    state_errors = [f"{n}: sync state is {state}, want 2"
                    for n, state in states.items() if state != 2]
    container_errors = []
    for n, r in containers.items():
        if r["status"] != "running":
            container_errors.append(f"{n}: container status is {r['status']}, want running")
        if r["restartCount"] != 0:
            container_errors.append(f"{n}: container RestartCount is {r['restartCount']}, want 0")
    errors = (window_errors + history_read_errors + chain_errors + history_errors + history_linkage
              + producer_errors + cadence_errors + gap_errors + versions_bad + state_errors + container_errors)
    return {
        "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "readTime": read_time,
        "commonHeight": common, "heights": heights, "hashes": hashes,
        "commonHash": next(iter(common_hashes)) if len(common_hashes) == 1 else None,
        "hashesByHeight": hashes_by_height, "oneChain": one_chain,
        "syncStates": states, "producers": counts,
        "producerWindow": {"from": first, "to": common, "count": len(rows),
                           "missing": missing, "extra": extra, "errors": producer_errors},
        "cadenceWindow": {"from": history_first, "to": common, "count": len(raw_rows)},
        "versions": infos, "versionKinds": kinds, "versionErrors": versions_bad,
        "expectedVersionSplit": {"dev": dev_nodes, "v0.0.10": v0010_nodes},
        "gapsOver15s": big_gaps, "gapsOver45s": over45_gaps,
        "fatalGaps": fatal_gaps, "allowedRestartGaps": allowed_restart_gaps,
        "gapAfterHeight": gap_after_height,
        "restartWindow": ({"node": restart_window[0], "start": restart_window[1],
                           "end": restart_window[2]} if restart_window else None),
        "containers": containers, "errors": errors, "ok": not errors,
    }


def cmd_check(args):
    if args.window < 1:
        print("check: --window must be positive", file=sys.stderr)
        return 2
    restart_values = (args.restart_start, args.restart_end, args.restart_node)
    if any(v is not None for v in restart_values) and not all(v is not None for v in restart_values):
        print("check: --restart-start, --restart-end and --restart-node must be used together",
              file=sys.stderr)
        return 2
    restart = None
    if all(v is not None for v in restart_values):
        if args.restart_start > args.restart_end:
            print("check: --restart-start must not exceed --restart-end", file=sys.stderr)
            return 2
        restart = (args.restart_node, args.restart_start, args.restart_end)
    snap = snapshot(args.window, args.exec, parse_node_set(args.dev_nodes),
                    parse_node_set(args.v0010_nodes), args.gap_after_height, restart)
    print(json.dumps(snap, indent=2))
    return 0 if snap["ok"] else 1


def cmd_verdict(args):
    """The single pass/fail reader used by every rolling-upgrade step."""
    with open(args.file) as f:
        report = json.load(f)
    ok = report.get("ok") is True
    print(json.dumps({"file": args.file, "ok": ok,
                      "oneChain": report.get("oneChain"),
                      "producerErrors": report.get("producerWindow", {}).get("errors"),
                      "versionErrors": report.get("versionErrors")}))
    return 0 if ok else 1


def cmd_wait(args):
    deadline = time.monotonic() + args.deadline
    while True:
        if time.monotonic() > deadline:
            print(f"wait --height {args.height}: deadline exceeded", file=sys.stderr)
            return 1
        try:
            fronts = {n: frontier(n, args.exec) for n in NODES}
            heights = {n: int(f["currentHeight"]) for n, f in fronts.items()}
            common = min(heights.values())
            # A slow successful poll is still a timeout if it ended too late.
            if time.monotonic() > deadline:
                print(f"wait --height {args.height}: deadline exceeded", file=sys.stderr)
                return 1
            if common >= args.height:
                print(f"all twelve nodes have common height {common} >= {args.height}")
                return 0
        except Exception as e:
            print(f"waiting for all twelve nodes: {e}", file=sys.stderr)
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            print(f"wait --height {args.height}: deadline exceeded", file=sys.stderr)
            return 1
        time.sleep(min(5, remaining))


def cmd_wait_sync(args):
    deadline = time.time() + args.deadline
    while True:
        try:
            f = frontier(args.node, args.exec)
            ref = frontier("rpc" if args.node != "rpc" else "observer", args.exec)
            if int(f["state"]) == 2 and abs(int(f["currentHeight"]) - int(ref["currentHeight"])) <= 1:
                print(f"{args.node} synced at {f['currentHeight']} (state 2)")
                return 0
        except Exception as e:
            print(f"waiting for {args.node}: {e}", file=sys.stderr)
        if time.time() > deadline:
            print(f"wait-sync {args.node}: deadline exceeded", file=sys.stderr)
            return 1
        time.sleep(5)


def find_producer_momentum(rows, address, after_height, after_timestamp=None):
    """Return matching production after both generation boundaries."""
    for m in rows:
        if m.get("height", 0) <= after_height or m.get("producer") != address:
            continue
        if after_timestamp is not None:
            timestamp = m.get("timestamp")
            if type(timestamp) is not int or timestamp < after_timestamp:
                continue
        return m
    return None


def cmd_wait_producer(args):
    if args.node not in NODES:
        print(f"wait-producer: unknown node {args.node}", file=sys.stderr)
        return 1
    try:
        with open(os.path.join(ASSETS, args.node, "config.json")) as f:
            address = json.load(f).get("Producer", {}).get("Address")
        if not address:
            raise RuntimeError("Producer.Address is missing")
        if address not in expected_producers():
            raise RuntimeError(f"{address} is not one of the twelve genesis producers")
    except Exception as e:
        print(f"wait-producer --node {args.node}: {e}", file=sys.stderr)
        return 1

    # Start at H+1 before the first frontier read, so a block produced just
    # before this command started is still found. Never read an unbounded page.
    source = "observer" if args.node == "rpc" else "rpc"
    next_height = args.after_height + 1
    deadline = time.time() + args.deadline
    while True:
        try:
            current = int(frontier(source, args.exec)["currentHeight"])
            while next_height <= current:
                end = min(current, next_height + 59)
                page = result(source, "ledger.getMomentumsByHeight",
                              [next_height, end - next_height + 1], args.exec) or {}
                rows = page.get("list") or []
                if [m.get("height") for m in rows] != list(range(next_height, end + 1)):
                    raise RuntimeError(f"noncontiguous canonical page at {next_height}..{end}")
                found = find_producer_momentum(rows, address, args.after_height,
                                               getattr(args, "after_timestamp", None))
                if found:
                    print(f"{args.node} produced height {found['height']} hash {found.get('hash')}")
                    return 0
                next_height = end + 1
        except Exception as e:
            print(f"waiting for {args.node} producer: {e}", file=sys.stderr)
        if time.time() > deadline:
            print(f"wait-producer --node {args.node}: no production after "
                  f"height {args.after_height} before deadline", file=sys.stderr)
            return 1
        time.sleep(5)


def normalize(obj, method=None, dev=False, path=()):
    """Suppress only documented node-local/dev-added fields at exact paths."""
    if isinstance(obj, dict):
        out = {}
        for k, v in sorted(obj.items()):
            item_path = len(path) == 2 and path[0] == "list" and isinstance(path[1], int)
            if not path and k in NODE_LOCAL_ROOT_FIELDS.get(method, set()):
                continue
            if method == "embedded.pillar.getAll" and item_path and k in PILLAR_CACHE_FIELDS:
                continue
            if (dev and method == "ledger.getMomentumsByHeight"
                    and item_path and k in MOMENTUM_DEV_FIELDS):
                continue
            out[k] = normalize(v, method, dev, path + (k,))
        return out
    if isinstance(obj, list):
        return [normalize(v, method, dev, path + (i,)) for i, v in enumerate(obj)]
    return obj


def json_equal(a, b):
    """Compare JSON values without Python's bool/int numeric coercion."""
    if type(a) is not type(b):
        return False
    if isinstance(a, dict):
        return a.keys() == b.keys() and all(json_equal(a[k], b[k]) for k in a)
    if isinstance(a, list):
        return len(a) == len(b) and all(json_equal(x, y) for x, y in zip(a, b))
    return a == b


def diff_frontiers(exec_mode):
    """Read only frontier height/hash, the stability boundary for X-2."""
    values = {}
    errors = []
    for node in ("rpc", "observer"):
        try:
            m = result(node, "ledger.getFrontierMomentum", exec_mode=exec_mode)
            height = m.get("height") if isinstance(m, dict) else None
            hash_ = m.get("hash") if isinstance(m, dict) else None
            if not isinstance(height, int) or isinstance(height, bool) or height < 1 or not hash_:
                raise RuntimeError("frontier momentum height/hash is missing or invalid")
            values[node] = {"height": height, "hash": hash_}
        except Exception as e:
            values[node] = None
            errors.append(f"{node}: {e}")
    if values.get("rpc") and values.get("observer") and values["rpc"] != values["observer"]:
        errors.append(f"rpc/observer frontier momentum height/hash disagree: {values}")
    return values, errors


def cmd_diff(args):
    """X-2: selected reads within one stable, identical frontier on both nodes."""
    diffs = []
    gaps = []
    dev_info = result("rpc", "stats.processInfo", exec_mode=args.exec)
    old_info = result("observer", "stats.processInfo", exec_mode=args.exec)
    commit = dev_commit()
    kinds = {"rpc": version_kind(dev_info, commit), "observer": version_kind(old_info, commit)}
    if kinds != {"rpc": "dev", "observer": "v0.0.10"}:
        diffs.append({"method": "stats.processInfo", "error": f"wrong mixed-version identities: {kinds}"})

    before, before_errors = diff_frontiers(args.exec)
    heights = [v["height"] for v in before.values() if v]
    common = min(heights) if heights else 1
    fixed_from = max(1, common - 5)
    for method, params in GETTERS:
        if method == "ledger.getMomentumsByHeight":
            params = [fixed_from, common - fixed_from + 1]
        a_err = b_err = None
        a_exc = b_exc = None
        try:
            a = normalize(result("rpc", method, params, args.exec), method, dev=True)
        except Exception as e:
            a, a_err, a_exc = None, str(e), e
        try:
            b = normalize(result("observer", method, params, args.exec), method, dev=False)
        except Exception as e:
            b, b_err, b_exc = None, str(e), e
        if a_err or b_err:
            missing = "v0.0.10" if b_err and not a_err else ("dev" if a_err and not b_err else None)
            exception = b_exc if missing == "v0.0.10" else a_exc
            if (missing and METHOD_GAPS.get(method) == missing
                    and isinstance(exception, RPCError) and exception.code == -32601):
                gaps.append({"method": method, "missingOn": missing})
            else:
                diffs.append({"method": method, "devError": a_err, "v0010Error": b_err})
            continue
        if not json_equal(a, b):
            diffs.append({"method": method, "dev": a, "v0010": b})

    after, after_errors = diff_frontiers(args.exec)
    anchor_errors = ([f"before reads: {e}" for e in before_errors]
                     + [f"after reads: {e}" for e in after_errors])
    for node in ("rpc", "observer"):
        if before.get(node) and after.get(node) and before[node] != after[node]:
            anchor_errors.append(f"{node}: frontier height/hash changed from "
                                 f"{before[node]} to {after[node]}")
    ok = not diffs and not anchor_errors
    report = {
        "devVersion": dev_info, "v0010Version": old_info, "commonHeight": common,
        "scope": "selected read-only methods; not complete RPC coverage",
        "selectedMethods": [method for method, _ in GETTERS],
        "anchor": {"height": common, "before": before, "after": after,
                   "errors": anchor_errors},
        "intendedMethodGaps": gaps,
        "excludedMethods": [{"method": m, "reason": reason}
                            for m, reason in sorted(EXCLUDED_GETTERS.items())],
        "excludedFields": [{"method": m, "field": field, "reason": reason}
                           for m, fields in sorted(EXCLUDED_FIELDS.items())
                           for field, reason in sorted(fields.items())],
        "unintendedDiffs": diffs, "ok": ok,
    }
    print(json.dumps(report, indent=2))
    return 0 if ok else 1


def common_height_stalled(last_advance, now):
    """A started common-height clock stalls strictly after 45 seconds."""
    return last_advance is not None and now - last_advance > 45


def run_driver(command, out_file, timeout):
    """Run once with a hard bound and preserve all combined output."""
    started = time.time()
    proc = subprocess.Popen(command, shell=True, stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, start_new_session=True)
    timed_out = False
    cleanup_timed_out = False
    partial = b""
    try:
        output, _ = proc.communicate(timeout=timeout)
    except subprocess.TimeoutExpired as exc:
        timed_out = True
        partial = exc.output or b""
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        try:
            output, _ = proc.communicate(timeout=DRIVER_CLEANUP_TIMEOUT)
        except subprocess.TimeoutExpired as cleanup:
            # A descendant that created its own session may still hold stdout.
            # Never let the cleanup drain become another unbounded wait.
            cleanup_timed_out = True
            output = cleanup.output or partial
            if proc.stdout is not None:
                proc.stdout.close()
            try:
                proc.wait(timeout=1)
            except subprocess.TimeoutExpired:
                pass
    output = output or partial or b""
    directory = os.path.dirname(os.path.abspath(out_file))
    prefix = os.path.basename(out_file) + ".driver-"
    fd, path = tempfile.mkstemp(prefix=prefix, suffix=".log", dir=directory)
    with os.fdopen(fd, "wb") as f:
        f.write(output)
    result = {"cmd": command, "path": path, "exit": proc.returncode,
              "seconds": round(time.time() - started, 3),
              "sha256": hashlib.sha256(output).hexdigest()}
    if timed_out:
        message = f"driver exceeded {timeout}s; its process group was killed"
        if cleanup_timed_out:
            message += "; an escaped descendant held stdout, so the bounded drain was closed"
        result.update({"exit": 124, "timedOut": True, "error": message})
        if cleanup_timed_out:
            result["cleanupTimedOut"] = True
    return result


def common_checkpoint(snap):
    """Return the agreed (height, hash), or why a snapshot has none."""
    common = snap.get("commonHeight")
    if type(common) is not int or common < 1:
        return None, f"invalid common height {common!r}"
    hashes = snap.get("hashes")
    if not isinstance(hashes, dict):
        return None, "snapshot has no common-height hash map"
    values = {h for h in hashes.values() if isinstance(h, str) and h}
    if (len(values) != 1 or len(hashes) != len(NODES)
            or any(not isinstance(h, str) or not h for h in hashes.values())):
        return None, "snapshot has no single common-height hash on every node"
    return (common, next(iter(values))), None


def checkpoint_errors(previous, current_height, exec_mode):
    """Require every node still to serve the last accepted canonical point."""
    height, hash_ = previous
    if current_height < height:
        return [f"common height regressed from {height} to {current_height}"]
    errors = []
    for node in NODES:
        try:
            m = momentum_at(node, height, exec_mode)
            if not isinstance(m, dict) or m.get("height") != height or m.get("hash") != hash_:
                errors.append(f"{node} no longer serves accepted height {height} hash {hash_}")
        except Exception as e:
            errors.append(f"{node} cannot confirm accepted height {height} hash {hash_}: {e}")
    return errors


def cmd_soak(args):
    if not math.isfinite(args.minutes) or args.minutes <= 0:
        print("soak: --minutes must be finite and positive", file=sys.stderr)
        return 2
    if not math.isfinite(args.interval) or args.interval <= 0:
        print("soak: --interval must be finite and positive", file=sys.stderr)
        return 2
    if args.window < 1:
        print("soak: --window must be positive", file=sys.stderr)
        return 2
    if not math.isfinite(args.driver_timeout) or args.driver_timeout <= 0:
        print("soak: --driver-timeout must be finite and positive", file=sys.stderr)
        return 2
    if not math.isfinite(args.driver_every) or args.driver_every < 0:
        print("soak: --driver-every must be finite and nonnegative", file=sys.stderr)
        return 2
    if args.require_driver and not args.driver_cmd:
        print("soak: --require-driver needs a non-empty --driver-cmd", file=sys.stderr)
        return 2
    end = time.time() + args.minutes * 60
    last_driver = 0.0
    checkpoint = None
    last_advance = None
    rounds = fails = driver_runs = 0
    dev_nodes = parse_node_set(args.dev_nodes)
    v0010_nodes = parse_node_set(args.v0010_nodes)
    with open(args.out, "a") as out:
        def run_round(allow_driver):
            nonlocal checkpoint, last_advance, rounds, fails, last_driver, driver_runs
            previous = checkpoint
            gap_after = previous[0] if previous else args.gap_after_height
            try:
                snap = snapshot(args.window, args.exec, dev_nodes, v0010_nodes,
                                gap_after_height=gap_after,
                                checkpoint_hash=previous[1] if previous else None)
            except Exception as e:
                snap = {"ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                        "ok": False, "error": str(e)[-500:]}
            rounds += 1
            if not allow_driver:
                snap["final"] = True
            if snap.get("ok") is True:
                current, checkpoint_error = common_checkpoint(snap)
                read_time = snap.get("readTime")
                if checkpoint_error:
                    snap["ok"] = False
                    snap.setdefault("errors", []).append(checkpoint_error)
                elif (type(read_time) not in (int, float)
                      or not math.isfinite(read_time)):
                    snap["ok"] = False
                    snap.setdefault("errors", []).append("snapshot has no finite readTime")
                else:
                    continuity = (checkpoint_errors(previous, current[0], args.exec)
                                  if previous else [])
                    if continuity:
                        snap["ok"] = False
                        snap["oneChain"] = False
                        snap.setdefault("errors", []).extend(continuity)
                    else:
                        if previous is None or current[0] > previous[0]:
                            last_advance = read_time
                        checkpoint = current
                    if common_height_stalled(last_advance, read_time):
                        elapsed = read_time - last_advance
                        snap["ok"] = False
                        snap["commonHeightStallSeconds"] = round(elapsed, 3)
                        snap.setdefault("errors", []).append(
                            f"commonHeight has not advanced for {elapsed:.3f}s, over 45s")
            if not allow_driver and args.require_driver and driver_runs == 0:
                snap["ok"] = False
                snap.setdefault("errors", []).append(
                    "required driver did not run before the final validation")
            if not snap["ok"]:
                fails += 1
            if allow_driver and args.driver_cmd and time.time() - last_driver >= args.driver_every:
                driver_runs += 1
                last_driver = time.time()
                snap["driver"] = run_driver(args.driver_cmd, args.out, args.driver_timeout)
                if snap["driver"]["exit"] != 0:
                    fails += 1
                    snap["ok"] = False
                    snap.setdefault("errors", []).append(
                        snap["driver"].get("error", f"driver exited {snap['driver']['exit']}"))
            out.write(json.dumps(snap) + "\n")
            out.flush()
            print(json.dumps({"round": rounds, "fails": fails, "height": snap.get("commonHeight"),
                              "oneChain": snap.get("oneChain"), "gaps": snap.get("gapsOver15s"),
                              "producerErrors": snap.get("producerWindow", {}).get("errors"),
                              "versionErrors": snap.get("versionErrors"), "error": snap.get("error")}))
            if allow_driver:
                time.sleep(args.interval)

        while time.time() < end:
            run_round(True)
        # Validate the tail after the last driver/sleep, from the last accepted
        # checkpoint. No new driver can make the final snapshot stale.
        run_round(False)
    print(f"soak done: {rounds} rounds, {fails} failures")
    return 0 if rounds > 0 and fails == 0 else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--exec", action="store_true", help="query through docker exec + wget")
    sub = parser.add_subparsers(dest="cmd", required=True)
    p = sub.add_parser("wait")
    p.add_argument("--height", type=int, required=True)
    p.add_argument("--deadline", type=float, default=900)
    p.set_defaults(fn=cmd_wait)
    p = sub.add_parser("wait-sync")
    p.add_argument("--node", required=True)
    p.add_argument("--deadline", type=float, default=600)
    p.set_defaults(fn=cmd_wait_sync)
    p = sub.add_parser("wait-producer")
    p.add_argument("--node", required=True)
    p.add_argument("--after-height", type=int, required=True)
    p.add_argument("--after-timestamp", type=int,
                   help="ignore delayed old-generation momentums with earlier slots")
    p.add_argument("--deadline", type=float, default=600)
    p.set_defaults(fn=cmd_wait_producer)
    for name, fn in (("check", cmd_check), ("soak", cmd_soak)):
        p = sub.add_parser(name)
        p.add_argument("--window", type=int, default=60)
        p.add_argument("--dev-nodes", default=",".join(DEFAULT_DEV))
        p.add_argument("--v0010-nodes", default=",".join(DEFAULT_V0010))
        p.set_defaults(fn=fn)
        p.add_argument("--gap-after-height", type=int)
        if name == "check":
            p.add_argument("--restart-start", type=int)
            p.add_argument("--restart-end", type=int)
            p.add_argument("--restart-node", choices=NODES)
        if name == "soak":
            p.add_argument("--minutes", type=float, required=True)
            p.add_argument("--interval", type=float, default=30)
            p.add_argument("--out", required=True)
            p.add_argument("--driver-every", type=float, default=1800)
            p.add_argument("--driver-timeout", type=float, default=1500,
                           help="kill the driver process group after this many seconds")
            p.add_argument("--driver-cmd", default="")
            p.add_argument("--require-driver", action="store_true",
                           help="fail argument validation unless --driver-cmd is set")
    p = sub.add_parser("diff")
    p.set_defaults(fn=cmd_diff)
    p = sub.add_parser("verdict")
    p.add_argument("file")
    p.set_defaults(fn=cmd_verdict)
    args = parser.parse_args()
    return args.fn(args)


if __name__ == "__main__":
    sys.exit(main())
