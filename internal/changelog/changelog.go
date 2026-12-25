// Package changelog reads the release sections of CHANGELOG.md, so that
// `foundry upgrade` can show what a project has to look at, and holds the shape
// that a program can read.
package changelog

import (
	"fmt"
	"slices"
	"strings"

	semver "github.com/Masterminds/semver/v3"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// File is the changelog's name in the framework module.
const File = "CHANGELOG.md"

const (
	// lookHeading starts a release's list of what a person has to look at.
	lookHeading    = "What needs a look before the upgrade:"
	nothingLine    = "Nothing."
	refusedHeading = "Input that is refused:"
	unreleased     = "Unreleased"
	// lastUnshaped is the last release whose section is free text.
	lastUnshaped = "v1.6.0"
)

// classes begin every item of the list.
var classes = []string{"Security fix.", "Data-loss fix.", "Blocked server fix.", "Behaviour change.", "Input rejection.", "Upgrade step."}

// Release is one section of the changelog.
type Release struct {
	Version string
	// First and Last are the section's lines, counted from 1.
	First, Last int
	// Look holds the Markdown of what needs a look, one entry for each item. The
	// items of an older section's separate list of refused input follow.
	Look []string
	// Listed reports that the section says what needs a look, or that nothing
	// does. A section without it has to be read as a whole.
	Listed bool

	list, refused int
}

// Read returns the sections in the order of the file.
func Read(data []byte) []Release {
	var releases []Release
	inList, blank := false, false
	for i, line := range strings.Split(string(data), "\n") {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			version, _, _ := strings.Cut(heading, " ")
			releases = append(releases, Release{Version: version, First: i + 1, Last: i + 1})
			inList = false
			continue
		}
		if len(releases) == 0 {
			continue
		}
		if strings.TrimSpace(line) == "" {
			blank = true
			continue
		}
		release := &releases[len(releases)-1]
		release.Last = i + 1
		item, starts := strings.CutPrefix(line, "- ")
		switch {
		case line == lookHeading:
			release.list, inList = i+1, true
		case line == refusedHeading:
			release.refused, inList = i+1, true
		case !inList:
		case starts:
			release.Look, release.Listed = append(release.Look, item), true
		case line == nothingLine:
			release.Listed = true
		case len(release.Look) != 0 && (!blank || strings.HasPrefix(line, " ")):
			release.Look[len(release.Look)-1] += "\n" + line
		default:
			inList = false
		}
		blank = false
	}
	return releases
}

// Between returns the sections after the version from up to the version to, in the
// order of the file. Unreleased belongs to a version without a section of its own.
func Between(releases []Release, from, to string) ([]Release, error) {
	first, err := semver.NewVersion(from)
	if err != nil {
		return nil, safeerror.New(fmt.Sprintf("%q is not a version such as v1.6.0", from))
	}
	last, err := semver.NewVersion(to)
	if err != nil {
		return nil, safeerror.New(fmt.Sprintf("%q is not a version such as v1.6.0", to))
	}
	tagged := slices.ContainsFunc(releases, func(release Release) bool { return release.Version == to })
	var result []Release
	for _, release := range releases {
		version, err := semver.NewVersion(release.Version)
		if release.Version == unreleased && !tagged && last.GreaterThan(first) || err == nil && version.GreaterThan(first) && !version.GreaterThan(last) {
			result = append(result, release)
		}
	}
	return result, nil
}

// Check holds the shape of every section after lastUnshaped: it lists what needs
// a look, or says "Nothing.", and each item begins with its class. The unreleased
// section needs the list only when it gets its version.
func Check(data []byte) error {
	var failures []error
	for _, release := range Read(data) {
		version, err := semver.NewVersion(release.Version)
		if release.Version != unreleased && (err != nil || !version.GreaterThan(semver.MustParse(lastUnshaped))) {
			continue
		}
		report := func(line int, problem, fix string) {
			failures = append(failures, diagnostic.ChangelogShape.At(File, line, 0).Say("section "+release.Version, problem).To(fix).Err())
		}
		if !release.Listed && (release.Version != unreleased || release.list != 0) {
			report(max(release.list, release.First), "does not say what needs a look", fmt.Sprintf("write %q with its items, or with the line %q", lookHeading, nothingLine))
		}
		for _, item := range release.Look {
			if !slices.ContainsFunc(classes, func(class string) bool { return strings.HasPrefix(item, "**"+class+"** ") }) {
				report(release.list, fmt.Sprintf("the item %.60q has no class", item), "begin it with **"+strings.Join(classes, "**, **")+"**")
			}
		}
		if release.refused != 0 {
			report(release.refused, fmt.Sprintf("has a separate list %q", refusedHeading), fmt.Sprintf("move its items to %q as **Input rejection.**", lookHeading))
		}
	}
	return safeerror.Join("changelog check failed", failures...)
}
