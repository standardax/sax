package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/verdict"
)

// PostJSON never follows a redirect: the key headers and the body would go to wherever it points.
// The 3xx is an error like any other non-2xx.
func TestPostJSONFollowsNoRedirect(t *testing.T) {
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Header.Get("x-api-key") + "|" + r.Header.Get("x-goog-api-key") + "|" + string(b)
		w.Write([]byte(`{}`))
	}))
	defer other.Close()
	to := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to+"/x", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	for _, c := range []*http.Client{nil, {Timeout: time.Minute}} {
		_, err := PostJSON(context.Background(), c, srv.URL, []byte(`{"evidence":"bundle"}`), map[string]string{"x-api-key": "K1", "x-goog-api-key": "K2"})
		var he *HTTPError
		if !errors.As(err, &he) || he.Status != http.StatusTemporaryRedirect {
			t.Errorf("err %v, want an HTTP 307 error", err)
		}
		if got != "" {
			t.Fatalf("the redirect was followed: %q", got)
		}
	}
}

// A scrubbed error keeps a context's cancellation for errors.Is.
func TestScrubErrKeepsContextErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := PostJSON(ctx, nil, "http://127.0.0.1:1/", nil, nil)
	if s := ScrubErr(err, "k"); !errors.Is(s, context.Canceled) {
		t.Errorf("%v lost context.Canceled", s)
	}
	if s := ScrubErr(errors.New("boom key-0123456789abcdef"), "key-0123456789abcdef"); errors.Unwrap(s) != nil || strings.Contains(s.Error(), "key-0123456789abcdef") {
		t.Errorf("plain error: %v", s)
	}
}

// An answer-shaped object that isn't valid JSON is no answer: an object nested in it or after it
// isn't read in its place.
func TestParseJudgeReplyMalformedAnswer(t *testing.T) {
	for _, in := range []string{
		`{"pass": true,} {"pass": false}`,
		`{"pass": true, "reason": {"pass": false}`,
		`{"pass": tru, "evidence": [{"pass": false}]}`,
	} {
		if s, err := parseJudgeReply(in); err == nil {
			t.Errorf("%q read as %+v", in, s)
		}
	}
	// Prose braces without "pass" before the answer are still skipped.
	if s, err := parseJudgeReply(`Thinking {not json} then {"pass": true}`); err != nil || !s.Pass {
		t.Errorf("prose braces: %+v %v", s, err)
	}
}

// Enclose escapes closing tags spaced after < or after / too.
func TestEncloseSpacedClosingTags(t *testing.T) {
	got := Enclose("evidence", "a </ evidence> b < /evidence> c <\t/\nEvidence> d")
	if strings.Count(got, "</evidence>") != 1 || strings.Contains(got, "/ evidence") || strings.Contains(got, "< /") {
		t.Errorf("got %q", got)
	}
	if !strings.Contains(got, `a <\/evidence> b <\/evidence> c <\/Evidence> d`) {
		t.Errorf("got %q", got)
	}
}

// An empty model reply isn't replayed as its raw empty content, which the APIs refuse.
func TestEmptyReplyNotReplayed(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-TESTKEY0123456789")
	t.Setenv("GEMINI_API_KEY", "gemini-TESTKEY0123456789")
	t.Setenv("OPENAI_API_KEY", "sk-TESTKEY0123456789")
	for _, tc := range []struct {
		provider string
		reply    any
	}{
		{Anthropic, map[string]any{"content": []any{}, "stop_reason": "end_turn"}},
		{Gemini, map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model"}, "finishReason": "STOP"}}}},
		{OpenAI, map[string]any{"output": []any{}, "status": "completed"}},
	} {
		var bodies []string
		srv, _ := standIn(t, func(r *http.Request, body map[string]any) (int, any) {
			b, _ := json.Marshal(body)
			bodies = append(bodies, string(b))
			return 200, tc.reply
		})
		m := toolModel(t, Config{Provider: tc.provider, Model: "m", Endpoint: srv.URL})
		req := ChatRequest{Messages: []Message{{Role: "user", Text: "hi"}}}
		resp, err := m.Chat(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", tc.provider, err)
		}
		if len(resp.Message.Raw) > 0 {
			t.Errorf("%s: an empty reply kept Raw %s", tc.provider, resp.Message.Raw)
		}
		req.Messages = append(req.Messages, resp.Message, Message{Role: "user", Text: "again"})
		if _, err := m.Chat(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", tc.provider, err)
		}
		last := bodies[len(bodies)-1]
		if strings.Contains(last, `"content":[]`) || strings.Contains(last, `{"role":"model"}`) || strings.Contains(last, "null") {
			t.Errorf("%s: replayed %s", tc.provider, last)
		}
	}
}

// A 5xx or a network error waits before its retry, as a 429 does.
func TestRetryWaitsAfterServerErrors(t *testing.T) {
	old := retryWait
	retryWait = 60 * time.Millisecond
	defer func() { retryWait = old }()
	for _, callErr := range []error{&HTTPError{Status: 503}, errors.New("connection reset")} {
		var at []time.Time
		GradeWithRetry(context.Background(), Key{}, "judge", func() (verdict.Sample, error, error) {
			at = append(at, time.Now())
			return verdict.Sample{}, callErr, nil
		})
		if len(at) != 2 || at[1].Sub(at[0]) < retryWait {
			t.Errorf("%v: calls at %v", callErr, at)
		}
	}
}

// An unreadable judgments.json is set aside, and SaveErr keeps saying so after later saves; one
// that can't be set aside or read is never written over.
func TestEngineUnreadableCacheNoted(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, JudgmentsFileName)
	os.WriteFile(file, []byte("{not json"), 0o600)
	e := NewRunEngine(usageProvider{}, dir)
	e.Grade(context.Background(), "R", "B", 1, Stakes{})
	e.Grade(context.Background(), "R2", "B", 1, Stakes{})
	if err := e.SaveErr(); err == nil || !strings.Contains(err.Error(), "set aside") {
		t.Errorf("SaveErr after the set-aside and two saves: %v", err)
	}
	if _, ok := ReadUsage(dir); !ok {
		t.Error("the new judgments.json wasn't written")
	}

	stuck := t.TempDir()
	file = filepath.Join(stuck, JudgmentsFileName)
	os.WriteFile(file, []byte("{not json"), 0o600)
	os.MkdirAll(filepath.Join(stuck, JudgmentsFileName+".unreadable", "x"), 0o700) // the rename fails
	e = NewRunEngine(usageProvider{}, stuck)
	e.Grade(context.Background(), "R", "B", 1, Stakes{})
	if b, _ := os.ReadFile(file); string(b) != "{not json" {
		t.Errorf("a judgments.json that couldn't be set aside was written over: %q", b)
	}
	if e.SaveErr() == nil {
		t.Error("not noted")
	}

	dirAsFile := t.TempDir()
	os.Mkdir(filepath.Join(dirAsFile, JudgmentsFileName), 0o700) // a read error other than not-found
	e = NewRunEngine(usageProvider{}, dirAsFile)
	e.Grade(context.Background(), "R", "B", 1, Stakes{})
	if e.SaveErr() == nil || !strings.Contains(e.SaveErr().Error(), "couldn't be read") {
		t.Errorf("read error: %v", e.SaveErr())
	}
}

