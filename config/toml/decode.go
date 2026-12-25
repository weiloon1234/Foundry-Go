// Package toml adapts bounded TOML documents to Foundry's typed configuration
// schema. It does not discover settings through TOML struct tags or load files
// implicitly. The caller owns the reader and applies the returned file layer.
package toml

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"

	parser "github.com/pelletier/go-toml/v2"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// DefaultMaxBytes bounds an input document when Options.MaxBytes is zero.
const DefaultMaxBytes int64 = 1 << 20

const maxDepth = 64

// Options names a trusted source label for provenance and bounds bytes read.
// Do not put credentials or the document contents in Name. MaxBytes must be
// positive or zero for DefaultMaxBytes; the decoder reads at most one extra
// byte to detect an oversized document. Reader deadlines belong to the caller.
type Options struct {
	// Name is the Source that Report entries show for this document. Decode refuses a blank one; LoadFile uses
	// "configuration" when it is empty.
	Name string
	// MaxBytes is the largest document accepted, in bytes. Zero means DefaultMaxBytes; a negative limit is refused.
	MaxBytes int64
}

// Decode reads one TOML document, resolving namespaces against schema. Scalars
// become text; arrays and tables owned by a declared key become JSON for a
// config.JSON or custom key decoder. Dates/times retain ISO text without an
// implicit timezone. Non-finite floats and excessive nesting are rejected.
//
// The result is a file layer, not validated settings: Schema.Load still applies
// typed field decoders and validation. Errors return an empty layer. An error
// names the line and column of a syntax error, or the full name of a setting
// that the schema does not declare and the declared name it may have meant.
// Error formatting omits input values; unwrap-accessible parser/I/O causes may contain
// sensitive input and must not be logged. Decode does not close the reader.
func Decode[T any](reader io.Reader, schema *config.Schema[T], options Options) (config.Values, error) {
	if reader == nil || schema == nil || strings.TrimSpace(options.Name) == "" {
		return config.Values{}, safeerror.NewFault(fault.Invalid, "TOML configuration needs a reader, schema and source name")
	}
	limit := options.MaxBytes
	if limit == 0 {
		limit = DefaultMaxBytes
	}
	if limit < 0 || limit == math.MaxInt64 {
		return config.Values{}, safeerror.NewFault(fault.Invalid, "invalid TOML configuration byte limit")
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return config.Values{}, safeerror.WrapFault(fault.Invalid, "cannot read TOML configuration from "+options.Name, err)
	}
	if int64(len(data)) > limit {
		return config.Values{}, safeerror.NewFault(fault.Invalid, "TOML configuration exceeds byte limit in "+options.Name)
	}
	var document map[string]any
	if err := parser.Unmarshal(data, &document); err != nil {
		return config.Values{}, safeerror.WrapFault(fault.Invalid, "cannot parse TOML configuration from "+options.Name+syntaxProblem(err), err)
	}
	normalized, err := normalize(document, 0)
	if err != nil {
		return config.Values{}, safeerror.Prefix("invalid TOML configuration in "+options.Name, err)
	}
	return config.DecodeObject(normalized.(map[string]any), schema, options.Name)
}

// syntaxProblem says where the document cannot be read, and whether it defines a name
// twice. It takes only the position from the parser: the parser's text quotes the
// document.
func syntaxProblem(err error) string {
	var located *parser.DecodeError
	if !errors.As(err, &located) {
		return ""
	}
	line, column := located.Position()
	position := fmt.Sprintf(" at line %d, column %d", line, column)
	if len(located.Key()) > 0 {
		return position + ": this setting or section is already defined above"
	}
	return position
}

func normalize(value any, depth int) (any, error) {
	if depth > maxDepth {
		return nil, safeerror.NewFault(fault.Invalid, "TOML configuration nesting exceeds limit")
	}
	switch value := value.(type) {
	case string, int64, bool:
		return value, nil
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, safeerror.NewFault(fault.Invalid, "TOML configuration requires finite numbers")
		}
		return value, nil
	case time.Time:
		return value.Format(time.RFC3339Nano), nil
	case parser.LocalDate:
		return value.String(), nil
	case parser.LocalTime:
		return value.String(), nil
	case parser.LocalDateTime:
		return value.String(), nil
	case []any:
		for i, child := range value {
			converted, err := normalize(child, depth+1)
			if err != nil {
				return nil, err
			}
			value[i] = converted
		}
		return value, nil
	case map[string]any:
		for _, key := range sortedKeys(value) {
			converted, err := normalize(value[key], depth+1)
			if err != nil {
				return nil, err
			}
			value[key] = converted
		}
		return value, nil
	default:
		return nil, safeerror.NewFault(fault.Invalid, "unsupported TOML configuration value")
	}
}

func sortedKeys(table map[string]any) []string {
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
