"""Re-import before the ordinary reviewed rollback, across actual publisher crash boundaries."""
import json
import os
import pwd
from pathlib import Path
import shutil
import subprocess
import sys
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


class RestoreFixture(wiring.FeatureWiringFixture):
    def setUp(self):
        super().setUp()
        # The real manager runs as root. Some unprivileged filesystems require
        # directory write access to change ".." during a cross-parent rename.
        if sys.platform == "darwin" and os.geteuid() != 0:
            manager = pwd.getpwuid(os.geteuid()).pw_name
            prepare = artifacts.prepare_payload
            def prepare_as_manager(*args, **kwargs):
                item = prepare(*args, **kwargs)
                # Give only the fixture manager the right to move a sealed tree.
                # Its Unix mode remains 0555 through fsync and the real rename.
                subprocess.run(["chmod", "+a", f"user:{manager} allow add_subdirectory", item.tree], check=True)
                return item
            self.enterContext(patch.object(artifacts, "prepare_payload", prepare_as_manager))
            return
        rename = os.rename
        def manager_rename(source, destination, *args, **kwargs):
            try:
                return rename(source, destination, *args, **kwargs)
            except PermissionError:
                if not (isinstance(source, Path) and source.parent.name == "artifacts"
                        and source.is_relative_to(self.host.paths.root) and source.stat().st_mode & 0o777 == 0o555):
                    raise
                sibling = destination.with_name(".fixture-" + str(uuid.uuid4()))
                source.chmod(0o755)
                rename(source, sibling)
                sibling.chmod(0o555)
                rename(sibling, destination)
        self.enterContext(patch.object(os, "rename", manager_rename))


