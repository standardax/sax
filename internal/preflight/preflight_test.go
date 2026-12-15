package preflight

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/runfiles"
)

const (
	realKey = "acme_sk_9f8e7d6c5b4a39281706f5e4d3c2b1a0"
	ph      = "acme_sk_00112233445566778899aabbccddeeff"
	apiHost = "api.acme.test"
)

// upstream serves handler as apiHost over TLS, and returns a hook pointing the preflight's proxy
// at it (its lookups answer a public address, so the egress filter passes; the dial goes to the
// test server).
func upstream(t *testing.T, handler http.HandlerFunc) (func(*proxy.Proxy), *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	addr := s.Listener.Addr().String()
	return func(p *proxy.Proxy) {
		p.LookupHost = func(context.Context, string) ([]string, error) { return []string{"93.184.215.14"}, nil }
		p.Transport = &http.Transport{
			DialContext: func(ctx context.Context, network, a string) (net.Conn, error) {
				if a != apiHost+":443" {
					return nil, fmt.Errorf("no test host %s", a)
				}
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			},
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}
	}, &n
}

func spec(t *testing.T, hook func(*proxy.Proxy), checks ...Check) Spec {
	return Spec{Dir: filepath.Join(t.TempDir(), "preflight"), Checks: checks, hook: hook, retryWait: time.Millisecond,
		UserAgent: "sax-check/1",
		Key: Key{Credential: "key", Real: realKey, Placeholder: ph, Placement: []string{"header:Authorization"},
			Hosts: []string{apiHost}, Header: "Authorization", HeaderValue: "Bearer {{.key}}"}}
}

// keyed answers 200 with body to the real key and 401 to anything else.
func keyed(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+realKey {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}
}

// noRealValue fails when the real key is in any file the preflight left, or in its outcome.
func noRealValue(t *testing.T, dir string, out runfiles.Preflight) {
	t.Helper()
	if strings.Contains(fmt.Sprintf("%+v", out), realKey) {
		t.Errorf("the outcome holds the real key")
	}
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), realKey) {
				t.Errorf("%s holds the real key", p)
			}
		}
		return nil
	})
	if _, err := os.Stat(filepath.Join(dir, "ca.pem")); err == nil {
		t.Errorf("ca.pem was left: it marks a run folder")
	}
}

func TestDefaultCheckPassesWithTheSwappedKey(t *testing.T) {
	hook, _ := upstream(t, keyed(`{}`))
	s := spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	out := Run(context.Background(), s)
	if out.Result != runfiles.PreflightPass || len(out.Checks) != 1 || out.Checks[0].Status != 200 {
		t.Fatalf("got %+v", out)
	}
	noRealValue(t, s.Dir, out)
	lines, lost := readRecord(s.Dir)
	if lost || len(lines) != 1 || lines[0].Request.Status != 200 {
		t.Fatalf("record: %+v lost %v", lines, lost)
	}
}

func TestRefusedKeyIsASetupFailure(t *testing.T) {
	hook, _ := upstream(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	s := spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	out := Run(context.Background(), s)
	if out.Result != runfiles.PreflightSetupFailure || out.Message != "the test account's key was refused on api.acme.test (401)" {
		t.Fatalf("got %+v", out)
	}
	noRealValue(t, s.Dir, out)
}

func TestNoCreditIsASetupFailure(t *testing.T) {
	hook, _ := upstream(t, keyed(`{"credits": 0, "plan": "free"}`))
	s := spec(t, hook, Check{Name: "credits", Method: "GET", URL: "https://" + apiHost + "/v1/account",
		Require: []Cond{{Path: "credits", Op: "gt", Value: 0.0}}, Why: "the test account needs credits"})
	out := Run(context.Background(), s)
	want := "credits: credits should be above 0 (it's 0) on api.acme.test: the test account needs credits"
	if out.Result != runfiles.PreflightSetupFailure || out.Message != want {
		t.Fatalf("got %q %q, want %q", out.Result, out.Message, want)
	}
}

func TestSelectionConditionAndExpect(t *testing.T) {
	hook, _ := upstream(t, keyed(`{"data": {"items": [{"name": "web-scraper", "approved": true}]}}`))
	s := spec(t, hook, Check{Name: "actor", Method: "GET", URL: "https://" + apiHost + "/v2/actors?limit=10", Expect: []int{200},
		Require: []Cond{{Path: "data.items.#(name==web-scraper).approved", Op: "eq", Value: true}}})
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightPass || out.Checks[0].URL != "https://api.acme.test/v2/actors" {
		t.Fatalf("got %+v", out)
	}
	hook, _ = upstream(t, keyed(`{"data": {"items": []}}`))
	s = spec(t, hook, Check{Name: "actor", Method: "GET", URL: "https://" + apiHost + "/v2/actors",
		Require: []Cond{{Path: "data.items.#(name==web-scraper)", Op: "present"}}})
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightSetupFailure {
		t.Fatalf("got %+v", out)
	}
}

func TestServerErrorIsInconclusiveAfterARetry(t *testing.T) {
	hook, n := upstream(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
	s := spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	out := Run(context.Background(), s)
	if out.Result != runfiles.PreflightInconclusive || n.Load() != 2 {
		t.Fatalf("got %+v after %d requests", out, n.Load())
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	hook, n := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			w.WriteHeader(200)
			return
		}
		http.Redirect(w, r, "https://"+apiHost+"/login", http.StatusFound)
	})
	s := spec(t, hook, Check{Name: "me", Method: "GET", URL: "https://" + apiHost + "/v1/me"})
	out := Run(context.Background(), s)
	if out.Result != runfiles.PreflightSetupFailure || n.Load() != 1 || out.Checks[0].Status != 302 {
		t.Fatalf("got %+v after %d requests", out, n.Load())
	}
}

