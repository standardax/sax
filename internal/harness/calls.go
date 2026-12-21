package harness

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/pattern"
)

// Call is one request a harness's CLI makes with its key: the proxy swaps the real key into a
// request only when it is one of the run's calls (Def.Calls), and refuses any other request on the
// harness's hosts that carries the key's placeholder (guarantees.md, "The harness's model key").
// Each table is what the CLI was recorded sending with its key, nothing more: no batches, files,
// fine-tuning, admin, assistants or uploads, which any process in the sandbox could otherwise use
// with the real key, uncounted and, for the asynchronous ones, after the run.
type Call struct {
	Method string // GET or POST
	Host   string // a host of the key's scope
	// Path is the request's path exactly, or with one {param} standing for the start of one
	// segment, up to the literal rest of it: a model ("/v1beta/models/{model}:generateContent") or
	// an ID of the CLI's own ("/api/eval/{key}"), letters, digits, ".", "_" and "-".
	Path string
	// WebSocket says the call is a WebSocket upgrade (Codex's model connection); every other call
	// must not be one.
	WebSocket bool
	// Meter is how the proxy reads the response's spend (a Meter* constant), "" for a call that
	// bills nothing (a token count, the CLI's telemetry and settings).
	Meter string
	// PerCallUSD is what each answered call costs with Meter MeterPerCall.
	PerCallUSD float64
	// WebSearch says the call is one web search the provider bills per call: the runner prices it
	// at the run's model's web search fee, as the harness's driver prices the searches it reports,
	// and at PerCallUSD (the provider's highest fee) when the model's price has none.
	WebSearch bool
	// Body is the API whose request body an unmetered call carries (a Meter* name but
	// MeterPerCall: a token count's): the proxy reads it before the key goes into it, as it does
	// a metered call's, for provider-side tools and content the provider would fetch itself.
	Body string
}

// The provider-side tool families a harness may be allowed (Def.ProviderTools); the proxy reads
// the same names (proxy.Tool*).
const (
	ToolAnthropicWebSearch = "anthropic:web_search" // Claude Code's WebSearch: Anthropic's web search tool
	ToolGeminiGoogleSearch = "gemini:google_search" // agy's search_web: Grounding with Google Search
)

// The ways a call's response is metered: the provider's own usage figures, priced with sax's
// table (price), or a fixed price per call. The proxy reads the same names
// (proxy.HarnessCall.Meter).
const (
	MeterAnthropic       = "anthropic"        // Messages: usage in the JSON or the SSE stream's message_start and message_delta
	MeterOpenAIResponses = "openai-responses" // Responses: usage in the JSON, or the response.completed event (SSE or WebSocket)
	MeterOpenAIChat      = "openai-chat"      // Chat Completions: usage in the JSON or the stream's last chunk
	MeterGemini          = "gemini"           // generateContent: usageMetadata in the JSON or the stream's last chunk
	MeterPerCall         = "per-call"         // PerCallUSD for each answered call
)

// Meters are the Meter values a call may have ("" included: unmetered).
var Meters = []string{"", MeterAnthropic, MeterOpenAIResponses, MeterOpenAIChat, MeterGemini, MeterPerCall}

// anthropicCalls are the Messages API's model calls: what Claude Code, and OpenCode and Pi on
// Anthropic, send with the key.
func anthropicCalls(host, base string) []Call {
	return []Call{
		{Method: "POST", Host: host, Path: base + "/messages", Meter: MeterAnthropic},
		{Method: "POST", Host: host, Path: base + "/messages/count_tokens", Body: MeterAnthropic},
	}
}

// openAICalls are OpenAI's model calls through the Responses and Chat Completions APIs.
func openAICalls(host, base string) []Call {
	return []Call{
		{Method: "POST", Host: host, Path: base + "/responses", Meter: MeterOpenAIResponses},
		{Method: "POST", Host: host, Path: base + "/chat/completions", Meter: MeterOpenAIChat},
	}
}

// AnthropicCallsAt are the Messages API's calls at host under base (Fireworks serves one).
func AnthropicCallsAt(host, base string) []Call { return anthropicCalls(host, base) }

// AnthropicCalls is anthropicCalls on Anthropic's own API.
func AnthropicCalls() []Call { return anthropicCalls("api.anthropic.com", "/v1") }

// OpenAICalls is openAICalls on OpenAI's own API.
func OpenAICalls() []Call { return openAICalls("api.openai.com", "/v1") }

// ChatCalls are an OpenAI-compatible provider's Chat Completions call under base.
func ChatCalls(host, base string) []Call {
	return []Call{{Method: "POST", Host: host, Path: base + "/chat/completions", Meter: MeterOpenAIChat}}
}

