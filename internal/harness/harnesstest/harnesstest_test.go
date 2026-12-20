package harnesstest

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// brokenEnv names the broken harness TestBrokenHarness runs the suite on, in a child process.
const brokenEnv = "SAX_HARNESSTEST_BROKEN"

// broken is a harness's session that breaks the contract as its flaws say: reading its version
// every turn, or reporting negative usage.
type broken struct {
	env                    harness.SessionEnv
	versionEachTurn, minus bool
}

func (b broken) Turn(ctx context.Context, _, message string) (harness.TurnResult, error) {
	var out bytes.Buffer
	res, err := b.env.Sandbox.Exec(ctx, []string{"broken", "-p"}, sandbox.ExecOptions{Stdin: []byte(message), Stdout: &out})
	if err == nil && (res.ExitCode != 0 || out.Len() == 0) {
		err = errors.New("no result")
	}
	tr := harness.TurnResult{Raw: out.Bytes(), Reply: "done"}
	if out.Len() > 0 {
		tr.Usage = &rec.Usage{Input: 10, Output: 2}
		if b.minus {
			tr.Usage.Output = -2
		}
	}
	if b.versionEachTurn {
		v, _ := b.env.Sandbox.Exec(ctx, []string{"broken", "--version"}, sandbox.ExecOptions{})
		tr.Version = string(v.Stdout)
	}
	return tr, err
}

func (broken) Close() {}

// register registers a harness whose sessions are broken as b says.
func register(name string, rank int, b broken) {
	harness.Register(harness.Def{Name: name, Rank: rank, Agent: true, CLI: "broken",
		Defaults: harness.Defaults{Image: "broken:1", KeyEnv: "BROKEN_KEY"},
		KeyVar:   "BROKEN_KEY", KeyScope: []harness.Scope{{Host: "api.broken.dev", Path: "/*"}}, Hosts: []string{"api.broken.dev"},
		KeyCalls:   []harness.Call{{Method: "POST", Host: "api.broken.dev", Path: "/v1/x"}},
		NewSession: func(env harness.SessionEnv) harness.Session { b.env = env; return b }})
}

// TestBrokenHarnessChild runs the suite on the harness brokenEnv names: only as TestBrokenHarness's
// child, which expects it to fail.
func TestBrokenHarnessChild(t *testing.T) {
	switch os.Getenv(brokenEnv) {
	case "version":
		register("broken-version", 1, broken{versionEachTurn: true})
		Run(t, "broken-version", Fixtures{Dir: "testdata"})
	case "usage":
		register("broken-usage", 1, broken{minus: true})
		Run(t, "broken-usage", Fixtures{Dir: "testdata"})
	case "def":
		harness.Register(harness.Def{Name: "broken-def", Rank: 1, Agent: true, CLI: "broken", Defaults: harness.Defaults{Image: "broken:1"},
			KeyVar: "BROKEN_KEY", KeyScope: []harness.Scope{{Host: "api.broken.dev", Path: "/*"}}, Hosts: []string{"api.broken.dev"},
			KeyCalls:   []harness.Call{{Method: "POST", Host: "api.broken.dev", Path: "/v1/x"}},
			NewSession: func(env harness.SessionEnv) harness.Session { return broken{env: env} }})
		Run(t, "broken-def", Fixtures{Dir: "testdata"})
	default:
		t.Skip("runs as TestBrokenHarness's child")
	}
}

// The suite fails a harness that breaks the contract: one that reads its version every turn, one
// that reports negative usage, one whose defaults name no key variable. A harness that keeps it
// passes (each driver's TestHarnessContract).
func TestBrokenHarness(t *testing.T) {
	for flaw, want := range map[string]string{
		"version": "the version was read 2 times",
		"usage":   "negative usage",
		"def":     "lack an image or a key variable",
	} {
		t.Run(flaw, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestBrokenHarnessChild$", "-test.v")
			cmd.Env = append(os.Environ(), brokenEnv+"="+flaw)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("the suite passed a harness that %s:\n%s", flaw, out)
			}
			if !strings.Contains(string(out), want) {
				t.Errorf("the suite's failure doesn't say %q:\n%s", want, out)
			}
		})
	}
}
