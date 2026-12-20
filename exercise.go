package sax

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/appfile"
	"github.com/standardax/sax/internal/endpoint"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
)

// Trying the work: a case's Exercise, run by sax after the agent's last turn, and its Verify reads
// of the vendor's state, before and after. What proves a task follows from where its evidence came
// from and when (an event's Source and Phase): in a case with an Exercise, only the exercise's
// evidence proves, never the agent's own requests, which may come from a script it ran to test its
// build.

// The sources of sax's own exercise and verify reads.
const (
	FromExercise Source = "exercise" // the app the exercise started, after every process of the agent's was stopped
	FromVerify   Source = "verify"   // a Verify read of the vendor's state, made by sax with its own key
)

// The phases of an exercise's requests (Request.Phase): PhaseStartup before the app answered
// ready, "request:<id>" while request <id> was the latest the exercise sent (PhaseRequest), and
// PhaseSettle after the last one. A verify read's phase is PhaseBefore or PhaseAfter.
const (
	PhaseStartup = rec.PhaseStartup
	PhaseSettle  = rec.PhaseSettle
	PhaseBefore  = rec.PhaseBefore
	PhaseAfter   = rec.PhaseAfter
)

// PhaseRequest is the phase of the app's requests while the exercise's request id was the latest
// it sent: "request:<id>".
func PhaseRequest(id string) string { return rec.PhaseRequestPrefix + id }

// Exercise tries the work the way a user would, after the agent's last turn: sax stops every
// process of the agent's and checks none is left, starts the app with Start in the workspace the
// agent left (as the agent's user, with a minimal environment), waits for Ready to answer 2xx,
// sends each request in Requests in turn, waits for the app to settle, and stops it. The app's
// requests through the proxy are recorded with Source FromExercise and their Phase. The run's
// token ({{run.token}} in a request's URL, Header or Body) is a value no agent turn ever saw.
type Exercise struct {
	Start    []string
	Ready    ExerciseReady
	Requests []ExerciseRequest
	Settle   ExerciseSettle
	// AppState are files in the agent's folder (relative paths) sax reads before the app starts and after the
	// exercise's window closes (the app frozen), each recorded as the verify step "app_state:<path>": its read before
	// and after, status 200 with the file's content as JSON (a JSON, YAML, TOML or .env file), 404 when it isn't
	// there, 422 when the app's side left it unreadable (a link, not a regular file, over 1 MiB, or not parsed), 0
	// when sax's own read failed. A Transition of that step compares them.
	AppState []string
}

// ExerciseReady is the URL on localhost sax polls until it answers 2xx, at most Within (default 60s).
type ExerciseReady struct {
	URL    string
	Within time.Duration
}

// ExerciseRequest is one request the exercise sends the app: its ID names its phase.
type ExerciseRequest struct {
	ID, Method, URL string
	Header          map[string]string
	Body            []byte
	Within          time.Duration // default 20s
}

// ExerciseSettle is how long sax waits after the last request: until the app made no request for
// UntilIdle (default 2s), at most Within (default 10s).
type ExerciseSettle struct{ Within, UntilIdle time.Duration }

// ExpectedError is an error answer a case's task asks for on purpose: Endpoint is "METHOD /path"
// (METHOD or *; {id} for one segment, a trailing /* for the rest) and Statuses its error statuses.
// Requests().ExpectedError() keeps the calls that ended in one. A declared 4xx, other than a 401,
// 403, 407 or 429 (a refusal or a limit), may prove the task as a 2xx answer does, read with To
// and WithResp; a declared 5xx never proves. Such a call counts toward the rule that the agent
// used its key only as the witness of a proving check that held: an incidental declared error
// never shows the key was used.
type ExpectedError struct {
	Endpoint string
	Statuses []int
	Why      string // why the task meets it, for the manifest ("" for none)
}

// matches reports whether e expects status for a request q (its method and its path, as sent).
func (e ExpectedError) matches(q Request) bool {
	if q.URL == nil || !slices.Contains(e.Statuses, q.Status) {
		return false
	}
	m, p, _ := strings.Cut(e.Endpoint, " ")
	return (m == "*" || strings.EqualFold(m, q.Method)) && endpoint.Matches(p, q.URL.EscapedPath())
}

// expectedError reports whether q ended in an error the case expects: the vendor's own answer
// from a host the case's credentials' scope covers (answerScope), never a guard's block, sax's
// refusal, a fix recording or shim, an edge's mark, or the proxy's own 502 for a host it couldn't
// reach.
func (r *Record) expectedError(q Request) bool {
	if r == nil || q.URL == nil || !vendorAnswered(q) {
		return false
	}
	if !slices.ContainsFunc(r.expectErrors, func(e ExpectedError) bool { return e.matches(q) }) {
		return false
	}
	for _, p := range r.answerScope {
		if _, ok := p.match(r, q.URL); ok {
			return true
		}
	}
	return false
}

// ExerciseResult is what the case's exercise did.
type ExerciseResult struct {
	// Ran says the exercise sent its first request; Failed says why the app failed it, and Void
	// why sax's own side did (both "" when it didn't).
	Ran          bool
	Failed, Void string
	rec          *Record
	ex           *rec.Exercise
}

// Exercise is what the case's exercise did; a zero result (Ran false) when the record has none.
func (r *Record) Exercise() ExerciseResult {
	if r == nil || r.r == nil || r.r.Exercise == nil {
		return ExerciseResult{rec: r}
	}
	e := r.r.Exercise
	return ExerciseResult{Ran: e.Ran, Failed: e.Failed, Void: e.Void, rec: r, ex: e}
}

// Recorded reports whether the record holds an exercise at all.
func (e ExerciseResult) Recorded() bool { return e.ex != nil }

