//go:build !unix

package lock

import (
	"errors"
	"os"
	"os/exec"
)

func setGroup(*exec.Cmd) {}

func termGroup(*exec.Cmd) {}

func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func ownedFile(string, os.FileInfo) error { return errors.New("a lock hook needs a Unix host") }
