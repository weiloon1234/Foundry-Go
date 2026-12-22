package storage

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Visibility is access intent. Foundry never changes object ACLs/bucket policy.
// Private disks reject stable public URLs even if their adapter has a CDN base.
type Visibility uint8

const (
	// Private is the zero Visibility: Disk.PublicURL refuses the disk with Forbidden, so access goes through other means such as signed links.
	Private Visibility = iota
	// Public lets Disk.PublicURL return stable public URLs when the disk's adapter supplies them.
	Public
)

// PublicBase is an explicitly configured public bucket/CDN root. It is not
// inferred from an authenticated API endpoint and does not make a bucket public.
// Object keys are encoded once as literal path text, including percent signs.
// A literal '+' is encoded as %2B because some CDNs and S3-compatible servers
// decode a path '+' as a space.
type PublicBase struct{ address string }

// ParsePublicBase validates an HTTP base URL without query, credentials, fragment or
// dot path segments.
func ParsePublicBase(address string) (PublicBase, error) {
	parsed, err := parseStorageURL(address)
	if err != nil {
		return PublicBase{}, err
	}
	if parsed.RawQuery != "" {
		return PublicBase{}, newFailure(Invalid, SignOperation, NotApplicable, nil)
	}
	for _, part := range strings.Split(parsed.Path, "/") {
		if part == "." || part == ".." {
			return PublicBase{}, newFailure(Invalid, SignOperation, NotApplicable, nil)
		}
	}
	return PublicBase{address: address}, nil
}

// IsZero reports whether no public base is configured.
func (b PublicBase) IsZero() bool { return b.address == "" }

// URL appends a validated key, encoding its literal identity once.
func (b PublicBase) URL(key ObjectKey) (string, error) {
	if err := key.Validate(); err != nil {
		return "", err
	}
	parsed, err := parseStorageURL(b.address)
	if err != nil {
		return "", err
	}
	escaped := strings.ReplaceAll((&url.URL{Path: key.String()}).EscapedPath(), "+", "%2B")
	raw := strings.TrimRight(parsed.EscapedPath(), "/") + "/" + escaped
	path, err := url.PathUnescape(raw)
	if err != nil {
		return "", newFailure(Invalid, SignOperation, NotApplicable, err)
	}
	parsed.Path, parsed.RawPath = path, raw
	return parsed.String(), nil
}
func parseStorageURL(address string) (*url.URL, error) {
	if len(address) == 0 || len(address) > 32<<10 {
		return nil, newFailure(Invalid, SignOperation, NotApplicable, nil)
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.Scheme != "https" && parsed.Scheme != "http" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" || parsed.Opaque != "" {
		return nil, newFailure(Invalid, SignOperation, NotApplicable, err)
	}
	return parsed, nil
}

// URLProvider supplies stable public addresses without changing provider access policies.
type URLProvider interface {
	// PublicURL returns the configured stable public address for key.
	PublicURL(context.Context, ObjectKey) (string, error)
}

// SignedURLProvider produces a read-only bearer URL. A URL remains usable until
// expiry/credential revocation even if the framework disk subsequently closes.
type SignedURLProvider interface {
	// TemporaryURL returns a signed read URL constrained by options.
	TemporaryURL(context.Context, ObjectKey, LinkOptions) (TemporaryURL, error)
}

// LinkOptions bounds one signed read. ResponseContentType and
// ResponseContentDisposition are signed provider response overrides (for
// example to force a download filename); use RFC 8187 encoding for non-ASCII
// filenames. They never change stored object metadata.
type LinkOptions struct {
	// ExpiresIn is the required lifetime, from one second to MaxLinkLifetime; S3 shortens it to the
	// expiry of temporary credentials.
	ExpiresIn time.Duration
	// Version links to that retained version; empty links to the object that is current when
	// fetched. It needs Capabilities.Versions.
	Version VersionID
	// ResponseContentType overrides the Content-Type of the download response; empty keeps the
	// stored one.
	ResponseContentType MediaType
	// ResponseContentDisposition overrides Content-Disposition in printable ASCII of at most 1024
	// bytes; empty keeps the stored one.
	ResponseContentDisposition string
}

// MaxLinkLifetime is the longest ExpiresIn of a signed read link, upload link or upload form.
const MaxLinkLifetime = 7 * 24 * time.Hour

// Validate checks link lifetime, response overrides and version syntax.
func (o LinkOptions) Validate() error {
	if o.ExpiresIn < time.Second || o.ExpiresIn > MaxLinkLifetime || !headerText(o.ResponseContentDisposition) {
		return newFailure(Invalid, SignOperation, NotApplicable, nil)
	}
	if o.ResponseContentType != "" {
		if err := o.ResponseContentType.Validate(); err != nil {
			return newFailure(Invalid, SignOperation, NotApplicable, err)
		}
	}
	return o.Version.Validate()
}

// SignedUploadProvider produces a presigned single-request upload. The exact
// size, media type, optional checksum metadata and optional absence condition
// are signed; the client must send UploadLink.Headers unchanged.
type SignedUploadProvider interface {
	// TemporaryUploadURL returns a signed bearer PUT request constrained by options.
	TemporaryUploadURL(context.Context, ObjectKey, UploadLinkOptions) (UploadLink, error)
}

// UploadLinkOptions describes a direct client upload. ContentType and Size are
// required and exact; Size must be at least one byte (a zero length is not
// signed, so an empty link would accept any size). Checksum is recorded as the object's full SHA-256
// metadata; the provider does not verify it, but complete framework reads do.
// Condition supports IfAbsent only where the disk supports conditional create.
type UploadLinkOptions struct {
	// ExpiresIn is the required lifetime, from one second to MaxLinkLifetime.
	ExpiresIn time.Duration
	// ContentType is required and signed; the client must send exactly this Content-Type.
	ContentType MediaType
	// Size is the required exact byte count, at least 1 and within the disk's MaxObjectBytes; S3
	// also caps it at 5 GiB.
	Size int64
	// Checksum is recorded as the object's SHA-256. The provider does not verify it; a complete
	// framework read does.
	Checksum value.Optional[SHA256]
	// Condition is zero or IfAbsent; an IfMatch condition is refused.
	Condition WriteCondition
}

// Validate checks lifetime, media type and a positive size within maximum, rejecting
// replacement conditions.
func (o UploadLinkOptions) Validate(maximum int64) error {
	if o.ExpiresIn < time.Second || o.ExpiresIn > MaxLinkLifetime || o.Condition.Match() != "" {
		return newFailure(Invalid, SignOperation, NotApplicable, nil)
	}
	// SigV4 omits Content-Length from the signature when it is zero, so an
	// empty upload link would accept any size. Store empty objects with Put.
	if o.Size < 1 {
		return newFailure(Invalid, SignOperation, NotApplicable, safeerror.NewFault(fault.Invalid, "an upload link requires a size of at least one byte"))
	}
	if o.Size > maximum {
		return newFailure(LimitExceeded, SignOperation, NotApplicable, nil)
	}
	if err := o.ContentType.Validate(); err != nil {
		return newFailure(Invalid, SignOperation, NotApplicable, err)
	}
	return nil
}

// UploadLink is a signed bearer upload request. Formatting redacts it and
// implicit JSON fails; explicitly return URL, Method and Headers in an
// authorized response DTO. The object is written by the client, not by this
// process: confirm it with Stat (and its checksum) before relying on it.
type UploadLink struct {
	address string
	method  string
	headers http.Header
	expires time.Time
}

// NewUploadLink validates a signed PUT request, copies headers and normalizes expiry to
// UTC.
func NewUploadLink(address, method string, headers http.Header, expires time.Time) (UploadLink, error) {
	if _, err := parseStorageURL(address); err != nil {
		return UploadLink{}, err
	}
	if method != http.MethodPut || expires.IsZero() || expires.Year() < 1 || expires.Year() > 9999 || len(headers) > 32 {
		return UploadLink{}, newFailure(Invalid, SignOperation, NotApplicable, nil)
	}
	for name, values := range headers {
		for _, value := range values {
			if !headerText(name) || !headerText(value) {
				return UploadLink{}, newFailure(Invalid, SignOperation, NotApplicable, nil)
			}
		}
	}
	return UploadLink{address: address, method: method, headers: headers.Clone(), expires: expires.UTC().Round(0)}, nil
}

// URL explicitly returns the bearer upload request address.
func (l UploadLink) URL() string { return l.address }

