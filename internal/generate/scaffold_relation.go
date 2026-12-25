package generate

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/publication"
)

const relationPackage = framework + "/database/relation"

// RelationOptions adds one relation between two models of an existing package:
// the relation field on the model and its entry in <Model>Links.
type RelationOptions struct {
	Dir string
	// Name is Model.Field.
	Name string
	// Exactly one of BelongsTo and HasMany names the related model.
	BelongsTo string
	HasMany   string
	// Key is the foreign-key field: on the model for belongs-to, on the related
	// model for has-many. The other side is that model's primary key.
	Key string
	// Framework identifies the running tool's release. A known version that
	// differs from the consumer's selected framework fails before the models change.
	Framework   frameworkinfo.Build
	listExports exportLister
}

type relationRequest struct {
	owner, field, related string
	many                  bool
}

func (o RelationOptions) request() (relationRequest, error) {
	exported := func(name string) bool { return len(name) <= 128 && token.IsIdentifier(name) && ast.IsExported(name) }
	owner, field, _ := strings.Cut(o.Name, ".")
	r := relationRequest{owner: owner, field: field, related: o.BelongsTo + o.HasMany, many: o.HasMany != ""}
	if !exported(owner) || !exported(field) {
		return r, fmt.Errorf("relation needs Model.Field with exported Go names, such as Order.Buyer")
	}
	if (o.BelongsTo == "") == (o.HasMany == "") {
		return r, fmt.Errorf("relation needs exactly one of --belongs-to and --has-many")
	}
	if !exported(r.related) {
		return r, fmt.Errorf("relation needs the exported name of a related model of the same package")
	}
	if !exported(o.Key) {
		return r, fmt.Errorf("relation needs --key, the exported foreign-key field")
	}
	return r, nil
}

// ValidateRelation checks options without loading packages or touching files.
func ValidateRelation(options RelationOptions) error {
	_, err := options.request()
	return err
}

// AddRelation edits the handwritten model sources. The edited package is
// generated and type-checked in memory first; a refusal writes nothing. It
// returns the changed files and publishes no generated output.
func AddRelation(ctx context.Context, options RelationOptions) ([]string, error) {
	request, err := options.request()
	if err != nil {
		return nil, err
	}
	options.Dir, err = filepath.Abs(options.Dir)
	if err != nil {
		return nil, err
	}
	tree, err := prepareRecovery(ctx, Options{Dir: options.Dir})
	if err != nil {
		return nil, err
	}
	graph, err := loadGraph(ctx, options.Dir, false, tree, []string{relationPackage, ormPackage}, options.listExports)
	if err != nil {
		return nil, err
	}
	// Refused before the stale check, which a mismatched tool can also fail.
	if err := graph.checkFramework(options.Framework); err != nil {
		return nil, err
	}
	writes, err := graph.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if len(writes) != 1 {
		return nil, fmt.Errorf("relations require one existing Go package")
	}
	if len(writes[0].plan.Changes) != 0 {
		return nil, fmt.Errorf("generated output is stale; run foundry generate for the consumer before adding a relation")
	}
	input := writes[0].input
	analysis, err := graph.loadPackage(ctx, input.path)
	if err != nil {
		return nil, err
	}
	declared, err := discover(analysis)
	if err != nil {
		return nil, err
	}
	order, updated, err := editRelation(analysis, declared.models, request, options.Key)
	if err != nil {
		return nil, err
	}
	overlay := make(map[string][]byte, len(updated))
	for name, data := range updated {
		overlay[filepath.Join(input.dir, name)] = data
	}
	proposed := graph.withOverlay(overlay)
	proposed.packages = maps.Clone(graph.packages)
	listed := proposed.packages[input.path]
	listed.GoFiles = slices.DeleteFunc(slices.Clone(listed.GoFiles), func(name string) bool { _, edited := updated[name]; return edited })
	proposed.packages[input.path] = listed
	if _, err := proposed.prepare(ctx); err != nil {
		return nil, fmt.Errorf("relation %s is refused: %w", options.Name, err)
	}
	if err := replaceSources(ctx, graph, writes[0], order, updated); err != nil {
		return nil, err
	}
	paths := make([]string, len(order))
	for i, name := range order {
		paths[i] = filepath.Join(input.dir, name)
	}
	return paths, nil
}

