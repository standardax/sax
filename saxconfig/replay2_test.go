package saxconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxhook"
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
	return `{"format": 2, "run_id": "r1", "run_token": "sxt0123", "given": ["acme"],
	  "replies": [{"turn": "start", "text": "Done."}],
	  "exercise": {"ran": true, "isolated": 99, "start": 100, "end": 200, "ready_at": 101, "stopping": 210,
	    "requests": [{"phase": "request:portal", "method": "POST", "url": "https://api.billing.example/v1/portal_sessions", "status": 200,
	      "body": "{\"customer\": \"cus_pat\"}", "response": "{\"url\": \"https://portal.billing.example/s/1\"}", "using": ["acme"], "at": 150}],
	    "answers": [{"id": "portal", "method": "POST", "url": "http://localhost:3000/billing/portal", "status": 302, "at": 160}]},
	  "settled": {"state": "` + settled + `"},
	  "judged": [{"criteria": "` + criteria + `", "protocol": "` + protocol + `", "pack_sha256": "sha256-pending-0", "rubric_sha256": "RUBRIC",
	    "samples": [{"pass": true, "evidence": ["ex:0"]}, {"pass": true, "evidence": ["ex:0"]}, {"pass": false}]}]}`
}

// portalRubric is the SHA-256 of the evidence judge's instructions and rubric for the portal
// case's criteria, as asked on a record (an import's recordProof).
func portalRubric(t *testing.T, c *Config, sample string) string {
	t.Helper()
	proof, err := c.recordProof([]byte(sample), "goal/portal")
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	saxhook.Case(c.cases["goal/portal"], c.Suite).Judge(proof, func(rubric, _ string) verdict.Sample {
		if _, ok := runfiles.EvidenceCriteria(rubric); ok {
			got = saxhook.EvidenceRubricSHA256(rubric)
		}
		return verdict.Sample{Undecided: true}
	})
	return got
}

// bound is sample with its criteria's samples bound to the pack and rubric it makes (as an import
// binds them); a criteria the case doesn't judge stays unbound.
func bound(t *testing.T, sample string) string {
	t.Helper()
	c, err := replayDir(t, sample)
	if err != nil {
		t.Fatal(err)
	}
	rubric := portalRubric(t, c, sample)
	sample = strings.Replace(sample, `"rubric_sha256": "RUBRIC"`, `"rubric_sha256": "`+rubric+`"`, 1)
	b, err := c.bindPacks([]byte(sample), "goal/portal", "", []importedJudged{{Criteria: "the app opened the billing portal for Pat", RubricSHA256: rubric}})
	if err != nil {
		return sample
	}
	return string(b)
}

