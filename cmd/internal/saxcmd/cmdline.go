package saxcmd

// One parse of a forwarded command line. sax-check decides consent (-allow-live, -live-notice),
// caps (-max-usd), help, estimates, gates (--fail-on), quick runs and redaction from the command
// line it forwards to a command (sax.Main's run, fix, pick...). Each decision reads the line as
// the command's own flag parse will: with the command's real flag set (cli.CommandFlagSet, plus
// the flags sax-check takes out first), the same arity (a bool takes no separate value; any other
// flag takes the next token, even "--" or one starting with "-"), stopping where Go's flag
// package stops. A token is never a flag in one reading and a value in another.

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/cli"
)

// flagOcc is one flag on a command line, as the command's parse reads it.
type flagOcc struct {
	name     string
	value    string // "true" for a bool given bare
	hasValue bool   // a bool's "=v", or another flag's value (always)
	boolean  bool
	at, n    int // its tokens: args[at : at+n]
}

// cmdLine is a command's arguments read once with its flag set.
type cmdLine struct {
	name  string   // the command, by its canonical name (cli.ResolveCommand's: run, not test)
	args  []string // the command's arguments, as given
	flags []flagOcc
	pos   []string // its positional arguments, as the command reads them
	help  bool     // -h, -help or --help in a flag's place (never a flag's value)
	ended bool     // "--" ended the flags
	err   error    // a flag the command doesn't take, a missing value, a bool's bad value
	known bool     // read with the command's flag set (false: a command sax-check doesn't parse)
}

// wrapperFlags are the flags sax-check takes out of a forwarded command's arguments before the
// command sees them: -live-notice (every command: suiteLive) and validate's -require-samples.
func wrapperFlags(fs *flag.FlagSet, cmd string) {
	fs.String("live-notice", "", "the live-key notice's code (sax-check's own)")
	if cmd == "validate" {
		fs.Bool("require-samples", false, "every case has a recorded sample (sax-check's own)")
	}
}

// casesOnlyFlagSets are the flags of a config suite's own commands (runCasesCmd's).
var casesOnlyFlagSets = map[string]func(*flag.FlagSet){
	"outcomes": func(fs *flag.FlagSet) { new(outcomesFlags).register(fs) },
	"record":   func(fs *flag.FlagSet) { new(recordFlags).register(fs) },
}

// commandFlagSet is cmd's flag set as sax-check forwards it: the command's own, with the flags
// sax-check takes out first. ok false for a command sax-check doesn't parse (test, plan, samples,
// schema, a name that isn't a command).
func commandFlagSet(cmd string) (*flag.FlagSet, bool) {
	fs, ok := cli.CommandFlagSet(cmd)
	if !ok {
		reg, found := casesOnlyFlagSets[cmd]
		if !found {
			return nil, false
		}
		fs = flag.NewFlagSet(cmd, flag.ContinueOnError)
		reg(fs)
		return fs, true
	}
	wrapperFlags(fs, cmd)
	return fs, true
}

// parseCommand reads cmd's arguments as its parse will (cmdLine). cmd is the command's canonical
// name (run, pick...).
func parseCommand(cmd string, args []string) cmdLine {
	name := cmd
	fs, ok := commandFlagSet(name)
	if !ok {
		return cmdLine{name: name, args: args, help: helpToken(args)}
	}
	l := parseWith(fs, args, name == "mcp-auth")
	l.name = name
	return l
}

// helpToken is help for a command sax-check doesn't parse: any of its arguments asks for it.
func helpToken(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return slices.Contains([]string{"-h", "-help", "--help", "--h"}, a) })
}

