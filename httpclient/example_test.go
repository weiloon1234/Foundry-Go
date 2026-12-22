package httpclient_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/httpclient"
)

// ExampleClient_Do builds one named client and reads a typed JSON response. A
// configured application takes its client from
// application.Services.HTTPClient.
func ExampleClient_Do() {
	ctx := context.Background()
	config := httpclient.DefaultConfig("rates")
	config.BaseURL = "https://rates.example.com"
	client, err := httpclient.New(config, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = client.Close(ctx) }()

	response, err := client.Do(ctx, client.Get("/v1/base-currency"))
	if err != nil {
		log.Fatal(err)
	}
	if err := response.EnsureSuccess(); err != nil {
		log.Fatal(err)
	}
	currency, err := httpclient.DecodeJSON(ctx, response, contract.StringJSON[string]())
	if err != nil {
		log.Fatal(err)
	}
	log.Print(currency)
}
