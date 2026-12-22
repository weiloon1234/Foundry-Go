// Package extensioncommand shares the model-extension maintenance command
// grammar and bounded page output. Orphan inspection is read-only; re-scoping
// writes only with an explicit --apply. Feature commands borrow managers.
package extensioncommand

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/extensionmaintenance"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type Options struct {
	owner      extensions.OwnerName
	pageSize   int
	json       bool
	rescope    bool
	apply      bool
	undeclared bool
}

// Rescope reports whether the parsed command is the re-scope maintenance form.
func (o Options) Rescope() bool { return o.rescope }

// Undeclared reports whether the parsed command lists undeclared stored names.
func (o Options) Undeclared() bool { return o.undeclared }

// Parse accepts only the read-only orphan and undeclared-name inspection forms.
func Parse(name string, args []string, help io.Writer) (Options, error) {
	return parse(name, args, help, false)
}

// ParseMaintenance also accepts the re-scope form for features that support it.
func ParseMaintenance(name string, args []string, help io.Writer) (Options, error) {
	return parse(name, args, help, true)
}
func parse(name string, args []string, help io.Writer, maintenance bool) (Options, error) {
	usage := "usage: " + name + " orphans --owner name [--page-size 100] [--format text|json]"
	usage += "\n       " + name + " undeclared --owner name [--format text|json]"
	if maintenance {
		usage += "\n       " + name + " rescope --owner name [--page-size 100] [--format text|json] [--apply]"
	}
	if help == nil || !identifier.Semantic(name) {
		return Options{}, safeerror.NewFault(fault.Invalid, usage)
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, err := io.WriteString(help, usage+"\n")
		return Options{}, safeerror.Join("operation failed", flag.ErrHelp, err)
	}
	if len(args) < 2 || args[0] != name || args[1] != "orphans" && args[1] != "undeclared" && (!maintenance || args[1] != "rescope") {
		return Options{}, safeerror.NewFault(fault.Invalid, usage)
	}
	rescope, undeclared := args[1] == "rescope", args[1] == "undeclared"
	flags := flag.NewFlagSet(name+" "+args[1], flag.ContinueOnError)
	flags.SetOutput(help)
	owner := flags.String("owner", "", "registered model owner")
	size := new(int)
	*size = 100
	if !undeclared {
		size = flags.Int("page-size", 100, "rows inspected per query")
	}
	format := flags.String("format", "text", "text or json")
	var apply *bool
	if rescope {
		apply = flags.Bool("apply", false, "move stale rows into the owner's current scope")
	}
	if err := flags.Parse(args[2:]); err != nil {
		return Options{}, err
	}
	if flags.NArg() != 0 || !identifier.Semantic(*owner) || *size < 1 || *size > 1000 || *format != "text" && *format != "json" {
		return Options{}, safeerror.NewFault(fault.Invalid, usage)
	}
	return Options{owner: extensions.OwnerName(*owner), pageSize: *size, json: *format == "json", rescope: rescope, apply: apply != nil && *apply, undeclared: undeclared}, nil
}

// RunUndeclared prints stored names of the owner's scope that no current
// registration declares, one per line, and a final "(truncated)" marker, which
// no stored name can equal, when the bounded read stopped early. It reads
// names only and modifies nothing.
func RunUndeclared(ctx context.Context, options Options, out io.Writer, inspect func(context.Context, extensions.OwnerName) (extensionmaintenance.Undeclared, error)) error {
	if ctx == nil || out == nil || options.owner == "" || !options.undeclared || inspect == nil {
		return safeerror.NewFault(fault.Invalid, "uninitialized model extension undeclared-name command")
	}
	return callback.Isolated("model extension undeclared-name command", func() error {
		report, err := inspect(ctx, options.owner)
		if err != nil {
			return err
		}
		if options.json {
			return json.NewEncoder(out).Encode(report)
		}
		for _, name := range report.Names {
			if _, err := fmt.Fprintln(out, name); err != nil {
				return err
			}
		}
		if report.Truncated {
			_, err = fmt.Fprintln(out, "(truncated)")
		}
		return err
	})
}

