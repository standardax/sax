package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/proctrace"
)

// Kill stops the agent container at once, ending every process in it: the way to stop a turn
// whose time is up (canceling Exec's context stops only the docker CLI). The proxy keeps
// running, so its record can still be read; Stop removes both. An agent container already
// stopped or gone counts as killed (killedAlready).
func (s *Sandbox) Kill(ctx context.Context) error {
	if s.trace != nil {
		// The container's end is sax's: the trace's connection ending with it is clean.
		s.trace.setStopping(true)
		from := time.Now()
		defer func() { s.trace.kill(from, time.Now(), proctrace.KillSandbox) }()
	}
	out, err := dockerCombined(ctx, "kill", s.agent)
	if err != nil && !killedAlready(out) {
		if s.trace != nil {
			s.trace.setStopping(false) // it still runs: an end now isn't sax's
		}
		return fmt.Errorf("sandbox: killing %s: %v: %s", s.agent, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// killedAlready says whether a docker kill failed because the container had already stopped or
// is gone: Docker's "is not running", Podman's "container state improper", or a container
// that isn't there (cpContainerGone, notFound). TestKillAlreadyStopped holds each.
func killedAlready(out []byte) bool {
	msg := string(out)
	return notFound(out) || cpContainerGone(msg) || strings.Contains(strings.ToLower(msg), "is not running") ||
		strings.Contains(msg, "container state improper")
}

// StopProxy stops the proxy's container gracefully (docker stop: SIGTERM, then grace before a
// kill), its volume kept for ReadProxyFile until Stop.
func (s *Sandbox) StopProxy(ctx context.Context, grace time.Duration) error {
	if s.proxy == "" {
		return nil
	}
	secs := int((max(grace, 0) + time.Second - 1) / time.Second)
	out, err := dockerCombined(ctx, "stop", "-t", strconv.Itoa(secs), s.proxy)
	if err != nil && !notFound(out) {
		return fmt.Errorf("sandbox: stopping the proxy: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ReadProxyFile reads one of the proxy's output files: from its container (running or not)
// until Stop, then from the copy Stop saved in RunDir/proxy/out (never the SecretFiles). A file
// missing there after a save that failed is that failure, not fs.ErrNotExist.
func (s *Sandbox) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	if err := proxyFileOK(name); err != nil {
		return nil, err
	}
	if s.saved.Load() || s.proxy == "" {
		if SecretFile(name) {
			return nil, fmt.Errorf("sandbox: the proxy's %s: %w", name, fs.ErrNotExist)
		}
		b, err := os.ReadFile(filepath.Join(s.ProxyOut(), name))
		if errors.Is(err, fs.ErrNotExist) && s.saveErr != nil {
			// Not a file the proxy never wrote: one Stop couldn't save whole.
			return nil, fmt.Errorf("sandbox: the proxy's %s may not have been saved: %w", name, s.saveErr)
		}
		return b, err
	}
	return readProxyOut(ctx, s.proxy, name)
}

// ReadProxyFileFrom reads name from off (ProxyFileFrom): the saved copy once Stop has saved
// out_dir, else the proxy's own file with tail as the proxy's user (by absolute path, system
// folders on PATH), falling back to a whole copy, sliced, when that can't run (the proxy has
// stopped but its files aren't saved yet).
func (s *Sandbox) ReadProxyFileFrom(ctx context.Context, name string, off int64) ([]byte, error) {
	if err := proxyFileOK(name); err != nil {
		return nil, err
	}
	if SecretFile(name) || off < 0 || off > maxProxyFile {
		return nil, fmt.Errorf("sandbox: the proxy's %s isn't read from an offset", name)
	}
	if s.saved.Load() || s.proxy == "" {
		return readFileFrom(filepath.Join(s.ProxyOut(), name), off, s.saveErr)
	}
	b, err := tailProxyOut(ctx, s.proxy, name, off)
	if err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, errShorterThanRead) {
		return b, err
	}
	whole, werr := readProxyOut(ctx, s.proxy, name)
	if werr != nil {
		return nil, werr
	}
	if int64(len(whole)) < off {
		return nil, shorterThanRead(name, int64(len(whole)), off)
	}
	return whole[off:], nil
}

// shorterThanRead is the error for a proxy file now shorter than what was read of it (off): the
// proxy only appends, so what's past off can't be told from what was lost. The caller reads it
// whole again, and its own check says the record is damaged.
func shorterThanRead(name string, size, off int64) error {
	return fmt.Errorf("sandbox: the proxy's %s holds %d bytes, %w the %d already read", name, size, errShorterThanRead, off)
}

// errShorterThanRead is shorterThanRead's error, for errors.Is.
var errShorterThanRead = errors.New("fewer than")

// readFileFrom is path's content past off, at most maxProxyFile-off bytes; a missing file whose
// save failed (saveErr) may not have been saved, not never written.
func readFileFrom(path string, off int64, saveErr error) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) && saveErr != nil {
		return nil, fmt.Errorf("sandbox: the proxy's %s may not have been saved: %w", filepath.Base(path), saveErr)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if fi.Size() < off {
		return nil, shorterThanRead(filepath.Base(path), fi.Size(), off)
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, maxProxyFile-off+1))
	if err == nil && int64(len(b)) > maxProxyFile-off {
		err = fmt.Errorf("sandbox: the proxy's %s is larger than %d bytes", filepath.Base(path), maxProxyFile)
	}
	return b, err
}

// tailProxyScript reads $1 past $2 bytes: first its size (stat), so a file now shorter than what
// was read of it exits tailShortExit with its size on stderr instead of reading as nothing new,
// as the saved copy does (shorterThanRead). It needs /bin/sh and /usr/bin/stat in the proxy's image
// (Debian's, as sax/proxy-base); without them a read falls back to a whole copy.
const tailProxyScript = `n=$(/usr/bin/stat -c %s -- "$1") || exit 1
if [ "$n" -lt "$2" ]; then printf '%s\n' "$n" >&2; exit 64; fi
exec /usr/bin/tail -c +"$(($2 + 1))" -- "$1"`

// missingFile reports stat's or tail's own message for a file that isn't there ("stat: cannot
// statx '…': No such file or directory", "tail: cannot open '…' for reading: …"), never a shell's
// for a missing stat or tail binary (a proxy image without them reads every file by a whole copy).
func missingFile(stderr string) bool {
	if !strings.Contains(stderr, "No such file or directory") {
		return false
	}
	return strings.Contains(stderr, "stat: cannot stat") || strings.Contains(stderr, "stat: cannot statx") ||
		strings.Contains(stderr, "tail: cannot open")
}

// tailShortExit is tailProxyScript's exit status for a file shorter than the offset.
const tailShortExit = 64

// tailProxyOut is the proxy's out_dir file name past off, read in its container by tail as the
// proxy's user, at most maxProxyFile-off bytes; a file now shorter than off is shorterThanRead.
func tailProxyOut(ctx context.Context, container, name string, off int64) ([]byte, error) {
	args := append([]string{"exec", "-u", strconv.Itoa(proxyUID)}, sysEnvArgs()...)
	args = append(args, container, "/bin/sh", "-c", tailProxyScript, "sh", ProxyOutDir+"/"+name, strconv.FormatInt(off, 10))
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cctx, "docker", args...)
	ownGroup(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	b, rerr := io.ReadAll(io.LimitReader(out, maxProxyFile-off+1))
	tooBig := int64(len(b)) > maxProxyFile-off
	if tooBig {
		cancel() // the group is killed; what's left isn't read
	} else {
		_, _ = io.Copy(io.Discard, out)
	}
	werr := cmd.Wait()
	var ee *exec.ExitError
	switch {
	case tooBig:
		return nil, fmt.Errorf("sandbox: the proxy's %s is larger than %d bytes", name, maxProxyFile)
	case werr != nil && missingFile(stderr.String()):
		return nil, fmt.Errorf("sandbox: the proxy's %s: %w", name, fs.ErrNotExist)
	case werr != nil && errors.As(werr, &ee) && ee.ExitCode() == tailShortExit:
		size, perr := strconv.ParseInt(strings.TrimSpace(stderr.String()), 10, 64)
		if perr != nil {
			return nil, fmt.Errorf("sandbox: reading the proxy's %s from %d: shorter than that, size unread: %s", name, off, strings.TrimSpace(stderr.String()))
		}
		return nil, shorterThanRead(name, size, off)
	case werr != nil:
		return nil, fmt.Errorf("sandbox: reading the proxy's %s from %d: %v: %s", name, off, werr, strings.TrimSpace(stderr.String()))
	case rerr != nil:
		return nil, rerr
	}
	return b, nil
}

// OfflineSpec is one command run in a fresh container with no network at all.
type OfflineSpec struct {
	Image     string
	Workspace string  // host directory copied to /work; what the command changes there isn't copied back
	Home      string  // host directory copied to /home/agent, the same
	Mounts    []Mount // further files and directories (/grading, /reference-lib, helpers), copied in; writable ones copied back
	Dir       string  // the working directory; default /work
	Env       map[string]string
	Stdin     []byte
	Argv      []string
	Timeout   time.Duration // default 10 minutes
	// User runs Argv as this user of the image ("" for agent, the harness images' user).
	User string
	// Resources cap the command's container (zero fields: DefaultResources).
	Resources Resources
}

// RunOffline runs Argv as user agent (or s.User) in a fresh container from Image with --network
// none (only loopback), and removes the container, by its exact name, however the command ends.
// Nothing is bind-mounted: the workspace, the home and the mounts are copied in before it starts
// (the workspace and home, and writable mounts, the user's; read-only mounts root's), and the
// writable mounts copied back once it exits. A non-zero exit is ExitCode, not an error; the
// error is for failures to run the command at all and for the timeout.
func RunOffline(ctx context.Context, s OfflineSpec) (ExecResult, error) {
	if s.Image == "" || s.Workspace == "" || s.Home == "" || len(s.Argv) == 0 {
		return ExecResult{}, errors.New("sandbox: offline: Image, Workspace, Home and Argv are required")
	}
	if err := checkImage(s.Image); err != nil {
		return ExecResult{}, err
	}
	ws, err := filepath.Abs(s.Workspace)
	if err != nil {
		return ExecResult{}, err
	}
	home, err := filepath.Abs(s.Home)
	if err != nil {
		return ExecResult{}, err
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	user := s.User
	if user == "" {
		user = "agent"
	}
	if RootUser(user) {
		return ExecResult{}, fmt.Errorf("sandbox: offline: user %q is root: an offline command runs as an unprivileged user", user)
	}
	for _, m := range s.Mounts {
		if !path.IsAbs(m.Container) || path.Clean(m.Container) != m.Container || m.Container == "/" {
			return ExecResult{}, fmt.Errorf("sandbox: offline: mount %q: want a clean absolute path below /", m.Container)
		}
	}
	rtArgs, err := RuntimeArgs(ctx)
	if err != nil {
		return ExecResult{}, err
	}
	rt, err := dockerRuntime(ctx)
	if err != nil {
		return ExecResult{}, err
	}
	name := namePrefix + "exec-" + newID()
	env := map[string]string{"HOME": containerHome}
	for k, v := range s.Env {
		env[k] = v
	}
	args := append(append([]string{"create", "--name", name}, rtArgs...), "--label", labelExec+"="+name)
	args = append(args, ownerLabels(time.Now().Add(timeout+OfflineCopyBackTimeout+time.Hour))...)
	args = append(args,
		"--network", "none",
		"--user", user,
		"--init",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
	)
	args = append(args, resourceArgs(s.Resources, daemonCPUs(ctx))...)
	args = append(args, s.Image, "/bin/sleep", "infinity")

	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer func() {
		// The container goes however the command ended, a CLI killed out from under it included.
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer ccancel()
		_, _ = dockerCombined(cctx, "rm", "-f", "-v", name)
	}()
	timedOut := func(res ExecResult) (ExecResult, error) {
		if ctx.Err() == nil {
			return res, fmt.Errorf("sandbox: offline command timed out after %s", timeout)
		}
		return res, ctx.Err()
	}
	if _, err := docker(rctx, nil, args...); err != nil {
		if rctx.Err() != nil {
			return timedOut(ExecResult{})
		}
		return ExecResult{}, err
	}
	if err := checkRuntime(rctx, name); err != nil {
		return ExecResult{}, err
	}
	// docker cp -a makes what it copies the container's user's (--user), whatever the tar says.
	for _, st := range Stage(ws, home, s.Mounts) {
		if err := copyTree(rctx, name, "/", st.Host, strings.TrimPrefix(st.Container, "/"), st.Own, 0, 0, st.Own == OwnedByAgent); err != nil {
			return ExecResult{}, err
		}
	}
	if _, err := docker(rctx, nil, "start", name); err != nil {
		if rctx.Err() != nil {
			return timedOut(ExecResult{})
		}
		return ExecResult{}, err
	}

	res, err := dockerExec(rctx, name, user, containerWork, s.Argv, ExecOptions{Env: env, Stdin: s.Stdin, Dir: s.Dir})
	if err != nil {
		if rctx.Err() != nil {
			return timedOut(res)
		}
		return res, err
	}
	// Under gVisor a command past the memory limit stops the whole container, and its exec ends
	// without the kernel's 137.
	if (res.ExitCode == 137 || (rt.GVisor && res.ExitCode != 0)) && oomKilled(ctx, name, user, rt.GVisor) {
		res.Stderr = append(res.Stderr, fmt.Sprintf("\nsax: the command ran out of memory (its limit is %s; raise it with -agent-resources)", s.Resources.MemoryLimit())...)
	}
	if hasWritableMount(s.Mounts) {
		// Stop the idle container (and any leftover background process) before copying writable mounts back.
		kctx, kcancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		out, kerr := dockerCombined(kctx, "kill", name)
		if kerr != nil {
			// docker kill refuses a container that has already stopped (its init killed, say),
			// which is as good: copy back only once Docker says nothing in it still runs.
			running, ierr := docker(kctx, nil, "inspect", "-f", "{{.State.Running}}", name)
			if ierr != nil || strings.TrimSpace(string(running)) != "false" {
				kcancel()
				return res, fmt.Errorf("sandbox: offline: stopping the container before copying back: %v: %s", kerr, strings.TrimSpace(string(out)))
			}
		}
		kcancel()
	}
	// Copying the writable mounts back has its own time, outside the command's: a command that
	// finished just inside its timeout still has what it wrote kept.
	bctx, bcancel := context.WithTimeout(ctx, OfflineCopyBackTimeout)
	defer bcancel()
	for _, m := range s.Mounts {
		if m.ReadOnly {
			continue
		}
		if _, err := copyFrom(bctx, name, m.Container, m.Host, nil); err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			if bctx.Err() != nil {
				return res, fmt.Errorf("sandbox: offline: copying %s back took longer than %s", m.Container, OfflineCopyBackTimeout)
			}
			return res, err
		}
	}
	return res, nil
}

// RootUser reports whether an OfflineSpec.User names root (by name or uid 0, with or without a
// group), which no backend runs an offline command as.
func RootUser(user string) bool {
	u, _, _ := strings.Cut(user, ":")
	return u == "root" || strings.TrimLeft(u, "0") == "" && u != ""
}

// hasWritableMount reports whether any mount in ms needs to be copied back after the command.
func hasWritableMount(ms []Mount) bool {
	for _, m := range ms {
		if !m.ReadOnly {
			return true
		}
	}
	return false
}

// oomKilled reports whether the kernel killed a process in name's container for memory. It reads
// the cgroup v2 oom_kill counter while the idle container still keeps its cgroup alive (avoiding
// the systemd scope-teardown race on State.OOMKilled), falling back to docker inspect when
// memory.events isn't available.
//
// Under gVisor (gvisor) the container shows no cgroup, and a kill for memory stops the whole
// container: the exec that ran into the limit returns as soon as runsc loses the sandbox, while
// Docker records the stop, and OOMKilled, from containerd's events a moment later (gvisorOOMKilled).
func oomKilled(ctx context.Context, name, user string, gvisor bool) bool {
	if gvisor {
		return gvisorOOMKilled(ctx, name, user)
	}
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if out, err := docker(ictx, nil, oomExecArgs(name, user, "/bin/cat", "/sys/fs/cgroup/memory.events")...); err == nil {
		if n, ok := cgroupOOMKills(out); ok {
			return n > 0
		}
	}
	return inspectOOMKilled(ctx, name)
}

// gvisorOOMWait bounds how long gvisorOOMKilled waits for Docker to record a container's stop
// (Docker handles it within a second; a live container whose exec failed for another reason, such
// as its process limit, costs the whole wait), and gvisorOOMSettle how long after that for its
// OOMKilled: containerd reports the kill and the exit as two events, which Docker can handle in
// either order. Docker's "running" can't cut the wait short: until it has handled the exit, it
// still says running for a container that's gone.
var (
	gvisorOOMWait   = 5 * time.Second
	gvisorOOMSettle = 2 * time.Second
)

// gvisorOOMKilled is oomKilled under gVisor. A container that still runs a command wasn't killed
// for memory (that stops it whole). Otherwise it waits for Docker to record the stop (docker wait,
// at most gvisorOOMWait), then reads OOMKilled until it says true or gvisorOOMSettle passes: read
// at once, it can still say false for a container that was.
func gvisorOOMKilled(ctx context.Context, name, user string) bool {
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, err := docker(ectx, nil, oomExecArgs(name, user, "/bin/true")...); err == nil {
		return false
	}
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), gvisorOOMWait)
	defer wcancel()
	_, _ = docker(wctx, nil, "wait", name)
	settled := time.Now().Add(gvisorOOMSettle)
	for {
		if inspectOOMKilled(ctx, name) {
			return true
		}
		if time.Now().After(settled) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// oomExecArgs are docker's arguments to run argv in name's container as user, from /, with the
// system environment.
func oomExecArgs(name, user string, argv ...string) []string {
	args := append([]string{"exec", "-u", user, "-w", "/"}, sysEnvArgs()...)
	return append(append(args, name), argv...)
}

// inspectOOMKilled reads Docker's State.OOMKilled for name, with its own time: an exec that hung
// to its deadline mustn't leave it none.
func inspectOOMKilled(ctx context.Context, name string) bool {
	nctx, ncancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer ncancel()
	out, err := docker(nctx, nil, "inspect", "-f", "{{.State.OOMKilled}}", name)
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// cgroupOOMKills parses the oom_kill counter from a cgroup v2 memory.events file.
func cgroupOOMKills(b []byte) (int, bool) {
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

// OfflineCopyBackTimeout bounds copying an offline command's writable mounts back to the host,
// after the command and outside its Timeout.
var OfflineCopyBackTimeout = 2 * time.Minute
