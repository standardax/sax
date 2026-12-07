package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
)

// runExec runs a docker exec command line: a non-zero exit is ExitCode, not an error.
func runExec(ctx context.Context, args []string, opt ExecOptions) (ExecResult, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	started, err := attachEnv(cmd, opt.Env)
	if err != nil {
		return ExecResult{}, err
	}
	// A stream is copied in by our own goroutine, not exec's: Wait waits for exec's copier, which
	// sits in the stream's Read while its writer stays open, so a command that exited (a chat
	// session's server) would hold Wait, and the caller, until the stream's writer gave up.
	var in io.WriteCloser
	switch {
	case opt.StdinStream != nil:
		if in, err = cmd.StdinPipe(); err != nil {
			return ExecResult{}, err
		}
	case opt.Stdin != nil:
		cmd.Stdin = bytes.NewReader(opt.Stdin)
	}
	var stdout, stderr CapBuffer
	if opt.Stdout != nil {
		cmd.Stdout = opt.Stdout
	} else {
		cmd.Stdout = &stdout
	}
	cmd.Stderr = &stderr
	if err = cmd.Start(); err == nil {
		started()
		if in != nil {
			go func() {
				_, _ = io.Copy(in, opt.StdinStream)
				in.Close() // the stream's end is the command's
			}()
		}
		err = cmd.Wait()
	} else {
		started()
	}
	res := ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), Truncated: stdout.Truncated() || stderr.Truncated()}
	var ee *exec.ExitError
	switch {
	case err == nil:
		return res, nil
	case ctx.Err() != nil:
		return res, ctx.Err()
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
		// The docker CLI's own failures (no such container, daemon down) aren't the command's.
		if cliFailure(res.ExitCode, res.Stderr) {
			return res, fmt.Errorf("sandbox: docker exec: %s", strings.TrimSpace(string(res.Stderr)))
		}
		return res, nil
	default:
		return res, fmt.Errorf("sandbox: docker exec: %w", err)
	}
}

// sysEnvArgs are docker exec's flags for SystemEnv, its values inline (none is secret).
func sysEnvArgs() []string {
	env := SystemEnv()
	keys := slices.Sorted(maps.Keys(env))
	args := make([]string, 0, 2*len(keys))
	for _, k := range keys {
		args = append(args, "-e", k+"="+env[k])
	}
	return args
}
