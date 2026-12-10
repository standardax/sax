package pi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
)

// ErrNoResult means the stream ended without Pi settling the turn (agent_settled): killed,
// interrupted, truncated, or Pi refused its arguments.
var ErrNoResult = errors.New("pi: the stream ended without the turn finishing")

// event is one line of `pi --mode json`: the session header ({"type": "session", "id"}), then
// session events (docs/json.md in Pi's package): agent_start, turn_start, message_start,
// message_update, message_end, tool_execution_start/update/end, turn_end, agent_end,
// agent_settled, auto_retry_start/end, compaction_start/end and others.
type event struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Message    *message        `json:"message"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	Result     json.RawMessage `json:"result"`
	IsError    bool            `json:"isError"`
	Aborted    bool            `json:"aborted"`
	Success    *bool           `json:"success"`
	FinalError string          `json:"finalError"`
}

type message struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	Provider     string          `json:"provider"`
	Model        string          `json:"model"`
	Usage        *msgUsage       `json:"usage"`
	StopReason   string          `json:"stopReason"` // "stop", "toolUse", "length", "error", "aborted"
	ErrorMessage string          `json:"errorMessage"`
}

// msgUsage is one assistant message's tokens as Pi reports them: Input excludes the cache's reads
// and writes; Output includes Reasoning.
type msgUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
	Reasoning  int64 `json:"reasoning"`
}

func (u msgUsage) usage() rec.Usage {
	return rec.Usage{Input: u.Input + u.CacheRead + u.CacheWrite, Cached: u.CacheRead, CacheWrite: u.CacheWrite,
		Output: u.Output, Reasoning: u.Reasoning}
}

// toolResult is a tool_execution_end's result: the content the model saw, a structured value
// (bash's {output, exit_code}; an MCP tool's whole CallToolResult) and details (an MCP tool's
// server and tool).
type toolResult struct {
	Content           json.RawMessage `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	Details           struct {
		Server string `json:"server"`
		Tool   string `json:"tool"`
	} `json:"details"`
}

// call is a tool call that started.
type call struct {
	at   time.Duration
	name string
	args json.RawMessage
}

type parser struct {
	nextCmd   *int
	touched   map[string]bool
	ev        Events
	usage     rec.Usage
	requests  []price.Tokens // each assistant message's tokens: one model request's, for a long-prompt price tier
	sessionID string
	model     string
	reply     string
	msgStart  time.Duration
	calls     map[string]*call
	order     []string // started calls, in order, until they end
	settled   bool
	errs      []string
	lastStop  string
	lastErr   string // the last response's error, "" once a later one succeeds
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
	case "session":
		p.sessionID = e.ID
	case "message_start":
		if e.Message != nil && e.Message.Role == "assistant" {
			p.msgStart = at
		}
	case "message_end":
		if e.Message != nil && e.Message.Role == "assistant" {
			p.assistant(e.Message)
		}
	case "tool_execution_start":
		if _, dup := p.calls[e.ToolCallID]; !dup {
			p.calls[e.ToolCallID] = &call{at: at, name: e.ToolName, args: e.Args}
			p.order = append(p.order, e.ToolCallID)
		}
	case "tool_execution_end":
		c := p.calls[e.ToolCallID]
		if c == nil {
			c = &call{at: at, name: e.ToolName, args: e.Args}
		}
		delete(p.calls, e.ToolCallID)
		p.tool(c, e.Result, e.IsError, true)
	case "auto_retry_end":
		if e.Success != nil && !*e.Success {
			p.errs = append(p.errs, "retries gave up: "+e.FinalError)
		}
	case "agent_settled":
		p.settled = true
		if e.Aborted {
			p.errs = append(p.errs, "the run was aborted")
		}
	}
}

