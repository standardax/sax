package saxcmd

import (
	"encoding/json"
	"strings"
	"testing"
)

// A keyed run warns about each task with no outcome: nothing proves it was done.
func TestNoOutcomeWarnings(t *testing.T) {
	c := &Config{}
	c.Tasks = []Task{{ID: "with", Prompt: "p", Outcome: json.RawMessage(`{"checks": []}`)}, {ID: "without", Prompt: "p"}}
	ws := noOutcomeWarnings(c)
	if len(ws) != 1 || !strings.HasPrefix(ws[0], `tasks[1]: no outcome: nothing proves the task "without" was done`) {
		t.Errorf("warnings %q", ws)
	}
}
