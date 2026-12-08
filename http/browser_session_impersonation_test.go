package http_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth/session"
	sessionpg "github.com/weiloon1234/Foundry-Go/auth/session/postgres"
	"github.com/weiloon1234/Foundry-Go/database"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

type browserImpersonationBackend struct {
	*sessionpg.Backend
	alreadyEnded atomic.Bool
}

func (b *browserImpersonationBackend) ConsumeID(ctx context.Context, address session.Address, subject model.Identity, id model.ID[session.Record], hash session.Digest) (bool, error) {
	if b.alreadyEnded.Load() {
		return false, nil
	}
	return b.Backend.ConsumeID(ctx, address, subject, id, hash)
}

// An administrator impersonates an account through the browser cookie, cannot
// reach refused sensitive routes while impersonating, and stopping restores a
// fresh administrator cookie while every intermediate cookie stops working.
func TestBrowserImpersonationSwapsAndRestoresTheSessionCookie(t *testing.T) {
	var backend *browserImpersonationBackend
	s := browserPrepareWithBackend(t, func(raw *sessionpg.Backend) session.Backend {
		backend = &browserImpersonationBackend{Backend: raw}
		return backend
	})
	impersonation, err := session.NewImpersonation(s.sessions, s.sessions, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	proof := browserProof(t)
	login := foundryhttp.ConfigureEndpoint(browserEndpoint("/login", foundryhttp.POST, foundryhttp.Public), foundryhttp.Use(s.web.Middleware())).Handle(func(ctx context.Context, _ authInput) (foundryhttp.NoContent, error) {
		_, err := s.web.Login(ctx, proof, session.IssueOptions{})
		return foundryhttp.NoContent{}, err
	})
	guarded := func(path string) foundryhttp.AuthenticatedEndpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, authAccount, foundryhttp.NoContent] {
		binding := authBinding(t, s.web.Authentication(), s.web.Guard())
		return foundryhttp.Authenticated(browserEndpoint(path, foundryhttp.POST, foundryhttp.Guarded), binding, binding.AnyActor())
	}
	var seen int64
	start := guarded("/impersonate").Handle(func(ctx context.Context, _ authAccount, _ authInput) (foundryhttp.NoContent, error) {
		_, err := s.web.Impersonate(ctx, impersonation, authAccount{ID: 9}.reference(), 30*time.Minute)
		return foundryhttp.NoContent{}, err
	})
	stop := guarded("/stop").Handle(func(ctx context.Context, _ authAccount, _ authInput) (foundryhttp.NoContent, error) {
		_, err := s.web.StopImpersonating(ctx, impersonation)
		return foundryhttp.NoContent{}, err
	})
	whoami := guarded("/whoami").Handle(func(_ context.Context, account authAccount, _ authInput) (foundryhttp.NoContent, error) {
		seen = account.ID
		return foundryhttp.NoContent{}, nil
	})
	password := foundryhttp.ConfigureAuthenticated(guarded("/password"), foundryhttp.ActorMiddleware[authAccount](s.web.RefuseImpersonation())).Handle(func(context.Context, authAccount, authInput) (foundryhttp.NoContent, error) {
		return foundryhttp.NoContent{}, nil
	})
	router, err := foundryhttp.NewRouter(login, start, stop, whoami, password)
	if err != nil {
		t.Fatal(err)
	}
	admin := issuedCookie(t, browserServe(router, "POST", "/login", nil))
	impersonating := issuedCookie(t, browserServe(router, "POST", "/impersonate", admin))
	if w := browserServe(router, "POST", "/whoami", impersonating); w.Code != 204 || seen != 9 {
		t.Fatal("impersonation cookie does not act as the target", w.Code, seen)
	}
	if impersonating.MaxAge != 0 || !impersonating.Expires.IsZero() {
		t.Fatal("impersonation cookie was persisted beyond the browser session")
	}
	if w := browserServe(router, "POST", "/password", impersonating); w.Code != 403 {
		t.Fatal("sensitive route accepted an impersonation session", w.Code)
	}
	if w := browserServe(router, "POST", "/impersonate", impersonating); w.Code != 403 {
		t.Fatal("nested impersonation accepted", w.Code)
	}
	backend.alreadyEnded.Store(true)
	if w := browserServe(router, "POST", "/stop", impersonating); w.Code != 401 || w.Header().Get("Set-Cookie") != "" {
		t.Fatal("unconfirmed removal changed the browser cookie", w.Code)
	}
	backend.alreadyEnded.Store(false)
	restored := issuedCookie(t, browserServe(router, "POST", "/stop", impersonating))
	if w := browserServe(router, "POST", "/whoami", restored); w.Code != 204 || seen != 7 {
		t.Fatal("stopping did not restore the administrator", w.Code, seen)
	}
	if w := browserServe(router, "POST", "/password", restored); w.Code != 204 {
		t.Fatal("restored administrator was refused", w.Code)
	}
	for _, ended := range []string{"impersonating", "admin"} {
		cookie := impersonating
		if ended == "admin" {
			cookie = admin
		}
		if w := browserServe(router, "POST", "/whoami", cookie); w.Code != 401 {
			t.Fatal("ended cookie still authenticates:", ended, w.Code)
		}
	}
}

