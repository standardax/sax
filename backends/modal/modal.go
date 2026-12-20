// Package modal is sax's Modal sandbox backend: each run's agent environment is a Modal sandbox,
// with sax's proxy in a sidecar beside it. A suite opts in with a blank import, which registers
// the backend "modal", and chooses it with -sandbox modal, sax.SandboxBackend("modal") or
// sax.lock:
//
//	import _ "github.com/standardax/sax/backends/modal"
//
// The package is a module of its own, so Modal's SDK stays out of sax's core module; it imports sax's
// internal/sandbox, which Go allows a package below sax's import path.
//
// One run is one Modal sandbox:
//
//   - the main container runs the agent's image, idle (sleep infinity), with an outbound policy
//     that blocks every route out; every command runs in it through exec as the agent's user,
//     with every capability dropped (setpriv), and Modal's own variables taken out of its
//     environment;
//   - the proxy runs in a sidecar named proxy, from the proxy's base image, with its config
//     (every real value) in that sidecar's environment only (internal/proxyenv), listening on
//     one port; main reaches it by name, and nothing else outside;
//   - the run's services and inboxes are further sidecars, each with an empty CIDR allowlist;
//   - before Start returns, a self-test run as the agent proves a direct connection and a DNS
//     lookup fail and the proxy answers; a run whose sandbox fails it is refused.
//
// Files move as tar over exec (Modal's exec carries stdin in chunks), and the proxy's files are
// read with exec in its sidecar; Stop keeps a copy of them in the run folder, as Docker's proxy
// writes them there, but never the SecretFiles (passed-tokens.json, rotated-tokens.json).
//
// Images come from a registry Modal pulls: sax's own (sax/<name>:<tag>) are taken from
// SAX_MODAL_REGISTRY (default ghcr.io/standardax) as <registry>/sax-<name>:<tag>, linux/amd64
// (make -C images push); any other image is pulled as named.
//
// The Modal token: SAX_MODAL_TOKEN_ID and SAX_MODAL_TOKEN_SECRET name it as secret references
// (a variable's name, or op://, gcpsm://), resolved on the host only; with neither set, Modal's
// own MODAL_TOKEN_ID and MODAL_TOKEN_SECRET or ~/.modal.toml. The token never enters a sandbox.
package modal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"time"

	modal "github.com/modal-labs/modal-client/go"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/secrets"
)

func init() { sandbox.Register(Backend{}) }

// Name is the backend's name.
const Name = "modal"

// Backend is the Modal sandbox backend.
type Backend struct{}

// Name is "modal".
func (Backend) Name() string { return Name }

// Capabilities: strict egress (main's outbound policy blocks every route, and the self-test
// proves it), sidecars (in the same sandbox), offline exec (a sandbox with block_network) and
// proxy mounts (copied into the proxy's sidecar, and back at Stop). Not sealed sidecars: a
// sidecar's DNS reaches outside names whatever its allowlist, so a browser and a simulated
// person, which run code the agent sends, are refused. Of the optional interfaces, its sandbox
// runs commands as root and its sidecars take one more. It can't report the agent's address or
// read a sidecar's logs.
func (Backend) Capabilities() sandbox.Capabilities {
	return sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true, ProxyMounts: true,
		RootExec: true}
}

// The backend's settings, from the environment.
const (
	TokenIDVar     = "SAX_MODAL_TOKEN_ID"     // a secret reference to the token's ID
	TokenSecretVar = "SAX_MODAL_TOKEN_SECRET" // a secret reference to the token's secret
	RegistryVar    = "SAX_MODAL_REGISTRY"     // where sax's images are pulled from
	AppVar         = "SAX_MODAL_APP"          // the Modal app the sandboxes belong to
	TimeoutVar     = "SAX_MODAL_TIMEOUT"      // a sandbox's longest life (a Go duration)
	CPUVar         = "SAX_MODAL_CPU"          // the agent container's CPU request, in cores
	MemoryVar      = "SAX_MODAL_MEMORY_MIB"   // its memory request, in MiB
)

// Defaults for the settings.
const (
	DefaultRegistry = "ghcr.io/standardax"
	DefaultApp      = "sandboxes"
	DefaultTimeout  = 2 * time.Hour
	DefaultCPU      = 1.0
	DefaultMemory   = 4096
)

// The tags every sandbox the backend starts carries: RunTag with a per-sandbox value, KindTag
// with KindValue, by which Sweep finds them (and only them) in an app other workloads share, and
// OwnerTag with the starting host and user's Owner, so Sweep ends only the caller's. Tags are the
// host's; their values name nothing the agent shouldn't know all the same (Owner is a hash).
const (
	RunTag    = "run"
	KindTag   = "kind"
	KindValue = "agent-sandbox"
	OwnerTag  = "owner"
)

