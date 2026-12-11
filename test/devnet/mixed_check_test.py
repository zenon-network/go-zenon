#!/usr/bin/env python3
"""Unit and discrimination checks for mixed-check.py (no devnet required)."""
import argparse
import contextlib
import copy
import hashlib
import importlib.util
import io
import json
import math
import os
import pathlib
import sys
import tempfile
import unittest
from unittest import mock

HERE = pathlib.Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("mixed_check", HERE / "mixed-check.py")
mixed = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(mixed)


def momentum_rows(expected, first=1, count=60):
    producers = sorted(expected)
    rows = []
    for height in range(first, first + count):
        rows.append({
            "height": height,
            "hash": f"hash-{height}",
            "previousHash": f"hash-{height - 1}" if height > 1 else "genesis-parent",
            "producer": producers[(height - 1) % len(producers)],
            "timestamp": 1000 + height * 10,
        })
    return rows


class NodeSetChecks(unittest.TestCase):
    def test_rolling_baseline_intermediate_and_final_shapes(self):
        baseline_dev = ""
        baseline_old = " ".join(mixed.NODES)
        intermediate_dev = " pillar, rpc pillar2,pillar3  observer "
        intermediate_old = "pillar4 pillar5,pillar6 pillar7 pillar8 pillar9 pillar10"
        final_dev = ",".join(mixed.NODES)
        final_old = ""
        self.assertEqual([], mixed.parse_node_set(baseline_dev))
        self.assertEqual(mixed.NODES, mixed.parse_node_set(baseline_old))
        self.assertEqual([], mixed.version_errors(
            {n: "v0.0.10" for n in mixed.NODES},
            mixed.parse_node_set(baseline_dev), mixed.parse_node_set(baseline_old)))
        self.assertEqual(
            ["pillar", "rpc", "pillar2", "pillar3", "observer"],
            mixed.parse_node_set(intermediate_dev))
        dev = mixed.parse_node_set(intermediate_dev)
        kinds = {n: ("dev" if n in dev else "v0.0.10") for n in mixed.NODES}
        self.assertEqual([], mixed.version_errors(
            kinds, dev, mixed.parse_node_set(intermediate_old)))
        self.assertEqual([], mixed.version_errors(
            {n: "dev" for n in mixed.NODES},
            mixed.parse_node_set(final_dev), mixed.parse_node_set(final_old)))

    def test_defaults_remain_the_twelve_role_six_six_split(self):
        self.assertEqual(12, len(mixed.NODES))
        self.assertEqual(6, len(mixed.DEFAULT_DEV))
        self.assertEqual(6, len(mixed.DEFAULT_V0010))
        self.assertEqual(set(mixed.NODES), set(mixed.DEFAULT_DEV + mixed.DEFAULT_V0010))

    def test_duplicates_and_omissions_still_fail_after_parsing(self):
        duplicate = mixed.parse_node_set("pillar, rpc pillar pillar3 pillar4 pillar5 pillar6")
        self.assertIn("pillar", duplicate)
        self.assertEqual(7, len(duplicate))
        self.assertTrue(mixed.version_errors({}, duplicate, mixed.DEFAULT_V0010))
        omitted = mixed.parse_node_set("pillar rpc pillar3 pillar4 pillar5")
        self.assertTrue(mixed.version_errors({}, omitted, mixed.DEFAULT_V0010))


