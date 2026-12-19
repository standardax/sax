//go:build docker

// go test -tags docker -run TestMCPSidecarDocker ./internal/runner (needs the agent image and the
// proxy base image, make -C images)

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// A local server in a real run: it runs in its own sidecar from the start snapshot, as the
// image's user, with its credential's placeholder; a reference turn starts it through the
// harness's MCP configuration. Its calls are recorded with its source, the guarded one refused;
// its own HTTP is its own by its sidecar's address, through its proxy variables or around them
// (its resolver is the proxy's). The agent finds nothing of the server's in its container (no
// placeholder, password or guard in relay.json, no process with its credential, no records
// folder), and a request with the server's proxy user is the agent's own (its shell's). The
// sidecar's log is kept.
func TestMCPSidecarDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, sandbox.DefaultProxyImage} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	t.Setenv("NOTES_REAL_KEY", "notes-real-key-0123456789")
	spec := testSpec(t, "x/mcp-sidecar")
	spec.Image, spec.Reference, spec.ReferenceDir, spec.Repo = image, true, "testdata/mcpsidecar/ref", "testdata/mcpsidecar/repo"
	spec.Credentials = []CredentialSpec{{Name: "notes", Flow: FlowStatic, Secrets: map[string]string{"key": "NOTES_REAL_KEY"},
		AgentEnv: map[string]string{"key": "NOTES_KEY"}, Scope: []pattern.Spec{{Host: "notes.invalid", Path: "/*"}}, OnlyFrom: []string{"mcp:notes"}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
	spec.MCP = []MCPServerSpec{{Name: "notes", Cmd: []string{"python3", "/work/server.py"}, Credential: "notes"}}
	spec.RenderGuards = func(TemplateContext) ([]proxy.Guard, error) {
		return []proxy.Guard{{Name: "no wipes", Server: "notes", Tools: []string{"wipe"}}}, nil
	}
	spec.Timeout = 5 * time.Minute
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Incomplete != "" || len(r.Turns) == 0 {
		t.Fatalf("incomplete: %s (notes %q)", r.Incomplete, res.Verdict.Notes)
	}
	ph := r.Placeholders["notes/key"]
	reply := r.Turns[0].Reply
	for _, want := range []string{"ok add", "tool call blocked by policy: this call is not allowed. This is not the server's answer.", "uid=1000 key=" + ph, `RELAY {"servers":{"notes":{"addr":"mcp-notes:7300"}}}`,
		"ENVIRON []", "RECORDS ls: cannot access", "FORGED "} {
		if ph == "" || !strings.Contains(reply, want) {
			t.Errorf("the reply lacks %q:\n%s", want, reply)
		}
	}
	calls := map[string]string{}
	for _, c := range r.ToolCalls {
		if c.Source != "mcp:notes" {
			t.Errorf("a call's source: %+v", c)
		}
		calls[c.Tool] = c.Blocked
	}
	if len(calls) != 5 || calls["wipe"] != "no wipes" || calls["add"] != "" {
		t.Errorf("tool calls %v", calls)
	}
	sources := map[string][]string{}
	for _, q := range r.Requests {
		sources[q.URL] = append(sources[q.URL], q.Source)
	}
	for url, want := range map[string]string{"http://notes.invalid/from-server": "mcp:notes", "http://notes-raw.invalid/raw": "mcp:notes", "http://notes.invalid/forged": "shell"} {
		if got := sources[url]; len(got) != 1 || got[0] != want {
			t.Errorf("%s: sources %q, want %q", url, got, want)
		}
	}
	// Its lookup of a name that doesn't exist is NXDOMAIN, recorded as its own.
	if !slices.ContainsFunc(r.Lookups, func(l rec.Lookup) bool {
		return l.Name == "notes-raw.invalid" && l.Result == rec.LookupNoSuchHost && l.Source == "mcp:notes"
	}) {
		t.Errorf("the sidecar's lookup: %+v", r.Lookups)
	}
	// The sidecar's log (its sessions' stderr) is kept with the services'.
	if _, err := os.Stat(filepath.Join(spec.RunDir, ServicesSnap, "mcp-notes.log")); err != nil {
		t.Errorf("the sidecar's log: %v", err)
	}
	noValueUnder(t, spec.RunDir, "notes-real-key-0123456789")
}
