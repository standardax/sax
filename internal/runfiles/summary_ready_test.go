package runfiles

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// readiness is a readiness with each check's result, its parts one each ("read", "key", "wall").
func readiness(result, docs, request, wall string) *verdict.Readiness {
	part := func(name, r string) verdict.ReadyCheck {
		return verdict.ReadyCheck{Result: verdict.Combine(r), Parts: []verdict.ReadyPart{{Part: name, Result: r, Basis: verdict.BasisFact}}}
	}
	return &verdict.Readiness{Result: result, Rules: verdict.ReadyRules,
		Checks: verdict.ReadyChecks{Docs: part("read", docs), Request: part("key", request), AuthWall: part("wall", wall)}}
}

// readyAtt is a keyless attempt with readiness r (nil: none) in state.
func readyAtt(task, h, state string, r *verdict.Readiness) SummaryAttempt {
	a := att(task, h, ModeKeyless, state)
	if r != nil {
		a.Ready, a.ReadyFailed, a.Readiness, a.ReadyEligible = r.Result, ReadyFailedParts(r), r, true
	}
	return a
}

// TestSummarizeReady: readiness counted by its own cells, apart from every state: ready, not
// ready and unknown of the assessed, a void attempt void, one of a task that needs the key with
// none not assessed; a task that doesn't need it left out; keyed attempts never counted.
func TestSummarizeReady(t *testing.T) {
	ready := readiness(verdict.ReadyReady, verdict.ReadyHeld, verdict.ReadyHeld, verdict.ReadyHeld)
	notReady := readiness(verdict.ReadyNotReady, verdict.ReadyFailed, verdict.ReadyHeld, verdict.ReadyUnknown)
	unknown := readiness(verdict.ReadyUnknown, verdict.ReadyHeld, verdict.ReadyUnknown, verdict.ReadyUnknown)
	blocked := readiness(verdict.ReadyNotReady, verdict.ReadyHeld, verdict.ReadyHeld, verdict.ReadyHeld)
	blocked.BlockedBy = "state"
	na := readiness(verdict.ReadyUnknown, verdict.ReadyHeld, verdict.ReadyHeld, verdict.ReadyNotApplicable)
	as := []SummaryAttempt{
		readyAtt("send", "codex", verdict.StateNotGraded, ready),
		readyAtt("send", "codex", verdict.StateNotGraded, notReady),
		readyAtt("send", "claude-code", verdict.StateNotGraded, unknown),
		readyAtt("send", "claude-code", verdict.StateFail, blocked),
		readyAtt("send", "claude-code", verdict.StateVoid, nil),
		readyAtt("send", "agy", verdict.StateNotGraded, nil), // graded before readiness
		readyAtt("list", "codex", verdict.StateNotGraded, na),
		readyAtt("local", "codex", verdict.StateNotGraded, nil), // needs no key: never counted
		att("send", "codex", "keyed", verdict.StatePass),        // keyed: never counted
		readyAtt("local", "codex", verdict.StateNotGraded, nil),
	}
	plan := []PlannedAttempts{plan("send", "codex", ModeKeyless, 2), plan("send", "claude-code", ModeKeyless, 3),
		plan("send", "agy", ModeKeyless, 1), plan("list", "codex", ModeKeyless, 1), plan("local", "codex", ModeKeyless, 2),
		plan("send", "codex", "keyed", 1)}
	s := SummarizeReady(as, plan)
	if s == nil {
		t.Fatal("nil")
	}
	if s.Ready != 1 || s.NotReady != 2 || s.Unknown != 2 || s.Assessed != 5 || s.NotAssessed != 1 || s.Void != 1 || s.BlockedByState != 1 {
		t.Errorf("counts %+v", s)
	}
	if s.Rate == nil || *s.Rate != 1.0/3 {
		t.Errorf("rate %v", s.Rate)
	}
	c := s.Checks
	if c.Docs != (ReadyCheckCounts{Held: 4, Failed: 1}) || c.Request != (ReadyCheckCounts{Held: 4, Unknown: 1}) ||
		c.AuthWall.Held != 3 || c.AuthWall.Unknown != 2 || c.AuthWall.NotApplicable == nil || *c.AuthWall.NotApplicable != 1 {
		t.Errorf("checks %+v %+v %+v (na %v)", c.Docs, c.Request, c.AuthWall, c.AuthWall.NotApplicable)
	}
	if !reflect.DeepEqual(s.FailedParts, map[string]int{"docs.read": 1}) {
		t.Errorf("failed parts %v", s.FailedParts)
	}
	want := []ReadyCell{{Task: "send", Harness: "codex", Planned: 2, Ready: 1, NotReady: 1},
		{Task: "send", Harness: "claude-code", Planned: 3, NotReady: 1, Unknown: 1, Void: 1},
		{Task: "send", Harness: "agy", Planned: 1, NotAssessed: 1},
		{Task: "list", Harness: "codex", Planned: 1, Unknown: 1}}
	if !reflect.DeepEqual(s.Cells, want) {
		t.Errorf("cells\n got %+v\nwant %+v", s.Cells, want)
	}
	// JSON: docs and request carry no not_applicable; auth_wall does.
	b, _ := json.Marshal(s.Checks)
	if strings.Count(string(b), "not_applicable") != 1 {
		t.Errorf("checks JSON %s", b)
	}
}

