package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// Codex's stream says little of its web reads: a web_search item per web tool call, with the
// batch's queries but no results, and only the first find of a call. Its rollout (the session
// file, sessions/**/rollout-*.jsonl) has the rest:
//
//   - each turn starts with an event_msg task_started (payload.turn_id);
//   - the model's code-mode call, a response_item custom_tool_call (call_id, input: JavaScript
//     that calls tools.web__run({search_query: [{q}], open: [{ref_id | url}], find: [{ref_id,
//     pattern}]}) one or more times);
//   - an event_msg item_completed per web call, item {type "Extension", kind "web.search", id,
//     action}, whose id is the stream's web_search item ID;
//   - the call's response_item custom_tool_call_output (call_id, output: text blocks), where each
//     result or page read is a block: "Title (URL)", then "cite<ref>" and what
//     the agent saw, blocks separated by a line of dashes. A ref is turn<N><kind><M>: N numbers
//     the web__run calls, kind is search, news, youtube... for results and view for a page
//     opened or searched (its block says "Source: open({...})" or "Source: find({...})").
//
// enrichWeb reads that and replaces the stream's web events with fuller ones, matched by item
// ID, adding the reads the stream left out. The output's blocks are the record of what was read,
// even when the model wrapped them (JSON.stringify, Promise.allSettled's array: unwrap); the
// JavaScript only says which queries each search sent and which opens and finds came back
// empty. A ref that is a URL (Codex's refs to pages the model named) is that page, and several
// finds in one page are one read of it.

// Rollouts lets the session read Codex's rollout after each turn: copyOut copies an agent's path
// out of the sandbox (Instance.CopyOut), home is the agent's home in it ($CODEX_HOME is
// home/.codex). The sessions folder is copied to a temporary folder, read confined and removed
// (sandbox.ReadOutDir, readRollouts); what's kept is in the record, redacted with it.
func Rollouts(copyOut sandbox.Copier, home string) Option {
	return func(s *Session) { s.copyOut, s.agentHome = copyOut, home }
}

// readRollout reads the thread's rollout: through Rollouts, else from CodexHome.
func (s *Session) readRollout(ctx context.Context) ([]byte, error) {
	if s.copyOut != nil {
		var b []byte
		err := sandbox.ReadOutDir(ctx, s.copyOut, strings.TrimSuffix(s.agentHome, "/")+"/.codex/sessions", func(dir string) error {
			var err error
			b, err = readRollouts(dir, s.id)
			return err
		})
		return b, err
	}
	if s.home != "" {
		return readRollouts(s.home+"/sessions", s.id)
	}
	return nil, nil
}

// rolloutLine is one line of a rollout: only the fields sax reads.
type rolloutLine struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type   string `json:"type"`
		TurnID string `json:"turn_id"`
		CallID string `json:"call_id"`
		Name   string `json:"name"`
		Input  string `json:"input"`
		Output []struct {
			Text string `json:"text"`
		} `json:"output"`
		Item *struct {
			Type   string `json:"type"`
			Kind   string `json:"kind"`
			ID     string `json:"id"`
			Action *struct {
				Type    string   `json:"type"`
				Queries []string `json:"queries"`
				Query   *string  `json:"query"`
				Pattern string   `json:"pattern"`
			} `json:"action"`
		} `json:"item"`
	} `json:"payload"`
}

// webCall is one code-mode call that used the web tool, as the turn's rollout has it.
type webCall struct {
	at     time.Duration // since the turn's start
	runs   []webRun      // its web__run calls, in its code's order
	items  []extItem     // the stream's items made during it
	blocks []block       // its output's blocks
}

type extItem struct {
	id      string
	search  bool
	queries []string // a search's, as Codex's item has them
	pattern string   // a find's
}

// webRun is one tools.web__run({...}) call in a code-mode call's input.
type webRun struct {
	queries []string
	opens   []webTarget
	finds   []webTarget
}

type webTarget struct{ refID, url, pattern string }

// block is a result or page in a web call's output.
type block struct {
	ref     string // turn0search3, turn1view0...
	n       int    // the ref's N: which web__run made it
	view    bool
	title   string
	url     string
	excerpt string
	source  string    // a view's: "open" or "find"
	target  webTarget // a view's: what it was opened or searched by
}

