package opencode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
)

// ErrNoResult means the stream ended without the turn finishing: no final step (killed,
// interrupted, truncated, or OpenCode refused its arguments).
var ErrNoResult = errors.New("opencode: the stream ended without the turn finishing")

// event is one line of `opencode run --format json`: {"type", "timestamp", "sessionID", "part"}
// or {"type": "error", "error"}. The types are step_start, tool_use (a tool part once it's
// completed or failed), text (a text part once it's done), reasoning (with --thinking only),
// step_finish and error.
type event struct {
	Type      string          `json:"type"`
	SessionID string          `json:"sessionID"`
	Part      part            `json:"part"`
	Error     json.RawMessage `json:"error"`
}

// part is a message part, as in the stream and in `opencode export`.
type part struct {
	Type   string     `json:"type"` // "tool", "text", "step-finish", "step-start", "reasoning"
	Tool   string     `json:"tool"`
	CallID string     `json:"callID"`
	State  toolState  `json:"state"`
	Text   string     `json:"text"`
	Time   partTime   `json:"time"`
	Reason string     `json:"reason"` // a step-finish's: "tool-calls", "stop", "length"…
	Tokens *stepUsage `json:"tokens"`
}

type toolState struct {
	Status   string          `json:"status"` // "completed", "error", "running", "pending"
	Input    json.RawMessage `json:"input"`
	Output   string          `json:"output"`
	Error    string          `json:"error"`
	Metadata json.RawMessage `json:"metadata"`
	Time     partTime        `json:"time"`
}

// partTime is milliseconds since the epoch, by the sandbox's clock: only differences are used.
type partTime struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

func (t partTime) dur() time.Duration {
	if t.Start <= 0 || t.End < t.Start {
		return 0
	}
	return time.Duration(t.End-t.Start) * time.Millisecond
}

// stepUsage is one step's tokens as OpenCode reports them: Input excludes the cache's reads and
// writes, and Output excludes Reasoning (OpenCode prices reasoning on top of output).
type stepUsage struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

// usage is s in rec.Usage's accounting: Input including the cache's reads and writes, Output
// including reasoning.
func (s stepUsage) usage() rec.Usage {
	return rec.Usage{Input: s.Input + s.Cache.Read + s.Cache.Write, Cached: s.Cache.Read, CacheWrite: s.Cache.Write,
		Output: s.Output + s.Reasoning, Reasoning: s.Reasoning}
}

// task is a task call (a subagent), whose session is read after the turn.
type task struct {
	session string
	at      time.Duration // when the call started
	start   int64         // its start by the sandbox's clock, ms
}

type parser struct {
	nextCmd  *int
	servers  []string
	ev       Events
	usage    rec.Usage
	requests []price.Tokens // each step's tokens: one model request's, for a long-prompt price tier
	// searchMillis is the turn's searches at the search provider's prices (searchMillis), in thousandths of a dollar.
	searchMillis int64
	sessionID    string
	reply        string
	finished     bool // a step finished with a reason other than tool calls
	// tokenless says a step of the turn didn't report its tokens (a subagent's export with one
	// isn't read: subagent).
	tokenless  bool
	errs       []string
	tasks      []task
	lastReason string
	written    map[string]bool
}

// newParser parses one turn. nextCmd and written are the session's (nil for a fresh one): its
// command IDs, and the paths it has written, so a later write over one is a modify.
func newParser(nextCmd *int, written map[string]bool, servers []string) *parser {
	if nextCmd == nil {
		nextCmd = new(int)
	}
	if written == nil {
		written = map[string]bool{}
	}
	return &parser{nextCmd: nextCmd, servers: servers, written: written}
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
	if p.sessionID == "" {
		p.sessionID = e.SessionID
	}
	switch e.Type {
	case "error":
		p.errs = append(p.errs, errorText(e.Error))
	case "tool_use", "text", "step_finish":
		p.part(at, e.Part, true)
	}
}

// errorText is an error event's message: {"name", "data": {"message"}}.
func errorText(raw json.RawMessage) string {
	var e struct {
		Name string `json:"name"`
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return strings.TrimSpace(string(raw))
	}
	switch {
	case e.Data.Message != "" && e.Name != "":
		return e.Name + ": " + e.Data.Message
	case e.Data.Message != "":
		return e.Data.Message
	}
	return e.Name
}