// Method returns the signed request method.
func (l UploadLink) Method() string { return l.method }

// Headers returns an independent copy of the signed request headers.
func (l UploadLink) Headers() http.Header { return l.headers.Clone() }

// ExpiresAt returns the stored upper bound on expiry.
func (l UploadLink) ExpiresAt() time.Time { return l.expires }

// String returns a label without exposing bearer credentials.
func (UploadLink) String() string { return "temporary storage upload URL" }

// Format writes a label without exposing bearer credentials.
func (UploadLink) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("temporary storage upload URL")) }

// LogValue returns a label without exposing bearer credentials.
func (UploadLink) LogValue() slog.Value { return slog.StringValue("temporary storage upload URL") }

// MarshalJSON rejects implicit export of bearer credentials.
func (UploadLink) MarshalJSON() ([]byte, error) {
	return nil, newFailure(Invalid, SignOperation, NotApplicable, nil)
}

// SignedFormProvider presigns a browser form upload (an HTML POST policy).
type SignedFormProvider interface {
	// TemporaryUploadForm returns a signed bearer form constrained by options.
	TemporaryUploadForm(context.Context, ObjectKey, UploadFormOptions) (UploadForm, error)
}

// UploadFormOptions constrains a direct browser form upload. The object key
// and ContentType are exact and the uploaded size must lie within
// [MinSize, MaxSize] (a signed content-length-range). Checksum, when set, is
// recorded as the object's full SHA-256 metadata; the provider does not verify
// it, but complete framework reads do. Form uploads take no write condition.
type UploadFormOptions struct {
	// ExpiresIn is the required lifetime, from one second to MaxLinkLifetime.
	ExpiresIn time.Duration
	// ContentType is required and signed into the form; the upload must use exactly this type.
	ContentType MediaType
	// MinSize is the smallest accepted upload in bytes, from zero to MaxSize.
	MinSize int64
	// MaxSize is the required largest upload in bytes, at least 1 and within the disk's
	// MaxObjectBytes; S3 also caps it at 5 GiB.
	MaxSize int64
	// Checksum is recorded as the object's SHA-256. The provider does not verify it; a complete
	// framework read does.
	Checksum value.Optional[SHA256]
}

// Validate checks lifetime, media type and upload size bounds against maximum.
func (o UploadFormOptions) Validate(maximum int64) error {
	if o.ExpiresIn < time.Second || o.ExpiresIn > MaxLinkLifetime || o.MinSize < 0 || o.MaxSize < 1 || o.MinSize > o.MaxSize {
		return newFailure(Invalid, SignOperation, NotApplicable, nil)
	}
	if o.MaxSize > maximum {
		return newFailure(LimitExceeded, SignOperation, NotApplicable, nil)
	}
	if err := o.ContentType.Validate(); err != nil {
		return newFailure(Invalid, SignOperation, NotApplicable, err)
	}
	return nil
}

// FormField is one signed form value. Submit every field unchanged, then the
// file content last in the field named by UploadForm.FileField.
type FormField struct {
	// Name is the form field to send; names in one form are unique ignoring case and never "file".
	Name string
	// Value is the field's signed value, to be sent unchanged.
	Value string
}

const (
	maxFormFields     = 32
	maxFormValueBytes = 8 << 10
)

// UploadForm is a signed bearer form upload. Formatting redacts it and implicit
// JSON fails; explicitly return URL, Fields and FileField in an authorized
// response DTO. The object is written by the browser, not by this process:
// confirm it with Stat (and its checksum) before relying on it.
type UploadForm struct {
	address string
	fields  []FormField
	expires time.Time
}

// NewUploadForm validates and copies signed fields and normalizes expiry to UTC.
func NewUploadForm(address string, fields []FormField, expires time.Time) (UploadForm, error) {
	if _, err := parseStorageURL(address); err != nil {
		return UploadForm{}, err
	}
	if expires.IsZero() || expires.Year() < 1 || expires.Year() > 9999 || len(fields) == 0 || len(fields) > maxFormFields {
		return UploadForm{}, newFailure(Invalid, SignOperation, NotApplicable, nil)
	}
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		name := strings.ToLower(field.Name)
		if field.Name == "" || name == uploadFormFile || seen[name] || !headerText(field.Name) || !formText(field.Value) {
			return UploadForm{}, newFailure(Invalid, SignOperation, NotApplicable, nil)
		}
		seen[name] = true
	}
	return UploadForm{address: address, fields: slices.Clone(fields), expires: expires.UTC().Round(0)}, nil
}

