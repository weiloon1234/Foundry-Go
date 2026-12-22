package idempotency_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/idempotency"
)

// ExampleDefine declares an operation once and runs it. A repeated key with the
// same input replays the stored result without calling the handler again.
func ExampleDefine() {
	ctx := context.Background()
	var store *idempotency.Store // obtained from application.Services.Idempotency
	submit, err := idempotency.Define(store, idempotency.Definition{ID: "orders.submit", Version: 1},
		idempotency.JSONInput(contract.StringJSON[string]()), idempotency.JSONEncoding(contract.StringJSON[string]()))
	if err != nil {
		log.Fatal(err)
	}
	scope, err := idempotency.NewScope("shop", "member-1")
	if err != nil {
		log.Fatal(err)
	}
	key, err := idempotency.ParseKey("checkout-7f3a")
	if err != nil {
		log.Fatal(err)
	}
	result, err := submit.Run(ctx, scope, key, "basket-9", func(_ context.Context, _ *database.Tx, basket string) (string, error) {
		return "order for " + basket, nil // write through the supplied transaction
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Print(result.Value(), result.Replayed())
}
