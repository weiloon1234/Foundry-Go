package http

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	stdhttp "net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type plainTestSocket = plain.Conn[StreamEventPayload, StreamEventPayload]

func socketRoute(limits plain.Limits, handle func(context.Context, plainTestSocket) error, options ...RouteOption) RouteRegistration {
	route := DefineRoute(RouteSpec{ID: "workers.connect", Access: Public, Method: GET}, StaticPath("/workers/connect"), options...)
	desc := streamEventPayloadJSON()
	return HandlePlainWebSocket(route, guestAdmission(), limits, desc, desc, StreamEventPayload{"invalid"}, func(ctx context.Context, _ NoQuery, c plainTestSocket) error { return handle(ctx, c) })
}
func runPipeServer(t *testing.T, ctx context.Context, handler stdhttp.Handler, options ...ServerOption) (*httplisten.Pipe, context.CancelFunc) {
	t.Helper()
	return runConfiguredPipeServer(t, ctx, handler, DefaultServerConfig(), slog.New(slog.DiscardHandler), options...)
}

func runConfiguredPipeServer(t *testing.T, ctx context.Context, handler stdhttp.Handler, cfg ServerConfig, logger *slog.Logger, options ...ServerOption) (*httplisten.Pipe, context.CancelFunc) {
	t.Helper()
	s, err := Prepare(handler, cfg, logger, options...)
	if err != nil {
		t.Fatal(err)
	}
	return runPreparedPipeServer(t, ctx, s)
}

func runPreparedPipeServer(t *testing.T, ctx context.Context, s *Server) (*httplisten.Pipe, context.CancelFunc) {
	t.Helper()
	pipe := httplisten.NewPipe()
	run, cancel := context.WithCancel(httplisten.WithListener(ctx, pipe))
	t.Cleanup(func() { cancel(); <-s.Done() })
	go func() { _ = s.Run(run) }()
	if _, err := s.Ready(run); err != nil {
		t.Fatal(err)
	}
	return pipe, cancel
}

type wirePeer struct {
	net.Conn
	*bufio.Reader
}

