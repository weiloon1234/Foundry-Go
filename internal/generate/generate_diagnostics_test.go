package generate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/publication"
)

func TestEnumCasesExcludeAliasesHelpersAndIgnoredConstants(t *testing.T) {
	t.Parallel()
	dir := fixture(t, `package sample

//foundry:enum
type Status string

const (
	StatusActive   Status = "active"
	StatusDisabled Status = "disabled"
	statusHidden   Status = "hidden" //foundry:ignore
	//foundry:ignore
	StatusUnknown Status = "unknown"
)

// DefaultStatus is an alias of an existing case, not another wire value.
const DefaultStatus = StatusActive
const LegacyStatus Status = Status(StatusDisabled)

//foundry:enum
type Level int

const (
	LevelLow Level = iota
	LevelHigh
	//foundry:ignore
	levelCount
)

// defaultLevel is an unexported alias of a case, not another wire value.
const defaultLevel = LevelLow
`)
	if _, err := Generate(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	output := generatedSnapshot(t, dir)
	status := output["status_foundry.gen.go"]
	if !strings.Contains(status, "return []Status{StatusActive, StatusDisabled}") {
		t.Fatalf("unexpected status cases:\n%s", status)
	}
	for _, excluded := range []string{"statusHidden", "StatusUnknown", "DefaultStatus", "LegacyStatus"} {
		if strings.Contains(status, excluded) {
			t.Fatalf("%s became an enum case", excluded)
		}
	}
	if level := output["level_foundry.gen.go"]; !strings.Contains(level, "return []Level{LevelLow, LevelHigh}") || strings.Contains(level, "levelCount") {
		t.Fatalf("unexported sentinel became a case:\n%s", level)
	}
}

// An unexported constant with its own value used to be a case. Dropping it
// silently would change the wire contract, so generation explains both fixes.
func TestEnumUnexportedValueRequiresExportOrIgnore(t *testing.T) {
	t.Parallel()
	dir := fixture(t, "package sample\n//foundry:enum\ntype Level int\nconst (\n LevelLow Level = iota\n LevelHigh\n levelCount\n)\n")
	_, err := Generate(t.Context(), Options{Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "models.go:7:2:") || !strings.Contains(err.Error(), "unexported constant levelCount of enum Level") || !strings.Contains(err.Error(), "//foundry:ignore") {
		t.Fatalf("unexported enum value lacked an actionable diagnostic: %v", err)
	}
	if len(generatedSnapshot(t, dir)) != 0 {
		t.Fatal("rejected enum published output")
	}
}

// A reason after the directive must not leave the constant a wire value without
// any notice.
func TestEnumIgnoreDirectiveWithOtherTextIsRefused(t *testing.T) {
	t.Parallel()
	fixtures := newRejectionFixtures(t)
	for name, test := range map[string]struct{ declaration, position string }{
		"line comment": {"const (\n B Status = \"b\" //foundry:ignore // internal\n)\n", "models.go:6:2:"},
		"doc comment":  {"const (\n //foundry:ignore internal only\n B Status = \"b\"\n)\n", "models.go:7:2:"},
		"group doc":    {"//foundry:ignore internal only\nconst (\n B Status = \"b\"\n)\n", "models.go:7:2:"},
		"spaced":       {"const (\n B Status = \"b\" // foundry:ignore internal\n)\n", "models.go:6:2:"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := fixtures.fixture(t, "package sample\n//foundry:enum\ntype Status string\nconst A Status = \"a\"\n"+test.declaration)
			_, err := generateFixture(t.Context(), Options{Dir: dir})
			if err == nil || !strings.Contains(err.Error(), test.position) || !strings.Contains(err.Error(), "constant B of enum Status has other text after //foundry:ignore") {
				t.Fatalf("ignore directive with other text was not refused: %v", err)
			}
			if len(generatedSnapshot(t, dir)) != 0 {
				t.Fatal("rejected enum published output")
			}
		})
	}
}

func TestEnumDuplicateValuesExplainTheFix(t *testing.T) {
	t.Parallel()
	dir := fixture(t, "package sample\n//foundry:enum\ntype Status string\nconst (\n A Status = \"same\"\n B Status = \"same\"\n)\n")
	_, err := Generate(t.Context(), Options{Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "models.go:6:2:") || !strings.Contains(err.Error(), "duplicate serialized values: A and B") || !strings.Contains(err.Error(), "//foundry:ignore") {
		t.Fatalf("duplicate enum value lacked an actionable diagnostic: %v", err)
	}
}

func TestGeneratedHeaderOmitsLineAndDiagnosticsUseModulePaths(t *testing.T) {
	t.Parallel()
	dir := fixture(t, sampleSource)
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	output := generatedSnapshot(t, dir)["user_foundry.gen.go"]
	if !strings.Contains(output, "// Source: models.go.\n") {
		t.Fatalf("header lost its source file or kept a line number:\n%s", output[:120])
	}
	// Adding lines above a declaration must not make generated output stale.
	write(t, dir, "models.go", "// Package sample documents its models.\n\n"+sampleSource)
	if _, err := generateFixture(t.Context(), Options{Dir: dir, Check: true}); err != nil {
		t.Fatalf("line movement made output stale: %v", err)
	}
	nested := filepath.Join(dir, "domain")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, nested, "user.go", "package domain\n//foundry:dto guessed=true\ntype Account struct{Name string}\n")
	if _, err := generateFixture(t.Context(), Options{Dir: nested}); err == nil || !strings.Contains(err.Error(), "domain/user.go:3:") {
		t.Fatalf("diagnostic lacked its module-relative path: %v", err)
	}
}

func TestCheckListsStaleFilesAndReasons(t *testing.T) {
	t.Parallel()
	dir := fixture(t, sampleSource)
	if _, err := generateFixture(t.Context(), Options{Dir: dir, Check: true}); err == nil || !strings.Contains(err.Error(), "user_foundry.gen.go: [generated-stale] generated output is stale (missing); run foundry generate") || !strings.Contains(err.Error(), frameworkinfo.GenerationManifest+": [generated-stale] generated output is stale (ownership manifest differs)") {
		t.Fatalf("fresh check lacked missing files: %v", err)
	}
	if _, err := generateFixture(t.Context(), Options{Dir: dir, Check: true}); strings.Count(err.Error(), "[generated-stale]") < 2 || strings.Count(err.Error(), "same --dir and --recursive") != 1 || !strings.HasPrefix(err.Error()[strings.LastIndex(err.Error(), "\n")+1:], "scope: ") {
		t.Fatalf("the package scope was not printed once after the findings: %v", err)
	}
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "models.go", strings.Replace(sampleSource, "Name string;", "Name string; Age int;", 1))
	report, err := generateFixture(t.Context(), Options{Dir: dir, Check: true})
	if err == nil || !strings.Contains(err.Error(), "user_foundry.gen.go: [generated-stale] generated output is stale (content differs)") {
		t.Fatalf("content change was not explained: %v", err)
	}
	if len(report.Stale) == 0 || report.Stale[len(report.Stale)-1].Path != "user_foundry.gen.go" {
		t.Fatalf("stale report = %+v", report.Stale)
	}
	write(t, dir, "models.go", strings.Replace(sampleSource, "//foundry:enum\n", "", 1))
	if _, err := generateFixture(t.Context(), Options{Dir: dir, Check: true}); err == nil || !strings.Contains(err.Error(), "status_foundry.gen.go: [generated-stale] generated output is stale (obsolete)") {
		t.Fatalf("obsolete output was not explained: %v", err)
	}
	source := []byte("package sample\n\n// A.\nfunc A() {}\n")
	for _, test := range []struct {
		after []byte
		want  StaleReason
	}{
		{[]byte("package sample\n// A.\nfunc A()  {}\n"), StaleFormatting},
		{[]byte("package sample\n\n// B.\nfunc A() {}\n"), StaleComments},
		{[]byte("package sample\n\n// A.\nfunc B() {}\n"), StaleContent},
	} {
		plan := publication.Plan{Changes: map[string][]byte{"a_foundry.gen.go": test.after}, Before: map[string]publication.File{"a_foundry.gen.go": {Exists: true, Data: source}}}
		if got := staleReason("a_foundry.gen.go", plan); got != test.want {
			t.Errorf("staleReason = %s, want %s", got, test.want)
		}
	}
}

