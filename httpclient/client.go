package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/contextlink"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/httpcapture"
	sharedtransport "github.com/weiloon1234/Foundry-Go/internal/httptransport"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/ownedstream"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/workscope"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/tracing"
)

// Client owns native connection pooling and bounded operation lifetimes. A
// supplied RoundTripper is borrowed and must honor request cancellation, close
// bodies and avoid implementing an additional retry/redirect policy.
type Client struct {
	config                       Config
	base                         *url.URL
	transport                    http.RoundTripper
	owned                        *http.Transport
	operations                   *workscope.Group
	requests, attempts, failures atomic.Uint64
	// capture is nil when the client is not captured: built by New, capture
	// disabled or unavailable, or excluded by a client-only rule.
	capture *httpcapture.ClientLane
}

// New validates and snapshots config and creates a client. A supplied transport is
// borrowed and cannot be combined with restricted destinations or custom TLS settings.
// A client built by New is never captured; Module clients inside an
// application are.
func New(config Config, transport http.RoundTripper) (*Client, error) {
	return newClient(config, transport, nil)
}

func newClient(config Config, transport http.RoundTripper, capture *httpcapture.ClientLane) (*Client, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if transport != nil && (nilvalue.Is(transport) || config.Destination.Mode == RestrictedDestinations || !config.TLS.IsZero()) {
		return nil, invalid()
	}
	tlsConfig, err := config.TLS.build()
	if err != nil {
		return nil, err
	}
	headers, err := copyHeaders(config.Headers, config.HeaderBytes, true)
	if err != nil {
		return nil, err
	}
	config.Headers = headers
	config.Destination = config.Destination.snapshot()
	config.Retry = config.Retry.snapshot()
	var base *url.URL
	if config.BaseURL != "" {
		base, err = baseURL(config.BaseURL)
		if err != nil {
			return nil, err
		}
	}
	operations, err := workscope.New(config.Concurrency, config.Timeout)
	if err != nil {
		return nil, err
	}
	c := &Client{config: config, base: base, transport: transport, operations: operations, capture: capture}
	if transport == nil {
		// Reading a response of this transport must run no code of an application:
		// attempt lets it read in the goroutine of its caller.
		c.owned = sharedtransport.New(sharedtransport.Config{ConnectTimeout: config.ConnectTimeout, RequestTimeout: config.AttemptTimeout, MaxIdleConnections: config.Concurrency, MaxIdlePerHost: config.Concurrency, MaxResponseHeaderBytes: int64(config.HeaderBytes)})
		if tlsConfig != nil {
			c.owned.TLSClientConfig = tlsConfig
		}
		if config.Destination.Mode == RestrictedDestinations {
			c.owned.Proxy = nil
			dialer := newDestinationDialer(config.Destination, config.ConnectTimeout)
			c.owned.DialContext = dialer.dial
		}
		c.transport = c.owned
	}
	return c, nil
}

// Name returns the configured name, or an empty name for a nil client.
func (c *Client) Name() Name {
	if c == nil {
		return ""
	}
	return c.config.Name
}

// RestrictsDestinations reports whether the client enforces a restricted
// destination policy on every connection. Callers that fetch untrusted URLs
// (for example attachment imports) require it.
func (c *Client) RestrictsDestinations() bool {
	return c != nil && c.config.Destination.Mode == RestrictedDestinations
}

// Close stops admission, cancels active operations and waits for them to return
// before closing owned idle connections. A canceled ctx ends only the waiting.
func (c *Client) Close(ctx context.Context) error {
	if c == nil || c.operations == nil {
		return invalid()
	}
	if err := c.operations.Close(ctx); err != nil {
		return err
	}
	if c.owned != nil {
		c.owned.CloseIdleConnections()
	}
	return nil
}

// Done returns the channel that closes when the client's operation group finishes
// shutting down.
func (c *Client) Done() <-chan struct{} {
	if c == nil {
		return (*workscope.Group)(nil).Done()
	}
	return c.operations.Done()
}

// Format writes a client label without exposing configuration.
func (*Client) Format(state fmt.State, _ rune) { _, _ = state.Write([]byte("outbound HTTP client")) }

