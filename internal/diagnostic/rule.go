package diagnostic

import "sort"

// Rule is one check's finding kind. Its ID is stable machine-read output; Guide and
// Anchor name the framework guide page and explicit anchor that teach the fix.
// Application, when set, is the anchor of the same guide that teaches the fix to an
// application's developer; a finding raised for an application prints it instead.
type Rule struct {
	ID          string
	Guide       string
	Anchor      string
	Application string
}

// Reference is the `guide#anchor` token the message prints and an application skill
// declares in a `Foundry guides:` line.
func (r Rule) Reference() string { return r.Guide + "#" + r.Anchor }

// ApplicationReference is the token printed for a finding raised for an application:
// the application anchor when the rule has one, otherwise Reference.
func (r Rule) ApplicationReference() string {
	if r.Application == "" {
		return r.Reference()
	}
	return r.Guide + "#" + r.Application
}

// Skills maps each `guide#anchor` reference to the application skills declaring it.
type Skills map[string][]string

// Add records that skill declares reference. Names stay sorted and unique.
func (s Skills) Add(reference, skill string) {
	names := s[reference]
	i := sort.SearchStrings(names, skill)
	if i < len(names) && names[i] == skill {
		return
	}
	names = append(names, "")
	copy(names[i+1:], names[i:])
	names[i] = skill
	s[reference] = names
}

const (
	tooling = "developer-tooling-and-testing"
	authors = "recipe-author-examples"
	apps    = "recipe-application-documents"
	pinned  = "pinned-documentation-checks"
	limits  = "document-limits"
	guides  = "recipe-reference-guides"
	retired = "retired-names"
)

// The rules of every check. Each guide anchor is validated by the framework's
// documentation gate (see Rules).
var (
	RouteNesting       = Rule{"route-nesting", "flat-routes", "staged-routes", ""}
	RouteHelper        = Rule{"route-helper", "flat-routes", "generated-helpers", ""}
	RouteHelperMissing = Rule{"route-helper-missing", "flat-routes", "generated-helpers", ""}
	ModelTable         = Rule{"model-table", "model-declarations", "recipe-declare-table", ""}
	QueryDiscarded     = Rule{"query-discarded", "model-queries", "recipe-read-models", ""}
	InsertIncomplete   = Rule{"insert-incomplete", "model-writes", "recipe-write-models", ""}
	RawSQL             = Rule{"raw-sql", "database-runtime", "no-raw-policy", ""}
	GeneratedStale     = Rule{"generated-stale", "model-declarations", "recipe-stale-declarations", ""}
	GenerateDecl       = Rule{"generate-declaration", "model-declarations", "diagnose-declarations", ""}

	LabelUntranslated = Rule{"label-untranslated", tooling, "contract-labels", ""}

	EnumList              = Rule{"enum-list", "migrations-and-seeding", "recipe-enum-lists", ""}
	MigrationUnregistered = Rule{"migration-unregistered", "migrations-and-seeding", "recipe-register-migration", ""}

	GuidesDeclaration           = Rule{"guides-declaration", tooling, guides, ""}
	AnchorInvalid               = Rule{"anchor-invalid", tooling, authors, guides}
	AnchorDuplicate             = Rule{"anchor-duplicate", tooling, authors, ""}
	AnchorMissing               = Rule{"anchor-missing", tooling, guides, ""}
	GuideName                   = Rule{"guide-name", tooling, guides, ""}
	GuideMissing                = Rule{"guide-missing", tooling, guides, ""}
	GuideRelease                = Rule{"guide-release", tooling, "recipe-read-pinned-guides", ""}
	RetiredCommand              = Rule{"retired-command", tooling, pinned, ""}
	RetiredAPI                  = Rule{"retired-api", tooling, pinned, ""}
	AmbiguousAPI                = Rule{"ambiguous-api", tooling, pinned, ""}
	LedgerShape                 = Rule{"ledger-shape", tooling, retired, ""}
	RemovalUnledgered           = Rule{"removal-unledgered", tooling, retired, ""}
	RemovalOnStableLine         = Rule{"removal-on-stable-line", tooling, retired, ""}
	SignatureChangeOnStableLine = Rule{"signature-change-on-stable-line", tooling, retired, ""}
	LedgerEntryLost             = Rule{"ledger-entry-lost", tooling, retired, ""}
	SurfaceStale                = Rule{"surface-stale", tooling, retired, ""}
	DocLimit                    = Rule{"doc-limit", tooling, limits, ""}
	DocFile                     = Rule{"doc-file", tooling, pinned, ""}
	DocComment                  = Rule{"doc-comment", tooling, limits, ""}
	APIComment                  = Rule{"api-comment", tooling, "api-comments", ""}

	DocRendered       = Rule{"doc-rendered", tooling, authors, apps}
	DocMarker         = Rule{"doc-marker", tooling, authors, apps}
	DocRegion         = Rule{"doc-region", tooling, authors, apps}
	DocBinding        = Rule{"doc-binding", tooling, authors, apps}
	DocSectionAnchor  = Rule{"doc-section-anchor", tooling, authors, apps}
	DocAgentEntry     = Rule{"doc-agent-entry", tooling, authors, apps}
	DocInputs         = Rule{"doc-inputs", tooling, authors, apps}
	DocWorkedExample  = Rule{"doc-worked-example", tooling, apps, ""}
	DocExampleUnbound = Rule{"doc-example-unbound", tooling, apps, ""}
	DocPresentState   = Rule{"doc-present-state", tooling, apps, ""}
	DocLink           = Rule{"doc-link", tooling, authors, ""}
	DocMilestone      = Rule{"doc-milestone", tooling, authors, ""}
	DocModelExample   = Rule{"doc-model-example", "model-declarations", "recipe-declare-table", ""}
	FixtureGoVersion  = Rule{"fixture-go-version", tooling, "documentation-gate", ""}
	BlueprintNumbered = Rule{"blueprint-numbered", tooling, "documentation-gate", ""}
	ChangelogShape    = Rule{"changelog-shape", tooling, "documentation-gate", ""}
	RuleCatalogue     = Rule{"rule-catalogue", tooling, "diagnostic-rules", ""}
)

// Rules lists every rule once. The framework's documentation gate checks that each
// guide and anchor exists and that the tooling guide lists each ID.
func Rules() []Rule {
	return []Rule{
		RouteNesting, RouteHelper, RouteHelperMissing, ModelTable, QueryDiscarded, InsertIncomplete, RawSQL, GeneratedStale, GenerateDecl,
		EnumList, MigrationUnregistered, LabelUntranslated,
		GuidesDeclaration, AnchorInvalid, AnchorDuplicate, AnchorMissing, GuideName, GuideMissing, GuideRelease,
		RetiredCommand, RetiredAPI, AmbiguousAPI, LedgerShape, RemovalUnledgered, RemovalOnStableLine, SignatureChangeOnStableLine, LedgerEntryLost, SurfaceStale, DocLimit, DocFile, DocComment, APIComment,
		DocRendered, DocMarker, DocRegion, DocBinding, DocSectionAnchor, DocAgentEntry, DocInputs, DocWorkedExample, DocPresentState, DocExampleUnbound,
		DocLink, DocMilestone, DocModelExample, FixtureGoVersion, BlueprintNumbered, ChangelogShape, RuleCatalogue,
	}
}
