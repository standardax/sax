package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/proxy"
)

// openJSON is the JSON file at path, compacted with sorted keys.
func openJSON(t *testing.T, path string) string {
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

// writeOpenHome is harness h's home written for a run of model (at base, for a compatible one).
func writeOpenHome(t *testing.T, h, home, model, base string) error {
	t.Helper()
	return lookupHarness(h).WriteHome(harnessapi.Files{Home: home, Private: t.TempDir(), Model: model, ProviderURL: base})
}

// An open-model provider's model is written under its provider in OpenCode's naming, so a model
// OpenCode's catalog doesn't list still runs; a compatible provider is written whole, at the base
// URL, its key from MODEL_API_KEY, for OpenCode and Pi. Anthropic's and OpenAI's models get nothing.
func TestOpenModelProviderConfig(t *testing.T) {
	oc := filepath.Join(".config", "opencode", "opencode.json")
	home := t.TempDir()
	if err := writeOpenHome(t, "opencode", home, "fireworks/accounts/fireworks/models/kimi-k3", ""); err != nil {
		t.Fatal(err)
	}
	if got := openJSON(t, filepath.Join(home, oc)); got != `{"$schema":"https://opencode.ai/config.json","provider":{"fireworks-ai":{"models":{"accounts/fireworks/models/kimi-k3":{}}}}}` {
		t.Errorf("opencode.json %s", got)
	}
	home = t.TempDir()
	if err := writeOpenHome(t, "opencode", home, "openai-compatible/qwen3-coder", "https://llm.example.com/v1"); err != nil {
		t.Fatal(err)
	}
	if got := openJSON(t, filepath.Join(home, oc)); got != `{"$schema":"https://opencode.ai/config.json","provider":{"openai-compatible":{"models":{"qwen3-coder":{}},"npm":"@ai-sdk/openai-compatible","options":{"apiKey":"{env:MODEL_API_KEY}","baseURL":"https://llm.example.com/v1"}}}}` {
		t.Errorf("opencode.json %s", got)
	}
	home = t.TempDir()
	if err := writeOpenHome(t, "opencode", home, "openai/gpt-6.2-sol", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, oc)); !os.IsNotExist(err) {
		t.Errorf("OpenCode's own provider got a configuration: %v", err)
	}
	home = t.TempDir()
	if err := writeOpenHome(t, "pi", home, "anthropic-compatible/glm-5", "https://llm.example.com/anthropic"); err != nil {
		t.Fatal(err)
	}
	if got := openJSON(t, filepath.Join(home, ".pi", "agent", "models.json")); got != `{"providers":{"anthropic-compatible":{"api":"anthropic-messages","apiKey":"$MODEL_API_KEY","baseUrl":"https://llm.example.com/anthropic","models":[{"id":"glm-5"}]}}}` {
		t.Errorf("models.json %s", got)
	}
	home = t.TempDir()
	if err := writeOpenHome(t, "pi", home, "openrouter/qwen/qwen3-coder-next", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".pi", "agent", "models.json")); !os.IsNotExist(err) {
		t.Errorf("Pi's built-in provider got a models.json: %v", err)
	}
	for in, want := range map[[2]string]string{
		{"opencode", "together/moonshotai/Kimi-K3"}:                 "togetherai/moonshotai/Kimi-K3",
		{"pi", "together/moonshotai/Kimi-K3"}:                       "together/moonshotai/Kimi-K3",
		{"opencode", "openrouter/qwen/qwen3-coder-next"}:            "openrouter/qwen/qwen3-coder-next",
		{"pi", "fireworks/accounts/fireworks/models/glm-5p3"}:       "fireworks/accounts/fireworks/models/glm-5p3",
		{"opencode", "fireworks/accounts/fireworks/models/glm-5p3"}: "fireworks-ai/accounts/fireworks/models/glm-5p3",
	} {
		if got := lookupHarness(in[0]).CLIModel(in[1]); got != want {
			t.Errorf("CLIModel(%s, %s) = %s", in[0], in[1], got)
		}
	}
}