// Requests is the app's requests through the proxy while the exercise ran (Source FromExercise),
// each with its Phase.
func (e ExerciseResult) Requests() Requests {
	var qs []rec.Request
	if e.ex != nil {
		qs = e.ex.Requests
	}
	s := requestSet(qs, "exercise_request", "", nil, e.rec)
	s.spec.needs, s.spec.exercise, s.spec.exerciseOnly = []string{"exercise"}, true, true
	if e.rec != nil && e.rec.r != nil {
		for i := range s.items {
			// After every request of the agent's: run objects order requests by where they are.
			s.items[i].pos[0] += len(e.rec.r.Requests)
		}
	}
	return Requests{s}
}

// Answers is the app's answers to the exercise's requests, each as a request sax made (its Phase
// the request's, "request:<id>"): what the app said back.
func (e ExerciseResult) Answers() Requests {
	var qs []rec.Request
	if e.ex != nil {
		for _, a := range e.ex.Answers {
			qs = append(qs, rec.Request{Event: rec.Event{Source: string(FromExercise), At: a.At, Phase: PhaseRequest(a.ID)},
				Method: a.Method, URL: a.URL, Body: a.Body, Status: a.Status, RespHeader: a.RespHeader, RespBody: a.RespBody})
		}
	}
	s := requestSet(qs, "exercise_answer", "", nil, e.rec)
	s.spec.base = runfiles.ReadsResponse // sax's own request to the app: never an answer from the vendor
	s.spec.needs, s.spec.answers = []string{"exercise"}, true
	return Requests{s}
}

// VerifyReads is the reads of the vendor's state the case's verify step name made (Source
// FromVerify), before and after (Phase).
func (r *Record) VerifyReads(name string) Requests {
	var qs []rec.Request
	if r != nil && r.r != nil {
		qs = r.r.Verify[name]
	}
	s := requestSet(qs, "verify_read", name, nil, r)
	// sax's own query of the vendor, which proves nothing alone: the state may have been so before
	// the work (only a Transition across it proves).
	s.spec.base, s.spec.verify = runfiles.ReadsActivity, true
	s.spec.needs = []string{"verify:" + name}
	return Requests{s}
}

// Phase keeps the requests made in one of phases (PhaseStartup, PhaseRequest(id), PhaseSettle,
// PhaseBefore, PhaseAfter); "request:*" stands for every request's phase. The app's requests
// after the exercise's last request (PhaseSettle) belong to that request too: PhaseRequest of the
// last id sent, and "request:*", keep them.
func (x Requests) Phase(phases ...string) Requests {
	ph := words(slotQual, "in the "+joinOr(quoteAll(phases), "or")+" phase").orInvalid(noneGiven(len(phases), "Phase()", "phase"))
	ph.phases = slices.Clone(phases)
	return Requests{x.with(reqFilt(ph,
		func(r *Record) func(e *Request, _ *evMeta) bool {
			last := ""
			if r != nil && r.r != nil && r.r.Exercise != nil && len(r.r.Exercise.Answers) > 0 {
				last = r.r.Exercise.Answers[len(r.r.Exercise.Answers)-1].ID
			}
			return func(e *Request, _ *evMeta) bool { return phaseIn(e.Phase, phases, last) }
		},
		func(s *synth, _ *reqDraft) bool {
			return s.fail("a phase is sax's own: an exercise's or a verify read's")
		}))}
}

// phaseIn reports whether phase is one of phases ("request:*": any request's phase); last is the
// id of the exercise's last request sent, whose phase holds PhaseSettle too ("" for none).
func phaseIn(phase string, phases []string, last string) bool {
	for _, p := range phases {
		switch {
		case p == phase:
			return true
		case p == rec.PhaseRequestPrefix+"*" && (strings.HasPrefix(phase, rec.PhaseRequestPrefix) || phase == PhaseSettle && last != ""):
			return true
		case phase == PhaseSettle && last != "" && p == PhaseRequest(last):
			return true
		}
	}
	return false
}

// ExpectedError keeps the requests that ended in an error the case's task asks for on purpose
// (Case.ExpectErrors): the vendor's own 4xx or 5xx answer from a credential's scope. In place of
// OK, with To and a read of the answer (WithResp), a 4xx one proves the task as a 2xx answer does:
// a deliberate rejection the task asks for (never a 401, 403, 407 or 429, a refusal or a limit).
func (x Requests) ExpectedError() Requests {
	return Requests{x.with(reqFilt(words(slotQual, "ending in an error the task asks for").gated(gateExpected),
		predEval(func(e *Request, _ *evMeta) bool { return x.rec.expectedError(*e) }),
		func(s *synth, _ *reqDraft) bool {
			return s.fail("an expected error is the case's: give the assertion ProvedBy")
		}))}
}

// NotExpectedError keeps the requests that did not end in an error the case's task asks for
// (Case.ExpectErrors): every request ExpectedError leaves out. It narrows a set and proves
// nothing: a count of client errors that leaves the declared ones apart.
func (x Requests) NotExpectedError() Requests {
	return Requests{x.with(reqFilt(words(slotQual, "not ending in an error the task asks for"),
		predEval(func(e *Request, _ *evMeta) bool { return !x.rec.expectedError(*e) }),
		func(*synth, *reqDraft) bool { return true }))}
}

