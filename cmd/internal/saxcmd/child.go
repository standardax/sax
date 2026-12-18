package saxcmd

import (
	"context"
	"os/exec"
	"time"
)

// childWait is how long a child sax gets to tear down after sax-check is interrupted: stop its
// agent, remove its sandbox and redact what it keeps. Past it the child is killed.
const childWait = 3 * time.Minute

// childCommand is a child sax process that, when ctx is canceled (Ctrl-C or SIGTERM to
// sax-check), gets one SIGTERM and up to childWait to tear its runs down, never an immediate
// SIGKILL, which would leave what docs/guarantees.md says a killed run leaves. On Unix the child
// runs in its own process group, so the terminal's Ctrl-C reaches only sax-check, which forwards
// it once: a second signal would make the child exit without its teardown.
func childCommand(ctx context.Context, exe string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, args...)
	ownProcessGroup(cmd)
	cmd.Cancel = func() error { return interruptChild(cmd.Process) }
	cmd.WaitDelay = childWait
	return cmd
}
