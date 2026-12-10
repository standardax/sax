//go:build docker

package sandbox

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"
)

// probeInst runs Exec as the agent and ExecRoot as root in a container made as the sandbox makes
// the agent's (root's init, every capability dropped, no-new-privileges; commands as agent).
type probeInst struct {
	Instance
	c string
}

func (p probeInst) run(user string, argv []string) (ExecResult, error) {
	cmd := exec.Command("docker", append([]string{"exec", "-u", user, "-w", "/", "-e", "PATH=" + SystemPath, p.c}, argv...)...)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code, err = ee.ExitCode(), nil
	}
	return ExecResult{Stdout: o.Bytes(), Stderr: e.Bytes(), ExitCode: code}, err
}
func (p probeInst) Exec(_ context.Context, argv []string, _ ExecOptions) (ExecResult, error) {
	return p.run("agent", argv)
}
func (p probeInst) ExecRoot(_ context.Context, argv []string, _ ExecOptions) (ExecResult, error) {
	return p.run("root", argv)
}

func (p probeInst) sh(t *testing.T, script string) string {
	t.Helper()
	res, err := p.run("agent", []string{"/bin/bash", "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(res.Stdout) + string(res.Stderr))
}

// A security probe, kept: the snapshot step leaves the live tree as the
// agent left it (a 0200 file stays 0200 for the first command), saves the agent's symlinks in the
// shared folders, and the restore takes away the extended attributes an earlier command set on a
// folder it keeps (the home) and on a file it rewrites in place; nothing an earlier command
// planted, nor its IPC objects, reaches the next; and a step refuses to run beside a process of
// the agent's user.
func TestGradeSnapshotLeaks(t *testing.T) {
	requireImages(t)
	ctx := context.Background()
	name := "grade-snapshot-probe-" + newID()
	if out, err := exec.Command("docker", "run", "-d", "--name", name, "--user", "0:0", "--init", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", testImage(), "/bin/sleep", "infinity").CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	in := probeInst{c: name}

	// What the agent leaves at the end of its session.
	in.sh(t, `set -e; echo secret > ~/wo; chmod 0200 ~/wo; ln -s /etc/hostname /tmp/agentlink; echo a > ~/f; echo w > /work/answer`)
	if err := SnapshotForGrading(ctx, in); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if got := in.sh(t, `stat -c %a ~/wo; readlink /tmp/agentlink || echo missing`); got != "200\n/etc/hostname" {
		t.Errorf("the first command sees %q, want the agent's 0200 file and its link", got)
	}

	// The first grading command (the agent's code) leaves state for the next one.
	in.sh(t, `set -e; python3 -c 'import os; os.setxattr(os.path.expanduser("~"), "user.msg", b"from-command-1"); os.setxattr("/work", "user.msg", b"w")'
echo planted > ~/planted; echo forged > /work/answer; chmod 0777 ~; rm /tmp/agentlink; ipcmk -M 4096 >/dev/null`)
	if err := RestoreForGrading(ctx, in); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if err := ClearAgentIPC(ctx, in); err != nil {
		t.Fatalf("ipc: %v", err)
	}
	got := in.sh(t, `cat ~/planted 2>/dev/null || echo no-planted
python3 -c 'import os; print(os.listxattr(os.path.expanduser("~")), os.listxattr("/work"))'
readlink /tmp/agentlink || echo missing
stat -c %a ~/wo; stat -c %a ~
cat /work/answer
ipcs -m | grep -c '^0x' || true`)
	want := "no-planted\n[] []\n/etc/hostname\n200\n755\nw\n0"
	if got != want {
		t.Errorf("the second command sees\n%s\nwant\n%s", got, want)
	}
	// The snapshot is out of the agent's reach between steps.
	if got := in.sh(t, `ls /var/lib/sax-grade >/dev/null 2>&1 && echo listed || echo unlisted; touch /var/lib/sax-grade/x 2>/dev/null && echo wrote || echo refused`); got != "unlisted\nrefused" {
		t.Errorf("the agent reaches the snapshot: %q", got)
	}
	// A step refuses to run beside a process of the agent's user.
	in.sh(t, `setsid sleep 300 </dev/null >/dev/null 2>&1 &`)
	if err := RestoreForGrading(ctx, in); err == nil || !strings.Contains(err.Error(), "a process of the agent's user is running") {
		t.Errorf("a restore beside the agent's process: %v", err)
	}
}
