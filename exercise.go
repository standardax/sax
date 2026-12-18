package sax

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/runner"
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
// A call ending in one doesn't count toward the rule that the agent used its key.
type ExpectedError struct {
	Endpoint string
	Statuses []int
}

// matches reports whether e expects status for a request q.
func (e ExpectedError) matches(q Request) bool {
	if q.URL == nil || !slices.Contains(e.Statuses, q.Status) {
		return false
	}
	m, p, _ := strings.Cut(e.Endpoint, " ")
	return (m == "*" || strings.EqualFold(m, q.Method)) && endpointPathMatches(p, q.URL.EscapedPath())
}

// endpointPathMatches reports whether path matches pattern: literal segments, {name} for one
// segment, a trailing /* for the rest; a trailing slash is ignored.
func endpointPathMatches(pattern, path string) bool {
	ps := strings.Split(strings.Trim(pattern, "/"), "/")
	ss := strings.Split(strings.Trim(path, "/"), "/")
	for i, p := range ps {
		if p == "*" && i == len(ps)-1 {
			return len(ss) >= i
		}
		if i >= len(ss) {
			return false
		}
		seg, err := url.PathUnescape(ss[i])
		if err != nil {
			seg = ss[i]
		}
		if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
			if seg == "" {
				return false
			}
			continue
		}
		if p != seg {
			return false
		}
	}
	return len(ps) == len(ss)
}

// expectedError reports whether q ended in an error the case expects.
func (r *Record) expectedError(q Request) bool {
	return r != nil && slices.ContainsFunc(r.expectErrors, func(e ExpectedError) bool { return e.matches(q) })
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
	s.spec.needs = []string{"exercise"}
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
	s.spec.needs = []string{"exercise"}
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
	s.spec.base = runfiles.ReadsActivity
	s.spec.needs = []string{"verify:" + name}
	return Requests{s}
}

// Phase keeps the requests made in one of phases (PhaseStartup, PhaseRequest(id), PhaseSettle,
// PhaseBefore, PhaseAfter); "request:*" stands for every request's phase.
func (x Requests) Phase(phases ...string) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "in the "+joinOr(quoteAll(phases), "or")+" phase").orInvalid(noneGiven(len(phases), "Phase()", "phase")),
		predEval(func(e *Request, _ *evMeta) bool { return phaseIn(e.Phase, phases) }),
		func(s *synth, _ *reqDraft) bool {
			return s.fail("a phase is sax's own: an exercise's or a verify read's")
		}))}
}

// phaseIn reports whether phase is one of phases ("request:*": any request's phase).
func phaseIn(phase string, phases []string) bool {
	for _, p := range phases {
		if p == phase || p == rec.PhaseRequestPrefix+"*" && strings.HasPrefix(phase, rec.PhaseRequestPrefix) {
			return true
		}
	}
	return false
}

// ExpectedError keeps the requests that ended in an error the case's task asks for on purpose
// (Case.ExpectErrors).
func (x Requests) ExpectedError() Requests {
	return Requests{x.with(reqFilt(words(slotQual, "ending in an error the task asks for"),
		predEval(func(e *Request, _ *evMeta) bool { return x.rec.expectedError(*e) }),
		func(s *synth, _ *reqDraft) bool {
			return s.fail("an expected error is the case's: give the assertion ProvedBy")
		}))}
}

// Transition holds when the vendor's state changed as the task asks, as sax's verify step name read
// it: its read before matched before and not after, and its read after matched after. A read
// whose URL holds the run's token reads an object the exercise made, so it needs no read before
// (a transition from absent). It proves the case's task (sax's own reads of the vendor) when the
// change is the work's: in a case with an Exercise, both reads bound the exercise; without one,
// the agent made an answered write to the vendor between them (a change the vendor made on its own
// never proves a task where the agent only read).
func (r *Record) Transition(name string, before, after func(Requests) Requests) Assertion {
	desc := "the vendor's state read by " + strconv.Quote(name) + " changed as the task asks"
	inv := ""
	if before == nil || after == nil || name == "" {
		inv = "Transition needs a verify step's name and both conditions"
	}
	return Assertion{desc: desc, invalid: inv, reads: runfiles.ReadsVendorState, proves: runfiles.ReadsTransition,
		needs: []string{"verify:" + name},
		eval:  func(rr *Record) outcome { return rr.transition(name, before, after) }}
}

