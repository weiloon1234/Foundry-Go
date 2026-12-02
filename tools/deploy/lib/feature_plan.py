"""Private release preparation and public, digest-bound review before admission changes."""
from pathlib import Path
from dataclasses import asdict

import admission
import artifacts
import dns
import feature_lifecycle as lifecycle
import feature_network
import listeners
import operations
import packages
import runtime_config
import release_publication
import rollback_archive
import services
from contracts import unit_selection_names
from contracts import (Deployment, DeployError, ReleaseDeclaration, RuntimeResolution, atomic_json,
                       canonical_digest, contract_uuid, digest, is_feature, read_json, require)
from topology import parse_profile, parse_topology


def observations(host, registry, entry, topology, profile, operation_id):
    import release
    import feature_maintenance
    package = packages.inspect(host, feature_network.package_topology(topology), profile)
    enabled, units = [], {}
    if "deployment_selection" in entry:
        _, _, current, _ = lifecycle.load(host, entry)
        enabled = list(unit_selection_names(services.enabled_units(host, current.units)))
        units = {name.record_key: release.service(host, unit) for name, unit in current.units.items()}
        network = feature_network.plan(host, current.topology, current.profile, package, entry=entry, review_operation=operation_id)
    else:
        network = feature_network.plan(host, topology, profile, package, entry=entry)
    return {"host_revision": registry["revision"], "configuration_revision": entry["configuration_revision"],
            "current_release": release.current_version(host, entry),
            "maintenance": feature_maintenance.live(host, entry), "maintenance_hold": feature_maintenance.record(host, entry),
            "current_resolution": entry.get("deployment_selection", {}).get("selected_resolution_id"),
            "packages": package, "network": network, "enabled": enabled, "units": units,
            "dns": [listeners.external_dns(binding, listeners.observe_dns(binding)) for _, binding in profile.listeners
                    if binding.dns_mode == "external"]}



def retained_artifacts(host, entry, declaration, progress):
    roots = {}
    missing = False
    for reference, payload in zip(artifacts.references(declaration), declaration.artifacts):
        try:
            tree, mode = rollback_archive.published_peer(host, entry, reference, payload, progress)
            if mode is None:
                missing = True
                continue
        except OSError:
            raise DeployError("rollback_artifacts_required",
                "Target artifact tree cannot be inspected. Have the administrator check access before retrying.") from None
        except DeployError:
            raise DeployError("rollback_artifacts_required", "The existing target artifact tree failed verification. "
                "Have the administrator restore the verified published tree before retrying.") from None
        roots[reference.artifact] = [lifecycle.absolute(host, tree), reference.sha256]
    return roots, missing


def retained_release(host, entry, target):
    import release
    path = admission.protected_path(host, release.release_path(host, entry, target), "directory")
    if admission._mode(path) is None:
        require(admission._mode(path.parent) is not None, "rollback_release_directory",
                "The managed releases directory is missing. Inspect the host before retrying.")
        release_publication.prove_absent_release(host, entry, target)
        raise DeployError("rollback_payload_absent", "Published rollback target is absent. "
                          "Use current workstation tools to supply its release archive.")
    manifest = admission.read_owned(host, path / "manifest.json", lambda v: v)
    require(isinstance(manifest, dict) and manifest.get("version") == target,
            "release_conflict", "Target directory and manifest version differ.")
    recorded = release.target_declaration(host, entry, manifest, historical=manifest.get("schema") == 2)
    require(release.legacy_profile(recorded["profile"]) == release.legacy_profile(entry["profile"]),
            "release_identity", "Target profile belongs to different host infrastructure.")
    if manifest.get("schema") == 1:
        release.verified_release(host, entry, manifest, reviewed=True)
        return manifest, release.runtime_declaration({"schema": 1, "topology": recorded["topology"],
                                                    "profile": recorded["profile"]}), path, {}, recorded["archive_sha256"]
    proof = release_publication.validate_existing(host, entry, target, recorded["manifest_sha256"])
    release.verified_release(host, entry, manifest, reviewed=True, protected=True)
    release.verify_rollback_access(host, entry, path, manifest)
    declaration = ReleaseDeclaration.parse(manifest["deployment"])
    roots, missing = retained_artifacts(host, entry, declaration, {})
    if missing or not proof:
        artifacts.verify_release_members(declaration, path, exact=True, uid=artifacts.publication_uid(host))
    admission._fsync_directory(path.parent)
    release_publication.record(host, entry, manifest, best_effort=not missing)
    require(not missing, "rollback_payload_absent",
            "Published rollback artifact is absent. Use current workstation tools to supply its release archive.")
    return manifest, declaration, path, roots, recorded["archive_sha256"]