class ProductionChecks(unittest.TestCase):
    def setUp(self):
        self.expected = {f"z1producer{i}" for i in range(12)}
        self.rows = momentum_rows(self.expected)

    def assert_window_error(self, rows, text, first=1, last=60):
        _, _, _, errors = mixed.production_errors(rows, self.expected, first, last)
        self.assertTrue(any(text in e for e in errors), errors)
        return errors

    def test_complete_election_window_passes(self):
        counts, missing, extra, errors = mixed.production_errors(
            self.rows, self.expected, 1, 60)
        self.assertEqual(59, sum(counts.values()))
        self.assertEqual([], missing)
        self.assertEqual([], extra)
        self.assertEqual([], errors)

    def test_exact_thirty_slot_tick_passes(self):
        rows = momentum_rows(self.expected, first=31, count=30)
        counts, missing, extra, errors = mixed.production_errors(
            rows, self.expected, 31, 60)
        self.assertEqual(30, sum(counts.values()))
        self.assertEqual([], missing)
        self.assertEqual([], extra)
        self.assertEqual([], errors)

    def test_genesis_producer_is_not_counted(self):
        rows = momentum_rows(self.expected, count=30)
        rows[0]["producer"] = "not-an-elected-producer"
        counts, missing, extra, errors = mixed.production_errors(
            rows, self.expected, 1, 30)
        self.assertEqual(29, sum(counts.values()))
        self.assertNotIn("not-an-elected-producer", counts)
        self.assertEqual([], missing)
        self.assertEqual([], extra)
        self.assertEqual([], errors)

    def test_missing_producer_fails(self):
        for row in self.rows:
            if row["producer"] == "z1producer7":
                row["producer"] = "z1producer6"
        _, missing, extra, errors = mixed.production_errors(
            self.rows, self.expected, 1, 60)
        self.assertEqual(["z1producer7"], missing)
        self.assertEqual([], extra)
        self.assertTrue(any("missing producers" in e for e in errors))
        self.assertFalse(any("exactly contiguous" in e for e in errors))

    def test_foreign_producer_fails(self):
        for row in self.rows[1:]:
            if row["producer"] == "z1producer0":
                row["producer"] = "z1foreign"
        _, missing, extra, errors = mixed.production_errors(
            self.rows, self.expected, 1, 60)
        self.assertEqual(["z1foreign"], extra)
        self.assertTrue(missing)
        self.assertTrue(any("unexpected producers" in e for e in errors))

    def test_partial_election_tick_fails(self):
        rows = self.rows[:29]
        _, _, _, errors = mixed.production_errors(rows, self.expected, 1, 29)
        self.assertTrue(any("full 30-slot" in e for e in errors))

    def test_short_answer_to_longer_requested_window_fails(self):
        errors = self.assert_window_error(self.rows[:30], "exactly contiguous", 1, 60)
        self.assertFalse(any("full 30-slot" in e for e in errors))

    def test_wrong_window_boundaries_fail(self):
        self.assert_window_error(self.rows, "exactly contiguous", 2, 61)

    def test_noncontiguous_and_rollback_shaped_heights_fail(self):
        noncontiguous = copy.deepcopy(self.rows)
        noncontiguous[20]["height"] = 99
        self.assert_window_error(noncontiguous, "exactly contiguous")
        rollback = copy.deepcopy(self.rows)
        rollback[40]["height"] = 10
        self.assert_window_error(rollback, "exactly contiguous")

    def test_duplicate_hash_fails(self):
        self.rows[40]["hash"] = self.rows[20]["hash"]
        self.assert_window_error(self.rows, "duplicate momentum hash")

    def test_broken_previous_hash_fails(self):
        self.rows[40]["previousHash"] = "some-other-chain"
        self.assert_window_error(self.rows, "broken previousHash")

    def test_malformed_height_and_hash_fail_without_crashing(self):
        del self.rows[0]["height"]
        del self.rows[1]["hash"]
        errors = self.assert_window_error(self.rows, "invalid height")
        self.assertTrue(any("no valid hash" in e for e in errors))
        self.assertTrue(any("exactly contiguous" in e for e in errors))


class VersionChecks(unittest.TestCase):
    def test_version_identity_uses_commit_not_prefix(self):
        self.assertEqual("v0.0.10", mixed.version_kind({"version": "v0.0.10", "commit": ""}, "devsha"))
        self.assertEqual("dev", mixed.version_kind({"version": "v0.0.10-alphanet-1-gabc", "commit": "devsha"}, "devsha"))
        self.assertEqual("unknown", mixed.version_kind({"version": "v0.0.10-alphanet-1-gabc", "commit": "other"}, "devsha"))

    def test_wrong_split_fails(self):
        kinds = {n: "dev" for n in mixed.NODES}
        errors = mixed.version_errors(kinds, mixed.DEFAULT_DEV, mixed.DEFAULT_V0010)
        self.assertEqual(6, len(errors))
        self.assertTrue(any("observer: got dev, want v0.0.10" in e for e in errors))

    def test_duplicate_or_omitted_assignment_fails(self):
        errors = mixed.version_errors({}, ["pillar", "pillar"], mixed.DEFAULT_V0010)
        self.assertTrue(errors)


