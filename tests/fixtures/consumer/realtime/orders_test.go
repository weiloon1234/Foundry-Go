package realtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"foundry.test/consumer/httpdto"
	"foundry.test/consumer/models"
	"foundry.test/consumer/realtime"
	foundry "github.com/weiloon1234/Foundry-Go"
	"github.com/weiloon1234/Foundry-Go/foundation"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
	client "github.com/weiloon1234/Foundry-Go/testkit/websocket"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

type orderService struct{ calls atomic.Int32 }

func (s *orderService) Inspect(_ context.Context, id model.ID[models.Order], reply httpdto.OrderResponse) error {
	if id != reply.ID {
		return errors.New("wrong typed room")
	}
	s.calls.Add(1)
	return nil
}

// kernel is a running consumer hub on a loopback address, drained at cleanup.
type kernel struct {
	hub      *websocket.Hub
	address  string
	config   websocket.Config
	upgrades *atomic.Int32
}

func startKernel(t *testing.T, service *orderService) kernel {
	t.Helper()
	var upgrades atomic.Int32
	config := websocket.DefaultConfig()
	server := websocket.DefaultServerConfig()
	server.HTTP.Address = "127.0.0.1:0"
	server.HTTP.RequestTimeout = 20 * time.Millisecond
	server.Middleware = []foundryhttp.Middleware{foundryhttp.DefineMiddleware("consumer.upgrade", func(next http.Handler) (http.Handler, error) {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { upgrades.Add(1); next.ServeHTTP(w, r) }), nil
	})}
	app, err := foundry.New().Register(realtime.Module(service, config, server)).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	hub, err := foundation.Resolve(app.Services(), realtime.HubKey)
	if err != nil {
		t.Fatal(err)
	}
	// Not t.Context: it is canceled before cleanups close the clients.
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(run, foundation.WebSocket) }()
	ctx, timeout := context.WithTimeout(t.Context(), 5*time.Second)
	defer timeout()
	address, err := hub.Ready(ctx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	// Registered before any client connects, so clients close before the drain.
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("kernel did not drain")
		}
	})
	return kernel{hub: hub, address: address, config: config, upgrades: &upgrades}
}

func (k kernel) connect(t *testing.T) *client.Client {
	t.Helper()
	return client.Connect(t, "ws://"+k.address+"/ws", http.Header{"Origin": []string{"http://" + k.address}}, k.config.MaxFrameBytes)
}

