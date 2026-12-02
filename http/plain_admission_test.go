package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	stdhttp "net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type proofHeader struct{ Token int }
type testAdmission = PlainAdmission[proofHeader, int]

func admissionRoute(a testAdmission, options ...EndpointOption) RouteRegistration {
	return admissionOn(DefineRoute(RouteSpec{ID: "workers.connect", Method: GET, Access: Public}, StaticPath("/workers/connect")), a, options...)
}
func admissionOn(route Route[NoPath], a testAdmission, options ...EndpointOption) RouteRegistration {
	d := streamEventPayloadJSON()
	return HandlePlainWebSocket(route, a, plain.DefaultLimits(), d, d, StreamEventPayload{"invalid"}, func(context.Context, int, plainTestSocket) error { return nil }, options...)
}
func proofAdmission(trip func(string), verify func(context.Context, proofHeader) (int, error)) testAdmission {
	return testAdmission{
		Headers:     DefineQuery(HeaderParam("X-Serial", IntegerQuery[int](), func(v *proofHeader) *int { trip("header"); return &v.Token })),
		HeaderRules: []validation.Rule[proofHeader]{validation.Rules(validation.DefineField("X-Serial", func(v proofHeader) int { trip("rule"); return v.Token }), validation.Min(1))},
		Admit:       func(ctx context.Context, v proofHeader) (int, error) { trip("admit"); return verify(ctx, v) },
	}
}
func TestPlainAdmissionRefusesInheritedErrorPolicy(t *testing.T) {
	admit := proofAdmission(func(string) {}, func(context.Context, proofHeader) (int, error) { return 0, nil })
	declared := Errors(DefineError("proof_expired", 409, "Proof expired."))
	register := func(parent Scope) RouteRegistration {
		scope := DefineScope("/workers", "workers").Within(parent)
		route := DefineRoute(RouteSpec{ID: "connect", Method: GET, Access: Public}, StaticPath("/connect"), Within(scope))
		return admissionOn(route, admit, declared)
	}
	parent := DefineScope("/api", "api")
	if _, err := NewRouter(register(parent)); err != nil {
		t.Fatal("ordinary WebSocket admission", err)
	}
	policy := serviceErrorPolicy(t, DefineError("temporarily_unavailable", 503, "Try again."))
	router, err := NewRouter(register(parent.WithErrorPolicy(policy)))
	if router != nil || !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "api.workers.connect") ||
		!strings.Contains(err.Error(), "scope without WithErrorPolicy") {
		t.Fatalf("strict WebSocket registration = %v, want scoped route ID and remedy", err)
	}
}

func TestPlainAdmissionRegistration(t *testing.T) {
	a := proofAdmission(func(string) {}, func(context.Context, proofHeader) (int, error) { return 0, nil })
	for _, change := range []func(*testAdmission){
		func(a *testAdmission) { a.Admit = nil },
		func(a *testAdmission) { a.Headers = Query[proofHeader]{} },
		func(a *testAdmission) {
			a.Headers = DefineQuery(HeaderParam("Authorization", IntegerQuery[int](), func(v *proofHeader) *int { return &v.Token }))
		},
		func(a *testAdmission) {
			a.Headers = DefineQuery(HeaderParam("X-Serial", IntegerQuery[int](), func(v *proofHeader) *int { return &v.Token }), QueryParam("serial", IntegerQuery[int](), func(v *proofHeader) *int { return &v.Token }))
		},
		func(a *testAdmission) { a.HeaderRules = []validation.Rule[proofHeader]{{}} },
	} {
		invalid := a
		change(&invalid)
		if _, err := NewRouter(admissionRoute(invalid)); !errors.Is(err, fault.Invalid) {
			t.Fatal("invalid admission accepted", err)
		}
	}
	for _, opt := range []EndpointOption{nil, Timeout(time.Second), Limits(DefaultEndpointLimits())} {
		if _, err := NewRouter(admissionRoute(a, opt)); !errors.Is(err, fault.Invalid) {
			t.Fatal("invalid option accepted", err)
		}
	}
}

