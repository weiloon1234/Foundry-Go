package websockettest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/pubsub"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

func TestPublicationThatFailsBeforeItRunsLeavesNeitherHistoryNorDelivery(t *testing.T) {
	rig := newRig(t, "publish-before", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	rig.f.fail("publish", fault.New(fault.Timeout, "simulated latency"))
	_, err := ws.Publish(t.Context(), rig.hub.hub, rig.orders, int64(1), rig.out, Payload{"fails"})
	if err == nil || ws.NotPublished(err) {
		t.Fatal("an unclassified failure must stay an unknown outcome", err)
	}
	if len(rig.f.retained(rig.scope("1"))) != 0 {
		t.Fatal("a call that did not run left history")
	}
	delivered := rig.publish(1, "works")
	p.expectEvent(t, delivered, false) // nothing was delivered for the failed call
	p.barrier(t, rig.orders.ID(), room("1"))
	if first := rig.f.envelopes(t, "publication")[0]; string(first["prev_rev"]) != "0" {
		t.Fatal("the failed call took a position", first)
	}
}

func TestADefiniteRefusalIsNotPublishedAndALostReplyIsNot(t *testing.T) {
	rig := newRig(t, "publish-refusal", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	refusal := safeerror.NewFault(fault.Conflict, "the namespace holds metadata of another layout")
	rig.f.fail("publish", ws.NotApplied(refusal))
	_, err := ws.Publish(t.Context(), rig.hub.hub, rig.orders, int64(1), rig.out, Payload{"refused"})
	if !ws.NotPublished(err) || !errors.Is(err, fault.Conflict) {
		t.Fatal("a definite refusal was not NotPublished with its class", err)
	}
	// The call ran and appended and published; only the reply was lost.
	rig.f.loseReplies(1)
	_, err = ws.Publish(t.Context(), rig.hub.hub, rig.orders, int64(1), rig.out, Payload{"lost reply"})
	if err == nil || ws.NotPublished(err) {
		t.Fatal("a lost reply must be an unknown outcome", err)
	}
	ids := rig.f.retained(rig.scope("1"))
	if len(ids) != 1 {
		t.Fatal("the call that ran left no history", ids)
	}
	p.expectEvent(t, ids[0], false) // both happened: the subscriber has it
	p.barrier(t, rig.orders.ID(), room("1"))
	late := rig.hub.dial(t, false)
	if answer := late.resume(t, "r", rig.orders.ID(), room("1"), ids[0]); answer.Status != ws.SubscriptionResumed {
		t.Fatal("history and publication disagree", answer.Status)
	}
}

func TestEveryClassOfDefiniteRefusalKeepsItsNotPublishedMarker(t *testing.T) {
	rig := newRig(t, "publish-classes", nil)
	for name, class := range map[string]error{"capacity": ws.CapacityExceeded, "stopping": ws.Stopping, "other": fault.New(fault.Conflict, "refused")} {
		rig.f.fail("publish", ws.NotApplied(class))
		_, err := ws.Publish(t.Context(), rig.hub.hub, rig.orders, int64(1), rig.out, Payload{name})
		if err == nil || !ws.NotPublished(err) {
			t.Fatal("a definite refusal lost its marker: "+name, err)
		}
	}
	// A plain capacity refusal is an unknown outcome: the adapter did not say nothing ran.
	rig.f.fail("publish", ws.CapacityExceeded)
	if _, err := ws.Publish(t.Context(), rig.hub.hub, rig.orders, int64(1), rig.out, Payload{"plain"}); err == nil || ws.NotPublished(err) {
		t.Fatal("an unmarked refusal became definite", err)
	}
	// A context cancelled before the call: nothing ran.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	calls := rig.f.count("publish")
	if _, err := ws.Publish(ctx, rig.hub.hub, rig.orders, int64(1), rig.out, Payload{"cancelled"}); !ws.NotPublished(err) || !errors.Is(err, context.Canceled) || rig.f.count("publish") != calls {
		t.Fatal("a cancelled context was not a definite, unattempted refusal", err)
	}
}

func TestHistoryEnvelopeIsTheTemplateFilledAndEveryRefusalBeforeTheCallIsNotPublished(t *testing.T) {
	rig := newRig(t, "publish-envelope", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	p.expectEvent(t, rig.publish(1, "one"), false)
	p.expectEvent(t, rig.publish(1, "two"), false)
	requests := rig.f.publishRequests()
	if len(requests) != 2 {
		t.Fatal("unexpected publish calls", len(requests))
	}
	template := requests[0].Envelope
	if template.Tail != `,"epoch":"%s","rev":%s,"prev_rev":%s}` || strings.HasSuffix(template.Head, "}") || strings.Contains(template.Head, `"epoch"`) || !strings.HasPrefix(template.Head, `{"v":1,"policy":"`) {
		t.Fatal("the envelope template is not the marshaller's head and the position tail", template)
	}
	if requests[0].Scope != rig.scope("1") || requests[0].Policy != defaultReplay || requests[0].MaxScopes != ws.DefaultMaxHistoryScopes {
		t.Fatal("the request lost its scope, policy or cap", requests[0])
	}
	envelopes := rig.f.envelopes(t, "publication")
	for _, member := range []string{"epoch", "rev", "prev_rev"} {
		if _, present := envelopes[0][member]; !present {
			t.Fatal("history envelope lacks position member", member)
		}
	}
	if string(envelopes[1]["prev_rev"]) != string(envelopes[0]["rev"]) {
		t.Fatal("the second envelope does not continue the first")
	}
	// A frame beyond the channel's byte bound is refused before any adapter call.
	calls := rig.f.count("publish")
	_, err := ws.Publish(t.Context(), rig.hub.hub, rig.orders, int64(1), rig.out, Payload{strings.Repeat("x", 20<<10)})
	if err == nil || !ws.NotPublished(err) || rig.f.count("publish") != calls {
		t.Fatal("an over-bound frame reached the authority or was not NotPublished", err)
	}
}

func TestNamespaceWithoutHistoryKeepsTodaysBehaviour(t *testing.T) {
	f := newFakeCluster(t)
	plain := ws.Public[RoomOwner]("plain-only", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	out := ws.DefineOutgoing(plain, "updated", textContract[Payload]())
	s := serve(t, registry(t, ws.Register(plain, out.Registration())), nil, f, faultConfig("no-history"))
	p := s.dial(t, false)
	if answer := p.subscribe(t, "a", plain.ID(), room("1"), nil); answer.Status != ws.SubscriptionFresh || !answer.Head.IsZero() {
		t.Fatal(answer)
	}
	id, err := ws.Publish(t.Context(), s.hub, plain, int64(1), out, Payload{"x"})
	must(t, err)
	p.expectEvent(t, id, false)
	if answer := s.dial(t, false).resume(t, "r", plain.ID(), room("1"), id); answer.Status != ws.SubscriptionResync {
		t.Fatal(answer.Status)
	}
	if f.count("publish") != 0 || f.count("history") != 0 {
		t.Fatal("a namespace without history used the history calls")
	}
	f.mu.Lock()
	keys := append([]ws.ClusterKey(nil), f.keys...)
	f.mu.Unlock()
	if len(keys) == 0 {
		t.Fatal("no cluster key was observed")
	}
	for _, key := range keys {
		if key.History() {
			t.Fatal("the gate is on for a registry without history")
		}
	}
	envelope := f.envelopes(t, "publication")[0]
	for _, member := range []string{"epoch", "rev", "prev_rev"} {
		if _, present := envelope[member]; present {
			t.Fatal("position member in an envelope without history", member)
		}
	}
	if string(envelope["v"]) != "1" {
		t.Fatal("the envelope version changed", envelope["v"])
	}
	if snapshot := s.hub.Snapshot(); snapshot.Resyncs.NoHistory != 1 || snapshot.Resyncs.Total() != 1 {
		t.Fatal(snapshot.Resyncs)
	}
}

func TestTheGateIsOnExactlyWhenAChannelRetainsReplay(t *testing.T) {
	rig := newRig(t, "gate-on", nil)
	rig.f.mu.Lock()
	keys := append([]ws.ClusterKey(nil), rig.f.keys...)
	rig.f.mu.Unlock()
	if len(keys) == 0 || !keys[0].History() {
		t.Fatal("the gate is off for a registry with history")
	}
	topic, err := pubsub.NewChannel(rig.cluster.Namespace, "realtime", 1, "fanout")
	must(t, err)
	if keys[0].Topic() != topic {
		t.Fatal("the key carries another fan-out topic", keys[0].Topic())
	}
	again, err := ws.NewClusterKey(rig.cluster.Namespace, keys[0].Policy(), keys[0].Limits(), false)
	must(t, err)
	if again.History() || again.Topic() != topic {
		t.Fatal("NewClusterKey did not take the history argument")
	}
}

func TestEvictionsAndRepairsReportedByThePublishingCallAreCounted(t *testing.T) {
	rig := newRig(t, "publish-evictions", func(c *ws.ClusterConfig) { c.MaxHistoryScopes = 2 })
	rig.publish(1, "one")
	rig.publish(2, "two")
	rig.f.mu.Lock()
	rig.f.repair = 1
	rig.f.mu.Unlock()
	rig.publish(3, "three") // a third scope evicts the least recently appended one
	for _, request := range rig.f.publishRequests() {
		if request.MaxScopes != 2 {
			t.Fatal("the cap did not reach the call", request.MaxScopes)
		}
	}
	if len(rig.f.retained(rig.scope("1"))) != 0 || len(rig.f.retained(rig.scope("3"))) != 1 {
		t.Fatal("the fake did not evict the scope the cap names")
	}
	snapshot := rig.hub.hub.Snapshot()
	if snapshot.HistoryEvictions != 1 || snapshot.ScopeRepairs != 1 {
		t.Fatal("evictions and repairs were not counted", snapshot.HistoryEvictions, snapshot.ScopeRepairs)
	}
}

func TestAnInvalidPublishResultIsAnUnknownOutcome(t *testing.T) {
	rig := newRig(t, "publish-invalid", nil)
	broken := &badPublishBackend{fakeCluster: rig.f}
	s := serve(t, rig.registry, nil, broken, rig.cluster)
	for _, result := range []ws.PublishResult{
		{Epoch: "short", Revision: 2, PrevRevision: 1},
		{Epoch: strings.Repeat("a", 32), Revision: 0},
		{Epoch: strings.Repeat("a", 32), Revision: 2, PrevRevision: 2},
		{Epoch: strings.Repeat("a", 32), Revision: 2, Evicted: 2},
		{Epoch: strings.Repeat("0", 32), Revision: 2},
	} {
		broken.result = result
		_, err := ws.Publish(t.Context(), s.hub, rig.orders, int64(1), rig.out, Payload{"x"})
		if err == nil || ws.NotPublished(err) {
			t.Fatal("an invalid result was accepted or called a refusal", result, err)
		}
	}
}

type badPublishBackend struct {
	*fakeCluster
	result ws.PublishResult
}

func (b *badPublishBackend) WebSocketPublish(context.Context, ws.ClusterKey, ws.PublishRequest) (ws.PublishResult, error) {
	return b.result, nil
}

func TestClusterHistoryBudgetUsesTheClusterEstimateAndTheLocalOneStaysLocal(t *testing.T) {
	channel := ws.Public[RoomOwner]("sized", ws.DefineRooms(foundryhttp.IntegerPath[int64]())).WithReplay(ws.ReplayConfig{Messages: 8, Bytes: 32 << 10, TTL: time.Minute})
	r := registry(t, ws.Register(channel))
	f := newFakeCluster(t)
	local := localConfig()
	// 1024 scopes x 37,888 B (cluster) is 37 MiB; x 70,656 B (local) is 69 MiB.
	local.MaxHistoryBytes = 40 << 20
	cluster := faultConfig("budget")
	cluster.MaxHistoryBytes = 40 << 20
	if _, err := ws.New(r, nil, local); err == nil {
		t.Fatal("the local hub did not refuse its own estimate")
	}
	hub, err := ws.NewDistributed(r, nil, local, f, cluster)
	if err != nil {
		t.Fatal("a distributed hub ran the local estimate", err)
	}
	_ = hub.Stop(context.Background())
	publisher, err := ws.NewPublisher(r, local, f, cluster)
	must(t, err)
	must(t, publisher.Close(context.Background()))
	cluster.MaxHistoryBytes = 36 << 20
	_, err = ws.NewDistributed(r, nil, localConfig(), f, cluster)
	if err == nil || !strings.Contains(err.Error(), "`sized`") {
		t.Fatal("the cluster budget did not refuse with the channel named", err)
	}
	if _, err := ws.NewPublisher(r, localConfig(), f, cluster); err == nil {
		t.Fatal("a publisher skipped the cluster budget")
	}
	cluster.MaxHistoryBytes = 40 << 20
	cluster.MaxHistoryScopes = 0
	if cluster.Validate() == nil {
		t.Fatal("a zero scope cap is valid")
	}
	cluster.MaxHistoryScopes = 1024
	cluster.MaxHistoryBytes = 1 << 10
	if cluster.Validate() == nil {
		t.Fatal("a tiny history budget is valid")
	}
}

func TestEnvelopeTemplateFillIsExactlyWhatTheAuthorityPublishes(t *testing.T) {
	rig := newRig(t, "publish-bytes", nil)
	rig.publish(1, "one")
	request := rig.f.publishRequests()[0]
	rig.f.mu.Lock()
	published := rig.f.published[0]
	rig.f.mu.Unlock()
	var envelope map[string]json.RawMessage
	must(t, json.Unmarshal(published, &envelope))
	epoch := strings.Trim(string(envelope["epoch"]), `"`)
	if string(request.Envelope.Fill(epoch, 1, 0)) != string(published) {
		t.Fatal("the template does not reproduce the published envelope")
	}
}
