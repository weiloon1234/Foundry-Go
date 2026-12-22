// Package extensions shares typed model ownership for framework model stores.
// It does not grant authentication or authorization; applications retain those
// decisions before invoking a model extension.
package extensions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

// OwnerName identifies a model extension owner.
type OwnerName string
type declarationID struct{ nonzero byte }

// Owner binds one model and its concrete key to framework identity metadata.
// Reuse this exact declaration across attachments, metadata and translations.
type Owner[M any, K comparable] struct{ definition *ownerDefinition[M, K] }
type ownerDefinition[M any, K comparable] struct {
	name     OwnerName
	source   orm.ModelIdentity[M, K]
	storage  string
	previous []string
	id       *declarationID
}

// OwnerOptions declares the owner's persisted identity. StorageModel is the
// model name recorded in the owner scope, so every stored extension row,
// registration key and attachment object path depends on the declared owner
// identity rather than the current table name. Empty uses the declared table
// name, which is the historical, compatible scope. Declare the previous table
// name here before renaming an owner table. Subject records StorageModel as the
// model name of each identity, and identities attributed to it are accepted and
// decoded through the current key codec.
//
// PreviousModels lists model names this owner's rows were recorded under before
// an undeclared rename. Only rows whose recorded scope and identity name one of
// these, the current model or the storage model are adopted by the explicit
// re-scope maintenance commands; rows of any other earlier model are reported,
// never moved.
type OwnerOptions struct {
	// StorageModel is the model name recorded in the owner scope of every stored extension row, registration key and attachment object path. Empty uses the declared table name; a set value must be a valid table name.
	StorageModel string
	// PreviousModels lists model names the owner's rows were recorded under before a rename: at most 16 valid table names, none repeated or equal to the current or storage model.
	PreviousModels []string
}

// Validate checks the owner name, model type, storage names, previous models, and identity source.
func (o Owner[M, K]) Validate() error {
	if o.definition == nil || !identifier.Semantic(string(o.definition.name)) || reflect.TypeFor[M]().Kind() != reflect.Struct {
		return invalid("invalid model extension owner")
	}
	if o.definition.storage != "" && !sqlname.Table(o.definition.storage) {
		return invalid("invalid model extension owner storage model")
	}
	if len(o.definition.previous) > maxPreviousModels {
		return invalid("too many previous model extension owner models")
	}
	for i, previous := range o.definition.previous {
		if !sqlname.Table(previous) || previous == ORMIdentity(o).ModelName() || previous == o.StorageModel() || slices.Contains(o.definition.previous[:i], previous) {
			return invalid("invalid previous model extension owner model")
		}
	}
	return o.definition.source.Validate()
}

const maxPreviousModels = 16

// RecordedModels lists every model name persisted identities of this owner may
// carry: the current model, the storage model and declared previous models.
func (o Owner[M, K]) RecordedModels() []string {
	if o.definition == nil {
		return nil
	}
	models := []string{ORMIdentity(o).ModelName()}
	if storage := o.StorageModel(); storage != models[0] {
		models = append(models, storage)
	}
	return append(models, o.definition.previous...)
}

// Name returns the owner name, or an empty name for an undefined owner.
func (o Owner[M, K]) Name() OwnerName {
	if o.definition == nil {
		return ""
	}
	return o.definition.name
}

// StorageModel is the declared model name of the persisted owner scope. It
// equals the ORM identity's model name unless OwnerOptions pins a storage identity.
func (o Owner[M, K]) StorageModel() string {
	if o.definition == nil {
		return ""
	}
	if o.definition.storage != "" {
		return o.definition.storage
	}
	return o.definition.source.ModelName()
}

// Scope is the opaque persisted owner namespace. It depends only on the owner
// name and declared storage model, so a pinned storage model survives renames.
func (o Owner[M, K]) Scope() string { return Digest(string(o.Name()), o.StorageModel()) }

// Parse restores a typed reference from a serialized identity. An identity
// attributed to the declared storage model, as Subject records it, is accepted
// as this owner's model, while the key must still round trip through the
// current key codec.
func (o Owner[M, K]) Parse(identity model.Identity) (model.Reference[M, K], error) {
	if err := o.Validate(); err != nil {
		return model.Reference[M, K]{}, err
	}
	if current := ORMIdentity(o).ModelName(); identity.ModelName() != current && identity.ModelName() == o.StorageModel() {
		renamed, err := identity.WithModelName(current)
		if err != nil {
			return model.Reference[M, K]{}, err
		}
		identity = renamed
	}
	return o.definition.source.Parse(identity)
}

// Format writes a fixed label without exposing owner details.
func (o Owner[M, K]) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("model extension owner")) }

// Subject is frozen infrastructure metadata, not owner authority. It contains
// the full typed identity at an explicit JSON storage boundary and an opaque
// equality key shared by every model extension.
type Subject struct {
	Scope, Key string
	Identity   value.JSON[model.Identity]
}

