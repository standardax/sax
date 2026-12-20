package sandbox

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/proctrace"
)

// Capabilities are what a backend can guarantee. sax refuses a case that needs one its backend
// lacks, before the run and in validate, rather than run it half-guarded. A backend claims a
// capability only when it enforces it.
type Capabilities struct {
	// StrictEgress means both that the agent has no route out but the proxy and that the proxy
	// runs outside the agent's reach (it can't stop it or read its config). Without it, sax
	// refuses a case with credentials, guards or vendor spend caps (Limits.VendorUSD, Charges), and
	// every case needs the strict sandbox: such a backend runs no case.
	StrictEgress bool
	// Sidecars means containers beside the agent on its private network (the backend also
	// implements SidecarBackend). Without it, sax refuses a case with services, a browser, a
	// simulated person, or an inbox provider that runs a sidecar (Mailpit).
	Sidecars bool
	// SealedSidecars means the sidecars have no way out at all, DNS included, so a sidecar that
	// runs code the agent sends (World.Browser's Chromium and its Playwright server, the
	// simulated person's browser, which opens the agent's pages) can't carry data around the
	// proxy. Without it, sax refuses a case with a browser or a simulated person; services and
	// inboxes, which run no code of the agent's, still run.
	SealedSidecars bool
	// OfflineExec means RunOffline works: a fresh container with no network, for Record.Exec.
	// Without it, Record.Exec exits -1 with a note.
	OfflineExec bool
	// ProxyMounts means host directories the proxy alone can read (or write), never the agent
	// (Spec.ProxyMounts): sax fix's cassette and candidate pages. Without it, sax fix and any run
	// with a replay arm are refused.
	ProxyMounts bool
	// ProcessLimit means the agent's container's processes are capped (Resources.PIDs, run's
	// -agent-resources pids). Without it, a run notes that they aren't; memory and CPUs every
	// backend maps.
	ProcessLimit bool
	// IsolatedSidecars means a sidecar can run as the user its spec names (Sidecar.User) with the
	// host files it names in place before it starts (Sidecar.Files), and the agent can't see a
	// sidecar's processes, environment or files, while it reaches a sidecar's ports and a sidecar
	// reaches the proxy. Without it, sax refuses a local MCP server meant to run in its own
	// sidecar, and StartSidecars refuses a sidecar with User or Files.
	IsolatedSidecars bool

	// The optional interfaces. Each flag says the backend's Instance (or, for the sidecar ones,
	// its Sidecars) implements that interface, and the runner reads the flag before a run, not
	// a type assertion during it. A backend claims a flag exactly when it implements the
	// interface: CheckInstance and CheckSidecarGroup refuse a claim it doesn't keep, and the
	// conformance suite (sandboxtest) also fails an interface it implements but doesn't claim.

	// RootExec: its Instance is a RootExecer. Without it, a case with World.SetupFiles is refused.
	RootExec bool
	// SidecarLogs: its Sidecars are a SidecarLogger. Without it, services' logs aren't kept.
	SidecarLogs bool
	// AgentAddr: its Instance is an AgentAddresser, which reports the agent's address on the run's
	// private network: the one peer a local MCP server's sidecar takes connections from.
	AgentAddr bool
	// ProcessTrace: its Instance is a ProcessTracer: the agent's processes, their starts and
	// exits, are recorded outside the agent's reach, and the run folder keeps them
	// (processes.jsonl). Without it, what ran is read from the harness's shell text alone. It may
	// depend on the host (a Docker daemon's runtime and its configuration): such a backend claims
	// it only through HostCapabler, never in Capabilities.
	ProcessTrace bool
}

// HostCapabler is a Backend whose capabilities depend on the host it would run on now (a Docker
// daemon's runtime and its configuration). The runner reads them before each run, through
// CapabilitiesOn; validate reads the static Capabilities.
type HostCapabler interface {
	// HostCapabilities are Capabilities plus what the host's configuration allows now
	// (ProcessTrace), and notes saying why a capability that depends on the host isn't claimed
	// ("process trace off: ..."), for the run's notes. A configuration that doesn't allow one is
	// a note, never an error: the error is for a host that can't be asked.
	HostCapabilities(ctx context.Context) (Capabilities, []string, error)
}

