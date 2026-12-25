"""Release retention and its irreversible boundary on isolated host trees."""
from contextlib import contextmanager
from dataclasses import asdict
import errno
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
import unittest
from unittest.mock import patch
import uuid

from test_feature_wiring import FeatureWiringFixture
from test_release import ProcessHost
from test_contracts import fixture
import admission
import boot_admission
import contracts as c
import feature_lifecycle
import operations
import payload_inventory as payload
import recover
import release
import release_retention as retention
import services
from host import CommandTimeout, OperationTimeout
from topology import parse_profile


def version(index):
    return f"20261101T0000{index:02}Z-abcdef12"


def release_only(response):
    # The original assertions compare the shipped release fields.
    block = response["release_retention"]
    return {**response, "release_retention": {key: value for key, value in block.items() if key != "maps_removed"}}


# Fixed so a tree declared again for the same version matches its persisted declaration
# when the wall clock reaches the next second between the two calls.
BUILT_AT = "2026-01-01T00:00:00Z"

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

    def tree(self, index, *, declaration=True, foreign=False, map_keys=()):
        number = index
        path = self.canonical / version(number)
        path.mkdir()
        (path / "body").write_bytes(b"payload")
        manifest = {"schema": 1, "layout_version": c.LAYOUT_VERSION, "project_id": self.entry["project_id"],
                    "instance_id": self.entry["profile"]["instance_id"], "instance": self.entry["name"],
                    "environment": self.entry["environment"], "architecture": self.entry["profile"]["architecture"],
                    "native_imaging": False, "version": path.name, "commit": "abcdef12", "built_at": BUILT_AT,
                    "tree_state": "clean", "source_kind": "git_archive", "source_sha256": "a" * 64,
                    "files": dict.fromkeys(("artisan", "config/deploy.toml", "public/index.html",
                                           f"private-source-maps/{path.name}/app.js.map",
                                           *(f"private-source-maps/{key}/other.js.map" for key in map_keys)), "0" * 64)}
        if foreign:
            manifest["project_id"] = str(uuid.uuid4())
        c.atomic_json(path / "manifest.json", manifest)
        if declaration:
            release.persist_declaration(self.host, self.entry, manifest, self.entry["topology"],
                                        self.entry["profile"], f"{number:064x}")
        return path

    def collect(self, pins=(), *, observe=None, include_maps=False):
        def scan(host, request, owner, receipt, scan, result, deadline):
            maps = retention.MapEvidence(self.entry)
            canonical = retention.canonical_releases(scan, self.entry, maps)
            if canonical:
                maps.current = canonical[0][0].name
            parent = payload.detach_parent(host, self.entry)
            candidates = retention.eligible(scan, self.entry, canonical, set(pins), result, maps)
            return parent, candidates, maps
        with patch.object(retention, "scan_pass", side_effect=observe or scan):
            response = retention.collect(self.host, self.request, {}, {"ok": True})
        return response if include_maps else release_only(response)

    def membership(self):
        return {path.name for path in self.canonical.iterdir()}

    @property
    def maps(self):
        return self.host.paths.data(self.entry["name"]) / "private-source-maps"

    def copied(self, *keys):
        for key in keys:
            path = self.maps / key
            path.mkdir(parents=True)
            (path / "app.js.map").touch()

    def map_helper(self, args, *, pass_fds, env, timeout, check):
        self.assertEqual(args[:10], ["runuser", "-u", self.entry["name"], "--", "/usr/bin/python3", "-I", release.service_script(self.host),
                                     "prune-runtime-maps", str(self.maps), "--only"])
        self.assertEqual(pass_fds, (self.host.host_lock_fd,))
        self.assertEqual(env["FOUNDRY_MAP_PRUNE_LOCK_FD"], str(pass_fds[0]))
        self.assertGreater(timeout, 0)
        self.assertLessEqual(timeout, retention.PASS_SECONDS)
        self.assertGreaterEqual(float(env["FOUNDRY_MAP_PRUNE_DEADLINE"]), time.monotonic() + timeout - .1)
        self.assertFalse(check)
        removed = release.prune_runtime_maps(self.maps, (), only=args[10:])
        return subprocess.CompletedProcess(args, 0, f"{removed}\n", "")

    def map_pass(self, pins=(), *, run=None):
        with patch.object(self.host, "run", side_effect=run or self.map_helper):
            return self.collect(pins, include_maps=True)["release_retention"]

    def test_maps_track_synced_detaches_shared_keys_and_exact_components(self):
        for i in range(3):
            self.tree(i)
        self.tree(3, map_keys=(version(2),))
        self.tree(4, map_keys=(version(1), version(9) + "a"))
        self.tree(5)
        self.copied(*(version(i) for i in (0, 1, 2, 3, 5, 9)), version(9) + "a")
        with patch.object(payload, "release_manifest", wraps=payload.release_manifest) as read:
            block = self.map_pass({version(3)})
        self.assertEqual(block, dict(removed=3, remaining_removable=0, detached=0, inventory_incomplete=False, maps_removed=2))
        self.assertCountEqual((call.args[2].name for call in read.call_args_list), (version(i) for i in range(6)))
        self.assertEqual({path.name for path in self.maps.iterdir()}, {version(i) for i in (1, 2, 3, 5)} | {version(9) + "a"})
        self.tree(6)
        self.tree(7)
        self.assertEqual(self.map_pass()["maps_removed"], 5)
        self.assertEqual(list(self.maps.iterdir()), [])

    def test_maps_skip_unneeded_manifest_reads_and_treat_absent_root_as_empty(self):
        self.tree(1)
        with patch.object(payload, "release_manifest", side_effect=AssertionError("unneeded read")) as read:
            self.assertEqual(self.map_pass()["maps_removed"], 0)
            self.copied(version(1))
            self.assertEqual(self.map_pass()["maps_removed"], 0)
        read.assert_not_called()

    def assert_maps_refuse_omitted_release(self, omitted):
        self.entry["profile"]["retention"]["server_releases"] = 3
        self.tree(1, map_keys=(version(8),))
        self.tree(2, map_keys=(version(9),))
        self.tree(3)
        self.tree(4)
        keys = {version(i) for i in (0, 1, 2, 3, 4, 8, 9)}
        self.copied(*keys)
        entries = payload.version_entries
        listings = 0

        def list_versions(scan, directory):
            nonlocal listings
            listings += 1
            for path, info in entries(scan, directory):
                if listings != 1 or path.name != omitted:
                    yield path, info

        with patch.object(payload, "version_entries", side_effect=list_versions):
            block = self.map_pass({version(1)})
        self.assertEqual({path.name for path in self.maps.iterdir()}, keys)
        self.assertEqual(block, dict(removed=0, remaining_removable=0, detached=0, inventory_incomplete=True,
                                     reason="release_inventory", maps_removed=0))
        self.assertEqual(listings, 2)
        self.assertEqual(self.membership(), {version(i) for i in range(1, 5)})

    def test_maps_refuse_first_listing_omission_of_pinned_older_release(self):
        self.assert_maps_refuse_omitted_release(version(1))

    def test_maps_refuse_first_listing_omission_of_release_inside_window(self):
        self.assert_maps_refuse_omitted_release(version(2))

    def test_maps_refuse_failed_or_bounded_second_release_listing(self):
        self.tree(1)
        entries = payload.version_entries
        failures = (OSError(errno.EIO, "listing failed"), payload.InventoryLimit(), OperationTimeout())
        for index, failure in enumerate(failures, 2):
            with self.subTest(failure=type(failure).__name__):
                orphan = version(index)
                self.copied(orphan)
                listings = 0

                def list_versions(scan, directory):
                    nonlocal listings
                    listings += 1
                    yield from entries(scan, directory)
                    if listings == 2:
                        raise failure

                with patch.object(payload, "version_entries", side_effect=list_versions):
                    block = self.map_pass()
                self.assertTrue((self.maps / orphan).is_dir())
                self.assertEqual(block, dict(removed=0, remaining_removable=0, detached=0, inventory_incomplete=True,
                                             reason="release_inventory", maps_removed=0))
                self.assertEqual(listings, 2)

    def test_maps_keep_entire_batch_for_cached_bad_or_unreadable_retained_manifest(self):
        corrupt = self.tree(1) / "manifest.json"
        self.tree(2)
        retained = self.tree(3) / "manifest.json"
        self.copied(version(0), version(9))
        good = corrupt.read_bytes()
        corrupt.write_bytes(b"broken")
        original = payload.release_manifest
        with patch.object(payload, "release_manifest", wraps=original) as read:
            self.assertEqual(self.map_pass()["reason"], "manifest_unproved")
        self.assertEqual(sum(call.args[2] == corrupt.parent for call in read.call_args_list), 1)
        corrupt.write_bytes(good)

        def unreadable(scan, entry, path):
            if path == retained.parent:
                raise PermissionError
            return original(scan, entry, path)

        with patch.object(payload, "release_manifest", side_effect=unreadable):
            block = self.map_pass()
        self.assertEqual((block["reason"], block["maps_removed"], block["removed"]), ("manifest_unproved", 0, 1))
        self.assertEqual(len(list(self.maps.iterdir())), 2)

    def test_maps_reuse_manifest_when_declaration_fails(self):
        self.tree(1, declaration=False, map_keys=(version(8),))
        self.tree(2)
        self.tree(3)
        self.copied(version(8), version(9))
        with patch.object(payload, "release_manifest", wraps=payload.release_manifest) as read:
            block = self.map_pass()
        self.assertEqual((block["reason"], block["removed"], block["maps_removed"]), ("declaration_unproved", 0, 1))
        self.assertCountEqual((call.args[2].name for call in read.call_args_list), (version(i) for i in (1, 2, 3)))
        self.assertEqual([path.name for path in self.maps.iterdir()], [version(8)])

    def test_maps_uncertain_detach_keeps_whole_batch_and_release_result(self):
        old = self.tree(1)
        self.tree(2)
        self.tree(3)
        self.copied(version(0), old.name)
        sync = admission._fsync_directory

        def failed(path):
            if path == self.canonical:
                raise OSError("canonical parent sync")
            sync(path)

        with patch.object(admission, "_fsync_directory", side_effect=failed):
            block = self.map_pass(run=lambda *args, **kwargs: self.fail("uncertain detach started map pruning"))
        self.assertEqual(block, dict(removed=0, remaining_removable=0, detached=1, inventory_incomplete=True,
                                     reason="detach_failed", maps_removed=0))
        self.assertFalse(old.exists())
        self.assertEqual(len(list(self.maps.iterdir())), 2)

    def test_maps_refuse_incomplete_listings_unsafe_entries_and_mount_root(self):
        self.tree(20)
        self.copied(version(9))
        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        unmounted = mountinfo.read_text()
        with patch.object(retention, "copied_map_keys", side_effect=OSError):
            self.assertEqual(self.map_pass()["reason"], "maps_inventory")
        mountinfo.write_text(unmounted + f"2 1 0:2 / {self.maps} rw - tmpfs none rw\n")
        self.assertEqual(self.map_pass()["reason"], "maps_inventory")
        mountinfo.write_text(unmounted)
        other = self.maps.with_name("copied")
        self.maps.rename(other)
        self.maps.symlink_to(other)
        self.assertEqual(self.map_pass()["reason"], "maps_inventory")
        self.maps.unlink()
        other.rename(self.maps)
        unsafe = self.canonical / version(1)
        unsafe.symlink_to(self.maps)
        self.assertEqual(self.map_pass()["reason"], "release_inventory")
        unsafe.unlink()
        self.canonical.rename(self.base / "unlisted-releases")
        self.assertEqual(self.map_pass()["reason"], "release_inventory")
        self.assertTrue((self.maps / version(9)).is_dir())

    def test_maps_name_metadata_and_deadline_limits_keep_everything(self):
        self.tree(1)
        self.copied(version(8), version(9))
        for setting, reason in ((patch.object(admission, "MAX_ENTRIES", 1), "maps_inventory"),
                                (patch.object(payload, "METADATA_BUDGET", 1), "inventory_limit"),
                                (patch.object(retention, "copied_map_keys", side_effect=OperationTimeout), "budget_expired")):
            with setting:
                block = self.map_pass()
            self.assertEqual((block["reason"], block["maps_removed"]), (reason, 0))
            self.assertEqual(len(list(self.maps.iterdir())), 2)

    def test_maps_oldest_eight_exclude_mounts_links_files_and_new_names(self):
        self.tree(20)
        self.copied(*(version(i) for i in reversed(range(1, 13))))
        (self.maps / "operator-notes").mkdir()
        (self.maps / version(13)).touch()
        (self.maps / version(14)).symlink_to(self.maps / version(1))
        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        with mountinfo.open("a") as stream:
            stream.write(f"2 1 0:2 / {self.maps / version(1)} rw - tmpfs none rw\n")
            stream.write(f"3 1 0:3 / {self.maps / version(2) / 'nested'} rw - tmpfs none rw\n")

        def run(args, **kwargs):
            self.assertEqual(args[10:], [version(i) for i in range(3, 11)])
            self.copied(version(0))
            return self.map_helper(args, **kwargs)

        self.assertEqual(self.map_pass(run=run),
                         dict(removed=0, remaining_removable=0, detached=0, inventory_incomplete=False, maps_removed=8))
        self.assertEqual({path.name for path in self.maps.iterdir()},
                         {version(i) for i in (0, 1, 2, 11, 12, 13, 14)} | {"operator-notes"})

    def test_maps_failed_partial_batch_is_unknown_and_next_pass_reconsiders(self):
        self.tree(20)
        keys = [version(i) for i in range(3)]
        self.copied(*keys)

        def interrupted(args, **kwargs):
            release.prune_runtime_maps(self.maps, (), only=keys[:1])
            (self.maps / keys[1] / "app.js.map").unlink()
            return subprocess.CompletedProcess(args, 1, "", "private diagnostic")

        block = self.map_pass(run=interrupted)
        self.assertEqual((block["reason"], block["maps_removed"]), ("removal_failed", None))
        self.assertNotIn("private diagnostic", str(block))
        self.assertEqual(list((self.maps / keys[1]).iterdir()), [])
        self.assertEqual(self.map_pass()["maps_removed"], 2)

    def test_maps_timeouts_and_invalid_helper_counts_are_unknown(self):
        self.tree(20)
        self.copied(version(1))
        for code, count, reason in ((release.MAP_PRUNE_TIMEOUT, "", "budget_expired"), (0, "2\n", "removal_failed"),
                                    (0, "garbage\n", "removal_failed"), (0, "0\n", None)):
            with self.subTest(code=code, count=count):
                block = self.map_pass(run=lambda args, **kwargs: subprocess.CompletedProcess(args, code, count, ""))
                self.assertEqual((block.get("reason"), block["maps_removed"]), (reason, None if reason else 0))
        with patch.object(self.host, "run", side_effect=CommandTimeout("command_unavailable", "timeout")):
            block = self.collect(include_maps=True)["release_retention"]
        self.assertEqual((block["reason"], block["maps_removed"]), ("budget_expired", None))

    def test_maps_failure_preserves_first_release_reason_and_warning(self):
        self.tree(1, declaration=False)
        self.tree(2)
        self.tree(3)
        self.copied(version(0))
        with patch.object(self.host, "run", side_effect=CommandTimeout("command_unavailable", "timeout")):
            response = self.collect(include_maps=True)
        self.assertEqual(response, {"ok": True, "warnings": ["retention_incomplete"],
                                    "release_retention": dict(removed=0, remaining_removable=0, detached=0,
                                                               inventory_incomplete=True, reason="declaration_unproved",
                                                               maps_removed=None)})

    def test_acceptance_release_window_uses_actual_canonical_directories(self):
        from acceptance_feature import seed_release_removal_window

        for i in (1, 2, 3, 4, 5):
            (self.canonical / version(i)).mkdir()
        (self.canonical / version(10)).symlink_to(self.canonical / version(5))
        (self.canonical / version(11)).touch()
        self.entry["profile"]["retention"]["server_releases"] = 4
        keep = self.entry["profile"]["retention"]["server_releases"]
        outside = dict(control=version(1), held=version(2), continuing=version(3))
        published = []

        def prepare(name):
            (self.canonical / name).mkdir()
            published.append(name)

        names = seed_release_removal_window(self.canonical, keep, outside, prepare)
        self.assertEqual(published, [version(6), version(7)])
        self.assertEqual(names[:keep], [version(i) for i in (7, 6, 5, 4)])
        seed_release_removal_window(self.canonical, keep, outside, prepare)
        self.assertEqual(published, [version(6), version(7)])

    def test_acceptance_retention_stock_has_verified_bytes_and_is_removable(self):
        from acceptance_feature import prepare_retention_stock

        current = self.tree(10)
        self.tree(11)
        template = c.read_json(current / "manifest.json")
        template["topology_sha256"] = release.target_declaration(self.host, self.entry, template)["topology_sha256"]
        small = prepare_retention_stock(self.host, self.entry, template, version(1))
        representative = prepare_retention_stock(self.host, self.entry, template, version(2), representative=True)
        self.assertEqual(len(list(representative.rglob("*"))), 2072)
        self.assertEqual((representative / "public/retention-fixture/payload.bin").stat().st_size, 100 * 1024 * 1024)
        for path in (small, representative):
            manifest = c.read_json(path / "manifest.json")
            self.assertEqual(release.verified_release(self.host, self.entry, manifest, reviewed=True), path)
        self.assertEqual(self.collect()["release_retention"],
                         dict(removed=2, remaining_removable=0, detached=0, inventory_incomplete=False))
        self.assertEqual(self.membership(), {version(10), version(11)})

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
        self.assertEqual(result["release_retention"],
                         dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=True,
                              reason="declaration_unproved"))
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
            stream.write(f"2 1 0:2 / {one}/nested\\040mount\\011point rw - tmpfs tmpfs rw\n")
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
        self.assertEqual(response["release_retention"],
                         dict(removed=4, remaining_removable=1, detached=0, inventory_incomplete=True,
                              reason="manifest_unproved"))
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
                    self.assertEqual(result.block()["reason"], "detach_failed")
                    self.assertTrue(source.is_dir())
                    self.assertFalse(jobs or detached.exists())
                    self.assertEqual((result.removed, result.remaining_removable, result.detached), (0, 1, 0))
                elif cut == "between parent syncs":
                    self.assertEqual(result.block()["reason"], "detach_failed")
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
        self.assertEqual(result.block()["reason"], "detach_failed")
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
            block = self.collect()["release_retention"]
            self.assertIsNone(block["remaining_removable"])
            self.assertEqual(block["reason"], "inventory_limit")
        with patch.object(retention, "SCAN_SECONDS", 0):
            self.assertEqual(self.collect()["release_retention"]["reason"], "budget_expired")
        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        snapshot = mountinfo.read_bytes()
        mountinfo.write_bytes(b"malformed\n")
        self.assertEqual(self.collect()["release_retention"]["reason"], "mount_table")
        mountinfo.unlink()
        self.assertEqual(self.collect()["release_retention"]["reason"], "mount_table")
        mountinfo.write_bytes(snapshot)
        self.assertEqual(len(self.membership()), 4)
        parent = admission.protected_directory(self.host, self.detached, 0o700)
        for i in range(7):
            (parent / (version(i) + "." + "a" * 32)).mkdir()
        with patch.object(admission, "MAX_ENTRIES", 4):
            response = self.collect()["release_retention"]
        self.assertEqual(response, dict(removed=2, remaining_removable=0, detached=4, inventory_incomplete=True,
                                        reason="detached_inventory"))
        self.assertEqual(len(list(parent.iterdir())), 7)

    def test_mountinfo_extracts_mount_points_from_kernel_rows(self):
        layers = ":".join(f"/var/lib/docker/overlay2/{index:064x}/diff" for index in range(60))
        rows = (
            ("nsfs", "41 31 0:4 net:[4026532574] /run/netns/foundry rw - nsfs nsfs rw", "/run/netns/foundry"),
            ("overlay", f"31 1 0:29 / / rw,relatime - overlay overlay rw,lowerdir={layers},"
                        "upperdir=/var/lib/docker/overlay2/upper/diff,workdir=/var/lib/docker/overlay2/upper/work", "/"),
            ("cgroup2", "44 31 0:28 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup rw",
             "/sys/fs/cgroup"),
            ("propagation", "45 31 0:42 / /run rw,nosuid shared:12 master:3 - tmpfs tmpfs rw,size=65536k", "/run"),
            ("no optional fields", "46 31 0:43 / /dev/shm rw,nosuid,nodev - tmpfs shm rw,size=65536k", "/dev/shm"),
            ("bind with escaped space", r"47 31 8:1 /srv/data /mnt/a\040b rw - ext4 /dev/sda1 rw", "/mnt/a b"),
            ("none source", "48 31 0:44 / /srv/scratch rw - tmpfs none rw,size=65536k", "/srv/scratch"),
            ("escaped super options", r'49 31 0:45 / /srv/escaped rw - tmpfs tmpfs rw,context="system_u:object_r:tmp_t:s0\054c0.c4"',
             "/srv/escaped"),
            ("other mount point escapes", r"50 31 8:1 / /srv/a\011b\012c\134040 rw - ext4 /dev/sda1 rw",
             "/srv/a\tb\nc\\040"),
            ("opaque suffix", "51 31 0:46 / /srv/opaque rw - fs source with spaces rw", "/srv/opaque"),
        )
        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        for kind, row, point in rows:
            with self.subTest(kind=kind):
                mountinfo.write_text(row + "\n")
                scan = payload.Observation(self.host, self.deadline)
                self.assertEqual(retention.mounted_paths(scan), {Path(point)})

    def test_mountinfo_protects_mounts_at_and_below_release_candidates(self):
        exact, below, control, _, _ = (self.tree(i) for i in range(1, 6))
        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        with mountinfo.open("a") as stream:
            stream.write("2 1 0:4 net:[4026532574] /run/netns/foundry rw - nsfs nsfs rw\n")
            stream.write(f"3 1 0:42 / {exact} rw - tmpfs none rw\n")
            stream.write(f"4 1 8:1 /srv/data {below}/bind\\040point rw - ext4 /dev/sda1 rw\n")
        self.assertEqual(self.collect()["release_retention"],
                         dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=False))
        self.assertTrue(exact.is_dir())
        self.assertTrue(below.is_dir())
        self.assertFalse(control.exists())

    def test_mountinfo_invalid_mount_point_or_row_header_refuses_all_jobs(self):
        for i in range(1, 5):
            self.tree(i)
        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        for row in ("1 0 0:1 / /fixture rw ext4 /dev/fixture rw",
                    "1 0 0:1 / /fixture - ext4 /dev/fixture rw",
                    "bad 0 0:1 / /fixture rw - ext4 /dev/fixture rw",
                    "1 bad 0:1 / /fixture rw - ext4 /dev/fixture rw",
                    "1 0 0:x / /fixture rw - ext4 /dev/fixture rw",
                    "1 0 0:1 / relative rw - ext4 /dev/fixture rw",
                    r"1 0 0:1 / /bad\000mount rw - ext4 /dev/fixture rw",
                    r"1 0 0:1 / /bad\999mount rw - ext4 /dev/fixture rw"):
            with self.subTest(row=row):
                mountinfo.write_text(row + "\n")
                response = self.collect()["release_retention"]
                self.assertEqual(response, dict(removed=0, remaining_removable=None, detached=0, inventory_incomplete=True,
                                                reason="mount_table"))
                self.assertEqual(self.membership(), {version(i) for i in range(1, 5)})

    def test_mountinfo_noncanonical_mount_points_refuse_all_jobs(self):
        candidate = self.tree(1)
        for i in range(2, 5):
            self.tree(i)
        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        for point in (f"{self.canonical}/alias/../{candidate.name}/nested",
                      f"/{candidate}/nested", f"{candidate}/./nested",
                      f"{candidate}//nested", f"{candidate}/"):
            with self.subTest(point=point):
                mountinfo.write_text(f"1 0 0:1 / {point} rw - tmpfs none rw\n")
                response = self.collect()["release_retention"]
                self.assertEqual(response, dict(removed=0, remaining_removable=None, detached=0, inventory_incomplete=True,
                                                reason="mount_table"))
                self.assertEqual(self.membership(), {version(i) for i in range(1, 5)})

    def test_acceptance_mountinfo_diagnostics_prints_only_rejected_rows(self):
        from acceptance_feature import print_retention_mountinfo

        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        invalid = "2 1 0:2 / relative rw - tmpfs none rw"
        unterminated = "3 1 0:3 / /run rw - tmpfs none rw"
        mountinfo.write_text("1 0 0:4 net:[4026532574] /run/netns/foundry rw - nsfs nsfs rw\n"
                             + invalid + "\n" + unterminated)
        with patch("builtins.print") as output:
            print_retention_mountinfo(self.host)
        rows = [json.loads(call.args[0].split(" ", 1)[1]) for call in output.call_args_list
                if call.args[0].startswith("RETENTION_MOUNTINFO_ROW ")]
        self.assertEqual(rows, [{"line": 2, "row": invalid},
                                {"line": 3, "row": unterminated, "unterminated": True}])

    def test_mountinfo_raw_control_in_any_field_refuses_all_jobs(self):
        for i in range(1, 5):
            self.tree(i)
        mountinfo = self.host.paths.p("/proc/self/mountinfo")
        for row in ("1 0 0:1 /bad\troot /fixture rw - ext4 /dev/fixture rw",
                    "1 0 0:1 / /bad\tmount rw - ext4 /dev/fixture rw",
                    "1 0 0:1 / /fixture rw - ext4 /dev/bad\tsource rw",
                    "1 0 0:1 / /fixture rw shared:\t1 - ext4 /dev/fixture rw"):
            with self.subTest(row=row):
                mountinfo.write_text(row + "\n")
                response = self.collect()["release_retention"]
                self.assertEqual(response, dict(removed=0, remaining_removable=None, detached=0, inventory_incomplete=True,
                                                reason="mount_table"))
                self.assertEqual(self.membership(), {version(i) for i in range(1, 5)})

    def test_started_rename_finishes_parent_syncs_after_deadline(self):
        for i in range(1, 5):
            self.tree(i)
        synced = []
        sync = admission._fsync_directory
        now = time.monotonic
        elapsed = 0

        def slow(path):
            nonlocal elapsed
            self.assertIsNotNone(self.host.host_lock_fd)
            if path == self.canonical:
                elapsed = retention.PASS_SECONDS + 1
            sync(path)
            synced.append(path)

        with patch.object(time, "monotonic", side_effect=lambda: now() + elapsed), \
                patch.object(admission, "_fsync_directory", side_effect=slow):
            response = self.collect()["release_retention"]
        self.assertEqual(synced, [self.detached, self.canonical])
        self.assertEqual(response, dict(removed=1, remaining_removable=1, detached=0, inventory_incomplete=True,
                                        reason="budget_expired"))
        self.assertEqual(self.membership(), {version(i) for i in (2, 3, 4)})


