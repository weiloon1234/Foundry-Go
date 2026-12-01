package manifest_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

func historyManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	updates := websocket.Public[struct{}]("updates", websocket.DefineRooms(foundryhttp.StringPath[string]())).WithReplay(websocket.ReplayConfig{Messages: 4, Bytes: 4096, TTL: time.Minute})
	chat := websocket.Public[struct{}]("chat", websocket.DefineRooms(foundryhttp.StringPath[string]()))
	registry, err := websocket.NewRegistry(
		websocket.Register(updates, websocket.DefineOutgoing(updates, "updated", contract.StringJSON[string]()).Registration()),
		websocket.Register(chat, websocket.DefineOutgoing(chat, "said", contract.StringJSON[string]()).Registration()),
	)
	if err != nil {
		t.Fatal(err)
	}
	description, err := websocket.DescribeClient(registry, websocket.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	built, err := manifest.Build(t.Context(), manifest.Sources{Realtime: &description})
	if err != nil {
		t.Fatal(err)
	}
	return built
}

func TestManifestVersion14CarriesRealtimeProtocol2(t *testing.T) {
	source := historyManifest(t)
	doc, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Version != 14 || doc.Version != 14 {
		t.Fatalf("manifest version = %d (document %d), want 14", manifest.Version, doc.Version)
	}
	if !reflect.DeepEqual(doc.Realtime.Protocol, websocket.ProtocolDescription()) {
		t.Fatalf("manifest protocol differs from websocket.ProtocolDescription: %+v", doc.Realtime.Protocol)
	}
	if doc.Realtime.Protocol.Version != 2 || doc.Realtime.Protocol.Subprotocol != "foundry.v2" || doc.Realtime.Protocol.Responses.Resync != websocket.ResyncResponse ||
		!slices.Equal(doc.Realtime.Protocol.SubscriptionStatuses, []websocket.SubscriptionStatus{websocket.SubscriptionFresh, websocket.SubscriptionResumed, websocket.SubscriptionResync}) {
		t.Fatalf("protocol 2 vocabulary missing: %+v", doc.Realtime.Protocol)
	}
	byID := map[websocket.ChannelID]manifest.Channel{}
	for _, channel := range doc.Realtime.Channels {
		byID[channel.ID] = channel
	}
	if byID["updates"].Replay.Messages != 4 || byID["chat"].Replay.Messages != 0 {
		t.Fatalf("replay declarations changed: %+v", byID)
	}
	raw, err := source.JSON()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := manifest.Decode(raw)
	if err != nil {
		t.Fatalf("version 14 round trip: %v", err)
	}
	again, err := decoded.JSON()
	if err != nil || !bytes.Equal(raw, again) {
		t.Fatal("version 14 manifest is not canonical across Decode")
	}
}

func TestManifestRejectsEarlierVersionAndForeignRealtimeProtocol(t *testing.T) {
	source := historyManifest(t)
	raw, err := source.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	mutate := func(edit func(map[string]any)) []byte {
		var copied map[string]any
		if err := json.Unmarshal(raw, &copied); err != nil {
			t.Fatal(err)
		}
		edit(copied)
		data, err := json.Marshal(copied)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	protocol := func(m map[string]any) map[string]any {
		return m["realtime"].(map[string]any)["protocol"].(map[string]any)
	}
	for name, data := range map[string][]byte{
		"version 13":             mutate(func(m map[string]any) { m["version"] = 13 }),
		"protocol version 1":     mutate(func(m map[string]any) { protocol(m)["version"] = 1 }),
		"subprotocol foundry.v1": mutate(func(m map[string]any) { protocol(m)["subprotocol"] = "foundry.v1" }),
		"no statuses":            mutate(func(m map[string]any) { delete(protocol(m), "subscription_statuses") }),
		"missing resync status": mutate(func(m map[string]any) {
			protocol(m)["subscription_statuses"] = []any{"fresh", "resumed"}
		}),
		"renamed resync response": mutate(func(m map[string]any) { protocol(m)["responses"].(map[string]any)["resync"] = "reload" }),
	} {
		if _, err := manifest.Decode(data); err == nil {
			t.Errorf("%s: Decode accepted the document", name)
		}
	}
}
