package infrastructure

import (
	"github.com/weiloon1234/Foundry-Go/cloud/credentials"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/storage/local"
	"github.com/weiloon1234/Foundry-Go/storage/s3"
	"time"
)

// DiskDriver selects a storage disk implementation.
type DiskDriver string

const (
	// LocalDisk stores objects under DiskSettings.Local.Root on the local filesystem.
	LocalDisk DiskDriver = "local"
	// S3Disk stores objects in an existing AWS S3 bucket set in DiskSettings.Cloud. Without a named credential
	// source it uses the AWS default chain.
	S3Disk DiskDriver = "s3"
	// R2Disk stores objects in a Cloudflare R2 bucket. It needs Cloud.Endpoint and a named credential source that
	// is not the AWS chain.
	R2Disk DiskDriver = "r2"
	// CompatibleDisk is a generic S3-compatible endpoint whose guarantees are
	// declared in CloudDiskSettings.Compatible.
	CompatibleDisk DiskDriver = "s3_compatible"
)

// LocalDiskSettings configures local disk root, scan budget, and synchronization.
type LocalDiskSettings struct {
	// Root is the absolute path of an existing directory, required. It must be empty or already a root of this
	// driver.
	Root string
	// Staging limits large uploads separately so small operations keep capacity; the zero value sets no extra
	// limit. Its MaxActive must be below DiskSettings.Config.MaxActive.
	Staging local.StagingLimits
	// MaxScan is the most files one listing examines, at least 1 (default 100000); a listing that needs more fails
	// with storage.LimitExceeded.
	MaxScan int
	// Sync flushes files and directories to disk before a change is acknowledged; DefaultDiskSettings sets true.
	Sync bool
}

// CloudDiskSettings configures cloud storage location, credentials, transfer limits, and
// compatibility options.
type CloudDiskSettings struct {
	// Bucket is the name of an existing bucket, required; the framework never creates or deletes buckets.
	Bucket string
	// Region is the region of the bucket, required for s3 and s3_compatible; r2 ignores it and uses auto.
	Region string
	// Endpoint is the service address without a path. r2 and s3_compatible require it; s3 uses the AWS address
	// when it is empty.
	Endpoint string
	// Namespace is the key prefix under which the disk keeps its objects; empty means the bucket root, otherwise
	// it must end with a slash.
	Namespace string
	// PublicBase is the http or https URL of the bucket root for public object URLs, with Namespace appended
	// automatically; empty configures none.
	PublicBase string
	// Credentials names a source in Settings.Credentials or one given to WithCredentials. Only s3 may leave it
	// empty.
	Credentials credentials.Name
	// PathStyle requests path-style addressing for s3; r2 and s3_compatible always use it.
	PathStyle bool
	// PartBytes is the multipart part size and upload buffer, from 5 MiB to 64 MiB (default 8 MiB).
	// Config.MaxObjectBytes may not exceed 10000 parts.
	PartBytes int64
	// MaxUploads caps the uploads in progress on the disk, from 1 to 64 (default 4).
	MaxUploads int
	// ReadAttempts is how many times a read is tried, from 1 to 5 (default 3).
	ReadAttempts int
	// PartAttempts is how many times one upload part is tried, from 1 to 5 (default 3).
	PartAttempts int
	// AbortTimeout bounds aborting a failed multipart upload, positive and at most one minute (default 15s).
	AbortTimeout time.Duration
	// PartConcurrency is how many parts of one object upload at once, up to 16; zero means 1.
	PartConcurrency int
	// VerifyPublication reads the object metadata after an upload to get the modification time of the provider;
	// DefaultDiskSettings sets true.
	VerifyPublication bool
	// AllowHTTP and Compatible apply only to the s3_compatible driver.
	AllowHTTP bool
	// Compatible declares what the s3_compatible service enforces; an option that needs an undeclared capability
	// fails as unsupported.
	Compatible s3.CompatibleCapabilities
}

