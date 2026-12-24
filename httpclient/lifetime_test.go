package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	"github.com/weiloon1234/Foundry-Go/internal/goroutinetest"
)

func await(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("operation did not reach expected phase")
	}
}
func awaitResult(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("operation did not return")
		return nil
	}
}

func TestCloseRetainsUncooperativeTransportOwnership(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-release
		return &http.Response{StatusCode: 204, Body: http.NoBody, ContentLength: 0}, nil
	})
	config := testConfig()
	config.Concurrency = 1
	c := newClient(t, config, transport)
	result := make(chan error, 1)
	go func() { _, err := c.Do(context.Background(), c.Get("held")); result <- err }()
	await(t, entered)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := c.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	select {
	case <-c.Done():
		t.Fatal("claimed drain before transport exit")
	default:
	}
	if _, err := c.Do(t.Context(), c.Get("next")); !errors.Is(err, fault.Closed) {
		t.Fatal("shutdown admitted work", err)
	}
	once.Do(func() { close(release) })
	if err := awaitResult(t, result); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	await(t, c.Done())
}

type heldCloseBody struct {
	io.Reader
	entered, release chan struct{}
	once             sync.Once
}

func (b *heldCloseBody) Close() error {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return nil
}
func TestResponseCloseCompletesBeforeAdmissionIsReleased(t *testing.T) {
	closed, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	body := &heldCloseBody{Reader: strings.NewReader("ok"), entered: closed, release: release}
	config := testConfig()
	config.Concurrency = 1
	c := newClient(t, config, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: body, ContentLength: 2}, nil
	}))
	result := make(chan error, 1)
	go func() { _, err := c.Do(context.Background(), c.Get("close")); result <- err }()
	await(t, closed)
	// Capacity is still owned: a further operation queues, then overloads.
	busy, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.Do(busy, c.Get("next")); !errors.Is(err, fault.Overloaded) {
		t.Fatal("capacity released before actual close", err)
	}
	select {
	case err := <-result:
		t.Fatal("caller abandoned close", err)
	default:
	}
	once.Do(func() { close(release) })
	if err := awaitResult(t, result); err != nil {
		t.Fatal(err)
	}
}

type interruptedUpload struct {
	started, closed, finished chan struct{}
	once                      sync.Once
}

func (b *interruptedUpload) Read([]byte) (int, error) {
	close(b.started)
	<-b.closed
	close(b.finished)
	return 0, io.EOF
}
func (b *interruptedUpload) Close() error { b.once.Do(func() { close(b.closed) }); return nil }

type waitUploadResponse struct{ finished <-chan struct{} }

func (b waitUploadResponse) Read([]byte) (int, error) { return 0, io.EOF }
func (b waitUploadResponse) Close() error             { <-b.finished; return nil }
func TestEarlyResponseCleanupInterruptsOutstandingUploadBeforeWaitingResponse(t *testing.T) {
	upload := &interruptedUpload{started: make(chan struct{}), closed: make(chan struct{}), finished: make(chan struct{})}
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		go func() { _, _ = r.Body.Read(make([]byte, 1)) }()
		<-upload.started
		return &http.Response{StatusCode: 204, ContentLength: 0, Body: waitUploadResponse{upload.finished}}, nil
	})
	c := newClient(t, testConfig(), transport)
	result := make(chan error, 1)
	go func() {
		_, err := c.Do(context.Background(), c.Post("early").WithBody(httpclient.StreamBody(-1, func(context.Context) (io.ReadCloser, error) { return upload, nil })))
		result <- err
	}()
	if err := awaitResult(t, result); err != nil {
		t.Fatal(err)
	}
	await(t, upload.finished)
}

// pipedUpload is an upload whose pending read ends with an error, not EOF, when
// the client closes it, like a pipe or socket source.
type pipedUpload struct {
	*io.PipeReader
	started, finished chan struct{}
}

func (u pipedUpload) Read(p []byte) (int, error) {
	close(u.started)
	defer close(u.finished)
	return u.PipeReader.Read(p)
}

func TestEarlyResponseIsReturnedWhenCleanupInterruptsAPipedUpload(t *testing.T) {
	for _, length := range []int64{-1, 10} {
		reader, _ := io.Pipe()
		upload := pipedUpload{PipeReader: reader, started: make(chan struct{}), finished: make(chan struct{})}
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			go func() { _, _ = r.Body.Read(make([]byte, 1)) }()
			<-upload.started
			return &http.Response{StatusCode: 204, ContentLength: 0, Body: waitUploadResponse{upload.finished}}, nil
		})
		c := newClient(t, testConfig(), transport)
		result := make(chan error, 1)
		go func() {
			response, err := c.Do(context.Background(), c.Post("early").WithBody(httpclient.StreamBody(length, func(context.Context) (io.ReadCloser, error) { return upload, nil })))
			if err == nil && response.Status() != 204 {
				err = errors.New("received status was lost")
			}
			result <- err
		}()
		if err := awaitResult(t, result); err != nil {
			t.Fatal("closing the upload failed the call", length, err)
		}
		await(t, upload.finished)
	}
}

