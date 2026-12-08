package checks_test

import (
	"encoding/json"
	"os"
	"path/filepath"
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
