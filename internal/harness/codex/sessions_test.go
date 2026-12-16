package codex

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
)

const fixtureThread = "0199a213-81c0-7000-8000-000000000001"

func TestModelFromSessions(t *testing.T) {
	m, err := ModelFromSessions("testdata/codexhome", fixtureThread)
	if err != nil || m != "gpt-5.5" { // the last turn_context wins
		t.Fatalf("model %q err %v", m, err)
	}
	if _, err := ModelFromSessions("testdata/codexhome", "0199a213-0000-0000-0000-000000000000"); err == nil ||
		!strings.Contains(err.Error(), "no Codex session file") {
		t.Fatalf("a missing thread: %v", err)
	}
	if _, err := ModelFromSessions("testdata/codexhome", ""); err == nil {
		t.Fatal("no thread ID should be an error")
	}
	// A compressed rollout is named, not misread.
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "11", "01")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "rollout-2026-11-01T10-00-00-"+fixtureThread+".jsonl.zst"), []byte{0x28, 0xb5}, 0o644)
	if _, err := ModelFromSessions(home, fixtureThread); err == nil || !strings.Contains(err.Error(), "compressed") {
		t.Fatalf("compressed: %v", err)
	}
}

// With no model asked for, the session reads the model from Codex's session files and prices
// the turn by it.
func TestSessionModelFromSessionFiles(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl")}}
	s := New(nil, "")
	s.home = "testdata/codexhome"
	s.prices = map[string]price.Price{"gpt-5.5": {Input: 2, CachedInput: 0.5, Output: 10}}
	s.sb = f
	r, err := s.Turn(context.Background(), "1", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "gpt-5.5" || r.Unpriced != "" || r.Notes != nil {
		t.Fatalf("model %q unpriced %q notes %q", r.Model, r.Unpriced, r.Notes)
	}
	if want := (315*2.0+24448*0.5+122*10)/1e6 + price.OpenAIWebSearch/1e3; abs(r.CostUSD-want) > 1e-12 { // its one search at OpenAI's fee
		t.Fatalf("cost %v want %v", r.CostUSD, want)
	}

	// No price for the model: cost 0, not priced.
	f = &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl")}}
	s = New(nil, "")
	s.home = "testdata/codexhome"
	s.sb = f
	r, _ = s.Turn(context.Background(), "1", "hi")
	if r.Model != "gpt-5.5" || r.Unpriced != "gpt-5.5" || !slices.Contains(r.NoteOnce, harness.PriceNote("gpt-5.5")) || r.CostUSD != 0 {
		t.Fatalf("unpriced: %+v", r)
	}

	// No session file: the model stays unknown, with a note.
	f = &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl")}}
	s = New(nil, "")
	s.home = t.TempDir()
	s.sb = f
	r, _ = s.Turn(context.Background(), "1", "hi")
	if r.Model != "" || !slices.ContainsFunc(r.NoteOnce, func(n string) bool { return strings.HasPrefix(n, "codex: the model Codex used is unknown: ") }) {
		t.Fatalf("no session file: model %q notes %q", r.Model, r.Notes)
	}
}

// A thread ID is matched as the file name's whole thread component, never as a substring of
// another thread's ID (or of the timestamp or rollout ID).
func TestModelFromSessionsWholeThreadID(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "12", "03")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	long := "0199a213-81c0-7000-8000-000000000001"
	short := "81c0-7000-8000"
	rollout := "0199a214-0000-7000-8000-000000000001"
	write := func(name, model string) {
		line := `{"timestamp":"2026-12-03T10:00:00Z","type":"turn_context","payload":{"model":"` + model + `"}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("rollout-2026-12-03T10-00-00-"+long+".jsonl", "model-long")
	// The short ID appears inside the long thread's and inside a rollout ID, never as a thread.
	if _, err := ModelFromSessions(home, short); err == nil || !strings.Contains(err.Error(), "no Codex session file") {
		t.Fatalf("a substring of another thread's ID matched: %v", err)
	}
	write("rollout-2026-12-03T10-00-01-"+short+".jsonl", "model-short")
	write("rollout-2026-12-03T10-00-02-"+long+"_"+rollout+".jsonl", "model-long-reverted")
	if m, err := ModelFromSessions(home, short); err != nil || m != "model-short" {
		t.Fatalf("short: %q %v", m, err)
	}
	if m, err := ModelFromSessions(home, long); err != nil || (m != "model-long" && m != "model-long-reverted") {
		t.Fatalf("long: %q %v", m, err)
	}
	// The rollout ID after the underscore isn't a thread ID.
	if _, err := ModelFromSessions(home, rollout); err == nil {
		t.Fatal("a rollout ID matched as a thread ID")
	}
}

func TestRolloutThreadID(t *testing.T) {
	for _, c := range []struct {
		name, id string
		zst, ok  bool
	}{
		{"rollout-2026-12-03T10-00-00-abc.jsonl", "abc", false, true},
		{"rollout-2026-12-03T10-00-00-abc_def.jsonl", "abc", false, true},
		{"rollout-2026-12-03T10-00-00-abc.jsonl.zst", "abc", true, true},
		{"rollout-2026-12-03T10-00-00-.jsonl", "", false, false},
		{"rollout-2026-12-03T10-00-00abc.jsonl", "", false, false},
		{"rollout-not-a-timestamp-xx-abc.jsonl", "", false, false},
		{"rollout-2026-12-03T10-00-00-abc.json", "", false, false},
		{"session-2026-12-03T10-00-00-abc.jsonl", "", false, false},
	} {
		id, zst, ok := rolloutThreadID(c.name)
		if id != c.id || zst != c.zst || ok != c.ok {
			t.Errorf("%s: %q %v %v", c.name, id, zst, ok)
		}
	}
}

// A thread's rollout files are read under one cap together, not one each.
func TestRolloutsCappedTogether(t *testing.T) {
	root := t.TempDir()
	line := []byte(`{"type":"event_msg"}` + "\n")
	big := make([]byte, 0, RolloutCap/2+len(line))
	for len(big) < RolloutCap/2+1 {
		big = append(big, line...)
	}
	for _, ts := range []string{"2026-11-01T10-00-00", "2026-11-01T10-00-01"} {
		os.WriteFile(filepath.Join(root, "rollout-"+ts+"-"+fixtureThread+".jsonl"), big, 0o644)
	}
	if _, err := readRollouts(root, fixtureThread); err == nil {
		t.Fatal("two rollouts past the cap together were read")
	}
	os.Remove(filepath.Join(root, "rollout-2026-11-01T10-00-01-"+fixtureThread+".jsonl"))
	if b, err := readRollouts(root, fixtureThread); err != nil || len(b) != len(big) {
		t.Fatalf("one rollout under the cap: %d bytes, %v", len(b), err)
	}
}

// A turn cut before turn.completed is counted by the token counts its rollout streamed (the
// thread's running total less the previous turn's), priced; a rollout with no token count, or no
// price, leaves it unreported.
func TestCutTurnCountedByRolloutTokens(t *testing.T) {
	const thread = "0199a213-81c0-7000-8000-0000000000c1"
	stream := []byte(`{"type":"thread.started","thread_id":"` + thread + `"}` + "\n" +
		`{"type":"turn.started"}` + "\n" +
		`{"type":"item.started","item":{"id":"item_0","type":"command_execution","command":"sleep 1000","aggregated_output":"","status":"in_progress"}}` + "\n")
	home := func(t *testing.T, counts ...string) string {
		h := t.TempDir()
		dir := filepath.Join(h, "sessions", "2026", "12", "16")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		lines := `{"timestamp":"2026-12-16T10:00:00Z","type":"turn_context","payload":{"turn_id":"t1","model":"gpt-x"}}` + "\n"
		for _, c := range counts {
			lines += `{"timestamp":"2026-12-16T10:00:01Z","type":"event_msg","payload":{"type":"token_count","info":` + c + `}}` + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "rollout-2026-12-16T10-00-00-"+thread+".jsonl"), []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
		return h
	}
	total := func(in, cached, out int) string {
		return fmt.Sprintf(`{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":%d,"reasoning_output_tokens":0,"total_tokens":%d}}`, in, cached, out, in+out)
	}
	prices := map[string]price.Price{"gpt-x": {Input: 2, CachedInput: 0.1, Output: 10}}

	s := New(&fakeSandbox{t: t, turns: [][]byte{stream}}, "")
	s.home, s.prices = home(t, "null", total(1000, 0, 10), total(5000, 3000, 200)), prices
	r, err := s.Turn(context.Background(), "start", "go")
	if err == nil {
		t.Fatal("a cut turn gave no error")
	}
	want := (2000*2 + 3000*0.1 + 200*10) / 1e6
	if r.Spend != harness.SpendStreamed || r.Unpriced != "" || math.Abs(r.CostUSD-want) > 1e-12 || r.Usage == nil || r.Usage.Input != 5000 {
		t.Fatalf("streamed: spend %q unpriced %q $%v usage %+v, want $%v", r.Spend, r.Unpriced, r.CostUSD, r.Usage, want)
	}

	for _, tc := range []struct {
		name   string
		counts []string
		prices map[string]price.Price
	}{
		{"no token count", []string{"null"}, prices},
		{"no price", []string{total(1000, 0, 10)}, nil},
	} {
		s := New(&fakeSandbox{t: t, turns: [][]byte{stream}}, "")
		s.home, s.prices = home(t, tc.counts...), tc.prices
		r, _ := s.Turn(context.Background(), "start", "go")
		if r.Spend != harness.SpendUnreported || r.Unpriced == "" || !slices.Contains(r.Notes, harness.UnreportedNote("codex", "start")) {
			t.Errorf("%s: spend %q unpriced %q notes %q", tc.name, r.Spend, r.Unpriced, r.Notes)
		}
	}
}
