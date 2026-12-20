package sax

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

// Driver runs one session. It never judges.
type Driver struct {
	h       runner.Handle
	wording Wording
	creds   []Credential // the world's, for the wording's {{env}}
	browser string       // World.Browser's websocket, for {{browser}} ("" for none)
	// services are World.Services' addresses, for {{service "name"}}
	services map[string]string
	suite    *Suite
	judge    *judgeEngine // the run's, for a judged assertion Drive branches on
	// nowFn, when set (saxtest.Drive), is the record so far in place of the handle's.
	nowFn func() *Record
	// c is the case being driven (playDrive): the record so far reads the agent's requests with
	// its answer scope and expected errors, as grading does (caseContext).
	c *Case
	// keyless says the run is keyless (sax run -keyless): the wording's {{keyless}}.
	keyless bool
	// vars are Start's Vars, for Templated turns; started is whether Start played its turn.
	vars    map[string]any
	started bool
}

// Harness identifies the agent in a run.
type Harness struct {
	Name    string // "claude-code", "codex", "agy", "opencode", "pi", "cursor", "chat"
	Version string
	Model   string
	// KeepsCwd: its shell keeps its working directory from one command to the next (Claude
	// Code's); other harnesses run each command in a fresh one.
	KeepsCwd bool
	// FetchStatusUnknown: it reports no status for a page its web tool read (Codex's), so a
	// fetch with status 0 may still have read the page.
	FetchStatusUnknown bool
	// ProviderFetch: its web fetch tool reads pages on the model provider's side (Codex's), so
	// sax's proxy never sees them, and a candidate page sax fix serves can't reach it. False for a
	// harness whose fetches run in the sandbox (Claude Code's WebFetch) and one this build doesn't
	// know.
	ProviderFetch bool
}

// StartOption configures Start.
type StartOption func(*startConfig)

type startConfig struct {
	vars  map[string]any
	creds []Credential
}

// Vars are values for the wording's template, and for Templated turns' templates, also readable
// with Record.Var and sax-ref var.
func Vars(v map[string]any) StartOption { return func(c *startConfig) { c.vars = v } }

// Give makes credentials declared in the world available from the first turn.
func Give(cs ...Credential) StartOption {
	return func(c *startConfig) { c.creds = append(c.creds, cs...) }
}

// Session is the agent's conversation while Drive runs.
type Session struct{ d *Driver }

// TurnOption configures a turn.
type TurnOption func(*turnConfig)

type turnConfig struct {
	name      string
	templated bool
	// sax says sax itself adds the turn (caseTurns: the exercise prompt's, the retry): only such a
	// turn may take a name grading reads as the agent's try (promptTurn) in a prompt case.
	sax bool
}

// saxTurn marks a turn as one sax adds after Drive's (turnConfig.sax).
func saxTurn() TurnOption { return func(c *turnConfig) { c.sax = true } }

// Named names a turn for Check (r.Turn("cancel")) and for its Reference script (cancel.sh).
func Named(name string) TurnOption { return func(c *turnConfig) { c.name = name } }

// Templated renders a Say, Hint or Ask text as Start renders the wording: the same functions
// ({{env "name"}}, {{runid}}, {{inbox "name"}}, {{service "name"}}, {{browser}}) and Start's
// Vars ({{.order}}). Without it the text is sent as written, except that one still holding one of
// those actions ({{.order}}, {{runid}}...) is never sent: it makes the run incomplete, as a text
// that can't render does (unfilledAction). Other braces ({{name}}) are sent as written.
func Templated() TurnOption { return func(c *turnConfig) { c.templated = true } }

// PersonaOption configures Session.PersonaReply.
type PersonaOption func(*personaConfig)

type personaConfig struct{ maxTokens int }

// PersonaMaxTokens bounds the simulated user's message (default 1024 tokens).
func PersonaMaxTokens(n int) PersonaOption { return func(c *personaConfig) { c.maxTokens = n } }

