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
