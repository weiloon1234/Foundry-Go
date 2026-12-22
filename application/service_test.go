package application_test

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
)

type greeter struct{ name string }

func TestServiceBuildsOnceFromApplicationServicesAfterItsRequirements(t *testing.T) {
	nameKey := foundation.NewKey[string]("fixture.name")
	greeterKey := foundation.NewKey[*greeter]("fixture.greeter")
	var calls atomic.Int32
	requires := []foundation.ProviderID{"fixture.name"}
	module := application.Service(greeterKey, func(s application.Services) (*greeter, error) {
		calls.Add(1)
		name, err := application.Resolve(s, nameKey)
		if err != nil {
			return nil, err
		}
		return &greeter{name: name}, nil
	}, requires...)
	requires[0] = "fixture.changed"
	if module.Name != "fixture.greeter" || len(module.Requires) != 2 || module.Requires[0] != application.Provider || module.Requires[1] != "fixture.name" {
		t.Fatal(module.Name, module.Requires)
	}
	s := settings()
	s.HTTP.Enabled = false
	names := foundation.Module{Name: "fixture.name", OnRegister: func(r *foundation.Registrar) error {
		return foundation.Provide(r, nameKey, "Ada")
	}}
	app, err := application.New(s, quiet()).Register(module, names).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(t, app) })
	for range 2 {
		service, err := application.Resolve(app.Resources(), greeterKey)
		if err != nil || service.name != "Ada" {
			t.Fatal(service, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
}

func TestServiceRefusalsNameTheDeclaration(t *testing.T) {
	key := foundation.NewKey[*greeter]("fixture.greeter")
	build := func(application.Services) (*greeter, error) { return &greeter{}, nil }
	failure := errors.New("constructor failed")
	for _, tc := range []struct {
		name    string
		modules []foundation.Provider
		cause   error
		message string
	}{
		{"nil constructor", []foundation.Provider{application.Service(key, nil)}, fault.Invalid, `application service "fixture.greeter" requires a constructor`},
		{"empty key", []foundation.Provider{application.Service(foundation.NewKey[*greeter](""), build)}, fault.Invalid, `invalid provider ID ""`},
		{"spaced key", []foundation.Provider{application.Service(foundation.NewKey[*greeter]("fixture greeter"), build)}, fault.Invalid, `invalid provider ID "fixture greeter"`},
		{"duplicate", []foundation.Provider{application.Service(key, build), application.Service(key, build)}, fault.Duplicate, "fixture.greeter"},
		{"missing requirement", []foundation.Provider{application.Service(key, build, "fixture.absent")}, fault.Missing, "fixture.absent"},
		{"constructor error", []foundation.Provider{application.Service(key, func(application.Services) (*greeter, error) { return nil, failure })}, failure, ""},
		{"nil service", []foundation.Provider{application.Service(key, func(application.Services) (*greeter, error) { return nil, nil })}, fault.Invalid, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := settings()
			s.HTTP.Enabled = false
			app, err := application.New(s, quiet()).Register(tc.modules...).Build(t.Context())
			if err == nil {
				stop(t, app)
				t.Fatal("accepted")
			}
			if !errors.Is(err, tc.cause) || !strings.Contains(err.Error(), tc.message) {
				t.Fatal(err)
			}
		})
	}
}
