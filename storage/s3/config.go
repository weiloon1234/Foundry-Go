// Package s3 implements AWS S3, an explicit Cloudflare R2 profile and a generic
// S3-compatible profile using the official AWS SDK. Buckets are pre-existing;
// this package never provisions or deletes buckets, changes ACLs, or changes
// their access policies.
package s3

import (
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/weiloon1234/Foundry-Go/storage"
)

// Provider selects AWS, R2 or explicitly declared S3-compatible behavior.
type Provider uint8

const (
	// AWS selects Amazon S3: HTTPS, the standard credential chain unless Credentials or Profile is
	// set, conditional operations and versions.
	AWS Provider = iota + 1
	// R2 selects Cloudflare R2: explicit Credentials, region "auto", NFC keys, conditional writes,
	// and no conditional delete or versions.
	R2
	// Compatible is a generic S3-compatible service such as MinIO, DigitalOcean
	// Spaces or Backblaze B2. Nothing is inferred from its endpoint: optional
	// guarantees are declared explicitly in Config.Compatible.
	Compatible
)

// CompatibleCapabilities declares what a Compatible provider guarantees. Only
// declare a feature the service actually enforces; an undeclared option fails
// as Unsupported before provider I/O. Ranges and conditional reads are always
// required. SingleRequestConditions limits conditional writes to one PutObject
// (declared size within PartBytes), as for providers without conditional
// multipart completion. ListingPathEncoding selects path-style decoding of
// url-encoded listing keys instead of AWS form encoding ('+' as space).
// FormUploads declares support for browser POST-policy uploads.
type CompatibleCapabilities struct {
	// ConditionalCreate declares that the service enforces create-only writes (If-None-Match),
	// which IfAbsent needs.
	ConditionalCreate bool
	// ConditionalReplace declares that the service enforces If-Match on writes.
	ConditionalReplace bool
	// ConditionalDelete declares that the service enforces If-Match on deletes, which MoveTo needs.
	ConditionalDelete bool
	// Versions declares retained object versions that can be selected by version ID.
	Versions bool
	// SingleRequestConditions limits conditional writes to a declared Size of at most PartBytes,
	// for a service without conditional multipart completion.
	SingleRequestConditions bool
	// RequiresNFCKeys refuses keys and prefixes that are not Unicode NFC, for a service that
	// normalizes names.
	RequiresNFCKeys bool
	// ServerCopy lets a copy within this adapter use CopyObject; without it the bytes stream
	// through the application.
	ServerCopy bool
	// ListingPathEncoding decodes listed keys as URL paths, where '+' stays a plus sign, instead of
	// the AWS form encoding.
	ListingPathEncoding bool
	// FormUploads enables TemporaryUploadForm; without it that call is Unsupported.
	FormUploads bool
}

// MinPartBytes is the smallest accepted Config.PartBytes (5 MiB).
const MinPartBytes int64 = 5 << 20

// MaxPartBytes is the largest accepted Config.PartBytes (64 MiB).
const MaxPartBytes int64 = 64 << 20

// MaxParts is the most parts of one multipart upload, so Config.MaxObjectBytes may not exceed
// PartBytes times MaxParts.
const MaxParts = 10000

