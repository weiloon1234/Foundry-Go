package statementmeta

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExactStatementBindingAndDisabledPath(t *testing.T) {
	ctx := context.Background()
	if With(ctx, "sql", "shape") != ctx {
		t.Fatal("disabled metadata allocated")
	}
	ctx = With(Enable(ctx), "compiled", "trusted")
	if Shape(ctx, "compiled") != "trusted" || Shape(ctx, "raw canary") != "" {
		t.Fatal("metadata not bound to exact SQL")
	}
}

func TestControlIsBoundToItsStatement(t *testing.T) {
	ctx := context.Background()
	if Control(ctx, "set") != ctx {
		t.Fatal("disabled metadata allocated")
	}
	ctx = Control(Enable(ctx), "set")
	if !IsControl(ctx, "set") || IsControl(ctx, "select") || IsControl(Enable(context.Background()), "set") {
		t.Fatal("control mark is not bound to exact SQL")
	}
}

func TestCallSiteSkipsServerFramesAndKeepsTheCapturedSite(t *testing.T) {
	ctx := Enable(context.Background())
	captured := context.WithValue(ctx, siteKey{}, "app/orders.go:12")
	sites := make(chan [3]string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		sites <- [3]string{CallSite(ctx), CallSite(captured), CallSite(CaptureSite(captured))}
	}))
	defer server.Close()
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if got, want := <-sites, [3]string{"unavailable:0", "app/orders.go:12", "app/orders.go:12"}; got != want {
		t.Fatal(got)
	}
}
