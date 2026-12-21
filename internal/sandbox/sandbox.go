// Package sandbox runs an agent in Docker with all of its network traffic through sax's proxy.
//
// Each run gets two networks and two containers, all named dev-<id>-… (neutral: the agent can
// learn its peers' names through Docker's DNS; the label ai.standardax.sax.run=<id>, which it
// can't see, marks them for the host):
//
//   - an internal network (docker network create --internal, in gateway mode isolated:
//     netcreate.go): no gateway, no route out, no host address to reach host services at around
//     the proxy, only Docker's embedded DNS for the members' names;
//   - an egress network, a normal bridge;
//   - the proxy container, on both networks (alias "proxy" on the internal one), running the
//     linux sax-proxy binary copied into its own volume (proxyout.go), its config (every
//     credential's real value) in its own environment (internal/proxyenv), never in a file on
//     the host;
//   - the agent container, on the internal network only, idle (sleep infinity, root's with no
//     capabilities, as its init is: the kill keeps no process of the agent's user, and the agent
//     can't trace or signal them), with every command run through docker exec as user agent, and no bind mounts: its workspace, home and
//     helpers are copied into its own filesystem (copy.go), so no host path (the run folder's
//     name, the host user's) shows in its /proc/self/mountinfo;
//   - sidecars, when the run has any (sidecar.go): containers dev-<id>-sc-<name> on the
//     internal network only, started first, with the network, by StartSidecars.
//
// The agent can reach nothing but the proxy and the run's sidecars. The package uses the docker CLI, not the SDK.
//
// No container takes a host path (no bind mounts): everything goes in and out with docker cp, so
// the daemon may run on another machine (DOCKER_HOST=ssh://… or a forwarded socket), and the
// images and binaries are built for its architecture.
//
// Docker is one Backend (backend.go): the runner reaches a sandbox only through the Instance
// interface. ReadProxyFile reads the proxy's out_dir from its container while it's there, and
// the copy Stop saves in the run folder after.
package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/standardax/sax/internal/proxyenv"
)

// DefaultProxyImage is the image the proxy runs in when Spec.ProxyImage is empty
// (images/proxy: Debian slim with the system CA roots).
const DefaultProxyImage = "sax/proxy-base:3"

// The agent's workspace and home, as paths in its environment, for any backend.
const (
	AgentWork = containerWork
	AgentHome = containerHome
)

// Paths inside the containers. Nothing the agent can see names sax: they read like an ordinary
// development container behind a company proxy.
const (
	containerWork      = "/work"
	containerHome      = "/home/agent"
	containerCADir     = proxyenv.CADir
	containerCA        = proxyenv.CAFile   // the run's CA alone
	containerCABundle  = proxyenv.CABundle // system CAs plus the run's CA
	containerSystemCAs = "/etc/ssl/certs/ca-certificates.crt"
	proxyAlias         = "proxy"
)

// MCPTapPath is where Spec.MCPTap installs sax-mcp-tap in the agent's environment: the agent can
// run it but not read it (a Go binary's symbols name its module).
const MCPTapPath = "/usr/local/libexec/mcp-relay"

// namePrefix starts the names of Docker's containers and networks for a run.
const namePrefix = "dev-"

// Spec describes one sandbox.
type Spec struct {
	RunDir      string            // host directory for this run; the sandbox writes under it
	Image       string            // e.g. "sax/claude-code:2.1.336"
	ProxyImage  string            // the image the proxy binary runs in; default DefaultProxyImage
	ProxyBinary string            // host path to a linux build of cmd/sax-proxy for the Docker host's arch; "" builds it from BuildDir
	BuildDir    string            // the directory the proxy is built in (go build resolves sax's module there)
	ProxyConfig []byte            // passed in the proxy container's environment only (internal/proxyenv), never written to disk
	Workspace   string            // host directory copied to /work (the agent's workspace), the agent's
	Home        string            // host directory copied to /home/agent, the agent's
	Env         map[string]string // the agent's environment (placeholders, World.Env); proxy variables are added
	Mounts      []Mount           // further host files and directories for the agent container (references, helpers), copied in
	// ProxyMounts are host directories for the proxy alone (sax fix's cassette, read-write, and
	// candidate pages, read-only), at paths under /sax/; the agent never sees them.
	// Capabilities.ProxyMounts.
	ProxyMounts []Mount
	// MCPTap installs sax-mcp-tap (cmd/sax-mcp-tap, built like the proxy) at MCPTapPath in the
	// agent's container, runnable but not readable by the agent, for the world's local MCP servers.
	MCPTap bool
	// Resources cap the agent's container (zero fields: DefaultResources).
	Resources Resources

	// Sidecars, when the run has any, are the ones StartSidecars started: the sandbox joins their
	// private network, which their Stop removes.
	Sidecars Sidecars

	// StartTimeout bounds the wait for the proxy's ca.pem; default 60s.
	StartTimeout time.Duration
	// Deadline is when the run is certainly over, its time limit, collect and teardown included
	// (zero: it has no limit). Its containers carry it, so another machine's sweep removes them
	// only after it (SweepContainers).
	Deadline time.Time
}

// Mount is a host file or directory put in the agent's environment at Container before it
// starts: Docker copies it in (the agent's to change unless ReadOnly; read-only ones are root's).
// It's a copy: what the agent writes there is read back with CopyOut.
type Mount struct {
	Host, Container string
	ReadOnly        bool
}

// Staged is one thing a backend copies into the agent's environment before it starts: Host at
// Container, owned as Own says.
type Staged struct {
	Host, Container string
	Own             CopyOwner
}

