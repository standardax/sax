package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/rec"
)

// ErrNoResult means the stream ended without turn.completed or turn.failed: Codex was killed,
// crashed, the turn was interrupted or it timed out. The TurnResult still holds everything parsed
// before that.
var ErrNoResult = errors.New("codex: the stream ended without the turn's end")

// event is one line of `codex exec --json` (codex-rs/exec/src/exec_events.rs, ThreadEvent).
// Only the fields sax reads are declared; unknown types and fields are ignored.
type event struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"` // thread.started
	Usage    *Usage `json:"usage"`     // turn.completed
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"` // turn.failed
	Message string `json:"message"` // error
	Item    *item  `json:"item"`    // item.started, item.updated, item.completed
}

// item is a ThreadItem: an id, a type and the type's fields, flattened.
type item struct {
	ID   string `json:"id"`
	Type string `json:"type"`

	Text string `json:"text"` // agent_message, reasoning

	// command_execution
	Command          string `json:"command"`
	AggregatedOutput string `json:"aggregated_output"`
	ExitCode         *int   `json:"exit_code"`
	Status           string `json:"status"` // also file_change, mcp_tool_call

	// file_change
	Changes []struct {
		Path string `json:"path"`
		Kind string `json:"kind"` // add, delete, update
	} `json:"changes"`

	// mcp_tool_call
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Result    *struct {
		Content           []json.RawMessage `json:"content"`
		StructuredContent json.RawMessage   `json:"structured_content"`
	} `json:"result"`
	ItemError *struct {
		Message string `json:"message"`
	} `json:"error"`

	// web_search
	Query  string `json:"query"`
	Action *struct {
		Type    string   `json:"type"` // search, open_page, find_in_page, other
		Query   string   `json:"query"`
		Queries []string `json:"queries"`
		URL     string   `json:"url"`
		Pattern string   `json:"pattern"` // find_in_page
	} `json:"action"`
	Results json.RawMessage `json:"results"`

	// error: Message is Text's sibling
	Message string `json:"message"`
}

// pending is an item seen started (or updated) and not yet completed.
type pending struct {
	at    time.Duration
	kind  string // the item's type
	index int    // into Commands or ToolCalls, for the kinds appended when first seen
	last  item   // the latest state seen
}

// parser turns one turn's stream into a turn.
type parser struct {
	res       turn
	pending   map[string]*pending
	done      map[string]bool // completed item IDs, against repeats
	nextCmd   *int
	gotEnd    bool
	failed    bool
	errDetail string
	lastError string // the last error event's message, for a stream that just stops
	gotUsage  bool
	web       []webRef // the web_search items' events, for the rollout (enrichWeb)
}

// webRef is a web_search item's event: its index in Searches or Fetches.
type webRef struct {
	id    string // the item's ID, the rollout's Extension item ID
	fetch bool
	index int
}

func newParser(nextCmd *int) *parser {
	if nextCmd == nil {
		nextCmd = new(int)
	}
	return &parser{pending: map[string]*pending{}, done: map[string]bool{}, nextCmd: nextCmd}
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
	switch e.Type {
	case "thread.started":
		if e.ThreadID != "" {
			p.res.sessionID = e.ThreadID
		}
	case "turn.completed":
		// One turn per `codex exec`; with several, the last wins.
		p.gotEnd, p.failed, p.errDetail, p.gotUsage = true, false, "", false
		if e.Usage != nil {
			p.res.totalUsage = *e.Usage
			p.gotUsage = true
		}
	case "turn.failed":
		p.gotEnd, p.failed, p.gotUsage = true, true, false // a failed turn reports no usage, whatever it spent
		p.errDetail = "turn failed"
		if e.Error != nil && e.Error.Message != "" {
			p.errDetail = e.Error.Message
		}
	case "error":
		// Fatal to the stream, or a retry notice (reconnecting); turn.failed follows a fatal one.
		if e.Message != "" {
			p.lastError = e.Message
		}
	case "item.started", "item.updated":
		if e.Item != nil {
			p.started(at, *e.Item)
		}
	case "item.completed":
		if e.Item != nil {
			p.completed(at, *e.Item)
		}
	}
}

// started notes an item in progress. Commands and MCP calls are listed when first seen, so they
// stay in the order the agent started them.
func (p *parser) started(at time.Duration, it item) {
	if it.ID == "" || p.done[it.ID] {
		return
	}
	if pd := p.pending[it.ID]; pd != nil {
		pd.last = it
		return
	}
	pd := &pending{at: at, kind: it.Type, last: it}
	switch it.Type {
	case "command_execution":
		pd.index = p.addCommand(at, it)
	case "mcp_tool_call":
		pd.index = p.addToolCall(at, it)
	case "file_change", "web_search":
	default:
		return // reasoning, todo_list, collab_tool_call...: not events
	}
	p.pending[it.ID] = pd
}

