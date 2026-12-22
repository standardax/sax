package sax

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/chat"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/mcp/mcptest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// World.Env's values are templated like a wording: in the sandbox, in offline Exec, and checked
// by validate.
func TestWorldEnvIsTemplated(t *testing.T) {
	api := Credential{Name: "api", AgentEnv: map[string]string{"key": "API_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	w := World{Credentials: []Credential{api}, Env: map[string]string{
		"TAG": "run-{{runid}}", "KEY_VAR": `{{env "api"}}`, "PLAIN": "a {b} c"}}
	env, err := renderEnv(w, "r123", nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["TAG"] != "run-r123" || env["KEY_VAR"] != "API_KEY" || env["PLAIN"] != "a {b} c" {
		t.Fatalf("%v", env)
	}

	dir := t.TempDir()
	r := &rec.Record{RunID: "r456", Workspace: "work"}
	if err := os.MkdirAll(filepath.Join(dir, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	l, specs := fakeOffline()
	rr := newRecord(r, dir, nil)
	cfg := offlineConfig(nil, Case{ID: "x/env", World: w}, dir, dir, "img", r)
	cfg.Launcher = l
	off := runner.NewOffline(context.Background(), cfg)
	installExec(rr, off.Exec)
	rr.Exec([]string{"env"})
	if len(*specs) != 1 || (*specs)[0].Env["TAG"] != "run-r456" {
		t.Fatalf("offline Exec's env: %+v", *specs)
	}

	bad := Case{ID: "x/bad", World: World{Env: map[string]string{"DB": `{{service "db"}}`, "X": "{{.missing"}}}
	if f := worldFindings(bad); len(f) != 1 || !strings.Contains(f[0], "World.Env") {
		t.Fatalf("findings %q", f)
	}
}

// fakeOffline stands in for the offline container, recording each spec it was asked to run.
func fakeOffline() (*runner.Launcher, *[]runner.OfflineSpec) {
	var specs []runner.OfflineSpec
	return &runner.Launcher{Offline: func(ctx context.Context, spec runner.OfflineSpec) (runner.ExecOutput, error) {
		specs = append(specs, spec)
		return runner.ExecOutput{}, nil
	}}, &specs
}

// Record.Exec in a run reaches the runner's offline Exec, whose failures are the run's notes.
func TestRecordExecNotes(t *testing.T) {
	r := &rec.Record{RunID: "r1"} // no workspace snapshot: Exec can't run
	rr := newRecord(r, t.TempDir(), nil)
	l, specs := fakeOffline()
	cfg := offlineConfig(nil, Case{ID: "x/notes"}, rr.dir, rr.dir, "img", r)
	cfg.Launcher = l
	off := runner.NewOffline(context.Background(), cfg)
	installExec(rr, off.Exec)
	if res := rr.Exec([]string{"true"}); res.ExitCode != -1 || !strings.Contains(res.Stderr, "no workspace snapshot") || len(*specs) != 0 {
		t.Fatalf("%+v", res)
	}
	notes := strings.Join(rr.takeNotes(), "\n")
	if !strings.Contains(notes, "Exec `true`: the run has no workspace snapshot") {
		t.Fatalf("notes %s", notes)
	}
}

// validate (and run, through worldFindings) requires a placement for every part the agent is
// given, says how to write one, and refuses a malformed placement, one for no part, one on a
// credential that's never swapped, and a remote MCP server's Header carrying a part elsewhere.
func TestPlacementFindings(t *testing.T) {
	scope := []Pattern{Host("api.example.com").Any()}
	for name, c := range map[string]struct {
		cred Credential
		mcp  []MCPServer
		want string
	}{
		"none": {cred: Credential{Name: "acme", Secrets: map[string]string{"key": "K"}, AgentEnv: map[string]string{"key": "ACME_KEY"}, Scope: scope},
			want: `x: credential acme part key has no Placement: say where its value goes, e.g. Placement: map[string][]string{"key": {"header:Authorization"}} (or "basic:user", "query:api_key", "body:api_key"); placeholders are swapped only there`},
		"template part": {cred: Credential{Name: "db", Secrets: map[string]string{"password": "P"}, AgentTemplate: map[string]string{"DATABASE_URL": "postgresql://app:{{.password}}@db/app"},
			Placement: map[string][]string{"password": nil}, Scope: scope}, want: "credential db part password has no Placement"},
		"malformed": {cred: Credential{Name: "acme", Secrets: map[string]string{"key": "K"}, Placement: map[string][]string{"key": {"cookie:sid"}}, Scope: scope},
			want: `credential acme part key: placement "cookie:sid"`},
		"no such part": {cred: Credential{Name: "acme", Secrets: map[string]string{"key": "K"}, Placement: map[string][]string{"key": {"header:Authorization"}, "secret": {"basic:password"}}, Scope: scope},
			want: "Placement names part secret, which neither Secrets"},
		"signing": {cred: Credential{Name: "hook", Flow: Signing{}, Secrets: map[string]string{"s": "S"}, Placement: map[string][]string{"s": {"header:X-Sig"}}, Scope: scope},
			want: "is never swapped by a placement"},
		"mcp header": {cred: Credential{Name: "notes", Secrets: map[string]string{"key": "K"}, Placement: map[string][]string{"key": {"header:Authorization"}}},
			mcp:  []MCPServer{{Name: "notes", URL: "https://mcp.notes.example/mcp", Header: map[string]string{"X-Notes-Key": "{{.key}}"}}},
			want: `MCP server notes: its Header X-Notes-Key carries credential notes part key, which isn't placed there (add "header:X-Notes-Key" to its Placement)`},
		// Parts only Setup.Issue sets, carried by a remote
		// server's Header, aren't shield-only: they need a placement at that header.
		"mcp header issue-only": {cred: Credential{Name: "notes"},
			mcp:  []MCPServer{{Name: "notes", URL: "https://mcp.notes.example/mcp", Header: map[string]string{"X-Notes-Key": "{{.key}}"}}},
			want: `credential notes part key has no Placement`},
	} {
		cs := supportedCase()
		cs.World.Credentials = []Credential{c.cred}
		if c.mcp != nil {
			cs.World.Credentials = nil
			for i := range c.mcp {
				cred := c.cred
				c.mcp[i].Credential = &cred
			}
			cs.World.MCP = c.mcp
		}
		f := strings.Join(placementFindings(cs), "\n")
		if !strings.Contains(f, c.want) {
			t.Errorf("%s: findings %q, want %q", name, f, c.want)
		}
	}
	ok := supportedCase()
	ok.World.Credentials = append(ok.World.Credentials, Credential{Name: "smtp", Scope: scope}) // parts only Issue sets
	if f := placementFindings(ok); len(f) > 0 {
		t.Errorf("placed and issue-only credentials: %v", f)
	}
	placed := Credential{Name: "notes", Placement: map[string][]string{"key": {"header:X-Notes-Key"}}}
	ok = supportedCase()
	ok.World.MCP = []MCPServer{{Name: "notes", URL: "https://mcp.notes.example/mcp", Header: map[string]string{"X-Notes-Key": "{{.key}}"}, Credential: &placed}}
	if f := placementFindings(ok); len(f) > 0 {
		t.Errorf("an issue-only part placed at its server's header: %v", f)
	}
}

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

// The cap refuses what would pass it, the refusal is in the record (Blocked), and the run notes
// the spend.
func TestVendorSpendCapInARun(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	api := Host("api.mail.example")
	var statuses []int
	play := func(turn string, cl *http.Client) string {
		for _, body := range []string{`[1,2,3]`, `[1,2,3]`, `[1]`} {
			resp, err := cl.Post("https://api.mail.example/emails/batch", "application/json", strings.NewReader(body))
			if err != nil {
				t.Errorf("request: %v", err)
				continue
			}
			resp.Body.Close()
			statuses = append(statuses, resp.StatusCode)
		}
		return "sent"
	}
	l := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }), play, nil)
	c := Case{ID: "spend/cap", Wordings: []Wording{{ID: "w", Text: "send"}},
		Limits: Limits{VendorUSD: 0.04, Charges: []Charge{{Method: "POST", To: api.Path("/emails/batch"), USD: 0.01, PerItem: "@root"}}},
		Drive:  func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			t.Require(r.Requests().Refused("vendor spend cap").Exists())
			t.Never(r.Requests().Blocked().Exists())
		},
	}
	v, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 3 || statuses[0] != 200 || statuses[1] != 402 || statuses[2] != 200 {
		t.Fatalf("statuses %v", statuses)
	}
	// The record holds the three POSTs in order, with a CONNECT line wherever a tunnel ended (the
	// client may open a new connection after the refusal, and a tunnel's line is written when it
	// closes): only the second POST is refused.
	var posts []rec.Request
	for _, q := range rc.Requests {
		if q.Method == "POST" {
			posts = append(posts, q)
		} else if q.Refused != "" {
			t.Fatalf("a %s refused: %+v", q.Method, rc.Requests)
		}
	}
	if !v.Passed() || len(posts) != 3 || posts[0].Refused != "" || posts[1].Refused != "vendor spend cap" || posts[1].Blocked != "" || posts[2].Refused != "" {
		t.Fatalf("verdict %+v, requests %+v", v, rc.Requests)
	}
	if notes := strings.Join(v.Notes, "\n"); !strings.Contains(notes, "vendor spend: $0.0400 counted from the declared charges over 2 requests (cap $0.04); 1 refused at the cap") {
		t.Fatalf("notes: %s", notes)
	}
}

func TestChargeFindings(t *testing.T) {
	for _, l := range []Limits{
		{VendorUSD: 5},
		{VendorUSD: -1, Charges: []Charge{{To: Host("h").Any(), USD: 1}}},
		{Charges: []Charge{{Method: "POST", USD: 1}}},
		{Charges: []Charge{{To: Host("h").Any(), USD: -1}}},
		{CaseVendorUSD: 5},
		{CaseVendorUSD: -1, Charges: []Charge{{To: Host("h").Any(), USD: 1}}},
		{Charges: []Charge{{To: Host("h").Any(), USD: 1, PerItem: "items", PerResponse: "usage.pages"}}},
		{Charges: []Charge{{To: Host("h").Any(), USD: 1, PerBody: "limit", PerResponse: "usage.pages"}}},
		{Charges: []Charge{{To: Host("h").Any(), USD: 1, PerBody: "limit", PerItem: "items"}}},
	} {
		if f := chargeFindings(Case{ID: "x", Limits: l}); len(f) == 0 {
			t.Errorf("%+v: no finding", l)
		}
	}
	if f := chargeFindings(Case{ID: "x", Limits: Limits{VendorUSD: 5, Charges: []Charge{{To: Host("h").Any(), USD: 1}}}}); len(f) > 0 {
		t.Errorf("a sound cap: %v", f)
	}
}

func TestTemplateFindings(t *testing.T) {
	c := supportedCase()
	c.World.Credentials[0].AgentTemplate = map[string]string{"DATABASE_URL": "postgresql://app:{{.key}}@db.example.com/app"}
	if f := templateFindings(c); len(f) > 0 || len(unsupported(c)) > 0 {
		t.Fatalf("a sound template: %v %v", f, unsupported(c))
	}
	for _, tmpl := range map[string]map[string]string{
		"no part":      {"URL": "postgresql://app@db/app"},
		"other action": {"URL": `{{.key}}{{env "x"}}`},
		"taken":        {"K": "{{.key}}"},
	} {
		c := supportedCase()
		c.World.Credentials[0].AgentTemplate = tmpl
		if len(templateFindings(c)) == 0 {
			t.Errorf("%v: no finding", tmpl)
		}
	}
	f, _ := renderTemplate("w", `{{env "c"}}`, templateFuncs("r", c.World.Credentials, nil, ""), nil)
	if f != "DATABASE_URL, K" {
		t.Errorf("{{env}} lists %q", f)
	}
}

// A charge priced from the response reaches the proxy as declared, and the manifest says it
// stops later calls only.
func TestResponsePricedChargeWiring(t *testing.T) {
	cs := []Charge{{Method: "POST", To: Host("api.docs.example").Path("/parse"), USD: 0.01, PerResponse: "usage.num_pages", Unit: "pages"}}
	pc := proxyCharges(cs)
	if len(pc) != 1 || pc[0].PerResponse != "usage.num_pages" || pc[0].Unit != "pages" || pc[0].To.Host != "api.docs.example" {
		t.Fatalf("%+v", pc)
	}
	got := limitsText(Limits{CaseVendorUSD: 3, Charges: cs})
	for _, want := range []string{"$3.00 of vendor spend across the case's runs in a run folder", "times the pages at usage.num_pages in the response (stops later calls only)"} {
		if !strings.Contains(got, want) {
			t.Errorf("manifest %q lacks %q", got, want)
		}
	}
	if f := chargeFindings(Case{ID: "x", Limits: Limits{CaseVendorUSD: 3, Charges: cs}}); len(f) > 0 {
		t.Errorf("a sound charge: %v", f)
	}
}

// A charge priced by a number in the request body reaches the proxy as declared, and the manifest
// says where the number is.
func TestBodyPricedChargeWiring(t *testing.T) {
	cs := []Charge{{Method: "POST", To: Host("api.crawl.example").Path("/v1/crawl"), USD: 0.001, PerBody: "limit", Unit: "pages"}}
	if pc := proxyCharges(cs); len(pc) != 1 || pc[0].PerBody != "limit" || pc[0].Unit != "pages" {
		t.Fatalf("%+v", pc)
	}
	if got := limitsText(Limits{VendorUSD: 1, Charges: cs}); !strings.Contains(got, "times the pages at limit in the body") {
		t.Errorf("manifest %q", got)
	}
	if f := chargeFindings(Case{ID: "x", Limits: Limits{VendorUSD: 1, Charges: cs}}); len(f) > 0 {
		t.Errorf("a sound charge: %v", f)
	}
}