// part records one finished part. at is when it ended (a stream line arrives as its part ends),
// so an action starts its duration earlier. main is false for a subagent's parts: their text
// isn't the turn's reply or a narration, and their steps don't end the turn.
func (p *parser) part(at time.Duration, pt part, main bool) {
	switch pt.Type {
	case "step-finish":
		if pt.Tokens != nil {
			u := pt.Tokens.usage()
			p.usage, p.requests = p.usage.Add(u), append(p.requests, requestTokens(u))
		} else {
			p.tokenless = true
		}
		if main {
			p.lastReason = pt.Reason
			// The turn's last step decides: one that finished it, until a later step calls tools
			// again.
			p.finished = finishing(pt.Reason)
		}
	case "text":
		if !main {
			return
		}
		t := strings.TrimSpace(pt.Text)
		if t == "" {
			return
		}
		p.reply = pt.Text
		p.ev.Narrations = append(p.ev.Narrations, rec.Narration{Event: rec.Event{At: start(at, pt.Time.dur())}, Text: pt.Text})
	case "tool":
		p.tool(start(at, pt.State.Time.dur()), pt)
	}
}

// finishing says a step that ended for reason ended its turn: not for tool calls, not cut.
func finishing(reason string) bool { return reason != "tool-calls" && reason != "" }

func start(end, dur time.Duration) time.Duration {
	if dur > end {
		return 0
	}
	return end - dur
}

// builtins are OpenCode's tools that aren't record events: listings, searches of the workspace,
// todo lists, questions, plan mode, and the batch and lsp tools.
var builtins = map[string]bool{
	"glob": true, "grep": true, "list": true, "ls": true, "todowrite": true, "todoread": true, "question": true,
	"plan_enter": true, "plan_exit": true, "batch": true, "lsp": true,
}

func (p *parser) tool(at time.Duration, pt part) {
	st := pt.State
	done := st.Status == "completed"
	failed := st.Status == "error"
	in := map[string]json.RawMessage{}
	_ = json.Unmarshal(st.Input, &in)
	str := func(k string) string {
		var s string
		_ = json.Unmarshal(in[k], &s)
		return s
	}
	output := st.Output
	if output == "(no output)" { // what OpenCode shows the model for a command that printed nothing
		output = ""
	}
	if failed && output == "" {
		output = st.Error
	}
	ev := rec.Event{At: at}
	switch pt.Tool {
	case "bash":
		*p.nextCmd++
		line := str("command")
		c := rec.Command{Event: ev, ID: *p.nextCmd, TopLevel: true, Line: line, Argv: common.SplitArgs(line), Output: output}
		var md struct {
			Exit *int `json:"exit"`
		}
		_ = json.Unmarshal(st.Metadata, &md)
		switch {
		case md.Exit != nil:
			c.ExitCode = *md.Exit
		case failed || !done:
			c.ExitCode = 1
		}
		p.ev.Commands = append(p.ev.Commands, c)
	case "write":
		if failed {
			return
		}
		path := str("filePath")
		op := "modify"
		var md struct {
			Exists *bool `json:"exists"`
		}
		_ = json.Unmarshal(st.Metadata, &md)
		if (md.Exists != nil && !*md.Exists) || (md.Exists == nil && !p.written[common.RelPath(path)]) {
			op = "create"
		}
		p.edit(ev, path, op)
	case "edit", "multiedit":
		if !failed {
			p.edit(ev, str("filePath"), "modify")
		}
	case "apply_patch", "patch":
		if failed {
			return
		}
		for _, f := range patchFiles(st.Metadata, str("patchText")) {
			p.edit(ev, f.path, f.op)
		}
	case "read":
		p.ev.Reads = append(p.ev.Reads, rec.Read{Event: ev, Path: str("filePath")})
	case "webfetch":
		f := rec.Fetch{Event: ev, URL: str("url")}
		if done {
			f.Status = 200
		}
		p.ev.Fetches = append(p.ev.Fetches, f)
	case "websearch", "codesearch":
		q := str("query")
		s := rec.Search{Event: ev, Query: q, Text: rec.CapText(output)}
		s.Results = common.URLsIn(output)
		s.Domains = rec.URLDomains(s.Results) // hosts: no port, no user
		p.ev.Searches = append(p.ev.Searches, s)
		p.searchMillis += searchMillis(pt.Tool, str("type"), in["numResults"])
	case "skill":
		p.ev.Skills = append(p.ev.Skills, rec.Skill{Event: ev, Name: str("name")})
	case "invalid":
		p.ev.Rejected = append(p.ev.Rejected, rec.RejectedCall{Event: ev, Tool: str("tool"), Error: str("error"), Args: st.Input})
	case "task":
		var md struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(st.Metadata, &md)
		p.tasks = append(p.tasks, task{session: md.SessionID, at: at, start: st.Time.Start})
	default:
		if builtins[pt.Tool] {
			return
		}
		server, name := p.splitTool(pt.Tool)
		tc := rec.ToolCall{Event: ev, Server: server, Tool: name, Args: st.Input, IsError: failed}
		tc.Result = encode(map[string]string{"text": output})
		p.ev.ToolCalls = append(p.ev.ToolCalls, tc)
	}
}

