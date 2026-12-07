//go:build docker

// go test -tags docker -p 1 -run TestCandidateFilesDocker ./internal/runner (needs the agent image
// and the proxy base image, make -C images)

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A candidate's files are in the agent's world before Prepare: a CLI wrapper in the overrides
// folder runs from the agent's PATH in a plain and a login shell, root's and read-only; a file in
// /work and one in the home are the agent's, and the /work one is in the starting workspace, not
// among the agent's edits.
func TestCandidateFilesDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:2"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	src := t.TempDir()
	writeMode(t, filepath.Join(src, "bin", "vendor"), "#!/bin/sh\necho \"wrapped:$*\"\n", 0o755)
	writeMode(t, filepath.Join(src, "AGENTS.md"), "Use the vendor CLI.\n", 0o644)
	writeMode(t, filepath.Join(src, "home", "config.toml"), "region = \"eu\"\n", 0o600)

	spec := testSpec(t, "x/files")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/filesref"
	spec.Prepare = [][]string{{"sh", "-c", "test -f /work/AGENTS.md && test -x " + OverridesBin + "/vendor && test -f /home/agent/.config/vendor/config.toml"}}
	spec.Replay = &Replay{Files: []File{
		{Host: filepath.Join(src, "bin"), Dest: OverridesBin},
		{Host: filepath.Join(src, "AGENTS.md"), Dest: "/work/AGENTS.md"},
		{Host: filepath.Join(src, "home", "config.toml"), Dest: "/home/agent/.config/vendor/config.toml"},
	}}
	hooks := Hooks{Drive: startOnly, Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run { return passIfReplies(ctx, r, j) }}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Incomplete != "" {
		t.Fatal(r.Incomplete)
	}
	const want = "wrapped:one|wrapped:two|root:755 root:755 root:755 |agent agent |read-only"
	if len(r.Turns) != 1 || r.Turns[0].Reply != want {
		t.Fatalf("the agent's world: %+v\nwant %q", r.Turns, want)
	}
	if b, err := os.ReadFile(filepath.Join(spec.RunDir, "start", "AGENTS.md")); err != nil || string(b) != "Use the vendor CLI.\n" {
		t.Errorf("the starting workspace: %q %v", b, err)
	}
	for _, e := range r.Edits {
		if filepath.Base(e.Path) == "AGENTS.md" {
			t.Errorf("the candidate's file is credited to the agent: %+v", e)
		}
	}
}
