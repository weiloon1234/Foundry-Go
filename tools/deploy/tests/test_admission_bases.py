"""Old resolution bases under /run are removed by the start reaper, never one a live record names."""
from dataclasses import replace
import errno
import os
import shutil
import sys
import unittest
import uuid
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
import admission
import contracts as c
from services import ServicePaths
import test_admission
from test_host_capabilities import CURRENT, INSTANCE, OLD


def resolution_id(number):
    return str(uuid.UUID(int=500 + number, version=4))


class BaseReaperTests(test_admission.AdmissionTests):
    def unit(self, role="http"):
        return c.UnitIdentity(INSTANCE, role, 1)

    def base(self, resolution, role="http"):
        return self.host.paths.p(ServicePaths.for_unit(self.unit(role), resolution).base)

    def skeleton(self, resolution, role="http"):
        """A dead base: no receipt, no view of a live invocation."""
        directory = self.base(resolution, role)
        admission.protected_directory(self.host, directory / "invocations")
        admission.protected_directory(self.host, directory / "view/config")
        admission.protected_directory(self.host, directory / "view/data")
        return directory

    def retain(self, resolution, origin, role="http"):
        record = {"resolution_id": origin, "unit_spec_sha256": "0" * 64,
                  "invocation": None, "closure": c.record_document(self.closure)}
        path = self.store.durable / "retained" / (resolution + ".json")
        admission.protected_directory(self.host, path.parent, 0o700)
        c.atomic_json(path, {"deployment_sha256": self.resolution.deployment_sha256,
                             "roles": {role: record}}, mode=0o600)

    def test_old_resolution_base_is_removed_when_nothing_alive_names_it(self):
        self.commit()
        old = self.skeleton(resolution_id(1))
        self.seed_receipt(1)
        self.view_directory(1, resolution=resolution_id(2))
        gone_view = self.base(resolution_id(2))
        self.store.admit(self.newcomer())
        self.assertFalse(old.exists())
        self.assertFalse(old.parent.exists())
        self.assertFalse(gone_view.exists())
        self.assertFalse(gone_view.parent.exists())

    def test_base_stays_for_the_calling_the_selected_an_origin_and_a_live_invocation(self):
        self.commit()
        for resolution in (resolution_id(10), CURRENT, resolution_id(11), resolution_id(12),
                           resolution_id(13), resolution_id(14)):
            self.skeleton(resolution)
        self.retain(CURRENT, resolution_id(11))
        self.retain(OLD, resolution_id(12))
        self.seed_receipt(1, alive=True)
        live = self.view_directory(1, resolution=resolution_id(13))
        receipt = replace(self.invocation(2, alive=True), resolution_id=resolution_id(14))
        self.store._write(self.store._receipt(receipt), receipt)
        self.store.admit(self.newcomer())
        for name, resolution in (("selected", CURRENT),
                                 ("selected origin", resolution_id(11)), ("previous origin", resolution_id(12)),
                                 ("live view", resolution_id(13)), ("live receipt", resolution_id(14))):
            with self.subTest(name):
                self.assertTrue(self.base(resolution).exists())
        self.assertTrue(live.exists())

    def test_the_calling_resolution_is_kept_whatever_authorization_says(self):
        self.commit()
        own = resolution_id(10)
        base, other, selected = self.skeleton(own), self.skeleton(resolution_id(11)), self.skeleton(CURRENT)
        calling = replace(self.newcomer(), resolution_id=own)
        with patch.object(self.store, "_authorize", return_value=self.resolution):
            self.store.admit(calling)
        self.assertTrue(base.exists() and selected.exists())
        self.assertFalse(other.exists())

    def test_each_keep_rule_alone_decides(self):
        # Each case would remove its base if only its own rule were dropped.
        for name, origin_of, expected in (("selected origin", CURRENT, True), ("previous origin", OLD, True),
                                          ("other record", resolution_id(99), False)):
            with self.subTest(name):
                self.commit_once()
                self.reset_records()
                shutil.rmtree(self.store.durable / "retained", ignore_errors=True)
                dead = self.skeleton(resolution_id(20))
                self.retain(origin_of, resolution_id(20))
                self.store.admit(self.newcomer())
                self.assertEqual(expected, dead.exists())

    def test_a_kept_record_names_its_resolution_even_without_a_view(self):
        self.commit()
        self.seed_receipt(1, alive=True)
        record = replace(self.invocation(1), resolution_id=resolution_id(30))
        self.store._write(self.store._receipt(record), record)
        base = self.skeleton(resolution_id(30))
        self.store.admit(self.newcomer())
        self.assertTrue(base.exists())

    def test_a_pin_names_its_resolution(self):
        self.commit()
        self.seed_pin(1, alive=True)
        path = self.pin_path(1)
        os.chmod(path, 0o644)
        pinned = replace(self.invocation(1), resolution_id=resolution_id(31))
        c.atomic_json(path, {"helper": c.record_document(pinned), "launch_file": "/launch.json"}, mode=0o444)
        base = self.skeleton(resolution_id(31))
        self.store.admit(self.newcomer())
        self.assertTrue(base.exists())

    def test_resolution_directory_goes_only_when_empty(self):
        self.commit()
        first = self.skeleton(resolution_id(40))
        sibling = self.base(resolution_id(40), "relay")
        admission.protected_directory(self.host, sibling / "invocations")
        self.store.admit(self.newcomer())
        self.assertFalse(first.exists())
        self.assertTrue(sibling.exists())
        self.assertTrue(first.parent.exists())
        shutil.rmtree(sibling)
        self.skeleton(resolution_id(40))
        self.store.admit(self.newcomer(901))
        self.assertFalse(first.parent.exists())

    def test_other_rmdir_failures_are_warned_not_swallowed(self):
        self.commit()
        base = self.skeleton(resolution_id(42))
        real = os.rmdir
        def refuse(path, *args, **kwargs):
            if Path(path) == base.parent:
                raise OSError(errno.EACCES, "injected")
            return real(path, *args, **kwargs)
        with patch.object(admission.os, "rmdir", refuse), patch.object(admission, "_warn") as warn:
            self.store.admit(self.newcomer())
        self.assertIn("admission_bases_kept", warn.call_args[0][0])
        self.assertEqual(1, len(self.receipts()))

    def test_partial_base_removal_is_accepted_at_every_prefix(self):
        self.commit()
        full = self.skeleton(resolution_id(50))
        names = sorted(str(p.relative_to(full)) for p in full.rglob("*"))
        shutil.rmtree(full)
        # Every prefix of the removal order of a base: top-down removal leaves any subset of its subdirectories.
        for count in range(len(names) + 1):
            with self.subTest(removed=count):
                base = self.skeleton(resolution_id(50))
                for name in sorted(names, key=lambda n: -len(n))[:count]:
                    target = base / name
                    if target.exists() and not any(target.iterdir()):
                        target.rmdir()
                self.store.admit(self.newcomer(900 + count))
                self.assertFalse(base.exists())
                self.readers_accept(self.newcomer(900 + count))

    def test_partial_base_without_invocations_or_current_is_finished(self):
        self.commit()
        base = self.skeleton(resolution_id(51))
        shutil.rmtree(base / "invocations")
        (base / "current").symlink_to("invocations/" + self.ident(1))
        self.store.admit(self.newcomer())
        self.assertFalse(base.exists())

    def test_a_failed_removal_never_fails_the_admit_and_the_next_one_finishes(self):
        self.commit()
        base = self.skeleton(resolution_id(52))
        with patch.object(admission.shutil, "rmtree", side_effect=OSError("injected")), \
                patch.object(admission, "_warn") as warn:
            self.store.admit(self.newcomer())
        self.assertIn("admission_bases_kept", warn.call_args[0][0])
        self.assertTrue(base.exists())
        self.store.admit(self.newcomer(901))
        self.assertFalse(base.exists())

    def test_at_most_64_bases_per_admit(self):
        self.commit()
        bases = [self.skeleton(resolution_id(100 + n)) for n in range(70)]
        self.store.admit(self.newcomer())
        self.assertEqual(6, sum(base.exists() for base in bases))
        self.store.admit(self.newcomer(901))
        self.assertFalse(any(base.exists() for base in bases))

    def test_nothing_is_removed_when_symlink_safe_removal_is_unavailable(self):
        self.commit()
        base = self.skeleton(resolution_id(60))
        with patch.object(admission, "views_removable", return_value=False):
            self.store.admit(self.newcomer())
        self.assertTrue(base.exists())

    def test_a_symlink_named_like_a_resolution_is_never_followed(self):
        self.commit()
        outside = self.host.paths.p("/elsewhere")
        victim = outside / "http" / "invocations"
        admission.protected_directory(self.host, victim)
        root = self.host.paths.p("/run/foundry/services") / INSTANCE
        admission.protected_directory(self.host, root)
        (root / resolution_id(61)).symlink_to(outside)
        with self.assertRaises(c.DeployError):
            self.store.admit(self.newcomer())
        self.assertTrue(victim.exists())

    def test_a_tampered_previous_record_keeps_every_base_and_does_not_fail_the_admit(self):
        self.commit()
        base = self.skeleton(resolution_id(62))
        path = self.store.durable / "retained" / (OLD + ".json")
        admission.protected_directory(self.host, path.parent, 0o700)
        path.write_text("[]")
        with patch.object(admission, "_warn") as warn:
            self.store.admit(self.newcomer())
        self.assertIn("admission_bases_kept", warn.call_args[0][0])
        self.assertTrue(base.exists())
        self.assertEqual(1, len(self.receipts()))


# The fixture's own tests run in test_admission; a non-callable attribute keeps the loader from collecting them here.
for _name in [n for n in dir(test_admission.AdmissionTests) if n.startswith("test_")]:
    setattr(BaseReaperTests, _name, None)

if __name__ == "__main__":
    unittest.main()
