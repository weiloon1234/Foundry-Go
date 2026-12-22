package http

import (
	"context"
	"net/netip"
	"strings"
	"unicode"
)

// SecurityRequestEvent is explicitly opt-in. Path excludes the query, is bounded
// and has control characters removed. It remains untrusted and may contain
// private path values: observers must classify/redact it before retaining it.
// ClientIP uses the same trusted-proxy policy as admission, including early rejects.
type SecurityRequestEvent struct {
	// Request is the same event that ObserveRequest receives for this request.
	Request RequestEvent
	// ClientIP is the client address as resolved by the WithAdmissionProxy policy, or else the socket peer.
	// It is invalid when the peer has no IP address.
	ClientIP netip.Addr
	// Path is the escaped request path without the query. It is untrusted and may contain private values.
	Path string
	// PathTruncated is true when Path was cut to MaxSecurityPathBytes.
	PathTruncated bool
}

// SecurityRequestObserver extends RequestObserver without changing default
// payload-free observations. Both callbacks run once under request ownership.
type SecurityRequestObserver interface {
	RequestObserver
	// ObserveSecurityRequest receives bounded security metadata for a completed request.
	ObserveSecurityRequest(context.Context, SecurityRequestEvent)
}

// MaxSecurityPathBytes is the longest SecurityRequestEvent.Path; a longer request path is cut to it.
const MaxSecurityPathBytes = 512

func boundedSecurityPath(path string) (string, bool) {
	truncated := len(path) > MaxSecurityPathBytes
	if truncated {
		path = path[:MaxSecurityPathBytes]
	}
	return strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return -1
		}
		return c
	}, path), truncated
}
