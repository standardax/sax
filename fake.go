package sax

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// Fake is a hand-built record, starting from the case's Repo after Prepare, with nothing else.
//
// Events go in the turn "start" (under saxtest.Drive, the turn being played) unless FakeEvent.Turn
// says otherwise. Each turn spans an hour
// (the first from 0h, the next from 1h, in order of first mention) and events in a turn are a
// second apart, in the order they were added; FakeEvent.At sets a time explicitly.
type Fake struct {
	r       rec.Record
	ws      *memFS
	home    *memFS
	start   wsFS
	secrets []string
	execs   []fakeExec

	turns     []string        // in order of first mention; "start" first
	mentioned map[string]bool // turns that happened
	replies   map[string]string
	replyAt   map[string]time.Duration // when a turn ended, if set
	asks      map[string]bool          // turns that are Ask turns
	seq       map[string]int
	cur       string // the turn new events go in, while saxtest.Drive plays ("" for "start")

	// traced: a synthesized process read what only a process trace holds, so the record gets a
	// complete trace of its top-level commands (traceCommands), with procs' details by command.
	traced bool
	procs  map[int]fakeProc
}

const fakeTurnSpan = time.Hour

func newFake(repo string) *Fake {
	var base wsFS
	if repo != "" {
		base = &dirFS{root: repo}
	}
	f := &Fake{
		ws:        newMemFS(base),
		home:      newMemFS(nil),
		start:     base,
		turns:     []string{"start"},
		mentioned: map[string]bool{},
		replies:   map[string]string{},
		replyAt:   map[string]time.Duration{},
		asks:      map[string]bool{},
		seq:       map[string]int{},
	}
	f.r.Started = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f.r.RunID = "ax-fake-run"
	f.r.RunDate = FakeRunDate
	return f
}

// FakeRunDate is a Fake's run date (Record.RunDate) until Fake.RunDate sets another: fixed, so a
// check that compares with the run's date judges a Fake the same any day.
const FakeRunDate = "2026-01-01"

// RunDate sets the run's date (YYYY-MM-DD, UTC), for a check that compares with it. It panics on
// anything that isn't such a date.
func (f *Fake) RunDate(date string) {
	if !rec.IsDate(date) {
		panic(fmt.Sprintf("sax: Fake.RunDate(%q): want a date as YYYY-MM-DD", date))
	}
	f.r.RunDate = date
}

// clone copies the fake, so synthesis can try one side of an Or and go back.
func (f *Fake) clone() *Fake {
	c := *f
	r := &c.r
	r.Vars, r.State = maps.Clone(r.Vars), maps.Clone(r.State)
	r.Turns = slices.Clone(r.Turns)
	r.Requests, r.ToolCalls, r.Commands = slices.Clone(r.Requests), slices.Clone(r.ToolCalls), slices.Clone(r.Commands)
	for i := range r.Requests {
		r.Requests[i].Frames = slices.Clone(r.Requests[i].Frames)
	}
	r.Edits, r.Fetches, r.Searches = slices.Clone(r.Edits), slices.Clone(r.Fetches), slices.Clone(r.Searches)
	r.Skills, r.Reads, r.Rejected = slices.Clone(r.Skills), slices.Clone(r.Reads), slices.Clone(r.Rejected)
	r.UnrecognizedSecrets = slices.Clone(r.UnrecognizedSecrets)
	r.Narrations = slices.Clone(r.Narrations)
	r.Lookups = slices.Clone(r.Lookups)
	r.CustomPrices = slices.Clone(r.CustomPrices)
	r.Emails, r.Person = slices.Clone(r.Emails), slices.Clone(r.Person)
	r.Placeholders, r.Issued, r.PrefixUnfit = maps.Clone(r.Placeholders), slices.Clone(r.Issued), slices.Clone(r.PrefixUnfit)
	if r.Keyless != nil {
		k := *r.Keyless
		k.Credentials = slices.Clone(k.Credentials)
		r.Keyless = &k
	}
	r.Inboxes, r.Preflight, r.Failures = maps.Clone(r.Inboxes), slices.Clone(r.Preflight), slices.Clone(r.Failures)
	r.Graded = maps.Clone(r.Graded)
	for name, g := range r.Graded {
		g.Requests = slices.Clone(g.Requests)
		r.Graded[name] = g
	}
	if r.Exercise != nil {
		e := *r.Exercise
		e.Requests, e.Answers, e.Log = slices.Clone(e.Requests), slices.Clone(e.Answers), slices.Clone(e.Log)
		r.Exercise = &e
	}
	r.Verify = maps.Clone(r.Verify)
	for name, qs := range r.Verify {
		r.Verify[name] = slices.Clone(qs)
	}
	r.Handovers = slices.Clone(r.Handovers)
	r.Given = slices.Clone(r.Given)
	r.Omitted, r.Candidates = slices.Clone(r.Omitted), slices.Clone(r.Candidates)
	c.ws, c.home = f.ws.clone(), f.home.clone()
	c.secrets, c.execs = slices.Clone(f.secrets), slices.Clone(f.execs)
	c.turns = slices.Clone(f.turns)
	c.mentioned, c.replies, c.replyAt, c.seq = maps.Clone(f.mentioned), maps.Clone(f.replies), maps.Clone(f.replyAt), maps.Clone(f.seq)
	c.asks = maps.Clone(f.asks)
	c.procs = maps.Clone(f.procs)
	return &c
}

