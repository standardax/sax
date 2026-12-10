package measure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/llm"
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
