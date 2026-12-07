package sax

import (
	"context"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

func TestValidateLiveReportsUnverifiedAndSkipped(t *testing.T) {
	t.Setenv("NO_COLOR", "1") // plain marks
	s := NewSuite(Product{Name: "X"}, Cases(
		Case{ID: "a/no-ref", Wordings: []Wording{{ID: "w", Text: "t"}}},
		Case{ID: "b/skipped", Skip: "draft", Reference: "ref", Wordings: []Wording{{ID: "w", Text: "t"}}},
	))
	var b strings.Builder
	if failed := validateLiveV(context.Background(), &b, s.lower(), runOptions{RunDir: t.TempDir()}, false); failed {
		t.Fatalf("unverified and skipped cases aren't failures:\n%s", b.String())
	}
	out := b.String()
	if !strings.Contains(out, "  a/no-ref                                   --") ||
		!strings.Contains(out, "    unverified: no Reference and no accepted run (sax accept)") ||
		!strings.Contains(out, "  b/skipped                                  --") || !strings.Contains(out, "    skipped: draft") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestFailedRequests(t *testing.T) {
	var b strings.Builder
	failedRequests(&b, &rec.Record{Requests: []rec.Request{
		{Method: "GET", URL: "https://api.example.com/ok", Status: 200},
		{Method: "POST", URL: "https://api.example.com/orders", Status: 422, RespBody: []byte(`{"error": "bad   sku"}`)},
		{Method: "POST", URL: "https://api.anthropic.com/v1/messages", Status: 500, Harness: true},
	}})
	if out := b.String(); !strings.Contains(out, "  POST https://api.example.com/orders -> 422\n    {\"error\": \"bad sku\"}") ||
		strings.Contains(out, "anthropic") || strings.Contains(out, "/ok") {
		t.Fatalf("failed requests: %s", out)
	}
}

type replySess struct{}

func (replySess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "done"}, nil
}

// validate -live runs a case whose credentials are Live only with -allow-live; without it the case
// is refused, saying so, and nothing runs.
func TestValidateLiveRefusesLiveCredentials(t *testing.T) {
	t.Setenv("SAX_TEST_LIVE_KEY", "sk_live_0123456789abcdef")
	cred := Credential{Name: "billing", Live: true, Secrets: map[string]string{"key": "SAX_TEST_LIVE_KEY"},
		AgentEnv: map[string]string{"key": "BILLING_KEY"}, Scope: []Pattern{Host("api.billing.example").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	c := Case{ID: "use/charge", Reference: "ref", Wordings: []Wording{{ID: "w", Text: "t"}},
		World: World{Credentials: []Credential{cred}},
		Drive: func(d *Driver) { d.Start(Give(cred)) },
		Check: func(t *T, r *Record) { t.Never(r.Requests().Blocked().Exists()) }}
	s := NewSuite(Product{Name: "X"}, Cases(c))
	started := 0
	l := &runner.Launcher{Start: func(ctx context.Context, l runner.Launch) (runner.Started, error) {
		started++
		return runner.Started{Session: replySess{}}, nil
	}}
	var b strings.Builder
	if failed := validateLiveV(context.Background(), &b, s.lower(), runOptions{RunDir: t.TempDir(), Launcher: l}, false); !failed || started != 0 ||
		!strings.Contains(b.String(), "Failure — use/charge (refused)\n  its credentials billing are Live (real money or real data); validate -live runs such a case only") {
		t.Fatalf("without -allow-live: failed, started %d:\n%s", started, b.String())
	}
	b.Reset()
	if failed := validateLiveV(context.Background(), &b, s.lower(), runOptions{RunDir: t.TempDir(), Launcher: l, Live: true}, false); failed || started != 1 {
		t.Fatalf("with -allow-live: started %d:\n%s", started, b.String())
	}
}