// CapabilitiesOn is what b guarantees on the host it would run on now: HostCapabilities for a
// HostCapabler, else Capabilities with no notes.
func CapabilitiesOn(ctx context.Context, b Backend) (Capabilities, []string, error) {
	if h, ok := b.(HostCapabler); ok {
		return h.HostCapabilities(ctx)
	}
	return b.Capabilities(), nil, nil
}

// ProcessTracer is an Instance whose agent's processes are traced (Capabilities.ProcessTrace).
// A backend that claims it has the trace recording when Start returns, or fails Start: a claim
// it can't keep is a setup error, never a run judged without it. The trace's source is the
// sandbox's kernel (or the backend's equivalent), held outside the agent's environment: nothing
// the agent runs can read, write or feed it. It holds every process of the agent's container,
// sax's own commands among them: those of an Exec without ExecOptions.AgentSession, and their
// descendants, are marked Sax. Each KillProcesses and Kill is a Kill window in it, and the
// processes they ended are marked EndedBy "sax". It never holds an environment.
type ProcessTracer interface {
	// ProcessTrace is the trace so far: all of it once Stop returns (complete when nothing was
	// lost and the stream ended with the sandbox). It must keep working after Stop. Its
	// processes' times are on the sandbox's clock, its Kills' on the host's.
	ProcessTrace(ctx context.Context) (*proctrace.Trace, error)
}

// CheckInstance refuses an Instance that lacks an optional interface c claims for it.
func CheckInstance(c Capabilities, in Instance) error {
	var missing []string
	claim := func(on, has bool, name string) {
		if on && !has {
			missing = append(missing, name)
		}
	}
	_, root := in.(RootExecer)
	_, aa := in.(AgentAddresser)
	_, pt := in.(ProcessTracer)
	claim(c.RootExec, root, "RootExecer")
	claim(c.AgentAddr, aa, "AgentAddresser")
	claim(c.ProcessTrace, pt, "ProcessTracer")
	if len(missing) > 0 {
		return fmt.Errorf("sandbox: the backend claims what its sandbox doesn't implement: %s", strings.Join(missing, ", "))
	}
	return nil
}

// CheckSidecarGroup refuses Sidecars that lack an optional interface c claims for them.
func CheckSidecarGroup(c Capabilities, g Sidecars) error {
	var missing []string
	if _, ok := g.(SidecarLogger); c.SidecarLogs && !ok {
		missing = append(missing, "SidecarLogger")
	}
	if len(missing) > 0 {
		return fmt.Errorf("sandbox: the backend claims what its sidecars don't implement: %s", strings.Join(missing, ", "))
	}
	return nil
}

// Implemented are the optional-interface capabilities in and g implement (g may be nil): what a
// stand-in for a backend (a test's) claims, and what the conformance suite holds a backend's
// claims to.
func Implemented(in Instance, g Sidecars) Capabilities {
	var c Capabilities
	_, c.RootExec = in.(RootExecer)
	_, c.AgentAddr = in.(AgentAddresser)
	_, c.ProcessTrace = in.(ProcessTracer)
	if g != nil {
		_, c.SidecarLogs = g.(SidecarLogger)
	}
	return c
}

// Optional is c with only its optional-interface flags.
func (c Capabilities) Optional() Capabilities {
	return Capabilities{RootExec: c.RootExec, SidecarLogs: c.SidecarLogs, AgentAddr: c.AgentAddr, ProcessTrace: c.ProcessTrace}
}

// Missing names the capabilities c lacks of need, for messages ("strict egress, sidecars").
func (c Capabilities) Missing(need Capabilities) []string {
	var out []string
	if need.StrictEgress && !c.StrictEgress {
		out = append(out, "strict egress")
	}
	if need.Sidecars && !c.Sidecars {
		out = append(out, "sidecars")
	}
	if need.SealedSidecars && !c.SealedSidecars {
		out = append(out, "sealed sidecars")
	}
	if need.OfflineExec && !c.OfflineExec {
		out = append(out, "offline exec")
	}
	if need.ProxyMounts && !c.ProxyMounts {
		out = append(out, "proxy mounts")
	}
	if need.ProcessLimit && !c.ProcessLimit {
		out = append(out, "process limit")
	}
	if need.IsolatedSidecars && !c.IsolatedSidecars {
		out = append(out, "isolated sidecars")
	}
	if need.AgentAddr && !c.AgentAddr {
		out = append(out, "agent address")
	}
	if need.RootExec && !c.RootExec {
		out = append(out, "root exec")
	}
	if need.ProcessTrace && !c.ProcessTrace {
		out = append(out, "process trace")
	}
	return out
}

