package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// exLine is a proxy line of the app's (stamped) or the agent's container's (unstamped), at offset
// at from the run's start.
func exLine(r *run, at time.Duration, method, source, phase string) proxy.Line {
	return proxy.Line{T: r.rec.Started.Add(at), Request: rec.Request{Event: rec.Event{Source: source, Phase: phase},
		Method: method, URL: "https://api.billing.example/v1/x", Status: 200}}
}

// The app is frozen, and the freeze checked, before the window closes: the shutdown phase is
// written after it, never while the app still runs (U21).
func TestExerciseFreezesBeforeShutdown(t *testing.T) {
	a := &fakeApp{readyAfter: 1, status: "200"}
	r := a.runner()
	sb := &exSandbox{order: &a.order}
	r.sb = sb
	r.spec.Exercise = exerciseSpecFor()
	r.exercise()
	got := strings.Join(a.order, ",")
	if !strings.Contains(got, "freeze,phase:shutdown") || r.rec.Exercise.Void != "" {
		t.Errorf("order %q, exercise %+v", got, r.rec.Exercise)
	}
}

// A freeze that fails (a process of the agent's user still running after its rounds) voids the
// exercise, and no read after is made (U21).
func TestExerciseFreezeFailureVoids(t *testing.T) {
	a := &fakeApp{readyAfter: 1, status: "200", freezeExit: 1}
	r := a.runner()
	r.spec.Exercise = exerciseSpecFor()
	var phases []string
	r.hooks.Verify = func(h SetupHandle, phase string) error { phases = append(phases, phase); return nil }
	r.exercise()
	if e := r.rec.Exercise; e.Void == "" || !strings.Contains(e.Void, "frozen") || strings.Join(phases, ",") != PhaseBefore {
		t.Errorf("exercise %+v, verify phases %q", e, phases)
	}
}

// An app that exits once it answered the requests failed the exercise, though every answer came
// back (U40).
func TestExerciseAppExitAfterAnswering(t *testing.T) {
	a := &fakeApp{readyAfter: 1, status: "200", diesLater: true}
	r := a.runner()
	r.spec.Exercise = exerciseSpecFor()
	r.exercise()
	if e := r.rec.Exercise; !strings.Contains(e.Failed, "exited after it answered") || e.Void != "" || len(e.Answers) != 1 {
		t.Errorf("exercise %+v", e)
	}
}

// A line of the app's the proxy writes while sax waits for it to go quiet is the exercise's; one
// it writes after the exercise's lines were taken (during Grade, after the stop) goes with them
// too, and voids the exercise: the never checks would otherwise miss it (U7).
func TestExerciseLateLines(t *testing.T) {
	a := &fakeApp{readyAfter: 1, status: "200"}
	r := a.runner()
	sb := &exSandbox{}
	r.sb = sb
	r.spec.Exercise = exerciseSpecFor()
	stamped := false
	sb.onRead = func(int) {
		// Once the app is stopped (its group sent SIGTERM), an exchange in flight finishes.
		if a.termed && !stamped {
			stamped = true
			sb.lines = append(sb.lines, exLine(r, time.Since(r.rec.Started), "POST", SourceExercise, "settle"))
		}
	}
	r.exercise()
	e := r.rec.Exercise
	if e.Void != "" || len(e.Requests) != 1 {
		t.Fatalf("exercise %+v", e)
	}
	// Grade's read, then the stop's: a stamped line now voids it.
	sb.lines = append(sb.lines, exLine(r, e.End-time.Millisecond, "DELETE", SourceExercise, "settle"))
	r.collected = true
	r.lateRequests()
	if e.Void == "" || len(e.Requests) != 2 || e.Requests[0].Method != "DELETE" || len(r.rec.Requests) != 0 {
		t.Errorf("exercise %+v, session %+v", e, r.rec.Requests)
	}
}