// assistant records one model response: its tokens, its text (a narration, and the reply so far)
// and how it stopped.
func (p *parser) assistant(m *message) {
	if m.Usage != nil {
		u := m.Usage.usage()
		p.usage, p.requests = p.usage.Add(u), append(p.requests, requestTokens(u))
	}
	if m.Model != "" {
		p.model = m.Model
		if m.Provider != "" {
			p.model = m.Provider + "/" + m.Model
		}
	}
	p.lastStop = m.StopReason
	if m.StopReason == "error" || m.StopReason == "aborted" {
		why := m.ErrorMessage
		if why == "" {
			why = "the model's response stopped: " + m.StopReason
		}
		p.lastErr = why
	} else {
		p.lastErr = ""
	}
	var parts []string
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(m.Content, &blocks)
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	if len(parts) == 0 {
		return
	}
	text := strings.Join(parts, "\n\n")
	p.reply = text
	p.ev.Narrations = append(p.ev.Narrations, rec.Narration{Event: rec.Event{At: p.msgStart}, Text: text})
}

// skillPath is a skill's SKILL.md in a folder Pi loads skills from: ~/.pi/agent/skills,
// ~/.agents/skills, or the ~/.claude/skills sax installs World.Skills in (Pi's settings name it).
var skillPath = regexp.MustCompile(`^(?:~|/home/agent)/(?:\.claude/skills|\.pi/agent/skills|\.agents/skills)/(?:[^/]+/)*?([a-z0-9][a-z0-9-]*)/SKILL\.md$`)

// tool records one tool call. done is false for a call still running when the stream ended.
func (p *parser) tool(c *call, result json.RawMessage, isError, done bool) {
	in := map[string]json.RawMessage{}
	_ = json.Unmarshal(c.args, &in)
	str := func(k string) string {
		var s string
		_ = json.Unmarshal(in[k], &s)
		return s
	}
	var res toolResult
	_ = json.Unmarshal(result, &res)
	text := contentText(res.Content)
	ev := rec.Event{At: c.at}
	switch c.name {
	case "bash":
		*p.nextCmd++
		line := str("command")
		cmd := rec.Command{Event: ev, ID: *p.nextCmd, TopLevel: true, Line: line, Argv: common.SplitArgs(line)}
		var sc struct {
			Output   *string `json:"output"`
			ExitCode *int    `json:"exit_code"`
		}
		_ = json.Unmarshal(res.StructuredContent, &sc)
		code, out := exitTrailer(text)
		switch {
		case sc.Output != nil:
			cmd.Output = *sc.Output
		default:
			cmd.Output = out
		}
		switch {
		case sc.ExitCode != nil:
			cmd.ExitCode = *sc.ExitCode
		case code >= 0:
			cmd.ExitCode = code
		case isError || !done:
			cmd.ExitCode = 1
		}
		p.ev.Commands = append(p.ev.Commands, cmd)
	case "read":
		path := str("path")
		p.ev.Reads = append(p.ev.Reads, rec.Read{Event: ev, Path: path})
		if m := skillPath.FindStringSubmatch(path); m != nil && !isError {
			p.ev.Skills = append(p.ev.Skills, rec.Skill{Event: ev, Name: m[1]})
		}
		if !isError { // a failed read (no such file) doesn't make a later write a modify
			p.touched[common.RelPath(path)] = true
		}
	case "write":
		if isError && done {
			return
		}
		rel := common.RelPath(str("path")) // one file however its path is spelled (/work/a, a)
		op := "create"
		if p.touched[rel] {
			op = "modify"
		}
		p.touched[rel] = true
		p.ev.Edits = append(p.ev.Edits, rec.Edit{Event: ev, Path: rel, Op: op})
	case "edit":
		if isError && done {
			return
		}
		rel := common.RelPath(str("path"))
		p.touched[rel] = true
		p.ev.Edits = append(p.ev.Edits, rec.Edit{Event: ev, Path: rel, Op: "modify"})
	case "grep", "find", "ls", "codemode", "tool_search", "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource":
		// Listings and searches of the workspace; a codemode script's own calls are events of their own.
	default:
		server, tool := res.Details.Server, res.Details.Tool
		if server == "" {
			if rest, ok := strings.CutPrefix(c.name, "mcp__"); ok {
				server, tool, _ = strings.Cut(rest, "__")
			} else {
				tool = c.name
			}
		}
		tc := rec.ToolCall{Event: ev, Server: server, Tool: tool, Args: c.args, IsError: isError}
		var ctr struct {
			StructuredContent json.RawMessage `json:"structuredContent"`
		}
		if json.Unmarshal(res.StructuredContent, &ctr) == nil && len(ctr.StructuredContent) > 0 && string(ctr.StructuredContent) != "null" {
			tc.Result = ctr.StructuredContent
		} else if done {
			tc.Result = encode(map[string]string{"text": text})
		}
		p.ev.ToolCalls = append(p.ev.ToolCalls, tc)
	}
}

