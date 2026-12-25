package config

import (
	"encoding/json"
	"github.com/weiloon1234/Foundry-Go/internal/jsoncodec"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/namedservice"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// MaxTableEntries is the most entries one named collection may hold; DecodeTable fails above it.
const MaxTableEntries = namedservice.MaxEntries

// MaxTableBytes limits the JSON text DecodeTable accepts for one named collection, and the size of a file read
// through a NAME_FILE variable. Larger input fails.
const MaxTableBytes = 1 << 20
const maxObjectDepth = 64

// DecodeObject converts a normalized object into a schema-owned layer. It is
// shared by TOML and nested named tables; field decoding remains owned by Schema.
// Supported scalars are strings, booleans, int64, float64 and json.Number.
// Collections at declared keys become JSON for that key's codec. Built-in string
// and secret fields reject nil; other fields receive JSON null. Dotted object keys
// are rejected rather than ambiguously reinterpreted as namespace paths.
func DecodeObject[T any](object map[string]any, schema *Schema[T], source string) (Values, error) {
	return decodeObject(object, schema, source, false)
}

func decodeObject[T any](object map[string]any, schema *Schema[T], source string, namedTable bool) (Values, error) {
	if schema == nil || object == nil || strings.TrimSpace(source) == "" {
		return Values{}, safeerror.NewFault(fault.Invalid, "configuration object needs a schema, object and source")
	}
	namespaces := make(map[string]bool)
	for _, name := range schema.Names() {
		for index := strings.LastIndexByte(name, '.'); index >= 0; index = strings.LastIndexByte(name, '.') {
			name = name[:index]
			namespaces[name] = true
		}
	}
	result := Values{Name: source, Data: make(map[string]string)}
	var flatten func(map[string]any, string, int) error
	flatten = func(table map[string]any, prefix string, depth int) error {
		if depth > maxObjectDepth {
			return safeerror.NewFault(fault.Invalid, "configuration nesting exceeds limit")
		}
		for _, key := range objectKeys(table) {
			if strings.ContainsRune(key, '.') {
				return schema.undeclared(prefix, key).report(source)
			}
			name, value := prefix+key, table[key]
			if field, exists := schema.byName[name]; exists {
				if value == nil && field.rejectsTableNull() {
					if namedTable {
						return invalidNamedTable()
					}
					return safeerror.NewFault(fault.Invalid, "configuration object sets a text setting to nil: "+name)
				}
				text, err := objectText(value)
				if err != nil {
					return decodeFailure(name, "", err).report(source)
				}
				result.Data[name] = text
				continue
			}
			if !namespaces[name] {
				return schema.undeclared(prefix, key).report(source)
			}
			nested, ok := value.(map[string]any)
			if !ok {
				return valueForSection(name).report(source)
			}
			if err := flatten(nested, name+".", depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := flatten(object, "", 0); err != nil {
		return Values{}, err
	}
	return result, nil
}
func objectText(value any) (string, error) {
	if err := normalizedObject(value, 0); err != nil {
		return "", err
	}
	switch value := value.(type) {
	case string:
		return value, nil
	case int64:
		return strconv.FormatInt(value, 10), nil
	case float64:
		data, err := jsoncodec.Marshal(value)
		return string(data), err
	case json.Number:
		return value.String(), nil
	case bool:
		return strconv.FormatBool(value), nil
	default:
		data, err := jsoncodec.Marshal(value)
		return string(data), err
	}
}
func objectKeys[V any](table map[string]V) []string {
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// DecodeTable decodes named objects using the SAME generated element schema as
// ordinary settings. Durations remain duration strings, secrets retain their
// codec and unknown fields fail. Defaults is called once for every input name.
// Each supplied table REPLACES the whole collection: it does not merge entries
// with earlier layers. Typed overrides also replace the collection. Empty maps
// are allowed; an enabled service family's validator requires its default.
// Names follow the service identifier grammar. Duplicate JSON keys, oversized
// input and excessive depth fail without a partial result. Built-in string and
// secret fields reject JSON null. Other fields pass it to their declared decoder.
func DecodeTable[K ~string, V any](raw string, schema *Schema[V], defaults func(K) V, validate func(V) error) (map[K]V, error) {
	if schema == nil || defaults == nil || len(raw) > MaxTableBytes {
		return nil, invalidNamedTable()
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	decoded, err := readObjectValue(decoder, 0)
	if err != nil {
		return nil, invalidNamedTable()
	}
	if _, err = decoder.Token(); err != io.EOF {
		return nil, safeerror.NewFault(fault.Invalid, "named configuration requires one object")
	}
	object, ok := decoded.(map[string]any)
	if !ok || len(object) > MaxTableEntries {
		return nil, safeerror.NewFault(fault.Invalid, "named configuration requires a bounded object")
	}
	result := make(map[K]V, len(object))
	for _, name := range objectKeys(object) {
		if !identifier.Semantic(name) {
			failure := refused(invalidValue, "?", "a name starts with a lowercase letter or a digit and has only lowercase letters, digits, _, . and -", nil)
			if plainName(name) {
				failure.name = name
			}
			return nil, failure.report(namedTableSource)
		}
		entry, ok := object[name].(map[string]any)
		if !ok {
			return nil, valueForSection(name).report(namedTableSource)
		}
		layer, err := decodeObject(entry, schema, namedTableSource, true)
		if err != nil {
			return nil, locatedEntry(name, err)
		}
		value, _, err := schema.Load(defaults(K(name)), Inputs[V]{Files: []Values{layer}, Validate: validate})
		if err != nil {
			return nil, locatedEntry(name, err)
		}
		result[K(name)] = value
	}
	return result, nil
}

const namedTableSource = "named configuration"

// locatedEntry puts the entry's name before the setting that failed inside it.
func locatedEntry(name string, err error) error {
	if nestedFailure(err) == nil {
		return err
	}
	return decodeFailure(name, "", err).report(namedTableSource)
}

func invalidNamedTable() error {
	return safeerror.NewFault(fault.Invalid, "invalid named configuration table")
}

// Token parsing preserves integer precision and rejects duplicates at every
// depth. encoding/json's map decoder would silently accept the last duplicate.
func readObjectValue(d *json.Decoder, depth int) (any, error) {
	if depth > maxObjectDepth {
		return nil, safeerror.NewFault(fault.Invalid, "configuration nesting exceeds limit")
	}
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	delim, collection := token.(json.Delim)
	if !collection {
		return token, nil
	}
	switch delim {
	case '{':
		result := make(map[string]any)
		for d.More() {
			token, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, ok := token.(string)
			if !ok {
				return nil, safeerror.NewFault(fault.Invalid, "invalid object key")
			}
			if _, exists := result[key]; exists {
				return nil, safeerror.NewFault(fault.Duplicate, "duplicate configuration key")
			}
			value, err := readObjectValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			result[key] = value
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return nil, safeerror.NewFault(fault.Invalid, "invalid configuration object")
		}
		return result, nil
	case '[':
		result := make([]any, 0)
		for d.More() {
			value, err := readObjectValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			result = append(result, value)
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return nil, safeerror.NewFault(fault.Invalid, "invalid configuration array")
		}
		return result, nil
	default:
		return nil, safeerror.NewFault(fault.Invalid, "invalid configuration delimiter")
	}
}

// normalizedObject accepts only the concrete scalar/collection representation
// produced by our file adapters. It never calls user conversion methods.
func normalizedObject(value any, depth int) error {
	if depth > maxObjectDepth {
		return safeerror.NewFault(fault.Invalid, "configuration nesting exceeds limit")
	}
	switch value := value.(type) {
	case nil, string, bool, int64, float64, json.Number:
		return nil
	case []any:
		for _, item := range value {
			if err := normalizedObject(item, depth+1); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, item := range value {
			if err := normalizedObject(item, depth+1); err != nil {
				return err
			}
		}
	default:
		return safeerror.NewFault(fault.Invalid, "configuration object contains an unsupported value")
	}
	return nil
}
