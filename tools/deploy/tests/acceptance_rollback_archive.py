"""Rollback and inventory drills on the operator phase's disposable systemd host."""
import copy
import hashlib
import io
import json
import os
from pathlib import Path
import secrets
import shlex
import sys
import tarfile
import tempfile
import uuid
from unittest.mock import patch


def version():
    return "20261201T120000Z-" + uuid.uuid4().hex[:8]


def variant(source, *, copies, separate_leaves=False):
    """Keep the real fixture binary, independently freeze placement, version and artifact tuples."""
    from contracts import ReleaseDeclaration, atomic_json
    from topology import parse_topology
    with tarfile.open(source / "app.tar.gz") as tar:
        files = {m.name: tar.extractfile(m).read() for m in tar if m.isfile()}
    manifest = json.loads(files.pop("manifest.json"))
    old, new = manifest["version"], version()
    manifest["version"] = new
    files = {k.replace("private-source-maps/" + old + "/", "private-source-maps/" + new + "/"): v for k, v in files.items()}
    deployment = manifest["deployment"]
    for row in deployment["inventory"]:
        row["path"] = row["path"].replace("private-source-maps/" + old + "/", "private-source-maps/" + new + "/")
    deployment["profile"]["placement"]["copies"] = copies
    if separate_leaves:
        topology = deployment["topology"]
        topology["artifacts"]["relay"]["version"] = "fixture-2"
        topology["artifacts"]["second"] = copy.deepcopy(topology["artifacts"]["relay"])
        first, = deployment["artifacts"]
        path = "deploy/artifacts/second.bin"
        deployment["artifacts"].append({**first, "artifact": "second", "path": path})
        member = next(m for m in deployment["inventory"] if m["path"] == first["path"])
        deployment["inventory"].append({**member, "path": path})
        files[path] = files[first["path"]]
        deployment["topology_sha256"] = manifest["topology_sha256"] = parse_topology(topology).sha256
    manifest["deployment"] = ReleaseDeclaration.parse(deployment).projection()
    manifest["files"] = {name: hashlib.sha256(data).hexdigest() for name, data in files.items()}
    destination = source.parent / new
    destination.mkdir()
    atomic_json(destination / "manifest.json", manifest)
    files["manifest.json"] = json.dumps(manifest).encode()
    with tarfile.open(destination / "app.tar.gz", "w:gz", compresslevel=1) as tar:
        for name, data in files.items():
            item = tarfile.TarInfo(name)
            item.size, item.mode = len(data), 0o755 if name == "artisan" else 0o644
            tar.addfile(item, io.BytesIO(data))
    return destination


