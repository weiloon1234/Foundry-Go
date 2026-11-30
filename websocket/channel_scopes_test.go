package websocket_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/session"
	"github.com/weiloon1234/Foundry-Go/auth/token"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

type sessionLookupBackend struct {
	session.Backend
	record func(address session.Address, hash session.Digest) (session.Record, error)
}

func (b sessionLookupBackend) Lookup(_ context.Context, address session.Address, hash session.Digest, _ bool) (value.Optional[session.Record], error) {
	record, err := b.record(address, hash)
	return value.Set(record), err
}

func sessionGuardFixture(t *testing.T) (*foundryhttp.BrowserSessions[Account, int64], secret.String) {
	t.Helper()
	cookieSecret := secret.New(strings.Repeat("A", session.EncodedSecretBytes))
	backend := sessionLookupBackend{record: func(address session.Address, hash session.Digest) (session.Record, error) {
		id, err := model.NewIDAt[session.Record](time.Now())
		if err != nil {
			return session.Record{}, err
		}
		subject, err := Account{ID: 7}.FoundryReference().Identity()
		if err != nil {
			return session.Record{}, err
		}
		return session.Creation{
			ID: id, Subject: subject, Hash: hash, Assurance: auth.Authenticated,
			Lifetime: session.Lifetime{Idle: 10 * time.Minute, Absolute: 20 * time.Minute},
			Maximum:  2, PendingMaximum: 1, Limit: auth.EvictOldest,
		}.At(address, time.Now())
	}}
	store, err := session.NewStore(backend, session.DefaultConfig(keyspace.Namespace{Application: "ws-session-scope", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	provider := auth.DefineProvider("session.accounts", (Account{}).FoundryReference(), func(_ context.Context, id int64) (value.Optional[Account], error) {
		return value.Set(Account{ID: id, Display: "session-user"}), nil
	}, func(context.Context, Account) (bool, error) { return true, nil })
	sessions, err := session.New(store, "session.web", provider, "session.cookie")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := auth.NewRegistry(auth.DefaultConfig(), sessions.Guard().Registration())
	if err != nil {
		t.Fatal(err)
	}
	cfg := foundryhttp.DefaultBrowserSessionConfig()
	cfg.Cookie = "foundry_session"
	cfg.Options.Secure = false
	browser, err := foundryhttp.NewBrowserSessions(reg, sessions, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return browser, cookieSecret
}

// memoryTokenBackend implements token.Backend and token.TicketBackend in memory
// so token issuance, bearer verification, ticket redemption, and family revalidation
// exercise the real auth/token runtime without requiring PostgreSQL.
type memoryTokenBackend struct {
	token.Backend
	mu      sync.Mutex
	byHash  map[token.Digest]token.Record
	byID    map[model.ID[token.Record]]token.Record
	tickets map[token.Digest]token.TicketRecord
}

func newMemoryTokenBackend() *memoryTokenBackend {
	return &memoryTokenBackend{
		byHash:  make(map[token.Digest]token.Record),
		byID:    make(map[model.ID[token.Record]]token.Record),
		tickets: make(map[token.Digest]token.TicketRecord),
	}
}

func (b *memoryTokenBackend) Create(_ context.Context, address token.Address, creation token.Creation) (token.Record, error) {
	record, err := creation.At(address, time.Now())
	if err != nil {
		return token.Record{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.byHash[record.AccessHash] = record
	b.byID[record.ID] = record
	return record, nil
}

func (b *memoryTokenBackend) Lookup(_ context.Context, _ token.Address, hash token.Digest, _ bool) (value.Optional[token.Record], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	record, ok := b.byHash[hash]
	if !ok {
		return value.Optional[token.Record]{}, nil
	}
	record.Scopes = slices.Clone(record.Scopes)
	return value.Set(record), nil
}

func (b *memoryTokenBackend) IssueTicket(_ context.Context, _ token.Address, subject model.Identity, family model.ID[token.Record], hash token.Digest, lifetime time.Duration, _ int) (value.Optional[temporal.DateTime], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	record, ok := b.byID[family]
	if !ok || record.Subject != subject {
		return value.Optional[temporal.DateTime]{}, nil
	}
	expires, err := temporal.NewDateTime(time.Now().UTC().Truncate(time.Microsecond).Add(lifetime))
	if err != nil {
		return value.Optional[temporal.DateTime]{}, err
	}
	b.tickets[hash] = token.TicketRecord{Family: family, Subject: subject, ExpiresAt: expires}
	return value.Set(expires), nil
}

func (b *memoryTokenBackend) RedeemTicket(_ context.Context, _ token.Address, hash token.Digest) (value.Optional[token.TicketRecord], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ticket, ok := b.tickets[hash]
	if !ok {
		return value.Optional[token.TicketRecord]{}, nil
	}
	delete(b.tickets, hash)
	return value.Set(ticket), nil
}

func (b *memoryTokenBackend) LookupFamily(_ context.Context, _ token.Address, subject model.Identity, family model.ID[token.Record]) (value.Optional[token.Record], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	record, ok := b.byID[family]
	if !ok || record.Subject != subject {
		return value.Optional[token.Record]{}, nil
	}
	record.Scopes = slices.Clone(record.Scopes)
	return value.Set(record), nil
}

func (b *memoryTokenBackend) PruneTickets(context.Context, token.Address, int) (uint64, error) {
	return 0, nil
}

var _ token.TicketBackend = (*memoryTokenBackend)(nil)

func (b *memoryTokenBackend) setScopes(id model.ID[token.Record], scopes []auth.AccessScopeName) {
	b.mu.Lock()
	defer b.mu.Unlock()
	record, ok := b.byID[id]
	if !ok {
		return
	}
	record.Scopes = slices.Clone(scopes)
	b.byID[id] = record
	b.byHash[record.AccessHash] = record
}

func tokenGuardFixture(t *testing.T, allowed auth.AccessScopes[Account]) (*token.Tokens[Account, int64], *foundryhttp.Authentication, *memoryTokenBackend) {
	t.Helper()
	backend := newMemoryTokenBackend()
	store, err := token.NewStore(backend, token.DefaultConfig(keyspace.Namespace{Application: "ws-token-scope", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	provider := auth.DefineProvider("token.accounts", (Account{}).FoundryReference(), func(_ context.Context, id int64) (value.Optional[Account], error) {
		return value.Set(Account{ID: id, Display: "token-user"}), nil
	}, func(context.Context, Account) (bool, error) { return true, nil })
	tokens, err := token.New(store, "api", provider, "api.bearer", allowed)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := auth.NewRegistry(auth.DefaultConfig(), tokens.Guard().Registration())
	if err != nil {
		t.Fatal(err)
	}
	transport, err := foundryhttp.NewAuthentication(reg, foundryhttp.BearerCredential("api.bearer"))
	if err != nil {
		t.Fatal(err)
	}
	return tokens, transport, backend
}

func TestChannelScopeRegistrationRefusalsAndSessionExemption(t *testing.T) {
	readScope := auth.DefineAccessScope[Account]("orders.read")
	required, err := auth.NewAccessScopes(readScope)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := auth.NewAccessScopes[Account]()
	if err != nil {
		t.Fatal(err)
	}
	publicScopes, err := auth.NewAccessScopes(auth.DefineAccessScope[ws.Anonymous]("orders.read"))
	if err != nil {
		t.Fatal(err)
	}
	tokens, _, _ := tokenGuardFixture(t, required)
	browser, cookieSecret := sessionGuardFixture(t)
	rooms := ws.DefineRooms(foundryhttp.IntegerPath[int64]())
	allow := func(context.Context, Account, ws.Target[int64]) error { return nil }

	const (
		wantTokenMissing = "a private channel of a token guard is open to a token of any scope: name the scope with .WithAccessScopes(...)"
		wantEmpty        = "WithAccessScopes requires at least one access scope"
		wantPublic       = "public channel cannot require access scopes"
		wantSession      = "WithAccessScopes is for a guard whose credentials carry scopes: this guard's sessions carry none"
	)

	cases := map[string]struct {
		registration ws.Registration
		want         string
	}{
		"private token guard without scopes": {
			ws.Register(ws.Private[AccountChannel]("orders.private", rooms, tokens.Guard(), allow)),
			wantTokenMissing,
		},
		"owned rooms token guard without scopes": {
			ws.Register(ws.OwnedRooms[AccountChannel]("orders.owned", rooms, tokens.Guard(), (Account{}).FoundryReference())),
			wantTokenMissing,
		},
		"empty scopes from NewAccessScopes": {
			ws.Register(ws.Private[AccountChannel]("orders.empty", rooms, tokens.Guard(), allow).WithAccessScopes(empty)),
			wantEmpty,
		},
		"zero AccessScopes": {
			ws.Register(ws.Private[AccountChannel]("orders.zero", rooms, tokens.Guard(), allow).WithAccessScopes(auth.AccessScopes[Account]{})),
			wantEmpty,
		},
		"public channel with scopes": {
			ws.Register(ws.Public[struct{}]("orders.public", rooms).WithAccessScopes(publicScopes)),
			wantPublic,
		},
		"public channel with zero scopes": {
			ws.Register(ws.Public[struct{}]("orders.public.zero", rooms).WithAccessScopes(auth.AccessScopes[ws.Anonymous]{})),
			wantPublic,
		},
		"session guard private channel with scopes": {
			ws.Register(ws.Private[AccountChannel]("session.scoped", rooms, browser.Guard(), allow).WithAccessScopes(required)),
			wantSession,
		},
		"session guard owned rooms with scopes": {
			ws.Register(ws.OwnedRooms[AccountChannel]("session.owned.scoped", rooms, browser.Guard(), (Account{}).FoundryReference()).WithAccessScopes(required)),
			wantSession,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ws.NewRegistry(tc.registration)
			if !errors.Is(err, fault.Invalid) || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want fault.Invalid containing %q", err, tc.want)
			}
		})
	}

	// A session-guard private channel without scopes registers and serves real session connections.
	sessionChannel := ws.OwnedRooms[AccountChannel]("session.inbox", rooms, browser.Guard(), (Account{}).FoundryReference())
	reg, err := ws.NewRegistry(ws.Register(sessionChannel))
	if err != nil {
		t.Fatalf("session-guard private channel without scopes was rejected: %v", err)
	}
	if len(reg.Channels()) != 1 || reg.Channels()[0].RequiredScopes != nil {
		t.Fatalf("session channel unexpectedly carried scopes: %+v", reg.Channels())
	}
	f := serve(t, reg, browser.Authentication(), ws.DefaultConfig())
	headers := http.Header{
		"Cookie":         []string{"foundry_session=" + cookieSecret.Reveal()},
		"Sec-Fetch-Site": []string{"same-origin"},
	}
	peer := f.dial(t, headers)
	subscribe(t, peer, "join-session", sessionChannel.ID(), room("7"))
}

func TestChannelScopesEnforcedAcrossBearerTicketsEventsPresenceAndRefresh(t *testing.T) {
	readScope := auth.DefineAccessScope[Account]("orders.read")
	writeScope := auth.DefineAccessScope[Account]("orders.write")
	otherScope := auth.DefineAccessScope[Account]("billing.read")

	allScopes, err := auth.NewAccessScopes(writeScope, readScope, otherScope)
	if err != nil {
		t.Fatal(err)
	}
	// Supply unsorted scopes to verify ChannelInfo and DescribeClient report sorted order.
	required, err := auth.NewAccessScopes(writeScope, readScope)
	if err != nil {
		t.Fatal(err)
	}
	onlyRead, err := auth.NewAccessScopes(readScope)
	if err != nil {
		t.Fatal(err)
	}
	onlyOther, err := auth.NewAccessScopes(otherScope)
	if err != nil {
		t.Fatal(err)
	}

	tokens, transport, backend := tokenGuardFixture(t, allScopes)
	rooms := ws.DefineRooms(foundryhttp.IntegerPath[int64]())
	channel := ws.OwnedRooms[AccountChannel]("orders.live", rooms, tokens.Guard(), (Account{}).FoundryReference()).WithAccessScopes(required)
	presence := ws.WithPresence(channel, textContract[SafeMember]("display"), func(_ context.Context, subject Account) (SafeMember, error) {
		return SafeMember{Display: subject.Display}, nil
	})
	var handled atomic.Int32
	incoming := ws.DefineIncoming(channel, "edit", echoContract()).Handle(func(context.Context, ws.MessageContext[int64, Account], Echo) error {
		handled.Add(1)
		return nil
	})
	reg, err := ws.NewRegistry(ws.Register(presence.Channel(), incoming))
	if err != nil {
		t.Fatal(err)
	}

	// ChannelInfo and DescribeClient expose sorted, owned required_scopes.
	desc, err := ws.DescribeClient(reg, ws.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	wantScopes := []auth.AccessScopeName{"orders.read", "orders.write"}
	if len(desc.Channels) != 1 || !slices.Equal(desc.Channels[0].RequiredScopes, wantScopes) {
		t.Fatalf("DescribeClient required_scopes = %v, want %v", desc.Channels, wantScopes)
	}
	desc.Channels[0].RequiredScopes[0] = "mutated"
	if !slices.Equal(reg.Channels()[0].RequiredScopes, wantScopes) {
		t.Fatal("ChannelInfo.RequiredScopes aliased internal slice")
	}

	config := ws.DefaultConfig()
	config.AuthRefreshInterval = 50 * time.Millisecond
	config.OperationTimeout = time.Second
	f := serveWith(t, reg, transport, config, nil, ws.WithTickets(tokens))

	proof, err := auth.NewProof(Account{ID: 7}.FoundryReference(), auth.Authenticated)
	if err != nil {
		t.Fatal(err)
	}
	issueToken := func(name string, grants auth.AccessScopes[Account]) token.Issued[Account, int64] {
		t.Helper()
		issued, err := tokens.Issue(t.Context(), proof, token.IssueOptions[Account]{Name: name, Scopes: grants})
		if err != nil {
			t.Fatal(err)
		}
		return issued
	}
	issueTicket := func(issued token.Issued[Account, int64]) secret.String {
		t.Helper()
		creds, err := auth.NewCredentials(auth.Credential{Name: "api.bearer", Secret: issued.AccessSecret()})
		if err != nil {
			t.Fatal(err)
		}
		scope, err := transport.Registry().NewScope(t.Context(), creds)
		if err != nil {
			t.Fatal(err)
		}
		defer scope.Close()
		ticket, err := tokens.IssueTicket(scope.Context())
		if err != nil {
			t.Fatal(err)
		}
		return ticket.Secret()
	}

	fullToken := issueToken("full", required)
	partialToken := issueToken("partial", onlyRead)
	wrongToken := issueToken("wrong", onlyOther)

	// 1. Bearer token lacking required scopes is refused subscription and C2S events.
	for name, tok := range map[string]token.Issued[Account, int64]{"partial": partialToken, "wrong": wrongToken} {
		peer := f.dial(t, http.Header{"Authorization": []string{"Bearer " + tok.AccessSecret().Reveal()}})
		send(t, peer, ws.Request{Action: ws.Subscribe, ID: "sub", Channel: channel.ID(), Room: room("7")})
		if r := receive(t, peer, ws.ErrorResponse); r.Code != ws.Forbidden {
			t.Fatalf("%s bearer token subscribe code = %s, want forbidden", name, r.Code)
		}
		send(t, peer, ws.Request{Action: ws.Message, ID: "msg", Channel: channel.ID(), Room: room("7"), Event: "edit", Payload: json.RawMessage(`{"text":"nope"}`)})
		if r := receive(t, peer, ws.ErrorResponse); r.Code != ws.NotSubscribed {
			t.Fatalf("%s bearer token C2S event code = %s, want not_subscribed", name, r.Code)
		}
		peer.Close()
	}
	if handled.Load() != 0 {
		t.Fatal("handler ran for bearer token lacking scope")
	}
	if members, err := presence.Members(t.Context(), f.hub, ws.Room(int64(7))); err != nil || len(members) != 0 {
		t.Fatalf("presence admitted unscoped/insufficient token: members=%+v err=%v", members, err)
	}

	// 2. Bearer token holding every required scope is admitted for subscribe, presence, and C2S event.
	goodBearer := f.dial(t, http.Header{"Authorization": []string{"Bearer " + fullToken.AccessSecret().Reveal()}})
	initial := subscribe(t, goodBearer, "join-full", channel.ID(), room("7"))
	if len(initial.Members) != 1 || initial.Members[0].Connections != 1 {
		t.Fatalf("presence missing admitted scoped member: %+v", initial.Members)
	}
	receive(t, goodBearer, ws.PresenceJoined)
	send(t, goodBearer, ws.Request{Action: ws.Message, ID: "edit-bearer", Channel: channel.ID(), Room: room("7"), Event: "edit", Payload: json.RawMessage(`{"text":"ok"}`)})
	receive(t, goodBearer, ws.Acknowledged)
	if handled.Load() != 1 {
		t.Fatalf("handled = %d, want 1", handled.Load())
	}
	goodBearer.Close()
	waitFor(t, func() bool { return f.hub.Snapshot().Connections == 0 })

	// 3. Ticket minted from a token lacking the required scope is refused subscription and C2S events.
	badTicket := issueTicket(partialToken)
	badTicketPeer, err := f.dialTicket(t, badTicket.Reveal())
	if err != nil {
		t.Fatal(err)
	}
	send(t, badTicketPeer, ws.Request{Action: ws.Subscribe, ID: "ticket-bad-sub", Channel: channel.ID(), Room: room("7")})
	if r := receive(t, badTicketPeer, ws.ErrorResponse); r.Code != ws.Forbidden {
		t.Fatalf("insufficient ticket subscribe code = %s, want forbidden", r.Code)
	}
	send(t, badTicketPeer, ws.Request{Action: ws.Message, ID: "ticket-bad-msg", Channel: channel.ID(), Room: room("7"), Event: "edit", Payload: json.RawMessage(`{"text":"nope"}`)})
	if r := receive(t, badTicketPeer, ws.ErrorResponse); r.Code != ws.NotSubscribed {
		t.Fatalf("insufficient ticket C2S event code = %s, want not_subscribed", r.Code)
	}
	badTicketPeer.Close()
	if handled.Load() != 1 {
		t.Fatal("handler ran for ticket lacking scope")
	}

	// 4. Ticket minted from a token holding every required scope is admitted for subscribe and C2S event.
	goodTicket := issueTicket(fullToken)
	goodTicketPeer, err := f.dialTicket(t, goodTicket.Reveal())
	if err != nil {
		t.Fatal(err)
	}
	subscribe(t, goodTicketPeer, "ticket-good-sub", channel.ID(), room("7"))
	receive(t, goodTicketPeer, ws.PresenceJoined)
	send(t, goodTicketPeer, ws.Request{Action: ws.Message, ID: "edit-ticket", Channel: channel.ID(), Room: room("7"), Event: "edit", Payload: json.RawMessage(`{"text":"ok"}`)})
	receive(t, goodTicketPeer, ws.Acknowledged)
	if handled.Load() != 2 {
		t.Fatalf("handled = %d, want 2", handled.Load())
	}

	// 5. Withdrawing a required scope from the live token family ends the subscription at re-verification.
	familyID := fullToken.Info().ID()
	backend.mu.Lock()
	var recordID model.ID[token.Record]
	for id := range backend.byID {
		if id.String() == familyID.String() {
			recordID = id
			break
		}
	}
	backend.mu.Unlock()
	if recordID.IsZero() {
		t.Fatal("could not locate fullToken family record")
	}
	backend.setScopes(recordID, []auth.AccessScopeName{"orders.read"})
	waitFor(t, func() bool { return f.hub.Snapshot().Connections == 0 && f.hub.Snapshot().Subscriptions == 0 })
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := goodTicketPeer.Receive(ctx); err == nil {
		t.Fatal("connection remained open after scope withdrawal on refresh")
	}
}

func TestEventsAndPresenceDeclaredBeforeWithAccessScopesRegisterAndWork(t *testing.T) {
	readScope := auth.DefineAccessScope[Account]("orders.read")
	required, err := auth.NewAccessScopes(readScope)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := auth.NewAccessScopes[Account]()
	if err != nil {
		t.Fatal(err)
	}
	publicScopes, err := auth.NewAccessScopes(auth.DefineAccessScope[ws.Anonymous]("orders.read"))
	if err != nil {
		t.Fatal(err)
	}
	tokens, transport, _ := tokenGuardFixture(t, required)
	browser, _ := sessionGuardFixture(t)
	rooms := ws.DefineRooms(foundryhttp.IntegerPath[int64]())
	allow := func(context.Context, Account, ws.Target[int64]) error { return nil }

	// Declare channel first, then incoming/outgoing/raw/relay/presence before naming scopes.
	base := ws.OwnedRooms[AccountChannel]("orders.predeclared", rooms, tokens.Guard(), (Account{}).FoundryReference())
	out := ws.DefineOutgoing(base, "updated", echoContract())
	var handled atomic.Int32
	in := ws.DefineIncoming(base, "edit", echoContract()).Handle(func(context.Context, ws.MessageContext[int64, Account], Echo) error {
		handled.Add(1)
		return nil
	})
	relay := ws.DefineIncoming(base, "relay", echoContract()).Relay(out)
	relayOthers := ws.DefineIncoming(base, "relay-others", echoContract()).RelayToOthers(out)
	rawOut := ws.RawOutgoing(base, "raw-out")
	rawIn := ws.RawIncoming(base, "raw-in").Handle(func(ctx context.Context, message ws.MessageContext[int64, Account], payload json.RawMessage) error {
		room, _ := message.Target.Room.Get()
		_, err := ws.Publish(ctx, message.Publisher, base, room, rawOut, payload)
		return err
	})
	presence := ws.WithPresence(base, textContract[SafeMember]("display"), func(_ context.Context, subject Account) (SafeMember, error) {
		return SafeMember{Display: subject.Display}, nil
	})
	scoped := presence.Channel().WithAccessScopes(required)

	// Invalid channels with attached events remain refused for every refusal case.
	for name, reg := range map[string]ws.Registration{
		"missing scope with events": ws.Register(base, in, out.Registration(), relay, relayOthers, rawIn, rawOut.Registration()),
		"empty scope with events":   ws.Register(base.WithAccessScopes(empty), in, out.Registration()),
		"public scope with events": func() ws.Registration {
			pub := ws.Public[struct{}]("pub.events", rooms)
			return ws.Register(pub.WithAccessScopes(publicScopes), ws.DefineOutgoing(pub, "updated", echoContract()).Registration())
		}(),
		"session scope with events": func() ws.Registration {
			sess := ws.Private[AccountChannel]("sess.events", rooms, browser.Guard(), allow)
			return ws.Register(sess.WithAccessScopes(required), ws.DefineOutgoing(sess, "updated", echoContract()).Registration())
		}(),
	} {
		if _, err := ws.NewRegistry(reg); !errors.Is(err, fault.Invalid) {
			t.Fatalf("%s: got err=%v, want fault.Invalid", name, err)
		}
	}

	// An event declared on another channel (even with the same owner and ID) is still refused.
	foreign := ws.OwnedRooms[AccountChannel]("orders.predeclared", rooms, tokens.Guard(), (Account{}).FoundryReference())
	foreignIn := ws.DefineIncoming(foreign, "foreign", echoContract()).Handle(func(context.Context, ws.MessageContext[int64, Account], Echo) error { return nil })
	foreignOut := ws.DefineOutgoing(foreign, "foreign-out", echoContract())
	if _, err := ws.NewRegistry(ws.Register(scoped, foreignIn)); !errors.Is(err, fault.Invalid) {
		t.Fatalf("foreign incoming event registered: %v", err)
	}
	if _, err := ws.NewRegistry(ws.Register(scoped, foreignOut.Registration())); !errors.Is(err, fault.Invalid) {
		t.Fatalf("foreign outgoing event registered: %v", err)
	}

	// Registering the scoped channel with all pre-declared events and presence succeeds and works over a real connection.
	reg, err := ws.NewRegistry(ws.Register(scoped, in, out.Registration(), relay, relayOthers, rawIn, rawOut.Registration()))
	if err != nil {
		t.Fatalf("pre-declared events/presence failed registration: %v", err)
	}
	f := serve(t, reg, transport, ws.DefaultConfig())
	proof, err := auth.NewProof(Account{ID: 7}.FoundryReference(), auth.Authenticated)
	if err != nil {
		t.Fatal(err)
	}
	goodToken, err := tokens.Issue(t.Context(), proof, token.IssueOptions[Account]{Name: "good", Scopes: required})
	if err != nil {
		t.Fatal(err)
	}
	emptyToken, err := tokens.Issue(t.Context(), proof, token.IssueOptions[Account]{Name: "empty"})
	if err != nil {
		t.Fatal(err)
	}

	denied := f.dial(t, http.Header{"Authorization": []string{"Bearer " + emptyToken.AccessSecret().Reveal()}})
	send(t, denied, ws.Request{Action: ws.Subscribe, ID: "denied", Channel: scoped.ID(), Room: room("7")})
	if r := receive(t, denied, ws.ErrorResponse); r.Code != ws.Forbidden {
		t.Fatalf("unscoped token subscribe code = %s, want forbidden", r.Code)
	}
	denied.Close()

	first := f.dial(t, http.Header{"Authorization": []string{"Bearer " + goodToken.AccessSecret().Reveal()}})
	second := f.dial(t, http.Header{"Authorization": []string{"Bearer " + goodToken.AccessSecret().Reveal()}})
	subscribe(t, first, "sub-1", scoped.ID(), room("7"))
	receive(t, first, ws.PresenceJoined)
	subscribe(t, second, "sub-2", scoped.ID(), room("7"))
	receive(t, first, ws.PresenceUpdated)
	receive(t, second, ws.PresenceUpdated)

	// Pre-declared presence inspects members using the registered presence token.
	members, err := presence.Members(t.Context(), f.hub, ws.Room(int64(7)))
	if err != nil || len(members) != 1 || members[0].Connections != 2 {
		t.Fatalf("pre-declared presence Members = %+v err=%v", members, err)
	}

	// Pre-declared typed incoming event executes handler.
	send(t, first, ws.Request{Action: ws.Message, ID: "edit-1", Channel: scoped.ID(), Room: room("7"), Event: "edit", Payload: json.RawMessage(`{"text":"hello"}`)})
	receive(t, first, ws.Acknowledged)
	if handled.Load() != 1 {
		t.Fatalf("handled = %d, want 1", handled.Load())
	}

	// Pre-declared relay publishes typed outgoing event to subscribers.
	send(t, first, ws.Request{Action: ws.Message, ID: "relay-1", Channel: scoped.ID(), Room: room("7"), Event: "relay", Payload: json.RawMessage(`{"text":"relayed"}`)})
	if ev := receive(t, second, ws.EventResponse); ev.Event != "updated" {
		t.Fatalf("relay outgoing event = %+v", ev)
	}
	// Collect first's event + ack in either order.
	seen := map[ws.ResponseType]bool{}
	for len(seen) < 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		frame, err := first.Receive(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		seen[frame.Type] = true
	}
	if !seen[ws.EventResponse] || !seen[ws.Acknowledged] {
		t.Fatalf("relay sender frames = %+v", seen)
	}

	// Pre-declared relay-to-others delivers to second and skips first.
	send(t, first, ws.Request{Action: ws.Message, ID: "relay-others-1", Channel: scoped.ID(), Room: room("7"), Event: "relay-others", Payload: json.RawMessage(`{"text":"others"}`)})
	receive(t, first, ws.Acknowledged)
	if ev := receive(t, second, ws.EventResponse); ev.Event != "updated" {
		t.Fatalf("relay-others event = %+v", ev)
	}

	// Pre-declared raw incoming publishes pre-declared raw outgoing.
	send(t, first, ws.Request{Action: ws.Message, ID: "raw-1", Channel: scoped.ID(), Room: room("7"), Event: "raw-in", Payload: json.RawMessage(`{"ok":true}`)})
	if ev := receive(t, second, ws.EventResponse); ev.Event != "raw-out" {
		t.Fatalf("raw-out event = %+v", ev)
	}
	receive(t, first, ws.EventResponse)
	receive(t, first, ws.Acknowledged)
}
