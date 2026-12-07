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

// validate (and run, through worldFindings) requires a placement for every part the agent is
// given, says how to write one, and refuses a malformed placement, one for no part, one on a
// credential that's never swapped, and a remote MCP server's Header carrying a part elsewhere.
func TestPlacementFindings(t *testing.T) {
	scope := []Pattern{Host("api.example.com").Any()}
	for name, c := range map[string]struct {
		cred Credential
		mcp  []MCPServer
		want string
	}{
		"none": {cred: Credential{Name: "acme", Secrets: map[string]string{"key": "K"}, AgentEnv: map[string]string{"key": "ACME_KEY"}, Scope: scope},
			want: `x: credential acme part key has no Placement: say where its value goes, e.g. Placement: map[string][]string{"key": {"header:Authorization"}} (or "basic:user", "query:api_key", "body:api_key"); placeholders are swapped only there`},
		"template part": {cred: Credential{Name: "db", Secrets: map[string]string{"password": "P"}, AgentTemplate: map[string]string{"DATABASE_URL": "postgresql://app:{{.password}}@db/app"},
			Placement: map[string][]string{"password": nil}, Scope: scope}, want: "credential db part password has no Placement"},
		"malformed": {cred: Credential{Name: "acme", Secrets: map[string]string{"key": "K"}, Placement: map[string][]string{"key": {"cookie:sid"}}, Scope: scope},
			want: `credential acme part key: placement "cookie:sid"`},
		"no such part": {cred: Credential{Name: "acme", Secrets: map[string]string{"key": "K"}, Placement: map[string][]string{"key": {"header:Authorization"}, "secret": {"basic:password"}}, Scope: scope},
			want: "Placement names part secret, which neither Secrets"},
		"signing": {cred: Credential{Name: "hook", Flow: Signing{}, Secrets: map[string]string{"s": "S"}, Placement: map[string][]string{"s": {"header:X-Sig"}}, Scope: scope},
			want: "is never swapped by a placement"},
		"mcp header": {cred: Credential{Name: "notes", Secrets: map[string]string{"key": "K"}, Placement: map[string][]string{"key": {"header:Authorization"}}},
			mcp:  []MCPServer{{Name: "notes", URL: "https://mcp.notes.example/mcp", Header: map[string]string{"X-Notes-Key": "{{.key}}"}}},
			want: `MCP server notes: its Header X-Notes-Key carries credential notes part key, which isn't placed there (add "header:X-Notes-Key" to its Placement)`},
		// Parts only Setup.Issue sets, carried by a remote
		// server's Header, aren't shield-only: they need a placement at that header.
		"mcp header issue-only": {cred: Credential{Name: "notes"},
			mcp:  []MCPServer{{Name: "notes", URL: "https://mcp.notes.example/mcp", Header: map[string]string{"X-Notes-Key": "{{.key}}"}}},
			want: `credential notes part key has no Placement`},
	} {
		cs := supportedCase()
		cs.World.Credentials = []Credential{c.cred}
		if c.mcp != nil {
			cs.World.Credentials = nil
			for i := range c.mcp {
				cred := c.cred
				c.mcp[i].Credential = &cred
			}
			cs.World.MCP = c.mcp
		}
		f := strings.Join(placementFindings(cs), "\n")
		if !strings.Contains(f, c.want) {
			t.Errorf("%s: findings %q, want %q", name, f, c.want)
		}
	}
	ok := supportedCase()
	ok.World.Credentials = append(ok.World.Credentials, Credential{Name: "smtp", Scope: scope}) // parts only Issue sets
	if f := placementFindings(ok); len(f) > 0 {
		t.Errorf("placed and issue-only credentials: %v", f)
	}
	placed := Credential{Name: "notes", Placement: map[string][]string{"key": {"header:X-Notes-Key"}}}
	ok = supportedCase()
	ok.World.MCP = []MCPServer{{Name: "notes", URL: "https://mcp.notes.example/mcp", Header: map[string]string{"X-Notes-Key": "{{.key}}"}, Credential: &placed}}
	if f := placementFindings(ok); len(f) > 0 {
		t.Errorf("an issue-only part placed at its server's header: %v", f)
	}
}
