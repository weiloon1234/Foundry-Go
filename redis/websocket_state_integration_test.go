package redis

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/model"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

func websocketAuthority(t *testing.T) (*Client, *WebSocketBackend, ws.ClusterKey, func(string)) {
	t.Helper()
	client, namespace, track := integrationAddresses(t, nil)
	backend, err := NewWebSocketBackend(client)
	if err != nil {
		t.Fatal(err)
	}
	limits := ws.ClusterLimits{Connections: 3, ConnectionsPerSubject: 2, Subscriptions: 4, PresenceMembers: 4, MemberBytes: 128, FrameBytes: 8192, ConnectionTTL: 200 * time.Millisecond, Retention: 2 * time.Second}
	key, err := ws.NewClusterKey(namespace, strings.Repeat("a", 64), limits, false)
	if err != nil {
		t.Fatal(err)
	}
	track(key.String() + ":metadata")
	track(key.String() + ":connections")
	return client, backend, key, track
}
func websocketID[T any](t *testing.T) model.ID[T] {
	t.Helper()
	id, err := model.NewIDAt[T](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func websocketOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRedisWebSocketLeaseExpiryDoesNotResurrectOrDeleteForeignOwner(t *testing.T) {
	_, backend, key, track := websocketAuthority(t)
	ctx := t.Context()
	instance, foreign := websocketID[ws.Instance](t), websocketID[ws.Instance](t)
	one, two, three := websocketID[ws.Connection](t), websocketID[ws.Connection](t), websocketID[ws.Connection](t)
	subject := ws.MemberID(strings.Repeat("b", 64))
	scope := ws.Scope{Channel: "members", Room: "1", HasRoom: true}
	data := json.RawMessage(`{"integer":9007199254740993,"decimal":"123.4500"}`)
	membership := ws.ClusterMembership{Scope: scope, Subject: subject, Presence: true, Data: data}
	for _, id := range []ws.ConnectionID{one, two, three} {
		track(key.String() + ":connection:" + id.String())
		websocketOK(t, backend.WebSocketOpen(ctx, key, instance, id))
	}
	track(key.String() + ":subject:" + string(subject))
	track(key.String() + ":presence:" + scope.Hash() + ":leases")
	track(key.String() + ":presence:" + scope.Hash() + ":data")
	initial, err := backend.WebSocketJoin(ctx, key, instance, one, membership)
	websocketOK(t, err)
	second, err := backend.WebSocketJoin(ctx, key, instance, two, membership)
	websocketOK(t, err)
	if len(second.Members) != 1 || second.Members[0].Connections != 2 || !bytes.Equal(second.Members[0].Data, data) || second.Revision <= initial.Revision {
		t.Fatal("authority rounded DTO or miscounted tabs")
	}
	if _, err := backend.WebSocketJoin(ctx, key, instance, three, membership); !errors.Is(err, ws.CapacityExceeded) {
		t.Fatal("subject quota bypass", err)
	}
	if err := backend.WebSocketClose(ctx, key, foreign, one); !errors.Is(err, ws.Stopping) {
		t.Fatal("foreign owner closed connection", err)
	}
	websocketOK(t, backend.WebSocketLeave(ctx, key, instance, one, scope))
	remaining, err := backend.WebSocketMembers(ctx, key, scope)
	websocketOK(t, err)
	if len(remaining.Members) != 1 || remaining.Members[0].Connections != 1 {
		t.Fatal("first tab removed subject")
	}
	// Simulated process loss: no Close or Touch for the remaining lease.
	time.Sleep(250 * time.Millisecond)
	expired, err := backend.WebSocketMembers(ctx, key, scope)
	websocketOK(t, err)
	if len(expired.Members) != 0 || expired.Revision <= remaining.Revision {
		t.Fatal("stale process presence survived lease")
	}
	if err := backend.WebSocketTouch(ctx, key, instance, two); !errors.Is(err, ws.Stopping) {
		t.Fatal("expired connection resurrected", err)
	}
	websocketOK(t, backend.WebSocketClose(ctx, key, instance, two))
	websocketOK(t, backend.WebSocketClose(ctx, key, instance, two))
}
func TestRedisWebSocketRejectsCorruptMetadataAndPolicyWithoutResettingIt(t *testing.T) {
	for _, test := range []struct {
		name, field, value string
		want               error
	}{
		{"policy", "policy", strings.Repeat("c", 64), fault.Conflict},
		{"revision", "revision", "9007199254740992", fault.Invalid},
		{"clock", "time", "253402300799999", fault.Conflict},
		{"oversized", "limits", strings.Repeat("x", 2049), fault.Invalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, backend, key, _ := websocketAuthority(t)
			websocketOK(t, backend.WebSocketCheck(t.Context(), key))
			address := key.String() + ":metadata"
			websocketOK(t, client.raw.HSet(t.Context(), address, test.field, test.value).Err())
			err := backend.WebSocketCheck(t.Context(), key)
			if !errors.Is(err, test.want) {
				t.Fatal("corruption not rejected", err)
			}
			if got := client.raw.HGet(t.Context(), address, test.field).Val(); got != test.value {
				t.Fatal("corrupt state silently reset")
			}
		})
	}
}
func TestRedisWebSocketClampsABackwardClockStepWithinRetention(t *testing.T) {
	client, backend, key, _ := websocketAuthority(t)
	ctx := t.Context()
	websocketOK(t, backend.WebSocketCheck(ctx, key))
	current, err := client.raw.Time(ctx).Result()
	websocketOK(t, err)
	// The authority last committed one second ahead of Redis TIME: a server
	// clock stepped back within the two-second retention window.
	ahead := strconv.FormatInt(current.Add(time.Second).UnixMilli(), 10)
	address := key.String() + ":metadata"
	websocketOK(t, client.raw.HSet(ctx, address, "time", ahead).Err())
	websocketOK(t, backend.WebSocketCheck(ctx, key))
	connection := websocketID[ws.Connection](t)
	websocketOK(t, backend.WebSocketOpen(ctx, key, websocketID[ws.Instance](t), connection))
	stored, err := strconv.ParseInt(client.raw.HGet(ctx, address, "time").Val(), 10, 64)
	websocketOK(t, err)
	if want, _ := strconv.ParseInt(ahead, 10, 64); stored < want {
		t.Fatal("authority time moved backwards", stored, want)
	}
}

func TestRedisWebSocketRevisionsTrackPresenceChangesOnly(t *testing.T) {
	_, backend, key, track := websocketAuthority(t)
	ctx := t.Context()
	instance := websocketID[ws.Instance](t)
	one, two := websocketID[ws.Connection](t), websocketID[ws.Connection](t)
	scope := ws.Scope{Channel: "members", Room: "9", HasRoom: true}
	track(key.String() + ":presence:" + scope.Hash() + ":leases")
	track(key.String() + ":presence:" + scope.Hash() + ":data")
	// Subject digests whose byte order differs from common locale collation
	// orders ('0' < 'a' < 'f' bytewise) must come back in byte order.
	low, high := ws.MemberID(strings.Repeat("0", 63)+"f"), ws.MemberID("a"+strings.Repeat("0", 63))
	for id, subject := range map[ws.ConnectionID]ws.MemberID{one: high, two: low} {
		track(key.String() + ":connection:" + id.String())
		track(key.String() + ":subject:" + string(subject))
		websocketOK(t, backend.WebSocketOpen(ctx, key, instance, id))
		_, err := backend.WebSocketJoin(ctx, key, instance, id, ws.ClusterMembership{Scope: scope, Subject: subject, Presence: true, Data: json.RawMessage(`{"n":1}`)})
		websocketOK(t, err)
	}
	first, err := backend.WebSocketMembers(ctx, key, scope)
	websocketOK(t, err)
	if len(first.Members) != 2 || first.Members[0].ID != low || first.Members[1].ID != high {
		t.Fatal("presence members were not in byte order", first.Members)
	}
	again, err := backend.WebSocketMembers(ctx, key, scope)
	websocketOK(t, err)
	if again.Revision != first.Revision {
		t.Fatal("an unchanged presence read advanced the revision")
	}
	// A different re-join is a per-connection conflict, never a policy one.
	if _, err := backend.WebSocketJoin(ctx, key, instance, one, ws.ClusterMembership{Scope: scope, Subject: high, Presence: true, Data: json.RawMessage(`{"n":2}`)}); !errors.Is(err, ws.MembershipConflict) || errors.Is(err, ws.PolicyConflict) {
		t.Fatal("membership mismatch was not a membership conflict", err)
	}
	websocketOK(t, backend.WebSocketLeave(ctx, key, instance, one, scope))
	left, err := backend.WebSocketMembers(ctx, key, scope)
	websocketOK(t, err)
	if left.Revision <= again.Revision || len(left.Members) != 1 {
		t.Fatal("a presence leave did not advance the revision", left.Revision, again.Revision)
	}
}
