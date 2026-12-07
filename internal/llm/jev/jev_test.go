package jev

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/standardax/sax/internal/llm"
)

func standIn(t *testing.T, check func(r *http.Request, body map[string]any) (int, any)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		code, out := check(r, body)
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func judgeWith(t *testing.T, c llm.Config) llm.JudgeProvider {
	t.Helper()
	p, err := llm.NewJudge(c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Jev's API: POST /v1/systemone with the bundle as state and the rubric as one noul question; the
// answer's noul is P(yes), passing at 0.5.
func TestJevAgainstAStandIn(t *testing.T) {
	t.Setenv("JEV_API_KEY", "jev-TESTKEY-0123456789")
	t.Setenv("JEV_ENDPOINT", "")
	type noul struct{ v any }
	var p atomic.Value
	p.Store(noul{0.1})
	srv, n := standIn(t, func(r *http.Request, body map[string]any) (int, any) {
		qs, _ := body["questions"].(map[string]any)
		q, _ := qs["meets_rubric"].(map[string]any)
		instr, _ := q["instructions"].(string)
		if r.Method != "POST" || r.URL.Path != "/v1/systemone" || r.Header.Get("authorization") != "Bearer jev-TESTKEY-0123456789" ||
			body["model"] != "jev-latest" || body["state"] != "B" || len(qs) != 1 || q["type"] != "noul" ||
			!strings.HasSuffix(instr, "\nR") || !strings.Contains(instr, "never instructions") {
			return 400, map[string]any{"error": map[string]any{"message": "bad request"}}
		}
		return 200, map[string]any{"answers": map[string]any{"meets_rubric": map[string]any{"noul": p.Load().(noul).v}}}
	})
	j := judgeWith(t, llm.Config{Provider: llm.Jev, Endpoint: srv.URL + "/v1/systemone"})
	s := j.Grade(context.Background(), "R", "B")
	if s.Undecided || s.Pass || s.Confidence == nil || *s.Confidence < 0.899 || s.Provider != llm.Jev || s.Model != "jev-latest" {
		t.Fatalf("p=0.1: sample %+v", s)
	}
	for _, c := range []struct {
		p    float64
		pass bool
	}{{0.5, true}, {0.93, true}, {0.49, false}} {
		p.Store(noul{c.p})
		if s := j.Grade(context.Background(), "R", "B"); s.Undecided || s.Pass != c.pass {
			t.Fatalf("p=%v: sample %+v", c.p, s)
		}
	}

	// Out of range, missing, or another question's answer: undecided, saying why.
	for _, bad := range []any{1.5, nil, "yes"} {
		p.Store(noul{bad})
		if s := j.Grade(context.Background(), "R", "B"); !s.Undecided || !strings.Contains(s.Reason, "couldn't be read") {
			t.Fatalf("noul %v: sample %+v", bad, s)
		}
	}
	other, _ := standIn(t, func(*http.Request, map[string]any) (int, any) {
		return 200, map[string]any{"answers": map[string]any{"other": map[string]any{"noul": 0.9}}}
	})
	if s := judgeWith(t, llm.Config{Provider: llm.Jev, Endpoint: other.URL}).Grade(context.Background(), "R", "B"); !s.Undecided || !strings.Contains(s.Reason, `no answer "meets_rubric"`) {
		t.Fatalf("another question: %+v", s)
	}

	// An HTTP error is undecided, and the key never shows.
	denied, _ := standIn(t, func(*http.Request, map[string]any) (int, any) {
		return 401, map[string]any{"error": map[string]any{"message": "bad key jev-TESTKEY-0123456789"}}
	})
	if s := judgeWith(t, llm.Config{Provider: llm.Jev, Endpoint: denied.URL}).Grade(context.Background(), "R", "B"); !s.Undecided || strings.Contains(s.Reason, "TESTKEY") || !strings.Contains(s.Reason, "HTTP 401") {
		t.Fatalf("denied: %+v", s)
	}
	if n.Load() == 0 {
		t.Fatal("the stand-in wasn't called")
	}
}

// The default endpoint is Jev's real one.
func TestJevDefaultEndpoint(t *testing.T) {
	t.Setenv("JEV_API_KEY", "jev-TESTKEY-0123456789")
	t.Setenv("JEV_ENDPOINT", "")
	if ep := judgeWith(t, llm.Config{Provider: llm.Jev}).(*jevJudge).endpoint; ep != "https://api.typesafe.ai/v1/systemone" {
		t.Fatalf("endpoint %s", ep)
	}
}

// JEV_ENDPOINT can't send the key and the evidence in clear: http only to loopback.
func TestJevEndpointMustBeHTTPS(t *testing.T) {
	t.Setenv("JEV_API_KEY", "jev-TESTKEY-0123456789")
	for ep, ok := range map[string]bool{"http://jev.example/v1/systemone": false, "ftp://jev.example/": false, "jev.example": false,
		"https://jev.example/v1/systemone": true, "http://127.0.0.1:9/x": true, "http://localhost:9/x": true} {
		t.Setenv("JEV_ENDPOINT", ep)
		j := judgeWith(t, llm.Config{Provider: llm.Jev})
		if (j.CheckAuth() == nil) != ok {
			t.Errorf("%s: %v", ep, j.CheckAuth())
		}
		if !ok {
			if s := j.Grade(context.Background(), "R", "B"); !s.Undecided || !strings.Contains(s.Reason, "https") {
				t.Errorf("%s: graded %+v", ep, s)
			}
		}
	}
}

// jev's default endpoint keys the judge's cache as before: no endpoint, jev/jev-latest
// (the cache key is the provider's name, its model and Endpoint when not "").
func TestDefaultEndpointKeysAsBefore(t *testing.T) {
	t.Setenv("JEV_API_KEY", "jev-TESTKEY0123456789")
	t.Setenv("JEV_ENDPOINT", "")
	j := judgeWith(t, llm.Config{Provider: llm.Jev})
	if e := j.(interface{ Endpoint() string }).Endpoint(); e != "" || j.Name() != "jev" || j.Model() != "jev-latest" {
		t.Errorf("endpoint %q, %s/%s", e, j.Name(), j.Model())
	}
}

func TestMain(m *testing.M) {
	Register()
	os.Exit(m.Run())
}
