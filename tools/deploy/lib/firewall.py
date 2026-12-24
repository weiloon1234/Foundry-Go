"""Narrow UFW integration for iptables legacy/nft; permits are never persisted.

Only an already active dual-family default-deny host is supported. Unknown packet
paths, other netfilter owners and foreign allows refuse without modifying them.
Call under the admission owner's host/instance locks and journal intent first.
"""
from dataclasses import asdict, dataclass
import ipaddress
import hashlib
import json
from pathlib import Path
import re
import shlex
from collections import Counter
from copy import deepcopy

from host import COMMAND_PATH, CommandTimeout, OperationTimeout
from contracts import DeployError, POSTGRES_PORT, REDIS_PORT, canonical_digest, check_path, contract_uuid, require

PREPARE_GUIDE = "See docs/guides/deployment.md#prepare-a-new-server."
HTTPS_CLOSED = "firewall_https_closed"
HTTPS_PORT = 443
HTTP_PORTS = (80, HTTPS_PORT)
# SSH and the web ports are public on every host, whatever serves them.
PUBLIC_PORTS = frozenset({22, *HTTP_PORTS})
TEMPLATES = Path(__file__).resolve().parents[1] / "server/templates"
FILES = ("/etc/default/ufw", "/etc/ufw/ufw.conf", "/etc/ufw/before.rules", "/etc/ufw/user.rules",
         "/etc/ufw/after.rules", "/etc/ufw/before6.rules", "/etc/ufw/user6.rules", "/etc/ufw/after6.rules")
# Ubuntu ufw 0.36.2-{6,9build1,10}; see tests/network_fixtures/ufw/README.md.
# Unknown reload code cannot substantiate our reconstruction of its effects.
RELOAD_FILES = {
    "/usr/lib/ufw/ufw-init": "c98f19dd0a68e94f729acdcba34fe48244dbfacdfa8943f257215d2ae351f80a",
    "/usr/lib/ufw/ufw-init-functions": "5865fbffc0c644d97e5fc6906c648ce6e4f23710ea0ff57c573ed680999d2cc4",
}

# iptables-nft base-chain layout, including synthesized empty ACCEPT chains that
# iptables-save lists even when nft has not materialized them.
TABLE_HOOKS = {
    "filter": {name: ("filter", 0) for name in ("INPUT", "FORWARD", "OUTPUT")},
    "nat": {name: ("nat", -100 if name in ("PREROUTING", "OUTPUT") else 100)
            for name in ("PREROUTING", "INPUT", "OUTPUT", "POSTROUTING")},
    "raw": {name: ("filter", -300) for name in ("PREROUTING", "OUTPUT")},
    "mangle": {name: ("route" if name == "OUTPUT" else "filter", -150)
               for name in ("PREROUTING", "INPUT", "FORWARD", "OUTPUT", "POSTROUTING")},
}


def _namespace(family):
    require(family in (4, 6), "firewall_unsupported", "Unknown firewall address family.")
    return "ufw6" if family == 6 else "ufw"


def _settings(text):
    """UFW sources these files as shell; only literal assignments are supported."""
    result = {}
    allowed = {"IPV6", "DEFAULT_INPUT_POLICY", "DEFAULT_OUTPUT_POLICY", "DEFAULT_FORWARD_POLICY",
               "DEFAULT_APPLICATION_POLICY", "MANAGE_BUILTINS", "IPT_SYSCTL", "IPT_MODULES", "ENABLED", "LOGLEVEL"}
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        fields = shlex.split(line, comments=True)
        require(len(fields) == 1 and "=" in fields[0], "firewall_unsupported", "UFW settings must be literal assignments.")
        name, value = fields[0].split("=", 1)
        require(name in allowed and name not in result and not any(c in value for c in "$`\\;\n"),
                "firewall_unsupported", "Unsupported or duplicate UFW setting.")
        result[name] = value
    return result


def _reload_tables(files, family, settings, initial=None):
    """Replay the validated ufw-init-functions graph without executing shell code.

    Noflush restores reset declared user chains but retain built-in contents.
    UFW appends the user hooks after before/after/user restore, in that order.
    """
    prefix, suffix = _namespace(family), "6" if family == 6 else ""
    chains = {prefix + "-logging-" + kind: [] for kind in ("deny", "allow")}
    stages = ("before-logging", "before", "after", "after-logging", "reject", "track")
    for direction in ("input", "output", "forward"):
        for stage in (*stages, "user", "user-logging"):
            chains[f"{prefix}-{stage}-{direction}"] = []
        policy = settings["DEFAULT_" + direction.upper() + "_POLICY"]
        chains[f"{prefix}-skip-to-policy-{direction}"] = [("-j", policy)]
        if policy == "ACCEPT":
            chains[f"{prefix}-track-{direction}"] = [("-p", p, "-m", "conntrack", "--ctstate", "NEW", "-j", "ACCEPT") for p in ("tcp", "udp")]
        chains[direction.upper()] = [("-j", f"{prefix}-{stage}-{direction}") for stage in stages]
    for name in ("user-limit", "user-limit-accept"):
        chains[prefix + "-" + name] = []
    tables = deepcopy(initial or {})
    if "filter" in tables:
        existing = tables["filter"]["chains"]
        initialized = prefix + "-before-logging-input" in existing
        for name in TABLE_HOOKS["filter"]:
            chains[name] = existing.get(name, []) + ([] if initialized else chains[name])
        # The reviewed UFW machinery flushes its helpers, not foreign chains or
        # built-ins. Foreign references must survive into the reload proof.
        chains = {**{name: rules for name, rules in existing.items()
                     if name not in TABLE_HOOKS["filter"] and not name.startswith(prefix + "-")}, **chains}
    tables["filter"] = {"chains": chains, "policies": {
        name: settings["DEFAULT_" + name + "_POLICY"] if name in TABLE_HOOKS["filter"] else "-" for name in chains}}
    for stem in ("before", "after", "user"):
        tables, declared = _restore_tables(files[f"/etc/ufw/{stem}{suffix}.rules"], tables)
        policy = tables["filter"]
        require(all(policy["policies"][name] == settings["DEFAULT_" + name + "_POLICY"]
                    for name in TABLE_HOOKS["filter"]),
                "firewall_unsupported", "Persistent UFW files cannot override built-in policies.")
        require(all(("filter", f"{prefix}-{stem}-{direction}") in declared for direction in ("input", "output", "forward")),
                "firewall_unsupported", "UFW reload paths have the wrong family or are incomplete.")
    chains = tables["filter"]["chains"]
    for direction in ("input", "output", "forward"):
        chains[prefix + "-before-" + direction].append(("-j", prefix + "-user-" + direction))
    return tables


