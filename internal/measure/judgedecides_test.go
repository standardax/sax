package measure

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// judgedVerdict has a deciding code require and a judged one deciding by roleBy (graded unless
// notGraded), and an advising judged one.
func judgedVerdict(pass bool, roleBy string, notGraded bool) verdict.Run {
	j := verdict.Assertion{Kind: "require", Proves: true, Description: "the reply names the refund", Applied: true, Holds: pass, Pass: pass,
		Source: "judged", Role: "decides", RoleBy: roleBy,
		Judge: &verdict.JudgeRun{Model: "claude-opus-5-5", Samples: []verdict.Sample{{Pass: pass}}}}
	if notGraded {
		j.Judge, j.Undecided, j.NotJudged, j.Holds, j.Pass = nil, true, true, false, false
	}
	return verdict.Run{Assertions: []verdict.Assertion{
		{Kind: "require", Proves: true, Description: "a refund", Applied: true, Holds: true, Pass: true, Source: "code", Role: "decides", RoleBy: "suite"},
		j,
		{Kind: "require", Proves: true, Description: "polite", Applied: true, Pass: true, Holds: true, Source: "judged", Role: "advises", RoleBy: "case",
			Judge: &verdict.JudgeRun{Model: "gpt-6.2-sol", Samples: []verdict.Sample{{Pass: true, Provider: "openai", Model: "gpt-6.2-sol"}}}},
	}}
}

// report says when an LLM judge decided a case's runs: in how many, with which models (the
// deciding assertions' alone), and whose setting made it decide; JSON and text alike.
func TestReportJudgeDecides(t *testing.T) {
	root := t.TempDir()
	tie := judgedVerdict(true, "case", false)
	tie.Assertions[1].Undecided, tie.Assertions[1].Holds, tie.Assertions[1].Pass = true, false, false // samples tied: no verdict
	runs := []verdict.Run{judgedVerdict(true, "case", false), judgedVerdict(false, "case", false), judgedVerdict(true, "case", true), tie}
	for i, v := range runs {
		writeRun(t, filepath.Join(root, "use_refund", "claude-code", fmt.Sprint(i)),
			rec.Record{Case: "use/refund", Harness: rec.Harness{Name: "claude-code"}, Wording: "w"}, &v)
	}
	plain := verdict.Run{Assertions: runs[0].Assertions[:1]}
	writeRun(t, filepath.Join(root, "use_other", "claude-code", "0"), rec.Record{Case: "use/other", Harness: rec.Harness{Name: "claude-code"}, Wording: "w"}, &plain)
	loaded, _, err := loadRuns([]string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep := buildReport(loaded, nil, "")
	var refund, other groupReport
	for _, g := range rep.Groups {
		if g.Group == "use/refund" {
			refund = g
		} else {
			other = g
		}
	}
	b, _ := json.Marshal(refund)
	if !strings.Contains(string(b), `"judge_decides":{"runs":2,"models":["claude-opus-5-5"],"by":["case"]}`) {
		t.Fatalf("JSON: %s", b)
	}
	if other.JudgeDecides != nil || judgeLine([]groupReport{other}) != "" {
		t.Fatalf("a case no judge decided: %+v", other.JudgeDecides)
	}
	want := "Judge: verdict decided by an LLM judge (claude-opus-5-5) in 2 of 4 complete runs, as configured by the case author for this case"
	if got := judgeLine([]groupReport{refund}); got != want {
		t.Fatalf("line:\n got  %s\n want %s", got, want)
	}
	var out bytes.Buffer
	printChecklist(&out, rep, nil, checklistOpts{plain: true})
	if !strings.Contains(strings.ReplaceAll(out.String(), "\n  ", " "), want) { // lines wrap with an indent
		t.Fatalf("checklist:\n%s", out.String())
	}
	if got := judgeLine([]groupReport{{Pass: rate{N: 1}, JudgeDecides: &judgeDecides{Runs: 1, By: []string{"", "default", "suite"}}}}); !strings.HasSuffix(got,
		"in 1 of 1 complete run, as the suite's verdicts set; by sax's default (no verdicts set)") {
		t.Fatalf("suite and default: %s", got)
	}
	out.Reset()
	PrintRun(&out, &rec.Record{Case: "use/refund"}, judgedVerdict(true, "assertion", false))
	if !strings.Contains(out.String(), "JUDGE: verdict decided by an LLM judge (claude-opus-5-5), as configured by the case author on the check") {
		t.Fatalf("PrintRun:\n%s", out.String())
	}
}
