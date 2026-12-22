// Package common holds what every harness driver does alike: running a turn's command
// (RunTurn), reading its CLI's version once (Version), a running total's delta (UsageDelta),
// paths under the agent's working folder, shell command lines, URLs in a tool's output, a price
// for provider/model, and the tail of a failed command's output. One copy, so the drivers can't
// drift apart.
package common

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
)

// Work is the agent's working folder in the sandbox.
const Work = "/work"

// WorkDir is where a driver runs its harness: dir (an absolute path in the sandbox the run gave),
// or Work when it gave none.
func WorkDir(dir string) string {
	if dir == "" {
		return Work
	}
	return dir
}

// RelPath makes an absolute path under Work relative to it ("/work" itself is "."); an absolute
// path is cleaned first, so "/work/src/../b.js" is "b.js" and "/work/../etc" is "/etc". Another
// absolute path ("/workshop/x", "/tmp/x") stays absolute; a relative one stays as it is.
func RelPath(p string) string {
	if !strings.HasPrefix(p, "/") {
		return p
	}
	c := path.Clean(p)
	if c == Work {
		return "."
	}
	if rest, ok := strings.CutPrefix(c, Work+"/"); ok {
		return rest
	}
	return c
}

// SplitArgs splits a shell command line simply: whitespace outside quotes separates words,
// single and double quotes group, a backslash escapes the next character outside single quotes.
// Operators (|, &&, ;) stay inside words or as their own words; it's not a shell parser.
func SplitArgs(s string) []string {
	var args []string
	var cur strings.Builder
	inWord := false
	var quote rune
	escaped := false
	for _, r := range s {
		switch {
		case escaped:
			// In double quotes a backslash escapes only $, `, ", \ and a newline (POSIX sh): before
			// anything else it's kept.
			if quote == '"' && !strings.ContainsRune("$`\"\\\n", r) {
				cur.WriteRune('\\')
			}
			cur.WriteRune(r)
			escaped = false
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			switch r {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				cur.WriteRune(r)
			}
		case r == '\\':
			escaped, inWord = true, true
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if inWord {
				args = append(args, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return strings.Fields(s) // unbalanced: fall back to plain fields
	}
	if inWord {
		args = append(args, cur.String())
	}
	return args
}

var urlRE = regexp.MustCompile(`https?://[^\s"'<>()\[\]]+`)

// URLsIn are the URLs in s (a search's output), in order, without repeats, without trailing
// punctuation.
func URLsIn(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, u := range urlRE.FindAllString(s, -1) {
		u = strings.TrimRight(u, ".,;:")
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

// LookupPrice is a model's price: the table's entry for the model as named, else, for
// provider/model, for the model ID alone (Anthropic's and OpenAI's models are priced under their
// own names).
func LookupPrice(prices map[string]price.Price, model string) (price.Price, bool) {
	if model == "" {
		return price.Price{}, false
	}
	if p, ok := prices[model]; ok {
		return p, true
	}
	if _, id, ok := strings.Cut(model, "/"); ok {
		p, ok := prices[id]
		return p, ok
	}
	return price.Price{}, false
}

// Tail is the last n bytes of a command's output, trimmed, at a character's boundary, with "…"
// where it was cut: for an error message.
func Tail(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) <= n {
		return s
	}
	cut := len(s) - n
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	return "…" + s[cut:]
}

// ModelProviders are the providers OpenCode and Pi run on through sax, a fresh copy for each
// harness that registers them: Anthropic and OpenAI; OpenRouter, Fireworks, Baseten and Together,
// which serve the open models (each harness's own built-in provider, at its public API); and any
// OpenAI- or Anthropic-compatible API at a base URL the run gives (-provider-url). A run's model is
// <provider>/<model ID>: the provider is one of these names, and the model ID is exactly what the
// provider's own API and model pages call it ("openrouter/qwen/qwen3-coder-next",
// "fireworks/accounts/fireworks/models/kimi-k3", "anthropic/claude-sonnet-5-6"). The provider
// chooses the key's variable and the hosts the key may reach; the harness's ProviderNames turn it
// into the harness's own name (OpenCode calls Fireworks "fireworks-ai"). The key is the run's
// harness credential, as for every harness: the agent's variable holds a placeholder and the
// proxy swaps the real key only on the provider's API (its scope).
func ModelProviders() map[string]harness.Provider {
	return map[string]harness.Provider{
		"anthropic": {KeyVar: "ANTHROPIC_API_KEY", Scope: []harness.Scope{{Host: "api.anthropic.com", Path: "/*"}}, Calls: harness.AnthropicCalls()},
		"openai":    {KeyVar: "OPENAI_API_KEY", Scope: []harness.Scope{{Host: "api.openai.com", Path: "/*"}}, Calls: harness.OpenAICalls()},
		"openrouter": {KeyVar: "OPENROUTER_API_KEY", Scope: []harness.Scope{{Host: "openrouter.ai", Path: "/api/*"}},
			Calls: harness.ChatCalls("openrouter.ai", "/api/v1")},
		// Fireworks serves the Messages API too, which OpenCode uses for some of its models.
		"fireworks": {KeyVar: "FIREWORKS_API_KEY", Scope: []harness.Scope{{Host: "api.fireworks.ai", Path: "/inference/*"}},
			Calls: append(harness.ChatCalls("api.fireworks.ai", "/inference/v1"), harness.AnthropicCallsAt("api.fireworks.ai", "/inference/v1")...)},
		"baseten": {KeyVar: "BASETEN_API_KEY", Scope: []harness.Scope{{Host: "inference.baseten.co", Path: "/*"}},
			Calls: harness.ChatCalls("inference.baseten.co", "/v1")},
		"together": {KeyVar: "TOGETHER_API_KEY", Scope: []harness.Scope{{Host: "api.together.xyz", Path: "/*"}},
			Calls: harness.ChatCalls("api.together.xyz", "/v1")},
		// A compatible API at the run's base URL: its key's variable is a neutral one the harness's
		// configuration names, and its scope the URL's host and path (harness.ProviderScope).
		"openai-compatible":    {KeyVar: "MODEL_API_KEY", Compatible: "openai"},
		"anthropic-compatible": {KeyVar: "MODEL_API_KEY", Compatible: "anthropic"},
	}
}

// ProviderKeyEnv is a multi-provider harness's default key variable on the host for a model: its
// provider's ("" for a model naming none it knows).
func ProviderKeyEnv(model string) string {
	if p, ok := harness.ProviderOf(model); ok {
		return ModelProviders()[p].KeyVar
	}
	return ""
}

// resumeIDRE is what a session ID a harness's CLI printed may be before a driver puts it on the
// next turn's argv (--resume, resume, --conversation): one plain token, never one a CLI would read
// as a flag.
var resumeIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// ResumeID reports whether id may resume a session; when it may not, the driver notes it
// (ResumeNote) and the next turn starts a new session (self-harm only: the ID is the agent's
// CLI's own).
func ResumeID(id string) bool { return resumeIDRE.MatchString(id) }

// ResumeNote is the note for a session ID ResumeID refused.
func ResumeNote(harnessName, id string) string {
	return fmt.Sprintf("%s: its session ID %q isn't one sax passes back to it: the next turn starts a new session", harnessName, Tail([]byte(id), 80))
}
