package http

import (
	"context"
	"io"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// DownloadContent describes one opened seekable representation. Ownership of
// Body transfers to Foundry when the source returns, including alongside an
// error. Before returning, the source owns cleanup of any resources it opens.
// Source reads must honor the context supplied to DownloadSource.
type DownloadContent struct {
	// Body is the seekable content; Foundry owns and closes it once the source returns.
	Body io.ReadSeekCloser
	// Name is the file name used in Content-Disposition unless the download overrides it.
	Name string
	// MediaType is the content's media type unless the download overrides it; the type in effect must be valid and one the endpoint declared, otherwise the response fails with an internal error.
	MediaType MediaType
	// Modified is sent as Last-Modified and answers date conditions; the zero time omits it.
	Modified time.Time
	// EntityTag is sent as ETag and answers tag conditions and If-Range; empty omits it, Download.WithEntityTag
	// replaces it and an unquoted tag fails the response with an internal error.
	EntityTag EntityTag
}

// DownloadSource opens content after a successful endpoint handler. It is not
// evaluated during route construction or when input/authorization fails.
type DownloadSource func(context.Context) (DownloadContent, error)

// Download is a deferred seekable file representation, not a JSON response DTO.
// Copies retain the source callback but open separate request-owned content.
type Download struct {
	err    error
	source DownloadSource
	filePresentation
	tag value.Optional[EntityTag]
}

// DownloadFrom binds a download source with default file presentation.
func DownloadFrom(source DownloadSource) Download {
	return Download{source: source, filePresentation: defaultFilePresentation()}
}

// WithName overrides display metadata only; it never changes the source path.
func (d Download) WithName(name string) Download { d.name = value.Set(name); return d }

// WithDisposition returns a download with the selected disposition.
func (d Download) WithDisposition(disposition Disposition) Download {
	d.disposition = disposition
	return d
}

// WithMediaType returns a download with an explicitly supplied media type.
func (d Download) WithMediaType(media MediaType) Download { d.media = value.Set(media); return d }

// WithEntityTag returns a download with an explicitly supplied entity tag.
func (d Download) WithEntityTag(tag EntityTag) Download { d.tag = value.Set(tag); return d }

// Validate checks the declaration without opening or reading its source.
func (d Download) Validate() error {
	if d.err != nil {
		return d.err
	}
	if d.source == nil {
		return safeerror.NewFault(fault.Invalid, "download requires a source")
	}
	if err := d.filePresentation.validate(); err != nil {
		return err
	}
	if tag, supplied := d.tag.Get(); supplied {
		if err := tag.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// MarshalJSON prevents accidental serialization of a deferred file response.
func (Download) MarshalJSON() ([]byte, error) {
	return nil, safeerror.NewFault(fault.Invalid, "download requires a file response contract")
}
