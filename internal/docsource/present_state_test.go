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

func TestPresentStateSameWordTwiceOnOneLineIsTwoFindings(t *testing.T) {
	found := presentStateOf(t, ApplicationPolicy(), "Today and today.\n")
	if len(found) != 2 || found[0] != wantPresentState(1, "today") || found[1] != found[0] {
		t.Fatalf("findings %q", found)
	}
}

func TestPresentStateNonBreakingSpaceIsASpaceInsideAPhrase(t *testing.T) {
	for name, text := range map[string]string{
		"literal":        "Entries stop at present here.\n",
		"entity":         "Entries stop at&nbsp;present here.\n",
		"numeric entity": "Entries stop at&#160;present here.\n",
		"entity so far":  "It works so&nbsp;far.\n",
	} {
		found := presentStateOf(t, ApplicationPolicy(), text)
		if len(found) != 1 {
			t.Errorf("%s: findings %q", name, found)
		}
	}
	if found := presentStateOf(t, ApplicationPolicy(), "Fish &amp; chips and a&nbsp;b.\n"); len(found) != 0 {
		t.Errorf("entities of other words: %q", found)
	}
}

func TestPresentStateHyphenJoinedWordsAreNotMatched(t *testing.T) {
	for _, text := range []string{
		"Sorted newest-first.\n", "Sorted first-newest here.\n", "Sorted most-recent-first.\n",
		"Sorted most recent-first.\n", "It works so-far.\n", "the today-only list\n",
	} {
		if found := presentStateOf(t, ApplicationPolicy(), text); len(found) != 0 {
			t.Errorf("%q: findings %q", text, found)
		}
	}
	for name, text := range map[string]string{
		"spaced hyphen":   "Sorted newest - first.\n",
		"en dash":         "Sorted newest–first.\n",
		"em dash before":  "Sorted first—newest.\n",
		"em dash after":   "Sorted newest—first.\n",
		"trailing hyphen": "Sorted newest- first.\n",
		"leading hyphen":  "Sorted first -newest.\n",
		"line end hyphen": "Sorted newest-\nfirst.\n",
		"hyphen then end": "Sorted newest-\n",
	} {
		if found := presentStateOf(t, ApplicationPolicy(), text); len(found) != 1 {
			t.Errorf("%s: findings %q", name, found)
		}
	}
}

func TestPresentStateWordNeighbours(t *testing.T) {
	for _, text := range []string{"for_now\n", "todayé\n", "Étoday\n"} {
		if found := presentStateOf(t, ApplicationPolicy(), text); len(found) != 0 {
			t.Errorf("%q: findings %q", text, found)
		}
	}
}

func TestPresentStateNestedAndStructuralNonProse(t *testing.T) {
	for name, text := range map[string]string{
		"fence in list item":   "- item\n\n  ```go\n  // today\n  ```\n",
		"fence in block quote": "> ```text\n> right now\n> ```\n",
		"link title":           "See [the guide](https://example.test/x \"currently\").\n",
		"reference definition": "See [guide].\n\n[guide]: https://example.test/x \"for now\"\n",
		"multi-line comment":   "<!--\nso far\nfor now\n-->\n\ntext\n",
		"html block":           "<div>\nnewest\n</div>\n\ntext\n",
		"only front matter":    "---\nname: today\n---\n",
		"crlf front matter":    "---\r\nname: today\r\n---\r\n\r\n# Body\r\n",
	} {
		if found := presentStateOf(t, ApplicationPolicy(), text); len(found) != 0 {
			t.Errorf("%s: findings %q", name, found)
		}
	}
}

func TestPresentStateOnlyAFenceOnTheFirstLineStartsFrontMatter(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		line int
	}{
		"later fence":           {"Intro today.\n\n---\n\nmore\n\n---\n", 1},
		"thematic break top":    {"---\n\nSee today.\n", 3},
		"unclosed front matter": {"---\nname: x\n\nSee today.\n", 4},
		"text after crlf":       {"---\r\nname: x\r\n---\r\nSee today.\r\n", 4},
	} {
		found := presentStateOf(t, ApplicationPolicy(), tc.text)
		if len(found) != 1 || found[0] != wantPresentState(tc.line, "today") {
			t.Errorf("%s: findings %q", name, found)
		}
	}
}

func TestPresentStateImageAltTextIsProse(t *testing.T) {
	found := presentStateOf(t, ApplicationPolicy(), "![the newest chart](chart.png)\n")
	if len(found) != 1 || found[0] != wantPresentState(1, "newest") {
		t.Fatalf("findings %q", found)
	}
}
