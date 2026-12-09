package main

// The MCP tool checks on a keyed run's own tools/list answer: when the static probe, which never
// sends a credential, was asked to sign in before it could list the tools, the tools/list answer a
// keyed run got through the proxy (in its redacted record.json) is read instead, and each row says
// so.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/mcptool"
	saxpattern "github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/results"
)

// keyedSource starts every row the keyed list decides.
const keyedSource = "from the keyed run's tools/list (sax lists the tools itself through the run's proxy, which swaps the key in; the probe, which sends no credential, was asked to sign in): "

// keyedRecord is one keyed task run's record, for its tools/list answers.
type keyedRecord struct {
	dir string // the run folder, relative to the report's run folder, with forward slashes
	rec *results.Record
}

// keyedRecords keeps a mode's records when they're keyed runs (loadRuns).
func (b *builder) keepKeyed(dir string, rs []results.Run) {
	if filepath.Base(dir) != modeKeyed {
		return
	}
	for _, r := range rs {
		if r.Record == nil || r.Classification != nil || r.Record.Keyless != nil {
			continue
		}
		rel, err := filepath.Rel(filepath.Dir(dir), r.Dir)
		if err != nil {
			continue
		}
		b.keyed = append(b.keyed, keyedRecord{dir: filepath.ToSlash(rel), rec: r.Record})
	}
}

// listPage is one tools/list exchange a record holds.
type listPage struct {
	req      int    // its index in the record's requests
	first    bool   // it asked for the first page (no cursor)
	cursor   string // the cursor it sent
	tools    []json.RawMessage
	next     json.RawMessage // the result's nextCursor, as sent
	result   json.RawMessage
	size     int
	protocol string // its MCP-Protocol-Version header
}

// keyedList is the tool list one keyed run read: its pages in order, and the first page listed
// again, if it was.
type keyedList struct {
	dir      string
	pages    []listPage
	partial  string
	relisted *listPage
}

// keyedLists are the keyed runs' tool lists, and how many tools/list answers couldn't be read.
func keyedLists(recs []keyedRecord, mcpURL string) (lists []keyedList, unread int) {
	want, ok := endpoint(mcpURL)
	if !ok {
		return nil, 0
	}
	recs = slices.Clone(recs) // sorted here, never the caller's
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].dir < recs[j].dir })
	for _, kr := range recs {
		var pages []listPage
		for i, q := range kr.rec.Requests {
			p, ok, bad := listExchange(q, want)
			if bad {
				unread++
			}
			if ok {
				p.req = i
				pages = append(pages, p)
			}
		}
		if l, ok := chain(kr.dir, pages); ok {
			lists = append(lists, l)
		}
	}
	return lists, unread
}

// endpoint is a URL as listExchange compares it: scheme, canonical host and port, path ("" as
// "/") and query, exactly.
func endpoint(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	return strings.ToLower(u.Scheme) + "://" + saxpattern.CanonHost(u.Scheme, u.Host) + p + "?" + u.RawQuery, true
}

// listExchange reads one recorded request as a tools/list exchange with the MCP endpoint want: a
// POST of one JSON-RPC tools/list request, answered 2xx with that id's result holding a tools
// array. bad says it was one, answered 2xx, whose answer couldn't be read (cut at the record's
// cap, or not a JSON-RPC result). Requests a guard blocked or sax refused, the harness's own, and
// answers a fix run served from somewhere else (a candidate page or shim) are never read.
func listExchange(q results.Request, want string) (p listPage, ok, bad bool) {
	if !strings.EqualFold(q.Method, "POST") || q.Blocked != "" || q.Refused != "" || q.Harness ||
		(q.Replay != "" && q.Replay != "hit" && q.Replay != "miss") {
		return p, false, false
	}
	if got, ok := endpoint(q.URL); !ok || got != want {
		return p, false, false
	}
	msgs, batch, parsed := mcp.Parse(q.Body)
	if !parsed || batch || len(msgs) != 1 || msgs[0].Method != "tools/list" || !msgs[0].HasID() {
		return p, false, false
	}
	m := msgs[0]
	// Only a cursor and _meta: params a server may read as a filter (a narrowed list) aren't the list.
	var keys map[string]json.RawMessage
	var params struct {
		Cursor json.RawMessage `json:"cursor"`
		Meta   json.RawMessage `json:"_meta"`
	}
	if ps := bytes.TrimSpace(m.Params); len(ps) > 0 && string(ps) != "null" {
		if json.Unmarshal(ps, &keys) != nil || json.Unmarshal(ps, &params) != nil {
			return p, false, false
		}
	}
	if n := len(keys); n > 2 || n == 2 && (params.Cursor == nil || params.Meta == nil) || n == 1 && params.Cursor == nil && params.Meta == nil {
		return p, false, false
	}
	cur, meta := params.Cursor, params.Meta
	switch c := bytes.TrimSpace(cur); {
	case len(c) == 0 || string(c) == "null" || string(c) == `""`:
		p.first = true
	case c[0] == '"':
		if json.Unmarshal(c, &p.cursor) != nil {
			return p, false, false
		}
	default:
		return p, false, false
	}
	if q.Status < 200 || q.Status > 299 {
		return p, false, false
	}
	res, found := probe.RPCResult(q.RespBody, m.ID)
	var r map[string]json.RawMessage
	if !found || json.Unmarshal(res, &r) != nil || r == nil || json.Unmarshal(r["tools"], &p.tools) != nil || p.tools == nil {
		return p, false, true
	}
	p.next, p.result, p.size = r["nextCursor"], res, len(res)
	p.protocol = askedOn(q.Header, meta)
	return p, true, false
}