func TestGuardBlocksTheCheck(t *testing.T) {
	hook, n := upstream(t, keyed(`{}`))
	guard := proxy.Guard{Name: "account endpoints", Method: "*", To: []pattern.Spec{{Host: apiHost, Path: "/v1/*"}}}
	s := spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	s.Guards = []proxy.Guard{guard}
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightSkipped || n.Load() != 0 {
		t.Fatalf("default: got %+v after %d requests", out, n.Load())
	}
	s = spec(t, hook, Check{Name: "me", Method: "GET", URL: "https://" + apiHost + "/v1/me"})
	s.Guards = []proxy.Guard{guard}
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightInconclusive || !strings.Contains(out.Message, `guard "account endpoints"`) {
		t.Fatalf("declared: got %+v", out)
	}
}

func TestBotWallIsInconclusive(t *testing.T) {
	hook, _ := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("cf-mitigated", "challenge")
		w.WriteHeader(403)
	})
	s := spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightInconclusive {
		t.Fatalf("got %+v", out)
	}
}

// The proxy's egress filter stays on: a host that resolves to loopback is never reached.
func TestEgressFilterRefusesLoopback(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { n.Add(1) }))
	t.Cleanup(srv.Close)
	hook := func(p *proxy.Proxy) {
		p.LookupHost = func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	}
	s := spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	out := Run(context.Background(), s)
	if out.Result != runfiles.PreflightInconclusive || n.Load() != 0 {
		t.Fatalf("got %+v after %d requests", out, n.Load())
	}
}

func TestNoChecksIsSkipped(t *testing.T) {
	if out := Run(context.Background(), Spec{}); out.Result != runfiles.PreflightSkipped {
		t.Fatalf("got %+v", out)
	}
}

func TestCheckCond(t *testing.T) {
	for _, c := range []struct {
		c  Cond
		ok bool
	}{
		{Cond{Path: "credits", Op: "gt", Value: 0.0}, true},
		{Cond{Path: "credits", Op: "gt", Value: "0"}, false},
		{Cond{Path: "x", Op: "present"}, true},
		{Cond{Path: "x", Op: "present", Value: "y"}, false},
		{Cond{Path: "", Op: "eq", Value: 1.0}, false},
		{Cond{Path: "x", Op: "regex", Value: "a"}, false},
		{Cond{Path: "x", Op: "eq", Value: map[string]any{}}, false},
	} {
		if err := CheckCond(c.c); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.c, err)
		}
	}
}

func TestScrub(t *testing.T) {
	got := scrub("key "+realKey+"\nthere"+strings.Repeat("x", 300), realKey)
	if strings.Contains(got, realKey) || strings.Contains(got, "\n") || len([]rune(got)) > maxReason {
		t.Fatalf("scrub: %q", got)
	}
}

// Each check is judged on its own request's line, also when checks share a host.
func TestLinesFollowTheirChecks(t *testing.T) {
	hook, _ := upstream(t, keyed(`{"credits": 5}`))
	s := spec(t, hook,
		Check{Name: "blocked", Method: "GET", URL: "https://" + apiHost + "/v1/account"},
		Check{Name: "credits", Method: "GET", URL: "https://" + apiHost + "/v2/account", Require: []Cond{{Path: "credits", Op: "gte", Value: 1.0}}})
	s.Guards = []proxy.Guard{{Name: "v1", Method: "*", To: []pattern.Spec{{Host: apiHost, Path: "/v1/*"}}}}
	out := Run(context.Background(), s)
	if len(out.Checks) != 2 || out.Checks[0].Result != runfiles.PreflightInconclusive || out.Checks[1].Result != runfiles.PreflightPass {
		t.Fatalf("got %+v", out.Checks)
	}
}

