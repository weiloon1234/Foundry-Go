package generate

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"

	"github.com/weiloon1234/Foundry-Go/internal/modelmeta"
)

// A declaration unit preserves a whole const group (and therefore iota), while
// individual type/value declarations can be selected by dependency reachability.
type declarationUnit struct {
	file        int
	decl        ast.Decl
	names, refs []string
	annotation  string
	alias       bool
}

// declarationFiles returns the source files reduced to the //foundry: declarations
// and the symbols needed to understand them, for the declaration type check.
// Everything else is checked in the complete overlay; unrelated aliases, functions
// and constants may reference generated types.
func (p *packageInput) declarationFiles() ([]*ast.File, error) {
	modelNames := make(map[string]bool)
	for _, spec := range modelTypeSpecs(p.files) {
		modelNames[spec.Name.Name] = true
	}
	var units []declarationUnit
	var unionStubs []ast.Decl
	var modelStubs []string
	// stringStubs are the string types that unions and keys= messages generate.
	var stringStubs []string
	stubbed := make(map[string]bool)
	index := make(map[string]int)
	enumNames := make(map[string]bool)
	declarationMethods := make(map[string][]int)
	p.defined = make(map[string]bool)
	p.definedAt = make(map[string]token.Pos)
	p.methods = make(map[string]map[string]token.Pos)
	add := func(unit declarationUnit) {
		for _, name := range unit.names {
			index[name] = len(units)
			p.defined[name] = true
		}
		units = append(units, unit)
	}
	for fileIndex, file := range p.files {
		for _, decl := range file.syntax.Decls {
			p.recordHandwritten(decl)
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					copy := *decl
					if decl.Type.TypeParams != nil && decl.Type.TypeParams.NumFields() > 0 {
						copy.Body = &ast.BlockStmt{}
					} else {
						copy.Body = nil
					}
					add(declarationUnit{file: fileIndex, decl: &copy, names: []string{decl.Name.Name}, refs: references(decl.Type)})
				} else if len(decl.Recv.List) == 1 && (declarationMethod(decl.Name.Name) || modelNames[receiverTypeName(decl.Recv.List[0].Type)] && modelmeta.FieldMethodPrefix(decl.Name.Name) != "") {
					// Codec and contract discovery need signatures on a fresh
					// checkout. Bodies may reference generated declarations.
					owner := receiverTypeName(decl.Recv.List[0].Type)
					copy := *decl
					copy.Body = nil
					declarationMethods[owner] = append(declarationMethods[owner], len(units))
					add(declarationUnit{file: fileIndex, decl: &copy, refs: references(decl.Type)})
				}
			case *ast.GenDecl:
				if decl.Tok == token.IMPORT {
					continue
				}
				if decl.Tok == token.CONST {
					unit := declarationUnit{file: fileIndex, decl: decl}
					for _, spec := range decl.Specs {
						value := spec.(*ast.ValueSpec)
						for _, name := range value.Names {
							unit.names = append(unit.names, name.Name)
						}
						unit.refs = append(unit.refs, valueReferences(value)...)
					}
					add(unit)
					continue
				}
				for _, spec := range decl.Specs {
					copy := *decl
					copy.Specs = []ast.Spec{spec}
					unit := declarationUnit{file: fileIndex, decl: &copy}
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						comments := spec.Doc
						if comments == nil {
							comments = decl.Doc
						}
						kind, args, err := directive(comments)
						if err != nil {
							if isModelDirective(comments) {
								return nil, modelError(p, spec.Pos(), spec.Name.Name, "", err.Error())
							}
							return nil, p.diagnostic(spec.Pos(), err.Error())
						}
						if kind == "union" {
							name := args["name"]
							if !token.IsIdentifier(name) || !token.IsExported(name) {
								return nil, p.diagnostic(spec.Pos(), "union name must be an exported Go identifier")
							}
							unionStubs = append(unionStubs, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{Name: ast.NewIdent(name), Type: &ast.StructType{Fields: &ast.FieldList{}}}}})
							stubbed[name] = true
							stringStubs = append(stringStubs, name+"Kind")
						}
						if _, family := args["keys"]; family && kind == "message" {
							stringStubs = append(stringStubs, spec.Name.Name+"Key")
						}
						unit.annotation = kind
						unit.names = []string{spec.Name.Name}
						unit.alias = spec.Assign.IsValid()
						if kind == "enum" {
							enumNames[spec.Name.Name] = true
						}
						typeCopy := *spec
						copy.Specs = []ast.Spec{&typeCopy}
						unit.refs = references(typeCopy.Type)
						if kind == "model" {
							tableType := spec.Name.Name + "Table"
							if modelmeta.ModelIdentifier(tableType) {
								modelStubs = append(modelStubs, tableType)
							}
							for _, name := range []string{args["hooks"], args["retrieval"], args["scopes"]} {
								if name != "" {
									unit.refs = append(unit.refs, name)
								}
							}
							if st, ok := spec.Type.(*ast.StructType); ok {
								for _, field := range st.Fields.List {
									if field.Tag == nil {
										continue
									}
									raw, err := strconv.Unquote(field.Tag.Value)
									if err != nil {
										continue
									}
									tag, err := modelmeta.ParseModelTag(raw)
									if err != nil {
										continue
									}
									for _, name := range []string{tag.Mutate, tag.Codec} {
										if name != "" {
											unit.refs = append(unit.refs, name)
										}
									}
									if tag.Input != "" {
										if expr, err := parser.ParseExpr(tag.Input); err == nil {
											unit.refs = append(unit.refs, references(expr)...)
										}
									}
								}
							}
						}
						if spec.TypeParams != nil {
							unit.refs = append(unit.refs, references(spec.TypeParams)...)
						}
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							unit.names = append(unit.names, name.Name)
						}
						unit.refs = valueReferences(spec)
					}
					add(unit)
				}
			}
		}
	}
	selected := make(map[int]bool)
	for i, unit := range units {
		if unit.annotation != "" {
			selected[i] = true
		}
	}
	// Include all constants that can inherit an enum type, including aliases and
	// inferred constants in other groups. discoverEnum confirms actual Go types.
	for changed := true; changed; {
		changed = false
		for i, unit := range units {
			gen, ok := unit.decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.CONST && !unit.alias) {
				continue
			}
			if !intersects(unit.refs, enumNames) {
				continue
			}
			selected[i] = true
			for _, name := range unit.names {
				if !enumNames[name] {
					enumNames[name] = true
					changed = true
				}
			}
		}
	}
	var queue []int
	for i := range units {
		if selected[i] {
			queue = append(queue, i)
		}
	}
	for next := 0; next < len(queue); next++ {
		for _, name := range units[queue[next]].names {
			for _, i := range declarationMethods[name] {
				if !selected[i] {
					selected[i] = true
					queue = append(queue, i)
				}
			}
		}
		for _, name := range units[queue[next]].refs {
			if i, ok := index[name]; ok && !selected[i] {
				selected[i] = true
				queue = append(queue, i)
			}
		}
	}
	files := make([]*ast.File, len(p.files))
	for i, source := range p.files {
		copy := *source.syntax
		copy.Decls = nil
		for _, decl := range source.syntax.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.IMPORT {
				copy.Decls = append(copy.Decls, decl)
			}
		}
		files[i] = &copy
	}
	for i, unit := range units {
		if selected[i] {
			files[unit.file].Decls = append(files[unit.file].Decls, unit.decl)
		}
	}
	// A handwritten or already stubbed name keeps one declaration, so that
	// discovery reports the collision instead of the type checker.
	stub := func(name string, typ ast.Expr) {
		if _, exists := p.definedAt[name]; !exists && !stubbed[name] {
			stubbed[name] = true
			unionStubs = append(unionStubs, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{Name: ast.NewIdent(name), Type: typ}}})
		}
	}
	for _, name := range modelStubs {
		stub(name, &ast.StructType{Fields: &ast.FieldList{}})
	}
	for _, name := range stringStubs {
		stub(name, ast.NewIdent("string"))
	}
	if len(unionStubs) != 0 {
		files = append(files, &ast.File{Name: ast.NewIdent(p.name), Decls: unionStubs})
	}
	return files, nil
}

