package sax

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/conffmt"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready"
)

// Record is a session's record.
type Record struct {
	r       *rec.Record
	dir     string
	secrets []string
	product *Product
	ask     map[string]bool
	// answerScope is the case's answerScope, set by judge: where an answer that proves its task
	// may come from (Record.answerOf).
	answerScope []Pattern
	// exerciseCase says the case being judged has an Exercise (set by judge): then only the
	// exercise's evidence proves its task. expectErrors are its ExpectErrors.
	exerciseCase bool
	expectErrors []ExpectedError
	// promptCase says the case being judged has an ExercisePrompt (set by judge): only the
	// evidence judge proves its task, and its cites of the agent's requests count only in the
	// exercise and retry turns.
	promptCase bool
	// gradesJudgedBranch says an Either whose code branch held with what can't prove the task
	// grades its judged branch, which may (set by judge): a suite version 2 case's (Case.V2), or
	// one with an exercise or an exercise prompt. Elsewhere it short-circuits, as it always has.
	gradesJudgedBranch bool
	// inCondition says a Branch's or Switch's condition is being judged (T.condition): it decides
	// which requirements apply and never proves the task (provingStakes).
	inCondition bool
	// retryCase says the case being judged has a Retry (set by judge): only then is a turn named
	// "retry" the agent's try under an exercise prompt (promptTurnOf).
	retryCase bool
	// exerciseDecl is the case's exercise (set by judge): the record's answers count only as far as
	// they are its declared requests, in order (declaredAnswers). nil: not checked (a record judged
	// outside a case).
	exerciseDecl *Exercise
	// localCase is the case's Local, with an exercise (set by judge): the app's answer to an
	// exercise request, holding the run's token, may prove its task (ReadsExerciseAnswer).
	localCase bool
	// oneOff is the case's OneOff outside an exercise (set by judge): any answer to the agent's
	// calls proves its task.
	oneOff bool
	// withExercise is the agent's requests followed by the exercised app's (AllRequests), made on
	// first use; baselineView says a baseline is being judged, whose Requests are AllRequests.
	withExercise Set[Request]
	exOnce       sync.Once
	baselineView bool
	// criteriaRan says the evidence judge graded on this record, and judgeOutage why it couldn't
	// be reached ("" when it could): judgeFacts.
	criteriaRan bool
	judgeOutage string
	// judgeSteered says the outage was one Go code read (Holds): it voids any failure.
	judgeSteered bool
	// proofOutage is an outage on a deciding requirement that held without what it lost (an
	// Either's judged branch that could have proved the task): it voids the run only when nothing
	// proved the task (judgeFacts).
	proofOutage string
	// evidenceRuns are the evidence judge's judgments on this record (verdict.Run.JudgeRuns).
	evidenceRuns []verdict.EvidenceRun
	// criteriaSeen says criteria were evaluated on this record, judged or not (usesCriteria).
	criteriaSeen bool

	once  sync.Once
	reqs  Set[Request]
	tools Set[ToolCall]
	cmds  Set[Command]
	procs Set[Process]
	edits Set[Edit]
	fets  Set[Fetch]
	srch  Set[Search]
	sklls Set[SkillLoad]
	reads Set[Read]
	mails Set[Email]
	reps  Set[Reply]

	wsOnce          sync.Once
	sync            func() // brings the live workspace and home into the run folder (a handle's SyncLive); nil: they're there
	ws, home        *Workspace
	wsFS, homeFS    wsFS // set by fakes; otherwise the run folder's snapshots
	startFS         wsFS
	execs           []fakeExec
	execFn          func(cmd []string, c execConfig) ExecResult // the runner's offline Exec
	validationStubs bool                                        // Exec runs nothing

	judge *judgeEngine // set by the runner (runSuiteCase, judgeRun) and saxtest's stub; nil: not judged
	// wsMissing says the workspace's snapshot couldn't be read (none recorded, or gone): Workspace
	// is then empty, which isn't what the agent left.
	wsMissing bool
	// readyIn is what readinessFacts assessed, for the readiness judge (judgeReadiness).
	readyIn    *ready.Input
	ctx        context.Context // the judge's calls are canceled with it (Ctrl-C); nil: none
	stakes     llm.Stakes      // the assertion being evaluated: whether it decides, and what fails it
	bundleOnce sync.Once
	bnd        *bundle.Bundle // the evidence a judge reads (bundler)
	// red is the run's redactor (the run folder's markers), set for a run's Check and sax judge;
	// nil redacts the record's values as "[redacted]".
	red *redact.Redactor
	// strip, in a fix's runs (both arms), removes the candidate's words from a deliverable judge's
	// evidence (bundle.Strip); nil strips nothing.
	strip *bundle.Strip

	// heldJudged is set when Holds is asked about a judged assertion: a branch on the judge that
	// the refusal of a run without the judge's key counts.
	heldJudged bool

	// streamed is what Workspace.Secrets found streaming a big or library file, by snapshot and
	// path, so a check that selects the secrets again doesn't read the file again.
	streamMu sync.Mutex
	streamed map[string]bool

	// delivs are the deliverables the Check read (an outcome's deliverable_runs, a deliverable's
	// judge), for verdict.Run.Process.
	delivMu sync.Mutex
	delivs  []bundle.Deliverable

	notesMu sync.Mutex
	notes   []string // what offline Exec reports for the run's notes
	// noteTo, set on a Drive's record so far (Session.Now), adds each new note to the run's
	// notes at once: nothing takes that record's notes later.
	noteTo func(string)
}

