// Drive and Grade played dry for the manifest: no sandbox, no agent, no spend.

package sax

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

type dryGrade struct {
	name string
	cmd  []string
	dir  string
	env  map[string]string // the command's Env (validate's gradingTrustWarnings)
}

type dryResult struct {
	turns      []rec.Turn
	grades     []dryGrade
	given      []string
	handedOver map[string]int // by Handover, from the turn
	incomplete string
}

// dryStop unwinds a dry Drive once its turn limit stopped it.
type dryStop struct{}

// dryHandle plays Drive and Grade with no sandbox, no agent and no spend, for the manifest: every
// turn's reply is empty, waits return at once (its context is done), and Grade's commands are
// listed, not run.
type dryHandle struct {
	polls   int // Waits and Nows (poll)
	c       Case
	rec     *rec.Record
	ctx     context.Context
	started bool
	given   map[string]bool
	counted int
	last    rec.Turn
	grades  []dryGrade
	// onTurn, when set (saxtest.Drive), fills each turn's reply before Drive sees it.
	onTurn func(t *rec.Turn)
	// persona, when set (saxtest.Drive), is Session.PersonaReply's answer; else there is none.
	persona func(system string) string
}

func (d *dryHandle) Start(prompt string, vars map[string]any, given []string) rec.Turn {
	if vars == nil {
		vars = map[string]any{}
	}
	d.rec.Vars, d.rec.Prompt = vars, prompt
	for _, name := range given {
		declared := false
		for _, c := range d.c.World.Credentials {
			declared = declared || c.Name == name
		}
		if !declared {
			d.rec.Incomplete = fmt.Sprintf("Give: credential %q isn't declared in the world", name)
			return rec.Turn{}
		}
		d.given[name] = true
	}
	d.started = true
	return d.Turn("start", "start", prompt)
}

// dryTurnsMax bounds a dry run's turns and asks beyond the case's turn limit.
const dryTurnsMax = 1000

func (d *dryHandle) Turn(kind, name, msg string) rec.Turn {
	if kind == "hint" {
		d.rec.HelpLevel++
	}
	d.CheckLimit()
	if !d.started || d.rec.Incomplete != "" {
		return rec.Turn{}
	}
	// Every dry reply is empty, so a Drive that loops until the agent says something never ends
	// on its own: past a bound, whatever the case's turn limit, the dry run stops.
	if max := dryTurnsMax + d.c.Limits.Turns; len(d.rec.Turns) >= max {
		d.rec.Stopped = "turn limit"
		if d.rec.Incomplete == "" {
			d.rec.Incomplete = fmt.Sprintf("dry run: Drive sent more than %d turns and asks", max)
		}
		panic(dryStop{})
	}
	if kind != "ask" {
		if max := d.c.Limits.Turns; max > 0 && d.counted >= max {
			d.rec.Stopped = "turn limit"
			if d.rec.Incomplete == "" {
				d.rec.Incomplete = fmt.Sprintf("turn limit: Drive asked for more than the case's %d turns", max)
			}
			panic(dryStop{})
		}
		d.counted++
	}
	n := len(d.rec.Turns) + 1
	if name == "" {
		name = strconv.Itoa(n)
	}
	t := rec.Turn{Name: name, N: n, Kind: kind, Message: msg}
	if d.onTurn != nil {
		d.onTurn(&t)
	}
	d.rec.Turns = append(d.rec.Turns, t)
	d.last = t
	return t
}

func (d *dryHandle) CheckLimit() {
	if d.rec.Stopped != "" {
		panic(dryStop{})
	}
}

