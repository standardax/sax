package builtin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
)

func jsonFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	c, _ := json.Marshal(v)
	return string(c)
}

// def is a registered harness, for its writers.
func def(t *testing.T, name string) harness.Def {
	t.Helper()
	d, ok := harness.Lookup(name)
	if !ok {
		t.Fatalf("no %s", name)
	}
	return d
}

// files are a run folder's home and mcp folder, as the runner gives them.
func files(t *testing.T) harness.Files {
	dir := t.TempDir()
	f := harness.Files{Home: filepath.Join(dir, "home"), Private: filepath.Join(dir, "mcp")}
	os.MkdirAll(f.Private, 0o700)
	return f
}

// OpenCode's servers go in its opencode.json, beside what's there; Pi's in its mcp.json, which
// refuses SSE. Neither may name a server twice.
func TestOpencodeAndPiMCPConfig(t *testing.T) {
	f := files(t)
	opencode, pi := def(t, "opencode"), def(t, "pi")
	if err := opencode.WriteHome(f); err != nil {
		t.Fatal(err)
	}
	entries := []harness.MCPServer{{Name: "n", Command: "/t", Args: []string{"a"}}, {Name: "r", URL: "https://x/mcp", Header: map[string]string{"A": "b"}}}
	if _, err := opencode.WriteMCP(f, entries); err != nil {
		t.Fatal(err)
	}
	got := jsonFile(t, filepath.Join(f.Home, ".config", "opencode", "opencode.json"))
	if got != `{"$schema":"https://opencode.ai/config.json","mcp":{"n":{"command":["/t","a"],"enabled":true,"type":"local"},"r":{"enabled":true,"headers":{"A":"b"},"type":"remote","url":"https://x/mcp"}}}` {
		t.Errorf("opencode.json %s", got)
	}
	if _, err := opencode.WriteMCP(f, entries[:1]); err == nil {
		t.Error("a second n was written for OpenCode")
	}

	f = files(t)
	if _, err := pi.WriteMCP(f, entries); err != nil {
		t.Fatal(err)
	}
	got = jsonFile(t, filepath.Join(f.Home, ".pi", "agent", "mcp.json"))
	if got != `{"mcpServers":{"n":{"args":["a"],"command":"/t"},"r":{"headers":{"A":"b"},"url":"https://x/mcp"}}}` {
		t.Errorf("mcp.json %s", got)
	}
	if _, err := pi.WriteMCP(f, entries[:1]); err == nil {
		t.Error("a second n was written for Pi")
	}
	if _, err := pi.WriteMCP(files(t), []harness.MCPServer{{Name: "s", URL: "https://x/sse", SSE: true}}); err == nil {
		t.Error("an SSE server was written for Pi")
	}
}

// OpenCode's home marks its plugins' dependency installed, so it never runs npm at start; Pi's
// settings load skills from ~/.claude/skills, beside what's there.
func TestOpencodeAndPiHome(t *testing.T) {
	f := harness.Files{Home: t.TempDir()}
	if err := def(t, "opencode").WriteHome(f); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.Home, ".config", "opencode")
	if fi, err := os.Stat(filepath.Join(dir, "node_modules")); err != nil || !fi.IsDir() {
		t.Fatalf("node_modules: %v", err)
	}
	if got := jsonFile(t, filepath.Join(dir, "package-lock.json")); !strings.Contains(got, `"packages":{"":{"dependencies":{"@opencode-ai/plugin":"*"}}}`) {
		t.Errorf("package-lock.json %s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "opencode.json")); !os.IsNotExist(err) {
		t.Errorf("OpenCode's own provider got a configuration: %v", err)
	}

	f = harness.Files{Home: t.TempDir()}
	path := filepath.Join(f.Home, ".pi", "agent", "settings.json")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte(`{"theme":"dark","skills":["~/mine"]}`), 0o644)
	for i := 0; i < 2; i++ { // idempotent
		if err := def(t, "pi").WriteHome(f); err != nil {
			t.Fatal(err)
		}
	}
	if got := jsonFile(t, path); got != `{"skills":["~/mine","~/.claude/skills"],"theme":"dark"}` {
		t.Errorf("settings.json %s", got)
	}
}