def reload_graph(files, family, settings):
    return _reload_tables(files, family, settings)["filter"]["chains"]


def require_nft_layout(document, live, backends, *, inspect_family=None):
    """Account for every nft object against the complete iptables-save views.

    iptables-nft's compatibility decoder is the rule semantics authority. Reject
    diagnostics, missing rules, alternate hooks and native objects it cannot expose.
    Counts are per chain, not a global count that could conceal an omitted rule.
    """
    require(isinstance(document, dict) and isinstance(document.get("nftables"), list),
            "firewall_unsupported", "Nftables inventory is incomplete.")
    tables, chains, counts = set(), {}, Counter()
    for item in document["nftables"]:
        require(isinstance(item, dict) and len(item) == 1, "firewall_unsupported", "Unknown nftables object.")
        kind, obj = next(iter(item.items()))
        if kind == "metainfo":
            continue
        require(kind in ("table", "chain", "rule") and isinstance(obj, dict),
                "firewall_unsupported", "Native nftables objects are outside the supported UFW layout.")
        family = {"ip": 4, "ip6": 6}.get(obj.get("family"))
        if inspect_family is not None and family is not None and family != inspect_family:
            continue
        table = obj.get("name") if kind == "table" else obj.get("table")
        require(family in live and backends[family] == "nf_tables" and table in live[family],
                "firewall_unsupported", "Unrelated native nftables tables or conflicting backends are present.")
        policy = live[family][table]
        if kind == "table":
            require((family, table) not in tables and not obj.get("flags"), "firewall_unsupported", "Unexpected nftables table flags.")
            tables.add((family, table))
        elif kind == "chain":
            name = obj.get("name")
            require(name in policy["chains"] and (family, table, name) not in chains,
                    "firewall_unsupported", "Nftables chain is absent from the iptables view.")
            if policy["policies"][name] != "-":
                chain_type, priority = TABLE_HOOKS[table][name]
                require(obj.get("type") == chain_type and obj.get("hook") == name.lower()
                        and obj.get("prio") == priority and obj.get("policy", "").upper() == policy["policies"][name]
                        and not {"dev", "flags"} & obj.keys(),
                        "firewall_unsupported", "Nftables base-chain policy or ordering differs from iptables.")
            else:
                require((inspect_family is not None or table != "filter" or name.startswith((_namespace(family) + "-", "fdy-")))
                        and not {"type", "hook", "prio", "policy", "dev", "flags"} & obj.keys(),
                        "firewall_unsupported", "A native or separately hooked chain conflicts with UFW.")
            chains[family, table, name] = obj
        else:
            name, expressions = obj.get("chain"), obj.get("expr")
            require(name in policy["chains"] and isinstance(expressions, list) and expressions,
                    "firewall_unsupported", "Nftables rule is absent from the iptables view.")
            allowed = {"match", "counter", "jump", "goto", "accept", "drop", "reject", "return", "log", "limit", "xt"}
            if table == "nat":
                allowed |= {"dnat", "snat", "masquerade", "redirect"}
            elif table in ("raw", "mangle"):
                allowed |= {"notrack", "mangle"}
            require(all(isinstance(e, dict) and len(e) == 1 and next(iter(e)) in allowed
                        for e in expressions), "firewall_unsupported", "Unsupported native nftables rule expression.")
            counts[family, table, name] += 1
    expected_families = {f for f, backend in backends.items() if backend == "nf_tables"}
    expected_tables = {(f, table) for f in expected_families for table in live[f]}
    expected_chains = {(f, table, name) for f, table in expected_tables for name in live[f][table]["chains"]}
    optional_chains = {(f, table, name) for f, table, name in expected_chains if table != "filter"
                       and name in TABLE_HOOKS[table] and not live[f][table]["chains"][name]
                       and live[f][table]["policies"][name] == "ACCEPT"}
    require(tables == expected_tables and expected_chains - optional_chains <= set(chains) <= expected_chains
            and all(counts[f, table, name] == len(rules) for f, table in expected_tables
                    for name, rules in live[f][table]["chains"].items()),
            "firewall_unsupported", "Nftables and iptables do not expose the same complete rule inventory.")


@dataclass(frozen=True)
class FirewallObservation:
    instance_id: str
    boot_id: str
    closed: bool
    sha256: str
    ports: tuple[int, ...]
    sockets: tuple


def chain_name(instance_id):
    contract_uuid(instance_id)
    # Full UUID identity is retained in the owned block; kernel chain names are bounded.
    return "fdy-" + hashlib.sha256(instance_id.encode()).hexdigest()[:24]


