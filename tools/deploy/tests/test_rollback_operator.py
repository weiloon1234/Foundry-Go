"""Single-command rollback using the normal workstation and manager entrypoints."""
from contextlib import contextmanager
import copy
import errno
import json
import os
from pathlib import Path
import shutil
import tempfile
import uuid
from unittest.mock import patch

import test_feature_wiring as wiring
import test_rollback_import as imported
from test_local import cli
import contracts as c
import operations
import feature_plan
import release
import rollback_import


class OperatorRollbackTests(imported.RestoreFixture):
    bootstrap = imported.RollbackImportTests.bootstrap
    pair = imported.RollbackImportTests.pair
    activate = imported.RollbackImportTests.activate

    def setUp(self):
        super().setUp()
        self.local = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.enterContext(patch.object(cli, "ROOT", self.local))
        self.confirm = self.enterContext(patch.object(cli, "confirm"))
        self.display = self.enterContext(patch.object(cli, "display"))
        self.say = self.enterContext(patch.object(cli, "say"))
        self.calls, self.uploads = [], []
        self.reply = None
        fixture = self

        class Transport:
            def close(self):
                pass

            @contextmanager
            def rollback_upload(self, source):
                with tempfile.TemporaryDirectory(dir=fixture.host.paths.root) as directory:
                    destination = Path(directory) / "app.tar.gz"
                    fixture.uploads.append((source, destination))
                    shutil.copyfile(source, destination)
                    yield str(destination)

            def request(self, action, request):
                fixture.calls.append((action, copy.deepcopy(request)))
                try:
                    result = wiring.manager.execute(fixture.host, action, {**fixture.envelope, **request})
                except c.DeployError as error:
                    raise cli.RemoteError(error.code, error.detail) from None
                return fixture.reply(action, result) if fixture.reply else result
        self.enterContext(patch.object(cli, "SSH", return_value=Transport()))

    def local_archive(self):
        directory = cli.release_directory(self.project, self.profile) / self.target
        directory.mkdir(parents=True)
        c.atomic_json(directory / "manifest.json", self.manifest)
        shutil.copyfile(self.upload, directory / "app.tar.gz")
        return directory / "app.tar.gz"

    def operate(self, **overrides):
        env = {"ACTION": "rollback", "OPERATION": self.operation, "TARGET": self.target, "EXPECTED_CURRENT": self.current, **overrides}
        with patch.dict(os.environ, {key: value for key, value in env.items() if value is not None}, clear=True):
            return cli.deploy(self.project, self.profile, {})

    def actions(self):
        return [action for action, request in self.calls]

    @contextmanager
    def deny_peer_execution(self, peer):
        member = peer / "relay"
        mode = member.stat().st_mode & 0o777
        member.chmod(mode & ~0o111)
        try:
            yield
        finally:
            member.chmod(mode)

    def test_surviving_peer_mode_damage_refuses_review_and_import(self):
        self.pair(two=True)
        self.local_archive()
        first, second = self.peers
        imported.RollbackImportTests.hide(self, second)
        before = first.stat(), (first / "relay").read_bytes(), dict(self.host.running)
        for importing in (False, True):
            if importing:
                imported.RollbackImportTests.hide(self, self.tree)
            self.calls.clear()
            with self.subTest(importing=importing), self.deny_peer_execution(first), self.assertRaises(cli.RemoteError) as failure:
                self.operate()
            self.assertEqual(failure.exception.code, "artifact_inventory" if importing else "rollback_artifacts_required")
            self.assertEqual(self.actions(), ["hello", "sync", "release-plan"] + (["restore"] if importing else []))
            self.assertEqual(len(self.uploads), int(importing))
            self.assertEqual(self.tree.exists(), not importing)
            self.assertFalse(second.exists())
            self.assertEqual(first.stat().st_ino, before[0].st_ino)
            self.assertEqual(first.stat().st_mode, before[0].st_mode)
            self.assertEqual((first / "relay").read_bytes(), before[1])
            self.assertEqual(self.host.running, before[2])

    def test_pending_maintenance_only_defers_archive_review(self):
        import feature_maintenance
        self.pair(two=True)
        args = dict(target=self.target, expected_current=self.current)
        with patch.object(feature_maintenance, "pending_reconciliation", return_value="down"), \
                patch.object(wiring.lifecycle, "request_operation") as transition:
            plan = self.request("release-plan", operation_id=self.operation, **args)
            self.assertTrue(plan["plan_token"])
            self.assertEqual(transition.call_args.args[1], "down")
            transition.reset_mock()
            imported.RollbackImportTests.hide(self, self.peers[0])
            before = dict(self.host.running)
            with self.assertRaises(cli.RemoteError) as error:
                self.operate(OPERATION=str(uuid.uuid4()))
            self.assertEqual(error.exception.code, "maintenance_changed")
            self.assertEqual(self.host.running, before)
            self.assertFalse(self.uploads)
            transition.assert_not_called()

    def test_cached_unexecuted_review_rechecks_surviving_peer_mode(self):
        self.pair(two=True)
        parameters = dict(operation_id=self.operation, target=self.target, expected_current=self.current)
        self.assertTrue(self.request("release-plan", **parameters)["ok"])
        imported.RollbackImportTests.hide(self, self.peers[1])
        running = dict(self.host.running)
        with self.deny_peer_execution(self.peers[0]), self.assertRaises(cli.RemoteError) as refused:
            self.operate()
        self.assertEqual(refused.exception.code, "rollback_artifacts_required")
        self.assertEqual(self.actions(), ["hello", "sync", "release-plan"])
        self.assertFalse(self.uploads)
        self.assertEqual(self.host.running, running)

    def retry_after_final_rename(self, *, leaf):
        self.pair(two=True)
        local = self.local_archive()
        missing = self.peers[-1] if leaf else self.tree
        imported.RollbackImportTests.hide(self, missing)
        marker = cli.operation_path(self.operation)
        rename = os.rename
        def cut(source, destination, *args, **kwargs):
            rename(source, destination, *args, **kwargs)
            if destination == missing:
                self.assertIs(c.read_json(marker)["restore_started"], True)
                raise InterruptedError("after final rename")
        with patch.object(os, "rename", cut), self.assertRaisesRegex(InterruptedError, "after final rename"):
            self.operate()
        self.assertEqual(marker.stat().st_mode & 0o777, 0o600)
        self.assertEqual(len(self.uploads), 1)
        local.unlink()
        self.upload.unlink()
        self.calls.clear()
        fsync = os.fsync
        synced = set()
        def record(fd):
            fsync(fd)
            info = os.fstat(fd)
            synced.add((info.st_dev, info.st_ino))
        def restored(action, result):
            if action == "restore":
                for payload in [self.tree, *self.peers]:
                    parent = payload.parent.stat()
                    self.assertIn((parent.st_dev, parent.st_ino), synced)
                self.assertEqual(release.current_version(self.host, self.entry), self.current)
            return result
        self.reply = restored
        with patch.object(os, "fsync", record), patch.object(cli, "exact_archive", side_effect=AssertionError("archive reopened")):
            self.operate()
        self.assertEqual(self.actions(), ["hello", "sync", "restore", "release-plan", "rollback", "sync", "status"])
        self.assertNotIn("archive", self.calls[2][1])
        self.assertEqual(len(self.uploads), 1)
        self.assertEqual(release.current_version(self.host, self.entry), self.target)
        self.assertNotIn("restore_started", c.read_json(marker))
        self.calls.clear()
        self.operate()
        self.assertNotIn("restore", self.actions())

    def test_cli_retry_syncs_final_leaf_rename_before_rollback(self):
        self.retry_after_final_rename(leaf=True)

    def test_cli_retry_syncs_final_release_rename_before_rollback(self):
        self.retry_after_final_rename(leaf=False)

    def test_interrupted_upload_retries_restore_first_then_uploads_on_absence(self):
        self.pair()
        self.local_archive()
        imported.RollbackImportTests.hide(self, self.tree)
        marker = cli.operation_path(self.operation)
        def cut(source):
            self.assertIs(c.read_json(marker)["restore_started"], True)
            raise InterruptedError("before upload")
        with patch.object(type(cli.SSH()), "rollback_upload", side_effect=cut), self.assertRaises(InterruptedError):
            self.operate()
        self.calls.clear()
        self.operate()
        self.assertEqual(self.actions(), ["hello", "sync", "restore", "restore", "release-plan", "rollback", "sync", "status"])
        probe, upload = (r for action, r in self.calls if action == "restore")
        self.assertNotIn("archive", probe)
        self.assertIn("archive", upload)
        self.assertNotEqual(probe["operation_id"], upload["operation_id"])
        self.assertEqual(len(self.uploads), 1)
        self.assertNotIn("restore_started", c.read_json(marker))

    def test_peer_inspection_error_before_absent_peer_defers_maintenance(self):
        self.pair(two=True)
        self.host.maintenance_down = True
        first, second = self.peers
        mode = rollback_import.admission._mode
        inspected = []
        def unavailable(path):
            if path in self.peers:
                inspected.append(path)
            if path == first:
                raise OSError(errno.EIO, "fixture inspection failure")
            return mode(path)
        running = dict(self.host.running)
        with patch.object(rollback_import.admission, "_mode", side_effect=unavailable), \
                patch.object(operations, "launch", side_effect=AssertionError("submitted maintenance")):
            self.assertIsNone(rollback_import.payload_missing(self.host, self.entry, self.target))
            plan = self.request("release-plan", operation_id=str(uuid.uuid4()), target=self.target, expected_current=self.current)
            self.assertTrue(plan["plan_token"])
            self.assertEqual(self.host.running, running)
            imported.RollbackImportTests.hide(self, second)
            inspected.clear()
            self.assertIs(rollback_import.payload_missing(self.host, self.entry, self.target), True)
            self.assertEqual(inspected, [first, second])
            with self.assertRaises(cli.RemoteError) as refused:
                self.operate()
        self.assertEqual(refused.exception.code, "maintenance_changed")
        self.assertEqual(self.actions(), ["hello", "sync", "release-plan"])
        self.assertFalse(self.uploads)
        self.assertEqual(self.host.running, running)

    def test_explicit_rollback_uploads_only_on_typed_absence(self):
        self.pair()
        local = self.local_archive()
        self.tree.rename(self.tree.with_suffix(".away"))
        self.operate()
        self.assertEqual(self.actions(), ["hello", "sync", "release-plan", "restore", "release-plan", "rollback", "sync", "status"])
        self.assertEqual([source for source, _ in self.uploads], [local])
        first, restore, second, execution = [request for _, request in self.calls[2:6]]
        self.assertEqual(first, second)
        self.assertNotEqual(first["operation_id"], restore["operation_id"])
        self.assertEqual((restore["target"], restore["expected_current"]), (self.target, self.current))
        self.assertNotIn("archive", execution)
        self.assertNotIn("archive_sha256", execution)
        self.assertEqual(self.confirm.call_count, 1)
        for action, request in self.calls[2:]:
            if action != "restore":
                self.assertEqual(request["operation_id"], self.operation)
        self.calls.clear()
        self.operate()
        self.assertEqual(self.actions(), ["hello", "sync", "release-plan", "rollback", "sync", "status"])
        self.assertEqual(len(self.uploads), 1)
        with patch.object(cli, "exact_archive", side_effect=AssertionError("read local bytes")), \
                patch.object(wiring.manager, "execute", side_effect=c.DeployError("other", "Published rollback target is absent.")):
            with self.assertRaises(cli.RemoteError) as refused:
                cli.rollback_review(cli.SSH(), first)
            self.assertEqual(refused.exception.code, "other")

    def test_interactive_rollback_uses_server_previous_and_current(self):
        self.pair(selected=True)
        with patch.object(cli, "ask", return_value=self.target) as ask:
            self.operate(TARGET=None, EXPECTED_CURRENT=None)
        ask.assert_called_once_with("Exact rollback target release")
        self.say.assert_any_call("Observed previous release: " + self.target)
        self.assertEqual((self.calls[2][1]["target"], self.calls[2][1]["expected_current"]), (self.target, self.current))
        self.assertEqual(self.actions().count("status"), 1)

    def test_competing_deploy_between_restore_and_rollback_preserves_restored_bytes(self):
        self.competing_deploy(copies=2)

    def test_competing_deploy_changing_placement_still_checks_original_expected_current(self):
        self.competing_deploy(copies=1)

    def competing_deploy(self, copies):
        self.pair()
        self.local_archive()
        imported.RollbackImportTests.hide(self, self.tree)
        def compete(action, result):
            if action == "restore":
                previous = copy.deepcopy(self.profile)
                self.build_archive(copies=copies, independent=True, version="20261118T000000Z-abcdef12")
                self.profile = previous
                self.activate()
            return result
        self.reply = compete
        with self.assertRaises(cli.RemoteError) as refused:
            self.operate()
        self.assertEqual(refused.exception.code, "stale_current")
        actions = ["hello", "sync", "release-plan", "restore", "release-plan"]
        self.assertEqual(self.actions(), actions + (["sync", "release-plan"] if copies == 1 else []))
        reviews = [request for action, request in self.calls if action == "release-plan"]
        self.assertTrue(all((request["operation_id"], request["target"], request["expected_current"]) ==
                            (self.operation, self.target, self.current) for request in reviews))
        self.assertEqual(c.read_json(self.tree / "manifest.json"), self.manifest)
        self.assertEqual(release.current_version(self.host, self.entry), self.version)
        self.confirm.assert_not_called()

    def test_standard_cli_uses_direct_rollback(self):
        self.pair()
        # The generation-21 discriminator alone selects the route, even for a local schema-3 profile.
        def response(action, request):
            self.calls.append((action, copy.deepcopy(request)))
            if action == "hello":
                return {"host_id": self.profile["host"]["host_id"], "tools": {"generation": 21}}
            if action == "sync":
                return {"profile": self.profile, "is_feature": False, "previous": self.target, "current": self.current}
            if action == "status":
                return {"state": {"instance_id": self.profile["instance_id"]}}
            self.assertEqual(action, "rollback")
            self.assertEqual(set(request), {"project", "profile", "operation_id", "target", "expected_current", "confirm"})
            return {"ok": True, "unchanged": True}
        with patch.object(cli.SSH(), "request", side_effect=response):
            self.operate()
        self.assertEqual(self.actions(), ["hello", "sync", "rollback", "sync", "status"])
        self.assertEqual(self.uploads, [])

    def test_sticky_schema1_feature_uses_review(self):
        self.pair()
        imported.RollbackImportTests.select_schema_one(self)
        self.local_archive()
        self.tree.rename(self.tree.with_suffix(".away"))
        self.operate()
        self.assertEqual(self.actions()[2:6], ["release-plan", "restore", "release-plan", "rollback"])
        self.assertEqual(self.calls[2][1]["profile"]["schema"], 2)
        self.assertEqual(self.calls[-1][1]["profile"]["schema"], 3)

    def test_operation_retry_keeps_original_expected_current(self):
        self.pair()
        self.operate()
        self.calls.clear()
        self.operate(TARGET=None, EXPECTED_CURRENT=None)
        self.assertEqual(self.calls[2][1]["expected_current"], self.current)
        self.assertEqual(self.calls[2][1]["target"], self.target)
        self.assertEqual(self.uploads, [])

    def test_missing_exact_archive_never_builds(self):
        self.pair()
        self.tree.rename(self.tree.with_suffix(".away"))
        with patch.object(cli, "build", side_effect=AssertionError), patch.object(cli, "select_archive", side_effect=AssertionError), \
                self.assertRaisesRegex(cli.LocalError, self.target):
            self.operate()
        self.assertEqual(self.actions(), ["hello", "sync", "release-plan"])
        self.assertEqual(self.uploads, [])
        self.assertFalse(self.confirm.called)

    def test_lost_response_replay_preserves_later_workstation_placement(self):
        self.pair()
        local = self.local_archive()
        self.tree.rename(self.tree.with_suffix(".away"))
        historical = {}
        def drop(action, result):
            if action == "rollback":
                historical.update(copy.deepcopy(result))
                raise cli.LocalError("SSH connection dropped. The outcome is unknown.")
            return result
        self.reply = drop
        with self.assertRaisesRegex(cli.LocalError, "unknown"):
            self.operate()
        self.assertEqual(self.actions()[-1], "rollback")
        self.assertFalse(self.uploads[0][1].exists())
        local.unlink()
        self.upload.unlink()
        original_plan = c.read_json(operations.directory(self.host, self.operation) / "release-plan.json")["public"]
        self.profile = copy.deepcopy(historical["profile_update"])
        old_profile = copy.deepcopy(self.profile)
        self.build_archive(copies=1, independent=True, version="20261117T000000Z-abcdef12")
        self.profile = old_profile
        self.activate()
        later = copy.deepcopy(self.profile)
        self.assertNotEqual(later["placement"], historical["profile_update"]["placement"])
        self.profile = old_profile
        self.reply = None
        self.display.reset_mock()
        self.calls.clear()
        before = list(self.host.started)
        running = dict(self.host.running)
        self.operate(TARGET=None, EXPECTED_CURRENT=None)
        self.assertEqual(self.display.call_args_list[0].args[0], original_plan)
        self.assertEqual(self.display.call_args.args[0], historical)
        self.assertEqual(before, self.host.started)
        self.assertEqual(running, self.host.running)
        self.assertEqual(len(self.uploads), 1)
        self.assertEqual(self.calls[-1][1]["profile"], later)
        self.assertEqual(c.read_json(self.local / "deploy/environments" / (later["environment"] + ".json")), later)
        self.assertIn(self.version, cli.known_releases(later))

    def test_saved_rollback_failure_replays_after_both_archives_disappear(self):
        self.pair()
        local = self.local_archive()
        imported.RollbackImportTests.hide(self, self.tree)
        reviewed = feature_plan.reviewed
        def refuse(*args, **kwargs):
            if kwargs.get("pin") is not None:
                raise c.DeployError("stale_plan", "The reviewed state changed.")
            return reviewed(*args, **kwargs)
        with patch.object(feature_plan, "reviewed", side_effect=refuse), self.assertRaises(cli.RemoteError) as first:
            self.operate()
        self.assertFalse(self.uploads[0][1].exists())
        local.unlink()
        self.upload.unlink()
        self.assertEqual(first.exception.code, "stale_plan")
        token = self.calls[-1][1]["plan_token"]
        running, started = dict(self.host.running), list(self.host.started)
        with self.assertRaises(cli.RemoteError) as replay:
            self.operate()
        self.assertEqual((replay.exception.code, str(replay.exception)), (first.exception.code, str(first.exception)))
        self.assertEqual(self.calls[-1][1]["plan_token"], token)
        self.assertEqual((self.host.running, self.host.started), (running, started))
        self.assertEqual(len(self.uploads), 1)

    def test_completed_rollback_replays_before_checking_missing_current_payload(self):
        self.pair()
        local = self.local_archive()
        self.operate()
        plan, receipt = [call.args[0] for call in self.display.call_args_list]
        local.unlink()
        self.upload.unlink()
        self.tree.rename(self.tree.with_suffix(".unavailable"))
        running, started = dict(self.host.running), list(self.host.started)
        self.calls.clear()
        self.display.reset_mock()
        request_path = operations.directory(self.host, self.operation) / "request.json"
        lookup = os.stat
        locked = []
        def transient(path, *args, **kwargs):
            if path == request_path and kwargs.get("follow_symlinks") is False:
                locked.append(getattr(self.host, "host_lock_fd", None) is not None)
                if len(locked) == 1:
                    raise OSError(errno.EIO, "dispatcher inspection failure")
            return lookup(path, *args, **kwargs)
        with patch.object(os, "stat", transient), self.assertRaisesRegex(cli.LocalError, "Rollback succeeded.*Refreshing.*current_missing"):
            self.operate(TARGET=None, EXPECTED_CURRENT=None)
        self.assertEqual(locked[:2], [False, True])
        self.assertEqual(self.actions(), ["hello", "sync", "release-plan", "rollback", "sync"])
        self.assertEqual([call.args[0] for call in self.display.call_args_list], [plan, receipt])
        self.assertEqual((self.host.running, self.host.started), (running, started))
        self.assertEqual(self.uploads, [])
        self.calls.clear()
        with self.assertRaisesRegex(cli.RemoteError, "current_missing"):
            self.operate(OPERATION=str(uuid.uuid4()))
        self.assertEqual(self.actions(), ["hello", "sync"])

    def test_saved_unconfirmed_rollback_still_checks_current_payload(self):
        self.pair()
        self.confirm.side_effect = cli.LocalError("cancelled")
        with self.assertRaisesRegex(cli.LocalError, "cancelled"):
            self.operate()
        self.confirm.reset_mock(side_effect=True)
        self.calls.clear()
        current = release.release_path(self.host, self.entry, self.current)
        current.rename(current.with_suffix(".unavailable"))
        with self.assertRaisesRegex(cli.RemoteError, "current_missing"):
            self.operate(TARGET=None, EXPECTED_CURRENT=None)
        self.assertEqual(self.actions(), ["hello", "sync", "release-plan"])
        self.confirm.assert_not_called()
        self.assertEqual(self.uploads, [])

    def test_known_success_survives_refresh_failure(self):
        self.pair()
        def fail(action, result):
            if action == "sync" and "rollback" in self.actions():
                raise cli.LocalError("connection failed")
            return result
        self.reply = fail
        with patch.object(cli, "save_profile") as save, self.assertRaisesRegex(cli.LocalError, "Rollback succeeded.*Refreshing"):
            self.operate()
        save.assert_not_called()
        self.assertTrue(self.display.call_args.args[0]["ok"])
        self.assertEqual(self.actions()[-2:], ["rollback", "sync"])

    def test_invalid_sync_and_release_argument_fail_before_review(self):
        self.pair()
        self.reply = lambda action, value: {k: v for k, v in value.items() if k != "is_feature"} if action == "sync" else value
        with self.assertRaisesRegex(cli.LocalError, "protocol_error"):
            self.operate()
        self.assertEqual(self.actions(), ["hello", "sync"])
        self.calls.clear()
        with self.assertRaisesRegex(cli.LocalError, "Remove RELEASE"):
            self.operate(RELEASE=self.target)
        self.assertEqual(self.actions(), [])

    def test_damaged_live_release_or_publication_ancestry_never_invites_upload(self):
        import release_publication
        self.pair(two=True)
        self.local_archive()
        self.peers[0].rename(self.peers[0].with_suffix(".hidden"))
        proof = release_publication.path(self.host, self.entry, self.target)
        proof.unlink()
        extra = self.tree / "public/unexpected"
        extra.write_bytes(b"unexpected")
        running = dict(self.host.running)
        for obstruction in ("extra", "ancestry"):
            with self.subTest(obstruction=obstruction):
                if obstruction == "ancestry":
                    extra.unlink()
                    self.peers[0].parent.chmod(0o700)
                with self.assertRaises(cli.RemoteError) as failure:
                    self.operate()
                self.assertEqual(failure.exception.code, "artifact_inventory" if obstruction == "extra" else "rollback_artifacts_required")
                self.assertEqual(self.host.running, running)
                self.assertFalse(self.peers[0].exists())
                self.assertEqual(self.actions()[-1], "release-plan")
                self.assertFalse(self.uploads)
                self.assertFalse(proof.exists())


    def test_mode_refusal_in_first_response_preserves_units_and_leaves(self):
        self.pair(two=True)
        self.local_archive()
        running = dict(self.host.running)
        def leaves():
            return [(p, p.stat().st_ino, p.stat().st_mode, p.read_bytes() if p.is_file() else None)
                    for peer in self.peers if peer.exists() for p in (peer, *sorted(peer.rglob("*")))]

        imported.RollbackImportTests.hide(self, self.peers[0])
        for path, mode, code in ((self.tree / "artisan", 0o644, "release_conflict"),
                                 (self.tree, 0o700, "release_conflict"),
                                 (self.tree / "config", 0o700, "release_conflict"),
                                 (self.tree / "config/deploy.toml", 0o600, "release_conflict"),
                                 (self.peers[1], 0o700, "rollback_artifacts_required"),
                                 (self.host.paths.opt(self.entry["name"]).parent, 0o700, "release_conflict")):
            original = path.stat().st_mode & 0o777
            with self.subTest(path=path):
                path.chmod(mode)
                before = leaves()
                try:
                    with self.assertRaises(cli.RemoteError) as error:
                        self.operate()
                    self.assertEqual(error.exception.code, code)
                    self.assertEqual(self.actions()[-1], "release-plan")
                    self.assertFalse(self.uploads)
                    self.assertEqual(self.host.running, running)
                    self.assertFalse(self.peers[0].exists())
                    self.assertEqual(before, leaves())
                finally:
                    path.chmod(original)
        self.host.paths.p("/opt").chmod(0o750)
        with self.assertRaises(c.DeployError) as absent:
            self.request("release-plan", operation_id=self.operation, target=self.target, expected_current=self.current)
        self.assertEqual(absent.exception.code, "rollback_payload_absent")
