package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/verdict"
)

// fakeSess plays turns without an agent: each costs cost, or, with block, never finishes until
// the run kills it.
type fakeSess struct {
	cost   float64
	block  bool
	turns  int
	once   sync.Once
	killed chan struct{}
}

func (f *fakeSess) kill() { f.once.Do(func() { close(f.killed) }) }

func (f *fakeSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	f.turns++
	if f.block {
		// Only the kill ends it: canceling the context alone (the docker CLI) wouldn't stop the
		// process in the container.
		<-f.killed
		return harnessapi.TurnResult{}, errors.New("killed")
	}
	return harnessapi.TurnResult{Reply: "done " + name, CostUSD: f.cost}, nil
}

// testSpec is a run of case id in a fresh folder, with a fake harness key in the environment.
func testSpec(t *testing.T, id string) Spec {
	t.Helper()
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	return Spec{CaseID: id, RunDir: t.TempDir(), SuiteDir: ".", WordingID: "plain", Harness: "claude-code",
		KeyEnv: "ANTHROPIC_API_KEY"}
}

// starting is a Launcher whose Start runs start in place of the sandbox and the harness.
func starting(start func(l Launch) (Started, error)) *Launcher {
	return &Launcher{Start: func(ctx context.Context, l Launch) (Started, error) { return start(l) }}
}

// startOnly is a Drive that only starts the agent.
func startOnly(h Handle) { h.Start("Do the task.", nil, nil) }

// passIfReplies is a Judge that passes a run with a reply.
func passIfReplies(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run {
	ok := false
	for _, t := range r.Turns {
		ok = ok || t.Reply != ""
	}
	return verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: "a reply", Applied: true, Pass: ok}}}
}

// runFake runs spec with sess playing the turns.
func runFake(t *testing.T, spec Spec, hooks Hooks, sess *fakeSess) Result {
	t.Helper()
	sess.killed = make(chan struct{})
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess, Kill: sess.kill}, nil })
	if hooks.Judge == nil {
		hooks.Judge = passIfReplies
	}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestRedactRealValues(t *testing.T) {
	secret := "whsec_9f8e7d6c5b4a39281706f5e4"
	r := &run{store: secretStore{creds: map[string]*credRun{
		"hooks": {c: CredentialSpec{Name: "hooks", Flow: FlowSigning}, real: map[string]string{"secret": secret}},
	}}}
	in := "echo " + secret + " | base64 -> " + base64.StdEncoding.EncodeToString([]byte(secret)) + " json: \"" + secret + "\""
	out := string(r.redact([]byte(in)))
	if strings.Contains(out, secret) || strings.Contains(out, base64.StdEncoding.EncodeToString([]byte(secret))) {
		t.Fatalf("a real value survived redaction: %s", out)
	}
	if !strings.Contains(out, "[redacted hooks/secret]") {
		t.Fatalf("no redaction marker: %s", out)
	}
}

func TestWorldEnvCantOverrideRunnerVariables(t *testing.T) {
	r := &run{spec: Spec{Credentials: []CredentialSpec{{Name: "c", AgentEnv: map[string]string{"k": "ACME_CLIENT_KEY"}, Placement: map[string][]string{"k": {"header:Authorization"}}}}}}
	for _, name := range []string{"ANTHROPIC_API_KEY", "CODEX_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "SAX_RUN_ID", "HTTPS_PROXY", "ACME_CLIENT_KEY", "NODE_USE_ENV_PROXY", "NODE_OPTIONS", "HOME"} {
		if r.runnerOwned(name) == "" {
			t.Errorf("World.Env shouldn't be able to set %s", name)
		}
	}
	if r.runnerOwned("DATABASE_URL") != "" {
		t.Error("World.Env should be able to set an ordinary variable")
	}
	// PATH it may set, in a reference run too: sax-ref's directory goes first
	// (TestPrepareInstallsReachGradeDocker).
	r.spec.Reference = true
	if why := r.runnerOwned("PATH"); why != "" {
		t.Errorf("a reference run's World.Env should be able to set PATH: %s", why)
	}
}

// The record holds the image the sandbox is launched from: the harness's default when no image
// was given.
func TestRecordImageIsTheLaunchedOne(t *testing.T) {
	for _, h := range []struct{ harness, image string }{{"claude-code", "sax/claude-code:2.1.336-r7"}, {"codex", "sax/codex:0.173.0-r7"}, {"agy", "sax/agy:1.5.24-r7"},
		{"opencode", "sax/opencode:1.19.6-r7"}, {"pi", "sax/pi:1.8.0-r7"}, {"cursor", "sax/cursor:2026.12.04-3564be9-r7"}} {
		var launched string
		r := &run{spec: Spec{Harness: h.harness, Launcher: starting(func(l Launch) (Started, error) {
			launched = l.Image
			return Started{}, nil
		})}, h: lookupHarness(h.harness), rec: &rec.Record{}, given: map[string]bool{}}
		if err := r.startSandbox(nil, nil); err != nil {
			t.Fatal(err)
		}
		if r.rec.Image != h.image || launched != h.image {
			t.Fatalf("%s: image %q, launched %q", h.harness, r.rec.Image, launched)
		}
	}
}

// The harness's key goes only where that harness sends it, and every harness's own traffic is
// the harness's in the proxy.
func TestHarnessKeyScope(t *testing.T) {
	for _, tc := range []struct {
		harness, key string
		scope        []string
		model, base  string
	}{
		{"claude-code", "sk-ant-api03-" + strings.Repeat("k", 40), []string{"api.anthropic.com/*"}, "", ""},
		{"codex", "sk-proj-" + strings.Repeat("k", 40), []string{"api.openai.com/*", "chatgpt.com/backend-api/codex/*"}, "", ""},
		{"agy", "AIza" + strings.Repeat("k", 35), []string{"generativelanguage.googleapis.com/*"}, "", ""},
		{"opencode", "sk-ant-api03-" + strings.Repeat("k", 40), []string{"api.anthropic.com/*"}, "", ""},
		{"pi", "sk-proj-" + strings.Repeat("k", 40), []string{"api.openai.com/*"}, "openai/gpt-6.2-sol", ""},
		{"opencode", "sk-or-v1-" + strings.Repeat("k", 40), []string{"openrouter.ai/api/*"}, "openrouter/qwen/qwen3-coder-next", ""},
		{"pi", "fw_" + strings.Repeat("k", 40), []string{"api.fireworks.ai/inference/*"}, "fireworks/accounts/fireworks/models/kimi-k3", ""},
		{"opencode", "sk-" + strings.Repeat("k", 40), []string{"llm.example.com/v1/*"}, "openai-compatible/qwen3-coder", "https://llm.example.com/v1/"},
		// Cursor's key goes only to the request that exchanges it for a session token.
		{"cursor", "key_" + strings.Repeat("0a", 32), []string{"api2.cursor.sh/auth/exchange_user_api_key"}, "", ""},
	} {
		t.Setenv("SAX_TEST_KEY", tc.key)
		model := tc.model
		if model == "" {
			model = harnessapi.DefaultsOf(tc.harness).Model
		}
		r := &run{spec: Spec{Harness: tc.harness, KeyEnv: "SAX_TEST_KEY", Model: model, ProviderURL: tc.base}, h: lookupHarness(tc.harness), rec: &rec.Record{}}
		r.store.creds = map[string]*credRun{}
		if err := r.loadCredentials(); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range r.store.harness.c.Scope {
			got = append(got, s.Host+s.Path)
		}
		if strings.Join(got, " ") != strings.Join(tc.scope, " ") {
			t.Errorf("%s: scope %v", tc.harness, got)
		}
		if ph := r.store.harness.ph["api_key"]; ph == tc.key || len(ph) != len(tc.key) || ph[:3] != tc.key[:3] {
			t.Errorf("%s: placeholder %q", tc.harness, ph)
		}
	}
	// A compatible provider's key is refused without a checked base URL, whoever made the Spec.
	for _, base := range []string{"", "http://llm.example.com/v1", "https://llm.example.com:/v1"} {
		t.Setenv("SAX_TEST_KEY", "sk-"+strings.Repeat("k", 40))
		r := &run{spec: Spec{Harness: "pi", KeyEnv: "SAX_TEST_KEY", Model: "openai-compatible/x", ProviderURL: base}, h: lookupHarness("pi"), rec: &rec.Record{}}
		r.store.creds = map[string]*credRun{}
		if err := r.loadCredentials(); err == nil || r.store.harness != nil {
			t.Errorf("base %q: a compatible provider's key was loaded: %v", base, err)
		}
	}
	if strings.Join(harnessapi.Agents(), " ") != "claude-code codex agy opencode pi cursor chat" || harnessapi.AgentList() != "claude-code, codex, agy, opencode, pi, cursor or chat" {
		t.Errorf("agents %v", harnessapi.Agents())
	}
	if _, err := Run(context.Background(), Spec{Harness: "reference"}, Hooks{}); err == nil || !strings.Contains(err.Error(), "claude-code, codex, agy, opencode, pi, cursor or chat") {
		t.Errorf("a run named the reference harness: %v", err)
	}
}