type sourceInsert struct {
	offset int
	text   string
}

// columnHandle selects a field on its generated table. A key has a member of its
// own only when its tag declares one; Table.Key always returns it.
func columnHandle(f modelField) string {
	if f.member == "" {
		return "Key()"
	}
	return f.member
}

// editRelation returns the changed sources, the model's file first.
func editRelation(p *packageInput, models []modelDeclaration, r relationRequest, key string) ([]string, map[string][]byte, error) {
	find := func(name string) (modelDeclaration, error) {
		for _, d := range models {
			if d.name == name {
				return d, nil
			}
		}
		return modelDeclaration{}, fmt.Errorf("%s is not a //foundry:model struct of this package", name)
	}
	owner, err := find(r.owner)
	if err != nil {
		return nil, nil, err
	}
	related, err := find(r.related)
	if err != nil {
		return nil, nil, err
	}
	if existing, _, _ := types.LookupFieldOrMethod(types.NewPointer(owner.typ), true, p.types, r.field); existing != nil {
		return nil, nil, fmt.Errorf("%s.%s already exists", r.owner, r.field)
	}
	if modelTableMember(r.field) {
		return nil, nil, fmt.Errorf("%s.%s collides with a generated Table member; choose another field name", r.owner, r.field)
	}
	column := func(d modelDeclaration, name string) (modelField, error) {
		for _, f := range d.fields {
			if f.field.Name() != name {
				continue
			}
			if f.slot || f.member == "" && !f.key {
				return f, fmt.Errorf("%s.%s has no column handle and cannot be a relation key", d.name, name)
			}
			return f, nil
		}
		return modelField{}, fmt.Errorf("%s.%s is not a persisted field", d.name, name)
	}
	// local is read from the owner's rows and foreign from the related rows.
	localModel, localName, foreignModel, foreignName := owner, key, related, related.key
	if r.many {
		localName, foreignName = owner.key, key
	}
	local, err := column(localModel, localName)
	if err != nil {
		return nil, nil, err
	}
	foreign, err := column(foreignModel, foreignName)
	if err != nil {
		return nil, nil, err
	}
	if !types.Identical(local.stored, foreign.stored) {
		return nil, nil, fmt.Errorf("key types differ: %s.%s is %s and %s.%s is %s", localModel.name, localName, types.TypeString(local.stored, types.RelativeTo(p.types)), foreignModel.name, foreignName, types.TypeString(foreign.stored, types.RelativeTo(p.types)))
	}

	links := r.owner + "Links"
	if _, exists := p.testDefinedAt[links]; exists {
		return nil, nil, fmt.Errorf("%s is declared in a test file; move it to the package sources", links)
	}
	var modelFile, linksFile *source
	var shape *ast.StructType
	var linksType *ast.StructType
	var linksValue *ast.CompositeLit
	for i := range p.files {
		file := &p.files[i]
		for _, decl := range file.syntax.Decls {
			if function, ok := decl.(*ast.FuncDecl); ok {
				if function.Recv == nil && function.Name.Name == links {
					return nil, nil, fmt.Errorf("%s is already declared as a function", links)
				}
				continue
			}
			for _, spec := range decl.(*ast.GenDecl).Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					if spec.Name.Name == links {
						return nil, nil, fmt.Errorf("%s is already declared as a type", links)
					}
					if spec.Name.Name == r.owner {
						modelFile = file
						shape, _ = spec.Type.(*ast.StructType)
					}
				case *ast.ValueSpec:
					if !slices.ContainsFunc(spec.Names, func(name *ast.Ident) bool { return name.Name == links }) {
						continue
					}
					if len(spec.Names) == 1 && len(spec.Values) == 1 && spec.Type == nil {
						linksValue, _ = spec.Values[0].(*ast.CompositeLit)
					}
					if linksValue != nil {
						linksType, _ = linksValue.Type.(*ast.StructType)
					}
					if linksType == nil {
						return nil, nil, fmt.Errorf("%s must have the form var %s = struct{ ... }{ ... } to accept an entry", links, links)
					}
					linksFile = file
				}
			}
		}
	}
	if modelFile == nil || shape == nil {
		return nil, nil, fmt.Errorf("%s must be declared as a struct literal type to accept a relation field", r.owner)
	}
	if linksType != nil {
		for _, field := range linksType.Fields.List {
			for _, name := range field.Names {
				if name.Name == r.field {
					return nil, nil, fmt.Errorf("%s.%s already exists", links, r.field)
				}
			}
		}
	} else {
		linksFile = modelFile
	}

	offset := func(pos token.Pos) int { return p.fset.Position(pos).Offset }
	newline := func(data []byte) string {
		if bytes.Contains(data, []byte("\r\n")) {
			return "\r\n"
		}
		return "\n"
	}
	inserts := make(map[*source][]sourceInsert)
	qualifier := func(file *source, importPath, name string) string {
		for _, spec := range file.syntax.Imports {
			if value, err := strconv.Unquote(spec.Path.Value); err != nil || value != importPath {
				continue
			}
			switch {
			case spec.Name == nil:
				return name + "."
			case spec.Name.Name == ".":
				return ""
			case spec.Name.Name != "_":
				return spec.Name.Name + "."
			}
		}
		inserts[file] = append(inserts[file], importInsert(file, importPath, newline(file.data), offset))
		return name + "."
	}

	slot, kind, constructor := "One", "BelongsTo", "BelongsToOf"
	if r.many {
		slot, kind, constructor = "Many", "HasMany", "HasManyOf"
	}
	relationName := qualifier(modelFile, relationPackage, "relation")
	inserts[modelFile] = append(inserts[modelFile], lineBefore(modelFile.data, offset(shape.Fields.Closing), fmt.Sprintf("\t%s %s%s[%s]", r.field, relationName, slot, r.related), newline(modelFile.data)))

	ormName := qualifier(linksFile, ormPackage, "orm")
	fieldType := fmt.Sprintf("%s%s[%s, %s]", ormName, kind, r.owner, r.related)
	value := fmt.Sprintf("%s%s(%s.%s, %s.%s, %s.%s)", ormName, constructor, owner.variable, r.field, owner.variable, columnHandle(local), related.variable, columnHandle(foreign))
	nl := newline(linksFile.data)
	if linksType == nil {
		block := []string{
			"",
			fmt.Sprintf("var %s = struct {", links),
			fmt.Sprintf("\t%s %s", r.field, fieldType),
			"}{",
			fmt.Sprintf("\t%s: %s,", r.field, value),
			"}",
			"",
		}
		text := strings.Join(block, nl)
		if !bytes.HasSuffix(linksFile.data, []byte("\n")) {
			text = nl + text
		}
		inserts[linksFile] = append(inserts[linksFile], sourceInsert{len(linksFile.data), text})
	} else {
		data := linksFile.data
		inserts[linksFile] = append(inserts[linksFile], lineBefore(data, offset(linksType.Fields.Closing), fmt.Sprintf("\t%s %s", r.field, fieldType), nl))
		keyed := true
		if len(linksValue.Elts) != 0 {
			_, keyed = linksValue.Elts[0].(*ast.KeyValueExpr)
		}
		entry := value
		if keyed {
			entry = r.field + ": " + value
		}
		closing := offset(linksValue.Rbrace)
		insert := lineBefore(data, closing, "\t"+entry+",", nl)
		// On the last element's line the element joins that line instead.
		if strings.HasPrefix(insert.text, nl) && len(linksValue.Elts) != 0 {
			end := offset(linksValue.Elts[len(linksValue.Elts)-1].End())
			if bytes.ContainsRune(data[end:closing], ',') {
				insert = sourceInsert{closing, " " + entry}
			} else {
				insert = sourceInsert{end, ", " + entry}
			}
		}
		inserts[linksFile] = append(inserts[linksFile], insert)
	}

	order := []string{modelFile.name}
	if linksFile != modelFile {
		order = append(order, linksFile.name)
	}
	updated := make(map[string][]byte, len(order))
	for file, edits := range inserts {
		updated[file.name] = applyInserts(file.data, edits)
	}
	return order, updated, nil
}

