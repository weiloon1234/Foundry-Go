// Emit what the program of a release prints for the deployment tools: status reports of registries with enabled and
// disabled features and of a history that a release does not fit, runs with a migration that failed, and the answers of
// a start check.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/foundation"
)

type target struct {
	Schema string `json:"schema"`
	migrate.StatusReport
}
type targetRun struct {
	Schema string `json:"schema"`
	migrate.RunResult
}
type report[T any] struct {
	Database string `json:"database"`
	Targets  []T    `json:"targets"`
}

func main() {
	feature := migrate.Definition{
		Key: migrate.Key{Origin: "feature", ID: "001"}, Version: "v1", SQL: []string{"CREATE TABLE records (id bigint)"},
	}
	changed := feature
	changed.SQL = []string{"CREATE TABLE changed (id bigint)"}
	enabled, disabled := registry(migrate.FeatureDefinitions(true, feature)), registry(migrate.FeatureDefinitions(false, feature))
	results := map[string]any{
		"enabled-only":     inspect(enabled, nil, false),
		"disabled-applied": inspect(disabled, applied(disabled), false),
		"disabled-pending": inspect(disabled, nil, false),
		"unknown-applied":  inspect(registry(nil), applied(enabled), true),
		"changed-applied":  inspect(registry([]migrate.Definition{changed}), applied(enabled), true),
		"refused-statement": stopped(applied(enabled), &migrate.Failure{
			Statement: 2, Code: database.QueryFailed, SQLState: "42P07", Condition: "duplicate_table",
		}),
		"code-of-a-trigger": stopped(nil, &migrate.Failure{Statement: 1, Code: database.QueryFailed}),
		"lost-commit":       stopped(nil, &migrate.Failure{Code: database.CommitUnknown}),
		"no-reason":         stopped(nil, nil),
		"can-start":         startCheck(foundation.Module{Name: "vision"}),
		"cannot-start":      startCheck(foundation.Module{Name: "vision", OnRegister: func(*foundation.Registrar) error { return errors.New("text-canary") }}),
		"panics":            startCheck(foundation.Module{Name: "vision", OnRegister: func(*foundation.Registrar) error { panic("text-canary") }}),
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
func inspect(registry *migrate.Registry, history []migrate.Applied, conflict bool) report[target] {
	inspected, err := registry.Inspect(history)
	if err != nil {
		panic(err)
	}
	if (inspected.Check() != nil) != conflict {
		panic("the status command ends in another way")
	}
	return report[target]{Database: "primary", Targets: []target{{Schema: "public", StatusReport: inspected.StatusReport()}}}
}

func stopped(earlier []migrate.Applied, failure *migrate.Failure) report[targetRun] {
	result := migrate.RunResult{Batch: 1, Applied: earlier, Interrupted: &migrate.Key{Origin: "app", ID: "0002_orders"}, Failure: failure}
	return report[targetRun]{Database: "primary", Targets: []targetRun{{Schema: "public", RunResult: result}}}
}

// startCheck asks a service command whether an application with this module can start.
func startCheck(module foundation.Module) json.RawMessage {
	arguments := func([]string, io.Writer) (struct{}, error) { return struct{}{}, nil }
	serve, err := cli.Define("serve", "Run the service", arguments).AllowCheckStart().Declare(
		func(foundation.Resolver) (cli.Handler[struct{}], error) {
			return func(ctx context.Context, _ struct{}, _ cli.Streams) error {
				app, err := foundation.NewBuilder().Register(module).Build(ctx)
				if err != nil {
					return err
				}
				return app.Start(ctx)
			}, nil
		})
	if err != nil {
		panic(err)
	}
	commands, err := cli.New(serve)
	if err != nil {
		panic(err)
	}
	invocation, err := commands.Parse([]string{cli.CheckStart, "serve"}, io.Discard)
	if err != nil {
		panic(err)
	}
	var answer bytes.Buffer
	// The command also ends with an error when the application cannot start.
	_ = invocation.Run(context.Background(), nil, cli.Streams{In: strings.NewReader(""), Out: &answer, Err: io.Discard})
	return answer.Bytes()
}
