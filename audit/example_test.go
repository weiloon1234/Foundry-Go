package audit_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/audit"
	"github.com/weiloon1234/Foundry-Go/database"
)

// ExampleAction_Record declares a domain action once and records it in the
// business transaction, so the entry commits or rolls back with the change.
func ExampleAction_Record() {
	type Approval struct{ Order string }
	approved := audit.Define[Approval]("orders.approved", 1)

	var recorder *audit.Recorder // obtained from application.Services.Audit
	approve := func(ctx context.Context, tx *database.Tx) error {
		id, err := approved.Record(ctx, tx, recorder, Approval{Order: "A-100"})
		if err != nil {
			return err
		}
		log.Print(id)
		return nil
	}
	_ = approve // call it inside the transaction that approves the order
}
