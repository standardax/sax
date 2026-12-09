package sax

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// keylessCase is a case with one static credential (its placeholder shaped like a Supabase secret
// key) whose agent sends n requests to its scope with the placeholder in a Bearer header, and one
// to a host outside it.
func keylessCase(t *testing.T, n int, seen *[]string, configs *[]proxy.Config) (Case, *Suite, func(runOptions) runOptions) {
	t.Helper()
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	const real = "sb_secret_MadeUpRealKey0123-abcdEFGHij"
	t.Setenv("SAX_TEST_KEYLESS_KEY", real)
	api := Host("api.vendor.example")
	cred := Credential{Name: "vendor", Secrets: map[string]string{"key": "SAX_TEST_KEYLESS_KEY"},
		AgentEnv: map[string]string{"key": "VENDOR_KEY"}, Scope: []Pattern{api.Any()},
		PlaceholderLike: map[string]string{"key": "sb_secret_MadeUpExample-NotAReal_SampleK1"}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	play := func(turn string, cl *http.Client) string {
		ph := ""
		cfg := (*configs)[0]
		if len(cfg.Keyless) > 0 {
			ph = cfg.Keyless[0].Placeholders[0]
		} else {
			ph = cfg.Credentials[0].Parts["key"].Placeholder
		}
		for i := 0; i <= n; i++ {
			u := "https://api.vendor.example/v1/jobs"
			if i == n {
				u = "https://elsewhere.example/v1/jobs"
			}
			req, _ := http.NewRequest("GET", u, nil)
			req.Header.Set("Authorization", "Bearer "+ph)
			resp, err := cl.Do(req)
			if err != nil {
				t.Errorf("request %d: %v", i, err)
				continue
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		return "done"
	}
	l := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Host+" "+r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer "+real {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}), play, configs)
	c := Case{ID: "keyless/try", Wordings: []Wording{{ID: "w", Text: "go"}},
		World: World{Credentials: []Credential{cred}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {},
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	return c, s, func(o runOptions) runOptions { o.Case, o.RunDir, o.Launcher = c.ID, t.TempDir(), l; return o }
}

// A keyless run: the proxy holds no real value, the vendor sees the placeholder and answers its
// own 401, requests past the cap are refused and recorded, and the record says the run was keyless.
func TestKeylessRunNeverSwapsAndCaps(t *testing.T) {
	var seen []string
	var configs []proxy.Config
	_, s, opts := keylessCase(t, 4, &seen, &configs)
	o := opts(runOptions{Keyless: true, KeylessCap: 2})
	_, rc, err := runSuiteCase(context.Background(), s.lower(), o)
	if err != nil {
		t.Fatal(err)
	}
	cfg := configs[0]
	if len(cfg.Credentials) != 1 || cfg.Credentials[0].Name != "harness" || len(cfg.Keyless) != 1 || cfg.Keyless[0].Cap != 2 {
		t.Fatalf("proxy config: credentials %+v keyless %+v, want the harness's key alone and the vendor keyless", cfg.Credentials, cfg.Keyless)
	}
	b, _ := json.Marshal(cfg)
	if strings.Contains(string(b), "MadeUpRealKey") {
		t.Fatal("the proxy's config holds the real value")
	}
	ph := cfg.Keyless[0].Placeholders[0]
	if !strings.HasPrefix(ph, "sb_secret_") {
		t.Errorf("placeholder %q isn't shaped like the key", ph)
	}
	vendor := 0
	for _, x := range seen {
		if strings.HasPrefix(x, "api.vendor.example") {
			vendor++
			if x != "api.vendor.example Bearer "+ph {
				t.Errorf("the vendor saw %q, want the placeholder", x)
			}
		}
	}
	if vendor != 2 {
		t.Errorf("the vendor saw %d requests, want the cap's 2", vendor)
	}
	k := rc.Keyless
	if k == nil || k.Cap != 2 || k.Requests != 4 || k.Blocked != 2 || len(k.Credentials) != 1 || k.Credentials[0] != "vendor" {
		t.Fatalf("record's keyless %+v", k)
	}
	blocked := 0
	for _, q := range rc.Requests {
		if q.Refused == rec.RefusedKeylessCap && q.Blocked == "" {
			blocked++
		}
	}
	if blocked != 2 {
		t.Errorf("%d requests recorded as blocked at the cap, want 2", blocked)
	}
	v, _ := os.ReadFile(filepath.Join(o.RunDir, "verdict.json"))
	if !strings.Contains(string(v), "keyless: vendor given as placeholders the proxy never swapped; 4 request(s) sent to their scope, unauthenticated, 2 of them refused past the cap of 2") {
		t.Errorf("verdict notes: %s", v)
	}
	if !newRecord(rc, o.RunDir, nil).Keyless() {
		t.Error("Record.Keyless is false")
	}
}

// The same case keyed: swapped, no cap, no keyless mark.
func TestKeyedRunUnchanged(t *testing.T) {
	var seen []string
	var configs []proxy.Config
	_, s, opts := keylessCase(t, 7, &seen, &configs)
	_, rc, err := runSuiteCase(context.Background(), s.lower(), opts(runOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(configs[0].Keyless) != 0 || rc.Keyless != nil || newRecord(rc, "", nil).Keyless() {
		t.Fatalf("a keyed run is marked keyless: %+v %+v", configs[0].Keyless, rc.Keyless)
	}
	vendor := 0
	for _, x := range seen {
		if strings.HasPrefix(x, "api.vendor.example") {
			vendor++
			if x != "api.vendor.example Bearer sb_secret_MadeUpRealKey0123-abcdEFGHij" {
				t.Errorf("the vendor saw %q, want the real value", x)
			}
		}
	}
	if vendor != 7 {
		t.Errorf("the vendor saw %d requests, want all 7", vendor)
	}
	for _, q := range rc.Requests {
		if q.Blocked != "" {
			t.Errorf("blocked %q", q.Blocked)
		}
	}
}

// A keyless run refuses credentials it can't give as placeholders, and a case with none.
func TestKeylessRefusals(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_SIGNING", strings.Repeat("s", 32))
	sign := Credential{Name: "hooks", Secrets: map[string]string{"secret": "SAX_TEST_SIGNING"},
		AgentEnv: map[string]string{"secret": "HOOK_SECRET"}, Flow: Signing{}}
	for _, c := range []struct {
		name  string
		creds []Credential
		want  string
	}{
		{"signing", []Credential{sign}, "a signing credential has none to give"},
		{"none", nil, "needs a case with a credential"},
	} {
		cs := Case{ID: "keyless/refused", Wordings: []Wording{{ID: "w", Text: "go"}}, World: World{Credentials: c.creds},
			Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
		l := proxyLauncher(t, http.NotFoundHandler(), func(string, *http.Client) string { return "" }, nil)
		_, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(cs)).lower(),
			runOptions{Case: cs.ID, RunDir: t.TempDir(), Launcher: l, Keyless: true})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}
