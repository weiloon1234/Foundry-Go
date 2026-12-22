"""Deploy-tool parsing of Go-emitted disabled-feature migration status."""
import copy
import json
import subprocess
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from contracts import DeployError
import release as current


class MigrationStatusTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        root = Path(__file__).resolve().parents[3]
        result = subprocess.run(["go", "run", "./tools/deploy/tests/fixtures/migration-status"],
                                cwd=root, check=True, text=True, capture_output=True, timeout=120)
        cls.outputs = json.loads(result.stdout)

    def test_current_parser_reports_disabled_entries_without_pending_work(self):
        for name in ("enabled-only", "disabled-applied", "disabled-pending"):
            document = self.outputs[name]
            with self.subTest(name=name), patch.object(current, "app", return_value=subprocess.CompletedProcess([], 0, json.dumps(document))):
                report = current.migration_report(None, None, None)
                self.assertEqual(current.migration_status(None, None, None), name == "enabled-only")
                self.assertEqual(report["pending"], name == "enabled-only")
                expected = [{"key": {"origin": "feature", "id": "001"}, "state": "pending_feature_disabled"}] if name == "disabled-pending" else []
                self.assertEqual(report["targets"], [{"schema": "public", "disabled_pending": expected}])

    def test_disabled_details_are_validated_and_public_projection_omits_extra_data(self):
        document = copy.deepcopy(self.outputs["disabled-pending"])
        row = document["targets"][0]["disabled_pending"][0]
        row["private"] = "never-report-this"
        with patch.object(current, "app", return_value=subprocess.CompletedProcess([], 0, json.dumps(document))):
            self.assertNotIn("never-report-this", json.dumps(current.migration_report(None, None, None)))
        for invalid in (None, {}, [{"state": "applied"}], [{"key": {"origin": "feature", "id": "secret\nvalue"}, "state": "pending_feature_disabled"}]):
            document["targets"][0]["disabled_pending"] = invalid
            with self.subTest(invalid=invalid), patch.object(current, "app", return_value=subprocess.CompletedProcess([], 0, json.dumps(document))), self.assertRaises(DeployError):
                current.migration_status(None, None, None)

    def test_a_history_that_the_release_does_not_fit_names_its_migrations(self):
        """The status command prints this report and then ends with a failure."""
        for name, text in (("unknown-applied", "The database has migrations that this release does not contain: feature/001. "
                                               "Deploy a release that contains them."),
                           ("changed-applied", "This release changes migrations that the database has already applied: feature/001. "
                                               "Keep them as they were applied, and put the change in a new migration.")):
            result = subprocess.CompletedProcess([], 1, json.dumps(self.outputs[name]), "conflict")
            with self.subTest(name=name), patch.object(current, "app", return_value=result), self.assertRaises(DeployError) as refusal:
                current.migration_report(None, None, None)
            self.assertEqual((refusal.exception.code, refusal.exception.detail), ("migration_reconciliation", text))
        document = copy.deepcopy(self.outputs["unknown-applied"])
        problem = document["targets"][0]["problems"][0]
        document["targets"][0]["problems"] = [{**problem, "key": {**problem["key"], "id": f"{number:03}"}} for number in range(1, 8)]
        with self.assertRaisesRegex(DeployError, r"feature/001, .*feature/005, …\. Deploy"):
            current._validate_migration_document(json.dumps(document))
        for unnamed in ({**problem, "key": {**problem["key"], "id": "secret\nvalue"}}, {**problem, "code": ["definition_missing"]},
                        {**problem, "code": "reconciliation_required"}, "definition_missing"):
            document["targets"][0]["problems"] = [unnamed]
            with self.subTest(unnamed=unnamed), self.assertRaisesRegex(DeployError, "inspect artisan migrate:status"):
                current._validate_migration_document(json.dumps(document))

    def test_real_history_conflicts_still_require_reconciliation(self):
        for state in ("changed", "missing_definition", "incomplete", "pending_feature_disabled"):
            document = copy.deepcopy(self.outputs["enabled-only"])
            document["targets"][0]["migrations"][0]["state"] = state
            with self.subTest(state=state), patch.object(current, "app", return_value=subprocess.CompletedProcess([], 0, json.dumps(document))), self.assertRaises(DeployError):
                current.migration_status(None, None, None)
