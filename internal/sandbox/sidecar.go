package sandbox

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Sidecar is a container beside the agent on the run's private network: reachable by Name from
// the agent and the proxy, with no route out and nothing published on the host. Inboxes use one
// (a local mail server); services and a browser are the same mechanism.
type Sidecar struct {
	// Name is its host name on the private network: lowercase letters, digits and -, starting
	// with a letter; not "proxy", and unique in the run.
	Name string
	// Image is the image, pinned (name:tag@sha256:… or at least name:tag).
	Image string
	// Env is its environment, passed by name to the container runtime, never on a command line.
	Env map[string]string
	// Args follow the image's entrypoint.
	Args []string
	// Health is a command run in the sidecar, repeatedly, until it exits 0 (nil: running is
	// healthy). The sidecar must be healthy within HealthTimeout (default 60s), or the run fails
	// before Reset.
	Health        []string
	HealthTimeout time.Duration
	// Memory caps its memory in bytes (0: no cap). A browser needs one: Docker's VM is shared
	// with the agent and the proxy.
	Memory int64
	// CapAdd gives back capabilities of SidecarCaps the image's entrypoint needs to drop to its
	// own user (a service's: chown its data directory, then setuid), and SidecarKill to a sidecar
	// whose User is "0"; every other is dropped.
	CapAdd []string
	// User, if set, is the numeric user (uid or uid:gid) the sidecar's command runs as, in place
	// of the image's USER: "0" for a sidecar that starts as root and drops to the image's own
	// user itself (a local MCP server's mcp-host). Capabilities.IsolatedSidecars.
	User string
	// Files are host files put in the sidecar before its command starts, each at its Path with
	// its Mode and owner (a local MCP server's mcp-host binary). Capabilities.IsolatedSidecars.
	Files []SidecarFile
}

// SidecarFile is one host file a sidecar gets before it starts (Sidecar.Files).
type SidecarFile struct {
	// Host is the file on the host: a regular file (a symlink is followed).
	Host string
	// Path is where it goes in the sidecar: a clean absolute path. Missing directories above it
	// are made, root's.
	Path string
	// Mode is its permission bits (no setuid, setgid or sticky bit).
	Mode fs.FileMode
	// UID and GID own it (0, 0: root's).
	UID, GID int
}

// SidecarCaps are the capabilities a sidecar may get back (Sidecar.CapAdd): what an official
// image's entrypoint needs to hand its data to its own user and switch to it (gosu, su-exec).
var SidecarCaps = []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETGID", "SETUID"}

// SidecarKill is the one capability beyond SidecarCaps a sidecar may get, and only one whose User
// is "0": one that starts as root and drops to the image's own user itself (a local MCP server's
// mcp-host), which must signal what it started as that user. A service, the browser or the
// person never gets it; the agent's container isn't a sidecar.
const SidecarKill = "KILL"

// Sidecars are a run's running sidecars and the private network they share with the sandbox.
// Pass them in Spec.Sidecars so the sandbox joins that network.
type Sidecars interface {
	// Exec runs argv in the sidecar of that name (how the host reads a sidecar that publishes
	// nothing). A non-zero exit is ExitCode, not an error.
	Exec(ctx context.Context, name string, argv []string, opt ExecOptions) (ExecResult, error)
	// Stop removes the sidecars and the private network: after the sandbox's own Stop. Safe to
	// call more than once and on a partly started group.
	Stop(ctx context.Context) error
}

// SidecarBackend is a Backend that runs sidecars (Capabilities.Sidecars). StartSidecars creates
// the run's private network and starts each sidecar on it, waiting until it's healthy; on any
// error it removes what it started.
type SidecarBackend interface {
	StartSidecars(ctx context.Context, s SidecarSpec) (Sidecars, error)
}

