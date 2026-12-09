package measure

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"
)

// A study without twins runs search: the prompt as written with the agent's own web search on.
// On a harness with no web search of its own (chat) that default falls back to plain and says so,
// once per study and harness, at the start, in pick.json's notes and in the report.
func TestPickDefaultIsSearch(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1,
		Prompts: []Prompt{{ID: "p", Text: "Which print API?"}, {ID: "q", Text: "Which print API, again?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	root := t.TempDir()
	var w bytes.Buffer
	out, err := RunPicks(context.Background(), &w, PickConfig{RunDir: root, Harnesses: []string{"claude-code", "chat"}, Defaults: harnessDefaults,
		Product: acmeish, Studies: []Study{st}, Classify: stubPickClassifier, Agent: agent.run, WebSearch: searchOf})
	if err != nil {
		t.Fatal(err)
	}
	var cells []string
	for _, c := range out.Cells {
		cells = append(cells, c.Prompt+" "+c.Harness+" "+c.Mode+" "+c.WebSearch)
	}
	slices.Sort(cells)
	want := []string{"p chat plain off", "p claude-code search on", "q chat plain off", "q claude-code search on"}
	if !slices.Equal(cells, want) {
		t.Errorf("cells %q, want %q", cells, want)
	}
	for _, q := range agent.seen {
		if strings.HasSuffix(q.ID, "/search") == q.NoWebSearch {
			t.Errorf("run %s: NoWebSearch %v", q.ID, q.NoWebSearch)
		}
	}
	note := "pick s: search unavailable on chat; ran plain"
	if n := strings.Count(w.String(), note); n != 1 {
		t.Errorf("printed the fallback %d times, want once:\n%s", n, w.String())
	}
	if !slices.Contains(out.Notes, note) {
		t.Errorf("notes %q, want %q", out.Notes, note)
	}
	var b bytes.Buffer
	if err := RunReport(&b, Suite{}, []string{root}, ReportOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "search unavailable on chat; ran plain") {
		t.Errorf("report doesn't say chat ran plain:\n%s", b.String())
	}

	// With PlainTwin, chat's plain cell is the twin's: no second one, and still the note.
	st.PlainTwin = true
	agent = &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	w.Reset()
	out, err = RunPicks(context.Background(), &w, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"claude-code", "chat"}, Defaults: harnessDefaults,
		Product: acmeish, Studies: []Study{st}, Classify: stubPickClassifier, Agent: agent.run, WebSearch: searchOf})
	if err != nil {
		t.Fatal(err)
	}
	cells = nil
	for _, c := range out.Cells {
		cells = append(cells, c.Prompt+" "+c.Harness+" "+c.Mode)
	}
	slices.Sort(cells)
	want = []string{"p chat plain", "p claude-code plain", "p claude-code search", "q chat plain", "q claude-code plain", "q claude-code search"}
	if !slices.Equal(cells, want) || len(agent.seen) != len(want) {
		t.Errorf("with PlainTwin: cells %q (%d runs), want %q", cells, len(agent.seen), want)
	}
	if !strings.Contains(w.String(), note) {
		t.Errorf("with PlainTwin: no fallback line:\n%s", w.String())
	}

	// An explicit -mode search stays refused on chat, before anything runs.
	agent = &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	_, err = RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"chat"}, Modes: []string{modeSearch},
		Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st}, Classify: stubPickClassifier, Agent: agent.run, WebSearch: searchOf})
	if err == nil || !strings.Contains(err.Error(), "chat doesn't have") || len(agent.seen) > 0 {
		t.Errorf("-mode search on chat: %v, %d runs", err, len(agent.seen))
	}
}
