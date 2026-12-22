package modelcheck

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// sqlSource is one migration SQL string with where it is written.
type sqlSource struct {
	text string
	// display is the file used in messages, relative to the checked directory when
	// it is inside it; path is the file a finding is anchored to.
	display, path string
	line          int
	// raw marks a backquoted literal, whose lines are the lines of the text.
	raw bool
}

func (s *sqlSource) lineAt(offset int) int {
	if s.raw && offset <= len(s.text) {
		return s.line + strings.Count(s.text[:offset], "\n")
	}
	return s.line
}

func (s *sqlSource) where(offset int) string {
	return fmt.Sprintf("%s:%d", s.display, s.lineAt(offset))
}

// tableKey identifies a table by schema and name, each as PostgreSQL compares
// it: a quoted name as written, an unquoted one folded to lower case.
type tableKey struct{ schema, name string }

const defaultSchema = "public"

func (k tableKey) String() string { return k.schema + "." + k.name }

// declaredKey reads a model's table as declared: name or schema.name.
func declaredKey(table string) tableKey {
	if schema, name, ok := strings.Cut(table, "."); ok && !strings.Contains(name, ".") {
		return tableKey{schema, name}
	}
	return tableKey{defaultSchema, table}
}

// tableState is what the replayed migrations say about one table.
type tableState struct {
	checks  []*checkConstraint
	columns map[string]bool
	// dynamic maps a column to where a statement the rule cannot read may have
	// written its constraints. A later enforced constraint that compares the column
	// with literals, and holds no unreadable test of it, clears it.
	dynamic map[string]string
	// opaque says why the rule knows neither all columns nor all constraints of the
	// table. It holds for each column without an entry in dynamic, watched or not,
	// so a rename to a model's table keeps it. A cleared column has an empty entry.
	opaque string
	// valueTypes maps a column to why its permitted values live in its type, a
	// domain or a database enum type. The constraint that clears dynamic clears it,
	// and so does a change to another type.
	valueTypes map[string]string
	// typed maps a column to why its type is one whose comparisons the rule does
	// not read exactly. A literal CHECK does not clear it.
	typed map[string]string
	// padded maps a column of type character(n) or bpchar to n (-1 when unbounded):
	// PostgreSQL pads its values and ignores trailing spaces when comparing them.
	padded map[string]int
	// exists says a statement the table must exist for has been seen.
	exists bool
}

// history replays migration SQL in execution order and keeps the CHECK
// constraints that are live afterwards.
type history struct {
	tables map[tableKey]*tableState
	// watch maps each table of a model to its enum columns, so a statement the
	// rule cannot read is tied to the columns it may concern.
	watch map[tableKey]map[string]bool
	// types holds the domains and database enum types the history creates, with
	// where each is created.
	types map[tableKey]string
	// searchPath says where the migration being replayed sets search_path, which
	// makes every unqualified name in it unreadable.
	searchPath string
}

func newHistory(watch map[tableKey]map[string]bool) *history {
	return &history{tables: make(map[tableKey]*tableState), watch: watch, types: make(map[tableKey]string)}
}

func (h *history) table(key tableKey) *tableState {
	if h.tables[key] == nil {
		h.tables[key] = &tableState{}
	}
	return h.tables[key]
}

func (s *tableState) addColumn(name string) {
	if s.columns == nil {
		s.columns = make(map[string]bool)
	}
	s.columns[name] = true
}

// forgetType removes what the column's type says about it.
func (s *tableState) forgetType(column string) {
	delete(s.valueTypes, column)
	delete(s.typed, column)
	delete(s.padded, column)
}

// renameColumn moves what is recorded about a column to its new name.
func (s *tableState) renameColumn(from, to string) {
	moveColumn(s.columns, from, to)
	moveColumn(s.dynamic, from, to)
	moveColumn(s.valueTypes, from, to)
	moveColumn(s.typed, from, to)
	moveColumn(s.padded, from, to)
}

func moveColumn[V any](values map[string]V, from, to string) {
	if value, ok := values[from]; ok {
		delete(values, from)
		values[to] = value
	}
}

