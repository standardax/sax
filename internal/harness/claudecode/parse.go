package claudecode

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
)

// ErrNoResult means the stream ended without a result message: Claude Code was killed, crashed,
// or the turn timed out. The TurnResult still holds everything parsed before that.
var ErrNoResult = errors.New("claudecode: the stream ended without a result")

// line is one stream-json message. Only the fields sax reads are declared; unknown types and
// fields are ignored.
type line struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`

	// system/init
	Model   string `json:"model"`
	Version string `json:"claude_code_version"`

	// assistant, user
	Message         *message        `json:"message"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	ToolUseResult   json.RawMessage `json:"tool_use_result"`

	// result
	Result       *string  `json:"result"`
	IsError      bool     `json:"is_error"`
	TotalCostUSD *float64 `json:"total_cost_usd"`
	CostUSD      *float64 `json:"cost_usd"` // older releases
	Errors       []string `json:"errors"`
	Usage        *struct {
		InputTokens         int64 `json:"input_tokens"`
		CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadTokens     int64 `json:"cache_read_input_tokens"`
		OutputTokens        int64 `json:"output_tokens"`
		OutputDetails       struct {
			ThinkingTokens int64 `json:"thinking_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
	ModelUsage map[string]struct {
		InputTokens         int64 `json:"inputTokens"`
		OutputTokens        int64 `json:"outputTokens"`
		CacheReadTokens     int64 `json:"cacheReadInputTokens"`
		CacheCreationTokens int64 `json:"cacheCreationInputTokens"`
		ThinkingTokens      int64 `json:"thinkingTokens"`
	} `json:"modelUsage"`
}

type message struct {
	Content json.RawMessage `json:"content"` // a string or an array of blocks

	// An assistant message's API message: its ID (repeated on each of its content blocks' lines),
	// model and usage as streamed (output_tokens is the count when the message started, often 1 or
	// 2: the stream doesn't update it).
	ID    string     `json:"id"`
	Model string     `json:"model"`
	Usage *usageJSON `json:"usage"`
}

// usageJSON is a usage object as the Messages API gives it.
type usageJSON struct {
	InputTokens         int64 `json:"input_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
}

// streamed is one assistant message's usage as the stream carried it.
type streamed struct {
	model string
	usage usageJSON
}

type block struct {
	Type string `json:"type"`
	Text string `json:"text"`

	// tool_use
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`

	// tool_result
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"` // a string or an array of blocks
	IsError   bool            `json:"is_error"`
}

func blocks(raw json.RawMessage) []block {
	var bs []block
	if json.Unmarshal(raw, &bs) == nil {
		return bs
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	return nil
}

// contentText joins a tool result's text: a string, or the text of an array of blocks.
func contentText(raw json.RawMessage) string {
	var parts []string
	for _, b := range blocks(raw) {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

type toolKind int

const (
	kindCommand toolKind = iota + 1
	kindEdit
	kindFetch
	kindSearch
	kindMCP
	kindSkill
	kindRead
	kindOther // a tool that makes no event, unless the harness refuses it
)

// pending is a tool call waiting for its result.
type pending struct {
	kind  toolKind
	name  string
	at    time.Duration
	input json.RawMessage
	index int // into the event slice for kinds appended at the call
}

// parser turns one turn's stream into a turn.
type parser struct {
	res       turn
	pending   map[string]*pending
	seen      map[string]bool // tool_use IDs, against repeated messages
	nextCmd   *int
	lastText  string // the main conversation's last text, for a stream without a result
	gotResult bool
	isError   bool
	errDetail string
	totalCost *float64
	// gotModelUsage: the result had modelUsage, a running total (Session.Turn takes the
	// difference); otherwise res.Usage is the result's own usage.
	gotModelUsage bool
	// streamed is each assistant message's usage as streamed, by message ID (the main
	// conversation's and subagents'), in arrival order (order): a turn cut before its result is
	// counted by it (streamedSpend).
	streamed map[string]*streamed
	order    []string
}

func newParser(nextCmd *int) *parser {
	if nextCmd == nil {
		nextCmd = new(int)
	}
	return &parser{pending: map[string]*pending{}, seen: map[string]bool{}, nextCmd: nextCmd}
}

// line handles one line of output that arrived at offset at from the turn's start.
func (p *parser) line(at time.Duration, raw []byte) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return
	}
	var l line
	if json.Unmarshal(raw, &l) != nil {
		return
	}
	if l.SessionID != "" {
		p.res.sessionID = l.SessionID
	}
	switch l.Type {
	case "system":
		if l.Subtype == "init" {
			if l.Model != "" {
				p.res.Model = l.Model
			}
			if l.Version != "" {
				p.res.Version = l.Version
			}
		}
	case "assistant":
		if l.Message == nil {
			return
		}
		p.stream(l.Message)
		main := l.ParentToolUseID == nil || *l.ParentToolUseID == ""
		for _, b := range blocks(l.Message.Content) {
			switch b.Type {
			case "text":
				if main && strings.TrimSpace(b.Text) != "" {
					p.lastText = b.Text
					p.res.Events.Narrations = append(p.res.Events.Narrations, rec.Narration{Event: rec.Event{At: at}, Text: b.Text})
				}
			case "tool_use":
				p.toolUse(at, b)
			}
		}
	case "user":
		if l.Message == nil {
			return
		}
		bs := blocks(l.Message.Content)
		var nResults int
		for _, b := range bs {
			if b.Type == "tool_result" {
				nResults++
			}
		}
		for _, b := range bs {
			if b.Type != "tool_result" {
				continue
			}
			// tool_use_result belongs to the message's one tool result; with several, it's ambiguous.
			var structured json.RawMessage
			if nResults == 1 {
				structured = l.ToolUseResult
			}
			p.toolResult(b, structured)
		}
	case "result":
		// A run can hold several results (background work starts another turn); the last wins.
		p.gotResult = true
		p.isError = l.IsError
		p.errDetail = l.Subtype
		if len(l.Errors) > 0 {
			p.errDetail += ": " + strings.Join(l.Errors, "; ")
		}
		if l.Result != nil {
			p.res.Reply = *l.Result
			if l.IsError && *l.Result != "" {
				p.errDetail += ": " + *l.Result
			}
		}
		p.totalCost = nil // the last result's cost, not an earlier one's
		switch {
		case l.TotalCostUSD != nil:
			p.totalCost = l.TotalCostUSD
		case l.CostUSD != nil:
			p.totalCost = l.CostUSD
		}
		p.usage(l)
	}
}

// stream keeps an assistant message's usage as streamed: each field's largest across the
// message's lines (one per content block), so a message is counted once.
func (p *parser) stream(m *message) {
	if m.Usage == nil || m.ID == "" || *m.Usage == (usageJSON{}) {
		return // none, or a message Claude Code made itself (model "<synthetic>", all zero)
	}
	if p.streamed == nil {
		p.streamed = map[string]*streamed{}
	}
	st := p.streamed[m.ID]
	if st == nil {
		st = &streamed{model: m.Model}
		p.streamed[m.ID] = st
		p.order = append(p.order, m.ID)
	}
	if st.model == "" {
		st.model = m.Model
	}
	u := m.Usage
	st.usage.InputTokens = max(st.usage.InputTokens, u.InputTokens)
	st.usage.CacheCreationTokens = max(st.usage.CacheCreationTokens, u.CacheCreationTokens)
	st.usage.CacheReadTokens = max(st.usage.CacheReadTokens, u.CacheReadTokens)
	st.usage.OutputTokens = max(st.usage.OutputTokens, u.OutputTokens)
}

// streamedSpend prices the turn's streamed usage with prices, each message as one request, and
// its web searches at the main model's fee (Claude Code's reported cost includes them): its cost,
// its tokens and ok. ok is false when nothing was streamed, or a message's model is unnamed or has
// no price (its spend can't be counted).
func (p *parser) streamedSpend(prices map[string]price.Price) (usd float64, u rec.Usage, ok bool) {
	if len(p.order) == 0 {
		return 0, rec.Usage{}, false
	}
	for _, id := range p.order {
		st := p.streamed[id]
		pr, priced := prices[st.model]
		if st.model == "" || !priced {
			return 0, rec.Usage{}, false
		}
		su := st.usage
		t := price.Tokens{Input: su.InputTokens + su.CacheReadTokens + su.CacheCreationTokens, Cached: su.CacheReadTokens,
			CacheWrite: su.CacheCreationTokens, Output: su.OutputTokens}
		usd += pr.Cost(t)
		u = u.Add(rec.Usage{Input: t.Input, Cached: t.Cached, CacheWrite: t.CacheWrite, Output: t.Output})
	}
	if n := len(p.res.Events.Searches); n > 0 {
		usd += prices[p.streamed[p.order[0]].model].Cost(price.Tokens{Searches: int64(n)})
	}
	return usd, u, true
}

// usage reads a result's tokens in rec.Usage's accounting (input including cache reads and
// writes, output including thinking): modelUsage summed over models, else usage.
func (p *parser) usage(l line) {
	switch {
	case len(l.ModelUsage) > 0:
		var t rec.Usage
		for _, m := range l.ModelUsage {
			t = t.Add(rec.Usage{Input: m.InputTokens + m.CacheReadTokens + m.CacheCreationTokens, Cached: m.CacheReadTokens,
				CacheWrite: m.CacheCreationTokens, Output: m.OutputTokens, Reasoning: m.ThinkingTokens})
		}
		p.res.totalUsage, p.res.Usage, p.gotModelUsage = t, &t, true
	case l.Usage != nil:
		u := l.Usage
		t := rec.Usage{Input: u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens, Cached: u.CacheReadTokens,
			CacheWrite: u.CacheCreationTokens, Output: u.OutputTokens, Reasoning: u.OutputDetails.ThinkingTokens}
		p.res.totalUsage, p.res.Usage, p.gotModelUsage = t, &t, false
	}
}

// lessUsage reports whether u is below prev in any field: not a running total that includes prev.
func lessUsage(u, prev rec.Usage) bool {
	return u.Input < prev.Input || u.Cached < prev.Cached || u.CacheWrite < prev.CacheWrite ||
		u.Output < prev.Output || u.Reasoning < prev.Reasoning
}

func minusUsage(u, prev rec.Usage) rec.Usage {
	return rec.Usage{Input: u.Input - prev.Input, Cached: u.Cached - prev.Cached, CacheWrite: u.CacheWrite - prev.CacheWrite,
		Output: u.Output - prev.Output, Reasoning: u.Reasoning - prev.Reasoning}
}

func (p *parser) toolUse(at time.Duration, b block) {
	if b.ID == "" || p.seen[b.ID] {
		return
	}
	p.seen[b.ID] = true
	ev := rec.Event{At: at}
	pd := &pending{name: b.Name, at: at, input: b.Input}
	var in struct {
		Command      string `json:"command"`
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		URL          string `json:"url"`
		Query        string `json:"query"`
		Skill        string `json:"skill"`
		Args         string `json:"args"`
	}
	_ = json.Unmarshal(b.Input, &in)
	switch {
	case b.Name == "Bash":
		pd.kind = kindCommand
		*p.nextCmd++
		pd.index = len(p.res.Events.Commands)
		p.res.Events.Commands = append(p.res.Events.Commands, rec.Command{
			Event: ev, ID: *p.nextCmd, TopLevel: true, Line: in.Command, Argv: common.SplitArgs(in.Command),
		})
	case b.Name == "Write" || b.Name == "Edit" || b.Name == "MultiEdit" || b.Name == "NotebookEdit":
		pd.kind = kindEdit // appended on its result: a failed edit wrote nothing
	case b.Name == "WebFetch":
		pd.kind = kindFetch
		pd.index = len(p.res.Events.Fetches)
		p.res.Events.Fetches = append(p.res.Events.Fetches, rec.Fetch{Event: ev, URL: in.URL})
	case b.Name == "WebSearch":
		pd.kind = kindSearch
		pd.index = len(p.res.Events.Searches)
		p.res.Events.Searches = append(p.res.Events.Searches, rec.Search{Event: ev, Query: in.Query})
	case b.Name == "Skill":
		// Listed at the call: a skill asked for is a skill the agent went to, whether or not it
		// loaded (its result says "Launching skill: <name>").
		pd.kind = kindSkill
		p.res.Events.Skills = append(p.res.Events.Skills, rec.Skill{Event: ev, Name: in.Skill, Args: in.Args})
	case b.Name == "Read":
		pd.kind = kindRead
		pth := in.FilePath
		if pth == "" {
			pth = in.NotebookPath
		}
		p.res.Events.Reads = append(p.res.Events.Reads, rec.Read{Event: ev, Path: pth})
	case strings.HasPrefix(b.Name, "mcp__"):
		server, tool, ok := strings.Cut(strings.TrimPrefix(b.Name, "mcp__"), "__")
		if !ok {
			return
		}
		pd.kind = kindMCP
		pd.index = len(p.res.Events.ToolCalls)
		args := json.RawMessage(nil)
		if len(b.Input) > 0 && string(b.Input) != "null" {
			args = append(args, b.Input...)
		}
		p.res.Events.ToolCalls = append(p.res.Events.ToolCalls, rec.ToolCall{Event: ev, Server: server, Tool: tool, Args: args})
	default:
		// Grep, Glob, Task, TodoWrite...: not events, unless Claude Code refuses the call (a
		// tool it doesn't have, as "bash" for "Bash").
		pd.kind = kindOther
	}
	p.pending[b.ID] = pd
}

// noSuchToolRE is Claude Code's answer to a call of a tool it doesn't have, inside its
// <tool_use_error>.
var noSuchToolRE = regexp.MustCompile(`(?s)(?:<tool_use_error>)?\s*(?:Error: )?(No such tool available:.*?)(?:</tool_use_error>|$)`)

var exitCodeRE = regexp.MustCompile(`^Exit code (-?\d+)\r?\n?`)

func (p *parser) toolResult(b block, structured json.RawMessage) {
	pd := p.pending[b.ToolUseID]
	if pd == nil {
		return
	}
	delete(p.pending, b.ToolUseID)
	text := contentText(b.Content)
	var obj map[string]json.RawMessage
	_ = json.Unmarshal(structured, &obj) // nil unless an object

	switch pd.kind {
	case kindCommand:
		c := &p.res.Events.Commands[pd.index]
		c.Output = text
		if m := exitCodeRE.FindStringSubmatch(text); m != nil {
			c.ExitCode, _ = strconv.Atoi(m[1])
			c.Output = text[len(m[0]):]
		} else if b.IsError {
			c.ExitCode = 1
		}
		if c.Output == "" && obj != nil {
			// Some releases send an empty text block and keep stdout and stderr in tool_use_result.
			var o struct{ Stdout, Stderr string }
			if json.Unmarshal(structured, &o) == nil {
				c.Output = strings.TrimRight(strings.Join(nonEmpty(o.Stdout, o.Stderr), "\n"), "\n")
			}
		}
	case kindEdit:
		if b.IsError {
			return
		}
		var notebookErr string
		_ = json.Unmarshal(obj["error"], &notebookErr)
		if pd.name == "NotebookEdit" && notebookErr != "" {
			return
		}
		p.res.Events.Edits = append(p.res.Events.Edits, rec.Edit{Event: rec.Event{At: pd.at}, Path: editPath(pd), Op: editOp(pd, obj, text)})
	case kindFetch:
		f := &p.res.Events.Fetches[pd.index]
		var code int
		if json.Unmarshal(obj["code"], &code) == nil && code != 0 {
			f.Status = code
		} else if !b.IsError {
			f.Status = 200
		}
		var u string
		if json.Unmarshal(obj["url"], &u) == nil && u != "" && f.URL == "" {
			f.URL = u
		}
	case kindSearch:
		s := &p.res.Events.Searches[pd.index]
		s.Results = searchURLs(obj["results"], text)
		s.Text = rec.CapText(searchText(text))
		s.Domains = rec.URLDomains(s.Results)
	case kindOther:
		if m := noSuchToolRE.FindStringSubmatch(text); b.IsError && m != nil {
			args := json.RawMessage(nil)
			if len(pd.input) > 0 && string(pd.input) != "null" {
				args = append(args, pd.input...)
			}
			p.res.Events.Rejected = append(p.res.Events.Rejected, rec.RejectedCall{Event: rec.Event{At: pd.at}, Tool: pd.name,
				Args: args, Error: rec.Cap(strings.TrimSpace(m[1]), 1<<10)})
		}
	case kindMCP:
		tc := &p.res.Events.ToolCalls[pd.index]
		tc.IsError = b.IsError
		if sc, ok := obj["structuredContent"]; ok && len(sc) > 0 && string(sc) != "null" {
			tc.Result = append(json.RawMessage(nil), sc...)
		} else {
			tc.Result, _ = json.Marshal(map[string]string{"text": text})
		}
	}
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func editPath(pd *pending) string {
	var in struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	}
	_ = json.Unmarshal(pd.input, &in)
	if in.FilePath != "" {
		return in.FilePath
	}
	return in.NotebookPath
}

// editOp says whether a successful edit created the file or modified it.
func editOp(pd *pending, obj map[string]json.RawMessage, text string) string {
	if pd.name == "Write" {
		var t string
		if json.Unmarshal(obj["type"], &t) == nil {
			switch t {
			case "create":
				return "create"
			case "update":
				return "modify"
			}
		}
	}
	if pd.name == "Write" || pd.name == "Edit" || pd.name == "MultiEdit" {
		// FileEditOutput.originalFile is null when the edit created the file (empty old_string).
		if of, ok := obj["originalFile"]; ok && string(of) == "null" {
			return "create"
		}
	}
	if strings.Contains(text, "File created successfully") {
		return "create"
	}
	return "modify"
}

// searchText is what WebSearch answered in prose: its text without the header ("Web search
// results for query: …") and the links' JSON list, which Results and Domains keep.
func searchText(text string) string {
	var keep []string
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "Web search results for query:") || strings.HasPrefix(t, "Links: [") {
			continue
		}
		keep = append(keep, l)
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

var urlInTextRE = regexp.MustCompile(`"url"\s*:\s*"([^"]+)"`)

// searchURLs takes the result URLs from WebSearchOutput.results, or from the text sent to the model.
func searchURLs(results json.RawMessage, text string) []string {
	var urls []string
	seen := map[string]bool{}
	add := func(u string) {
		if u != "" && !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	var items []json.RawMessage
	if json.Unmarshal(results, &items) == nil {
		for _, it := range items {
			var r struct {
				Content []struct {
					URL string `json:"url"`
				} `json:"content"`
			}
			if json.Unmarshal(it, &r) == nil {
				for _, c := range r.Content {
					add(c.URL)
				}
			}
		}
	}
	if len(urls) == 0 {
		for _, m := range urlInTextRE.FindAllStringSubmatch(text, -1) {
			add(m[1])
		}
	}
	return urls
}

// finish completes the result. Tool calls that never got a result keep what the call said
// (an edit without a result is recorded as a modify, since it may have written).
func (p *parser) finish() (turn, error) {
	// In the calls' ID order, so the record is the same every time (pending is a map).
	ids := make([]string, 0, len(p.pending))
	for id := range p.pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		switch pd := p.pending[id]; pd.kind {
		case kindEdit:
			p.res.Events.Edits = append(p.res.Events.Edits, rec.Edit{Event: rec.Event{At: pd.at}, Path: editPath(pd), Op: "modify"})
		case kindCommand:
			// Its result never came: it didn't succeed as far as the record knows.
			p.res.Events.Commands[pd.index].ExitCode = -1
		}
	}
	sortEdits(p.res.Events.Edits)
	if p.totalCost != nil {
		p.res.totalCost, p.res.hasCost = *p.totalCost, true
	}
	if !p.gotResult {
		p.res.Reply = p.lastText
		return p.res, ErrNoResult
	}
	if p.isError {
		return p.res, &common.TurnError{Harness: "claudecode", Detail: p.errDetail}
	}
	return p.res, nil
}

func sortEdits(es []rec.Edit) {
	for i := 1; i < len(es); i++ {
		for j := i; j > 0 && es[j].At < es[j-1].At; j-- {
			es[j], es[j-1] = es[j-1], es[j]
		}
	}
}

// Parse parses a saved stream-json transcript: its reply, cost (the total reported), version,
// model, tokens (the usage reported) and events, with no notes. Every event's At is zero: arrival
// times exist only while the turn runs (Session.Turn).
func Parse(transcript []byte) (harness.TurnResult, error) {
	t, err := parse(transcript)
	return t.TurnResult, err
}

func parse(transcript []byte) (turn, error) {
	p := newParser(nil)
	for _, l := range bytes.Split(transcript, []byte("\n")) {
		p.line(0, l)
	}
	res, err := p.finish()
	res.CostUSD = res.totalCost
	res.Raw = transcript
	return res, err
}