def plan(host, project, profile, archive, checksum, operation_id, configuration=None, *, target=None, expected_current=None,
         historical_review=False):
    import release
    operation_id = contract_uuid(operation_id)
    with host.lock("host"), host.lock(profile["instance_id"]):
        registry, entry = host.require_identity(project, profile)
        require(is_feature(entry), "capability_unavailable", "The instance classification changed; refresh the deployment profile.")
        action = "rollback" if target is not None else "activate"
        binding = rollback_archive.guard(host, entry, operation_id, action, registry=registry, target=target,
                                         expected_current=expected_current, checksum=checksum)
        if historical_review:
            require(target is not None and not configuration and (archive is None) == (checksum is None),
                    "invalid_rollback", "Rollback requires a target, current release and no private changes.")
            replay = rollback_archive.lookup(host, registry, entry, project, operation_id, target, expected_current, binding,
                                             upload=archive is not None)
            if replay is not None:
                return replay
            require(release.valid_version(target) and release.valid_version(expected_current)
                    and release.current_version(host, entry) == expected_current, "stale_current",
                    "Review an explicit rollback target against the current release.")
            import feature_maintenance
            require(feature_maintenance.pending_reconciliation(host, entry, allow_start=True) is None,
                    "maintenance_changed", "Run ACTION=status to reconcile maintenance, then review rollback again.")
        runtime_config.validate_configuration_inputs(host, entry, configuration, archive=archive, checksum=checksum)
        path = operations.directory(host, operation_id) / "release-plan.json"
        if admission._mode(path) is not None:
            store = admission.AdmissionStore(host, profile["instance_id"])
            require(store.trail_instance(entry, operation_id, path.parent) == store.instance_id,
                    "operation_identity", "This cached review belongs to another instance.")
            saved = admission.read_owned(host, path, lambda value: value)
            public = saved["public"]
            same = (public["action"] == "rollback" and target == public["release"]
                    and expected_current == public["expected_current"]) if target is not None else (
                    public["action"] == "activate" and checksum == public["archive_sha256"]
                    and digest(Path(archive)) == checksum)
            require(same and not configuration, "operation_identity", "Use a fresh operation UUID for a changed review.")
            if target is not None and saved["manifest"]["schema"] == 2:
                manifest = saved["manifest"]
                release.verify_rollback_access(host, entry, release.release_path(host, entry, target), manifest)
                _, missing = retained_artifacts(host, entry, ReleaseDeclaration.parse(manifest["deployment"]), {})
                require(not missing, "rollback_artifacts_required", "The reviewed artifact tree is no longer present.")
            return public
        lifecycle.compact_history(host, entry, {operation_id})
        lifecycle.refuse_replayed_operation(host, entry, operation_id)
        store = admission.AdmissionStore(host, profile["instance_id"])
        store.require_launch_slot(entry)
        state = host.load_state(entry)
        release.require_idle(state)
        admission.AdmissionStore(host, profile["instance_id"]).require_cleanup_clear()
        rollback = target is not None
        publish = False
        if rollback:
            require(release.valid_version(target) and release.current_version(host, entry) == expected_current,
                    "stale_current", "Review an explicit rollback target against the current release.")
            require(not configuration and (historical_review or archive is None and checksum is None),
                    "invalid_rollback", "Rollback retains current credentials; private restoration is a separate operation.")
            if archive is not None:
                import rollback_import
                rollback_import.restore(host, registry, entry, operation_id, target, expected_current, Path(archive), checksum)
            manifest, declaration, target_path, roots, checksum = retained_release(host, entry, target)
        else:
            request = {"operation_id": operation_id, "archive": str(archive), "archive_sha256": checksum}
            prepared = path.with_name("prepared-release.json")
            if prepared.exists():
                prior = admission.read_owned(host, prepared, lambda v: v)
                require(prior["archive_sha256"] == checksum and digest(Path(archive)) == checksum,
                        "operation_identity", "Release review UUID belongs to another archive.")
                manifest, roots = prior["manifest"], prior["roots"]
                declaration = ReleaseDeclaration.parse(manifest["deployment"])
                target_path = release.verified_release(host, entry, manifest, reviewed=True)
            else:
                manifest = release.unpack_archive(host, Path(archive), None, entry, checksum, reviewed=True)
                declaration = ReleaseDeclaration.parse(manifest["deployment"])
                publish = True
        topology = parse_topology(declaration.topology_json)
        target_profile = (release.target_declaration(host, entry, manifest)["profile"]
                          if not publish or release.declaration_index(host, entry, manifest).exists() else declaration.profile_json)
        candidate_profile = parse_profile(target_profile, topology)
        import feature_maintenance
        feature_maintenance.stopped_roles(topology)
        application, changes = runtime_config.configuration_parts(configuration or {}, topology=topology)
        require(not application, "invalid_configuration", "Release review accepts only declared service secrets; use config for application changes.")
        requirements, private = runtime_config.review_intent_inputs(host, entry, topology, candidate_profile, changes)
        if publish:
            target_path, roots, verified = lifecycle.prepare_release(host, entry, request, manifest, declaration, topology, candidate_profile)
            admission.protected_directory(host, path.parent, 0o700)
            preparation = {"archive_sha256": checksum, "manifest": manifest, "roots": roots}
            if not verified:
                preparation["publication_verified"] = False
            atomic_json(prepared, preparation, mode=0o600)
        if private is None:
            require(not rollback, "rollback_secret_required", "Target requires a secret absent from current configuration; rotate configuration explicitly before rollback.")
            return {"ok": False, "operation_id": operation_id, "required_service_secrets": requirements}
        intent, configuration_intent = runtime_config.stage_review_intents(host, entry, topology, candidate_profile, changes, private)
        paths = runtime_config.read_service_secret_intent(host, entry, intent, topology, candidate_profile)
        if configuration_intent:
            config, values = runtime_config.read_configuration_revision(host, entry, configuration_intent)
            paths = config["paths"]
        else:
            values = runtime_config.validate_runtime_environment(host, entry)
        previous, affected = None, None
        if "deployment_selection" in entry:
            _, selection, previous, prior_launch = lifecycle.load(host, entry)
            if previous.profile.placement != candidate_profile.placement:
                affected = lifecycle.changed_release_units(host, entry, previous, prior_launch, declaration,
                    target_path, roots, candidate_profile, paths)
            else:
                affected = set(previous.units)
            from contracts import AdmissionDisposition
            if (selection.admission.disposition is not AdmissionDisposition.COMMITTED
                    or previous.topology.shared_directories and affected & previous.units.keys() &
                    set(lifecycle.expand_placement(topology, candidate_profile.instance_id, candidate_profile.placement))):
                affected.update(previous.units)
                affected.update(lifecycle.expand_placement(topology, candidate_profile.instance_id, candidate_profile.placement))
        inventory, secret_paths = lifecycle.resolve(host, entry, manifest, declaration, target_path, roots, operation_id,
            private_paths=paths, values=values, profile=candidate_profile.projection(),
            revision=entry["configuration_revision"] + bool(configuration_intent), previous=previous, affected=affected)
        changes = lifecycle.changed_units(previous, inventory) if previous else set(inventory.units)
        if affected is not None:
            changes.update(affected)
        added = set(inventory.units) - (set(previous.units) if previous else set())
        removed_units = set(previous.units) - set(inventory.units) if previous else set()
        launch = lifecycle.save_launch(host, entry, inventory, declaration, roots, secret_paths)
        env = runtime_config.effective_environment_path(host, entry, inventory.resolution, candidate=True)
        release.app(host, entry, target_path, "config:check", env_file=env)
        restoring = rollback or (manifest["version"] != release.current_version(host, entry) and
                                  manifest["version"] in lifecycle.selected_releases(host, entry, state))
        migrations = release.migration_report(host, entry, target_path, env_file=env)
        if restoring:
            require(not migrations["pending"],
                    "rollback_schema", "Target release is incompatible with the current database schema.")
        packages.wait_idle(host)
        observed = observations(host, registry, entry, topology, candidate_profile, operation_id)
        managed_dns = dns.plan(host, entry, candidate_profile, operation_id)
        enabled, running, removed = lifecycle.transition_enablement(host, entry, inventory, restoring=restoring)
        holds, maintenance_running, _ = feature_maintenance.selection(host, entry, inventory, enabled, running, None)
        if previous:
            changes.update(name for name in previous.units if name not in maintenance_running
                           and observed["units"][name.record_key]["ActiveState"] != "inactive")
        # Values and credential-derived digests exist only in the private records.
        public = {"ok": True, "operation_id": operation_id, "archive_sha256": checksum,
                  "deployment_sha256": inventory.resolution.deployment_sha256,
                  "candidate_resolution": inventory.resolution.id, "release": manifest["version"],
                  "action": "rollback" if rollback else "activate", "expected_current": expected_current,
                  "private_intent_id": intent, "configuration_intent_id": configuration_intent,
                  "observations": observed, "endpoints": [asdict(e) for e in inventory.resolution.endpoints],
                  "unit_changes": sorted(unit_selection_names(changes)),
                  "added_units": sorted(unit_selection_names(added)),
                  "removed_units": sorted(unit_selection_names(removed_units)),
                  "changed_units": sorted(unit_selection_names(changes - added - removed_units)),
                  "retained_units": sorted(unit_selection_names(set(inventory.units) - changes)),
                  "required_service_secrets": requirements, "migrations": migrations,
                  "maintenance_policy": {name: "stop" if role.common.maintenance == "stop" else "continue"
                                         for name, role in inventory.roles.items()},
                  "restoring": restoring, "enabled_roles": list(unit_selection_names(enabled)), "running_roles": list(unit_selection_names(running)),
                  "maintenance_holds": sorted(unit_selection_names(holds)), "maintenance_running_roles": sorted(unit_selection_names(maintenance_running)),
                  "removed_enablement": dict(zip(unit_selection_names(removed), removed.values()))}
        if restoring and "deployment_selection" in entry:
            from copy_enablement import restoration_plan
            restored = restoration_plan(host, entry, lifecycle.load(host, entry)[2], inventory)
            if restored:
                public["restored_copies"] = restored
        public["managed_dns"] = managed_dns
        public["plan_token"] = canonical_digest(public)
        admission.protected_directory(host, path.parent, 0o700)
        atomic_json(path, {"public": public, "manifest": manifest, "launch": launch}, mode=0o600)
        return public