def host_fixture(request):
    """Only the guarded operator host can arrange synthetic absence or inspect private test inputs."""
    import artifacts
    from acceptance_support import WORK, guard, run
    from contracts import ReleaseDeclaration, digest, read_json
    import feature_lifecycle
    import feature_maintenance
    from host import Host
    import release
    import services
    from topology import parse_topology
    guard()
    host = Host()
    project = read_json(WORK / "operator/project.json")
    registry = host.read_registry()
    entry = registry["instances"][request["instance"]]
    assert entry["project_id"] == project["id"] and len(registry["instances"]) == 1
    base = host.paths.opt(entry["name"])
    counter = host.paths.data(entry["name"]) / "hostdrill/observed-commands"
    action = request["action"]
    if action == "counters":
        run(["runuser", "-u", entry["name"], "--", "mkdir", "-p", str(counter)])
        return
    if action == "names":
        return {"releases": sorted(p.name for p in (base / "releases").glob("*") if release.valid_version(p.name)),
                "artifact_trees": sorted(str(p.relative_to(base / "artifacts")) for p in (base / "artifacts").glob("*/*/*/*")
                                         if p.is_dir() and len(p.name) == 64)}
    if action == "nonroot":
        response = run(["runuser", "-u", "nobody", "--", "/usr/local/bin/foundry-host-report", "--pretty"], check=False)
        report = json.loads(response.stdout)
        item, = report["projects"][0]["instances"]
        assert item["instance_id"] == request["instance"]
        assert "releases" not in (item.get("admission_use") or {}) and "artifact_trees" not in (item.get("admission_use") or {})
        return
    if action == "partial":
        # Independent, unwitnessed stock. The incomplete directory and the large declaration
        # are different objects, so an incomplete scan cannot explain the oversized count.
        partial = base / "releases" / version()
        partial.mkdir()
        large = base / "releases" / version()
        large.mkdir()
        host.owned_write(large / "manifest.json", json.dumps({"schema": 1, "version": large.name,
            "instance_id": request["instance"], "project_id": project["id"],
            "files": {"public/file-" + str(i): "0" * 64 for i in range(4097)}}))
        orphan = base / "artifacts/fixture-orphan/v1" / ("linux-" + entry["profile"]["architecture"]) / ("f" * 64)
        orphan.mkdir(parents=True, mode=0o555)
        return
    target = request["target"]
    assert release.valid_version(target)
    tree = release.release_path(host, entry, target)
    current = release.current_version(host, entry)
    holding = base / "operator-drill"
    holding.mkdir(mode=0o700, exist_ok=True)
    if action == "legacy":
        assert target != current and not tree.exists()
        source = release.release_path(host, entry, current)
        manifest = read_json(source / "manifest.json")
        topology = parse_topology({"schema": 1, "roles": [{"name": "http"}]})
        legacy = {**entry, "profile": release.legacy_profile(entry["profile"]), "topology": topology.projection()}
        names = {name.replace(current, target): name for name in manifest["files"] if release.allowed_file(name)}
        del manifest["deployment"]
        manifest.update(schema=1, version=target, topology_sha256=topology.sha256,
                        files={name: manifest["files"][original] for name, original in names.items()})
        with tempfile.TemporaryDirectory(dir=WORK) as temporary:
            archive = Path(temporary) / "app.tar.gz"
            with tarfile.open(archive, "w:gz", compresslevel=1) as tar:
                for name, original in names.items():
                    tar.add(source / original, arcname=name, recursive=False)
                data = json.dumps(manifest).encode()
                info = tarfile.TarInfo("manifest.json")
                info.size = len(data)
                tar.addfile(info, io.BytesIO(data))
            checksum = digest(archive)
            release.unpack_archive(host, archive, tree, legacy, checksum, reviewed=True)
            release.persist_declaration(host, legacy, manifest, topology.projection(), legacy["profile"], checksum)
        return
    if action == "legacy-descriptor":
        import runtime_config
        assert target == current and read_json(tree / "manifest.json")["schema"] == 1
        assert release.app(host, entry, tree, "config:check", check=False).returncode == 0
        # Select a missing descriptor for this console invocation only.
        missing = tree / ("missing-" + uuid.uuid4().hex)
        assert not missing.exists()
        with patch.object(runtime_config, "console_binding_descriptor", return_value=missing):
            failed = release.app(host, entry, tree, "config:check", check=False)
        assert failed.returncode != 0, "Legacy config:check accepted a missing selected descriptor"
        return
    if action == "hide-release":
        assert tree.is_dir() and target != current
        tree.rename(holding / target)
        return
    saved = tree if tree.exists() else holding / target
    manifest = read_json(saved / "manifest.json")
    refs = artifacts.references(ReleaseDeclaration.parse(manifest["deployment"]))
    peers = [artifacts.published_path(host, entry["name"], ref) for ref in refs]
    if action in ("hide-leaf", "damage", "repair", "deny-execute", "allow-execute"):
        assert target != current and [r.artifact for r in refs] == ["relay", "second"]
        selected = read_json(release.release_path(host, entry, current) / "manifest.json")
        assert not set(refs).intersection(artifacts.references(ReleaseDeclaration.parse(selected["deployment"])))
        if action in ("deny-execute", "allow-execute"):
            member = peers[1] / "relay"
            before, after = (0o555, 0o444) if action == "deny-execute" else (0o444, 0o555)
            assert member.stat().st_mode & 0o777 == before
            member.chmod(after)
        elif action == "hide-leaf":
            peers[0].rename(holding / (target + "-relay"))
        else:
            member = peers[1] / "relay"
            original = holding / (target + "-member")
            if action == "damage":
                member.rename(original)
                host.owned_write(member, b"fixture-only damaged peer", mode=0o555)
            else:
                original.replace(member)
        return
    assert action == "snapshot"
    store, _, inventory, _ = feature_lifecycle.load(host, entry)
    leaf_state = {}
    for peer in peers:
        if peer.exists():
            leaf_state[str(peer)] = [peer.stat().st_ino, peer.stat().st_mode,
                [(str(p.relative_to(peer)), p.stat().st_ino, p.stat().st_mode, digest(p))
                 for p in sorted(peer.rglob("*")) if p.is_file()]]
        else:
            leaf_state[str(peer)] = None
    result = {"current": os.readlink(base / "current"), "version": current, "leaves": leaf_state,
              "commands": sorted(p.name for p in counter.iterdir()), "resolution": inventory.resolution.id,
              "placement": entry["profile"].get("placement"), "units": {},
              "holds": sorted(inventory.units[k] for k in feature_maintenance.active_holds(host, entry, inventory) if k in inventory.units)}
    enabled = services.enabled_units(host, inventory.units)
    for identity, unit in inventory.units.items():
        state = release.service(host, unit)
        result["units"][unit] = [identity.role, identity.ordinal, identity in enabled, state["MainPID"], state["InvocationID"]]
    if "relay" in inventory.roles:
        relay = inventory.identity("relay")
        origin = store._retained_records(inventory.resolution).get(relay)
        paths = services.ServicePaths.for_unit(relay, origin["resolution_id"] if origin else inventory.resolution.id)
        token = json.loads(Path(paths.config("private", "rendered-template", "relay.yaml")).read_text().removeprefix("token: "))
        result["token_sha256"] = hashlib.sha256(token.encode()).hexdigest()
    return result


