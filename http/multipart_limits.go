package http

import (
	"math"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// MultipartLimits bounds the complete encoded body, individual files, buffered
// non-file fields, part counts and simultaneously open uploaded-file readers.
// Bytes includes MIME framing and headers. FieldsBytes bounds retained text and
// JSON bytes together; JSON parts additionally use EndpointLimits.Body's depth,
// node, step and issue limits. The standard MIME parser also owns its header
// limits; HeaderBytes bounds accepted normalized part headers after parsing,
// not the native parser's allocation before that check.
type MultipartLimits struct {
	// Bytes is the largest encoded request body, MIME framing included; a larger one is 413. The
	// route's body limit, 2 MiB by default, applies as well.
	Bytes int64
	// FileBytes is the largest single file, at most Bytes; a larger one is 413. While the request fits
	// into Bytes and the route's body limit, the answer has a "length" issue that names the part. Set
	// FileBytes above the largest file a validation rule accepts, so that a slightly larger file gets
	// the message of that rule.
	FileBytes int64
	// Parts is the most parts one request may send; more is 413. The default is 128.
	Parts int
	// Files is the most files one request may send, at most Parts; more is 413. The default is 16.
	Files int
	// Readers is the most readers of one request's uploaded files open at once; Open fails above it.
	Readers int
	// HeaderBytes is the most header bytes of one part; more is 413. The default is 32 KiB.
	HeaderBytes int
	// FieldBytes is the largest text or JSON part; a larger one is 413. The answer names the part as
	// for FileBytes, while the text and JSON parts before it leave at least FieldBytes of FieldsBytes.
	// The default is 64 KiB.
	FieldBytes int
	// FieldsBytes is the most bytes of all text and JSON parts together; more is 413. It must be
	// from FieldBytes to Bytes. The default is 256 KiB.
	FieldsBytes int
	// Issues is the most field diagnostics one failure returns.
	Issues int
}

// DefaultMultipartLimits returns upload, part, reader, header, field and issue bounds
// derived from default server settings.
func DefaultMultipartLimits() MultipartLimits {
	body := DefaultServerConfig().MaxBodyBytes
	return MultipartLimits{Bytes: body, FileBytes: body, Parts: 128, Files: 16, Readers: 16, HeaderBytes: DefaultServerConfig().MaxHeaderBytes, FieldBytes: 64 << 10, FieldsBytes: 256 << 10, Issues: 16}
}

// Validate checks positive multipart resource bounds and their size and count
// relationships.
func (l MultipartLimits) Validate() error {
	if l.Bytes <= 0 || l.FileBytes <= 0 || l.FileBytes > l.Bytes || l.Parts <= 0 || l.Files <= 0 || l.Files > l.Parts || l.Readers <= 0 || l.HeaderBytes <= 0 || l.FieldBytes <= 0 || l.FieldsBytes < l.FieldBytes || int64(l.FieldsBytes) > l.Bytes || int64(l.FieldBytes) == math.MaxInt64 || l.Issues <= 0 {
		return safeerror.NewFault(fault.Invalid, "invalid multipart resource limits")
	}
	return nil
}
