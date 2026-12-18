package saxcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// writeCaseRun writes a case run's record.json and verdict.json under runDir/dir: its outcome's
// judge answered pass, or the run is incomplete.
func writeCaseRun(t *testing.T, runDir, dir string, judgePass bool, incomplete string) {
	t.Helper()
	d := filepath.Join(runDir, filepath.FromSlash(dir))
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	r := rec.Record{Case: "use/report", Harness: rec.Harness{Name: "codex"}, Incomplete: incomplete}
	v := verdict.Run{Assertions: []verdict.Assertion{
		{Kind: "never", Description: "no secrets", Applied: true, Pass: true, Source: verdict.SourceCode, Role: verdict.RoleDecides},
		{Kind: "require", Description: "It prints the title.", Group: []string{"outcome"}, Applied: true, Pass: judgePass, Holds: judgePass, Proves: true,
			Reads: "judge", Source: verdict.SourceJudged, Role: verdict.RoleDecides, Judge: &verdict.JudgeRun{Model: "m"}},
		{Kind: "require", Name: "the outcome check applied", Description: "the outcome check applied", Group: []string{"outcome"}, Applied: true, Pass: true, Holds: true,
			Source: verdict.SourceCode, Role: verdict.RoleDecides},
	}}
	for name, x := range map[string]any{"record.json": r, "verdict.json": v} {
		b, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// outcomes reads a run folder's case outcomes and the person's labels: a judge that agreed with a
// pass and a fail label is calibrated and its runs outcome-checked; an incomplete run is left out.
func TestCaseOutcomesCommand(t *testing.T) {
	dir := t.TempDir()
	writeCaseRun(t, dir, "use/report/codex/0", true, "")
	writeCaseRun(t, dir, "use/report/codex/1", false, "")
	writeCaseRun(t, dir, "use/report/codex/2", true, "timeout: the run passed its limit")
	if err := os.WriteFile(filepath.Join(dir, "labels.json"), []byte(`{"labels": [{"run": "use/report/codex/0", "outcome": "pass"}, {"run": "use/report/codex/1", "outcome": "fail"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	if code := runOutcomesCmd([]string{"-run-dir", dir, "-json"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var got caseOutcomes
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Outcomes) != 2 || got.Incomplete != 1 || len(got.Calibration) != 1 || !got.Calibration[0].Calibrated {
		t.Fatalf("%s", out.String())
	}
	o := got.Outcomes[0]
	if o.Dir != "use/report/codex/0" || o.Task != "use/report" || o.Mode != modeCases || o.Verdict != outcomePassed || o.DecidedBy != "judge" || !o.OutcomeChecked || o.Label != "pass" {
		t.Errorf("outcome %+v", o)
	}
	if got.Outcomes[1].Verdict != outcomeFailed || got.Outcomes[1].Outcome != outcomeFailed {
		t.Errorf("failed run %+v", got.Outcomes[1])
	}
	out.Reset()
	if code := runOutcomesCmd([]string{"-run-dir", dir}, &out, &errb); code != 0 || !strings.Contains(out.String(), "use/report: the judge (m) is calibrated: it agreed with 2 of 2") {
		t.Errorf("text:\n%s", out.String())
	}
	if err := os.WriteFile(filepath.Join(dir, "labels.json"), []byte(`{"labels": [{"run": "use/report/codex/0", "outcome": "yes"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	runOutcomesCmd([]string{"-run-dir", dir}, &out, &errb)
	if !strings.Contains(out.String(), "warning: labels.json") || !strings.Contains(out.String(), "not yet checked") {
		t.Errorf("bad labels:\n%s", out.String())
	}
	if code := runOutcomesCmd(nil, &out, &errb); code != 2 {
		t.Errorf("no -run-dir: exit %d", code)
	}
}
