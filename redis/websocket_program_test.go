package redis

import (
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/keyspace"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

var programLimits = ws.ClusterLimits{Connections: 8, ConnectionsPerSubject: 2, Subscriptions: 4, PresenceMembers: 4, MemberBytes: 64, FrameBytes: 8192, ConnectionTTL: time.Second, Retention: 2 * time.Second}

func programKey(t *testing.T, history bool) ws.ClusterKey {
	t.Helper()
	key, err := ws.NewClusterKey(keyspace.Namespace{Application: "program", Environment: "test"}, strings.Repeat("a", 64), programLimits, history)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestWebSocketProgramHeaderAndGateComeFromOneValueAndDifferPerNamespaceAndGate(t *testing.T) {
	const base = "foundry:websocket:v1:program:test:realtime:cluster"
	on, off := newWebSocketProgram(base, true, ""), newWebSocketProgram(base, false, "")
	for _, program := range []websocketProgram{on, off} {
		gate := historyGate(program.history)
		header := "-- foundry websocket namespace " + base + " history=" + gate + "\n"
		if !strings.HasPrefix(program.source, header) || program.source != header+string(websocketScript) {
			t.Fatalf("program text is not the header and the embedded script: %.120q", program.source)
		}
		key := programKey(t, program.history)
		if got := websocketArguments(key, program, "limits", "request", nil)[4]; got != gate {
			t.Fatalf("ARGV[5] %v disagrees with the header gate %q", got, gate)
		}
		if program.digest != scriptDigest(program.source) || program.epochKey != base+":epoch" {
			t.Fatal("digest or epoch key of the program is wrong")
		}
	}
	if on.digest == off.digest || on.source == off.source {
		t.Fatal("the two gates of one namespace share a cached text")
	}
	if other := newWebSocketProgram(base+"x", true, ""); other.digest == on.digest {
		t.Fatal("two namespaces share a cached text: one namespace's load would hide another's rotation")
	}
	if variant := newWebSocketProgram(base, true, "probe"); variant.digest == on.digest || !strings.HasPrefix(variant.source, "-- foundry websocket namespace "+base+" history=1 variant=probe\n") {
		t.Fatal("a variant must change the digest and only the header line")
	}
	if again := newWebSocketProgram(base, true, ""); again != on {
		t.Fatal("a program is not a function of its namespace and gate")
	}
	// The backend memoises one program per namespace and gate.
	backend := &WebSocketBackend{programs: map[websocketProgramKey]websocketProgram{}}
	if backend.program(base, true) != on || backend.program(base, false) != off || len(backend.programs) != 2 {
		t.Fatal("the program memo does not hold one program per namespace and gate")
	}
	installed := installVariant(backend, base, true, "probe")
	if backend.program(base, true) != installed || backend.program(base, false) != off {
		t.Fatal("a variant must replace only its own entry")
	}
}

func TestWebSocketArgumentsAreInTheOrderTheScriptReads(t *testing.T) {
	key := programKey(t, true)
	program := newWebSocketProgram(key.String(), true, "")
	got := websocketArguments(key, program, "L", "R", []any{"topic", "candidate", "head", "tail", "7"})
	want := []any{key.String(), key.Policy(), "L", "R", "1", "topic", "candidate", "head", "tail", "7"}
	if len(got) != len(want) {
		t.Fatalf("argument list %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ARGV[%d] = %v, want %v", i+1, got[i], want[i])
		}
	}
	off := websocketArguments(programKey(t, false), newWebSocketProgram(key.String(), false, ""), "L", "R", nil)
	if len(off) != 5 || off[4] != "0" {
		t.Fatalf("a namespace without history sends only the gate beyond today's four arguments: %v", off)
	}
}

// luaCode returns the script with comments removed and, when blank is set,
// string contents blanked.
func luaCode(t *testing.T, source string, blank bool) string {
	t.Helper()
	var out strings.Builder
	for i := 0; i < len(source); i++ {
		switch c := source[i]; {
		case strings.HasPrefix(source[i:], "--["):
			t.Fatal("the script uses a long comment or string; the static checks do not read them")
		case strings.HasPrefix(source[i:], "--"):
			for i < len(source) && source[i] != '\n' {
				i++
			}
			out.WriteByte('\n')
		case c == '\'' || c == '"':
			out.WriteByte(c)
			for i++; i < len(source) && source[i] != c; i++ {
				if source[i] == '\\' {
					if !blank {
						out.WriteByte(source[i])
					}
					i++
				}
				if !blank {
					out.WriteByte(source[i])
				}
			}
			out.WriteByte(c)
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

func TestEmbeddedWebSocketScriptIsStaticallySound(t *testing.T) {
	text := string(websocketScript)
	code := luaCode(t, text, true)
	// The first statement is the original one: Go adds only the header comment.
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			if trimmed != "local base, policy = ARGV[1], ARGV[2]" {
				t.Fatalf("the first statement is %q, not the original preamble", trimmed)
			}
			break
		}
	}
	words := regexp.MustCompile(`[A-Za-z_][A-Za-z_0-9]*`).FindAllString(code, -1)
	count := map[string]int{}
	for _, word := range words {
		count[word]++
	}
	opens := count["function"] + count["if"] + count["for"] + count["while"] + count["repeat"] + (count["do"] - count["for"] - count["while"])
	if closes := count["end"] + count["until"]; opens != closes {
		t.Fatalf("blocks do not balance: %d openers, %d closers", opens, closes)
	}
	for _, pair := range [][2]string{{"(", ")"}, {"{", "}"}, {"[", "]"}} {
		if strings.Count(code, pair[0]) != strings.Count(code, pair[1]) {
			t.Fatalf("unbalanced %s%s", pair[0], pair[1])
		}
	}
	used := map[string]bool{}
	for _, match := range regexp.MustCompile(`ARGV\[(\d+)\]`).FindAllStringSubmatch(code, -1) {
		used[match[1]] = true
		if n, err := strconv.Atoi(match[1]); err != nil || n < 1 || n > 10 {
			t.Fatalf("ARGV[%s] is outside 1..10", match[1])
		}
	}
	for _, index := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10"} {
		if !used[index] {
			t.Fatalf("ARGV[%s] is documented but never read", index)
		}
	}
	if strings.Contains(strings.ToLower(text), "redis.call('script'") {
		t.Fatal("the script calls SCRIPT")
	}
	if strings.Contains(code, "pcall(redis") || strings.Contains(code, "redis.pcall") {
		t.Fatal("the script must not swallow a refusal with pcall")
	}
	// Every command the script sends is already in the deploy tooling's list.
	allowed := deployRedisCommands(t)
	for _, match := range regexp.MustCompile(`redis\.(?:call|acl_check_cmd)\('([A-Za-z]+)'`).FindAllStringSubmatch(text, -1) {
		if !allowed[strings.ToLower(match[1])] {
			t.Fatalf("the script uses %s, which the Redis user of the deploy tooling does not hold", match[1])
		}
	}
	// Every status the script returns is mapped in Go.
	statuses := map[string]bool{}
	for _, match := range regexp.MustCompile(`\{(-\d+)\}`).FindAllStringSubmatch(code, -1) {
		statuses[match[1]] = true
	}
	for _, status := range []string{"-1", "-2", "-5", "-7", "-8", "-9"} {
		if !statuses[status] {
			t.Fatalf("the script no longer returns %s", status)
		}
	}
	for status := range statuses {
		n, err := strconv.ParseInt(status, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if websocketStatus(n).Error() == "unknown Redis WebSocket status" {
			t.Fatalf("status %s is returned by the script and not mapped", status)
		}
	}
}

// deployRedisCommands parses the command list of the deploy tooling, the one
// source of the Redis user's grants.
func deployRedisCommands(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "tools", "deploy", "lib", "redis_acl.py"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start := strings.Index(text, `REDIS_COMMANDS = frozenset("""`)
	end := strings.Index(text, `""".split())`)
	if start < 0 || end < start {
		t.Fatal("the deploy tooling's command list moved; update this parser")
	}
	commands := map[string]bool{}
	for _, command := range strings.Fields(text[start+len(`REDIS_COMMANDS = frozenset("""`) : end]) {
		commands[command] = true
	}
	return commands
}

// An application without history must see today's script: every line of the
// preamble that names the epoch, the layout field or the permission check
// carries the gate, and the history operations are reached only past the
// gate-off refusal.
func TestGateOffProgramReachesNothingOfHistoryInTheSource(t *testing.T) {
	lines := strings.Split(luaCode(t, string(websocketScript), false), "\n")
	section := func(from, to string) []string {
		start, end := -1, -1
		for i, line := range lines {
			if start < 0 && strings.Contains(line, from) {
				start = i
			}
			if start >= 0 && end < 0 && i > start && strings.Contains(line, to) {
				end = i
			}
		}
		if start < 0 || end < 0 {
			t.Fatalf("section %q..%q not found", from, to)
		}
		return lines[start:end]
	}
	for _, line := range section("local history = ARGV[5]", "local function connection_key") {
		if regexp.MustCompile(`epoch|layout|acl_check_cmd`).MatchString(line) && !strings.Contains(line, "history") && !strings.Contains(line, "local epoch_key") {
			t.Fatalf("a preamble line reaches history state without the gate: %q", line)
		}
	}
	dispatch := strings.Join(section("redis.call('ZREMRANGEBYSCORE', connections", "local record = load_connection"), "\n")
	refusal := strings.Index(dispatch, "if not history then")
	for _, name := range []string{"append_command()", "history_read()"} {
		if at := strings.Index(dispatch, name); at < refusal || refusal < 0 {
			t.Fatalf("%s is reachable before the gate-off refusal", name)
		}
	}
	if strings.Count(string(websocketScript), "return {0, '{\"frames\":[]}'}") != 1 {
		t.Fatal("the gate-off early return of today's script must stay exactly once")
	}
}

// One reference to the embedded script outside tests: the program builder.
func TestEmbeddedWebSocketScriptHasOneReaderAndNoOtherLoader(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	references := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		source := string(data)
		if strings.Contains(source, "ScriptLoad") || strings.Contains(source, "SCRIPT LOAD") || strings.Contains(source, `"script"`) {
			t.Fatalf("%s loads a script by a path the load transaction does not own", name)
		}
		if strings.Contains(source, "NewScript(") && name != "script.go" {
			t.Fatalf("%s builds a library script outside evalScript", name)
		}
		fset := token.NewFileSet()
		if _, err := parser.ParseFile(fset, name, data, parser.ParseComments); err != nil {
			t.Fatal(err)
		}
		var s scanner.Scanner
		file := fset.AddFile(name, fset.Base(), len(data))
		s.Init(file, data, nil, 0)
		for {
			_, tok, lit := s.Scan()
			if tok == token.EOF {
				break
			}
			if tok == token.IDENT && lit == "websocketScript" {
				if name != "websocket.go" {
					t.Fatalf("%s reads the embedded WebSocket script", name)
				}
				references++
			}
		}
	}
	if references != 2 { // the embedded variable and newWebSocketProgram
		t.Fatalf("the embedded script is referenced %d times, want its declaration and its one reader", references)
	}
}

func TestWebSocketClientNeverRetriesAStateMutation(t *testing.T) {
	// A retried MULTI or EXEC on another connection would break the load
	// sequence; -1 reaches the library as zero retries.
	if got := DefaultConfig().options().MaxRetries; got != -1 {
		t.Fatalf("the Redis client is built with MaxRetries %d", got)
	}
}

func TestAppendPreflightsEveryWriteCommandPhaseBSends(t *testing.T) {
	text := string(websocketScript)
	start := strings.Index(text, "-- Phase B.")
	end := strings.Index(text, "-- history: a fresh read")
	if start < 0 || end < start {
		t.Fatal("phase B markers not found")
	}
	// A command is preflighted on a kind of key: the scope's other keys share the order and data permissions.
	kinds := map[string]string{"deadlines": "order", "info": "data", "key": "order", "scope_keys": "order"}
	kind := func(key string) string {
		if mapped, ok := kinds[key]; ok {
			return mapped
		}
		return key
	}
	checked := map[string]bool{}
	for _, match := range regexp.MustCompile(`redis\.acl_check_cmd\('([A-Z]+)', ([a-z_]+)`).FindAllStringSubmatch(text, -1) {
		checked[match[1]+" "+kind(match[2])] = true
	}
	sent := map[string]bool{}
	for _, match := range regexp.MustCompile(`redis\.call\('([A-Z]+)', ([a-z_]+)`).FindAllStringSubmatch(text[start:end], -1) {
		sent[match[1]+" "+kind(match[2])] = true
	}
	if len(sent) == 0 {
		t.Fatal("phase B sends no command pair")
	}
	for pair := range sent {
		if !checked[pair] {
			t.Fatalf("phase B sends %s without preflighting that command on that kind of key", pair)
		}
	}
	// The call that creates the namespace metadata checks the permission to delete the epoch before it deletes it.
	check, remove := strings.Index(text, "redis.acl_check_cmd('DEL', epoch_key)"), strings.Index(text, "redis.call('DEL', epoch_key)")
	if check < 0 || remove < check {
		t.Fatal("the metadata-creating call deletes the epoch key before checking the permission")
	}
	for _, scoped := range []string{"'PEXPIRE', connections", "'PEXPIRE', metadata", "'HSET', metadata", "'ZREM', index", "'PEXPIRE', index", "'DEL', index"} {
		if !strings.Contains(text, "redis.acl_check_cmd("+scoped) {
			t.Fatalf("no preflight of %s", scoped)
		}
	}
}
