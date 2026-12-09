package pattern

import (
	"net/url"
	"testing"

	"github.com/standardax/sax/internal/query"
)

func TestMatch(t *testing.T) {
	cases := []struct {
		spec       Spec
		host, path string
		want       bool
		params     map[string]string
	}{
		{Spec{Host: "api.acmeprint.example", Path: "/print-jobs/"}, "api.acmeprint.example", "/print-jobs", true, nil},
		{Spec{Host: "api.acmeprint.example", Path: "/print-jobs/"}, "api.acmeprint.example", "/print-jobs/1", false, nil},
		{Spec{Host: "api.acmeprint.example", Path: "/print-jobs/{id}/status/"}, "api.acmeprint.example", "/print-jobs/42/status/", true, map[string]string{"id": "42"}},
		{Spec{Host: "api.acmeprint.example", Path: "/v1/billing/*"}, "api.acmeprint.example", "/v1/billing", true, nil},
		{Spec{Host: "api.acmeprint.example", Path: "/v1/billing/*"}, "api.acmeprint.example", "/v1/billing/x/y", true, nil},
		{Spec{Host: "api.acmeprint.example", Path: "/v1/billing/*"}, "api.acmeprint.example", "/v1/bill", false, nil},
		{Spec{Host: "*.neon.tech", Path: "/*"}, "ep-x.us-east-2.aws.neon.tech", "/sql", true, nil},
		{Spec{Host: "*.neon.tech", Path: "/*"}, "neon.tech", "/", false, nil},
		{Spec{Host: "API.AcmePrint.example", Path: "/*"}, "api.acmeprint.example:443", "/x", true, nil},
		{Spec{Host: "db:5432", Path: "/*"}, "db:5433", "/", false, nil},
		{Spec{Host: "api.acmeprint.example", Path: "/*", Except: []Spec{{Host: "api.acmeprint.example", Path: "/api-docs/*"}}}, "api.acmeprint.example", "/api-docs/docs", false, nil},
		{Spec{Host: "api.acmeprint.example", Path: "/*", Except: []Spec{{Host: "api.acmeprint.example", Path: "/api-docs/*"}}}, "api.acmeprint.example", "/print-jobs/", true, nil},
	}
	for _, c := range cases {
		params, ok := c.spec.Match(c.host, c.path, nil)
		if ok != c.want {
			t.Errorf("%+v on %s%s: got %v, want %v", c.spec, c.host, c.path, ok, c.want)
			continue
		}
		for k, v := range c.params {
			if params[k] != v {
				t.Errorf("%+v on %s%s: param %s = %q, want %q", c.spec, c.host, c.path, k, params[k], v)
			}
		}
	}
}

func TestQuery(t *testing.T) {
	s := Spec{Host: "h", Path: "/x", Query: map[string]string{"mode": "test", "k": "*"}}
	if _, ok := s.Match("h", "/x", map[string][]string{"mode": {"test"}, "k": {"1"}}); !ok {
		t.Error("expected match")
	}
	if _, ok := s.Match("h", "/x", map[string][]string{"mode": {"live"}, "k": {"1"}}); ok {
		t.Error("expected no match on value")
	}
	if _, ok := s.Match("h", "/x", map[string][]string{"mode": {"test"}}); ok {
		t.Error("expected no match without k")
	}
}

func TestBestPrefersLiteral(t *testing.T) {
	specs := []Spec{{Host: "api.mail.example", Path: "/emails/{id}"}, {Host: "api.mail.example", Path: "/emails/batch"}}
	i, _ := Best(specs, "api.mail.example", "/emails/batch", nil)
	if i != 1 {
		t.Fatalf("got %d, want the literal pattern", i)
	}
	i, params := Best(specs, "api.mail.example", "/emails/abc", nil)
	if i != 0 || params["id"] != "abc" {
		t.Fatalf("got %d %v", i, params)
	}
}

