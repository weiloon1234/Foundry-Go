package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/clidiag"
	"io"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/generate"
)

func runMake(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	kinds := generate.ScaffoldKinds()
	names := make([]string, len(kinds))
	for i, kind := range kinds {
		names[i] = string(kind)
	}
	usage := "usage: foundry make " + strings.Join(names, "|") + " <GoName> --dir package [kind-specific flags]\n       " + relationUsage
	if handled, err := subcommandHelp(args, stdout, usage); handled {
		return err
	}
	if len(args) == 0 {
		return clidiag.Usage(usage)
	}
	if args[0] == "relation" {
		return runMakeRelation(ctx, args[1:], stdout, stderr)
	}
	if !slices.Contains(kinds, generate.ScaffoldKind(args[0])) {
		return clidiag.Usage(usage)
	}
	var positional string
	if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		positional = args[1]
		args = append([]string{args[0]}, args[2:]...)
	}
	options := generate.ScaffoldOptions{Kind: generate.ScaffoldKind(args[0]), Framework: frameworkinfo.CurrentBuild()}
	flags := flag.NewFlagSet("make "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&options.Dir, "dir", ".", "existing consumer Go package directory")
	flags.StringVar(&options.Name, "name", "", "exported Go declaration name")
	if options.Kind != generate.ModelScaffold && options.Kind != generate.DTOScaffold && options.Kind != generate.EnumScaffold {
		flags.StringVar(&options.ID, "id", "", "stable semantic declaration ID")
	}
	var translated, attachment, attachments, metadata string
	if options.Kind == generate.ModelScaffold {
		flags.StringVar(&options.Table, "table", "", "explicit persisted table name")
		flags.StringVar(&translated, "translated", "", "comma-separated translations.Text slot field names")
		flags.StringVar(&attachment, "attachment", "", "comma-separated attachments.One slot field names")
		flags.StringVar(&attachments, "attachments", "", "comma-separated attachments.Many slot field names")
		flags.StringVar(&metadata, "metadata", "", "comma-separated metadata.Value slot field names, each with a new DTO")
		flags.StringVar(&options.Disk, "disk", "", "storage disk ID of the attachment slots")
	}
	if options.Kind == generate.JobScaffold {
		flags.StringVar(&options.Queue, "queue", "default", "typed job routing queue")
	}
	if options.Kind == generate.MigrationScaffold {
		flags.StringVar(&options.Origin, "origin", "", "migration owner, such as app or a plugin namespace")
		flags.StringVar(&options.Version, "version", "", "release introducing this historical migration")
		flags.StringVar(&options.Create, "create", "", "start from a CREATE TABLE statement for this table")
	}
	var cases string
	switch options.Kind {
	case generate.DTOScaffold:
		flags.StringVar(&options.HTTP, "http", "", "HTTP helper: body, response, both or error (default: no helper)")
		flags.StringVar(&options.Role, "role", "", "DTO role: response (no request validation) or row (datatable row bindings) (default: request validation)")
	case generate.EndpointScaffold:
		flags.StringVar(&options.Method, "method", "POST", "HTTP method: GET, POST, PUT, PATCH or DELETE")
		flags.StringVar(&options.Path, "path", "", "static route path, such as /notes")
		flags.StringVar(&options.Access, "access", "", "public (default) or guarded")
		flags.StringVar(&options.Actor, "actor", "", "actor model of a guarded endpoint: a type of this package, or import/path.Type")
	case generate.EnumScaffold:
		flags.StringVar(&cases, "cases", "", "comma-separated lower_snake_case values")
	case generate.ListenerScaffold:
		flags.StringVar(&options.Event, "event", "", "exported event payload type of this package")
	case generate.PolicyScaffold:
		flags.StringVar(&options.Subject, "subject", "", "exported authenticated model type of this package")
		flags.StringVar(&options.Resource, "resource", "", "exported resource type of this package")
	}
	if err := cli.ParseFlags(flags, args[1:]); err != nil {
		return err
	}
	if flags.NArg() == 1 && positional == "" {
		positional = flags.Arg(0)
	} else if flags.NArg() != 0 {
		return clidiag.Usage("scaffolding accepts one declaration name")
	}
	if positional != "" {
		if options.Name != "" {
			return clidiag.Usage("select the declaration with a positional name or --name, not both")
		}
		options.Name = positional
	}
	if cases != "" {
		options.Cases = strings.Split(cases, ",")
	}
	for _, list := range []struct {
		text   string
		target *[]string
	}{{translated, &options.Translated}, {attachment, &options.Attachment}, {attachments, &options.Attachments}, {metadata, &options.Metadata}} {
		if list.text != "" {
			*list.target = strings.Split(list.text, ",")
		}
	}
	if err := generate.ValidateScaffold(options); err != nil {
		return cli.InvalidArguments(err)
	}
	path, err := generate.Scaffold(ctx, options)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "Created %s. %s\n", path, nextStep(options)); err != nil {
		return fmt.Errorf("scaffold was created at %s but its output could not be written: %w", path, err)
	}
	return nil
}

