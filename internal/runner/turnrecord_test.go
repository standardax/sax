package runner

import (
	"context"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
)

// A turn's tokens, skill loads, file reads and refused tool calls reach the record: Usage on its turn, the events
// with the turn's name and the harness as their source.
func TestTurnRecordsUsageSkillsAndReads(t *testing.T) {
	spec := testSpec(t, "x/usage")
	sess := sessFunc(func(name string) harnessapi.TurnResult {
		return harnessapi.TurnResult{Reply: "ok", Usage: &rec.Usage{Input: 100, Cached: 40, Output: 7, Reasoning: 2},
			Events: Events{Skills: []rec.Skill{{Name: "claude-api"}}, Reads: []rec.Read{{Path: "/work/node_modules/x/README.md"}},
				Rejected: []rec.RejectedCall{{Tool: "bash", Error: "No such tool available: bash"}}}}
	})
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess}, nil })
	res, err := Run(context.Background(), spec, Hooks{Drive: func(h Handle) { h.Start("go", nil, nil) }, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if len(r.Turns) != 1 || r.Turns[0].Usage == nil || *r.Turns[0].Usage != (rec.Usage{Input: 100, Cached: 40, Output: 7, Reasoning: 2}) {
		t.Fatalf("turns %+v", r.Turns)
	}
	if len(r.Skills) != 1 || r.Skills[0].Name != "claude-api" || r.Skills[0].Turn != "start" || r.Skills[0].Source != "harness" {
		t.Errorf("skills %+v", r.Skills)
	}
	if len(r.Reads) != 1 || r.Reads[0].Path != "/work/node_modules/x/README.md" || r.Reads[0].Turn != "start" {
		t.Errorf("reads %+v", r.Reads)
	}
	if len(r.Rejected) != 1 || r.Rejected[0].Tool != "bash" || r.Rejected[0].Turn != "start" || r.Rejected[0].Source != "harness" {
		t.Errorf("rejected %+v", r.Rejected)
	}
}

// An edit's path is made relative only when it's in the workspace: a folder whose name starts
// with "work" stays as it is.
func TestWorkRel(t *testing.T) {
	for in, want := range map[string]string{"/work/x.js": "x.js", "/work": ".", "/work/a/b": "a/b",
		"/workspace/x.js": "/workspace/x.js", "/worker": "/worker", "/home/agent/x": "/home/agent/x", "rel.txt": "rel.txt"} {
		if got := workRel(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A turn name that would lead its transcript (or a reference script) out of its folder isn't
// played: the run is incomplete. An ordinary name is.
func TestTurnNameChecked(t *testing.T) {
	for name, ok := range map[string]bool{"follow-up": true, "../../escape": false, "a/b": false, "..": false} {
		spec := testSpec(t, "x/turnname")
		sess := &fakeSess{}
		res := runFake(t, spec, Hooks{Drive: func(h Handle) {
			h.Start("Do the task.", nil, nil)
			h.Turn("say", name, "more")
		}, Judge: passIfReplies}, sess)
		bad := strings.Contains(res.Record.Incomplete, "turn name")
		if bad == ok || (!ok && sess.turns != 1) {
			t.Errorf("%q: incomplete %q, %d turns played", name, res.Record.Incomplete, sess.turns)
		}
	}
}
