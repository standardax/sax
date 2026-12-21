package proxy

// How a metered harness call's answer is read for its usage (harnessmeter.go).

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/sse"
)

// meterLimit bounds what a call's meter holds of a response it reads whole (a JSON answer, an
// encoded one, one SSE event): past it the call is unmetered.
const meterLimit = 16 << 20

// callMeter reads one metered call's response as it passes to the client, for its usage.
type callMeter struct {
	kind     string
	reqModel string // the model the request named (a Gemini call's path), "" when unknown
	perCall  float64
	sse      *sse.Parser
	body     bytes.Buffer // a JSON answer (or an encoded one), read whole
	enc      string       // the response's Content-Encoding, "" for none
	stream   bool         // an unencoded event stream, read as it passes
	encSSE   bool         // an event stream that came encoded anyway: read whole, decoded at its end
	over     bool         // past meterLimit
	broken   bool         // a stream event that couldn't be read
	eof      bool         // the response ended cleanly

	u        usage
	seen     bool // some usage was read
	terminal bool // the provider said the answer is complete
	failed   bool // the provider ended the answer with an error
	started  bool // the provider began the answer (a stream's first event of it): it may bill for it
	errored  bool // a stream's error event: started before it, its spend is unknown
	// streamed is the bytes of output the stream delivered (text, thinking, tool call arguments),
	// counted toward a conservative output estimate when an error cuts it (partial).
	streamed int64
	// serverTools are the provider-side tool blocks an Anthropic stream started (web search):
	// their searches and the input they add are reported only later, in message_delta.
	serverTools int64
	// hidden: the answer began output the stream doesn't show in full (Anthropic thinking, which is
	// billed whole but streamed summarized or redacted); maxOut the most output tokens the request
	// asked for (its bound), 0 when unknown.
	hidden bool
	maxOut int64
	// hm, when set, is told a response's ID as soon as the stream names it (markSeen), and of a
	// response the provider reports with a provider-side tool the harness isn't allowed (the
	// backstop: refuseTool, taint).
	hm *harnessMeter
	// tool is that tool, once reported: the call's response is never seen.
	tool string
}

func newCallMeter(kind, reqModel string, perCall float64, contentType, enc string) *callMeter {
	cm := &callMeter{kind: kind, reqModel: reqModel, perCall: perCall, enc: strings.ToLower(strings.TrimSpace(enc))}
	if cm.enc == "identity" {
		cm.enc = ""
	}
	ct := strings.ToLower(contentType)
	events := strings.HasPrefix(ct, "text/event-stream")
	cm.stream, cm.encSSE = events && cm.enc == "", events && cm.enc != ""
	if events {
		cm.sse = &sse.Parser{MaxLine: meterLimit, MaxEvent: meterLimit, On: func(ev sse.Event) { cm.event(ev.Type, []byte(ev.Data)) }}
	}
	return cm
}

func (cm *callMeter) Write(b []byte) (int, error) {
	if cm.kind == MeterPerCall {
		return len(b), nil
	}
	if cm.stream {
		cm.sse.Write(b)
		if cm.sse.Dropped > 0 {
			cm.broken = true
		}
		return len(b), nil
	}
	if cm.body.Len()+len(b) > meterLimit {
		cm.over = true
		return len(b), nil
	}
	cm.body.Write(b)
	return len(b), nil
}

