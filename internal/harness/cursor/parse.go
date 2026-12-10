package cursor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
)

// ErrNoResult means the stream ended without Cursor's result line: the CLI failed (it writes the
// error to stderr and exits 1, with no result), was killed or interrupted, or refused its
// arguments.
var ErrNoResult = errors.New("cursor: the stream ended without a result")

// event is one line of `cursor-agent -p --output-format stream-json`: system (subtype init, with
// the chat's session_id and the model's display name; or task_notification and
// background_shell_timeout), user, thinking (delta, completed), assistant (one segment of the
// agent's text), tool_call (started, completed), usage (model_call: one model call's tokens),
// interaction_query, retry, connection, and the result that ends the turn.
type event struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	Model     string          `json:"model"`
	Message   *message        `json:"message"`
	CallID    string          `json:"call_id"`
	ToolCall  json.RawMessage `json:"tool_call"`
	Usage     *usage          `json:"usage"`
	IsError   bool            `json:"is_error"`
	Result    string          `json:"result"`
}

type message struct {
	Role    string `json:"role"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// usage is Cursor's token count: a model call's, or the turn's in the result. inputTokens is read
// as excluding the cache's reads and writes, as the Anthropic API counts them.
type usage struct {
	Input      int64 `json:"inputTokens"`
	Output     int64 `json:"outputTokens"`
	CacheRead  int64 `json:"cacheReadTokens"`
	CacheWrite int64 `json:"cacheWriteTokens"`
	Reasoning  int64 `json:"reasoningTokens"`
}

func (u usage) usage() rec.Usage {
	return rec.Usage{Input: u.Input + u.CacheRead + u.CacheWrite, Cached: u.CacheRead, CacheWrite: u.CacheWrite,
		Output: u.Output, Reasoning: u.Reasoning}
}

// call is a tool call that started.
type call struct {
	at  time.Duration
	raw json.RawMessage
}

type parser struct {
	nextCmd     *int
	touched     map[string]bool
	ev          Events
	callUsage   rec.Usage // the sum of the model calls' reports
	calledUsage bool
	callTokens  []price.Tokens // each model call's report: one request's tokens
	turnUsage   *rec.Usage     // the result's
	sessionID   string
	display     string
	segments    []string // the agent's text since its last tool call, in segments
	segAt       time.Duration
	reply       string // the last narration, "" once a tool call follows it
	result      string
	calls       map[string]*call
	order       []string // started calls, in order, until they complete
	done        bool
	errs        []string
}

func newParser(nextCmd *int, touched map[string]bool) *parser {
	if nextCmd == nil {
		nextCmd = new(int)
	}
	if touched == nil {
		touched = map[string]bool{}
	}
	return &parser{nextCmd: nextCmd, touched: touched, calls: map[string]*call{}}
}

func (p *parser) line(at time.Duration, raw []byte) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return
	}
	var e event
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	switch e.Type {
	case "system":
		if e.Subtype == "init" {
			if p.sessionID == "" {
				p.sessionID = e.SessionID
			}
			if e.Model != "" {
				p.display = e.Model
			}
		}
	case "assistant":
		if e.Message == nil {
			return
		}
		var text strings.Builder
		for _, c := range e.Message.Content {
			if c.Type == "text" {
				text.WriteString(c.Text)
			}
		}
		if text.Len() == 0 {
			return
		}
		if len(p.segments) == 0 {
			p.segAt = at
		}
		p.segments = append(p.segments, text.String())
	case "tool_call":
		switch e.Subtype {
		case "started":
			p.narrate()
			p.reply = ""
			if _, dup := p.calls[e.CallID]; !dup {
				p.calls[e.CallID] = &call{at: at, raw: e.ToolCall}
				p.order = append(p.order, e.CallID)
			}
		case "completed":
			p.narrate()
			c := p.calls[e.CallID]
			if c == nil {
				c = &call{at: at}
			}
			delete(p.calls, e.CallID)
			p.tool(c.at, e.ToolCall, true)
		}
	case "usage":
		if e.Usage != nil {
			u := e.Usage.usage()
			p.callUsage, p.callTokens = p.callUsage.Add(u), append(p.callTokens, requestTokens(u))
			p.calledUsage = true
		}
	case "result":
		p.narrate()
		p.done = true
		p.result = e.Result
		if e.Usage != nil {
			u := e.Usage.usage()
			p.turnUsage = &u
		}
		if e.IsError || (e.Subtype != "" && e.Subtype != "success") {
			why := strings.TrimSpace(e.Result)
			if why == "" {
				why = "Cursor's result reported an error (" + e.Subtype + ")"
			}
			p.errs = append(p.errs, why)
		}
	}
}

// narrate ends the text segment so far: one narration, the reply until more text comes.
func (p *parser) narrate() {
	if len(p.segments) == 0 {
		return
	}
	text := strings.Join(p.segments, "")
	p.segments = nil
	if strings.TrimSpace(text) == "" {
		return
	}
	p.reply = text
	p.ev.Narrations = append(p.ev.Narrations, rec.Narration{Event: rec.Event{At: p.segAt}, Text: text})
}

// toolCall is the stream's tool_call: one field naming the tool ("shellToolCall", "readToolCall",
// …, protobuf JSON with its defaults) beside the call's own fields (toolCallId, timings).
func toolKind(raw json.RawMessage) (string, json.RawMessage) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return "", nil
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.HasSuffix(k, "ToolCall") && len(fields[k]) > 0 && fields[k][0] == '{' {
			return k, fields[k]
		}
	}
	return "", nil
}

// result is a tool call's result: one field naming its outcome ("success", "failure", "error",
// "rejected", …) holding its fields.
type outcome struct {
	kind string
	body json.RawMessage
}

func resultOf(raw json.RawMessage) outcome {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return outcome{}
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(fields[k]) > 0 && fields[k][0] == '{' {
			return outcome{kind: k, body: fields[k]}
		}
	}
	return outcome{}
}

// skillPath is a skill's SKILL.md in a folder Cursor loads skills from: ~/.cursor/skills, and the
// ~/.claude/skills (where sax installs World.Skills), ~/.agents/skills, ~/.codex/skills and
// ~/.grok/skills it reads as well.
var skillPath = regexp.MustCompile(`^(?:~|/home/agent)/(?:\.cursor/skills|\.claude/skills|\.agents/skills|\.codex/skills|\.grok/skills)/(?:[^/]+/)*?([a-z0-9][a-z0-9-]*)/SKILL\.md$`)

// notEvents are Cursor's tools that aren't record events: listings and searches of the workspace,
// its todo list, plans, questions, mode switches, waits, MCP listings and lint reads.
var notEvents = map[string]bool{
	"grepToolCall": true, "globToolCall": true, "lsToolCall": true, "semSearchToolCall": true,
	"updateTodosToolCall": true, "readTodosToolCall": true, "readLintsToolCall": true, "createPlanToolCall": true,
	"askQuestionToolCall": true, "switchModeToolCall": true, "awaitToolCall": true, "listMcpResourcesToolCall": true,
	"readMcpResourceToolCall": true, "getMcpToolsToolCall": true, "writeShellStdinToolCall": true,
	"truncatedToolCall": true, "reflectToolCall": true,
}

// tool records one tool call (done false for one still running when the stream ended), started at
// at.
func (p *parser) tool(at time.Duration, raw json.RawMessage, done bool) {
	kind, body := toolKind(raw)
	if kind == "" {
		return
	}
	var tc struct {
		Args   json.RawMessage `json:"args"`
		Result json.RawMessage `json:"result"`
	}
	_ = json.Unmarshal(body, &tc)
	args := map[string]json.RawMessage{}
	_ = json.Unmarshal(tc.Args, &args)
	res := resultOf(tc.Result)
	out := map[string]json.RawMessage{}
	_ = json.Unmarshal(res.body, &out)
	ev := rec.Event{At: at}
	switch kind {
	case "shellToolCall":
		*p.nextCmd++
		p.ev.Commands = append(p.ev.Commands, shellCommand(ev, *p.nextCmd, jsonStr(args, "command"), res, out))
	case "readToolCall":
		path := jsonStr(args, "path")
		p.ev.Reads = append(p.ev.Reads, rec.Read{Event: ev, Path: path})
		if m := skillPath.FindStringSubmatch(path); m != nil && res.kind == "success" {
			p.ev.Skills = append(p.ev.Skills, rec.Skill{Event: ev, Name: m[1]})
		}
		if res.kind == "success" { // a file read is one that exists: a later write modifies it
			p.touched[common.RelPath(path)] = true
		}
	case "editToolCall":
		if res.kind != "success" {
			return
		}
		path := firstNonEmpty(jsonStr(out, "path"), jsonStr(args, "path"))
		op := "modify"
		if _, had := out["beforeFullFileContent"]; !had && !p.touched[common.RelPath(path)] {
			op = "create"
		}
		p.touched[common.RelPath(path)] = true
		p.ev.Edits = append(p.ev.Edits, rec.Edit{Event: ev, Path: common.RelPath(path), Op: op})
	case "deleteToolCall":
		if res.kind != "success" {
			return
		}
		path := firstNonEmpty(jsonStr(out, "path"), jsonStr(args, "path"))
		delete(p.touched, common.RelPath(path)) // written again, it's created
		p.ev.Edits = append(p.ev.Edits, rec.Edit{Event: ev, Path: common.RelPath(path), Op: "delete"})
	case "webSearchToolCall":
		p.ev.Searches = append(p.ev.Searches, webSearch(ev, jsonStr(args, "searchTerm"), res))
	case "xSearchToolCall":
		s := rec.Search{Event: ev, Query: jsonStr(args, "query"), Text: capText(jsonStr(out, "answer"))}
		p.ev.Searches = append(p.ev.Searches, s)
	case "webFetchToolCall", "fetchToolCall":
		f := rec.Fetch{Event: ev, URL: jsonStr(args, "url")}
		switch res.kind {
		case "success":
			f.Status = 200
			var r struct {
				StatusCode int `json:"statusCode"`
			}
			if json.Unmarshal(res.body, &r) == nil && r.StatusCode != 0 {
				f.Status = r.StatusCode
			}
		case "":
		default: // error, rejected, failure, timeout, …
			f.Note = "Cursor's fetch failed: " + firstNonEmpty(jsonStr(out, "error"), jsonStr(out, "reason"), res.kind)
		}
		p.ev.Fetches = append(p.ev.Fetches, f)
	case "mcpToolCall":
		p.ev.ToolCalls = append(p.ev.ToolCalls, mcpCall(ev, args, res, out, done))
	case "taskToolCall":
		// A subagent's own tool calls are in its result's conversation steps, recorded at the
		// task's start.
		var r struct {
			Steps []struct {
				ToolCall json.RawMessage `json:"toolCall"`
			} `json:"conversationSteps"`
		}
		_ = json.Unmarshal(res.body, &r)
		for _, st := range r.Steps {
			if len(st.ToolCall) > 0 {
				p.tool(at, st.ToolCall, true)
			}
		}
	default:
		if notEvents[kind] {
			return
		}
		p.ev.ToolCalls = append(p.ev.ToolCalls, rec.ToolCall{Event: ev, Tool: strings.TrimSuffix(kind, "ToolCall"),
			Args: compact(tc.Args), IsError: res.kind != "" && res.kind != "success"})
	}
}

// jsonStr is m[k] as a string ("" when it isn't one).
func jsonStr(m map[string]json.RawMessage, k string) string {
	var s string
	_ = json.Unmarshal(m[k], &s)
	return s
}

// shellCommand is a shellToolCall as a command: its output and exit code from its outcome (res,
// whose fields are out).
func shellCommand(ev rec.Event, id int, line string, res outcome, out map[string]json.RawMessage) rec.Command {
	cmd := rec.Command{Event: ev, ID: id, TopLevel: true, Line: line, Argv: common.SplitArgs(line)}
	switch res.kind {
	case "success", "failure":
		var r struct {
			ExitCode    int     `json:"exitCode"`
			Stdout      string  `json:"stdout"`
			Stderr      string  `json:"stderr"`
			Interleaved *string `json:"interleavedOutput"`
		}
		_ = json.Unmarshal(res.body, &r)
		cmd.ExitCode = r.ExitCode
		if r.Interleaved != nil {
			cmd.Output = *r.Interleaved
		} else {
			cmd.Output = r.Stdout + r.Stderr
		}
		if res.kind == "failure" && cmd.ExitCode == 0 {
			cmd.ExitCode = 1
		}
	case "timeout":
		cmd.ExitCode = 124
	case "":
		// No outcome (still running, or one sax doesn't know): not a success.
		cmd.ExitCode = 1
	default: // rejected, spawnError, permissionDenied
		cmd.ExitCode = 1
		cmd.Output = firstNonEmpty(jsonStr(out, "error"), jsonStr(out, "reason"))
	}
	return cmd
}

// webSearch is a webSearchToolCall as a search. Cursor's references are a listing with no URL
// ("Links:", a numbered list of markdown links, then "Synthesis:", its summary) and the pages it
// read in full, each with its URL. The listing's links are hits and results, in order, and its
// summary the search's Text; each page read is a hit, its URL a result unless listed already.
func webSearch(ev rec.Event, query string, res outcome) rec.Search {
	s := rec.Search{Event: ev, Query: query}
	var r struct {
		References []struct {
			Title string `json:"title"`
			URL   string `json:"url"`
			Chunk string `json:"chunk"`
		} `json:"references"`
	}
	_ = json.Unmarshal(res.body, &r)
	seen := map[string]bool{}
	add := func(u string) {
		if u != "" && !seen[u] {
			seen[u] = true
			s.Results = append(s.Results, u)
		}
	}
	var synth []string
	for _, ref := range r.References {
		if ref.URL == "" && strings.HasPrefix(ref.Chunk, "Links:") {
			hits, text := searchListing(ref.Chunk)
			for _, h := range hits {
				s.Hits = append(s.Hits, h)
				add(h.URL)
			}
			if text != "" {
				synth = append(synth, text)
			}
			continue
		}
		s.Hits = append(s.Hits, rec.SearchHit{URL: ref.URL, Title: ref.Title, Excerpt: capText(ref.Chunk)})
		add(ref.URL)
	}
	s.Text = capText(strings.Join(synth, "\n\n"))
	s.Domains = rec.URLDomains(s.Results)
	return s
}

// listedLinkRE is one line of a search listing's links: "3. [Title](https://…)".
var listedLinkRE = regexp.MustCompile(`^\d+\.\s+\[(.*)\]\((https?://[^\s)]+)\)\s*$`)

// searchListing reads Cursor's search listing: its numbered links, and the text after
// "Synthesis:".
func searchListing(chunk string) ([]rec.SearchHit, string) {
	links, synthesis, _ := strings.Cut(chunk, "\nSynthesis:")
	var hits []rec.SearchHit
	for _, l := range strings.Split(links, "\n") {
		if m := listedLinkRE.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			hits = append(hits, rec.SearchHit{URL: m[2], Title: m[1]})
		}
	}
	return hits, strings.TrimSpace(synthesis)
}

// mcpCall is an mcpToolCall as a tool call (done false for one still running when the stream
// ended): its result's structured content, else its text, and whether it failed.
func mcpCall(ev rec.Event, args map[string]json.RawMessage, res outcome, out map[string]json.RawMessage, done bool) rec.ToolCall {
	server := firstNonEmpty(jsonStr(args, "providerIdentifier"), jsonStr(args, "serverIdentifier"))
	toolName := firstNonEmpty(jsonStr(args, "toolName"), jsonStr(args, "name"))
	call := rec.ToolCall{Event: ev, Server: server, Tool: toolName, Args: compact(args["args"])}
	switch res.kind {
	case "success":
		var r struct {
			Content []struct {
				Text *struct {
					Text string `json:"text"`
				} `json:"text"`
			} `json:"content"`
			IsError           bool            `json:"isError"`
			StructuredContent json.RawMessage `json:"structuredContent"`
		}
		_ = json.Unmarshal(res.body, &r)
		call.IsError = r.IsError
		if sc := compact(r.StructuredContent); len(sc) > 0 && string(sc) != "null" && string(sc) != "{}" {
			call.Result = sc
		} else {
			var text []string
			for _, c := range r.Content {
				if c.Text != nil {
					text = append(text, c.Text.Text)
				}
			}
			call.Result = encode(map[string]string{"text": strings.Join(text, "")})
		}
	case "":
		// Still running when the stream ended: it never answered, which isn't a success.
		if !done {
			call.IsError = true
			call.Result = encode(map[string]string{"text": "the call hadn't finished when the stream ended"})
		}
	default: // error, rejected, permissionDenied, toolNotFound, serverNotFound
		call.IsError = true
		call.Result = encode(map[string]string{"text": firstNonEmpty(jsonStr(out, "error"), jsonStr(out, "reason"), res.kind)})
	}
	return call
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func compact(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return nil
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return nil
	}
	return b.Bytes()
}

func capText(s string) string {
	if len(s) <= rec.TextCap {
		return s
	}
	cut := rec.TextCap
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

func (p *parser) finish() (turn, error) {
	p.narrate()
	// Calls still running when the stream ended are recorded as they were.
	for _, id := range p.order {
		if c := p.calls[id]; c != nil {
			p.tool(c.at, c.raw, false)
		}
	}
	p.calls = map[string]*call{}
	common.SortByAt(p.ev.Commands, func(c rec.Command) time.Duration { return c.At })
	common.SortByAt(p.ev.Edits, func(e rec.Edit) time.Duration { return e.At })
	common.SortByAt(p.ev.Skills, func(s rec.Skill) time.Duration { return s.At })
	common.SortByAt(p.ev.Reads, func(r rec.Read) time.Duration { return r.At })
	common.SortByAt(p.ev.ToolCalls, func(t rec.ToolCall) time.Duration { return t.At })
	common.SortByAt(p.ev.Fetches, func(f rec.Fetch) time.Duration { return f.At })
	common.SortByAt(p.ev.Searches, func(s rec.Search) time.Duration { return s.At })
	res := turn{TurnResult: harness.TurnResult{Events: p.ev}, sessionID: p.sessionID, displayName: p.display, settled: p.done}
	// The reply is the text after the last tool call; a turn that ended in a tool call, or was
	// cut off, has its last text. The result's text is every text delta of the turn run together
	// (earlier narrations included, with no break between them), so it stands in only when the
	// stream carried no text of its own.
	res.Reply = p.reply
	if n := len(p.ev.Narrations); strings.TrimSpace(res.Reply) == "" {
		if n > 0 {
			res.Reply = p.ev.Narrations[n-1].Text
		} else if p.done {
			res.Reply = p.result
		}
	}
	// The result's usage is the turn's; the model calls' sum stands in without it, and wins when
	// it's larger, so a partial total never underprices the turn.
	switch {
	case p.turnUsage != nil && (!p.calledUsage || total(*p.turnUsage) >= total(p.callUsage)):
		res.usage, res.hasUsage = *p.turnUsage, true
	case p.calledUsage:
		res.usage, res.hasUsage = p.callUsage, true
	}
	if p.calledUsage && res.usage == p.callUsage {
		res.requests = p.callTokens // the calls' reports are the turn's: price it by request
	}
	switch {
	case len(p.errs) > 0:
		return res, &common.TurnError{Harness: "cursor", Detail: strings.Join(p.errs, "; ")}
	case !p.done:
		return res, fmt.Errorf("%w: Cursor wrote no result", ErrNoResult)
	case strings.TrimSpace(res.Reply) == "" && p.empty():
		return res, fmt.Errorf("%w: it finished with no reply and no action", ErrNoResult)
	}
	return res, nil
}

func total(u rec.Usage) int64 { return u.Input + u.Output }

func (p *parser) empty() bool {
	e := p.ev
	return len(e.Commands)+len(e.Edits)+len(e.Skills)+len(e.Reads)+len(e.ToolCalls)+len(e.Fetches)+len(e.Searches) == 0
}

// Parse parses a saved transcript of one turn (the stream-json lines), with no notes. Every
// event's At is zero: arrival times exist only while the turn runs (Session.Turn). CostUSD is 0.
func Parse(transcript []byte) (harness.TurnResult, error) {
	t, err := parse(transcript)
	out := t.TurnResult
	out.Usage = t.tokens()
	return out, err
}

func parse(transcript []byte) (turn, error) {
	p := newParser(nil, nil)
	for _, l := range bytes.Split(transcript, []byte("\n")) {
		p.line(0, l)
	}
	return p.finish()
}