func (f *Fake) turnIndex(name string) int {
	for i, t := range f.turns {
		if t == name {
			return i
		}
	}
	f.turns = append(f.turns, name)
	return len(f.turns) - 1
}

func (f *Fake) mention(name string) {
	f.turnIndex(name)
	f.mentioned[name] = true
}

func (f *Fake) turnStart(name string) time.Duration {
	return time.Duration(f.turnIndex(name)) * fakeTurnSpan
}

// nextAt is the next default time in a turn.
func (f *Fake) nextAt(turn string) time.Duration {
	f.seq[turn]++
	return f.turnStart(turn) + time.Duration(f.seq[turn])*time.Second
}

func (f *Fake) newEvent(kind string, i int) *FakeEvent {
	e := &FakeEvent{f: f, kind: kind, i: i}
	ev := e.ev()
	turn := f.cur
	if turn == "" {
		turn = "start"
	}
	ev.Turn = turn
	f.mention(turn)
	ev.At = f.nextAt(turn)
	return e
}

func sniffType(body string) string {
	t := strings.TrimSpace(body)
	if t == "" {
		return ""
	}
	if json.Valid([]byte(t)) {
		return "application/json"
	}
	if query.LooksLikeForm(t) {
		return "application/x-www-form-urlencoded"
	}
	return "text/plain"
}

func hdr(ct string) map[string][]string {
	if ct == "" {
		return map[string][]string{}
	}
	return map[string][]string{"Content-Type": {ct}}
}

// Request adds an HTTP request made by the agent's processes, with its status and body (the
// content type is guessed: JSON, form, or text; set it with Header). A URL without a scheme
// ("api.example.com/orders") is taken as https.
func (f *Fake) Request(method, rawURL string, status int, body string) *FakeEvent {
	if !strings.Contains(rawURL, "://") {
		rawURL = "https://" + strings.TrimPrefix(rawURL, "//")
	}
	f.r.Requests = append(f.r.Requests, rec.Request{
		Event:  rec.Event{Source: string(FromShell)},
		Method: strings.ToUpper(method), URL: rawURL, Status: status, Body: []byte(body), Header: hdr(sniffType(body)),
		RespHeader: map[string][]string{},
	})
	return f.newEvent("request", len(f.r.Requests)-1)
}

// ToolCall adds an MCP tool call with its JSON arguments and result.
func (f *Fake) ToolCall(server, tool, args, result string) *FakeEvent {
	f.r.ToolCalls = append(f.r.ToolCalls, rec.ToolCall{Event: rec.Event{Source: string(FromHarness)},
		Server: server, Tool: tool, Args: []byte(args), Result: []byte(result)})
	return f.newEvent("tool_call", len(f.r.ToolCalls)-1)
}

// Command adds a command the agent ran itself.
func (f *Fake) Command(line string, exit int, output string) *FakeEvent {
	f.r.Commands = append(f.r.Commands, rec.Command{Event: rec.Event{Source: string(FromShell)},
		ID: len(f.r.Commands) + 1, TopLevel: true, Argv: splitCommandLine(line), Line: line, ExitCode: exit, Output: output})
	return f.newEvent("command", len(f.r.Commands)-1)
}