// result is the call's usage once its response ended (eof: cleanly), and whether it was metered.
func (cm *callMeter) result() (usage, bool) {
	if cm.kind == MeterPerCall {
		return usage{usd: cm.perCall}, cm.eof
	}
	if !cm.stream && !cm.over {
		b := cm.body.Bytes()
		if cm.enc != "" {
			d, err := decodeBody(cm.enc, b, meterLimit, false)
			if err != nil {
				return usage{}, false
			}
			b = d
		}
		if cm.encSSE {
			cm.stream = true // read as the stream it is, now decoded
			cm.sse.Write(b)
			if cm.sse.Dropped > 0 {
				cm.broken = true
			}
		} else {
			cm.whole(b)
		}
	}
	if cm.stream && cm.eof && cm.sse != nil {
		// A last event the stream ended without its blank line after.
		if ev, ok := cm.sse.Pending(); ok {
			cm.event(ev.Type, []byte(ev.Data))
		}
	}
	cm.u.reqModel = cm.reqModel
	cm.u.variants = cm.kind == MeterOpenAIChat
	switch {
	case cm.over || cm.broken:
		return cm.u, false
	case cm.errored && cm.started && cm.seen && cm.u.tokens.Input > 0 && cm.u.tokens.Searches >= cm.serverTools &&
		(!cm.hidden || cm.maxOut > 0):
		// An error in a stream the provider had begun, after it reported its input (and every
		// search it ran): priced conservatively (partial), so the run goes on.
		cm.partial()
		return cm.u, true
	case cm.errored && cm.started:
		// An error in a stream the provider had begun, before it reported its input, or with a
		// search it ran unreported: what was read counts, and its spend is unknown past it.
		return cm.u, false
	case cm.failed && !cm.seen:
		cm.u.free = true // the provider's error before any usage: nothing billed
		return cm.u, true
	case !cm.seen:
		return cm.u, false
	case !cm.eof || cm.stream && !cm.terminal:
		// Cut before its end: what was read counts, and its spend is unknown past it.
		return cm.u, false
	}
	return cm.u, true
}

// partial makes a cut answer's usage conservative: its reported input, cached input priced at the
// full input rate, cache writes as reported (priced above input), and the more of its reported
// output and an estimate from the output it streamed (a token per byte: no tokenizer makes a
// token of less than a byte), its thinking at the most output it asked for (thinking is billed
// whole, streamed summarized), and for Gemini with Google Search allowed, one search.
func (cm *callMeter) partial() {
	t := &cm.u.tokens
	t.Cached = 0                            // Input already holds the cached tokens: all of it at the full rate
	if est := cm.streamed; est > t.Output { // one token per byte, at least the tokens streamed
		t.Output = est
	}
	if cm.hidden && cm.maxOut > t.Output {
		t.Output = cm.maxOut // thinking it didn't show: the most it asked for
	}
	if cm.kind == MeterGemini && t.Searches == 0 && cm.hm != nil && slices.Contains(cm.hm.key.ProviderTools, ToolGeminiGoogleSearch) {
		t.Searches = 1 // a grounded answer's search is reported only at its end
	}
	cm.u.partial = true
}

// deltaBytes is the length of the output strings a stream delta holds under keys (missing ones
// count nothing).
func deltaBytes(d map[string]json.RawMessage, keys ...string) int64 {
	var n int64
	for _, k := range keys {
		var s string
		if json.Unmarshal(d[k], &s) == nil {
			n += int64(len(s))
		}
	}
	return n
}

// whole reads a whole JSON answer: one object, or (Gemini's stream without alt=sse) an array of
// them.
func (cm *callMeter) whole(b []byte) {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '[' {
		var arr []json.RawMessage
		if json.Unmarshal(b, &arr) != nil {
			cm.broken = true
			return
		}
		for _, x := range arr {
			cm.event("", x)
		}
		cm.terminal = cm.terminal || cm.seen
		return
	}
	cm.event("", b)
	if cm.seen {
		cm.terminal = true
	}
}

// event reads one SSE event (its type, "message" when it named none) or whole JSON answer.
func (cm *callMeter) event(typ string, data []byte) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return
	}
	if cm.kind == MeterOpenAIChat && string(data) == "[DONE]" {
		cm.terminal = true
		return
	}
	var v map[string]json.RawMessage
	if json.Unmarshal(data, &v) != nil {
		if typ != "ping" {
			cm.broken = true
		}
		return
	}
	switch cm.kind {
	case MeterAnthropic:
		cm.anthropic(v)
	case MeterOpenAIResponses:
		cm.responses(v)
	case MeterOpenAIChat:
		cm.chat(v)
	case MeterGemini:
		cm.gemini(v)
	}
}

// anthropicUsage is the Messages API's usage object.
type anthropicUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreation            *struct {
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	ServerToolUse *struct {
		WebSearchRequests int64 `json:"web_search_requests"`
	} `json:"server_tool_use"`
}

