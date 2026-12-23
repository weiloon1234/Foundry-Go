package console

import (
	"fmt"
	"io"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type requirement string

const (
	noServices         requirement = "none"
	filesOnly          requirement = "files"
	settingsOnly       requirement = "configuration"
	httpRuntime        requirement = "http"
	workerRuntime      requirement = "worker"
	schedulerRuntime   requirement = "scheduler"
	databaseRuntime    requirement = "selected-database"
	jobsRuntime        requirement = "jobs"
	maintenanceRuntime requirement = "maintenance"
	developmentTools   requirement = "development-tools"
)

// service reports a command that runs one service kernel until it is stopped.
func (r requirement) service() bool {
	return r == httpRuntime || r == workerRuntime || r == schedulerRuntime
}

type entry struct {
	name        cli.Name
	requires    requirement
	declaration cli.Declaration
	err         error
}

func command[A any](name cli.Name, summary string, requires requirement, decode cli.Decoder[A], run cli.Handler[A]) entry {
	var construct func(foundation.Resolver) (cli.Handler[A], error)
	if run != nil {
		construct = func(foundation.Resolver) (cli.Handler[A], error) { return run, nil }
	}
	return constructedCommand(name, summary, requires, decode, construct)
}

func constructedCommand[A any](name cli.Name, summary string, requires requirement, decode cli.Decoder[A], construct func(foundation.Resolver) (cli.Handler[A], error)) entry {
	definition := cli.Define(name, summary, decode)
	if requires.service() {
		definition = definition.AllowCheckStart()
	}
	declaration, err := definition.Declare(construct)
	return entry{name: definition.Name(), requires: requires, declaration: declaration, err: err}
}

type catalog struct {
	registry *cli.Registry
	entries  map[cli.Name]entry
}

func newCatalog(entries ...entry) (*catalog, error) {
	c := &catalog{entries: make(map[cli.Name]entry)}
	declarations := make([]cli.Declaration, 0, len(entries))
	for _, e := range entries {
		if e.err != nil {
			return nil, safeerror.Prefix(fmt.Sprintf("console command %q", string(e.name)), e.err)
		}
		if _, exists := c.entries[e.name]; exists {
			return nil, safeerror.NewFault(fault.Duplicate, "duplicate console command "+string(e.name))
		}
		c.entries[e.name] = e
		declarations = append(declarations, e.declaration)
	}
	var err error
	c.registry, err = cli.New(declarations...)
	return c, err
}

type commandInfo struct {
	cli.Description
	Requires requirement `json:"requires"`
}

func (c *catalog) descriptions() []commandInfo {
	result := make([]commandInfo, 0, len(c.entries))
	for _, d := range c.registry.Describe() {
		result = append(result, commandInfo{Description: d, Requires: c.entries[d.Name].requires})
	}
	return result
}

func (c *catalog) help(w io.Writer) error {
	for _, d := range c.descriptions() {
		if _, err := fmt.Fprintf(w, "%-20s %s\n", string(d.Name), d.Summary); err != nil {
			return err
		}
	}
	return nil
}