// OpenCode's and Pi's model is provider/model with a provider sax runs them on; anything else is
// refused before the run, and each provider's key variable is the default.
func TestProviderModels(t *testing.T) {
	for _, h := range []string{"opencode", "pi"} {
		if err := harness.CheckModel(h, "anthropic/claude-sonnet-5-6"); err != nil {
			t.Errorf("%s: %v", h, err)
		}
		for _, m := range []string{"claude-sonnet-5-6", "gemini/gemini-4-neon", "/x", ""} {
			if err := harness.CheckModel(h, m); err == nil || !strings.Contains(err.Error(), "provider/model") {
				t.Errorf("%s %q: %v", h, m, err)
			}
		}
		if k := harness.KeyEnv(h, "openai/gpt-6.2-sol"); k != "OPENAI_API_KEY" {
			t.Errorf("%s: key env %s", h, k)
		}
		if k := harness.KeyEnv(h, ""); k != "ANTHROPIC_API_KEY" {
			t.Errorf("%s: default key env %s", h, k)
		}
		if harness.WebSearch(h, false) != "off" {
			t.Errorf("%s has a web search", h)
		}
	}
	if def(t, "opencode").CLIModel("anthropic/claude-sonnet-5-6") != "anthropic/claude-sonnet-5-6" {
		t.Error("CLIModel renamed a provider both name alike")
	}
}

// OpenCode's default model is in its configuration, so a turn that starts before OpenCode has
// downloaded its current catalog still finds a model its built-in one lacks; what the home says of
// the model stays. OpenAI's get nothing.
func TestOpenCodeAnthropicModel(t *testing.T) {
	f, opencode := harness.Files{Home: t.TempDir()}, def(t, "opencode")
	f.Model = opencode.Defaults.Model
	if err := opencode.WriteHome(f); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.Home, ".config", "opencode", "opencode.json")
	id := harness.ModelID(f.Model)
	entry := `"provider":{"anthropic":{"models":{"` + id + `":{"attachment":true,"limit":{"context":1000000,"output":128000},"modalities":{"input":["text","image","pdf"],"output":["text"]},"reasoning":true}}}}`
	if got := jsonFile(t, path); got != `{"$schema":"https://opencode.ai/config.json",`+entry+`}` {
		t.Errorf("opencode.json %s", got)
	}
	// The run's MCP servers and key, written after it, leave it as it is.
	if _, err := opencode.WriteMCP(f, []harness.MCPServer{{Name: "n", Command: "/t"}}); err != nil {
		t.Fatal(err)
	}
	if err := opencode.WriteKey(f, "placeholder"); err != nil {
		t.Fatal(err)
	}
	if got := jsonFile(t, path); !strings.Contains(got, `"mcp":{"n":`) || !strings.Contains(got, entry) || strings.Contains(got, "placeholder") {
		t.Errorf("opencode.json with a server and the key: %s", got)
	}
	// A model the built-in catalog has gets no more than its name: the catalog's own entry stands.
	f = harness.Files{Home: t.TempDir(), Model: "anthropic/claude-opus-5-5"}
	if err := opencode.WriteHome(f); err != nil {
		t.Fatal(err)
	}
	if got := jsonFile(t, filepath.Join(f.Home, ".config", "opencode", "opencode.json")); got != `{"$schema":"https://opencode.ai/config.json","provider":{"anthropic":{"models":{"claude-opus-5-5":{}}}}}` {
		t.Errorf("opencode.json for a model the catalog has: %s", got)
	}
	f = harness.Files{Home: filepath.Dir(filepath.Dir(filepath.Dir(path))), Model: opencode.Defaults.Model}
	own := `{"$schema":"https://opencode.ai/config.json","provider":{"anthropic":{"models":{"` + id + `":{"name":"mine"}}}}}`
	if err := os.WriteFile(path, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := opencode.WriteHome(f); err != nil {
		t.Fatal(err)
	}
	if got := jsonFile(t, path); got != own {
		t.Errorf("the home's own entry: %s", got)
	}
	f = harness.Files{Home: t.TempDir(), Model: "openai/gpt-6.2-sol"}
	if err := opencode.WriteHome(f); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.Home, ".config", "opencode", "opencode.json")); !os.IsNotExist(err) {
		t.Errorf("an OpenAI model wrote opencode.json: %v", err)
	}
}

// agy's servers go in its mcp_config.json, in the shape `agy mcp add` writes; SSE is refused.
func TestAgyMCPConfig(t *testing.T) {
	f, agy := files(t), def(t, "agy")
	if _, err := agy.WriteMCP(f, []harness.MCPServer{{Name: "n", Command: "/t", Args: []string{"a"}}, {Name: "r", URL: "https://x/mcp", Header: map[string]string{"A": "b"}}}); err != nil {
		t.Fatal(err)
	}
	if got := jsonFile(t, filepath.Join(f.Home, ".gemini", "config", "mcp_config.json")); got != `{"mcpServers":{"n":{"args":["a"],"command":"/t"},"r":{"headers":{"A":"b"},"serverUrl":"https://x/mcp"}}}` {
		t.Errorf("%s", got)
	}
	if _, err := agy.WriteMCP(f, []harness.MCPServer{{Name: "n", Command: "/t"}}); err == nil {
		t.Error("a second n was written")
	}
	if _, err := agy.WriteMCP(files(t), []harness.MCPServer{{Name: "s", URL: "https://x/sse", SSE: true}}); err == nil {
		t.Error("an SSE server was written for agy")
	}
}