func openWire(t *testing.T, p *httplisten.Pipe) *wirePeer {
	t.Helper()
	c, err := p.DialContext(t.Context(), "tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &wirePeer{c, bufio.NewReader(c)}
}
func (p *wirePeer) request(t *testing.T, method, path, headers string) *stdhttp.Response {
	t.Helper()
	if _, err := fmt.Fprintf(p.Conn, "%s %s HTTP/1.1\r\nHost: worker.test\r\n%s\r\n", method, path, headers); err != nil {
		t.Fatal(err)
	}
	res, err := stdhttp.ReadResponse(p.Reader, &stdhttp.Request{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

const upgradeHeaders = "Connection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"

func (p *wirePeer) frame(t *testing.T, op byte, fin bool, data []byte) {
	t.Helper()
	if len(data) > 125 {
		t.Fatal("test frame exceeds short length")
	}
	if fin {
		op |= 0x80
	}
	buf := []byte{op, 0x80 | byte(len(data)), 0, 0, 0, 0}
	if _, err := p.Conn.Write(append(buf, data...)); err != nil {
		t.Fatal(err)
	}
}
func (p *wirePeer) next(t *testing.T) (byte, []byte) {
	t.Helper()
	var head [2]byte
	if _, err := io.ReadFull(p.Reader, head[:]); err != nil {
		t.Fatal(err)
	}
	if head[1] > 125 {
		t.Fatal("unexpected server frame length")
	}
	body := make([]byte, head[1])
	if _, err := io.ReadFull(p.Reader, body); err != nil {
		t.Fatal(err)
	}
	return head[0] & 0x0f, body
}
func (p *wirePeer) closed(t *testing.T, code uint16) {
	t.Helper()
	op, b := p.next(t)
	if op != 8 || len(b) < 2 || binary.BigEndian.Uint16(b) != code {
		t.Fatalf("close %d: opcode %d body %x", code, op, b)
	}
	_ = p.Conn.Close()
}

func TestPlainMessageAndControlBounds(t *testing.T) {
	for _, tc := range []string{"exact", "oversize", "assembly", "partial header", "old timer", "rate", "capacity", "ping echo", "pong timeout", "private pong timeout", "binary", "utf8"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := plain.DefaultLimits()
				l.MaxMessageBytes = 64
				l.AssemblyTimeout = 50 * time.Millisecond
				l.PingInterval = time.Second
				l.PongTimeout = 100 * time.Millisecond
				if tc == "private pong timeout" {
					l.PongTimeoutCode = 4009
				}
				if tc == "rate" {
					l.MessagesPerSecond = 1
				}
				if tc == "capacity" {
					l.InboundQueue = 1
				}
				entered := make(chan struct{})
				router, err := NewRouter(socketRoute(l, func(ctx context.Context, c plainTestSocket) error {

					close(entered)
					if tc == "capacity" || tc == "ping echo" || tc == "pong timeout" || tc == "private pong timeout" || tc == "partial header" {
						<-ctx.Done()
						return nil
					}
					for {
						v, err := c.Read()
						if err != nil {
							return err
						}
						if err = c.Send(ctx, v); err != nil {
							return err
						}
					}
				}))
				if err != nil {
					t.Fatal(err)
				}
				pipe, _ := runPipeServer(t, t.Context(), router)
				p := openWire(t, pipe)
				if res := p.request(t, "GET", "/workers/connect", upgradeHeaders); res.StatusCode != 101 {
					t.Fatal(res.Status)
				}
				<-entered
				data := []byte(`{"name":"` + strings.Repeat("x", 53) + `"}`)
				switch tc {
				case "exact", "oversize":
					if tc == "oversize" {
						data = append(data, ' ')
					}
					p.frame(t, 1, false, data[:31])
					p.frame(t, 0, true, data[31:])
					if tc == "oversize" {
						p.closed(t, 1009)
					} else {
						op, got := p.next(t)
						if op != 1 || string(got) != string(data) {
							t.Fatal("exact-cap fragmented message failed")
						}
					}
				case "assembly":
					_, err := p.Conn.Write([]byte{0x81, 0x81, 0, 0, 0, 0})
					if err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					time.Sleep(l.AssemblyTimeout)
					p.closed(t, 1008)
				case "partial header":
					_, err := p.Conn.Write([]byte{0x81})
					if err != nil {
						t.Fatal(err)
					}
					time.Sleep(2 * l.AssemblyTimeout)
					// Complete the header after the assembly interval. Only now
					// does the message acquire an assembly timer.
					_, err = p.Conn.Write([]byte{0x81, 0, 0, 0, 0})
					if err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					time.Sleep(l.AssemblyTimeout)
					p.closed(t, 1008)
				case "old timer":
					p.frame(t, 1, false, data[:2])
					time.Sleep(l.AssemblyTimeout / 2)
					p.frame(t, 0, true, data[2:])
					p.next(t)
					p.frame(t, 1, false, data[:2])
					time.Sleep(l.AssemblyTimeout / 2)
					p.frame(t, 0, true, data[2:])
					p.next(t)
				case "rate", "capacity":
					p.frame(t, 1, true, data)
					if tc == "rate" {
						p.next(t)
					}
					p.frame(t, 1, true, data)
					if tc == "rate" {
						p.closed(t, 1008)
					} else {
						p.closed(t, 1013)
					}
				case "ping echo":
					p.frame(t, 9, true, []byte("echo"))
					op, b := p.next(t)
					if op != 10 || string(b) != "echo" {
						t.Fatal("ping payload lost")
					}
				case "pong timeout", "private pong timeout":
					time.Sleep(l.PingInterval)
					op, b := p.next(t)
					if op != 9 {
						t.Fatal("missing ping")
					}
					p.frame(t, 10, true, append(b, 'x'))
					time.Sleep(l.PongTimeout)
					synctest.Wait()
					if tc == "private pong timeout" {
						p.closed(t, 4009)
					} else if _, err := p.Reader.ReadByte(); err == nil {
						t.Fatal("unmatched pong kept transport open")
					}
				case "binary":
					p.frame(t, 2, true, data)
					p.closed(t, 1003)
				case "utf8":
					p.frame(t, 1, true, []byte{0xff})
					p.closed(t, 1007)
				}
			})
		})
	}
}