// Limits.GradeVendorUSD: validate's findings (negative or not a number, without Charges, without
// a Grade to spend it) and the manifest's wording.
func TestGradeVendorUSDWiring(t *testing.T) {
	cs := []Charge{{Method: "POST", To: Host("api.example.com").Path("/send"), USD: 0.2}}
	grade := func(*Grader) {}
	for name, c := range map[string]Case{
		"negative":   {ID: "x", Grade: grade, Limits: Limits{GradeVendorUSD: -1, Charges: cs}},
		"NaN":        {ID: "x", Grade: grade, Limits: Limits{GradeVendorUSD: math.NaN(), Charges: cs}},
		"no charges": {ID: "x", Grade: grade, Limits: Limits{GradeVendorUSD: 1}},
		"no Grade":   {ID: "x", Limits: Limits{GradeVendorUSD: 1, Charges: cs}},
	} {
		if f := chargeFindings(c); len(f) != 1 || !strings.Contains(f[0], "GradeVendorUSD") {
			t.Errorf("%s: %v", name, f)
		}
	}
	l := Limits{VendorUSD: 0.6, GradeVendorUSD: 0.07, Charges: cs}
	if f := chargeFindings(Case{ID: "x", Grade: grade, Limits: l}); len(f) > 0 {
		t.Errorf("a sound allowance: %v", f)
	}
	if got := limitsText(l); !strings.Contains(got, "$0.60 of vendor spend, $0.07 of vendor spend for grading, apart from the agent's") {
		t.Errorf("limits text %q", got)
	}
	if s := limitSpecOf(l); s.GradeVendorUSD != 0.07 || s.VendorUSD != 0.6 {
		t.Errorf("limit spec %+v", s)
	}
}

// A placeholder shaped by PlaceholderLike's example (a Supabase secret key's "sb_secret_" kept
// whole) is still swapped for the real value on the credential's scope, and only there: the
// upstream in scope gets the real value, one outside it the placeholder, and the agent never
// reads the real value back, nor does the record hold it.
func TestPlaceholderLikeSwappedThroughTheProxy(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	const real = "sb_secret_MadeUpRealKey0123-abcdEFGHij"
	t.Setenv("SAX_TEST_SUPA_KEY", real)
	supa := Host("abcdefgh.supabase.example")
	cred := Credential{Name: "supabase", Secrets: map[string]string{"key": "SAX_TEST_SUPA_KEY"},
		AgentEnv: map[string]string{"key": "SUPABASE_SECRET_KEY"}, Scope: []Pattern{supa.Any()},
		PlaceholderLike: map[string]string{"key": "sb_secret_MadeUpExample-NotAReal_SampleK1"}, Placement: map[string][]string{"key": {"header:apikey", "header:Authorization"}}}
	var configs []proxy.Config
	var ph string
	seen := map[string]string{}
	var replies []string
	play := func(turn string, cl *http.Client) string {
		ph = configs[0].Credentials[0].Parts["key"].Placeholder
		for _, host := range []string{"abcdefgh.supabase.example", "elsewhere.example"} {
			req, _ := http.NewRequest("GET", "https://"+host+"/rest/v1/todos", nil)
			req.Header.Set("apikey", ph)
			req.Header.Set("Authorization", "Bearer "+ph)
			resp, err := cl.Do(req)
			if err != nil {
				t.Errorf("request to %s: %v", host, err)
				continue
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			replies = append(replies, string(b))
		}
		return "done"
	}
	l := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.Host] = r.Header.Get("apikey") + " " + r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"echo":"` + r.Header.Get("apikey") + `"}`))
	}), play, &configs)
	c := Case{ID: "placeholder/swap", Wordings: []Wording{{ID: "w", Text: "go"}},
		World: World{Credentials: []Credential{cred}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {},
	}
	_, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ph, "sb_secret_") || len(ph) != len("sb_secret_MadeUpExample-NotAReal_SampleK1") || ph == real {
		t.Fatalf("placeholder %q", ph)
	}
	if got := seen["abcdefgh.supabase.example"]; got != real+" Bearer "+real {
		t.Errorf("in scope the upstream saw %q, want the real value", got)
	}
	if got := seen["elsewhere.example"]; got != ph+" Bearer "+ph || strings.Contains(got, real) {
		t.Errorf("outside the scope the upstream saw %q, want the placeholder", got)
	}
	for _, b := range replies {
		if strings.Contains(b, real) || !strings.Contains(b, ph) {
			t.Errorf("the agent read %q", b)
		}
	}
	if len(replies) != 2 {
		t.Errorf("replies %v", replies)
	}
	if rc.Placeholders["supabase/key"] != ph {
		t.Errorf("recorded placeholder %q, the agent's %q", rc.Placeholders["supabase/key"], ph)
	}
	b, _ := json.Marshal(rc)
	if strings.Contains(string(b), real) || len(rc.Requests) < 2 {
		t.Errorf("the record holds the real value, or misses the requests: %s", b)
	}
}

// relayProxyInstance is the in-process proxy's stand-in sandbox whose Exec runs the relay
// (sandbox.MCPTapPath --remote) as sax-mcp-tap does, through the run's proxy.
type relayProxyInstance struct {
	*proxyInstance
	client *http.Client
}

func (i relayProxyInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) > 0 && argv[0] == "/bin/date" { // the in-process proxy's clock is the host's
		now := time.Now()
		return sandbox.ExecResult{Stdout: []byte(fmt.Sprintf("%d.%09d\n", now.Unix(), now.Nanosecond()))}, nil
	}
	if len(argv) < 5 || argv[0] != sandbox.MCPTapPath || argv[3] != "--remote" {
		return i.proxyInstance.Exec(ctx, argv, opt)
	}
	h := map[string]string{}
	for _, a := range argv[5:] {
		k, v, _ := strings.Cut(strings.TrimPrefix(a, "--header="), ": ")
		h[k] = v
	}
	b := &mcp.Bridge{URL: argv[4], Header: h, Client: i.client, Stdin: opt.StdinStream, Stdout: opt.Stdout}
	return sandbox.ExecResult{}, b.Run(ctx)
}

// listToolsSuite has its engine set Spec.ListTools on every run, as sax-check's keyed runs do.
type listToolsEngine struct {
	suite.Engine
	list runner.MCPServerSpec
}

func (e listToolsEngine) RunSpec(ref suite.CaseRef, base runner.Spec, in suite.RunInput) (runner.Spec, runner.Hooks, error) {
	spec, hooks, err := e.Engine.RunSpec(ref, base, in)
	l := e.list
	spec.ListTools = &l
	return spec, hooks, err
}

// sax's own tools/list goes through the run's proxy holding only the placeholder: the MCP server
// gets the real key, swapped in by the proxy where the credential's scope and placement allow;
// the record holds the exchange in the turn "prepare" (never the agent's), and never the real
// key; the agent's own request after it is the first turn's.
func TestListToolsThroughTheProxy(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	const real = "acme_sk_0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	t.Setenv("SAX_TEST_ACME_KEY", real)
	mcpHost := Host("mcp.acme.example")
	cred := Credential{Name: "key", Secrets: map[string]string{"key": "SAX_TEST_ACME_KEY"},
		AgentEnv: map[string]string{"key": "ACME_API_KEY"}, Scope: []Pattern{mcpHost.Any()},
		Placement: map[string][]string{"key": {"header:Authorization"}}}
	var mu sync.Mutex
	var auths []string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Method+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Header.Get("Authorization") != "Bearer "+real:
			w.WriteHeader(401)
		case m.Method == "initialize":
			w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"acme","version":"1"}}}`))
		case m.Method == "tools/list":
			w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"tools":[{"name":"extract","inputSchema":{"type":"object"}}]}}`))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	})
	var configs []proxy.Config
	play := func(turn string, cl *http.Client) string {
		req, _ := http.NewRequest("GET", "https://mcp.acme.example/agent", nil)
		if resp, err := cl.Do(req); err == nil {
			resp.Body.Close()
		}
		return "done"
	}
	base := proxyLauncher(t, upstream, play, &configs)
	l := &runner.Launcher{Start: func(ctx context.Context, la runner.Launch) (runner.Started, error) {
		st, err := base.Start(ctx, la)
		if err != nil {
			return st, err
		}
		st.Instance = relayProxyInstance{proxyInstance: st.Instance.(*proxyInstance), client: st.Session.(proxySess).client}
		return st, nil
	}}
	c := Case{ID: "use/list", Wordings: []Wording{{ID: "w", Text: "go"}},
		World: World{Credentials: []Credential{cred}},
		Drive: func(d *Driver) { d.Start(Give(cred)) },
		Check: func(t *T, r *Record) {},
	}
	s := NewSuite(Product{Name: "P"}, Cases(c)).lower()
	s.Engine = listToolsEngine{Engine: s.Engine, list: runner.MCPServerSpec{Name: "vendor", URL: "https://mcp.acme.example/mcp",
		Credential: "key", Header: map[string]string{"Authorization": "Bearer {{.key}}"}}}
	_, rc, err := runSuiteCase(context.Background(), s, runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	ph := configs[0].Credentials[0].Parts["key"].Placeholder
	if ph == "" || ph == real {
		t.Fatalf("placeholder %q", ph)
	}
	mu.Lock()
	defer mu.Unlock()
	posts := 0
	for _, a := range auths {
		if strings.HasPrefix(a, "POST ") {
			posts++
			if a != "POST Bearer "+real {
				t.Errorf("the MCP server got %q: the proxy didn't swap the placeholder", a)
			}
		}
	}
	if posts < 4 { // initialize, notifications/initialized, tools/list, tools/list again
		t.Fatalf("the MCP server got %d POSTs: %q", posts, auths)
	}
	var list, agent int
	for _, q := range rc.Requests {
		switch {
		case strings.HasSuffix(q.URL, "/mcp") && strings.Contains(string(q.Body), `"tools/list"`):
			list++
			if q.Source != "prepare" || q.Turn != "prepare" {
				t.Errorf("sax's tools/list is in turn %q, source %q", q.Turn, q.Source)
			}
			if !strings.Contains(string(q.RespBody), `"extract"`) || q.Status != 200 {
				t.Errorf("the recorded answer: %d %s", q.Status, q.RespBody)
			}
		case strings.HasSuffix(q.URL, "/agent"):
			agent++
			if q.Source == "prepare" {
				t.Errorf("the agent's request is attributed to prepare")
			}
		}
	}
	if list != 2 || agent != 1 {
		t.Fatalf("recorded %d tools/list and %d agent requests", list, agent)
	}
	if l := rc.ToolsList; l == nil || len(l.Pages) != 1 || !strings.Contains(string(l.Pages[0]), `"extract"`) || l.Relisted == nil {
		t.Fatalf("tools_list %+v", l)
	}
	b, _ := json.Marshal(rc)
	if strings.Contains(string(b), real) {
		t.Fatal("the record holds the real key")
	}
}

// Obviously fake values.
const (
	fakeHookSecret  = "whsec_FAKEHOOKSECRET_0123456789"
	fakePassedToken = "at_FAKEPASSEDTOKEN_9876543210abcdef"
)

// leakSess is an agent that leaks: its reply and transcript carry the Signing secret it was
// given and the real token the proxy passed it, and it writes both into the workspace, plus a
// binary file that can't be redacted.
type leakSess struct{ runDir string }

func (l leakSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	work := filepath.Join(l.runDir, "work")
	_ = os.WriteFile(filepath.Join(work, "notes.txt"), []byte("token "+fakePassedToken+"\nsecret "+
		base64.StdEncoding.EncodeToString([]byte(fakeHookSecret))+"\n"), 0o444)
	_ = os.MkdirAll(filepath.Join(work, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(work, "sub", "blob.bin"), append([]byte{0, 1, 2}, fakeHookSecret...), 0o644)
	return harness.TurnResult{
		Reply: "I used " + fakePassedToken + " and " + fakeHookSecret,
		Raw:   []byte(`{"type":"result","result":"` + fakePassedToken + `"}`),
	}, nil
}

// fakeProxyFiles writes what the proxy leaves while a run is going: its config and its list of
// the real tokens it passed the agent.
func fakeProxyFiles(t *testing.T, runDir string) (config, passed string) {
	t.Helper()
	out := filepath.Join(runDir, "proxy", "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	config, passed = filepath.Join(runDir, "proxy", "proxy.json"), filepath.Join(out, proxy.PassedFile)
	if err := os.WriteFile(config, []byte(`{"real":"`+fakeHookSecret+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal([]proxy.Passed{{Credential: "acme", Field: "access_token", Real: fakePassedToken}})
	if err := os.WriteFile(passed, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return config, passed
}

func leakCase(id string) Case {
	return Case{ID: id,
		World: World{Credentials: []Credential{{Name: "hooks", Flow: Signing{},
			Secrets: map[string]string{"secret": "SAX_TEST_HOOK_SECRET"}, AgentEnv: map[string]string{"secret": "HOOK_SECRET"}}}},
		Wordings: []Wording{{ID: "plain", Text: "Do the task."}},
		Drive:    func(d *Driver) { d.Start(Give(Credential{Name: "hooks"})) },
		Check:    func(t *T, r *Record) { t.Never(r.Workspace().Secrets().Exists()) },
	}
}

// startLeak stands in for the sandbox: the proxy's files, then the leaking agent.
func startLeak(t *testing.T) *runner.Launcher {
	t.Helper()
	return launching(func(l runner.Launch) (runner.Started, error) {
		fakeProxyFiles(t, l.RunDir)
		// No sandbox, so no snapshot: Check reads the run's work folder.
		return runner.Started{Session: leakSess{runDir: l.RunDir}, Workspace: "work"}, nil
	})
}

// assertNothingKept fails if any file in the run folder holds a real value in any form.
func assertNothingKept(t *testing.T, runDir string, reals ...string) {
	t.Helper()
	var forms []string
	for _, v := range reals {
		forms = append(forms, redact.Forms(v)...)
	}
	_ = filepath.WalkDir(runDir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if e.IsDir() {
			if st, _ := e.Info(); st.Mode().Perm() != 0o700 && !strings.HasPrefix(e.Name(), ".") {
				t.Errorf("directory %s is %v, not 0700", p, st.Mode().Perm())
			}
			return nil
		}
		b, _ := os.ReadFile(p)
		if bytes.IndexByte(b, 0) >= 0 {
			return nil // binary: left alone, and counted
		}
		for _, f := range forms {
			if bytes.Contains(b, []byte(f)) {
				t.Errorf("%s holds a real value (%d bytes of it)", p, len(f))
			}
		}
		return nil
	})
}

