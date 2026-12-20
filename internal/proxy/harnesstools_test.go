package proxy

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// providerTools reads each API's provider-side tools into a closed vocabulary: the CLI's own
// tools (Anthropic's untyped or custom, OpenAI's functions, Gemini's function declarations) aren't
// any; a type it doesn't know is "<api>:unknown", never the client's own words.
func TestProviderToolsClassified(t *testing.T) {
	for _, c := range []struct {
		meter, body string
		want        []string
	}{
		{MeterAnthropic, `{"tools":[{"name":"Bash","input_schema":{}},{"type":"custom","name":"x","input_schema":{}}]}`, nil},
		{MeterAnthropic, `{"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":8}]}`, []string{ToolAnthropicWebSearch}},
		{MeterAnthropic, `{"tools":[{"type":"web_search_20260209","name":"web_search"}]}`, []string{"anthropic:web_search_other"}},
		{MeterAnthropic, `{"tools":[{"type":"web_fetch_20250910","name":"web_fetch"},{"type":"code_execution_20250825"}]}`, []string{"anthropic:web_fetch", "anthropic:code_execution"}},
		{MeterAnthropic, `{"tools":[{"type":"advisor_20260301"},{"type":"computer_20250124"},{"type":"Évil type with words"}]}`, []string{"anthropic:advisor", "anthropic:computer", "anthropic:unknown"}},
		{MeterAnthropic, `{"mcp_servers":[{"type":"url","url":"https://x.test/mcp"}]}`, []string{"anthropic:mcp_servers"}},
		{MeterAnthropic, `{"mcp_servers":[],"container":null}`, nil},
		{MeterAnthropic, `{"container":"cntr_1"}`, []string{"anthropic:container"}},
		{MeterAnthropic, `{"tools":"web_search"}`, []string{"unreadable:tools"}},
		{MeterAnthropic, `{"tools":[{"type":"custom","Type":"web_fetch_20250910"}]}`, []string{"unreadable:tools"}},
		{MeterOpenAIResponses, `{"tools":[{"type":"function","name":"shell"},{"type":"custom","name":"apply"}]}`, nil},
		{MeterOpenAIResponses, `{"tools":[{"type":"web_search"},{"type":"image_generation"},{"type":"mcp","server_url":"https://x.test"},{"type":"brand_new"}]}`,
			[]string{"openai:web_search", "openai:image_generation", "openai:mcp", "openai:unknown"}},
		{MeterOpenAIResponses, `{"prompt":{"id":"pmpt_1"}}`, []string{"openai:stored_prompt"}},
		{MeterOpenAIChat, `{"model":"qwen/qwen3-coder-next:online","tools":[{"type":"function"}],"web_search_options":{},"plugins":[{"id":"web"}]}`,
			[]string{"chat:web_search_options", "chat:plugins", "chat:model_variant"}},
		{MeterOpenAIChat, `{"model":"@preset/x","models":["a/b:online"],"preset":"p"}`, []string{"chat:models", "chat:preset", "chat:model_variant"}},
		{MeterOpenAIChat, `{"model":"perplexity/sonar-pro"}`, []string{"chat:search_model"}},
		{MeterOpenAIChat, `{"model":"qwen/qwen3-coder-next"}`, nil},
		{MeterOpenAIResponses, `{"model":"gpt-5-search-api"}`, []string{"openai:search_model"}},
		{MeterOpenAIResponses, `{"model":"gpt-6.2-sol","tools":[]}`, nil},
		{MeterOpenAIChat, `{"tools":[{"type":"custom"}]}`, []string{"chat:unknown"}},
		{MeterGemini, `{"tools":[{"functionDeclarations":[]},{"googleSearch":{}}]}`, []string{ToolGeminiGoogleSearch}},
		{MeterGemini, `{"tools":[{"urlContext":{}},{"codeExecution":{}},{"somethingNew":{}}]}`, []string{"gemini:url_context", "gemini:code_execution", "gemini:unknown"}},
		{MeterGemini, `{"cachedContent":"cachedContents/1"}`, []string{"gemini:cached_content"}},
		{MeterGemini, `{"tools":null}`, nil},
		{MeterGemini, `{"tools":[{}]}`, []string{"unreadable:tools"}},
	} {
		f, ok := callFields([]byte(c.body))
		if !ok {
			t.Fatalf("%s: unreadable", c.body)
		}
		got := providerTools(c.meter, f)
		slices.Sort(got)
		want := slices.Clone(c.want)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s %s: %v, want %v", c.meter, c.body, got, want)
		}
	}
}

