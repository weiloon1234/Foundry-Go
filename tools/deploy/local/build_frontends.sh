#!/usr/bin/env bash
# Runs only inside the local builder, in a container of its own. The packages of the frontends run code here, so this
# container mounts neither the Go caches nor the release directory, and the Go build starts from the snapshot again.
set -euo pipefail
: "${VERSION:?}"
work=/work
mkdir -p "$work"
# The snapshot owner validated links and froze these bytes. Preserve links
# without following their targets while copying into the writable build tree.
cp -RP /src/. "$work/"
chmod -R u+w "$work"
python3 /foundry-deploy/local/build_metadata.py public-env /request.json "$work/.env"
for frontend in client web; do
	if [ -f "$work/$frontend/package.json" ]; then
		printf 'Building %s\n' "$frontend" >&2
		npm ci --prefix "$work/$frontend" --ignore-scripts --no-audit --no-fund --loglevel=error
		FOUNDRY_BUILD_RELEASE="$VERSION" npm --prefix "$work/$frontend" run build --silent
	fi
done
python3 /foundry-deploy/local/build_metadata.py frontends /request.json /src "$work" /frontends/frontends.tar
