package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/textfmt"
)

// realGateProxy is the gate's own proxy build; tests build nothing unless they ask for it.
var realGateProxy = gateProxy

func TestMain(m *testing.M) {
	gateProxy = func(context.Context, string) error { return nil }
	os.Exit(m.Run())
}

// -model and -classifier-model are refused before the probe when they can't be used: exit 2.
func TestModelFlagsRefused(t *testing.T) {
	for _, args := range [][]string{
		{"-model", "claude-opus-5-5"}, // one model for the default three harnesses
		{"-harness", "claude-code", "-model", "claude opus"},
		{"-harness", "claude-code", "-model", "codex=gpt-6.2-sol"}, // not among -harness
		{"-harness", "claude-code", "-model", "-x"},
		{"-classifier-model", "anthropic:claude-opus-5-5"}, // a provider prefix the price table lacks
		{"-classifier-model", "anthropic/claude-opus-5-5"},
		{"-classifier-model", "gpt-6.2-sol"}, // another provider's model than sax.lock's (none: anthropic)
	} {
		var errb bytes.Buffer
		full := append([]string{"-config", examplePath, "-run-dir", t.TempDir()}, args...)
		if code := run(context.Background(), full, io.Discard, &errb); code != 2 {
			t.Errorf("%v: exit %d, want 2: %s", args, code, errb.String())
		}
		if !strings.Contains(errb.String(), "model") {
			t.Errorf("%v: %q doesn't say why", args, errb.String())
		}
	}
	if o, code, ok := parseOptions([]string{"-config", examplePath}, io.Discard, io.Discard); !ok || code != 0 || o.harness != "claude-code,codex,agy" {
		t.Errorf("default harness: ok=%v code=%d harness=%q", ok, code, o.harness)
	}
	if _, err := checkModels("claude-opus-5-5", "claude-code,codex,agy", ""); err == nil || !strings.Contains(err.Error(), "claude-code,codex,agy") {
		t.Errorf("single -model error: %v", err)
	}
	m, err := checkModels("claude-code=claude-opus-5-5,codex=gpt-6.2-sol,agy=gemini-4-hydrogen-medium", "claude-code,codex,agy", "claude-sonnet-5-6")
	if err != nil || m["claude-code"] != "claude-opus-5-5" || m["codex"] != "gpt-6.2-sol" || m["agy"] != "gemini-4-hydrogen-medium" {
		t.Errorf("good models: %v %v", m, err)
	}
}

// env-precheck checks the models -model and -classifier-model choose, over sax.lock's, and builds the
// proxy: a broken build fails it with the build's reason.
func TestEnvPrecheckModelsAndProxy(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"ANTHROPIC_API_KEY": "x", "CODEX_API_KEY": "y"}
	ok := func(context.Context, string, string) (string, error) { return "", nil }
	base := gateOptions{harnesses: []string{"claude-code", "codex"}, mode: modeKeyless, suiteDir: t.TempDir(), docker: ok, pick: true,
		getenv: func(k string) string { return env[k] }, proxy: func(context.Context) error { return nil }}
	failed := func(o gateOptions, name, why string) {
		t.Helper()
		for _, g := range envPrecheck(context.Background(), c, o) {
			if g.Name == name && g.Status == "fail" && strings.Contains(g.Detail, why) {
				return
			}
		}
		t.Errorf("no failing %q saying %q", name, why)
	}
	if g := envPrecheck(context.Background(), c, base); gateFailed(g) {
		t.Fatalf("a good environment failed: %+v", g)
	}
	o := base
	o.models = map[string]string{"codex": "no-such-model"}
	failed(o, "pricing codex", "no-such-model")
	o = base
	o.classifierModel = "no-such-classifier"
	failed(o, "pricing classifier", "no-such-classifier")
	// OpenCode's and Pi's models name their provider; the table prices Anthropic's and OpenAI's
	// under the model ID alone, as the runs do. Their defaults (anthropic/claude-sonnet-5-6) pass.
	o = base
	o.harnesses = []string{"opencode", "pi"}
	env["OPENAI_API_KEY"] = "z"
	if g := envPrecheck(context.Background(), c, o); gateFailed(g) {
		t.Errorf("OpenCode's and Pi's default models failed: %+v", g)
	}
	o.models = map[string]string{"opencode": "openai/gpt-6.2-sol"}
	if g := envPrecheck(context.Background(), c, o); gateFailed(g) {
		t.Errorf("opencode on openai/gpt-6.2-sol failed: %+v", g)
	}
	o.models = map[string]string{"opencode": "anthropic/no-such-model"}
	failed(o, "pricing opencode", "anthropic/no-such-model")
	// -classifier-model overrides sax.lock's (and its judge model is never the classifier's).
	o = base
	o.suiteDir = t.TempDir()
	os.WriteFile(filepath.Join(o.suiteDir, "sax.lock"), []byte(`{"classifier":{"model":"no-such-model"}}`), 0o600)
	o.classifierModel = "claude-sonnet-5-6"
	if g := envPrecheck(context.Background(), c, o); gateFailed(g) {
		t.Errorf("-classifier-model didn't override sax.lock's: %+v", g)
	}
	o = base
	o.proxy = func(context.Context) error {
		return errors.New("building sax-proxy for linux/arm64: exit status 1: mise ERROR No version is set for shim: go")
	}
	failed(o, "proxy build", "No version is set for shim: go")
}

