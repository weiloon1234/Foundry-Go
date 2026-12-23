GO ?= go
# PostgreSQL packages share one server, so fewer of them run together than a many-core host allows.
TEST_POSTGRES_PARALLEL ?= 6
TEST_TIMEOUT ?= 20m
TEST_POSTGRES_SHARD ?= 1/1
FUZZTIME ?= 30s
# Keep these tool packages on one line; a testpostgres test refuses goroutines in their non-test source.
# The Markdown reader is exempt because it is single-threaded, so the race detector has nothing
# to find, and its worst-case parse tests (inputs at the size limit) run several times slower under it.
RACE_EXEMPT_PACKAGES := ./internal/retirement ./internal/noraw ./internal/modelcheck ./cmd/foundry ./internal/docsource/markdown
RACE_EXEMPT_IMPORTS = $(addprefix $(shell awk '$$1 == "module" { print $$2 }' go.mod)/,$(patsubst ./%,%,$(RACE_EXEMPT_PACKAGES)))
# Slowest first; PostgreSQL shards deal these import paths before ordinary packages.
RACE_HEAVY_PACKAGES := github.com/weiloon1234/Foundry-Go/internal/generate github.com/weiloon1234/Foundry-Go/internal/agent github.com/weiloon1234/Foundry-Go/notifications github.com/weiloon1234/Foundry-Go/redis github.com/weiloon1234/Foundry-Go/attachments foundry.test/consumer github.com/weiloon1234/Foundry-Go/http github.com/weiloon1234/Foundry-Go/telemetry github.com/weiloon1234/Foundry-Go/database/orm foundry.test/goway github.com/weiloon1234/Foundry-Go/database/postgres github.com/weiloon1234/Foundry-Go/storage/s3 foundry.test/pluginbase foundry.test/plugindep
GENERATION_DIRS := logging cloud/credentials infrastructure imaging application internal/auditstore internal/notificationstore internal/authtransport internal/extensionstore internal/attachmentstore internal/webhookstore webhook/capture httpclient/capture countries datatable database/orm/internal/enuminit telemetry tests/fixtures/consumer tests/fixtures/goway internal/challengestore internal/extensiontest internal/idempotencystore internal/jobarchive internal/mfastore internal/outboundcapturestore internal/outboxstore internal/sessionstore internal/tokenstore internal/webhookcapturestore tests/fixtures/deploy-acceptance
FIXTURE_DIRS := tests/fixtures/plugin_base tests/fixtures/plugin_dep tests/fixtures/consumer tests/fixtures/goway
export GOWORK := off
# Nested modules do not inherit the root module's preferred toolchain.
export GOTOOLCHAIN := $(shell awk '$$1 == "toolchain" { print $$2 }' go.mod)
# Canonical build flags: -trimpath removes absolute workspace paths from action IDs,
# ensuring build cache entries are shared across checkouts, worktrees, and CI runners.
override GOFLAGS := $(strip $(if $(findstring -trimpath,$(GOFLAGS)),$(GOFLAGS),$(GOFLAGS) -trimpath))
# Skip compiler DWARF unless the caller selected their own compiler flags.
override GOFLAGS := $(strip $(if $(findstring -gcflags,$(GOFLAGS)),$(GOFLAGS),$(GOFLAGS) -gcflags=all=-dwarf=false))
export GOFLAGS

# Compute once, lazily, for this make invocation. The tool prints one validated
# environment assignment; empty output is a hard failure. External child gates
# read this variable through testkit.TrackExternalInputs; ordinary tests keep
# Go's normal caching. No shell evaluation of user-controlled command text.
define prepare_test_inputs
$(if $(foundry_test_input_assignment),,$(eval foundry_test_input_assignment := $(shell $(GO) run ./internal/cmd/testinputs --go $(GO))))
$(if $(foundry_test_input_assignment),$(eval export $(foundry_test_input_assignment)),$(error Could not fingerprint external test inputs))
endef

