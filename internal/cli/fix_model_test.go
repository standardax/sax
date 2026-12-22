package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// TestResolveSingleHarnessFlags verifies that single-harness commands (fix and non-repeating run)
// unwrap matching harness=value flags (matching run -n's PerHarness syntax) and refuse other
// harnesses, multiple harnesses, or malformed pairs with exit code 2.
func TestResolveSingleHarnessFlags(t *testing.T) {
	// Bare values stay unchanged.
	o := RunOptions{Harness: "claude-code", Model: "claude-opus-5-5", Image: "img:1", HarnessKeyEnv: "MY_KEY"}
	if err := resolveSingleHarnessFlags(&o); err != nil {
		t.Fatalf("bare values: %v", err)
	}
	if o.Model != "claude-opus-5-5" || o.Image != "img:1" || o.HarnessKeyEnv != "MY_KEY" {
		t.Errorf("bare values changed: %+v", o)
	}

	// Matching harness=value unwraps to the bare value (including when Harness is defaulted or has trailing commas/spaces).
	o = RunOptions{Model: "claude-code=claude-opus-5-5", Image: "claude-code=img:2", HarnessKeyEnv: "claude-code=ANTHROPIC_ALT"}
	if err := resolveSingleHarnessFlags(&o); err != nil {
		t.Fatalf("matching harness=value: %v", err)
	}
	if o.Model != "claude-opus-5-5" || o.Image != "img:2" || o.HarnessKeyEnv != "ANTHROPIC_ALT" {
		t.Errorf("matching harness=value did not unwrap: %+v", o)
	}

	o = RunOptions{Harness: " claude-code , ", Model: "claude-code=claude-opus-5-5"}
	if err := resolveSingleHarnessFlags(&o); err != nil {
		t.Fatalf("trimmed harness=value: %v", err)
	}
	if o.Harness != "claude-code" || o.Model != "claude-opus-5-5" {
		t.Errorf("trimmed harness=value: %+v", o)
	}

	for _, tc := range []struct {
		name string
		opts RunOptions
		want string
	}{
		{
			name: "wrong harness in model",
			opts: RunOptions{Harness: "claude-code", Model: "codex=gpt-6.3-astra"},
			want: "-model names codex, which isn't among -harness",
		},
		{
			name: "multi-harness model list",
			opts: RunOptions{Harness: "claude-code", Model: "claude-code=claude-opus-5-5,codex=gpt-6.3-astra"},
			want: "-model names codex, which isn't among -harness",
		},
		{
			name: "empty model value",
			opts: RunOptions{Harness: "claude-code", Model: "claude-code="},
			want: "-model wants harness=value",
		},
		{
			name: "wrong harness in image",
			opts: RunOptions{Harness: "claude-code", Image: "codex=sax/codex:1"},
			want: "-image names codex, which isn't among -harness",
		},
		{
			name: "wrong harness in key env",
			opts: RunOptions{Harness: "claude-code", HarnessKeyEnv: "codex=OPENAI_API_KEY"},
			want: "-harness-key-env names a harness that isn't among -harness",
		},
		{
			name: "multiple harnesses on fix",
			opts: RunOptions{Harness: "claude-code,codex", Model: "claude-opus-5-5"},
			want: "one harness at a time (-harness)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := tc.opts
			err := resolveSingleHarnessFlags(&o)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %q, want substring %q", err.Error(), tc.want)
			}
			if got := ExitCode(err); got != 2 {
				t.Errorf("ExitCode(err) = %d, want 2", got)
			}
		})
	}
}