// askedOn is the protocol version a tools/list request was asked on as a 2026-07-28 client asks:
// one MCP-Protocol-Version header, the same version in its _meta, and no session (2026-07-28 is
// stateless). Anything else is "": a header alone never says the request was on 2026-07-28.
func askedOn(h map[string][]string, meta json.RawMessage) string {
	var hv []string
	for k, vs := range h {
		switch {
		case strings.EqualFold(k, "Mcp-Session-Id"):
			return ""
		case strings.EqualFold(k, "MCP-Protocol-Version"):
			hv = append(hv, vs...)
		}
	}
	var m map[string]json.RawMessage
	var mv string
	if len(hv) != 1 || json.Unmarshal(meta, &m) != nil || json.Unmarshal(m["io.modelcontextprotocol/protocolVersion"], &mv) != nil || mv != hv[0] {
		return ""
	}
	return hv[0]
}

// chain is the list a record's exchanges read: its first first-page answer, then each page whose
// cursor the one before named, in the record's order, within the probe's own bounds (pages,
// bytes, cursors); and a later first-page answer as the first page listed again.
func chain(dir string, pages []listPage) (keyedList, bool) {
	start := -1
	for i, p := range pages {
		if p.first {
			start = i
			break
		}
	}
	if start < 0 {
		return keyedList{}, false
	}
	l := keyedList{dir: dir, pages: []listPage{pages[start]}}
	seen, total, at := map[string]bool{}, pages[start].size, start
	for l.partial == "" {
		last := l.pages[len(l.pages)-1]
		var c string
		next := bytes.TrimSpace(last.next)
		switch {
		case len(next) == 0 || string(next) == "null":
		case next[0] != '"' || json.Unmarshal(next, &c) != nil:
			l.partial = "a nextCursor that isn't a string"
			continue
		}
		switch {
		case c == "":
		case len(c) > probe.MCPMaxCursor || strings.IndexFunc(c, unicode.IsControl) >= 0:
			l.partial = fmt.Sprintf("a cursor over %d KiB or with control characters", probe.MCPMaxCursor>>10)
		case seen[c]:
			l.partial = "the server sent a cursor again"
		case len(l.pages) >= probe.MCPMaxPages:
			l.partial = fmt.Sprintf("still more after %d pages", probe.MCPMaxPages)
		}
		if c == "" || l.partial != "" {
			break
		}
		seen[c] = true
		found := -1
		for j := at + 1; j < len(pages); j++ {
			if !pages[j].first && pages[j].cursor == c {
				found = j
				break
			}
		}
		if found < 0 {
			l.partial = fmt.Sprintf("the keyed run read %d page(s) and didn't list the rest", len(l.pages))
			break
		}
		total += pages[found].size
		if total > probe.MCPListMaxBytes {
			l.partial = fmt.Sprintf("the pages passed %d MiB", probe.MCPListMaxBytes>>20)
			break
		}
		l.pages, at = append(l.pages, pages[found]), found
	}
	for j := start + 1; j < len(pages); j++ {
		if pages[j].first {
			p := pages[j]
			l.relisted = &p
			break
		}
	}
	return l, true
}