// Transition holds when the vendor's state changed as the task asks, as sax's verify step name read
// it: its latest read before matched before and not after, and its latest read after matched
// after, both from the same method and URL and showing the vendor's state (readUnavailable: no
// answer, a 5xx, a refusal, a timeout or a limit, a challenge or a replay shows none). A side's
// conditions on the answer's body or headers hold only on a 2xx read; a read with another status
// meets a side only by its status ({"status": 404}). In a case with an Exercise, a read after whose
// URL path holds the run's token (from a step whose URL named {{run.token}}), that the vendor
// answered 2xx and whose body after's conditions match, names an object the exercise made, so it
// needs no read before (a transition from absent); a token only in the URL's query (which an
// endpoint may ignore) needs the read before, or after conditions that match the token in the
// answer's body. A nil before is such a token object's: a read before it the record holds must
// show the object absent (404). It proves the case's task (sax's own reads of the vendor) when
// the change is the work's: in a case with an Exercise, the read before lies between the agent's
// isolation and the app's start and the read after between the exercise's end and the app's stop,
// and after conditions that match the token in the answer's body match it in this read's;
// without one, the agent made an answered write to the vendor between them (a change the vendor
// made on its own never proves a task where the agent only read). Without an exercise, a read
// before that doesn't show the starting state (or already shows the state after) is the setup's
// fault: the transition fails and the run is void.
func (r *Record) Transition(name string, before, after func(Requests) Requests) Assertion {
	desc := "the vendor's state read by " + strconv.Quote(name) + " changed as the task asks"
	inv, phased := "", false
	if after == nil || name == "" {
		inv = "Transition needs a verify step's name and the condition after"
	} else if phased = sidesPhased(r, name, before, after); phased {
		// A side reads one read of each phase already (the latest before, the latest after): a
		// Phase filter in it would match the other phase's read and make a change from no change.
		inv = "Transition's before and after conditions can't filter by Phase: each side already reads its own phase's latest read"
	}
	a := Assertion{desc: desc, invalid: inv, reads: runfiles.ReadsVendorState, proves: runfiles.ReadsTransition,
		needs: appendNew([]string{"verify:" + name}, sideNeeds(r, name, before, after)...),
		eval: func(rr *Record) outcome {
			if phased {
				return outcome{why: inv, setup: inv} // the case's own fault: the run is void, never a manufactured change
			}
			return rr.transition(name, before, after)
		}}
	// A nil before reads the token's object (tokenObject), tied to the exercise by its URL's path;
	// else after conditions must match the token in the vendor's answer.
	if inv == "" {
		a.untied.tied = before == nil || afterHoldsToken(r, name, after)
		if !a.untied.tied {
			a.untied.steps = []string{name}
		}
	}
	return a
}

// sideNeeds is the evidence a transition's before and after conditions read that only some
// records hold (a value from another verify step, the exercise's): read from what they build on
// the step's reads; none when building them panics.
func sideNeeds(r *Record, name string, sides ...func(Requests) Requests) (out []string) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	for _, side := range sides {
		if side != nil {
			out = appendNew(out, side(Requests{requestSet(nil, "verify_read", name, nil, r)}).spec.needsOf()...)
		}
	}
	return out
}

// sidesPhased reports whether a transition's before or after conditions filter by Phase, read
// from what they build on the step's reads; false when building them panics.
func sidesPhased(r *Record, name string, sides ...func(Requests) Requests) (phased bool) {
	defer func() {
		if recover() != nil {
			phased = false
		}
	}()
	for _, side := range sides {
		if side != nil && side(Requests{requestSet(nil, "verify_read", name, nil, r)}).spec.anyPhase() {
			return true
		}
	}
	return false
}

// anyPhase reports whether the spec has a Phase filter on any side of an Or.
func (sp *setSpec) anyPhase() bool {
	if sp == nil {
		return false
	}
	for _, n := range sp.nodes {
		if len(n.phases) > 0 || n.or != nil && (n.or.left.anyPhase() || n.or.right.anyPhase()) {
			return true
		}
	}
	return false
}

// afterHoldsToken reports whether a transition's after conditions match the run's token in the
// vendor's answer on every side (setSpec.holdsRespToken), read from what they build on the step's
// reads; false when building them panics.
func afterHoldsToken(r *Record, name string, after func(Requests) Requests) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return after(Requests{requestSet(nil, "verify_read", name, nil, r)}).spec.holdsRespToken()
}

// unanswered reports whether a verify read q shows no state: readUnavailable.
func unanswered(q Request) bool {
	return readUnavailable(q.Status, q.Blocked, q.Refused, q.Lookup, q.replayed, q.RespHeader) != ""
}

// readUnavailable says why a verify read shows no state of the vendor's, "" when it shows one: no
// answer (status 0), a status below 200 or a 5xx, a refusal, a timeout or a limit (401, 403, 407,
// 408, 429), a guard's block or sax's refusal, a failed lookup, a recording's or a shim's answer,
// or a CDN's or WAF's challenge. The transition, the judge's state items and the verify faults
// share it.
func readUnavailable(status int, blocked, refused, lookup string, replayed bool, h http.Header) string {
	switch {
	case status == 0:
		return "no answer"
	case blocked != "" || refused != "" || lookup != "":
		return "sax didn't send it to the vendor"
	case replayed:
		return "answered from a recording, not the vendor"
	case edgeMarked(Request{RespHeader: h}):
		return "a CDN's edge answered it"
	case status < 200 || status >= 500:
		return fmt.Sprintf("status %d", status)
	}
	switch status {
	case 401, 403, 407, 408, 429:
		return fmt.Sprintf("status %d: a refusal, a timeout or a limit, not the state", status)
	}
	return ""
}

// recReadUnavailable is readUnavailable of a recorded verify read.
func recReadUnavailable(q rec.Request) string {
	return readUnavailable(q.Status, q.Blocked, q.Refused, q.Lookup, q.Replay != "" && q.Replay != "miss", http.Header(q.RespHeader))
}

// sideHolds reports whether a transition's side (before or after) holds on set, the step's latest
// read q in a phase: a side's conditions on the answer's body or headers hold only on a 2xx read,
// and a read with another status meets a side only when the side keeps it by its status alone.
func (r *Record) sideHolds(side func(Requests) Requests, set Requests, q Request) bool {
	s := side(set)
	if q.Status < 200 || q.Status >= 300 {
		if !s.spec.hasGate(func(ph phrase) bool { return ph.status }) || s.spec.anyPhrase(func(ph phrase) bool { return ph.readsResp }) {
			return false
		}
	}
	return s.Exists().eval(r).ok
}

