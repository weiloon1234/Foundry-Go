package errordiag_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type secretError struct{}

func (secretError) Error() string { return "password=hunter2" }

type hostileUnwrap struct{}

func (hostileUnwrap) Error() string { return "hostile" }
func (hostileUnwrap) Unwrap() error { panic("private") }

func TestDescribeIsRedactedAndBounded(t *testing.T) {
	err := fmt.Errorf("handler: %w", safeerror.WrapFault(fault.Internal, "query failed", secretError{}))
	d := errordiag.Describe(err)
	rendered := fmt.Sprintf("%+v", d)
	if strings.Contains(rendered, "hunter2") {
		t.Fatal("diagnostic formatted an application error", rendered)
	}
	if len(d.Faults) != 1 || d.Faults[0].Code != fault.Internal || d.Faults[0].Message != "query failed" {
		t.Fatalf("fault note missing: %+v", d)
	}
	if len(d.Types) != 4 || d.Types[3] != "errordiag_test.secretError" {
		t.Fatalf("type chain missing: %+v", d.Types)
	}
	if errordiag.Describe(nil).IsZero() == false {
		t.Fatal("nil error produced a diagnostic")
	}
	if !errordiag.Describe(hostileUnwrap{}).Truncated {
		t.Fatal("failing Unwrap must truncate, not crash")
	}
	joined := errors.Join(fault.Overloaded, safeerror.NewFault(fault.Closed, "closed"))
	if d := errordiag.Describe(joined); len(d.Faults) != 2 {
		t.Fatalf("joined faults missing: %+v", d)
	}
}

func call[K, R any](f func(K) R) R {
	var k K
	return f(k)
}

type catcher[K any] struct{ called bool }

func (*catcher[K]) Error() string { return "application error" }
func (c *catcher[K]) FoundryDiagnostic(K) []fault.Attribute {
	c.called = true
	return []fault.Attribute{{Key: "secret", Value: "must not publish"}}
}
func diagnosticCatcher[K any](_ func(K) []fault.Attribute) *catcher[K] { return new(catcher[K]) }

type databaseError = database.Error

type promotedDiagnostic struct{ *databaseError }

func TestDiagnosticCapabilitiesFailClosedAndStayWithConcreteOwners(t *testing.T) {
	db := database.NewError("read", database.NotFound).(*database.Error)
	var response errordiag.Provider
	if !errors.As(foundryhttp.NotFound.WithCause(errors.New("cause")), &response) {
		t.Fatal("response lost diagnostic capability")
	}
	for _, attributes := range [][]fault.Attribute{
		call(db.FoundryDiagnostic),
		call(foundryhttp.NotFound.FoundryDiagnostic),
		call(response.FoundryDiagnostic),
	} {
		if len(attributes) != 0 {
			t.Fatal("zero seal published diagnostic", attributes)
		}
	}
	captured := diagnosticCatcher(db.FoundryDiagnostic)
	for _, err := range []error{captured, promotedDiagnostic{db}, &promotedDiagnostic{db}} {
		if diagnostic := errordiag.Describe(err); len(diagnostic.Attributes) != 0 {
			t.Fatal("application diagnostic was trusted", diagnostic.Attributes)
		}
	}
	if captured.called {
		t.Fatal("application captured a diagnostic capability")
	}
	for _, err := range []error{db, foundryhttp.NotFound, foundryhttp.NotFound.WithCause(errors.New("cause"))} {
		if diagnostic := errordiag.Describe(err); len(diagnostic.Attributes) == 0 {
			t.Fatalf("framework diagnostic %T lost its attributes", err)
		}
	}
}

func TestTransparentSnapshotsDoNotExhaustFaultNotes(t *testing.T) {
	first := safeerror.NewFault(fault.Invalid, "first")
	wrapped := first
	for range 12 {
		wrapped = safeerror.Prefix("context", wrapped)
	}
	second := safeerror.NewFault(fault.Invalid, "first") // same text, distinct construction
	panicked := safeerror.Panic("callback panicked", []fault.Frame{{Function: "origin", Line: 42}})
	result := errordiag.Describe(errors.Join(wrapped, second, panicked))
	if len(result.Faults) != 3 || len(result.Frames) != 1 || result.Frames[0].Function != "origin" {
		t.Fatalf("transparent wrappers hid distinct snapshots: %+v", result)
	}
}

func TestApplicationFaultsAreRecordedByCodeOnly(t *testing.T) {
	private := fault.Wrap(fault.Overloaded, "gateway refused hunter2", secretError{})
	d := errordiag.Describe(fmt.Errorf("charge: %w", private))
	if len(d.Faults) != 1 || d.Faults[0] != (fault.Note{Code: fault.Overloaded, Message: "overloaded"}) {
		t.Fatalf("application fault code missing: %+v", d)
	}
	if strings.Contains(fmt.Sprintf("%+v", d), "hunter2") {
		t.Fatal("diagnostic published an application message", d)
	}
	// One application fault that two errors wrap is one failure, and the framework's own fault around it is another.
	d = errordiag.Describe(errors.Join(private, safeerror.WrapFault(fault.Internal, "job failed", private)))
	if len(d.Faults) != 2 || d.Faults[0].Code != fault.Overloaded || d.Faults[1] != (fault.Note{Code: fault.Internal, Message: "job failed"}) {
		t.Fatalf("faults: %+v", d.Faults)
	}
	var missing *fault.Error
	for _, unrecorded := range []error{fault.New("private.code", "private"), fault.New(fault.Panicked, "private"), missing} {
		if d := errordiag.Describe(unrecorded); len(d.Faults) != 0 {
			t.Fatalf("a private code or a panic that the framework did not recover was published: %+v", d.Faults)
		}
	}
}

func TestRevealedErrorsAreDescribedByTheErrorItself(t *testing.T) {
	for _, test := range []struct {
		name  string
		cause error
		want  fault.Diagnostic
	}{
		{"private error", secretError{}, fault.Diagnostic{Types: []string{"errordiag_test.secretError"}}},
		{"framework fault", safeerror.WrapFault(fault.Invalid, "stored value does not fit", secretError{}), fault.Diagnostic{
			Types:  []string{"*safeerror.owned", "*fault.Error", "errordiag_test.secretError"},
			Faults: []fault.Note{{Code: fault.Invalid, Message: "stored value does not fit"}},
		}},
		{"application fault", fault.Wrap(fault.Conflict, "hunter2", secretError{}), fault.Diagnostic{
			Types:  []string{"*fault.Error", "errordiag_test.secretError"},
			Faults: []fault.Note{{Code: fault.Conflict, Message: "conflict"}},
		}},
		{"framework attributes", database.NewError("read", database.UniqueViolation), fault.Diagnostic{
			Types:      []string{"*database.Error"},
			Attributes: []fault.Attribute{{Key: "database_code", Value: "unique_violation"}},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.want.Types = append([]string{"*safeerror.redacted", "*fmt.wrapError"}, test.want.Types...)
			if d := errordiag.Describe(safeerror.Reveal("driver failed", fmt.Errorf("scan: %w", test.cause))); !reflect.DeepEqual(d, test.want) {
				t.Fatalf("diagnostic = %+v, want %+v", d, test.want)
			}
		})
	}
}
