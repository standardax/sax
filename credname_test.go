package sax

import (
	"strings"
	"testing"
)

// A credential's name is the kind of its markers ("[redacted <name>/<part>]"), so it can't be a kind the detectors
// use (format, slot, unrecognized, obtained): Workspace.Secrets, judged again from the saved snapshot, would take
// its marker for a slot's and miss a leaked value.
func TestCredentialNamedLikeAMarkerKind(t *testing.T) {
	for _, name := range []string{"format", "slot", "unrecognized", "obtained"} {
		c := refCase(map[string]string{"key": "ACME_KEY"})
		c.World.Credentials[0].Name = name
		if f := strings.Join(worldFindings(c), "\n"); !strings.Contains(f, "credential "+name+": ") || !strings.Contains(f, "marker") {
			t.Errorf("%s: %q", name, f)
		}
	}
	if f := worldFindings(refCase(map[string]string{"key": "ACME_KEY"})); len(f) > 0 {
		t.Errorf("an ordinary name: %v", f)
	}
}
