//go:build !unix

package saxcmd

import (
	"os"
	"os/exec"
)

func ownProcessGroup(*exec.Cmd) {}

// interruptChild stops the child: without Unix signals there is no gentler way.
func interruptChild(p *os.Process) error { return p.Kill() }
