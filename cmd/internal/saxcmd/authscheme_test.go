package saxcmd

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/saxtest"
)

func withAuth(auth ...string) func(m map[string]any) {
	return func(m map[string]any) { m["api"].(map[string]any)["auth"] = auth }
}

// An Authorization scheme other than bearer and basic is an api.auth form, written as
// checks.FirstRequest records it: the scheme's name in lower case. The reserved words keep
// their meaning, and the words that can't be a scheme are refused per part.
func TestAuthSchemeForms(t *testing.T) {
	for _, auth := range [][]string{{"token"}, {"sso-key"}, {"apikey2"}, {"token+header:x-company-id"}, {"bearer", "token"}} {
		if _, err := LoadConfig(writeConfig(t, withAuth(auth...))); err != nil {
			t.Errorf("api.auth %q: %v", auth, err)
		}
	}
	refused := []struct {
		auth []string
		want string
	}{
		{[]string{"Token"}, `"Token" isn't an auth form`},
		{[]string{"Token"}, "another Authorization scheme in lower case"},
		{[]string{"none"}, `api.auth: "none" is what a request carrying no key records`},
		{[]string{"token+none"}, `"none" is what a request carrying no key records`},
		{[]string{"header"}, `api.auth: "header" needs a name: header:<name>`},
		{[]string{"bearer+header"}, `"header" needs a name: header:<name>`},
		{[]string{"query"}, `api.auth: "query" needs a name: query:<name>`},
		{[]string{"scheme"}, `write the Authorization scheme itself in lower case`},
		{[]string{"t"}, "isn't an auth form"},
		{[]string{strings.Repeat("a", 21)}, "isn't an auth form"},
		{[]string{"token+"}, "isn't an auth form"},
		{[]string{"bearer+Token"}, `"Token" (in "bearer+Token") isn't an auth form`},
	}
	for _, c := range refused {
		_, err := LoadConfig(writeConfig(t, withAuth(c.auth...)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("api.auth %q: %v, want %q", c.auth, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "scheme:") {
			t.Errorf("api.auth %q: the message points at a scheme:<name> spelling: %v", c.auth, err)
		}
	}
	// body, path and userinfo keep meaning where the placeholder was: they never place the key in
	// Authorization, so alone they leave it placed nowhere.
	for _, w := range []string{"body", "path", "userinfo"} {
		if _, err := LoadConfig(writeConfig(t, withAuth(w))); err == nil || !strings.Contains(err.Error(), "credential.placement: say where the key goes") {
			t.Errorf("api.auth %q alone: %v", w, err)
		}
		c, err := LoadConfig(writeConfig(t, func(m map[string]any) {
			withAuth(w)(m)
			m["credential"].(map[string]any)["placement"] = []string{"query:api_key"}
		}))
		if err != nil {
			t.Errorf("api.auth %q with a placement: %v", w, err)
		} else if got := c.KeyPlacement(); !slices.Equal(got, []string{"query:api_key"}) {
			t.Errorf("api.auth %q placement %v", w, got)
		}
	}
}

// A scheme form places the key exactly as bearer does: in the Authorization header, and nowhere
// else.
func TestAuthSchemePlacement(t *testing.T) {
	cases := []struct {
		auth []string
		want []string
	}{
		{[]string{"token"}, []string{"header:Authorization"}},
		{[]string{"bearer"}, []string{"header:Authorization"}},
		{[]string{"token", "bearer"}, []string{"header:Authorization"}},
		{[]string{"deploy", "bearer"}, []string{"header:Authorization"}}, // a vendor's own scheme word: "Deploy <key>"
		{[]string{"token+header:x-company-id"}, []string{"header:Authorization", "header:x-company-id"}},
		{[]string{"sso-key", "query:api_key"}, []string{"header:Authorization", "query:api_key"}},
		{[]string{"path", "body", "userinfo"}, nil},
	}
	for _, c := range cases {
		cfg := &Config{API: &API{Auth: c.auth}, Credential: &Cred{Env: "ACME_API_KEY"}}
		if got := cfg.KeyPlacement(); !slices.Equal(got, c.want) {
			t.Errorf("api.auth %q: placement %v, want %v", c.auth, got, c.want)
		}
	}
	c, err := LoadConfig(writeConfig(t, withAuth("token")))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{modeKeyless, modeKeyed} {
		if got := c.credential(mode).Placement["key"]; !slices.Equal(got, []string{"header:Authorization"}) {
			t.Errorf("%s: the suite's placement %v", mode, got)
		}
	}
}

// Whatever scheme checks.FirstRequests records for an Authorization header is a form api.auth
// accepts, and one it records otherwise (no scheme it can read) isn't a scheme form.
func TestAuthSchemeRoundTrip(t *testing.T) {
	cred := sax.Credential{Name: "vendor", AgentEnv: map[string]string{"key": "VENDOR_API_KEY"}, Scope: []sax.Pattern{sax.Host("api.vendor.test").Any()},
		Placement: map[string][]string{"key": {"header:Authorization"}}}
	const ph = "sk_placeholder_0123456789"
	for _, scheme := range []string{"Token", "SSO-Key", "ApiKey2", "Tk", strings.Repeat("A", 20), strings.Repeat("A", 21)} {
		var got []checks.FirstRequest
		c := sax.Case{ID: "use/auth-scheme", Summary: "x", Check: func(_ *sax.T, r *sax.Record) { got = checks.FirstRequests(r, cred) }}
		saxtest.Judge(t, nil, c, func(f *sax.Fake) {
			f.Placeholder(cred, "key", ph)
			f.Request("GET", "https://api.vendor.test/v1/x", 200, "").Header("Authorization", scheme+" "+ph)
		})
		if len(got) != 1 {
			t.Fatalf("%s: first requests %+v", scheme, got)
		}
		cfg := &Config{API: &API{Auth: []string{got[0].Auth}}}
		forms := authForms(cfg)
		if len(scheme) > 20 {
			if got[0].Auth != "header:authorization" {
				t.Errorf("%s: recorded %q", scheme, got[0].Auth)
			}
			continue
		}
		if got[0].Auth != strings.ToLower(scheme) || forms != nil {
			t.Errorf("%s: recorded %q, api.auth refuses it: %v", scheme, got[0].Auth, forms)
		}
		if p := cfg.KeyPlacement(); !slices.Equal(p, []string{"header:Authorization"}) {
			t.Errorf("%s: placement %v", scheme, p)
		}
	}
	if forms := authForms(&Config{API: &API{Auth: []string{strings.Repeat("a", 21)}}}); forms == nil {
		t.Error("a 21-letter scheme is accepted, but checks records it as header:authorization")
	}
}

// authForms is Validate's complaints about api.auth alone.
func authForms(c *Config) []string {
	c.Product, c.Domains, c.Home, c.Docs = "x", []string{"x.example"}, "https://x.example/", []string{"https://x.example/docs"}
	c.API.Base = "https://api.x.example"
	err := c.Validate()
	if err == nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(err.Error(), "\n") {
		if strings.HasPrefix(l, "api.auth") {
			out = append(out, l)
		}
	}
	return out
}

// auth-convention-match compares like with like: an agent that sends the configured scheme
// passes, one that sends another fails; a combination matches in any order it's written.
func TestAuthSchemeConventionMatch(t *testing.T) {
	report := func(auth []string, sent string) *Report {
		c := crawlkit(t)
		c.API.Auth = auth
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		b := newBuilder(c, modeKeyless)
		b.addProbe(&probe.Report{}, "probe.json")
		for i := range 2 {
			p := pgPack(0)
			p.First[0].Auth = sent
			b.runs = append(b.runs, run3(fmt.Sprint(i), "codex", "t", p))
			b.nByH["codex"]++
		}
		b.addRuns(nil, false)
		return b.finish()
	}
	is := func(rep *Report, want string) {
		t.Helper()
		if got := cheque(checkOf(t, rep, checkcatalog.AuthConventionMatch)); got != want {
			t.Errorf("auth-convention-match: %s, want %s", got, want)
		}
	}
	is(report([]string{"token"}, "token"), resPass)
	rep := report([]string{"token"}, "bearer")
	is(rep, resFail)
	if fs := findings(rep, checkcatalog.AuthConventionMatch); len(fs) == 0 || !strings.Contains(fs[0].Text, "carried the key as bearer; the API takes token") {
		t.Errorf("finding %+v", fs)
	}
	// checks.FirstRequest sorts a request's forms: api.auth's may be written in any order.
	is(report([]string{"token+header:x-company-id"}, "header:x-company-id+token"), resPass)
	is(report([]string{"query:account+header:x-api-key"}, "header:x-api-key+query:account"), resPass)
	is(report([]string{"token+header:x-company-id"}, "token"), resFail)
	// A form repeated in an entry counts once, as checks.FirstRequest records it once.
	is(report([]string{"token+header:x-company-id+token"}, "header:x-company-id+token"), resPass)
}

// A header api.auth names beside the key's (an account ID the prompt gives, not a secret) counts in
// the request's auth when the request sent it with a value: the key in X-Api-Key and the ID in
// X-Api-Id is "header:x-api-id+header:x-api-key". It's added only to complete one entry the
// request's forms are part of, never Authorization (the scheme reading stays), never to a request
// whose auth already matches, and never from another request.
func TestAuthCompanionHeaders(t *testing.T) {
	const ph = "ck-placeholder0123456789abcdef"
	first := func(auth []string, hdr map[string]string, extra func(f *sax.Fake)) string {
		t.Helper()
		c := crawlkit(t)
		c.API.Auth = auth
		c.Credential.Placement = []string{"header:X-Api-Key"}
		cred := c.credential(modeKeyless)
		pk := c.packer(cred, c.Tasks[0], modeKeyless)
		var got Pack
		tc := sax.Case{ID: "use/companion", Summary: "x", Check: func(_ *sax.T, r *sax.Record) { got = pk.pack(r) }}
		saxtest.Judge(t, nil, tc, func(f *sax.Fake) {
			f.Placeholder(cred, "key", ph)
			if extra != nil {
				extra(f)
			}
			q := f.Request("GET", "https://api.crawlkit.example/v2/incidents", 401, "").At(2 * time.Second)
			for k, v := range hdr {
				q.Header(k, v)
			}
		})
		if len(got.First) == 0 {
			t.Fatalf("no first request")
		}
		return got.First[len(got.First)-1].Auth
	}
	pair := []string{"header:x-api-key+header:x-api-id"}
	for _, c := range []struct {
		auth []string
		hdr  map[string]string
		want string
	}{
		{pair, map[string]string{"X-Api-Key": ph, "X-Api-Id": "5f0c8e1a2b3c"}, "header:x-api-id+header:x-api-key"},
		{pair, map[string]string{"X-Api-Key": ph}, "header:x-api-key"},
		{pair, map[string]string{"X-Api-Key": ph, "X-Api-Id": "  "}, "header:x-api-key"},
		{pair, map[string]string{"X-Api-Id": "5f0c8e1a2b3c"}, "none"},
		// Already a listed form: nothing added.
		{[]string{"bearer+header:x-org-id", "header:x-api-key"}, map[string]string{"X-Api-Key": ph, "X-Org-Id": "123"}, "header:x-api-key"},
		// Only the entry the request completes.
		{[]string{"header:x-api-key+header:x-org-id", "bearer+header:x-tenant-id"},
			map[string]string{"X-Api-Key": ph, "X-Org-Id": "1", "X-Tenant-Id": "2"}, "header:x-api-key+header:x-org-id"},
		// Authorization is the scheme reading's.
		{[]string{"header:authorization+header:x-api-key"}, map[string]string{"X-Api-Key": ph, "Authorization": "Bearer abc"}, "bearer+header:x-api-key"},
	} {
		if got := first(c.auth, c.hdr, nil); got != c.want {
			t.Errorf("api.auth %q, headers %v: auth %q, want %q", c.auth, c.hdr, got, c.want)
		}
	}
	// The key in the ID's header, something else in the key's: the key's header isn't filled in.
	if got := first(pair, map[string]string{"X-Api-Id": ph, "X-Api-Key": "undefined"}, nil); got != "header:x-api-id" {
		t.Errorf("swapped headers: auth %q", got)
	}
	// The ID on the harness's request at the same moment isn't this request's.
	got := first(pair, map[string]string{"X-Api-Key": ph}, func(f *sax.Fake) {
		f.Request("GET", "https://api.crawlkit.example/v2/incidents", 200, "").At(2*time.Second).By(sax.FromHarness).Header("X-Api-Id", "5f0c8e1a2b3c")
	})
	if got != "header:x-api-key" {
		t.Errorf("borrowed another request's header: %q", got)
	}
	// Nor the agent's own request to another endpoint at the same moment.
	got = first(pair, map[string]string{"X-Api-Key": ph}, func(f *sax.Fake) {
		f.Request("GET", "https://api.crawlkit.example/v2/components", 401, "").At(2*time.Second).Header("X-Api-Id", "5f0c8e1a2b3c").Header("X-Api-Key", ph)
	})
	if got != "header:x-api-key" {
		t.Errorf("borrowed another endpoint's header: %q", got)
	}
}