def _read(host, path):
    path = check_path(host.paths.p(path), "file")
    require(path.is_file() and not path.stat().st_mode & 0o022
            and (host.paths.root != Path("/") or path.stat().st_uid == 0),
            "firewall_unsupported", "Firewall configuration must be owned and inspectable.")
    value = path.read_text()
    require(len(value) <= 1024 * 1024, "firewall_unsupported", "Firewall configuration exceeds its bound.")
    return value


def boot_id(host):
    return contract_uuid(host.paths.p("/proc/sys/kernel/random/boot_id").read_text().strip())


def _restore_tables(text, previous=None):
    """Replay supported iptables-restore -n syntax against an owned snapshot."""
    require(len(text) <= 4 * 1024 * 1024, "firewall_unsupported", "Kernel rules exceed their bound.")
    tables, table = deepcopy(previous or {}), None
    seen_tables, declared = set(), set()
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("*"):
            require(table is None and line[1:] in TABLE_HOOKS and line[1:] not in seen_tables,
                    "firewall_unsupported", "Unknown, duplicate or nested firewall table.")
            table = line[1:]
            seen_tables.add(table)
            policy = tables.setdefault(table, {"chains": {}, "policies": {}})
            chains, policies = policy["chains"], policy["policies"]
        elif line == "COMMIT":
            require(table is not None, "firewall_unsupported", "Unscoped firewall commit.")
            table = None
        elif line.startswith(":"):
            name, policy, counter = line[1:].split()
            require(table is not None, "firewall_unsupported", "Unscoped firewall chain.")
            require((table, name) not in declared and policy in ("ACCEPT", "DROP", "-")
                    and ((policy != "-") == (name in TABLE_HOOKS[table]))
                    and re.fullmatch(r"\[[0-9]+:[0-9]+\]", counter),
                    "firewall_unsupported", "Invalid firewall chain declaration.")
            declared.add((table, name))
            if policy == "-":
                chains[name] = []
            else:
                chains.setdefault(name, [])
            policies[name] = policy
        else:
            fields = tuple(shlex.split(line))
            require(table is not None and len(fields) >= 4 and fields[0] in ("-A", "-I") and fields[1] in chains,
                    "firewall_unsupported", "Only inspectable appended/inserted rules are supported.")
            rules, body = chains[fields[1]], fields[2:]
            if fields[0] == "-A":
                rules.append(body)
            else:
                position = 1
                if body[0].lstrip("+-").isdigit():
                    require(re.fullmatch(r"[1-9][0-9]*", body[0]) is not None,
                            "firewall_unsupported", "Invalid firewall insertion position.")
                    position, body = int(body[0]), body[1:]
                require(1 <= position <= len(rules) + 1 and len(body) >= 2 and body[0].startswith("-"),
                        "firewall_unsupported", "Unsupported firewall insertion.")
                rules.insert(position - 1, body)
    require(table is None and seen_tables, "firewall_unsupported", "Incomplete firewall rules.")
    return tables, declared


def parse_tables(text):
    """Inventory a standalone saved ruleset, without counters."""
    return _restore_tables(text)[0]


def parse_rules(text):
    """Filter projection for UFW graph readers; observe validates all tables."""
    tables = parse_tables(text)
    require("filter" in tables, "firewall_unsupported", "Missing filter table.")
    return tables["filter"]["chains"], tables["filter"]["policies"]


def _destination_port_ranges(value):
    ranges = []
    for part in value.split(","):
        require(re.fullmatch(r"[0-9]+(?::[0-9]+)?", part), "firewall_unsupported", "Unparseable destination port.")
        lower, _, upper = part.partition(":")
        lower, upper = int(lower), int(upper or lower)
        require(0 <= lower <= upper <= 65535, "firewall_unsupported", "Invalid destination-port range.")
        ranges.append((lower, upper))
    return ranges


def _auxiliary_rule(rule, ports):
    """Parse whole arguments: quoted comments cannot masquerade as port guards."""
    values = {"-p", "--protocol", "-m", "--match", "-s", "--source", "-d", "--destination",
              "-i", "--in-interface", "-o", "--out-interface", "-j", "--jump", "-g", "--goto",
              "--dport", "--destination-port", "--dports", "--sport", "--source-port", "--sports",
              "--dst-type", "--src-type", "--ctstate", "--state", "--comment",
              "--to-destination", "--to-source", "--to-ports", "--set-mark", "--set-xmark"}
    switches = {"--random", "--random-fully", "--persistent", "--notrack"}
    modules = {"tcp", "udp", "multiport", "addrtype", "conntrack", "state", "comment"}
    protocol, dports, target, index = None, None, None, 0
    while index < len(rule):
        negated = rule[index] == "!"
        index += int(negated)
        require(index < len(rule), "firewall_unsupported", "Incomplete negated match.")
        option = rule[index]
        index += 1
        if option in switches:
            require(not negated, "firewall_unsupported", "Invalid negated target option.")
            continue
        require(option in values and index < len(rule), "firewall_unsupported", "Unparseable auxiliary firewall match.")
        value = rule[index]
        index += 1
        if option in ("-j", "--jump", "-g", "--goto"):
            require(target is None and not negated, "firewall_unsupported", "Ambiguous firewall target.")
            target = value
        elif option in ("-p", "--protocol"):
            require(protocol is None and value in ("tcp", "6", "udp", "17", "icmp", "1", "ipv6-icmp", "icmpv6", "58", "all", "0"),
                    "firewall_unsupported", "Unknown or ambiguous protocol match.")
            protocol = (value, negated)
        elif option in ("-m", "--match"):
            require(value in modules and not negated, "firewall_unsupported", "Unknown auxiliary match module.")
        elif option in ("--dport", "--destination-port", "--dports"):
            require(dports is None, "firewall_unsupported", "Ambiguous destination-port match.")
            dports = (_destination_port_ranges(value), negated)
    require(target is not None, "firewall_unsupported", "Missing auxiliary firewall target.")
    disjoint = bool(protocol and not protocol[1] and protocol[0] not in ("tcp", "6", "all", "0"))
    if dports and not dports[1]:
        disjoint |= not any(low <= port <= high for low, high in dports[0] for port in ports)
    return target, disjoint


