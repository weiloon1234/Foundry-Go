package clientcontracts_test

import (
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"foundry.test/consumer/clientcontracts"
	"github.com/weiloon1234/Foundry-Go/contract"
)

// docs/guides/client-contracts.md: `json:",string"` retains its quoted wire
// behavior. Go's native decoder rejects whitespace inside the quoted integer, so
// the Go decoder and the TypeScript runtime (testdata/runtime.mjs) must reject
// the same body.
func TestQuotedIntegerRejectsInnerWhitespaceInGo(t *testing.T) {
	limits := contract.JSONLimits{Bytes: 1 << 16, Depth: 16, Nodes: 1 << 12, Steps: 1 << 14, Issues: 20}
	const body = `{"id":"0193fd8c-2075-7000-8000-000000000001","buyer_id":"0193fd8c-2075-7000-8000-000000000002","natural":"MY","large":9223372036854775807,"counter":18446744073709551615,"amount":"1.5","state":"ready","nullable":null,"quoted":%s,"exact":1.5,"when":"2026-09-17T12:34:56.123456Z","day":"2024-02-29","clock":"23:59:59.123456","local":"2026-09-17T12:34:56.123456","duration":"P1M2DT0.000003S","bytes":"AQID","keys":{"1":"one"},"tags":["one"]}`
	decode := func(quoted string) (clientcontracts.Payload, error) {
		return clientcontracts.PayloadJSON().Decode(t.Context(), []byte(strings.Replace(body, "%s", quoted, 1)), limits)
	}
	if _, err := decode(`"42"`); err != nil {
		t.Fatal("canonical body rejected: fixture body is stale", err)
	}
	if _, err := decode(`" 42 "`); err == nil {
		t.Fatal("Go accepted inner whitespace in a quoted integer")
	}

	for _, c := range quotedNumberCases(t, "integers") {
		t.Run(c.Wire, func(t *testing.T) {
			row, err := decode(c.Wire)
			if c.Value == "" {
				if err == nil {
					t.Fatal("Go accepted an invalid quoted integer", row.Quoted)
				}
			} else if err != nil || strconv.FormatInt(row.Quoted, 10) != c.Value {
				t.Fatal("Go decoded an unexpected quoted integer", row.Quoted, err)
			}
		})
	}
}

func TestQuotedFloatWireParityInGo(t *testing.T) {
	limits := contract.JSONLimits{Bytes: 4096, Depth: 4, Nodes: 16, Steps: 32, Issues: 8}
	for _, field := range []string{"wide", "narrow"} {
		for _, c := range quotedNumberCases(t, field) {
			t.Run(field+"/"+c.Wire, func(t *testing.T) {
				wide, narrow := `"0"`, `"0"`
				if field == "wide" {
					wide = c.Wire
				} else {
					narrow = c.Wire
				}
				row, err := clientcontracts.QuotedFloatsJSON().Decode(t.Context(), []byte(`{"wide":`+wide+`,"narrow":`+narrow+`}`), limits)
				if c.Value == "" {
					if err == nil {
						t.Fatal("Go accepted an invalid quoted float", row)
					}
					return
				}
				got := row.Wide
				if field == "narrow" {
					got = float64(row.Narrow)
				}
				want, parseErr := strconv.ParseFloat(c.Value, 64)
				if err != nil || parseErr != nil || math.Float64bits(got) != math.Float64bits(want) {
					t.Fatal("Go decoded an unexpected quoted float", got, want, err, parseErr)
				}
			})
		}
	}
}

type quotedNumberCase struct {
	Wire  string `json:"wire"`
	Value string `json:"value"`
}

func quotedNumberCases(t *testing.T, kind string) []quotedNumberCase {
	t.Helper()
	data, err := os.ReadFile("testdata/quoted-number-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string][]quotedNumberCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases[kind]) == 0 {
		t.Fatal("missing quoted number cases", kind)
	}
	return cases[kind]
}

// Audit 3 claim 11. Go validates a quoted float32 at its declared width and
// stores the nearest float32; the TypeScript runtime check of the same input is
// in testdata/runtime.mjs (claim 11).
func TestQuotedNarrowFloatRoundsToItsDeclaredWidthInGo(t *testing.T) {
	limits := contract.JSONLimits{Bytes: 4096, Depth: 4, Nodes: 16, Steps: 32, Issues: 8}
	row, err := clientcontracts.QuotedFloatsJSON().Decode(t.Context(), []byte(`{"wide":"0","narrow":"1.00000001"}`), limits)
	if err != nil || float64(row.Narrow) != 1 {
		t.Fatal("Go did not decode the quoted float32 at its declared width", row.Narrow, err)
	}
}
