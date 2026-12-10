package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
)

const testKey = "sk-test-0123456789abcdefABCDEF"

// mode is a file's permission bits.
func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

// Each harness that reads its key from its own configuration gets it in the file it reads, 0600,
// beside what the home already held, and after the runner's other writers (WriteHome before,
// WriteMCP after) the key and the mode are still there.
func TestWriteKeyFiles(t *testing.T) {
	servers := []harness.MCPServer{{Name: "n", Command: "/t"}}
	for _, c := range []struct {
		harness, model string
		file, want     string
		keep           string // a file already in the home, and something in it WriteKey keeps
	}{
		{"claude-code", "claude-sonnet-5-5", ".claude/api-key", testKey, ""},
		{"codex", "", ".codex/auth.json", `{"OPENAI_API_KEY":"` + testKey + `","auth_mode":"apikey"}`, ""},
		{"opencode", "anthropic/claude-sonnet-5-5", ".local/share/opencode/auth.json", `{"anthropic":{"key":"` + testKey + `","type":"api"},"other":{"key":"k","type":"api"}}`, `{"other":{"key":"k","type":"api"}}`},
		// OpenCode's own name for the provider.
		{"opencode", "fireworks/accounts/fireworks/models/glm-5p3", ".local/share/opencode/auth.json", `{"fireworks-ai":{"key":"` + testKey + `","type":"api"}}`, ""},
		{"pi", "openrouter/qwen/qwen3-coder-next", ".pi/agent/auth.json", `{"openrouter":{"key":"` + testKey + `","type":"api_key"}}`, ""},
	} {
		t.Run(c.harness+"/"+c.model, func(t *testing.T) {
			d, f := def(t, c.harness), files(t)
			f.Model = c.model
			if c.keep != "" {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(f.Home, c.file)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.Home, c.file), []byte(c.keep), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if d.WriteHome != nil {
				if err := d.WriteHome(f); err != nil {
					t.Fatal(err)
				}
			}
			if err := d.WriteKey(f, testKey); err != nil {
				t.Fatal(err)
			}
			if _, err := d.WriteMCP(f, servers); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.Home, c.file)
			got := ""
			if strings.HasSuffix(c.file, ".json") {
				got = jsonFile(t, path)
			} else {
				b, _ := os.ReadFile(path)
				got = string(b)
			}
			if got != c.want {
				t.Errorf("%s holds %s, want %s", c.file, got, c.want)
			}
			if m := mode(t, path); m != 0o600 {
				t.Errorf("%s is %o, want 600", c.file, m)
			}
		})
	}
}

// Claude Code's settings name the key file in apiKeyHelper, read with /bin/cat (so the key is never
// on a command line), beside the settings already there.
func TestClaudeCodeAPIKeyHelper(t *testing.T) {
	d, f := def(t, "claude-code"), files(t)
	if err := os.MkdirAll(filepath.Join(f.Home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.Home, ".claude", "settings.json"), []byte(`{"theme":"dark"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteKey(f, testKey); err != nil {
		t.Fatal(err)
	}
	got := jsonFile(t, filepath.Join(f.Home, ".claude", "settings.json"))
	if got != `{"apiKeyHelper":"/bin/cat \"$HOME/.claude/api-key\"","theme":"dark"}` {
		t.Errorf("settings.json %s", got)
	}
	if strings.Contains(got, testKey) {
		t.Error("the settings hold the key itself")
	}
	if _, err := d.WriteMCP(f, []harness.MCPServer{{Name: "n", Command: "/t"}}); err != nil {
		t.Fatal(err)
	}
	if after := jsonFile(t, filepath.Join(f.Home, ".claude", "settings.json")); after != got {
		t.Errorf("after WriteMCP the settings are %s", after)
	}
}

// The key is never written through a link out of the home.
func TestWriteSecretRefusesLinks(t *testing.T) {
	f := files(t)
	outside := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(filepath.Join(f.Home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.Home, ".codex", "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := def(t, "codex").WriteKey(f, testKey); err == nil {
		t.Error("written through a link")
	}
	if _, err := os.Stat(outside); err == nil {
		t.Error("the link's target was made")
	}
}

// Pi would run a key starting "!" and read one starting "$" as a variable: refused.
func TestPiRefusesCommandLikeKey(t *testing.T) {
	f := files(t)
	f.Model = "openrouter/qwen/qwen3-coder-next"
	for _, k := range []string{"!rm -rf x", "$HOME"} {
		if err := def(t, "pi").WriteKey(f, k); err == nil {
			t.Errorf("Pi given %q", k)
		}
	}
}

// A compatible provider's key goes in the provider's own entry, as a literal in place of the
// variable WriteHome named, and the file is made 0600 though WriteHome made it 0644.
func TestWriteKeyCompatibleProvider(t *testing.T) {
	for _, c := range []struct{ harness, file, want string }{
		{"opencode", ".config/opencode/opencode.json", `"options":{"apiKey":"` + testKey + `","baseURL":"https://models.example/v1"}`},
		{"pi", ".pi/agent/models.json", `"apiKey":"` + testKey + `"`},
	} {
		t.Run(c.harness, func(t *testing.T) {
			d, f := def(t, c.harness), files(t)
			f.Model, f.ProviderURL = "openai-compatible/some-model", "https://models.example/v1"
			if err := d.WriteHome(f); err != nil {
				t.Fatal(err)
			}
			if err := d.WriteKey(f, testKey); err != nil {
				t.Fatal(err)
			}
			// The MCP writer, which runs after it, keeps the key and the mode.
			if _, err := d.WriteMCP(f, []harness.MCPServer{{Name: "n", Command: "/t"}}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.Home, c.file)
			got := jsonFile(t, path)
			if !strings.Contains(got, c.want) || strings.Contains(got, "MODEL_API_KEY") {
				t.Errorf("%s: %s", c.file, got)
			}
			if m := mode(t, path); m != 0o600 {
				t.Errorf("%s is %o, want 600", c.file, m)
			}
		})
	}
}

// Every agent harness with a shell says how it reads its key; only agy keeps it in the agent's
// environment, Cursor takes it on its command line, and the rest from their own configuration.
func TestHarnessKeyWays(t *testing.T) {
	for _, d := range harness.All() {
		if !d.Agent || d.ToolsOnly {
			continue
		}
		var got string
		switch {
		case d.WriteKey != nil:
			got = "file"
		case d.KeyOnCommandLine:
			got = "argv"
		case d.KeyInEnv != "":
			got = "env"
		}
		want := map[string]string{"agy": "env", "cursor": "argv"}[d.Name]
		if want == "" {
			want = "file"
		}
		if got != want || d.KeyWays() != 1 {
			t.Errorf("%s reads its key from %q (%d ways), want %q", d.Name, got, d.KeyWays(), want)
		}
	}
}
