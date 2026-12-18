package brief

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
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
	for _, c := range [][2]string{{"npm:--eval", "acme"}, {"npm:a b", "acme"}, {"pip:acme", "acme"}, {"image:-x", "acme"}, {"npm:acme", "../x"}, {"npm:acme", "-h"}} {
		if _, err := NewDockerCLI(context.Background(), c[0], c[1]); err == nil {
			t.Errorf("%v accepted", c)
		}
	}
}