// CompatibleCalls are a compatible provider's calls under its base URL (-provider-url): the
// Messages API's for "anthropic" (under the URL, or its /v1), OpenAI's for "openai" (nil for a URL
// with no host).
func CompatibleCalls(api, base string) []Call {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil
	}
	host, p := pattern.CanonHost(u.Scheme, u.Host), strings.TrimSuffix(u.Path, "/")
	switch api {
	case "anthropic":
		// OpenCode's SDK appends /messages to the base URL, Pi's Anthropic SDK /v1/messages.
		return append(anthropicCalls(host, p), anthropicCalls(host, p+"/v1")...)
	case "openai":
		return openAICalls(host, p)
	}
	return nil
}

// Calls are the requests the run's key may be swapped into, for model on base (a compatible
// provider's URL): its provider's, for a multi-provider harness. nil when the harness has no key
// for model.
func (d Def) Calls(model, base string) []Call {
	if d.Providers != nil {
		if p, ok := ProviderOf(model); ok {
			if pr, ok := d.Providers[p]; ok {
				if pr.Compatible != "" {
					return CompatibleCalls(pr.Compatible, base)
				}
				return cloneCalls(pr.Calls)
			}
		}
		return nil
	}
	return cloneCalls(d.KeyCalls)
}

func cloneCalls(cs []Call) []Call {
	if cs == nil {
		return nil
	}
	return append([]Call(nil), cs...)
}

// paramRE is a call path's {param}.
var paramRE = regexp.MustCompile(`\{[^}/]*\}`)

// checkCalls refuses a key's calls that could reach past its scope or that the proxy couldn't
// read: none for a key that has a scope, a method other than GET and POST, a host not in the
// scope, a path that isn't plain (CheckCallPath), or a meter the proxy doesn't know.
func checkCalls(who string, scope []Scope, calls []Call) error {
	if len(scope) > 0 && len(calls) == 0 {
		return fmt.Errorf("%s: a key with a scope and no calls", who)
	}
	for _, c := range calls {
		if c.Method != "GET" && c.Method != "POST" {
			return fmt.Errorf("%s: call %s %s%s: the method must be GET or POST", who, c.Method, c.Host, c.Path)
		}
		in := false
		probe := paramRE.ReplaceAllString(c.Path, "p")
		for _, s := range scope {
			if _, ok := (pattern.Spec{Host: s.Host, Path: s.Path}).Match(c.Host, probe, nil); ok {
				in = true
			}
		}
		if !in {
			return fmt.Errorf("%s: call %s %s%s isn't in its key's scope", who, c.Method, c.Host, c.Path)
		}
		if err := CheckCallPath(c.Path); err != nil {
			return fmt.Errorf("%s: call %s %s%s: %v", who, c.Method, c.Host, c.Path, err)
		}
		known := false
		for _, m := range Meters {
			known = known || c.Meter == m
		}
		if !known || (c.Meter == MeterPerCall) != (c.PerCallUSD > 0) {
			return fmt.Errorf("%s: call %s %s%s: meter %q with a per-call price of %v", who, c.Method, c.Host, c.Path, c.Meter, c.PerCallUSD)
		}
		if c.Body != "" && (c.Meter != "" || c.WebSocket || c.Method != "POST" || c.Body == MeterPerCall || !slices.Contains(Meters, c.Body)) {
			return fmt.Errorf("%s: call %s %s%s: body %q: only an unmetered call's, a model API's", who, c.Method, c.Host, c.Path, c.Body)
		}
		if c.WebSocket && c.Method != "GET" {
			return fmt.Errorf("%s: call %s %s%s: a WebSocket call is a GET", who, c.Method, c.Host, c.Path)
		}
	}
	return nil
}

// CheckCallPath refuses a call path that isn't plain: not absolute, an escape, query, fragment,
// ";" or "\\", a dot or empty segment, a "*", or more than one {param} or one that doesn't start a
// segment.
func CheckCallPath(p string) error {
	switch {
	case !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "%?#\\;*"):
		return fmt.Errorf("the path must be absolute, with no escapes, query, fragment or \"*\"")
	case path.Clean(p) != p:
		return fmt.Errorf("the path must be plain, with no dot or empty segments")
	}
	open := strings.Count(p, "{")
	if open > 1 || open != strings.Count(p, "}") {
		return fmt.Errorf("the path may hold one {param}")
	}
	if open == 1 {
		i, j := strings.Index(p, "{"), strings.Index(p, "}")
		if p[i-1] != '/' || j < i+2 || strings.Contains(p[i:j], "/") {
			return fmt.Errorf("the path's {param} must start a segment")
		}
	}
	return nil
}