class ProducerWaitChecks(unittest.TestCase):
    def setUp(self):
        self.address = "z1target"
        self.expected = {self.address} | {f"z1other{i}" for i in range(11)}

    def config_assets(self, directory, address=None):
        node_dir = os.path.join(directory, "pillar")
        os.makedirs(node_dir)
        with open(os.path.join(node_dir, "config.json"), "w") as f:
            json.dump({"Producer": {"Address": self.address if address is None else address}}, f)

    def test_pure_helper_found(self):
        rows = [{"height": 61, "producer": "z1other"},
                {"height": 62, "producer": self.address, "hash": "hash-62"}]
        found = mixed.find_producer_momentum(rows, self.address, 60)
        self.assertEqual(62, found["height"])
        self.assertEqual("hash-62", found["hash"])

    def test_pure_helper_not_found(self):
        rows = [{"height": height, "producer": "z1other"} for height in range(61, 91)]
        self.assertIsNone(mixed.find_producer_momentum(rows, self.address, 60))

    def test_pure_helper_excludes_production_at_or_before_boundary(self):
        rows = [{"height": 59, "producer": self.address},
                {"height": 60, "producer": self.address},
                {"height": 61, "producer": "z1other"}]
        self.assertIsNone(mixed.find_producer_momentum(rows, self.address, 60))

    def test_existing_production_is_found_with_bounded_reads(self):
        calls = []

        def fake_result(node, method, params=None, exec_mode=False):
            self.assertEqual("rpc", node)
            self.assertEqual("ledger.getMomentumsByHeight", method)
            calls.append(params)
            first, count = params
            return {"list": [{
                "height": height,
                "hash": f"hash-{height}",
                "producer": self.address if height == 124 else "z1other0",
            } for height in range(first, first + count)]}

        with tempfile.TemporaryDirectory() as directory:
            self.config_assets(directory)
            args = argparse.Namespace(node="pillar", after_height=60, deadline=60, exec=False)
            stdout = io.StringIO()
            with mock.patch.object(mixed, "ASSETS", directory), \
                    mock.patch.object(mixed, "expected_producers", return_value=self.expected), \
                    mock.patch.object(mixed, "frontier", return_value={"currentHeight": 125}), \
                    mock.patch.object(mixed, "result", side_effect=fake_result), \
                    mock.patch.object(mixed.time, "time", return_value=1000), \
                    contextlib.redirect_stdout(stdout):
                code = mixed.cmd_wait_producer(args)
        self.assertEqual(0, code)
        self.assertEqual([[61, 60], [121, 5]], calls)
        self.assertTrue(all(count <= 60 for _, count in calls))
        self.assertIn("height 124", stdout.getvalue())
        self.assertIn("hash-124", stdout.getvalue())

    def test_non_genesis_producer_is_rejected_before_polling(self):
        with tempfile.TemporaryDirectory() as directory:
            self.config_assets(directory, address="z1foreign")
            args = argparse.Namespace(node="pillar", after_height=60, deadline=0, exec=False)
            with mock.patch.object(mixed, "ASSETS", directory), \
                    mock.patch.object(mixed, "expected_producers", return_value=self.expected), \
                    mock.patch.object(mixed, "frontier") as frontier, \
                    contextlib.redirect_stderr(io.StringIO()):
                code = mixed.cmd_wait_producer(args)
        self.assertEqual(1, code)
        frontier.assert_not_called()

    def test_no_matching_production_times_out(self):
        with tempfile.TemporaryDirectory() as directory:
            self.config_assets(directory)
            args = argparse.Namespace(node="pillar", after_height=60, deadline=0, exec=False)
            with mock.patch.object(mixed, "ASSETS", directory), \
                    mock.patch.object(mixed, "expected_producers", return_value=self.expected), \
                    mock.patch.object(mixed, "frontier", return_value={"currentHeight": 60}), \
                    mock.patch.object(mixed.time, "time", side_effect=[1000, 1001]), \
                    mock.patch.object(mixed.time, "sleep") as sleep, \
                    contextlib.redirect_stderr(io.StringIO()):
                code = mixed.cmd_wait_producer(args)
        self.assertEqual(1, code)
        sleep.assert_not_called()