// Config describes one bucket namespace. AWS uses its standard credential chain
// unless Credentials or Profile is supplied. R2 requires explicit Credentials
// and an HTTPS account endpoint; it never falls back to AWS machine credentials.
// Compatible requires an explicit Endpoint and explicit Credentials (never a
// Profile or the AWS default chain, which would disclose the host's AWS machine
// credentials to another provider); AllowHTTP opts it into a plain-HTTP
// endpoint for local development only (never use it across a network).
// HTTPClient, when supplied, is borrowed and must honor request cancellation.
// Only general-purpose AWS buckets are supported; directory buckets and access
// point ARNs have different protocol semantics and are rejected.
//
// Each active upload retains one PartBytes buffer when PartConcurrency is 1
// and up to PartConcurrency+1 (parts in flight plus the one filling) above
// that, or a single smaller buffer for a declared Size below PartBytes;
// MaxUploads bounds active uploads across all
// disks sharing this backend and queues briefly before failing as overloaded.
// VerifyPublication pins a HEAD to the acknowledged ETag/version to read the
// provider's Last-Modified; when disabled or refused (write-only credentials),
// the acknowledged publication is returned with the response Date as Modified.
type Config struct {
	// PublicBase points to the bucket root; Namespace is appended automatically.
	PublicBase storage.PublicBase
	// Provider is AWS, R2 or Compatible; the zero value is refused.
	Provider Provider
	// Bucket names an existing general-purpose bucket (3 to 63 lowercase letters, digits, '-' or
	// '.'); it is never created.
	Bucket string
	// Region is the required signing region; R2 takes only "auto".
	Region string
	// Endpoint is an HTTPS origin without a path (plain HTTP only with AllowHTTP). R2 requires its
	// account endpoint and Compatible requires one; empty on AWS uses the regional endpoint.
	Endpoint string
	// Namespace is put before every key in the bucket; it is empty or ends in "/".
	Namespace storage.Prefix
	// Profile selects an AWS shared config profile; only AWS accepts it.
	Profile string
	// Credentials is a borrowed provider; nil on AWS uses the SDK chain or Profile, and R2 and
	// Compatible require one.
	Credentials aws.CredentialsProvider
	// HTTPClient is a borrowed transport; nil uses one owned by the adapter that does not follow
	// redirects.
	HTTPClient aws.HTTPClient
	// PathStyle puts the bucket in the URL path instead of the host name; R2Config and
	// CompatibleConfig set it.
	PathStyle bool
	// PartBytes is the multipart part size, from MinPartBytes to MaxPartBytes (DefaultConfig: 8
	// MiB); an object above it is uploaded in parts.
	PartBytes int64
	// MaxUploads is how many uploads run at once on this adapter, from 1 to 64 (DefaultConfig: 4);
	// more wait up to 5s, then fail as overload.
	MaxUploads int
	// MaxObjectBytes caps one object, from 1 to PartBytes*MaxParts (DefaultConfig: 1 GiB).
	// Application disk settings copy the disk's limit here.
	MaxObjectBytes int64
	// ReadAttempts is the total tries of a read or listing request, from 1 to 5 (DefaultConfig: 3).
	ReadAttempts int
	// PartAttempts is the total tries of a part upload or multipart abort, from 1 to 5
	// (DefaultConfig: 3).
	PartAttempts int
	// AbortTimeout bounds the cleanup of a failed multipart upload, above zero up to 1m
	// (DefaultConfig: 15s).
	AbortTimeout time.Duration
	// PartConcurrency bounds concurrent multipart part uploads per object.
	PartConcurrency int
	// VerifyPublication sends a HEAD after an upload to check size and type and take the provider's
	// modification time; DefaultConfig turns it on.
	VerifyPublication bool
	// AllowHTTP accepts a plain HTTP Endpoint for local development; only Compatible allows it.
	AllowHTTP bool
	// Compatible declares what a Compatible provider enforces; it must be zero for AWS and R2.
	Compatible    CompatibleCapabilities
	rehearsal     storage.Rehearsal
	rehearsalDisk storage.DiskID
}

// DefaultConfig returns an AWS profile with bounded multipart uploads, retries and
// publication verification.
func DefaultConfig(bucket, region string) Config {
	return Config{Provider: AWS, Bucket: bucket, Region: region, PartBytes: 8 << 20, MaxUploads: 4, MaxObjectBytes: 1 << 30, ReadAttempts: 3, PartAttempts: 3, AbortTimeout: 15 * time.Second, PartConcurrency: 1, VerifyPublication: true}
}

// CompatibleConfig selects a generic S3-compatible endpoint with explicitly
// declared capabilities. Path-style addressing is used by default.
func CompatibleConfig(bucket, region, endpoint string, capabilities CompatibleCapabilities) Config {
	config := DefaultConfig(bucket, region)
	config.Provider = Compatible
	config.Endpoint = endpoint
	config.PathStyle = true
	config.Compatible = capabilities
	return config
}

