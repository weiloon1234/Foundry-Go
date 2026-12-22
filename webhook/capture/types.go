package capture

import (
	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// CaptureMode is the body disclosure policy a capture was stored under.
//
//foundry:enum
type CaptureMode string

const (
	// Redacted masks credential-named fields, shortens long values and
	// summarizes multipart files. It is the default for every prefix.
	Redacted CaptureMode = "redacted"
	// Full stores complete bodies within the capture limit exactly as received.
	// Only a Go declaration with http.FullCaptureBody selects it.
	Full CaptureMode = "full"
)

// CaptureBodyState says what a capture's stored body holds.
//
//foundry:enum
type CaptureBodyState string

const (
	// BodyEmpty is a complete request without body bytes.
	BodyEmpty CaptureBodyState = "empty"
	// BodyExact holds the complete body bytes exactly as received (full mode).
	BodyExact CaptureBodyState = "exact"
	// BodyJSON holds the redacted JSON document.
	BodyJSON CaptureBodyState = "json"
	// BodyForm holds redacted URL-encoded fields as a JSON array of
	// {"name","values"} objects.
	BodyForm CaptureBodyState = "form"
	// BodyMultipart holds a JSON array describing each part; file contents
	// are never stored.
	BodyMultipart CaptureBodyState = "multipart"
	// BodyOmitted stores nothing; CaptureBodyOmission says why.
	BodyOmitted CaptureBodyState = "omitted"
)

// CaptureBodyOmission explains why a body was not stored. Completeness comes
// only from an observed end of stream, never from a successful parse.
//
//foundry:enum
type CaptureBodyOmission string

const (
	// OmittedUnread: the request finished before capture read its body, as
	// with maintenance, capacity or declared-length rejections.
	OmittedUnread CaptureBodyOmission = "unread"
	// OmittedOverCaptureLimit: the body exceeded the configured capture limit.
	OmittedOverCaptureLimit CaptureBodyOmission = "over_capture_limit"
	// OmittedBodyLimit: the server body limit stopped reading.
	OmittedBodyLimit CaptureBodyOmission = "body_limit"
	// OmittedClientDisconnect: the client closed the stream early.
	OmittedClientDisconnect CaptureBodyOmission = "client_disconnect"
	// OmittedReadTimeout: the read deadline expired.
	OmittedReadTimeout CaptureBodyOmission = "read_timeout"
	// OmittedReadFailed: another transport read failure.
	OmittedReadFailed CaptureBodyOmission = "read_failed"
	// OmittedContentEncoded: redacted mode cannot inspect compressed bodies.
	OmittedContentEncoded CaptureBodyOmission = "content_encoded"
	// OmittedUnsupportedMediaType: redacted mode stores only JSON, URL-encoded
	// and multipart form bodies.
	OmittedUnsupportedMediaType CaptureBodyOmission = "unsupported_media_type"
	// OmittedMalformed: the body did not parse as its declared media type and
	// is never stored raw.
	OmittedMalformed CaptureBodyOmission = "malformed"
	// OmittedRedactionLimit: nesting, token, part or output bounds were exceeded.
	OmittedRedactionLimit CaptureBodyOmission = "redaction_limit"
)

// CaptureResponseState records how the handler's response ended. It
// describes writes the server accepted, not delivery to the caller.
//
//foundry:enum
type CaptureResponseState string

const (
	// ResponseComplete: the handler returned and every write was accepted.
	ResponseComplete CaptureResponseState = "complete"
	// ResponseWriteFailed: writing the response returned an error, so the caller
	// may have received only part of it.
	ResponseWriteFailed CaptureResponseState = "write_failed"
	// ResponseAborted: a raw panic aborted the connection.
	ResponseAborted CaptureResponseState = "aborted"
	// ResponseHijacked: the handler took over the connection.
	ResponseHijacked CaptureResponseState = "hijacked"
)

// CaptureOmission marks request or response metadata that was cut to its
// bound or left out.
//
//foundry:enum
type CaptureOmission string

const (
	// MethodTruncated: the request method was cut at 32 bytes.
	MethodTruncated CaptureOmission = "method_truncated"
	// PathTruncated: the escaped request path was cut at 4 KiB.
	PathTruncated CaptureOmission = "path_truncated"
	// QueryTruncated: the query was cut at 16 KiB, losing its last partial pair,
	// or held more than 128 distinct names.
	QueryTruncated CaptureOmission = "query_truncated"
	// QueryMalformed: the query had an invalid percent escape, so no query values
	// were stored.
	QueryMalformed CaptureOmission = "query_malformed"
	// HeadersTruncated: request headers exceeded the capture bounds, such as 128
	// names, 128 values or 16 KiB in total.
	HeadersTruncated CaptureOmission = "headers_truncated"
	// ContentTypeTruncated: the request Content-Type was cut at 256 bytes.
	ContentTypeTruncated CaptureOmission = "content_type_truncated"
	// ContentEncodingTruncated: the request Content-Encoding was cut at 256 bytes.
	ContentEncodingTruncated CaptureOmission = "content_encoding_truncated"
	// ResponseTruncated: the response body was longer than the 4 KiB head kept.
	ResponseTruncated CaptureOmission = "response_truncated"
	// ResponseMetadataTruncated: the response Content-Type, Content-Encoding or
	// headers were cut to their bounds.
	ResponseMetadataTruncated CaptureOmission = "response_metadata_truncated"
)

// CapturedRequestFilters narrows the list. From is required and the window
// spans at most 30 days; without Until there is no upper bound and the window is
// measured to the request time.
//
// Example: capture.CapturedRequestFilters{From: since, Method: value.Set("POST")}
//
//foundry:query
type CapturedRequestFilters struct {
	From  temporal.DateTime                 `query:"from"`
	Until value.Optional[temporal.DateTime] `query:"until"`
	// Method matches the request method exactly.
	Method value.Optional[string] `query:"method"`
	// PathPrefix matches captures whose escaped path starts with this text.
	PathPrefix value.Optional[string]      `query:"path_prefix"`
	Status     value.Optional[int32]       `query:"status"`
	Mode       value.Optional[CaptureMode] `query:"mode"`
}

// CapturedRequestPath binds the show route's request ID.
//
//foundry:path pattern=/{request}
type CapturedRequestPath struct {
	Request attribution.RequestID `path:"request"`
}

// CapturedRequest is one list item and the head of a detail. It never
// carries headers, query values or bodies.
//
//foundry:dto
type CapturedRequest struct {
	// RequestID is the server-generated ID also sent in the X-Request-ID response
	// header; the show route takes it.
	RequestID attribution.RequestID `json:"request_id"`
	// ReceivedAt is when the HTTP server began handling the request; the list
	// filters and orders by it.
	ReceivedAt temporal.DateTime `json:"received_at"`
	// Method is the request method as sent, cut at 32 bytes.
	Method string `json:"method"`
	// Path is the escaped request path as sent, at most 4 KiB.
	Path string `json:"path"`
	// Route is the matched route ID; null when no route matched.
	Route value.Nullable[string] `json:"route"`
	// ClientIP is the caller's address as resolved by the trusted-proxy settings,
	// else the connection peer; null when it could not be determined.
	ClientIP value.Nullable[string] `json:"client_ip"`
	// Status is the committed response status; null when none was sent.
	Status value.Nullable[int32] `json:"status"`
	// Outcome classifies how the request ended, for example succeeded, rejected
	// (a 4xx status), failed (a 5xx status), timed_out or panicked.
	Outcome observability.Outcome `json:"outcome"`
	// ResponseState says whether the response completed, failed to write, was
	// aborted or had its connection taken over by the handler.
	ResponseState CaptureResponseState `json:"response_state"`
	// DurationMS is the time from receipt until the request finished, in whole
	// milliseconds.
	DurationMS int64 `json:"duration_ms"`
	// Mode is the disclosure mode this capture was stored under; the force_redacted
	// setting stores Redacted even for a full-body prefix.
	Mode CaptureMode `json:"mode"`
	// BodyState says what CapturedRequestDetail.Body holds.
	BodyState CaptureBodyState `json:"body_state"`
	// BodyOmission is set exactly when BodyState is omitted.
	BodyOmission value.Nullable[CaptureBodyOmission] `json:"body_omission"`
	// DeclaredBytes is the request Content-Length; null when absent.
	DeclaredBytes value.Nullable[int64] `json:"declared_bytes"`
	// MeasuredBytes is the body size, known only after the end of the stream.
	MeasuredBytes value.Nullable[int64] `json:"measured_bytes"`
	// ObservedBytes counts body bytes read from the client.
	ObservedBytes int64 `json:"observed_bytes"`
	// DroppedBefore counts captures the writing process lost after its
	// previous stored capture and before this one.
	DroppedBefore int64 `json:"dropped_before"`
}

// CapturedField is one header, query or form name with its values. Masked
// credential values read "[masked]".
//
//foundry:dto
type CapturedField struct {
	// Name is the canonical header name or the decoded query parameter name.
	Name string `json:"name"`
	// Values holds the retained values in order. A query value longer than the
	// value_bytes setting reads "[omitted N bytes]".
	Values []string `json:"values"`
}

// CapturedRequestDetail is one capture with its stored metadata and bodies.
// Body and ResponseHead are base64 in JSON. The response head is the first
// 4 KiB the server accepted for writing; it is not redacted.
//
//foundry:dto
type CapturedRequestDetail struct {
	// Request is the summary the list returns for this capture.
	Request CapturedRequest `json:"request"`
	// Headers are the request headers in name order, with credential values masked,
	// within the capture bounds of 128 names and 16 KiB.
	Headers []CapturedField `json:"headers"`
	// Query holds the decoded query parameters in first-appearance order, with
	// credential values masked; it is empty when the query was malformed.
	Query []CapturedField `json:"query"`
	// ContentType is the request Content-Type, cut at 256 bytes; empty when absent.
	ContentType string `json:"content_type"`
	// ContentEncoding is the request Content-Encoding, cut at 256 bytes; empty
	// when absent.
	ContentEncoding string `json:"content_encoding"`
	// Body holds what Request.BodyState describes: the exact bytes or a redacted
	// JSON rendering. It is empty for BodyEmpty and BodyOmitted.
	Body []byte `json:"body"`
	// ResponseContentType is the Content-Type set when the response was committed,
	// cut at 256 bytes; empty when the application set none.
	ResponseContentType string `json:"response_content_type"`
	// ResponseEncoding is the Content-Encoding set when the response was committed,
	// cut at 256 bytes; empty when the application set none.
	ResponseEncoding string `json:"response_encoding"`
	// ResponseBytes counts the response body bytes the server accepted for writing,
	// including those beyond ResponseHead.
	ResponseBytes int64 `json:"response_bytes"`
	// ResponseHead is the start of the response body; it is empty for a HEAD request.
	ResponseHead []byte `json:"response_head"`
	// ResponseHeaders are the headers the application set when the response
	// was committed, unmasked. Transport headers net/http adds afterwards
	// (Date, Content-Length, a sniffed Content-Type) are not included.
	ResponseHeaders []CapturedField `json:"response_headers"`
	// Omissions lists what was cut or left out apart from the request body, which
	// Request.BodyOmission describes; empty when nothing was.
	Omissions []CaptureOmission `json:"omissions"`
}
