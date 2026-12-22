package extensions

import (
	"context"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Declaration erases model types only at application assembly. Names and model
// namespaces, including declared storage models, must be unique; constructing a
// registry performs no database I/O.
type Declaration struct {
	name                  OwnerName
	model, storage, scope string
	recorded              []string
	id                    *declarationID
	validate              func() error
	retained              func(context.Context, database.Executor, []model.Identity) (map[string]bool, error)
	subject               func(model.Identity) (Subject, error)
	subjectKey            func(model.Identity) (string, error)
	adopt                 func(model.Identity) (Subject, error)
}

// Name identifies the declared owner for assembly diagnostics.
func (d Declaration) Name() OwnerName { return d.name }

// Describe returns the owner's persisted identity for inspection.
func (d Declaration) Describe() OwnerDescription {
	return OwnerDescription{Name: d.name, Model: d.model, StorageModel: d.storage}
}

// Registration returns the owner's registration callbacks, or an empty declaration for an
// undefined owner.
func (o Owner[M, K]) Registration() Declaration {
	if o.definition == nil {
		return Declaration{}
	}
	return Declaration{name: o.Name(), model: ORMIdentity(o).ModelName(), storage: o.StorageModel(), scope: o.Scope(), recorded: o.RecordedModels(), id: o.definition.id, validate: o.Validate, subject: func(identity model.Identity) (Subject, error) {
		ref, err := o.Parse(identity)
		if err != nil {
			return Subject{}, err
		}
		return o.Subject(ref)
	}, subjectKey: func(identity model.Identity) (string, error) {
		ref, err := o.Parse(identity)
		if err != nil {
			return "", err
		}
		return o.SubjectKey(ref)
	}, adopt: func(identity model.Identity) (Subject, error) {
		renamed, err := identity.WithModelName(ORMIdentity(o).ModelName())
		if err != nil {
			return Subject{}, err
		}
		ref, err := o.Parse(renamed)
		if err != nil {
			return Subject{}, err
		}
		return o.Subject(ref)
	}, retained: func(ctx context.Context, executor database.Executor, identities []model.Identity) (map[string]bool, error) {
		if len(identities) > querycore.MaxIdentityBatch {
			return nil, invalid("owner batch exceeds its limit")
		}
		keys := make([]K, len(identities))
		for i, identity := range identities {
			reference, err := o.Parse(identity)
			if err != nil {
				return nil, err
			}
			keys[i] = reference.Key()
		}
		found, err := o.definition.source.RetainedKeys(ctx, executor, keys)
		if err != nil {
			return nil, err
		}
		result := make(map[string]bool, len(found))
		for _, key := range found {
			subject, err := o.SubjectKey(ORMIdentity(o).Reference(key))
			if err != nil {
				return nil, err
			}
			result[subject] = true
		}
		return result, nil
	}}
}

// Registry holds validated model extension owner declarations.
type Registry struct {
	owners map[OwnerName]Declaration
	names  []OwnerName
}

// NewRegistry validates and registers up to 256 owners, rejecting overlapping names or recorded
// models.
func NewRegistry(owners ...Declaration) (*Registry, error) {
	if len(owners) > 256 {
		return nil, invalid("too many model extension owners")
	}
	r := &Registry{owners: make(map[OwnerName]Declaration, len(owners))}
	models := make(map[string]bool, len(owners))
	for _, owner := range owners {
		if owner.validate == nil || owner.id == nil || owner.retained == nil || owner.subject == nil || owner.subjectKey == nil || owner.adopt == nil {
			return nil, invalid("invalid model extension owner registration")
		}
		if err := owner.validate(); err != nil {
			return nil, err
		}
		// Storage and previous models attribute persisted identities to this
		// owner, so they cannot name another owner's current or declared model.
		if _, exists := r.owners[owner.name]; exists || slices.ContainsFunc(owner.recorded, func(name string) bool { return models[name] }) {
			return nil, safeerror.NewFault(fault.Duplicate, "model extension owner already registered")
		}
		r.owners[owner.name] = owner
		r.names = append(r.names, owner.name)
		for _, name := range owner.recorded {
			models[name] = true
		}
	}
	slices.Sort(r.names)
	return r, nil
}

// Validate checks that the registry is initialized.
func (r *Registry) Validate() error {
	if r == nil || r.owners == nil {
		return invalid("invalid model extension owner registry")
	}
	return nil
}

// Owners returns a copy of the sorted owner names; a nil registry returns nil.
func (r *Registry) Owners() []OwnerName {
	if r == nil {
		return nil
	}
	return slices.Clone(r.names)
}

// Subject restores a registered owner's identity at an explicit heterogeneous
// maintenance boundary. Ordinary model APIs retain Owner[M,K].
func (r *Registry) Subject(owner OwnerName, identity model.Identity) (Subject, error) {
	if err := r.Validate(); err != nil {
		return Subject{}, err
	}
	entry, ok := r.owners[owner]
	if !ok {
		return Subject{}, invalid("unknown model extension owner")
	}
	return entry.subject(identity)
}

// SubjectKey returns the Subject.Key that Subject returns for identity, with
// the same validation but without snapshotting the identity.
func (r *Registry) SubjectKey(owner OwnerName, identity model.Identity) (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	entry, ok := r.owners[owner]
	if !ok {
		return "", invalid("unknown model extension owner")
	}
	return entry.subjectKey(identity)
}

// AdoptSubject is the explicit re-scope maintenance boundary. It attributes a
// persisted identity recorded under one of the owner's declared models (see
// DeclaresModel) to its current model, decodes the key through the current
// codec and returns the subject in the owner's current scope, whose identity
// records the storage model. An identity of any other model is rejected. It
// performs no I/O and grants nothing.
func (r *Registry) AdoptSubject(owner OwnerName, identity model.Identity) (Subject, error) {
	if !r.DeclaresModel(owner, identity.ModelName()) {
		return Subject{}, invalid("persisted identity names an undeclared owner model")
	}
	return r.owners[owner].adopt(identity)
}

// DeclaresModel reports whether name is the owner's current model, storage
// model or one of its declared OwnerOptions.PreviousModels.
func (r *Registry) DeclaresModel(owner OwnerName, name string) bool {
	if r.Validate() != nil {
		return false
	}
	entry, ok := r.owners[owner]
	return ok && name != "" && slices.Contains(entry.recorded, name)
}

// DeclaresScope reports whether scope is the owner scope of one of the owner's
// declared models, the scopes its persisted rows may have been written under.
func (r *Registry) DeclaresScope(owner OwnerName, scope string) bool {
	if r.Validate() != nil {
		return false
	}
	entry, ok := r.owners[owner]
	if !ok {
		return false
	}
	for _, name := range entry.recorded {
		if Digest(string(owner), name) == scope {
			return true
		}
	}
	return false
}

// Scope returns the registered owner's scope, rejecting unknown owners.
func (r *Registry) Scope(owner OwnerName) (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	entry, ok := r.owners[owner]
	if !ok {
		return "", invalid("unknown model extension owner")
	}
	return entry.scope, nil
}

// Check checks that this exact owner declaration is registered.
func (o Owner[M, K]) Check(r *Registry) error {
	if err := o.Validate(); err != nil {
		return err
	}
	if err := r.Validate(); err != nil {
		return err
	}
	owner, ok := r.owners[o.Name()]
	if !ok || owner.id != o.definition.id {
		return invalid("model extension owner declaration is not registered")
	}
	return nil
}

// RetainedSubjects is the explicit maintenance boundary. It includes every
// stored owner, also one that soft deletion or a global scope hides, preventing
// it from being misclassified as an orphan. Unknown owner declarations fail
// closed; maintenance never guesses a table name.
func (r *Registry) RetainedSubjects(ctx context.Context, executor database.Executor, owner OwnerName, identities []model.Identity) (map[string]bool, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	entry, ok := r.owners[owner]
	if !ok {
		return nil, invalid("unknown model extension owner")
	}
	return entry.retained(ctx, executor, identities)
}
