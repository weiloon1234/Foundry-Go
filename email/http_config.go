package email

import (
	"fmt"
	"net/http"
	"time"
)

// HTTPConfig configures API adapters. Empty Endpoint selects the provider's
// documented URL; overrides must use HTTPS or an explicit loopback HTTP URL.
// A supplied RoundTripper is borrowed and must not retry submissions itself.
type HTTPConfig struct {
	// Endpoint replaces the provider's base URL; empty selects it. Use https, or http on localhost or a
	// loopback address. User information, a query and a fragment are refused.
	Endpoint string
	// Timeout bounds one API request. It must be positive and at most 10 minutes; zero is refused.
	Timeout time.Duration
	// Transport performs the requests; nil builds one the driver owns. With a transport that is not an
	// *http.Transport, every network failure is Ambiguous.
	Transport http.RoundTripper
}

// DefaultHTTPConfig returns HTTP settings with the default mailer timeout.
func DefaultHTTPConfig() HTTPConfig { return HTTPConfig{Timeout: DefaultConfig().Timeout} }

// Format writes a fixed label without exposing HTTP configuration.
func (HTTPConfig) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("email HTTP configuration")) }
