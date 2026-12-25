package generate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
)

const relationModels = `package sample

import "github.com/weiloon1234/Foundry-Go/model"

//foundry:model table=runs var=Runs key=ID
type Run struct {
	ID model.ID[Run]
}

// Answer keeps this comment and its spacing.
//
//foundry:model table=answers var=Answers key=ID
type Answer struct {
	ID    model.ID[Answer]
	RunID model.ID[Run]
	Label string
}
`

func TestRelationsAreAddedToModelAndLinks(t *testing.T) {
	t.Parallel()
	dir := fixture(t, relationModels)
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	add := func(options RelationOptions) {
		t.Helper()
		options.Dir, options.listExports = dir, fixtureExports.list
		if _, err := AddRelation(t.Context(), options); err != nil {
			t.Fatal(options.Name, err)
		}
		if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
			t.Fatal(options.Name, err)
		}
	}
	add(RelationOptions{Name: "Answer.Run", BelongsTo: "Run", Key: "RunID"})
	add(RelationOptions{Name: "Run.Answers", HasMany: "Answer", Key: "RunID"})
	// A second entry joins the existing declaration.
	add(RelationOptions{Name: "Run.Retries", HasMany: "Answer", Key: "RunID"})
	data, err := os.ReadFile(filepath.Join(dir, "models.go"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	for _, want := range []string{
		"// Answer keeps this comment and its spacing.\n",
		"relation.One[Run]",
		"relation.Many[Answer]",
		"var AnswerLinks = struct {",
		"orm.BelongsToOf(Answers.Run, Answers.RunID, Runs.Key())",
		"orm.HasManyOf(Runs.Answers, Runs.Key(), Answers.RunID)",
		"orm.HasManyOf(Runs.Retries, Runs.Key(), Answers.RunID)",
	} {
		if !strings.Contains(source, want) {
			t.Fatal("missing", want, source)
		}
	}
	if strings.Count(source, "var RunLinks") != 1 {
		t.Fatal("links declared twice", source)
	}
	if strings.Count(source, "\n// ") != 1 {
		t.Fatal("the added relations carry prose comments", source)
	}
}

func TestRelationKeepsSingleLineLinks(t *testing.T) {
	t.Parallel()
	dir := fixture(t, relationModels)
	write(t, dir, "links.go", "package sample\n\nimport \"github.com/weiloon1234/Foundry-Go/database/orm\"\n\nvar RunLinks = struct{}{}\n\nvar _ orm.CheckedTable\n")
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Run.First", "Run.Second"} {
		paths, err := AddRelation(t.Context(), RelationOptions{Dir: dir, Name: name, HasMany: "Answer", Key: "RunID", listExports: fixtureExports.list})
		if err != nil || len(paths) != 2 {
			t.Fatal(name, paths, err)
		}
		if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
			t.Fatal(name, err)
		}
	}
}

func TestRelationRefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	dir := fixture(t, relationModels)
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "models.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		options RelationOptions
		message string
	}{
		{RelationOptions{Name: "Missing.Run", BelongsTo: "Run", Key: "RunID"}, "Missing"},
		{RelationOptions{Name: "Answer.Run", BelongsTo: "Missing", Key: "RunID"}, "Missing"},
		{RelationOptions{Name: "Answer.Run", BelongsTo: "Run", Key: "Absent"}, "Answer.Absent"},
		{RelationOptions{Name: "Answer.Run", BelongsTo: "Run", Key: "Label"}, "key types differ"},
		{RelationOptions{Name: "Run.Answers", HasMany: "Answer", Key: "Label"}, "key types differ"},
		{RelationOptions{Name: "Answer.Label", BelongsTo: "Run", Key: "RunID"}, "already exists"},
	} {
		test.options.Dir, test.options.listExports = dir, fixtureExports.list
		if _, err := AddRelation(t.Context(), test.options); err == nil || !strings.Contains(err.Error(), test.message) {
			t.Fatal(test.options.Name, err)
		}
		after, err := os.ReadFile(filepath.Join(dir, "models.go"))
		if err != nil || string(after) != string(before) {
			t.Fatal("refusal changed the source", test.options.Name, err)
		}
	}
}

func TestRelationRefusesAMismatchedToolBeforeWriting(t *testing.T) {
	t.Parallel()
	dir := fixture(t, relationModels)
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	_, err := AddRelation(t.Context(), RelationOptions{Dir: dir, Name: "Answer.Run", BelongsTo: "Run", Key: "RunID", Framework: frameworkinfo.Build{Version: "v0.3.0"}, listExports: selectingRelease("v0.2.0")})
	if err == nil || !strings.Contains(err.Error(), "go tool foundry") {
		t.Fatalf("mismatched tool accepted: %v", err)
	}
	if source, err := os.ReadFile(filepath.Join(dir, "models.go")); err != nil || string(source) != relationModels {
		t.Fatal("refusal changed the source", err)
	}
}

func TestGuardedEndpointScaffold(t *testing.T) {
	t.Parallel()
	dir := fixture(t, "package sample\n\n// Member signs in.\ntype Member struct{ ID string }\n")
	options := ScaffoldOptions{Dir: dir, Kind: EndpointScaffold, Name: "CreateNote", ID: "notes.create", Method: "POST", Path: "/notes", Access: "guarded", Actor: "Absent"}
	if _, err := scaffoldFixture(t.Context(), options); err == nil || !strings.Contains(err.Error(), "Absent") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "create_note_request_dto.go")); !os.IsNotExist(err) {
		t.Fatal("refusal wrote a contract", err)
	}
	options.Actor = "Member"
	path, err := scaffoldFixture(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"foundryhttp.Guarded", "foundryhttp.GuardBinding[Member]", "foundryhttp.Authenticated(endpoint, binding, access)", "actor Member"} {
		if !strings.Contains(string(data), want) {
			t.Fatal("missing", want)
		}
	}
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
}

func TestEndpointAccessOptions(t *testing.T) {
	t.Parallel()
	base := ScaffoldOptions{Kind: EndpointScaffold, Name: "Create", ID: "notes.create", Method: "POST", Path: "/notes"}
	for _, test := range []struct {
		access, actor string
		valid         bool
	}{
		{"", "", true},
		{"public", "", true},
		{"guarded", "Member", true},
		{"guarded", "example.com/app/models.Member", true},
		{"guarded", "", false},
		{"guarded", "member", false},
		{"guarded", ".Member", false},
		{"guarded", "-x.Member", false},
		{"public", "Member", false},
		{"", "Member", false},
		{"private", "", false},
	} {
		options := base
		options.Access, options.Actor = test.access, test.actor
		if err := ValidateScaffold(options); (err == nil) != test.valid {
			t.Fatal(test.access, test.actor, err)
		}
	}
	if err := ValidateScaffold(ScaffoldOptions{Kind: MiddlewareScaffold, Name: "Audit", ID: "notes.audit", Access: "guarded"}); err == nil {
		t.Fatal("--access accepted for another kind")
	}
}

func TestRelationUsesADeclaredKeyMember(t *testing.T) {
	t.Parallel()
	dir := fixture(t, strings.Replace(relationModels, "ID model.ID[Run]\n", "ID model.ID[Run] `foundry:\"member=ID\"`\n", 1))
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := AddRelation(t.Context(), RelationOptions{Dir: dir, Name: "Answer.Run", BelongsTo: "Run", Key: "RunID", listExports: fixtureExports.list}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "models.go"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "orm.BelongsToOf(Answers.Run, Answers.RunID, Runs.ID)"; !strings.Contains(string(data), want) {
		t.Fatal("missing", want, string(data))
	}
}