def require_auxiliary_policy(tables, ports):
    """Prove inbound NAT isolation and no raw/mangle delivery changes in scope."""
    for table, policy in tables.items():
        if table == "filter":
            continue
        chains, policies = policy["chains"], policy["policies"]
        require(all(value == "-" or name in TABLE_HOOKS[table] and value == "ACCEPT"
                    for name, value in policies.items()), "firewall_unsupported", "Auxiliary base policies must accept.")
        terminals = {"ACCEPT", "RETURN", "LOG", "NFLOG", "DNAT", "REDIRECT", "SNAT", "MASQUERADE",
                     "DROP", "REJECT", "MARK", "CONNMARK", "NOTRACK", "CT"}
        require(not terminals & chains.keys(), "firewall_unsupported", "Auxiliary chain names must not shadow targets.")
        visited = set()
        def walk(name, ancestors=()):
            require(name in chains and name not in ancestors, "firewall_unsupported", "Unknown or recursive auxiliary jump.")
            if name in visited:
                return
            visited.add(name)
            for rule in chains[name]:
                target, disjoint = _auxiliary_rule(rule, ports)
                require(target in chains or target in terminals, "firewall_unsupported", "Unknown auxiliary target.")
                if disjoint:
                    continue
                if target in chains:
                    walk(target, (*ancestors, name))
                else:
                    safe = {"ACCEPT", "RETURN", "LOG", "NFLOG"}
                    if table == "nat":
                        safe |= {"SNAT", "MASQUERADE"}
                    require(target in safe, "firewall_delivery_conflict", "An auxiliary rule can alter delivery of a claimed TCP port.")
        # OUTPUT/POSTROUTING-only NAT cannot alter inbound destination delivery.
        # Still retain every rule in the digest and cross-check the full nft view.
        for name in (("PREROUTING", "INPUT") if table == "nat" else TABLE_HOOKS[table]):
            if name in chains:
                walk(name)


def _argument(rule, *names):
    values = [rule[i + 1] for i, field in enumerate(rule[:-1]) if field in names]
    require(len(values) <= 1, "firewall_unsupported", "Ambiguous firewall match.")
    return values[0] if values else None


def _port_matches(spec, ports):
    try:
        for item in spec.split(","):
            lower, _, upper = item.partition(":")
            if any(int(lower) <= port <= int(upper or lower) for port in ports):
                return True
        return False
    except ValueError:
        require(False, "firewall_unsupported", "Firewall ports must be numeric.")


def require_denied(chains, roots, ports, *, owned=None, allowed=()):
    """Conservative reachability for new external TCP, including interface paths.

    Rules that cannot match TCP/new/the exclusive ports are irrelevant. All other
    foreign ACCEPTs refuse, including broader sources and interface-specific rules.
    Established sessions are handled by backend exit, never claimed closed here.
    """
    visited = set()
    def walk(name, ancestors=()):
        require(name in chains and name not in ancestors, "firewall_unsupported", "Unknown or recursive firewall jump.")
        if name in visited:
            return
        visited.add(name)
        for rule in chains[name]:
            require("!" not in rule, "firewall_unsupported", "Negated firewall matches are unsupported.")
            if name == owned:
                require(rule in allowed, "firewall_drift", "Owned runtime exposure differs from the selected projection.")
                continue
            protocol = _argument(rule, "-p", "--protocol")
            if protocol in ("udp", "icmp", "ipv6-icmp", "icmpv6", "esp", "ah", "igmp", "41", "2"):
                continue
            require(protocol in (None, "tcp", "all", "6"), "firewall_unsupported", "Unknown firewall protocol.")
            if _argument(rule, "-i", "--in-interface") == "lo":
                continue
            states = _argument(rule, "--ctstate", "--state")
            if states and set(states.split(",")) <= {"ESTABLISHED", "RELATED", "INVALID"}:
                continue
            dport = _argument(rule, "--dport", "--destination-port", "--dports")
            if dport and not _port_matches(dport, ports):
                continue
            target = _argument(rule, "-j", "--jump", "-g", "--goto")
            require(target is not None, "firewall_unsupported", "Uninspectable firewall target.")
            if target in ("DROP", "REJECT", "RETURN", "LOG", "NFLOG"):
                continue
            require(target != "ACCEPT", "firewall_foreign_allow", "A foreign rule can admit an exclusive TCP port.")
            walk(target, (*ancestors, name))
    for root in roots:
        walk(root)
    if owned:
        # Every owned rule is a distinct ACCEPT, so a partial transition may have written them in any order.
        require(owned in visited and sorted(chains[owned]) == sorted(allowed),
                "firewall_drift", "The exact owned runtime chain must be reachable.")


def exposure_rules(instance_id, claims, bindings, family):
    chain = chain_name(instance_id)
    rules = []
    for claim in claims:
        require(claim.instance_id == instance_id and claim.owner == "nginx" and claim.socket.transport == "tcp",
                "firewall_scope", "Only this instance's exclusive TLS sockets may be exposed.")
        if claim.socket.family != family:
            continue
        binding = dict(bindings)[claim.role + "." + claim.listener]
        for source in binding.source_cidrs:
            if ipaddress.ip_network(source).version == family:
                destination = str(ipaddress.ip_network(claim.socket.address + ("/32" if family == 4 else "/128")))
                source_match = ("-s", source) if ipaddress.ip_network(source).prefixlen else ()
                rules.append((*source_match, "-d", destination, "-p", "tcp", "-m", "tcp", "--dport",
                              str(claim.socket.port), "-j", "ACCEPT"))
    return chain, tuple(dict.fromkeys(rules))