// A metered call declaring a provider-side tool its harness isn't allowed is refused before it
// goes (cap or not), recorded "harness provider tool" with the tool's family and counted in the
// proxy's spend file; the tools the harness is allowed go.
func TestHarnessProviderToolRefused(t *testing.T) {
	var mu sync.Mutex
	var got []string
	cfg := meterConfig(0)
	cfg.Harness.ProviderTools = []string{ToolAnthropicWebSearch, ToolGeminiGoogleSearch}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.model.test": func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, string(b))
		mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1beta/"):
			fixture(t, w, "gemini.sse")
		case r.URL.Path == "/v1/responses":
			fixture(t, w, "responses.json")
		default:
			fixture(t, w, "anthropic.json")
		}
	}})
	for _, c := range []struct {
		path, body string
		tool       string // "" when it goes
	}{
		{"/v1/messages", `{"model":"claude-haiku-5-5","tools":[{"type":"web_search_20250305","name":"web_search"}]}`, ""},
		{"/v1/messages", `{"model":"claude-haiku-5-5","tools":[{"type":"web_fetch_20250910","name":"web_fetch"}]}`, "anthropic:web_fetch"},
		{"/v1/messages", `{"model":"claude-haiku-5-5","mcp_servers":[{"type":"url","url":"https://x.test"}]}`, "anthropic:mcp_servers"},
		{"/v1/responses", `{"model":"gpt-6.2-sol","tools":[{"type":"web_search"}]}`, "openai:web_search"},
		{"/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", `{"tools":[{"googleSearch":{}}]}`, ""},
		{"/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", `{"tools":[{"urlContext":{}}]}`, "gemini:url_context"},
	} {
		resp, _ := e.harnessCall(c.path, c.body)
		if want := map[bool]int{true: 200, false: 403}[c.tool == ""]; resp.StatusCode != want {
			t.Errorf("%s %s: %d, want %d", c.path, c.body, resp.StatusCode, want)
		}
	}
	mu.Lock()
	if len(got) != 2 {
		t.Errorf("the provider got %d calls, want the 2 allowed", len(got))
	}
	mu.Unlock()
	var tools []string
	for _, l := range e.lines(6) {
		if l.Request.Refused == rec.RefusedHarnessTool {
			if l.Request.HarnessRefusal != rec.HarnessRefusedProviderTool {
				t.Errorf("reason %q", l.Request.HarnessRefusal)
			}
			tools = append(tools, l.Request.HarnessTool)
		}
	}
	slices.Sort(tools)
	if want := []string{"anthropic:mcp_servers", "anthropic:web_fetch", "gemini:url_context", "openai:web_search"}; !slices.Equal(tools, want) {
		t.Errorf("recorded tools %v, want %v", tools, want)
	}
	if hs := e.harnessSpend(); len(hs.RefusedTools) != 4 || hs.RefusedTools["openai:web_search"] != 1 {
		t.Errorf("spend file's refused tools %v", hs.RefusedTools)
	}

	// A harness allowed none: Anthropic's web search is refused too.
	u := meterEnv(t, 0, func(w http.ResponseWriter, r *http.Request) { fixture(t, w, "anthropic.json") })
	if resp, _ := u.harnessCall("/v1/messages", `{"model":"claude-haiku-5-5","tools":[{"type":"web_search_20250305","name":"web_search"}]}`); resp.StatusCode != 403 {
		t.Errorf("web search with none allowed: %d", resp.StatusCode)
	}
}

// Over Codex's WebSocket, a create declaring a provider-side tool closes the socket before it
// goes, counted in the spend file by tool and as a socket refusal; so does another message
// declaring one.
func TestHarnessSocketProviderToolRefused(t *testing.T) {
	for _, msg := range []string{
		`{"type":"response.create","model":"gpt-6.2-sol","tools":[{"type":"image_generation"}]}`,
		`{"type":"response.create","response":{"model":"gpt-6.2-sol","tools":[{"type":"image_generation"}]}}`,
		`{"type":"session.update","tools":[{"type":"image_generation"}]}`,
		`{"type":"session.update","response":{"tools":[{"type":"image_generation"}]}}`,
	} {
		hm := socketMeter(t, 0)
		rwc := &socketRWC{}
		s := newHarnessSocket(hm, MeterOpenAIResponses, rwc)
		if _, err := s.Write(clientMsg(msg)); err == nil || rwc.sent() != 0 {
			t.Errorf("%s: went (%v)", msg, err)
		}
		if hs := hm.snapshot(); hs.RefusedTools["openai:image_generation"] != 1 || hs.SocketRefused[rec.HarnessRefusedProviderTool] != 1 {
			t.Errorf("%s: spend %+v", msg, hs)
		}
	}
	hm := socketMeter(t, 0)
	s := newHarnessSocket(hm, MeterOpenAIResponses, &socketRWC{})
	if _, err := s.Write(clientMsg(`{"type":"response.create","model":"gpt-6.2-sol","tools":[{"type":"function","name":"shell"}]}`)); err != nil {
		t.Errorf("a create with the CLI's own tools: %v", err)
	}
}

// A config naming a provider tool family that isn't one is refused.
func TestHarnessProviderToolsValidated(t *testing.T) {
	cfg := meterConfig(0)
	cfg.Harness.ProviderTools = []string{"anthropic:web-search"}
	if err := cfg.validateHarness(); err == nil || !strings.Contains(err.Error(), "provider tool") {
		t.Errorf("err %v", err)
	}
}
