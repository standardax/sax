//go:build !linux

package mcp

// killUser does nothing off Linux: mcp-host runs in a Linux sidecar, and tests elsewhere run the
// servers as their own user.
func killUser(uid int) error { return nil }
