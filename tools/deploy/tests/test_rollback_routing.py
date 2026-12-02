"""Generation negotiation and the normal host dispatch order for rollback."""
import errno
import os
from pathlib import Path
from contextlib import contextmanager
import unittest
from unittest.mock import Mock, patch
import uuid

import test_feature_wiring as wiring
import test_release as standard
import test_rollback_import as imported
from test_local import cli
import contracts as c
import feature_maintenance
import operations
import release
import rollback_import
import upgrades


class FeatureRoutingTests(wiring.FeatureWiringFixture):
    bootstrap = imported.RollbackImportTests.bootstrap
    activate = imported.RollbackImportTests.activate
    pair = imported.RollbackImportTests.pair

    def arguments(self):
        return dict(target=self.target, expected_current=self.current, operation_id=self.operation)

    def test_generation_20_archive_review_accepts_omitted_and_null_rollback_fields(self):
        self.bootstrap()
        for fields in ({}, {"target": None}, {"expected_current": None}, {"target": None, "expected_current": None}):
            with self.subTest(fields=fields):
                result = self.request("release-plan", client={"generation": 20}, operation_id=str(uuid.uuid4()),
                                      archive=str(self.archive), archive_sha256=c.digest(self.archive), **fields)
                self.assertEqual((result["ok"], result["action"], result["release"]), (True, "activate", self.version))

    def test_sync_reports_sticky_feature_and_interactive_defaults(self):
        self.pair()
        previous = self.current
        imported.RollbackImportTests.select_schema_one(self)
        before = self.host.paths.registry.read_bytes()
        commands = list(self.host.commands)
        with patch.object(feature_maintenance, "reconcile", side_effect=AssertionError):
            result = self.request("sync", rollback_observation=True)
        self.assertEqual(result, {"is_feature": True, "current": self.current, "previous": previous,
                                  "profile": self.profile, "topology": self.entry["topology"]})
        self.assertEqual(self.entry["topology"]["schema"], 1)
        self.assertEqual(self.host.paths.registry.read_bytes(), before)
        self.assertEqual(self.host.commands, commands)

    def test_invalid_feature_target_precedes_maintenance(self):
        self.pair()
        self.host.maintenance_down = True
        args = self.arguments()
        before = dict(self.host.running)
        with patch.object(feature_maintenance, "live", side_effect=AssertionError("maintenance before validation")), \
                patch.object(operations, "launch", side_effect=AssertionError("launched")):
            for invalid in ({"target": "../bad"}, {"expected_current": None},
                            {"archive": str(self.archive)}, {"archive_sha256": c.digest(self.upload)}, {"secrets": {}}):
                with self.subTest(invalid=invalid), self.assertRaises(c.DeployError):
                    self.request("release-plan", **{**args, **invalid})
        self.assertEqual(before, self.host.running)
        self.assertFalse(operations.directory(self.host, self.operation).exists())

    def test_archive_review_with_pending_maintenance_requires_explicit_reconciliation(self):
        self.pair()
        args = self.arguments()
        self.tree.rename(self.tree.with_suffix(".away"))
        self.host.maintenance_down = True
        before = dict(self.host.running)
        with patch.object(operations, "launch", side_effect=AssertionError("submitted maintenance")), self.assertRaises(c.DeployError) as caught:
            with self.assertRaises(c.DeployError) as stale:
                self.request("release-plan", **{**args, "expected_current": self.target})
            self.assertEqual(stale.exception.code, "stale_current")
            self.request("release-plan", **args)
        self.assertIn("ACTION=status", caught.exception.detail)
        self.assertEqual(before, self.host.running)
        self.assertFalse(operations.directory(self.host, self.operation).exists())
        self.request("status")
        self.assertTrue(feature_maintenance.record(self.host, self.entry)["holds"])
        with self.assertRaises(c.DeployError) as absent:
            self.request("release-plan", **args)
        self.assertEqual(absent.exception.code, "rollback_payload_absent")
        self.assertEqual(imported.RollbackImportTests.restore(self), {"ok": True})
        self.assertTrue(self.request("release-plan", **args)["restoring"])

    def test_nonrollback_actions_never_inspect_archive_absence(self):
        self.pair()
        self.build_archive(version="20261118T000000Z-abcdef12", independent=True, copies=2)
        archive = dict(archive=str(self.archive), archive_sha256=c.digest(self.archive))
        with patch.object(rollback_import, "payload_missing", side_effect=AssertionError("archive lookup")) as lookup:
            self.request("release-plan", operation_id=str(uuid.uuid4()), **archive)
            self.activate()
            self.request("status")
            self.request("down", confirm=True)
            self.request("up", confirm=True)
            self.request("restart", operation_id=str(uuid.uuid4()))
            self.request("stop", operation_id=str(uuid.uuid4()))
            lookup.assert_not_called()

    def test_uncertain_request_record_preserves_fully_present_cached_review(self):
        self.pair()
        args = self.arguments()
        plan = self.request("release-plan", **args)
        request_record = operations.directory(self.host, self.operation) / "request.json"
        lstat = Path.lstat
        def unobservable(path):
            if path == request_record:
                raise OSError(errno.EIO, "fixture read failure")
            return lstat(path)
        with patch.object(Path, "lstat", unobservable):
            self.assertEqual(self.request("release-plan", **args), plan)

    def test_restore_rejects_private_input_and_cached_plan_before_maintenance(self):
        self.pair()
        args = dict(**self.arguments(), archive=str(self.upload), archive_sha256=c.digest(self.upload))
        plan = self.request("release-plan", **self.arguments())
        self.tree.rename(self.tree.with_suffix(".away"))
        with patch.object(feature_maintenance, "reconcile", side_effect=AssertionError("ran reconciliation")):
            with self.assertRaises(c.DeployError) as private:
                self.request("restore", **args, secrets={})
            self.assertEqual(private.exception.code, "invalid_request")
            with self.assertRaises(c.DeployError) as conflict:
                self.request("restore", **args)
            self.assertEqual(conflict.exception.code, "operation_identity")
            self.assertEqual(self.request("restore", **{**args, "operation_id": str(uuid.uuid4())}), {"ok": True})
        self.assertEqual(c.read_json(operations.directory(self.host, self.operation) / "release-plan.json")["public"], plan)

    def test_ordinary_optional_record_io_errors_follow_main(self):
        self.pair()
        @contextmanager
        def io_error(path):
            # Exercise the filesystem underneath both main's Path.exists and
            # the removed lstat guard, at the same optional record.
            def at_target(original):
                def inspect(name, *args, **kwargs):
                    if isinstance(name, (str, Path)) and Path(name) == path:
                        raise OSError(errno.EIO, "optional record unavailable")
                    return original(name, *args, **kwargs)
                return inspect
            with patch.object(os, "stat", at_target(os.stat)), patch.object(os, "lstat", at_target(os.lstat)):
                yield

        def review(operation):
            return self.request("release-plan", operation_id=operation, archive=str(self.archive), archive_sha256=c.digest(self.archive))
        restart = str(uuid.uuid4())
        receipt = self.request("restart", operation_id=restart)
        from admission import AdmissionStore
        hold = AdmissionStore(self.host, self.profile["instance_id"]).durable / "configuration-hold.json"
        cases = [(hold, lambda: self.request("status")), (hold, lambda: self.request("stop")),
                 (hold, lambda: review(str(uuid.uuid4()))),
                 (operations.directory(self.host, restart) / "complete.json",
                  lambda: self.request("restart", operation_id=restart))]
        for name in ("release-plan.json", "request.json", "result.json"):
            operation = str(uuid.uuid4())
            cases.append((operations.directory(self.host, operation) / name, lambda op=operation: review(op)))
        for path, command in cases:
            with self.subTest(path=path), io_error(path):
                # Path.exists propagates EIO on older Python and returns False
                # on newer Python. Main uses that runtime's optional-path rule.
                try:
                    path.exists()
                except OSError:
                    with self.assertRaises(OSError) as refused:
                        command()
                    self.assertEqual(refused.exception.errno, errno.EIO)
                else:
                    result = command()
                    if "ok" in result:
                        self.assertTrue(result["ok"])
                    else:
                        self.assertEqual(result["state"]["instance_id"], self.profile["instance_id"])
                    if path.name == "complete.json":
                        self.assertEqual(result, receipt)

    def test_gen20_client_gen21_host(self):
        self.pair()
        client = {"generation": 20}
        args = self.arguments()
        self.assertEqual(self.request("hello")["client_generation"], {"minimum": 20, "maximum": 21})
        self.assertEqual(self.request("sync", client=client), self.request("sync"))
        plan = self.request("release-plan", **args, client=client)
        self.assertEqual(self.request("release-plan", **args, client=client), plan)
        with patch.object(operations, "launch", side_effect=AssertionError("launched")):
            with self.assertRaises(c.DeployError) as refused:
                self.request("restore", **args, client=client, archive=str(self.upload), archive_sha256=c.digest(self.upload))
            self.assertEqual(refused.exception.code, "client_too_old")
            self.tree.rename(self.tree.with_suffix(".away"))
            with self.assertRaises(c.DeployError) as absent:
                self.request("release-plan", **{**args, "operation_id": str(uuid.uuid4())}, client=client)
            self.assertEqual(absent.exception.code, "rollback_payload_absent")
            self.assertIn("Upgrade the workstation", absent.exception.detail)


