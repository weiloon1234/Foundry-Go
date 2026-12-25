package outbound_test

import (
	"context"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	"github.com/weiloon1234/Foundry-Go/webhook/outbound"
)

func TestModuleOwnsTheServiceInAnApplication(t *testing.T) {
	encryptionKey, err := encryption.GenerateKey("webhooks")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := encryption.NewKeyring("webhooks", encryptionKey)
	if err != nil {
		t.Fatal(err)
	}
	config := httpclient.DefaultConfig("webhooks")
	config.Destination = httpclient.PublicDestinations()
	client := newRestrictedClient(t, config)
	key := foundation.NewKey[*outbound.Service]("app.webhooks")
	app, err := foundation.NewBuilder().Register(outbound.Module("app.webhooks", key, nil, func(foundation.Resolver) (*outbound.Service, error) {
		// Booting and closing the service performs no database work.
		return outbound.New(outbound.Dependencies{DB: new(database.DB), Keys: keys, Client: client, Clock: clock.System{}}, outbound.DefaultConfig())
	})).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	service, err := foundation.Resolve(app.Services(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-service.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown left the service open")
	}
}