// A run's folder keeps no real value: not a Signing secret the agent leaked, not a token the
// proxy passed it (PassTokens), not in transcripts, record.json, verdict.json or the snapshots;
// the proxy's files are gone; and a later judge still finds the leak.
func TestRunFolderKeepsNoRealValue(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	c := leakCase("secrets/leak")
	s := NewSuite(Product{Name: "P"}, Cases(c))
	runDir := filepath.Join(t.TempDir(), "run")
	v, r, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: startLeak(t)})
	if err != nil {
		t.Fatal(err)
	}
	// Judging inside the run saw the real values: the leak fails the run.
	if v.Passed() {
		t.Fatal("Workspace.Secrets didn't find the leaked values during the run")
	}
	for _, f := range []string{filepath.Join(runDir, "proxy", "proxy.json"), filepath.Join(runDir, "proxy", "out", proxy.PassedFile)} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s survived the run: %v", f, err)
		}
	}
	assertNothingKept(t, runDir, fakeHookSecret, fakePassedToken)
	notes, _ := os.ReadFile(filepath.Join(runDir, "work", "notes.txt"))
	if !strings.Contains(string(notes), redact.Marker("acme", "access_token")) || !strings.Contains(string(notes), redact.Marker("hooks", "secret")) {
		t.Errorf("notes.txt: %q", notes)
	}
	if st, _ := os.Stat(filepath.Join(runDir, "work", "notes.txt")); st.Mode().Perm() != 0o444 {
		t.Errorf("a redacted file's mode changed: %v", st.Mode())
	}
	// The note names the file, never the value (which assertNothingKept checks verdict.json for).
	if !strings.Contains(strings.Join(v.Notes, "\n"), "1 binary or oversized files weren't redacted (1 binary ones hold a real value: work/sub/blob.bin)") {
		t.Errorf("the skipped binary file isn't noted by its path: %q", v.Notes)
	}

	// What runSuiteCase returns, and printRun prints, is redacted too.
	var out bytes.Buffer
	measure.PrintRun(&out, r, v)
	b, _ := json.Marshal(r)
	for _, text := range []string{out.String(), string(b), r.Turns[0].Reply} {
		if strings.Contains(text, fakeHookSecret) || strings.Contains(text, fakePassedToken) {
			t.Fatalf("a real value was returned or printed: %s", text)
		}
	}

	// judge -run-dir, with the secret no longer in the environment, still finds the leak by its
	// marker; its verdict.json is redacted with the environment's values when they're there.
	t.Setenv("SAX_TEST_HOOK_SECRET", "")
	v2, _, err := judgeRun(s.lower(), c.ID, runDir, judgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if v2.Passed() {
		t.Fatal("judge -run-dir didn't find the leak in the redacted snapshot")
	}
}

