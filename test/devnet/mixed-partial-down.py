#!/usr/bin/env python3
"""Preserve raw evidence and remove a partially provisioned L5 devnet.

This is only for a failed initial mixed-up.sh. It deliberately does not read
RPC or claim a final chain checkpoint; normal runs still use mixed-down.sh.
"""
import functools
import hashlib
import json
import os
import pathlib
import shutil
import subprocess
import sys

PROJECT = "znnd-devnet-l5"
NODES = [
    "pillar", "rpc", "pillar2", "pillar3", "observer", "pillar4",
    "pillar5", "pillar6", "pillar7", "pillar8", "pillar9", "pillar10",
]
NOT_FOUND = ("no such object", "no such container", "no such volume", "no such image")


class RecoveryError(Exception):
    pass


def run_docker(args, output, cwd):
    """Return (exit status, stdout, stderr), optionally merging output to a file."""
    if output is None:
        p = subprocess.run(["docker"] + args, cwd=cwd, capture_output=True, text=True)
        return p.returncode, p.stdout, p.stderr
    with open(output, "wb") as f:
        p = subprocess.run(["docker"] + args, cwd=cwd, stdout=f,
                           stderr=subprocess.STDOUT)
    return p.returncode, "", ""


def require_ok(result, action):
    rc, out, err = result
    if rc != 0:
        detail = (err or out).strip()
        raise RecoveryError("%s (exit %d)%s" % (
            action, rc, ": " + detail[:300] if detail else ""))
    return out


def inspect_optional(run, kind, name):
    args = ["inspect", name] if kind == "container" else [kind, "inspect", name]
    rc, out, err = run(args, None)
    if rc != 0:
        if any(text in err.lower() for text in NOT_FOUND):
            return None
        raise RecoveryError("cannot inspect %s %s: %s" % (kind, name, err.strip()[:300]))
    try:
        value = json.loads(out)
        assert isinstance(value, list) and len(value) == 1 and isinstance(value[0], dict)
        return value[0]
    except (ValueError, AssertionError) as exc:
        raise RecoveryError("invalid Docker inspect reply for %s %s" % (kind, name)) from exc


def project_label(kind, info):
    if kind == "container":
        labels = (info.get("Config") or {}).get("Labels") or {}
    else:
        labels = info.get("Labels") or {}
    return labels.get("com.docker.compose.project")


def write_json(path, value):
    with open(path, "w") as f:
        json.dump(value, f, indent=2, sort_keys=True)
        f.write("\n")


def sha256_file(path):
    digest = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def empty_evidence_dir(path):
    path.mkdir(parents=True, exist_ok=True)
    if any(path.iterdir()):
        raise RecoveryError("%s is not empty; use a new directory for each recovery" % path)