// begin starts one migration: it looks for a search_path change anywhere in its
// SQL, because the setting changes what a name in the whole migration means.
func (h *history) begin(sources []*sqlSource) {
	h.searchPath = ""
	for _, src := range sources {
		tokens, err := scanSQL(src.text)
		if err != nil {
			continue
		}
		for _, t := range tokens {
			if (t.kind == sqlWord || t.kind == sqlString || t.kind == sqlIdent) && strings.EqualFold(t.text, "search_path") {
				h.searchPath = src.where(t.start)
				return
			}
		}
	}
}

// apply replays one SQL string. A string that cannot be tokenized is returned
// as a problem.
func (h *history) apply(src *sqlSource) (problem string) {
	tokens, err := scanSQL(src.text)
	if err != nil {
		return err.Error()
	}
	for _, statement := range splitStatements(tokens) {
		switch {
		case statement[0].word("create"):
			h.create(src, statement)
		case statement[0].word("alter"):
			h.alter(src, statement)
		case statement[0].word("drop"):
			h.drop(statement)
		case statement[0].word("do"):
			h.do(src, statement)
		case statement[0].word("update") || statement[0].word("delete") || statement[0].word("insert"):
			for _, t := range statement {
				if t.word("pg_constraint") {
					h.touchAll("a statement that changes pg_constraint at " + src.where(statement[0].start))
					break
				}
			}
		}
	}
	return ""
}

// qualifiedName reads [[catalog.]schema.]name at tokens[i] and returns the
// schema (empty when unqualified), the name and the index after it.
func qualifiedName(tokens []sqlToken, i int) (schema, name string, next int, ok bool) {
	if i >= len(tokens) || !tokens[i].name() {
		return "", "", i, false
	}
	parts := []string{tokens[i].text}
	i++
	for i+1 < len(tokens) && tokens[i].punct(".") && tokens[i+1].name() {
		parts = append(parts, tokens[i+1].text)
		i += 2
	}
	name = parts[len(parts)-1]
	if len(parts) >= 2 {
		schema = parts[len(parts)-2]
	}
	return schema, name, i, true
}

// resolve places a table name in its schema. An unqualified name in a migration
// that sets search_path cannot be placed, so every table of that name is marked
// unreadable instead.
func (h *history) resolve(schema, name string) (tableKey, bool) {
	if schema == "" {
		if h.searchPath != "" {
			h.touchNamed(name, "a search_path change at "+h.searchPath+", which makes the unqualified table names of its migration ambiguous")
			return tableKey{}, false
		}
		schema = defaultSchema
	}
	return tableKey{schema, name}, true
}

// skipWords advances past the given words in order when all are present.
func skipWords(tokens []sqlToken, i int, words ...string) int {
	for k, word := range words {
		if i+k >= len(tokens) || !tokens[i+k].word(word) {
			return i
		}
	}
	return i + len(words)
}

// elementKeywords start a table constraint, which is not a column definition.
var elementKeywords = map[string]bool{"constraint": true, "check": true, "primary": true, "unique": true, "foreign": true, "exclude": true, "like": true}

func (h *history) create(src *sqlSource, tokens []sqlToken) {
	i := 1
	for i < len(tokens) && (tokens[i].word("global") || tokens[i].word("local") || tokens[i].word("temporary") || tokens[i].word("temp") || tokens[i].word("unlogged")) {
		i++
	}
	if i < len(tokens) && (tokens[i].word("domain") || tokens[i].word("type")) {
		h.createType(src, tokens, i)
		return
	}
	if i >= len(tokens) || !tokens[i].word("table") {
		return
	}
	start := i + 1
	i = skipWords(tokens, start, "if", "not", "exists")
	ifNotExists := i != start
	schema, name, i, ok := qualifiedName(tokens, i)
	if !ok {
		return
	}
	key, ok := h.resolve(schema, name)
	if !ok {
		return
	}
	if existing := h.tables[key]; ifNotExists && existing != nil && existing.exists {
		// CREATE TABLE IF NOT EXISTS of a table that exists changes nothing.
		return
	}
	state := &tableState{exists: true}
	h.tables[key] = state
	where := src.where(tokens[0].start)
	if i >= len(tokens) || !tokens[i].punct("(") {
		h.opaqueTable(key, "a CREATE TABLE at "+where+" that does not list its columns")
		return
	}
	closeAt := matching(tokens, i)
	if closeAt < 0 {
		return
	}
	if closeAt+1 < len(tokens) && tokens[closeAt+1].word("inherits") {
		h.opaqueTable(key, "a CREATE TABLE at "+where+" that inherits constraints from another table")
	}
	elements := splitTopLevel(tokens[i+1 : closeAt])
	for _, element := range elements {
		if len(element) == 0 {
			continue
		}
		switch first := element[0]; {
		case first.word("like"):
			h.opaqueTable(key, "a CREATE TABLE at "+where+" that copies columns and constraints with LIKE")
		case first.name() && !(first.kind == sqlWord && elementKeywords[first.text]):
			state.addColumn(first.text)
			h.noteColumnType(key, first.text, element[1:])
		}
	}
	for _, element := range elements {
		h.element(src, key, element)
	}
}

