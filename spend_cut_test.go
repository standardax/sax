package sax

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

// timedOutSess's turn runs until the case's time limit kills it, never reporting its spend and
// streaming none, as a Claude Code turn killed at its timeout before its result line.
type timedOutSess struct{}

func (timedOutSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	<-ctx.Done()
	res := harness.TurnResult{Model: "claude-sonnet-5-5"}
	res.Unreported("claude-code", name)
	return res, errors.New("claudecode: the stream ended without a result")
}

func (timedOutSess) Close() {}

// pricedSess's turns finish and report what they cost.
type pricedSess struct{}

func (pricedSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "done " + name, CostUSD: 0.01}, nil
}

func (pricedSess) Close() {}

// Under a suite budget, a first harness's turn killed by its time limit before it reported or
// streamed its spend is counted at what was left of its run's cap (the case's limit, $1 here), so
// the budget's spend stays known and the later harness's runs still run (it used to make the spend
// unknown, which stopped every later run).
func TestTimedOutTurnLeavesLaterHarnessesRunning(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("CODEX_API_KEY", "sk-"+strings.Repeat("o", 48))
	c := Case{ID: "use/x", Wordings: []Wording{{ID: "one", Text: "Do the task."}}, Limits: Limits{Timeout: 2 * time.Second, USD: 1},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) { t.Require(r.Replies().Exists().ProvesOutcome()) }}
	s := NewSuite(Product{Name: "P"}, Cases(c), Budget(5))
	var mu sync.Mutex
	started := map[string]int{}
	l := launching(func(l runner.Launch) (runner.Started, error) {
		mu.Lock()
		started[l.Harness]++
		mu.Unlock()
		if l.Harness == "claude-code" {
			return runner.Started{Session: timedOutSess{}}, nil
		}
		return runner.Started{Session: pricedSess{}}, nil
	})
	root := t.TempDir()
	var b bytes.Buffer
	measure.RunRepeats(context.Background(), &b, measured(s.lower()), []int{0}, root,
		measure.Plan{N: 2, Parallel: 1, Harnesses: []string{"claude-code", "codex"}}, "", caseRuns(s.lower(), runOptions{Launcher: l}, runSuiteCase))
	if started["claude-code"] != 2 || started["codex"] != 2 {
		t.Fatalf("runs started %v, want 2 of each:\n%s", started, b.String())
	}
	bs, err := os.ReadFile(filepath.Join(root, "use_x", "claude-code", "0", "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r rec.Record
	if err := json.Unmarshal(bs, &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Turns) != 1 || r.Turns[0].Spend != harness.SpendCap || r.AgentUnpriced != "" || r.AgentUSD != 1 {
		t.Fatalf("timed-out run: turns %+v unpriced %q agent $%v", r.Turns, r.AgentUnpriced, r.AgentUSD)
	}
}