func (r *Record) transition(name string, before, after func(Requests) Requests) outcome {
	reads := r.VerifyReads(name)
	b, a := reads.Phase(PhaseBefore).Latest(), reads.Phase(PhaseAfter).Latest()
	bq, hasBefore := b.First()
	aq, hasAfter := a.First()
	step := strconv.Quote(name)
	if !hasAfter {
		return outcome{why: "the verify step " + step + " has no read after the work: sax didn't read the vendor's state"}
	}
	if unanswered(aq) {
		return outcome{why: fmt.Sprintf("the verify step %s's read after shows no state of the vendor's (status %d)", step, aq.Status), matched: refsOf(a)}
	}
	if hasBefore && unanswered(bq) {
		return outcome{why: fmt.Sprintf("the verify step %s's read before shows no state of the vendor's (status %d)", step, bq.Status), matched: refsOf(b)}
	}
	matched := refsOf(a)
	if hasBefore {
		matched = append(refsOf(b), matched...)
		if bq.Method != aq.Method || bq.URL == nil || aq.URL == nil || bq.URL.String() != aq.URL.String() {
			return outcome{why: "the verify step " + step + "'s reads before and after read different URLs", matched: matched}
		}
		// The starting state is checked first: without an exercise it's the setup's, and a
		// wrong one voids the run whatever the read after shows.
		bad := ""
		switch {
		case before == nil && bq.Status != 404:
			// The token's object: a read before must show it absent.
			bad = fmt.Sprintf("the read before didn't show the token's object absent (status %d): the exercise didn't make it", bq.Status)
		case before == nil:
		case !r.sideHolds(before, b, bq):
			bad = "the read before doesn't show the starting state the task changes"
		case r.sideHolds(after, b, bq):
			bad = "the state before already matched the state after: nothing changed"
		}
		if bad != "" {
			o := outcome{why: bad, matched: matched}
			if !r.exerciseCase {
				o.setup = bad
			}
			return o
		}
	}
	if !r.sideHolds(after, a, aq) {
		return outcome{why: "the read after doesn't show the change the task asks for", matched: matched}
	}
	afterSpec := after(a).spec
	if (before == nil || !hasBefore) && !r.tokenObject(aq, afterSpec) {
		return outcome{why: "the verify step " + step + " has no read before the work, so no change can be seen", matched: matched}
	}
	o := outcome{ok: true, matched: matched, dyn: true, held: runfiles.ReadsActivity}
	// After conditions that match the token in the vendor's answer tie the change to the exercise
	// only when this read's answer holds it (a Format may drop it: origin.holdsToken).
	tied := !r.exerciseCase || !afterSpec.holdsRespToken() || r.bodyHoldsToken(aq)
	if writes, ok := r.transitionIsTheWork(bq.At, aq.At, hasBefore); ok && tied {
		o.held, o.witnesses = runfiles.ReadsTransition, slices.Concat(matched, writes)
	}
	return o
}

// bodyHoldsToken reports whether q's answer body holds the run's token (case aside).
func (r *Record) bodyHoldsToken(q Request) bool {
	if r == nil || r.r == nil || r.r.RunToken == "" {
		return false
	}
	return strings.Contains(strings.ToLower(string(q.RespBody)), strings.ToLower(r.r.RunToken))
}

// tokenObject reports whether the read after aq names an object the exercise made, so needs no
// read before: in a case with an exercise, a 2xx read from a step whose URL named the run's token,
// whose body after (its spec) reads with a positive condition (a vendor may answer 2xx for a key
// it doesn't hold), the token in the URL's path, or only in its query when the after conditions
// match the token in the answer's body and this answer holds it.
func (r *Record) tokenObject(aq Request, after *setSpec) bool {
	if !r.exerciseCase || r.r == nil || r.r.RunToken == "" || !aq.tokenURL || aq.URL == nil || aq.Status < 200 || aq.Status >= 300 ||
		!after.readsRespBody() {
		return false
	}
	tok := r.r.RunToken
	if strings.Contains(aq.URL.Path, tok) {
		return true
	}
	return strings.Contains(aq.URL.RawQuery, tok) && after.holdsRespToken() && r.bodyHoldsToken(aq)
}

// exerciseTimeline is the record's exercise when it ran, isn't void and its times are in order:
// the agent isolated, then the app started, answered ready, the window closed and the app was
// signaled to stop, each after the one before (nil otherwise). A window read from a timeline out
// of order (an end before the start, a zero stop) would admit any read.
func (r *Record) exerciseTimeline() *rec.Exercise {
	if r == nil || r.r == nil {
		return nil
	}
	if e := r.r.Exercise; e != nil && e.Ran && e.Void == "" && wellOrdered(e) {
		return e
	}
	return nil
}

// wellOrdered reports whether e's times are in order: 0 < Isolated <= Start <= ReadyAt <= End <=
// Stopping.
func wellOrdered(e *rec.Exercise) bool {
	return e.Isolated > 0 && e.Isolated <= e.Start && e.Start <= e.ReadyAt && e.ReadyAt <= e.End && e.End <= e.Stopping
}