func (p *parser) completed(at time.Duration, it item) {
	if it.ID != "" && p.done[it.ID] {
		return
	}
	pd := p.pending[it.ID]
	if pd != nil {
		delete(p.pending, it.ID)
		at = pd.at
	}
	if it.ID != "" {
		p.done[it.ID] = true
	}
	switch it.Type {
	case "agent_message":
		if strings.TrimSpace(it.Text) != "" {
			p.res.Reply = it.Text // the last one with text is the reply
			p.res.Events.Narrations = append(p.res.Events.Narrations, rec.Narration{Event: rec.Event{At: at}, Text: it.Text})
		}
	case "error":
		if m := reroutedRE.FindStringSubmatch(it.Message); m != nil {
			p.res.Model = m[1]
		}
	case "command_execution":
		i := -1
		if pd != nil && pd.kind == it.Type { // an id that started as another kind is a new item
			i = pd.index
		} else {
			i = p.addCommand(at, it)
		}
		p.finishCommand(&p.res.Events.Commands[i], it)
	case "mcp_tool_call":
		i := -1
		if pd != nil && pd.kind == it.Type {
			i = pd.index
		} else {
			i = p.addToolCall(at, it)
		}
		p.finishToolCall(&p.res.Events.ToolCalls[i], it)
	case "file_change":
		if it.Status == "completed" {
			p.addEdits(at, it)
		}
	case "web_search":
		p.addWebSearch(at, it, true)
	}
}

// reroutedRE reads the warning Codex emits as an error item when the server serves another model.
var reroutedRE = regexp.MustCompile(`^model rerouted: \S+ -> (\S+)`)

func (p *parser) addCommand(at time.Duration, it item) int {
	*p.nextCmd++
	line, argv := commandLine(it.Command)
	p.res.Events.Commands = append(p.res.Events.Commands, rec.Command{
		Event: rec.Event{At: at}, ID: *p.nextCmd, TopLevel: true, Line: line, Argv: argv,
	})
	return len(p.res.Events.Commands) - 1
}

func (p *parser) finishCommand(c *rec.Command, it item) {
	if it.Command != "" {
		c.Line, c.Argv = commandLine(it.Command)
	}
	c.Output = it.AggregatedOutput
	switch {
	case it.ExitCode != nil:
		c.ExitCode = *it.ExitCode
	case it.Status == "failed" || it.Status == "declined":
		c.ExitCode = 1
	}
}

func (p *parser) addToolCall(at time.Duration, it item) int {
	tc := rec.ToolCall{Event: rec.Event{At: at}, Server: it.Server, Tool: it.Tool}
	if len(it.Arguments) > 0 && string(it.Arguments) != "null" {
		tc.Args = append([]byte(nil), it.Arguments...)
	}
	p.res.Events.ToolCalls = append(p.res.Events.ToolCalls, tc)
	return len(p.res.Events.ToolCalls) - 1
}

func (p *parser) finishToolCall(tc *rec.ToolCall, it item) {
	if tc.Args == nil && len(it.Arguments) > 0 && string(it.Arguments) != "null" {
		tc.Args = append([]byte(nil), it.Arguments...)
	}
	tc.IsError = it.Status == "failed" || it.ItemError != nil
	switch {
	case it.Result != nil && len(it.Result.StructuredContent) > 0 && string(it.Result.StructuredContent) != "null":
		tc.Result = append([]byte(nil), it.Result.StructuredContent...)
	case it.Result != nil:
		tc.Result, _ = json.Marshal(map[string]string{"text": contentText(it.Result.Content)})
	case it.ItemError != nil:
		tc.Result, _ = json.Marshal(map[string]string{"text": it.ItemError.Message})
	}
}

