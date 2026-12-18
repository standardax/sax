package manifest

import (
	"strings"
	"testing"
)

// manifest -diff shows a change to how a case tries the work: its exercise, exercise prompt,
// retry, verify steps, expected errors and Local.
func TestDiffShowsTrying(t *testing.T) {
	base := Case{ID: "c", Exercise: &Exercise{Start: []string{"npm", "start"}}, Verify: []VerifyStep{{Name: "sub"}},
		ExpectErrors: []ExpectedError{{Endpoint: "GET /x", Statuses: []int{404}}}, ExercisePrompt: "try it", Retry: "a reply"}
	for what, set := range map[string]func(c *Case){
		"exercise":        func(c *Case) { c.Exercise = &Exercise{Start: []string{"npm", "run", "dev"}} },
		"verify steps":    func(c *Case) { c.Verify = nil },
		"expected errors": func(c *Case) { c.ExpectErrors[0].Statuses = []int{409} },
		"exercise prompt": func(c *Case) { c.ExercisePrompt = "try it now" },
		"retry":           func(c *Case) { c.Retry = "" },
		"local":           func(c *Case) { c.Local = true },
	} {
		cur := base
		cur.ExpectErrors = append([]ExpectedError(nil), base.ExpectErrors...)
		set(&cur)
		var d Diff
		diffTrying(&d, "c", base, cur)
		if len(d.Changed) != 1 || !strings.Contains(d.Changed[0].Text, "c "+what) {
			t.Errorf("%s: %+v", what, d.Changed)
		}
	}
	var d Diff
	diffTrying(&d, "c", base, base)
	if len(d.Changed) != 0 {
		t.Errorf("no change: %+v", d.Changed)
	}
}