type handshakeWriter struct {
	stdhttp.ResponseWriter
	header   func()
	fail     bool
	hijacked *atomic.Int32
}

func (w handshakeWriter) Header() stdhttp.Header { w.header(); return w.ResponseWriter.Header() }
func (w handshakeWriter) WriteHeader(code int) {
	header := w.ResponseWriter.Header()
	header["sec-websocket-protocol"] = []string{"injected"}
	header.Set("Sec-WebSocket-Extensions", "injected")
	w.ResponseWriter.WriteHeader(code)
	if w.fail {
		_ = stdhttp.NewResponseController(w.ResponseWriter).Flush()
	}
}
func (w handshakeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.hijacked.Add(1)
	if w.fail {
		return nil, nil, errors.New("hijack refused")
	}
	return stdhttp.NewResponseController(w.ResponseWriter).Hijack()
}

func TestPlainHandshakeDecisionAndReuse(t *testing.T) {
	for _, mode := range []string{"refuse", "accept", "postcommit failure"} {
		t.Run(mode, func(t *testing.T) {
			gate := &maintenance.Gate{}
			var hijacked atomic.Int32
			mw := DefineMiddleware("worker.headers", func(next stdhttp.Handler) (stdhttp.Handler, error) {
				return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
					trigger := sync.OnceFunc(func() {
						if mode == "refuse" {
							_ = gate.Set(true)
						}
					})
					next.ServeHTTP(handshakeWriter{w, trigger, mode == "postcommit failure", &hijacked}, r)
				}), nil
			})
			healthy := HandleRaw(DefineRoute(RouteSpec{ID: "ready", Method: GET, Access: Public}, StaticPath("/ready")), func(w stdhttp.ResponseWriter, _ *stdhttp.Request, _ NoPath) { w.WriteHeader(204) })
			cfg := DefaultSecurityHeadersConfig()
			cfg.Extra = []ResponseHeader{{"Sec-WebSocket-Protocol", "extra"}}
			router, err := NewRouter(healthy, socketRoute(plain.DefaultLimits(), func(ctx context.Context, _ plainTestSocket) error { <-ctx.Done(); return nil }, Use(SecurityHeaders(cfg), mw)))
			if err != nil {
				t.Fatal(err)
			}
			pipe, _ := runPipeServer(t, maintenance.WithContext(t.Context(), gate), router)
			p := openWire(t, pipe)
			var raw bytes.Buffer
			if mode == "refuse" {
				p.Reader = bufio.NewReader(io.TeeReader(p.Reader, &raw))
			}
			res := p.request(t, "GET", "/workers/connect", upgradeHeaders)
			if res.Header.Get("Sec-WebSocket-Protocol") != "" || res.Header.Get("Sec-WebSocket-Extensions") != "" {
				t.Fatal("negotiation metadata escaped", res.Header)
			}
			switch mode {
			case "refuse":
				body, err := io.ReadAll(res.Body)
				if err != nil {
					t.Fatal(err)
				}
				if res.StatusCode != 503 || res.Header.Get("Upgrade") != "" || res.Header.Get("Connection") != "" || res.Header.Get("Sec-WebSocket-Accept") != "" || hijacked.Load() != 0 {
					t.Fatal("refusal leaked handshake", res.Status)
				}
				id, date := res.Header.Get("X-Request-ID"), res.Header.Get("Date")
				if _, err := stdhttp.ParseTime(date); err != nil || id == "" {
					t.Fatal("missing response date or request ID")
				}
				wantBody := `{"status":503,"error_code":"unavailable","message":"Service unavailable","request_id":"` + id + `"}` + "\n"
				want := "HTTP/1.1 503 Service Unavailable\r\n" +
					"Cache-Control: no-store\r\nContent-Type: application/json\r\n" +
					"Referrer-Policy: strict-origin-when-cross-origin\r\nX-Content-Type-Options: nosniff\r\n" +
					"X-Frame-Options: DENY\r\nX-Request-Id: " + id + "\r\nX-Xss-Protection: 0\r\n" +
					"Date: " + date + "\r\nContent-Length: " + strconv.Itoa(len(wantBody)) + "\r\n\r\n" + wantBody
				if string(body) != wantBody || raw.String() != want {
					t.Fatalf("refusal bytes %q, want %q", raw.Bytes(), want)
				}
				_ = gate.Set(false)
				if p.request(t, "GET", "/ready", "").StatusCode != 204 {
					t.Fatal("refused transport was not reusable")
				}
			case "accept":
				if res.StatusCode != 101 || res.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
					t.Fatal("invalid committed upgrade", res.Status)
				}
			case "postcommit failure":
				if res.StatusCode != 101 {
					t.Fatal(res.Status)
				}
				if data, err := io.ReadAll(p.Reader); err != nil || len(data) != 0 || hijacked.Load() != 1 {
					t.Fatal("postcommit HTTP response appended", string(data), err)
				}
			}
		})
	}
}

