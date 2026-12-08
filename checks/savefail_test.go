package checks_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
)

// Judging a saved run again whose verdict.json can't be written never returns a verdict that
// passes (a zero verdict.Run passes).
func TestJudgeRunFailedSaveNeverPasses(t *testing.T) {
	dir := t.TempDir()
	r := rec.Record{Case: "use/x", Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Done."}}}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "verdict.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := sax.Case{ID: r.Case, Summary: "x", Check: func(*sax.T, *sax.Record) {}}
	v, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))), r.Case, dir, cli.JudgeOptions{})
	if err == nil {
		t.Fatal("saved over a directory")
	}
	if v.Passed() || v.RunPassed == nil || *v.RunPassed {
		t.Errorf("the returned verdict passes: %+v (%v)", v, err)
	}
}

// Judging a saved run again replaces an older verdict.json that said passed, even a read-only one,
// so the file on disk never disagrees with the verdict returned.
func TestJudgeRunReplacesAReadOnlyVerdict(t *testing.T) {
	dir := t.TempDir()
	r := rec.Record{Case: "use/x", Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Done."}}}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "verdict.json"), []byte(`{"schema_version": 4, "passed": true}`), 0o400); err != nil {
		t.Fatal(err)
	}
	c := sax.Case{ID: r.Case, Summary: "x", Check: func(t *sax.T, rr *sax.Record) {
		t.Require(rr.Requests().Exists()) // no request was made
	}}
	v, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))), r.Case, dir, cli.JudgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if v.Passed() {
		t.Fatalf("the verdict passes: %+v", v)
	}
	if !onDiskFails(t, dir) {
		t.Error("verdict.json on disk still says passed")
	}
}

// When the new verdict.json can't be written at all, the older one is left as it was and the error
// says so; no temporary file is left behind.
func TestJudgeRunFailedWriteSaysVerdictKept(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only folder")
	}
	dir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	r := rec.Record{Case: "use/x", Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Done."}}}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "verdict.json"), []byte(`{"schema_version": 4, "passed": true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := sax.Case{ID: r.Case, Summary: "x", Check: func(*sax.T, *sax.Record) {
		_ = os.Chmod(dir, 0o500) // after the run folder's lock, before the save
	}}
	v, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))), r.Case, dir, cli.JudgeOptions{})
	if err == nil {
		t.Fatal("saved into a read-only folder")
	}
	if !strings.Contains(err.Error(), "verdict.json is left as it was") {
		t.Errorf("the error doesn't say the older verdict.json is kept: %v", err)
	}
	if v.Passed() {
		t.Errorf("the returned verdict passes: %+v", v)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("left %s", e.Name())
		}
	}
}

func onDiskFails(t *testing.T, dir string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Passed *bool `json:"passed"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v.Passed != nil && !*v.Passed
}
