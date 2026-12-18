package brief

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

// NodeImage is the image an npm CLI is installed and run in: the agent images' own base, pinned by
// digest (TestNodeImagePinned keeps it the Claude Code image's).
const NodeImage = "node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb"

// npmRegistry is the one host an npm CLI's packages may come from.
const npmRegistry = "registry.npmjs.org"

// cliLabel marks every container and volume the CLI reader makes, by run: Close removes them all.
// cliUntil holds when (Unix seconds) a run is over at the latest: a later run removes what an
// interrupted one left past then (sweep).
const (
	cliLabel = "sax-brief"
	cliUntil = "sax-brief.until"
)

var (
	npmSpecRE = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*(@[A-Za-z0-9._^~<>=-]{1,64})?$`)
	imageRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]{0,200}(@sha256:[0-9a-f]{64})?$`)
)

// DockerCLI reads a CLI's help in Docker containers. For npm:<package>: npm resolves the package's
// tree into a lockfile (no tarball fetched, no script run), every package in it must come from the
// npm registry as a tarball (no git, file or other URL), then npm ci --ignore-scripts installs it into
// a fresh volume; npm itself is the only code that runs with a network. Every --help then runs in
// its own new container with no network, the volume read-only, a read-only root, a capped tmpfs,
// nobody's user, every capability dropped and no-new-privileges, in sax's container runtime (gVisor
// when set), removed from the host when its time is up. For image:<ref>: the image as given, the
// same way, never with a network.
type DockerCLI struct {
	image, volume, entry string
	runtime              []string
	run                  func(ctx context.Context, args ...string) ([]byte, error)
	id                   string
	until                int64
}

// labels are the run's labels, as docker's flags.
func (d *DockerCLI) labels() []string {
	return []string{"--label", cliLabel + "=" + d.id, "--label", fmt.Sprintf("%s=%d", cliUntil, d.until)}
}

// sweep removes what an earlier, interrupted run left: its containers and volumes past their
// "until" (a run that's still going is never touched).
func (d *DockerCLI) sweep(ctx context.Context) {
	now := time.Now().Unix()
	past := func(s string) bool {
		var u int64
		_, err := fmt.Sscan(s, &u)
		return err == nil && u > 0 && u < now
	}
	out, _ := d.run(ctx, "ps", "-a", "--filter", "label="+cliLabel, "--format", `{{.ID}} {{.Label "`+cliUntil+`"}}`)
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 2 && past(f[1]) {
			_, _ = d.run(ctx, "rm", "-f", f[0])
		}
	}
	out, _ = d.run(ctx, "volume", "ls", "--filter", "label="+cliLabel, "--format", `{{.Name}} {{.Label "`+cliUntil+`"}}`)
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 2 && past(f[1]) {
			_, _ = d.run(ctx, "volume", "rm", f[0])
		}
	}
}

// checkCLISpec refuses a spec or a command name before Docker is asked anything.
func checkCLISpec(spec, bin string) (kind, ref string, err error) {
	if !BinRE.MatchString(bin) {
		return "", "", fmt.Errorf("-cli-bin %q: a command name (letters, digits, ._-)", bin)
	}
	kind, ref, _ = strings.Cut(spec, ":")
	switch {
	case kind == "npm" && npmSpecRE.MatchString(ref):
	case kind == "npm":
		return "", "", fmt.Errorf("-cli npm:%s isn't an npm package name (with an optional @version)", ref)
	case kind == "image" && imageRE.MatchString(ref):
	case kind == "image":
		return "", "", fmt.Errorf("-cli image:%s isn't an image reference", ref)
	default:
		return "", "", fmt.Errorf("-cli %q: npm:<package> or image:<ref>", spec)
	}
	return kind, ref, nil
}

// CheckCLISpec refuses a -cli spec or -cli-bin name before anything is read.
func CheckCLISpec(spec, bin string) error {
	_, _, err := checkCLISpec(spec, bin)
	return err
}

