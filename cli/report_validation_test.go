package cli_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/validation"
)

type newAccount struct{ Username, Password string }

func TestReportListsTheIssuesOfRejectedInput(t *testing.T) {
	const canary = "short"
	rule := validation.All(
		validation.Rules(validation.DefineField("username", func(a newAccount) string { return a.Username }), validation.MinLength[string](1)),
		validation.Rules(validation.DefineField("password", func(a newAccount) string { return a.Password }), validation.MinLength[string](12)),
	)
	check := func(limit int) error {
		limits := validation.DefaultLimits()
		limits.Issues = limit
		return validation.Check(rule, context.Background(), newAccount{Password: canary}, limits)
	}
	all := check(10)
	var rejected *validation.Errors
	if !errors.As(all, &rejected) || len(rejected.Issues()) != 2 {
		t.Fatal("the fixture needs two issues", all)
	}
	want := "run kernel cli: validation failed\n"
	for _, issue := range rejected.Issues() {
		want += "  " + issue.Path + ": " + string(issue.Code) + " - " + issue.Message + "\n"
	}
	if !strings.Contains(want, "\n  /password: foundry.min_length - ") {
		t.Fatal("the fixture has no useful issue", want)
	}
	// The path of an issue can be a key that the caller sent.
	prices := validation.EachValue[map[string]int](validation.Min(1))
	controlling := validation.Check(prices, context.Background(), map[string]int{"a\x1b[2J\nb": 0}, validation.DefaultLimits())
	if !errors.As(controlling, &rejected) || rejected.Issues()[0].Path != "/a\x1b[2J\nb" {
		t.Fatal("the fixture needs a path that controls the terminal", controlling)
	}
	keyLine := "  /a?[2J?b: " + string(rejected.Issues()[0].Code) + " - " + rejected.Issues()[0].Message + "\n"
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{"path that controls the terminal", controlling, "validation failed\n" + keyLine},
		{"in a command", safeerror.Owned("run kernel cli: validation failed", all), want},
		{"truncated", check(1), "validation failed\n" + strings.SplitAfter(want, "\n")[1] + "  (more issues omitted)\n"},
		{"of the whole input", validation.Check(validation.MinLength[string](12), context.Background(), canary, validation.DefaultLimits()), "validation failed\n  input: foundry.min_length - "},
		{"other failure", safeerror.NewFault(fault.Invalid, "no input"), "invalid: no input\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output strings.Builder
			if code := cli.Report(&output, test.err); code != cli.Failure {
				t.Fatalf("exit code %d", code)
			}
			got := output.String()
			if got != test.want && (test.name != "of the whole input" || !strings.HasPrefix(got, test.want)) {
				t.Fatalf("got\n%s\nwant\n%s", got, test.want)
			}
			if strings.Contains(got, canary) {
				t.Fatal("the submitted value was printed")
			}
		})
	}
}
