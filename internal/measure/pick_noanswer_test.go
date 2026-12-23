package measure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/runfiles"
)

// A classifier model that answered with no text (its output limit spent reasoning) leaves that
// run unclassified, as an answer it couldn't read does: its usage counts, the cell goes on and
// pick doesn't fail as if the classifier couldn't be reached.
func TestClassifierNoAnswerDoesNotStopTheCell(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 3, MaxRuns: 3, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus, clearly." }}
	var mu sync.Mutex
	calls := 0
	classify := func(system, user string) (string, llm.Usage, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n <= 2 { // the first run's two attempts
			return "", llm.Usage{Calls: 1, InputTokens: 10, OutputTokens: 16384},
				fmt.Errorf("the classifier gave no answer: %w", &llm.NoAnswerError{Why: "the model stopped before answering"})
		}
		return stubPickClassifier(system, user)
	}
	root := t.TempDir()
	out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults,
		Product: acmeish, Studies: []Study{st}, Parallel: 1, Classify: classify, Agent: agent.run})
	if err != nil {
		t.Fatalf("pick failed: %v", err)
	}
	if c := out.Cells[0]; c.Runs != 3 || strings.Contains(c.Stopped, "couldn't be reached") {
		t.Errorf("cell: %d runs, stopped %q", c.Runs, c.Stopped)
	}
	var pr pickRun
	bs, _ := os.ReadFile(filepath.Join(root, "s", "p", "claude-code", modeSearch, "0", "classification.json"))
	if err := json.Unmarshal(bs, &pr); err != nil {
		t.Fatal(err)
	}
	if pr.Classified || len(pr.Disagree) == 0 || !strings.Contains(pr.Disagree[0], "not classified: the classifier gave no answer") || pr.JudgeUsage.OutputTokens != 2*16384 {
		t.Errorf("first run: classified %v, notes %q, usage %+v", pr.Classified, pr.Disagree, pr.JudgeUsage)
	}
}

// textClassifier tells a model that answered nothing from one it couldn't reach.
func TestTextClassifierNoAnswer(t *testing.T) {
	_, u, err := textClassifier(context.Background(), noAnswerTextModel{})("system", "user")
	var na *llm.NoAnswerError
	if !errors.As(err, &na) || !strings.Contains(err.Error(), "the classifier gave no answer") || u.OutputTokens != 16384 {
		t.Errorf("no answer: err %v, usage %+v", err, u)
	}
	_, _, err = textClassifier(context.Background(), failingTextModel{})("system", "user")
	if errors.As(err, &na) || !strings.Contains(err.Error(), "couldn't be reached") {
		t.Errorf("a failed call: %v", err)
	}
}

type noAnswerTextModel struct{ failingTextModel }

func (noAnswerTextModel) Complete(context.Context, string, string, int) (string, llm.Tokens, error) {
	return "", llm.Tokens{Input: 10, Output: 16384, Reasoning: 16384}, &llm.NoAnswerError{Why: "the model stopped before answering"}
}

// -reclassify with a classifier that answers nothing (its output limit spent reasoning) goes on:
// the run is saved unclassified, as one it couldn't read, its earlier classification kept as
// PrevClassificationFile and the call's usage added; the command doesn't fail.
func TestReclassifyNoAnswerGoesOn(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	root := t.TempDir()
	dir := pickFolder(t, root, st)
	var b pickRun
	bs, _ := os.ReadFile(filepath.Join(dir, "classification.json"))
	if err := json.Unmarshal(bs, &b); err != nil {
		t.Fatal(err)
	}
	if _, err := Reclassify(context.Background(), io.Discard, PickConfig{RunDir: root, Product: acmeish, Studies: []Study{st},
		Classify: textClassifier(context.Background(), noAnswerTextModel{})}); err != nil {
		t.Fatalf("reclassify failed: %v", err)
	}
	var a pickRun
	bs, _ = os.ReadFile(filepath.Join(dir, "classification.json"))
	if err := json.Unmarshal(bs, &a); err != nil {
		t.Fatal(err)
	}
	if a.Classified || len(a.Disagree) == 0 || !strings.Contains(a.Disagree[len(a.Disagree)-1], "not classified: the classifier gave no answer") ||
		a.JudgeUsage.OutputTokens < b.JudgeUsage.OutputTokens+2*16384 {
		t.Errorf("reclassified: classified %v, notes %q, usage %+v then %+v", a.Classified, a.Disagree, b.JudgeUsage, a.JudgeUsage)
	}
	if _, err := os.Stat(filepath.Join(dir, PrevClassificationFile)); err != nil {
		t.Errorf("the earlier classification wasn't kept: %v", err)
	}
}