def _ports(claims):
    ports = tuple(sorted({claim.socket.port for claim in claims}))
    require(ports and not set(ports) & {*PUBLIC_PORTS, POSTGRES_PORT, REDIS_PORT},
            "firewall_scope", "Firewall ownership requires exclusive nonshared TCP ports.")
    return ports


def ufw_status(result):
    if result is not None and result.returncode == 0:
        first = result.stdout.splitlines()[:1]
        for status in ("active", "inactive"):
            if first == ["Status: " + status]:
                return status
    return None


def _http_rule(rule, port, family):
    """Match a fresh external TCP connection to a local unicast address.

    Return the jump target and its scope. A disjoint or logging rule has no target.
    Unsupported matches can neither establish an allow nor prove closure.
    """
    # A saved xt_comment match has one opaque argument, including any spaces.
    if "--comment" in rule:
        pos = rule.index("--comment")
        if pos < 2 or rule[pos - 2:pos] != ("-m", "comment") or pos + 1 >= len(rule):
            raise ValueError("Unsupported HTTP firewall comment.")
        rule = rule[:pos - 2] + rule[pos + 2:]
    scope = "all"
    log_only = False
    i = 0
    while i + 1 < len(rule):
        option, value = rule[i:i + 2]
        i += 2
        if option == "-j":
            if value in ("LOG", "NFLOG"):
                return None, scope
            if log_only or (i != len(rule) and not (value == "REJECT" and rule[i:-1] == ("--reject-with",))):
                break
            return value, scope
        if option == "-p":
            if value in ("udp", "icmp", "ipv6-icmp", "icmpv6", "esp", "ah", "igmp", "41", "2"):
                return None, scope
            if value not in ("tcp", "6", "all"):
                break
        elif option == "-i":
            if value == "lo":
                return None, scope
            scope = "restricted"
        elif option in ("-d", "--destination"):
            destination = ipaddress.ip_network(value)
            if (destination.version != family or destination.is_multicast or destination.is_unspecified
                    or destination.is_loopback or str(destination) == "255.255.255.255/32"):
                return None, scope
            if destination.prefixlen:
                scope = "restricted"
        elif option == "-s":
            source = ipaddress.ip_network(value)
            if source.version != family or source.is_loopback or source.is_multicast or source.is_unspecified:
                break
            if source.prefixlen:
                scope = "restricted"
        elif option in ("--dport", "--dports", "--destination-port"):
            if not any(low <= port <= high for low, high in _destination_port_ranges(value)):
                return None, scope
        elif option in ("--ctstate", "--state"):
            states = set(value.split(","))
            if states <= {"RELATED", "ESTABLISHED", "INVALID"}:
                return None, scope
            if "NEW" not in states:
                break
        elif option == "--dst-type":
            if value in ("MULTICAST", "BROADCAST"):
                return None, scope
            if value != "LOCAL":
                break
        elif option == "-m":
            # UFW's IPv6 routing-header deny cannot block an ordinary SYN.
            if value == "rt" and rule[i:] == ("--rt-type", "0", "-j", "DROP"):
                return None, scope
            if value == "recent":
                # Canonical UFW limit matches a fresh source below its hit count.
                mask = "255.255.255.255" if family == 4 else "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"
                for suffix in (("--rsource",), ("--mask", mask, "--rsource"), ("--rsource", "--mask", mask)):
                    recent = ("--name", "DEFAULT", *suffix)
                    if rule[i:] == ("--set", *recent):
                        return None, "record-source"
                    target = _namespace(family) + "-user-limit"
                    if rule[i:] == ("--update", "--seconds", "30", "--hitcount", "6", *recent, "-j", target):
                        return target, "repeat-source"
                break
            if value == "limit":
                log_only = True
            elif value not in ("addrtype", "tcp", "multiport", "conntrack", "state", "comment"):
                break
        elif option == "--comment" or (log_only and option in ("--limit", "--limit-burst")):
            continue
        else:
            break
    raise ValueError("Unsupported HTTP firewall match.")


def _http_port_state(tables, port, family):
    require_auxiliary_policy(tables, (port,))
    chains, policies = tables["filter"]["chains"], tables["filter"]["policies"]
    policy = policies.get("INPUT")
    if policy not in ("ACCEPT", "DROP"):
        return None
    visited = {}

    def walk(name, path):
        if name in path or len(path) >= 32:
            raise ValueError("Unsupported HTTP firewall jump.")
        if name in visited:
            return visited[name]
        verdict = "RETURN"
        recorded = False
        for rule in chains[name]:
            target, scope = _http_rule(rule, port, family)
            if scope == "record-source":
                if recorded:
                    raise ValueError("Ambiguous HTTP rate limit.")
                recorded = True
            if target is None:
                continue
            if target in chains:
                target = walk(target, (*path, name))
                if target == "RETURN":
                    continue
            elif target not in ("ACCEPT", "DROP", "REJECT", "RETURN"):
                raise ValueError("Unknown HTTP firewall target.")
            if target == "REJECT":
                target = "DROP"
            if scope == "repeat-source":
                if not recorded or target != "DROP":
                    raise ValueError("Unsupported HTTP rate limit.")
                continue
            if scope == "restricted":
                # Intersecting restrictions or an earlier conditional deny can
                # shadow an allow. Only an unconditional ACCEPT proves openness.
                verdict = "some-accept" if target == "ACCEPT" else None
            else:
                verdict = target
            break
        visited[name] = verdict
        return verdict

    verdict = walk("INPUT", ())
    if verdict == "RETURN":
        verdict = policy
    if verdict in ("ACCEPT", "some-accept"):
        return "open"
    if verdict == "DROP" and policy == "DROP":
        return "closed"
    return None


