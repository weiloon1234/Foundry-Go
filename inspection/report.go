// Package inspection collects feature-owned declarations and configuration
// provenance. It never resolves services, starts kernels or reads setting values.
package inspection

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/clidiag"
	"io"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/extensions/slots"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

// Sources borrows actual assembled registries or pure declarations. Builder
// inspection runs repeatable Register callbacks, never constructors or Boot.
// Supply either a job registry or its already assembled dispatcher, not both.
type Sources struct {
	// Builder supplies the providers, plugins and contributions in Report.Assembly; nil leaves Assembly empty.
	Builder *foundation.Builder
	// HTTP supplies the routes; nil leaves Report.Routes empty.
	HTTP *foundryhttp.Router
	// Jobs is the job registry to describe. Leave it nil when Dispatcher is set; Collect refuses both together.
	Jobs *jobs.Registry
	// Dispatcher is an assembled job dispatcher whose registry is described in place of Jobs.
	Dispatcher *jobs.Dispatcher
	// Schedules is the schedule registry to describe; nil leaves Report.Schedules empty.
	Schedules *schedule.Registry
	// Commands is the CLI registry to describe. A collector given to Command can set it to the registry that holds that
	// command, so the commands are not declared twice.
	Commands *cli.Registry
	// Contracts is a built contract manifest copied into Report.Contracts; nil leaves that empty. An uninitialized
	// manifest is refused.
	Contracts *manifest.Manifest
	// Configuration holds the provenance reports from configuration loading. A setting name that appears twice is
	// refused with fault.Duplicate.
	Configuration []config.Report
	// Models lists handwritten model extension declarations, constructed with
	// slots.DeclareORM.
	Models []slots.Declaration
}

// Report contains inspection data for application assembly and registered declarations.
type Report struct {
	// Assembly lists the providers, plugins and contributions of Sources.Builder; it is empty without a builder.
	Assembly foundation.Inspection `json:"assembly"`
	// Routes lists the routes of Sources.HTTP, sorted by route ID.
	Routes []foundryhttp.RouteInfo `json:"routes"`
	// Jobs lists each declared job with its version, payload type and policy, sorted by name and version.
	Jobs []jobs.Description `json:"jobs"`
	// Schedules lists each declared schedule with its timing and options, sorted by ID.
	Schedules []schedule.Description `json:"schedules"`
	// Commands lists the declared CLI commands, sorted by name.
	Commands []cli.Description `json:"commands"`
	// Configuration lists each setting name with its source and secret marker, sorted by name. It holds no values.
	Configuration []config.Entry `json:"configuration"`
	// Contracts is the document of Sources.Contracts, nil when no manifest was supplied.
	Contracts *manifest.Document `json:"contracts,omitempty"`
	// Extensions lists the owner and slots of each declaration in Sources.Models, sorted by owner name.
	Extensions []slots.Description `json:"extensions"`
}