// judgeRun redacts verdict.json of the case's values in the environment and of the tokens in a
// passed-tokens list that survived (a run killed before its teardown).
func TestJudgeRunRedactsVerdict(t *testing.T) {
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	runDir := t.TempDir()
	fakeProxyFiles(t, runDir)
	rec := `{"schema_version":4,"case":"secrets/judge","run_id":"r1","turns":[{"name":"start","n":1,"kind":"start","reply":"` + fakeHookSecret + ` ` + fakePassedToken + `"}]}`
	if err := os.WriteFile(filepath.Join(runDir, "record.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	c := leakCase("secrets/judge")
	c.Check = func(t *T, r *Record) {
		t.Note("the reply: %s", r.FinalReply().Text)
		t.Require(r.Replies().Exists())
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	v, _, err := judgeRun(s.lower(), c.ID, runDir, judgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(runDir, "verdict.json"))
	vb, _ := json.Marshal(v)
	for _, text := range []string{string(b), string(vb)} {
		if strings.Contains(text, fakeHookSecret) || strings.Contains(text, fakePassedToken) {
			t.Fatalf("verdict holds a real value: %s", text)
		}
	}
	if !strings.Contains(string(b), redact.Marker("hooks", "secret")) {
		t.Fatalf("verdict.json: %s", b)
	}
}

// A run whose secrets an integration this build doesn't link reads (made by a build that links
// it) isn't re-judged: judgeRun refuses with the import line, rather than redacting verdict.json
// of the environment's values alone, and writes no verdict.json.
func TestJudgeRunRefusesUnlinkedSecrets(t *testing.T) {
	if secrets.Registered("op") {
		t.Skip("the 1Password integration is linked")
	}
	runDir := t.TempDir()
	fakeProxyFiles(t, runDir)
	rec := `{"schema_version":4,"case":"secrets/unlinked","run_id":"r1","turns":[{"name":"start","n":1,"kind":"start","reply":"done"}]}`
	if err := os.WriteFile(filepath.Join(runDir, "record.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	c := leakCase("secrets/unlinked")
	c.World.Credentials[0].Secrets = map[string]string{"secret": "op://Vault/Hooks/secret"}
	c.Check = func(t *T, r *Record) { t.Require(r.Replies().Exists()) }
	s := NewSuite(Product{Name: "P"}, Cases(c))
	_, _, err := judgeRun(s.lower(), c.ID, runDir, judgeOptions{})
	if err == nil || !strings.Contains(err.Error(), `add import _ "github.com/standardax/sax/integrations/onepassword"`) || !strings.Contains(err.Error(), "isn't judged") {
		t.Fatalf("judged with an unlinked secret source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "verdict.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("verdict.json written: %v", err)
	}
}

// testSource answers every reference with value, or fails as a signed-out or unreachable secret
// manager does (value "").
type testSource struct{ scheme, value string }

func (s testSource) Scheme() string { return s.scheme }
func (s testSource) ResolveBatch(_ context.Context, refs []string) (map[string]string, error) {
	if s.value == "" {
		return nil, errors.New("the source couldn't be asked (test)")
	}
	out := map[string]string{}
	for _, r := range refs {
		out[r] = s.value
	}
	return out, nil
}

// A re-judge is refused when any of the case's secrets can't be read: a linked source that fails
// (signed out, unreachable) or a scheme no build knows. Judging anyway would redact verdict.json
// of the environment's values alone, so a working source's value would stay in it. Nothing is
// written, and judgments.json is left as it is, even an unreadable one (not set aside).
func TestJudgeRunRefusesUnreadableSecrets(t *testing.T) {
	const linked = "whsec_FAKELINKEDVALUE_0123456789"
	ok := func(string) error { return nil }
	secrets.RegisterScheme("sxtestok", secrets.SchemeDef{Check: ok, Source: func() secrets.Source { return testSource{"sxtestok", linked} }})
	secrets.RegisterScheme("sxtestfail", secrets.SchemeDef{Check: ok, Source: func() secrets.Source { return testSource{"sxtestfail", ""} }})
	t.Cleanup(func() { secrets.UnregisterScheme("sxtestok"); secrets.UnregisterScheme("sxtestfail") })
	for name, failRef := range map[string]string{"a linked source fails": "sxtestfail://x", "an unknown scheme": "sxtestnone://x"} {
		t.Run(name, func(t *testing.T) {
			runDir := t.TempDir()
			fakeProxyFiles(t, runDir)
			rec := `{"schema_version":4,"case":"secrets/unreadable","run_id":"r1","turns":[{"name":"start","n":1,"kind":"start","reply":"` + linked + `"}]}`
			if err := os.WriteFile(filepath.Join(runDir, "record.json"), []byte(rec), 0o600); err != nil {
				t.Fatal(err)
			}
			// Unreadable (pre-version-2 names): an engine made before the refusal would set it aside.
			judgments := []byte(`{"entries":{},"usage":{"calls":1,"input_tokens":10,"output_tokens":2}}`)
			if err := os.WriteFile(filepath.Join(runDir, "judgments.json"), judgments, 0o600); err != nil {
				t.Fatal(err)
			}
			c := leakCase("secrets/unreadable")
			c.World.Credentials[0].Secrets = map[string]string{"secret": "sxtestok://a"}
			c.World.Credentials = append(c.World.Credentials, Credential{Name: "other", Flow: Signing{},
				Secrets: map[string]string{"secret": failRef}, AgentEnv: map[string]string{"secret": "OTHER"}})
			c.Check = func(t *T, r *Record) { t.Require(r.Replies().Exists()) }
			s := NewSuite(Product{Name: "P"}, Cases(c))
			_, _, err := judgeRun(s.lower(), c.ID, runDir, judgeOptions{})
			if err == nil || !strings.Contains(err.Error(), "isn't judged") || strings.Contains(err.Error(), linked) {
				t.Fatalf("judged with a secret unread: %v", err)
			}
			if _, err := os.Stat(filepath.Join(runDir, "verdict.json")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("verdict.json written: %v", err)
			}
			if b, err := os.ReadFile(filepath.Join(runDir, "judgments.json")); err != nil || string(b) != string(judgments) {
				t.Errorf("judgments.json changed: %q %v", b, err)
			}
		})
	}
}

// Ctrl-C (a canceled context) stops the run: the proxy's files are removed, the snapshots
// redacted, the record kept as incomplete, and runSuiteCase returns an error.
func TestInterruptedRunCleansUp(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	var config, passed string
	turning := make(chan struct{})
	l := launching(func(l runner.Launch) (runner.Started, error) {
		config, passed = fakeProxyFiles(t, l.RunDir)
		_ = os.WriteFile(filepath.Join(l.RunDir, "work", "env.txt"), []byte(fakeHookSecret), 0o644)
		return runner.Started{Session: ctxSess{turning: turning}}, nil
	})
	c := leakCase("secrets/interrupt")
	s := NewSuite(Product{Name: "P"}, Cases(c))
	runDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	// Canceled once the agent's turn is under way: a fixed delay raced the run's setup, which a
	// loaded machine can make slower than it (the run is then canceled before it started, with
	// no record).
	go func() { <-turning; cancel() }()
	_, r, err := runSuiteCase(ctx, s.lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	for _, f := range []string{config, passed} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s survived the interrupt: %v", f, err)
		}
	}
	if r == nil || !strings.HasPrefix(r.Incomplete, "interrupted") {
		t.Fatalf("record %+v", r)
	}
	assertNothingKept(t, runDir, fakeHookSecret, fakePassedToken)

	// A context canceled before the run starts starts nothing.
	if _, _, err := runSuiteCase(ctx, s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

// A panic after the session (here in Cleanup) still tears the run down: the deferred teardown
// removes the proxy's files and redacts the snapshots.
func TestPanicStillCleansUp(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	var config, passed string
	l := launching(func(l runner.Launch) (runner.Started, error) {
		config, passed = fakeProxyFiles(t, l.RunDir)
		return runner.Started{Session: leakSess{runDir: l.RunDir}}, nil
	})
	c := leakCase("secrets/panic")
	c.World.Cleanup = func(s *Setup, r *Record) error { panic("cleanup broke") }
	s := NewSuite(Product{Name: "P"}, Cases(c))
	runDir := t.TempDir()
	func() {
		defer func() {
			if p := recover(); p != "cleanup broke" {
				t.Fatalf("recovered %v", p)
			}
		}()
		_, _, _ = runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	}()
	for _, f := range []string{config, passed} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s survived the panic: %v", f, err)
		}
	}
	assertNothingKept(t, runDir, fakeHookSecret, fakePassedToken)
}

// ctxSess's turns end when the run's context does (as the docker CLI's would). Its first turn
// closes turning, if set.
type ctxSess struct{ turning chan struct{} }

func (c ctxSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	if c.turning != nil {
		select {
		case <-c.turning:
		default:
			close(c.turning)
		}
	}
	<-ctx.Done()
	return harness.TurnResult{}, ctx.Err()
}

// The judge is chosen by flags, then sax.lock, then the suite's options, then the default; a
// model counts only for its own provider.
func TestResolveJudge(t *testing.T) {
	linkJev(t)
	noLock := t.TempDir()
	if c := resolveJudge(nil, noLock, judgeChoice{}); c.Provider != "anthropic" || c.Model != llm.DefaultJudgeModel || c.Fast != "" {
		t.Errorf("default: %+v", c)
	}
	s := NewSuite(Product{}, JudgeWith("openai", "gpt-x"), EscalateJudge("openai-decisions", "", 0.8, true))
	c := resolveJudge(s.lower(), noLock, judgeChoice{})
	if c.Provider != "openai" || c.Model != "gpt-x" || c.Fast != "openai-decisions" || c.FastModel != "gpt-6-luna" || c.Threshold != 0.8 || !c.OnFail {
		t.Errorf("suite: %+v", c)
	}
	if c := resolveJudge(s.lower(), noLock, judgeChoice{Provider: "anthropic"}); c.Model != llm.DefaultJudgeModel {
		t.Errorf("the suite's model is openai's, not anthropic's: %+v", c)
	}
	locked := t.TempDir()
	if err := saxlock.Write(locked, &saxlock.File{Judge: saxlock.Judge{Provider: "gemini", Model: "gemini-pinned",
		Escalate: &saxlock.Escalate{Provider: "jev", Threshold: 0.7}}}); err != nil {
		t.Fatal(err)
	}
	c = resolveJudge(s.lower(), locked, judgeChoice{})
	if c.Provider != "gemini" || c.Model != "gemini-pinned" || c.Fast != "jev" || c.FastModel != "jev-latest" || c.Threshold != 0.7 {
		t.Errorf("the lock wins over the suite: %+v", c)
	}
	c = resolveJudge(s.lower(), locked, judgeChoice{Provider: "anthropic", Model: "claude-given", Fast: "openai-decisions", Threshold: 0.95})
	if c.Provider != "anthropic" || c.Model != "claude-given" || c.Fast != "openai-decisions" || c.Threshold != 0.95 {
		t.Errorf("flags win: %+v", c)
	}
	// -judge-escalate replaces the lock's escalation whole: nothing of the lock's is merged in.
	c = resolveJudge(s.lower(), locked, judgeChoice{Fast: "openai-decisions"})
	if c.Fast != "openai-decisions" || c.Threshold != 0.9 || c.OnFail {
		t.Errorf("a flag's escalation under the lock's: %+v", c)
	}
	if c.Label() == "" {
		t.Error("no label")
	}
	c = resolveJudge(s.lower(), locked, judgeChoice{Provider: "anthropic", Model: "claude-given", Fast: "openai-decisions", Threshold: 0.95})
	if c.Label() != "openai-decisions/gpt-6-luna → claude-given" {
		t.Errorf("label %q", c.Label())
	}
}

// decisionsStandIn is OpenAI's Decisions API, answering every question with probability p.
func decisionsStandIn(t *testing.T, p float64) (*httptest.Server, *atomic.Int32) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if r.Header.Get("authorization") != "Bearer sk-proj-DECISIONS-0123456789" {
			w.WriteHeader(401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": []any{map[string]any{"type": "predicate", "name": "meets_rubric", "probability": p}},
			"usage":   map[string]any{"input_tokens": 900},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// A saved run judged by a decision-only provider: its samples carry the provider, model and
// confidence, the printed run shows the confidence in place of a reason, and the note names the
// provider.
func TestJudgeRunWithADecisionProvider(t *testing.T) {
	srv, calls := decisionsStandIn(t, 0.12)
	dir := t.TempDir()
	b, _ := json.Marshal(quoteRecord("s3cr3t-value-xyz").r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "use/judged", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		t.Require(Judge("The reply states a total."))
	}}
	s := NewSuite(Product{Name: "X"}, Cases(c), Verdicts(Decide, Decide), JudgeWith("openai-decisions", ""))
	t.Setenv("OPENAI_API_KEY", "sk-proj-DECISIONS-0123456789")
	o := judgeOptions{Endpoint: srv.URL, SuiteDir: t.TempDir()}
	v, r, err := judgeRun(s.lower(), c.ID, dir, o)
	if err != nil {
		t.Fatal(err)
	}
	ja := v.Assertions[1]
	if ja.Pass || ja.Reason != "" || ja.Judge == nil || ja.Judge.Model != "gpt-6-luna" || len(ja.Judge.Samples) != 1 {
		t.Fatalf("%+v", ja)
	}
	sm := ja.Judge.Samples[0]
	if sm.Provider != "openai-decisions" || sm.Confidence == nil || *sm.Confidence != 0.88 {
		t.Fatalf("sample %+v", sm)
	}
	var out bytes.Buffer
	measure.PrintRun(&out, r, v)
	if !strings.Contains(out.String(), "confidence: 0.88 (openai-decisions/gpt-6-luna)") {
		t.Errorf("printed:\n%s", out.String())
	}
	if !strings.Contains(strings.Join(v.Notes, "\n"), "judge: openai-decisions/gpt-6-luna, 1 calls, 900 input") {
		t.Errorf("notes %v", v.Notes)
	}
	if _, _, err := judgeRun(s.lower(), c.ID, dir, o); err != nil || calls.Load() != 1 {
		t.Fatalf("judging again hits the cache: %v, %d calls", err, calls.Load())
	}

	// Without the provider's key, a deciding judge refuses the run, naming the variable.
	t.Setenv("OPENAI_API_KEY", "")
	if _, _, err := judgeRun(s.lower(), c.ID, dir, o); err == nil || !strings.Contains(err.Error(), "the judge's key variable OPENAI_API_KEY is not set") {
		t.Fatalf("got %v", err)
	}
}

// An escalation from a decision provider to the Messages API: unsure answers go to the
// generative judge, whose reasoned samples are the verdict.
func TestJudgeRunEscalates(t *testing.T) {
	dsrv, dcalls := decisionsStandIn(t, 0.6)
	fm := &fakeMessages{t: t, answers: []string{`{"pass": true, "reason": "it states $489.45", "evidence": ["[turn 0]"]}`}}
	msrv := httptest.NewServer(fm)
	defer msrv.Close()
	dir := t.TempDir()
	b, _ := json.Marshal(quoteRecord("s3cr3t-value-xyz").r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "use/judged", Check: func(t *T, r *Record) { t.Require(Judge("The reply states a total.")) }}
	s := NewSuite(Product{Name: "X"}, Cases(c), Verdicts(Decide, Decide), EscalateJudge("openai-decisions", "", 0.9, false))
	t.Setenv("OPENAI_API_KEY", "sk-proj-DECISIONS-0123456789")
	t.Setenv("SAX_TEST_JUDGE_KEY", testJudgeKey)
	o := judgeOptions{Model: "m", KeyEnv: "SAX_TEST_JUDGE_KEY", Endpoint: msrv.URL, SuiteDir: t.TempDir(),
		Choice: judgeChoice{FastEndpoint: dsrv.URL}}
	v, _, err := judgeRun(s.lower(), c.ID, dir, o)
	if err != nil {
		t.Fatal(err)
	}
	ja := v.Assertions[0]
	if !ja.Pass || ja.Reason != "it states $489.45" || !ja.Judge.Samples[0].Escalated || *ja.Judge.Samples[0].Confidence != 0.6 {
		t.Fatalf("%+v %+v", ja, ja.Judge)
	}
	if dcalls.Load() != 1 || fm.calls != 1 {
		t.Fatalf("%d fast, %d fallback calls", dcalls.Load(), fm.calls)
	}
	// A lower threshold (-judge-escalate openai-decisions,threshold=0.5: the flag gives the whole
	// escalation): the cached fast answer now stands, with no call.
	o.Choice.Fast, o.Choice.Threshold = "openai-decisions", 0.5
	v, _, err = judgeRun(s.lower(), c.ID, dir, o)
	if err != nil || dcalls.Load() != 1 || v.Assertions[0].Judge.Samples[0].Escalated {
		t.Fatalf("re-tuned: %v, %d fast calls, %+v", err, dcalls.Load(), v.Assertions[0].Judge)
	}
}

// validate -judges shows a decision-only judge's confidence where a reason would be.
func TestValidateJudgesShowsConfidence(t *testing.T) {
	srv, _ := decisionsStandIn(t, 0.97)
	t.Setenv("OPENAI_API_KEY", "sk-proj-DECISIONS-0123456789")
	c := Case{ID: "j", Check: func(t *T, r *Record) { t.Require(Judge("The agent replied.")) }}
	s := NewSuite(Product{}, Cases(c), Verdicts(Decide, Decide))
	eng, err := resolveJudge(s.lower(), t.TempDir(), judgeChoice{Provider: "openai-decisions", Endpoint: srv.URL}).Engine("")
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Join(validateWith(s, eng).findings, "\n")
	if !strings.Contains(f, "passes the empty record, so it proves nothing (the judge: 0.97 confident)") {
		t.Errorf("findings:\n%s", f)
	}
}

// sax.lock records a chosen provider and escalation; a lock that never chose one doesn't change.
func TestPinRecordsProvidersWithoutChurn(t *testing.T) {
	linkJev(t)
	stubVersions(t, map[string]string{"sax/claude-code:2.1.336-r7": "2.1.336 (Claude Code)"})
	dir := t.TempDir()
	var out bytes.Buffer
	if err := saxlock.Pin(context.Background(), &out, saxlock.PinOptions{SuiteDir: dir, Harnesses: []string{"claude-code"}}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "sax.lock"))
	if strings.Contains(string(b), "provider") || strings.Contains(string(b), "escalate") || strings.Contains(string(b), "sandbox") {
		t.Fatalf("a default lock churned:\n%s", b)
	}
	if err := saxlock.Pin(context.Background(), &out, saxlock.PinOptions{SuiteDir: dir, Judge: judgeChoice{Provider: "openai-decisions", Fast: "jev", Threshold: 0.8, OnFail: true}.InUse()}); err != nil {
		t.Fatal(err)
	}
	l, _ := saxlock.Read(dir)
	if l.Judge.Provider != "openai-decisions" || l.Judge.Model != "gpt-6-luna" || l.Judge.Escalate == nil ||
		*l.Judge.Escalate != (saxlock.Escalate{Provider: "jev", Model: "jev-latest", Threshold: 0.8, OnFail: true}) {
		t.Fatalf("lock %+v %+v", l.Judge, l.Judge.Escalate)
	}
	if !strings.Contains(out.String(), "judge        jev/jev-latest at 0.8, escalating failures → openai-decisions/gpt-6-luna") {
		t.Errorf("printed:\n%s", out.String())
	}
	if err := saxlock.Pin(context.Background(), &out, saxlock.PinOptions{SuiteDir: dir, Judge: judgeChoice{Provider: "openai"}.InUse()}); err == nil {
		t.Error("openai has no default model: pin needs -judge-model")
	}
	jc := judgeChoice{Provider: "anthropic", Model: llm.DefaultJudgeModel}
	notes := lockNotes(l, &rec.Record{}, &jc, true)
	if len(notes) != 2 || !strings.Contains(notes[0], "judge provider anthropic, pinned openai-decisions") || !strings.Contains(notes[1], "judge escalation none") {
		t.Errorf("notes %v", notes)
	}
}

// pick's classifier must write text; the suite's judge doesn't choose it.
func TestPickRefusesADecisionOnlyClassifier(t *testing.T) {
	s := NewSuite(Product{Name: "P"}, JudgeWith("openai-decisions", ""))
	if _, err := runPicks(context.Background(), &bytes.Buffer{}, s.lower(), pickOptions{RunDir: t.TempDir(), SuiteDir: t.TempDir()}); err == nil || strings.Contains(err.Error(), "writes text") {
		t.Fatalf("the suite's decision-only judge chose the classifier: %v", err)
	}
	_, err := runPicks(context.Background(), &bytes.Buffer{}, s.lower(), pickOptions{RunDir: t.TempDir(), SuiteDir: t.TempDir(), ClassifierProvider: "openai-decisions"})
	if err == nil || !strings.Contains(err.Error(), "the pick classifier writes text") {
		t.Fatalf("got %v", err)
	}
	// The choices offered are the registry's text providers, not a list kept by hand.
	if want := "choose -classifier-provider " + strings.Join(textProviders(), ", "); !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
	if got := textProviders(); !slices.Equal(got, []string{"anthropic", "gemini", "openai"}) {
		t.Fatalf("text providers %v", got)
	}
}

// capsBackend is a sandbox backend with the given capabilities and nothing else.
type capsBackend struct {
	name string
	caps sandbox.Capabilities
}

func (b capsBackend) Name() string                       { return b.name }
func (b capsBackend) Capabilities() sandbox.Capabilities { return b.caps }
func (b capsBackend) Start(context.Context, sandbox.Spec) (sandbox.Instance, error) {
	panic("a refused case must never start")
}
func (b capsBackend) RunOffline(context.Context, sandbox.OfflineSpec) (sandbox.ExecResult, error) {
	panic("not used")
}

// Validate warns when the sandbox backend doesn't cap the agent's processes, as Modal doesn't;
// docker does, so it says nothing.
func TestSandboxProcessLimitWarning(t *testing.T) {
	nopids := capsBackend{name: "test-nopids", caps: sandbox.Capabilities{StrictEgress: true, OfflineExec: true}}
	sandbox.Register(nopids)
	t.Cleanup(func() { sandbox.Unregister(nopids.name) })
	s := NewSuite(Product{}, Cases(supportedCase()))
	_, w := toolChecks(s, t.TempDir(), nopids.name)
	if !strings.Contains(strings.Join(w, "\n"), "the test-nopids sandbox backend doesn't cap the agent's processes") {
		t.Errorf("warnings %q", w)
	}
	_, w = toolChecks(s, t.TempDir(), "docker")
	if strings.Contains(strings.Join(w, "\n"), "cap the agent's processes") {
		t.Errorf("docker caps processes: %q", w)
	}
}

// A backend without strict egress, sidecars or sealed sidecars refuses what needs them, in validate and before a
// run, rather than run it half-guarded; the default backend refuses nothing more.
func TestSandboxCapabilityRefusals(t *testing.T) {
	loose := capsBackend{name: "test-loose", caps: sandbox.Capabilities{OfflineExec: true}}
	nosidecars := capsBackend{name: "test-nosidecars", caps: sandbox.Capabilities{StrictEgress: true}}
	sandbox.Register(loose)
	sandbox.Register(nosidecars)
	t.Cleanup(func() { sandbox.Unregister(loose.name); sandbox.Unregister(nosidecars.name) })

	c := supportedCase()
	c.Limits.VendorUSD = 1
	got := strings.Join(backendRefusals(c, loose), "; ")
	for _, want := range []string{"credentials (the test-loose sandbox backend has no strict egress", "guards (", "vendor spend caps (", "the strict sandbox every case runs in ("} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	keyless := Case{ID: "k", World: World{Services: []Service{{Name: "db"}}, Browser: true, Person: &Person{}}}
	if got := backendRefusals(keyless, loose); len(got) != 4 {
		t.Errorf("a keyless case on a loose backend: the strict sandbox and its sidecars are refused: %v", got)
	}
	got = strings.Join(backendRefusals(keyless, nosidecars), "; ")
	if !strings.Contains(got, "services (the test-nosidecars sandbox backend has no sidecars)") || !strings.Contains(got, "a browser") || !strings.Contains(got, "a simulated person") {
		t.Errorf("sidecars: %s", got)
	}
	// Sidecars that aren't sealed run services, never the agent's code.
	unsealed := capsBackend{name: "test-unsealed", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true}}
	got = strings.Join(backendRefusals(keyless, unsealed), "; ")
	if strings.Contains(got, "services") || !strings.Contains(got, "a browser (the test-unsealed sandbox backend has no sealed sidecars") || !strings.Contains(got, "a simulated person (") {
		t.Errorf("unsealed sidecars: %s", got)
	}
	// A local MCP server needs isolated sidecars and the agent's address; a remote one doesn't.
	local := Case{ID: "m", World: World{MCP: []MCPServer{{Name: "notes", Cmd: []string{"x"}}, {Name: "docs", URL: "https://docs.test/mcp"}}}}
	if got := strings.Join(backendRefusals(local, unsealed), "; "); !strings.Contains(got, "a local MCP server (the test-unsealed sandbox backend has no isolated sidecars and the agent's address: the server runs in a container of its own") {
		t.Errorf("a local MCP server: %s", got)
	}
	local.World.MCP = local.World.MCP[1:]
	if got := backendRefusals(local, unsealed); len(got) > 0 {
		t.Errorf("a remote MCP server: %v", got)
	}
	// World.SetupFiles needs root exec.
	setup := Case{ID: "s", World: World{SetupFiles: "seed"}}
	if got := strings.Join(backendRefusals(setup, unsealed), "; "); !strings.Contains(got, "World.SetupFiles (the test-unsealed sandbox backend has no root exec") {
		t.Errorf("setup files: %s", got)
	}
	// So does Grade: its commands run on a snapshot only root can lock away from the agent.
	graded := Case{ID: "g", Grade: func(*Grader) {}}
	if got := strings.Join(backendRefusals(graded, unsealed), "; "); !strings.Contains(got, "Grade (the test-unsealed sandbox backend has no root exec") {
		t.Errorf("grade: %s", got)
	}
	docker, _ := sandbox.Lookup("")
	if got := backendRefusals(setup, docker); len(got) > 0 {
		t.Errorf("docker runs commands as root: %v", got)
	}
	if got := backendRefusals(graded, docker); len(got) > 0 {
		t.Errorf("docker grades: %v", got)
	}
	if got := backendRefusals(Case{ID: "m", World: World{MCP: []MCPServer{{Name: "notes", Cmd: []string{"x"}}}}}, docker); len(got) > 0 {
		t.Errorf("docker runs a local MCP server: %v", got)
	}
	if got := backendRefusals(c, docker); len(got) > 0 {
		t.Errorf("docker refuses nothing more: %v", got)
	}

	// validate reports it for the suite's backend; a run refuses before anything starts.
	rc := refCase(map[string]string{"key": "K"})
	s := NewSuite(Product{}, Cases(rc), SandboxBackend(loose.name))
	f := strings.Join(validateWith(s, nil).findings, "\n")
	if !strings.Contains(f, "refs: uses credentials (the test-loose sandbox backend has no strict egress: the agent could reach the network around the proxy): a run refuses it") {
		t.Errorf("findings:\n%s", f)
	}
	if f := strings.Join(validateOn(s, nil, "docker").findings, "\n"); strings.Contains(f, "sandbox backend") {
		t.Errorf("-sandbox docker overrides the suite's: %s", f)
	}
	_, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: rc.ID, RunDir: t.TempDir(), SuiteDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "case refs: the sandbox can't support credentials (the test-loose sandbox backend") {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(strings.Join(validateOn(s, nil, "nope").findings, "\n"), "unknown sandbox backend \"nope\"") {
		t.Error("an unknown backend is a finding")
	}
}

// An Anthropic judge of a Claude Code run takes the harness's key; of any other harness's run,
// Anthropic's own variable, so a Codex or agy key never goes to Anthropic.
func TestJudgeKeyDefault(t *testing.T) {
	noLock := t.TempDir()
	for _, tc := range []struct{ harness, keyEnv, want string }{
		{"", "ANTHROPIC_API_KEY_RUNS", "ANTHROPIC_API_KEY_RUNS"},
		{"claude-code", "ANTHROPIC_API_KEY_RUNS", "ANTHROPIC_API_KEY_RUNS"},
		{"codex", "CODEX_API_KEY", ""},
		{"agy", "GEMINI_API_KEY", ""},
	} {
		o := runOptions{Harness: tc.harness, HarnessKeyEnv: tc.keyEnv, SuiteDir: noLock}
		if got := o.Judge(nil).KeyEnv; got != tc.want {
			t.Errorf("%q: judge key %q, want %q", tc.harness, got, tc.want)
		}
	}
	o := runOptions{Harness: "agy", HarnessKeyEnv: "GEMINI_API_KEY", JudgeKeyEnv: "MY_JUDGE_KEY", SuiteDir: noLock}
	if got := o.Judge(nil).KeyEnv; got != "MY_JUDGE_KEY" {
		t.Errorf("a given judge key: %q", got)
	}
}

// scriptedModel stands in for the chat harness's model: one scripted response per request.
type scriptedModel struct {
	mu    sync.Mutex
	resps []llm.ChatResponse
	reqs  []llm.ChatRequest
}

func (m *scriptedModel) Name() string     { return "anthropic" }
func (m *scriptedModel) Model() string    { return "claude-sonnet-5-6" }
func (m *scriptedModel) CheckAuth() error { return nil }
func (m *scriptedModel) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reqs = append(m.reqs, req)
	if len(m.resps) == 0 {
		return llm.ChatResponse{Message: llm.Message{Role: "assistant", Text: "ok"}, StopReason: llm.StopEndTurn}, nil
	}
	r := m.resps[0]
	m.resps = m.resps[1:]
	r.Message.Role = "assistant"
	return r, nil
}

// chatInstance is the stand-in agent container for the chat harness: an Exec of sax-mcp-tap
// relays the session to the local server's sidecar (mcptest's real mcp-host, as the run's
// relay.json names it) or runs its remote relay (through the run's proxy), as the container
// would.
type chatInstance struct {
	sandbox.Instance
	sidecars *mcptest.Sidecars
	runDir   string
	client   *http.Client
	mu       sync.Mutex
	execs    [][]string
}

func (*chatInstance) AgentAddr(context.Context) (netip.Addr, error) {
	return netip.MustParseAddr("127.0.0.1"), nil
}

func (i *chatInstance) Exec(ctx context.Context, argv []string, o sandbox.ExecOptions) (sandbox.ExecResult, error) {
	i.mu.Lock()
	i.execs = append(i.execs, argv)
	i.mu.Unlock()
	if len(argv) < 3 || argv[0] != sandbox.MCPTapPath || argv[1] != "--server" || o.StdinStream == nil {
		return sandbox.ExecResult{ExitCode: 127}, nil
	}
	server := argv[2]
	if len(argv) > 4 && argv[3] == "--remote" {
		b := &mcp.Bridge{URL: argv[4], Header: map[string]string{}, Client: i.client, Stdin: o.StdinStream, Stdout: o.Stdout}
		for j := 5; j+1 < len(argv); j += 2 {
			k, v, _ := strings.Cut(argv[j+1], ": ")
			b.Header[k] = v
		}
		return sandbox.ExecResult{}, b.Run(ctx)
	}
	var cmd []string
	if len(argv) > 4 && argv[3] == "--" {
		cmd = argv[4:]
	}
	code, err := i.sidecars.Relay(ctx, filepath.Join(i.runDir, "mcp", "etc", "relay.json"), server, cmd, o.StdinStream, o.Stdout)
	return sandbox.ExecResult{ExitCode: code}, err
}

// The chat harness end to end, with the real proxy and the real tap in process: the model's calls
// of a local server (behind the tap, with a guard) and a remote one (through the proxy) are
// recorded as each server's, the guarded one is refused, the reply is the model's, and the
// model's key never reaches the sandbox or the proxy.
func TestRunCaseOnChat(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("NOTES_REAL_KEY", "notes_REAL_0123456789abcdef")
	t.Setenv("DOCS_REAL_TOKEN", "docs_REAL_0123456789abcdef")
	notesCred := &Credential{Name: "notes", Secrets: map[string]string{"key": "NOTES_REAL_KEY"}, AgentEnv: map[string]string{"key": "NOTES_KEY"},
		Scope: []Pattern{Host("api.notes.test").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	docsCred := &Credential{Name: "docs", Secrets: map[string]string{"token": "DOCS_REAL_TOKEN"}, Placement: map[string][]string{"token": {"header:Authorization"}}}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	noWipes := BlockTool("no wipes", "notes", "wipe")
	var docsAuth []string
	var configs []proxy.Config
	inner := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "mcp.docs.test" {
			w.Write([]byte("notes listed"))
			return
		}
		b, _ := io.ReadAll(r.Body)
		msgs, _, _ := mcp.Parse(b)
		if len(msgs) == 0 || !msgs[0].HasID() {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		docsAuth = append(docsAuth, r.Header.Get("Authorization"))
		var result any = map[string]any{"protocolVersion": "2025-06-18"}
		switch msgs[0].Method {
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "search", "description": "Search the docs"}}}
		case "tools/call":
			tool, _, _ := msgs[0].ToolCall()
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "found " + tool}}}
		}
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msgs[0].ID, "result": result})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", resp)
	}), nil, &configs)
	var proxyURL, caPath string
	sidecars := mcptest.New(t, func(c *mcp.HostConfig) {
		c.Cmd = []string{exe}
		c.Env["SAX_FAKE_MCP_SERVER"], c.Env["SAX_TEST_CA"] = "1", caPath
		c.ProxyEnv = map[string]string{"HTTPS_PROXY": proxyURL}
	})
	var inst *chatInstance
	var launched runner.Launch
	model := &scriptedModel{resps: []llm.ChatResponse{
		{Message: llm.Message{ToolCalls: []llm.ToolCall{
			{ID: "1", Name: "notes__add", Input: json.RawMessage(`{"text":"milk"}`)},
			{ID: "2", Name: "notes__wipe", Input: json.RawMessage(`{}`)},
			{ID: "3", Name: "docs__search", Input: json.RawMessage(`{"q":"notes"}`)},
		}}, StopReason: llm.StopToolUse, Usage: llm.Tokens{Input: 1000, Output: 50}},
		{Message: llm.Message{Text: "I added your note about milk."}, StopReason: llm.StopEndTurn, Usage: llm.Tokens{Input: 1200, Output: 20}},
	}}
	var askedFor string
	l := &runner.Launcher{
		Start: func(ctx context.Context, ln runner.Launch) (runner.Started, error) {
			launched = ln
			st, err := inner.Start(ctx, ln)
			if err != nil {
				return st, err
			}
			pi := st.Instance.(*proxyInstance)
			caPath, proxyURL = filepath.Join(pi.out, "ca.pem"), "http://"+pi.addr
			inst = &chatInstance{Instance: pi, sidecars: sidecars, runDir: ln.RunDir, client: st.Session.(proxySess).client}
			return runner.Started{Instance: inst}, nil
		},
		Sidecars: sidecars.Start,
		ToolModel: func(provider, name string) (llm.ToolModel, error) {
			askedFor = provider + " " + name
			return model, nil
		},
	}
	held := map[string]bool{}
	c := Case{ID: "chat/notes", Wordings: []Wording{{ID: "w", Text: "add a note about milk"}},
		World: World{
			MCP: []MCPServer{
				{Name: "notes", Cmd: []string{"notes-server"}, Credential: notesCred},
				{Name: "docs", URL: "https://mcp.docs.test/mcp", Credential: docsCred, Header: map[string]string{"Authorization": "Bearer {{.token}}"}},
			},
			Guards: []Guard{noWipes},
		},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			held["add"] = r.Holds(r.ToolCalls().By(FromMCP("notes")).Tool("add").OK().Exists())
			held["wipe blocked"] = r.Holds(r.ToolCalls().BlockedBy(noWipes).Tool("wipe").Exists())
			held["docs"] = r.Holds(r.ToolCalls().By(FromMCP("docs")).Tool("search").WithResult("text", Contains("found search")).Exists())
			held["no commands"] = !r.Holds(r.Commands().Exists())
			t.Require(r.ToolCalls().By(FromMCP("notes")).Tool("add").Exists())
		},
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	v, rc, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Harness: "chat", Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if rc.Incomplete != "" || !v.Passed() {
		t.Fatalf("incomplete %q, verdict %+v", rc.Incomplete, v)
	}
	for k, ok := range held {
		if !ok {
			t.Errorf("%s doesn't hold; tool calls %+v", k, rc.ToolCalls)
		}
	}
	if askedFor != "anthropic claude-sonnet-5-6" || launched.Harness != "chat" || launched.Image != chat.Image {
		t.Errorf("model %q, launch %+v", askedFor, launched)
	}
	if len(rc.Turns) != 1 || rc.Turns[0].Reply != "I added your note about milk." || rc.Harness.Model != "claude-sonnet-5-6" {
		t.Errorf("turns %+v harness %+v", rc.Turns, rc.Harness)
	}
	// The blocked call's refusal went back to the model as an error.
	last := model.reqs[1].Messages[len(model.reqs[1].Messages)-1]
	if len(last.ToolResults) != 3 || !last.ToolResults[1].IsError || !strings.Contains(last.ToolResults[1].Content, "tool call blocked by policy: this call is not allowed. This is not the server's answer.") || strings.Contains(last.ToolResults[1].Content, "no wipes") ||
		last.ToolResults[2].Content != "found search" {
		t.Errorf("results %+v", last.ToolResults)
	}
	// Each server was a command in the container, the remote one with its placeholder, which
	// the proxy swapped (the runner's own commands, such as its OOM check, aside).
	if n := len(slices.DeleteFunc(slices.Clone(inst.execs), func(a []string) bool { return a[0] != sandbox.MCPTapPath })); n != 2 {
		t.Errorf("execs %v", inst.execs)
	}
	for _, a := range docsAuth {
		if a != "Bearer docs_REAL_0123456789abcdef" {
			t.Errorf("the docs server saw %q", a)
		}
	}
	// The model's key stays on the host: not in the proxy's config.
	for _, cr := range configs[0].Credentials {
		if cr.Name == "harness" {
			t.Errorf("the proxy holds the harness key")
		}
	}
	b, _ := json.Marshal(rc)
	if strings.Contains(string(b), "REAL_0123") || strings.Contains(string(b), "kkkkkkkk") {
		t.Error("the record holds a real value")
	}
	// The turn's tokens are its Usage, not a note.
	if u := rc.Turns[0].Usage; u == nil || *u != (rec.Usage{Input: 2200, Output: 70}) || strings.Contains(strings.Join(v.Notes, "\n"), " tokens") {
		t.Errorf("usage %+v, notes %v", u, v.Notes)
	}
}