def recover(evidence, pins, image, run):
    """Collect partial-start evidence; Compose removal is always the last operation."""
    evidence = evidence.resolve()
    pins = pins.resolve()
    empty_evidence_dir(evidence)
    if "," in str(evidence):
        raise RecoveryError("evidence path %s contains a comma, which Docker --mount cannot represent" % evidence)

    containers = {n: inspect_optional(run, "container", "znnd-devnet-" + n) for n in NODES}
    auxiliary = {n: inspect_optional(run, "container", "znnd-devnet-" + n)
                 for n in ("syncnode", "explorer")}
    volumes = {n: inspect_optional(run, "volume", "%s_%s-data" % (PROJECT, n)) for n in NODES}
    for n in NODES:
        for kind, name, info in (
            ("container", "znnd-devnet-" + n, containers[n]),
            ("volume", "%s_%s-data" % (PROJECT, n), volumes[n]),
        ):
            if info is not None and project_label(kind, info) != PROJECT:
                raise RecoveryError("%s %s does not belong to project %s; nothing was stopped or removed" % (
                    kind, name, PROJECT))
    for n, info in auxiliary.items():
        if info is not None:
            if project_label("container", info) != PROJECT:
                raise RecoveryError("container znnd-devnet-%s does not belong to project %s; nothing was stopped or removed" % (n, PROJECT))
            raise RecoveryError("znnd-devnet-%s is outside the initial twelve-node provisioning shape; use normal evidence teardown" % n)

    image_info = inspect_optional(run, "image", image)
    if image_info is None:
        raise RecoveryError("archiver image %s does not exist; nothing was stopped or removed" % image)
    image_id = image_info.get("Id")
    if not isinstance(image_id, str) or not image_id.startswith("sha256:"):
        raise RecoveryError("archiver image %s has no immutable ID" % image)

    write_json(evidence / "inventory.json", {
        "mode": "failed-initial-provisioning",
        "project": PROJECT,
        "containers": containers,
        "auxiliaryContainers": auxiliary,
        "volumes": volumes,
        "archiverImage": image_info,
    })

    pin_dir = evidence / "pins"
    pin_dir.mkdir()
    copied_pins = []
    for n in NODES:
        source = pins / ("znnd-devnet-%s.pin" % n)
        if source.exists():
            if not source.is_file():
                raise RecoveryError("start pin %s is not a regular file" % source)
            shutil.copy2(source, pin_dir / source.name)
            copied_pins.append(source.name)

    for n in NODES:
        if containers[n] is not None:
            require_ok(run(["stop", "znnd-devnet-" + n], None), "cannot stop znnd-devnet-" + n)

    for n in NODES:
        if containers[n] is not None:
            require_ok(run(["logs", "znnd-devnet-" + n], evidence / (n + ".stdout")),
                       "cannot read output of znnd-devnet-" + n)

    archive_dir = evidence / "volumes"
    archive_dir.mkdir()
    archives = {}
    for n in NODES:
        if volumes[n] is None:
            continue
        volume = "%s_%s-data" % (PROJECT, n)
        archive = archive_dir / (n + "-data.tar.gz")
        require_ok(run([
            "run", "--rm", "--network", "none", "--read-only",
            "--mount", "type=volume,src=%s,dst=/data,readonly" % volume,
            "--mount", "type=bind,src=%s,dst=/out" % archive_dir,
            "--entrypoint", "tar", image_id,
            "-czf", "/out/" + archive.name, "-C", "/data", ".",
        ], None), "cannot archive volume " + volume)
        if not archive.is_file():
            raise RecoveryError("volume archive %s was not created" % archive)
        archives[n] = {"file": str(archive.relative_to(evidence)), "sha256": sha256_file(archive)}

    with open(evidence / "SHA256SUMS", "w") as f:
        for n in NODES:
            if n in archives:
                f.write("%s  %s\n" % (archives[n]["sha256"], archives[n]["file"]))

    summary = {
        "mode": "failed-initial-provisioning",
        "project": PROJECT,
        "finalChainCheckpoint": False,
        "containers": {
            n: None if containers[n] is None else {
                "id": containers[n].get("Id"),
                "statusBeforeStop": (containers[n].get("State") or {}).get("Status"),
            } for n in NODES
        },
        "volumes": {n: archives.get(n) for n in NODES},
        "pins": copied_pins,
        "archiverImageId": image_id,
        "evidenceComplete": True,
        "composeRemoval": "pending",
    }
    write_json(evidence / "partial.json", summary)

    require_ok(run([
        "compose", "-p", PROJECT,
        "-f", "docker-compose.yml", "-f", "test/devnet/compose.mixed.yml",
        "--profile", "sync", "down", "-v",
    ], None), "evidence is preserved, but Compose removal failed")
    remaining = []
    for n in NODES:
        if inspect_optional(run, "container", "znnd-devnet-" + n) is not None:
            remaining.append("znnd-devnet-" + n)
        if inspect_optional(run, "volume", "%s_%s-data" % (PROJECT, n)) is not None:
            remaining.append("%s_%s-data" % (PROJECT, n))
    for n in ("syncnode", "explorer"):
        if inspect_optional(run, "container", "znnd-devnet-" + n) is not None:
            remaining.append("znnd-devnet-" + n)
    if remaining:
        raise RecoveryError("Compose returned success but resources survive: %s" % ", ".join(remaining))
    summary["composeRemoval"] = "done"
    try:
        write_json(evidence / "partial.json", summary)
    except OSError as exc:
        raise RecoveryError("project removal was verified, but the final status update in %s failed: %s" % (
            evidence / "partial.json", exc)) from exc
    return summary


def main(argv):
    if len(argv) != 2:
        raise RecoveryError("usage: mixed-partial-down.py <new-empty-evidence-dir>")
    root = pathlib.Path(__file__).resolve().parents[2]
    pins = pathlib.Path(os.environ.get("DEVNET_PINS", root / "build/devnet-pins-l5"))
    image = os.environ.get("DEV_IMAGE", "go-zenon-devnet:latest")
    run = functools.partial(run_docker, cwd=root)
    summary = recover(pathlib.Path(argv[1]), pins, image, run)
    present = sum(value is not None for value in summary["containers"].values())
    archived = sum(value is not None for value in summary["volumes"].values())
    print("partial L5 evidence preserved in %s (%d containers, %d volumes); project removed" % (
        pathlib.Path(argv[1]), present, archived))


if __name__ == "__main__":
    try:
        main(sys.argv)
    except (RecoveryError, OSError) as exc:
        print("mixed-partial-down: %s" % exc, file=sys.stderr)
        sys.exit(1)
