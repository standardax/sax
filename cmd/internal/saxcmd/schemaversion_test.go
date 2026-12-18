package saxcmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/results"
)

// -report reads a run folder's probe.json and report.json by their schema_version: a newer one is
// refused (exit 2) rather than read wrong; one from before they were versioned still reads; and
// what it writes carries the version.
func TestReportReadsSchemaVersions(t *testing.T) {
	args := func(dir string) []string {
		return []string{"-config", examplePath, "-run-dir", dir, "-report", "-static-only", "-json"}
	}
	for _, tc := range []struct {
		name, probe, report string
		code                int
	}{
		{"unversioned", `{"results":[],"exchanges":[]}`, `{"product":"x","stages":[]}`, 0},
		{"current", `{"schema_version":5,"results":[],"exchanges":[]}`, `{"schema_version":5,"product":"x","stages":[]}`, 0},
		{"the previous", `{"schema_version":4,"results":[],"exchanges":[]}`, `{"schema_version":4,"product":"x","stages":[]}`, 0},
		{"newer probe.json", `{"schema_version":6,"results":[],"exchanges":[]}`, ``, 2},
		{"newer report.json", `{"results":[],"exchanges":[]}`, `{"schema_version":6,"product":"x","stages":[]}`, 2},
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "probe.json"), []byte(tc.probe), 0o600)
		if tc.report != "" {
			os.WriteFile(filepath.Join(dir, "report.json"), []byte(tc.report), 0o600)
		}
		var out, errb strings.Builder
		if code := run(context.Background(), args(dir), &out, &errb); code != tc.code {
			t.Errorf("%s: exit %d, want %d: %s", tc.name, code, tc.code, errb.String())
			continue
		}
		if tc.code != 0 {
			if !strings.Contains(errb.String(), "newer than this sax reads") {
				t.Errorf("%s: %s", tc.name, errb.String())
			}
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, "report.json"))
		if err != nil {
			t.Fatal(err)
		}
		rep, err := results.DecodeReport(b)
		if err != nil || rep.SchemaVersion != results.SchemaVersion {
			t.Errorf("%s: report.json written as version %v (%v)", tc.name, rep, err)
		}
	}
	// The probe report is written with the version, as each peers.json entry carries it.
	b, err := json.Marshal(PeerProbe{Name: "p", Report: &probe.Report{}})
	if err != nil || !strings.Contains(string(b), `"schema_version":5`) {
		t.Errorf("a peer's probe report is written as %s (%v)", b, err)
	}
}