// Handover notes the turn credentials are handed over from, for the manifest.
func (d *dryHandle) Handover(creds []string) {
	if !d.started {
		if d.rec.Incomplete == "" {
			d.rec.Incomplete = "Handover before Start: give credentials at Start"
		}
		return
	}
	for _, name := range creds {
		declared := false
		for _, c := range d.c.World.Credentials {
			declared = declared || c.Name == name
		}
		if !declared {
			d.rec.Incomplete = fmt.Sprintf("Handover: credential %q isn't declared in the world", name)
			return
		}
	}
	d.rec.Handovers = append(d.rec.Handovers, rec.Handover{Credentials: creds, FromTurn: len(d.rec.Turns) + 1})
}

func (d *dryHandle) Last() rec.Turn           { return d.last }
func (d *dryHandle) SetIncomplete(why string) { d.rec.Incomplete = why }
func (d *dryHandle) Wait(time.Duration)       { d.poll() }
func (d *dryHandle) Ctx() context.Context     { return d.ctx }
func (d *dryHandle) SyncLive()                {}
func (d *dryHandle) RunID() string            { return d.rec.RunID }
func (d *dryHandle) Harness() rec.Harness     { return d.rec.Harness }
func (d *dryHandle) Note(string)              {}

// Persona is a dry run's simulated user: none (no model is called), but saxtest.Drive's script.
func (d *dryHandle) Persona(system string, _ int) (string, bool) {
	d.CheckLimit()
	if d.persona == nil || !d.started || d.rec.Incomplete != "" {
		return "", false
	}
	out := strings.TrimSpace(d.persona(system))
	return out, out != ""
}
func (d *dryHandle) RunDir() string    { return "" }
func (d *dryHandle) Secrets() []string { return nil }

// Inbox is a stand-in address for a declared inbox: the dry run has no provider.
func (d *dryHandle) Inbox(name string) (string, bool) {
	if !slices.Contains(d.c.World.Inboxes, name) {
		return "", false
	}
	return standInInbox(name), true
}
func (d *dryHandle) InboxMessages(string) ([]rec.Email, error) { return nil, nil }
func (d *dryHandle) State(key string) (string, bool) {
	v, ok := d.rec.State[key]
	return v, ok
}

// poll counts a Wait or Now: the dry record never changes, so a Drive polling until something
// happens never ends on its own; past dryPollsMax, the dry run stops.
func (d *dryHandle) poll() {
	d.CheckLimit()
	d.polls++
	if d.polls > dryPollsMax {
		d.rec.Stopped = "turn limit"
		if d.rec.Incomplete == "" {
			d.rec.Incomplete = fmt.Sprintf("dry run: Drive waited or read the record more than %d times", dryPollsMax)
		}
		panic(dryStop{})
	}
}

// dryPollsMax bounds a dry run's Waits and Nows together.
const dryPollsMax = 1000

// Now is the record so far: no proxy and nothing on disk, so no requests and an empty workspace.
func (d *dryHandle) Now() *rec.Record {
	d.poll()
	cp := *d.rec
	cp.Workspace, cp.Home = "", ""
	return &cp
}

// dryGrader is Grade's dry handle: it lists the commands.
type dryGrader struct{ d *dryHandle }

func (g dryGrader) Run(name string, s runner.ExecSpec) {
	g.d.CheckLimit()
	g.d.grades = append(g.d.grades, dryGrade{name: name, cmd: append([]string(nil), s.Argv...), dir: s.Dir, env: maps.Clone(s.Env)})
}
func (g dryGrader) Now() *rec.Record  { return g.d.Now() }
func (g dryGrader) RunDir() string    { return "" }
func (g dryGrader) SyncLive()         {}
func (g dryGrader) Secrets() []string { return nil }

// Client is a client that sends nothing: the dry run reaches no network.
func (g dryGrader) Client(string) (http.RoundTripper, error) { return dryTransport{}, nil }

type dryTransport struct{}

func (dryTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the manifest's dry run sends no requests")
}

// newDryHandle is a dry handle for c, with Reset's state.
func newDryHandle(c Case, runID string, state map[string]string) *dryHandle {
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if state == nil {
		state = map[string]string{}
	}
	return &dryHandle{c: c, ctx: done, given: map[string]bool{},
		rec: &rec.Record{Case: c.ID, RunID: runID, Harness: rec.Harness{Name: harness.Default}, State: state, Vars: map[string]any{}}}
}

