package rec

import (
	"encoding/json"
	"testing"
)

// A record written before schema version 3 kept the proxy's refusals in blocked: read now, each
// moves to Refused (the requests', the tool calls' and a Grade command's requests'), a guard's name
// stays in Blocked, and the 502 kinds, which version 2 never wrote, aren't moved. A version 3
// record is read as written: a guard someone named like a refusal stays a guard.
func TestLegacyRefusalsMoved(t *testing.T) {
	legacy := []string{RefusedPath, RefusedQuery, RefusedBody, RefusedHeader, RefusedWebSocket, RefusedKeylessCap, RefusedSpendCap, RefusedUnreadableGrant}
	if len(legacy) != len(legacyRefusals) {
		t.Fatalf("legacyRefusals has %d kinds, want the %d version 2 wrote", len(legacyRefusals), len(legacy))
	}
	for _, v := range []int{0, 1, 2} {
		for _, kind := range append(legacy, "no deletes", RefusedResponse) {
			r := Record{SchemaVersion: v,
				Requests:  []Request{{Method: "GET", Blocked: kind}},
				ToolCalls: []ToolCall{{Tool: "x", Blocked: kind}},
				Graded:    map[string]GradeResult{"g": {Requests: []Request{{Method: "GET", Blocked: kind}}}},
			}
			type plain Record // as an older sax wrote it: its version, no remapping
			b, _ := json.Marshal(plain(r))
			var back Record
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			moved := legacyRefusals[kind]
			for what, got := range map[string][2]string{
				"request":       {back.Requests[0].Blocked, back.Requests[0].Refused},
				"tool call":     {back.ToolCalls[0].Blocked, back.ToolCalls[0].Refused},
				"grade request": {back.Graded["g"].Requests[0].Blocked, back.Graded["g"].Requests[0].Refused},
			} {
				want := [2]string{kind, ""}
				if moved {
					want = [2]string{"", kind}
				}
				if got != want {
					t.Errorf("version %d, %s %q: blocked/refused %q, want %q", v, what, kind, got, want)
				}
			}
		}
	}
	// Versions 3 and 4: read as written.
	for _, v := range []int{3, 4} {
		type plain Record
		b, _ := json.Marshal(plain(Record{SchemaVersion: v, Requests: []Request{{Blocked: RefusedSpendCap}, {Refused: RefusedPath}}}))
		var back Record
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if back.Requests[0].Blocked != RefusedSpendCap || back.Requests[0].Refused != "" || back.Requests[1].Refused != RefusedPath || back.SchemaVersion != v {
			t.Errorf("a version %d record was remapped: %+v (version %d)", v, back.Requests, back.SchemaVersion)
		}
	}
	// A record is written in this version, whichever it was read in.
	b, _ := json.Marshal(Record{SchemaVersion: 2})
	var back Record
	if err := json.Unmarshal(b, &back); err != nil || back.SchemaVersion != 4 {
		t.Errorf("a record is written in version %d (%v), want 4", back.SchemaVersion, err)
	}
}

// A schema-2 record whose request a guard named "vendor spend cap"
// blocked. The legacy mapping reads by name, so it can't tell that guard from the cap: the hit
// reads as a refusal. That's the mapping's known limit; sax now refuses a guard named as one of
// its refusal kinds (TestGuardNamedLikeRefusalRefused, proxy's TestGuardNamedLikeRefusalConfig),
// so no suite that runs today can write such a record.
func TestLegacyGuardNamedLikeRefusal(t *testing.T) {
	b := []byte(`{"schema_version":2,"requests":[{"method":"POST","url":"https://api.x.test/v1/pay","status":403,"blocked":"vendor spend cap"}],
	"tool_calls":[{"server":"s","tool":"t","is_error":true,"blocked":"ambiguous query"}]}`)
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if r.Requests[0].Blocked != "" || r.Requests[0].Refused != RefusedSpendCap || r.ToolCalls[0].Refused != RefusedQuery {
		t.Errorf("request: blocked %q refused %q; tool call: blocked %q refused %q", r.Requests[0].Blocked, r.Requests[0].Refused, r.ToolCalls[0].Blocked, r.ToolCalls[0].Refused)
	}
}
