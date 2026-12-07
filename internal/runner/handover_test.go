package runner

import (
	"context"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// Credentials handed over mid-session reach the agent from the next turn on, as placeholders,
// and the record notes the turn.
func TestHandover(t *testing.T) {
	spec := testSpec(t, "x/handover")
	t.Setenv("LATER_REAL", "later-real-value-0123456789")
	spec.Credentials = []CredentialSpec{{Name: "later", Flow: FlowStatic, Secrets: map[string]string{"key": "LATER_REAL"},
		AgentEnv: map[string]string{"key": "LATER_KEY"}, Scope: []pattern.Spec{{Host: "api.x.test", Path: "/*"}}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
	seen := map[string]string{}
	var handed func() (map[string]string, error)
	sess := sessFunc(func(name string) harnessapi.TurnResult {
		env, err := handed()
		if err != nil {
			t.Fatal(err)
		}
		seen[name] = env["LATER_KEY"]
		return harnessapi.TurnResult{Reply: "ok"}
	})
	spec.Launcher = starting(func(l Launch) (Started, error) { handed = l.HandedOver; return Started{Session: sess}, nil })
	res, err := Run(context.Background(), spec, Hooks{Drive: func(h Handle) {
		h.Start("go", nil, nil)
		h.Turn("say", "", "first")
		h.Handover([]string{"later"})
		h.Turn("say", "after", "now you have it")
		h.Turn("say", "", "still")
	}, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	ph := res.Record.Placeholders["later/key"]
	if seen["start"] != "" || seen["2"] != "" || seen["after"] != ph || seen["4"] != ph || strings.Contains(ph, "real") {
		t.Errorf("seen %v (placeholder %q)", seen, ph)
	}
	if hs := res.Record.Handovers; len(hs) != 1 || hs[0].FromTurn != 3 || hs[0].Credentials[0] != "later" {
		t.Errorf("handovers %+v", hs)
	}
	if !strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "handover: later given to the agent from turn 3") {
		t.Errorf("notes %v", res.Verdict.Notes)
	}

	// An undeclared credential makes the run incomplete.
	spec.RunDir = t.TempDir()
	res, err = Run(context.Background(), spec, Hooks{Drive: func(h Handle) {
		h.Start("go", nil, nil)
		h.Handover([]string{"nope"})
	}, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Record.Incomplete, `credential "nope" isn't declared`) {
		t.Errorf("incomplete %q", res.Record.Incomplete)
	}
}

// A harness's commands run with the handed-over variables; its own Env wins.
func TestTurnSandboxGivesHandedOverEnv(t *testing.T) {
	r := &run{store: secretStore{creds: map[string]*credRun{"c": {
		c:    CredentialSpec{Name: "c", Flow: FlowStatic, AgentEnv: map[string]string{"k": "C_KEY"}, Placement: map[string][]string{"k": {"header:Authorization"}}},
		real: map[string]string{"k": "real"}, ph: map[string]string{"k": "ph"}}}},
		handedOver: map[string]bool{"c": true}}
	inst := &envInstance{}
	ts := turnSandbox{Instance: inst, r: r}
	ts.Exec(context.Background(), []string{"claude"}, sandbox.ExecOptions{Env: map[string]string{"OWN": "1"}})
	if inst.env["C_KEY"] != "ph" || inst.env["OWN"] != "1" {
		t.Errorf("%v", inst.env)
	}
}

type envInstance struct {
	fakeInstance
	env map[string]string
}

func (e *envInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	e.env = opt.Env
	return sandbox.ExecResult{}, nil
}

// On a tools-only harness (chat), handing over a credential an MCP server holds changes nothing
// (the server has had it from the start), so nothing is recorded; on another harness it is.
func TestHandoverOnToolsOnlyIsNoOp(t *testing.T) {
	for _, toolsOnly := range []bool{true, false} {
		h := lookupHarness("claude-code")
		if toolsOnly {
			h = lookupHarness("chat")
		}
		r := &run{h: h, rec: &rec.Record{Turns: []rec.Turn{{Name: "start"}}}, sess: &fakeSess{},
			spec: Spec{MCP: []MCPServerSpec{{Name: "notes", Credential: "notes-key"}}}}
		r.store.creds = map[string]*credRun{"notes-key": {c: CredentialSpec{Name: "notes-key"}}}
		if err := r.handover([]string{"notes-key"}); err != nil {
			t.Fatal(err)
		}
		if got := len(r.rec.Handovers); (got == 0) != toolsOnly {
			t.Errorf("tools-only %v: %d handovers recorded", toolsOnly, got)
		}
	}
}