// rolloutTurns splits a rollout into turns by their task_started items, returning each line's
// turn ID ("" before the first) and the turns' start times, by ID.
func rolloutTurns(lines []rolloutLine) ([]string, map[string]time.Time) {
	ids := make([]string, len(lines))
	starts := map[string]time.Time{}
	cur := ""
	for i, l := range lines {
		if l.Type == "event_msg" && l.Payload.Type == "task_started" && l.Payload.TurnID != "" {
			cur = l.Payload.TurnID
			if t, err := time.Parse(time.RFC3339Nano, l.Timestamp); err == nil {
				starts[cur] = t
			}
		}
		ids[i] = cur
	}
	return ids, starts
}

// rolloutWeb reads the web calls of the turns in b not in seen (a resumed thread's rollout holds
// its earlier turns too), marking them seen.
func rolloutWeb(b []byte, seen map[string]bool) []webCall {
	var lines []rolloutLine
	for _, raw := range bytes.Split(b, []byte("\n")) {
		var l rolloutLine
		if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &l) != nil {
			continue
		}
		lines = append(lines, l)
	}
	turnOf, starts := rolloutTurns(lines)
	var calls []webCall
	open := map[string]int{} // call ID → index in calls, until its output
	last := -1               // the latest web call still open
	newTurns := map[string]bool{}
	for i, l := range lines {
		t := turnOf[i]
		if t == "" || seen[t] {
			continue
		}
		newTurns[t] = true
		p := l.Payload
		switch {
		case l.Type == "response_item" && p.Type == "custom_tool_call" && strings.Contains(p.Input, "web__run"):
			var at time.Duration
			if ts, err := time.Parse(time.RFC3339Nano, l.Timestamp); err == nil && !starts[t].IsZero() {
				at = max(ts.Sub(starts[t]), 0)
			}
			calls = append(calls, webCall{at: at, runs: webRuns(p.Input)})
			open[p.CallID] = len(calls) - 1
			last = len(calls) - 1
		case l.Type == "event_msg" && p.Type == "item_completed" && p.Item != nil && p.Item.Type == "Extension" && p.Item.Kind == "web.search":
			it := extItem{id: p.Item.ID, search: p.Item.Action == nil || p.Item.Action.Type == "search"}
			if a := p.Item.Action; a != nil {
				it.queries, it.pattern = a.Queries, a.Pattern
				if len(it.queries) == 0 && a.Query != nil && *a.Query != "" {
					it.queries = []string{*a.Query}
				}
			}
			ci := owner(calls, open, last, it)
			if ci < 0 {
				continue
			}
			calls[ci].items = append(calls[ci].items, it)
		case l.Type == "response_item" && p.Type == "custom_tool_call_output":
			ci, ok := open[p.CallID]
			if !ok {
				continue
			}
			delete(open, p.CallID)
			var text strings.Builder
			for _, o := range p.Output {
				text.WriteString(o.Text)
				text.WriteString("\n")
			}
			calls[ci].blocks = blocks(text.String())
			if last == ci {
				last = -1
				for _, j := range open {
					last = max(last, j)
				}
			}
		}
	}
	for t := range newTurns {
		seen[t] = true
	}
	return calls
}

// owner is the open call an item was made during: the earliest whose code sent the item's
// queries or find, else the latest open one (calls can overlap; the item names no call).
func owner(calls []webCall, open map[string]int, last int, it extItem) int {
	idx := make([]int, 0, len(open))
	for _, ci := range open {
		idx = append(idx, ci)
	}
	sort.Ints(idx)
	for _, ci := range idx {
		for _, r := range calls[ci].runs {
			if (it.search && len(it.queries) > 0 && slices.Equal(r.queries, it.queries)) ||
				(!it.search && it.pattern != "" && slices.ContainsFunc(r.finds, func(t webTarget) bool { return t.pattern == it.pattern })) {
				return ci
			}
		}
	}
	return last
}

