package events

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
)

type outboxBoundary struct {
	name           string
	within, beyond json.RawMessage
}

func outboxBoundaries(limits jsonwire.Limits) []outboxBoundary {
	sized := func(n int) json.RawMessage {
		return json.RawMessage(strconv.Quote(strings.Repeat("x", n-len(strconv.Quote("")))))
	}
	nested := func(n int) json.RawMessage {
		return json.RawMessage(strings.Repeat("[", n) + "0" + strings.Repeat("]", n))
	}
	return []outboxBoundary{
		{"bytes", sized(limits.Bytes), sized(limits.Bytes + 1)},
		{"nodes", zeroArray(limits.Nodes - 1), zeroArray(limits.Nodes)},
		{"depth", nested(limits.Depth), nested(limits.Depth + 1)},
	}
}

func zeroArray(n int) json.RawMessage {
	return json.RawMessage("[" + strings.Repeat("0,", n-1) + "0]")
}

func TestOutboxPayloadLimitFitsBothJobPayloads(t *testing.T) {
	budget := outboxBudget()
	t.Logf("delivery overhead: %+v, listener overhead: %+v, limits: %+v", budget.delivery, budget.listener, budget.limits)
	name := strings.Repeat("x", identifier.MaxSemanticBytes)
	policy := largestEventJobPolicy()
	ctx := largestEventJobOrigin(t.Context())
	for _, fixture := range outboxBoundaries(budget.limits) {
		t.Run(fixture.name, func(t *testing.T) {
			if _, err := jsonwire.ParseRawWithin(fixture.within, budget.limits); err != nil {
				t.Fatal("boundary event failed storage validation", err)
			}
			if _, err := jsonwire.ParseRawWithin(fixture.beyond, budget.limits); !errors.Is(err, fault.Invalid) {
				t.Fatal("storage validation accepted an event beyond the limit", err)
			}
			capture := func(payload json.RawMessage) (error, error) {
				_, deliveryErr := QueuedOutboxDefinition(policy).Capture(ctx, queuedEvent{
					MessageID:   model.IDFromBytes[publisher.Publication]([16]byte{1}),
					Destination: outbox.Destination(name), Name: Name(name),
					Version: math.MaxUint32, Payload: payload,
				}, jobs.Options[queuedEvent]{})
				_, listenerErr := ListenerDefinition(policy).Capture(ctx, queuedListener{
					Name: Name(name), Listener: ListenerID(name), Version: math.MaxUint32, Payload: payload,
				}, jobs.Options[queuedListener]{})
				return deliveryErr, listenerErr
			}
			if delivery, listener := capture(fixture.within); delivery != nil || listener != nil {
				t.Fatal("boundary event did not fit both jobs", delivery, listener)
			}
			if delivery, listener := capture(fixture.beyond); delivery == nil && listener == nil {
				t.Fatal("both jobs accepted an event beyond the declared limit")
			}
		})
	}
}
