package textfmt

import "testing"

// NO_COLOR or TERM=dumb make the output plain ASCII (report's and manifest's -ascii flag is gone:
// these are the one way); neither leaves the Unicode marks.
func TestPlainFromEnvironment(t *testing.T) {
	for _, c := range []struct {
		noColor, term string
		want          bool
	}{{"1", "", true}, {"", "dumb", true}, {"", "", false}, {"", "xterm-256color", false}} {
		t.Setenv("NO_COLOR", c.noColor)
		t.Setenv("TERM", c.term)
		if got := Plain(); got != c.want {
			t.Errorf("NO_COLOR=%q TERM=%q: Plain %v", c.noColor, c.term, got)
		}
	}
}
