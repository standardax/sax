package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/hostnet"
)

// RuntimeEnv names the Docker runtime (a name in the daemon's `runtimes`, such as runsc) that every
// container sax makes runs under. Unset, sax passes no --runtime and the daemon's default applies.
const RuntimeEnv = "SAX_DOCKER_RUNTIME"

// ProxyImageEnv is the image the proxy runs in on Docker, pinned by digest
// (name[:tag]@sha256:<64 hex>), in place of DefaultProxyImage; Spec.ProxyImage, when set, wins.
const ProxyImageEnv = "SAX_PROXY_IMAGE"

var (
	runtimeNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	// pinnedImageRE is an image reference pinned by digest, in Docker's reference grammar: a
	// registry host (optional port) or first path component, more path components, an optional
	// tag, then @sha256: and 64 lowercase hex digits.
	pinnedImageRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*(:[0-9]+)?(/[a-z0-9]+([._-]+[a-z0-9]+)*)*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?@sha256:[0-9a-f]{64}$`)
)

// runtimeSetting is RuntimeEnv's value, "" when it's unset or empty; an invalid name is an error.
func runtimeSetting() (string, error) {
	v := os.Getenv(RuntimeEnv)
	if v == "" {
		return "", nil
	}
	if !runtimeNameRE.MatchString(v) {
		return "", fmt.Errorf("sandbox: %s=%q isn't a runtime name (letters, digits, '.', '_' and '-', not starting with '-')", RuntimeEnv, v)
	}
	return v, nil
}

// daemonRuntime is one runtime as the daemon's `docker info` lists it.
type daemonRuntime struct {
	Path string   `json:"path"`
	Type string   `json:"runtimeType"`
	Args []string `json:"runtimeArgs"`
}

// daemonRuntimes is what the daemon says about its runtimes: their names and its default.
type daemonRuntimes struct {
	Default  string
	Runtimes map[string]daemonRuntime
}

var (
	runtimesMu    sync.Mutex
	runtimesKnown *daemonRuntimes // read once per daemon; a failed read is tried again
	runtimesOf    string          // the daemon runtimesKnown is (daemonKey)
)

// daemonKey names the daemon the docker CLI talks to, as far as its environment says.
func daemonKey() string { return os.Getenv("DOCKER_HOST") + "\x00" + os.Getenv("DOCKER_CONTEXT") }

// readRuntimes asks the daemon for its runtimes and default, once per daemon (one that can't be
// read is asked again next time).
func readRuntimes(ctx context.Context) (*daemonRuntimes, error) {
	runtimesMu.Lock()
	defer runtimesMu.Unlock()
	if runtimesKnown != nil && runtimesOf == daemonKey() {
		return runtimesKnown, nil
	}
	ictx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := docker(ictx, nil, "info", "--format", `{"Default":{{json .DefaultRuntime}},"Runtimes":{{json .Runtimes}}}`)
	if err != nil {
		return nil, err
	}
	var d daemonRuntimes
	if err := json.Unmarshal(out, &d); err != nil {
		return nil, fmt.Errorf("sandbox: reading the Docker daemon's runtimes: %v", err)
	}
	runtimesKnown, runtimesOf = &d, daemonKey()
	return &d, nil
}

// RuntimeArgs are the arguments every `docker run` and `docker create` sax makes carries:
// --runtime <name> when RuntimeEnv is set and the daemon has that runtime, none when it's unset.
// A name the daemon doesn't list is an error, never a silent fallback to its default.
// Under gVisor (the setting's runtime or the daemon's default), a runtime without the flags
// copies need is an error too (runtimeInfo.check).
func RuntimeArgs(ctx context.Context) ([]string, error) {
	name, err := runtimeSetting()
	if err != nil {
		return nil, err
	}
	if name != "" {
		d, err := readRuntimes(ctx)
		if err != nil {
			return nil, fmt.Errorf("sandbox: %s=%s: %w", RuntimeEnv, name, err)
		}
		if _, ok := d.Runtimes[name]; !ok {
			return nil, fmt.Errorf("sandbox: %s=%s: the Docker daemon has no runtime %q (it has %s)", RuntimeEnv, name, name, runtimeNames(d))
		}
	}
	if _, err := dockerRuntime(ctx); err != nil {
		return nil, err
	}
	if name == "" {
		return nil, nil
	}
	return []string{"--runtime", name}, nil
}

func runtimeNames(d *daemonRuntimes) string {
	var names []string
	for n := range d.Runtimes {
		names = append(names, n)
	}
	if len(names) == 0 {
		return "none listed"
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// checkRuntime reads back the runtime Docker gave a container it created and refuses one that
// isn't RuntimeEnv's (with RuntimeEnv unset there's nothing to check): a daemon that ignored or
// changed --runtime fails closed, before the container runs anything of the run's.
func checkRuntime(ctx context.Context, container string) error {
	name, err := runtimeSetting()
	if err != nil || name == "" {
		return err
	}
	out, err := docker(ctx, nil, "inspect", "-f", "{{.HostConfig.Runtime}}", container)
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(string(out)); got != name {
		return fmt.Errorf("sandbox: container %s runs under runtime %q, not %s=%s", container, got, RuntimeEnv, name)
	}
	return nil
}

// EffectiveRuntime is the runtime a run's containers run under, for the record: RuntimeEnv's,
// or the daemon's default when it's unset ("" when the daemon can't say).
func EffectiveRuntime(ctx context.Context) string {
	if name, err := runtimeSetting(); err == nil && name != "" {
		return name
	}
	if d, err := readRuntimes(ctx); err == nil {
		return d.Default
	}
	return ""
}

// proxyImage is the image the proxy runs in: the spec's, else ProxyImageEnv's (which must be
// pinned by digest), else DefaultProxyImage. The second result is whether it's pinned, so a
// missing one is pulled before the proxy is created (pullImage).
func proxyImage(spec string) (string, bool, error) {
	if spec != "" {
		return spec, pinnedImageRE.MatchString(spec), nil
	}
	if v := os.Getenv(ProxyImageEnv); v != "" {
		if !pinnedImageRE.MatchString(v) {
			return "", false, fmt.Errorf("sandbox: %s=%q isn't an image pinned by digest (name[:tag]@sha256:<64 hex digits>)", ProxyImageEnv, v)
		}
		return v, true, nil
	}
	return DefaultProxyImage, false, nil
}

// pullImage pulls image unless the daemon has it, its docker CLI given only what a pull needs
// (pullEnv): a pull can run a credential helper, which inherits the CLI's environment, so nothing
// of the run's or of sax's own (a harness key in its environment) reaches one. The proxy's
// container is then created with --pull never, since its CLI's environment holds every
// credential's real value.
func pullImage(ctx context.Context, image string) error {
	run := func(ctx context.Context, args ...string) error {
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Env = pullEnv()
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("docker %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if run(ctx, "image", "inspect", "--format", "{{.Id}}", image) == nil {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := run(pctx, "pull", "--quiet", image); err != nil {
		return fmt.Errorf("sandbox: pulling the proxy's image: %w", err)
	}
	return nil
}

// DockerEnv is the environment a docker command gets from sax: the variables Docker itself needs
// (where the daemon is, its config and credentials helpers), never the rest of sax's (no model or
// vendor key reaches a docker command line or a registry's credential helper by accident).
func DockerEnv() []string { return pullEnv() }

// pullEnv is the docker CLI's environment for a pull: where the daemon and the CLI's config are,
// what a registry's credential helper reads to find its own (gcloud's), and, only for an ssh://
// DOCKER_HOST, the SSH agent it authenticates through; nothing else.
func pullEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "DOCKER_HOST", "DOCKER_CONFIG", "DOCKER_CONTEXT",
		"DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "CLOUDSDK_CONFIG", "GOOGLE_APPLICATION_CREDENTIALS"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if v, ok := os.LookupEnv("SSH_AUTH_SOCK"); ok && strings.HasPrefix(os.Getenv("DOCKER_HOST"), "ssh://") {
		env = append(env, "SSH_AUTH_SOCK="+v)
	}
	return env
}

// digestOnly is a pinned image's reference without its tag (name@sha256:…): what the proxy's
// container is created from, so nothing (content trust's tag lookup) asks a registry with the
// proxy's environment.
func digestOnly(image string) string {
	name, digest, ok := strings.Cut(image, "@")
	if !ok {
		return image
	}
	if i := strings.LastIndexByte(name, ':'); i > strings.LastIndexByte(name, '/') {
		name = name[:i]
	}
	return name + "@" + digest
}

// DNSEnv lists the resolvers the proxy asks under gVisor (comma-separated addresses with optional
// ports, such as 1.1.1.1,8.8.8.8): there, Docker's embedded DNS (127.0.0.11) doesn't reach a
// container, whose network stack is gVisor's own, so the proxy's container has no resolver of
// its own. Read only under gVisor, where it's required.
const DNSEnv = "SAX_DOCKER_DNS"

// runtimeInfo is the runtime a run's containers run under, as the daemon lists it.
type runtimeInfo struct {
	Name string
	// GVisor: the runtime is gVisor's runsc, whose containers don't see Docker's embedded DNS,
	// can't share another's PID namespace, and stop as a whole at their process or memory limit.
	GVisor bool
	r      daemonRuntime
}

// runtimeInfoOf tells gVisor by the runtime's path (runsc), name or type (a containerd shim's).
func runtimeInfoOf(name string, r daemonRuntime) runtimeInfo {
	gv := filepath.Base(r.Path) == "runsc" || strings.Contains(name, "runsc") || strings.Contains(r.Type, "runsc")
	return runtimeInfo{Name: name, GVisor: gv, r: r}
}

// gvisorFlags are the runsc flags Docker's backend needs: the container's root and its volumes
// written through to the host (no overlay in the sandbox's memory, files shared with the host), so
// docker cp sees what a container wrote, running or stopped, and the container sees what it copies
// in.
var gvisorFlags = [][2]string{{"overlay2", "none"}, {"file-access", "shared"}, {"file-access-mounts", "shared"}}

// check refuses a gVisor runtime without gvisorFlags in its runtimeArgs (read as runsc reads
// them: the last one given wins), or one whose flags docker info doesn't show.
func (ri runtimeInfo) check() error {
	if !ri.GVisor {
		return nil
	}
	var need []string
	for _, f := range gvisorFlags {
		need = append(need, "--"+f[0]+"="+f[1])
	}
	if ri.r.Path == "" {
		return fmt.Errorf("sandbox: runtime %s is gVisor's, registered as a containerd shim: sax can't read its flags; register runsc by its path in daemon.json's runtimes, with runtimeArgs %s", ri.Name, strings.Join(need, " "))
	}
	got := runscFlags(ri.r.Args)
	var missing []string
	for i, f := range gvisorFlags {
		if got[f[0]] != f[1] {
			missing = append(missing, need[i])
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("sandbox: gVisor runtime %s needs %s in its runtimeArgs (daemon.json): without them a file a container writes isn't where docker cp reads it", ri.Name, strings.Join(missing, " "))
	}
	return nil
}

// runscFlags reads runsc's flags as its flag package does: -name=value, --name=value, or a name
// and its value as two arguments; a later one wins.
func runscFlags(args []string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			continue
		}
		k := strings.TrimLeft(a, "-")
		if kk, v, ok := strings.Cut(k, "="); ok {
			m[kk] = v
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			m[k] = args[i+1]
			i++
			continue
		}
		m[k] = "true"
	}
	return m
}

// dockerRuntime is the runtime the run's containers run under (RuntimeEnv's, or the daemon's
// default), checked: under gVisor, its flags. With RuntimeEnv unset and a daemon that can't say,
// it's the zero runtimeInfo (not gVisor), as before sax asked.
func dockerRuntime(ctx context.Context) (runtimeInfo, error) {
	name, err := runtimeSetting()
	if err != nil {
		return runtimeInfo{}, err
	}
	d, derr := readRuntimes(ctx)
	if derr != nil {
		if name != "" {
			return runtimeInfo{}, fmt.Errorf("sandbox: %s=%s: %w", RuntimeEnv, name, derr)
		}
		return runtimeInfo{}, nil
	}
	if name == "" {
		name = d.Default
	}
	// A name the daemon doesn't list (RuntimeArgs refuses a set one) is judged by its name alone:
	// a gVisor one then fails check, its flags unknown.
	ri := runtimeInfoOf(name, d.Runtimes[name])
	return ri, ri.check()
}

// IsGVisor reports whether the run's containers run under gVisor (dockerRuntime), for tests and
// callers whose expectations differ there.
func IsGVisor(ctx context.Context) bool {
	ri, _ := dockerRuntime(ctx)
	return ri.GVisor
}

// gvisorNameservers are DNSEnv's resolvers, "ip:port" each; unset is an error, since under
// gVisor the proxy has no other resolver.
func gvisorNameservers() ([]string, error) {
	v := os.Getenv(DNSEnv)
	if strings.TrimSpace(v) == "" {
		return nil, fmt.Errorf("sandbox: under gVisor, Docker's embedded DNS doesn't reach the proxy's container: set %s to resolvers the Docker host's bridges reach (such as 1.1.1.1,8.8.8.8)", DNSEnv)
	}
	var out []string
	for _, f := range strings.Split(v, ",") {
		ap, err := hostnet.Resolver(strings.TrimSpace(f))
		if err != nil {
			return nil, fmt.Errorf("sandbox: %s: %v", DNSEnv, err)
		}
		out = append(out, ap.String())
	}
	return out, nil
}

// planAddresses gives n sidecars fixed addresses from the top of the run network's IPv4 subnet,
// just below its broadcast address, and the proxy the next one down: under gVisor, where Docker's
// embedded DNS doesn't answer, every sidecar gets every name in its hosts file from the start, so
// the addresses are chosen before any container starts. Docker hands out others (the agent's) from
// the bottom. A subnet without room for them, the agent, and Docker's own is refused.
func planAddresses(subnet netip.Prefix, n int) ([]netip.Addr, netip.Addr, error) {
	subnet = subnet.Masked()
	if !subnet.Addr().Is4() || subnet.Bits() < 8 {
		return nil, netip.Addr{}, fmt.Errorf("sandbox: the run network's subnet %s isn't an IPv4 network of /8 or smaller", subnet)
	}
	if size := 1 << (32 - subnet.Bits()); size < n+1+1+3 { // and the agent, the network's own, Docker's first and broadcast
		return nil, netip.Addr{}, fmt.Errorf("sandbox: the run network's subnet %s has no room for %d sidecars, the proxy and the agent", subnet, n)
	}
	a := subnet.Addr().As4()
	host := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	host |= 1<<(32-subnet.Bits()) - 1 // broadcast
	addr := func(i int) netip.Addr {
		v := host - 1 - uint32(i)
		return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
	}
	out := make([]netip.Addr, n)
	for i := range out {
		out[i] = addr(i)
	}
	return out, addr(n), nil
}