// RunRescope pages through stale rows, moving them only for --apply. Output
// contains opaque row keys only; rows left in place are listed with a
// "conflict", "missing" (subject no longer exists) or "undeclared" (recorded
// under a model the owner does not declare) marker.
func RunRescope(ctx context.Context, options Options, out io.Writer, rescope func(context.Context, extensions.OwnerName, extensionmaintenance.Cursor, int, bool) (extensionmaintenance.RescopePage, error)) error {
	if ctx == nil || out == nil || options.owner == "" || options.pageSize < 1 || !options.rescope || rescope == nil {
		return safeerror.NewFault(fault.Invalid, "uninitialized model extension re-scope command")
	}
	return callback.Isolated("model extension re-scope command", func() error {
		var cursor extensionmaintenance.Cursor
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			page, runErr := rescope(ctx, options.owner, cursor, options.pageSize, options.apply)
			hasPage := len(page.Rows) > 0 || len(page.Conflicts) > 0 || len(page.Missing) > 0 || len(page.Undeclared) > 0
			if runErr != nil && (!options.apply || !hasPage) {
				return runErr
			}
			var writeErr error
			if options.json {
				writeErr = json.NewEncoder(out).Encode(struct {
					Applied    bool                         `json:"applied"`
					Rows       []extensionmaintenance.Stale `json:"rows"`
					Conflicts  []string                     `json:"conflicts"`
					Missing    []string                     `json:"missing"`
					Undeclared []string                     `json:"undeclared"`
				}{options.apply, page.Rows, page.Conflicts, page.Missing, page.Undeclared})
			} else {
				for _, row := range page.Rows {
					if _, writeErr = fmt.Fprintf(out, "%s\t%s\n", row.Key, row.Target); writeErr != nil {
						break
					}
				}
				for _, left := range []struct {
					keys   []string
					marker string
				}{{page.Conflicts, "conflict"}, {page.Missing, "missing"}, {page.Undeclared, "undeclared"}} {
					for _, key := range left.keys {
						if writeErr != nil {
							break
						}
						_, writeErr = fmt.Fprintf(out, "%s\t%s\n", key, left.marker)
					}
				}
			}
			if runErr != nil {
				if writeErr != nil {
					return safeerror.Join("operation failed", runErr, writeErr)
				}
				return runErr
			}
			if writeErr != nil {
				return writeErr
			}
			if page.Next.IsZero() {
				return nil
			}
			cursor = page.Next
		}
	})
}
func Run[R any](ctx context.Context, options Options, out io.Writer, inspect func(context.Context, extensions.OwnerName, extensionmaintenance.Cursor, int) (extensionmaintenance.Page[R], error), columns func(R) []string) error {
	if ctx == nil || out == nil || options.owner == "" || options.pageSize < 1 || options.rescope || options.undeclared || inspect == nil || columns == nil {
		return safeerror.NewFault(fault.Invalid, "uninitialized model extension inspection command")
	}
	return callback.Isolated("model extension inspection command", func() error {
		var cursor extensionmaintenance.Cursor
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			page, err := inspect(ctx, options.owner, cursor, options.pageSize)
			if err != nil {
				return err
			}
			if options.json {
				err = json.NewEncoder(out).Encode(struct {
					Scanned int `json:"scanned"`
					Orphans []R `json:"orphans"`
				}{page.Scanned, page.Rows})
			} else {
				for _, row := range page.Rows {
					for i, column := range columns(row) {
						if i > 0 {
							if _, err = io.WriteString(out, "\t"); err != nil {
								break
							}
						}
						if _, err = io.WriteString(out, column); err != nil {
							break
						}
					}
					if err != nil {
						break
					}
					if _, err = fmt.Fprintln(out); err != nil {
						break
					}
				}
			}
			if err != nil {
				return err
			}
			if page.Next.IsZero() {
				return nil
			}
			cursor = page.Next
		}
	})
}
