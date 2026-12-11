"""Replay unedited Ubuntu captures; commands never reach the host firewall."""
from collections import Counter
import copy
import json
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
from unittest.mock import Mock

import test_network as fixture
from test_network import c, edge, firewall, listeners
from host import Host, Paths
from network_firewall_fixture import ROOT as PACKAGE, nft_inventory

CAPTURES = Path(__file__).parent / "network_fixtures/ufw-real"
VARIANTS = ("24.04", "26.04", "24.04-legacy")


class CapturedUFWTests(unittest.TestCase):
    def load_capture(self, variant):
        directory = CAPTURES / variant
        # The legacy capture contains enabled rules/kernel dumps only. Its Ubuntu
        # settings, status and mode evidence come from the 24.04 capture.
        common = CAPTURES / ("24.04" if variant == "24.04-legacy" else variant)
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        host = Host(Paths(Path(temporary.name)))
        for line in (common / "modes-after-enable.txt").read_text().splitlines():
            mode, name = line.split()
            source = directory / "etc-ufw-enabled" / Path(name).name
            if source.is_file():
                host.owned_write(host.paths.p(name), source.read_text(), mode=int(mode, 8))
        host.owned_write(host.paths.p("/etc/default/ufw"), (common / "etc-default/ufw").read_text())
        host.owned_write(host.paths.p("/proc/sys/kernel/random/boot_id"), fixture.BOOT)
        for name in ("ufw-init", "ufw-init-functions"):
            host.owned_write(host.paths.p("/usr/lib/ufw/" + name), (PACKAGE / name).read_text())
        live = {family: (directory / name).read_text() for family, name in
                ((4, "iptables-save.txt"), (6, "ip6tables-save.txt"))}
        version = (directory / "iptables-version.txt").read_text()
        claims = listeners.public_claims(fixture.network_profile())
        def command(args, **kwargs):
            if args == ["ufw", "status"]:
                output = (common / "ufw-status.txt").read_text()
            elif args in (["iptables", "--version"], ["ip6tables", "--version"]):
                output = version
            elif args[0] in ("iptables-save", "ip6tables-save"):
                output = live[6 if args[0].startswith("ip6") else 4]
            elif args == ["nft", "-j", "list", "ruleset"]:
                # Captures supply text, not JSON. The existing structural adapter
                # covers the JSON boundary; the opt-in test uses the real command.
                output = json.dumps(nft_inventory(live) if "nf_tables" in version else {"nftables": []})
            elif args == ["ip", "-j", "address", "show"]:
                output = json.dumps([{"addr_info": [{"local": claim.socket.address} for claim in claims]}])
            elif args[:2] == ["ip", "-j"]:
                output = "[]"
            else:
                raise AssertionError(args)
            return subprocess.CompletedProcess(args, 0, output, "")
        host.run = command
        return host, claims, live

    def test_http_edge_uses_live_input_order_and_family(self):
        host, _, live = self.load_capture("26.04")
        baseline = live[4]
        user = "-A ufw-user-input "
        clear = "\n".join(line for line in baseline.splitlines()
                          if not line.startswith(user) or "--dport 22 " in line)
        # UFW resolves profile and service names when installing kernel rules.
        for label, rule, expected in (
                ("no allow", "", ("closed", "closed")),
                ("allow http / Nginx HTTP", '-p tcp --dport 80 -m comment --comment "dapp_Nginx HTTP" -j ACCEPT', ("open", "closed")),
                ("allow https / Nginx HTTPS", '-p tcp --dport 443 -m comment --comment "dapp_Nginx HTTPS" -j ACCEPT', ("closed", "open")),
                ("Nginx Full", '-p tcp -m multiport --dports 80,443 -m comment --comment "dapp_Nginx Full" -j ACCEPT', ("open", "open")),
                ("WWW Full", '-p tcp -m multiport --dports 80,443 -m comment --comment "dapp_WWW Full" -j ACCEPT', ("open", "open")),
                ("range", "-p tcp --dport 442:445 -j ACCEPT", ("closed", "open")),
                ("source", "-s 192.0.2.0/24 -p tcp --dport 443 -j ACCEPT", ("closed", "open")),
                ("local destination", "-d 192.0.2.9/32 -p tcp --dport 443 -j ACCEPT", ("closed", "open")),
                ("multicast destination", "-d 224.0.0.0/4 -p tcp --dport 443 -j ACCEPT", ("closed", "closed")),
                ("limited broadcast", "-d 255.255.255.255 -p tcp --dport 443 -j ACCEPT", ("closed", "closed")),
                ("interface", "-i eth0 -p tcp --dport 443 -j ACCEPT", ("closed", "open")),
                ("deny before allow", "-s 192.0.2.0/24 -p tcp --dport 443 -j DROP\n" +
                 user + "-s 192.0.2.0/24 -p tcp --dport 443 -j ACCEPT", ("closed", None)),
                ("limit", "-p tcp --dport 443 -m conntrack --ctstate NEW -m recent --set --name DEFAULT --rsource\n" +
                 user + "-p tcp --dport 443 -m conntrack --ctstate NEW -m recent --update --seconds 30 --hitcount 6 "
                 "--name DEFAULT --rsource -j ufw-user-limit\n" +
                 user + "-p tcp --dport 443 -j ufw-user-limit-accept", ("closed", "open")),
                ("foreign INPUT allow", None, ("closed", "open")),
                ("unknown match", "-m unknown -j ACCEPT", (None, None))):
            with self.subTest(label=label):
                row = "-I INPUT -p tcp --dport 443 -j ACCEPT" if rule is None else user + rule if rule else ""
                live[4] = clear.replace("COMMIT", row + "\nCOMMIT")
                states = firewall.http_port_states(host, "active")
                self.assertEqual(states["ipv4"], dict(zip(("80", "443"), expected)))
                self.assertEqual(states["ipv6"], {"80": "open", "443": "open"})
        live[4] = baseline
        live[6] = live[6].replace("--dport 443 ", "--dport 444 ")
        self.assertEqual(firewall.http_port_states(host, "active")["ipv6"]["443"], "closed")
        self.assertEqual(firewall.http_port_states(host, "active")["ipv4"]["443"], "open")

    def test_open_foundry_chain_preserves_the_http_verdicts(self):
        host, claims, live = self.load_capture("26.04")
        for family, prefix in ((4, "ufw"), (6, "ufw6")):
            chain, rules = firewall.exposure_rules(fixture.INSTANCE, claims, fixture.network_profile().listeners, family)
            self.assertTrue(rules)
            declaration = f":{chain} - [0:0]"
            jump = f"-I {prefix}-before-input -j {chain}"
            allows = [f"-A {chain} " + " ".join(rule) for rule in rules]
            live[family] = live[family].replace("--dport 443 ", "--dport 444 ").replace(
                "COMMIT", "\n".join([declaration, jump, *allows, "COMMIT"]))
        for ports in firewall.http_port_states(host, "active").values():
            self.assertEqual(ports, {"80": "open", "443": "closed"})

    def test_commented_ufw_limit_accepts_a_fresh_source_in_both_families(self):
        host, _, live = self.load_capture("26.04")
        for family, prefix, mask in ((4, "ufw", "255.255.255.255"), (6, "ufw6", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff")):
            rule = f"-A {prefix}-user-input -p tcp -m tcp --dport 443"
            recent = f"{rule} -m conntrack --ctstate NEW -m recent"
            source = f"--name DEFAULT --mask {mask} --rsource"
            comment = '-m comment --comment "limit public HTTPS"'
            limits = [f"{recent} --set {source} {comment}",
                      f"{recent} --update --seconds 30 --hitcount 6 {source} {comment} -j {prefix}-user-limit",
                      f"{rule} {comment} -j {prefix}-user-limit-accept"]
            self.assertIn(rule + " -j ACCEPT", live[family])
            live[family] = live[family].replace(rule + " -j ACCEPT", "\n".join(limits))
        for ports in firewall.http_port_states(host, "active").values():
            self.assertEqual(ports["443"], "open")

    def test_only_missing_nft_allows_the_iptables_drop_proof(self):
        host, _, live = self.load_capture("26.04")
        for family in live:
            live[family] = live[family].replace("--dport 443 ", "--dport 444 ")
        original = host.run
        def command(args, **kwargs):
            if args[0] != "nft":
                return original(args, **kwargs)
            if isinstance(nft_result, Exception):
                raise nft_result
            return nft_result
        host.run = command
        binary = host.paths.p("/usr/sbin/nft")
        with self.assertRaises(c.DeployError) as missing:
            Host.run(host, [str(binary)])
        self.assertEqual(missing.exception.code, "command_unavailable")
        nft_result = missing.exception
        for ports in firewall.http_port_states(host, "active").values():
            self.assertEqual(ports, {"80": None, "443": "closed"})

        host.owned_write(binary, "", mode=0o600)
        with self.assertRaises(c.DeployError) as unavailable:
            Host.run(host, [str(binary)])
        self.assertEqual(unavailable.exception.code, "command_unavailable")
        for nft_result in (unavailable.exception, c.DeployError("command_failed", "failed"),
                           subprocess.CompletedProcess([], 1, '{"nftables":[]}', ""),
                           subprocess.CompletedProcess([], 0, '{"nftables":[]}', "warning"),
                           subprocess.CompletedProcess([], 0, "unparseable", "")):
            with self.subTest(result=nft_result):
                for ports in firewall.http_port_states(host, "active").values():
                    self.assertEqual(ports, {"80": None, "443": None})

    def test_nft_hook_order_and_packet_rewrite_bound_the_drop_proof(self):
        host, _, live = self.load_capture("26.04")
        live[4] = live[4].replace("--dport 443 ", "--dport 444 ")
        base = nft_inventory(live)
        original = host.run
        def command(args, **kwargs):
            if args[0] == "nft":
                return subprocess.CompletedProcess(args, 0, json.dumps(document), "")
            return original(args, **kwargs)
        host.run = command
        for hook, priority, verdict, expected in (
                ("input", -10, {"accept": None}, "closed"),
                ("input", 10, {"drop": None}, "closed"),
                ("prerouting", -100, {"redirect": {"port": 80}}, None)):
            with self.subTest(hook=hook, priority=priority):
                document = copy.deepcopy(base)
                table = {"family": "inet", "table": "other"}
                document["nftables"].extend([
                    {"table": {"family": "inet", "name": "other"}},
                    {"chain": {**table, "name": "edge", "hook": hook, "prio": priority}},
                    {"rule": {**table, "chain": "edge", "expr": [verdict]}}])
                self.assertEqual(firewall.http_port_states(host, "active")["ipv4"], {"80": None, "443": expected})
        for key, value in (("hook", "forward"), ("prio", -10)):
            with self.subTest(key=key):
                document = copy.deepcopy(base)
                next(v["chain"] for v in document["nftables"] if v.get("chain", {}).get("name") == "INPUT")[key] = value
                self.assertIsNone(firewall.http_port_states(host, "active")["ipv4"]["443"])

    def test_exclusive_listener_and_auxiliary_port_parsers_keep_their_contracts(self):
        for value in ("443,bad", "+443", "443:", "0:65536"):
            rule = ("-p", "tcp", "--dports", value, "-j", "ACCEPT")
            with self.subTest(value=value):
                with self.assertRaises(c.DeployError) as error:
                    firewall.require_denied({"INPUT": [rule]}, ("INPUT",), (443,))
                self.assertEqual(error.exception.code, "firewall_foreign_allow")
                with self.assertRaises(c.DeployError) as error:
                    firewall._auxiliary_rule(rule, (443,))
                self.assertEqual(error.exception.code, "firewall_unsupported")

    def test_http_edge_unknown_and_inactive(self):
        host, _, live = self.load_capture("24.04-legacy")
        live[4] = "truncated rules"
        states = firewall.http_port_states(host, "active")
        self.assertEqual(states["ipv4"], {"80": None, "443": None})
        self.assertIsNone(firewall.closed_http_detail(states))
        host.run = Mock(side_effect=PermissionError)
        self.assertIsNone(firewall.http_port_states(host, "inactive"))
        self.assertIsNone(firewall.http_port_states(host, None))
        host.run.assert_not_called()
        self.assertEqual(firewall.http_port_states(host, "active")["ipv6"], {"80": None, "443": None})

    def test_captured_enabled_layouts_and_installed_hooks_allow_adoption(self):
        for variant in VARIANTS:
            with self.subTest(variant=variant):
                host, claims, _ = self.load_capture(variant)
                self.assertEqual(host.paths.p("/etc/ufw/before.init").stat().st_mode & 0o777, 0o640)
                self.assertEqual(host.paths.p("/etc/ufw/after.init").stat().st_mode & 0o777, 0o640)
                before = {p: host.paths.p(p).read_bytes() for p in firewall.FILES}
                self.assertTrue(firewall.observe(host, fixture.INSTANCE, claims, integrated=False).closed)
                self.assertEqual(before, {p: host.paths.p(p).read_bytes() for p in firewall.FILES})

    def test_capture_counter_changes_do_not_change_policy_digest(self):
        for variant in VARIANTS:
            with self.subTest(variant=variant):
                host, claims, live = self.load_capture(variant)
                command = host.run
                generation = [1]
                def observed(args, **kwargs):
                    result = command(args, **kwargs)
                    if args[0] == "nft":
                        value = json.loads(result.stdout)
                        for index, item in enumerate(value["nftables"]):
                            for kind, obj in item.items():
                                obj["handle"] = index + generation[0] * 1000
                                if kind == "rule":
                                    for expression in obj["expr"]:
                                        if "counter" in expression:
                                            expression["counter"] = {"packets": generation[0], "bytes": 64 * generation[0]}
                        value["nftables"].insert(0, {"metainfo": {"generation": generation[0]}})
                        result.stdout = json.dumps(value)
                    return result
                host.run = observed
                before = firewall.observe(host, fixture.INSTANCE, claims, integrated=False)
                generation[0] = 99
                for family in live:
                    live[family] = re.sub(r"\[[0-9]+:[0-9]+\]", "[999:64000]", live[family])
                self.assertEqual(before.sha256, firewall.observe(host, fixture.INSTANCE, claims, integrated=False).sha256)

    def test_traffic_age_and_link_status_are_not_policy_but_routes_and_addresses_are(self):
        for variant in VARIANTS:
            with self.subTest(variant=variant):
                host, claims, _ = self.load_capture(variant)
                command = host.run
                routes = [{"dst": "default", "gateway": "203.0.113.1", "dev": "eth0", "table": "main",
                           "metric": 100, "expires": 3600, "cache": [{"used": 1, "lastuse": 0, "refcnt": 1}]}]
                addresses = [{"ifindex": 2, "ifname": "eth0", "flags": ["UP", "LOWER_UP"], "operstate": "UP",
                              "stats64": {"rx": {"packets": 1, "bytes": 64}},
                              "addr_info": [{"local": claim.socket.address, "prefixlen": 32 if claim.socket.family == 4 else 128,
                                             "valid_life_time": 3600, "preferred_life_time": 1800, "tentative": True}
                                            for claim in claims]}]
                def observed(args, **kwargs):
                    result = command(args, **kwargs)
                    if args == ["ip", "-j", "address", "show"]:
                        result.stdout = json.dumps(addresses)
                    elif args[:2] == ["ip", "-j"]:
                        result.stdout = json.dumps(routes)
                    return result
                host.run = observed
                before = firewall.observe(host, fixture.INSTANCE, claims, integrated=False).sha256
                routes[0].update(expires=3500, cache=[{"used": 19, "lastuse": 15, "refcnt": 2}])
                addresses[0].update(operstate="DOWN", flags=["UP"], stats64={"rx": {"packets": 19, "bytes": 1200}})
                for address in addresses[0]["addr_info"]:
                    address.update(valid_life_time=3500, preferred_life_time=1700, tentative=False)
                self.assertEqual(before, firewall.observe(host, fixture.INSTANCE, claims, integrated=False).sha256)
                baseline = copy.deepcopy(routes[0])
                for field, value in (("gateway", "203.0.113.2"), ("dev", "eth1"), ("metric", 200), ("table", 100)):
                    routes[0][field] = value
                    self.assertNotEqual(before, firewall.observe(host, fixture.INSTANCE, claims, integrated=False).sha256)
                    routes[0] = copy.deepcopy(baseline)
                addresses[0]["addr_info"][0]["prefixlen"] -= 1
                self.assertNotEqual(before, firewall.observe(host, fixture.INSTANCE, claims, integrated=False).sha256)

    def test_generated_logging_inserts_match_both_saved_family_orders(self):
        for variant in VARIANTS:
            for suffix in ("", "6"):
                with self.subTest(variant=variant, family=suffix):
                    directory = CAPTURES / variant
                    rules, _ = firewall.parse_rules((directory / f"etc-ufw-enabled/user{suffix}.rules").read_text())
                    live, _ = firewall.parse_rules((directory / f"ip{suffix}tables-save.txt").read_text())
                    name = "ufw" + suffix + "-logging-deny"
                    self.assertEqual([firewall._argument(rule, "-j") for rule in rules[name]], ["RETURN", "LOG"])
                    self.assertEqual([firewall._argument(rule, "--ctstate") for rule in rules[name]],
                                     [firewall._argument(rule, "--ctstate") for rule in live[name]])

    def test_projection_preserves_capture_bytes_and_reconstructs_saved_helper_graph(self):
        for variant in VARIANTS:
            host, _, live = self.load_capture(variant)
            for family, suffix in ((4, ""), (6, "6")):
                with self.subTest(variant=variant, family=family):
                    files = {name: host.paths.p(name).read_text() for name in firewall.FILES}
                    settings = firewall._settings(files["/etc/default/ufw"])
                    graph = firewall.reload_graph(files, family, settings)
                    saved, _ = firewall.parse_rules(live[family])
                    targets = lambda chains: {name: [firewall._argument(rule, "-j") for rule in rules]
                                              for name, rules in chains.items()}
                    self.assertEqual(targets(graph), targets(saved))
                    path = f"/etc/ufw/before{suffix}.rules"
                    old = files[path]
                    files[path] = firewall.persistent_projection(old, fixture.INSTANCE, family=family)
                    self.assertEqual(files[path], firewall.persistent_projection(files[path], fixture.INSTANCE, family=family))
                    chain = firewall.chain_name(fixture.INSTANCE)
                    marker = "# Foundry network " + fixture.INSTANCE
                    restored = files[path].replace(marker + " chain\n:" + chain + " - [0:0]\n", "")
                    restored = restored.replace(marker + " jump\n-A ufw" + suffix + "-before-input -j " + chain + "\n", "")
                    self.assertEqual(restored, old)
                    firewall.require_denied(firewall.reload_graph(files, family, settings), ("INPUT", "FORWARD"), (9443,), owned=chain)

    def test_executable_symlink_and_writable_hooks_still_refuse(self):
        host, claims, _ = self.load_capture("24.04")
        for name in ("before.init", "after.init"):
            path = host.paths.p("/etc/ufw/" + name)
            for mode in (0o740, 0o650, 0o641, 0o660):
                with self.subTest(name=name, mode=oct(mode)):
                    path.chmod(mode)
                    with self.assertRaises(c.DeployError):
                        firewall.observe(host, fixture.INSTANCE, claims, integrated=False)
                    path.chmod(0o640)
            original = path.read_bytes()
            path.unlink()
            path.symlink_to(host.paths.p("/etc/ufw/ufw.conf"))
            with self.assertRaises(c.DeployError):
                firewall.observe(host, fixture.INSTANCE, claims, integrated=False)
            path.unlink()
            path.write_bytes(original)
            path.chmod(0o640)

    def test_insert_order_and_foreign_policy_are_not_ignored(self):
        rules = "*filter\n:INPUT DROP [0:0]\n-A INPUT -j DROP\n-I INPUT -j RETURN\n-I INPUT 2 -j LOG\nCOMMIT\n"
        self.assertEqual(firewall.parse_rules(rules)[0]["INPUT"], [("-j", "RETURN"), ("-j", "LOG"), ("-j", "DROP")])
        for position in ("0", "-1", "99"):
            with self.subTest(position=position), self.assertRaises(c.DeployError):
                firewall.parse_rules(rules.replace("INPUT 2", "INPUT " + position))
        for variant in VARIANTS:
            for suffix in ("", "6"):
                host, claims, _ = self.load_capture(variant)
                path = host.paths.p(f"/etc/ufw/user{suffix}.rules")
                path.write_text(path.read_text().replace("COMMIT", f"-I ufw{suffix}-user-input -p tcp --dport 9443 -j ACCEPT\nCOMMIT"))
                with self.subTest(variant=variant, family=suffix), self.assertRaises(c.DeployError) as caught:
                    firewall.observe(host, fixture.INSTANCE, claims, integrated=False)
                self.assertEqual(caught.exception.code, "firewall_foreign_allow")

    def test_captured_nft_text_and_saved_rules_have_same_chain_counts(self):
        for variant in VARIANTS:
            text = (CAPTURES / variant / "nft-ruleset.txt").read_text()
            if variant.endswith("legacy"):
                self.assertEqual(text, "")
                continue
            actual, family, chain = Counter(), None, None
            for line in text.splitlines():
                if line.startswith("table "):
                    family = {"ip": 4, "ip6": 6}[line.split()[1]]
                    self.assertEqual(line.split()[2], "filter")
                elif line.startswith("\tchain "):
                    chain = line.split()[1]
                    actual[family, chain] = 0
                elif line.startswith("\t\t") and not line.strip().startswith("type "):
                    actual[family, chain] += 1
            expected = {}
            for family, suffix in ((4, ""), (6, "6")):
                chains, _ = firewall.parse_rules((CAPTURES / variant / f"ip{suffix}tables-save.txt").read_text())
                expected.update({(family, name): len(rules) for name, rules in chains.items()})
            self.assertEqual(dict(actual), expected)


class NginxEscapeTests(unittest.TestCase):
    def test_regex_locations_preserve_escapes_and_inventory_literal_upstreams(self):
        for quote in ("", "'", '"'):
            pattern = r"\.(gif|jpg|jpeg)$"
            text = "location ~* " + quote + pattern + quote + " { proxy_pass http://127.0.0.1:18001; }"
            with self.subTest(quote=quote):
                self.assertEqual(edge._directives(text)[0][0], ("location", "~*", pattern))
                host = Mock()
                host.run.return_value = subprocess.CompletedProcess([], 0, "# configuration file /etc/nginx/nginx.conf:\nhttp { server { " + text + " } }\n", "")
                self.assertEqual(edge.upstream_references(host), (listeners.SocketIdentity("tcp", 4, "127.0.0.1", 18001),))

    def test_unknown_escapes_are_preserved_and_known_escapes_decoded(self):
        for quote in ("", "'", '"'):
            raw = r"a\.b\;c\{d\}e\ f\#g\\h\n\r\t\'\""
            self.assertEqual(edge._directives("value " + quote + raw + quote + ";")[0][0],
                             ("value", "a\\.b\\;c\\{d\\}e\\ f\\#g\\h\n\r\t'\""))
        with self.assertRaises(c.DeployError):
            edge._directives("value trailing\\")

    def test_nginx_quote_and_comment_boundaries(self):
        self.assertEqual(edge._directives('set $v foo#bar; # comment\nset $w ab"cd;'),
                         [(("set", "$v", "foo#bar"), None), (("set", "$w", 'ab"cd'), None)])
        self.assertEqual(edge._directives('if ($uri ~ "\\.jpg$") { return 404; }')[0][0],
                         ("if", "($uri", "~", r"\.jpg$", ")"))
        for value in ('value "a"suffix;', 'value "a"#comment\n;', 'value "unterminated;'):
            with self.subTest(value=value), self.assertRaises(c.DeployError):
                edge._directives(value)


if __name__ == "__main__":
    unittest.main()
