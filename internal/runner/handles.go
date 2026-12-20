package runner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// Handle is Drive's view of the run: sax's Driver and Session wrap it.
type Handle interface {
	// Start records the wording's Vars and its rendered prompt, starts the world (the proxy, the
	// agent's container, Prepare) with the given credentials, and plays the turn "start". A world
	// that can't start makes the run incomplete and returns the zero Turn.
	Start(prompt string, vars map[string]any, given []string) rec.Turn
	// Turn plays one turn of kind "say", "hint" (which raises the run's help level) or "ask"
	// (which doesn't count toward the turn limit). name "" numbers it. A limit that stopped the
	// run unwinds Drive; an incomplete run, or one never started, plays nothing and returns the
	// zero Turn.
	Turn(kind, name, msg string) rec.Turn
	Last() rec.Turn
	SetIncomplete(why string)
	// Incomplete reports whether the run is already incomplete (a limit, a failed turn, the case's
	// own reason).
	Incomplete() bool
	// Now is the record so far: the proxy's requests to date, the live workspace and home.
	Now() *rec.Record
	// SyncLive copies the agent's workspace and home as they are now into the run folder, where
	// the record so far reads them (the sandbox shares no folder with the host); a dry run's does
	// nothing.
	SyncLive()
	// Wait waits d, or until a limit stops the run.
	Wait(d time.Duration)
	Ctx() context.Context
	// CheckLimit unwinds Drive (or Grade) when a limit stopped the run.
	CheckLimit()
	RunID() string
	// RunDate is the run's date, UTC, YYYY-MM-DD (rec.Record.RunDay).
	RunDate() string
	State(key string) (string, bool)
	Harness() rec.Harness
	Note(msg string)
	RunDir() string
	Secrets() []string // the real values, for Workspace.Secrets; never printed
	// Handover gives the agent the credentials' variables from the next turn on. An unknown
	// credential, or a Handover before Start, makes the run incomplete.
	Handover(creds []string)
	// Inbox is an inbox's address (false when the world declares no such inbox).
	Inbox(name string) (string, bool)
	// InboxMessages reads what has arrived at an inbox so far, without recording it.
	InboxMessages(name string) ([]rec.Email, error)
	// Persona is a simulated user's next message: the run's text model (Spec.Persona) answering
	// the conversation so far, redacted, under system, in at most maxTokens tokens. false when the
	// run has no text model, hasn't started or is incomplete, or the call failed (noted); a dry
	// run's is always false.
	Persona(system string, maxTokens int) (string, bool)
}

// SetupHandle is Reset's and Cleanup's view of the run: sax's Setup wraps it.
type SetupHandle interface {
	RunID() string
	RunDate() string
	Set(key, value string)
	State(key string) string
	// Issue sets a credential's real parts for this run only (a database branch made in Reset).
	// A part the world declared no secret for gets a placeholder shaped like it, recorded.
	Issue(cred string, parts map[string]string) error
	// Client is a host-side round tripper for cred: it swaps the credential's placeholders (and
	// {{.part}}) for its real values on requests to its scope, never through the proxy and never
	// recorded; its errors are redacted.
	Client(cred string) (http.RoundTripper, error)
	RunDir() string
	Secrets() []string
	// Inbox and InboxMessages are Handle's: the inboxes exist before Reset.
	Inbox(name string) (string, bool)
	InboxMessages(name string) ([]rec.Email, error)
}

// GradeHandle is Grade's view of the run: sax's Grader wraps it.
type GradeHandle interface {
	// Run runs a grading command in the agent's container, on the grading snapshot, recording its
	// result under name.
	Run(name string, spec ExecSpec)
	// Client is SetupHandle.Client, for Grade's Go code.
	Client(cred string) (http.RoundTripper, error)
	Now() *rec.Record
	// SyncLive is Handle.SyncLive.
	SyncLive()
	RunDir() string
	Secrets() []string
}

// JudgeHandle is what judging gets of the run, besides its record.
type JudgeHandle interface {
	Secrets() []string
	// Redactor is the run's redactor: what the run folder is redacted with, so a judge's
	// evidence is redacted the same way at the run's end and by sax judge later.
	Redactor() *redact.Redactor
	RunDir() string
	// OfflineExec runs a command in a fresh --network none container on the snapshots
	// (Record.Exec).
	OfflineExec(ExecSpec) ExecResult
}

