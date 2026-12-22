package pubsub_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/pubsub"
	"github.com/weiloon1234/Foundry-Go/pubsub/memory"
)

// ExampleDeclaration_Bind declares a topic once, subscribes to one key and
// publishes to it. Applications take the broker from
// application.Services.Broker.
func ExampleDeclaration_Bind() {
	ctx := context.Background()
	changes := pubsub.Define[string, string]("member.changed", 1, keyspace.StringKeys[string]())

	backend, err := memory.New(64)
	if err != nil {
		log.Fatal(err)
	}
	broker, err := pubsub.NewBroker(backend, pubsub.DefaultConfig(keyspace.Namespace{Application: "shop", Environment: "local"}))
	if err != nil {
		log.Fatal(err)
	}
	topic, err := changes.Bind(broker)
	if err != nil {
		log.Fatal(err)
	}
	subscription, err := topic.Subscribe(ctx, "member-1")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = subscription.Close(ctx) }()

	if _, err := topic.Publish(ctx, "member-1", "renamed"); err != nil {
		log.Fatal(err)
	}
	change, err := subscription.Receive(ctx)
	if err != nil {
		log.Fatal(err)
	}
	log.Print(change)
}