// A compatible provider's configuration keeps what the home already held beside the fields the
// runner owns: OpenCode's other options, Pi's other fields and models. A Pi provider whose models
// aren't a list is an error, the file left as it was.
func TestOpenModelProviderConfigKeepsSettings(t *testing.T) {
	home := t.TempDir()
	oc := filepath.Join(home, ".config", "opencode", "opencode.json")
	pm := filepath.Join(home, ".pi", "agent", "models.json")
	for p, body := range map[string]string{
		oc: `{"provider":{"openai-compatible":{"options":{"timeout":600000,"baseURL":"https://old.example.com"}}}}`,
		pm: `{"providers":{"openai-compatible":{"headers":{"X-Team":"a"},"models":[{"id":"other"}]}}}`,
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const model, base = "openai-compatible/qwen3-coder", "https://llm.example.com/v1"
	if err := writeOpenHome(t, "opencode", home, model, base); err != nil {
		t.Fatal(err)
	}
	if got := openJSON(t, oc); got != `{"$schema":"https://opencode.ai/config.json","provider":{"openai-compatible":{"models":{"qwen3-coder":{}},"npm":"@ai-sdk/openai-compatible","options":{"apiKey":"{env:MODEL_API_KEY}","baseURL":"https://llm.example.com/v1","timeout":600000}}}}` {
		t.Errorf("opencode.json %s", got)
	}
	if err := writeOpenHome(t, "pi", home, model, base); err != nil {
		t.Fatal(err)
	}
	if got := openJSON(t, pm); got != `{"providers":{"openai-compatible":{"api":"openai-completions","apiKey":"$MODEL_API_KEY","baseUrl":"https://llm.example.com/v1","headers":{"X-Team":"a"},"models":[{"id":"other"},{"id":"qwen3-coder"}]}}}` {
		t.Errorf("models.json %s", got)
	}

	bad := `{"providers":{"openai-compatible":{"models":{"id":"other"}}}}`
	if err := os.WriteFile(pm, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeOpenHome(t, "pi", home, model, base); err == nil || !strings.Contains(err.Error(), "not a list") {
		t.Fatalf("Pi's home: %v", err)
	}
	if got, _ := os.ReadFile(pm); string(got) != bad {
		t.Errorf("models.json changed: %s", got)
	}
}

// -provider-url is required for a compatible provider, refused for another on OpenCode and Pi
// (and ignored for other harnesses, which a run of several may name), and must be a bare https URL.
func TestCheckProviderURL(t *testing.T) {
	ok := []struct{ h, m, u string }{
		{"opencode", "openai-compatible/x", "https://llm.example.com/v1"},
		{"pi", "anthropic-compatible/x", "https://llm.example.com"},
		{"pi", "openai-compatible/x", "https://llm.example.com:8443/v1"},
		{"opencode", "openai-compatible/x", "https://xn--llm-1na.example.xn--p1ai/v1"},
		{"opencode", "anthropic/claude-sonnet-5-5", ""},
		{"claude-code", "claude-sonnet-5-5", "https://llm.example.com/v1"},
	}
	for _, c := range ok {
		if err := harnessapi.CheckProviderURL(c.h, c.m, c.u); err != nil {
			t.Errorf("%v: %v", c, err)
		}
	}
	bad := []struct{ h, m, u string }{
		{"opencode", "openai-compatible/x", ""},
		{"pi", "openai-compatible/x", "http://llm.example.com/v1"},
		{"pi", "openai-compatible/x", "https://user:pw@llm.example.com/v1"},
		{"pi", "openai-compatible/x", "https://llm.example.com/v1?key=k"},
		{"opencode", "openrouter/qwen/qwen3-coder-next", "https://llm.example.com/v1"},
		{"pi", "openai-compatible/x", "https://llm.example.com/*"},
		{"pi", "openai-compatible/x", "https://llm.example.com/v1/../admin"},
		{"pi", "openai-compatible/x", "https://llm.example.com/v1%2F..%2Fadmin"},
		{"pi", "openai-compatible/x", "https://*.example.com/v1"},
		{"pi", "openai-compatible/x", "https:llm.example.com"},
		{"pi", "openai-compatible/x", "https://llm.example.com/v1?"},
		{"pi", "openai-compatible/x", "https://llm.example.com:bad/v1"},
		{"pi", "openai-compatible/x", "https://llm.example.com:/v1"},
		{"pi", "openai-compatible/x", "https://llm.example.com:99999/v1"},
		{"pi", "openai-compatible/x", "https://llm.example.com:0443/v1"},
		{"pi", "openai-compatible/x", "https://[::1]:8443/v1"},
		{"pi", "openai-compatible/x", "https://llm_example.com/v1"},
		// No IP literal in any spelling, and no localhost: the key never goes to this machine, a
		// private network or a metadata service by address.
		{"pi", "openai-compatible/x", "https://localhost/v1"},
		{"pi", "openai-compatible/x", "https://LOCALHOST:8443/v1"},
		{"pi", "openai-compatible/x", "https://api.localhost/v1"},
		{"pi", "openai-compatible/x", "https://127.0.0.1/v1"},
		{"pi", "openai-compatible/x", "https://127.1/v1"},
		{"pi", "openai-compatible/x", "https://10.0.0.5:8443/v1"},
		{"pi", "openai-compatible/x", "https://192.168.1.10/v1"},
		{"pi", "openai-compatible/x", "https://169.254.169.254/latest"},
		{"pi", "openai-compatible/x", "https://2130706433/v1"},
		{"pi", "openai-compatible/x", "https://0x7f000001/v1"},
		{"pi", "openai-compatible/x", "https://0x7f.0.0.1/v1"},
		{"pi", "openai-compatible/x", "https://0177.0.0.1/v1"},
		{"pi", "openai-compatible/x", "https://8.8.8.8/v1"},
		{"pi", "openai-compatible/x", "https://[fd00:ec2::254]/v1"},
		{"pi", "openai-compatible/x", "https://metadata/v1"},
		// No ; in the path: some servers read "..;" as "..".
		{"pi", "openai-compatible/x", "https://llm.example.com/v1/..;/admin"},
		{"pi", "openai-compatible/x", "https://llm.example.com/v1;x=y"},
	}
	for _, c := range bad {
		if err := harnessapi.CheckProviderURL(c.h, c.m, c.u); err == nil {
			t.Errorf("%v: accepted", c)
		}
	}
}

// The built-in table prices the open models under their full -model names, and a run prices
// them that way before it starts.
func TestOpenModelPrices(t *testing.T) {
	r := &run{spec: Spec{Model: "openrouter/qwen/qwen3-coder-next"}, h: lookupHarness("opencode")}
	var err error
	if r.prices, err = price.Table(""); err != nil {
		t.Fatal(err)
	}
	if got := r.priceModel(); got != "openrouter/qwen/qwen3-coder-next" {
		t.Errorf("price model %q", got)
	}
	if _, ok := r.prices["fireworks/accounts/fireworks/models/kimi-k3"]; !ok {
		t.Error("no price for Fireworks' Kimi K3")
	}
	r.spec.Model = "openai/gpt-6.2-sol"
	if got := r.priceModel(); got != "gpt-6.2-sol" {
		t.Errorf("price model %q", got)
	}
}

// A compatible provider's base URL on a host the world reaches is refused (the harness's model
// API can't be the world's too), one elsewhere is the harness's traffic, and a URL given to a
// fixed provider (a run of several harnesses) leaves that provider's scope as it is.
func TestCompatibleProviderHosts(t *testing.T) {
	h := lookupHarness("opencode")
	world := []pattern.Spec{{Host: "api.vendor.test", Path: "/*"}, {Host: "*.charged.test", Path: "/*"}}
	named := []proxy.WorldPattern{{Who: `credential "v"`, Spec: world[0]}, {Who: "a charge", Spec: world[1]}}
	for u, want := range map[string]string{
		"https://api.vendor.test/v1":      "refused",
		"https://API.VENDOR.TEST:443/v1":  "refused",
		"https://x.charged.test/v1":       "refused",
		"https://llm.other.test/v1":       "models.opencode.ai llm.other.test/v1/*",
		"https://llm.other.test:8443/api": "models.opencode.ai llm.other.test:8443/api/*",
	} {
		spec := Spec{Harness: "opencode", Model: "openai-compatible/m", ProviderURL: u}
		got := strings.Join(harnessHosts(h, spec, world), " ")
		if refuseHarnessOverlap(h, spec, named) != nil {
			got = "refused"
		}
		if got != want {
			t.Errorf("%s: harness hosts %q, want %q", u, got, want)
		}
	}
	if _, scope := h.Key("openrouter/qwen/qwen3-coder-next", "https://evil.test/"); len(scope) != 1 || scope[0].Host != "openrouter.ai" || scope[0].Path != "/api/*" {
		t.Errorf("OpenRouter's scope with a URL given: %v", scope)
	}
}