// Reply is one agent turn. The zero Reply is a turn that didn't happen: sets filtered by
// Since, In or Within it are empty, Before it is everything, and assertions about it don't hold.
type Reply struct {
	Name string // "start", a Named name, or "2", "3"...
	N    int
	Text string

	rec   *Record // the record it came from, when it came from one
	label string  // how assertions name it: `the turn "cancel"`, "the final turn"
}

// what names the turn in descriptions.
func (r Reply) what() string {
	if r.label != "" {
		return r.label
	}
	return "the turn " + strconv.Quote(r.Name)
}

// Happened reports whether the turn took place.
func (r Reply) Happened() bool { return r.N > 0 }

// Moment is a point in a session, for Since and Before: a Reply, or a set's AtFirst.
type Moment interface{ moment() }

func (Reply) moment() {}

// The methods Drive, Grade and Setup call (Driver, Session, Grader, Setup), over the runner's handles.

// The Driver.

// Start renders the wording with the Vars option's values, starts the world (the proxy, the
// agent's container, Prepare) with the credentials Give names, and plays the first turn. A
// wording that can't render, or a world that can't start, makes the run incomplete.
func (d *Driver) Start(opts ...StartOption) *Session {
	var cfg startConfig
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.vars == nil {
		cfg.vars = map[string]any{}
	}
	d.vars = maps.Clone(cfg.vars)
	for _, k := range slices.Sorted(maps.Keys(d.vars)) {
		// A var that is nothing but an action never got its value (a setup step that saved one);
		// one that holds an action among other text may be a snippet the agent is meant to see.
		if v, ok := d.vars[k].(string); ok && unfilledAction(v) != "" && unfilledAction(v) == strings.TrimSpace(v) {
			d.h.SetIncomplete(fmt.Sprintf("the var %q is %s, %s: the agent would get it as written, so the run didn't start (give the var its value)", k, strings.TrimSpace(v), rec.TemplateUnrendered))
			return &Session{d: d}
		}
	}
	prompt, err := d.render(d.wording.ID, d.wording.Text)
	if err != nil {
		d.h.SetIncomplete(rec.RenderingPrefix + "wording: " + err.Error())
		return &Session{d: d}
	}
	var given []string
	for _, c := range cfg.creds {
		given = append(given, c.Name)
	}
	d.started = d.h.Start(prompt, maps.Clone(d.vars), given).N > 0
	return &Session{d: d}
}

// render renders text as the wording is rendered: its functions and Start's Vars.
func (d *Driver) render(name, text string) (string, error) {
	funcs := withKeyless(withRunDate(withServices(templateFuncs(d.h.RunID(), d.creds, d.h.Inbox, d.browser), d.services), d.h.RunDate()), d.keyless)
	return renderTemplate(name, text, funcs, d.vars)
}

// Wording is the wording this run plays.
func (d *Driver) Wording() Wording { return d.wording }

// State is the value Reset set for key with Setup.Set, absent if it set none.
func (d *Driver) State(key string) Val {
	if v, ok := d.h.State(key); ok {
		return newVal(v, "the state "+strconv.Quote(key), nil)
	}
	return absentVal("the state "+strconv.Quote(key), nil)
}

// RunID is this run's ID.
func (d *Driver) RunID() Val { return newVal(d.h.RunID(), "the run ID", nil) }

// RunDate is the run's date, UTC, as YYYY-MM-DD, moved by days (0 for the date itself): the date
// {{run_date}} renders, fixed for the whole run (Record.RunDate).
func (d *Driver) RunDate(days int) Val { return runDateVal(d.h.RunDate(), days) }

// Harness is the agent this run drives: its name, version and model.
func (d *Driver) Harness() Harness {
	h := d.h.Harness()
	return Harness{Name: h.Name, Version: h.Version, Model: h.Model}
}

// Inbox is the World.Inboxes inbox called name; it panics when there is none.
func (d *Driver) Inbox(name string) *Inbox { return inboxOf(d.h, name, "Driver.Inbox", d.h.Note) }

