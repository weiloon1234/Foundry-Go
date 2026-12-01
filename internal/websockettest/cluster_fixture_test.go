package websockettest

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

// historyRig is a distributed hub over the fake authority with one channel that
// retains history ("orders") and one that does not ("plain").
type historyRig struct {
	t        *testing.T
	f        *fakeCluster
	registry *ws.Registry
	cluster  ws.ClusterConfig
	hub      *server
	orders   ws.Channel[RoomOwner, int64, ws.Anonymous]
	plain    ws.Channel[RoomOwner, int64, ws.Anonymous]
	out      ws.Outgoing[RoomOwner, Payload]
	plainOut ws.Outgoing[RoomOwner, Payload]
	settler  *peer
}

var defaultReplay = ws.ReplayConfig{Messages: 8, Bytes: 16 << 10, TTL: time.Minute}

func newRig(t *testing.T, suffix string, mutate func(*ws.ClusterConfig)) *historyRig {
	t.Helper()
	rig := &historyRig{t: t, f: newFakeCluster(t), cluster: faultConfig(suffix)}
	rig.orders = ws.Public[RoomOwner]("orders", ws.DefineRooms(foundryhttp.IntegerPath[int64]())).WithReplay(defaultReplay)
	rig.plain = ws.Public[RoomOwner]("plain", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	rig.out = ws.DefineOutgoing(rig.orders, "updated", textContract[Payload]())
	rig.plainOut = ws.DefineOutgoing(rig.plain, "updated", textContract[Payload]())
	rig.registry = registry(t, ws.Register(rig.orders, rig.out.Registration()), ws.Register(rig.plain, rig.plainOut.Registration()))
	if mutate != nil {
		mutate(&rig.cluster)
	}
	rig.hub = rig.serveAnother()
	return rig
}

// serveAnother starts one more hub of the same namespace over the same authority.
func (r *historyRig) serveAnother() *server {
	return serve(r.t, r.registry, nil, r.f, r.cluster)
}

// publish publishes a room event through the first hub.
func (r *historyRig) publish(roomID int64, text string) ws.MessageID {
	r.t.Helper()
	id, err := ws.Publish(r.t.Context(), r.hub.hub, r.orders, roomID, r.out, Payload{text})
	must(r.t, err)
	return id
}

// broadcast publishes a channel-wide event through the first hub.
func (r *historyRig) broadcast(text string) ws.MessageID {
	r.t.Helper()
	id, err := ws.Broadcast(r.t.Context(), r.hub.hub, r.orders, r.out, Payload{text})
	must(r.t, err)
	return id
}

func (r *historyRig) scope(roomID string) ws.Scope {
	return ws.Scope{Channel: r.orders.ID(), Room: roomID, HasRoom: true}
}

// zero is the replay count that makes a subscribe start live from now.
var zero = 0

// resume subscribes with a resume position and waits for the answer.
func (p *peer) resume(t *testing.T, id ws.RequestID, channel ws.ChannelID, roomID *string, position ws.MessageID) ws.Response {
	t.Helper()
	p.send(t, ws.Request{Action: ws.Subscribe, ID: id, Channel: channel, Room: roomID, Resume: &position})
	return p.next(t, ws.Subscribed)
}

// expectEvent reads the next event and checks its id and replayed marker.
func (p *peer) expectEvent(t *testing.T, id ws.MessageID, replayed bool) {
	t.Helper()
	frame := p.next(t, ws.EventResponse)
	if frame.MessageID != id || frame.Replayed != replayed {
		t.Fatalf("event %s replayed=%v, want %s replayed=%v", frame.MessageID, frame.Replayed, id, replayed)
	}
}

func newMessageID(t *testing.T) ws.MessageID {
	t.Helper()
	id, err := model.NewIDAt[ws.Publication](time.Now())
	must(t, err)
	return id
}

// recorded returns a copy of the n-th fan-out envelope the authority published.
func (f *fakeCluster) recorded(t *testing.T, n int) map[string]json.RawMessage {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var envelope map[string]json.RawMessage
	must(t, json.Unmarshal(f.published[n], &envelope))
	return envelope
}

// injectEnvelope delivers an edited envelope to every hub's stream.
func (f *fakeCluster) injectEnvelope(t *testing.T, envelope map[string]json.RawMessage) {
	t.Helper()
	data, err := json.Marshal(envelope)
	must(t, err)
	f.inject(t, data)
}

// reframe rewrites the event frame inside an envelope.
func reframe(t *testing.T, envelope map[string]json.RawMessage, edit func(frame string) string) {
	t.Helper()
	var encoded string
	must(t, json.Unmarshal(envelope["frame"], &encoded))
	frame, err := base64.StdEncoding.DecodeString(encoded)
	must(t, err)
	data, err := json.Marshal(base64.StdEncoding.EncodeToString([]byte(edit(string(frame)))))
	must(t, err)
	envelope["frame"] = data
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	until := time.Now().Add(4 * time.Second)
	for time.Now().Before(until) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition did not become true: " + what)
}

// settle returns after the hubs have processed every envelope published so far:
// the stream is a FIFO, so an event of a channel without history that a
// subscriber received was preceded by every earlier envelope.
func (r *historyRig) settle() {
	r.t.Helper()
	if r.settler == nil {
		r.settler = r.hub.dial(r.t, false)
		r.settler.subscribe(r.t, "settle", r.plain.ID(), room("9"), &zero)
	}
	id, err := ws.Publish(r.t.Context(), r.hub.hub, r.plain, int64(9), r.plainOut, Payload{"settle"})
	must(r.t, err)
	r.settler.expectEvent(r.t, id, false)
}
