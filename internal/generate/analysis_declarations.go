package generate

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
)

// ModelDeclaration is a //foundry:model struct of an analysed package. Malformed
// directives are not returned: generation reports them. Option values and the
// declared type are not validated here.
type ModelDeclaration struct {
	Spec  *ast.TypeSpec
	Table string
	args  map[string]string
}

// ModelDeclarations lists the model structs declared in files, in source order.
func ModelDeclarations(files []*ast.File) []ModelDeclaration {
	var result []ModelDeclaration
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				typeSpec := spec.(*ast.TypeSpec)
				comments := typeSpec.Doc
				if comments == nil {
					comments = gen.Doc
				}
				kind, args, err := directive(comments)
				if err == nil && kind == "model" {
					result = append(result, ModelDeclaration{Spec: typeSpec, Table: args["table"], args: args})
				}
			}
		}
	}
	return result
}

// InsertModel says what an insert of a model must supply, by the rules generation uses.
type InsertModel struct {
	Key      string            // Go name of the primary key field
	Hooks    bool              // the model has hooks=, and a hook can fill any field
	Required []string          // fields that neither the ORM nor the database fills, in source order
	Members  map[string]string // member of the generated table to field
}

// InsertModel reads the model typeName of the package. ok is false when the
// package has no //foundry:model struct of that name that generation accepts.
func (p *AnalysisPackage) InsertModel(typeName string) (InsertModel, bool) {
	for _, declaration := range ModelDeclarations(p.Syntax) {
		if declaration.Spec.Name.Name != typeName {
			continue
		}
		object, ok := p.Types.Scope().Lookup(typeName).(*types.TypeName)
		if !ok || object.IsAlias() {
			break
		}
		named, ok := object.Type().(*types.Named)
		if !ok || named.TypeParams().Len() != 0 {
			break
		}
		input := &packageInput{path: p.Types.Path(), types: p.Types, fset: p.Fset, importer: p.Importer, declarationsOnly: true}
		d, err := discoverModel(input, declaration.Spec, named, declaration.args)
		if err != nil {
			break
		}
		return insertModel(d), true
	}
	return InsertModel{}, false
}

func insertModel(d modelDeclaration) InsertModel {
	result := InsertModel{Key: d.key, Hooks: d.hooks != "", Members: make(map[string]string)}
	for _, f := range d.fields {
		if f.member != "" {
			result.Members[f.member] = f.field.Name()
		}
		managed := f.carrier == "CreatedAt" || f.carrier == "UpdatedAt"
		if !f.slot && !f.nullable && !f.tag.DatabaseDefault && !managed && !(f.key && generatedKey(f)) {
			result.Required = append(result.Required, f.field.Name())
		}
	}
	return result
}

// generatedKey reports a key that the ORM fills when an insert omits it. Match
// writePlan.conventionsFor in database/orm.
func generatedKey(f modelField) bool {
	named, ok := types.Unalias(f.stored).(*types.Named)
	return ok && isNamed(named, framework+"/model", "ID") && (f.input == nil || types.Identical(f.input, f.field.Type()))
}

// EnumCase is one wire value of an enum type. Value is the string itself for a
// string enum and the decimal digits for an integer enum.
type EnumCase struct {
	Name    string
	Value   string
	Integer bool
	Pos     token.Pos
}

// EnumCases returns the cases of the enum type typeName declared in the package,
// in source order, by the case rules generation uses. ok is false when the
// package declares no string or integer type of that name with a case, or one of
// its constants cannot be classified: an unexported constant with its own value,
// or an ignore directive followed by other text. The //foundry:enum directive is
// not checked.
func (p *AnalysisPackage) EnumCases(typeName string) (cases []EnumCase, ok bool) {
	object, isType := p.Types.Scope().Lookup(typeName).(*types.TypeName)
	if !isType || object.IsAlias() {
		return nil, false
	}
	named, isNamed := object.Type().(*types.Named)
	if !isNamed {
		return nil, false
	}
	base, isBasic := named.Underlying().(*types.Basic)
	if !isBasic || base.Kind() == types.Uintptr || (base.Info()&types.IsInteger == 0 && base.Kind() != types.String) {
		return nil, false
	}
	constants, rejected := enumCaseConstants(p.Types.Scope(), enumConstants(p.Syntax), named)
	if rejected != nil {
		return nil, false
	}
	for _, c := range constants {
		entry := EnumCase{Name: c.Name(), Pos: c.Pos(), Integer: base.Kind() != types.String}
		if entry.Integer {
			entry.Value = c.Val().ExactString()
		} else {
			entry.Value = constant.StringVal(c.Val())
		}
		cases = append(cases, entry)
	}
	sort.SliceStable(cases, func(i, j int) bool {
		a, b := p.Fset.Position(cases[i].Pos), p.Fset.Position(cases[j].Pos)
		if a.Filename != b.Filename {
			return a.Filename < b.Filename
		}
		return a.Offset < b.Offset
	})
	return cases, len(cases) != 0
}
