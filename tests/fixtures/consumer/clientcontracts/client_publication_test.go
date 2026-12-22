package clientcontracts_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/typescript"
)

const currentContractCohort = "testdata/current-contracts"

var contractCohorts = []string{"client", "reporting", "work"}

func TestPublishClientContracts(t *testing.T) {
	if os.Getenv("FOUNDRY_PUBLISH_CLIENT_CONTRACTS") != "1" {
		t.Skip("explicit make publish-client-contracts only")
	}
	pending, err := os.MkdirTemp("testdata", ".client-publication-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(pending)
	for _, name := range contractCohorts {
		cohortDir := filepath.Join(pending, name)
		if err := os.Mkdir(cohortDir, 0755); err != nil {
			t.Fatal(err)
		}
		source, selections := contractBaselineSource(t, name)
		options := typescript.Options{
			Dir:      cohortDir,
			Prefix:   "contracts",
			OpenAPI:  openapi.Options{Title: "Consumer", APIVersion: "1"},
			Surfaces: selections,
		}
		if _, err := typescript.Generate(t.Context(), source, options); err != nil {
			t.Fatal(err)
		}
		options.Check = true
		if _, err := typescript.Generate(t.Context(), source, options); err != nil {
			t.Fatal(err)
		}
		manifestPath := filepath.Join(cohortDir, ".foundry-gen.json")
		manifestData, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		checkOwnershipHashes(t, cohortDir, manifestData)
	}

	target := currentContractCohort
	if _, err := os.Stat(target); err == nil {
		backup, err := os.MkdirTemp("testdata", ".current-contracts-backup-")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(backup); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(target, backup); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(pending, target); err != nil {
			_ = os.Rename(backup, target)
			t.Fatal(err)
		}
		_ = os.RemoveAll(backup)
	} else if os.IsNotExist(err) {
		if err := os.Rename(pending, target); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Fatal(err)
	}
}

func validateOwnershipHashes(dir string, data []byte) error {
	var ownership struct {
		Version int               `json:"version"`
		Files   map[string]string `json:"files"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&ownership); err != nil {
		return err
	}
	if ownership.Version != 2 {
		return fmt.Errorf("unexpected ownership version: %d", ownership.Version)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*_foundry.gen.*"))
	if err != nil {
		return err
	}
	if len(ownership.Files) != len(files) {
		return fmt.Errorf("ownership manifest file count mismatch: got %d, want %d", len(ownership.Files), len(files))
	}
	for _, file := range files {
		name := filepath.Base(file)
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		expectedHash := artifactHash(data)
		if ownership.Files[name] != expectedHash {
			return fmt.Errorf("ownership hash mismatch for %s: manifest %s, file %s", name, ownership.Files[name], expectedHash)
		}
	}
	return nil
}

func checkOwnershipHashes(t *testing.T, dir string, data []byte) {
	t.Helper()
	if err := validateOwnershipHashes(dir, data); err != nil {
		t.Fatal(err)
	}
}

func artifactNames(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*_foundry.gen.*"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{".foundry-gen.json"}
	for _, file := range files {
		names = append(names, filepath.Base(file))
	}
	slices.Sort(names)
	return names
}
func artifactHash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