// Snapshot contains only bounded operation counts; no request values are retained.
type Snapshot struct{ Requests, Attempts, Failures uint64 }

// Snapshot reads the client's atomic request, attempt and failure counters.
func (c *Client) Snapshot() Snapshot {
	if c == nil {
		return Snapshot{}
	}
	return Snapshot{Requests: c.requests.Load(), Attempts: c.attempts.Load(), Failures: c.failures.Load()}
}

// Do executes request and buffers the bounded response body. HTTP error statuses
// require a separate EnsureSuccess check.
func (c *Client) Do(ctx context.Context, request Request) (Response, error) {
	var result Response
	err := c.execute(ctx, request, c.responseLimit(), responseConsumer{callback.Invoke, func(op context.Context, info responseInfo, body *ownedstream.Body) error {
		data, err := io.ReadAll(body)
		if err != nil {
			return err
		}
		if err := op.Err(); err != nil {
			return err
		}
		result = Response{info: info, data: data}
		return nil
	}})
	if err != nil {
		return Response{}, err
	}
	return result, nil
}

// replayGuarded reports a non-safe request whose idempotency key would let
// net/http replay an empty NoBody request after a connection failure.
func replayGuarded(request Request) bool {
	switch request.method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	}
	return request.headers.Get("Idempotency-Key") != "" || request.headers.Get("X-Idempotency-Key") != ""
}

// Stream lends one response body to consume. It always closes the stream, and
// retains admission until consume and actual body closure finish. Retained readers
// reject use after return. Once consume starts, the request is never retried.
// Config.ResponseBytes bounds the body, as for Do.
func (c *Client) Stream(ctx context.Context, request Request, consume func(context.Context, *StreamResponse) error) error {
	if consume == nil {
		return invalid()
	}
	return c.execute(ctx, request, c.responseLimit(), responseConsumer{callback.Isolated, func(op context.Context, info responseInfo, body *ownedstream.Body) error {
		return consume(op, &StreamResponse{info: info, body: body})
	}})
}
func (c *Client) responseLimit() int64 {
	if c == nil {
		return 0
	}
	return c.config.ResponseBytes
}

// responseConsumer reads one response. contain is callback.Isolated, or
// callback.Invoke for a consumer that only reads the body, which contains a
// foreign source itself.
type responseConsumer struct {
	contain func(string, func() error) error
	consume func(context.Context, responseInfo, *ownedstream.Body) error
}

// execute runs one logical operation. limit bounds each response body; Do and
// Stream use Config.ResponseBytes, Download its own explicit limit.
func (c *Client) execute(ctx context.Context, request Request, limit int64, consumer responseConsumer) error {
	if c == nil || ctx == nil || c.operations == nil {
		return invalid()
	}
	if err := request.Validate(); err != nil {
		// Only a URL the destination policy refused is captured; Begin
		// ignores a nil URL.
		if request.client == c && errors.Is(err, DestinationDenied) {
			c.capture.Begin(ctx, request.facts()).NotSent(httpcapture.ResultDestinationDenied)
		}
		return failure(InvalidRequest, c.Name(), request.method, 0, 0, err)
	}
	if request.client != c {
		return invalid()
	}
	operation := c.capture.Begin(ctx, request.facts())
	lease, err := c.operations.Begin(ctx)
	if err != nil {
		if errorgraph.Is(err, fault.Overloaded) {
			operation.NotSent(httpcapture.ResultOverloaded)
			return failure(Overloaded, c.Name(), request.method, 0, 0, err)
		}
		return err
	}
	defer lease.Release()
	c.requests.Add(1)
	var operationErr error
	invokeErr := callback.Isolated("outbound HTTP operation", func() error {
		operationErr = observability.Observe(lease.Context(), observability.Operation{Kind: observability.OutboundHTTP, Name: observability.Name(c.Name())}, func(ctx context.Context) error { return c.runOperation(ctx, request, limit, consumer, operation) })
		return nil
	})
	if invokeErr != nil {
		c.failures.Add(1)
		return failure(CallbackFailed, c.Name(), request.method, 0, 0, invokeErr)
	}
	if operationErr != nil {
		c.failures.Add(1)
	}
	return operationErr
}

