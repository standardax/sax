package codex

import (
	"os"
	"regexp"
	"testing"
)

// Every key field is asked for has its pattern compiled once in fieldREs: a new one
// added to a call and not there would find nothing.
func TestFieldKeysCompiled(t *testing.T) {
	b, err := os.ReadFile("rollout.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := regexp.MustCompile(`field\(obj, "([a-z_]+)"\)`).FindAllStringSubmatch(string(b), -1)
	if len(calls) == 0 {
		t.Fatal("no field calls found; is the pattern right?")
	}
	for _, m := range calls {
		if fieldREs[m[1]] == nil {
			t.Errorf("field(obj, %q) has no compiled pattern", m[1])
		}
	}
	if got := field(`{search_query: [{q: "a"}], "open": [1]}`, "open"); got != "[1]" {
		t.Errorf("field open = %q", got)
	}
}
