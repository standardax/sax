package configv2

import (
	"strings"
	"testing"
)

// TestPlaceholder: a brief's "<author: …>" placeholder left in a value, a task or a key refuses
// the config (V-PLACEHOLDER); the same case filled in loads.
func TestPlaceholder(t *testing.T) {
	for _, c := range []string{
		strings.Replace(good, "body: {last_event: bounced}", "body: {last_event: '<author: the status a reference run shows>'}", 1),
		strings.Replace(good, "Did our last email bounce?", "'Did our last <author: what> bounce?'", 1),
		strings.Replace(good, "body: {last_event: bounced}", "body: {'<author: a field>': bounced}", 1),
	} {
		if _, ds := load(t, base+"cases:\n"+c); !hasCode(ds, "V-PLACEHOLDER") {
			t.Errorf("no V-PLACEHOLDER: %v\n%s", ds, c)
		}
	}
	if _, ds := load(t, base+"cases:\n"+good); hasCode(ds, "V-PLACEHOLDER") {
		t.Errorf("a finished case: %v", ds)
	}
}