def _drop_layout(document, tables, family, backend):
    """Keep the iptables hooks and foreign tables that can change their input.

    Independent filter verdicts cannot reverse a DROP. An earlier hook can
    redirect the port or change delivery before the filter ever sees it.
    """
    version = "ip" if family == 4 else "ip6"
    foreign = {}
    retained = []
    for item in document["nftables"]:
        if not isinstance(item, dict) or len(item) != 1:
            return False
        kind, obj = next(iter(item.items()))
        if kind == "metainfo":
            retained.append(item)
            continue
        if not isinstance(obj, dict) or kind not in ("table", "chain", "rule"):
            return False
        namespace = obj.get("family")
        # Bridge and device hook priorities are outside the IP input pipeline.
        if namespace not in ("ip", "ip6", "inet"):
            return False
        if namespace in ("ip", "ip6") and namespace != version:
            continue
        table = obj.get("name") if kind == "table" else obj.get("table")
        if namespace == version and backend == "nf_tables" and table in tables:
            retained.append(item)
        else:
            foreign.setdefault((namespace, table), []).append(item)
    for items in foreign.values():
        chains = [item["chain"] for item in items if "chain" in item]
        early = any(c.get("hook") in ("ingress", "prerouting")
                    or c.get("hook") == "input" and c.get("prio") <= TABLE_HOOKS["filter"]["INPUT"][1]
                    for c in chains)
        if early:
            harmless = {"accept", "drop", "reject", "counter", "match", "log", "limit", "jump", "goto", "return"}
            if any(not isinstance(expr, dict) or len(expr) != 1 or next(iter(expr)) not in harmless
                   for item in items if "rule" in item for expr in item["rule"]["expr"]):
                return False
    require_nft_layout({"nftables": retained}, {family: tables}, {family: backend}, inspect_family=family)
    return True


def _nft_missing(host):
    # command_unavailable also covers a nonexecutable file or a missing loader.
    for directory in COMMAND_PATH.split(":"):
        try:
            host.paths.p(directory + "/nft").lstat()
        except FileNotFoundError:
            continue
        except OperationTimeout:
            raise
        except OSError:
            return False
        return False
    return True


def http_port_states(host, status, *, time_left=lambda: 5):
    """Observe TCP input per family. Only positive allows need complete nft evidence."""
    if status != "active":
        return None
    states = {family: dict.fromkeys(map(str, HTTP_PORTS)) for family in ("ipv4", "ipv6")}
    nft = None
    try:
        result = host.run(["nft", "-j", "list", "ruleset"], timeout=time_left())
        if result.returncode or result.stderr.strip():
            return states
        nft = json.loads(result.stdout)
        if not isinstance(nft, dict) or not isinstance(nft.get("nftables"), list):
            return states
    except OperationTimeout:
        raise
    except (CommandTimeout, OSError, ValueError, RecursionError):
        return states
    except DeployError as error:
        if error.code != "command_unavailable" or not _nft_missing(host):
            return states

    for family, binary in ((4, "iptables"), (6, "ip6tables")):
        try:
            tables = _live_tables(host, binary, time_left())
            complete = False
            if nft is not None:
                backend = _backend(host, binary, time_left())
                try:
                    require_nft_layout(nft, {family: tables}, {family: backend}, inspect_family=family)
                    complete = True
                except DeployError:
                    if not _drop_layout(nft, tables, family, backend):
                        continue
            for port in HTTP_PORTS:
                try:
                    verdict = _http_port_state(tables, port, family)
                    if verdict == "closed" or complete:
                        states["ipv" + str(family)][str(port)] = verdict
                except (DeployError, ValueError, RecursionError):
                    pass
        except OperationTimeout:
            raise
        except (DeployError, OSError, ValueError, KeyError, TypeError, AttributeError):
            pass
    return states


def closed_http_detail(states):
    if states and all(states[family][str(HTTPS_PORT)] == "closed" for family in ("ipv4", "ipv6")):
        return (f"Closed: IPv4 TCP {HTTPS_PORT}, IPv6 TCP {HTTPS_PORT}. The site is unreachable from the public side "
                "unless traffic arrives another way. " + PREPARE_GUIDE)
    return None


def _network_policy(routes, addresses):
    """Bind network configuration, not iproute2's traffic/age/link observations.

    Route destinations, gateways, devices, tables, metrics and address assignments
    remain covered. Countdown values and counters describe an observation instant,
    not a different policy. Expiry still changes the digest when an entry vanishes.
    """
    def ordered(values):
        return sorted(values, key=lambda value: json.dumps(value, sort_keys=True))
    route_observations = {"expires", "cache", "used", "lastuse", "users", "refcnt", "age"}
    interface_observations = {"stats", "stats64", "operstate", "carrier", "carrier_changes",
                              "carrier_up_count", "carrier_down_count"}
    address_observations = {"valid_life_time", "preferred_life_time", "tentative", "dadfailed", "deprecated", "optimistic"}
    interfaces = []
    for interface in addresses:
        value = {k: v for k, v in interface.items() if k not in interface_observations}
        if "flags" in value:
            value["flags"] = sorted(set(value["flags"]) - {"LOWER_UP", "RUNNING", "DORMANT"})
        value["addr_info"] = ordered({k: sorted(set(v) - address_observations) if k == "flags" else v for k, v in address.items()
                                      if k not in address_observations} for address in interface.get("addr_info", []))
        interfaces.append(value)
    return {"routes": {family: ordered({k: v for k, v in route.items() if k not in route_observations}
                                      for route in entries) for family, entries in routes.items()},
            "addresses": ordered(interfaces)}