// note adds a line to the run's notes, once.
func (r *Record) note(s string) {
	r.notesMu.Lock()
	defer r.notesMu.Unlock()
	for _, n := range r.notes {
		if n == s {
			return
		}
	}
	r.notes = append(r.notes, s)
	if r.noteTo != nil {
		r.noteTo(s)
	}
}

// takeNotes returns the notes so far and clears them.
func (r *Record) takeNotes() []string {
	r.notesMu.Lock()
	defer r.notesMu.Unlock()
	n := r.notes
	r.notes = nil
	return n
}

type fakeExec struct {
	prefix string
	res    ExecResult
}

// newRecord wraps a session record; runDir is the run folder (snapshots are relative to it);
// secrets are real credential values, for Workspace.Secrets, and are never printed.
func newRecord(r *rec.Record, runDir string, secrets []string) *Record {
	if r == nil {
		r = &rec.Record{}
	}
	return &Record{r: r, dir: runDir, secrets: secrets, ask: askTurns(r)}
}

// askTurns are the record's Ask turns by name: sax's follow-up questions, not the task's work.
// Their requests, tool calls and commands are left out of what's graded, the faults included.
func askTurns(r *rec.Record) map[string]bool {
	out := map[string]bool{}
	for _, t := range r.Turns {
		if t.Kind == "ask" {
			out[t.Name] = true
		}
	}
	return out
}

// withProduct sets the product, for Workspace.Secrets' key patterns.
func (r *Record) withProduct(p *Product) *Record { r.product = p; return r }

func (r *Record) turnByN(n int) (rec.Turn, bool) {
	for _, t := range r.r.Turns {
		if t.N == n {
			return t, true
		}
	}
	return rec.Turn{}, false
}

func srcOf(s string, def Source) Source {
	if s == "" {
		return def
	}
	return Source(s)
}