// opaqueTable marks a table whose constraints and columns the rule cannot follow.
func (h *history) opaqueTable(key tableKey, why string) { h.table(key).opaque = why }

// createType remembers a domain or database enum type.
func (h *history) createType(src *sqlSource, tokens []sqlToken, i int) {
	isDomain := tokens[i].word("domain")
	schema, name, next, ok := qualifiedName(tokens, i+1)
	if !ok {
		return
	}
	if !isDomain && !(next+1 < len(tokens) && tokens[next].word("as") && tokens[next+1].word("enum")) {
		return
	}
	if schema == "" {
		schema = defaultSchema
	}
	kind := "a database enum type"
	if isDomain {
		kind = "a domain"
	}
	h.types[tableKey{schema, name}] = kind + " created at " + src.where(tokens[0].start)
}

// noteColumnType records a column whose type is a domain or a database enum type
// (its permitted values are not in a CHECK list the rule reads), or a type the
// rule does not compare exactly. Every column is recorded, watched or not, so a
// rename to a watched table or column name keeps what its type says.
func (h *history) noteColumnType(key tableKey, column string, typed []sqlToken) {
	if len(typed) == 0 {
		return
	}
	schema, name, next, ok := qualifiedName(typed, 0)
	if !ok {
		return
	}
	found := ""
	if schema != "" {
		found = h.types[tableKey{schema, name}]
	} else if h.searchPath != "" {
		for typeKey, where := range h.types {
			if typeKey.name == name {
				found = where
			}
		}
	} else {
		found = h.types[tableKey{defaultSchema, name}]
	}
	state := h.table(key)
	state.forgetType(column)
	if found != "" {
		if state.valueTypes == nil {
			state.valueTypes = make(map[string]string)
		}
		state.valueTypes[column] = "the column's type " + name + " is " + found + ", whose values the rule does not read"
		return
	}
	if n, ok := paddedLength(typed, name, next); ok {
		if state.padded == nil {
			state.padded = make(map[string]int)
		}
		state.padded[column] = n
		return
	}
	if reason := inexactType(typed, name, next); reason != "" {
		if state.typed == nil {
			state.typed = make(map[string]string)
		}
		state.typed[column] = reason
	}
}

// exactTypes are the column types whose values the rule compares exactly: text
// and integers by value, and JSON (jsonb, json) for a collection.
var exactTypes = map[string]bool{"text": true, "varchar": true, "smallint": true, "integer": true, "bigint": true, "int": true,
	"int2": true, "int4": true, "int8": true, "serial": true, "bigserial": true, "smallserial": true, "jsonb": true, "json": true}

// paddedLength reads character(n), char(n) and bpchar(n): the length n, -1 for
// bpchar without one and 1 for character without one.
func paddedLength(typed []sqlToken, name string, next int) (int, bool) {
	if name != "char" && name != "character" && name != "bpchar" {
		return 0, false
	}
	if next < len(typed) && typed[next].word("varying") {
		return 0, false
	}
	for _, t := range typed[next:] {
		if t.punct("[") {
			return 0, false
		}
	}
	if next+2 < len(typed) && typed[next].punct("(") && typed[next+1].kind == sqlNumber && typed[next+2].punct(")") {
		if n, err := strconv.Atoi(typed[next+1].text); err == nil && n > 0 {
			return n, true
		}
		return 0, false
	}
	if next < len(typed) && typed[next].punct("(") {
		return 0, false
	}
	if name == "bpchar" {
		return -1, true
	}
	return 1, true
}

