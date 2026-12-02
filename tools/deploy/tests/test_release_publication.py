"""Publication authority for reviewed releases, including replacement hosts."""
import copy
import errno
import io
import os
import uuid
from contextlib import redirect_stderr
from unittest.mock import patch

import test_feature_wiring as wiring
import test_feature_recovery as recovery
import admission
import artifacts
import contracts as c
import feature_plan
import operations
import release
import release_publication as publication


class ReleasePublicationTests(wiring.FeatureWiringFixture):
    def bootstrap(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        return self.host.require_identity(self.project, self.profile)[1]

    def review(self, operation=None):
        return self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                            operation_id=operation or str(uuid.uuid4()))

    def test_failed_index_is_not_publication(self):
        entry = self.bootstrap()
        with patch.object(wiring.packages, "inspect", return_value={"missing": ["jq"]}), self.assertRaises(c.DeployError):
            self.review()
        self.assertTrue(release.declaration_index(self.host, entry, {"version": self.version}).exists())
        self.assertFalse(release.release_path(self.host, entry, self.version).exists())
        self.assertFalse(publication.path(self.host, entry, self.version).exists())
        with self.assertRaises(c.DeployError) as error:
            publication.prove_absent_release(self.host, entry, self.version)
        self.assertEqual(error.exception.code, "rollback_publication_unproved")

    def test_reviewed_never_selected_has_publication_proof(self):
        entry = self.bootstrap()
        self.assertTrue(self.review()["ok"])
        self.assertIsNone(release.current_version(self.host, entry))
        target = release.release_path(self.host, entry, self.version)
        proof = publication.path(self.host, entry, self.version)
        self.assertEqual(proof.stat().st_mode & 0o777, 0o600)
        self.assertEqual(c.read_json(proof), {"schema": 1, "release_schema": 2, "instance_id": self.profile["instance_id"],
            "host_id": self.profile["host"]["host_id"], "version": self.version,
            "manifest_sha256": c.canonical_digest(c.read_json(target / "manifest.json"))})
        target.rename(target.with_suffix(".hidden"))
        self.assertEqual(publication.prove_absent_release(self.host, entry, self.version)["archive_sha256"], c.digest(self.archive))

    def test_generation_20_ordinary_review_reuses_sealed_leaf_without_sync(self):
        entry = self.bootstrap()
        self.review()
        target = release.release_path(self.host, entry, self.version)
        declaration = c.ReleaseDeclaration.parse(c.read_json(target / "manifest.json")["deployment"])
        ref, = artifacts.references(declaration)
        leaf = artifacts.published_path(self.host, entry["name"], ref)
        self.assertEqual(leaf.stat().st_mode & 0o777, 0o555)
        fsync = os.fsync
        for directory in (leaf, leaf.parent):
            with self.subTest(directory=directory):
                identity = directory.stat()
                attempts = []
                def inject(fd):
                    if os.path.samestat(identity, os.fstat(fd)):
                        attempts.append(fd)
                        raise OSError(errno.EIO, "sealed artifact sync")
                    fsync(fd)
                with patch.object(os, "fsync", side_effect=inject):
                    plan = self.request("release-plan", client={"generation": 20}, operation_id=str(uuid.uuid4()),
                                        archive=str(self.archive), archive_sha256=c.digest(self.archive))
                self.assertEqual((plan["ok"], plan["action"], plan["release"]), (True, "activate", self.version))
                self.assertTrue(plan["plan_token"])
                self.assertEqual(attempts, [])

    def test_release_parent_sync_failure_on_reuse_preserves_review_without_backfill(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        parent = release.release_path(self.host, entry, self.version).parent
        fsync = admission._fsync_directory
        def inject(path):
            if path == parent:
                raise OSError(errno.EIO, "release parent sync")
            fsync(path)
        for has_proof in (True, False):
            with self.subTest(has_proof=has_proof):
                if not has_proof:
                    proof.unlink()
                with patch.object(admission, "_fsync_directory", side_effect=inject), redirect_stderr(io.StringIO()) as warnings:
                    plan = self.review()
                self.assertEqual(warnings.getvalue().strip(), publication.WARNING)
                self.assertEqual((plan["ok"], plan["action"]), (True, "activate"))
                self.assertEqual(proof.exists(), has_proof)
                prepared = operations.directory(self.host, plan["operation_id"]) / "prepared-release.json"
                self.assertIs(c.read_json(prepared)["publication_verified"], False)

    def test_publication_crash_prefixes_and_equal_retry(self):
        entry = self.bootstrap()
        target = release.release_path(self.host, entry, self.version)
        proof = publication.path(self.host, entry, self.version)
        sync = admission._fsync_directory
        def fail_parent(path):
            if path == target.parent:
                raise OSError("injected release parent sync failure")
            sync(path)
        operation = str(uuid.uuid4())
        with patch.object(admission, "_fsync_directory", side_effect=fail_parent), self.assertRaises(OSError):
            self.review(operation)
        with self.assertRaises(c.DeployError) as retry:
            self.review(operation)
        self.assertEqual(retry.exception.code, "artifact_conflict")
        self.assertTrue(target.is_dir())
        self.assertFalse(proof.exists())
        inode = target.stat().st_ino
        with patch.object(publication, "atomic_json", side_effect=OSError()), redirect_stderr(io.StringIO()) as warnings:
            reviewed = self.review()
            self.assertTrue(reviewed["ok"])
        self.assertIn(publication.WARNING, warnings.getvalue())
        self.assertFalse(proof.exists())
        preparation = c.read_json(operations.directory(self.host, reviewed["operation_id"]) / "prepared-release.json")
        self.assertTrue(preparation.get("publication_verified", True))
        with patch.object(publication, "_sync_evidence", side_effect=OSError()), redirect_stderr(io.StringIO()):
            self.assertTrue(self.review()["ok"])
        self.assertTrue(proof.exists())
        with patch.object(admission, "_fsync_directory", wraps=sync) as sync_retry:
            self.assertTrue(self.review()["ok"])
        for directory in (target.parent, proof.parent, proof.parent.parent):
            sync_retry.assert_any_call(directory)
        self.assertEqual(inode, target.stat().st_ino)

    def test_legacy_prepared_backfill_binds_original_identity(self):
        entry = self.bootstrap()
        operation = self.review()["operation_id"]
        proof = publication.path(self.host, entry, self.version)
        proof.unlink()
        target = release.release_path(self.host, entry, self.version)
        target.rename(target.with_suffix(".hidden"))
        prepared = operations.directory(self.host, operation) / "prepared-release.json"
        prior = c.read_json(prepared)
        for field, value in (("instance_id", str(uuid.uuid4())), ("version", "20261114T000001Z-abcdef12"),
                             ("commit", "aaaaaaa"), ("archive_sha256", "0" * 64), ("roots", {})):
            with self.subTest(field=field):
                changed = copy.deepcopy(prior)
                (changed if field in ("archive_sha256", "roots") else changed["manifest"])[field] = value
                c.atomic_json(prepared, changed, mode=0o600)
                with self.assertRaises(c.DeployError):
                    publication.prove_absent_release(self.host, entry, self.version)
                self.assertFalse(proof.exists())
        c.atomic_json(prepared, prior, mode=0o600)
        publication.prove_absent_release(self.host, entry, self.version)
        self.assertEqual(c.read_json(proof)["manifest_sha256"], c.canonical_digest(prior["manifest"]))

    def test_conflicting_or_unsafe_publication_refuses_verified_reuse(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        value = c.read_json(proof)
        for changes, mode in (({"release_schema": 1}, 0o600), ({}, 0o644)):
            c.atomic_json(proof, {**value, **changes}, mode=mode)
            with self.assertRaises(c.DeployError):
                self.review()
            self.assertEqual(c.read_json(proof), {**value, **changes})
            self.assertEqual(proof.stat().st_mode & 0o777, mode)

    def test_evidence_write_failure_preserves_deploy_and_recovery(self):
        with patch.object(publication, "atomic_json", side_effect=OSError("private canary")), redirect_stderr(io.StringIO()) as warnings:
            registry, entry = recovery.FeatureRecoveryTests.target(self)
            with self.host.lock("host"):
                recovery.FeatureRecoveryTests.prepare(self, registry, entry)
        self.assertIn(publication.WARNING, warnings.getvalue())
        self.assertNotIn("private canary", warnings.getvalue())
        proof = publication.path(self.host, entry, self.version)
        self.assertFalse(proof.exists())
        with self.host.lock("host"), self.host.lock(self.profile["instance_id"]):
            feature_plan.retained_release(self.host, entry, self.version)
        self.assertTrue(proof.exists())

    def test_recovery_publication_uses_replacement_identity(self):
        with patch.object(release, "check_rollback_access", side_effect=AssertionError("rollback probe during publication")):
            registry, entry = recovery.FeatureRecoveryTests.target(self)
            with self.host.lock("host"):
                recovery.FeatureRecoveryTests.prepare(self, registry, entry)
        proof = c.read_json(publication.path(self.host, entry, self.version))
        self.assertEqual(proof["host_id"], self.profile["host"]["host_id"])
        self.assertNotEqual(proof["host_id"], self.journal["intent"]["source_profile"]["host"]["host_id"])
        saved = release.indexed_declaration(self.host, entry, self.version)
        self.assertEqual(saved["profile"], self.journal["intent"]["effective_profile"])

    def test_lookup_io_failure_preserves_deploy_and_authoritative_read_refuses(self):
        entry = self.bootstrap()
        with patch.object(publication, "_existing", side_effect=OSError("private canary")), redirect_stderr(io.StringIO()) as warnings:
            self.assertTrue(self.review()["ok"])
            with self.host.lock("host"), self.host.lock(self.profile["instance_id"]), self.assertRaises(OSError):
                feature_plan.retained_release(self.host, entry, self.version)
        self.assertEqual(warnings.getvalue().strip(), publication.WARNING)
        self.assertFalse(publication.path(self.host, entry, self.version).exists())

    def test_lookup_io_failure_preserves_replacement_publication(self):
        registry, entry = recovery.FeatureRecoveryTests.target(self)
        with patch.object(publication, "_existing", side_effect=OSError("private canary")), redirect_stderr(io.StringIO()) as warnings, self.host.lock("host"):
            recovery.FeatureRecoveryTests.prepare(self, registry, entry)
        self.assertEqual(warnings.getvalue().strip(), publication.WARNING)
        self.assertFalse(publication.path(self.host, entry, self.version).exists())
        self.assertTrue(release.release_path(self.host, entry, self.version).is_dir())

    def test_ordinary_reuse_of_inexact_release_succeeds_without_new_evidence(self):
        entry = self.bootstrap()
        original = self.review()["operation_id"]
        proof = publication.path(self.host, entry, self.version)
        proof.unlink()
        # Withdraw the older, independently attributable prepared proof from this fixture.
        (operations.directory(self.host, original) / "prepared-release.json").unlink()
        tree = release.release_path(self.host, entry, self.version)
        (tree / "public/unexpected").write_text("intact declared members")
        with redirect_stderr(io.StringIO()) as warnings:
            self.assertTrue(self.review()["ok"])
        self.assertEqual(warnings.getvalue().strip(), publication.WARNING)
        self.assertFalse(proof.exists())
        tree.rename(tree.with_suffix(".away"))
        with self.assertRaises(c.DeployError) as refused:
            publication.prove_absent_release(self.host, entry, self.version)
        self.assertEqual(refused.exception.code, "rollback_publication_unproved")

    def test_fresh_and_reused_ordinary_publication_never_probe_as_the_instance(self):
        entry = self.bootstrap()
        proof = publication.path(self.host, entry, self.version)
        for reused in (False, True):
            with self.subTest(reused=reused):
                if reused:
                    proof.unlink()
                with patch.object(release, "check_rollback_access", side_effect=AssertionError("rollback probe during publication")):
                    self.assertTrue(self.review()["ok"])
                self.assertTrue(proof.is_file())
