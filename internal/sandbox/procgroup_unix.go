//go:build unix

package sandbox

import (
	"os/exec"
	"syscall"
	"time"
)

// ownGroup starts cmd in its own process group and has its cancellation kill the whole group: a
// docker CLI wrapper's child (or a test's fake docker's) would otherwise outlive the kill, keep
// the command's pipes open, and leave Wait waiting for it. WaitDelay is the backstop for a child
// that left the group: Wait closes the pipes and returns that long after the kill.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
}
