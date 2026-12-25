package routecontract

import (
	"errors"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

func TestRefusedNamesTheRouteOnce(t *testing.T) {
	cause := safeerror.NewFault(fault.Invalid, "endpoint requires a handler")
	err := Refused("GET", "/countries", "countries", Refused("GET", "/countries", "countries", cause))
	if want := "GET /countries (countries): invalid: endpoint requires a handler"; err.Error() != want || !errors.Is(err, fault.Invalid) {
		t.Fatalf("got  %v\nwant %s", err, want)
	}
	if err := Refused("GET", "/countries", "countries", nil); err != nil {
		t.Fatal(err)
	}
	if err := Refused("GET", "/countries", "", cause); err.Error() != "GET /countries: "+cause.Error() {
		t.Fatal(err)
	}
	foreign := Refused("GET", "/countries", "countries", errors.New("private-value"))
	if foreign.Error() != "GET /countries (countries) failed" || Refused("GET", "/countries", "countries", foreign) != foreign {
		t.Fatal(foreign)
	}
	if err := Refused("", "", "", cause); err != cause {
		t.Fatal(err)
	}
}
