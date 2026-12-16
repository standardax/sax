package llm

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Gemini Decisions: the request's shape (the key only in x-goog-api-key, the default model, one
// noul question with the decisions framing), the answer read as a decided sample, usage reported,
// and no text or tool model.
func TestGeminiDecisions(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "AIza-TESTKEY-0123456789")
	var reply any = nil
	srv, calls := standIn(t, func(r *http.Request, body map[string]any) (int, any) {
		qs, _ := body["questions"].(map[string]any)
		q, _ := qs["meets_rubric"].(map[string]any)
		if r.Header.Get("x-goog-api-key") != "AIza-TESTKEY-0123456789" || r.Header.Get("authorization") != "" || r.URL.RawQuery != "" ||
			body["model"] != "gemini-decision-2" || body["input"] != "the bundle" || len(qs) != 1 || q["type"] != "noul" ||
			q["instructions"] != decisionInstructions("the rubric") {
			return 400, map[string]any{"error": map[string]any{"code": 400, "message": "bad request", "status": "INVALID_ARGUMENT"}}
		}
		return 200, reply
	})
	answer := func(p any) any {
		return map[string]any{"answers": map[string]any{"meets_rubric": map[string]any{"type": "noul", "noul": p, "confidence": 0.9}},
			"usage": map[string]any{"total_input_tokens": 1500, "total_cached_tokens": 200, "total_output_tokens": 0, "total_tokens": 1500}}
	}
	p := judgeWith(t, Config{Provider: GeminiDecisions, Endpoint: srv.URL})
	if p.Model() != "gemini-decision-2" || !DecisionOnly(GeminiDecisions) || DefaultKeyEnv(GeminiDecisions) != "GEMINI_API_KEY" {
		t.Fatalf("model %q", p.Model())
	}
	var u Usage
	ctx := WithUsage(context.Background(), func(pr, m string, tk Tokens) {
		if pr != GeminiDecisions || m != "gemini-decision-2" {
			t.Errorf("usage for %s/%s", pr, m)
		}
		u.Calls++
		u.InputTokens += tk.Input
		u.CachedTokens += tk.Cached
		u.OutputTokens += tk.Output
	})
	reply = answer(0.91)
	s := p.Grade(ctx, "the rubric", "the bundle")
	if s.Undecided || !s.Pass || s.Confidence == nil || *s.Confidence != 0.91 || s.Reason != "" || s.Provider != GeminiDecisions || s.Model != "gemini-decision-2" {
		t.Fatalf("p=0.91: %+v", s)
	}
	if u.Calls != 1 || u.InputTokens != 1500 || u.CachedTokens != 200 || u.OutputTokens != 0 {
		t.Fatalf("usage %+v", u)
	}
	for _, c := range []struct {
		p    float64
		pass bool
		conf float64
	}{{0.004, false, 0.996}, {0.5, true, 0.5}, {1, true, 1}, {0, false, 1}} {
		reply = answer(c.p)
		if s := p.Grade(context.Background(), "the rubric", "the bundle"); s.Undecided || s.Pass != c.pass || *s.Confidence != c.conf {
			t.Errorf("p=%g: %+v", c.p, s)
		}
	}
	// A lone answer under another key is read; a second model is sent as given.
	reply = map[string]any{"answers": map[string]any{"q": map[string]any{"type": "noul", "noul": 0.2}}}
	if s := p.Grade(context.Background(), "the rubric", "the bundle"); s.Undecided || s.Pass {
		t.Errorf("lone answer: %+v", s)
	}
	// Answers that can't be read are undecided after one retry: out of range, missing, another type,
	// no noul (never read as 0, a confident fail), not JSON.
	for _, bad := range []any{
		answer(1.2), answer(-0.1),
		map[string]any{"answers": map[string]any{}},
		map[string]any{"answers": map[string]any{"meets_rubric": map[string]any{"type": "choice", "choice": "yes"}}},
		map[string]any{"answers": map[string]any{"meets_rubric": map[string]any{"type": "noul", "confidence": 0.9}}},
		map[string]any{"answers": map[string]any{"a": map[string]any{"type": "noul", "noul": 0.9}, "b": map[string]any{"type": "noul", "noul": 0.9}}},
		"not an object",
	} {
		reply = bad
		before := calls.Load()
		if s := p.Grade(context.Background(), "the rubric", "the bundle"); !s.Undecided || !strings.Contains(s.Reason, "couldn't be read") {
			t.Errorf("%v: %+v", bad, s)
		}
		if n := calls.Load() - before; n != 2 {
			t.Errorf("%v: %d calls, want 2 (one retry)", bad, n)
		}
	}
	// An endpoint that would carry the key in clear is refused, with no call.
	before := calls.Load()
	clear := judgeWith(t, Config{Provider: GeminiDecisions, Endpoint: "http://decisions.example/v1beta/decisions"})
	if err := clear.CheckAuth(); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("CheckAuth: %v", err)
	}
	if s := clear.Grade(context.Background(), "the rubric", "the bundle"); !s.Undecided || !strings.Contains(s.Reason, "https") || calls.Load() != before {
		t.Errorf("clear endpoint: %+v", s)
	}
	if _, err := NewText(Config{Provider: GeminiDecisions}); err == nil || !strings.Contains(err.Error(), "only decides") {
		t.Fatalf("text model: %v", err)
	}
	if _, err := NewToolModel(Config{Provider: GeminiDecisions}); err == nil {
		t.Fatal("a decision-only provider has no tool model")
	}
}

