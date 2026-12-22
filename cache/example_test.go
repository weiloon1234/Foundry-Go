package cache_test

import (
	"context"
	"log"
	"time"

	"github.com/weiloon1234/Foundry-Go/cache"
	"github.com/weiloon1234/Foundry-Go/cache/memory"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// ExampleDeclaration_Bind declares a cache family once, binds it to a store and
// reads through it. Applications take the store from
// application.Services.Cache.
func ExampleDeclaration_Bind() {
	ctx := context.Background()
	names := cache.Define("user.names", keyspace.SignedKeys[int64](), cache.JSON[string]())

	backend, err := memory.New(memory.DefaultConfig(), clock.System{})
	if err != nil {
		log.Fatal(err)
	}
	store, err := cache.NewStore(backend, cache.DefaultConfig(keyspace.Namespace{Application: "shop", Environment: "local"}))
	if err != nil {
		log.Fatal(err)
	}
	users, err := names.Bind(store)
	if err != nil {
		log.Fatal(err)
	}
	name, err := users.Remember(ctx, 42, cache.For(time.Minute), func(context.Context) (string, error) {
		return "Ada", nil
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Print(name)
}