class Scenarios:
    def __init__(self, cli, ssh, project, profile, first):
        self.cli, self.ssh, self.project, self.profile = cli, ssh, project, profile
        self.first = first

    def fixture(self, action, target=None):
        request = {"action": action, "instance": self.profile["instance_id"], "target": target}
        return json.loads(self.ssh.command("python3 -B /verification/deploy/tests/acceptance_rollback_archive.py",
                                          input=json.dumps(request).encode()))

    def request(self, action, **args):
        return self.ssh.request(action, {"project": self.project, "profile": self.profile, **args})

    def command(self, action, **args):
        with patch.dict(os.environ, {"ACTION": action, **args}):
            self.cli.deploy(self.project, self.profile, {})

    def unit_command(self, action, version, **arguments):
        with patch.object(self.cli, "display", wraps=self.cli.display) as output, patch.object(
                self.cli, "say", wraps=self.cli.say) as messages:
            self.command(action, **arguments)
        status, = [json.loads(call.args[0]) for call in messages.call_args_list
                   if call.args[0].startswith("{") and '"admission_use"' in call.args[0]]
        assert status["admission_use"]["releases"]["observed"] >= 1
        receipt = output.call_args.args[0]
        assert receipt["ok"] and "admission_use" not in receipt
        if action in ("down", "up"):
            assert receipt["maintenance"]["down"] == (action == "down")
        else:
            assert receipt["version"] == version

    def review(self, directory, *, activate=False):
        archive = directory / "app.tar.gz"
        with self.ssh.temporary() as staging:
            path = staging + "/app.tar.gz"
            self.ssh.upload(archive, path)
            args = dict(operation_id=str(uuid.uuid4()), archive=path, archive_sha256=self.cli.digest(archive))
            plan = self.request("release-plan", **args)
            assert plan["release"] == directory.name
            if activate:
                self.request("activate", **args, plan_token=plan["plan_token"], confirm=True)

    def rollback(self, target, current, **args):
        self.command("rollback", TARGET=target, EXPECTED_CURRENT=current, **args)
        self.profile = self.request("sync")["profile"]

    def stock(self):
        names = self.fixture("names")
        for _ in range(2):
            status = self.request("status")
            report, _ = self.ssh.report()
            item, = report["projects"][0]["instances"]
            assert item["instance_id"] == self.profile["instance_id"]
            for family in names:
                block = status["admission_use"][family]
                assert block == item["admission_use"][family]
                assert block["reclaimable"] == block["detached"] == 0 and block["bound"] is None
                assert block["used"] == block["observed"] == len(names[family])
        self.fixture("nonroot")
        assert names == self.fixture("names")
        return status["admission_use"], names

    def preselection(self):
        self.fixture("counters")
        stock, _ = self.stock()
        assert stock["releases"]["observed"] == stock["artifact_trees"]["observed"] == 0

    def refusal(self, code, target, current):
        before = self.fixture("snapshot", target)
        try:
            self.rollback(target, current)
        except self.cli.RemoteError as error:
            assert error.code == code, str(error)
            reason = error.detail
        else:
            raise AssertionError("Expected a structured remote refusal: " + code)
        assert before == self.fixture("snapshot", target)
        return reason

    def reviewed_rollback(self):
        self.second = variant(self.first, copies=2, separate_leaves=True)
        self.later = variant(self.first, copies=1)
        first, target = self.first.name, self.second.name
        self.review(self.second)
        before = self.fixture("snapshot", target)
        assert sum(s.startswith("db:seed.") for s in before["commands"]) == 1
        self.refusal("stale_current", target, target)
        self.fixture("hide-leaf", target)
        original = type(self.ssh).request
        reviews = []
        def observe(transport, action, request, tools=None):
            if action in ("release-plan", "restore", "rollback"):
                reviews.append(action)
            return original(transport, action, request, tools)
        assert list(self.fixture("snapshot", target)["leaves"].values()).count(None) == 1, "Mode refusal requires one missing peer"
        self.fixture("deny-execute", target)
        try:
            with patch.object(type(self.ssh), "rollback_upload", side_effect=AssertionError("Unexpected upload")), \
                    patch.object(type(self.ssh), "request", observe):
                detail = self.refusal("rollback_artifacts_required", target, first)
            assert reviews == ["release-plan"], detail
            print("PASS surviving executable mode refused at first review; MainPID and InvocationID unchanged:", detail, flush=True)
        finally:
            self.fixture("allow-execute", target)
        def wrong_archive(transport, action, req, tools=None):
            if action == "restore":
                archive = self.first / "app.tar.gz"
                req = {**req, "archive_sha256": self.cli.digest(archive)}
            return original(transport, action, req, tools)
        upload = type(self.ssh).rollback_upload
        with patch.object(type(self.ssh), "request", wrong_archive), \
                patch.object(type(self.ssh), "rollback_upload", lambda transport, _: upload(transport, self.first / "app.tar.gz")):
            self.refusal("release_identity", target, first)
        self.fixture("damage", target)
        self.refusal("rollback_artifacts_required", target, first)
        self.fixture("repair", target)
        token = secrets.token_urlsafe(32)
        self.request("config-set", secrets={"configuration": {"FOUNDRY_SERVICE_SECRET__RELAY_TEMPLATE_TOKEN": token}}, confirm=True)
        self.unit_command("stop", first, ROLE="copies", COPY="2")
        self.unit_command("down", first)
        before = self.fixture("snapshot", target)
        assert before["token_sha256"] == hashlib.sha256(token.encode()).hexdigest()
        self.rollback(target, first)
        after = self.fixture("snapshot", target)
        assert after["version"] == target and before["commands"] == after["commands"]
        assert after["placement"] == before["placement"] and after["placement"]["copies"] == 2
        assert after["holds"] == before["holds"] and after["holds"]
        copies = {r[1]: r[2] for r in after["units"].values() if r[0] == "copies"}
        assert copies == {1: True, 2: False}
        assert after["token_sha256"] == hashlib.sha256(token.encode()).hexdigest()
        assert all(after["leaves"].values())
        print("PASS archive restore and rollback", flush=True)
        self.unit_command("up", target)
        self.unit_command("restart", target, ROLE="copies", COPY="2")
        with patch.object(type(self.ssh), "rollback_upload", side_effect=AssertionError("Unexpected upload")):
            self.rollback(first, target)
            self.rollback(target, first)
        print("PASS retained schema-2 rollback without upload", flush=True)

    def lost_response(self):
        target, legacy = self.first.name, version()
        commands = self.fixture("snapshot", target)["commands"]
        self.fixture("legacy", legacy)
        with patch.object(type(self.ssh), "rollback_upload", side_effect=AssertionError("Unexpected upload")):
            self.rollback(legacy, self.second.name)
        self.fixture("legacy-descriptor", legacy)
        print("PASS retained legacy rollback validates its selected schema-1 descriptor", flush=True)
        assert self.profile["schema"] == 2 and self.request("sync", rollback_observation=True)["is_feature"]
        self.fixture("hide-release", target)
        before = self.fixture("snapshot", target)
        assert before["commands"] == commands
        receipt, uploads, tokens = {}, [], []
        real_run = self.cli.subprocess.run
        invoke = self.cli.privileged_command
        installed = self.cli.INSTALLED
        def drop(argv, **options):
            response = real_run(argv, **options)
            if argv[-1] == invoke(installed + " restore"):
                request = json.loads(options["input"])
                if "archive" in request:
                    uploads.append(request["archive"])
            if argv[-1] == invoke(installed + " rollback") and response.returncode == 0:
                tokens.append(json.loads(options["input"])["plan_token"])
                receipt.update(json.loads(response.stdout))
                return self.cli.subprocess.CompletedProcess(argv, 255, b"", b"connection dropped")
            return response
        operation = str(uuid.uuid4())
        with patch.object(self.cli.subprocess, "run", drop):
            try:
                self.rollback(target, legacy, OPERATION=operation)
            except self.cli.LocalError as error:
                assert "outcome of the mutation is unknown" in str(error)
            else:
                raise AssertionError("Expected lost rollback response")
        assert receipt["version"] == target and len(uploads) == 1
        self.ssh.command("test ! -e " + shlex.quote(uploads[0]))
        (self.first / "app.tar.gz").unlink()
        after = self.fixture("snapshot", target)
        assert after["version"] == target and after["placement"] == receipt["profile_update"]["placement"]
        assert before["commands"] == after["commands"] and after["placement"]["copies"] == 2
        self.profile = receipt["profile_update"]
        self.review(self.later, activate=True)
        later = self.request("sync")["profile"]
        assert later["placement"]["copies"] == 1
        before = self.fixture("snapshot", target)
        with patch.object(self.cli, "display", wraps=self.cli.display) as shown:
            self.command("rollback", OPERATION=operation)
        assert [shown.call_args_list[0].args[0]["plan_token"]] == tokens and shown.call_args.args[0] == receipt
        assert before == self.fixture("snapshot", target) and before["version"] == self.later.name
        self.profile = self.cli.read_json(self.cli.ROOT / "deploy/environments" / (later["environment"] + ".json"))
        assert self.profile == later and self.later.name in self.cli.known_releases(later)

    def inventory(self):
        self.fixture("partial")
        stock, names = self.stock()
        # The original and later releases share one relay tuple. The reviewed-only
        # version adds two independent leaves, and the fixture adds one orphan.
        assert len(names["artifact_trees"]) == 4 and stock["artifact_trees"]["unknown"] == 1
        assert stock["releases"]["inventory_incomplete"] and stock["releases"]["oversized_count"] >= 1
        assert stock["releases"]["unknown"] >= 2 and stock["releases"]["size_incomplete"]
        print("PASS real rollback semantics, SSH refusals, lost response replay, root and non-root inventory")


if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
    print(json.dumps(host_fixture(json.load(sys.stdin))))
