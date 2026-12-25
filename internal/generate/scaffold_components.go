package generate

import (
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/httppath"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/routecontract"
)

// MaxScaffoldEnumCases bounds the cases of one enum scaffold.
const MaxScaffoldEnumCases = 64

var enumCaseName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

var endpointMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}

// validateComponentOptions rejects options that belong to another kind before
// any package is loaded.
func validateComponentOptions(options ScaffoldOptions) error {
	if options.Kind != EndpointScaffold && (options.Method != "" || options.Path != "") {
		return fmt.Errorf("--method and --path are only valid for an endpoint")
	}
	if options.Kind != EndpointScaffold && (options.Access != "" || options.Actor != "") {
		return fmt.Errorf("--access and --actor are only valid for an endpoint")
	}
	if options.Kind != EnumScaffold && len(options.Cases) != 0 {
		return fmt.Errorf("--cases is only valid for an enum")
	}
	if options.Kind != ListenerScaffold && options.Event != "" {
		return fmt.Errorf("--event is only valid for a listener")
	}
	if options.Kind != PolicyScaffold && (options.Subject != "" || options.Resource != "") {
		return fmt.Errorf("--subject and --resource are only valid for a policy")
	}
	localType := func(name string) bool { return len(name) <= 128 && token.IsIdentifier(name) && ast.IsExported(name) }
	switch options.Kind {
	case EndpointScaffold:
		if !slices.Contains(endpointMethods, options.Method) {
			return fmt.Errorf("endpoint scaffold needs --method GET, POST, PUT, PATCH or DELETE")
		}
		segments, err := httppath.Parse(options.Path)
		if err != nil {
			return fmt.Errorf("endpoint scaffold needs a valid --path: %w", err)
		}
		for _, segment := range segments {
			if segment.Name != "" {
				return fmt.Errorf("endpoint scaffold supports static paths; declare a //foundry:path struct for parameters afterwards")
			}
		}
		return validateEndpointAccess(options)
	case EnumScaffold:
		if options.ID != "" {
			return fmt.Errorf("enum identity comes from its Go type; omit --id")
		}
		if len(options.Cases) == 0 || len(options.Cases) > MaxScaffoldEnumCases {
			return fmt.Errorf("enum scaffold needs one to %d --cases", MaxScaffoldEnumCases)
		}
		for i, value := range options.Cases {
			if !enumCaseName.MatchString(value) || slices.Contains(options.Cases[:i], value) {
				return fmt.Errorf("enum cases must be unique lower_snake_case values")
			}
		}
	case ListenerScaffold:
		if !localType(options.Event) {
			return fmt.Errorf("listener scaffold needs the exported --event payload type of this package")
		}
	case PolicyScaffold:
		if !localType(options.Subject) || !localType(options.Resource) {
			return fmt.Errorf("policy scaffold needs exported --subject and --resource types of this package")
		}
	}
	return nil
}

func componentScaffoldImports(options ScaffoldOptions) []string {
	switch options.Kind {
	case EndpointScaffold:
		imports := []string{framework + "/http", framework + "/fault"}
		if path, _ := actorReference(options.Actor); path != "" {
			imports = append(imports, path)
		}
		return imports
	case MiddlewareScaffold:
		return []string{framework + "/http"}
	case RuleScaffold:
		return []string{framework + "/validation", framework + "/fault"}
	case EventScaffold:
		return []string{framework + "/events"}
	case ListenerScaffold:
		return []string{framework + "/events", framework + "/fault"}
	case PolicyScaffold:
		return []string{framework + "/auth"}
	case NotificationScaffold:
		return []string{framework + "/notifications"}
	}
	return nil
}

// endpointContracts names the DTOs an endpoint scaffold declares. GET has no
// request body.
func endpointContracts(options ScaffoldOptions) (request, response string) {
	if options.Method != "GET" {
		request = options.Name + "Request"
	}
	return request, options.Name + "Response"
}

