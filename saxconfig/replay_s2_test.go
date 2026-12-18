package saxconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A recorded sample counts toward a case only when results show its test passing: a partial or
// empty result list counts nothing, and a path given as passing and failing didn't pass.
func TestSamplesNeedAPassingResult(t *testing.T) {
	c := mutantSuite(t, func(s string) string { return s })
	var path string
	for _, tc := range c.tests {
		if tc.recorded {
			path = tc.path
		}
	}
	if n := c.Samples(nil)["ops/did-it-bounce"]; n != 0 {
		t.Errorf("no results: %d samples", n)
	}
	if n := c.Samples([]TestResult{{Path: path}})["ops/did-it-bounce"]; n != 1 {
		t.Errorf("a passing result: %d samples", n)
	}
	if n := c.Samples([]TestResult{{Path: path}, {Path: path, Failures: []string{"x"}}})["ops/did-it-bounce"]; n != 0 {
		t.Errorf("passing and failing: %d samples", n)
	}
}

// Format 2 says which credentials the run was given, always (an empty list for none), and names
// only the case's own.
func TestFormat2NeedsGiven(t *testing.T) {
	crit := "the app opened the billing portal for Pat"
	without := strings.Replace(sampleV2("pass", crit, "p"), `"given": ["acme"],`, "", 1)
	if _, err := replayDir(t, without); err == nil || !strings.Contains(err.Error(), `needs "given"`) {
		t.Errorf("no given: %v", err)
	}
	other := strings.Replace(sampleV2("pass", crit, "p"), `"given": ["acme"]`, `"given": ["acme", "billing-admin"]`, 1)
	if _, err := replayDir(t, other); err == nil || !strings.Contains(err.Error(), `"billing-admin"`) {
		t.Errorf("a credential the case doesn't have: %v", err)
	}
	if _, err := replayDir(t, strings.Replace(sampleV2("pass", crit, "p"), `"given": ["acme"]`, `"given": []`, 1)); err != nil {
		t.Errorf("an empty given: %v", err)
	}
}

// A recorded outage survives the import and the replay: the replayed sample is the provider's
// outage, as it was live.
func TestImportKeepsOutage(t *testing.T) {
	v := verdict.Run{JudgeRuns: []verdict.EvidenceRun{{Criteria: "x", Protocol: "p", PackSHA256: "h", RubricSHA256: "r",
		Samples: []verdict.Sample{{Undecided: true, Outage: true, Reason: "not judged: 503"}}}}}
	js, err := importJudged(v, func(s string) string { return s }, citeMap{})
	if err != nil || len(js) != 1 || !js[0].Samples[0].Outage || js[0].RubricSHA256 != "r" {
		t.Fatalf("imported %+v, %v", js, err)
	}
	if s := js[0].Samples[0].sample(); !s.Outage || !s.Undecided {
		t.Errorf("replayed %+v", s)
	}
}

// A run's verdict.json is read inside the run's folder only, and a FIFO in its place is refused
// at once rather than hanging the import.
func TestReadVerdictSafely(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "verdict.json"), 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { _, err := readBounded(dir, "verdict.json", maxVerdictFile); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO was read")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO hung")
	}
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "v.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := t.TempDir()
	if err := os.Symlink(filepath.Join(out, "v.json"), filepath.Join(link, "verdict.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := readBounded(link, "verdict.json", maxVerdictFile); err == nil {
		t.Error("a link out of the run's folder was followed")
	}
}

// An Ask turn's reply is imported as one, and replays as one: grading leaves it out, as it did live.
func TestImportAskReply(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(portalConfig, "TESTS", "[]", 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := rec.Record{Case: "goal/portal", RunID: "r1", Given: []string{"acme"},
		Turns: []rec.Turn{{Name: "start", Kind: "start", Reply: "Done."}, {Name: "why", Kind: "ask", Reply: "Because."}}}
	b, _ := json.Marshal(r)
	dir := t.TempDir()
	vb, _ := json.Marshal(verdict.Run{State: verdict.StateNotGraded})
	if err := os.WriteFile(filepath.Join(dir, "verdict.json"), vb, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := ImportRecord(b, c, ImportOptions{RunDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"kind": "ask"`) || strings.Count(string(out), `"kind"`) != 1 {
		t.Errorf("import:\n%s", out)
	}
	if _, err := replayDir(t, strings.Replace(string(out), `"kind": "ask"`, `"kind": "say"`, 1)); err == nil || !strings.Contains(err.Error(), `"kind" is "ask"`) {
		t.Errorf("a reply's other kind: %v", err)
	}
}

// The run is judged again under the config's names for its credentials, as the import writes
// them, and the record itself isn't changed.
func TestRenamedRecord(t *testing.T) {
	r := &rec.Record{Given: []string{"old"}, Requests: []rec.Request{{Using: []string{"old"}}},
		Exercise: &rec.Exercise{Requests: []rec.Request{{Using: []string{"old", "other"}}}}}
	got := importScrub{rename: map[string]string{"old": "acme"}}.renamedRecord(r)
	if got.Given[0] != "acme" || got.Requests[0].Using[0] != "acme" || got.Exercise.Requests[0].Using[0] != "acme" || got.Exercise.Requests[0].Using[1] != "other" {
		t.Errorf("renamed %+v", got)
	}
	if r.Given[0] != "old" || r.Requests[0].Using[0] != "old" || r.Exercise.Requests[0].Using[0] != "old" {
		t.Errorf("the record changed: %+v", r)
	}
}