// Owner is this host and user's OwnerTag value: the first 16 hex digits of a SHA-256 of the host
// name and the user name, the same on every call.
func Owner() string {
	host, _ := os.Hostname()
	name := os.Getenv("USER")
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	sum := sha256.Sum256([]byte(host + "\x00" + name))
	return hex.EncodeToString(sum[:8])
}

type settings struct {
	registry, app string
	timeout       time.Duration
	cpu           float64
	memory        int
}

func readSettings() (settings, error) {
	s := settings{registry: DefaultRegistry, app: DefaultApp, timeout: DefaultTimeout, cpu: DefaultCPU, memory: DefaultMemory}
	if v := os.Getenv(RegistryVar); v != "" {
		s.registry = strings.TrimSuffix(v, "/")
	}
	if v := os.Getenv(AppVar); v != "" {
		s.app = v
	}
	if v := os.Getenv(TimeoutVar); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute || d > 24*time.Hour {
			return s, fmt.Errorf("modal: %s=%q: want a duration from 1m to 24h", TimeoutVar, v)
		}
		s.timeout = d
	}
	if v := os.Getenv(CPUVar); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) || f <= 0 || f > 64 {
			return s, fmt.Errorf("modal: %s=%q: want a number of cores", CPUVar, v)
		}
		s.cpu = f
	}
	if v := os.Getenv(MemoryVar); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 256 {
			return s, fmt.Errorf("modal: %s=%q: want MiB, at least 256", MemoryVar, v)
		}
		s.memory = n
	}
	return s, nil
}

// conn is the process's Modal client and app, made on first use.
var conn struct {
	mu     sync.Mutex
	client *modal.Client
	apps   map[string]*modal.App
}

// connect is the Modal client and the app for s, made once per process (a failure is tried
// again next time).
// connectModal and createMainSandbox are connect and createMain (tests replace them).
var (
	connectModal      = connect
	createMainSandbox = createMain
)

func connect(ctx context.Context, s settings) (*modal.Client, *modal.App, error) {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	if conn.client == nil {
		params, err := tokenParams(ctx)
		if err != nil {
			return nil, nil, err
		}
		c, err := modal.NewClientWithOptions(params)
		if err != nil {
			return nil, nil, fmt.Errorf("modal: the client: %w", err)
		}
		conn.client = c
	}
	if a := conn.apps[s.app]; a != nil {
		return conn.client, a, nil
	}
	a, err := conn.client.Apps.FromName(ctx, s.app, &modal.AppFromNameParams{CreateIfMissing: true})
	if err != nil {
		return nil, nil, fmt.Errorf("modal: the app %s: %w", s.app, err)
	}
	if conn.apps == nil {
		conn.apps = map[string]*modal.App{}
	}
	conn.apps[s.app] = a
	return conn.client, a, nil
}

// tokenParams resolves SAX_MODAL_TOKEN_ID and SAX_MODAL_TOKEN_SECRET, each a secret reference;
// neither set leaves the token to Modal's own configuration. Errors never quote a value.
func tokenParams(ctx context.Context) (*modal.ClientParams, error) {
	idRef, secretRef := os.Getenv(TokenIDVar), os.Getenv(TokenSecretVar)
	if idRef == "" && secretRef == "" {
		return &modal.ClientParams{}, nil
	}
	if idRef == "" || secretRef == "" {
		return nil, fmt.Errorf("modal: set both %s and %s, or neither", TokenIDVar, TokenSecretVar)
	}
	res := secrets.Default()
	id, err := res.Get(ctx, idRef)
	if err != nil {
		return nil, fmt.Errorf("modal: %s: %w", TokenIDVar, err)
	}
	sec, err := res.Get(ctx, secretRef)
	if err != nil {
		return nil, fmt.Errorf("modal: %s: %w", TokenSecretVar, err)
	}
	if id == "" || sec == "" {
		return nil, fmt.Errorf("modal: the references in %s and %s must both have values", TokenIDVar, TokenSecretVar)
	}
	return &modal.ClientParams{TokenID: id, TokenSecret: sec}, nil
}

// newID names one sandbox for the host (its RunTag value).
func newID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// blockAll is main's outbound policy: every route blocked. Traffic between main and its
// sidecars isn't subject to it, so the proxy and the run's services stay reachable.
func blockAll() *modal.OutboundPolicy {
	return &modal.OutboundPolicy{Routes: []modal.OutboundRoute{modal.OutboundRouteAny{Redirect: modal.OutboundBlock{}}}}
}