// handle is the run's Handle.
type handle struct{ r *run }

func (h handle) Start(prompt string, vars map[string]any, given []string) rec.Turn {
	r := h.r
	if vars == nil {
		vars = map[string]any{}
	}
	r.rec.Vars = vars
	r.rec.Prompt = prompt
	if err := r.startSandbox(vars, given); err != nil {
		if r.rec.Incomplete != "" && r.rec.Incomplete != err.Error() {
			r.otherFault = true // an earlier reason: the run's fault isn't the registry's alone
		}
		r.rec.Incomplete = err.Error()
		if rf := (*registryFault)(nil); errors.As(err, &rf) && !r.otherFault {
			r.registryFault = r.rec.Incomplete
		}
		return rec.Turn{}
	}
	if err := r.beginSession(); err != nil {
		r.markIncomplete(err.Error())
		return rec.Turn{}
	}
	if r.spec.Exercise == nil && !r.verifyBeforeDone {
		// The vendor's state before the session, once Prepare and the session's start are done:
		// sax's own preparation isn't read as the agent's change (with an exercise: before it).
		r.verifyBeforeDone = true
		r.verify(PhaseBefore)
		if r.rec.Incomplete != "" {
			return rec.Turn{} // the run can't be judged: the agent's session isn't spent on it
		}
	}
	return r.turn("start", "start", prompt)
}

func (h handle) Turn(kind, name, msg string) rec.Turn {
	t := h.r.turn(kind, name, msg)
	if kind == "hint" && t.Name != "" { // a hint the agent got: not one turn refused
		h.r.rec.HelpLevel++
	}
	return t
}

func (h handle) Last() rec.Turn       { return h.r.last }
func (h handle) Now() *rec.Record     { return h.r.now() }
func (h handle) SyncLive()            { h.r.syncLive() }
func (h handle) Ctx() context.Context { return h.r.ctx }
func (h handle) CheckLimit()          { h.r.stopIfLimited() }
func (h handle) RunID() string        { return h.r.rec.RunID }
func (h handle) RunDate() string      { return h.r.rec.RunDay() }
func (h handle) Harness() rec.Harness { return h.r.rec.Harness }
func (h handle) Note(msg string)      { h.r.notes = append(h.r.notes, msg) }
func (h handle) RunDir() string       { return h.r.runDir }
func (h handle) Secrets() []string    { return h.r.secrets() }

// SetIncomplete is the case's own reason, which is never a registry's or a model provider's
// (rec.IncompleteRegistry, rec.IncompleteProvider).
func (h handle) Incomplete() bool { return h.r.rec.Incomplete != "" }

func (h handle) SetIncomplete(why string) {
	h.r.rec.Incomplete = why
	h.r.registryFault, h.r.providerFault, h.r.providerHeldCut = "", "", false
}

func (h handle) State(k string) (string, bool) {
	v, ok := h.r.rec.State[k]
	return v, ok
}

func (h handle) Handover(creds []string) {
	if err := h.r.handover(creds); err != nil {
		h.r.markIncomplete(err.Error())
	}
}

func (h handle) Wait(d time.Duration) {
	r := h.r
	r.stopIfLimited()
	select {
	case <-r.ctx.Done():
		r.stopIfLimited()
	case <-time.After(d):
	}
}

func (h handle) Persona(system string, maxTokens int) (string, bool) {
	return h.r.persona(system, maxTokens)
}

func (h handle) Inbox(name string) (string, bool)               { return h.r.inboxAddress(name) }
func (h handle) InboxMessages(name string) ([]rec.Email, error) { return h.r.inboxMessages(name) }

// setupHandle is the run's SetupHandle: Reset's, or with cleanup Cleanup's (whose requests are
// counted on their own meter, never refused at the run's cap: hostspend.go).
type setupHandle struct {
	r       *run
	cleanup bool
	// verify is a verify read's phase ("before", "after"): its requests go on the verify meter
	// (verify.go) and its log lines say "verify before" or "verify after".
	verify string
}