func TestPlainAdmissionFirstResponse(t *testing.T) {
	conflict := DefineError("proof_conflict", 409, "Challenge conflict.")
	detailed := registryError()
	for _, tc := range []struct {
		name, lines, stage, mode string
		status                   int
		result                   error
	}{
		{"missing", "", "", "", 400, nil}, {"duplicate", "X-Serial: 1\r\nX-Serial: 1\r\n", "", "", 400, nil},
		{"oversized", "X-Serial: " + strings.Repeat("9", 8193) + "\r\n", "", "", 400, nil},
		{"malformed", "X-Serial: bad\r\n", "", "", 400, nil}, {"semantic", "X-Serial: 0\r\n", "", "", 422, nil},
		{"undeclared", "", "", "", 500, DefineError("other_error", 409, "Other.")},
		{"mismatched", "", "", "", 500, DefineError("proof_conflict", 410, "Gone.")},
		{"declared details", "", "", "", 409, detailed.New(RegistryErrorDetails{ExistingRegistryID: "current"})},
		{"header panic", "", "header", "panic", 500, nil}, {"header exit", "", "header", "exit", 500, nil},
		{"rule panic", "", "rule", "panic", 500, nil}, {"rule exit", "", "rule", "exit", 500, nil},
		{"verifier panic", "", "admit", "panic", 500, nil}, {"verifier exit", "", "admit", "exit", 500, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				a := proofAdmission(func(stage string) {
					if stage == tc.stage {
						if tc.mode == "exit" {
							runtime.Goexit()
						}
						panic("private marker")
					}
				}, func(context.Context, proofHeader) (int, error) { calls.Add(1); return 0, tc.result })
				router, err := NewRouter(admissionRoute(a, Errors(conflict, detailed)))
				if err != nil {
					t.Fatal(err)
				}
				rec := observationRecorder(t)
				pipe, _ := runPipeServer(t, observability.WithContext(t.Context(), rec), router)
				lines := tc.lines
				if lines == "" && tc.name != "missing" {
					lines = "X-Serial: 1\r\n"
				}
				res := openWire(t, pipe).request(t, "GET", "/workers/connect", upgradeHeaders+lines)
				defer res.Body.Close()
				body, err := io.ReadAll(res.Body)
				var envelope ErrorResponse
				if err != nil || json.Unmarshal(body, &envelope) != nil || res.StatusCode != tc.status || envelope.Status != tc.status || envelope.RequestID == "" || strings.Contains(string(body), "private marker") {
					t.Fatalf("unexpected admission response %d %s", res.StatusCode, body)
				}
				if res.Header.Get("Vary") != "X-Serial" || res.Header.Get("Cache-Control") != "no-store" {
					t.Fatal(res.Header)
				}
				if tc.status == 400 || tc.status == 422 {
					if calls.Load() != 0 || len(envelope.Issues) != 1 || !strings.HasPrefix(envelope.Issues[0].Path, "/headers") {
						t.Fatal("wrong header rejection", envelope)
					}
				}
				if tc.status == 409 && !strings.Contains(string(body), `"existing_registry_id":"current"`) {
					t.Fatal(string(body))
				}
				reason := "invalid"
				if tc.result != nil || tc.stage == "admit" {
					reason = "admission"
				}
				assertPlainSample(t, rec, "refusals_total", reason, 1)
				assertPlainSample(t, rec, "owners", "", 0)
			})
		})
	}
}

