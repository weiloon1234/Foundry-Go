package httpcapture

import (
	"net/netip"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/value"
)

type Metadata struct {
	// RequestID is the kernel's request ID; the stored row takes it as its ID.
	RequestID attribution.RequestID
	// ReceivedAt is when the kernel began handling the request.
	ReceivedAt time.Time
	// Prefix is the matched capture declaration's prefix without a trailing slash; it is not stored.
	Prefix string
	// Full means the declaration selected FullCaptureBody; settings may still force redaction.
	Full bool
	// Method is the request method, cut to 32 bytes.
	Method string
	// EscapedPath is the escaped URL path, cut to 4 KiB.
	EscapedPath string
	// RawQuery is the URL query, still unmasked, cut to 16 KiB.
	RawQuery string
	// ClientIP is the peer address, or the client address the trusted-proxy policy resolved.
	ClientIP netip.Addr
	// Headers is the bounded request header snapshot, still unmasked.
	Headers []Field
	// ContentType is the request's Content-Type, cut to 256 bytes.
	ContentType string
	// ContentEncoding is the request's Content-Encoding, cut to 256 bytes.
	ContentEncoding string
	// DeclaredBytes is the request's Content-Length; null when unknown.
	DeclaredBytes value.Nullable[int64]
	// PathTruncated means EscapedPath was cut.
	PathTruncated bool
	// QueryTruncated means RawQuery was cut.
	QueryTruncated bool
	// HeadersTruncated means the header bounds dropped or shortened a request header.
	HeadersTruncated bool
	// MethodTruncated means Method was cut.
	MethodTruncated bool
	// ContentTypeTruncated means ContentType was cut.
	ContentTypeTruncated bool
	// ContentEncodingTruncated means ContentEncoding was cut.
	ContentEncodingTruncated bool
}

type BodyEnd uint8

const (
	NotRead BodyEnd = iota
	EOF
	OverCaptureLimit
	SourceFailure
)

type ReadFailure string

const (
	ReadFailed       ReadFailure = "read_failed"
	ReadTimeout      ReadFailure = "read_timeout"
	ClientDisconnect ReadFailure = "client_disconnect"
	BodyLimit        ReadFailure = "body_limit"
)

type Body struct {
	// Prefix is the raw preread body, at most the capture limit plus one byte; disclosure policy is applied
	// later.
	Prefix []byte
	// End says whether the body was read to its end, passed the limit, failed or was not read.
	End BodyEnd
	// ObservedBytes counts bytes read from the source; replayed reads are not counted again.
	ObservedBytes int64
	// MeasuredBytes is the whole body length, known only after its end was read.
	MeasuredBytes value.Nullable[int64]
	// ReadFailure classifies the source error when End is SourceFailure, and is empty otherwise.
	ReadFailure ReadFailure
}

type Completion struct {
	// Route is the matched route's ID; empty when no route matched.
	Route string
	// Result is the observed outcome of the request.
	Result observability.Result
	// Status is the committed response status; null when the request was aborted or hijacked before one.
	Status value.Nullable[uint16]
	// ResponseHead is the start of the response body, at most ResponseBytes (4 KiB); empty for HEAD.
	ResponseHead []byte
	// ResponseHeaders is the handler's header map at commit, before net/http adds transport headers.
	ResponseHeaders []Field
	// ResponseContentType is the Content-Type at commit, cut to 256 bytes.
	ResponseContentType string
	// ResponseEncoding is the Content-Encoding at commit, cut to 256 bytes.
	ResponseEncoding string
	// ResponseMetadataTruncated means the response content type, encoding or headers were cut.
	ResponseMetadataTruncated bool
	// ResponseTruncated means the response body was longer than ResponseHead keeps.
	ResponseTruncated bool
	// ResponseBytes counts bytes the HTTP writer accepted, which does not prove delivery.
	ResponseBytes int64
	// Hijacked means the handler took over the connection.
	Hijacked bool
	// Aborted means the handler did not return normally.
	Aborted bool
	// WriteFailed means writing the response returned an error.
	WriteFailed bool
	// Duration runs from ReceivedAt to the end of request handling.
	Duration time.Duration
}

// Snapshot is one inbound webhook request. Its loss count travels on the
// Record that carries it.
type Snapshot struct {
	// Metadata is the request line and headers, taken before the body is read.
	Metadata Metadata
	// Body is what was read of the request body.
	Body Body
	// Completion is the response and outcome, filled when request handling ends.
	Completion Completion
}
