package websocket_test

import (
	"errors"
	"strings"
	"testing"

	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

func TestProtocolUsesExactBoundedVersionedEnvelope(t *testing.T) {
	for _, test := range []struct {
		name, data string
		code       ws.Code
	}{
		{"subscribe", `{"v":2,"action":"subscribe","id":"a","channel":"chat","room":"room-1"}`, ""},
		{"message", `{"v":2,"action":"message","id":"a","channel":"chat","event":"send","payload":{"text":"hello"}}`, ""},
		{"replay", `{"v":2,"action":"subscribe","id":"a","channel":"chat","replay":2}`, ""},
		{"null-replay", `{"v":2,"action":"subscribe","id":"a","channel":"chat","replay":null}`, ws.Malformed},
		{"negative-replay", `{"v":2,"action":"subscribe","id":"a","channel":"chat","replay":-1}`, ws.Malformed},
		{"oversized-replay", `{"v":2,"action":"subscribe","id":"a","channel":"chat","replay":1025}`, ws.Malformed},
		{"unsubscribe-replay", `{"v":2,"action":"unsubscribe","id":"a","channel":"chat","replay":0}`, ws.Malformed},

		{"resume", `{"v":2,"action":"subscribe","id":"a","channel":"chat","room":"r","resume":"%s"}`, ""},
		{"resume-unknown-id", `{"v":2,"action":"subscribe","id":"a","channel":"chat","resume":"01990000-0000-7000-8000-00000000ffff"}`, ""},
		{"resume-null", `{"v":2,"action":"subscribe","id":"a","channel":"chat","resume":null}`, ws.Malformed},
		{"resume-empty", `{"v":2,"action":"subscribe","id":"a","channel":"chat","resume":""}`, ws.Malformed},
		{"resume-zero-uuid", `{"v":2,"action":"subscribe","id":"a","channel":"chat","resume":"00000000-0000-0000-0000-000000000000"}`, ws.Malformed},
		{"resume-not-uuid", `{"v":2,"action":"subscribe","id":"a","channel":"chat","resume":"not-a-uuid"}`, ws.Malformed},
		{"resume-number", `{"v":2,"action":"subscribe","id":"a","channel":"chat","resume":7}`, ws.Malformed},
		{"resume-with-replay", `{"v":2,"action":"subscribe","id":"a","channel":"chat","replay":0,"resume":"%s"}`, ws.Malformed},
		{"resume-on-unsubscribe", `{"v":2,"action":"unsubscribe","id":"a","channel":"chat","resume":"%s"}`, ws.Malformed},
		{"resume-on-message", `{"v":2,"action":"message","id":"a","channel":"chat","event":"send","payload":{},"resume":"%s"}`, ws.Malformed},
		{"version", `{"v":1,"action":"subscribe","id":"a","channel":"chat"}`, ws.UnsupportedVersion},
		{"fractional", `{"v":2.0,"action":"subscribe","id":"a","channel":"chat"}`, ws.Malformed},
		{"duplicate", `{"v":2,"v":2,"action":"subscribe","id":"a","channel":"chat"}`, ws.Malformed},
		{"case", `{"v":2,"Action":"subscribe","id":"a","channel":"chat"}`, ws.Malformed},
		{"extra", `{"v":2,"action":"subscribe","id":"a","channel":"chat","credential":"secret"}`, ws.Malformed},
		{"null-room", `{"v":2,"action":"subscribe","id":"a","channel":"chat","room":null}`, ws.Malformed},
		{"empty-room", `{"v":2,"action":"subscribe","id":"a","channel":"chat","room":""}`, ws.Malformed},
		{"control", `{"v":2,"action":"subscribe","id":"a","channel":"chat","room":"a\u0000b"}`, ws.Malformed},
		{"no-payload", `{"v":2,"action":"message","id":"a","channel":"chat","event":"send"}`, ws.Malformed},
		{"wrong-fields", `{"v":2,"action":"unsubscribe","id":"a","channel":"chat","payload":null}`, ws.Malformed},
		{"unicode", `{"v":2,"action":"message","id":"a","channel":"chat","event":"send","payload":"\ud800"}`, ws.Malformed},
		{"bad-id", `{"v":2,"action":"subscribe","id":"secret token","channel":"chat"}`, ws.Malformed},
		{"array", `[]`, ws.Malformed},
		{"trailing", `{} {}`, ws.Malformed},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := ws.DecodeRequest([]byte(strings.ReplaceAll(test.data, "%s", "0193fd8c-2075-7000-8000-000000000042")), 4096)
			if test.code == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, test.code) {
				t.Fatalf("expected %s, got %v", test.code, err)
			}
		})
	}
	if _, err := ws.DecodeRequest([]byte(strings.Repeat(" ", 4097)), 4096); !errors.Is(err, ws.Malformed) {
		t.Fatal("frame byte bound ignored")
	}
}
func FuzzProtocolFrame(f *testing.F) {
	f.Add([]byte(`{"v":2,"action":"subscribe","id":"a","channel":"chat","replay":2}`))
	f.Add([]byte(`{"v":2,"action":"subscribe","id":"1","channel":"chat"}`))
	f.Add([]byte(`{"v":2,"action":"subscribe","id":"1","channel":"chat","resume":"0193fd8c-2075-7000-8000-000000000042"}`))
	f.Add([]byte(`{"v":2,"action":"message","id":"2","channel":"chat","event":"send","payload":{}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		request, err := ws.DecodeRequest(data, 64<<10)
		if err == nil {
			if request.Version != ws.ProtocolVersion || request.ID == "" || request.Channel == "" {
				t.Fatal("incomplete accepted frame")
			}
			if request.Action != ws.Subscribe && request.Action != ws.Unsubscribe && request.Action != ws.Message {
				t.Fatal("unknown accepted action")
			}
			if request.Resume != nil && (request.Action != ws.Subscribe || request.Replay != nil || request.Resume.IsZero()) {
				t.Fatal("accepted a resume that is not a lone subscribe position")
			}
		}
	})
}

func TestResumeIdentityIsCaseInsensitiveAndTyped(t *testing.T) {
	lower, err := ws.DecodeRequest([]byte(`{"v":2,"action":"subscribe","id":"a","channel":"chat","resume":"0193fd8c-2075-7000-8000-000000000042"}`), 4096)
	if err != nil || lower.Resume == nil || lower.Resume.String() != "0193fd8c-2075-7000-8000-000000000042" {
		t.Fatal("resume position not decoded to the typed message id", err)
	}
	upper, err := ws.DecodeRequest([]byte(`{"v":2,"action":"subscribe","id":"a","channel":"chat","resume":"0193FD8C-2075-7000-8000-000000000042"}`), 4096)
	if err != nil || upper.Resume == nil || *upper.Resume != *lower.Resume {
		t.Fatal("uppercase hex must resolve to the same id")
	}
	if _, err := ws.DecodeRequest([]byte(`{"v":1,"action":"subscribe","id":"a","channel":"chat","resume":"0193fd8c-2075-7000-8000-000000000042"}`), 4096); !errors.Is(err, ws.UnsupportedVersion) {
		t.Fatal("version 1 must be refused, resume or not")
	}
}