func renderComponentScaffold(pkg string, options ScaffoldOptions) (string, error) {
	switch options.Kind {
	case EndpointScaffold:
		if options.Access == guardedAccess {
			return renderGuardedEndpoint(pkg, options), nil
		}
		request, response := endpointContracts(options)
		body, bodyType, status := "foundryhttp.EmptyBody()", "foundryhttp.NoBody", 200
		if request != "" {
			body, bodyType = routecontract.HelperName(request, "Body")+"()", request
		}
		if options.Method == "POST" {
			status = 201
		}
		return fmt.Sprintf(`package %s

import (
	"context"

	%q
	foundryhttp %q
)

var %sRoute = foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: %q, Method: foundryhttp.%s, Access: foundryhttp.Public}, foundryhttp.StaticPath(%q))

func %sEndpoint() foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, %s, %s] {
	return foundryhttp.DefineEndpoint(%sRoute, foundryhttp.EmptyQuery(), %s, %s(%d))
}

func Handle%s(ctx context.Context, input foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, %s]) (%s, error) {
	return %s{}, fault.New(fault.Invalid, %q)
}
`, pkg, framework+"/fault", framework+"/http",
			options.Name, options.ID, options.Method, options.Path,
			options.Name, bodyType, response, options.Name, body, routecontract.HelperName(response, "Response"), status,
			options.Name, bodyType, response, response, "endpoint "+options.ID+" has not been implemented"), nil
	case EnumScaffold:
		var cases strings.Builder
		for _, value := range options.Cases {
			fmt.Fprintf(&cases, "\t%s%s %s = %q\n", options.Name, exportedName(value), options.Name, value)
		}
		return fmt.Sprintf(`package %s

//foundry:enum
type %s string

const (
%s)
`, pkg, options.Name, cases.String()), nil
	case MiddlewareScaffold:
		return fmt.Sprintf(`package %s

import (
	stdhttp "net/http"

	foundryhttp %q
)

func %sMiddleware() foundryhttp.Middleware {
	return foundryhttp.DefineMiddleware(%q, func(next stdhttp.Handler) (stdhttp.Handler, error) {
		return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
			next.ServeHTTP(w, r)
		}), nil
	})
}
`, pkg, framework+"/http", options.Name, options.ID), nil
	case RuleScaffold:
		return fmt.Sprintf(`package %s

import (
	"context"

	%q
	%q
)

func %sRule() validation.Rule[string] {
	return validation.Custom[string](validation.Spec{ID: %q, Message: "The value is invalid."}, func(ctx context.Context, value string) (bool, error) {
		return false, fault.New(fault.Invalid, %q)
	})
}
`, pkg, framework+"/fault", framework+"/validation", options.Name, options.ID, "rule "+options.ID+" has not been implemented"), nil
	case EventScaffold:
		return fmt.Sprintf(`package %s

import %q

type %s struct{}

func %sTopic() events.Topic[%s] {
	return events.Define[%s](%q, 1)
}
`, pkg, framework+"/events", options.Name, options.Name, options.Name, options.Name, options.ID), nil
	case ListenerScaffold:
		return fmt.Sprintf(`package %s

import (
	"context"

	%q
	%q
)

func %sListener() events.Listener[%s] {
	return events.Listen[%s](%q, Handle%s)
}

func Handle%s(ctx context.Context, event %s) error {
	return fault.New(fault.Invalid, %q)
}
`, pkg, framework+"/events", framework+"/fault", options.Name, options.Event, options.Event, options.ID, options.Name, options.Name, options.Event, "listener "+options.ID+" has not been implemented"), nil
	case PolicyScaffold:
		return fmt.Sprintf(`package %s

import (
	"context"

	%q
)

func %sPolicy() auth.Policy[%s, %s] {
	return auth.DefinePolicy[%s, %s](%q, func(ctx context.Context, subject %s, resource %s) (bool, error) {
		return false, nil
	})
}
`, pkg, framework+"/auth", options.Name, options.Subject, options.Resource, options.Subject, options.Resource, options.ID, options.Subject, options.Resource), nil
	case NotificationScaffold:
		return fmt.Sprintf(`package %s

import %q

func %sNotification() notifications.Definition[%sPayload] {
	return notifications.Define[%sPayload](%q, 1, %sPayloadJSON())
}
`, pkg, framework+"/notifications", options.Name, options.Name, options.Name, options.ID, options.Name), nil
	}
	return "", fmt.Errorf("unsupported component scaffold")
}

// createTableSQL is the reviewed starting point of a create-table migration:
// a UUID primary key matching model.ID and managed timestamps. The table name is
// quoted as model queries quote it, so PostgreSQL keeps its case.
func createTableSQL(table string) string {
	if table == "" {
		return ""
	}
	return "`CREATE TABLE " + querycore.QuotedTable(table) + " (\n\tid uuid PRIMARY KEY,\n\tcreated_at timestamptz NOT NULL,\n\tupdated_at timestamptz NOT NULL\n)`"
}
