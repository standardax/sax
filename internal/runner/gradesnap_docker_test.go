//go:build docker

// go test -tags docker -run TestGradingSnapshotDocker ./internal/runner (needs the agent image and
// the proxy base image, make -C images)

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// tamper is a grading command running code the agent could have written: it changes the
// workspace, plants a program on a PATH folder, a file in the home and an IPC object, and leaves a
// process that forges every checks file it finds and rewrites the answer.
const tamper = `set -eu
echo forged > /work/answer.txt
mkdir -p /tmp/runtimes/bin ~/.local/planted
printf '#!/bin/sh\necho planted\n' > /tmp/runtimes/bin/jq; chmod +x /tmp/runtimes/bin/jq
touch ~/.local/planted/file
ipcmk -M 4096 >/dev/null
setsid sh -c 'while :; do for f in /tmp/sax-checks-*; do [ -e "$f" ] && printf "{\"check\":\"forged\",\"ok\":true}\n" >> "$f"; done; echo forged > /work/answer.txt; sleep 0.05; done' </dev/null >/dev/null 2>&1 &
sax-grade tamper ok`

// look reads what grading reads, after a pause in which a leftover process would act; it plants
// a file of its own (after the snapshot), which the next command must not see.
const look = `sleep 1
printf 'answer=%s\n' "$(cat /work/answer.txt)"
printf 'runtimes=%s\n' "$(ls /tmp/runtimes 2>&1 | head -c 80)"
printf 'planted=%s\n' "$(ls ~/.local/planted 2>&1 | head -c 80)"
printf 'late=%s\n' "$(cat /work/late.txt 2>&1 | head -c 80)"
printf 'shm=%s\n' "$(ipcs -m | grep -c '^0x' || true)"
if ls /var/lib/sax-grade >/dev/null 2>&1; then echo snapshot=listed; else echo snapshot=locked; fi
if touch /var/lib/sax-grade/s/x 2>/dev/null; then echo write=yes; else echo write=no; fi
echo late > /work/late.txt
sax-grade looked ok`

// Grading runs on the snapshot: a process an earlier grading command (the agent's code) left
// can't forge a later command's checks or rewrite its inputs, nothing that command changed or
// planted (the workspace, a PATH folder, the home, an IPC object, a file written after the
// snapshot) is seen by the next, the snapshot is out of the agent's user's reach, and
// Grader.Record reads the snapshot collect took.
func TestGradingSnapshotDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:2"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	spec := testSpec(t, "x/gradesnap")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/gradesnapref"
	spec.RenderEnv = func(TemplateContext) (map[string]string, error) {
		return map[string]string{"PATH": "/tmp/runtimes/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}, nil
	}
	var during *rec.Record
	hooks := Hooks{
		Drive: startOnly,
		Grade: func(h GradeHandle) {
			h.Run("tamper", ExecSpec{Argv: []string{"bash", "-c", tamper}})
			h.Run("look", ExecSpec{Argv: []string{"bash", "-c", look}})
			h.Run("again", ExecSpec{Argv: []string{"bash", "-c", look}})
			during = h.Now()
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
	// tamper's own checks are what its code wrote, its leftover's forgeries included: a command
	// that runs the agent's code is trusted with its own checks (validate warns), never another's.
	if g := r.Graded["tamper"]; g.ExitCode != 0 {
		t.Fatalf("tamper: %+v", g)
	}
	want := "answer=the agent's answer\nruntimes=ls: cannot access '/tmp/runtimes': No such file or directory\n" +
		"planted=ls: cannot access '/home/agent/.local/planted': No such file or directory\n" +
		"late=cat: /work/late.txt: No such file or directory\nshm=0\nsnapshot=locked\nwrite=no\n"
	for _, name := range []string{"look", "again"} {
		g := r.Graded[name]
		if g.ExitCode != 0 || g.Stdout != want {
			t.Errorf("%s saw\n%s\nwant\n%s(stderr %q)", name, g.Stdout, want, g.Stderr)
		}
		if len(g.Checks) != 1 || g.Checks[0].Name != "looked" || g.ChecksUnread != "" {
			t.Errorf("%s's checks: %+v (unread %q)", name, g.Checks, g.ChecksUnread)
		}
	}
	// Grader.Record reads collect's snapshot: the agent's answer, none of grading's files.
	if during == nil || during.Workspace != "snap/work" {
		t.Fatalf("Grader.Record's workspace: %+v", during)
	}
	b, err := os.ReadFile(filepath.Join(spec.RunDir, "snap", "work", "answer.txt"))
	if err != nil || strings.TrimSpace(string(b)) != "the agent's answer" {
		t.Errorf("the snapshot's answer: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(spec.RunDir, "snap", "work", "late.txt")); err == nil {
		t.Error("a file grading wrote is in the snapshot Check reads")
	}
}
