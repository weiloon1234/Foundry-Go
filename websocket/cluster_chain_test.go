package websocket

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
)

const (
	epochA = "0123456789abcdef0123456789abcdef"
	epochB = "fedcba9876543210fedcba9876543210"
)

func TestValidEpochIsThirtyTwoLowercaseHexDigitsAndNotZero(t *testing.T) {
	for epoch, want := range map[string]bool{
		epochA: true, "": false, strings.Repeat("0", 32): false, strings.Repeat("a", 31): false, strings.Repeat("a", 33): false,
		strings.ToUpper(epochA): false, strings.Repeat("g", 32): false,
	} {
		if validEpoch(epoch) != want {
			t.Fatal("epoch validity changed", epoch)
		}
	}
}

func publicationEnvelope(t *testing.T, edit func(map[string]any)) []byte {
	t.Helper()
	id, err := model.NewIDAt[Publication](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	instance, err := model.NewIDAt[Instance](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	frame, err := json.Marshal(Response{Version: ProtocolVersion, Type: EventResponse, Channel: "chat", Event: "updated", MessageID: id, Payload: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(clusterEnvelope{Version: clusterEnvelopeVersion, Policy: strings.Repeat("a", 64), Instance: instance, Kind: clusterPublication, Frame: frame})
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	edit(envelope)
	data, err = json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestEnvelopePositionMembersAreValidOnlyTogether(t *testing.T) {
	position := func(epoch any, rev, prev any) func(map[string]any) {
		return func(m map[string]any) {
			if epoch != nil {
				m["epoch"] = epoch
			}
			if rev != nil {
				m["rev"] = rev
			}
			if prev != nil {
				m["prev_rev"] = prev
			}
		}
	}
	valid := []func(map[string]any){position(nil, nil, nil), position(epochA, 5, 0), position(epochA, 5, 4)}
	for _, edit := range valid {
		if _, err := decodeEnvelope(publicationEnvelope(t, edit), 1<<16); err != nil {
			t.Fatal("valid envelope refused", err)
		}
	}
	positioned, err := decodeEnvelope(publicationEnvelope(t, position(epochA, 5, 4)), 1<<16)
	if err != nil || !positioned.positioned || positioned.position() != (framePosition{epoch: epochA, rev: 5, prev: 4}) {
		t.Fatal("position was not decoded", positioned, err)
	}
	if plain, err := decodeEnvelope(publicationEnvelope(t, position(nil, nil, nil)), 1<<16); err != nil || plain.positioned {
		t.Fatal("an envelope without position became positioned")
	}
	for name, edit := range map[string]func(map[string]any){
		"epoch alone":    position(epochA, nil, nil),
		"rev alone":      position(nil, 5, nil),
		"no prev":        position(epochA, 5, nil),
		"no epoch":       position(nil, 5, 4),
		"zero epoch":     position(strings.Repeat("0", 32), 5, 4),
		"short epoch":    position("abc", 5, 4),
		"zero rev":       position(epochA, 0, 0),
		"prev equals":    position(epochA, 5, 5),
		"prev above":     position(epochA, 5, 6),
		"rev too large":  position(epochA, float64(1<<53), 0),
		"epoch a number": position(5, 5, 4),
	} {
		if _, err := decodeEnvelope(publicationEnvelope(t, edit), 1<<16); err == nil {
			t.Fatal("invalid position accepted: " + name)
		}
	}
}

func TestEnvelopeOfAnotherReleaseIsRecognisedFromItsFirstMembers(t *testing.T) {
	policy := strings.Repeat("a", 64)
	for name, tc := range map[string]struct {
		envelope clusterEnvelope
		foreign  bool
	}{
		"same":           {clusterEnvelope{Version: clusterEnvelopeVersion, Policy: policy}, false},
		"other version":  {clusterEnvelope{Version: 2, Policy: policy}, true},
		"other policy":   {clusterEnvelope{Version: clusterEnvelopeVersion, Policy: strings.Repeat("b", 64)}, true},
		"nothing known":  {clusterEnvelope{}, false},
		"version absent": {clusterEnvelope{Policy: policy}, false},
	} {
		if tc.envelope.foreign(policy) != tc.foreign {
			t.Fatal("foreign classification changed: " + name)
		}
	}
}

func TestEventFrameOfAnotherProtocolVersionIsTheForeignFrameError(t *testing.T) {
	id, err := model.NewIDAt[Publication](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	frame := func(version int) []byte {
		data, err := json.Marshal(Response{Version: version, Type: EventResponse, Channel: "chat", Event: "updated", MessageID: id, Payload: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if _, err := DecodePublication(frame(ProtocolVersion), 4096); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodePublication(frame(1), 4096); err != errFrameVersion {
		t.Fatal("a v0.58 frame is not the foreign-version error", err)
	}
	if _, err := DecodePublication([]byte(`{"type":"event"}`), 4096); err == nil || err == errFrameVersion {
		t.Fatal("a frame without a version must be invalid, not foreign", err)
	}
}

func chainHub() *Hub {
	return &Hub{chains: map[subscriptionKey]*chainState{}, subscribers: map[subscriptionKey]map[*connectionState]struct{}{}, channelKeys: map[ChannelID]map[subscriptionKey]struct{}{},
		pendingSubscribers: map[subscriptionKey]map[*connectionState]*pendingSubscription{}}
}

func roomResponse(channel ChannelID, roomText string) Response {
	response := Response{Channel: channel}
	if roomText != "" {
		response.Room = &roomText
	}
	return response
}

func TestChainRulesFollowTheDesignInOrder(t *testing.T) {
	key := subscriptionKey{channel: "orders", room: "1", hasRoom: true}
	response := roomResponse("orders", "1")
	steps := []struct {
		name     string
		position framePosition
		want     chainState
		resync   bool
	}{
		{"first frame anchors", framePosition{epochA, 5, 0}, chainState{epochA, 5, true}, false},
		{"continues", framePosition{epochA, 6, 5}, chainState{epochA, 6, true}, false},
		{"cold start inside a chain", framePosition{epochA, 7, 0}, chainState{epochA, 7, true}, false},
		{"lost frame", framePosition{epochA, 9, 8}, chainState{epochA, 9, true}, true},
		{"same revision again", framePosition{epochA, 9, 8}, chainState{epochA, 9, false}, true},
		{"next frame re-anchors without a second resync", framePosition{epochA, 10, 9}, chainState{epochA, 10, true}, false},
		{"older revision", framePosition{epochA, 4, 3}, chainState{epochA, 10, false}, true},
		{"next frame re-anchors again", framePosition{epochA, 11, 10}, chainState{epochA, 11, true}, false},
		{"epoch change", framePosition{epochB, 1, 0}, chainState{epochB, 1, true}, true},
	}
	h := chainHub()
	h.chains[key] = &chainState{}
	pending := &pendingSubscription{}
	h.pendingSubscribers[key] = map[*connectionState]*pendingSubscription{{}: pending}
	for _, step := range steps {
		pending.lost = false
		h.checkChainLocked(response, step.position)
		if *h.chains[key] != step.want || pending.lost != step.resync {
			t.Fatal(step.name, *h.chains[key], pending.lost)
		}
	}
	// A chain nobody follows is not tracked by a frame.
	h.checkChainLocked(roomResponse("orders", "2"), framePosition{epochA, 1, 0})
	if len(h.chains) != 1 {
		t.Fatal("a frame created a chain")
	}
	// An unanchored chain takes the position of the next frame, even a gap.
	h.unanchorChainsLocked()
	pending.lost = false
	h.checkChainLocked(response, framePosition{epochA, 50, 40})
	if *h.chains[key] != (chainState{epochA, 50, true}) || pending.lost {
		t.Fatal("an unanchored chain did not anchor quietly", *h.chains[key])
	}
}

func TestAGapFlagsOnlyThePendingSubscriptionsItAffects(t *testing.T) {
	h := chainHub()
	room1 := subscriptionKey{channel: "orders", room: "1", hasRoom: true}
	room2 := subscriptionKey{channel: "orders", room: "2", hasRoom: true}
	whole := subscriptionKey{channel: "orders"}
	other := subscriptionKey{channel: "other", room: "1", hasRoom: true}
	flags := map[subscriptionKey]*pendingSubscription{}
	for _, key := range []subscriptionKey{room1, room2, whole, other} {
		flags[key] = &pendingSubscription{}
		h.pendingSubscribers[key] = map[*connectionState]*pendingSubscription{{}: flags[key]}
	}
	assertFlagged := func(name string, want ...subscriptionKey) {
		t.Helper()
		for key, pending := range flags {
			expected := false
			for _, w := range want {
				expected = expected || w == key
			}
			if pending.lost != expected {
				t.Fatal(name, key, pending.lost)
			}
			pending.lost = false
		}
	}
	h.resyncChainLocked(room1, resyncLiveGap)
	assertFlagged("room chain", room1)
	h.resyncChainLocked(whole, resyncLiveGap)
	assertFlagged("whole chain", room1, room2, whole)
}

func TestHandoffVerificationRules(t *testing.T) {
	key := subscriptionKey{channel: "orders", room: "1", hasRoom: true}
	whole := subscriptionKey{channel: "orders"}
	h := &Hub{cluster: &clusterState{streamGeneration: 3}}
	frame := func(roomText string, epoch string, rev, prev uint64) historyFrame {
		return historyFrame{response: roomResponse("orders", roomText), data: []byte(`{}`), position: framePosition{epoch, rev, prev}}
	}
	read := clusterRead{epoch: epochA, scopeRev: 10, wholeRev: 7}
	cases := []struct {
		name    string
		read    clusterRead
		pending pendingSubscription
		ok      bool
		reason  resyncReason
		kept    []uint64
	}{
		{"nothing pending", read, pendingSubscription{generation: 3}, true, 0, nil},
		{"covered frames are dropped", read, pendingSubscription{generation: 3, frames: []historyFrame{frame("1", epochA, 9, 8), frame("1", epochA, 10, 9), frame("", epochA, 7, 6)}}, true, 0, nil},
		{"the first uncovered frame chains from the head", read, pendingSubscription{generation: 3, frames: []historyFrame{frame("1", epochA, 10, 9), frame("1", epochA, 12, 10), frame("1", epochA, 13, 12)}}, true, 0, []uint64{12, 13}},
		{"a cold start frame chains", read, pendingSubscription{generation: 3, frames: []historyFrame{frame("1", epochA, 12, 0)}}, true, 0, []uint64{12}},
		{"the whole chain is verified apart from the room's", read, pendingSubscription{generation: 3, frames: []historyFrame{frame("", epochA, 8, 7), frame("1", epochA, 11, 10), frame("", epochA, 12, 8)}}, true, 0, []uint64{8, 11, 12}},
		{"a gap after the head", read, pendingSubscription{generation: 3, frames: []historyFrame{frame("1", epochA, 12, 11)}}, false, resyncLiveGap, nil},
		{"a gap between frames", read, pendingSubscription{generation: 3, frames: []historyFrame{frame("1", epochA, 11, 10), frame("1", epochA, 13, 12)}}, false, resyncLiveGap, nil},
		{"a gap in the whole chain", read, pendingSubscription{generation: 3, frames: []historyFrame{frame("", epochA, 9, 8)}}, false, resyncLiveGap, nil},
		{"another epoch", read, pendingSubscription{generation: 3, frames: []historyFrame{frame("1", epochB, 11, 0)}}, false, resyncLiveGap, nil},
		{"a gap flagged since the reservation", read, pendingSubscription{generation: 3, lost: true}, false, resyncLiveGap, nil},
		{"a stream lost since the reservation", read, pendingSubscription{generation: 2}, false, resyncStreamGap, nil},
		{"a stream gap wins over a flagged one", read, pendingSubscription{generation: 2, lost: true}, false, resyncStreamGap, nil},
		{"an empty read epoch chains from zero", clusterRead{}, pendingSubscription{generation: 3, frames: []historyFrame{frame("1", epochB, 4, 0), frame("1", epochB, 5, 4)}}, true, 0, []uint64{4, 5}},
		{"an empty read epoch refuses a gap", clusterRead{}, pendingSubscription{generation: 3, frames: []historyFrame{frame("1", epochB, 5, 4)}}, false, resyncLiveGap, nil},
		{"an empty read epoch refuses two epochs", clusterRead{}, pendingSubscription{generation: 3, frames: []historyFrame{frame("1", epochB, 4, 0), frame("1", epochA, 5, 0)}}, false, resyncLiveGap, nil},
	}
	for _, tc := range cases {
		result := h.verifyHandoffLocked(key, tc.read, &tc.pending)
		if result.ok != tc.ok || (!tc.ok && result.reason != tc.reason) {
			t.Fatal(tc.name, result)
		}
		var got []uint64
		for _, kept := range result.frames {
			got = append(got, kept.position.rev)
		}
		if len(got) != len(tc.kept) {
			t.Fatal(tc.name, "kept", got)
		}
		for i := range got {
			if got[i] != tc.kept[i] {
				t.Fatal(tc.name, "kept", got)
			}
		}
	}
	// A whole-channel subscription has only its own chain.
	whole2 := h.verifyHandoffLocked(whole, clusterRead{epoch: epochA, scopeRev: 7, wholeRev: 7}, &pendingSubscription{generation: 3, frames: []historyFrame{frame("", epochA, 8, 7)}})
	if !whole2.ok || len(whole2.frames) != 1 {
		t.Fatal("whole-channel handoff failed", whole2)
	}
}

func TestAnchoringKeepsFollowedChainsAndAnchorsTheOthersAtTheLastFrame(t *testing.T) {
	h := chainHub()
	key := subscriptionKey{channel: "orders", room: "1", hasRoom: true}
	whole := subscriptionKey{channel: "orders"}
	h.chains[whole] = &chainState{epoch: epochB, lastRev: 99, anchored: true} // followed by another subscription
	read := clusterRead{epoch: epochA, scopeRev: 10, wholeRev: 7}
	frames := []historyFrame{{response: roomResponse("orders", "1"), position: framePosition{epochA, 12, 10}}, {response: roomResponse("orders", "1"), position: framePosition{epochA, 14, 12}}}
	h.anchorChainsLocked(key, read, frames)
	if *h.chains[key] != (chainState{epochA, 14, true}) {
		t.Fatal("the room chain did not anchor at its last frame", *h.chains[key])
	}
	if *h.chains[whole] != (chainState{epochB, 99, true}) {
		t.Fatal("a followed chain was re-anchored", *h.chains[whole])
	}
	// No later frame: anchored at the read's head; no read epoch and no frame: unanchored.
	other := subscriptionKey{channel: "orders", room: "2", hasRoom: true}
	h.anchorChainsLocked(other, read, nil)
	if *h.chains[other] != (chainState{epochA, 10, true}) {
		t.Fatal("a chain without later frames did not anchor at the head", *h.chains[other])
	}
	third := subscriptionKey{channel: "orders", room: "3", hasRoom: true}
	delete(h.chains, whole)
	h.anchorChainsLocked(third, clusterRead{}, nil)
	if h.chains[third].anchored || h.chains[whole].anchored {
		t.Fatal("a read that saw no history anchored a chain")
	}
	// A frame covered by the head does not lower the anchor.
	covered := []historyFrame{{response: roomResponse("orders", "4"), position: framePosition{epochA, 9, 8}}}
	four := subscriptionKey{channel: "orders", room: "4", hasRoom: true}
	h.anchorChainsLocked(four, read, covered)
	if h.chains[four].lastRev != 10 {
		t.Fatal("a covered frame lowered the anchor", *h.chains[four])
	}
}

func TestNotAppliedMarksADefiniteRefusalAndKeepsItsCause(t *testing.T) {
	cause := PolicyConflict
	refused := NotApplied(cause)
	if !NotPublished(refused) || !errorsIs(refused, cause) {
		t.Fatal("NotApplied lost NotPublished or the cause")
	}
	if NotPublished(cause) || NotApplied(nil) != nil {
		t.Fatal("an ordinary error became NotPublished, or nil was wrapped")
	}
}

func TestClusterKeyCarriesTheGateAndTheTopic(t *testing.T) {
	ns := testNamespace()
	limits := ClusterLimits{Connections: 8, ConnectionsPerSubject: 2, Subscriptions: 4, PresenceMembers: 4, MemberBytes: 64, FrameBytes: 8192, ConnectionTTL: time.Second, Retention: 2 * time.Second}
	for _, history := range []bool{true, false} {
		key, err := NewClusterKey(ns, strings.Repeat("a", 64), limits, history)
		if err != nil || key.History() != history {
			t.Fatal("the gate did not travel in the key", history, err)
		}
		topic, err := clusterTopic(ns)
		if err != nil || key.Topic() != topic {
			t.Fatal("the key carries another topic", err)
		}
	}
	if _, err := NewClusterKey(ns, "not a digest", limits, true); err == nil {
		t.Fatal("an invalid policy fingerprint was accepted")
	}
}

func TestClusterScopeEstimateIsTheFrameBytesPlusBookkeeping(t *testing.T) {
	if got := clusterScopeBytes(ReplayConfig{Messages: 8, Bytes: 32 << 10}); got != 37888 {
		t.Fatal("cluster estimate changed", got)
	}
	if got := clusterScopeBytes(ReplayConfig{Messages: 100, Bytes: 256 << 10}); got != 314368 {
		t.Fatal("cluster estimate changed", got)
	}
}

func errorsIs(err, target error) bool { return errors.Is(err, target) }

func testNamespace() keyspace.Namespace {
	return keyspace.Namespace{Application: "chains", Environment: "test"}
}
