#!/usr/bin/env bash
# One native amd64 CI cell. The integrated runner owns service cleanup.
set -euo pipefail
umask 077

[[ $# == 2 ]] || { echo 'Expected Ubuntu version and fresh|foreign-upgrade|feature mode' >&2; exit 2; }
ubuntu=$1
mode=$2
case "$ubuntu" in
  24.04|26.04) ;;
  *) echo 'Expected Ubuntu 24.04 or 26.04' >&2; exit 2 ;;
esac
case "$mode" in
  fresh) flags=(--fresh) ;;
  foreign-upgrade) flags=(--foreign --upgrade) ;;
  # Feature roles through the direct lifecycle scenarios.
  feature) flags=(--fresh --feature-preview) ;;
  *) echo 'Expected fresh, foreign-upgrade or feature mode' >&2; exit 2 ;;
esac
: "${ACCEPTANCE_LOG_DIR:?Set ACCEPTANCE_LOG_DIR to a new directory}"
[[ ! -e "$ACCEPTANCE_LOG_DIR" && ! -L "$ACCEPTANCE_LOG_DIR" ]] || {
  echo 'ACCEPTANCE_LOG_DIR must not exist' >&2; exit 2;
}

framework=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
local_tools=$framework/tools/deploy/local
build_info=$(mktemp -d)
warm=foundry-acceptance-warm:$(basename "$build_info")
cleanup() {
  result=$?
  set +e
  wait "$images" 2>/dev/null  # Its last build would leave its image behind.
  docker image rm "$warm-host" "$warm-base" >/dev/null 2>&1
  rm -rf "$build_info"
  exit "$result"
}
# run_acceptance.sh builds these images itself. Here they only fill the layer cache while
# the fixture compiles, so a failure costs time and is reported there.
(
  docker build --platform linux/amd64 -f "$local_tools/host.Dockerfile" \
    --build-arg "UBUNTU_VERSION=$ubuntu" -t "$warm-base" "$local_tools"
  docker build --platform linux/amd64 -f "$local_tools/acceptance.Dockerfile" \
    --build-arg "BASE_IMAGE=$warm-base" -t "$warm-host" "$local_tools"
  docker pull --platform linux/amd64 "$(python3 "$local_tools/containers.py" s3-image)"
) >"$build_info/images.log" 2>&1 &
images=$!
trap cleanup EXIT

if [[ "$mode" == foreign-upgrade ]]; then
  # The baseline is the oldest published release at minimum_host_generation.
  baseline_version=v0.56.0
  baseline=$(cd "$framework" &&
    GOWORK=off "${GO:-go}" mod download -json "github.com/weiloon1234/Foundry-Go@$baseline_version" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["Dir"])')
  [[ -n "$baseline" && -f "$baseline/tools/deploy/protocol.json" ]] || {
    echo 'Baseline tag did not resolve to a published deploy tools bundle' >&2; exit 1;
  }
  flags+=(--tools-root "$baseline/tools/deploy")
fi

FOUNDRY_ACCEPTANCE_DAEMON_BUILDER=1 \
  python3 -B "$framework/tools/deploy/tests/build_acceptance.py" --architecture amd64 \
  --archive-file "$build_info/archive.txt"
archive=$(cat "$build_info/archive.txt")
wait "$images" || echo 'The host images were not prepared in advance'
bash "$framework/tools/deploy/tests/run_acceptance.sh" --ubuntu "$ubuntu" --platform linux/amd64 \
  --archive "$archive" --framework-root "$framework" "${flags[@]}"