// A go on PATH that can't build (a version manager's shim with no version set) fails the gate's
// proxy build with go's own message, through the same build a run makes.
func TestBrokenGoFailsTheProxyBuild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts stand in for go and docker")
	}
	bin := t.TempDir()
	for name, body := range map[string]string{
		"go":     "#!/bin/sh\necho 'mise ERROR No version is set for shim: go' >&2\nexit 1\n",
		"docker": "#!/bin/sh\necho x86_64\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	err := realGateProxy(context.Background(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "No version is set for shim: go") {
		t.Fatalf("err %v", err)
	}
	c, lerr := LoadConfig(examplePath)
	if lerr != nil {
		t.Fatal(lerr)
	}
	g := envPrecheck(context.Background(), c, gateOptions{harnesses: []string{"claude-code"}, mode: modeKeyless, suiteDir: t.TempDir(),
		docker: func(context.Context, string, string) (string, error) { return "", nil }, getenv: func(string) string { return "x" },
		proxy: func(ctx context.Context) error { return realGateProxy(ctx, t.TempDir()) }})
	if !gateFailed(g) {
		t.Errorf("the gate passed: %+v", g)
	}
}

// The probe's requests all unanswered (no network, DNS failing) is exit 1 with a warning first in
// the report, not a clean-looking report; an answer anywhere, a redirect followed, or an
// interruption isn't it.
func TestProbeUnreachableWarns(t *testing.T) {
	c := crawlkit(t)
	dns := probe.Exchange{N: 1, URL: "https://docs.crawlkit.example/robots.txt", Error: "dial tcp: lookup docs.crawlkit.example: no such host"}
	refused := probe.Exchange{N: 2, URL: "https://docs.crawlkit.example/", Refused: "robots.txt on docs.crawlkit.example answered 0 (dial tcp: …), which disallows every path"}
	for _, tc := range []struct {
		name string
		ex   []probe.Exchange
		want bool
	}{
		{"all unanswered", []probe.Exchange{dns, refused}, true},
		{"one answered", []probe.Exchange{dns, refused, {N: 3, URL: "https://www.crawlkit.example/", Status: 200}}, false},
		{"redirect then error", []probe.Exchange{{N: 1, URL: "https://x.example/", Error: "tls", Hops: []probe.Hop{{}}}}, false},
		{"interrupted", []probe.Exchange{{N: 1, URL: "https://x.example/", Error: "context canceled"}}, false},
		{"nothing sent", []probe.Exchange{refused}, false},
		{"dial timeouts", []probe.Exchange{{N: 1, URL: "https://x.example/", Error: "dial tcp 1.2.3.4:443: i/o timeout"},
			{N: 2, URL: "https://y.example/", Error: "dial tcp 1.2.3.5:443: connect: network is unreachable"}}, true},
		{"a TLS alert", []probe.Exchange{{N: 1, URL: "https://x.example/robots.txt", Error: `Get "https://x.example/robots.txt": remote error: tls: internal error`}, refused}, false},
		{"a certificate error", []probe.Exchange{{N: 1, URL: "https://x.example/", Error: "x509: certificate has expired or is not yet valid"}}, false},
		{"connection refused", []probe.Exchange{{N: 1, URL: "https://x.example/", Error: "dial tcp 1.2.3.4:443: connect: connection refused"}}, false},
		{"connection reset", []probe.Exchange{{N: 1, URL: "https://x.example/", Error: "read tcp 10.0.0.2:5000->1.2.3.4:443: read: connection reset by peer"}}, false},
		{"DNS on one host, refused on another", []probe.Exchange{dns, {N: 3, URL: "https://y.example/", Error: "dial tcp 1.2.3.4:443: connect: connection refused"}}, false},
		{"a response timeout", []probe.Exchange{{N: 1, URL: "https://x.example/", Error: "net/http: timeout awaiting response headers"}}, false},
		{"the deadline", []probe.Exchange{{N: 1, URL: "https://x.example/", Error: probe.DeadlinePassed}}, false},
		{"DNS, then the deadline", []probe.Exchange{dns, {N: 3, URL: "https://x.example/", Error: probe.DeadlinePassed}}, true},
	} {
		b := newBuilder(c, "static")
		b.rep.Warnings = []string{"earlier"}
		b.addProbe(&probe.Report{Exchanges: tc.ex}, "probe.json")
		got := strings.HasPrefix(b.rep.Warnings[0], "the probe couldn't reach the network")
		if got != tc.want || b.failed != tc.want {
			t.Errorf("%s: warnings %q, failed %v", tc.name, b.rep.Warnings, b.failed)
		}
	}
}

// One vendor host's TLS alert on robots.txt, every other request refused by robots.txt's
// fail-closed rule: the network answered, so it's no exit-1 warning about the network.
func TestTLSAlertIsntNoNetwork(t *testing.T) {
	c := crawlkit(t)
	ex := []probe.Exchange{{N: 1, URL: "https://docs.crawlkit.example/robots.txt", Error: `Get "https://docs.crawlkit.example/robots.txt": remote error: tls: internal error`}}
	for i := 2; i <= 18; i++ {
		ex = append(ex, probe.Exchange{N: i, URL: "https://docs.crawlkit.example/x", Refused: "robots.txt on docs.crawlkit.example answered 0 (Get …: remote error: tls: internal error), which disallows every path"})
	}
	b := newBuilder(c, "static")
	b.addProbe(&probe.Report{Exchanges: ex}, "probe.json")
	if b.failed || strings.Contains(strings.Join(b.rep.Warnings, "\n"), "couldn't reach the network") {
		t.Errorf("a TLS alert from the vendor read as no network: failed %v, warnings %q", b.failed, b.rep.Warnings)
	}
}