// DiskSettings owns one driver selection and the common storage limits.
//
//foundry:config
type DiskSettings struct {
	// Driver selects the backend; DefaultDiskSettings uses LocalDisk.
	Driver DiskDriver
	// Config holds the visibility and the object, admission and timeout limits that apply with every driver.
	Config storage.Config
	// Local configures the local driver; other drivers ignore it.
	Local LocalDiskSettings
	// Cloud configures the s3, r2 and s3_compatible drivers; the local driver ignores it.
	Cloud CloudDiskSettings
}

// DefaultDiskSettings returns local disk defaults and cloud transfer defaults.
func DefaultDiskSettings() DiskSettings {
	l, c := local.DefaultConfig(""), s3.DefaultConfig("", "")
	return DiskSettings{Driver: LocalDisk, Config: storage.DefaultConfig(), Local: LocalDiskSettings{MaxScan: l.MaxScan, Sync: l.Sync}, Cloud: CloudDiskSettings{PartBytes: c.PartBytes, MaxUploads: c.MaxUploads, ReadAttempts: c.ReadAttempts, PartAttempts: c.PartAttempts, AbortTimeout: c.AbortTimeout, PartConcurrency: c.PartConcurrency, VerifyPublication: c.VerifyPublication}}
}
func (s DiskSettings) cloudConfig(provider credentials.Provider) (s3.Config, error) {
	c := s3.DefaultConfig(s.Cloud.Bucket, s.Cloud.Region)
	switch s.Driver {
	case R2Disk:
		c = s3.R2WithCredentials(s.Cloud.Bucket, s.Cloud.Endpoint, provider)
	case CompatibleDisk:
		c = s3.CompatibleConfig(s.Cloud.Bucket, s.Cloud.Region, s.Cloud.Endpoint, s.Cloud.Compatible).WithCredentials(provider)
		c.AllowHTTP = s.Cloud.AllowHTTP
	default:
		c = c.WithCredentials(provider)
		c.Endpoint = s.Cloud.Endpoint
	}
	var err error
	c.Namespace, err = storage.ParsePrefix(s.Cloud.Namespace)
	if err != nil {
		return c, err
	}
	if s.Cloud.PublicBase != "" {
		c.PublicBase, err = storage.ParsePublicBase(s.Cloud.PublicBase)
		if err != nil {
			return c, err
		}
	}
	c.PathStyle = c.PathStyle || s.Cloud.PathStyle
	c.PartBytes = s.Cloud.PartBytes
	c.MaxUploads = s.Cloud.MaxUploads
	c.MaxObjectBytes = s.Config.MaxObjectBytes
	c.ReadAttempts = s.Cloud.ReadAttempts
	c.PartAttempts = s.Cloud.PartAttempts
	c.AbortTimeout = s.Cloud.AbortTimeout
	if s.Cloud.PartConcurrency != 0 {
		c.PartConcurrency = s.Cloud.PartConcurrency
	}
	c.VerifyPublication = s.Cloud.VerifyPublication
	return c, c.Validate()
}

// Disks maps disk identifiers to settings.
type Disks map[storage.DiskID]DiskSettings

// UnmarshalText decodes disk settings, replacing the receiver only on success.
func (m *Disks) UnmarshalText(data []byte) error {
	schema, err := DiskSettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(storage.DiskID) DiskSettings { return DefaultDiskSettings() }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// StorageSettings configures named storage disks and their default.
type StorageSettings struct {
	// Default names the disk that Services.Disk returns; it must be a key of a non-empty Disks.
	Default storage.DiskID
	// Disks holds the named disks; an empty map disables storage and leaves Services.Storage nil.
	Disks Disks
}

// DefaultStorageSettings returns storage settings selecting the default disk name.
func DefaultStorageSettings() StorageSettings { return StorageSettings{Default: "default"} }

// CredentialSources maps credential names to source settings.
type CredentialSources map[credentials.Name]credentials.Settings

// UnmarshalText decodes credential source settings, replacing the receiver only on success.
func (m *CredentialSources) UnmarshalText(data []byte) error {
	schema, err := credentials.SettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(credentials.Name) credentials.Settings { return credentials.DefaultSettings() }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}
