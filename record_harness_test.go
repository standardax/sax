package sax

import (
	"testing"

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
