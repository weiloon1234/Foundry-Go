"""Re-import before the ordinary reviewed rollback, across actual publisher crash boundaries."""
import json
import os
from pathlib import Path
import shutil
import uuid
from unittest.mock import patch

import test_feature_wiring as wiring
import test_feature_recovery as recovery
import test_rollback_archive as payloads
import admission
import artifacts
import contracts as c
import feature_lifecycle as lifecycle
import feature_plan
import operations
import release
import rollback_import
import runtime_config
from topology import parse_topology


class RollbackImportTests(wiring.FeatureWiringFixture):
    def bootstrap(self, private=None):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"],
                     confirm=True, secrets={"configuration": private} if private else {})
        self.registry, self.entry = self.host.require_identity(self.project, self.profile)

    def activate(self):
        self.profile = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))["profile_update"]
        self.registry, self.entry = self.host.require_identity(self.project, self.profile)

    def pair(self, *, two=False, bundles=False, selected=False, secrets=False):
        opts = {"independent": True, "artifact_kind": "bundle" if bundles else "executable", "secrets": secrets, "copies": 2}
        self.build_archive(**opts)
        if two:
            payloads.RollbackPayloadTests.two_artifacts(self)
        self.bootstrap({"FOUNDRY_SERVICE_SECRET__RELAY_TOKEN": "original"} if secrets else None)
        self.target = self.version
        self.upload = self.archive.with_suffix(".original")
        shutil.copyfile(self.archive, self.upload)
        if selected:
            self.activate()
        else:
            self.request("release-plan", operation_id=str(uuid.uuid4()), archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.tree = release.release_path(self.host, self.entry, self.target)
        self.manifest = c.read_json(self.tree / "manifest.json")
        self.peers = [artifacts.published_path(self.host, self.entry["name"], ref)
                      for ref in artifacts.references(c.ReleaseDeclaration.parse(self.manifest["deployment"]))]
        self.build_archive(version="20261116T000000Z-abcdef12", **{**opts, "artifact_kind": "none" if bundles else opts["artifact_kind"]})
        self.activate()
        self.current = self.version
        self.operation = str(uuid.uuid4())

    def plan(self, *, upload=True):
        return feature_plan.plan(self.host, self.project, self.profile, self.upload if upload else None,
            c.digest(self.upload) if upload else None, self.operation, target=self.target,
            expected_current=self.current, historical_review=True)

    def confirm_plan(self, plan):
        return self.request("rollback", target=self.target, expected_current=self.current,
                            operation_id=self.operation, plan_token=plan["plan_token"])

    def hide(self, path):
        mode = path.stat().st_mode & 0o777
        path.chmod(mode | 0o200)
        away = path.with_name(path.name + "-fixture")
        path.rename(away)
        away.chmod(mode)
        return away

    def test_all_surviving_peers_checked_before_first_write(self):
        self.pair(two=True)
        first, second = self.peers
        self.hide(self.tree)
        self.hide(first)
        member = second / "relay"
        original = member.read_bytes()
        before = self.host.running.copy()
        for damage in ("bytes", "writable"):
            with self.subTest(damage=damage):
                if damage == "bytes":
                    member.chmod(0o755)
                    member.write_bytes(b"corrupt")
                    member.chmod(0o555)
                else:
                    second.chmod(0o755)
                rename, chmod = os.rename, Path.chmod
                def checked_rename(src, dst):
                    self.assertNotIn(dst, (self.tree, first, second))
                    return rename(src, dst)
                def checked_chmod(path, *args, **kwargs):
                    self.assertFalse(path in (first, second) or path.is_relative_to(second))
                    return chmod(path, *args, **kwargs)
                with patch.object(os, "rename", side_effect=checked_rename), patch.object(Path, "chmod", checked_chmod), self.assertRaises(c.DeployError):
                    self.plan()
                self.assertFalse(first.exists())
                self.assertFalse(self.tree.exists())
                self.assertEqual(self.host.running, before)
                if damage == "bytes":
                    self.assertEqual(member.read_bytes(), b"corrupt")
                    member.chmod(0o755)
                    member.write_bytes(original)
                    member.chmod(0o555)
                else:
                    self.assertEqual(second.stat().st_mode & 0o777, 0o755)

    def test_extra_member_in_live_release_blocks_missing_leaf(self):
        self.pair()
        self.hide(self.peers[0])
        extra = self.tree / "public/unexpected"
        extra.write_bytes(b"unexplained")
        with self.assertRaises(c.DeployError):
            self.plan()
        self.assertFalse(self.peers[0].exists())
        self.assertEqual(extra.read_bytes(), b"unexplained")

    def test_matching_import_resumes_each_publication_boundary(self):
        self.pair(two=True)
        self.hide(self.tree)
        for path in self.peers:
            self.hide(path)
        rename = os.rename
        for target in (*self.peers, self.tree):
            def interrupt(source, destination):
                rename(source, destination)
                if destination == target:
                    raise KeyboardInterrupt
            with self.subTest(target=target.name), patch.object(os, "rename", side_effect=interrupt), self.assertRaises(KeyboardInterrupt):
                self.plan()
            self.assertTrue(target.is_dir())
            if target in self.peers:
                self.assertEqual(target.stat().st_mode & 0o777, 0o755)
                saved = target.with_suffix(".interrupted")
                target.rename(saved)
                shutil.copytree(saved, target)
                with self.assertRaises(c.DeployError) as replaced:
                    self.plan()
                self.assertEqual(replaced.exception.code, "artifact_ownership")
                self.assertEqual(target.stat().st_mode & 0o777, 0o755)
                target.rename(target.with_suffix(".replacement"))
                saved.rename(target)
        write = rollback_import.atomic_json
        def before_prepared(path, value, **kwargs):
            if path.name == "prepared-release.json":
                raise KeyboardInterrupt
            return write(path, value, **kwargs)
        with patch.object(rollback_import, "atomic_json", side_effect=before_prepared), self.assertRaises(KeyboardInterrupt):
            self.plan()
        plan = self.plan()
        self.upload.unlink()
        self.assertEqual(self.plan(upload=False), plan)
        self.assertTrue(self.confirm_plan(plan)["ok"])

    def test_import_only_package_and_abi_checks(self):
        self.pair(bundles=True)
        with patch.object(lifecycle, "require_import_packages", side_effect=AssertionError("import-only package check")), \
                patch.object(lifecycle, "artifact_abi", side_effect=AssertionError("import-only ABI check")):
            self.assertTrue(self.plan(upload=False)["restoring"])
        self.operation = str(uuid.uuid4())
        self.hide(self.tree)
        with patch.object(lifecycle.packages, "inspect", return_value={"missing": ["jq"]}), self.assertRaises(c.DeployError) as failure:
            self.plan()
        self.assertEqual(failure.exception.code, "capability_unavailable")
        with patch.object(lifecycle, "artifact_abi", return_value="incompatible"), self.assertRaises(c.DeployError) as failure:
            self.plan()
        self.assertEqual(failure.exception.code, "artifact_abi")
        self.assertFalse(self.tree.exists())

    def check_effects(self, source, selected):
        self.pair(selected=selected, secrets=True)
        self.request("stop", role="relay", copy=2)
        with patch.object(release.backup, "archive_keys"):
            self.request("config-set", secrets={"configuration": {"FOUNDRY_SERVICE_SECRET__RELAY_TOKEN": "rotated"}}, confirm=True)
        self.request("down", confirm=True)
        _, entry = self.host.require_identity(self.project, self.profile)
        secret = runtime_config.service_secret_snapshot(self.host, entry)
        inventory = lifecycle.load(self.host, entry)[2]
        enabled = set(wiring.services.enabled_units(self.host, inventory.units))
        if source == "upload":
            self.hide(self.tree)
        commands = len(self.host.commands)
        plan = self.plan(upload=source == "upload")
        self.assertEqual((plan["action"], plan["restoring"]), ("rollback", True))
        result = self.confirm_plan(plan)
        _, entry = self.host.require_identity(self.project, result["profile_update"])
        _, selection, restored, _ = lifecycle.load(self.host, entry)
        self.assertEqual(result["version"], self.target)
        self.assertEqual(len(restored.copies("relay")), 2)
        self.assertEqual(secret, runtime_config.service_secret_snapshot(self.host, entry))
        self.assertEqual(set(wiring.services.enabled_units(self.host, restored.units)), enabled)
        self.assertIn("relay", selection.maintenance_holds)
        self.assertNotIn(restored.units[restored.identity("relay", 2)], self.host.enabled)
        self.assertFalse(any("migrate" in args or "db:seed" in args for args in self.host.commands[commands:]))

    def test_both_sources_have_identical_rollback_effects(self):
        self.check_effects("upload", False)

    def test_retained_reviewed_only_rollback_effects(self):
        self.check_effects("retained", False)

    def test_imported_previously_selected_rollback_effects(self):
        self.check_effects("upload", True)

    def test_retained_previously_selected_rollback_effects(self):
        self.check_effects("retained", True)

    def test_stale_current_at_confirmation_keeps_pids(self):
        self.pair()
        self.hide(self.tree)
        plan = self.plan()
        pids = dict(self.host.running)
        with patch.object(release, "current_version", return_value=self.target), self.assertRaises(c.DeployError) as refused:
            self.confirm_plan(plan)
        self.assertEqual(refused.exception.code, "stale_current")
        self.assertEqual(self.host.running, pids)
        self.assertFalse((operations.directory(self.host, self.operation) / "owner.json").exists())

    def test_first_deploy_still_seeds(self):
        self.bootstrap()
        self.activate()
        self.assertEqual(sum("db:seed" in args for args in self.host.commands), 1)

    def test_repack_preserves_original_declaration_and_recovery_placement(self):
        registry, entry = recovery.FeatureRecoveryTests.target(self, public=True, copies=2)
        with self.host.lock("host"):
            recovery.FeatureRecoveryTests.prepare(self, registry, entry)
            lifecycle.activate_recovery(self.host, registry, entry, self.journal)
        self.entry = entry
        self.target = self.version
        self.upload = self.archive.with_suffix(".repack")
        data = bytearray(self.archive.read_bytes())
        data[4] ^= 1
        self.upload.write_bytes(data)
        index = release.declaration_index(self.host, entry, {"version": self.target})
        original = index.read_bytes()
        self.current = self.target
        self.operation = str(uuid.uuid4())
        manifest = c.read_json(release.release_path(self.host, entry, self.target) / "manifest.json")
        ref, = artifacts.references(c.ReleaseDeclaration.parse(manifest["deployment"]))
        self.hide(artifacts.published_path(self.host, entry["name"], ref))
        plan = self.plan()
        launch = c.read_json(operations.directory(self.host, self.operation) / "release-plan.json")["launch"]
        self.assertEqual(launch["profile"], self.journal["intent"]["effective_profile"])
        self.assertEqual(index.read_bytes(), original)
        self.assertEqual(plan["archive_sha256"], self.journal["intent"]["archive_sha256"])
        self.assertNotEqual(plan["archive_sha256"], c.digest(self.upload))

    def select_schema_one(self):
        legacy = "20261111T000000Z-abcdef12"
        topology = parse_topology({"schema": 1, "roles": [{"name": "http"}]})
        manifest = {**self.manifest, "schema": 1, "version": legacy, "topology_sha256": topology.sha256}
        del manifest["deployment"]
        manifest["files"] = {name.replace(self.target, legacy): sha for name, sha in manifest["files"].items()
                             if not name.startswith("deploy/")}
        path = release.release_path(self.host, self.entry, legacy)
        for name in manifest["files"]:
            self.host.owned_write(path / name, (self.tree / name.replace(legacy, self.target)).read_bytes(),
                                  mode=0o755 if name == "artisan" else 0o644)
        self.host.owned_write(path / "manifest.json", json.dumps(manifest))
        release.persist_declaration(self.host, self.entry, manifest, topology.projection(), release.legacy_profile(self.profile))
        args = dict(operation_id=str(uuid.uuid4()), target=legacy, expected_current=self.current)
        reviewed = self.request("release-plan", **args)
        self.profile = self.request("rollback", **args, plan_token=reviewed["plan_token"])["profile_update"]
        self.registry, self.entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(self.entry["topology"]["schema"], 1)
        self.current = legacy

    def test_sticky_feature_imports_schema2_with_feature_only_member(self):
        self.pair()
        self.select_schema_one()
        self.hide(self.tree)
        self.assertTrue(self.confirm_plan(self.plan())["ok"])
        self.assertTrue((self.tree / "deploy/artifacts/relay.bin").is_file())

    def test_each_pass_consumes_the_verified_transport_bytes(self):
        self.pair()
        self.hide(self.tree)
        original = self.upload.read_bytes()
        repack = bytearray(original)
        repack[4] ^= 1
        opened = release.tarfile.open
        streams = []
        def replace_source(*args, **kwargs):
            self.upload.write_bytes(repack)
            stream = kwargs.get("fileobj")
            self.assertIsNotNone(stream)
            self.assertEqual(stream.read(), original)
            stream.seek(0)
            streams.append(stream)
            return opened(*args, **kwargs)
        with patch.object(release.tarfile, "open", side_effect=replace_source):
            plan = self.plan()
        self.assertEqual(len(streams), 2)
        self.assertIs(streams[0], streams[1])
        self.assertTrue(self.confirm_plan(plan)["ok"])

    def test_modified_staged_manifest_refuses_before_publication(self):
        self.pair(two=True)
        self.hide(self.tree)
        self.hide(self.peers[0])
        verify = artifacts.verify_release_tree
        def change_manifest(declaration, staging, *args, **kwargs):
            prepared = verify(declaration, staging, *args, **kwargs)
            c.atomic_json(staging / "manifest.json", {**self.manifest, "commit": "12345678"})
            return prepared
        with patch.object(artifacts, "verify_release_tree", side_effect=change_manifest), self.assertRaises(c.DeployError) as error:
            self.plan()
        self.assertEqual(error.exception.code, "release_identity")
        self.assertFalse(self.tree.exists())
        self.assertFalse(self.peers[0].exists())

    def test_restoring_with_pending_migrations_refuses_without_forward_commands(self):
        self.pair()
        self.hide(self.tree)
        commands = self.host.commands
        first = len(commands)
        running = dict(self.host.running)
        run = self.host.run
        def pending(args, **kwargs):
            result = run(args, **kwargs)
            if "migrate:status" in args:
                result.stdout = json.dumps({"targets": [{"schema": "public", "problems": [], "migrations": [{"state": "pending"}]}]})
            return result
        with patch.object(self.host, "run", side_effect=pending), self.assertRaises(c.DeployError) as refused:
            self.plan()
        self.assertEqual(refused.exception.code, "rollback_schema")
        self.assertTrue(any("migrate:status" in args for args in commands[first:]))
        self.assertFalse(any("migrate" in args or "db:seed" in args for args in commands[first:]))
        self.assertEqual(self.host.running, running)
        self.assertEqual(release.current_version(self.host, self.entry), self.current)


    def test_retained_schema_one_review_never_consults_publication_evidence(self):
        import release_publication
        self.pair()
        with patch.object(release_publication, "_existing", side_effect=OSError("unavailable")) as lookup:
            self.select_schema_one()
        lookup.assert_not_called()

    def test_rollback_rechecks_mode_before_peer_publication(self):
        self.pair()
        self.hide(self.peers[0])
        before = dict(self.host.running)
        original = artifacts.verify_release_tree
        def damage(*args, **kwargs):
            result = original(*args, **kwargs)
            (self.tree / "artisan").chmod(0o644)
            return result
        with patch.object(artifacts, "verify_release_tree", side_effect=damage), self.assertRaises(c.DeployError) as error:
            self.plan()
        self.assertEqual(error.exception.code, "release_conflict")
        self.assertFalse(self.peers[0].exists())
        self.assertEqual(before, self.host.running)

    def test_pinned_rollback_checks_effective_service_access_before_withdrawal(self):
        self.pair()
        plan = self.plan(upload=False)
        run = self.host.run
        checks = []
        before = dict(self.host.running)
        def deny_pinned(args, **kwargs):
            result = run(args, **kwargs)
            if release.ROLLBACK_ACCESS_PROBE in args and args[-1] == str(self.tree):
                checks.append(args)
                if len(checks) == 2:
                    result.returncode = 1
            return result
        with patch.object(self.host, "run", side_effect=deny_pinned), self.assertRaises(c.DeployError) as error:
            self.confirm_plan(plan)
        self.assertEqual(error.exception.code, "release_conflict")
        self.assertEqual(len(checks), 2)
        self.assertEqual(self.host.running, before)
        self.assertEqual(release.current_version(self.host, self.entry), self.current)

    def test_staged_access_and_destination_traversal_precede_every_publication(self):
        self.pair(two=True)
        self.hide(self.tree)
        for peer in self.peers:
            self.hide(peer)
        before = dict(self.host.running)
        run = self.host.run
        for tree, denied in (("release", "artisan"), ("release", str(self.tree.parent)),
                             ("second", "relay"), ("second", str(self.peers[1].parent))):
            def refuse(args, **kwargs):
                result = run(args, **kwargs)
                if release.ROLLBACK_ACCESS_PROBE in args and kwargs["cwd"] and kwargs["cwd"].name == tree:
                    self.assertEqual(args[-1], ".")
                    if denied in dict(json.loads(kwargs["input"])):
                        self.assertFalse(any(p.exists() for p in (self.tree, *self.peers)))
                        result.returncode = 1
                return result
            with self.subTest(denied=denied), patch.object(self.host, "run", side_effect=refuse), self.assertRaises(c.DeployError) as error:
                self.plan()
            self.assertEqual(error.exception.code, "release_conflict")
            self.assertFalse(any(p.exists() for p in (self.tree, *self.peers)))
            self.assertEqual(self.host.running, before)

    def test_historical_tree_fsync_precedes_release_rename_and_parent_sync(self):
        self.pair()
        self.hide(self.tree)
        events = []
        sync, rename = os.fsync, os.rename
        def identity(info):
            return info.st_dev, info.st_ino
        def observe_sync(fd):
            sync(fd)
            events.append(identity(os.fstat(fd)))
        def observe_rename(source, destination):
            rename(source, destination)
            if destination == self.tree:
                events.append("release rename")
        with patch.object(os, "fsync", side_effect=observe_sync), patch.object(os, "rename", side_effect=observe_rename):
            self.plan()
        cut = events.index("release rename")
        before = events[:cut]
        for path in [self.tree, *self.tree.rglob("*")]:
            self.assertIn(identity(path.stat()), before, path)
            if path != self.tree:
                self.assertLess(before.index(identity(path.stat())), max(i for i, v in enumerate(before)
                                if v == identity(path.parent.stat())), path)
        self.assertIn(identity(self.tree.parent.stat()), events[cut + 1:])
