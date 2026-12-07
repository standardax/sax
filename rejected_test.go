package sax

import (
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// A tool call the harness refused is in the record's RejectedCalls, from rejected_calls.
func TestRejectedCalls(t *testing.T) {
	r := newRecord(&rec.Record{Rejected: []rec.RejectedCall{{Event: rec.Event{Turn: "start", At: time.Second}, Tool: "bash",
		Args: []byte(`{"command":"ls"}`), Error: "No such tool available: bash"}}}, t.TempDir(), nil)
	got := r.RejectedCalls()
	if len(got) != 1 || got[0].Tool != "bash" || got[0].Source != FromHarness || got[0].Turn != "start" || string(got[0].Args) != `{"command":"ls"}` {
		t.Fatalf("%+v", got)
	}
}
