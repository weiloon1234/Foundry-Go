package compilefail

import (
	"testing"

	"foundry.test/consumer/outgoing"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	httptest "github.com/weiloon1234/Foundry-Go/testkit/http"
)

func call(t *testing.T, client *httptest.Client, endpoint foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, outgoing.CreateAccount, outgoing.AccountReceipt]) {
	// The response type is not a request body of this endpoint.
	httptest.Call(t, client, endpoint, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, outgoing.AccountReceipt]{})
}
