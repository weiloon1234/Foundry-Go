package websockettest

import (
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/keyspace"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

// The shared history suite is the one Redis runs too (redis/websocket_integration_test.go);
// the fake backs it with the model of fake_history_test.go and its two levers.
func TestSharedHistorySuiteAgainstTheFakeCluster(t *testing.T) {
	t.Parallel()
	f := newFakeCluster(t)
	RunHistory(t, f, keyspace.Namespace{Application: "faults", Environment: "suite"}, Levers{
		Rotate: func(t *testing.T, _ ws.ClusterKey) { f.rotate() },
		Age:    func(t *testing.T, _ ws.ClusterKey, scope ws.Scope, _ time.Duration) { f.expire(scope) },
	})
}

// A broadcast watermark belongs to the epoch, not to the whole-channel scope: it
// outlives that scope's expiry, so a room resume from before the broadcast still
// answers resync. The shared suite cannot age one scope alone on a real server.
func TestBroadcastWatermarkOutlivesTheWholeChannelScopesExpiry(t *testing.T) {
	rig := newRig(t, "watermark-expiry", nil)
	second := rig.serveAnother()
	e1 := rig.publish(1, "one")
	rig.broadcast("all")
	rig.f.expire(ws.Scope{Channel: rig.orders.ID()})
	p := second.dial(t, false)
	if answer := p.resume(t, "r", rig.orders.ID(), room("1"), e1); answer.Status != ws.SubscriptionResync {
		t.Fatal("a room resume from before an expired broadcast was accepted", answer.Status)
	}
}