// SidecarSpec is one run's sidecars.
type SidecarSpec struct {
	RunDir   string
	Sidecars []Sidecar
	// Image is the agent's image, which Start will run: a backend whose sidecars live inside the
	// sandbox (Modal's) starts the agent's environment, idle, with them. Docker ignores it.
	Image string
	// Resources are the agent's limits (Spec.Resources), for a backend that starts its
	// environment here (Modal's). Docker ignores them.
	Resources Resources
	// Deadline is when the run is certainly over (Spec.Deadline); zero for none.
	Deadline time.Time
}

var (
	sidecarName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	sidecarUser = regexp.MustCompile(`^[0-9]{1,10}(:[0-9]{1,10})?$`)
)

// CheckSidecars refuses sidecars a backend shouldn't start: a bad or repeated name, no image, a
// capability that isn't one of SidecarCaps (or SidecarKill, on a sidecar whose User is "0"), a user that isn't numeric, or a file that isn't at a
// clean absolute path, once, with permission bits only.
func CheckSidecars(cs []Sidecar) error {
	seen := map[string]bool{}
	for _, c := range cs {
		if !sidecarName.MatchString(c.Name) || c.Name == proxyAlias {
			return fmt.Errorf("sandbox: sidecar name %q: want lowercase letters, digits and -, starting with a letter, and not %q", c.Name, proxyAlias)
		}
		if seen[c.Name] {
			return fmt.Errorf("sandbox: sidecar %s appears twice", c.Name)
		}
		seen[c.Name] = true
		if c.Image == "" || strings.HasPrefix(c.Image, "-") {
			return fmt.Errorf("sandbox: sidecar %s has no image", c.Name)
		}
		for _, cp := range c.CapAdd {
			if cp == SidecarKill && c.User != "0" {
				return fmt.Errorf("sandbox: sidecar %s: the capability %s is only for a sidecar run as root (User \"0\") that drops to its own user", c.Name, SidecarKill)
			}
			if cp != SidecarKill && !slices.Contains(SidecarCaps, cp) {
				return fmt.Errorf("sandbox: sidecar %s: the capability %q isn't one a sidecar may get (%s)", c.Name, cp, strings.Join(SidecarCaps, ", "))
			}
		}
		if c.User != "" && !sidecarUser.MatchString(c.User) {
			return fmt.Errorf("sandbox: sidecar %s: user %q: want a numeric uid or uid:gid", c.Name, c.User)
		}
		paths := map[string]bool{}
		for _, f := range c.Files {
			if !path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path || f.Path == "/" {
				return fmt.Errorf("sandbox: sidecar %s: file %q: want a clean absolute path below /", c.Name, f.Path)
			}
			if paths[f.Path] {
				return fmt.Errorf("sandbox: sidecar %s: file %s appears twice", c.Name, f.Path)
			}
			paths[f.Path] = true
			if f.Mode&^fs.ModePerm != 0 {
				return fmt.Errorf("sandbox: sidecar %s: file %s: mode %v: want permission bits only", c.Name, f.Path, f.Mode)
			}
			if !filepath.IsAbs(f.Host) || f.UID < 0 || f.GID < 0 {
				return fmt.Errorf("sandbox: sidecar %s: file %s: want an absolute host path and a non-negative owner", c.Name, f.Path)
			}
		}
	}
	return nil
}

// isolating says whether any of cs needs Capabilities.IsolatedSidecars (a User or Files).
func isolating(cs []Sidecar) bool {
	for _, c := range cs {
		if c.User != "" || len(c.Files) > 0 {
			return true
		}
	}
	return false
}

// StartSidecars starts sidecars through b, refusing a backend that has none.
func StartSidecars(ctx context.Context, b Backend, s SidecarSpec) (Sidecars, error) {
	sb, ok := b.(SidecarBackend)
	if !ok || !b.Capabilities().Sidecars {
		return nil, fmt.Errorf("the %s sandbox backend has no sidecars", b.Name())
	}
	if err := CheckSidecars(s.Sidecars); err != nil {
		return nil, err
	}
	if isolating(s.Sidecars) && !b.Capabilities().IsolatedSidecars {
		return nil, fmt.Errorf("the %s sandbox backend has no isolated sidecars (a sidecar's own user and files)", b.Name())
	}
	return sb.StartSidecars(ctx, s)
}