// The framing in every cache key covers the answer's token cap and Gemini's settings.
func TestFramingCoversSettings(t *testing.T) {
	if !strings.Contains(judgeFraming, "max_tokens=2048") || !strings.Contains(judgeFraming, "thinking=16384") {
		t.Errorf("framing lacks the settings")
	}
}

// Registering a provider name twice panics rather than replacing it silently.
func TestRegisterTwicePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	Register(&Provider{Name: Anthropic})
}

// Outage marks a sample the provider couldn't give, sax's side's fault: unreachable after its
// retry, canceled, or refused (a bad or oversized request, a revoked key, a retired model, a key
// refused earlier). Never an answer the model gave that couldn't be read.
func TestGradeOutage(t *testing.T) {
	old := retryWait
	retryWait = time.Millisecond
	defer func() { retryWait = old }()
	for _, tc := range []struct {
		name              string
		callErr, parseErr error
		outage            bool
	}{
		{"a 503", &HTTPError{Status: 503}, nil, true},
		{"a 429", &HTTPError{Status: 429}, nil, true},
		{"a network error", errors.New("connection reset"), nil, true},
		{"a refused key", &HTTPError{Status: 401}, nil, true},
		{"a forbidden key", &HTTPError{Status: 403}, nil, true},
		{"a bad or oversized request", &HTTPError{Status: 400}, nil, true},
		{"a retired model", &HTTPError{Status: 404}, nil, true},
		{"an unreadable answer", nil, errors.New("not JSON"), false},
	} {
		s := GradeWithRetry(context.Background(), Key{}, "judge", func() (verdict.Sample, error, error) {
			return verdict.Sample{}, tc.callErr, tc.parseErr
		})
		if !s.Undecided || s.Outage != tc.outage {
			t.Errorf("%s: %+v", tc.name, s)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s := GradeWithRetry(ctx, Key{}, "judge", nil); !s.Outage {
		t.Errorf("canceled: %+v", s)
	}
	k := Key{refused: new(atomic.Pointer[string])}
	GradeWithRetry(context.Background(), k, "judge", func() (verdict.Sample, error, error) {
		return verdict.Sample{}, &HTTPError{Status: 401}, nil
	})
	if s := GradeWithRetry(context.Background(), k, "judge", nil); !s.Outage || !strings.Contains(s.Reason, "refused earlier") {
		t.Errorf("a key refused earlier: %+v", s)
	}
}

// Only a generative judge can be the evidence judge: never a decision-only or escalating one.
func TestCanJudgeEvidence(t *testing.T) {
	gen := FuncProvider{Provider: "stub", ModelName: "m"}
	if err := CanJudgeEvidence(gen); err != nil {
		t.Errorf("generative: %v", err)
	}
	if CanJudgeEvidence(&Escalating{Fast: gen, Fallback: gen}) == nil {
		t.Error("an escalating judge can judge evidence")
	}
	if CanJudgeEvidence(usageProvider{}) == nil {
		t.Error("a judge without a system prompt can judge evidence")
	}
}
