package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/proctrace"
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
//
// Run as the agent's user (never root), each round also stops and kills every process that user
// may signal (kill -1: all of the agent's but the script itself, nothing of root's), and it ends
// only after three clean rounds in a row: gVisor's /proc can leave out a live thread whose group
// leader exited, which no scan then finds. A script that can't read its own uid fails. As PID 1 it refuses to
// run: it isn't in the agent's PID namespace then (a helper whose runtime can't share it), and
// finding none of the agent's processes would say nothing about them.
const killScript = `U=$1 self=$$
if [ "$$" = 1 ]; then echo "the kill runs as PID 1: it isn't in the agent's PID namespace" >&2; exit 3; fi
me=
while read -r k v rest; do case $k in Uid:) me=$v ;; esac; done </proc/$$/status
if [ -z "$me" ]; then echo "the kill can't read its own uid" >&2; exit 4; fi
sweep=
if [ "$me" = "$U" ] && [ "$U" != 0 ]; then sweep=1; fi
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
i=0 clean=0
while [ $i -lt 50 ]; do
	if [ -n "$sweep" ]; then kill -STOP -1 2>/dev/null; kill -KILL -1 2>/dev/null; fi
	scan STOP
	if [ $n = 0 ]; then
		clean=$((clean + 1))
		# With the sweep, three clean rounds in a row: a scan can miss what the sweep must catch.
		if [ -z "$sweep" ] || [ $clean -ge 3 ]; then break; fi
		/bin/sleep 0.1
		i=$((i + 1))
		continue
	fi
	clean=0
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
//
// A container that has stopped has no process left: KillProcesses then returns
// ErrContainerStopped, saying why (out of memory, or its exit code). Under gVisor no helper can
// share the agent's PID namespace (each container is its own sandbox), and an agent at its
// process or memory limit stops its container as a whole, so there is no helper path there.
func (s *Sandbox) KillProcesses(ctx context.Context) error {
	if s.trace != nil {
		from := time.Now()
		defer func() { s.trace.kill(from, time.Now(), proctrace.KillProcesses) }()
	}
	// Traced, the kill stays its exec session's root (it spares only its own PID).
	res, err := s.exec(ctx, "agent", containerWork, []string{"/bin/sh", "-c", killScript, "sh", strconv.Itoa(s.agentUID)}, ExecOptions{Dir: "/", Env: SystemEnv()}, true)
	if err == nil && res.ExitCode == 0 {
		return nil
	}
	first := strings.TrimSpace(string(res.Stderr))
	if err != nil {
		first = err.Error()
	}
	if why := s.stoppedWhy(ctx); why != "" {
		return fmt.Errorf("%w: %s", ErrContainerStopped, why)
	}
	if s.gvisor {
		return fmt.Errorf("sandbox: stopping the agent's processes: %s", first)
	}
	if herr := s.killFromHelper(ctx); herr != nil {
		return fmt.Errorf("sandbox: stopping the agent's processes: %s; from a helper container: %w", first, herr)
	}
	return nil
}

// ErrContainerStopped is KillProcesses' error when the agent's container is no longer running:
// none of its processes is left, but the agent's environment ended under it.
var ErrContainerStopped = errors.New("sandbox: the agent's container stopped")

// stoppedWhy says why the agent's container is no longer running, "" while it runs (or is paused,
// its processes frozen, not gone) or when Docker can't say.
func (s *Sandbox) stoppedWhy(ctx context.Context) string {
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	out, err := docker(ictx, nil, "inspect", "-f", "{{.State.Running}} {{.State.Paused}} {{.State.OOMKilled}} {{.State.ExitCode}}", s.agent)
	if err != nil {
		return ""
	}
	f := strings.Fields(string(out))
	if len(f) != 4 || f[0] != "false" || f[1] != "false" {
		return ""
	}
	if f[2] == "true" {
		return fmt.Sprintf("it ran out of memory (its limit is %s; raise it with -agent-resources)", s.resources.MemoryLimit())
	}
	why := "it exited with code " + f[3]
	if s.gvisor {
		why += fmt.Sprintf(" (under gVisor, reaching its process limit, %d counting gVisor's own threads, stops the whole container)", s.resources.WithDefaults().PIDs)
	}
	return why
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
	rtArgs, err := RuntimeArgs(ctx)
	if err != nil {
		return err
	}
	name := strings.TrimSuffix(s.agent, "-agent") + "-kill-" + newID()
	args := append(append([]string{"run", "--rm", "--name", name, "--pid", "container:" + s.agent}, rtArgs...), s.labels...)
	args = append(args,
		// No init: the script must be its namespace's PID 1 when it isn't the agent's, which it refuses.
		"--init=false", "--network", "none", "--user", "0:0",
		"--cap-drop", "ALL", "--cap-add", "KILL", "--security-opt", "no-new-privileges",
		"--read-only", "--pids-limit", strconv.Itoa(killHelperPIDs), "--memory", "128m", "--cpus", "1",
		"--entrypoint", "/bin/sh")
	args = append(args, sysEnvArgs()...)
	args = append(args, strings.TrimSpace(string(image)), "-c", killScript, "sh", strconv.Itoa(s.agentUID))
	_, err = docker(ctx, nil, args...)
	return err
}

// Runtime is the Docker runtime the sandbox's containers run under (EffectiveRuntime): what the
// run's record keeps.
func (s *Sandbox) Runtime() string { return s.runtime }

// killHelperPIDs is the kill helper's process limit: its shell, a sleep and kill at a time.
const killHelperPIDs = 64

// CopySkipped is how many files CopyOut skipped since the last call.
func (s *Sandbox) CopySkipped() int { return int(s.skipped.Swap(0)) }

// ExecRoot runs argv in the agent container as root (docker exec -u root): files root makes are
// root's, which the agent's user can read but not change or remove. Its environment is opt's with
// SystemEnv over it: the container's PATH and loader variables (World.Env's, which may name a
// folder something else wrote) never choose or change what runs as root.
func (s *Sandbox) ExecRoot(ctx context.Context, argv []string, opt ExecOptions) (ExecResult, error) {
	env := make(map[string]string, len(opt.Env)+4)
	maps.Copy(env, opt.Env)
	maps.Copy(env, SystemEnv())
	opt.Env = env
	return s.exec(ctx, "root", "/", argv, opt, !opt.AgentSession)
}
