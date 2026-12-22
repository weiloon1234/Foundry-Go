# Network acceptance and firewall layout

## Supported firewall layout

The backend supports active UFW on both iptables-nft (Ubuntu's default) and
iptables-legacy, without switching alternatives. It validates the complete IPv4
and IPv6 kernel views, family-specific `ufw-*`/`ufw6-*` chains, DROP input/forward
policies, literal settings and reviewed Ubuntu UFW reload machinery. It reconstructs
all standard helpers and applies the before/after/user chain-reset order, then
appends UFW's user hooks. See `network_fixtures/ufw/README.md` for source provenance.

For nft, every table, chain, hook, policy and per-chain rule count must agree with
the iptables compatibility views. Decoder diagnostics, unrelated native tables,
extra hooks/objects, incompatible expressions and unstable observations refuse.
Empty ACCEPT auxiliary base chains synthesized by iptables-save may be absent
from nft, as in the Docker DNS capture. Every nonempty chain remains accounted for.
Legacy accepts no concurrent native nft policy. Both backends refuse foreign
broader/interface/routed filter allows and executable custom UFW init hooks.
They never enable/reset UFW, switch alternatives, or remove foreign rules.

The observation inventories `filter`, `nat`, `raw` and `mangle` separately. NAT
reachable exclusively from OUTPUT/POSTROUTING is retained without claiming it is
inbound policy. PREROUTING and nat INPUT jumps/gotos are walked transitively:
DNAT/REDIRECT that could match a claimed TCP destination port refuses, including
missing, negated, overlapping or unparseable port guards. Explicit non-claimed
ports are allowed. Raw/mangle rules must be empty, harmless, or proven disjoint;
NOTRACK, DROP, MARK and other delivery changes on claimed ports refuse. Unknown
inbound matches, jumps, hooks and tables remain unsupported. This does not loosen
the existing filter-table restrictions for Docker or any other owner.

The same proof applies to both address families and both iptables backends. Live
and persistent auxiliary rules enter the digest without counters; all live tables
are re-read after nft accounting to detect drift. Persistent before/after/user
tables are replayed in order using [iptables-restore --noflush semantics](https://man7.org/linux/man-pages/man8/iptables-restore.8.html):
built-in declarations retain prior rules, declared user chains reset, and
undeclared chains survive. Appends and indexed inserts operate on the accumulated
chains in every table and both address families. Reconstruction starts from the
live inventory and applies the reviewed UFW helper cleanup, so a persistent jump
cannot conceal a surviving live auxiliary rule. Observation also requires a
separate fresh-boot reconstruction to pass: an empty kernel plus standard UFW
hooks and the same ordered persistent-file replay. A missing live hook cannot
hide a persistent allow that becomes reachable after reboot. Both views validate
filter and auxiliary policy for each address family. Persistent digests retain source
operation order without chain counters. `parse_rules` is the filter projection for existing callers;
`parse_tables` and `observe` retain and validate the complete table inventory.

`test_network_nat.py` replays the operator's unedited saved rulesets under
`network_fixtures/ufw-real/docker-acceptance-host/` and reads the nft text there.
The nft text supplies hook and chain evidence; JSON replay uses the existing
structural adapter because no JSON capture was supplied. Separate, explicitly authored Docker bridge published-port
fixtures under `network_fixtures/docker-published/` cover allowed TCP 8080 and
refused TCP 8554, with IPv6 variants. No live firewall commands are run by these
tests and no alternatives switch is required.

NAT acceptance command (from `tools/deploy/tests`):

```sh
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest test_network test_network_nat test_network_real test_network_review test_network_preview test_feature_network_adapters test_plain_tcp test_edge test_certificates test_report test_uploads
```

Nginx reference capture tokenizes complete directives and expands dumped includes
in their actual contexts. Multiline/quoted targets, repeated included upstream
fragments, and separate HTTP/stream namespaces are handled. Missing dump members,
dynamic or DNS references, programmable handlers and ambiguous syntax refuse the
whole observation. No partial inventory can become closure evidence.

TCP adoption upgrades the known owned renewal service with an independent
`ExecStartPost` check. Legacy consumers accept that strengthened shared service,
and provisioning another legacy instance preserves it. Issuance separately checks
effective consumers after Certbot, even if its deploy hook failed while Certbot
returned zero. Safe per-lineage observation receipts retain pending/failed/verified
status. Reports expose failures, including after feature-to-legacy rollback.

Reporting first validates one host-wide public claim inventory. The host scanner
exempts exact claimed TCP addresses/ports, not every socket with the same port.
Per-instance findings identify that instance's ownership problems; unclaimed
TCP/UDP exposure remains a host-level finding. The host scanner itself lists TCP
only: unclaimed UDP is found through the observation of an instance with a
schema-3 profile.

## Live Ubuntu UFW observation

The replay tests use the operator's unedited Ubuntu 24.04 nft, 26.04 nft and
24.04 legacy [captures](network_fixtures/ufw-real/README.md). `test_network_real.py`
covers the non-executable installed hooks, generated logging inserts and a
real-world nginx regex location. Non-executable, owned hooks
are inspected and included in the observation; executable, writable or symlinked
hooks still refuse. Insert commands replay at their actual chain position,
including an omitted position's default of 1. Foreign ACCEPT rules still refuse.

nginx tokenization follows
[`ngx_conf_read_token`](https://github.com/nginx/nginx/blob/master/src/core/ngx_conf_file.c):
regex escapes such as `\.` remain intact in unquoted, single-quoted and
double-quoted arguments. Only nginx's known quote, backslash and n/r/t escapes
are decoded. Quoted token endings, embedded quotes and comment boundaries follow
the same lexer; unresolved upstreams still refuse the entire reference inventory.

Run this command **from the repository root** to prepare a new disposable container
and run only the read-only observation scenario. It needs a Docker engine with
privileged Linux containers and IPv6/netfilter support. It mounts the deploy bundle
read-only, does not use the host network, and never switches iptables alternatives.
The setup commands change only the disposable container's network namespace.

```sh
docker run --rm --privileged \
  --sysctl net.ipv6.conf.all.disable_ipv6=0 \
  -e DEBIAN_FRONTEND=noninteractive \
  -e FOUNDRY_DISPOSABLE_HOST=1 \
  -e FOUNDRY_UFW_OBSERVATION_ACCEPTANCE=1 \
  -v "$PWD/tools/deploy:/opt/foundry-deploy:ro" \
  ubuntu:24.04 bash -euxc '
    apt-get update
    apt-get install -y --no-install-recommends python3 ufw iptables nftables iproute2
    ip link add fdy-test type dummy
    ip link set fdy-test up
    ip address add 203.0.113.10/32 dev fdy-test
    ip -6 address add 2001:db8::10/128 dev fdy-test
    ufw default deny incoming
    ufw allow 22/tcp
    ufw allow 80/tcp
    ufw allow 443/tcp
    ufw logging low
    ufw --force enable
    python3 -B /opt/foundry-deploy/tests/acceptance_network.py UFWObservationAcceptance -v
  '
```

Replace `ubuntu:24.04` with `ubuntu:26.04` to check that release. The scenario uses
whichever supported backend the image already selects. A preconfigured legacy
image can run the same scenario without any alternatives-switch command.

Unlike the other scenarios, `UFWObservationAcceptance` needs no systemd,
case.json, certificate or external DNS. It checks installed hook modes and shared
allow ports, calls `firewall.observe(..., integrated=False)` against the live
IPv4/IPv6 and nft JSON views, and checks that persistent files/modes are unchanged.
It never installs Foundry chains, reloads UFW or opens a listener.

## Live network preview

`NetworkPreviewAcceptance` is a self-contained opt-in fixture in
`acceptance_network.py`. It reuses the existing systemd host image, adding nginx,
`libnginx-mod-stream`, UFW, iptables and nftables. No provider, DNS writer, Go build,
release deployment is involved. The application-closure scenario calls the
`feature_network.py` seam; the other scenarios exercise the network primitives.

The fixture creates a veth-connected peer namespace with IPv4/IPv6 addresses,
configures default-deny UFW with only 22/80/443 allowed, and generates a self-signed
certificate. TLS clients trust that certificate and verify the hostname; verification
is never disabled. A private echo backend returns the exact probe bytes. This tests
transport, not application authentication: the real service must still authenticate
clients as acknowledged by `authentication: true`.

| Scenario | Real observations and assertions |
| --- | --- |
| Plain and TLS opening/withdrawal | Default-deny proof before backend startup; peer TCP connection failure while nginx is listening but UFW is closed; exact bytes after runtime opening over both families; new connections denied after withdrawal |
| Outbound PROXY v1, plain and TLS | Separate non-PROXY health listener; peer sends ordinary payload; backend receives the exact client IPv4/IPv6 address and ephemeral port plus public destination in its PROXY header, while its socket peer remains loopback; withdrawal denies new connections |
| Stale sessions, plain and TLS | The old session survives graceful withdrawal; evidence remains `ingress_withdrawn` with no exit/isolation proof; completion without exit proof refuses; fresh endpoints avoid retained/global references; stopping the old echo fixture terminates its session before reopening |
| Selective withdrawal, plain and TLS | Withdraw one of two public roles: the other role keeps its route file, its open session and new connections; evidence names only the withdrawn role and stays `ingress_withdrawn`; completion without exit proof refuses; the withdrawn role reopens on a fresh backend |
| Boot cleanup primitives, plain and TLS | Stop nginx and the old fixture; reload UFW to discard runtime allows; call `edge.prepare_boot`; restart nginx and prove closed; reopen a fresh backend and prove both families reachable |
| Reports | Validate nginx cgroup/socket ownership against the instance claim inventory; flag an undeclared public binding; exclude the declared port from unexpected exposure; attribute absent listeners after withdrawal to the instance and report historical ingress-only evidence |
| Application closure adapter | Run real systemd echo units with launch/transition records; refuse closure while the units live; stop them, drain old nginx workers, and emit scoped `application_admission_closed` evidence from real kernel and nginx observations |

The opening scenarios' `authorize` callback verifies only echo backend health, not
the lifecycle owner's admission. The selective withdrawal scenario passes one that
always allows. The adapter closure scenario uses a protected fixture registry reader
and the real adapter owners; it does not bootstrap a real application or issue start
permits. Adapter opening with pending and committed admission is covered by native
unit tests. This harness does not claim end-to-end lifecycle acceptance:
`run_acceptance.sh --feature-preview` runs the live lifecycle opening and boot
scenarios.

Run these **Bash commands from the repository root**. They reuse `host.Dockerfile`
for systemd setup, use private network/PID/cgroup namespaces, and mount no host
cgroup filesystem. They require privileged Linux containers, cgroup v2 and systemd,
as does the existing deployment harness. No alternatives switch is performed.

```bash
set -eo pipefail
for version in 24.04 26.04; do
  docker build --build-arg UBUNTU_VERSION="$version" \
    -f tools/deploy/local/host.Dockerfile \
    -t "foundry-network-base:$version" tools/deploy/tests
  docker build --build-arg BASE_IMAGE="foundry-network-base:$version" \
    -f tools/deploy/tests/network-preview.Dockerfile \
    -t "foundry-network-preview:$version" tools/deploy/tests
  container="foundry-network-${version//./-}-$$"
  docker run -d --name "$container" --privileged --cgroupns=private \
    --memory=2g --cpus=2 --sysctl net.ipv6.conf.all.disable_ipv6=0 \
    --tmpfs /run --tmpfs /run/lock --tmpfs /tmp \
    --mount "type=bind,source=$PWD/tools/deploy,target=/verification/deploy,readonly" \
    "foundry-network-preview:$version"
  for attempt in $(seq 60); do
    docker exec "$container" test -S /run/systemd/private 2>/dev/null && break
    sleep 1
  done
  docker exec "$container" systemctl start multi-user.target
  docker exec -e FOUNDRY_DISPOSABLE_HOST=1 -e FOUNDRY_NETWORK_PREVIEW=1 \
    "$container" python3 -B /verification/deploy/tests/acceptance_network.py \
    NetworkPreviewAcceptance -v
  # /run is a tmpfs mount, which docker cp cannot read.
  mkdir "./network-preview-$version-$$"
  docker exec "$container" tar -C /run/foundry-network-acceptance/preview -cf - . |
    tar -xf - -C "./network-preview-$version-$$"
  docker rm -f "$container"
done
```

Expected live result: every network scenario passes. Ingress evidence, adapter
closure and a report are copied out before successful containers are removed. A
failure leaves the container intact (`$container`) for inspection; check
`journalctl -u nginx` and copy the preview evidence before removing that exact
container. Each rerun requires a fresh container.
