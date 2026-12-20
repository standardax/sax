package runner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// TestReissuedPartStaysRedacted: Reset issuing a part again replaces the value the proxy swaps, and
// the earlier value, which may still turn up in an answer or a log, stays redacted (each long line
// of a multiline one too).
func TestReissuedPartStaysRedacted(t *testing.T) {
	r := &run{rec: &rec.Record{Placeholders: map[string]string{}}, store: secretStore{creds: map[string]*credRun{
		"acme": {c: CredentialSpec{Name: "acme"}, real: map[string]string{}, ph: map[string]string{"key": "PLACEHOLDER-acme-key-0000000000"}},
	}}}
	h := setupHandle{r: r}
	first := "firsttokenAAAAAAAAAAAAAAAAAAAAAAAA1\nfirstlineTWOBBBBBBBBBBBBBBBBBBBBBB"
	second := "secondtokenBBBBBBBBBBBBBBBBBBBBBBB2"
	for _, v := range []string{first, second} {
		if err := h.Issue("acme", map[string]string{"key": v}); err != nil {
			t.Fatal(err)
		}
	}
	out := r.redactor().String("a=" + first + " b=" + second + " c=firstlineTWOBBBBBBBBBBBBBBBBBBBBBB")
	for _, v := range []string{"firsttokenAAAA", "firstlineTWO", second} {
		if strings.Contains(out, v) {
			t.Errorf("%q survived redaction: %s", v, out)
		}
	}
}

// TestIssuedEdgeWhitespaceRefused: an issued part with edge whitespace is refused before anything
// changes (a vendor echoing it trimmed would get past the shield).
func TestIssuedEdgeWhitespaceRefused(t *testing.T) {
	r := &run{rec: &rec.Record{Placeholders: map[string]string{}}, store: secretStore{creds: map[string]*credRun{
		"acme": {c: CredentialSpec{Name: "acme"}, real: map[string]string{}, ph: map[string]string{"key": "PLACEHOLDER-acme-key-0000000000"}},
	}}}
	err := setupHandle{r: r}.Issue("acme", map[string]string{"key": "issuedtokenAAAAAAAAAAAAAAAAAAAAAA\n"})
	if err == nil || !strings.Contains(err.Error(), "whitespace") {
		t.Fatalf("got %v", err)
	}
	if len(r.store.creds["acme"].real) != 0 {
		t.Error("a refused issue changed the credential")
	}
}

// TestHiddenValueTrimmed: a hidden value with a trailing newline is shielded trimmed, so an echo of
// it without the newline is still caught.
func TestHiddenValueTrimmed(t *testing.T) {
	var s secretStore
	s.hide("acme", "token", "hiddentokenAAAAAAAAAAAAAAAAAAAA\n")
	rs := s.hiddenRedactions()
	if len(rs) != 1 || rs[0].Value != "hiddentokenAAAAAAAAAAAAAAAAAAAA" {
		t.Fatalf("got %+v", rs)
	}
}

// TestInterruptedCleanupErrorRedacted: a run interrupted after Reset returns Cleanup's error
// redacted, still unwrapping to the interruption's cause.
func TestInterruptedCleanupErrorRedacted(t *testing.T) {
	spec := testSpec(t, "x/cleanup-redacted")
	key := "sk-ant-api03-" + strings.Repeat("k", 40) // testSpec's harness key: a real value
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}}, nil })
	ctx, cancel := context.WithCancel(context.Background())
	hooks := Hooks{Reset: func(SetupHandle) error { cancel(); return nil }, Drive: startOnly,
		Cleanup: func(SetupHandle, *rec.Record) error { return errors.New("cleanup trouble with " + key) }}
	_, err := Run(ctx, spec, hooks)
	if err == nil || !strings.Contains(err.Error(), "interrupted before it started") || !strings.Contains(err.Error(), "cleanup trouble") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), key) {
		t.Errorf("the error holds the harness key: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the error no longer unwraps to its cause: %v", err)
	}
}