// createMain creates a sandbox whose main container runs image idle, blocked from the network:
// by an outbound policy that blocks every route (so its sidecars stay reachable), or, offline,
// by block_network (no interface at all).
func createMain(ctx context.Context, s settings, image string, offline bool, timeout time.Duration, r sandbox.Resources) (*modal.Sandbox, error) {
	mc, app, err := connect(ctx, s)
	if err != nil {
		return nil, err
	}
	img, err := buildImage(ctx, mc, app, image, s.registry)
	if err != nil {
		return nil, err
	}
	p := &modal.SandboxCreateParams{
		Command:   []string{"sleep", "infinity"},
		Workdir:   sandbox.AgentWork,
		Timeout:   timeout,
		CPU:       s.cpu,
		MemoryMiB: s.memory,
		Tags:      map[string]string{RunTag: newID(), KindTag: KindValue, OwnerTag: Owner()},
	}
	applyResources(p, r)
	if offline {
		p.BlockNetwork = true
	} else {
		p.OutboundPolicy = blockAll()
	}
	sb, err := mc.Sandboxes.Create(ctx, app, img, p)
	if err != nil {
		return nil, fmt.Errorf("modal: creating the sandbox: %w", err)
	}
	return sb, nil
}

// applyResources puts -agent-resources' memory and CPUs (Spec.Resources, OfflineSpec.Resources)
// on a sandbox as Docker's limits are: hard limits, over SAX_MODAL_MEMORY_MIB's and SAX_MODAL_CPU's
// requests, which stay at most the limits (Modal refuses a request over its limit). A zero field
// is the default's (sandbox.DefaultResources: 8 GiB, 4 CPUs), as on Docker; "none" (negative) is
// no limit. Processes aren't capped on Modal (Capabilities.ProcessLimit is false: the run notes
// it).
func applyResources(p *modal.SandboxCreateParams, r sandbox.Resources) {
	r = r.WithDefaults()
	if r.Memory > 0 {
		limit := max(int(r.Memory>>20), 1)
		p.MemoryLimitMiB, p.MemoryMiB = limit, min(p.MemoryMiB, limit)
	}
	if r.CPUs > 0 {
		p.CPULimit, p.CPU = r.CPUs, min(p.CPU, r.CPUs)
	}
}

// sandboxTimeout is a sandbox's life: SAX_MODAL_TIMEOUT's, or longer for a run whose deadline is
// later (its time limit, collect and teardown), at most Modal's 24 hours.
func sandboxTimeout(set time.Duration, deadline time.Time) time.Duration {
	t := set
	if !deadline.IsZero() {
		t = max(t, time.Until(deadline)+10*time.Minute)
	}
	return min(t, 24*time.Hour)
}

// terminate ends a sandbox, waiting for it; one already gone is no error.
func terminate(ctx context.Context, sb *modal.Sandbox) error {
	if sb == nil {
		return nil
	}
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if _, err := sb.Terminate(tctx, &modal.SandboxTerminateParams{Wait: true}); err != nil && !gone(err) {
		return fmt.Errorf("modal: terminating sandbox %s: %w", sb.SandboxID, err)
	}
	return nil
}

// terminateSandbox is terminate, which tests replace.
var terminateSandbox = terminate

// gone reports whether err says the sandbox or container has already ended.
func gone(err error) bool {
	var nf modal.NotFoundError
	if errors.As(err, &nf) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "already") && (strings.Contains(s, "terminat") || strings.Contains(s, "finished"))
}

// Sweep terminates every running sandbox this host and user started in the backend's app (tagged
// KindTag: KindValue and OwnerTag: Owner()), for tests and after a crash: the count it ended.
// Other sandboxes in the app, a colleague's runs included, are left alone.
func Sweep(ctx context.Context) (int, error) {
	return sweep(ctx, map[string]string{KindTag: KindValue, OwnerTag: Owner()})
}

// SweepAll is Sweep for every host and user: every sandbox the backend started in the app,
// whoever started it.
func SweepAll(ctx context.Context) (int, error) {
	return sweep(ctx, map[string]string{KindTag: KindValue})
}

func sweep(ctx context.Context, tags map[string]string) (int, error) {
	s, err := readSettings()
	if err != nil {
		return 0, err
	}
	mc, app, err := connect(ctx, s)
	if err != nil {
		return 0, err
	}
	it, err := mc.Sandboxes.List(ctx, &modal.SandboxListParams{AppID: app.AppID, Tags: tags})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for sb, err := range it {
		if err != nil {
			errs = append(errs, err)
			break
		}
		if err := terminate(ctx, sb); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}
