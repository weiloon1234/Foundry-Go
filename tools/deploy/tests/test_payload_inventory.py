"""Read-only physical stock, including incomplete name and size observations."""
from contextlib import ExitStack
from pathlib import Path
import os
from unittest.mock import patch
import uuid

import test_feature_wiring as wiring
import test_rollback_import as imported
import admission
import artifacts
import contracts as c
import payload_inventory as payload
import release
import report


class PayloadInventoryTests(wiring.FeatureWiringFixture):
    bootstrap = imported.RollbackImportTests.bootstrap
    activate = imported.RollbackImportTests.activate
    pair = imported.RollbackImportTests.pair

    def observation(self, **kwargs):
        return payload.observe(self.host, self.entry, self.host.load_state(self.entry), **kwargs)

    def reported(self, uid):
        with patch.object(report.os, "geteuid", return_value=uid):
            return report.collect_report(self.host)["projects"][0]["instances"][0]

    def test_status_inventory_before_first_selection(self):
        self.bootstrap()
        empty = self.request("status")["admission_use"]
        self.assertEqual(empty["releases"]["observed"], 0)
        self.assertEqual(empty["artifact_trees"]["observed"], 0)
        self.assertEqual([], admission.use_high(empty))
        self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=str(uuid.uuid4()))
        observed = self.request("status")["admission_use"]
        self.assertEqual(observed["releases"]["observed"], 1)
        self.assertEqual(observed["artifact_trees"]["used"], 1)
        self.assertEqual(observed, self.reported(0)["admission_use"])
        self.assertNotIn("units", observed)

    def test_root_report_partial_inventory_keeps_other_blocks(self):
        self.pair()
        directory = self.peers[0].parents[3]
        scandir = os.scandir
        def denied(path):
            if path == directory:
                raise PermissionError
            return scandir(path)
        with patch.object(os, "scandir", side_effect=denied):
            result = self.reported(0)
            observed = result["admission_use"]
            self.assertIn("services", result)
            self.assertIn("operations", observed)
            self.assertTrue(observed["artifact_trees"]["inventory_incomplete"])
            self.assertEqual(observed["artifact_trees"]["observed"], 0)
            self.assertEqual(observed["releases"]["observed"], 2)
        expired = self.observation(deadline=0)
        self.assertTrue(expired["releases"]["inventory_incomplete"])
        self.assertTrue(expired["artifact_trees"]["inventory_incomplete"])
        self.assertEqual(expired["releases"]["used"], 0)

    def test_nonroot_report_never_opens_private_inventory(self):
        self.bootstrap()
        with patch.object(payload, "add", side_effect=AssertionError("opened payload inventory")):
            self.assertNotIn("admission_use", self.reported(1000))
            self.activate()
            self.assertNotIn("admission_use", self.reported(1000))

    def test_oversized_unknown_and_proved_counts_are_separate(self):
        self.pair()
        first = self.peers[0]
        first.with_name("a" * 64).mkdir(mode=0o555)
        with patch.object(payload, "BYTE_ENVELOPE", 1):
            observed = self.observation()
        releases, leaves = observed["releases"], observed["artifact_trees"]
        self.assertEqual((releases["oversized_count"], leaves["oversized_count"]), (2, 1))
        members = self.manifest["deployment"]["artifacts"][0]["members"]
        self.assertEqual(leaves["oversized_declared_bytes"], sum(m["size"] for m in members))
        self.assertTrue(leaves["size_incomplete"])
        self.assertEqual((leaves["observed"], leaves["used"], leaves["unknown"]), (2, 2, 1))
        for block in (releases, leaves):
            self.assertEqual((block["reclaimable"], block["detached"], block["bound"]), (0, 0, None))
        with patch.object(admission, "MAX_ENTRIES", 1):
            partial = self.observation()["releases"]
        self.assertEqual(partial["observed"], 1)
        self.assertTrue(partial["inventory_incomplete"])
        self.assertEqual(partial["metadata_eligible"], 0)

    def test_metadata_eligible_excludes_review_and_window(self):
        self.pair()
        entry = {**self.entry, "profile": {**self.profile, "retention": {**self.profile["retention"], "server_releases": 1}}}
        state = self.host.load_state(entry)
        self.assertEqual(payload.observe(self.host, entry, state)["releases"]["metadata_eligible"], 0)
        from host import operation_trails
        for trail in operation_trails(self.host).iterdir():
            plan = trail / "release-plan.json"
            if plan.is_file() and c.read_json(plan)["public"]["release"] == self.target:
                trail.rename(trail.with_suffix(".fixture"))
        observed = payload.observe(self.host, entry, state)
        self.assertEqual((observed["releases"]["metadata_eligible"], observed["releases"]["reclaimable"]), (1, 0))

    def test_inventory_adds_no_hash_size_proc_or_probe_calls(self):
        self.pair()
        state = self.host.load_state(self.entry)
        files = []
        import hashlib
        real_open = Path.open
        def metadata(path, *args, **kwargs):
            files.append(path)
            self.assertNotIn("proc", path.parts)
            self.assertTrue(path.name.endswith(".json"))
            return real_open(path, *args, **kwargs)
        with ExitStack() as stack:
            for obj, name in ((hashlib, "sha256"), (Path, "rglob"), (os, "walk"), (self.host, "run"),
                              (release, "app"), (artifacts, "verify_tree"), (wiring.services, "probe")):
                stack.enter_context(patch.object(obj, name, side_effect=AssertionError(name)))
            stack.enter_context(patch.object(Path, "open", metadata))
            observed = payload.observe(self.host, self.entry, state)
        self.assertEqual(observed["releases"]["used"], 2)
        self.assertFalse(observed["releases"]["inventory_incomplete"])
        self.assertIn(self.tree / "manifest.json", files)

    def test_slice1_preserves_all_live_release_and_artifact_objects(self):
        self.pair()
        base = self.host.paths.opt(self.entry["name"])
        def stock():
            return {p: (p.stat().st_ino, p.stat().st_mode, p.stat().st_mtime_ns)
                    for name in ("releases", "artifacts") for p in (base / name).rglob("*")}
        before = stock()
        for _ in range(2):
            observed = self.request("status")["admission_use"]
            self.assertEqual(observed["artifact_trees"]["observed"], 1)
            self.assertEqual(self.reported(0)["admission_use"]["releases"], observed["releases"])
        self.assertEqual(stock(), before)
