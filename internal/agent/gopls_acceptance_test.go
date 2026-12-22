package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/testkit"
)

// This gate deliberately requires an approved, existing real gopls executable.
// Ordinary tests skip it; make agent-smoke refuses to run without that selection.
func TestRealGoplsConsumer(t *testing.T) {
	testkit.TrackExternalInputs(t)
	executable := os.Getenv("FOUNDRY_TEST_GOPLS")
	if executable == "" {
		t.Skip("real gopls acceptance requires FOUNDRY_TEST_GOPLS; no installation is automatic")
	}
	if raceEnabled {
		t.Skip("gopls runs in a child process; race coverage of the client is in the protocol fixture tests")
	}
	if strings.ContainsRune(executable, filepath.Separator) && !filepath.IsAbs(executable) {
		absolute, err := filepath.Abs(executable)
		if err != nil {
			t.Fatal(err)
		}
		executable = absolute
	}
	workspace, err := filepath.Abs("../../tests/fixtures/consumer")
	if err != nil {
		t.Fatal(err)
	}
	checkConsumerEditorAnchors(t, workspace)
	path := filepath.Join(workspace, "package_graph_test.go")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	marker := "models.Users.ID,"
	start := strings.Index(source, marker)
	if start < 0 {
		t.Fatal("consumer expression for semantic inspection was removed")
	}
	selector := start + len("models.Users.")
	for _, operation := range []string{"complete", "hover", "definition"} {
		t.Run(operation, func(t *testing.T) {
			parallelRealGopls(t)
			offset := selector
			if operation != "complete" {
				offset++
			}
			options := Options{Workspace: workspace, File: path, Operation: operation, Gopls: executable, Line: strings.Count(source[:offset], "\n") + 1, Column: offset - strings.LastIndexByte(source[:offset], '\n')}
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			result, err := Inspect(ctx, options)
			if err != nil {
				t.Fatal(err)
			}
			if result.Server.Name != "gopls" {
				t.Fatalf("expected real gopls server identity, got %+v", result.Server)
			}
			// gopls may encode its full build information in Version. Log only
			// the version so this acceptance gate stays readable.
			version := result.Server.Version
			var build struct{ Version string }
			if json.Unmarshal([]byte(version), &build) == nil && build.Version != "" {
				version = build.Version
			}
			t.Logf("gopls server: %s %s", result.Server.Name, version)
			switch operation {
			case "complete":
				var list struct {
					Items []struct{ Label string } `json:"items"`
				}
				if err := json.Unmarshal(result.Payload, &list); err != nil {
					if err := json.Unmarshal(result.Payload, &list.Items); err != nil {
						t.Fatal(err)
					}
				}
				labels := make(map[string]bool)
				for _, item := range list.Items {
					labels[item.Label] = true
				}
				for _, method := range []string{"Email", "ID", "Nickname"} {
					found := false
					for label := range labels {
						found = found || label == method || strings.HasPrefix(label, method+"(")
					}
					if !found {
						t.Fatalf("gopls did not complete declaration field %s: %s", method, result.Payload)
					}
				}

			case "hover":
				text := string(result.Payload)
				for _, signature := range []string{"Primary[", "ID[", "User"} {
					if !strings.Contains(text, signature) {
						t.Fatalf("hover lost handwritten model signature %s: %s", signature, text)
					}
				}
			case "definition":
				if !strings.Contains(string(result.Payload), "/models/models_foundry.gen.go") {
					t.Fatalf("definition did not resolve the installed consumer's generated table member: %s", result.Payload)
				}
			}
			current, err := os.ReadFile(path)
			if err != nil || string(current) != source {
				t.Fatal("semantic inspection edited the consumer source")
			}
		})
	}
	type probeChunk struct {
		probes    []consumerEditorInspection
		once      sync.Once
		results   []Result
		err       error
		sourceErr error
	}

	runChunk := func(t *testing.T, c *probeChunk, ctx context.Context) ([]Result, error, error) {
		c.once.Do(func() {
			select {
			case realGoplsSlots <- struct{}{}:
				defer func() { <-realGoplsSlots }()
			case <-ctx.Done():
				c.err = ctx.Err()
				return
			}
			var operations []Options
			for _, probe := range c.probes {
				path := filepath.Join(workspace, probe.file)
				data, err := os.ReadFile(path)
				if err != nil {
					c.err = err
					return
				}
				source := string(data)
				prefix := probe.prefix
				start := strings.Index(source, prefix+probe.symbol)
				if start < 0 {
					c.err = fmt.Errorf("probe %s: consumer query inspection expression was removed", probe.name)
					return
				}
				for _, operation := range []string{"complete", "hover", "definition"} {
					offset := start + len(prefix)
					if operation != "complete" && probe.insert == "" {
						offset++
					}
					operations = append(operations, Options{
						Workspace: workspace,
						Insert:    probe.insert,
						File:      path,
						Operation: operation,
						Gopls:     executable,
						Line:      strings.Count(source[:offset], "\n") + 1,
						Column:    offset - strings.LastIndexByte(source[:offset], '\n'),
					})
				}
			}
			c.results, c.err, c.sourceErr = inspectConsumerEditorBatch(operations, func() ([]Result, error) {
				return retryEditorChunk(t, ctx, func() ([]Result, bool, error, error) {
					return inspectBatchProgress(ctx, operations, 45*time.Second, executable, []string{"serve"}, shutdownGrace)
				})
			})
		})
		return c.results, c.err, c.sourceErr
	}

	allProbes := consumerEditorProbes()
	const probeChunkLimit = 5
	for chunkStart := 0; chunkStart < len(allProbes); chunkStart += probeChunkLimit {
		chunkEnd := min(chunkStart+probeChunkLimit, len(allProbes))
		chunk := &probeChunk{probes: allProbes[chunkStart:chunkEnd]}
		for pIdx, probe := range chunk.probes {
			pIdx := pIdx
			probe := probe
			t.Run(probe.name, func(t *testing.T) {
				t.Parallel()
				results, batchErr, sourceErr := runChunk(t, chunk, t.Context())
				if sourceErr != nil {
					t.Error(sourceErr)
				}
				startOp := pIdx * 3
				endOp := startOp + 3
				if batchErr != nil {
					var failedOp int
					var opName string
					if n, _ := fmt.Sscanf(batchErr.Error(), "agent batch operation %d (%s):", &failedOp, &opName); n >= 1 {
						if failedOp > startOp && failedOp <= endOp {
							t.Fatalf("agent batch operation failed: %v", batchErr)
						} else if failedOp <= startOp {
							t.Fatalf("prior operation failed in agent batch: %v", batchErr)
						}
					} else {
						t.Fatalf("agent batch failed: %v", batchErr)
					}
				}
				if len(results) < endOp {
					t.Fatalf("incomplete editor scenario: got %d results, need at least %d", len(results), endOp)
				}
				for _, result := range results[startOp:endOp] {
					switch result.Operation {
					case "complete":
						var list struct {
							Items []struct{ Label string } `json:"items"`
						}
						if err := json.Unmarshal(result.Payload, &list); err != nil {
							if err := json.Unmarshal(result.Payload, &list.Items); err != nil {
								t.Fatal(err)
							}
						}
						for _, method := range probe.completion {
							found := false
							for _, item := range list.Items {
								found = found || item.Label == method || strings.HasPrefix(item.Label, method+"(")
							}
							if !found {
								t.Fatalf("gopls missed query method %s", method)
							}
						}
					case "hover":
						for _, part := range probe.hover {
							if !strings.Contains(string(result.Payload), part) {
								t.Fatalf("typed query hover lost %s: %s", part, result.Payload)
							}
						}
					case "definition":
						if !strings.Contains(string(result.Payload), probe.definition) {
							t.Fatal("query definition missed the handwritten ORM method")
						}
					}
				}
			})
		}
	}
}

// Check source anchors even when the real gopls gate is reserved for integration.
func TestConsumerEditorProbeAnchors(t *testing.T) {
	testkit.TrackExternalInputs(t)
	checkConsumerEditorAnchors(t, "../../tests/fixtures/consumer")
}

