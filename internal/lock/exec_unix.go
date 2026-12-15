//go:build unix

package lock

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// setGroup starts the hook in a process group of its own, so killGroup reaches what it started.
func setGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// termGroup asks the hook's process group to end (SIGTERM).
func termGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}

// killGroup kills the hook and its process group.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
	}
}

// ownedFile refuses a hook another user owns (root's aside: a system-installed hook).
func ownedFile(_ string, fi os.FileInfo) error {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() && st.Uid != 0 {
		return errors.New("the lock hook belongs to another user")
	}
	return nil
}