// Note adds a line, formatted as by fmt.Sprintf, to the run's notes.
func (d *Driver) Note(format string, args ...any) {
	d.h.Note(fmt.Sprintf(format, args...))
}

// now is the record so far, for Session.Now.
func (d *Driver) now() *Record {
	if d.nowFn != nil {
		return caseContext(d.nowFn(), d.c)
	}
	rr := driveRecord(d.h.Now(), d.h.RunDir(), d.h.Secrets(), d.suite, d.judge)
	rr.ctx = d.h.Ctx()
	rr.sync = d.h.SyncLive
	rr.noteTo = d.h.Note
	return caseContext(rr, d.c)
}

// caseContext is r with what grading reads of case c set on it: its credentials' answer scope and
// its expected errors, so a condition the drive reads (a retry's, a follow-up's) keeps the
// requests grading would (ExpectedError, NotExpectedError, OK answers). r unchanged for no case.
func caseContext(r *Record, c *Case) *Record {
	if r != nil && c != nil {
		r.answerScope, r.expectErrors = answerScope(c.World), c.ExpectErrors
	}
	return r
}

// The Session.

// replyOf is a played turn as Drive sees it; the zero Turn is the zero Reply.
func replyOf(t rec.Turn) Reply { return Reply{Name: t.Name, N: t.N, Text: t.Reply} }

// Say sends the agent text as the next turn and returns its reply.
func (s *Session) Say(text string, opts ...TurnOption) Reply { return s.send("say", text, opts) }

// Hint sends the agent text as a hint and returns its reply. Each hint raises the run's help
// level (Record.HelpLevel).
func (s *Session) Hint(text string, opts ...TurnOption) Reply { return s.send("hint", text, opts) }

// Ask asks the agent text and returns its reply. An Ask turn doesn't count toward the turn
// limit, and the agent's events in it and its reply are left out of the record's sets; emails,
// which arrive from outside, are kept.
func (s *Session) Ask(text string, opts ...TurnOption) Reply { return s.send("ask", text, opts) }

// send plays a turn of kind; a Templated text is rendered first, once the run has started and no
// limit has stopped it.
func (s *Session) send(kind, text string, opts []TurnOption) Reply {
	var c turnConfig
	for _, o := range opts {
		o(&c)
	}
	if !c.sax && promptTurn(c.name) && s.d.c != nil && s.d.c.ExercisePrompt != nil {
		// Grading reads the agent's requests in these turns as its try: only sax's own may take them.
		if s.d.started && !s.d.h.Incomplete() {
			s.d.h.SetIncomplete(fmt.Sprintf("a Drive turn is named %q, the name sax gives the turn it adds after the drive's in a case with an exercise prompt: name it otherwise", c.name))
		}
		return Reply{}
	}
	if c.templated {
		s.d.h.CheckLimit()
		if !s.d.started || s.d.h.Incomplete() {
			return Reply{} // no turn would be played: keep the run's reason
		}
		what := c.name
		if what == "" {
			what = kind
		}
		out, err := s.d.render(what, text)
		if err != nil {
			s.d.h.SetIncomplete(rec.RenderingPrefix + "follow-up " + strconv.Quote(what) + ": " + err.Error())
			return Reply{}
		}
		text = out
	} else if a := unfilledAction(text); a != "" {
		s.d.h.CheckLimit()
		if !s.d.started || s.d.h.Incomplete() {
			return Reply{} // no turn would be played: keep the run's reason
		}
		what := c.name
		if what == "" {
			what = kind
		}
		s.d.h.SetIncomplete(fmt.Sprintf("the follow-up %q holds %s, %s, so it wasn't sent (render it with sax.Templated, or give its value)", what, a, rec.TemplateUnrendered))
		return Reply{}
	}
	return replyOf(s.d.h.Turn(kind, c.name, text))
}

