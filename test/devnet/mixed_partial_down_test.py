#!/usr/bin/env python3
"""Unit and fail-closed checks for mixed-partial-down.py (no Docker required)."""
import hashlib
import importlib.util
import json
import pathlib
import subprocess
import tempfile
import unittest
from unittest import mock

HERE = pathlib.Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("mixed_partial_down", HERE / "mixed-partial-down.py")
partial = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(partial)


def container(name, project=partial.PROJECT, status="running"):
    return {
        "Id": "cid-" + name,
        "Config": {"Labels": {"com.docker.compose.project": project}},
        "State": {"Status": status},
    }


def volume(name, project=partial.PROJECT):
    return {"Name": name, "Labels": {"com.docker.compose.project": project}}


class FakeDocker:
    def __init__(self, evidence, containers=None, volumes=None, image_info=None):
        self.evidence = evidence
        self.containers = containers if containers is not None else {
            "znnd-devnet-pillar": container("pillar"),
            "znnd-devnet-rpc": container("rpc", status="created"),
        }
        self.volumes = volumes if volumes is not None else {
            partial.PROJECT + "_pillar-data": volume(partial.PROJECT + "_pillar-data"),
            partial.PROJECT + "_pillar2-data": volume(partial.PROJECT + "_pillar2-data"),
        }
        self.image_info = image_info if image_info is not None else {
            "Id": "sha256:" + "a" * 64,
        }
        self.calls = []
        self.inspect_errors = {}
        self.fail_action = None
        self.removed = False
        self.compose_leaves = set()

    def __call__(self, args, output):
        self.calls.append(args)
        action = args[0]
        if self.fail_action == action:
            return 1, "", "injected %s failure" % action
        if action == "inspect":
            name = args[1]
            if name in self.inspect_errors:
                return 1, "", self.inspect_errors[name]
            info = None if self.removed and name not in self.compose_leaves else self.containers.get(name)
            if info is None:
                return 1, "", "Error: No such object: " + name
            return 0, json.dumps([info]), ""
        if action == "volume":
            name = args[2]
            if name in self.inspect_errors:
                return 1, "", self.inspect_errors[name]
            info = None if self.removed and name not in self.compose_leaves else self.volumes.get(name)
            if info is None:
                return 1, "", "Error: no such volume: " + name
            return 0, json.dumps([info]), ""
        if action == "image":
            if self.image_info is None:
                return 1, "", "Error: No such image: " + args[2]
            return 0, json.dumps([self.image_info]), ""
        if action == "stop":
            return 0, args[1] + "\n", ""
        if action == "logs":
            output.write_bytes(("stdout for " + args[1] + "\n").encode())
            return 0, "", ""
        if action == "run":
            target = next(a for a in args if a.startswith("/out/")).removeprefix("/out/")
            archive = self.evidence / "volumes" / target
            archive.write_bytes(("archive:" + target).encode())
            return 0, "", ""
        if action == "compose":
            self.removed = True
            return 0, "", ""
        raise AssertionError("unexpected Docker command: %r" % args)

    def compose_calls(self):
        return [c for c in self.calls if c[0] == "compose"]

    def destructive_calls(self):
        return [c for c in self.calls if c[0] in ("stop", "logs", "run", "compose")]