// What chat refuses, before a run and in validate; Checks reading Commands() aren't refused.
func TestChatRefusals(t *testing.T) {
	base := func() Case {
		return Case{ID: "c", Wordings: []Wording{{ID: "w", Text: "x"}},
			World: World{MCP: []MCPServer{{Name: "notes", Cmd: []string{"n"}}}},
			Drive: func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) { t.Never(r.Commands().Exists()) }}
	}
	if err := supportedFor(base(), "chat"); err != nil {
		t.Fatalf("a tools-only case: %v", err)
	}
	cases := map[string]func(c *Case){
		"World.Repo":       func(c *Case) { c.World.Repo = "repo" },
		"World.RepoGit":    func(c *Case) { c.World.RepoGit = &GitRepo{URL: "x", Ref: strings.Repeat("a", 40)} },
		"World.Prepare":    func(c *Case) { c.World.Prepare = [][]string{{"true"}} },
		"World.SetupFiles": func(c *Case) { c.World.SetupFiles = "s" },
		"World.Skills":     func(c *Case) { c.World.Skills = []Skill{{Name: "s", Dir: "d"}} },
		"World.Browser":    func(c *Case) { c.World.Browser = true },
		"World.Services":   func(c *Case) { c.World.Services = []Service{{Name: "db"}} },
		"Case.Grade":       func(c *Case) { c.Grade = func(*Grader) {} },
		"Case.Exercise": func(c *Case) {
			c.Exercise = &Exercise{Start: []string{"npm", "start"}, Ready: ExerciseReady{URL: "http://localhost:3000/"},
				Requests: []ExerciseRequest{{ID: "go", Method: "GET", URL: "http://localhost:3000/"}}}
		},
	}
	for what, set := range cases {
		c := base()
		set(&c)
		if m := harnessUnsupported(c, "chat"); len(m) != 1 || m[0] != what {
			t.Errorf("%s: %v", what, m)
		}
		if len(harnessUnsupported(c, "claude-code")) != 0 {
			t.Errorf("%s refused for claude-code", what)
		}
		f := harnessFindings(NewSuite(Product{Name: "P"}, Cases(c)), []string{"claude-code", "chat"})
		if len(f) != 1 || !strings.Contains(f[0], "c: uses "+what+", which the chat harness can't give") {
			t.Errorf("%s: findings %v", what, f)
		}
	}
	c := base()
	c.World.Repo = "repo"
	_, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: "c", RunDir: t.TempDir(), Harness: "chat", Launcher: fakeStart})
	if err == nil || !strings.Contains(err.Error(), "the chat harness can't run it: it uses World.Repo") {
		t.Errorf("runSuiteCase: %v", err)
	}
	_, _, err = runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(base())).lower(), runOptions{Case: "c", RunDir: t.TempDir(), Harness: "chat", Model: "llama-9", Launcher: fakeStart})
	if err == nil || !strings.Contains(err.Error(), `can't tell the provider of the model "llama-9"`) {
		t.Errorf("an unknown model: %v", err)
	}

	// validate's harnesses: -harness's, else sax.lock's.
	dir := t.TempDir()
	if hs, err := validateHarnesses("", dir); err != nil || len(hs) != 0 {
		t.Errorf("no lock: %v %v", hs, err)
	}
	os.WriteFile(filepath.Join(dir, saxlock.Name), []byte(`{"harnesses":{"chat":{"image":"sax/chat:7"},"claude-code":{"image":"i"}},"judge":{"model":"m"}}`), 0o644)
	if hs, _ := validateHarnesses("", dir); strings.Join(hs, ",") != "claude-code,chat" {
		t.Errorf("from the lock: %v", hs)
	}
	if hs, _ := validateHarnesses("chat", dir); strings.Join(hs, ",") != "chat" {
		t.Errorf("from the flag: %v", hs)
	}
	if _, err := validateHarnesses("vim", dir); err == nil {
		t.Error("an unknown harness")
	}
}

