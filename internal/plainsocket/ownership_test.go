package plainsocket_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/plainsocket"
	hostkit "github.com/weiloon1234/Foundry-Go/testkit/websocket/plain"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type HeldDTO struct {
	Label string `json:"label"`
}

// JSON decoding constructs a fresh receiver. A test-owned dependency indexed
// by the fixture value lets its codec wait at an explicit barrier.
var decoderBarriers sync.Map

type barrier struct{ entered, release chan struct{} }

func (h *HeldDTO) UnmarshalJSON(data []byte) error {
	type fields HeldDTO
	var v fields
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if b, ok := decoderBarriers.Load(v.Label); ok {
		gate := b.(*barrier)
		close(gate.entered)
		<-gate.release
	}
	*h = HeldDTO(v)
	return nil
}

func TestEscapedDecoderRetainsOwnerUntilExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		label := "hold"
		released := make(chan struct{}, 1)
		lease := h.DefineMiddleware("workers.borrow", func(next http.Handler) (http.Handler, error) {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() { released <- struct{}{} }()
				next.ServeHTTP(w, r)
			}), nil
		})
		block := &barrier{make(chan struct{}), make(chan struct{})}
		decoderBarriers.Store(label, block)
		defer decoderBarriers.Delete(label)
		release := sync.OnceFunc(func() { close(block.release) })
		defer release()
		desc := heldDescriptor()
		limits := plain.DefaultLimits()
		limits.CloseTimeout = time.Millisecond
		route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/workers"), h.Use(lease))
		type socket = plain.Conn[HeldDTO, HeldDTO]
		entered := make(chan socket, 1)
		read := make(chan error, 1)
		reg := h.HandlePlainWebSocket(route, limits, desc, desc, HeldDTO{Label: "invalid"}, func(ctx context.Context, c socket) error {
			entered <- c
			go func() { _, err := c.Read(); read <- err }()
			<-ctx.Done()
			return nil
		})
		router, err := h.NewRouter(reg)
		if err != nil {
			t.Fatal(err)
		}
		config := h.DefaultServerConfig()
		config.ShutdownTimeout = 3 * time.Millisecond
		host := hostkit.Start(t, router, config)
		peer, res, err := host.Dial(t.Context(), "/workers", nil)
		if err != nil || res.StatusCode != 101 {
			t.Fatal("upgrade failed", err)
		}
		c := <-entered
		data := []byte(`{"label":"hold"}`)
		if err := peer.SendText(t.Context(), data); err != nil {
			t.Fatal(err)
		}
		<-block.entered
		host.Stop()
		time.Sleep(2 * config.ShutdownTimeout)
		synctest.Wait()
		select {
		case <-released:
			t.Fatal("request dependency released during decode")
		case <-host.Done():
			t.Fatal("server released a blocked decoder")
		default:
		}
		if owners, proof, bytes := plainsocket.Ownership(c); owners != 1 || proof != 1 || bytes != limits.MaxMessageBytes+len(data) {
			t.Fatalf("lost decoder ownership: owners=%d provisional=%d bytes=%d", owners, proof, bytes)
		}
		release()
		if err := <-read; !errors.Is(err, fault.Closed) {
			t.Fatal("decoder published after shutdown", err)
		}
		<-host.Done()
		<-released
		if owners, proof, bytes := plainsocket.Ownership(c); owners != 0 || proof != 0 || bytes != 0 {
			t.Fatal("server returned with outstanding ownership")
		}

		healthy := hostkit.Start(t, router, config)
		next, res, err := healthy.Dial(t.Context(), "/workers", nil)
		if err != nil || res.StatusCode != 101 {
			t.Fatal("subsequent upgrade failed", err)
		}
		<-entered
		if err := next.SendText(t.Context(), []byte(`{"label":"ready"}`)); err != nil {
			t.Fatal(err)
		}
		if err := <-read; err != nil {
			t.Fatal("subsequent decoder failed", err)
		}
	})
}

func heldDescriptor() contract.JSON[HeldDTO] {
	typ := reflect.TypeFor[HeldDTO]()
	id := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	return contract.DefineJSON[HeldDTO](contract.Schema{Root: id, Types: []contract.Type{
		{ID: id, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "label", Type: "string", Required: true}}},
		{ID: "string", Kind: contract.StringKind},
	}})
}