// lineBefore puts line on its own line before the closing brace at offset.
func lineBefore(data []byte, closing int, line, newline string) sourceInsert {
	start := bytes.LastIndexByte(data[:closing], '\n') + 1
	if len(bytes.TrimSpace(data[start:closing])) == 0 {
		return sourceInsert{start, line + newline}
	}
	return sourceInsert{closing, newline + line + newline}
}

func importInsert(file *source, importPath, newline string, offset func(token.Pos) int) sourceInsert {
	var last *ast.GenDecl
	for _, decl := range file.syntax.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.IMPORT {
			last = gen
		}
	}
	quoted := strconv.Quote(importPath)
	if last != nil && last.Rparen.IsValid() {
		return lineBefore(file.data, offset(last.Rparen), "\t"+quoted, newline)
	}
	// Otherwise a separate declaration follows the last import or package line.
	end := offset(file.syntax.Name.End())
	if last != nil {
		end = offset(last.End())
	}
	if next := bytes.IndexByte(file.data[end:], '\n'); next >= 0 {
		return sourceInsert{end + next + 1, "import " + quoted + newline}
	}
	return sourceInsert{len(file.data), newline + "import " + quoted + newline}
}

// applyInserts splices the edits into data. A gofmt-formatted file stays
// formatted; any other file keeps every original byte.
func applyInserts(data []byte, edits []sourceInsert) []byte {
	slices.SortStableFunc(edits, func(a, b sourceInsert) int { return a.offset - b.offset })
	var result []byte
	previous := 0
	for _, edit := range edits {
		result = append(result, data[previous:edit.offset]...)
		result = append(result, edit.text...)
		previous = edit.offset
	}
	result = append(result, data[previous:]...)
	if clean, err := format.Source(data); err == nil && bytes.Equal(clean, data) {
		if formatted, err := format.Source(result); err == nil {
			return formatted
		}
	}
	return result
}