class NormalizationChecks(unittest.TestCase):
    def test_momentum_version_and_public_key_are_never_suppressed(self):
        a = {"list": [{"version": 1, "publicKey": "key-a"}]}
        version = {"list": [{"version": 2, "publicKey": "key-a"}]}
        public_key = {"list": [{"version": 1, "publicKey": "key-b"}]}
        for changed in (version, public_key):
            with self.subTest(changed=changed):
                self.assertNotEqual(
                    mixed.normalize(a, "ledger.getMomentumsByHeight", dev=True),
                    mixed.normalize(changed, "ledger.getMomentumsByHeight", dev=True))

    def test_token_and_pillar_names_are_never_suppressed(self):
        for method in ("embedded.token.getAll", "embedded.pillar.getAll"):
            a = {"list": [{"name": "original"}]}
            b = {"list": [{"name": "changed"}]}
            with self.subTest(method=method):
                self.assertNotEqual(mixed.normalize(a, method), mixed.normalize(b, method))

    def test_pillar_cache_fields_are_suppressed_only_for_get_all_items(self):
        a = {"list": [{"name": "p", "rank": 1, "weight": "2", "currentStats": {"n": 1}}]}
        b = {"list": [{"name": "p", "rank": 9, "weight": "8", "currentStats": {"n": 7}}]}
        self.assertEqual(mixed.normalize(a, "embedded.pillar.getAll"),
                         mixed.normalize(b, "embedded.pillar.getAll"))
        self.assertNotEqual(mixed.normalize(a, "embedded.pillar.getByOwner"),
                            mixed.normalize(b, "embedded.pillar.getByOwner"))
        self.assertNotEqual(mixed.normalize(a, "embedded.token.getAll"),
                            mixed.normalize(b, "embedded.token.getAll"))

    def test_stats_suppression_is_root_and_method_specific(self):
        os_a = {"platform": "a", "memoryFree": 1}
        os_b = {"platform": "b", "memoryFree": 2}
        self.assertEqual({}, mixed.normalize(os_a, "stats.osInfo"))
        self.assertEqual({}, mixed.normalize(os_b, "stats.osInfo"))
        net_a = {"numPeers": 1, "peers": [], "self": {"name": "a"}}
        net_b = {"numPeers": 9, "peers": [{"name": "b"}], "self": {"name": "b"}}
        self.assertEqual({}, mixed.normalize(net_a, "stats.networkInfo"))
        self.assertEqual({}, mixed.normalize(net_b, "stats.networkInfo"))
        # Only fields actually served by each method are suppressed.
        self.assertNotEqual(mixed.normalize(os_a, "stats.networkInfo"),
                            mixed.normalize(os_b, "stats.networkInfo"))
        self.assertNotEqual(mixed.normalize(os_a), mixed.normalize(os_b))

    def test_dev_momentum_price_additions_are_narrowly_suppressed(self):
        old = {"list": [{"height": 2, "version": 1, "publicKey": "same"}]}
        dev = {"list": [{"height": 2, "version": 1, "publicKey": "same",
                         "nextWorkPrice": 100, "nextFusionPrice": 200}]}
        self.assertEqual(mixed.normalize(old, "ledger.getMomentumsByHeight"),
                         mixed.normalize(dev, "ledger.getMomentumsByHeight", dev=True))
        self.assertNotEqual(mixed.normalize(old, "ledger.getMomentumsByHeight"),
                            mixed.normalize(dev, "ledger.getMomentumsByHeight", dev=False))
        self.assertNotEqual(mixed.normalize({}, "embedded.token.getAll"),
                            mixed.normalize(dev, "embedded.token.getAll", dev=True))


class VerdictChecks(unittest.TestCase):
    def verdict(self, report):
        with tempfile.NamedTemporaryFile(mode="w") as f:
            json.dump(report, f)
            f.flush()
            with contextlib.redirect_stdout(io.StringIO()):
                return mixed.cmd_verdict(argparse.Namespace(file=f.name))

    def test_only_literal_true_passes(self):
        self.assertEqual(0, self.verdict({"ok": True}))
        self.assertEqual(1, self.verdict({"ok": False}))
        self.assertEqual(1, self.verdict({"ok": "true"}))
        self.assertEqual(1, self.verdict({}))


