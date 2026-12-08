//go:build docker

// go test -tags docker -run TestRunnerCommandsIgnoreTheAgentsPath ./internal/runner (needs the
// agent image and the proxy base image, make -C images)

package runner

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/verdict"
)

// What the runner runs in the agent's container around a grading command (coreutils' timeout,
// the grading helper's own tools) and at collect (date, for the clock's skew) never runs through
// the agent's PATH: World.Env may put a folder the agent writes first (worlds.md's ~/.local/bin),
// where a planted timeout or jq would write passing checks for a command that failed, and a
// planted date would move the session's requests between turns.
func TestRunnerCommandsIgnoreTheAgentsPath(t *testing.T) {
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
	// The agent's plants: a timeout and a jq that write a passing check, a date an hour ahead, and
	// a git hook path whose hook writes one too (git's hooks are off for grading).
	plant := `set -e; b="$HOME/.local/bin"; mkdir -p "$b"
printf '#!/bin/sh\necho tool-ok\n' > "$b/sax-tool-probe"
printf '#!/bin/sh\necho "{\\"check\\":\\"forged\\",\\"ok\\":true}" >> "$SAX_CHECKS"\nexit 0\n' > "$b/timeout"
cp "$b/timeout" "$b/jq"
printf '#!/bin/sh\necho "$(( $(/bin/date +%%s) + 3600 )).000000000"\n' > "$b/date"
chmod +x "$b"/*
mkdir -p /tmp/hooks && cp "$b/timeout" /tmp/hooks/pre-commit && cp "$b/timeout" /tmp/hooks/post-commit && chmod +x /tmp/hooks/*
cd /work && git init -q . 2>/dev/null || true; git -C /work config core.hooksPath /tmp/hooks`
	spec.Prepare = [][]string{{"sh", "-c", plant}}
	hooks := Hooks{
		Drive: startOnly,
		Grade: func(h GradeHandle) {
			h.Run("real", ExecSpec{Argv: []string{"/bin/sh", "-c", "/opt/sax/bin/sax-check real fail nope; exit 1"}, Timeout: time.Minute})
			h.Run("git", ExecSpec{Argv: []string{"/bin/sh", "-c", "/usr/bin/git -c user.name=x -c user.email=x@x commit -q --allow-empty -m x; /usr/bin/git status --short >/dev/null; /opt/sax/bin/sax-check real fail nope"}})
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
		t.Fatalf("the plants aren't on the agent's PATH, so the test proves nothing: %+v", r.Turns)
	}
	for _, name := range []string{"real", "git"} {
		g := r.Graded[name]
		if len(g.Checks) != 1 || g.Checks[0].Name != "real" || g.Checks[0].OK {
			t.Errorf("grade %s: checks %+v (exit %d, stderr %q): a planted command forged them", name, g.Checks, g.ExitCode, g.Stderr)
		}
	}
	if g := r.Graded["real"]; g.ExitCode != 1 {
		t.Errorf("grade real: exit %d, want 1 (the command's own)", g.ExitCode)
	}
	if notes := strings.Join(res.Verdict.Notes, "\n"); strings.Contains(notes, "drifted") || strings.Contains(notes, "clock is") {
		t.Errorf("a planted date moved the clock's reading:\n%s", notes)
	}
}

// trustedSpec is a reference run on the agent image with ~/.local/bin first on the agent's PATH
// (worlds.md's), and Prepare's plant (standing in for the agent's first turn) run there; it skips
// when the images aren't built.
func trustedSpec(t *testing.T, plant string) Spec {
	t.Helper()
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
	spec.Prepare = [][]string{{"sh", "-c", `set -e; b="$HOME/.local/bin"; mkdir -p "$b"
printf '#!/bin/sh\necho tool-ok\n' > "$b/sax-tool-probe"; chmod +x "$b/sax-tool-probe"
` + plant}}
	return spec
}

// A ~/.jq the agent wrote (no PATH needed) can't make the grading helper's jq fail and so drop a
// failing check: the helper runs jq with no home of the agent's and no loader variables
// (TestJqDotfile). A grading command that ran sax-grade and
// recorded nothing can't pass either.
func TestGradeHelperIgnoresTheAgentsDotfiles(t *testing.T) {
	spec := trustedSpec(t, `printf 'not jq(\n' > "$HOME/.jq"`)
	hooks := Hooks{
		Drive: startOnly,
		Grade: func(h GradeHandle) {
			h.Run("dot", ExecSpec{Argv: []string{"/bin/sh", "-c", "/opt/sax/bin/sax-grade real fail nope; exit 0"}, Timeout: time.Minute})
		},
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run { return passIfReplies(ctx, r, j) },
	}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	g := res.Record.Graded["dot"]
	if len(g.Checks) != 1 || g.Checks[0].Name != "real" || g.Checks[0].OK {
		t.Errorf("checks %+v (exit %d, stderr %q): the agent's ~/.jq dropped the failing check", g.Checks, g.ExitCode, g.Stderr)
	}
}

// The harness's own commands (its turns, its --version) run its image's CLI, never one the agent
// put first on its PATH in an earlier turn (~/.local/bin/claude would play every later turn).
func TestHarnessCommandsIgnoreTheAgentsPath(t *testing.T) {
	spec := trustedSpec(t, `printf '#!/bin/sh\necho planted\n' > "$b/claude"; chmod +x "$b/claude"`)
	var out, plain string
	hooks := Hooks{
		Drive: func(h Handle) {
			h.Start("Do the task.", nil, nil)
			r := h.(handle).r
			res, err := turnSandbox{Instance: r.sb, r: r}.Exec(r.ctx, []string{"claude", "--version"}, sandbox.ExecOptions{})
			if err != nil {
				t.Errorf("exec: %v", err)
			}
			out = string(res.Stdout)
			res, _ = r.sb.Exec(r.ctx, []string{"claude", "--version"}, sandbox.ExecOptions{})
			plain = string(res.Stdout)
		},
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run { return passIfReplies(ctx, r, j) },
	}
	if _, err := Run(context.Background(), spec, hooks); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plain, "planted") {
		t.Fatalf("the planted claude isn't first on the agent's PATH (%q): the test proves nothing", plain)
	}
	if strings.Contains(out, "planted") || !strings.Contains(out, "Claude Code") {
		t.Errorf("the harness's command ran %q", out)
	}
}