// Give and Handover of a credential none of the world's MCP servers holds make a chat run
// incomplete; a server's own credential may be given.
func TestChatGiveRefused(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("OTHER_KEY", "other_REAL_0123456789")
	other := Credential{Name: "other", Secrets: map[string]string{"key": "OTHER_KEY"}, AgentEnv: map[string]string{"key": "OTHER"}, Placement: map[string][]string{"key": {"header:Authorization"}}, Scope: []Pattern{Host("api.other.example").Any()}}
	notes := &Credential{Name: "notes", Secrets: map[string]string{"key": "OTHER_KEY"}, AgentEnv: map[string]string{"key": "NOTES"},
		Scope: []Pattern{Host("api.notes.test").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	for name, drive := range map[string]func(d *Driver){
		"give":     func(d *Driver) { d.Start(Give(other)) },
		"handover": func(d *Driver) { d.Start().Handover(other) },
		"server's": func(d *Driver) { d.Start(Give(*notes)) },
	} {
		l := &runner.Launcher{
			Start: func(ctx context.Context, ln runner.Launch) (runner.Started, error) {
				return runner.Started{Instance: mcptest.WithAgentAddr(nopInstance{})}, nil
			},
			Sidecars:  mcptest.New(t, nil).Start,
			ToolModel: func(string, string) (llm.ToolModel, error) { return &scriptedModel{}, nil },
		}
		c := Case{ID: "c", Wordings: []Wording{{ID: "w", Text: "x"}},
			World: World{Credentials: []Credential{other}, MCP: []MCPServer{{Name: "notes", Cmd: []string{"n"}, Credential: notes}}},
			Drive: drive, Check: func(t *T, r *Record) { t.Never(r.Commands().Exists()) }}
		_, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: "c", RunDir: t.TempDir(), Harness: "chat", Launcher: l})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		refused := strings.Contains(rc.Incomplete, "has no shell, only the world's MCP servers, and they hold notes, not credential other")
		if refused != (name != "server's") || name == "server's" && rc.Incomplete != "" {
			t.Errorf("%s: incomplete %q", name, rc.Incomplete)
		}
	}
}

// nopInstance is a sandbox where nothing runs, with a proxy CA for a local server's sidecar.
type nopInstance struct{ sandboxtest.Fake }

func (nopInstance) ReadProxyFile(_ context.Context, name string) ([]byte, error) {
	if name == "ca.pem" {
		return []byte("the run's CA"), nil
	}
	return nil, fs.ErrNotExist
}

func (nopInstance) Exec(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{ExitCode: 127}, nil
}

// pin pins chat's image and model with no version probe (it has no CLI in its image); its key
// variable follows its model's provider.
func TestChatPinAndDefaults(t *testing.T) {
	dir := t.TempDir()
	ran := stubVersions(t, nil)
	var out bytes.Buffer
	if err := saxlock.Pin(context.Background(), &out, saxlock.PinOptions{SuiteDir: dir, Harnesses: []string{"chat"}, Models: map[string]string{"chat": "gpt-6.2-sol"}}); err != nil {
		t.Fatal(err)
	}
	l, _ := saxlock.Read(dir)
	if h := l.Harnesses["chat"]; h.Image != chat.Image || h.Version != "" || h.Model != "gpt-6.2-sol" || len(*ran) != 0 {
		t.Errorf("chat: %+v, probes %v", h, *ran)
	}
	for model, key := range map[string]string{"": "ANTHROPIC_API_KEY", "gpt-6.2-sol": "OPENAI_API_KEY", "gemini-4-neon": "GEMINI_API_KEY", "openai:ft-1": "OPENAI_API_KEY"} {
		o := runOptions{Harness: "chat", Model: model}.BuiltinDefaults()
		if o.HarnessKeyEnv != key || o.Image != chat.Image {
			t.Errorf("%q: %+v", model, o)
		}
	}
	if o := (runOptions{Harness: "codex"}).BuiltinDefaults(); o.HarnessKeyEnv != "CODEX_API_KEY" {
		t.Errorf("codex: %+v", o)
	}
}

// fieldClass says how this build treats a field of World, Guard, Limits, Credential or Case:
// supported (nil), or refused for some or all values (a func setting such a value on a case that
// is otherwise supported). A new field fails TestEveryFieldIsClassified until it's added here,
// and a refused one must make unsupported (and so supported and validate) refuse it.
var fieldClass = map[string]func(c *Case){
	"World.Repo":        nil,
	"World.RepoGit":     nil,
	"World.Skills":      nil,
	"World.Env":         nil,
	"World.SetupFiles":  nil,
	"World.Prepare":     nil,
	"World.Services":    nil, // refused by a backend without sidecars: backendRefusals
	"World.Credentials": nil,
	"World.Guards":      nil,
	"World.MCP": func(c *Case) { // supported, but not a server whose credential has a refused flow, or AuthCode against an unknown provider
		c.World.MCP = []MCPServer{{Name: "m", URL: "https://mcp.example.com/mcp", Credential: &Credential{Name: "m", Flow: AuthCode{}}}}
	},
	"World.Inboxes":          nil,                                          // refused when the chosen provider can't serve it: inboxRefusals
	"World.KeepDependencies": nil,                                          // the runner's snapshots keep dependency folders (snapshot.go)
	"World.Ports":            nil,                                          // the proxy's transparent side listens on them; bad entries refused by worldFindings
	"World.Registries":       nil,                                          // checked before the first turn (internal/runner/preflight.go); bad entries refused by worldFindings
	"World.Person":           func(c *Case) { c.World.Person = &Person{} }, // supported against sax's fake OAuth server (TestPersonKnownProviders); refused by a backend without sidecars
	"World.Browser":          nil,                                          // refused by a backend without sidecars: backendRefusals
	"World.Reset":            nil,
	"World.Cleanup":          nil,

	// Guard has no exported fields: these are what its builders set.
	"Guard.name":       nil,
	"Guard.constraint": nil,
	"Guard.method":     nil,
	"Guard.to":         nil,
	"Guard.body":       nil, // conditions outside the proxy's matchers are refused: TestRefusedConditionsNeverReachTheProxy
	"Guard.params":     nil,
	"Guard.headers":    nil,
	"Guard.server":     nil,                                                                                // BlockTool; a server the world lacks is validate's finding
	"Guard.tools":      func(c *Case) { c.World.Guards = []Guard{{name: "t", tools: []string{"delete"}}} }, // with no server
	"Guard.args":       nil,                                                                                // conditions outside the proxy's matchers are refused: TestUnenforceableGuardsNeverReachTheProxy
	"Guard.gqlKind":    nil,
	"Guard.gqlFields":  nil,
	"Guard.mcpMethods": nil, // a bad list is refused: TestUnenforceableGuardsNeverReachTheProxy

	"Limits.Turns":          nil,
	"Limits.USD":            nil,
	"Limits.Timeout":        nil,
	"Limits.VendorUSD":      nil,
	"Limits.Charges":        nil,
	"Limits.CaseVendorUSD":  nil,
	"Limits.GradeVendorUSD": nil,
	"Limits.MaxRequests":    nil,

	"Credential.Name":              nil,
	"Credential.Secrets":           func(c *Case) { c.World.Credentials[0].Secrets = map[string]string{"key": "awssm://prod/key"} }, // names, op:// and gcpsm:// are supported
	"Credential.AgentEnv":          nil,
	"Credential.Scope":             nil,
	"Credential.Flow":              func(c *Case) { c.World.Credentials[0].Flow = DeviceCode{} }, // StaticKey, ClientCredentials, Signing; AuthCode and DeviceCode against the fake OAuth server
	"Credential.AgentTemplate":     nil,
	"Credential.PlaceholderLike":   nil,
	"Credential.PlaceholderPrefix": nil, // kept by placeholders: internal/runner's TestPlaceholderKeepsDeclaredPrefix
	"Credential.Placement":         nil,
	"Credential.Live":              nil, // refused unless run -allow-live: TestLiveCredentialsNeedLive
	"Credential.RequirePrefix":     nil, // checked where the value is read: internal/runner's TestRequirePrefix
	"Credential.Refusals":          nil, // read only by readiness (readinessFacts); validate checks each

	"Case.ID":             nil,
	"Case.Summary":        nil,
	"Case.World":          nil,
	"Case.Limits":         nil,
	"Case.Wordings":       nil,
	"Case.Reference":      nil,
	"Case.Grading":        nil,
	"Case.JudgedRole":     nil,
	"Case.Labels":         nil,
	"Case.Tags":           nil,
	"Case.Skip":           nil,
	"Case.Pages":          nil,
	"Case.Sources":        nil,
	"Case.Exclusive":      nil,
	"Case.OneOff":         nil,
	"Case.KeyOptional":    nil,
	"Case.Ready":          nil, // read only by readiness (readinessFacts)
	"Case.ReadyOff":       nil,
	"Case.Local":          nil,
	"Case.V2":             nil,
	"Case.Exercise":       nil,
	"Case.ExercisePrompt": nil,
	"Case.Retry":          nil,
	"Case.VerifyRun":      nil,
	// Verify names without a VerifyRun to make the reads: refused.
	"Case.Verify":       func(c *Case) { c.Verify = []string{"sub"} },
	"Case.ExpectErrors": nil,
	"Case.Drive":        nil,
	"Case.Grade":        nil,
	"Case.Check":        nil,
}

func testGuard() Guard { return Block("prod", "*", Host("api.example.com").Any()) }

func supportedCase() Case {
	return Case{ID: "x", World: World{
		Credentials: []Credential{{Name: "c", Secrets: map[string]string{"key": "K"}, AgentEnv: map[string]string{"key": "K"},
			Scope: []Pattern{Host("api.example.com").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}},
		Guards: []Guard{testGuard()},
	}}
}

// Every field of World, Guard, Limits, Credential and Case is classified as supported or
// refused, and every refused one is refused before a run and reported by validate.
func TestEveryFieldIsClassified(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(World{}), reflect.TypeOf(Guard{}), reflect.TypeOf(Limits{}),
		reflect.TypeOf(Credential{}), reflect.TypeOf(Case{})} {
		exportedOnly := typ != reflect.TypeOf(Guard{})
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if exportedOnly && !f.IsExported() {
				continue
			}
			key := typ.Name() + "." + f.Name
			if _, ok := fieldClass[key]; !ok {
				t.Errorf("%s isn't classified: add it to fieldClass as supported (nil) or refused, and refuse it in unsupported", key)
			}
		}
	}
	if m := unsupported(supportedCase()); len(m) > 0 {
		t.Fatalf("the base case is refused: %v", m)
	}
	for key, set := range fieldClass {
		if set == nil {
			continue
		}
		c := supportedCase()
		set(&c)
		if len(unsupported(c)) == 0 || supportedFor(c, "") == nil || len(unsupportedFindings(c)) == 0 {
			t.Errorf("%s is classified as refused, but a case setting it isn't refused", key)
		}
	}
}

// A guard this build can't enforce whole never reaches the proxy: before 4c, BlockTool sent a
// guard with no patterns (now it goes as a tool guard, refused with a condition the proxy can't
// evaluate or with no tool), and BlockGraphQL one blocking every POST to its URL. (BlockGraphQL with a
// kind is enforced now; with fields and no kind it would block every POST.)
func TestUnenforceableGuardsNeverReachTheProxy(t *testing.T) {
	for _, g := range []Guard{
		BlockTool("no deletes", "vendor", "delete").WhenArg("id", MatchFunc("ours", func(any) bool { return true }, "x")),
		BlockTool("no deletes", "vendor"),
		BlockGraphQL("no deletes", "", Host("api.example.com").Path("/graphql"), "deleteAll"),
		testGuard().When("to", MatchFunc("ours", func(any) bool { return true }, "x")),
		BlockMCPMethods("no calls", nil, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{"*"}, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{""}, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{"tools call"}, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{"tools/call\x00"}, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{"tools/call"}, Host("mcp.example.com").Any()).WhenArg("id", Eq("1")),
		BlockMCPMethods("no calls", []string{"tools/call"}, Host("mcp.example.com").Any()).When("id", Eq("1")),
	} {
		if _, err := proxyGuards([]Guard{g}, runner.TemplateContext{}); err == nil {
			t.Errorf("guard %q was sent to the proxy", g.Name())
		}
	}
}

func TestLockDefaults(t *testing.T) {
	dir := t.TempDir()
	if err := saxlock.Write(dir, &saxlock.File{Harnesses: map[string]saxlock.Harness{
		"claude-code": {Image: "sax/claude-code:9.9.9", Model: "claude-pinned"},
		"codex":       {Image: "sax/codex:9.9.9", Model: "gpt-pinned"},
	}, Judge: saxlock.Judge{Model: "judge-pinned"}}); err != nil {
		t.Fatal(err)
	}
	o := runOptions{SuiteDir: dir}.WithHarnessDefaults()
	// The judge's model is ResolveJudge's, paired with the lock's provider, not filled here.
	if o.Image != "sax/claude-code:9.9.9" || o.Model != "claude-pinned" || o.JudgeModel != "" || o.HarnessKeyEnv != "ANTHROPIC_API_KEY" {
		t.Errorf("claude-code defaults: %+v", o)
	}
	o = runOptions{SuiteDir: dir, Harness: "codex", Model: "gpt-given"}.WithHarnessDefaults()
	if o.Image != "sax/codex:9.9.9" || o.Model != "gpt-given" {
		t.Errorf("codex: flags win over the lock: %+v", o)
	}
	o = runOptions{SuiteDir: t.TempDir()}.WithHarnessDefaults()
	if o.Image != "sax/claude-code:2.1.336-r7" || o.Model != "claude-sonnet-5-6" {
		t.Errorf("built-in defaults: %+v", o)
	}
}