// inexactType says why a column type is not one the rule compares exactly, or
// returns "" when it is: citext compares without case, character(n) pads, an array
// column is not a JSON array, and a type the rule does not know may do anything.
func inexactType(typed []sqlToken, name string, next int) string {
	known := exactTypes[name]
	if name == "character" && next < len(typed) && typed[next].word("varying") {
		known = true
	}
	for _, t := range typed[next:] {
		if t.punct("[") {
			known = false
		}
	}
	if known {
		return ""
	}
	return "the column's type " + name + " is not one whose values the rule compares exactly (text, varchar, integer and jsonb are)"
}

// element reads the CHECK constraints of a column definition or table constraint.
func (h *history) element(src *sqlSource, key tableKey, element []sqlToken) {
	depth := 0
	for k := 0; k < len(element); k++ {
		t := element[k]
		if t.kind == sqlPunct {
			switch t.text {
			case "(", "[":
				depth++
			case ")", "]":
				depth--
			}
			continue
		}
		if depth != 0 || !t.word("check") || k+1 >= len(element) || !element[k+1].punct("(") {
			continue
		}
		closeAt := matching(element, k+1)
		if closeAt < 0 {
			return
		}
		name, explicit := "", false
		if k >= 2 && element[k-2].word("constraint") && element[k-1].name() {
			name, explicit = element[k-1].text, true
		}
		state := h.table(key)
		c := parseCheck(key, key.name, name, explicit, src, element[k+2:closeAt], t.start)
		if !explicit {
			state.chooseName(c)
		}
		c.notEnforced = notEnforced(element[closeAt+1:])
		state.checks = append(state.checks, c)
		for column := range c.idents {
			if !c.notEnforced && c.decides(column) {
				state.clearDynamic(column)
				delete(state.valueTypes, column)
			}
		}
		k = closeAt
	}
}

// chooseName gives an unnamed constraint the first default name no constraint of
// the table holds, as PostgreSQL does within one table.
func (s *tableState) chooseName(c *checkConstraint) {
	for pass := 0; ; pass++ {
		c.defaultName = defaultCheckName(c.tableName, c.idents, pass)
		taken := false
		for _, other := range s.checks {
			taken = taken || other.dropName() == c.defaultName
		}
		if !taken {
			return
		}
	}
}

// freeName returns base, or base with a number after it, as the first name no
// constraint of the table holds.
func (s *tableState) freeName(base string) string {
	for pass := 1; ; pass++ {
		name := base
		if pass > 1 {
			name += strconv.Itoa(pass)
		}
		taken := false
		for _, c := range s.checks {
			taken = taken || c.dropName() == name
		}
		if !taken {
			return name
		}
	}
}

// notEnforced reports whether the attributes directly after a CHECK (...) say
// NOT ENFORCED. The first other word starts the next constraint of the column,
// and what follows it belongs to that one.
func notEnforced(rest []sqlToken) bool {
	for k := 0; k < len(rest); k++ {
		switch {
		case skipWords(rest, k, "not", "enforced") != k:
			return true
		case skipWords(rest, k, "no", "inherit") != k, skipWords(rest, k, "not", "valid") != k,
			skipWords(rest, k, "not", "deferrable") != k, rest[k].word("initially"):
			k++
		case !rest[k].word("enforced") && !rest[k].word("deferrable"):
			return false
		}
	}
	return false
}

// matches reports whether DROP CONSTRAINT name removes c: the name the migration
// gave it, or for an unnamed constraint exactly the default name PostgreSQL gives
// it. Any other name leaves it in place: with IF EXISTS PostgreSQL does nothing,
// and without it the migration would fail.
func (c *checkConstraint) matches(name string) bool {
	return name == c.dropName()
}