// Stage is what a backend copies in, in order: the workspace at AgentWork and the home at
// AgentHome, both the agent's, then each mount, root's when it's read-only and the agent's
// otherwise.
func Stage(work, home string, mounts []Mount) []Staged {
	out := []Staged{{work, AgentWork, OwnedByAgent}, {home, AgentHome, OwnedByAgent}}
	for _, m := range mounts {
		own := OwnedByAgent
		if m.ReadOnly {
			own = OwnedByRoot
		}
		out = append(out, Staged{m.Host, m.Container, own})
	}
	return out
}

// ExecOptions are one command's options.
type ExecOptions struct {
	Env   map[string]string
	Dir   string // default /work
	Stdin []byte
	// StdinStream, if set, is the command's stdin, read as the command runs (Stdin is then
	// ignored): a long-lived command such as an MCP client's stdio session. Exec returns once the
	// command ends, even with the stream still open; the caller closes it then (an io.PipeReader's
	// CloseWithError), which ends a copy still reading it.
	StdinStream io.Reader
	// Stdout, if set, receives the command's stdout as it's written; ExecResult.Stdout is then empty.
	Stdout io.Writer
	// AgentSession: the command is the harness's session (or a reference script playing the
	// agent), so its processes are the agent's. Every other Exec is sax's own (Prepare, grading,
	// its kills and notes): a ProcessTracer marks those processes, and their descendants, Sax.
	// Backends that don't trace ignore it.
	AgentSession bool
}

// ExecResult is one command's outcome.
type ExecResult struct {
	Stdout, Stderr []byte
	ExitCode       int
	// Truncated: the command wrote more than ExecOutputCap to stdout or stderr, of which only
	// the first ExecOutputCap bytes are kept.
	Truncated bool
}

// ExecOutputCap is the most of a command's stdout, and of its stderr, an ExecResult keeps: a
// command the agent's code runs can't make the host hold unbounded output.
const ExecOutputCap = 64 << 20

// CapBuffer keeps the first ExecOutputCap bytes written to it and drops the rest, never failing a
// write: every backend's and host-side reader's buffer of a command's output, so nothing the
// agent's code writes makes the host hold more. Its zero value is ready; it isn't safe for
// concurrent writers.
type CapBuffer struct {
	b       bytes.Buffer
	dropped bool
	limit   int    // NewCapBuffer's; 0: ExecOutputCap
	full    func() // NewCapBuffer's, run at the first byte dropped
}

// NewCapBuffer is a CapBuffer that keeps limit bytes and runs full (if it isn't nil) once, when
// a write first goes past them (a reader to stop).
func NewCapBuffer(limit int, full func()) *CapBuffer { return &CapBuffer{limit: limit, full: full} }

// Write keeps what of p fits and reports all of it written.
func (c *CapBuffer) Write(p []byte) (int, error) {
	limit := c.limit
	if limit <= 0 {
		limit = ExecOutputCap
	}
	if room := limit - c.b.Len(); len(p) > room {
		c.b.Write(p[:max(room, 0)])
		first := !c.dropped
		c.dropped = true
		if first && c.full != nil {
			c.full()
		}
		return len(p), nil
	}
	return c.b.Write(p)
}

// Bytes is what was kept.
func (c *CapBuffer) Bytes() []byte { return c.b.Bytes() }

// Truncated reports whether anything written was dropped.
func (c *CapBuffer) Truncated() bool { return c.dropped }

// Sandbox is a running sandbox.
type Sandbox struct {
	id       string
	runDir   string
	agent    string // container names
	proxy    string
	internal string // network names
	egress   string
	proxyURL string
	// sharedNet: the internal network is the sidecars', removed by their Stop, not this one's.
	sharedNet bool
	// The agent's user's ids in its container, for what's copied in as the agent's.
	agentUID, agentGID int
	// skipped counts the files CopyOut skipped (CopySkipped).
	skipped atomic.Int64
	// proxyMounts are the spec's, the writable ones copied back by Stop.
	proxyMounts []Mount
	// labels are the run's docker labels, KillProcesses' helper container's too.
	labels []string
	// runtime is the Docker runtime its containers run under (EffectiveRuntime); gvisor, whether
	// it's gVisor's.
	runtime string
	gvisor  bool
	// resources are the agent container's limits, for why it stopped.
	resources Resources

	// trace is the agent's container's process trace, when the host's gVisor traces processes
	// (gvtrace.go); traceL is the listener it's registered with.
	trace  *gvSession
	traceL *gvListener

	stopMu sync.Mutex  // held through Stop
	saved  atomic.Bool // Stop saved the proxy's files: ReadProxyFile reads the run folder
	// proxyStarted: Start started the proxy's container, so its out_dir gone at Stop is files lost.
	proxyStarted atomic.Bool
	// saveErr is why Stop couldn't save the proxy's files whole (set before saved).
	saveErr error
}

