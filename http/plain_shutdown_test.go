package http

import (
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net"
	stdhttp "net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type failedListener struct {
	*httplisten.Pipe
	failed atomic.Bool
	cause  error
}

func (l *failedListener) Accept() (net.Conn, error) {
	c, err := l.Pipe.Accept()
	if err != nil && l.failed.Load() {
		return nil, l.cause
	}
	return c, err
}

func TestManagedListenerFailureOwnership(t *testing.T) {
	for _, mode := range []string{"during stop delay", "late callback", "healthy shutdown", "unresponsive peer", "no plain routes"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := &failedListener{Pipe: httplisten.NewPipe(), cause: errors.New("listener failure sentinel")}
				entered, release := make(chan struct{}), make(chan struct{})
				var regs []RouteRegistration
				if mode != "no plain routes" {
					regs = append(regs, socketRoute(plain.DefaultLimits(), func(ctx context.Context, c plainTestSocket) error {
						close(entered)
						if mode == "late callback" {
							<-release
						} else {
							<-ctx.Done()
						}
						return nil
					}))
				}
				router, err := NewRouter(regs...)
				if err != nil {
					t.Fatal(err)
				}
				key := foundation.NewKey[*Server]("plain.server")
				cleaned, sibling := make(chan struct{}), make(chan struct{})
				app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(slog.DiscardHandler)), foundation.WithStopDelay(time.Second), foundation.WithShutdownTimeout(2*time.Second)).Register(
					foundation.Module{Name: "lease", OnBoot: func(_ context.Context, r *foundation.Runtime) error {
						if err := r.OnShutdown("release", func(context.Context) error { close(cleaned); return nil }); err != nil {
							return err
						}
						return r.Go("sibling", func(ctx context.Context) error { <-ctx.Done(); close(sibling); return nil })
					}}, Module("http", key, DefaultServerConfig(), func(foundation.Resolver) (stdhttp.Handler, error) { return router, nil }),
				).Build(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				s, err := foundation.Resolve(app.Services(), key)
				if err != nil {
					t.Fatal(err)
				}
				ctx, stop := context.WithCancel(httplisten.WithListener(t.Context(), l))
				defer stop()
				run := make(chan error, 1)
				go func() { run <- app.Run(ctx, foundation.HTTP) }()
				if _, err := s.Ready(t.Context()); err != nil {
					t.Fatal(err)
				}
				var peer *wirePeer
				if mode != "no plain routes" {
					p := openWire(t, l.Pipe)
					if res := p.request(t, "GET", "/workers/connect", upgradeHeaders); res.StatusCode != 101 {
						t.Fatal(res.Status)
					}
					peer = p
					<-entered
				}
				if mode == "during stop delay" || mode == "healthy shutdown" || mode == "unresponsive peer" {
					stop()
					synctest.Wait()
					select {
					case <-sibling:
						t.Fatal("stop delay ended before failure")
					default:
					}
				}
				if mode == "healthy shutdown" {
					op, body := peer.next(t)
					if op != 8 || len(body) != 2 || binary.BigEndian.Uint16(body) != 1001 {
						t.Fatal("expected a going-away close", op, body)
					}
					peer.frame(t, 8, true, body)
				} else if mode != "unresponsive peer" {
					l.failed.Store(true)
					_ = l.Close()
				}
				if mode == "during stop delay" {
					synctest.Wait()
					select {
					case <-sibling:
					default:
						t.Fatal("listener failure left sibling in stop delay")
					}
				}
				runErr := <-run
				if mode == "late callback" {
					if !errors.Is(runErr, fault.Timeout) {
						t.Fatal("Run did not report pending owner", runErr)
					}
					select {
					case <-cleaned:
						t.Fatal("cleanup under live callback")
					default:
					}
					close(release)
				}
				<-app.Done()
				final := app.Shutdown(t.Context())
				switch mode {
				case "healthy shutdown":
					if runErr != nil || final != nil {
						t.Fatal("cooperative shutdown failed", runErr, final)
					}
				case "unresponsive peer":
					if !errors.Is(runErr, fault.Timeout) || !errors.Is(final, fault.Timeout) {
						t.Fatal("unresponsive peer did not report timeout", runErr, final)
					}
				case "no plain routes":
					if countCause(runErr, l.cause) != 1 || countCause(final, l.cause) != 0 {
						t.Fatal("ordinary kernel changed error owner", runErr, final)
					}
				default:
					if countCause(final, l.cause) != 1 || app.Shutdown(t.Context()) != final {
						t.Fatal("lost or duplicated stored failure", final)
					}
					if mode != "late callback" && countCause(runErr, l.cause) != 1 {
						t.Fatal("Run lost the listener cause", runErr)
					}
				}
			})
		})
	}
}
func countCause(err, target error) int {
	if err == nil {
		return 0
	}
	if err == target {
		return 1
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		n := 0
		for _, child := range multi.Unwrap() {
			n += countCause(child, target)
		}
		return n
	}
	return countCause(errors.Unwrap(err), target)
}

func TestManagedPlainBindFailureIsInFinalStopResult(t *testing.T) {
	bound, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer bound.Close()
	cfg := DefaultServerConfig()
	cfg.Address = bound.Addr().String()
	key := foundation.NewKey[*Server]("workers.server")
	app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(slog.DiscardHandler))).Register(
		Module("http", key, cfg, func(foundation.Resolver) (stdhttp.Handler, error) {
			return NewRouter(socketRoute(plain.DefaultLimits(), func(context.Context, plainTestSocket) error { return nil }))
		}),
	).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	server, err := foundation.Resolve(app.Services(), key)
	if err != nil {
		t.Fatal(err)
	}
	run := app.Run(t.Context(), foundation.HTTP)
	_, start := server.Ready(t.Context())
	if start == nil || countCause(run, start) != 1 || countCause(app.Shutdown(t.Context()), start) != 1 {
		t.Fatal("managed bind failure lost its single owner")
	}
}
