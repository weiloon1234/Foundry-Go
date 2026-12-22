package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/docsource/markdown"
)

const guideIndex = "docs/guides/README.md"

// guideIndexEntry is a list item that starts with a link to a sibling guide.
// Links elsewhere in the index, such as short choices between guides, are not entries.
var guideIndexEntry = regexp.MustCompile(`^- \[[^\]]*\]\(([^)#/]+\.md)(?:#[^)]*)?\)`)

// checkGuideIndex requires the guide index to list every guide exactly once and
// to list no guide that does not exist.
func checkGuideIndex(root string) error {
	data, err := markdown.ReadFile(root, guideIndex, markdown.MaxDocumentBytes)
	if err != nil {
		return diagnostic.DocLink.At(guideIndex, 0, 0).Say("guide index", "cannot be read").To("restore the index that lists every guide").Caused(err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "docs", "guides"))
	if err != nil {
		return err
	}
	guides := make(map[string]bool)
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") && entry.Name() != "README.md" {
			guides[entry.Name()] = true
		}
	}
	var failures []error
	listed := make(map[string]int)
	for number, line := range strings.Split(string(data), "\n") {
		match := guideIndexEntry.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		name := match[1]
		switch first := listed[name]; {
		case first != 0:
			failures = append(failures, diagnostic.DocLink.At(guideIndex, number+1, 0).Say(fmt.Sprintf("guide %s", name), fmt.Sprintf("already listed on line %d", first)).To("keep one entry for each guide").Err())
		case !guides[name]:
			failures = append(failures, diagnostic.DocLink.At(guideIndex, number+1, 0).Say(fmt.Sprintf("guide %s", name), "listed but does not exist").To("remove the entry or restore the guide").Err())
		}
		if listed[name] == 0 {
			listed[name] = number + 1
		}
	}
	for _, entry := range entries {
		if name := entry.Name(); guides[name] && listed[name] == 0 {
			failures = append(failures, diagnostic.DocLink.At("docs/guides/"+name, 0, 0).Say("guide", "missing from the guide index").To("add one entry for it to docs/guides/README.md").Err())
		}
	}
	return errors.Join(failures...)
}