// This writer delays the handoff on either side of 101. The request still owns
// its connection and capacity until the writer actually returns.
type pausedHandoff struct {
	stdhttp.ResponseWriter
	beforeCommit, beforeTransfer func()
}

func (w pausedHandoff) Header() stdhttp.Header {
	w.beforeCommit()
	return w.ResponseWriter.Header()
}

func (w pausedHandoff) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := stdhttp.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.beforeTransfer()
	}
	return conn, rw, err
}

func TestPlainPendingHandoff(t *testing.T) {
	for _, phase := range []string{"reserved", "hijacked"} {
		for _, event := range []string{"cancel", "drain"} {
			t.Run(phase+"/"+event, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					entered, release := make(chan struct{}), make(chan struct{})
					resume := sync.OnceFunc(func() { close(release) })
					defer resume()
					callCancel := make(chan context.CancelFunc, 1)
					wait := sync.OnceFunc(func() { close(entered); <-release })
					mw := DefineMiddleware("workers.handoff", func(next stdhttp.Handler) (stdhttp.Handler, error) {
						return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
							ctx, cancel := context.WithCancel(r.Context())
							defer cancel()
							callCancel <- cancel
							before, after := func() {}, func() {}
							if phase == "reserved" {
								before = wait
							} else {
								after = wait
							}
							next.ServeHTTP(pausedHandoff{w, before, after}, r.WithContext(ctx))
						}), nil
					})
					var calls atomic.Int32
					l := plain.DefaultLimits()
					router, err := NewRouter(socketRoute(l, func(context.Context, plainTestSocket) error { calls.Add(1); return nil }, Use(mw)))
					if err != nil {
						t.Fatal(err)
					}
					pipe, stop := runPipeServer(t, t.Context(), router)
					p := openWire(t, pipe)
					_, err = io.WriteString(p.Conn, "GET /workers/connect HTTP/1.1\r\nHost: worker.test\r\n"+upgradeHeaders+"\r\n")
					if err != nil {
						t.Fatal(err)
					}
					// Hijack flushes the committed 101 before returning the connection.
					if phase == "hijacked" {
						res, err := stdhttp.ReadResponse(p.Reader, nil)
						if err != nil || res.StatusCode != 101 {
							t.Fatal("expected committed upgrade", err)
						}
					}
					<-entered
					cancel := <-callCancel
					if event == "cancel" {
						cancel()
					} else {
						stop()
					}
					synctest.Wait()
					if event == "drain" && phase == "reserved" {
						resume()
						res, err := stdhttp.ReadResponse(p.Reader, nil)
						if err != nil || res.StatusCode != 503 || res.Header.Get("Sec-WebSocket-Accept") != "" {
							t.Fatal("drain lost precommit refusal", err)
						}
					} else {
						if event == "drain" {
							time.Sleep(l.CloseTimeout)
						}
						if _, err := p.Reader.ReadByte(); err == nil {
							t.Fatal("pending transport remained open")
						}
						resume()
					}
					synctest.Wait()
					if calls.Load() != 0 {
						t.Fatal("handler ran after handoff lost ownership")
					}
				})
			})
		}
	}
}

