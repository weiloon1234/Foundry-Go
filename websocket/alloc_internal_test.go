//go:build !race

package websocket

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/allocbudget"
	"github.com/weiloon1234/Foundry-Go/model"
)

// publicationAllocationBudget bounds one publication to a single subscriber.
// perSubscriberAllocations bounds what each further subscriber may add; delivery
// reuses the one encoded frame, so it covers only dedup bookkeeping.
var (
	publicationAllocationBudget = map[string]allocbudget.Budget{
		"one_subscriber": {Allocs: 46, Bytes: 2929},
	}
	perSubscriberAllocations = 0.01
)

type AllocationEvent struct {
	Text string `json:"text"`
}

// publicationAllocations measures a publication to in-memory connections. They
// are drained in the publisher's own loop, so no socket writer is counted.
func publicationAllocations(t *testing.T, subscribers int) (float64, float64) {
	t.Helper()
	type owner struct{}
	channel := Public[owner]("allocations", DefineRooms(foundryhttp.IntegerPath[int64]()))
	typ := reflect.TypeFor[AllocationEvent]()
	root := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	event := DefineOutgoing(channel, "sent", contract.DefineJSON[AllocationEvent](contract.Schema{Root: root, Types: []contract.Type{
		{ID: root, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "text", Type: "text", Required: true}}},
		{ID: "text", Kind: contract.StringKind},
	}}))
	r, err := NewRegistry(Register(channel, event.Registration()))
	if err != nil {
		t.Fatal(err)
	}
	config := DefaultConfig()
	config.DeduplicationEntries = 64 // Small, so warm-up fills the ring.
	h, err := New(r, nil, config)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(context.Background())
	room, err := channel.rooms.encode(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	key := subscriptionKey{channel: channel.id, room: room, hasRoom: true}
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	connections := make([]*connectionState, subscribers)
	members := make(map[*connectionState]struct{}, subscribers)
	for i := range connections {
		id, err := model.NewIDAt[Connection](time.Now())
		if err != nil {
			t.Fatal(err)
		}
		connections[i] = &connectionState{hub: h, id: id, ctx: ctx, cancel: cancel, outbound: make(chan []byte, 1)}
		members[connections[i]] = struct{}{}
	}
	h.mu.Lock()
	h.subscribers[key] = members
	h.channelKeys[channel.id] = map[subscriptionKey]struct{}{key: {}}
	h.mu.Unlock()
	publish := func() {
		if _, err := Publish(ctx, h, channel, int64(1), event, AllocationEvent{Text: "hello"}); err != nil {
			t.Fatal(err)
		}
		for _, connection := range connections {
			select {
			case data := <-connection.outbound:
				connection.release(len(data))
			default:
				t.Fatal("subscriber did not receive the publication")
			}
		}
	}
	for range 2 * config.DeduplicationEntries {
		publish()
	}
	return allocbudget.Measure(100, publish)
}

func TestPublicationAllocationsDoNotGrowWithSubscribers(t *testing.T) {
	const many = 1000
	one, oneBytes := publicationAllocations(t, 1)
	allocbudget.Check(t, publicationAllocationBudget["one_subscriber"], one, oneBytes)
	all, _ := publicationAllocations(t, many)
	perSubscriber := (all - one) / (many - 1)
	t.Logf("%.0f allocations for %d subscribers, %.4f per further subscriber", all, many, perSubscriber)
	if perSubscriberAllocations <= 0 {
		t.Fatalf("per-subscriber budget is not set; measured %.4f", perSubscriber)
	}
	if perSubscriber > perSubscriberAllocations {
		t.Fatalf("%.4f allocations per further subscriber, budget is %.4f", perSubscriber, perSubscriberAllocations)
	}
}