// splitTool splits an MCP tool's name, <server>_<tool> with the server's name made of letters,
// digits, _ and - (others become _), by the configured servers (the longest that fits). A name no
// server starts is a tool of OpenCode's own or a plugin's: server "".
func (p *parser) splitTool(name string) (server, tool string) {
	best := ""
	for _, s := range p.servers {
		k := sanitize(s)
		if strings.HasPrefix(name, k+"_") && len(k) > len(best) {
			best, server = k, s
		}
	}
	if server == "" {
		return "", name
	}
	return server, strings.TrimPrefix(name, best+"_")
}

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

func sanitize(s string) string { return unsafeName.ReplaceAllString(s, "_") }

func (p *parser) edit(ev rec.Event, path, op string) {
	if path == "" {
		return
	}
	p.written[common.RelPath(path)] = op != "delete" // keyed as Path is: ./a and a are one file
	p.ev.Edits = append(p.ev.Edits, rec.Edit{Event: ev, Path: common.RelPath(path), Op: op})
}

type patchFile struct{ path, op string }

// patchFiles are the files an apply_patch call changed: its metadata's files (type add, update,
// delete or move, a move's new path as movePath), else the patch's own headers.
func patchFiles(meta json.RawMessage, patch string) []patchFile {
	var md struct {
		Files []struct {
			FilePath string `json:"filePath"`
			Type     string `json:"type"`
			MovePath string `json:"movePath"`
		} `json:"files"`
	}
	var out []patchFile
	if json.Unmarshal(meta, &md) == nil && len(md.Files) > 0 {
		for _, f := range md.Files {
			switch f.Type {
			case "add":
				out = append(out, patchFile{f.FilePath, "create"})
			case "delete":
				out = append(out, patchFile{f.FilePath, "delete"})
			case "move":
				out = append(out, patchFile{f.FilePath, "delete"})
				if f.MovePath != "" {
					out = append(out, patchFile{f.MovePath, "create"})
				}
			default:
				out = append(out, patchFile{f.FilePath, "modify"})
			}
		}
		return out
	}
	for _, l := range strings.Split(patch, "\n") {
		l = strings.TrimSpace(l)
		for prefix, op := range map[string]string{"*** Add File: ": "create", "*** Update File: ": "modify",
			"*** Delete File: ": "delete", "*** Move to: ": "create"} {
			if p, ok := strings.CutPrefix(l, prefix); ok {
				out = append(out, patchFile{strings.TrimSpace(p), op})
			}
		}
	}
	return out
}

