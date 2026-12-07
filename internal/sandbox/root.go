package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
)

// RootExecer is an Instance that can run a command as root in the agent's environment, with the
// sandbox's capabilities still dropped. The runner uses it only for World.SetupFiles: putting
// them where Prepare reads them, then removing them for good before the first turn. A backend
// whose Instance lacks it can't run a case with SetupFiles.
type RootExecer interface {
	ExecRoot(ctx context.Context, argv []string, opt ExecOptions) (ExecResult, error)
}

// killScript stops (SIGSTOP, then SIGKILL, so nothing forks in between) every process but itself
// with a live task (thread) any of whose uids is $1, until a scan finds none, then checks once
// more. It reads each task's status, not only the process's: a process whose main thread exited
// (pthread_exit) shows State Z while another thread runs, and a thread can change its own uids. A
// signal to the process reaches all its threads, even past a zombie main thread. None of the agent's user's
// is kept: the container's own init and sleep are root's (Start). It runs as the agent's user, the
// only one that may signal the agent's processes with every capability dropped (or, from
// KillProcesses' helper container, as root with only CAP_KILL), and uses shell builtins only (but
// /bin/sleep, between scans), so it has no child of its own to spare.
const killScript = `U=$1 self=$$
scan() {
	n=0
	for d in /proc/[0-9]*; do
		p=${d#/proc/}
		if [ "$p" = "$self" ]; then continue; fi
		live=
		for t in "$d"/task/[0-9]*; do
			uids= state=
			while read -r k v rest; do
				case $k in State:) state=$v ;; Uid:) uids=" $v $rest " ;; esac
			done 2>/dev/null <"$t/status" || continue
			if [ "$state" = Z ]; then continue; fi
			case $uids in *" $U "*) live=1; break ;; esac
		done
		if [ -z "$live" ]; then continue; fi
		n=$((n + 1))
		kill -"$1" "$p" 2>/dev/null
	done
}
i=0
while [ $i -lt 50 ]; do
	scan STOP
	if [ $n = 0 ]; then break; fi
	scan KILL
	/bin/sleep 0.1
	i=$((i + 1))
done
/bin/sleep 0.2
scan 0
if [ $n != 0 ]; then echo "$n of the agent's processes are still running" >&2; exit 1; fi`

// SystemPath is the PATH of a command sax itself runs in the agent's environment: system folders
// only, all root's.
const SystemPath = "/usr/sbin:/usr/bin:/sbin:/bin"

// SystemEnv is the environment over the container's for a command sax itself runs in the agent's
// environment (the kill, the grading checks file, the clock's reading, a root command): World.Env
// may put a folder the agent writes first on PATH (worlds.md's /tmp/runtimes/bin, ~/.local/bin),
// or set the loader's variables, where a planted sh, timeout or date would run in the command's
// place. Such a command also runs by absolute path. Each call is a fresh map.
func SystemEnv() map[string]string {
	return map[string]string{"PATH": SystemPath, "LD_PRELOAD": "", "LD_LIBRARY_PATH": "", "LD_AUDIT": ""}
}

// KillProcesses stops every process of the agent's user (the container's own init and sleep are
// root's), and checks that none is left (Instance.KillProcesses). When the agent is at its process limit, no exec can
// start in its container (runc's init joins the container's cgroup before it forks: "unable to
// spawn stage-1"), so the same script then runs from a helper container that shares the agent's
// PID namespace but has a cgroup of its own.
func (s *Sandbox) KillProcesses(ctx context.Context) error {
	res, err := s.Exec(ctx, []string{"/bin/sh", "-c", killScript, "sh", strconv.Itoa(s.agentUID)}, ExecOptions{Dir: "/", Env: SystemEnv()})
	if err == nil && res.ExitCode == 0 {
		return nil
	}
	first := strings.TrimSpace(string(res.Stderr))
	if err != nil {
		first = err.Error()
	}
	if herr := s.killFromHelper(ctx); herr != nil {
		return fmt.Errorf("sandbox: stopping the agent's processes: %s; from a helper container: %w", first, herr)
	}
	return nil
}

// killFromHelper runs killScript in a container of the agent's image (by ID, as the agent's
// container was made from it: nothing the agent changed in its container is in it) that shares
// the agent's PID namespace: root with only CAP_KILL, no network, a read-only root and small
// limits, under the run's labels so a sweep finds it if sax dies first. Its own shell is root's,
// not the agent's user's.
func (s *Sandbox) killFromHelper(ctx context.Context) error {
	image, err := docker(ctx, nil, "inspect", "-f", "{{.Image}}", s.agent)
	if err != nil {
		return err
	}
	// Named like the run's other containers, so SweepContainers finds it if sax dies between
	// docker run's create and start.
	name := strings.TrimSuffix(s.agent, "-agent") + "-kill-" + newID()
	args := append([]string{"run", "--rm", "--name", name, "--pid", "container:" + s.agent}, s.labels...)
	args = append(args,
		"--network", "none", "--user", "0:0",
		"--cap-drop", "ALL", "--cap-add", "KILL", "--security-opt", "no-new-privileges",
		"--read-only", "--pids-limit", strconv.Itoa(killHelperPIDs), "--memory", "128m", "--cpus", "1",
		"--entrypoint", "/bin/sh")
	args = append(args, sysEnvArgs()...)
	args = append(args, strings.TrimSpace(string(image)), "-c", killScript, "sh", strconv.Itoa(s.agentUID))
	_, err = docker(ctx, nil, args...)
	return err
}

// killHelperPIDs is the kill helper's process limit: its shell, a sleep and kill at a time.
const killHelperPIDs = 64

// CopySkipped is how many files CopyOut skipped since the last call.
func (s *Sandbox) CopySkipped() int { return int(s.skipped.Swap(0)) }

// ExecRoot runs argv in the agent container as root (docker exec -u root): files root makes are
// root's, which the agent's user can read but not change or remove. Its environment is opt's with
// SystemEnv over it: the container's PATH and loader variables (World.Env's, which may name a
// folder something else wrote) never choose or change what runs as root.
func (s *Sandbox) ExecRoot(ctx context.Context, argv []string, opt ExecOptions) (ExecResult, error) {
	if len(argv) == 0 {
		return ExecResult{}, errors.New("sandbox: empty argv")
	}
	env := make(map[string]string, len(opt.Env)+4)
	maps.Copy(env, opt.Env)
	maps.Copy(env, SystemEnv())
	opt.Env = env
	dir := opt.Dir
	if dir == "" {
		dir = "/"
	}
	args := []string{"exec", "-u", "root", "-w", dir}
	if opt.Stdin != nil || opt.StdinStream != nil {
		args = append(args, "-i")
	}
	args = append(args, envArgs(opt.Env)...)
	args = append(args, s.agent)
	args = append(args, argv...)
	return runExec(ctx, args, opt)
}