# One go command runs every package of a module, so no package waits for the slowest of
# an earlier group. Its -p bounds how many run at once, and it removes each test binary
# after its run. Capture go list first so a failed or empty package discovery fails.
define test_packages
task_packages=$$($(GO) list ./...); \
test -n "$$task_packages"; \
$(if $(2),task_packages=$$(printf '%s\n' "$$task_packages" | awk 'BEGIN { n = split("$(2)", paths, " "); for (i = 1; i <= n; i++) exempt[paths[i]] = 1 } !($$0 in exempt)');) \
if test -n "$$task_packages"; then \
	$(GO) test -timeout=$(TEST_TIMEOUT) $(1) $$task_packages; \
fi
endef

# Framework-owned DTO and configuration outputs precede consumer generation so
# a fresh checkout can bootstrap metadata without relying on existing output.
# Imaging declarations use its portable build; generation refuses declarations in a package with cgo files.
define generate_packages
set -eu; task_generate_default_cgo=$$($(GO) env CGO_ENABLED); \
for task_generate_dir in $(GENERATION_DIRS); do \
	task_generate_cgo=$$task_generate_default_cgo; \
	if [ "$$task_generate_dir" = imaging ]; then task_generate_cgo=0; fi; \
	CGO_ENABLED=$$task_generate_cgo $(GO) run ./cmd/foundry generate --recursive $(1) --dir "$$task_generate_dir"; \
done
endef

.PHONY: toolchain-check fmt fmt-check vet test race fuzz fixture-check generate generate-check gopls-install gopls-tools-check agent-smoke typescript-tools-check typescript-check datatable-contracts test-postgres test-redis benchmark-orm benchmark-typescript docs-check routes-check models-check release-tools-check deploy-tools-check security-check verify verify-source verify-static verify-framework verify-fixtures publish-client-contracts

toolchain-check:
	$(GO) version

fmt:
	@sh tools/format-go.sh write "$$($(GO) env GOROOT)/bin/gofmt"

fmt-check:
	@sh tools/format-go.sh check "$$($(GO) env GOROOT)/bin/gofmt"

vet:
	$(GO) vet ./...

test:
	$(call prepare_test_inputs)
	@set -eu; $(call test_packages,$(TEST_VET))

race:
	$(call prepare_test_inputs)
	@printf '%s\n' 'Race-exempt (covered by make test): $(RACE_EXEMPT_PACKAGES)'
	@set -eu; $(call test_packages,-race,$(RACE_EXEMPT_IMPORTS))
	@set -eu; for task_fixture_dir in $(FIXTURE_DIRS); do \
		(cd "$$task_fixture_dir"; $(call test_packages,-race)); \
	done

fuzz: export FUZZTIME := $(FUZZTIME)
fuzz:
	@python3 tools/fuzz.py "$(GO)" "$(TEST_TIMEOUT)" . $(FIXTURE_DIRS) tests/fixtures/deploy-acceptance

# A test builds the pinned foundry tool offline, so download every module first.
fixture-check:
	$(call prepare_test_inputs)
	@set -eu; task_doc_inputs=$$(mktemp); trap 'rm -f "$$task_doc_inputs"' EXIT HUP INT TERM; \
	for task_fixture_dir in $(FIXTURE_DIRS); do \
		(cd "$$task_fixture_dir"; $(GO) mod download; $(GO) list -json ./...) >> "$$task_doc_inputs"; \
		(cd "$$task_fixture_dir"; $(GO) vet ./...; $(call test_packages,-vet=off)); \
	done; \
	(cd tests/fixtures/deploy-acceptance; $(GO) test -timeout=$(TEST_TIMEOUT) ./...); \
	$(GO) run ./internal/cmd/checkdocs --go-inputs "$$task_doc_inputs"

generate:
	$(GO) generate ./internal/httppath
	@$(call generate_packages,)
	$(GO) run ./internal/cmd/renderdocs
	$(GO) run ./internal/cmd/exportsurface

generate-check:
	cd internal/httppath && $(GO) run ./cmd/export -check
	@$(call generate_packages,--check)
	$(GO) run ./internal/cmd/renderdocs --check
	$(GO) run ./internal/cmd/exportsurface --check

