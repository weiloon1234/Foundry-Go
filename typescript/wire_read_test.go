package typescript

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
)

// TestClientReadsJSONLikeTheServer lets the server's strict reader decide which
// texts the client accepts, and JSON.parse what the accepted ones mean.
func TestClientReadsJSONLikeTheServer(t *testing.T) {
	limits := jsonwire.Limits{Bytes: 200, Depth: 3, Nodes: 12}
	texts := []string{
		`null`, `true`, ` false `, "\t\r\n 1 \n", ``, ` `, `1 2`, `tru`, `truex`, `nulll`, "\u00a01", "\ufeff1",
		`""`, `"text"`, `"é😀"`, `"\\"`, `"\""`, `"\\\""`, `"a\\"`, `["a\\","b\"",""]`, `"\u00e9\n\/"`, `"\ud83d\ude00"`, "\"\u007f\u2028\"",
		`"`, `"open`, `"open\"`, `"open\\\"`, `"\x"`, `"\u12"`, `"\ud800"`, `"\udc00x"`, "\"tab\t\"", "\"line\n\"", `'a'`,
		`0`, `-0`, `12345678901234567890`, `1.5e+3`, `[1E-3]`, `01`, `1.`, `.5`, `+1`, `-`, `1e`, `1-1`, `NaN`,
		`[]`, `[ ]`, `[1, 2]`, `[1,]`, `[,1]`, `[1 2]`, `[`, `]`, `[]]`,
		`{}`, `{ }`, `{"a" : 1 , "b":[true,null]}`, `{"a":1,}`, `{,}`, `{"a"}`, `{"a" 1}`, `{a:1}`, `{"a":1`, `{`,
		`{"a":1,"a":2}`, `{"a":1,"\u0061":2}`, `{"a":{"b":1},"b":1}`, `{"__proto__":{"a":1},"constructor":2}`,
		`[[[1]]]`, `[[[[1]]]]`, `[` + strings.Repeat("0,", 10) + `0]`, `[` + strings.Repeat("0,", 11) + `0]`, `{"a":1,"b":2,"c":3,"d":4,"e":5}`, `{"a":1,"b":2,"c":3,"d":4,"e":5,"f":6}`,
		`"` + strings.Repeat("a", 198) + `"`, `"` + strings.Repeat("a", 199) + `"`, `"` + strings.Repeat("é", 99) + `"`, `"` + strings.Repeat("é", 100) + `"`,
		`"` + strings.Repeat(`\\`, 99) + `"`, `"` + strings.Repeat(`\"`, 99) + `"`,
	}
	type sample struct {
		Text     string `json:"text"`
		Accepted bool   `json:"accepted"`
	}
	samples := make([]sample, len(texts))
	accepted := 0
	for i, text := range texts {
		_, err := jsonwire.Decode([]byte(text), limits)
		samples[i] = sample{text, err == nil}
		if err == nil {
			accepted++
		}
	}
	if accepted < len(texts)/3 || accepted > len(texts)*2/3 {
		t.Fatal("the samples no longer hold enough accepted and refused texts", accepted, len(texts))
	}
	encoded, err := json.Marshal(samples)
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(detailedClientManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	output = append(output, "\nexport function readJSON(input: string | Uint8Array, limits: JSONLimits): JSONValue { return parseWire(input, limits); }\n"...)
	runReleaseTypeScript(t, output, fmt.Sprintf(`
const samples=%s, limits={Bytes:%d,Depth:%d,Nodes:%d,Steps:1,Issues:1};
const native = value => {
 if (value instanceof sdk.JSONNumber) return Number(value.text);
 if (Array.isArray(value)) return value.map(native);
 if (value === null || typeof value !== "object") return value;
 assert.equal(Object.getPrototypeOf(value), null);
 return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, native(item)]));
};
for (const {text, accepted} of samples) for (const input of [text, new TextEncoder().encode(text)]) {
 if (accepted) assert.deepEqual(native(sdk.readJSON(input, limits)), JSON.parse(text), text);
 else assert.throws(() => sdk.readJSON(input, limits), sdk.ContractError, text);
}
assert.equal(sdk.readJSON("12345678901234567890", limits).text, "12345678901234567890");
// Only a JavaScript string can hold half of a surrogate pair.
for (const text of ["\"\ud800\"", "\"\udc00\"", "\"\ud83d\ud83d\ude00\"", "\ud83d"]) assert.throws(() => sdk.readJSON(text, limits), sdk.ContractError, JSON.stringify(text));
`, encoded, limits.Bytes, limits.Depth, limits.Nodes))
}
