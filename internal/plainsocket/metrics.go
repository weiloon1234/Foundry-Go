package plainsocket

import (
	ws "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

// Classifications describe a decision by the owning listener. Neither wire
// data nor an application's close reason can enter a metric label.
type closeClass uint8

const (
	normal closeClass = iota
	applicationClose
	sessionExpiry
	rateExceeded
	assemblyTimeout
	capacityExceeded
	descriptorRejected
	binaryFrame
	oversized
	invalidText
	draining
	peerClose
	transportLost
	heartbeatTimeout
	internalFailure
	closeClasses
)

// closeCauses gives each class its name for the application and in the metrics.
var closeCauses = [closeClasses]plain.CloseCause{
	normal:             plain.HandlerReturned,
	applicationClose:   plain.ApplicationClosed,
	sessionExpiry:      plain.Expired,
	rateExceeded:       plain.RateExceeded,
	assemblyTimeout:    plain.AssemblyTimeout,
	capacityExceeded:   plain.CapacityExceeded,
	descriptorRejected: plain.MessageRejected,
	binaryFrame:        plain.BinaryMessage,
	oversized:          plain.MessageTooLarge,
	invalidText:        plain.InvalidText,
	draining:           plain.ServerStopping,
	peerClose:          plain.PeerClosed,
	transportLost:      plain.TransportLost,
	heartbeatTimeout:   plain.PongTimeout,
	internalFailure:    plain.InternalFailure,
}

func (p *Peer) Outcome() observability.Outcome {
	switch p.class {
	case internalFailure, transportLost:
		return observability.Failed
	case sessionExpiry, assemblyTimeout, heartbeatTimeout:
		return observability.TimedOut
	case normal, peerClose:
		return observability.Succeeded
	case draining:
		return observability.Cancelled
	case applicationClose:
		if p.closeCode == ws.StatusNormalClosure {
			return observability.Succeeded
		}
	}
	return observability.Rejected
}

// Refusal classifies a plain endpoint refusal decided before domain work begins.
type Refusal uint8

const (
	InvalidRequest Refusal = iota
	OriginOffered
	Unavailable
	Capacity
	Handoff
	Transport
	Admission
	refusalClasses
)

func (l *Listener) Refused(reason Refusal) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusals[reason]++
}

type snapshot struct {
	owners, frames, retained, reserved int
	closed                             [closeClasses]uint64
	refused                            [refusalClasses]uint64
}

func (l *Listener) snapshot() snapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := snapshot{owners: len(l.peers), closed: l.closes, refused: l.refusals}
	for p := range l.peers {
		s.frames += p.inCount + p.outCount
		if p.preparingExpiry {
			s.frames++
		}
		if p.preparingFinal || p.expiryFinal != nil || p.terminal != nil {
			s.frames++
		}
		s.retained += p.retained + len(p.expiryFinal) + len(p.terminal)
	}
	s.reserved = l.bytes - s.retained
	return s
}

func (l *Listener) RegisterCollector(rec *observability.Recorder) error {
	return rec.RegisterCollector("foundry.plain_socket", func(w *observability.MetricWriter) {
		s := l.snapshot()
		w.Gauge("foundry_plain_socket_owners", "Admitted handoffs and connections through actual work exit.", float64(s.owners))
		w.Gauge("foundry_plain_socket_frames", "Outstanding application messages including active codecs and writes.", float64(s.frames))
		w.Gauge("foundry_plain_socket_retained_bytes", "Retained wire bytes across all endpoints.", float64(s.retained))
		w.Gauge("foundry_plain_socket_reserved_bytes", "Charged wire credit beyond retained payloads.", float64(s.reserved))
		for i, cause := range closeCauses {
			w.Counter("foundry_plain_socket_closes_total", "Completed plain socket lifetimes by local outcome.", float64(s.closed[i]), observability.Label{Name: "reason", Value: string(cause)})
		}
		for i, name := range [...]string{
			InvalidRequest: "invalid",
			OriginOffered:  "origin",
			Unavailable:    "unavailable",
			Capacity:       "capacity",
			Handoff:        "handoff",
			Transport:      "transport",
			Admission:      "admission",
		} {
			w.Counter("foundry_plain_socket_refusals_total", "Refused handoffs by local outcome.", float64(s.refused[i]), observability.Label{Name: "reason", Value: name})
		}
	})
}