class ReaderTests(FeatureWiringFixture):
    def setUp(self):
        super().setUp()
        self.profile["retention"]["server_releases"] = 1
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
        self.assertEqual(release_only(response)["release_retention"],
                         dict(removed=0, remaining_removable=0, detached=0, inventory_incomplete=False))

    def collect(self):
        return release_only(retention.collect(self.host, self.saved, self.owner, self.receipt))

    def archive_request(self, number):
        self.build_archive(version=version(number), independent=True)
        return {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}

    def publish(self, number):
        request = self.archive_request(number)
        with self.host.lock("host"), self.host.lock(self.store.instance_id):
            manifest = release.unpack_archive(self.host, self.archive, None, self.entry, request["archive_sha256"], reviewed=True)
            declaration = c.ReleaseDeclaration.parse(manifest["deployment"])
            target, _ = feature_lifecycle.prepare_release(self.host, self.entry, request, manifest, declaration,
                                                         self.topology, parse_profile(self.profile, self.topology))
            operations.clean_staging(self.host, self.entry, request["operation_id"])
        return target

    def refused(self, reason):
        result = self.collect()
        self.assertTrue(result["ok"])
        self.assertEqual(result["warnings"].count("retention_incomplete"), 1)
        self.assertEqual(result["release_retention"],
                         dict(removed=0, remaining_removable=None, detached=0, inventory_incomplete=True, reason=reason))

    def test_replay_returns_durable_receipt_without_retention(self):
        with patch.object(retention, "collect", side_effect=AssertionError("replayed receipt started retention")):
            self.assertEqual(self.request("activate", **self.activation), self.receipt)

    def test_feature_map_response_is_fresh_only_and_gate_skip_keeps_original_reason(self):
        maps = self.host.paths.data(self.entry["name"]) / "private-source-maps"
        orphan = maps / version(0)
        orphan.mkdir(parents=True)
        with self.host.lock("host"):
            skipped = retention.collect(self.host, self.saved, self.owner, self.receipt)
        self.assertEqual(skipped["release_retention"],
                         dict(removed=0, remaining_removable=None, detached=0, inventory_incomplete=True, reason="lock_busy"))
        self.assertTrue(orphan.is_dir())

        run = self.host.run
        requests = []

        def map_command(args, **kwargs):
            if args[7:8] != ["prune-runtime-maps"]:
                return run(args, **kwargs)
            requests.append(args[10:])
            self.assertEqual(kwargs["pass_fds"], (self.host.host_lock_fd,))
            observer = ProcessHost(self.host.paths.root)
            for lock in ("host", self.store.instance_id):
                with self.assertRaisesRegex(c.DeployError, "Another operation holds"), observer.lock(lock, timeout=0):
                    self.fail("map helper started without both locks")
            count = release.prune_runtime_maps(maps, (), only=args[10:])
            return subprocess.CompletedProcess(args, 0, f"{count}\n", "")

        activation = self.archive_request(1)
        with patch.object(self.host, "run", side_effect=map_command):
            fresh = self.request("activate", **activation)
            root = operations.directory(self.host, activation["operation_id"])
            saved = (root / "result.json").read_bytes()
            receipt = json.loads(saved)
            self.assertEqual(fresh, {**receipt, "release_retention": dict(removed=0, remaining_removable=0, detached=0,
                                                                        inventory_incomplete=False, maps_removed=1)})
            self.assertEqual(self.request("activate", **activation), receipt)
            self.assertEqual((root / "result.json").read_bytes(), saved)
        self.assertEqual(requests, [[orphan.name]])
        self.assertFalse(orphan.exists())

    def test_feature_maps_refuse_canonical_enoent_and_omitted_existing_previous(self):
        previous = self.inventory.deployment.release
        activation = self.archive_request(1)
        current = self.request("activate", **activation)["version"]
        root = operations.directory(self.host, activation["operation_id"])
        saved, owner, receipt = (c.read_json(root / name) for name in ("request.json", "owner.json", "result.json"))
        releases = self.host.paths.opt(self.entry["name"]) / "releases"
        self.assertTrue(all((releases / key / "manifest.json").is_file() for key in (current, previous)))
        maps = self.host.paths.data(self.entry["name"]) / "private-source-maps"
        orphan = version(0)
        keys = {current, previous, orphan}
        for key in keys:
            (maps / key).mkdir(parents=True)
        run, scandir, entries = self.host.run, os.scandir, payload.version_entries
        commands = []

        def map_command(args, **kwargs):
            if args[7:8] != ["prune-runtime-maps"]:
                return run(args, **kwargs)
            commands.append(args[10:])
            removed = release.prune_runtime_maps(maps, (), only=args[10:])
            return subprocess.CompletedProcess(args, 0, f"{removed}\n", "")

        def missing_listing(directory):
            if directory == releases:
                raise FileNotFoundError(errno.ENOENT, "injected canonical listing failure")
            return scandir(directory)

        def omitted_previous(scan, directory):
            return ((path, info) for path, info in entries(scan, directory) if path != releases / previous)

        with patch.object(self.host, "run", side_effect=map_command):
            for fault in (patch.object(os, "scandir", missing_listing), patch.object(payload, "version_entries", omitted_previous)):
                with fault:
                    response = retention.collect(self.host, saved, owner, receipt)
                self.assertEqual({path.name for path in maps.iterdir()}, keys)
                self.assertEqual(response["release_retention"],
                                 dict(removed=0, remaining_removable=0, detached=0, inventory_incomplete=True,
                                      reason="release_inventory", maps_removed=0))
                self.assertEqual(response["warnings"].count("retention_incomplete"), 1)
                self.assertEqual(commands, [])

            response = retention.collect(self.host, saved, owner, receipt)
        self.assertEqual(response["release_retention"],
                         dict(removed=0, remaining_removable=0, detached=0, inventory_incomplete=False, maps_removed=1))
        self.assertEqual(commands, [[orphan]])
        self.assertEqual({path.name for path in maps.iterdir()}, {current, previous})

    def test_collector_initialization_error_preserves_committed_response(self):
        for number, error in enumerate((OSError("initialization failed"), OperationTimeout("retention timed out")), 1):
            with self.subTest(error=type(error).__name__):
                request = self.archive_request(number)
                request["plan_token"] = self.request("release-plan", **request)["plan_token"]
                with patch.object(retention, "Result", side_effect=error):
                    response = self.request("activate", **request)
                receipt = c.read_json(operations.directory(self.host, request["operation_id"]) / "result.json")
                self.assertTrue(receipt["ok"])
                self.assertEqual(response, {
                    **receipt, "warnings": [*receipt.get("warnings", ()), "retention_incomplete"],
                    "release_retention": dict(removed=0, remaining_removable=None, detached=0, inventory_incomplete=True,
                                              reason="collector_error"),
                })
                self.assertEqual(self.request("activate", **request), receipt)

    def test_boot_failure_during_collection_preserves_response_health(self):
        boot, _ = services.admission_units(self.store.instance_id)
        original = retention.collect

        def collect(*args):
            self.host.failed.add(boot)
            return original(*args)

        with patch.object(retention, "collect", side_effect=collect):
            response = self.request("activate", **self.archive_request(1))
        self.assertEqual(response["status"], "healthy")
        self.assertNotIn("problems", response)
        self.assertIn("release_retention", response)
        self.assertEqual(boot_admission.deploy_response(self.host, self.store.instance_id, self.receipt)["status"], "degraded")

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
            self.assertEqual(result["release_retention"],
                             dict(removed=0, remaining_removable=0, detached=1, inventory_incomplete=True, reason="removal_failed"))
            annotated = retention.collect(self.host, self.saved, self.owner, receipt)
            self.assertEqual(annotated["warnings"].count("retention_incomplete"), 1)
        self.assertEqual((self.trail / "result.json").read_bytes(), original)
        self.assertEqual(self.request("activate", **self.activation), self.receipt)

    def test_lock_busy_bundle_drift_and_identity(self):
        with self.host.lock("host"):
            self.refused("lock_busy")
        with self.host.lock(self.store.instance_id):
            self.refused("lock_busy")
        with patch.object(self.host, "lock", side_effect=PermissionError("private lock path")):
            self.refused("lock_unavailable")
        with patch.object(retention, "__file__", __file__):
            self.refused("tools_changed")
        for key, value in (("upgrade_operation", str(uuid.uuid4())), ("bundle_sha256", "e" * 64)):
            actual = self.host.read_registry()
            actual["tools"][key] = value
            with patch.object(self.host, "read_registry", return_value=actual):
                self.refused("tools_changed")
        with patch.dict(self.saved["project"], id=str(uuid.uuid4())):
            self.refused("owner_changed")

    def test_exact_completion_gates_and_recovery(self):
        for path, values, reason in (
            (self.trail / "owner.json", {"request_sha256": "e" * 64}, "owner_changed"),
            (self.trail / "request.json", {"action": "rollback"}, "owner_changed"),
            (self.trail / "result.json", {"status": "stopped"}, "completion_unproved"),
            (self.trail / "complete.json", {"invocation_id": "e" * 32}, "completion_unproved"),
            (self.store.durable / "cleanup" / (self.operation + ".json"), {"status": "pending"}, "operation_pending"),
            (self.store.durable / "cleanup" / (self.operation + ".json"), {"invocation_id": "0" * 32}, "operation_pending"),
            (self.store.durable / "operations" / (self.operation + ".json"), {"outcome": "needs_reconciliation"}, "operation_pending"),
        ):
            with self.subTest(record=path.name, values=values):
                original = c.read_json(path)
                c.atomic_json(path, {**original, **values}, 0o600)
                try:
                    self.refused(reason)
                finally:
                    c.atomic_json(path, original, 0o600)
        with patch.object(recover, "_load", return_value={"phase": "application"}):
            self.refused("recovery_pending")
        link = release.current_release_link(self.host, self.entry)
        original = link.readlink()
        link.unlink()
        self.refused("selection_unreadable")
        link.symlink_to(original)

    def test_canonical_listing_failure_has_inventory_reason(self):
        with patch.object(payload, "version_entries", side_effect=PermissionError("private inventory path")):
            self.refused("release_inventory")

    def test_unreadable_launch_from_an_invocation_view_has_launch_reason(self):
        origin, record, _, _ = self.older_relay_invocation()
        view = self.host.paths.p(services.ServicePaths.for_unit(record.unit, origin.resolution.id).base)
        (view / "invocations" / uuid.uuid4().hex).mkdir(parents=True)
        launch = self.host.paths.opt(self.entry["name"]) / "runtime" / origin.resolution.id / "launch.json"
        launch.write_text("{")
        self.refused("launch_unreadable")

    def test_coordinator_busy_unknown_and_settled_states(self):
        boot, opener = services.admission_units(self.store.instance_id)
        show = self.host.show_unit
        for name, changes, reason in (
            (opener, {"ActiveState": "activating", "SubState": "start", "ControlPID": "42"}, "coordinator_unsettled"),
            (opener, {"Job": "17"}, "coordinator_unsettled"),
            (boot, {"LoadState": "not-found"}, "coordinator_unsettled"),
            (opener, {"ActiveState": "active", "SubState": "exited"}, "coordinator_unsettled"),
            (boot, {"MainPID": "1"}, "stop_unproved"),
        ):
            with self.subTest(changes=changes), patch.object(self.host, "show_unit", side_effect=lambda n: {**show(n), **(changes if n == name else {})}):
                self.refused(reason)
        with patch.object(self.host, "show_unit", side_effect=lambda n: {**show(n), **({"ActiveState": "active", "SubState": "exited", "Job": ""} if n == boot else {"ActiveState": "failed", "SubState": "dead"} if n == opener else {})}):
            self.assertFalse(self.collect()["release_retention"]["inventory_incomplete"])

    def test_exited_boot_coordinator_requires_empty_cgroup(self):
        boot, _ = services.admission_units(self.store.instance_id)
        group = "/system.slice/" + boot
        events = self.host.paths.p("/sys/fs/cgroup" + group + "/cgroup.events")
        self.host.owned_write(events.with_name("cgroup.procs"), "")
        show = self.host.show_unit

        def show_boot(name):
            row = show(name)
            if name == boot:
                row.update(ActiveState="active", SubState="exited", ControlGroup=group)
            return row

        with patch.object(self.host, "show_unit", side_effect=show_boot):
            self.refused("stop_unproved")
            for contents in ("populated 1\nfrozen 0\n", "frozen 0\n"):
                self.host.owned_write(events, contents)
                self.refused("stop_unproved")
            self.host.owned_write(events, "populated 0\nfrozen 0\n")
            self.assertFalse(self.collect()["release_retention"]["inventory_incomplete"])

    def test_populated_cgroup_in_any_stopped_state_refuses_all_jobs(self):
        origin, record, _, _ = self.older_relay_invocation()
        old = release.release_path(self.host, self.entry, version(1))
        control = self.publish(2)
        workload = origin.units[record.unit]
        boot, opener = services.admission_units(self.store.instance_id)
        show = self.host.show_unit

        for name in (workload, boot, opener):
            group = "/system.slice/" + name
            events = self.host.paths.p("/sys/fs/cgroup" + group + "/cgroup.events")
            self.host.owned_write(events, "populated 1\nfrozen 0\n")
            self.host.owned_write(events.with_name("cgroup.procs"), "")
            for active, substate in (("inactive", "dead"), ("failed", "failed"), ("failed", "dead")):
                def observe(unit):
                    row = show(unit)
                    if unit == name:
                        row.update(ActiveState=active, SubState=substate, ControlGroup=group,
                                   Job="0", MainPID="0", ControlPID="0", InvocationID="")
                    return row

                with self.subTest(unit=name, state=(active, substate)), patch.object(self.host, "show_unit", side_effect=observe):
                    self.refused("stop_unproved")
                    self.assertTrue(old.is_dir())
                    self.assertTrue(control.is_dir())

    def test_failed_opener_with_empty_cgroup_allows_removal(self):
        control = self.publish(1)
        _, opener = services.admission_units(self.store.instance_id)
        group = "/system.slice/" + opener
        events = self.host.paths.p("/sys/fs/cgroup" + group + "/cgroup.events")
        self.host.owned_write(events, "populated 0\nfrozen 0\n")
        self.host.owned_write(events.with_name("cgroup.procs"), "")
        show = self.host.show_unit

        def observe(name):
            row = show(name)
            if name == opener:
                row.update(ActiveState="failed", SubState="dead", ControlGroup=group)
            return row

        with patch.object(self.host, "show_unit", side_effect=observe):
            self.assertEqual(self.collect()["release_retention"],
                             dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=False))
        self.assertFalse(control.exists())

    def test_stopped_workload_needs_readable_empty_cgroup_and_zero_pids(self):
        old = self.publish(1)
        name = self.inventory.units[self.inventory.identity("relay")]
        group = "/system.slice/" + name
        events = self.host.paths.p("/sys/fs/cgroup" + group + "/cgroup.events")
        processes = events.with_name("cgroup.procs")
        self.host.owned_write(processes, "")
        show = self.host.show_unit
        stopped = dict(ActiveState="inactive", SubState="dead", ControlGroup=group,
                       Job="0", MainPID="0", ControlPID="0", InvocationID="")

        def observe(unit):
            return {**show(unit), **(stopped if unit == name else {})}

        with patch.object(self.host, "show_unit", side_effect=observe):
            self.refused("stop_unproved")
            for contents in ("populated 0\nmalformed\n", "populated 0\npopulated 1\n", "frozen 0\n"):
                with self.subTest(contents=contents):
                    self.host.owned_write(events, contents)
                    self.refused("stop_unproved")
            self.host.owned_write(events, "populated 0\nfrozen 0\n")
            open_file = Path.open

            def unreadable(path, *args, **kwargs):
                if path == events:
                    raise PermissionError
                return open_file(path, *args, **kwargs)

            with patch.object(Path, "open", unreadable):
                self.refused("stop_unproved")
            for field in ("MainPID", "ControlPID"):
                with self.subTest(field=field), patch.dict(stopped, {field: "23"}):
                    self.refused("stop_unproved")
            self.host.owned_write(processes, "23\n")
            self.refused("stop_unproved")
            self.assertTrue(old.is_dir())
            self.host.owned_write(processes, "")
            self.assertEqual(self.collect()["release_retention"],
                             dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=False))
        self.assertFalse(old.exists())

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
        self.refused("unit_origin_unproved")

    def test_systemd_empty_job_and_explicit_not_found_row_allow_removal(self):
        control = self.publish(1)
        historical = c.UnitIdentity(self.store.instance_id, "relay", 2)
        admission.protected_directory(self.host, self.host.paths.p(admission.RUNTIME_PINS) /
                                      self.store.instance_id / historical.record_key)
        name = self.inventory.units[self.inventory.identity("relay")].rsplit("@", 1)[0] + "@2.service"
        show = self.host.show_unit
        samples = []
        boot, _ = services.admission_units(self.store.instance_id)

        def observe(unit):
            row = show(unit)
            if unit == name:
                samples.append((row["LoadState"], row["ActiveState"], row["SubState"]))
            if unit == boot:
                row.update(ActiveState="active", SubState="exited")
            row["Job"] = ""
            row["InvocationID"] = row["InvocationID"] or "0" * 32
            return row

        with patch.object(self.host, "show_unit", side_effect=observe):
            result = self.collect()["release_retention"]
        self.assertIn(("not-found", "inactive", "dead"), samples)
        self.assertEqual(result, dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=False))
        self.assertFalse(control.exists())

    def older_relay_invocation(self):
        request = self.archive_request(1)
        plan = self.request("release-plan", **request)
        origin = feature_lifecycle.load_resolution(self.host, self.entry, plan["candidate_resolution"])[0]
        admission.remove_tree(operations.directory(self.host, request["operation_id"]))
        unit = origin.identity("relay")
        invocation = uuid.uuid4().hex
        record = c.HelperInvocation(admission.boot_id(self.host), unit,
            c.ProcessIdentity(999999, 1, invocation), self.owner["bundle_sha256"],
            c.canonical_digest(c.record_document(origin.specs[unit])), origin.resolution.id, 1, None)
        receipt = self.store.runtime / "admitted" / unit.record_key / (invocation + ".json")
        self.store._write(receipt, record)
        launch_file = f"{self.entry['allocations']['paths']['application']}/runtime/{origin.resolution.id}/launch.json"
        pin = self.host.paths.p(admission.RUNTIME_PINS) / self.store.instance_id / unit.record_key / (invocation + ".json")
        admission.protected_directory(self.host, pin.parent)
        c.atomic_json(pin, {"helper": c.record_document(record), "launch_file": launch_file}, mode=0o444)
        return origin, record, pin, receipt

    def test_unsettled_copy_with_zero_invocation_keeps_older_origin(self):
        origin, record, _, _ = self.older_relay_invocation()
        old = release.release_path(self.host, self.entry, version(1))
        name = origin.units[record.unit]
        show = self.host.show_unit

        def unsettled(n):
            row = show(n)
            if n == name:
                row.update(changes)
                if unreadable:
                    del row["SubState"]
            return row

        for changes, unreadable in (
            (dict(ActiveState="activating", SubState="start", Job="21", InvocationID="0" * 32, MainPID="0"), False),
            (dict(Job="21"), False),
            (dict(ActiveState="activating", SubState="auto-restart"), False),
            (dict(ActiveState="deactivating", SubState="stop-sigterm"), False),
            (dict(ActiveState="reloading", SubState="reload"), False),
            ({}, True),
        ):
            with self.subTest(changes=changes, unreadable=unreadable), patch.object(self.host, "show_unit", side_effect=unsettled):
                self.refused("unit_rows_unreadable" if unreadable else "unit_unsettled")
            self.assertTrue(old.is_dir())
        self.assertEqual(self.collect()["release_retention"]["removed"], 1)
        self.assertFalse(old.exists())

    def test_active_copy_requires_unambiguous_older_invocation(self):
        origin, record, pin, receipt = self.older_relay_invocation()
        old = release.release_path(self.host, self.entry, version(1))
        control = self.publish(2)
        unit = record.unit
        name = origin.units[unit]
        invocation = record.process.invocation_id
        show = self.host.show_unit
        observed = dict(ActiveState="active", SubState="running", Job="0", MainPID="0",
                        ControlGroup="/system.slice/" + name, InvocationID=invocation)

        def running(n):
            return {**show(n), **(observed if n == name else {})}

        with patch.object(self.host, "show_unit", side_effect=running):
            for substate in ("running", "exited"):
                for identifier in ("0" * 32, "", "b" * 32):
                    with self.subTest(substate=substate, invocation=identifier), \
                         patch.dict(observed, SubState=substate, InvocationID=identifier):
                        self.refused("unit_origin_unproved" if substate == "running" else "unit_unsettled")
                self.assertTrue(old.is_dir())
                self.assertTrue(control.is_dir())

            original = c.read_json(receipt)
            c.atomic_json(receipt, {**original, "resolution_id": self.inventory.resolution.id}, mode=0o600)
            self.refused("unit_origin_unproved")
            c.atomic_json(receipt, original, mode=0o600)
            result = self.collect()["release_retention"]
            self.assertEqual(result, dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=False))
            self.assertFalse(control.exists())
            self.assertTrue(old.is_dir())

            receipt.unlink()
            pin.unlink()
            views = [self.host.paths.p(services.ServicePaths.for_unit(unit, resolution).base) / "invocations" / invocation
                     for resolution in (origin.resolution.id, self.inventory.resolution.id)]
            for view in views:
                view.mkdir(parents=True, exist_ok=True)
            self.refused("unit_origin_unproved")
            views[1].rmdir()
            result = self.collect()["release_retention"]
            self.assertFalse(result["inventory_incomplete"])
            self.assertTrue(old.is_dir())

    def test_unexpected_pair_for_each_unit_kind_refuses_all_jobs(self):
        origin, record, _, _ = self.older_relay_invocation()
        old = release.release_path(self.host, self.entry, version(1))
        control = self.publish(2)
        workload = origin.units[record.unit]
        boot, opener = services.admission_units(self.store.instance_id)
        show = self.host.show_unit
        for name, substate, group, invocation in (
            (workload, "exited", "", "0" * 32),
            (workload, "exited", "/system.slice/" + workload, record.process.invocation_id),
            (boot, "running", "", ""),
            (opener, "exited", "", ""),
        ):
            def observe(unit):
                row = show(unit)
                if unit == name:
                    row.update(ActiveState="active", SubState=substate, Job="0", MainPID="0", ControlPID="0",
                               ControlGroup=group, InvocationID=invocation)
                return row

            with self.subTest(unit=name, substate=substate, group=group), patch.object(self.host, "show_unit", side_effect=observe):
                self.refused("unit_unsettled" if name == workload else "coordinator_unsettled")
                self.assertTrue(old.is_dir())
                self.assertTrue(control.is_dir())

    def test_failed_boot_coordinator_allows_removal_with_running_held_and_stopped_copies(self):
        from acceptance_feature import single_copy_hold

        for copies in (2, 3, 4):
            registered = self.profile.copy()
            self.build_archive(independent=True, copies=copies, version=f"20261115T00000{copies}Z-abcdef12")
            self.profile = registered
            request = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
            plan = self.request("release-plan", **request)
            response = self.request("activate", **request, plan_token=plan["plan_token"])
            self.profile = response["profile_update"]

        self.entry = self.host.require_identity(self.project, self.profile)[1]
        self.store, _, inventory, _ = feature_lifecycle.load(self.host, self.entry)
        trail = operations.directory(self.host, request["operation_id"])
        self.saved, self.owner, self.receipt = (c.read_json(trail / name) for name in ("request.json", "owner.json", "result.json"))
        running, held, stopped, _ = inventory.copies("relay")
        retained = self.store._retained_records(inventory.resolution)
        origins = {feature_lifecycle.load_resolution(self.host, self.entry, retained[unit]["resolution_id"])[0].deployment.release
                   for unit in (running, held, stopped)}
        self.assertEqual(len(origins), 3)
        self.assertNotIn(inventory.deployment.release, origins)
        control = self.publish(1)
        feature_lifecycle.stop_units(self.host, inventory, {held, stopped})
        boot, _ = services.admission_units(self.store.instance_id)
        self.host.failed.add(boot)
        with single_copy_hold(self.host, self.entry, inventory, held):
            self.assertEqual(self.host.show_unit(boot)["Result"], "exit-code")
            self.assertEqual([self.host.show_unit(inventory.units[unit])["ActiveState"] for unit in (running, held, stopped)],
                             ["active", "inactive", "inactive"])
            self.assertEqual(self.collect()["release_retention"],
                             dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=False))
        self.assertFalse(control.exists())
        self.assertTrue(all(release.release_path(self.host, self.entry, version).is_dir() for version in origins))

    def test_generation_budget_stops_before_reading_another_installed_unit(self):
        now = time.monotonic
        elapsed = 0
        read_text = Path.read_text
        unit_dir = self.host.paths.p("/etc/systemd/system")
        reads = []

        def slow(path, *args, **kwargs):
            nonlocal elapsed
            text = read_text(path, *args, **kwargs)
            if path.parent == unit_dir and path.suffix == ".service":
                reads.append(path)
                elapsed = retention.SCAN_SECONDS + 1
            return text

        with patch.object(time, "monotonic", side_effect=lambda: now() + elapsed), patch.object(Path, "read_text", slow):
            self.refused("budget_expired")
        self.assertEqual(len(reads), 1)

    def test_damaged_generation_reason_follows_sorted_reference_order(self):
        control = self.publish(1)
        http = self.inventory.identity("http")
        relay = self.inventory.identity("relay")

        class Generation(services.UnitGeneration):
            def __hash__(self):
                return hashes[self.unit]

        missing_record = Generation(http, self.inventory.resolution.id, "f" * 64,
                                    c.canonical_digest(c.record_document(self.inventory.specs[http])))
        missing_launch = Generation(relay, str(uuid.uuid4()), "f" * 64, "a" * 64)
        # Exercise both hash-table orders without depending on the interpreter's seed.
        for first in (http, relay):
            hashes = {http: int(http != first), relay: int(relay != first)}
            with self.subTest(first_hash=first.role), patch.object(services, "unit_generations",
                    return_value=({"http": missing_record}, {"relay": missing_launch})):
                self.refused("generation_unreadable")
            self.assertTrue(control.is_dir())

    def test_required_launch_generation_retained_and_boot_failures(self):
        paths = [self.host.paths.opt(self.entry["name"]) / "runtime" / self.inventory.resolution.id / "launch.json",
                 self.store.runtime / "boot.json", next((self.store.durable / "generations").iterdir())]
        for path, reason in zip(paths, ("completion_unproved", "boot_unreadable", "generation_unreadable")):
            original = path.read_bytes()
            with self.subTest(path=path.name):
                path.write_bytes(b"{")
                try:
                    self.refused(reason)
                finally:
                    path.write_bytes(original)
        retained = self.store.durable / "retained" / (self.inventory.resolution.id + ".json")
        self.host.owned_write(retained, "{}", mode=0o600)
        self.refused("retained_unreadable")
        retained.unlink()
        paths[1].unlink()
        self.assertFalse(self.collect()["release_retention"]["inventory_incomplete"])

    def test_obstructed_detach_parent_and_required_registry_selection_refuse(self):
        parent = self.host.paths.opt(self.entry["name"]) / "releases-removing"
        parent.symlink_to(self.trail)
        self.refused("detach_parent")
        parent.unlink()
        parent.mkdir(mode=0o755)
        self.refused("detach_parent")
        parent.chmod(0o700)
        registry = self.host.read_registry()
        selection = registry["instances"][self.store.instance_id]["deployment_selection"]
        selection["previous_resolution_id"] = str(uuid.uuid4())
        with patch.object(self.host, "read_registry", return_value=registry):
            self.refused("completion_unproved")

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
            self.refused("budget_expired")
        cleanup.assert_not_called()
        self.assertGreater(elapsed, 0)

    def test_present_null_transition_and_replacement_records_refuse(self):
        trail = operations.directory(self.host, str(uuid.uuid4()))
        for path in (trail / "transition.json", self.host.paths.p(recover.JOURNAL)):
            with self.subTest(path=path.name):
                self.host.owned_write(path, "null", mode=0o600)
                try:
                    self.refused("review_unresolved" if path.name == "transition.json" else "recovery_pending")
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
        self.refused("unit_origin_unproved")

    def test_prepared_review_and_transition_roots_and_unreadable_trail(self):
        self.build_archive(version=version(1), independent=True)
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        self.request("release-plan", **arguments)
        cached = operations.directory(self.host, arguments["operation_id"])
        scan = payload.Observation(self.host, time.monotonic() + 10)
        roots = retention.ReaderRoots(scan, self.entry, self.store, retention.Result(), set())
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
        self.refused("review_unresolved")

    def test_frozen_launch_arguments_pin_canonical_substrings_in_full_pass(self):
        protected = [self.publish(i) for i in range(1, 7)]
        control = self.publish(7)
        request = self.archive_request(8)
        self.request("release-plan", **request)
        cache = operations.directory(self.host, request["operation_id"]) / "release-plan.json"
        review = c.read_json(cache)
        deployment = review["launch"]["deployment"]
        base = self.entry["allocations"]["paths"]["application"]
        prefix = base + "/releases/"
        deployment["units"][0]["arguments"].extend((f"--search={prefix}{version(1)}:/usr/share",
            f"{prefix}{version(2)},x", f"{prefix}{version(3)}", f"{prefix}{version(4)}", f"{prefix}{version(5)}.backup"))
        review["launch"][f"{prefix}{version(6)}"] = None
        review["launch"]["resolution"]["deployment_sha256"] = c.canonical_digest(deployment)
        public = review["public"]
        public["deployment_sha256"] = c.canonical_digest(deployment)
        del public["plan_token"]
        public["plan_token"] = c.canonical_digest(public)
        encoded = json.dumps(review).replace(f"{prefix}{version(4)}", prefix.replace("/", r"\u002f") + version(4))
        cache.write_text(encoded)
        response = self.collect()["release_retention"]
        self.assertEqual(response, dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=False))
        self.assertFalse(control.exists())
        self.assertTrue(all(path.is_dir() for path in protected))

    def test_damaged_backing_declaration_keeps_release_and_reports_unknown(self):
        old = self.publish(1)
        control = self.publish(2)
        manifest = c.read_json(old / "manifest.json")
        index = release.declaration_index(self.host, self.entry, manifest)
        row = c.read_json(index)
        backing = index.parents[1] / row["archive_key"] / (row["topology_sha256"] + ".json")
        record = c.read_json(backing)
        del record["profile"], record["topology"]
        c.atomic_json(backing, record, mode=0o600)
        response = self.collect()["release_retention"]
        self.assertEqual(response, dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=True,
                                        reason="declaration_unproved"))
        self.assertTrue(old.is_dir())
        self.assertFalse(control.exists())
        from report import PayloadStock
        releases, trees = PayloadStock(), PayloadStock()
        payload.observe(self.host, self.entry, self.host.load_state(self.entry), releases, trees, deadline=time.monotonic() + 10)
        self.assertEqual((releases.unknown, releases.metadata_eligible), (1, 0))

    def test_prepared_review_reuses_recorded_profile_without_retention_attestation(self):
        request = self.archive_request(1)
        plan = self.request("release-plan", **request)
        trail = operations.directory(self.host, request["operation_id"])
        manifest = c.read_json(trail / "prepared-release.json")["manifest"]
        index = release.declaration_index(self.host, self.entry, manifest)
        row = c.read_json(index)
        backing = index.parents[1] / row["archive_key"] / (row["topology_sha256"] + ".json")
        record = c.read_json(backing)
        del record["topology"]
        c.atomic_json(backing, record, mode=0o600)
        (trail / "release-plan.json").unlink()

        reused = self.request("release-plan", **request)
        self.assertTrue(reused["ok"])
        self.assertEqual(reused["release"], plan["release"])

    def test_terminal_history_seeds_do_not_block_release_removal(self):
        from acceptance_feature import seed_operation_history

        control = self.publish(1)
        seed_operation_history(self.host, self.project, self.profile, self.entry, count=1)
        self.assertEqual(self.collect()["release_retention"],
                         dict(removed=1, remaining_removable=0, detached=0, inventory_incomplete=False))
        self.assertFalse(control.exists())

    def test_unreadable_permit_stops_removal(self):
        permits = self.store.runtime / "permits" / str(uuid.uuid4())
        self.host.owned_write(permits / "permit.json", "{}", mode=0o600)
        self.refused("permit_unproved")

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