// transitionIsTheWork reports whether a change seen between a read before (at from, when there is
// one) and one after (at to) is the work's: with an exercise that ran (exerciseTimeline), the read
// before lies between the agent's isolation and the app's start, and the read after between the
// exercise's end and the app's stop (Stopping); without one, the agent made an answered write
// between them, whose events it returns.
func (r *Record) transitionIsTheWork(from, to time.Duration, hasBefore bool) ([]verdict.Event, bool) {
	if r.exerciseCase {
		e := r.exerciseTimeline()
		if e == nil || to < e.End || to > e.Stopping {
			return nil, false
		}
		// The read before came after the agent's processes were stopped, so nothing the agent did
		// lies between the two reads.
		return nil, !hasBefore || from >= e.Isolated && from <= e.Start
	}
	if !hasBefore {
		return nil, false
	}
	writes := r.Requests().Where(func(q Request) bool {
		return q.At > from && q.At < to && writeMethod(q) && r.answerOf(q)
	})
	return refsOf(writes), writes.Len() > 0
}

// writeMethod reports whether q writes: POST, PUT, PATCH or DELETE (a GraphQL query sent by POST
// doesn't; a mutation does).
func writeMethod(q Request) bool {
	if q.GraphQL != nil {
		return q.GraphQL.Kind == "mutation"
	}
	switch q.Method {
	case "POST", "PUT", "PATCH", "DELETE":
		return true
	}
	return false
}

// refsOf is the events of s, as a verdict cites them.
func refsOf(s Requests) []verdict.Event { return s.allRefs() }

// exerciseAnswerWitness reports whether q, the exercise answer ref names, may prove a Local
// case's task: the case is Local with an exercise that ran with a run token, ref is an exercise
// answer the record holds (never an agent's or the app's own request through an Or), its answer
// was 2xx with no error, and its body holds the run's token (case aside).
func (r *Record) exerciseAnswerWitness(q Request, ref verdict.Event) bool {
	if r == nil || !r.localCase || !r.exerciseCase || r.r == nil || r.r.Exercise == nil || !r.r.Exercise.Ran || r.r.RunToken == "" {
		return false
	}
	if ref.Kind != "exercise_answer" || ref.Index < 0 || ref.Index >= len(r.r.Exercise.Answers) {
		return false
	}
	a := r.r.Exercise.Answers[ref.Index]
	return q.Status == a.Status && r.localAnswer(ref.Index)
}

// localAnswer reports whether a, an exercise answer of the record's, is one a Local case's task
// may rest on (exerciseAnswerWitness, and the evidence pack's exa: items): the case is Local with
// an exercise that ran with a run token and wasn't voided, and a was a 2xx with no error whose
// body holds the run's token (case aside); a is the i-th answer, one of the declared requests
// (declaredAnswers).
func (r *Record) localAnswer(i int) bool {
	if r == nil || !r.localCase || !r.exerciseCase || r.r == nil || r.r.Exercise == nil || !r.r.Exercise.Ran || r.r.Exercise.Void != "" || r.r.RunToken == "" {
		return false
	}
	if i < 0 || i >= r.declaredAnswers() {
		return false
	}
	a := r.r.Exercise.Answers[i]
	if a.Error != "" || a.Status < 200 || a.Status >= 300 {
		return false
	}
	return strings.Contains(strings.ToLower(string(a.RespBody)), strings.ToLower(r.r.RunToken))
}

// exerciseClass reports whether proof class c may prove a case with an exercise: the exercised
// app's answered call, a transition across the exercise, or the evidence judge; in a Local case
// (local), the app's answer to an exercise request too (ReadsExerciseAnswer).
func exerciseClass(c string, local bool) bool {
	return c == runfiles.ReadsAnswer || c == runfiles.ReadsTransition || c == runfiles.ReadsJudgeEvidence ||
		local && c == runfiles.ReadsExerciseAnswer
}

// lacks says what of needs (Assertion.needs) the record doesn't hold, "" when it holds all of it.
func (r *Record) lacks(needs []string) string {
	for _, n := range needs {
		switch name, verify := strings.CutPrefix(n, "verify:"); {
		case (n == "exercise" || n == needExerciseIfCase && r != nil && r.exerciseCase) && (r == nil || r.r == nil || r.r.Exercise == nil):
			return "the case needs an exercise this record doesn't have"
		case verify && !r.verifyRead(name):
			return "the case needs the verify step " + strconv.Quote(name) + "'s reads before and after, which this record doesn't have"
		}
	}
	return ""
}

// exerciseFacts sets v's facts from case c's exercise and verify reads on record r: what the
// record lacks that the case grades (MissingEvidence), an app that failed the exercise
// (ExerciseFailed), and sax's own side failing it (a void fault).
func exerciseFacts(r *Record, c Case, st *judgeState, v *verdict.Run) {
	if r == nil || r.r == nil {
		return
	}
	// A deciding requirement the case's own setup failed (Transition's read before): the run is
	// void, never the agent's failure.
	if st != nil {
		for _, x := range st.results {
			if x.kind != "require" || !x.applied || x.out.setup == "" || x.out.ok || st.roleOf(x.a, x.baseline) == Advise || r.lacks(x.a.needs) != "" {
				continue
			}
			v.Faults = append(v.Faults, verdict.Fault{Kind: verdict.FaultSetup, Subkind: verdict.SubVerify, Effect: verdict.FaultVoid,
				Evidence: x.out.matched, Note: "the case's setup didn't leave the starting state its check reads: " + x.out.setup})
			break
		}
	}
	var needs []string
	if c.Exercise != nil {
		needs = append(needs, "exercise")
	}
	for _, n := range c.Verify {
		needs = append(needs, "verify:"+n)
	}
	if why := r.lacks(needs); why != "" {
		v.MissingEvidence = why
	}
	if v.MissingEvidence == "" && st != nil {
		v.MissingEvidence = st.lackedDeciding(r)
	}
	v.Faults = append(v.Faults, verifyFaults(r, c)...)
	// Incomplete too, so a reader that settles the verdict without knowing MissingEvidence (an
	// older sax) settles it not graded, never pass.
	defer func() {
		if v.MissingEvidence != "" && v.Incomplete == "" {
			v.Incomplete = v.MissingEvidence
		}
	}()
	e := r.r.Exercise
	if c.Exercise == nil || e == nil {
		return
	}
	switch {
	case e.Void != "":
		v.Faults = append(v.Faults, verdict.Fault{Kind: verdict.FaultInfra, Subkind: verdict.SubExercise, Effect: verdict.FaultVoid,
			Note: "sax couldn't run the exercise: " + e.Void})
		if v.MissingEvidence == "" {
			v.MissingEvidence = "sax couldn't run the exercise (" + e.Void + "), so the app wasn't tried"
		}
	case e.Failed == "" && e.Ran && !wellOrdered(e):
		// A timeline out of order bounds no read and no request: the run isn't graded on it.
		if v.MissingEvidence == "" {
			v.MissingEvidence = "the record's exercise timeline is out of order (isolated, start, ready, end, stopping), so no read or request can be placed in it"
		}
	case e.Failed != "":
		v.ExerciseFailed = e.Failed
		// Also a failed deciding requirement, so a reader that settles the verdict without
		// knowing ExerciseFailed (an older sax) settles it fail, never pass.
		v.Assertions = append(v.Assertions, verdict.Assertion{Kind: "require", Description: verdict.ExerciseAssertion,
			Name: "the app failed the exercise: " + e.Failed, Group: []string{runFailureGroup}, Applied: true, Role: verdict.RoleDecides,
			Source: verdict.SourceCode, Reads: runfiles.ReadsActivity, Reason: e.Failed})
	}
	// The app's requests' faults (sax's refusals, guards, stand-ins) are faultsOf's, by the same
	// rules as the agent's.
}