func TestPlainAcceptErrorPreservesHTTPResponse(t *testing.T) {
	buffered := DefineMiddleware("workers.timeout", func(next stdhttp.Handler) (stdhttp.Handler, error) {
		return stdhttp.TimeoutHandler(next, time.Minute, "timed out"), nil
	})
	accepted := DefineMiddleware("workers.accepted", func(next stdhttp.Handler) (stdhttp.Handler, error) {
		return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
			w.WriteHeader(stdhttp.StatusAccepted)
			next.ServeHTTP(w, r)
			io.WriteString(w, "accepted\n")
		}), nil
	})
	for _, tc := range []struct {
		name, version, headers string
		middleware             Middleware
		status                 int
		body                   string
	}{
		{"timeout writer", "HTTP/1.1", upgradeHeaders, buffered, 501, "Not Implemented\n"},
		{"already accepted", "HTTP/1.1", upgradeHeaders, accepted, 202, "accepted\n"},
		{"compression", "HTTP/1.0", "Accept-Encoding: gzip\r\n", Compression(DefaultCompressionConfig()), 426, "WebSocket protocol violation: handshake request must be at least HTTP/1.1: \"HTTP/1.0\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				a := proofAdmission(func(string) { calls.Add(1) }, func(context.Context, proofHeader) (int, error) { return 1, nil })
				route := DefineRoute(RouteSpec{ID: "workers.connect", Method: GET, Access: Public}, StaticPath("/workers/connect"), Use(tc.middleware))
				router, err := NewRouter(admissionOn(route, a))
				if err != nil {
					t.Fatal(err)
				}
				rec := observationRecorder(t)
				pipe, _ := runPipeServer(t, observability.WithContext(t.Context(), rec), router)
				p := openWire(t, pipe)
				if _, err := fmt.Fprintf(p.Conn, "GET /workers/connect %s\r\nHost: worker.test\r\nX-Serial: 1\r\n%s\r\n", tc.version, tc.headers); err != nil {
					t.Fatal(err)
				}
				res, err := stdhttp.ReadResponse(p.Reader, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				body, err := io.ReadAll(res.Body)
				if tc.name != "compression" {
					if calls.Load() != 0 || strings.Contains(res.Header.Get("Vary"), "X-Serial") {
						t.Fatal("ineligible writer entered admission")
					}
					assertPlainSample(t, rec, "owners", "", 0)
					assertPlainSample(t, rec, "reserved_bytes", "", 0)
				}
				if err != nil || res.StatusCode != tc.status || string(body) != tc.body {
					t.Fatalf("status %d, body %q, read error %v", res.StatusCode, body, err)
				}
			})
		})
	}
}

