package http

import (
	"context"
	stdhttp "net/http"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/contextlink"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

type browserSessionKey struct{}
type browserSessionState struct {
	owner                              *browserSessionAdapter
	context                            context.Context
	cancel                             context.CancelFunc
	credential                         value.Optional[secret.String]
	method                             string
	mu                                 sync.Mutex
	work                               sync.WaitGroup
	typed, mutable, used, busy, sealed bool
	cookie                             string
	deadline                           time.Time
	clearing                           bool
}

func browserState(ctx context.Context) *browserSessionState {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(browserSessionKey{}).(*browserSessionState)
	return s
}
func (s *browserSessionState) close() {
	s.mu.Lock()
	s.sealed = true
	s.cookie = ""
	s.cancel()
	s.mu.Unlock()
	s.work.Wait()
	s.mu.Lock()
	s.credential = value.Optional[secret.String]{}
	s.mu.Unlock()
}
func bindBrowserResponse(ctx context.Context, mutable bool) error {
	s := browserState(ctx)
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.typed || s.sealed {
		return safeerror.NewFault(fault.Invalid, "browser session response is already bound")
	}
	s.typed = true
	s.mutable = mutable && !safeBrowserMethod(s.method)
	return nil
}
func (s *browserSessionState) operation(ctx context.Context, fn func(context.Context) (string, time.Time, error)) error {
	if ctx == nil {
		return safeerror.NewFault(fault.Invalid, "browser session operation requires a context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.sealed || !s.typed || !s.mutable || s.used {
		s.mu.Unlock()
		return safeerror.NewFault(fault.Conflict, "session mutation requires one uncommitted typed unsafe response")
	}
	s.used = true
	s.busy = true
	s.work.Add(1)
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.busy = false; s.mu.Unlock(); s.work.Done() }()
	op, cancel := contextlink.Link(ctx, s.context)
	defer cancel()
	var cookie string
	var deadline time.Time
	err := callback.Isolated("HTTP session mutation", func() error {
		if err := op.Err(); err != nil {
			return err
		}
		var err error
		cookie, deadline, err = fn(op)
		return err
	})
	if canceled := op.Err(); canceled != nil {
		return canceled
	}
	if err != nil {
		return safeerror.WrapFailure(fault.Internal, "HTTP session mutation failed", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return safeerror.NewFault(fault.Conflict, "browser session response is closed")
	}
	s.cookie = cookie
	s.deadline = deadline
	return nil
}

// takeCookie seals session mutation at endpoint completion. A strict response
// owns the returned value until representation negotiation chooses a final status.
type sessionCookieDelivery struct {
	owner    *browserSessionAdapter
	header   string
	deadline time.Time
	// clearing marks a cookie removal staged for an error outcome, which is the
	// only staged cookie that may accompany a 401.
	clearing bool
}

// stageClearingOnUnauthorized marks the staged cookie as the removal that
// accompanies an auth.Unauthenticated response; no other staged cookie is
// published with an error.
func (s *browserSessionState) stageClearingOnUnauthorized() {
	s.mu.Lock()
	s.clearing = s.cookie != ""
	s.mu.Unlock()
}

// clearingStaged reports a staged removal without allocating; nil-safe.
func (s *browserSessionState) clearingStaged() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clearing && s.cookie != ""
}

func (s *browserSessionState) takeCookie() (sessionCookieDelivery, error) {
	if s == nil {
		return sessionCookieDelivery{}, nil
	}
	s.mu.Lock()
	if s.sealed || s.busy {
		s.sealed = true
		s.cancel()
		s.mu.Unlock()
		return sessionCookieDelivery{}, safeerror.NewFault(fault.Conflict, "session mutation did not finish before response")
	}
	s.sealed = true
	cookie := sessionCookieDelivery{owner: s.owner, header: s.cookie, deadline: s.deadline, clearing: s.clearing}
	s.cookie = ""
	s.mu.Unlock()
	return cookie, nil
}

func (c sessionCookieDelivery) validate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.deadline.IsZero() {
		err := callback.Isolated("HTTP session expiry", func() error {
			now, err := c.owner.now()
			if err != nil {
				return err
			}
			if !now.Before(c.deadline) {
				return Unauthenticated.WithCause(nil)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Ordinary endpoints publish immediately after preparation.
func publishBrowserSession(ctx context.Context, w stdhttp.ResponseWriter, status int) error {
	cookie, err := browserState(ctx).takeCookie()
	if err != nil || cookie.header == "" {
		return err
	}
	if status == stdhttp.StatusUnauthorized && cookie.clearing {
		w.Header().Add("Set-Cookie", cookie.header)
		return nil
	}
	if status < 200 || status >= 400 {
		return nil
	}
	if err := cookie.validate(ctx); err != nil {
		return err
	}
	w.Header().Add("Set-Cookie", cookie.header)
	return nil
}
