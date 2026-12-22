package attachments

import (
	"context"
	"io"
	"net/url"
	"path"

	"github.com/weiloon1234/Foundry-Go/httpclient"
	"github.com/weiloon1234/Foundry-Go/internal/filename"
	"github.com/weiloon1234/Foundry-Go/internal/upload"
	"github.com/weiloon1234/Foundry-Go/model"
)

// RemoteSource names a remote file to import. URL is untrusted input, so
// Client must enforce a restricted destination policy (for example
// httpclient.PublicDestinations) that keeps imports away from internal
// services. OriginalName defaults to the URL's last path segment.
type RemoteSource struct {
	// Client is required. A client without a restricted destination policy is refused with fault.Invalid.
	Client *httpclient.Client
	// URL is fetched with GET through Client. It is an absolute http or https address; when the client has a BaseURL it
	// must instead be a path relative to it, and an absolute address is refused.
	URL string
	// OriginalName replaces that default and is validated like Upload.OriginalName. A URL without a usable segment
	// gives "download".
	OriginalName string
}

// AddFromURL downloads one remote file within the collection's MaxBytes and
// adds it exactly like Add. Acceptance is detected from the downloaded bytes;
// the response Content-Type is only a hint. Redirects and non-2xx responses
// fail without adding a file. Manager admission covers the complete download,
// validation, storage and publication, retaining one owned temporary file. Image
// processing remains subject to the image engine's separate limits.
func (c Collection[M, K]) AddFromURL(ctx context.Context, m *Manager, owner model.Reference[M, K], source RemoteSource) (Result[M, K], error) {
	if err := c.check(m); err != nil {
		return Result[M, K]{}, err
	}
	if !source.Client.RestrictsDestinations() {
		return Result[M, K]{}, invalid()
	}
	request := source.Client.Get(source.URL)
	if err := request.Validate(); err != nil {
		return Result[M, K]{}, err
	}
	name := source.OriginalName
	if name == "" {
		name = remoteName(source.URL)
	}
	var result Result[M, K]
	err := m.runUpload(ctx, c.definition.policy, "attachment remote upload", func(ctx context.Context) error {
		locale, err := c.localeName(ctx, m)
		if err != nil {
			return err
		}
		input, err := prepareMetadata(Upload{OriginalName: name})
		if err != nil {
			return err
		}
		candidate, err := prepareCaptured(ctx, m, c.definition.policy, input, true, func(batch *upload.Batch) (upload.File, error) {
			return batch.CaptureFrom(ctx, name, func(destination io.Writer) (string, error) {
				downloaded, err := source.Client.Download(ctx, request, destination, inputMaximum(c.definition.policy))
				return downloaded.Headers.Get("Content-Type"), err
			})
		})
		if err != nil {
			return err
		}
		return c.writePrepared(ctx, m, owner, locale, candidate, false, &result)
	})
	return result, err
}

// remoteName derives a display name from the URL's last path segment.
func remoteName(address string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return filename.Normalize("", "download")
	}
	return filename.Normalize(path.Base(parsed.Path), "download")
}
