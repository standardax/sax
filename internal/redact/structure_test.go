package redact

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// A URL whose "://" mixes an escaped and a raw slash (as urlTextRE takes it) never panics, and its
// host and path are still kept from a learned value.
func TestMixedEscapeURLDoesntPanic(t *testing.T) {
	red := New([]Set{{{Value: "learned_value_1", To: "[L]", Learned: true}}, {{Value: "host.vendor.test", To: "[H]", Learned: true}}}, Options{})
	for _, c := range []struct{ in, want string }{
		{`learned_value_1 http://a x:\//`, `[L] http://a x:\//`},
		{`learned_value_1 http://a x:\//host.vendor.test/p`, `[L] http://a x:\//host.vendor.test/p`},
		{`learned_value_1 x:/\/host.vendor.test/p`, `[L] x:/\/host.vendor.test/p`},
		{`learned_value_1 x:\/\/host.vendor.test\/p`, `[L] x:\/\/host.vendor.test\/p`},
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

// A KeyPattern written for a whole URL still matches a URL field once a value is learned.
func TestURLPatternWithLearnedValue(t *testing.T) {
	pat := regexp.MustCompile(`https://hooks\.vendor\.test/\S+`)
	for _, learned := range []bool{false, true} {
		sets := []Set{{{Value: "configured_value_1", To: "PH"}}}
		if learned {
			sets = append(sets, Set{{Value: "some_learned_9", To: "[L]", Learned: true}})
		}
		red := New(sets, Options{Patterns: []*regexp.Regexp{pat}})
		got := red.URL("https://hooks.vendor.test/T000/B000/hooksecret123")
		if got != Redacted {
			t.Errorf("learned=%v: URL = %q, want %q", learned, got, Redacted)
		}
	}
	// A learned value still never rewrites the host or path, and a rule still sees the query.
	red := New([]Set{{{Value: "api.vendor.test", To: "[L]", Learned: true}}}, Options{URIPasswords: true, Patterns: []*regexp.Regexp{regexp.MustCompile(`tok_[a-z0-9]{8,}`)}})
	if got, want := red.URL("https://u:pw_123456@api.vendor.test/x?t=tok_abcdefgh1"), "https://u:"+Redacted+"@api.vendor.test/x?t="+Redacted; got != want {
		t.Errorf("URL = %q, want %q", got, want)
	}
}

// A key pattern matching a URL's userinfo never takes its host and path, learned value or not; one
// written for a whole URL with its userinfo still takes it.
func TestURLUserinfoMatchKeepsHost(t *testing.T) {
	for _, learned := range []bool{false, true} {
		var sets []Set
		if learned {
			sets = []Set{{{Value: "some_learned_9", To: "[L]", Learned: true}}}
		}
		red := New(sets, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`sk-\S+`)}})
		if got, want := red.URL("https://sk-x@target.test/admin/delete"), "https://"+Redacted+"target.test/admin/delete"; got != want {
			t.Errorf("learned=%v: URL = %q, want %q", learned, got, want)
		}
		dsn := New(sets, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`https://[^@]+@hooks\.vendor\.test/\S+`)}})
		if got := dsn.URL("https://u:x@hooks.vendor.test/T0/B0/hooksecret"); got != Redacted {
			t.Errorf("learned=%v: whole-URL pattern: %q", learned, got)
		}
		if got, want := red.URL("https://sk-a@target.test/admin/delete/sk-b"), "https://"+Redacted+"target.test/admin/delete/"+Redacted; got != want {
			t.Errorf("learned=%v: URL = %q, want %q", learned, got, want)
		}
	}
}

// A greedy pattern matching across members never takes another argument: the member it starts in
// loses its value, the rest stay; a learned value never renames a key in the fallback; and a match
// that can't be kept to its members turns the whole into UnreadJSON, never a JSON with a member gone.
func TestJSONStringsFallbackKeepsMembers(t *testing.T) {
	greedy := New([]Set{{{Value: "id_learned_1", To: "[L]", Learned: true}}}, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`sk-\S+`)}})
	got := string(greedy.JSON([]byte(`{"x":"sk-","id":"cus_1","note":"a b"}`)))
	if want := `{"x":"[redacted]","id":"cus_1","note":"a b"}`; got != want {
		t.Errorf("greedy: %s, want %s", got, want)
	}
	got = string(greedy.JSON([]byte(`{"id_learned_1":"sk-","id":"cus_1","note":"a b"}`)))
	if want := `{"id_learned_1":"[redacted]","id":"cus_1","note":"a b"}`; got != want {
		t.Errorf("learned key: %s, want %s", got, want)
	}
	long := New(nil, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`sk-\S{20,}`)}})
	got = string(long.JSON([]byte(`{"x":"sk-","id":"cus_1","note":"a b"}`)))
	if got != string(UnreadJSON) && !strings.Contains(got, `"id":"cus_1"`) {
		t.Errorf("long: %s lost a member", got)
	}
	if !json.Valid([]byte(got)) || long.String(got) != got {
		t.Errorf("long: %s", got)
	}
	keyStart := New(nil, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`sk-\S+`)}})
	got = string(keyStart.JSON([]byte(`{"sk-":"a","id":"cus_1"}`)))
	if got != string(UnreadJSON) {
		t.Errorf("a match starting in a key: %s, want UnreadJSON", got)
	}
	tok := New(nil, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`"token"\s*:\s*"[^"]+"`)}})
	got = string(tok.JSON([]byte(`{"token":"realsecret123","id":"cus_1","n":{"token":"other_secret1"}}`)))
	if want := `{"token":"[redacted]","id":"cus_1","n":{"token":"[redacted]"}}`; got != want {
		t.Errorf("token: %s, want %s", got, want)
	}
}

// A match at a string's end takes only what it matched, never what came before it; a match that
// needs the closing quote takes the whole value, never leaving most of it.
func TestJSONStringsFallbackKeepsTheStart(t *testing.T) {
	red := New(nil, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`sk-\S+`)}})
	got := string(red.JSON([]byte(`{"sql":"DROP TABLE users -- sk-","id":"cus_1"}`)))
	if want := `{"sql":"DROP TABLE users -- [redacted]","id":"cus_1"}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if again := string(red.JSON([]byte(got))); again != got {
		t.Errorf("again: %s", again)
	}
	if got := string(red.JSON([]byte(`"x sk-"`))); got != `"x [redacted]"` {
		t.Errorf("a string alone: %s", got)
	}
	q := New(nil, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`secret_[a-z]{10}"`)}})
	got = string(q.JSON([]byte(`{"v":"secret_abcdefghij"}`)))
	if want := `{"v":"[redacted]"}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// A member whose value isn't a string (a number, true, null) is replaced the same way.
func TestJSONStringsFallbackScalarMember(t *testing.T) {
	red := New(nil, Options{Patterns: []*regexp.Regexp{regexp.MustCompile(`"pin"\s*:\s*[0-9]+`)}})
	got := string(red.JSON([]byte(`{"pin":12345678,"ok":true,"z":null,"list":[1,{"pin":99}]}`)))
	if want := `{"pin":"[redacted]","ok":true,"z":null,"list":[1,{"pin":"[redacted]"}]}`; got != want {
		t.Errorf("got %s, want %s", got, want)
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
