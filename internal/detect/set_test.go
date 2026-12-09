package detect

import (
	"math"
	"strings"
	"testing"
	"time"
)

type fixed []Span

func (f fixed) Detect(string, Position) []Span { return f }

// lit is a detector finding every occurrence of v.
type lit struct {
	v, kind string
	known   bool
}

func (l lit) Detect(text string, _ Position) []Span {
	var out []Span
	for i := 0; ; {
		j := strings.Index(text[i:], l.v)
		if j < 0 {
			return out
		}
		out = append(out, Span{Start: i + j, End: i + j + len(l.v), Kind: l.kind, Known: l.known})
		i += j + 1
	}
}

func TestSetOutOfBounds(t *testing.T) {
	s := &Set{Slots: []Detector{fixed{{Start: -1, End: 3}, {Start: 2, End: 99}, {Start: 4, End: 4}, {Start: 5, End: 2}}}}
	if got, _ := s.Redact("hello", Position{}); got != "hello" {
		t.Errorf("out-of-bounds spans changed the text: %q", got)
	}
}

func TestSetMarkersProtected(t *testing.T) {
	val := "configured-value-123"
	for _, m := range []string{"[redacted]", `{"[redacted]":true}`, "[redacted format/dash-sk-key]", "[redacted slot/api_key]",
		"[redacted unrecognized/api_key]", "[redacted obtained/bearer]", "[redacted github/token]"} {
		s := &Set{Builtin: []Detector{lit{v: "redacted", kind: "format/x", known: true}}, Kinds: []string{"github"}}
		if got, _ := s.Redact("a "+m+" b", Position{}); got != "a "+m+" b" {
			t.Errorf("marker %q re-redacted: %q", m, got)
		}
	}
	// An unknown kind isn't protected.
	s := &Set{Builtin: []Detector{lit{v: "redacted", kind: "format/x", known: true}}}
	if got, _ := s.Redact("[redacted other/x]", Position{}); got == "[redacted other/x]" {
		t.Error("a marker of a kind outside the vocabulary was protected")
	}
	// Configured values are never spared for a marker.
	s = &Set{Values: []Detector{lit{v: val, kind: "cred/key", known: true}}}
	if got, _ := s.Redact(`echo "[redacted format/`+val+`]"`, Position{}); strings.Contains(got, val) {
		t.Errorf("a configured value inside a marker-like text survived: %q", got)
	}
}

func TestSetKeepAndNotSecrets(t *testing.T) {
	ph := "sk-placeholder-0000"
	s := &Set{Builtin: []Detector{lit{v: "sk-placeholder", kind: "format/k", known: true}, lit{v: "sk-placeholder-0000XYZ", kind: "format/k", known: true}},
		Keep: []string{ph}}
	if got, _ := s.Redact("a "+ph+" b", Position{}); got != "a "+ph+" b" {
		t.Errorf("a span within a Keep value was redacted: %q", got)
	}
	if got, _ := s.Redact(ph+"XYZ", Position{}); got != "[redacted format/k]" {
		t.Errorf("a span holding a Keep value and more wasn't redacted whole: %q", got)
	}
	ns := CompileNotSecrets([]NotSecret{{Pattern: `pub_[a-z0-9]{8}`}})
	s = &Set{Builtin: []Detector{lit{v: "pub_abcd1234", kind: "format/p", known: true}},
		Registered: []Detector{lit{v: "pub_zzzz9999", kind: "format/r", known: true}}, NotSecrets: ns}
	if got, _ := s.Redact("pub_abcd1234 pub_zzzz9999", Position{}); got != "pub_abcd1234 [redacted format/r]" {
		t.Errorf("not_secrets: %q (spares built-ins, never registered formats)", got)
	}
}

func TestSetMerge(t *testing.T) {
	// Overlaps join, the earliest tier naming the result; touching spans stay apart.
	s := &Set{
		Values:  []Detector{fixed{{Start: 2, End: 6, Kind: "cred/key", Known: true}}},
		Builtin: []Detector{fixed{{Start: 0, End: 4, Kind: "format/a", Known: true}, {Start: 6, End: 8, Kind: "format/b", Known: true}}},
	}
	if got, _ := s.Redact("0123456789", Position{}); got != "[redacted cred/key][redacted format/b]89" {
		t.Errorf("merge: %q", got)
	}
	// Replace is honored.
	s = &Set{Values: []Detector{fixed{{Start: 0, End: 3, Kind: "cred/key", Replace: "PH", Known: true}}}}
	if got, _ := s.Redact("abcdef", Position{}); got != "PHdef" {
		t.Errorf("Replace: %q", got)
	}
}