func (s setupHandle) RunID() string           { return s.r.rec.RunID }
func (s setupHandle) RunDate() string         { return s.r.rec.RunDay() }
func (s setupHandle) Set(key, value string)   { s.r.rec.State[key] = value }
func (s setupHandle) State(key string) string { return s.r.rec.State[key] }
func (s setupHandle) RunDir() string          { return s.r.runDir }
func (s setupHandle) Secrets() []string       { return s.r.secrets() }

func (s setupHandle) Issue(cred string, parts map[string]string) error {
	cr, ok := s.r.store.creds[cred]
	if !ok {
		return fmt.Errorf("credential %s isn't declared in the world", cred)
	}
	if cr.oauth != nil {
		return fmt.Errorf("credential %s is an MCP OAuth token from mcp-auth: Reset can't issue its parts", cred)
	}
	for _, k := range sortedKeys(parts) {
		if pre, ok := cr.c.RequirePrefix[k]; ok && !strings.HasPrefix(parts[k], pre) {
			return fmt.Errorf("credential %s part %s: the issued value doesn't start with the prefix its RequirePrefix asks for", cred, k)
		}
		if len(parts[k]) < redact.MinLen {
			return fmt.Errorf("credential %s part %s is shorter than %d characters, too short to redact reliably", cred, k, redact.MinLen)
		}
		if strings.TrimSpace(parts[k]) != parts[k] {
			// A vendor that echoes it trimmed would get past the proxy's shield (searching for it whole).
			return fmt.Errorf("credential %s part %s: the issued value starts or ends with whitespace", cred, k)
		}
	}
	for _, k := range sortedKeys(parts) {
		v := parts[k]
		if old := cr.real[k]; old != "" && old != v {
			// Issued again: the earlier value may still turn up (an answer, a log), so it stays
			// redacted, each long line of a multiline one too.
			s.r.store.hide(cred, k, old)
			for _, l := range secretLines(old) {
				s.r.store.hide(cred, k, l)
			}
		}
		cr.real[k] = v
		delete(cr.unset, k) // a keyless run's unset part has a value now: the host's client may send it
		if cr.ph[k] == "" {
			// A part the world declared no secret for: without a placeholder the proxy couldn't
			// swap it, and the agent would get an empty variable.
			cr.ph[k] = placeholderFor(cr.c, k, v)
			s.r.rec.Placeholders[cred+"/"+k] = cr.ph[k]
			s.r.noteDroppedPrefix(cr.c, k, "the value Reset issued", v, cr.ph[k])
		}
	}
	return nil
}

// Hide adds a value Reset or Cleanup obtained for itself (a setup step's client-credentials
// token) to what the run redacts everywhere, as cred/label; it's never swapped or given to the
// agent. Values shorter than redact.MinLen can't be redacted reliably and are refused.
func (s setupHandle) Hide(cred, label, value string) error {
	if len(value) < redact.MinLen {
		return fmt.Errorf("a hidden value is shorter than %d characters, too short to redact reliably", redact.MinLen)
	}
	s.r.store.hide(cred, label, value)
	return nil
}

func (s setupHandle) Inbox(name string) (string, bool)               { return s.r.inboxAddress(name) }
func (s setupHandle) InboxMessages(name string) ([]rec.Email, error) { return s.r.inboxMessages(name) }

// gradeHandle is the run's GradeHandle.
type gradeHandle struct{ r *run }

// Now is the record on the snapshots collect took (gradeRecord), never a live copy: grading
// commands may have changed the agent's environment since. SyncLive has nothing to do.
func (g gradeHandle) Now() *rec.Record  { return g.r.gradeRecord() }
func (g gradeHandle) SyncLive()         {}
func (g gradeHandle) RunDir() string    { return g.r.runDir }
func (g gradeHandle) Secrets() []string { return g.r.secrets() }
func (g gradeHandle) Run(name string, spec ExecSpec) {
	g.r.gradeRun(name, spec)
}
func (g gradeHandle) Client(cred string) (http.RoundTripper, error) { return g.r.gradeClient(cred) }
func (s setupHandle) Client(cred string) (http.RoundTripper, error) {
	if s.verify != "" {
		return s.r.verifyClient(cred)
	}
	return s.r.hostClient(cred, s.cleanup)
}