// Requests are matched in canonical form: a path's dot segments and repeated slashes, and a
// host's trailing dot, can't slip a request past a pattern or into an Except.
func TestCanonicalForm(t *testing.T) {
	acme := Spec{Host: "api.acmeprint.example", Path: "/*", Except: []Spec{{Host: "api.acmeprint.example", Path: "/api-docs/*"}}}
	emails := Spec{Host: "api.mail.example", Path: "/emails/*"}
	for _, c := range []struct {
		spec       Spec
		host, path string
		want       bool
	}{
		{acme, "api.acmeprint.example", "/api-docs/../print-jobs/", true},
		{acme, "api.acmeprint.example", "/api-docs/./x", false},
		{acme, "api.acmeprint.example.", "/print-jobs/", true},
		{acme, "API.ACMEPRINT.EXAMPLE.:443", "/print-jobs/", true},
		{emails, "api.mail.example", "/./emails/batch", true},
		{emails, "api.mail.example", "//emails//batch", true},
		{emails, "api.mail.example", "/v1/../emails", true},
		{emails, "api.mail.example", "/../../emails", true},
		{emails, "api.mail.example", "/emails/../domains", false},
		{Spec{Host: "api.mail.example.", Path: "/emails"}, "api.mail.example", "/emails", true},
		{Spec{Host: "*.neon.tech", Path: "/*"}, "ep-1.neon.tech.", "/sql", true},
		{Spec{Host: "*.neon.tech", Path: "/*"}, "neon.tech.", "/sql", false},
		{Spec{Host: "h", Path: "/p/{id}"}, "h", "/p/.", false},
	} {
		if _, ok := c.spec.Match(c.host, c.path, nil); ok != c.want {
			t.Errorf("%+v on %s%s: got %v, want %v", c.spec, c.host, c.path, ok, c.want)
		}
	}
	for in, want := range map[string]string{"API.x.com.": "api.x.com", "a.b.:8443": "a.b:8443", "[::1]:443": "[::1]:443", "h": "h"} {
		if got := HostOf(in); got != want {
			t.Errorf("HostOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// Ports compare as numbers, and a pattern's default port matches a request on its scheme's
// default port, which arrives without one.
func TestHostMatchPorts(t *testing.T) {
	for _, c := range []struct {
		pat, host string
		want      bool
	}{
		{"api.x.test:443", "api.x.test", true},
		{"api.x.test:80", "api.x.test", true},
		{"api.x.test:443", "api.x.test:443", true},
		{"api.x.test:8443", "api.x.test:08443", true},
		{"api.x.test:08443", "api.x.test:8443", true},
		{"api.x.test:8443", "api.x.test", false},
		{"api.x.test:8443", "api.x.test:8444", false},
		{"api.x.test:8443", "api.x.test:+8443", false},
		{"api.x.test:443", "api.x.test:8443", false},
		{"api.x.test", "api.x.test:8443", true},
		{"*.x.test:443", "a.x.test", true},
	} {
		if got := HostMatch(c.pat, c.host); got != c.want {
			t.Errorf("HostMatch(%q, %q) = %v, want %v", c.pat, c.host, got, c.want)
		}
	}
}

// A query-narrowed pattern is more specific than the same path without it, so Best picks it
// wherever it is listed; between equals, the first listed wins.
func TestBestPrefersQuery(t *testing.T) {
	plain := Spec{Host: "api.x.test", Path: "/v1/send"}
	narrow := Spec{Host: "api.x.test", Path: "/v1/send", Query: map[string]string{"mode": "bulk"}}
	q := map[string][]string{"mode": {"bulk"}}
	for _, specs := range [][]Spec{{plain, narrow}, {narrow, plain}} {
		i, _ := Best(specs, "api.x.test", "/v1/send", q)
		if i < 0 || specs[i].Query == nil {
			t.Errorf("Best(%v) = %d, want the query-narrowed pattern", specs, i)
		}
	}
	if i, _ := Best([]Spec{plain, plain}, "api.x.test", "/v1/send", nil); i != 0 {
		t.Errorf("a tie chose %d, want the first listed", i)
	}
}

// QueryMatch carries Check's query matchers into the proxy's patterns: an absent key
// reads as absent, bracket keys read as a form, and a matcher counts toward specificity.
func TestQueryMatch(t *testing.T) {
	re := query.Matcher{Op: "regex", Value: "^v[0-9]+$"}
	s := Spec{Host: "api.test", Path: "/x", QueryMatch: map[string]query.Matcher{
		"dry":  {Op: "absent"},
		"ver":  re,
		"f[a]": {Op: "eq", Value: "1"},
	}}
	if err := s.Compile(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		raw  string
		want bool
	}{
		{"ver=v2&f[a]=1", true},
		{"ver=v2&f[a]=1&dry=1", false},
		{"ver=v2&f[a]=1&dry=", true}, // "" reads as absent, as Check reads it
		{"ver=x&f[a]=1", false},
		{"ver=v2&f[a]=2", false},
		{"ver=v2", false},
	} {
		q, _ := url.ParseQuery(c.raw)
		if _, ok := s.Match("api.test", "/x", q); ok != c.want {
			t.Errorf("%s: %v, want %v", c.raw, ok, c.want)
		}
	}
	if got := s.Specificity(); got != (Spec{Host: "api.test", Path: "/x"}).Specificity()+3 {
		t.Errorf("specificity %d", got)
	}
	keys := map[string]bool{}
	for _, k := range s.QueryKeys() {
		keys[k] = true
	}
	if !keys["dry"] || !keys["ver"] || !keys["f[a]"] || !keys["f"] {
		t.Errorf("query keys %v", keys)
	}
	if err := (Spec{QueryMatch: map[string]query.Matcher{"x": {Op: "regex", Value: "("}}}).Compile(); err == nil {
		t.Error("a bad regex compiled")
	}
	if err := (Spec{Except: []Spec{{QueryMatch: map[string]query.Matcher{"x": {Op: "nope"}}}}}).Compile(); err == nil {
		t.Error("an Except's unknown matcher compiled")
	}
	if QueryPath("a[b][]") != "a.b" || QueryPath("a.b") != `a\.b` {
		t.Errorf("paths %q %q", QueryPath("a[b][]"), QueryPath("a.b"))
	}
}

// Port 0 is no port: it matches nothing, and a pattern naming it is refused.
func TestPortZero(t *testing.T) {
	if HostMatch("api.test:0", "api.test:0") || HostMatch("api.test:0", "api.test") {
		t.Error("port 0 matched")
	}
	for _, h := range []string{"api.test:0", "api.test:65536", "api.test:x"} {
		if (Spec{Host: h}).Compile() == nil {
			t.Errorf("%s compiled", h)
		}
	}
	if (Spec{Host: "api.test:8443"}).Compile() != nil || (Spec{Host: "[::1]"}).Compile() != nil {
		t.Error("a good host refused")
	}
}

// A pattern's explicit default port names its own scheme's default port only: :80 doesn't match
// a portless https request, nor :443 a portless http one. Without a scheme, either.
func TestDefaultPortsByScheme(t *testing.T) {
	for _, c := range []struct {
		pat, host, scheme string
		want              bool
	}{
		{"api.test:443", "api.test", "https", true},
		{"api.test:443", "api.test", "http", false},
		{"api.test:80", "api.test", "http", true},
		{"api.test:80", "api.test", "https", false},
		{"api.test:80", "api.test", "wss", false},
		{"api.test:443", "api.test", "", true},
		{"api.test:80", "api.test", "", true},
		{"api.test", "api.test", "http", true},
		{"api.test:8443", "api.test:8443", "https", true},
	} {
		if got := HostMatchOn(c.pat, c.host, c.scheme); got != c.want {
			t.Errorf("%s on %s %s: %v", c.pat, c.scheme, c.host, got)
		}
	}
	// An Except naming http's port doesn't exempt an https request.
	s := Spec{Host: "api.test", Except: []Spec{{Host: "api.test:80"}}}
	if _, ok := s.MatchOn("https", "api.test", "/x", nil); !ok {
		t.Error("an https request exempted by an Except on :80")
	}
	if _, ok := s.MatchOn("http", "api.test", "/x", nil); ok {
		t.Error("an http request not exempted by an Except on :80")
	}
	if i, _ := BestOn([]Spec{{Host: "api.test:80"}}, "https", "api.test", "/", nil); i != -1 {
		t.Error("BestOn matched :80 for https")
	}
}

// CanonHost is the one host form the proxy, the runner, mcpauth and the probe compare:
// lower case, no trailing dot, no default port of the scheme.
func TestCanonHost(t *testing.T) {
	for _, c := range []struct{ scheme, host, want string }{
		{"https", "Docs.Example.com.:443", "docs.example.com"},
		{"HTTPS", "a.test:443", "a.test"},
		{"http", "a.test:80", "a.test"},
		{"http", "a.test:443", "a.test:443"},
		{"https", "a.test:80", "a.test:80"},
		{"wss", "a.test:443", "a.test"},
		{"https", "a.test:8443", "a.test:8443"},
		{"https", "[::1]:443", "[::1]"},
		{"https", "[::1]:8443", "[::1]:8443"},
		{"", "A.test:443", "a.test:443"},
	} {
		if got := CanonHost(c.scheme, c.host); got != c.want {
			t.Errorf("CanonHost(%q, %q) = %q, want %q", c.scheme, c.host, got, c.want)
		}
	}
}

// PathMatchLoose reads a path as servers routing loosely do: literals in any case (Unicode simple
// folding), trailing whitespace and dots dropped, a known format suffix dropped from the request's
// last segment only; parameters keep their case. MatchLoose matches its Excepts exactly.
func TestPathMatchLoose(t *testing.T) {
	for _, c := range []struct {
		pat, path string
		ok        bool
		id        string
	}{
		{"/v1/orders", "/V1/ORDERS", true, ""},
		{"/v1/orders", "/v1/orders.json", true, ""},
		{"/v1/orders", "/v1/orders.Json", true, ""},
		{"/v1/orders", "/v1/orders ", true, ""},
		{"/v1/orders", "/v1/orders.\t", true, ""},
		{"/v1/orders", "/v1/orders.v2", true, ""},
		{"/v1/orders", "/v1/orders.foo", true, ""},
		{"/v1/orders", "/v1/orders.v-2", false, ""},
		{"/admin/{v}/graphql.json", "/admin/1/graphql", true, ""},
		{"/admin/{v}/graphql.json", "/admin/1/graphql.xml", true, ""},
		{"/admin/{v}/graphql.json", "/admin/1/graphql-x", false, ""},
		{"/v1/items/{id}", "/v1/items/1.foo", true, "1.foo"},
		{"/v1/items/{id}", "/v1/items/1.json", true, "1"},
		{"/v1/models/gpt-4", "/v1/models/gpt-4.1", true, ""},
		{"/v1/orders", "/v1/orders-x", false, ""},
		{"/v1/k", "/v1/K", true, ""}, // the Kelvin sign folds to k
		{"/api/chat.delete", "/api/chat.postMessage", false, ""},
		{"/api/chat.delete", "/api/CHAT.DELETE", true, ""},
		{"/v1/models/gpt-4.1", "/v1/models/gpt-4.2", false, ""},
		{"/v1/orders/{id}", "/V1/Orders/AbC.json", true, "AbC"},
		{"/v1/orders/*", "/v1/orders.json", true, ""},
		{"/v1/files/{id}", "/v1/files/report.md", true, "report.md"},
	} {
		params, ok := PathMatchLoose(c.pat, c.path)
		if ok != c.ok || (ok && c.id != "" && params["id"] != c.id) {
			t.Errorf("PathMatchLoose(%q, %q) = %v %v, want %v %q", c.pat, c.path, params, ok, c.ok, c.id)
		}
		if _, exact := PathMatch(c.pat, c.path); exact && !ok {
			t.Errorf("%q matches %q exactly but not loosely", c.pat, c.path)
		}
	}
	s := Spec{Host: "a.test", Path: "/v1/admin/*", Except: []Spec{{Host: "a.test", Path: "/v1/admin/safe.txt"}}}
	if _, ok := s.MatchLoose("https", "a.test", "/V1/ADMIN/safe.json", nil); !ok {
		t.Error("an Except read loosely exempted /V1/ADMIN/safe.json")
	}
	if _, ok := s.MatchLoose("https", "a.test", "/v1/admin/safe.txt", nil); ok {
		t.Error("the Except's own path isn't exempt")
	}
}

// A "*" anywhere but a trailing "/*" is an error, not a literal.
func TestCheckPath(t *testing.T) {
	for p, bad := range map[string]bool{"/v1/*": false, "": false, "/v1/{id}": false, "/v1/*/x": true, "/v1/a*": true, "*": true} {
		if err := CheckPath(p); (err != nil) != bad {
			t.Errorf("CheckPath(%q) = %v", p, err)
		}
		if err := (Spec{Host: "a.test", Path: p}).Compile(); (err != nil) != bad {
			t.Errorf("Compile(%q) = %v", p, err)
		}
	}
}

// HostsMeet: two host patterns meet when one host can match both, whatever their ports, case or
// trailing dot; an empty pattern meets nothing.
func TestHostsMeet(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"api.anthropic.com", "api.anthropic.com", true},
		{"API.Anthropic.com.", "api.anthropic.com:443", true},
		{"*.anthropic.com", "api.anthropic.com", true},
		{"api.anthropic.com", "*.anthropic.com", true},
		{"*.sentry.io", "*.ingest.sentry.io", true},
		{"*.io", "*.sentry.io", true},
		{"*.anthropic.com", "anthropic.com", false},
		{"api.anthropic.com", "api.anthropic.com.evil.test", false},
		{"*.sentry.io", "*.sentry.io.evil.test", false},
		{"openai.com", "api.openai.com", false},
		{"", "", false},
		{"", "api.anthropic.com", false},
	} {
		if got := HostsMeet(c.a, c.b); got != c.want {
			t.Errorf("HostsMeet(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// A redaction marker in a recorded path is one segment: a request to /v1/items/<a key> still matches /v1/items/{id}.
func TestMarkerIsOneSegment(t *testing.T) {
	for _, p := range []string{"/v1/items/[redacted format/dash-sk-key]", "/v1/items/[redacted obtained/key]"} {
		if params, ok := PathMatchLoose("/v1/items/{id}", p); !ok || params["id"] != p[len("/v1/items/"):] {
			t.Errorf("%s: %v %v", p, params, ok)
		}
	}
	if _, ok := PathMatchLoose("/v1/items/{id}/cancel", "/v1/items/[redacted format/jwt]/cancel"); !ok {
		t.Error("a marker inside a path split it")
	}
}
