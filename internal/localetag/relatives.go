// Package localetag finds the locales that can stand in for a requested one. The
// server and the generated client share its rule and its script data.
package localetag

import (
	"fmt"
	"iter"
	"strings"

	"golang.org/x/text/language"
)

// Relatives yields the tags that can stand in for a canonical tag, nearest first:
// the tag without its last parts, the language with the script that the tag
// implies (zh-Hant for zh-TW), and the bare language. The bare language does not
// stand in for a tag that names another script than the language implies.
func Relatives(tag string) iter.Seq[string] {
	return func(yield func(string) bool) {
		base, rest, more := strings.Cut(tag, "-")
		for end := strings.LastIndexByte(tag, '-'); end > len(base); end = strings.LastIndexByte(tag[:end], '-') {
			if !yield(tag[:end]) {
				return
			}
		}
		named, _, _ := strings.Cut(rest, "-")
		if len(named) != 4 || !letters(named) {
			named = ""
			if implied := script(tag); implied != "" && !yield(base+"-"+implied) {
				return
			}
		}
		if more && (named == "" || named == script(base)) {
			yield(base)
		}
	}
}

// Scripts returns the data a client needs to decide as Relatives does among the
// supported tags: the script that each language implies, keyed by the language,
// and the regions that imply another one, keyed like zh-TW. A language without a
// supported tag that names a script lists no regions, because they decide nothing.
func Scripts(supported []string) map[string]string {
	result := make(map[string]string)
	for _, tag := range supported {
		base, rest, _ := strings.Cut(tag, "-")
		if _, listed := result[base]; !listed {
			if implied := script(base); implied != "" {
				result[base] = implied
			}
		}
		named, _, _ := strings.Cut(rest, "-")
		if len(named) != 4 || !letters(named) {
			continue
		}
		for _, region := range regions() {
			if implied := script(base + "-" + region); implied != "" && implied != result[base] {
				result[base+"-"+region] = implied
			}
		}
	}
	return result
}

// script returns the ISO 15924 script that a tag names or implies by CLDR's likely
// subtags, or "" when it is unknown.
func script(tag string) string {
	parsed, err := language.Parse(tag)
	if err != nil {
		return ""
	}
	found, confidence := parsed.Script()
	if confidence == language.No {
		return ""
	}
	return found.String()
}

func letters(text string) bool {
	for i := range len(text) {
		if c := text[i] | 0x20; c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

// regions lists every region subtag that a tag can hold.
func regions() []string {
	var result []string
	add := func(region string) {
		if _, err := language.ParseRegion(region); err == nil {
			result = append(result, region)
		}
	}
	for first := 'A'; first <= 'Z'; first++ {
		for second := 'A'; second <= 'Z'; second++ {
			add(string([]rune{first, second}))
		}
	}
	for number := 1; number < 1000; number++ {
		add(fmt.Sprintf("%03d", number))
	}
	return result
}
