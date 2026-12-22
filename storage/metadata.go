package storage

import (
	"encoding/hex"
	"mime"
	"strings"

	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// MaxContentTypeBytes is the longest MediaType accepted, in bytes.
const MaxContentTypeBytes = 512

// MediaType is stored object metadata, not proof of a validated file format.
type MediaType string

// Binary is the media type the built-in adapters store when PutOptions.ContentType is empty.
const Binary MediaType = "application/octet-stream"

// Validate rejects empty, excessive, wildcard or malformed media types and control
// characters.
func (m MediaType) Validate() error {
	if len(m) == 0 || len(m) > MaxContentTypeBytes {
		return newFailure(Invalid, PutOperation, Unchanged, nil)
	}
	for _, c := range m {
		if c < 32 || c == 127 {
			return newFailure(Invalid, PutOperation, Unchanged, nil)
		}
	}
	parsed, _, err := mime.ParseMediaType(string(m))
	major, minor, ok := strings.Cut(parsed, "/")
	if err != nil || !ok || major == "" || minor == "" || strings.ContainsAny(parsed, "*") || strings.Contains(minor, "/") {
		return newFailure(Invalid, PutOperation, Unchanged, err)
	}
	return nil
}

// ETag is an opaque strong object validator, including its quotes. It is not
// assumed to be an MD5 or other content digest. Zero means no validator.
type ETag string

// Validate accepts an empty or quoted strong validator and rejects malformed tags.
func (t ETag) Validate() error {
	if t == "" {
		return nil
	}
	if len(t) < 2 || len(t) > 1024 || t[0] != '"' || t[len(t)-1] != '"' {
		return newFailure(Invalid, StatOperation, NotApplicable, nil)
	}
	for _, c := range []byte(t[1 : len(t)-1]) {
		if c < 0x21 || c == 0x22 || c > 0x7e {
			return newFailure(Invalid, StatOperation, NotApplicable, nil)
		}
	}
	return nil
}

// VersionID selects an immutable provider object version. A local generation
// validator is an ETag, not a promise that previous versions remain readable.
type VersionID string

// Validate checks version length and control characters; an empty version is valid.
func (v VersionID) Validate() error {
	if len(v) > 1024 {
		return newFailure(Invalid, StatOperation, NotApplicable, nil)
	}
	for _, c := range v {
		if c < 32 || c == 127 {
			return newFailure(Invalid, StatOperation, NotApplicable, nil)
		}
	}
	return nil
}

// SHA256 is a full-object SHA-256 digest.
type SHA256 [32]byte

// ParseSHA256 decodes exactly 32 digest bytes from hexadecimal text.
func ParseSHA256(text string) (SHA256, error) {
	var result SHA256
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw) != len(result) {
		return result, newFailure(Invalid, PutOperation, Unchanged, err)
	}
	copy(result[:], raw)
	return result, nil
}

// String returns the lowercase hexadecimal digest.
func (s SHA256) String() string { return hex.EncodeToString(s[:]) }

// ObjectInfo describes a complete object. Checksum is a full-object SHA-256
// when available; do not compare it to the bytes of a partial ranged read.
type ObjectInfo struct {
	// Key is the object's key on its disk, without any adapter namespace.
	Key ObjectKey
	// Size is the byte length of the complete object, also when only a range is read.
	Size int64
	// ContentType is the stored media type; it is empty only in listings that do not report it
	// (S3).
	ContentType MediaType
	// Modified is when the stored content was published, in UTC.
	Modified temporal.DateTime
	// ETag is the quoted validator of this content; pass it as IfMatch to act only while the object
	// is unchanged.
	ETag ETag
	// Version identifies a retained provider version; it is empty on disks without Versions and in
	// listings.
	Version VersionID
	// Checksum is the SHA-256 of the complete object when known. The local store always has it; S3
	// lacks it in listings and for objects stored without it, such as a multipart upload with no
	// declared Checksum.
	Checksum value.Optional[SHA256]
}

// Validate checks object metadata, requiring a nonnegative size and nonzero
// modification time.
func (i ObjectInfo) Validate() error {
	for _, err := range []error{i.Key.Validate(), i.ContentType.Validate(), i.ETag.Validate(), i.Version.Validate()} {
		if err != nil {
			return err
		}
	}
	if i.Size < 0 || i.Modified.UTC().IsZero() {
		return newFailure(IntegrityFailed, StatOperation, NotApplicable, nil)
	}
	return nil
}

