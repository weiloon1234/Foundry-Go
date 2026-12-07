package events

import (
	"context"
	"encoding/json"
	"math"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/internal/sqlvalue"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
)

type jobFootprint struct {
	payload  jsonwire.Limits
	envelope jsonwire.Limits
}

type eventOutboxBudget struct {
	limits             jsonwire.Limits
	delivery, listener jobFootprint
}

var outboxBudget = sync.OnceValue(func() eventOutboxBudget {
	bounds := jsonwire.DefaultLimits()
	name := strings.Repeat("a", identifier.MaxSemanticBytes)
	policy := largestEventJobPolicy()
	ctx := largestEventJobOrigin(context.Background())
	delivery := QueuedOutboxDefinition(policy)
	listener := ListenerDefinition(policy)
	measureDelivery := func(sample json.RawMessage) jobFootprint {
		pending := mustMeasure(delivery.Capture(ctx, queuedEvent{
			MessageID:   model.IDFromBytes[publisher.Publication]([16]byte{1}),
			Destination: outbox.Destination(name),
			Name:        Name(name),
			Version:     math.MaxUint32,
			Payload:     sample,
		}, jobs.Options[queuedEvent]{}))
		return measureEventJob(pending.Envelope(), bounds)
	}
	measureListener := func(sample json.RawMessage) jobFootprint {
		pending := mustMeasure(listener.Capture(ctx, queuedListener{
			Name: Name(name), Listener: ListenerID(name), Version: math.MaxUint32, Payload: sample,
		}, jobs.Options[queuedListener]{}))
		return measureEventJob(pending.Envelope(), bounds)
	}

	// Subtract the overhead of each real encoding from its own ceiling, then
	// use the smaller remainder per dimension across the two jobs.
	sample := json.RawMessage("0")
	deliveryCost := eventJobOverhead(sample, measureDelivery, bounds)
	listenerCost := eventJobOverhead(sample, measureListener, bounds)
	limits := jsonwire.Limits{
		Bytes: min(jobs.MaxPayloadBytes-max(deliveryCost.payload.Bytes, listenerCost.payload.Bytes),
			bounds.Bytes-max(deliveryCost.envelope.Bytes, listenerCost.envelope.Bytes)),
		Nodes: bounds.Nodes - max(deliveryCost.envelope.Nodes, listenerCost.envelope.Nodes),
		Depth: bounds.Depth - max(deliveryCost.envelope.Depth, listenerCost.envelope.Depth),
	}
	return eventOutboxBudget{limits: limits, delivery: deliveryCost, listener: listenerCost}
})

func eventJobOverhead(sample json.RawMessage, measure func(json.RawMessage) jobFootprint, bounds jsonwire.Limits) jobFootprint {
	base := measure(sample)
	scalar := mustMeasure(jsonwire.Inspect(sample, bounds))
	// A nested sample deeper than the surrounding metadata isolates the
	// actual depth added along the payload path.
	n := base.envelope.Depth + 1
	nested := json.RawMessage(strings.Repeat("[", n) + string(sample) + strings.Repeat("]", n))
	deep := measure(nested)
	depth := mustMeasure(jsonwire.Inspect(nested, bounds)).Depth
	return jobFootprint{
		payload: jsonwire.Limits{
			Bytes: base.payload.Bytes - scalar.Bytes, Nodes: base.payload.Nodes - scalar.Nodes, Depth: deep.payload.Depth - depth,
		},
		envelope: jsonwire.Limits{
			Bytes: base.envelope.Bytes - scalar.Bytes, Nodes: base.envelope.Nodes - scalar.Nodes, Depth: deep.envelope.Depth - depth,
		},
	}
}

func measureEventJob(envelope jobs.Envelope, bounds jsonwire.Limits) jobFootprint {
	return jobFootprint{
		payload:  mustMeasure(jsonwire.Inspect([]byte(envelope.PayloadJSON()), bounds)),
		envelope: mustMeasure(jsonwire.Inspect(mustMeasure(envelope.MarshalJSON()), bounds)),
	}
}

func largestEventJobPolicy() jobs.Policy {
	// Splitting MaxDelay keeps both jitter and every backoff at the maximum
	// serialized width while satisfying the combined delay limit.
	jitter := jobs.MaxDelay / 2
	backoff := make([]time.Duration, jobs.MaxAttempts)
	for i := range backoff {
		backoff[i] = jobs.MaxDelay - jitter
	}
	return jobs.Policy{
		Queue: jobs.Queue(strings.Repeat("q", identifier.MaxSemanticBytes)), Attempts: jobs.MaxAttempts,
		Timeout: jobs.MaxTimeout, Backoff: backoff, Jitter: jitter, MaxExceptions: jobs.MaxAttempts,
		// A fixed offset uses the longer RFC3339 zone form retained by Policy.
		RetryUntil: time.Date(9999, time.December, 31, 23, 59, 59, 999999999, time.FixedZone("", int(time.Hour/time.Second))),
	}
}

func largestEventJobOrigin(ctx context.Context) context.Context {
	// Model provenance allows both a subject and guard. Use the full SQL key
	// budget and request text that expands to the widest JSON escapes.
	name := strings.Repeat("m", sqlname.MaxBytes)
	key := mustMeasure(sqlvalue.Encode(""))
	key.Text = "x" // Ensure the text member is included when measuring overhead.
	encoded := mustMeasure(json.Marshal(key))
	key.Text = strings.Repeat("x", model.MaxIdentityKeyBytes-len(encoded)+len(key.Text))
	identity := mustMeasure(model.ParseIdentity(name+"."+name, string(mustMeasure(json.Marshal(key)))))
	origin := mustMeasure((attribution.Origin{}).WithIdentity(identity))
	origin = mustMeasure(origin.WithGuard(attribution.GuardName(strings.Repeat("g", identifier.MaxSemanticBytes))))
	origin = mustMeasure(origin.WithRequest(attribution.Request{
		ID:        attribution.RequestID(strings.Repeat("<", attribution.MaxRequestIDBytes)),
		IP:        netip.MustParseAddr("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"),
		UserAgent: strings.Repeat("<", attribution.MaxUserAgentBytes),
	}))
	return mustMeasure(attribution.WithContext(ctx, origin))
}

// mustMeasure is used only with framework-owned samples assembled from validated maxima.
func mustMeasure[T any](sample T, err error) T {
	if err != nil {
		panic(err)
	}
	return sample
}