// anthropic reads a Messages answer (a message object) or stream event: message_start's message
// and every message_delta carry usage, each field the most so far (the deltas are cumulative);
// message_stop ends it; an error before any usage bills nothing.
func (cm *callMeter) anthropic(v map[string]json.RawMessage) {
	var typ string
	json.Unmarshal(v["type"], &typ)
	switch typ {
	case "message_start":
		cm.started = true
		var m map[string]json.RawMessage
		if json.Unmarshal(v["message"], &m) == nil {
			cm.anthropicMessage(m)
		}
	case "message_delta":
		cm.anthropicUsage(v["usage"])
	case "content_block_start":
		var b struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(v["content_block"], &b) == nil {
			switch b.Type {
			case "server_tool_use":
				cm.serverTools++
			case "thinking", "redacted_thinking":
				cm.hidden = true
			}
		}
	case "content_block_delta":
		if d, ok := callFields(v["delta"]); ok {
			cm.streamed += deltaBytes(d, "text", "thinking", "partial_json")
		}
	case "message_stop":
		cm.terminal = true
	case "error":
		// An error after the answer's end changes nothing it billed.
		if !cm.terminal {
			cm.failed, cm.errored, cm.terminal = true, true, true
		}
	case "message":
		cm.anthropicMessage(v)
	case "":
		if e, ok := v["error"]; ok && string(e) != "null" {
			cm.failed = true // an error object answered with a 2xx
		}
	}
}

func (cm *callMeter) anthropicMessage(m map[string]json.RawMessage) {
	var model string
	if json.Unmarshal(m["model"], &model) == nil && model != "" {
		cm.u.model = model
	}
	cm.anthropicUsage(m["usage"])
}

func (cm *callMeter) anthropicUsage(raw json.RawMessage) {
	var u anthropicUsage
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &u) != nil {
		return
	}
	cm.seen = true
	t := &cm.u.tokens
	write := max(t.CacheWrite, u.CacheCreationInputTokens)
	read := max(t.Cached, u.CacheReadInputTokens)
	uncached := max(t.Input-t.Cached-t.CacheWrite, u.InputTokens)
	t.CacheWrite, t.Cached = write, read
	t.Input = uncached + read + write
	t.Output = max(t.Output, u.OutputTokens)
	if u.CacheCreation != nil {
		t.CacheWrite1h = max(t.CacheWrite1h, u.CacheCreation.Ephemeral1h)
	}
	if u.ServerToolUse != nil {
		t.Searches = max(t.Searches, u.ServerToolUse.WebSearchRequests)
	}
}

// responses reads a Responses answer (a response object) or stream event: the terminal events
// (completed, incomplete, failed, cancelled) carry the response with its usage; an error event, or
// a failed response with no usage, bills nothing. A cancelled response with no usage is unmetered:
// it may have been billed for what it made before the cancel.
func (cm *callMeter) responses(v map[string]json.RawMessage) {
	var typ string
	json.Unmarshal(v["type"], &typ)
	switch typ {
	case "response.created", "response.in_progress":
		cm.started = true
		// The response's ID, kept as one the proxy saw answered as soon as it's known: a client may
		// chain the next request on it before this one ends.
		if r, ok := callFields(v["response"]); ok {
			var id string
			json.Unmarshal(r["id"], &id)
			if !cm.backstop(id, r) && id != "" && cm.hm != nil {
				cm.hm.markSeen(id)
			}
		}
	case "response.completed", "response.incomplete", "response.failed", "response.cancelled", "response.done":
		var r map[string]json.RawMessage
		if json.Unmarshal(v["response"], &r) == nil {
			cm.response(r)
		}
		cm.terminal = true
		if typ == "response.failed" {
			cm.failed = true
		}
	case "error":
		// An error after the answer's end changes nothing it billed.
		if !cm.terminal {
			cm.failed, cm.errored, cm.terminal = true, true, true
		}
	case "":
		if _, ok := v["object"]; ok || v["usage"] != nil {
			cm.response(v)
		} else if e, ok := v["error"]; ok && string(e) != "null" {
			cm.failed = true // an error object answered with a 2xx
		}
	}
}