// ValidateListed checks a listing entry. A listing may not report the media
// type; a zero ContentType is accepted there and nowhere else.
func (i ObjectInfo) ValidateListed() error {
	if i.ContentType == "" {
		i.ContentType = Binary
	}
	return i.Validate()
}

// StoredObject pairs an object description with its registered disk identifier.
type StoredObject struct {
	Disk   DiskID
	Object ObjectInfo
}

// ReadInfo separates the complete object's metadata from the returned byte span.
type ReadInfo struct {
	// Object is the metadata of the complete object, not of the returned span.
	Object ObjectInfo
	// Offset is where the returned bytes start within the object; zero without a range.
	Offset int64
	// Length is how many bytes the reader yields; it is less than the requested Range.Length when
	// the range was clipped at the end.
	Length int64
}

// StorageClass is a provider storage tier such as STANDARD or STANDARD_IA.
// It is passed to the provider verbatim; zero selects the bucket default.
type StorageClass string

const (
	// MaxCustomMetadataBytes caps the total bytes of all ObjectMetadata.Custom names and values.
	MaxCustomMetadataBytes = 2 << 10
	maxMetadataValueBytes  = 1024
)

// ObjectMetadata is optional per-object provider metadata. Header values are
// printable ASCII; use RFC 8187 encoding for non-ASCII Content-Disposition
// filenames. Custom names are lowercase letters, digits and '-' and must not use
// the reserved "foundry-" prefix. EncryptionKey selects a provider-managed
// SSE-KMS key identifier; it is an identifier, never key material. Metadata is
// written with the object; listings and Stat do not echo it back.
type ObjectMetadata struct {
	// CacheControl is stored as the object's Cache-Control header, at most 1024 bytes; empty sends
	// none.
	CacheControl string
	// ContentDisposition is stored as the object's Content-Disposition header, at most 1024 bytes;
	// empty sends none.
	ContentDisposition string
	// ContentEncoding is stored as the Content-Encoding header, at most 1024 bytes. The bytes are
	// not encoded for you; supply them already encoded.
	ContentEncoding string
	// StorageClass selects the provider storage tier (uppercase letters, digits and '_', at most 64
	// bytes); empty is the bucket default.
	StorageClass StorageClass
	// EncryptionKey, when set, requests SSE-KMS encryption with this key ID; R2 refuses it as
	// Unsupported.
	EncryptionKey string
	// Custom is user metadata of at most 64 entries and MaxCustomMetadataBytes in total; Disk
	// copies the map when a write starts.
	Custom map[string]string
}

// IsZero reports whether all optional metadata fields are empty.
func (m ObjectMetadata) IsZero() bool {
	return m.CacheControl == "" && m.ContentDisposition == "" && m.ContentEncoding == "" && m.StorageClass == "" && m.EncryptionKey == "" && len(m.Custom) == 0
}

// Clone returns metadata that shares no mutable state with the caller.
func (m ObjectMetadata) Clone() ObjectMetadata {
	if m.Custom != nil {
		custom := make(map[string]string, len(m.Custom))
		for name, value := range m.Custom {
			custom[name] = value
		}
		m.Custom = custom
	}
	return m
}

// Validate rejects invalid provider headers, storage classes and custom metadata names
// or sizes.
func (m ObjectMetadata) Validate() error {
	invalid := func() error { return newFailure(Invalid, PutOperation, Unchanged, nil) }
	for _, text := range []string{m.CacheControl, m.ContentDisposition, m.ContentEncoding, m.EncryptionKey} {
		if !headerText(text) {
			return invalid()
		}
	}
	for _, c := range []byte(m.StorageClass) {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return invalid()
		}
	}
	if len(m.StorageClass) > 64 || len(m.Custom) > 64 {
		return invalid()
	}
	total := 0
	for name, value := range m.Custom {
		total += len(name) + len(value)
		if name == "" || len(name) > 128 || strings.HasPrefix(name, "foundry-") || !headerText(value) || total > MaxCustomMetadataBytes {
			return invalid()
		}
		for _, c := range []byte(name) {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return invalid()
			}
		}
	}
	return nil
}
func headerText(text string) bool {
	if len(text) > maxMetadataValueBytes {
		return false
	}
	for _, c := range []byte(text) {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}
