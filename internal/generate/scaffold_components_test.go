package generate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
)

func TestComponentScaffoldsGenerateAndCompileInFreshConsumer(t *testing.T) {
	t.Parallel()
	dir := fixture(t, "package sample\n\n// Member and Note are policy subject/resource types.\ntype Member struct{ ID string }\ntype Note struct{ Owner string }\n")
	for _, options := range []ScaffoldOptions{
		{Kind: EndpointScaffold, Name: "CreateNote", ID: "notes.create", Method: "POST", Path: "/notes"},
		{Kind: EndpointScaffold, Name: "ListNotes", ID: "notes.list", Method: "GET", Path: "/notes"},
		{Kind: EnumScaffold, Name: "NoteState", Cases: []string{"draft", "published"}},
		{Kind: MiddlewareScaffold, Name: "Audit", ID: "notes.audit"},
		{Kind: RuleScaffold, Name: "Slug", ID: "notes.slug"},
		{Kind: EventScaffold, Name: "NotePublished", ID: "notes.published"},
		{Kind: ListenerScaffold, Name: "IndexNote", ID: "notes.index", Event: "NotePublished"},
		{Kind: PolicyScaffold, Name: "UpdateNote", ID: "notes.update", Subject: "Member", Resource: "Note"},
		{Kind: NotificationScaffold, Name: "NoteShared", ID: "notes.shared"},
		{Kind: MigrationScaffold, Name: "CreateNotes", ID: "notes.create_table", Origin: "app", Version: "v1.0.0", Create: "notes"},
	} {
		options.Dir = dir
		path, err := scaffoldFixture(t.Context(), options)
		if err != nil {
			t.Fatal(options.Kind, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(data), generatedHeader) {
			t.Fatal("scaffold is missing or generator-owned", err)
		}
		if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
			t.Fatal(options.Kind, err)
		}
		if _, err := scaffoldFixture(t.Context(), options); err == nil {
			t.Fatal("existing scaffold overwritten", options.Kind)
		}
	}
	for _, name := range []string{"create_note_request_dto.go", "create_note_response_dto.go", "list_notes_response_dto.go", "note_shared_payload_dto.go"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal("contract scaffold missing", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "list_notes_request_dto.go")); err == nil {
		t.Fatal("GET endpoint received a request body")
	}
	endpointSource, err := os.ReadFile(filepath.Join(dir, "create_note_endpoint.go"))
	if err != nil || !strings.Contains(string(endpointSource), "CreateNoteBody()") || !strings.Contains(string(endpointSource), "CreateNoteResponseResponse(201)") {
		t.Fatal("endpoint scaffold must use the generated helpers", err)
	}
	// A migration file is named after its ID, dots included, so listings sort by ID.
	migration, err := os.ReadFile(filepath.Join(dir, "notes.create_table_migration.go"))
	if err != nil || !strings.Contains(string(migration), `CREATE TABLE "notes" (`) {
		t.Fatal("create-table migration template missing", err)
	}
	write(t, dir, "components_test.go", `package sample
import (
 "context"
 "errors"
 "testing"
 "github.com/weiloon1234/Foundry-Go/fault"
 "github.com/weiloon1234/Foundry-Go/validation"
 foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)
func TestComponentScaffolds(t *testing.T){
 if err:=foundryhttp.ValidateEndpoint(CreateNoteEndpoint());err!=nil{t.Fatal(err)}
 if err:=foundryhttp.ValidateEndpoint(ListNotesEndpoint());err!=nil{t.Fatal(err)}
 if _,err:=HandleCreateNote(context.Background(),foundryhttp.Input[foundryhttp.NoPath,foundryhttp.NoQuery,CreateNoteRequest]{});!errors.Is(err,fault.Invalid){t.Fatal("unfinished endpoint succeeded",err)}
 if NoteStateDraft!="draft"||NoteStatePublished!="published"{t.Fatal("enum cases")}
 if err:=AuditMiddleware().Validate();err!=nil{t.Fatal(err)}
 if err:=validation.ValidateRule(SlugRule());err!=nil{t.Fatal(err)}
 if err:=NotePublishedTopic().Validate();err!=nil{t.Fatal(err)}
 if _,err:=NotePublishedTopic().Declare(IndexNoteListener());err!=nil{t.Fatal(err)}
 if err:=UpdateNotePolicy().Validate();err!=nil{t.Fatal(err)}
 if err:=NoteSharedNotification().Validate();err!=nil{t.Fatal(err)}
 if len(CreateNotes().SQL)!=1{t.Fatal("create-table migration has no SQL")}
}
`)
	if output, _, err := runFixtureGo(t, dir, "test", "-mod=readonly", "./..."); err != nil {
		t.Fatalf("fresh component scaffolds: %s %v", output, err)
	}
}

