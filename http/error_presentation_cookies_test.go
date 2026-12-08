package http

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// CredentialTestScope shares the one-field policy with the external transport tests.
func CredentialTestScope(t *testing.T) Scope {
	t.Helper()
	return DefineScope("", "").WithErrorPolicy(serviceErrorPolicy(t, DefineError("temporarily_unavailable", 429, "Try later.")))
}

// CredentialTestResponse supplies an ordinary typed JSON success for a login.
func CredentialTestResponse(t *testing.T) Response[ServiceResult] {
	t.Helper()
	return JSONResponse(200, serviceDescriptor[ServiceResult](t))
}

// An expired session at final publication must withhold every success cookie
// and still clear the endpoint's refresh cookie when the final source is a 401.
func TestStrictSessionExpiryAtCommit(t *testing.T) {
	for _, status := range []int{200, 406} {
		ctx, state := sessionState(t)
		now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		state.owner.clock = browserTestClock(func() time.Time { return now })
		if err := state.operation(ctx, func(context.Context) (string, time.Time, error) {
			return "session=live", now.Add(time.Second), nil
		}); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequestWithContext(ctx, "POST", "/session", nil)
		cookies := strictCredentials{request: request, clearOnUnauthorized: "refresh=; Max-Age=0"}
		if err := cookies.stage(ctx, true); err != nil {
			t.Fatal(err)
		}
		if !cookies.pending() {
			t.Fatal("cookie-bearing success lost its representation exclusion")
		}
		now = now.Add(time.Minute)
		response := httptest.NewRecorder()
		response.Header().Add("Set-Cookie", "independent=keep")
		err := cookies.publish(response.Header(), status)
		if (err != nil) != (status == 200) || cookies.pending() {
			t.Fatalf("publication at %d retained or accepted expired credential", status)
		}
		if got := response.Header().Values("Set-Cookie"); len(got) != 1 || got[0] != "independent=keep" {
			t.Fatalf("status %d changed independently owned cookies", status)
		}
		if err != nil {
			if err := cookies.publish(response.Header(), 401); err != nil {
				t.Fatal(err)
			}
			if got := response.Header().Values("Set-Cookie"); len(got) != 2 || got[1] != "refresh=; Max-Age=0" {
				t.Fatal("replacement 401 lost the endpoint's independently owned clear")
			}
		}
	}
}

// A removal staged for an ended impersonation session accompanies any error
// status the strict response commits; a staged ordinary cookie accompanies none.
func TestStrictSessionRemovalAccompaniesAnyErrorStatus(t *testing.T) {
	for _, status := range []int{401, 403, 406, 500} {
		for _, clearing := range []bool{true, false} {
			ctx, state := sessionState(t)
			if err := state.operation(ctx, func(context.Context) (string, time.Time, error) {
				return "session=; Max-Age=0", time.Time{}, nil
			}); err != nil {
				t.Fatal(err)
			}
			if clearing {
				state.markRemoval()
			}
			if state.clearingStaged() != clearing {
				t.Fatal("staged removal not reported", clearing)
			}
			cookies := strictCredentials{request: httptest.NewRequestWithContext(ctx, "POST", "/stop", nil)}
			cookies.stageRemoval(ctx)
			response := httptest.NewRecorder()
			if err := cookies.publish(response.Header(), status); err != nil {
				t.Fatal(err)
			}
			if got := response.Header().Values("Set-Cookie"); (len(got) == 1) != clearing || len(got) > 1 {
				t.Fatal("error status carried the wrong session cookies", status, clearing, got)
			}
		}
	}
}
