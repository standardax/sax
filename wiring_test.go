package sax

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

// World.Env's values are templated like a wording: in the sandbox, in offline Exec, and checked
// by validate.
func TestWorldEnvIsTemplated(t *testing.T) {
	api := Credential{Name: "api", AgentEnv: map[string]string{"key": "API_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	w := World{Credentials: []Credential{api}, Env: map[string]string{
		"TAG": "run-{{runid}}", "KEY_VAR": `{{env "api"}}`, "PLAIN": "a {b} c"}}
	env, err := renderEnv(w, "r123", nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["TAG"] != "run-r123" || env["KEY_VAR"] != "API_KEY" || env["PLAIN"] != "a {b} c" {
		t.Fatalf("%v", env)
	}

	dir := t.TempDir()
	r := &rec.Record{RunID: "r456", Workspace: "work"}
	if err := os.MkdirAll(filepath.Join(dir, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	l, specs := fakeOffline()
	rr := newRecord(r, dir, nil)
	cfg := offlineConfig(nil, Case{ID: "x/env", World: w}, dir, dir, "img", r)
	cfg.Launcher = l
	off := runner.NewOffline(context.Background(), cfg)
	installExec(rr, off.Exec)
	rr.Exec([]string{"env"})
	if len(*specs) != 1 || (*specs)[0].Env["TAG"] != "run-r456" {
		t.Fatalf("offline Exec's env: %+v", *specs)
	}

	bad := Case{ID: "x/bad", World: World{Env: map[string]string{"DB": `{{service "db"}}`, "X": "{{.missing"}}}
	if f := worldFindings(bad); len(f) != 1 || !strings.Contains(f[0], "World.Env") {
		t.Fatalf("findings %q", f)
	}
}

// fakeOffline stands in for the offline container, recording each spec it was asked to run.
func fakeOffline() (*runner.Launcher, *[]runner.OfflineSpec) {
	var specs []runner.OfflineSpec
	return &runner.Launcher{Offline: func(ctx context.Context, spec runner.OfflineSpec) (runner.ExecOutput, error) {
		specs = append(specs, spec)
		return runner.ExecOutput{}, nil
	}}, &specs
}

// Record.Exec in a run reaches the runner's offline Exec, whose failures are the run's notes.
func TestRecordExecNotes(t *testing.T) {
	r := &rec.Record{RunID: "r1"} // no workspace snapshot: Exec can't run
	rr := newRecord(r, t.TempDir(), nil)
	l, specs := fakeOffline()
	cfg := offlineConfig(nil, Case{ID: "x/notes"}, rr.dir, rr.dir, "img", r)
	cfg.Launcher = l
	off := runner.NewOffline(context.Background(), cfg)
	installExec(rr, off.Exec)
	if res := rr.Exec([]string{"true"}); res.ExitCode != -1 || !strings.Contains(res.Stderr, "no workspace snapshot") || len(*specs) != 0 {
		t.Fatalf("%+v", res)
	}
	notes := strings.Join(rr.takeNotes(), "\n")
	if !strings.Contains(notes, "Exec `true`: the run has no workspace snapshot") {
		t.Fatalf("notes %s", notes)
	}
}
