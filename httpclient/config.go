// Package httpclient provides named, bounded outbound HTTP clients over reusable
// net/http transports. Clients own operation lifetimes; custom transports are borrowed.
package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	rand "math/rand/v2"

	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// Name identifies a configured outbound HTTP client.
type Name string

// MaxBodyBytes (64 MiB) is the highest Config.RequestBytes and Config.ResponseBytes, and the largest
// length Bytes, StreamBody and ReplayableBody accept.
const MaxBodyBytes int64 = 64 << 20

// Config declares one named client's transport, resource bounds and request defaults.
type Config struct {
	// Destination optionally enforces direct, address-checked outbound networking.
	Destination DestinationPolicy
	// Name identifies the client in errors, observations and captured calls. It is at most 128 bytes of a-z,
	// 0-9, '.', '_' and '-', starting with a letter or digit.
	Name Name
	// BaseURL is an http or https URL without user information, query or fragment. When set, requests take
	// relative paths that stay beneath it; when empty, every request needs an absolute URL.
	BaseURL string
	// Headers are sent with every request unless Request.Header replaces them. Host, Content-Length,
	// Transfer-Encoding, Connection, Proxy-Connection, Proxy-Authorization, Upgrade, Trailer and Te are refused.
	Headers http.Header `config:",json,secret"`
	// ConnectTimeout bounds connecting, and separately the TLS handshake, of the owned transport: above zero,
	// at most one hour (default 10s). A supplied transport does not use it.
	ConnectTimeout time.Duration
	// AttemptTimeout bounds one attempt, including reading the response and running the Stream callback or
	// Download: above zero, at most one hour (default 30s).
	AttemptTimeout time.Duration
	// Timeout bounds one admitted call with all its attempts and retry waits: above zero, at most one hour
	// (default 1m). When it passes, the call fails with context.DeadlineExceeded.
	Timeout time.Duration
	// Concurrency is how many calls may be in flight at once, 1 to 4096 (default 64). A further call queues
	// for up to the shorter of Timeout and 5s, then fails as Overloaded; a call made with the context of this
	// client's own Stream callback does not queue.
	Concurrency int
	// RequestBytes limits one request body, 1 to MaxBodyBytes (default 4 MiB). WithBody refuses a larger known
	// length; a stream of unknown length fails as BodyFailed when it passes the limit.
	RequestBytes int64
	// ResponseBytes limits the response body Do and Stream read, after transparent decompression, 1 to
	// MaxBodyBytes (default 4 MiB); a larger one fails as BodyFailed. Download takes its own maximum.
	ResponseBytes int64
	// HeaderBytes limits the name and value bytes of request headers and of response headers, 1 to 1 MiB
	// (default 64 KiB).
	HeaderBytes int
	// Retry is the policy every request starts with; Request.WithRetry replaces it for one request. The zero
	// value is refused: keep DefaultRetryPolicy or use NoRetries.
	Retry RetryPolicy
	// PropagateTrace opts this named destination into bounded W3C correlation.
	// When enabled, framework context replaces manual trace headers on the
	// owned request copy. Disabled clients do not add propagation headers.
	PropagateTrace bool
	// TLS customizes certificate verification and client certificates for the
	// owned transport. A supplied custom transport cannot combine with it.
	TLS TLSConfig
}

// DefaultConfig returns the named client's default timeouts, resource bounds and retry
// policy.
func DefaultConfig(name Name) Config {
	return Config{Name: name, ConnectTimeout: 10 * time.Second, AttemptTimeout: 30 * time.Second, Timeout: time.Minute, Concurrency: 64, RequestBytes: 4 << 20, ResponseBytes: 4 << 20, HeaderBytes: 64 << 10, Retry: DefaultRetryPolicy()}
}