func TestPlainAdmissionOwnsRequestUntilVerifierReturns(t *testing.T) {
	for _, mode := range []string{"late success", "late denial", "late panic", "disconnect", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
				conflict := DefineError("proof_conflict", 409, "Challenge conflict.")
				a := proofAdmission(func(string) {}, func(ctx context.Context, _ proofHeader) (int, error) {
					close(entered)
					<-release
					switch mode {
					case "late denial":
						return 0, conflict
					case "late panic":
						panic("private")
					}
					return 7, nil
				})
				dependency := DefineMiddleware("workers.borrow", func(next stdhttp.Handler) (stdhttp.Handler, error) {
					return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) { defer close(returned); next.ServeHTTP(w, r) }), nil
				})
				r := DefineRoute(RouteSpec{ID: "workers.connect", Method: GET, Access: Public}, StaticPath("/workers/connect"), Timeout(time.Second), Use(dependency))
				router, err := NewRouter(admissionOn(r, a, Errors(conflict)))
				if err != nil {
					t.Fatal(err)
				}
				rec := observationRecorder(t)
				cfg := DefaultServerConfig()
				cfg.MaxConcurrentRequests = 1
				server, err := Prepare(router, cfg, slog.New(slog.DiscardHandler))
				if err != nil {
					t.Fatal(err)
				}
				pipe, stop := runPreparedPipeServer(t, observability.WithContext(t.Context(), rec), server)
				releaseVerifier := sync.OnceFunc(func() { close(release) })
				defer releaseVerifier()
				p := openWire(t, pipe)
				_, err = fmt.Fprintf(p.Conn, "GET /workers/connect HTTP/1.1\r\nHost: worker.test\r\n%sX-Serial: 1\r\n\r\n", upgradeHeaders)
				if err != nil {
					t.Fatal(err)
				}
				<-entered
				if mode == "disconnect" {
					p.Close()
				}
				time.Sleep(time.Second)
				if mode == "shutdown" {
					stop()
					synctest.Wait()
					time.Sleep(cfg.ShutdownTimeout + time.Second)
					synctest.Wait()
					select {
					case <-server.Done():
						t.Fatal("server released dependencies before Admit returned")
					default:
					}
				} else {
					res := openWire(t, pipe).request(t, "GET", "/other", "")
					res.Body.Close()
					if res.StatusCode != 503 {
						t.Fatal("verifier released HTTP capacity", res.Status)
					}
				}
				synctest.Wait()
				assertPlainSample(t, rec, "owners", "", 0)
				assertPlainSample(t, rec, "reserved_bytes", "", 0)
				select {
				case <-returned:
					t.Fatal("middleware released during verification")
				default:
				}
				releaseVerifier()
				if mode != "disconnect" && mode != "shutdown" {
					res, err := stdhttp.ReadResponse(p.Reader, nil)
					if err != nil {
						t.Fatal(err)
					}
					want := 503
					if mode == "late denial" {
						want = 409
					}
					if mode == "late panic" {
						want = 500
					}
					if res.StatusCode != want {
						t.Fatal(res.Status)
					}
					res.Body.Close()
				}
				<-returned
				if mode == "shutdown" {
					<-server.Done()
				}
			})
		})
	}
}

func TestPlainAdmissionDecisionPrecedesCapacity(t *testing.T) {
	for _, bound := range []string{"total", "per IP", "bytes", "maintenance", "drain"} {
		for _, denial := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deny=%t", bound, denial), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					l := plain.DefaultLimits()
					occupied := 1
					switch bound {
					case "total":
						l.MaxConnections, l.MaxConnectionsPerIP = 1, 1
					case "per IP":
						l.MaxConnectionsPerIP = 1
					case "bytes":
						l.MaxQueuedBytes = 2 * l.MaxMessageBytes
						l.MaxTotalQueuedBytes = l.MaxQueuedBytes
						occupied = 2
					default:
						occupied = 0
					}
					entered, release := make(chan struct{}), make(chan struct{})
					conflict := DefineError("challenge_used", 409, "Already used.")
					a := proofAdmission(func(string) {}, func(_ context.Context, h proofHeader) (int, error) {
						if h.Token == 1 {
							return 1, nil
						}
						close(entered)
						<-release
						if denial {
							return 0, conflict
						}
						return 2, nil
					})
					r := DefineRoute(RouteSpec{ID: "workers.connect", Method: GET, Access: Public}, StaticPath("/workers/connect"))
					d := streamEventPayloadJSON()
					reg := HandlePlainWebSocket(r, a, l, d, d, StreamEventPayload{"invalid"}, func(ctx context.Context, id int, _ plainTestSocket) error {
						if id != 1 {
							t.Error("late contender started a socket")
						}
						<-ctx.Done()
						return nil
					}, Errors(conflict))
					router, err := NewRouter(reg)
					if err != nil {
						t.Fatal(err)
					}
					gate := &maintenance.Gate{}
					rec := observationRecorder(t)
					pipe, stop := runPipeServer(t, maintenance.WithContext(observability.WithContext(t.Context(), rec), gate), router)
					p := openWire(t, pipe)
					_, err = fmt.Fprintf(p.Conn, "GET /workers/connect HTTP/1.1\r\nHost: worker.test\r\n%sX-Serial: 2\r\n\r\n", upgradeHeaders)
					if err != nil {
						t.Fatal(err)
					}
					<-entered
					for range occupied {
						q := openWire(t, pipe)
						if res := q.request(t, "GET", "/workers/connect", upgradeHeaders+"X-Serial: 1\r\n"); res.StatusCode != 101 {
							t.Fatal("could not fill capacity", res.Status)
						}
					}
					if bound == "maintenance" {
						if err := gate.Set(true); err != nil {
							t.Fatal(err)
						}
					}
					if bound == "drain" {
						stop()
						synctest.Wait()
					}
					assertPlainSample(t, rec, "owners", "", occupied)
					close(release)
					res, err := stdhttp.ReadResponse(p.Reader, nil)
					if err != nil {
						t.Fatal(err)
					}
					defer res.Body.Close()
					want := 503
					if denial {
						want = 409
					}
					if res.StatusCode != want || res.Header.Get("Sec-WebSocket-Accept") != "" {
						t.Fatal("wrong admission winner", res.Status)
					}
				})
			})
		}
	}
}

