// Package validation provides typed rules and owned validation diagnostics.
// Generated declarations compose these same rules; transport adapters own
// decoding, presence discovery and HTTP error mapping.
package validation

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// RuleID identifies a rule independently of its public message. Built-in IDs
// use the reserved foundry namespace; application rules use semantic IDs.
type RuleID string

// Kind identifies validation metadata kinds.
type Kind string

const (
	// LeafKind is a single check, described by Spec, with no children.
	LeafKind Kind = "rule"
	// AllKind runs every child in declaration order and collects all their failures.
	AllKind Kind = "all"
	// BailKind runs its children in declaration order and stops after the first one that fails.
	BailKind Kind = "bail"
	// FieldKind applies its one child to the property named by Field.
	FieldKind Kind = "field"
	// CompareKind applies its one child to the pair of properties Field and OtherField; failures use Field's path.
	CompareKind Kind = "compare"
	// OptionalKind runs its child only on a supplied value, including a supplied zero.
	OptionalKind Kind = "optional"
	// NullableKind runs its child only on a value that is not explicit null.
	NullableKind Kind = "nullable"
	// EachKind runs its child on every element of a list and reports at the element's index.
	EachKind Kind = "each"
	// WhenKind runs its second child only when its first, the condition, passes; the condition's issues are not reported.
	WhenKind Kind = "when"
	// UnlessKind runs its second child only when its first, the condition, rejects; the condition's issues are not reported.
	UnlessKind Kind = "unless"
	// PointerKind runs its child on the pointed-to value and skips a nil pointer.
	PointerKind Kind = "pointer"
	// EachKeyKind runs its child on every key of a map, in ascending key order.
	EachKeyKind Kind = "each_key"
	// EachValueKind runs its child on every value of a map, in ascending key order, and reports at the entry's path.
	EachValueKind Kind = "each_value"
)

// Parameter is declaration metadata, never a received field value. Values are
// bounded, valid JSON and copied at construction and inspection boundaries.
type Parameter struct {
	// Name identifies the argument, such as "min"; it is a semantic identifier, unique within one Spec.
	Name string `json:"name"`
	// Value is the argument as JSON, stored compacted and at most 16 KiB in that form. It is published in contract
	// metadata, so never put a secret here.
	Value json.RawMessage `json:"value"`
}

// Spec is a custom rule's public declaration. Message contains approved static
// public text; an execution error's text is never used as a validation message.
type Spec struct {
	// ID identifies the rule and becomes the issue code; it must be a semantic identifier, and the foundry. prefix is reserved for built-in rules.
	ID RuleID `json:"id"`
	// Message is the public text of the failure; it must not be empty. A set Translation is rendered in its place.
	Message string `json:"message"`
	// Parameters are the rule's public arguments, published with it in contract metadata; at most 64.
	Parameters []Parameter `json:"parameters,omitempty"`
	// Translation is an optional message for failures, rendered from the catalog by Localize and otherwise from its
	// English fallback. Its text parameters attribute and other receive field labels; WithTranslation sets it.
	Translation *i18n.MessageRecipe `json:"translation,omitempty"`
}

// Description is an owned rule tree. Kind defines composition; Spec describes
// a leaf. Field carries a declared wire name; Label is its optional static
// display name. OtherField/OtherLabel describe a comparison target. ServerOnly
// marks rules whose behavior cannot be promised by a browser validator.
// Transformed marks a leaf or collection whose Go value differs from its wire
// form (a named type with its own codec, json.Number, []byte): its bounds count
// the decoded value, so a client must not apply them to the wire text. A
// transformed rule is always ServerOnly; a ServerOnly rule need not be
// transformed (its check is simply not implemented by the browser validator).
type Description struct {
	// Kind says how the node is composed, which decides the other fields that are set and what Children mean.
	Kind Kind `json:"kind"`
	// Field is the wire name of a FieldKind node's property or a CompareKind node's first operand; else empty.
	Field string `json:"field,omitempty"`
	// OtherField is the wire name of a CompareKind node's second operand; empty on other kinds.
	OtherField string `json:"other_field,omitempty"`
	// Label is the static display name of Field set with WithLabel; without it or a translated LabelKey,
	// messages use the wire name.
	Label string `json:"label,omitempty"`
	// OtherLabel is the static display name of OtherField set with WithLabel; without it or a translated
	// OtherLabelKey, messages use the wire name.
	OtherLabel string `json:"other_label,omitempty"`
	// LabelKey is the translation key of Field's name set with WithLabelKey; Label or the wire name is the fallback.
	LabelKey i18n.MessageKey `json:"label_key,omitempty"`
	// OtherLabelKey is the translation key of OtherField's name; OtherLabel or the wire name is the fallback.
	OtherLabelKey i18n.MessageKey `json:"other_label_key,omitempty"`
	// Spec declares the check of a LeafKind node and is nil on every other kind.
	Spec *Spec `json:"spec,omitempty"`
	// ServerOnly marks a check a client validator must skip; a composite node also carries it when a descendant does.
	ServerOnly bool `json:"server_only,omitempty"`
	// Transformed tells a client to derive no input limits from this node or below. Only LeafKind and EachKind
	// nodes may set it, always together with ServerOnly.
	Transformed bool `json:"transformed,omitempty"`
	// Children are the nested nodes in declaration order: none for LeafKind, at least one for AllKind and BailKind,
	// the condition then its rules for WhenKind and UnlessKind, and exactly one for every other kind.
	Children []Description `json:"children,omitempty"`
}

