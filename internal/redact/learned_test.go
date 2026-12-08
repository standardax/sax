package redact

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// A value learned from the agent (Secret.Learned) never rewrites a URL's scheme, host or path, in
// text or in a URL field, wherever the URL lies (a curl line, JSON with "\/", a path holding "'"
// or json.Marshal's "&"); it's still redacted from a URL's userinfo, query and fragment and
// from everything else. A configured value is redacted from a path as before.
func TestLearnedValueNeverRewritesAURL(t *testing.T) {
	const real = "configured_REAL_value_1"
	red := New([]Set{{{Value: real, To: "PH_CONFIGURED_000000"}},
		{{Value: "/v1/customers", To: Marker("obtained", "bearer"), Learned: true}},
		{{Value: "https://", To: Marker("obtained", "password"), Learned: true}},
		{{Value: "pw_learned_123", To: Marker("obtained", "uri"), Learned: true}},
		{{Value: "api.vendor.test", To: Marker("obtained", "bearer"), Learned: true}}}, Options{Encoded: true, URIPasswords: true})
	for _, c := range []struct{ in, want string }{
		{"https://api.vendor.test/v1/customers/cus_1", "https://api.vendor.test/v1/customers/cus_1"},
		{"curl -X DELETE https://api.vendor.test/v1/customers/cus_1 -H x", "curl -X DELETE https://api.vendor.test/v1/customers/cus_1 -H x"},
		{`{"u":"https:\/\/api.vendor.test\/v1\/customers\/cus_1"}`, `{"u":"https:\/\/api.vendor.test\/v1\/customers\/cus_1"}`},
		{"https://api.vendor.test/x'y/v1/customers", "https://api.vendor.test/x'y/v1/customers"},
		{`"https://api.vendor.test/a&b/v1/customers"`, `"https://api.vendor.test/a&b/v1/customers"`},
		{"https://api.vendor.test/v1/x?next=/v1/customers", "https://api.vendor.test/v1/x?next=" + Marker("obtained", "bearer")},
		{"https://api.vendor.test/v1/x#/v1/customers", "https://api.vendor.test/v1/x#" + Marker("obtained", "bearer")},
		{"https://u:pw_learned_123@api.vendor.test/v1/customers", "https://u:" + Marker("obtained", "uri") + "@api.vendor.test/v1/customers"},
		{"see /v1/customers for more", "see " + Marker("obtained", "bearer") + " for more"},
		{"https://api.vendor.test/v1/" + real, "https://api.vendor.test/v1/PH_CONFIGURED_000000"},
	} {
		if got := red.String(c.in); got != c.want {
			t.Errorf("String(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"https://api.vendor.test/v1/customers/cus_1", "https://api.vendor.test/v1/customers/cus_1"},
		{"https://api.vendor.test/v1/x?next=/v1/customers", "https://api.vendor.test/v1/x?next=" + Marker("obtained", "bearer")},
		{"https://u:pw_learned_123@api.vendor.test/p", "https://u:" + Marker("obtained", "uri") + "@api.vendor.test/p"},
		{"https://api.vendor.test/" + real + "?k=" + real, "https://api.vendor.test/PH_CONFIGURED_000000?k=PH_CONFIGURED_000000"},
		{"https://api.vendor.test/a\"b/v1/customers", "https://api.vendor.test/a\"b/v1/customers"},
	} {
		if got := red.URL(c.in); got != c.want {
			t.Errorf("URL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if s := red.Structural(); s.String("x /v1/customers y") != "x /v1/customers y" || s.String(real) != "PH_CONFIGURED_000000" {
		t.Error("Structural redacts a learned value, or misses a configured one")
	}
	if v := red.ValuesOnly().Structural(); v.HasRules() {
		t.Error("ValuesOnly().Structural() has rules again")
	}
}

// A form a configured value and a learned one share is the configured value's, its replacement
// kept, and redacted inside a URL too.
func TestConfiguredFormWinsOverLearned(t *testing.T) {
	const v = "shared_value_123"
	red := New([]Set{{{Value: v, To: Marker("obtained", "bearer"), Learned: true}}, {{Value: v, To: "PH_SHARED"}}}, Options{})
	if got := red.String("https://h.test/" + v); got != "https://h.test/PH_SHARED" {
		t.Errorf("got %q", got)
	}
	if red.Structural() != red {
		t.Error("no learned-only form, yet a separate Structural")
	}
}

// At an offset inside a URL where a learned form matches, a shorter configured form is still
// replaced.
func TestShorterConfiguredFormInsideALearnedOne(t *testing.T) {
	red := New([]Set{{{Value: "abcdefgh12", To: "PH"}}, {{Value: "abcdefgh1234", To: "L", Learned: true}}}, Options{})
	if got := red.String("https://h.test/abcdefgh1234"); got != "https://h.test/PH34" {
		t.Errorf("got %q", got)
	}
}

// JSON stays JSON: a greedy pattern redacts a string's value and stops at its quote; keys,
// repeated keys, numbers, escapes and order are kept; unchanged JSON comes back byte for byte.
func TestJSONStrings(t *testing.T) {
	red := New([]Set{{{Value: "secret_value_99", To: "[redacted x/y]"}}}, Options{
		Patterns: []*regexp.Regexp{regexp.MustCompile(`sk-\S+`), regexp.MustCompile(`4111[0-9]{12}`)}, PatternTo: "[redacted obtained/key]"})
	for _, c := range []struct{ in, want string }{
		{`{"key":"sk-12345678","id":"t1"}`, `{"key":"[redacted obtained/key]","id":"t1"}`},
		{`{ "a" : [1, 2.50, true, null], "a":"dup", "sk-key123":"x" }`, `{"a":[1,2.50,true,null],"a":"dup","[redacted obtained/key]":"x"}`},
		{`{"card":4111111111111111}`, `{"card":"[redacted obtained/key]"}`},
		{`{"t":"secret_value_99 & <b>"}`, `{"t":"[redacted x/y] & <b>"}`},
		{`{"plain": "kept as it was"}`, `{"plain": "kept as it was"}`},
		{`not json sk-1234567 "x"`, `not json [redacted obtained/key] "x"`},
		{`{"a":1} {"b":2}`, `{"a":1} {"b":2}`},
		{`[[],{},"",{"n":{"m":["sk-abcdefgh"]}}]`, `[[],{},"",{"n":{"m":["[redacted obtained/key]"]}}]`},
	} {
		got := string(red.JSON([]byte(c.in)))
		if got != c.want {
			t.Errorf("JSON(%s) = %s, want %s", c.in, got, c.want)
		}
		if json.Valid([]byte(c.in)) && !json.Valid([]byte(got)) {
			t.Errorf("JSON(%s) isn't JSON: %s", c.in, got)
		}
	}
	// A learned value never renames a key; a rule written across quotes still takes its match.
	lr := New([]Set{{{Value: "customer_id", To: "[L]", Learned: true}}}, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`"token"\s*:\s*"[^"]+"`)}})
	if got := string(lr.JSON([]byte(`{"customer_id":"customer_id"}`))); got != `{"customer_id":"[L]"}` {
		t.Errorf("key: %s", got)
	}
	if got := string(lr.JSON([]byte(`{"token":"realsecret123"}`))); strings.Contains(got, "realsecret123") {
		t.Errorf("a rule across quotes kept its match: %s", got)
	}
	if got := red.JSON(nil); got != nil {
		t.Errorf("nil: %q", got)
	}
	if strings.Contains(string(red.JSON([]byte(`{"x":"secret_value_99"}`))), "secret_value_99") {
		t.Error("value kept")
	}
}
