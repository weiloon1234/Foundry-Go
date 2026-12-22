package http

import (
	"slices"
	"testing"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	"github.com/weiloon1234/Foundry-Go/internal/testcall"
)

// Endpoint is a declaration Call and CallError can send: a foundryhttp.Endpoint
// or a foundryhttp.AuthenticatedEndpoint.
type Endpoint[P, Q, B, R any] interface {
	// ClientEndpoint returns the endpoint whose descriptors encode the call.
	ClientEndpoint(testcall.Seal) foundryhttp.Endpoint[P, Q, B, R]
}

// Call sends input to the server of client through endpoint's own method, path,
// query, header and body descriptors, and decodes the success response with its
// response descriptor. endpoint is a foundryhttp.Endpoint or
// foundryhttp.AuthenticatedEndpoint with a JSON or empty body and response; a
// multi-status response also returns the received status. Other kinds, and a
// response that delivers credentials, fail the test before anything is sent. Send credentials with the client, for example one
// from ActingAsToken. Any other status fails the test with the error envelope.
//
// Example: receipt, _ := httptest.Call(t, client, endpoint, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, CreateAccount]{Body: CreateAccount{Name: "Ada"}}).
func Call[P, Q, B, R any](t testing.TB, client *Client, endpoint Endpoint[P, Q, B, R], input foundryhttp.Input[P, Q, B]) (R, httpclient.Response) {
	t.Helper()
	plan := planCall(t, client, endpoint)
	if plan.Decode == nil {
		t.Fatalf("typed endpoint call: %s", plan.Undecodable)
	}
	response := sendCall(t, client, plan, input)
	if !slices.Contains(plan.Statuses, response.Status()) {
		t.Fatalf("HTTP status: got %d, want %v (%s)", response.Status(), plan.Statuses, describeResponse(response))
	}
	result, err := plan.Decode(t.Context(), response.Status(), response.Bytes())
	if err != nil {
		t.Fatalf("decode typed endpoint response: %v", err)
	}
	return result, response
}

// CallError sends input as Call does and requires the failure want: a built-in
// foundryhttp.ErrorCode, such as foundryhttp.NotFound, or the application's
// foundryhttp.ErrorDeclaration. Status and error_code must both match. It
// returns the public envelope so issues can be checked. Input that the request
// descriptor itself rejects cannot be sent; send it with the client instead.
//
// Example: envelope, _ := httptest.CallError(t, client, endpoint, input, foundryhttp.ValidationFailed).
func CallError[P, Q, B, R any, E foundryhttp.ErrorCode | foundryhttp.ErrorDeclaration](t testing.TB, client *Client, endpoint Endpoint[P, Q, B, R], input foundryhttp.Input[P, Q, B], want E) (foundryhttp.ErrorResponse, httpclient.Response) {
	t.Helper()
	expected := expectedError(t, any(want))
	response := sendCall(t, client, planCall(t, client, endpoint), input)
	envelope, ok := errorEnvelope(response)
	if !ok || response.Status() != expected.Status || envelope.Code != expected.Code {
		t.Fatalf("HTTP failure: got status %d, want %d %q (%s)", response.Status(), expected.Status, expected.Code, describeResponse(response))
	}
	return envelope, response
}

func expectedError(t testing.TB, want any) foundryhttp.ErrorDefinition {
	t.Helper()
	switch want := want.(type) {
	case foundryhttp.ErrorDeclaration:
		definition, err := want.Description()
		if err != nil {
			t.Fatalf("expected HTTP error declaration: %v", err)
		}
		return definition
	case foundryhttp.ErrorCode:
		for _, definition := range foundryhttp.ErrorDefinitions() {
			if definition.Code == want {
				return definition
			}
		}
		t.Fatalf("%q is not a built-in HTTP error code; pass its ErrorDeclaration", string(want))
	}
	t.Fatal("expected HTTP error is missing")
	return foundryhttp.ErrorDefinition{}
}

func planCall[P, Q, B, R any](t testing.TB, client *Client, endpoint Endpoint[P, Q, B, R]) testcall.Plan[P, Q, B, R] {
	t.Helper()
	if client == nil || endpoint == nil {
		t.Fatal("typed endpoint call requires a client and an endpoint")
	}
	plan, err := foundryhttp.FoundryClientCall(testcall.NewSeal(), endpoint.ClientEndpoint(testcall.NewSeal()))
	if err != nil {
		t.Fatalf("typed endpoint call: %v", err)
	}
	return plan
}

func sendCall[P, Q, B, R any](t testing.TB, client *Client, plan testcall.Plan[P, Q, B, R], input foundryhttp.Input[P, Q, B]) httpclient.Response {
	t.Helper()
	encoded, err := plan.Encode(t.Context(), input.Path, input.Query, input.Body)
	if err != nil {
		t.Fatalf("encode typed endpoint request: %v", err)
	}
	request := client.Request(encoded.Method, encoded.Location)
	for name, values := range encoded.Headers {
		// Declared request headers carry one value each.
		for _, value := range values {
			request = request.Header(name, value)
		}
	}
	if encoded.Body != nil {
		request = request.WithBody(httpclient.Bytes(encoded.Body)).Header("Content-Type", "application/json")
	}
	response, err := client.Do(t.Context(), request)
	if err != nil {
		t.Fatalf("typed endpoint request: %v", err)
	}
	return response
}
