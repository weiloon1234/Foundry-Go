package notifications

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/session"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/secret"
	client "github.com/weiloon1234/Foundry-Go/testkit/websocket"
	"github.com/weiloon1234/Foundry-Go/value"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

type notificationSessionBackend struct {
	session.Backend
	record func(session.Address, session.Digest) (session.Record, error)
}

func (b notificationSessionBackend) Lookup(_ context.Context, address session.Address, hash session.Digest, _ bool) (value.Optional[session.Record], error) {
	record, err := b.record(address, hash)
	return value.Set(record), err
}

func TestNotificationRealtimeChannelScopesOnTokenAndSessionGuards(t *testing.T) {
	readScope := auth.DefineAccessScope[Member]("notifications.read")
	otherScope := auth.DefineAccessScope[Member]("billing.read")
	required, err := auth.NewAccessScopes(readScope)
	if err != nil {
		t.Fatal(err)
	}
	wrongScopes, err := auth.NewAccessScopes(otherScope)
	if err != nil {
		t.Fatal(err)
	}
	emptyScopes, err := auth.NewAccessScopes[Member]()
	if err != nil {
		t.Fatal(err)
	}

	provider := auth.DefineProvider("notification.members", Member{}.FoundryReference(), func(_ context.Context, id int64) (value.Optional[Member], error) {
		return value.Set(Member{ID: id, Enabled: true, Allowed: true, Email: "member@example.test"}), nil
	}, func(_ context.Context, m Member) (bool, error) { return m.Enabled, nil })
	strategy := auth.DefineStrategy("bearer", func(_ context.Context, raw secret.String) (value.Optional[auth.Proof[Member, int64]], error) {
		switch raw.Reveal() {
		case "with-scope":
			proof, err := auth.NewScopedProof(Member{ID: 1}.FoundryReference(), auth.Authenticated, required)
			return value.Set(proof), err
		case "wrong-scope":
			proof, err := auth.NewScopedProof(Member{ID: 1}.FoundryReference(), auth.Authenticated, wrongScopes)
			return value.Set(proof), err
		default:
			return value.Optional[auth.Proof[Member, int64]]{}, nil
		}
	})
	guard := auth.DefineGuard("notification.api", provider, strategy)
	authRegistry, err := auth.NewRegistry(auth.DefaultConfig(), guard.Registration())
	if err != nil {
		t.Fatal(err)
	}
	recipient := DefineRecipient("members", provider, guard, func(_ context.Context, m Member, _ Name, _ ChannelID) (bool, error) {
		return m.Allowed, nil
	})
	rooms := websocket.DefineRooms(foundryhttp.IntegerPath[int64]())
	unscoped := DefineRealtime[NotificationRoom](recipient, "member.notifications", rooms, "notification", textSchema[InboxData]())

	const wantTokenMissing = "a private channel of a token guard is open to a token of any scope: name the scope with .WithAccessScopes(...)"
	if _, err := websocket.NewRegistry(unscoped.Registration()); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), wantTokenMissing) {
		t.Fatalf("unscoped token notification channel registered: %v", err)
	}
	if _, err := websocket.NewRegistry(unscoped.WithAccessScopes(emptyScopes).Registration()); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "WithAccessScopes requires at least one access scope") {
		t.Fatalf("empty-scope notification channel registered: %v", err)
	}

	scoped := unscoped.WithAccessScopes(required)
	replayed := scoped.WithReplay(websocket.ReplayConfig{Messages: 4, Bytes: 4096, TTL: time.Minute})
	if scoped.event.Registration() != unscoped.event.Registration() || replayed.event.Registration() != unscoped.event.Registration() {
		t.Fatal("WithAccessScopes or WithReplay minted a new outgoing event identity")
	}
	wsRegistry, err := websocket.NewRegistry(replayed.Registration())
	if err != nil {
		t.Fatalf("scoped notification channel failed registration: %v", err)
	}
	desc, err := websocket.DescribeClient(wsRegistry, websocket.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if len(desc.Channels) != 1 || !slices.Equal(desc.Channels[0].RequiredScopes, []auth.AccessScopeName{"notifications.read"}) {
		t.Fatalf("DescribeClient required_scopes = %+v", desc.Channels)
	}

	transport, err := foundryhttp.NewAuthentication(authRegistry, foundryhttp.BearerCredential("bearer"))
	if err != nil {
		t.Fatal(err)
	}
	hub, err := websocket.New(wsRegistry, transport, websocket.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(hub)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := hub.Stop(ctx); err != nil {
			t.Error(err)
			server.CloseClientConnections()
		}
		server.Close()
	})

	// RealtimeChannel validation also refuses an unscoped token-guard Realtime declaration.
	render := func(_ context.Context, _ Member, _ DeliveryContext, p Input) (InboxData, error) {
		return InboxData{p.Text}, nil
	}
	unscopedBinding := Bind(Define("notice.unscoped", 1, textSchema[Input]()), recipient, RealtimeChannel("realtime", unscoped, hub, render))
	if _, err := NewRegistry(unscopedBinding.Registration()); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), wantTokenMissing) {
		t.Fatalf("unscoped RealtimeChannel registered in notifications registry: %v", err)
	}
	scopedBinding := Bind(Define("notice.scoped", 1, textSchema[Input]()), recipient, RealtimeChannel("realtime", scoped, hub, render))
	if _, err := NewRegistry(scopedBinding.Registration()); err != nil {
		t.Fatalf("scoped RealtimeChannel failed notifications registry: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	own := "1"
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"

	// Token lacking notifications.read is refused with forbidden.
	deniedPeer, err := client.Dial(ctx, wsURL, http.Header{"Origin": {server.URL}, "Authorization": {"Bearer wrong-scope"}}, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer deniedPeer.Close()
	if err := deniedPeer.Send(ctx, websocket.Request{Version: websocket.ProtocolVersion, Action: websocket.Subscribe, ID: "denied", Channel: "member.notifications", Room: &own}); err != nil {
		t.Fatal(err)
	}
	if reply, err := deniedPeer.Receive(ctx); err != nil || reply.Type != websocket.ErrorResponse || reply.Code != websocket.Forbidden {
		t.Fatalf("wrong-scope subscribe reply = %+v err=%v, want forbidden", reply, err)
	}

	// Token holding notifications.read is admitted.
	admittedPeer, err := client.Dial(ctx, wsURL, http.Header{"Origin": {server.URL}, "Authorization": {"Bearer with-scope"}}, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer admittedPeer.Close()
	if err := admittedPeer.Send(ctx, websocket.Request{Version: websocket.ProtocolVersion, Action: websocket.Subscribe, ID: "admitted", Channel: "member.notifications", Room: &own}); err != nil {
		t.Fatal(err)
	}
	if reply, err := admittedPeer.Receive(ctx); err != nil || reply.Type != websocket.Subscribed {
		t.Fatalf("with-scope subscribe reply = %+v err=%v, want subscribed", reply, err)
	}

	// Session-guard notification channel registers without scopes and refuses WithAccessScopes.
	sessionStore, err := session.NewStore(notificationSessionBackend{}, session.DefaultConfig(keyspace.Namespace{Application: "notif-session", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := session.New(sessionStore, "notification.session", provider, "notification.cookie")
	if err != nil {
		t.Fatal(err)
	}
	sessionRecipient := DefineRecipient("session.members", provider, sessions.Guard(), func(_ context.Context, m Member, _ Name, _ ChannelID) (bool, error) {
		return m.Allowed, nil
	})
	sessionRealtime := DefineRealtime[NotificationRoom](sessionRecipient, "session.notifications", rooms, "notification", textSchema[InboxData]())
	if _, err := websocket.NewRegistry(sessionRealtime.Registration()); err != nil {
		t.Fatalf("session notification channel without scopes rejected: %v", err)
	}
	if _, err := websocket.NewRegistry(sessionRealtime.WithAccessScopes(required).Registration()); !errors.Is(err, fault.Invalid) {
		t.Fatalf("session notification channel with scopes registered: %v", err)
	}
}