// A blocked input is the judge refusing, said with its reason and message (the key scrubbed), in
// one call: the 200 with prompt_feedback (its input still counted) and the 400 with a safety code.
func TestGeminiDecisionsBlocked(t *testing.T) {
	const key = "gdk-plain-TESTKEY-77" // not key-shaped: only the exact-key scrub catches it
	t.Setenv("SAX_TEST_GEMINI_KEY", key)
	var status int
	var reply any
	srv, calls := standIn(t, func(*http.Request, map[string]any) (int, any) { return status, reply })
	p := judgeWith(t, Config{Provider: GeminiDecisions, KeyRef: "SAX_TEST_GEMINI_KEY", Endpoint: srv.URL})
	var in int
	ctx := WithUsage(context.Background(), func(_, _ string, tk Tokens) { in += tk.Input })
	for _, c := range []struct {
		status int
		reply  any
		want   string
		input  int
	}{
		{200, map[string]any{"answers": map[string]any{}, "usage": map[string]any{"total_input_tokens": 80},
			"prompt_feedback": map[string]any{"block_reason": "safety", "block_reason_message": "harmful content near " + key}},
			"the judge refused: the input was blocked (safety: harmful content near [redacted]", 80},
		{400, map[string]any{"error": map[string]any{"code": "prohibited_content", "message": "Request blocked " + key}},
			"the judge refused: the input was blocked (prohibited_content: Request blocked [redacted]", 0},
		{400, map[string]any{"error": map[string]any{"code": "blocklist"}}, "the judge refused: the input was blocked (blocklist)", 0},
		{403, map[string]any{"error": map[string]any{"code": "image_safety"}}, "the judge refused: the input was blocked (image_safety)", 0},
	} {
		status, reply, in = c.status, c.reply, 0
		before := calls.Load()
		s := p.Grade(ctx, "R", "B")
		if !s.Undecided || !strings.HasPrefix(s.Reason, c.want) || strings.Contains(s.Reason, key) || s.Provider != GeminiDecisions || s.Model != "gemini-decision-2" {
			t.Errorf("%v: %+v", c.reply, s)
		}
		if n := calls.Load() - before; n != 1 || in != c.input {
			t.Errorf("%v: %d calls, input %d", c.reply, n, in)
		}
	}
	// Any other 400 is a call that failed, not a refusal, and isn't retried.
	status, reply = 400, map[string]any{"error": map[string]any{"code": 400, "message": "Input can't be empty", "status": "INVALID_ARGUMENT"}}
	before := calls.Load()
	if s := p.Grade(ctx, "R", "B"); !s.Undecided || !strings.Contains(s.Reason, "couldn't be reached: HTTP 400 Input can't be empty") || calls.Load()-before != 1 {
		t.Errorf("400: %+v", s)
	}
}

