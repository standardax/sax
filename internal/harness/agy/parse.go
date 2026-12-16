package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/rec"
)

// ErrNoResult means the stream ended without a result event: agy was killed, crashed, refused its
// arguments or printed nothing. The TurnResult still holds everything parsed before that.
var ErrNoResult = errors.New("agy: the stream ended without the turn's result")

// event is one line of `agy --output-format stream-json`: init, step_update or result. Only the
// fields sax reads are declared; unknown events and fields are ignored.
type event struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Init           *struct {
		Model string `json:"model"`
	} `json:"init"`
	Step   *step `json:"step_update"`
	Result *struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"` // SUCCESS, ERROR...
		Response       string `json:"response"`
		Error          string `json:"error"`
		FinishedReason string `json:"finished_reason"`
		Usage          *Usage `json:"usage"`
	} `json:"result"`
}

// step is a step_update: the conversation's step at Index, in State ACTIVE (again with each
// update), then DONE or ERROR.
type step struct {
	ConversationID string `json:"conversation_id"`
	Index          *int   `json:"step_index"`
	State          string `json:"state"`
	Type           string `json:"step_type"` // user_input, agent_response, tool, system_message
	ToolName       string `json:"tool_name"`
	TextDelta      string `json:"text_delta"`
	Usage          *Usage `json:"usage"`
	ToolInfo       *struct {
		Name       string                     `json:"name"`
		Parameters map[string]json.RawMessage `json:"parameters"`
		Output     string                     `json:"output"`
		Error      *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"tool_info"`
}

// The kinds of tool step that are record events.
const (
	kindCommand = "command"
	kindEdit    = "edit"
	kindWrite   = "write" // a whole-file write: create, or modify a file the session wrote before
	kindFetch   = "fetch"
	kindSearch  = "search"
	kindMCP     = "mcp"
	kindRead    = "read"
)

// toolKind is a tool step's kind by its name, as the stream names it (write_file, edit_file,
// run_command...) or as the model's tool list does (write_to_file, replace_file_content...).
// Listings and agy's own bookkeeping aren't events.
func toolKind(name string) string {
	switch strings.ToLower(name) {
	case "run_command":
		return kindCommand
	case "write_file", "write_to_file":
		return kindWrite
	case "edit_file", "replace_file_content", "multi_replace_file_content", "sed_file", "notebook_edit":
		return kindEdit
	case "read_url_content", "read_url", "fetch_url", "open_browser_url":
		return kindFetch
	case "search_web", "web_search":
		return kindSearch
	case "call_mcp_tool", "mcp_tool":
		return kindMCP
	case "read_file", "view_file":
		return kindRead
	}
	return ""
}

// pending is a tool step seen ACTIVE and not yet DONE or ERROR.
type pending struct {
	step  int // the step's index
	at    time.Duration
	kind  string
	index int  // into Commands, Fetches, Searches or ToolCalls, for the kinds listed when first seen
	last  step // the latest update
}

// parser turns one turn's stream into a turn.
type parser struct {
	res     turn
	pending map[int]*pending
	// searchStep is each search's step index (by its index in Searches), for the results
	// agy's own transcript holds (enrichSearches).
	searchStep []int
	done       map[int]bool   // finished step indexes, against repeats
	text       map[int]string // agent_response text by step
	textAt     map[int]time.Duration
	said       map[int]bool    // steps whose text is in Narrations
	lastText   int             // the latest agent_response step with text
	written    map[string]bool // shared with the session
	nextCmd    *int
	steps      Usage // the sum of the turn's agent_response usage
	gotResult  bool
	gotTotal   bool
	failed     string // the result's failure, when it failed
	// active is set at the turn's first agent_response or tool step (the model answered); read by
	// Session.turn's provider check from another goroutine.
	active atomic.Bool
	// errorSteps signals each new error_message step before the model answered (a model call
	// that failed at the turn's start), when Session.turn checks the provider (nil otherwise).
	errorSteps chan struct{}
	errSeen    map[int]bool
}

func newParser(nextCmd *int, written map[string]bool) *parser {
	if nextCmd == nil {
		nextCmd = new(int)
	}
	if written == nil {
		written = map[string]bool{}
	}
	return &parser{pending: map[int]*pending{}, done: map[int]bool{}, text: map[int]string{}, textAt: map[int]time.Duration{},
		said: map[int]bool{}, lastText: -1, errSeen: map[int]bool{},
		written: written, nextCmd: nextCmd}
}

// line handles one line of output that arrived at offset at from the turn's start.
func (p *parser) line(at time.Duration, raw []byte) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return
	}
	var e event
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	switch e.Event {
	case "init":
		if e.ConversationID != "" {
			p.res.conversationID = e.ConversationID
		}
		if e.Init != nil && e.Init.Model != "" {
			p.res.Model = e.Init.Model
		}
	case "step_update":
		if e.Step != nil {
			p.step(at, *e.Step)
		}
	case "result":
		r := e.Result
		if r == nil {
			return
		}
		p.gotResult = true
		if r.ConversationID != "" {
			p.res.conversationID = r.ConversationID
		}
		p.res.Reply = r.Response
		p.res.finishedReason = r.FinishedReason
		p.gotTotal = false // the last result's total, not an earlier one's
		if r.Usage != nil {
			p.res.totalUsage, p.gotTotal = *r.Usage, true
		}
		p.failed = ""
		if r.Status != "SUCCESS" {
			p.failed = r.Error
			if p.failed == "" {
				p.failed = "status " + r.Status
			}
			if r.FinishedReason != "" {
				p.failed += " (" + r.FinishedReason + ")"
			}
		}
	}
}

func (p *parser) step(at time.Duration, s step) {
	if s.ConversationID != "" && p.res.conversationID == "" {
		p.res.conversationID = s.ConversationID
	}
	if s.Index == nil {
		return
	}
	i := *s.Index
	finished := s.State == "DONE" || s.State == "ERROR"
	switch s.Type {
	case "agent_response", "tool":
		p.active.Store(true)
	case "error_message":
		if !p.errSeen[i] && !p.active.Load() && p.errorSteps != nil {
			select {
			case p.errorSteps <- struct{}{}:
			default: // one is waiting already
			}
		}
		p.errSeen[i] = true
	}
	switch s.Type {
	case "agent_response":
		if s.TextDelta != "" {
			if _, ok := p.textAt[i]; !ok {
				p.textAt[i] = at
			}
			p.text[i] += s.TextDelta
			p.lastText = max(p.lastText, i)
		}
		if finished {
			p.say(i)
		}
		if finished && s.Usage != nil && !p.done[i] {
			p.done[i] = true
			p.steps = p.steps.add(*s.Usage)
		}
	case "tool":
		if p.done[i] {
			return
		}
		if finished {
			p.completed(at, i, s)
		} else {
			p.started(at, i, s)
		}
	}
}

// started notes a tool step in progress. Commands, fetches, searches and MCP calls are listed when
// first seen, so they stay in the order the agent started them.
func (p *parser) started(at time.Duration, i int, s step) {
	if pd := p.pending[i]; pd != nil {
		pd.last = s
		return
	}
	k := toolKind(name(s))
	if k == "" {
		return
	}
	pd := &pending{step: i, at: at, kind: k, last: s, index: -1}
	p.add(pd)
	p.pending[i] = pd
}

func (p *parser) completed(at time.Duration, i int, s step) {
	p.done[i] = true
	pd := p.pending[i]
	delete(p.pending, i)
	if pd == nil {
		k := toolKind(name(s))
		if k == "" {
			return
		}
		pd = &pending{step: i, at: at, kind: k, index: -1, last: s}
		p.add(pd)
	}
	pd.last = s
	p.finishStep(pd, s.State == "ERROR", true)
}

func name(s step) string {
	if s.ToolName != "" {
		return s.ToolName
	}
	if s.ToolInfo != nil {
		return s.ToolInfo.Name
	}
	return ""
}

// param is a tool parameter's string value, by any of names, matched without regard to case
// (agy's stream writes Path and CommandLine; its tool schemas write others).
func param(s step, names ...string) string {
	if s.ToolInfo == nil {
		return ""
	}
	for _, n := range names {
		for k, v := range s.ToolInfo.Parameters {
			if strings.EqualFold(k, n) {
				var str string
				if json.Unmarshal(v, &str) == nil {
					return str
				}
			}
		}
	}
	return ""
}

// add lists a step's event when it's first seen, for the kinds that keep their start order.
func (p *parser) add(pd *pending) {
	ev := rec.Event{At: pd.at}
	s := pd.last
	switch pd.kind {
	case kindCommand:
		*p.nextCmd++
		line := param(s, "CommandLine", "command_line", "command")
		p.res.Events.Commands = append(p.res.Events.Commands, rec.Command{Event: ev, ID: *p.nextCmd, TopLevel: true, Line: line, Argv: common.SplitArgs(line)})
		pd.index = len(p.res.Events.Commands) - 1
	case kindFetch:
		p.res.Events.Fetches = append(p.res.Events.Fetches, rec.Fetch{Event: ev, URL: param(s, "Url", "url", "uri")})
		pd.index = len(p.res.Events.Fetches) - 1
	case kindSearch:
		p.res.Events.Searches = append(p.res.Events.Searches, rec.Search{Event: ev, Query: param(s, "query", "Query", "search_term")})
		pd.index = len(p.res.Events.Searches) - 1
		p.searchStep = append(p.searchStep, pd.step)
	case kindRead:
		p.res.Events.Reads = append(p.res.Events.Reads, rec.Read{Event: ev, Path: readPath(s)})
		pd.index = len(p.res.Events.Reads) - 1
	case kindMCP:
		tc := rec.ToolCall{Event: ev, Server: param(s, "ServerName", "server_name", "server"), Tool: param(s, "ToolName", "tool_name", "tool")}
		tc.Args = mcpArgs(s)
		p.res.Events.ToolCalls = append(p.res.Events.ToolCalls, tc)
		pd.index = len(p.res.Events.ToolCalls) - 1
	}
}

// finishStep completes a step's event from its last update. failed: the step ended in ERROR;
// complete: it ended at all (false for a step the stream left in progress).
func (p *parser) finishStep(pd *pending, failed, complete bool) {
	s := pd.last
	out, errMsg := "", ""
	if s.ToolInfo != nil {
		out = s.ToolInfo.Output
		if s.ToolInfo.Error != nil {
			errMsg = s.ToolInfo.Error.Message
		}
	}
	switch pd.kind {
	case kindCommand:
		c := &p.res.Events.Commands[pd.index]
		if l := param(s, "CommandLine", "command_line", "command"); l != "" {
			c.Line, c.Argv = l, common.SplitArgs(l)
		}
		code, output, ok := commandOutput(out)
		c.Output = output
		switch {
		case ok:
			c.ExitCode = code
		case failed:
			c.ExitCode = 1
			if c.Output == "" {
				c.Output = errMsg
			}
		case !complete:
			c.ExitCode = -1 // still running when the stream ended: never a success
		}
	case kindEdit, kindWrite:
		if failed {
			return // nothing was written
		}
		pth := param(s, "Path", "TargetFile", "file_path", "AbsolutePath")
		if pth == "" {
			return
		}
		rel := common.RelPath(pth) // one file however its path is spelled (/work/a, a)
		op := "modify"
		if pd.kind == kindWrite && !p.written[rel] {
			op = "create"
		}
		p.written[rel] = true
		p.res.Events.Edits = append(p.res.Events.Edits, rec.Edit{Event: rec.Event{At: pd.at}, Path: rel, Op: op})
	case kindFetch:
		f := &p.res.Events.Fetches[pd.index]
		if u := param(s, "Url", "url", "uri"); u != "" {
			f.URL = u
		}
		if complete && !failed {
			f.Status = 200 // agy reports no status; the page was read
		}
	case kindSearch:
		sr := &p.res.Events.Searches[pd.index]
		if q := param(s, "query", "Query", "search_term"); q != "" {
			sr.Query = q
		}
		if out != "" {
			sr.Results = common.URLsIn(out)
			sr.Domains = rec.URLDomains(sr.Results)
		}
	case kindRead:
		if pth := readPath(s); pth != "" {
			p.res.Events.Reads[pd.index].Path = pth
		}
	case kindMCP:
		tc := &p.res.Events.ToolCalls[pd.index]
		if tc.Args == nil {
			tc.Args = mcpArgs(s)
		}
		if !complete {
			return
		}
		tc.IsError = failed
		text := out
		if failed && errMsg != "" {
			text = errMsg
		}
		if json.Valid([]byte(strings.TrimSpace(text))) && strings.HasPrefix(strings.TrimSpace(text), "{") {
			tc.Result = []byte(strings.TrimSpace(text))
		} else {
			tc.Result, _ = json.Marshal(map[string]string{"text": text})
		}
	}
}

// readPath is a read_file step's path.
func readPath(s step) string { return param(s, "Path", "AbsolutePath", "file_path", "TargetFile") }

// mcpArgs is an MCP call's arguments: the Arguments parameter, an object or a JSON string.
func mcpArgs(s step) []byte {
	if s.ToolInfo == nil {
		return nil
	}
	for k, v := range s.ToolInfo.Parameters {
		if !strings.EqualFold(k, "Arguments") && !strings.EqualFold(k, "args") {
			continue
		}
		var str string
		if json.Unmarshal(v, &str) == nil {
			if json.Valid([]byte(str)) {
				return []byte(str)
			}
			b, _ := json.Marshal(str)
			return b
		}
		if len(v) > 0 && string(v) != "null" {
			return append([]byte(nil), v...)
		}
	}
	return nil
}

// commandOutputRE reads run_command's output: "Command exited with code N.\n\nCommand output:\n...".
var commandOutputRE = regexp.MustCompile(`^Command exited with code (-?\d+)\.?\s*(?:\r?\n)*(?:Command output:\r?\n)?`)

// commandOutput splits run_command's output into the exit code and what the command printed
// (with the terminal's \r\n made \n). ok is false when the output names no exit code.
func commandOutput(out string) (code int, output string, ok bool) {
	m := commandOutputRE.FindStringSubmatch(out)
	if m == nil {
		return 0, strings.ReplaceAll(out, "\r\n", "\n"), false
	}
	code, _ = strconv.Atoi(m[1])
	return code, strings.ReplaceAll(out[len(m[0]):], "\r\n", "\n"), true
}

// finish completes the result. Steps still in progress keep what was seen: a command its line, an
// edit its path (it may have written), a fetch its URL, a search its query. With no result, the
// reply is the latest agent response's text so far.
func (p *parser) finish() (turn, error) {
	ids := make([]int, 0, len(p.pending))
	for id := range p.pending {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		p.finishStep(p.pending[id], false, false)
	}
	p.pending = map[int]*pending{}
	common.SortByAt(p.res.Events.Edits, func(e rec.Edit) time.Duration { return e.At })
	steps := make([]int, 0, len(p.text))
	for i := range p.text {
		steps = append(steps, i)
	}
	sort.Ints(steps)
	for _, i := range steps {
		p.say(i) // a response the stream left in progress
	}
	common.SortByAt(p.res.Events.Narrations, func(e rec.Narration) time.Duration { return e.At })

	if !p.gotResult {
		if p.lastText >= 0 {
			p.res.Reply = p.text[p.lastText]
		}
		return p.res, ErrNoResult
	}
	// agy's result response joins every agent response of the turn, interim narration first: the
	// reply is the last one, when the response ends with it. The others stay in Narrations.
	if last := p.lastSaid(); last != "" && strings.HasSuffix(strings.TrimSpace(p.res.Reply), strings.TrimSpace(last)) {
		p.res.Reply = last
	}
	if p.failed != "" {
		return p.res, &common.TurnError{Harness: "agy", Detail: p.failed}
	}
	if p.res.Reply == "" && p.lastText < 0 && p.empty() {
		// A turn that did nothing and said nothing: agy refused something without saying so.
		return p.res, fmt.Errorf("%w: the result has no reply and the turn did nothing", ErrNoResult)
	}
	return p.res, nil
}

// lastSaid is the text of the turn's last agent response that isn't blank, "" when none is.
func (p *parser) lastSaid() string {
	last := -1
	for i, t := range p.text {
		if i > last && strings.TrimSpace(t) != "" {
			last = i
		}
	}
	if last < 0 {
		return ""
	}
	return p.text[last]
}

// say adds step i's text to Narrations, once, when it has any.
func (p *parser) say(i int) {
	if p.said[i] || strings.TrimSpace(p.text[i]) == "" {
		return
	}
	p.said[i] = true
	p.res.Events.Narrations = append(p.res.Events.Narrations, rec.Narration{Event: rec.Event{At: p.textAt[i]}, Text: p.text[i]})
}

func (p *parser) empty() bool {
	e := p.res.Events
	return len(e.Commands)+len(e.Edits)+len(e.Fetches)+len(e.Searches)+len(e.ToolCalls)+len(e.Reads) == 0
}

// Parse parses a saved stream-json transcript of one turn, with no notes. Every event's At is zero: arrival
// times exist only while the turn runs (Session.Turn). Usage is the reported total (a resumed
// conversation's includes earlier turns), else the steps' sum; CostUSD is 0.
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
	res, err := p.finish()
	res.usage = res.totalUsage
	if !p.gotTotal {
		res.usage = p.steps
	}
	res.Raw = transcript
	return res, err
}