func TestGeneratedSymbolsRejectHandwrittenCollisions(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ source, want string }{
		"function": {"func UserJSON() {}\n", "UserJSON is declared by handwritten code"},
		"variable": {"var Other, UserValidationFields = 1, 2\n", "UserValidationFields is declared by handwritten code"},
		"method":   {"func (Status) IsValid() bool { return true }\n", "Status.IsValid is declared by handwritten code"},
		"dto":      {"//foundry:dto\ntype Reply struct{Name string}\nfunc ReplyValidationFields() {}\n", "ReplyValidationFields is declared by handwritten code"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := fixture(t, sampleSource+test.source)
			_, err := generateFixture(t.Context(), Options{Dir: dir})
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), "rename the handwritten declaration") {
				t.Fatalf("collision was not reported at its source: %v", err)
			}
			if len(generatedSnapshot(t, dir)) != 0 {
				t.Fatal("collision published output")
			}
		})
	}
}

func TestDescriptorsAreCachedAndResponseDTOsOmitValidation(t *testing.T) {
	t.Parallel()
	dir := fixture(t, `package sample

//foundry:enum
type Status string

const Active Status = "active"

//foundry:dto
type Request struct{ Name string }

//foundry:dto role=response
type Reply struct{ Name string; State Status }

//foundry:path pattern=/items/{id}
type ItemPath struct{ ID int }

//foundry:query
type Search struct{ Term string }
`)
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	output := generatedSnapshot(t, dir)
	for name, want := range map[string]string{
		"status_foundry.gen.go":    "var foundryStatusEnumDescriptor = sync.OnceValue(",
		"request_foundry.gen.go":   "var foundryRequestValidationFields = sync.OnceValue(func() *RequestValidationFieldSet",
		"reply_foundry.gen.go":     "var foundryReplyJSON = sync.OnceValue(",
		"item_path_foundry.gen.go": "var foundryItemPathDescriptor = sync.OnceValue(",
		"search_foundry.gen.go":    "var foundrySearchDescriptor = sync.OnceValue(",
	} {
		if !strings.Contains(output[name], want) {
			t.Errorf("%s lacks cached descriptor %q", name, want)
		}
	}
	if strings.Contains(output["reply_foundry.gen.go"], "ValidationField") {
		t.Fatal("response-only DTO generated request validation descriptors")
	}
	write(t, dir, "models.go", "package sample\n//foundry:dto role=request\ntype Reply struct{Name string}\n")
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err == nil || !strings.Contains(err.Error(), "role=response") {
		t.Fatalf("unknown DTO role accepted: %v", err)
	}
}