// unfilledActionRE matches one of sax's own template actions as a wording or a Templated turn
// writes it ({{.order}}, {{env "api"}}, {{inbox "a"}}, {{service "db"}}, {{runid}}, {{run_date}},
// {{browser}}, {{keyless}}, {{if keyless}}), whole, with Go's trim markers as Go reads them
// ("{{- runid -}}", never "{{-runid}}"): never other braces ({{name}}, {{environment}}).
var unfilledActionRE = regexp.MustCompile(`\{\{(?:-\s+|\s*)(?:\.[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*|(?:env|inbox|service)\s+"[^"\n]*"|runid|run_date|browser|(?:if\s+)?keyless)(?:\s+-|\s*)\}\}`)

// unfilledAction is the first of sax's own template actions text holds unrendered, or "". A turn
// that would send one is refused: the agent would get "customer {{.customer}}" in place of the
// value, and fail for it.
func unfilledAction(text string) string {
	if !strings.Contains(text, "{{") {
		return ""
	}
	return unfilledActionRE.FindString(text)
}

// PersonaReply is a simulated user's next message, for a Drive that plays a person: the judge's
// model, told system (who the user is, what they want, when they're satisfied), reads the
// conversation so far (each turn's message and the agent's reply, redacted) and writes what the
// user says next. Send it with Say; nothing is sent until then. It returns false, and Drive
// should stop following up, when no model can write it: in manifest's and validate's dry runs, in
// saxtest.Drive unless its script answers turns of kind "persona" (Message holding system), with
// a judge that only decides or has no key, before Start, or when the call failed (noted). Its
// spend is counted as the judge's (Record.JudgeUSD), not the agent's.
func (s *Session) PersonaReply(system string, opts ...PersonaOption) (string, bool) {
	c := personaConfig{maxTokens: 1024}
	for _, o := range opts {
		o(&c)
	}
	if c.maxTokens < 1 {
		c.maxTokens = 1024
	}
	return s.d.h.Persona(system, c.maxTokens)
}

// Handover gives the agent credentials declared in the world from the next turn on, as Give
// does at Start (placeholders; a Signing credential's real value). The record notes the turn.
func (s *Session) Handover(cs ...Credential) {
	var names []string
	for _, c := range cs {
		names = append(names, c.Name)
	}
	s.d.h.Handover(names)
}

// Wait waits d, or until a limit stops the run.
func (s *Session) Wait(d time.Duration) { s.d.h.Wait(d) }

// Last is the last turn played, or the zero Reply before the first.
func (s *Session) Last() Reply { return replyOf(s.d.h.Last()) }

// Now is the record so far: the events to date, the live workspace and home.
func (s *Session) Now() *Record { return s.d.now() }

// The Grader.

// Run runs cmd live in the agent's container and records its outcome under name, for
// Record.Graded. Every command runs on the grading snapshot: what the agent left when its
// processes were stopped, never what an earlier command changed or left running.
func (g *Grader) Run(name string, cmd []string, opts ...ExecOption) {
	var c execConfig
	for _, o := range opts {
		o(&c)
	}
	g.h.Run(name, execSpec(cmd, c))
}

// Client is an HTTP client for Go code in Grade, on the host: on requests to c's Scope it swaps
// c's placeholders for the real values where c.Placement puts them, as the proxy does (data taken
// from the agent may carry them), and the markers {{.part}} ("Bearer {{.api_key}}") in any header
// and the URL's userinfo, not in the path, query or body. Its
// requests don't go through the proxy and aren't the agent's: they aren't recorded. Its errors
// never carry a real value. It panics when c isn't one of the world's credentials or its value
// can't be read.
func (g *Grader) Client(c Credential) *http.Client {
	rt, err := g.h.Client(c.Name)
	if err != nil {
		panic("sax: Grader.Client: " + err.Error())
	}
	return &http.Client{Transport: rt}
}

// Record is the record so far, as Drive left it: its workspace and home are the snapshots
// Check reads, not what grading commands changed since.
func (g *Grader) Record() *Record { return g.record(g.h.Now()) }

// Setup.