class RollbackImportTests(RestoreFixture):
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

    def restore(self, operation=None):
        return self.request("restore", operation_id=operation or str(uuid.uuid4()), target=self.target,
                            expected_current=self.current, archive=str(self.upload), archive_sha256=c.digest(self.upload))

    def plan(self, *, upload=True):
        if upload:
            self.restore()
        return self.request("release-plan", operation_id=self.operation, target=self.target, expected_current=self.current)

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

    def test_restore_interrupted_before_and_after_final_leaf_publication(self):
        self.pair(two=True)
        self.hide(self.tree)
        for peer in self.peers:
            self.hide(peer)
        first, last = self.peers
        rename, fsync = os.rename, os.fsync
        synced = set()
        def record_sync(fd):
            fsync(fd)
            info = os.fstat(fd)
            synced.add((info.st_dev, info.st_ino, info.st_mode))
        for after in (False, True):
            inode = first.stat().st_ino if after else None
            def interrupt(source, destination):
                if destination == last:
                    self.assertEqual(source.stat().st_mode & 0o777, 0o555)
                    for member in (source, *source.rglob("*")):
                        info = member.stat()
                        self.assertIn((info.st_dev, info.st_ino, info.st_mode), synced)
                    if after:
                        rename(source, destination)
                    raise KeyboardInterrupt
                rename(source, destination)
            synced.clear()
            with patch.object(os, "fsync", side_effect=record_sync), patch.object(os, "rename", side_effect=interrupt), \
                    self.assertRaises(KeyboardInterrupt):
                self.restore()
            self.assertEqual(first.stat().st_mode & 0o777, 0o555)
            self.assertEqual(last.exists(), after)
            self.assertFalse(self.tree.exists())
            if after:
                self.assertEqual(first.stat().st_ino, inode)
                self.assertEqual(last.stat().st_mode & 0o777, 0o555)
            else:
                repack = bytearray(self.upload.read_bytes())
                repack[4] ^= 1  # New transport digest, same authenticated tar members.
                self.upload.write_bytes(repack)
        original = [p.stat().st_ino for p in self.peers]
        self.assertEqual(self.restore(), {"ok": True})
        self.assertEqual(original, [p.stat().st_ino for p in self.peers])
        self.assertTrue(self.tree.is_dir())

    def test_restore_without_rollback_creates_only_publication_and_ordinary_review_residue(self):
        self.pair()
        self.hide(self.tree)
        state = self.host.load_state(self.entry)
        before = self.host.read_registry(), dict(self.host.running)
        first = len(self.host.commands)
        with patch.object(lifecycle, "save_launch", side_effect=AssertionError("reserved endpoints")), \
                patch.object(lifecycle, "resolve", side_effect=AssertionError("allocated launch")), \
                patch.object(runtime_config, "stage_review_intents", side_effect=AssertionError("staged secrets")):
            self.assertEqual(self.restore(self.operation), {"ok": True})
        self.assertEqual(self.host.load_state(self.entry), state)
        self.assertEqual((self.host.read_registry(), self.host.running), before)
        self.assertFalse(any("migrate:status" in cmd or "config:check" in cmd for cmd in self.host.commands[first:]))
        self.assertTrue(self.tree.is_dir())
        self.assertEqual(release.current_version(self.host, self.entry), self.current)
        self.assertEqual(list(operations.directory(self.host, self.operation).iterdir()), [])
        store = admission.AdmissionStore(self.host, self.profile["instance_id"])
        self.assertIn(self.operation, store.history(self.entry).review_trails)

    def test_renamed_leaf_with_retained_release_finishes_parent_sync_on_retry(self):
        self.pair()
        leaf, = self.peers
        self.hide(leaf)
        rename, fsync = os.rename, os.fsync
        def interrupt(source, destination):
            rename(source, destination)
            if destination == leaf:
                raise KeyboardInterrupt
        with patch.object(os, "rename", side_effect=interrupt), self.assertRaises(KeyboardInterrupt):
            self.restore()
        self.assertTrue(self.tree.is_dir())
        self.assertEqual(leaf.stat().st_mode & 0o777, 0o555)
        inode = leaf.stat().st_ino
        parent = leaf.parent.stat()
        synced = []
        def record_sync(fd):
            fsync(fd)
            if os.path.samestat(parent, os.fstat(fd)):
                synced.append(fd)
        with patch.object(os, "fsync", side_effect=record_sync), \
                patch.object(release, "historical_upload", side_effect=AssertionError("reopened upload")):
            self.assertEqual(self.restore(), {"ok": True})
            self.assertTrue(synced)
            synced.clear()
            plan = self.plan(upload=False)
            self.assertFalse(synced)
            self.assertTrue(self.confirm_plan(plan)["ok"])
        self.assertEqual(leaf.stat().st_ino, inode)

    def test_only_missing_leaf_requires_staging_on_its_publication_mount(self):
        self.pair()
        leaf, = self.peers
        inode = leaf.stat().st_ino
        self.hide(self.tree)
        mount = rollback_import._mount
        with patch.object(rollback_import, "_mount", side_effect=lambda p: -1 if p == leaf.parent else mount(p)), \
                patch.object(artifacts, "verify_tree", wraps=artifacts.verify_tree) as verify:
            self.assertEqual(self.restore(), {"ok": True})
            self.assertTrue(any(call.args[0] == leaf for call in verify.call_args_list))
            self.assertEqual(leaf.stat().st_ino, inode)
            self.hide(leaf)
            with self.assertRaises(c.DeployError) as refused:
                self.restore()
            self.assertEqual(refused.exception.code, "artifact_filesystem")
            self.assertFalse(leaf.exists())

    def test_retry_syncs_recreated_ancestors_before_publishing_leaf(self):
        self.pair()
        leaf, = self.peers
        base = self.host.paths.opt(self.entry["name"]) / "artifacts"
        self.hide(base)
        fsync, rename = os.fsync, os.rename
        def interrupt(fd):
            if leaf.parent.is_dir() and os.path.samestat(os.fstat(fd), leaf.parent.parent.stat()):
                raise KeyboardInterrupt
            fsync(fd)
        with patch.object(os, "fsync", side_effect=interrupt), self.assertRaises(KeyboardInterrupt):
            self.restore()
        self.assertTrue(leaf.parent.is_dir())
        self.assertFalse(leaf.exists())

        # All these names are already visible on retry, including the artifacts root.
        containers = [p.parent.stat() for p in leaf.parents if p.is_relative_to(base)]
        synced = []
        def record_sync(fd):
            fsync(fd)
            synced.append(os.fstat(fd))
        def publish(source, destination):
            if destination == leaf:
                for directory in containers:
                    self.assertTrue(any(os.path.samestat(directory, seen) for seen in synced))
            return rename(source, destination)
        with patch.object(os, "fsync", side_effect=record_sync), patch.object(os, "rename", side_effect=publish):
            self.assertEqual(self.restore(), {"ok": True})
        self.assertEqual(leaf.stat().st_mode & 0o777, 0o555)

    def test_restore_reobserves_an_already_restored_release_before_using_upload(self):
        self.pair()
        self.hide(self.tree)
        self.assertTrue(self.restore()["ok"])
        with patch.object(release, "historical_upload", side_effect=AssertionError("unnecessary transfer")):
            self.assertEqual(self.restore(self.operation), {"ok": True})
        self.assertFalse(operations.directory(self.host, self.operation).exists())
        self.assertEqual(release.current_version(self.host, self.entry), self.current)

    def test_interrupted_extraction_has_an_attributable_review_and_no_premature_proof(self):
        self.pair()
        self.hide(self.tree)
        unpack = release.unpack_archive
        def interrupt(host, archive, destination, *args, **kwargs):
            if destination is not None:
                store = admission.AdmissionStore(host, self.profile["instance_id"])
                self.assertIn(self.operation, store.history(self.entry).review_trails)
                raise KeyboardInterrupt
            return unpack(host, archive, destination, *args, **kwargs)
        with patch.object(release, "unpack_archive", side_effect=interrupt), self.assertRaises(KeyboardInterrupt):
            self.restore(self.operation)
        self.assertFalse((operations.directory(self.host, self.operation) / "prepared-release.json").exists())
        self.assertTrue(self.restore()["ok"])

    def test_already_restored_requires_exact_release_and_historical_pins(self):
        self.pair()
        extra = self.tree / "public/unexpected"
        store = admission.AdmissionStore(self.host, self.profile["instance_id"])
        with patch.object(release, "historical_upload", side_effect=AssertionError("reopened upload")):
            extra.write_bytes(b"unexpected")
            with self.assertRaises(c.DeployError) as refused:
                self.restore()
            self.assertEqual(refused.exception.code, "artifact_inventory")
            extra.unlink()
            c.atomic_json(store.durable / "artifact-history.json", [], mode=0o600)
            with self.assertRaises(c.DeployError) as refused:
                self.restore()
            self.assertEqual(refused.exception.code, "artifact_version")

    def test_interruption_before_trail_creation_leaves_only_empty_ordinary_staging(self):
        self.pair()
        self.hide(self.tree)
        trail = operations.directory(self.host, self.operation)
        stage = operations.staging(self.host, self.entry, self.operation)
        mkdir = admission.protected_directory
        def interrupt(host, path, mode=0o755):
            if path == trail:
                raise KeyboardInterrupt
            return mkdir(host, path, mode)
        with patch.object(admission, "protected_directory", side_effect=interrupt), self.assertRaises(KeyboardInterrupt):
            self.restore(self.operation)
        self.assertFalse(trail.exists())
        self.assertEqual(list(stage.iterdir()), [])
        self.assertFalse(self.tree.exists())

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
        self.assertEqual(refused.exception.code, "stale_plan")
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
            registry = self.host.read_registry()
            entry = registry["instances"][self.profile["instance_id"]]
            entry["provisioning"]["state"] = "ready"
            self.host.write_registry(registry)
        self.profile = entry["profile"]
        self.entry = entry
        self.target = self.version
        self.upload = self.archive.with_suffix(".repack")
        data = bytearray(self.archive.read_bytes())
        data[4] ^= 1
        self.upload.write_bytes(data)
        index = release.declaration_index(self.host, entry, {"version": self.target})
        original = index.read_bytes()
        pins = admission.AdmissionStore(self.host, self.profile["instance_id"]).durable / "artifact-history.json"
        pinned = pins.read_bytes()
        self.current = self.target
        self.operation = str(uuid.uuid4())
        manifest = c.read_json(release.release_path(self.host, entry, self.target) / "manifest.json")
        ref, = artifacts.references(c.ReleaseDeclaration.parse(manifest["deployment"]))
        self.hide(artifacts.published_path(self.host, entry["name"], ref))
        plan = self.plan()
        launch = c.read_json(operations.directory(self.host, self.operation) / "release-plan.json")["launch"]
        self.assertEqual(launch["profile"], self.journal["intent"]["effective_profile"])
        self.assertEqual(index.read_bytes(), original)
        self.assertEqual(pins.read_bytes(), pinned)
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

    def check_retained_case(self, damage):
        # why: review, token and confirmation outcomes recorded on the dd8db7bc manager and wiring host.
        expected = {
            "artisan": ("rollback", True, "service_executable"),
            "release": ("rollback", True, "ok"),
            "leaf": ("rollback_artifacts_required", False, None),
            "opt": ("rollback", True, "ok"),
            "extra": ("rollback", True, "ok"),
        }
        self.pair()
        if damage == "extra":
            (self.tree / "unexpected").touch()
        else:
            path, mode = {"artisan": (self.tree / "artisan", 0o644), "release": (self.tree, 0o700),
                          "leaf": (self.peers[0], 0o700), "opt": (self.host.paths.p("/opt"), 0o750)}[damage]
            path.chmod(mode)
        with patch.object(release, "digest", wraps=release.digest) as checksums, \
                patch.object(artifacts, "digest", wraps=artifacts.digest) as inventory_checksums, \
                patch.object(rollback_import, "verify_payload", side_effect=AssertionError("archive verification on retained review")):
            try:
                plan = self.plan(upload=False)
            except c.DeployError as error:
                result = error.code, False, None
            else:
                hashes = checksums.call_args_list + inventory_checksums.call_args_list
                self.assertEqual(sum(call.args == (self.tree / "artisan",) for call in hashes), 1)
                try:
                    self.assertTrue(self.confirm_plan(plan)["ok"])
                    confirmation = "ok"
                except c.DeployError as error:
                    confirmation = error.code
                result = plan["action"], bool(plan["plan_token"]), confirmation
        self.assertEqual(result, expected[damage])

    def test_retained_artisan_0644(self):
        self.check_retained_case("artisan")

    def test_retained_release_root_0700(self):
        self.check_retained_case("release")

    def test_retained_leaf_0700(self):
        self.check_retained_case("leaf")

    def test_retained_opt_0750(self):
        self.check_retained_case("opt")

    def test_retained_undeclared_member(self):
        self.check_retained_case("extra")

    def test_staged_and_destination_modes_checked_before_first_publication(self):
        self.pair(two=True)
        self.hide(self.tree)
        for peer in self.peers:
            self.hide(peer)
        before = dict(self.host.running)
        prepare = artifacts.verify_release_tree
        for member, code in (("artisan", "release_conflict"), ("releases", "release_conflict"),
                             ("relay", "artifact_inventory"), ("leaf-parent", "artifact_ownership")):
            changed = []
            def damage(declaration, root, *args, **kwargs):
                prepared = prepare(declaration, root, *args, **kwargs)
                path = {"artisan": root / "artisan", "releases": self.tree.parent,
                        "relay": prepared[-1].tree / "relay", "leaf-parent": self.peers[-1].parent}[member]
                changed.append((path, path.stat().st_mode & 0o777))
                path.chmod(0o700 if path.is_dir() else 0o444)
                return prepared
            with self.subTest(member=member):
                try:
                    with patch.object(artifacts, "verify_release_tree", side_effect=damage), self.assertRaises(c.DeployError) as error:
                        self.restore()
                    self.assertEqual(error.exception.code, code)
                    self.assertFalse(any(p.exists() for p in (self.tree, *self.peers)))
                    self.assertEqual(self.host.running, before)
                finally:
                    for path, mode in changed:
                        path.chmod(mode)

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