def _backend(host, binary, timeout):
    version = host.run([binary, "--version"], timeout=timeout).stdout
    backend = re.search(r"\((legacy|nf_tables)\)", version)
    require(backend is not None, "firewall_unsupported", "Unknown iptables backend.")
    return backend.group(1)


def _live_tables(host, binary, timeout):
    response = host.run([binary + "-save"], timeout=timeout)
    require(not response.stderr.strip() and not re.search(r"warning|incompatible|unsupported", response.stdout, re.I),
            "firewall_unsupported", "The iptables compatibility decoder could not expose a complete ruleset.")
    tables = parse_tables(response.stdout)
    require("filter" in tables, "firewall_unsupported", "Missing filter table.")
    return tables


def observe(host, instance_id, claims, *, bindings=(), opened=False, integrated=True, retained_claims=()):
    """Read live policy, reload policy, interfaces/routes and other firewall owners."""
    chain = chain_name(instance_id)
    if not claims:
        return FirewallObservation(instance_id, boot_id(host), True,
                                   canonical_digest({"instance": instance_id, "public_sockets": []}), (), ())
    ports = _ports(claims)
    require(not set(ports) & {c.socket.port for c in retained_claims},
            "firewall_scope", "Retained listeners must not overlap the affected socket union.")
    require(all(c.instance_id == instance_id and c.owner == "nginx" and c.socket.transport == "tcp" for c in claims),
            "firewall_scope", "The firewall observation must name one instance's TCP edge sockets.")
    status = host.run(["ufw", "status"], timeout=5).stdout
    require(status.splitlines()[:1] == ["Status: active"], "firewall_inactive", "Activate default-deny UFW. " + PREPARE_GUIDE)
    files = {path: _read(host, path) for path in FILES}
    if integrated:
        for family, path in ((4, "/etc/ufw/before.rules"), (6, "/etc/ufw/before6.rules")):
            _require_owned_chain(files[path], instance_id, family=family)
    settings = _settings(files[FILES[0]])
    control = _settings(files[FILES[1]])
    require(settings.get("IPV6", "").lower() == "yes"
            and settings.get("DEFAULT_INPUT_POLICY") == settings.get("DEFAULT_FORWARD_POLICY") == "DROP"
            and settings.get("DEFAULT_OUTPUT_POLICY") in ("ACCEPT", "DROP")
            and settings.get("MANAGE_BUILTINS", "no") == "no"
            and settings.get("IPT_MODULES", "") == ""
            and settings.get("IPT_SYSCTL", "/etc/ufw/sysctl.conf") == "/etc/ufw/sysctl.conf",
            "firewall_default_deny", "UFW must persist dual-family default-deny without changing foreign built-ins.")
    require(control.get("ENABLED", "").lower() == "yes", "firewall_inactive", "Enable UFW at boot. " + PREPARE_GUIDE)
    for path, checksum in RELOAD_FILES.items():
        content = _read(host, path)
        require(hashlib.sha256(content.encode()).hexdigest() == checksum,
                "firewall_unsupported", "UFW reload machinery differs from the reviewed Ubuntu layout.")
        files[path] = content
    for path in ("/etc/ufw/before.init", "/etc/ufw/after.init"):
        hook = check_path(host.paths.p(path), "file")
        if hook.exists():
            # The reviewed ufw-init-functions invokes hooks only with shell -x.
            files[path] = _read(host, path)
            require(not hook.stat().st_mode & 0o111, "firewall_unsupported",
                    "Executable UFW reload hooks require a separately supported layout.")
    live, backends = {}, {}
    for family, binary in ((4, "iptables"), (6, "ip6tables")):
        backends[family] = _backend(host, binary, 5)
        tables = _live_tables(host, binary, 5)
        require_auxiliary_policy(tables, ports)
        chains, policies = tables["filter"]["chains"], tables["filter"]["policies"]
        require(policies.get("INPUT") == policies.get("FORWARD") == "DROP",
                "firewall_default_deny", "Live input and routed policies must both default to DROP.")
        _, expected = exposure_rules(instance_id, (*retained_claims, *(claims if opened else ())), bindings, family)
        require_denied(chains, ("INPUT", "FORWARD"), ports, owned=chain if integrated else None, allowed=expected)
        # Reload retains live hooks; boot recreates the standard hooks. Neither
        # view alone proves persistent closure when a live hook is missing.
        for initial in (tables, None):
            persisted = _reload_tables(files, family, settings, initial=initial)
            require_auxiliary_policy(persisted, ports)
            require_denied(persisted["filter"]["chains"], ("INPUT", "FORWARD"), ports, owned=chain if integrated else None)
        live[family] = tables
    nft = json.loads(host.run(["nft", "-j", "list", "ruleset"], timeout=5).stdout)
    require_nft_layout(nft, live, backends)
    for family, binary in ((4, "iptables"), (6, "ip6tables")):
        again = host.run([binary + "-save"], timeout=5)
        require(not again.stderr.strip() and not re.search(r"warning|incompatible|unsupported", again.stdout, re.I)
                and parse_tables(again.stdout) == live[family],
                "firewall_drift", "Kernel rules changed during the cross-backend observation.")
    routes = {}
    for family in (4, 6):
        routes[str(family)] = json.loads(host.run(["ip", "-j", "-" + str(family), "route", "show", "table", "all"], timeout=5).stdout)
    addresses = json.loads(host.run(["ip", "-j", "address", "show"], timeout=5).stdout)
    local = {a["local"] for interface in addresses for a in interface.get("addr_info", [])}
    require(all(c.socket.address in local for c in claims), "firewall_address_missing", "Bind only explicit addresses present on this host.")
    # Retain source operation order: an insertion index may only be valid against
    # earlier files, so these cannot be parsed as independent empty rulesets.
    persistent = {name: [shlex.split(line)[:2] if line.startswith(":") else shlex.split(line)
                         for raw in content.splitlines() if (line := raw.strip()) and not line.startswith("#")]
                  if name.endswith(".rules") else content for name, content in files.items()}
    return FirewallObservation(instance_id, boot_id(host), not opened,
                               canonical_digest({"instance_id": instance_id,
                                   "scope": sorted((asdict(c.socket) for c in claims), key=lambda v: (v["family"], v["address"], v["port"])),
                                   "live": live, "backends": backends, "persistent": persistent,
                                   **_network_policy(routes, addresses)}),
                               ports, tuple(c.socket for c in claims))