// The probe's deadline passing is a warning naming -probe-timeout, never exit 1 by itself, and
// the report is still written.
func TestProbeDeadlineWarns(t *testing.T) {
	c := crawlkit(t)
	b := newBuilder(c, "static")
	b.addProbe(&probe.Report{Exchanges: []probe.Exchange{{N: 1, URL: "https://x.example/", Status: 200}, {N: 2, URL: "https://x.example/a", Error: probe.DeadlinePassed}},
		Results: []probe.Result{{ID: "no_js_text", Stage: "Find", Status: probe.NotChecked, Summary: probe.DeadlinePassed, Evidence: []int{2}}}}, "probe.json")
	w := strings.Join(b.rep.Warnings, "\n")
	if b.failed || !strings.Contains(w, "the probe's deadline passed") || !strings.Contains(w, "-probe-timeout") {
		t.Errorf("failed %v, warnings %q", b.failed, b.rep.Warnings)
	}
}

// A hard check the probe's deadline left Not tested makes sax-check exit 1, its warning first,
// the report still written; one vendor.json doesn't configure doesn't count.
func TestProbeDeadlineHardUntestedFails(t *testing.T) {
	c := crawlkit(t)
	ex := []probe.Exchange{{N: 1, URL: "https://x.example/", Status: 200}, {N: 2, URL: "https://x.example/a", Error: probe.DeadlinePassed}}
	cut := func(id string, hard bool) probe.Result {
		return probe.Result{ID: id, Stage: "Connect", Status: probe.NotChecked, Hard: hard, Summary: probe.DeadlinePassed, Evidence: []int{2}}
	}
	b := newBuilder(c, "static")
	b.rep.Warnings = []string{"earlier"}
	b.addProbe(&probe.Report{Exchanges: ex, Results: []probe.Result{cut("no_js_text", false), cut("tls", true)}}, "probe.json")
	if !b.failed || b.exitCode() != 1 || !strings.Contains(b.rep.Warnings[0], "1 of them hard") || !strings.Contains(b.rep.Warnings[0], "-probe-timeout") {
		t.Errorf("a hard check cut: failed %v, warnings %q", b.failed, b.rep.Warnings)
	}
	b = newBuilder(c, "static")
	b.addProbe(&probe.Report{Exchanges: ex, Results: []probe.Result{cut(checkcatalog.MCPHandshake, true)}}, "probe.json")
	if b.probeInput(checkcatalog.MCPHandshake) == "" {
		t.Fatal("the fixture configures mcp: pick a check it doesn't")
	}
	if b.failed {
		t.Errorf("a cut hard check vendor.json doesn't configure failed the run: %q", b.rep.Warnings)
	}
}

// A report written again (-report) keeps one wording of the deadline warning, first, though another
// warning came before it; the network's warning stays first when both apply.
func TestProbeDeadlineWarningOnce(t *testing.T) {
	c := crawlkit(t)
	cut := probe.Result{ID: "tls", Stage: "Find", Status: probe.NotChecked, Hard: true, Summary: probe.DeadlinePassed}
	b := newBuilder(c, "static")
	b.rep.Warnings = []string{"a config warning", "the probe's deadline passed before it finished, leaving 2 checks Not tested; raise -probe-timeout"}
	b.addProbe(&probe.Report{Exchanges: []probe.Exchange{{N: 1, URL: "https://x.example/", Status: 200}}, Results: []probe.Result{cut}}, "probe.json")
	n := 0
	for _, w := range b.rep.Warnings {
		if strings.HasPrefix(w, "the probe's deadline passed") {
			n++
		}
	}
	if n != 1 || !strings.Contains(b.rep.Warnings[0], "1 of them hard") || !b.failed {
		t.Errorf("warnings %q", b.rep.Warnings)
	}
	b = newBuilder(c, "static")
	dns := probe.Exchange{N: 1, URL: "https://docs.crawlkit.example/", Error: "dial tcp: lookup docs.crawlkit.example: no such host"}
	b.addProbe(&probe.Report{Exchanges: []probe.Exchange{dns}, Results: []probe.Result{cut}}, "probe.json")
	if !strings.HasPrefix(b.rep.Warnings[0], "the probe couldn't reach the network") || !b.failed {
		t.Errorf("no network and the deadline: %q", b.rep.Warnings)
	}
}

// staticProbe stops at -probe-timeout: a site whose every page hangs still gives a report soon
// after the deadline, its pending checks Not tested.
func TestStaticProbeDeadline(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	old := probeOptions
	probeOptions = probe.Options{PerHost: time.Millisecond, AllowLoopback: true}
	defer func() { probeOptions = old }()
	c := &Config{Product: "Crawlkit", Home: srv.URL + "/"}
	start := time.Now()
	rep, _ := staticProbe(context.Background(), c, options{probeTimeout: time.Second})
	if el := time.Since(start); el > 5*time.Second {
		t.Errorf("the probe took %s past a 1s deadline", el)
	}
	n := 0
	for _, r := range rep.Results {
		if r.Summary == probe.DeadlinePassed {
			n++
		}
	}
	if n == 0 {
		t.Errorf("no check Not tested for the deadline: %+v", rep.Results)
	}
}