// Execer runs commands in the agent's environment: what a harness's session needs.
type Execer interface {
	Exec(ctx context.Context, argv []string, opt ExecOptions) (ExecResult, error)
}

// Instance is one running sandbox, transport-neutral: the runner reaches the agent's world only
// through it. An Instance may also implement the optional interfaces (RootExecer,
// AgentAddresser, ProcessTracer), each claimed by its backend's Capabilities.
type Instance interface {
	Execer
	// CopyIn copies a host file or directory into the agent's environment at path.
	CopyIn(ctx context.Context, host, path string) error
	// CopyOut copies the agent's path (a file, or a directory's contents) to host, creating it.
	CopyOut(ctx context.Context, path, host string) error
	// CopyOutOmitting is CopyOut leaving out the entries omit names (slash-separated, relative
	// to path), never written: the run's snapshots leave out dependency and cache folders. The
	// runner still removes what a copy wrote anyway (runner.pruneDependencies).
	CopyOutOmitting(ctx context.Context, path, host string, omit func(rel string) bool) error
	// CopySkipped is how many files CopyOut (or CopyOutOmitting) skipped since it was last asked,
	// files it can't copy (a FIFO, a socket, a device), for the run's notes.
	CopySkipped() int
	// ReadProxyFile reads one of the proxy's output files, the names in ProxyFiles:
	// requests.jsonl, issued.json, passed-tokens.json, rotated-tokens.json, ca.pem, spend.json and
	// tool-calls.jsonl (fs.ErrNotExist while the proxy hasn't written one). Any other name is an
	// error. It must keep working after Stop for every file but the SecretFiles (which Stop
	// removes, never saved): the
	// runner reads the harness's late requests from requests.jsonl once the sandbox is gone.
	// Docker's files are in the run folder; a backend whose Stop destroys the proxy's state keeps
	// a copy first.
	ReadProxyFile(ctx context.Context, name string) ([]byte, error)
	// Kill stops every process of the agent at once; the proxy keeps running. An agent already
	// stopped or gone counts as killed: Kill again is not an error.
	Kill(ctx context.Context) error
	// KillProcesses stops every process of the agent's user, keeping the agent's environment up
	// for Grade's commands (whose own processes, its init's, aren't the agent's user's), and
	// checks that none is left. The runner calls it before collecting the record and before each
	// grading command, so nothing the agent left running
	// acts after its session unrecorded, or forges or reads grading's files.
	KillProcesses(ctx context.Context) error
	// StopProxy stops the proxy gracefully before Stop: SIGTERM, then up to grace for the
	// requests in flight (an MCP OAuth refresh) to finish. Its files stay readable
	// (ReadProxyFile) until Stop. The runner calls it before reading the proxy's refreshed
	// tokens. Stopping a stopped proxy is not an error.
	StopProxy(ctx context.Context, grace time.Duration) error
	// WriteHostSpend replaces the running proxy's HostSpendFile with b: what the host's
	// Grader.Client has spent and holds reserved under the run's vendor cap, so the proxy and the
	// host share one cap.
	WriteHostSpend(ctx context.Context, b []byte) error
	// Stop removes the sandbox and the proxy, the proxy's config and its SecretFiles (the real
	// tokens it passed the agent, an MCP OAuth credential's refreshed tokens). It must be safe to call more than once, and on a partly
	// started sandbox.
	Stop(ctx context.Context) error
}

