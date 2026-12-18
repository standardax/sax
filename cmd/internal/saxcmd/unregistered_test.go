package saxcmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// Every run record's unregistered secret-looking values reach report.json's unregistered_secrets, one entry each
// with the runs that listed it and the warning, from task runs (complete or not) and pick runs; the runs themselves are
// counted as any other, never incomplete for it. The text report prints each warning.
func TestReportListsUnregisteredSecrets(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	u1 := rec.UnrecognizedSecret{Where: "field", Name: "token", Host: "api.example.test", Length: 32, Classes: "letters, digits"}
	u2 := rec.UnrecognizedSecret{Where: "header", Name: "x-session", Host: "api.example.test", Length: 40, Classes: "letters"}
	pass := true
	v := &verdict.Run{RunPassed: &pass}
	b := newBuilder(c, modeKeyless)
	b.addTaskRuns("/r/keyless", []results.Run{
		{Dir: "/r/keyless/a", Record: &rec.Record{Case: "use/x", Harness: rec.Harness{Name: "codex"}, UnrecognizedSecrets: []rec.UnrecognizedSecret{u1, u1}}, Verdict: v},
		{Dir: "/r/keyless/b", Record: &rec.Record{Case: "use/x", Harness: rec.Harness{Name: "codex"}, UnrecognizedSecrets: []rec.UnrecognizedSecret{u1, u2}, Incomplete: "interrupted"}},
	})
	b.addPickRuns("/r/pick", []results.Run{
		{Dir: "/r/pick/p", Record: &rec.Record{UnrecognizedSecrets: []rec.UnrecognizedSecret{u2}}, Classification: &results.Classification{Harness: "codex"}},
	})
	got := b.rep.UnregisteredSecrets
	if len(got) != 2 || got[0].Name != "token" || got[0].Runs != 2 || got[1].Name != "x-session" || got[1].Runs != 2 ||
		got[0].Message != u1.Warning() || got[0].Length != 32 || got[0].Classes != "letters, digits" || got[0].Host != "api.example.test" {
		t.Errorf("unregistered_secrets %+v", got)
	}
	var out bytes.Buffer
	if err := writeText(&out, b.rep); err != nil {
		t.Fatal(err)
	}
	if flat := strings.Join(strings.Fields(out.String()), " "); !strings.Contains(flat, "warning: "+u1.Warning()+" (2 runs)") {
		t.Errorf("text report:\n%s", out.String())
	}
}