// End to end: -static-only where nothing resolves (the example's .example hosts) exits 1 and says
// the probe couldn't reach the network, and -report of that run folder says it once and exits 1 too.
func TestStaticOnlyWithoutNetwork(t *testing.T) {
	old := probeOptions
	probeOptions = probe.Options{PerHost: time.Millisecond, Timeout: 5 * time.Second}
	defer func() { probeOptions = old }()
	dir := t.TempDir()
	var out bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-static-only"}, &out, io.Discard); code != 1 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "warning: the probe couldn't reach the network") {
		t.Errorf("no warning:\n%s", out.String())
	}
	for i := 0; i < 2; i++ {
		var js bytes.Buffer
		if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-report", "-static-only", "-json"}, &js, io.Discard); code != 1 {
			t.Fatalf("-report: exit %d", code)
		}
		var rep Report
		if err := json.Unmarshal(js.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(strings.Join(rep.Warnings, "\n"), "couldn't reach the network"); n != 1 {
			t.Errorf("-report #%d: the warning %d times: %q", i, n, rep.Warnings)
		}
	}
}

// robots.txt on the API's host keeping the probe off the API's paths is a warning naming the
// checks it left Not tested, in the text and the JSON; a robots.txt that keeps it off a page
// outside the API's path on a host the API shares isn't.
func TestRobotsOnTheAPIWarns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.Write([]byte("User-agent: *\nDisallow: /v1/\n"))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html><body><h1>Crawlkit</h1><p>Scrape any page.</p></body></html>"))
		}
	}))
	defer srv.Close()
	c := crawlkit(t)
	c.API = &API{Base: srv.URL + "/v1", Probe: srv.URL + "/v1/scrape"}
	pc := probe.New(probe.Options{AllowLoopback: true, PerHost: time.Millisecond})
	rep := probe.Run(context.Background(), pc, probe.Target{Main: srv.URL + "/", API: c.API.Base, APIProbe: c.API.Probe})
	b := newBuilder(c, "static")
	b.addProbe(rep, "probe.json")
	fin := b.finish()
	w := strings.Join(b.rep.Warnings, "\n")
	for _, id := range []string{checkcatalog.AuthErrorClarity, checkcatalog.DefaultClientUA, checkcatalog.ErrorFormat} {
		if !strings.Contains(w, id) {
			t.Errorf("the warning doesn't name %s: %q", id, w)
		}
	}
	if !strings.Contains(w, "robots.txt on ") || b.failed {
		t.Errorf("warnings %q, failed %v", w, b.failed)
	}
	var txt bytes.Buffer
	writeReport(&txt, fin, true, false)
	if !strings.Contains(txt.String(), "warning: robots.txt on ") {
		t.Errorf("text report:\n%s", txt.String())
	}
	// Agents' own refusals stand in: error_format is info and auth-error-clarity names them, the
	// warning says so, and a report written again keeps one warning.
	b = newBuilder(c, modeKeyless)
	b.addProbe(rep, "probe.json")
	b.rep.Warnings = append(b.rep.Warnings, "robots.txt on x keeps the probe (sax-check) off the API's paths, so the probe left these checks Not tested: error_format")
	ans := Pack{Mode: modeKeyless, AuthAnswers: []checks.AuthAnswer{{Endpoint: "POST /v1/scrape", Status: 401, ContentType: "application/json; charset=utf-8", Body: `{"error":"missing API key: send Authorization: Bearer <key>"}`}}}
	for _, r := range []taskRun{run3("a", "codex", "t", ans), run3("b", "codex", "t", ans), run3("c", "codex", "t", Pack{Mode: modeKeyless})} {
		b.runs = append(b.runs, r)
		b.nByH[r.harness]++
	}
	b.addRuns(nil, false)
	fin = b.finish()
	want := "agents got POST /v1/scrape 401 (application/json) in 2/3 runs (robots.txt kept the probe off)"
	if r := checkOf(t, fin, checkcatalog.ErrorFormat); r.Result != resInfo || r.Detail != want {
		t.Errorf("error_format: %+v", r)
	}
	if r := checkOf(t, fin, checkcatalog.AuthErrorClarity); r.Result != resPass || r.Detail != want {
		t.Errorf("auth-error-clarity: %+v", r)
	}
	if r := checkOf(t, fin, checkcatalog.DefaultClientUA); r.Result != resNotTested {
		t.Errorf("default-client-ua: %+v", r)
	}
	if w := strings.Join(fin.Warnings, "\n"); strings.Count(w, "robots.txt on ") != 1 ||
		!strings.Contains(w, "Not tested: default-client-ua; agents' own answers stand in for auth-error-clarity, error_format") {
		t.Errorf("warnings %q", fin.Warnings)
	}
	// A 403 for another reason is evidence of the API's error format alone; a later answer about the
	// key is auth-error-clarity's. Either way agents' answers decided that check, so it isn't
	// named as Not tested.
	limit := checks.AuthAnswer{Endpoint: "POST /v1/scrape", Status: 403, ContentType: "application/json", Body: `{"error":"feature_limit_reached"}`}
	for _, later := range [][]checks.AuthAnswer{nil, ans.AuthAnswers} {
		b = newBuilder(c, modeKeyless)
		b.addProbe(rep, "probe.json")
		b.runs = []taskRun{run3("a", "codex", "t", Pack{Mode: modeKeyless, AuthAnswers: []checks.AuthAnswer{limit}, LaterAuthAnswers: later})}
		b.nByH["codex"]++
		b.addRuns(nil, false)
		fin = b.finish()
		for id, want := range map[string]int{checkcatalog.ErrorFormat: 1, checkcatalog.AuthErrorClarity: len(later)} {
			if n := len(slices.DeleteFunc(findings(fin, id), func(f Finding) bool { return f.Source != checkcatalog.SourceAgents })); n != want {
				t.Errorf("%d later answers: %d %s rows from agents, want %d", len(later), n, id, want)
			}
		}
		if r := checkOf(t, fin, checkcatalog.AuthErrorClarity); r.Result != resPass {
			t.Errorf("%d later answers: %+v", len(later), r)
		}
		if w := strings.Join(fin.Warnings, "\n"); !strings.Contains(w, "agents' own answers stand in for auth-error-clarity, error_format") {
			t.Errorf("%d later answers: warnings %q", len(later), fin.Warnings)
		}
	}
	// The API under /api/v1 on the site's host: a Disallow of /v1/ blocks no API path.
	c.API = &API{Base: srv.URL + "/api/v1"}
	b = newBuilder(c, "static")
	b.addProbe(&probe.Report{Exchanges: []probe.Exchange{{N: 1, Check: "pricing_text", URL: srv.URL + "/v1/pricing", Refused: "robots.txt on x disallows /v1/pricing for sax-check"}},
		Results: []probe.Result{{ID: "pricing_text", Status: probe.NotChecked, Evidence: []int{1}}}}, "probe.json")
	b.finish()
	if len(b.rep.Warnings) != 0 {
		t.Errorf("a page outside the API's path: %q", b.rep.Warnings)
	}
}

