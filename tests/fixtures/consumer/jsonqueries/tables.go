package jsonqueries

import (
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/decimal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// DocumentLinks declares the relation from Document to Policy, whose key is JSON.
var DocumentLinks = struct {
	Policy orm.BelongsTo[Document, Policy]
}{
	Policy: orm.BelongsToOf(Documents.Policy, Documents.PolicyID, Policies.Key()),
}

// Theme chooses the reader appearance; omitted uses the application default.
// It binds the payload field once for scoped JSON traversal.
var Theme = expr.JSONFieldOf(func(p *Preferences) *value.Optional[string] { return &p.Theme })

var LabelsField = expr.JSONFieldOf(func(p *Preferences) *value.Optional[map[string]string] { return &p.Labels })

var QuotaField = expr.JSONFieldOf(func(p *Preferences) *value.Optional[decimal.Decimal] { return &p.Quota })

// doc-example:begin json-models
var ProfileField = expr.JSONFieldOf(func(p *Preferences) *value.Optional[Profile] { return &p.Profile })

var NameField = expr.JSONFieldOf(func(p *Profile) *string { return &p.Name })

var AgeField = expr.JSONFieldOf(func(p *Profile) *int64 { return &p.Age })

// doc-example:end json-models

// doc-example:begin json-models-2
func ProfileAgeQuery() rows.Scalar[Document, value.Nullable[int64]] {
	profile := expr.JSONOptional(expr.JSONProperty(expr.JSONRoot(expr.Value(Documents.Settings)), ProfileField))
	age := expr.OrderNullableRow(expr.JSONScalar(expr.JSONProperty(profile, AgeField), codec.Signed[int64]()))
	return rows.SelectScalar(rows.From(expr.Where(Documents.Query(), expr.NullableEq(age, 42))), expr.AsSelected(age))
}

// doc-example:end json-models-2

// doc-example:begin json-list-element
func TaggedDocuments(tag string) orm.Query[Document] {
	return Documents.Query().Where(orm.ContainsElement(Documents.Tags, tag))
}

// doc-example:end json-list-element

var NicknameField = expr.JSONFieldOf(func(p *Profile) **string { return &p.Nickname })

var ScoresField = expr.JSONFieldOf(func(p *Profile) *[]int64 { return &p.Scores })

var AttributesField = expr.JSONFieldOf(func(p *Profile) *map[int]string { return &p.Attributes })

var NextField = expr.JSONFieldOf(func(p *Profile) **Profile { return &p.Next })

var QuotedField = expr.JSONFieldOf(func(p *Profile) *string { return &p.Quoted })

var OddField = expr.JSONFieldOf(func(p *Profile) *string { return &p.Odd })

func policyKeyCodec() codec.Codec[value.JSON[PolicyKey]] { return codec.JSON[PolicyKey]() }

// doc-example:begin validate-json-fields
func validateJSONDeclarations() error {
	if err := ProfileField.Validate(); err != nil {
		return err
	}
	if err := NameField.Validate(); err != nil {
		return err
	}
	return AgeField.Validate()
}

// doc-example:end validate-json-fields
