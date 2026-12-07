package rec

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// A tool call's JSON is written embedded when it reads back byte for byte, else as base64 (as
// version 1 wrote every []byte), and both read back to the bytes the run saw, indented or not.
func TestJSONValueRoundTrips(t *testing.T) {
	for _, tc := range []struct {
		in       string
		embedded bool
	}{
		{`{"query":"invoices","limit":5}`, true},
		{`[1,2,3]`, true},
		{`42`, true},
		{`true`, true},
		{`{"a": 1}`, false},                 // not compact: indenting and compacting would change it
		{`"just a string"`, false},          // a JSON string is how base64 reads
		{`null`, false},                     // null reads as nothing
		{`{"html":"<b>&</b>"}`, false},      // encoding/json would escape <, > and &
		{"{\"x\":\" \"}", false},            // and U+2028
		{`{"cut":"trunc`, false},            // not JSON
		{"{\"bad\":\"\xff\"}", false},       // not UTF-8
		{` {"lead":1}`, false},              // leading space: not compact
		{`{"a":1,"a":2}`, false},            // a repeated key: readers disagree on which counts
		{`{"o":{"a":1,"a":2}}`, false},      // nested too
		{`{"a":{"b":1},"c":{"b":2}}`, true}, // the same key in two objects is fine
		{`[{"a":1},{"a":2}]`, true},
		{`{"a":[1],"a":2}`, false}, // a repeated key after an array value
		{`{"a":[{"b":1}],"c":3,"a":4}`, false},
		{`{"a":[1,{"a":2}],"b":"a"}`, true},
	} {
		tcall := ToolCall{Server: "s", Tool: "t", Args: []byte(tc.in), Result: []byte(tc.in)}
		for _, indent := range []bool{false, true} {
			var b []byte
			var err error
			if indent {
				b, err = json.MarshalIndent(tcall, "", "  ")
			} else {
				b, err = json.Marshal(tcall)
			}
			if err != nil {
				t.Fatalf("%q: %v", tc.in, err)
			}
			b64 := `"` + base64.StdEncoding.EncodeToString([]byte(tc.in)) + `"`
			if got := bytes.Contains(b, []byte(b64)); got == tc.embedded {
				t.Errorf("%q (indent %v): embedded %v, want %v: %s", tc.in, indent, !got, tc.embedded, b)
			}
			var back ToolCall
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatalf("%q: %v", tc.in, err)
			}
			if string(back.Args) != tc.in || string(back.Result) != tc.in {
				t.Errorf("%q (indent %v) read back as %q, %q", tc.in, indent, back.Args, back.Result)
			}
		}
	}
}

// Version 1's base64, and JSON null, read as before; an empty value is left out.
func TestJSONValueReadsVersion1(t *testing.T) {
	var c ToolCall
	in := `{"tool":"t","args":"` + base64.StdEncoding.EncodeToString([]byte(`{"q":1}`)) + `","result":null}`
	if err := json.Unmarshal([]byte(in), &c); err != nil || string(c.Args) != `{"q":1}` || c.Result != nil {
		t.Errorf("%+v %v", c, err)
	}
	var r RejectedCall
	if err := json.Unmarshal([]byte(`{"tool":"t","args":{"q": 1},"error":"no"}`), &r); err != nil || string(r.Args) != `{"q":1}` {
		t.Errorf("%+v %v", r, err)
	}
	b, _ := json.Marshal(RejectedCall{Tool: "t"})
	if strings.Contains(string(b), "args") {
		t.Errorf("an empty args is written: %s", b)
	}
	b, _ = json.Marshal(RejectedCall{Tool: "t", Args: []byte(`{"q":1}`), Error: "no"})
	if !strings.Contains(string(b), `"args":{"q":1}`) || !strings.Contains(string(b), `"error":"no"`) {
		t.Errorf("a rejected call is written as %s", b)
	}
}

func TestUSD(t *testing.T) {
	for in, want := range map[float64]float64{0.061791200000000004: 0.061791, 1.0000004: 1, 1.0000006: 1.000001, -0.0000001: 0, 0: 0} {
		if got := USD(in); got != want {
			t.Errorf("USD(%v) = %v, want %v", in, got, want)
		}
	}
	a, c := 0.1, 0.2 // variables: Go folds the constant 0.1 + 0.2 to exactly 0.3
	b, _ := json.Marshal(Record{CostUSD: 0.061791200000000004, AgentUSD: a + c})
	if !strings.Contains(string(b), `"cost_usd":0.061791`) || !strings.Contains(string(b), `"agent_usd":0.3`) {
		t.Errorf("a record is written as %.300s", b)
	}
}
