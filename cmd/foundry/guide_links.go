package main

import (
	"regexp"
	"strings"

	semver "github.com/Masterminds/semver/v3"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/docsource"
	"github.com/weiloon1234/Foundry-Go/internal/docsource/markdown"
	"github.com/weiloon1234/Foundry-Go/internal/doctor"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

var (
	// guideLink matches a link to the framework's documentation on GitHub. Its group is the tag, commit or branch.
	guideLink  = regexp.MustCompile(`https://` + regexp.QuoteMeta(frameworkinfo.ModulePath) + `/(?:tree|blob)/([^/\s)\]"'<>#]+)/docs\b`)
	commitName = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	// pseudoCommit is the commit in a version without a tag.
	pseudoCommit = regexp.MustCompile(`[0-9]{14}-([0-9a-f]{12})$`)
)

// guideName is how a link names the selected release: its tag, or its commit without one.
func guideName(framework doctor.Framework) string {
	if match := pseudoCommit.FindStringSubmatch(framework.Selection.Version); match != nil {
		return match[1]
	}
	return framework.Selection.Version
}

// namesOther reports a link's name that certainly shows another release than the
// selected one: another version, or another commit when the selected one is known.
// A branch and a commit that cannot be compared are not judged.
func namesOther(framework doctor.Framework, name string) bool {
	if commitName.MatchString(name) {
		commit := framework.Revision
		if commit == "" && guideName(framework) != framework.Selection.Version {
			commit = guideName(framework)
		}
		return commit != "" && !strings.HasPrefix(commit, name) && !strings.HasPrefix(name, commit)
	}
	_, err := semver.StrictNewVersion(strings.TrimPrefix(name, "v"))
	return err == nil && name != framework.Selection.Version
}

// checkGuideLinks refuses links to the guides of another release: a reader would
// get rules and declarations that this module does not have.
func checkGuideLinks(document string, data []byte, framework doctor.Framework) error {
	if framework.Replaced {
		return nil
	}
	var failures []error
	lines := markdown.NewLines(data)
	for _, match := range guideLink.FindAllSubmatchIndex(data, -1) {
		if name := string(data[match[2]:match[3]]); namesOther(framework, name) {
			failures = append(failures, diagnostic.GuideRelease.At(document, lines.Number(match[2]), 0).
				Say("guide link", "names "+name+", this module selects "+framework.Selection.Version).To("write "+guideName(framework)+" in the link").Err())
		}
	}
	return safeerror.Join("documentation check failed", failures...)
}

// renderGuideLinks lets the links that checkGuideLinks refuses name the selected release.
func renderGuideLinks(root string, names []string, framework doctor.Framework) error {
	var documents []docsource.Document
	for _, name := range names {
		data, err := markdown.ReadFile(root, name, markdown.DocumentLimit(name))
		if err != nil {
			return err
		}
		var rendered []byte
		last := 0
		for _, match := range guideLink.FindAllSubmatchIndex(data, -1) {
			if namesOther(framework, string(data[match[2]:match[3]])) {
				rendered = append(append(rendered, data[last:match[2]]...), guideName(framework)...)
				last = match[3]
			}
		}
		documents = append(documents, docsource.Document{Path: name, Original: data, Rendered: append(rendered, data[last:]...)})
	}
	return docsource.Render(root, documents)
}