// Edit writes a file in the workspace, as the agent's edit tool.
func (f *Fake) Edit(path, content string) *FakeEvent {
	op := "create"
	if _, ok := f.ws.read(path); ok {
		op = "modify"
	}
	f.ws.write(path, []byte(content))
	f.r.Edits = append(f.r.Edits, rec.Edit{Event: rec.Event{Source: string(FromHarness)}, Path: path, Op: op})
	return f.newEvent("edit", len(f.r.Edits)-1)
}

// Delete deletes a file of the workspace, as the agent's edit tool (an edit whose Op is "delete"):
// a file of the case's Repo becomes one Files.Deleted keeps.
func (f *Fake) Delete(path string) *FakeEvent {
	f.ws.remove(path)
	f.r.Edits = append(f.r.Edits, rec.Edit{Event: rec.Event{Source: string(FromHarness)}, Path: path, Op: "delete"})
	return f.newEvent("edit", len(f.r.Edits)-1)
}

// Fetch adds a page the agent's fetch tool read, with its status.
func (f *Fake) Fetch(rawURL string, status int) *FakeEvent {
	f.r.Fetches = append(f.r.Fetches, rec.Fetch{Event: rec.Event{Source: string(FromHarness)}, URL: rawURL, Status: status})
	return f.newEvent("fetch", len(f.r.Fetches)-1)
}

// Search adds a web search with its result URLs.
func (f *Fake) Search(query string, results ...string) *FakeEvent {
	f.r.Searches = append(f.r.Searches, rec.Search{Event: rec.Event{Source: string(FromHarness)}, Query: query, Results: results})
	return f.newEvent("search", len(f.r.Searches)-1)
}

// Skill adds an agent skill the harness loaded, by name.
func (f *Fake) Skill(name string) *FakeEvent {
	f.r.Skills = append(f.r.Skills, rec.Skill{Event: rec.Event{Source: string(FromHarness)}, Name: name})
	return f.newEvent("skill", len(f.r.Skills)-1)
}

// Read adds a file the harness's read tool read.
func (f *Fake) Read(path string) *FakeEvent {
	f.r.Reads = append(f.r.Reads, rec.Read{Event: rec.Event{Source: string(FromHarness)}, Path: path})
	return f.newEvent("read", len(f.r.Reads)-1)
}

// Email adds an email received at an inbox.
func (f *Fake) Email(inbox, from, subject, text string) *FakeEvent {
	if f.r.Inboxes == nil {
		f.r.Inboxes = map[string]string{}
	}
	addr, ok := f.r.Inboxes[inbox]
	if !ok {
		addr = standInInbox(inbox)
		f.r.Inboxes[inbox] = addr
	}
	f.r.Emails = append(f.r.Emails, rec.Email{Inbox: inbox, From: from, To: []string{addr}, Subject: subject, Text: text,
		Header: map[string][]string{}})
	return f.newEvent("email", len(f.r.Emails)-1)
}

// Reply sets a turn's reply; the turn happened.
func (f *Fake) Reply(turn, text string) {
	f.mention(turn)
	f.replies[turn] = text
}

// Ask makes turn an Ask turn (Session.Ask) with the agent's reply: the turn happened, and
// Record.Replies leaves it out, as it leaves out a run's Ask turns.
func (f *Fake) Ask(turn, reply string) {
	f.Reply(turn, reply)
	f.asks[turn] = true
}

// Placeholder sets the placeholder the agent got for c's part (Record.Placeholder), as a run
// records it: what checks.FirstRequests, KeylessOutcome and KeyInFiles look for.
func (f *Fake) Placeholder(c Credential, part, value string) {
	if f.r.Placeholders == nil {
		f.r.Placeholders = map[string]string{}
	}
	f.r.Placeholders[c.Name+"/"+part] = value
}

// Keyless makes the run keyless (Record.Keyless, sax run -keyless) for creds: the agent held
// their placeholders, which the proxy never swapped. With no creds the run is keyless all the
// same.
func (f *Fake) Keyless(creds ...Credential) {
	if f.r.Keyless == nil {
		f.r.Keyless = &rec.Keyless{}
	}
	for _, c := range creds {
		if !slices.Contains(f.r.Keyless.Credentials, c.Name) {
			f.r.Keyless.Credentials = append(f.r.Keyless.Credentials, c.Name)
		}
	}
}