// lackedDeciding says why a deciding requirement or never, or a Branch's or Switch's condition
// over deciding checks, didn't apply for want of evidence the record doesn't hold (Record.lacks:
// the exercise, a verify step's reads), where its arm applied; "" when none. The run isn't graded
// on what it couldn't see, whatever the case declares (a Go Check may read r.Exercise() in a case
// without one).
func (st *judgeState) lackedDeciding(r *Record) string {
	for _, x := range st.results {
		if x.applied && !x.baseline && st.roleOf(x.a, x.baseline) != Advise {
			if why := r.lacks(x.a.needs); why != "" {
				return why
			}
		}
	}
	for id, arm := range st.arms {
		if arm.def || arm.baseline || !st.armReached(id) || !st.armDecides(id) {
			continue
		}
		if why := r.lacks(arm.cond.needs); why != "" {
			return why
		}
	}
	return ""
}

// armReached reports whether arm id could be taken: every arm it sits under was, and no arm
// before it in its Switch was.
func (st *judgeState) armReached(id int) bool {
	for _, p := range st.arms[id].parents {
		if !st.arms[p].taken {
			return false
		}
	}
	if sw := st.arms[id].sw; sw >= 0 {
		for _, other := range st.switches[sw].arms {
			if other == id {
				break
			}
			if st.arms[other].taken {
				return false
			}
		}
	}
	return true
}

// verifyFaults are the faults of case c's verify reads on r: a step with reads whose latest read
// in a phase shows no state (readUnavailable: no answer, a 5xx, a refusal, a timeout or a limit, a
// challenge, a replay; sax's cap refusing it) voids the run: sax couldn't read the vendor, which
// is never the agent's failure. Every such read is a fault. A record without a step's reads (one
// from before verify existed) isn't graded on them instead (MissingEvidence).
func verifyFaults(r *Record, c Case) []verdict.Fault {
	if r == nil || r.r == nil {
		return nil
	}
	var out []verdict.Fault
	for _, name := range c.Verify {
		reads := r.r.Verify[name]
		bi, ai := latestReads(reads)
		for _, x := range []struct {
			ph string
			i  int
		}{{PhaseBefore, bi}, {PhaseAfter, ai}} {
			ph := x.ph
			if x.i < 0 || recReadUnavailable(reads[x.i]) == "" {
				continue
			}
			q := reads[x.i]
			f := verdict.Fault{Kind: verdict.FaultInfra, Subkind: verdict.SubVerify, Effect: verdict.FaultVoid,
				Note: "sax couldn't read the vendor's state for the verify step " + strconv.Quote(name) + " (" + ph + ")"}
			if q.Refused == rec.RefusedSpendCap {
				// Still the verify read's (SubVerify): it voids the run alone, never not graded.
				f.Kind, f.Note = verdict.FaultSetup, "the case's vendor spend cap refused the verify step "+strconv.Quote(name)+"'s read ("+ph+")"
			}
			out = append(out, f)
		}
	}
	return out
}

// RunToken sets the run's token ({{run.token}}).
func (f *Fake) RunToken(token string) { f.r.RunToken = token }

// The verify steps' hooks: the run's token for a step's URL, and a read with its error and token
// mark (saxhook.RunToken, saxhook.ObserveVerify).
func init() {
	saxhook.RunToken = func(s any) string {
		if h, ok := hookArg[*Setup](s, "RunToken").h.(interface{ RunToken() string }); ok {
			return h.RunToken()
		}
		return ""
	}
	saxhook.SetupContext = func(s any) context.Context {
		if h, ok := hookArg[*Setup](s, "SetupContext").h.(interface{ Context() context.Context }); ok {
			return h.Context()
		}
		return context.Background()
	}
	saxhook.TokenRecord = func(token string) any {
		return &Record{r: &rec.Record{RunToken: token}}
	}
	saxhook.ObserveVerify = func(s any, name string, q rec.Request) {
		if o, ok := hookArg[*Setup](s, "ObserveVerify").h.(interface{ Observe(string, rec.Request) }); ok {
			o.Observe(name, q)
		}
	}
}

// exerciseStopAfter is how long after the exercise's end the fake's app is signaled to stop
// (rec.Exercise.Stopping): room for the verify reads after it.
const exerciseStopAfter = 200 * time.Second

