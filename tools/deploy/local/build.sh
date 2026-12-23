#!/usr/bin/env bash
# Runs only inside the local builder. Input is public metadata, never app secrets.
set -euo pipefail
: "${VERSION:?}" "${ARCHITECTURE:?}"
case "$ARCHITECTURE" in
amd64) CROSS_CC=x86_64-linux-gnu-gcc ;;
arm64) CROSS_CC=aarch64-linux-gnu-gcc ;;
*) printf 'Unsupported architecture\n' >&2; exit 1 ;;
esac
work=/work
stage=/stage
mkdir -p "$work" "$stage"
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
printf 'Building artisan for linux/%s\n' "$ARCHITECTURE" >&2
module=$(awk '$1 == "module" {print $2; exit}' "$work/go.mod")
[ -n "$module" ] || { printf 'go.mod has no module declaration\n' >&2; exit 1; }
# Docker's memory bounds how many packages the two Go builds here compile at once: a large one can need 2 GiB.
jobs=$(awk -v cpus="$(nproc)" '$1 == "MemTotal:" { n = int($2 / 2097152); if (n > cpus) n = cpus; print (n < 1 ? 1 : n) }' /proc/meminfo)
(cd "$work" && GOWORK=off GOOS=linux GOARCH="$ARCHITECTURE" CC="$CROSS_CC" go build -p "$jobs" -trimpath \
	-ldflags "-X $module/internal/config.BuildRelease=$VERSION" -o "$stage/artisan" ./cmd/artisan)
mkdir -p "$stage/config" "$stage/private-source-maps"
cp "$work/config/deploy.toml" "$stage/config/"
if [ -d "$work/public" ]; then cp -a "$work/public" "$stage/public"; fi
if [ -d "$work/storage/private-source-maps/$VERSION" ]; then
	cp -a "$work/storage/private-source-maps/$VERSION" "$stage/private-source-maps/"
fi
CC="$CROSS_CC" python3 /foundry-deploy/local/build_metadata.py prepare /request.json "$work" "$stage" "$jobs" /tmp/build-request.json
CC="$CROSS_CC" python3 /foundry-deploy/local/build_metadata.py package /tmp/build-request.json "$stage" /out
