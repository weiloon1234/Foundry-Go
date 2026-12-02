"""Unselected launches with matching deployment, environment and descriptor records."""
from dataclasses import replace
import uuid

import feature_lifecycle
import release
import runtime_config
import services


def seed_launches(host, entry, count):
    _, _, inventory, launch = feature_lifecycle.load(host, entry)
    declaration = release.runtime_declaration(launch["declaration"])
    secrets = {unit: launch["secret_paths"][unit.record_key] for unit in inventory.units if unit.record_key in launch["secret_paths"]}
    identifiers = []
    with host.lock("host"), host.lock(inventory.profile.instance_id):
        for _ in range(count):
            identifier = str(uuid.uuid4())
            original = inventory.resolution
            environments = runtime_config.effective_environments(host, entry, identifier, original.roles, original.endpoints)
            resolution = replace(original, id=identifier, environments=environments)
            candidate = services.UnitInventory(entry["name"], inventory.topology, inventory.profile, inventory.deployment, resolution)
            feature_lifecycle.save_launch(host, entry, candidate, declaration, launch["artifact_roots"], secrets)
            identifiers.append(identifier)
    return identifiers
