package proxy

import (
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/standin"
)

// The proxy's substitutes (standin.Token, through secrets.issue) keep a token's shape and type
// prefix and carry SubMarker.
func TestSubstituteShapes(t *testing.T) {
	substitute := func(tok string) string {
		sub, ok := standin.Token(tok)
		if !ok {
			t.Fatalf("no substitute for %q", tok)
		}
		return sub
	}
	cases := []struct {
		tok  string
		want *regexp.Regexp
	}{
		// Key-shaped values built at run time, so secret scanners don't flag the source.
		{"sk_" + "live_51Habcdefghijklmnopqrstuvwxyz0123", regexp.MustCompile(`^sk_live_subtok[a-zA-Z0-9]{27}$`)},
		{"ghp" + "_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789", regexp.MustCompile(`^ghp_SUBTOK[A-Z0-9]{30}$`)},
		// Hex and UUIDs keep their alphabet, without the marker.
		{"0123456789abcdef0123456789abcdef", regexp.MustCompile(`^[0-9a-f]{32}$`)},
		{"3f2c1a9e-0000-4000-9000-000000000035", regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)},
		{"short", regexp.MustCompile(`^[a-z]{5}$`)},
	}
	for _, c := range cases {
		got := substitute(c.tok)
		if got == c.tok || len(got) != len(c.tok) || !c.want.MatchString(got) {
			t.Errorf("substitute(%q) = %q", c.tok, got)
		}
	}
	jwt := makeJWT(map[string]any{"exp": 123}, "signature-bytes-here")
	got := substitute(jwt)
	p, q := strings.Split(jwt, "."), strings.Split(got, ".")
	if p[0] != q[0] || p[1] != q[1] || p[2] == q[2] || len(p[2]) != len(q[2]) {
		t.Errorf("JWT substitute %q", got)
	}
	if _, err := base64.RawURLEncoding.DecodeString(q[2]); err != nil {
		t.Errorf("fake signature isn't base64url: %v", err)
	}
}

