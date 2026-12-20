package runner

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A request of the harness's own the proxy refused as none of its CLI's calls is noted with its
// method and path (a CLI version sending its key somewhere new), its query left out.
func TestHarnessCallRefusalsNoted(t *testing.T) {
	r := &run{rec: &rec.Record{Requests: []rec.Request{
		{Method: "POST", URL: "https://api.anthropic.com/v1/messages?beta=true", Harness: true},
		{Method: "POST", URL: "https://api.anthropic.com/v1/new_thing?x=1", Harness: true, Refused: rec.RefusedHarnessCall},
		{Method: "POST", URL: "https://api.anthropic.com/v1/new_thing?x=2", Harness: true, Refused: rec.RefusedHarnessCall},
		{Method: "POST", URL: "https://api.vendor.test/v1/x", Refused: rec.RefusedRequestCap},
	}}}
	r.noteHarnessRefusals()
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "refused 2 request(s)") || !strings.Contains(r.notes[0], "(POST api.anthropic.com/v1/new_thing)") {
		t.Errorf("notes %q", r.notes)
	}
	r = &run{rec: &rec.Record{}}
	if r.noteHarnessRefusals(); len(r.notes) != 0 {
		t.Errorf("notes without refusals: %q", r.notes)
	}
}
