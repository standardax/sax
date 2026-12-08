package mcp

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"testing"
)

// A signal's error is the group gone for ESRCH; for EPERM only off Linux (macOS's answer for a
// group not yet reaped), never in the Linux sidecar, where it means mcp-host can't signal.
func TestGroupGone(t *testing.T) {
	for err, want := range map[error]bool{
		syscall.ESRCH:                       true,
		syscall.EPERM:                       runtime.GOOS != "linux",
		fmt.Errorf("x: %w", syscall.EPERM):  runtime.GOOS != "linux",
		syscall.EINVAL:                      false,
		errors.New("operation not allowed"): false,
	} {
		if got := groupGone(err); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
}