func checkList(checks map[string]bool) []rec.Check {
	names := make([]string, 0, len(checks))
	for n := range checks {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]rec.Check, len(names))
	for i, n := range names {
		out[i] = rec.Check{Name: n, OK: checks[n]}
	}
	return out
}

// Graded records a Grade result.
func (f *Fake) Graded(name string, exit int, checks map[string]bool) {
	if f.r.Graded == nil {
		f.r.Graded = map[string]rec.GradeResult{}
	}
	f.r.Graded[name] = rec.GradeResult{ExitCode: exit, Checks: checkList(checks), Requests: f.r.Graded[name].Requests}
}

// GradeRequest adds an HTTP request made by the grading command name, for
// Record.Graded(name).Requests() (Source FromGrade; the content type is guessed as Request
// guesses it). A result Graded hasn't recorded yet is recorded passed, with no checks.
func (f *Fake) GradeRequest(name, method, rawURL string, status int, body string) *FakeEvent {
	if f.r.Graded == nil {
		f.r.Graded = map[string]rec.GradeResult{}
	}
	g := f.r.Graded[name]
	g.Requests = append(g.Requests, rec.Request{
		Event:  rec.Event{Source: string(FromGrade)},
		Method: strings.ToUpper(method), URL: rawURL, Status: status, Body: []byte(body), Header: hdr(sniffType(body)),
		RespHeader: map[string][]string{},
	})
	f.r.Graded[name] = g
	return &FakeEvent{f: f, kind: "grade_request", grade: name, i: len(g.Requests) - 1}
}

// ExecResult is what Record.Exec returns for commands starting with prefix (argv joined with
// spaces).
func (f *Fake) ExecResult(prefix string, exit int, stdout string, checks map[string]bool) {
	f.execs = append([]fakeExec{{prefix: prefix, res: ExecResult{ExitCode: exit, Stdout: stdout, checks: checkList(checks)}}}, f.execs...)
}

// State sets a value as Reset's Setup.Set would.
func (f *Fake) State(key, value string) {
	if f.r.State == nil {
		f.r.State = map[string]string{}
	}
	f.r.State[key] = value
}

// Var sets a wording Var, as Start's Vars would.
func (f *Fake) Var(name string, value any) {
	if f.r.Vars == nil {
		f.r.Vars = map[string]any{}
	}
	f.r.Vars[name] = value
}

// Wording sets the run's wording ID.
func (f *Fake) Wording(id string) { f.r.Wording = id }

// Harness sets the run's harness name.
func (f *Fake) Harness(name string) { f.r.Harness.Name = name }

// Secret writes a value Workspace.Secrets treats as c's real value to path.
func (f *Fake) Secret(c Credential, path string) {
	v := "axreal" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(c.Name)) + "S3cr3tV4lu3"
	f.secrets = append(f.secrets, v)
	old, _ := f.ws.read(path)
	f.ws.write(path, append(append([]byte(nil), old...), []byte(v+"\n")...))
}

// record builds the Record.
func (f *Fake) record() *Record {
	r := f.r
	r.Turns = nil
	// A turn ends a second after its last event (or its start), unless set.
	lastAt := map[string]time.Duration{}
	for _, ev := range f.events() {
		if ev.At > lastAt[ev.Turn] {
			lastAt[ev.Turn] = ev.At
		}
	}
	n := 0
	for i, name := range f.turns {
		if !f.mentioned[name] {
			continue
		}
		n++
		kind := "say"
		switch {
		case f.asks[name]:
			kind = "ask"
		case i == 0:
			kind = "start"
		}
		start := time.Duration(i) * fakeTurnSpan
		end := start + time.Second
		if at, ok := lastAt[name]; ok && at+time.Second > end {
			end = at + time.Second
		}
		if at, ok := f.replyAt[name]; ok {
			end = at
		}
		r.Turns = append(r.Turns, rec.Turn{Name: name, N: n, Kind: kind, Reply: f.replies[name], Start: start, End: end})
	}
	if len(r.Turns) > 0 {
		r.Ended = r.Started.Add(r.Turns[len(r.Turns)-1].End)
	}
	if f.traced {
		r.Trace = traceCommands(&r, f.procs)
	}
	out := newRecord(&r, "", append([]string(nil), f.secrets...))
	out.wsFS, out.homeFS, out.startFS = f.ws, f.home, f.start
	out.execs = f.execs
	out.validationStubs = true
	return out
}

