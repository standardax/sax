package saxcmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
)

// -report writes a folder's report again in the mode its report.json says: a -static-only
// folder's stays static (no agent ran because none was asked to, not because the runs are
// missing), a -keyed one's keyed. Without a report.json the flags choose the mode, as before,
// and one a newer sax wrote is refused.
func TestReportKeepsItsMode(t *testing.T) {
	report := func(dir string, args ...string) Report {
		t.Helper()
		var out, errb strings.Builder
		if code := run(context.Background(), append([]string{"-config", examplePath, "-run-dir", dir, "-report", "-json"}, args...), &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
		var rep Report
		if err := json.Unmarshal([]byte(out.String()), &rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	static := func(name string, rep Report) {
		t.Helper()
		if rep.Mode != "static" {
			t.Errorf("%s: mode %q", name, rep.Mode)
		}
		fs := findings(&rep, checkcatalog.AgentRuns)
		if len(fs) != 1 || !strings.Contains(fs[0].Text, "-static-only") {
			t.Errorf("%s: the agent-runs row %+v", name, fs)
		}
	}
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	static("-static-only", report(dir, "-static-only"))
	static("-report of a -static-only folder", report(dir))

	// A folder whose report.json isn't static's is written in the mode the flags ask for.
	runs := t.TempDir()
	if err := writeJSON(filepath.Join(runs, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	if rep := report(runs, "-no-pick"); rep.Mode != modeKeyless {
		t.Errorf("no report.json: mode %q", rep.Mode)
	}
	if rep := report(runs, "-no-pick"); rep.Mode != modeKeyless {
		t.Errorf("a keyless report.json: mode %q", rep.Mode)
	}
	// -keyed asks for the keyed runs' report, even of a static folder; then it stays keyed.
	if rep := report(dir, "-keyed", "-no-pick"); rep.Mode != modeKeyed {
		t.Errorf("-keyed: mode %q", rep.Mode)
	}
	if rep := report(dir, "-no-pick"); rep.Mode != modeKeyed {
		t.Errorf("-report of a -keyed folder: mode %q", rep.Mode)
	}
	// A report.json from a newer sax is refused, as before.
	raw, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	newer := strings.Replace(string(raw), `"schema_version": `, `"schema_version": 9`, 1)
	if err := os.WriteFile(filepath.Join(dir, "report.json"), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	var errb strings.Builder
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-report", "-json"}, io.Discard, &errb); code != 2 {
		t.Errorf("a newer report.json: exit %d: %s", code, errb.String())
	} else if !strings.Contains(errb.String(), "report.json") {
		t.Errorf("a newer report.json: %s", errb.String())
	}
}
