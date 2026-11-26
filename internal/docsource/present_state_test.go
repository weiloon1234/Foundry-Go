package docsource

import (
	"strconv"
	"strings"
	"testing"
)

const wantedFix = `say what to do (for example "add yours as the last line"), or bind the fact to its source with a compiled-source block`

func presentStateOf(t *testing.T, policy Policy, text string) []string {
	t.Helper()
	document, err := parseDocument(policy, nil, ".claude/skills/model/SKILL.md", []byte(text), func(string) (source, error) { return source{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, failure := range document.BindingErrors {
		if strings.Contains(failure.Error(), "[doc-present-state]") {
			found = append(found, failure.Error())
		}
	}
	return found
}

// wantPresentState is the whole finding the rule prints for phrase at line.
func wantPresentState(line int, phrase string) string {
	return ".claude/skills/model/SKILL.md:" + strconv.Itoa(line) + `: [doc-present-state] "` + phrase +
		`" describes what is true at the time of writing, which nothing keeps true; ` + wantedFix +
		". Foundry guide: developer-tooling-and-testing#recipe-application-documents"
}

func TestPresentStateRefusesEveryListedPhrase(t *testing.T) {
	for _, phrase := range presentStatePhrases {
		for _, written := range []string{phrase, strings.ToUpper(phrase[:1]) + phrase[1:], strings.ToUpper(phrase)} {
			found := presentStateOf(t, ApplicationPolicy(), "# Title\n\nSome words\nthen "+written+" and more.\n")
			if len(found) != 1 || found[0] != wantPresentState(4, phrase) {
				t.Errorf("%q: findings %q", written, found)
			}
		}
	}
}

func TestPresentStatePhraseAcrossLineBreakAndEmphasis(t *testing.T) {
	for name, text := range map[string]string{
		"soft line break": "Entries stop at\npresent here.\n",
		"emphasis":        "Entries stop at *present* here.\n",
		"extra spaces":    "Entries stop at   present here.\n",
	} {
		found := presentStateOf(t, ApplicationPolicy(), text)
		if len(found) != 1 || found[0] != wantPresentState(1, "at present") {
			t.Errorf("%s: findings %q", name, found)
		}
	}
}

func TestPresentStateApostropheFormMatches(t *testing.T) {
	found := presentStateOf(t, ApplicationPolicy(), "Check today's list.\n")
	if len(found) != 1 || found[0] != wantPresentState(1, "today") {
		t.Fatalf("findings %q", found)
	}
}

func TestPresentStateIgnoresWhatIsNotProse(t *testing.T) {
	for name, text := range map[string]string{
		"fenced go":        "```go\n// today\nvar newest = 1\n```\n",
		"fenced text":      "```text\nright now\n```\n",
		"tilde fence":      "~~~sh\necho currently\n~~~\n",
		"inline code":      "Use `today` or `at present` here.\n",
		"link destination": "See [the guide](https://example.test/today/newest).\n",
		"autolink":         "See <https://example.test/today>.\n",
		"html comment":     "<!-- so far, for now -->\ntext\n",
		"inline comment":   "text <!-- currently --> text\n",
		"front matter":     "---\nname: x\ndescription: The newest entry, today.\n---\n\n# Body\n",
		"indented code":    "text\n\n    today\n",
	} {
		if found := presentStateOf(t, ApplicationPolicy(), text); len(found) != 0 {
			t.Errorf("%s: findings %q", name, found)
		}
	}
}

func TestPresentStateAllowsNearbyWords(t *testing.T) {
	for _, text := range []string{
		"Pin the latest tag.\n", "The current user signs in.\n", "Use it now.\n", "Nowadays it is fine.\n",
		"Todays list.\n", "Newer entries come last.\n", "Currency and recently are fine.\n",
		"The sofa far away.\n", "Midnight and todayish.\n",
		"At the present time of day.\n", "Present tense is fine.\n",
	} {
		if found := presentStateOf(t, ApplicationPolicy(), text); len(found) != 0 {
			t.Errorf("%q: findings %q", text, found)
		}
	}
}

func TestPresentStateWordFollowedByCodeSpanNeverJoins(t *testing.T) {
	if found := presentStateOf(t, ApplicationPolicy(), "so `x` far\n"); len(found) != 0 {
		t.Fatalf("findings %q", found)
	}
}

func TestPresentStateOneFindingPerOccurrenceInLineOrder(t *testing.T) {
	text := "# Heading\n\nThe newest one.\n\n- item for now\n- other\n\n| a | b |\n|---|---|\n| today | x |\n\nLast: at the moment.\n"
	found := presentStateOf(t, ApplicationPolicy(), text)
	want := []string{wantPresentState(3, "newest"), wantPresentState(5, "for now"), wantPresentState(10, "today"), wantPresentState(12, "at the moment")}
	if strings.Join(found, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings:\n%s\nwant:\n%s", strings.Join(found, "\n"), strings.Join(want, "\n"))
	}
}

func TestPresentStateTwoOccurrencesOnOneLine(t *testing.T) {
	found := presentStateOf(t, ApplicationPolicy(), "Today and newest.\n")
	if len(found) != 2 || found[0] != wantPresentState(1, "today") || found[1] != wantPresentState(1, "newest") {
		t.Fatalf("findings %q", found)
	}
}

func TestPresentStateIsAnApplicationRule(t *testing.T) {
	if found := presentStateOf(t, FrameworkPolicy(), "The newest one, today.\n"); len(found) != 0 {
		t.Fatalf("the framework's guides are not checked: %q", found)
	}
}
