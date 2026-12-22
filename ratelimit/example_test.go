package ratelimit_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
	"github.com/weiloon1234/Foundry-Go/ratelimit/memory"
)

// ExampleDeclaration_Bind declares a quota once and admits one unit of work.
func ExampleDeclaration_Bind() {
	ctx := context.Background()
	logins := ratelimit.Define("login.attempts", keyspace.StringKeys[string](), ratelimit.PerMinute(5))

	backend, err := memory.New(10_000, clock.System{})
	if err != nil {
		log.Fatal(err)
	}
	store, err := ratelimit.NewStore(backend, ratelimit.DefaultConfig(keyspace.Namespace{Application: "shop", Environment: "local"}))
	if err != nil {
		log.Fatal(err)
	}
	limiter, err := logins.Bind(store)
	if err != nil {
		log.Fatal(err)
	}
	decision, err := limiter.Allow(ctx, "ada@example.com")
	if err != nil {
		log.Fatal(err)
	}
	log.Print(decision)
}