const maxDeclarationText = 16384
const maxParameters = 64
const maxRuleNodes = 4096
const maxDescriptionBytes = 1 << 20

func infoBytes(info Description) int {
	size := len(info.Kind) + len(info.Field) + len(info.OtherField) + len(info.Label) + len(info.OtherLabel) + len(info.LabelKey) + len(info.OtherLabelKey)
	if info.Spec != nil {
		size += len(info.Spec.ID) + len(info.Spec.Message)
		if info.Spec.Translation != nil {
			data, _ := json.Marshal(info.Spec.Translation)
			size += len(data)
		}
		for _, p := range info.Spec.Parameters {
			size += len(p.Name) + len(p.Value)
		}
	}
	return size
}

func validText(text string, empty bool) bool {
	return (empty || text != "") && len(text) <= maxDeclarationText && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

func copySpec(spec Spec) (Spec, error) {
	if !identifier.Semantic(string(spec.ID)) || !validText(spec.Message, false) || len(spec.Parameters) > maxParameters {
		return Spec{}, invalid("invalid validation rule declaration")
	}
	result := spec
	result.Parameters = slices.Clone(spec.Parameters)
	names := make(map[string]bool, len(spec.Parameters))
	for i, parameter := range spec.Parameters {
		if !identifier.Semantic(parameter.Name) || names[parameter.Name] {
			return Spec{}, invalid("invalid or duplicate validation rule parameter")
		}
		names[parameter.Name] = true
		// Values are stored and measured in compact form, because a decoded
		// document keeps the indentation of its source.
		var compact bytes.Buffer
		if json.Compact(&compact, parameter.Value) != nil {
			return Spec{}, invalid("invalid validation rule parameter value")
		}
		if _, err := jsonwire.Decode(compact.Bytes(), jsonwire.Limits{Bytes: maxDeclarationText, Depth: jsonwire.MaxDepth, Nodes: maxRuleNodes}); err != nil {
			return Spec{}, invalid("invalid validation rule parameter value")
		}
		result.Parameters[i].Value = compact.Bytes()
	}
	if spec.Translation != nil {
		prepared, err := spec.Translation.Prepare()
		if err != nil {
			return Spec{}, err
		}
		if err := validateLabelParameters(prepared.Description().Definition); err != nil {
			return Spec{}, err
		}
		owned := prepared.Description()
		result.Translation = &owned
	}
	return result, nil
}

func cloneDescription(info Description) Description {
	if info.Spec != nil {
		spec := *info.Spec
		spec.Parameters = slices.Clone(spec.Parameters)
		for i := range spec.Parameters {
			spec.Parameters[i].Value = slices.Clone(spec.Parameters[i].Value)
		}
		if spec.Translation != nil {
			recipe := cloneRecipe(*spec.Translation)
			spec.Translation = &recipe
		}
		info.Spec = &spec
	}
	info.Children = slices.Clone(info.Children)
	for i := range info.Children {
		info.Children[i] = cloneDescription(info.Children[i])
	}
	return info
}

func invalid(message string) error { return safeerror.NewFault(fault.Invalid, message) }

func cloneRecipe(recipe i18n.MessageRecipe) i18n.MessageRecipe {
	recipe.Definition.Parameters = slices.Clone(recipe.Definition.Parameters)
	recipe.Arguments = slices.Clone(recipe.Arguments)
	owned := make(map[i18n.PluralForm]string, len(recipe.Fallback))
	for form, text := range recipe.Fallback {
		owned[form] = text
	}
	recipe.Fallback = owned
	return recipe
}
