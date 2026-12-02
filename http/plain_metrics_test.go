package http

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func TestPlainCollectorAdmission(t *testing.T) {
	for _, mode := range []string{"last slot", "full", "collision", "nonadopter full"} {
		t.Run(mode, func(t *testing.T) {
			rec := observationRecorder(t)
			fill := observability.MaxCollectors
			if mode == "last slot" {
				fill--
			}
			if mode == "collision" {
				fill = 0
				if err := rec.RegisterCollector("foundry.plain_socket", func(*observability.MetricWriter) {}); err != nil {
					t.Fatal(err)
				}
			}
			for i := range fill {
				if err := rec.RegisterCollector(observability.Name(fmt.Sprintf("test.slot%d", i)), func(*observability.MetricWriter) {}); err != nil {
					t.Fatal(err)
				}
			}
			var regs []RouteRegistration
			if mode != "nonadopter full" {
				regs = append(regs, socketRoute(plain.DefaultLimits(), func(context.Context, plainTestSocket) error { return nil }))
			}
			router, err := NewRouter(regs...)
			if err != nil {
				t.Fatal(err)
			}
			ctx := observability.WithContext(t.Context(), rec)
			if mode == "full" || mode == "collision" {
				s, err := Prepare(router, DefaultServerConfig(), slog.New(slog.DiscardHandler))
				if err != nil {
					t.Fatal(err)
				}
				l := httplisten.NewPipe()
				defer l.Close()
				err = s.Run(httplisten.WithListener(ctx, l))
				want := fault.Invalid
				if mode == "collision" {
					want = fault.Duplicate
				}
				if !errors.Is(err, want) {
					t.Fatal("collector startup error", err)
				}
				if _, readyErr := s.Ready(ctx); !errors.Is(readyErr, want) {
					t.Fatal("readiness hid collector error", readyErr)
				}
				return
			}
			runPipeServer(t, ctx, router)
			count := 0
			for _, sample := range rec.CollectSamples() {
				if strings.HasPrefix(sample.Name, "foundry_plain_socket_") {
					count++
				}
			}
			if count >= observability.MaxCollectorSamples || (count == 0) != (mode == "nonadopter full") {
				t.Fatal("unexpected sample count", count)
			}
		})
	}
}

func TestPlainCollectorChargesAndClassifications(t *testing.T) {
	for _, cause := range []string{"rate", "assembly_timeout", "capacity", "descriptor"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rec := observationRecorder(t)
				limits := plain.DefaultLimits()
				limits.MaxConnections, limits.MaxConnectionsPerIP, limits.MaxUnauthenticated = 1, 1, 1
				limits.InboundQueue = 1
				limits.AssemblyTimeout = time.Second
				if cause == "rate" {
					limits.MessagesPerSecond = 1
				}
				read := make(chan struct{})
				router, err := NewRouter(socketRoute(limits, func(ctx context.Context, c plainTestSocket) error {
					select {
					case <-ctx.Done():
					case <-read:
						_, err := c.Read()
						return err
					}
					return nil
				}))
				if err != nil {
					t.Fatal(err)
				}
				pipe, _ := runPipeServer(t, observability.WithContext(t.Context(), rec), router)
				p := openWire(t, pipe)
				if p.request(t, "GET", "/workers/connect", upgradeHeaders).StatusCode != 101 {
					t.Fatal("upgrade failed")
				}
				if openWire(t, pipe).request(t, "GET", "/workers/connect", upgradeHeaders).StatusCode != 503 {
					t.Fatal("missing capacity refusal")
				}
				assert := func(name, reason string, value int) {
					t.Helper()
					synctest.Wait()
					for _, s := range rec.CollectSamples() {
						if s.Name == "foundry_plain_socket_"+name && (reason == "" || strings.Contains(s.Labels, "reason=\""+reason+"\"")) {
							if s.Value != float64(value) {
								t.Fatalf("%s %s = %v, want %d", name, reason, s.Value, value)
							}
							return
						}
					}
					t.Fatal("missing sample", name, reason)
				}
				assert("owners", "", 1)
				assert("provisional", "", 1)
				assert("refusals_total", "capacity", 1)
				assert("reserved_bytes", "", limits.MaxMessageBytes)
				data := []byte(`{"unknown":true}`)
				if cause == "assembly_timeout" {
					p.frame(t, 1, false, data)
					synctest.Wait()
					// Keep assembly distinct from the absolute proof timeout.
					time.Sleep(limits.AssemblyTimeout)
				} else {
					p.frame(t, 1, true, data)
					assert("retained_bytes", "", len(data))
					assert("frames", "", 1)
					if cause == "descriptor" {
						close(read)
						if op, _ := p.next(t); op != 1 {
							t.Fatal("missing typed rejection")
						}
					} else {
						p.frame(t, 1, true, data)
					}
				}
				code := uint16(1008)
				if cause == "capacity" {
					code = 1013
				}
				if cause == "descriptor" {
					code = 1007
				}
				p.closed(t, code)
				assert("owners", "", 0)
				assert("reserved_bytes", "", 0)
				assert("closes_total", cause, 1)
			})
		})
	}
}
