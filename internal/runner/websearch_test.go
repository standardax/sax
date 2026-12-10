package runner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// argvSandbox records the command lines a session runs, and fails each.
type argvSandbox struct {
	sandboxtest.Fake
	argvs [][]string
}

func (a *argvSandbox) Exec(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
	a.argvs = append(a.argvs, argv)
	return sandbox.ExecResult{}, errors.New("no agent here")
}
func (a *argvSandbox) ReadProxyFile(context.Context, string) ([]byte, error) {
	return nil, errors.New("none")
}

// Spec.NoWebSearch reaches the harnesses that can turn their own web search off, and harness.WebSearch
// says what each run gets.
func TestNoWebSearch(t *testing.T) {
	for _, c := range []struct {
		harness, flag string
	}{{"claude-code", "--disallowedTools=WebSearch"}, {"codex", `web_search="disabled"`}} {
		for _, off := range []bool{false, true} {
			sb := &argvSandbox{}
			r := &run{spec: Spec{Harness: c.harness, Model: "m", NoWebSearch: off}, runDir: t.TempDir(), h: lookupHarness(c.harness)}
			_, _ = r.harnessSession(sb).Turn(context.Background(), "start", "Which API?")
			var turn []string
			for _, a := range sb.argvs {
				if len(a) > 1 && a[1] != "--version" {
					turn = a
				}
			}
			if slices.Contains(turn, c.flag) != off {
				t.Errorf("%s, NoWebSearch %v: %q", c.harness, off, strings.Join(turn, " "))
			}
		}
	}
	for _, c := range []struct {
		harness string
		off     bool
		want    string
	}{
		{"claude-code", true, "off"}, {"claude-code", false, "on"}, {"codex", true, "off"}, {"codex", false, "on"},
		{"agy", true, "on"}, {"chat", false, "off"},
	} {
		if got := harnessapi.WebSearch(c.harness, c.off); got != c.want {
			t.Errorf("WebSearch(%s, %v) = %s, want %s", c.harness, c.off, got, c.want)
		}
	}
}