func checkConsumerEditorAnchors(t *testing.T, workspace string) {
	t.Helper()
	for _, probe := range consumerEditorProbes() {
		data, err := os.ReadFile(filepath.Join(workspace, probe.file))
		if err != nil {
			t.Errorf("editor probe %s: %v", probe.name, err)
			continue
		}
		if !strings.Contains(string(data), probe.prefix+probe.symbol) {
			t.Errorf("editor probe %s: consumer expression was removed from %s", probe.name, probe.file)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

// consumerEditorProbe owns one consumer expression and its semantic assertions.
// The preflight and actual gopls calls use this same catalogue.
type consumerEditorProbe struct {
	name, file, prefix, symbol string
	completion, hover          []string
	definition                 string
}

type consumerEditorInspection struct {
	consumerEditorProbe
	insert string
}

func consumerEditorProbes() []consumerEditorInspection {
	existing := []consumerEditorProbe{
		{"plain-socket-binder", "devicesocket/router.go", "return h.", "HandlePlainWebSocket", []string{"HandlePlainWebSocket", "HandleRaw"}, []string{"HandlePlainWebSocket", "PlainAdmission[", "Route[", "JSON[", "Conn["}, "/http/plain_websocket.go"},
		{"plain-socket-send", "devicesocket/workers.go", "if err = c.", "Send", []string{"Send", "Read", "ExpireAfter", "CloseWith"}, []string{"Send", "context.Context", "CoordinatorFrame"}, "/websocket/plain/conn.go"},
		{"plain-socket-inbound", "devicesocket/router.go", "limits, wire.", "WorkerFrameJSON", []string{"WorkerFrameJSON", "CoordinatorFrameJSON"}, []string{"JSON[", "WorkerFrame"}, "/devicesocket/wire/worker_frame_foundry.gen.go"},
		{"ticket-http-endpoint", "reporting/ticket_route.go", "return foundryhttp.", "TicketAuthenticated", []string{"TicketAuthenticated", "ValidateTicketAuthenticated", "InspectTicketAuthenticated"}, []string{"GuardBinding", "TicketRedeemer", "TicketEndpoint"}, "/http/ticket_endpoint.go"},
		{"ticket-http-url", "reporting/ticket_route.go", "endpoint.", "URL", []string{"URL", "Handle"}, []string{"secret.String", "NoPath", "NoQuery"}, "/http/ticket_endpoint.go"},
		{"ticket-datatable-model", "reporting/table_routes.go", "return datatable.", "TokenTickets", []string{"TokenTickets", "Routes"}, []string{"Identifiable", "Tokens", "Tickets"}, "/datatable/routes.go"},
		{"client-presentation", "clientcontracts/presentation.go", "parameter.", "WithPresentation", []string{"WithPresentation"}, []string{"Presentation", "QueryParameter"}, "/http/presentation.go"},
		{"application-spa-portal", "spaportals/portals.go", "builder.", "SPA", []string{"SPA", "HTTP", "Register", "Build"}, []string{"RouteID", "Assets", "SPAConfig", "Builder"}, "/application/builder.go"},
		{"configured-dates", "configuredprofile/timezone_test.go", "dates.", "Today", []string{"Now", "Today", "Parse", "Format", "AddDays"}, []string{"Date", "error"}, "/temporal/service.go"},
		{"configured-calendar", "configuredprofile/timezone_test.go", "calendar.", "DailyAt", []string{"DailyAt", "Cron", "In", "Weekly"}, []string{"ID", "Handler", "Declaration"}, "/schedule/calendar.go"},
		{"configured-timezone-key", "configuredprofile/timezone_test.go", "keys.TimeZone.", "Set", []string{"Set", "Name", "Sensitive"}, []string{"Settings", "ZoneName"}, "/config/schema.go"},
		{"configured-log-rotation", "configuredprofile/logging_test.go", "policy.", "MaxBytes", []string{"MaxBytes", "MaxFiles", "MaxAge", "Disabled"}, []string{"int64"}, "/logging/rotation_config.go"},
		{"configured-log-rotation-key", "configuredprofile/logging_test.go", "keys.Sink.Rotation.MaxBytes.", "Set", []string{"Set", "Name", "Sensitive"}, []string{"ChannelSettings", "int64"}, "/config/schema.go"},
		{"webhook-typed-account", "security/contracts.go", "delivery.", "Account", []string{"Account", "Provider", "ID", "Timestamp"}, []string{"BillingAccountID"}, "/webhook/verifier.go"},
		{"migration-reconciliation", "security/contracts.go", "runner.", "Reconcile", []string{"Reconcile", "Up", "Status"}, []string{"Progress", "StatementOutcome", "error"}, "/database/migrate/progress.go"},
		{"configured-mail-selector", "bootstrap/supporting.go", "services.Mailers.", "Mailer", []string{"Mailer", "Default", "Names"}, []string{"MailerName", "Mailer", "error"}, "/email/named.go"},
		{"configured-typed-job", "bootstrap/supporting.go", "d.work.", "Dispatch", []string{"Dispatch", "Capture", "Enqueue"}, []string{"Profile", "Receipt", "Context"}, "/jobs/connection.go"},
		{"configured-browser-binding", "bootstrap/persistent_test.go", "members.", "Binding", []string{"Binding", "Browser", "Sessions"}, []string{"GuardBinding", "Member"}, "/application/auth_providers.go"},
		{"bootstrap-domain-actor", "bootstrap/routes.go", "actor.", "Name", []string{"Name", "ID"}, []string{"Name", "string"}, "/bootstrap/models.go"},
		{"bootstrap-image-service", "bootstrap/routes.go", "services.", "Image", []string{"Image", "Database", "Cache", "Disk"}, []string{"Engine", "error"}, "/application/services.go"},
		{"bootstrap-configured-timeout", "bootstrap/bootstrap_test.go", "keys.App.HTTP.Server.RequestTimeout.", "Set", []string{"Set", "Name", "Sensitive"}, []string{"Settings", "Duration"}, "/config/schema.go"},
		{"configured-default-cache", "configured/settings.go", "configured.", "Cache", []string{"Cache", "Database", "Disk", "RedisConnection"}, []string{"Store", "error"}, "/infrastructure/services.go"},
		{"configured-named-cache", "configured/settings.go", "configured.Caches.", "Store", []string{"Store", "Default", "Names", "DefaultName"}, []string{"StoreName", "Store", "error"}, "/cache/named.go"},
		{"configured-typed-default", "configured/settings_test.go", "keys.Services.Cache.Default.", "Set", []string{"Set", "Name", "Sensitive"}, []string{"StoreName", "Settings"}, "/config/schema.go"},
		{"generated-config-field", "startupconfig/settings_test.go", "keys.HTTP.", "Port", []string{"Port", "Timeout", "Listen", "Origins"}, []string{"Key[", "Settings", "Port"}, "/startupconfig/settings_foundry.gen.go"},
		{"generated-config-override", "startupconfig/settings_test.go", "keys.HTTP.Port.", "Set", []string{"Set", "Name", "Sensitive"}, []string{"Override[", "Settings", "Port"}, "/config/schema.go"},
		{"production-readiness-module", "tooling/production.go", "health.", "Module", []string{"Module", "NewRegistry", "Probe"}, []string{"Probe", "Resolver", "Module"}, "/health/module.go"},
		{"production-diagnostics-module", "tooling/production.go", "diagnostics.", "Module", []string{"Module", "Route", "New"}, []string{"Config", "Registry", "Module"}, "/diagnostics/module.go"},
		{"production-protected-diagnostics", "tooling/production.go", "diagnostics.", "Route", []string{"Route", "Status", "Metrics", "Readiness"}, []string{"AuthenticatedRoute", "RouteRegistration"}, "/diagnostics/route.go"},
		{"production-shared-observation", "tooling/production.go", "observability.", "Observe", []string{"Observe", "Operation", "OutcomeFor", "New"}, []string{"Operation", "Context", "error"}, "/observability/operation.go"},
		{"production-traced-job", "tooling/production.go", "definition.", "Capture", []string{"Capture", "Dispatch", "Enqueue"}, []string{"Options[", "Pending[", "Context"}, "/jobs/dispatcher.go"},
		{"production-readiness-report", "tooling/production_test.go", "status.", "Readiness", []string{"Readiness", "Liveness", "Snapshot"}, []string{"ReadinessReport", "Context", "error"}, "/diagnostics/runtime.go"},
		{"production-maintenance-gate", "tooling/production_test.go", "recorder.Gate().", "Set", []string{"Set", "Mode", "Admit", "Drain"}, []string{"bool", "error"}, "/maintenance/gate.go"},
		{"production-owned-observation", "tooling/production_test.go", "foundation.", "WithObservability", []string{"WithObservability", "WithShutdownTimeout"}, []string{"Recorder", "Option"}, "/foundation/observability.go"},
		{"database-primary-read", "tooling/routing.go", "db.", "Primary", []string{"Primary", "QueryRead", "Health", "RoutingStats"}, []string{"PrimaryExecutor"}, "/database/routing.go"},
		{"database-routed-module", "tooling/routing.go", "postgres.", "RoutedModule", []string{"RoutedModule", "OpenRouted", "RoutingConfig"}, []string{"RoutingConfig", "Module"}, "/database/postgres/routing.go"},
		{"database-endpoint-health", "tooling/routing.go", "db.", "Health", []string{"Health", "PingPrimary", "PingRead"}, []string{"PoolHealth", "Context"}, "/database/routing.go"},
		{"binary-draft", "binarymodels/record.go", "orm.", "Set", []string{"Eq", "In", "Set"}, []string{"ColumnHandle[", "Assignment["}, "/database/orm/operators.go"},
		{"binary-equality", "binarymodels/record.go", "orm.", "Eq", []string{"Eq", "In", "Ne", "Set"}, []string{"ColumnHandle[", "Predicate["}, "/database/orm/operators.go"},
		{"binary-nullable", "binarymodels/record.go", "expr.", "Value", []string{"Value", "Param", "CountField"}, []string{"ColumnHandle[", "Expression["}, "/database/orm/expr/expression.go"},
		{"binary-custom-input", "binarymodels/record.go", "orm.", "ConflictSet", []string{"ConflictSet", "ConflictIncoming", "ConflictNull"}, []string{"ColumnHandle[", "ConflictUpdate["}, "/database/orm/conflict.go"},
		{"tooling-cli-declaration", "tooling/commands.go", "Greet.", "Declare", []string{"Declare", "Name", "Validate"}, []string{"Handler[", "Greeting", "Resolver"}, "/cli/command.go"},
		{"tooling-cli-parse", "tooling/commands.go", "registry.", "Parse", []string{"Parse", "Describe"}, []string{"Invocation", "[]string", "Writer"}, "/cli/command.go"},
		{"tooling-cli-invocation", "tooling/commands.go", "invocation.", "Run", []string{"Run", "Name"}, []string{"Context", "Resolver", "Streams"}, "/cli/command.go"},
		{"tooling-inspection", "tooling/commands.go", "inspection.", "Collect", []string{"Collect", "Command", "Write"}, []string{"Sources", "Report", "error"}, "/inspection/report.go"},
		{"tooling-factory-new", "tooling/database.go", "factory.", "Define", []string{"Define", "Sequence", "Factory"}, []string{"Build[", "Assignment[", "error"}, "/testkit/factory/orm.go"},
		{"tooling-query-plan", "tooling/database.go", "orm.", "Explain", []string{"Explain", "ExplainAnalyze", "ExplainLocked"}, []string{"Executor", "Plan", "error"}, "/database/orm/explain.go"},
		{"tooling-locked-analysis", "tooling/database.go", "orm.", "ExplainAnalyzeLocked", []string{"ExplainLocked", "ExplainAnalyzeLocked"}, []string{"Tx", "LockedQuery[", "Plan", "error"}, "/database/orm/explain.go"},
		{"tooling-factory-draft", "tooling/editor_examples_test.go", "records.", "Create", []string{"Draft", "Create", "CreateMany", "WithStates"}, []string{"WriteRecord", "Context", "error"}, "/testkit/factory/factory.go"},
		{"plugin-registration", "pluginusage/bootstrap.go", "foundry.New().", "RegisterPlugin", []string{"RegisterPlugin", "Register", "Build", "Inspect", "OverrideContributions"}, []string{"Plugin", "Builder"}, "/foundation/plugins.go"},
		{"plugin-inspection", "pluginusage/bootstrap.go", "builder.", "Inspect", []string{"Inspect", "Build", "RegisterPlugin"}, []string{"context.Context", "Inspection", "error"}, "/foundation/inspection.go"},
		{"plugin-override", "pluginusage/bootstrap.go", "builder.", "OverrideContributions", []string{"OverrideContributions", "RegisterPlugin", "Replace"}, []string{"ProviderID", "Registrar", "Builder"}, "/foundation/inspection.go"},
		{"plugin-assets", "pluginusage/bootstrap.go", "assets.", "Bundles", []string{"Bundles", "New", "Register", "Recover"}, []string{"Resolver", "Bundle", "error"}, "/plugin/assets/assets.go"},
		{"plugin-scaffold-resolution", "pluginusage/bootstrap.go", "scaffold.", "Resolve", []string{"Resolve", "New", "Register", "Declarations"}, []string{"Resolver", "Scaffold", "error"}, "/plugin/scaffold/scaffold.go"},
		{"plugin-asset-publication", "pluginusage/plugins_test.go", "bundles[0].", "Publish", []string{"Publish", "Files", "Info"}, []string{"context.Context", "string", "bool", "Report", "error"}, "/plugin/assets/assets.go"},
		{"plugin-scaffold-publication", "pluginusage/plugins_test.go", "scaffold.", "Publish", []string{"Publish", "Render", "Info"}, []string{"context.Context", "Report", "error"}, "/plugin/scaffold/scaffold.go"},

		{"workflow-patch-service", "teamworkflow/routes.go", "s.", "Patch", []string{"Patch", "Submit", "Routes"}, []string{"Actor", "PatchRequest", "ActionEnvelope"}, "/teamworkflow/service.go"},
		{"workflow-transaction-service", "teamworkflow/routes.go", "s.", "Submit", []string{"Patch", "Submit", "Routes"}, []string{"Tx", "Actor", "SubmissionRequest", "ActionEnvelope"}, "/teamworkflow/service.go"},
		{"workflow-tagged-result", "teamworkflow/service.go", "", "ActionFromQueued", []string{"ActionFromQueued", "ActionFromUpdated"}, []string{"SubmissionView", "Action", "error"}, "/teamworkflow/action_foundry.gen.go"},
		{"idempotency-core-run", "idempotenthttp/operation.go", "op.", "Run", []string{"Run", "Validate", "Definition"}, []string{"Scope", "Key", "Submission", "Receipt"}, "/idempotency/operation.go"},
		{"idempotency-bound-handler", "idempotenthttp/order_route.go", "operation.", "Handle", []string{"Handle"}, []string{"Tx", "Actor", "Workspace", "Receipt"}, "/http/modelbinding/idempotency.go"},
		{"idempotency-configured-store", "idempotenthttp/application.go", "services.", "Idempotency", []string{"Idempotency", "Database", "Events"}, []string{"Store", "error"}, "/application/idempotency.go"},
		{"scoped-pool-settings", "isolatedhttp/isolation_test.go", "environment.", "Settings", []string{"Settings", "Start", "Migrate"}, []string{"DatabaseSettings"}, "/testkit/postgres/application/environment.go"},
		{"scoped-named-connection", "isolatedhttp/isolation_test.go", "pgapp.", "On", []string{"On", "Bind"}, []string{"ConnectionName", "Selection"}, "/testkit/postgres/application/environment.go"},
		{"scoped-orm-fields", "isolatedhttp/application.go", "RecordRows.", "Name", []string{"Name", "Text", "Key", "Query"}, []string{"string", "Record"}, "/isolatedhttp/models_foundry.gen.go"},
		{"nested-project-field", "nestedbindings/bindings.go", "input.Model.Parent.Child.", "Slug", []string{"ID", "TeamID", "Slug", "Team", "Tasks"}, []string{"Slug"}, "/nestedbindings/models.go"},
		{"nested-task-field", "nestedbindings/bindings.go", "input.Model.Child.", "Slug", []string{"ID", "ProjectID", "Slug"}, []string{"Slug"}, "/nestedbindings/models.go"},
		{"nested-alternate-key", "nestedbindings/bindings.go", "modelbinding.", "ByColumn", []string{"ByColumn", "ThroughRelation", "ThroughSelectedRelation", "Then"}, []string{"ColumnHandle", "Resolver", "Executor"}, "/http/modelbinding/orm.go"},
		{"form-generated-field", "requestflow/guide_recipes.go", "fields.", "Name", []string{"Name", "Title", "Tags", "Blocked"}, []string{"Field", "Submission", "string"}, "/requestflow/submission_foundry.gen.go"},
		{"form-preparation-input", "requestflow/forms.go", "input.Body.", "Name", []string{"Name", "Title", "Tags", "Blocked"}, []string{"string"}, "/requestflow/forms.go"},
		{"form-typed-actor", "requestflow/forms.go", "actor.", "Enabled", []string{"ID", "Enabled"}, []string{"bool"}, "/requestflow/forms.go"},
		{"union-constructor", "unions/payment.go", "", "PaymentMethodFromCard", []string{"PaymentMethodFromCard", "PaymentMethodFromBank"}, []string{"CardDTO", "PaymentMethod", "error"}, "/unions/payment_method_foundry.gen.go"},
		{"union-accessor", "unions/payment.go", "input.", "Card", []string{"Card", "Bank", "Wrapped"}, []string{"CardDTO", "bool"}, "/unions/payment_method_foundry.gen.go"},
		{"union-payload", "unions/payment.go", "card.", "Token", []string{"Token", "Sequence", "Labels"}, []string{"string"}, "/unions/payment.go"},
		{"generic-dto-data", "genericdto/envelope.go", "in.Data.", "Name", []string{"Name", "ID", "Note", "Sequence"}, []string{"string"}, "/genericdto/envelope.go"},
		{"generic-dto-contract", "genericdto/envelope.go", "", "EnvelopeJSON", []string{"EnvelopeJSON", "EnvelopeValidationFields"}, []string{"JSON", "Envelope", "T"}, "/genericdto/envelope_foundry.gen.go"},
		{"generic-dto-validation", "genericdto/envelope.go", "EnvelopeValidationFields[UserDTO]().", "Data", []string{"Data", "Trace"}, []string{"Field", "Envelope", "UserDTO"}, "/genericdto/envelope_foundry.gen.go"},
		{"client-manifest-build", "clientcontracts/contracts.go", "manifest.", "Build", []string{"Build", "Decode", "Sources", "Manifest"}, []string{"context.Context", "Sources", "Manifest", "error"}, "/contract/manifest/build.go"},
		{"client-typescript-publication", "clientcontracts/contracts.go", "typescript.", "Generate", []string{"Generate", "Render", "Options", "Report"}, []string{"context.Context", "Manifest", "Options", "Report"}, "/typescript/generate.go"},
		{"client-realtime-metadata", "clientcontracts/contracts.go", "websocket.", "DescribeClient", []string{"DescribeClient", "ProtocolDescription", "DefaultConfig"}, []string{"Registry", "Config", "ClientDescription", "error"}, "/websocket/client_metadata.go"},
		{"client-openapi-adapter", "clientcontracts/contracts_test.go", "openapi.", "Render", []string{"Render", "Options", "SpecificationVersion"}, []string{"Manifest", "Options", "byte", "error"}, "/openapi/openapi.go"},
		{"client-manifest-snapshot", "clientcontracts/contracts_test.go", "source.", "Snapshot", []string{"JSON", "Snapshot"}, []string{"Document", "error"}, "/contract/manifest/serialization.go"},
		{"httpclient-request", "outgoing/client.go", "s.client.", "Post", []string{"Post", "Get", "Request", "Do", "Stream", "Close"}, []string{"string", "Request"}, "/httpclient/request.go"},
		{"httpclient-typed-json", "outgoing/client.go", "httpclient.", "JSON", []string{"JSON", "DecodeJSON", "New", "DefaultConfig"}, []string{"contract.JSON", "Request", "payload", "error"}, "/httpclient/json.go"},
		{"httpclient-owned-stream", "outgoing/client.go", "s.client.", "Stream", []string{"Stream", "Do", "Snapshot", "Close"}, []string{"context.Context", "Request", "StreamResponse", "error"}, "/httpclient/client.go"},

		{"validation-translated-message", "localization/validation.go", "validation.", "WithTranslation", []string{"WithTranslation", "ValidateMessages", "MessageDefinitions"}, []string{"Rule", "Message", "args"}, "/validation/messages.go"},
		{"message-typed-bind", "localization/messages.go", "WelcomeArgsMessage().", "Bind", []string{"Bind", "BindLiteral", "Format"}, []string{"WelcomeArgs", "PreparedMessage", "Template"}, "/i18n/message/message.go"},
		{"message-typed-format", "localization/messages.go", "WelcomeArgsMessage().", "Format", []string{"Format", "Key", "Definition", "Description", "Registration"}, []string{"WelcomeArgs", "Catalog", "LocaleID", "Result"}, "/i18n/message/message.go"},
		{"message-generated-contract", "localization/messages.go", "", "CartArgsMessage", []string{"CartArgsMessage", "CartArgsJSON", "CartArgsValidationFields"}, []string{"Message", "CartArgs"}, "/localization/cart_args_foundry.gen.go"},
		{"message-catalog-load", "localization/messages.go", "i18n.", "Load", []string{"Load", "NewCatalog", "NewLocaleSet", "WithLocale"}, []string{"FS", "LocaleCatalog", "MessageDefinition", "Catalog"}, "/i18n/load.go"},
		{"message-enum-label", "localization/messages.go", "Draft.EnumDescriptor().", "LabelDefinitions", []string{"LabelKey", "Label", "LabelDefinitions", "Definition"}, []string{"MessageDefinition", "error"}, "/enum/labels.go"},

		{"datatable-typed-page", "reporting/http.go", "Members.", "Query", []string{"Query", "Count", "Export", "Download", "Inspect"}, []string{"Authority", "Request", "Page", "MemberRow"}, "/datatable/manager.go"},
		{"datatable-http-download", "reporting/http.go", "Members.", "Download", []string{"Download", "Export"}, []string{"Authority", "ExportOptions", "Download", "error"}, "/datatable/http.go"},
		{"datatable-declaration", "reporting/members.go", "datatable.", "Define", []string{"Define", "Column", "Where", "Related"}, []string{"Spec", "Table"}, "/datatable/declaration.go"},
		{"datatable-typed-filter", "reports/datatable_filters.go", "datatable.", "NullableWhere", []string{"NullableWhere", "Where", "Having", "NullableHaving"}, []string{"QueryCodec", "RowNullable", "FilterSource", "Nullable"}, "/datatable/filter.go"},
		{"datatable-queued-export", "reporting/export_job.go", "datatable.", "ExportHandler", []string{"ExportHandler"}, []string{"Table", "Artifact", "Handler", "error"}, "/datatable/jobs.go"},
		{"datatable-column-sort", "reporting/members.go", "datatable.", "SortBy", []string{"SortBy", "FilterBy", "Searchable", "ExportAs"}, []string{"Selected[", "ColumnOption["}, "/datatable/column.go"},
		{"datatable-column-search", "reporting/members.go", "datatable.", "Searchable", []string{"SortBy", "FilterBy", "Searchable", "ExportAs"}, []string{"RowValue[", "ColumnOption["}, "/datatable/column.go"},
		{"datatable-column-export", "reporting/members.go", "datatable.", "ExportAs", []string{"SortBy", "FilterBy", "Searchable", "ExportAs"}, []string{"Selected[", "Cell[", "ColumnOption["}, "/datatable/column.go"},
		{"datatable-generated-row", "reporting/members.go", "", "MemberRowColumns", []string{"MemberRowColumns", "MemberRowJSON"}, []string{"MemberRowColumnSet"}, "/reporting/member_row_foundry.gen.go"},

		// Handwritten reporting coverage supplements the legacy scope and inference probes.
		{"datatable-row-schema", "reporting/members.go", "datatable.Column(wire.", "Name", []string{"ID", "Name", "Nickname", "State", "Balance"}, []string{"Binding[", "MemberRow", "string"}, "/reporting/member_row_foundry.gen.go"},
		{"orm-projection-select", "projectionqueries/projections_postgres_test.go", "rows.", "Select", []string{"Select", "Map", "MapSelected", "Define"}, []string{"SelectionSource[", "Schema[", "Mapping[", "Query["}, "/database/orm/rows/projection.go"},
		{"orm-projection-mapping", "joinqueries/joins_postgres_test.go", "rows.", "MapSelected", []string{"MapSelected", "Map", "Select"}, []string{"Field[", "Selected[", "Mapping["}, "/database/orm/rows/projection.go"},
		{"orm-report-total-field", "reporting/orders.go", "datatable.Column(wire.", "Total", []string{"MemberID", "Count", "Total"}, []string{"Binding[", "MemberTotal", "Nullable[", "Decimal"}, "/reporting/member_total_foundry.gen.go"},
		{"orm-report-count-field", "reporting/orders.go", "datatable.Column(wire.", "Count", []string{"MemberID", "Count", "Total"}, []string{"Binding[", "MemberTotal", "int64"}, "/reporting/member_total_foundry.gen.go"},
		{"orm-report-aggregate", "reporting/orders.go", "expr.", "Sum", []string{"Sum", "Count", "Avg", "Min"}, []string{"NullableOrderedAggregate[", "Decimal"}, "/database/orm/expr/aggregate_fields.go"},
		{"orm-report-compile", "expressionqueries/expressions_test.go", "rows.", "CompileRead", []string{"CompileRead", "PreflightRead", "EachRead"}, []string{"ReadSource[", "Statement", "error"}, "/database/orm/rows/read_terminal.go"},
		{"datatable-report-compile", "reporting/table_recipes.go", "datatable.", "Compile", []string{"Compile", "Define", "New"}, []string{"Table[", "Config", "Request", "Statements", "error"}, "/datatable/compile.go"},
		{"orm-report-join", "reporting/orders.go", "rows.", "InnerJoin", []string{"InnerJoin", "LeftJoin", "On", "Scope"}, []string{"JoinOn[", "Source[", "InnerJoined["}, "/database/orm/rows/join.go"},
		{"orm-report-nullable-text", "reporting/members.go", "datatable.", "NullableText", []string{"NullableText", "Text", "Number", "Enum"}, []string{"ColumnHandle[", "Nullable[", "ColumnRegistration["}, "/datatable/bound_columns.go"},
		{"orm-report-primary-role", "reporting/models_foundry.gen.go", "orm.", "PrimaryOf", []string{"PrimaryOf", "TableOf", "SoftDeleteOf"}, []string{"Builder[", "Key[", "Primary["}, "/database/orm/column_role.go"},
		{"orm-report-grouping", "reporting/orders.go", "rows.", "GroupSource", []string{"GroupSource", "WhereSource", "From"}, []string{"SelectionSource[", "GroupKey[", "Input["}, "/database/orm/rows/plan.go"},

		{"attachment-typed-replace", "profiles/profile.go", "Avatar.", "Replace", []string{"Replace", "Add", "Find", "Load"}, []string{"Reference", "Upload", "Result", "error"}, "/attachments/write.go"},
		{"attachment-localized-batch", "profiles/profile.go", "Localized.", "LoadLocalized", []string{"LoadLocalized", "ForLocale", "Resolve"}, []string{"Reference", "LocalizedBatch", "error"}, "/attachments/localized.go"},
		{"metadata-typed-value", "profiles/profile.go", "PreferencesKey.", "Set", []string{"Set", "Get", "Load"}, []string{"Reference", "Preferences", "error"}, "/metadata/values.go"},
		{"metadata-typed-matching", "profiles/profile_test.go", "metadata.", "Matching", []string{"Matching", "Define"}, []string{"context.Context", "Key[", "Predicate[", "error"}, "/metadata/matching.go"},
		{"translation-typed-locale", "profiles/profile.go", "Label.", "Set", []string{"Set", "Get", "Resolve", "Load"}, []string{"Reference", "LocaleID", "string", "error"}, "/translations/write.go"},
		{"settings-transactional-default", "profiles/profile.go", "PageSize.", "EnsureIn", []string{"EnsureIn", "Ensure", "GetOr"}, []string{"uint32", "database.Tx", "savepoint", "Parent rollback"}, "/settings/values.go"},
		{"trigram-similarity", "trigramqueries/search.go", "expr.", "TrigramSimilarity", []string{"TrigramSimilarity", "TrigramSimilarityNullable", "TrigramMatch"}, []string{"RowValue[", "OrderedRowExpression[", "float64"}, "/database/orm/expr/trigram_expression.go"},
		{"trigram-transaction-threshold", "trigramqueries/search.go", "expr.", "SetTrigramThreshold", []string{"SetTrigramThreshold", "TrigramMatch"}, []string{"context.Context", "database.Tx", "float64", "error"}, "/database/orm/expr/trigram_expression.go"},
		{"geographic-spherical-distance", "scalarqueries/geographic_test.go", "expr.", "SphericalDistance", []string{"SphericalDistance", "NewGeographicPoint"}, []string{"GeographicPoint", "OrderedRowExpression["}, "/database/orm/expr/geographic_expression.go"},
		{"settings-typed-default", "profiles/profile.go", "PageSize.", "GetOr", []string{"GetOr", "Set", "Ensure", "Configure"}, []string{"uint32", "error"}, "/settings/values.go"},
		{"image-immutable-plan", "profiles/profile.go", "imaging.NewPlan().", "Fill", []string{"Fill", "Resize", "Format", "Crop"}, []string{"int", "bool", "Plan"}, "/imaging/plan.go"},
		{"image-positioned-sizing", "profiles/images.go", "\t\t", "Contain", []string{"FillAt", "Pad", "Contain", "Canvas", "RotateDegrees"}, []string{"int", "NRGBA", "Position", "Plan"}, "/imaging/geometry.go"},
		{"image-layer-composition", "profiles/images.go", "\t\t", "Insert", []string{"Insert", "Mask", "Sharpen", "Resampling"}, []string{"Result", "Placement", "Plan"}, "/imaging/composite.go"},
		{"image-text-options", "profiles/image_labels.go", "\t\t", "Text", []string{"Text", "Draw", "Rectangle", "Ellipse", "Polygon"}, []string{"string", "TextOptions", "Plan"}, "/imaging/text.go"},
		{"image-shape-style", "profiles/image_labels.go", "\t\t", "Rectangle", []string{"Rectangle", "Circle", "Line", "Draw"}, []string{"float64", "ShapeStyle", "Plan"}, "/imaging/path.go"},
		{"image-animation-policy", "profiles/animated_images.go", "\t\t", "Frames", []string{"Frames", "Fit", "Format", "Insert"}, []string{"Frames", "Plan"}, "/imaging/plan.go"},
		{"image-png-compression", "profiles/image_encoding.go", "\t\t", "PNGCompression", []string{"PNGCompression", "AVIFSpeed", "AVIFAlphaQuality"}, []string{"PNGCompression", "Plan"}, "/imaging/encoding.go"},
		{"image-avif-speed", "profiles/image_encoding.go", "\t\t", "AVIFSpeed", []string{"AVIFSpeed", "AVIFQuality", "AVIFAlphaQuality"}, []string{"int", "Plan"}, "/imaging/encoding.go"},
		{"image-webp-mode", "profiles/image_encoding.go", "\t\t", "WebPMode", []string{"WebPMode", "WebPQuality", "WebPMethod"}, []string{"WebPMode", "Plan"}, "/imaging/encoding.go"},
		{"image-native-crop", "profiles/native_images.go", "\t\t", "SmartFill", []string{"SmartFill", "ToSRGB", "Format"}, []string{"CropInterest", "Plan"}, "/imaging/backend.go"},
		{"image-native-color", "profiles/native_images.go", "\t\t", "ToSRGB", []string{"ToSRGB", "SmartFill", "Metadata"}, []string{"Plan"}, "/imaging/backend.go"},
		{"image-native-status", "profiles/image_runtime_test.go", "engine.", "NativeError", []string{"NativeError", "Capabilities", "Inspect", "ProcessBytes"}, []string{"error"}, "/imaging/backend.go"},
		{"country-typed-lookup", "profiles/profile_test.go", "countries.", "Find", []string{"Find", "Seed", "Seeder", "Countries"}, []string{"Code", "Country", "error"}, "/countries/queries.go"},

		{"notification-typed-capture", "notifying/orders.go", "binding.", "Capture", []string{"Capture", "Send", "Registration"}, []string{"Reference", "PendingNotification", "error"}, "/notifications/capture.go"},
		{"notification-transaction-enqueue", "notifying/orders.go", "pending.", "Enqueue", []string{"Enqueue", "Send", "ID"}, []string{"Tx", "DeliveryJob", "Outbox", "error"}, "/notifications/jobs.go"},
		{"notification-owned-inbox", "notifying/orders.go", "inbox.", "List", []string{"List", "MarkRead", "MarkUnread", "UnreadCount"}, []string{"PageRequest", "Record", "error"}, "/notifications/inbox.go"},
		{"notification-realtime-scopes", "notifying/orders.go", "realtime.", "WithAccessScopes", []string{"WithAccessScopes", "WithReplay", "Registration"}, []string{"AccessScopes", "Realtime"}, "/notifications/realtime.go"},

		{"email-upload-attachment", "mailing/upload_mail.go", "s.base.", "AttachUpload", []string{"AttachUpload", "AttachStored", "Attach", "AttachData"}, []string{"Context", "UploadSource", "Message", "error"}, "/email/attachment_sources.go"},
		{"email-stored-attachment", "articles/email_references.go", "message.", "AttachStored", []string{"AttachStored", "AttachUpload"}, []string{"StoredAttachment", "Message", "error"}, "/email/attachment_sources.go"},
		{"email-cloudflare-driver", "mailing/configured_test.go", "infrastructure.", "CloudflareMail", []string{"CloudflareMail", "SMTPMail", "SESMail", "ResendMail", "PostmarkMail", "MailgunMail"}, []string{"MailDriver"}, "/infrastructure/mail_settings.go"},
		{"email-cloudflare-config", "mailing/configured_test.go", "keys.API.", "AccountID", []string{"AccountID", "Token", "Endpoint"}, []string{"Key[", "MailerSettings", "string"}, "/infrastructure/mailer_settings_foundry.gen.go"},
		{"email-typed-template", "mailing/welcome.go", "email.", "NewTemplate", []string{"NewTemplate", "NewDynamicTemplate"}, []string{"TemplateSource", "Template", "error"}, "/email/template.go"},
		{"email-job-handler", "mailing/welcome.go", "email.", "JobHandler", []string{"JobHandler", "NewMessage"}, []string{"Mailer", "Builder", "Handler"}, "/email/job.go"},
		{"email-mailer-send", "mailing/welcome.go", "s.mailer.", "Send", []string{"Send", "Snapshot", "Close"}, []string{"Message", "SendOptions", "Result", "error"}, "/email/mailer.go"},

		{"websocket-distributed-constructor", "realtime/orders.go", "websocket.", "NewDistributed", []string{"NewDistributed", "NewPublisher"}, []string{"Registry", "ClusterBackend", "ClusterConfig", "Hub", "error"}, "/websocket/cluster_runtime.go"},
		{"websocket-typed-disconnect", "realtime/orders.go", "websocket.", "DisconnectSubject", []string{"DisconnectSubject", "DisconnectConnection"}, []string{"Guard", "Reference", "PublisherSource", "error"}, "/websocket/disconnect.go"},
		{"websocket-protected-diagnostics", "realtime/orders.go", "websocket.", "Diagnose", []string{"Diagnose"}, []string{"Guard", "Diagnostics", "error"}, "/websocket/diagnostics.go"},
		{"typed-websocket-publish", "realtime/orders.go", "return websocket.", "Publish", []string{"Publish", "Broadcast", "DefineOutgoing"}, []string{"Channel", "Outgoing", "MessageID", "error"}, "/websocket/publish.go"},
		{"typed-websocket-handler", "realtime/orders.go", "Inspect.", "Authorize", []string{"Authorize", "Handle"}, []string{"MessageContext", "OrderResponse", "error"}, "/websocket/event.go"},
		{"typed-websocket-owned-room", "realtime/orders.go", "websocket.", "OwnedRooms", []string{"OwnedRooms", "Private", "Public"}, []string{"Guard", "Reference", "Channel"}, "/websocket/channel.go"},
		{"typed-websocket-channel-scopes", "realtime/orders.go", "channel.", "WithAccessScopes", []string{"WithAccessScopes", "WithHooks", "WithReplay"}, []string{"AccessScopes", "Channel"}, "/websocket/channel.go"},
		{"typed-schedule-daily", "scheduling/reports.go", "schedule.", "DailyAt", []string{"DailyAt", "Every", "JobTarget"}, []string{"ID", "time.Location", "Handler", "Declaration"}, "/schedule/declaration.go"},
		{"typed-schedule-next", "scheduling/reports.go", "spec.", "Next", []string{"Next", "TimeZone", "Validate"}, []string{"time.Time", "error"}, "/schedule/spec.go"},
		{"typed-schedule-module", "scheduling/reports.go", "schedule.", "Module", []string{"Module", "New", "NewRegistry"}, []string{"Scheduler", "lease.Manager", "foundation.Module"}, "/schedule/module.go"},
		{"typed-job-dispatch", "background/welcome.go", "return welcome.", "Dispatch", []string{"Dispatch", "Capture", "Enqueue", "Inspect"}, []string{"Welcome", "Options", "Receipt"}, "/jobs/connection.go"},
		{"typed-job-retry", "background/operations.go", "WelcomeJob.", "Retry", []string{"Retry", "Inspect", "Cancel"}, []string{"Welcome", "RetryToken"}, "/jobs/retry.go"},
		{"configured-job-middleware", "background/operations.go", "application.", "JobWith", []string{"Job", "JobWith"}, []string{"HandlerOptions", "JobDeclaration"}, "/application/declarations.go"},
		{"typed-job-workflow-step", "background/module.go", "first.", "Step", []string{"Step", "Dispatch", "Enqueue"}, []string{"Step"}, "/jobs/workflow.go"},
		{"typed-job-module", "background/module.go", "jobs.", "ConnectionModule", []string{"ConnectionModule", "WorkerModule", "NewDispatcher"}, []string{"Dispatcher", "foundation", "Module"}, "/jobs/module.go"},

		{"typed-storage-put", "storing/files.go", "disk.", "Put", []string{"Put", "Open", "List"}, []string{"ObjectKey", "io.Reader", "PutOptions", "StoredObject"}, "/storage/disk.go"},
		{"typed-storage-download", "storing/files.go", "storagehttp.", "Download", []string{"Download", "Stream", "StoreUpload"}, []string{"ObjectKey", "ReadOptions", "Download"}, "/storage/http/download.go"},

		{"typed-mfa-observer", "multifactor/security.go", "factors.", "WithObserver", []string{"WithObserver", "RetireIn", "Verifier"}, []string{"Observer", "Account", "error"}, "/auth/mfa/observer.go"},
		{"typed-mfa-retirement", "multifactor/security.go", "factors.", "RetireIn", []string{"RetireIn", "Disable"}, []string{"Reference", "Account", "database.Tx"}, "/auth/mfa/retirement.go"},
		{"typed-auth-signed-endpoint", "authenticating/composed_routes.go", "return foundryhttp.", "SignedAuthenticated", []string{"SignedAuthenticated", "SignedOptionalAuthentication", "Signed"}, []string{"URLSigner", "SignedAuthenticatedEndpoint", "AuthenticatedEndpoint", "User"}, "/http/signed_authenticated_endpoint.go"},
		{"typed-auth-resource-binding", "authenticating/composed_routes.go", "modelbinding.", "BindAuthenticated", []string{"BindAuthenticated", "ByKey"}, []string{"AuthenticatedTransport", "Resolver", "AuthenticatedEndpoint"}, "/http/modelbinding/authenticated_endpoint.go"},
		{"typed-auth-native-route", "authenticating/composed_routes.go", "foundryhttp.", "HandleAuthenticatedRaw", []string{"HandleAuthenticatedRaw", "HandleOptionalRaw", "HandleRaw"}, []string{"ResponseWriter", "User", "NoPath"}, "/http/authenticated_route.go"},
		{"typed-auth-permission", "authenticating/permissions.go", "ViewAccount.", "Authorize", []string{"Authorize", "Allows", "Registration"}, []string{"Guard", "User", "error"}, "/auth/permission.go"},
		{"typed-http-permissions", "authenticating/permissions.go", "http.", "Permissions", []string{"Permissions", "Scopes", "ActorMiddleware"}, []string{"Permission", "User", "RequirementOption"}, "/http/options.go"},
		{"typed-auth-attribution", "authenticating/attribution.go", "guard.", "Origin", []string{"Origin", "WithAttribution", "Require"}, []string{"context.Context", "attribution.Origin", "error"}, "/auth/attribution.go"},
		{"typed-recovery-revision", "recovering/hooks.go", "orm.", "WriteUnset", []string{"WriteUnset", "WriteSet", "WriteGet"}, []string{"Revision[", "Member", "Write[", "Assignment["}, "/database/orm/write_draft.go"},
		{"typed-recovery-request-body", "recovering/routes.go", "input.Body.", "Token", []string{"Token", "Password"}, []string{"Token", "Member"}, "/recovering/requests.go"},
		{"typed-recovery-requester", "recovering/link_requests.go", "requests.", "Request", []string{"Request", "Validate"}, []string{"Request", "identifier string", "error"}, "/auth/challenge/requests.go"},
		{"typed-recovery-request-assembly", "recovering/link_requests.go", "challenge.", "NewRequests", []string{"NewRequests", "ParseToken"}, []string{"Issuer", "RequestCallbacks", "Limiter"}, "/auth/challenge/requests.go"},
		{"typed-mfa-browser-completion", "multifactor/routes.go", "browser.", "CompleteMFA", []string{"CompleteMFA", "Login"}, []string{"SecondFactor", "IssueOptions", "Info", "Account"}, "/http/browser_sessions.go"},
		{"typed-mfa-confirmation-input", "multifactor/routes.go", "input.Body.", "EnrollmentID", []string{"EnrollmentID", "Code", "Credentials"}, []string{"EnrollmentID", "Account"}, "/multifactor/requests.go"},
		{"typed-mfa-session-completion", "multifactor/completion.go", "sessions.", "CompleteMFA", []string{"CompleteMFA", "Issue"}, []string{"SecondFactor", "IssueOptions", "Issued", "Account"}, "/auth/session/completion.go"},
		{"typed-mfa-token-completion", "multifactor/completion.go", "tokens.", "CompleteMFA", []string{"CompleteMFA", "Refresh"}, []string{"SecondFactor", "IssueOptions", "Issued", "Account"}, "/auth/token/completion.go"},
		{"typed-mfa-verifier", "multifactor/completion.go", "factors.", "Verifier", []string{"Verifier", "Confirm"}, []string{"Response", "SecondFactor", "Account"}, "/auth/mfa/completion.go"},
		{"typed-mfa-confirmation", "multifactor/account.go", "factors.", "Confirm", []string{"Enroll", "Confirm", "Disable", "RegenerateRecovery"}, []string{"PasswordResult", "EnrollmentID", "TOTPCode", "Account"}, "/auth/mfa/enrollment.go"},
		{"typed-mfa-recovery-management", "multifactor/account.go", "factors.", "RegenerateRecovery", []string{"RegenerateRecovery", "Reencrypt", "Prune"}, []string{"PasswordResult", "Response", "RecoveryCodes", "Account"}, "/auth/mfa/management.go"},
		{"typed-factor-encryption", "multifactor/primitives.go", "keys.", "Encrypt", []string{"Encrypt", "Decrypt", "Reencrypt"}, []string{"Context", "Ciphertext", "secret.String"}, "/encryption/keyring.go"},
		{"typed-password-model-recheck", "recovering/credentials.go", "provider.", "RecheckPassword", []string{"RecheckPassword", "CheckModel"}, []string{"Tx", "PasswordResult", "Member"}, "/auth/password_recheck.go"},
		{"typed-credential-revocation", "recovering/credentials.go", "revocations.", "Invalidate", []string{"Invalidate", "Validate"}, []string{"Context", "Tx", "Member"}, "/auth/revocation.go"},
		{"session-revocation-contribution", "recovering/credentials.go", "sessions.", "Revocation", []string{"Revocation", "RevokeAllIn"}, []string{"Revocation", "Member", "error"}, "/auth/session/revocation.go"},
		{"proof-preserving-scope-narrowing", "recovering/credentials.go", "proof.", "WithAccessScopes", []string{"WithAccessScopes", "HasIssuanceCheck"}, []string{"Proof", "Member", "AccessScopes"}, "/auth/proof_issuance.go"},
		{"typed-password-reset", "recovering/recovery.go", "reset.", "Complete", []string{"Issue", "Complete", "Revoke", "Prune"}, []string{"Member", "Token", "Plaintext"}, "/auth/passwordreset/reset.go"},
		{"typed-email-verification", "recovering/recovery.go", "verification.", "Complete", []string{"Issue", "Complete", "Revoke", "Prune"}, []string{"Member", "Token"}, "/auth/emailverification/verification.go"},
		{"password-lockout-binding", "passwords/lockout.go", "login.", "WithLockout", []string{"WithLockout", "Authenticate"}, []string{"Throttle", "string", "Account"}, "/auth/password_lockout.go"},
		{"typed-lockout-declaration", "passwords/lockout.go", "PasswordAttempts.", "Bind", []string{"Bind", "Policy", "Name"}, []string{"Store", "Throttle", "string"}, "/auth/lockout/declaration.go"},
		{"typed-lockout-reset", "passwords/lockout.go", "throttle.", "Reset", []string{"Reset", "Run", "Policy"}, []string{"Context", "string", "bool", "error"}, "/auth/lockout/throttle.go"},
		{"password-model-login", "passwords/login.go", "login.", "Authenticate", []string{"Authenticate", "Validate"}, []string{"Plaintext", "PasswordResult", "Account", "string"}, "/auth/password_login.go"},
		{"password-typed-check", "passwords/passwords.go", "hasher.", "Check", []string{"Check", "Hash", "NeedsRehash"}, []string{"Plaintext", "Hash", "bool", "error"}, "/auth/password/hasher.go"},
		{"token-refresh-input-secret", "authenticating/token_routes.go", "request.RefreshToken.", "Secret", []string{"Secret"}, []string{"secret.String"}, "/internal/authtransport/refresh_request.go"},
		{"token-model-owned-issue", "authenticating/tokens.go", "tokens.", "Issue", []string{"Issue", "Refresh", "RevokeID", "Guard"}, []string{"Proof", "User", "IssueOptions", "Issued"}, "/auth/token/tokens.go"},
		{"token-model-owned-refresh", "authenticating/tokens.go", "tokens.", "Refresh", []string{"Refresh", "List", "RevokeAll", "Touch"}, []string{"Context", "secret.String", "Issued", "User"}, "/auth/token/tokens.go"},
		{"auth-http-signing-out", "authenticating/guide_routes.go", "binding.", "AnyActorSigningOut", []string{"AnyActor", "AnyActorSigningOut", "Guard"}, []string{"AccessRule", "User"}, "/http/access_rule.go"},
		{"auth-http-any-of", "authenticating/any_of.go", "http.", "AnyOf", []string{"AnyOf", "AllOf", "Permissions"}, []string{"GuardAlternative", "AccessRule"}, "/http/guard_alternatives.go"},
		{"auth-http-all-of", "authenticating/any_of.go", "http.", "AllOf", []string{"AllOf", "Scopes", "Permissions"}, []string{"RequirementOption", "GuardAlternative"}, "/http/guard_alternatives.go"},
		{"auth-model-scope-check", "authenticating/access_scopes.go", "api.", "RequireScopes", []string{"RequireScopes", "Require", "Optional"}, []string{"User", "AccessScopes", "error"}, "/auth/access_scopes.go"},
		{"auth-http-scope-contract", "authenticating/access_scopes.go", "http.", "Scopes", []string{"Scopes", "Permissions", "ConfigureAuthenticated"}, []string{"User", "AccessScopes", "RequirementOption"}, "/http/options.go"},
		{"auth-immutable-scope-names", "authenticating/access_scopes.go", "grants.", "Names", []string{"Names", "Contains", "ContainsAll"}, []string{"AccessScopeName"}, "/auth/access_scopes.go"},
		{"browser-typed-login", "authenticating/browser.go", "web.", "Login", []string{"Login", "Rotate", "Logout", "Authentication"}, []string{"Proof", "User", "Info", "error"}, "/http/browser_sessions.go"},
		{"browser-typed-rotation", "authenticating/browser.go", "web.", "Rotate", []string{"Rotate", "Guard", "Middleware"}, []string{"Context", "User", "Info"}, "/http/browser_sessions.go"},
		{"session-typed-issue", "authenticating/sessions.go", "sessions.", "Issue", []string{"Issue", "List", "RevokeID", "Guard"}, []string{"Proof", "User", "Issued", "error"}, "/auth/session/sessions.go"},
		{"session-typed-revoke", "authenticating/sessions.go", "sessions.", "RevokeID", []string{"RevokeID", "RevokeAll", "Rotate"}, []string{"Reference", "User", "ID", "bool"}, "/auth/session/sessions.go"},
		{"session-stored-subject", "authenticating/sessions.go", "info.", "Subject", []string{"Subject", "ID", "ExpiresAt"}, []string{"Reference", "User"}, "/auth/session/info.go"},
		{"auth-current-model", "authenticating/accounts.go", "guard.", "Require", []string{"Require", "Optional", "Source"}, []string{"User", "Context", "error"}, "/auth/guard.go"},
		{"auth-typed-policy", "authenticating/accounts.go", "ReadOrder.", "Authorize", []string{"Authorize", "Allows", "Registration"}, []string{"User", "Order", "error"}, "/auth/policy.go"},
		{"auth-stored-reference", "authenticating/accounts.go", "provider.", "Parse", []string{"Parse", "ModelName", "Validate"}, []string{"Reference", "User", "Identity", "error"}, "/auth/provider.go"},
		{"auth-http-handler", "authenticating/accounts.go", "endpoint.", "Handle", []string{"Handle"}, []string{"User", "Context", "Input", "NoContent"}, "/http/authenticated_endpoint.go"},

		{"redis-raw-key-resolution", "rediscommands/commands.go", "keys.", "For", []string{"For", "Exists", "Expire", "DeleteMany"}, []string{"Group", "Key", "Context", "error"}, "/redis/raw/key.go"},
		{"redis-raw-command-result", "rediscommands/commands.go", "command.", "Run", []string{"Run", "Arg", "Key"}, []string{"string", "Store", "Context", "error"}, "/redis/raw/store.go"},
		{"redis-raw-pipeline-run", "rediscommands/commands.go", "pipeline.", "Run", []string{"Run"}, []string{"Store", "Context", "error"}, "/redis/raw/pipeline.go"},
		{"redis-raw-pipeline-result", "rediscommands/commands.go", "count.", "Value", []string{"Value"}, []string{"int64", "error"}, "/redis/raw/pipeline.go"},
		{"redis-raw-script-result", "rediscommands/commands.go", "script.", "Run", []string{"Run", "Arg", "Key"}, []string{"int64", "Store", "error"}, "/redis/raw/store.go"},
		{"redis-data-adapter-export", "rediscommands/commands.go", "profiles.", "AdapterKey", []string{"AdapterKey", "Get", "Set"}, []string{"Member", "Key", "Context", "error"}, "/redis/data/entry.go"},

		{"redis-data-hash-set", "redisdata/members.go", "profiles.", "Set", []string{"Set", "Get", "DeleteField", "Count", "Expire"}, []string{"Member", "ProfileField", "Profile", "bool", "error"}, "/redis/data/hash.go"},
		{"redis-data-hash-get", "redisdata/members.go", "profiles.", "Get", []string{"Set", "Get", "DeleteMany"}, []string{"Member", "ProfileField", "Profile", "bool", "error"}, "/redis/data/hash.go"},
		{"redis-data-set-add", "redisdata/members.go", "groups.", "Add", []string{"Add", "Remove", "Contains", "Members", "Count"}, []string{"Member", "Group", "bool", "error"}, "/redis/data/set.go"},
		{"redis-data-set-members", "redisdata/members.go", "groups.", "Members", []string{"Members", "Delete", "DeleteMany", "Expire"}, []string{"Member", "Group", "error"}, "/redis/data/set.go"},
		{"redis-data-entry-expiry", "redisdata/members.go", "groups.", "Expire", []string{"Exists", "Expire", "Count", "DeleteMany"}, []string{"Member", "TTL", "bool", "error"}, "/redis/data/entry.go"},

		{"cache-entry-exists", "caching/entries.go", "profiles.", "Exists", []string{"Exists", "Expire", "ForgetMany", "Get"}, []string{"Member", "bool", "Context", "error"}, "/cache/entry.go"},
		{"cache-entry-expiry", "caching/entries.go", "profiles.", "Expire", []string{"Exists", "Expire", "ForgetMany"}, []string{"Member", "TTL", "bool", "error"}, "/cache/entry.go"},
		{"cache-entry-batch", "caching/entries.go", "profiles.", "ForgetMany", []string{"Exists", "Expire", "ForgetMany"}, []string{"Member", "uint64", "error"}, "/cache/entry.go"},
		{"cache-namespace-invalidation", "caching/invalidate.go", "store.", "Invalidate", []string{"Invalidate", "InvalidateTags", "Namespace"}, []string{"Context", "error", "namespace"}, "/cache/invalidate.go"},
		{"typed-pubsub-publication", "messaging/members.go", "topic.", "Publish", []string{"Publish", "Subscribe", "Name", "Version"}, []string{"Member", "MemberChange", "uint64", "error"}, "/pubsub/topic.go"},
		{"typed-pubsub-receive", "messaging/members.go", "subscription.", "Receive", []string{"Receive", "Close", "Done", "Err"}, []string{"MemberChange", "Context", "error"}, "/pubsub/subscription.go"},
		{"typed-rate-limit-consumption", "limiting/members.go", "limiter.", "Take", []string{"Take", "Allow", "TakeWith", "Limit", "Name"}, []string{"Member", "uint32", "Decision", "error"}, "/ratelimit/limiter.go"},
		{"typed-rate-limit-binding", "limiting/members.go", "MemberRequests.", "Bind", []string{"Bind", "Validate", "Limit", "Name"}, []string{"Member", "Store", "Limiter", "error"}, "/ratelimit/declaration.go"},
		{"distributed-cache-construction", "caching/distributed.go", "cache.", "NewCoordinatedStore", []string{"NewStore", "NewCoordinatedStore", "Define"}, []string{"Manager", "Config", "CoordinationConfig", "Store", "error"}, "/cache/coordination.go"},
		{"typed-lease-scope", "coordination/members.go", "locks.", "With", []string{"With", "Acquire", "TryAcquire"}, []string{"Member", "Context", "Duration", "bool", "error"}, "/lease/acquire.go"},
		{"typed-lease-guard", "coordination/members.go", "locks.", "TryAcquire", []string{"With", "Acquire", "TryAcquire"}, []string{"Member", "Guard", "Duration", "bool", "error"}, "/lease/acquire.go"},
		{"typed-lease-binding", "coordination/members.go", "MemberRefresh.", "Bind", []string{"Bind", "Validate", "Name"}, []string{"Member", "Manager", "Leases"}, "/lease/declaration.go"},
		{"redis-connection-lifecycle", "caching/redis.go", "client.", "Ping", []string{"Start", "Close", "Ping", "Stats", "Done"}, []string{"Context", "error"}, "/redis/client.go"},
		{"typed-cache-tag-key", "caching/tags.go", "tags.", "For", []string{"For", "Invalidate"}, []string{"Member", "Tag"}, "/cache/tag.go"},
		{"typed-cache-tag-view", "caching/tags.go", "profiles.", "WithTags", []string{"WithTags", "Remember", "Get", "Put"}, []string{"Profile", "Member", "Tag", "error"}, "/cache/tag_view.go"},
		{"typed-cache-counter", "caching/counters.go", "counts.", "Increment", []string{"Get", "Put", "Add", "Forget", "Increment", "Decrement"}, []string{"Member", "int64", "Context", "TTL", "error"}, "/cache/counter.go"},
		{"typed-cache-counter-binding", "caching/counters.go", "ProfileViews.", "Bind", []string{"Bind", "Name", "Validate"}, []string{"Counter", "Member", "Store"}, "/cache/counter_declaration.go"},
		{"typed-cache-remember", "caching/profiles.go", "profiles.", "Remember", []string{"Get", "Remember", "Put"}, []string{"Profile", "Member", "Context", "TTL", "error"}, "/cache/remember.go"},
		{"typed-cache-read", "caching/profiles.go", "profiles.", "Get", []string{"Get", "Put", "Add", "Forget"}, []string{"Profile", "Member", "bool", "error"}, "/cache/cache.go"},
		{"typed-cache-binding", "caching/profiles.go", "ProfileEntries.", "Bind", []string{"Bind", "Validate", "Name"}, []string{"Profile", "Member", "Store"}, "/cache/declaration.go"},
		{"typed-http-compression", "httpcompression/compression.go", "foundryhttp.", "Compression", []string{"Compression", "DefaultCompressionConfig", "GzipCompression", "BrotliCompression"}, []string{"CompressionConfig", "Middleware"}, "/http/compression.go"},
		{"typed-http-compression-encoder", "httpcompression/compression.go", "encoder.", "Encoding", []string{"Encoding", "Validate"}, []string{"ContentEncoding"}, "/http/compression_config.go"},
		{"typed-etag-config", "httpetags/etags.go", "foundryhttp.", "DefaultETagConfig", []string{"DefaultETagConfig", "ETags"}, []string{"ETagConfig"}, "/http/etag_config.go"},
		{"typed-etag-middleware", "httpetags/etags.go", "foundryhttp.", "ETags", []string{"ETags", "ApplyMiddleware"}, []string{"ETagConfig", "Middleware"}, "/http/etag.go"},
		{"typed-asset-config", "httpassets/assets.go", "foundryhttp.", "DefaultAssetsConfig", []string{"DefaultAssetsConfig", "AssetsModule", "DirectoryAssets", "FilesystemAssets"}, []string{"AssetSource", "AssetsConfig"}, "/http/assets_config.go"},
		{"typed-asset-mount", "httpassets/assets.go", "mount.", "Register", []string{"Register", "URL", "WithMiddleware", "Validate"}, []string{"RouteRegistration"}, "/http/assets_route.go"},
		{"typed-spa-fallback", "httpassets/assets.go", "router.", "WithSPA", []string{"WithSPA", "Routes", "Endpoints"}, []string{"RouteID", "Assets", "SPAConfig", "Router"}, "/http/spa.go"},
		{"typed-stream-response", "httpstreams/streams.go", "foundryhttp.", "StreamResponse", []string{"StreamResponse", "StreamFrom"}, []string{"MediaType", "Response[", "Stream"}, "/http/stream_response.go"},
		{"typed-stream-value", "httpstreams/streams.go", "stream.", "WithName", []string{"WithName", "WithMediaType", "WithDisposition"}, []string{"string", "Stream"}, "/http/stream.go"},
		{"typed-stream-handler", "httpstreams/streams.go", "Export.", "Handle", []string{"Handle", "URL"}, []string{"UserPath", "Stream"}, "/http/endpoint.go"},
		{"typed-download-response", "httpdownloads/downloads.go", "foundryhttp.", "DownloadResponse", []string{"DownloadResponse", "LocalDownload", "DownloadFrom"}, []string{"MediaType", "Response[", "Download"}, "/http/download_response.go"},
		{"typed-download-value", "httpdownloads/downloads.go", "download.", "WithName", []string{"WithName", "WithMediaType", "WithDisposition", "WithEntityTag"}, []string{"string", "Download"}, "/http/download.go"},
		{"typed-download-handler", "httpdownloads/downloads.go", "Show.", "Handle", []string{"Handle", "URL"}, []string{"UserPath", "Download"}, "/http/endpoint.go"},

		{"typed-multipart-helper", "clientcontracts/contracts.go", "httpuploads.", "ProfileInputBody", []string{"ProfileInputBody", "ProfileInputDescriptor"}, []string{"Body[", "ProfileInput"}, "/httpuploads/profile_input_foundry.gen.go"},
		{"typed-multipart-validation-field", "httpuploads/forms.go", "validation.", "Rules", []string{"Rules", "WithLabel"}, []string{"Field", "Rule"}, "/validation/composition.go"},
		{"typed-upload-reader", "httpuploads/forms.go", "file.", "Open", []string{"Open", "Name", "Size", "ContentType", "Extension"}, []string{"Context", "ReadSeekCloser", "error"}, "/internal/upload/file.go"},
		{"typed-http-model-binding", "httpmodels/bindings.go", "modelbinding.", "ByKey", []string{"ByKey", "Define", "Bind"}, []string{"Resolver", "KeyQuery"}, "/http/modelbinding/key.go"},
		{"typed-http-model-binding-handler", "httpmodels/bindings.go", "bound.", "Handle", []string{"Handle"}, []string{"User", "UserResponse"}, "/http/modelbinding/endpoint.go"},
		{"typed-http-cursor", "httppagination/cursor.go", "pagination.", "DefineCursor", []string{"DefineCursor", "MapCursorPage", "CursorJSON"}, []string{"CursorEndpoint", "CursorConfig"}, "/http/pagination/cursor_endpoint.go"},
		{"typed-http-cursor-handler", "httppagination/cursor.go", "pagination.", "Handle", []string{"Handle", "URL", "HandleAuthenticated", "AuthenticatedURL"}, []string{"pageEndpoint", "Page", "Response", "RouteRegistration"}, "/http/pagination/endpoint.go"},
		{"typed-authenticated-pagination", "httppagination/authenticated.go", "return pagination.", "Authenticated", []string{"Authenticated", "DefineNumbered", "DefineCursor"}, []string{"GuardBinding", "authenticatedPageEndpoint"}, "/http/pagination/authenticated_endpoint.go"},
		{"typed-authenticated-pagination-handler", "httppagination/authenticated.go", "pagination.", "HandleAuthenticated", []string{"HandleAuthenticated", "AuthenticatedURL"}, []string{"authenticatedPageEndpoint", "context.Context", "A", "Page", "RouteRegistration"}, "/http/pagination/authenticated_endpoint.go"},
		{"typed-http-pagination", "httppagination/pagination.go", "pagination.", "DefineNumbered", []string{"DefineNumbered", "DefineSimple", "MapPage"}, []string{"Route", "Query", "JSON", "NumberedEndpoint"}, "/http/pagination/endpoint.go"},
		{"typed-http-pagination-handler", "httppagination/pagination.go", "pagination.", "Handle", []string{"Handle", "URL"}, []string{"pageEndpoint", "Page", "Response", "RouteRegistration"}, "/http/pagination/endpoint.go"},
		{"typed-query-default-composition", "httpquery/composition.go", "foundryhttp.", "DefaultQueryParam", []string{"DefaultQueryParam", "EmbedQuery", "MergeQueries"}, []string{"QueryCodec", "QueryParameter"}, "/http/query_default.go"},
		{"typed-http-error-declaration", "httpendpoints/errors.go", "foundryhttp.", "DefineError", []string{"DefineError", "DefineEndpoint"}, []string{"ErrorCode", "ErrorDeclaration"}, "/http/error_declaration.go"},
		{"typed-native-json-contract", "httpdto/stream.go", "StreamLabel{}.", "JSONContract", []string{"JSONContract", "MarshalJSONTo"}, []string{"JSON", "StreamLabel"}, "/httpdto/stream.go"},
		{"typed-url-source-identity", "httpquery/source_identity.go", "foundryhttp.", "URLType", []string{"URLType", "DescribeURL", "IntegerPath"}, []string{"TypeID", "PathCodec"}, "/http/url_type.go"},
		{"typed-json-key-factory", "httpdto/map_keys.go", "contract.", "DefineJSONKey", []string{"DefineJSONKey", "JSONMapType", "StringJSONKey"}, []string{"Scalar", "JSONKey"}, "/contract/json_key.go"},
		{"typed-json-key-description", "httpdto/map_keys.go", "WarehouseKeys.", "Description", []string{"Description", "Validate"}, []string{"JSONKeyInfo", "error"}, "/contract/json_key.go"},
		{"typed-custom-json-scalar", "httpquery/json_contract.go", "contract.", "ScalarJSON", []string{"ScalarJSON", "DefineJSONValue", "JSONType"}, []string{"Scalar", "JSON"}, "/contract/json_scalar.go"},
		{"typed-custom-json-method", "httpdto/custom_code.go", "httpquery.TrackingCode(\"\").", "JSONContract", []string{"JSONContract", "MarshalText"}, []string{"JSON", "TrackingCode"}, "/httpquery/json_contract.go"},
		{"typed-url-scalar", "httpquery/scalar_metadata.go", "foundryhttp.", "DescribeURL", []string{"DescribeURL", "EnumQuery", "ModelIDQuery"}, []string{"PathCodec", "Scalar"}, "/http/url_scalar.go"},
		{"typed-scalar-description", "httpquery/scalar_metadata.go", "TrackingScalar.", "Description", []string{"Description", "Validate"}, []string{"Type", "error"}, "/contract/scalar_descriptor.go"},
		{"typed-http-signed-endpoint", "httpsigned/links.go", "links.Preview.", "URL", []string{"URL", "Handle"}, []string{"Origin", "UserPath", "SearchInput", "time.Time"}, "/http/signed_endpoint.go"},
		{"typed-http-signed-route", "httpsigned/links.go", "foundryhttp.", "SignedRouteURL", []string{"SignedRouteURL", "HandleSignedRaw", "ValidateSignedRoute"}, []string{"Origin", "AssetPath", "time.Time"}, "/http/signed_route.go"},
		{"typed-http-cookie", "httpcookies/cookies.go", "SelectedUser.", "Signed", []string{"Signed", "Read", "Set", "Clear"}, []string{"CookieSigner", "SignedCookie["}, "/http/signed_cookie.go"},
		{"typed-http-signed-cookie", "httpcookies/cookies.go", "selected.", "Read", []string{"Read", "Set", "Clear"}, []string{"Optional[", "Request", "error"}, "/http/signed_cookie.go"},
		{"typed-http-public-url", "httpsecurity/public_urls_test.go", "foundryhttp.", "PublicURL", []string{"PublicURL", "PublicOrigin", "AbsoluteURL"}, []string{"context.Context", "string", "error"}, "/http/public_url.go"},
		{"typed-http-proxy-origin", "httpsecurity/public_urls.go", "foundryhttp.", "XForwardedOriginHeaders", []string{"XForwardedOriginHeaders", "ForwardedOriginHeader", "ProxySchemeHeader"}, []string{"ProxyOriginHeader"}, "/http/proxy_origin.go"},
		{"typed-http-csp", "httpsecurity/csp.go", "foundryhttp.", "ContentSecurityPolicy", []string{"ContentSecurityPolicy", "CSPNonceSource", "CSPPolicy"}, []string{"CSPConfig", "Middleware"}, "/http/csp.go"},
		{"typed-http-csp-nonce", "httpsecurity/csp.go", "nonce.", "String", []string{"String"}, []string{"CSPNonce", "string"}, "/http/csp.go"},
		{"generated-validation-field", "httpvalidation/validation.go", "dto.UpdateUserValidationFields().", "Email", []string{"Email", "Nickname", "State"}, []string{"Field[", "UpdateUser", "Optional[string]"}, "/httpdto/update_user_foundry.gen.go"},
		{"typed-validation-rule-binding", "httpvalidation/validation.go", "validation.", "Rules", []string{"Rules", "ValidateField", "WithLabel"}, []string{"Field", "Rule"}, "/validation/composition.go"},
		{"typed-http-validation", "httpvalidation/validation.go", "foundryhttp.", "ValidateBody", []string{"ValidateBody", "ValidateQuery", "ValidateInput"}, []string{"Rule[", "UpdateUser"}, "/http/endpoint_validation.go"},
		{"typed-validation-membership", "validationrules/rules.go", "validation.", "OneOf", []string{"OneOf"}, []string{"Scalar", "Rule["}, "/validation/membership.go"},
		{"conditional-validation-field", "validationrules/rules.go", "validation.", "Rules", []string{"Rules", "Check", "DescribeRule"}, []string{"Field", "Rule"}, "/validation/composition.go"},
		{"typed-validation-prefix", "validationrules/preferences.go", "validation.", "StartsWith", []string{"StartsWith"}, []string{"~string", "Rule["}, "/validation/text_format.go"},
		{"typed-temporal-comparison", "validationrules/window.go", "validation.", "BeforeField", []string{"BeforeField"}, []string{"Temporal", "Field[", "Rule["}, "/validation/temporal.go"},
		{"typed-required-presence", "validationrules/presence.go", "validation.", "Required", []string{"Required"}, []string{"Optional[", "Rule["}, "/validation/required.go"},
		{"typed-required-nullable", "validationrules/presence.go", "validation.", "RequiredNullable", []string{"RequiredNullable"}, []string{"Optional[", "Nullable[", "Rule["}, "/validation/required.go"},
		{"validation-parallel", "validationrules/expanded.go", "validation.", "Parallel", []string{"Parallel", "ParallelLimit", "PasswordValue", "ContainsItems"}, []string{"Rule[", "rules"}, "/validation/parallel.go"},
		{"validation-batch-model", "modelvalidation/rules.go", "databasevalidation.", "ExistsAll", []string{"ExistsAll", "Unique", "Exists"}, []string{"Query[", "ColumnHandle[", "Rule["}, "/validation/database/lookup.go"},
		{"validation-password-value", "validationrules/expanded.go", "validation.", "PasswordValue", []string{"PasswordValue", "DefaultPasswordOptions"}, []string{"PasswordOptions", "Rule["}, "/validation/password.go"},
		{"typed-database-validation", "modelvalidation/rules.go", "databasevalidation.", "Unique", []string{"Unique", "Exists"}, []string{"Query[", "ColumnHandle[", "Rule["}, "/validation/database/lookup.go"},
		{"typed-http-middleware", "httpmiddleware/router.go", "foundryhttp.", "DefineMiddleware", []string{"DefineMiddleware", "ApplyMiddleware"}, []string{"MiddlewareID", "Handler", "Middleware"}, "/http/middleware.go"},
		{"typed-http-cors", "httpcors/router.go", "foundryhttp.", "CORS", []string{"CORS", "CORSConfig"}, []string{"CORSConfig", "Middleware"}, "/http/cors.go"},
		{"typed-http-proxy", "httpproxy/router.go", "foundryhttp.", "TrustedProxy", []string{"TrustedProxy", "TrustedProxyConfig"}, []string{"TrustedProxyConfig", "Middleware"}, "/http/trusted_proxy.go"},
		{"typed-http-proxy-header", "httpproxy/router.go", "foundryhttp.", "XForwardedForHeader", []string{"XForwardedForHeader", "ForwardedHeader", "ClientIPHeader"}, []string{"ProxyHeader"}, "/http/proxy_config.go"},
		{"typed-http-security", "httpsecurity/router.go", "foundryhttp.", "SecurityHeaders", []string{"SecurityHeaders", "DefaultSecurityHeadersConfig"}, []string{"SecurityHeadersConfig", "Middleware"}, "/http/security_headers.go"},
		{"typed-http-security-policy", "httpsecurity/router.go", "config.", "Frame", []string{"Frame", "Referrer", "HSTS"}, []string{"FramePolicy"}, "/http/security_headers_config.go"},
		{"typed-http-endpoint-handler", "httpendpoints/endpoints.go", "Update.", "Handle", []string{"Handle", "URL"}, []string{"UserPath", "NearbyInput", "UpdateUser", "UserResponse"}, "/http/endpoint.go"},
		{"typed-http-endpoint-input", "httpendpoints/endpoints_test.go", "in.", "Path", []string{"Path", "Query", "Body"}, []string{"UserPath"}, "/http/endpoint.go"},
		{"typed-http-endpoint-url", "httpendpoints/endpoints_test.go", "httpendpoints.Update.", "URL", []string{"URL", "Handle"}, []string{"UserPath", "NearbyInput", "string", "error"}, "/http/endpoint.go"},
		{"generated-http-float-descriptor", "httpquery/floats_test.go", "httpquery.", "NearbyInputDescriptor", []string{"NearbyInputDescriptor", "PositionPathDescriptor"}, []string{"Query[", "NearbyInput"}, "/httpquery/nearby_input_foundry.gen.go"},
		{"generated-http-float-field", "httpquery/floats_test.go", "input.", "Latitude", []string{"Latitude", "Maximum", "Distances"}, []string{"httpquery.Latitude"}, "/httpquery/floats.go"},
		{"generated-http-float-path", "httpquery/floats_test.go", "foundryhttp.", "PathURL", []string{"PathURL", "PathPattern", "PathParameters"}, []string{"PositionPath", "string", "error"}, "/http/path.go"},
		{"generated-http-query-descriptor", "httpquery/query_test.go", "httpquery.", "SearchInputDescriptor", []string{"SearchInputDescriptor", "Parameters"}, []string{"Query[", "SearchInput"}, "/httpquery/search_input_foundry.gen.go"},
		{"generated-http-header-descriptor", "httpquery/request_headers_test.go", "httpquery.", "RequestParametersDescriptor", []string{"RequestParametersDescriptor", "RequestHeadersEndpoint"}, []string{"Query[", "RequestParameters", "request headers"}, "/httpquery/request_parameters_foundry.gen.go"},
		{"generated-http-header-inspection", "httpquery/request_headers_test.go", "foundryhttp.", "RequestHeaderParameters", []string{"RequestHeaderParameters", "QueryParameters"}, []string{"RequestParameters", "QueryParameterInfo", "error"}, "/http/request_headers.go"},
		{"generated-http-query-decode", "httpquery/query_test.go", "foundryhttp.", "DecodeQuery", []string{"DecodeQuery", "EncodeQuery", "QueryParameters", "ValidateQueryDescriptor"}, []string{"SearchInput", "QueryLimits", "error"}, "/http/query.go"},
		{"generated-http-query-enum-slice", "httpquery/query_test.go", "input.", "Statuses", []string{"User", "Search", "Statuses"}, []string{"[]models.Status"}, "/httpquery/query.go"},
		{"generated-http-path-descriptor", "httpkernel/generated_routes_test.go", "httpkernel.", "UserPathDescriptor", []string{"UserPathDescriptor", "UserFeedPathDescriptor", "AssetPathDescriptor"}, []string{"Path[", "UserPath"}, "/httpkernel/user_path_foundry.gen.go"},
		{"generated-http-dto-encode", "httpdto/encoding_test.go", "rows.", "Encode", []string{"Encode", "Decode", "Description"}, []string{"[]", "UserResponse", "JSONLimits", "error"}, "/contract/json_encoding.go"},
		{"generated-http-dto-slice", "httpdto/encoding_test.go", "contract.", "Slice", []string{"Slice", "Nullable"}, []string{"JSON[", "[]T"}, "/contract/json_composition.go"},
		{"generated-http-dto-nullable", "httpdto/encoding_test.go", "optional.", "Decode", []string{"Decode", "Encode", "Description"}, []string{"Nullable[", "UserResponse", "error"}, "/contract/json.go"},
		{"generated-http-body-helper", "httpendpoints/endpoints.go", "httpdto.", "UpdateUserBody", []string{"UpdateUserBody"}, []string{"Body[", "UpdateUser"}, "/httpdto/update_user_foundry.gen.go"},
		{"generated-http-response-helper", "httpendpoints/endpoints.go", "httpdto.", "UserResponseResponse", []string{"UserResponseResponse"}, []string{"Response[", "UserResponse"}, "/httpdto/user_response_foundry.gen.go"},
		{"generated-http-dto-descriptor", "httpdto/dto_test.go", "httpdto.", "UserResponseJSON", []string{"UpdateUserJSON", "UserResponseJSON", "OrderResponseJSON"}, []string{"JSON[", "UserResponse"}, "/httpdto/user_response_foundry.gen.go"},
		{"generated-http-dto-decode", "httpdto/dto_test.go", "declaration.", "Decode", []string{"Decode", "Validate", "Description"}, []string{"UpdateUser", "JSONLimits", "error"}, "/contract/json.go"},
		{"generated-http-dto-id", "httpdto/dto_test.go", "response.", "ID", []string{"ID", "Email", "State"}, []string{"ID[", "User"}, "/httpdto/dto.go"},
		{"generated-http-dto-patch", "httpdto/dto_test.go", "input.", "State", []string{"Email", "Nickname", "State"}, []string{"Optional[", "Status"}, "/httpdto/dto.go"},
		{"generated-http-path-url", "httpkernel/generated_routes_test.go", "foundryhttp.", "PathURL", []string{"PathURL", "PathPattern", "PathParameters"}, []string{"UserPath", "string", "error"}, "/http/path.go"},
		{"generated-http-path-id", "httpkernel/generated_routes_test.go", "input.", "User", []string{"User"}, []string{"ID[", "User"}, "/httpkernel/path_declarations.go"},
		{"orm-model-query", "model_query_postgres_test.go", "orm.", "First", []string{"All", "First", "Count", "Each", "Paginate"}, []string{"Query[", "Optional["}, "/database/orm/query.go"},
		{"orm-load-custom-limits", "model_through_postgres_test.go", "duplicates, err := orm.", "LoadFrom", []string{"LoadFrom", "LoadMissingFrom", "WithRelationLimits"}, []string{"Query[", "User", "[]models.User", "Executor"}, "/database/orm/relation_tree.go"},
		{"orm-load-missing-custom-limits", "model_through_postgres_test.go", "if _, err := orm.", "LoadMissingFrom", []string{"LoadFrom", "LoadMissingFrom", "WithRelationLimits"}, []string{"Query[", "User", "[]models.User", "Executor"}, "/database/orm/relation_tree.go"},
		{"orm-relation-set", "model_relations_postgres_test.go", "models.UserLinks.", "Introducer", []string{"Introducer", "Referrals", "Orders", "SingleOrder"}, []string{"Introducer", "BelongsTo[", "User"}, "/models/orm_relations.go"},
		{"orm-pivot-relation", "model_through_postgres_test.go", "models.UserLinks.", "Groups", []string{"Groups", "Friends"}, []string{"Groups", "ThroughRelation[", "User", "Group", "Membership"}, "/models/orm_relations.go"},
		{"orm-extension-owner", "articles/cleanup_postgres_test.go", "articles.", "ArticleOwner", []string{"ArticleOwner", "ArticleSlots", "ORMExtensionDeclaration", "Tables"}, []string{"ArticleOwner", "Owner[", "Article"}, "/articles/tables.go"},
		{"orm-extension-binding", "articles/cleanup_postgres_test.go", "articles.ArticleSlots.", "From", []string{"From", "Title", "Summary", "Logo", "Galleries", "SEO"}, []string{"From", "Runtime", "ArticleSlotHandles"}, "/articles/tables.go"},
		{"orm-extension-slot", "articles/cleanup_postgres_test.go", "x.", "Title", []string{"Title", "Summary", "Logo", "Galleries", "SEO", "From"}, []string{"Title", "TextHandle[", "Article"}, "/articles/tables.go"},
		{"extension-slot-read", "articles/loading_postgres_test.go", "full.Title.", "Resolve", []string{"Resolve", "ResolveRequest", "Exact", "Values", "IsLoaded"}, []string{"Resolve", "Optional[", "Resolved"}, "/translations/slot.go"},
		{"extension-slot-link", "articles/loading_postgres_test.go", "s.x.Logo.", "PublicURL", []string{"PublicURL", "URL", "TemporaryURL", "VariantURL", "From"}, []string{"PublicURL", "Optional[", "string"}, "/attachments/handle_one.go"},
		{"extension-slot-write", "articles/writes_postgres_test.go", "x.Title.", "SaveIn", []string{"Save", "SaveIn", "Sync", "SyncIn", "ForgetIn", "ClearIn", "Rule"}, []string{"SaveIn", "Tx", "LocaleID"}, "/translations/handle.go"},
		{"extension-file-accepts", "articles/writes_postgres_test.go", "x.Logo.", "Accepts", []string{"Accepts", "ReplaceFile", "Replace", "Detach", "Clear", "PublicURL"}, []string{"Accepts", "FileSource", "bool"}, "/attachments/handle_one.go"},
		{"extension-file-prepare", "articles/writes_postgres_test.go", "x.Logo.", "PrepareFile", []string{"PrepareFile", "Prepare", "ReplaceIn", "ReplaceFile", "Discard"}, []string{"PrepareFile", "FileSource", "Prepared["}, "/attachments/handle_one.go"},
		{"extension-files-in-transaction", "articles/writes_postgres_test.go", "x.Galleries.", "AddIn", []string{"AddIn", "AddFile", "Add", "PrepareFile", "Reorder"}, []string{"AddIn", "Tx", "Prepared["}, "/attachments/handle_many.go"},
		{"extension-owner-active-subjects", "articles/owner_postgres_test.go", "owner.", "ActiveSubjects", []string{"ActiveSubjects", "SubjectKey", "Subject", "Lock"}, []string{"ActiveSubjects", "map[string]bool", "[]string"}, "/extensions/owner.go"},
		{"extension-identity-cleanup", "articles/cleanup_postgres_test.go", "metadata.", "CleanupIdentity", []string{"CleanupIdentity", "Cleanup", "InspectOrphans", "PruneOrphans"}, []string{"CleanupIdentity", "OwnerName", "Identity"}, "/metadata/records.go"},
		{"extension-cleanup-job", "articles/durable_cleanup_postgres_test.go", "slots.", "DefineCleanupJob", []string{"DefineCleanupJob", "NewCleanup", "Declare", "ObserverName"}, []string{"DefineCleanupJob", "Name", "Policy", "CleanupJob"}, "/extensions/slots/cleanup_job.go"},
		{"extension-cleanup-queue", "articles/durable_cleanup_postgres_test.go", "runtime.", "CleanupQueue", []string{"CleanupQueue", "Store", "Metadata", "Translations", "Attachments"}, []string{"field CleanupQueue", "*slots.CleanupQueue"}, "/extensions/slots/slots.go"},
		{"orm-aggregate-set", "model_aggregates_postgres_test.go", "models.UserValues.", "OrderCount", []string{"OrderCount", "OrderTotal", "GroupPriority", "MeasurementAverage"}, []string{"OrderCount", "AggregateRelation[", "User", "int64"}, "/models/orm_relations.go"},
		{"generated-projection", "projectionqueries/projections_postgres_test.go", "rows.", "Select", []string{"Select", "Map", "MapSelected"}, []string{"SelectionSource[", "Schema[", "Query["}, "/database/orm/rows/projection.go"},
		{"typed-aggregate-condition", "projectionqueries/projections_postgres_test.go", "expr.", "GtValue", []string{"GtValue", "EqValue", "IsNullValue", "IsNotNullValue", "DescValue"}, []string{"OrderedValueOperand[", "S, V", "HavingPredicate["}, "/database/orm/expr/selected_functions.go"},
		{"joined-model-fields", "joinqueries/joins_postgres_test.go", "expr.", "At", []string{"At", "AtNullable", "AtNullableValue"}, []string{"Scope[", "ColumnHandle[", "Expression["}, "/database/orm/expr/expression.go"},
		{"outer-joined-model-fields", "joinqueries/joins_postgres_test.go", "expr.", "AtNullable", []string{"At", "AtNullable", "AtNullableValue"}, []string{"NullableScope[", "Nullable["}, "/database/orm/expr/nullable_scope.go"},
		{"inferred-projection-builder", "joinqueries/joins_postgres_test.go", "rows.", "MapSelected", []string{"MapSelected", "Map", "Select"}, []string{"Field[", "Selected[", "Mapping["}, "/database/orm/rows/projection.go"},
		{"derived-report-fields", "advancedqueries/subqueries_postgres_test.go", "rowset.", "At", []string{"At", "AtNullable", "AtNullableValue"}, []string{"Scope[", "Field[", "RowExpression["}, "/database/orm/rows/scoped_field.go"},
		{"outer-derived-report-fields", "advancedqueries/subqueries_postgres_test.go", "rowset.", "AtNullable", []string{"At", "AtNullable", "AtNullableValue"}, []string{"NullableScope[", "Nullable[", "RowExpression["}, "/database/orm/rows/scoped_field.go"},
		{"typed-membership-query", "advancedqueries/subqueries_postgres_test.go", "rowset.", "InQuery", []string{"InQuery", "InNullableQuery", "ExistsQuery"}, []string{"RowValue[", "Scalar[", "Predicate["}, "/database/orm/rows/subquery.go"},
		{"correlated-model-fields", "correlations/correlations_postgres_test.go", "expr.", "At", []string{"At", "AtNullable", "AtNullableValue"}, []string{"Expression[", "Scope[", "Correlation[", "Order"}, "/database/orm/expr/expression.go"},
		{"correlated-value-boundary", "correlations/correlations_postgres_test.go", "ids.", "Exists", []string{"Where", "OrderBy", "Limit", "Offset", "Exists"}, []string{"Predicate[", "User"}, "/database/orm/rows/correlated_scalar.go"},
		{"typed-column-range", "correlations/correlations_postgres_test.go", "expr.", "Greater", []string{"Greater", "GreaterOrEqual", "Less", "Equal"}, []string{"RowValue[", "Correlation[", "int64"}, "/database/orm/expr/comparison.go"},
		{"generated-relationship-filter", "relationshipfilters/filters_postgres_test.go", "models.Users.Query().", "Where", []string{"Where", "With", "OrderBy", "Limit"}, []string{"Predicate[", "User", "Query["}, "/database/orm/query.go"},
		{"relationship-existence-predicate", "relationshipfilters/filters_postgres_test.go", "orm.", "Has", []string{"Has", "Not"}, []string{"ExistenceRelation[", "Predicate[", "User"}, "/database/orm/relation_predicate.go"},
		{"relationship-filter-model-slice", "relationshipfilters/filters_postgres_test.go", "orm.", "All", []string{"All", "First", "Require"}, []string{"Query[", "[]", "error"}, "/database/orm/query.go"},
		{"typed-cte-materialization", "ctes/guide_ctes.go", "rows.CTE(\"eligible_users\", rows.ModelRecord(models.Users.Query().Where(orm.Gte(u.Age, 21)))).", "Materialized", []string{"Materialized", "NotMaterialized"}, []string{"CommonTable[", "User", "Materialized"}, "/database/orm/rows/cte.go"},
		{"typed-cte-fields", "ctes/ctes_postgres_test.go", "expr.At(df, models.Users.", "Status", []string{"ID", "Email", "Status", "Nickname"}, []string{"Enum[", "User", "Status"}, "/models/models_foundry.gen.go"},
		{"typed-model-union", "setqueries/sets_postgres_test.go", ".Materialized()\n\tcombined := rowset.", "Union", []string{"Union", "UnionAll", "Intersect", "Except"}, []string{"RecordSource[", "SetQuery["}, "/database/orm/rows/set_operations.go"},
		{"combined-record-fields", "setqueries/editor_examples_test.go", "reports.BuyerTotalRows.", "Total", []string{"BuyerID", "Total", "Orders", "Average"}, []string{"Field[", "BuyerTotals", "Nullable[", "Decimal"}, "/reports/rows.go"},
		{"combined-value-expression", "setqueries/sets_postgres_test.go", "combined.", "Value", []string{"Value", "Limit", "Where", "OrderBy"}, []string{"RowExpression[", "Set[", "int"}, "/database/orm/rows/value_set.go"},
		{"joined-complete-model-slice", "recordqueries/records_postgres_test.go", "rowset.ReadRecord(builder).", "All", []string{"All", "First", "RequireFirst", "Count"}, []string{"All", "[]", "User", "error"}, "/database/orm/rows/result_read.go"},
		{"recursive-cte-construction", "recursivequeries/recursive_postgres_test.go", "rowset.", "RecursiveCTE", []string{"RecursiveCTE", "RecursiveAllCTE", "SelectRecord"}, []string{"RecursiveSelf[", "RecordSource[", "CommonTable["}, "/database/orm/rows/recursive_cte.go"},
		{"recursive-working-fields", "recursivequeries/guide_recursive.go", "expr.At(p, models.Users.", "ID", []string{"ID", "Email", "IntroducerID"}, []string{"Primary[", "ID[", "User"}, "/models/models_foundry.gen.go"},
		{"distinct-model-selection", "distinctqueries/distinct_postgres_test.go", "rows.", "DistinctOn", []string{"Distinct", "DistinctOn", "DistinctRecord"}, []string{"GroupKey[", "Query[", "User"}, "/database/orm/rows/clauses.go"},
		{"window-scope-builder", "windowqueries/guide_ranking.go", "expr.WindowFor(rows.ModelScope(base)).", "PartitionBy", []string{"PartitionBy", "OrderBy", "RowsBetween", "GroupsBetween", "RangeBetween"}, []string{"GroupKey[", "Window["}, "/database/orm/expr/window.go"},
		{"typed-window-rank", "windowqueries/windows_postgres_test.go", "expr.", "RowNumber", []string{"RowNumber", "Rank", "DenseRank", "Lag", "Lead"}, []string{"Window[", "Selected[", "int64"}, "/database/orm/expr/window_function.go"},
		{"typed-simple-model-page", "pagequeries/pages_postgres_test.go", "orm.", "SimplePaginate", []string{"SimplePaginate", "Paginate", "All"}, []string{"SimplePage[", "User", "error"}, "/database/orm/pagination.go"},
		{"typed-projection-page", "pagequeries/pages_postgres_test.go", "rows.Read(q).", "Paginate", []string{"SimplePaginate", "Paginate", "All"}, []string{"PageResult[", "UserSummary", "error"}, "/database/orm/rows/result_read.go"},
		{"typed-result-cursor-page", "cursorqueries/cursors_postgres_test.go", "ordered.", "Paginate", []string{"Paginate", "UniqueBy", "Where", "OrderBy", "Scope"}, []string{"CursorRequest[", "UserSummary", "CursorPage["}, "/database/orm/rows/result_cursor.go"},
		{"typed-aggregate-filter", "filterqueries/filters_postgres_test.go", "expr.", "Filter", []string{"Filter", "GtValue", "IsNullValue", "AsSelected"}, []string{"FilterableAggregate[", "Predicate[", " A"}, "/database/orm/expr/selected_functions.go"},
		{"typed-row-expression", "expressionqueries/expressions_postgres_test.go", "expr.", "Eq", []string{"Eq", "Ne", "In", "Asc"}, []string{"RowValue[", "Predicate["}, "/database/orm/expr/expression.go"},
		{"typed-parameter", "expressionqueries/expressions_postgres_test.go", "expr.", "Param", []string{"Param", "Value", "CountField", "Sum"}, []string{"ColumnHandle[", "RowExpression["}, "/database/orm/expr/value.go"},
		{"typed-case-branches", "expressionqueries/guide_expressions.go", "choice.", "When", []string{"When", "Else", "ElseNull"}, []string{"Predicate[", "RowValue[", "Case[", "User", "string"}, "/database/orm/expr/conditional.go"},
		{"computed-group-key", "keyqueries/keys_test.go", "expr.", "Group", []string{"Group", "Row", "Value"}, []string{"RowValue[", "GroupKey["}, "/database/orm/expr/keys.go"},
		{"numeric-range-distance", "framequeries/ranges_postgres_test.go", "r.", "Preceding", []string{"Preceding", "Following", "Between", "CurrentRow"}, []string{"RangeBoundary[", "Sample", "int"}, "/database/orm/expr/window_range.go"},
		{"arithmetic-row-comparison", "scalarqueries/guide_calculations.go", "expr.", "Gte", []string{"Gte", "Lt", "NullableGt"}, []string{"OrderedRowValue[", "Predicate["}, "/database/orm/expr/row.go"},
		{"text-row-comparison", "scalarqueries/scalars_postgres_test.go", "expr.", "TextContains", []string{"TextContains", "TextLike", "NullableTextContains"}, []string{"TextRowExpression[", "Predicate["}, "/database/orm/expr/text_row.go"},
		{"text-collation", "scalarqueries/collation_test.go", "expr.", "Collate", []string{"Collate", "CollateValue", "CollateNullable", "CollateNullableValue", "ICUCollation"}, []string{"Collation", "TextRowExpression["}, "/database/orm/expr/collation.go"},
		{"nullable-arithmetic-comparison", "scalarqueries/scalars_postgres_test.go", "expr.", "NullableGt", []string{"NullableGt", "NullableLt", "IsNull"}, []string{"OrderedRowValue[", "Nullable[", "Predicate["}, "/database/orm/expr/row.go"},
		{"selected-arithmetic-comparison", "scalarqueries/scalars_postgres_test.go", "expr.", "GtValue", []string{"GtValue", "EqValue", "InValue"}, []string{"OrderedValueOperand[", "S, V", "HavingPredicate["}, "/database/orm/expr/selected_functions.go"},
		{"computed-model-order", "scalarqueries/scalars_postgres_test.go", "expr.", "Desc", []string{"Desc", "Asc", "Group"}, []string{"RowValue[", "Order["}, "/database/orm/expr/expression.go"},
		{"binary-row-comparison", "comparisonqueries/predicates_postgres_test.go", "expr.", "Equal", []string{"Equal", "NotEqual", "Greater", "Like"}, []string{"RowValue[", "Predicate["}, "/database/orm/expr/comparison.go"},
		{"computed-join-condition", "comparisonqueries/joins_postgres_test.go", "adjacent.", "WhereRight", []string{"WhereLeft", "WhereRight", "Not"}, []string{"JoinOn[", "Predicate[", "OlderAlias", "User"}, "/database/orm/rows/join_condition.go"},
		{"cartesian-model-slice", "comparisonqueries/joins_postgres_test.go", "rowset.ReadRecord(records.OrderBy(expr.Asc(expr.At(l, models.Users.Age)))).", "All", []string{"All", "First", "RequireFirst", "Count"}, []string{"[]", "User", "error"}, "/database/orm/rows/result_read.go"},
		{"scalar-row-boundary", "comparisonqueries/subqueries_postgres_test.go", "rows.", "ScalarRowQuery", []string{"ScalarRowQuery", "ScalarNullableRowQuery", "CorrelatedScalarRowQuery"}, []string{"RowExpression[", "Nullable["}, "/database/orm/rows/subquery.go"},
		{"json-field-operators", "jsonqueries/query_postgres_test.go", "expr.", "JSONContains", []string{"JSONContains", "JSONContainedBy", "JSONType", "JSONLength"}, []string{"RowValue[", "JSON[", "RowExpression[", "bool"}, "/database/orm/expr/json_expression.go"},
		{"json-nullable-kind", "jsonqueries/snapshot_postgres_test.go", "expr.", "JSONTypeNullable", []string{"JSONTypeNullable", "JSONContainsNullable", "JSONLengthNullable"}, []string{"RowExpression[", "Nullable[", "JSONKind"}, "/database/orm/expr/json_expression.go"},
		{"json-selected-input", "jsonqueries/query_postgres_test.go", "expr.", "JSONContainsValue", []string{"JSONContainsValue", "JSONContainsNullableValue", "JSONTypeValue"}, []string{"Selected[", "bool"}, "/database/orm/expr/json_expression.go"},
		{"json-generated-properties", "jsonqueries/path_postgres_test.go", "expr.", "JSONProperty", []string{"JSONProperty", "JSONOptional", "JSONMapKey"}, []string{"JSONPath[", "JSONField["}, "/database/orm/expr/json_path.go"},
		{"json-typed-map-path", "jsonqueries/path_postgres_test.go", "expr.", "JSONMapKey", []string{"JSONMapKey", "JSONProperty", "JSONIndex"}, []string{"map[K]V", "key K", "JSONPath["}, "/database/orm/expr/json_path.go"},
		{"json-path-text-filter", "jsonqueries/path_postgres_test.go", "expr.", "NullableTextLike", []string{"NullableTextLike", "NullableTextContains"}, []string{"NullableTextRowExpression[", "Predicate["}, "/database/orm/expr/text_row.go"},
		{"interval-field-summary", "intervalqueries/calculation_postgres_test.go", "expr.", "SumInterval", []string{"SumInterval", "AvgInterval", "Min", "Max", "CountField"}, []string{"NullableOrderedAggregate[", "Interval"}, "/database/orm/expr/aggregate_fields.go"},
		{"interval-dynamic-shift", "intervalqueries/orm.go", "expr.", "ShiftInstant", []string{"ShiftInstant", "ShiftLocal", "ShiftDate"}, []string{"RowValue[", "Interval", "TimeZone"}, "/database/orm/expr/interval_expression.go"},
		{"interval-selected-input", "intervalqueries/calculation_postgres_test.go", "expr.", "IntervalMonthsNullableValue", []string{"IntervalMonthsNullableValue", "IntervalDaysNullableValue", "IntervalElapsedNullableValue"}, []string{"Selected[", "Nullable[", "int32"}, "/database/orm/expr/interval_expression.go"},
		{"temporal-instant-zone", "temporalqueries/calendar_postgres_test.go", "expr.", "TruncateInstant", []string{"TruncateInstant", "LocalAt", "ResolveLocal"}, []string{"RowValue[", "TimestampUnit", "TimeZone"}, "/database/orm/expr/temporal_expression.go"},
		{"temporal-date-extraction", "temporalqueries/extract_postgres_test.go", "expr.", "Year", []string{"Year", "Month", "ISOWeek"}, []string{"RowValue[", "OrderedRowExpression[", "int64"}, "/database/orm/expr/temporal_extract.go"},
		{"temporal-selected-value", "temporalqueries/composition_postgres_test.go", "expr.", "FromUnixMillisValue", []string{"FromUnixMillisValue", "FromUnixMillisNullableValue"}, []string{"Selected[", "temporal.DateTime"}, "/database/orm/expr/temporal_expression.go"},
		{"lateral-record-selection", "lateralqueries/records_postgres_test.go", "rows.", "SelectCorrelatedRecord", []string{"SelectCorrelatedRecord", "ProjectCorrelated", "AsLateral"}, []string{"CorrelatedRecord[", "Scope["}, "/database/orm/rows/correlated_record.go"},
		{"lateral-source-ownership", "lateralqueries/records_postgres_test.go", "rows.", "AsLateral", []string{"AsLateral", "LeftJoinLateral", "CrossJoinLateral"}, []string{"CorrelatedRecord[", "LateralSource["}, "/database/orm/rows/lateral.go"},
		{"lateral-generated-report", "lateralqueries/composition_postgres_test.go", "rows.", "ProjectCorrelated", []string{"ProjectCorrelated", "SelectCorrelatedRecord"}, []string{"CorrelatedSource[", "Schema[", "Mapping["}, "/database/orm/rows/correlated_record.go"},
		{"lateral-report-having", "lateralqueries/composition_postgres_test.go", "rows.", "HavingCorrelatedRecord", []string{"HavingCorrelatedRecord", "DistinctCorrelatedRecord"}, []string{"CorrelatedRecord[", "HavingPredicate["}, "/database/orm/rows/correlated_clauses.go"},
		{"temporal-range-distance", "framequeries/ranges_postgres_test.go", "clock.", "Preceding", []string{"Preceding", "Following", "Between", "CurrentRow"}, []string{"RangeBoundary[", "Sample", "Interval"}, "/database/orm/expr/window_range.go"},
		{"completed-range-window", "framequeries/ranges_postgres_test.go", "r.", "Between", []string{"Between", "Asc", "Desc"}, []string{"RangeBoundary[", "Window[", "Sample"}, "/database/orm/expr/window_range.go"},
		{"named-window-descriptor", "framequeries/guide_frames.go", "expr.WindowFor(rows.ModelScope(q)).PartitionBy(expr.Group(expr.Param(Samples.ID, 1))).", "Named", []string{"Named", "OrderBy", "PartitionBy"}, []string{"string", "Window[", "Sample"}, "/database/orm/expr/window.go"},
		{"selected-expression-key", "keyqueries/keys_test.go", "expr.", "Key", []string{"Key", "AscValue", "DescValue"}, []string{"Selected[", "S, V", "ProjectionKey["}, "/database/orm/expr/selected_functions.go"},
		{"selected-window-partition", "keyqueries/keys_test.go", "expr.WindowFor(rowset.ModelScope(base)).", "PartitionByValues", []string{"PartitionBy", "PartitionByValues", "OrderBy"}, []string{"ProjectionKey[", "Window[", "User"}, "/database/orm/expr/window.go"},
		{"typed-filtered-comparison", "filterqueries/filters_postgres_test.go", "expr.", "GtValue", []string{"Filter", "GtValue", "IsNullValue", "AsSelected"}, []string{"OrderedValueOperand[", "S, V", "HavingPredicate["}, "/database/orm/expr/selected_functions.go"},
		{"typed-aggregate-condition-types", "projectionqueries/projections_postgres_test.go", "\t\t", "qualificationTotal", nil, []string{"models.Order", "decimal.Decimal"}, "/projectionqueries/projections_postgres_test.go"},
		{"typed-aggregate-filter-types", "filterqueries/filters_postgres_test.go", "\t\t", "filtered", nil, []string{"models.Order", "decimal.Decimal"}, "/filterqueries/filters_postgres_test.go"},
		{"selected-arithmetic-types", "scalarqueries/scalars_postgres_test.go", "\t\t", "doubled", nil, []string{"scalarqueries.Sample", ", int64]"}, "/scalarqueries/scalars_postgres_test.go"},
		{"selected-expression-key-types", "keyqueries/keys_test.go", "\t", "selected", nil, []string{"models.User", ", int]"}, "/keyqueries/keys_test.go"},
		{"typed-result-cursor-fields", "cursorqueries/cursors_postgres_test.go", "rows.", "At", []string{"At", "AtNullable", "AtNullableValue"}, []string{"RowExpression[", "CursorScope[", "UserSummary"}, "/database/orm/rows/scoped_field.go"},
		{"typed-model-key-chunks", "chunkqueries/chunks_postgres_test.go", "orm.", "ChunkByKey", []string{"CursorPaginate", "ChunkByKey", "EachByKey"}, []string{"ColumnHandle[", "Query[", "func("}, "/database/orm/chunk.go"},
		{"typed-model-chunk-callback", "chunkqueries/chunks_postgres_test.go", "orm.", "EachChunked", []string{"Each", "EachChunked", "Chunk"}, []string{"Query[", "error"}, "/database/orm/chunk.go"},
		{"typed-conflict-rows", "upsertqueries/calculations_postgres_test.go", "roles.", "Proposed", []string{"Stored", "Proposed"}, []string{"Scope[", "ConflictRow[", "WriteRecord"}, "/database/orm/rows/conflict.go"},
		{"typed-conflict-index", "upsertqueries/index_targets_postgres_test.go", "rows.", "OnConflictKeys", []string{"OnConflictKeys", "ConflictTargetWhere"}, []string{"GroupKey[", "Conflict["}, "/database/orm/rows/conflict.go"},
		{"typed-conflict-target-predicate", "upsertqueries/index_targets_postgres_test.go", "rows.OnConflictKeys(expr.Group(key)).", "TargetWhere", []string{"TargetWhere", "Where"}, []string{"Predicate[", "WriteRecord"}, "/database/orm/conflict.go"},
		{"typed-conflict-value", "upsertqueries/calculations_postgres_test.go", "rows.", "SetConflictValue", []string{"SetConflictValue", "ConflictRowsOf"}, []string{"ColumnHandle[", "RowValue[", "ConflictRow[", "ConflictUpdate["}, "/database/orm/rows/conflict.go"},
		{"typed-conflict-condition", "upsertqueries/calculations_postgres_test.go", "rows.", "ConflictWhereRows", []string{"ConflictWhereRows", "ConflictTargetWhere"}, []string{"Predicate[", "ConflictRow[", "Conflict[", "WriteRecord"}, "/database/orm/rows/conflict.go"},
		{"typed-model-upsert", "upsertqueries/upserts_postgres_test.go", "orm.", "Upsert", []string{"Upsert", "UpsertMany", "ConflictSet"}, []string{"Optional[", "Assignment[", "Conflict[", "WriteRecord"}, "/database/orm/conflict_write.go"},
		{"typed-lock-natural-key", "lockqueries/locking_postgres_test.go", "orm.", "RequireLocked", []string{"RequireLocked", "FirstLocked", "AllLocked"}, []string{"LockedQuery[", "Tx"}, "/database/orm/query.go"},
		{"typed-lock-transaction", "lockqueries/locking_postgres_test.go", "orm.", "AllLocked", []string{"AllLocked", "FirstLocked", "Lock"}, []string{"LockedQuery[", "Tx"}, "/database/orm/query.go"},
		{"typed-lock-join-scope", "lockqueries/locking_postgres_test.go", "rows.ForUpdate(rows.SelectRecord(joined, countryScope)).", "Of", []string{"Of", "All", "SkipLocked"}, []string{"LockTarget[", "Country", "Location"}, "/database/orm/rows/result_lock.go"},
		{"typed-lock-clauses", "lockqueries/clauses_postgres_test.go", "rows.", "LockRows", []string{"LockRows", "ForUpdate"}, []string{"ReadSource[", "RowLock[", "LockedResult["}, "/database/orm/rows/result_lock.go"},
		{"typed-lock-clause-policy", "lockqueries/clauses_postgres_test.go", "rows.KeyShareLock(rows.Target(location)).", "NoWait", []string{"NoWait", "SkipLocked", "Wait"}, []string{"RowLock[", "Country", "Location"}, "/database/orm/rows/result_lock.go"},
		{"typed-lock-clause-transaction", "lockqueries/clauses_postgres_test.go", "selected.", "All", []string{"All", "First", "RequireFirst"}, []string{"[]", "Country", "*", "Tx"}, "/database/orm/rows/result_lock.go"},
		{"typed-transaction-projection", "transactionqueries/models.go", "rows.", "SelectTransaction", []string{"SelectTransaction", "SelectTransactionValue", "MapSelected"}, []string{"Schema[", "Mapping[", "TransactionRead["}, "/database/orm/rows/transaction_record.go"},
		{"typed-transaction-terminal", "transactionqueries/composition_postgres_test.go", "q.", "All", []string{"All", "First", "Count", "Exists", "RequireFirst"}, []string{"[]", "Record", "*", "Tx"}, "/database/orm/rows/transaction_record.go"},
		{"typed-transaction-cte", "transactionqueries/composition_postgres_test.go", "rows.TransactionCTE(\"first_claim\", rows.LockedRecord(first)).", "Materialized", []string{"Materialized", "NotMaterialized"}, []string{"TransactionCommonTable[", "Record"}, "/database/orm/rows/cte.go"},
		{"typed-transaction-value-lock", "transactionqueries/subqueries_postgres_test.go", "rows.TransactionScalarOf(rows.SelectTransactionValue(inner, expr.AsSelected(expr.Row(b.ID))).Where(expr.Eq(b.ID, 2))).", "ForUpdate", []string{"ForUpdate", "ForShare", "Of", "NoWait"}, []string{"TransactionScalar[", "int64"}, "/database/orm/rows/transaction_correlated_lock.go"},
		{"typed-transaction-scalar", "transactionqueries/subqueries_postgres_test.go", "rows.", "TransactionScalarRowQuery", []string{"TransactionScalarRowQuery", "TransactionScalarNullableRowQuery"}, []string{"TransactionSelectionSource[", "TransactionValueSource[", "Nullable["}, "/database/orm/rows/transaction_subquery.go"},
		{"typed-transaction-membership", "transactionqueries/subqueries_postgres_test.go", "rows.", "TransactionInQuery", []string{"TransactionInQuery", "TransactionInNullableQuery"}, []string{"RowValue[", "TransactionValueSource[", "Predicate["}, "/database/orm/rows/transaction_subquery.go"},
		{"typed-transaction-correlated-projection", "transactionqueries/correlations_postgres_test.go", "rows.", "ProjectTransactionCorrelated", []string{"ProjectTransactionCorrelated", "SelectTransactionCorrelatedRecord", "SelectTransactionCorrelatedScalar"}, []string{"Mapping[", "TransactionCorrelation[", "TransactionCorrelatedRecord["}, "/database/orm/rows/transaction_correlated_record.go"},
		{"typed-transaction-correlated-lock", "transactionqueries/correlations_postgres_test.go", "rows.SelectTransactionCorrelatedRecord(c, rows.TransactionInnerScope(c, rows.TransactionScope(child))).OrderBy(expr.Asc(f.ID)).Limit(1).", "ForUpdate", []string{"ForUpdate", "ForShare", "NoWait", "Of", "Exists"}, []string{"TransactionCorrelatedRecord[", "Record"}, "/database/orm/rows/transaction_correlated_lock.go"},
		{"typed-transaction-lateral-join", "transactionqueries/correlations_postgres_test.go", "rows.", "TransactionLeftJoinLateral", []string{"TransactionCrossJoinLateral", "TransactionInnerJoinLateral", "TransactionLeftJoinLateral"}, []string{"TransactionJoinSource[", "TransactionLateralSource[", "TransactionLeftJoined["}, "/database/orm/rows/transaction_lateral.go"},
		{"typed-transaction-correlated-scalar", "transactionqueries/correlations_postgres_test.go", "rows.", "TransactionCorrelatedScalarRowQuery", []string{"TransactionCorrelatedScalarRowQuery", "TransactionCorrelatedScalarNullableRowQuery"}, []string{"TransactionCorrelatedScalar[", "Nullable["}, "/database/orm/rows/transaction_correlated_scalar.go"},
		{"typed-transaction-nullable-correlation", "transactionqueries/correlations_postgres_test.go", "rows.", "TransactionOuterNullableScope", []string{"TransactionOuterNullableScope", "TransactionOuterScope", "TransactionInnerScope", "TransactionInnerNullableScope"}, []string{"TransactionCorrelatedSource[", "NullableScope["}, "/database/orm/rows/transaction_correlation.go"},
		{"typed-explicit-getter", "mutatorqueries/accessors_test.go", "member.", "AccessEmail", []string{"AccessID", "AccessEmail", "AccessNickname"}, []string{"AccessEmail", "DisplayEmail", "error"}, "/mutatorqueries/accessors.go"},
		{"typed-mutator-draft", "mutatorqueries/mutators_postgres_test.go", "orm.", "Set", []string{"Set", "Eq", "Like"}, []string{"ColumnHandle[", "Assignment["}, "/database/orm/operators.go"},
		{"typed-relation-attach", "linkqueries/lifecycle_postgres_test.go", "orm.", "Attach", []string{"Attach", "Detach", "ForceDetach", "WithRelationWriteLimit"}, []string{"ThroughRelation[", "Assignment[", "error"}, "/database/orm/relation_write.go"},
		{"typed-relation-detach", "linkqueries/lifecycle_postgres_test.go", "orm.", "Detach", []string{"Attach", "Detach", "ForceDetach", "WithRelationWriteLimit"}, []string{"ThroughRelation[", "[]P", "error"}, "/database/orm/relation_write.go"},
		{"typed-relation-force-detach", "linkqueries/lifecycle_postgres_test.go", "orm.", "ForceDetach", []string{"Attach", "Detach", "ForceDetach", "WithRelationWriteLimit"}, []string{"ThroughRelation[", "SoftDeletable[", "[]P"}, "/database/orm/relation_write.go"},
		{"typed-relation-write-limit", "linkqueries/lifecycle_postgres_test.go", "orm.", "WithRelationWriteLimit", []string{"Attach", "Detach", "ForceDetach", "WithRelationWriteLimit"}, []string{"ThroughRelation[", "int"}, "/database/orm/relation_write.go"},
		{"typed-per-model-create", "linkqueries/each_postgres_test.go", "orm.", "CreateEach", []string{"CreateEach", "UpdateEach", "DeleteEach", "RestoreEach", "ForceDeleteEach"}, []string{"Transactor", "Query[", "[][]orm.Assignment["}, "/database/orm/write_lookup.go"},
		{"typed-per-model-update", "linkqueries/each_postgres_test.go", "orm.", "UpdateEach", []string{"CreateEach", "UpdateEach", "DeleteEach", "RestoreEach", "ForceDeleteEach"}, []string{"Transactor", "Query[", "Assignment["}, "/database/orm/write_each.go"},
		{"typed-per-model-delete", "linkqueries/each_postgres_test.go", "orm.", "DeleteEach", []string{"CreateEach", "UpdateEach", "DeleteEach", "RestoreEach", "ForceDeleteEach"}, []string{"Transactor", "Query[", "[]M"}, "/database/orm/write_each.go"},
		{"typed-per-model-restore", "linkqueries/each_postgres_test.go", "orm.", "RestoreEach", []string{"CreateEach", "UpdateEach", "DeleteEach", "RestoreEach", "ForceDeleteEach"}, []string{"Transactor", "SoftDeletable[", "[]M"}, "/database/orm/write_each.go"},
		{"typed-per-model-force-delete", "linkqueries/each_postgres_test.go", "orm.", "ForceDeleteEach", []string{"CreateEach", "UpdateEach", "DeleteEach", "RestoreEach", "ForceDeleteEach"}, []string{"Transactor", "SoftDeletable[", "[]M"}, "/database/orm/write_each.go"},
		{"typed-lookup-create", "linkqueries/lookup_postgres_test.go", "orm.", "FirstOrCreate", []string{"CreateEach", "UpdateEach", "DeleteEach", "RestoreEach", "ForceDeleteEach"}, []string{"Transactor", "Query[", "Assignment["}, "/database/orm/write_lookup.go"},
		{"typed-lookup-update", "linkqueries/lookup_postgres_test.go", "orm.", "UpdateOrCreate", []string{"CreateEach", "UpdateEach", "DeleteEach", "RestoreEach", "ForceDeleteEach"}, []string{"Transactor", "Query[", "Assignment["}, "/database/orm/write_lookup.go"},
		{"typed-insert-select-field", "linkqueries/insert_select_postgres_test.go", "sqlrows.", "MapInsert", []string{"MapInsert", "InsertFrom"}, []string{"ColumnHandle[", "RowValue[", "InsertMapping["}, "/database/orm/rows/source_write.go"},
		{"typed-insert-select-values", "linkqueries/insert_select_postgres_test.go", "plan.", "Values", []string{"Values", "Returning", "Exec"}, []string{"Assignment[", "Archive", "InsertSelect["}, "/database/orm/source_write.go"},
		{"typed-insert-select-returning", "linkqueries/insert_select_postgres_test.go", "plan.", "Returning", []string{"Returning", "Exec"}, []string{"[]", "Archive", "int", "Transactor"}, "/database/orm/source_write.go"},
		{"typed-source-update-key", "linkqueries/source_write_postgres_test.go", "sqlrows.", "MatchSource", []string{"MatchSource", "UpdateFrom"}, []string{"ColumnHandle[", "RowValue[", "SourceKey["}, "/database/orm/rows/source_write.go"},
		{"typed-source-update-returning", "linkqueries/source_write_postgres_test.go", "plan.", "Returning", []string{"Returning", "Exec", "Values"}, []string{"[]", "Member", "int", "Transactor"}, "/database/orm/source_write.go"},
		{"typed-source-update-values", "linkqueries/source_write_postgres_test.go", "sqlrows.UpdateFrom(linkqueries.Members.Query(), sqlrows.From(linkqueries.Archives.Query())).Match(sqlrows.MatchSource(linkqueries.Members.Key(), expr.Value(a.MemberID))).", "Values", []string{"Values", "Returning", "Select"}, []string{"Assignment[", "UpdateSource["}, "/database/orm/source_write.go"},
		{"typed-source-delete-natural-key", "linkqueries/source_write_postgres_test.go", "sqlrows.DeleteUsing(linkqueries.Groups.Query(), sqlrows.From(linkqueries.Memberships.Query())).Match(sqlrows.", "MatchSource", []string{"MatchSource", "DeleteUsing"}, []string{"ColumnHandle[", "RowValue[", "SourceKey["}, "/database/orm/rows/source_write.go"},
		{"typed-model-reference", "mutatorqueries/reference_test.go", "mutatorqueries.MemberIdentity.", "ReferenceOf", []string{"ReferenceOf", "Reference", "Parse"}, []string{"Reference[", "Member", "ID["}, "/database/orm/identity.go"},
		{"typed-model-reference-key", "mutatorqueries/reference_test.go", "reference.", "Key", []string{"Key", "Identity", "Parse", "ModelName"}, []string{"ID[", "Member"}, "/model/reference.go"},
		{"typed-event-after-commit", "eventqueries/events.go", "Created.", "AfterCommit", []string{"AfterCommit", "Dispatch", "Declare", "Name", "Version"}, []string{"RecordCreated", "Tx", "Bus"}, "/events/dispatch.go"},
		{"typed-event-model-key", "eventqueries/events_postgres_test.go", "entries[0].Event.", "ID", []string{"ID"}, []string{"ID[", "Plain"}, "/eventqueries/events.go"},
		{"typed-event-listener", "eventqueries/events.go", "events.", "RegisterListener", []string{"RegisterListener", "RegisterTopic", "Module", "Define"}, []string{"Topic[", "Handler[", "ListenerID"}, "/events/module.go"},
		{"typed-outbox-enqueue", "eventqueries/durable.go", "Created.", "Enqueue", []string{"Enqueue", "Find", "AfterCommit", "Dispatch"}, []string{"ID[", "RecordCreated", "Tx", "Outbox"}, "/events/outbox.go"},
		{"configured-event-outbox", "eventqueries/configured_outbox.go", "application.", "EventOutbox", []string{"EventOutbox", "Topic", "Listen", "ListenQueued"}, []string{"Key[", "Outbox", "Destination", "EventDeclaration"}, "/application/event_outbox.go"},
		{"typed-outbox-stored-payload", "eventqueries/durable_postgres_test.go", "stored.", "Payload", []string{"Payload", "ID", "Origin", "CreatedAt"}, []string{"RecordCreated", "error"}, "/events/outbox.go"},
		{"typed-outbox-model-field", "eventqueries/durable_postgres_test.go", "link.", "MessageID", []string{"MessageID", "ID"}, []string{"ID[", "RecordCreated"}, "/eventqueries/event_link.go"},
		{"typed-outbox-message-id-setter", "eventqueries/durable_postgres_test.go", "orm.", "Set", []string{"Set", "Eq", "In"}, []string{"ColumnHandle[", "Assignment["}, "/database/orm/operators.go"},
		{"typed-audit-capture", "auditqueries/orm_audit.go", "captured, err := orm.", "Audit", []string{"Audit", "AuditPolicyOf", "AuditRead"}, []string{"AuditPolicy[", "Model[", "Account"}, "/database/orm/audit.go"},
		{"typed-audit-field", "auditqueries/orm_audit.go", "field, err := orm.", "AuditRead", []string{"AuditRead", "AuditReadNullable", "AuditField"}, []string{"FieldChange[string]", "Account", "Optional["}, "/database/orm/audit_read.go"},
		{"typed-audit-field-behavior", "auditqueries/orm_audit.go", "present && after.", "Email", []string{"Email", "PasswordHash", "ID"}, []string{"string", "AccessEmail", "MutateEmail"}, "/auditqueries/models.go"},
		{"typed-audit-stored-value", "auditqueries/orm_audit.go", "email.", "After", []string{"After", "Before", "Changed", "Assigned"}, []string{"FieldValue[string]"}, "/audit/record/view.go"},
		{"typed-audit-model-history", "auditqueries/audit_postgres_test.go", "row.", "Changes", []string{"Changes", "ID", "Origin", "Area"}, []string{"Model[", "Account", "ID["}, "/audit/model.go"},
		{"typed-soft-delete-force", "softqueries/lifecycle_postgres_test.go", "orm.", "ForceDelete", []string{"ForceDelete", "Delete", "ForceDeleteEach"}, []string{"SoftDeletable[", "Key[", "Query["}, "/database/orm/hooks.go"},
		{"typed-soft-delete-restore", "softqueries/lifecycle_postgres_test.go", "orm.", "Restore", []string{"Restore", "Query", "Delete"}, []string{"ID[", "Member"}, "/database/orm/write.go"},
		{"typed-soft-delete-field", "softqueries/lifecycle_postgres_test.go", "deleted.", "DeletedAt", []string{"DeletedAt", "AccessDeletedAt"}, []string{"Nullable[", "Managed soft-delete timestamp", "Custom getter"}, "/softqueries/models.go"},
		{"typed-soft-delete-operation", "softqueries/orm_hooks.go", "changes.", "Operation", []string{"Operation", "Before", "After", "Assigned", "Changed"}, []string{"Optional[", "Operation"}, "/database/orm/changes.go"},
		{"typed-soft-delete-pivot", "softqueries/visibility_postgres_test.go", "r.Groups.", "OnlyTrashedPivot", []string{"WithTrashed", "OnlyTrashed", "WithTrashedPivot", "OnlyTrashedPivot"}, []string{"ThroughRelation["}, "/database/orm/relation_through.go"},
		{"typed-timestamp-draft", "timequeries/timestamps_postgres_test.go", "orm.", "Set", []string{"Set", "Eq", "Asc"}, []string{"ColumnHandle[", "Assignment["}, "/database/orm/operators.go"},
		{"typed-timestamp-field-notice", "timequeries/timestamps_postgres_test.go", "member.", "UpdatedAt", []string{"CreatedAt", "UpdatedAt"}, []string{"DateTime", "Managed update timestamp"}, "/timequeries/models.go"},
		{"typed-database-clock", "timequeries/fixture_test.go", "tx.", "Clock", []string{"Clock", "Savepoint"}, []string{"clock.Clock"}, "/database/clock.go"},
		{"typed-mutation-input-draft", "inputqueries/inputs_postgres_test.go", "orm.", "Set", []string{"Set", "Eq", "Like"}, []string{"ColumnHandle[", "Assignment["}, "/database/orm/operators.go"},
		{"typed-mutation-input-conflict", "inputqueries/inputs_postgres_test.go", "orm.", "ConflictSet", []string{"ConflictSet", "ConflictIncoming"}, []string{"ColumnHandle[", "ConflictUpdate["}, "/database/orm/conflict.go"},
		{"typed-mutation-input-field-notice", "inputqueries/inputs_postgres_test.go", "member.", "Email", []string{"Email", "Note", "AccessEmail", "MutateEmail"}, []string{"StoredEmail", "Custom setter", "EmailInput", "Custom getter"}, "/inputqueries/models.go"},
		{"bootstrap-model-identity", "bootstrap/auth.go", "MemberIdentity.", "ReferenceOf", []string{"ReferenceOf", "Reference", "Parse"}, []string{"Member", "Reference[", "ID["}, "/database/orm/identity.go"},
		{"typed-outbox-model-identity", "model_adapter_editor_test.go", "reference := identity.", "ReferenceOf", []string{"ReferenceOf", "Reference", "Parse"}, []string{"EventLink", "Reference[", "int64"}, "/database/orm/identity.go"},
		{"typed-automatic-mutator", "model_adapter_editor_test.go", "stored, err := member.", "MutateEmail", []string{"MutateEmail", "MutateNickname", "MutateAttempts"}, []string{"MutateEmail", "string", "error"}, "/mutatorqueries/member.go"},
		{"typed-field-change", "mutatorqueries/changes_postgres_test.go", "email.", "Assigned", []string{"Assigned", "Changed", "Before", "After"}, []string{"Assigned", "bool"}, "/database/lifecycle/change.go"},
		{"orm-model-changes", "model_changes_test.go", "changes.", "Before", []string{"Before", "After", "Assigned", "Changed"}, []string{"Before", "Optional[", "User"}, "/database/orm/changes.go"},
		{"orm-field-changes", "model_changes_test.go", "emailChange.", "After", []string{"Before", "After", "Assigned", "Changed"}, []string{"FieldChange[", "string"}, "/database/lifecycle/change.go"},
		{"typed-hook-draft", "hookqueries/orm_hooks.go", "orm.", "Set", []string{"Set", "SetNull"}, []string{"ColumnHandle[", "Assignment["}, "/database/orm/operators.go"},
		{"typed-hook-draft-editing", "hookqueries/orm_hooks.go", "if err := orm.", "WriteSet", []string{"WriteSet", "WriteUnset", "WriteGet"}, []string{"Write[", "Member", "Assignment["}, "/database/orm/write_draft.go"},
		{"typed-hook-callback", "observer_ownership_test.go", "return orm.Hooks[models.User]{", "Creating", []string{"Creating", "Updating", "Deleting", "AfterCommit"}, []string{"Context", "Tx", "Write[", "User", "error"}, "/database/orm/hooks.go"},
		{"typed-retrieval-callback", "retrievalqueries/orm_hooks.go", "return orm.RetrievalHooks[Member]{", "Retrieved", []string{"Retrieved"}, []string{"Context", "Executor", "Member", "error"}, "/database/orm/retrieval.go"},
		{"orm-retrieval-registration", "retrievalqueries/retrieval_postgres_test.go", "return orm.", "RegisterRetrievalObserver", []string{"RegisterRetrievalObserver", "NewRetrievalObserver", "WithRetrievalHooks"}, []string{"RetrievalObserver[", "RetrievalHooks[", "Resolver", "Member"}, "/database/orm/retrieval.go"},
		{"typed-provider-contributions", "contributions_test.go", "foundation.", "ResolveAll", []string{"ResolveAll", "Resolve", "Factory", "Provide"}, []string{"ResolveAll", "Resolver", "error"}, "/foundation/resolve_all.go"},
		{"typed-observer-registration", "observer_ownership_test.go", "orm.", "RegisterObserver", []string{"RegisterObserver", "NewObserver", "RegisterRetrievalObserver"}, []string{"Observer[", "Resolver", "error"}, "/database/orm/hooks.go"},
		{"database-startup-diagnostics", "database_example_test.go", "database.", "WithStartupLog", []string{"WithStartupLog", "WithSlowQueryLog", "WithQueryObserver"}, []string{"slog.Logger", "Option"}, "/database/startup_logging.go"},
		{"generated-observer-registration", "observerqueries/observers_postgres_test.go", "orm.", "RegisterObserver", []string{"RegisterObserver", "NewObserver", "RegisterRetrievalObserver"}, []string{"Observer[", "Hooks[", "Resolver"}, "/database/orm/hooks.go"},
		{"typed-nullable-field-snapshot", "mutatorqueries/changes_postgres_test.go", "nickname.", "After", []string{"Assigned", "Changed", "Before", "After"}, []string{"After", "Optional[", "Nullable[", "string"}, "/database/lifecycle/change.go"},
		{"typed-model-upsert-batch", "upsertqueries/upserts_postgres_test.go", "orm.", "UpsertMany", []string{"Upsert", "UpsertMany", "ConflictIncoming"}, []string{"[][]orm.Assignment[", "Conflict[", "WriteRecord"}, "/database/orm/conflict_write.go"},
		{"typed-nullable-conflict-assignment", "upsertqueries/upserts_postgres_test.go", "orm.", "ConflictNull", []string{"ConflictIncoming", "ConflictSet", "ConflictNull"}, []string{"ColumnHandle[", "ConflictUpdate[", "WriteRecord"}, "/database/orm/conflict.go"},
	}
	editable := []consumerEditorProbe{
		{"strict-error-shape-helper", "idempotenthttp/error_shape_replay_test.go", "clientcontracts.", "ServiceFailureErrorShape", []string{"ServiceFailureErrorShape", "QueueFailureErrorShape"}, []string{"ErrorShape[", "ServiceFailure"}, "/clientcontracts/service_failure_foundry.gen.go"},
		{"strict-error-mapping", "clientcontracts/error_shapes.go", "foundryhttp.", "MapFailures", []string{"MapFailures"}, []string{"FailureTarget", "FailureSource", "FailureMapping"}, "/http/error_policy.go"},
		{"strict-error-target", "clientcontracts/error_shapes.go", "foundryhttp.MapFailures(", "invalidInput", []string{"invalidInput", "queueBusy"}, []string{"invalidInput", "ErrorDeclaration"}, "/clientcontracts/error_shapes.go"},
		{"strict-error-http-source", "clientcontracts/error_shapes.go", "foundryhttp.MapFailures(invalidInput, foundryhttp.", "BadRequest", []string{"BadRequest", "RateLimited"}, []string{"ErrorCode", "bad_request"}, "/http/errors.go"},
		{"strict-error-idempotency-source", "clientcontracts/error_shapes.go", "id := foundryhttp.", "IdempotencySource", []string{"IdempotencySource"}, []string{"idempotency.Code", "IdempotencyFailure"}, "/http/error_policy.go"},
		{"strict-error-scope-policy", "clientcontracts/error_shapes.go", ".Within(parent).", "WithErrorPolicy", []string{"WithErrorPolicy", "WithNoStore", "Within"}, []string{"Scope", "ErrorPolicy"}, "/http/route_scope.go"},
		{"strict-error-scope-no-store", "idempotenthttp/error_shape_replay_test.go", "mappings...)).", "WithNoStore", []string{"WithNoStore", "WithErrorPolicy", "Within"}, []string{"WithNoStore", "Scope"}, "/http/route_scope.go"},
	}
	all := make([]consumerEditorInspection, 0, len(existing)+len(editable))
	for _, probe := range existing {
		all = append(all, consumerEditorInspection{consumerEditorProbe: probe})
	}
	for _, probe := range editable {
		// Insert legal whitespace in the unsaved buffer. Its cursor is at the
		// first byte of the selected identifier for all three operations.
		all = append(all, consumerEditorInspection{consumerEditorProbe: probe, insert: " "})
	}
	return all
}
