package modal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

// RunOffline runs Argv as the agent (or s.User) in a fresh sandbox of Image with block_network
// (no network interface at all), on copies of the workspace, the home and the mounts, copies
// the writable mounts back once it exits, and ends the sandbox however the command ends. A
// non-zero exit is ExitCode, not an error; the error is for failing to run it at all and for the
// timeout.
func (Backend) RunOffline(ctx context.Context, s sandbox.OfflineSpec) (_ sandbox.ExecResult, err error) {
	if s.Image == "" || s.Workspace == "" || s.Home == "" || len(s.Argv) == 0 {
		return sandbox.ExecResult{}, errors.New("modal: offline: Image, Workspace, Home and Argv are required")
	}
	set, err := readSettings()
	if err != nil {
		return sandbox.ExecResult{}, err
	}
	ws, err := filepath.Abs(s.Workspace)
	if err != nil {
		return sandbox.ExecResult{}, err
	}
	home, err := filepath.Abs(s.Home)
	if err != nil {
		return sandbox.ExecResult{}, err
	}
	dir := s.Dir
	if dir == "" {
		dir = sandbox.AgentWork
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	user := s.User
	if user == "" {
		user = agentUser
	}
	if sandbox.RootUser(user) {
		return sandbox.ExecResult{}, fmt.Errorf("modal: offline: user %q is root: an offline command runs as an unprivileged user", user)
	}
	if strings.ContainsAny(user, " :'\"$`\\") || strings.HasPrefix(user, "-") {
		return sandbox.ExecResult{}, fmt.Errorf("modal: offline: bad user %q", user)
	}
	// The sandbox outlives the command by setup's time at most.
	sb, err := createMain(ctx, set, s.Image, true, timeout+10*time.Minute, s.Resources)
	if err != nil {
		return sandbox.ExecResult{}, err
	}
	defer func() {
		// A sandbox that wouldn't end is billed until its timeout: say so.
		if terr := terminateSandbox(ctx, sb); terr != nil {
			err = errors.Join(err, terr)
		}
	}()
	mx := mainExec(sb)
	envRes, err := run(ctx, mx, rootSh("exec env"))
	if err != nil || envRes.ExitCode != 0 {
		return sandbox.ExecResult{}, fmt.Errorf("modal: offline: reading the container's environment: exit %d %v", envRes.ExitCode, err)
	}
	unset := unsetList(string(envRes.Stdout))
	var uid, gid int
	ids, err := run(ctx, mx, rootSh(`id -u "$1" && id -g "$1"`, user))
	if err == nil && ids.ExitCode == 0 {
		_, err = fmt.Sscan(string(ids.Stdout), &uid, &gid)
	} else if err == nil {
		err = fmt.Errorf("exit %d: %s", ids.ExitCode, stderrOf(ids))
	}
	if err != nil {
		return sandbox.ExecResult{}, fmt.Errorf("modal: offline: the image %s has no user %s: %v", s.Image, user, err)
	}
	if err := copyIn(ctx, mx, ws, sandbox.AgentWork, sandbox.OwnedByAgent, uid, gid); err != nil {
		return sandbox.ExecResult{}, err
	}
	if err := copyIn(ctx, mx, home, sandbox.AgentHome, sandbox.OwnedByAgent, uid, gid); err != nil {
		return sandbox.ExecResult{}, err
	}
	for _, m := range s.Mounts {
		own := sandbox.OwnedByAgent
		if m.ReadOnly {
			own = sandbox.OwnedByRoot
		}
		if err := copyIn(ctx, mx, m.Host, m.Container, own, uid, gid); err != nil {
			return sandbox.ExecResult{}, err
		}
	}
	argv, err := asUser(user, unset, merge(map[string]string{"HOME": sandbox.AgentHome}, s.Env), s.Argv)
	if err != nil {
		return sandbox.ExecResult{}, err
	}
	p := proc{argv: argv, dir: dir, timeout: timeout}
	if s.Stdin != nil {
		p.stdin = bytes.NewReader(s.Stdin)
	}
	rctx, cancel := context.WithTimeout(ctx, timeout+30*time.Second)
	defer cancel()
	start := time.Now()
	res, err := run(rctx, mx, p)
	if time.Since(start) >= timeout && (err != nil || res.ExitCode != 0) {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		return res, fmt.Errorf("modal: offline command timed out after %s", timeout)
	}
	if err != nil {
		return res, err
	}
	// The writable mounts come back once the command exits (a grading command's sax-check lines
	// are in one), with their own time, not what's left of the command's.
	cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), copyBackWait)
	defer ccancel()
	for _, m := range s.Mounts {
		if m.ReadOnly {
			continue
		}
		if _, err := copyOut(cctx, mx, m.Container, m.Host, nil); err != nil {
			return res, fmt.Errorf("modal: offline: copying %s back: %w", m.Container, err)
		}
	}
	return res, nil
}

// copyBackWait is the longest RunOffline spends copying the writable mounts back.
const copyBackWait = 5 * time.Minute
