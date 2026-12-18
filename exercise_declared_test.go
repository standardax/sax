package sax

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// An exercise answer counts only as the case's declared request at its place (its ID, method and
// URL): the app's calls in the phase of an answer the case never declared, out of order, or sent
// another way don't witness the task, and neither does such an answer in a local case.
func TestExerciseAnswersMustBeDeclared(t *testing.T) {
	run := func(id, method, url string) string {
		f := newFake("")
		f.Reply("start", "Done.")
		f.ExerciseRequest(PhaseRequest(id), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/2"}`)
		f.ExerciseAnswer(id, method, url, 302, "")
		v, _ := stateOf(t, f, portalCase(true, func(t *T, r *Record) {
			t.Require(portalSessions(r.Exercise().Requests().Phase(PhaseRequest(id))).Exists())
		}))
		return v.State + " (" + v.StateWhy + ")"
	}
	if got := run("portal", "POST", "http://localhost:3000/billing/portal"); !strings.HasPrefix(got, verdict.StatePass+" ") {
		t.Errorf("declared: %s", got)
	}
	for name, a := range map[string][3]string{
		"another id":     {"other", "POST", "http://localhost:3000/billing/portal"},
		"another method": {"portal", "GET", "http://localhost:3000/billing/portal"},
		"another path":   {"portal", "POST", "http://localhost:3000/admin"},
	} {
		if got := run(a[0], a[1], a[2]); strings.HasPrefix(got, verdict.StatePass+" ") {
			t.Errorf("%s: %s", name, got)
		}
	}
	// Local: an answer whose URL isn't the declared request's isn't eligible, whatever it holds.
	r := echoed(200, `{"ref": "`+localToken+`"}`, "", "").record()
	r.exerciseCase, r.localCase = true, true
	c := localCase(true, nil)
	r.exerciseDecl = c.Exercise
	if !r.localAnswer(0) {
		t.Error("the declared echo isn't a local answer")
	}
	r.r.Exercise.Answers[0].URL = "http://localhost:3000/other"
	if r.localAnswer(0) {
		t.Error("an undeclared answer is a local answer")
	}
}
