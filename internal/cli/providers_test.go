package cli

import (
	"context"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/suite"
)

// -judge-escalate is provider[:model][,threshold=<0..1>][,on-fail]; anything else is a flag error.
func TestParseEscalate(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want escalateSpec
	}{
		{"openai-decisions", escalateSpec{provider: "openai-decisions"}},
		{"jev:jev-2", escalateSpec{provider: "jev", model: "jev-2"}},
		{"ollama:llama3:8b,threshold=0.95,on-fail", escalateSpec{provider: "ollama", model: "llama3:8b", threshold: 0.95, onFail: true}},
		{"jev,on-fail,threshold=1", escalateSpec{provider: "jev", threshold: 1, onFail: true}},
	} {
		got, err := parseEscalate(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("parseEscalate(%q) = %+v, %v; want %+v", tc.in, got, err, tc.want)
		}
	}
	for in, why := range map[string]string{
		"":                          "provider",
		":model":                    "provider",
		"jev:":                      "empty model",
		"jev,threshold=0":           "above 0",
		"jev,threshold=1.5":         "above 0",
		"jev,threshold=NaN":         "above 0",
		"jev,threshold=x":           "above 0",
		"jev,on-fail,on-fail":       "twice",
		"jev,key=ANTHROPIC_API_KEY": "unknown option",
		"jev,on-fail=true":          "unknown option",
		"jev,":                      "unknown option",
		"jev,on-fail,":              "unknown option",
	} {
		if _, err := parseEscalate(in); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("parseEscalate(%q): %v, want %q", in, err, why)
		}
	}
	// Through the flag set: one flag carries it all; the key stays its own flag.
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	j := judgeFlags(fs)
	if err := fs.Parse([]string{"-judge-escalate", "openai-decisions,threshold=0.8,on-fail", "-judge-escalate-key-env", "OPENAI_KEY"}); err != nil {
		t.Fatal(err)
	}
	if c := j.choice(); c.Fast != "openai-decisions" || c.Threshold != 0.8 || !c.OnFail || c.FastKeyRef != "OPENAI_KEY" {
		t.Errorf("choice %+v", c)
	}
	for _, gone := range []string{"-judge-threshold", "-judge-escalate-on-fail"} {
		fs := flag.NewFlagSet("y", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		judgeFlags(fs)
		if err := fs.Parse([]string{gone}); err == nil || !strings.Contains(err.Error(), "not defined") {
			t.Errorf("%s still parses: %v", gone, err)
		}
	}
}

