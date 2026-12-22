package http

import "github.com/weiloon1234/Foundry-Go/contract"

// PathParameterInfo retains pattern order, catch-all semantics and an optional
// codec-owned scalar description. Nil Scalar identifies an undescribed custom
// codec; exporters must report that gap instead of inferring a string schema.
type PathParameterInfo struct {
	// Presentation holds the public display hints set with WithPresentation; zero without.
	Presentation contract.Presentation `json:"presentation,omitzero"`
	// Name is the parameter name as written in the path pattern.
	Name string `json:"name"`
	// CatchAll reports a final {name...} parameter, which takes the rest of the path, slashes included.
	CatchAll bool `json:"catch_all"`
	// Scalar describes the value and its URL syntax; nil for an undescribed custom codec.
	Scalar *URLScalarInfo `json:"scalar,omitempty"`
}

// PathParameters returns an owned description from the same path and field bindings
// used at execution. It does not inspect a request or call Parse/Format.
func PathParameters[P any](p Path[P]) ([]PathParameterInfo, error) {
	segments, err := pathValidate(p)
	if err != nil {
		return nil, err
	}
	parameters := make([]PathParameterInfo, 0, len(p.parameters))
	for _, segment := range segments {
		if segment.Name == "" {
			continue
		}
		info := PathParameterInfo{Name: segment.Name, CatchAll: segment.Tail}
		for _, binding := range p.parameters {
			if binding.name == segment.Name && binding.scalar != nil {
				scalar, err := binding.scalar()
				if err != nil {
					return nil, err
				}
				info.Scalar = &scalar
				info.Presentation = binding.presentation
				break
			}
		}
		parameters = append(parameters, info)
	}
	return parameters, nil
}

// RouteParameters exposes typed path metadata for either typed or raw routes.
// Raw payloads do not acquire inferred request/response DTOs.
func RouteParameters[P any](r Route[P]) ([]PathParameterInfo, error) {
	if err := ValidateRoute(r); err != nil {
		return nil, err
	}
	return PathParameters(r.path)
}
