"""Release retention and its irreversible boundary on isolated host trees."""
from contextlib import contextmanager
from dataclasses import asdict
import errno
import os
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import patch
import uuid

from test_feature_wiring import FeatureWiringFixture
from test_release import ProcessHost
from test_contracts import fixture
import admission
import contracts as c
import feature_lifecycle
import operations
import payload_inventory as payload
import recover
import release
import release_retention as retention
import services


def version(index):
    return f"20261101T0000{index:02}Z-abcdef12"


class RemovalTests(unittest.TestCase):
    def setUp(self):
        workspace = self.enterContext(tempfile.TemporaryDirectory())
        self.host = ProcessHost(workspace)
        _, _, self.entry = fixture()
        self.entry["profile"]["retention"]["server_releases"] = 2
        self.base = self.host.paths.opt(self.entry["name"])
        self.canonical = self.base / "releases"
        self.canonical.mkdir(parents=True)
        self.detached = self.base / "releases-removing"
        self.host.owned_write(self.host.paths.p("/proc/self/mountinfo"), "1 0 0:1 / / rw - ext4 /dev/fixture rw\n")
        self.deadline = time.monotonic() + 30
        self.request = {"profile": self.entry["profile"]}

    def tree(self, index, *, declaration=True, foreign=False):
        number = index
        path = self.canonical / version(number)
        path.mkdir()
        (path / "body").write_bytes(b"payload")
        manifest = {"schema": 1, "layout_version": c.LAYOUT_VERSION, "project_id": self.entry["project_id"],
                    "instance_id": self.entry["profile"]["instance_id"], "instance": self.entry["name"],
                    "environment": self.entry["environment"], "architecture": self.entry["profile"]["architecture"],
                    "native_imaging": False, "version": path.name, "commit": "abcdef12", "built_at": c.now(),
                    "tree_state": "clean", "source_kind": "git_archive", "source_sha256": "a" * 64,
                    "files": dict.fromkeys(("artisan", "config/deploy.toml", "public/index.html",
                                           f"private-source-maps/{path.name}/app.js.map"), "0" * 64)}
        if foreign:
            manifest["project_id"] = str(uuid.uuid4())
        c.atomic_json(path / "manifest.json", manifest)
        if declaration:
            index = release.declaration_index(self.host, self.entry, manifest)
            checksum, topology = f"{number:064x}", "b" * 64
            digest = c.canonical_digest(manifest)
            index.parent.mkdir(parents=True, exist_ok=True)
            c.atomic_json(index, {"archive_key": checksum, "topology_sha256": topology, "manifest_sha256": digest}, 0o600)
            backing = index.parents[1] / checksum / (topology + ".json")
            backing.parent.mkdir(exist_ok=True)
            c.atomic_json(backing, {"schema": 1, "archive_sha256": checksum,
                                    "topology_sha256": topology, "manifest_sha256": digest}, 0o600)
        return path

    def collect(self, pins=(), *, observe=None):
        def scan(host, request, owner, receipt, scan, result, deadline):
            return payload.detach_parent(host, self.entry), retention.eligible(scan, self.entry, set(pins), result)
        with patch.object(retention, "scan_pass", side_effect=observe or scan):
            return retention.collect(self.host, self.request, {}, {"ok": True})

    def membership(self):
        return {path.name for path in self.canonical.iterdir()}

    def test_literal_parity_window_and_reader_at_e(self):
        keep = {version(i) for i in (2, 3, 4)}
        state = {"current": {"version": version(2)}, "previous": {"version": version(3)},
                 "last_attempt": {"release": version(4)}}
        for feature_at_e in (False, True):
            with self.subTest(feature_at_e=feature_at_e):
                for i in range(1, 9):
                    if not (self.canonical / version(i)).exists():
                        self.tree(i)
                release.prune(self.host, self.entry, state)
                self.assertEqual(self.membership(), keep | {version(7), version(8)})
                for i in (1, 5, 6):
                    self.tree(i)
                attempted = []
                detach = retention._detach

                def record(host, source, *args):
                    attempted.append(source.name)
                    return detach(host, source, *args)

                pins = keep | ({version(5)} if feature_at_e else set())
                with patch.object(retention, "_detach", side_effect=record):
                    result = self.collect(pins)
                self.assertEqual(attempted, [version(i) for i in ((1, 6) if feature_at_e else (1, 5, 6))])
                self.assertEqual(self.membership(), pins | {version(7), version(8)})
                self.assertFalse(result["release_retention"]["inventory_incomplete"])

    def test_literal_parity_declaration_and_foreign_entries(self):
        self.tree(1)
        self.tree(2, declaration=False)
        foreign = self.tree(3, foreign=True)
        (self.canonical / version(4)).symlink_to(foreign)
        (self.canonical / version(5)).touch()
        for index in (6, 7):
            self.tree(index)
        result = self.collect()
        self.assertEqual(result["release_retention"], dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=True))
        self.assertEqual(self.membership(), {version(i) for i in range(2, 8)})
        with self.assertRaises(c.DeployError):
            release.prune(self.host, self.entry, {})
        self.assertTrue(all((self.canonical / version(i)).stat() for i in (3, 4, 5)))
        # The invalid manifest raises in standard prune; remove the obstruction from
        # this fixture to observe its independent no-declaration behavior.
        foreign.rename(self.base / "foreign")
        release.prune(self.host, self.entry, {})
        self.assertFalse((self.canonical / version(2)).exists())

    def test_four_jobs_and_invalid_mounted_and_mismatched_candidates_spend_zero(self):
        for i in range(1, 11):
            self.tree(i, foreign=i == 2)
        one = self.canonical / version(1)
        mount = self.host.paths.p("/proc/self/mountinfo")
        with mount.open("a") as stream:
            stream.write(f"2 1 0:2 / {one}/nested\\040mount rw - tmpfs tmpfs rw\n")
        manifest = c.read_json(self.canonical / version(3) / "manifest.json")
        index = release.declaration_index(self.host, self.entry, manifest)
        row = c.read_json(index)
        backing = index.parents[1] / row["archive_key"] / (row["topology_sha256"] + ".json")
        c.atomic_json(backing, {**c.read_json(backing), "topology_sha256": "c" * 64}, 0o600)
        maps = self.host.paths.data(self.entry["name"]) / "private-source-maps" / version(4)
        maps.mkdir(parents=True)
        (maps / "keep.map").write_text("private map")
        declaration_files = {path: path.read_bytes() for path in index.parents[1].rglob("*.json")}
        response = self.collect()
        self.assertEqual(response["release_retention"], dict(removed=4, remaining_removable=1, detached=0, inventory_incomplete=True))
        self.assertEqual(self.membership(), {version(i) for i in (1, 2, 3, 8, 9, 10)})
        self.assertEqual({path: path.read_bytes() for path in declaration_files}, declaration_files)
        self.assertEqual((maps / "keep.map").read_text(), "private map")

    def test_normal_backlog_and_unlocked_device_checked_deletion(self):
        for i in range(1, 9):
            self.tree(i)
        locks = []
        lock, delete = self.host.lock, retention.delete_detached

        @contextmanager
        def track(name, timeout):
            self.assertEqual(timeout, 0)
            with lock(name, timeout=timeout):
                locks.append(name)
                try:
                    yield
                finally:
                    locks.pop()

        def unlocked(*arguments):
            self.assertEqual(locks, [])
            return delete(*arguments)

        existing = admission.protected_directory(self.host, self.detached, 0o700) / (version(5) + "." + "f" * 32)
        existing.mkdir()
        (existing / "original").touch()
        outside = self.base / "outside"
        outside.mkdir()
        (outside / "keep").touch()
        (self.canonical / version(1) / "linked").symlink_to(outside)
        with patch.object(self.host, "lock", side_effect=track), patch.object(retention, "delete_detached", side_effect=unlocked):
            response = self.collect()
        self.assertEqual(response["release_retention"], dict(removed=4, remaining_removable=2, detached=1, inventory_incomplete=False))
        self.assertTrue((outside / "keep").exists() and (existing / "original").exists())
        self.assertNotIn("warnings", response)

    def test_cut_points_and_partial_failures(self):
        for index, cut in enumerate(("before rename", "between parent syncs", "during deletion", "after rmdir"), 1):
            with self.subTest(cut=cut):
                source = self.tree(index)
                result = retention.Result(remaining_removable=1)
                jobs = []
                stamp = uuid.UUID(int=index)
                with patch.object(retention.uuid, "uuid4", return_value=stamp):
                    if cut == "before rename":
                        with patch.object(Path, "rename", side_effect=OSError(errno.EXDEV, "mounted parent")):
                            retention._detach(self.host, source, self.detached, retention.file_identity(source.stat()), result, jobs, self.deadline)
                    else:
                        sync = admission._fsync_directory
                        def sync_parent(path):
                            if cut == "between parent syncs" and path == self.canonical:
                                raise OSError("interrupted before second sync")
                            sync(path)
                        with patch.object(admission, "_fsync_directory", side_effect=sync_parent):
                            retention._detach(self.host, source, self.detached, retention.file_identity(source.stat()), result, jobs, self.deadline)
                detached = self.detached / (source.name + "." + stamp.hex)
                if cut == "before rename":
                    self.assertTrue(source.is_dir())
                    self.assertFalse(jobs or detached.exists())
                    self.assertEqual((result.removed, result.remaining_removable, result.detached), (0, 1, 0))
                elif cut == "between parent syncs":
                    self.assertFalse(source.exists() or jobs)
                    self.assertTrue((detached / "body").is_file())
                    self.assertEqual((result.removed, result.remaining_removable, result.detached), (0, 0, 1))
                else:
                    def partial(fd, device):
                        os.unlink("body", dir_fd=fd)
                        raise OSError("interrupted deletion")
                    seam = patch.object(retention, "unlink_contents", side_effect=partial) if cut == "during deletion" else patch.object(os, "fsync", side_effect=OSError)
                    with seam, self.assertRaises(OSError):
                        retention.delete_detached(*jobs[0], result)
                    self.assertFalse(source.exists())
                    self.assertEqual(detached.is_dir(), cut == "during deletion")
                    self.assertFalse((detached / "body").exists())
                    self.assertEqual((result.removed, result.remaining_removable, result.detached), (0, 0, int(detached.exists())))

    def test_destination_collision_and_replaced_source_or_detached_identity(self):
        source = self.tree(1)
        original = retention.file_identity(source.stat())
        parent = admission.protected_directory(self.host, self.detached, 0o700)
        stamp = uuid.uuid4()
        target = parent / (source.name + "." + stamp.hex)
        target.mkdir()
        (target / "keep").touch()
        result = retention.Result(remaining_removable=1, detached=1)
        jobs = []
        with patch.object(retention.uuid, "uuid4", return_value=stamp):
            retention._detach(self.host, source, parent, original, result, jobs, self.deadline)
        self.assertTrue(source.exists() and (target / "keep").is_file())
        self.assertEqual((result.remaining_removable, result.detached, jobs), (1, 1, []))
        source.rename(self.base / "original")
        source.mkdir()
        retention._detach(self.host, source, parent, original, result, jobs, self.deadline)
        self.assertIsNone(result.remaining_removable)
        self.assertFalse(jobs)
        with self.assertRaises(c.DeployError):
            retention.delete_detached(target, original, result)
        self.assertTrue((target / "keep").exists())

    def test_cross_device_directory_stops_before_descent(self):
        source = self.tree(1)
        (source / "mount").mkdir()
        (source / "mount" / "keep").touch()
        result = retention.Result(remaining_removable=1)
        jobs = []
        retention._detach(self.host, source, self.detached, retention.file_identity(source.stat()), result, jobs, self.deadline)
        target, identity = jobs[0]
        fstat = os.fstat
        inode = (target / "mount").stat().st_ino
        def device(fd):
            info = fstat(fd)
            if info.st_ino == inode:
                fields = list(info)
                fields[2] += 1
                return os.stat_result(fields)
            return info
        with patch.object(os, "fstat", side_effect=device), self.assertRaises(c.DeployError):
            retention.delete_detached(target, identity, result)
        self.assertTrue((target / "mount" / "keep").exists())

    def test_budget_and_mount_read_fail_closed_and_detached_count_is_independent(self):
        for i in range(1, 5):
            self.tree(i)
        with patch.object(admission, "MAX_ENTRIES", 2):
            self.assertIsNone(self.collect()["release_retention"]["remaining_removable"])
        with patch.object(retention, "SCAN_SECONDS", 0):
            self.assertIsNone(self.collect()["release_retention"]["remaining_removable"])
        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        snapshot = mountinfo.read_bytes()
        mountinfo.write_bytes(b"malformed\n")
        self.assertIsNone(self.collect()["release_retention"]["remaining_removable"])
        mountinfo.unlink()
        self.assertIsNone(self.collect()["release_retention"]["remaining_removable"])
        mountinfo.write_bytes(snapshot)
        self.assertEqual(len(self.membership()), 4)
        parent = admission.protected_directory(self.host, self.detached, 0o700)
        for i in range(7):
            (parent / (version(i) + "." + "a" * 32)).mkdir()
        with patch.object(admission, "MAX_ENTRIES", 4):
            response = self.collect()["release_retention"]
        self.assertEqual(response, dict(removed=2, remaining_removable=0, detached=4, inventory_incomplete=True))
        self.assertEqual(len(list(parent.iterdir())), 7)