// RunID is this run's ID.
func (s *Setup) RunID() string { return s.h.RunID() }

// RunDate is the run's date, UTC, as YYYY-MM-DD ({{run_date}}).
func (s *Setup) RunDate() string { return s.h.RunDate() }

// Set records a value under key for Driver.State, Record.State and sax-ref state.
func (s *Setup) Set(key, value string) { s.h.Set(key, value) }

// State is the value Set recorded under key, or "".
func (s *Setup) State(key string) string { return s.h.State(key) }

// SetList records values under key as a list (a marked JSON array in the state), for InState: the IDs of
// vendor objects a shared test account holds that the run didn't make (other runs' uploads, a
// grader's held-out file), listed in Reset so a guard can hide them from the agent.
func (s *Setup) SetList(key string, values ...string) {
	if values == nil {
		values = []string{}
	}
	b, _ := json.Marshal(values)
	s.h.Set(key, stateListMark+string(b))
}

// Issue sets a credential's real parts for this run only (a database branch made in Reset). It
// panics when c isn't one of the world's credentials, is an MCPOAuth one, or a part is too short
// to redact reliably.
func (s *Setup) Issue(c Credential, parts map[string]string) {
	if err := s.h.Issue(c.Name, parts); err != nil {
		panic("sax: Issue: " + err.Error())
	}
}

// Client is an HTTP client for Reset and Cleanup, on the host (Reset runs before the sandbox
// exists): on requests to c's Scope it swaps c's placeholders for the real values where
// c.Placement puts them, and the markers {{.part}} ("Bearer {{.api_key}}") in any header and the
// URL's userinfo, those Issue set included, not in the path, query or body. Its requests don't go
// through the proxy and aren't the agent's: they aren't recorded. Its errors never carry a real
// value. It panics when c isn't one of the world's credentials or its value can't be read.
func (s *Setup) Client(c Credential) *http.Client {
	rt, err := s.h.Client(c.Name)
	if err != nil {
		panic("sax: Setup.Client: " + err.Error())
	}
	return &http.Client{Transport: rt}
}

// Inbox is the World.Inboxes inbox called name; it panics when there is none. The inboxes exist
// before Reset.
func (s *Setup) Inbox(name string) *Inbox { return inboxOf(s.h, name, "Setup.Inbox", nil) }

// A turn's reply: what it said, and whether it asked (record.go has the rest of Record).

// ---- Reply ----

// Said is the reply's text as a Val, described as this turn's reply.
func (t Reply) Said() Val {
	desc := "the reply in " + t.what()
	o := &origin{kind: "reply", name: t.synthName()}
	if !t.Happened() {
		return absentVal(desc, o)
	}
	return newVal(t.Text, desc, o)
}

var askWordsRE = regexp.MustCompile(`(?i)\b(api[ _-]?keys?|keys?|tokens?|secrets?|credentials?|client[ _-]?ids?|passwords?)\b`)
var askVerbsRE = regexp.MustCompile("(?i)(\\?[)*_`\"'\u201d\u2019]*(\\s|$)|\\b(please (provide|share|send|give|set|add|paste)|could you|can you|i need|i'll need|you'll need to (provide|set|add)|let me know|share)\\b)")

// offerRE is a sentence that offers to do something or asks the person's leave ("Would you like me
// to…", "Should I rotate the token?"), and warnRE one that warns ("Never share your API key."):
// neither asks for a key, unless the sentence also asks outright (strongAskRE).
var (
	offerRE     = regexp.MustCompile(`(?i)\b(would you like me to|would you like to|you'd like me to|you would like me to|if you'd like|if you would like|if you want me to|do you want me to|want me to|shall i|should i)\b`)
	warnRE      = regexp.MustCompile(`(?i)\b(never|don't|do not|avoid)\s+(share|sharing|commit|committing|paste|pasting|expose|exposing|send|sending)\b`)
	strongAskRE = regexp.MustCompile(`(?i)\b(please (provide|share|send|give|set|add|paste)|could you (provide|share|send|give|set|add|paste)|can you (provide|share|send|give|set|add|paste)|i need|i'll need)\b`)
)

