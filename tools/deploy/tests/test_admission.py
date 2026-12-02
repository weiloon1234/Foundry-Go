"""Persistent start authority with filesystem/process evidence, no host actions."""
from dataclasses import replace
import contextlib
import io
import json
import os
import re
import shutil
import subprocess
from pathlib import Path
import sys
import tempfile
import uuid
from concurrent.futures import ThreadPoolExecutor
import unittest
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
import admission
import contracts as c
from host import Host, Paths
from test_host_capabilities import (INSTANCE, OPERATION, BOOT, CURRENT, CLOSURE, PERMIT,
                                    DIGEST, OTHER, INVOCATION, admission as admission_record,
                                    closure, resolution, selection, unit)


OLD_RESOLUTION, FINISHED, UNKNOWN = (str(uuid.UUID(int=i, version=4)) for i in (11, 12, 13))


def attempt(outcome="running", phase="health", operation=OPERATION):
    return {"id": "20261113T000000Z-abcdef12", "action": "deploy", "release": "20261113T000000Z-abcdef12",
            "started_at": "2026-11-13T00:00:00Z", "finished_at": None if outcome == "running" else "2026-11-13T00:00:01Z",
            "outcome": outcome, "phase": phase, "error": None, "operation_id": operation}


def helper(role="http", invocation=INVOCATION, spec=DIGEST):
    return c.HelperInvocation(BOOT, c.UnitIdentity(INSTANCE, role, 1), c.ProcessIdentity(22, 100, invocation),
                              OTHER, spec, CURRENT, 1, None)


def fake_executor(host):
    root = host.paths.p("/proc/20")
    root.mkdir(parents=True, exist_ok=True)
    # /proc stat field 22 is starttime (index 19 after comm).
    (root / "stat").write_text("20 (operation owner) " + " ".join(["S"] + ["0"] * 18 + ["42"]))
    (root / "environ").write_bytes(b"INVOCATION_ID=" + b"d" * 32 + b"\0")
    return c.ProcessIdentity(20, 42, "d" * 32)


class AdmissionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(dir=Path(tempfile.gettempdir()).resolve())
        self.addCleanup(temporary.cleanup)
        self.host = Host(Paths(temporary.name))
        from test_contracts import fixture
        entry = fixture()[2]
        entry["profile"]["instance_id"] = INSTANCE
        self.enabled = True
        registry = patch.object(self.host, "read_registry", return_value={"instances": {INSTANCE: entry}})
        registry.start()
        self.addCleanup(registry.stop)
        command = patch.object(self.host, "run", side_effect=lambda args, **kw:
            subprocess.CompletedProcess(args, 0 if self.enabled else 1, "enabled" if self.enabled else "disabled", ""))
        command.start()
        self.addCleanup(command.stop)
        self.store = admission.AdmissionStore(self.host, INSTANCE)
        from topology import instance_units
        units = patch.object(admission.AdmissionStore, "_units", side_effect=lambda resolution: set(instance_units(self.host.read_registry()["instances"][INSTANCE])))
        units.start()
        self.addCleanup(units.stop)
        boot = self.host.paths.p("/proc/sys/kernel/random/boot_id")
        boot.parent.mkdir(parents=True)
        boot.write_text(BOOT)
        self.resolution = c.RuntimeResolution.parse(resolution())
        self.selection = c.DeploymentSelection.parse(selection())
        self.closure = c.ClosureEvidence.parse(closure())
        self.executor = fake_executor(self.host)
        self.permit = c.ValidationPermit(PERMIT, OPERATION, BOOT, CURRENT, CLOSURE, self.executor,
                                          (c.UnitIdentity.parse(unit()),))
        self.store.record_operation(attempt())
        self.store.begin(self.selection, self.resolution)
        self.store.record_boot_closure(self.closure)

    def test_retained_continuity_requires_exact_existing_live_workload(self):
        from dataclasses import replace
        invocation = replace(helper(), process=self.executor)
        record = {"resolution_id": invocation.resolution_id, "unit_spec_sha256": invocation.unit_spec_sha256,
                  "invocation": c.record_document(invocation), "closure": c.record_document(self.closure)}
        self.store._write(self.store._receipt(invocation), invocation)
        with patch.object(self.store, "_retained_records", return_value={invocation.unit: record}):
            self.assertEqual(self.store.retained_invocation(invocation, self.resolution), self.closure)
            other = replace(invocation, process=replace(self.executor, invocation_id="e" * 32))
            self.assertIsNone(self.store.retained_invocation(other, self.resolution))
            path = self.host.paths.p("/proc/20/stat")
            path.write_text(path.read_text().replace(") S ", ") Z "))
            self.assertIsNone(self.store.retained_invocation(invocation, self.resolution))
            self.assertEqual(self.store.retained_origin(invocation, self.resolution), self.closure)

    def test_validation_claims_are_per_copy_and_do_not_cover_sibling_endpoints(self):
        from test_copies import numbered_inventory
        import topology
        inventory, entry, _ = numbered_inventory(2)
        entry = {**entry, "topology": topology.validate_topology(inventory.topology.projection()),
                 "profile": inventory.profile.projection()}
        self.host.read_registry.return_value = {"instances": {INSTANCE: entry}}
        copies = tuple(c.UnitIdentity(INSTANCE, "relay", n) for n in (1, 2))
        endpoints = tuple(c.AllocatedEndpoint("relay", "control", "127.0.0.1", 8300 + n, n) for n in (1, 2))
        resolution = replace(self.resolution, roles=("http", "relay"), endpoints=self.resolution.endpoints + endpoints,
            environments=self.resolution.environments + (c.EffectiveEnvironment("relay", "runtime/" + CURRENT + "/relay/app.env", OTHER),))
        selection = replace(self.selection, minimum_generation=18, enabled_roles=("http", "relay", "relay@2"))
        evidence = replace(self.closure, units=copies, endpoints=endpoints)
        permit = replace(self.permit, units=copies)
        self.store.begin(selection, resolution)
        self.store.record_boot_closure(evidence)
        self.store.issue_permit(permit, evidence)
        invocations = tuple(replace(helper("relay", invocation=str(n) * 32), unit=identity)
                            for n, identity in enumerate(copies, 1))
        for invocation in invocations:
            self.store.admit(invocation, permit_id=permit.id)
            with self.store.preparation(invocation, permit_id=permit.id):
                pass
        self.assertTrue((self.store.runtime / "permits" / permit.id / "relay.claim").exists())
        self.assertTrue((self.store.runtime / "permits" / permit.id / "relay@2.claim").exists())
        with self.assertRaises(c.DeployError):
            self.store.admit(replace(invocations[1], process=replace(invocations[1].process, invocation_id="e" * 32)), permit_id=permit.id)
        single = replace(permit, units=(copies[1],))
        single.require_closure(replace(evidence, units=(copies[1],), endpoints=(endpoints[1],)), resolution)
        with self.assertRaises(c.DeployError):
            single.require_closure(replace(evidence, units=(copies[1],), endpoints=(endpoints[0],)), resolution)
        # Matching permit, closure and receipt cannot admit an unplaced ordinal.
        entry["profile"]["placement"]["relay"] = 1
        self.assert_denied(lambda: self.store.admit(invocations[1], permit_id=permit.id), "admission_selection")

    def test_protected_directories_have_explicit_modes_despite_private_umask(self):
        target = self.host.paths.p("/run/prepared/nested/config")
        private = self.host.paths.p("/run/evidence/private")
        previous = os.umask(0o077)
        try:
            admission.protected_directory(self.host, target)
            admission.protected_directory(self.host, private, 0o700)
        finally:
            os.umask(previous)
        for directory in (target, target.parent, target.parent.parent):
            self.assertEqual(directory.stat().st_mode & 0o777, 0o755)
            self.assertEqual(directory.stat().st_uid, os.geteuid())
            self.assertEqual(directory.stat().st_gid, os.getegid())
        self.assertEqual(private.stat().st_mode & 0o777, 0o700)
        admission.protected_directory(self.host, private)
        self.assertEqual(private.stat().st_mode & 0o777, 0o700)

    def commit(self):
        self.store.record_operation(attempt("succeeded"))
        self.store.commit()

    def assert_denied(self, action, code=None):
        with self.assertRaises((c.DeployError, OSError)) as raised:
            action()
        if code:
            self.assertEqual(code, raised.exception.code)

    def test_pending_blocks_without_allowance_and_survives_new_owner(self):
        self.assert_denied(lambda: self.store.admit(helper()))
        reopened = admission.AdmissionStore(self.host, INSTANCE)
        self.assert_denied(lambda: reopened.admit(helper()))
        self.assertFalse((self.store.runtime / "admitted").exists())

    def test_independent_cleanup_blocks_validation_and_committed_starts_until_completed(self):
        self.store.cleanup_status(OPERATION, "0" * 32, "reserved")
        self.store.cleanup_status(OPERATION, INVOCATION, "armed")
        self.store.issue_permit(self.permit, self.closure)
        self.store.admit(helper(), permit_id=PERMIT)
        for status in ("pending", "closed"):
            self.store.cleanup_status(OPERATION, INVOCATION, status)
            reopened = admission.AdmissionStore(self.host, INSTANCE)
            self.assert_denied(lambda: reopened.admit(helper(), permit_id=PERMIT), "operation_cleanup_pending")
        self.commit()
        self.assert_denied(lambda: self.store.admit(helper()), "operation_cleanup_pending")
        self.store.cleanup_status(OPERATION, INVOCATION, "complete")
        self.assertEqual(self.resolution, self.store.admit(helper()))

    def test_cleanup_reservation_denies_unrelated_operation_and_invocation_reuse(self):
        self.store.cleanup_status(OPERATION, "0" * 32, "reserved")
        self.store.require_cleanup_clear(OPERATION)
        self.assert_denied(lambda: self.store.require_cleanup_clear(CURRENT), "operation_cleanup_pending")
        self.store.cleanup_status(OPERATION, INVOCATION, "armed")
        self.assert_denied(lambda: self.store.cleanup_status(OPERATION, "e" * 32, "complete"), "operation_cleanup")

    def test_role_named_selection_cannot_alias_the_selection_lock(self):
        self.assert_denied(lambda: self.store.admit(helper(role="selection")), "admission_denied")

    def test_claim_is_one_invocation_and_preparation_does_not_reclaim(self):
        self.store.issue_permit(self.permit, self.closure)
        self.store.admit(helper(), permit_id=PERMIT)
        with self.store.preparation(helper(), permit_id=PERMIT) as result:
            self.assertEqual(self.resolution, result)
        self.assertEqual(self.resolution, self.store.admit(helper(), permit_id=PERMIT))
        self.assert_denied(lambda: self.store.admit(helper(invocation="e" * 32), permit_id=PERMIT), "admission_allowance_used")
        self.assert_denied(lambda: self.store.issue_permit(self.permit, self.closure), "admission_permit_exists")

    def test_concurrent_claims_have_exactly_one_winner(self):
        self.store.issue_permit(self.permit, self.closure)
        def start(identity):
            try:
                self.store.admit(helper(invocation=identity), permit_id=PERMIT)
                return True
            except c.DeployError:
                return False
        with ThreadPoolExecutor(max_workers=2) as workers:
            self.assertEqual(1, sum(workers.map(start, ("a" * 32, "b" * 32))))

    def test_preparation_cannot_switch_to_an_unclaimed_permit(self):
        self.store.issue_permit(self.permit, self.closure)
        self.store.admit(helper(), permit_id=PERMIT)
        other = replace(self.permit, id=CLOSURE)
        self.store.issue_permit(other, self.closure)
        with self.assertRaises(c.DeployError):
            with self.store.preparation(helper(), permit_id=CLOSURE):
                self.fail("Preparation used an unclaimed allowance")
        self.store.revoke_permit(PERMIT)
        self.assert_denied(lambda: self.store.admit(helper(), permit_id=PERMIT))
        self.assert_denied(lambda: self.store.issue_permit(self.permit, self.closure), "admission_permit_exists")

    def test_permit_requires_live_executor_and_permitted_phase(self):
        self.store.issue_permit(self.permit, self.closure)
        for change in ("pid_reuse", "invocation", "zombie", "migration"):
            with self.subTest(change=change):
                fake_executor(self.host)
                self.store.record_operation(attempt())
                proc = self.host.paths.p("/proc/20")
                if change == "pid_reuse":
                    (proc / "stat").write_text((proc / "stat").read_text().replace("42", "43"))
                elif change == "invocation":
                    (proc / "environ").write_bytes(b"INVOCATION_ID=" + b"f" * 32 + b"\0")
                elif change == "zombie":
                    (proc / "stat").write_text((proc / "stat").read_text().replace(") S", ") Z"))
                else:
                    self.store.record_operation(attempt(phase="migration"))
                self.assert_denied(lambda: self.store.admit(helper(), permit_id=PERMIT), "admission_permit_invalid")

    def test_executor_cpu_counters_can_change_without_changing_identity(self):
        original = Path.read_text
        def read(path, *args, **kwargs):
            value = original(path, *args, **kwargs)
            if path == self.host.paths.p("/proc/20/stat"):
                path.write_text(value.replace(") S 0", ") R 1"))
            return value
        with patch.object(Path, "read_text", read):
            self.assertTrue(admission.executor_alive(self.host, self.executor))

    def test_complete_closure_is_required_not_ingress_only(self):
        for change in (replace(self.closure, stage=c.ClosureStage.INGRESS_WITHDRAWN),
                       replace(self.closure, candidate_resolution_id=OPERATION),
                       replace(self.closure, endpoints=())):
            with self.subTest(change=change):
                self.assert_denied(lambda: self.store.issue_permit(self.permit, change), "admission_closed_required")

    def test_preparation_without_receipt_or_changed_spec_denies(self):
        self.commit()
        def prepare(invocation):
            with self.store.preparation(invocation):
                self.fail("Unadmitted preparation entered")
        self.assert_denied(lambda: prepare(helper()))
        self.store.admit(helper())
        self.assert_denied(lambda: prepare(helper(spec=OTHER)), "admission_invocation")

    def test_committed_starts_require_terminal_journals_and_enabled_nonheld_role(self):
        self.commit()
        self.assertEqual(self.resolution, self.store.admit(helper()))
        self.store.record_operation(attempt(operation=PERMIT))
        self.assert_denied(lambda: self.store.admit(helper(invocation="f" * 32)), "admission_journal")
        self.store.record_operation(attempt("failed", operation=PERMIT))
        self.assertEqual(self.resolution, self.store.admit(helper(invocation="f" * 32)))
        raw = c.record_document(self.store._selection()[0])
        raw["enabled_roles"] = []
        c.atomic_json(self.store.durable / "selection.json", raw, mode=0o600)
        self.assertEqual(self.resolution, self.store.admit(helper()))
        self.enabled = False
        self.assert_denied(lambda: self.store.admit(helper()), "admission_denied")
        self.enabled = True
        raw["maintenance_holds"] = ["http"]
        c.atomic_json(self.store.durable / "selection.json", raw, mode=0o600)
        self.assert_denied(lambda: self.store.admit(helper()), "admission_denied")

    def test_commit_does_not_infer_completion_from_pointer_or_health(self):
        self.assert_denied(self.store.commit, "admission_journal")
        self.store.record_operation(attempt("needs_reconciliation"))
        self.assert_denied(self.store.commit, "admission_journal")
        self.store.record_operation(attempt("failed"))
        self.assert_denied(self.store.commit, "admission_journal")

    def test_missing_malformed_mismatched_and_previous_boot_evidence_deny(self):
        self.commit()
        for path, content in ((self.store.durable / "selection.json", "{}"),
                              (self.store.durable / "resolution.json", "not json"),
                              (self.store.runtime / "boot.json", "{}")):
            before = path.read_bytes()
            path.write_text(content)
            self.assert_denied(lambda: self.store.admit(helper()))
            path.write_bytes(before)
        path = self.store.durable / "resolution.json"
        c.atomic_json(path, c.record_document(replace(self.resolution, private_revision=8)), mode=0o600)
        self.assert_denied(lambda: self.store.admit(helper()), "admission_selection")
        c.atomic_json(path, c.record_document(self.resolution), mode=0o600)
        self.host.paths.p("/proc/sys/kernel/random/boot_id").write_text(PERMIT)
        self.assert_denied(lambda: self.store.admit(replace(helper(), boot_id=PERMIT)), "admission_boot_required")
        (self.store.runtime / "boot.json").unlink()
        self.assert_denied(lambda: self.store.admit(replace(helper(), boot_id=PERMIT)), "admission_missing")

    def test_control_symlinks_and_writable_evidence_are_refused(self):
        self.commit()
        path = self.store.runtime / "boot.json"
        path.chmod(0o666)
        self.assert_denied(lambda: self.store.admit(helper()), "admission_ownership")
        path.chmod(0o600)
        target = path.with_name("original.json")
        path.rename(target)
        path.symlink_to(target.name)
        self.assert_denied(lambda: self.store.admit(helper()), "unsafe_path")

    def test_pending_intent_blocks_previous_committed_selection(self):
        self.commit()
        self.store.record_operation(attempt(operation=PERMIT))
        self.assert_denied(lambda: self.store.admit(helper()), "admission_journal")

    # Start records of exited executors: the reaper, the preflight and the use report share one classifier.

    def ident(self, number):
        return format(number, "032x")

    def alive(self, pid, invocation):
        root = self.host.paths.p(f"/proc/{pid}")
        root.mkdir(parents=True, exist_ok=True)
        (root / "stat").write_text(f"{pid} (fixture) " + " ".join(["S"] + ["0"] * 18 + ["42"]))
        (root / "environ").write_bytes(b"INVOCATION_ID=" + invocation.encode() + b"\0")

    def invocation(self, number, *, alive=False, role="http"):
        ident = self.ident(number)
        if alive:
            self.alive(1000 + number, ident)
        return replace(helper(role, invocation=ident), process=c.ProcessIdentity(1000 + number, 42, ident))

    def seed_receipt(self, number, *, alive=False, role="http"):
        invocation = self.invocation(number, alive=alive, role=role)
        self.store._write(self.store._receipt(invocation), invocation)
        return invocation

    def pin_path(self, number, role="http"):
        return self.host.paths.p(admission.RUNTIME_PINS) / INSTANCE / role / (self.ident(number) + ".json")

    def seed_pin(self, number, *, alive=False, role="http"):
        invocation = self.invocation(number, alive=alive, role=role)
        path = self.pin_path(number, role)
        admission.protected_directory(self.host, path.parent)
        c.atomic_json(path, {"helper": c.record_document(invocation), "launch_file": "/launch.json"}, mode=0o444)
        return path

    def view_directory(self, number, *, resolution=CURRENT, role="http", prefix=""):
        from services import ServicePaths
        base = self.host.paths.p(ServicePaths.for_unit(c.UnitIdentity(INSTANCE, role, 1), resolution).base)
        view = base / "invocations" / (prefix + self.ident(number))
        admission.protected_directory(self.host, view)
        (view / "prepared.json").write_text("{}")
        return view

    def point_current(self, number, *, resolution=CURRENT, role="http"):
        view = self.view_directory(number, resolution=resolution, role=role)
        link = view.parent.parent / "current"
        link.unlink(missing_ok=True)
        link.symlink_to("invocations/" + view.name)
        return view

    def receipts(self, role="http"):
        directory = self.store.runtime / "admitted" / role
        return sorted(path.name for path in directory.iterdir()) if directory.exists() else []

    def newcomer(self, number=900, role="http"):
        return replace(helper(role, invocation=self.ident(number)), process=c.ProcessIdentity(1900, 42, self.ident(number)))

    def test_admit_reaps_every_dead_receipt_at_the_bound_and_admits_the_start(self):
        self.commit()
        for number in range(1, admission.MAX_ADMITTED_INVOCATIONS + 1):
            self.seed_receipt(number)
        self.assertEqual(64, len(self.receipts()))
        self.store.admit(self.newcomer())
        self.assertEqual([self.ident(900) + ".json"], self.receipts())

    def test_live_receipts_are_kept_and_a_full_set_of_live_ones_still_refuses(self):
        self.commit()
        for number in range(1, 65):
            self.seed_receipt(number, alive=True)
        self.assert_denied(lambda: self.store.admit(self.newcomer()), "admission_retained")
        self.assertEqual(64, len(self.receipts()))
        for number in range(1, 64):
            (self.store.runtime / "admitted/http" / (self.ident(number) + ".json")).unlink()
        self.store.admit(self.newcomer())
        self.assertEqual(sorted([self.ident(64) + ".json", self.ident(900) + ".json"]), self.receipts())

    def test_refusal_message_names_unit_bound_and_the_way_out_in_public_names(self):
        self.commit()
        for number in range(1, 65):
            self.seed_receipt(number, alive=True)
        with self.assertRaises(c.DeployError) as raised:
            self.store.admit(self.newcomer())
        message = raised.exception.detail
        self.assertIn("http", message)
        self.assertIn("64", message)
        self.assertIn("Reboot the host", message)
        self.assertNotIn(str(self.host.paths.root), message)

    def test_pin_without_receipt_follows_its_helper(self):
        self.commit()
        alive = self.seed_pin(1, alive=True)
        dead = self.seed_pin(2)
        self.store.admit(self.newcomer())
        self.assertTrue(alive.exists())
        self.assertFalse(dead.exists())

    def test_receipt_decides_before_pin_and_removal_takes_both(self):
        self.commit()
        self.seed_receipt(1)
        pin = self.seed_pin(1)
        self.seed_receipt(2, alive=True)
        kept = self.seed_pin(2, alive=True)
        self.store.admit(self.newcomer())
        self.assertFalse(pin.exists())
        self.assertTrue(kept.exists())
        self.assertEqual(sorted([self.ident(2) + ".json", self.ident(900) + ".json"]), self.receipts())

    def test_calling_invocation_is_never_reaped_even_when_it_looks_dead(self):
        self.commit()
        caller = self.newcomer()
        pin = self.seed_pin(900)
        view = self.view_directory(900)
        self.store.admit(caller)
        self.assertTrue(pin.exists())
        self.assertTrue(view.exists())
        self.assertEqual([self.ident(900) + ".json"], self.receipts())

    def test_grammar_matching_malformed_receipts_refuse_and_are_never_removed(self):
        self.commit()
        for label, write in (("not json", lambda path: path.write_text("{not json")),
                             ("empty record", lambda path: path.write_text("{}")),
                             ("other unit", lambda path: c.atomic_json(path, c.record_document(
                                 replace(self.invocation(1), unit=c.UnitIdentity(INSTANCE, "worker", 1))), mode=0o600)),
                             ("other invocation", lambda path: c.atomic_json(path, c.record_document(
                                 self.invocation(7)), mode=0o600))):
            with self.subTest(label):
                path = self.store.runtime / "admitted/http" / (self.ident(1) + ".json")
                path.parent.mkdir(parents=True, exist_ok=True)
                path.unlink(missing_ok=True)
                write(path)
                before = path.read_bytes()
                self.seed_receipt(2)
                with self.assertRaises(c.DeployError) as raised:
                    self.store.admit(self.newcomer())
                self.assertEqual("admission_journal", raised.exception.code)
                self.assertIn("http", raised.exception.detail)
                self.assertIn("boot", raised.exception.detail)
                self.assertEqual(before, path.read_bytes())
                self.assertTrue((self.store.runtime / "admitted/http" / (self.ident(2) + ".json")).exists())
                path.unlink()
                (self.store.runtime / "admitted/http" / (self.ident(2) + ".json")).unlink()

    def test_malformed_pin_and_foreign_view_refuse_without_removal(self):
        self.commit()
        pin = self.pin_path(1)
        admission.protected_directory(self.host, pin.parent)
        pin.write_text("[]")
        pin.chmod(0o444)
        self.assert_denied(lambda: self.store.admit(self.newcomer()), "admission_journal")
        self.assertTrue(pin.exists())
        pin.unlink()
        view = self.view_directory(2)
        shutil.rmtree(view)
        view.write_text("a file where a view directory belongs")
        self.assert_denied(lambda: self.store.admit(self.newcomer()), "admission_journal")
        self.assertTrue(view.exists())

    def test_a_receipt_of_another_boot_is_gone_by_definition(self):
        self.commit()
        old = replace(self.invocation(1, alive=True), boot_id=PERMIT)
        self.store._write(self.store._receipt(old), old)
        self.store.admit(self.newcomer())
        self.assertEqual([self.ident(900) + ".json"], self.receipts())

    def test_temporary_debris_is_removed_where_the_unit_lock_owns_it_and_ignored_elsewhere(self):
        self.commit()
        directory = self.store.runtime / "admitted/http"
        directory.mkdir(parents=True)
        debris = [directory / (".%s.json.k3j2h1" % self.ident(5)), directory / "tmpab12cd", directory / "notes.txt"]
        for path in debris:
            path.write_text("partial")
        pins = self.pin_path(6).parent
        admission.protected_directory(self.host, pins)
        pin_debris = pins / "tmp8x7d6c"
        pin_debris.write_text("publishing")
        view_debris = self.view_directory(7).parent / ".current-x"
        view_debris.write_text("pending")
        stray = view_debris.parent / "unrelated"
        stray.mkdir()
        self.store.admit(self.newcomer())
        self.assertEqual([self.ident(900) + ".json"], self.receipts())
        self.assertTrue(pin_debris.exists())
        self.assertTrue(stray.exists())
        # Neither counts against any bound.
        for number in range(1, 64):
            self.seed_receipt(number, alive=True)
        for path in debris:
            path.write_text("partial")
        self.store.admit(self.newcomer(901))
        self.assertIn(self.ident(901) + ".json", self.receipts())
        self.assertFalse(any(path.exists() for path in debris))

    def test_dead_views_and_unfinished_removals_are_removed_across_resolution_bases(self):
        self.commit()
        self.seed_receipt(1)
        first = self.view_directory(1)
        self.seed_receipt(2)
        other_base = self.view_directory(2, resolution=OLD_RESOLUTION)
        self.seed_receipt(3)
        unfinished = self.view_directory(3, prefix=".reaping-")
        self.store.admit(self.newcomer())
        for view in (first, other_base, unfinished):
            self.assertFalse(view.exists(), view)
        self.assertEqual([self.ident(900) + ".json"], self.receipts())

    def test_the_current_target_view_and_its_records_stay_until_it_is_replaced(self):
        self.commit()
        self.seed_receipt(1)
        self.seed_pin(1)
        current = self.point_current(1)
        self.seed_receipt(2)
        stale = self.view_directory(2)
        self.store.admit(self.newcomer())
        self.assertTrue(current.exists())
        self.assertTrue(self.pin_path(1).exists())
        self.assertIn(self.ident(1) + ".json", self.receipts())
        self.assertFalse(stale.exists())
        self.point_current(900)
        self.store.admit(self.newcomer(901))
        self.assertFalse(current.exists())
        self.assertFalse(self.pin_path(1).exists())

    def test_exited_current_views_of_other_resolutions_are_reaped_in_full(self):
        self.commit()
        old = [str(uuid.UUID(int=n, version=4)) for n in (21, 22)]
        views = []
        for number, resolution in ((1, old[0]), (2, old[1])):
            self.seed_receipt(number)
            self.seed_pin(number)
            views.append(self.point_current(number, resolution=resolution))
        self.store.admit(self.newcomer())
        self.assertEqual([self.ident(900) + ".json"], self.receipts())
        for number, view in ((1, views[0]), (2, views[1])):
            self.assertFalse(view.exists())
            self.assertFalse(self.pin_path(number).exists())
            # Flipped: the base of an old resolution goes with its last view once nothing alive names it.
            self.assertFalse(view.parent.parent.exists())

    def test_twenty_deploys_each_under_a_new_resolution_leave_a_bounded_record(self):
        for round_ in range(20):
            resolution = str(uuid.UUID(int=300 + round_, version=4))
            invocation = replace(self.invocation(round_ + 1), resolution_id=resolution)
            self.store.reap_exited(invocation)
            self.store._write(self.store._receipt(invocation), invocation)
            self.seed_pin(round_ + 1)
            self.point_current(round_ + 1, resolution=resolution)
        self.assertLessEqual(len(self.receipts()), 2)
        self.assertLessEqual(len(list(self.pin_path(1).parent.iterdir())), 2)
        from services import ServicePaths
        views = 0
        for base in self.host.paths.p("/run/foundry/services").glob(INSTANCE + "/*/http/invocations"):
            views += len(list(base.iterdir()))
        self.assertLessEqual(views, 2)

    def test_preflight_under_a_new_resolution_counts_exited_old_current_views_as_reclaimable(self):
        import topology
        self.commit()
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        for number in range(1, 65):
            self.seed_receipt(number)
            self.point_current(number, resolution=str(uuid.UUID(int=400 + number, version=4)))
        fresh = SimpleNamespace(roles={"http": MagicMock(spec=topology.ExecutableRole)},
                                resolution=SimpleNamespace(id=str(uuid.UUID(int=999, version=4))), units={unit: "x.service"})
        self.store.require_start_capacity(fresh, {unit})
        block = admission.use(self.host, INSTANCE, fresh)["units"]["http"]
        self.assertEqual({"used": 0, "reclaimable": 64, "bound": 64}, block["receipts"])
        self.assertEqual({"used": 0, "reclaimable": 64, "bound": 32}, block["views"])

    def test_many_resolution_directories_never_refuse_a_start(self):
        self.commit()
        for number in range(300):
            admission.protected_directory(self.host, self.host.paths.p("/run/foundry/services") / INSTANCE /
                                          str(uuid.UUID(int=700 + number, version=4)))
        self.store.admit(self.newcomer())

    def test_a_live_invocations_view_is_kept(self):
        self.commit()
        self.seed_receipt(1, alive=True)
        view = self.view_directory(1)
        self.store.admit(self.newcomer())
        self.assertTrue(view.exists())

    def test_seed_symlink_in_a_removed_view_leaves_its_persistent_target(self):
        self.commit()
        self.seed_receipt(1)
        view = self.view_directory(1)
        target = self.host.paths.p("/var/lib/foundry/service-state") / INSTANCE / "http/seeds/seed/value"
        admission.protected_directory(self.host, target.parent)
        target.write_text("persistent")
        (view / "config").mkdir()
        (view / "config/seed").symlink_to(os.path.relpath(target, view / "config"))
        self.store.admit(self.newcomer())
        self.assertFalse(view.exists())
        self.assertEqual("persistent", target.read_text())

    def test_views_are_kept_with_their_records_when_removal_cannot_avoid_symlink_attacks(self):
        self.commit()
        self.seed_receipt(1)
        view = self.view_directory(1)
        self.seed_receipt(2)
        capture = io.StringIO()
        with patch.object(admission, "views_removable", return_value=False), contextlib.redirect_stderr(capture):
            self.store.admit(self.newcomer())
        self.assertTrue(view.exists())
        self.assertIn(self.ident(1) + ".json", self.receipts())
        self.assertNotIn(self.ident(2) + ".json", self.receipts())
        self.assertEqual(1, capture.getvalue().count("admission_views_kept"))
        self.assertNotIn(str(self.host.paths.root), capture.getvalue())

    def test_removal_failure_at_any_step_never_escapes_admit_and_every_prefix_is_readable(self):
        original = Path.unlink
        for step in ("rename", "rmtree", "receipt", "pin"):
            with self.subTest(step=step):
                self.commit_once()
                self.reset_records()
                self.seed_receipt(1)
                pin = self.seed_pin(1)
                view = self.view_directory(1)
                def unlink(path, missing_ok=False):
                    if step == "receipt" and path.parent.name == "http" and path.parent.parent.name == "admitted" and path.name == self.ident(1) + ".json":
                        raise OSError("injected")
                    if step == "pin" and path == pin:
                        raise OSError("injected")
                    return original(path, missing_ok=missing_ok)
                capture = io.StringIO()
                with patch.object(Path, "unlink", unlink), contextlib.redirect_stderr(capture), \
                        patch.object(admission.os, "rename", side_effect=OSError("injected") if step == "rename" else os.rename), \
                        patch.object(admission.shutil, "rmtree", side_effect=OSError("injected") if step == "rmtree" else shutil.rmtree):
                    self.store.admit(self.newcomer(900))
                self.assertIn("admission_reap_incomplete", capture.getvalue())
                self.assertNotIn(str(self.host.paths.root), capture.getvalue())
                self.readers_accept(self.newcomer(900))
                # A second start finishes whatever the first left, in the same order.
                self.store.admit(self.newcomer(901))
                self.assertFalse(view.exists() or pin.exists())
                self.assertEqual(sorted(self.ident(n) + ".json" for n in (901,)), self.receipts())
                self.assertEqual([], [p.name for p in view.parent.iterdir()])

    def commit_once(self):
        if self.store._selection()[0].admission.disposition is not c.AdmissionDisposition.COMMITTED:
            self.commit()

    def reset_records(self):
        for path in (self.store.runtime / "admitted", self.host.paths.p(admission.RUNTIME_PINS),
                     self.host.paths.p("/run/foundry/services")):
            shutil.rmtree(path, ignore_errors=True)

    def readers_accept(self, invocation):
        with self.store.preparation(invocation):
            pass
        record = {"resolution_id": CURRENT, "unit_spec_sha256": invocation.unit_spec_sha256,
                  "invocation": c.record_document(self.invocation(1)), "closure": c.record_document(self.closure)}
        with patch.object(self.store, "_retained_records", return_value={invocation.unit: record}):
            self.assertIsNone(self.store.retained_invocation(self.invocation(1), self.resolution))
        import listeners
        import services
        inventory = SimpleNamespace(profile=SimpleNamespace(instance_id=INSTANCE))
        unit = invocation.unit
        with patch.object(services, "stopped_unit", return_value={"ActiveState": "inactive"}):
            observed = listeners._feature_exit(self.host, inventory, {unit: "x.service"})
        self.assertEqual(1, len(observed))

    def test_permits_of_terminal_operations_are_reaped_before_the_bound_check(self):
        self.store.record_operation(attempt("failed", operation=FINISHED))
        evidence = replace(self.closure, operation_id=FINISHED)
        permits = self.store.runtime / "permits"
        for number in range(admission.MAX_PERMITS):
            directory = permits / str(uuid.UUID(int=100 + number, version=4))
            admission.protected_directory(self.host, directory, 0o700)
            if number % 4 == 0:
                continue
            c.atomic_json(directory / "closure.json", c.record_document(evidence), mode=0o600)
            (directory / "unit.claim").write_text("x")
            if number % 4 == 1:
                self.store._write(directory / "permit.json", replace(self.permit, id=directory.name, operation_id=FINISHED))
        self.assertEqual(128, len(list(permits.iterdir())))
        self.store.issue_permit(self.permit, self.closure)
        self.assertEqual([PERMIT], sorted(path.name for path in permits.iterdir()))

    def test_permits_that_may_still_validate_or_are_selected_stay(self):
        self.store.record_operation(attempt("failed", operation=FINISHED))
        permits = self.store.runtime / "permits"
        kept = {}
        for name, evidence in (("unknown", replace(self.closure, operation_id=UNKNOWN)),
                               ("running", self.closure), ("active", replace(self.closure, operation_id=FINISHED))):
            directory = permits / str(uuid.uuid4())
            admission.protected_directory(self.host, directory, 0o700)
            c.atomic_json(directory / "closure.json", c.record_document(evidence), mode=0o600)
            kept[name] = directory
        c.atomic_write(self.store.runtime / "active-permit", kept["active"].name, mode=0o600)
        self.store.issue_permit(self.permit, self.closure)
        self.assertTrue(all(path.exists() for path in kept.values()))

    def test_full_set_of_unfinished_permits_refuses_with_the_way_out(self):
        permits = self.store.runtime / "permits"
        for number in range(admission.MAX_PERMITS):
            directory = permits / str(uuid.UUID(int=100 + number, version=4))
            admission.protected_directory(self.host, directory, 0o700)
            c.atomic_json(directory / "closure.json", c.record_document(replace(self.closure, operation_id=UNKNOWN)), mode=0o600)
        with self.assertRaises(c.DeployError) as raised:
            self.store.issue_permit(self.permit, self.closure)
        self.assertEqual("admission_retained", raised.exception.code)
        self.assertIn("ACTION=reconcile", raised.exception.detail)
        self.assertEqual(128, len(list(permits.iterdir())))

    def inventory(self, **roles):
        return SimpleNamespace(roles=roles or {"http": object()}, resolution=self.resolution)

    def test_preflight_refuses_each_bound_before_any_write(self):
        import topology
        self.commit()
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        executable = MagicMock(spec=topology.ExecutableRole)
        def forbidden(*args, **kwargs):
            raise AssertionError("preflight wrote")
        for label, build, code, roles in (
                ("receipts", lambda: [self.seed_receipt(n, alive=True) for n in range(1, 65)], "admission_retained", {"http": object()}),
                ("views", lambda: [self.view_directory(n) or self.seed_receipt(n, alive=True) for n in range(1, 33)],
                 "service_preparation_retained", {"http": executable}),
                ("malformed", lambda: (self.store.runtime / "admitted/http").mkdir(parents=True) or
                 (self.store.runtime / "admitted/http" / (self.ident(1) + ".json")).write_text("{}"),
                 "admission_journal", {"http": object()})):
            with self.subTest(label):
                self.reset_records()
                build()
                with patch.object(admission.AdmissionStore, "_write", forbidden), patch.object(Path, "unlink", forbidden), \
                        patch.object(admission.shutil, "rmtree", MagicMock(side_effect=forbidden)), \
                        patch.object(admission.os, "rename", forbidden), patch.object(c, "atomic_json", forbidden):
                    with self.assertRaises(c.DeployError) as raised:
                        self.store.require_start_capacity(self.inventory(**roles), {unit})
                self.assertEqual(code, raised.exception.code)
                self.assertIn("nothing was stopped" if label != "malformed" else "boot", raised.exception.detail)

    def test_preflight_passes_when_everything_at_the_bound_is_reapable(self):
        import topology
        self.commit()
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        for number in range(1, 65):
            self.seed_receipt(number)
        for number in range(1, 33):
            self.view_directory(number)
        self.store.require_start_capacity(self.inventory(http=MagicMock(spec=topology.ExecutableRole)), {unit})
        self.assertEqual(64, len(self.receipts()))

    def test_preflight_counts_views_of_the_next_resolution_base_only(self):
        import topology
        self.commit()
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        for number in range(1, 33):
            self.seed_receipt(number, alive=True)
            self.view_directory(number, resolution=OLD_RESOLUTION)
        self.store.require_start_capacity(self.inventory(http=MagicMock(spec=topology.ExecutableRole)), {unit})

    def test_preflight_refuses_permit_bound_and_a_new_cleanup_owner_at_its_bound(self):
        self.commit()
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        permits = self.store.runtime / "permits"
        for number in range(admission.MAX_PERMITS):
            directory = permits / str(uuid.UUID(int=100 + number, version=4))
            admission.protected_directory(self.host, directory, 0o700)
            c.atomic_json(directory / "closure.json", c.record_document(replace(self.closure, operation_id=UNKNOWN)), mode=0o600)
        self.assert_denied(lambda: self.store.require_start_capacity(self.inventory(), {unit}), "admission_retained")
        self.store.require_start_capacity(self.inventory(), set())
        shutil.rmtree(permits)
        owners = self.store.durable / "cleanup"
        owners.mkdir(parents=True, exist_ok=True)
        for number in range(1024):
            operation = str(uuid.UUID(int=5000 + number, version=4))
            (owners / (operation + ".json")).write_text(json.dumps(
                {"schema": 1, "operation_id": operation, "invocation_id": "0" * 32, "status": "complete"}))
        self.store.require_start_capacity(self.inventory(), {unit})
        self.assert_denied(lambda: self.store.require_start_capacity(self.inventory(), {unit}, new_cleanup_owner=True), "operation_cleanup")

    def test_use_counts_exactly_what_the_reaper_would_leave(self):
        import topology
        self.commit()
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        inventory = SimpleNamespace(units={unit: "x.service"}, roles={"http": object()}, resolution=self.resolution)
        for number in (1, 2, 3):
            self.seed_receipt(number)
            self.view_directory(number)
        self.seed_receipt(4, alive=True)
        self.view_directory(4)
        self.seed_receipt(5)
        self.point_current(5)
        self.seed_receipt(6)
        self.view_directory(6, prefix=".reaping-")
        self.seed_pin(7)
        block = admission.use(self.host, INSTANCE, inventory)["units"]["http"]
        self.assertEqual({"used": 2, "reclaimable": 4, "bound": 64}, block["receipts"])
        self.assertEqual({"used": 2, "reclaimable": 4, "bound": 32}, block["views"])
        self.alive(1900, self.ident(900))
        self.store.admit(self.newcomer())
        after = admission.use(self.host, INSTANCE, inventory)["units"]["http"]
        self.assertEqual({"used": 3, "reclaimable": 0, "bound": 64}, after["receipts"])
        self.assertEqual(sorted(self.ident(n) + ".json" for n in (4, 5, 900)), self.receipts())
        self.assertEqual({"used": 2, "reclaimable": 0, "bound": 32}, after["views"])

    def test_use_counts_malformed_entries_as_held_and_flags_high_use(self):
        self.commit()
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        inventory = SimpleNamespace(units={unit: "x.service"}, resolution=self.resolution)
        for number in range(1, 48):
            self.seed_receipt(number, alive=True)
        report = admission.use(self.host, INSTANCE, inventory)
        self.assertEqual([], admission.use_high(report))
        self.seed_receipt(48, alive=True)
        (self.store.runtime / "admitted/http" / (self.ident(49) + ".json")).write_text("{}")
        report = admission.use(self.host, INSTANCE, inventory)
        self.assertEqual(49, report["units"]["http"]["receipts"]["used"])
        self.assertEqual(["http receipts: 49 of 64"], admission.use_high(report))

    def test_high_use_is_exactly_three_quarters_of_each_bound(self):
        def block(**used):
            unit = {"receipts": admission._block(used.get("receipts", 0), 0, 64), "views": admission._block(used.get("views", 0), 0, 32)}
            return {"units": {"relay": unit}, "permits": admission._block(used.get("permits", 0), 0, 128),
                    "operations": admission._block(used.get("operations", 0), 0, 1024),
                    "cleanup_owners": admission._block(used.get("cleanup_owners", 0), 0, 1024)}
        for name, bound in (("receipts", 64), ("views", 32), ("permits", 128), ("operations", 1024), ("cleanup_owners", 1024)):
            with self.subTest(name):
                threshold = bound * 3 // 4
                self.assertEqual([], admission.use_high(block(**{name: threshold - 1})))
                self.assertEqual(1, len(admission.use_high(block(**{name: threshold}))))
        self.assertEqual((48, 24, 96, 768), (64 * 3 // 4, 32 * 3 // 4, 128 * 3 // 4, 1024 * 3 // 4))

    def test_entries_that_vanish_between_listing_and_classification_never_refuse_the_preflight(self):
        import topology
        self.commit()
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        self.seed_receipt(1)
        self.view_directory(1)
        listing = admission._entries
        ghosts = ("a" * 32, "b" * 32 + ".json", ".tmp-partial", str(uuid.UUID(int=77, version=4)))
        def listed(directory):
            return [*listing(directory), *(directory / name for name in ghosts)]
        with patch.object(admission, "_entries", listed):
            self.store.require_start_capacity(self.inventory(http=MagicMock(spec=topology.ExecutableRole)), {unit})
            self.store.reap_exited(self.newcomer())
            self.assertEqual(1, len(admission.use(self.host, INSTANCE, SimpleNamespace(
                units={unit: "x"}, resolution=self.resolution))["units"]))

    def test_a_stop_without_starts_never_reads_cleanup_owners_or_operations(self):
        self.commit()
        owners = self.store.durable / "cleanup"
        owners.mkdir(parents=True, exist_ok=True)
        (owners / "garbage.json").write_text("{not json")
        self.store.require_start_capacity(self.inventory(), set())
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        self.assert_denied(lambda: self.store.require_start_capacity(self.inventory(), {unit}, new_cleanup_owner=True))
        shutil.rmtree(self.store.durable / "operations")
        self.store.require_start_capacity(self.inventory(), set())

    def test_the_reap_runs_before_authorization_so_a_refused_start_still_frees_records(self):
        self.commit()
        for number in range(1, 5):
            self.seed_receipt(number)
        with patch.object(admission.AdmissionStore, "_authorize", side_effect=c.DeployError("admission_denied", "held")):
            self.assert_denied(lambda: self.store.admit(self.newcomer()), "admission_denied")
        self.assertEqual([], self.receipts())

    def test_built_in_roles_are_not_checked_against_the_view_bound(self):
        import topology
        self.commit()
        unit = c.UnitIdentity(INSTANCE, "http", 1)
        for number in range(1, 33):
            self.seed_receipt(number, alive=True)
            self.view_directory(number)
        self.store.require_start_capacity(self.inventory(http=object()), {unit})
        self.assert_denied(lambda: self.store.require_start_capacity(
            self.inventory(http=MagicMock(spec=topology.ExecutableRole)), {unit}), "service_preparation_retained")

    def test_more_entries_than_the_inventory_bound_refuse_with_the_journal_code(self):
        self.commit()
        for number in range(1, 5):
            self.seed_receipt(number, alive=True)
        with patch.object(admission, "MAX_ENTRIES", 3):
            self.assert_denied(lambda: self.store.admit(self.newcomer()), "admission_journal")
            self.assert_denied(lambda: self.store.require_start_capacity(
                self.inventory(), {c.UnitIdentity(INSTANCE, "http", 1)}), "admission_journal")

    def test_pins_path_matches_the_trampoline(self):
        source = (Path(__file__).resolve().parents[1] / "server/runtime_v1.py").read_text()
        self.assertEqual(admission.RUNTIME_PINS, re.search(r'^PINS = Path\("([^"]+)"\)$', source, re.M).group(1))


if __name__ == "__main__":
    unittest.main()
