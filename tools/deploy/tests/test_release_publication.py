"""Publication authority for reviewed releases, including replacement hosts."""
import builtins
import errno
import io
import os
from pathlib import Path
import stat
import uuid
from contextlib import nullcontext, redirect_stderr
from unittest.mock import patch

import test_feature_wiring as wiring
import test_feature_recovery as recovery
import admission
import artifacts
import contracts as c
from host import OperationTimeout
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
                with patch.object(admission, "_fsync_directory", side_effect=inject), \
                        patch.object(publication.os, "link", wraps=os.link) as write, redirect_stderr(io.StringIO()) as stderr:
                    plan = self.review()
                write.assert_not_called()
                self.assertEqual(stderr.getvalue(), "")
                self.assertEqual((plan["ok"], plan["action"], plan["release"]), (True, "activate", self.version))
                self.assertTrue(plan["plan_token"])
                self.assertEqual(proof.exists(), has_proof)

    def test_publication_crash_prefixes_and_equal_retry(self):
        entry = self.bootstrap()
        target = release.release_path(self.host, entry, self.version)
        proof = publication.path(self.host, entry, self.version)
        sync = os.fsync
        def fail_parent(fd):
            if target.is_dir() and os.path.samestat(target.parent.stat(), os.fstat(fd)):
                raise OSError("injected release parent sync failure")
            sync(fd)
        operation = str(uuid.uuid4())
        with patch.object(os, "fsync", side_effect=fail_parent), self.assertRaises(OSError):
            self.review(operation)
        with self.assertRaises(c.DeployError) as retry:
            self.review(operation)
        self.assertEqual(retry.exception.code, "artifact_conflict")
        self.assertTrue(target.is_dir())
        self.assertFalse(proof.exists())
        inode = target.stat().st_ino
        with patch.object(publication, "mkstemp", side_effect=OSError()), redirect_stderr(io.StringIO()) as stderr:
            reviewed = self.review()
            self.assertTrue(reviewed["ok"])
        self.assertEqual(stderr.getvalue(), "")
        self.assertFalse(proof.exists())
        def fail_evidence_parent(fd):
            if proof.exists() and os.path.samestat(proof.parent.stat(), os.fstat(fd)):
                raise OSError("injected evidence directory sync failure after link")
            sync(fd)
        with patch.object(os, "fsync", side_effect=fail_evidence_parent), redirect_stderr(io.StringIO()) as stderr:
            self.assertTrue(self.review()["ok"])
        self.assertEqual(stderr.getvalue(), "")
        self.assertTrue(proof.is_file())
        self.assertEqual(c.read_json(proof), publication.document(entry, self.version,
                         c.canonical_digest(c.read_json(target / "manifest.json"))))
        self.assertEqual(inode, target.stat().st_ino)

    def test_matching_evidence_reuse_performs_no_walk_sync_or_write(self):
        entry = self.bootstrap()
        self.review()
        target = release.release_path(self.host, entry, self.version)
        manifest = c.read_json(target / "manifest.json")
        with patch.object(publication, "_verify_reused") as verify, patch.object(os, "fsync") as sync, \
                patch.object(publication, "mkstemp") as create, patch.object(os, "link") as link:
            publication.record(self.host, entry, manifest, reused_at=target)
        for call in (verify, sync, create, link):
            call.assert_not_called()

    def test_independent_record_wins_link_race_and_retains_its_inode(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        matching = proof.read_bytes()
        link = os.link
        for data in (matching, b'{"schema": 9}'):
            with self.subTest(matching=data == matching):
                proof.unlink()
                installed = []
                def race(source, destination):
                    self.assertEqual(Path(source).stat().st_mode & 0o777, 0o600)
                    self.assertEqual(Path(source).read_bytes(), matching)
                    with open(destination, "xb") as stream:
                        os.fchmod(stream.fileno(), 0o600)
                        stream.write(data)
                        installed.append(os.fstat(stream.fileno()).st_ino)
                    return link(source, destination)
                with patch.object(os, "link", side_effect=race), redirect_stderr(io.StringIO()) as stderr:
                    self.assertTrue(self.review()["ok"])
                self.assertEqual(stderr.getvalue(), "")
                self.assertEqual(installed, [proof.stat().st_ino])
                self.assertEqual(proof.read_bytes(), data)
                self.assertEqual(list(proof.parent.iterdir()), [proof])

    def test_unexpected_evidence_errors_return_the_ordinary_activate_plan(self):
        entry = self.bootstrap()
        for i, (name, fault) in enumerate((("path", KeyError()), ("document", TypeError()),
                                           ("_existing", RuntimeError()))):
            with self.subTest(name=name):
                self.build_archive(version=f"20261116T00000{i}Z-abcdef12")
                proof = publication.path(self.host, entry, self.version)
                with patch.object(publication, name, side_effect=fault), redirect_stderr(io.StringIO()) as stderr:
                    plan = self.review()
                self.assertEqual((plan["ok"], plan["action"], plan["release"]), (True, "activate", self.version))
                self.assertTrue(plan["plan_token"])
                self.assertEqual(stderr.getvalue(), "")
                self.assertTrue(release.release_path(self.host, entry, self.version).is_dir())
                self.assertFalse(proof.exists())

    def test_evidence_import_is_optional_and_process_interruption_propagates(self):
        entry = self.bootstrap()
        proof = publication.path(self.host, entry, self.version)
        original_import = builtins.__import__
        def unavailable(name, *args, **kwargs):
            if name == "release_publication":
                raise ImportError(name)
            return original_import(name, *args, **kwargs)
        with patch.object(builtins, "__import__", unavailable), redirect_stderr(io.StringIO()) as stderr:
            plan = self.review()
        self.assertTrue(plan["ok"] and plan["plan_token"])
        self.assertEqual(stderr.getvalue(), "")
        self.assertTrue(release.release_path(self.host, entry, self.version).is_dir())
        self.assertFalse(proof.exists())
        with patch.object(publication, "_existing", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            self.review()

    def test_conflicting_or_unsafe_evidence_preserved_by_ordinary_review(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        value = c.read_json(proof)
        for changes, mode in (({"release_schema": 1}, 0o600), ({"schema": True}, 0o600), ({}, 0o644), ({}, 0o666)):
            with self.subTest(changes=changes, mode=mode):
                c.atomic_json(proof, {**value, **changes}, mode=mode)
                before, data = proof.stat(), proof.read_bytes()
                with redirect_stderr(io.StringIO()) as stderr:
                    plan = self.review()
                self.assertEqual((plan["ok"], plan["action"], plan["release"]), (True, "activate", self.version))
                self.assertTrue(plan["plan_token"])
                self.assertEqual(stderr.getvalue(), "")
                self.assertEqual(proof.read_bytes(), data)
                after = proof.stat()
                self.assertEqual((after.st_ino, after.st_mode, after.st_mtime_ns),
                                 (before.st_ino, before.st_mode, before.st_mtime_ns))

    def test_conflicting_evidence_preserved_by_replacement_recovery(self):
        registry, entry = recovery.FeatureRecoveryTests.target(self)
        proof = publication.path(self.host, entry, self.version)
        admission.protected_directory(self.host, proof.parent, 0o700)
        c.atomic_json(proof, {"host_id": self.journal["intent"]["source_profile"]["host"]["host_id"]}, mode=0o600)
        before, data = proof.stat(), proof.read_bytes()
        with self.host.lock("host"), redirect_stderr(io.StringIO()) as stderr:
            recovery.FeatureRecoveryTests.prepare(self, registry, entry)
        self.assertTrue(release.release_path(self.host, entry, self.version).is_dir())
        self.assertEqual(stderr.getvalue(), "")
        self.assertEqual(proof.read_bytes(), data)
        self.assertEqual(proof.stat().st_ino, before.st_ino)

    def test_evidence_directory_error_is_silent_and_operation_timeout_propagates(self):
        entry = self.bootstrap()
        proof = publication.path(self.host, entry, self.version)
        protect = admission.protected_directory
        def refuse(host, directory, *args, **kwargs):
            if directory == proof.parent:
                raise c.DeployError("admission_ownership", "private canary")
            return protect(host, directory, *args, **kwargs)
        with patch.object(admission, "protected_directory", side_effect=refuse), redirect_stderr(io.StringIO()) as stderr:
            self.assertTrue(self.review()["ok"])
        self.assertEqual(stderr.getvalue(), "")
        self.assertFalse(proof.exists())
        timeout = OperationTimeout("operation budget exhausted")
        with patch.object(publication, "mkstemp", side_effect=timeout), self.assertRaises(OperationTimeout) as raised:
            self.review()
        self.assertIs(raised.exception, timeout)
        self.assertFalse(proof.exists())

    def test_evidence_write_failure_preserves_deploy_and_recovery(self):
        with patch.object(publication, "mkstemp", side_effect=ValueError("private canary")), redirect_stderr(io.StringIO()) as stderr:
            registry, entry = recovery.FeatureRecoveryTests.target(self)
            with self.host.lock("host"):
                recovery.FeatureRecoveryTests.prepare(self, registry, entry)
        self.assertEqual(stderr.getvalue(), "")
        proof = publication.path(self.host, entry, self.version)
        self.assertFalse(proof.exists())

    def test_recovery_publication_uses_replacement_identity(self):
        registry, entry = recovery.FeatureRecoveryTests.target(self)
        with self.host.lock("host"):
            recovery.FeatureRecoveryTests.prepare(self, registry, entry)
        proof = c.read_json(publication.path(self.host, entry, self.version))
        self.assertEqual(proof["host_id"], self.profile["host"]["host_id"])
        self.assertNotEqual(proof["host_id"], self.journal["intent"]["source_profile"]["host"]["host_id"])
        manifest = c.read_json(release.release_path(self.host, entry, self.version) / "manifest.json")
        self.assertEqual(proof, publication.document(entry, self.version, c.canonical_digest(manifest)))
        saved = release.target_declaration(self.host, entry, manifest)
        self.assertEqual(saved["profile"], self.journal["intent"]["effective_profile"])

    def test_lookup_io_failure_preserves_deploy(self):
        entry = self.bootstrap()
        with patch.object(publication, "_existing", side_effect=OSError("private canary")), redirect_stderr(io.StringIO()) as stderr:
            self.assertTrue(self.review()["ok"])
        self.assertEqual(stderr.getvalue(), "")
        self.assertFalse(publication.path(self.host, entry, self.version).exists())

    def test_lookup_io_failure_preserves_replacement_publication(self):
        registry, entry = recovery.FeatureRecoveryTests.target(self)
        with patch.object(publication, "_existing", side_effect=OSError("private canary")), redirect_stderr(io.StringIO()) as stderr, self.host.lock("host"):
            recovery.FeatureRecoveryTests.prepare(self, registry, entry)
        self.assertEqual(stderr.getvalue(), "")
        self.assertFalse(publication.path(self.host, entry, self.version).exists())
        self.assertTrue(release.release_path(self.host, entry, self.version).is_dir())

    def test_ordinary_reuse_of_inexact_release_succeeds_without_new_evidence(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        proof.unlink()
        tree = release.release_path(self.host, entry, self.version)
        extra = tree / "public/unexpected"
        for damage in ("extra_file", "mode", "owner"):
            with self.subTest(damage=damage), redirect_stderr(io.StringIO()) as stderr:
                if damage == "extra_file":
                    extra.write_text("intact declared members")
                elif damage == "mode":
                    (tree / "artisan").chmod(0o744)
                live_binary = tree / "artisan"
                lstat = Path.lstat
                def changed_owner(path):
                    info = lstat(path)
                    if path == live_binary:
                        fields = list(info)
                        fields[stat.ST_UID] = os.geteuid() + 1
                        return os.stat_result(fields)
                    return info
                with patch.object(Path, "lstat", changed_owner) if damage == "owner" else nullcontext():
                    plan = self.review()
                self.assertTrue(plan["ok"])
                self.assertEqual(stderr.getvalue(), "")
                self.assertFalse(proof.exists())
                if extra.exists():
                    extra.unlink()
                (tree / "artisan").chmod(0o755)