// newID makes the per-run name part; tests replace it.
var newID = func() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// Start creates the networks, starts the proxy, waits for its CA, and starts the agent container.
// On any error, everything it created is removed.
func Start(ctx context.Context, s Spec) (_ *Sandbox, err error) {
	if s.RunDir == "" || s.Image == "" || s.Workspace == "" || s.Home == "" {
		return nil, errors.New("sandbox: RunDir, Image, Workspace and Home are required")
	}
	if err := checkImage(s.Image, s.ProxyImage); err != nil {
		return nil, err
	}
	if err := CheckEnv(s.Env); err != nil {
		return nil, err
	}
	port, err := ProxyPort(s.ProxyConfig)
	if err != nil {
		return nil, err
	}
	if err := CheckOutDir(s.ProxyConfig); err != nil {
		return nil, err
	}
	if s.ProxyBinary == "" {
		if s.ProxyBinary, err = buildProxy(ctx, s.BuildDir); err != nil {
			return nil, err
		}
	}
	paths := map[string]*string{"RunDir": &s.RunDir, "ProxyBinary": &s.ProxyBinary, "Workspace": &s.Workspace, "Home": &s.Home}
	for name, p := range paths {
		abs, err := filepath.Abs(*p)
		if err != nil {
			return nil, fmt.Errorf("sandbox: %s: %w", name, err)
		}
		*p = abs
	}
	for _, d := range []string{s.Workspace, s.Home} {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("sandbox: %s is not a directory", d)
		}
	}
	if fi, err := os.Stat(s.ProxyBinary); err != nil || fi.IsDir() {
		return nil, fmt.Errorf("sandbox: proxy binary %s: not a file", s.ProxyBinary)
	}
	if err := CheckProxyMounts(s.ProxyMounts); err != nil {
		return nil, err
	}
	rt, traceL, err := startRuntime(ctx)
	if err != nil {
		return nil, err
	}

	proxyDir := filepath.Join(s.RunDir, "proxy")
	outDir := filepath.Join(proxyDir, "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	caPath := filepath.Join(outDir, "ca.pem")
	if _, err := os.Stat(caPath); err == nil {
		return nil, fmt.Errorf("sandbox: %s already exists (reused RunDir?)", caPath)
	}

	id := newID()
	var sidecars *dockerSidecars
	if s.Sidecars != nil {
		// Each backend starts its sandbox on its own sidecars' network: this is Docker's Start, so
		// the sidecars must be Docker's.
		ds, ok := s.Sidecars.(*dockerSidecars)
		if !ok {
			return nil, fmt.Errorf("sandbox: the sidecars weren't started by the docker backend")
		}
		sidecars, id = ds, ds.id
	}
	sb := &Sandbox{
		id:          id,
		runDir:      s.RunDir,
		agent:       namePrefix + id + "-agent",
		proxy:       namePrefix + id + "-proxy",
		internal:    namePrefix + id + "-int",
		egress:      namePrefix + id + "-ext",
		proxyURL:    "http://" + proxyAlias + ":" + port,
		proxyMounts: s.ProxyMounts,
		gvisor:      rt.GVisor,
		resources:   s.Resources,
	}
	tap := ""
	if s.MCPTap {
		if tap, err = buildLinux(ctx, s.BuildDir, "sax-mcp-tap"); err != nil {
			return nil, err
		}
	}
	if sidecars != nil {
		sb.internal, sb.sharedNet = sidecars.internal, true
	}
	defer func() {
		if err != nil {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if cerr := sb.Stop(cctx); cerr != nil {
				err = fmt.Errorf("%w (and cleanup failed: %v)", err, cerr)
			}
		}
	}()

	// The proxy's transparent side (egress.go) answers the sidecars' names with their own
	// addresses. The config holds real values: it goes to the proxy in its container's
	// environment (the docker CLI's, by name only on its command line), so nothing on the host
	// holds it in a file that a run ended without its teardown would leave.
	var hosts map[string]string
	if sidecars != nil {
		if hosts, err = sidecars.addrs(ctx); err != nil {
			return nil, err
		}
	}
	pcfg, err := TransparentConfig(s.ProxyConfig, hosts)
	if err != nil {
		return nil, err
	}
	var gvArgs []string
	if rt.GVisor {
		if pcfg, gvArgs, err = sb.gvisorProxy(ctx, pcfg, sidecars != nil); err != nil {
			return nil, err
		}
	}
	proxyEnv, err := proxyenv.Encode(pcfg)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}

	// Host-side: the agent can't read its container's labels. The owner and deadline let another
	// process's sweep tell a dead run's leftovers from a live run's (SweepContainers).
	sb.labels = append([]string{"--label", labelRun + "=" + id}, ownerLabels(s.Deadline)...)
	if !sb.sharedNet {
		if err := createInternalNetwork(ctx, sb.labels, sb.internal); err != nil {
			return nil, err
		}
	}
	if _, err := docker(ctx, nil, append(append([]string{"network", "create"}, sb.labels...), sb.egress)...); err != nil {
		return nil, err
	}

	rtArgs, err := RuntimeArgs(ctx)
	if err != nil {
		return nil, err
	}
	sb.runtime = EffectiveRuntime(ctx)
	if err := sb.createProxy(ctx, s.ProxyImage, proxyEnv, gvArgs); err != nil {
		return nil, err
	}
	if err := fillProxy(ctx, sb.proxy, s.ProxyBinary, s.ProxyMounts); err != nil {
		return nil, err
	}
	connect := []string{"network", "connect", "--alias", proxyAlias}
	if sidecars != nil && sidecars.gvisor {
		connect = append(connect, "--ip", sidecars.proxyIP.String()) // the address the sidecars' hosts files name
	}
	if _, err := docker(ctx, nil, append(connect, sb.internal, sb.proxy)...); err != nil {
		return nil, err
	}
	if _, err := docker(ctx, nil, "start", sb.proxy); err != nil {
		return nil, err
	}
	sb.proxyStarted.Store(true)
	timeout := s.StartTimeout
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	ca, err := sb.waitForCA(ctx, caPath, timeout)
	if err != nil {
		return nil, err
	}
	proxyIP, err := containerIP(ctx, sb.proxy, sb.internal)
	if err != nil {
		return nil, err
	}

	// The agent's environment: the caller's, then the proxy and CA variables, which win.
	env := map[string]string{}
	for k, v := range s.Env {
		env[k] = v
	}
	for k, v := range ProxyEnv(sb.proxyURL) {
		env[k] = v
	}
	// "proxy" is in its hosts file too, so the proxy variables work whatever answers DNS.
	args := append(append([]string{"create", "--name", sb.agent}, rtArgs...), sb.labels...)
	args = append(args,
		"--network", sb.internal,
		"--add-host", proxyAlias+":"+proxyIP,
		"--user", "0:0",
		"--init",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-w", containerWork,
	)
	args = append(args, resourceArgs(s.Resources, daemonCPUs(ctx))...)
	args = append(args, storageArgs(ctx, s.Image, sb.labels, s.Resources)...)
	args = append(args, envArgs(env)...)
	args = append(args, s.Image, "/bin/sleep", "infinity")
	created, err := docker(ctx, env, args...)
	if err != nil {
		return nil, err
	}
	if err := checkRuntime(ctx, sb.agent); err != nil {
		return nil, err
	}
	if err := sb.startAgent(ctx, traceL, strings.TrimSpace(string(created))); err != nil {
		return nil, err
	}
	// Its resolver is the proxy's DNS, before anything but sleep runs in it: Docker's embedded
	// DNS (127.0.0.11) stays reachable, but answers only the network's members' names.
	// Every command below runs by absolute path with SystemEnv (sysEnvArgs): the container's
	// environment is World.Env's, whose PATH may name a folder the workspace or the files copied in
	// fill, ahead of the system's.
	if err := sb.pointResolver(ctx, proxyIP, port); err != nil {
		return nil, err
	}
	// Nothing runs in it but sleep until everything is copied in, owned by the agent's user's ids.
	ids, err := docker(ctx, nil, append(append([]string{"exec", "-u", "agent"}, sysEnvArgs()...), sb.agent, "/bin/sh", "-c", "id -u; id -g")...)
	if err == nil {
		_, err = fmt.Sscan(string(ids), &sb.agentUID, &sb.agentGID)
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox: the agent's user's ids: %w", err)
	}
	for _, st := range Stage(s.Workspace, s.Home, s.Mounts) {
		if err := sb.copyInto(ctx, st.Host, st.Container, st.Own); err != nil {
			return nil, err
		}
	}
	if tap != "" {
		if err := sb.copyInto(ctx, tap, MCPTapPath, ExecOnly); err != nil {
			return nil, err
		}
	}

	// The CA bundle lives in the container's own filesystem: the agent never sees the proxy's out dir.
	cmd := exec.CommandContext(ctx, "docker", append(append([]string{"exec", "-i", "-u", "root"}, sysEnvArgs()...), sb.agent, "/bin/sh", "-c", InstallCA)...)
	cmd.Stdin = bytes.NewReader(ca)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("sandbox: installing the CA: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// Chromium on Linux trusts the agent's NSS database and ignores SSL_CERT_FILE: the CA goes in
	// before Start returns, so nothing the agent (or Prepare) launches races it.
	nss := exec.CommandContext(ctx, "docker", append(append([]string{"exec", "-u", fmt.Sprintf("%d:%d", sb.agentUID, sb.agentGID),
		"-e", "HOME=" + containerHome}, sysEnvArgs()...), sb.agent, "/bin/sh", "-c", NSSImport)...)
	if out, err := nss.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("sandbox: adding the CA to the agent's NSS database: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if sb.trace != nil {
		sb.trace.startDone()
	}
	return sb, nil
}

