package http

import (
	"bufio"
	"io"
	"net"
	stdhttp "net/http"
)

// Buffering writers on strict operations already know their owner. Expose it
// on the first controller hop, even when many compression or ETag layers nest.
type strictResponseController struct {
	responseController
	strict *strictResponse
}

func (c strictResponseController) errorMessages() (*errorPresenter, *strictResponse) {
	return nil, c.strict
}

// A selected request has one terminal writer across kernel, middleware and router
// entry. Its observation records native bytes even when a finalizer rejects a
// prepared success. The prepared presentation itself is shared and immutable.
type strictResponse struct {
	*preparedErrorPresentation
	*observedResponse
	outcome                      *idempotencyRetryError
	credentials                  strictCredentials
	failure, attempted, replaced bool
}

// Keep a broken transport out of the precommit failure path. In particular a
// writer may panic before it returns a Header or after partially sending a status.
func abortWriterPanic() {
	if recover() != nil {
		panic(stdhttp.ErrAbortHandler)
	}
}

func (w *strictResponse) errorMessages() (*errorPresenter, *strictResponse) { return nil, w }

func (w *strictResponse) responsePresentation() *strictResponse { return w }

// Header returns the response headers and aborts if the transport cannot supply them.
func (w *strictResponse) Header() stdhttp.Header {
	defer abortWriterPanic()
	h := w.observedResponse.Header()
	if h == nil {
		panic(stdhttp.ErrAbortHandler)
	}
	return h
}

func (w *strictResponse) beginFailure() {
	if w.attempted || w.hijacked || w.failure {
		panic(stdhttp.ErrAbortHandler)
	}
	w.failure = true
}

func (w *strictResponse) reject(dst stdhttp.ResponseWriter, r *stdhttp.Request, code ErrorCode) {
	w.beginFailure()
	w.preparedErrorPresentation.reject(dst, r, code)
}

// WriteHeader pins the cache policy and publishes eligible credentials at final commitment.
func (w *strictResponse) WriteHeader(status int) {
	defer abortWriterPanic()
	if w.attempted || w.hijacked {
		return
	}
	if w.noStore {
		w.Header().Set("Cache-Control", w.cache)
	}
	if status >= 200 || status == stdhttp.StatusSwitchingProtocols {
		if err := w.credentials.publish(w.Header(), status); err != nil {
			writeRoutingError(w, w.credentials.request, authenticationError(err))
			w.replaced = true
			return
		}
		w.attempted = true
	}
	w.observedResponse.WriteHeader(status)
}

// Write records the bytes accepted by the transport and reports a short write.
func (w *strictResponse) Write(body []byte) (int, error) {
	defer abortWriterPanic()
	if !w.attempted && !w.hijacked {
		w.WriteHeader(stdhttp.StatusOK)
	}
	if w.replaced {
		return len(body), nil
	}
	n, err := w.observedResponse.Write(body)
	if n != len(body) && err == nil {
		err = io.ErrShortWrite
		w.err = err
	}
	return n, err
}

// ReadFrom commits before copying from the source through the observed transport.
func (w *strictResponse) ReadFrom(src io.Reader) (int64, error) {
	defer abortWriterPanic()
	if !w.attempted && !w.hijacked {
		w.WriteHeader(stdhttp.StatusOK)
	}
	if w.replaced {
		return 0, stdhttp.ErrAbortHandler
	}
	return w.observedResponse.ReadFrom(src)
}

// FlushError commits and flushes when the underlying transport supports flushing.
func (w *strictResponse) FlushError() error {
	defer abortWriterPanic()
	if !responseFlushSupported(w.native) {
		return stdhttp.ErrNotSupported
	}
	if !w.attempted && !w.hijacked {
		w.WriteHeader(stdhttp.StatusOK)
	}
	return w.observedResponse.FlushError()
}

func (w *strictResponse) hijackResponse() (net.Conn, *bufio.ReadWriter, error) {
	defer abortWriterPanic()
	return w.observedResponse.hijackResponse()
}

// Unwrap exposes the supported response-controller operations.
func (w *strictResponse) Unwrap() stdhttp.ResponseWriter { return responseController{w} }
