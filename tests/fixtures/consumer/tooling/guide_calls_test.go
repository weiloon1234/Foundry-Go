package tooling_test

import (
	"context"
	"testing"

	"foundry.test/consumer/outgoing"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	httptest "github.com/weiloon1234/Foundry-Go/testkit/http"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// doc-example:begin typed-call-endpoint
var accountNameTaken = foundryhttp.DefineError("account_name_taken", 409, "Account name is taken")

// createAccount declares the endpoint once; the route and the test share it.
func createAccount() foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, outgoing.CreateAccount, outgoing.AccountReceipt] {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "accounts.register", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/accounts"))
	endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), outgoing.CreateAccountBody(), outgoing.AccountReceiptResponse(201), foundryhttp.Errors(accountNameTaken))
	return foundryhttp.ValidateBody(endpoint, validation.Rules(outgoing.CreateAccountValidationFields().Name, validation.NonBlank[string]()))
}

// doc-example:end typed-call-endpoint

func TestTypedEndpointCalls(t *testing.T) {
	register := createAccount()
	router, err := foundryhttp.NewRouter(register.Handle(func(_ context.Context, input foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, outgoing.CreateAccount]) (outgoing.AccountReceipt, error) {
		if input.Body.Name == "Grace" {
			return outgoing.AccountReceipt{}, accountNameTaken
		}
		return outgoing.AccountReceipt{ID: 7, Name: input.Body.Name}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	client := httptest.New(t, router)
	// doc-example:begin typed-calls
	input := func(name string) foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, outgoing.CreateAccount] {
		return foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, outgoing.CreateAccount]{Body: outgoing.CreateAccount{Name: name}}
	}
	endpoint := createAccount()
	receipt, _ := httptest.Call(t, client, endpoint, input("Ada"))
	if receipt.Name != "Ada" {
		t.Fatal("unexpected receipt", receipt)
	}
	httptest.CallError(t, client, endpoint, input("Grace"), accountNameTaken)
	httptest.CallError(t, client, endpoint, input(" "), foundryhttp.ValidationFailed)
	// doc-example:end typed-calls
}
