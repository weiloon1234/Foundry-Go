package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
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
			var pool *UploadPool
			if mode == "full" || mode == "collision" {
				pool = uploadTestPool(t, 1, DefaultEndpointLimits().Multipart.Bytes)
				regs = append(regs, admittedEndpoint(t, pool).Handle(func(context.Context, multipartRequestInput) (NoContent, error) { return NoContent{}, nil }))
			}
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
				l := &closeTrackedPipe{Pipe: httplisten.NewPipe()}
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
				if !l.closed || !errors.Is(pool.Claim(), fault.Closed) {
					t.Fatal("collector rejection leaked listener or upload claim")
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
				assertPlainSample(t, rec, "owners", "", 1)
				assertPlainSample(t, rec, "provisional", "", 1)
				assertPlainSample(t, rec, "refusals_total", "capacity", 1)
				assertPlainSample(t, rec, "reserved_bytes", "", limits.MaxMessageBytes)
				data := []byte(`{"unknown":true}`)
				if cause == "assembly_timeout" {
					p.frame(t, 1, false, data)
					synctest.Wait()
					// Keep assembly distinct from the absolute proof timeout.
					time.Sleep(limits.AssemblyTimeout)
				} else {
					p.frame(t, 1, true, data)
					assertPlainSample(t, rec, "retained_bytes", "", len(data))
					assertPlainSample(t, rec, "frames", "", 1)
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
				assertPlainSample(t, rec, "owners", "", 0)
				assertPlainSample(t, rec, "reserved_bytes", "", 0)
				assertPlainSample(t, rec, "closes_total", cause, 1)
			})
		})
	}
}

type closeTrackedPipe struct {
	*httplisten.Pipe
	closed bool
}

func (p *closeTrackedPipe) Close() error {
	p.closed = true
	return p.Pipe.Close()
}

func assertPlainSample(t *testing.T, rec *observability.Recorder, name, reason string, want int) {
	t.Helper()
	synctest.Wait()
	for _, s := range rec.CollectSamples() {
		if s.Name == "foundry_plain_socket_"+name && (reason == "" || s.Labels == `{reason="`+reason+`"}`) {
			if s.Value != float64(want) {
				t.Fatalf("%s %s = %v, want %d", name, reason, s.Value, want)
			}
			return
		}
	}
	t.Fatal("missing sample", name, reason)
}

func TestPlainFailedStartupLeavesCollectorForCorrectedServer(t *testing.T) {
	for _, mode := range []string{"pool conflict", "bind conflict"} {
		t.Run(mode, func(t *testing.T) {
			rec := observationRecorder(t)
			ctx := observability.WithContext(t.Context(), rec)
			reg := socketRoute(plain.DefaultLimits(), func(context.Context, plainTestSocket) error { return nil })
			cfg := DefaultServerConfig()
			regs := []RouteRegistration{reg}
			var want error = fault.Internal
			if mode == "pool conflict" {
				pool := claimedUploadTestPool(t, 1, DefaultEndpointLimits().Multipart.Bytes)
				regs = append(regs, admittedEndpoint(t, pool).Handle(func(context.Context, multipartRequestInput) (NoContent, error) { return NoContent{}, nil }))
				want = fault.Conflict
			} else {
				bound, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer bound.Close()
				cfg.Address = bound.Addr().String()
			}
			router, err := NewRouter(regs...)
			if err != nil {
				t.Fatal(err)
			}
			failed, err := Prepare(router, cfg, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			if err := failed.Run(ctx); !errors.Is(err, want) {
				t.Fatal("unexpected startup result", err)
			}
			router, err = NewRouter(reg)
			if err != nil {
				t.Fatal(err)
			}
			runPipeServer(t, ctx, router)
		})
	}
}

func TestPlainMatchedBinderRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := observationRecorder(t)
		router, err := NewRouter(socketRoute(plain.DefaultLimits(), func(context.Context, plainTestSocket) error { return nil }))
		if err != nil {
			t.Fatal(err)
		}
		pipe, _ := runPipeServer(t, observability.WithContext(t.Context(), rec), router)
		for i, tc := range []struct {
			method, path string
			status       int
		}{
			{"HEAD", "/workers/connect", 405},
			{"GET", "/workers/%63onnect", 400},
			{"GET", "/workers/connect?", 400},
		} {
			p := openWire(t, pipe)
			if res := p.request(t, tc.method, tc.path, upgradeHeaders); res.StatusCode != tc.status {
				t.Fatal(res.Status)
			}
			p.Close()
			assertPlainSample(t, rec, "refusals_total", "invalid", i+1)
		}
	})
}