func TestStreamContextRetainsDeadlineAndRejectsSelfShutdown(t *testing.T) {
	config := testConfig()
	config.AttemptTimeout = time.Second
	var calls atomic.Int32
	c := newClient(t, config, roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), ContentLength: 2}, nil
	}))
	if err := c.Stream(t.Context(), c.Get("self"), func(ctx context.Context, r *httpclient.StreamResponse) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > time.Second {
			t.Error("attempt deadline lost")
		}
		if err := c.Close(ctx); !errors.Is(err, fault.Cycle) {
			t.Error("self shutdown did not fail before mutation", err)
		}
		_, err := io.ReadAll(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(t.Context(), c.Get("still-open")); err != nil || calls.Load() != 2 {
		t.Fatal("self close partially shut down client", err)
	}
}

func TestCallbackFailureAndSwallowedReadFailureCannotReportSuccess(t *testing.T) {
	for _, exit := range []bool{false, true} {
		t.Run(map[bool]string{false: "panic", true: "Goexit"}[exit], func(t *testing.T) {
			var closed atomic.Int32
			c := newClient(t, testConfig(), roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: &countBody{Reader: strings.NewReader("ok"), closed: &closed}, ContentLength: 2}, nil
			}))
			err := c.Stream(t.Context(), c.Get("failure"), func(context.Context, *httpclient.StreamResponse) error {
				if exit {
					runtime.Goexit()
				}
				panic("private callback data")
			})
			if err == nil || !errors.Is(err, fault.Panicked) || closed.Load() != 1 || strings.Contains(err.Error(), "private") {
				t.Fatal(err, closed.Load())
			}
		})
	}
	config := testConfig()
	config.ResponseBytes = 1
	c := newClient(t, config, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("too long")), ContentLength: -1}, nil
	}))
	if err := c.Stream(t.Context(), c.Get("ignored"), func(_ context.Context, r *httpclient.StreamResponse) error { _, _ = io.ReadAll(r); return nil }); err == nil {
		t.Fatal("callback swallowed body bound failure")
	}
}

func TestFailedBodyFactoriesAndTransportResultsStillCloseAcquiredReaders(t *testing.T) {
	var opened, closed, transported atomic.Int32
	c := newClient(t, testConfig(), roundTripFunc(func(*http.Request) (*http.Response, error) {
		transported.Add(1)
		return nil, errors.New("transport must not run")
	}))
	body := httpclient.StreamBody(-1, func(context.Context) (io.ReadCloser, error) {
		opened.Add(1)
		return &countBody{Reader: strings.NewReader("partial"), closed: &closed}, errors.New("private open error")
	})
	if _, err := c.Do(t.Context(), c.Get("open").WithBody(body)); err == nil || opened.Load() != 1 || closed.Load() != 1 || transported.Load() != 0 {
		t.Fatal("failed factory leaked its acquired reader", err)
	}
	closed.Store(0)
	c = newClient(t, testConfig(), roundTripFunc(func(*http.Request) (*http.Response, error) {
		if transported.Load() != closed.Load() {
			t.Error("retry began before prior body closed")
		}
		transported.Add(1)
		return &http.Response{StatusCode: 200, Body: &countBody{Reader: strings.NewReader("partial"), closed: &closed}, ContentLength: 7}, errors.New("private transport error")
	}))
	if _, err := c.Do(t.Context(), c.Get("transport")); err == nil || transported.Load() != 3 || closed.Load() != 3 {
		t.Fatal("failed transport response leaked or skipped bounded retry", err, transported.Load(), closed.Load())
	}
}

type failingCloseBody struct{ io.Reader }

func (failingCloseBody) Close() error { return errors.New("private close error") }

