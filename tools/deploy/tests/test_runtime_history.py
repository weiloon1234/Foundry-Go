import json
import os
from contextlib import contextmanager
from pathlib import Path
from unittest.mock import patch
import uuid

from test_feature_wiring import FeatureWiringFixture
from runtime_history_fixture import seed_launches
import admission
import contracts as c
import feature_lifecycle as lifecycle
import feature_plan
import listeners
import operations
import runtime_config


class RuntimeHistoryTests(FeatureWiringFixture):
    def bootstrap(self, artifact_kind="executable"):
        self.build_archive(artifact_kind=artifact_kind, independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        return self.host.require_identity(self.project, self.profile)[1]

    def review(self):
        return self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                            operation_id=str(uuid.uuid4()))

    def reviewed_roots(self, kind):
        entry = self.bootstrap(kind)
        review = self.review()
        _, launch = lifecycle.load_resolution(self.host, entry, review["candidate_resolution"])
        roots = feature_plan.retained_release(self.host, entry, self.version)[3]
        self.assertEqual(launch["artifact_roots"], roots)
        return entry, roots

    def test_rollback_derives_executable_roots_and_refuses_a_missing_tree(self):
        entry, roots = self.reviewed_roots("executable")
        tree = self.host.paths.p(roots["relay"][0])
        # A published tree is sealed read-only; some platforms refuse to rename a directory that is not writable.
        os.chmod(tree.parent, 0o755)
        os.chmod(tree, 0o755)
        tree.rename(tree.with_name("missing-tree"))
        with self.assertRaises(c.DeployError) as error:
            feature_plan.retained_release(self.host, entry, self.version)
        self.assertEqual("rollback_artifacts_required", error.exception.code)
        self.assertIn("Upload the original release archive", error.exception.detail)

    def test_rollback_derives_release_carried_bundle_roots_and_rechecks_members(self):
        entry, roots = self.reviewed_roots("bundle")
        tree = self.host.paths.p(roots["relay"][0])
        member = tree / "plugin/data.dat"
        member.chmod(0o644)
        member.write_bytes(b"altered")
        member.chmod(0o444)
        with self.assertRaises(c.DeployError) as error:
            feature_plan.retained_release(self.host, entry, self.version)
        self.assertEqual("rollback_artifacts_required", error.exception.code)
        self.assertIn("restore the verified published tree", error.exception.detail)

    def test_rollback_member_read_failure_reports_inspection(self):
        entry, _ = self.reviewed_roots("bundle")
        with patch.object(feature_plan.artifacts, "digest", side_effect=OSError("member read failed")):
            with self.assertRaises(c.DeployError) as error:
                feature_plan.retained_release(self.host, entry, self.version)
        self.assertEqual("rollback_artifacts_required", error.exception.code)
        self.assertIn("cannot be inspected", error.exception.detail)

    def test_reusing_a_retired_review_uuid_cannot_confirm_the_old_review(self):
        self.deploy()
        prior = self.review()
        with patch.object(admission, "ATTEMPT_HISTORY", 0):
            self.compact()
        op = prior["operation_id"]
        self.assertFalse(operations.directory(self.host, op).exists())
        review = self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=op)
        self.assertNotEqual(prior["candidate_resolution"], review["candidate_resolution"])
        self.assertNotEqual(prior["plan_token"], review["plan_token"])
        with self.assertRaises(c.DeployError) as error:
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                         operation_id=op, plan_token=prior["plan_token"])
        self.assertEqual("stale_plan", error.exception.code)

    def test_rollback_derives_executable_tarball_roots(self):
        self.assertEqual({"relay"}, self.reviewed_roots("tar-executable")[1].keys())

    def test_rollback_without_artifacts_has_empty_roots(self):
        self.assertEqual({}, self.reviewed_roots("none")[1])

    def deploy(self):
        self.bootstrap()
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.entry = self.host.require_identity(self.project, self.profile)[1]
        self.store, self.selection, self.inventory, _ = lifecycle.load(self.host, self.entry)
        self.config = self.host.paths.instance_config(self.entry["name"])
        self.opt = self.host.paths.opt(self.entry["name"])

    def compact(self, entry=None, **kwargs):
        with self.host.lock("host"):
            lifecycle.compact_history(self.host, entry or self.entry, (), **kwargs)

    def test_maximum_physical_inventory_rolls_back_in_one_request_then_converges(self):
        self.deploy()
        # This target was reviewed but never selected. Its only saved launch can be removed.
        current = self.version
        self.build_archive(independent=True, version="20261115T000000Z-abcdef12")
        prior = self.review()
        target_id = prior["candidate_resolution"]
        admission.remove_tree(operations.directory(self.host, prior["operation_id"]))
        (self.config / "service-secret-intents" / (prior["private_intent_id"] + ".json")).unlink()
        with patch.object(admission, "MAX_RUNTIME_RESOLUTIONS", 257):  # pre-upgrade physical inventory
            seeded = set(seed_launches(self.host, self.entry, 255))
        self.assertEqual(257, len(self.store.runtime_resolutions(self.entry).launches))
        with self.assertRaises(c.DeployError) as error:
            self.store.require_launch_slot(self.entry)
        self.assertEqual(257, len(listeners._feature_history(self.host)[1]))
        self.assertEqual("network_inventory", error.exception.code)
        for text in ("257 runtime resolutions", "bound 256", "selected", "site"):
            self.assertIn(text, error.exception.detail)
        counts = []
        original = feature_plan.retained_release
        def derive(host, entry, target, *, fresh_review=False):
            launches = self.store.runtime_resolutions(entry).launches
            counts.append(len(launches))
            self.assertNotIn(target_id, launches)
            return original(host, entry, target, fresh_review=fresh_review)
        with patch.object(feature_plan, "retained_release", derive):
            rollback = self.request("release-plan", target=self.version, expected_current=current, operation_id=str(uuid.uuid4()))
        self.assertTrue(rollback["ok"])
        self.assertEqual([225], counts)
        expected = {self.inventory.resolution.id, rollback["candidate_resolution"]}
        launches = self.store.runtime_resolutions(self.entry).launches
        # One public request drains a batch from the over-bound host; the rest is the same compaction called directly.
        before = len(launches)
        self.assertTrue(self.request("restart", operation_id=str(uuid.uuid4()))["ok"])
        launches = self.store.runtime_resolutions(self.entry).launches
        removed = before - len(launches)
        self.assertGreater(removed, 0)
        self.assertLessEqual(removed, admission.MAX_REMOVALS_PER_PASS)
        self.entry = self.host.require_identity(self.project, self.profile)[1]
        # The restart has recorded the release again. The record that it replaced stays with it.
        expected.add(self.entry["deployment_selection"]["selected_resolution_id"])
        self.assertEqual(3, len(expected))
        while launches.keys() != expected:
            before = len(launches)
            self.compact()
            launches = self.store.runtime_resolutions(self.entry).launches
            removed = before - len(launches)
            self.assertGreater(removed, 0)
            self.assertLessEqual(removed, admission.MAX_REMOVALS_PER_PASS)
        self.assertTrue(seeded.isdisjoint(launches))

    def test_exact_site_renderer_prefers_kept_launch_else_newest_with_id_tiebreak(self):
        self.deploy()
        ids = seed_launches(self.host, self.entry, 8)
        selected = self.inventory.resolution.id
        self.assertEqual({selected}, self.store.resolutions(self.entry, ()).kept)
        # Change only the HTTP endpoint in a group of unselected candidate launches.
        for identifier in ids:
            path = self.opt / "runtime" / identifier / "launch.json"
            launch = c.read_json(path)
            endpoint = next(e for e in launch["resolution"]["endpoints"] if e["role"] == "http")
            endpoint["port"] = 65000
            c.atomic_json(path, launch)
            os.utime(path, (50, 50))
        oldest = max(ids)
        path = self.opt / "runtime" / oldest / "launch.json"
        os.utime(path, (49, 49))
        candidate = listeners._feature_inventory(self.host, self.entry, ids[0])
        projection = listeners._feature_projection(self.entry, candidate.topology, candidate.profile, candidate.resolution.endpoints)
        listeners.feature_site(self.host, self.entry).write_text(projection["http"])
        extra = max(set(ids) - {oldest})
        self.assertEqual({selected, extra}, self.store.resolutions(self.entry, ()).kept)
        self.assertEqual({selected, oldest}, self.store.resolutions(self.entry, {oldest}).kept)

    def test_named_restarts_with_the_same_open_site_need_no_extra_renderer(self):
        self.deploy()
        site = listeners.feature_site(self.host, self.entry).read_text()
        seen = {self.inventory.resolution.id}
        for _ in range(3):
            self.request("restart", role="relay", operation_id=str(uuid.uuid4()))
            self.entry = self.host.require_identity(self.project, self.profile)[1]
            _, selection, inventory, _ = lifecycle.load(self.host, self.entry)
            seen.add(inventory.resolution.id)
            self.assertTrue(listeners.renders_site(self.entry, inventory, site))
        self.assertEqual(4, len(seen))
        records = self.store.resolutions(self.entry, ())
        self.assertEqual({selection.selected_resolution_id, selection.previous_resolution_id, self.inventory.resolution.id},
                         records.kept)

    def test_configuration_intent_is_reserved_before_host_unlock(self):
        self.deploy()
        original_lock = self.host.lock
        staged = []
        stages = runtime_config.stage_configuration_revision
        submitted = []
        def stage(*args, **kwargs):
            identifier = stages(*args, **kwargs)
            staged.append(identifier)
            return identifier
        @contextmanager
        def lock(name, *args, **kwargs):
            with original_lock(name, *args, **kwargs):
                yield
                if name == "host" and staged and not submitted:
                    owners = self.store.cleanup_records()
                    operation, = [op for op, value in owners.items() if value["status"] == "reserved"]
                    request = c.read_json(operations.directory(self.host, operation) / "request.json")
                    self.assertEqual(staged, [request["configuration_intent"]])
                    submitted.append(operation)
                    # What a competing request sees at the first possible handoff.
                    lifecycle.compact_history(self.host, self.entry, {str(uuid.uuid4())})
                    self.assertTrue((self.config / "configuration-intents" / (staged[0] + ".json")).is_file())
                    self.assertTrue((self.config / ("revision-" + staged[0] + ".env")).is_file())
        import release
        with patch.object(self.host, "lock", lock), patch.object(runtime_config, "stage_configuration_revision", stage), \
                patch.object(release.backup, "archive_keys"):
            self.request("config-set", secrets={"configuration": {"APP__TEST__TOKEN": "new-name"}}, confirm=True)
        self.assertEqual(1, len(submitted))

    def test_each_reference_keeps_only_its_own_intent_or_resolution(self):
        self.deploy()
        ids = seed_launches(self.host, self.entry, 11)
        (previous, current_origin, previous_origin, pinned, old, candidate, plan, recovery,
         recovered_from, foreign, unused) = ids
        selected = self.inventory.resolution.id
        selection = c.record_document(self.selection)
        selection["previous_resolution_id"] = previous
        c.atomic_json(self.store.durable / "selection.json", selection)
        for identifier, origin in ((selected, current_origin), (previous, previous_origin)):
            c.atomic_json(self.store.durable / "retained" / (identifier + ".json"),
                          {"deployment_sha256": self.inventory.resolution.deployment_sha256,
                           "roles": {"http": {"resolution_id": origin}}})
        # A live pin for a unit that has disappeared from the placement.
        unit = c.UnitIdentity(self.inventory.profile.instance_id, "retired", 1)
        pin_id = "1" * 32
        pin = c.HelperInvocation(admission.boot_id(self.host), unit, self.host.proc(8051, pin_id),
                                 "a" * 64, "b" * 64, pinned, 1, None)
        c.atomic_json(self.host.paths.p(admission.RUNTIME_PINS) / unit.instance_id / unit.record_key /
                          (pin_id + ".json"), {"helper": c.record_document(pin)})
        pinned_op, review_op, restore_op, foreign_op = (str(uuid.uuid4()) for _ in range(4))
        in_flight, by_request, by_plan, private, garbage = (str(uuid.uuid4()) for _ in range(5))
        def write(op, name, value):
            c.atomic_json(operations.directory(self.host, op) / (name + ".json"), value)
        self.store.cleanup_status(pinned_op, "0" * 32, "reserved")
        write(pinned_op, "request", {"profile": self.profile, "configuration_intent": by_request})
        write(pinned_op, "transition", {"transition": {"old_resolution_id": old, "candidate_resolution_id": candidate}})
        write(review_op, "release-plan", {"public": {"private_intent_id": private, "configuration_intent_id": by_plan,
                                                    "candidate_resolution": plan}, "launch": {"profile": self.profile}})
        write(review_op, "recovery", {"resolution_id": recovery})
        write(restore_op, "recovery", {"resolution_id": recovered_from})
        # A review still names an absent launch. It needs its private environment,
        # while generations and retained records have narrower readers.
        orphan, orphan_op = (str(uuid.uuid4()) for _ in range(2))
        write(orphan_op, "request", {"profile": self.profile})
        write(orphan_op, "recovery", {"resolution_id": orphan})
        orphan_env = self.config / "runtime" / orphan
        orphan_env.mkdir()
        orphan_retained = self.store.durable / "retained" / (orphan + ".json")
        c.atomic_json(orphan_retained, {"roles": {}})
        unit_sources = (selected, previous, current_origin, previous_origin, pinned)
        generations = {}
        for i, identifier in enumerate((*unit_sources, orphan)):
            path = self.store.durable / "generations" / (format(i, "064x") + "-" + "a" * 64 + ".json")
            c.atomic_json(path, {"resolution_id": identifier})
            generations[identifier] = path
        foreign_instance = str(uuid.uuid4())
        write(foreign_op, "owner", {"instance_id": foreign_instance})
        write(foreign_op, "release-plan", {"public": {"private_intent_id": garbage, "configuration_intent_id": garbage,
                                                     "candidate_resolution": foreign}, "launch": {"profile": {"instance_id": foreign_instance}}})
        for name in admission.INTENT_DIRECTORIES:
            for identifier in (in_flight, by_request, by_plan, private, garbage):
                c.atomic_json(self.config / name / (identifier + ".json"), {"path": str(self.config / "keep")})
        marker = self.config / "keep"
        marker.touch()
        for identifier in (in_flight, by_request, by_plan, private, garbage):
            (self.config / ("revision-" + identifier + ".env")).touch()
        # Same relative names in B's private configuration, runtime, and admission roots.
        foreign_paths = [self.host.paths.opt("other") / "runtime" / unused / "launch.json",
                         self.host.paths.opt("other") / "runtime-removing" / unused / "descriptor",
                         self.host.paths.instance_config("other") / "runtime" / unused / "http/app.env",
                         admission.AdmissionStore(self.host, foreign_instance).durable / "retained" / (unused + ".json"),
                         admission.AdmissionStore(self.host, foreign_instance).durable / "generations" / ("a" * 64 + "-" + "b" * 64 + ".json"),
                         *(self.host.paths.instance_config("other") / name / (garbage + ".json") for name in admission.INTENT_DIRECTORIES)]
        for path in foreign_paths:
            c.atomic_json(path, {"resolution_id": unused})
        self.compact({**self.entry, "recovered_from": {"operation_id": restore_op}})
        self.assertEqual({selected, previous, current_origin, previous_origin, pinned, old, candidate, plan, recovery, recovered_from},
                         self.store.runtime_resolutions(self.entry).launches.keys())
        for identifier in (in_flight, by_request, by_plan, private, garbage):
            self.assertEqual(identifier == private, (self.config / "service-secret-intents" / (identifier + ".json")).exists())
            kept = identifier in (by_request, by_plan)
            self.assertEqual(kept, (self.config / "configuration-intents" / (identifier + ".json")).exists())
            self.assertEqual(kept, (self.config / ("revision-" + identifier + ".env")).exists())
        self.assertTrue(marker.exists() and operations.directory(self.host, foreign_op).is_dir())
        self.assertTrue(all(generations[i].is_file() for i in unit_sources))
        self.assertTrue(all((self.store.durable / "retained" / (i + ".json")).is_file() for i in (selected, previous)))
        self.assertTrue(orphan_env.is_dir())
        self.assertFalse(orphan_retained.exists() or generations[orphan].exists())
        self.assertTrue(all(path.is_file() for path in foreign_paths))

    def test_crash_after_each_removal_prefix_leaves_network_inventory_readable(self):
        self.deploy()
        for stop in ("generation", "retained", "environment", "rename", "partial-tree"):
            with self.subTest(stop):
                identifier, = seed_launches(self.host, self.entry, 1)
                generation = self.store.durable / "generations" / ("f" * 64 + "-" + "e" * 64 + ".json")
                retained = self.store.durable / "retained" / (identifier + ".json")
                environment = self.config / "runtime" / identifier
                runtime = self.opt / "runtime" / identifier
                pending = self.opt / "runtime-removing" / identifier
                c.atomic_json(generation, {"resolution_id": identifier})
                c.atomic_json(retained, {"roles": {}})
                unlink, remove, rename = admission.AdmissionStore._unlink_record, admission.remove_tree, Path.rename
                def unlinked(store, path):
                    unlink(store, path)
                    if (stop, path) in (("generation", generation), ("retained", retained)):
                        raise OSError()
                def removed(path):
                    if path == pending and stop == "partial-tree":
                        (pending / "launch.json").unlink()
                        raise OSError()
                    remove(path)
                    if path == environment and stop == "environment":
                        raise OSError()
                def renamed(path, target):
                    rename(path, target)
                    if path == runtime and stop == "rename":
                        raise OSError()
                with patch.object(admission.AdmissionStore, "_unlink_record", unlinked), \
                        patch.object(admission, "remove_tree", removed), patch.object(Path, "rename", renamed):
                    self.compact()
                self.assertEqual("filesystem_error", self.store.history_reason())
                self.assertEqual(stop not in ("rename", "partial-tree"),
                                 identifier in {inv.resolution.id for _, inv in listeners._feature_history(self.host)[1]})
                self.compact()
                self.assertIsNone(self.store.history_reason())
                self.assertFalse(any(path.exists() for path in (generation, retained, environment, runtime, pending)))

        # An unlocked network reader may have listed the launch just before its rename.
        identifier, = seed_launches(self.host, self.entry, 1)
        runtime = self.opt / "runtime" / identifier
        pending = self.opt / "runtime-removing" / identifier
        read = admission.read_owned
        def vanish(host, path, parser):
            if path == runtime / "launch.json":
                runtime.rename(pending)
            return read(host, path, parser)
        with patch.object(admission, "read_owned", vanish):
            self.assertNotIn(identifier, {inv.resolution.id for _, inv in listeners._feature_history(self.host)[1]})

    def test_launchless_orphan_and_obstructed_paths(self):
        self.deploy()
        orphan, unfinished, obstructed = (str(uuid.uuid4()) for _ in range(3))
        generation = self.store.durable / "generations" / ("b" * 64 + "-" + "a" * 64 + ".json")
        retained = self.store.durable / "retained" / (orphan + ".json")
        c.atomic_json(generation, {"resolution_id": orphan})
        c.atomic_json(retained, {"roles": {}})
        (self.config / "runtime" / orphan).mkdir()
        (self.opt / "runtime" / unfinished).mkdir()
        victim = self.config / "keep-private"
        victim.mkdir()
        (victim / "keep").touch()
        for parent in (self.opt / "runtime", self.opt / "runtime-removing", self.config / "runtime"):
            parent.mkdir(exist_ok=True)
            (parent / obstructed).symlink_to(victim)
            (parent / str(uuid.uuid4())).touch()
        intent = self.config / "configuration-intents" / (orphan + ".json")
        c.atomic_json(intent, {"path": str(victim)})
        companion = self.config / ("revision-" + orphan + ".env")
        companion.symlink_to(victim / "keep")
        self.compact()
        self.assertTrue(intent.exists() and companion.is_symlink())
        companion.unlink()
        old, = seed_launches(self.host, self.entry, 1)
        env = self.config / "runtime" / old
        env.rename(env.with_name("saved"))
        env.symlink_to(victim)
        self.compact()
        self.assertTrue((self.opt / "runtime" / old / "launch.json").is_file())
        env.unlink()
        self.compact()
        self.assertFalse(any(p.exists() for p in (intent, generation, retained, self.opt / "runtime" / old,
            self.config / "runtime" / orphan, self.opt / "runtime" / unfinished)))
        self.assertTrue((victim / "keep").is_file())
        for parent in (self.opt / "runtime", self.opt / "runtime-removing", self.config / "runtime"):
            self.assertTrue((parent / obstructed).is_symlink())
            self.assertTrue(any(p.is_file() for p in parent.iterdir()))
        listeners._feature_history(self.host)

    def test_use_caps_clock_and_private_bound_explain_what_is_retained(self):
        self.deploy()
        seeds = seed_launches(self.host, self.entry, 40)
        directory = self.config / "configuration-intents"
        for i in range(40):
            p = directory / (str(uuid.uuid4()) + ".json")
            c.atomic_json(p, {})
            os.utime(p, (i, i))
        def usage():
            return admission.use(self.host, self.inventory.profile.instance_id, self.inventory)
        before = usage()
        self.assertEqual({"used": 0, "reclaimable": 40, "bound": 128}, before["configuration_intents"])
        self.assertEqual({"used": 1, "reclaimable": 40, "bound": 256}, before["runtime_resolutions"])
        self.assertEqual({"used": 1, "reclaimable": 0, "bound": 128}, before["service_secret_intents"])
        import io
        from contextlib import redirect_stderr
        with redirect_stderr(io.StringIO()) as stderr:
            self.compact()
        self.assertEqual("", stderr.getvalue())
        self.assertEqual("pass_limit", self.store.history_reason())
        self.assertEqual(8, usage()["configuration_intents"]["reclaimable"])
        self.assertEqual(8, len(set(seeds) & self.store.runtime_resolutions(self.entry).launches.keys()))
        with patch.object(admission, "MAX_PRIVATE_INTENTS", 8):
            with self.assertRaises(c.DeployError) as error:
                self.store.require_intent_capacity(directory, "configuration_reconciliation")
            for text in ("8 configuration-intents", "bound 8", "in-flight", "32"):
                self.assertIn(text, error.exception.detail)
        ticks = iter([0, 1])
        self.store.compact_history(self.entry, (), fold=self.fail, clock=lambda: next(ticks, 16))
        self.assertEqual(8, usage()["configuration_intents"]["reclaimable"])
        self.assertEqual(8, usage()["runtime_resolutions"]["reclaimable"])
        self.compact()
        self.assertEqual(0, usage()["configuration_intents"]["reclaimable"])
        self.assertEqual(0, usage()["runtime_resolutions"]["reclaimable"])

    def test_cached_review_and_request_refuse_foreign_trail(self):
        self.bootstrap()
        review = self.review()
        op = review["operation_id"]
        trail = operations.directory(self.host, op)
        plan = c.read_json(trail / "release-plan.json")
        plan["launch"]["profile"]["instance_id"] = str(uuid.uuid4())
        c.atomic_json(trail / "release-plan.json", plan)
        for call in (lambda: self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                                         operation_id=op),
                     lambda: self.request("restart", operation_id=op)):
            with self.assertRaises(c.DeployError) as error:
                call()
            self.assertEqual("operation_identity", error.exception.code)
        self.assertEqual(plan, c.read_json(trail / "release-plan.json"))
        self.assertFalse((trail / "request.json").exists())
        # A review awaiting service secrets has only its prepared manifest.
        (trail / "release-plan.json").unlink()
        prepared = c.read_json(trail / "prepared-release.json")
        prepared["manifest"]["instance_id"] = plan["launch"]["profile"]["instance_id"]
        c.atomic_json(trail / "prepared-release.json", prepared)
        with self.assertRaises(c.DeployError) as error:
            self.request("restart", operation_id=op)
        self.assertEqual("operation_identity", error.exception.code)

    def test_obstructed_private_items_do_not_stop_peers(self):
        self.deploy()
        ids = seed_launches(self.host, self.entry, 3)
        generation = self.store.durable / "generations" / ("a" * 64 + "-" + "e" * 64 + ".json")
        c.atomic_json(generation, {"resolution_id": ids[0]})
        directory = self.config / "configuration-intents"
        for i, identifier in enumerate(ids):
            c.atomic_json(directory / (identifier + ".json"), {})
            os.utime(directory / (identifier + ".json"), (i, i))
        (self.config / ("revision-" + ids[1] + ".env")).symlink_to(generation)
        unlink = Path.unlink
        def remove(path, *args, **kwargs):
            if path == generation:
                raise OSError()
            return unlink(path, *args, **kwargs)
        import io
        from contextlib import redirect_stderr
        with patch.object(Path, "unlink", remove), redirect_stderr(io.StringIO()) as warning:
            self.compact()
        self.assertEqual(1, len(warning.getvalue().splitlines()))
        self.assertEqual("filesystem_error", self.store.history_reason())
        self.assertEqual({ids[0]}, set(ids) & self.store.runtime_resolutions(self.entry).launches.keys())
        self.assertEqual({ids[1]}, {p.stem for p in directory.iterdir()})

    def test_managed_inputs_refuse_before_maintenance_staging_and_executor(self):
        from shutil import copyfile
        self.deploy()
        spare, = seed_launches(self.host, self.entry, 1)
        source = self.config / "runtime" / spare / "http" / "app.env"
        archive = self.opt / "runtime" / spare / "upload.tar.gz"
        copyfile(self.archive, archive)
        revision = self.config / ("revision-" + str(uuid.uuid4()) + ".env")
        self.host.owned_write(revision, "revision-as-input\n", 0o640)
        self.host.maintenance_down = True
        op = str(uuid.uuid4())
        with patch.object(lifecycle, "compact_history", side_effect=AssertionError("cleanup preceded validation")):
            for action, args, code, root in (
                    ("release-plan", {"archive": str(archive)}, "invalid_archive", "/opt/foundry/<instance>/runtime"),
                    ("activate", {"plan_token": "unneeded", "archive": str(archive)}, "invalid_archive", "/opt/foundry/<instance>/runtime"),
                    ("release-plan", {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "secrets": {"configuration":
                        {"FOUNDRY_SERVICE_SECRET__RELAY_TOKEN_FILE": str(revision)}}}, "invalid_configuration", "revision-*.env"),
                    ("config-set", {"secrets": {"configuration": {"APP__TEST__TOKEN_FILE": str(source)}}},
                        "invalid_configuration", "/etc/foundry/instances/<instance>/runtime")):
                with self.subTest(action=action, root=root), self.assertRaises(c.DeployError) as raised:
                    self.request(action, operation_id=op, **args)
                self.assertEqual(code, raised.exception.code)
                self.assertIn(str(root), raised.exception.detail)
        self.assertFalse(operations.directory(self.host, op).exists())
        self.build_archive(secrets=True, independent=True, version="20261115T000000Z-abcdef12")
        ordinary = self.config / "ordinary-input"
        self.host.owned_write(ordinary, "accepted\n", 0o640)
        review = self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                              operation_id=op, secrets={"configuration": {"FOUNDRY_SERVICE_SECRET__RELAY_TOKEN_FILE": str(ordinary)}})
        self.assertTrue(review["ok"])
        intent = c.read_json(self.config / "service-secret-intents" / (review["private_intent_id"] + ".json"))
        self.assertEqual("accepted", runtime_config._read_value_file(self.host, self.entry, intent["paths"]["relay-token"]))
        checksum = c.digest(self.archive)
        replacement = self.archive.with_name("replacement-upload")
        replacement.write_bytes(b"different contents")
        replacement.replace(self.archive)
        with self.assertRaises(c.DeployError) as swapped:
            self.request("activate", archive=str(self.archive), archive_sha256=checksum,
                         operation_id=op, plan_token=review["plan_token"])
        self.assertEqual("stale_plan", swapped.exception.code)
        self.assertFalse((operations.directory(self.host, op) / "request.json").exists())

    def test_declared_secret_ending_in_file_accepts_literal_managed_path(self):
        self.deploy()
        self.build_archive(secrets=True, independent=True)
        raw = self.topology.projection()
        raw["secrets"]["relay-token-file"] = raw["secrets"].pop("relay-token")
        raw["roles"][1]["secret_files"]["TOKEN_FILE"] = "relay-token-file"
        entry = {**self.entry, "topology": raw}
        value = str(self.config / "runtime" / "private")
        key = "FOUNDRY_SERVICE_SECRET__RELAY_TOKEN_FILE"
        runtime_config.validate_configuration_inputs(self.host, entry, {key: value})
        with self.assertRaises(c.DeployError) as refused:
            runtime_config.validate_configuration_inputs(self.host, entry, {key + "_FILE": value})
        self.assertEqual("invalid_configuration", refused.exception.code)

    def test_managed_archive_paths_cover_other_instances_links_and_removal_namespaces(self):
        from host import validate_history_inputs
        self.deploy()
        other = "other-name"
        opt = self.host.paths.opt(other)
        config = self.host.paths.instance_config(other)
        for parent in (opt / "runtime", opt / "runtime-removing", opt / "operations", config / "runtime",
                       config / "service-secret-intents", config / "configuration-intents",
                       operations.root(self.host), self.store.retiring_trails, self.host.paths.p(admission.RUNTIME_PINS) / admission.OPERATION_PINS,
                       self.store.runtime / "operation-pins-removing", self.store.durable / "generations"):
            with self.subTest(parent=parent.name), self.assertRaises(c.DeployError) as refused:
                validate_history_inputs(self.host, self.entry["name"], archive=parent / "upload")
            self.assertEqual("invalid_archive", refused.exception.code)
        link = self.config / "indirect"
        link.symlink_to(opt / "runtime" / "upload")
        with self.assertRaises(c.DeployError):
            validate_history_inputs(self.host, self.entry["name"], archive=link)
        (opt / "runtime").mkdir(parents=True)
        (opt / "runtime" / "upload").symlink_to(self.archive)
        self.assertEqual(link.resolve(), self.archive.resolve())
        with self.assertRaises(c.DeployError) as refused:
            validate_history_inputs(self.host, self.entry["name"], archive=link)
        self.assertIn("/runtime", refused.exception.detail)
        with self.assertRaises(c.DeployError):
            validate_history_inputs(self.host, self.entry["name"], archive=opt / "runtime" / "obsolete" / ".." / ".." / "upload")
        for spelling in ("/" + str(opt / "runtime" / "upload"), str(opt) + "/./runtime/upload",
                         str(opt) + "/runtime//upload"):
            with self.subTest(spelling=spelling), self.assertRaises(c.DeployError) as refused:
                validate_history_inputs(self.host, self.entry["name"], archive=spelling)
            self.assertEqual("invalid_archive", refused.exception.code)
        validate_history_inputs(self.host, self.entry["name"], archive=opt / "runtime-not-managed" / "upload")

    def test_configuration_input_write_and_response_table(self):
        import release
        self.build_archive(independent=True)
        config = self.host.paths.instance_config(c.instance_name(self.project, self.profile))
        old = config / ("value-" + uuid.uuid4().hex + ".secret")  # External bootstrap input, despite the basename.
        replacement = config / "replacement"
        inline, alias, repair = "APP__TEST__INLINE", "APP__TEST__TOKEN_FILE", "APP__TEST__REPAIR_FILE"
        boot = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=boot["plan_token"], confirm=True,
                     secrets={"configuration": {inline: "first", alias: str(old), repair: str(old)}})
        for path in (old, replacement):
            self.host.owned_write(path, "equal\n", 0o640)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        def selected():
            entry = self.host.require_identity(self.project, self.profile)[1]
            return entry["configuration_revision"], runtime_config.validate_runtime_environment(self.host, entry)
        revision, values = selected()
        self.assertEqual(str(old), values[alias])
        run = self.host.run
        def application(args, **kwargs):
            result = run(args, **kwargs)
            if "config:inspect" in args:
                result.stdout = json.dumps([{"Name": "app.test." + name, "Source": "environment", "Secret": True}
                                            for name in ("inline", "token", "repair")])
            return result
        self.enterContext(patch.object(self.host, "run", application))
        write = self.host.owned_write
        events = []
        staged = []
        def observe(path, *args, **kwargs):
            result = write(path, *args, **kwargs)
            if path.parent.name == "configuration-intents":
                events.append("intent")
                staged.append(path)
            elif path.parent == config:
                if path.name.startswith("value-"):
                    events.append("snapshot")
                    staged.append(path)
                elif path.name.startswith("revision-"):
                    events.append("revision")
                    staged.append(path)
                elif path.name == "app.env":
                    events.append("selection")
            return result
        # stage_configuration_revision writes a revision and intent before testing equality, and snapshots each supplied file.
        applied_file = ["snapshot", "revision", "intent", "selection"]
        for source, key, value, expected in (("unchanged inline", inline, "first", ["revision", "intent"]),
                ("equal external", alias, str(replacement), applied_file),
                ("equal tooling snapshot", alias, str(replacement), applied_file),
                ("changed inline", inline, "changed", ["revision", "intent", "selection"]),
                ("missing external", repair, str(replacement), applied_file)):
            with self.subTest(source=source), patch.object(self.host, "owned_write", side_effect=observe), \
                    patch.object(release.backup, "archive_keys"):
                if key == repair:
                    old.unlink()
                events.clear()
                staged.clear()
                revision, previous = selected()
                result = self.request("config-set", values={key: value}, confirm=True)
                self.assertTrue(result["ok"])
                unchanged = source == "unchanged inline"
                if unchanged:
                    self.assertEqual({"ok": True, "unchanged": True, "configuration_revision": revision}, result)
                actual, values = selected()
                if key.endswith("_FILE"):
                    self.assertNotIn(values[key], (str(old), str(replacement)))
                    self.assertNotEqual(previous[key], values[key])
                    self.assertEqual("equal", runtime_config._read_value_file(self.host, self.host.require_identity(self.project, self.profile)[1], values[key]))
                self.assertEqual((expected, unchanged, revision + (not unchanged)),
                                 (events, result.get("unchanged", False), actual))
                self.assertEqual([not unchanged] * len(staged), [path.exists() for path in staged])

    def test_file_replacement_requires_a_launch_slot_even_when_its_contents_match(self):
        import release
        self.deploy()
        source = self.config / "external-value"
        key = "APP__TEST__TOKEN_FILE"
        self.host.owned_write(source, "allowed\n", 0o640)
        def configure():
            return self.request("config-set", secrets={"configuration": {key: str(source)}}, confirm=True)
        with patch.object(release.backup, "archive_keys"):
            self.assertTrue(configure()["ok"])
        def files():
            return {p for pattern in ("configuration-intents/*.json", "revision-*.env", "value-*.secret",
                                      "service-*.secret", "copy-secrets/*") for p in self.config.glob(pattern)}
        before = files()
        with patch.object(admission, "MAX_RUNTIME_RESOLUTIONS", 1):
            for content in ("allowed\n", "changed\n"):
                self.host.owned_write(source, content, 0o640)
                with self.subTest(content=content), self.assertRaises(c.DeployError) as raised:
                    configure()
                self.assertEqual("network_inventory", raised.exception.code)
                self.assertEqual(before, files())

    def test_config_staging_transfers_ownership_at_request_publication(self):
        self.deploy()
        source = self.config / "replacement-input"
        self.host.owned_write(source, "replacement\n", 0o640)
        original_write = self.host.owned_write
        original_unlink = Path.unlink
        for cut in ("snapshot", "revision", "intent", "owner", "uncertain", "request"):
            created, removed, published = [], [], []
            def write(path, *args, **kwargs):
                result = original_write(path, *args, **kwargs)
                kind = ("snapshot" if path.parent == self.config and path.name.startswith("value-") else
                        "revision" if path.parent == self.config and path.name.startswith("revision-") else
                        "intent" if path.parent == self.config / "configuration-intents" else None)
                if kind:
                    created.append(path)
                    if kind == cut:
                        raise OSError("interrupted after " + kind)
                return result
            def unlink(path, *args, **kwargs):
                if path in created:
                    self.assertIsNotNone(self.host.host_lock_fd)
                    removed.append(path)
                return original_unlink(path, *args, **kwargs)
            atomic = operations.atomic_json
            def publish(path, *args, **kwargs):
                if path.name == "request.json" and cut == "uncertain":
                    raise OSError("publication outcome is unknown to the caller")
                atomic(path, *args, **kwargs)
                if path.name == "owner.json" and cut == "owner":
                    raise OSError("failed before attempting publication")
                if path.name == "request.json" and cut == "request":
                    published.append(c.read_json(path))
                    raise OSError("interrupted after publishing request")
            with self.subTest(cut=cut), patch.object(self.host, "owned_write", write), \
                    patch.object(Path, "unlink", unlink), patch.object(operations, "atomic_json", publish):
                with self.assertRaises(OSError):
                    self.request("config-set", values={"APP__TEST__TOKEN_FILE": str(source)}, confirm=True)
                self.assertTrue(source.is_file())
                self.assertTrue(created)
                if published or cut == "uncertain":
                    self.assertEqual([], removed)
                    self.assertTrue(all(path.is_file() for path in created))
                    if published:
                        self.assertEqual(published[0]["configuration_intent"], created[-1].stem)
                else:
                    self.assertNotEqual("request", cut)
                    self.assertEqual(created, removed)
                    self.assertFalse(any(path.exists() for path in created))

    def test_changed_config_launches_without_rereading_the_published_request(self):
        import release
        self.deploy()
        prepared = []
        prepare, launch, read = lifecycle._prepare_request, operations.launch, admission.read_owned
        def publish(*args, **kwargs):
            result = prepare(*args, **kwargs)
            prepared.append(result[0]["operation_id"])
            return result
        def inspect(host, path, parser):
            if prepared and path == operations.directory(host, prepared[0]) / "request.json":
                raise OSError("injected read failure after publication")
            return read(host, path, parser)
        def submit(host, request, owner):
            self.assertEqual([request["operation_id"]], prepared)
            prepared.clear()
            return launch(host, request, owner)
        with patch.object(lifecycle, "_prepare_request", publish), patch.object(operations, "launch", submit), \
                patch.object(admission, "read_owned", inspect), patch.object(release.backup, "archive_keys"):
            self.assertTrue(self.request("config-set", values={"APP__TEST__TOKEN": "changed"}, confirm=True)["ok"])
        self.assertFalse(prepared)

    def test_owner_and_private_intent_refusals_leave_no_private_snapshots(self):
        import release
        self.deploy()
        source = self.config / "ordinary-input"
        self.host.owned_write(source, "first\n", 0o640)
        def files():
            return {p for pattern in ("configuration-intents/*.json", "service-secret-intents/*.json", "revision-*.env",
                                      "value-*.secret", "service-*.secret") for p in self.config.glob(pattern)}
        def configure():
            return self.request("config-set", values={"APP__TEST__TOKEN_FILE": str(source)}, confirm=True)
        before = files()
        with patch.object(admission, "MAX_OPERATION_RECORDS", len(self.store.cleanup_records())), self.assertRaises(c.DeployError) as refused:
            configure()
        self.assertEqual("operation_cleanup", refused.exception.code)
        self.assertEqual(before, files())

        # Two completed configuration requests retain their two revisions, while the
        # selected release trail retains only one service intent.
        with patch.object(release.backup, "archive_keys"):
            configure()
            self.host.owned_write(source, "second\n", 0o640)
            configure()
        self.build_archive(secrets=True, independent=True, version="20261115T000000Z-abcdef12")
        before = files()
        declarations = self.host.paths.instance_state(self.entry["name"]) / "release-declarations"
        published = set(declarations.rglob("*"))
        for cap, code in ((1, "service_secret_intents"), (2, "configuration_reconciliation")):
            operation = str(uuid.uuid4())
            with self.subTest(prompt=code), patch.object(admission, "MAX_PRIVATE_INTENTS", cap), self.assertRaises(c.DeployError) as prompt:
                self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=operation)
            self.assertEqual(code, prompt.exception.code)
            self.assertFalse(operations.directory(self.host, operation).exists())
            self.assertFalse(release.release_path(self.host, self.entry, self.version).exists())
            with self.subTest(cap=cap), patch.object(admission, "MAX_PRIVATE_INTENTS", cap), self.assertRaises(c.DeployError) as refused:
                self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                             operation_id=operation, secrets={"configuration": {"FOUNDRY_SERVICE_SECRET__RELAY_TOKEN_FILE": str(source)}})
            self.assertEqual(code, refused.exception.code)
            self.assertEqual(before, files())
            self.assertEqual(published, set(declarations.rglob("*")))
            self.assertFalse(release.release_path(self.host, self.entry, self.version).exists())
            self.assertFalse(operations.directory(self.host, operation).exists())
            self.assertFalse(operations.staging(self.host, self.entry, operation).exists())

    def test_deploy_and_rollback_cli_retry_reuses_the_saved_review_at_both_boundaries(self):
        import release
        self.deploy()
        original = self.version
        self.build_archive(independent=True, version="20261115T000000Z-abcdef12")
        for action, inputs in (("activate", {"archive": str(self.archive), "archive_sha256": c.digest(self.archive)}),
                               ("rollback", {"target": original, "expected_current": self.version})):
            arguments = {**inputs, "operation_id": str(uuid.uuid4())}
            plan = self.request("release-plan", **arguments)
            def confirm():
                saved = self.request("release-plan", **arguments)
                self.assertEqual(plan, saved)
                return self.request(action, **arguments, plan_token=saved["plan_token"])
            atomic = operations.atomic_json
            def before_request(path, *args, **kwargs):
                atomic(path, *args, **kwargs)
                if path.name == "owner.json":
                    raise KeyboardInterrupt
            with self.subTest(action=action), patch.object(operations, "atomic_json", before_request), self.assertRaises(KeyboardInterrupt):
                confirm()
            def before_result(path, *args, **kwargs):
                if path.name == "result.json":
                    self.assertTrue(release.operation_record_exists(self.host, self.entry, arguments["operation_id"]))
                    with self.assertRaises(c.DeployError) as refused:
                        confirm()
                    self.assertEqual("capability_unavailable", refused.exception.code)
                return atomic(path, *args, **kwargs)
            with patch.object(operations, "atomic_json", before_result):
                self.assertTrue(confirm()["ok"])

    def test_outer_restart_and_cached_review_survive_implicit_maintenance_cleanup(self):
        self.deploy()
        op = str(uuid.uuid4())
        receipt = self.request("restart", operation_id=op)
        self.request("restart", operation_id=str(uuid.uuid4()))
        self.host.maintenance_down = True
        with patch.object(admission, "ATTEMPT_HISTORY", 0):
            self.assertEqual(receipt, self.request("restart", operation_id=op))
        # Create a new, now oldest review after the maintenance pass above.
        review = self.review()
        self.review()
        self.host.maintenance_down = False
        # A release-plan only reconciles external down (no-start), so set down again
        # after an explicit up clears the tool's holds.
        self.request("up", confirm=True)
        self.host.maintenance_down = True
        with patch.object(admission, "ATTEMPT_HISTORY", 0):
            cached = self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                                  operation_id=review["operation_id"])
        self.assertEqual(review, cached)

    def test_incomplete_references_preserve_dependent_records_and_confirmation(self):
        import errno
        self.deploy()
        review = self.review()
        trail = operations.directory(self.host, review["operation_id"])
        garbage, = seed_launches(self.host, self.entry, 1)
        spare = self.config / "configuration-intents" / (str(uuid.uuid4()) + ".json")
        generation = next((self.store.durable / "generations").iterdir())
        retained = self.store.durable / "retained" / (garbage + ".json")
        unit = self.host.paths.p("/etc/systemd/system/" + self.inventory.units[self.inventory.identity("http")])
        launch = self.opt / "runtime" / garbage / "launch.json"
        saved = c.read_json(launch)
        for target in (trail, unit, generation, retained, spare, launch):
            with self.subTest(target=target.name):
                c.atomic_json(launch, saved)
                c.atomic_json(retained, {"roles": {}})
                c.atomic_json(spare, {})
                original = os.lstat
                failed = []
                def inspect(path, *args, **kwargs):
                    if path == target and not failed:
                        failed.append(path)
                        raise OSError(errno.EIO, "injected inspection failure")
                    return original(path, *args, **kwargs)
                with patch.object(os, "lstat", inspect):
                    self.compact()
                self.assertEqual([target], failed)
                self.assertIsNotNone(self.store.history_reason())
                self.assertTrue(launch.exists())
                # Unit, generation and retention data resolve launches. None names an intent.
                self.assertEqual(spare.exists(), target not in (unit, generation, retained))
                self.assertTrue((self.config / "service-secret-intents" / (review["private_intent_id"] + ".json")).is_file())
        self.assertTrue(self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                                     operation_id=review["operation_id"], plan_token=review["plan_token"])["ok"])

    def test_failed_installs_keep_the_generations_named_by_actual_units(self):
        import services
        import release
        self.deploy()
        installed = services.installed_generations(self.host, self.entry)
        original = self.inventory.resolution.id
        with patch.object(lifecycle, "install_units", side_effect=c.DeployError("injected", "installation interrupted")), patch.object(release.backup, "archive_keys"):
            for value in ("first", "second"):
                with self.assertRaises(c.DeployError):
                    self.request("config-set", secrets={"configuration": {"APP__TEST__TOKEN": value}}, confirm=True)
        self.entry = self.host.require_identity(self.project, self.profile)[1]
        _, current, _, _ = lifecycle.load(self.host, self.entry)
        self.assertNotIn(original, (current.selected_resolution_id, current.previous_resolution_id))
        # Isolate installed text from independent reasons that normally retain R0.
        for trail in operations.root(self.host).iterdir():
            admission.remove_tree(trail)
        listeners.feature_site(self.host, self.entry).unlink()
        with patch.object(services, "unit_generations", return_value=({}, {})):
            self.assertNotIn(original, self.store.resolutions(self.entry, ()).kept)
        self.compact()
        self.assertIsNone(self.store.history_reason())
        self.assertEqual(installed, services.installed_generations(self.host, self.entry))
        self.assertEqual(len(self.inventory.units) + 2, len(installed))
        for ref in installed.values():
            self.assertEqual(original, ref.resolution)
            self.assertEqual(original, c.read_json(self.store.durable / "generations" / ref.filename)["resolution_id"])
            self.assertTrue((self.opt / "runtime" / original / "launch.json").is_file())
            self.assertTrue((self.config / "runtime" / original).is_dir())

    def test_retired_copy_on_disk_pins_its_own_launch_and_unreadable_hooks_keep_all(self):
        from dataclasses import replace
        import services
        self.deploy()
        retained, spare = seed_launches(self.host, self.entry, 2)
        directory = self.host.paths.p("/etc/systemd/system")
        source_name = self.inventory.units[self.inventory.identity("relay")]
        source = services.installed_generations(self.host, self.entry)[source_name]
        stale = replace(source, resolution=retained, unit=replace(source.unit, ordinal=2))
        text = (directory / source_name).read_text()
        for hook in ("admit", "prepare", "dispatch", "running", "cleanup"):
            text = text.replace(source.command(hook), stale.command(hook))
        stale_file = directory / source_name.replace("@1.service", "@2.service")
        self.assertNotEqual(source_name, stale_file.name)
        stale_file.write_text(text.replace(stale.command("cleanup"), source.command("cleanup")))
        self.compact()
        self.assertIsNotNone(self.store.history_reason())
        self.assertTrue((self.opt / "runtime" / spare / "launch.json").exists())
        stale_file.write_text(text)
        self.compact()
        self.assertIsNone(self.store.history_reason())
        self.assertIn(retained, self.store.runtime_resolutions(self.entry).launches)
        self.assertNotIn(spare, self.store.runtime_resolutions(self.entry).launches)

    def test_interrupted_configuration_staging_sweeps_its_unpublished_revision(self):
        self.deploy()
        write = self.host.owned_write
        image = self.config / "fixture-crash-revision"
        revisions = []
        def interrupt(path, *args, **kwargs):
            if path.parent == self.config / "configuration-intents":
                revision = self.config / ("revision-" + path.stem + ".env")
                os.link(revision, image)
                revisions.append(revision)
                raise OSError("interrupted before intent publication")
            return write(path, *args, **kwargs)
        with patch.object(self.host, "owned_write", side_effect=interrupt), self.assertRaises(OSError):
            self.request("config-set", secrets={"configuration": {"APP__TEST__TOKEN": "new"}}, confirm=True)
        orphan, = revisions
        self.assertFalse(orphan.exists())  # The manager handled the write failure under its locks.
        image.rename(orphan)  # Restore the exact prefix a process exit would have left on disk.
        self.compact()
        self.assertFalse(orphan.exists())

    def test_retained_finished_deploy_protects_its_review_and_transition(self):
        self.deploy()
        op = self.selection.admission.operation_id
        self.request("restart", operation_id=str(uuid.uuid4()))
        self.entry = self.host.require_identity(self.project, self.profile)[1]
        self.assertNotEqual(op, self.host.load_state(self.entry)["last_attempt"]["operation_id"])
        pins = admission.history_pins(self.entry, self.host.load_state(self.entry), ())
        self.assertFalse(self.store.history(self.entry, pins).operations[op].pinned)
        root = operations.directory(self.host, op)
        plan = c.read_json(root / "release-plan.json")["public"]
        spare, = seed_launches(self.host, self.entry, 1)
        transition = c.read_json(root / "transition.json")
        transition["transition"]["old_resolution_id"] = spare
        c.atomic_json(root / "transition.json", transition)
        self.compact()
        self.assertTrue((self.config / "service-secret-intents" / (plan["private_intent_id"] + ".json")).exists())
        self.assertIn(spare, self.store.runtime_resolutions(self.entry).launches)

    def test_orphan_revision_crash_prefix_and_legacy_inventory_ceiling(self):
        self.deploy()
        root = operations.root(self.host)
        for i in range(4100):
            (root / ("unrelated-" + str(i))).touch()
        gens = self.store.durable / "generations"
        for i in range(4100):
            (gens / ("unrelated-" + str(i))).touch()
        spare, = seed_launches(self.host, self.entry, 1)
        orphan = self.config / ("revision-" + str(uuid.uuid4()) + ".env")
        self.host.owned_write(orphan, "unreferenced", 0o640)
        with patch.object(admission, "REFERENCE_CEILING", 4000):
            self.compact()
        self.assertEqual("inventory_incomplete", self.store.history_reason())
        with patch.object(admission, "MAX_RUNTIME_RESOLUTIONS", 1), self.assertRaises(c.DeployError) as refused:
            self.store.require_launch_slot(self.entry)
        self.assertIn("safety ceiling", refused.exception.detail)
        self.assertTrue(orphan.is_file())
        self.compact()
        self.assertIsNone(self.store.history_reason())
        self.assertNotIn(spare, self.store.runtime_resolutions(self.entry).launches)
        self.assertFalse(orphan.exists())

    def test_late_eligibility_error_precedes_every_mutation_of_its_family(self):
        self.deploy()
        resolutions = seed_launches(self.host, self.entry, 2)
        late_launch = self.opt / "runtime" / resolutions[-1]
        config = self.config / "configuration-intents"
        intents = [config / (str(uuid.uuid4()) + ".json") for _ in range(2)]
        for index, path in enumerate(intents):
            c.atomic_json(path, {})
            os.utime(path, (index + 1, index + 1))
        eligible = admission.AdmissionStore._eligible
        def inspect(store, paths):
            if any(path in (late_launch, intents[-1]) for path, _ in paths):
                raise OSError("late eligibility inspection failed")
            return eligible(store, paths)
        with patch.object(admission.AdmissionStore, "_eligible", inspect):
            self.compact()
        self.assertEqual("filesystem_error", self.store.history_reason())
        self.assertTrue(all(path.is_file() for path in intents))
        self.assertTrue(set(resolutions) <= self.store.runtime_resolutions(self.entry).launches.keys())
        self.compact()
        self.assertFalse(any(path.exists() for path in intents))
        self.assertTrue(set(resolutions).isdisjoint(self.store.runtime_resolutions(self.entry).launches))

    def test_separate_intent_slots_and_launch_slots_precede_debris(self):
        self.deploy()
        launches = seed_launches(self.host, self.entry, 2)
        groups = []
        for family in admission.INTENT_DIRECTORIES:
            files = [self.config / family / (str(uuid.uuid4()) + ".json") for _ in range(2)]
            for path in files:
                c.atomic_json(path, {})
            groups.append(files)
        orphan = self.config / ("revision-" + str(uuid.uuid4()) + ".env")
        orphan.touch()
        unfinished = self.opt / "runtime" / str(uuid.uuid4())
        unfinished.mkdir()
        pending = self.opt / "runtime-removing" / str(uuid.uuid4())
        pending.mkdir(parents=True)
        with patch.object(admission, "MAX_REMOVALS_PER_PASS", 1):
            self.compact()
        for files in groups:
            self.assertEqual(1, sum(path.exists() for path in files))
        self.assertEqual(1, len(set(launches) & self.store.runtime_resolutions(self.entry).launches.keys()))
        self.assertTrue(orphan.exists() and pending.exists() and unfinished.exists())

    def test_fullest_family_frees_executor_slot_and_overfull_cleanup_still_closes(self):
        self.deploy()
        extra = seed_launches(self.host, self.entry, 2)
        intents = self.config / "configuration-intents"
        for _ in range(2):
            c.atomic_json(intents / (str(uuid.uuid4()) + ".json"), {})
        order = []
        remove_intent, remove_resolution = admission.AdmissionStore._remove_intent, admission.AdmissionStore._remove_resolution
        def intent(store, item):
            order.append("intent")
            return remove_intent(store, item)
        def resolution(store, *args):
            order.append("resolution")
            return remove_resolution(store, *args)
        op = str(uuid.uuid4())
        def interrupt(*args):
            # The installation fails on a host that now exceeds the writer bound.
            # ExecStopPost still has to withdraw, stop and prove closure.
            admission.MAX_RUNTIME_RESOLUTIONS = 1
            raise c.DeployError("injected_install", "Installation interrupted.")
        with patch.object(admission, "MAX_RUNTIME_RESOLUTIONS", 3), patch.object(admission, "MAX_REMOVALS_PER_PASS", 1), \
                patch.object(admission.AdmissionStore, "_remove_intent", intent), \
                patch.object(admission.AdmissionStore, "_remove_resolution", resolution), \
                patch.object(lifecycle, "install_units", interrupt):
            with self.assertRaises(c.DeployError) as failed:
                self.request("restart", role="relay", operation_id=op)
            self.assertEqual("injected_install", failed.exception.code)
            self.assertEqual(["resolution", "intent"], order)
            self.assertEqual(1, len(set(extra) & self.store.runtime_resolutions(self.entry).launches.keys()))
            self.assertEqual(3, len(listeners._feature_history(self.host)[1]))
            self.assertTrue((operations.directory(self.host, op) / "cleanup-closure.json").is_file())
            self.assertIn(self.store.cleanup_records()[op]["status"], ("closed", "complete"))
            other = str(uuid.uuid4())
            other_entry = {**self.entry, "name": "other-production", "profile": {**self.profile, "instance_id": other}}
            registry = {"instances": {other: other_entry, self.profile["instance_id"]: self.entry}}
            admission.AdmissionStore(self.host, other).require_launch_slot(other_entry)
            with patch.object(admission, "MAX_ENTRIES", 1):
                self.assertEqual(3, len(listeners._feature_history(self.host, registry)[1]))

    def test_no_slot_refuses_with_manager_reason_before_changing_selection(self):
        self.deploy()
        extra, = seed_launches(self.host, self.entry, 1)
        before = self.store._selection()[0]
        environment = self.config / "runtime" / extra
        original = environment.with_name("blocked")
        environment.rename(original)
        environment.symlink_to(original)
        with patch.object(admission, "MAX_RUNTIME_RESOLUTIONS", 2):
            with self.assertRaises(c.DeployError) as refused:
                self.request("restart", role="relay", operation_id=str(uuid.uuid4()))
            self.assertEqual("network_inventory", refused.exception.code)
            self.assertIn(admission.HISTORY_REASONS["evidence_refused"], refused.exception.detail)
            self.assertEqual(before, self.store._selection()[0])
            self.store.require_cleanup_clear()