// Backend starts sandboxes. Backends register with Register, from an init in this package or in
// a package below sax's import path (Go's internal rule): a nested module such as
// backends/modal, which a suite opts into with a blank import.
type Backend interface {
	// Name is the backend's name, as SandboxBackend, -sandbox and sax.lock choose it.
	Name() string
	// Capabilities are what the backend guarantees; sax refuses what needs one it lacks.
	Capabilities() Capabilities
	// Start starts the agent's environment and launches the backend's own proxy from
	// s.ProxyConfig. The config holds the credentials' real values: it is never written to the
	// host's disk, and never where the agent can read it.
	Start(ctx context.Context, s Spec) (Instance, error)
	// RunOffline runs one command in a fresh environment with no network (Capabilities.OfflineExec).
	RunOffline(ctx context.Context, s OfflineSpec) (ExecResult, error)
}

// AgentAddresser is an Instance that reports the agent's address on the run's private network,
// as a sidecar sees the agent's connections come from it (Capabilities.AgentAddr).
type AgentAddresser interface {
	AgentAddr(ctx context.Context) (netip.Addr, error)
}

// HostSpendFile is where every backend's proxy reads the host's spend (proxy.Config's
// HostSpendFile): beside its out_dir, out of the agent's reach.
const HostSpendFile = "/sax/host-spend.json"

// ProxyFiles are the proxy's output files an Instance may read.
var ProxyFiles = []string{"requests.jsonl", "issued.json", "passed-tokens.json", "rotated-tokens.json", "ca.pem", "spend.json", "tool-calls.jsonl",
	"record-error.json", "record-status.json", "provider-waits.jsonl", "dns.jsonl", "harness-spend.json"}

// SecretFiles are the proxy's files that hold real values: the real tokens it passed the agent
// (passed-tokens.json) and an MCP OAuth credential's refreshed tokens (rotated-tokens.json). The
// runner reads them before Stop; they're never saved to the run folder, and Stop removes them.
var SecretFiles = []string{"passed-tokens.json", "rotated-tokens.json"}

// SecretFile reports whether name is one of SecretFiles.
func SecretFile(name string) bool {
	for _, f := range SecretFiles {
		if f == name {
			return true
		}
	}
	return false
}

// ProxyFileFrom is an Instance that reads one of the proxy's files from an offset: what's past off
// (nothing when the file is no longer), at most the whole file's limit in all. A missing file is
// fs.ErrNotExist; the SecretFiles are never read this way. The runner reads requests.jsonl so as
// it grows, instead of copying it whole on every look (it's up to 512 MiB).
type ProxyFileFrom interface {
	ReadProxyFileFrom(ctx context.Context, name string, off int64) ([]byte, error)
}

func proxyFileOK(name string) error {
	for _, f := range ProxyFiles {
		if f == name {
			return nil
		}
	}
	return fmt.Errorf("sandbox: %q isn't one of the proxy's files", name)
}

var (
	regMu    sync.Mutex
	backends = map[string]Backend{}
)

// Register adds a backend, replacing one of the same name. The package is internal, so only
// packages below sax's import path can call it: this package's init (Docker), or a nested
// module's (backends/modal), which a suite's blank import runs.
func Register(b Backend) {
	regMu.Lock()
	defer regMu.Unlock()
	backends[b.Name()] = b
}

// Unregister removes a backend (for tests).
func Unregister(name string) {
	regMu.Lock()
	defer regMu.Unlock()
	delete(backends, name)
}

// DefaultBackend is the backend when none is chosen.
const DefaultBackend = "docker"

// Lookup is the backend of that name ("" for the default).
func Lookup(name string) (Backend, error) {
	if name == "" {
		name = DefaultBackend
	}
	regMu.Lock()
	b := backends[name]
	regMu.Unlock()
	if b == nil {
		return nil, fmt.Errorf("unknown sandbox backend %q: %s", name, strings.Join(Backends(), ", "))
	}
	return b, nil
}

// Backends are the registered backends' names, sorted.
func Backends() []string {
	regMu.Lock()
	defer regMu.Unlock()
	return slices.Sorted(maps.Keys(backends))
}

func init() { Register(Docker{}) }