func TestSetCandidates(t *testing.T) {
	random := key("", 32)
	// A candidate covered by known spans is dropped, and isn't loud.
	s := &Set{Builtin: []Detector{fixed{{Start: 0, End: 32, Kind: "format/x", Known: true}}}, Slots: []Detector{fixed{{Start: 0, End: 32, Kind: "slot/api_key"}}}}
	got, fs := s.Redact(random, Position{Where: Field, Name: "api_key", Loud: true})
	if got != "[redacted format/x]" || len(fs) != 0 {
		t.Errorf("covered candidate: %q %v", got, fs)
	}
	// Quiet: redacted as a slot, no finding.
	s = &Set{Slots: []Detector{fixed{{Start: 0, End: 32, Kind: "slot/api_key"}}}}
	if got, fs := s.Redact(random, Position{Where: Field, Name: "api_key"}); got != "[redacted slot/api_key]" || len(fs) != 0 {
		t.Errorf("quiet candidate: %q %v", got, fs)
	}
	// Loud: unrecognized, with a finding that holds no byte of the value.
	got, fs = s.Redact(random, Position{Where: Field, Name: "api_key", Host: "api.example.test", Loud: true})
	if got != "[redacted unrecognized/api_key]" || len(fs) != 1 {
		t.Fatalf("loud candidate: %q %v", got, fs)
	}
	if f := fs[0]; f.Length != 32 || f.Where != Field || f.Name != "api_key" || f.Host != "api.example.test" || f.Classes != "letters, digits" {
		t.Errorf("finding: %+v", f)
	}
	// Loud but not random: quiet.
	s = &Set{Slots: []Detector{fixed{{Start: 0, End: 12, Kind: "slot/password"}}}}
	if got, fs := s.Redact("Winter2026!x", Position{Where: Field, Name: "password", Loud: true}); got != "[redacted slot/password]" || len(fs) != 0 {
		t.Errorf("human password: %q %v", got, fs)
	}
	// Check: the randomness test reads the decoded value the slot detector gives.
	s = &Set{Slots: []Detector{fixed{{Start: 6, End: 30, Kind: "slot/authorization", Check: "password"}}}}
	if _, fs := s.Redact("Basic YWRtaW46cGFzc3dvcmQ=xxxxxx", Position{Where: Header, Name: "authorization", Loud: true}); len(fs) != 0 {
		t.Errorf("Check ignored: %v", fs)
	}
}

func TestRandom(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want bool
	}{
		{key("", 15), false},
		{key("", 16), true},
		{"abcdefghijklmnopqrstuvw", false}, // 23 bytes, no digit
		{"abcdefghijklmnopqrstuvwx", true}, // 24 bytes, no digit
		{"aaaaaaaa11111111", false},        // low entropy
		{"ak_live_********a1b2c3d4", false},
		{"ak_live_•••a1b2c3d4e5f6g7", false},
		{"test_api_key_12345", true}, // quiet in requests by position, not by a dummy filter
		{key("", 10) + " " + key("", 10), false},
	} {
		if got := Random(tc.v); got != tc.want {
			t.Errorf("Random(%q) = %v, want %v (entropy %.2f)", tc.v, got, tc.want, Entropy(tc.v))
		}
	}
	if e := Entropy("ab"); math.Abs(e-1) > 1e-9 {
		t.Errorf("Entropy(ab) = %v", e)
	}
	if got := Classes(`a1_-!`); got != "letters, digits, _, -, punctuation" {
		t.Errorf("Classes = %q", got)
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"APIKey": "api_key", "myAPIKey": "my_api_key", "X-API-Key": "x_api_key", "X-CSRF-Token": "x_csrf_token",
		"accessToken": "access_token", "client_secret": "client_secret", "Authorization": "authorization",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
	if Header.String() != "header" || Path.String() != "path" {
		t.Errorf("Where.String: %s %s", Header, Path)
	}
}

func FuzzBuiltin(f *testing.F) {
	for _, r := range Rules() {
		f.Add("x " + strings.Join(r.Example, "") + " y")
	}
	f.Add("[redacted format/jwt] sk-;rm -rf / postgres://a:b@c")
	f.Fuzz(func(t *testing.T, text string) {
		s := &Set{Builtin: []Detector{Builtin()}}
		spans, _ := s.Spans(text, Position{})
		for _, sp := range spans {
			v := text[sp.Start:sp.End]
			bad := "\"'`;|&$()<>@"
			if sp.Kind != "format/pem-private-key" {
				bad += " \t\r\n:"
			}
			if strings.ContainsAny(v, bad) {
				t.Errorf("span %q (%s) holds a delimiter", v, sp.Kind)
			}
			if markerRE.MatchString(text) {
				for _, m := range markerRE.FindAllStringIndex(text, -1) {
					if sp.Start < m[1] && m[0] < sp.End {
						t.Errorf("span %q overlaps a marker", v)
					}
				}
			}
		}
		once, _ := s.Redact(text, Position{})
		twice, _ := s.Redact(once, Position{})
		if once != twice {
			t.Errorf("not idempotent: %q then %q", once, twice)
		}
	})
}

// A slot's name reaches a marker and a Finding only as a marker name.
func TestSlotNameSanitized(t *testing.T) {
	random := key("", 32)
	s := &Set{Slots: []Detector{fixed{{Start: 0, End: 32}}}}
	for name, want := range map[string]string{"apiKey": "api_key", "a b]": "value", key("", 70): "value", key("sk-", 20): "value"} {
		got, fs := s.Redact(random, Position{Where: Field, Name: name, Loud: true})
		if got != "[redacted unrecognized/"+want+"]" || len(fs) != 1 || fs[0].Name != want {
			t.Errorf("name %q: %q %v", name, got, fs)
		}
	}
}

// A refused match skips its run of token bytes, so the search stays linear.
func TestBoundedLinear(t *testing.T) {
	text := "x" + strings.Repeat("sk-A", 250000)
	s := &Set{Builtin: []Detector{Builtin()}}
	done := make(chan struct{})
	go func() { s.Redact(text, Position{}); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a 1 MB run of refused matches took over 10s")
	}
	if got, _ := s.Redact("x"+key("sk-", 30)+" "+key("sk-", 30), Position{}); !strings.HasSuffix(got, " [redacted format/dash-sk-key]") || !strings.HasPrefix(got, "x"+key("sk-", 30)) {
		t.Errorf("a token after a refused run: %q", got)
	}
}