// Collect returns owned snapshots using each feature's existing metadata API.
// It performs no database, queue, lease, HTTP or credential issuance operation.
func Collect(ctx context.Context, sources Sources) (Report, error) {
	var result Report
	if ctx == nil || sources.Jobs != nil && sources.Dispatcher != nil {
		return result, safeerror.NewFault(fault.Invalid, "inspection requires a context and unambiguous job source")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if sources.Builder != nil {
		assembly, err := sources.Builder.Inspect(ctx)
		if err != nil {
			return Report{}, err
		}
		result.Assembly = assembly
	}
	result.Routes = sources.HTTP.Routes()
	result.Jobs = sources.Jobs.Describe()
	if sources.Dispatcher != nil {
		result.Jobs = sources.Dispatcher.Describe()
	}
	result.Schedules = sources.Schedules.Describe()
	result.Commands = sources.Commands.Describe()
	if sources.Contracts != nil {
		document, err := sources.Contracts.Snapshot()
		if err != nil {
			return Report{}, err
		}
		result.Contracts = &document
	}
	seen := make(map[string]bool)
	for _, report := range sources.Configuration {
		for _, entry := range report.Entries() {
			if seen[entry.Name] {
				return Report{}, safeerror.NewFault(fault.Duplicate, "configuration provenance name is repeated; retain its namespace")
			}
			seen[entry.Name] = true
			result.Configuration = append(result.Configuration, entry)
		}
	}
	slices.SortFunc(result.Configuration, func(a, b config.Entry) int { return strings.Compare(a.Name, b.Name) })
	for _, declaration := range sources.Models {
		if err := declaration.Validate(); err != nil {
			return Report{}, err
		}
		result.Extensions = append(result.Extensions, declaration.Describe())
	}
	slices.SortFunc(result.Extensions, func(a, b slots.Description) int { return strings.Compare(string(a.Owner.Name), string(b.Owner.Name)) })
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	return result, nil
}

// Section selects an inspection report section.
type Section string

const (
	// All writes the whole report.
	All Section = "all"
	// Routes writes only Report.Routes.
	Routes Section = "routes"
	// Jobs writes only Report.Jobs.
	Jobs Section = "jobs"
	// Schedules writes only Report.Schedules.
	Schedules Section = "schedules"
	// Plugins writes the plugin manifests in Report.Assembly, which are collected only with Sources.Builder.
	Plugins Section = "plugins"
	// Commands writes only Report.Commands.
	Commands Section = "commands"
	// Configuration writes setting names, sources and secret markers, never values.
	Configuration Section = "configuration"
	// Contracts writes the contract document, which is null when no manifest was supplied.
	Contracts Section = "contracts"
	// Extensions writes the model extension declarations.
	Extensions Section = "extensions"
)

// Format selects the inspection output encoding.
type Format string

const (
	// JSON writes the selected section as compact JSON on one line.
	JSON Format = "json"
	// Text writes the selected section as indented JSON, not as a table. Command uses it unless --format says otherwise.
	Text Format = "text"
)

// Arguments selects the inspection section and output format.
type Arguments struct {
	// Section is the report section to write. Validate refuses the zero value; Command defaults it to All.
	Section Section
	// Format is the output encoding. Validate refuses the zero value; Command defaults it to Text.
	Format Format
}

// Validate validates the requested section and output format, returning usage errors for
// unsupported values.
func (a Arguments) Validate() error {
	switch a.Section {
	case All, Routes, Jobs, Schedules, Plugins, Commands, Configuration, Contracts, Extensions:
	default:
		return clidiag.Usage("unknown inspection section")
	}
	if a.Format != JSON && a.Format != Text {
		return clidiag.Usage("inspection format must be json or text")
	}
	return nil
}

// Write selects an existing owned metadata section. Text uses indented JSON so
// typed policy details remain visible; JSON uses compact machine-readable JSON.
// Configuration sections contain provenance names and secret markers, no values.
func Write(ctx context.Context, output io.Writer, report Report, arguments Arguments) error {
	if ctx == nil || output == nil {
		return safeerror.NewFault(fault.Invalid, "inspection output requires a context and writer")
	}
	if err := arguments.Validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var selected any
	switch arguments.Section {
	case All:
		selected = report
	case Routes:
		selected = report.Routes
	case Jobs:
		selected = report.Jobs
	case Schedules:
		selected = report.Schedules
	case Plugins:
		selected = report.Assembly.Plugins
	case Commands:
		selected = report.Commands
	case Configuration:
		selected = report.Configuration
	case Contracts:
		selected = report.Contracts
	case Extensions:
		selected = report.Extensions
	}
	return callback.Isolated("write declaration inspection", func() error {
		encoder := json.NewEncoder(output)
		if arguments.Format == Text {
			encoder.SetIndent("", "  ")
		}
		if err := encoder.Encode(selected); err != nil {
			return err
		}
		return ctx.Err()
	})
}

// Format writes a fixed label without exposing application declarations.
func (Report) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte("application declaration inspection"))
}
