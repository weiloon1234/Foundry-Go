package http

import (
	"path/filepath"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/upload"
)

// UploadSettings carries deployment-owned ingress settings into typed endpoint
// assembly. Disabled preserves existing descriptors and development temp paths.
// Request is the large capture pool; SmallDirectory has independent capacity.
type UploadSettings struct {
	// Enabled turns on validation of these settings and lets application assembly apply
	// AttachmentMaxActive, Staging and StorageTimeout; false ignores them all.
	Enabled bool
	// SmallDirectory is the capture directory for small uploads, passed to MultipartDirectory by the
	// application. It must be absolute and differ from Request.Directory.
	SmallDirectory string
	// Request configures the pool for large uploads; the application passes it to NewUploadPool.
	Request UploadPoolConfig
	// BodyBytes is the encoded body ceiling of a large upload route, for BodyLimit and Multipart.Bytes,
	// which the application sets. It must exceed FileBytes and fit Request.MaxBytes.
	BodyBytes int64
	// FileBytes is the largest file of a large upload route, for Multipart.FileBytes, which the
	// application sets. It must be positive.
	FileBytes int64
	// Timeout is the total deadline of a large upload route, for the Timeout option, which the
	// application sets. It must be positive and at most MaxRouteTimeout.
	Timeout time.Duration
	// AttachmentMaxActive is the large-policy sublimit for the attachment owner.
	// Reserve additional capacity there for small publications.
	AttachmentMaxActive int
	// StorageTimeout is the total publication budget of the selected disk.
	StorageTimeout time.Duration
	// Staging supplies the local adapter's independent staging allocation. The
	// adapter owns its admission, cleanup references and persistent data budget.
	Staging UploadPoolConfig
}

// Validate checks declaration relationships without filesystem I/O. NewUploadPool
// separately checks the private directory, and claiming the pool at server start
// takes exclusive ownership before serving.
func (s UploadSettings) Validate() error {
	if !s.Enabled {
		return nil
	}
	if err := (upload.PoolConfig{Directory: s.Request.Directory, MaxActive: s.Request.MaxActive, MaxBytes: s.Request.MaxBytes}).Validate(); err != nil {
		return err
	}
	if !filepath.IsAbs(s.SmallDirectory) || filepath.Clean(s.SmallDirectory) == filepath.Clean(s.Request.Directory) || s.FileBytes <= 0 || s.BodyBytes <= s.FileBytes || s.BodyBytes > MaxRouteBodyBytes || s.BodyBytes > s.Request.MaxBytes || s.Timeout <= 0 || s.Timeout > MaxRouteTimeout || s.AttachmentMaxActive <= 0 || s.StorageTimeout <= 0 || s.StorageTimeout > s.Timeout || !filepath.IsAbs(s.Staging.Directory) || s.Staging.MaxActive <= 0 || s.Staging.MaxBytes <= 0 {
		return safeerror.NewFault(fault.Invalid, "invalid deployed upload limits or directories")
	}
	return nil
}
