package generate

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func migrationScaffold(dir string) ScaffoldOptions {
	return ScaffoldOptions{Dir: dir, Kind: MigrationScaffold, Name: "AddRecords", ID: "202609110001_add_records", Origin: "app", Version: "v0.1.0"}
}

func TestScaffoldsCompileAndRemainConsumerOwned(t *testing.T) {
	t.Parallel()
	dir := fixture(t, "package sample\n")
	options := migrationScaffold(dir)
	path, err := scaffoldFixture(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "202609110001_add_records_migration.go" {
		t.Fatalf("unexpected scaffold filename: %s", path)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(first), generatedHeader) {
		t.Fatal("handwritten scaffold marked generator-owned")
	}
	if !strings.Contains(string(first), "Down:     []string{}") {
		t.Fatal("migration scaffold omits its optional Down SQL")
	}
	secondDir := fixture(t, "package sample\n")
	secondPath, err := scaffoldFixture(t.Context(), migrationScaffold(secondDir))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(secondPath)
	if err != nil || string(first) != string(second) {
		t.Fatal("explicit scaffold options produced nondeterministic output")
	}
	if _, err := scaffoldFixture(t.Context(), ScaffoldOptions{Dir: dir, Kind: SeederScaffold, Name: "SeedRegions", ID: "app.regions"}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "scaffolds_test.go", `package sample
import (
 "testing"
 "errors"
 "github.com/weiloon1234/Foundry-Go/database/migrate"
 "github.com/weiloon1234/Foundry-Go/database/seed"
 "github.com/weiloon1234/Foundry-Go/fault"
)
func TestUnfinishedDefinitionsFail(t *testing.T) {
 if _, err := migrate.New(AddRecords()); !errors.Is(err, fault.Invalid) { t.Fatal("empty migration silently accepted") }
 definition := SeedRegions()
 if _, err := seed.New(definition); err != nil { t.Fatal(err) }
 if err := definition.Run(t.Context(), nil); !errors.Is(err, fault.Invalid) { t.Fatal("unfinished seeder silently succeeded") }
}
`)
	if output, _, err := runFixtureGo(t, dir, "test", "-mod=readonly", "./..."); err != nil {
		t.Fatalf("independent scaffold consumer: %s %v", output, err)
	}
	edited := strings.Replace(string(first), "SQL:      []string{}", `SQL:      []string{"CREATE TABLE records (id bigint PRIMARY KEY)"}`, 1)
	if edited == string(first) {
		t.Fatal("test did not implement the scaffold")
	}
	write(t, dir, filepath.Base(path), edited)
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != edited || len(generatedSnapshot(t, dir)) != 0 {
		t.Fatal("generator changed or took ownership of handwritten scaffolds")
	}
	if _, err := scaffoldFixture(t.Context(), options); err == nil {
		t.Fatal("scaffolding overwrote an existing file")
	}
	current, _ = os.ReadFile(path)
	if string(current) != edited {
		t.Fatal("repeated scaffold altered user implementation")
	}
}

func TestScaffoldValidatesNamesPackageAndGenerationBeforePublication(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"invalid-name", "private", "path", "id", "origin", "version", "kind", "seeder-origin", "symbol", "symlink", "canceled", "stale"} {
		t.Run(kind, func(t *testing.T) {
			dir := fixture(t, "package sample\n")
			options := migrationScaffold(dir)
			ctx := t.Context()
			switch kind {
			case "invalid-name":
				options.Name = "not-a-go-name"
			case "private":
				options.Name = "hidden"
			case "path":
				options.Name = "../Escaped"
			case "id":
				options.ID = "bad id"
			case "origin":
				options.Origin = "bad origin"
			case "version":
				options.Version = ""
			case "kind":
				options.Kind = "unknown"
			case "seeder-origin":
				options.Kind = SeederScaffold
			case "symbol":
				write(t, dir, "other.go", "package sample\nconst AddRecordsID = 1\n")
			case "symlink":
				outside := filepath.Join(t.TempDir(), "important.go")
				if err := os.WriteFile(outside, []byte("preserve"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(dir, "202609110001_add_records_migration.go")); err != nil {
					t.Fatal(err)
				}
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "stale":
				write(t, dir, "models.go", sampleSource)
			}
			before, err := goSourceNames(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := scaffoldFixture(ctx, options); err == nil {
				t.Fatal("invalid scaffold accepted")
			}
			after, err := goSourceNames(dir)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("failed scaffold published source")
			}
		})
	}
}

// A project can refuse prose comments in its handwritten Go, and it owns a
// scaffolded file from the first moment. So a scaffold carries only directives
// and the slot field comments that generation copies to the model's handles.
func TestScaffoldsCarryNoProseComments(t *testing.T) {
	t.Parallel()
	covered := make(map[ScaffoldKind]bool)
	for _, options := range []ScaffoldOptions{
		{Kind: ModelScaffold, Name: "Widget", Table: "widgets"},
		{Kind: ModelScaffold, Name: "Article", Table: "articles", Translated: []string{"Title"}, Attachment: []string{"Logo"}, Attachments: []string{"Gallery"}, Metadata: []string{"SEO"}, Disk: "public"},
		{Kind: DTOScaffold, Name: "Note"},
		{Kind: DTOScaffold, Name: "NoteError", HTTP: "error"},
		{Kind: EndpointScaffold, Name: "CreateNote", ID: "notes.create", Method: "POST", Path: "/notes"},
		{Kind: EndpointScaffold, Name: "ListNotes", ID: "notes.list", Method: "GET", Path: "/notes", Access: "guarded", Actor: "Member"},
		{Kind: EnumScaffold, Name: "NoteState", Cases: []string{"draft"}},
		{Kind: JobScaffold, Name: "DeliverNote", ID: "notes.deliver", Queue: "default"},
		{Kind: CommandScaffold, Name: "InspectNotes", ID: "notes.inspect"},
		{Kind: EventScaffold, Name: "NotePublished", ID: "notes.published"},
		{Kind: ListenerScaffold, Name: "IndexNote", ID: "notes.index", Event: "NotePublished"},
		{Kind: PolicyScaffold, Name: "UpdateNote", ID: "notes.update", Subject: "Member", Resource: "Note"},
		{Kind: MiddlewareScaffold, Name: "Audit", ID: "notes.audit"},
		{Kind: RuleScaffold, Name: "Slug", ID: "notes.slug"},
		{Kind: NotificationScaffold, Name: "NoteShared", ID: "notes.shared"},
		{Kind: MigrationScaffold, Name: "CreateNotes", ID: "notes.create_table", Origin: "app", Version: "v1.0.0", Create: "notes"},
		{Kind: SeederScaffold, Name: "DemoNotes", ID: "notes.demo"},
	} {
		covered[options.Kind] = true
		if err := ValidateScaffold(options); err != nil {
			t.Fatal(options.Kind, err)
		}
		data, err := renderScaffold("sample", options)
		if err != nil {
			t.Fatal(options.Kind, err)
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, string(options.Kind)+".go", data, parser.ParseComments)
		if err != nil {
			t.Fatal(options.Kind, err)
		}
		copied := make(map[*ast.CommentGroup]bool)
		for _, spec := range modelTypeSpecs([]source{{syntax: file}}) {
			for _, field := range spec.Type.(*ast.StructType).Fields.List {
				copied[field.Doc] = true
			}
		}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				if _, directive := directiveComment(comment.Text); !directive && !copied[group] {
					t.Errorf("%s: %s", set.Position(comment.Pos()), comment.Text)
				}
			}
		}
	}
	for _, kind := range ScaffoldKinds() {
		if !covered[kind] {
			t.Errorf("no example of the %s scaffold is checked", kind)
		}
	}
}
