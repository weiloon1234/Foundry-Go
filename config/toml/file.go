package toml

import (
	"os"

	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/regularfile"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// LoadFile reads and closes one bounded TOML file, then applies environment and
// typed overrides through the existing schema. Previously supplied file layers
// precede this file. An empty Options.Name uses the safe label "configuration";
// paths and file contents never enter normal error messages or provenance.
// Regular files are required. This helper does not load a .env file on its own
// (inputs.EnvFile still applies) and does not alter os.Environ.
func LoadFile[T any](path string, schema *config.Schema[T], defaults T, inputs config.Inputs[T], options Options) (T, config.Report, error) {
	fail := func(cause error) (T, config.Report, error) {
		message := "cannot load TOML configuration file"
		if _, owned := safeerror.OwnedMessage(cause); !owned {
			message += ": " + regularfile.Reason(cause)
		}
		return *new(T), config.Report{}, safeerror.Retain(cause, safeerror.WrapFault(fault.Invalid, message, cause))
	}
	if schema == nil || path == "" {
		return fail(safeerror.NewFault(fault.Invalid, "configuration file requires a path and schema"))
	}
	info, err := os.Stat(path)
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() {
		return fail(safeerror.NewFault(fault.Invalid, "configuration input must be a regular file"))
	}
	file, err := os.Open(path)
	if err != nil {
		return fail(err)
	}
	// Recheck the opened descriptor; a replaced path must not masquerade as the
	// regular file inspected above. Configuration paths are operator controlled.
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fail(safeerror.Join("operation failed", err, file.Close(), safeerror.NewFault(fault.Invalid, "configuration input must be a regular file")))
	}
	if options.Name == "" {
		options.Name = "configuration"
	}
	layer, decodeErr := Decode(file, schema, options)
	if err := safeerror.Join("operation failed", decodeErr, file.Close()); err != nil {
		return fail(err)
	}
	inputs.Files = append(append([]config.Values(nil), inputs.Files...), layer)
	return schema.Load(defaults, inputs)
}