// response reads a response object: its model, usage and billed web searches; a failed one, or one
// carrying an error, is the provider's failure (billed only by its usage).
func (cm *callMeter) response(r map[string]json.RawMessage) {
	var id string
	if json.Unmarshal(r["id"], &id) == nil && id != "" && !cm.backstop(id, r) && cm.tool == "" {
		cm.u.id = id
	}
	var status string
	json.Unmarshal(r["status"], &status)
	if status == "failed" || len(r["error"]) > 0 && string(r["error"]) != "null" {
		cm.failed = true
	}
	var model string
	if json.Unmarshal(r["model"], &model) == nil && model != "" {
		cm.u.model = model
	}
	var u struct {
		InputTokens        int64 `json:"input_tokens"`
		OutputTokens       int64 `json:"output_tokens"`
		InputTokensDetails *struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	}
	if raw := r["usage"]; len(raw) > 0 && string(raw) != "null" && json.Unmarshal(raw, &u) == nil {
		cm.seen = true
		cm.errored = false // the response's own usage, after an error: its spend is known
		cm.u.tokens.Input, cm.u.tokens.Output = u.InputTokens, u.OutputTokens
		if u.InputTokensDetails != nil {
			cm.u.tokens.Cached = u.InputTokensDetails.CachedTokens
		}
	}
	var out []struct {
		Type   string `json:"type"`
		Action *struct {
			Type string `json:"type"`
		} `json:"action"`
	}
	if json.Unmarshal(r["output"], &out) == nil {
		var n int64
		for _, o := range out {
			// A search is billed; a page opened or searched in isn't.
			if o.Type == "web_search_call" && (o.Action == nil || o.Action.Type == "" || o.Action.Type == "search") {
				n++
			}
		}
		cm.u.tokens.Searches = n
	}
}

// backstop checks a Responses response object (its ID id) for a provider-side tool the harness
// isn't allowed, as the provider reports it: every request route was read before the call went,
// so one there came by a route the proxy doesn't read. The first is counted refused, and the
// response is never seen (taint), so no request may continue it. True once the call had one.
func (cm *callMeter) backstop(id string, r map[string]json.RawMessage) bool {
	if cm.hm == nil {
		return false
	}
	if cm.tool == "" {
		if t := cm.hm.key.serverToolOf(r); t != "" {
			cm.tool = t
			cm.hm.refuseTool(t)
		}
	}
	if cm.tool != "" {
		cm.u.id = ""
		cm.hm.taint(id)
		return true
	}
	return false
}