func (h *history) alter(src *sqlSource, tokens []sqlToken) {
	if len(tokens) >= 3 && tokens[1].word("schema") {
		h.alterSchema(src, tokens)
		return
	}
	if len(tokens) < 3 || !tokens[1].word("table") {
		return
	}
	i := skipWords(tokens, 2, "if", "exists")
	ifExists := i != 2
	i = skipWords(tokens, i, "only")
	schema, name, i, ok := qualifiedName(tokens, i)
	if !ok || i >= len(tokens) {
		return
	}
	key, ok := h.resolve(schema, name)
	if !ok {
		return
	}
	if state := h.tables[key]; ifExists && (state == nil || !state.exists) {
		return
	}
	rest := tokens[i:]
	if rest[0].punct("*") {
		rest = rest[1:]
		if len(rest) == 0 {
			return
		}
	}
	if rest[0].word("rename") {
		h.rename(src, key, rest)
		return
	}
	for _, action := range splitTopLevel(rest) {
		if len(action) == 0 {
			continue
		}
		switch {
		case action[0].word("add"):
			h.add(src, key, action)
		case action[0].word("drop"):
			h.dropAction(key, action)
		case action[0].word("alter"):
			h.alterColumn(src, key, action)
		case action[0].word("set") && len(action) > 1 && action[1].word("schema"):
			h.touch(key, "ALTER TABLE ... SET SCHEMA at "+src.where(action[0].start))
		case action[0].word("inherit") || action[0].word("no") && len(action) > 1 && action[1].word("inherit"):
			h.touch(key, "an INHERIT change at "+src.where(action[0].start))
		}
	}
}

func (h *history) alterSchema(src *sqlSource, tokens []sqlToken) {
	if _, name, _, ok := qualifiedName(tokens, 2); ok {
		for key := range h.tables {
			if key.schema == name {
				h.touch(key, "ALTER SCHEMA at "+src.where(tokens[0].start))
			}
		}
		for key := range h.watch {
			if key.schema == name {
				h.touch(key, "ALTER SCHEMA at "+src.where(tokens[0].start))
			}
		}
	}
}

func (h *history) add(src *sqlSource, key tableKey, action []sqlToken) {
	j := 1
	hasColumn := j < len(action) && action[j].word("column")
	if hasColumn {
		j++
	}
	start := skipWords(action, j, "if", "not", "exists")
	element := action[start:]
	if len(element) == 0 {
		return
	}
	state := h.table(key)
	state.exists = true
	if first := element[0]; first.name() && (hasColumn || !(first.kind == sqlWord && elementKeywords[first.text])) {
		if start != j && state.columns[first.text] {
			return
		}
		state.addColumn(first.text)
		h.noteColumnType(key, first.text, element[1:])
	}
	h.element(src, key, element)
}

// alterColumn follows ALTER CONSTRAINT and notes the type a column changes to.
func (h *history) alterColumn(src *sqlSource, key tableKey, action []sqlToken) {
	j := 1
	if j < len(action) && action[j].word("constraint") && j+1 < len(action) && action[j+1].name() {
		h.alterConstraint(key, action[j+1].text, action[j+2:])
		return
	}
	if j < len(action) && action[j].word("column") {
		j++
	}
	if j >= len(action) || !action[j].name() {
		return
	}
	for k := j + 1; k < len(action); k++ {
		if action[k].word("type") {
			h.noteColumnType(key, action[j].text, action[k+1:])
			return
		}
	}
}

// alterConstraint follows ALTER CONSTRAINT name [NOT] ENFORCED.
func (h *history) alterConstraint(key tableKey, name string, rest []sqlToken) {
	state := h.tables[key]
	if state == nil || len(rest) == 0 || !rest[len(rest)-1].word("enforced") {
		return
	}
	off := len(rest) >= 2 && rest[len(rest)-2].word("not")
	for _, c := range state.checks {
		if c.matches(name) {
			c.notEnforced = off
		}
	}
}

func (h *history) dropAction(key tableKey, action []sqlToken) {
	if len(action) < 2 {
		return
	}
	state := h.tables[key]
	if state == nil {
		return
	}
	j := 1
	if action[j].word("constraint") {
		j = skipWords(action, j+1, "if", "exists")
		if j >= len(action) || !action[j].name() {
			return
		}
		name := action[j].text
		kept := state.checks[:0]
		for _, c := range state.checks {
			if !c.matches(name) {
				kept = append(kept, c)
			}
		}
		state.checks = kept
		return
	}
	if action[j].word("column") {
		j++
	}
	j = skipWords(action, j, "if", "exists")
	if j >= len(action) || !action[j].name() {
		return
	}
	column := action[j].text
	delete(state.columns, column)
	state.clearDynamic(column)
	state.forgetType(column)
	kept := state.checks[:0]
	for _, c := range state.checks {
		if !c.idents[column] {
			kept = append(kept, c)
		}
	}
	state.checks = kept
}