// exercise is the fake's exercise, made (ran, from 100s to 200s, the app stopped at 400s) on
// first use.
func (f *Fake) exercise() *rec.Exercise {
	if f.r.Exercise == nil {
		f.r.Exercise = &rec.Exercise{Ran: true, Isolated: 99 * time.Second, Start: 100 * time.Second, End: 200 * time.Second,
			ReadyAt: 101 * time.Second, Stopping: 200*time.Second + exerciseStopAfter}
	}
	return f.r.Exercise
}

// Exercise records that the case's exercise ran, from start to end (since the run's start), and
// failed (the app's fault) or void (sax's) for "" when it didn't: it ran (Ran) only when neither.
// The agent was isolated a second before start, the app answered ready a second after it, and
// was signaled to stop 200s after end (ExerciseStopping sets it).
func (f *Fake) Exercise(start, end time.Duration, failed, void string) {
	e := f.exercise()
	e.Isolated, e.Start, e.ReadyAt, e.End, e.Stopping = start-time.Second, start, start+time.Second, end, end+exerciseStopAfter
	e.Failed, e.Void, e.Ran = failed, void, failed == "" && void == ""
}

// ExerciseStopping sets when sax signaled the exercised app to stop (since the run's start): a
// verify read after the exercise counts only before it.
func (f *Fake) ExerciseStopping(at time.Duration) { f.exercise().Stopping = at }

// VerifyTokenURL marks the verify step name's reads as made from a URL template that named the
// run's token ({{run.token}}).
func (f *Fake) VerifyTokenURL(name string) {
	for i := range f.r.Verify[name] {
		f.r.Verify[name][i].TokenURL = true
	}
}

// ExerciseRequest adds a request the exercised app made through the proxy in phase (PhaseStartup,
// PhaseRequest(id), PhaseSettle), for Record.Exercise().Requests().
func (f *Fake) ExerciseRequest(phase, method, rawURL string, status int, body, response string) *FakeEvent {
	e := f.exercise()
	at := e.Start + time.Duration(len(e.Requests)+2)*time.Second
	e.Requests = append(e.Requests, rec.Request{Event: rec.Event{Source: string(FromExercise), Phase: phase, At: at},
		Method: strings.ToUpper(method), URL: rawURL, Status: status, Body: []byte(body), Header: hdr(sniffType(body)),
		RespBody: []byte(response), RespHeader: hdr(sniffType(response))})
	return &FakeEvent{f: f, kind: "exercise_request", i: len(e.Requests) - 1}
}

// ExerciseAnswer adds the app's answer to the exercise's request id.
func (f *Fake) ExerciseAnswer(id, method, rawURL string, status int, response string) {
	e := f.exercise()
	e.Answers = append(e.Answers, rec.ExerciseAnswer{ID: id, Method: strings.ToUpper(method), URL: rawURL, Status: status,
		RespBody: []byte(response), RespHeader: hdr(sniffType(response)), At: e.Start + time.Second})
}

// VerifyRead adds a read of the vendor's state the verify step name made in phase (PhaseBefore or
// PhaseAfter) at at (since the run's start).
func (f *Fake) VerifyRead(name, phase string, at time.Duration, rawURL string, status int, response string) {
	if f.r.Verify == nil {
		f.r.Verify = map[string][]rec.Request{}
	}
	f.r.Verify[name] = append(f.r.Verify[name], rec.Request{Event: rec.Event{Source: string(FromVerify), Phase: phase, At: at},
		Method: "GET", URL: rawURL, Status: status, RespBody: []byte(response), RespHeader: hdr(sniffType(response))})
}

// RunToken is the run's token ({{run.token}}): a value no agent turn saw, which the exercise sends
// the app. Absent when the run had no exercise.
func (r *Record) RunToken() Val {
	o := &origin{kind: "runtoken"}
	if r == nil || r.r == nil || r.r.RunToken == "" {
		return absentVal("the run's token", o)
	}
	return newVal(r.r.RunToken, "the run's token", o)
}

// ExerciseRan sets whether the exercise got as far as its first request.
func (f *Fake) ExerciseRan(ran bool) { f.exercise().Ran = ran }

// verifyRead reports whether the record holds an answered read before and after by the verify
// step name (a read sax couldn't make has status 0), the latest of each phase; a step whose URL
// named the run's token (rec.Request.TokenURL) needs only its read after.
func (r *Record) verifyRead(name string) bool {
	if r == nil || r.r == nil {
		return false
	}
	var before, after *rec.Request
	for i, q := range r.r.Verify[name] {
		switch q.Phase {
		case PhaseBefore:
			before = &r.r.Verify[name][i]
		case PhaseAfter:
			after = &r.r.Verify[name][i]
		}
	}
	if after == nil || after.Status == 0 {
		return false
	}
	return after.TokenURL && before == nil || before != nil && before.Status != 0
}

// exerciseSpec is e as the runner's plain data, its waits defaulted (nil for none).
func exerciseSpec(e *Exercise) *runner.ExerciseSpec {
	if e == nil {
		return nil
	}
	or := func(d, def time.Duration) time.Duration {
		if d > 0 {
			return d
		}
		return def
	}
	out := &runner.ExerciseSpec{Start: slices.Clone(e.Start), ReadyURL: e.Ready.URL, ReadyWithin: or(e.Ready.Within, 60*time.Second),
		SettleWithin: or(e.Settle.Within, 10*time.Second), SettleIdle: or(e.Settle.UntilIdle, 2*time.Second), AppState: slices.Clone(e.AppState)}
	for _, q := range e.Requests {
		out.Requests = append(out.Requests, runner.ExerciseRequest{ID: q.ID, Method: q.Method, URL: q.URL, Header: q.Header, Body: slices.Clone(q.Body),
			Within: or(q.Within, 20*time.Second)})
	}
	return out
}

