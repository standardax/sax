package brief

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var helps = map[string]struct {
	text string
	want []string
}{
	"cobra": {`Usage:
  acme [command]

Available Commands:
  completion  Generate the autocompletion script
  envelopes   Manage envelopes
  help        Help about any command
  update      Update acme

Flags:
  -h, --help   help for acme`, []string{"completion", "envelopes", "help", "update"}},
	"commander": {`Usage: acme [options] [command]

Options:
  -V, --version         output the version number

Commands:
  create [options] <name>  Create a thing
  list|ls                  List things
  help [command]           display help for command`, []string{"create", "list", "help"}},
	"click": {`Usage: acme [OPTIONS] COMMAND [ARGS]...

Options:
  --help  Show this message and exit.

Commands:
  login   Sign in.
  send    Send it.`, []string{"login", "send"}},
	"oclif": {`USAGE
  $ acme [COMMAND]

COMMANDS
  apps     manage apps
  config   manage config vars`, []string{"apps", "config"}},
	"yargs": {`acme <command>

Commands:
  acme serve [port]  start the server
  acme build         build it

Options:
  --help  Show help`, []string{"serve", "build"}},
	"gh": {`USAGE
  gh <command> <subcommand> [flags]

CORE COMMANDS
  auth:          Authenticate gh and git with GitHub
  browse:        Open the repository in the browser

GITHUB ACTIONS COMMANDS
  run:           View details about workflow runs

FLAGS
  --help      Show help for command`, []string{"auth", "browse", "run"}},
	"wrapped": {`Commands:
  deploy   Deploy the app to the
           production cluster
  logs     Show logs`, []string{"deploy", "logs"}},
	"docker": {`Common Commands:
  run         Create and run a new container
  exec        Execute a command

Management Commands:
  builder     Manage builds`, []string{"run", "exec", "builder"}},
	"kubectl": {`Basic Commands (Beginner):
  create          Create a resource
  expose          Expose a resource`, []string{"create", "expose"}},
	"hostile": {"Commands:\n  --eval   run code\n  $(rm)    x\n  ok-cmd   fine\n  \x1b[1mbold\x1b[0m  styled\n", []string{"ok-cmd"}},
}

func TestParseSubcommands(t *testing.T) {
	for name, h := range helps {
		got := ParseSubcommands(cleanHelp([]byte(h.text)), "acme")
		if name == "hostile" {
			got = slices.DeleteFunc(got, func(s string) bool { return s == "bold" }) // escapes stripped first: a plain word
		}
		if !slices.Equal(got, h.want) {
			t.Errorf("%s: %v, want %v", name, got, h.want)
		}
	}
}

// fakeCLI answers help by path from a map; a path it doesn't know answers "no such command".
type fakeCLI struct {
	pages map[string]string
	ran   []string
}

func (f *fakeCLI) Help(_ context.Context, args []string) ([]byte, int, error) {
	key := strings.Join(args[:len(args)-1], " ")
	f.ran = append(f.ran, key)
	if args[len(args)-1] != "--help" {
		return nil, 0, errors.New("not a help run")
	}
	if key == "boom" {
		return nil, 0, errors.New("timed out")
	}
	p, ok := f.pages[key]
	if !ok {
		return []byte("unknown command"), 1, nil
	}
	return []byte(p), 0, nil
}

// TestWalkCLI: breadth-first, every run ends in --help, the skip list is never run, depth and
// count are bounded, and an error on a subcommand is a note.
func TestWalkCLI(t *testing.T) {
	f := &fakeCLI{pages: map[string]string{
		"":          "Commands:\n  a  A\n  update  U\n  uninstall  X\n  boom  B\n",
		"a":         "Commands:\n  b  B\n",
		"a b":       "Commands:\n  c  C\n",
		"a b c":     "Commands:\n  d  D\n",
		"a b c d":   "never read",
		"update":    "never read",
		"uninstall": "never read",
	}}
	cli := WalkCLI(context.Background(), f, "npm:acme", "acme")
	if slices.Contains(f.ran, "update") || slices.Contains(f.ran, "uninstall") || slices.Contains(f.ran, "a b c d") {
		t.Errorf("ran %v", f.ran)
	}
	if strings.Join(cli.Skipped, ",") != "update,uninstall" || len(cli.Commands) != 4 || len(cli.Notes) != 1 {
		t.Errorf("%+v", cli)
	}
	many := &fakeCLI{pages: map[string]string{}}
	var b strings.Builder
	b.WriteString("Commands:\n")
	for i := 0; i < 200; i++ {
		b.WriteString("  c" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + "  x\n")
	}
	many.pages[""] = b.String()
	if cli := WalkCLI(context.Background(), many, "npm:x", "x"); len(many.ran) > CLIMaxCommands {
		t.Errorf("ran %d commands", len(cli.Commands))
	}
	root := &fakeCLI{pages: map[string]string{}}
	root.pages = nil
	broken := WalkCLI(context.Background(), errCLI{}, "npm:x", "x")
	if len(broken.Commands) != 0 || len(broken.Notes) != 1 {
		t.Errorf("a CLI that doesn't run: %+v", broken)
	}
}

type errCLI struct{}

func (errCLI) Help(context.Context, []string) ([]byte, int, error) {
	return nil, 0, errors.New("no such image")
}

