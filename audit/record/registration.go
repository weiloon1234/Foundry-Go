package record

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Writer is the narrow storage boundary used by ORM audit observers. The
// supplied transaction is the real business transaction; returning an error
// fails its model write. Implementations must support concurrent operations.
type Writer interface {
	// RecordModel stores a captured entry using the supplied business transaction.
	// An error fails the associated model write.
	RecordModel(context.Context, *database.Tx, Entry) error
}

// ResolveWriter binds the writer during ordinary application construction,
// before the database starts. The observer callbacks retain the writer without a
// runtime service lookup or second application container.
type ResolveWriter func(foundation.Resolver) (Writer, error)

// Declaration wraps a model's audit observer registration. It is
// opaque outside this explicit declaration boundary and owns no global state.
type Declaration struct {
	install func(*foundation.Registrar, foundation.Key[*database.DB], ResolveWriter) error
}

// Declare is called by model adapters such as orm.Auditing. Application
// providers pass the resulting declaration to audit.Register with their typed
// database/writer keys.
func Declare(install func(*foundation.Registrar, foundation.Key[*database.DB], ResolveWriter) error) Declaration {
	return Declaration{install: install}
}

// Register invokes the declared registration using foundation/database's
// existing duplicate, dependency, construction and frozen-state handling.
func (d Declaration) Register(r *foundation.Registrar, pool foundation.Key[*database.DB], resolve ResolveWriter) error {
	if d.install == nil || resolve == nil {
		return safeerror.NewFault(fault.Invalid, "audit registration requires a model declaration and writer")
	}
	return d.install(r, pool, resolve)
}

// ObserverName derives one stable identifier per concrete model for the existing
// database-wide observer namespace. It is not a durable model/subject identity.
// Hashing avoids invalid package-path characters and identifier truncation.
func ObserverName[M any]() (string, error) {
	typ := reflect.TypeFor[M]()
	if typ.Kind() != reflect.Struct || typ.Name() == "" || typ.PkgPath() == "" {
		return "", safeerror.NewFault(fault.Invalid, "audit observer requires a defined model struct")
	}
	digest := sha256.Sum256([]byte(typ.PkgPath() + "." + typ.Name()))
	return "foundry.audit." + hex.EncodeToString(digest[:]), nil
}
