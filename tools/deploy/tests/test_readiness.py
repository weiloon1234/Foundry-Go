"""Concurrent readiness observations and cancellation of owned blocking I/O."""
from collections import Counter
from contextlib import ExitStack
from dataclasses import replace
from pathlib import Path
import sys
import subprocess
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import contracts as c
from host import Host, Paths, current_observation
import host as host_module
from timing_support import Checkpoints, ManualClock, readiness_clock
import release
import services
from test_copies import numbered_inventory

SERVICE = release.service


class ReadinessTests(unittest.TestCase):
    def fixture(self, count=1, clock=time):
        stack = self.enterContext(ExitStack())
        root = stack.enter_context(tempfile.TemporaryDirectory())
        host = Host(Paths(root))
        inventory, _, _ = numbered_inventory(count)
        inventory.resolution = replace(inventory.resolution, endpoints=())
        for name, spec in inventory.specs.items():
            path = host.paths.p(spec.executable)
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(b"native")
            path.chmod(0o755)
            inventory.specs[name] = replace(spec, executable_sha256=c.digest(path))
        started = clock.monotonic()
        observation = {"ActiveState": "active", "NRestarts": "0", "MainPID": "20",
                       "InvocationID": "a" * 32, "process": {"start": "42"},
                       "ExecMainStartTimestampMonotonic": str(int(started * 1_000_000))}
        stack.enter_context(patch.object(host, "read_registry", return_value={"instances": {}}))
        stack.enter_context(patch.object(release, "service", return_value=observation))
        stack.enter_context(patch.object(release, "_matches_executable", return_value=True))
        return host, inventory, started, observation

    def process_sample_scenario(self, *, changed=False, unavailable=False):
        host, inventory, started, observation = self.fixture()
        process = {"start": "42", "exe": "/selected"}
        samples = iter([process, None, {**process, "start": "99" if changed else "42"}])
        def sample(*args):
            return None if unavailable else next(samples, process)
        output = "\n".join(key + "=" + value for key, value in observation.items() if isinstance(value, str))
        with patch.object(host, "run", return_value=subprocess.CompletedProcess([], 0, output, "")), \
                patch.object(release, "service", wraps=SERVICE), patch.object(release, "_process", side_effect=sample), \
                patch.object(release, "STABILITY_SECONDS", 0), patch.object(services, "probe", return_value=True):
            return services.wait_ready_set(host, inventory, inventory.select(roles=("relay",)),
                                           time.monotonic() + (.1 if unavailable else 2))

    def test_readiness_retries_missing_process_sample_after_first_identity(self):
        self.assertTrue(self.process_sample_scenario())

    def test_readiness_still_refuses_changed_process_identity(self):
        self.assertFalse(self.process_sample_scenario(changed=True))

    def test_readiness_missing_process_identity_expires_at_deadline(self):
        self.assertFalse(self.process_sample_scenario(unavailable=True))

    def service_retry_fixture(self, *, denied=False):
        clock = ManualClock(start=0)
        self.enterContext(patch.object(release, "time", SimpleNamespace(monotonic=clock.monotonic, sleep=clock.advance)))
        self.enterContext(patch.object(release, "_process", return_value=None))
        self.enterContext(patch.object(release, "_sample_denied", side_effect=lambda host, pid: denied))
        response = subprocess.CompletedProcess([], 0, "LoadState=loaded\nActiveState=active\nMainPID=20\n", "")
        return clock, response

    def test_service_retry_timeout_returns_last_observation_within_budget(self):
        clock, response = self.service_retry_fixture()
        timeouts = []
        def run(args, **kwargs):
            timeouts.append(kwargs["timeout"])
            if len(timeouts) == 1:
                clock.advance(.1)
                return response
            clock.advance(kwargs["timeout"])
            raise c.DeployError("command_unavailable", "Retry timed out.")
        observed = release.service(SimpleNamespace(run=run), "foundry-test.service", timeout=.2)
        self.assertEqual(observed["MainPID"], "20")
        self.assertIsNone(observed["process"])
        self.assertEqual(timeouts[0], .2)
        self.assertEqual(len(timeouts), 2)
        self.assertAlmostEqual(timeouts[1], .05)
        self.assertLessEqual(clock.monotonic(), .2)

    def test_service_does_not_retry_after_sleep_exhausts_deadline(self):
        clock, response = self.service_retry_fixture()
        calls = []
        def run(args, **kwargs):
            calls.append(kwargs["timeout"])
            self.assertEqual(len(calls), 1)
            return response
        observed = release.service(SimpleNamespace(run=run), "foundry-test.service", timeout=.04)
        self.assertIsNone(observed["process"])
        self.assertEqual(calls, [.04])
        self.assertEqual(clock.monotonic(), .04)

    def test_service_does_not_repeat_a_sample_the_account_may_not_read(self):
        clock, response = self.service_retry_fixture(denied=True)
        calls = []
        def run(args, **kwargs):
            calls.append(args)
            return response
        observed = release.service(SimpleNamespace(run=run), "foundry-test.service", timeout=.2)
        self.assertIsNone(observed["process"])
        self.assertEqual((observed["ActiveState"], len(calls), clock.monotonic()), ("active", 1, 0))

    def test_only_a_refused_permission_ends_the_process_samples(self):
        with tempfile.TemporaryDirectory() as root:
            for error, denied in ((PermissionError(), True), (FileNotFoundError(), False), (None, False)):
                with self.subTest(error=type(error).__name__), patch.object(
                        release.os, "readlink", side_effect=error, return_value="/selected") as read:
                    self.assertIs(release._sample_denied(Host(Paths(root)), "20"), denied)
                    self.assertTrue(str(read.call_args.args[0]).endswith("/proc/20/exe"))

    def test_service_first_command_errors_still_raise(self):
        self.service_retry_fixture()
        error = c.DeployError("command_unavailable", "First command timed out.")
        def run(args, **kwargs):
            self.assertEqual(kwargs["timeout"], .2)
            raise error
        with self.assertRaises(c.DeployError) as caught:
            release.service(SimpleNamespace(run=run), "foundry-test.service", timeout=.2)
        self.assertIs(caught.exception, error)

    def test_service_retry_preserves_other_errors_and_operation_deadlines(self):
        for error in (c.DeployError("service_inspection", "Inspection failed."), host_module.OperationTimeout()):
            with self.subTest(error=type(error).__name__):
                clock, response = self.service_retry_fixture()
                calls = []
                def run(args, **kwargs):
                    calls.append(args)
                    if len(calls) == 1:
                        return response
                    raise error
                with self.assertRaises(type(error)) as caught:
                    release.service(SimpleNamespace(run=run), "foundry-test.service", timeout=.2)
                self.assertIs(caught.exception, error)

    def slow_peer_scenario(self, count):
        clock, checkpoints = ManualClock(), Checkpoints()
        host, inventory, started, observation = self.fixture(count, clock)
        relay = inventory.roles["relay"]
        inventory.roles["slow"] = replace(relay, common=replace(relay.common, name="slow"))
        slow_count = 16 if count == 128 else 1
        def rename(identity):
            if identity.role != "relay":
                return identity
            return c.UnitIdentity(identity.instance_id, "slow" if identity.ordinal <= slow_count else "relay",
                                  identity.ordinal if identity.ordinal <= slow_count else identity.ordinal - slow_count)
        inventory.units = {rename(name): unit for name, unit in inventory.units.items()}
        inventory.specs = {rename(name): replace(spec, identity=rename(name)) for name, spec in inventory.specs.items()}
        names = inventory.select(roles=("slow", "relay") if count == 128 else ("http", "slow"))
        slow = tuple(name for name in names if name.role == "slow")
        fast = tuple(name for name in names if name.role != "slow")
        calls, first, proved = {}, {}, {}
        active_commands, peak_commands = 0, 0
        lock = threading.Lock()
        inspection_wave = threading.Barrier(min(len(names), services.READINESS_INSPECTIONS))
        admitted = 0
        def spawn(*args, **kwargs):
            from unittest.mock import Mock
            nonlocal active_commands, peak_commands, admitted
            with lock:
                admitted += 1
                synchronize = admitted <= inspection_wave.parties
                active_commands += 1
                peak_commands = max(peak_commands, active_commands)
            def communicate(**kwargs):
                nonlocal active_commands
                try:
                    if synchronize:
                        inspection_wave.wait(10)
                    return "", ""
                finally:
                    with lock:
                        active_commands -= 1
            return Mock(returncode=0, communicate=communicate)
        def inspect(host, unit, **kwargs):
            host.run(["systemctl", "show", unit], timeout=5)
            return observation
        def probe(host, inventory, identity, deadline):
            calls[identity] = attempt = calls.get(identity, 0) + 1
            first.setdefault(identity, clock.monotonic() - started)
            if attempt == 2:
                self.assertEqual(current_observation().deadline, started + (30 if identity in slow else 10),
                                 "The first observation must not complete the stability proof")
            if identity in slow and attempt <= 2:
                checkpoints.hold((identity, attempt))
            elif identity in fast and attempt in (2, 3):
                if attempt == 3:
                    # A third observation must retain the peer beyond its original
                    # ten-second deadline only after its five-second proof.
                    proved[identity] = (clock.monotonic() - started, current_observation().deadline)
                checkpoints.hold((identity, attempt))
            return True
        def scenario():
            checkpoints.wait(*((name, 1) for name in slow), *((name, 2) for name in fast))
            self.assertEqual(set(first), set(names))
            self.assertEqual(set(first.values()), {0})
            clock.advance(6)
            checkpoints.release(*((name, 2) for name in fast))
            checkpoints.wait(*((name, 3) for name in fast))
            self.assertEqual(proved, {name: (6, started + 35) for name in fast})
            clock.advance(6)
            checkpoints.release(*((name, 1) for name in slow))
            checkpoints.wait(*((name, 2) for name in slow))
            clock.advance(6)
            # Subsequent health checks return immediately. Repeating the artificial
            # twelve-second stall can start a third probe before the group drains.
        def contract(role):
            return SimpleNamespace(timeout_seconds=30 if role.common.name == "slow" else 10, listener="unused")
        with patch.object(services, "time", clock), patch.object(host_module, "time", clock), \
                patch("host.subprocess.Popen", side_effect=spawn), patch("host.os.killpg"), \
                patch.object(release, "service", side_effect=inspect), \
                patch.object(services, "probe", side_effect=probe), \
                patch.object(services, "readiness_probe", side_effect=contract), \
                patch.object(release, "STABILITY_SECONDS", 5), checkpoints.drive(clock, scenario):
            self.assertTrue(services.wait_ready_set(host, inventory, names, started + 35, starting=names))
        self.assertEqual(len(proved), len(fast))
        self.assertEqual(peak_commands, min(len(names), services.READINESS_INSPECTIONS))
        self.assertEqual(active_commands, 0)

    def test_twelve_second_probe_does_not_expire_ten_second_peer(self):
        self.slow_peer_scenario(1)

    def test_sixteen_slow_probes_cannot_queue_112_short_deadlines(self):
        self.slow_peer_scenario(128)

    def test_specific_errors_survive_false_peer_and_follow_inventory_order(self):
        from host import current_observation
        clock = self.enterContext(readiness_clock(ManualClock()))
        host, inventory, started, observation = self.fixture(clock=clock)
        entered = threading.Barrier(3)
        completed = []
        def inspect(host, unit, **kwargs):
            entered.wait(10)
            if unit == inventory.units[inventory.identity("http")]:
                return {**observation, "ActiveState": "failed"}
            # Errors that finish during cancellation must still be collected.
            self.assertTrue(current_observation().cancelled.wait(10))
            identity = next(name for name, value in inventory.units.items() if value == unit)
            completed.append(identity.role)
            raise c.DeployError("confinement" if identity.role == "relay" else "inspection", identity.role + " proof failed")
        with patch.object(release, "service", side_effect=inspect), self.assertRaises(c.DeployError) as caught:
            services.wait_ready_set(host, inventory, reversed(inventory.units), started + 3, starting=inventory.units)
        self.assertEqual(set(completed), {"relay", "worker"})
        self.assertEqual(caught.exception.code, "confinement")
        self.assertIn("relay proof failed", caught.exception.detail)
        self.assertIn("worker proof failed", caught.exception.detail)
        self.assertLess(caught.exception.detail.index("relay"), caught.exception.detail.index("worker"))
        self.assertEqual([error.code for error in caught.exception.__cause__.exceptions], ["confinement", "inspection"])

    def test_128_sleeping_probes_are_fair_and_bounded(self):
        clock, checkpoints = ManualClock(), Checkpoints()
        host, inventory, started, _ = self.fixture(128, clock)
        import socket
        counts, active, peak, threads = {}, 0, 0, 0
        sockets = []
        lock = threading.Lock()
        def probe(host, inventory, identity, deadline):
            nonlocal active, peak, threads
            sock = socket.socket()
            with lock:
                sockets.append(sock)
                threads = max(threads, sum(t.name.startswith("foundry-ready") for t in threading.enumerate()))
                active += 1
                peak = max(peak, active)
                counts[identity] = attempt = counts.get(identity, 0) + 1
            try:
                if attempt <= 2:
                    checkpoints.hold((identity, attempt))
                return True
            finally:
                sock.close()
                with lock:
                    active -= 1
        def scenario():
            checkpoints.wait(*((name, 1) for name in inventory.units))
            checkpoints.release(*((name, 1) for name in inventory.units))
            checkpoints.wait(*((name, 2) for name in inventory.units))
            clock.advance(5)
        with patch.object(services, "time", clock), patch.object(host_module, "time", clock), \
                patch.object(services, "probe", side_effect=probe), \
                patch.object(services, "readiness_probe", return_value=None), \
                patch.object(release, "STABILITY_SECONDS", 5), checkpoints.drive(clock, scenario):
            self.assertTrue(services.wait_ready_set(host, inventory, inventory.units, started + 30, starting=inventory.units))
        self.assertEqual(set(counts), set(inventory.units))
        self.assertTrue(all(count >= 2 for count in counts.values()))
        self.assertEqual(peak, len(inventory.units))
        self.assertLessEqual(threads, len(inventory.units))
        self.assertLessEqual(threads, c.MAX_UNITS)
        self.assertTrue(all(sock.fileno() == -1 for sock in sockets))
        self.assertEqual(active, 0)
        self.assertFalse(any(t.name.startswith("foundry-ready") for t in threading.enumerate()))

    def test_selection_rejects_duplicates_and_more_than_the_unit_cap_before_spawning(self):
        host, inventory, started, _ = self.fixture()
        identity = inventory.identity("relay")
        for names in ((identity, identity), (identity,) * (c.MAX_UNITS + 1)):
            with self.subTest(count=len(names)), patch.object(services, "ThreadPoolExecutor") as pool:
                with self.assertRaises(c.DeployError):
                    services.wait_ready_set(host, inventory, names, started + 5)
                pool.assert_not_called()

    def test_failure_and_deadline_cancel_and_reap_probe_commands(self):
        import os
        for cause in ("peer_failure", "overall_deadline", "unit_deadline"):
            with self.subTest(cause=cause):
                clock = self.enterContext(readiness_clock(ManualClock()))
                checkpoints, fail_peer = Checkpoints(), threading.Event()
                returned = threading.Event()
                host, inventory, started, observation = self.fixture(clock=clock)
                pid_file = host.paths.root / "probe.pid"
                def inspect(host, unit, **kwargs):
                    if cause == "peer_failure" and unit == inventory.units[inventory.identity("http")] and fail_peer.is_set():
                        return {**observation, "ActiveState": "failed"}
                    return observation
                def probe(host, inventory, identity, deadline):
                    if identity.role == "relay":
                        host.run([sys.executable, "-c",
                            "import os, pathlib, signal; pathlib.Path(" + repr(str(pid_file)) + ").write_text(str(os.getpid())); print('ready', flush=True); signal.pause()"],
                            timeout=300)
                    return cause != "unit_deadline"
                def contract(role):
                    return SimpleNamespace(timeout_seconds=3 if cause == "unit_deadline" and role.common.name == "http" else 300,
                                           listener="unused")
                import subprocess
                processes = []
                spawn = subprocess.Popen
                def start(*args, **kwargs):
                    import select
                    process = spawn(*args, **kwargs)
                    processes.append(process)
                    self.assertTrue(select.select([process.stdout], [], [], 10)[0], 'Probe child did not start')
                    self.assertEqual(process.stdout.readline(), 'ready\n')
                    communicate = process.communicate
                    def blocked(**kwargs):
                        checkpoints.hold('communicating')
                        try:
                            return communicate(**kwargs)
                        finally:
                            returned.set()
                    process.communicate = blocked
                    return process
                def cancel():
                    checkpoints.wait('communicating')
                    self.assertTrue(pid_file.exists())
                    checkpoints.release('communicating')
                    if cause == 'peer_failure':
                        fail_peer.set()
                    else:
                        clock.advance(31 if cause == 'overall_deadline' else 4)
                    self.assertTrue(returned.wait(10), 'Cancellation waited for the native process timeout')
                with patch.object(subprocess, "Popen", side_effect=start), \
                        patch.object(release, "service", side_effect=inspect), \
                        patch.object(services, "probe", side_effect=probe), \
                        patch.object(services, "readiness_probe", side_effect=contract), \
                        patch.object(release, "STABILITY_SECONDS", 0), checkpoints.drive(clock, cancel):
                    selected = inventory.select(roles=("http", "relay"))
                    self.assertFalse(services.wait_ready_set(host, inventory, selected,
                                     started + (30 if cause == "overall_deadline" else 300), starting=selected))
                self.assertEqual(len(processes), 1)
                process = processes[0]
                self.assertIsNotNone(process.returncode)
                self.assertTrue(process.stdout.closed)
                self.assertTrue(process.stderr.closed)
                self.assertTrue(pid_file.exists())
                with self.assertRaises(ProcessLookupError):
                    os.kill(int(pid_file.read_text()), 0)
                self.assertFalse(any(t.name.startswith("foundry-ready") for t in threading.enumerate()))

    def test_deadline_closes_a_blocked_http_probe(self):
        import socket
        import topology
        for response in (b"", b"HTTP/1.1 200 OK\r\nContent-Length: 1000\r\nConnection: close\r\n\r\nx"):
            with self.subTest(waiting_for="headers" if not response else "body"):
                clock = self.enterContext(readiness_clock(ManualClock()))
                host, inventory, started, _ = self.fixture(clock=clock)
                listener = socket.socket()
                self.addCleanup(listener.close)
                listener.bind(("127.0.0.1", 0))
                listener.listen()
                accepted, finish, closed = threading.Event(), threading.Event(), threading.Event()
                def serve():
                    listener.settimeout(10)
                    connection, _ = listener.accept()
                    with connection:
                        connection.recv(8192)
                        if response:
                            connection.sendall(response)
                        accepted.set()
                        connection.settimeout(10)
                        # Hold the HTTP response indefinitely; cancellation must close
                        # this connection rather than waiting for the 30-second probe.
                        if connection.recv(1) == b"":
                            closed.set()
                        finish.wait(10)
                server = threading.Thread(target=serve)
                server.start()
                identity = inventory.identity("relay")
                inventory.roles["relay"] = replace(inventory.roles["relay"], readiness=topology.Probe("http", "control", 30, "/", 200, None))
                port = listener.getsockname()[1]
                inventory.resolution = replace(inventory.resolution, endpoints=(c.AllocatedEndpoint("relay", "control", "127.0.0.1", port, 1),))
                from subprocess import CompletedProcess
                def expire():
                    self.assertTrue(accepted.wait(10), 'HTTP probe did not connect')
                    clock.advance(31)
                try:
                    with patch.object(host, "run", return_value=CompletedProcess([], 0, f'LISTEN 0 5 127.0.0.1:{port} *:* users:(("role",pid=20,fd=5))\n', "")), \
                            Checkpoints().drive(clock, expire):
                        self.assertFalse(services.wait_ready_set(host, inventory, (identity,), started + 30, starting=(identity,)))
                    self.assertTrue(accepted.is_set())
                    self.assertTrue(closed.wait(10))
                    self.assertFalse(any(t.name.startswith("foundry-ready") for t in threading.enumerate()))
                finally:
                    finish.set()
                    server.join(10)
                    self.assertFalse(server.is_alive())

    def watch_level(self, starting, late, missed, steps):
        """Watch every unit while `starting` start; return the result and the second at which it ended.

        `late` is ready from second 8 and has 30 seconds. Every other unit has 10, and http misses the probes at `missed`.
        """
        clock = self.enterContext(readiness_clock(ManualClock()))
        host, inventory, started, _ = self.fixture(clock=clock)
        roles, seen, ended, condition = {name.role for name in inventory.units}, Counter(), [], threading.Condition()
        def probe(host, current, identity, deadline):
            now = clock.monotonic() - started
            with condition:
                seen[identity.role, now] += 1
                condition.notify_all()
            return now >= 8 if identity.role == late else identity.role != "http" or now not in missed
        def scenario():
            now = 0
            for step in steps:
                with condition:
                    self.assertTrue(condition.wait_for(lambda: all(seen[role, now] > 1 for role in roles), 10))
                clock.advance(step)
                now += step
            with condition:
                if not condition.wait_for(lambda: ended, 10):
                    clock.advance(30)  # The wait should have ended by now; its own deadline ends it.
        def contract(role):
            return SimpleNamespace(timeout_seconds=30 if role.common.name == late else 10, listener="unused")
        with patch.object(services, "probe", side_effect=probe), \
                patch.object(services, "readiness_probe", side_effect=contract), \
                patch.object(services, "READINESS_POLL_SECONDS", .001), \
                patch.object(services, "STABILITY_POLL_SECONDS", .001), \
                patch.object(release, "STABILITY_SECONDS", 5), Checkpoints().drive(clock, scenario):
            result = services.wait_ready_set(host, inventory, inventory.units, started + 30,
                                             starting=inventory.select(roles=starting) if starting else ())
            with condition:
                ended.append(clock.monotonic() - started)
                condition.notify_all()
        return result, ended[0]

    def test_only_a_running_peer_of_an_unproved_starting_unit_may_miss_a_probe(self):
        # Proved at 5, http misses the probe at 6 and is ready again from 7, so its new window ends at 12.
        self.assertEqual(self.watch_level(("relay",), "relay", {6}, (5, 1, 1, 1, 4, 1)), (True, 13))
        for starting, late in ((("relay",), "worker"),         # Every starting unit is proved already.
                               (("http", "relay"), "relay"),   # The unit that misses is a starting one.
                               ((), "relay")):
            with self.subTest(starting=starting, late=late):
                self.assertEqual(self.watch_level(starting, late, {6}, (5, 1)), (False, 6))

    def test_a_peer_that_lost_its_proof_has_its_own_readiness_timeout_again(self):
        self.assertEqual(self.watch_level(("relay",), "relay", range(6, 30), (5, 1, 9, 1)), (False, 16))

    def test_retained_old_process_proves_without_waiting_stability_window(self):
        frozen = self.enterContext(readiness_clock(ManualClock()))
        host, inventory, started, observation = self.fixture(clock=frozen)
        observation["ExecMainStartTimestampMonotonic"] = str(int((started - 60) * 1_000_000))
        with patch.object(services, "probe", return_value=True), \
                patch.object(release, "STABILITY_SECONDS", 30):
            self.assertTrue(services.wait_ready_set(
                host, inventory, inventory.select(roles=("relay",)),
                started + 10, retained=True))
        self.assertEqual(frozen.monotonic(), started)

        clock = self.enterContext(readiness_clock(ManualClock()))
        host2, inventory2, started2, observation2 = self.fixture(clock=clock)
        observation2["ExecMainStartTimestampMonotonic"] = str(int((started2 - 60) * 1_000_000))
        calls = 0
        def probe(host, inventory, identity, deadline):
            nonlocal calls
            calls += 1
            if calls >= 2:
                clock.advance(2)
            return True
        with patch.object(services, "probe", side_effect=probe), \
                patch.object(release, "STABILITY_SECONDS", 30):
            self.assertFalse(services.wait_ready_set(
                host2, inventory2, inventory2.select(roles=("relay",)),
                started2 + 4, retained=False))
        self.assertGreaterEqual(calls, 3)

    def test_retained_partially_aged_process_waits_remaining_window(self):
        checkpoints, attempts = Checkpoints(), 0
        clock = self.enterContext(readiness_clock(ManualClock()))
        host, inventory, started, observation = self.fixture(clock=clock)
        observation["ExecMainStartTimestampMonotonic"] = str(int((started - 3) * 1_000_000))
        def probe(host, inventory, identity, deadline):
            nonlocal attempts
            attempts += 1
            if attempts == 2:
                checkpoints.hold("before-window")
            elif attempts == 3:
                checkpoints.hold("at-window")
            return True
        def scenario():
            checkpoints.wait("before-window")
            clock.advance(6)
            checkpoints.release("before-window")
            checkpoints.wait("at-window")
            clock.advance(1)
            checkpoints.release("at-window")
        with patch.object(services, "probe", side_effect=probe), \
                patch.object(release, "STABILITY_SECONDS", 10), checkpoints.drive(clock, scenario):
            self.assertTrue(services.wait_ready_set(
                host, inventory, inventory.select(roles=("relay",)),
                started + 15, retained=True))
        self.assertGreaterEqual(attempts, 3)
        self.assertEqual(clock.monotonic() - started, 7)

    def test_retained_inconsistent_or_missing_evidence_gets_no_start_credit(self):
        for case in ("changed_start_time", "changed_invocation_id", "missing_invocation_id",
                     "none_invocation_id", "empty_invocation_id"):
            with self.subTest(case=case):
                clock = self.enterContext(readiness_clock(ManualClock()))
                host, inventory, started, observation = self.fixture(clock=clock)
                old = {**observation, "ExecMainStartTimestampMonotonic": str(int((started - 60) * 1_000_000))}
                if case == "changed_start_time":
                    after = {**old, "ExecMainStartTimestampMonotonic": str(int(started * 1_000_000))}
                    samples = iter([old, after])
                    fallback = after
                elif case == "changed_invocation_id":
                    after = {**old, "InvocationID": "b" * 32}
                    samples = iter([old, after])
                    fallback = after
                elif case == "missing_invocation_id":
                    fallback = {k: v for k, v in old.items() if k != "InvocationID"}
                    samples = iter(())
                elif case == "none_invocation_id":
                    fallback = {**old, "InvocationID": None}
                    samples = iter(())
                else:
                    fallback = {**old, "InvocationID": ""}
                    samples = iter(())
                calls = 0
                def inspect(host, unit, **kwargs):
                    return next(samples, fallback)
                def probe(host, inventory, identity, deadline):
                    nonlocal calls
                    calls += 1
                    if calls >= 2:
                        clock.advance(3)
                    return True
                with patch.object(release, "service", side_effect=inspect), \
                        patch.object(services, "probe", side_effect=probe), \
                        patch.object(release, "STABILITY_SECONDS", 30):
                    self.assertFalse(services.wait_ready_set(
                        host, inventory, inventory.select(roles=("relay",)),
                        started + 5, retained=True))
                self.assertGreaterEqual(calls, 3)

    def test_retained_fresh_process_waits_for_full_window_since_start(self):
        clock = self.enterContext(readiness_clock(ManualClock()))
        host, inventory, started, observation = self.fixture(clock=clock)
        observation["ExecMainStartTimestampMonotonic"] = str(int(started * 1_000_000))
        calls = 0
        def probe_short(host, inventory, identity, deadline):
            nonlocal calls
            calls += 1
            if calls >= 2:
                clock.advance(2)
            return True
        with patch.object(services, "probe", side_effect=probe_short), \
                patch.object(release, "STABILITY_SECONDS", 10):
            self.assertFalse(services.wait_ready_set(
                host, inventory, inventory.select(roles=("relay",)),
                started + 4, retained=True))

        checkpoints, attempts = Checkpoints(), 0
        clock2 = self.enterContext(readiness_clock(ManualClock()))
        host2, inventory2, started2, observation2 = self.fixture(clock=clock2)
        observation2["ExecMainStartTimestampMonotonic"] = str(int(started2 * 1_000_000))
        def probe_boundary(host, inventory, identity, deadline):
            nonlocal attempts
            attempts += 1
            if attempts == 2:
                checkpoints.hold("before-window")
            elif attempts == 3:
                checkpoints.hold("at-window")
            return True
        def scenario():
            checkpoints.wait("before-window")
            clock2.advance(9)
            checkpoints.release("before-window")
            checkpoints.wait("at-window")
            clock2.advance(1)
            checkpoints.release("at-window")
        with patch.object(services, "probe", side_effect=probe_boundary), \
                patch.object(release, "STABILITY_SECONDS", 10), checkpoints.drive(clock2, scenario):
            self.assertTrue(services.wait_ready_set(
                host2, inventory2, inventory2.select(roles=("relay",)),
                started2 + 15, retained=True))
        self.assertGreaterEqual(attempts, 3)
        self.assertEqual(clock2.monotonic() - started2, 10)

    def test_retained_loses_start_credit_after_not_ready_observation(self):
        clock = self.enterContext(readiness_clock(ManualClock()))
        host, inventory, started, observation = self.fixture(clock=clock)
        observation["ExecMainStartTimestampMonotonic"] = str(int((started - 60) * 1_000_000))
        calls = 0
        def probe(host, inventory, identity, deadline):
            nonlocal calls
            calls += 1
            if calls == 1:
                return False
            if calls >= 3:
                clock.advance(3)
            return True
        with patch.object(services, "probe", side_effect=probe), \
                patch.object(release, "STABILITY_SECONDS", 30):
            self.assertFalse(services.wait_ready_set(
                host, inventory, inventory.select(roles=("relay",)),
                started + 5, retained=True))
        self.assertGreaterEqual(calls, 4)

    def test_retained_unusable_start_timestamp_falls_back_to_full_window(self):
        for case in ("zero", "missing", "none", "future"):
            with self.subTest(case=case):
                clock = self.enterContext(readiness_clock(ManualClock()))
                host, inventory, started, observation = self.fixture(clock=clock)
                if case == "zero":
                    observation["ExecMainStartTimestampMonotonic"] = "0"
                elif case == "missing":
                    observation.pop("ExecMainStartTimestampMonotonic")
                elif case == "none":
                    observation["ExecMainStartTimestampMonotonic"] = None
                else:
                    observation["ExecMainStartTimestampMonotonic"] = str(int((started + 60) * 1_000_000))
                calls = 0
                def probe(host, inventory, identity, deadline):
                    nonlocal calls
                    calls += 1
                    if calls >= 2:
                        clock.advance(3)
                    return True
                with patch.object(services, "probe", side_effect=probe), \
                        patch.object(release, "STABILITY_SECONDS", 30):
                    self.assertFalse(services.wait_ready_set(
                        host, inventory, inventory.select(roles=("relay",)),
                        started + 5, retained=True))
                self.assertGreaterEqual(calls, 3)

    def test_retained_still_fails_on_restart_or_changed_process_identity(self):
        for case in ("restarted", "changed_during_probe", "changed_after_proof"):
            with self.subTest(case=case):
                clock = self.enterContext(readiness_clock(ManualClock()))
                host, inventory, started, observation = self.fixture(clock=clock)
                observation["ExecMainStartTimestampMonotonic"] = str(int((started - 60) * 1_000_000))
                changed = {**observation, "process": {"start": "99"}}
                if case == "restarted":
                    samples = iter([{**observation, "NRestarts": "1"}])
                elif case == "changed_during_probe":
                    samples = iter([observation, changed])
                else:
                    samples = iter([observation, observation, changed])
                service_deadlines, probe_calls = [], 0
                def inspect(host, unit, **kwargs):
                    service_deadlines.append(current_observation().deadline)
                    return next(samples, changed)
                def probe(host, inventory, identity, deadline):
                    nonlocal probe_calls
                    probe_calls += 1
                    return True
                with patch.object(release, "service", side_effect=inspect), \
                        patch.object(services, "probe", side_effect=probe), \
                        patch.object(services, "readiness_probe",
                                     return_value=SimpleNamespace(timeout_seconds=2, listener="unused")), \
                        patch.object(release, "STABILITY_SECONDS", 30):
                    self.assertFalse(services.wait_ready_set(
                        host, inventory, inventory.select(roles=("relay",)),
                        started + 10, retained=True))
                if case == "restarted":
                    self.assertEqual(service_deadlines, [started + 2])
                    self.assertEqual(probe_calls, 0)
                elif case == "changed_during_probe":
                    self.assertEqual(service_deadlines, [started + 2, started + 2])
                    self.assertEqual(probe_calls, 1)
                else:
                    self.assertEqual(service_deadlines, [started + 2, started + 2, started + 10])
                    self.assertEqual(probe_calls, 1)

    def test_starting_and_retained_together_are_refused_before_spawning(self):
        host, inventory, started, _ = self.fixture()
        with patch.object(services, "ThreadPoolExecutor") as pool:
            with self.assertRaises(c.DeployError) as caught:
                services.wait_ready_set(
                    host, inventory, inventory.select(roles=("relay",)),
                    started + 5, starting=inventory.select(roles=("relay",)), retained=True)
            pool.assert_not_called()
        self.assertEqual(caught.exception.code, "service_selection")

    def test_a_starting_unit_outside_the_watched_set_is_refused_before_spawning(self):
        host, inventory, started, _ = self.fixture()
        with patch.object(services, "ThreadPoolExecutor") as pool, self.assertRaises(c.DeployError) as caught:
            services.wait_ready_set(host, inventory, inventory.select(roles=("relay",)), started + 5,
                                    starting=inventory.select(roles=("http",)))
        pool.assert_not_called()
        self.assertEqual(caught.exception.code, "service_selection")

    def test_only_a_starting_unit_spends_its_budget_from_its_own_process_start(self):
        clock = self.enterContext(readiness_clock(ManualClock()))
        for starting, allowance in ((True, 1), (False, 2)):
            with self.subTest(starting=starting):
                host, inventory, started, observation = self.fixture(clock=clock)
                relay = inventory.identity("relay")
                checkpoints, deadlines = Checkpoints(), []
                def probe(host, current, identity, deadline):
                    deadlines.append(deadline - started)
                    checkpoints.hold("probed")
                    return False
                def expire():
                    checkpoints.wait("probed")
                    clock.advance(3)
                    checkpoints.release("probed")
                running_since = {**observation, "ExecMainStartTimestampMonotonic": str(int((started - 1) * 1_000_000))}
                with patch.object(release, "service", return_value=running_since), \
                        patch.object(services, "probe", side_effect=probe), \
                        patch.object(services, "readiness_probe",
                                     return_value=SimpleNamespace(timeout_seconds=2, listener="unused")), \
                        checkpoints.drive(clock, expire):
                    self.assertFalse(services.wait_ready_set(host, inventory, (relay,), started + 30,
                                                             starting=(relay,) if starting else ()))
                self.assertEqual(deadlines, [allowance])