// A grading command's read of the proxy's lines never takes the app's late line as grading's:
// it goes with the exercise's, which is void (U7).
func TestExerciseLateLineDuringGrade(t *testing.T) {
	r := &run{ctx: context.Background(), rec: &rec.Record{Started: time.Now()}, exerciseCollected: true}
	r.rec.Exercise = &rec.Exercise{Ran: true}
	rest := r.lateExercise([]rec.Request{
		{Event: rec.Event{Source: SourceExercise, Phase: "request:portal", Turn: "t1"}, Method: "DELETE"},
		{Event: rec.Event{Source: "shell"}, Method: "GET"},
	})
	e := r.rec.Exercise
	if len(rest) != 1 || rest[0].Method != "GET" || len(e.Requests) != 1 || e.Requests[0].Turn != "" || e.Void == "" {
		t.Errorf("rest %+v, exercise %+v", rest, e)
	}
}

// Between the app's start and its stop only the app is left in the agent's container: a line
// the proxy didn't stamp (its file unread when the connection was accepted) voids the exercise.
// The proxy's own CONNECT refusals, the harness's lines and lines outside the window don't (U22).
func TestCollectExerciseUnstamped(t *testing.T) {
	for _, tc := range []struct {
		name string
		q    rec.Request
		void bool
	}{
		{"unstamped request", rec.Request{Event: rec.Event{Source: "shell", At: 5 * time.Second}, Method: "POST"}, true},
		{"CONNECT refusal", rec.Request{Event: rec.Event{Source: "shell", At: 5 * time.Second}, Method: "CONNECT"}, false},
		{"harness", rec.Request{Event: rec.Event{Source: "harness", At: 5 * time.Second}, Method: "POST", Harness: true}, false},
		{"before the start", rec.Request{Event: rec.Event{Source: "shell", At: time.Second}, Method: "POST"}, false},
		{"after the stop", rec.Request{Event: rec.Event{Source: "shell", At: 20 * time.Second}, Method: "POST"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &run{rec: &rec.Record{}}
			r.exerciseLines = []rec.Request{tc.q}
			e := &rec.Exercise{Start: 2 * time.Second, Stopping: 10 * time.Second}
			r.collectExercise(e)
			if (e.Void != "") != tc.void {
				t.Errorf("void %q, want %v", e.Void, tc.void)
			}
		})
	}
}

// curl's dump of a chunked answer with trailers: the headers are the final response's, after a
// 1xx, never the trailers' block (U44).
func TestParseHeadersTrailers(t *testing.T) {
	dump := "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 302 Found\r\nLocation: https://portal.billing.example/login\r\n" +
		"Transfer-Encoding: chunked\r\n\r\nX-Checksum: abc\r\n\r\n"
	h := parseHeaders([]byte(dump))
	if h["Location"] == nil || h["X-Checksum"] != nil || h["Transfer-Encoding"] == nil {
		t.Errorf("headers %v", h)
	}
}

// The app's part of the exercise is bounded whatever its declared waits add up to (U60).
func TestExerciseRunBudgetBounded(t *testing.T) {
	spec := exerciseSpecFor()
	for i := 0; i < 20; i++ {
		spec.Requests = append(spec.Requests, ExerciseRequest{ID: "r", Within: 300 * time.Second})
	}
	spec.ReadyWithin, spec.SettleWithin = 10*time.Minute, 2*time.Minute
	if got := exerciseRunBudget(spec); got != exerciseMaxRun {
		t.Errorf("run budget %s, want %s", got, exerciseMaxRun)
	}
	if got := exerciseBudget(spec); got != exerciseMaxRun+exerciseTeardown+exerciseStopTimeout+exerciseQuietMax {
		t.Errorf("budget %s", got)
	}
}

// The run's token is made only when the exercise begins, after the agent's processes were
// stopped: never when the run is set up, where a Drive hook could read it (U54).
func TestRunTokenNotBeforeTheExercise(t *testing.T) {
	r, err := newRun(context.Background(), Spec{CaseID: "c", Harness: "claude-code", Exercise: exerciseSpecFor()}, Hooks{}, lookupHarness("claude-code"))
	if err != nil {
		t.Fatal(err)
	}
	if r.rec.RunToken != "" {
		t.Errorf("token %q before the exercise", r.rec.RunToken)
	}
}