class SnapshotChecks(unittest.TestCase):
    def setUp(self):
        self.expected = {f"z1producer{i}" for i in range(12)}

    def run_snapshot(self, heights=None, hash_overrides=None, rows=None,
                     restart_counts=None, gap_after_height=None, restart_window=None):
        heights = heights or {n: 60 for n in mixed.NODES}
        hash_overrides = hash_overrides or {}
        restart_counts = restart_counts or {}
        rows = momentum_rows(self.expected) if rows is None else rows
        momentum_calls = []

        def fake_frontier(node, exec_mode=False):
            return {"currentHeight": heights[node], "state": 2}

        def fake_momentum(node, height, exec_mode=False):
            momentum_calls.append((node, height))
            value = hash_overrides.get((node, height), f"chain-{height}")
            if isinstance(value, Exception):
                raise value
            if value is None:
                return None
            return {"height": height, "hash": value}

        def fake_result(node, method, params=None, exec_mode=False):
            if method == "ledger.getMomentumsByHeight":
                self.assertEqual("rpc", node)
                return {"list": rows}
            if method == "stats.processInfo":
                if node in mixed.DEFAULT_DEV:
                    return {"version": "v0.0.10-alphanet-1-gabc", "commit": "devsha"}
                return {"version": "v0.0.10", "commit": ""}
            raise AssertionError(method)

        def fake_restarts(node):
            return {"restartCount": restart_counts.get(node, 0),
                    "status": "running", "exitCode": 0}

        with mock.patch.object(mixed, "frontier", side_effect=fake_frontier), \
                mock.patch.object(mixed, "momentum_at", side_effect=fake_momentum), \
                mock.patch.object(mixed, "result", side_effect=fake_result), \
                mock.patch.object(mixed, "restarts", side_effect=fake_restarts), \
                mock.patch.object(mixed, "expected_producers", return_value=self.expected), \
                mock.patch.object(mixed, "dev_commit", return_value="devsha"):
            snap = mixed.snapshot(60, False, gap_after_height=gap_after_height,
                                  restart_window=restart_window)
        return snap, momentum_calls

    def test_valid_snapshot_has_clear_empty_errors(self):
        snap, calls = self.run_snapshot()
        self.assertTrue(snap["ok"], snap["errors"])
        self.assertEqual([], snap["errors"])
        self.assertTrue(snap["oneChain"])
        self.assertEqual(12, len(calls))
        self.assertEqual(["60"], list(snap["hashesByHeight"]))

    def test_fork_above_lowest_frontier_fails(self):
        heights = {n: 60 for n in mixed.NODES}
        heights["pillar"] = 62
        heights["rpc"] = 61
        snap, calls = self.run_snapshot(
            heights=heights, hash_overrides={("rpc", 61): "fork-61"})
        self.assertFalse(snap["ok"])
        self.assertFalse(snap["oneChain"])
        self.assertEqual(["60", "61", "62"], list(snap["hashesByHeight"]))
        self.assertTrue(any("height 61" in e and "contradictory" in e
                            for e in snap["errors"]))
        self.assertIn(("rpc", 61), calls)
        self.assertIn(("pillar", 62), calls)
        self.assertNotIn(("observer", 61), calls)

    def test_missing_answer_at_any_checked_height_fails(self):
        heights = {n: 60 for n in mixed.NODES}
        heights["rpc"] = 61
        snap, _ = self.run_snapshot(
            heights=heights, hash_overrides={("rpc", 61): None})
        self.assertFalse(snap["ok"])
        self.assertFalse(snap["oneChain"])
        self.assertTrue(any("height 61" in e and "rpc" in e
                            for e in snap["errors"]))

    def test_contradictory_common_height_answers_fail(self):
        snap, _ = self.run_snapshot(
            hash_overrides={("observer", 60): "observer-fork"})
        self.assertFalse(snap["ok"])
        self.assertTrue(any("height 60" in e and "contradictory" in e
                            for e in snap["errors"]))

    def test_restart_count_is_fatal_even_when_container_is_running(self):
        snap, _ = self.run_snapshot(restart_counts={"pillar4": 1})
        self.assertFalse(snap["ok"])
        self.assertTrue(any("RestartCount" in e and "pillar4" in e
                            for e in snap["errors"]))

    def test_twenty_second_gap_after_startup_is_fatal_by_default(self):
        rows = momentum_rows(self.expected)
        for row in rows[3:]:
            row["timestamp"] += 10
        snap, _ = self.run_snapshot(rows=rows)
        self.assertIn((3, 20), snap["gapsOver15s"])
        self.assertIn((3, 20), snap["fatalGaps"])
        self.assertEqual([], snap["gapsOver45s"])
        self.assertFalse(snap["ok"])
        self.assertTrue(any("height 3" in e and "over 15s" in e
                            for e in snap["errors"]))

    def test_gap_over_forty_five_seconds_is_fatal(self):
        rows = momentum_rows(self.expected)
        for row in rows[3:]:
            row["timestamp"] += 36
        snap, _ = self.run_snapshot(rows=rows)
        self.assertIn((3, 46), snap["gapsOver15s"])
        self.assertIn((3, 46), snap["gapsOver45s"])
        self.assertFalse(snap["ok"])
        self.assertTrue(any("over 15s" in e for e in snap["errors"]))

    def test_restart_overlapping_gap_is_allowed_and_reported_separately(self):
        rows = momentum_rows(self.expected)
        for row in rows[3:]:
            row["timestamp"] += 10
        snap, _ = self.run_snapshot(
            rows=rows, restart_window=("pillar3", 1045, 1055))
        self.assertTrue(snap["ok"], snap["errors"])
        self.assertEqual([], snap["fatalGaps"])
        self.assertEqual([3], [g["height"] for g in snap["allowedRestartGaps"]])
        self.assertEqual("pillar3", snap["allowedRestartGaps"][0]["restartNode"])
        self.assertEqual({"node": "pillar3", "start": 1045, "end": 1055},
                         snap["restartWindow"])

    def test_restart_nonoverlapping_gap_still_fails(self):
        rows = momentum_rows(self.expected)
        for row in rows[3:]:
            row["timestamp"] += 10
        snap, _ = self.run_snapshot(
            rows=rows, restart_window=("pillar3", 1051, 1070))
        self.assertFalse(snap["ok"])
        self.assertEqual([], snap["allowedRestartGaps"])
        self.assertIn((3, 20), snap["fatalGaps"])

    def test_gap_after_height_boundary_is_inclusive(self):
        rows = momentum_rows(self.expected)
        for row in rows[3:]:
            row["timestamp"] += 10
        for row in rows[4:]:
            row["timestamp"] += 10
        snap, _ = self.run_snapshot(rows=rows, gap_after_height=4)
        self.assertFalse(snap["ok"])
        self.assertEqual([(4, 20)], snap["fatalGaps"])
        self.assertIn((3, 20), snap["gapsOver15s"])
        self.assertIn((4, 20), snap["gapsOver15s"])
        self.assertFalse(any("height 3" in e for e in snap["errors"]))
        self.assertTrue(any("height 4" in e for e in snap["errors"]))

    def test_genesis_and_initial_startup_gaps_are_not_fatal(self):
        rows = momentum_rows(self.expected)
        base = rows[0]["timestamp"]
        rows[1]["timestamp"] = base + 100
        rows[2]["timestamp"] = rows[1]["timestamp"] + 100
        for i in range(3, len(rows)):
            rows[i]["timestamp"] = rows[i - 1]["timestamp"] + 10
        snap, _ = self.run_snapshot(rows=rows)
        self.assertEqual([], snap["gapsOver45s"])
        self.assertTrue(snap["ok"], snap["errors"])

    def test_exact_version_mapping_is_retained(self):
        snap, _ = self.run_snapshot()
        self.assertEqual({"dev": mixed.DEFAULT_DEV, "v0.0.10": mixed.DEFAULT_V0010},
                         snap["expectedVersionSplit"])
        self.assertEqual([], snap["versionErrors"])