// A 429 is retried once after its Retry-After, a 500 once after the wait; Google's invalid key (a
// 400 whose ErrorInfo says API_KEY_INVALID) refuses the key for the process, like a 401: the next
// Grade makes no call, and the key is never in a reason.
func TestGeminiDecisionsRetriesAndKey(t *testing.T) {
	old := retryWait
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = old })
	t.Setenv("GEMINI_API_KEY", "AIza-TESTKEY-0123456789")
	var seq []int
	srv, calls := standIn(t, func(r *http.Request, _ map[string]any) (int, any) {
		code := 200
		if len(seq) > 0 {
			code, seq = seq[0], seq[1:]
		}
		switch code {
		case 200:
			return 200, map[string]any{"answers": map[string]any{"meets_rubric": map[string]any{"type": "noul", "noul": 0.7}}}
		case 400:
			return 400, map[string]any{"error": map[string]any{"code": 400, "message": "API key not valid. Please pass a valid API key.", "status": "INVALID_ARGUMENT",
				"details": []any{
					map[string]any{"@type": "type.googleapis.com/google.rpc.LocalizedMessage", "reason": "SHADOW"},
					map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "API_KEY_INVALID", "domain": "googleapis.com"},
				}}}
		default:
			return code, map[string]any{"error": map[string]any{"code": code, "message": "try again", "status": "UNAVAILABLE"}}
		}
	})
	p := judgeWith(t, Config{Provider: GeminiDecisions, Endpoint: srv.URL})
	for _, first := range []int{429, 500, 503} {
		seq = []int{first}
		before := calls.Load()
		if s := p.Grade(context.Background(), "R", "B"); s.Undecided || !s.Pass || calls.Load()-before != 2 {
			t.Errorf("%d then 200: %+v, %d calls", first, s, calls.Load()-before)
		}
	}
	seq = []int{400}
	before := calls.Load()
	s := p.Grade(context.Background(), "R", "B")
	if !s.Undecided || !strings.Contains(s.Reason, "API key not valid") || strings.Contains(s.Reason, "TESTKEY") || calls.Load()-before != 1 {
		t.Fatalf("invalid key: %+v", s)
	}
	before = calls.Load()
	if s := p.Grade(context.Background(), "R2", "B2"); !s.Undecided || !strings.Contains(s.Reason, "refused earlier") || calls.Load() != before {
		t.Fatalf("after the key was refused: %+v, %d calls", s, calls.Load()-before)
	}
}

// PostJSON reads Google's reason from either error shape, ErrorInfo first; ScrubErr keeps it, and
// KeyRefused takes a 401 or Google's invalid or expired key, nothing else.
func TestHTTPErrorReason(t *testing.T) {
	var reply any
	status := 400
	srv, _ := standIn(t, func(*http.Request, map[string]any) (int, any) { return status, reply })
	for _, c := range []struct {
		reply        any
		reason, text string
	}{
		{map[string]any{"error": map[string]any{"code": 400, "message": "m", "details": []any{map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "API_KEY_EXPIRED"}}}}, "API_KEY_EXPIRED", "HTTP 400 m"},
		{map[string]any{"error": map[string]any{"code": "safety", "message": "blocked"}}, "safety", "HTTP 400 blocked"},
		{map[string]any{"error": map[string]any{"code": "content_blocked"}}, "content_blocked", "HTTP 400 content_blocked"},
		{map[string]any{"error": map[string]any{"code": 400, "message": "m", "details": []any{map[string]any{"@type": "other", "reason": "API_KEY_INVALID"}}}}, "", "HTTP 400 m"},
		{map[string]any{"error": map[string]any{"type": "invalid_request_error", "message": "m"}}, "", "HTTP 400 invalid_request_error: m"},
	} {
		reply = c.reply
		_, err := PostJSON(context.Background(), nil, srv.URL, []byte(`{}`), nil)
		var he *HTTPError
		if !errors.As(ScrubErr(err, "k-unused-0123456789"), &he) || he.Reason != c.reason || he.Error() != c.text {
			t.Errorf("%v: %v (reason %q)", c.reply, err, he.Reason)
		}
	}
	for _, c := range []struct {
		he   HTTPError
		want bool
	}{
		{HTTPError{Status: 401}, true},
		{HTTPError{Status: 400, Reason: "API_KEY_INVALID"}, true},
		{HTTPError{Status: 403, Reason: "API_KEY_EXPIRED"}, true},
		{HTTPError{Status: 403, Reason: "SERVICE_DISABLED"}, false},
		{HTTPError{Status: 403}, false},
		{HTTPError{Status: 500, Reason: "API_KEY_INVALID"}, false},
		{HTTPError{Status: 400, Reason: "safety"}, false},
	} {
		if KeyRefused(&c.he) != c.want {
			t.Errorf("%+v: KeyRefused %v", c.he, !c.want)
		}
	}
}