def _stable_observations(host, observed):
    package_observation = observed.get("packages")
    if not isinstance(package_observation, dict):
        return observed
    return {**observed, "packages": packages.stable_observation(host, package_observation)}


def reviewed(host, registry, entry, request, *, pin=None):
    """Reobserve under both locks, before marking pending or withdrawing ingress."""
    path = operations.directory(host, contract_uuid(request["operation_id"])) / "release-plan.json"
    require(path.exists(), "release_plan_required", "Review the release plan before activation.")
    value = admission.read_owned(host, path, lambda v: v)
    public, launch = value["public"], value["launch"]
    require(request.get("plan_token") == public["plan_token"]
            and public["plan_token"] == canonical_digest({k: v for k, v in public.items() if k != "plan_token"})
            and request["action"] == public["action"], "stale_plan", "Release request differs from its reviewed token.")
    if public["action"] == "rollback":
        import release
        require(release.current_version(host, entry) == public["expected_current"], "stale_current",
                "The current release changed after rollback review.")
        require(request.get("target") == public["release"] and request.get("expected_current") == public["expected_current"],
                "stale_plan", "Rollback selection differs from review.")
    else:
        require(request.get("archive_sha256") == public["archive_sha256"]
                and digest(Path(request["archive"])) == public["archive_sha256"],
                "stale_plan", "Release archive changed after review.")
    topology = parse_topology(launch["topology"])
    profile = parse_profile(launch["profile"], topology)
    dns.verify(host, entry, public.get("managed_dns", []))
    packages.wait_idle(host)
    current = observations(host, registry, entry, topology, profile, request["operation_id"])
    expected = public["observations"]
    if pin is not None:
        operations.verify_executor(host, request, pin)
        # systemd-run creates this exact transient service after request review.
        # Only its pinned executor may omit it, and never if it existed at review.
        unit = "foundry-operation-" + request["operation_id"] + ".service"
        if unit not in expected["packages"]["activation"]:
            current["packages"]["activation"].pop(unit, None)
    # Review and confirm are minutes apart: session, on-demand and scheduled churn of
    # foreign units (user@0 cycling with SSH logins) must not stale a reviewed plan.
    current, expected = (_stable_observations(host, value) for value in (current, expected))
    changed = sorted(key for key in current.keys() | expected.keys()
                     if key != "dns" and (key not in current or key not in expected or current[key] != expected[key]))
    if changed:
        atomic_json(path.with_name("stale-plan.json"), {"observation_keys": changed}, mode=0o600)
    require(not changed, "stale_plan",
            "Host, enabled units, network, or configuration changed after release review. "
            "Changed observation keys: " + ", ".join(changed) + ".")
    runtime_config.read_service_secret_intent(host, entry, public["private_intent_id"], topology, profile)
    configuration = public["configuration_intent_id"]
    if configuration:
        runtime_config.read_configuration_revision(host, entry, configuration)
    inventory = services.UnitInventory(entry["name"], topology, profile,
        Deployment.parse(launch["deployment"]), RuntimeResolution.parse(launch["resolution"]))
    import release
    if public["action"] == "rollback" and rollback_archive.binding_at(host, path.parent) is not None:
        manifest, _, target, roots, _ = retained_release(host, entry, public["release"])
        rollback_archive.identity(manifest == value["manifest"] and roots == launch["artifact_roots"])
    else:
        target = release.verified_release(host, entry, value["manifest"], reviewed=True)
        if public["action"] == "rollback" and value["manifest"]["schema"] == 2:
            release.verify_rollback_access(host, entry, target, value["manifest"])
    env = runtime_config.effective_environment_path(host, entry, inventory.resolution, candidate=True)
    release.app(host, entry, target, "config:check", env_file=env)
    if public["restoring"]:
        require(not release.migration_status(host, entry, target, env_file=env), "rollback_schema", "Target database schema is incompatible.")
    return value["manifest"], inventory, launch, configuration, public
