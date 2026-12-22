package value_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/weiloon1234/Foundry-Go/value"
)

func TestListIsNeverNull(t *testing.T) {
	type payload struct {
		Items value.List[string] `json:"items"`
	}
	limits := value.JSONEncodingLimits{Bytes: 1024, Depth: 8, Nodes: 64, Steps: 256}
	for _, input := range []payload{{}, {Items: value.List[string]{}}} {
		data, err := value.EncodeJSON(context.Background(), input, limits)
		if err != nil || string(data) != `{"items":[]}` {
			t.Fatalf("encoded %s, %v", data, err)
		}
		if legacy, err := json.Marshal(input); err != nil || string(legacy) != `{"items":[]}` {
			t.Fatalf("encoding/json encoded %s, %v", legacy, err)
		}
	}
	data, err := value.EncodeJSON(context.Background(), payload{Items: value.List[string]{"a", "b"}}, limits)
	if err != nil || string(data) != `{"items":["a","b"]}` {
		t.Fatalf("encoded %s, %v", data, err)
	}
	if _, err := value.EncodeJSON(context.Background(), payload{Items: value.List[string]{"bad\xff"}}, limits); err == nil {
		t.Fatal("invalid UTF-8 inside a list was accepted")
	}
	var decoded payload
	if err := json.Unmarshal([]byte(`{"items":null}`), &decoded); err == nil {
		t.Fatal("null list decoded")
	}
	if err := json.Unmarshal([]byte(`{"items":[]}`), &decoded); err != nil || decoded.Items == nil || len(decoded.Items) != 0 {
		t.Fatalf("empty list = %#v, %v", decoded.Items, err)
	}
}

func TestParseJSONChecksListElementsLikeSliceElements(t *testing.T) {
	type item struct {
		Name string `json:"name"`
	}
	type payload struct {
		Items value.List[item] `json:"items"`
	}
	for _, input := range []string{
		`{"items":null}`,
		`{"items":[null]}`,
		`{"items":[{}]}`,
		`{"items":[{"nmae":"x"}]}`,
		`{"items":[{"NAME":"x"}]}`,
		`{"items":[{"name":"a","NAME":"b"}]}`,
	} {
		if _, err := value.ParseJSON[payload](input); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
	if _, err := value.ParseJSON[value.List[item]](`[null]`); err == nil {
		t.Error("accepted a null element of a top-level list")
	}
	document, err := value.ParseJSON[payload](`{"items":[{"name":"x"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := document.Decode()
	if err != nil || len(decoded.Items) != 1 || decoded.Items[0].Name != "x" {
		t.Fatalf("decoded %#v, %v", decoded, err)
	}
	// A list of bytes keeps the base64 form of a byte slice.
	if _, err := value.NewJSON(value.List[byte]{1, 2}); err != nil {
		t.Fatal(err)
	}
}
