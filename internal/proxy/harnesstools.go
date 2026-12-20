package proxy

// Provider-side tools on the harness's model calls (HarnessKey.ProviderTools).

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// The families of provider-side tools a harness may be allowed (harness.Def.ProviderTools): tools
// the provider runs itself, reaching hosts the proxy never sees.
const (
	ToolAnthropicWebSearch = "anthropic:web_search"
	ToolGeminiGoogleSearch = "gemini:google_search"
)

// The provider-side tool types each API names, by the family they're counted under: a closed
// vocabulary, so a client's own type names never reach the record or the logs (any other type is
// "<api>:unknown").
var (
	anthropicTools = map[string]string{"web_fetch": "web_fetch", "code_execution": "code_execution", "bash": "bash",
		"text_editor": "text_editor", "computer": "computer", "memory": "memory", "advisor": "advisor", "mcp_toolset": "mcp",
		"tool_search_tool_regex": "tool_search", "tool_search_tool_bm25": "tool_search"}
	openaiTools = map[string]string{"web_search": "web_search", "web_search_preview": "web_search", "file_search": "file_search",
		"code_interpreter": "code_interpreter", "image_generation": "image_generation", "mcp": "mcp",
		"computer_use_preview": "computer_use", "computer_use": "computer_use", "computer": "computer_use", "local_shell": "local_shell",
		"shell": "shell", "apply_patch": "apply_patch", "tool_search": "tool_search", "namespace": "namespace"}
	geminiTools = map[string]string{"googlesearch": "google_search", "google_search": "google_search",
		"googlesearchretrieval": "google_search_retrieval", "google_search_retrieval": "google_search_retrieval",
		"urlcontext": "url_context", "url_context": "url_context", "codeexecution": "code_execution", "code_execution": "code_execution",
		"filesearch": "file_search", "file_search": "file_search", "googlemaps": "google_maps", "google_maps": "google_maps",
		"computeruse": "computer_use", "computer_use": "computer_use", "mcpservers": "mcp", "mcp_servers": "mcp",
		"retrieval": "retrieval", "enterprisewebsearch": "enterprise_web_search", "enterprise_web_search": "enterprise_web_search"}
)

// searchModelRE is a model that searches the web on every call with no tool declared: OpenAI's
// search models (gpt-4o-search-preview, gpt-5-search-api), Perplexity's sonar.
var searchModelRE = regexp.MustCompile(`(^|[-/])search([-_]|$)|(^|/)sonar`)

// anthropicToolRE is an Anthropic server tool type: its name and version date (web_search_20250305).
var anthropicToolRE = regexp.MustCompile(`^([a-z_]+?)_(\d{8})$`)

// providerTools are the families of provider-side tools a metered call's body declares (by its
// meter's API), each once, in order: anything but the CLI's own tools (functions it runs itself),
// and fields that reach the provider's own tools another way (Anthropic's MCP servers and
// container, Chat Completions' web search options, plugins and ":online" models, a Responses
// stored prompt, a Gemini cached content). A tools list that can't be read is "unreadable:tools":
// it could hide one.
func providerTools(meter string, f map[string]json.RawMessage) []string {
	var out []string
	add := func(family string) {
		if !slices.Contains(out, family) {
			out = append(out, family)
		}
	}
	// set: the field is there and not null (an empty object turns some tools on); an empty list
	// declares nothing.
	set := func(k string) bool {
		v, ok := f[k]
		t := string(bytes.TrimSpace(v))
		return ok && t != "null" && t != "[]" && t != `""`
	}
	var tools []map[string]json.RawMessage
	if raw, ok := f["tools"]; ok && string(bytes.TrimSpace(raw)) != "null" {
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) != nil {
			return []string{"unreadable:tools"}
		}
		for _, x := range list {
			t, ok := callFields(x)
			if !ok {
				return []string{"unreadable:tools"}
			}
			tools = append(tools, t)
		}
	}
	str := func(t map[string]json.RawMessage, k string) (string, bool) {
		v, ok := t[k]
		if !ok || string(bytes.TrimSpace(v)) == "null" {
			return "", true
		}
		var s string
		return s, json.Unmarshal(v, &s) == nil
	}
	known := func(api string, vocab map[string]string, typ string) string {
		if fam, ok := vocab[typ]; ok {
			return api + fam
		}
		return api + "unknown"
	}
	switch meter {
	case MeterAnthropic:
		for _, t := range tools {
			typ, ok := str(t, "type")
			switch {
			case !ok:
				add("unreadable:tools")
			case typ == "" || typ == "custom":
			case typ == anthropicWebSearchType:
				add(ToolAnthropicWebSearch)
			default:
				name := typ
				if m := anthropicToolRE.FindStringSubmatch(typ); m != nil {
					name = m[1]
				}
				if name == "web_search" {
					add("anthropic:web_search_other") // another version (a newer one filters with code execution)
				} else {
					add(known("anthropic:", anthropicTools, name))
				}
			}
		}
		for _, k := range []string{"mcp_servers", "container"} {
			if set(k) {
				add("anthropic:" + k)
			}
		}
	case MeterOpenAIResponses, MeterOpenAIChat:
		api := "openai:"
		if meter == MeterOpenAIChat {
			api = "chat:"
		}
		for _, t := range tools {
			typ, ok := str(t, "type")
			switch {
			case !ok:
				add("unreadable:tools")
			case typ == "function", typ == "custom" && meter == MeterOpenAIResponses:
			default:
				add(known(api, openaiTools, typ))
			}
		}
		if meter == MeterOpenAIResponses && set("prompt") {
			add("openai:stored_prompt") // a stored prompt can carry its own tools
		}
		var model string
		json.Unmarshal(f["model"], &model)
		if searchModelRE.MatchString(strings.ToLower(model)) {
			add(api + "search_model") // a model that searches on every call, with no tool declared
		}
		if meter == MeterOpenAIChat {
			// OpenRouter's: web search options, plugins (its web plugin), fallback models and presets,
			// which can carry either, and a model variant (":online" searches).
			for _, k := range []string{"web_search_options", "plugins", "models", "preset"} {
				if set(k) {
					add("chat:" + k)
				}
			}
			if strings.Contains(model, ":") || strings.HasPrefix(model, "@") {
				add("chat:model_variant")
			}
		}
	case MeterGemini:
		for _, t := range tools {
			if len(t) == 0 {
				add("unreadable:tools") // a tool that says nothing of what it is
			}
			for k, v := range t {
				if string(bytes.TrimSpace(v)) == "null" {
					continue
				}
				if k != "functiondeclarations" && k != "function_declarations" {
					add(known("gemini:", geminiTools, k))
				}
			}
		}
		if set("cachedcontent") || set("cached_content") {
			add("gemini:cached_content") // a cached content can carry its own tools
		}
	}
	return out
}

// anthropicWebSearchType is the version of Anthropic's web search Claude Code's WebSearch declares,
// the one ToolAnthropicWebSearch allows.
const anthropicWebSearchType = "web_search_20250305"

// ToolFamilies are the provider-side tool families a harness may be allowed.
var ToolFamilies = []string{ToolAnthropicWebSearch, ToolGeminiGoogleSearch}

// refusedTool is the first provider-side tool f declares that the harness isn't allowed, "" for
// none.
func (k *HarnessKey) refusedTool(meter string, f map[string]json.RawMessage) string {
	for _, t := range providerTools(meter, f) {
		if !slices.Contains(k.ProviderTools, t) {
			return t
		}
	}
	return ""
}