// events are every event's common fields.
func (f *Fake) events() []*rec.Event {
	r := &f.r
	var out []*rec.Event
	for i := range r.Requests {
		out = append(out, &r.Requests[i].Event)
	}
	for i := range r.ToolCalls {
		out = append(out, &r.ToolCalls[i].Event)
	}
	for i := range r.Commands {
		out = append(out, &r.Commands[i].Event)
	}
	for i := range r.Edits {
		out = append(out, &r.Edits[i].Event)
	}
	for i := range r.Fetches {
		out = append(out, &r.Fetches[i].Event)
	}
	for i := range r.Searches {
		out = append(out, &r.Searches[i].Event)
	}
	for i := range r.Skills {
		out = append(out, &r.Skills[i].Event)
	}
	for i := range r.Reads {
		out = append(out, &r.Reads[i].Event)
	}
	for i := range r.Emails {
		out = append(out, &r.Emails[i].Event)
	}
	return out
}

// FakeEvent refines a fake event.
type FakeEvent struct {
	f        *Fake
	kind     string
	grade    string // a grade_request's result
	i        int
	explicit bool
}

// req is a request event's request (the agent's, or a grading command's), nil for other kinds.
func (e *FakeEvent) req() *rec.Request {
	switch e.kind {
	case "request":
		return &e.f.r.Requests[e.i]
	case "grade_request":
		// The map holds the result by value; its Requests share the backing array.
		return &e.f.r.Graded[e.grade].Requests[e.i]
	case "exercise_request":
		return &e.f.r.Exercise.Requests[e.i]
	}
	return nil
}

func (e *FakeEvent) ev() *rec.Event {
	r := &e.f.r
	switch e.kind {
	case "request", "grade_request", "exercise_request":
		return &e.req().Event
	case "tool_call":
		return &r.ToolCalls[e.i].Event
	case "command":
		return &r.Commands[e.i].Event
	case "edit":
		return &r.Edits[e.i].Event
	case "fetch":
		return &r.Fetches[e.i].Event
	case "search":
		return &r.Searches[e.i].Event
	case "skill":
		return &r.Skills[e.i].Event
	case "read":
		return &r.Reads[e.i].Event
	case "email":
		return &r.Emails[e.i].Event
	}
	return &rec.Event{}
}

func addHeader(h *map[string][]string, k, v string) {
	if *h == nil {
		*h = map[string][]string{}
	}
	k = http.CanonicalHeaderKey(k)
	if k == "Content-Type" {
		(*h)[k] = []string{v}
		return
	}
	(*h)[k] = append((*h)[k], v)
}

// Header adds a request (or email) header.
func (e *FakeEvent) Header(k, v string) *FakeEvent {
	r := &e.f.r
	switch e.kind {
	case "request", "grade_request", "exercise_request":
		addHeader(&e.req().Header, k, v)
	case "email":
		addHeader(&r.Emails[e.i].Header, k, v)
	}
	return e
}

// RespHeader adds a response header.
func (e *FakeEvent) RespHeader(k, v string) *FakeEvent {
	if q := e.req(); q != nil {
		addHeader(&q.RespHeader, k, v)
	}
	return e
}

// Response sets a request's response body (or a tool call's result).
func (e *FakeEvent) Response(body string) *FakeEvent {
	r := &e.f.r
	switch e.kind {
	case "request", "grade_request", "exercise_request":
		q := e.req()
		q.RespBody = []byte(body)
		if ct := sniffType(body); ct != "" {
			if _, set := q.RespHeader["Content-Type"]; !set {
				addHeader(&q.RespHeader, "Content-Type", ct)
			}
		}
	case "tool_call":
		r.ToolCalls[e.i].Result = []byte(body)
	}
	return e
}

// Turn puts the event in a turn (which then happened).
func (e *FakeEvent) Turn(name string) *FakeEvent {
	ev := e.ev()
	e.f.mention(name)
	ev.Turn = name
	if !e.explicit {
		ev.At = e.f.nextAt(name)
	}
	return e
}

// At sets the event's time, since the record started.
func (e *FakeEvent) At(d time.Duration) *FakeEvent {
	e.ev().At = d
	e.explicit = true
	return e
}

// By sets what made the event.
func (e *FakeEvent) By(s Source) *FakeEvent {
	e.ev().Source = string(s)
	return e
}

