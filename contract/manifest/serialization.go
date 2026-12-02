package manifest

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
)

// Decode accepts the supported manifest version and rejects unknown fields,
// duplicate JSON names, invalid Unicode, dangling references and conflicting
// declarations. Data is bounded before decoding or canonical copying.
func Decode(data []byte) (*Manifest, error) {
	wire, err := jsonwire.Decode(data, jsonwire.Limits{Bytes: MaxBytes, Depth: jsonwire.MaxDepth, Nodes: 1 << 20})
	if err != nil {
		return nil, err
	}
	if err := validateErrorPresentationWire(wire); err != nil {
		return nil, err
	}
	var document Document
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return nil, invalid("malformed manifest document")
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return nil, invalid("trailing manifest data")
	}
	return freeze(document)
}

// encoding/json accepts null for a pointer or bool and matches struct fields
// case-insensitively. Keep the strict extension's member names exact and require
// the object whenever that member is present. jsonwire already rejects duplicate
// member names at every depth.
func validateErrorPresentationWire(wire any) error {
	doc, _ := wire.(map[string]any)
	for section, value := range doc {
		if !strings.EqualFold(section, "http") {
			continue
		}
		ops, _ := value.([]any)
		for _, item := range ops {
			op, _ := item.(map[string]any)
			for name, member := range op {
				if !strings.EqualFold(name, "error_presentation") {
					continue
				}
				presentation, object := member.(map[string]any)
				if name != "error_presentation" || !object {
					return invalid("invalid error_presentation member")
				}
				for field := range presentation {
					switch field {
					case "shape", "map":
					case "no_store":
						if _, ok := presentation[field].(bool); !ok {
							return invalid("invalid error_presentation no_store value")
						}
					default:
						return invalid("unknown error_presentation member")
					}
				}
			}
		}
	}
	return nil
}

func freeze(document Document) (*Manifest, error) {
	if err := normalizeDocument(&document); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil || len(data) >= MaxBytes {
		return nil, invalid("manifest exceeds its encoding budget")
	}
	data = append(data, '\n')
	if _, err := jsonwire.Decode(data, jsonwire.Limits{Bytes: MaxBytes, Depth: jsonwire.MaxDepth, Nodes: 1 << 20}); err != nil {
		return nil, invalid("manifest exceeds its wire structure budget")
	}
	result := &Manifest{data: data}
	for _, op := range document.HTTP {
		if op.ErrorVariants != nil {
			if result.presentations == nil {
				result.presentations = make(map[foundryhttp.RouteID]*foundryhttp.NormalizedErrorPresentation)
			}
			result.presentations[op.Route.ID] = op.ErrorVariants
		}
	}
	return result, nil
}

// JSON returns a complete deterministic owned document, with no timestamps or
// machine-specific paths. A zero Manifest is invalid.
func (m *Manifest) JSON() ([]byte, error) {
	if m == nil || len(m.data) == 0 {
		return nil, invalid("manifest is not initialized")
	}
	return bytes.Clone(m.data), nil
}

// Snapshot decodes an independent document from the frozen manifest, rejecting an uninitialized
// manifest.
func (m *Manifest) Snapshot() (Document, error) {
	if m == nil || len(m.data) == 0 {
		return Document{}, invalid("manifest is not initialized")
	}
	var result Document
	if err := json.Unmarshal(m.data, &result); err != nil {
		return Document{}, invalid("invalid frozen document")
	}
	if m.presentations != nil {
		for i := range result.HTTP {
			if p := m.presentations[result.HTTP[i].Route.ID]; p != nil {
				owned := *p
				owned.Variants = slices.Clone(p.Variants)
				for j := range owned.Variants {
					owned.Variants[j].Producers = slices.Clone(p.Variants[j].Producers)
				}
				result.HTTP[i].ErrorVariants = &owned
			}
		}
	}
	return result, nil
}
