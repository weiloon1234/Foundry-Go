package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/weiloon1234/Foundry-Go/deployment"
)

func TestMixedReleaseSelectedDescriptor(t *testing.T) {
	dir := t.TempDir()
	selected := filepath.Join(dir, "selected.json")
	t.Setenv(deployment.BindingsEnvironment, selected)
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	const legacy = `{"schema":1,"instance":"fixture","user":"fixture","env_file":"/fixture/app.env","work_dir":"/fixture/data"}`
	// The valid adjacent descriptor cannot satisfy a different explicit selection.
	adjacent := filepath.Join(dir, deployment.RuntimeDescriptor)
	if err := os.MkdirAll(filepath.Dir(adjacent), 0755); err != nil {
		t.Fatal(err)
	}
	write(adjacent, legacy)
	manifest := filepath.Join(dir, "manifest.json")
	write(manifest, `{"schema":1,"instance":"fixture"}`)
	if _, err := releaseBindingProbe(dir); err == nil {
		t.Fatal("accepted a missing selected descriptor")
	}
	for _, data := range []string{"{", `{"schema":1}`, `{"schema":2}`} {
		write(selected, data)
		if _, err := releaseBindingProbe(dir); err == nil {
			t.Fatal("accepted an invalid selected descriptor")
		}
	}
	write(selected, legacy)
	probe, err := releaseBindingProbe(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	write(manifest, `{"schema":2,"instance":"fixture"}`)
	if _, err := releaseBindingProbe(dir); err == nil {
		t.Fatal("schema-2 release accepted the schema-1 descriptor")
	}
}