// Validate checks the client's name, resource bounds, URL, headers, destination policy,
// TLS and retries.
func (c Config) Validate() error {
	if c.Name.Validate() != nil || c.ConnectTimeout <= 0 || c.ConnectTimeout > time.Hour || c.AttemptTimeout <= 0 || c.AttemptTimeout > time.Hour || c.Timeout <= 0 || c.Timeout > time.Hour || c.Concurrency < 1 || c.Concurrency > 4096 || c.RequestBytes < 1 || c.RequestBytes > MaxBodyBytes || c.ResponseBytes < 1 || c.ResponseBytes > MaxBodyBytes || c.HeaderBytes < 1 || c.HeaderBytes > 1<<20 {
		return invalid()
	}
	if c.BaseURL != "" {
		if _, err := baseURL(c.BaseURL); err != nil {
			return err
		}
	}
	if _, err := copyHeaders(c.Headers, c.HeaderBytes, true); err != nil {
		return err
	}
	if err := c.Destination.Validate(); err != nil {
		return err
	}
	if _, err := c.TLS.build(); err != nil {
		return err
	}
	return c.Retry.Validate()
}

// Format writes a configuration label without exposing settings.
func (Config) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte("HTTP client configuration"))
}

// MarshalJSON encodes a configuration label without exposing settings.
func (Config) MarshalJSON() ([]byte, error) { return []byte(`"HTTP client configuration"`), nil }

// RetryMode selects which operations are eligible for retry.
type RetryMode string

const (
	// SafeReads retries only GET, HEAD and OPTIONS requests whose body is replayable.
	SafeReads RetryMode = "safe_reads"
	// IdempotentOperation retries any method with a replayable body; choosing it asserts that the upstream
	// safely accepts the same request more than once.
	IdempotentOperation RetryMode = "idempotent_operation"
)

// RetryPolicy always counts total attempts, including the first. Mutation retries
// require an explicit IdempotentOperation policy and a replayable request body.
// Jitter draws each backoff uniformly from zero to its exponential cap ("full
// jitter") so synchronized clients spread out. Statuses replaces the default
// retryable statuses (408, 429, 500, 502, 503, 504) when nonempty. A
// Retry-After response header on a retryable status sets the wait; a value
// beyond MaxBackoff ends retrying and returns that response.
type RetryPolicy struct {
	// Mode says which requests may be repeated: SafeReads or IdempotentOperation. Empty is refused.
	Mode RetryMode
	// Attempts is the total number of attempts, the first included, 1 to 10; zero is refused.
	Attempts int
	// InitialBackoff is the wait before the second attempt, doubled for each later one. Zero retries without
	// waiting, unless the response sends Retry-After. It must not exceed MaxBackoff.
	InitialBackoff time.Duration
	// MaxBackoff caps the doubled wait, at most one minute. It is also the longest Retry-After that is
	// waited for.
	MaxBackoff time.Duration
	// Jitter waits a random time from zero to the backoff instead of the whole backoff; a Retry-After wait
	// is not changed.
	Jitter bool
	// Statuses replaces the default retryable statuses when nonempty: at most 32, each 400 to 599.
	Statuses []int `config:",json"`
}

// DefaultRetryPolicy allows up to three safe-read attempts with jittered exponential
// backoff.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{Mode: SafeReads, Attempts: 3, InitialBackoff: 100 * time.Millisecond, MaxBackoff: 2 * time.Second, Jitter: true}
}

// NoRetries returns a policy allowing one attempt.
func NoRetries() RetryPolicy { return RetryPolicy{Mode: SafeReads, Attempts: 1} }

// Validate checks the retry mode, attempt and backoff bounds, and retryable status
// codes.
func (p RetryPolicy) Validate() error {
	if p.Mode != SafeReads && p.Mode != IdempotentOperation || p.Attempts < 1 || p.Attempts > 10 || p.InitialBackoff < 0 || p.MaxBackoff < p.InitialBackoff || p.MaxBackoff > time.Minute || len(p.Statuses) > 32 {
		return invalid()
	}
	for _, status := range p.Statuses {
		if status < 400 || status > 599 {
			return invalid()
		}
	}
	return nil
}
func (p RetryPolicy) snapshot() RetryPolicy {
	p.Statuses = slices.Clone(p.Statuses)
	return p
}
func (p RetryPolicy) attempts(method string, body Body) int {
	if !body.replayable() || p.Mode == SafeReads && method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
		return 1
	}
	return p.Attempts
}

