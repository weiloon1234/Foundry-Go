"""Local contract checks for the opt-in preview; no sockets or host commands."""
import io
import json
import socket
import ssl
import threading
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, Mock, patch
import uuid

import acceptance_network as preview


class PreviewFixtureTests(unittest.TestCase):
    def test_proxy_fixture_uses_separate_health_and_outbound_v1_in_both_modes(self):
        for mode in ("none", "edge"):
            topology, profile = preview.preview_documents(mode, str(uuid.uuid4()), proxy_protocol=True)
            relay = topology.roles[1]
            self.assertEqual(relay.readiness.listener, "health")
            self.assertIsNone(dict(relay.listeners)["health"].proxy_protocol)
            endpoints = preview.listeners.allocate_private(profile.instance_id,
                preview.listeners.private_listeners(topology, profile), (), ())
            resolution = preview.preview_resolution(topology, profile, endpoints)
            rendered = preview.edge.stream_projection(profile, resolution, "preview.acceptance.invalid", topology=topology)
            self.assertEqual(set(rendered), {"stream-relay.ingress.conf"})
            self.assertIn("proxy_protocol on; # v1", rendered["stream-relay.ingress.conf"])

    def test_proxy_fixture_reports_header_peer_and_payload_and_rejects_missing_header(self):
        for header in (b"PROXY TCP4 203.0.113.20 203.0.113.10 43210 8554\r\n", b"peer\n", b"PROXY " + b"x" * 108):
            connection = MagicMock()
            reader = io.BytesIO(header + b"peer\n")
            connection.makefile.return_value.__enter__.return_value = reader
            connection.getpeername.return_value = ("127.0.0.1", 50000)
            backend = preview.ProxyBackend.__new__(preview.ProxyBackend)
            backend.serve(connection)
            if header.endswith(b"\r\n"):
                sent = json.loads(connection.sendall.call_args.args[0])
                self.assertEqual(sent, {"header": header.decode().split(), "peer": ["127.0.0.1", 50000], "payload": "peer\n"})
            else:
                connection.sendall.assert_not_called()

    def test_peer_probe_checks_terminated_session_after_final_input(self):
        for mode in ("none", "edge"):
            for failure in (None, BrokenPipeError(), ConnectionResetError(), ssl.SSLEOFError()):
                with self.subTest(mode=mode, failure=type(failure).__name__):
                    stream = MagicMock()
                    stream.makefile.return_value.__enter__.return_value.readline.return_value = b""
                    stream.sendall.side_effect = failure
                    context = Mock()
                    context.wrap_socket.return_value = stream
                    with patch.object(socket, "create_connection", return_value=stream), \
                            patch.object(ssl, "create_default_context", return_value=context), \
                            patch.object(preview.sys, "argv", ["probe", "127.0.0.1", "8554", mode, "fixture.invalid", "fixture.pem"]), \
                            patch.object(preview.sys, "stdin", SimpleNamespace(buffer=io.BytesIO(b"after-backend-exit\n"))), \
                            patch.object(preview.sys, "stdout", io.StringIO()), self.assertRaises(SystemExit) as exited:
                        exec(preview.PREVIEW_PROBE, {})
                    self.assertEqual(exited.exception.code, 3)
                    stream.sendall.assert_called_once_with(b"after-backend-exit\n")

    def test_echo_close_shuts_down_accepted_connections_and_joins_workers(self):
        backend = preview.EchoBackend.__new__(preview.EchoBackend)
        backend.stop_event = threading.Event()
        backend.socket, backend.thread = Mock(), Mock()
        backend.thread.is_alive.return_value = False
        backend.connections = [Mock(), Mock()]
        backend.threads = [Mock(), Mock()]
        for worker in backend.threads:
            worker.is_alive.return_value = False
        backend.close()
        backend.close()
        backend.socket.close.assert_called_once()
        for connection, worker in zip(backend.connections, backend.threads):
            connection.shutdown.assert_called_once_with(socket.SHUT_RDWR)
            worker.join.assert_called_once_with(5)

    def test_modes_use_valid_contracts_and_distinct_loopback_backends(self):
        for mode in ("none", "edge"):
            with self.subTest(mode=mode), patch.object(preview.Host, "run", side_effect=AssertionError("host action")):
                topology, profile = preview.preview_documents(mode, str(uuid.uuid4()))
                endpoints = preview.listeners.allocate_private(profile.instance_id, ((preview.c.UnitIdentity(profile.instance_id, "http", 1), "http"), (preview.c.UnitIdentity(profile.instance_id, "relay", 1), "ingress")), (), ())
                resolution = preview.preview_resolution(topology, profile, endpoints)
                self.assertEqual(preview.c.RuntimeResolution.parse(preview.c.record_document(resolution)), resolution)
                self.assertEqual({e.address for e in resolution.endpoints}, {"127.0.0.1"})
                self.assertEqual(len({e.port for e in resolution.endpoints}), 2)
                self.assertTrue(all(e.port != 8554 for e in resolution.endpoints))
                rendered = preview.edge.stream_projection(profile, resolution, "preview.acceptance.invalid", topology=topology)
                text = rendered["stream-relay.ingress.conf"]
                self.assertEqual(" ssl" in text, mode == "edge")
                self.assertIn("proxy_pass 127.0.0.1:", text)
                self.assertEqual({claim.socket.family for claim in preview.listeners.public_claims(profile)}, {4, 6})
                self.assertEqual(resolution.nginx_sha256, preview.c.canonical_digest(rendered))

    def test_shared_peer_setup_registers_cleanup_and_enables_both_families(self):
        host, cleanup = Mock(), Mock()
        preview.prepare_peer(host, cleanup)
        cleanup.assert_called_once_with(host.run, ["ip", "netns", "delete", preview.PEER])
        commands = [call.args[0] for call in host.run.call_args_list]
        for family, address in zip((4, 6), preview.ADDRESSES):
            self.assertTrue(any(command[:4] == ["ip", "-" + str(family), "addr", "add"] and
                                command[4].split("/")[0] == address for command in commands))
        preview.prepare_firewall(host)
        host.run.assert_any_call(["ufw", "default", "deny", "incoming"])
        host.run.assert_any_call(["ufw", "--force", "enable"], timeout=30)
        self.assertFalse(any("8554/tcp" in call.args[0] for call in host.run.call_args_list))

    def test_live_scenarios_are_opt_in_and_lane_a_proofs_are_explicitly_pending(self):
        self.assertTrue(preview.NetworkPreviewAcceptance.__unittest_skip__)
        self.assertFalse(getattr(preview.NetworkPreviewAcceptance.test_application_closure_proven_by_lane_a, "__unittest_skip__", False))
        method = preview.NetworkPreviewAcceptance.test_boot_unit_coordination_by_lane_a
        self.assertTrue(method.__unittest_skip__)
        self.assertIn("lifecycle owner", method.__unittest_skip_why__)


if __name__ == "__main__":
    unittest.main()