// startRuntime is the runtime the run's containers run under, checked, with the self-test's
// settings (refused before the proxy starts with the run's values) and, traced, the process
// trace's listener.
func startRuntime(ctx context.Context) (runtimeInfo, *gvListener, error) {
	rt, err := dockerRuntime(ctx)
	if err != nil {
		return rt, nil, err
	}
	if _, _, err := selfTestSettings(); err != nil {
		return rt, nil, err
	}
	l, err := traceListener(ctx, rt)
	return rt, l, err
}

// traceListener is the process trace's listener when the run's containers are traced (under
// gVisor, with a pod-init config that traces processes), else nil. Docker's HostCapabilities
// claims the trace from the same probe, so a claim is kept or Start fails.
func traceListener(ctx context.Context, rt runtimeInfo) (*gvListener, error) {
	if !rt.GVisor {
		return nil, nil
	}
	endpoint, off := gvTraceProbe(ctx, rt)
	if off != "" {
		return nil, nil
	}
	return gvListen(endpoint)
}

// registerTrace expects the agent's container's trace by its full ID (docker create's output)
// before it starts: the connection whose first message is this container's start is the trace's.
// Stop unregisters it, Start's failures included. Untraced (l nil), nothing.
func (sb *Sandbox) registerTrace(l *gvListener, id string) error {
	if l == nil {
		return nil
	}
	agent := sb.agent
	tr := newGVSession(id, func(ctx context.Context) (bool, error) {
		out, err := docker(ctx, nil, "inspect", "-f", "{{.State.Running}}", agent)
		if err != nil && cpContainerGone(err.Error()) {
			return false, errContainerGone
		}
		return strings.TrimSpace(string(out)) == "true", err
	})
	if err := l.register(id, tr); err != nil {
		return err
	}
	sb.trace, sb.traceL = tr, l
	return nil
}

// startAgent starts the agent's container (id, docker create's output), its trace registered
// first and waited for after, when it's traced.
func (sb *Sandbox) startAgent(ctx context.Context, l *gvListener, id string) error {
	if err := sb.registerTrace(l, id); err != nil {
		return err
	}
	if _, err := docker(ctx, nil, "start", sb.agent); err != nil {
		return err
	}
	return sb.waitTrace(ctx)
}

// waitTrace waits (up to gvStartWait) for the agent's container's start on the trace's
// connection: a claim the host's configuration makes and Start can't keep fails Start.
func (sb *Sandbox) waitTrace(ctx context.Context) error {
	if sb.trace == nil {
		return nil
	}
	select {
	case <-sb.trace.boundCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(gvStartWait):
		return fmt.Errorf("sandbox: the gVisor process trace didn't connect within %s of the agent's container's start: is %s the pod-init config's remote endpoint, and does runsc reach it?", gvStartWait, sb.traceL.endpoint)
	}
}

