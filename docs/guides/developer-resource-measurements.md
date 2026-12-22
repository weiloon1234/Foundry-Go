# Native developer resource measurements

`tools/measure-release.py` measures generation, build and editor cost of the
ordinary, configured and full consumer profiles. The recorded measurement
below was taken on 2026-09-17 with the command shown next.

After the [release preparation](../release-checklist.md), run:

```sh
python3 tools/measure-release.py .cache/release-candidate-24 \
  --go /absolute/path/to/go --gopls /absolute/path/to/gopls \
  --govulncheck /absolute/path/to/govulncheck
```

Choose existing native executables. The Go requirement comes from the candidate's
root go.mod, and the actual SDK/version/architecture is retained in the report.
The optional scanner flag controls vulnerability collection; omitting it leaves
security review explicitly `not-run`. It does not install tools, start databases
or use application credentials. Three completion/hover rounds are the default;
`--rounds` permits 1–10, and `--timeout` bounds each command (default 30 minutes).

Every attempt needs a fresh candidate directory. The runner verifies its input
hashes before creating `measurements/` exclusively. Download/setup time has
separate records. Mutations are limited to cloned consumer source, module sums
and isolated caches. A failure retains logs, completed measurements and an
`incomplete` report. Nothing is deleted to make a retry appear successful.

## Conditions and phases

Record hardware model, physical/logical CPUs, RAM, OS, SDK, gopls build identity,
selected modules, source hashes and free disk before execution. Keep the machine
otherwise idle and retain whether power/thermal or competing workloads affected
the run. The harness strips inherited compiler/GC/architecture flags and private
environment values, disables user Go environment configuration and automatic
toolchain selection, and uses ordinary native compiler defaults. `-mod=readonly`
controls dependency changes; it does not change compiler optimization.

Format-3 candidates include a separate Go-way consumer for package and source acceptance.
The runner measures the following profiles when present in the candidate:

- **Ordinary:** one persisted model with named ID, scalar, nullable and binary
  fields, typed assignments, predicates/aggregate and a small linked command.
  Its command compiles query ASTs and opens no service.
- **Configured:** one typed model plus `application.New` startup, two named memory
  caches and HTTP, with no external database or cloud account required. It uses
  the same incremental source edit and probes typed default-cache completion/hover.
- **Full consumer:** the independent acceptance fixture, including its query
  combinations and plugin imports. Its build excludes test execution; the full
  framework test/compiler-negative/race/editor suite is measured separately.

For each profile, generation uses a prebuilt candidate generator with an empty
dedicated Go build cache, then an unchanged repeat. Existing generated files
must reproduce byte-for-byte. The build phase uses a
different empty cache, followed by an unchanged build. A `Revision string` field
tagged `foundry:"-"`, which keeps it out of the table, is then added to the copied
profile model; regeneration and the dependent build measure an actual incremental
source edit. Report generated file counts/bytes
before and after the edit. The original checkout is never changed by this probe.

Cold here means an empty dedicated Go or gopls cache with module downloads already
complete. It does not mean a flushed OS file cache, cold disk, or reboot. Cold
generation and cold compilation have separate caches. There are no race flags,
package-specific compiler flags, tiny GC heaps or shared acceptance caches in
these profiles. Do not compare results with different cache or toolchain settings
without identifying those differences.

Every editor command starts a fresh gopls process, matching `foundry agent` usage.
The first completion has an empty gopls disk cache; later completion/hover calls
reuse it. The Go build cache is warm after the profile build. JSON `timing`
separates process startup/initialize from the request/response interval. Request
time includes gopls loading caused by that request; full wall time additionally
includes source preparation and process shutdown. These are fresh-process agent
latencies, not claims about a continuously running IDE server. The response must
contain the probed symbol (`orm.Set`, or `services.Cache` in the configured
profile) and the source must remain unchanged.

## Memory and interpretation

Native `/usr/bin/time -l` supplies maximum process RSS. Sampling every 200 ms
additionally records the largest observed `compile` process RSS and the sum of
the owned process tree's RSS. A zero compiler sample can mean no compiler ran or
a short process escaped sampling. The sum can count shared pages repeatedly;
neither it nor one process's maximum is an exact concurrent physical-memory peak.
Retain raw resource output, timing and sampling limitations alongside the values.

Publish each raw phase plus medians/ranges for repeated editor operations. Compare
the ordinary profile separately from the broad fixture. Set CI/developer machine
budgets from measured working sets with headroom for the OS, editor and concurrent
work; a Go heap limit is not a total-memory guarantee. If capacity is insufficient,
record the failure and a separately labeled constrained profile. Do not silently
disable compiler optimizations or omit coverage to report an ordinary-build pass.

Runs also retain per-profile import counts, linked ordinary/configured
binary sizes, both executable smoke results and configured runtime benchmarks.
The runtime cases separately cover startup/shutdown, retained/default/named
selection, equivalent direct/configured handlers and loopback HTTP round trips.
Three benchmark samples use ordinary native compiler defaults. They do not run
concurrently with acceptance or another profile build.

The final report must state whether default consumer builds/editor use fit the
tested host and how generated size and incremental cost change with the added
field. Remaining resource limitations belong in release notes and the developer
experience audit. Timing alone says nothing about production request throughput.

## Recorded measurement, 2026-09-17

