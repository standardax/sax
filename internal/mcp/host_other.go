//go:build !linux

package mcp

import (
	"errors"
	"syscall"
)

// killUser does nothing off Linux: mcp-host runs in a Linux sidecar, and tests elsewhere run the
// servers as their own user.
func killUser(uid int) error { return nil }

// groupGone reports a signal's error that says its process (group) has gone: ESRCH, or off Linux
// EPERM too, which macOS gives for a group whose processes have exited but aren't yet reaped. Off
// Linux mcp-host runs only in tests, with the servers as the test's own user, so EPERM can't mean
// a missing capability there.
func groupGone(err error) bool { return errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM) }
