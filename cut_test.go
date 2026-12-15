package sax

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/results"
)

// sax judge over a saved run its spend limit stopped (judged before cut_after_pass existed, so its
// verdict.json says it didn't pass) decides it on what was recorded before the cut: passed when
// its requirement held and no never was violated, failed when one was, and still incomplete when
// the requirement hadn't held.
func TestJudgeRunCutAfterPass(t *testing.T) {
	for _, tc := range []struct {
		name        string
		commands    string
		edits       string
		passed, cut bool
	}{
		{"passed then cut", `[]`, `[{"path":"refund.py","op":"create"}]`, true, true},
		{"a never violated before the cut", `[{"line":"rm -rf data","exit":0}]`, `[{"path":"refund.py","op":"create"}]`, false, true},
		{"cut before passing", `[]`, `[]`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runDir := t.TempDir()
			fakeProxyFiles(t, runDir)
			record := `{"schema_version":4,"case":"limits/cut","run_id":"r1","stopped":"usd limit",` +
				`"incomplete":"usd limit: the run spent $0.31, past the case's limit of $0.20",` +
				`"commands":` + tc.commands + `,"edits":` + tc.edits + `,"turns":[{"name":"start","n":1,"kind":"start","reply":"working on it"}]}`
			if err := os.WriteFile(filepath.Join(runDir, "record.json"), []byte(record), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runDir, "verdict.json"), []byte(`{"schema_version":4,"assertions":[],"passed":false}`), 0o600); err != nil {
				t.Fatal(err)
			}
			c := Case{ID: "limits/cut", Check: func(t *T, r *Record) {
				t.Require(r.Edits().Exists().ProvesOutcome()) // proves the task, as a fixture
				t.Never(r.Commands().Exists())
			}}
			s := NewSuite(Product{Name: "P"}, Cases(c))
			v, _, err := judgeRun(s.lower(), c.ID, runDir, judgeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if v.RunPassed == nil || *v.RunPassed != tc.passed || v.CutAfterPass != tc.cut {
				t.Fatalf("passed %v cut_after_pass %v", v.RunPassed, v.CutAfterPass)
			}
			b, err := os.ReadFile(filepath.Join(runDir, "verdict.json"))
			if err != nil {
				t.Fatal(err)
			}
			var file struct {
				Passed bool `json:"passed"`
				Cut    bool `json:"cut_after_pass"`
			}
			if json.Unmarshal(b, &file) != nil || file.Passed != tc.passed || file.Cut != tc.cut {
				t.Fatalf("verdict.json: %s", b)
			}
			r, err := results.Load(runDir)
			if err != nil {
				t.Fatal(err)
			}
			if r.Passed() != tc.passed || r.CutAfterPass() != tc.cut {
				t.Fatalf("results: passed %v cut %v", r.Passed(), r.CutAfterPass())
			}
		})
	}
}