func (r *Record) transition(name string, before, after func(Requests) Requests) outcome {
	reads := r.VerifyReads(name)
	b, a := reads.Phase(PhaseBefore), reads.Phase(PhaseAfter)
	bq, hasBefore := b.Latest().First()
	aq, hasAfter := a.Latest().First()
	if !hasAfter {
		return outcome{why: "the verify step " + strconv.Quote(name) + " has no read after the work: sax didn't read the vendor's state"}
	}
	// The object the exercise made: the token in the read's path (not its query, which an endpoint
	// may ignore) or in what the vendor answered.
	tokenObj := r.r != nil && r.r.RunToken != "" && aq.URL != nil &&
		(strings.Contains(aq.URL.Path, r.r.RunToken) || strings.Contains(string(aq.RespBody), r.r.RunToken))
	if !after(a.Latest()).Exists().eval(r).ok {
		return outcome{why: "the read after doesn't show the change the task asks for", matched: refsOf(a.Latest())}
	}
	matched := refsOf(a.Latest())
	if !tokenObj {
		if !hasBefore {
			return outcome{why: "the verify step " + strconv.Quote(name) + " has no read before the work, so no change can be seen"}
		}
		lb := b.Latest()
		matched = append(refsOf(lb), matched...)
		if !before(lb).Exists().eval(r).ok {
			return outcome{why: "the read before doesn't show the starting state the task changes", matched: matched}
		}
		if after(lb).Exists().eval(r).ok {
			return outcome{why: "the state before already matched the state after: nothing changed", matched: matched}
		}
	}
	o := outcome{ok: true, matched: matched, dyn: true, held: runfiles.ReadsActivity}
	if r.transitionIsTheWork(bq.At, aq.At, tokenObj, hasBefore) {
		o.held, o.witnesses = runfiles.ReadsTransition, matched
	}
	return o
}

// transitionIsTheWork reports whether a change seen between a read before (at from, when there is
// one) and one after (at to) is the work's: with an exercise, the reads bound it (or the read after
// names the token's object); without one, the agent made an answered write between them.
func (r *Record) transitionIsTheWork(from, to time.Duration, tokenObj, hasBefore bool) bool {
	if r.exerciseCase {
		e := r.r.Exercise
		if e == nil || !e.Ran || to < e.End {
			return false
		}
		// The read before came after the agent's processes were stopped, so nothing the agent did
		// lies between the two reads.
		return tokenObj || hasBefore && from >= e.Isolated && from <= e.Start
	}
	if !hasBefore {
		return false
	}
	writes := r.Requests().Where(func(q Request) bool {
		return q.At > from && q.At < to && writeMethod(q) && r.answerOf(q)
	})
	return writes.Len() > 0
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

// exerciseClass reports whether proof class c may prove a case with an exercise: the exercised
// app's answered call, a transition across the exercise, or the evidence judge.
func exerciseClass(c string) bool {
	return c == runfiles.ReadsAnswer || c == runfiles.ReadsTransition || c == runfiles.ReadsJudgeEvidence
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
func exerciseFacts(r *Record, c Case, v *verdict.Run) {
	if r == nil || r.r == nil {
		return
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
	case e.Failed != "":
		v.ExerciseFailed = e.Failed
	}
	for i, q := range e.Requests {
		if q.Refused != "" {
			v.Faults = append(v.Faults, verdict.Fault{Kind: verdict.FaultSetup, Subkind: verdict.SubSax, Effect: verdict.FaultVoid,
				Evidence: []verdict.Event{{Kind: "exercise_request", Index: i}}, Note: "sax refused a request the exercised app made (" + q.Refused + ")"})
			break
		}
	}
}

// RunToken sets the run's token ({{run.token}}).
func (f *Fake) RunToken(token string) { f.r.RunToken = token }

// exercise is the fake's exercise, made (ran, from 100s to 200s) on first use.
func (f *Fake) exercise() *rec.Exercise {
	if f.r.Exercise == nil {
		f.r.Exercise = &rec.Exercise{Ran: true, Isolated: 99 * time.Second, Start: 100 * time.Second, End: 200 * time.Second, ReadyAt: 101 * time.Second}
	}
	return f.r.Exercise
}

// Exercise records that the case's exercise ran, from start to end (since the run's start), and
// failed (the app's fault) or void (sax's) for "" when it didn't.
func (f *Fake) Exercise(start, end time.Duration, failed, void string) {
	e := f.exercise()
	e.Isolated, e.Start, e.End, e.Failed, e.Void = start-time.Second, start, end, failed, void
	e.Ran = failed == "" && void == "" || e.Ran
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
// step name (a read sax couldn't make has status 0).
func (r *Record) verifyRead(name string) bool {
	if r == nil || r.r == nil {
		return false
	}
	var before, after bool
	for _, q := range r.r.Verify[name] {
		before = before || q.Phase == PhaseBefore && q.Status != 0
		after = after || q.Phase == PhaseAfter && q.Status != 0
	}
	return before && after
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
		SettleWithin: or(e.Settle.Within, 10*time.Second), SettleIdle: or(e.Settle.UntilIdle, 2*time.Second)}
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
