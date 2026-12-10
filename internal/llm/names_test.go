package llm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Usage and Tokens are written and read in record.json's names only.
func TestTokenNames(t *testing.T) {
	b, _ := json.Marshal(Usage{Calls: 1, InputTokens: 10, CachedTokens: 4, OutputTokens: 3})
	if string(b) != `{"calls":1,"input":10,"cached":4,"output":3}` {
		t.Errorf("Usage is written as %s", b)
	}
	b, _ = json.Marshal(Tokens{Input: 10, Cached: 4, Output: 3, Reasoning: 1})
	if string(b) != `{"input":10,"cached":4,"output":3,"reasoning":1}` {
		t.Errorf("Tokens is written as %s", b)
	}
	var tk Tokens
	if err := json.Unmarshal([]byte(`{"input":10,"cached":4,"output":3,"reasoning":1}`), &tk); err != nil ||
		tk != (Tokens{Input: 10, Cached: 4, Output: 3, Reasoning: 1}) {
		t.Errorf("Tokens read as %+v (%v)", tk, err)
	}
}

// A judgments.json whose usage has the names a build from before sax's first release wrote (input_tokens,
// cached_tokens, output_tokens, at the top or in by_model) is unreadable: ParseUsage and ReadUsage
// don't count it, and the judge sets it aside with a note, so its spend never reads as zero.
func TestPreVersion2JudgmentsUnreadable(t *testing.T) {
	for _, usage := range []string{
		`{"calls":2,"input_tokens":20,"cached_tokens":5,"output_tokens":7}`,
		`{"calls":2,"input":20,"output":7,"by_model":{"anthropic/m":{"calls":2,"output_tokens":7}}}`,
	} {
		body := `{"entries":{},"usage":` + usage + `}`
		if u, ok := ParseUsage([]byte(body)); ok {
			t.Errorf("%s: read as %+v", usage, u)
		}
		dir := t.TempDir()
		f := filepath.Join(dir, JudgmentsFileName)
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if u, ok := ReadUsage(dir); ok {
			t.Errorf("%s: ReadUsage read %+v", usage, u)
		}
		e := NewRunEngine(FuncProvider{Provider: "stub", ModelName: "stub"}, dir)
		if err := e.SaveErr(); err == nil || !strings.Contains(err.Error(), "unreadable") || !strings.Contains(err.Error(), "before sax's first release") {
			t.Errorf("%s: not set aside with a note: %v", usage, err)
		}
		if b, err := os.ReadFile(f + ".unreadable"); err != nil || string(b) != body {
			t.Errorf("%s: not set aside whole: %q %v", usage, b, err)
		}
	}
	// This version's names read.
	if u, ok := ParseUsage([]byte(`{"entries":{},"usage":{"calls":2,"input":20,"cached":5,"output":7,"by_model":{"anthropic/m":{"calls":2,"input":20,"output":7}}}}`)); !ok ||
		u.InputTokens != 20 || u.CachedTokens != 5 || u.OutputTokens != 7 || u.ByModel["anthropic/m"].OutputTokens != 7 {
		t.Errorf("this version's usage reads as %+v %v", u, ok)
	}
}