// backoff is the exponential cap after completed attempts.
func (p RetryPolicy) backoff(completed int) time.Duration {
	delay := p.InitialBackoff
	for i := 1; i < completed && delay < p.MaxBackoff; i++ {
		delay = min(delay*2, p.MaxBackoff)
	}
	return delay
}
func (p RetryPolicy) delay(completed int) time.Duration {
	delay := p.backoff(completed)
	if p.Jitter && delay > 0 {
		return time.Duration(rand.Int64N(int64(delay) + 1))
	}
	return delay
}
func (p RetryPolicy) retryStatus(status int) bool {
	if len(p.Statuses) > 0 {
		return slices.Contains(p.Statuses, status)
	}
	switch status {
	case 408, 429, 500, 502, 503, 504:
		return true
	}
	return false
}

// retryAfter parses a Retry-After header as delay-seconds or an HTTP date.
func retryAfter(headers http.Header, now time.Time) (time.Duration, bool) {
	text := strings.TrimSpace(headers.Get("Retry-After"))
	if text == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(text, 10, 64); err == nil {
		if seconds < 0 || seconds > int64(time.Hour/time.Second) {
			return time.Hour, true
		}
		return time.Duration(seconds) * time.Second, true
	}
	at, err := http.ParseTime(text)
	if err != nil {
		return 0, false
	}
	return max(0, at.Sub(now)), true
}

// TLSConfig customizes the owned transport's TLS. CertificateAuthorities
// (PEM) replaces the system roots unless AppendSystemRoots is set.
// Certificate and PrivateKey (PEM) present a client certificate and must be
// set together. ServerName overrides verification of the URL host name.
type TLSConfig struct {
	// CertificateAuthorities is PEM text of at most 1 MiB naming the roots that may sign the server
	// certificate. Empty keeps the system roots.
	CertificateAuthorities string
	// AppendSystemRoots trusts the system roots as well as CertificateAuthorities; it is refused when
	// CertificateAuthorities is empty.
	AppendSystemRoots bool
	// Certificate is the PEM client certificate, with any intermediates, presented to a server that asks.
	Certificate secret.String
	// PrivateKey is the PEM key of Certificate; a key without a certificate, or one that does not match it,
	// is refused.
	PrivateKey secret.String
	// ServerName is sent as SNI and checked against the server certificate instead of the URL host; at most
	// 253 bytes, empty uses the URL host.
	ServerName string
}

// IsZero reports whether no custom TLS settings are supplied.
func (t TLSConfig) IsZero() bool {
	return t.CertificateAuthorities == "" && !t.AppendSystemRoots && t.Certificate.IsZero() && t.PrivateKey.IsZero() && t.ServerName == ""
}

// build parses the PEM material. A zero configuration returns nil.
func (t TLSConfig) build() (*tls.Config, error) {
	if t.IsZero() {
		return nil, nil
	}
	if len(t.CertificateAuthorities) > 1<<20 || len(t.ServerName) > 253 || t.AppendSystemRoots && t.CertificateAuthorities == "" || t.Certificate.IsZero() != t.PrivateKey.IsZero() {
		return nil, invalid()
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: t.ServerName}
	if t.CertificateAuthorities != "" {
		pool := x509.NewCertPool()
		if t.AppendSystemRoots {
			system, err := x509.SystemCertPool()
			if err != nil {
				return nil, safeerror.WrapFault(fault.Invalid, "system certificate roots are unavailable", err)
			}
			pool = system
		}
		if !pool.AppendCertsFromPEM([]byte(t.CertificateAuthorities)) {
			return nil, invalid()
		}
		config.RootCAs = pool
	}
	if !t.Certificate.IsZero() {
		certificate, err := tls.X509KeyPair([]byte(t.Certificate.Reveal()), []byte(t.PrivateKey.Reveal()))
		if err != nil {
			return nil, safeerror.NewFault(fault.Invalid, "invalid outbound HTTP client certificate")
		}
		config.Certificates = []tls.Certificate{certificate}
	}
	return config, nil
}
