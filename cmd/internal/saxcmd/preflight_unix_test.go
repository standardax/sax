//go:build unix

package saxcmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
)

// A blocked preflight starts no step, keyed or pick: the child never runs.
func TestSetupFailureStartsNoStep(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChild(t, scratch, 0)
	t.Setenv("ACME_TEST_KEY", "acme_sk_9f8e7d6c5b4a39281706f5e4d3c2b1a0")
	stubPreflight(t, runfiles.Preflight{Result: runfiles.PreflightSetupFailure, Message: "the test account's key was refused on api.acme.example (401)"})
	o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000, yes: true, keyed: true}
	b := newBuilder(c, modeKeyed)
	if code := agentRuns(context.Background(), c, o, modeKeyed, probeSaw(401, nil), b, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(scratch, "args")); err == nil {
		t.Fatalf("a step ran after a setup failure: %v", stepArgs(t, scratch))
	}
	if !b.failed || b.rep.Preflight == nil {
		t.Errorf("failed %v, preflight %v (gate %+v)", b.failed, b.rep.Preflight, b.rep.Gate)
	}
	// The same run with the account passing runs its steps.
	stubPreflight(t, runfiles.Preflight{Result: runfiles.PreflightPass})
	b = newBuilder(c, modeKeyed)
	agentRuns(context.Background(), c, o, modeKeyed, probeSaw(401, nil), b, io.Discard)
	if _, err := os.Stat(filepath.Join(scratch, "args")); err != nil {
		t.Errorf("no step ran after a passing preflight (gate %+v, warnings %v)", b.rep.Gate, b.rep.Warnings)
	}
}