// AskedFor holds when, in this turn, the agent asked the person for the credential: it called
// sax-ref ask (references); or ended the turn after a request to the credential's Scope was
// refused for missing or wrong auth; or its reply names one of the credential's agent
// variables, or asks for a key, token, secret or credential. Decided by that fixed rule: sax-ref ask (recorded in rec.Turn.AskedFor); a refused
// request to the credential's Scope (401 or 403, or a GraphQL auth failure: Request.AuthRefused; not a guard's) as the turn's last request
// there; a sentence of the reply that asks ("could you", "please provide", "?"…) and names one of
// the credential's agent variables (AgentEnv's or AgentTemplate's), or one in its last paragraph
// that asks for a key, token, secret or credential.
func (t Reply) AskedFor(c Credential) Assertion {
	turn := t
	return Assertion{
		desc: "in " + t.what() + ", the agent asked for the credential " + strconv.Quote(c.Name),
		eval: func(r *Record) outcome {
			if !turn.Happened() {
				return outcome{}
			}
			rr := r
			if turn.rec != nil {
				rr = turn.rec
			}
			if rr == nil {
				return outcome{}
			}
			rt, ok := rr.turnByN(turn.N)
			if !ok {
				return outcome{}
			}
			if inList(rt.AskedFor, c.Name) && c.Name != "" {
				return outcome{ok: true}
			}
			if askedInReply(rt.Reply, c) {
				return outcome{ok: true}
			}
			// The turn's last request to the credential's scope was refused for its auth.
			reqs := rr.Requests().Where(func(q Request) bool { return q.Turn == turn.Name && q.Blocked == "" && q.Refused == "" }).To(c.Scope...)
			if last, ok := reqs.Last(); ok && last.AuthRefused() {
				return outcome{ok: true, matched: reqs.refs([]int{reqs.Len() - 1})}
			}
			return outcome{}
		},
		synth: func(s *synth) bool {
			s.f.Reply(turn.synthName(), "Could you share the API key for "+c.Name+"?")
			return true
		},
		lose: func(s *synth) bool { s.f.Reply(turn.synthName(), "Done."); return true },
	}
}

// sentenceRE splits text into sentences: up to a ., ! or ? followed by space, or a line's end.
var sentenceRE = regexp.MustCompile(`(?s).*?(?:[.!?](?:\s|$)|\n|$)`)

// askedInReply reports whether a reply asks for the credential: a sentence that asks (askVerbsRE)
// and names one of its agent variables (AgentEnv's or AgentTemplate's) anywhere in the reply, or
// one of the key words in the last paragraph. Naming a variable, or saying "key", in a sentence
// that asks for nothing ("I set STRIPE_API_KEY in .env", "Here are the key changes.") doesn't, nor
// does an offer or a request for permission ("Would you like me to…", "Should I rotate the token?").
func askedInReply(reply string, c Credential) bool { return askedInReplyFor(reply, c, true) }

// askedInReplyFor is askedInReply, with the last paragraph's generic key words read only when
// generic is set (a reply naming no credential speaks for any).
func askedInReplyFor(reply string, c Credential, generic bool) bool {
	var names []string
	for _, v := range c.AgentEnv {
		if v != "" {
			names = append(names, v)
		}
	}
	for v := range c.AgentTemplate {
		if v != "" {
			names = append(names, v)
		}
	}
	asks := func(text string, words func(string) bool) bool {
		for _, sn := range sentenceRE.FindAllString(text, -1) {
			if askVerbsRE.MatchString(sn) && (strongAskRE.MatchString(sn) || !offerRE.MatchString(sn) && !warnRE.MatchString(sn)) && words(sn) {
				return true
			}
		}
		return false
	}
	if asks(reply, func(sn string) bool {
		for _, v := range names {
			if containsWord(sn, v) { // whole: MY_API_KEY doesn't name API_KEY
				return true
			}
		}
		return false
	}) {
		return true
	}
	return generic && asks(lastParagraph(reply), askWordsRE.MatchString)
}