// resumeEndedBackend reports the actor session as already ended when the
// impersonation is stopped, the case StopImpersonating documents as clearing
// the cookie.
type resumeEndedBackend struct{ *sessionpg.Backend }

func (resumeEndedBackend) ResumeActor(context.Context, session.Address, session.Record, session.Digest, func(context.Context, *database.Tx) error) (value.Optional[session.Record], error) {
	return value.Optional[session.Record]{}, nil
}

// StopImpersonating documents that, when the actor's session ended meanwhile,
// the impersonation ends, the cookie is cleared and Unauthenticated is
// returned. A stop handler that returns that error directly must still
// answer with the clearing cookie.
func TestBrowserStopImpersonatingClearsTheCookieWhenTheActorSessionEnded(t *testing.T) {
	s := browserPrepareWithBackend(t, func(raw *sessionpg.Backend) session.Backend {
		return resumeEndedBackend{raw}
	})
	impersonation, err := session.NewImpersonation(s.sessions, s.sessions, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	proof := browserProof(t)
	login := foundryhttp.ConfigureEndpoint(browserEndpoint("/login", foundryhttp.POST, foundryhttp.Public), foundryhttp.Use(s.web.Middleware())).Handle(func(ctx context.Context, _ authInput) (foundryhttp.NoContent, error) {
		_, err := s.web.Login(ctx, proof, session.IssueOptions{})
		return foundryhttp.NoContent{}, err
	})
	guarded := func(path string) foundryhttp.AuthenticatedEndpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, authAccount, foundryhttp.NoContent] {
		binding := authBinding(t, s.web.Authentication(), s.web.Guard())
		return foundryhttp.Authenticated(browserEndpoint(path, foundryhttp.POST, foundryhttp.Guarded), binding, binding.AnyActor())
	}
	start := guarded("/impersonate").Handle(func(ctx context.Context, _ authAccount, _ authInput) (foundryhttp.NoContent, error) {
		_, err := s.web.Impersonate(ctx, impersonation, authAccount{ID: 9}.reference(), 30*time.Minute)
		return foundryhttp.NoContent{}, err
	})
	stop := guarded("/stop").Handle(func(ctx context.Context, _ authAccount, _ authInput) (foundryhttp.NoContent, error) {
		_, err := s.web.StopImpersonating(ctx, impersonation)
		return foundryhttp.NoContent{}, err
	})
	router, err := foundryhttp.NewRouter(login, start, stop)
	if err != nil {
		t.Fatal(err)
	}
	admin := issuedCookie(t, browserServe(router, "POST", "/login", nil))
	impersonating := issuedCookie(t, browserServe(router, "POST", "/impersonate", admin))
	w := browserServe(router, "POST", "/stop", impersonating)
	if w.Code != 401 {
		t.Fatal("an ended actor session did not answer unauthenticated", w.Code)
	}
	cleared := false
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == impersonating.Name && cookie.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("the 401 for an ended actor session did not clear the impersonation cookie")
	}
}