// contentText joins the text of MCP content blocks.
func contentText(blocks []json.RawMessage) string {
	var parts []string
	for _, raw := range blocks {
		var b struct{ Type, Text string }
		if json.Unmarshal(raw, &b) == nil && b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (p *parser) addEdits(at time.Duration, it item) {
	for _, c := range it.Changes {
		if c.Path == "" {
			continue
		}
		op := "modify"
		switch c.Kind {
		case "add":
			op = "create"
		case "delete":
			op = "delete"
		}
		p.res.Events.Edits = append(p.res.Events.Edits, rec.Edit{Event: rec.Event{At: at}, Path: common.RelPath(c.Path), Op: op})
	}
}

// addWebSearch records a web_search item: a page opened is a Fetch, anything else a Search.
// complete is false for one the stream left in progress.
func (p *parser) addWebSearch(at time.Duration, it item, complete bool) {
	typ := ""
	if it.Action != nil {
		typ = it.Action.Type
	}
	if typ == "open_page" || typ == "find_in_page" {
		// A page read the stream doesn't name (a find in a page opened by reference) is still a
		// read: its URL is "" unless the rollout resolves it (enrichWeb).
		f := rec.Fetch{Event: rec.Event{At: at}, URL: it.Action.URL}
		if f.URL == "" {
			f.Note = "Codex didn't say which page it read"
			if it.Action.Pattern != "" {
				f.Note = "Codex didn't say which page it searched for " + strconv.Quote(it.Action.Pattern)
			}
		}
		if complete {
			f.Status = 200 // Codex reports no status; the page was read
		}
		p.res.Events.Fetches = append(p.res.Events.Fetches, f)
		p.web = append(p.web, webRef{id: it.ID, fetch: true, index: len(p.res.Events.Fetches) - 1})
		return
	}
	// The batch's queries, each whole: the item's query is a shortened summary of them ("…").
	s := rec.Search{Event: rec.Event{At: at}, Results: resultURLs(it.Results)}
	switch {
	case it.Action != nil && len(it.Action.Queries) > 1:
		s.Queries = append([]string(nil), it.Action.Queries...)
		s.Query = strings.Join(s.Queries, "\n")
	case it.Action != nil && len(it.Action.Queries) == 1:
		s.Query = it.Action.Queries[0]
	case it.Action != nil && it.Action.Query != "":
		s.Query = it.Action.Query
	default:
		s.Query = it.Query
	}
	s.Domains = rec.URLDomains(s.Results)
	p.res.Events.Searches = append(p.res.Events.Searches, s)
	p.web = append(p.web, webRef{id: it.ID, index: len(p.res.Events.Searches) - 1})
}

// resultURLs collects every "url" string in web search results (opaque JSON in Codex's schema),
// in order, without repeats.
func resultURLs(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	var urls []string
	seen := map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			if u, ok := x["url"].(string); ok && u != "" && !seen[u] {
				seen[u] = true
				urls = append(urls, u)
			}
			keys := make([]string, 0, len(x))
			for k := range x {
				if k != "url" {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(x[k])
			}
		}
	}
	walk(v)
	return urls
}

// finish completes the result. Items still in progress keep what was seen: a command its
// output so far, a file change its paths (it may have written), a web search its query.
func (p *parser) finish() (turn, error) {
	ids := make([]string, 0, len(p.pending))
	for id := range p.pending {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return p.pending[ids[i]].at < p.pending[ids[j]].at })
	for _, id := range ids {
		pd := p.pending[id]
		switch pd.kind {
		case "command_execution":
			c := &p.res.Events.Commands[pd.index]
			c.Output = pd.last.AggregatedOutput
			c.ExitCode = -1 // still running when the stream ended: never a success
			if pd.last.ExitCode != nil {
				c.ExitCode = *pd.last.ExitCode
			}
		case "file_change":
			p.addEdits(pd.at, pd.last)
		case "web_search":
			p.addWebSearch(pd.at, pd.last, false)
		}
	}
	p.pending = map[string]*pending{}
	common.SortByAt(p.res.Events.Edits, func(e rec.Edit) time.Duration { return e.At })
	fp := sortByAtPerm(p.res.Events.Fetches, func(e rec.Fetch) time.Duration { return e.At })
	sp := sortByAtPerm(p.res.Events.Searches, func(e rec.Search) time.Duration { return e.At })
	for i := range p.web {
		if p.web[i].fetch {
			p.web[i].index = fp[p.web[i].index]
		} else {
			p.web[i].index = sp[p.web[i].index]
		}
	}
	p.res.web = p.web
	p.res.hasUsage = p.gotUsage

	if !p.gotEnd {
		if p.lastError != "" {
			return p.res, &noEndError{p.lastError}
		}
		return p.res, ErrNoResult
	}
	if p.failed {
		return p.res, &common.TurnError{Harness: "codex", Detail: p.errDetail}
	}
	return p.res, nil
}

// noEndError is ErrNoResult with the last error the stream reported.
type noEndError struct{ last string }

func (e *noEndError) Error() string { return ErrNoResult.Error() + ": " + e.last }
func (e *noEndError) Unwrap() error { return ErrNoResult }

// sortByAtPerm sorts s by At, stably, and returns where each element went: perm[old] = new.
func sortByAtPerm[T any](s []T, at func(T) time.Duration) []int {
	idx := make([]int, len(s))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool { return at(s[idx[i]]) < at(s[idx[j]]) })
	sorted := make([]T, len(s))
	perm := make([]int, len(s))
	for newI, oldI := range idx {
		sorted[newI] = s[oldI]
		perm[oldI] = newI
	}
	copy(s, sorted)
	return perm
}

// commandLine turns Codex's command (its argv, shell-quoted and joined) into the line the agent
// wrote and its words: `/bin/bash -lc 'npm test'` is the line `npm test`.
func commandLine(cmd string) (string, []string) {
	argv := common.SplitArgs(cmd)
	if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") {
		switch path.Base(argv[0]) {
		case "bash", "sh", "zsh", "dash":
			return argv[2], common.SplitArgs(argv[2])
		}
	}
	return cmd, argv
}

// Parse parses a saved JSONL transcript of one turn, with no notes. Every event's At is zero:
// arrival times exist only while the turn runs (Session.Turn). Usage is the reported total (a
// resumed thread's includes earlier turns); CostUSD is 0.
func Parse(transcript []byte) (harness.TurnResult, error) {
	t, err := parse(transcript)
	out := t.TurnResult
	out.Usage = t.tokens()
	return out, err
}

func parse(transcript []byte) (turn, error) {
	p := newParser(nil)
	for _, l := range bytes.Split(transcript, []byte("\n")) {
		p.line(0, l)
	}
	res, err := p.finish()
	res.usage = res.totalUsage
	res.Raw = transcript
	return res, err
}