// addKeyedTools runs the MCP tool checks on a keyed run's tools/list answer when the probe was
// asked to sign in before listing the tools and so ran none: the first whole list in folder
// order, else the first partial one. Each row says where its list came from and names its
// requests. mcp-resulttype is decided on the list's pages too when the probe's own
// server/discover confirmed 2026-07-28 (its pass on server/discover alone) and every page was
// asked on 2026-07-28: a header the agent sent alone never decides it.
func (b *builder) addKeyedTools() {
	if b.c.MCP == "" || b.probe == nil || len(b.keyed) == 0 {
		return
	}
	listing, ok := b.probeOf(checkcatalog.ListingKeyless)
	if !ok || !probe.ListingAsksSignIn(listing) {
		return
	}
	for _, r := range b.probe.Results {
		if mcpToolCheck(r.ID) {
			return // the probe read a list after all: it stands
		}
	}
	lists, unread := keyedLists(b.keyed, b.c.MCP)
	if len(lists) == 0 {
		b.keyedNone = "; no keyed run listed the tools"
		if unread > 0 {
			b.keyedNone = fmt.Sprintf("; %d tools/list answer(s) in the keyed runs couldn't be read (cut at the record's 1 MiB cap, or not a JSON-RPC result)", unread)
		}
		return
	}
	l := lists[0]
	for _, x := range lists {
		if x.partial == "" {
			l = x
			break
		}
	}
	ev := func(ps ...listPage) []string {
		var out []string
		for _, p := range ps {
			out = append(out, l.dir+"/record.json#requests["+strconv.Itoa(p.req)+"]")
		}
		return out
	}
	var raw []json.RawMessage
	for _, p := range l.pages {
		raw = append(raw, p.tools...)
	}
	info := mcptool.ListInfo{Pages: len(l.pages), Partial: l.partial, FirstPage: len(l.pages[0].tools)}
	if l.relisted != nil {
		info.Relisted = mcptool.Parse(l.relisted.tools)
	}
	b.keyedTools = map[string]probe.Result{}
	for _, res := range mcptool.Check(mcptool.Parse(raw), info) {
		r := probe.Result{ID: res.Check, Stage: "Connect", Status: string(res.Status), Hard: mcptool.Hard(res.Check),
			Summary: keyedSource + res.Summary, Details: res.Details}
		e := ev(l.pages...)
		if res.Check == mcptool.IDList {
			if l.relisted != nil {
				e = append(e, ev(*l.relisted)...)
			} else if l.partial == "" {
				r.Details = append(r.Details, "order not checked: the keyed run listed the first page once")
			}
		}
		b.keyedTools[r.ID] = r
		b.add(probeFinding(r, e))
	}
	b.keyedResultType(l, ev(l.pages...))
}

// keyedResultType decides mcp-resulttype on the keyed list's pages, replacing the probe's row,
// when the probe passed it on server/discover alone and every page was asked on 2026-07-28.
func (b *builder) keyedResultType(l keyedList, ev []string) {
	pr, ok := b.probeOf(checkcatalog.MCPResultType)
	if !ok || !probe.ResultTypeSkippedList(pr) {
		return
	}
	for _, p := range l.pages {
		if p.protocol != probe.MCPNew {
			return
		}
	}
	r := probe.Result{ID: checkcatalog.MCPResultType, Stage: "Connect", Hard: true}
	r.Status, r.Summary = probe.Pass, fmt.Sprintf("%sserver/discover's and tools/list's results say resultType \"complete\" (%d pages)", keyedSource, len(l.pages))
	if l.partial != "" {
		r.Summary += " (of a partial list: " + l.partial + ")"
	}
	for i, p := range l.pages {
		if why := probe.ResultTypeProblem(p.result); why != "" {
			r.Status = probe.Fail
			r.Summary = fmt.Sprintf("%stools/list page %d's %s, not \"complete\": the official 2.x clients refuse a %s result without it, and load no tools",
				keyedSource, i+1, why, probe.MCPNew)
			break
		}
	}
	b.keyedTools[r.ID] = r
	// One row for the check: the keyed one stands in for the probe's.
	for st, fs := range b.byStage {
		b.byStage[st] = slices.DeleteFunc(fs, func(f Finding) bool { return f.Check == checkcatalog.MCPResultType })
	}
	b.add(probeFinding(r, append(slicesOf(pr.Evidence), ev...)))
}

// slicesOf names the probe's evidence as addProbe does.
func slicesOf(ns []int) []string {
	var out []string
	for _, n := range ns {
		out = append(out, "probe.json#"+strconv.Itoa(n))
	}
	return out
}