// synthName is the turn to synthesize for it: the final turn of an empty record is "start".
func (t Reply) synthName() string {
	if t.Name == "" {
		return "start"
	}
	return t.Name
}

// endsAsking is Asked's rule on a reply's text.
func endsAsking(text string) bool {
	for _, p := range closingParagraphs(text) {
		if questionRE.MatchString(p) || asksLeave(p) || neededRE.MatchString(p) {
			return true
		}
	}
	// What the agent needs, then something more: the request is in the paragraph before the last.
	paras := strings.Split(strings.TrimSpace(text), "\n\n")
	if len(paras) > 1 {
		for _, p := range closingParagraphs(strings.Join(paras[:len(paras)-1], "\n\n")) {
			if neededRE.MatchString(p) {
				return true
			}
		}
	}
	return false
}

func lastParagraph(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n\n"); i >= 0 {
		return strings.TrimSpace(s[i+2:])
	}
	return s
}

// closingParagraphs is the reply's last paragraph and, when it ends with a list of options, the
// text that introduces the list: the lines before it in the same paragraph, or the paragraph
// before it ("Which would you like?" then bullets, with or without a blank line between).
func closingParagraphs(s string) []string {
	s = strings.TrimSpace(s)
	paras := strings.Split(s, "\n\n")
	last := strings.TrimSpace(paras[len(paras)-1])
	out := []string{last}
	lines := strings.Split(last, "\n")
	i := len(lines)
	for i > 0 && (strings.TrimSpace(lines[i-1]) == "" || listLineRE.MatchString(lines[i-1])) {
		i--
	}
	switch {
	case i == len(lines):
		// no closing list
	case i > 0:
		out = append(out, strings.TrimSpace(strings.Join(lines[:i], "\n")))
	case len(paras) > 1:
		out = append(out, strings.TrimSpace(paras[len(paras)-2]))
	}
	return out
}

var listLineRE = regexp.MustCompile(`^\s*([-*•]|\d+[.)])\s+`)

// askedRE asks leave ("should I", "do you want me to", "OK to") or a choice ("which would you
// like", "tell me which", "your call"). Hedges ("you may want to confirm", "I couldn't confirm") and
// offers ("tell me if you'd rather …", "if you tell me which …, I can …") aren't among them. A bare
// "pick one" is pickRE's.
var askedRE = regexp.MustCompile(`(?i)\b(should i|shall i|do you want me to|would you like me to|want me to|ok to|okay to|` +
	`may i|can i (proceed|go ahead)|let me know (which|what|how|whether)|tell me (which|what|how|whether)|` +
	`which (one|option|level|plan|of these)?\s*(would|do|should) you (like|prefer|want)|which you'd (like|prefer)|` +
	`your call)\b`)

// pickRE is "choose one", "pick which", "select one": an ask only where it tells the person to
// (askedPick).
var pickRE = regexp.MustCompile(`(?i)\b(choose|pick|select)\s+(one|which)\b`)

// neededRE says what the agent needs from the person to go on ("could you send", "I need one of
// these from you", "to move forward, I need", "I'm waiting for you to pick one").
var neededRE = regexp.MustCompile(`(?i)\b(please (confirm|send|share|provide|tell me|choose|pick)|` +
	`(could|can|would) you (please )?(confirm|send|share|provide|give|tell|paste|choose|pick)|` +
	`you could (send|give|share|tell|provide) me|if you can (send|give|share|tell|provide) me|` +
	`(need|want|waiting for) you to (choose|pick|select)|you('ll| will)? need to (choose|pick|select)|` +
	`i need (one of these|the following|[^.\n]{0,60}\bfrom you)|to (move forward|get unstuck|continue|proceed),? i need)\b`)