// Codex's config can't name a server twice.
func TestCodexMCPRefusesADuplicate(t *testing.T) {
	f := files(t)
	dir := filepath.Join(f.Home, ".codex")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[mcp_servers.notes]\ncommand = \"x\"\n"), 0o644)
	if _, err := def(t, "codex").WriteMCP(f, []harness.MCPServer{{Name: "notes", Command: "y"}}); err == nil {
		t.Error("a second [mcp_servers.notes] was written")
	}
}

// Cursor's servers go in its mcp.json (stdio, and URLs with their headers, SSE ones included),
// never naming one twice.
func TestCursorMCPConfig(t *testing.T) {
	f, cursor := files(t), def(t, "cursor")
	entries := []harness.MCPServer{{Name: "n", Command: "/t", Args: []string{"a"}}, {Name: "r", URL: "https://x/mcp", Header: map[string]string{"A": "b"}},
		{Name: "s", URL: "https://x/sse", SSE: true}}
	if _, err := cursor.WriteMCP(f, entries); err != nil {
		t.Fatal(err)
	}
	got := jsonFile(t, filepath.Join(f.Home, ".cursor", "mcp.json"))
	if got != `{"mcpServers":{"n":{"args":["a"],"command":"/t"},"r":{"headers":{"A":"b"},"url":"https://x/mcp"},"s":{"url":"https://x/sse"}}}` {
		t.Errorf("mcp.json %s", got)
	}
	if _, err := cursor.WriteMCP(f, entries[:1]); err == nil {
		t.Error("a second n was written for Cursor")
	}
}

// Cursor's settings connect its agent over HTTP/1.1 (the proxy's side to the agent speaks no
// other) and run every tool, beside what's there; the keys its settings require are filled in.
func TestCursorHome(t *testing.T) {
	f, cursor := harness.Files{Home: t.TempDir()}, def(t, "cursor")
	if err := cursor.WriteHome(f); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.Home, ".cursor", "cli-config.json")
	if got := jsonFile(t, path); got != `{"approvalMode":"unrestricted","editor":{"vimMode":false},"network":{"useHttp1ForAgent":true},"permissions":{"allow":[],"deny":[]},"version":1}` {
		t.Errorf("cli-config.json %s", got)
	}
	os.WriteFile(path, []byte(`{"version":3,"editor":{"vimMode":true},"permissions":{"allow":["Shell(ls)"],"deny":[]},"network":{"useHttp1ForAgent":false},"hints":false}`), 0o644)
	if err := cursor.WriteHome(f); err != nil {
		t.Fatal(err)
	}
	if got := jsonFile(t, path); got != `{"approvalMode":"unrestricted","editor":{"vimMode":true},"hints":false,"network":{"useHttp1ForAgent":true},"permissions":{"allow":["Shell(ls)"],"deny":[]},"version":3}` {
		t.Errorf("cli-config.json kept %s", got)
	}
	os.WriteFile(path, []byte(`{"network":true}`), 0o644)
	if err := cursor.WriteHome(f); err == nil {
		t.Error("a network that isn't an object was overwritten")
	}
}

// A configuration file that's JSON null is refused, never written into.
func TestNullConfigRefused(t *testing.T) {
	for name, rel := range map[string]string{"opencode": ".config/opencode/opencode.json", "pi": ".pi/agent/mcp.json",
		"cursor": ".cursor/mcp.json", "agy": ".gemini/config/mcp_config.json"} {
		f := files(t)
		p := filepath.Join(f.Home, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("null"), 0o644)
		if _, err := def(t, name).WriteMCP(f, []harness.MCPServer{{Name: "n", Command: "/t"}}); err == nil || !strings.Contains(err.Error(), "not a JSON object") {
			t.Errorf("%s: %v", name, err)
		}
	}
	f := harness.Files{Home: t.TempDir()}
	p := filepath.Join(f.Home, ".cursor", "cli-config.json")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("null"), 0o644)
	if err := def(t, "cursor").WriteHome(f); err == nil {
		t.Error("cursor's null settings were written into")
	}
}