class ReaderTests(FeatureWiringFixture):
    def setUp(self):
        super().setUp()
        self.build_archive(independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        tools = self.host.read_registry()["tools"]
        self.bundle = self.host.paths.p(tools["active_path"])
        self.host.owned_write(self.host.paths.p("/proc/self/mountinfo"), "1 0 0:1 / / rw - ext4 /dev/fixture rw\n")
        self.enterContext(patch.object(retention, "__file__", str(self.bundle / "lib/release_retention.py")))
        self.operation = str(uuid.uuid4())
        self.activation = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": self.operation}
        plan = self.request("release-plan", **self.activation)
        self.activation["plan_token"] = plan["plan_token"]
        response = self.request("activate", **self.activation)
        self.profile = response["profile_update"]
        self.entry = self.host.require_identity(self.project, self.profile)[1]
        self.store, self.selection, self.inventory, self.launch = feature_lifecycle.load(self.host, self.entry)
        self.trail = operations.directory(self.host, self.operation)
        self.saved = c.read_json(self.trail / "request.json")
        self.owner = c.read_json(self.trail / "owner.json")
        self.receipt = c.read_json(self.trail / "result.json")
        self.assertEqual(response["release_retention"], dict(removed=0, remaining_removable=0, detached=0, inventory_incomplete=False))

    def collect(self):
        return retention.collect(self.host, self.saved, self.owner, self.receipt)

    def refused(self):
        result = self.collect()
        self.assertTrue(result["ok"])
        self.assertEqual(result["warnings"].count("retention_incomplete"), 1)
        self.assertEqual(result["release_retention"], dict(removed=0, remaining_removable=None, detached=0, inventory_incomplete=True))

    def test_replay_returns_durable_receipt_without_retention(self):
        with patch.object(retention, "collect", side_effect=AssertionError("replayed receipt started retention")):
            self.assertEqual(self.request("activate", **self.activation), self.receipt)

    def test_post_success_removal_failure_warns_once_and_receipt_replays(self):
        old = release.release_path(self.host, self.entry, version(1))
        old.mkdir()
        (old / "fixture").touch()
        original = (self.trail / "result.json").read_bytes()
        with patch.object(retention, "eligible", return_value=[(old, retention.file_identity(old.stat()))]), \
             patch.object(retention, "delete_detached", side_effect=OSError("unlink failed")):
            receipt = {**self.receipt, "warnings": [*self.receipt.get("warnings", []), "retention_incomplete"]}
            result = self.collect()
            self.assertTrue(result["ok"])
            self.assertEqual(result["warnings"].count("retention_incomplete"), 1)
            self.assertEqual(result["release_retention"], dict(removed=0, remaining_removable=0, detached=1, inventory_incomplete=True))
            annotated = retention.collect(self.host, self.saved, self.owner, receipt)
            self.assertEqual(annotated["warnings"].count("retention_incomplete"), 1)
        self.assertEqual((self.trail / "result.json").read_bytes(), original)
        self.assertEqual(self.request("activate", **self.activation), self.receipt)

    def test_lock_busy_bundle_drift_and_identity(self):
        with self.host.lock("host"):
            self.refused()
        with self.host.lock(self.store.instance_id):
            self.refused()
        with patch.object(retention, "__file__", __file__):
            self.refused()
        for key, value in (("upgrade_operation", str(uuid.uuid4())), ("bundle_sha256", "e" * 64)):
            actual = self.host.read_registry()
            actual["tools"][key] = value
            with patch.object(self.host, "read_registry", return_value=actual):
                self.refused()
        with patch.dict(self.saved["project"], id=str(uuid.uuid4())):
            self.refused()

    def test_exact_completion_gates_and_recovery(self):
        for path, values in ((self.trail / "owner.json", {"request_sha256": "e" * 64}),
                             (self.trail / "request.json", {"action": "rollback"}),
                             (self.trail / "result.json", {"status": "stopped"}),
                             (self.trail / "complete.json", {"invocation_id": "e" * 32}),
                             (self.store.durable / "cleanup" / (self.operation + ".json"), {"status": "pending"}),
                             (self.store.durable / "cleanup" / (self.operation + ".json"), {"invocation_id": "0" * 32}),
                             (self.store.durable / "operations" / (self.operation + ".json"), {"outcome": "needs_reconciliation"})):
            with self.subTest(record=path.name, values=values):
                original = c.read_json(path)
                c.atomic_json(path, {**original, **values}, 0o600)
                try:
                    self.refused()
                finally:
                    c.atomic_json(path, original, 0o600)
        with patch.object(recover, "_load", return_value={"phase": "application"}):
            self.refused()
        link = release.current_release_link(self.host, self.entry)
        original = link.readlink()
        link.unlink()
        self.refused()
        link.symlink_to(original)

    def test_coordinator_busy_unknown_and_settled_states(self):
        boot, opener = services.admission_units(self.store.instance_id)
        show = self.host.show_unit
        for name, changes in ((opener, {"ActiveState": "activating", "SubState": "start", "ControlPID": "42"}),
                              (opener, {"Job": "17"}), (boot, {"LoadState": "not-found"}),
                              (opener, {"ActiveState": "active", "SubState": "exited"}),
                              (boot, {"MainPID": "1"})):
            with self.subTest(changes=changes), patch.object(self.host, "show_unit", side_effect=lambda n: {**show(n), **(changes if n == name else {})}):
                self.refused()
        with patch.object(self.host, "show_unit", side_effect=lambda n: {**show(n), **({"ActiveState": "active", "SubState": "exited", "Job": ""} if n == boot else {"ActiveState": "failed", "SubState": "failed"} if n == opener else {})}):
            self.assertFalse(self.collect()["release_retention"]["inventory_incomplete"])

    def test_generation_before_independent_pin_and_receipt_handoff(self):
        queries = []
        run = self.host.run
        def record(args, **kwargs):
            if any(arg.startswith("--property=") for arg in args) and args[:2] == ["systemctl", "show"]:
                queries.append(args)
            return run(args, **kwargs)
        unit = self.inventory.identity("http")
        process = self.host.running[self.inventory.units[unit]][0]
        receipt = self.store.runtime / "admitted" / unit.record_key / (process.invocation_id + ".json")
        pin = self.host.paths.p(admission.RUNTIME_PINS) / self.store.instance_id / unit.record_key / receipt.name
        pin.parent.mkdir(parents=True)
        dead = {**c.read_json(receipt), "process": {**asdict(process), "pid": process.pid + 10000}}
        c.atomic_json(pin, {"helper": dead, "launch_file": self.entry["allocations"]["paths"]["application"]
                            + "/runtime/" + self.inventory.resolution.id + "/launch.json"}, 0o444)
        with patch.object(self.host, "run", side_effect=record):
            self.assertFalse(self.collect()["release_retention"]["inventory_incomplete"])
        generation = next(i for i, args in enumerate(queries) if any("ExecCondition" in arg for arg in args))
        invocations = next(i for i, args in enumerate(queries) if "--property=" + retention.INVOCATION_FIELDS in args)
        self.assertLess(generation, invocations)
        self.assertTrue(set(services.admission_units(self.store.instance_id)) <= set(queries[invocations]))
        c.atomic_json(pin, {"helper": dead, "launch_file": "foreign"}, 0o444)
        self.refused()

    def test_required_launch_generation_retained_and_boot_failures(self):
        paths = [self.host.paths.opt(self.entry["name"]) / "runtime" / self.inventory.resolution.id / "launch.json",
                 self.store.runtime / "boot.json", next((self.store.durable / "generations").iterdir())]
        for path in paths:
            original = path.read_bytes()
            with self.subTest(path=path.name):
                path.write_bytes(b"{")
                try:
                    self.refused()
                finally:
                    path.write_bytes(original)
        retained = self.store.durable / "retained" / (self.inventory.resolution.id + ".json")
        self.host.owned_write(retained, "{}", mode=0o600)
        self.refused()
        retained.unlink()
        paths[1].unlink()
        self.assertFalse(self.collect()["release_retention"]["inventory_incomplete"])

    def test_obstructed_detach_parent_and_required_registry_selection_refuse(self):
        parent = self.host.paths.opt(self.entry["name"]) / "releases-removing"
        parent.symlink_to(self.trail)
        self.refused()
        parent.unlink()
        parent.mkdir(mode=0o755)
        self.refused()
        parent.chmod(0o700)
        registry = self.host.read_registry()
        selection = registry["instances"][self.store.instance_id]["deployment_selection"]
        selection["previous_resolution_id"] = str(uuid.uuid4())
        with patch.object(self.host, "read_registry", return_value=registry):
            self.refused()

    def test_expired_budget_stops_between_existing_reader_calls(self):
        now = time.monotonic
        elapsed = 0
        journal = admission.AdmissionStore._operations

        def read(store):
            nonlocal elapsed
            records = journal(store)
            elapsed = retention.SCAN_SECONDS + 1
            return records

        with patch.object(time, "monotonic", side_effect=lambda: now() + elapsed), \
             patch.object(admission.AdmissionStore, "_operations", read), \
             patch.object(admission.AdmissionStore, "cleanup_records") as cleanup:
            self.refused()
        cleanup.assert_not_called()
        self.assertGreater(elapsed, 0)

    def test_present_null_transition_and_replacement_records_refuse(self):
        trail = operations.directory(self.host, str(uuid.uuid4()))
        for path in (trail / "transition.json", self.host.paths.p(recover.JOURNAL)):
            with self.subTest(path=path.name):
                self.host.owned_write(path, "null", mode=0o600)
                try:
                    self.refused()
                finally:
                    path.unlink()

    def test_invocation_view_named_by_no_other_reader_and_damage(self):
        unit = self.inventory.identity("http")
        base = self.host.paths.p(services.ServicePaths.for_unit(unit, self.inventory.resolution.id).base)
        leaf = base / "invocations" / ("b" * 32)
        leaf.mkdir(parents=True)
        self.assertFalse(self.collect()["release_retention"]["inventory_incomplete"])
        leaf.rmdir()
        leaf.symlink_to(self.trail)
        self.refused()

    def test_prepared_review_and_transition_roots_and_unreadable_trail(self):
        self.build_archive(version=version(1), independent=True)
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        self.request("release-plan", **arguments)
        cached = operations.directory(self.host, arguments["operation_id"])
        scan = payload.Observation(self.host, time.monotonic() + 10)
        roots = retention.ReaderRoots(scan, self.entry, self.store, retention.Result())
        roots.reviews(self.store._operations(), self.store.cleanup_records(), None)
        self.assertEqual(roots.versions, {version(1)})
        (cached / "release-plan.json").unlink()
        roots.versions.clear()
        roots.reviews(self.store._operations(), self.store.cleanup_records(), None)
        self.assertEqual(roots.versions, {version(1)})
        transition = self.inventory.resolution.id
        transition_record = feature_lifecycle.transition_request(self.entry, self.inventory, arguments["operation_id"])
        operations.bind_transition(self.host, self.entry, self.inventory, transition_record)
        roots.versions.clear()
        roots.reviews(self.store._operations(), self.store.cleanup_records(), None)
        self.assertEqual(roots.versions, {version(1), self.inventory.deployment.release})
        self.assertIn(transition, roots.launches)
        (cached / "prepared-release.json").write_bytes(b"{")
        self.refused()

    def test_embedded_paths_use_full_version_and_permit_failures_stop(self):
        base = self.entry["allocations"]["paths"]["application"]
        roots = retention.ReaderRoots(payload.Observation(self.host, time.monotonic() + 10), self.entry, self.store, retention.Result())
        roots.keep_launch(self.inventory, {"argv": [f"--from={base}/releases/{version(1)}/public/",
                          f"{base}/releases/{version(2)}.backup", f"{base}/current/public/"]})
        self.assertEqual(roots.versions, {self.version, version(1)})
        permits = self.store.runtime / "permits" / str(uuid.uuid4())
        self.host.owned_write(permits / "permit.json", "{}", mode=0o600)
        self.refused()

    def test_fresh_rollback_absent_damaged_and_stale_target(self):
        target = version(1)
        arguments = {"target": target, "expected_current": self.version, "operation_id": str(uuid.uuid4())}
        with self.assertRaisesRegex(c.DeployError, "Deploy that source again") as absent:
            self.request("release-plan", **arguments)
        self.assertEqual(absent.exception.code, "rollback_payload_absent")
        directory = release.release_path(self.host, self.entry, target)
        directory.mkdir()
        with self.assertRaises(FileNotFoundError):
            self.request("release-plan", **arguments)
        with self.assertRaises(c.DeployError) as stale:
            self.request("release-plan", **{**arguments, "expected_current": target})
        self.assertEqual(stale.exception.code, "stale_current")
