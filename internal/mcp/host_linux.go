package mcp

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// killUser ends every process running as uid (userPIDs): in a local server's sidecar, only its
// servers and what they started run as that user. Like the agent's kill helper, it stops them
// all (SIGSTOP, so none forks meanwhile), then kills them, and looks again until none is left
// alive (a zombie aside), within killUserTries passes. A /proc it can't read, a signal that fails
// (but for a process already gone) or a process still there after the last pass is an error.
func killUser(uid int) error {
	var errs []error
	for try := 0; try < killUserTries; try++ {
		pids, err := userPIDs(uid)
		if err != nil {
			return err
		}
		if len(pids) == 0 {
			return errors.Join(errs...)
		}
		errs = nil
		for _, sig := range []syscall.Signal{syscall.SIGSTOP, syscall.SIGKILL} {
			for _, pid := range pids {
				if err := syscall.Kill(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
					errs = append(errs, fmt.Errorf("signaling process %d (%v): %w", pid, sig, err))
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.Join(append([]error{fmt.Errorf("processes of uid %d are still running", uid)}, errs...)...)
}

// killUserTries bounds killUser's passes.
const killUserTries = 40

// userPIDs lists the processes with a live task (not a zombie) running as uid (any of its real,
// effective, saved or filesystem uids), mcp-host's own aside: a process whose main thread is a
// zombie, or one thread of which changed its uid, is still running code, as the agent's kill
// helper reads it.
func userPIDs(uid int) ([]int, error) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("listing processes: %w", err)
	}
	var out []int
	want := strconv.Itoa(uid)
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		tasks, err := os.ReadDir(filepath.Join("/proc", e.Name(), "task"))
		if gone(err) {
			continue // gone since the listing
		}
		if err != nil {
			return nil, fmt.Errorf("reading process %d: %w", pid, err)
		}
		for _, t := range tasks {
			mine, err := taskRunsAs(filepath.Join("/proc", e.Name(), "task", t.Name(), "status"), want)
			if err != nil {
				return nil, fmt.Errorf("reading process %d: %w", pid, err)
			}
			if mine {
				out = append(out, pid)
				break
			}
		}
	}
	return out, nil
}

// groupGone reports a signal's error that says its process (group) has gone: ESRCH alone. In the
// sidecar, EPERM means mcp-host can't signal the server (no CAP_KILL): a host fault.
func groupGone(err error) bool { return errors.Is(err, syscall.ESRCH) }

// gone reports an error reading /proc that says the process or task has gone (only that may
// be skipped: any other leaves it possibly running).
func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

// taskRunsAs reports whether the task whose status file is at path is live and has uid among its
// uids; a task gone is not.
func taskRunsAs(path, uid string) (bool, error) {
	b, err := os.ReadFile(path)
	if gone(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	mine, zombie := false, false
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "State:"); ok {
			zombie = strings.HasPrefix(strings.TrimSpace(v), "Z")
		}
		if v, ok := strings.CutPrefix(l, "Uid:"); ok {
			for _, f := range strings.Fields(v) {
				mine = mine || f == uid
			}
		}
	}
	return mine && !zombie, nil
}