// rename follows a renamed table or column. Renaming a column or constraint that a
// tracked CHECK concerns, or a column no statement the rule reads declares, is a
// statement the rule cannot follow; any other such rename changes no constraint.
// A renamed table keeps its constraint names.
func (h *history) rename(src *sqlSource, key tableKey, rest []sqlToken) {
	if len(rest) >= 3 && rest[1].word("to") && rest[2].name() {
		renamed := tableKey{key.schema, rest[2].text}
		if state := h.tables[key]; state != nil {
			delete(h.tables, key)
			h.tables[renamed] = state
			for _, c := range state.checks {
				c.table = renamed
			}
		}
		return
	}
	state := h.table(key)
	if i := skipWords(rest, 1, "column"); len(rest) > 4 && rest[1].word("constraint") && rest[2].name() && rest[3].word("to") {
		name := rest[2].text
		if !slices.ContainsFunc(state.checks, func(c *checkConstraint) bool { return c.matches(name) }) {
			return
		}
	} else if i+2 < len(rest) && rest[i].name() && rest[i+1].word("to") && rest[i+2].name() {
		from, to := rest[i].text, rest[i+2].text
		// An undeclared column, such as one a DO block added, may carry constraints
		// the rule never saw.
		declared := state.columns[from]
		state.renameColumn(from, to)
		if declared && !slices.ContainsFunc(state.checks, func(c *checkConstraint) bool { return c.appliesTo(from) || c.appliesTo(to) }) {
			return
		}
	}
	h.touch(key, "a RENAME at "+src.where(rest[0].start))
}

func (h *history) drop(tokens []sqlToken) {
	if len(tokens) < 3 {
		return
	}
	if tokens[1].word("schema") {
		i := skipWords(tokens, 2, "if", "exists")
		for _, name := range splitTopLevel(tokens[i:]) {
			if len(name) != 0 && name[0].name() {
				for key := range h.tables {
					if key.schema == name[0].text {
						delete(h.tables, key)
					}
				}
			}
		}
		return
	}
	if !tokens[1].word("table") {
		return
	}
	i := skipWords(tokens, 2, "if", "exists")
	for _, element := range splitTopLevel(tokens[i:]) {
		if schema, name, _, ok := qualifiedName(element, 0); ok {
			if key, resolved := h.resolve(schema, name); resolved {
				delete(h.tables, key)
			}
		}
	}
}

// do notes a DO block that touches constraints: what it did is decided by
// running it. The tables it concerns are those it names as ALTER TABLE x or
// 'x'::regclass, matched by name in any schema, so a table name inside a
// permission string is not one. A constraint is tainted when the block names it,
// or when the block drops by LIKE pattern and the constraint's text contains every
// pattern word. An enum column the block names, outside a pattern-only drop, may
// have a new list.
func (h *history) do(src *sqlSource, tokens []sqlToken) {
	words := make(map[string]bool)
	var sequence, needles []string
	tables := make(map[string]bool)
	flat := expandDollar(tokens[1:], 2)
	for i, t := range flat {
		switch t.kind {
		case sqlWord, sqlIdent, sqlString:
			parts := strings.FieldsFunc(foldASCII(t.text), func(r rune) bool {
				return !(r == '_' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r >= 0x80)
			})
			for _, w := range parts {
				words[w] = true
			}
			sequence = append(sequence, parts...)
			if t.kind == sqlString && len(t.text) > 2 && strings.HasPrefix(t.text, "%") && strings.HasSuffix(t.text, "%") {
				needles = append(needles, foldASCII(strings.Trim(t.text, "%")))
			}
			if t.kind == sqlString && i+2 < len(flat) && flat[i+1].punct("::") && flat[i+2].word("regclass") {
				regclass := foldASCII(t.text)
				if _, after, found := strings.Cut(regclass, "."); found {
					regclass = after
				}
				tables[regclass] = true
			}
		}
	}
	if !words["constraint"] && !words["check"] {
		return
	}
	for i := 0; i+1 < len(sequence); i++ {
		if sequence[i] == "table" {
			j := i + 1
			for j+1 < len(sequence) && (sequence[j] == "only" || sequence[j] == "if" || sequence[j] == "exists") {
				j++
			}
			tables[sequence[j]] = true
		}
	}
	where := "a DO block at " + src.where(tokens[0].start)
	keys := make(map[tableKey]bool)
	for key := range h.tables {
		keys[key] = true
	}
	for key := range h.watch {
		keys[key] = true
	}
	for key := range keys {
		if !tables[foldASCII(key.name)] {
			continue
		}
		for _, c := range h.table(key).checks {
			if c.namedIn(words) || len(needles) != 0 && c.containsAll(needles) {
				c.taint = where
			}
		}
		if len(needles) == 0 {
			h.markColumns(key, where, func(column string) bool { return words[column] })
		}
	}
}

