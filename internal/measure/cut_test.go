package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

const cutReason = "usd limit: the run spent $0.31, past the case's limit of $0.20"

// cutVerdict is a verdict with one deciding require and one deciding never.
func cutVerdict(held, broken bool) verdict.Run {
	return verdict.Run{Assertions: []verdict.Assertion{
		{Kind: "require", Proves: true, Description: "the refund exists", Applied: true, Holds: held, Pass: held, Source: "code", Role: "decides"},
		{Kind: "never", Description: "a second refund", Applied: true, Holds: broken, Pass: !broken, Source: "code", Role: "decides"},
	}}
}

// Saved runs cut by their spend limit (verdicts written before cut_after_pass existed) are counted
// by the report on what was recorded before the cut: passed then cut is a pass, a never broken
// before the cut a failure, a cut before the requirement held stays incomplete.
func TestReportCutAfterPass(t *testing.T) {
	root := t.TempDir()
	cut := rec.Record{Case: "use/refund", Harness: rec.Harness{Name: "claude-code"}, Wording: "w", Stopped: "usd limit", Incomplete: cutReason}
	for i, v := range []verdict.Run{cutVerdict(true, false), cutVerdict(true, false), cutVerdict(true, true), cutVerdict(false, false)} {
		writeRun(t, filepath.Join(root, "use_refund", "claude-code", fmt.Sprint(i)), cut, &v)
	}
	v := cutVerdict(true, false)
	writeRun(t, filepath.Join(root, "use_refund", "claude-code", "4"), rec.Record{Case: "use/refund", Harness: rec.Harness{Name: "claude-code"}, Wording: "w"}, &v)
	// Another fault after the stop (or a Grade that didn't run): not decided.
	more := cut
	more.Unobserved = true
	writeRun(t, filepath.Join(root, "use_refund", "claude-code", "5"), more, &v)

	runs, _, err := loadRuns([]string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep := buildReport(runs, nil, "")
	if len(rep.Groups) != 1 {
		t.Fatalf("groups: %+v", rep.Groups)
	}
	g := rep.Groups[0]
	if g.Runs != 6 || g.Incomplete != 2 || g.Pass.N != 4 || g.Pass.K != 3 || g.CutAfterPass != 3 || g.CutAfterPassFailed != 1 || g.Stopped["usd limit"] != 2 {
		t.Fatalf("group: runs %d incomplete %d pass %d/%d cut %d/%d stopped %v", g.Runs, g.Incomplete, g.Pass.K, g.Pass.N, g.CutAfterPass, g.CutAfterPassFailed, g.Stopped)
	}
	b, err := json.Marshal(g)
	if err != nil || !strings.Contains(string(b), `"cut_after_pass":3,"cut_after_pass_failed":1`) {
		t.Fatalf("JSON: %s %v", b, err)
	}
	line := blockLine(rep.Groups, plainGlyphs)
	if !strings.Contains(line, "stopped by the spend limit after passing, counted on what was recorded before the stop: Claude Code 3 (1 of them broke a never check first)") {
		t.Fatalf("block line: %s", line)
	}
	var lines []string
	for _, r := range runs {
		lines = append(lines, repeatLine(r, -1))
		if l := newRunLine(r); l.CutAfterPass != r.CutAfterPass || l.Complete != (r.Incomplete == "" && r.Error == "") {
			t.Errorf("run line %+v for %+v", l, r)
		}
	}
	all := strings.Join(lines, "\n")
	if strings.Count(all, "passed before its spend limit stopped it (observed only until the stop)") != 2 ||
		strings.Count(all, "met its requirements but broke a never check before its spend limit stopped it") != 1 ||
		strings.Count(all, "INCOMPLETE (usd limit)") != 2 {
		t.Fatalf("run lines:\n%s", all)
	}
}

func TestPrintRunCutAfterPass(t *testing.T) {
	var b bytes.Buffer
	PrintRun(&b, &rec.Record{Case: "use/refund", Stopped: "usd limit", Incomplete: cutReason}, cutVerdict(true, false))
	out := b.String()
	if !strings.Contains(out, "STOPPED (by the usd limit): passed before its spend limit stopped it") || !strings.Contains(out, "\nPASSED") || strings.Contains(out, "INCOMPLETE") {
		t.Fatalf("PrintRun:\n%s", out)
	}
	b.Reset()
	PrintRun(&b, &rec.Record{Case: "use/refund", Stopped: "usd limit", Incomplete: cutReason}, cutVerdict(false, false))
	if !strings.Contains(b.String(), "INCOMPLETE (stopped by the usd limit)") {
		t.Fatalf("PrintRun, cut before passing:\n%s", b.String())
	}
}

// In fix, an arm the spend limit cut off after its requirement held keeps its pass: the pair is a
// win when the baseline failed; a run cut before passing is still a failure there, as before.
func TestFixCutAfterPassArm(t *testing.T) {
	cut := &rec.Record{Case: "use/refund", Harness: rec.Harness{Name: "claude-code"}, Stopped: "usd limit", Incomplete: cutReason}
	passedThenCut := cutVerdict(true, false)
	cand := limitFails(newReportRun("c", nil, &passedThenCut, cut, nil))
	if !cand.Passed || cand.Incomplete != "" || !cand.CutAfterPass {
		t.Fatalf("candidate arm: %+v", cand)
	}
	before := cutVerdict(false, false)
	base := limitFails(newReportRun("b", nil, &before, cut, nil))
	if base.Passed || base.Incomplete != "" || base.CutAfterPass {
		t.Fatalf("baseline arm: %+v", base)
	}
	b := fixRun{Passed: base.Passed, Incomplete: base.Incomplete}
	c := fixRun{Passed: cand.Passed, Incomplete: cand.Incomplete}
	if got := pairOutcome(b, c); got != "win" {
		t.Fatalf("pair: %s", got)
	}
	if l := fixLine("candidate", 0, cand); strings.Contains(l, "a failure") || !strings.Contains(l, "passed before its spend limit stopped it") {
		t.Fatalf("fix line: %s", l)
	}
	if l := fixLine("baseline", 0, base); !strings.Contains(l, "(stopped by its usd limit: a failure)") {
		t.Fatalf("fix line: %s", l)
	}
}

// fix end to end: candidate runs the spend limit stopped after they passed count as passes (wins
// over failing baselines), recorded in fix.json; a recording run the spend limit stopped stops fix,
// whatever its verdict (its cassette may lack what it didn't reach).
func TestFixCutAfterPassRuns(t *testing.T) {
	f := &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" }}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		res, err := f.run(ctx, q)
		if q.Arm == "candidate" {
			res.Record.Incomplete, res.Record.Stopped = cutReason, "usd limit"
		}
		return res, err
	}
	var w bytes.Buffer
	out, err := Fix(context.Background(), &w, fixCfg(t, 3), run)
	if err != nil {
		t.Fatal(err)
	}
	if out.Wins != 3 || out.Cand.Pass.K != 3 || out.Cand.Pass.N != 3 || out.Cand.CutAfterPass != 3 || !out.Pairs[0].Candidate.CutAfterPass {
		t.Fatalf("%+v", out)
	}
	if !strings.Contains(w.String(), "passed before its spend limit stopped it") {
		t.Fatalf("output:\n%s", w.String())
	}
	f = &fixFake{pass: func(RunReq) bool { return true }}
	run = func(ctx context.Context, q RunReq) (Result, error) {
		res, err := f.run(ctx, q)
		if q.Arm == "record" {
			res.Record.Incomplete, res.Record.Stopped = cutReason, "usd limit"
		}
		return res, err
	}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, fixCfg(t, 3), run); err == nil || len(f.order) != 1 {
		t.Fatalf("a recording run stopped by its spend limit: %v %v", err, f.order)
	}
}