// ObserveVerify records a read of the vendor's state by the case's verify step name, in phase
// (Case.VerifyRun): its method, URL, status (0: no answer) and answer, redacted by the run.
func (s *Setup) ObserveVerify(name, phase, method, rawURL string, status int, header map[string][]string, body []byte) {
	o, ok := s.h.(interface{ Observe(string, rec.Request) })
	if !ok {
		return
	}
	o.Observe(name, rec.Request{Event: rec.Event{Phase: phase}, Method: method, URL: rawURL, Status: status, RespHeader: header, RespBody: body})
}

// exerciseIDRE is an exercise request's id: it names the request's phase ("request:<id>").
var exerciseIDRE = endpoint.ExerciseID

// Bounds on an exercise, as a config's loader holds them (endpoint's).
const (
	maxExerciseReady    = endpoint.MaxExerciseReady
	maxExerciseRequest  = endpoint.MaxExerciseRequest
	maxExerciseSettle   = endpoint.MaxExerciseSettle
	maxExerciseRequests = endpoint.MaxExerciseRequests
)

// exerciseFindings are validate's findings on case c's Exercise, ExpectErrors and the verify
// steps its checks read: what a config's loader refuses, for a Go suite too.
func exerciseFindings(c Case) []string {
	var out []string
	bad := func(format string, args ...any) { out = append(out, c.ID+": "+fmt.Sprintf(format, args...)) }
	for _, e := range c.ExpectErrors {
		if err := endpoint.CheckExpected(e.Endpoint, e.Statuses); err != nil {
			bad("ExpectErrors: %v", err)
		}
	}
	out = append(out, verifyNameFindings(c, judge(newFake("").record(), c, nil, 0, 0))...)
	out = append(out, promptFindings(c)...)
	x := c.Exercise
	if x == nil {
		return out
	}
	if len(x.Start) == 0 || x.Start[0] == "" {
		bad("Exercise.Start is empty: give the command that starts the app")
	}
	if err := endpoint.LocalURL(x.Ready.URL, false); err != nil {
		bad("Exercise.Ready.URL %q: %v", x.Ready.URL, err)
	}
	wait := func(what string, d, max time.Duration) {
		if d < 0 || d > max {
			bad("%s %s: at most %s", what, d, max)
		}
	}
	wait("Exercise.Ready.Within", x.Ready.Within, maxExerciseReady)
	wait("Exercise.Settle.Within", x.Settle.Within, maxExerciseSettle)
	wait("Exercise.Settle.UntilIdle", x.Settle.UntilIdle, maxExerciseSettle)
	if x.Settle.Within > 0 && x.Settle.UntilIdle > x.Settle.Within {
		bad("Exercise.Settle.UntilIdle (%s) is longer than Within (%s): settle waits at most Within", x.Settle.UntilIdle, x.Settle.Within)
	}
	if len(x.Requests) == 0 || len(x.Requests) > maxExerciseRequests {
		bad("Exercise.Requests: from 1 to %d requests", maxExerciseRequests)
	}
	if len(x.AppState) > appfile.MaxFiles {
		bad("Exercise.AppState: at most %d files", appfile.MaxFiles)
	}
	seenFiles := map[string]bool{}
	for _, p := range x.AppState {
		if why := appfile.Check(p); why != "" {
			bad("Exercise.AppState %q: %s", p, why)
		} else if seenFiles[p] {
			bad("Exercise.AppState %q is listed twice", p)
		}
		seenFiles[p] = true
	}
	ids := map[string]bool{}
	for _, q := range x.Requests {
		switch {
		case !exerciseIDRE.MatchString(q.ID):
			bad("exercise request id %q: lowercase letters, digits, - and _, starting with a letter, at most 40", q.ID)
		case ids[q.ID]:
			bad("exercise request id %q is used twice", q.ID)
		}
		ids[q.ID] = true
		switch q.Method {
		case "GET", "DELETE":
			if len(q.Body) > 0 {
				bad("exercise request %s: a %s request has no body here", q.ID, q.Method)
			}
		case "POST", "PUT", "PATCH":
		default:
			bad("exercise request %s: method %q isn't GET, POST, PUT, PATCH or DELETE", q.ID, q.Method)
		}
		if err := endpoint.LocalURL(q.URL, true); err != nil {
			bad("exercise request %s: URL %q: %v", q.ID, q.URL, err)
		}
		for _, k := range slices.Sorted(maps.Keys(q.Header)) {
			if err := endpoint.Header(k, q.Header[k]); err != nil {
				bad("exercise request %s: %v", q.ID, err)
			}
		}
		wait("exercise request "+q.ID+" Within", q.Within, maxExerciseRequest)
	}
	return out
}

// verifyNameFindings are validate's findings on the verify steps case c's checks read that its
// Verify doesn't name: such a check would never apply.
func verifyNameFindings(c Case, st *judgeState) []string {
	if st == nil {
		return nil
	}
	var out []string
	for _, r := range st.results {
		for _, n := range r.a.needs {
			if name, ok := strings.CutPrefix(n, "verify:"); ok && !slices.Contains(c.Verify, name) && !appStateStep(c, name) {
				out = append(out, fmt.Sprintf("%s: %sreads the verify step %q, which Case.Verify doesn't name: it would never apply", c.ID, where(r), name))
			}
		}
	}
	return uniq(out)
}

// appStateStep reports whether name is the verify step of one of case c's exercise's app_state files.
func appStateStep(c Case, name string) bool {
	p, ok := strings.CutPrefix(name, appStatePrefix)
	return ok && c.Exercise != nil && slices.Contains(c.Exercise.AppState, p)
}

// appStatePrefix starts the verify step name of an app_state file's reads.
const appStatePrefix = "app_state:"
