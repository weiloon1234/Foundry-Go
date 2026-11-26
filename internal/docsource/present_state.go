package docsource

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/docsource/markdown"
)

// presentStateReason is why every phrase of presentStatePhrases is refused: each
// one makes a sentence a statement about the moment of writing, and a document
// has no owner that revisits such a sentence when the code changes. "latest",
// "current" and "now" alone are not listed: they have too many legitimate uses.
const presentStateReason = "describes what is true at the time of writing, which nothing keeps true"

const presentStateFix = `say what to do (for example "add yours as the last line"), or bind the fact to its source with a compiled-source block`

// presentStatePhrases is the closed list of words and phrases that doc-present-state
// refuses in prose, lower-case, matched case-insensitively on word boundaries with
// any run of whitespace standing for the single space of a phrase.
var presentStatePhrases = []string{
	"today", "currently", "at present", "right now", "so far", "for now",
	"at the moment", "as of now", "newest", "most recent", "most recently",
}

// presentStateFindings reports each occurrence of a listed phrase in the prose of
// a parsed document, in source order. It walks the tree the document check
// already built and reads nothing else.
func presentStateFindings(policy Policy, name string, parsed markdown.Document) []error {
	var found []error
	parsed.ProseRuns(func(run markdown.Run) {
		for i := 0; i < len(run.Text); {
			r, width := utf8.DecodeRuneInString(run.Text[i:])
			if !startsWord(run.Text, i, r) {
				i += width
				continue
			}
			phrase := listedPhraseAt(run.Text[i:])
			if phrase == "" {
				i += width
				continue
			}
			found = append(found, finding(policy, diagnostic.DocPresentState, name, run.Line(i)).Say("", `"`+phrase+`" `+presentStateReason).To(presentStateFix).Err())
			i += len(phrase)
		}
	})
	return found
}

// startsWord reports whether a word begins at offset i of text.
func startsWord(text string, i int, r rune) bool {
	if !isWordRune(r) {
		return false
	}
	previous, _ := utf8.DecodeLastRuneInString(text[:i])
	return i == 0 || !isWordRune(previous)
}

// listedPhraseAt returns the listed phrase that text begins with and that ends on a
// word boundary, or "". An apostrophe ends a word, so "today's" matches "today".
func listedPhraseAt(text string) string {
	for _, phrase := range presentStatePhrases {
		if len(text) < len(phrase) || !strings.EqualFold(text[:len(phrase)], phrase) {
			continue
		}
		if next, _ := utf8.DecodeRuneInString(text[len(phrase):]); len(text) == len(phrase) || !isWordRune(next) {
			return phrase
		}
	}
	return ""
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }
