package saxconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// replayDir writes the portal config with criteria and one test of sample (a record file) to a
// folder, and opens it.
func replayDir(t *testing.T, sample string) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	cfg := strings.Replace(portalConfig, `"checks": [`, `"criteria": "the app opened the billing portal for Pat", "checks": [`, 1)
	cfg = strings.Replace(cfg, "TESTS", `[{"name": "recorded", "case": "goal/portal", "record_file": "samples/run.json", "expect": {"state": "pass"}}]`, 1)
	if err := os.MkdirAll(filepath.Join(dir, "samples"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vendor.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "samples", "run.json"), []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}
	return Open(filepath.Join(dir, "vendor.json"), nil)
}

// sampleV2 is a format-2 sample of a passing run: the app opened the portal, and the recorded
// evidence judge passed it citing the app's request.
func sampleV2(settled, criteria, protocol string) string {
	return `{"format": 2, "run_id": "r1", "run_token": "sxt0123",
	  "replies": [{"turn": "start", "text": "Done."}],
	  "exercise": {"ran": true, "start": 100, "end": 200,
	    "requests": [{"phase": "request:portal", "method": "POST", "url": "https://api.billing.example/v1/portal_sessions", "status": 200,
	      "body": "{\"customer\": \"cus_pat\"}", "response": "{\"url\": \"https://portal.billing.example/s/1\"}", "using": ["acme"], "at": 150}],
	    "answers": [{"id": "portal", "method": "POST", "url": "http://localhost:3000/billing/portal", "status": 302}]},
	  "settled": {"state": "` + settled + `"},
	  "judged": [{"criteria": "` + criteria + `", "protocol": "` + protocol + `",
	    "samples": [{"pass": true, "evidence": ["ex:0"]}, {"pass": true, "evidence": ["ex:0"]}, {"pass": false}]}]}`
}

// A format-2 sample grades offline with its recorded judgments and must settle as the live run
// did; a changed criteria or judge protocol is stale, never passed.
func TestReplayFormat2(t *testing.T) {
	for _, tc := range []struct{ name, sample, want string }{
		{"as recorded", sampleV2("pass", "the app opened the billing portal for Pat", sax.EvidenceProtocol), ""},
		{"a different settled state", sampleV2("fail", "the app opened the billing portal for Pat", sax.EvidenceProtocol), "parity: the live run settled fail"},
		{"criteria changed since", sampleV2("pass", "something else", sax.EvidenceProtocol), "stale: criteria that weren't judged"},
		{"the judge's protocol changed", sampleV2("pass", "the app opened the billing portal for Pat", "sax-evidence-judge/0"), "stale: the evidence judge's protocol changed"},
		{"undecided samples are the live majority's", strings.Replace(sampleV2("pass", "the app opened the billing portal for Pat", sax.EvidenceProtocol),
			`{"pass": true, "evidence": ["ex:0"]}, {"pass": false}]`, `{"undecided": true}, {"undecided": true}]`, 1), "parity: the live run settled pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := replayDir(t, tc.sample)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, r := range c.RunTests() {
				got += strings.Join(r.Failures, "; ")
			}
			if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("failures %q, want %q", got, tc.want)
			}
		})
	}
	for _, tc := range []struct{ sample, want string }{
		{`{"format": 3, "run_id": "r1"}`, "format 3 isn't a replay format"},
		{`{"run_id": "r1", "settled": {"state": "pass"}}`, `"settled" and "judged" belong to a record file in format 2`},
		{`{"format": 2, "run_id": "r1"}`, `a record file in format 2 needs "settled"`},
	} {
		if _, err := replayDir(t, tc.sample); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.sample, err)
		}
	}
}

// Importing a run of a version-2 config writes format 2: the exercise, the token, the settled
// state and the evidence judge's samples from the run's verdict.json; it loads as a sample.
func TestImportFormat2(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(strings.Replace(portalConfig, `"checks": [`, `"criteria": "the app opened the billing portal for Pat", "checks": [`, 1), "TESTS", "[]", 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := rec.Record{Case: "goal/portal", RunID: "r1", RunToken: "sxt0123", Turns: []rec.Turn{{Name: "start", Reply: "Done."}},
		Exercise: &rec.Exercise{Ran: true, Start: 100 * time.Second, End: 200 * time.Second,
			Requests: []rec.Request{{Event: rec.Event{Source: "exercise", Phase: "request:portal", At: 150 * time.Second}, Method: "POST",
				URL: "https://api.billing.example/v1/portal_sessions", Status: 200, Body: []byte(`{"customer": "cus_pat"}`), RespBody: []byte(`{"url": "https://portal.billing.example/s/1"}`)}},
			Answers: []rec.ExerciseAnswer{{ID: "portal", Method: "POST", URL: "http://localhost:3000/billing/portal", Status: 302}}}}
	b, _ := json.Marshal(r)
	dir := t.TempDir()
	pass := verdict.Sample{Pass: true, Evidence: []string{"ex:0", `"a quote of the run" (turn:start)`}}
	v := verdict.Run{State: verdict.StatePass, Assertions: []verdict.Assertion{{Description: "the app opened the billing portal for Pat", Reads: "judge_evidence",
		Judge: &verdict.JudgeRun{Samples: []verdict.Sample{pass, pass, pass}}}}}
	vb, _ := json.Marshal(v)
	if err := os.WriteFile(filepath.Join(dir, "verdict.json"), vb, 0o644); err != nil {
		t.Fatal(err)
	}
	rubric := sax.EvidenceProtocol + "\n\n... " + runfiles.EvidenceCriteriaOpen + "the app opened the billing portal for Pat" + runfiles.EvidenceCriteriaClose + "..."
	jb, _ := json.Marshal(runfiles.JudgmentsFile{Entries: map[string]*runfiles.CachedJudgment{"k": {Rubric: rubric, Model: "m"}}})
	if err := os.WriteFile(filepath.Join(dir, runfiles.JudgmentsFileName), jb, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := ImportRecord(b, c, ImportOptions{RunDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{`"format": 2`, `"run_token": "sxt0123"`, `"phase": "request:portal"`, `"settled": {`, `"state": "pass"`, sax.EvidenceProtocol, `"ex:0"`} {
		if !strings.Contains(s, want) {
			t.Errorf("import lacks %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, "a quote of the run") {
		t.Errorf("the import kept a cite that isn't an ID:\n%s", s)
	}
	if c2, err := replayDir(t, s); err != nil {
		t.Fatal(err)
	} else {
		for _, r := range c2.RunTests() {
			if len(r.Failures) > 0 {
				t.Errorf("the imported sample: %s", strings.Join(r.Failures, "; "))
			}
		}
	}
}
