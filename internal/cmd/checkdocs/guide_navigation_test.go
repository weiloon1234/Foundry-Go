package main

import (
	"strings"
	"testing"
)

func TestAgentEntryLinksEveryRecipe(t *testing.T) {
	const entry = "<a id=\"agent-entry\"></a>\n## Agent entry\n\n- [Read](#recipe-read)\n"
	const read = "\n<a id=\"recipe-read\"></a>\n## Read\n"
	const write = "\n<a id=\"recipe-write\"></a>\n## Write\n"
	for _, test := range []struct{ name, guide, want string }{
		{"complete", entry + "- [Write](#recipe-write)\n" + read + write, ""},
		{"several links on one line", "<a id=\"agent-entry\"></a>\n## Agent entry\n\n- Use: [Read](#recipe-read), [Write](#recipe-write)\n" + read + write, ""},
		{"missing", entry + read + write, `docs/guides/example.md:9: [doc-agent-entry] recipe "recipe-write": missing from the guide's Agent entry`},
		{"linked only from the text", entry + read + "\n[Write](#recipe-write)\n" + write, `recipe "recipe-write": missing`},
		{"other anchors stay free", entry + read + "\n<a id=\"background\"></a>\n## Background\n", ""},
		{"an anchor in an example is text", entry + read + "\n```markdown\n<a id=\"recipe-write\"></a>\n```\n", ""},
		{"no Agent entry", read + write, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := testRepository(t)
			writeTestFile(t, root, "docs/guides/example.md", test.guide)
			err := checkRepository(root)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("want %q, got %v", test.want, err)
			}
		})
	}
}

func TestGuideNamesFrameworkImports(t *testing.T) {
	const source = "tests/fixtures/consumer/example/query.go"
	const code = `package example

import (
	"example.test/consumer/models"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

// doc-example:begin framework
var protected = foundryhttp.Use(foundryhttp.CredentialRequests())

// doc-example:end framework

// doc-example:begin ordinary
var name = models.Name

// doc-example:end ordinary
`
	framework := "<!-- compiled-source: " + source + "#framework -->\n```go\nvar protected = foundryhttp.Use(foundryhttp.CredentialRequests())\n```\n"
	ordinary := "<!-- compiled-source: " + source + "#ordinary -->\n```go\nvar name = models.Name\n```\n"
	for _, test := range []struct{ name, guide, want string }{
		{"named", "Framework imports from `github.com/weiloon1234/Foundry-Go`: `http` as `foundryhttp`.\n\n" + framework, ""},
		{"not named", framework, `docs/guides/example.md:1: [doc-binding] framework package "foundryhttp": used without its import path`},
		{"no framework package", ordinary, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := testRepository(t)
			writeTestFile(t, root, source, code)
			writeTestFile(t, root, "docs/guides/example.md", test.guide)
			writeTestFile(t, root, "docs/guides/other.md", framework+"\nFramework imports from `github.com/weiloon1234/Foundry-Go`.\n\n"+ordinary)
			err := checkRepository(root)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("want %q, got %v", test.want, err)
			}
		})
	}
}