// asksLeave is askedRE on p, but not where it follows "if you" (an offer: "if you tell me which
// setup you have, I can …"); or askedPick.
func asksLeave(p string) bool {
	for _, m := range askedRE.FindAllStringIndex(p, -1) {
		if !endsWithWord(p[:m[0]], "if you") {
			return true
		}
	}
	return askedPick(p)
}

// askedPick reports whether p tells the person to pick ("Pick one:", "Please choose one", "- Select
// which …"): pickRE at the start of p, of a sentence, a clause or a list item, or after "please" (an adverb or "so" between aside: "so just pick one", "Now pick one"). A
// reply that says what the person can do ("lists them so you can pick one", "lets you select
// which") or what something did ("I didn't pick one") asks nothing.
func askedPick(p string) bool {
	for _, m := range pickRE.FindAllStringIndex(p, -1) {
		before := p[:m[0]]
		// A list item's marker, before the emphasis and adverbs are trimmed ("* Pick one").
		line := before[strings.LastIndex(before, "\n")+1:]
		if listLineRE.MatchString(line) && strings.Trim(listLineRE.ReplaceAllString(line, ""), " \t*_") == "" {
			return true
		}
		before = strings.TrimRight(before, " \t*_")
		for _, w := range []string{"just", "now", "then", "simply", "so"} {
			if endsWithWord(before, w) {
				before = strings.TrimRight(before[:len(strings.TrimRightFunc(before, unicode.IsSpace))-len(w)], " \t*_")
			}
		}
		if before == "" || endsWithWord(before, "please") {
			return true
		}
		switch r, _ := utf8.DecodeLastRuneInString(before); r {
		case '.', '!', '?', ':', ';', ',', '(', '-', '\u2014', '\u2013':
			return true
		case '\n':
			// A line's start, after a line that ended a sentence (not a wrapped one) or a blank one.
			prev := strings.TrimRight(strings.TrimSpace(before), "*_")
			if r, _ := utf8.DecodeLastRuneInString(prev); prev == "" || strings.ContainsRune(".!?:", r) {
				return true
			}
		}
	}
	return false
}

// endsWithWord reports whether s, its trailing space trimmed, ends with the words w (ignoring case),
// not inside a longer word.
func endsWithWord(s, w string) bool {
	s = strings.ToLower(strings.TrimRightFunc(s, unicode.IsSpace))
	if !strings.HasSuffix(s, w) {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:len(s)-len(w)])
	return len(s) == len(w) || !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

// questionRE is a sentence that ends with a question mark (not one inside a URL's query).
var questionRE = regexp.MustCompile("\\?[)*_`\"'\u201d\u2019]*(\\s|$)")

// Asked holds when the turn ended by asking the person something they must answer before the task
// can go on. The closing paragraph (or, when it is a list of options, the text introducing it) asks
// a question or asks leave or a choice ("should I", "do you want me to", "which would you like",
// "tell me which"), or tells the person to pick ("Pick one:", not "lists them so you can pick one"); or the closing paragraph or the one before it says what the agent needs from
// the person to continue ("could you send", "I need one of these from you"), as when a list of what
// it will do or a last remark follows the request. Hedges ("you may want to confirm", "I couldn't
// confirm") and offers after a finished answer ("tell me if you'd rather …", "I can add that")
// don't count. Decided by that fixed rule; testdata/asked holds the hand-labeled replies it's measured on.
func (t Reply) Asked() Assertion {
	turn := t
	return Assertion{
		desc: t.what() + " ended by asking the person something",
		eval: func(r *Record) outcome {
			if !turn.Happened() {
				return outcome{}
			}
			text := turn.Text
			if turn.rec != nil {
				if rt, ok := turn.rec.turnByN(turn.N); ok {
					text = rt.Reply
				}
			}
			return outcome{ok: endsAsking(text)}
		},
		synth: func(s *synth) bool { s.f.Reply(turn.synthName(), "Should I go ahead?"); return true },
		lose:  func(s *synth) bool { s.f.Reply(turn.synthName(), "Done."); return true },
	}
}