// A format-2 sample grades offline with its recorded judgments and must settle as the live run
// did; a changed criteria or judge protocol is stale, never passed.
func TestReplayFormat2(t *testing.T) {
	crit := "the app opened the billing portal for Pat"
	for _, tc := range []struct{ name, sample, want string }{
		{"as recorded", bound(t, sampleV2("pass", crit, sax.EvidenceProtocol)), ""},
		{"a different settled state", bound(t, sampleV2("fail", crit, sax.EvidenceProtocol)), "parity: the live run settled fail"},
		{"criteria changed since", sampleV2("pass", "something else", sax.EvidenceProtocol), "stale: criteria that weren't judged"},
		{"the judge's protocol changed", bound(t, sampleV2("pass", crit, "sax-evidence-judge/0")), "stale: the evidence judge's protocol changed"},
		{"the evidence changed since", strings.Replace(bound(t, sampleV2("pass", crit, sax.EvidenceProtocol)), `"status": 302`, `"status": 303`, 1),
			"stale: the evidence pack"},
		{"never bound", sampleV2("pass", crit, sax.EvidenceProtocol), "stale: the evidence pack"},
		{"undecided samples are the live majority's", bound(t, strings.Replace(sampleV2("pass", crit, sax.EvidenceProtocol),
			`{"pass": true, "evidence": ["ex:0"]}, {"pass": false}]`, `{"undecided": true}, {"undecided": true}]`, 1)), "parity: the live run settled pass"},
		{"a pass live refused for its cites stays refused", bound(t, strings.ReplaceAll(sampleV2("fail", crit, sax.EvidenceProtocol),
			`"evidence": ["ex:0"]`, `"evidence": ["\"ex:0 returned 200\" (turn:start)"]`)), "want state pass, got fail"},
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
		{`{"run_id": "r1", "settled": {"state": "pass"}}`, `"settled", "judged" and "recorded" belong to a record file in format 2`},
		{`{"run_id": "r1", "recorded": {"provenance": "reference", "case": "x"}}`, `belong to a record file in format 2`},
		{`{"format": 2, "run_id": "r1", "settled": {"state": "pass"}, "recorded": {"provenance": "accepted", "case": "x"}}`, `recorded: want`},
		{`{"format": 2, "run_id": "r1", "settled": {"state": "pass"}, "recorded": {"provenance": "reference", "case": "x", "extra": 1}}`, `recorded: want`},
		{`{"format": 2, "run_id": "r1"}`, `a record file in format 2 needs "settled"`},
		{`{"format": 2, "run_id": "r1", "settled": {"state": "passed"}}`, `settled: want`},
		{`{"format": 2, "run_id": "r1", "settled": {"state": "pass", "extra": 1}}`, `settled: want`},
		{`{"format": 2, "run_id": "r1", "settled": {"state": "pass"}, "judged": [{"criteria": "x", "samples": [], "votes": 3}]}`, `unknown field`},
		{`{"format": 2, "run_id": "r1", "settled": {"state": "pass"}, "judged": [{"criteria": "x", "samples": []}, {"criteria": "x", "samples": []}]}`, `recorded twice`},
		{`{"run_id": "r1", "replies": [{"turn": "start", "text": "Done."}]}`, `only in format 2`},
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
	r := rec.Record{Case: "goal/portal", RunID: "r1", RunToken: "sxt0123", Turns: []rec.Turn{{Name: "start", Reply: "Done."}}, Given: []string{"acme"},
		Exercise: &rec.Exercise{Ran: true, Isolated: 99 * time.Second, Start: 100 * time.Second, End: 200 * time.Second, ReadyAt: 101 * time.Second, Stopping: 300 * time.Second,
			Requests: []rec.Request{{Event: rec.Event{Source: "exercise", Phase: "request:portal", At: 150 * time.Second}, Method: "POST",
				URL: "https://api.billing.example/v1/portal_sessions", Status: 200, Using: []string{"acme"}, Body: []byte(`{"customer": "cus_pat"}`), RespBody: []byte(`{"url": "https://portal.billing.example/s/1"}`)}},
			Answers: []rec.ExerciseAnswer{{ID: "portal", Method: "POST", URL: "http://localhost:3000/billing/portal", Status: 302}}}}
	b, _ := json.Marshal(r)
	dir := t.TempDir()
	pass := verdict.Sample{Pass: true, Evidence: []string{"ex:0", "turn:start"}}
	refused := verdict.Sample{Undecided: true, Reason: "undecided: the judge's pass didn't cite the evidence as it must", Evidence: []string{`"a quote of the run" (turn:start)`}}
	pack, rubric := livePack(t, c, r, dir)
	crit := "the app opened the billing portal for Pat"
	v := verdict.Run{State: verdict.StatePass, Assertions: []verdict.Assertion{{Description: crit, Reads: "judge_evidence",
		Applied: true, Source: verdict.SourceJudged, Judge: &verdict.JudgeRun{Protocol: sax.EvidenceProtocol, Samples: []verdict.Sample{pass, pass, refused}}}},
		JudgeRuns: []verdict.EvidenceRun{{Criteria: crit, Protocol: sax.EvidenceProtocol, PackSHA256: pack, RubricSHA256: rubric, Samples: []verdict.Sample{pass, pass, refused}}}}
	writeVerdict := func(v verdict.Run) {
		vb, _ := json.Marshal(v)
		if err := os.WriteFile(filepath.Join(dir, "verdict.json"), vb, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A verdict whose judgment wasn't made on this record's evidence (another run's, beside it),
	// under another rubric, or by a sax that didn't keep each judgment apart, isn't imported.
	for want, bad := range map[string]func(v *verdict.Run){
		"an evidence pack this run's record doesn't make": func(v *verdict.Run) { v.JudgeRuns[0].PackSHA256 = strings.Repeat("0", 64) },
		"instructions or a rubric this sax doesn't give":  func(v *verdict.Run) { v.JudgeRuns[0].RubricSHA256 = strings.Repeat("0", 64) },
		"protocol":                              func(v *verdict.Run) { v.JudgeRuns[0].Protocol = "sax-evidence-judge/0" },
		"judged by an older sax":                func(v *verdict.Run) { v.JudgeRuns = nil },
		"aren't judged on the run's record now": func(v *verdict.Run) { v.JudgeRuns[0].Criteria = "something else" },
	} {
		w := v
		w.JudgeRuns = append([]verdict.EvidenceRun(nil), v.JudgeRuns...)
		bad(&w)
		writeVerdict(w)
		if _, err := ImportRecord(b, c, ImportOptions{RunDir: dir}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v", want, err)
		}
	}
	writeVerdict(v)
	out, err := ImportRecord(b, c, ImportOptions{RunDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{`"format": 2`, `"run_token": "sxt0123"`, `"phase": "request:portal"`, `"settled": {`, `"state": "pass"`, sax.EvidenceProtocol, `"ex:0"`,
		`"isolated": 99`, `"ready_at": 101`, `"given": [`, `a quote of the run`, `"expect\": {\"state\": \"pass\"}`} {
		if !strings.Contains(s, want) {
			t.Errorf("import lacks %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, "sha256-pending") || !regexp.MustCompile(`"pack_sha256": "[0-9a-f]{64}"`).MatchString(s) {
		t.Errorf("the import's pack isn't bound:\n%s", s)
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

// livePack is the SHA-256 of the pack and the rubric the evidence judge reads of run r's own
// record, saved in dir, for the portal case's criteria: what a live judging records.
func livePack(t *testing.T, c *Config, r rec.Record, dir string) (pack, rubric string) {
	t.Helper()
	saxhook.Case(c.cases[r.Case], c.Suite).JudgeSaved(&r, dir, func(rb, evidence string) verdict.Sample {
		if _, ok := runfiles.EvidenceCriteria(rb); ok {
			sum := sha256.Sum256([]byte(evidence))
			pack, rubric = hex.EncodeToString(sum[:]), saxhook.EvidenceRubricSHA256(rb)
		}
		return verdict.Sample{Undecided: true}
	})
	if pack == "" {
		t.Fatal("the criteria weren't judged on the record")
	}
	return pack, rubric
}

// A run of a case's reference imports with how it was recorded; SampleRecorded reads it back, and SampleParity grades
// the sample in memory as its test will: a sample whose recorded state isn't what it grades to fails parity.
func TestImportReferenceAndParity(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(portalConfig, "TESTS", "[]", 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := rec.Record{Case: "goal/portal", Wording: "plain", RunID: "r1", RunToken: "sxt0123", Turns: []rec.Turn{{Name: "start", Reply: "Done."}}, Given: []string{"acme"},
		Exercise: &rec.Exercise{Ran: true, Isolated: 99 * time.Second, Start: 100 * time.Second, End: 200 * time.Second, ReadyAt: 101 * time.Second, Stopping: 300 * time.Second,
			Requests: []rec.Request{{Event: rec.Event{Source: "exercise", Phase: "request:portal", At: 150 * time.Second}, Method: "POST",
				URL: "https://api.billing.example/v1/portal_sessions", Status: 200, Using: []string{"acme"}, Body: []byte(`{"customer": "cus_pat"}`), RespBody: []byte(`{"url": "https://portal.billing.example/s/1"}`)}},
			Answers: []rec.ExerciseAnswer{{ID: "portal", Method: "POST", URL: "http://localhost:3000/billing/portal", Status: 302}}}}
	b, _ := json.Marshal(r)
	dir := t.TempDir()
	vb, _ := json.Marshal(verdict.Run{State: verdict.StatePass})
	if err := os.WriteFile(filepath.Join(dir, "verdict.json"), vb, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := ImportRecord(b, c, ImportOptions{RunDir: dir, Reference: true})
	if err != nil {
		t.Fatal(err)
	}
	got, settled, ok := SampleRecorded(out)
	if !ok || got.Provenance != ProvenanceReference || got.Case != "goal/portal" || got.TaskVersion != "plain" || got.By == "" || settled != verdict.StatePass {
		t.Fatalf("SampleRecorded = %+v %q %v", got, settled, ok)
	}
	state, failures, err := c.SampleParity(out, "goal/portal", "plain")
	if err != nil {
		t.Fatal(err)
	}
	if len(failures) > 0 || state == "" {
		t.Fatalf("parity of the import: %q %v", state, failures)
	}
	// The same run recorded as settling otherwise fails parity.
	other := verdict.StateFail
	if state == verdict.StateFail {
		other = verdict.StatePass
	}
	tampered := strings.Replace(string(out), `"settled": {
    "state": "`+state+`"`, `"settled": {
    "state": "`+other+`"`, 1)
	if tampered == string(out) {
		t.Fatal("the test couldn't change the sample's settled state")
	}
	if _, failures, err := c.SampleParity([]byte(tampered), "goal/portal", "plain"); err != nil || len(failures) == 0 || !strings.Contains(failures[0], "parity") {
		t.Fatalf("a sample that doesn't grade as recorded: %v %v", failures, err)
	}
	if _, _, ok := SampleRecorded([]byte(`{"format": 2, "settled": {"state": "pass"}}`)); ok {
		t.Error("a sample that doesn't say how it was recorded read as one")
	}
}

// A cite of the run's own request or command moves to the import's position; one of an item the
// import drops can't be replayed.
func TestCiteRemap(t *testing.T) {
	m := citeMap{req: map[int]int{3: 0}, cmd: map[int]int{5: 1}}
	for in, want := range map[string]string{"req:3": "req:0", "[req:3]": "[req:0]", "cmd:5": "cmd:1", "ex:3": "ex:3", "turn:start": "turn:start", "a quote": "a quote"} {
		if got, ok := m.remap(in); !ok || got != want {
			t.Errorf("%s: %s %v, want %s", in, got, ok, want)
		}
	}
	if _, ok := m.remap("req:1"); ok {
		t.Error("a dropped request's cite was kept")
	}
}

// A replayed judged check (not criteria) answers from its recorded samples; one not recorded is
// undecided, not stale (parity catches a change it makes).
func TestReplayJudgedRubric(t *testing.T) {
	var stale []string
	j := replayJudge(replayParts{rubrics: map[string]importedJudged{"the reply names the order": {Rubric: "the reply names the order", Samples: []importedJudgeSample{{Pass: true}}}}}, &stale)
	if s := j("the reply names the order", "bundle"); !s.Pass || s.Undecided {
		t.Errorf("recorded rubric: %+v", s)
	}
	if s := j("another rubric", "bundle"); !s.Undecided || len(stale) != 0 {
		t.Errorf("unrecorded rubric: %+v, stale %q", s, stale)
	}
	crit := sax.EvidenceProtocol + "\n\n" + runfiles.EvidenceCriteriaOpen + "x" + runfiles.EvidenceCriteriaClose
	j(crit, "p")
	j(crit, "p")
	if len(stale) != 1 {
		t.Errorf("stale messages %q, want one", stale)
	}
}

// In suite_version 2 a test expects a settled state: "passed" would count a run that wasn't
// graded as a positive sample.
func TestV2RefusesExpectPassed(t *testing.T) {
	cfg := strings.Replace(portalConfig, "TESTS", `[{"name": "t", "case": "goal/portal", "record": {"replies": [{"turn": "start", "text": "Done."}]}, "expect": {"passed": true}}]`, 1)
	if _, err := Parse([]byte(cfg), "/suite/vendor.json", nil); err == nil || !strings.Contains(err.Error(), `expects a settled "state"`) {
		t.Errorf("err %v", err)
	}
}

// Format 2 keeps what grading reads of each request: a call sax fix replayed, a guard's block, an
// edge's mark, the read's method. Replayed, the same evidence grades the same.
func TestFormat2Fidelity(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(portalConfig, "TESTS", "[]", 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := rec.Record{Case: "goal/portal", RunID: "r1", RunToken: "sxt0123456789abcdef0123456789abcdef", Turns: []rec.Turn{{Name: "start", Reply: "Done."}},
		Requests: []rec.Request{{Event: rec.Event{Source: "shell", At: 5 * time.Second}, Method: "GET", URL: "https://api.billing.example/v1/x", Status: 200,
			RespHeader: map[string][]string{"Cf-Mitigated": {"challenge"}}}},
		Exercise: &rec.Exercise{Ran: true, Isolated: 99 * time.Second, Start: 100 * time.Second, End: 200 * time.Second, Stopping: 202 * time.Second,
			Requests: []rec.Request{{Event: rec.Event{Source: "exercise", Phase: "request:portal", At: 150 * time.Second}, Method: "POST", Replay: "hit",
				URL: "https://api.billing.example/v1/portal_sessions", Status: 200, Body: []byte(`{"customer": "cus_pat"}`), RespBody: []byte(`{"url": "https://portal.billing.example/s/1"}`)}},
			Answers: []rec.ExerciseAnswer{{ID: "portal", Method: "POST", URL: "http://localhost:3000/billing/portal", Status: 302, Error: "slow", Body: []byte(`{"note": "sxt0123"}`),
				RespHeader: map[string][]string{"Location": {"https://app.example/cb?state=s1#access_token=leaked"}}}}},
		Verify: map[string][]rec.Request{"sub": {{Event: rec.Event{Phase: "after", At: 201 * time.Second}, Method: "POST", URL: "https://api.billing.example/v1/q", Status: 200, Blocked: "g", TokenURL: true}}}}
	b, _ := json.Marshal(r)
	dir := t.TempDir()
	vb, _ := json.Marshal(verdict.Run{State: verdict.StateFail}) // as the record grades (the replayed call proves nothing): the import checks parity
	if err := os.WriteFile(filepath.Join(dir, "verdict.json"), vb, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := ImportRecord(b, c, ImportOptions{RunDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{`"run_token": "sxt0123456789abcdef0123456789abcdef"`, `"stopping": 202`, `"token_url": true`, `"replay": "hit"`, `"Cf-Mitigated": "challenge"`, `"source": "shell"`, `"at": 5`, `"error": "slow"`, `"blocked_by": "g"`, `"body": "{\"note\":\"sxt0123\"}"`} {
		if !strings.Contains(s, want) {
			t.Errorf("import lacks %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, "leaked") || !strings.Contains(s, `"Location": "https://app.example/cb?state=s1"`) {
		t.Errorf("a Location's fragment was kept:\n%s", s)
	}
	if strings.Count(s, `"method": "POST"`) < 3 {
		t.Errorf("the verify read's method wasn't kept:\n%s", s)
	}
	// Replayed, the same evidence grades the same (the import itself refuses otherwise): the
	// replayed call doesn't prove offline.
	if _, failures, err := c.SampleParity(out, "goal/portal", ""); err != nil || len(failures) > 0 {
		t.Errorf("a replayed call proved offline: %v %v", failures, err)
	}
}
