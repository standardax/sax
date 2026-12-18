package saxconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mutantSuite copies the acme-mail v2 example with its recorded run made a recorded reference (format 2, settled
// pass, provenance reference), edit applied to sax.yaml first, and opens it.
func mutantSuite(t *testing.T, edit func(string) string) *Config {
	t.Helper()
	src := "../examples/v2/acme-mail"
	dir := t.TempDir()
	for _, f := range []string{"sax.yaml", "tests.yaml", "samples/ops-did-it-bounce.json"} {
		b, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		switch f {
		case "sax.yaml":
			b = []byte(edit(string(b)))
		case "samples/ops-did-it-bounce.json":
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			m["format"] = 2
			m["given"] = []string{}
			for i, q := range m["requests"].([]any) {
				q.(map[string]any)["at"] = i + 1 // format 2 records each request's time
			}
			m["settled"] = map[string]any{"state": "pass"}
			m["recorded"] = map[string]any{"provenance": "reference", "case": "ops/did-it-bounce", "task_version": "task"}
			b, _ = json.Marshal(m)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c, err := Open(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The example's facts check what they say: every constructible mutant of its recorded reference fails its fact.
func TestMutantsOfAStrongCase(t *testing.T) {
	c := mutantSuite(t, func(s string) string { return s })
	results := c.RunTests()
	for _, r := range results {
		if len(r.Failures) > 0 {
			t.Fatalf("%s: %v", r.Name, r.Failures)
		}
	}
	reps := c.Mutants(results)
	if len(reps) != 1 {
		t.Fatalf("reports %+v", reps)
	}
	r := reps[0]
	if len(r.Findings) > 0 || r.Killed < 3 {
		t.Fatalf("report %+v", r)
	}
}

// A fact that reads any email, not the one setup made, survives the mutant that swaps setup's ID; one whose matcher
// accepts anything survives its value mutants.
func TestMutantsFindWeakFacts(t *testing.T) {
	c := mutantSuite(t, func(s string) string {
		s = strings.Replace(s, "reads: 'GET /emails/{{setup.email_id}}'", "reads: 'GET /emails/{id}'", 1)
		return strings.Replace(s, "        body: {last_event: bounced}\n        id: the_email", "        body: {last_event: bounced}\n        id: the_email\n        as: the agent read GET /emails/<email_id> and the answer matched", 1)
	})
	results := c.RunTests()
	reps := c.Mutants(results)
	if len(reps) != 1 {
		t.Fatalf("reports %+v (tests %+v)", reps, results)
	}
	kinds := map[string]bool{}
	for _, f := range reps[0].Findings {
		kinds[f.Kind] = true
	}
	if !kinds[MutantSetup] {
		t.Errorf("no setup-value finding: %+v", reps[0])
	}
	cov := c.Coverage(results)
	if len(cov) != 1 || len(cov[0].Recorded) != 1 || cov[0].Recorded[0] != "task" || len(cov[0].Facts) == 0 {
		t.Fatalf("coverage %+v", cov)
	}
}

// A retried read matches the fact twice: changing the value in one event alone would leave the other holding it, so
// each value mutant changes every event the fact matched, and the strong case still has no survivor.
func TestMutantsOfARetriedRead(t *testing.T) {
	c := mutantSuite(t, func(s string) string { return s })
	for _, tc := range c.tests {
		var m map[string]any
		if err := json.Unmarshal(tc.raw, &m); err != nil {
			t.Fatal(err)
		}
		reqs := m["requests"].([]any)
		m["requests"] = append(reqs, reqs[1])
		b, _ := json.Marshal(m)
		for i := range c.tests {
			if c.tests[i].name == tc.name {
				c.tests[i].raw = b
			}
		}
		break
	}
	reps := c.Mutants(c.RunTests())
	if len(reps) != 1 || len(reps[0].Findings) > 0 {
		t.Fatalf("reports %+v", reps)
	}
}

// An exercise's recorded reference: its requests made the agent's own no longer prove the fact they proved; a fact
// that doesn't read the run's token survives the token mutant.
func TestMutantsOfAnExercise(t *testing.T) {
	dir := t.TempDir()
	sample := `{"format": 2, "run_id": "r1", "run_token": "sxt0123", "given": ["acme"], "replies": [{"turn": "start", "text": "Done."}],
	  "recorded": {"provenance": "reference", "case": "goal/portal", "task_version": "task"},
	  "exercise": {"ran": true, "isolated": 99, "start": 100, "end": 200, "ready_at": 101, "stopping": 210,
	    "requests": [{"phase": "request:portal", "method": "POST", "url": "https://api.billing.example/v1/portal_sessions", "status": 200,
	      "body": "{\"customer\": \"cus_pat\"}", "response": "{\"url\": \"https://portal.billing.example/s/1\"}", "using": ["acme"], "at": 150}],
	    "answers": [{"id": "portal", "method": "POST", "url": "http://localhost:3000/billing/portal", "status": 302, "at": 160}]},
	  "settled": {"state": "pass"}}`
	cfg := strings.Replace(portalConfig, "TESTS", `[{"name": "recorded", "case": "goal/portal", "wording": "task", "record_file": "samples/run.json", "expect": {"state": "pass"}}]`, 1)
	if err := os.MkdirAll(filepath.Join(dir, "samples"), 0o755); err != nil {
		t.Fatal(err)
	}
	for f, b := range map[string]string{"vendor.json": cfg, "samples/run.json": sample} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c, err := Open(filepath.Join(dir, "vendor.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	results := c.RunTests()
	for _, r := range results {
		if len(r.Failures) > 0 {
			t.Fatalf("%s: %v", r.Name, r.Failures)
		}
	}
	reps := c.Mutants(results)
	if len(reps) != 1 || reps[0].Facts == 0 || reps[0].Killed == 0 {
		t.Fatalf("reports %+v", reps)
	}
	token := false
	for _, f := range reps[0].Findings {
		switch f.Kind {
		case MutantAsAgent, MutantWitnesses:
			t.Errorf("finding %+v", f)
		case MutantToken:
			token = true
		}
	}
	// The fixture's fact reads the customer the app sent, never the run's token: another run's token leaves it
	// proving, and the token mutant says so.
	if !token {
		t.Errorf("no token finding on a fact that doesn't read the token: %+v", reps[0])
	}
}
