package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready"
)

// readyOff is the readiness judge -no-ready-judge leaves: none (its engine has no key), so the
// readiness of a keyless attempt comes from the facts alone.
type readyOff struct{}

func (readyOff) Name() string  { return "off" }
func (readyOff) Model() string { return "none (-no-ready-judge)" }
func (readyOff) CheckAuth() error {
	return errors.New("the readiness judge is off (-no-ready-judge)")
}
func (readyOff) Grade(context.Context, string, string) verdict.Sample {
	return verdict.Sample{Undecided: true, Reason: "not judged: the readiness judge is off (-no-ready-judge)"}
}

// readyJudgeFor is sax judge's readiness engine: off with -no-ready-judge; with -reuse-judged, the
// earlier readiness judgments, replayed only onto the same pack and rubric (never a live call);
// otherwise nil (the judge's own).
func readyJudgeFor(off, reuse bool, dir string) *llm.Engine {
	switch {
	case off:
		return readyJudgeOff()
	case reuse:
		return reusedReadyJudge(dir)
	}
	return nil
}

// readyJudgeOff is the engine for -no-ready-judge.
func readyJudgeOff() *llm.Engine { return llm.NewEngine(readyOff{}, "") }

// reusedReady is -reuse-judged's readiness judge: the samples the run folder's earlier verdict.json
// recorded (ready_judge_runs), replayed only onto a pack and rubric with the same SHA-256 under the
// same protocol; anything else is undecided. It calls no model and caches nothing.
type reusedReady struct {
	mu    sync.Mutex
	runs  []verdict.ReadyJudgeRun
	next  map[int]int
	model string
}

// reusedReadyJudge is the engine replaying dir's earlier readiness judgments.
func reusedReadyJudge(dir string) *llm.Engine {
	rr := &reusedReady{next: map[int]int{}, model: "earlier verdict.json"}
	var old verdict.Run
	if b, err := os.ReadFile(filepath.Join(dir, "verdict.json")); err == nil && json.Unmarshal(b, &old) == nil {
		rr.runs = old.ReadyJudgeRuns
		for _, r := range rr.runs {
			if r.Model != "" {
				rr.model = r.Model
				break
			}
		}
	}
	return llm.NewEngine(rr, "")
}

func (r *reusedReady) Name() string     { return "reused" }
func (r *reusedReady) Replays() bool    { return true }
func (r *reusedReady) Model() string    { return r.model }
func (r *reusedReady) CheckAuth() error { return nil }
func (r *reusedReady) Grade(context.Context, string, string) verdict.Sample {
	return verdict.Sample{Undecided: true, Reason: "not judged: -reuse-judged replays only readiness judgments"}
}

// GradeSystem is GradeSystemParse with nothing to parse.
func (r *reusedReady) GradeSystem(ctx context.Context, system, rubric, bundle string) verdict.Sample {
	return r.GradeSystemParse(ctx, system, rubric, bundle, nil)
}

// GradeSystemParse replays the next recorded sample of the earlier judgment of this very pack and
// rubric, undecided when there is none.
func (r *reusedReady) GradeSystemParse(_ context.Context, system, rubric, bundle string, _ func(string) (verdict.Sample, error)) verdict.Sample {
	pack, rub := ready.SHA256([]byte(bundle)), ready.SHA256([]byte(system+"\x00"+rubric))
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, run := range r.runs {
		if run.Skipped != "" || run.Protocol != verdict.ReadyRules || run.PackSHA256 != pack || run.RubricSHA256 != rub {
			continue
		}
		n := r.next[i]
		if n >= len(run.Samples) {
			break
		}
		r.next[i] = n + 1
		s := run.Samples[n]
		parts := map[string]verdict.PartVote{}
		for k, v := range s.Parts {
			v.Invalid = "" // checked again (ready.CheckSamples)
			parts[k] = v
		}
		s.Parts = parts
		return s
	}
	return verdict.Sample{Undecided: true, Reason: "not judged: -reuse-judged found no earlier readiness judgment of this pack and rubric"}
}

// readyJudges reports whether a run's readiness judge will be called (keyless, a judge with its key
// that answers parts): its spend counts against a cap like a judged assertion's.
func readyJudges(keyless bool, judge *llm.Engine) bool {
	r := judge.ForReady()
	return keyless && r != nil && !r.NoKey && llm.CanJudgeParts(r.Provider()) == nil
}
