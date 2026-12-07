//go:build !unix

package sandbox

import (
	"os/exec"
	"time"
)

// ownGroup bounds Wait after cmd's cancellation (see procgroup_unix.go): without process groups,
// WaitDelay alone closes the pipes a leftover child holds.
func ownGroup(cmd *exec.Cmd) { cmd.WaitDelay = 5 * time.Second }
