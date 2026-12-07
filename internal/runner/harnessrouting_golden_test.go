package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/chat"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
)

// goldenModels are the models the routing and API goldens ask each harness about: none, each
// harness's own kind of name, provider/model (open models' providers and a compatible one among
// them), and chat's provider:model.
var goldenModels = []string{"", "claude-sonnet-5-5", "gpt-6.2-sol", "gemini-4-neon-medium", "sonnet-5.5",
	"anthropic/claude-sonnet-5-5", "openai/gpt-6.2-sol", "gemini/gemini-4-neon", "openai:gpt-6.2-sol",
	"openrouter/qwen/qwen3-coder-next", "fireworks/accounts/fireworks/models/kimi-k3", "openai-compatible/qwen3-coder"}

// goldenWorlds are the world's patterns the routing golden offers each run: none, ones meeting
// each harness's hosts (with a trailing dot, a port, another case, a path), and near misses that
// meet none. A world meeting the harness key's scope is refused (refuseHarnessOverlap); the
// harness's other hosts it meets are subtracted from the harness's.
var goldenWorlds = []struct {
	name  string
	specs []pattern.Spec
}{
	{"empty", nil},
	{"overlapping", []pattern.Spec{{Host: "api.anthropic.com", Path: "/*"}, {Host: "*.openai.com", Path: "/*"},
		{Host: "chatgpt.com", Path: "/backend-api/*"}, {Host: "*.cursor.sh", Path: "/*"}, {Host: "generativelanguage.googleapis.com.", Path: "/*"},
		{Host: "statsig.com:443", Path: "/"}, {Host: "github.com", Path: "/cursor/*"}, {Host: "models.opencode.ai", Path: "/*"},
		{Host: "PI.DEV", Path: "/*"}, {Host: "*.sentry.io", Path: "/*"}}},
	{"near misses", []pattern.Spec{{Host: "anthropic.com", Path: "/*"}, {Host: "api.anthropic.com.evil.test", Path: "/*"},
		{Host: "cursor.sh", Path: "/*"}, {Host: "*.googleapis.com.evil", Path: "/*"}, {Host: "openai.com", Path: "/*"}}},
}

// keylessProbes are world credentials' (keyless or not) scope hosts the routing golden offers each
// run, alone: those meeting the harness key's scope are refused.
var keylessProbes = []string{"api.anthropic.com", "*.anthropic.com", "anthropic.com", "API.ANTHROPIC.COM", "api.anthropic.com.",
	"api.anthropic.com:443", "api.openai.com", "*.openai.com", "chatgpt.com", "api2.cursor.sh", "*.cursor.sh",
	"generativelanguage.googleapis.com", "*.googleapis.com", "api.example.test"}

// TestRoutingGolden: for each harness and model, the harness key's variable and scope, the hosts
// the proxy marks as the harness's (with no world, a world meeting them, and near misses), the
// world scopes refused for meeting the key's, which requests are the harness's own fetches, the
// variables World.Env can't set, and the state a kept home loses.
func TestRoutingGolden(t *testing.T) {
	var b strings.Builder
	for _, d := range harnessapi.All() {
		h := &harness{d}
		for _, model := range goldenModels {
			spec := Spec{Harness: h.Name, Model: model}
			kv, scope := h.Key(model, "")
			fmt.Fprintf(&b, "== %s %q\nkey %q scope %q\nkey env %q\n", h.Name, model, kv, specStrings(scope), harnessapi.KeyEnv(h.Name, model))
			for _, w := range goldenWorlds {
				var named []proxy.WorldPattern
				for _, ws := range w.specs {
					named = append(named, proxy.WorldPattern{Who: "w", Spec: ws})
				}
				fmt.Fprintf(&b, "harness hosts (%s world) %q, refused %v\n", w.name, harnessHosts(h, spec, w.specs), refuseHarnessOverlap(h, spec, named) != nil)
			}
			var refused []string
			for _, p := range keylessProbes {
				if err := refuseHarnessOverlap(h, spec, []proxy.WorldPattern{{Who: "credential \"k\"", Spec: pattern.Spec{Host: p, Path: "/*"}}}); err != nil {
					refused = append(refused, p)
				}
			}
			fmt.Fprintf(&b, "world scopes refused %q\n", refused)
		}
		var fetched []string
		for _, ua := range []map[string][]string{
			{"User-Agent": {"Claude-User (claude-code/2)"}}, {"user-agent": {"Claude-User"}}, {"User-Agent": {"curl/8", "Claude-User x"}},
			{"User-Agent": {"claude-user"}}, {"X-User-Agent": {"Claude-User"}}, {},
		} {
			fetched = append(fetched, fmt.Sprint(h.fetches(ua)))
		}
		fmt.Fprintf(&b, "== %s fetches %s\n", h.Name, strings.Join(fetched, " "))
		fmt.Fprintf(&b, "== %s state %q\n", h.Name, h.State)
		for _, line := range dropStateGolden(t, h) {
			fmt.Fprintf(&b, "%s\n", line)
		}
	}
	var none *harness
	fmt.Fprintf(&b, "== no harness: fetches %v, harness hosts %q\n", none.fetches(map[string][]string{"User-Agent": {"Claude-User"}}),
		harnessHosts(nil, Spec{}, nil))
	fmt.Fprintf(&b, "== key vars %q\n== state vars %q\n", harnessapi.KeyVars(), harnessapi.StateVars())
	vars := append(append([]string{"MY_VAR", "HOME_DIR"}, harnessapi.KeyVars()...), harnessapi.StateVars()...)
	for _, v := range vars {
		fmt.Fprintf(&b, "env %s owned: %q\n", v, envOwned(v, nil))
	}
	checkGolden(t, "routing.txt", []byte(b.String()))
}