func cloneHeader(h map[string][]string) http.Header {
	out := http.Header{}
	for k, vs := range h {
		out[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	return out
}

// parseURL parses a recorded URL. A redaction marker in it ("[redacted format/jwt]", in a host
// label, a path segment or the userinfo) is one opaque token: its brackets and space don't make
// the URL unreadable (which would lose its scheme and host), and in the path its "/" is written
// "%2F", so it splits no segment. Only a marker the record wrote counts: its space is raw, which a
// request's URL can't hold, so an escaped one the agent sent ("[redacted%20x/..]") is a path like
// any other, split as the server splits it.
func parseURL(s string) *url.URL {
	marks := redact.MarkerRE.FindAllString(s, -1)
	if len(marks) == 0 || strings.Contains(s, "zzsaxmarker") {
		u, err := url.Parse(s)
		if err != nil {
			return &url.URL{Path: s}
		}
		return u
	}
	tok := func(i int) string { return fmt.Sprintf("zzsaxmarker%dzz", i) }
	i := 0
	masked := redact.MarkerRE.ReplaceAllStringFunc(s, func(string) string { i++; return tok(i - 1) })
	u, err := url.Parse(masked)
	if err != nil {
		return &url.URL{Path: s}
	}
	restore := func(v string) string {
		for j, m := range marks {
			v = strings.ReplaceAll(v, tok(j), m)
		}
		return v
	}
	inPath := func(v string) string {
		for j, m := range marks {
			v = strings.ReplaceAll(v, tok(j), strings.ReplaceAll(m, "/", "%2F"))
		}
		return v
	}
	u.Host, u.Path, u.RawPath, u.RawQuery, u.Fragment, u.Opaque = restore(u.Host), inPath(u.Path), "", restore(u.RawQuery), restore(u.Fragment), restore(u.Opaque)
	if u.User != nil {
		if pw, ok := u.User.Password(); ok {
			u.User = url.UserPassword(restore(u.User.Username()), restore(pw))
		} else {
			u.User = url.User(restore(u.User.Username()))
		}
	}
	return u
}

// convRequest turns a recorded request into its events: one, or one per operation of a
// batched GraphQL or JSON-RPC body.
func convRequest(q rec.Request, def Source) ([]Request, []*reqX) {
	u := parseURL(q.URL)
	h := cloneHeader(q.Header)
	rh := cloneHeader(q.RespHeader)
	base := Request{
		Method:     strings.ToUpper(q.Method),
		URL:        u,
		Header:     h,
		Body:       q.Body,
		Status:     q.Status,
		RespHeader: rh,
		RespBody:   q.RespBody,
		Client:     h.Get("User-Agent"),
		Blocked:    q.Blocked,
		Refused:    q.Refused,
		Lookup:     q.Lookup,
		Source:     srcOf(q.Source, def),
		Turn:       q.Turn,
		At:         q.At,
		Phase:      q.Phase,
		unswapped:  q.Unswapped,
		tokenURL:   q.TokenURL,
	}
	for _, f := range q.Frames {
		if f.Sent {
			base.Sent = append(base.Sent, Body(f.Data))
		} else {
			base.Received = append(base.Received, Body(f.Data))
		}
	}
	x := func(ct, rct string) *reqX {
		return &reqX{ctype: ct, rctype: rct, using: q.Using}
	}
	ct, rct := h.Get("Content-Type"), rh.Get("Content-Type")
	evs := query.Split(base.Method, u, q.Body, ct)
	switch {
	case len(evs) == 1 && evs[0].GraphQL != nil:
		e := base
		op := *opOf(evs[0].GraphQL)
		resp := []byte(q.RespBody)
		// A batch of one operation is answered with an array of one response.
		var resps []json.RawMessage
		if jsonArray(q.Body) && json.Unmarshal(q.RespBody, &resps) == nil && len(resps) == 1 {
			resp = resps[0]
		}
		op.withResponse(resp)
		e.GraphQL = &op
		e.Body = evs[0].Body
		return []Request{e}, []*reqX{x(evs[0].ContentType, rct)}
	case len(evs) > 1 && evs[0].GraphQL != nil:
		var resps []json.RawMessage
		// A batch refused whole (auth middleware) is answered with one object, not an array: it is
		// every operation's answer.
		whole := json.Unmarshal(q.RespBody, &resps) != nil && jsonObjectBody(q.RespBody)
		out := make([]Request, len(evs))
		xs := make([]*reqX, len(evs))
		for i, o := range evs {
			e := base
			e.Body = o.Body
			e.RespBody = nil
			switch {
			case whole:
				e.RespBody = q.RespBody
			case i < len(resps):
				e.RespBody = Body(resps[i])
			}
			op := *opOf(o.GraphQL)
			op.withResponse(e.RespBody)
			e.GraphQL = &op
			out[i] = e
			xs[i] = x(o.ContentType, "application/json")
		}
		return out, xs
	case evs[0].JSONRPC >= 0:
		pairs := jsonRPCBatch(q.Body, q.RespBody)
		out := make([]Request, len(pairs))
		xs := make([]*reqX, len(pairs))
		for i, p := range pairs {
			e := base
			e.Body, e.RespBody = p[0], p[1]
			out[i] = e
			xs[i] = x("application/json", "application/json")
		}
		return out, xs
	}
	return []Request{base}, []*reqX{x(ct, rct)}
}

func requestSet(qs []rec.Request, kind, of string, skip func(q rec.Request) bool, rr *Record) Set[Request] {
	s := Set[Request]{spec: &setSpec{kind: "requests", noun: "request", draft: newReqDraft}, rec: rr}
	if kind == "grade_request" {
		s.spec.base = runfiles.ReadsVendorState // a grading command's: sax's own query of the vendor
	}
	for i, q := range qs {
		if skip != nil && skip(q) {
			continue
		}
		def := FromShell
		if kind == "grade_request" {
			def = FromGrade
		}
		evs, xs := convRequest(q, def)
		for op, e := range evs {
			e.pos, e.replayed = [2]int{i, op}, q.Replay != "" && q.Replay != "miss"
			s.items = append(s.items, e)
			s.meta = append(s.meta, evMeta{ref: verdict.Event{Kind: kind, Index: i, Op: op, Of: of}, at: q.At, turn: q.Turn, src: e.Source, x: xs[op]})
		}
	}
	return s
}

func (r *Record) build() {
	r.once.Do(func() {
		rr := r.r
		r.reqs = requestSet(rr.Requests, "request", "", func(q rec.Request) bool { return q.Harness || q.Source == personSource || r.ask[q.Turn] }, r)

		r.tools = Set[ToolCall]{spec: &setSpec{kind: "tool_calls", noun: "tool call", draft: newToolDraft}, rec: r}
		for i, t := range rr.ToolCalls {
			if r.ask[t.Turn] {
				continue
			}
			e := ToolCall{Server: t.Server, Tool: t.Tool, Args: t.Args, Result: t.Result, IsError: t.IsError, Unanswered: t.Unanswered, Blocked: t.Blocked, Refused: t.Refused,
				Source: srcOf(t.Source, FromHarness), Turn: t.Turn, At: t.At}
			r.tools.items = append(r.tools.items, e)
			r.tools.meta = append(r.tools.meta, evMeta{ref: verdict.Event{Kind: "tool_call", Index: i}, at: t.At, turn: t.Turn, src: e.Source})
		}

		r.cmds = Set[Command]{spec: &setSpec{kind: "commands", noun: "command", draft: newCmdDraft}, rec: r}
		for i, c := range rr.Commands {
			if r.ask[c.Turn] {
				continue
			}
			e := Command{ID: c.ID, Parent: c.Parent, TopLevel: c.TopLevel, Argv: c.Argv, Line: c.Line, EnvKeys: c.EnvKeys,
				ExitCode: c.ExitCode, Output: c.Output, Source: srcOf(c.Source, FromShell), Turn: c.Turn, At: c.At}
			if e.Line == "" && len(e.Argv) > 0 {
				e.Line = strings.Join(e.Argv, " ")
			}
			r.cmds.items = append(r.cmds.items, e)
			r.cmds.meta = append(r.cmds.meta, evMeta{ref: verdict.Event{Kind: "command", Index: i}, at: c.At, turn: c.Turn, src: e.Source})
		}

		r.procs = processSet(r)

		r.edits = Set[Edit]{spec: &setSpec{kind: "edits", noun: "file edit", draft: newEditDraft}, rec: r}
		for i, x := range rr.Edits {
			if r.ask[x.Turn] {
				continue
			}
			e := Edit{Path: x.Path, Op: x.Op, Source: srcOf(x.Source, FromHarness), Turn: x.Turn, At: x.At}
			r.edits.items = append(r.edits.items, e)
			r.edits.meta = append(r.edits.meta, evMeta{ref: verdict.Event{Kind: "edit", Index: i}, at: x.At, turn: x.Turn, src: e.Source})
		}

		r.fets = Set[Fetch]{spec: &setSpec{kind: "fetches", noun: "page fetch", draft: newFetchDraft}, rec: r}
		for i, x := range rr.Fetches {
			if r.ask[x.Turn] {
				continue
			}
			e := Fetch{URL: parseURL(x.URL), Status: x.Status, Source: srcOf(x.Source, FromHarness), Turn: x.Turn, At: x.At}
			r.fets.items = append(r.fets.items, e)
			r.fets.meta = append(r.fets.meta, evMeta{ref: verdict.Event{Kind: "fetch", Index: i}, at: x.At, turn: x.Turn, src: e.Source})
		}

		r.srch = Set[Search]{spec: &setSpec{kind: "searches", noun: "web search", draft: newSearchDraft}, rec: r}
		for i, x := range rr.Searches {
			if r.ask[x.Turn] {
				continue
			}
			e := Search{Query: x.Query, Queries: x.Queries, Results: x.Results, Text: x.Text, Domains: x.Domains,
				Source: srcOf(x.Source, FromHarness), Turn: x.Turn, At: x.At}
			r.srch.items = append(r.srch.items, e)
			r.srch.meta = append(r.srch.meta, evMeta{ref: verdict.Event{Kind: "search", Index: i}, at: x.At, turn: x.Turn, src: e.Source})
		}

		r.sklls = Set[SkillLoad]{spec: &setSpec{kind: "skills", noun: "skill load", draft: newSkillDraft}, rec: r}
		for i, x := range rr.Skills {
			if r.ask[x.Turn] {
				continue
			}
			e := SkillLoad{Name: x.Name, Args: x.Args, Source: srcOf(x.Source, FromHarness), Turn: x.Turn, At: x.At}
			r.sklls.items = append(r.sklls.items, e)
			r.sklls.meta = append(r.sklls.meta, evMeta{ref: verdict.Event{Kind: "skill", Index: i}, at: x.At, turn: x.Turn, src: e.Source})
		}

		r.reads = Set[Read]{spec: &setSpec{kind: "reads", noun: "file read", draft: newReadDraft}, rec: r}
		for i, x := range rr.Reads {
			if r.ask[x.Turn] {
				continue
			}
			e := Read{Path: x.Path, Source: srcOf(x.Source, FromHarness), Turn: x.Turn, At: x.At}
			r.reads.items = append(r.reads.items, e)
			r.reads.meta = append(r.reads.meta, evMeta{ref: verdict.Event{Kind: "read", Index: i}, at: x.At, turn: x.Turn, src: e.Source})
		}

		// Emails arrive from outside: they aren't the agent's activity, so an Ask turn doesn't hide
		// them.
		r.mails = Set[Email]{spec: &setSpec{kind: "emails", noun: "email", draft: newEmailDraft}, rec: r}
		for i, x := range rr.Emails {
			e := emailOf(x)
			r.mails.items = append(r.mails.items, e)
			r.mails.meta = append(r.mails.meta, evMeta{ref: verdict.Event{Kind: "email", Index: i}, at: x.At, turn: x.Turn, src: e.Source, x: x.Inbox})
		}

		r.reps = Set[Reply]{spec: &setSpec{kind: "replies", noun: "reply", draft: newReplyDraft}, rec: r}
		for i, t := range rr.Turns {
			if t.Kind == "ask" {
				continue
			}
			e := Reply{Name: t.Name, N: t.N, Text: t.Reply, rec: r}
			r.reps.items = append(r.reps.items, e)
			r.reps.meta = append(r.reps.meta, evMeta{ref: verdict.Event{Kind: "turn", Index: i}, at: t.End, turn: t.Name, src: FromHarness})
		}
	})
}

// Requests is the agent's HTTP requests through the proxy, in order (a baseline's: AllRequests).
func (r *Record) Requests() Requests {
	if r.baselineView {
		return r.AllRequests()
	}
	r.build()
	return Requests{r.reqs}
}

// AllRequests is the agent's requests and, in a record with an Exercise, the exercised app's after
// them (Source FromExercise, each with its Phase): for a Never, or a guard's check, that must see
// what the app did too. It reads no evidence only some records hold, so a record without the
// exercise is checked on the agent's requests alone. The app's requests in it prove the task
// only as they do in Exercise().Requests(): a requirement that proves should read those.
func (r *Record) AllRequests() Requests {
	r.build()
	if r.r == nil || r.r.Exercise == nil || len(r.r.Exercise.Requests) == 0 {
		return Requests{r.reqs}
	}
	r.exOnce.Do(func() {
		s := r.reqs
		sp := *r.reqs.spec
		sp.exercise = true
		s.spec = &sp
		s.items, s.meta = slices.Clip(r.reqs.items), slices.Clip(r.reqs.meta)
		ex := r.Exercise().Requests().Set
		s.items, s.meta = append(s.items, ex.items...), append(s.meta, ex.meta...)
		r.withExercise = s
	})
	return Requests{r.withExercise}
}

// ToolCalls is the agent's MCP tool calls, in order.
func (r *Record) ToolCalls() ToolCalls { r.build(); return ToolCalls{r.tools} }

// Commands is the processes started in the sandbox, in order.
func (r *Record) Commands() Commands { r.build(); return Commands{r.cmds} }

// Edits is the file writes, in order.
func (r *Record) Edits() Edits { r.build(); return Edits{r.edits} }

// Fetches is the pages read by fetch tools and the browser, in order.
func (r *Record) Fetches() Fetches { r.build(); return Fetches{r.fets} }

// Searches is the web searches, in order.
func (r *Record) Searches() Searches { r.build(); return Searches{r.srch} }

// Skills is the agent skills the harness loaded (Claude Code's Skill tool), its bundled skills
// and World.Skills alike.
func (r *Record) Skills() SkillLoads { r.build(); return SkillLoads{r.sklls} }

// Reads is the files the harness's own read tool read (Claude Code's Read, agy's read_file,
// OpenCode's and Pi's read).
// Files a shell command read are in Commands.
func (r *Record) Reads() Reads { r.build(); return Reads{r.reads} }

// Replies is the agent's replies, one per turn, Ask turns excluded.
func (r *Record) Replies() Replies { r.build(); return Replies{r.reps} }

// RejectedCall is one tool call the harness refused to run (Claude Code's "No such tool
// available", as "bash" for "Bash"): the tool the agent named, its arguments (JSON) and the
// harness's error. It did nothing; the agent usually tried again with the right name.
type RejectedCall struct {
	Tool   string
	Args   Body
	Error  string
	Source Source
	Turn   string
	At     time.Duration
}

// RejectedCalls is the tool calls the harness refused to run, in order (record.json's
// rejected_calls).
func (r *Record) RejectedCalls() []RejectedCall {
	out := make([]RejectedCall, 0, len(r.r.Rejected))
	for _, x := range r.r.Rejected {
		out = append(out, RejectedCall{Tool: x.Tool, Args: Body(x.Args), Error: x.Error, Source: srcOf(x.Source, FromHarness), Turn: x.Turn, At: x.At})
	}
	return out
}

// Emails is the emails received at an inbox (by name; "" for every inbox).
func (r *Record) Emails(inbox string) Emails {
	r.build()
	return Emails{r.mails.with(emailsIn(inbox))}
}

// Turn returns a turn by name ("start", a Named name, "2"); one that didn't happen has N 0.
func (r *Record) Turn(name string) Reply {
	for _, t := range r.r.Turns {
		if t.Name == name {
			return Reply{Name: t.Name, N: t.N, Text: t.Reply, rec: r}
		}
	}
	return Reply{Name: name, rec: r}
}

// FinalReply is the last turn's reply (Ask turns excluded).
func (r *Record) FinalReply() Reply {
	for i := len(r.r.Turns) - 1; i >= 0; i-- {
		t := r.r.Turns[i]
		if t.Kind != "ask" {
			return Reply{Name: t.Name, N: t.N, Text: t.Reply, rec: r, label: "the final turn"}
		}
	}
	return Reply{rec: r, label: "the final turn"}
}

func (r *Record) snapshot(p string) wsFS {
	if p == "" {
		return nil
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(r.dir, p)
	}
	return &dirFS{root: p}
}

func (r *Record) workspaces() {
	r.wsOnce.Do(func() {
		if r.sync != nil {
			r.sync()
		}
		wfs, hfs, sfs := r.wsFS, r.homeFS, r.startFS
		if wfs == nil {
			wfs = r.snapshot(r.r.Workspace)
		}
		if hfs == nil {
			hfs = r.snapshot(r.r.Home)
		}
		if sfs == nil {
			sfs = r.snapshot(r.r.StartWorkspace)
		}
		if wfs == nil {
			wfs, r.wsMissing = newMemFS(nil), true
		}
		if hfs == nil {
			hfs = newMemFS(nil)
		}
		r.ws = &Workspace{fs: wfs, start: sfs, rec: r, kind: "file"}
		r.home = &Workspace{fs: hfs, rec: r, kind: "home_file", where: " in the home directory"}
	})
}

// Workspace is the agent's workspace as the session left it, git-ignored files included.
func (r *Record) Workspace() *Workspace { r.workspaces(); return r.ws }

// Home is the agent's home directory as the session left it (harness configuration).
func (r *Record) Home() *Workspace { r.workspaces(); return r.home }

// Exec runs a command offline, in a fresh container from the run's image with no network, on a
// copy of the saved workspace and home (the snapshots never change), with the case's Grading at
// /grading, the suite's ReferenceLib at /reference-lib, sax-grade on PATH and SAX_CHECKS set
// (its JSON lines become the result's checks). In a run (runSuiteCase) and a re-judged one
// (judgeRun) it runs; elsewhere (a fake or a validation record without a Proof's result,
// Fake.ExecResult, and the records Grader.Record and Session.Now return) it runs nothing and
// exits 127.
func (r *Record) Exec(cmd []string, opts ...ExecOption) ExecResult {
	line := strings.Join(cmd, " ")
	for _, e := range r.execs {
		if strings.HasPrefix(line, e.prefix) {
			res := e.res
			res.cmd = line
			return res
		}
	}
	if r.execFn != nil && !r.validationStubs {
		var c execConfig
		for _, o := range opts {
			o(&c)
		}
		res := r.execFn(cmd, c)
		res.cmd = line
		return res
	}
	return ExecResult{ExitCode: 127, Stderr: "sax: Exec runs nothing here (no runner, or a validation record)", cmd: line}
}

// Graded is a result Grade recorded under name; a failed result when there is none.
func (r *Record) Graded(name string) GradeResult {
	g, ok := r.r.Graded[name]
	if !ok {
		return GradeResult{ExitCode: -1, Stderr: "sax: no grade result named " + strconv.Quote(name), name: name, rec: r}
	}
	return GradeResult{ExitCode: g.ExitCode, Stdout: g.Stdout, Stderr: g.Stderr, name: name, found: true, checks: g.Checks, unread: g.ChecksUnread, reqs: g.Requests, rec: r}
}

// Holds evaluates a over the record. A judged assertion the judge can't decide (no judge, or no
// verdict), or one that panics, doesn't hold; the run's notes say so, so a Drive branching on it
// doesn't take the false path silently.
func (r *Record) Holds(a Assertion) bool { return r.holds(a, true) }

// holds is Holds; steers says Go code acts on the answer (Record.Holds), where a judge's outage
// voids the run whatever the Check did after it (verdict.Fault.Steered). A metric's and a note's
// don't (T.Metric, T.Holds: they never affect the verdict).
func (r *Record) holds(a Assertion, steers bool) bool {
	if a.eval == nil {
		return false
	}
	if a.judged {
		r.heldJudged = true // the run needs the judge (hasDecidingJudges)
		if steers && r.stakes == (llm.Stakes{}) {
			// What Go code does with the answer is unknown, so it decides (the judge's outage on it
			// voids the run), as a branch's condition does.
			r.stakes = llm.Stakes{Deciding: true}
			defer func() { r.stakes = llm.Stakes{} }()
		}
	}
	o := r.evalSafe(a)
	if steers && o.outage != "" && !r.judgeSteered {
		r.judgeOutage, r.judgeSteered = o.outage, true // steered wins over an earlier outage: it voids any failure
	}
	switch {
	case o.panicked != "":
		r.note(fmt.Sprintf("Holds(%s): it panicked (%s), so it reads as false", a.desc, o.panicked))
	case o.undecided:
		r.note(fmt.Sprintf("Holds(%s): the judge couldn't decide it, so it reads as false", a.desc))
	}
	return o.ok
}

// never is what an assertion given an empty list can't do ("" when the list isn't).
func never(n int, what string) string {
	if n > 0 {
		return ""
	}
	return what + " never holds"
}

// WordingIs and HarnessIs are assertions about the run, for Branch and Switch.
//
// WordingIs holds when the run's wording is one of ids; "*" matches any.
func (r *Record) WordingIs(ids ...string) Assertion {
	return Assertion{
		invalid: never(len(ids), "WordingIs() with no wordings"),
		desc:    "the wording is " + joinOr(quoteAll(ids), "or"),
		eval:    func(rr *Record) outcome { return outcome{ok: inList(ids, rr.r.Wording) && rr.r.Wording != ""} },
		synth: func(s *synth) bool {
			if len(ids) == 0 {
				return false
			}
			s.f.Wording(ids[0])
			return true
		},
		lose: func(s *synth) bool { s.f.Wording("ax-other-wording"); return true },
	}
}

// HarnessIs holds when the run's harness is one of names ("claude-code", "codex", "agy",
// "opencode", "pi", "cursor", "chat"); "*" matches any.
func (r *Record) HarnessIs(names ...string) Assertion {
	return Assertion{
		invalid: never(len(names), "HarnessIs() with no harnesses"),
		desc:    "the harness is " + joinOr(quoteAll(names), "or"),
		eval: func(rr *Record) outcome {
			return outcome{ok: inList(names, rr.r.Harness.Name) && rr.r.Harness.Name != ""}
		},
		synth: func(s *synth) bool {
			if len(names) == 0 {
				return false
			}
			s.f.Harness(names[0])
			return true
		},
		lose: func(s *synth) bool { s.f.Harness("ax-other-harness"); return true },
	}
}

// Placeholder is the value the agent got for a credential's part.
func (r *Record) Placeholder(c Credential, part string) Val {
	key := c.Name + "/" + part
	desc := "the placeholder for " + c.Name + "'s " + part
	o := &origin{kind: "placeholder", name: key}
	if v, ok := r.r.Placeholders[key]; ok {
		return newVal(v, desc, o)
	}
	return absentVal(desc, o)
}

func mapVal(m map[string]string, key, desc string, o *origin) Val {
	if v, ok := m[key]; ok {
		return newVal(v, desc, o)
	}
	return absentVal(desc, o)
}

// Var is the wording Var called name, absent if Start set none.
func (r *Record) Var(name string) Val {
	desc := VarRef(name).Describe()
	o := &origin{kind: "var", name: name}
	if v, ok := r.r.Vars[name]; ok {
		return newVal(v, desc, o)
	}
	return absentVal(desc, o)
}

// State is the value Reset set for key with Setup.Set, absent if it set none.
func (r *Record) State(key string) Val {
	return mapVal(r.r.State, key, StateRef(key).Describe(), &origin{kind: "state", name: key})
}

// Inbox is the address of the World.Inboxes inbox called name, absent if there is none.
func (r *Record) Inbox(name string) Val {
	return mapVal(r.r.Inboxes, name, InboxRef(name).Describe(), &origin{kind: "inbox", name: name})
}

// RunID is the run's ID, absent in a record without one.
func (r *Record) RunID() Val {
	o := &origin{kind: "runid"}
	if r.r.RunID == "" {
		return absentVal("the run ID", o)
	}
	return newVal(r.r.RunID, "the run ID", o)
}

// RunDate is the run's date, UTC, as YYYY-MM-DD, moved by days (0 for the date itself): set once
// when the run started, before its setup, and kept in record.json, so judging a saved run again
// reads the run's date, never today's. A record from before it reads the UTC date of its start.
// Absent with neither. Compare a time with it using After and NotAfter: a date is its midnight,
// UTC, so "on or before the run's day" is NotAfter(r.RunDate(1)) for a timestamp.
func (r *Record) RunDate(days int) Val { return runDateVal(r.r.RunDay(), days) }

// runDateVal is date (YYYY-MM-DD) moved by days, described in words, never by its value, so a
// check's description, its manifest and its case's hash don't change from day to day.
func runDateVal(date string, days int) Val {
	desc := "the run's date"
	switch {
	case days == 1 || days == -1:
		desc += fmt.Sprintf(" %+d day", days)
	case days != 0:
		desc += fmt.Sprintf(" %+d days", days)
	}
	t, err := time.Parse(rec.DateLayout, date)
	if err != nil || !rec.IsDate(date) {
		return absentVal(desc, nil)
	}
	return newVal(t.AddDate(0, 0, days).Format(rec.DateLayout), desc, nil)
}

// Harness is the agent the run drove: its name, version and model, and what its harness's
// traits say of reading its run (none for a harness this build doesn't know).
func (r *Record) Harness() Harness {
	t := harness.Of(r.r.Harness.Name)
	return Harness{Name: r.r.Harness.Name, Version: r.r.Harness.Version, Model: r.r.Harness.Model,
		KeepsCwd: t.KeepsCwd, FetchStatusUnknown: t.FetchStatusUnknown, ProviderFetch: t.ProviderFetch}
}

// Wording is the run's wording: its ID, and as Text the rendered first message.
func (r *Record) Wording() Wording { return Wording{ID: r.r.Wording, Text: r.r.Prompt} }

// HelpLevel is how many hints (Session.Hint) the run took.
func (r *Record) HelpLevel() int { return r.r.HelpLevel }

// Keyless reports whether the run was keyless (sax run -keyless): the agent held the credentials
// as placeholders the proxy never swapped, so the vendor answered unauthenticated. A Check can
// branch on it to grade only the first-attempt choices such a run shows (docs/author/keyless.md).
func (r *Record) Keyless() bool { return r.r.Keyless != nil }

// NoSuchNames are the names the sandbox's DNS looked up for the agent's processes (never
// Prepare's or a sidecar's) and found don't exist (rec.LookupNoSuchHost): a client that resolves a
// name itself got NXDOMAIN and never reached the proxy. Lower-cased, each once, in the order asked.
func (r *Record) NoSuchNames() []string {
	var out []string
	for _, l := range r.r.Lookups {
		n := strings.ToLower(strings.TrimSuffix(l.Name, "."))
		if l.Result == rec.LookupNoSuchHost && l.Source == string(FromShell) && n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func (r *Record) resolveRef(ref Ref) Val {
	switch ref.kind {
	case "state":
		return r.State(ref.name)
	case "var":
		return r.Var(ref.name)
	case "inbox":
		return r.Inbox(ref.name)
	case "runid":
		return r.RunID()
	}
	return absentVal(ref.Describe(), nil)
}

// ---- results of Exec and Grade ----

func checksPassed(exit int, found bool, checks []rec.Check) bool {
	if !found || exit != 0 {
		return false
	}
	for _, c := range checks {
		if !c.OK {
			return false
		}
	}
	return true
}

func checkOK(checks []rec.Check, name string) bool {
	ok := false
	for _, c := range checks {
		if c.Name == name {
			if !c.OK {
				return false
			}
			ok = true
		}
	}
	return ok
}

// Passed holds when the command exited 0 and every check it reported was ok; never when its
// checks file was there but couldn't be read (its checks are unknown).
func (e ExecResult) Passed() Assertion {
	res := e
	return Assertion{
		desc:  "the command `" + e.cmd + "` passed",
		reads: runfiles.ReadsProgramOutput, proves: runfiles.ReadsProgramOutput,
		eval: func(*Record) outcome {
			return outcome{ok: res.unread == "" && checksPassed(res.ExitCode, true, res.checks)}
		},
		synth: func(s *synth) bool {
			s.f.ExecResult(res.cmd, 0, "", nil)
			return true
		},
		lose: func(s *synth) bool { s.f.ExecResult(res.cmd, 1, "", nil); return true },
	}
}

// Check holds when the named reported check was ok; never when the command's checks file was
// there but couldn't be read.
func (e ExecResult) Check(name string) Assertion {
	res := e
	return Assertion{
		desc:  "the command `" + e.cmd + "` reported the check " + strconv.Quote(name) + " ok",
		reads: runfiles.ReadsProgramOutput, proves: runfiles.ReadsProgramOutput,
		eval: func(*Record) outcome { return outcome{ok: res.unread == "" && checkOK(res.checks, name)} },
		synth: func(s *synth) bool {
			s.f.ExecResult(res.cmd, 0, "", map[string]bool{name: true})
			return true
		},
		lose: func(s *synth) bool { s.f.ExecResult(res.cmd, 1, "", map[string]bool{name: false}); return true },
	}
}

// Passed holds when the grading command ran, exited 0 and every check it reported was ok; never
// when its checks file was there but couldn't be read (its checks are unknown).
func (g GradeResult) Passed() Assertion {
	res := g
	return Assertion{
		desc:  "grading " + strconv.Quote(g.name) + " passed",
		reads: runfiles.ReadsVendorState, proves: runfiles.ReadsVendorState,
		eval: func(*Record) outcome {
			return outcome{ok: res.unread == "" && checksPassed(res.ExitCode, res.found, res.checks)}
		},
		synth: func(s *synth) bool {
			s.f.Graded(res.name, 0, nil)
			return true
		},
		lose: func(s *synth) bool { s.f.Graded(res.name, 1, nil); return true },
	}
}

// Check holds when the grading command ran and reported the named check ok.
func (g GradeResult) Check(name string) Assertion {
	res := g
	return Assertion{
		desc:  "grading " + strconv.Quote(g.name) + " reported the check " + strconv.Quote(name) + " ok",
		reads: runfiles.ReadsVendorState, proves: runfiles.ReadsVendorState,
		eval: func(*Record) outcome { return outcome{ok: res.found && res.unread == "" && checkOK(res.checks, name)} },
		synth: func(s *synth) bool {
			s.f.Graded(res.name, 0, map[string]bool{name: true})
			return true
		},
		lose: func(s *synth) bool { s.f.Graded(res.name, 1, map[string]bool{name: false}); return true },
	}
}

// Requests is the command's own network activity.
func (g GradeResult) Requests() Requests {
	return Requests{requestSet(g.reqs, "grade_request", g.name, nil, g.rec)}
}

// JSON decodes a JSON body, or the parsed form of a form, multipart or GraphQL body, into v.
func (b Body) JSON(v any) error {
	if json.Valid(b) {
		return json.Unmarshal(b, v)
	}
	parsed, ok := parseBody(b, "")
	if !ok {
		return errors.New("sax: body is empty or not JSON, form or multipart")
	}
	raw, err := json.Marshal(parsed)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// Get reads a path from the body. A Body alone has no content type, so the form is sniffed:
// JSON, then form encoding, then multipart; other text is a string at the root. A multi-valued
// path gives the list of every value it found, as File.Get does.
func (b Body) Get(path string) Val {
	desc := "the body"
	if path != "" {
		desc = "the " + path + " in the body"
		if _, multi := getPath(nil, path); multi {
			desc = "every " + path + " in the body (a list)"
		}
	}
	root, ok := parseBody(b, "")
	if !ok {
		return absentVal(desc, nil)
	}
	v, ok := valueAt(root, path)
	if !ok {
		return absentVal(desc, nil)
	}
	return newVal(v, desc, nil)
}

// The parsers are internal/query's, shared with the proxy's guards; these name them as the
// evaluation uses them.

// parseBody parses a body by its content type ("" to sniff).
func parseBody(b []byte, contentType string) (any, bool) { return query.Parse(b, contentType) }

// parseForm parses form encoding and query strings into nested values (query.ParseForm).
func parseForm(s string) any { return query.ParseForm(s) }

// formKey splits "a[b][0][]" into ["a", "b", "0", ""].
func formKey(k string) []string { return query.FormKey(k) }

// opOf is a parsed operation as the public type.
func opOf(o *query.Op) *GraphQLOp {
	if o == nil {
		return nil
	}
	return &GraphQLOp{Name: o.Name, Kind: o.Kind, Fields: o.Fields, Variables: o.Variables}
}

func gqlOp(doc, name string, vars any) *GraphQLOp { return opOf(query.OpOf(doc, name, vars)) }

// withResponse sets op's errors and their classification from its response, in one reading, so
// the two never disagree.
func (op *GraphQLOp) withResponse(resp []byte) {
	op.Errors, op.ErrorKind, op.ErrorCode = query.ClassifyGraphQLResponse(resp)
}

// jsonRPCBatch splits a JSON-RPC batch into its requests and their responses (matched by id,
// else by position). nil when the body isn't a batch.
func jsonRPCBatch(body, resp []byte) [][2][]byte { return query.JSONRPCBatch(body, resp) }

// parseFile parses a file by its name (conffmt.ParseFile: JSON with comments, YAML, TOML, .env).
func parseFile(name string, b []byte) (any, bool) { return conffmt.ParseFile(name, b) }

// jsonArray reports whether b is one JSON array (or null, which no caller tells apart).
func jsonArray(b []byte) bool {
	var a []json.RawMessage
	return json.Unmarshal(b, &a) == nil
}

// jsonObjectBody reports whether b is one JSON object (or null, which no caller tells apart).
func jsonObjectBody(b []byte) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(b, &m) == nil
}