var (
	webRunRE = regexp.MustCompile(`web__run\s*\(`)
	citeRE   = regexp.MustCompile("cite(turn(\\d+)([a-z]+)\\d+)")
	sourceRE = regexp.MustCompile(`Source:\s*(open|find)\((\{[^\n]*?\})\)`)
	headerRE = regexp.MustCompile(`^(.*?)\s*\((https?://[^\s;()]+)(?:\s*;[^()]*)?\)\s*$`)
	// valueRE is what precedes a block's title when the model wrapped the output in JSON
	// (Promise.allSettled's {"status":"fulfilled","value":"Title (URL)…).
	valueRE = regexp.MustCompile(`^.*"value"\s*:\s*"`)
	// escapedCiteRE finds a cite after an escaped newline: the output is a JSON string (the model
	// called JSON.stringify), perhaps inside another.
	escapedCiteRE = regexp.MustCompile(`\\n[^\n]{0,3}?cite[^\n]{0,2}?turn\d+[a-z]+\d+`)
	dashesRE      = regexp.MustCompile(`(?m)^-{20,}$`)
	// jsFieldRE is a field of a JavaScript object literal, its value a string in double quotes,
	// single quotes or backticks (a template with no ${…} in it): the value is the first group
	// that matched (jsField).
	jsFieldRE = func(name string) *regexp.Regexp {
		return regexp.MustCompile(`(?:\b` + name + `|"` + name + `"|'` + name + `')\s*:\s*(?:"((?:[^"\\]|\\.)*)"|'((?:[^'\\]|\\.)*)'|` + "`" + `((?:[^` + "`" + `\\$]|\\.|\$[^{])*)` + "`" + `)`)
	}
	qRE       = jsFieldRE("q")
	refIDRE   = jsFieldRE("ref_id")
	urlRE     = jsFieldRE("url")
	patternRE = jsFieldRE("pattern")
)

// webRuns reads the web__run calls in a code-mode call's JavaScript: their queries, the pages they
// open and the finds in pages. It's a reader of object literals, not a JavaScript parser.
func webRuns(js string) []webRun {
	var out []webRun
	for _, loc := range webRunRE.FindAllStringIndex(js, -1) {
		obj := balanced(js[loc[1]:], '{', '}')
		if obj == "" {
			continue
		}
		var r webRun
		for _, el := range elements(field(obj, "search_query")) {
			if m := qRE.FindStringSubmatch(el); m != nil {
				r.queries = append(r.queries, jsField(m))
			}
		}
		for _, el := range elements(field(obj, "open")) {
			r.opens = append(r.opens, target(el))
		}
		for _, el := range elements(field(obj, "find")) {
			r.finds = append(r.finds, target(el))
		}
		out = append(out, r)
	}
	return out
}

func target(el string) webTarget {
	var t webTarget
	if m := refIDRE.FindStringSubmatch(el); m != nil {
		t.refID = jsField(m)
	}
	if m := urlRE.FindStringSubmatch(el); m != nil {
		t.url = jsField(m)
	}
	if m := patternRE.FindStringSubmatch(el); m != nil {
		t.pattern = jsField(m)
	}
	return t
}

// fieldREs are field's patterns, one for each key it reads, compiled once.
var fieldREs = map[string]*regexp.Regexp{}

func init() {
	for _, key := range []string{"search_query", "open", "find"} {
		fieldREs[key] = regexp.MustCompile(`(?:\b` + key + `|"` + key + `")\s*:\s*\[`)
	}
}

// field is the array literal of an object literal's key (quoted or not), "" if it has none. key
// is one of fieldREs'.
func field(obj, key string) string {
	loc := fieldREs[key].FindStringIndex(obj)
	if loc == nil {
		return ""
	}
	return balanced(obj[loc[1]-1:], '[', ']')
}

// elements are the object literals in an array literal.
func elements(arr string) []string {
	var out []string
	for i := 0; i < len(arr); i++ {
		if arr[i] == '{' {
			el := balanced(arr[i:], '{', '}')
			if el == "" {
				break
			}
			out = append(out, el)
			i += len(el) - 1
		}
	}
	return out
}

// balanced is the text from s's first open to its matching close, skipping strings; "" if
// unbalanced.
func balanced(s string, open, close byte) string {
	start := strings.IndexByte(s, open)
	if start < 0 {
		return ""
	}
	depth := 0
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'' || c == '`':
			quote = c
		case c == open:
			depth++
		case c == close:
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	return ""
}