gopls-install:
	@mkdir -p bin
	GOBIN="$(CURDIR)/bin" $(GO) install golang.org/x/tools/gopls@$$(cat tools/gopls.version)

gopls-tools-check:
	@test -n "$$FOUNDRY_TEST_GOPLS" || { printf 'Set FOUNDRY_TEST_GOPLS to an existing approved gopls executable.\n'; exit 1; }

agent-smoke: gopls-tools-check generate-check
	$(GO) test -timeout=$(TEST_TIMEOUT) -count=1 -v ./internal/agent -run '^(TestRealGoplsConsumer|TestRealGoplsFieldBehaviorDocumentation|TestRealGoplsStoredFieldCapabilities)$$'

test-redis:
	FOUNDRY_TEST_REDIS_REQUIRED=1 $(GO) test -race -timeout=$(TEST_TIMEOUT) ./redis/... ./cache/... ./lease/... ./ratelimit/... ./pubsub/...

routes-check:
	@set -eu; for task_fixture_dir in $(FIXTURE_DIRS) tests/fixtures/deploy-acceptance; do \
		$(GO) run ./cmd/foundry routes check --dir "$$task_fixture_dir"; \
	done
	$(GO) run ./cmd/foundry routes check ./datatable ./webhook/capture ./httpclient/capture

models-check:
	$(GO) run ./cmd/foundry models check ./...
	@set -eu; for task_fixture_dir in $(FIXTURE_DIRS) tests/fixtures/deploy-acceptance; do \
		$(GO) run ./cmd/foundry models check --dir "$$task_fixture_dir"; \
	done

docs-check:
	$(GO) run ./internal/cmd/checkdocs
	$(GO) run ./internal/cmd/apicomments

release-tools-check:
	cd tools/release && $(GO) vet ./... && $(GO) test ./...
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s tools -p '*_test.py'

DEPLOY_TOOLS_SHARD ?= 1/1
deploy-tools-check:
	PYTHONDONTWRITEBYTECODE=1 python3 tools/deploy/tests/run_unit_tests.py --shard $(DEPLOY_TOOLS_SHARD)

.PHONY: deploy-container-acceptance-amd64
deploy-container-acceptance-amd64:
	GO="$(GO)" PYTHONDONTWRITEBYTECODE=1 bash tools/deploy/tests/run_ci_acceptance.sh "$(DEPLOY_ACCEPTANCE_UBUNTU)" "$(DEPLOY_ACCEPTANCE_MODE)"

datatable-contracts:
	cd tests/fixtures/consumer && $(GO) test -timeout=$(TEST_TIMEOUT) -v ./clientcontracts -run '^(TestDatatableContractBytes|TestReportingContractCoverage)$$'

.PHONY: publish-client-contracts
publish-client-contracts:
	cd tests/fixtures/consumer && FOUNDRY_PUBLISH_CLIENT_CONTRACTS=1 $(GO) test -timeout=$(TEST_TIMEOUT) -count=1 -v ./clientcontracts -run '^TestPublishClientContracts$$'

typescript-tools-check:
	@test -n "$$FOUNDRY_TEST_NODE" -a -n "$$FOUNDRY_TEST_TYPESCRIPT" || { printf 'Set FOUNDRY_TEST_NODE and FOUNDRY_TEST_TYPESCRIPT to existing native tool paths.\n'; exit 1; }

typescript-check: typescript-tools-check
	cd tests/fixtures/consumer && FOUNDRY_TEST_TYPESCRIPT_REQUIRED=1 $(GO) test -timeout=$(TEST_TIMEOUT) -count=1 -v ./clientcontracts -run '^(TestTypeScriptClientAgainstRealHTTPAndWebSocket|TestClientFieldLimitsAndBindings)$$'