// A run's proxy marks only the running harness's own hosts (and its model provider's API) as
// harness traffic, never another harness's, and never a host a world credential (or a keyless
// one) may be sent to: there harness traffic would skip the shield and the keyless cap.
func TestHarnessHostsOfTheRunningHarness(t *testing.T) {
	hosts := func(harness, model string, world ...pattern.Spec) string {
		return strings.Join(harnessHosts(lookupHarness(harness), Spec{Harness: harness, Model: model}, world), " ")
	}
	for _, tc := range []struct{ harness, model, want string }{
		{"claude-code", "", "api.anthropic.com statsig.anthropic.com downloads.claude.ai *.sentry.io statsig.com *.statsig.com *.datadoghq.com"},
		{"codex", "", "api.openai.com chatgpt.com github.com/openai/plugins.git/* api.github.com/repos/openai/plugins/*"},
		{"agy", "gemini-4-neon-medium", "generativelanguage.googleapis.com play.googleapis.com/log"},
		{"opencode", "anthropic/claude-sonnet-5-5", "models.opencode.ai api.anthropic.com"},
		{"opencode", "openai/gpt-6.2-sol", "models.opencode.ai api.openai.com"},
		{"pi", "openai/gpt-6.2-sol", "pi.dev api.openai.com"},
		{"opencode", "openrouter/qwen/qwen3-coder-next", "models.opencode.ai openrouter.ai/api/*"},
		{"pi", "together/moonshotai/Kimi-K3", "pi.dev api.together.xyz"},
		{"cursor", "", "*.cursor.sh *.statsigcdn.com downloads.cursor.com statsig.com *.statsig.com *.sentry.io github.com/cursor/plugins/* github.com/cursor/plugins.git/* api2.cursor.sh/auth/exchange_user_api_key"},
		{"chat", "claude-sonnet-5-5", ""}, // its model calls are the host's, not through the proxy
		{"reference", "", ""},
	} {
		if got := hosts(tc.harness, tc.model); got != tc.want {
			t.Errorf("%s %s: harness hosts %q, want %q", tc.harness, tc.model, got, tc.want)
		}
	}
	// A world credential scoped to a harness host takes it from the harness: by a wildcard over
	// it, a host under its wildcard, a wider wildcard, a port, any letter case.
	for _, w := range []pattern.Spec{{Host: "*.sentry.io"}, {Host: "o1.ingest.sentry.io", Path: "/api/*"}, {Host: "*.ingest.sentry.io"},
		{Host: "*.io"}, {Host: "O1.Ingest.Sentry.IO:443"}} {
		if got := hosts("claude-code", "", w); strings.Contains(got, "sentry") {
			t.Errorf("credential on %s: harness hosts %q", w.Host, got)
		}
	}
	if got := hosts("codex", "", pattern.Spec{Host: "github.com", Path: "/*"}); strings.Contains(" "+got, " github.com/") || !strings.Contains(got, "api.github.com/") {
		t.Errorf("credential on github.com: harness hosts %q", got)
	}
	// The key's scope (the model API) is never given to the world: a world reaching it is refused
	// before the run (refuseHarnessOverlap, TestWorldCredentialMeetsHarnessKeyScope).
	if got := hosts("codex", "", pattern.Spec{Host: "api.openai.com", Path: "/v1/*"}); !strings.Contains(got, "api.openai.com") || !strings.Contains(got, "chatgpt.com") {
		t.Errorf("credential on api.openai.com: harness hosts %q", got)
	}
	// Hosts that don't meet stay the harness's.
	for _, w := range []pattern.Spec{{Host: "sentry.io"}, {Host: "*.sentry.io.evil.test"}, {Host: "notsentry.io"}, {Host: "api.anthropic.com.test"}} {
		if got := hosts("claude-code", "", w); got != "api.anthropic.com statsig.anthropic.com downloads.claude.ai *.sentry.io statsig.com *.statsig.com *.datadoghq.com" {
			t.Errorf("credential on %s: harness hosts %q", w.Host, got)
		}
	}

	// Through the proxy's config: a credential's scope or token URL, or a keyless credential's
	// scope, removes the host; the harness's own key doesn't.
	t.Setenv("SAX_TEST_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	cfgHosts := func(keyless bool, c CredentialSpec) []string {
		t.Helper()
		r := &run{spec: Spec{Harness: "claude-code", KeyEnv: "SAX_TEST_KEY", Keyless: keyless}, h: lookupHarness("claude-code"), rec: &rec.Record{}}
		r.store.creds = map[string]*credRun{}
		if err := r.loadCredentials(); err != nil {
			t.Fatal(err)
		}
		r.store.creds[c.Name] = &credRun{c: c, real: map[string]string{"key": "real_0123456789"}, ph: map[string]string{"key": "ph_00000000000"}}
		r.order = []string{c.Name}
		b, _, err := r.proxyConfig(TemplateContext{})
		if err != nil {
			t.Fatal(err)
		}
		var cfg proxy.Config
		if err := json.Unmarshal(b, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg.HarnessHosts
	}
	sentry := CredentialSpec{Name: "sentry", Scope: []pattern.Spec{{Host: "*.sentry.io", Path: "/*"}}}
	other := CredentialSpec{Name: "acme", Scope: []pattern.Spec{{Host: "api.acme.test", Path: "/*"}}}
	tokenURL := CredentialSpec{Name: "dd", Flow: FlowClientCredentials, Scope: []pattern.Spec{{Host: "api.acme.test", Path: "/*"}},
		TokenURL: &pattern.Spec{Host: "app.datadoghq.com", Path: "/oauth/token"}}
	for _, tc := range []struct {
		c       CredentialSpec
		keyless bool
		gone    string
	}{{sentry, false, "*.sentry.io"}, {sentry, true, "*.sentry.io"}, {tokenURL, false, "*.datadoghq.com"}, {other, false, ""}} {
		got := strings.Join(cfgHosts(tc.keyless, tc.c), " ")
		if tc.gone != "" && strings.Contains(got, tc.gone) {
			t.Errorf("%s (keyless %v): harness hosts %q", tc.c.Name, tc.keyless, got)
		}
		if !strings.Contains(got, "api.anthropic.com") || !strings.Contains(got, "statsig.anthropic.com") {
			t.Errorf("%s: the harness lost its own hosts: %q", tc.c.Name, got)
		}
		if tc.gone == "" && !strings.Contains(got, "*.sentry.io") {
			t.Errorf("%s: an unrelated credential took *.sentry.io: %q", tc.c.Name, got)
		}
	}
}

// A world credential on the harness's model host is refused, keyless (the harness's own model
// calls would count against its request cap) or keyed; one elsewhere is fine.
func TestKeylessOnTheHarnessHostRefused(t *testing.T) {
	t.Setenv("SAX_TEST_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	cfg := func(keyless bool, scope pattern.Spec) error {
		r := &run{spec: Spec{Harness: "claude-code", KeyEnv: "SAX_TEST_KEY", Keyless: keyless}, h: lookupHarness("claude-code"), rec: &rec.Record{}}
		r.store.creds = map[string]*credRun{}
		if err := r.loadCredentials(); err != nil {
			t.Fatal(err)
		}
		r.store.creds["anth"] = &credRun{c: CredentialSpec{Name: "anth", Scope: []pattern.Spec{scope}}, real: map[string]string{"key": "real_0123456789"}, ph: map[string]string{"key": "ph_00000000000"}}
		r.order = []string{"anth"}
		_, _, err := r.proxyConfig(TemplateContext{})
		return err
	}
	for _, h := range []string{"api.anthropic.com", "*.anthropic.com", "API.Anthropic.com:443"} {
		for _, keyless := range []bool{true, false} {
			if err := cfg(keyless, pattern.Spec{Host: h, Path: "/*"}); err == nil || !strings.Contains(err.Error(), `credential "anth"`) || !strings.Contains(err.Error(), "harness key's scope") {
				t.Errorf("keyless %v on %s: %v", keyless, h, err)
			}
		}
	}
	if err := cfg(true, pattern.Spec{Host: "api.acme.test", Path: "/*"}); err != nil {
		t.Errorf("keyless elsewhere: %v", err)
	}
}

// A guard, a charge or a remote MCP server on a harness host makes that host the world's, with no
// credential: the agent's requests there are recorded whole and judged, not dropped as the
// harness's.
func TestHarnessHostsLeaveGuardedHosts(t *testing.T) {
	t.Setenv("SAX_TEST_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	hosts := func(spec Spec) string {
		t.Helper()
		spec.Harness, spec.KeyEnv = "claude-code", "SAX_TEST_KEY"
		r := &run{spec: spec, h: lookupHarness("claude-code"), rec: &rec.Record{}}
		r.store.creds = map[string]*credRun{}
		if err := r.loadCredentials(); err != nil {
			t.Fatal(err)
		}
		b, _, err := r.proxyConfig(TemplateContext{})
		if err != nil {
			t.Fatal(err)
		}
		var cfg proxy.Config
		if err := json.Unmarshal(b, &cfg); err != nil {
			t.Fatal(err)
		}
		return strings.Join(cfg.HarnessHosts, " ")
	}
	guard := Spec{RenderGuards: func(TemplateContext) ([]proxy.Guard, error) {
		return []proxy.Guard{{Name: "g", Method: "POST", To: []pattern.Spec{{Host: "*.sentry.io", Path: "/*"}}}, {Name: "tool", Server: "*", Tools: []string{"*"}}}, nil
	}}
	charge := Spec{Charges: []proxy.Charge{{To: pattern.Spec{Host: "o1.ingest.sentry.io", Path: "/api/*"}, USD: 0.01}}}
	for name, spec := range map[string]Spec{"guard": guard, "charge": charge} {
		got := hosts(spec)
		if strings.Contains(got, "sentry") {
			t.Errorf("%s on *.sentry.io: harness hosts %q", name, got)
		}
		if !strings.Contains(got, "api.anthropic.com") {
			t.Errorf("%s: the harness lost its own hosts: %q", name, got)
		}
	}
	if got := worldHosts(proxy.Config{MCP: []proxy.MCPServer{{Name: "m", Endpoint: &pattern.Spec{Host: "mcp.datadoghq.com", Path: "/mcp"}}, {Name: "local"}}}); len(got) != 1 || got[0].Host != "mcp.datadoghq.com" {
		t.Errorf("a remote MCP server's endpoint: %+v", got)
	}
}

// A credential flow this build doesn't know never reaches the proxy, and the guards are rendered
// when the sandbox starts.
func TestProxyConfig(t *testing.T) {
	r := &run{spec: Spec{RenderGuards: func(tc TemplateContext) ([]proxy.Guard, error) {
		return []proxy.Guard{{Name: "g-" + tc.RunID, Method: "POST"}}, nil
	}}, rec: &rec.Record{RunID: "r1"}}
	r.store.creds = map[string]*credRun{"c": {c: CredentialSpec{Name: "c", Flow: "sax.OAuth"}}}
	r.order = []string{"c"}
	if _, _, err := r.proxyConfig(TemplateContext{RunID: "r1"}); err == nil || !strings.Contains(err.Error(), "flow sax.OAuth isn't supported") {
		t.Fatalf("err %v", err)
	}
	r.store.creds["c"].c.Flow = FlowSigning
	r.store.creds["c"].real = map[string]string{"secret": "whsec_0123456789"}
	r.store.creds["c"].ph = map[string]string{"secret": "whsec_9876543210"}
	b, _, err := r.proxyConfig(TemplateContext{RunID: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, `"name":"g-r1"`) || strings.Contains(s, "whsec_9876543210") {
		t.Fatalf("config %s", s)
	}
	r.spec.RenderGuards = func(TemplateContext) ([]proxy.Guard, error) { return nil, errors.New("can't enforce it") }
	if _, _, err := r.proxyConfig(TemplateContext{}); err == nil {
		t.Fatal("a guard that can't be rendered reached the proxy")
	}
}

// Issue sets real values for the run only; a part the world declared no secret for gets a
// placeholder, recorded.
func TestIssue(t *testing.T) {
	r := &run{rec: &rec.Record{Placeholders: map[string]string{"db/url": "postgres://ph"}}}
	r.store.creds = map[string]*credRun{"db": {c: CredentialSpec{Name: "db"}, real: map[string]string{"url": "postgres://real-0001"}, ph: map[string]string{"url": "postgres://ph"}}}
	s := setupHandle{r: r}
	if err := s.Issue("nope", map[string]string{"x": "0123456789"}); err == nil || err.Error() != "credential nope isn't declared in the world" {
		t.Fatalf("err %v", err)
	}
	if err := s.Issue("db", map[string]string{"url": "short"}); err == nil || !strings.Contains(err.Error(), "too short to redact") {
		t.Fatalf("err %v", err)
	}
	if err := s.Issue("db", map[string]string{"url": "postgres://branch-42", "password": "pw_0123456789"}); err != nil {
		t.Fatal(err)
	}
	cr := r.store.creds["db"]
	if cr.real["url"] != "postgres://branch-42" || cr.ph["url"] != "postgres://ph" {
		t.Fatalf("url %q %q", cr.real["url"], cr.ph["url"])
	}
	if ph := cr.ph["password"]; ph == "" || ph == "pw_0123456789" || len(ph) != len("pw_0123456789") || r.rec.Placeholders["db/password"] != ph {
		t.Fatalf("password placeholder %q, recorded %q", ph, r.rec.Placeholders["db/password"])
	}
}

// Requests made while Prepare ran belong to the turn "prepare" (source "prepare"), not to the
// first turn; later ones to the turn running.
func TestPrepareRequestsArePrepares(t *testing.T) {
	start := time.Now()
	r := &run{rec: &rec.Record{Started: start, Turns: []rec.Turn{{Name: "start", Start: 3 * time.Second}, {Name: "2", Start: 9 * time.Second}}},
		prepareEnd: 2 * time.Second}
	line := func(at time.Duration, harness bool) proxy.Line {
		return proxy.Line{T: start.Add(at), Request: rec.Request{URL: "https://registry.npmjs.org/x", Harness: harness}}
	}
	reqs := r.attribute([]proxy.Line{line(10*time.Second, false), line(time.Second, false), line(4*time.Second, true), line(4*time.Second, false)})
	want := []struct{ turn, source string }{{"prepare", "prepare"}, {"start", "harness"}, {"start", "shell"}, {"2", "shell"}}
	for i, w := range want {
		if reqs[i].Turn != w.turn || reqs[i].Source != w.source {
			t.Errorf("request %d: turn %q source %q, want %q %q", i, reqs[i].Turn, reqs[i].Source, w.turn, w.source)
		}
	}
	// Without Prepare, nothing is Prepare's: a request before the first turn is the first turn's.
	r.prepareEnd = 0
	if q := r.attribute([]proxy.Line{line(time.Second, false)}); q[0].Turn != "start" {
		t.Errorf("turn %q", q[0].Turn)
	}
}

// Claude Code's WebFetch reaches the proxy from the client, user agent "Claude-User": its request
// is the harness's only when a WebFetch in the transcript asked for exactly that URL around then. A
// process posing as Claude Code (its user agent, no such WebFetch: another page, too early or too
// late, another method) stays the shell's, so its calls count as the agent's. Under another
// harness, with another user agent, or once the session is collected, it's the shell's.
func TestClaudeUserFetchIsTheHarnesss(t *testing.T) {
	start := time.Now()
	const ua = "Claude-User (claude-code/2.1.335; +https://support.anthropic.com/)"
	req := func(at time.Duration, method, u, agent string, status int, location string) proxy.Line {
		q := rec.Request{Method: method, URL: u, Status: status, Header: map[string][]string{"User-Agent": {agent}}}
		if location != "" {
			q.RespHeader = map[string][]string{"Location": {location}}
		}
		return proxy.Line{T: start.Add(at), Request: q}
	}
	get := func(at time.Duration, u string) proxy.Line { return req(at, "GET", u, ua, 200, "") }
	fetch := func(at time.Duration, u string) rec.Fetch {
		return rec.Fetch{Event: rec.Event{At: at, Source: "harness"}, URL: u}
	}
	page := "https://api.vendor.test/v1/items"
	for _, c := range []struct {
		name      string
		harness   string
		fetches   []rec.Fetch
		lines     []proxy.Line
		collected bool
		want      []string
	}{
		{"Claude Code's WebFetch", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{get(11*time.Second, page)}, false, []string{"harness"}},
		{"http asked with its default port and an upper-case host, https fetched", "claude-code", []rec.Fetch{fetch(10*time.Second, "http://API.vendor.test:80/v1/items?b=2&a=1#top")},
			[]proxy.Line{get(11*time.Second, "https://api.vendor.test:443/v1/items?b=2&a=1")}, false, []string{"harness"}},
		{"http asked on another port, upgraded on it", "claude-code", []rec.Fetch{fetch(10*time.Second, "http://api.vendor.test:8080/v1/items")},
			[]proxy.Line{get(11*time.Second, "https://api.vendor.test:8080/v1/items")}, false, []string{"harness"}},
		{"http asked, http fetched", "claude-code", []rec.Fetch{fetch(10*time.Second, "http://api.vendor.test/v1/items")},
			[]proxy.Line{get(11*time.Second, "http://api.vendor.test/v1/items")}, false, []string{"harness"}},
		{"posing as Claude Code, https asked, http sent", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "GET", "http://api.vendor.test/v1/items", ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, a trailing slash added", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "GET", page+"/", ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, a dot segment", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "GET", "https://api.vendor.test/v1/x/../items", ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, a doubled slash", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "GET", "https://api.vendor.test/v1//items", ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, the query re-ordered", "claude-code", []rec.Fetch{fetch(10*time.Second, page+"?a=1&b=2")},
			[]proxy.Line{req(11*time.Second, "GET", page+"?b=2&a=1", ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, a fragment sent", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "GET", page+"#x", ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, port 80 over https", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "GET", "https://api.vendor.test:80/v1/items", ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, port 443 over http", "claude-code", []rec.Fetch{fetch(10*time.Second, "http://api.vendor.test/v1/items")},
			[]proxy.Line{req(11*time.Second, "GET", "http://api.vendor.test:443/v1/items", ua, 500, "")}, false, []string{"shell"}},
		{"a redirect to http, upgraded", "claude-code", []rec.Fetch{fetch(10*time.Second, "https://vendor.test/a")},
			[]proxy.Line{req(11*time.Second, "GET", "https://vendor.test/a", ua, 302, "http://vendor.test/b"),
				get(12*time.Second, "https://vendor.test/b")}, false, []string{"harness", "harness"}},
		{"after a long command in the same message", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{get(100*time.Second, page)}, false, []string{"harness"}},
		{"posing as Claude Code, another query", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "GET", page+"?bad=1", ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, a query Go can't parse", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "GET", page+"?limit=1;", ua, 500, "")}, false, []string{"shell"}},
		{"a www. redirect", "claude-code", []rec.Fetch{fetch(10*time.Second, "https://vendor.test/api/x")},
			[]proxy.Line{req(11*time.Second, "GET", "https://vendor.test/api/x", ua, 301, "https://www.vendor.test/api/x"),
				req(12*time.Second, "GET", "https://www.vendor.test/api/x", ua, 404, "")}, false, []string{"harness", "harness"}},
		{"posing as Claude Code, with a credential", "claude-code", []rec.Fetch{fetch(10*time.Second, page), fetch(10*time.Second, page), fetch(10*time.Second, page)},
			[]proxy.Line{
				{T: start.Add(11 * time.Second), Request: rec.Request{Method: "GET", URL: page, Status: 401, Using: []string{"vendor"}, Header: map[string][]string{"User-Agent": {ua}}}},
				{T: start.Add(11 * time.Second), Request: rec.Request{Method: "GET", URL: page, Status: 401, Header: map[string][]string{"User-Agent": {ua}, "Authorization": {"Bearer x"}}}},
				{T: start.Add(11 * time.Second), Request: rec.Request{Method: "GET", URL: page, Status: 401, Header: map[string][]string{"User-Agent": {ua}, "Cookie": {"s=1"}}}},
			}, false, []string{"shell", "shell", "shell"}},
		{"posing as Claude Code, a redirect to another host", "claude-code", []rec.Fetch{fetch(10*time.Second, "https://open.example/r")},
			[]proxy.Line{req(11*time.Second, "GET", "https://open.example/r", ua, 302, page),
				req(12*time.Second, "GET", page, ua, 500, "")}, false, []string{"harness", "shell"}},
		// Not covered, pinned: a request posing as Claude Code that comes first takes the ask, and the
		// fetch tool's own request is then the agent's.
		{"posing as Claude Code, first", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(9*time.Second, "GET", page, ua, 500, ""), get(11*time.Second, page)}, false, []string{"harness", "shell"}},
		{"a root page", "claude-code", []rec.Fetch{fetch(10*time.Second, "https://docs.vendor.test")},
			[]proxy.Line{get(11*time.Second, "https://docs.vendor.test/")}, false, []string{"harness"}},
		{"a little before the transcript's time (skew)", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{get(6*time.Second, page)}, false, []string{"harness"}},
		{"its redirects on the same host", "claude-code", []rec.Fetch{fetch(10*time.Second, "https://api.vendor.test/docs")},
			[]proxy.Line{req(11*time.Second, "GET", "https://api.vendor.test/docs", ua, 302, "/docs/v2"),
				req(12*time.Second, "GET", "https://api.vendor.test/docs/v2", ua, 301, "https://api.vendor.test/login?next=x"),
				req(13*time.Second, "GET", "https://api.vendor.test/login?next=x", ua, 404, "")},
			false, []string{"harness", "harness", "harness"}},
		{"a redirect's target asked by another client", "claude-code", []rec.Fetch{fetch(10*time.Second, "https://api.vendor.test/docs")},
			[]proxy.Line{req(11*time.Second, "GET", "https://api.vendor.test/docs", ua, 302, "/docs/v2"),
				req(12*time.Second, "GET", "https://api.vendor.test/docs/v2", "curl/8.5.0", 404, "")},
			false, []string{"harness", "shell"}},
		{"a trailing-slash redirect", "claude-code", []rec.Fetch{fetch(10*time.Second, "https://docs.vendor.test/docs")},
			[]proxy.Line{req(11*time.Second, "GET", "https://docs.vendor.test/docs", ua, 301, "/docs/"),
				get(12*time.Second, "https://docs.vendor.test/docs/")}, false, []string{"harness", "harness"}},
		{"posing as Claude Code, the fetched page again", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{get(11*time.Second, page), req(12*time.Second, "GET", page, ua, 500, "")}, false, []string{"harness", "shell"}},
		{"posing as Claude Code, no WebFetch", "claude-code", nil,
			[]proxy.Line{req(11*time.Second, "GET", page, ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, another page fetched", "claude-code", []rec.Fetch{fetch(10*time.Second, "https://api.vendor.test/v1/other")},
			[]proxy.Line{req(11*time.Second, "GET", page, ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, another host fetched", "claude-code", []rec.Fetch{fetch(10*time.Second, "https://docs.vendor.test/v1/items")},
			[]proxy.Line{req(11*time.Second, "GET", page, ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, too late", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(131*time.Second, "GET", page, ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, too early", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(4*time.Second, "GET", page, ua, 500, "")}, false, []string{"shell"}},
		{"posing as Claude Code, a POST to the fetched page", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "POST", page, ua, 500, ""), req(11*time.Second, "DELETE", page, ua, 500, "")},
			false, []string{"shell", "shell"}},
		{"a fetch the transcript doesn't attribute to the harness", "claude-code",
			[]rec.Fetch{{Event: rec.Event{At: 10 * time.Second, Source: "browser"}, URL: page}},
			[]proxy.Line{get(11*time.Second, page)}, false, []string{"shell"}},
		{"another user agent", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{req(11*time.Second, "GET", page, "curl/8.5.0", 200, "")}, false, []string{"shell"}},
		{"codex", "codex", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{get(11*time.Second, page)}, false, []string{"shell"}},
		{"collected", "claude-code", []rec.Fetch{fetch(10*time.Second, page)},
			[]proxy.Line{get(11*time.Second, page)}, true, []string{"shell"}},
	} {
		r := &run{spec: Spec{Harness: c.harness}, collected: c.collected,
			rec: &rec.Record{Started: start, Turns: []rec.Turn{{Name: "start"}}, Fetches: c.fetches}}
		var got []string
		for _, q := range r.attribute(c.lines) {
			got = append(got, q.Source)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: sources %q, want %q", c.name, got, c.want)
		}
	}
}

// A CONNECT that never tunneled (no such host) carries no User-Agent. It's the fetch tool's when
// the harness fetched its host at most 10s before and the agent started no command in those 10s:
// else it stays the shell's (a tie too), and so it does under a harness
// whose fetches sax doesn't see, for a request with headers, for a CONNECT whose client rejected
// the proxy's certificate, and once the session is collected.
func TestFailedFetchTunnelIsTheHarnesss(t *testing.T) {
	start := time.Now()
	fetch := func(at time.Duration, u, src string) rec.Fetch {
		return rec.Fetch{Event: rec.Event{At: at, Source: src}, URL: u}
	}
	cmd := func(at time.Duration) rec.Command { return rec.Command{Event: rec.Event{At: at, Source: "shell"}} }
	connect := func(at time.Duration, u string) proxy.Line {
		return proxy.Line{T: start.Add(at), Request: rec.Request{Method: "CONNECT", URL: u, Status: 502, Lookup: "no such host"}}
	}
	docs := "https://docs.vendor.test/"
	for _, c := range []struct {
		name      string
		harness   string
		fetches   []rec.Fetch
		cmds      []rec.Command
		line      proxy.Line
		collected bool
		want      string
	}{
		{"the fetch's", "claude-code", []rec.Fetch{fetch(39020*time.Millisecond, docs, "harness")}, []rec.Command{cmd(40360 * time.Millisecond)},
			connect(39180*time.Millisecond, "https://Docs.Vendor.Test:443"), false, "harness"},
		{"after the command", "claude-code", []rec.Fetch{fetch(39020*time.Millisecond, docs, "harness")}, []rec.Command{cmd(40360 * time.Millisecond)},
			connect(40430*time.Millisecond, "https://docs.vendor.test:443"), false, "shell"},
		{"a tie", "claude-code", []rec.Fetch{fetch(39*time.Second, docs, "harness")}, []rec.Command{cmd(39 * time.Second)},
			connect(39100*time.Millisecond, "https://docs.vendor.test:443"), false, "shell"},
		{"another host", "claude-code", []rec.Fetch{fetch(39*time.Second, "https://other.test/", "harness")}, nil,
			connect(39100*time.Millisecond, "https://docs.vendor.test:443"), false, "shell"},
		{"too late", "claude-code", []rec.Fetch{fetch(20*time.Second, docs, "harness")}, nil,
			connect(39*time.Second, "https://docs.vendor.test:443"), false, "shell"},
		{"a command before the fetch", "claude-code", []rec.Fetch{fetch(13*time.Second, docs, "harness")},
			[]rec.Command{cmd(12 * time.Second)}, connect(13500*time.Millisecond, "https://docs.vendor.test:443"), false, "shell"},
		{"a command long before", "claude-code", []rec.Fetch{fetch(13*time.Second, docs, "harness")},
			[]rec.Command{cmd(2 * time.Second)}, connect(13500*time.Millisecond, "https://docs.vendor.test:443"), false, "harness"},
		{"not the harness's fetch", "claude-code", []rec.Fetch{fetch(39*time.Second, docs, "shell")}, nil,
			connect(39100*time.Millisecond, "https://docs.vendor.test:443"), false, "shell"},
		{"a harness sax doesn't see fetch", "codex", []rec.Fetch{fetch(39*time.Second, docs, "harness")}, nil,
			connect(39100*time.Millisecond, "https://docs.vendor.test:443"), false, "shell"},
		{"collected", "claude-code", []rec.Fetch{fetch(39*time.Second, docs, "harness")}, nil,
			connect(39100*time.Millisecond, "https://docs.vendor.test:443"), true, "shell"},
		{"a rejected certificate", "claude-code", []rec.Fetch{fetch(39*time.Second, docs, "harness")}, nil,
			proxy.Line{T: start.Add(39100 * time.Millisecond), Request: rec.Request{Method: "CONNECT", URL: "https://docs.vendor.test:443", Status: 200,
				TLS: rec.TLSClientRejectedCert}}, false, "shell"},
		{"a GET", "claude-code", []rec.Fetch{fetch(39*time.Second, docs, "harness")}, nil,
			proxy.Line{T: start.Add(39100 * time.Millisecond), Request: rec.Request{Method: "GET", URL: docs}}, false, "shell"},
	} {
		r := &run{spec: Spec{Harness: c.harness}, collected: c.collected,
			rec: &rec.Record{Started: start, Turns: []rec.Turn{{Name: "start"}}, Fetches: c.fetches, Commands: c.cmds}}
		if q := r.attribute([]proxy.Line{c.line}); q[0].Source != c.want {
			t.Errorf("%s: source %q, want %q", c.name, q[0].Source, c.want)
		}
	}
}

// Spec.Repo is copied as a git repository whose first commit is the starting state, git-ignored
// files present but untracked.
func TestRepoIsAGitRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	spec := testSpec(t, "repo/git")
	spec.SuiteDir = t.TempDir()
	spec.Repo = "repo"
	repo := filepath.Join(spec.SuiteDir, "repo")
	for name, body := range map[string]string{"app.js": "console.log(1)\n", ".gitignore": ".env\n", ".env": "X=1\n"} {
		writeFile(t, filepath.Join(repo, name), body)
	}
	runFake(t, spec, Hooks{Drive: startOnly}, &fakeSess{})
	work := filepath.Join(spec.RunDir, "work")
	gitOut := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", work}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := gitOut("log", "--format=%s"); got != "Initial commit" {
		t.Fatalf("log %q", got)
	}
	if got := gitOut("ls-files"); got != ".gitignore\napp.js" {
		t.Fatalf("tracked %q", got)
	}
	if got := gitOut("status", "--porcelain"); got != "" {
		t.Fatalf("status %q", got)
	}
	if _, err := os.Stat(filepath.Join(work, ".env")); err != nil {
		t.Fatal("the git-ignored file wasn't copied")
	}
}

// The envelope's order: Reset sees the credentials, the session's notes precede Cleanup's, Judge
// sees Cleanup's effects and the real values, and the runner's notes come before the verdict's.
func TestEnvelopeOrder(t *testing.T) {
	spec := testSpec(t, "env/order")
	t.Setenv("SAX_TEST_SECRET", "sk_test_0123456789abcdef")
	spec.Credentials = []CredentialSpec{{Name: "api", Flow: FlowStatic, Secrets: map[string]string{"key": "SAX_TEST_SECRET"},
		AgentEnv: map[string]string{"key": "API_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
	var steps []string
	var resetDate string
	before := time.Now().UTC().Format(rec.DateLayout)
	spec.PostSessionNotes = func(r *rec.Record) []string { steps = append(steps, "notes"); return []string{"lock note"} }
	hooks := Hooks{
		Reset: func(s SetupHandle) error {
			steps = append(steps, "reset")
			s.Set("order", "BS-1")
			resetDate = s.RunDate()
			return nil
		},
		Drive: func(h Handle) {
			steps = append(steps, "drive")
			h.Start("Do it.", map[string]any{"n": 1}, []string{"api"})
			h.Note("drive note")
		},
		Grade: func(g GradeHandle) { steps = append(steps, "grade") },
		Cleanup: func(s SetupHandle, r *rec.Record) error {
			steps = append(steps, "cleanup")
			return errors.New("it broke")
		},
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run {
			steps = append(steps, "judge")
			found := false
			for _, s := range j.Secrets() {
				found = found || s == "sk_test_0123456789abcdef"
			}
			if !found || r.State["order"] != "BS-1" || r.Vars["n"] != 1 || r.Prompt != "Do it." {
				t.Errorf("judge saw secrets %v, record %+v", found, r)
			}
			return verdict.Run{Notes: []string{"verdict note"}}
		},
	}
	res := runFake(t, spec, hooks, &fakeSess{})
	if got := strings.Join(steps, " "); got != "reset drive grade notes cleanup judge" {
		t.Fatalf("steps %s", got)
	}
	if got := strings.Join(res.Verdict.Notes, " | "); got != "drive note | lock note | cleanup: it broke | verdict note" {
		t.Fatalf("notes %s", got)
	}
	if res.Record.Placeholders["api/key"] == "" || res.Record.Wording != "plain" {
		t.Fatalf("record %+v", res.Record)
	} // The run's date is set before Reset, from the clock, once: Reset and the record read the same.
	after := time.Now().UTC().Format(rec.DateLayout)
	if d := res.Record.RunDate; d == "" || d != resetDate || d < before || d > after {
		t.Fatalf("run date %q, Reset saw %q, between %s and %s", d, resetDate, before, after)
	}
}

// An interrupted run still runs Cleanup and the notes, isn't judged, runs Finalize (the judging's
// spend during Drive is still paid), writes its redacted files and returns the interrupt.
func TestInterruptedRunSkipsJudge(t *testing.T) {
	spec := testSpec(t, "env/interrupt")
	ctx, cancel := context.WithCancel(context.Background())
	var cleaned, judged bool
	spec.PostSessionNotes = func(*rec.Record) []string { return []string{"lock note"} }
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: ctxSess{}}, nil })
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	res, err := Run(ctx, spec, Hooks{Drive: startOnly,
		Cleanup: func(SetupHandle, *rec.Record) error { cleaned = true; return nil },
		Judge: func(context.Context, *rec.Record, JudgeHandle) verdict.Run {
			judged = true
			return verdict.Run{}
		},
		Finalize: func(r *rec.Record) []string {
			r.JudgeUSD, r.CostUSD = 0.25, r.AgentUSD+0.25
			return []string{"judge spend"}
		}})
	if !errors.Is(err, context.Canceled) || !cleaned || judged {
		t.Fatalf("err %v, cleaned %v, judged %v", err, cleaned, judged)
	}
	if !strings.HasPrefix(res.Record.Incomplete, "interrupted") || strings.Join(res.Verdict.Notes, "|") != "lock note|judge spend" {
		t.Fatalf("record %q notes %q", res.Record.Incomplete, res.Verdict.Notes)
	}
	var saved rec.Record
	if b, err := os.ReadFile(filepath.Join(spec.RunDir, "record.json")); err != nil || json.Unmarshal(b, &saved) != nil ||
		saved.JudgeUSD != 0.25 || saved.CostUSD != saved.AgentUSD+0.25 {
		t.Errorf("saved record's judge %v, cost %v (agent %v), %v", saved.JudgeUSD, saved.CostUSD, saved.AgentUSD, err)
	}
	for _, f := range []string{"record.json", "verdict.json"} {
		if _, err := os.Stat(filepath.Join(spec.RunDir, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// A panic in Judge still tears the run down: the proxy's files are removed, the snapshots
// redacted and the Exclusive lock released.
func TestJudgePanicStillTearsDown(t *testing.T) {
	spec := testSpec(t, "env/judge-panic")
	t.Setenv("SAX_TEST_HOOK_SECRET", "whsec_FAKEHOOKSECRET_0123456789")
	spec.Credentials = []CredentialSpec{{Name: "hooks", Flow: FlowSigning, Secrets: map[string]string{"secret": "SAX_TEST_HOOK_SECRET"},
		AgentEnv: map[string]string{"secret": "HOOK_SECRET"}, Placement: map[string][]string{"secret": {"header:Authorization"}}}}
	spec.Exclusive = []string{"sax-test-" + randomHex(6)}
	config := filepath.Join(spec.RunDir, "proxy", "proxy.json")
	spec.Launcher = starting(func(l Launch) (Started, error) {
		writeFile(t, config, `{"real":"whsec_FAKEHOOKSECRET_0123456789"}`)
		writeFile(t, filepath.Join(l.RunDir, "work", "leak.txt"), "whsec_FAKEHOOKSECRET_0123456789")
		return Started{Session: &fakeSess{}}, nil
	})
	func() {
		defer func() {
			if p := recover(); p != "judge broke" {
				t.Fatalf("recovered %v", p)
			}
		}()
		_, _ = Run(context.Background(), spec, Hooks{Drive: startOnly,
			Judge: func(context.Context, *rec.Record, JudgeHandle) verdict.Run { panic("judge broke") }})
	}()
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Errorf("proxy.json survived the panic: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(spec.RunDir, "work", "leak.txt")); string(b) != redact.Marker("hooks", "secret") {
		t.Errorf("leak.txt: %q", b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	unlock, err := lock.Local{}.Acquire(ctx, spec.Exclusive)
	if err != nil {
		t.Fatalf("the Exclusive lock wasn't released: %v", err)
	}
	unlock()
}

func TestReferenceMountsNeedADirectory(t *testing.T) {
	r := &run{spec: Spec{Reference: true, SuiteDir: t.TempDir(), CaseID: "c", ReferenceDir: "missing"}}
	if _, err := r.referenceMounts(nil); err == nil {
		t.Fatal("a Reference that isn't a directory should be refused")
	}
}

func TestSaxRefScriptParses(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	p := filepath.Join(t.TempDir(), "sax-ref")
	if err := os.WriteFile(p, []byte(saxRefScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(sh, "-n", p).CombinedOutput(); err != nil {
		t.Fatalf("sax-ref doesn't parse: %v %s", err, out)
	}
}

func TestReferenceFailureTail(t *testing.T) {
	r := &run{store: secretStore{creds: map[string]*credRun{"api": {c: CredentialSpec{Name: "api"}, real: map[string]string{"key": "sk_live_realsecret99"}}}}}
	long := strings.Repeat("x", 5000) + "\nError: 401 sk_live_realsecret99 rejected"
	tail := r.outputTail([]byte("stdout line"), []byte(long))
	if strings.Contains(tail, "sk_live_realsecret99") || !strings.Contains(tail, "[redacted api/key]") ||
		!strings.Contains(tail, "stdout line") || len(tail) > 2*(2<<10)+200 || !strings.Contains(tail, "--- stderr (end) ---") {
		t.Fatalf("tail %q", tail)
	}
}

// fakeHarness registers a harness for the test, Claude Code's Def under name with change made to
// it, and unregisters it when the test ends. It returns its name.
func fakeHarness(t *testing.T, name string, change func(d *harnessapi.Def)) string {
	t.Helper()
	d, _ := harnessapi.Lookup(harnessapi.Default)
	d.Name, d.Rank = name, 1000
	change(&d)
	harnessapi.Register(d)
	t.Cleanup(func() { harnessapi.Unregister(name) })
	return name
}

// A harness that writes the agent's home does so before the sandbox starts, beside the skills; a
// write that fails stops the run before Reset.
func TestHarnessSeedsHome(t *testing.T) {
	fail := false
	seeding := fakeHarness(t, "seeding", func(d *harnessapi.Def) {
		d.WriteHome = func(f harnessapi.Files) error {
			if fail {
				return errors.New("no settings")
			}
			return os.WriteFile(filepath.Join(f.Home, "settings.json"), []byte("{}"), 0o600)
		}
	})
	spec := testSpec(t, "seed/ok")
	spec.Harness = seeding
	var seen bool
	spec.Launcher = starting(func(l Launch) (Started, error) {
		_, err := os.Stat(filepath.Join(l.RunDir, "home", "settings.json"))
		seen = err == nil
		return Started{Session: &fakeSess{}}, nil
	})
	if _, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies}); err != nil || !seen {
		t.Fatalf("seeded %v, %v", seen, err)
	}
	fail = true
	reset := false
	spec = testSpec(t, "seed/fail")
	spec.Harness = seeding
	_, err := Run(context.Background(), spec, Hooks{Drive: startOnly,
		Reset: func(SetupHandle) error { reset = true; return nil }})
	if err == nil || !strings.Contains(err.Error(), "configuring seeding in the agent's home: no settings") || reset {
		t.Fatalf("err %v, reset ran %v", err, reset)
	}
}

// Judging gets one offline Exec: the same command reached twice runs once, in the launched image.
func TestJudgeOfflineExecIsCached(t *testing.T) {
	spec := testSpec(t, "judge/exec")
	var images []string
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}, Workspace: "work"}, nil })
	spec.Launcher.Offline = func(ctx context.Context, s OfflineSpec) (ExecOutput, error) {
		images = append(images, s.Image)
		return ExecOutput{Stdout: []byte("ok")}, nil
	}
	_, err := Run(context.Background(), spec, Hooks{Drive: startOnly,
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run {
			for i := 0; i < 2; i++ {
				if res := j.OfflineExec(ExecSpec{Argv: []string{"true"}}); res.Stdout != "ok" {
					t.Errorf("exec %+v", res)
				}
			}
			return verdict.Run{}
		}})
	if err != nil || len(images) != 1 || images[0] != "sax/claude-code:2.1.336-r7" {
		t.Fatalf("ran in %v, %v", images, err)
	}
}

// A WebSocket message in the record is redacted as bodies are (redactValue), the record it came
// from left as it was.
func TestRedactRecordFrames(t *testing.T) {
	secret := "pg_real_9f8e7d6c5b4a39281706"
	red := redact.New([]redact.Set{{{Value: secret}}}, redact.Options{})
	in := &rec.Record{Requests: []rec.Request{{Frames: []rec.Frame{{Sent: true, Binary: true, Data: []byte("p\x00\x00" + secret)}}}},
		Graded: map[string]rec.GradeResult{"g": {Requests: []rec.Request{{Frames: []rec.Frame{{Data: []byte(secret)}}}}}}}
	out := redactValue(red, in)
	if f := out.Requests[0].Frames[0]; strings.Contains(string(f.Data), secret) || !f.Sent || !f.Binary {
		t.Errorf("frame %+v", f)
	}
	if strings.Contains(string(out.Graded["g"].Requests[0].Frames[0].Data), secret) {
		t.Error("a grade request's frame wasn't redacted")
	}
	if !strings.Contains(string(in.Requests[0].Frames[0].Data), secret) {
		t.Error("the original record changed")
	}
}

// Once Reset has been called, Cleanup runs exactly once however the run ends: after a Reset that
// failed part way, panicked or was interrupted (then on a record with no session, saying why),
// and after a normal run. Without Reset, an interrupt before it skips Cleanup.
func TestCleanupAfterReset(t *testing.T) {
	type seen struct {
		calls      int
		started    bool
		incomplete string
		state      string
	}
	var s seen
	run := func(t *testing.T, ctx context.Context, reset func(SetupHandle) error) (seen, error) {
		s = seen{}
		spec := testSpec(t, "x/cleanup")
		spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}}, nil })
		hooks := Hooks{Reset: reset, Drive: startOnly, Cleanup: func(h SetupHandle, r *rec.Record) error {
			s.calls++
			s.started, s.incomplete, s.state = !r.Started.IsZero(), r.Incomplete, h.State("made")
			return errors.New("cleanup trouble")
		}}
		_, err := Run(ctx, spec, hooks)
		return s, err
	}
	_, err := run(t, context.Background(), func(h SetupHandle) error {
		h.Set("made", "branch-1")
		return errors.New("the vendor said no")
	})
	if s.calls != 1 || s.started || !strings.Contains(s.incomplete, "reset failed: the vendor said no") || s.state != "branch-1" {
		t.Errorf("failed Reset: %+v", s)
	}
	if err == nil || !strings.Contains(err.Error(), "reset: the vendor said no") || !strings.Contains(err.Error(), "cleanup trouble") {
		t.Errorf("failed Reset: err %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	s, err = run(t, ctx, func(SetupHandle) error { cancel(); return nil })
	if s.calls != 1 || s.started || !strings.Contains(s.incomplete, "interrupted before it started") || err == nil {
		t.Errorf("interrupted after Reset: %+v, %v", s, err)
	}

	func() {
		defer func() {
			if recover() == nil {
				t.Error("Reset's panic was swallowed")
			}
		}()
		run(t, context.Background(), func(SetupHandle) error { panic("boom") })
	}()
	if s.calls != 1 || s.started {
		t.Errorf("Reset panicked: %+v", s)
	}

	s, err = run(t, context.Background(), func(SetupHandle) error { return nil })
	if s.calls != 1 || !s.started || err != nil {
		t.Errorf("normal run: %+v, %v", s, err)
	}

	// No Reset and an interrupt before the start: nothing was made, Cleanup isn't called.
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	s, _ = run(t, ctx, nil)
	if s.calls != 0 {
		t.Errorf("no Reset, interrupted: Cleanup called %d times", s.calls)
	}
}

// A folder a run finished in is refused before Reset: nothing runs against the vendor and the
// earlier record stays. A fresh folder runs.
func TestReusedRunFolderRefused(t *testing.T) {
	spec := testSpec(t, "x/reuse")
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}}, nil })
	resets := 0
	hooks := Hooks{Reset: func(SetupHandle) error { resets++; return nil }, Drive: startOnly, Judge: passIfReplies}
	if _, err := Run(context.Background(), spec, hooks); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(spec.RunDir, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	// A folder whose sandbox never started may be run over; one whose proxy started may not.
	if _, err := Run(context.Background(), spec, hooks); err != nil {
		t.Fatalf("a folder with no sandbox's files: %v", err)
	}
	before, _ = os.ReadFile(filepath.Join(spec.RunDir, "record.json"))
	os.MkdirAll(filepath.Join(spec.RunDir, "proxy", "out"), 0o700)
	os.WriteFile(filepath.Join(spec.RunDir, "proxy", "out", "ca.pem"), []byte("ca"), 0o600)
	if _, err := Run(context.Background(), spec, hooks); err == nil || !strings.Contains(err.Error(), "already holds a run") {
		t.Fatalf("a reused folder: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(spec.RunDir, "record.json"))
	if resets != 2 || string(after) != string(before) {
		t.Errorf("Reset ran %d times; the record changed: %v", resets, string(after) != string(before))
	}
}

// Setup files are copied without their symlinks (root extracts them), as -files are.
func TestSetupFilesLeaveSymlinksOut(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "seed.sql"), []byte("x"), 0o644)
	os.Symlink("/etc/shadow", filepath.Join(dir, "link"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var buf bytes.Buffer
	if err := tarRoot(root, &buf); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	var names []string
	for h, err := tr.Next(); err == nil; h, err = tr.Next() {
		names = append(names, h.Name)
	}
	if strings.Join(names, " ") != "seed.sql" {
		t.Errorf("entries %v", names)
	}
}

// git's messages lose the user and password of the URLs they quote.
func TestStripUserinfo(t *testing.T) {
	in := "fatal: unable to access 'https://user:tok3n@git.example.com/r.git/': 403; also ssh://git@host/x and https://host/y"
	want := "fatal: unable to access 'https://git.example.com/r.git/': 403; also ssh://host/x and https://host/y"
	if got := stripUserinfo(in); got != want {
		t.Errorf("%s", got)
	}
}

// skewedInstance's clock is ahead of the host's.
type skewedInstance struct {
	*fakeInstance
	ahead time.Duration
}

func (s skewedInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) == 2 && argv[0] == "/bin/date" {
		t := time.Now().Add(s.ahead)
		return sandbox.ExecResult{Stdout: []byte(fmt.Sprintf("%d.%09d\n", t.Unix(), t.Nanosecond()))}, nil
	}
	return s.fakeInstance.Exec(ctx, argv, opt)
}

// The proxy's times are the sandbox's clock: a sandbox ten minutes ahead of the host still has
// each request in the turn it was made in.
func TestClockSkewCorrected(t *testing.T) {
	start := time.Now()
	r := &run{ctx: context.Background(), rec: &rec.Record{Started: start, Turns: []rec.Turn{{Name: "start"}, {Name: "2", Start: 5 * time.Second}}}}
	sb := skewedInstance{fakeInstance: &fakeInstance{files: map[string]string{}}, ahead: 10 * time.Minute}
	r.measureSkew(sb)
	reqs := r.attribute([]proxy.Line{{T: start.Add(10*time.Minute + time.Second), Request: rec.Request{Method: "GET", URL: "https://x.test/"}}})
	if reqs[0].Turn != "start" || reqs[0].At > 2*time.Second || reqs[0].At < 0 {
		t.Errorf("turn %q at %s", reqs[0].Turn, reqs[0].At)
	}
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "clock") {
		t.Errorf("notes %q", r.notes)
	}
	// A clock within maxSkew is left alone.
	r2 := &run{ctx: context.Background(), rec: r.rec}
	r2.measureSkew(skewedInstance{fakeInstance: sb.fakeInstance, ahead: 500 * time.Millisecond})
	if r2.clockSkew != 0 || len(r2.notes) != 0 {
		t.Errorf("a small skew was corrected: %s", r2.clockSkew)
	}
}

// A clock that drifts past maxSkew during the run (the host slept) is read again at collect and
// corrected in proportion; one that stays put isn't noted again.
func TestClockDriftCorrected(t *testing.T) {
	// The mapping, from fixed readings: in sync at the start, ten minutes ahead five minutes
	// later (the host slept). Times on the sandbox's clock at each reading land exactly on it,
	// and between them in proportion.
	started := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	h0, h1 := started.Add(time.Second), started.Add(5*time.Minute+time.Second)
	r := &run{rec: &rec.Record{Started: started}, skewRead: true, skewDrift: true,
		skewStart: 3 * time.Millisecond, skewStartAt: h0, skewEnd: 10 * time.Minute, skewEndAt: h1}
	for _, c := range []struct {
		name string
		t    time.Time
		want time.Duration
	}{
		{"at the first reading", h0.Add(3 * time.Millisecond), time.Second},
		{"at the second reading", h1.Add(10 * time.Minute), 5*time.Minute + time.Second},
		{"halfway on the sandbox's clock", h0.Add(3 * time.Millisecond).Add((h1.Add(10 * time.Minute).Sub(h0.Add(3 * time.Millisecond))) / 2), 2*time.Minute + 31*time.Second},
		{"before the first", h0.Add(-time.Second + 3*time.Millisecond), 0},
		{"after the second", h1.Add(10*time.Minute + time.Minute), 6*time.Minute + time.Second},
	} {
		if got := r.sandboxAt(c.t); got < c.want-time.Millisecond || got > c.want+time.Millisecond {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	// A reading's own noise moves nothing at the readings, however short the window, so the
	// correction never strays past the skews read.
	r.skewEndAt = h0.Add(20 * time.Millisecond)
	if got := r.sandboxAt(h0); got < 0 || got > time.Second {
		t.Errorf("host start time over a short window: %s", got)
	}

	// The readings, through Exec: a drift past maxSkew over the window is noted and spread; over
	// less than minDriftWindow it's noted and the start's skew kept; a small one is ignored.
	sb := skewedInstance{fakeInstance: &fakeInstance{files: map[string]string{}}}
	for _, c := range []struct {
		name   string
		ago    time.Duration // how long before the second reading the first was
		ahead  time.Duration
		drift  bool
		noting string
	}{
		{"spread", 5 * time.Minute, 10 * time.Minute, true, "drifted 10m0s from the host's during the run"},
		{"too quick", 20 * time.Millisecond, 10 * time.Minute, false, "too quickly to correct in proportion"},
		{"backwards past the window", 5 * time.Minute, -10 * time.Minute, false, "too quickly to correct in proportion"},
		{"small", 5 * time.Minute, 500 * time.Millisecond, false, ""},
	} {
		r := &run{ctx: context.Background(), rec: &rec.Record{Started: started}}
		r.measureSkew(sb)
		r.skewStartAt = r.skewStartAt.Add(-c.ago) // as if read that long ago
		r.remeasureSkew(skewedInstance{fakeInstance: sb.fakeInstance, ahead: c.ahead})
		notes := strings.Join(r.notes, "\n")
		if r.skewDrift != c.drift || (c.noting == "") != (notes == "") || !strings.Contains(notes, c.noting) {
			t.Errorf("%s: drift %v, notes %q", c.name, r.skewDrift, notes)
		}
	}
}

// redactValue is redactReflect over a whole value of type T.
func redactValue[T any](red *redact.Redactor, v T) T {
	return redactReflect(red, reflect.ValueOf(&v).Elem(), nil, "").Interface().(T)
}
