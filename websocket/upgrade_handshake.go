package websocket

import (
	"bufio"
	"maps"
	"net"
	stdhttp "net/http"
)

// clusterHandshake gates the 101 response on cluster admission. The transport's
// verifyClientRequest, called by Accept, owns the upgrade header checks and
// writes invalid request responses through this writer.
type clusterHandshake struct {
	stdhttp.ResponseWriter
	headers stdhttp.Header
	admit   func(stdhttp.ResponseWriter) bool
	refused bool
}

// Header returns the staged handshake headers when present.
func (w *clusterHandshake) Header() stdhttp.Header {
	if w.headers != nil {
		return w.headers
	}
	return w.ResponseWriter.Header()
}

// WriteHeader checks cluster admission before sending a 101 response.
func (w *clusterHandshake) WriteHeader(status int) {
	if w.refused {
		return
	}
	if status == stdhttp.StatusSwitchingProtocols && !w.admit(w.ResponseWriter) {
		w.refused = true
		return
	}
	if w.headers != nil {
		headers := w.ResponseWriter.Header()
		clear(headers)
		maps.Copy(headers, w.headers)
		w.headers = nil
	}
	w.ResponseWriter.WriteHeader(status)
}

// Write forwards body bytes unless cluster admission was refused.
func (w *clusterHandshake) Write(data []byte) (int, error) {
	if w.refused {
		return len(data), nil
	}
	return w.ResponseWriter.Write(data)
}

// WriteHeaderNow commits the response headers when supported and admission has not been refused.
func (w *clusterHandshake) WriteHeaderNow() {
	if writer, ok := w.ResponseWriter.(interface{ WriteHeaderNow() }); ok && !w.refused {
		writer.WriteHeaderNow()
	}
}

// Unwrap lets Accept discover hijack support after validating the headers.
// Wrap the real hijacker so an admission refusal keeps the connection as HTTP.
func (w *clusterHandshake) Unwrap() stdhttp.ResponseWriter {
	writer := w.ResponseWriter
	for {
		if hijacker, ok := writer.(stdhttp.Hijacker); ok {
			return clusterHijacker{clusterHandshake: w, hijacker: hijacker}
		}
		wrapper, ok := writer.(interface{ Unwrap() stdhttp.ResponseWriter })
		if !ok {
			return writer
		}
		writer = wrapper.Unwrap()
	}
}

type clusterHijacker struct {
	*clusterHandshake
	hijacker stdhttp.Hijacker
}

// Hijack hands over the connection unless cluster admission was refused.
func (w clusterHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.refused {
		return nil, nil, stdhttp.ErrNotSupported
	}
	return w.hijacker.Hijack()
}