func TestPlainRegistrationJoinsAbnormalRejectionFrameEncode(t *testing.T) {
	const root = "github.com/weiloon1234/Foundry-Go/http.ErrorOmissionDetails"
	d := contract.DefineJSON[ErrorOmissionDetails](contract.Schema{Root: root, Types: []contract.Type{
		{ID: root, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "value", Type: "string"}}}, {ID: "string", Kind: contract.StringKind},
	}})
	r := DefineRoute(RouteSpec{ID: "workers.connect", Method: GET, Access: Public}, StaticPath("/workers/connect"))
	result := make(chan error, 1)
	go func() {
		defer close(result)
		reg := HandlePlainWebSocket(r, guestAdmission(), plain.DefaultLimits(), streamEventPayloadJSON(), d, ErrorOmissionDetails{Value: "exit"},
			func(context.Context, NoQuery, plain.Conn[StreamEventPayload, ErrorOmissionDetails]) error { return nil })
		_, err := NewRouter(reg)
		result <- err
	}()
	if err, ok := <-result; !ok || !errors.Is(err, fault.Invalid) {
		t.Fatal("invalid rejection-frame encoder escaped registration", err)
	}
}

func TestPlainAdmissionAfterEmptyMiddlewareCopy(t *testing.T) {
	readErr := errors.New("middleware input unavailable")
	for _, tc := range []struct {
		name    string
		readErr error
		copyErr error
	}{
		{"EOF", io.EOF, nil},
		{"read error", readErr, readErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mw := DefineMiddleware("workers.copy", func(next stdhttp.Handler) (stdhttp.Handler, error) {
				return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
					n, err := io.Copy(w, iotest.ErrReader(tc.readErr))
					if n != 0 || err != tc.copyErr {
						t.Errorf("copy returned (%d, %v)", n, err)
					}
					next.ServeHTTP(w, r)
				}), nil
			})
			r := DefineRoute(RouteSpec{ID: "workers.connect", Method: GET, Access: Public}, StaticPath("/workers/connect"), Use(mw))
			denied := DefineError("worker_denied", 403, "Worker denied.")
			var calls atomic.Int32
			a := proofAdmission(func(string) {}, func(context.Context, proofHeader) (int, error) {
				calls.Add(1)
				return 0, denied
			})
			router, err := NewRouter(admissionOn(r, a, Errors(denied)))
			if err != nil {
				t.Fatal(err)
			}
			pipe, _ := runPipeServer(t, t.Context(), router)
			res := openWire(t, pipe).request(t, "GET", "/workers/connect", upgradeHeaders+"X-Serial: 1\r\n")
			defer res.Body.Close()
			var envelope ErrorResponse
			if err := json.NewDecoder(res.Body).Decode(&envelope); err != nil || res.StatusCode != 403 || envelope.Code != "worker_denied" || calls.Load() != 1 {
				t.Fatalf("Admit calls=%d, response=%d, envelope=%+v, decode error=%v", calls.Load(), res.StatusCode, envelope, err)
			}
		})
	}
}