// jsField is a jsFieldRE match's value, its quotes' escapes undone: a double-quoted string as
// JSON's, a single-quoted one with \' read as ', a template's \` and \\ as themselves.
func jsField(m []string) string {
	switch {
	case m[1] != "" || (m[2] == "" && m[3] == ""):
		return jsString(m[1])
	case m[2] != "":
		return jsString(strings.ReplaceAll(strings.ReplaceAll(m[2], `\'`, `'`), `"`, `\"`))
	}
	return strings.NewReplacer("\\`", "`", `\\`, `\`, `\$`, `$`).Replace(m[3])
}

// jsString unquotes a double-quoted JavaScript string's contents, or returns them as written.
func jsString(s string) string {
	if u, err := strconv.Unquote(`"` + s + `"`); err == nil {
		return u
	}
	return s
}

// excerptCap caps a hit's excerpt, in bytes: a search returns a score of them.
const excerptCap = 1 << 10

// unwrap undoes the JSON a model wrapped its output in (JSON.stringify, an array of
// Promise.allSettled results), as many times as it was wrapped, so the blocks are text again. A
// wrapped output may be cut (the model's .slice), so it's unescaped leniently, not parsed.
func unwrap(text string) string {
	for i := 0; i < 4 && escapedCiteRE.MatchString(text); i++ {
		text = unescapeJSON(text)
	}
	return text
}

// unescapeJSON replaces JSON string escapes (\n, \", \\, \uXXXX…) with what they stand for, once.
func unescapeJSON(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'b', 'f':
		case 'u':
			if i+4 < len(s) {
				if n, err := strconv.ParseUint(s[i+1:i+5], 16, 32); err == nil {
					r := rune(n)
					i += 4
					// A surrogate pair is one character.
					if utf16.IsSurrogate(r) && i+6 < len(s) && s[i+1] == '\\' && s[i+2] == 'u' {
						if n2, err := strconv.ParseUint(s[i+3:i+7], 16, 32); err == nil {
							if d := utf16.DecodeRune(r, rune(n2)); d != unicode.ReplacementChar {
								r = d
								i += 6
							}
						}
					}
					b.WriteRune(r)
					continue
				}
			}
			b.WriteString(`\u`)
		default: // \" \\ \/ and anything else: the character itself
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// blocks reads a web call's output into its results and pages.
func blocks(text string) []block {
	text = unwrap(text)
	var out []block
	for _, part := range dashesRE.Split(text, -1) {
		loc := citeRE.FindStringSubmatchIndex(part)
		if loc == nil {
			continue
		}
		b := block{ref: part[loc[2]:loc[3]], view: part[loc[6]:loc[7]] == "view"}
		b.n, _ = strconv.Atoi(part[loc[4]:loc[5]])
		// The header is the last line before the cite.
		before := strings.TrimRight(part[:loc[0]], "\n")
		if i := strings.LastIndexByte(before, '\n'); i >= 0 {
			before = before[i+1:]
		}
		if m := headerRE.FindStringSubmatch(before); m != nil {
			b.title, b.url = strings.TrimSpace(strings.TrimLeft(valueRE.ReplaceAllString(m[1], ""), `["`)), m[2]
		}
		rest := strings.TrimSpace(part[loc[1]:])
		if m := sourceRE.FindStringSubmatch(rest); m != nil && b.view {
			b.source = m[1]
			var t struct {
				RefID   string `json:"ref_id"`
				URL     string `json:"url"`
				Pattern string `json:"pattern"`
			}
			_ = json.Unmarshal([]byte(m[2]), &t)
			b.target = webTarget{refID: t.RefID, url: t.URL, pattern: t.Pattern}
		}
		b.excerpt = rec.Cap(rest, excerptCap)
		out = append(out, b)
	}
	return out
}

// webEvent is an event the rollout makes, with the stream item it stands for ("" for a read the
// stream left out). find marks a page read by a find in it.
type webEvent struct {
	item   string
	search *rec.Search
	fetch  *rec.Fetch
	find   bool
}

// pageOf is a page's URL without its fragment and a trailing slash, so finds in one page match.
func pageOf(u string) string {
	u, _, _ = strings.Cut(u, "#")
	if p, err := url.Parse(u); err == nil && p.RawQuery == "" {
		return strings.TrimSuffix(u, "/")
	}
	return u
}

