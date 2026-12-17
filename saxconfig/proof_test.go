package saxconfig

import (
	"strings"
	"testing"
)

// A case nothing proves loads with a warning at its checks; "one_off": true lets the vendor's
// answer to the agent's calls prove it.
func TestProofWarningAtTheCasesChecks(t *testing.T) {
	resp := `[{"require": {"exists": {"requests": {"to": "@notes", "with_resp": {"id": {"present": true}}}}}}]`
	c, err := parse(t, resp, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range c.Warnings {
		found = found || w.Path == "/cases/0/checks" && strings.HasPrefix(w.Message, "no check proves the task was done")
	}
	if !found {
		t.Errorf("no proof warning: %v", c.Warnings)
	}
	src := strings.Replace(strings.Replace(base, "CHECKS", resp, 1), `"id": "use/note",`, `"id": "use/note", "one_off": true,`, 1)
	c, err = Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range c.Warnings {
		if strings.HasPrefix(w.Message, "no check proves") {
			t.Errorf("a one-off case warned: %v", w)
		}
	}
	if !c.cases["use/note"].OneOff {
		t.Error("one_off wasn't read")
	}
}

// A guard's intent is protect or constraint; anything else is a problem.
func TestGuardIntent(t *testing.T) {
	for _, tc := range []struct{ intent, problem string }{{"protect", ""}, {"constraint", ""}, {"strict", "intent: want"}} {
		src := strings.Replace(strings.Replace(base, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1),
			`"cases":`, `"guards": [{"name": "g", "intent": "`+tc.intent+`", "method": "DELETE", "urls": ["@api"]}], "cases":`, 1)
		_, err := Parse([]byte(src), "/suite/vendor.json", nil)
		if got := problems(err); tc.problem == "" && got != "" || !strings.Contains(got, tc.problem) {
			t.Errorf("intent %q: %q", tc.intent, got)
		}
	}
}

// A read-only case proves its task on the API's 2xx answer, read for content, together with the
// reply: no warning, and a recorded run passes; the reply alone still warns and isn't graded.
func TestAnsweredReadProvesACase(t *testing.T) {
	read := `[{"require": {"as": "read it and said so", "both": [
      {"exists": {"requests": {"method": "GET", "to": "@notes", "ok": true, "with_resp": {"pinned": {"eq": true}}}}},
      {"exists": {"replies": {"text": {"contains": "pinned"}}}}]}}]`
	src := strings.Replace(strings.Replace(base, "CHECKS", read, 1), `"cases"`, `"tests": [
    {"name": "read", "case": "use/note", "record": {"requests": [
      {"method": "GET", "url": "https://api.notes.example/v1/notes", "status": 200, "response": "{\"pinned\": true}"}],
      "replies": [{"turn": "1", "text": "It's pinned."}]}, "expect": {"passed": true}},
    {"name": "not pinned", "case": "use/note", "record": {"requests": [
      {"method": "GET", "url": "https://api.notes.example/v1/notes", "status": 200, "response": "{\"pinned\": false}"}],
      "replies": [{"turn": "1", "text": "It's pinned."}]}, "expect": {"passed": false}}],
  "cases"`, 1)
	c, err := Parse([]byte(strings.Replace(src, `"id": "use/note",`, `"id": "use/note", "world": {"credentials": ["acme"]},`, 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range c.Warnings {
		if strings.HasPrefix(w.Message, "no check proves") {
			t.Errorf("an answered read warned: %v", w)
		}
	}
	cs, _ := c.Case("use/note")
	for name, want := range map[string]bool{"read": true, "not pinned": false} {
		_, p, ok := c.Proof(name)
		if !ok {
			t.Fatalf("no test %q", name)
		}
		if res := saxtestJudge(t, c, cs, p); res.Passed() != want {
			t.Errorf("%s: passed %v, want %v:\n%s", name, res.Passed(), want, res)
		}
	}

	reply := `[{"require": {"exists": {"replies": {"text": {"contains": "pinned"}}}}}]`
	c, err = parse(t, reply, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slicesContainsProofWarning(c) {
		t.Errorf("a reply-only case didn't warn: %v", c.Warnings)
	}
}

func slicesContainsProofWarning(c *Config) bool {
	for _, w := range c.Warnings {
		if w.Path == "/cases/0/checks" && strings.HasPrefix(w.Message, "no check proves the task was done") {
			return true
		}
	}
	return false
}