The measured host was Mac16,5, arm64, 16 physical/logical CPUs, 64 GiB RAM,
macOS 26.6.2, Go 1.27.1 with CGO enabled, and existing gopls v0.23.0. No other
Foundry verification ran concurrently. OS file caches, background workloads,
power and thermal conditions were not controlled or instrumented. These are
single cold/incremental observations and three editor rounds on one host.

Download/setup preceded the phase caches. Both profiles reproduced their
generated output byte-for-byte before the schema edit.

| Profile / phase | Wall seconds | Maximum process RSS MiB | Sampled tree RSS MiB | Sampled compiler RSS MiB |
| --- | ---: | ---: | ---: | ---: |
| ordinary / generation-cold | 4.34 | 521.7 | 694.2 | 420.1 |
| ordinary / generation-unchanged | 0.25 | 43.3 | 1.6 | 0.0 |
| ordinary / generation-edited | 1.41 | 545.8 | 597.1 | 540.6 |
| ordinary / build-cold | 3.30 | 525.7 | 489.5 | 452.2 |
| ordinary / build-unchanged | 0.24 | 150.4 | 1.3 | 0.0 |
| ordinary / build-edited | 1.19 | 549.5 | 585.4 | 414.6 |
| full / generation-cold | 61.43 | 2679.1 | 12992.0 | 2679.1 |
| full / generation-unchanged | 0.95 | 181.6 | 137.9 | 0.0 |
| full / generation-edited | 2.15 | 493.0 | 572.5 | 492.9 |
| full / build-cold | 60.24 | 2640.9 | 12224.9 | 2640.9 |
| full / build-unchanged | 0.97 | 192.7 | 231.1 | 0.0 |
| full / build-edited | 1.44 | 527.0 | 589.0 | 525.8 |

The ordinary profile had one generated file, 68,111 bytes before the edit and
71,967 bytes afterward. The full consumer had 144 generated files, 4,308,000 bytes
before and 4,311,856 bytes afterward. One additional persisted string field added
3,856 generated bytes in either profile. The linked ordinary command passed.

| Profile / request | Three wall times, seconds | Median initialize, seconds | Median request, seconds |
| --- | --- | ---: | ---: |
| ordinary / complete | 1.731, 1.475, 1.493 | 0.049 | 0.289 |
| ordinary / hover | 1.503, 1.499, 1.507 | 0.037 | 0.218 |
| full / complete | 2.487, 1.979, 2.193 | 0.037 | 0.784 |
| full / hover | 2.174, 1.966, 1.993 | 0.037 | 0.763 |

All requests found the expected generated method without changing source. The
fresh-process wall time includes work beyond the initialize/request timings.

## Developer and CI budgets

For planning, reserve 8 GiB RAM for
ordinary consumer development and 32 GiB for the broad fixture/full development
job, with at least 50 GiB free disk for isolated dependencies, generation/build
and editor caches. These are operating budgets with headroom, not certified
minimum hardware or latency service levels. Review them as consumer scope grows.

The full profile sampled about 12.7 GiB across its process tree during cold
generation; its largest compiler process was about 2.62 GiB. The ordinary profile
sampled less than 0.7 GiB. Shared-page counting and 200 ms sampling limit these
figures. The run increased used filesystem space by about 13.9 GiB, including
isolated caches; that filesystem delta is not an exact per-process disk quota.
A 4 GiB RAM / 20 GiB disk VM does not fit the default broad fixture. The
profiles use no special compiler/GC flags to fit a smaller host.

Use focused application checks during routine development. The full
compiler/editor/framework suite is a separate workload and not the cost of one
ordinary model edit.

A cold per-compile measurement on 2026-10-28 (Go 1.27.3, `-toolexec` with
`/usr/bin/time -l`, on the host named for the 2026-09-17 measurement above, Mac16,5) found every cold `go vet ./...`
compile under 2 GB peak RSS: `database/orm` `[database/orm.test]` at 1.82 GB
(8.88 s), `database/orm/rows` `[database/orm/rows.test]` at 1.54 GB (6.76 s),
`github.com/redis/go-redis/v9` at 1.23 GB (7.07 s) and `http` `[http.test]` at
0.90 GB (5.33 s). The `database/orm` and `database/orm/rows` test suites are
split across external `_test` packages and internal test subpackages
(`database/orm/internal/ormwritetest`, `database/orm/internal/ormquerytest`,
`database/orm/rows/internal/rowsexprtest`,
`database/orm/rows/internal/rowsterminaltest`) to keep each compile small. With
every compile under 2 GB, the 7 GB macOS CI runners do not need `GOFLAGS=-p=1`.

## Typed field capability regression

The handwritten `productionprofile.CheckJoinedFields` fixture covers aliases and
nullable self-join fields. `productionprofile/cmd/queryresources` exercises both
query builders and the existing email template engine, keeping reflection method
retention present in a linked consumer. `BenchmarkProfileQueryShapes` covers the
same query AST work without opening services.

Stored field computations are opt-in [typed functions](typed-field-computations.md).
Their sealed descriptors contain data, not public expression/aggregate capabilities.
This reduces compiler instantiation and promoted concrete/pointer method wrappers;
the PostgreSQL compiler itself remains shared. The independent consumer's negative
catalogue verifies owner, value, NULL, phase and transaction restrictions.

Use the existing native runner to record sequential builds against one source
workload and SDK. Keep the ordinary Go cache warm; archive and binary sizes can be
compared from retained artifacts. An uncached package compile with warm dependencies
is not a cold toolchain measurement. Do not claim build-time speedups from runs with
different cache states, compare a historical app binary as if it were matched source,
or confuse inline names with actual compiled function records.
