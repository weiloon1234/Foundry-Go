"""Deploy-tool parsing of the migration output that Go emits."""
import copy
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from contracts import DeployError
from host import Host, Paths
import release as current
from release_output import documents


class MigrationStatusTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.outputs = documents()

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

    def failed_run(self, stdout):
        """The migrate command prints its report and then ends with a failure."""
        result = subprocess.CompletedProcess(["runuser"], 1, stdout if isinstance(stdout, str) else json.dumps(stdout), "stderr-canary")
        with tempfile.TemporaryDirectory() as root, patch.object(current, "app", return_value=result), self.assertRaises(DeployError) as failure:
            current.migrate(Host(Paths(Path(root))), None, None)
        return failure.exception.code, failure.exception.detail

    def test_a_failed_run_names_its_migration_and_the_reason_of_the_database(self):
        for name, outcome, applied in (("refused-statement", "failed at statement 2: SQLSTATE 42P07 duplicate_table", 1),
                                       ("code-of-a-trigger", "failed at statement 1: query_failed", 0),
                                       ("lost-commit", "has an unknown outcome: commit_unknown", 0), ("no-reason", "failed", 0)):
            with self.subTest(name=name):
                self.assertEqual(("migration_failed", f"Migration app/0002_orders {outcome}. Migrations of this deploy that stay applied: {applied}. "
                                  "The PostgreSQL log on the server has the full error."), self.failed_run(self.outputs[name]))

    def test_a_failed_run_without_a_safe_report_keeps_the_general_error(self):
        report = self.outputs["refused-statement"]
        target = report["targets"][0]
        for unnamed in ("", "log line\n{}", [], {}, {"targets": []}, {"targets": ["x"]}, {"targets": [{**target, "interrupted": None}]},
                        {"targets": [{**target, "interrupted": {"origin": "app"}}]},
                        {"targets": [{**target, "interrupted": {"origin": "app", "id": "secret\nvalue"}}]},
                        {"targets": [{**target, "failure": {**target["failure"], "sqlstate": "42P07\n"}}]},
                        {"targets": [{**target, "failure": {**target["failure"], "condition": None}}]},
                        {"targets": [{**target, "failure": {"code": ["query_failed"]}}]},
                        {"targets": [{**target, "failure": {**target["failure"], "statement": "2"}}]}, {"targets": [{**target, "failure": "x"}]}):
            with self.subTest(unnamed=unnamed):
                code, detail = self.failed_run(unnamed)
                self.assertEqual("command_failed", code)
                self.assertNotIn("canary", detail)

    def test_a_complete_run_reports_nothing(self):
        with patch.object(current, "app", return_value=subprocess.CompletedProcess(["runuser"], 0, "", "")) as run:
            self.assertIsNone(current.migrate(Host(Paths(Path("/unused"))), None, None))
        self.assertEqual("migrate", run.call_args.args[3])

    def test_real_history_conflicts_still_require_reconciliation(self):
        for state in ("changed", "missing_definition", "incomplete", "pending_feature_disabled"):
            document = copy.deepcopy(self.outputs["enabled-only"])
            document["targets"][0]["migrations"][0]["state"] = state
            with self.subTest(state=state), patch.object(current, "app", return_value=subprocess.CompletedProcess([], 0, json.dumps(document))), self.assertRaises(DeployError):
                current.migration_status(None, None, None)
