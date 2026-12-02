"""Historical upload ownership, interruption and replay at the feature operation boundary."""
from contextlib import contextmanager
from dataclasses import asdict
import shutil
import uuid
from unittest.mock import patch

import test_feature_wiring as wiring
import test_feature_recovery as recovery
import admission
import contracts as c
import feature_lifecycle as lifecycle
import feature_plan
import operations
import release
import rollback_archive as archive


class RollbackBindingTests(wiring.FeatureWiringFixture):
    def setup_target(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.current = self.version
        self.build_archive(version="20261115T000000Z-abcdef12")
        self.original_review = self.request("release-plan", operation_id=str(uuid.uuid4()),
            archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.registry, self.entry = self.host.require_identity(self.project, self.profile)
        self.operation = str(uuid.uuid4())
        self.trail = operations.directory(self.host, self.operation)
        self.target = release.release_path(self.host, self.entry, self.version)
        self.hidden = self.target.with_suffix(".away")
        self.target.rename(self.hidden)

    @contextmanager
    def locked(self):
        with self.host.lock("host"), self.host.lock(self.profile["instance_id"]):
            yield

    def reserve(self):
        return archive.reserve(self.host, self.registry, self.entry, self.operation, self.version, self.current,
                               self.archive, c.digest(self.archive))[0]

    def lookup(self):
        return feature_plan.plan(self.host, self.project, self.profile, None, None, self.operation,
                                 target=self.version, expected_current=self.current, historical_review=True)

    def test_archive_binding_blocks_other_actions_and_foreign_instance(self):
        self.setup_target()
        with self.locked():
            binding = self.reserve()
        with patch.object(lifecycle, "compact_history", side_effect=AssertionError("early compaction")):
            for call in (lambda: self.request("stop", operation_id=self.operation),
                         lambda: self.request("release-plan", operation_id=self.operation, archive=str(self.archive),
                                              archive_sha256=c.digest(self.archive))):
                with self.assertRaises(c.DeployError) as error:
                    call()
                self.assertEqual(error.exception.code, "operation_identity")
        foreign = {**self.entry, "profile": {**self.profile, "instance_id": str(uuid.uuid4())}}
        with self.locked(), self.assertRaises(c.DeployError):
            archive.guard(self.host, foreign, self.operation, "rollback", registry=self.registry,
                          target=self.version, expected_current=self.current)
        self.assertEqual(c.read_json(self.trail / archive.RECORD), asdict(binding))

    def test_prepared_deploy_blocks_archive_binding(self):
        self.setup_target()
        self.operation = self.original_review["operation_id"]
        trail = operations.directory(self.host, self.operation)
        (trail / "release-plan.json").unlink()
        prepared = (trail / "prepared-release.json").read_bytes()
        with self.locked(), self.assertRaises(c.DeployError):
            self.reserve()
        self.assertEqual((trail / "prepared-release.json").read_bytes(), prepared)
        self.assertFalse((trail / archive.RECORD).exists())

    def test_owner_without_request_is_never_adopted(self):
        self.setup_target()
        with self.locked():
            binding = self.reserve()
            request = {"schema": 1, "project": self.project, "profile": self.profile, "operation_id": self.operation,
                       "action": "rollback", "target": self.version, "expected_current": self.current}
            def interrupt():
                raise KeyboardInterrupt
            with self.assertRaises(KeyboardInterrupt):
                operations.prepare(self.host, self.registry, self.entry, request, before_request_write=interrupt)
            owner = (self.trail / "owner.json").read_bytes()
            for call in (self.reserve, lambda: archive.scratch(self.host, self.entry, binding)):
                with self.assertRaises(c.DeployError):
                    call()
        with self.assertRaises(c.DeployError):
            self.lookup()
        self.assertFalse((self.trail / "request.json").exists())
        self.assertEqual((self.trail / "owner.json").read_bytes(), owner)

    def test_rollback_retry_checks_every_bound_field(self):
        self.setup_target()
        with self.locked():
            binding = self.reserve()
            for key, value in (("schema", 2), ("host_id", str(uuid.uuid4())), ("project_id", str(uuid.uuid4())),
                               ("instance_id", str(uuid.uuid4())), ("operation_id", str(uuid.uuid4())),
                               ("action", "activate"), ("target", self.current), ("expected_current", self.version),
                               ("manifest_sha256", "a" * 64), ("archive_sha256", "f" * 64)):
                with self.subTest(key=key):
                    c.atomic_json(self.trail / archive.RECORD, {**asdict(binding), key: value}, mode=0o600)
                    with self.assertRaises(c.DeployError):
                        self.reserve()
            c.atomic_json(self.trail / archive.RECORD, asdict(binding), mode=0o600)
            # A different gzip timestamp changes transport identity without changing tar members.
            data = bytearray(self.archive.read_bytes())
            data[4] ^= 1
            self.archive.write_bytes(data)
            with self.assertRaises(c.DeployError) as failure:
                self.reserve()
            self.assertEqual(failure.exception.code, "operation_identity")
        self.assertFalse(operations.staging(self.host, self.entry, self.operation).exists())

    def test_recovery_checks_binding_before_clean_staging(self):
        registry, entry = recovery.FeatureRecoveryTests.target(self)
        intent = self.journal["intent"]
        operation = intent["operation_id"]
        binding = archive.Binding(1, self.profile["host"]["host_id"], entry["project_id"], self.profile["instance_id"],
            operation, "rollback", self.version, self.version, c.digest(self.archive), "a" * 64, str(uuid.uuid4()))
        trail = operations.directory(self.host, operation)
        admission.protected_directory(self.host, trail, 0o700)
        c.atomic_json(trail / archive.RECORD, asdict(binding), mode=0o600)
        with self.host.lock("host"), patch.object(operations, "clean_staging") as clean, self.assertRaises(c.DeployError) as error:
            recovery.FeatureRecoveryTests.prepare(self, registry, entry)
        self.assertEqual(error.exception.code, "operation_identity")
        clean.assert_not_called()
        self.assertFalse((trail / "recovery-source.json").exists())

    def test_binding_only_and_partial_scratch_retry(self):
        self.setup_target()
        with self.locked():
            binding = self.reserve()
        with self.assertRaises(c.DeployError) as interrupted:
            self.lookup()
        self.assertEqual(interrupted.exception.code, "rollback_payload_absent")
        with self.locked():
            path = archive.scratch(self.host, self.entry, self.reserve())
            (path / "release").mkdir()
            (path / "release" / "partial").write_bytes(b"partial")
            self.assertEqual(path, archive.scratch(self.host, self.entry, self.reserve()))
            self.assertEqual([], list(path.iterdir()))
            foreign = path.parent / "foreign"
            foreign.touch()
            with self.assertRaises(c.DeployError):
                archive.scratch(self.host, self.entry, binding)
            self.assertTrue(foreign.exists())
            foreign.unlink()
            path.rename(path.with_suffix(".original"))
            path.mkdir()
            with self.assertRaises(c.DeployError):
                archive.scratch(self.host, self.entry, binding)
            path.rmdir()
            path.with_suffix(".original").rename(path)
        with patch.object(admission, "ATTEMPT_HISTORY", 0), self.host.lock("host"):
            lifecycle.compact_history(self.host, self.entry, ())
        self.assertFalse(self.trail.exists())
        self.assertFalse(path.parent.exists())
        with self.locked():
            self.assertNotEqual(self.reserve().scratch_id, binding.scratch_id)

    def test_completed_rollback_replays_without_plan_or_archives(self):
        self.setup_target()
        with self.locked():
            self.reserve()
        self.hidden.rename(self.target)
        # Model the completed preparation at the publisher boundary.
        prepared = c.read_json(operations.directory(self.host, self.original_review["operation_id"]) / "prepared-release.json")
        c.atomic_json(self.trail / "prepared-release.json", prepared, mode=0o600)
        plan = self.lookup()
        arguments = dict(target=self.version, expected_current=self.current, operation_id=self.operation, plan_token=plan["plan_token"])
        result = self.request("rollback", **arguments)
        self.profile = result["profile_update"]
        (self.trail / "release-plan.json").unlink()
        self.archive.unlink()
        before = list(self.host.started)
        self.assertEqual(self.lookup()["plan_token"], arguments["plan_token"])
        self.assertEqual(self.request("rollback", **arguments), result)
        completion = self.trail / "complete.json"
        correct = completion.read_bytes()
        c.atomic_json(completion, {**c.read_json(completion), "result_sha256": "a" * 64}, mode=0o600)
        with self.assertRaises(c.DeployError):
            self.lookup()
        completion.write_bytes(correct)
        store = admission.AdmissionStore(self.host, self.profile["instance_id"])
        invocation = store.cleanup_records()[self.operation]["invocation_id"]
        store.cleanup_status(self.operation, invocation, "pending")
        with self.assertRaises(c.DeployError) as cleanup:
            self.lookup()
        self.assertEqual(cleanup.exception.code, "operation_cleanup_pending")
        store.cleanup_status(self.operation, invocation, "complete")
        completion.unlink()
        failure = {"error": {"code": "stale_plan", "detail": "Observed state changed."}}
        c.atomic_json(self.trail / "result.json", failure, mode=0o600)
        self.assertEqual(self.lookup()["plan_token"], arguments["plan_token"])
        with self.assertRaises(c.DeployError) as replay:
            self.request("rollback", **arguments)
        self.assertEqual(replay.exception.code, "stale_plan")
        self.assertEqual(self.host.started, before)
        shutil.rmtree(self.trail)
        self.assertTrue(release.operation_record_exists(self.host, self.entry, self.operation))
        with self.assertRaises(c.DeployError) as expired:
            self.lookup()
        self.assertEqual(expired.exception.code, "operation_identity")

    def test_refused_before_durable_attempt_can_get_new_review_after_expiry(self):
        self.setup_target()
        with self.locked():
            self.reserve()
        self.hidden.rename(self.target)
        prepared = c.read_json(operations.directory(self.host, self.original_review["operation_id"]) / "prepared-release.json")
        c.atomic_json(self.trail / "prepared-release.json", prepared, mode=0o600)
        plan = self.lookup()
        reviewed = feature_plan.reviewed
        def drift(*args, **kwargs):
            if kwargs.get("pin") is not None:
                raise c.DeployError("stale_plan", "Host changed after confirmation.")
            return reviewed(*args, **kwargs)
        with patch.object(feature_plan, "reviewed", side_effect=drift), self.assertRaises(c.DeployError):
            self.request("rollback", target=self.version, expected_current=self.current, operation_id=self.operation,
                         plan_token=plan["plan_token"])
        self.assertEqual(c.read_json(self.trail / "result.json")["error"]["code"], "stale_plan")
        self.assertFalse(release.operation_record_exists(self.host, self.entry, self.operation))
        self.assertTrue(self.lookup()["replay"])
        with patch.object(admission, "ATTEMPT_HISTORY", 0), self.host.lock("host"):
            lifecycle.compact_history(self.host, self.entry, ())
        self.assertFalse(self.trail.exists())
        self.assertNotEqual(self.lookup()["plan_token"], plan["plan_token"])

    def test_orphan_staging_and_foreign_durable_record_block_first_write(self):
        self.setup_target()
        stage = operations.staging(self.host, self.entry, self.operation)
        admission.protected_directory(self.host, stage, 0o700)
        unknown = stage / "unknown"
        unknown.write_bytes(b"before binding")
        with self.locked(), self.assertRaises(c.DeployError):
            self.reserve()
        self.assertEqual(unknown.read_bytes(), b"before binding")
        self.assertFalse(self.trail.exists())
        self.operation = str(uuid.uuid4())
        foreign_id = str(uuid.uuid4())
        foreign = {**self.entry, "name": "other-instance", "profile": {**self.profile, "instance_id": foreign_id}}
        self.registry["instances"][foreign_id] = foreign
        recorded = release._operation_path(self.host, foreign, self.operation)
        c.atomic_json(recorded, {"operation_id": self.operation}, mode=0o600)
        with self.locked(), self.assertRaises(c.DeployError):
            self.reserve()
        self.assertFalse(operations.directory(self.host, self.operation).exists())
        self.assertTrue(recorded.is_file())

    def test_missing_scratch_receipt_and_mount_boundary_leave_partial_tree_intact(self):
        self.setup_target()
        with self.locked():
            binding = self.reserve()
            path = archive.scratch(self.host, self.entry, binding)
            partial = path / "release"
            partial.mkdir()
            data = partial / "member"
            data.write_bytes(b"unchanged")
            mount = archive._mount
            with patch.object(archive, "_mount", side_effect=lambda p, i: -1 if p == partial else mount(p, i)):
                with self.assertRaises(c.DeployError):
                    archive.scratch(self.host, self.entry, binding)
            self.assertEqual(data.read_bytes(), b"unchanged")
            (self.trail / archive.SCRATCH).unlink()
            with self.assertRaises(c.DeployError):
                archive.scratch(self.host, self.entry, binding)
            self.assertEqual(data.read_bytes(), b"unchanged")

    def test_wrong_archive_with_valid_sidecar_fails_before_binding(self):
        self.setup_target()
        target = self.version
        # The transport hash really is that of the supplied file. Its embedded release is different.
        self.build_archive(version="20261116T000000Z-abcdef12")
        self.version = target
        with self.locked(), self.assertRaises(c.DeployError) as refused:
            self.reserve()
        self.assertEqual(refused.exception.code, "release_identity")
        self.assertFalse(self.trail.exists())
        self.assertFalse(operations.staging(self.host, self.entry, self.operation).exists())
