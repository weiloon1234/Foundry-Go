"""Reviewed numbered-copy transitions through the real lifecycle without systemd."""
from pathlib import Path
from contextlib import redirect_stderr
import io
import sys
import unittest
from unittest.mock import patch
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import admission
import contracts as c
import feature_lifecycle as lifecycle
import feature_runtime
import operations
import release
import report
import runtime_config
import services
import shared_directories
import upgrades
from test_feature_wiring import FeatureWiringFixture


class FeatureCopiesTests(FeatureWiringFixture):
    def deploy_copies(self, count=3, *, independent=False):
        self.build_archive(copies=count, independent=independent, application_content=b"unchanged application")
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        return entry, lifecycle.load(self.host, entry)[2]

    def review_copies(self, count, version):
        current_profile = dict(self.profile)
        self.build_archive(copies=count, application_content=b"unchanged application", version=version)
        self.profile = current_profile
        request = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive),
                   "operation_id": str(uuid.uuid4())}
        return request, self.request("release-plan", **request)

    def apply_copies(self, request, review):
        result = self.request("activate", **request, plan_token=review["plan_token"])
        self.profile = result["profile_update"]
        _, entry = self.host.require_identity(self.project, self.profile)
        return entry, lifecycle.load(self.host, entry)[2]

    def removed_invocation(self):
        entry, inventory = self.deploy_copies()
        removed = inventory.identity("relay", 3)
        unit = inventory.units[removed]
        process = self.host.running[unit][0]
        launch = lifecycle.load_resolution(self.host, entry, inventory.resolution.id)[1]
        pin = c.HelperInvocation(admission.boot_id(self.host), removed, process,
                                self.host.read_registry()["tools"]["bundle_sha256"],
                                c.canonical_digest(c.record_document(inventory.specs[removed])),
                                inventory.resolution.id, 1, None)
        request, review = self.review_copies(2, "20261115T000000Z-abcdef12")
        self.apply_copies(request, review)
        self.host.owned_write(self.host.paths.p("/proc/self/cgroup"), "0::/system.slice/" + unit)
        return c.record_document(pin), launch

    def test_cleanup_accepts_deselected_removed_copy(self):
        pin, launch = self.removed_invocation()
        with patch.object(admission, "AdmissionStore", side_effect=AssertionError("cleanup read current admission")):
            self.assertEqual(0, feature_runtime.run("cleanup", pin, launch))

    def test_deselected_start_hooks_and_invalid_cleanup_still_refuse(self):
        pin, launch = self.removed_invocation()
        def refused(action, value, code):
            output = io.StringIO()
            with redirect_stderr(output):
                self.assertEqual(feature_runtime.run(action, value, launch), 1)
            self.assertEqual(output.getvalue(), f"feature_runtime_refused: {action}: {code}\n")
        for action in ("admit", "prepare", "running"):
            with self.subTest(action=action):
                refused(action, pin, "feature_runtime_selection")
        for field, value in (("unit_spec_sha256", "a" * 64), ("resolution_id", str(uuid.uuid4()))):
            with self.subTest(field=field):
                refused("cleanup", {**pin, field: value}, "feature_runtime_selection")
        self.host.owned_write(self.host.paths.p("/proc/self/cgroup"), "0::/system.slice/unrelated.service")
        refused("cleanup", pin, "feature_runtime_identity")

    def test_shrink_records_failed_removed_unit_before_reset_and_leaves_it_inactive(self):
        _, inventory = self.deploy_copies()
        removed = inventory.identity("relay", 3)
        unit = inventory.units[removed]
        self.host.failed.add("unrelated.service")
        request, review = self.review_copies(2, "20261115T000000Z-abcdef12")
        command = self.host.run
        resets = []
        def failed_stop(args, **kwargs):
            if args[:2] == ["systemctl", "reset-failed"]:
                self.assertEqual([unit], args[2:])
                record = c.read_json(operations.directory(self.host, request["operation_id"]) /
                                     ("removed-unit-" + removed.record_key + ".json"))
                self.assertEqual((unit, "loaded", "failed"),
                                 tuple(record[key] for key in ("Id", "LoadState", "ActiveState")))
                self.assertEqual(("0", "0", "", "0"),
                                 tuple(record[key] for key in ("MainPID", "ControlPID", "ControlGroup", "Job")))
                self.assertTrue(self.host.paths.p("/etc/systemd/system/" + unit).is_file())
                store = admission.AdmissionStore(self.host, removed.instance_id)
                self.assertTrue(c.read_json(store.durable / "removed-enablement.json")[removed.record_key])
                closure = c.ClosureEvidence.parse(c.read_json(store.runtime / "boot.json"))
                self.assertIn(removed, closure.units)
                resets.append(unit)
            result = command(args, **kwargs)
            if args == ["systemctl", "stop", unit]:
                self.host.failed.add(unit)
            return result
        with patch.object(self.host, "run", side_effect=failed_stop):
            self.apply_copies(request, review)
        self.assertEqual([unit], resets)
        proof = services.stopped_unit(self.host, unit)
        self.assertEqual(("not-found", "inactive"), (proof["LoadState"], proof["ActiveState"]))
        self.assertEqual({"unrelated.service"}, self.host.failed)

    def test_shrink_retains_unit_when_failed_state_does_not_clear(self):
        _, inventory = self.deploy_copies()
        removed = inventory.identity("relay", 3)
        unit = inventory.units[removed]
        request, review = self.review_copies(2, "20261115T000000Z-abcdef12")
        command = self.host.run
        def failed_reset(args, **kwargs):
            result = command(args, **kwargs)
            if args in (["systemctl", "stop", unit], ["systemctl", "reset-failed", unit]):
                self.host.failed.add(unit)
            return result
        with patch.object(self.host, "run", side_effect=failed_reset), self.assertRaises(c.DeployError) as raised:
            self.apply_copies(request, review)
        self.assertEqual("feature_stop_unverified", raised.exception.code)
        self.assertTrue(self.host.paths.p("/etc/systemd/system/" + unit).is_file())
        self.assertTrue(self.host.paths.p(services.runtime_base(removed, inventory.resolution.id)).exists())
        self.assertIn(unit, self.host.enabled)

    def test_regrow_disabled_copy_stops_excluded_running_dependent(self):
        _, inventory = self.deploy_copies(2)
        second = inventory.identity("relay", 2)
        dependent = inventory.identity("http")
        self.host.run(["systemctl", "stop", inventory.units[second]])
        self.host.run(["systemctl", "disable", inventory.units[second]])
        request, review = self.review_copies(1, "20261115T000000Z-abcdef12")
        _, shrunk = self.apply_copies(request, review)
        self.assertIn(shrunk.units[dependent], self.host.running)
        request, review = self.review_copies(2, "20261116T000000Z-abcdef12")
        self.assertNotIn(dependent.record_key, review["running_roles"])
        self.assertNotIn(dependent.record_key, review["enabled_roles"])
        self.assertIn(dependent.record_key, review["unit_changes"])
        stopped = services.stopped_unit
        proofs = []
        def prove_exit(host, unit):
            stopped(host, unit)
            proofs.append(unit)
        with patch.object(services, "stopped_unit", side_effect=prove_exit):
            entry, grown = self.apply_copies(request, review)
        self.assertIn(grown.units[dependent], proofs)
        self.assertNotIn(grown.units[dependent], self.host.running)
        self.assertNotIn(grown.units[dependent], self.host.enabled)
        self.assertNotIn(grown.units[second], self.host.enabled)
        self.assertNotIn(grown.units[second], self.host.running)
        evidence = c.ClosureEvidence.parse(c.read_json(admission.AdmissionStore(
            self.host, grown.profile.instance_id).runtime / "boot.json"))
        self.assertIn(dependent, evidence.units)

    def test_deploy_retries_a_deferred_certificate_check_after_its_receipt(self):
        import certificates
        completed = []
        def interrupted(host, registry, entry):
            operation = host.load_state(entry)["last_attempt"]["operation_id"]
            completed.append((entry["name"], (operations.directory(host, operation) / "complete.json").exists()))
            raise c.DeployError("state_ownership", "Interrupted.")
        with patch.object(certificates, "retry_deferred", side_effect=interrupted), \
                patch.object(release.backup, "initial_backup", return_value=[]) as backup:
            entry, _ = self.deploy_copies()
        self.assertEqual(completed, [(entry["name"], True)])
        backup.assert_called_once()
        self.assertEqual(self.host.load_state(entry)["status"], "healthy")

    def test_grow_and_shrink_preserve_survivors_and_remove_only_proven_stopped_views(self):
        entry, initial = self.deploy_copies()
        processes = {identity: self.host.running[unit][0] for identity, unit in initial.units.items()}
        originals = dict(initial.specs)
        shared = self.host.paths.p(c.shared_directory_path(initial.profile.instance_id, "kept"))
        shared.mkdir(parents=True, exist_ok=True)
        shared_file = shared / "kept"
        shared_file.write_text("shared cache")
        state_files = {}
        for identity in initial.copies("relay"):
            paths = services.ServicePaths.for_unit(identity, initial.resolution.id, initial.roles[identity.role])
            state = self.host.paths.p(paths.state) / "data" / "copy-owned"
            state.parent.mkdir(parents=True, exist_ok=True)
            state.write_text(identity.record_key)
            state_files[identity] = state
        request, grow = self.review_copies(4, "20261115T000000Z-abcdef12")
        self.assertEqual(grow["added_units"], ["relay@4"])
        self.assertEqual(grow["unit_changes"], ["relay@4"])
        self.assertEqual(set(grow["retained_units"]), {identity.record_key for identity in initial.units})
        with patch.object(shared_directories, "discard") as discard:
            entry, grown = self.apply_copies(request, grow)
        discard.assert_not_called()
        for identity in initial.units:
            self.assertEqual(grown.specs[identity], originals[identity])
            self.assertEqual(self.host.running[grown.units[identity]][0], processes[identity])
        self.assertTrue(set(initial.resolution.endpoints) <= set(grown.resolution.endpoints))
        removed = (grown.identity("relay", 3), grown.identity("relay", 4))
        removed_views = {identity: self.host.paths.p(services.runtime_base(
            identity, self.host.running[grown.units[identity]][1].resolution.id)) for identity in removed}
        request, shrink = self.review_copies(2, "20261116T000000Z-abcdef12")
        self.assertEqual(shrink["removed_units"], ["relay@3", "relay@4"])
        self.assertEqual(shrink["unit_changes"], ["relay@3", "relay@4"])
        recorded = []
        record = lifecycle.record_removed_copy_enablement
        def after_proof(host, selected_entry, identity, enabled):
            self.assertNotIn(grown.units[identity], host.running)
            self.assertTrue(host.paths.p("/etc/systemd/system/" + grown.units[identity]).exists())
            self.assertTrue(removed_views[identity].exists())
            store = admission.AdmissionStore(host, identity.instance_id)
            evidence = c.ClosureEvidence.parse(c.read_json(store.runtime / "boot.json"))
            self.assertIn(identity, evidence.units)
            recorded.append(identity)
            record(host, selected_entry, identity, enabled)
        with patch.object(lifecycle, "record_removed_copy_enablement", side_effect=after_proof), \
                patch.object(shared_directories, "discard") as discard:
            grown_commands = len(self.host.commands)
            entry, shrunk = self.apply_copies(request, shrink)
        discard.assert_not_called()
        self.assertEqual(set(recorded), set(removed))
        self.assertEqual(tuple(identity.ordinal for identity in shrunk.copies("relay")), (1, 2))
        for identity in shrunk.units:
            self.assertEqual(shrunk.specs[identity], originals[identity])
            self.assertEqual(self.host.running[shrunk.units[identity]][0], processes[identity])
        for identity in removed:
            self.assertNotIn(grown.units[identity], self.host.enabled)
            self.assertFalse(self.host.paths.p("/etc/systemd/system/" + grown.units[identity]).exists())
            self.assertFalse(removed_views[identity].exists())
            self.assertEqual("inactive", services.stopped_unit(self.host, grown.units[identity])["ActiveState"])
            self.assertNotIn(["systemctl", "reset-failed", grown.units[identity]], self.host.commands[grown_commands:])
        for identity, path in state_files.items():
            self.assertEqual(path.read_text(), identity.record_key)
        self.assertEqual(shared_file.read_text(), "shared cache")
        self.assertEqual(c.DeploymentSelection.parse(entry["deployment_selection"]).minimum_generation, upgrades.selection_minimum_generation())

    def test_failed_removed_copy_exit_does_not_record_disable_or_unlink(self):
        _, inventory = self.deploy_copies()
        removed = inventory.identity("relay", 3)
        request, review = self.review_copies(2, "20261115T000000Z-abcdef12")
        stopped = services.stopped_unit
        def require_exit(host, unit):
            if unit == inventory.units[removed]:
                raise c.DeployError("feature_stop_unverified", "A copy still owns a child process.")
            return stopped(host, unit)
        with patch.object(services, "stopped_unit", side_effect=require_exit), \
                patch.object(lifecycle, "record_removed_copy_enablement") as record, self.assertRaises(c.DeployError):
            self.apply_copies(request, review)
        record.assert_not_called()
        # The registry still names the copy that the pending selection dropped.
        self.assertTrue(report.collect_report(self.host)["projects"][0]["instances"])
        self.assertIn(inventory.units[removed], self.host.enabled)
        self.assertTrue(self.host.paths.p("/etc/systemd/system/" + inventory.units[removed]).exists())
        self.assertTrue(self.host.paths.p(services.runtime_base(removed, inventory.resolution.id)).exists())
        self.assertNotIn(["systemctl", "reset-failed", inventory.units[removed]], self.host.commands)

    def test_plain_stop_then_restart_enables_and_verifies_every_copy(self):
        entry, inventory = self.deploy_copies(2)
        self.assertEqual(self.request("stop")["status"], "stopped")
        self.assertFalse(self.host.enabled & set(inventory.units.values()))
        self.assertFalse(self.host.running)
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(lifecycle.load(self.host, entry)[1].enabled_roles, ())

        self.host.commands.clear()
        with patch.object(services, "wait_ready_set", wraps=services.wait_ready_set) as readiness:
            result = self.request("restart")
        self.assertEqual(result["status"], "healthy")
        self.assertEqual(set(services.enabled_units(self.host, inventory.units)), set(inventory.units))
        self.assertEqual(set(self.host.running), set(inventory.units.values()))
        self.assertTrue(any(set(call.args[2]) == set(inventory.units) for call in readiness.call_args_list))
        starts = [command[3:] for command in self.host.commands if command[:3] == ["systemctl", "start", "--no-block"]]
        self.assertEqual(starts, [[inventory.units[name] for name in inventory.copies("relay")],
                                  [inventory.units[inventory.identity("http")]]])
        _, entry = self.host.require_identity(self.project, self.profile)
        store, selection, inventory, _ = lifecycle.load(self.host, entry)
        self.assertEqual(set(selection.enabled_roles), set(c.unit_selection_names(inventory.units)))
        self.assertEqual(selection.admission.disposition, c.AdmissionDisposition.COMMITTED)
        self.assertEqual(self.host.load_state(entry)["status"], "healthy")
        store.require_cleanup_clear()

    def test_plain_restart_records_the_same_release_again_on_new_addresses(self):
        entry, before = self.deploy_copies(2)
        launch = lifecycle.load(self.host, entry)[3]
        settings = lambda record: c.parse_env(runtime_config.effective_environment_path(self.host, entry, record).read_text())
        recorded = settings(before.resolution)
        # Only config-set changes a setting. A restart starts what is recorded, whatever the file says.
        environment = self.host.paths.instance_config(entry["name"]) / "app.env"
        environment.write_text(environment.read_text() + "APP__TEST__EDITED=by-hand\n")
        self.assertEqual(self.request("restart")["status"], "healthy")
        _, entry = self.host.require_identity(self.project, self.profile)
        _, selection, after, renewed = lifecycle.load(self.host, entry)
        self.assertEqual((selection.selected_resolution_id, selection.previous_resolution_id), (after.resolution.id, before.resolution.id))
        self.assertNotEqual(after.resolution.id, before.resolution.id)
        self.assertEqual(after.deployment.release, before.deployment.release)
        self.assertEqual(after.resolution.private_revision, before.resolution.private_revision)
        now = settings(after.resolution)
        self.assertEqual({key for key in {*now, *recorded} if now.get(key) != recorded.get(key)}, {"APP__HTTP__SERVER__ADDRESS"})
        self.assertEqual((renewed["declaration"], renewed["artifact_roots"]), (launch["declaration"], launch["artifact_roots"]))
        old, new = ({(e.role, e.ordinal): e.port for e in record.resolution.endpoints} for record in (before, after))
        self.assertEqual(old.keys(), new.keys())
        self.assertFalse(set(old.values()) & set(new.values()))
        self.assertEqual({inventory.resolution.id for _, inventory, _ in self.host.running.values()}, {after.resolution.id})
        with self.assertRaises(c.DeployError) as refused:
            lifecycle.renew(self.host, entry, {"current": {"version": "20261116T000000Z-abcdef12"}}, after, renewed, str(uuid.uuid4()))
        self.assertEqual(refused.exception.code, "runtime_resolution_conflict")

    def test_plain_restart_without_room_for_a_record_stops_nothing(self):
        self.deploy_copies(2)
        running = dict(self.host.running)
        with patch.object(admission, "MAX_RUNTIME_RESOLUTIONS", 1), self.assertRaises(c.DeployError) as refused:
            self.request("restart")
        self.assertEqual(refused.exception.code, "network_inventory")
        self.assertEqual(self.host.running, running)
        self.assertEqual(self.request("stop")["status"], "stopped", "a stop records nothing, so it never needs room")

    def test_plain_restart_takes_over_a_program_that_its_package_has_upgraded(self):
        self.build_archive(artifact_kind="none")
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        program = self.host.paths.p("/usr/bin/jq")
        self.host.owned_write(program, program.read_bytes() + b"upgraded", 0o755)
        self.assertEqual(self.request("restart")["status"], "healthy")
        _, entry = self.host.require_identity(self.project, self.profile)
        inventory = lifecycle.load(self.host, entry)[2]
        self.assertEqual(inventory.specs[inventory.identity("relay")].executable_sha256, c.digest(program))

    def test_plain_restart_after_stop_retains_maintenance_holds(self):
        import feature_maintenance
        entry, inventory = self.deploy_copies(2, independent=True)
        self.request("down", confirm=True)
        self.request("stop")
        result = self.request("restart")
        self.assertEqual(result["status"], "healthy")
        self.assertTrue(self.host.maintenance_down)
        self.assertEqual(set(services.enabled_units(self.host, inventory.units)), set(inventory.units))
        self.assertEqual(set(self.host.running), {inventory.units[inventory.identity("http")]})
        _, entry = self.host.require_identity(self.project, self.profile)
        _, selection, inventory, _ = lifecycle.load(self.host, entry)
        self.assertEqual(set(selection.maintenance_holds), set(c.unit_selection_names(inventory.copies("relay"))))
        for identity in inventory.copies("relay"):
            self.assertTrue(self.host.paths.p(feature_maintenance.marker_path(identity)).is_file())
        self.request("up", confirm=True)
        self.assertEqual(set(self.host.running), set(inventory.units.values()))

    def test_named_restart_refuses_hold_and_up_preserves_disabled_copy(self):
        entry, inventory = self.deploy_copies(2, independent=True)
        first, second = inventory.copies("relay")
        self.request("down", confirm=True)
        self.request("stop", role="relay", copy=2)
        with self.assertRaises(c.DeployError) as error:
            self.request("restart", role="relay", copy=2)
        self.assertEqual(error.exception.code, "service_held")
        self.assertNotIn(inventory.units[second], self.host.enabled)
        self.assertNotIn(inventory.units[second], self.host.running)
        self.request("up", confirm=True)
        self.assertIn(inventory.units[first], self.host.running)
        self.assertNotIn(inventory.units[second], self.host.enabled)
        self.assertNotIn(inventory.units[second], self.host.running)
        self.request("restart", role="relay", copy=2)
        self.assertEqual(set(services.enabled_units(self.host, inventory.units)), set(inventory.units))
        self.assertEqual(set(self.host.running), set(inventory.units.values()))

    def test_copy_selector_stops_restarts_one_copy_and_preserves_siblings(self):
        entry, inventory = self.deploy_copies(2, independent=True)
        first, second = inventory.copies("relay")
        original = self.host.running[inventory.units[first]]
        http = self.host.running[inventory.units[inventory.identity("http")]]
        result = self.request("stop", role="relay", copy=2)
        self.assertEqual(result["status"], "degraded")
        self.assertNotIn(inventory.units[second], self.host.enabled)
        self.assertNotIn(inventory.units[second], self.host.running)
        self.assertEqual(self.host.running[inventory.units[first]], original)
        self.request("restart", role="relay", copy=2)
        self.assertIn(inventory.units[second], self.host.running)
        self.assertIn(inventory.units[second], self.host.enabled)
        self.assertEqual(self.host.running[inventory.units[first]], original)
        self.assertEqual(self.host.running[inventory.units[inventory.identity("http")]], http)

    def test_copy_operation_refuses_a_restarting_sibling_before_any_change(self):
        _, inventory = self.deploy_copies(2, independent=True)
        first, second = inventory.copies("relay")
        running = dict(self.host.running)
        self.host.starting = inventory.units[first]
        with self.assertRaises(c.DeployError) as refused:
            self.request("restart", role="relay", copy=2)
        self.assertEqual(refused.exception.code, "admission_retained")
        self.assertEqual(self.host.running, running)
        self.host.starting = None
        self.assertEqual(self.request("restart", role="relay", copy=2)["status"], "healthy")

    def test_an_earlier_automatic_restart_does_not_fail_a_partial_operation(self):
        _, inventory = self.deploy_copies(2, independent=True)
        first = inventory.units[inventory.identity("relay")]
        original = self.host.running[first]
        self.host.restarts[first] = "1"
        self.assertEqual(self.request("restart", role="relay", copy=2)["status"], "healthy")
        self.host.restarts[first] = "2"
        self.assertEqual(self.request("stop", role="relay", copy=2)["status"], "degraded")
        self.request("restart", role="relay", copy=2)
        self.assertEqual(self.host.running[first], original)

    def test_a_release_that_adds_a_copy_keeps_one_that_restarted_earlier(self):
        _, inventory = self.deploy_copies(2)
        first = inventory.units[inventory.identity("relay")]
        original = self.host.running[first]
        self.host.restarts[first] = "1"
        request, review = self.review_copies(3, "20261115T000000Z-abcdef12")
        self.assertNotIn("relay", review["unit_changes"])
        self.apply_copies(request, review)
        self.assertEqual(self.host.running[first], original)

    def test_a_kept_copy_that_restarts_during_the_operation_fails_it(self):
        _, inventory = self.deploy_copies(2, independent=True)
        first = inventory.units[inventory.identity("relay")]
        start = self.host.start
        def restarting(unit):
            self.host.restarts[first] = "1"
            start(unit)
        with patch.object(self.host, "start", side_effect=restarting), self.assertRaises(c.DeployError) as refused:
            self.request("restart", role="relay", copy=2)
        self.assertEqual(refused.exception.code, "readiness_failed")
        self.assertIn("ACTION=reconcile", refused.exception.detail)
        self.assertEqual(self.request("reconcile", confirm=True)["status"], "degraded")
        self.assertIn(first, self.host.running)
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_a_kept_copy_that_stops_after_a_failed_restart_does_not_block_reconcile(self):
        inventory = self.failed_copy_restart()
        first = inventory.units[inventory.identity("relay")]
        self.host.run(["systemctl", "stop", first])
        self.host.failed.add(first)
        self.assertEqual(self.request("reconcile", confirm=True)["status"], "degraded")
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertIn(first, self.host.running)

    def failed_copy_restart(self):
        _, inventory = self.deploy_copies(2, independent=True)
        ready = services.wait_ready_set
        def unready(host, selected, names, deadline, **options):
            return not options.get("starting") and ready(host, selected, names, deadline, **options)
        with patch.object(services, "wait_ready_set", side_effect=unready), self.assertRaises(c.DeployError) as refused:
            self.request("restart", role="relay", copy=2)
        self.assertEqual(refused.exception.code, "readiness_failed")
        self.assertIn("ACTION=reconcile", refused.exception.detail)
        return inventory

    def test_reconcile_releases_a_failed_copy_restart_and_keeps_the_others(self):
        inventory = self.failed_copy_restart()
        kept = dict(self.host.running)
        self.assertEqual(set(kept), set(inventory.units.values()) - {inventory.units[inventory.identity("relay", 2)]})
        for unchanged in (False, True):
            result = self.request("reconcile", confirm=True)
            self.assertEqual((result["status"], result["unchanged"]), ("degraded", unchanged))
            self.assertEqual(self.host.running, kept)
        self.assertEqual(self.request("status")["state"]["status"], "degraded")
        problems = {item["code"] for item in report.collect_report(self.host)["problems"]}
        self.assertIn("instance_degraded", problems)
        self.assertNotIn("stopped_role_enabled", problems, "nothing starts on reboot while admission is pending")
        # Admission stays pending, so only an operation on the whole instance goes on from here.
        for action, options in (("restart", {"role": "relay", "copy": 2}), ("down", {"confirm": True}), ("up", {"confirm": True})):
            with self.subTest(action=action), self.assertRaises(c.DeployError) as refused:
                self.request(action, **options)
            self.assertEqual(self.host.running, kept)
            self.assertFalse(getattr(self.host, "maintenance_down", False), "a refused pause changes nothing")
            if action != "restart":
                self.assertEqual(refused.exception.code, "admission_pending")
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(set(self.host.running), set(inventory.units.values()))
        self.assertEqual(self.request("restart", role="relay", copy=2)["status"], "healthy")

    def test_a_reviewed_release_follows_a_reconciled_copy_restart(self):
        self.failed_copy_restart()
        self.request("reconcile", confirm=True)
        current = dict(self.profile)
        self.build_archive(copies=2, independent=True, application_content=b"corrected", version="20261115T000000Z-abcdef12")
        self.profile = current
        request = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **request)
        self.assertEqual(set(review["running_roles"]), {"http", "relay", "relay@2"})
        self.request("activate", **request, plan_token=review["plan_token"], confirm=True)
        self.assertEqual(self.request("status")["state"]["status"], "healthy")
        self.assertEqual(len(self.host.running), 3)

    def failed_scaling(self, count, owner, step):
        """A release that only changes the number of copies, and fails before its seeding."""
        _, inventory = self.deploy_copies(3, independent=True)
        kept = {name: self.host.running[unit][0] for name, unit in inventory.units.items() if name != inventory.identity("relay", 3)}
        current = dict(self.profile)
        self.build_archive(copies=count, independent=True, application_content=b"unchanged application", version="20261115T000000Z-abcdef12")
        self.profile = current
        request = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **request)
        with patch.object(owner, step, side_effect=c.DeployError("injected_failure", "Injected.")), self.assertRaises(c.DeployError) as refused:
            self.request("activate", **request, plan_token=review["plan_token"])
        self.assertIn("ACTION=reconcile", refused.exception.detail)
        self.profile = self.host.read_registry()["instances"][self.profile["instance_id"]]["profile"]
        result = self.request("reconcile", confirm=True)
        self.assertEqual((result["status"], result["release_unfinished"]), ("degraded", True))
        self.profile = result["profile_update"]
        _, entry = self.host.require_identity(self.project, self.profile)
        scaled = lifecycle.load(self.host, entry)[2]
        self.assertEqual(len(scaled.copies("relay")), count)
        self.assertLessEqual(kept.items(), {name: self.host.running[scaled.units[name]][0] for name in kept}.items())
        self.assertEqual({path.name for path in self.host.paths.p("/etc/systemd/system").glob("foundry-app-*")},
                         {unit for unit in scaled.units.values() if unit.startswith("foundry-app-")})
        return request, scaled

    def test_reconcile_releases_a_failed_growth_and_keeps_the_running_copies(self):
        request, scaled = self.failed_scaling(4, lifecycle, "install_units")
        running = dict(self.host.running)
        for action, options in (("restart", {}), ("config-set", {"secrets": {"configuration": {"APP__TEST__TOKEN": "canary"}}})):
            with self.subTest(action), self.assertRaises(c.DeployError) as refused:
                self.request(action, confirm=True, **options)
            self.assertEqual(refused.exception.code, "release_unfinished")
            self.assertEqual(self.host.running, running, "a refused action stops nothing")
        request["operation_id"] = str(uuid.uuid4())
        review = self.request("release-plan", **request)
        self.apply_copies(request, review)
        self.assertEqual(self.request("status")["state"]["status"], "healthy")
        self.assertEqual(set(self.host.running), set(scaled.units.values()))

    def test_reconcile_completes_a_failed_shrink(self):
        self.failed_scaling(2, lifecycle, "remove_copy_runtime")
        state = self.host.load_state(self.host.require_identity(self.project, self.profile)[1])
        arguments = {"target": state["previous"]["version"], "expected_current": state["current"]["version"],
                     "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **arguments)
        result = self.request("rollback", **arguments, plan_token=review["plan_token"], confirm=True)
        self.profile = result["profile_update"]
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(len(lifecycle.load(self.host, entry)[2].copies("relay")), 3)
        self.assertEqual(self.request("status")["state"]["status"], "healthy")

    def test_reconcile_refuses_a_partial_closure_of_other_units(self):
        inventory = self.failed_copy_restart()
        store = admission.AdmissionStore(self.host, inventory.profile.instance_id)
        operation = next(key for key, value in store.cleanup_records().items() if value["status"] == "closed")
        path = operations.directory(self.host, operation) / "cleanup-closure.json"
        original = path.read_bytes()
        closure = c.read_json(path)
        self.assertEqual(len(closure["units"]), 1)
        everything = [{"instance_id": unit.instance_id, "role": unit.role, "ordinal": unit.ordinal} for unit in sorted(inventory.units)]
        for units, code in (([], "invalid_contract"), (everything, "operation_cleanup_evidence")):
            with self.subTest(units=len(units)):
                c.atomic_json(path, {**closure, "units": units}, mode=0o600)
                with self.assertRaises(c.DeployError) as refused:
                    self.request("reconcile", confirm=True)
                self.assertEqual(refused.exception.code, code)
                self.assertEqual(store.cleanup_records()[operation]["status"], "closed")
        path.write_bytes(original)
        self.assertEqual(self.request("reconcile", confirm=True)["status"], "degraded")

    def test_growing_a_role_restarts_its_failed_copy_with_new_inputs(self):
        options = {"independent": True, "application_content": b"unchanged application",
                   "arguments": ({"runtime_path": "relay.pid"},)}
        self.build_archive(copies=1, **options)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        inventory = lifecycle.load(self.host, entry)[2]
        relay = inventory.identity("relay")
        self.host.run(["systemctl", "stop", inventory.units[relay]])
        self.host.failed.add(inventory.units[relay])
        current = dict(self.profile)
        self.build_archive(copies=2, version="20261115T000000Z-abcdef12", **options)
        self.profile = current
        request = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **request)
        self.assertEqual(review["unit_changes"], ["relay", "relay@2"])
        _, grown = self.apply_copies(request, review)
        self.assertLessEqual({grown.units[identity] for identity in grown.copies("relay")}, set(self.host.running))

    def test_public_copy_operations_preserve_sibling_route_and_allocation(self):
        import edge
        self.build_archive(copies=2, independent=True, public=True)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        inventory = lifecycle.load(self.host, entry)[2]
        first, second = inventory.copies("relay")
        original = self.host.running[inventory.units[first]]
        endpoint = next(item for item in inventory.resolution.endpoints if (item.role, item.ordinal) == (first.role, first.ordinal))
        directory = self.host.paths.p(edge.RUNTIME + "/" + inventory.profile.instance_id)
        first_route = (directory / "stream-relay.api.conf").read_bytes()
        second_route = directory / "stream-relay.api@2.conf"
        self.request("stop", role="relay", copy=2)
        self.assertFalse(second_route.exists())
        self.assertEqual((directory / "stream-relay.api.conf").read_bytes(), first_route)
        self.request("restart", role="relay", copy=2)
        self.assertTrue(second_route.exists())
        self.assertEqual((directory / "stream-relay.api.conf").read_bytes(), first_route)
        _, entry = self.host.require_identity(self.project, self.profile)
        inventory = lifecycle.load(self.host, entry)[2]
        self.assertIn(endpoint, inventory.resolution.endpoints)
        self.assertEqual(self.host.running[inventory.units[first]], original)
        self.assertIn(inventory.units[second], self.host.running)

    def test_restarting_the_first_public_copy_keeps_the_next_release_reviewable(self):
        self.build_archive(copies=2, independent=True, public=True)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.request("restart", role="relay", copy=1)
        review = self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                              operation_id=str(uuid.uuid4()))
        self.assertTrue(review["ok"])

    def test_named_stop_refuses_enabled_dependents(self):
        _, inventory = self.deploy_copies(2)
        with self.assertRaises(c.DeployError) as caught:
            self.request("stop", role="relay", copy=2)
        self.assertEqual(caught.exception.code, "service_dependents")
        self.assertIn(inventory.units[inventory.identity("relay", 2)], self.host.running)

    def test_copy_consumer_growth_backup_and_rollback_keep_private_snapshots(self):
        import backup
        import runtime_config
        self.build_archive(copies=2, independent=True, copies_binding=True, application_content=b"same")
        initial = self.version
        private = {"FOUNDRY_SERVICE_SECRET__COPY__RELAY__" + str(n) + "__COPY_TOKEN": "copy-private-" + str(n) for n in (1, 2, 3)}
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True,
                     secrets={"configuration": private})
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        inventory = lifecycle.load(self.host, entry)[2]
        private_paths = runtime_config.service_secret_snapshot(self.host, entry)
        first = inventory.identity("relay")
        original = self.host.running[inventory.units[first]]
        http = self.host.running[inventory.units[inventory.identity("http")]]
        current_profile = self.profile.copy()
        self.build_archive(copies=3, independent=True, copies_binding=True, application_content=b"same", version="20261115T000000Z-abcdef12")
        self.profile = current_profile
        request = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **request)
        self.assertIn("http", review["changed_units"])
        self.assertIn("relay", review["retained_units"])
        entry, inventory = self.apply_copies(request, review)
        self.assertEqual(self.host.running[inventory.units[first]], original)
        self.assertNotEqual(self.host.running[inventory.units[inventory.identity("http")]], http)
        binding, = inventory.specs[inventory.identity("http")].bindings.copies
        self.assertEqual([item.ordinal for item in binding.copies], [1, 2, 3])
        _, _, _, launch = lifecycle.load(self.host, entry)
        self.assertEqual(set(launch["secret_paths"]), {"relay", "relay@2", "relay@3"})
        for item in binding.copies:
            key = c.UnitIdentity(inventory.profile.instance_id, "relay", item.ordinal).record_key
            self.assertEqual(item.secret_file, launch["secret_paths"][key]["TOKEN_FILE"])
        directory = self.host.paths.instance_config(entry["name"])
        files = {"instances/" + entry["name"] + "/" + path.relative_to(directory).as_posix(): path
                 for path in runtime_config.service_secret_snapshot_paths(self.host, entry)}
        with patch.object(backup, "instance_paths", return_value={"configuration": str(directory)}):
            snapshot = backup._feature_snapshot(self.host, entry, files)
        self.assertEqual(set(snapshot["secret_paths"]), set(launch["secret_paths"]))
        rollback = {"target": initial, "expected_current": inventory.deployment.release, "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **rollback)
        result = self.request("rollback", **rollback, plan_token=review["plan_token"])
        self.profile = result["profile_update"]
        _, entry = self.host.require_identity(self.project, self.profile)
        inventory = lifecycle.load(self.host, entry)[2]
        self.assertEqual(len(inventory.copies("relay")), 2)
        self.assertEqual(runtime_config.service_secret_snapshot(self.host, entry), private_paths)
        rollback = {"target": "20261115T000000Z-abcdef12", "expected_current": initial, "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **rollback)
        self.assertEqual(review["restored_copies"], [{"role": "relay", "ordinal": 3, "enabled": True, "evidence": "recorded"}])
        result = self.request("rollback", **rollback, plan_token=review["plan_token"])
        self.profile = result["profile_update"]
        _, entry = self.host.require_identity(self.project, self.profile)
        inventory = lifecycle.load(self.host, entry)[2]
        self.assertIn(inventory.units[inventory.identity("relay", 3)], self.host.enabled)

    def test_admission_refuses_unplaced_copy_of_a_declared_role(self):
        entry, inventory = self.deploy_copies(2)
        store, selection, _, _ = lifecycle.load(self.host, entry)
        from dataclasses import replace
        invalid = replace(selection, enabled_roles=selection.enabled_roles + ("relay@3",))
        with self.assertRaises(c.DeployError) as caught:
            store._matching(invalid, inventory.resolution)
        self.assertEqual(caught.exception.code, "admission_selection")

    def test_runtime_cleanup_never_follows_a_copy_symlink_into_state(self):
        _, inventory = self.deploy_copies()
        identity = inventory.identity("relay", 3)
        paths = services.ServicePaths.for_unit(identity, str(uuid.uuid4()), inventory.roles[identity.role])
        target = self.host.paths.p(paths.state) / "data" / "keep"
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text("persistent")
        base = self.host.paths.p(paths.base)
        base.parent.mkdir(parents=True)
        base.symlink_to(target.parent, target_is_directory=True)
        with self.assertRaises(c.DeployError):
            lifecycle.remove_copy_runtime(self.host, identity)
        self.assertEqual(target.read_text(), "persistent")


if __name__ == "__main__":
    unittest.main()
