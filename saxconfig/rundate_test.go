package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
)

// runDateConfig compares what the agent got back with the run's date ("published in the week
// before the run"), says {{run_date}} in a wording, a follow-up, a step and a grading command's
// environment, and gives it to the drive as a var.
const runDateConfig = `{
  "product": "Acme Posts", "domains": ["posts.example"], "home": "https://posts.example/",
  "docs": ["https://docs.posts.example/"],
  "patterns": {"api": "api.posts.example/*"},
  "credentials": [{"name": "acme", "secrets": {"key": "ACME_KEY"}, "agent_env": {"key": "ACME_API_KEY"},
    "placement": {"key": ["header:Authorization"]}, "scope": ["@api"]}],
  "cases": [{"id": "use/recent", "limits": {"turns": 2, "usd": 1, "timeout_minutes": 5},
    "world": {"credentials": ["acme"], "env": {"SINCE": "{{run_date}}"},
      "setup": [{"name": "name the run's list", "save": [{"state": "list", "value": "posts-{{run_date}}"}]}]},
    "wordings": [{"id": "task", "text": "Using the key in {{env \"acme\"}}, find the posts published in the 7 days before {{run_date}} and tell me their titles."}],
    "drive": {"start": {"vars": {"week_ago": {"run_date": true, "days": -7}}},
      "then": [{"if": {"asked": "last"}, "say": "Yes, the week before {{run_date}}.", "name": "go-ahead"}]},
    "define": {"posts": {"requests": {"method": "GET", "to": "@api", "ok": true}}},
    "checks": [
      {"require": {"as": "read the posts", "exists": "posts"}},
      {"require": {"as": "the newest post it read is from the week before the run",
        "value": {"resp": "posts.0.published_at", "of": {"from": "posts", "latest": true}},
        "is": {"all_of": [{"after": {"run_date": true, "days": -7}}, {"not_after": {"run_date": true, "days": 1}}]}}}
    ]}],
  "tests": [
    {"name": "this week's post", "case": "use/recent", "expect": {"passed": true},
     "record": {"run_date": "2026-03-10",
       "requests": [{"method": "GET", "url": "https://api.posts.example/v1/posts", "status": 200,
         "response": "{\"posts\": [{\"published_at\": \"2026-03-08T09:00:00Z\"}]}"}]}},
    {"name": "the run's own day counts", "case": "use/recent", "expect": {"passed": true},
     "record": {"run_date": "2026-03-10",
       "requests": [{"method": "GET", "url": "https://api.posts.example/v1/posts", "status": 200,
         "response": "{\"posts\": [{\"published_at\": \"2026-03-10T23:00:00Z\"}]}"}]}},
    {"name": "an older post", "case": "use/recent", "expect": {"fails": ["the newest post it read is from the week before the run"]},
     "record": {"run_date": "2026-03-10",
       "requests": [{"method": "GET", "url": "https://api.posts.example/v1/posts", "status": 200,
         "response": "{\"posts\": [{\"published_at\": \"2026-02-20T09:00:00Z\"}]}"}]}},
    {"name": "the Fake's own date", "case": "use/recent", "expect": {"passed": true},
     "record": {"requests": [{"method": "GET", "url": "https://api.posts.example/v1/posts", "status": 200,
         "response": "{\"posts\": [{\"published_at\": \"2025-12-30T09:00:00Z\"}]}"}]}}
  ]
}`