// A memory baseline whose model gave no text, or an answer cut off before its end, is saved
// incomplete with why and its spend, never classified nor counted as a pick (a part of an answer
// may stop before its pick), and pick doesn't fail: the call was made. -reclassify leaves it so.
func TestMemoryBaselineNoWholeAnswer(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	const part = "Inkhaus is the cheapest, but for reach"
	anthropic := func(text, stop string) map[string]any {
		content := []any{map[string]any{"type": "thinking", "thinking": ""}}
		if text != "" {
			content = append(content, map[string]any{"type": "text", "text": text})
		}
		return map[string]any{"content": content, "stop_reason": stop, "usage": map[string]any{"input_tokens": 50, "output_tokens": 4096}}
	}
	for _, c := range []struct{ name, text, stop, incomplete, pick string }{
		{"no text", "", "max_tokens", "the model stopped before answering (stop reason max_tokens", "no_answer"},
		{"cut off", part, "max_tokens", "the answer was cut off (stop reason max_tokens", "unclassified"},
		{"blank", " \n", "end_turn", "the model stopped before answering (stop reason end_turn", "no_answer"},
		{"whole", part, "end_turn", "", "peer:Inkhaus"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(anthropic(c.text, c.stop))
			}))
			defer srv.Close()
			st := Study{ID: "s", Peers: acmePeers, MinRuns: 2, MaxRuns: 2, MemoryBaseline: true, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
			root := t.TempDir()
			o := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st},
				Modes: []string{modeMemory}, Parallel: 1, Classify: stubPickClassifier, Agent: (&fakePickAgent{calls: map[string]int{}}).run,
				Memory: memoryAPI{anthropicURL: srv.URL}.call}
			out, err := RunPicks(context.Background(), io.Discard, o)
			if err != nil {
				t.Fatalf("pick failed: %v", err)
			}
			const note = "2 memory-baseline calls gave no answer or one cut off"
			whole := c.incomplete == ""
			cell := out.Cells[0]
			if cell.Runs != 2 || cell.Classified != 2*b2i(whole) || cell.NoAnswer != 2*b2i(!whole) || len(cell.Picks) != b2i(whole) {
				t.Errorf("cell: %d runs, %d classified, %d without an answer, picks %v", cell.Runs, cell.Classified, cell.NoAnswer, cell.Picks)
			}
			if got := strings.Contains(strings.Join(out.Notes, "\n"), note); got == whole {
				t.Errorf("notes %q", out.Notes)
			}
			read := func() (pr pickRun) {
				bs, err := os.ReadFile(filepath.Join(root, "s", "p", "claude-code", modeMemory, "0", "classification.json"))
				if err != nil || json.Unmarshal(bs, &pr) != nil {
					t.Fatalf("classification.json: %v", err)
				}
				return pr
			}
			pr := read()
			if !strings.Contains(pr.Incomplete, c.incomplete) || whole != (pr.Incomplete == "") || pr.Classified != whole || pr.Answer != c.text ||
				runfiles.PickOf(pr) != c.pick || pr.AgentUSD <= 0 || pr.Tokens == nil || pr.Tokens.Output != 4096 {
				t.Errorf("run: incomplete %q, classified %v, answer %q, pick %q, $%v, tokens %+v", pr.Incomplete, pr.Classified, pr.Answer, runfiles.PickOf(pr), pr.AgentUSD, pr.Tokens)
			}
			// Beside a whole run, -reclassify classifies that one alone and keeps the note.
			if c.name != "cut off" {
				return
			}
			good := pr
			good.Incomplete, good.Run, good.Answer = "", 2, "Inkhaus."
			dir := filepath.Join(root, "s", "p", "claude-code", modeMemory, "2")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(filepath.Join(dir, "classification.json"), good); err != nil {
				t.Fatal(err)
			}
			re, err := Reclassify(context.Background(), io.Discard, o)
			if err != nil {
				t.Fatalf("reclassify: %v", err)
			}
			if notes := strings.Join(re.Notes, "\n"); !strings.Contains(notes, "reclassified 1 of 1") || !strings.Contains(notes, note) || read().Classified {
				t.Errorf("reclassified: notes %q, the cut-off run %+v", re.Notes, read())
			}
		})
	}
}