// dropStateGolden is what dropHarnessState leaves of a home holding each of h's state paths and
// a file of the agent's beside them, and what it does when a state path's first folder is a
// symlink out of the home.
func dropStateGolden(t *testing.T, h *harness) []string {
	t.Helper()
	home := t.TempDir()
	for _, rel := range append(slices.Clone(h.State), "kept") {
		p := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "f"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out []string
	fail := func(p string, err error) {
		out = append(out, "failed "+strings.ReplaceAll(fmt.Sprintf("%s: %v", p, err), home, "HOME"))
	}
	r := &run{h: h}
	r.dropHarnessState(home, fail)
	out = append(out, fmt.Sprintf("left %q", filesUnder(t, home)))
	for _, rel := range h.State {
		first, _, nested := strings.Cut(rel, "/")
		if !nested {
			continue
		}
		home, outside := t.TempDir(), t.TempDir()
		if err := os.MkdirAll(filepath.Join(outside, filepath.FromSlash(strings.TrimPrefix(rel, first+"/"))), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(home, first)); err != nil {
			t.Fatal(err)
		}
		var failed []string
		r.dropHarnessState(home, func(p string, err error) { failed = append(failed, strings.TrimPrefix(p, home)) })
		left, _ := filepath.Glob(filepath.Join(outside, "*"))
		out = append(out, fmt.Sprintf("%s through a symlink: failed %q, outside kept %d", rel, failed, len(left)))
	}
	return out
}

// TestHarnessAPIGolden: the runner's exported answers about harnesses, for each harness, a name
// that isn't one and none, with each golden model.
func TestHarnessAPIGolden(t *testing.T) {
	var b strings.Builder
	// Images are given without their tags, which move with every image release (images/pins_test.go
	// checks those against the Makefile).
	untagged := func(image string) string {
		repo, _, _ := strings.Cut(image, ":")
		return repo + ":<tag>"
	}
	fmt.Fprintf(&b, "Agents %q\nAgentList %q\nDefaultHarness %q\nChatImage %q\ntraits.StateVars %q\n",
		harnessapi.Agents(), harnessapi.AgentList(), harnessapi.Default, untagged(chat.Image), harnessapi.StateVars())
	names := append(append([]string(nil), harnessapi.Agents()...), "reference", "nope", "")
	for _, name := range names {
		cli, ok := harnessapi.CLI(name)
		defaults := harnessapi.DefaultsOf(name)
		defaults.Image = untagged(defaults.Image)
		tr, err := json.Marshal(harnessapi.Of(name))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "== %q\nCLI %q %v\nDefaults %+v\nPriceModel %q, with m %q\nToolsOnly %v\nWebSearch on %q, off %q\nTraits %s\n",
			name, cli, ok, defaults, harnessapi.PriceModel(name, ""), harnessapi.PriceModel(name, "m"), harnessapi.ToolsOnly(name),
			harnessapi.WebSearch(name, false), harnessapi.WebSearch(name, true), tr)
		for _, m := range goldenModels {
			err := harnessapi.CheckModel(name, m)
			fmt.Fprintf(&b, "%q: KeyEnv %q, APIModel %q, CheckHarnessModel %v\n", m, harnessapi.KeyEnv(name, m), harnessapi.APIModel(name, m), err)
		}
	}
	checkGolden(t, "api.txt", []byte(b.String()))
}

