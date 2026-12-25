package security

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/webhook/outbound"
)

// doc-example:begin invoice-event
// InvoicePaidPayload contains the merchant's public invoice reference.
//
//foundry:dto
type InvoicePaidPayload struct {
	Invoice string `json:"invoice"`
}

// InvoicePaid binds the public event name to its generated payload contract.
var InvoicePaid = outbound.DefineEvent("invoice.paid", InvoicePaidPayloadJSON())
var deliverWebhooks = outbound.DefineDeliveryJob("webhooks.deliver", jobs.DefaultPolicy("webhooks"))

// doc-example:end invoice-event

func newWebhookService(db *database.DB, keyring *encryption.Keyring, restrictedClient *httpclient.Client) (*outbound.Service, error) {
	// doc-example:begin webhooks-service
	return outbound.New(outbound.Dependencies{DB: db, Keys: keyring, Client: restrictedClient, Clock: clock.System{}}, outbound.DefaultConfig())
	// doc-example:end webhooks-service
}

func declareDeliveryJob(service *outbound.Service) (jobs.Declaration, error) {
	// doc-example:begin webhooks-declare
	return deliverWebhooks.Declare(service)
	// doc-example:end webhooks-declare
}

func deliveryFailureSink(service *outbound.Service) (jobs.FailureSink, error) {
	// doc-example:begin webhooks-sink
	return deliverWebhooks.FailureSink(service)
	// doc-example:end webhooks-sink
}

// doc-example:begin webhooks-application
// WebhooksKey resolves the service in the application's constructors.
var WebhooksKey = foundation.NewKey[*outbound.Service]("billing.webhooks")

func ConfigureWebhooks(builder *application.Builder, connection jobs.ConnectionName, config outbound.Config) *application.Builder {
	service := outbound.Module("billing.webhooks", WebhooksKey, []foundation.ProviderID{application.Provider}, func(resolver foundation.Resolver) (*outbound.Service, error) {
		services, err := application.FromResolver(resolver)
		if err != nil {
			return nil, err
		}
		db, err := services.Database()
		if err != nil {
			return nil, err
		}
		keyring, err := services.Encryption()
		if err != nil {
			return nil, err
		}
		restrictedClient, err := services.HTTPClients.Client("webhooks")
		if err != nil {
			return nil, err
		}
		return outbound.New(outbound.Dependencies{DB: db, Keys: keyring, Client: restrictedClient, Clock: clock.System{}}, config)
	})
	failures := foundation.Module{Name: "billing.webhook-failures", OnRegister: func(r *foundation.Registrar) error {
		return jobs.RegisterFailureSink(r, infrastructure.JobDispatcherKey(connection), "billing.webhooks", func(resolver foundation.Resolver) (jobs.FailureSink, error) {
			service, err := foundation.Resolve(resolver, WebhooksKey)
			if err != nil {
				return nil, err
			}
			return deliverWebhooks.FailureSink(service)
		})
	}}
	deliver := application.Job(deliverWebhooks.Definition(), func(services application.Services) (jobs.Handler[outbound.DeliveryRequest], error) {
		service, err := application.Resolve(services, WebhooksKey)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, request outbound.DeliveryRequest) error {
			return service.Deliver(ctx, request.Delivery)
		}, nil
	})
	return builder.Register(service, failures).Jobs(deliver.On(connection)).
		Migrations(infrastructure.MigrationTarget{Schema: config.Schema, Definitions: outbound.Migrations()})
}

// doc-example:end webhooks-application

func invoiceDeliveryQueue(service *outbound.Service, producer *jobs.Outbox) (outbound.Queue, error) {
	// doc-example:begin webhooks-queue
	return deliverWebhooks.ToOutbox(service, producer)
	// doc-example:end webhooks-queue
}

func subscribeInvoices(ctx context.Context, service *outbound.Service, customerURL string) (outbound.EndpointID, secret.String, error) {
	// doc-example:begin webhooks-endpoint
	return service.CreateEndpoint(ctx, outbound.EndpointOptions{URL: customerURL, Events: []outbound.EventType{"invoice.paid"}})
	// doc-example:end webhooks-endpoint
}

func sendInvoice(ctx context.Context, tx *database.Tx, queue outbound.Queue, endpoint outbound.EndpointID, payload InvoicePaidPayload) (outbound.DeliveryID, error) {
	// doc-example:begin webhooks-send
	return outbound.Send(ctx, tx, queue, endpoint, InvoicePaid, payload)
	// doc-example:end webhooks-send
}

func publishInvoice(ctx context.Context, tx *database.Tx, queue outbound.Queue, payload InvoicePaidPayload) ([]outbound.DeliveryID, error) {
	// doc-example:begin webhooks-publish
	return outbound.Publish(ctx, tx, queue, InvoicePaid, payload)
	// doc-example:end webhooks-publish
}
