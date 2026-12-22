package http

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	stdhttp "net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
)

func devProxyRouter(t *testing.T, port uint16, config FallbackConfig) *Router {
	t.Helper()
	fallback, err := DevProxyFallback("web.app.dev", fallbackPrefix(t, "/app"), port, spaRuntimeTestDescriptor("injected", DefaultSPARuntimeConfig()),
		func(r *stdhttp.Request) bool { return !strings.HasSuffix(r.URL.Path, ".js") }, config)
	if err != nil {
		t.Fatal(err)
	}
	router, err := NewRouter()
	if err != nil {
		t.Fatal(err)
	}
	router, err = router.WithFallbacks(fallback)
	if err != nil {
		t.Fatal(err)
	}
	return router
}

func devServerPort(t *testing.T, server *httptest.Server) uint16 {
	t.Helper()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(target.Port(), 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	return uint16(port)
}

func TestDevProxyFallbackInjectsNavigationAndPassesAssets(t *testing.T) {
	server := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if strings.HasSuffix(r.URL.Path, ".js") {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, "module "+r.URL.RequestURI())
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<head></head>")
	}))
	t.Cleanup(server.Close)
	config := DefaultFallbackConfig()
	config.Exclude = []PathPrefix{fallbackPrefix(t, "/app/api")}
	router := devProxyRouter(t, devServerPort(t, server), config)
	if got := spaRuntimeRequest(router, "GET", "/app/orders"); got.Code != 200 || !strings.Contains(got.Body.String(), "injected") {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := spaRuntimeRequest(router, "GET", "/app/main.js?v=1"); got.Code != 200 || got.Body.String() != "module /app/main.js?v=1" {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, path := range []string{"/app/api/orders", "/elsewhere"} {
		if got := spaRuntimeRequest(router, "GET", path); got.Code != 404 {
			t.Fatal(path, got.Code)
		}
	}
}

func TestDevProxyFallbackExplainsAnUnreachableServer(t *testing.T) {
	server := httptest.NewServer(stdhttp.NotFoundHandler())
	port := devServerPort(t, server)
	server.Close()
	router := devProxyRouter(t, port, DefaultFallbackConfig())
	got := spaRuntimeRequest(router, "GET", "/app/orders")
	want := "The development server for web.app.dev is not reachable at 127.0.0.1:" + strconv.Itoa(int(port))
	if got.Code != 502 || got.Header().Get("Content-Type") != "text/plain; charset=utf-8" || !strings.HasPrefix(got.Body.String(), want) {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
}

func TestDevProxyFallbackRefusalsNameTheDeclaration(t *testing.T) {
	prefix := fallbackPrefix(t, "/app")
	runtime := spaRuntimeTestDescriptor("ok", DefaultSPARuntimeConfig())
	navigation := func(*stdhttp.Request) bool { return true }
	for name, declare := range map[string]func() (Fallback, error){
		"port": func() (Fallback, error) {
			return DevProxyFallback("web.app.dev", prefix, 0, runtime, navigation, DefaultFallbackConfig())
		},
		"navigation": func() (Fallback, error) {
			return DevProxyFallback("web.app.dev", prefix, 5173, runtime, nil, DefaultFallbackConfig())
		},
		"runtime": func() (Fallback, error) {
			return DevProxyFallback("web.app.dev", prefix, 5173, SPARuntime{}, navigation, DefaultFallbackConfig())
		},
		"prefix": func() (Fallback, error) {
			return DevProxyFallback("web.app.dev", PathPrefix{}, 5173, runtime, navigation, DefaultFallbackConfig())
		},
		"config": func() (Fallback, error) {
			return DevProxyFallback("web.app.dev", prefix, 5173, runtime, navigation, FallbackConfig{})
		},
	} {
		_, err := declare()
		if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "web.app.dev") {
			t.Error(name, err)
		}
	}
}

// hotReloadServer answers every request with an upgraded echo connection.
func hotReloadServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, _ *stdhttp.Request) {
		connection, stream, err := stdhttp.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer connection.Close()
		_, _ = stream.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: hot\r\n\r\n")
		_ = stream.Flush()
		_, _ = io.Copy(connection, stream)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestDevProxyFallbackUpgradeOutlivesTheRequestTimeout(t *testing.T) {
	config := DefaultServerConfig()
	config.RequestTimeout = 50 * time.Millisecond
	lifetime := newHandlerLifetime()
	application := httptest.NewServer(lifetime.wrap(devProxyRouter(t, devServerPort(t, hotReloadServer(t)), DefaultFallbackConfig()), slog.New(slog.DiscardHandler), config))
	t.Cleanup(application.Close)
	connection, err := net.Dial("tcp", application.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := connection.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(connection, "GET /app/hot.js HTTP/1.1\r\nHost: app.test\r\nConnection: Upgrade\r\nUpgrade: hot\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	received := bufio.NewReader(connection)
	response, err := stdhttp.ReadResponse(received, nil)
	if err != nil || response.StatusCode != stdhttp.StatusSwitchingProtocols {
		t.Fatal("upgrade was not proxied", response, err)
	}
	time.Sleep(4 * config.RequestTimeout)
	if _, err := io.WriteString(connection, "still here\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := received.ReadString('\n'); err != nil || line != "still here\n" {
		t.Fatal("the request timeout cut the upgraded connection", line, err)
	}
	// A graceful stop does not wait for it.
	lifetime.seal()
	if _, err := received.ReadByte(); err != io.EOF {
		t.Fatal("the upgraded connection outlived the start of shutdown", err)
	}
	select {
	case <-lifetime.done:
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown waits for the upgraded connection")
	}
}