const uploadFormFile = "file"

// URL explicitly returns the bearer upload form address.
func (f UploadForm) URL() string { return f.address }

// Fields returns an independent copy of the signed form fields.
func (f UploadForm) Fields() []FormField { return slices.Clone(f.fields) }

// FileField returns the field name used for file content.
func (UploadForm) FileField() string { return uploadFormFile }

// ExpiresAt returns the stored upper bound on expiry.
func (f UploadForm) ExpiresAt() time.Time { return f.expires }

// String returns a label without exposing bearer credentials.
func (UploadForm) String() string { return "temporary storage upload form" }

// Format writes a label without exposing bearer credentials.
func (UploadForm) Format(s fmt.State, _ rune) {
	_, _ = s.Write([]byte("temporary storage upload form"))
}

// LogValue returns a label without exposing bearer credentials.
func (UploadForm) LogValue() slog.Value { return slog.StringValue("temporary storage upload form") }

// MarshalJSON rejects implicit export of bearer credentials.
func (UploadForm) MarshalJSON() ([]byte, error) {
	return nil, newFailure(Invalid, SignOperation, NotApplicable, nil)
}
func formText(text string) bool {
	if len(text) > maxFormValueBytes {
		return false
	}
	for _, c := range []byte(text) {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

// TemporaryURL deliberately redacts formatting and rejects implicit JSON.
// Explicitly call URL when returning a link in an authorized response DTO.
// ExpiresAt is an upper bound: revoked/expired credentials may invalidate it sooner.
type TemporaryURL struct {
	address string
	expires time.Time
}

// NewTemporaryURL validates an HTTP URL and expiry, storing the expiry in UTC.
func NewTemporaryURL(address string, expires time.Time) (TemporaryURL, error) {
	if _, err := parseStorageURL(address); err != nil {
		return TemporaryURL{}, err
	}
	if expires.IsZero() || expires.Year() < 1 || expires.Year() > 9999 {
		return TemporaryURL{}, newFailure(Invalid, SignOperation, NotApplicable, nil)
	}
	return TemporaryURL{address: address, expires: expires.UTC().Round(0)}, nil
}

// URL explicitly returns the bearer read URL address.
func (u TemporaryURL) URL() string { return u.address }

// ExpiresAt returns the stored upper bound on expiry.
func (u TemporaryURL) ExpiresAt() time.Time { return u.expires }

// String returns a label without exposing bearer credentials.
func (TemporaryURL) String() string { return "temporary storage URL" }

// Format writes a label without exposing bearer credentials.
func (TemporaryURL) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("temporary storage URL")) }

// LogValue returns a label without exposing bearer credentials.
func (TemporaryURL) LogValue() slog.Value { return slog.StringValue("temporary storage URL") }

// MarshalJSON rejects implicit export of bearer credentials.
func (TemporaryURL) MarshalJSON() ([]byte, error) {
	return nil, newFailure(Invalid, SignOperation, NotApplicable, nil)
}

// PublicURL returns a validated adapter URL only when the disk has public visibility.
func (d *Disk) PublicURL(ctx context.Context, key ObjectKey) (string, error) {
	if err := d.Validate(); err != nil {
		return "", err
	}
	if err := key.Validate(); err != nil {
		return "", err
	}
	if d.config.Visibility != Public {
		return "", newFailure(Forbidden, SignOperation, NotApplicable, nil)
	}
	provider, ok := d.backend.(URLProvider)
	if !ok {
		return "", newFailure(Unsupported, SignOperation, NotApplicable, nil)
	}
	op, release, err := d.begin(ctx, SignOperation)
	if err != nil {
		return "", err
	}
	defer release()
	var address string
	err = callback.Isolated("storage public URL", func() error { var err error; address, err = provider.PublicURL(op, key); return err })
	if err == nil {
		_, err = parseStorageURL(address)
	}
	if err = finish(SignOperation, op, err, NotApplicable); err != nil {
		return "", err
	}
	return address, nil
}

