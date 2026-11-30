package manifest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/session"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

type realtimeMember struct{ ID int64 }

func (m realtimeMember) FoundryReference() model.Reference[realtimeMember, int64] {
	return model.NewReference[realtimeMember]("realtime_members", m.ID, codec.Signed[int64]())
}
func (m realtimeMember) FoundryIdentity() (model.Identity, error) {
	return m.FoundryReference().Identity()
}

type noopSessionBackend struct{ session.Backend }

func realtimeScopedManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	provider := auth.DefineProvider("realtime.members", realtimeMember{}.FoundryReference(), func(_ context.Context, id int64) (value.Optional[realtimeMember], error) {
		return value.Set(realtimeMember{ID: id}), nil
	}, func(context.Context, realtimeMember) (bool, error) { return true, nil })
	tokenStrategy := auth.DefineStrategy("realtime.bearer", func(context.Context, secret.String) (value.Optional[auth.Proof[realtimeMember, int64]], error) {
		return value.Optional[auth.Proof[realtimeMember, int64]]{}, nil
	})
	tokenGuard := auth.DefineGuard("realtime.api", provider, tokenStrategy)
	sessionStore, err := session.NewStore(noopSessionBackend{}, session.DefaultConfig(keyspace.Namespace{Application: "manifest-ws", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := session.New(sessionStore, "realtime.web", provider, "realtime.cookie")
	if err != nil {
		t.Fatal(err)
	}
	scopes, err := auth.NewAccessScopes(
		auth.DefineAccessScope[realtimeMember]("orders.write"),
		auth.DefineAccessScope[realtimeMember]("orders.read"),
	)
	if err != nil {
		t.Fatal(err)
	}
	rooms := websocket.DefineRooms(foundryhttp.IntegerPath[int64]())
	allow := func(context.Context, realtimeMember, websocket.Target[int64]) error { return nil }
	scoped := websocket.Private[struct{}]("orders.private", rooms, tokenGuard, allow).WithAccessScopes(scopes)
	sessionChannel := websocket.Private[struct{}]("session.private", rooms, sessions.Guard(), allow)
	publicChannel := websocket.Public[struct{}]("public.feed", rooms)
	reg, err := websocket.NewRegistry(
		websocket.Register(scoped, websocket.DefineOutgoing(scoped, "updated", contract.StringJSON[string]()).Registration()),
		websocket.Register(sessionChannel, websocket.DefineOutgoing(sessionChannel, "updated", contract.StringJSON[string]()).Registration()),
		websocket.Register(publicChannel, websocket.DefineOutgoing(publicChannel, "updated", contract.StringJSON[string]()).Registration()),
	)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := websocket.DescribeClient(reg, websocket.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	built, err := manifest.Build(t.Context(), manifest.Sources{Realtime: &desc})
	if err != nil {
		t.Fatal(err)
	}
	return built
}

// v12Channel and v12Document reproduce the exact manifest version 12 realtime
// channel shape (without required_scopes) decoded with DisallowUnknownFields.
type v12Channel struct {
	ID         websocket.ChannelID    `json:"id"`
	Name       string                 `json:"name"`
	Room       manifest.Parameter     `json:"room"`
	Private    bool                   `json:"private"`
	OwnedRooms bool                   `json:"owned_rooms"`
	Guard      auth.GuardName         `json:"guard,omitempty"`
	Provider   auth.ProviderName      `json:"provider,omitempty"`
	Presence   contract.TypeID        `json:"presence,omitempty"`
	Replay     websocket.ReplayConfig `json:"replay"`
	Events     []manifest.Event       `json:"events"`
}

type v12Realtime struct {
	Protocol websocket.ProtocolInfo `json:"protocol"`
	Limits   websocket.ClientLimits `json:"limits"`
	Channels []v12Channel           `json:"channels"`
}

type v12Document struct {
	Version   int                           `json:"version"`
	Types     []contract.Type               `json:"types"`
	Roots     []contract.TypeID             `json:"roots"`
	HTTP      []manifest.Operation          `json:"http"`
	ErrorType contract.TypeID               `json:"error_type"`
	Errors    []foundryhttp.ErrorDefinition `json:"errors"`
	Realtime  *v12Realtime                  `json:"realtime,omitempty"`
}

var errUnsupportedV12Version = errors.New("unsupported v12 manifest version")

func decodeStrictV12(data []byte) (v12Document, error) {
	var doc v12Document
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return v12Document{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return v12Document{}, errors.New("trailing data")
	}
	if doc.Version != 12 {
		return v12Document{}, errUnsupportedV12Version
	}
	return doc, nil
}

func TestManifestRealtimeRequiredScopesRoundtripProjectionAndV13Version(t *testing.T) {
	source := realtimeScopedManifest(t)
	raw, err := source.JSON()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if doc.Version != manifest.Version || manifest.Version < 13 {
		t.Fatalf("manifest version = %d (const %d), want >= 13", doc.Version, manifest.Version)
	}
	wantScopes := []auth.AccessScopeName{"orders.read", "orders.write"}
	byID := map[websocket.ChannelID]manifest.Channel{}
	for _, ch := range doc.Realtime.Channels {
		byID[ch.ID] = ch
	}
	if !slices.Equal(byID["orders.private"].RequiredScopes, wantScopes) {
		t.Fatalf("orders.private required_scopes = %v, want %v", byID["orders.private"].RequiredScopes, wantScopes)
	}
	if byID["session.private"].RequiredScopes != nil {
		t.Fatalf("session.private unexpectedly had required_scopes = %v", byID["session.private"].RequiredScopes)
	}
	if byID["public.feed"].RequiredScopes != nil {
		t.Fatalf("public.feed unexpectedly had required_scopes = %v", byID["public.feed"].RequiredScopes)
	}

	// Snapshot ownership: mutating returned slice does not mutate frozen manifest.
	doc.Realtime.Channels[0].RequiredScopes[0] = "mutated"
	fresh, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fresh.Realtime.Channels[0].RequiredScopes, wantScopes) {
		t.Fatal("manifest snapshot aliased realtime channel required_scopes")
	}

	// Unsorted required_scopes canonicalize on Decode to the exact same bytes.
	fresh.Realtime.Channels[0].RequiredScopes = []auth.AccessScopeName{"orders.write", "orders.read"}
	unsortedWire, err := json.Marshal(fresh)
	if err != nil {
		t.Fatal(err)
	}
	normalized, err := manifest.Decode(unsortedWire)
	if err != nil {
		t.Fatalf("Decode unsorted required_scopes failed: %v", err)
	}
	again, err := normalized.JSON()
	if err != nil || !bytes.Equal(raw, again) {
		t.Fatal("Decode did not canonicalize realtime required_scopes")
	}

	// Projection preserves required_scopes when selecting by channel or by guard.
	projected, err := source.Project(manifest.Selection{Guards: []auth.GuardName{"realtime.api"}})
	if err != nil {
		t.Fatal(err)
	}
	projectedDoc, err := projected.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(projectedDoc.Realtime.Channels) != 1 || !slices.Equal(projectedDoc.Realtime.Channels[0].RequiredScopes, wantScopes) {
		t.Fatalf("projection dropped or changed required_scopes: %+v", projectedDoc.Realtime.Channels)
	}

	// Cross-version rejection: strict v12 reader rejects v13 required_scopes on unknown field,
	// and v13 Decode rejects v12 documents.
	if _, err := decodeStrictV12(raw); err == nil || !strings.Contains(err.Error(), `unknown field "required_scopes"`) {
		t.Fatalf("strict v12 reader on v13 manifest: got err=%v, want unknown field \"required_scopes\"", err)
	}
	v12Doc := bytes.Replace(raw, []byte(fmt.Sprintf(`"version": %d`, manifest.Version)), []byte(`"version": 12`), 1)
	if _, err := manifest.Decode(v12Doc); err == nil {
		t.Fatal("v13 Decode accepted v12 manifest")
	}
}

func TestManifestRejectsInvalidRealtimeRequiredScopes(t *testing.T) {
	source := realtimeScopedManifest(t)
	tooMany := make([]auth.AccessScopeName, auth.MaxAccessScopes+1)
	for i := range tooMany {
		tooMany[i] = auth.AccessScopeName(fmt.Sprintf("scope.%d", i))
	}
	cases := map[string]struct {
		wire func([]byte) []byte
		want error
	}{
		"empty private scopes": {
			func(raw []byte) []byte {
				return bytes.Replace(raw, []byte(`"required_scopes": [
          "orders.read",
          "orders.write"
        ]`), []byte(`"required_scopes": []`), 1)
			},
			fault.Invalid,
		},
		"invalid scope name": {
			func(raw []byte) []byte {
				return bytes.Replace(raw, []byte(`"orders.read"`), []byte(`"*"`), 1)
			},
			fault.Invalid,
		},
		"duplicate scope": {
			func(raw []byte) []byte {
				return bytes.Replace(raw, []byte(`"orders.write"`), []byte(`"orders.read"`), 1)
			},
			fault.Duplicate,
		},
		"exceeds MaxAccessScopes": {
			func(raw []byte) []byte {
				doc, err := source.Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				doc.Realtime.Channels[0].RequiredScopes = tooMany
				out, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				return out
			},
			fault.Invalid,
		},
		"public channel with scope": {
			func(raw []byte) []byte {
				doc, err := source.Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				for i := range doc.Realtime.Channels {
					if !doc.Realtime.Channels[i].Private {
						doc.Realtime.Channels[i].RequiredScopes = []auth.AccessScopeName{"orders.read"}
					}
				}
				out, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				return out
			},
			fault.Invalid,
		},
		"public channel with empty scopes": {
			func(raw []byte) []byte {
				return bytes.Replace(raw, []byte(`"id": "public.feed",`), []byte(`"id": "public.feed", "required_scopes": [],`), 1)
			},
			fault.Invalid,
		},
	}
	raw, err := source.JSON()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			wire := tc.wire(raw)
			if bytes.Equal(wire, raw) {
				t.Fatal("test mutation did not change manifest bytes")
			}
			if _, err := manifest.Decode(wire); !errors.Is(err, tc.want) {
				t.Fatalf("Decode err = %v, want %v", err, tc.want)
			}
		})
	}
}
