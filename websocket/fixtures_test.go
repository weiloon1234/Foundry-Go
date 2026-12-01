package websocket_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

func TestRecordedProtocolConversationRemainsCompatible(t *testing.T) {
	data, err := os.ReadFile("testdata/protocol-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var frames []struct {
		Request  json.RawMessage `json:"request"`
		Response ws.Response     `json:"response"`
	}
	if err := json.Unmarshal(data, &frames); err != nil {
		t.Fatal(err)
	}
	channel := publicChannel()
	incoming := ws.DefineIncoming(channel, "send", echoContract())
	orders := ws.Public[Chat]("orders", ws.DefineRooms(foundryhttp.IntegerPath[int64]())).WithReplay(ws.ReplayConfig{Messages: 4, Bytes: 4096, TTL: time.Minute})
	f := serve(t, registry(t, ws.Register(channel, incoming.Handle(func(context.Context, ws.MessageContext[int64, ws.Anonymous], Echo) error { return nil })), ws.Register(orders)), nil, ws.DefaultConfig())
	peer := f.dial(t, nil)
	for _, frame := range frames {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		err := peer.SendText(ctx, frame.Request)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		got := receive(t, peer, frame.Response.Type)
		if !reflect.DeepEqual(got, frame.Response) {
			t.Fatal("recorded version-two response changed")
		}
	}
}
