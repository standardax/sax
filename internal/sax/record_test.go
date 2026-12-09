package sax

import (
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// Record.Harness gives the run's harness with its traits as the registry has them: what a check
// reading the run needs (checks.Pages' fetch status and working folder) without sax's internals.
func TestRecordHarnessTraits(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		keepsCwd, fetchStatusUnknown bool
	}{
		{name: "claude-code", keepsCwd: true},
		{name: "codex", fetchStatusUnknown: true},
		{name: "reference"},
		{name: ""},
	} {
		r := newRecord(&rec.Record{Harness: rec.Harness{Name: tc.name, Version: "1.2.3", Model: "m"}}, "", nil)
		want := Harness{Name: tc.name, Version: "1.2.3", Model: "m", KeepsCwd: tc.keepsCwd, FetchStatusUnknown: tc.fetchStatusUnknown}
		if got := r.Harness(); got != want {
			t.Errorf("%q: Harness() = %+v, want %+v", tc.name, got, want)
		}
	}
}

// A tool call the harness refused is in the record's RejectedCalls, from rejected_calls.
func TestRejectedCalls(t *testing.T) {
	r := newRecord(&rec.Record{Rejected: []rec.RejectedCall{{Event: rec.Event{Turn: "start", At: time.Second}, Tool: "bash",
		Args: []byte(`{"command":"ls"}`), Error: "No such tool available: bash"}}}, t.TempDir(), nil)
	got := r.RejectedCalls()
	if len(got) != 1 || got[0].Tool != "bash" || got[0].Source != FromHarness || got[0].Turn != "start" || string(got[0].Args) != `{"command":"ls"}` {
		t.Fatalf("%+v", got)
	}
}
