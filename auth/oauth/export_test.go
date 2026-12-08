package oauth

import "time"

// SetKeyFetchTimeout shortens the JWKS fetch deadline of one client for tests.
func SetKeyFetchTimeout(c *Client, d time.Duration) { c.keys.fetchTimeout = d }