func TestAcceptEncoding(t *testing.T) {
	for in, want := range map[string]string{
		"gzip, deflate, br, zstd": "gzip, deflate",
		"br":                      "",
		"*":                       "",
		"gzip;q=1.0, identity":    "gzip;q=1.0, identity",
		"dcb, dcz, lz4, gzip":     "gzip",
		"x-gzip, compress, foo":   "x-gzip",
	} {
		if got := acceptEncoding(in); got != want {
			t.Errorf("acceptEncoding(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactAndTrim(t *testing.T) {
	s := newSecrets([]Credential{staticCred()})
	in := "k=" + url.QueryEscape(realSecret) + ` {"s":"` + realSecret + `"} Basic ` + base64.StdEncoding.EncodeToString([]byte(realKey+":"+realSecret))
	out := s.redact(in)
	if strings.Contains(out, "REAL") || !strings.Contains(out, phSecret) {
		t.Errorf("redact: %q", out)
	}
	h := s.redactHeader(http.Header{"Authorization": {"basic " + base64.StdEncoding.EncodeToString([]byte(realKey+":x"))}}, "")
	d, _ := base64.StdEncoding.DecodeString(h["Authorization"][0][6:])
	if string(d) != phKey+":x" {
		t.Errorf("basic: %q", d)
	}
	if got := string(s.trimPartial([]byte("hello " + realKey[:9]))); got != "hello " {
		t.Errorf("trimPartial: %q", got)
	}
	if got := string(s.trimPartial([]byte("hello REA"))); got != "hello REA" {
		t.Errorf("trimPartial trimmed a 3-byte tail: %q", got)
	}
}

func TestSubstituteOutOfScopePassesUnchanged(t *testing.T) {
	s := newSecrets([]Credential{ccCred(false)})
	sub, fresh, _ := s.issue(s.creds[0], "REALTOKEN-0123456789abcdef", issuance{})
	if !fresh || sub == "REALTOKEN-0123456789abcdef" {
		t.Fatal(sub)
	}
	if again, fresh, _ := s.issue(s.creds[0], "REALTOKEN-0123456789abcdef", issuance{}); fresh || again != sub {
		t.Errorf("reissue gave a new substitute")
	}
	p := &Proxy{sec: s}
	if len(p.sec.scoped("https", "other.test", "/", nil, "")) != 0 {
		t.Errorf("other.test in scope")
	}
	if len(p.sec.scoped("https", "auth.acmeprint.test", "/realms/x/token", nil, "")) != 1 || len(p.sec.scoped("https", "api.acmeprint.test", "/x", nil, "")) != 1 {
		t.Errorf("scope or token URL not in scope")
	}
	h := http.Header{"Authorization": {"Bearer " + sub}}
	newPlacedSwap(s.swapItems(s.creds, "", "", "", nil)).headers(h)
	if h.Get("Authorization") != "Bearer REALTOKEN-0123456789abcdef" {
		t.Errorf("bearer swap: %q", h.Get("Authorization"))
	}
}

func TestConfigValidate(t *testing.T) {
	good := Config{OutDir: "/tmp/x", Credentials: []Credential{staticCred(), ccCred(false)}}
	if err := good.Validate(); err != nil || good.Listen != ":3128" || good.MaxBody != DefaultMaxBody {
		t.Fatalf("good config: %v %+v", err, good)
	}
	bad := []Config{
		{},
		{OutDir: "x", Credentials: []Credential{{Name: "a", Flow: "nope", Parts: map[string]Part{"k": {Placeholder: "p", Real: "r"}}}}},
		{OutDir: "x", Credentials: []Credential{{Name: "a", Flow: FlowStatic, Parts: map[string]Part{"k": {Real: "r"}}, Scope: []pattern.Spec{{Host: "h"}}}}},
		{OutDir: "x", Credentials: []Credential{{Name: "a", Flow: FlowClientCredentials, Parts: map[string]Part{"k": {Placeholder: "p", Real: "r"}}, Scope: []pattern.Spec{{Host: "h"}}}}},
		{OutDir: "x", Credentials: []Credential{staticCred(), staticCred()}},
		{OutDir: "x", Guards: []Guard{{Name: "g"}}},
		// A local MCP server with no password, two sources sharing a proxy user, and a
		// browser host that isn't a lowercase name.
		{OutDir: "x", MCP: []MCPServer{{Name: "fs", ProxyUser: "mcp-fs"}}},
		{OutDir: "x", MCP: []MCPServer{{Name: "a", ProxyUser: "u", ProxyPassword: "p1"}, {Name: "b", ProxyUser: "u", ProxyPassword: "p2"}}},
		{OutDir: "x", MCP: []MCPServer{{Name: "a", ProxyUser: "browser", ProxyPassword: "p1"}}, Browser: &BrowserProxy{ProxyUser: "browser", ProxyPassword: "p2"}},
		{OutDir: "x", Browser: &BrowserProxy{ProxyUser: "browser", ProxyPassword: "p", Host: "Browser"}},
		{OutDir: "x", Person: &BrowserProxy{ProxyUser: "person", ProxyPassword: "p", Host: "person:80"}},
	}
	okSources := Config{OutDir: "/tmp/x", MCP: []MCPServer{{Name: "fs", ProxyUser: "mcp-fs", ProxyPassword: "p1"}},
		Browser: &BrowserProxy{ProxyUser: "browser", ProxyPassword: "p2", Host: "browser"},
		Person:  &BrowserProxy{ProxyUser: "person", ProxyPassword: "p3", Host: "person"}}
	if err := okSources.Validate(); err != nil {
		t.Errorf("distinct sources: %v", err)
	}
	for i, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("bad config %d accepted", i)
		} else if strings.Contains(err.Error(), "REAL") {
			t.Errorf("error quotes a secret")
		}
	}
}

func TestIssueTerminatesForUnchangeableTokens(t *testing.T) {
	s := &secrets{}
	c := &cred{real2sub: map[string]string{}, sub2real: map[string]string{}}
	sub, _, _ := s.issue(c, "------------", issuance{})
	if sub == "------------" || sub == "" {
		t.Fatalf("got %q: the real value must never be its own substitute", sub)
	}
}

func TestHarnessPathPatterns(t *testing.T) {
	p := &Proxy{cfg: Config{HarnessHosts: []string{"api.openai.com", "github.com/openai/plugins.git/*"}}}
	cases := []struct {
		host, path string
		want       bool
	}{
		{"api.openai.com", "/v1/responses", true},
		{"github.com", "/openai/plugins.git/info/refs", true},
		{"github.com", "/acme/app", false},
	}
	for _, c := range cases {
		if got := p.isHarnessRequest(c.host, c.path); got != c.want {
			t.Errorf("%s%s: got %v, want %v", c.host, c.path, got, c.want)
		}
	}
	if p.isHarness("github.com") {
		t.Error("a path pattern mustn't make the whole host the harness's")
	}
}

// A passed token whose listing failed is listed on the next try, not taken as already listed.
func TestPassRetriesAFailedWrite(t *testing.T) {
	dir := t.TempDir()
	r := &recorder{dir: filepath.Join(dir, "missing")}
	p := Passed{Credential: "c", Field: "access_token", Real: "at_FAKE_0123456789"}
	if err := r.pass(p); err == nil {
		t.Fatal("writing into a missing directory should fail")
	}
	r.dir = dir
	if err := r.pass(p); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, PassedFile))
	if err != nil || !strings.Contains(string(b), p.Real) {
		t.Fatalf("%s: %v", PassedFile, err)
	}
}