test-postgres:
	$(GO) run ./internal/cmd/testpostgres --go $(GO) --race --race-exempt '$(RACE_EXEMPT_IMPORTS)' --heavy '$(RACE_HEAVY_PACKAGES)' --shard $(TEST_POSTGRES_SHARD) --parallel $(TEST_POSTGRES_PARALLEL) --timeout $(TEST_TIMEOUT)

# Use an explicitly configured private PostgreSQL URL, as testkit/postgres owns.
# Each repetition uses an isolated schema with passing-test cleanup unless retention is enabled.
ORM_BENCH_TIME ?= 1s
ORM_BENCH_COUNT ?= 5
benchmark-orm:
	cd tests/fixtures/consumer && FOUNDRY_TEST_POSTGRES_REQUIRED=1 $(GO) test -timeout=$(TEST_TIMEOUT) -run '^TestORMBenchmarkReadsAgree$$' -bench '^BenchmarkORM' -benchmem -benchtime=$(ORM_BENCH_TIME) -count=$(ORM_BENCH_COUNT) .

TYPESCRIPT_BENCH_TIME ?= 1s
TYPESCRIPT_BENCH_COUNT ?= 5
benchmark-typescript:
	$(GO) test -timeout=$(TEST_TIMEOUT) -run '^TestRenderPerformanceFixtures$$' -bench '^(BenchmarkRender|BenchmarkRenderModules|BenchmarkReceivedNaming|BenchmarkGenerateCheck)$$' -benchmem -benchtime=$(TYPESCRIPT_BENCH_TIME) -count=$(TYPESCRIPT_BENCH_COUNT) ./typescript

verify: verify-source deploy-tools-check

# Everything in verify except the deployment tools. The three parts do not depend on each
# other, and CI runs each in a job of its own.
verify-source: verify-static verify-framework verify-fixtures

verify-static verify-framework verify-fixtures: export FOUNDRY_TEST_TYPESCRIPT_REQUIRED := 1
verify-static verify-framework verify-fixtures: gopls-tools-check toolchain-check typescript-tools-check
verify-static: fmt-check vet generate-check routes-check models-check docs-check release-tools-check
# verify-static vets the same packages with every analyzer.
verify-framework: TEST_VET := -vet=off
verify-framework: test
verify-fixtures: fixture-check

# Scans reuse installed tools and warm caches; no cold package measurement.
SECURITY_OUTPUT ?= .cache/security-check
security-check:
	@test -n "$$FOUNDRY_TEST_GOVULNCHECK" -a -n "$$FOUNDRY_TEST_GOPLS" -a -n "$$FOUNDRY_TEST_NODE" -a -n "$$FOUNDRY_TEST_NPM" || { printf 'Select existing scanner, gopls, Node and npm executables.\n'; exit 1; }
	PYTHONDONTWRITEBYTECODE=1 python3 tools/security_scan.py --go "$(GO)" --govulncheck "$$FOUNDRY_TEST_GOVULNCHECK" --gopls "$$FOUNDRY_TEST_GOPLS" --node "$$FOUNDRY_TEST_NODE" --npm "$$FOUNDRY_TEST_NPM" --module . --module tools/release $(foreach module,$(FIXTURE_DIRS),--module $(module)) --output "$(SECURITY_OUTPUT)"

# Native tests run without custom tags. Required mode prevents optional skips;
# bypass result caching here because shared-library changes are external inputs.
.PHONY: test-imaging-portable test-imaging-native
test-imaging-portable:
	CGO_ENABLED=0 $(GO) test ./imaging ./validation/imaging
	cd tests/fixtures/consumer && CGO_ENABLED=0 $(GO) test ./profiles -run '^TestImageRuntimeMissingLibrary$$'

test-imaging-native:
	CGO_ENABLED=1 FOUNDRY_TEST_VIPS_REQUIRED=1 $(GO) test -count=1 ./imaging ./validation/imaging
	cd tests/fixtures/consumer && CGO_ENABLED=1 FOUNDRY_TEST_VIPS_REQUIRED=1 $(GO) test -count=1 ./profiles -run '^(TestConfiguredNativeImageService|TestImageRuntimeMissingLibrary)$$'
