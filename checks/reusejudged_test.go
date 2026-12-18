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
	"github.com/standardax/sax/internal/verdict"
)

// sax judge -reuse-judged grades a deciding judged assertion with the answer the earlier
// verdict.json recorded for its rubric, with no judge key set; a rubric it has no answer for is
// undecided.
func TestJudgeRunReusesJudgedAnswers(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	for _, tc := range []struct {
		name, recorded string
		holds, pass    bool
		undecided      bool
	}{
		{name: "met", recorded: "the reply names the order", holds: true, pass: true},
		{name: "not met", recorded: "the reply names the order", holds: false, pass: false},
		{name: "changed rubric", recorded: "an older rubric", undecided: true},
		{name: "under not", recorded: "not: the reply names the order", holds: false, pass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			r := rec.Record{Case: "use/x", Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Order 7."}}}
			b, _ := json.Marshal(r)
			if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
				t.Fatal(err)
			}
			old := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: tc.recorded, Applied: true,
				Holds: tc.holds, Pass: tc.holds, Source: verdict.SourceJudged, Reason: "recorded reason"}}}
			ob, _ := json.Marshal(old)
			if err := os.WriteFile(filepath.Join(dir, "verdict.json"), ob, 0o600); err != nil {
				t.Fatal(err)
			}
			c := sax.Case{ID: r.Case, Summary: "x", Check: func(t *sax.T, _ *sax.Record) {
				t.Require(sax.Judge("the reply names the order").Decides())
			}}
			v, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))), r.Case, dir, cli.JudgeOptions{ReuseJudged: true})
			if err != nil {
				t.Fatal(err)
			}
			a := v.Assertions[0]
			if a.Undecided != tc.undecided || !tc.undecided && (a.Pass != tc.pass || a.Reason != "recorded reason") {
				t.Errorf("assertion %+v, want undecided %v pass %v", a, tc.undecided, tc.pass)
			}
			if !slicesHas(v.Notes, "-reuse-judged") {
				t.Errorf("no note says the answers were reused: %q", v.Notes)
			}
		})
	}
}

// A rubric that itself starts with "not: " never takes a Not's answer (verdict.json can't tell
// them apart): it's undecided.
func TestJudgeRunReusesLiteralNotRubric(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	dir := t.TempDir()
	r := rec.Record{Case: "use/x", Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Order 7."}}}
	writeJSON(t, filepath.Join(dir, "record.json"), r)
	writeJSON(t, filepath.Join(dir, "verdict.json"), verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: "not: a refund", Applied: true,
		Holds: true, Pass: true, Source: verdict.SourceJudged, Reason: "recorded reason"}}})
	c := sax.Case{ID: r.Case, Summary: "x", Check: func(t *sax.T, _ *sax.Record) { t.Require(sax.Judge("not: a refund").Decides()) }}
	v, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))), r.Case, dir, cli.JudgeOptions{ReuseJudged: true})
	if err != nil {
		t.Fatal(err)
	}
	if a := v.Assertions[0]; a.Pass || !a.Undecided {
		t.Errorf("assertion %+v", a)
	}
}

// -reuse-judged never reuses an evidence judgment (verdict.json doesn't bind it to its evidence):
// without a judge that can judge criteria again, the run isn't judged at all, rather than its
// verdict rewritten with its criteria unjudged; and verdict.json is left as it was.
func TestJudgeRunNeverReusesCriteria(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	dir := t.TempDir()
	r := rec.Record{Case: "use/x", Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Order 7."}}}
	writeJSON(t, filepath.Join(dir, "record.json"), r)
	writeJSON(t, filepath.Join(dir, "verdict.json"), verdict.Run{State: verdict.StatePass, Assertions: []verdict.Assertion{{Kind: "require", Description: "the order was placed", Applied: true,
		Holds: true, Pass: true, Source: verdict.SourceJudged, Reads: "judge_evidence", Reason: "recorded reason", Evidence: []string{"req:0"},
		Judge: &verdict.JudgeRun{Model: "m", Samples: []verdict.Sample{{Pass: true, Reason: "recorded", Evidence: []string{"req:0"}}}}}}})
	before, _ := os.ReadFile(filepath.Join(dir, "verdict.json"))
	for name, check := range map[string]func(t *sax.T, _ *sax.Record){
		"criteria": func(t *sax.T, _ *sax.Record) { t.Require(sax.Criteria("the order was placed")) },
		"criteria in a Both": func(t *sax.T, r *sax.Record) {
			t.Require(sax.Both(r.Requests().Exists(), sax.Criteria("the order was placed")))
		},
	} {
		c := sax.Case{ID: r.Case, Summary: "x", KeyOptional: true, Check: check}
		_, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))), r.Case, dir, cli.JudgeOptions{ReuseJudged: true})
		if err == nil || !strings.Contains(err.Error(), "-reuse-judged") {
			t.Errorf("%s: err %v", name, err)
		}
		if after, _ := os.ReadFile(filepath.Join(dir, "verdict.json")); string(after) != string(before) {
			t.Errorf("%s: verdict.json changed", name)
		}
	}
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func slicesHas(notes []string, sub string) bool {
	for _, n := range notes {
		if strings.Contains(n, sub) {
			return true
		}
	}
	return false
}
