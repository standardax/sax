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

// A format-2 record file states what grading reads as the run recorded it: a missing status,
// time or method is refused, never filled with a hand-written fixture's default, and its exercise
// answers must be the case's declared requests, all of them when the exercise ran to the end.
func TestFormat2Strict(t *testing.T) {
	crit := "the app opened the billing portal for Pat"
	good := sampleV2("pass", crit, "p")
	for want, s := range map[string]string{
		`needs "status"`: strings.Replace(good, `"url": "https://api.billing.example/v1/portal_sessions", "status": 200,`, `"url": "https://api.billing.example/v1/portal_sessions",`, 1),
		`needs "ran"`:    strings.Replace(good, `"exercise": {"ran": true, `, `"exercise": {`, 1),
		`needs "at"`:     strings.Replace(good, `"status": 302, "at": 160}`, `"status": 302}`, 1),
		`needs "method"`: strings.Replace(good, `{"id": "portal", "method": "POST", `, `{"id": "portal", `, 1),
		`isn't the case's exercise request "portal"`: strings.Replace(good, `{"id": "portal"`, `{"id": "other"`, 1),
		`answered 0 of the case's 1`:                 strings.Replace(good, `"answers": [{"id": "portal", "method": "POST", "url": "http://localhost:3000/billing/portal", "status": 302, "at": 160}]`, `"answers": []`, 1),
	} {
		if s == good {
			t.Fatalf("%s: the test didn't change the sample", want)
		}
		if _, err := replayDir(t, s); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	// A run that failed part way answered the first requests only.
	if _, err := replayDir(t, strings.Replace(strings.Replace(good, `"answers": [{"id": "portal", "method": "POST", "url": "http://localhost:3000/billing/portal", "status": 302, "at": 160}]`, `"answers": []`, 1),
		`"ran": true, `, `"ran": true, "failed": "the app didn't answer", `, 1)); err != nil {
		t.Errorf("a failed exercise's first answers: %v", err)
	}
}

// Format 2 writes a request's time even when it's 0, so it isn't read back as missing.
func TestImportWritesZeroTime(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(portalConfig, "TESTS", "[]", 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := rec.Record{Case: "goal/portal", RunID: "r1", Given: []string{"acme"}, Turns: []rec.Turn{{Name: "start", Reply: "Done."}},
		Requests: []rec.Request{{Event: rec.Event{Source: "shell"}, Method: "GET", URL: "https://api.billing.example/v1/x", Status: 200}}}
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
	if !strings.Contains(string(out), `"at": 0`) {
		t.Errorf("import:\n%s", out)
	}
}

// Format 2 keeps what ties a request and its answer to the run's token: a header carrying it (a
// URL in it scrubbed), the Authorization scheme, several values joined, a plain text answer
// holding it, and why a lookup failed; never a header named like a credential or a cookie, the
// connection's own, or one that doesn't carry the token. An import that doesn't grade as the
// live run did isn't written.
func TestImportKeepsWhatGradingReads(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(portalConfig, "TESTS", "[]", 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	tok := "sxt0123456789abc"
	r := rec.Record{Case: "goal/portal", RunID: "r1", RunToken: tok, Given: []string{"acme"}, Turns: []rec.Turn{{Name: "start", Reply: "Done."}},
		Requests: []rec.Request{{Event: rec.Event{Source: "shell", At: time.Second}, Method: "GET", URL: "https://nowhere.example/x", Lookup: "no_such_host",
			Header: map[string][]string{"X-Trace": {"a-" + tok, "b"}, "Cookie": {"sid=1"}, "Referer": {"https://app.example/cb?code=c0de"}, "X-Other": {"plain"}}}},
		Exercise: &rec.Exercise{Ran: true, Isolated: 99 * time.Second, Start: 100 * time.Second, End: 200 * time.Second, ReadyAt: 101 * time.Second, Stopping: 210 * time.Second,
			Requests: []rec.Request{{Event: rec.Event{Source: "exercise", Phase: "request:portal", At: 150 * time.Second}, Method: "POST",
				URL: "https://api.billing.example/v1/portal_sessions", Status: 200, Using: []string{"acme"},
				Header:     map[string][]string{"Authorization": {"Bearer zz"}, "Idempotency-Key": {tok}, "X-Api-Key": {"k"}, "Content-Length": {"2"}},
				RespHeader: map[string][]string{"X-Vendor-Ref": {"https://files.example/u?ref=" + tok + "&X-Amz-Signature=s1g"}, "X-Vendor-Note": {"made"}, "Set-Cookie": {"s=1"}, "Content-Type": {"text/plain"}},
				Body:       []byte(`{"customer": "cus_pat"}`), RespBody: []byte("made " + tok)}},
			Answers: []rec.ExerciseAnswer{{ID: "portal", Method: "POST", URL: "http://localhost:3000/billing/portal", Status: 302, At: 160 * time.Second}}}}
	b, _ := json.Marshal(r)
	dir := t.TempDir()
	settle := func(state string) {
		vb, _ := json.Marshal(verdict.Run{State: state})
		if err := os.WriteFile(filepath.Join(dir, "verdict.json"), vb, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	settle(verdict.StateFail) // as it grades: its answer isn't the portal's
	out, err := ImportRecord(b, c, ImportOptions{RunDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{`"Idempotency-Key": "` + tok + `"`, `"Authorization": "Bearer <redacted>"`, `"X-Vendor-Ref": "https://files.example/u?ref=` + tok + `"`, `"X-Trace": "a-` + tok + `, b"`,
		`"response": "made ` + tok + `"`, `"lookup": "no_such_host"`} {
		if !strings.Contains(s, want) {
			t.Errorf("import lacks %s", want)
		}
	}
	for _, not := range []string{"X-Api-Key", "Cookie", "Set-Cookie", "Content-Length", "sid=1", "zz", "c0de", "s1g", "X-Vendor-Note", "X-Other", "Referer"} {
		if strings.Contains(s, not) {
			t.Errorf("import keeps %s", not)
		}
	}
	settle(verdict.StatePass)
	if _, err := ImportRecord(b, c, ImportOptions{RunDir: dir}); err == nil || !strings.Contains(err.Error(), "doesn't grade as the live run did") {
		t.Errorf("a run the import grades otherwise: %v", err)
	}
}