func TestCommittedResponsePrecedesInvalidRequest(t *testing.T) {
	for _, mode := range []string{"implicit", "empty string", "empty write", "flush", "hijack", "informational"} {
		t.Run(mode, func(t *testing.T) {
			mw := DefineMiddleware("workers.response", func(next stdhttp.Handler) (stdhttp.Handler, error) {
				return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
					switch mode {
					case "implicit":
						io.WriteString(w, "owned")
					case "empty string":
						io.WriteString(w, "")
					case "empty write":
						w.Write(nil)
					case "flush":
						_ = stdhttp.NewResponseController(w).Flush()
					case "hijack":
						c, rw, err := stdhttp.NewResponseController(w).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						defer c.Close()
						next.ServeHTTP(w, r)
						rw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nowned")
						rw.Flush()
						return
					default:
						w.WriteHeader(103)
					}
					next.ServeHTTP(w, r)
				}), nil
			})
			r := DefineRoute(RouteSpec{ID: "workers.connect", Method: GET, Access: Public}, StaticPath("/workers/connect"), Use(mw))
			a := proofAdmission(func(string) { t.Error("ineligible request entered admission") }, func(context.Context, proofHeader) (int, error) { return 0, nil })
			router, err := NewRouter(admissionOn(r, a))
			if err != nil {
				t.Fatal(err)
			}
			pipe, _ := runPipeServer(t, t.Context(), router)
			p := openWire(t, pipe)
			res := p.request(t, "GET", "/workers/%63onnect?", upgradeHeaders)
			if mode == "informational" {
				if res.StatusCode != 103 {
					t.Fatal(res.Status)
				}
				res, err = stdhttp.ReadResponse(p.Reader, nil)
				if err != nil || res.StatusCode != 400 {
					t.Fatal("informational status blocked final refusal", err)
				}
			} else {
				data, err := io.ReadAll(res.Body)
				want := "owned"
				if mode == "flush" || mode == "empty string" || mode == "empty write" {
					want = ""
				}
				if err != nil || res.StatusCode != 200 || string(data) != want {
					t.Fatal("middleware response replaced", res.Status, string(data), err)
				}
			}
			res.Body.Close()
		})
	}
}

func TestAdmissionObservationsExcludeCredentialValues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type headers struct{ Signature string }
		auth := DefineError("invalid_proof", 401, "Invalid proof.")
		a := PlainAdmission[headers, string]{
			Headers: DefineQuery(HeaderParam("X-Proof", StringQuery[string](), func(v *headers) *string { return &v.Signature })),
			Admit: func(_ context.Context, h headers) (string, error) {
				return "private-worker", auth.WithCause(errors.New(h.Signature))
			},
		}
		r := DefineRoute(RouteSpec{ID: "workers.connect", Method: GET, Access: Public}, StaticPath("/workers/connect"))
		d := streamEventPayloadJSON()
		router, err := NewRouter(HandlePlainWebSocket(r, a, plain.DefaultLimits(), d, d, StreamEventPayload{"invalid"}, func(context.Context, string, plainTestSocket) error { t.Error("denied socket started"); return nil }, Errors(auth)))
		if err != nil {
			t.Fatal(err)
		}
		rec := observationRecorder(t)
		cfg := DefaultServerConfig()
		cfg.AccessLog = true
		var logs strings.Builder
		pipe, _ := runConfiguredPipeServer(t, observability.WithContext(t.Context(), rec), router, cfg, slog.New(slog.NewTextHandler(&logs, nil)))
		res := openWire(t, pipe).request(t, "GET", "/workers/connect", upgradeHeaders+"X-Proof: private-signature\r\n")
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 401 || !strings.Contains(string(body), "invalid_proof") {
			t.Fatal(res.Status, err)
		}
		assertPlainSample(t, rec, "refusals_total", "admission", 1)
		snapshot := rec.Snapshot()
		for _, m := range snapshot.Metrics {
			if m.Operation.Kind == observability.Socket {
				t.Fatal("HTTP denial started a socket span")
			}
		}
		data, err := json.Marshal(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if logs.Len() == 0 || !strings.Contains(logs.String(), res.Header.Get("X-Request-ID")) {
			t.Fatal("missing correlated HTTP observation")
		}
		visible := string(body) + logs.String() + string(data) + fmt.Sprint(rec.CollectSamples())
		for _, marker := range []string{"private-signature", "private-worker"} {
			if strings.Contains(visible, marker) {
				t.Fatalf("admission exposed %s", marker)
			}
		}
	})
}
