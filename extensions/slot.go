package extensions

import (
	"context"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"go/token"

	"github.com/weiloon1234/Foundry-Go/model"
)

// SlotBinding connects one handwritten model struct field to an extension
// declaration. Handwritten slot declarations supply it; Field names
// the Go field, which identifies the slot in eager loading and diagnostics.
// Reference derives the owner identity from a model value without I/O. Get and
// Set read and replace the slot on a model copy.
type SlotBinding[M any, K comparable, S any] struct {
	// Field is the Go name of the model struct field; Validate refuses a name that is not an exported identifier.
	Field string
	// Reference returns the owner reference of a model value without I/O. Required.
	Reference func(M) model.Reference[M, K]
	// Get returns the slot held by a model value. Required.
	Get func(M) S
	// Set returns a copy of the model that holds the given slot value. Required.
	Set func(M, S) M
}

// Validate checks the declared binding without calling its functions.
func (b SlotBinding[M, K, S]) Validate() error {
	if !token.IsIdentifier(b.Field) || !token.IsExported(b.Field) || b.Reference == nil || b.Get == nil || b.Set == nil {
		return invalid("invalid model extension slot binding")
	}
	return nil
}

// SlotDescription is an owned, secret-free inspection snapshot of one model
// extension slot: its Go field, kind, stored name and declared policy bounds.
// Kinds are "text", "one", "many" and "value". Unused bounds are omitted.
type SlotDescription struct {
	// Field is the Go name of the model struct field that holds the slot.
	Field string `json:"field"`
	// Kind is "text" for translated text, "one" or "many" for attachments and "value" for metadata.
	Kind string `json:"kind"`
	// Name is what stored rows carry: the translated field, attachment collection or metadata key name.
	Name string `json:"name"`
	// Storage is the shared table with the slot's rows: foundry_model_translations, foundry_attachments or
	// foundry_model_metadata.
	Storage string `json:"storage"`
	// MaxBytes is the size limit in bytes of one locale's text, one uploaded file or one encoded metadata value.
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// Require is "default" or "all" when a text slot needs text for the default locale or for every locale,
	// and empty otherwise.
	Require string `json:"require,omitempty"`
	// Disk is the ID of the storage disk that holds an attachment slot's files; empty for other kinds.
	Disk string `json:"disk,omitempty"`
	// MaxFiles is the most files one owner may hold in an attachment slot; zero for other kinds.
	MaxFiles int `json:"max_files,omitempty"`
	// Accepted lists an attachment slot's allowed media types. It is empty when the policy names none, as with
	// AnyMedia or an image plan alone, and for other kinds.
	Accepted []string `json:"accepted,omitempty"`
	// Variants lists the names of an attachment slot's derived images.
	Variants []string `json:"variants,omitempty"`
	// Version is the declared contract version of a metadata value; zero for other kinds.
	Version uint32 `json:"version,omitempty"`
}

// OwnerDescription is an inspection snapshot of a registered owner identity.
type OwnerDescription struct {
	// Name is the owner name given to DefineORMOwner.
	Name OwnerName `json:"name"`
	// Model is the model's declared table name.
	Model string `json:"model"`
	// StorageModel is the model name recorded in the stored owner scope; it equals Model unless
	// OwnerOptions.StorageModel pins another.
	StorageModel string `json:"storage_model"`
}

// LoadInParts runs load over parents in parts of at most size, keeping their
// order. A part whose load reports limit, a store's row or byte bound, is
// halved and retried, so a batch bounded by retained bytes loads whenever each
// owner fits alone. Reads are side-effect free, so a retry repeats no effect.
func LoadInParts[M, S any](ctx context.Context, parents []M, size int, limit error, load func(context.Context, []M) ([]S, error)) ([]S, error) {
	size = max(size, 1)
	result := make([]S, 0, len(parents))
	for start := 0; start < len(parents); start += size {
		values, err := loadPart(ctx, parents[start:min(start+size, len(parents))], limit, load)
		if err != nil {
			return nil, err
		}
		result = append(result, values...)
	}
	return result, nil
}

func loadPart[M, S any](ctx context.Context, part []M, limit error, load func(context.Context, []M) ([]S, error)) ([]S, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	values, err := load(ctx, part)
	if err != nil {
		if len(part) < 2 || limit == nil || !callback.ErrorIs(err, limit) {
			return nil, err
		}
		half := len(part) / 2
		left, err := loadPart(ctx, part[:half], limit, load)
		if err != nil {
			return nil, err
		}
		right, err := loadPart(ctx, part[half:], limit, load)
		if err != nil {
			return nil, err
		}
		return append(left, right...), nil
	}
	if len(values) != len(part) {
		return nil, invalid("model extension slot load returned a different number of values")
	}
	return values, nil
}
