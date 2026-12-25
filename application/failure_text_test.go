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
	"time"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/testkit"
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
		for _, http := range []bool{true, false} {
			s := settings()
			s.HTTP.Enabled = http
			s.Services.Namespace.Environment = environment
			s.HTTP.FailureText.Enabled = true
			if _, err := application.New(s, quiet()).Build(t.Context()); err == nil {
				t.Fatal("failure text accepted outside development and testing", environment, http)
			}
		}
	}
}

// A worker and a scheduler read the same file as the HTTP server and run without HTTP.
func TestFailureTextDoesNotStopOtherRoles(t *testing.T) {
	s := settings()
	s.Services.Namespace.Environment = "development"
	s.HTTP.Enabled = false
	s.HTTP.FailureText.Enabled = true
	app, err := application.New(s, quiet()).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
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

// A worker and a scheduler serve no request.
func TestFailureTextCoversJobsAndScheduledRunsWithoutHTTP(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var log synchronizedLog
		s := settings()
		s.HTTP.Enabled = false
		s.HTTP.FailureText.Enabled = enabled
		s.Services.Namespace.Environment = "development"
		s.Services.Coordination.Enabled = true
		s.Scheduler.Enabled = true
		s.Scheduler.PollInterval = 10 * time.Millisecond
		s.Worker.Enabled = true
		s.Worker.Config.PollInterval = time.Millisecond
		s.Services.Jobs.Connections = infrastructure.JobConnections{"default": infrastructure.DefaultJobConnectionSettings()}
		policy := jobs.DefaultPolicy("default")
		policy.Attempts = 1
		definition := jobs.Define[assemblyPayload]("invoice.send", 1, policy)
		clock := testkit.NewClock(time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC))
		app, err := application.New(s, application.WithClock(clock), application.WithLogger(slog.New(slog.NewJSONHandler(&log, nil)))).
			Jobs(application.Job(definition, func(application.Services) (jobs.Handler[assemblyPayload], error) {
				return func(_ context.Context, p assemblyPayload) error { return errors.New("mail server refused " + p.Value) }, nil
			})).
			Schedules(func(application.Services) ([]schedule.Declaration, error) {
				daily, err := schedule.Every("report.daily", time.Hour, func(context.Context, schedule.Invocation) error { return errors.New("report table is missing") })
				return []schedule.Declaration{daily}, err
			}).Build(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		finished := make(chan error, 1)
		go func() { finished <- app.RunKernels(ctx, foundation.Worker, foundation.Scheduler) }()
		logged := func(message string) {
			t.Helper()
			for deadline := time.Now().Add(5 * time.Second); !strings.Contains(log.String(), `"msg":"`+message+`"`); time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					cancel()
					t.Fatal("not logged:", message, log.String())
				}
			}
		}
		logged("application ready")
		connection, err := app.Resources().JobConnection()
		if err != nil {
			t.Fatal(err)
		}
		bound, err := definition.On(connection)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bound.Dispatch(t.Context(), assemblyPayload{"invoice 7"}, jobs.Options[assemblyPayload]{}); err != nil {
			t.Fatal(err)
		}
		logged("job attempt failed")
		scheduler, err := app.Resources().Scheduler()
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); !scheduler.Snapshot().Leader && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		clock.Advance(time.Hour)
		logged("schedule invocation failed")
		cancel()
		if err := <-finished; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		for _, text := range []string{"mail server refused invoice 7", "report table is missing"} {
			if strings.Contains(log.String(), text) != enabled {
				t.Errorf("failure text %v: log contains %q: %v", enabled, text, !enabled)
			}
		}
	}
}
