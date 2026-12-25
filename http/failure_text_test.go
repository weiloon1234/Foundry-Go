package http

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/internal/failuretext"
)

func TestFailureTextReachesOnlyTheRequestLog(t *testing.T) {
	route := DefineRoute(RouteSpec{ID: "members.fail", Method: GET, Access: Public}, DefinePath[NoPath]("/fail"))
	router, err := NewRouter(HandleRaw(route, func(w stdhttp.ResponseWriter, r *stdhttp.Request, _ NoPath) {
		_ = WriteError(w, r, errors.New("password=hunter2"))
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		var output bytes.Buffer
		var observed []string
		observer := RequestObserverFunc(func(ctx context.Context, event RequestEvent) { observed = append(observed, fmt.Sprintf("%+v", event)) })
		handler := newHandlerLifetime().wrap(router, slog.New(slog.NewJSONHandler(&output, nil)), DefaultServerConfig(), observer)
		request := httptest.NewRequest("GET", "/fail", nil)
		if enabled {
			request = request.WithContext(context.WithValue(request.Context(), failureTextKey{}, true))
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != 500 || strings.Contains(recorder.Body.String(), "hunter2") {
			t.Fatal("response changed", recorder.Code, recorder.Body.String())
		}
		if len(observed) != 1 || strings.Contains(observed[0], "hunter2") {
			t.Fatal("error text reached the observer", observed)
		}
		if strings.Contains(output.String(), "hunter2") != enabled {
			t.Fatal("unexpected log", enabled, output.String())
		}
	}
}

func TestFailureTextRequiresAGrant(t *testing.T) {
	if _, err := configureServer([]ServerOption{WithFailureText(failuretext.Grant{})}); err == nil {
		t.Fatal("zero grant accepted")
	}
	grant, err := failuretext.Local("testing")
	if err != nil {
		t.Fatal(err)
	}
	if settings, err := configureServer([]ServerOption{WithFailureText(grant)}); err != nil || !settings.failureText {
		t.Fatal("grant refused", err)
	}
}
