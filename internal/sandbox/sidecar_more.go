package sandbox

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// What a run's services need of their sidecars beyond Exec and Stop (internal/runner/services.go).
// It's optional: a backend's Sidecars that lack it keep no services' logs.

// SidecarLogger is Sidecars that can read a sidecar's own output so far (its logs: stdout and
// stderr together).
type SidecarLogger interface {
	Logs(ctx context.Context, name string) ([]byte, error)
}

// SidecarLogCap is the most of a sidecar's log Logs keeps: a service the agent drives logs every
// request, so its log grows with what the agent does.
var SidecarLogCap = 16 << 20

// Logs is docker logs of the sidecar, its first SidecarLogCap bytes, then a line saying it was cut.
func (d *dockerSidecars) Logs(ctx context.Context, name string) ([]byte, error) {
	c, err := d.container(name)
	if err != nil {
		return nil, err
	}
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := NewCapBuffer(SidecarLogCap, cancel)
	cmd := exec.CommandContext(lctx, "docker", "logs", c)
	cmd.Stdout, cmd.Stderr = w, w
	err = cmd.Run()
	if w.Truncated() {
		return append(w.Bytes(), fmt.Sprintf("\n[sax: the log was cut at %d bytes]\n", SidecarLogCap)...), nil
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox: the logs of sidecar %s: %v: %s", name, err, strings.TrimSpace(string(w.Bytes())))
	}
	return w.Bytes(), nil
}