// judgeHandle is the run's JudgeHandle: one offline Exec, and so one cache, per judging.
type judgeHandle struct {
	r   *run
	off *Offline
}

func (j judgeHandle) Secrets() []string                 { return j.r.secrets() }
func (j judgeHandle) Redactor() *redact.Redactor        { return j.r.redactor() }
func (j judgeHandle) RunDir() string                    { return j.r.runDir }
func (j judgeHandle) OfflineExec(s ExecSpec) ExecResult { return j.off.Exec(s) }

// turn runs one agent turn and records it.
func (r *run) turn(kind, name, message string) rec.Turn {
	if r.timeUp() || r.rec.Stopped != "" {
		panic(stopRun{}) // a limit stopped the run: Drive gets no more turns
	}
	if r.sess == nil || r.rec.Incomplete != "" {
		return rec.Turn{}
	}
	n := len(r.rec.Turns) + 1
	if name == "" {
		name = strconv.Itoa(n)
	}
	if !turnNameRE.MatchString(name) || name == "." || name == ".." {
		r.rec.Incomplete = fmt.Sprintf("turn name %q: want letters, digits, ., _ and - (it names the turn's transcript file and reference script)", name)
		return rec.Turn{}
	}
	if kind != "ask" { // counted once it's a turn that runs
		if max := r.spec.Turns; max > 0 && r.counted >= max {
			r.stopWith("turn limit", fmt.Sprintf("turn limit: Drive asked for more than the case's %d turns", max))
			panic(stopRun{})
		}
		r.counted++
	}
	start := time.Since(r.rec.Started)
	// In the record with its start while the agent runs, so an event during it belongs to it
	// (turnAt).
	r.rec.Turns = append(r.rec.Turns, rec.Turn{Name: name, N: n, Kind: kind, Message: message, Start: start})
	pw := r.watchPerson(name)
	res, err := r.sess.Turn(r.ctx, name, message)
	r.endPersonWatch(pw, res.Reply)
	end := time.Since(r.rec.Started)
	r.readPassed() // a token passed during this turn may be in its transcript
	r.writeTranscript(fmt.Sprintf("%d-%s.jsonl", n, name), r.redact(res.Raw))
	r.countUnreported(&res, name, err)
	t := rec.Turn{Name: name, N: n, Kind: kind, Message: message, Reply: res.Reply, Start: start, End: end, AskedFor: res.AskedFor,
		Usage: res.Usage, CostUSD: res.CostUSD, Spend: res.Spend}
	r.rec.Turns[n-1] = t
	if res.Version != "" {
		r.rec.Harness.Version = res.Version
	}
	if res.Model != "" {
		r.rec.Harness.Model = res.Model
	}
	r.rec.AgentUSD += res.CostUSD
	if cap, _ := r.usdCap(); res.Spend == harnessapi.SpendCap && math.Abs(r.rec.AgentUSD-cap) < 1e-9 {
		r.rec.AgentUSD = cap // exactly the cap: no rounding past or short of it
	}
	r.rec.CostUSD = r.rec.AgentUSD
	r.notes = append(r.notes, res.Notes...)
	if res.Unpriced != "" {
		r.unpriced = res.Unpriced
	}
	ev := func(e *rec.Event, src string) {
		e.At += start
		e.Turn = name
		if e.Source == "" {
			e.Source = src
		}
	}
	for _, x := range res.Events.Commands {
		ev(&x.Event, "shell")
		r.rec.Commands = append(r.rec.Commands, x)
	}
	for _, x := range res.Events.Edits {
		ev(&x.Event, "harness")
		x.Path = workRel(x.Path)
		r.rec.Edits = append(r.rec.Edits, x)
	}
	for _, x := range res.Events.Fetches {
		ev(&x.Event, "harness")
		r.rec.Fetches = append(r.rec.Fetches, x)
	}
	for _, x := range res.Events.Searches {
		ev(&x.Event, "harness")
		r.rec.Searches = append(r.rec.Searches, x)
	}
	for _, x := range res.Events.Skills {
		ev(&x.Event, "harness")
		r.rec.Skills = append(r.rec.Skills, x)
	}
	for _, x := range res.Events.Reads {
		ev(&x.Event, "harness")
		r.rec.Reads = append(r.rec.Reads, x)
	}
	for _, x := range res.Events.Rejected {
		ev(&x.Event, "harness")
		r.rec.Rejected = append(r.rec.Rejected, x)
	}
	for _, x := range res.Events.Narrations {
		ev(&x.Event, "harness")
		r.rec.Narrations = append(r.rec.Narrations, x)
	}
	for _, x := range res.Events.ToolCalls {
		if r.mcpServer(x.Server) {
			continue // the tap's or the proxy's record has it (mcp.go)
		}
		ev(&x.Event, "harness")
		r.rec.ToolCalls = append(r.rec.ToolCalls, x)
	}
	switch {
	case err == nil || pw != nil && pw.failed != "":
	case errors.Is(err, harnessapi.ErrTimeLimit) && r.spec.Timeout > 0 && r.rec.Incomplete == "" && (r.ctx == nil || r.ctx.Err() == nil):
		// The harness cut its turn at the run's remaining time, which sax gave it: the run's
		// time limit, not the spend the cut may have left unreported (checkSpend leaves it).
		r.stopWith("timeout", fmt.Sprintf("timeout: %s cut its turn at the run's remaining time, just before the case's limit of %s",
			r.spec.Harness, r.spec.Timeout))
	default:
		// A transcript that couldn't be written this turn is the first reason; the turn's is another.
		why := fmt.Sprintf("turn %s: %v", name, err)
		r.markIncomplete(why)
		if r.rec.Incomplete == why && r.providerFault == "" && common.ProviderLimited(err) {
			r.providerFault, r.providerTurn = why, t // the provider's alone, unless another fault follows
			r.providerHeldCut = common.ProviderHeldCut(err)
		}
	}
	r.last = t
	r.checkSpend()
	r.checkVendor()
	return t
}