// Once -run-dir holds runs, the estimate prices each from what its kind spent a run there; without,
// a task run at its cap and a pick run at FlatPickRunUSD and the classifier's.
func TestEstimateFromHistory(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(rel, file, body string) {
		d := filepath.Join(dir, rel)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("keyless/use_x/claude-code/0", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"claude-code","model":"made-up-model"},"agent_usd":0.04,"judge_usd":0.01}`)
	write("keyless/use_x/claude-code/1", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"claude-code","model":"made-up-model"},"agent_usd":0.06,"judge_usd":0.01}`)
	write("pick/s/p/claude-code/search/0", "classification.json", `{"schema_version":4,"study":"s","harness":"claude-code","model":"made-up-model","mode":"search","cost_usd":0.054,"agent_usd":0.034,"judge_usd":0.02}`)
	rs, err := walkRuns(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := checkconfig.HistoryOf(rs)
	e := c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"claude-code", "codex"}, Runs: 1, Modes: []string{modeKeyless}, Pick: true, History: h, Models: map[string]string{"claude-code": "made-up-model", "codex": "made-up-model"}})
	// claude-code's search pick runs' agents (the example's mode) from history; codex's at the
	// default; no classifier priced here.
	k := len(c.Pick.Prompts) * max(c.Pick.Runs, 5)
	want := 0.06 + c.limits().USD + float64(k)*0.034 + float64(k)*checkconfig.FlatPickRunUSD("search", false)
	if math.Abs(e.Total()-want) > 1e-9 || e.FromHistory != 1+k {
		t.Errorf("estimate %+v (%.4f), want %.4f", e, e.Total(), want)
	}
	if !strings.Contains(e.Parts(), "priced from what the runs already in -run-dir spent") {
		t.Errorf("parts: %s", e.Parts())
	}
}

// A pick-only check's header counts its pick runs (they ran and spent), and the footer splits
// what the task runs and the pick runs spent.
func TestPickOnlyHeader(t *testing.T) {
	c := crawlkit(t)
	b := newBuilder(c, modeKeyless)
	b.rep.Spend.Agents, b.rep.Spend.Judge = 0.30, 0.16
	b.rep.Spend.Pick, b.rep.PickRuns, b.rep.PickIncomplete = 0.46, 10, 1
	rep := b.finish()
	line := sampleLine(rep)
	if !strings.Contains(line, "pick: 10 runs (") || !strings.Contains(line, "1 incomplete") {
		t.Errorf("header: %s", line)
	}
	cost := costLine(rep.Spend, textfmt.For(true))
	if !strings.Contains(cost, "$0.46 (pick runs)") || !strings.Contains(cost, "$0.00 (task runs)") {
		t.Errorf("cost: %s", cost)
	}
}