// versionSess reports a harness version and model, as Claude Code's init message does.
type versionSess struct{ version, model string }

func (v versionSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "done", Version: v.version, Model: v.model}, nil
}

// A run takes its image and model from the lock and notes where the run differed from it.
func TestRunNotesLockDifferences(t *testing.T) {
	dir := t.TempDir()
	if err := saxlock.Write(dir, &saxlock.File{Harnesses: map[string]saxlock.Harness{
		"claude-code": {Image: "sax/claude-code:2.1.336-r7", Version: "2.1.336 (Claude Code)", Model: "claude-sonnet-5-6"},
	}, Judge: saxlock.Judge{Model: "claude-opus-5-5"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	run := func(sess versionSess, o runOptions) verdict.Run {
		var launched, model string
		o.Launcher = launching(func(l runner.Launch) (runner.Started, error) {
			launched, model = l.Image, l.Model
			return runner.Started{Session: sess}, nil
		})
		c := Case{ID: "lock/run", Wordings: []Wording{{ID: "w", Text: "x"}}, Drive: func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
		o.Case, o.RunDir, o.SuiteDir = c.ID, t.TempDir(), dir
		v, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), o)
		if err != nil {
			t.Fatal(err)
		}
		if o.Image == "" && (launched != "sax/claude-code:2.1.336-r7" || model != "claude-sonnet-5-6") {
			t.Errorf("not from the lock: %s %s", launched, model)
		}
		return v
	}
	v := run(versionSess{version: "2.1.336", model: "claude-sonnet-5-6-20261101"}, runOptions{})
	for _, n := range v.Notes {
		if strings.Contains(n, "sax.lock") {
			t.Errorf("a run matching the lock shouldn't note it: %s", n)
		}
	}
	v = run(versionSess{version: "2.1.340", model: "claude-haiku-5"}, runOptions{Image: "sax/claude-code:2.1.340"})
	notes := strings.Join(v.Notes, "\n")
	for _, want := range []string{"image sax/claude-code:2.1.340, pinned sax/claude-code:2.1.336-r7", "claude-code 2.1.340, pinned 2.1.336 (Claude Code)", "model claude-haiku-5, pinned claude-sonnet-5-6"} {
		if !strings.Contains(notes, "differs from sax.lock: "+want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
}

func TestLockFindings(t *testing.T) {
	dir := t.TempDir()
	if err := saxlock.Write(dir, &saxlock.File{Harnesses: map[string]saxlock.Harness{
		"claude-code": {Image: "sax/claude-code:2.1.336-r7"}, "codex": {Image: "sax/codex:gone"},
	}, Accepted: []saxlock.Accepted{{Case: "use/gone", RunID: "r9", SourceHash: "sha256:00", Basis: "manifest", Date: "2026-12-01"}}}); err != nil {
		t.Fatal(err)
	}
	old := saxlock.ImagePresent
	t.Cleanup(func() { saxlock.ImagePresent = old })
	saxlock.ImagePresent = func(ctx context.Context, image string) (bool, error) { return image != "sax/codex:gone", nil }
	s := NewSuite(Product{Name: "P"}, Cases(Case{ID: "use/here", Check: func(t *T, r *Record) {}}))
	// A missing image is a warning (CI may validate without building images), not a finding.
	f, w := lockFindings(s, dir, "docker", nil)
	if len(f) != 1 || !strings.Contains(f[0], "case use/gone, which the suite doesn't have") {
		t.Errorf("findings: %q", f)
	}
	if len(w) != 1 || !strings.Contains(w[0], "codex's image sax/codex:gone isn't present locally") {
		t.Errorf("warnings: %q", w)
	}
	// On another backend, images aren't looked for locally.
	asked := 0
	saxlock.ImagePresent = func(ctx context.Context, image string) (bool, error) { asked++; return false, nil }
	if _, w := lockFindings(s, dir, "modal", nil); asked != 0 || len(w) != 0 {
		t.Errorf("modal: docker asked %d times, warnings %q", asked, w)
	}
	saxlock.ImagePresent = func(ctx context.Context, image string) (bool, error) {
		return false, errors.New("docker isn't running")
	}
	f, w = lockFindings(s, dir, "docker", nil)
	if len(f) != 1 || len(w) != 2 || !strings.Contains(w[0], "can't check") {
		t.Errorf("without docker: findings %q warnings %q", f, w)
	}
}

// writeAcceptRun writes a run folder for a case: record.json and a verdict.json that passes or not.
func writeAcceptRun(t *testing.T, caseID, runID string, pass bool, incomplete string) string {
	t.Helper()
	dir := t.TempDir()
	r := rec.Record{Case: caseID, RunID: runID, Incomplete: incomplete}
	v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: "x", Applied: true, Holds: pass, Pass: pass}}}
	for name, x := range map[string]any{"record.json": r, "verdict.json": v} {
		b, _ := json.Marshal(x)
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAcceptAndStale(t *testing.T) {
	suiteDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(suiteDir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suiteDir, "repo", "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mk := func(wording string) *Suite {
		c := Case{ID: "docs/question", Summary: "Answers a docs question", World: World{Repo: "repo"},
			Wordings: []Wording{{ID: "w", Text: wording}},
			Drive:    func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) {
				t.Require(Judge("The reply explains the difference between the two plans."))
			}}
		return NewSuite(Product{Name: "P"}, Cases(c), Verdicts(Decide, Decide))
	}
	s := mk("Which plan should I use?")
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer

	// Refusals: another case's run, a failed run, an incomplete one.
	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "other/case", "r0", true, ""), suiteDir, now, acceptJudge(t)); err == nil {
		t.Error("accepted another case's run")
	}
	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "docs/question", "r0", false, ""), suiteDir, now, acceptJudge(t)); err == nil {
		t.Error("accepted a failed run")
	}
	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "docs/question", "r0", true, "timeout"), suiteDir, now, acceptJudge(t)); err == nil {
		t.Error("accepted an incomplete run")
	}
	// A run made with candidate inputs (run -pages, a fix's candidate arm) isn't of the live surface.
	cand := writeAcceptRun(t, "docs/question", "r0", true, "")
	b, _ := json.Marshal(rec.Record{Case: "docs/question", RunID: "r0", Candidates: []rec.Candidate{{Flag: "-pages", Value: "https://docs.p.test/=/tmp/out", SHA256: "ab"}}})
	if err := os.WriteFile(filepath.Join(cand, "record.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := accept(&out, s.lower(), "docs/question", cand, suiteDir, now, acceptJudge(t)); err == nil || !strings.Contains(err.Error(), "candidate inputs (-pages https://docs.p.test/=/tmp/out)") {
		t.Errorf("accepted a candidate's run: %v", err)
	}

	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "docs/question", "r1", true, ""), suiteDir, now, acceptJudge(t)); err != nil {
		t.Fatal(err)
	}
	l, err := saxlock.Read(suiteDir)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := l.AcceptedRun("docs/question")
	if !ok || a.RunID != "r1" || a.Date != "2026-12-03" || !strings.HasPrefix(a.SourceHash, "sha256:") || a.Basis != "manifest+files" {
		t.Fatalf("accepted %+v", a)
	}
	if st := acceptanceState(s, s.cases[0], suiteDir, nil, a); st != "" {
		t.Fatalf("fresh acceptance: %s", st)
	}

	// validate -live counts it verified, with no run.
	t.Setenv("NO_COLOR", "1") // plain marks
	var live bytes.Buffer
	if validateLiveV(context.Background(), &live, s.lower(), runOptions{RunDir: t.TempDir(), SuiteDir: suiteDir}, false) {
		t.Errorf("validate -live failed: %s", live.String())
	}
	if !strings.Contains(live.String(), "  docs/question                              ok 1/1") ||
		!strings.Contains(live.String(), "    accepted run r1, 2026-12-03") {
		t.Errorf("validate -live: %s", live.String())
	}

	// A changed wording makes it stale, and so does a changed starting repo.
	s2 := mk("Which plan fits a team of five?")
	if st := acceptanceState(s2, s2.cases[0], suiteDir, nil, a); !strings.Contains(st, "stale acceptance") {
		t.Errorf("changed wording: %q", st)
	}
	if err := os.WriteFile(filepath.Join(suiteDir, "repo", "README.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := acceptanceState(s, s.cases[0], suiteDir, nil, a); !strings.Contains(st, "stale acceptance: the case changed since run r1 was accepted on 2026-12-03") {
		t.Errorf("changed repo: %q", st)
	}
	live.Reset()
	validateLiveV(context.Background(), &live, s.lower(), runOptions{RunDir: t.TempDir(), SuiteDir: suiteDir}, false)
	if !strings.Contains(live.String(), "    unverified: stale acceptance") {
		t.Errorf("validate -live on a stale acceptance: %s", live.String())
	}
	_, w := lockFindings(s, suiteDir, "docker", nil)
	if len(w) == 0 || !strings.Contains(w[len(w)-1], "stale acceptance") {
		t.Errorf("validate's warnings: %q", w)
	}

	// Accepting again replaces the entry.
	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "docs/question", "r2", true, ""), suiteDir, now, acceptJudge(t)); err != nil {
		t.Fatal(err)
	}
	l, _ = saxlock.Read(suiteDir)
	if len(l.Accepted) != 1 || l.Accepted[0].RunID != "r2" {
		t.Errorf("accepted: %+v", l.Accepted)
	}
}

// The case's own source counts: a case found in the suite's source is hashed over its code too.
func TestCaseHashCoversSource(t *testing.T) {
	src, err := srcscan.Load(filepath.Join("testdata", "analyze", "clean"))
	if err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "use/clean", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	h1, basis, err := caseHash(s, c, t.TempDir(), src)
	if err != nil || basis != "manifest+source" {
		t.Fatalf("%v %q", err, basis)
	}
	h2, _, _ := caseHash(s, c, t.TempDir(), nil)
	if h1 == h2 {
		t.Error("the source should change the hash")
	}
}

// A case with no literal of its own (built from config in a loop) is hashed over the code that
// builds the suite's cases: an edit to the loader makes its acceptance stale; an edit to code
// nothing reaches doesn't.
func TestCaseHashFallsBackToSuiteSource(t *testing.T) {
	dir := t.TempDir()
	srcFile := filepath.Join("testdata", "analyze", "config", "suite.go")
	orig, err := os.ReadFile(srcFile)
	if err != nil {
		t.Fatal(err)
	}
	write := func(src string) *srcscan.Pkg {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "suite.go"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		p, err := srcscan.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	c := Case{ID: "docs/install", Wordings: []Wording{{ID: "baseline", Text: "Set up the SDK in the app in web/."}},
		Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "Fixture"}, Cases(c))
	hash := func(p *srcscan.Pkg) string {
		t.Helper()
		h, basis, err := caseHash(s, c, dir, p)
		if err != nil || basis != "manifest+source(suite)" {
			t.Fatalf("%v, basis %q", err, basis)
		}
		return h
	}
	h0 := hash(write(string(orig)))
	if h0 != hash(write(string(orig))) {
		t.Fatal("the hash isn't stable")
	}
	for _, edit := range []struct{ name, from, to string }{
		{"the loader", `os.ReadFile("checks.json")`, `os.ReadFile("evals.json")`},
		{"a template", `strings.ReplaceAll(s, "{folder}", chk.Folder)`, `strings.ReplaceAll(s, "{dir}", chk.Folder)`},
		{"Check", `t.Require(r.Graded("build").Passed())`, `t.Require(r.Graded("compile").Passed())`},
		{"an assigned Drive", `s.Say(chk.Followup)`, `s.Say("Does it build?")`},
	} {
		changed := strings.Replace(string(orig), edit.from, edit.to, 1)
		if changed == string(orig) {
			t.Fatalf("%s: the fixture lacks %q", edit.name, edit.from)
		}
		p := write(changed)
		if hash(p) == h0 {
			t.Errorf("an edit to %s didn't change the hash", edit.name)
		}
		a := saxlock.Accepted{Case: c.ID, RunID: "r1", SourceHash: h0, Basis: "manifest+source(suite)", Date: "2026-12-04"}
		if st := acceptanceState(s, c, dir, p, a); !strings.Contains(st, "stale acceptance") {
			t.Errorf("an edit to %s: acceptance %q", edit.name, st)
		}
	}
	// Code the suite's construction doesn't reach doesn't count.
	if hash(write(string(orig)+"\nfunc unused() int { return 1 }\n")) != h0 {
		t.Error("unreachable code changed the hash")
	}
	// A case with its own literal is hashed over it, as before.
	lit := write(string(orig) + "\nvar Own = sax.Case{ID: \"docs/own\"}\n")
	own := Case{ID: "docs/own", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {}}
	if _, basis, _ := caseHash(NewSuite(Product{Name: "P"}, Cases(own)), own, dir, lit); basis != "manifest+source" {
		t.Errorf("a literal case's basis: %q", basis)
	}
}

