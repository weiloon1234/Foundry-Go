package config_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/secret"
)

func TestNamedTableSchemaDefaultsAndRejection(t *testing.T) {
	type settings struct {
		Timeout  time.Duration
		Port     uint16
		Password secret.String
		Huge     uint64
	}
	schema, err := config.New(config.Duration("pool.timeout", func(s *settings) *time.Duration { return &s.Timeout }), config.Scalar("port", func(s *settings) *uint16 { return &s.Port }), config.Secret("password", func(s *settings) *secret.String { return &s.Password }), config.Scalar("huge", func(s *settings) *uint64 { return &s.Huge }))
	if err != nil {
		t.Fatal(err)
	}
	defaults := func(string) settings { return settings{Timeout: time.Minute, Port: 5432} }
	values, err := config.DecodeTable(`{"one":{"pool":{"timeout":"2s"},"password":"private","huge":18446744073709551615},"two":{}}`, schema, defaults, nil)
	if err != nil || len(values) != 2 || values["one"].Timeout != 2*time.Second || values["one"].Huge != ^uint64(0) || values["two"].Port != 5432 || values["one"].Password.Reveal() != "private" {
		t.Fatal("table decoding failed", err)
	}
	for _, raw := range []string{`null`, `[]`, `{"a":null}`, `{"a":{},"a":{}}`, `{"a":{"pool":{"timeout":"2s","timeout":"3s"}}}`, `{"a":{"unknown":1}}`, `{"a":{"port":65536}}`, `{"a":{"pool":{"timeout":"private"}}}`, `{"bad name":{}}`, `{} {}`, strings.Repeat(" ", config.MaxTableBytes+1)} {
		result, err := config.DecodeTable(raw, schema, defaults, nil)
		if err == nil || result != nil {
			t.Fatalf("invalid table accepted: %d bytes", len(raw))
		}
		if strings.Contains(err.Error(), "private") {
			t.Fatal("secret error leaked")
		}
	}
}

func TestNamedTableRejectsNullTextFields(t *testing.T) {
	type settings struct {
		Port     uint16
		Password secret.String
		Name     string
	}
	schema, err := config.New(
		config.Scalar("port", func(s *settings) *uint16 { return &s.Port }),
		config.Secret("password", func(s *settings) *secret.String { return &s.Password }),
		config.String("name", func(s *settings) *string { return &s.Name }),
	)
	if err != nil {
		t.Fatal(err)
	}
	defaults := func(string) settings { return settings{Port: 5432} }
	for _, raw := range []string{`{"a":{"password":null}}`, `{"a":{"name":null}}`} {
		values, err := config.DecodeTable(raw, schema, defaults, nil)
		if !errors.Is(err, fault.Invalid) || err.Error() != "invalid: invalid named configuration table" || values != nil {
			t.Errorf("expected an invalid named configuration table for %s, got %v", raw, err)
		}
	}
	if values, err := config.DecodeTable(`{"a":{"port":null}}`, schema, defaults, nil); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "cannot decode configuration field a.port from named configuration: expected a whole number from 0 to 65535") || values != nil {
		t.Fatalf("expected the port decoder to reject JSON null, got %v", err)
	}
	values, err := config.DecodeTable(`{"a":{"password":"null","name":"null"}}`, schema, defaults, nil)
	if err != nil || values["a"].Password.Reveal() != "null" || values["a"].Name != "null" {
		t.Fatal("quoted strings were not preserved", err)
	}
}

func TestObjectRejectsNilTextFields(t *testing.T) {
	type settings struct {
		Password secret.String
		Name     string
	}
	schema, err := config.New(
		config.Secret("password", func(s *settings) *secret.String { return &s.Password }),
		config.String("name", func(s *settings) *string { return &s.Name }),
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"password", "name"} {
		values, err := config.DecodeObject(map[string]any{field: nil}, schema, "JSON file")
		if !errors.Is(err, fault.Invalid) || values.Data != nil {
			t.Errorf("expected a nil %s to be rejected, got %v", field, err)
		}
	}
}

func TestNamedTableNullReachesNewKeyDecoder(t *testing.T) {
	type settings struct{ Labels []string }
	labels := config.NewKey("labels", func(s *settings) *[]string { return &s.Labels }, func(raw string) ([]string, error) {
		var values []string
		err := json.Unmarshal([]byte(raw), &values)
		return values, err
	})
	schema, err := config.New(labels)
	if err != nil {
		t.Fatal(err)
	}
	defaults := func(string) settings { return settings{Labels: []string{"inherited"}} }
	named, err := config.DecodeTable(`{"main":{"labels":null}}`, schema, defaults, nil)
	entry, ok := named["main"]
	if err != nil || !ok || entry.Labels != nil {
		t.Fatal("JSON null did not clear the custom field's default", err)
	}
}
