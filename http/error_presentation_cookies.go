package http

import (
	"context"
	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// strictCredentials retains only additions owned by this endpoint. The 401
// clear becomes eligible after the refresh-cookie CSRF check. Guard failures
// precede that check and cannot clear the cookie.
type strictCredentials struct {
	request             *stdhttp.Request
	browser             sessionCookieDelivery
	refresh             *refreshCookieDelivery
	clearOnUnauthorized string
	clearOnSuccess      bool
}

func (c *strictCredentials) stage(ctx context.Context, clear bool) error {
	session, err := browserState(ctx).takeCookie()
	if err != nil {
		return err
	}
	c.browser, c.clearOnSuccess = session, clear
	return nil
}

// stageRemoval keeps a staged session-cookie removal for a 401; nothing else.
func (c *strictCredentials) stageRemoval(ctx context.Context) {
	if staged, err := browserState(ctx).takeCookie(); err == nil && staged.clearing {
		c.browser = staged
	}
}

func (c *strictCredentials) pending() bool {
	return c.browser.header != "" || c.refresh != nil || c.clearOnSuccess
}

// publish validates all success-only additions before exposing the first one.
// On failure only the independent endpoint-401 decision remains available.
func (c *strictCredentials) publish(header stdhttp.Header, status int) error {
	if status < 200 && status != stdhttp.StatusSwitchingProtocols {
		return nil
	}
	browser, refresh, clear := c.browser, c.refresh, c.clearOnSuccess
	c.browser, c.refresh, c.clearOnSuccess = sessionCookieDelivery{}, nil, false
	if status == stdhttp.StatusUnauthorized && c.clearOnUnauthorized != "" {
		header.Add("Set-Cookie", c.clearOnUnauthorized)
		c.clearOnUnauthorized = ""
	}
	if status == stdhttp.StatusUnauthorized && browser.clearing && browser.header != "" {
		header.Add("Set-Cookie", browser.header)
		return nil
	}
	if status < 200 || status >= 400 || browser.header == "" && refresh == nil && !clear {
		return nil
	}
	ctx := c.request.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	if browser.header != "" {
		if err := browser.validate(ctx); err != nil {
			return err
		}
	}
	var renewal string
	if refresh != nil {
		err := callback.Isolated("HTTP refresh cookie delivery", func() error {
			var err error
			renewal, err = refresh.header()
			return err
		})
		if err != nil {
			return InternalError.WithCause(safeerror.WrapFailure(fault.Internal, "refresh cookie could not be published", err))
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if browser.header != "" {
		header.Add("Set-Cookie", browser.header)
	}
	if renewal != "" {
		header.Add("Set-Cookie", renewal)
	}
	if clear {
		header.Add("Set-Cookie", c.clearOnUnauthorized)
	}
	return nil
}