func TestPlainHijackAbnormalExitReleasesPhysicalPermit(t *testing.T) {
	for _, mode := range []string{"panic", "goexit"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				mw := DefineMiddleware("workers.interrupt", func(next stdhttp.Handler) (stdhttp.Handler, error) {
					return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
						next.ServeHTTP(pausedHandoff{w, func() {}, func() {
							if mode == "panic" {
								panic("interrupted hijack")
							}
							runtime.Goexit()
						}}, r)
					}), nil
				})
				var calls atomic.Int32
				router, err := NewRouter(socketRoute(plain.DefaultLimits(), func(context.Context, plainTestSocket) error { calls.Add(1); return nil }, Use(mw)))
				if err != nil {
					t.Fatal(err)
				}
				cfg := DefaultServerConfig()
				cfg.MaxConnections = 1
				pipe, _ := runConfiguredPipeServer(t, t.Context(), router, cfg, slog.New(slog.DiscardHandler))
				p := openWire(t, pipe)
				if res := p.request(t, "GET", "/workers/connect", upgradeHeaders); res.StatusCode != 101 {
					t.Fatal(res.Status)
				}
				p.Conn.SetReadDeadline(time.Now().Add(time.Second))
				if _, err := p.Reader.ReadByte(); !errors.Is(err, io.EOF) {
					t.Fatal("interrupted hijack left its physical connection open", err)
				}
				if calls.Load() != 0 || openWire(t, pipe).request(t, "GET", "/workers/connect?", "").StatusCode != 400 {
					t.Fatal("failed handoff did not release the single TCP permit")
				}
			})
		})
	}
}

type bufferedUpgradeWriter struct {
	stdhttp.ResponseWriter
	pending int
	replace bool
}

func (w *bufferedUpgradeWriter) WriteHeader(code int) {
	if w.pending == 0 {
		w.pending = code
	}
}

func (w *bufferedUpgradeWriter) publish() {
	if w.pending == 0 {
		return
	}
	code := w.pending
	w.pending = 0
	if w.replace {
		code = stdhttp.StatusAccepted
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *bufferedUpgradeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.publish()
	return stdhttp.NewResponseController(w.ResponseWriter).Hijack()
}

func TestPlainBufferedUpgradeAbortsHandoff(t *testing.T) {
	for _, status := range []int{stdhttp.StatusSwitchingProtocols, stdhttp.StatusAccepted} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				mw := DefineMiddleware("workers.buffer", func(next stdhttp.Handler) (stdhttp.Handler, error) {
					return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
						buffer := &bufferedUpgradeWriter{ResponseWriter: w, replace: status == stdhttp.StatusAccepted}
						next.ServeHTTP(buffer, r)
						if buffer.pending != 101 || buffer.Header().Get("Sec-WebSocket-Accept") == "" {
							t.Error("expected a buffered switching response with handshake headers")
						}
						buffer.publish()
					}), nil
				})
				var calls atomic.Int32
				router, err := NewRouter(socketRoute(plain.DefaultLimits(), func(context.Context, plainTestSocket) error { calls.Add(1); return nil }, Use(mw)))
				if err != nil {
					t.Fatal(err)
				}
				cfg := DefaultServerConfig()
				cfg.MaxConnections = 1
				pipe, _ := runConfiguredPipeServer(t, t.Context(), router, cfg, slog.New(slog.DiscardHandler))
				p := openWire(t, pipe)
				if _, err := io.WriteString(p.Conn, "GET /workers/connect HTTP/1.1\r\nHost: worker.test\r\n"+upgradeHeaders+"\r\n"); err != nil {
					t.Fatal(err)
				}
				if first, err := p.Reader.ReadByte(); !errors.Is(err, io.EOF) {
					t.Fatalf("expected EOF before any response bytes, got byte %q, error %v", first, err)
				}
				if res := openWire(t, pipe).request(t, "GET", "/missing", ""); res.StatusCode != 404 {
					t.Fatal("new connection failed after buffered handoff", res.Status)
				}
				if calls.Load() != 0 {
					t.Fatal("buffered handoff started the socket handler")
				}
			})
		})
	}
}

func guestAdmission() PlainAdmission[NoQuery, NoQuery] {
	return PlainAdmission[NoQuery, NoQuery]{Headers: EmptyQuery(), Admit: func(context.Context, NoQuery) (NoQuery, error) { return NoQuery{}, nil }}
}