func TestBodyCloseFailurePreventsRetryAndSuccessfulPublication(t *testing.T) {
	for _, status := range []int{200, 503} {
		var attempts atomic.Int32
		c := newClient(t, testConfig(), roundTripFunc(func(*http.Request) (*http.Response, error) {
			attempts.Add(1)
			return &http.Response{StatusCode: status, Body: failingCloseBody{strings.NewReader("body")}, ContentLength: 4}, nil
		}))
		response, err := c.Do(t.Context(), c.Get("close"))
		var classified *httpclient.Error
		if !errors.As(err, &classified) || classified.Kind() != httpclient.BodyFailed || attempts.Load() != 1 || response.Status() != 0 || strings.Contains(err.Error(), "private") {
			t.Fatal("failed close retried or published a response", err, attempts.Load())
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

type callbackBody struct{ read, close func() }

func (b callbackBody) Read([]byte) (int, error) { b.read(); return 0, io.EOF }
func (b callbackBody) Close() error             { b.close(); return nil }

// The client reads the responses of its own transport and sends its own request
// bodies without a goroutine for each step. Code of the application keeps one,
// because it could end the goroutine of the caller or of net/http.
func TestApplicationCodeNeverEndsAnotherGoroutine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	nothing := func() {}
	opened := func(body io.ReadCloser) httpclient.Body {
		return httpclient.StreamBody(-1, func(context.Context) (io.ReadCloser, error) { return body, nil })
	}
	responding := func(body io.ReadCloser) http.RoundTripper {
		return roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: body, ContentLength: -1}, nil
		})
	}
	for _, mode := range []string{"panic", "exit"} {
		fail := func() {
			if mode == "exit" {
				runtime.Goexit()
			}
			panic("private callback data")
		}
		for _, test := range []struct {
			name      string
			kind      httpclient.ErrorKind
			transport http.RoundTripper
			call      func(*httpclient.Client) error
		}{
			{"consumer", httpclient.CallbackFailed, nil, func(c *httpclient.Client) error {
				return c.Stream(t.Context(), c.Get("x"), func(context.Context, *httpclient.StreamResponse) error { fail(); return nil })
			}},
			{"download destination", httpclient.CallbackFailed, nil, func(c *httpclient.Client) error {
				_, err := c.Download(t.Context(), c.Get("x"), writerFunc(func([]byte) (int, error) { fail(); return 0, nil }), 1024)
				return err
			}},
			{"body opener", httpclient.BodyFailed, nil, func(c *httpclient.Client) error {
				_, err := c.Do(t.Context(), c.Post("x").WithBody(httpclient.StreamBody(-1, func(context.Context) (io.ReadCloser, error) { fail(); return nil, nil })))
				return err
			}},
			{"request body read", httpclient.BodyFailed, nil, func(c *httpclient.Client) error {
				_, err := c.Do(t.Context(), c.Post("x").WithBody(opened(callbackBody{fail, nothing})))
				return err
			}},
			{"request body close", httpclient.BodyFailed, nil, func(c *httpclient.Client) error {
				_, err := c.Do(t.Context(), c.Post("x").WithBody(opened(callbackBody{nothing, fail})))
				return err
			}},
			{"borrowed transport", httpclient.CallbackFailed, roundTripFunc(func(*http.Request) (*http.Response, error) { fail(); return nil, nil }), func(c *httpclient.Client) error {
				_, err := c.Do(t.Context(), c.Get("x"))
				return err
			}},
			{"borrowed response read", httpclient.BodyFailed, responding(callbackBody{fail, nothing}), func(c *httpclient.Client) error {
				_, err := c.Do(t.Context(), c.Get("x"))
				return err
			}},
			{"borrowed response close", httpclient.BodyFailed, responding(callbackBody{nothing, fail}), func(c *httpclient.Client) error {
				_, err := c.Do(t.Context(), c.Get("x"))
				return err
			}},
		} {
			t.Run(test.name+"/"+mode, func(t *testing.T) {
				config := testConfig()
				config.BaseURL = server.URL
				c := newClient(t, config, test.transport)
				result := make(chan error, 1)
				go func() { result <- test.call(c) }()
				err := awaitResult(t, result)
				var failure *httpclient.Error
				if !errors.As(err, &failure) || failure.Kind() != test.kind || failure.Attempt() != 1 || !errors.Is(err, fault.Panicked) || strings.Contains(err.Error(), "private") {
					t.Fatal(err)
				}
			})
		}
	}
}

// Every read of a response once had a goroutine of its own, thirty for each
// megabyte. The runtime may start a few goroutines meanwhile.
func TestResponseSizeAddsNoGoroutines(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size, _ := strconv.Atoi(r.URL.Query().Get("size"))
		_, _ = w.Write(make([]byte, size))
	}))
	defer server.Close()
	for name, transport := range map[string]http.RoundTripper{"own": nil, "borrowed": server.Client().Transport} {
		t.Run(name, func(t *testing.T) {
			config := testConfig()
			config.BaseURL = server.URL
			c := newClient(t, config, transport)
			read := func(size int) int {
				return goroutinetest.Started(func() {
					err := c.Stream(t.Context(), c.Get("x").QueryPair("size", strconv.Itoa(size)), func(_ context.Context, response *httpclient.StreamResponse) error {
						count, err := io.Copy(io.Discard, response)
						if err == nil && count != int64(size) {
							err = io.ErrUnexpectedEOF
						}
						return err
					})
					if err != nil {
						t.Fatal(err)
					}
				})
			}
			read(1) // Connects.
			if small, large := read(1), read(1<<20); large-small > 12 {
				t.Fatalf("%d goroutines for one MiB, %d for one byte", large, small)
			}
		})
	}
}