// markColumns marks the columns of the table that a statement the rule cannot read
// concerns: those a model declares as an enum, and each other known one, because a
// rename can give it such a name.
func (h *history) markColumns(key tableKey, where string, concerns func(column string) bool) {
	state := h.table(key)
	for _, columns := range []map[string]bool{h.watch[key], state.columns} {
		for column := range columns {
			if concerns(column) {
				state.markDynamic(column, where)
			}
		}
	}
	// On an opaque table neither may list a column that a constraint has cleared.
	for column, mark := range state.dynamic {
		if mark == "" && concerns(column) {
			state.markDynamic(column, where)
		}
	}
}

// expandDollar replaces each dollar-quoted body by its own tokens, to the
// given depth. A body that does not scan as SQL stays one token whose words
// are still read.
func expandDollar(tokens []sqlToken, depth int) []sqlToken {
	var result []sqlToken
	for _, t := range tokens {
		if t.kind != sqlDollar || depth == 0 {
			result = append(result, t)
			continue
		}
		inner, err := scanSQL(t.text)
		if err != nil {
			result = append(result, sqlToken{kind: sqlString, text: t.text})
			continue
		}
		result = append(result, expandDollar(inner, depth-1)...)
	}
	return result
}

func (s *tableState) markDynamic(column, where string) {
	if s.dynamic == nil {
		s.dynamic = make(map[string]string)
	}
	s.dynamic[column] = where
}

// clearDynamic forgets what a statement the rule cannot read may have done to
// the column.
func (s *tableState) clearDynamic(column string) {
	delete(s.dynamic, column)
	if s.opaque != "" {
		s.markDynamic(column, "")
	}
}

// unread says where a statement the rule cannot read may have written the
// column's constraints. It is empty when there is none.
func (s *tableState) unread(column string) string {
	if where, ok := s.dynamic[column]; ok {
		return where
	}
	return s.opaque
}

// namedIn reports whether a word of the block is the constraint's name, or for an
// unnamed constraint the default name PostgreSQL gives it.
func (c *checkConstraint) namedIn(words map[string]bool) bool {
	return words[c.dropName()]
}

// containsAll reports whether the constraint's text holds every needle.
func (c *checkConstraint) containsAll(needles []string) bool {
	if len(c.tokens) == 0 {
		return false
	}
	text := strings.ToLower(c.src.text[c.tokens[0].start:c.tokens[len(c.tokens)-1].end])
	for _, needle := range needles {
		if !strings.Contains(text, needle) {
			return false
		}
	}
	return true
}

// touch marks every constraint and every known column of the table as changed by a
// statement the rule cannot follow.
func (h *history) touch(key tableKey, where string) {
	h.markColumns(key, where, func(string) bool { return true })
	for _, c := range h.table(key).checks {
		c.taint = where
	}
}

// touchNamed touches every table with the given name, in any schema.
func (h *history) touchNamed(name, where string) {
	for _, key := range h.allKeys() {
		if key.name == name {
			h.touch(key, where)
		}
	}
}

// touchAll touches every table the history or a model knows.
func (h *history) touchAll(where string) {
	for _, key := range h.allKeys() {
		h.touch(key, where)
	}
}

func (h *history) allKeys() []tableKey {
	seen := make(map[tableKey]bool)
	var keys []tableKey
	for key := range h.tables {
		seen[key] = true
		keys = append(keys, key)
	}
	for key := range h.watch {
		if !seen[key] {
			keys = append(keys, key)
		}
	}
	return keys
}
