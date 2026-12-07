package opencode

import "testing"

func stepFinish(reason string, tokens bool) []byte {
	t := ""
	if tokens {
		t = `,"tokens":{"total":10,"input":4,"output":6,"reasoning":0,"cache":{"write":0,"read":0}}`
	}
	return []byte(`{"type":"step_finish","sessionID":"ses_a","part":{"id":"p","reason":"` + reason + `","sessionID":"ses_a","type":"step-finish"` + t + `}}`)
}

// The turn's spend is accounted only when its last step finished it, with its tokens, and no
// error came.
func TestAccounted(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines [][]byte
		want  bool
	}{
		{"finished", [][]byte{stepFinish("tool-calls", true), stepFinish("stop", true)}, true},
		{"tools after a finish", [][]byte{stepFinish("stop", true), stepFinish("tool-calls", true)}, false},
		{"finished without tokens", [][]byte{stepFinish("stop", false)}, false},
		{"cut mid-step", [][]byte{stepFinish("tool-calls", true)}, false},
		{"an error", [][]byte{stepFinish("stop", true), []byte(`{"type":"error","error":{"name":"APIError","data":{"message":"overloaded"}}}`)}, false},
	} {
		p := newParser(nil, nil, nil)
		for _, l := range c.lines {
			p.line(0, l)
		}
		if got := p.accounted(); got != c.want {
			t.Errorf("%s: accounted %v, want %v", c.name, got, c.want)
		}
	}
}
