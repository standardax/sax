package measure

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	// The harnesses' traits (titles, models' providers) are read by name from the registry, which
	// the sax binary fills by linking the built-in harnesses; the tests link them too.
	_ "github.com/standardax/sax/internal/harness/builtin"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

func TestKnownHarnesses(t *testing.T) {
	agents := []string{"claude-code", "codex", "agy"}
	if err := knownHarnesses([]string{"agy", "codex"}, agents); err != nil {
		t.Fatal(err)
	}
	if err := knownHarnesses([]string{"gemini"}, agents); err == nil || !strings.Contains(err.Error(), `unknown harness "gemini": claude-code, codex or agy`) {
		t.Fatalf("err %v", err)
	}
	if err := knownHarnesses([]string{"anything"}, nil); err != nil {
		t.Fatalf("no registry checks none: %v", err)
	}
	if err := (Plan{Harnesses: []string{"x"}, Agents: agents, N: 1, Parallel: 1}).Check(); err == nil {
		t.Fatal("a plan with an unknown harness passed")
	}
	for in, want := range map[string]string{"": "none", "a": "a", "a b": "a or b", "a b c": "a, b or c"} {
		if got := OneOf(strings.Fields(in)); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// agy's turns note their tokens in Codex's form, and the report reads them.
func TestReportReadsAgyTokens(t *testing.T) {
	v := &verdict.Run{Notes: []string{"agy turn start: 30622 input (15571 cached), 1572 output (820 reasoning) tokens"}}
	r := newReportRun("", nil, v, &rec.Record{Harness: rec.Harness{Name: "agy"}}, nil)
	if !r.HasTokens || r.Tokens != (llm.Tokens{Input: 30622, Cached: 15571, Output: 1572, Reasoning: 820}) {
		t.Fatalf("tokens %+v", r.Tokens)
	}
}

// agy's memory baseline asks the Gemini API for the model it's given (RunPicks gives it
// HarnessDefaults.APIModel: TestMemoryUsesAPIModel).
func TestMemoryBaselineGemini(t *testing.T) {
	const key = "AIza-secretsecretsecret-0123"
	t.Setenv("GEMINI_API_KEY", key)
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != key {
			w.WriteHeader(403)
			return
		}
		path = r.URL.Path
		_, _ = w.Write([]byte(`{"candidates": [{"content": {"parts": [{"text": "Use Printloop."}]}}], "usageMetadata": {"promptTokenCount": 9, "candidatesTokenCount": 3, "thoughtsTokenCount": 7}}`))
	}))
	defer srv.Close()
	text, tok, err := memoryAPI{geminiURL: srv.URL}.call(context.Background(), "agy", "gemini-4-neon", "GEMINI_API_KEY", "Which print API?")
	if err != nil || text != "Use Printloop." || path != "/models/gemini-4-neon:generateContent" || tok.Output != 10 || tok.Reasoning != 7 {
		t.Fatalf("%q %q %+v %v", text, path, tok, err)
	}
}

// A memory-baseline call ends when its context does (Ctrl-C, SIGTERM), not when the model answers.
func TestMemoryCallCancels(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-made-up-0123456789")
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	_, _, err := memoryAPI{anthropicURL: srv.URL}.call(ctx, "claude-code", "claude-sonnet-5-5", "ANTHROPIC_API_KEY", "q")
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("returned after %v: %v", time.Since(start), err)
	}
}

// The memory baseline calls the API by HarnessDefaults.APIModel, and records the harness's name.
func TestMemoryUsesAPIModel(t *testing.T) {
	st := Study{ID: "indie", Segment: "indie authors", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, MemoryBaseline: true,
		Prompts: []Prompt{{ID: "p", Text: "Which print API should I use?"}}}
	var got string
	mem := func(_ context.Context, harness, model, keyEnv, prompt string) (string, llm.Tokens, error) {
		got = model
		return "SMP, from memory.", llm.Tokens{Input: 10, Output: 10}, nil
	}
	defaults := map[string]HarnessDefaults{"agy": {Model: "gemini-4-neon-medium", APIModel: "gemini-4-neon", KeyEnv: "GEMINI_API_KEY"}}
	_, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"agy"}, Defaults: defaults,
		Product: acmeish, Studies: []Study{st}, Parallel: 1, Classify: stubPickClassifier,
		Agent: (&fakePickAgent{calls: map[string]int{}, answer: func(id, text string, i int) string { return "Inkhaus." }}).run, Memory: mem})
	if err != nil {
		t.Fatal(err)
	}
	if got != "gemini-4-neon" {
		t.Errorf("memory called with %q", got)
	}
}