// recordHandwritten locates package-level names and methods, including those
// omitted from declaration analysis, for generated-symbol collision reports.
func (p *packageInput) recordHandwritten(decl ast.Decl) {
	record := func(name *ast.Ident) {
		if name.Name == "_" || name.Name == "init" {
			return
		}
		if _, exists := p.definedAt[name.Name]; !exists {
			p.definedAt[name.Name] = name.Pos()
		}
	}
	switch decl := decl.(type) {
	case *ast.FuncDecl:
		if decl.Recv == nil {
			record(decl.Name)
			return
		}
		if len(decl.Recv.List) != 1 {
			return
		}
		owner := receiverTypeName(decl.Recv.List[0].Type)
		if p.methods[owner] == nil {
			p.methods[owner] = make(map[string]token.Pos)
		}
		p.methods[owner][decl.Name.Name] = decl.Name.Pos()
	case *ast.GenDecl:
		for _, spec := range decl.Specs {
			switch spec := spec.(type) {
			case *ast.TypeSpec:
				record(spec.Name)
			case *ast.ValueSpec:
				for _, name := range spec.Names {
					record(name)
				}
			}
		}
	}
}

// declarationMethod identifies signatures needed before generated output exists.
// Keep factory signatures for analysis while their bodies remain in the full
// overlay; a contract body may legitimately call another generated descriptor.
func declarationMethod(name string) bool {
	return jsonCodecMethod(name) || name == "FoundryIdentity" || name == "JSONContract" || name == "JSONKeyContract"
}

func receiverTypeName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return expr.Sel.Name
	case *ast.StarExpr:
		return receiverTypeName(expr.X)
	case *ast.ParenExpr:
		return receiverTypeName(expr.X)
	case *ast.IndexExpr:
		return receiverTypeName(expr.X)
	case *ast.IndexListExpr:
		return receiverTypeName(expr.X)
	}
	return ""
}

func valueReferences(spec *ast.ValueSpec) []string {
	refs := references(spec.Type)
	for _, value := range spec.Values {
		refs = append(refs, references(value)...)
	}
	return refs
}
func references(node ast.Node) []string {
	if node == nil {
		return nil
	}
	var result []string
	ast.Inspect(node, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Ident:
			result = append(result, node.Name)
		case *ast.SelectorExpr:
			result = append(result, references(node.X)...)
			return false
		case *ast.Field:
			result = append(result, references(node.Type)...)
			return false
		}
		return true
	})
	return result
}
func intersects(names []string, set map[string]bool) bool {
	for _, name := range names {
		if set[name] {
			return true
		}
	}
	return false
}