class StandardRoutingTests(unittest.TestCase):
    def setUp(self):
        self.fixture = standard.ReleaseTests()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)
        self.host = self.fixture.host
        self.args = {**upgrades.protocol_metadata(), "project": self.fixture.project, "profile": self.fixture.profile}

    def test_standard_rollback_replays_after_current_moves(self):
        fixture = self.fixture
        archives = [fixture.bundle(i) for i in (1, 2, 3)]
        first, second, third = [item[1]["version"] for item in archives]
        fixture.deploy(archives[0][0])
        fixture.deploy(archives[1][0])
        request = {**self.args, "target": first, "expected_current": second, "operation_id": str(uuid.uuid4()), "confirm": True}
        with patch.object(release, "legacy_rollback_plan", side_effect=AssertionError("standard review")):
            self.assertTrue(wiring.manager.execute(self.host, "rollback", request)["ok"])
            fixture.deploy(archives[2][0])
            before = list(self.host.commands)
            self.assertTrue(wiring.manager.execute(self.host, "rollback", request)["unchanged"])
        self.assertEqual(release.current_version(self.host, fixture.entry), third)
        self.assertEqual(before, self.host.commands)

    def test_standard_rejects_archive_target_combination(self):
        args = {**self.args, "target": "20261110T000000Z-abcdef12", "expected_current": "20261111T000000Z-abcdef12",
                "operation_id": str(uuid.uuid4()), "archive": str(self.fixture.root / "archive"), "archive_sha256": "a" * 64}
        with patch.object(release, "legacy_rollback_plan", side_effect=AssertionError), patch.object(release, "rollback", side_effect=AssertionError):
            for action in ("release-plan", "rollback", "restore"):
                with self.subTest(action=action), self.assertRaises(c.DeployError) as caught:
                    wiring.manager.execute(self.host, action, args)
                self.assertEqual(caught.exception.code, "invalid_request")
        self.assertFalse(wiring.manager.execute(self.host, "sync", {**self.args, "rollback_observation": True})["is_feature"])

    def test_gen21_client_gen20_host(self):
        remote = Mock()
        remote.request.return_value = {"tools": {"generation": 20}}
        with patch.dict(os.environ, {"ACTION": "rollback"}, clear=True), patch.object(cli, "SSH", return_value=remote), \
                self.assertRaisesRegex(cli.LocalError, "host_upgrade_required.*ACTION=tools-plan.*ACTION=tools-apply"):
            cli.deploy(self.fixture.project, self.fixture.profile, {})
        self.assertEqual([call.args[0] for call in remote.request.call_args_list], ["hello"])
        remote.upload.assert_not_called()
        self.assertEqual(self.host.commands, [])

    def test_plain_sync_returns_registry_even_when_current_payload_is_missing(self):
        fixture = self.fixture
        archive, manifest = fixture.bundle(1)
        fixture.deploy(archive)
        tree = release.release_path(self.host, fixture.entry, manifest["version"])
        tree.rename(tree.with_suffix(".fixture"))
        with patch.object(self.host, "lock", side_effect=AssertionError("ordinary sync took a deployment lock")):
            result = wiring.manager.execute(self.host, "sync", self.args)
        self.assertEqual(result, {"profile": fixture.entry["profile"], "topology": fixture.entry["topology"]})
        with self.assertRaises(c.DeployError) as refused:
            wiring.manager.execute(self.host, "sync", {**self.args, "rollback_observation": True})
        self.assertEqual(refused.exception.code, "current_missing")