class DiffChecks(unittest.TestCase):
    def setUp(self):
        self.overrides = {}
        self.before = {"rpc": {"height": 60, "hash": "anchor-60"},
                       "observer": {"height": 60, "hash": "anchor-60"}}
        self.after = copy.deepcopy(self.before)
        self.anchor_calls = {n: 0 for n in ("rpc", "observer")}
        self.params = []
        self.patches = [
            mock.patch.object(mixed, "dev_commit", return_value="devsha"),
            mock.patch.object(mixed, "result", side_effect=self.fake_result),
        ]
        for patcher in self.patches:
            patcher.start()

    def tearDown(self):
        for patcher in reversed(self.patches):
            patcher.stop()

    def fake_result(self, node, method, params=None, exec_mode=False):
        if method == "stats.processInfo":
            if node == "rpc":
                return {"version": "v0.0.10-alphanet-1-gabc", "commit": "devsha"}
            return {"version": "v0.0.10", "commit": ""}
        if method == "ledger.getFrontierMomentum":
            index = self.anchor_calls[node]
            self.anchor_calls[node] += 1
            values = self.before if index % 2 == 0 else self.after
            value = values[node]
            if isinstance(value, Exception):
                raise value
            return copy.deepcopy(value)
        self.params.append((node, method, params))
        value = self.overrides.get((node, method), {"same": True})
        if isinstance(value, Exception):
            raise value
        return copy.deepcopy(value)

    def run_diff(self):
        stdout = io.StringIO()
        with contextlib.redirect_stdout(stdout):
            code = mixed.cmd_diff(argparse.Namespace(exec=False))
        return code, json.loads(stdout.getvalue())

    def test_selected_scope_fixed_height_and_intended_plasma_gap(self):
        self.overrides[("rpc", "embedded.plasma.getVariables")] = {"basePlasma": 21000}
        self.overrides[("observer", "embedded.plasma.getVariables")] = RuntimeError(
            "observer embedded.plasma.getVariables: {'code': -32601, 'message': 'missing'}")
        code, report = self.run_diff()
        self.assertEqual(0, code, report)
        self.assertTrue(report["ok"])
        self.assertEqual("selected read-only methods; not complete RPC coverage",
                         report["scope"])
        self.assertEqual(12, len(report["selectedMethods"]))
        self.assertEqual([{"method": "embedded.plasma.getVariables", "missingOn": "v0.0.10"}],
                         report["intendedMethodGaps"])
        ledger_params = [p for n, m, p in self.params
                         if n == "rpc" and m == "ledger.getMomentumsByHeight"]
        self.assertEqual([[55, 6]], ledger_params)
        self.assertEqual({"rpc": 2, "observer": 2}, self.anchor_calls)

    def test_initial_anchor_disagreement_is_an_error(self):
        self.before["observer"] = {"height": 60, "hash": "different-60"}
        code, report = self.run_diff()
        self.assertEqual(1, code)
        self.assertFalse(report["ok"])
        self.assertTrue(any("disagree" in e for e in report["anchor"]["errors"]))

    def test_initial_frontier_height_disagreement_is_an_error(self):
        self.before["observer"] = {"height": 61, "hash": "anchor-60"}
        code, report = self.run_diff()
        self.assertEqual(1, code)
        self.assertFalse(report["ok"])
        self.assertTrue(any("height/hash disagree" in e
                            for e in report["anchor"]["errors"]))

    def test_changing_frontier_during_reads_is_rejected(self):
        self.after["rpc"] = {"height": 61, "hash": "changed-61"}
        code, report = self.run_diff()
        self.assertEqual(1, code)
        self.assertFalse(report["ok"])
        self.assertTrue(any("changed" in e for e in report["anchor"]["errors"]))

    def test_missing_anchor_is_an_error_not_a_pass(self):
        self.after["observer"] = None
        code, report = self.run_diff()
        self.assertEqual(1, code)
        self.assertFalse(report["ok"])
        self.assertTrue(any("after reads" in e for e in report["anchor"]["errors"]))

    def test_changed_momentum_version_and_public_key_produce_diffs(self):
        for field, changed in (("version", 2), ("publicKey", "other-key")):
            with self.subTest(field=field):
                dev = {"list": [{"height": 55, "version": 1, "publicKey": "key"}]}
                old = copy.deepcopy(dev)
                old["list"][0][field] = changed
                self.overrides[("rpc", "ledger.getMomentumsByHeight")] = dev
                self.overrides[("observer", "ledger.getMomentumsByHeight")] = old
                code, report = self.run_diff()
                self.assertEqual(1, code)
                self.assertIn("ledger.getMomentumsByHeight",
                              [d["method"] for d in report["unintendedDiffs"]])

    def test_changed_token_name_produces_a_diff(self):
        self.overrides[("rpc", "embedded.token.getAll")] = {
            "count": 1, "list": [{"name": "Original"}]}
        self.overrides[("observer", "embedded.token.getAll")] = {
            "count": 1, "list": [{"name": "Changed"}]}
        code, report = self.run_diff()
        self.assertEqual(1, code)
        self.assertIn("embedded.token.getAll",
                      [d["method"] for d in report["unintendedDiffs"]])

    def test_only_dev_momentum_price_additions_are_ignored(self):
        dev = {"list": [{"height": 55, "version": 1, "publicKey": "key",
                         "nextWorkPrice": 100, "nextFusionPrice": 200}]}
        old = {"list": [{"height": 55, "version": 1, "publicKey": "key"}]}
        self.overrides[("rpc", "ledger.getMomentumsByHeight")] = dev
        self.overrides[("observer", "ledger.getMomentumsByHeight")] = old
        code, report = self.run_diff()
        self.assertEqual(0, code, report)
        self.overrides[("observer", "ledger.getMomentumsByHeight")] = copy.deepcopy(dev)
        code, report = self.run_diff()
        self.assertEqual(1, code)
        self.assertIn("ledger.getMomentumsByHeight",
                      [d["method"] for d in report["unintendedDiffs"]])