class PartialRecoveryChecks(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = pathlib.Path(self.tmp.name)
        self.evidence = self.root / "evidence"
        self.pins = self.root / "pins"
        self.pins.mkdir()
        (self.pins / "znnd-devnet-pillar.pin").write_text("id=cid-pillar\nstart=first\n")

    def tearDown(self):
        self.tmp.cleanup()

    def fake(self, **kwargs):
        return FakeDocker(self.evidence, **kwargs)

    def recover(self, docker):
        return partial.recover(self.evidence, self.pins, "go-zenon-devnet:latest", docker)

    def assert_no_removal(self, docker):
        self.assertEqual([], docker.compose_calls())

    def test_partial_state_preserves_every_present_resource_before_removal(self):
        docker = self.fake()
        summary = self.recover(docker)
        self.assertEqual(2, sum(v is not None for v in summary["containers"].values()))
        self.assertEqual({"pillar", "pillar2"}, {n for n, v in summary["volumes"].items() if v})
        self.assertEqual(["znnd-devnet-pillar.pin"], summary["pins"])
        self.assertIsNone(summary["containers"]["pillar10"])
        self.assertIsNone(summary["volumes"]["rpc"])
        self.assertFalse(summary["finalChainCheckpoint"])
        self.assertTrue(summary["evidenceComplete"])
        self.assertEqual("done", summary["composeRemoval"])
        self.assertEqual("created", summary["containers"]["rpc"]["statusBeforeStop"])
        self.assertEqual("stdout for znnd-devnet-pillar\n", (self.evidence / "pillar.stdout").read_text())
        self.assertEqual("id=cid-pillar\nstart=first\n", (self.evidence / "pins/znnd-devnet-pillar.pin").read_text())
        self.assertEqual(1, len(docker.compose_calls()))
        compose_index = docker.calls.index(docker.compose_calls()[0])
        self.assertTrue(all(c[0] in ("inspect", "volume") for c in docker.calls[compose_index + 1:]))
        first_stop = next(i for i, c in enumerate(docker.calls) if c[0] == "stop")
        self.assertTrue(all(c[0] in ("inspect", "volume", "image") for c in docker.calls[:first_stop]))
        self.assertFalse(any(c[0] in ("exec", "pin-start.sh") for c in docker.calls))
        self.assertEqual([
            "compose", "-p", partial.PROJECT,
            "-f", "docker-compose.yml", "-f", "test/devnet/compose.mixed.yml",
            "--profile", "sync", "down", "-v",
        ], docker.compose_calls()[0])

    def test_volume_archives_are_read_only_networkless_and_hashed(self):
        docker = self.fake()
        summary = self.recover(docker)
        archive_calls = [c for c in docker.calls if c[0] == "run"]
        self.assertEqual(2, len(archive_calls))
        for call in archive_calls:
            self.assertIn("--read-only", call)
            self.assertEqual("none", call[call.index("--network") + 1])
            self.assertEqual("tar", call[call.index("--entrypoint") + 1])
            self.assertEqual("sha256:" + "a" * 64, call[call.index("--entrypoint") + 2])
            self.assertTrue(any("readonly" in a and "type=volume" in a for a in call))
        for record in summary["volumes"].values():
            if record:
                data = (self.evidence / record["file"]).read_bytes()
                self.assertEqual(hashlib.sha256(data).hexdigest(), record["sha256"])
        sums = (self.evidence / "SHA256SUMS").read_text()
        self.assertEqual(2, len(sums.splitlines()))

    def test_foreign_container_is_refused_before_any_stop_or_collection(self):
        docker = self.fake(containers={
            "znnd-devnet-pillar": container("pillar", project="foreign"),
        })
        with self.assertRaisesRegex(partial.RecoveryError, "does not belong"):
            self.recover(docker)
        self.assertEqual([], docker.destructive_calls())

    def test_foreign_volume_is_refused_before_any_stop_or_collection(self):
        docker = self.fake(volumes={
            partial.PROJECT + "_pillar-data": volume(partial.PROJECT + "_pillar-data", project="foreign"),
        })
        with self.assertRaisesRegex(partial.RecoveryError, "does not belong"):
            self.recover(docker)
        self.assertEqual([], docker.destructive_calls())

    def test_docker_inspection_error_is_not_treated_as_absence(self):
        docker = self.fake()
        docker.inspect_errors["znnd-devnet-pillar"] = "daemon unavailable"
        with self.assertRaisesRegex(partial.RecoveryError, "daemon unavailable"):
            self.recover(docker)
        self.assertEqual([], docker.destructive_calls())

    def test_missing_archiver_image_fails_before_stopping(self):
        docker = self.fake()
        docker.image_info = None
        with self.assertRaisesRegex(partial.RecoveryError, "archiver image .* does not exist"):
            self.recover(docker)
        self.assertEqual([], docker.destructive_calls())

    def test_stop_failure_preserves_resources_and_raw_inventory(self):
        docker = self.fake()
        docker.fail_action = "stop"
        with self.assertRaisesRegex(partial.RecoveryError, "cannot stop"):
            self.recover(docker)
        self.assert_no_removal(docker)
        self.assertTrue((self.evidence / "inventory.json").is_file())
        self.assertFalse(any(c[0] in ("logs", "run") for c in docker.calls))

    def test_log_failure_prevents_archives_and_removal(self):
        docker = self.fake()
        docker.fail_action = "logs"
        with self.assertRaisesRegex(partial.RecoveryError, "cannot read output"):
            self.recover(docker)
        self.assert_no_removal(docker)
        self.assertFalse(any(c[0] == "run" for c in docker.calls))

    def test_archive_failure_prevents_removal(self):
        docker = self.fake()
        docker.fail_action = "run"
        with self.assertRaisesRegex(partial.RecoveryError, "cannot archive volume"):
            self.recover(docker)
        self.assert_no_removal(docker)
        self.assertEqual(2, len([c for c in docker.calls if c[0] == "logs"]))
        self.assertEqual(2, len([c for c in docker.calls if c[0] == "stop"]))
        self.assertFalse((self.evidence / "partial.json").exists())

    def test_nonempty_evidence_directory_never_calls_docker(self):
        self.evidence.mkdir()
        (self.evidence / "keep").write_text("existing")
        docker = self.fake()
        with self.assertRaisesRegex(partial.RecoveryError, "not empty"):
            self.recover(docker)
        self.assertEqual([], docker.calls)
        self.assertEqual("existing", (self.evidence / "keep").read_text())

    def test_compose_failure_leaves_complete_evidence_and_pending_marker(self):
        docker = self.fake()
        docker.fail_action = "compose"
        with self.assertRaisesRegex(partial.RecoveryError, "Compose removal failed"):
            self.recover(docker)
        summary = json.loads((self.evidence / "partial.json").read_text())
        self.assertTrue(summary["evidenceComplete"])
        self.assertEqual("pending", summary["composeRemoval"])
        self.assertEqual(1, len(docker.compose_calls()))

    def test_existing_auxiliary_container_is_never_deleted_without_evidence(self):
        for node in ("syncnode", "explorer"):
            with self.subTest(node=node):
                docker = self.fake()
                docker.containers["znnd-devnet-" + node] = container(node)
                with self.assertRaisesRegex(partial.RecoveryError, "outside the initial twelve-node"):
                    self.recover(docker)
                self.assertEqual([], docker.destructive_calls())

    def test_compose_zero_exit_with_surviving_volume_is_not_success(self):
        docker = self.fake()
        survivor = partial.PROJECT + "_pillar2-data"
        docker.compose_leaves.add(survivor)
        with self.assertRaisesRegex(partial.RecoveryError, "resources survive: .*pillar2-data"):
            self.recover(docker)
        summary = json.loads((self.evidence / "partial.json").read_text())
        self.assertEqual("pending", summary["composeRemoval"])
        self.assertEqual(1, len(docker.compose_calls()))

    def test_comma_in_evidence_path_is_rejected_before_docker(self):
        self.evidence = self.root / "bad,path"
        docker = self.fake()
        with self.assertRaisesRegex(partial.RecoveryError, "contains a comma"):
            self.recover(docker)
        self.assertEqual([], docker.calls)

    def test_final_status_write_failure_reports_verified_removal(self):
        docker = self.fake()
        original = partial.write_json

        def fail_final(path, value):
            if path.name == "partial.json" and value.get("composeRemoval") == "done":
                raise OSError("injected full filesystem")
            return original(path, value)

        with mock.patch.object(partial, "write_json", side_effect=fail_final):
            with self.assertRaisesRegex(partial.RecoveryError, "removal was verified.*full filesystem"):
                self.recover(docker)
        self.assertTrue(docker.removed)
        self.assertEqual("pending", json.loads((self.evidence / "partial.json").read_text())["composeRemoval"])

    def test_absent_entire_deployment_is_an_explicit_empty_recovery(self):
        docker = self.fake(containers={}, volumes={})
        summary = self.recover(docker)
        self.assertTrue(all(v is None for v in summary["containers"].values()))
        self.assertTrue(all(v is None for v in summary["volumes"].values()))
        self.assertEqual([], [c for c in docker.calls if c[0] in ("stop", "logs", "run")])
        self.assertEqual(1, len(docker.compose_calls()))

    def test_wrapper_rejects_argumentless_or_ambiguous_teardown(self):
        script = HERE / "mixed-down.sh"
        for args in ([], ["--partial"], ["one", "two"]):
            with self.subTest(args=args):
                p = subprocess.run([str(script)] + args, cwd=HERE.parents[1],
                                   capture_output=True, text=True)
                self.assertEqual(2, p.returncode)
                self.assertIn("usage:", p.stderr)


if __name__ == "__main__":
    unittest.main()