// recover, deferred, notes a panic of what as the run's incomplete reason; a turn limit's stop
// isn't one.
func (d *dryHandle) recover(what string) {
	if p := recover(); p != nil {
		if _, stop := p.(dryStop); stop {
			return
		}
		if d.rec.Incomplete == "" {
			d.rec.Incomplete = fmt.Sprintf("%s: %v", what, p)
		}
	}
}

// drive plays c's Drive on the first wording; now, if set, is the record Session.Now reads.
func (d *dryHandle) drive(s *Suite, c Case, now func() *Record) {
	defer d.recover("drive")
	if c.Drive == nil {
		d.rec.Incomplete = "the case has no Drive"
		return
	}
	var wording Wording
	if len(c.Wordings) > 0 {
		wording = c.Wordings[0]
	}
	c.Drive(&Driver{h: d, wording: wording, creds: c.World.Credentials, browser: browserWS(c.World), services: serviceAddrs(c.World), suite: s, nowFn: now})
	if !d.started && d.rec.Incomplete == "" {
		d.rec.Incomplete = "Drive never started the agent"
	}
}

// dryRun runs a case's Drive, then Grade, with no sandbox and no agent: every reply is empty,
// waits return at once, Grade's commands are listed. Reset doesn't run, so State is empty.
func dryRun(s *Suite, c Case, suiteDir string) dryResult {
	d := newDryHandle(c, "RUNID", nil)
	d.drive(s, c, nil)
	if d.started && c.Grade != nil && d.rec.Incomplete == "" {
		func() {
			defer d.recover("grade")
			c.Grade(&Grader{h: dryGrader{d}, record: func(rc *rec.Record) *Record { return driveRecord(rc, "", nil, s, nil) }})
		}()
	}
	out := dryResult{turns: d.rec.Turns, grades: d.grades, incomplete: d.rec.Incomplete, handedOver: map[string]int{}}
	for _, h := range d.rec.Handovers {
		for _, name := range h.Credentials {
			if out.handedOver[name] == 0 {
				out.handedOver[name] = h.FromTurn
			}
		}
	}
	if d.rec.Stopped != "" && out.incomplete == "" {
		out.incomplete = d.rec.Stopped
	}
	for _, cr := range c.World.Credentials {
		if d.given[cr.Name] {
			out.given = append(out.given, cr.Name)
		}
	}
	return out
}

// scriptedDrive plays c's Drive against scripted replies (saxtest.Drive): each turn's reply is
// reply's, given the fake record so far (events reply adds go in the turn being played), which
// Session.Now reads. setup, if set, builds the record before Drive starts (Driver.State reads its
// State). It returns the turns Drive sent, with their replies, and why the run would be
// incomplete ("" when it wouldn't be).
func scriptedDrive(s *Suite, c Case, reply func(f *Fake, kind, name, msg string) string, setup func(*Fake)) ([]rec.Turn, string) {
	f := newFake(s.repoDir(c.World.Repo))
	if setup != nil {
		setup(f)
	}
	d := newDryHandle(c, f.r.RunID, f.r.State)
	d.onTurn = func(t *rec.Turn) {
		f.cur = t.Name
		f.mention(t.Name)
		if t.Kind == "hint" {
			f.r.HelpLevel++
		}
		if t.Kind == "start" {
			f.r.Vars, f.r.Prompt = d.rec.Vars, d.rec.Prompt
		}
		t.Reply = reply(f, t.Kind, t.Name, t.Message)
		f.Reply(t.Name, t.Reply)
	}
	d.persona = func(system string) string { return reply(f, "persona", "", system) }
	d.drive(s, c, f.record)
	return d.rec.Turns, d.rec.Incomplete
}