func TestFrameworkVersionMismatchFailsBeforeWriting(t *testing.T) {
	t.Parallel()
	selected := &listedModule{Path: framework, Version: "v0.2.0"}
	for _, test := range []struct {
		name    string
		build   frameworkinfo.Build
		module  *listedModule
		failure bool
	}{
		{"match", frameworkinfo.Build{Version: "v0.2.0"}, selected, false},
		{"mismatch", frameworkinfo.Build{Version: "v0.3.0"}, selected, true},
		{"development tool", frameworkinfo.Build{}, selected, false},
		{"local replacement", frameworkinfo.Build{Version: "v0.3.0"}, &listedModule{Path: framework, Version: "v0.2.0", Replace: &listedModule{Path: "../framework"}}, false},
		{"cross-module replacement", frameworkinfo.Build{Version: "v0.3.0"}, &listedModule{Path: framework, Version: "v0.2.0", Replace: &listedModule{Path: "fork.example/framework", Version: "v0.3.0"}}, true},
		{"matching replacement", frameworkinfo.Build{Path: "fork.example/framework", Version: "v0.3.0"}, &listedModule{Path: framework, Version: "v0.2.0", Replace: &listedModule{Path: "fork.example/framework", Version: "v0.3.0"}}, false},
		{"framework module", frameworkinfo.Build{Version: "v0.3.0"}, &listedModule{Path: framework, Main: true}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := &packageGraph{framework: test.module}
			err := g.checkFramework(test.build)
			if (err != nil) != test.failure || (err != nil && !strings.Contains(err.Error(), "go tool foundry")) {
				t.Fatalf("checkFramework = %v", err)
			}
		})
	}
}

// Handwritten callers must type-check before their generated helpers exist, so a
// run that names one mistake at a time costs one run for each.
func TestEveryTypeErrorOfAPackageIsReported(t *testing.T) {
	t.Parallel()
	fixtures := newRejectionFixtures(t)
	dir := fixtures.fixture(t, `package sample

import (
	"strings"
	"time"
)

//foundry:dto
type Reply struct{ Name string }

func first() string { return strings.Missing("a") }
func second() int { return "text" }
func first() {}
func third() { unused := 1 }
`)
	fixtures.write(t, dir, "another.go", "package sample\n\nvar codec = ReplyJSON().Missing\n")
	_, err := generateFixture(t.Context(), Options{Dir: dir})
	if err == nil {
		t.Fatal("invalid handwritten code was accepted")
	}
	display := filepath.Base(dir)
	want := []string{
		"check generated package overlay: ",
		display + "/another.go:3:25: ReplyJSON().Missing undefined",
		display + `/models.go:5:2: "time" imported and not used`,
		display + "/models.go:11:38: undefined: strings.Missing",
		display + "/models.go:12:28: cannot use \"text\"",
		display + "/models.go:13:6: first redeclared in this block",
		display + "/models.go:11:6: \tother declaration of first",
		display + "/models.go:14:16: declared and not used: unused",
	}
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != len(want) {
		t.Fatalf("got %d lines, want %d:\n%v", len(lines), len(want), err)
	}
	for i := range want {
		if !strings.HasPrefix(lines[i], want[i]) {
			t.Errorf("line %d is %q, want %q", i, lines[i], want[i])
		}
	}
	if len(generatedSnapshot(t, dir)) != 0 {
		t.Fatal("invalid handwritten code published output")
	}
}

