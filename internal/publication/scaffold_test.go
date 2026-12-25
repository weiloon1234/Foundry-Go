package publication

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestScaffoldCreationNeverReplacesRacingFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	input := Package{Dir: dir}
	const name = "add_records_migration.go"
	plan := Plan{Changes: map[string][]byte{name: []byte("package sample\n")}, Before: map[string]File{name: {}}, Scaffold: true}
	create, close, err := confinedCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer close()
	err = Publish(t.Context(), dir, []Write{{input, plan}}, nil, func(from, to string) error {
		if err := os.WriteFile(to, []byte("concurrent editor"), 0600); err != nil {
			return err
		}
		return create(from, to)
	})
	if err == nil {
		t.Fatal("racing target accepted")
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(data) != "concurrent editor" {
		t.Fatal("scaffolding replaced the racing target")
	}
}

func TestScaffoldJournalRecoveryAndCreationOnlyBoundary(t *testing.T) {
	t.Parallel()
	if !automaticRecovery {
		t.Skip("automatic recovery not implemented on this OS")
	}
	for _, scenario := range []string{"unpublished", "published", "edited"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			const name = "records_migration.go"
			data := []byte("package sample\n")
			plan := Plan{Changes: map[string][]byte{name: data}, Before: map[string]File{name: {}}, guards: []string{"."}, Scaffold: true}
			if err := prepareStaging(dir, plan); err != nil {
				t.Fatal(err)
			}
			if scenario != "unpublished" {
				create, close, err := confinedCreate(dir)
				if err != nil {
					t.Fatal(err)
				}
				err = create(filepath.Join(dir, LockName, stageName("new", name)), filepath.Join(dir, name))
				close()
				if err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "edited" {
				write(t, dir, name, "package edited\n")
			}
			report, err := Recover(t.Context(), dir)
			if scenario == "edited" {
				if err == nil {
					t.Fatal("recovery overwrote edited scaffold")
				}
				return
			}
			if err != nil || !report.Found || (scenario == "published" && !report.Kept) || (scenario == "unpublished" && !report.RolledBack) {
				t.Fatalf("recover %s: %+v %v", scenario, report, err)
			}
			if _, err := os.Stat(filepath.Join(dir, LockName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("recovery leaked staging")
			}
		})
	}
	for _, kind := range []string{"replace", "delete", "arbitrary-name", "multiple"} {
		log := journal{Version: 7, Guards: []string{"."}, Files: map[string]journalEntry{"records_migration.go": {After: State(File{true, []byte("package sample"), 0644})}}}
		entry := log.Files["records_migration.go"]
		switch kind {
		case "replace":
			entry.Before = entry.After
			log.Files["records_migration.go"] = entry
		case "delete":
			entry.Before = entry.After
			entry.After = FileState{}
			log.Files["records_migration.go"] = entry
		case "arbitrary-name":
			delete(log.Files, "records_migration.go")
			log.Files["main.go"] = entry
		case "multiple":
			log.Files["another_migration.go"] = entry
		}
		encoded, err := json.Marshal(log)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeJournal(encoded); err == nil {
			t.Fatalf("unsafe scaffold journal accepted: %s", kind)
		}
	}
}

func TestScaffoldJournalAcceptsOnlyNewScaffoldFiles(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"202610010001_admins-v2.create_migration.go", "_hidden_migration.go", ".hidden_migration.go"} {
		if scaffoldName.MatchString(name) != (name[0] != '_' && name[0] != '.') {
			t.Fatal("migration ID file name boundary changed", name)
		}
	}
	for _, kind := range []string{"model", "dto", "job", "command"} {
		name := "record_" + kind + ".go"
		entry := journalEntry{After: State(File{true, []byte("package sample\n"), 0644})}
		for _, version := range []int{1, 3, 7, 8} {
			log := journal{Version: version, Guards: []string{"."}, Files: map[string]journalEntry{name: entry}}
			data, _ := json.Marshal(log)
			_, err := decodeJournal(data)
			if (err == nil) != (version == 7) {
				t.Fatal("unsupported journal version or scaffold authority changed", version, kind, err)
			}
			log.Files[name] = journalEntry{Before: entry.After, After: entry.After}
			data, _ = json.Marshal(log)
			if _, err := decodeJournal(data); err == nil {
				t.Fatal("scaffold journal authorized overwrite")
			}
		}
		if !scaffoldName.MatchString(filepath.Base(name)) {
			t.Fatal("valid new scaffold rejected")
		}
	}
}