// gvisorProxy is what the proxy needs under gVisor, where Docker's embedded DNS doesn't reach its
// container: its config asks DNSEnv's resolvers, and its arguments take none of the host's search
// domains and put the run network's members (the sidecars, with sidecars) in its hosts file, as
// that DNS would answer them.
func (sb *Sandbox) gvisorProxy(ctx context.Context, pcfg []byte, sidecars bool) ([]byte, []string, error) {
	ns, err := gvisorNameservers()
	if err != nil {
		return nil, nil, err
	}
	if pcfg, err = withNameservers(pcfg, ns); err != nil {
		return nil, nil, err
	}
	args := []string{"--dns-search", "."}
	if sidecars {
		peers, err := networkPeers(ctx, sb.internal)
		if err != nil {
			return nil, nil, err
		}
		for _, n := range slices.Sorted(maps.Keys(peers)) {
			args = append(args, "--add-host", n+":"+peers[n])
		}
	}
	return pcfg, args, nil
}

// pointResolver points the agent's resolver at the proxy (ResolvConf), checks Docker's embedded
// DNS answers it no public name, and, with SelfTestEnv set, runs the start self-test.
func (sb *Sandbox) pointResolver(ctx context.Context, proxyIP, port string) error {
	out, err := docker(ctx, nil, append(append([]string{"exec", "-u", "root"}, sysEnvArgs()...), sb.agent, "/bin/sh", "-c", ResolvConf, "sh", proxyIP)...)
	if err != nil {
		return fmt.Errorf("sandbox: pointing the agent's resolver at the proxy: %w", err)
	}
	if err := CheckResolvConf(string(out)); err != nil {
		return err
	}
	if err := checkEmbeddedDNS(ctx, sb.agent); err != nil {
		return err
	}
	return sb.selfTest(ctx, proxyIP, port)
}

// createProxy creates the proxy's container, not started: its image (pulled first when it's
// pinned by digest), under the run's runtime, read back.
func (sb *Sandbox) createProxy(ctx context.Context, image string, proxyEnv map[string]string, extra []string) error {
	rtArgs, err := RuntimeArgs(ctx)
	if err != nil {
		return err
	}
	pimage, pinned, err := proxyImage(image)
	if err != nil {
		return err
	}
	if pinned {
		if err := pullImage(ctx, pimage); err != nil {
			return err
		}
		pimage = digestOnly(pimage)
	}
	// The proxy runs as nobody, its root read-only: it writes only its out_dir and the writable
	// proxy mounts, in an anonymous volume (-v with no host path: Docker's, on the daemon's machine,
	// removed with the container), filled before it starts. It binds DNS, 80 and 443 with no
	// capability: its own network namespace lets unprivileged users bind ports from 53.
	pargs := append(append([]string{"create", "--name", sb.proxy, "--pull", "never"}, rtArgs...), sb.labels...)
	pargs = append(pargs,
		"--network", sb.egress,
		"--user", fmt.Sprintf("%d:%d", proxyUID, proxyUID),
		"--read-only", "--tmpfs", "/tmp", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--sysctl", "net.ipv4.ip_unprivileged_port_start=53",
		"-v", proxyRoot)
	pargs = append(pargs, extra...)
	pargs = append(pargs, resourceArgs(ProxyResources, daemonCPUs(ctx))...)
	pargs = append(pargs, envArgs(proxyEnv)...)
	pargs = append(pargs, "--entrypoint", proxyBinary, pimage, "-config-env")
	if _, err := docker(ctx, proxyEnv, pargs...); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such image") {
			return fmt.Errorf("sandbox: the proxy's image %s isn't on the Docker daemon (build it with make -C <sax>/images proxy-base, or set %s to one pinned by digest): %w", pimage, ProxyImageEnv, err)
		}
		return err
	}
	return checkRuntime(ctx, sb.proxy)
}

// InstallCA, run as root in the agent's environment with the run's CA on stdin, installs it and
// the bundle ProxyEnv points at (the system CAs plus the run's). Images built before the sandbox
// stopped using /etc/sax have it, empty: it goes. A newline goes between the two in the bundle (a
// system bundle that doesn't end with one would glue its last line to the CA's first). Each file
// is written beside its place and renamed in, so nothing reads one half-written.
const InstallCA = "rmdir /etc/sax 2>/dev/null; set -e; mkdir -p " + containerCADir + "; chmod 0755 " + containerCADir +
	"; cat > " + containerCA + ".tmp; { cat " + containerSystemCAs + "; echo; cat " + containerCA + ".tmp; } > " + containerCABundle + ".tmp" +
	"; chmod 0644 " + containerCA + ".tmp " + containerCABundle + ".tmp" +
	"; mv -f " + containerCA + ".tmp " + containerCA + "; mv -f " + containerCABundle + ".tmp " + containerCABundle

// NSSImport adds the run's CA to the agent's NSS database ($HOME/.pki/nssdb, nickname proxy,
// trust C,,), creating it if need be; an image without certutil has no Chromium to trust it, and
// is left alone. Images whose entrypoint also imported it in the background (sax/*-r2, chat 2)
// may hold the database for a moment: certutil is tried a few times.
const NSSImport = `command -v certutil >/dev/null 2>&1 || exit 0
db="$HOME/.pki/nssdb"
mkdir -p "$db"
i=0
while :; do
  { [ -e "$db/cert9.db" ] || certutil -d "sql:$db" -N --empty-password; } &&
    certutil -d "sql:$db" -A -t C,, -n proxy -i ` + containerCA + ` && exit 0
  i=$((i + 1))
  [ "$i" -lt 5 ] || exit 1
  sleep 0.2
done`

