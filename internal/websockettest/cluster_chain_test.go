package websockettest

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

func TestDroppedEnvelopeGivesOneResyncThenTheNextEventWithoutAnyRead(t *testing.T) {
	rig := newRig(t, "chain-drop", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	first := rig.publish(1, "one")
	p.expectEvent(t, first, false)
	reads := rig.f.count("history")
	rig.f.dropEnvelopes(1)
	rig.publish(1, "lost")
	third := rig.publish(1, "three")
	if frame := p.next(t, ws.ResyncResponse); frame.Channel != rig.orders.ID() || frame.Room == nil || *frame.Room != "1" {
		t.Fatal("resync did not name the subscription", frame)
	}
	p.expectEvent(t, third, false)
	p.barrier(t, rig.orders.ID(), room("1")) // nothing else is queued
	if rig.f.count("history") != reads {
		t.Fatal("a lost frame caused a repair read")
	}
	if resyncs := rig.hub.hub.Snapshot().Resyncs; resyncs.LiveGap != 1 || resyncs.Total() != 1 {
		t.Fatal("live gap was not counted once", resyncs)
	}
}

func TestColdStartFrameIsDeliveredWithoutResync(t *testing.T) {
	rig := newRig(t, "chain-cold", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	p.expectEvent(t, rig.publish(1, "first ever"), false)
	p.expectEvent(t, rig.publish(1, "second"), false)
	// The scope idles past its TTL: the next append starts it again (prev_rev 0).
	rig.f.expire(rig.scope("1"))
	p.expectEvent(t, rig.publish(1, "after the idle"), false)
	p.barrier(t, rig.orders.ID(), room("1"))
	if rig.hub.hub.Snapshot().Resyncs.Total() != 0 {
		t.Fatal("a cold start resynced")
	}
	envelopes := rig.f.envelopes(t, "publication")
	if string(envelopes[0]["prev_rev"]) != "0" || string(envelopes[1]["prev_rev"]) != string(envelopes[0]["rev"]) || string(envelopes[2]["prev_rev"]) != "0" {
		t.Fatal("envelopes did not carry the scope's chain", envelopes)
	}
}

func TestDroppedWholeChannelEnvelopeResyncsEveryRoomOfTheChannel(t *testing.T) {
	rig := newRig(t, "chain-whole", nil)
	inRoomOne, inRoomTwo, wholeChannel := rig.hub.dial(t, false), rig.hub.dial(t, false), rig.hub.dial(t, false)
	other := rig.hub.dial(t, false)
	inRoomOne.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	inRoomTwo.subscribe(t, "b", rig.orders.ID(), room("2"), &zero)
	wholeChannel.subscribe(t, "w", rig.orders.ID(), nil, &zero)
	other.subscribe(t, "p", rig.plain.ID(), room("1"), &zero)
	peers := []*peer{inRoomOne, inRoomTwo, wholeChannel}
	first := rig.broadcast("first")
	for _, p := range peers {
		p.expectEvent(t, first, false)
	}
	rig.f.dropEnvelopes(1)
	rig.broadcast("lost")
	next := rig.broadcast("next")
	for _, p := range peers {
		p.next(t, ws.ResyncResponse)
		p.expectEvent(t, next, false)
	}
	// A room chain that never saw a gap does not resync.
	roomEvent := rig.publish(1, "room")
	inRoomOne.expectEvent(t, roomEvent, false)
	for _, p := range peers {
		p.barrier(t, rig.orders.ID(), map[*peer]*string{inRoomOne: room("1"), inRoomTwo: room("2")}[p])
	}
	other.barrier(t, rig.plain.ID(), room("1")) // a channel without history is untouched
	if rig.hub.hub.Snapshot().Resyncs.LiveGap != 3 {
		t.Fatal("one resync per affected subscription was not counted", rig.hub.hub.Snapshot().Resyncs)
	}
}

func TestUndecodableEnvelopeOfTheRightVersionResyncsEveryHistorySubscription(t *testing.T) {
	rig := newRig(t, "chain-undecodable", nil)
	a, b, plain := rig.hub.dial(t, false), rig.hub.dial(t, false), rig.hub.dial(t, false)
	a.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	b.subscribe(t, "b", rig.orders.ID(), room("2"), &zero)
	plain.subscribe(t, "p", rig.plain.ID(), room("1"), &zero)
	first := rig.publish(1, "one")
	a.expectEvent(t, first, false)
	// An envelope of this version and policy whose frame is no event.
	broken := rig.f.recorded(t, 0)
	reframe(t, broken, func(string) string { return `{}` })
	rig.f.injectEnvelope(t, broken)
	a.next(t, ws.ResyncResponse)
	b.next(t, ws.ResyncResponse)
	waitFor(t, "dropped envelope counted", func() bool { return rig.hub.hub.Snapshot().DroppedEnvelopes == 1 })
	// The chains took the position of their next frame: it is delivered quietly.
	second := rig.publish(1, "two")
	a.expectEvent(t, second, false)
	a.barrier(t, rig.orders.ID(), room("1"))
	b.barrier(t, rig.orders.ID(), room("2"))
	plain.barrier(t, rig.plain.ID(), room("1"))
	if resyncs := rig.hub.hub.Snapshot().Resyncs; resyncs.LiveGap != 2 {
		t.Fatal("failed envelope was not counted per subscription", resyncs)
	}
}

func TestDuplicateStreamMessageIsDeliveredOnceAndGivesOneResync(t *testing.T) {
	rig := newRig(t, "chain-duplicate", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	first := rig.publish(1, "one")
	second := rig.publish(1, "two")
	p.expectEvent(t, first, false)
	p.expectEvent(t, second, false)
	rig.f.injectEnvelope(t, rig.f.recorded(t, 0)) // the same bytes again: same epoch, revision not above the last
	p.next(t, ws.ResyncResponse)                  // the duplicate frame itself is suppressed by id
	// The chain took the duplicate's revision, so the next real frame no longer
	// continues it (rule 4 sets the last revision to the frame's).
	third := rig.publish(1, "three")
	p.next(t, ws.ResyncResponse)
	p.expectEvent(t, third, false)
	p.barrier(t, rig.orders.ID(), room("1"))
	if rig.hub.hub.Snapshot().Resyncs.LiveGap != 2 {
		t.Fatal("duplicate was not delivered once with a resync", rig.hub.hub.Snapshot().Resyncs)
	}
}

func TestEnvelopesOfAnotherVersionOrPolicyAreDroppedAndResetNoChain(t *testing.T) {
	rig := newRig(t, "chain-foreign", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	p.expectEvent(t, rig.publish(1, "one"), false)
	foreign := []func(map[string]json.RawMessage){
		func(e map[string]json.RawMessage) { e["v"] = json.RawMessage(`2`) },
		func(e map[string]json.RawMessage) { e["policy"] = json.RawMessage(`"` + strings.Repeat("0", 64) + `"`) },
		func(e map[string]json.RawMessage) { // this release's envelope around a v0.58 event frame
			reframe(t, e, func(frame string) string { return strings.Replace(frame, `"v":2`, `"v":1`, 1) })
		},
	}
	for i, edit := range foreign {
		envelope := rig.f.recorded(t, 0)
		edit(envelope)
		rig.f.injectEnvelope(t, envelope)
		want := uint64(i + 1)
		waitFor(t, "foreign envelope counted", func() bool { return rig.hub.hub.Snapshot().DroppedEnvelopes == want })
	}
	// Another release's envelope that this release cannot even decode names its
	// version in its first members, as the marshaller writes them.
	rig.f.inject(t, []byte(`{"v":2,"policy":"`+strings.Repeat("0", 64)+`","future":1}`))
	waitFor(t, "undecodable foreign envelope counted", func() bool { return rig.hub.hub.Snapshot().DroppedEnvelopes == uint64(len(foreign))+1 })
	next := rig.publish(1, "two")
	p.expectEvent(t, next, false)
	p.barrier(t, rig.orders.ID(), room("1"))
	if rig.hub.hub.Snapshot().Resyncs.Total() != 0 {
		t.Fatal("an envelope of another release reset a chain")
	}
}

func TestEpochChangeOnALiveStreamGivesOneResync(t *testing.T) {
	rig := newRig(t, "chain-epoch", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	p.expectEvent(t, rig.publish(1, "one"), false)
	rig.f.rotate() // a restart, a changed script or a spurious rotation
	second := rig.publish(1, "two")
	p.next(t, ws.ResyncResponse)
	p.expectEvent(t, second, false)
	p.expectEvent(t, rig.publish(1, "three"), false)
	p.barrier(t, rig.orders.ID(), room("1"))
	if rig.hub.hub.Snapshot().Resyncs.LiveGap != 1 {
		t.Fatal("epoch change was not one resync")
	}
	envelopes := rig.f.envelopes(t, "publication")
	if string(envelopes[0]["epoch"]) == string(envelopes[1]["epoch"]) || string(envelopes[1]["prev_rev"]) != "0" {
		t.Fatal("rotation did not start a new epoch and chain", envelopes)
	}
}

func TestStreamLossClosesSocketsAndAResumeReceivesTheMissedEvents(t *testing.T) {
	rig := newRig(t, "chain-loss", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	first := rig.publish(1, "one")
	p.expectEvent(t, first, false)
	rig.f.fail("check", fault.New(fault.Timeout, "recovering"), fault.New(fault.Timeout, "recovering"))
	rig.f.lose <- struct{}{}
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		t.Fatal("the gapped socket stayed open")
	}
	waitFor(t, "stream down", func() bool { return !rig.hub.hub.Snapshot().Streaming })
	missed := rig.publish(1, "during the gap")
	waitFor(t, "stream restored", func() bool { return rig.hub.hub.Snapshot().Streaming })
	again := rig.hub.dial(t, false)
	answer := again.resume(t, "r", rig.orders.ID(), room("1"), first)
	if answer.Status != ws.SubscriptionResumed || answer.Head != missed {
		t.Fatal("resume after the loss was not proven", answer.Status, answer.Head)
	}
	again.expectEvent(t, missed, true)
	next := rig.publish(1, "after")
	again.expectEvent(t, next, false)
	again.barrier(t, rig.orders.ID(), room("1"))
}

func retainingRig(t *testing.T, suffix string) *historyRig {
	return newRig(t, suffix, func(c *ws.ClusterConfig) { c.RetainConnectionsOnGap = true })
}

func TestRetainedConnectionsReceiveResyncWhenTheStreamIsRestored(t *testing.T) {
	rig := retainingRig(t, "chain-retain")
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	plain := rig.hub.dial(t, false)
	plain.subscribe(t, "p", rig.plain.ID(), room("1"), &zero)
	p.expectEvent(t, rig.publish(1, "one"), false)
	rig.f.fail("check", fault.New(fault.Timeout, "recovering"))
	rig.f.lose <- struct{}{}
	waitFor(t, "stream down", func() bool { return !rig.hub.hub.Snapshot().Streaming })
	rig.publish(1, "during the gap")
	waitFor(t, "stream restored", func() bool { return rig.hub.hub.Snapshot().Streaming })
	p.next(t, ws.ResyncResponse)
	// Each chain anchors at its next frame: no second resync.
	next := rig.publish(1, "after")
	p.expectEvent(t, next, false)
	p.barrier(t, rig.orders.ID(), room("1"))
	plain.barrier(t, rig.plain.ID(), room("1"))
	if resyncs := rig.hub.hub.Snapshot().Resyncs; resyncs.StreamGap != 1 || resyncs.Total() != 1 {
		t.Fatal("restoring the stream was not one stream-gap resync", resyncs)
	}
	if rig.hub.hub.Snapshot().Connections != 2 {
		t.Fatal("retained connections were closed")
	}
}

func TestPendingSubscriptionAcrossAStreamLossAnswersResync(t *testing.T) {
	rig := retainingRig(t, "chain-pending-loss")
	p := rig.hub.dial(t, false)
	gate := rig.f.hold("history", false)
	p.send(t, ws.Request{Action: ws.Subscribe, ID: "a", Channel: rig.orders.ID(), Room: room("1")})
	<-gate.reached
	rig.f.lose <- struct{}{}
	waitFor(t, "stream restored", func() bool { s := rig.hub.hub.Snapshot(); return s.Streaming && s.Resubscriptions == 1 })
	gate.release()
	answer := p.next(t, ws.Subscribed)
	if answer.Status != ws.SubscriptionResync {
		t.Fatal("a handoff across a stream loss was not a resync", answer.Status)
	}
	p.expectEvent(t, rig.publish(1, "after"), false)
	p.barrier(t, rig.orders.ID(), room("1"))
	if resyncs := rig.hub.hub.Snapshot().Resyncs; resyncs.StreamGap != 1 || resyncs.Total() != 1 {
		t.Fatal("handoff across a loss was not a stream-gap resync", resyncs)
	}
}

func TestSubscribeToAHistoryChannelWhileTheStreamIsDownIsUnavailable(t *testing.T) {
	rig := retainingRig(t, "chain-down")
	p := rig.hub.dial(t, false)
	rig.f.fail("check", slicesOfTimeouts(40)...)
	rig.f.lose <- struct{}{}
	waitFor(t, "stream down", func() bool { return !rig.hub.hub.Snapshot().Streaming })
	reads, joins := rig.f.count("history"), rig.f.count("join")
	p.send(t, ws.Request{Action: ws.Subscribe, ID: "a", Channel: rig.orders.ID(), Room: room("1")})
	if code := p.next(t, ws.ErrorResponse).Code; code != ws.Unavailable {
		t.Fatal("subscribe during a stream loss was not unavailable", code)
	}
	if rig.f.count("history") != reads || rig.f.count("join") != joins {
		t.Fatal("a refused subscribe reached the authority")
	}
	// A channel without history needs no joined read and still subscribes.
	p.subscribe(t, "p", rig.plain.ID(), room("1"), &zero)
}

func slicesOfTimeouts(n int) []error {
	errs := make([]error, n)
	for i := range errs {
		errs[i] = fault.New(fault.Timeout, "recovering")
	}
	return errs
}

func TestHandoffRejectsAPendingFrameOfAnotherEpoch(t *testing.T) {
	rig := newRig(t, "handoff-epoch", nil)
	p := rig.hub.dial(t, false)
	rig.publish(1, "established")
	gate := rig.f.hold("history", true)
	p.send(t, ws.Request{Action: ws.Subscribe, ID: "a", Channel: rig.orders.ID(), Room: room("1"), Replay: &zero})
	<-gate.reached
	rig.publish(1, "same epoch")
	rig.settle()
	rig.f.rotate()
	rig.publish(1, "new epoch")
	rig.settle()
	gate.release()
	if answer := p.next(t, ws.Subscribed); answer.Status != ws.SubscriptionResync || answer.Head.IsZero() {
		t.Fatal("a pending frame of another epoch was not a resync with the read's head", answer.Status)
	}
	// No event was delivered; the chain anchored at the last buffered frame.
	next := rig.publish(1, "live")
	p.expectEvent(t, next, false)
	p.barrier(t, rig.orders.ID(), room("1"))
	if rig.hub.hub.Snapshot().Resyncs.LiveGap != 1 {
		t.Fatal("epoch mismatch at the handoff was not a live gap")
	}
}

func TestHandoffDropsFramesTheReadCoversAndDeliversEachEventOnce(t *testing.T) {
	rig := newRig(t, "handoff-covered", nil)
	p := rig.hub.dial(t, false)
	first := rig.publish(1, "before")
	gate := rig.f.hold("history", false)
	p.send(t, ws.Request{Action: ws.Subscribe, ID: "a", Channel: rig.orders.ID(), Room: room("1")})
	<-gate.reached
	second := rig.publish(1, "during the admission")
	rig.settle()
	gate.release()
	if answer := p.next(t, ws.Subscribed); answer.Status != ws.SubscriptionFresh || answer.Head != second {
		t.Fatal("covered handoff did not stay fresh", answer.Status)
	}
	p.expectEvent(t, first, true)
	p.expectEvent(t, second, true) // replayed by the read; its buffered live copy was dropped
	third := rig.publish(1, "live")
	p.expectEvent(t, third, false)
	p.barrier(t, rig.orders.ID(), room("1"))
	if rig.hub.hub.Snapshot().Resyncs.Total() != 0 {
		t.Fatal("a covered frame caused a resync")
	}
}

func TestHandoffGapInTheChainResyncsAndDeliversNothing(t *testing.T) {
	rig := newRig(t, "handoff-gap", nil)
	p := rig.hub.dial(t, false)
	rig.publish(1, "before")
	gate := rig.f.hold("history", true)
	p.send(t, ws.Request{Action: ws.Subscribe, ID: "a", Channel: rig.orders.ID(), Room: room("1")})
	<-gate.reached
	rig.f.dropEnvelopes(1)
	rig.publish(1, "lost")
	rig.publish(1, "buffered after the gap")
	rig.settle()
	gate.release()
	if answer := p.next(t, ws.Subscribed); answer.Status != ws.SubscriptionResync {
		t.Fatal("a gap at the handoff was not a resync", answer.Status)
	}
	next := rig.publish(1, "live")
	p.expectEvent(t, next, false) // the chain anchored at the last buffered frame
	p.barrier(t, rig.orders.ID(), room("1"))
	if resyncs := rig.hub.hub.Snapshot().Resyncs; resyncs.LiveGap != 1 || resyncs.Total() != 1 {
		t.Fatal("handoff gap was not counted as one live gap", resyncs)
	}
}

func TestHandoffWithAnEmptyReadEpochChainsTheFirstFrameFromZero(t *testing.T) {
	rig := newRig(t, "handoff-empty", nil)
	p := rig.hub.dial(t, false)
	gate := rig.f.hold("history", true)
	p.send(t, ws.Request{Action: ws.Subscribe, ID: "a", Channel: rig.orders.ID(), Room: room("1")})
	<-gate.reached
	first := rig.publish(1, "first ever")
	second := rig.publish(1, "second")
	rig.settle()
	gate.release()
	if answer := p.next(t, ws.Subscribed); answer.Status != ws.SubscriptionFresh || !answer.Head.IsZero() {
		t.Fatal("a read that saw no history was not fresh without head", answer.Status)
	}
	p.expectEvent(t, first, false)
	p.expectEvent(t, second, false)
	p.barrier(t, rig.orders.ID(), room("1"))
	if rig.hub.hub.Snapshot().Resyncs.Total() != 0 {
		t.Fatal("an empty read epoch resynced")
	}
}

func TestConnectionActiveOnOneRoomBuffersABroadcastForItsPendingRoomAndDeliversItOnce(t *testing.T) {
	rig := newRig(t, "handoff-two-keys", nil)
	p := rig.hub.dial(t, false)
	p.subscribe(t, "a", rig.orders.ID(), room("1"), &zero)
	gate := rig.f.hold("history", true)
	p.send(t, ws.Request{Action: ws.Subscribe, ID: "b", Channel: rig.orders.ID(), Room: room("2"), Replay: &zero})
	<-gate.reached
	id := rig.broadcast("both rooms")
	p.expectEvent(t, id, false) // live through the active room
	rig.settle()
	gate.release()
	answer := p.next(t, ws.Subscribed)
	if answer.Status != ws.SubscriptionFresh {
		t.Fatal("the pending room did not verify its buffered broadcast", answer.Status)
	}
	p.barrier(t, rig.orders.ID(), room("2")) // the buffered copy was suppressed: nothing else queued
}

func TestExceptConnectionStillExcludesLiveDeliveryButHistoryKeepsTheEvent(t *testing.T) {
	rig := newRig(t, "chain-except", nil)
	incoming := ws.DefineIncoming(rig.orders, "relay", textContract[Payload]())
	registry := registry(t, ws.Register(rig.orders, rig.out.Registration(), incoming.RelayToOthers(rig.out)))
	rig.registry = registry
	hub := rig.serveAnother()
	rig.hub = hub
	sender, receiver := hub.dial(t, false), hub.dial(t, false)
	sender.subscribe(t, "s", rig.orders.ID(), room("1"), &zero)
	receiver.subscribe(t, "r", rig.orders.ID(), room("1"), &zero)
	before := rig.publish(1, "before")
	sender.expectEvent(t, before, false)
	receiver.expectEvent(t, before, false)
	sender.send(t, ws.Request{Action: ws.Message, ID: "relay", Channel: rig.orders.ID(), Room: room("1"), Event: "relay", Payload: payload("hello")})
	relayed := receiver.next(t, ws.EventResponse)
	sender.next(t, ws.Acknowledged)
	sender.barrier(t, rig.orders.ID(), room("1")) // the sender never saw its own event live
	answer := sender.resume(t, "again", rig.orders.ID(), room("1"), before)
	if answer.Status != ws.SubscriptionResumed {
		t.Fatal("the sender could not resume", answer.Status)
	}
	sender.expectEvent(t, relayed.MessageID, true) // history keeps no exclusion
}

func TestResumeIsProvenAcrossInstancesAndEveryUnprovableCaseAnswersResync(t *testing.T) {
	rig := newRig(t, "chain-resume", nil)
	second := rig.serveAnother()
	e1, e2, e3 := rig.publish(1, "one"), rig.publish(1, "two"), rig.publish(1, "three")
	p := second.dial(t, false)
	answer := p.resume(t, "r", rig.orders.ID(), room("1"), e1)
	if answer.Status != ws.SubscriptionResumed || answer.Head != e3 {
		t.Fatal("resume was not proven on another instance", answer.Status, answer.Head)
	}
	p.expectEvent(t, e2, true)
	p.expectEvent(t, e3, true)
	e4 := rig.publish(1, "live")
	p.expectEvent(t, e4, false)
	p.barrier(t, rig.orders.ID(), room("1"))
	q := second.dial(t, false)
	if answer := q.resume(t, "unknown", rig.orders.ID(), room("1"), newMessageID(t)); answer.Status != ws.SubscriptionResync || !answer.Head.IsZero() == false {
		t.Fatal("an unknown id did not answer resync with the scope's head", answer.Status)
	}
	if answer := q.resume(t, "other-room", rig.orders.ID(), room("2"), e1); answer.Status != ws.SubscriptionResync || !answer.Head.IsZero() {
		t.Fatal("a position of another room did not answer resync without head", answer.Status)
	}
	// A broadcast after the position makes a room resume a resync; a whole-channel resume is unaffected.
	broadcast := rig.broadcast("all")
	roomEvent := rig.publish(1, "after the broadcast")
	r := second.dial(t, false)
	if answer := r.resume(t, "behind-broadcast", rig.orders.ID(), room("1"), e4); answer.Status != ws.SubscriptionResync {
		t.Fatal("a broadcast after the position was not a resync", answer.Status)
	}
	if answer := r.resume(t, "after-broadcast", rig.orders.ID(), room("3"), roomEvent); answer.Status != ws.SubscriptionResync {
		t.Fatal("a position of another scope was accepted", answer.Status)
	}
	whole := second.dial(t, false)
	if answer := whole.resume(t, "whole", rig.orders.ID(), nil, broadcast); answer.Status != ws.SubscriptionResumed {
		t.Fatal("a whole-channel resume at the newest broadcast was not resumed", answer.Status)
	}
	// A channel without history never proves a position.
	plain := second.dial(t, false)
	if answer := plain.resume(t, "plain", rig.plain.ID(), room("1"), e1); answer.Status != ws.SubscriptionResync {
		t.Fatal("a channel without history answered something but resync", answer.Status)
	}
	snapshot := second.hub.Snapshot()
	if snapshot.Resumed != 2 || snapshot.ResumeReplayed != 2 || snapshot.Resyncs.NotRetained != 3 || snapshot.Resyncs.Broadcast != 1 || snapshot.Resyncs.NoHistory != 1 {
		t.Fatal("resume counters differ from the outcomes", snapshot.Resumed, snapshot.ResumeReplayed, snapshot.Resyncs)
	}
}

func TestAnAdapterAnswerThatContradictsItsRequestIsRefused(t *testing.T) {
	rig := newRig(t, "chain-contradiction", nil)
	rig.publish(1, "one")
	liar := &lyingHistory{fakeCluster: rig.f}
	hub := serve(t, rig.registry, nil, liar, rig.cluster)
	p := hub.dial(t, false)
	for _, lie := range []func(*ws.HistoryResult){
		func(r *ws.HistoryResult) { r.Epoch = "not hex" },
		func(r *ws.HistoryResult) { r.Verdict = ws.ResumeAccepted }, // a fresh read cannot accept a position
		func(r *ws.HistoryResult) { r.ScopeRevision = 0 },           // head without a revision
		func(r *ws.HistoryResult) { r.Entries = append(r.Entries, r.Entries...) },
	} {
		liar.lie = lie
		p.send(t, ws.Request{Action: ws.Subscribe, ID: "a", Channel: rig.orders.ID(), Room: room("1")})
		if code := p.next(t, ws.ErrorResponse).Code; code != ws.Unavailable {
			t.Fatal("a contradictory history answer was accepted", code)
		}
	}
	liar.lie = nil
	if answer := p.subscribe(t, "honest", rig.orders.ID(), room("1"), nil); answer.Status != ws.SubscriptionFresh {
		t.Fatal(answer.Status)
	}
}

type lyingHistory struct {
	*fakeCluster
	lie func(*ws.HistoryResult)
}

func (l *lyingHistory) WebSocketHistory(ctx context.Context, key ws.ClusterKey, request ws.HistoryRequest) (ws.HistoryResult, error) {
	result, err := l.fakeCluster.WebSocketHistory(ctx, key, request)
	if l.lie != nil {
		l.lie(&result)
	}
	return result, err
}
