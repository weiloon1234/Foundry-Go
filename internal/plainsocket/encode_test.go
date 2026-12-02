package plainsocket

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type omission string

func (v omission) IsZero() bool {
	switch v {
	case "exit":
		runtime.Goexit()
	case "panic":
		panic("private")
	}
	return v == ""
}

type InspectionOutput struct {
	Value omission `json:"value,omitzero"`
}

func TestPreparationJoinsInputInspection(t *testing.T) {
	const root = "github.com/weiloon1234/Foundry-Go/internal/plainsocket.InspectionOutput"
	d := contract.DefineJSON[InspectionOutput](contract.Schema{Root: root, Types: []contract.Type{{ID: root, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "value", Type: "string"}}}, {ID: "string", Kind: contract.StringKind}}})
	for _, kind := range []string{"send", "final", "deadline", "extension"} {
		for _, mode := range []omission{"exit", "panic"} {
			t.Run(kind+"/"+string(mode), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					e := NewListener().Endpoint(plain.DefaultLimits())
					p := startPeer(t, e)
					c := connection[string, InspectionOutput]{peer: p, out: d, codecLimits: JSONLimits(e.limits.MaxMessageBytes)}
					at := time.Now().Add(time.Minute)
					if kind == "extension" {
						if err := c.SetDeadline(at, InspectionOutput{"old"}, 4001); err != nil {
							t.Fatal(err)
						}
						at = at.Add(time.Minute)
					}
					done := make(chan error, 1)
					go func() {
						v := InspectionOutput{mode}
						switch kind {
						case "send":
							done <- c.Send(context.Background(), v)
						case "final":
							done <- c.CloseWith(v, 4003)
						default:
							done <- c.SetDeadline(at, v, 4002)
						}
					}()
					if err := <-done; err == nil {
						t.Fatal("encoder failure returned success")
					}
					if p.preparingExpiry || p.preparingFinal || p.encoding || !p.sealed || p.closeCode != 1011 || p.charge != e.limits.MaxMessageBytes {
						t.Fatal("failed encoder lost close or credit", p.closeCode, p.charge)
					}
					select {
					case <-p.writable:
					default:
						t.Fatal("writer never woke")
					}
				})
			})
		}
	}
}

func TestDelayedExpiryAndCreditAtDeadlinePublication(t *testing.T) {
	for _, event := range []string{"no extension credit", "no initial credit", "old timer delayed"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				limits := plain.DefaultLimits()
				limits.MaxQueuedBytes = 2 * limits.MaxMessageBytes
				e := NewListener().Endpoint(limits)
				p := startPeer(t, e)
				d := contract.StringJSON[string]()
				c := connection[string, string]{peer: p, out: d, codecLimits: JSONLimits(limits.MaxMessageBytes)}
				old := time.Now().Add(time.Second)
				if event != "no initial credit" {
					if err := c.SetDeadline(old, "old", 4001); err != nil {
						t.Fatal(err)
					}
				}
				if event == "old timer delayed" {
					// Keep the old timer from selecting expiry while the candidate encodes.
					p.listener.mu.Lock()
					p.expiryTimer.stop()
					p.listener.mu.Unlock()
					gate := make(chan struct{})
					const root = "github.com/weiloon1234/Foundry-Go/internal/plainsocket.BlockedExpiry"
					d := contract.DefineJSON[BlockedExpiry](contract.Schema{Root: root, Types: []contract.Type{
						{ID: root, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "label", Type: "string", Required: true}}},
						{ID: "string", Kind: contract.StringKind},
					}})
					if err := d.Validate(); err != nil {
						t.Fatal(err)
					}
					extension := connection[string, BlockedExpiry]{peer: p, out: d, codecLimits: c.codecLimits}
					done := make(chan error, 1)
					entered := make(chan struct{})
					go func() { done <- extension.SetDeadline(old.Add(time.Second), BlockedExpiry{"new", entered, gate}, 4002) }()
					select {
					case <-entered:
					case err := <-done:
						t.Fatalf("extension never entered encoder: %v", err)
					}
					time.Sleep(time.Second)
					close(gate)
					if err := <-done; !errors.Is(err, fault.Closed) || string(p.terminal) != `"old"` || p.closeCode != 4001 {
						t.Fatalf("late publication changed expired final: %q %d %v", p.terminal, p.closeCode, err)
					}
					return
				}
				p.listener.mu.Lock()
				taken := p.take(limits.MaxMessageBytes)
				p.listener.mu.Unlock()
				if !taken {
					t.Fatal("could not occupy deadline credit")
				}
				if err := c.SetDeadline(old.Add(time.Second), "new", 4002); !errors.Is(err, fault.Overloaded) {
					t.Fatal(err)
				}
				if event == "no initial credit" {
					p.listener.mu.Lock()
					defer p.listener.mu.Unlock()
					if !p.sealed || p.closeCode != 1008 || p.terminal != nil {
						t.Fatal("failed installation did not fail closed")
					}
					return
				}
				p.listener.mu.Lock()
				sealed, final, expires, code := p.sealed, string(p.expiryFinal), p.expires, p.expiryCode
				p.listener.mu.Unlock()
				if sealed || final != `"old"` || !expires.Equal(old) || code != 4001 {
					t.Fatal("credit exhaustion changed installed deadline", sealed, final, expires, code)
				}
				time.Sleep(time.Until(old))
				p.work.Wait()
				if !p.sealed || p.class != sessionExpiry || string(p.terminal) != `"old"` || p.closeCode != 4001 {
					t.Fatalf("expiry selected final %q, code %d, class %v", p.terminal, p.closeCode, p.class)
				}
			})
		})
	}
}

type BlockedExpiry struct {
	Label            string `json:"label"`
	entered, release chan struct{}
}

func (v BlockedExpiry) MarshalJSON() ([]byte, error) {
	close(v.entered)
	<-v.release
	return []byte(`{"label":"new"}`), nil
}