// Only the removal staged for an ended actor session accompanies an error: a
// session cookie staged by a handler that then fails is never published.
func TestBrowserStagedSessionCookieIsNotPublishedWithOrdinaryErrors(t *testing.T) {
	s := browserPrepare(t)
	proof := browserProof(t)
	for name, failure := range map[string]error{"internal": errors.New("handler failed"), "unauthenticated": foundryhttp.Unauthenticated.WithCause(nil)} {
		login := foundryhttp.ConfigureEndpoint(browserEndpoint("/login", foundryhttp.POST, foundryhttp.Public), foundryhttp.Use(s.web.Middleware())).Handle(func(ctx context.Context, _ authInput) (foundryhttp.NoContent, error) {
			if _, err := s.web.Login(ctx, proof, session.IssueOptions{}); err != nil {
				return foundryhttp.NoContent{}, err
			}
			return foundryhttp.NoContent{}, failure
		})
		router, err := foundryhttp.NewRouter(login)
		if err != nil {
			t.Fatal(err)
		}
		w := browserServe(router, "POST", "/login", nil)
		if w.Code < 400 || len(w.Header().Values("Set-Cookie")) != 0 {
			t.Fatal("an error response carried a staged session cookie:", name, w.Code, w.Header().Values("Set-Cookie"))
		}
	}
}

// The removal of an ended impersonation session is published with the response
// whatever the handler then answers; the same stop handler can return the error
// directly (401), wrap it into another status, or replace it with a different error.
func TestBrowserStopImpersonatingPublishesTheRemovalWithAnyErrorStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		answer func(error) error
		status int
	}{
		"returned directly":    {func(err error) error { return err }, 401},
		"wrapped as forbidden": {func(err error) error { return foundryhttp.Forbidden.WithCause(err) }, 403},
		"replaced by another":  {func(error) error { return errors.New("handler replaced the error") }, 500},
	} {
		t.Run(name, func(t *testing.T) {
			s := browserPrepareWithBackend(t, func(raw *sessionpg.Backend) session.Backend { return resumeEndedBackend{raw} })
			impersonation, err := session.NewImpersonation(s.sessions, s.sessions, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			proof := browserProof(t)
			login := foundryhttp.ConfigureEndpoint(browserEndpoint("/login", foundryhttp.POST, foundryhttp.Public), foundryhttp.Use(s.web.Middleware())).Handle(func(ctx context.Context, _ authInput) (foundryhttp.NoContent, error) {
				_, err := s.web.Login(ctx, proof, session.IssueOptions{})
				return foundryhttp.NoContent{}, err
			})
			guarded := func(path string) foundryhttp.AuthenticatedEndpoint[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody, authAccount, foundryhttp.NoContent] {
				binding := authBinding(t, s.web.Authentication(), s.web.Guard())
				return foundryhttp.Authenticated(browserEndpoint(path, foundryhttp.POST, foundryhttp.Guarded), binding, binding.AnyActor())
			}
			start := guarded("/impersonate").Handle(func(ctx context.Context, _ authAccount, _ authInput) (foundryhttp.NoContent, error) {
				_, err := s.web.Impersonate(ctx, impersonation, authAccount{ID: 9}.reference(), 30*time.Minute)
				return foundryhttp.NoContent{}, err
			})
			stop := guarded("/stop").Handle(func(ctx context.Context, _ authAccount, _ authInput) (foundryhttp.NoContent, error) {
				_, err := s.web.StopImpersonating(ctx, impersonation)
				return foundryhttp.NoContent{}, tc.answer(err)
			})
			router, err := foundryhttp.NewRouter(login, start, stop)
			if err != nil {
				t.Fatal(err)
			}
			admin := issuedCookie(t, browserServe(router, "POST", "/login", nil))
			impersonating := issuedCookie(t, browserServe(router, "POST", "/impersonate", admin))
			w := browserServe(router, "POST", "/stop", impersonating)
			if w.Code != tc.status {
				t.Fatal("unexpected status", w.Code)
			}
			removed := false
			for _, cookie := range w.Result().Cookies() {
				removed = removed || cookie.Name == impersonating.Name && cookie.MaxAge < 0
			}
			if !removed {
				t.Fatal("the removal of the ended impersonation cookie was not published", w.Header().Values("Set-Cookie"))
			}
		})
	}
}
