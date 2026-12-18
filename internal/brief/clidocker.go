package brief

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

// NodeImage is the image an npm CLI is installed and run in: the agent images' own base, pinned by
// digest (TestNodeImagePinned keeps it the Claude Code image's).
const NodeImage = "node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb"

var (
	npmSpecRE = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*(@[A-Za-z0-9._^~<>=-]{1,64})?$`)
	imageRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]{0,200}(@sha256:[0-9a-f]{64})?$`)
)

// DockerCLI reads a CLI's help in Docker containers: for npm:<package>, one install container (the
// pinned node image; npm install --ignore-scripts, so no code of the package runs while there's a
// network) into a fresh volume; then every --help in its own new container with no network, the
// volume read-only, a read-only root, capped tmpfs, nobody's user, every capability dropped and
// no-new-privileges, in sax's container runtime (gVisor when set), killed from the host when its
// time is up. For image:<ref>, the image as given, the same way, never with a network.
type DockerCLI struct {
	image, volume, entry string
	runtime              []string
	run                  func(ctx context.Context, args ...string) ([]byte, error)
	id                   string
}

// NewDockerCLI prepares spec's CLI (npm:<package>[@version] or image:<ref>) whose command is bin.
// Close removes what it made.
func NewDockerCLI(ctx context.Context, spec, bin string) (*DockerCLI, error) {
	if !BinRE.MatchString(bin) {
		return nil, fmt.Errorf("-cli-bin %q: a command name (letters, digits, ._-)", bin)
	}
	rt, err := sandbox.RuntimeArgs(ctx)
	if err != nil {
		return nil, err
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	d := &DockerCLI{runtime: rt, run: dockerRun, id: hex.EncodeToString(b)}
	kind, ref, _ := strings.Cut(spec, ":")
	switch kind {
	case "npm":
		if !npmSpecRE.MatchString(ref) {
			return nil, fmt.Errorf("-cli npm:%s isn't an npm package name (with an optional @version)", ref)
		}
		d.image, d.volume, d.entry = NodeImage, "sax-brief-cli-"+d.id, "/cli/node_modules/.bin/"+bin
		if err := d.pull(ctx); err != nil {
			return nil, err
		}
		if _, err := d.run(ctx, "volume", "create", d.volume); err != nil {
			return nil, err
		}
		args := append([]string{"run", "--rm", "--name", "sax-brief-install-" + d.id}, d.runtime...)
		args = append(args, "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "256",
			"--memory", "1g", "--cpus", "1", "--read-only", "--tmpfs", "/tmp:rw,size=512m",
			"-e", "HOME=/tmp", "-e", "npm_config_cache=/tmp/npm", "-e", "NO_UPDATE_NOTIFIER=1", "-e", "npm_config_update_notifier=false",
			"-v", d.volume+":/cli", "--entrypoint", "npm", d.image,
			"install", "--prefix", "/cli", "--ignore-scripts", "--no-audit", "--no-fund", "--loglevel=error", "--", ref)
		ictx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if out, err := d.run(ictx, args...); err != nil {
			d.Close()
			return nil, fmt.Errorf("installing %s in the sandbox: %v: %s", ref, err, clip(string(out), 400))
		}
	case "image":
		if !imageRE.MatchString(ref) {
			return nil, fmt.Errorf("-cli image:%s isn't an image reference", ref)
		}
		d.image, d.entry = ref, bin
		if err := d.pull(ctx); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("-cli %q: npm:<package> or image:<ref>", spec)
	}
	return d, nil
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

// Help runs one --help in a fresh container with no network.
func (d *DockerCLI) Help(ctx context.Context, args []string) ([]byte, int, error) {
	name := fmt.Sprintf("sax-brief-help-%s-%d", d.id, time.Now().UnixNano())
	a := append([]string{"run", "--rm", "-i=false", "--name", name}, d.runtime...)
	a = append(a, "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user", "65534:65534",
		"--pids-limit", "128", "--memory", "512m", "--cpus", "1", "--read-only",
		"--tmpfs", "/tmp:rw,size=64m,uid=65534,gid=65534",
		"-e", "HOME=/tmp", "-e", "CI=1", "-e", "NO_COLOR=1", "-e", "TERM=dumb", "-e", "NO_UPDATE_NOTIFIER=1", "-e", "DO_NOT_TRACK=1")
	if d.volume != "" {
		a = append(a, "-v", d.volume+":/cli:ro")
	}
	a = append(a, "--entrypoint", d.entry, d.image)
	a = append(a, args...)
	out, err := d.run(ctx, a...)
	if ctx.Err() != nil {
		kctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = d.run(kctx, "rm", "-f", name) // killed from the host: the CLI's own timeout isn't trusted
		return out, -1, fmt.Errorf("no answer within %s", CLICommandTime)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out, ee.ExitCode(), nil
	}
	return out, 0, err
}

// Close removes the install volume.
func (d *DockerCLI) Close() {
	if d.volume == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _ = d.run(ctx, "volume", "rm", "-f", d.volume)
}

// dockerRun runs docker with sax's docker environment only, its output (stdout and stderr) capped.
func dockerRun(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = sandbox.DockerEnv()
	buf := sandbox.NewCapBuffer(CLIOutputCap, nil)
	cmd.Stdout, cmd.Stderr = buf, buf
	err := cmd.Run()
	return buf.Bytes(), err
}