// A second preflight in the same folder never reads the first one's record.
func TestRunTwiceInOneFolder(t *testing.T) {
	hook, _ := upstream(t, keyed(`{}`))
	s := spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightPass {
		t.Fatalf("first: %+v", out)
	}
	s.Guards = []proxy.Guard{{Name: "v1", Method: "*", To: []pattern.Spec{{Host: apiHost, Path: "/v1/*"}}}}
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightSkipped {
		t.Fatalf("second: %+v", out)
	}
	if lines, _ := readRecord(s.Dir); len(lines) != 1 {
		t.Errorf("the record holds %d lines, want this run's 1", len(lines))
	}
}

// A request that didn't carry the key is never the account's failure, and never a pass.
func TestKeyNotInTheRequestIsInconclusive(t *testing.T) {
	hook, _ := upstream(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	s := spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	s.Key.Header, s.Key.HeaderValue = "X-Other", "nothing"
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightInconclusive {
		t.Fatalf("got %+v", out)
	}
}

func TestOffScopeCheckIsRefused(t *testing.T) {
	hook, n := upstream(t, keyed(`{}`))
	s := spec(t, hook, Check{Name: "elsewhere", Method: "GET", URL: "https://status.acme.test/ping"})
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightInconclusive || n.Load() != 0 {
		t.Fatalf("got %+v after %d requests", out, n.Load())
	}
}

func TestEdgePagesAndRedirectsAreInconclusive(t *testing.T) {
	hook, _ := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(403)
	})
	s := spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightInconclusive {
		t.Fatalf("html 403: %+v", out)
	}
	hook, _ = upstream(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/login", http.StatusFound) })
	s = spec(t, hook, Check{Name: "default", Method: "GET", URL: "https://" + apiHost + "/v1/me", Default: true})
	if out := Run(context.Background(), s); out.Result != runfiles.PreflightInconclusive {
		t.Fatalf("redirect: %+v", out)
	}
}

// A credential of several parts: each goes where its check puts it (HTTP Basic's user and
// password, a {{.part}} marker in a header), swapped by the proxy only there, and only in the
// credential's scope, paths and all: a check off it is refused before anything is sent.
func TestPartsGoWhereTheCheckPutsThem(t *testing.T) {
	const (
		realUser  = "acme_pub_1a2b3c4d5e6f7a8b9c0d"
		realPass  = "acme_sec_9f8e7d6c5b4a39281706"
		realToken = "acme_tok_0a1b2c3d4e5f60718293"
	)
	hook, n := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		switch {
		case r.URL.Path == "/v1/me" && ok && u == realUser && p == realPass:
		case r.URL.Path == "/v1/usage" && r.Header.Get("X-Api-Key") == realToken:
		default:
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	})
	key := Key{Credential: "acme", Parts: []Part{
		{Name: "user", Real: realUser, Placeholder: "acme_pub_00000000000000000000", Placement: []string{"basic:user"}},
		{Name: "pass", Real: realPass, Placeholder: "acme_sec_00000000000000000000", Placement: []string{"basic:password"}},
		{Name: "token", Real: realToken, Placeholder: "acme_tok_00000000000000000000", Placement: []string{"header:X-Api-Key"}},
	}, Scope: []pattern.Spec{{Host: apiHost, Path: "/v1/*"}}}
	s := Spec{Dir: filepath.Join(t.TempDir(), "preflight"), hook: hook, retryWait: time.Millisecond, Key: key, Checks: []Check{
		{Name: "me", Method: "GET", URL: "https://" + apiHost + "/v1/me", Basic: &Basic{User: "user", Password: "pass"}},
		{Name: "usage", Method: "GET", URL: "https://" + apiHost + "/v1/usage", Headers: map[string]string{"X-Api-Key": "{{.token}}"}},
	}}
	out := Run(context.Background(), s)
	if out.Result != runfiles.PreflightPass || len(out.Checks) != 2 {
		t.Fatalf("got %+v", out)
	}
	for _, real := range []string{realUser, realPass, realToken} {
		filepath.Walk(s.Dir, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				if b, _ := os.ReadFile(p); strings.Contains(string(b), real) {
					t.Errorf("%s holds a real part", filepath.Base(p))
				}
			}
			return nil
		})
	}
	before := n.Load()
	s.Checks = []Check{{Name: "admin", Method: "GET", URL: "https://" + apiHost + "/admin/keys", Basic: &Basic{User: "user", Password: "pass"}}}
	out = Run(context.Background(), s)
	if out.Result != runfiles.PreflightInconclusive || !strings.Contains(out.Message, "isn't in credential acme's scope") || n.Load() != before {
		t.Fatalf("off scope: %+v (sent %d)", out, n.Load()-before)
	}
	// Every encoding of a part is scrubbed from what the outcome keeps: a Basic pair among them.
	pair := base64.StdEncoding.EncodeToString([]byte(realUser + ":" + realPass))
	if got := s.scrub("echoed " + pair + " and " + url.QueryEscape(realToken)); strings.Contains(got, pair) || strings.Contains(got, realToken) {
		t.Errorf("scrub left a part: %s", got)
	}
}
