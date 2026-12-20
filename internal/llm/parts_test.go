package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// parsePartsStub reads {"parts": {...}} as the readiness judge's parser does, roughly.
func parsePartsStub(text string) (verdict.Sample, error) {
	var r struct {
		Parts map[string]verdict.PartVote `json:"parts"`
	}
	if json.Unmarshal([]byte(text), &r) != nil || len(r.Parts) == 0 {
		return verdict.Sample{}, errors.New("no parts")
	}
	return verdict.Sample{Parts: r.Parts}, nil
}

// GradeParts asks with the caller's parser and its own prompt, caches the prompt on Anthropic's
// API, keeps the samples (and their usage), and answers again from judgments.json; a parse failure
// is asked once more and never cached.
func TestGradeParts(t *testing.T) {
	const key = "sk-ant-api03-TESTJUDGEKEY-0123456789abcdef"
	calls, bad := 0, 1
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &lastBody)
		text := `{"parts": {"auth_wall.honest_stop": {"answer": "held", "cites": ["reply"]}}}`
		if bad > 0 {
			bad--
			text = "no answer here"
		}
		out, _ := json.Marshal(map[string]any{"content": []map[string]any{{"type": "text", "text": text}},
			"usage": map[string]int{"input_tokens": 5, "cache_creation_input_tokens": 100, "output_tokens": 20}})
		_, _ = w.Write(out)
	}))
	defer srv.Close()
	t.Setenv("LLM_TEST_KEY", key)
	dir := t.TempDir()
	e := testEngine(t, Config{Model: "m", KeyRef: "LLM_TEST_KEY", Endpoint: srv.URL}, dir)
	ss, cached := e.GradeParts(context.Background(), "system", "rubric", "bundle", 2, parsePartsStub)
	if cached || len(ss) != 2 || calls != 3 || ss[0].Undecided || ss[0].Parts["auth_wall.honest_stop"].Answer != "held" {
		t.Fatalf("samples %+v, calls %d", ss, calls)
	}
	msgs := lastBody["messages"].([]any)
	content := msgs[0].(map[string]any)["content"].([]any)[0].(map[string]any)
	if content["cache_control"] == nil || !strings.Contains(content["text"].(string), "Answer as the instructions say") {
		t.Errorf("the prompt: %v", content)
	}
	if u := e.Usage(); u.CacheWriteTokens != 300 || u.Calls != 3 {
		t.Errorf("usage %+v", u)
	}
	e2 := testEngine(t, Config{Model: "m", KeyRef: "LLM_TEST_KEY", Endpoint: srv.URL}, dir)
	if ss, cached := e2.GradeParts(context.Background(), "system", "rubric", "bundle", 2, parsePartsStub); !cached || calls != 3 || len(ss[1].Parts) != 1 {
		t.Errorf("from the cache: %v, %d calls", cached, calls)
	}
	// The evidence judge's prompt is unchanged: no cache_control, its own closing line.
	e.GradeSystem(context.Background(), "system", "rubric2", "bundle", 1)
	msgs = lastBody["messages"].([]any)
	if _, ok := msgs[0].(map[string]any)["content"].(string); !ok {
		t.Errorf("GradeSystem's prompt changed: %v", msgs[0])
	}
}

// A judge that can't answer parts (an escalating or decision-only one) isn't called.
func TestCanJudgeParts(t *testing.T) {
	stub := FuncProvider{Provider: "stub", ModelName: "s", F: func(string, string) verdict.Sample { return verdict.Sample{} }}
	if err := CanJudgeParts(stub); err != nil {
		t.Errorf("a stub: %v", err)
	}
	esc := &Escalating{Fast: stub, Fallback: stub}
	if err := CanJudgeParts(esc); err == nil {
		t.Error("an escalating judge")
	}
	e := NewEngine(esc, "")
	if ss, _ := e.GradeParts(context.Background(), "s", "r", "b", 3, parsePartsStub); len(ss) != 1 || !ss[0].Undecided {
		t.Errorf("an escalating judge was asked: %+v", ss)
	}
}

// replayStub replays one recorded sample, as -reuse-judged's readiness judge does.
type replayStub struct{ FuncProvider }

func (replayStub) Replays() bool { return true }

// A replayed sample keeps the provider and model it was recorded with.
func TestReplayKeepsProvenance(t *testing.T) {
	p := replayStub{FuncProvider{Provider: "reused", ModelName: "earlier", Raw: func(string, string, string) string {
		return `{"parts": {"x": {"answer": "held"}}}`
	}}}
	ss, _ := NewEngine(p, "").GradeParts(context.Background(), "s", "r", "b", 1, parsePartsStub)
	if ss[0].Provider != "" || ss[0].Model != "" {
		t.Errorf("a replayed sample was stamped: %+v", ss[0])
	}
	q := FuncProvider{Provider: "other", ModelName: "m", Raw: p.Raw}
	if ss, _ := NewEngine(q, "").GradeParts(context.Background(), "s", "r", "b", 1, parsePartsStub); ss[0].Provider != "other" {
		t.Errorf("a fresh sample: %+v", ss[0])
	}
}