// contentText is a tool result's text blocks, joined.
func contentText(raw json.RawMessage) string {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &blocks)
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "")
}

var exitRE = regexp.MustCompile(`\n*Command exited with code (\d+)\s*$`)

// exitTrailer splits the "Command exited with code N" line Pi adds to a failed command's text
// from its output: the code (-1 without one) and the output.
func exitTrailer(text string) (int, string) {
	if text == "(no output)" {
		return -1, ""
	}
	m := exitRE.FindStringSubmatchIndex(text)
	if m == nil {
		return -1, text
	}
	code, err := strconv.Atoi(text[m[2]:m[3]])
	if err != nil {
		code = -1 // more digits than an int holds: not an exit code
	}
	if m[0] == 0 {
		return code, ""
	}
	return code, text[:m[0]] + "\n"
}

func (p *parser) finish() (turn, error) {
	// Calls still running when the stream ended are recorded as they were.
	for _, id := range p.order {
		if c := p.calls[id]; c != nil {
			p.tool(c, nil, false, false)
		}
	}
	p.calls = map[string]*call{}
	common.SortByAt(p.ev.Commands, func(c rec.Command) time.Duration { return c.At })
	common.SortByAt(p.ev.Edits, func(e rec.Edit) time.Duration { return e.At })
	common.SortByAt(p.ev.Skills, func(s rec.Skill) time.Duration { return s.At })
	common.SortByAt(p.ev.Reads, func(r rec.Read) time.Duration { return r.At })
	common.SortByAt(p.ev.ToolCalls, func(t rec.ToolCall) time.Duration { return t.At })
	res := turn{TurnResult: harness.TurnResult{Reply: p.reply, Model: p.model, Events: p.ev}, sessionID: p.sessionID,
		usage: p.usage, requests: p.requests, settled: p.settled && p.lastErr == "" && len(p.errs) == 0}
	errs := p.errs
	if p.lastErr != "" {
		errs = append([]string{p.lastErr}, errs...)
	}
	switch {
	case len(errs) > 0:
		return res, &common.TurnError{Harness: "pi", Detail: strings.Join(errs, "; ")}
	case !p.settled:
		last := "Pi never settled the turn"
		if p.lastStop != "" {
			last += " (its last response stopped for " + p.lastStop + ")"
		}
		return res, fmt.Errorf("%w: %s", ErrNoResult, last)
	case strings.TrimSpace(p.reply) == "" && p.empty():
		return res, fmt.Errorf("%w: it finished with no reply and no action", ErrNoResult)
	}
	return res, nil
}

func (p *parser) empty() bool {
	e := p.ev
	return len(e.Commands)+len(e.Edits)+len(e.Skills)+len(e.Reads)+len(e.ToolCalls) == 0
}

// Parse parses a saved transcript of one turn (the JSON event stream), with no notes. Every
// event's At is zero: arrival times exist only while the turn runs (Session.Turn). CostUSD is 0.
func Parse(transcript []byte) (harness.TurnResult, error) {
	t, err := parse(transcript)
	out := t.TurnResult
	out.Usage = harness.Reported(t.usage)
	return out, err
}

func parse(transcript []byte) (turn, error) {
	p := newParser(nil, nil)
	for _, l := range bytes.Split(transcript, []byte("\n")) {
		p.line(0, l)
	}
	return p.finish()
}