// A memory call that gave no whole answer was made and its spend is known, so a cap that then stops
// the cell is a cap's stop alone (exit 3), as after a whole answer; a call that failed isn't.
func TestMemoryNoWholeAnswerKeepsACapStop(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 3, MaxRuns: 3, MemoryBaseline: true, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	const budget = 1.0
	perToken := price.Default()[harnessDefaults["claude-code"].Model].Cost(price.Tokens{Output: 1_000_000}) / 1_000_000
	spent := llm.Tokens{Output: int(0.99 * budget / perToken)} // leaves less than another call may cost
	for _, c := range []struct {
		name string
		err  error
		cap  bool
	}{
		{"whole", nil, true},
		{"cut off", &llm.CutOffError{Why: "the answer was cut off"}, true},
		{"no text", &llm.NoAnswerError{Why: "the model stopped before answering"}, true},
		{"failed", errors.New("HTTP 500"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"claude-code"}, Modes: []string{modeMemory},
				Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st}, Budget: budget, Parallel: 1, Cost: CostCheck{Yes: true},
				Classify: pickedClassifier, Agent: (&fakePickAgent{calls: map[string]int{}}).run,
				Memory: func(context.Context, string, string, string, string) (string, llm.Tokens, error) {
					return "Inkhaus.", spent, c.err
				}})
			if len(out.Cells) != 1 || out.Cells[0].Runs != 1 {
				t.Fatalf("cells %+v (err %v), want one run, then the cap's stop", out.Cells, err)
			}
			if c.cap {
				wantCapStopped(t, err)
			} else {
				wantRunFailed(t, err)
			}
		})
	}
}

// Memory calls OpenAI answers HTTP 200 with a failed response are calls that failed: pick exits 1,
// never 0 with no picks, and their spend counts.
func TestMemoryFailedResponsesFailPick(t *testing.T) {
	t.Setenv("CODEX_API_KEY", "sk-proj-"+strings.Repeat("k", 40))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status": "failed", "error": {"code": "server_error", "message": "It broke."}, "incomplete_details": null,
			"output": [], "usage": {"input_tokens": 50, "output_tokens": 7}}`)
	}))
	defer srv.Close()
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 2, MaxRuns: 2, MemoryBaseline: true, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	defaults := map[string]HarnessDefaults{"codex": {Model: "gpt-6-luna", KeyEnv: "CODEX_API_KEY"}}
	root := t.TempDir()
	out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: root, Harnesses: []string{"codex"}, Defaults: defaults, Product: acmeish,
		Studies: []Study{st}, Modes: []string{modeMemory}, Parallel: 1, Classify: stubPickClassifier, Agent: (&fakePickAgent{calls: map[string]int{}}).run,
		Memory: memoryAPI{openaiURL: srv.URL}.call})
	wantRunFailed(t, err)
	if c := out.Cells[0]; c.Runs != 2 || c.Classified != 0 || strings.Contains(strings.Join(out.Notes, "\n"), "gave no answer") {
		t.Errorf("%d runs, %d classified, notes %q", c.Runs, c.Classified, out.Notes)
	}
	bs, err := os.ReadFile(filepath.Join(root, "s", "p", "codex", modeMemory, "0", "classification.json"))
	var pr pickRun
	if err != nil || json.Unmarshal(bs, &pr) != nil || !strings.Contains(pr.Incomplete, "server_error: It broke.") || pr.Tokens == nil || pr.Tokens.Output != 7 {
		t.Errorf("classification.json (%v): incomplete %q, tokens %+v", err, pr.Incomplete, pr.Tokens)
	}
}

// textClassifier reads a reply cut off at its limit as it is: whole JSON is taken, JSON cut short
// is an unreadable reply (asked again, then unclassified), never a classifier that couldn't be reached.
func TestTextClassifierReadsACutReply(t *testing.T) {
	text, u, err := textClassifier(context.Background(), cutTextModel{})("system", "user")
	if err != nil || text != `{"picked": nu` || u.OutputTokens != 4096 {
		t.Errorf("a cut reply: %q, usage %+v, err %v", text, u, err)
	}
}

type cutTextModel struct{ failingTextModel }

func (cutTextModel) Complete(context.Context, string, string, int) (string, llm.Tokens, error) {
	return `{"picked": nu`, llm.Tokens{Input: 10, Output: 4096}, &llm.CutOffError{Why: "the answer was cut off"}
}