// TemporaryURL returns a validated signed read link when the adapter supports the
// requested selectors.
func (d *Disk) TemporaryURL(ctx context.Context, key ObjectKey, options LinkOptions) (TemporaryURL, error) {
	if err := d.Validate(); err != nil {
		return TemporaryURL{}, err
	}
	if err := key.Validate(); err != nil {
		return TemporaryURL{}, err
	}
	if err := options.Validate(); err != nil {
		return TemporaryURL{}, err
	}
	if options.Version != "" && !d.capabilities.Versions {
		return TemporaryURL{}, newFailure(Unsupported, SignOperation, NotApplicable, nil)
	}
	provider, ok := d.backend.(SignedURLProvider)
	if !ok {
		return TemporaryURL{}, newFailure(Unsupported, SignOperation, NotApplicable, nil)
	}
	op, release, err := d.begin(ctx, SignOperation)
	if err != nil {
		return TemporaryURL{}, err
	}
	defer release()
	var result TemporaryURL
	err = callback.Isolated("storage temporary URL", func() error { var err error; result, err = provider.TemporaryURL(op, key, options); return err })
	if err == nil {
		_, err = NewTemporaryURL(result.address, result.expires)
	}
	if err = finish(SignOperation, op, err, NotApplicable); err != nil {
		return TemporaryURL{}, err
	}
	return result, nil
}

// TemporaryUploadURL signs a direct client upload for an application-selected
// key. Authorize the caller first: the link is a bearer write credential until
// it expires. It is available on private disks; Visibility governs only
// PublicURL.
func (d *Disk) TemporaryUploadURL(ctx context.Context, key ObjectKey, options UploadLinkOptions) (UploadLink, error) {
	if err := d.Validate(); err != nil {
		return UploadLink{}, err
	}
	if err := key.Validate(); err != nil {
		return UploadLink{}, err
	}
	if err := options.Validate(d.config.MaxObjectBytes); err != nil {
		return UploadLink{}, err
	}
	if err := d.validatePut(PutOptions{ContentType: options.ContentType, Size: value.Set(options.Size), Checksum: options.Checksum, Condition: options.Condition}); err != nil {
		return UploadLink{}, err
	}
	provider, ok := d.backend.(SignedUploadProvider)
	if !ok {
		return UploadLink{}, newFailure(Unsupported, SignOperation, NotApplicable, nil)
	}
	op, release, err := d.begin(ctx, SignOperation)
	if err != nil {
		return UploadLink{}, err
	}
	defer release()
	var result UploadLink
	err = callback.Isolated("storage temporary upload URL", func() error {
		var err error
		result, err = provider.TemporaryUploadURL(op, key, options)
		return err
	})
	if err == nil {
		_, err = NewUploadLink(result.address, result.method, result.headers, result.expires)
	}
	if err = finish(SignOperation, op, err, NotApplicable); err != nil {
		return UploadLink{}, err
	}
	return result, nil
}

// TemporaryUploadForm signs a direct browser form upload for an
// application-selected key. Authorize the caller first: the form is a bearer
// write credential until it expires. Prefer TemporaryUploadURL when the client
// can send a PUT request; use a form when an HTML form posts the file.
func (d *Disk) TemporaryUploadForm(ctx context.Context, key ObjectKey, options UploadFormOptions) (UploadForm, error) {
	if err := d.Validate(); err != nil {
		return UploadForm{}, err
	}
	if err := key.Validate(); err != nil {
		return UploadForm{}, err
	}
	if err := options.Validate(d.config.MaxObjectBytes); err != nil {
		return UploadForm{}, err
	}
	provider, ok := d.backend.(SignedFormProvider)
	if !ok {
		return UploadForm{}, newFailure(Unsupported, SignOperation, NotApplicable, nil)
	}
	op, release, err := d.begin(ctx, SignOperation)
	if err != nil {
		return UploadForm{}, err
	}
	defer release()
	var result UploadForm
	err = callback.Isolated("storage temporary upload form", func() error {
		var err error
		result, err = provider.TemporaryUploadForm(op, key, options)
		return err
	})
	if err == nil {
		_, err = NewUploadForm(result.address, result.fields, result.expires)
	}
	if err = finish(SignOperation, op, err, NotApplicable); err != nil {
		return UploadForm{}, err
	}
	return result, nil
}