// isURL reports whether a ref is a page's URL, as Codex's refs to pages it was given are.
func isURL(s string) bool { return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") }

// events turns a turn's web call into searches and page reads, resolving refs through refs (kept
// across the session's turns) and adding what the call's output names to it. The output's
// blocks are what was read; the model's JavaScript only says which queries a search sent and
// which reads came back with nothing.
func (c webCall) events(refs map[string]string) []webEvent {
	for _, b := range c.blocks {
		if b.url != "" {
			refs[b.ref] = b.url
		}
	}
	resolve := func(t webTarget) string {
		switch {
		case t.url != "":
			return t.url
		case isURL(t.refID):
			return t.refID
		case t.refID != "":
			return refs[t.refID]
		}
		return ""
	}
	// Each web__run's output blocks share its N.
	var ns []int
	byN := map[int][]block{}
	for _, b := range c.blocks {
		if _, ok := byN[b.n]; !ok {
			ns = append(ns, b.n)
		}
		byN[b.n] = append(byN[b.n], b)
	}
	sort.Ints(ns)
	ev := rec.Event{At: c.at}
	var out []webEvent
	search := func(queries []string, bs []block) {
		s := &rec.Search{Event: ev}
		if len(queries) > 1 {
			s.Queries = queries
		}
		s.Query = strings.Join(queries, "\n")
		for _, b := range bs {
			if b.view || b.url == "" {
				continue
			}
			s.Hits = append(s.Hits, rec.SearchHit{URL: b.url, Title: b.title, Excerpt: b.excerpt})
			if !contains(s.Results, b.url) {
				s.Results = append(s.Results, b.url)
			}
		}
		if len(queries) == 0 && len(s.Results) == 0 {
			return
		}
		s.Domains = rec.URLDomains(s.Results)
		out = append(out, webEvent{search: s})
	}
	switch {
	case len(c.runs) == 1:
		search(c.runs[0].queries, c.blocks)
	case len(ns) > 0 && ns[len(ns)-1]-ns[0]+1 == len(c.runs):
		// The Ns span exactly the runs (Ns count web__run calls across the session): run i is
		// N ns[0]+i, whichever returned nothing.
		for i, r := range c.runs {
			search(r.queries, byN[ns[0]+i])
		}
	default:
		// A run that returned nothing leaves a gap the Ns can't place: result blocks pair, in
		// order, with the runs that searched (an open-only run makes no results), never with
		// a run before theirs.
		var qruns []webRun
		for _, r := range c.runs {
			if len(r.queries) > 0 {
				qruns = append(qruns, r)
			}
		}
		var sns []int
		for _, n := range ns {
			for _, b := range byN[n] {
				if !b.view {
					sns = append(sns, n)
					break
				}
			}
		}
		for i := 0; i < max(len(qruns), len(sns)); i++ {
			var q []string
			var bs []block
			if i < len(qruns) {
				q = qruns[i].queries
			}
			if i < len(sns) {
				bs = byN[sns[i]]
			}
			search(q, bs)
		}
	}
	// Pages: each view block, matched to the open or find the code asked for where it can be;
	// an open or find with no block is a read sax couldn't see, under the page its reference names.
	used := map[int]bool{}
	page := func(b block) *rec.Fetch {
		f := &rec.Fetch{Event: ev, URL: b.url, Title: b.title, Status: 200}
		if f.URL == "" {
			f.URL = resolve(b.target)
		}
		return f
	}
	for _, r := range c.runs {
		for _, kt := range append(kinded("open", r.opens), kinded("find", r.finds)...) {
			kind, t := kt.kind, kt.t
			j := -1
			for k, b := range c.blocks {
				if !used[k] && b.view && b.source == kind && b.target.refID == t.refID && b.target.url == t.url &&
					(kind == "open" || b.target.pattern == t.pattern) {
					j = k
					break
				}
			}
			if j >= 0 {
				used[j] = true
				out = append(out, webEvent{fetch: page(c.blocks[j]), find: kind == "find"})
				continue
			}
			f := &rec.Fetch{Event: ev, URL: resolve(t)}
			if f.URL == "" {
				f.Note = fmt.Sprintf("Codex's %s by the reference %q, which sax couldn't resolve to a page", kind, t.refID)
			} else {
				f.Note = fmt.Sprintf("Codex's %s returned nothing sax could read; the page is its reference's", kind)
			}
			out = append(out, webEvent{fetch: f, find: kind == "find"})
		}
	}
	for j, b := range c.blocks {
		if b.view && !used[j] {
			out = append(out, webEvent{fetch: page(b), find: b.source == "find"})
		}
	}
	// The stream's items stand for the call's events of their kind: the one with the item's
	// queries, else the first unclaimed.
	claimed := make([]bool, len(out))
	for _, it := range c.items {
		j := -1
		for k, e := range out {
			if claimed[k] || (e.search != nil) != it.search {
				continue
			}
			if e.search != nil && len(it.queries) > 0 && e.search.Query == strings.Join(it.queries, "\n") {
				j = k
				break
			}
			if j < 0 {
				j = k
			}
		}
		if j < 0 {
			continue
		}
		claimed[j] = true
		out[j].item = it.id
		if e := out[j]; e.search != nil && len(it.queries) > 0 {
			// The item's queries are structured; the code's were read from JavaScript.
			e.search.Queries, e.search.Query = nil, strings.Join(it.queries, "\n")
			if len(it.queries) > 1 {
				e.search.Queries = it.queries
			}
		}
	}
	return out
}

type kindTarget struct {
	kind string
	t    webTarget
}

func kinded(kind string, ts []webTarget) []kindTarget {
	out := make([]kindTarget, len(ts))
	for i, t := range ts {
		out[i] = kindTarget{kind, t}
	}
	return out
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// enrichWeb replaces the turn's web events from the stream with the rollout's: an event the
// rollout matched to a stream item by ID takes that item's place (and its time), and a read the
// stream left out is added. Stream items the rollout doesn't have stay as they were.
func enrichWeb(tr *turn, calls []webCall, refs map[string]string) {
	byItem := map[string]webRef{}
	for _, w := range tr.web {
		if w.id != "" {
			byItem[w.id] = w
		}
	}
	ev := &tr.Events
	read := map[string]bool{} // pages the turn read, for finds in them
	drop := map[int]bool{}    // stream fetches standing for a repeated find
	for _, c := range calls {
		evs := c.events(refs)
		// Several finds in one page are one read of it: a find in a page the turn already read
		// adds nothing (and the stream's item for it goes).
		kept := evs[:0]
		for _, e := range evs {
			if e.fetch != nil && e.fetch.URL != "" {
				k := pageOf(e.fetch.URL)
				if e.find && read[k] {
					if w, ok := byItem[e.item]; ok && e.item != "" && w.fetch {
						drop[w.index] = true
					}
					continue
				}
				read[k] = true
			}
			kept = append(kept, e)
		}
		evs = kept
		// A call's time is its matched item's, where it has one.
		at, timed := c.at, false
		for _, e := range evs {
			if w, ok := byItem[e.item]; ok && e.item != "" {
				if w.fetch {
					at = ev.Fetches[w.index].At
				} else {
					at = ev.Searches[w.index].At
				}
				timed = true
				break
			}
		}
		for _, e := range evs {
			w, ok := byItem[e.item]
			if e.item == "" || !ok {
				ok = false
			}
			switch {
			case e.search != nil && ok && !w.fetch:
				e.search.At = ev.Searches[w.index].At
				ev.Searches[w.index] = *e.search
			case e.fetch != nil && ok && w.fetch:
				e.fetch.At = ev.Fetches[w.index].At
				if e.fetch.Status == 0 {
					// The stream saw the read complete, though its output didn't show it.
					e.fetch.Status = ev.Fetches[w.index].Status
				}
				ev.Fetches[w.index] = *e.fetch
			case e.search != nil:
				if timed {
					e.search.At = at
				}
				ev.Searches = append(ev.Searches, *e.search)
			default:
				if timed {
					e.fetch.At = at
				}
				ev.Fetches = append(ev.Fetches, *e.fetch)
			}
		}
	}
	if len(drop) > 0 {
		fs := ev.Fetches[:0]
		for i, f := range ev.Fetches {
			if !drop[i] {
				fs = append(fs, f)
			}
		}
		ev.Fetches = fs
	}
	common.SortByAt(ev.Searches, func(e rec.Search) time.Duration { return e.At })
	common.SortByAt(ev.Fetches, func(e rec.Fetch) time.Duration { return e.At })
}