// NewDockerCLI prepares spec's CLI (npm:<package>[@version] or image:<ref>) whose command is bin.
// Close removes what it made.
func NewDockerCLI(ctx context.Context, spec, bin string) (*DockerCLI, error) {
	kind, ref, err := checkCLISpec(spec, bin)
	if err != nil {
		return nil, err
	}
	rt, err := sandbox.RuntimeArgs(ctx)
	if err != nil {
		return nil, err
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	d := &DockerCLI{runtime: rt, run: dockerRun, id: hex.EncodeToString(b), until: time.Now().Add(30 * time.Minute).Unix()}
	d.sweep(ctx)
	if kind == "image" {
		d.image, d.entry = ref, bin
		return d, d.pull(ctx)
	}
	d.image, d.volume, d.entry = NodeImage, "sax-brief-cli-"+d.id, "/cli/node_modules/.bin/"+bin
	if err := d.pull(ctx); err != nil {
		return nil, err
	}
	if err := d.install(ctx, ref); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// install resolves, checks and installs ref into the volume.
func (d *DockerCLI) install(ctx context.Context, ref string) error {
	if _, err := d.run(ctx, append(append([]string{"volume", "create"}, d.labels()...), d.volume)...); err != nil {
		return err
	}
	npm := func(name string, network bool, args ...string) ([]byte, error) {
		a := append(append([]string{"run", "--rm", "--name", name}, d.labels()...), d.runtime...)
		if !network {
			a = append(a, "--network", "none")
		}
		a = append(a, "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "256",
			"--memory", "1g", "--cpus", "1", "--read-only", "--tmpfs", "/tmp:rw,size=512m",
			"-e", "HOME=/tmp", "-e", "npm_config_cache=/tmp/npm", "-e", "NO_UPDATE_NOTIFIER=1", "-e", "npm_config_update_notifier=false",
			"-e", "npm_config_registry=https://"+npmRegistry+"/", "-v", d.volume+":/cli", "--entrypoint", "npm", d.image)
		ictx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		out, err := d.run(ictx, append(a, args...)...)
		if err != nil {
			d.remove(name) // a killed client leaves its container running (and, here, networked)
		}
		return out, err
	}
	base := []string{"--prefix", "/cli", "--ignore-scripts", "--no-audit", "--no-fund", "--loglevel=error"}
	// 1. The tree, resolved into a lockfile: packuments only, no tarball, no script.
	if out, err := npm("sax-brief-resolve-"+d.id, true, append(append([]string{"install", "--package-lock-only"}, base...), "--", ref)...); err != nil {
		return fmt.Errorf("resolving %s in the sandbox: %v: %s", ref, err, clip(cleanHelp(out), 400))
	}
	// 2. Every package from the registry, as a tarball.
	cat := append(append([]string{"run", "--rm", "--name", "sax-brief-read-" + d.id}, d.labels()...), d.runtime...)
	cat = append(cat, "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only",
		"--user", "65534:65534", "-v", d.volume+":/cli:ro", "--entrypoint", "cat", d.image, "/cli/package-lock.json")
	b, err := d.run(ctx, cat...)
	if err != nil {
		return fmt.Errorf("reading the resolved tree: %v", err)
	}
	if err := registryOnly(b); err != nil {
		return err
	}
	// 3. Install exactly that tree.
	if out, err := npm("sax-brief-install-"+d.id, true, append([]string{"ci"}, base...)...); err != nil {
		return fmt.Errorf("installing %s in the sandbox: %v: %s", ref, err, clip(cleanHelp(out), 400))
	}
	return nil
}

// registryOnly refuses a lockfile any of whose packages comes from anywhere but the npm registry as
// a tarball: git, file, link and other hosts' URLs (a dependency could point at the network the
// install container sits on).
func registryOnly(lock []byte) error {
	var l struct {
		Packages map[string]struct {
			Resolved string `json:"resolved"`
			Link     bool   `json:"link"`
		} `json:"packages"`
	}
	if len(lock) >= dockerOutputCap {
		lock = nil // a lockfile over the read cap was cut: refused below
	}
	if err := json.Unmarshal(lock, &l); err != nil {
		return fmt.Errorf("the resolved tree isn't a readable lockfile: %v", err)
	}
	for name, p := range l.Packages {
		if name == "" {
			continue // the prefix itself
		}
		u, err := url.Parse(p.Resolved)
		if p.Link || err != nil || u.Scheme != "https" || u.Host != npmRegistry || !strings.HasSuffix(u.Path, ".tgz") {
			return fmt.Errorf("%s comes from %q, not the npm registry: this CLI isn't installed (build an image with it and use -cli image:<ref>)", name, clip(cleanHelp([]byte(p.Resolved)), 120))
		}
	}
	return nil
}

func (d *DockerCLI) pull(ctx context.Context) error {
	if _, err := d.run(ctx, "image", "inspect", "--format", "{{.Id}}", d.image); err == nil {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	_, err := d.run(pctx, "pull", d.image)
	return err
}

// Help runs one --help in a fresh container with no network. Docker's own failures (125: the
// daemon or an option; 126: the command can't run; 127: no such command) are errors, never the
// CLI's help.
func (d *DockerCLI) Help(ctx context.Context, args []string) ([]byte, int, error) {
	name := fmt.Sprintf("sax-brief-help-%s-%d", d.id, time.Now().UnixNano())
	a := append(append([]string{"run", "--rm", "-i=false", "--name", name}, d.labels()...), d.runtime...)
	a = append(a, "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user", "65534:65534",
		"--pids-limit", "128", "--memory", "512m", "--cpus", "1", "--read-only", "--tmpfs", "/tmp:rw,size=64m",
		"-e", "HOME=/tmp", "-e", "CI=1", "-e", "NO_COLOR=1", "-e", "TERM=dumb", "-e", "NO_UPDATE_NOTIFIER=1", "-e", "DO_NOT_TRACK=1")
	if d.volume != "" {
		a = append(a, "-v", d.volume+":/cli:ro")
	}
	a = append(a, "--entrypoint", d.entry, d.image)
	out, err := d.run(ctx, append(a, args...)...)
	if ctx.Err() != nil {
		d.remove(name) // killed from the host: the CLI's own timeout isn't trusted
		return out, -1, fmt.Errorf("no answer within %s", CLICommandTime)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		switch code := ee.ExitCode(); code {
		case 125, 126, 127:
			return nil, code, fmt.Errorf("docker couldn't run %s (exit %d): %s", d.entry, code, clip(cleanHelp(out), 300))
		default:
			return out, code, nil
		}
	}
	return out, 0, err
}

// remove removes one container now, whatever its state.
func (d *DockerCLI) remove(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = d.run(ctx, "rm", "-f", name)
}

// Close removes every container this reader made (by its label: one a killed client left, or one
// created as a timeout hit), then the volume. It reports what it couldn't remove.
func (d *DockerCLI) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ids, _ := d.run(ctx, "ps", "-aq", "--filter", "label="+cliLabel+"="+d.id)
	for _, id := range strings.Fields(string(ids)) {
		_, _ = d.run(ctx, "rm", "-f", id)
	}
	if d.volume == "" {
		return nil
	}
	if out, err := d.run(ctx, "volume", "rm", "-f", d.volume); err != nil {
		return fmt.Errorf("removing the CLI's volume %s: %v: %s", d.volume, err, clip(cleanHelp(out), 200))
	}
	return nil
}

// dockerOutputCap caps what one docker command's output may hold on the host (a lockfile fits; a
// help text is cut to CLIOutputCap after).
const dockerOutputCap = 4 << 20

// dockerRun runs docker with sax's docker environment only, its output (stdout and stderr) capped.
func dockerRun(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = sandbox.DockerEnv()
	buf := sandbox.NewCapBuffer(dockerOutputCap, nil)
	cmd.Stdout, cmd.Stderr = buf, buf
	err := cmd.Run()
	return buf.Bytes(), err
}
