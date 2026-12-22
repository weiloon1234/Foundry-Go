package mfa

import (
	"context"
	"fmt"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Action identifies an MFA security observation, never a credential or authority.
type Action string

const (
	// Enrolled is reported when Confirm turns a pending enrollment into the account's factor.
	Enrolled Action = "enrolled"
	// Disabled is reported when Disable removes a factor.
	Disabled Action = "disabled"
	// Verified is reported when a factor completes a pending login through Factors.Verifier.
	Verified Action = "verified"
	// RecoveryRegenerated is reported when RegenerateRecovery replaces the recovery codes.
	RecoveryRegenerated Action = "recovery_regenerated"
	// Reencrypted is reported by Factors.Reencrypt; batch rotation with Store.ReencryptStale reports
	// nothing.
	Reencrypted Action = "reencrypted"
	// Retired is reported by RetireIn, also when the account had no factor.
	Retired Action = "retired"
	// Rejected is the action of a Notice given to Observer.Rejected: a wrong factor or a lockout refusal.
	Rejected Action = "rejected"
)

// Notice exposes only the affected typed reference and action. It contains no
// model snapshot, password, factor secret, submitted code or credential. The
// initiator remains attribution.FromContext(ctx); affected subject is not actor.
type Notice[M any, K any] struct {
	subject model.Reference[M, K]
	action  Action
}

// Subject returns the notice's typed model reference.
func (n Notice[M, K]) Subject() model.Reference[M, K] { return n.subject }

// Action returns the factor operation recorded in the notice.
func (n Notice[M, K]) Action() Action { return n.action }

// Format writes the label "MFA notice" without exposing the value.
func (Notice[M, K]) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("MFA notice")) }

// Observer maps MFA observations to application-owned event DTOs. Changed runs
// inside the mutation transaction: use events.Topic.Enqueue for durable dispatch,
// events.Topic.AfterCommit for process-local dispatch, or audit through this tx.
// Never perform external I/O there. Failure rolls back factor/model/credentials.
// Rejected is an immediate, process-local observation of a nonmatching factor
// or confirmed lockout. The enclosing mutation rolls back; do not persist a
// rejection through that transaction. No callback runs for malformed input,
// absent/inactive factors, missing models or infrastructure failures. Rejected
// errors remain causes of the denial and cannot turn it into success.
type Observer[M any, K any] struct {
	// Changed runs inside the factor transaction before commit; its error rolls the change back. It may be
	// nil when Rejected is set.
	Changed func(context.Context, *database.Tx, Notice[M, K]) error
	// Rejected is called after a wrong factor or a lockout refusal; its error is added to the denial. It
	// may be nil when Changed is set.
	Rejected func(context.Context, Notice[M, K]) error
}

// WithObserver returns an immutable view. Register at most once; callbacks must
// respect cancellation and shared-state concurrency. Notices are not delivery
// receipts: outbox durability begins only when the enclosing transaction commits.
func (f *Factors[M, K]) WithObserver(observer Observer[M, K]) (*Factors[M, K], error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	if observer.Changed == nil && observer.Rejected == nil {
		return nil, safeerror.NewFault(fault.Invalid, "MFA observer is empty")
	}
	if f.observer != nil {
		return nil, safeerror.NewFault(fault.Duplicate, "MFA observer already configured")
	}
	next := *f
	next.observer = &observer
	return &next, nil
}
func (f *Factors[M, K]) changed(ctx context.Context, tx *database.Tx, identity model.Identity, action Action) error {
	if f.observer == nil || f.observer.Changed == nil {
		return nil
	}
	reference, err := f.provider.Parse(identity)
	if err != nil {
		return err
	}
	return callback.Isolated("MFA change observer", func() error { return f.observer.Changed(ctx, tx, Notice[M, K]{subject: reference, action: action}) })
}
func (f *Factors[M, K]) rejected(ctx context.Context, reference model.Reference[M, K]) error {
	if f.observer == nil || f.observer.Rejected == nil {
		return nil
	}
	return callback.Isolated("MFA rejection observer", func() error { return f.observer.Rejected(ctx, Notice[M, K]{subject: reference, action: Rejected}) })
}