// TestFixAndSingleRunModelFlag exercises fix and non-repeating run end-to-end: a mismatched
// harness=model fails with exit code 2, and a matching harness=model unwraps cleanly for estimates.
func TestFixAndSingleRunModelFlag(t *testing.T) {
	s := &suite.Suite{
		Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "use/sample", LimitUSD: 1}}},
	}
	var out bytes.Buffer
	_, err := RunFix(context.Background(), &out, s, FixArgs{
		O:    RunOptions{Case: "use/sample", Harness: "claude-code", Model: "codex=gpt-6.3-astra"},
		Cost: CostFlags{EstimateOnly: true},
	}, func(context.Context, *suite.Suite, RunOptions) (verdict.Run, *rec.Record, error) {
		t.Fatal("run should not be called on invalid -model")
		return verdict.Run{}, nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "-model names codex") || ExitCode(err) != 2 {
		t.Fatalf("mismatched fix -model: err=%v, code=%d", err, ExitCode(err))
	}

	// Matching harness=model on RunFix unwraps cleanly into FixOutput.Model for estimates and history matching.
	dir := t.TempDir()
	out.Reset()
	fixOut, err := RunFix(context.Background(), &out, s, FixArgs{
		O:    RunOptions{Case: "use/sample", SuiteDir: dir, Harness: "claude-code", Model: "claude-code=claude-opus-5-5"},
		N:    1,
		Cand: CandidateArgs{Pages: StringList{"https://docs.example.com/=" + dir}},
		Cost: CostFlags{EstimateOnly: true},
	}, func(context.Context, *suite.Suite, RunOptions) (verdict.Run, *rec.Record, error) {
		t.Fatal("run should not be called on -estimate-only")
		return verdict.Run{}, nil, nil
	})
	if ExitCode(err) != 0 || fixOut.Model != "claude-opus-5-5" {
		t.Fatalf("matching fix -model: model=%q, err=%v, code=%d", fixOut.Model, err, ExitCode(err))
	}

	// Single-run CLI refuses a mismatched harness=model with exit 2.
	code, _, stderr := captured(t, func() int {
		return Main([]string{"run", "-case", "use/sample", "-harness", "claude-code", "-model", "codex=gpt-6.3-astra", "-estimate-only"}, s)
	})
	if code != 2 || !strings.Contains(stderr, "-model names codex") {
		t.Fatalf("mismatched single run -model: code=%d, stderr=%q", code, stderr)
	}

	// Single-run CLI unwraps a matching harness=model cleanly (no "has no price" for the literal harness=model string).
	code, stdout, stderr := captured(t, func() int {
		return Main([]string{"run", "-case", "use/sample", "-harness", "claude-code", "-model", "claude-code=claude-opus-5-5", "-estimate-only"}, s)
	})
	if code != 0 || strings.Contains(stdout+stderr, "claude-code=claude-opus-5-5") {
		t.Fatalf("matching single run -model: code=%d, stdout=%q, stderr=%q", code, stdout, stderr)
	}
}

// -serial-pairs runs each pair's two runs one at a time, in a random order: the plan says so.
// Without it, a case whose runs may overlap runs them at once.
func TestFixSerialPairsFlag(t *testing.T) {
	s := &suite.Suite{Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "use/sample", LimitUSD: 1}}}}
	never := func(context.Context, *suite.Suite, RunOptions) (verdict.Run, *rec.Record, error) {
		t.Fatal("run should not be called on -estimate-only")
		return verdict.Run{}, nil, nil
	}
	for _, serial := range []bool{false, true} {
		dir := t.TempDir()
		var out bytes.Buffer
		_, err := RunFix(context.Background(), &out, s, FixArgs{
			O: RunOptions{Case: "use/sample", SuiteDir: dir, Harness: "claude-code"}, N: 1, SerialPairs: serial,
			Cand: CandidateArgs{Pages: StringList{"https://docs.example.com/=" + dir}}, Cost: CostFlags{EstimateOnly: true},
		}, never)
		if ExitCode(err) != 0 {
			t.Fatal(err)
		}
		want := "each pair's baseline and candidate at once"
		if serial {
			want = "one at a time in a random order (-serial-pairs asked for it, so its runs never overlap)"
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("-serial-pairs %v: no %q in\n%s", serial, want, out.String())
		}
	}
}