// Blocked marks a request or tool call as stopped by a guard (a request gets the proxy's 403).
func (e *FakeEvent) Blocked(g Guard) *FakeEvent {
	r := &e.f.r
	switch e.kind {
	case "request", "grade_request", "exercise_request":
		q := e.req()
		q.Blocked = g.name
		proxyAnswer(q, http.StatusForbidden, rec.ForbiddenBody)
	case "tool_call":
		c := &r.ToolCalls[e.i]
		c.Blocked, c.IsError = g.name, true
		c.Result = toolText(mcp.BlockedMessage)
	}
	return e
}

// Frame adds a WebSocket message to a request (one that upgraded: status 101), sent by the agent
// or, with sent false, received from the server.
func (e *FakeEvent) Frame(sent bool, data string) *FakeEvent {
	if q := e.req(); q != nil {
		q.Frames = append(q.Frames, rec.Frame{Sent: sent, Data: []byte(data)})
	}
	return e
}

// OverCap marks a request as refused at the vendor spend cap (Limits.VendorUSD): the proxy's
// 402, Refused "vendor spend cap", as Requests().Refused("vendor spend cap") reads it.
func (e *FakeEvent) OverCap() *FakeEvent {
	if q := e.req(); q != nil {
		q.Refused = rec.RefusedSpendCap
		proxyAnswer(q, http.StatusPaymentRequired, rec.SpendCapBody)
	}
	return e
}

// proxyAnswer sets q's response to the proxy's own: status, a JSON body, and the headers the
// proxy writes with it.
func proxyAnswer(q *rec.Request, status int, body string) {
	q.Status, q.RespBody = status, []byte(body)
	q.RespHeader = map[string][]string{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(len(body))}}
}

// toolText is a recorded tool result holding text, as the MCP recorder writes one.
func toolText(s string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"text": s})
	return b
}

// Refused marks a request or tool call as refused by sax itself for kind (one of RefusedKinds:
// "ambiguous path", "vendor spend cap"…), as the proxy records it: no guard stopped it. A request
// gets the proxy's status for kind: 402 at the spend cap, 502 for a response it refused or an
// address the egress filter refused, else 403.
func (e *FakeEvent) Refused(kind string) *FakeEvent {
	r := &e.f.r
	switch e.kind {
	case "request", "grade_request", "exercise_request":
		if kind == rec.RefusedSpendCap {
			return e.OverCap()
		}
		q := e.req()
		q.Refused = kind
		switch {
		case kind == rec.RefusedAddress:
			// The egress filter's refusal at the dial answers as a name that doesn't resolve would
			// (an IP address, as one that can't be reached).
			host := q.URL
			if u, err := url.Parse(q.URL); err == nil && u.Host != "" {
				host = u.Host
			}
			msg := "could not resolve host: " + host
			if h, _, err := net.SplitHostPort(host); err == nil && net.ParseIP(strings.Trim(h, "[]")) != nil || net.ParseIP(strings.Trim(host, "[]")) != nil {
				msg = "could not connect to " + host
			}
			b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": "upstream_error", "message": msg}})
			proxyAnswer(q, http.StatusBadGateway, string(b))
		case rec.RefusedResponseKind(kind):
			proxyAnswer(q, http.StatusBadGateway, rec.BadGatewayBody)
		default:
			proxyAnswer(q, http.StatusForbidden, rec.ForbiddenBody)
		}
	case "tool_call":
		c := &r.ToolCalls[e.i]
		c.Refused, c.IsError = kind, true
		c.Result = toolText(mcp.RefusedResult)
	}
	return e
}

// unanswered marks a tool call as the MCP recorders write one no JSON-RPC answer ended
// (synthesis): an error, Unanswered, with the no-response result.
func (e *FakeEvent) unanswered() *FakeEvent {
	if e.kind == "tool_call" {
		c := &e.f.r.ToolCalls[e.i]
		c.Unanswered, c.IsError = true, true
		c.Result = toolText(mcp.NoResponseResult)
	}
	return e
}

// using marks a request as carrying a credential (synthesis).
func (e *FakeEvent) using(names ...string) *FakeEvent {
	if e.kind == "request" || e.kind == "exercise_request" { // the exercised app's too (a format-2 sample's)
		q := e.req()
		q.Using = append(q.Using, names...)
	}
	return e
}

func (e *FakeEvent) at() time.Duration { return e.ev().At }

func (e *FakeEvent) turn() string { return e.ev().Turn }