func TestWebSocketKernelUsesTypedConsumerAndNativeMiddleware(t *testing.T) {
	service := &orderService{}
	kernel := startKernel(t, service)
	hub, config, upgrades := kernel.hub, kernel.config, kernel.upgrades
	ctx, timeout := context.WithTimeout(t.Context(), 5*time.Second)
	defer timeout()
	peer := kernel.connect(t)
	order, err := model.NewIDAt[models.Order](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	buyer, err := model.NewIDAt[models.User](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	room := order.String()
	if err := peer.Send(ctx, websocket.Request{Version: websocket.ProtocolVersion, Action: websocket.Subscribe, ID: "join", Channel: realtime.Orders.ID(), Room: &room}); err != nil {
		t.Fatal(err)
	}
	if response, err := peer.Receive(ctx); err != nil || response.Type != websocket.Subscribed || response.Status != websocket.SubscriptionFresh {
		t.Fatal("subscription failed")
	}
	// The HTTP request deadline must not become the upgraded connection lifetime.
	time.Sleep(30 * time.Millisecond)
	reply := httpdto.OrderResponse{ID: order, BuyerID: buyer}
	payload, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.Send(ctx, websocket.Request{Version: websocket.ProtocolVersion, Action: websocket.Message, ID: "inspect", Channel: realtime.Orders.ID(), Room: &room, Event: "inspect", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if response, err := peer.Receive(ctx); err != nil || response.Type != websocket.Acknowledged || service.calls.Load() != 1 {
		t.Fatal("typed handler did not complete")
	}
	id, err := realtime.PublishOrder(ctx, hub, order, reply)
	if err != nil {
		t.Fatal(err)
	}
	response, err := peer.Receive(ctx)
	if err != nil || response.MessageID != id {
		t.Fatal("typed publication not received")
	}
	decoded, err := client.DecodePayload(ctx, response, httpdto.OrderResponseJSON(), config.Payload)
	if err != nil || decoded != reply {
		t.Fatal("generated payload contract changed")
	}

	if err := peer.Send(ctx, websocket.Request{Version: websocket.ProtocolVersion, Action: websocket.Message, ID: "relay", Channel: realtime.Orders.ID(), Room: &room, Event: "relay", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []websocket.ResponseType{websocket.Accepted, websocket.EventResponse, websocket.Acknowledged} {
		frame, err := peer.Receive(ctx)
		if err != nil || frame.Type != kind {
			t.Fatal("typed consumer relay did not preserve protocol", err)
		}
	}
	// A fresh socket requests one retained event using the same generated DTO.
	reconnect := kernel.connect(t)
	recent := 1
	if err := reconnect.Send(ctx, websocket.Request{Version: websocket.ProtocolVersion, Action: websocket.Subscribe, ID: "reconnect", Channel: realtime.Orders.ID(), Room: &room, Replay: &recent}); err != nil {
		t.Fatal(err)
	}
	if frame, err := reconnect.Receive(ctx); err != nil || frame.Type != websocket.Subscribed || frame.Status != websocket.SubscriptionFresh || frame.Head.IsZero() {
		t.Fatal("consumer reconnect failed", err)
	}
	replayed, err := reconnect.Receive(ctx)
	if err != nil || !replayed.Replayed {
		t.Fatal("consumer replay missing", err)
	}
	decoded, err = client.DecodePayload(ctx, replayed, httpdto.OrderResponseJSON(), config.Payload)
	if err != nil || decoded != reply {
		t.Fatal("replay changed DTO", err)
	}
	if upgrades.Load() != 2 {
		t.Fatal("native middleware was bypassed")
	}
}

// A client resumes from the id of the last event it processed: only the missed
// events arrive, and a position the hub does not retain is answered with resync.
func TestWebSocketResumeContinuesFromTheLastProcessedEvent(t *testing.T) {
	kernel := startKernel(t, &orderService{})
	ctx, timeout := context.WithTimeout(t.Context(), 5*time.Second)
	defer timeout()
	order, err := model.NewIDAt[models.Order](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	buyer, err := model.NewIDAt[models.User](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	room := order.String()
	reply := httpdto.OrderResponse{ID: order, BuyerID: buyer}
	publish := func() websocket.MessageID {
		t.Helper()
		id, err := realtime.PublishOrder(ctx, kernel.hub, order, reply)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	subscribe := func(peer *client.Client, id websocket.RequestID, request websocket.Request) websocket.Response {
		t.Helper()
		request.Version, request.Action, request.ID, request.Channel, request.Room = websocket.ProtocolVersion, websocket.Subscribe, id, realtime.Orders.ID(), &room
		if err := peer.Send(ctx, request); err != nil {
			t.Fatal(err)
		}
		response, err := peer.Receive(ctx)
		if err != nil || response.Type != websocket.Subscribed {
			t.Fatal("subscription not answered", err)
		}
		return response
	}
	expectEvent := func(peer *client.Client, id websocket.MessageID, replayed bool) {
		t.Helper()
		frame, err := peer.Receive(ctx)
		if err != nil || frame.Type != websocket.EventResponse || frame.MessageID != id || frame.Replayed != replayed {
			t.Fatalf("event %s (replayed %t) not received in order: %+v %v", id, replayed, frame, err)
		}
	}

	first, second, third := publish(), publish(), publish()
	resumed := kernel.connect(t)
	answer := subscribe(resumed, "resume", websocket.Request{Resume: &first})
	if answer.Status != websocket.SubscriptionResumed || answer.Head != third {
		t.Fatalf("resume from a retained event answered %q with head %s", answer.Status, answer.Head)
	}
	expectEvent(resumed, second, true)
	expectEvent(resumed, third, true)
	fourth := publish()
	expectEvent(resumed, fourth, false)

	unknown, err := model.NewIDAt[websocket.Publication](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	behind := kernel.connect(t)
	answer = subscribe(behind, "unknown", websocket.Request{Resume: &unknown})
	if answer.Status != websocket.SubscriptionResync || answer.Head != fourth {
		t.Fatalf("resume from an unknown event answered %q with head %s", answer.Status, answer.Head)
	}
	fifth := publish()
	expectEvent(behind, fifth, false)

	fresh := kernel.connect(t)
	none := 0
	answer = subscribe(fresh, "fresh", websocket.Request{Replay: &none})
	if answer.Status != websocket.SubscriptionFresh || answer.Head != fifth {
		t.Fatalf("a fresh subscription answered %q with head %s", answer.Status, answer.Head)
	}

	// A request that names both a resume position and a replay count is refused.
	both := kernel.connect(t)
	if err := both.Send(ctx, websocket.Request{Version: websocket.ProtocolVersion, Action: websocket.Subscribe, ID: "both", Channel: realtime.Orders.ID(), Room: &room, Resume: &first, Replay: &none}); err != nil {
		t.Fatal(err)
	}
	if refusal, err := both.Receive(ctx); err != nil || refusal.Type != websocket.ErrorResponse || refusal.Code != websocket.Malformed {
		t.Fatalf("resume with replay was not refused as malformed: %+v %v", refusal, err)
	}
	// Protocol version 1 is no longer spoken.
	old := kernel.connect(t)
	if err := old.Send(ctx, websocket.Request{Version: 1, Action: websocket.Subscribe, ID: "old", Channel: realtime.Orders.ID(), Room: &room}); err != nil {
		t.Fatal(err)
	}
	if refusal, err := old.Receive(ctx); err != nil || refusal.Type != websocket.ErrorResponse || refusal.Code != websocket.UnsupportedVersion {
		t.Fatalf("version 1 was not refused: %+v %v", refusal, err)
	}
}