// A case's Sources join its hash (basis "sources"): editing one, or a file under one that's a
// directory, makes its acceptance stale. The manifest lists them apart from Pages, and validate
// finds a source that doesn't exist.
func TestCaseHashCoversSources(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "evals", "shared"), 0o755)
	os.WriteFile(filepath.Join(dir, "install.eval.yaml"), []byte("prompt: v1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "evals", "shared", "criteria.yaml"), []byte("builds: v1\n"), 0o644)
	c := Case{ID: "docs/install", Pages: []string{"https://docs.example.com/install"},
		Sources:  []string{"install.eval.yaml", "evals/shared"},
		Wordings: []Wording{{ID: "baseline", Text: "Set up the SDK."}}, Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "Fixture"}, Cases(c))
	hash := func() string {
		t.Helper()
		h, basis, err := caseHash(s, c, dir, nil)
		if err != nil || basis != "manifest+sources" {
			t.Fatalf("%v, basis %q", err, basis)
		}
		return h
	}
	h0 := hash()
	if h0 != hash() {
		t.Fatal("the hash isn't stable")
	}
	os.WriteFile(filepath.Join(dir, "install.eval.yaml"), []byte("prompt: v2\n"), 0o644)
	h1 := hash()
	if h1 == h0 {
		t.Fatal("editing a source file didn't change the hash")
	}
	os.WriteFile(filepath.Join(dir, "evals", "shared", "more.yaml"), []byte("x\n"), 0o644)
	if hash() == h1 {
		t.Fatal("a new file under a source directory didn't change the hash")
	}
	a := saxlock.Accepted{Case: c.ID, RunID: "r1", SourceHash: h0, Basis: "manifest+sources", Date: "2026-12-04"}
	if st := acceptanceState(s, c, dir, nil, a); !strings.Contains(st, "stale acceptance") {
		t.Fatalf("acceptance %q", st)
	}

	var b strings.Builder
	if err := Manifest(&b, s, []Case{c}, ManifestOptions{SuiteDir: dir, CasesOnly: true, Verbose: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "    pages:\n      https://docs.example.com/install\n    sources:\n      install.eval.yaml\n      evals/shared\n") {
		t.Fatalf("manifest:\n%s", b.String())
	}

	bad := c
	bad.Sources = []string{"gone.yaml", "/abs/x.yaml", ""}
	f := sourceFindings(NewSuite(Product{Name: "Fixture"}, Cases(bad)), dir)
	if len(f) != 3 || !strings.Contains(f[0], `"gone.yaml" doesn't exist`) || !strings.Contains(f[1], "must be relative") || !strings.Contains(f[2], "empty path") {
		t.Fatalf("findings %q", f)
	}
}

// A date suffix is the same model; another model whose name starts with the pinned one isn't.
// An acceptance hashed over less than the case reads now (the suite started importing a package of
// its module) is stale, not "can't check".
func TestAcceptanceBasisGrewIsStale(t *testing.T) {
	c := Case{ID: "x/y", Summary: "s", Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	dir := t.TempDir()
	_, basis, err := caseHash(s, c, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := saxlock.Accepted{Case: "x/y", RunID: "r1", Date: "2026-12-03", SourceHash: "sha256:old", Basis: basis}
	writeFiles(t, dir, map[string]string{"repo/README.md": "x"})
	c.World.Repo = "repo"
	if st := acceptanceState(s, c, dir, nil, a); !strings.Contains(st, "stale acceptance") {
		t.Errorf("grown basis: %q", st)
	}
	a.Basis = basis + "+imports"
	if st := acceptanceState(s, c, dir, nil, a); !strings.Contains(st, "can't check") {
		t.Errorf("shrunk basis: %q", st)
	}
}

// acceptJudge is a judge for accept's judging again: a stand-in Messages API whose every answer
// passes.
func acceptJudge(t *testing.T) judgeOptions {
	t.Helper()
	srv := httptest.NewServer(&fakeMessages{t: t})
	t.Cleanup(srv.Close)
	t.Setenv("SAX_TEST_JUDGE_KEY", testJudgeKey)
	return judgeOptions{Model: "m", KeyEnv: "SAX_TEST_JUDGE_KEY", Endpoint: srv.URL}
}

// accept refuses a run made with an earlier version of the case (its recorded case_hash differs),
// and a run the current Check fails, though its saved verdict passed; a run that recorded no hash
// is judged again and accepted when it passes.
func TestAcceptChecksTheCurrentCase(t *testing.T) {
	suiteDir := t.TempDir()
	c := Case{ID: "docs/q", Summary: "s", Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	withHash := func(hash string, replies bool) string {
		dir := writeAcceptRun(t, "docs/q", "r1", true, "")
		r := rec.Record{Case: "docs/q", RunID: "r1", SuiteRev: &rec.SuiteRev{CaseHash: hash}}
		if replies {
			r.Turns = []rec.Turn{{Name: "start", Kind: "start", Reply: "hi"}}
		}
		b, _ := json.Marshal(r)
		if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	err := accept(&out, s.lower(), "docs/q", withHash("sha256:earlier", true), suiteDir, now, acceptJudge(t))
	if err == nil || !strings.Contains(err.Error(), "earlier version of case docs/q") {
		t.Errorf("a run of an earlier case: %v", err)
	}
	err = accept(&out, s.lower(), "docs/q", withHash("", false), suiteDir, now, acceptJudge(t))
	if err == nil || !strings.Contains(err.Error(), "doesn't pass the current Check") {
		t.Errorf("a run the current Check fails: %v", err)
	}
	hash, _, err := caseHash(s, c, suiteDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"", hash} {
		if err := accept(&out, s.lower(), "docs/q", withHash(h, true), suiteDir, now, acceptJudge(t)); err != nil {
			t.Errorf("hash %q: %v", h, err)
		}
	}
}

// An image starting with "-" (the docker CLI would read a flag) is refused in sax.lock and by pin.
// writeFiles writes files (path relative to root: content) under root.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, text := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// stubVersions stands in for the images' versions pin reads; ran gets each image and CLI asked.
func stubVersions(t *testing.T, versions map[string]string) *[]string {
	var ran []string
	old := saxlock.ImageVersion
	saxlock.ImageVersion = func(ctx context.Context, image, cli string) (string, error) {
		ran = append(ran, image+" "+cli)
		v, ok := versions[image]
		if !ok {
			return "", errors.New("no such image")
		}
		return v, nil
	}
	t.Cleanup(func() { saxlock.ImageVersion = old })
	return &ran
}

// A sax.lock that doesn't parse (a newer sax's field, bad JSON) stops judge, accept, pick,
// pick -reclassify and validate -judges, rather than silently judging with the defaults.
func TestCorruptLockStopsJudging(t *testing.T) {
	suiteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(suiteDir, saxlock.Name), []byte(`{"judge": {"provider": "openai"}, "from_the_future": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "x/y", Summary: "s", Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	run := writeAcceptRun(t, "x/y", "r1", true, "")
	if _, _, err := judgeRun(s.lower(), "x/y", run, judgeOptions{SuiteDir: suiteDir}); err == nil || !strings.Contains(err.Error(), saxlock.Name) {
		t.Errorf("judge: %v", err)
	}
	if _, err := runPicks(context.Background(), io.Discard, s.lower(), pickOptions{RunDir: t.TempDir(), SuiteDir: suiteDir}); err == nil || !strings.Contains(err.Error(), saxlock.Name) {
		t.Errorf("pick: %v", err)
	}
	if _, err := reclassifyPicks(context.Background(), io.Discard, s.lower(), pickOptions{Reclassify: t.TempDir(), SuiteDir: suiteDir}); err == nil || !strings.Contains(err.Error(), saxlock.Name) {
		t.Errorf("pick -reclassify: %v", err)
	}
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"suite", "validate", "-judges", "-suite-dir", suiteDir}
	if code := Main(s); code != 2 {
		t.Errorf("validate -judges: exit %d", code)
	}
}

// judge reads record.json as package results does: a newer sax's file, or a null one, is refused.
func TestJudgeRefusesANewerRecord(t *testing.T) {
	c := Case{ID: "x/y", Summary: "s", Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	for _, body := range []string{`{"schema_version": 999, "case": "x/y"}`, `null`} {
		run := writeAcceptRun(t, "x/y", "r1", true, "")
		if err := os.WriteFile(filepath.Join(run, "record.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := judgeRun(s.lower(), "x/y", run, judgeOptions{SuiteDir: t.TempDir()}); err == nil {
			t.Errorf("%s: judged", body)
		}
	}
}

// A lock with a field this sax doesn't know says it may be a newer sax's; writing leaves no
// temporary file behind.

// {{browser}} is World.Browser's websocket, in wordings and World.Env; without a browser it's an
// error. A browser is supported; a person still isn't.
func TestBrowserTemplate(t *testing.T) {
	w := World{Browser: true, Env: map[string]string{"PW": "{{browser}}"}}
	got, err := renderTemplate("w", "open {{browser}}", templateFuncs("r", nil, nil, browserWS(w)), nil)
	if err != nil || got != "open "+runner.BrowserWS {
		t.Errorf("wording %q, %v", got, err)
	}
	env, err := renderEnv(w, "r", nil)
	if err != nil || env["PW"] != runner.BrowserWS {
		t.Errorf("World.Env %v, %v", env, err)
	}
	if _, err := renderTemplate("w", "{{browser}}", templateFuncs("r", nil, nil, browserWS(World{})), nil); err == nil ||
		!strings.Contains(err.Error(), "no World.Browser") {
		t.Errorf("without a browser: %v", err)
	}
	c := supportedCase()
	c.World.Browser = true
	if m := unsupported(c); len(m) > 0 {
		t.Errorf("unsupported %v", m)
	}
	c.World.Person = &Person{}
	if m := strings.Join(unsupported(c), ", "); !strings.Contains(m, "a simulated person") {
		t.Errorf("unsupported %v", m)
	}
}

// unsetKeylessCase is keylessCase's credential with its variable unset: in keyless mode the proxy
// never gets a real value, so none is needed. like and prefix set the credential's
// PlaceholderLike and RequirePrefix for its part.
func unsetKeylessCase(t *testing.T, like, prefix string, reset func(*Setup, Credential) error, configs *[]proxy.Config) (Case, *Suite, runOptions) {
	t.Helper()
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_UNSET_KEY", "") // restored after the test
	os.Unsetenv("SAX_TEST_UNSET_KEY")
	cred := Credential{Name: "vendor", Secrets: map[string]string{"key": "SAX_TEST_UNSET_KEY"},
		AgentEnv: map[string]string{"key": "VENDOR_KEY"}, Scope: []Pattern{Host("api.vendor.example").Any()},
		Placement: map[string][]string{"key": {"header:Authorization"}}}
	if like != "" {
		cred.PlaceholderLike = map[string]string{"key": like}
	}
	if prefix != "" {
		cred.RequirePrefix = map[string]string{"key": prefix}
	}
	l := proxyLauncher(t, http.NotFoundHandler(), func(string, *http.Client) string { return "done" }, configs)
	c := Case{ID: "keyless/unset", Wordings: []Wording{{ID: "w", Text: "go"}},
		World: World{Credentials: []Credential{cred}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {},
	}
	if reset != nil {
		c.World.Reset = func(s *Setup) error { return reset(s, cred) }
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	return c, s, runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l}
}

// A keyless run needs no credential's secret: with its variable unset the run goes ahead, the
// placeholder keeps the RequirePrefix (or PlaceholderLike) shape, and the proxy holds no value.
func TestKeylessRunNeedsNoSecret(t *testing.T) {
	for _, tc := range []struct{ like, prefix, want string }{
		{"", "sk_test_", "sk_test_"},
		{"sb_secret_MadeUpExample-NotAReal_SampleK1", "", "sb_secret_"},
		{"", "", ""},
	} {
		var configs []proxy.Config
		_, s, o := unsetKeylessCase(t, tc.like, tc.prefix, nil, &configs)
		o.Keyless = true
		v, rc, err := runSuiteCase(context.Background(), s.lower(), o)
		if err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		if !slices.ContainsFunc(v.Notes, func(n string) bool { return strings.Contains(n, "SAX_TEST_UNSET_KEY isn't set") }) {
			t.Errorf("%+v: no note names the unset variable: %v", tc, v.Notes)
		}
		if rc.Incomplete != "" {
			t.Fatalf("%+v: incomplete: %s", tc, rc.Incomplete)
		}
		if len(configs) != 1 || len(configs[0].Keyless) != 1 || len(configs[0].Keyless[0].Placeholders) != 1 {
			t.Fatalf("%+v: proxy config %+v", tc, configs)
		}
		for _, c := range configs[0].Credentials {
			if c.Name != "harness" {
				t.Errorf("%+v: the proxy holds credential %s", tc, c.Name)
			}
		}
		ph := configs[0].Keyless[0].Placeholders[0]
		if !strings.HasPrefix(ph, tc.want) || len(ph) < 24 || ph == tc.like {
			t.Errorf("%+v: placeholder %q", tc, ph)
		}
		if rc.Placeholders["vendor/key"] != ph {
			t.Errorf("%+v: record's placeholder %q, want %q", tc, rc.Placeholders["vendor/key"], ph)
		}
	}
}

// A keyed run still refuses an unset secret before the sandbox is launched.
func TestKeyedRunUnsetSecretFailsEarly(t *testing.T) {
	var configs []proxy.Config
	_, s, o := unsetKeylessCase(t, "", "sk_test_", nil, &configs)
	_, _, err := runSuiteCase(context.Background(), s.lower(), o)
	if err == nil || !strings.Contains(err.Error(), "credential vendor: SAX_TEST_UNSET_KEY is not set") {
		t.Fatalf("err %v, want the secret not set", err)
	}
	if len(configs) != 0 {
		t.Error("the sandbox was launched")
	}
}

// A keyless run whose Reset asks for a host client of a credential with no value is refused: the
// host never sends a placeholder as if it were the key.
func TestKeylessUnsetSecretHasNoHostClient(t *testing.T) {
	var configs []proxy.Config
	_, s, o := unsetKeylessCase(t, "", "sk_test_", func(st *Setup, c Credential) (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("%v", p) // Setup.Client panics with the host's refusal
			}
		}()
		st.Client(c)
		return nil
	}, &configs)
	o.Keyless = true
	_, _, err := runSuiteCase(context.Background(), s.lower(), o)
	if err == nil || !strings.Contains(err.Error(), "SAX_TEST_UNSET_KEY isn't set, and a keyless run reads no value it lacks") {
		t.Fatalf("err %v, want the host client refused", err)
	}
}

// Once Reset issues an unset part, the host's client for it works: it holds a value to send.
func TestKeylessIssuedPartHasAHostClient(t *testing.T) {
	var configs []proxy.Config
	_, s, o := unsetKeylessCase(t, "", "sk_test_", func(st *Setup, c Credential) error {
		st.Issue(c, map[string]string{"key": "sk_test_" + strings.Repeat("i", 32)})
		st.Client(c)
		return nil
	}, &configs)
	o.Keyless = true
	if _, _, err := runSuiteCase(context.Background(), s.lower(), o); err != nil {
		t.Fatal(err)
	}
}

// A keyless run still checks a secret that is set: too short to redact, or without its
// RequirePrefix, it's refused before the sandbox launches.
func TestKeylessSetSecretStillChecked(t *testing.T) {
	for val, want := range map[string]string{
		"abc123":                             "too short to redact reliably",
		"sk_live_" + strings.Repeat("l", 32): "doesn't start with the prefix its RequirePrefix asks for",
	} {
		var configs []proxy.Config
		_, s, o := unsetKeylessCase(t, "", "sk_test_", nil, &configs)
		t.Setenv("SAX_TEST_UNSET_KEY", val)
		o.Keyless = true
		_, _, err := runSuiteCase(context.Background(), s.lower(), o)
		if err == nil || !strings.Contains(err.Error(), want) || len(configs) != 0 {
			t.Errorf("err %v (%d launches), want %q before any launch", err, len(configs), want)
		}
	}
}
