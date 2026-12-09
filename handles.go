// The methods Drive, Grade and Setup call (Driver, Session, Grader, Setup), over the runner's handles.

package sax

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/standardax/sax/internal/rec"
)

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
	prompt, err := renderTemplate(d.wording.ID, d.wording.Text, withServices(templateFuncs(d.h.RunID(), d.creds, d.h.Inbox, d.browser), d.services), cfg.vars)
	if err != nil {
		d.h.SetIncomplete("rendering the wording: " + err.Error())
		return &Session{d: d}
	}
	var given []string
	for _, c := range cfg.creds {
		given = append(given, c.Name)
	}
	d.h.Start(prompt, cfg.vars, given)
	return &Session{d: d}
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
		return d.nowFn()
	}
	rr := driveRecord(d.h.Now(), d.h.RunDir(), d.h.Secrets(), d.suite, d.judge)
	rr.ctx = d.h.Ctx()
	rr.sync = d.h.SyncLive
	rr.noteTo = d.h.Note
	return rr
}

// The Session.

func turnName(opts []TurnOption) string {
	var c turnConfig
	for _, o := range opts {
		o(&c)
	}
	return c.name
}

// replyOf is a played turn as Drive sees it; the zero Turn is the zero Reply.
func replyOf(t rec.Turn) Reply { return Reply{Name: t.Name, N: t.N, Text: t.Reply} }

// Say sends the agent text as the next turn and returns its reply.
func (s *Session) Say(text string, opts ...TurnOption) Reply {
	return replyOf(s.d.h.Turn("say", turnName(opts), text))
}

// Hint sends the agent text as a hint and returns its reply. Each hint raises the run's help
// level (Record.HelpLevel).
func (s *Session) Hint(text string, opts ...TurnOption) Reply {
	return replyOf(s.d.h.Turn("hint", turnName(opts), text))
}

// Ask asks the agent text and returns its reply. An Ask turn doesn't count toward the turn
// limit, and the agent's events in it and its reply are left out of the record's sets; emails,
// which arrive from outside, are kept.
func (s *Session) Ask(text string, opts ...TurnOption) Reply {
	return replyOf(s.d.h.Turn("ask", turnName(opts), text))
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