// R2Config returns an R2 profile with explicit endpoint and credentials and path-style
// addressing.
func R2Config(bucket, endpoint string, credentials aws.CredentialsProvider) Config {
	config := DefaultConfig(bucket, "auto")
	config.Provider = R2
	config.Endpoint = endpoint
	config.Credentials = credentials
	config.PathStyle = true
	return config
}

// Validate rejects invalid provider, bucket, namespace, credentials, endpoint and
// resource settings without provider I/O.
func (c Config) Validate() error {
	invalid := func() error {
		return newFailure(storage.Invalid, storage.OpenOperation, storage.NotApplicable, nil)
	}
	if cap, granted := c.rehearsal.Cap(c.rehearsalDisk); granted && (cap != c.PartBytes || c.Provider != Compatible || !c.Compatible.SingleRequestConditions || !(c.Compatible.ConditionalCreate || c.Compatible.ConditionalReplace)) {
		return invalid()
	}
	if c.Provider != AWS && c.Provider != R2 && c.Provider != Compatible || len(c.Bucket) < 3 || len(c.Bucket) > 63 || c.Region == "" || len(c.Region) > 128 || c.PartBytes < MinPartBytes || c.PartBytes > MaxPartBytes || c.MaxUploads < 1 || c.MaxUploads > 64 || c.MaxObjectBytes < 1 || c.MaxObjectBytes > c.PartBytes*MaxParts || c.ReadAttempts < 1 || c.ReadAttempts > 5 || c.PartAttempts < 1 || c.PartAttempts > 5 || c.AbortTimeout <= 0 || c.AbortTimeout > time.Minute || c.PartConcurrency < 1 || c.PartConcurrency > 16 {
		return invalid()
	}
	if c.Provider != Compatible && (c.AllowHTTP || c.Compatible != (CompatibleCapabilities{})) || c.Provider == Compatible && c.Endpoint == "" {
		return invalid()
	}
	if strings.HasSuffix(c.Bucket, "--x-s3") || strings.HasSuffix(c.Bucket, "-s3alias") || strings.HasSuffix(c.Bucket, "--ol-s3") || strings.HasSuffix(c.Bucket, "--table-s3") || strings.Contains(c.Bucket, "..") || net.ParseIP(c.Bucket) != nil {
		return invalid()
	}
	for i, b := range []byte(c.Bucket) {
		if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || i > 0 && i < len(c.Bucket)-1 && (b == '-' || b == '.')) {
			return invalid()
		}
	}
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if err := validateKeyText(c.requiresNFC(), c.Namespace.String()); err != nil {
		return err
	}
	if c.Namespace.String() != "" && !strings.HasSuffix(c.Namespace.String(), "/") {
		return invalid()
	}
	for _, text := range []string{c.Region, c.Profile} {
		for _, ch := range text {
			if ch < 32 || ch == 127 {
				return invalid()
			}
		}
	}
	if c.Provider == R2 && (c.Endpoint == "" || c.Region != "auto" || c.Credentials == nil || c.Profile != "") {
		return invalid()
	}
	// Like R2, a compatible service must never receive the host's AWS
	// machine credentials (environment, IMDS, ECS or SSO) from the SDK chain.
	if c.Provider == Compatible && (c.Credentials == nil || c.Profile != "") {
		return invalid()
	}
	if c.Endpoint != "" {
		parsed, err := url.Parse(c.Endpoint)
		if err != nil || parsed.Scheme != "https" && !(c.AllowHTTP && parsed.Scheme == "http") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" && parsed.Path != "/" {
			return invalid()
		}
		if c.Provider == R2 && (!strings.HasSuffix(parsed.Hostname(), ".r2.cloudflarestorage.com") || parsed.Port() != "") {
			return invalid()
		}
	}
	return nil
}

// WithRehearsal binds a sealed deploy grant to this disk. Validate rejects a
// granted cap that differs from the stand-in's single-request PartBytes limit.
func (c Config) WithRehearsal(id storage.DiskID, grant storage.Rehearsal) Config {
	c.rehearsalDisk, c.rehearsal = id, grant
	return c
}
