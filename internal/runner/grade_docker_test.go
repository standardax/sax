//go:build docker

// go test -tags docker -run TestPrepareInstallsReachGradeDocker ./internal/runner (needs the agent
// image and the proxy base image, make -C images)

package runner

import (
	"context"
	"os"
	"os/exec"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A tool Prepare installs in the agent's ~/.local/bin, on the PATH World.Env gives, is found by
// the reference script (sax-ref still first) and by Grade's commands (sax-check still first), as
// a suite installing uv or a runtime in Prepare needs.
func TestPrepareInstallsReachGradeDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:3"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	spec := testSpec(t, "x/tool")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/toolref"
	spec.RenderEnv = func(TemplateContext) (map[string]string, error) {
		return map[string]string{"PATH": "/home/agent/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}, nil
	}
	spec.Prepare = [][]string{{"sh", "-c", `mkdir -p "$HOME/.local/bin" && printf '#!/bin/sh\necho tool-ok\n' > "$HOME/.local/bin/sax-tool-probe" && chmod +x "$HOME/.local/bin/sax-tool-probe"`}}
	hooks := Hooks{
		Drive: startOnly,
		Grade: func(h GradeHandle) {
			h.Run("tool", ExecSpec{Argv: []string{"sh", "-c", `sax-check found ok "$(sax-tool-probe)"; echo "$PATH"`}})
		},
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run { return passIfReplies(ctx, r, j) },
	}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Incomplete != "" {
		t.Fatal(r.Incomplete)
	}
	if len(r.Turns) != 1 || r.Turns[0].Reply != "tool-ok" {
		t.Fatalf("the reference script didn't find the tool: %+v", r.Turns)
	}
	g := r.Graded["tool"]
	if g.ExitCode != 0 || len(g.Checks) != 1 || !g.Checks[0].OK || g.Checks[0].Detail != "tool-ok" {
		t.Fatalf("Grade didn't find the tool: %+v", g)
	}
	if want := "/opt/sax/bin:/home/agent/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n"; g.Stdout != want {
		t.Fatalf("Grade's PATH %q, want %q", g.Stdout, want)
	}
}
