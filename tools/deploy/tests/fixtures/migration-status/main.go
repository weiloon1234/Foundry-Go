// Emit status snapshots from registries with enabled and disabled features, and of a history that a release does not fit.
package main

import (
	"encoding/json"
	"os"
	"time"

	"github.com/weiloon1234/Foundry-Go/database/migrate"
)

type target struct {
	Schema string `json:"schema"`
	migrate.StatusReport
}
type status struct {
	Database string   `json:"database"`
	Targets  []target `json:"targets"`
}

func main() {
	feature := migrate.Definition{
		Key: migrate.Key{Origin: "feature", ID: "001"}, Version: "v1", SQL: []string{"CREATE TABLE records (id bigint)"},
	}
	changed := feature
	changed.SQL = []string{"CREATE TABLE changed (id bigint)"}
	enabled, disabled := registry(migrate.FeatureDefinitions(true, feature)), registry(migrate.FeatureDefinitions(false, feature))
	results := map[string]status{
		"enabled-only":     inspect(enabled, nil, false),
		"disabled-applied": inspect(disabled, applied(disabled), false),
		"disabled-pending": inspect(disabled, nil, false),
		"unknown-applied":  inspect(registry(nil), applied(enabled), true),
		"changed-applied":  inspect(registry([]migrate.Definition{changed}), applied(enabled), true),
	}
	if err := json.NewEncoder(os.Stdout).Encode(results); err != nil {
		panic(err)
	}
}

func registry(definitions []migrate.Definition) *migrate.Registry {
	registry, err := migrate.New(definitions...)
	if err != nil {
		panic(err)
	}
	return registry
}

func applied(registry *migrate.Registry) []migrate.Applied {
	entry := registry.Entries()[0]
	return []migrate.Applied{{Key: entry.Key, Version: entry.Version, Checksum: entry.Checksum, Batch: 1, AppliedAt: time.Unix(1, 0)}}
}

// inspect proves the outcome of the status command too: after a report with a conflict it ends with a failure.
func inspect(registry *migrate.Registry, history []migrate.Applied, conflict bool) status {
	report, err := registry.Inspect(history)
	if err != nil {
		panic(err)
	}
	if (report.Check() != nil) != conflict {
		panic("the status command ends in another way")
	}
	return status{Database: "primary", Targets: []target{{Schema: "public", StatusReport: report.StatusReport()}}}
}
