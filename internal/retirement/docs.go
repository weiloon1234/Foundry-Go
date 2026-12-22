package retirement

import (
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/docsource/markdown"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"go/scanner"
	"go/token"
	"golang.org/x/net/html"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

var proseSelector = regexp.MustCompile(`[A-Za-z_][A-Za-z_0-9]*(\(\))?(\.[A-Za-z_][A-Za-z_0-9]*(\(\))?)+`)

// The ledger is embedded and a checker without a cache is immutable, so each
// rule set is compiled once per process.
var frameworkChecker = sync.OnceValues(func() (*DocumentChecker, error) { return NewDocumentChecker(true, nil) })
var applicationChecker = sync.OnceValues(func() (*DocumentChecker, error) { return NewDocumentChecker(false, nil) })

// CheckDocument rejects retired spellings in active documentation without historical exemptions.
func CheckDocument(name string, data []byte) error {
	checker, err := frameworkChecker()
	if err != nil {
		return err
	}
	return checker.Check(name, data)
}

// CheckApplicationDocument checks framework teaching in application instructions.
// Bare names alone do not establish framework ownership.
func CheckApplicationDocument(name string, data []byte) error {
	checker, err := applicationChecker()
	if err != nil {
		return err
	}
	return checker.Check(name, data)
}

// spellingPattern is a retired spelling's pattern with the literal text every match
// contains. The literal is a cheap necessary condition checked before the
// regular expression, which would otherwise run once per ledger member per line.
type spellingPattern struct {
	literal string
	pattern *regexp.Regexp
}

func newSpelling(literal, pattern string) spellingPattern {
	return spellingPattern{literal: literal, pattern: regexp.MustCompile(pattern)}
}

// find returns the first match in line that own does not claim. own receives the
// text before a match and the match itself.
func (s spellingPattern) find(line string, own func(before, spelling string) bool) string {
	if !strings.Contains(line, s.literal) {
		return ""
	}
	for _, span := range s.pattern.FindAllStringIndex(line, -1) {
		if spelling := line[span[0]:span[1]]; !own(line[:span[0]], spelling) {
			return spelling
		}
	}
	return ""
}

// ownSelector reports whether a spelling in an application document selects from
// a value of the application's own rather than from a retired package: the
// qualifier is a name the code block declares, or it follows a dot and so is a
// field. The right side of `name := ...` cannot see the name being declared, so
// `query := query.New()` still selects from the package.
func ownSelector(declared map[string]bool, before, spelling string) bool {
	qualifier, _, selector := strings.Cut(spelling, ".")
	if !selector {
		return false
	}
	if strings.HasSuffix(before, ".") {
		return true
	}
	if define := strings.LastIndex(before, ":="); define >= 0 && !strings.ContainsAny(before[define:], ";{") {
		names := strings.FieldsFunc(before[:define], func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
		if slices.Contains(names, qualifier) {
			return false
		}
	}
	return declared[qualifier]
}

// DocumentChecker compiles immutable retirement rules once for a document run.
type DocumentChecker struct {
	rules       documentRules
	commands    map[*regexp.Regexp]string
	patterns    []spellingPattern
	unqualified map[string]bool
	strict      bool
	cache       *markdown.Cache
}

// NewDocumentChecker snapshots the ledger and compiles rules for framework or
// application teaching. Documents are parsed through cache, which the run shares
// with its other checks; nil parses every document privately.
func NewDocumentChecker(strict bool, cache *markdown.Cache) (*DocumentChecker, error) {
	denied, err := declarations()
	if err != nil {
		return nil, err
	}
	rules, err := loadDocumentRules(denied)
	if err != nil {
		return nil, err
	}
	commands := make(map[*regexp.Regexp]string)
	for command, replacement := range rules.RetiredCommands {
		words := strings.Fields(strings.TrimPrefix(command, "foundry "))
		for i, word := range words {
			words[i] = regexp.QuoteMeta(word)
		}
		commands[regexp.MustCompile(`\b`+strings.Join(words, `[ \t]+`)+`\b`)] = replacement
	}
	patterns := []spellingPattern{newSpelling("database/query", `database/query\b`), newSpelling("query.", `\bquery\.[A-Z]\w*`)}
	for _, directive := range rules.RetiredDirectives {
		patterns = append(patterns, newSpelling("foundry:"+directive, `foundry:`+regexp.QuoteMeta(directive)+`\b`))
	}
	if strict {
		patterns = append(patterns, newSpelling("Legacy", `\bLegacy[A-Z]\w*`))
	}
	live, err := liveTopLevelNames()
	if err != nil {
		return nil, err
	}
	unqualified := map[string]bool{}
	for owner, names := range denied {
		for _, member := range names {
			if rules.owns(owner, member) {
				continue
			}
			if strict && !live[member] {
				unqualified[member] = true
			}
			unqualified[path.Base(owner)+"."+member] = true
			name := member
			patterns = append(patterns, newSpelling(path.Base(owner)+"."+name, `\b`+regexp.QuoteMeta(path.Base(owner)+"."+name)+`\b`))
		}
	}
	return &DocumentChecker{rules: rules, commands: commands, patterns: patterns, unqualified: unqualified, strict: strict, cache: cache}, nil
}

// Check retains import ownership across each complete code block.
func (c *DocumentChecker) Check(name string, data []byte) error {
	parsed, err := c.cache.Read(name, data)
	if err != nil {
		return err
	}
	var failures []error
	report := func(finding diagnostic.Diagnostic) {
		failures = append(failures, finding.Err())
	}
	retired := func(line int, spelling string) {
		failures = append(failures, diagnostic.RetiredAPI.At(name, line, 0).Text("", strings.TrimSuffix(c.rules.retirementMessage(spelling), ".")).Err())
	}
	// declared holds the names a Go code block of an application declares.
	checkText := func(text string, line int, declared map[string]bool) {
		own := func(before, spelling string) bool { return !c.strict && ownSelector(declared, before, spelling) }
		for i, value := range strings.Split(text, "\n") {
			for pattern, replacement := range c.commands {
				if match := pattern.FindString(value); match != "" {
					report(diagnostic.RetiredCommand.At(name, line+i, 0).
						Say(strings.Join(strings.Fields(match), " "), "retired command").To(replacement))
				}
			}
			for _, pattern := range c.patterns {
				if spelling := pattern.find(value, own); spelling != "" {
					if _, exists := c.rules.replacements[retirementName(spelling)]; exists {
						retired(line+i, spelling)
					} else {
						report(diagnostic.RetiredAPI.At(name, line+i, 0).
							Say(spelling, "retired API in teaching with no replacement recorded").
							To("remove it and consult the current task guide"))
					}
					break
				}
			}
		}
	}
	for _, block := range parsed.Blocks {
		if block.Kind == markdown.HTML {
			markdown.HTMLTokens(block, func(kind html.TokenType, raw string, line int) {
				if kind != html.TextToken {
					return
				}
				checkText(raw, line, nil)
				for _, selector := range proseSelector.FindAllString(raw, -1) {
					failures = append(failures, c.rules.checkCode(name, selector, line, !c.strict)...)
				}
			})
		}
		if block.Kind != markdown.Fence && block.Kind != markdown.Indented {
			continue
		}
		if javascriptFence(block.Info) {
			continue
		}
		line := block.First
		if block.Kind == markdown.Fence {
			line++
		}
		code := withoutJSXElements(block.Text)
		failures = append(failures, c.rules.checkCode(name, code, line, !c.strict)...)
		goBlock := block.Info == "" || block.Info == "go" || block.Info == "golang"
		var declared map[string]bool
		if goBlock && !c.strict {
			declared = declaredNames(code)
		}
		if spelling, relative := retiredCodeName(code, c.unqualified, declared); goBlock && spelling != "" {
			retired(line+relative-1, spelling)
		}
		checkText(code, line, declared)
	}
	for _, node := range parsed.Inlines {
		switch node.Kind {
		case markdown.CodeSpan:
			node.Text = withoutJSXElements(node.Text)
			failures = append(failures, c.rules.checkCode(name, node.Text, node.First, !c.strict)...)
			if spelling, _ := retiredCodeName(node.Text, c.unqualified, nil); spelling != "" {
				retired(node.First, spelling)
			}
			checkText(node.Text, node.First, nil)
		case markdown.Text:
			for _, selector := range proseSelector.FindAllString(node.Text, -1) {
				failures = append(failures, c.rules.checkCode(name, selector, node.First, !c.strict)...)
			}
			checkText(node.Text, node.First, nil)
		}
	}
	return safeerror.Join("documentation retirement check failed", failures...)
}

func javascriptFence(language string) bool {
	fields := strings.Fields(strings.ToLower(language))
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "js", "javascript", "jsx", "ts", "typescript", "tsx":
		return true
	}
	return false
}

func withoutJSXElements(text string) string {
	var masked []byte
	offset := 0
	markdown.HTMLTokens(markdown.Node{Text: text, First: 1}, func(kind html.TokenType, raw string, _ int) {
		start := offset
		offset += len(raw)
		if kind != html.StartTagToken && kind != html.EndTagToken && kind != html.SelfClosingTagToken {
			return
		}
		// HTML tokenization is intentionally permissive. JSX requires an attribute
		// name, so a Go comparison such as <count && rows.Count(items) > is not JSX.
		tokenizer := html.NewTokenizer(strings.NewReader(raw))
		tokenizer.Next()
		element := tokenizer.Token()
		if len(element.Attr) > 0 {
			first, _ := utf8.DecodeRuneInString(element.Attr[0].Key)
			if first != '_' && first != '{' && !unicode.IsLetter(first) {
				return
			}
		}
		if start > 0 {
			previous, _ := utf8.DecodeLastRuneInString(text[:start])
			if previous == '_' || previous == '$' || unicode.IsLetter(previous) || unicode.IsDigit(previous) {
				return
			}
		}
		if masked == nil {
			masked = []byte(text)
		}
		for i := start; i < offset; i++ {
			if masked[i] != '\n' {
				masked[i] = ' '
			}
		}
	})
	if masked == nil {
		return text
	}
	return string(masked)
}

type lexeme struct {
	kind token.Token
	name string
	line int
}

// lexemes reads the Go tokens of code, which need not parse.
func lexemes(code string) []lexeme {
	var scan scanner.Scanner
	fs := token.NewFileSet()
	scan.Init(fs.AddFile("", -1, len(code)), []byte(code), func(token.Position, string) {}, 0)
	var tokens []lexeme
	for {
		pos, kind, literal := scan.Scan()
		if kind == token.EOF {
			return tokens
		}
		tokens = append(tokens, lexeme{kind, literal, fs.Position(pos).Line})
	}
}

// declaredNames lists the names a code block declares or assigns for itself: the
// left side of := or =, var and const names, and parameters. Such a name is the
// block's own value even when a retired package has the same name.
func declaredNames(code string) map[string]bool {
	tokens := lexemes(code)
	kind := func(i int) token.Token {
		if i < 0 || i >= len(tokens) {
			return token.EOF
		}
		return tokens[i].kind
	}
	names := map[string]bool{}
	for i := range tokens {
		// A name after a period is a field or method, not a declaration.
		if kind(i) != token.IDENT || kind(i-1) == token.PERIOD {
			continue
		}
		end := i + 1
		for kind(end) == token.COMMA && kind(end+1) == token.IDENT {
			end += 2
		}
		declares := kind(i-1) == token.VAR || kind(i-1) == token.CONST
		switch kind(end) {
		case token.DEFINE, token.ASSIGN:
			declares = true
		case token.IDENT, token.MUL, token.LBRACK, token.MAP, token.FUNC, token.CHAN, token.INTERFACE, token.STRUCT, token.ELLIPSIS:
			// A parameter is a name and its type after "(" or ",".
			declares = declares || kind(i-1) == token.LPAREN || kind(i-1) == token.COMMA
		}
		if !declares {
			continue
		}
		for j := i; j < end; j += 2 {
			names[tokens[j].name] = true
		}
	}
	return names
}

// Scan code rather than prose or string contents. A selector rooted at another
// package/type is not an unqualified reference to a removed package declaration,
// and neither is a selector of a name in declared.
func retiredCodeName(code string, denied, declared map[string]bool) (string, int) {
	tokens := lexemes(code)
	brackets := 0
	for i, item := range tokens {
		if item.kind == token.LBRACK {
			brackets++
		}
		if item.kind == token.RBRACK {
			brackets--
		}
		if item.kind != token.IDENT {
			continue
		}
		// A function or method declaration names its own symbol; that name is
		// not a use of a retired API that happens to share it.
		if declaredFunctionName(tokens[:i], func(t lexeme) token.Token { return t.kind }) {
			continue
		}
		qualifier := ""
		if i > 0 && tokens[i-1].kind == token.PERIOD {
			if i < 2 || tokens[i-2].kind != token.IDENT {
				continue
			}
			qualifier = tokens[i-2].name + "."
		}
		// Bare API names and callable/function-value references are meaningful;
		// a field name, type placeholder or selector root is not that API.
		end := i + 1
		if end < len(tokens) && tokens[end].kind == token.LBRACK {
			depth := 0
			for ; end < len(tokens); end++ {
				if tokens[end].kind == token.LBRACK {
					depth++
				}
				if tokens[end].kind == token.RBRACK {
					depth--
					if depth == 0 {
						end++
						break
					}
				}
			}
		}
		bare := i == 0 && (len(tokens) == 1 || len(tokens) == 2 && tokens[1].kind == token.SEMICOLON)
		call := end < len(tokens) && tokens[end].kind == token.LPAREN && (i == 0 || tokens[i-1].kind != token.RPAREN)
		assigned := i > 0 && (tokens[i-1].kind == token.ASSIGN || tokens[i-1].kind == token.DEFINE) && (i+1 == len(tokens) || tokens[i+1].kind != token.PERIOD)
		previous, next := token.ILLEGAL, token.EOF
		if i > 0 {
			previous = tokens[i-1].kind
		}
		if i+1 < len(tokens) {
			next = tokens[i+1].kind
		}
		reference := brackets == 0 && previous != token.IDENT && previous != token.RPAREN && next != token.IDENT && next != token.PERIOD && next != token.COLON && next != token.LSS
		if qualifier == "" && denied[item.name] && (bare || call || assigned || reference) {
			return item.name, item.line
		}
		if qualifier == "" && declared[item.name] {
			continue
		}
		if end+1 < len(tokens) && tokens[end].kind == token.PERIOD && tokens[end+1].kind == token.IDENT && denied[qualifier+item.name+"."+tokens[end+1].name] {
			return qualifier + item.name + "." + tokens[end+1].name, item.line
		}
	}
	return "", 0
}

// declaredFunctionName reports whether the identifier after prefix is the name
// in a function declaration ("func Name") or a method declaration
// ("func (receiver) Name").
func declaredFunctionName[T any](prefix []T, kind func(T) token.Token) bool {
	n := len(prefix)
	if n == 0 {
		return false
	}
	if kind(prefix[n-1]) == token.FUNC {
		return true
	}
	if kind(prefix[n-1]) != token.RPAREN {
		return false
	}
	depth := 0
	for i := n - 1; i >= 0; i-- {
		switch kind(prefix[i]) {
		case token.RPAREN:
			depth++
		case token.LPAREN:
			depth--
			if depth == 0 {
				return i > 0 && kind(prefix[i-1]) == token.FUNC
			}
		}
	}
	return false
}