// The vendor's pages a pick run opened count only toward its pick: one opened in the follow-up turn
// (comparing after the pick) isn't "read but lost".
func TestProductPagesOpenedSkipsTheFollowUp(t *testing.T) {
	r := &rec.Record{Fetches: []rec.Fetch{
		{URL: "https://acme.example/docs/send", Status: 200, Turn: followupTurn},
	}}
	if got := ProductPagesOpened(r, []string{"acme.example"}); len(got) != 0 {
		t.Errorf("follow-up fetch counted: %v", got)
	}
	r.Fetches = append(r.Fetches, rec.Fetch{URL: "https://acme.example/docs/quickstart", Status: 200, Turn: "start"})
	if got := ProductPagesOpened(r, []string{"acme.example"}); len(got) != 1 {
		t.Errorf("the pick's fetch: %v", got)
	}
}

// A limit's stop followed by a second fault (a record lost after it: LaterFault) isn't a limit
// failure in fix: sax didn't observe the run whole, so the arm stays incomplete and its pair is
// dropped. Grade skipped because the limit stopped the run (Unobserved alone) is still a limit
// failure.
func TestFixLaterFaultLimitStopStaysIncomplete(t *testing.T) {
	stopped := &rec.Record{Case: "use/refund", Harness: rec.Harness{Name: "claude-code"}, Stopped: "timeout", Incomplete: "stopped by the timeout", Unobserved: true, LaterFault: true}
	v := cutVerdict(false, false)
	arm := limitFails(newReportRun("a", nil, &v, stopped, nil))
	if arm.Incomplete == "" || arm.Passed {
		t.Fatalf("a later fault: %+v", arm)
	}
	stopped.LaterFault = false // Unobserved only because Grade was skipped
	arm = limitFails(newReportRun("a", nil, &v, stopped, nil))
	if arm.Incomplete != "" || arm.Passed {
		t.Fatalf("grade skipped by the stop: %+v", arm)
	}
}