func TestComponentScaffoldOptionsAreValidatedFirst(t *testing.T) {
	t.Parallel()
	for _, options := range []ScaffoldOptions{
		{Kind: EndpointScaffold, Name: "Create", ID: "notes.create", Method: "TRACE", Path: "/notes"},
		{Kind: EndpointScaffold, Name: "Create", ID: "notes.create", Method: "POST", Path: "/notes/{id}"},
		{Kind: EndpointScaffold, Name: "Create", ID: "notes.create", Method: "POST", Path: "notes"},
		{Kind: EnumScaffold, Name: "State", Cases: []string{"Draft"}},
		{Kind: EnumScaffold, Name: "State", Cases: []string{"draft", "draft"}},
		{Kind: EnumScaffold, Name: "State"},
		{Kind: EnumScaffold, Name: "State", ID: "ignored", Cases: []string{"draft"}},
		{Kind: ListenerScaffold, Name: "Index", ID: "notes.index", Event: "lowercase"},
		{Kind: PolicyScaffold, Name: "Update", ID: "notes.update", Subject: "Member"},
		{Kind: MiddlewareScaffold, Name: "Audit", ID: "notes.audit", Path: "/ignored"},
		{Kind: MigrationScaffold, Name: "Create", ID: "notes.create", Origin: "app", Version: "v1", Create: "bad; table"},
		{Kind: RuleScaffold, Name: "Slug", ID: "notes.slug", Create: "notes"},
	} {
		if err := ValidateScaffold(options); err == nil {
			t.Fatalf("invalid scaffold options accepted: %+v", options)
		}
	}
}

func TestHTTPScaffoldsRejectFrameworkModuleBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, options := range []ScaffoldOptions{
		{Kind: EndpointScaffold, Name: "CreateNote", ID: "notes.create", Method: "POST", Path: "/notes"},
		{Kind: DTOScaffold, Name: "CreateNoteRequest", HTTP: "body"},
		{Kind: DTOScaffold, Name: "NoteResource", HTTP: "response", Role: "response"},
	} {
		t.Run(string(options.Kind)+options.Name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "go.mod", "module "+framework+"\n")
			write(t, dir, "source.go", "package sample\n")
			options.Dir = dir
			path, err := Scaffold(t.Context(), options)
			if path != "" || err == nil || !strings.Contains(err.Error(), "application module") {
				t.Fatal(path, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 2 {
				t.Fatalf("rejected scaffold left files: %v %v", entries, err)
			}
		})
	}
}

// Model queries quote the table name, so an unquoted name would create another
// table or be rejected as a reserved word.
func TestCreateTableScaffoldQuotesTheTableName(t *testing.T) {
	t.Parallel()
	for table, want := range map[string]string{
		"Notes":         `CREATE TABLE "Notes" (`,
		"order":         `CREATE TABLE "order" (`,
		"billing.order": `CREATE TABLE "billing"."order" (`,
	} {
		if got := createTableSQL(table); !strings.Contains(got, want) {
			t.Errorf("createTableSQL(%q) = %s, want %s", table, got, want)
		}
	}
}

// selectingRelease lists the fixture packages of a consumer that selects version.
func selectingRelease(version string) exportLister {
	return func(g *packageGraph, ctx context.Context, arguments []string, receive func(listedPackage)) error {
		return fixtureExports.list(g, ctx, arguments, func(pkg listedPackage) {
			if pkg.ImportPath == framework+"/value" {
				pkg.Module = &listedModule{Path: framework, Version: version}
			}
			receive(pkg)
		})
	}
}

func TestContractScaffoldRefusesAMismatchedToolBeforeWriting(t *testing.T) {
	t.Parallel()
	dir := fixture(t, "package sample\n")
	_, err := Scaffold(t.Context(), ScaffoldOptions{Dir: dir, Kind: EndpointScaffold, Name: "CreateNote", ID: "notes.create", Method: "POST", Path: "/notes", Framework: frameworkinfo.Build{Version: "v0.3.0"}, listExports: selectingRelease("v0.2.0")})
	if err == nil || !strings.Contains(err.Error(), "go tool foundry") {
		t.Fatalf("mismatched tool accepted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "create_note_request_dto.go")); !os.IsNotExist(err) {
		t.Fatalf("refused scaffold left its DTO file: %v", err)
	}
}