class StallPredicateChecks(unittest.TestCase):
    def test_common_height_stall_threshold_and_initialization(self):
        self.assertFalse(mixed.common_height_stalled(None, 1000))
        self.assertFalse(mixed.common_height_stalled(1000, 1045))
        self.assertTrue(mixed.common_height_stalled(1000, 1045.001))


class FakeClock:
    def __init__(self, now=1000.0):
        self.now = now

    def time(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class SoakChecks(unittest.TestCase):
    def args(self, out, **changes):
        values = {
            "window": 60, "exec": False,
            "dev_nodes": ",".join(mixed.DEFAULT_DEV),
            "v0010_nodes": ",".join(mixed.DEFAULT_V0010),
            "minutes": 0.0002, "interval": 0.01,
            "out": out, "driver_every": 0.0,
            "driver_cmd": "", "require_driver": False,
        }
        values.update(changes)
        return argparse.Namespace(**values)

    def run_soak(self, args, clock=None, snapshots=None):
        clock = clock or FakeClock()
        stdout = io.StringIO()
        snapshot_patch = (mock.patch.object(mixed, "snapshot",
                                            return_value={"ok": True, "commonHeight": 60})
                          if snapshots is None else
                          mock.patch.object(mixed, "snapshot", side_effect=snapshots))
        with mock.patch.object(mixed.time, "time", side_effect=clock.time), \
                mock.patch.object(mixed.time, "sleep", side_effect=clock.sleep), \
                snapshot_patch, contextlib.redirect_stdout(stdout):
            code = mixed.cmd_soak(args)
        return code, stdout.getvalue()

    def test_nonfinite_or_nonpositive_duration_and_interval_fail_validation(self):
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            for field in ("minutes", "interval"):
                for value in (0, -1, math.nan, math.inf, -math.inf):
                    with self.subTest(field=field, value=value):
                        args = self.args(out, **{field: value})
                        with contextlib.redirect_stderr(io.StringIO()):
                            code, _ = self.run_soak(args)
                        self.assertEqual(2, code)
                        self.assertFalse(os.path.exists(out))

    def test_required_driver_must_be_present_during_argument_validation(self):
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            stderr = io.StringIO()
            with mock.patch.object(sys, "argv", [
                    "mixed-check.py", "soak", "--minutes", "1", "--out", out,
                    "--require-driver"]), contextlib.redirect_stderr(stderr):
                self.assertEqual(2, mixed.main())
            self.assertIn("--require-driver", stderr.getvalue())
            self.assertFalse(os.path.exists(out))

    def test_driver_remains_optional_for_short_generic_soak(self):
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            code, _ = self.run_soak(self.args(out))
            self.assertEqual(0, code)
            with open(out) as f:
                rounds = [json.loads(line) for line in f]
            self.assertEqual(2, len(rounds))
            self.assertTrue(all("driver" not in r for r in rounds))

    def test_complete_combined_driver_output_is_hashed_in_fresh_files(self):
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            command = ("python3 -c 'import sys; sys.stdout.write(\"x\" * 1500); "
                       "sys.stdout.flush(); sys.stderr.write(\"STDERR\"); sys.stderr.flush()'")
            code, _ = self.run_soak(self.args(out, driver_cmd=command, require_driver=True))
            self.assertEqual(0, code)
            with open(out) as f:
                rounds = [json.loads(line) for line in f]
            self.assertEqual(2, len(rounds))
            paths = []
            for record in rounds:
                driver = record["driver"]
                paths.append(driver["path"])
                self.assertEqual(directory, os.path.dirname(driver["path"]))
                self.assertEqual(0, driver["exit"])
                self.assertGreaterEqual(driver["seconds"], 0)
                self.assertNotIn("tail", driver)
                with open(driver["path"], "rb") as f:
                    output = f.read()
                self.assertEqual(1500 + len("STDERR"), len(output))
                self.assertEqual(b"x" * 1500 + b"STDERR", output)
                self.assertEqual(hashlib.sha256(output).hexdigest(), driver["sha256"])
            self.assertEqual(2, len(set(paths)))

    def test_failed_driver_fails_soak(self):
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            args = self.args(out, minutes=0.0001,
                             driver_cmd="python3 -c 'import sys; sys.exit(7)'")
            code, _ = self.run_soak(args)
            self.assertEqual(1, code)
            with open(out) as f:
                record = json.loads(f.readline())
            self.assertEqual(7, record["driver"]["exit"])

    def test_failed_snapshot_fails_soak(self):
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            code, _ = self.run_soak(self.args(out), snapshots=[{"ok": False}, {"ok": True}])
            self.assertEqual(1, code)

    def test_common_height_stall_fails_without_an_internal_window_gap(self):
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            args = self.args(out, minutes=2, interval=46)
            code, _ = self.run_soak(args)
            self.assertEqual(1, code)
            with open(out) as f:
                rounds = [json.loads(line) for line in f]
            self.assertEqual(3, len(rounds))
            self.assertTrue(rounds[0]["ok"])
            self.assertFalse(rounds[1]["ok"])
            self.assertEqual(46, rounds[1]["commonHeightStallSeconds"])
            self.assertTrue(any("commonHeight has not advanced" in e
                                for e in rounds[1]["errors"]))
            self.assertNotIn("gapsOver45s", rounds[1])

    def test_common_height_advance_resets_stall_timer(self):
        snapshots = [{"ok": True, "commonHeight": height} for height in (60, 61, 62)]
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            args = self.args(out, minutes=2, interval=46)
            code, _ = self.run_soak(args, snapshots=snapshots)
            self.assertEqual(0, code)
            with open(out) as f:
                rounds = [json.loads(line) for line in f]
            self.assertTrue(all(r["ok"] for r in rounds))
            self.assertTrue(all("commonHeightStallSeconds" not in r for r in rounds))

    def test_stall_timer_starts_on_first_valid_snapshot(self):
        snapshots = [{"ok": False},
                     {"ok": True, "commonHeight": 60},
                     {"ok": True, "commonHeight": 61}]
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            args = self.args(out, minutes=2, interval=46)
            code, _ = self.run_soak(args, snapshots=snapshots)
            self.assertEqual(1, code)  # the first snapshot itself failed
            with open(out) as f:
                rounds = [json.loads(line) for line in f]
            self.assertNotIn("commonHeightStallSeconds", rounds[1])
            self.assertNotIn("commonHeightStallSeconds", rounds[2])

    def test_zero_completed_rounds_fails(self):
        with tempfile.TemporaryDirectory() as directory:
            out = os.path.join(directory, "soak.jsonl")
            clock = FakeClock()
            with mock.patch.object(mixed.time, "time", side_effect=[1000.0, 2000.0]), \
                    mock.patch.object(mixed, "snapshot") as snap, \
                    contextlib.redirect_stdout(io.StringIO()):
                code = mixed.cmd_soak(self.args(out))
            self.assertEqual(1, code)
            snap.assert_not_called()
            with open(out) as f:
                self.assertEqual("", f.read())


if __name__ == "__main__":
    unittest.main()
