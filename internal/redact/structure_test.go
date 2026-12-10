package redact

import (
	"bytes"
	"encoding/json"
	"testing"
)

// A URL whose "://" mixes an escaped and a raw slash never panics the formats' pass, and a value in it is still
// redacted.
func TestMixedEscapeURLDoesntPanic(t *testing.T) {
	red := New([]Set{{{Value: "configured_value_1", To: "[C]"}}}, Options{Formats: true})
	for _, c := range []struct{ in, want string }{
		{`configured_value_1 http://a x:\//`, `[C] http://a x:\//`},
		{`configured_value_1 http://a x:\//host.vendor.test/p`, `[C] http://a x:\//host.vendor.test/p`},
		{`configured_value_1 x:/\/host.vendor.test/p`, `[C] x:/\/host.vendor.test/p`},
		{`configured_value_1 x:\/\/host.vendor.test\/p`, `[C] x:\/\/host.vendor.test\/p`},
	} {
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("String(%q) panicked: %v", c.in, p)
				}
			}()
			if got := red.String(c.in); got != c.want {
				t.Errorf("String(%q) = %q, want %q", c.in, got, c.want)
			}
		}()
	}
}

func TestSameShape(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{`{"a":1,"b":[1,"x"]}`, `{"a":"[r]","b":[2,"y"]}`, true},
		{`{"a":1,"b":[1,"x"]}`, "{\n  \"a\": 1,\n  \"b\": [1, \"x\"]\n}", true},
		{`{"a":1,"b":2}`, `{"a":1,"c":2}`, false},
		{`{"a":1,"b":2}`, `{"a":1}`, false},
		{`{"a":1}`, `{"a":1,"b":2}`, false},
		{`{"a":[1,2]}`, `{"a":[1]}`, false},
		{`{"a":{"b":1}}`, `{"a":"x"}`, false},
		{`{"a":1}`, `{"a":1} x`, false},
	} {
		if got := SameShape([]byte(c.a), []byte(c.b)); got != c.same {
			t.Errorf("SameShape(%s, %s) = %v", c.a, c.b, got)
		}
	}
	if !bytes.Equal(UnreadJSON, UnreadJSON) || !json.Valid(UnreadJSON) {
		t.Error("UnreadJSON isn't JSON")
	}
}
