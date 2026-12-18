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