// A suite that judges with OpenAI and a sax.lock pinned with only an Anthropic judge.model:
// the run's judge is OpenAI's default model, never the lock's Anthropic one.
func TestLockJudgeModelKeepsItsProvider(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"judge":{"model":"claude-opus-5-5"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &suite.Suite{}
	s.Options.Judge = suite.Judge{Provider: "openai"}
	o := RunOptions{SuiteDir: dir, Harness: "claude-code"}.WithHarnessDefaults()
	got := o.Judge(s).Resolved(s)
	if got.Provider != "openai" || got.Model != llm.DefaultModel("openai") {
		t.Fatalf("judge %s %s", got.Provider, got.Model)
	}
	// With the lock naming the provider, its model counts.
	os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"judge":{"provider":"openai","model":"gpt-x"}}`), 0o600)
	if got := (RunOptions{SuiteDir: dir}).WithHarnessDefaults().Judge(s).Resolved(s); got.Model != "gpt-x" {
		t.Fatalf("judge model %s", got.Model)
	}
}

// -judge-escalate none turns off sax.lock's escalation; a hand-written threshold out of range is
// refused when the judge is made.
func TestEscalateNoneAndBadThreshold(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"judge":{"model":"m","escalate":{"provider":"openai-decisions","threshold":0.8}}}`), 0o600)
	e, err := parseEscalate("none")
	if err != nil || !e.none {
		t.Fatalf("%+v %v", e, err)
	}
	if c := ResolveJudge(nil, dir, JudgeChoice{NoEscalate: true}); c.Fast != "" {
		t.Errorf("none kept the lock's escalation: %+v", c)
	}
	if c := ResolveJudge(nil, dir, JudgeChoice{}); c.Fast != "openai-decisions" || c.Threshold != 0.8 {
		t.Errorf("the lock's escalation: %+v", c)
	}
	os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"judge":{"model":"m","escalate":{"provider":"openai-decisions","threshold":-1}}}`), 0o600)
	if _, err := ResolveJudge(nil, dir, JudgeChoice{}).judgeProvider(); err == nil || !strings.Contains(err.Error(), "threshold") {
		t.Errorf("threshold -1: %v", err)
	}
}

// A run waiting for an Exclusive name says so on stderr, naming who holds it as well as it can.
func TestLocalWaitingSaysWho(t *testing.T) {
	l, err := openLocks("")
	if err != nil {
		t.Fatal(err)
	}
	if loc, ok := l.(lock.Local); !ok || loc.Waiting == nil {
		t.Fatalf("this machine's locks don't tell a wait: %#v", l)
	}
	for pid, want := range map[int]string{
		os.Getpid(): `sax: waiting for Exclusive "crm", held by another run in this process`,
		4242:        `sax: waiting for Exclusive "crm", held by another sax process (pid 4242)`,
		0:           `sax: waiting for Exclusive "crm", held by another sax process`,
	} {
		if got := localWaiting("crm", pid); got != want {
			t.Errorf("pid %d: %s", pid, got)
		}
	}
}

// The classifier is the flags', else sax.lock's classifier's (its model only for its own
// provider), else the default: sax.lock's judge and the suite's never stand in for it.
func TestResolveClassifier(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"judge":{"provider":"openai","model":"gpt-x"}}`), 0o600)
	if c := ResolveClassifier(dir, ClassifierChoice{}); c != (ClassifierChoice{Provider: llm.Anthropic, Model: llm.DefaultClassifierModel}) {
		t.Errorf("a judge pinned, no classifier: %+v", c)
	}
	os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"judge":{"model":"j"},"classifier":{"model":"c"}}`), 0o600)
	if c := ResolveClassifier(dir, ClassifierChoice{}); c.Provider != llm.Anthropic || c.Model != "c" {
		t.Errorf("the lock's classifier: %+v", c)
	}
	if c := ResolveClassifier(dir, ClassifierChoice{Model: "f"}); c.Model != "f" {
		t.Errorf("the flag's model: %+v", c)
	}
	// Another provider than the lock's: the lock's model doesn't go with it.
	if c := ResolveClassifier(dir, ClassifierChoice{Provider: llm.OpenAI}); c.Provider != llm.OpenAI || c.Model != llm.DefaultClassifier(llm.OpenAI) {
		t.Errorf("another provider: %+v", c)
	}
	os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"classifier":{"provider":"openai","model":"gpt-y"}}`), 0o600)
	if c := ResolveClassifier(dir, ClassifierChoice{}); c.Provider != llm.OpenAI || c.Model != "gpt-y" {
		t.Errorf("the lock's provider and model: %+v", c)
	}
}

// The classifier's flags are -classifier-*: the unreleased -judge-* names for them are unknown
// flags; a key pasted as the model is refused.
func TestClassifierFlags(t *testing.T) {
	parse := func(args ...string) (ClassifierFlags, error) {
		fs := flag.NewFlagSet("pick", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var cf ClassifierFlags
		cf.Register(fs, "key")
		if err := fs.Parse(args); err != nil {
			return cf, err
		}
		return cf, cf.Check()
	}
	for _, old := range []string{"-judge-provider", "-judge-model", "-judge-key-env"} {
		if _, err := parse(old, "x"); err == nil || !strings.Contains(err.Error(), "not defined") {
			t.Errorf("%s: %v", old, err)
		}
	}
	if cf, err := parse("-classifier-provider", "openai", "-classifier-model", "m", "-classifier-key-env", "K"); err != nil || cf.Provider != "openai" || cf.Model != "m" || cf.KeyEnv != "K" {
		t.Errorf("the flags: %+v %v", cf, err)
	}
	// A key pasted as the model is refused, never echoed.
	key := "sk-ant-api03-" + strings.Repeat("Ab3", 12)
	if _, err := parse("-classifier-model", key); err == nil || strings.Contains(err.Error(), key) {
		t.Errorf("a key as the model: %v", err)
	}
}

// A simulated user's message cut off at its limit is still sent; a call that gave no text is an
// error saying why, so the run's notes do, never an empty message.
func TestPersonaCutOffAndNoText(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	reply := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) }))
	defer srv.Close()
	c := JudgeChoice{Provider: llm.Anthropic, Endpoint: srv.URL}
	judge, err := c.Engine("")
	if err != nil {
		t.Fatal(err)
	}
	say := c.Persona(judge)
	reply = `{"content": [{"type": "text", "text": "Can it handle"}], "stop_reason": "max_tokens"}`
	if out, err := say(context.Background(), "S", "U", 300); err != nil || out != "Can it handle" {
		t.Errorf("a cut message: %q, %v", out, err)
	}
	reply = `{"content": [{"type": "thinking", "thinking": ""}], "stop_reason": "max_tokens"}`
	if out, err := say(context.Background(), "S", "U", 300); err == nil || out != "" || !strings.Contains(err.Error(), "max_tokens") {
		t.Errorf("no text: %q, %v", out, err)
	}
}
