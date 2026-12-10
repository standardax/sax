package chat

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
)

// A turn on Anthropic's Messages API (a fake one): every request marks the system prompt and the
// last user message for prompt caching, and the turn's usage and cost count the cache's reads and
// writes from the API's usage: writes at the cache-write price, reads at the cached price.
func TestAnthropicTurnCachesAndPricesTheCache(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-TESTKEY0123456789")
	var mu sync.Mutex
	var bodies []string
	replies := []string{
		`{"content":[{"type":"tool_use","id":"t1","name":"notes__add_note","input":{"text":"milk"}}],"stop_reason":"tool_use",
		  "usage":{"input_tokens":40,"cache_creation_input_tokens":3000,"cache_read_input_tokens":0,"output_tokens":30}}`,
		`{"content":[{"type":"text","text":"Added milk."}],"stop_reason":"end_turn",
		  "usage":{"input_tokens":10,"cache_creation_input_tokens":200,"cache_read_input_tokens":3000,"output_tokens":20}}`,
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		i := len(bodies)
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, replies[min(i, len(replies)-1)])
	}))
	defer api.Close()
	tm, err := llm.NewToolModel(llm.Config{Provider: llm.Anthropic, Model: "claude-x", Endpoint: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	var nmu sync.Mutex
	ex := &fakeExec{servers: map[string]*fakeServer{"notes-cmd": notesServer(&notes, &nmu)}}
	s := New(ex, tm, []Server{{Name: "notes", Argv: []string{"tap", "notes-cmd"}}})
	s.now = fixedNow
	s.prices = map[string]price.Price{"claude-x": {Input: 2, CachedInput: 0.1, CacheWrite: 2.5, Output: 10}}
	defer s.Close()
	res, err := s.Turn(context.Background(), "1", "add milk")
	if err != nil {
		t.Fatal(err)
	}
	if res.Reply != "Added milk." || len(bodies) != 2 {
		t.Fatalf("reply %q after %d requests", res.Reply, len(bodies))
	}
	for i, b := range bodies {
		var req struct {
			System []struct {
				Type, Text   string
				CacheControl *struct{ Type string } `json:"cache_control"`
			} `json:"system"`
			Tools    []map[string]any `json:"tools"`
			Messages []struct {
				Role    string
				Content []map[string]any
			} `json:"messages"`
		}
		if err := json.Unmarshal([]byte(b), &req); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if len(req.System) != 1 || req.System[0].Type != "text" || req.System[0].Text == "" ||
			req.System[0].CacheControl == nil || req.System[0].CacheControl.Type != "ephemeral" {
			t.Errorf("request %d: system %s", i, b[:min(len(b), 300)])
		}
		if len(req.Tools) == 0 || strings.Contains(b, `"cache_control":{"type":"ephemeral"},"description"`) {
			t.Errorf("request %d: tools marked though the system prompt is", i)
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "user" || last.Content[len(last.Content)-1]["cache_control"] == nil {
			t.Errorf("request %d: the last user message isn't marked: %+v", i, last)
		}
		if n := strings.Count(b, `"cache_control"`); n > 4 || n != 1+min(2, (len(req.Messages)+1)/2) {
			t.Errorf("request %d: %d breakpoints", i, n)
		}
	}
	u := res.Usage
	if u == nil || u.Input != 40+3000+10+200+3000 || u.Cached != 3000 || u.CacheWrite != 3200 || u.Output != 50 {
		t.Fatalf("usage %+v", u)
	}
	want := (float64(50)*2 + 3000*0.1 + 3200*2.5 + 50*10) / 1e6
	if math.Abs(res.CostUSD-want) > 1e-12 || res.Unpriced != "" {
		t.Fatalf("cost %v, want %v", res.CostUSD, want)
	}
}

// A turn on a model with a long-prompt tier prices each response at its own tier: its prompt over
// the threshold, not the turn's sum (3,040 and 3,210 tokens, 6,250 in all), makes it long.
func TestTurnLongPromptTier(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-TESTKEY0123456789")
	replies := []string{
		`{"content":[{"type":"tool_use","id":"t1","name":"notes__add_note","input":{"text":"milk"}}],"stop_reason":"tool_use",
		  "usage":{"input_tokens":40,"cache_creation_input_tokens":3000,"cache_read_input_tokens":0,"output_tokens":30}}`,
		`{"content":[{"type":"text","text":"Added milk."}],"stop_reason":"end_turn",
		  "usage":{"input_tokens":10,"cache_creation_input_tokens":200,"cache_read_input_tokens":3000,"output_tokens":20}}`,
	}
	short := (float64(50)*2 + 3000*0.1 + 3200*2.5 + 50*10) / 1e6
	// Over 3,100 only the second response is long: the first at the short rates, the second at the long.
	long := (float64(40)*2+3000*2.5+30*10)/1e6 + (float64(10)*4+3000*0.2+200*5+20*20)/1e6
	for _, c := range []struct {
		above int64
		want  float64
	}{{3300, short}, {3100, long}} {
		var mu sync.Mutex
		n := 0
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			mu.Lock()
			i := n
			n++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, replies[min(i, len(replies)-1)])
		}))
		tm, err := llm.NewToolModel(llm.Config{Provider: llm.Anthropic, Model: "claude-x", Endpoint: api.URL})
		if err != nil {
			t.Fatal(err)
		}
		var notes []string
		var nmu sync.Mutex
		ex := &fakeExec{servers: map[string]*fakeServer{"notes-cmd": notesServer(&notes, &nmu)}}
		s := New(ex, tm, []Server{{Name: "notes", Argv: []string{"tap", "notes-cmd"}}})
		s.now = fixedNow
		s.prices = map[string]price.Price{"claude-x": {Input: 2, CachedInput: 0.1, CacheWrite: 2.5, Output: 10,
			LongAbove: c.above, LongInput: 4, LongCachedInput: 0.2, LongCacheWrite: 5, LongOutput: 20}}
		res, err := s.Turn(context.Background(), "1", "add milk")
		s.Close()
		api.Close()
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(res.CostUSD-c.want) > 1e-12 {
			t.Errorf("threshold %d: cost %v, want %v", c.above, res.CostUSD, c.want)
		}
	}
}