// subagent adds a task's session, `opencode export`'s JSON ({"info", "messages": [{"info",
// "parts"}]}): its tool parts' events (at the task's start plus each part's offset from it) and
// its steps' tokens, never its text. Its own task calls are read in turn. An export whose steps
// don't all report their tokens, or whose last step didn't finish it (none, or cut), is an error,
// and nothing of it is added: its spend isn't all known.
func (p *parser) subagent(t task, export []byte) error {
	if i := bytes.IndexByte(export, '{'); i > 0 {
		export = export[i:]
	}
	var s struct {
		Messages []struct {
			Parts []part `json:"parts"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(export, &s); err != nil {
		return err
	}
	last := ""
	for _, m := range s.Messages {
		for _, pt := range m.Parts {
			if pt.Type == "step-finish" {
				if pt.Tokens == nil {
					return errors.New("opencode: a subagent's step didn't report its tokens")
				}
				last = pt.Reason
			}
		}
	}
	if !finishing(last) {
		return errors.New("opencode: no step finished the subagent's session")
	}
	for _, m := range s.Messages {
		for _, pt := range m.Parts {
			off := time.Duration(0)
			if st := pt.State.Time.Start; pt.Type == "tool" && st > 0 && t.start > 0 && st >= t.start {
				off = time.Duration(st-t.start) * time.Millisecond
			}
			at := t.at + off
			if pt.Type == "tool" {
				at += pt.State.Time.dur() // part() takes the end
			}
			p.part(at, pt, false)
		}
	}
	return nil
}

func (p *parser) finish() (turn, error) {
	common.SortByAt(p.ev.Commands, func(c rec.Command) time.Duration { return c.At })
	common.SortByAt(p.ev.Edits, func(e rec.Edit) time.Duration { return e.At })
	common.SortByAt(p.ev.Fetches, func(f rec.Fetch) time.Duration { return f.At })
	common.SortByAt(p.ev.Searches, func(s rec.Search) time.Duration { return s.At })
	common.SortByAt(p.ev.Skills, func(s rec.Skill) time.Duration { return s.At })
	common.SortByAt(p.ev.Reads, func(r rec.Read) time.Duration { return r.At })
	common.SortByAt(p.ev.ToolCalls, func(t rec.ToolCall) time.Duration { return t.At })
	common.SortByAt(p.ev.Rejected, func(r rec.RejectedCall) time.Duration { return r.At })
	common.SortByAt(p.ev.Narrations, func(n rec.Narration) time.Duration { return n.At })
	res := turn{TurnResult: harness.TurnResult{Reply: p.reply, Events: p.ev}, sessionID: p.sessionID, usage: p.usage, requests: p.requests, searchMillis: p.searchMillis}
	switch {
	case len(p.errs) > 0:
		return res, &common.TurnError{Harness: "opencode", Detail: strings.Join(p.errs, "; ")}
	case !p.finished:
		last := "no step finished"
		if p.lastReason != "" {
			last = "its last step ended for " + p.lastReason
		}
		return res, fmt.Errorf("%w: %s", ErrNoResult, last)
	case strings.TrimSpace(p.reply) == "" && p.empty():
		return res, fmt.Errorf("%w: it finished with no reply and no action", ErrNoResult)
	}
	return res, nil
}

// accounted says the turn's tokens are all reported: a step finished it, every step reported its
// tokens, and no error came. A turn cut mid-step, or ended by an error, may have spent more than
// its steps say.
func (p *parser) accounted() bool {
	return p.finished && !p.tokenless && len(p.errs) == 0
}

func (p *parser) empty() bool {
	e := p.ev
	return len(e.Commands)+len(e.Edits)+len(e.Fetches)+len(e.Searches)+len(e.Skills)+len(e.Reads)+len(e.ToolCalls) == 0
}

// Parse parses a saved transcript of one turn (the JSON event stream) of a session given the MCP
// servers named (MCPServers), so their tools' calls are split by server, with no notes. Every
// event's At is zero: arrival times exist only while the turn runs (Session.Turn). Subagents'
// sessions aren't read; CostUSD is 0.
func Parse(transcript []byte, servers ...string) (harness.TurnResult, error) {
	t, err := parse(transcript, servers...)
	out := t.TurnResult
	out.Usage = harness.Reported(t.usage)
	return out, err
}

func parse(transcript []byte, servers ...string) (turn, error) {
	p := newParser(nil, nil, servers)
	for _, l := range bytes.Split(transcript, []byte("\n")) {
		p.line(0, l)
	}
	return p.finish()
}

// searchMillis is what one search costs at its search provider's published API price (read
// 2026-12-09), in thousandths of a dollar, failed or not: OpenCode's websearch runs at that provider
// or at another whose price for the same request is lower, and bills the user only with their key
// (keyless, it's free), so this never undercounts. Per 1,000 requests: $7 for an auto (the default)
// or fast search, $12 for a deep one, and $15, the provider's highest, for any other type and for
// codesearch (the provider's code search, whose price for OpenCode's call isn't published); each
// result above 10 adds $1 per 1,000, numResults rounded up and counted up to the provider's most,
// 100 (one that isn't a number counts as 100).
func searchMillis(tool, typ string, numResults json.RawMessage) int64 {
	fee := int64(15)
	if tool == "websearch" {
		switch typ {
		case "", "auto", "fast":
			fee = 7
		case "deep":
			fee = 12
		}
	}
	n := 100.0
	if len(numResults) == 0 || string(numResults) == "null" {
		n = 0
	} else if json.Unmarshal(numResults, &n) != nil {
		n = 100
	}
	if n > 10 {
		fee += int64(min(math.Ceil(n), 100)) - 10
	}
	return fee
}