func TestPlainNormalCloseDuringAssembly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := observationRecorder(t)
		router, err := NewRouter(socketRoute(plain.DefaultLimits(), func(ctx context.Context, _ plainTestSocket) error { <-ctx.Done(); return nil }))
		if err != nil {
			t.Fatal(err)
		}
		pipe, _ := runPipeServer(t, observability.WithContext(t.Context(), rec), router)
		for i := range 2 {
			p := openWire(t, pipe)
			if p.request(t, "GET", "/workers/connect", upgradeHeaders).StatusCode != 101 {
				t.Fatal("upgrade failed")
			}
			if i == 1 {
				p.frame(t, 1, false, []byte("{"))
			}
			p.frame(t, 8, true, []byte{3, 232})
			p.closed(t, 1000)
			assertPlainSample(t, rec, "closes_total", "peer_close", i+1)
		}
		assertPlainSample(t, rec, "closes_total", "transport_loss", 0)
		for _, m := range rec.Snapshot().Metrics {
			if m.Operation.Kind == observability.Socket && m.Result.Outcome == observability.Succeeded && m.Count == 2 {
				return
			}
		}
		t.Fatal("peer close lost its successful operation outcome")
	})
}

func TestPlainDiagnosticsRedactPrivateValues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := observationRecorder(t)
		var logs bytes.Buffer
		cfg := DefaultServerConfig()
		cfg.AccessLog = true
		router, err := NewRouter(socketRoute(plain.DefaultLimits(), func(ctx context.Context, c plainTestSocket) error {
			v, err := c.Read()
			if err != nil {
				return err
			}
			if v.Name == "private-payload" {
				return c.Close(plain.PolicyViolation, "private-close")
			}
			return errors.New("private-handler-error")
		}))
		if err != nil {
			t.Fatal(err)
		}
		pipe, _ := runConfiguredPipeServer(t, observability.WithContext(t.Context(), rec), router, cfg, slog.New(slog.NewTextHandler(&logs, nil)))
		q := openWire(t, pipe)
		if q.request(t, "GET", "/workers/connect?private-query", "").StatusCode != 400 {
			t.Fatal("expected query refusal")
		}
		q.Close()
		for _, payload := range []string{"private-payload", "private-signature"} {
			p := openWire(t, pipe)
			if p.request(t, "GET", "/workers/connect", upgradeHeaders+"Authorization: Bearer private-credential\r\n").StatusCode != 101 {
				t.Fatal("upgrade failed")
			}
			p.frame(t, 1, true, []byte(`{"name":"`+payload+`"}`))
			if payload == "private-payload" {
				p.closed(t, 1008)
			} else {
				p.closed(t, 1011)
			}
		}
		assertPlainSample(t, rec, "closes_total", "internal", 1)
		assertPlainSample(t, rec, "closes_total", "application", 1)
		data, err := json.Marshal(rec.Snapshot())
		if err != nil || logs.Len() == 0 {
			t.Fatal("missing diagnostics", err)
		}
		diagnostics := logs.String() + string(data) + fmt.Sprint(rec.CollectSamples())
		for _, marker := range []string{"private-query", "private-payload", "private-signature", "private-credential", "private-close", "private-handler-error"} {
			if strings.Contains(diagnostics, marker) {
				t.Errorf("private marker escaped: %s", marker)
			}
		}
	})
}

func TestPlainListenerByteCapacityAcrossEndpoints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := observationRecorder(t)
		limits := plain.DefaultLimits()
		limits.MaxMessageBytes = 1 << 20
		limits.MaxQueuedBytes = 2 << 20
		limits.MaxTotalQueuedBytes = 192 << 20
		limits.MaxConnections, limits.MaxUnauthenticated, limits.MaxConnectionsPerIP = 192, 192, 192
		handle := func(ctx context.Context, _ plainTestSocket) error { <-ctx.Done(); return nil }
		other := DefineRoute(RouteSpec{ID: "workers.secondary", Access: Public, Method: GET}, StaticPath("/workers/secondary"))
		desc := streamEventPayloadJSON()
		router, err := NewRouter(socketRoute(limits, handle), HandlePlainWebSocket(other, limits, desc, desc, StreamEventPayload{"invalid"}, handle))
		if err != nil {
			t.Fatal(err)
		}
		pipe, _ := runPipeServer(t, observability.WithContext(t.Context(), rec), router)
		dial := func(path string, want int) *wirePeer {
			t.Helper()
			p := openWire(t, pipe)
			if res := p.request(t, "GET", path, upgradeHeaders); res.StatusCode != want {
				t.Fatalf("%s returned %s, want %d", path, res.Status, want)
			}
			return p
		}
		var first *wirePeer
		for i := range 128 {
			p := dial("/workers/connect", 101)
			if i == 0 {
				first = p
			}
			dial("/workers/secondary", 101)
		}
		assertPlainSample(t, rec, "reserved_bytes", "", 256<<20)
		dial("/workers/connect", 503).Close()
		dial("/workers/secondary", 503).Close()
		first.frame(t, 8, true, []byte{3, 232})
		first.closed(t, 1000)
		assertPlainSample(t, rec, "reserved_bytes", "", 255<<20)
		reused := dial("/workers/secondary", 101)
		reused.frame(t, 9, true, []byte("ready"))
		if op, payload := reused.next(t); op != 10 || string(payload) != "ready" {
			t.Fatal("new peer failed after released capacity was reused")
		}
		dial("/workers/connect", 503).Close()
		assertPlainSample(t, rec, "owners", "", 256)
		assertPlainSample(t, rec, "reserved_bytes", "", 256<<20)
	})
}