func TestRunDateInAConfig(t *testing.T) {
	c, err := Parse([]byte(runDateConfig), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c.RunTests() {
		if len(r.Failures) > 0 {
			t.Errorf("%s: %v", r.Name, r.Failures)
		}
	}
	// validate's offline proofs: each requirement fails on an empty record and has a passing
	// example (synthesized against the Fake's date), and the wording and follow-up render.
	findings, _ := saxhook.Suite(c.Suite).Offline("")
	if len(findings) > 0 {
		t.Errorf("validate: %v", findings)
	}
	// The manifest names the run's date in words, never a date, so it reads the same any day.
	m := strings.Join(c.Steps["use/recent"], "\n")
	if strings.Contains(m, "2026") {
		t.Errorf("steps name a date: %s", m)
	}
}

// The step's, the grading environment's and the drive var's run date are the run's.
func TestRunDateInStepsAndGradeEnv(t *testing.T) {
	c, err := Parse([]byte(runDateConfig), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeSetup()
	if err := runSteps(f, nil, nil, c.stepsOf(t, "use/recent"), false); err != nil {
		t.Fatal(err)
	}
	if f.state["list"] != "posts-2026-03-10" {
		t.Errorf("state %v", f.state)
	}
	var env map[string]string
	cs := sax.Case{ID: "use/env", Check: func(tt *sax.T, r *sax.Record) {
		env = expandGradeEnv(map[string]string{"SINCE": "{{ run_date }}", "ID": "{{runid}}"}, r)
		tt.Require(r.Replies().Exists())
	}}
	saxtestJudge(t, c, cs, func(f *sax.Fake) { f.RunDate("2026-03-10"); f.Reply("start", "done") })
	if env["SINCE"] != "2026-03-10" || env["ID"] != "ax-fake-run" {
		t.Errorf("grade env %v", env)
	}
}

func TestRunDateRefused(t *testing.T) {
	base := runDateConfig
	for name, tc := range map[string]struct{ from, to, want string }{
		"days out of range": {`"days": -7}}, {"not_after"`, `"days": -99999}}, {"not_after"`, "days: want a whole number"},
		"days not whole":    {`"days": -7}}, {"not_after"`, `"days": -1.5}}, {"not_after"`, "want a whole number"},
		"run_date false":    {`{"run_date": true, "days": 1}`, `{"run_date": false, "days": 1}`, "only true means anything"},
		"in a guard": {`"cases": [`, `"guards": [{"name": "old posts", "method": "POST", "urls": ["api.posts.example/v1/posts"],
			"when": {"date": {"eq": {"run_date": true}}}}], "cases": [`, `"run_date" reads a record`},
		"a step's unknown template": {`"posts-{{run_date}}"`, `"posts-{{rundate}}"`, "{{run_date}}"},
		"a test's bad date":         {`"run_date": "2026-03-10",`, `"run_date": "10/03/2026",`, "YYYY-MM-DD"},
	} {
		src := strings.Replace(base, tc.from, tc.to, 1)
		if src == base {
			t.Fatalf("%s: nothing replaced", name)
		}
		_, err := Parse([]byte(src), "/suite/vendor.json", nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// A sax-check task's outcome uses the same values: the run's date compiles there too.
func TestRunDateInATaskOutcome(t *testing.T) {
	_, err := CompileOutcome([]byte(`{"deliverable": {"file": "recent.py"}, "checks": [
	  {"require": {"exists": {"from": "deliverable_last", "output": {"contains": {"run_date": true, "days": -1}}}}}]}`), "/tasks/0/outcome")
	if err != nil {
		t.Fatal(err)
	}
}

// A config suite's case is capped at proxy.DefaultMaxRequests of the agent's keyed requests unless
// its limits give max_requests; a negative one is refused.
func TestConfigMaxRequests(t *testing.T) {
	limits := `"limits": {"turns": 2, "usd": 1, "timeout_minutes": 5}`
	for _, tc := range []struct {
		with string
		want int
		bad  bool
	}{{limits, 200, false}, {`"limits": {"turns": 2, "max_requests": 5000}`, 5000, false}, {`"limits": {"max_requests": -1}`, 0, true}, {`"limits": {"max_requests": 0}`, 0, true}} {
		c, err := Parse([]byte(strings.Replace(runDateConfig, limits, tc.with, 1)), "/suite/vendor.json", nil)
		if tc.bad {
			if err == nil || !strings.Contains(err.Error(), "max_requests") {
				t.Errorf("%s: err %v", tc.with, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if cs, ok := c.Case("use/recent"); !ok || cs.Limits.MaxRequests != tc.want {
			t.Errorf("%s: max requests %d, want %d", tc.with, cs.Limits.MaxRequests, tc.want)
		}
	}
}
