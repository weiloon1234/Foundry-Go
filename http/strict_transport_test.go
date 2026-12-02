package http

import (
	"context"
	"errors"
	"io"
	stdhttp "net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

func TestStrictRepresentationDecisions(t *testing.T) {
	group := admissionScope(t)
	base := func(id RouteID, method Method, options ...EndpointOption) Endpoint[NoPath, NoQuery, NoBody, ServiceResult] {
		route := DefineRoute(RouteSpec{ID: id, Method: method, Access: Public}, StaticPath("/"+string(id)))
		return DefineEndpoint(route, EmptyQuery(), EmptyBody(), JSONResponse(200, serviceDescriptor[ServiceResult](t)), append(options, Within(group))...)
	}
	success := func(context.Context, downloadRequest) (ServiceResult, error) { return ServiceResult{Ready: true}, nil }
	ready := EndpointHeaders(base("read", GET), func(context.Context, ServiceResult) ([]ResponseHeader, error) {
		return []ResponseHeader{{Name: "Cache-Control", Value: "public"}, {Name: "Location", Value: "/success"}}, nil
	})
	router, err := NewRouter(ready.Handle(success), base("submit", POST).Handle(success),
		base("limited", GET).Handle(func(context.Context, downloadRequest) (ServiceResult, error) { return ServiceResult{}, RateLimited }),
		base("small", POST, BodyLimit(1)).Handle(success))
	if err != nil {
		t.Fatal(err)
	}
	for _, wrappers := range [][]Middleware{
		{ETags(DefaultETagConfig()), Compression(DefaultCompressionConfig())},
		{Compression(DefaultCompressionConfig()), ETags(DefaultETagConfig())},
	} {
		handler, err := ApplyMiddleware(router, wrappers...)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			method, path, input, encoding string
			status                        int
			body                          string
		}{
			{"GET", "read", "", "gzip", 200, `{"ready":true}`},
			{"HEAD", "read", "", "gzip", 200, ""},
			{"POST", "submit", "", "identity", 200, `{"ready":true}`},
			{"GET", "read", "", "identity;q=0", 406, `{"code":"bad_request"}`},
			{"HEAD", "read", "", "identity;q=0", 406, ""},
			{"POST", "submit", "unexpected", "identity;q=0", 400, `{"code":"bad_request"}`},
			{"POST", "small", "ab", "identity;q=0", 413, `{"code":"bad_request"}`},
			{"GET", "limited", "", "identity;q=0", 429, strictUnavailableBody},
		} {
			req := httptest.NewRequest(tc.method, "/strict/"+tc.path, strings.NewReader(tc.input))
			req.Header.Set("If-None-Match", "*")
			req.Header.Set("Accept-Encoding", tc.encoding)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			h := w.Result().Header
			if w.Code != tc.status || w.Body.String() != tc.body || h.Get("Cache-Control") != "no-store" || h.Get("Content-Encoding") != "" ||
				tc.status >= 400 && (h.Get("Location") != "" || h.Get("Content-Type") != "application/json") || tc.status == 413 && h.Get("Connection") != "close" {
				t.Errorf("%s %s %s under %s: %d %q %v", tc.method, tc.path, tc.encoding, wrappers[0].ID(), w.Code, w.Body.String(), h)
			}
		}
	}
}

