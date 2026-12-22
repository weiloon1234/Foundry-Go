package generate

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/i18n/message"
)

// messageOptions holds one message declaration: key for key=, or family for
// keys=, never both.
type messageOptions struct {
	key    string
	family []messageKey
	plural string
	kind   i18n.PluralKind
}

// messageKey is one key of a keys= declaration and its generated constant.
type messageKey struct{ key, constant string }

// keys are the catalogue keys the declaration registers.
func (o *messageOptions) keys() []string {
	if o.family == nil {
		return []string{o.key}
	}
	result := make([]string, len(o.family))
	for i, entry := range o.family {
		result[i] = entry.key
	}
	return result
}

// keySymbols are the package names a keys= declaration generates besides
// the message function.
func (o *messageOptions) keySymbols(name string) []string {
	if o.family == nil {
		return nil
	}
	result := []string{name + "Key", name + "Registrations", "foundry" + name + "Messages"}
	for _, entry := range o.family {
		result = append(result, entry.constant)
	}
	return result
}

// messageFamily validates a keys= list and derives each constant from the
// declaration name and the words of its key.
func messageFamily(name, list string) ([]messageKey, error) {
	var result []messageKey
	seen := make(map[string]bool)
	constants := make(map[string]string)
	for _, key := range strings.Split(list, ",") {
		if i18n.MessageKey(key).Validate() != nil {
			return nil, fmt.Errorf("message keys require semantic keys separated by commas")
		}
		if seen[key] {
			return nil, fmt.Errorf("message keys repeat %q", key)
		}
		seen[key] = true
		words := strings.FieldsFunc(key, func(r rune) bool { return r == '.' || r == '_' || r == '-' })
		constant := name + "Key" + exportedName(strings.Join(words, "_"))
		if previous, exists := constants[constant]; exists {
			return nil, fmt.Errorf("message keys %q and %q both generate the constant %s", previous, key, constant)
		}
		constants[constant] = key
		result = append(result, messageKey{key, constant})
		if len(result) > i18n.MaxMessages {
			return nil, fmt.Errorf("message keys declare too many keys")
		}
	}
	return result, nil
}

func discoverMessage(p *packageInput, spec *ast.TypeSpec, named *types.Named, args map[string]string) (dtoDeclaration, error) {
	d, err := discoverDTO(p, spec, named, nil)
	if err != nil {
		return d, err
	}
	for key := range args {
		if key != "key" && key != "keys" && key != "plural" && key != "kind" {
			return d, p.diagnostic(spec.Pos(), "unknown message declaration option")
		}
	}
	options := &messageOptions{key: args["key"], plural: args["plural"], kind: i18n.PluralKind(args["kind"])}
	list, family := args["keys"]
	if family {
		if _, single := args["key"]; single {
			return d, p.diagnostic(spec.Pos(), "message declares key= or keys=, not both")
		}
		options.family, err = messageFamily(spec.Name.Name, list)
		if err != nil {
			return d, p.diagnostic(spec.Pos(), err.Error())
		}
	}
	if !family && i18n.MessageKey(options.key).Validate() != nil || options.plural != "" && !i18n.ParameterName(options.plural) {
		return d, p.diagnostic(spec.Pos(), "message requires a semantic key and valid plural parameter")
	}
	if options.plural != "" && options.kind == "" {
		options.kind = i18n.Cardinal
	}
	if options.plural == "" && options.kind != "" || options.kind != "" && options.kind != i18n.Cardinal && options.kind != i18n.Ordinal {
		return d, p.diagnostic(spec.Pos(), "message plural kind requires a parameter and cardinal or ordinal")
	}
	d.http = "none"
	d.message = options
	return d, nil
}
func validateMessageSchema(p *packageInput, d dtoDeclaration) error {
	schema := contract.Schema{Root: dtoTypeID(d.typ)}
	for _, node := range d.nodes {
		if node.codec != nil {
			return p.diagnostic(node.position, "message parameters cannot use custom JSON contracts")
		}
		wire := node.wire
		if node.enum != nil {
			base, ok := node.enum.Underlying().(*types.Basic)
			if !ok || !dtoBasicType(base, &wire) {
				return p.diagnostic(node.position, "message enum must have a scalar wire type")
			}
		}
		schema.Types = append(schema.Types, wire)
	}
	// Every key of a declaration shares one parameter signature.
	_, err := message.Describe(i18n.MessageKey(d.message.keys()[0]), schema, message.Options{Plural: d.message.plural, Kind: d.message.kind})
	if err != nil {
		return fmt.Errorf("%s: message requires required nonnullable text, boolean, integer or decimal parameters and a numeric plural argument", d.position)
	}
	return nil
}
func validateEnumLabels(prefix string) error {
	if prefix != "" && i18n.MessageKey(prefix).Validate() != nil {
		return fmt.Errorf("enum labels require a semantic message prefix")
	}
	return nil
}

func validateEnumCaseLabels(e enum) error {
	if e.labels == "" {
		return nil
	}
	seen := make(map[i18n.MessageKey]bool, len(e.values))
	for _, value := range e.values {
		key, err := e.labelKey(value)
		if err != nil {
			return err
		}
		if key.Validate() != nil || seen[key] {
			return fmt.Errorf("enum label keys are invalid or repeated")
		}
		seen[key] = true
	}
	return nil
}

// labelKey is a case's message key: the labels prefix and the case's
// snake-case Go name, without the enum type's name when trimType is set.
func (e enum) labelKey(value enumValue) (i18n.MessageKey, error) {
	name := value.name
	if e.trimType {
		rest, found := strings.CutPrefix(name, e.name)
		if !found || rest == "" || !(rest[0] >= 'A' && rest[0] <= 'Z' || rest[0] >= '0' && rest[0] <= '9') {
			return "", fmt.Errorf("enum %s derives label keys with trim_type=true, but constant %s does not begin with %s followed by a word", e.name, value.name, e.name)
		}
		name = rest
	}
	return i18n.MessageKey(e.labels + "." + snake(name)), nil
}