// countUnreported counts a turn the run's time limit cut before its harness reported anything of
// its spend or streamed it priced (SpendUnreported) at what was left of the run's spend cap when it
// started, an upper bound (SpendCap): the scheduler held at least that for the run, so the run's
// spend stays known and no cap closes on it. A cost the driver had already counted (another
// driver's streamed steps) is kept when it's more. Without a cap, or with nothing left of one (a
// budget already spent), the spend stays unknown, as nothing is held for it; so does a turn that ended another way (a crash, a provider's refusal), which may
// have spent nothing.
func (r *run) countUnreported(res *harnessapi.TurnResult, name string, err error) {
	cap, _ := r.usdCap()
	if res.Spend != harnessapi.SpendUnreported || cap <= 0 || !(r.timeUp() || errors.Is(err, harnessapi.ErrTimeLimit)) {
		return
	}
	left := max(cap-r.rec.AgentUSD, 0)
	res.CostUSD, res.Unpriced, res.Spend = max(res.CostUSD, left), "", harnessapi.SpendCap
	// The driver's note said the spend is unknown: it's counted now. (Its harness's name is the
	// driver's own, so the note is matched by what follows it.)
	unreported := harnessapi.UnreportedNote("", name) // ": turn <name> ended before…"
	res.Notes = slices.DeleteFunc(res.Notes, func(n string) bool { return strings.HasSuffix(n, unreported) })
	res.Notes = append(res.Notes, harnessapi.CapNote(r.spec.Harness, name, res.CostUSD, cap))
}

// workRel is an edit's path relative to the workspace when it's in it ("/work" itself is "."),
// else as given: "/workspace/x.js" isn't the workspace's "space/x.js".
func workRel(p string) string { return common.RelPath(p) } // cleaned, as the drivers' paths are

// turnNameRE is a turn's name: it names its transcript (turns/<n>-<name>.jsonl) and a reference
// run's script (<name>.sh).
var turnNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// writeTranscript writes a turn's transcript to turns/. One that can't be written (a full disk,
// an unwritable folder) is noted once and leaves the run incomplete: the run folder lacks the
// evidence its record points to.
func (r *run) writeTranscript(file string, b []byte) {
	err := os.MkdirAll(filepath.Join(r.runDir, "turns"), 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(r.runDir, "turns", file), b, 0o600)
	}
	if err == nil {
		return
	}
	why := "a turn's transcript couldn't be written to turns/: " + err.Error()
	r.noteOnce(why)
	r.markIncomplete(why)
}