// Format writes a fixed label without exposing the subject.
func (Subject) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("model extension subject")) }

// Subject converts a typed reference into an extension subject with a JSON
// identity snapshot. The identity records the storage model, so a stored row
// stays readable after a table rename while OwnerOptions.StorageModel declares
// the recorded name.
func (o Owner[M, K]) Subject(reference model.Reference[M, K]) (Subject, error) {
	identity, key, err := o.subjectKey(reference)
	if err != nil {
		return Subject{}, err
	}
	if storage := o.StorageModel(); storage != identity.ModelName() {
		if identity, err = identity.WithModelName(storage); err != nil {
			return Subject{}, err
		}
	}
	snapshot, err := value.NewJSON(identity)
	if err != nil {
		return Subject{}, err
	}
	return Subject{Scope: o.Scope(), Key: key, Identity: snapshot}, nil
}

// SubjectKey returns the Subject.Key that Subject returns for reference, with
// the same validation but without snapshotting the identity. Reads use it to
// match owners with rows, which is all a subject key is for.
func (o Owner[M, K]) SubjectKey(reference model.Reference[M, K]) (string, error) {
	_, key, err := o.subjectKey(reference)
	return key, err
}

func (o Owner[M, K]) subjectKey(reference model.Reference[M, K]) (model.Identity, string, error) {
	if err := o.Validate(); err != nil {
		return model.Identity{}, "", err
	}
	identity, err := reference.Identity()
	if err != nil {
		return model.Identity{}, "", err
	}
	parsed, err := o.Parse(identity)
	if err != nil {
		return model.Identity{}, "", err
	}
	subject, err := o.keySubject(parsed.Key())
	if err != nil {
		return model.Identity{}, "", err
	}
	return identity, subject, nil
}

// keySubject is the subject key of a parsed owner key.
func (o Owner[M, K]) keySubject(key K) (string, error) {
	token, err := o.definition.source.KeyToken(key)
	if err != nil {
		return "", err
	}
	return Digest(token), nil
}

// Lock validates the exact registry declaration then locks a currently active
// owner. The caller's transaction serializes extension writes against owner
// deletion and soft deletion. Existing model snapshots alone are insufficient.
func (o Owner[M, K]) Lock(ctx context.Context, tx *database.Tx, registry *Registry, reference model.Reference[M, K]) (Subject, error) {
	if err := o.Check(registry); err != nil {
		return Subject{}, err
	}
	subject, err := o.Subject(reference)
	if err != nil {
		return Subject{}, err
	}
	identity, err := subject.Identity.Decode()
	if err != nil {
		return Subject{}, err
	}
	parsed, err := o.Parse(identity)
	if err != nil {
		return Subject{}, err
	}
	found, err := o.definition.source.LockActive(ctx, tx, parsed.Key())
	if err != nil {
		return Subject{}, err
	}
	if !found {
		return Subject{}, safeerror.Owned(string(database.NotFound), database.NotFound)
	}
	return subject, nil
}

// ActiveSubjects performs one bounded primary-key query for owners visible under
// the declared soft-delete policy. It returns active opaque Subject.Key values
// and each reference's subject key in input order, as SubjectKey derives it.
func (o Owner[M, K]) ActiveSubjects(ctx context.Context, executor database.Executor, registry *Registry, references []model.Reference[M, K]) (map[string]bool, []string, error) {
	if err := o.Check(registry); err != nil {
		return nil, nil, err
	}
	if len(references) > querycore.MaxIdentityBatch {
		return nil, nil, invalid("owner batch exceeds its limit")
	}
	keys := make([]K, len(references))
	ordered := make([]string, len(references))
	subjects := make(map[K]string, len(references))
	for i, ref := range references {
		identity, err := ref.Identity()
		if err != nil {
			return nil, nil, err
		}
		parsed, err := o.Parse(identity)
		if err != nil {
			return nil, nil, err
		}
		keys[i] = parsed.Key()
		if ordered[i], err = o.keySubject(keys[i]); err != nil {
			return nil, nil, err
		}
		subjects[keys[i]] = ordered[i]
	}
	found, err := o.definition.source.ActiveKeys(ctx, executor, keys)
	if err != nil {
		return nil, nil, err
	}
	result := make(map[string]bool, len(found))
	for _, key := range found {
		// A found key equals a requested one unless its codec normalizes;
		// only then is its subject derived again.
		subject, ok := subjects[key]
		if !ok {
			if subject, err = o.SubjectKey(ORMIdentity(o).Reference(key)); err != nil {
				return nil, nil, err
			}
		}
		result[subject] = true
	}
	return result, ordered, nil
}

// Digest is the shared unambiguous hashing boundary for infrastructure scopes
// and operation identifiers. Inputs are JSON-escaped owned strings.
func Digest(parts ...string) string {
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func invalid(message string) error { return safeerror.NewFault(fault.Invalid, message) }
