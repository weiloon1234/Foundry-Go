package changelog

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const sample = `# Changelog

## Unreleased

Corrections:

- One.

## v1.7.0 — 2027-01-02

Intro.

What needs a look before the upgrade:

- **Behaviour change.** First
  continues.
- **Upgrade step.** Second.

  Second paragraph.

Corrections:

- Not in the list.

## v1.6.1 — 2027-01-01

What needs a look before the upgrade:

Nothing.

## v1.6.0 — 2026-12-24

What needs a look before the upgrade:

- An item without a class.

Input that is refused:

- Older sections keep their shape.

## v1.5.1 — 2026-12-23

Text only.
`

func versions(releases []Release) []string {
	var result []string
	for _, release := range releases {
		result = append(result, release.Version)
	}
	return result
}

func TestReadFindsWhatNeedsALook(t *testing.T) {
	releases := Read([]byte(sample))
	if got := versions(releases); !slices.Equal(got, []string{"Unreleased", "v1.7.0", "v1.6.1", "v1.6.0", "v1.5.1"}) {
		t.Fatal(got)
	}
	for i, want := range []struct {
		listed bool
		look   []string
	}{
		{false, nil},
		{true, []string{"**Behaviour change.** First\n  continues.", "**Upgrade step.** Second.\n  Second paragraph."}},
		{true, nil},
		{true, []string{"An item without a class.", "Older sections keep their shape."}},
		{false, nil},
	} {
		if releases[i].Listed != want.listed || !slices.Equal(releases[i].Look, want.look) {
			t.Errorf("%s: listed %v, look %q", releases[i].Version, releases[i].Listed, releases[i].Look)
		}
	}
	if last := releases[4]; last.First != 41 || last.Last != 43 {
		t.Error("lines of the last section", last.First, last.Last)
	}
}

func TestBetweenSelectsTheReleasesOfAnUpgrade(t *testing.T) {
	releases := Read([]byte(sample))
	for _, test := range []struct {
		from, to string
		want     []string
	}{
		{"v1.5.1", "v1.6.1", []string{"v1.6.1", "v1.6.0"}},
		{"v1.6.0", "v1.7.0", []string{"v1.7.0", "v1.6.1"}},
		{"v1.7.0", "v1.7.0", nil},
		{"v1.7.0", "v1.7.1-0.20270103000000-0123456789ab", []string{"Unreleased"}},
		{"v1.6.2-0.20270101120000-0123456789ab", "v1.7.0", []string{"v1.7.0"}},
	} {
		got, err := Between(releases, test.from, test.to)
		if err != nil || !slices.Equal(versions(got), test.want) {
			t.Errorf("%s to %s: %v %v", test.from, test.to, versions(got), err)
		}
	}
	if _, err := Between(releases, "main", "v1.7.0"); err == nil {
		t.Error("a branch passed as a version")
	}
}

func TestCheckHoldsTheShapeOfNewSections(t *testing.T) {
	if err := Check([]byte(sample)); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct{ old, new, want string }{
		"no list":         {"What needs a look before the upgrade:\n\nNothing.\n", "Text.\n", "CHANGELOG.md:25: [changelog-shape] section v1.6.1: does not say what needs a look"},
		"empty list":      {"Nothing.\n", "", "CHANGELOG.md:27: [changelog-shape] section v1.6.1: does not say what needs a look"},
		"no class":        {"**Behaviour change.** First", "First", `section v1.7.0: the item "First\n  continues." has no class`},
		"separate list":   {"Corrections:\n\n- Not in", "Input that is refused:\n\n- Not in", `section v1.7.0: has a separate list "Input that is refused:"`},
		"unreleased item": {"Corrections:\n\n- One.", "What needs a look before the upgrade:\n\n- One.", `section Unreleased: the item "One." has no class`},
	} {
		changed := strings.Replace(sample, test.old, test.new, 1)
		if err := Check([]byte(changed)); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRepositoryChangelogKeepsItsShape(t *testing.T) {
	data, err := os.ReadFile("../../" + File)
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(data); err != nil {
		t.Fatal(err)
	}
	between, err := Between(Read(data), "v1.5.1", "v1.6.0")
	if err != nil || !slices.Equal(versions(between), []string{"v1.6.0", "v1.5.2"}) || len(between[0].Look) != 3 || len(between[1].Look) != 4 {
		t.Fatal(versions(between), err)
	}
	// The only release with a separate list of refused input.
	between, err = Between(Read(data), "v1.3.1", "v1.3.2")
	if err != nil || len(between) != 1 || !slices.ContainsFunc(between[0].Look, func(item string) bool {
		return strings.HasPrefix(item, "**Input rejection.** `down`, `up` and `maintenance:status` fail with a memory maintenance store.")
	}) {
		t.Fatal(versions(between), err)
	}
}
