"""Release review and restore routing at the manager's JSON boundary."""
from contextlib import redirect_stdout
import io
from itertools import product
import json
import sys
from unittest.mock import patch
import uuid

import test_feature_wiring as wiring
import contracts


# why: These release-plan results were recorded from the generation-20 manager at 7e8a88dd.
# (archive, non-null target, non-null expected_current): (action or refusal, carries expected_current, has token)
GENERATION_20_REVIEWS = {
    (False, False, False): ("host_operation_failed", False, False),
    (False, False, True):  ("host_operation_failed", False, False),
    (False, True,  False): ("stale_current",         False, False),
    (False, True,  True):  ("rollback",              True,  True),
    (True,  False, False): ("activate",              False, True),
    (True,  False, True):  ("activate",              True,  True),
    (True,  True,  False): ("stale_current",         False, False),
    (True,  True,  True):  ("invalid_rollback",      False, False),
}


class ReleaseReviewDispatchTests(wiring.FeatureWiringFixture):
    def wire_request(self, action, request):
        stdin = io.TextIOWrapper(io.BytesIO(json.dumps(request).encode()))
        with stdin, patch.object(sys, "stdin", stdin), patch.object(sys, "argv", ["manage", action]), \
                patch.object(wiring.manager, "Host", return_value=self.host), redirect_stdout(io.StringIO()) as stdout:
            wiring.manager.main()
        return json.loads(stdout.getvalue())

    def test_archive_target_expected_current_and_restore_truth_table(self):
        topology = self.topology.projection()
        bootstrap = self.request("bootstrap-plan", topology=topology)
        self.request("bootstrap-apply", topology=topology, plan_token=bootstrap["plan_token"], confirm=True)
        archive = {"archive": str(self.archive), "archive_sha256": contracts.digest(self.archive)}
        self.profile = self.request("activate", **archive)["profile_update"]
        current = self.version
        self.build_archive(version="20261116T000000Z-abcdef12")
        archive["archive_sha256"] = contracts.digest(self.archive)
        self.request("release-plan", operation_id=str(uuid.uuid4()), **archive)

        for generation, action, present, target, expected in product(
                (20, 21), ("release-plan", "restore"), (False, True), ("omitted", "null", "version"), (False, True)):
            with self.subTest(generation=generation, action=action, archive=present, target=target, expected=expected):
                request = {**self.envelope, "client": {"generation": generation},
                           "project": self.project, "profile": self.profile, "operation_id": str(uuid.uuid4())}
                if present:
                    request.update(archive)
                if target != "omitted":
                    request["target"] = self.version if target == "version" else None
                if expected:
                    request["expected_current"] = current
                reply = self.wire_request(action, request)
                if action == "restore":
                    if generation == 20:
                        self.assertEqual(reply["error"]["code"], "client_too_old")
                    elif present and target == "version" and expected:
                        self.assertEqual(reply, {"ok": True})
                    else:
                        self.assertEqual(reply["error"]["code"], "invalid_request")
                    continue

                outcome, carries_current, has_token = GENERATION_20_REVIEWS[present, target == "version", expected]
                if present and target == "version":
                    outcome = "invalid_request"  # Archive and rollback target are explicitly incompatible.
                elif generation == 21 and target == "version" and not expected:
                    outcome = "invalid_rollback"  # Generation 21 validates both rollback versions at dispatch.
                self.assertEqual("plan_token" in reply, has_token)
                if has_token:
                    self.assertIs(reply["ok"], True)
                    self.assertTrue(reply["plan_token"])
                    self.assertEqual((reply["action"], reply["release"]), (outcome, self.version))
                    self.assertEqual(reply["expected_current"], current if carries_current else None)
                else:
                    self.assertEqual(reply["error"]["code"], outcome)
                    self.assertNotIn("expected_current", reply)