// TestWorldCredentialMeetsHarnessKeyScope: a run whose world reaches the harness key's own host
// is refused before anything starts, keyed or keyless, by its scope
// or its token URL, the error naming both credentials and the way out (the chat harness); so is a
// charge or a remote MCP server there, and a guard there once the guards are rendered. A
// tools-only harness (chat) and a reference run have no harness scope, and aren't refused.
func TestWorldCredentialMeetsHarnessKeyScope(t *testing.T) {
	t.Setenv("WORLD_REAL_KEY", "world-real-key-0123456789")
	run := func(edit func(*Spec)) error {
		t.Helper()
		spec := testSpec(t, "x/overlap")
		spec.Credentials = []CredentialSpec{{Name: "world", Flow: FlowStatic, Secrets: map[string]string{"key": "WORLD_REAL_KEY"},
			AgentEnv: map[string]string{"key": "WORLD_KEY"}, Scope: []pattern.Spec{{Host: "api.vendor.test", Path: "/v1/*"}}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
		edit(&spec)
		spec.Launcher = starting(func(l Launch) (Started, error) { return Started{Session: &fakeSess{}}, nil })
		res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
		if err == nil && res.Record != nil && res.Record.Incomplete != "" {
			// Refused once the sandbox's proxy config is written: the run ends incomplete, saying why.
			err = errors.New(res.Record.Incomplete)
		}
		return err
	}
	if err := run(func(*Spec) {}); err != nil {
		t.Fatalf("a world apart from the model API was refused: %v", err)
	}
	anthropic := pattern.Spec{Host: "api.anthropic.com", Path: "/v1/*"}
	for name, edit := range map[string]func(*Spec){
		"scope":     func(s *Spec) { s.Credentials[0].Scope = []pattern.Spec{anthropic} },
		"wildcard":  func(s *Spec) { s.Credentials[0].Scope = []pattern.Spec{{Host: "*.Anthropic.com.:443", Path: "/*"}} },
		"keyless":   func(s *Spec) { s.Credentials[0].Scope, s.Keyless = []pattern.Spec{anthropic}, true },
		"token URL": func(s *Spec) { s.Credentials[0].Flow, s.Credentials[0].TokenURL = FlowClientCredentials, &anthropic },
		"charge":    func(s *Spec) { s.Charges = []proxy.Charge{{To: anthropic, USD: 0.01}} },
		"MCP":       func(s *Spec) { s.MCP = []MCPServerSpec{{Name: "m", URL: "https://api.anthropic.com/mcp"}} },
		"guard": func(s *Spec) {
			s.RenderGuards = func(TemplateContext) ([]proxy.Guard, error) {
				return []proxy.Guard{{Name: "g", Method: "POST", To: []pattern.Spec{anthropic}}}, nil
			}
		},
	} {
		err := run(edit)
		if err == nil || !strings.Contains(err.Error(), "harness key's scope (claude-code's ANTHROPIC_API_KEY: api.anthropic.com/*)") ||
			!strings.Contains(err.Error(), "-harness chat") {
			t.Errorf("%s: %v", name, err)
			continue
		}
		who := map[string]string{"charge": "a charge", "MCP": `MCP server "m"`, "guard": `guard "g"`}[name]
		if who == "" {
			who = `credential "world"`
		}
		if !strings.Contains(err.Error(), who+" (") {
			t.Errorf("%s: the error doesn't name %s: %v", name, who, err)
		}
	}
	if err := run(func(s *Spec) { s.Credentials[0].Name = proxy.HarnessCredential }); err == nil || !strings.Contains(err.Error(), "the harness's key has that name") {
		t.Errorf("a world credential named as the harness's key: %v", err)
	}
	world := []proxy.WorldPattern{{Who: `credential "world"`, Spec: anthropic}}
	if err := refuseHarnessOverlap(lookupHarness("chat"), Spec{Harness: "chat", Model: "anthropic:claude-sonnet-5-5"}, world); err != nil {
		t.Errorf("the chat harness: %v", err)
	}
	if err := refuseHarnessOverlap(lookupHarness("claude-code"), Spec{Harness: "claude-code", Reference: true}, world); err != nil {
		t.Errorf("a reference run: %v", err)
	}
	if got := harnessHosts(lookupHarness("claude-code"), Spec{Harness: "claude-code", Reference: true}, nil); got != nil {
		t.Errorf("a reference run's harness hosts: %q", got)
	}
}

// specStrings are patterns as host and path.
func specStrings(specs []pattern.Spec) []string {
	var out []string
	for _, s := range specs {
		out = append(out, s.Host+s.Path)
	}
	return out
}
