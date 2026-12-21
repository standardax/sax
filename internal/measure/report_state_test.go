package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// report -failures counts failing runs by their settled state: a keyless run whose requirement
// failed is not graded, so it's listed as not counted with why and its assertions aren't failures;
// a run failed by no deciding assertion (the request cap) is listed with the state's why.
func TestFailuresGoBySettledState(t *testing.T) {
	dir := t.TempDir()
	failed := verdict.Assertion{Kind: "require", Description: "the email was sent", Applied: true, Proves: true}
	turns := []rec.Turn{{N: 1, Name: "start", Reply: "done"}}
	writeFailRun(t, filepath.Join(dir, "keyless"), rec.Record{Case: "use/send", Turns: turns}, &verdict.Run{Keyless: true, Assertions: []verdict.Assertion{failed}})
	writeFailRun(t, filepath.Join(dir, "capped"), rec.Record{Case: "use/send", Turns: turns},
		&verdict.Run{RequestCap: "51 requests, past the cap of 50", Assertions: []verdict.Assertion{{Kind: "require", Description: "the email was sent", Applied: true, Holds: true, Pass: true, Proves: true}}})
	var rep failuresReport
	if err := json.Unmarshal([]byte(failuresText(t, store.Local{}, []string{dir}, true)), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Failing != 1 || len(rep.Failures) != 0 {
		t.Errorf("failing %d, failures %+v", rep.Failing, rep.Failures)
	}
	if len(rep.NotCounted) != 1 || !strings.HasPrefix(rep.NotCounted[0].Why, "not graded: ") {
		t.Errorf("not counted %+v", rep.NotCounted)
	}
	if len(rep.RunFailures) != 1 || !strings.Contains(rep.RunFailures[0].Why, "request cap") {
		t.Errorf("run failures %+v", rep.RunFailures)
	}
	out := failuresText(t, store.Local{}, []string{dir}, false)
	for _, want := range []string{"Failed runs (no failed requirement)", "request cap", "not graded: ", "1 run failed with no failed requirement"} {
		if !strings.Contains(out, want) {
			t.Errorf("text lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Req failed") {
		t.Errorf("a not graded run's requirement listed as failing:\n%s", out)
	}
}

// report -runs says each run's settled state, and whether it counts in pass rates (rated): a
// keyless run is complete, but not graded and not rated.
func TestRunLinesCarryTheState(t *testing.T) {
	dir := t.TempDir()
	turns := []rec.Turn{{N: 1, Name: "start", Reply: "done"}}
	writeFailRun(t, filepath.Join(dir, "keyless"), rec.Record{Case: "use/send", Turns: turns},
		&verdict.Run{Keyless: true, Assertions: []verdict.Assertion{{Kind: "require", Description: "sent", Applied: true, Proves: true}}})
	writeFailRun(t, filepath.Join(dir, "keyed"), rec.Record{Case: "use/send", Turns: turns},
		&verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: "sent", Applied: true, Proves: true}}})
	runs, _, err := loadRunsFrom(context.Background(), store.Local{}, []string{dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := writeRunLines(&b, runs); err != nil {
		t.Fatal(err)
	}
	got := map[string]RunLine{}
	for _, l := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		var rl RunLine
		if err := json.Unmarshal([]byte(l), &rl); err != nil {
			t.Fatal(err)
		}
		got[filepath.Base(rl.Dir)] = rl
	}
	if k := got["keyless"]; k.State != verdict.StateNotGraded || k.Rated || !k.Complete || k.StateWhy == "" {
		t.Errorf("keyless line %+v", k)
	}
	if k := got["keyed"]; k.State != verdict.StateFail || !k.Rated || k.Passed {
		t.Errorf("keyed line %+v", k)
	}
}

// The selection's tally counts not graded, void and no verdict runs too.
func TestSelectionTallyCountsEveryState(t *testing.T) {
	got := selectionTally([]selRow{{verdict: "PASSED"}, {verdict: "FAILED"}, {verdict: "NOT GRADED"}, {verdict: "NOT GRADED"}, {verdict: "VOID"}, {verdict: "NO VERDICT"}})
	if want := "1 of 2 passed, 2 not graded, 1 void, 1 no verdict"; got != want {
		t.Errorf("tally %q, want %q", got, want)
	}
}