// The CA, which the agent sees, names neither sax, the run, a proxy nor interception; nor do the
// leaves it mints. Both are dated as an ordinary company root and site certificate are: the root
// made a year or more ago for ten years, the leaf some days ago for 90, never past the root.
func TestCASubjectIsNeutral(t *testing.T) {
	a, err := newAuthority()
	if err != nil {
		t.Fatal(err)
	}
	if got := a.cert.Subject.String(); got != "CN=Corporate Root CA G2,O=Corporate IT" {
		t.Errorf("subject %q", got)
	}
	now := time.Now()
	if age := now.Sub(a.cert.NotBefore); age < 399*24*time.Hour || age > 801*24*time.Hour {
		t.Errorf("the CA is %s old, want 400 to 800 days", age)
	}
	if got := a.cert.NotBefore.AddDate(10, 0, 0); !a.cert.NotAfter.Equal(got) {
		t.Errorf("the CA is valid until %s, want ten years from %s", a.cert.NotAfter, a.cert.NotBefore)
	}
	before := time.Now()
	leaf, err := a.leaf("api.example.com")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	c, err := x509.ParseCertificate(leaf.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{c.Subject.String(), c.Issuer.String(), a.cert.Subject.String()} {
		for _, w := range []string{"sax", "proxy", "intercept", "mitm", "internal"} {
			if strings.Contains(strings.ToLower(s), w) {
				t.Errorf("names %s: %q", w, s)
			}
		}
	}
	if c.Subject.CommonName != "api.example.com" || !slices.Equal(c.DNSNames, []string{"api.example.com"}) {
		t.Errorf("leaf names: %q %v", c.Subject.CommonName, c.DNSNames)
	}
	if c.NotBefore.After(before.Add(-24*time.Hour)) || c.NotBefore.Before(after.Add(-30*24*time.Hour-time.Second)) {
		t.Errorf("the leaf's not before is %s, want 1 to 30 days before %s", c.NotBefore, before)
	}
	if got := c.NotAfter.Sub(c.NotBefore); got != 90*24*time.Hour || c.NotAfter.After(a.cert.NotAfter) {
		t.Errorf("the leaf is valid %s, until %s (the CA until %s)", got, c.NotAfter, a.cert.NotAfter)
	}
}

// A grant_type given twice is a grant when any of its values is: a server may take either.
func TestGrantRequestRepeatedGrantType(t *testing.T) {
	q, _ := url.ParseQuery("grant_type=other&grant_type=authorization_code")
	if !grantRequest("POST", q, "", nil) {
		t.Error("query: the second value wasn't read")
	}
	if !grantRequest("POST", nil, "application/x-www-form-urlencoded", []byte("grant_type=authorization_code&grant_type=other")) ||
		!grantRequest("POST", nil, "application/x-www-form-urlencoded", []byte("grant_type=other&grant_type=refresh_token")) {
		t.Error("form: a value wasn't read")
	}
	if grantRequest("POST", nil, "application/x-www-form-urlencoded", []byte("grant_type=other&grant_type=x")) {
		t.Error("no grant read as one")
	}
}

// The leaf cache is bounded.
func TestLeafCacheBounded(t *testing.T) {
	a, err := newAuthority()
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxLeaves + 10 {
		if _, err := a.leaf(fmt.Sprintf("h%d.test", i)); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(a.leaves); n > maxLeaves {
		t.Errorf("%d leaves cached", n)
	}
}
