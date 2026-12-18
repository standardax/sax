package brief

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The CLI walk's bounds.
const (
	CLIMaxDepth    = 3
	CLIMaxCommands = 80
	CLIOutputCap   = 64 << 10
	CLICommandTime = 10 * time.Second
	CLIWalkTime    = 5 * time.Minute
)

// CLISkipped are the commands never run, even with --help: they change the CLI itself.
var CLISkipped = []string{"update", "upgrade", "self-update", "selfupdate", "self-upgrade", "uninstall", "self-uninstall",
	"reinstall", "help"}

// tokenRE is what a subcommand read from help text may be before it's ever run: never a flag, never
// a shell word.
var tokenRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:-]{0,63}$`)

// BinRE is what -cli-bin may be.
var BinRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// CLIRunner runs a CLI's help in the sandbox: one fresh container a command, with no network.
type CLIRunner interface {
	// Help runs bin with args (the subcommand path, then --help) and returns its output (stdout and
	// stderr, capped at CLIOutputCap) and exit code.
	Help(ctx context.Context, args []string) (out []byte, exit int, err error)
}

// WalkCLI reads a CLI's --help tree breadth-first, within the walk's bounds, through r.
func WalkCLI(ctx context.Context, r CLIRunner, spec, bin string) *CLI {
	cli := &CLI{Spec: spec, Bin: bin, Commands: []Command{}, Skipped: []string{}, Notes: []string{}}
	ctx, cancel := context.WithTimeout(ctx, CLIWalkTime)
	defer cancel()
	queue := [][]string{{}}
	seen := map[string]bool{"": true}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if len(cli.Commands) >= CLIMaxCommands {
			cli.Notes = append(cli.Notes, fmt.Sprintf("stopped at %d commands", CLIMaxCommands))
			break
		}
		if ctx.Err() != nil {
			cli.Notes = append(cli.Notes, fmt.Sprintf("stopped after %s", CLIWalkTime))
			break
		}
		cctx, ccancel := context.WithTimeout(ctx, CLICommandTime)
		out, exit, err := r.Help(cctx, append(append([]string{}, path...), "--help"))
		ccancel()
		if err != nil {
			cli.Notes = append(cli.Notes, fmt.Sprintf("%s %s --help: %v", bin, strings.Join(path, " "), err))
			if len(path) == 0 {
				break // the CLI itself didn't run
			}
			continue
		}
		help := cleanHelp(out)
		subs := ParseSubcommands(help, bin)
		cli.Commands = append(cli.Commands, Command{Path: path, Exit: exit, Help: help, Subs: subs})
		if len(path) >= CLIMaxDepth {
			continue
		}
		for _, s := range subs {
			key := strings.Join(append(append([]string{}, path...), s), " ")
			switch {
			case seen[key]:
			case slices.Contains(CLISkipped, strings.ToLower(s)):
				cli.Skipped = addOnce(cli.Skipped, key)
			default:
				seen[key] = true
				queue = append(queue, append(append([]string{}, path...), s))
			}
		}
	}
	return cli
}

// cleanHelp is help output as text: ANSI escapes and control characters (but newlines and tabs)
// removed, capped.
func cleanHelp(b []byte) string {
	if len(b) > CLIOutputCap {
		b = b[:CLIOutputCap]
	}
	s := ansiRE.ReplaceAllString(string(b), "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

var (
	ansiRE      = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07`)
	cmdHeaderRE = regexp.MustCompile(`(?i)^[A-Za-z][A-Za-z ]{0,40}commands?(\s*\([^)]*\))?\s*:?\s*$|^commands?\s*:?\s*$`) // never indented
	entryRE     = regexp.MustCompile(`^\s{1,12}([A-Za-z0-9][A-Za-z0-9_.:-]*)((?:\s*[,|]\s*[A-Za-z0-9][A-Za-z0-9_-]*)*)(?:\s|$)`)
)

// ParseSubcommands reads the subcommands a help text lists under a "Commands:" heading (cobra's
// "Available Commands:", commander's and clap's "Commands:", click's, oclif's "COMMANDS", yargs's
// "Commands:" with the program's name first). Only names tokenRE allows are kept.
func ParseSubcommands(help, bin string) []string {
	var out []string
	in, indent := false, -1
	for _, l := range strings.Split(help, "\n") {
		l = strings.ReplaceAll(l, "\t", "    ")
		if cmdHeaderRE.MatchString(l) {
			in, indent = true, -1
			continue
		}
		if !in {
			continue
		}
		if strings.TrimSpace(l) == "" {
			continue
		}
		if l[0] != ' ' && l[0] != '\t' { // the next section
			in = false
			continue
		}
		lead := len(l) - len(strings.TrimLeft(l, " "))
		if indent < 0 {
			indent = lead // the section's entries all stand at its first entry's indent
		}
		if lead != indent {
			continue // a wrapped description
		}
		m := entryRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		name := strings.TrimSuffix(m[1], ":")                              // gh: "auth:  Authenticate"
		if name == bin || strings.HasSuffix(name, ".js") || name == "$0" { // yargs: "<prog> <cmd>"
			f := strings.Fields(strings.TrimSpace(l))
			if len(f) < 2 {
				continue
			}
			name = f[1]
		}
		if tokenRE.MatchString(name) {
			out = addOnce(out, name)
		}
	}
	return out
}