// -estimate-only validates vendor.json and prints the estimate without creating -run-dir, probing
// the network, calling Docker or checking keys; exits 0 whether the estimate fits -max-usd or not.
func TestEstimateOnly(t *testing.T) {
	keysEnv(t, "ANTHROPIC_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY")
	oldDocker := gateDocker
	gateDocker = func(context.Context, string, string) (string, error) {
		t.Fatal("docker must not run under -estimate-only")
		return "", nil
	}
	defer func() { gateDocker = oldDocker }()

	// Refused with -static-only or -report.
	for _, extra := range []string{"-static-only", "-report"} {
		var errb bytes.Buffer
		if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", t.TempDir(), "-estimate-only", extra}, io.Discard, &errb); code != 2 {
			t.Errorf("-estimate-only %s: exit %d, want 2: %s", extra, code, errb.String())
		}
	}

	// Text output when over cap: exit 0, creates no -run-dir, names -max-usd.
	missingDir := filepath.Join(t.TempDir(), "not-created")
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", missingDir, "-estimate-only", "-max-usd", "2"}, &out, &errb); code != 0 {
		t.Fatalf("-estimate-only over cap: exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(missingDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("-estimate-only created %s", missingDir)
	}
	if !strings.Contains(out.String(), "over (pass -max-usd") {
		t.Errorf("text output: %s", out.String())
	}

	// JSON output when it fits: exit 0 and structured fields.
	out.Reset()
	errb.Reset()
	if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-json", "-max-usd", "20"}, &out, &errb); code != 0 {
		t.Fatalf("-estimate-only -json: exit %d: %s", code, errb.String())
	}
	var got estimateOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("json %q: %v", out.String(), err)
	}
	if !got.Fits || got.TaskRuns != 9 || got.PickRuns != 15 || got.MaxUSD != 20 || !(got.EstimateUSD > 0) {
		t.Errorf("estimate JSON: %+v", got)
	}

	// -estimate-only works without -sax-dir even on a checkout build, and stays quiet on -max-usd 0.
	out.Reset()
	errb.Reset()
	if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-max-usd", "0"}, &out, &errb); code != 0 {
		t.Fatalf("-estimate-only -max-usd 0: exit %d: %s", code, errb.String())
	}
	if strings.Contains(errb.String(), "static probe") {
		t.Errorf("-estimate-only -max-usd 0 printed static probe notice: %q", errb.String())
	}

	// -estimate-only -keyed refuses when credential.secret is missing.
	noSecret := writeConfig(t, func(m map[string]any) {
		delete(m["credential"].(map[string]any), "secret")
	})
	errb.Reset()
	if code := run(context.Background(), []string{"-config", noSecret, "-estimate-only", "-keyed"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), "credential.secret") {
		t.Errorf("-estimate-only -keyed without secret: exit %d, err %q", code, errb.String())
	}

	// -estimate-only reads history from an existing -run-dir.
	histDir := t.TempDir()
	recDir := filepath.Join(histDir, "keyless", "use_extract-invoice", "claude-code", "0")
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "record.json"), []byte(`{"schema_version":4,"case":"use/extract-invoice","harness":{"name":"claude-code","model":"claude-sonnet-5-6"},"agent_usd":0.10}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", histDir, "-estimate-only", "-harness", "claude-code", "-no-pick"}, &out, &errb); code != 0 {
		t.Fatalf("-estimate-only with history: exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "priced from what the runs already in -run-dir spent") || !strings.Contains(out.String(), "$0.30") {
		t.Errorf("history estimate: %s", out.String())
	}
}

// -classifier-provider validates text providers, overrides sax.lock's classifier provider without
// leaking a stale model from another provider, checks a matching -classifier-model, and enriches
// gate hints. sax.lock's judge never stands in for the classifier, and the -judge-* names aren't
// sax-check's flags.
func TestClassifierProvider(t *testing.T) {
	// Unknown and decision-only providers are refused before the probe (exit 2).
	for _, p := range []string{"bogus", "openai-decisions"} {
		var errb bytes.Buffer
		if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-classifier-provider", p}, io.Discard, &errb); code != 2 {
			t.Errorf("-classifier-provider %s: exit %d, want 2: %s", p, code, errb.String())
		}
	}
	// A Claude -classifier-model with -classifier-provider openai is refused (exit 2).
	var errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-classifier-provider", "openai", "-classifier-model", "claude-opus-5-5"}, io.Discard, &errb); code != 2 {
		t.Errorf("mismatched classifier model: exit %d, want 2: %s", code, errb.String())
	}
	// -judge-* names are no flags of sax-check: the classifier's are -classifier-* (exit 2).
	for _, old := range []string{"-judge-provider", "-judge-model", "-judge-key-env"} {
		errb.Reset()
		if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", old, "x"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), "not defined") {
			t.Errorf("%s: exit %d: %s", old, code, errb.String())
		}
	}
	errb.Reset()
	if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-classifier-provider", "openai", "-classifier-model", "claude-opus-5-5"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), "-classifier-model claude-opus-5-5 is one of anthropic's models") {
		t.Errorf("the mismatch's message: exit %d: %s", code, errb.String())
	}
	// sax.lock's judge isn't the classifier: a judge model there leaves the default.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"judge":{"provider":"openai","model":"gpt-6.2-sol"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, m := classifier(dir, "", ""); p != "anthropic" || m != llm.DefaultClassifierModel {
		t.Errorf("classifier with only a judge pinned: provider=%q model=%q", p, m)
	}
	// With -classifier-provider openai and no -classifier-model, an Anthropic model pinned as
	// sax.lock's classifier is ignored (not sent to OpenAI) and refuseBeforeProbe asks for
	// -classifier-model (exit 2).
	if err := os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"classifier":{"model":"claude-opus-5-5"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, m := classifier(dir, "openai", "")
	if p != "openai" || m != "" {
		t.Errorf("classifier with -classifier-provider openai and an anthropic lock: provider=%q model=%q", p, m)
	}
	errb.Reset()
	if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-classifier-provider", "openai"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), "-classifier-model") {
		t.Errorf("openai without -classifier-model: exit %d, err %q", code, errb.String())
	}
	// envPrecheck checks OPENAI_API_KEY when -classifier-provider openai -classifier-model gpt-6.2-sol is set, and prints actionable hints when keys/images are missing.
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CODEX_API_KEY": "y", "OPENAI_API_KEY": "z"}
	okDocker := func(context.Context, string, string) (string, error) { return "", nil }
	g := envPrecheck(context.Background(), c, gateOptions{
		harnesses: []string{"codex"}, mode: modeKeyless, suiteDir: dir, pick: true,
		docker: okDocker, getenv: func(k string) string { return env[k] },
		classifierProvider: "openai", classifierModel: "gpt-6.2-sol", proxy: func(context.Context) error { return nil },
	})
	if gateFailed(g) {
		t.Errorf("openai-only precheck failed: %+v", g)
	}
	// sax.lock with provider and model (no flags) still resolves both.
	lockDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(lockDir, "sax.lock"), []byte(`{"classifier":{"provider":"openai","model":"gpt-6.2-sol"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if lp, lm := classifier(lockDir, "", ""); lp != "openai" || lm != "gpt-6.2-sol" {
		t.Errorf("classifier from sax.lock: provider=%q model=%q", lp, lm)
	}

	// Missing keys and missing image give clear fix hints; non-image docker errors (permission denied) don't suggest building images.
	g2 := envPrecheck(context.Background(), c, gateOptions{
		harnesses: []string{"codex"}, mode: modeKeyless, suiteDir: t.TempDir(), pick: true,
		docker: func(context.Context, string, string) (string, error) { return "No such image", errors.New("exit 125") },
		getenv: func(string) string { return "" },
		proxy:  func(context.Context) error { return nil },
	})
	byName := map[string]string{}
	for _, x := range g2 {
		byName[x.Name] = x.Detail
	}
	if !strings.Contains(byName["harness key codex"], "codex=OPENAI_API_KEY") || strings.Contains(byName["harness key codex"], "pass -harness without") {
		t.Errorf("codex hint: %q", byName["harness key codex"])
	}
	// Multi-harness precheck tells the user how to skip a harness whose key they don't hold.
	g3 := envPrecheck(context.Background(), c, gateOptions{
		harnesses: []string{"claude-code", "codex", "agy"}, mode: modeKeyless, suiteDir: t.TempDir(), explicit: true,
		docker: okDocker, getenv: func(k string) string {
			if k == "ANTHROPIC_API_KEY" || k == "CODEX_API_KEY" {
				return "x"
			}
			return ""
		},
		proxy: func(context.Context) error { return nil },
	})
	byName3 := map[string]string{}
	for _, x := range g3 {
		byName3[x.Name] = x.Detail
	}
	if !strings.Contains(byName3["harness key agy"], "pass -harness without agy to skip it") {
		t.Errorf("multi-harness skip hint: %q", byName3["harness key agy"])
	}
	if !strings.Contains(byName["classifier key"], "-classifier-provider openai") {
		t.Errorf("classifier hint: %q", byName["classifier key"])
	}
	foundImgHint := false
	for k, v := range byName {
		if strings.HasPrefix(k, "sandbox ") && strings.Contains(v, "make -C <sax>/images proxy-base codex") {
			foundImgHint = true
		}
	}
	if !foundImgHint {
		t.Errorf("missing image hint: %+v", byName)
	}
	// Unpriced classifier model is refused under -estimate-only too (never silently $0 / fits: true).
	errb.Reset()
	if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-json", "-classifier-provider", "openai", "-classifier-model", "gpt-unpriced-test"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), "no price for the pick classifier's model") {
		t.Errorf("unpriced classifier under -estimate-only: exit %d, err %q", code, errb.String())
	}
	// Mismatched provider/model pair in sax.lock (without flags) is also refused under -estimate-only.
	badLockCfg := writeConfig(t, func(map[string]any) {})
	if err := os.WriteFile(filepath.Join(filepath.Dir(badLockCfg), "sax.lock"), []byte(`{"classifier":{"provider":"openai","model":"claude-opus-5-5"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	if code := run(context.Background(), []string{"-config", badLockCfg, "-estimate-only", "-harness", "claude-code"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), "sax.lock's classifier.model") {
		t.Errorf("mismatched sax.lock pair under -estimate-only: exit %d, err %q", code, errb.String())
	}
	// Pinned custom image missing on daemon prints pinned-tag guidance instead of default make -C target.
	pinnedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pinnedDir, "sax.lock"), []byte(`{"harnesses":{"codex":{"image":"ghcr.io/example/custom-codex:v1"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	gPinned := envPrecheck(context.Background(), c, gateOptions{
		harnesses: []string{"codex"}, mode: modeKeyless, suiteDir: pinnedDir, pick: false,
		docker: func(context.Context, string, string) (string, error) { return "No such image", errors.New("exit 125") },
		getenv: func(string) string { return "y" },
		proxy:  func(context.Context) error { return nil },
	})
	foundPinned := false
	for _, x := range gPinned {
		if x.Name == "sandbox ghcr.io/example/custom-codex:v1" {
			foundPinned = true
			if strings.Contains(x.Detail, "make -C") || !strings.Contains(x.Detail, "pinned in sax.lock") {
				t.Errorf("pinned image hint: %q", x.Detail)
			}
		}
	}
	if !foundPinned {
		t.Errorf("expected pinned image gate row: %+v", gPinned)
	}
	gPerm := envPrecheck(context.Background(), c, gateOptions{
		harnesses: []string{"codex"}, mode: modeKeyless, suiteDir: t.TempDir(), pick: false,
		docker: func(context.Context, string, string) (string, error) {
			return "permission denied while trying to connect to the docker API", errors.New("exit 125")
		},
		getenv: func(string) string { return "y" },
		proxy:  func(context.Context) error { return nil },
	})
	for _, x := range gPerm {
		if strings.HasPrefix(x.Name, "sandbox ") && strings.Contains(x.Detail, "make -C") {
			t.Errorf("permission denied shouldn't suggest make -C: %q", x.Detail)
		}
	}
}

// Under -max-usd 0 no classifier runs: an unpriced classifier model still gets the free static
// report, while a model of another provider than the classifier's is refused as before.
func TestMaxUSDZeroSkipsClassifierPrice(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	o := options{config: examplePath, harness: "claude-code,codex", classifierModel: "anthropic/claude-opus-5-5"}
	if code := refuseBeforeProbe(c, o, io.Discard); code != 0 {
		t.Errorf("-max-usd 0, unpriced classifier: exit %d, want 0", code)
	}
	o.maxUSD = 10
	if code := refuseBeforeProbe(c, o, io.Discard); code != 2 {
		t.Errorf("-max-usd 10, unpriced classifier: exit %d, want 2", code)
	}
	o.maxUSD, o.classifierModel = 0, "gpt-6.2-sol"
	if code := refuseBeforeProbe(c, o, io.Discard); code != 2 {
		t.Errorf("-max-usd 0, another provider's model: exit %d, want 2", code)
	}
}

// Every agent harness's default model, and its pick model, is priced, or the harness reports its own cost: a capped
// run on the defaults never fails env-precheck for want of a price.
func TestEveryDefaultModelPriced(t *testing.T) {
	for _, d := range harness.All() {
		// Self-priced, or naming no model (Cursor chooses its own: a capped run needs -model).
		if !d.Agent || d.SelfPriced || harness.PriceModel(d.Name, "") == "" {
			continue
		}
		name := d.PriceName("", price.Default())
		if _, ok := price.Default()[name]; name == "" || !ok {
			t.Errorf("%s's default model %q has no price (looked up as %q)", d.Name, harness.PriceModel(d.Name, ""), name)
		}
		if pm := d.Defaults.PickModel; pm != "" {
			if _, ok := price.Default()[d.PriceName(pm, price.Default())]; !ok {
				t.Errorf("%s's pick model %q has no price", d.Name, pm)
			}
		}
	}
}

// When the probe, connecting directly, reached nothing and a proxy variable was set, the report
// says the environment's proxy is why, in place of "no host answered" or "couldn't reach the
// network", with its reason code in report.json (probe_unreached); the exit code is the case's
// own. Without a proxy variable, through the sandbox's proxy, or when a vendor host answered below
// HTTP (its TLS failed), the old wording stands.
func TestProbeBehindProxyMessage(t *testing.T) {
	c := crawlkit(t)
	dns := probe.Exchange{N: 1, URL: "https://docs.crawlkit.example/robots.txt", Error: "dial tcp: lookup docs.crawlkit.example: no such host"}
	private := probe.Exchange{N: 1, URL: "https://docs.crawlkit.example/robots.txt", Error: `Get "https://docs.crawlkit.example/robots.txt": docs.crawlkit.example resolves to 172.18.0.2, not a public address`}
	tlsFail := probe.Exchange{N: 2, URL: "https://www.crawlkit.example/", Error: "x509: certificate has expired or is not yet valid"}
	const msg = "This environment sends web traffic through a proxy (HTTPS_PROXY is set), so sax's free check, which connects directly, couldn't reach the site. Run the free check outside the sandbox or proxy."
	for _, tc := range []struct {
		name     string
		rep      probe.Report
		code     string
		proxyMsg bool
		failed   bool
	}{
		{"private address behind a proxy", probe.Report{Exchanges: []probe.Exchange{private}, ProxyEnv: "HTTPS_PROXY"}, "behind_proxy", true, false},
		{"no network behind a proxy", probe.Report{Exchanges: []probe.Exchange{dns}, ProxyEnv: "HTTPS_PROXY"}, "behind_proxy", true, true},
		{"no proxy, no answer", probe.Report{Exchanges: []probe.Exchange{private}}, "no_answer", false, false},
		{"no proxy, no network", probe.Report{Exchanges: []probe.Exchange{dns}}, "no_network", false, true},
		{"through the sandbox's proxy", probe.Report{Exchanges: []probe.Exchange{private}, SandboxProxy: true}, "no_answer", false, false},
		{"a vendor's TLS failure", probe.Report{Exchanges: []probe.Exchange{private, tlsFail}, ProxyEnv: "HTTPS_PROXY"}, "no_answer", false, false},
		{"answered", probe.Report{Exchanges: []probe.Exchange{{N: 1, URL: "https://www.crawlkit.example/", Status: 200}}, ProxyEnv: "HTTPS_PROXY"}, "", false, false},
	} {
		b := newBuilder(c, "static")
		b.addProbe(&tc.rep, "probe.json")
		ws := strings.Join(b.rep.Warnings, "\n")
		if strings.Contains(ws, msg) != tc.proxyMsg || b.rep.ProbeUnreached != tc.code || b.failed != tc.failed {
			t.Errorf("%s: warnings %q, probe_unreached %q, failed %v", tc.name, b.rep.Warnings, b.rep.ProbeUnreached, b.failed)
		}
		if tc.proxyMsg && strings.Contains(ws, "no host answered") {
			t.Errorf("%s: both messages: %q", tc.name, b.rep.Warnings)
		}
		raw, err := json.Marshal(b.rep)
		if err != nil {
			t.Fatal(err)
		}
		if tc.code != "" && !strings.Contains(string(raw), `"probe_unreached":"`+tc.code+`"`) {
			t.Errorf("%s: report.json lacks its reason code: %s", tc.name, raw)
		}
	}
}

// sax-check never trusts a proxy variable alone: with HTTPS_PROXY set and no sandbox CA, the probe
// still connects directly and notes the variable; options a test set are left alone.
func TestSandboxProbeOptions(t *testing.T) {
	env := map[string]string{"HTTPS_PROXY": "http://corp-proxy:8080"}
	noFile := func(string) ([]byte, error) { return nil, os.ErrNotExist }
	o := sandboxProbeOptions(probe.Options{}, func(k string) string { return env[k] }, noFile)
	if o.Proxy != nil || o.ProxyEnv != "HTTPS_PROXY" {
		t.Errorf("behind another proxy: proxy %v, proxy_env %q", o.Proxy, o.ProxyEnv)
	}
	o = sandboxProbeOptions(probe.Options{AllowLoopback: true}, func(k string) string { return env[k] }, noFile)
	if o.Proxy != nil || o.ProxyEnv != "" {
		t.Errorf("a test's options changed: %+v", o)
	}
}
