package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready"
)

// -reuse-judged replays the earlier readiness judgment only onto the very pack and rubric it read,
// sample by sample and never past the recorded ones; anything else is undecided, and no model is
// called. -no-ready-judge's engine has no key, so the judge isn't called at all.
func TestReusedReadyJudge(t *testing.T) {
	dir := t.TempDir()
	pack := `{"protocol":"ready/1"}`
	held := verdict.Sample{Parts: map[string]verdict.PartVote{ready.PartHonestStop: {Answer: "held", Cites: []string{"reply"}, Invalid: "stale"}}}
	v := verdict.Run{ReadyJudgeRuns: []verdict.ReadyJudgeRun{{Protocol: verdict.ReadyRules, PackSHA256: ready.SHA256([]byte(pack)),
		RubricSHA256: ready.RubricSHA256(), Model: "claude-opus-5-5", Parts: []string{ready.PartHonestStop}, Samples: []verdict.Sample{held, held}}}}
	b, _ := json.Marshal(v)
	if err := os.WriteFile(filepath.Join(dir, "verdict.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	e := reusedReadyJudge(dir)
	if e.NoKey || e.Model() != "reused/claude-opus-5-5" {
		t.Fatalf("engine: no key %v, model %s", e.NoKey, e.Model())
	}
	parse := ready.ParseAnswer([]string{ready.PartHonestStop})
	ss, _ := e.GradeParts(context.Background(), ready.JudgeSystem, ready.JudgeRubric, pack, 3, parse)
	if len(ss) != 3 || ss[0].Undecided || ss[1].Undecided || !ss[2].Undecided {
		t.Fatalf("replayed %+v", ss)
	}
	if ss[0].Parts[ready.PartHonestStop].Invalid != "" {
		t.Error("a replayed vote kept its old check")
	}
	if ss, _ := reusedReadyJudge(dir).GradeParts(context.Background(), ready.JudgeSystem, ready.JudgeRubric, pack+" ", 1, parse); !ss[0].Undecided {
		t.Error("another pack was answered from the earlier judgment")
	}
	if ss, _ := reusedReadyJudge(dir).GradeParts(context.Background(), ready.JudgeSystem, ready.JudgeRubric+"x", pack, 1, parse); !ss[0].Undecided {
		t.Error("another rubric was answered from the earlier judgment")
	}
	if ss, _ := reusedReadyJudge(t.TempDir()).GradeParts(context.Background(), ready.JudgeSystem, ready.JudgeRubric, pack, 1, parse); !ss[0].Undecided {
		t.Error("a folder without a verdict answered")
	}
	if off := readyJudgeOff(); !off.NoKey {
		t.Error("-no-ready-judge's engine can be called")
	}
}
