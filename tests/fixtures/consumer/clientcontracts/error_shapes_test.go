package clientcontracts

import (
	"net/http/httptest"
	"testing"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

func TestQueueErrorShape(t *testing.T) {
	router, err := foundryhttp.NewRouter(queueRegistration(foundryhttp.DefineScope("/api", "api")))
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", "/api/queues/probe", nil))
	if response.Code != 409 || response.Body.String() != `{"reason":"queue_busy"}` {
		t.Fatalf("got %d %q", response.Code, response.Body.String())
	}
}
