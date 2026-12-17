package outboxstore

import orm "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Address is the explicit internal heterogeneous routing boundary. The owning
// feature derives it from its registered typed descriptor and destination.
type Address struct {
	Kind, Name  string
	Destination outbox.Destination
	Version     uint32
}

func (a Address) Validate() error {
	if !identifier.Semantic(a.Kind) || !identifier.Semantic(a.Name) || a.Version == 0 {
		return safeerror.NewFault(fault.Invalid, "outbox message requires a declared address and nonzero version")
	}
	return a.Destination.Validate()
}

// Append records already captured payload/provenance through the actual business
// transaction. It neither commits the outer transaction nor dispatches listeners.
// Unknown commit outcomes remain the caller's transaction responsibility.
func Append(ctx context.Context, tx *database.Tx, address Address, payload string, origin attribution.Origin) (Message, error) {
	return appendMessage(ctx, tx, address, payload, origin, value.ParseJSON[json.RawMessage])
}

// AppendWithin applies the producer's JSON limits during the existing storage parse.
func AppendWithin(ctx context.Context, tx *database.Tx, address Address, payload string, origin attribution.Origin, limits jsonwire.Limits) (Message, error) {
	return appendMessage(ctx, tx, address, payload, origin, func(text string) (value.JSON[json.RawMessage], error) {
		snapshot, err := jsonwire.ParseRawWithin([]byte(text), limits)
		return value.JSON[json.RawMessage](snapshot), err
	})
}

// Entry is one captured message of AppendMany.
type Entry struct {
	Address Address
	Payload string
	Origin  attribution.Origin
}

// AppendMany records entries with one insert per bounded batch, in the same
// transaction and under the same rules as Append. It checks every entry before
// the first insert; the caller's savepoint covers a later database failure.
func AppendMany(ctx context.Context, tx *database.Tx, entries []Entry) error {
	if ctx == nil || tx == nil {
		return safeerror.NewFault(fault.Invalid, "outbox enqueue requires a context and transaction")
	}
	rows := make([][]orm.Assignment[Message], len(entries))
	for i, entry := range entries {
		row, err := messageRow(entry.Address, entry.Payload, entry.Origin, value.ParseJSON[json.RawMessage])
		if err != nil {
			return err
		}
		rows[i] = row
	}
	for batch := range slices.Chunk(rows, querycore.MaxInsertRows) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := orm.InsertMany(ctx, tx, Messages.Table, batch); err != nil {
			return err
		}
	}
	return nil
}

func appendMessage(ctx context.Context, tx *database.Tx, address Address, payload string, origin attribution.Origin, parse func(string) (value.JSON[json.RawMessage], error)) (Message, error) {
	if ctx == nil || tx == nil {
		return Message{}, safeerror.NewFault(fault.Invalid, "outbox enqueue requires a context and transaction")
	}
	if err := ctx.Err(); err != nil {
		return Message{}, err
	}
	row, err := messageRow(address, payload, origin, parse)
	if err != nil {
		return Message{}, err
	}
	return orm.Insert(ctx, tx, Messages.Table, row...)
}

func messageRow(address Address, payload string, origin attribution.Origin, parse func(string) (value.JSON[json.RawMessage], error)) ([]orm.Assignment[Message], error) {
	if err := address.Validate(); err != nil {
		return nil, err
	}
	body, err := parse(payload)
	if err != nil {
		return nil, err
	}
	capturedOrigin, err := value.NewJSON(origin)
	if err != nil {
		return nil, err
	}
	return []orm.Assignment[Message]{orm.Set(Messages.Kind, address.Kind), orm.Set(Messages.Destination, address.Destination), orm.Set(Messages.Name, address.Name), orm.Set(Messages.Version, address.Version), orm.Set(Messages.Payload, body), orm.Set(Messages.Origin, capturedOrigin)}, nil
}

// Find requires the entire routing address in addition to the physical ID. An
// ID from another destination/topic/version does not select a foreign message.
// The feature must still decode the returned payload using its concrete schema.
func Find(ctx context.Context, executor database.Executor, address Address, id model.ID[Message]) (value.Optional[Message], error) {
	if err := address.Validate(); err != nil {
		return value.Optional[Message]{}, err
	}
	if id.IsZero() {
		return value.Optional[Message]{}, safeerror.NewFault(fault.Invalid, "outbox lookup requires a nonzero message ID")
	}
	fields := Messages
	return orm.First(ctx, executor, Messages.Query().Where(
		orm.Eq(fields.Kind, address.Kind),
		orm.Eq(fields.Destination, address.Destination),
		orm.Eq(fields.Name, address.Name),
		orm.Eq(fields.Version, address.Version),
		orm.Eq(fields.ID, id)))
}
