package openapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/contractlabel"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const (
	jsonSchemaDialect = "https://json-schema.org/draft/2020-12/schema"
	jsonSchemaRefBase = "#/$defs/"
)

// JSONSchema renders schema's root type as one standalone Draft 2020-12 JSON
// Schema document. Obtain schema from a generated descriptor's Description
// method (for example, schema, err := PayloadJSON().Description()). The root
// type's schema members appear at the top level beside "$schema" and any
// "$defs" entries reachable from the root through references (the root enters
// "$defs" only when a reachable type refers back to it). Declared DTO label
// and help keys are validated against catalog without copying or freezing the
// catalog's message definitions; a schema without label keys accepts a nil
// catalog.
func JSONSchema(ctx context.Context, schema contract.Schema, catalog *i18n.Catalog) ([]byte, error) {
	if ctx == nil {
		return nil, safeerror.NewFault(fault.Invalid, "JSON schema requires a context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if catalog != nil {
		if err := catalog.Validate(); err != nil {
			return nil, err
		}
	}
	normalized, err := normalizeStandaloneSchema(schema)
	if err != nil {
		return nil, err
	}
	if err := contractlabel.CheckTypes(ctx, normalized.Types, catalog); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := newSchemaRenderer(normalized.Types, jsonSchemaRefBase)
	if err != nil {
		return nil, err
	}
	var queue []string
	var queued map[string]bool
	r.onRef = func(name string) {
		if queued == nil {
			queued = make(map[string]bool)
		}
		if !queued[name] {
			queued[name] = true
			queue = append(queue, name)
		}
	}
	result := r.schema(r.types[normalized.Root])
	result["$schema"] = jsonSchemaDialect
	if len(queue) != 0 {
		defs, err := r.renderQueuedDefs(&queue)
		if err != nil {
			return nil, err
		}
		result["$defs"] = defs
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(data) >= manifest.MaxBytes {
		return nil, safeerror.NewFault(fault.Invalid, "JSON schema output exceeds its byte budget")
	}
	return append(data, '\n'), nil
}

func normalizeStandaloneSchema(schema contract.Schema) (contract.Schema, error) {
	if schema.Root == "" {
		return contract.Schema{}, safeerror.NewFault(fault.Invalid, "JSON schema: root type ID is empty")
	}
	if !validRootID(schema.Root) {
		return contract.Schema{}, safeerror.NewFault(fault.Invalid, "JSON schema: invalid root type ID")
	}
	normalized, err := schema.Normalize()
	if err == nil {
		return normalized, nil
	}
	if len(schema.Types) == 0 {
		return contract.Schema{}, safeerror.NewFault(fault.Invalid, fmt.Sprintf("JSON schema %q: root type is missing from schema types", schema.Root))
	}
	if len(schema.Types) <= jsonwire.MaxNodes {
		hasRoot := false
		for _, typ := range schema.Types {
			if typ.ID == schema.Root {
				hasRoot = true
				break
			}
		}
		if !hasRoot {
			return contract.Schema{}, safeerror.NewFault(fault.Invalid, fmt.Sprintf("JSON schema %q: root type is missing from schema types", schema.Root))
		}
	}
	return contract.Schema{}, safeerror.Prefix(fmt.Sprintf("JSON schema %q", schema.Root), err)
}

func validRootID(id contract.TypeID) bool {
	text := string(id)
	return len(text) <= 16384 && utf8.ValidString(text) && !strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r == 127 })
}

type defTarget struct {
	typeID       contract.TypeID
	variantIndex int
}

// renderQueuedDefs renders every definition name recorded by refName until no
// new reference appears. Work is bounded by the finite set of type and variant
// names in the schema.
func (r renderer) renderQueuedDefs(queue *[]string) (object, error) {
	total := len(r.names)
	for _, variantNames := range r.variants {
		total += len(variantNames)
	}
	targets := make(map[string]defTarget, total)
	for id, name := range r.names {
		targets[name] = defTarget{typeID: id, variantIndex: -1}
	}
	for unionID, variantNames := range r.variants {
		for i, name := range variantNames {
			targets[name] = defTarget{typeID: unionID, variantIndex: i}
		}
	}
	defs := make(object, len(*queue))
	for i := 0; i < len(*queue); i++ {
		name := (*queue)[i]
		target, ok := targets[name]
		if !ok {
			return nil, safeerror.NewFault(fault.Internal, "JSON schema referenced an unknown definition")
		}
		if target.variantIndex < 0 {
			defs[name] = r.schema(r.types[target.typeID])
		} else {
			union := r.types[target.typeID]
			defs[name] = r.taggedVariant(union, union.Variants[target.variantIndex])
		}
	}
	return defs, nil
}
