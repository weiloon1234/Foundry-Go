"""Publication authority for reviewed releases, including replacement hosts."""
import builtins
import errno
import hashlib
import io
import os
from pathlib import Path
import stat
import uuid
from contextlib import ExitStack, nullcontext, redirect_stderr
from unittest.mock import patch

import test_feature_wiring as wiring
import test_feature_recovery as recovery
import admission
import artifacts
import contracts as c
from host import OperationTimeout
import release
import report
import release_publication as publication


class ReleasePublicationTests(wiring.FeatureWiringFixture):
    def bootstrap(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        return self.host.require_identity(self.project, self.profile)[1]

    def review(self, operation=None):
        return self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                            operation_id=operation or str(uuid.uuid4()))

    def release_counts(self):
        with patch.object(os, "geteuid", return_value=0):
            row, = report.collect_report(self.host)["projects"][0]["instances"]
        return row["admission_use"]["releases"]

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
                        patch.object(publication, "_write_record", wraps=publication._write_record) as write, redirect_stderr(io.StringIO()) as stderr:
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
        with patch.object(publication, "_write_record", side_effect=OSError()), redirect_stderr(io.StringIO()) as stderr:
            reviewed = self.review()
            self.assertTrue(reviewed["ok"])
        self.assertEqual(stderr.getvalue(), "")
        self.assertFalse(proof.exists())
        def fail_evidence_parent(fd):
            if proof.exists() and os.path.samestat(proof.parent.stat(), os.fstat(fd)):
                raise OSError("injected evidence directory sync failure after rename")
            sync(fd)
        with patch.object(os, "fsync", side_effect=fail_evidence_parent), redirect_stderr(io.StringIO()) as stderr:
            self.assertTrue(self.review()["ok"])
        self.assertEqual(stderr.getvalue(), "")
        self.assertTrue(proof.is_file())
        self.assertEqual(proof.stat().st_nlink, 1)
        self.assertEqual(c.read_json(proof), publication.document(entry, self.version,
                         c.canonical_digest(c.read_json(target / "manifest.json"))))
        self.assertEqual(inode, target.stat().st_ino)

    def test_matching_evidence_reuse_performs_no_walk_sync_or_write(self):
        entry = self.bootstrap()
        self.review()
        target = release.release_path(self.host, entry, self.version)
        manifest = c.read_json(target / "manifest.json")
        with patch.object(publication, "_verify_reused") as verify, patch.object(os, "fsync") as sync, \
                patch.object(publication, "_write_record") as write, patch.object(os, "replace") as rename:
            with patch.object(admission, "read_owned") as read_live:
                publication.record(self.host, entry, manifest, target, reused=True, staging=None)
        for call in (read_live, verify, sync, write, rename):
            call.assert_not_called()

    def test_retry_syncs_declarations_directory_before_writing_publication(self):
        entry = self.bootstrap()
        proof = publication.path(self.host, entry, self.version)
        declarations = proof.parent.parent
        sync, replace = os.fsync, os.replace
        events = []
        def sync_declarations(fd):
            if proof.parent.is_dir() and os.path.samestat(declarations.stat(), os.fstat(fd)):
                events.append("sync declarations")
                if len(events) == 1:
                    raise OSError("injected declarations sync failure")
            sync(fd)
        write_record = publication._write_record
        def write(path, value):
            events.append("write proof")
            return write_record(path, value)
        def publish(source, destination):
            if destination == proof:
                events.append("rename proof")
            replace(source, destination)
        with patch.object(os, "fsync", side_effect=sync_declarations), patch.object(os, "replace", side_effect=publish), \
                patch.object(publication, "_write_record", side_effect=write):
            self.assertTrue(self.review()["ok"])
            self.assertEqual(events, ["sync declarations"])
            self.assertTrue(proof.parent.is_dir())
            self.assertFalse(proof.exists())
            self.assertTrue(self.review()["ok"])
        self.assertEqual(events, ["sync declarations", "sync declarations", "write proof", "rename proof"])
        self.assertEqual(proof.stat().st_nlink, 1)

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

    def test_verified_review_repairs_damaged_record_and_root_report_witnesses_release(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        expected = c.read_json(proof)
        for damage in ("malformed", "conflict", "boolean_schema", "wrong_mode", "unsafe_mode", "two_links"):
            with self.subTest(damage=damage):
                if damage == "malformed":
                    proof.write_bytes(b"{")
                elif damage in ("conflict", "boolean_schema"):
                    change = {"release_schema": 1} if damage == "conflict" else {"schema": True}
                    c.atomic_json(proof, {**expected, **change}, mode=0o600)
                elif damage == "two_links":
                    os.link(proof, proof.with_suffix(".alias"))
                else:
                    proof.chmod(0o644 if damage == "wrong_mode" else 0o666)
                before = proof.stat().st_ino
                with redirect_stderr(io.StringIO()) as stderr:
                    plan = self.review()
                self.assertEqual((plan["ok"], plan["action"], plan["release"]), (True, "activate", self.version))
                self.assertTrue(plan["plan_token"])
                self.assertEqual(stderr.getvalue(), "")
                info = proof.stat()
                self.assertNotEqual(info.st_ino, before)
                self.assertEqual((stat.S_IMODE(info.st_mode), info.st_nlink, info.st_uid), (0o600, 1, os.geteuid()))
                self.assertEqual(c.read_json(proof), expected)
                releases = self.release_counts()
                self.assertEqual((releases["observed"], releases["unknown"], releases["inventory_incomplete"]),
                                 (1, 0, False))

    def refreshed_upload(self):
        """Model the inspected and extracted manifests from the two upload revisions."""
        unpack = release.unpack_archive
        def unpack_revision(host, archive, destination, entry, checksum, **kwargs):
            manifest = unpack(host, archive, destination, entry, checksum, **kwargs)
            if destination is None:
                return {**manifest, "build_number": 1}
            extracted = {**manifest, "build_number": 1.0}
            c.atomic_json(destination / "manifest.json", extracted)
            return extracted
        return patch.object(release, "unpack_archive", side_effect=unpack_revision)

    def assert_refreshed_release_unknown(self, entry):
        live = c.read_json(release.release_path(self.host, entry, self.version) / "manifest.json")
        inspected = {**live, "build_number": 1}
        self.assertEqual(inspected, live)
        index = c.read_json(release.declaration_index(self.host, entry, live))
        self.assertEqual(index["manifest_sha256"], c.canonical_digest(inspected))
        self.assertNotEqual(index["manifest_sha256"], c.canonical_digest(live))
        self.assertFalse(publication.path(self.host, entry, self.version).exists())
        counts = self.release_counts()
        self.assertEqual((counts["observed"], counts["unknown"], counts["inventory_incomplete"]), (1, 1, False))

    def test_fresh_review_of_refreshed_upload_returns_activate_plan_without_proof(self):
        entry = self.bootstrap()
        with self.refreshed_upload(), redirect_stderr(io.StringIO()) as stderr:
            plan = self.review()
        self.assertEqual((plan["ok"], plan["action"], plan["release"]), (True, "activate", self.version))
        self.assertTrue(plan["plan_token"])
        self.assertEqual(stderr.getvalue(), "")
        self.assert_refreshed_release_unknown(entry)

    def test_replacement_recovery_of_refreshed_upload_activates_without_proof(self):
        registry, entry = recovery.FeatureRecoveryTests.target(self)
        with self.host.lock("host"), self.refreshed_upload(), redirect_stderr(io.StringIO()) as stderr:
            recovery.FeatureRecoveryTests.prepare(self, registry, entry)
            result = recovery.lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertTrue(recovery.lifecycle.recovery_ready(self.host, entry, self.journal))
        self.assertEqual(result, {"version": self.version})
        self.assertEqual(stderr.getvalue(), "")
        self.assert_refreshed_release_unknown(entry)

    def test_reuse_requires_live_canonical_manifest_digest_before_creating_or_repairing_proof(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        live = release.release_path(self.host, entry, self.version) / "manifest.json"
        original = c.read_json(live)
        for field in ("schema", "deployment.schema"):
            changed = {**original, "schema": 2.0} if field == "schema" else {
                **original, "deployment": {**original["deployment"], "schema": 2.0}}
            self.assertEqual(changed, original)
            self.assertNotEqual(c.canonical_digest(changed), c.canonical_digest(original))
            c.atomic_json(live, changed)
            for damaged in (False, True):
                with self.subTest(field=field, damaged=damaged):
                    if damaged:
                        proof.write_bytes(b"{")
                        proof.chmod(0o600)
                        before = proof.stat()
                    else:
                        proof.unlink(missing_ok=True)
                    with redirect_stderr(io.StringIO()) as stderr:
                        plan = self.review()
                    self.assertEqual((plan["ok"], plan["action"], plan["release"]), (True, "activate", self.version))
                    self.assertTrue(plan["plan_token"])
                    self.assertEqual(stderr.getvalue(), "")
                    if damaged:
                        self.assertEqual((proof.stat().st_ino, proof.stat().st_mtime_ns, proof.read_bytes()),
                                         (before.st_ino, before.st_mtime_ns, b"{"))
                    else:
                        self.assertFalse(proof.exists())
                    releases = self.release_counts()
                    self.assertEqual((releases["observed"], releases["unknown"]), (1, 1))

    def test_hardlinked_stale_names_survive_single_link_record_repair(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        expected = c.read_json(proof)
        for name in (".publication-repair", ".publication-oldtemp"):
            with self.subTest(name=name):
                stale = proof.with_name(name)
                os.link(proof, stale)
                old = stale.stat()
                self.assertEqual(old.st_nlink, 2)
                self.assertTrue(self.review()["ok"])
                info = proof.stat()
                self.assertNotEqual(info.st_ino, old.st_ino)
                self.assertEqual((info.st_nlink, stat.S_IMODE(info.st_mode)), (1, 0o600))
                self.assertEqual((stale.stat().st_ino, stale.stat().st_nlink), (old.st_ino, 1))
                self.assertEqual(c.read_json(proof), expected)
                self.assertEqual(hashlib.sha256(proof.read_bytes()).hexdigest(), c.canonical_digest(expected))
                self.assertEqual(self.release_counts()["unknown"], 0)

    def test_large_wrong_mode_staging_file_is_never_opened_for_issue_or_repair(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        stale = proof.with_name(".publication-repair")
        with stale.open("xb") as stream:
            stream.truncate(64 * 1024 * 1024)
        stale.chmod(0o666)
        before = stale.stat()
        opened = []
        def guard(opener):
            def open_file(file, *args, **kwargs):
                if not isinstance(file, int) and Path(file) == stale:
                    opened.append(file)
                    raise AssertionError("opened stale staging file")
                return opener(file, *args, **kwargs)
            return open_file
        for missing in (True, False):
            with self.subTest(missing=missing):
                if missing:
                    proof.unlink()
                else:
                    proof.write_bytes(b"{")
                with ExitStack() as stack:
                    for owner in (builtins, io, os):
                        stack.enter_context(patch.object(owner, "open", guard(owner.open)))
                    self.assertTrue(self.review()["ok"])
                self.assertEqual(opened, [])
                self.assertEqual(proof.stat().st_nlink, 1)
                self.assertEqual(self.release_counts()["unknown"], 0)
                info = stale.stat()
                self.assertEqual((info.st_ino, info.st_size, info.st_mode, info.st_mtime_ns),
                                 (before.st_ino, before.st_size, before.st_mode, before.st_mtime_ns))

    def test_damaged_payload_with_matching_publication_counts_as_known_and_review_refuses(self):
        entry = self.bootstrap()
        self.review()
        artisan = release.release_path(self.host, entry, self.version) / "artisan"
        artisan.write_bytes(b"damaged after publication")
        with self.assertRaises(c.DeployError) as refused:
            self.review()
        self.assertEqual(refused.exception.code, "release_conflict")
        releases = self.release_counts()
        self.assertEqual((releases["observed"], releases["unknown"]), (1, 0))

    def test_interrupted_repair_leaves_old_record_until_successful_retry(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        expected = c.read_json(proof)
        proof.write_bytes(b"{")
        damaged_inode = proof.stat().st_ino
        replace = os.replace
        def interrupt(source, destination):
            if destination == proof:
                raise OSError("injected before final rename")
            replace(source, destination)
        with patch.object(os, "replace", side_effect=interrupt):
            for _ in range(2):
                self.assertTrue(self.review()["ok"])
                self.assertEqual((proof.read_bytes(), proof.stat().st_ino), (b"{", damaged_inode))
                self.assertEqual(list(proof.parent.iterdir()), [proof])
        self.assertTrue(self.review()["ok"])
        self.assertEqual(c.read_json(proof), expected)
        self.assertEqual(proof.stat().st_nlink, 1)
        self.assertEqual(list(proof.parent.iterdir()), [proof])

    def test_replacement_recovery_repairs_conflicting_evidence(self):
        registry, entry = recovery.FeatureRecoveryTests.target(self)
        proof = publication.path(self.host, entry, self.version)
        admission.protected_directory(self.host, proof.parent, 0o700)
        c.atomic_json(proof, {"host_id": self.journal["intent"]["source_profile"]["host"]["host_id"]}, mode=0o600)
        before = proof.stat().st_ino
        with self.host.lock("host"), redirect_stderr(io.StringIO()) as stderr:
            recovery.FeatureRecoveryTests.prepare(self, registry, entry)
        target = release.release_path(self.host, entry, self.version)
        self.assertEqual(stderr.getvalue(), "")
        self.assertNotEqual(proof.stat().st_ino, before)
        self.assertEqual(c.read_json(proof), publication.document(entry, self.version,
                         c.canonical_digest(c.read_json(target / "manifest.json"))))

    def test_unsafe_publication_directory_preserves_existing_record(self):
        entry = self.bootstrap()
        self.review()
        proof = publication.path(self.host, entry, self.version)
        proof.write_bytes(b"{")
        before = proof.stat()
        proof.parent.chmod(0o777)
        with redirect_stderr(io.StringIO()) as stderr:
            self.assertTrue(self.review()["ok"])
        self.assertEqual(stderr.getvalue(), "")
        self.assertEqual((proof.read_bytes(), proof.stat().st_ino), (b"{", before.st_ino))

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
        with patch.object(publication, "_write_record", side_effect=timeout), self.assertRaises(OperationTimeout) as raised:
            self.review()
        self.assertIs(raised.exception, timeout)
        self.assertFalse(proof.exists())

    def test_evidence_write_failure_preserves_deploy_and_recovery(self):
        with patch.object(publication, "_write_record", side_effect=ValueError("private canary")), redirect_stderr(io.StringIO()) as stderr:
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
