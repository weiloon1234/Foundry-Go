package generate

import (
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/weiloon1234/Foundry-Go/internal/routecontract"
)

const (
	publicAccess  = "public"
	guardedAccess = "guarded"
)

// actorReference splits an --actor value into its import path, empty for a
// type of the scaffold's own package, and its type name.
func actorReference(actor string) (string, string) {
	i := strings.LastIndexByte(actor, '.')
	if i < 0 {
		return "", actor
	}
	return actor[:i], actor[i+1:]
}

// validateEndpointAccess checks --access and --actor before any package loads.
func validateEndpointAccess(options ScaffoldOptions) error {
	switch options.Access {
	case "", publicAccess:
		if options.Actor != "" {
			return fmt.Errorf("--actor is only valid with --access guarded")
		}
		return nil
	case guardedAccess:
	default:
		return fmt.Errorf("endpoint --access must be public or guarded")
	}
	importPath, name := actorReference(options.Actor)
	invalidPath := strings.Contains(options.Actor, ".") && (importPath == "" || checkImportOption(importPath) != nil ||
		strings.ContainsFunc(importPath, func(r rune) bool { return unicode.IsSpace(r) || r == '"' || r == '`' || r == '\\' }))
	if invalidPath || len(name) > 128 || !token.IsIdentifier(name) || !ast.IsExported(name) {
		return fmt.Errorf("--access guarded needs --actor: an exported model type of this package, or its import path and type such as example.com/app/internal/models.Admin")
	}
	return nil
}

// checkScaffoldActor resolves the actor type, so a wrong name writes nothing.
func checkScaffoldActor(ctx context.Context, options ScaffoldOptions) error {
	tree, err := prepareRecovery(ctx, Options{Dir: options.Dir})
	if err != nil {
		return err
	}
	graph, err := loadGraph(ctx, options.Dir, false, tree, componentScaffoldImports(options), options.listExports)
	if err != nil {
		return err
	}
	writes, err := graph.prepare(ctx)
	if err != nil {
		return err
	}
	if len(writes) != 1 {
		return fmt.Errorf("scaffolding requires one existing Go package")
	}
	input := writes[0].input
	importPath, name := actorReference(options.Actor)
	pkg := input.checked
	switch importPath {
	case "":
	case input.path:
		return fmt.Errorf("--actor %s is declared in this package; name the type alone", options.Actor)
	default:
		if pkg, err = graph.Import(importPath); err != nil {
			return fmt.Errorf("--actor %s: import %s: %w", options.Actor, importPath, err)
		}
	}
	object, ok := pkg.Scope().Lookup(name).(*types.TypeName)
	if ok {
		named, declared := types.Unalias(object.Type()).(*types.Named)
		ok = declared && named.TypeParams().Len() == 0
	}
	if !ok {
		return fmt.Errorf("--actor %s: package %s declares no model type %s", options.Actor, pkg.Path(), name)
	}
	return nil
}

// actorQualifier names the actor's import in the scaffolded file without
// colliding with the other imports or parameters of that file.
func actorQualifier(importPath string) string {
	name := path.Base(importPath)
	if !token.IsIdentifier(name) || name == "_" || slices.Contains([]string{"context", "fault", "foundryhttp", "binding", "access", "endpoint", "ctx", "actor", "input"}, name) {
		return "actormodel"
	}
	return name
}

// renderGuardedEndpoint writes the guarded form: the endpoint takes its guard
// binding and access rule, so no decision about who may call it is assumed.
func renderGuardedEndpoint(pkg string, options ScaffoldOptions) string {
	request, response := endpointContracts(options)
	body, bodyType, status, contracts := "foundryhttp.EmptyBody()", "foundryhttp.NoBody", 200, response
	if request != "" {
		body, bodyType, contracts = routecontract.HelperName(request, "Body")+"()", request, request+" and "+response
	}
	if options.Method == "POST" {
		status = 201
	}
	importPath, actor := actorReference(options.Actor)
	actorImport := ""
	if importPath != "" {
		qualifier := actorQualifier(importPath)
		actorImport = fmt.Sprintf("\t%s %q\n", qualifier, importPath)
		actor = qualifier + "." + actor
	}
	return strings.NewReplacer(
		"{pkg}", pkg,
		"{fault}", fmt.Sprintf("%q", framework+"/fault"),
		"{http}", fmt.Sprintf("%q", framework+"/http"),
		"{actorImport}", actorImport,
		"{name}", options.Name,
		"{id}", fmt.Sprintf("%q", options.ID),
		"{method}", options.Method,
		"{path}", fmt.Sprintf("%q", options.Path),
		"{contracts}", contracts,
		"{bodyType}", bodyType,
		"{response}", response,
		"{body}", body,
		"{helper}", routecontract.HelperName(response, "Response"),
		"{status}", fmt.Sprint(status),
		"{actor}", actor,
		"{message}", fmt.Sprintf("%q", "endpoint "+options.ID+" has not been implemented"),
	).Replace(`package {pkg}

import (
	"context"

	{fault}
	foundryhttp {http}
{actorImport})

// {name}Route is the stable identity, method and path of this endpoint.
var {name}Route = foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: {id}, Method: foundryhttp.{method}, Access: foundryhttp.Guarded}, foundryhttp.StaticPath({path}))

// {name}Endpoint connects the route to the generated {contracts} contracts.
// binding comes from foundryhttp.BindGuard and access states who may call it.
func {name}Endpoint(binding foundryhttp.GuardBinding[{actor}], access foundryhttp.AccessRule[{actor}]) foundryhttp.AuthenticatedEndpoint[foundryhttp.NoPath, foundryhttp.NoQuery, {bodyType}, {actor}, {response}] {
	endpoint := foundryhttp.DefineEndpoint({name}Route, foundryhttp.EmptyQuery(), {body}, {helper}({status}))
	return foundryhttp.Authenticated(endpoint, binding, access)
}

// Handle{name} performs the domain work for the signed-in actor. Register
// {name}Endpoint(binding, access).Handle(Handle{name}) with the application router.
func Handle{name}(ctx context.Context, actor {actor}, input foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, {bodyType}]) ({response}, error) {
	return {response}{}, fault.New(fault.Invalid, {message})
}
`)
}