// chat reads a Chat Completions answer or stream chunk: the usage, in the last chunk of a stream
// that asked for it; [DONE] ends it.
func (cm *callMeter) chat(v map[string]json.RawMessage) {
	var model string
	if json.Unmarshal(v["model"], &model) == nil && model != "" {
		cm.u.model = model
	}
	if e, ok := v["error"]; ok && string(e) != "null" && !cm.terminal { // one after [DONE] changes nothing
		cm.failed = true
		cm.errored = cm.errored || cm.stream
	}
	var choices []struct {
		Delta map[string]json.RawMessage `json:"delta"`
	}
	if json.Unmarshal(v["choices"], &choices) == nil {
		for _, c := range choices {
			cm.streamed += deltaBytes(c.Delta, "content", "reasoning", "reasoning_content", "refusal")
			var calls []struct {
				Function map[string]json.RawMessage `json:"function"`
			}
			if json.Unmarshal(c.Delta["tool_calls"], &calls) == nil {
				for _, tc := range calls {
					cm.streamed += deltaBytes(tc.Function, "arguments")
				}
			}
		}
	}
	if cm.stream && !cm.failed {
		cm.started = true // any chunk of a stream: the provider began
	}
	var u struct {
		PromptTokens        int64 `json:"prompt_tokens"`
		CompletionTokens    int64 `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens     int64 `json:"cached_tokens"`
			CacheWriteTokens int64 `json:"cache_write_tokens"`
		} `json:"prompt_tokens_details"`
	}
	if raw := v["usage"]; len(raw) > 0 && string(raw) != "null" && json.Unmarshal(raw, &u) == nil {
		cm.seen = true
		cm.u.tokens.Input, cm.u.tokens.Output = u.PromptTokens, u.CompletionTokens
		if d := u.PromptTokensDetails; d != nil {
			cm.u.tokens.Cached, cm.u.tokens.CacheWrite = d.CachedTokens, d.CacheWriteTokens
		}
	}
	if !cm.stream {
		cm.terminal = true
	}
}

// gemini reads a generateContent answer or stream chunk: the last usageMetadata counts (each
// chunk's is the call's so far), and a grounded answer anywhere is one search.
func (cm *callMeter) gemini(v map[string]json.RawMessage) {
	if e, ok := v["error"]; ok && string(e) != "null" && !cm.terminal { // one after its finish changes nothing
		cm.failed = true
		cm.errored = cm.errored || cm.stream || cm.started
	}
	var u struct {
		Prompt     int64 `json:"promptTokenCount"`
		Cached     int64 `json:"cachedContentTokenCount"`
		Candidates int64 `json:"candidatesTokenCount"`
		Thoughts   int64 `json:"thoughtsTokenCount"`
		ToolPrompt int64 `json:"toolUsePromptTokenCount"`
	}
	if raw := v["usageMetadata"]; len(raw) > 0 && string(raw) != "null" && json.Unmarshal(raw, &u) == nil {
		cm.seen = true
		t := &cm.u.tokens
		t.Input = max(t.Input, u.Prompt+u.ToolPrompt)
		t.Cached = max(t.Cached, u.Cached)
		t.Output = max(t.Output, u.Candidates+u.Thoughts)
		cm.started = true // a chunk's usage: the provider began
	}
	var cands []struct {
		Content *struct {
			Parts []struct {
				Text         string          `json:"text"`
				FunctionCall json.RawMessage `json:"functionCall"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
		Grounding    *struct {
			Queries []string `json:"webSearchQueries"`
		} `json:"groundingMetadata"`
	}
	if json.Unmarshal(v["candidates"], &cands) == nil {
		cm.started = cm.started || len(cands) > 0
		for _, c := range cands {
			if c.Content != nil {
				for _, part := range c.Content.Parts {
					cm.streamed += int64(len(part.Text) + len(part.FunctionCall))
				}
			}
			if c.Grounding != nil && len(c.Grounding.Queries) > 0 {
				cm.u.tokens.Searches = 1
			}
			// A stream ends with a candidate's finish reason.
			cm.terminal = cm.terminal || c.FinishReason != ""
		}
	}
	var fb struct {
		BlockReason string `json:"blockReason"`
	}
	if json.Unmarshal(v["promptFeedback"], &fb) == nil && fb.BlockReason != "" {
		cm.terminal = true // a prompt refused before any candidate
	}
}

// meterReader passes a metered call's response to the client, feeding its meter, and counts the
// call once when the body ends (its declared length read, EOF, an error or Close), before the
// client has its last bytes: the call's spend is counted before the client can make another.
type meterReader struct {
	rc   io.ReadCloser
	cm   *callMeter
	left int64 // bytes of the declared length still to come; -1 when none was declared
	done func(usage, bool)
	once sync.Once
}

func (r *meterReader) Read(b []byte) (int, error) {
	n, err := r.rc.Read(b)
	if n > 0 {
		r.cm.Write(b[:n])
	}
	if r.left >= 0 {
		r.left -= int64(n)
	}
	if err == io.EOF || err == nil && r.left == 0 {
		r.cm.eof = true
		r.end()
	} else if err != nil {
		r.end()
	}
	return n, err
}

func (r *meterReader) Close() error {
	r.end()
	return r.rc.Close()
}

func (r *meterReader) end() {
	r.once.Do(func() { r.done(r.cm.result()) })
}

// requestModel is the model a metered call names: its {param} (a Gemini call's path) or its JSON
// body's "model", "" when it can't be read.
func requestModel(e *entry) string {
	if i, j := strings.Index(e.call.Path, "{"), strings.Index(e.call.Path, "}"); i >= 0 && j > i && e.call.Meter == MeterGemini {
		pre, post := e.call.Path[:i], e.call.Path[j+1:]
		if p := e.u.Path; strings.HasPrefix(p, pre) && strings.HasSuffix(p, post) && len(p) > len(pre)+len(post) {
			return p[len(pre) : len(p)-len(post)]
		}
	}
	f, ok := callBody(e)
	if !ok {
		return ""
	}
	var m string
	json.Unmarshal(f["model"], &m)
	return m
}