// ProxyEnv is the environment the agent gets for a proxy URL: the proxy variables and the CA
// settings (caVars), pointing at the CA and the bundle Start installs.
func ProxyEnv(proxyURL string) map[string]string {
	env := map[string]string{
		"HTTPS_PROXY": proxyURL,
		"HTTP_PROXY":  proxyURL,
		"https_proxy": proxyURL,
		"http_proxy":  proxyURL,
		"NO_PROXY":    "localhost,127.0.0.1",
		"no_proxy":    "localhost,127.0.0.1",
		"HOME":        containerHome,
		// Node 22's built-in fetch ignores the proxy variables without it.
		"NODE_USE_ENV_PROXY": "1",
	}
	for k, v := range caVars {
		env[k] = v
	}
	return env
}

// caVars are the trust settings ProxyEnv sets, each with the tool that reads it. Those a tool adds
// to its own roots name the run's CA; the others the bundle (the image's system CAs plus the
// run's CA), since each replaces the tool's trust set.
var caVars = map[string]string{
	"NODE_EXTRA_CA_CERTS": containerCA,       // Node and Bun add it to their roots, so the CA alone
	"SSL_CERT_FILE":       containerCABundle, // OpenSSL and what links it (Python's ssl, Ruby), Go
	"REQUESTS_CA_BUNDLE":  containerCABundle, // Python's requests
	"CURL_CA_BUNDLE":      containerCABundle, // curl
	"GIT_SSL_CAINFO":      containerCABundle, // git over HTTPS
	"AWS_CA_BUNDLE":       containerCABundle, // the AWS CLI and botocore (boto3)
	"PIP_CERT":            containerCABundle, // pip's --cert
	"CARGO_HTTP_CAINFO":   containerCABundle, // cargo's http.cainfo
	// gRPC core's roots (Python's, Ruby's, PHP's and C++'s grpc), else a file it ships.
	"GRPC_DEFAULT_SSL_ROOTS_FILE_PATH": containerCABundle,
	"DENO_CERT":                        containerCA,       // Deno's --cert, added to its roots
	"HEX_CACERTS_PATH":                 containerCABundle, // Elixir's Hex, else a bundle it ships
	"NIX_SSL_CERT_FILE":                containerCABundle, // Nix
	"HTTPLIB2_CA_CERTS":                containerCABundle, // Python's httplib2, else a bundle it ships
	"BUNDLE_SSL_CA_CERT":               containerCABundle, // Bundler's ssl_ca_cert
	// npm's cafile, over a project's .npmrc one, which would replace Node's roots and with them
	// NODE_EXTRA_CA_CERTS (Yarn 1 and pnpm read npm_config_ too). No YARN_ variable: Yarn 2 and
	// later refuse one they don't know, and Yarn 2 and 3 named the setting otherwise.
	"NPM_CONFIG_CAFILE": containerCABundle,
}

