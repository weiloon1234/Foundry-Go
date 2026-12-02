"""Host decisions and SSH error identity for historical feature rollback."""
import copy
import io
import json
import os
import subprocess
import tarfile
import unittest
import uuid
from unittest.mock import patch

import test_feature_wiring as wiring
from test_local import cli
import admission
import artifacts
import contracts as c
import feature_plan
import release
import release_publication
import rollback_import
from topology import parse_topology


class RollbackPayloadTests(wiring.FeatureWiringFixture):
    def bootstrap(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.entry = self.host.require_identity(self.project, self.profile)[1]

    def review(self):
        return self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                            operation_id=str(uuid.uuid4()))

    def retained(self):
        return feature_plan.retained_release(self.host, self.entry, self.version)

    def code(self):
        with self.assertRaises((c.DeployError, OSError)) as failure:
            rollback_import.verify_payload(self.host, self.entry, self.version)
        return getattr(failure.exception, "code", "filesystem_failed")

    def test_only_whole_proved_payload_absence_is_actionable(self):
        self.bootstrap()
        self.review()
        manifest, _, target, roots, _ = self.retained()
        proof = release_publication.path(self.host, self.entry, self.version)
        proof.unlink()
        # Removing a whole namespace also removes the lookup path to its leaf.
        tree = self.host.paths.p(roots["relay"][0]).parents[2]
        tree.rename(tree.with_name("away"))
        self.assertEqual(self.code(), "rollback_payload_absent")
        self.assertEqual(c.read_json(proof)["manifest_sha256"], c.canonical_digest(manifest))
        target.rename(target.with_suffix(".away"))
        self.assertEqual(self.code(), "rollback_payload_absent")
        self.build_archive(version="20261115T000000Z-abcdef12")
        with patch.object(wiring.packages, "inspect", return_value={"missing": ["jq"]}), self.assertRaises(c.DeployError):
            self.review()
        self.assertEqual(self.code(), "rollback_publication_unproved")

    def test_wrong_embedded_version_cannot_verify_a_different_directory(self):
        self.bootstrap()
        self.review()
        original = self.version
        self.build_archive(version="20261115T000000Z-abcdef12")
        self.review()
        second = self.retained()[0]
        self.version = original
        c.atomic_json(release.release_path(self.host, self.entry, original) / "manifest.json", second)
        with patch.object(release, "verified_release", side_effect=AssertionError("wrong verifier path")):
            self.assertEqual(self.code(), "release_conflict")

    def test_denied_unsafe_and_missing_internal_member_are_not_absence(self):
        self.bootstrap()
        self.review()
        manifest, _, target, roots, _ = self.retained()
        tree = self.host.paths.p(roots["relay"][0])
        mode = admission._mode
        def denied(path):
            if path == tree:
                raise PermissionError()
            return mode(path)
        with patch.object(admission, "_mode", side_effect=denied):
            self.assertEqual(self.code(), "rollback_artifacts_required")
        for path in (tree / "relay", target / "manifest.json", target / "artisan",
                     release.declaration_index(self.host, self.entry, manifest)):
            with self.subTest(path=path.name):
                path.parent.chmod(0o755)
                hidden = path.with_suffix(".away")
                path.rename(hidden)
                if path.parent == tree:
                    tree.chmod(0o555)
                self.assertNotEqual(self.code(), "rollback_payload_absent")
                path.parent.chmod(0o755)
                hidden.rename(path)
                if path.parent == tree:
                    tree.chmod(0o555)
        namespace = tree.parent
        hidden = namespace.with_suffix(".away")
        namespace.rename(hidden)
        for kind in ("symlink", "file"):
            with self.subTest(kind=kind):
                if kind == "symlink":
                    namespace.symlink_to(hidden)
                else:
                    namespace.touch()
                self.assertNotEqual(self.code(), "rollback_payload_absent")
                namespace.unlink()
        hidden.rename(namespace)

    def two_artifacts(self):
        with tarfile.open(self.archive, "r:gz") as bundle:
            files = {item.name: bundle.extractfile(item).read() for item in bundle}
        manifest = json.loads(files["manifest.json"])
        deployment = manifest["deployment"]
        topology = deployment["topology"]
        topology["artifacts"]["second"] = copy.deepcopy(topology["artifacts"]["relay"])
        self.topology = parse_topology(topology)
        deployment["topology_sha256"] = manifest["topology_sha256"] = self.topology.sha256
        first = deployment["artifacts"][0]
        path = "deploy/artifacts/second.bin"
        deployment["artifacts"].append({**first, "artifact": "second", "path": path})
        member = next(item for item in deployment["inventory"] if item["path"] == first["path"])
        deployment["inventory"].append({**member, "path": path})
        files[path] = files[first["path"]]
        manifest["files"][path] = first["sha256"]
        files["manifest.json"] = json.dumps(manifest).encode()
        with tarfile.open(self.archive, "w:gz") as bundle:
            for name, data in files.items():
                info = tarfile.TarInfo(name)
                info.size = len(data)
                bundle.addfile(info, io.BytesIO(data))

    def test_missing_first_leaf_corrupt_later_leaf(self):
        self.two_artifacts()
        self.bootstrap()
        self.review()
        roots = self.retained()[3]
        first, second = (self.host.paths.p(roots[name][0]) for name in ("relay", "second"))
        first.chmod(0o755)
        first.rename(first.with_suffix(".away"))
        corrupt = second / "relay"
        corrupt.chmod(0o755)
        corrupt.write_bytes(b"damaged")
        corrupt.chmod(0o555)
        before = (corrupt.stat().st_ino, corrupt.stat().st_mode, second.stat().st_mode)
        self.assertEqual(self.code(), "rollback_artifacts_required")
        self.assertFalse(first.exists())
        self.assertEqual(before, (corrupt.stat().st_ino, corrupt.stat().st_mode, second.stat().st_mode))
        self.assertEqual(corrupt.read_bytes(), b"damaged")


class RollbackTransportTests(unittest.TestCase):
    def test_ssh_preserves_only_structured_remote_absence(self):
        ssh = object.__new__(cli.SSH)
        ssh.base = ["ssh", "fixture"]
        detail = "The release is absent."
        def response(code):
            return json.dumps({"error": {"code": code, "detail": detail}}).encode()
        for status, stdout, expected in (
                (1, response("rollback_payload_absent"), "rollback_payload_absent"),
                (1, response("release_conflict"), "release_conflict"),
                (255, response("rollback_payload_absent"), None), (1, b"invalid", None),
                (0, response("rollback_payload_absent"), None), (1, b'{"error":[]}', None)):
            result = subprocess.CompletedProcess([], status, stdout, b"private-canary")
            with self.subTest(status=status, expected=expected), patch.object(cli.subprocess, "run", return_value=result):
                with self.assertRaises(cli.LocalError) as failure:
                    ssh.request("release-plan", {})
                self.assertEqual(getattr(failure.exception, "code", None), expected)
                if expected:
                    self.assertIsInstance(failure.exception, cli.RemoteError)
                    self.assertEqual(failure.exception.detail, detail)
                    self.assertEqual(str(failure.exception), expected + ": " + detail)
                self.assertNotIn("private-canary", str(failure.exception))
        with patch.object(cli.subprocess, "run", side_effect=subprocess.TimeoutExpired([], 20)):
            with self.assertRaisesRegex(cli.LocalError, "timed out") as timeout:
                ssh.request("release-plan", {})
            self.assertNotIsInstance(timeout.exception, cli.RemoteError)
