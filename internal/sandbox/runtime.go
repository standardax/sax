package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// RuntimeEnv names the Docker runtime (a name in the daemon's `runtimes`, such as runsc) that every
// container sax makes runs under. Unset, sax passes no --runtime and the daemon's default applies.
const RuntimeEnv = "SAX_DOCKER_RUNTIME"

// ProxyImageEnv is the image the proxy runs in on Docker, pinned by digest
// (name[:tag]@sha256:<64 hex>), in place of DefaultProxyImage; Spec.ProxyImage, when set, wins.
const ProxyImageEnv = "SAX_PROXY_IMAGE"

var (
	runtimeNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	// pinnedImageRE is an image reference pinned by digest: a name (registry, path and optional
	// tag) with no space or "@", then @sha256: and 64 lowercase hex digits.
	pinnedImageRE = regexp.MustCompile(`^[^\s@-][^\s@]*@sha256:[0-9a-f]{64}$`)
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
func RuntimeArgs(ctx context.Context) ([]string, error) {
	name, err := runtimeSetting()
	if err != nil || name == "" {
		return nil, err
	}
	d, err := readRuntimes(ctx)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %s=%s: %w", RuntimeEnv, name, err)
	}
	if _, ok := d.Runtimes[name]; !ok {
		return nil, fmt.Errorf("sandbox: %s=%s: the Docker daemon has no runtime %q (it has %s)", RuntimeEnv, name, name, runtimeNames(d))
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

// pullEnv is the docker CLI's environment for a pull: where the daemon and the CLI's config are,
// and what a registry's credential helper reads to find its own (gcloud's), nothing else.
func pullEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "DOCKER_HOST", "DOCKER_CONFIG", "DOCKER_CONTEXT",
		"DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "CLOUDSDK_CONFIG", "GOOGLE_APPLICATION_CREDENTIALS"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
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
