package storage

import (
	"context"
	"fmt"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/storageaddress"
)

// ObjectAddress identifies a provider object independently of disk names and
// namespace aliases. Adapters use a stable store identity and the complete key.
// It is opaque operational metadata, not a URL, authorization token or DB ID.
type ObjectAddress struct{ store, object string }

// NewObjectAddress creates an opaque identity from nonempty, bounded store and object
// identifiers.
func NewObjectAddress(store, object string) (ObjectAddress, error) {
	if store == "" || object == "" || len(store) > 8192 || len(object) > 8192 {
		return ObjectAddress{}, newFailure(Invalid, CopyOperation, Unchanged, nil)
	}
	return ObjectAddress{store, object}, nil
}

// Format writes a label without exposing object identity.
func (ObjectAddress) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("storage object address")) }

func (a ObjectAddress) couldAlias(other ObjectAddress) bool {
	// A managed local root already exposes its physical identity through its marker.
	// S3 profiles can describe the same service differently, even for one bucket and key.
	return a.object == other.object && storageaddress.SameS3Bucket(a.store, other.store)
}

// ObjectLocator lets safe moves reject aliases of the same physical object.
// Locate performs no I/O. Return the same store identity across adapter instances
// for the same store, and account for Namespace in the complete object key.
type ObjectLocator interface {
	// Locate returns the physical object identity without performing I/O.
	Locate(ObjectKey) (ObjectAddress, error)
}

func (d *Disk) address(ctx context.Context, op Operation, key ObjectKey) (ObjectAddress, error) {
	if err := key.Validate(); err != nil {
		return ObjectAddress{}, err
	}
	locator, ok := d.backend.(ObjectLocator)
	if !ok {
		return ObjectAddress{}, newFailure(Unsupported, op, Unchanged, nil)
	}
	operation, release, err := d.begin(ctx, op)
	if err != nil {
		return ObjectAddress{}, err
	}
	defer release()
	var result ObjectAddress
	err = callback.Isolated("storage object address", func() error { var err error; result, err = locator.Locate(key); return err })
	if err == nil {
		_, err = NewObjectAddress(result.store, result.object)
	}
	if err = finish(op, operation, err, Unchanged); err != nil {
		return ObjectAddress{}, err
	}
	return result, nil
}

// sameObject reports whether both backends locate source and target at one
// physical object. A backend without ObjectLocator cannot be compared and
// reports false.
func (d *Disk) sameObject(ctx context.Context, op Operation, source ObjectKey, destination *Disk, target ObjectKey) (bool, error) {
	if _, ok := d.backend.(ObjectLocator); !ok {
		return false, nil
	}
	if _, ok := destination.backend.(ObjectLocator); !ok {
		return false, nil
	}
	sourceAddress, err := d.address(ctx, op, source)
	if err != nil {
		return false, err
	}
	targetAddress, err := destination.address(ctx, op, target)
	if err != nil {
		return false, err
	}
	return sourceAddress == targetAddress, nil
}