// WaitHealthy runs c.Health through exec until it exits 0, or fails once c.HealthTimeout passes
// (or ctx ends). alive, if set, is asked between tries whether the sidecar is still running, so
// one that exited fails at once.
func WaitHealthy(ctx context.Context, c Sidecar, exec func(ctx context.Context, argv []string) (ExecResult, error), alive func(ctx context.Context) error) error {
	if len(c.Health) == 0 {
		return nil
	}
	timeout := c.HealthTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	deadline := time.Now().Add(timeout)
	var last string
	for {
		tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := exec(tctx, c.Health)
		cancel()
		switch {
		case err == nil && res.ExitCode == 0:
			return nil
		case err != nil:
			last = err.Error()
		default:
			last = fmt.Sprintf("exit %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
		}
		if alive != nil {
			if err := alive(ctx); err != nil {
				return fmt.Errorf("sandbox: sidecar %s: %w", c.Name, err)
			}
		}
		if ctx.Err() != nil {
			return fmt.Errorf("sandbox: sidecar %s: %w", c.Name, ctx.Err())
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("sandbox: sidecar %s wasn't healthy within %s (last check: %s)", c.Name, timeout, last)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("sandbox: sidecar %s: %w", c.Name, ctx.Err())
		case <-time.After(healthInterval):
		}
	}
}

// healthInterval is the wait between health checks; tests shorten it.
var healthInterval = 250 * time.Millisecond

// dockerSidecars are Docker's sidecars: containers dev-<id>-sc-<name> on the internal network
// dev-<id>-int, which the sandbox then joins (same id, same run label).
type dockerSidecars struct {
	id, internal string
	labels       []string // the run, owner and deadline labels of its network and containers
	// containers (name -> container) and order are the group's sidecars, set before any starts and
	// never changed.
	containers map[string]string
	order      []string
	// gvisor: the sidecars run under gVisor, which Docker's embedded DNS doesn't reach: each has a
	// fixed address (addrs) and every sidecar's name and the proxy's in its hosts file, and the
	// proxy joins at proxyIP.
	gvisor  bool
	addrsOf map[string]netip.Addr
	proxyIP netip.Addr
}

func (d *dockerSidecars) container(name string) (string, error) {
	c, ok := d.containers[name]
	if !ok {
		return "", fmt.Errorf("sandbox: no sidecar %q", name)
	}
	return c, nil
}

// StartSidecars creates the internal network and starts each sidecar on it, as an unprivileged
// container with no published ports, then waits for each to be healthy.
func (Docker) StartSidecars(ctx context.Context, s SidecarSpec) (_ Sidecars, err error) {
	if err := CheckSidecars(s.Sidecars); err != nil {
		return nil, err
	}
	rt, err := dockerRuntime(ctx)
	if err != nil {
		return nil, err
	}
	id := newID()
	d := &dockerSidecars{id: id, internal: namePrefix + id + "-int", containers: map[string]string{}, gvisor: rt.GVisor}
	defer func() {
		if err != nil {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if cerr := d.Stop(cctx); cerr != nil {
				err = fmt.Errorf("%w (and cleanup failed: %v)", err, cerr)
			}
		}
	}()
	d.labels = append([]string{"--label", labelRun + "=" + id}, ownerLabels(s.Deadline)...)
	for _, c := range s.Sidecars {
		d.containers[c.Name] = d.containerName(c.Name)
		d.order = append(d.order, c.Name)
	}
	if !d.gvisor {
		if err := createInternalNetwork(ctx, d.labels, d.internal); err != nil {
			return nil, err
		}
	} else {
		subnet, err := createPinnedNetwork(ctx, d.labels, d.internal)
		if err != nil {
			return nil, err
		}
		addrs, proxy, err := planAddresses(subnet, len(d.order))
		if err != nil {
			return nil, err
		}
		d.addrsOf, d.proxyIP = map[string]netip.Addr{}, proxy
		for i, n := range d.order {
			d.addrsOf[n] = addrs[i]
		}
	}
	// The sidecars start side by side (each is a few docker calls, its files copied in), then are
	// waited for side by side: a run's startup is its slowest sidecar's, not their sum.
	if err := eachSidecar(s.Sidecars, func(c Sidecar) error { return d.run(ctx, c) }); err != nil {
		return nil, err
	}
	if err := eachSidecar(s.Sidecars, func(c Sidecar) error { return d.waitHealthy(ctx, c) }); err != nil {
		return nil, err
	}
	return d, nil
}

// eachSidecar runs f for every sidecar at once and returns their errors, in the sidecars' order.
func eachSidecar(cs []Sidecar, f func(Sidecar) error) error {
	errs := make([]error, len(cs))
	var wg sync.WaitGroup
	for i, c := range cs {
		wg.Go(func() { errs[i] = f(c) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// run starts one sidecar on the internal network, as an unprivileged container (CapAdd aside)
// with no published ports. With Files it's created, filled and then started, so nothing in it runs
// before its files are in place.
func (d *dockerSidecars) run(ctx context.Context, c Sidecar) error {
	for _, f := range c.Files {
		if fi, err := os.Stat(f.Host); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("sandbox: sidecar %s: file %s: the host's %s isn't a regular file", c.Name, f.Path, filepath.Base(f.Host))
		}
	}
	rtArgs, err := RuntimeArgs(ctx)
	if err != nil {
		return err
	}
	name := d.containerName(c.Name)
	verb := []string{"run", "-d"}
	if len(c.Files) > 0 {
		verb = []string{"create"}
	}
	args := append(append(append(verb, "--name", name), rtArgs...), d.labels...)
	args = append(args, "--network", d.internal, "--network-alias", c.Name,
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		// An init as PID 1 reaps what the image's process leaves (a browser's children re-parented to
		// node) and passes signals on.
		"--init")
	for _, cp := range c.CapAdd {
		args = append(args, "--cap-add", cp)
	}
	args = append(args, d.hostArgs(c.Name)...)
	if c.User != "" {
		args = append(args, "--user", c.User)
	}
	if c.Memory > 0 {
		// The same cap for memory and swap: no swap beyond it.
		m := strconv.FormatInt(c.Memory, 10)
		args = append(args, "--memory", m, "--memory-swap", m)
	}
	args = append(args, sidecarLimits(daemonCPUs(ctx))...)
	args = append(args, envArgs(c.Env)...)
	args = append(args, c.Image)
	args = append(args, c.Args...)
	err = func() error {
		if _, err := docker(ctx, c.Env, args...); err != nil {
			return err
		}
		if err := checkRuntime(ctx, name); err != nil {
			return err
		}
		if len(c.Files) == 0 {
			return nil
		}
		for _, f := range c.Files {
			if err := cpIn(ctx, name, "/", false, func(w io.Writer) error { return writeSidecarFile(w, f) }); err != nil {
				return fmt.Errorf("sandbox: sidecar %s: copying in %s: %w", c.Name, f.Path, err)
			}
		}
		_, err := docker(ctx, nil, "start", name)
		return err
	}()
	if err != nil {
		// A container docker made before failing goes now.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		_, _ = dockerCombined(rctx, "rm", "-f", "-v", name)
		cancel()
		return err
	}
	return nil
}

// hostArgs are a sidecar's fixed address and hosts file under gVisor (every sidecar's name and
// the proxy's, as Docker's embedded DNS would answer them); none otherwise.
func (d *dockerSidecars) hostArgs(name string) []string {
	if !d.gvisor {
		return nil
	}
	args := []string{"--ip", d.addrsOf[name].String()}
	for _, n := range d.order {
		args = append(args, "--add-host", n+":"+d.addrsOf[n].String())
	}
	return append(args, "--add-host", proxyAlias+":"+d.proxyIP.String())
}

// containerName is the container of the group's sidecar name.
func (d *dockerSidecars) containerName(name string) string { return namePrefix + d.id + "-sc-" + name }

// writeSidecarFile writes f as a one-entry tar, relative to /, with its mode and owner: what
// docker cp puts in a created sidecar. The host file is opened without following a symlink below
// the one it names, and copied at the size it had when opened.
func writeSidecarFile(w io.Writer, f SidecarFile) error {
	real, err := filepath.EvalSymlinks(f.Host)
	if err != nil {
		return err
	}
	src, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a regular file", filepath.Base(f.Host))
	}
	tw := tar.NewWriter(w)
	h := &tar.Header{Typeflag: tar.TypeReg, Name: strings.TrimPrefix(f.Path, "/"), Mode: int64(f.Mode.Perm()), Size: st.Size(),
		Uid: f.UID, Gid: f.GID, ModTime: st.ModTime()}
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	if _, err := io.CopyN(tw, src, h.Size); err != nil {
		return err
	}
	return tw.Close()
}

// sidecarLimits are every sidecar's process and CPU limits (SidecarPIDs, SidecarCPUs, at most the
// daemon's ncpu; 0: unknown, at most unknownCPUs).
func sidecarLimits(ncpu float64) []string {
	return []string{"--pids-limit", strconv.Itoa(SidecarPIDs), "--cpus", strconv.FormatFloat(clampCPUs(SidecarCPUs, ncpu), 'f', 2, 64)}
}

// waitHealthy waits for one started sidecar's health check, failing at once if it exits.
func (d *dockerSidecars) waitHealthy(ctx context.Context, c Sidecar) error {
	name, err := d.container(c.Name)
	if err != nil {
		return err
	}
	exec := func(ctx context.Context, argv []string) (ExecResult, error) {
		return d.Exec(ctx, c.Name, argv, ExecOptions{})
	}
	alive := func(ctx context.Context) error {
		out, err := docker(ctx, nil, "inspect", "-f", "{{.State.Running}} {{.State.ExitCode}}", name)
		if err != nil {
			return err
		}
		if f := strings.Fields(string(out)); len(f) == 2 && f[0] == "false" {
			logs, _ := dockerCombined(ctx, "logs", "--tail", "20", name)
			return fmt.Errorf("exited (code %s): %s", f[1], strings.TrimSpace(string(logs)))
		}
		return nil
	}
	return WaitHealthy(ctx, c, exec, alive)
}

// Exec runs argv in a sidecar with docker exec, as the image's user.
func (d *dockerSidecars) Exec(ctx context.Context, name string, argv []string, opt ExecOptions) (ExecResult, error) {
	c, err := d.container(name)
	if err != nil {
		return ExecResult{}, err
	}
	return dockerExec(ctx, c, "", "", argv, opt)
}

// Stop removes the sidecars, then the internal network.
func (d *dockerSidecars) Stop(ctx context.Context) error {
	var errs []error
	for _, n := range d.order {
		c := d.containers[n]
		if out, err := dockerCombined(ctx, "rm", "-f", "-v", c); err != nil && !notFound(out) {
			errs = append(errs, fmt.Errorf("sandbox: removing %s: %v: %s", c, err, strings.TrimSpace(string(out))))
		}
	}
	if out, err := dockerCombined(ctx, "network", "rm", d.internal); err != nil && !notFound(out) {
		errs = append(errs, fmt.Errorf("sandbox: removing network %s: %v: %s", d.internal, err, strings.TrimSpace(string(out))))
	}
	return errors.Join(errs...)
}