// isBoolFlag reports whether f takes no separate value, as Go's flag package decides.
func isBoolFlag(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// parseWith reads args with fs's flags as fs.Parse does: flags until the first positional
// argument or "--". reparse: flags after the first positional argument are read too, once
// (mcp-auth's URL, then its flags), unless "--" ended them.
func parseWith(fs *flag.FlagSet, args []string, reparse bool) cmdLine {
	l := cmdLine{args: args, known: true}
	i := l.parseFrom(fs, 0)
	if i < len(args) && reparse && !l.ended && l.err == nil && !l.help {
		l.pos = append(l.pos, args[i])
		i = l.parseFrom(fs, i+1)
	}
	if i < len(args) {
		l.pos = append(l.pos, args[i:]...)
	}
	return l
}

// parseFrom reads flags from args[i] on, and is where they stopped: the first positional
// argument (or len(args)). A help request or an error stops the parse, as it stops the command's.
func (l *cmdLine) parseFrom(fs *flag.FlagSet, i int) int {
	args := l.args
	for i < len(args) {
		s := args[i]
		if len(s) < 2 || s[0] != '-' {
			return i
		}
		dashes := 1
		if s[1] == '-' {
			dashes = 2
			if len(s) == 2 { // "--": the flags end
				l.ended = true
				return i + 1
			}
		}
		name := s[dashes:]
		if name == "" || name[0] == '-' || name[0] == '=' {
			l.err = fmt.Errorf("bad flag syntax: %s", s)
			return len(args)
		}
		name, value, hasValue := strings.Cut(name, "=")
		f := fs.Lookup(name)
		if f == nil {
			if name == "h" || name == "help" {
				l.help = true
			} else {
				l.err = fmt.Errorf("flag provided but not defined: -%s", name)
			}
			return len(args)
		}
		o := flagOcc{name: name, at: i, n: 1, boolean: isBoolFlag(f)}
		switch {
		case o.boolean && hasValue:
			if _, err := strconv.ParseBool(value); err != nil {
				l.err = fmt.Errorf("invalid boolean value %q for -%s", value, name)
				return len(args)
			}
			o.value, o.hasValue = value, true
		case o.boolean:
			o.value = "true"
		case hasValue:
			o.value, o.hasValue = value, true
		case i+1 < len(args):
			o.value, o.hasValue, o.n = args[i+1], true, 2
		default:
			l.err = fmt.Errorf("flag needs an argument: -%s", name)
			return len(args)
		}
		l.flags = append(l.flags, o)
		i += o.n
	}
	return i
}

// occurrences are name's flags on l, in order.
func (l cmdLine) occurrences(name string) []flagOcc {
	var out []flagOcc
	for _, o := range l.flags {
		if o.name == name {
			out = append(out, o)
		}
	}
	return out
}

// given reports whether name is on l.
func (l cmdLine) given(name string) bool { return len(l.occurrences(name)) > 0 }

// value is name's last value on l (the one the command keeps), "" when it isn't given.
func (l cmdLine) value(name string) string {
	occ := l.occurrences(name)
	if len(occ) == 0 {
		return ""
	}
	return occ[len(occ)-1].value
}

// single is name's value, refusing it given twice: a guard and the command must read one value.
func (l cmdLine) single(name string) (string, bool, error) {
	occ := l.occurrences(name)
	switch len(occ) {
	case 0:
		return "", false, nil
	case 1:
		return occ[0].value, true, nil
	}
	return "", false, fmt.Errorf("-%s specified more than once", name)
}

// boolean is a bool flag's value (its last; false when not given), refusing it given twice.
func (l cmdLine) boolean(name string) (val, set bool, err error) {
	v, set, err := l.single(name)
	if err != nil || !set {
		return false, set, err
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, true, fmt.Errorf("-%s %q: want true or false", name, v)
	}
	return b, true, nil
}

// on reports whether the bool flag name reads as true (its last value).
func (l cmdLine) on(name string) bool {
	b, err := strconv.ParseBool(l.value(name))
	return err == nil && b && l.given(name)
}

// without is l's arguments without names' flags (each with its value).
func (l cmdLine) without(names ...string) []string {
	drop := map[int]bool{}
	for _, o := range l.flags {
		if slices.Contains(names, o.name) {
			for k := o.at; k < o.at+o.n; k++ {
				drop[k] = true
			}
		}
	}
	var out []string
	for i, a := range l.args {
		if !drop[i] {
			out = append(out, a)
		}
	}
	return out
}

// suiteOwn are sax-check suite's own flags.
type suiteOwn struct {
	config, mode, assert, saxDir, inventory string
	statusOnly                              bool
}

// register adds suite's own flags to fs.
func (s *suiteOwn) register(fs *flag.FlagSet) {
	fs.StringVar(&s.config, "config", "", "vendor.json (docs/check/config.md)")
	fs.StringVar(&s.mode, "mode", modeKeyed, "suite mode: keyed (default), keyless, accountless or pick; cases runs vendor.json's own cases (docs/check/config-suites.md)")
	fs.StringVar(&s.assert, "assert", "", "with -mode keyed, the assertion that decides pass/fail (default api-calls-succeed); others advise")
	fs.BoolVar(&s.statusOnly, "status-only", false, "with fix on a task its outcome check doesn't decide (none, or -assert names another check): compare statuses anyway, and say so in fix.json and its report")
	fs.StringVar(&s.saxDir, "sax-dir", "", "a sax checkout's module folder, for a sax-check built from it")
	fs.StringVar(&s.inventory, "inventory", "", "with -mode pick, an inventory.json (sax config crawl's) to compare the pick prompts with: a note names each that shares six words in a row with the vendor's pages")
}

// suiteLine is a suite operation's arguments read once: suite's own flags, then its command's.
type suiteLine struct {
	own cmdLine // suite's flags
	cmd cmdLine // its command's (name "" when there's none)
}

// parseSuite reads suite's arguments as runSuiteCmd does: its own flags (up to "--" or the first
// other argument), then the command, by its canonical name, with its arguments.
func parseSuite(args []string) suiteLine {
	fs := flag.NewFlagSet("sax-check suite", flag.ContinueOnError)
	new(suiteOwn).register(fs)
	own := parseWith(fs, args, false)
	l := suiteLine{own: own}
	if own.err != nil || own.help || len(own.pos) == 0 {
		return l
	}
	l.cmd = parseCommand(own.pos[0], own.pos[1:])
	return l
}

// suiteLineOf is o's suite line; for another operation, one with no command.
func suiteLineOf(o op) suiteLine {
	if o.Handler != opSuite {
		return suiteLine{}
	}
	return parseSuite(o.Args)
}

// refuseUnparsed refuses a command line its command won't parse, before anything runs, as the
// command says it: the flag package's reason and the command's flags (exit 2).
func refuseUnparsed(l cmdLine, stderr io.Writer) int {
	if fs, ok := commandFlagSet(l.name); ok {
		var b bytes.Buffer
		fs.SetOutput(&b)
		if err := fs.Parse(l.args); err != nil && !errors.Is(err, flag.ErrHelp) {
			stderr.Write(b.Bytes())
			return 2
		}
	}
	fmt.Fprintln(stderr, l.err)
	return 2
}

// globalNames are sax-check's global flags, taken out of a command line anywhere before a
// suite's "--" (takeGlobalFlags, takeFailOn).
var globalNames = []string{"format", "non-interactive", "quick", "fail-on", "min-graded", jsonFileFlag}

// forwardedValues are the positions in args of tokens that are another flag's value, as the
// command the line runs will read them: a global flag's name there is that flag's value
// (-run-dir --quick is a run folder named --quick), never a global flag. Only a line whose
// command sax-check parses is known (the default check, suite and the pillar commands); the scan
// stops at a suite's "--".
func forwardedValues(args []string) map[int]bool {
	vals := map[int]bool{}
	i := 0
	for i < len(args) { // global flags before the command
		n, _, hasV, ok := flagName(args[i])
		if !ok || !slices.Contains(globalNames, n) {
			break
		}
		if !hasV && n != "quick" && n != "non-interactive" {
			i++
		}
		i++
	}
	if i >= len(args) {
		return vals
	}
	walk := func(start int, lookup func(string) *flag.Flag) {
		for k := start; k < len(args); k++ {
			if args[k] == "--" {
				return
			}
			n, _, hasV, ok := flagName(args[k])
			if !ok || hasV || slices.Contains(globalNames, n) {
				continue
			}
			if f := lookup(n); f != nil && !isBoolFlag(f) {
				vals[k+1] = true
				k++
			}
		}
	}
	fsLookup := func(fs ...*flag.FlagSet) func(string) *flag.Flag {
		return func(n string) *flag.Flag {
			for _, s := range fs {
				if s == nil {
					continue
				}
				if f := s.Lookup(n); f != nil {
					return f
				}
			}
			return nil
		}
	}
	word := args[i]
	switch {
	case strings.HasPrefix(word, "-"):
		walk(i, fsLookup(lineFlagSet("check")))
	case word == opSuite:
		sfs := flag.NewFlagSet("suite", flag.ContinueOnError)
		new(suiteOwn).register(sfs)
		own := parseWith(sfs, args[i+1:], false)
		walk(i+1, fsLookup(sfs))
		if own.ended || len(own.pos) == 0 {
			return vals
		}
		at := len(args) - len(own.pos)
		walk(at+1, fsLookup(lineFlagSet(own.pos[0])))
	case isPillar(word):
		cmd, start := pillarCommand(args[i:])
		if cmd == "" {
			return vals
		}
		pfs := flag.NewFlagSet("pillar", flag.ContinueOnError)
		new(suiteOwn).register(pfs) // the pillars' own flags: -config, -mode, -sax-dir...
		walk(i+start, fsLookup(pfs, lineFlagSet(cmd)))
	}
	return vals
}

// pillarCommand is the command a pillar line's arguments go to (lineFlagSet's name) and where
// they start; "" for a line whose command sax-check doesn't parse.
func pillarCommand(args []string) (string, int) {
	word, sub := args[0], ""
	if len(args) > 1 {
		sub = args[1]
	}
	switch word + " " + sub {
	case "discover probe", "report rebuild":
		return "check", 2
	case "discover keyless":
		return "run", 2
	case "preference run", "preference reclassify":
		return "pick", 2
	}
	switch {
	case word == "experience" && slices.Contains(experienceCommands, sub):
		return sub, 2
	case slices.Contains(supportCommands, word):
		return word, 1
	}
	return "", 0
}