func TestDeclarationErrorsAreReportedTogetherAndBounded(t *testing.T) {
	t.Parallel()
	fixtures := newRejectionFixtures(t)
	var text strings.Builder
	text.WriteString("package sample\n//foundry:dto\ntype Reply struct{\n")
	for i := range maxTypeErrors + 3 {
		fmt.Fprintf(&text, " F%d Missing%d\n", i, i)
	}
	text.WriteString("}\n")
	_, err := generateFixture(t.Context(), Options{Dir: fixtures.fixture(t, text.String())})
	if err == nil {
		t.Fatal("undefined field types were accepted")
	}
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != maxTypeErrors+2 || !strings.HasSuffix(lines[1], "/models.go:4:5: undefined: Missing0") || lines[len(lines)-1] != "3 more type errors" {
		t.Fatalf("got %d lines:\n%v", len(lines), err)
	}
}

func TestGenerateTellsWhyADependencyIsUnusable(t *testing.T) {
	t.Parallel()
	const recursiveHint = "; when it waits for its own generated code, include it with --recursive"
	source := func(path string) string {
		return "package sample\n\nimport \"" + path + "\"\n\n//foundry:dto\ntype Request struct{ Name broken.Name }\n"
	}
	for _, path := range []string{framework + "/validation/broken", fixtureModulePath + "/broken", "example.test/nowhere/broken"} {
		dir := fixture(t, source(path))
		for _, recursive := range []bool{false, true} {
			_, err := Generate(t.Context(), Options{Dir: dir, Recursive: recursive})
			if err == nil || !strings.Contains(err.Error(), "package "+path+" does not exist in this module or its requirements") || strings.Contains(err.Error(), "--recursive") {
				t.Errorf("%s, recursive %v: %v", path, recursive, err)
			}
		}
	}
	dir := fixture(t, source(fixtureModulePath+"/broken"))
	if err := os.Mkdir(filepath.Join(dir, "broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "broken/broken.go", "package broken\n\ntype Name struct{ missing Missing }\n")
	broken := "dependency " + fixtureModulePath + "/broken does not compile: broken/broken.go:3:27: undefined: Missing" + recursiveHint
	expect := func(dir, want string) {
		t.Helper()
		if _, err := Generate(t.Context(), Options{Dir: dir}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %s", err, want)
		}
	}
	expect(dir, broken)

	// The imported package itself is right; a package below it is not.
	between := func(dir, path string) {
		if err := os.Mkdir(filepath.Join(dir, "between"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, dir, "between/between.go", "package between\n\nimport \""+path+"\"\n\ntype Name struct{ broken.Name }\n")
		write(t, dir, "models.go", strings.ReplaceAll(source(fixtureModulePath+"/between"), "broken.", "between."))
	}
	between(dir, fixtureModulePath+"/broken")
	expect(dir, "dependency "+fixtureModulePath+"/between does not compile: "+broken)
	dir = fixture(t, "")
	between(dir, "example.test/nowhere/broken")
	expect(dir, "dependency "+fixtureModulePath+"/between does not compile: package example.test/nowhere/broken does not exist in this module or its requirements; correct the import path or require its module (imported at between/between.go:3:8)")

	// The module is required and the path is right, but go.sum lacks its content hash.
	const module = "github.com/disintegration/gift"
	dir = fixture(t, strings.ReplaceAll(source(module), "broken.Name", "gift.GIFT"))
	sum, err := os.ReadFile(filepath.Join(dir, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	var kept strings.Builder
	for line := range strings.Lines(string(sum)) {
		if !strings.HasPrefix(line, module+" ") || strings.Contains(line, "/go.mod ") {
			kept.WriteString(line)
		}
	}
	write(t, dir, "go.sum", kept.String())
	expect(dir, "package "+module+" could not be loaded: missing go.sum entry for module providing package "+module+"; to add: go mod download "+module)
}