// TestNodeImagePinned: the npm CLI's image is the Claude Code image's base, by digest.
func TestNodeImagePinned(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "images", "claude-code", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^FROM (node:\S+)`).FindStringSubmatch(string(b))
	if m == nil || m[1] != NodeImage {
		t.Errorf("NodeImage %s, the Claude Code image's base %v", NodeImage, m)
	}
}

// TestDockerCLISpecs: what -cli and -cli-bin refuse before Docker is asked anything.
func TestDockerCLISpecs(t *testing.T) {
	for _, c := range [][3]string{{"npm:--eval", "acme", "isn't an npm package"}, {"npm:a b", "acme", "isn't an npm package"},
		{"npm:git+https://x/y", "acme", "isn't an npm package"}, {"pip:acme", "acme", "npm:<package> or image:<ref>"},
		{"image:-x", "acme", "isn't an image reference"}, {"npm:acme", "../x", "a command name"}, {"npm:acme", "-h", "a command name"}} {
		if err := CheckCLISpec(c[0], c[1]); err == nil || !strings.Contains(err.Error(), c[2]) {
			t.Errorf("%v: %v", c, err)
		}
	}
	if err := CheckCLISpec("npm:@acme/cli@1.2.3", "acme"); err != nil {
		t.Error(err)
	}
}

// TestRegistryOnly: an npm CLI installs only when every package in its resolved tree is a registry
// tarball.
func TestRegistryOnly(t *testing.T) {
	lock := func(resolved string) []byte {
		return []byte(`{"packages": {"": {}, "node_modules/acme": {"resolved": "https://registry.npmjs.org/acme/-/acme-1.0.0.tgz"}, "node_modules/dep": {"resolved": "` + resolved + `"}}}`)
	}
	if err := registryOnly(lock("https://registry.npmjs.org/dep/-/dep-2.0.0.tgz")); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"http://172.17.0.1/x.tgz", "https://169.254.169.254/x.tgz", "git+ssh://git@github.com/a/b.git", "file:../x", "", "https://registry.npmjs.org.evil.test/x.tgz"} {
		if err := registryOnly(lock(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := registryOnly([]byte(`{"packages": {"node_modules/l": {"link": true, "resolved": "https://registry.npmjs.org/l/-/l.tgz"}}}`)); err == nil {
		t.Error("a link accepted")
	}
}

// TestDockerHelpExits: docker's own failures are errors, never the CLI's help; a CLI's own non-zero
// exit is its help; a timeout removes the container by name; Close removes every labeled container,
// then the volume.
func TestDockerHelpExits(t *testing.T) {
	var calls []string
	code := 0
	d := &DockerCLI{image: "img", entry: "acme", volume: "sax-brief-cli-x", id: "x", run: func(ctx context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "run":
			if code == -1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if code != 0 {
				return []byte("docker: Error response from daemon"), exitErr(code)
			}
			return []byte("Commands:\n  a  A\n"), nil
		case "ps":
			return []byte("c1\nc2\n"), nil
		}
		return nil, nil
	}}
	for _, c := range []int{125, 126, 127} {
		code = c
		if _, _, err := d.Help(context.Background(), []string{"--help"}); err == nil {
			t.Errorf("exit %d read as help", c)
		}
	}
	code = 2
	if out, exit, err := d.Help(context.Background(), []string{"--help"}); err != nil || exit != 2 || len(out) == 0 {
		t.Errorf("a CLI's own exit: %q %d %v", out, exit, err)
	}
	code = -1
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, _, err := d.Help(ctx, []string{"--help"}); err == nil || !strings.HasPrefix(calls[len(calls)-1], "rm -f sax-brief-help-x-") {
		t.Errorf("a timeout: %v, last call %q", err, calls[len(calls)-1])
	}
	calls = nil
	if err := d.Close(); err != nil || strings.Join(calls, ";") != "ps -aq --filter label=sax-brief=x;rm -f c1;rm -f c2;volume rm -f sax-brief-cli-x" {
		t.Errorf("Close: %v %v", err, calls)
	}
	for _, c := range calls {
		if strings.Contains(c, "--network") {
			t.Errorf("%s", c)
		}
	}
}

// exitErr is a real *exec.ExitError with code.
func exitErr(code int) error {
	return exec.Command("sh", "-c", "exit "+strconv.Itoa(code)).Run()
}

// TestSweep: a run removes what an interrupted one left past its "until", never a live run's.
func TestSweep(t *testing.T) {
	var removed []string
	past, future := time.Now().Add(-time.Minute).Unix(), time.Now().Add(time.Hour).Unix()
	d := &DockerCLI{run: func(_ context.Context, args ...string) ([]byte, error) {
		switch {
		case args[0] == "ps":
			return []byte(fmt.Sprintf("old %d\nlive %d\nnolabel \n", past, future)), nil
		case args[0] == "volume" && args[1] == "ls":
			return []byte(fmt.Sprintf("sax-brief-cli-old %d\nsax-brief-cli-live %d\n", past, future)), nil
		}
		removed = append(removed, strings.Join(args, " "))
		return nil, nil
	}}
	d.sweep(context.Background())
	if strings.Join(removed, ";") != "rm -f old;volume rm sax-brief-cli-old" {
		t.Errorf("removed %v", removed)
	}
}
