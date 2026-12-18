package saxcmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/summary"
)

// The summary reads report.json's statuses by value: they must be sax-check's.
func TestSummaryStatuses(t *testing.T) {
	if summary.StatusAgents != stAgents || summary.StatusOurs != stOurs || summary.StatusUnsettled != stUnsettled {
		t.Fatal("package summary's statuses differ from sax-check's")
	}
	for _, r := range []string{resPass, resFail, resInconclusive, resInfo, resNotTested, resNotConfigured, resNotRun} {
		if !summary.KnownResult(r) {
			t.Errorf("package summary doesn't know the result %q", r)
		}
	}
}

// The plan is each task's -n attempts per harness in each mode it runs in (accountless tasks only
// in accountless runs), plus the runs already in -run-dir.
func TestPlanOf(t *testing.T) {
	c := &Config{Tasks: []Task{{ID: "a"}, {ID: "b", Accountless: true}}}
	o := options{n: 3, runDir: t.TempDir(), harness: "claude-code,codex", accountless: true, noPick: true}
	got := planOf(c, o, modeKeyed)
	want := []runfiles.PlannedAttempts{
		{Task: "a", Harness: "claude-code", Mode: modeKeyed, N: 3}, {Task: "a", Harness: "codex", Mode: modeKeyed, N: 3},
		{Task: "b", Harness: "claude-code", Mode: modeAccountless, N: 3}, {Task: "b", Harness: "codex", Mode: modeAccountless, N: 3},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v", got)
	}
	// Runs already in -run-dir count; a pick run never does, classified or not.
	for _, d := range []string{"keyed/use_a/codex/0", "pick/pick_crawlkit/codex/0"} {
		writePlanRun(t, filepath.Join(o.runDir, d), "use/a", "codex")
	}
	got = planOf(c, o, modeKeyed)
	if got[1].N != 4 || len(got) != 4 {
		t.Errorf("with earlier runs: %+v", got)
	}
	if m := runMode("/r", "/r/keyed/use_a/codex/0"); m != modeKeyed {
		t.Errorf("runMode: %q", m)
	}
}

// writePlanRun writes a minimal committed run: its record and verdict.
func writePlanRun(t *testing.T, dir, caseID, harness string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := `{"schema_version":5,"case":"` + caseID + `","harness":{"name":"` + harness + `"}}`
	for name, body := range map[string]string{"record.json": rec, "verdict.json": `{"schema_version":5}`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