// waitForCA waits for the proxy to write ca.pem, failing early if the proxy container exits, and
// keeps a copy at caPath, in the run folder.
func (sb *Sandbox) waitForCA(ctx context.Context, caPath string, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	for i := 0; ; i++ {
		b, err := readProxyOut(ctx, sb.proxy, "ca.pem")
		if err == nil && bytes.Contains(b, []byte("-----END CERTIFICATE-----")) {
			if err := os.WriteFile(caPath, b, 0o600); err != nil {
				return nil, fmt.Errorf("sandbox: %w", err)
			}
			return b, nil
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) && ctx.Err() == nil {
			return nil, err
		}
		if i%5 == 4 {
			out, err := docker(ctx, nil, "inspect", "-f", "{{.State.Running}} {{.State.ExitCode}}", sb.proxy)
			if err != nil {
				return nil, err
			}
			if f := strings.Fields(string(out)); len(f) == 2 && f[0] == "false" {
				logs, _ := dockerCombined(ctx, "logs", "--tail", "20", sb.proxy)
				return nil, fmt.Errorf("sandbox: the proxy exited (code %s) before writing ca.pem: %s", f[1], strings.TrimSpace(string(logs)))
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("sandbox: the proxy didn't write ca.pem within %s", timeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Exec runs argv in the agent container as user agent. A non-zero exit is reported in
// ExitCode, not as an error; the error is for failures to run the command at all.
// Canceling ctx stops the docker CLI; the process in the container lives until Stop.
func (s *Sandbox) Exec(ctx context.Context, argv []string, opt ExecOptions) (ExecResult, error) {
	return s.exec(ctx, "agent", containerWork, argv, opt, !opt.AgentSession)
}

// exec runs argv in the agent container as user. Traced, it runs through a shim (gvShim) that
// names the exec session's root, so the trace marks sax's own sessions (an Exec without
// ExecOptions.AgentSession) and has the root's exit; inPlace keeps the command that root (sax's
// own commands), else it runs in a child whose exit the kernel reports (the agent's sessions).
func (s *Sandbox) exec(ctx context.Context, user, dir string, argv []string, opt ExecOptions, inPlace bool) (ExecResult, error) {
	if s.trace == nil || len(argv) == 0 {
		return dockerExec(ctx, s.agent, user, dir, argv, opt)
	}
	from := time.Now()
	res, err := dockerExec(ctx, s.agent, user, dir, gvShim(argv, inPlace), opt)
	to := time.Now()
	pid, rest, ok := gvCutPID(res.Stderr)
	if !ok {
		return res, err
	}
	res.Stderr = rest
	s.trace.execEnded(pid, from, to, !opt.AgentSession, err == nil, res.ExitCode)
	return res, err
}

// Stop saves the proxy's files to RunDir/proxy/out (never the SecretFiles, which hold real tokens)
// and copies the writable proxy mounts back to the host, then removes both containers (the proxy's
// with its config and its volume) and both networks (and a proxy.json or secret file an older sax
// left in the run folder). It's safe to call more than once and on
// a partly started sandbox: the files are saved once; the rest of RunDir is left as it is.
func (s *Sandbox) Stop(ctx context.Context) error {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	defer func() {
		_ = os.Remove(filepath.Join(s.runDir, "proxy", "proxy.json"))
		for _, f := range SecretFiles {
			_ = os.Remove(filepath.Join(s.ProxyOut(), f))
		}
	}()
	if s.trace != nil {
		s.trace.setStopping(true)
	}
	var errs []error
	if !s.saved.Load() && s.proxy != "" {
		switch err := saveProxyOut(ctx, s.proxy, s.ProxyOut()); {
		case errors.Is(err, errProxyOutGone) && !s.proxyStarted.Load():
			// A proxy that never started has no files to lose.
		case err != nil:
			// For a started proxy, a container gone is its files lost: a file missing from the
			// run folder then reads as this failure, never as one the proxy never wrote.
			s.saveErr = err
			errs = append(errs, err)
		}
		for _, m := range s.proxyMounts {
			if m.ReadOnly {
				continue
			}
			if _, err := copyFrom(ctx, s.proxy, m.Container, m.Host, nil); err != nil && !proxyGone(err) {
				errs = append(errs, fmt.Errorf("sandbox: copying the proxy's %s back: %w", m.Container, err))
			}
		}
		s.saved.Store(true)
	}
	for _, c := range []string{s.agent, s.proxy} {
		if out, err := dockerCombined(ctx, "rm", "-f", "-v", c); err != nil && !notFound(out) {
			errs = append(errs, fmt.Errorf("sandbox: removing %s: %v: %s", c, err, strings.TrimSpace(string(out))))
		}
	}
	nets := []string{s.internal, s.egress}
	if s.sharedNet {
		nets = nets[1:]
	}
	for _, n := range nets {
		if out, err := dockerCombined(ctx, "network", "rm", n); err != nil && !notFound(out) {
			errs = append(errs, fmt.Errorf("sandbox: removing network %s: %v: %s", n, err, strings.TrimSpace(string(out))))
		}
	}
	if s.trace != nil {
		// The agent's container is gone: its trace ends with it (drained, bounded).
		s.trace.finish()
		s.traceL.unregister(s.trace.id)
	}
	return errors.Join(errs...)
}

// ProxyOut is RunDir/proxy/out: ca.pem from Start, and the proxy's files (requests.jsonl,
// issued.json…) once Stop saved them.
func (s *Sandbox) ProxyOut() string { return filepath.Join(s.runDir, "proxy", "out") }

// proxyGone says whether a copy from the proxy's container failed because it (or the path)
// isn't there: a partly started sandbox.
func proxyGone(err error) bool {
	return cpPathMissing(err.Error()) || cpContainerGone(err.Error())
}

// cpPathMissing says whether a docker cp failed because the path isn't in the container, in
// the words of the CLIs sax supports: Docker 23 and later ("Could not find the file … in
// container"), older Docker ("No such container:path"), and Podman ("could not be found on
// container" from its own CLI; a bare "no such file or directory" from its Docker API, which the
// docker CLI prints after "Error response from daemon: "). TestCopyErrorWords holds each.
func cpPathMissing(msg string) bool {
	return strings.Contains(msg, "Could not find the file") || strings.Contains(msg, "No such container:path") ||
		strings.Contains(msg, "could not be found on container") ||
		strings.Contains(msg, "Error response from daemon: no such file or directory")
}

// cpContainerGone says whether a docker command failed because the container isn't there:
// Docker's "No such container: <name>", Podman's "no container with name or ID".
func cpContainerGone(msg string) bool {
	return (strings.Contains(msg, "No such container") && !strings.Contains(msg, "No such container:path")) ||
		strings.Contains(msg, "no container with name or ID")
}

// ProxyURL is the proxy's URL as the agent sees it.
func (s *Sandbox) ProxyURL() string { return s.proxyURL }

// Containers names the agent's and the proxy's containers.
func (s *Sandbox) Containers() (agent, proxy string) { return s.agent, s.proxy }

func notFound(out []byte) bool {
	o := strings.ToLower(string(out))
	return strings.Contains(o, "no such") || strings.Contains(o, "not found")
}

// ProxyPort reads the port from the proxy config's "listen" (default 3128).
func ProxyPort(config []byte) (string, error) {
	var c struct {
		Listen string `json:"listen"`
	}
	if err := json.Unmarshal(config, &c); err != nil {
		return "", fmt.Errorf("sandbox: proxy config: %w", err)
	}
	if c.Listen == "" {
		return "3128", nil
	}
	_, port, err := net.SplitHostPort(c.Listen)
	if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", fmt.Errorf("sandbox: proxy config: listen %q: want host:port or :port, a port from 1 to 65535", c.Listen)
	}
	return port, nil
}

// envArgs passes variables by name only (-e KEY), with the values in the docker CLI's own
// environment, so they never appear in a process list.
func envArgs(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var args []string
	file := false
	for _, k := range keys {
		if cliKey(k) {
			file = true
			continue
		}
		args = append(args, "-e", k)
	}
	if file {
		args = append(args, "--env-file", envFileFD)
	}
	return args
}

// envFileFD is where the docker CLI reads the variables it reads itself (cliKey) for the
// container: a pipe (attachEnv), never a file on disk or argv.
const envFileFD = "/dev/fd/3"

// cliKey reports whether the docker CLI itself reads a variable (its config's HOME, its proxy,
// its daemon, its TLS roots, the dynamic loader's): the container's value for it goes through
// the env-file pipe, so it never changes the CLI's own behaviour.
func cliKey(k string) bool {
	switch strings.ToUpper(k) {
	case "HOME", "PATH", "TMPDIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR", "USER",
		// The Go runtime's (the docker CLI is a Go program).
		"GODEBUG", "GOGC", "GOMEMLIMIT", "GOMAXPROCS", "GOTRACEBACK":
		return true
	}
	// DOCKER_HOST=ssh:// runs ssh, which reads SSH_*; XDG_* move the CLI's config.
	for _, p := range []string{"DOCKER_", "LD_", "DYLD_", "SSH_", "XDG_"} {
		if strings.HasPrefix(strings.ToUpper(k), p) {
			return true
		}
	}
	return false
}

// envKeyRE is a variable name the container can be given.
var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CheckEnv refuses a variable name that isn't one (a "=" would put its value on argv) and a value
// the docker CLI can't carry (a NUL; a newline in one of the CLI's own variables, which go
// through an env file).
func CheckEnv(env map[string]string) error {
	for k, v := range env {
		if !envKeyRE.MatchString(k) {
			return fmt.Errorf("sandbox: %q isn't a variable name (letters, digits and _, not starting with a digit)", k)
		}
		if strings.ContainsRune(v, 0) || cliKey(k) && strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("sandbox: variable %s's value has a character it can't carry", k)
		}
	}
	return nil
}

// attachEnv gives cmd, a docker CLI command whose arguments came from envArgs(env), the
// container's variables: the rest of them in its own environment (ours plus env, later entries
// winning in os/exec), the CLI's own (cliKey) through a pipe at envFileFD. It returns what to
// call once the command has started.
func attachEnv(cmd *exec.Cmd, env map[string]string) (started func(), err error) {
	if err := CheckEnv(env); err != nil {
		return nil, err
	}
	e := os.Environ()
	var file bytes.Buffer
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if cliKey(k) {
			file.WriteString(k + "=" + env[k] + "\n")
			continue
		}
		e = append(e, k+"="+env[k])
	}
	cmd.Env = e
	if file.Len() == 0 {
		return func() {}, nil
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{r} // fd 3
	go func() {
		_, _ = w.Write(file.Bytes())
		w.Close()
	}()
	return func() { r.Close() }, nil
}

func docker(ctx context.Context, env map[string]string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	started := func() {}
	if env != nil {
		var err error
		if started, err = attachEnv(cmd, env); err != nil {
			return nil, err
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Start()
	started()
	if err == nil {
		err = cmd.Wait()
	}
	if err != nil {
		verb := args[0]
		if len(args) > 1 && (verb == "network" || verb == "container") {
			verb += " " + args[1]
		}
		return stdout.Bytes(), fmt.Errorf("sandbox: docker %s: %v: %s", verb, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func dockerCombined(ctx context.Context, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, "docker", args...).CombinedOutput()
}

// embeddedDNSCheck asks Docker's embedded resolver (127.0.0.11) for a public name from inside the
// agent's container, on its internal network: it must not answer, or a lookup would leave the
// sandbox unrecorded (an engine that forwards internal networks' lookups). It prints "answered"
// when an answer with records comes; it needs python3 (exit 127 without it).
const embeddedDNSCheck = `import socket, struct, sys
q = struct.pack(">HHHHHH", 0x5341, 0x0100, 1, 0, 0, 0) + b"\x07example\x03com\x00" + struct.pack(">HH", 1, 1)
addr = (sys.argv[1], int(sys.argv[2]) if len(sys.argv) > 2 else 53)
def answered(r):
    return len(r) >= 12 and r[3] & 15 == 0 and struct.unpack(">H", r[6:8])[0] > 0
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.settimeout(2)
try:
    s.sendto(q, addr)
    if answered(s.recv(512)):
        print("answered")
        sys.exit(0)
except OSError:
    pass
try:
    t = socket.create_connection(addr, timeout=2)
    t.sendall(struct.pack(">H", len(q)) + q)
    n, r = struct.unpack(">H", t.recv(2))[0], b""
    while len(r) < n:
        c = t.recv(n - len(r))
        if not c:
            break
        r += c
    if answered(r):
        print("answered")
except (OSError, struct.error):
    pass
`

// checkEmbeddedDNS refuses an engine whose embedded resolver answers public names on the agent's
// internal network (embeddedDNSCheck). An image without python3 isn't checked.
func checkEmbeddedDNS(ctx context.Context, agent string) error {
	out, err := exec.CommandContext(ctx, "docker", append(append([]string{"exec", "-u", "root"}, sysEnvArgs()...), agent, "/usr/bin/python3", "-I", "-c", embeddedDNSCheck, "127.0.0.11")...).Output()
	return embeddedDNSVerdict(out, err)
}

// embeddedDNSVerdict is checkEmbeddedDNS's answer from the check's output and exec error: only an
// image without python3 (exit 126 or 127) goes unchecked; any other failure (the daemon's, a
// canceled context, the check's own) is an error, never "not answered".
func embeddedDNSVerdict(out []byte, err error) error {
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && (ee.ExitCode() == 126 || ee.ExitCode() == 127) {
			return nil
		}
		return fmt.Errorf("sandbox: checking the embedded DNS on the agent's network: %v", err)
	}
	if strings.TrimSpace(string(out)) == "answered" {
		return fmt.Errorf("sandbox: this Docker Engine's embedded DNS answers public names on an internal network, so the agent's lookups could leave unrecorded: upgrade Docker Engine")
	}
	return nil
}

// checkImage refuses an image name docker would read as a flag (it follows the options, with no
// "--" before it).
func checkImage(images ...string) error {
	for _, img := range images {
		if strings.HasPrefix(img, "-") {
			return fmt.Errorf("sandbox: image %q starts with \"-\"", img)
		}
	}
	return nil
}

// cliFailure reports whether a docker exec's exit is the docker CLI's own failure, not the
// command's: exit 1 or 125 with stderr starting as the CLI's errors do (the daemon's refusal, a
// daemon it can't reach).
func cliFailure(code int, stderr []byte) bool {
	if code != 1 && code != 125 {
		return false
	}
	for _, p := range []string{"Error response from daemon", "Cannot connect to the Docker daemon", "error during connect"} {
		if bytes.HasPrefix(stderr, []byte(p)) {
			return true
		}
	}
	return false
}
