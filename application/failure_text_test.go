package application_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	stdhttp "net/http"
	"strings"
	"sync"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/observability"
	appstest "github.com/weiloon1234/Foundry-Go/testkit/application"
)

type synchronizedLog struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (l *synchronizedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.Write(p)
}
func (l *synchronizedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.String()
}

func TestFailureTextIsRefusedOutsideLocalEnvironments(t *testing.T) {
	for _, environment := range []string{"production", "staging", "local", "test"} {
		s := settings()
		s.Services.Namespace.Environment = environment
		s.HTTP.FailureText.Enabled = true
		if _, err := application.New(s, quiet()).Build(t.Context()); err == nil {
			t.Fatal("failure text accepted outside development and testing", environment)
		}
	}
}

func TestFailureTextStaysOutOfResponsesAndReports(t *testing.T) {
	var log synchronizedLog
	var reportsMu sync.Mutex
	var reports []string
	recorder, err := observability.New(observability.DefaultConfig(), func(_ context.Context, report observability.ErrorReport) error {
		reportsMu.Lock()
		defer reportsMu.Unlock()
		reports = append(reports, fmt.Sprintf("%+v", report))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s := settings()
	s.Services.Namespace.Environment = "testing"
	s.HTTP.FailureText.Enabled = true
	app, err := application.New(s, application.WithLogger(slog.New(slog.NewJSONHandler(&log, nil))), application.WithObservability(recorder)).HTTP(func(application.Services) ([]http.RouteRegistration, error) {
		route := http.DefineRoute(http.RouteSpec{ID: "fixture.fail", Method: http.GET, Access: http.Public}, http.StaticPath("/fail"))
		return []http.RouteRegistration{http.HandleRaw(route, func(w stdhttp.ResponseWriter, r *stdhttp.Request, _ http.NoPath) {
			_ = http.WriteError(w, r, errors.New("private cause text"))
		})}, nil
	}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stop := appstest.RunKernel(t, app, foundation.HTTP)
	address, err := app.HTTPReady(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	response, err := stdhttp.Get("http://" + address + "/fail")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != 500 || strings.Contains(string(body), "private cause text") {
		t.Fatal("response changed", response.StatusCode, string(body), err)
	}
	// Stopping the kernel and closing the recorder drains accepted reports.
	stop()
	if err := recorder.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "private cause text") {
		t.Fatal("request log lacks the error text", log.String())
	}
	reportsMu.Lock()
	defer reportsMu.Unlock()
	if len(reports) == 0 || strings.Contains(strings.Join(reports, "\n"), "private cause text") {
		t.Fatal("error reports are missing or carry the text", reports)
	}
}