func (c *Client) runOperation(op context.Context, request Request, limit int64, consumer responseConsumer, operation *httpcapture.Operation) error {
	attempts := request.retry.attempts(request.method, request.body)
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := op.Err(); err != nil {
			return err
		}
		retry, wait, err := c.attempt(op, request, limit, attempt, attempt < attempts, consumer, operation.Attempt(attempt))
		if !retry {
			return canceled(op, err)
		}
		if wait < 0 {
			wait = request.retry.delay(attempt)
		}
		if err := waitRetry(op, wait); err != nil {
			return err
		}
	}
	return invalid()
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay == 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

// attempt performs one transport attempt. A retry returns wait < 0 for the
// policy backoff, or the server's Retry-After delay. A non-nil exchange
// records the attempt; capture never changes what is sent, read or retried.
func (c *Client) attempt(parent context.Context, request Request, limit int64, number int, canRetry bool, consumer responseConsumer, exchange *httpcapture.Attempt) (retry bool, wait time.Duration, err error) {
	deadline, cancel := context.WithTimeout(parent, c.config.AttemptTimeout)
	op, unlink := contextlink.Link(deadline, parent)
	defer cancel()
	defer unlink()
	var requestBody, responseBody *ownedstream.Body
	stage := stageRequestBody
	var denied, timedOut bool
	var info responseInfo
	defer func() {
		var cleanup error
		if requestBody != nil {
			cleanup = safeerror.Join("operation failed", cleanup, requestBody.Close(), requestBody.Err())
		}
		if responseBody != nil {
			cleanup = safeerror.Join("operation failed", cleanup, responseBody.Close(), responseBody.Err())
		}
		if cleanup != nil {
			retry = false
			err = failure(BodyFailed, c.Name(), request.method, number, 0, safeerror.Join("operation failed", err, cleanup))
		}
		if parent.Err() != nil {
			retry = false
			err = parent.Err()
		}
		if exchange != nil {
			exchange.Finish(retry, classify(stage, err, parent, op, denied, timedOut, requestBody, responseBody, info), requestBody.BytesRead(), responseBody.BytesRead())
		}
	}()
	// An empty body is sent as http.NoBody: net/http then neither probes the
	// body in a goroutine nor switches to chunked encoding (411 on strict
	// servers). A non-safe request carrying an idempotency key keeps an owned
	// empty reader, because net/http may replay NoBody requests with that
	// header after a connection failure, outside this client's retry policy.
	var body io.Reader = http.NoBody
	if !request.body.empty() || replayGuarded(request) {
		var source io.ReadCloser
		var openErr error
		// Only an application's opener returns a foreign reader.
		contain, own := callback.Isolated, ownedstream.New
		if request.body.open == nil {
			contain, own = callback.Invoke, ownedstream.NewNative
		}
		invokeErr := contain("HTTP request body open", func() error { source, openErr = request.body.reader(op); return nil })
		if !nilvalue.Is(source) {
			requestBody, err = own(op, source, c.config.RequestBytes, request.body.length, exchange.RequestTap())
			if err != nil {
				return false, 0, err
			}
		}
		if invokeErr != nil || openErr != nil || requestBody == nil {
			return false, 0, failure(BodyFailed, c.Name(), request.method, number, 0, safeerror.Join("operation failed", invokeErr, openErr))
		}
		body = requestBody
	}
	if err := op.Err(); err != nil {
		return false, 0, err
	}
	stage = stageTransport
	native, err := http.NewRequestWithContext(exchange.Trace(op), request.method, request.url.String(), body)
	if err != nil {
		return false, 0, failure(InvalidRequest, c.Name(), request.method, number, 0, err)
	}
	native.Header = request.headers.Clone()
	if c.config.PropagateTrace {
		native.Header.Del(tracing.ParentHeader)
		native.Header.Del(tracing.StateHeader)
		if trace := tracing.FromContext(op); !trace.IsZero() {
			native.Header.Set(tracing.ParentHeader, trace.TraceParent())
			if trace.TraceState() != "" {
				native.Header.Set(tracing.StateHeader, trace.TraceState())
			}
		}
		native.Header, err = copyHeaders(native.Header, c.config.HeaderBytes, true)
		if err != nil {
			return false, 0, failure(InvalidRequest, c.Name(), request.method, number, 0, err)
		}
	}
	native.ContentLength = request.body.length
	if requestBody == nil {
		native.ContentLength = 0
	}
	// No GetBody: net/http cannot replay a body behind this retry policy.
	native.GetBody = nil
	exchange.Sending(native)
	c.attempts.Add(1)
	var response *http.Response
	var transportErr error
	invokeErr := callback.Isolated("HTTP transport", func() error { response, transportErr = c.transport.RoundTrip(native); return nil })
	if response != nil && !nilvalue.Is(response.Body) {
		expected := response.ContentLength
		if request.method == http.MethodHead || response.StatusCode == http.StatusNoContent || response.StatusCode == http.StatusNotModified {
			expected = -1
		}
		// Acquire the returned body even if its metadata is malformed, so the
		// rejection path still owns and closes it.
		if expected < -1 {
			expected = -1
		}
		exchange.Received(response, expected)
		// A borrowed transport can return a body with code of the application.
		own := ownedstream.New
		if c.owned != nil {
			own = ownedstream.NewNative
		}
		responseBody, err = own(op, response.Body, limit, expected, exchange.ResponseTap())
		if err != nil {
			return false, 0, err
		}
	}
	if invokeErr != nil {
		return false, 0, failure(CallbackFailed, c.Name(), request.method, number, 0, invokeErr)
	}
	if parent.Err() != nil {
		return false, 0, parent.Err()
	}
	if transportErr != nil || op.Err() != nil {
		complete := callback.ErrorWalk(transportErr, func(current error) bool {
			denied = errorgraph.Matches(current, DestinationDenied)
			if exchange != nil && !timedOut {
				if failed, ok := errorgraph.AsShallow[net.Error](current); ok {
					timedOut = failed.Timeout()
				}
			}
			return !denied
		})
		return canRetry && complete && !denied, -1, failure(TransportFailed, c.Name(), request.method, number, 0, canceled(op, transportErr))
	}
	if response == nil || responseBody == nil || response.StatusCode < 100 || response.StatusCode > 599 {
		return false, 0, failure(TransportFailed, c.Name(), request.method, number, 0, invalid())
	}
	// A Download consumer never reads a non-2xx body, so a declared length above
	// the maximum refuses only a successful response; the status decides first.
	unread := request.successOnly && (response.StatusCode < 200 || response.StatusCode >= 300)
	if response.ContentLength < -1 || !unread && request.method != http.MethodHead && response.StatusCode != http.StatusNoContent && response.StatusCode != http.StatusNotModified && response.ContentLength > limit {
		stage = stageTooLarge
		return false, 0, failure(BodyFailed, c.Name(), request.method, number, response.StatusCode, invalid())
	}
	headers, err := copyHeaders(response.Header, c.config.HeaderBytes, false)
	if err != nil {
		return false, 0, failure(TransportFailed, c.Name(), request.method, number, response.StatusCode, err)
	}
	stage = stageResponse
	delay, delayed := retryAfter(headers, time.Now())
	if canRetry && request.retry.retryStatus(response.StatusCode) && (!delayed || delay <= request.retry.MaxBackoff) {
		// A bounded drain allows connection reuse for small rejection bodies.
		// Larger bodies are closed before retry; they are never buffered in full.
		_, drainErr := io.CopyN(io.Discard, responseBody, min(limit, 64<<10))
		if drainErr != nil && drainErr != io.EOF {
			return false, 0, failure(BodyFailed, c.Name(), request.method, number, response.StatusCode, drainErr)
		}
		if !delayed {
			delay = -1
		}
		return true, delay, nil
	}
	info = responseInfo{name: c.Name(), method: request.method, status: response.StatusCode, attempt: number, headers: headers, maximum: limit}
	stage = stageConsume
	var consumeErr error
	if err := consumer.contain("HTTP response consumer", func() error { consumeErr = consumer.consume(op, info, responseBody); return nil }); err != nil {
		return false, 0, failure(CallbackFailed, c.Name(), request.method, number, response.StatusCode, err)
	}
	if consumeErr != nil {
		return false, 0, canceled(op, failure(BodyFailed, c.Name(), request.method, number, response.StatusCode, consumeErr))
	}
	return false, 0, canceled(op, nil)
}
