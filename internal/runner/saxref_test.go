package runner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/sandbox"
)

// sax-ref run runs a command and records it, sax-ref wrote records a file the turn wrote, and
// sax-ref mcp calls a server's tool over its relay's stdio, as the agent's client would.
func TestSaxRefHelper(t *testing.T) {
	for _, tool := range []string{"sh", "jq", "mkfifo"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	d := t.TempDir()
	script := filepath.Join(d, "sax-ref")
	server := filepath.Join(d, "server.sh")
	os.WriteFile(script, []byte(saxRefScript), 0o700)
	os.WriteFile(server, []byte(`#!/bin/sh
while IFS= read -r l; do
  id=$(printf '%s' "$l" | jq -r '.id // empty')
  case $(printf '%s' "$l" | jq -r '.method') in
  initialize) printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{}}}\n' "$id" ;;
  tools/call) printf '{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"added %s"}],"isError":false}}\n' "$id" "$(printf '%s' "$l" | jq -r '.params.arguments.title')" ;;
  esac
done
`), 0o700)
	ctxJSON, _ := json.Marshal(map[string]any{"mcp": []refServer{{Name: "notes", Argv: []string{"sh", server}}}})
	os.WriteFile(filepath.Join(d, "context.json"), ctxJSON, 0o600)
	run := func(args ...string) (string, int) {
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		cmd.Env = append(os.Environ(), "SAX_REF_DIR="+d)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), code
	}
	if out, code := run("run", "sh", "-c", "echo total 3; exit 4"); out != "total 3\n" || code != 4 {
		t.Errorf("run: %q exit %d", out, code)
	}
	b, _ := os.ReadFile(filepath.Join(d, "runs.jsonl"))
	var rr refRun
	if json.Unmarshal(b, &rr) != nil || strings.Join(rr.Argv, " ") != "sh -c echo total 3; exit 4" || rr.Exit != 4 || rr.Output != "total 3\n" {
		t.Errorf("runs.jsonl: %s", b)
	}
	if _, code := run("wrote", "report.py"); code != 0 {
		t.Errorf("wrote exit %d", code)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "wrote")); string(b) != "report.py\n" {
		t.Errorf("wrote: %q", b)
	}
	if out, code := run("mcp", "notes", "add_note", `{"title":"Launch"}`); code != 0 || !strings.Contains(out, "added Launch") {
		t.Errorf("mcp: %q exit %d", out, code)
	}
	if _, code := run("mcp", "nowhere", "x"); code != 2 {
		t.Errorf("mcp to an unknown server: exit %d", code)
	}
	// A server that exits without answering fails the call at once, never hangs.
	quitter := filepath.Join(d, "quit.sh")
	os.WriteFile(quitter, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	ctxJSON, _ = json.Marshal(map[string]any{"mcp": []refServer{{Name: "gone", Argv: []string{"sh", quitter}}}})
	os.WriteFile(filepath.Join(d, "context.json"), ctxJSON, 0o600)
	start := time.Now()
	if out, code := run("mcp", "gone", "x"); code != 1 || !strings.Contains(out, "didn't answer initialize") || time.Since(start) > 10*time.Second {
		t.Errorf("a server that exited: %q exit %d after %v", out, code, time.Since(start))
	}
}

// A reference run keeps what sax-ref run ran as top-level commands (so a deliverable's check finds
// them) and what sax-ref wrote named as edits; the no-op agent answers every turn and runs nothing.
func TestReferenceEventsAndNoop(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{"/work/README.md": "start\n", "/home/agent/.profile": "x\n"},
		proxy: map[string][]byte{proxy.PassedFile: []byte(`[]`)},
		refFiles: map[string]string{
			"/opt/sax/runs.jsonl": `{"argv":["python","report.py"],"exit":0,"output":"total 3\n"}` + "\n",
			"/opt/sax/wrote":      "report.py\nREADME.md\n",
		}}
	b := &fakeBackend{name: "fake-ref", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true}, inst: inst}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	suite := t.TempDir()
	os.MkdirAll(filepath.Join(suite, "ref"), 0o755)
	os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755)
	spec := testSpec(t, "x/ref")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", b.name
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	var found bool
	for _, c := range r.Commands {
		found = found || c.TopLevel && c.Line == "python report.py" && c.Output == "total 3\n"
	}
	if !found {
		t.Errorf("commands %+v", r.Commands)
	}
	ops := map[string]string{}
	for _, e := range r.Edits {
		ops[e.Path] = e.Op
	}
	if ops["report.py"] != "create" || ops["README.md"] != "modify" {
		t.Errorf("edits %+v", r.Edits)
	}

	inst2 := &fakeInstance{files: map[string]string{"/work/README.md": "start\n", "/home/agent/.profile": "x\n"}, proxy: map[string][]byte{proxy.PassedFile: []byte(`[]`)}}
	b.inst = inst2
	spec = testSpec(t, "x/noop")
	spec.SuiteDir, spec.Reference, spec.Noop, spec.Sandbox = suite, true, true, b.name
	res, err = Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Record; r.Harness.Name != NoopHarness || len(r.Turns) != 1 || r.Turns[0].Reply != NoopReply || len(r.Commands) != 0 {
		t.Errorf("no-op run: harness %q turns %+v commands %+v", r.Harness.Name, r.Turns, r.Commands)
	}
	for _, argv := range inst2.execs {
		if argv[0] == "bash" {
			t.Errorf("the no-op agent ran %v", argv)
		}
	}
}