func TestStrictTypedFailureProducers(t *testing.T) {
	group := sourceScope(t)
	file := ConfigureEndpoint(downloadEndpoint(), Within(group))
	var closes atomic.Int32
	patch := ValidateBody(ConfigureEndpoint(patchEndpoint(), Within(group)), endpointNameRules())
	signed := Signed(ConfigureEndpoint(DefineEndpoint(textRoute("/search/{text}"), EmptyQuery(), EmptyBody(), EmptyResponse(204)), Within(group)),
		urlTestSigner(t, testkit.NewClock(urlTestTime)))
	router, err := NewRouter(file.Handle(func(context.Context, downloadRequest) (Download, error) {
		return downloadText("abcdefghij", &closes), nil
	}),
		patch.Handle(func(context.Context, endpointRequest) (EndpointReply, error) { return EndpointReply{}, nil }),
		signed.Handle(func(context.Context, Input[textPath, NoQuery, NoBody]) (NoContent, error) { return NoContent{}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := ApplyMiddleware(router, PublicURLs(PublicURLConfig{AllowedOrigins: []Origin{urlTestOrigin}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, body, header, value string
		status                            int
		source                            ErrorCode
	}{
		{"GET", "/file", "", "Range", "bytes=42-", 416, RangeNotSatisfiable},
		{"GET", "/file", "", "If-Match", `"different"`, 412, PreconditionFailed},
		{"GET", "/search/a%2Fb", "", "", "", 403, Forbidden},
		{"PATCH", "/items/" + endpointUserID, `{"name":"x"}`, "Content-Type", "application/json", 422, ValidationFailed},
		{"PATCH", "/items/" + endpointUserID, "bad", "Content-Type", "text/plain", 415, UnsupportedMediaType},
		{"PATCH", "/items/" + endpointUserID, "{", "Content-Type", "application/json", 400, BadRequest},
		{"PATCH", "/items/invalid", "{}", "Content-Type", "application/json", 400, BadRequest},
	} {
		req := httptest.NewRequest(tc.method, string(urlTestOrigin)+"/strict"+tc.path, strings.NewReader(tc.body))
		if tc.header != "" {
			req.Header.Set(tc.header, tc.value)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.status || w.Body.String() != `{"code":"`+string(tc.source)+`"}` || w.Header().Get("Content-Type") != "application/json" ||
			tc.status == 416 && w.Header().Get("Content-Range") != "bytes */10" {
			t.Errorf("%s %s: %d %s %v", tc.method, tc.path, w.Code, w.Body, w.Header())
		}
	}
}

type brokenStrictHeader struct{ calls int }

func (w *brokenStrictHeader) Header() stdhttp.Header  { w.calls++; panic("unusable") }
func (*brokenStrictHeader) Write([]byte) (int, error) { panic("unexpected write") }
func (*brokenStrictHeader) WriteHeader(int)           { panic("unexpected status") }

func expectStrictAbort(t *testing.T, run func()) {
	t.Helper()
	defer func() {
		if p := recover(); p != stdhttp.ErrAbortHandler {
			t.Fatalf("wanted transport abort, got %v", p)
		}
	}()
	run()
}

func TestStrictNativeFailuresAndTransitions(t *testing.T) {
	group := admissionScope(t)
	router, err := NewRouter(policyProbe("probe", group))
	if err != nil {
		t.Fatal(err)
	}
	request := func() *stdhttp.Request { return httptest.NewRequest("GET", "/strict/probe", nil) }
	dst := &brokenStrictHeader{}
	expectStrictAbort(t, func() { router.ServeHTTP(dst, request()) })
	if dst.calls != 1 {
		t.Fatal(dst.calls)
	}
	for _, first := range []int{0, 103, 101, 200} {
		target := &endpointShortWriter{header: make(stdhttp.Header)}
		r := request()
		w := router.presentationWriter(target, r)
		if first != 0 {
			w.WriteHeader(first)
		}
		if first == 101 || first == 200 {
			expectStrictAbort(t, func() { writeRoutingError(w, r, Conflict) })
			if !slices.Equal(target.statuses, []int{first}) || target.writes != 0 {
				t.Fatal(target)
			}
		} else {
			expectStrictAbort(t, func() { writeRoutingError(w, r, Conflict) })
			if target.statuses[len(target.statuses)-1] != 409 || target.writes != 1 || !errors.Is(writerPresentation(w).err, io.ErrShortWrite) {
				t.Fatal(target)
			}
		}
	}
	r := request()
	w := router.presentationWriter(httptest.NewRecorder(), r)
	if err := stdhttp.NewResponseController(w).Flush(); err != nil {
		t.Fatal(err)
	}
	expectStrictAbort(t, func() { writeRoutingError(w, r, Conflict) })
	native := &etagControlTransport{header: make(stdhttp.Header)}
	r = request()
	w = router.presentationWriter(native, r)
	if _, _, err := stdhttp.NewResponseController(w).Hijack(); err != nil {
		t.Fatal(err)
	}
	expectStrictAbort(t, func() { writeRoutingError(w, r, Conflict) })
	if native.hijacks != 1 || native.status != 0 || native.body.Len() != 0 {
		t.Fatal(native)
	}
}

func TestStrictCallbackAndReaderExits(t *testing.T) {
	group := admissionScope(t)
	patch := ConfigureEndpoint(patchEndpoint(), Within(group))
	for _, mode := range []string{"handler abort", "handler Goexit", "reader panic", "reader Goexit"} {
		router, err := NewRouter(patch.Handle(func(context.Context, endpointRequest) (EndpointReply, error) {
			if mode == "handler abort" {
				panic(stdhttp.ErrAbortHandler)
			}
			if mode == "handler Goexit" {
				runtime.Goexit()
			}
			t.Error("reader reached handler")
			return EndpointReply{}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("PATCH", "/strict/items/"+endpointUserID, strings.NewReader(`{"name":"valid"}`))
		req.Header.Set("Content-Type", "application/json")
		if strings.HasPrefix(mode, "reader") {
			req.Body = &endpointReader{read: func([]byte) (int, error) {
				if mode == "reader Goexit" {
					runtime.Goexit()
				}
				panic("private")
			}}
		}
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { defer close(done); router.ServeHTTP(w, req) }()
		<-done
		if mode == "reader Goexit" {
			if w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" {
				t.Fatal(w)
			}
		} else if w.Code != 500 || w.Body.String() != strictUnavailableBody {
			t.Fatalf("%s: %d %s", mode, w.Code, w.Body)
		}
	}
}

func TestStrictEncoderCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scope := DefineScope("", "").WithErrorPolicy(serviceErrorPolicy(t, DefineError("temporarily_unavailable", 429, "Try later.")))
		route := DefineRoute(RouteSpec{ID: "resource", Method: GET, Access: Public}, StaticPath("/"))
		ep := DefineEndpoint(route, EmptyQuery(), EmptyBody(), JSONResponse(200, serviceDescriptor[ServiceResult](t)), Within(scope))
		router, err := NewRouter(ep.Handle(func(context.Context, downloadRequest) (ServiceResult, error) { return ServiceResult{Ready: true}, nil }))
		if err != nil {
			t.Fatal(err)
		}
		cfg := DefaultCompressionConfig()
		cfg.MaxConcurrent = 1
		h, err := ApplyMiddleware(router, Compression(cfg))
		if err != nil {
			t.Fatal(err)
		}
		request := func() *stdhttp.Request {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("Accept-Encoding", "gzip,identity;q=0")
			return req
		}
		held := &heldHeaderWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: make(chan struct{})}
		done := make(chan struct{})
		go func() { defer close(done); h.ServeHTTP(held, request()) }()
		<-held.entered
		w := httptest.NewRecorder()
		h.ServeHTTP(w, request())
		close(held.release)
		<-done
		if w.Code != 503 || w.Body.String() != strictUnavailableBody || w.Header().Get("Retry-After") != "1" || w.Header().Get("Content-Encoding") != "" {
			t.Fatal(w.Code, w.Header(), w.Body)
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, request())
		if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" {
			t.Fatal(w.Code, w.Header())
		}
	})
}

func TestStrictMiddlewareBeforeConstruction(t *testing.T) {
	group := admissionScope(t)
	calls := 0
	opaque := DefineMiddleware(CompressionMiddlewareID, func(next stdhttp.Handler) (stdhttp.Handler, error) { calls++; return next, nil }).PreservesIdempotentResponses()
	badHeader := DefaultSecurityHeadersConfig()
	badHeader.Extra = []ResponseHeader{{Name: "Allow", Value: "GET"}}
	for _, mw := range []Middleware{opaque, SecurityHeaders(badHeader)} {
		for _, reg := range []RouteRegistration{
			policyProbe("probe", group, Use(mw)),
			policyProbe("probe", group.WithMiddleware(mw)),
		} {
			_, err := NewRouter(reg)
			if err == nil || !strings.Contains(err.Error(), "strict.probe") || !strings.Contains(err.Error(), string(mw.ID())) {
				t.Fatal(err)
			}
		}
		router, err := NewRouter(policyProbe("probe", group))
		if err != nil {
			t.Fatal(err)
		}
		good, err := ApplyMiddleware(router, SecurityHeaders(DefaultSecurityHeadersConfig()))
		if err != nil {
			t.Fatal(err)
		}
		for _, inner := range []stdhttp.Handler{router, good} {
			_, err := ApplyMiddleware(inner, mw)
			if err == nil || !strings.Contains(err.Error(), "strict.probe") || !strings.Contains(err.Error(), string(mw.ID())) {
				t.Fatal(err)
			}
		}
	}
	raw := ConfigureRoute(DefineRoute(RouteSpec{ID: "raw", Method: GET, Access: Public}, StaticPath("/raw")), Within(group))
	_, err := NewRouter(HandleRaw(raw, func(stdhttp.ResponseWriter, *stdhttp.Request, NoPath) {}))
	if err == nil || calls != 0 {
		t.Fatal("strict assembly admitted raw or constructed opaque middleware", err, calls)
	}
	_, err = NewRouter(policyProbe("legacy", DefineScope("", ""), Use(opaque)), policyProbe("probe", group))
	if err != nil || calls != 1 {
		t.Fatal("ordinary scope", err, calls)
	}
}

func TestStrictShortWriteObservation(t *testing.T) {
	route := DefineRoute(RouteSpec{ID: "short", Method: GET, Access: Public}, StaticPath("/wh/short"))
	scope := DefineScope("", "").WithErrorPolicy(serviceErrorPolicy(t, DefineError("temporarily_unavailable", 503, "Try later.")))
	ep := DefineEndpoint(route, EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(scope))
	router, err := NewRouter(ep.Handle(func(context.Context, downloadRequest) (NoContent, error) { return NoContent{}, Conflict }))
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan observability.ErrorReport, 1)
	recorder, err := observability.New(observability.DefaultConfig(), func(_ context.Context, report observability.ErrorReport) error { reports <- report; return nil })
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- recorder.Run(t.Context()) }()
	if err := recorder.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := recorder.Close(context.Background()); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	captures := captureTestRecorder(t)
	var event RequestEvent
	handler := captureTestHandler(t, router, DefaultServerConfig(), captures, RequestObserverFunc(func(_ context.Context, e RequestEvent) { event = e }))
	r := httptest.NewRequestWithContext(observability.WithContext(t.Context(), recorder), "GET", "/wh/short", nil)
	expectStrictAbort(t, func() { handler.ServeHTTP(&endpointShortWriter{header: make(stdhttp.Header)}, r) })
	want := `{"code":"bad_request"}`
	c := captureTestTake(t, captures).Completion
	if !c.WriteFailed || string(c.ResponseHead) != want[:len(want)-1] || c.ResponseBytes != int64(len(want)-1) ||
		event.Bytes != c.ResponseBytes || event.Result.Outcome != observability.Failed || event.Result.Status != 409 {
		t.Fatalf("capture %+v, completion %+v", c, event)
	}
	if err := recorder.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case report := <-reports:
		if !slices.ContainsFunc(report.Diagnostic.Faults, func(n fault.Note) bool { return n.Message == "HTTP error response could not be written" }) {
			t.Fatal("write diagnostic", report.Diagnostic)
		}
	default:
		t.Fatal("missing write failure report")
	}
}
