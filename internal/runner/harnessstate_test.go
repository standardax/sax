package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// agyInstance is a sandbox whose agy plays one recorded turn and leaves agy's state where agy
// keeps it: in the sandbox's home and, as a bind mount would, in the run's home.
type agyInstance struct {
	*fakeInstance
	t      *testing.T
	runDir string
	secret string
}

func (a *agyInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) == 2 && argv[0] == "agy" && argv[1] == "--version" {
		return sandbox.ExecResult{Stdout: []byte("1.5.24\n")}, nil
	}
	if argv[0] != "agy" {
		return a.fakeInstance.Exec(ctx, argv, opt)
	}
	stream, err := os.ReadFile("../harness/agy/testdata/write_run.jsonl")
	if err != nil {
		a.t.Fatal(err)
	}
	opt.Stdout.Write(stream)
	db := "SQLite format 3\x00" + a.secret // a binary store holding a real value
	a.mu.Lock()
	a.files["/home/agent/.gemini/antigravity-cli/conversations/c.db"] = db
	a.files["/home/agent/.gemini/antigravity-cli/cli.log"] = "log\n"
	a.files["/home/agent/.gemini/config/config.json"] = "{}\n"
	a.files["/work/hello.txt"] = "hi\n"
	a.mu.Unlock()
	state := filepath.Join(a.runDir, "home", ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(state, 0o755); err != nil {
		a.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "c.db"), []byte(db), 0o644); err != nil {
		a.t.Fatal(err)
	}
	return sandbox.ExecResult{}, nil
}

// agy's own state (binary conversations that redaction can't clean) is never in the home
// snapshot or the run folder; its transcript is, redacted, and its turn is priced and noted.
func TestAgyStateLeftOutOfTheRunFolder(t *testing.T) {
	const secret = "whsec_agystateheld_0123456789"
	spec := testSpec(t, "x/agy")
	t.Setenv("GEMINI_API_KEY", "AIza"+strings.Repeat("g", 35))
	t.Setenv("SAX_TEST_AGY_SECRET", secret)
	spec.Harness, spec.KeyEnv, spec.Model = "agy", "GEMINI_API_KEY", "gemini-4-neon-low"
	spec.Credentials = []CredentialSpec{{Name: "hook", Flow: FlowSigning, Secrets: map[string]string{"s": "SAX_TEST_AGY_SECRET"}}}
	prices := filepath.Join(t.TempDir(), "prices.json")
	if err := os.WriteFile(prices, []byte(`{"gemini-4-neon-low": {"input": 3, "cached_input": 0.15, "output": 15}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	spec.PricesFile = prices
	inst := &agyInstance{fakeInstance: &fakeInstance{files: map[string]string{"/home/agent/.profile": "x\n"}, proxy: map[string][]byte{}},
		t: t, runDir: spec.RunDir, secret: secret}
	b := &fakeBackend{name: "fake-agy", inst: nil}
	sandbox.Register(&agyBackend{fakeBackend: b, inst: inst})
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	spec.Sandbox = b.name

	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Incomplete != "" || len(r.Turns) != 1 || !strings.Contains(r.Turns[0].Reply, "Created [hello.txt]") {
		t.Fatalf("incomplete %q turns %+v", r.Incomplete, r.Turns)
	}
	if r.Harness.Version != "1.5.24" || r.Harness.Model != "gemini-4-neon-low" || r.CostUSD <= 0 {
		t.Fatalf("harness %+v cost %v", r.Harness, r.CostUSD)
	}
	if len(r.Commands) != 1 || len(r.Edits) != 1 || r.Edits[0].Path != "hello.txt" {
		t.Fatalf("commands %+v edits %+v", r.Commands, r.Edits)
	}
	for _, p := range []string{"snap/home/.gemini/antigravity-cli", "home/.gemini/antigravity-cli"} {
		if _, err := os.Stat(filepath.Join(spec.RunDir, p)); !os.IsNotExist(err) {
			t.Errorf("%s is in the run folder: %v", p, err)
		}
	}
	for _, p := range []string{"snap/home/.gemini/config/config.json", "snap/home/.profile", "turns/1-start.jsonl"} {
		if _, err := os.Stat(filepath.Join(spec.RunDir, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if len(res.Unredacted) != 0 {
		t.Errorf("unredacted %v", res.Unredacted)
	}
	// The turn's tokens are its Usage, not a note.
	if u := r.Turns[0].Usage; u == nil || *u != (rec.Usage{Input: 28559, Cached: 14771, Output: 314, Reasoning: 158}) {
		t.Errorf("usage %+v", u)
	}
	notes := strings.Join(res.Verdict.Notes, "\n")
	if strings.Contains(notes, " tokens") || strings.Contains(notes, "no price") || strings.Contains(notes, "binary") {
		t.Errorf("notes %s", notes)
	}
}

// agyBackend is fakeBackend starting an agyInstance.
type agyBackend struct {
	*fakeBackend
	inst *agyInstance
}

func (b *agyBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spec = s
	return b.inst, nil
}

func TestStatePath(t *testing.T) {
	if p, ok := statePath("/h", ".gemini/antigravity-cli"); !ok || p != filepath.Join("/h", ".gemini", "antigravity-cli") {
		t.Fatalf("%q %v", p, ok)
	}
	for _, bad := range []string{"", ".", "..", "../x", "/etc", "a/../.."} {
		if _, ok := statePath("/h", bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}