// TestSummarizeReadyEligible: a task the caller knows decides; a task planned keyless whose every
// attempt was void, or none made, stays (so a coverage gate never loses it); one that ran with no
// readiness anywhere is left out; nothing eligible is nil; an unknown readiness's failed check
// counts unknown and tallies no failed part.
func TestSummarizeReadyEligible(t *testing.T) {
	void := readyAtt("send", "codex", verdict.StateVoid, nil)
	if s := SummarizeReady([]SummaryAttempt{void}, []PlannedAttempts{plan("send", "codex", ModeKeyless, 2), plan("list", "codex", ModeKeyless, 1)}); s == nil ||
		len(s.Cells) != 2 || s.Void != 1 || s.Cells[1].Made() != 0 || s.Cells[1].Planned != 1 {
		t.Errorf("all void and none made: %+v", s)
	}
	ran := readyAtt("local", "codex", verdict.StateNotGraded, nil)
	if s := SummarizeReady([]SummaryAttempt{ran}, []PlannedAttempts{plan("local", "codex", ModeKeyless, 1)}); s != nil {
		t.Errorf("a task that ran with no readiness: %+v", s)
	}
	if s := SummarizeReadyKnown([]SummaryAttempt{ran}, []PlannedAttempts{plan("local", "codex", ModeKeyless, 1)}, map[string]bool{"local": true}); s == nil || s.NotAssessed != 1 {
		t.Errorf("a known task's legacy attempt: %+v", s)
	}
	if s := SummarizeReadyKnown([]SummaryAttempt{void}, []PlannedAttempts{plan("send", "codex", ModeKeyless, 1)}, map[string]bool{"send": false}); s != nil {
		t.Errorf("a task known not to need the key: %+v", s)
	}
	if s := SummarizeReadyKnown(nil, nil, map[string]bool{"send": true}); s != nil {
		t.Errorf("a known task never planned or made: %+v", s)
	}
	// An attempt never judged (no verdict) beside a judged one with a readiness: its task stays,
	// counted not assessed, so a gate never judges without it.
	unjudged := readyAtt("list", "codex", verdict.StateNotGraded, nil)
	unjudged.Unjudged = true
	if s := SummarizeReady([]SummaryAttempt{readyAtt("send", "codex", verdict.StateNotGraded, readiness(verdict.ReadyReady, "held", "held", "held")), unjudged},
		[]PlannedAttempts{plan("send", "codex", ModeKeyless, 1), plan("list", "codex", ModeKeyless, 1)}); s == nil || s.NotAssessed != 1 || len(s.Cells) != 2 || s.Cells[1].Decided() != 0 {
		t.Errorf("an unjudged task: %+v", s)
	}
	errored := readiness(verdict.ReadyUnknown, verdict.ReadyFailed, verdict.ReadyHeld, verdict.ReadyHeld)
	s := SummarizeReady([]SummaryAttempt{readyAtt("send", "codex", verdict.StateFail, errored)}, nil)
	if s == nil || s.Checks.Docs.Failed != 0 || s.Checks.Docs.Unknown != 1 || s.FailedParts != nil || s.Unknown != 1 {
		t.Errorf("an unknown readiness: %+v", s)
	}
}

// TestSummaryAttemptReady: SummaryAttemptOf carries the settled readiness, its result and failed
// parts; a void verdict's or a pick's never.
func TestSummaryAttemptReady(t *testing.T) {
	r := readiness(verdict.ReadyNotReady, verdict.ReadyFailed, verdict.ReadyFailed, verdict.ReadyHeld)
	v := &verdict.Run{SchemaVersion: verdict.SchemaVersion, State: verdict.StateNotGraded, Keyless: true, ReadyUpToAuth: r}
	a := SummaryAttemptOf("send", "codex", ModeKeyless, &rec.Record{}, v)
	if a.Ready != verdict.ReadyNotReady || !reflect.DeepEqual(a.ReadyFailed, []string{"docs.read", "request.key"}) || a.Readiness != r || !a.ReadyEligible {
		t.Errorf("%+v", a)
	}
	for _, v := range []*verdict.Run{{State: verdict.StateVoid, ReadyUpToAuth: r}, {State: verdict.StateNoVerdict, Pick: true, ReadyUpToAuth: r}} {
		if a := SummaryAttemptOf("send", "codex", ModeKeyless, &rec.Record{}, v); a.Readiness != nil || a.Ready != "" {
			t.Errorf("%s: %+v", v.State, a)
		}
	}
	if w := ReadyWords(r); w != "stuck before the key (docs, request)" {
		t.Errorf("words %q", w)
	}
	b := *r
	b.Checks = verdict.ReadyChecks{}
	b.BlockedBy = "state"
	for r, want := range map[*verdict.Readiness]string{&b: "stuck before the key (state)", nil: "",
		readiness(verdict.ReadyReady, "held", "held", "held"): "got to the key", readiness(verdict.ReadyUnknown, "held", "unknown", "held"): "can't tell"} {
		if w := ReadyWords(r); w != want {
			t.Errorf("words %q, want %q", w, want)
		}
	}
}