// Docker is the default backend: the docker CLI (Docker 28 or later, Docker Desktop 4.39 or later,
// OrbStack too), an internal network with no route out and no address of the host's, and the
// proxy in its own container. Podman isn't supported: rootless
// Podman starts and isolates the agent, but real runs fail (the proxy's files can't be copied out
// once it stops), and its socket can mount the host's home folder.
type Docker struct{}

// Name is "docker".
func (Docker) Name() string { return "docker" }

// Capabilities are all of them but ProcessTrace: strict egress, sealed and isolated sidecars,
// offline exec, proxy mounts and every other optional interface.
func (Docker) Capabilities() Capabilities {
	return Capabilities{StrictEgress: true, Sidecars: true, SealedSidecars: true, OfflineExec: true, ProxyMounts: true, ProcessLimit: true,
		IsolatedSidecars: true, RootExec: true, SidecarLogs: true, AgentAddr: true}
}

// HostCapabilities are Capabilities, plus ProcessTrace when the run's containers run under
// gVisor and its runtime's pod-init config traces processes into a socket sax can hold
// (docs/run/remote-docker.md, "gVisor's process trace"): sax runs on Linux beside a local daemon,
// the config enables the points and context fields the trace needs, and the socket's directory
// is sax's user's alone. Under gVisor, a note says why it isn't claimed; under runc there's none.
func (d Docker) HostCapabilities(ctx context.Context) (Capabilities, []string, error) {
	c := d.Capabilities()
	rt, err := dockerRuntime(ctx)
	if err != nil || !rt.GVisor {
		return c, nil, nil // Start reports a runtime it can't use
	}
	if _, off := gvTraceProbe(ctx, rt); off != "" {
		return c, []string{"process trace off: " + off}, nil
	}
	c.ProcessTrace = true
	return c, nil, nil
}

var _ HostCapabler = Docker{}

// Start starts the agent's and the proxy's containers (Start). A traced sandbox (gVisor's
// process trace) is a ProcessTracer; any other isn't.
func (Docker) Start(ctx context.Context, s Spec) (Instance, error) {
	sb, err := Start(ctx, s)
	if err != nil {
		return nil, err
	}
	if sb.trace != nil {
		return &tracedSandbox{sb}, nil
	}
	return sb, nil
}

// tracedSandbox is a Docker sandbox whose agent's processes gVisor traces: a ProcessTracer, with
// every other interface of *Sandbox kept.
type tracedSandbox struct{ *Sandbox }

// ProcessTrace is the trace so far: all of it once Stop returned (ProcessTracer).
func (t *tracedSandbox) ProcessTrace(context.Context) (*proctrace.Trace, error) {
	return t.trace.trace(t.agentUID), nil
}

var _ ProcessTracer = (*tracedSandbox)(nil)

// RunOffline runs one command in a fresh container with no network (RunOffline).
func (Docker) RunOffline(ctx context.Context, s OfflineSpec) (ExecResult, error) {
	return RunOffline(ctx, s)
}

// ProxyMountDir is where proxy mounts go in the proxy's environment: each Spec.ProxyMounts
// container path is below it.
const ProxyMountDir = "/sax/mnt"

// CheckProxyMounts refuses proxy mounts a backend shouldn't make: a relative or missing host
// directory, or a path in the proxy's environment outside ProxyMountDir, or given twice.
func CheckProxyMounts(ms []Mount) error {
	seen := map[string]bool{}
	for _, m := range ms {
		if !filepath.IsAbs(m.Host) || strings.ContainsAny(m.Host, ":,") {
			return fmt.Errorf("sandbox: proxy mount %q: the host path must be absolute, without a colon or comma", m.Host)
		}
		if fi, err := os.Stat(m.Host); err != nil || !fi.IsDir() {
			return fmt.Errorf("sandbox: proxy mount %s is not a directory", m.Host)
		}
		c := path.Clean(m.Container)
		if c != m.Container || !strings.HasPrefix(c, ProxyMountDir+"/") || strings.ContainsAny(c, ":,") {
			return fmt.Errorf("sandbox: proxy mount %q: the proxy's path must be below %s", m.Container, ProxyMountDir)
		}
		if seen[c] {
			return fmt.Errorf("sandbox: proxy mount %s appears twice", c)
		}
		seen[c] = true
	}
	return nil
}