// nextStep tells what the scaffold leaves to its author. The file itself carries
// no such advice, so that it passes a project's comment rule as it is.
func nextStep(options generate.ScaffoldOptions) string {
	name := options.Name
	switch options.Kind {
	case generate.ModelScaffold:
		message := "Add domain fields, then run foundry generate for this package. Include the model's table helper in your package Tables registration, and declare relations below the tables they reference."
		if len(options.Attachment)+len(options.Attachments) != 0 {
			message += " List accepted media types, configure the disk, and register the model's ExtensionDeclaration with application.Builder.Models."
		} else if len(options.Translated)+len(options.Metadata) != 0 {
			message += " Register the model's ExtensionDeclaration with application.Builder.Models."
		}
		if len(options.Metadata) != 0 {
			message += " Run foundry generate after changing metadata DTO fields."
		}
		return message
	case generate.DTOScaffold:
		return "Add domain fields, then run foundry generate for this package."
	case generate.EnumScaffold:
		return "Run foundry generate for this package to create its codecs."
	case generate.EndpointScaffold:
		message := "Its DTOs and generated codecs were created too; add their fields, run foundry generate and implement Handle" + name + ", then register "
		if options.Actor != "" {
			return message + name + "Endpoint(binding, access).Handle(Handle" + name + ") with the application router. binding comes from http.BindGuard, access states who may call it."
		}
		return message + name + "Endpoint().Handle(Handle" + name + ") with the application router."
	case generate.NotificationScaffold:
		return "Its payload DTO and generated codec were created too; add the fields, run foundry generate, then bind " + name + "Notification() to recipients and channels."
	case generate.JobScaffold:
		return "Add exported JSON fields to " + name + " and implement Handle" + name + ", then register " + name + "Job().Declare(Handle" + name + ")."
	case generate.CommandScaffold:
		return "Bind its flags and implement New" + name + ", then register " + name + "Command().Declare(New" + name + ")."
	case generate.EventScaffold:
		return "Add exported JSON fields to " + name + ", then declare its listeners with " + name + "Topic().Declare."
	case generate.ListenerScaffold:
		return "Implement Handle" + name + ", then declare " + name + "Listener() with the topic of " + options.Event + "."
	case generate.MiddlewareScaffold:
		return "Implement it, then list " + name + "Middleware() on the routes or scopes that it wraps."
	case generate.RuleScaffold:
		return "Return false for an invalid value and an error only when the check itself fails, then add " + name + "Rule() to the validation of the fields that need it."
	case generate.PolicyScaffold:
		return "It denies until you implement it; then name " + name + "Policy() where access is decided."
	case generate.MigrationScaffold:
		return "Complete SQL (an empty list is refused); Down may stay empty and lists the SQL of an explicit rollback. Then register the definition."
	}
	return "Implement its domain work, then register its definition explicitly."
}

const relationUsage = "foundry make relation <Model.Field> --belongs-to|--has-many <Model> --key <Field> --dir package"

func runMakeRelation(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	var positional string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positional, args = args[0], args[1:]
	}
	options := generate.RelationOptions{Framework: frameworkinfo.CurrentBuild()}
	flags := flag.NewFlagSet("make relation", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&options.Dir, "dir", ".", "existing consumer model package directory")
	flags.StringVar(&options.Name, "name", "", "relation as Model.Field")
	flags.StringVar(&options.BelongsTo, "belongs-to", "", "related model holding the referenced primary key")
	flags.StringVar(&options.HasMany, "has-many", "", "related model holding the foreign key")
	flags.StringVar(&options.Key, "key", "", "foreign-key field: on this model for --belongs-to, on the related model for --has-many")
	if err := cli.ParseFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() == 1 && positional == "" {
		positional = flags.Arg(0)
	} else if flags.NArg() != 0 {
		return clidiag.Usage("scaffolding accepts one declaration name")
	}
	if positional != "" {
		if options.Name != "" {
			return clidiag.Usage("select the relation with a positional name or --name, not both")
		}
		options.Name = positional
	}
	if err := generate.ValidateRelation(options); err != nil {
		return cli.InvalidArguments(err)
	}
	paths, err := generate.AddRelation(ctx, options)
	if err != nil {
		return err
	}
	model, field, _ := strings.Cut(options.Name, ".")
	if _, err := fmt.Fprintf(stdout, "Updated %s. Run foundry generate --dir %s, then load it with With(%sLinks.%s).\n", strings.Join(paths, " and "), options.Dir, model, field); err != nil {
		return fmt.Errorf("relation was added but its output could not be written: %w", err)
	}
	return nil
}
