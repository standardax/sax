//go:build unix

package saxcmd

import (
	"os"
	"os/exec"
	"syscall"
)

// ownProcessGroup puts the child in its own process group, out of reach of the terminal's Ctrl-C.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// interruptChild asks the child to stop: sax's Main tears its runs down on SIGTERM.
func interruptChild(p *os.Process) error { return p.Signal(syscall.SIGTERM) }