def persistent_projection(text, instance_id, *, family=4):
    """Add only owned chain/jump lines; preserve every existing byte and order."""
    chain = chain_name(instance_id)
    marker = "# Foundry network " + instance_id
    before_input = _namespace(family) + "-before-input"
    if marker in text:
        require(text.count(marker + " chain") == text.count(marker + " jump") == 1
                and f":{chain} - [0:0]\n" in text and f"-A {before_input} -j {chain}\n" in text,
                "firewall_ownership", "Owned UFW integration has drifted.")
        return text
    require(chain not in text and text.count("*filter\n") == 1 and "-A " + before_input + " " in text,
            "firewall_unsupported", "UFW has no suitable explicit before-input integration.")
    text = text.replace("*filter\n", "*filter\n" + marker + " chain\n:" + chain + " - [0:0]\n", 1)
    position = text.index("-A " + before_input + " ")
    return text[:position] + marker + " jump\n-A " + before_input + " -j " + chain + "\n" + text[position:]


def _require_owned_chain(text, instance_id, *, family=4):
    marker, chain = "# Foundry network " + instance_id, chain_name(instance_id)
    before_input = _namespace(family) + "-before-input"
    require(text.count(marker + " chain\n:" + chain + " - [0:0]\n") == 1
            and text.count(marker + " jump\n-A " + before_input + " -j " + chain + "\n") == 1,
            "firewall_ownership", "Only the exact instance-owned chain may be changed.")


def install_closed(host, instance_id, claims, *, reviewed_sha256):
    before = observe(host, instance_id, claims, integrated=False)
    require(before.sha256 == reviewed_sha256, "firewall_plan_stale", "Firewall state changed after review.")
    # Both projections are validated before the first write. A partial write contains no allows.
    updates = [(path, persistent_projection(_read(host, path), instance_id, family=family))
               for family, path in ((4, "/etc/ufw/before.rules"), (6, "/etc/ufw/before6.rules"))]
    for path, content in updates:
        host.owned_write(host.paths.p(path), content, mode=0o640)
    host.run(["ufw", "reload"], timeout=30)
    return observe(host, instance_id, claims)


def withdraw(host, instance_id, claims, *, retained_claims=(), bindings=()):
    """Attempt both families even if one fails; no partial-success evidence."""
    if not claims:
        return observe(host, instance_id, claims)
    for family, path in ((4, "/etc/ufw/before.rules"), (6, "/etc/ufw/before6.rules")):
        _require_owned_chain(_read(host, path), instance_id, family=family)
    failure = None
    for family, binary in ((4, "iptables"), (6, "ip6tables")):
        try:
            chain, rules = exposure_rules(instance_id, retained_claims, bindings, family)
            _replace_runtime(host, binary, chain, rules)
        except Exception as error:
            failure = error
    if failure:
        raise failure
    return observe(host, instance_id, claims, retained_claims=retained_claims, bindings=bindings)


def _replace_runtime(host, binary, chain, rules):
    content = (TEMPLATES / "firewall-runtime.rules").read_text().replace("@CHAIN@", chain)
    content = content.replace("@RULES@", "\n".join("-A " + chain + " " + " ".join(rule) for rule in rules))
    host.run([binary + "-restore", "--noflush", "--wait", "5"], input=content, timeout=10)


def open_runtime(host, instance_id, claims, bindings, *, closed_sha256, authorize, retained_claims=()):
    """authorize re-observes the admission/permits, backend identities and health.

    A caller must journal opening intent first. Any unknown result remains pending;
    this function cannot commit admission. Reload/reboot destroys these allows.
    """
    require(observe(host, instance_id, claims, bindings=bindings, retained_claims=retained_claims).sha256 == closed_sha256,
            "firewall_plan_stale", "Closed firewall evidence changed before opening.")
    require(authorize() is True, "admission_required", "Fresh public-opening authority is required.")
    if not claims:
        return observe(host, instance_id, claims)
    try:
        for family, binary in ((4, "iptables"), (6, "ip6tables")):
            chain, rules = exposure_rules(instance_id, (*retained_claims, *claims), bindings, family)
            _replace_runtime(host, binary, chain, rules)
        require(authorize() is True, "admission_required", "Public-opening authority changed.")
        return observe(host, instance_id, claims, bindings=bindings, opened=True, retained_claims=retained_claims)
    except Exception:
        withdraw(host, instance_id, claims, retained_claims=retained_claims, bindings=bindings)
        raise
