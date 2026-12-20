package saxcmd

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestCommandFieldEchoesNoSecret: the JSON's command never holds key upload's one-time link, a
// key pasted into --env, an approval code or a key pasted anywhere else, even on a usage error.
func TestCommandFieldEchoesNoSecret(t *testing.T) {
	t.Setenv("SAX_CUSTODY_UNSET", "")
	tok := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	pasted := "sk_test_" + "PASTEDKEYVALUE1234567890"
	for _, args := range [][]string{
		{"key", "upload", "--test", "abc12345", "--env", "SAX_CUSTODY_UNSET", "--url", "https://share.example/keys/abc12345/" + tok, "--format", "json"},
		{"key", "upload", "--test", "abc12345", "--env", pasted, "--url=https://share.example/keys/abc12345/" + tok, "--format", "json"},
		{"key", "upload", "--test", "abc12345", "--env", "SAX_CUSTODY_UNSET", "--url", pasted, "--format", "json"},
	} {
		var o, e bytes.Buffer
		entry(context.Background(), args, &o, &e)
		for _, secret := range []string{tok, "PASTEDKEYVALUE"} {
			if strings.Contains(o.String(), secret) || strings.Contains(e.String(), secret) {
				t.Errorf("%v: output holds %s:\n%s\n%s", args, secret[:6], o.String(), e.String())
			}
		}
	}
	for _, line := range [][]string{
		{"test", "use", "--case", "pasted-" + pasted},
		{"test", "use", "--case=" + pasted},
		{"test", "use", "--" + pasted},
		{"test", "--api-token", "anything-at-all-123"},
	} {
		if got := shownLine(line); strings.Contains(got, "PASTEDKEYVALUE") || strings.Contains(got, "anything-at-all") {
			t.Errorf("%v shown as %q", line, got)
		}
	}
	if got := shownLine([]string{"test", "https://admin:hunter2@acme.example/?k=v"}); strings.Contains(got, "hunter2") || strings.Contains(got, "k=v") {
		t.Errorf("a URL shown as %q", got)
	}
}

// TestQuickHarnessUnknownPrefix: --quick never prints what comes before "=" in -harness-key-env as a
// harness name unless it is one: a pasted key's own "=" says nothing.
func TestQuickHarnessUnknownPrefix(t *testing.T) {
	pasted := "sk_live_" + "PASTEDKEYVALUE1234567890"
	_, err := quickHarness(t.TempDir(), pasted+"=x", func(string) string { return "" })
	if err == nil || strings.Contains(err.Error(), "PASTEDKEYVALUE") {
		t.Errorf("got %v", err)
	}
	if h, err := quickHarness(t.TempDir(), "codex=MY_KEY", func(string) string { return "" }); err != nil || h != "codex" {
		t.Errorf("a known harness: %q, %v", h, err)
	}
}
