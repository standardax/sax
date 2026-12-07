package main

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
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/textfmt"
)

// realGateProxy is the gate's own proxy build; tests build nothing unless they ask for it.
var realGateProxy = gateProxy

func TestMain(m *testing.M) {
	gateProxy = func(context.Context, string) error { return nil }
	os.Exit(m.Run())
}

// -model and -judge-model are refused before the probe when they can't be used: exit 2.
func TestModelFlagsRefused(t *testing.T) {
	for _, args := range [][]string{
		{"-model", "claude-opus-5-5"}, // one model for the default two harnesses
		{"-harness", "claude-code", "-model", "claude opus"},
		{"-harness", "claude-code", "-model", "codex=gpt-6.2-sol"}, // not among -harness
		{"-harness", "claude-code", "-model", "-x"},
		{"-judge-model", "anthropic:claude-opus-5-5"}, // a provider prefix the price table lacks
		{"-judge-model", "anthropic/claude-opus-5-5"},
		{"-judge-model", "gpt-6.2-sol"}, // another provider's model than sax.lock's (none: anthropic)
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
	m, err := checkModels("claude-code=claude-opus-5-5,codex=gpt-6.2-sol", "claude-code,codex", "claude-sonnet-5-5")
	if err != nil || m["claude-code"] != "claude-opus-5-5" || m["codex"] != "gpt-6.2-sol" {
		t.Errorf("good models: %v %v", m, err)
	}
}

// env-precheck checks the models -model and -judge-model choose, over sax.lock's, and builds the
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
	o.judgeModel = "no-such-classifier"
	failed(o, "pricing classifier", "no-such-classifier")
	// -judge-model overrides sax.lock's judge model.
	o = base
	o.suiteDir = t.TempDir()
	os.WriteFile(filepath.Join(o.suiteDir, "sax.lock"), []byte(`{"judge":{"model":"no-such-model"}}`), 0o600)
	o.judgeModel = "claude-sonnet-5-5"
	if g := envPrecheck(context.Background(), c, o); gateFailed(g) {
		t.Errorf("-judge-model didn't override sax.lock's: %+v", g)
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
	writeReport(&txt, b.finish(), true, false)
	if !strings.Contains(txt.String(), "warning: robots.txt on ") {
		t.Errorf("text report:\n%s", txt.String())
	}
	// The API under /api/v1 on the site's host: a Disallow of /v1/ blocks no API path.
	c.API = &API{Base: srv.URL + "/api/v1"}
	b = newBuilder(c, "static")
	b.addProbe(&probe.Report{Exchanges: []probe.Exchange{{N: 1, Check: "pricing_text", URL: srv.URL + "/v1/pricing", Refused: "robots.txt on x disallows /v1/pricing for sax-check"}},
		Results: []probe.Result{{ID: "pricing_text", Status: probe.NotChecked, Evidence: []int{1}}}}, "probe.json")
	if len(b.rep.Warnings) != 0 {
		t.Errorf("a page outside the API's path: %q", b.rep.Warnings)
	}
}

// Once -run-dir holds runs, the estimate prices each from what its kind spent a run there; without,
// a task run at its cap and a pick run at pickAgentUSD and the classifier's.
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
	write("keyless/use_x/claude-code/0", "record.json", `{"schema_version":3,"case":"use/x","harness":{"name":"claude-code"},"agent_usd":0.04,"judge_usd":0.01}`)
	write("keyless/use_x/claude-code/1", "record.json", `{"schema_version":3,"case":"use/x","harness":{"name":"claude-code"},"agent_usd":0.06,"judge_usd":0.01}`)
	write("pick/s/p/claude-code/plain/0", "classification.json", `{"schema_version":3,"study":"s","harness":"claude-code","mode":"plain","cost_usd":0.054}`)
	rs, err := walkRuns(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := historyOf(rs)
	e := c.estimate([]string{"claude-code", "codex"}, 1, []string{modeKeyless}, true, h, 0.02)
	// claude-code's plain pick runs from history; its research runs (if any) and codex's at the default.
	k := len(c.Pick.Prompts) * max(c.Pick.Runs, 5)
	modes := 1
	if c.Pick.Research {
		modes = 2
	}
	want := 0.06 + c.limits().USD + float64(k)*0.054 + float64(2*modes-1)*float64(k)*(pickAgentUSD+0.02)
	if math.Abs(e.total()-want) > 1e-9 || e.fromHistory != 1+k {
		t.Errorf("estimate %+v (%.4f), want %.4f", e, e.total(), want)
	}
	if !strings.Contains(e.parts(), "priced from what the runs already in -run-dir spent") {
		t.Errorf("parts: %s", e.parts())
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
