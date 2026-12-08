"""A feature activation proves cloud storage the way a standard deployment does."""
from pathlib import Path
import sys
import uuid
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import contracts as c
import release
from contracts import storage_bindings
from test_contracts import storage_fixture
import test_feature_wiring as wiring


class FeatureStorageProbeTests(wiring.FeatureWiringFixture):
    def bound_instance(self):
        self.build_archive(independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        first = self.version
        registry, entry = self.host.require_identity(self.project, self.profile)
        entry["storage_bindings"] = storage_bindings(storage_fixture("old/"))
        self.host.write_registry(registry)
        self.build_archive(independent=True, version="20261115T000000Z-abcdef12")
        return first

    def test_failed_probe_refuses_activation_before_anything_switches(self):
        first = self.bound_instance()
        failure = c.DeployError("storage_probe_failed", "storage outage")
        with patch.object(release, "probe_storage", side_effect=failure), self.assertRaises(c.DeployError) as raised:
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertEqual("storage_probe_failed", raised.exception.code)
        self.assertEqual(first, self.request("status")["live_version"])

    def test_rollback_never_probes_cloud_storage(self):
        first = self.bound_instance()
        with patch.object(release, "probe_storage"):
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        with patch.object(release, "probe_storage", side_effect=AssertionError("rollback must not probe")) as probe:
            arguments = {"target": first, "expected_current": self.request("status")["live_version"], "operation_id": str(uuid.uuid4())}
            reviewed = self.request("release-plan", **arguments)
            self.request("rollback", **arguments, plan_token=reviewed["plan_token"])
        probe.assert_not_called()

    def test_activation_probes_cloud_storage_before_switching_the_release(self):
        self.bound_instance()
        with patch.object(release, "probe_storage") as probe:
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        probe.assert_called_once()