// replaceSources swaps each handwritten file atomically under the package
// guard, after checking that no input changed. The model's field is published
// before the link that refers to it, so an interruption cannot leave a link
// without its field.
func replaceSources(ctx context.Context, graph *packageGraph, write packageWrite, order []string, updated map[string][]byte) error {
	input := write.input
	release, err := publication.AcquireGuards(input.dir, nil)
	if err != nil {
		return err
	}
	defer release()
	if err := publication.Check(input.output(), write.plan); err != nil {
		return err
	}
	if err := graph.checkSourceTree(); err != nil {
		return err
	}
	rename, closeTree, err := publication.ConfinedRename(input.dir)
	if err != nil {
		return err
	}
	defer closeTree()
	before := make(map[string]publication.File, len(order))
	staged := make(map[string]string, len(order))
	defer func() {
		for _, path := range staged {
			_ = os.Remove(path)
		}
	}()
	stage := func(data []byte, mode os.FileMode) (string, error) {
		file, err := os.CreateTemp(input.dir, ".relation-*")
		if err != nil {
			return "", err
		}
		_, err = file.Write(data)
		if err == nil {
			err = file.Chmod(mode)
		}
		if err == nil {
			err = file.Sync()
		}
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(file.Name())
			return "", err
		}
		return file.Name(), nil
	}
	for _, name := range order {
		// ReadWithin refuses symlinks and other non-regular targets.
		old, err := publication.ReadWithin(input.dir, name)
		if err != nil {
			return err
		}
		if !old.Exists {
			return fmt.Errorf("source %s changed during generation; retry", input.displayName(name))
		}
		before[name] = old
		if staged[name], err = stage(updated[name], old.Mode); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for i, name := range order {
		if err := rename(staged[name], filepath.Join(input.dir, name)); err != nil {
			for _, done := range order[:i] {
				restored, restoreErr := stage(before[done].Data, before[done].Mode)
				if restoreErr == nil {
					restoreErr = rename(restored, filepath.Join(input.dir, done))
				}
				if restoreErr != nil {
					return fmt.Errorf("publish %s: %w; restore %s also failed: %v", name, err, done, restoreErr)
				}
			}
			return fmt.Errorf("publish %s: %w", name, err)
		}
	}
	return publication.SyncGuards(input.dir, nil)
}
