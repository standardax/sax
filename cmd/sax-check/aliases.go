package main

// The command tree: Discover, Preference, Experience (docs/check/commands.md). Every
// pillar command lowers to an operation, one of sax-check's entry points and the exact
// arguments it gets, so a new form runs the same code its old form ran. The old forms keep
// working for one minor release: modernize names each documented one's new form, for the note
// main prints, and TestAliasGoldens holds both to the same operation.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/saxconfig"
)

// The entry points an operation names: today's dispatch in run.
const (
	opCheck      = "check"       // the default check: parseOptions' flags
	opSuite      = "suite"       // sax-check suite [flags] -- <command> [args]
	opCrawl      = "crawl"       // sax-check crawl
	opInventory  = "inventory"   // sax-check inventory
	opLiveNotice = "live-notice" // sax-check live-notice
	opConfig     = "config"      // sax-check config
)

// op is what a command line does: the entry point and the arguments it gets.
type op struct {
	Handler string
	Args    []string
}

func (o op) String() string { return o.Handler + " " + strings.Join(o.Args, " ") }

// pillars are the first words of the new command tree.
var pillars = []string{"discover", "preference", "experience", "report", "test", "judge", "pin", "accept", "mcp-auth"}

// isPillar reports whether word starts a pillar command.
func isPillar(word string) bool { return slices.Contains(pillars, word) }

// configKind is what a config file is: kindSuite, a config suite (a v2 config, or a vendor.json
// with cases), whose cases experience runs; kindTasks, a vendor.json of tasks.
const (
	kindSuite = "suite"
	kindTasks = "tasks"
)

// kindOfFile reads path's kind. A file that can't be read or parsed is an error the operation
// would say anyway; it's said here, before anything runs.
func kindOfFile(path string) (string, error) {
	b, err := configv2.ReadFile(path)
	if err != nil {
		return "", err
	}
	v, _, err := configv2.DetectVersion(path, b)
	if err != nil {
		return "", err
	}
	if v >= 2 {
		return kindSuite, nil
	}
	if _, ok, err := saxconfig.VendorPart(b); err != nil && !errors.Is(err, saxconfig.ErrConfigGuards) {
		return "", fmt.Errorf("%s: %w", path, err)
	} else if ok {
		return kindSuite, nil
	}
	return kindTasks, nil
}

// lowering is what lowerPillar needs from outside: a config's kind, and the config found in the
// current folder when -config isn't given. Tests stand in for both.
type lowering struct {
	kindOf func(path string) (string, error)
	find   func() (string, error)
}

// defaultLowering reads files and the current folder.
var defaultLowering = lowering{
	kindOf: kindOfFile,
	find: func() (string, error) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		return findConfig(wd)
	},
}

// suiteFlags are suite's own flags (before --), in the order an operation lists them.
var suiteFlags = []string{"config", "mode", "assert", "status-only", "sax-dir", "inventory"}

// boolFlags are the pillar flags that take no value.
var boolFlags = []string{"status-only", "accountless"}

// pillarArgs are a pillar command's own flags, taken out of its arguments, and the rest, in order.
type pillarArgs struct {
	flags map[string]string
	rest  []string
}

// flagName is arg's flag name and its value after "=", when arg is a flag: "-config=x" is
// ("config", "x", true, true).
func flagName(arg string) (name, value string, hasValue, ok bool) {
	if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
		return "", "", false, false
	}
	name = strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
	name, value, hasValue = strings.Cut(name, "=")
	return name, value, hasValue, name != ""
}

// takePillarFlags splits args into the flags in own (each at most once) and the rest. A new form
// takes no "--": its command's flags follow its own directly.
func takePillarFlags(args, own []string) (pillarArgs, error) {
	p := pillarArgs{flags: map[string]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return p, errors.New(`the new command forms take no "--": put the command's flags after it directly`)
		}
		name, value, hasValue, ok := flagName(a)
		if !ok || !slices.Contains(own, name) {
			p.rest = append(p.rest, a)
			continue
		}
		if _, dup := p.flags[name]; dup {
			return p, fmt.Errorf("-%s is given twice", name)
		}
		switch {
		case slices.Contains(boolFlags, name):
			if hasValue && value != "true" {
				return p, fmt.Errorf("-%s takes no value", name)
			}
			p.flags[name] = "true"
		case hasValue:
			p.flags[name] = value
		case i+1 < len(args) && !strings.HasPrefix(args[i+1], "-"):
			i++
			p.flags[name] = args[i]
		default:
			return p, fmt.Errorf("-%s needs a value (write -%s=value for one starting with -)", name, name)
		}
	}
	return p, nil
}

// config is -config's file, else the one config in the current folder.
func (l lowering) config(p pillarArgs) (string, error) {
	if c := p.flags["config"]; c != "" {
		return c, nil
	}
	return l.find()
}

// suiteOp is suite's operation: its own flags in suiteFlags' order, "--", the command and its args.
func suiteOp(flags map[string]string, cmd string, rest []string) op {
	var args []string
	for _, f := range suiteFlags {
		v, ok := flags[f]
		switch {
		case !ok:
		case f == "status-only":
			args = append(args, "-"+f)
		default:
			args = append(args, "-"+f, v)
		}
	}
	args = append(args, "--", cmd)
	return op{opSuite, append(args, rest...)}
}

// errNotBuilt is a pillar command reserved for a later release.
type errNotBuilt string

func (e errNotBuilt) Error() string { return string(e) }

// experienceCommands are experience's subcommands: suite's commands under its file's mode.
var experienceCommands = []string{"run", "fix", "validate", "manifest", "plan", "list", "outcomes", "samples"}

// supportCommands are the top-level commands that are suite's commands under the file's mode.
var supportCommands = []string{"report", "judge", "pin", "accept", "mcp-auth"}

// lowerPillar is a new-form command line's operation. args[0] is a pillar (isPillar).
func (l lowering) lowerPillar(args []string) (op, error) {
	word, sub := args[0], ""
	rest := args[1:]
	switch word {
	case "discover", "preference", "experience":
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return op{}, fmt.Errorf("%s needs a command: %s", word, pillarUsage[word])
		}
		sub, rest = rest[0], rest[1:]
	case "report":
		if len(rest) > 0 && rest[0] == "rebuild" {
			sub, rest = "rebuild", rest[1:]
		}
	}
	switch word + " " + sub {
	case "discover probe":
		p, err := takePillarFlags(rest, []string{"config"})
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		for _, a := range p.rest {
			if n, _, _, ok := flagName(a); ok && slices.Contains(probeRefuses, n) {
				return op{}, fmt.Errorf("discover probe takes no -%s: it reads the public surfaces only", n)
			}
		}
		return op{opCheck, append([]string{"-config", cfg, "-static-only"}, p.rest...)}, nil
	case "discover keyless":
		// A config suite's cases run keyless with run's -keyless; a vendor.json's tasks in
		// sax-check's keyless mode. -mode keyless runs a config suite's own tasks keyless.
		p, err := takePillarFlags(rest, []string{"config", "sax-dir", "mode"})
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		kind, err := l.kindOf(cfg)
		if err != nil {
			return op{}, err
		}
		mode, set := p.flags["mode"]
		switch {
		case set && mode != modeKeyless && mode != modeCases:
			return op{}, fmt.Errorf("discover keyless -mode: %q must be keyless (a vendor.json's tasks) or cases (a config suite's cases)", mode)
		case !set && kind == kindSuite:
			mode = modeCases
		case !set:
			mode = modeKeyless
		}
		hasKeyless := false
		for _, a := range p.rest {
			if n, v, hasV, ok := flagName(a); ok && n == "keyless" {
				if hasV && v != "true" {
					return op{}, errors.New("discover keyless runs without the key: it takes no -keyless=" + v)
				}
				hasKeyless = true
			}
		}
		if mode == modeCases && !hasKeyless {
			p.rest = append([]string{"-keyless"}, p.rest...)
		}
		p.flags["config"], p.flags["mode"] = cfg, mode
		return suiteOp(p.flags, "run", p.rest), nil
	case "discover crawl":
		return op{opCrawl, rest}, nil
	case "discover inventory":
		return op{opInventory, rest}, nil
	case "discover brief":
		return op{}, errNotBuilt("discover brief (the authoring brief) isn't in this release: write the config from the product's docs and sax-check instructions")
	case "preference run", "preference reclassify":
		p, err := takePillarFlags(rest, []string{"config", "sax-dir", "inventory"})
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		p.flags["config"], p.flags["mode"] = cfg, modePick
		if sub == "reclassify" {
			p.rest = append([]string{"-reclassify"}, p.rest...)
		}
		return suiteOp(p.flags, "pick", p.rest), nil
	case "experience record":
		return op{}, errNotBuilt("experience record (grounding each case in a recorded reference run) isn't in this release: use experience samples import")
	case "test ":
		p, err := takePillarFlags(rest, []string{"config", "sax-dir"})
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		p.flags["config"], p.flags["mode"] = cfg, modeCases
		return suiteOp(p.flags, "test", p.rest), nil
	case "report rebuild":
		p, err := takePillarFlags(rest, []string{"config"})
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		return op{opCheck, append([]string{"-config", cfg, "-report"}, p.rest...)}, nil
	}
	if word == "experience" && slices.Contains(experienceCommands, sub) || slices.Contains(supportCommands, word) && sub == "" {
		cmd := sub
		if cmd == "" {
			cmd = word
		}
		own := []string{"config", "mode", "assert", "status-only", "sax-dir", "inventory", "accountless"}
		p, err := takePillarFlags(rest, own)
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		kind, err := l.kindOf(cfg)
		if err != nil {
			return op{}, err
		}
		mode, err := pillarMode(p.flags, kind)
		if err != nil && word != "experience" && (p.flags["mode"] == modeKeyless || p.flags["mode"] == modePick) {
			mode, err = p.flags["mode"], nil // report, judge, pin, accept and mcp-auth work in every mode
		}
		if err != nil {
			return op{}, err
		}
		delete(p.flags, "accountless")
		p.flags["config"], p.flags["mode"] = cfg, mode
		return suiteOp(p.flags, cmd, p.rest), nil
	}
	if sub != "" {
		return op{}, fmt.Errorf("%s %s isn't a command: %s", word, sub, pillarUsage[word])
	}
	return op{}, fmt.Errorf("%s isn't a command; sax-check help lists them", word)
}

// probeRefuses are the default check's flags discover probe refuses: it reads public surfaces only.
var probeRefuses = []string{"keyed", "static-only", "report", "allow-accountless", "allow-live", "rejudge"}

// pillarMode is an experience or support command's mode: -mode, or --accountless, else the
// file's (a config suite's cases, a vendor.json's tasks keyed).
func pillarMode(flags map[string]string, kind string) (string, error) {
	mode, set := flags["mode"]
	if flags["accountless"] == "true" {
		if set && mode != modeAccountless {
			return "", fmt.Errorf("--accountless and -mode %s disagree: give one", mode)
		}
		return modeAccountless, nil
	}
	switch {
	case !set && kind == kindSuite:
		return modeCases, nil
	case !set:
		return modeKeyed, nil
	case mode == modeKeyless:
		return "", errors.New("-mode keyless is sax-check discover keyless")
	case mode == modePick:
		return "", errors.New("-mode pick is sax-check preference run")
	case mode == modeKeyed, mode == modeCases, mode == modeAccountless:
		return mode, nil
	}
	return "", fmt.Errorf("-mode: %q must be keyed, accountless or cases", mode)
}

// pillarUsage are each pillar's commands, for its usage line.
var pillarUsage = map[string]string{
	"discover":   "probe, keyless, crawl, inventory or brief",
	"preference": "run or reclassify",
	"experience": "run, fix, validate, manifest, plan, list, outcomes or samples",
	"report":     "report [flags], or report rebuild -run-dir dir",
}

// commandTree is sax-check help: the pillars first, then the rest.
const commandTree = `usage: sax-check <command> [flags]   (sax-check <command> -h lists a command's flags)

Discover: can agents find and start using the product?
  discover probe       the static probe: site, docs, robots.txt, llms.txt, OpenAPI, MCP (free)
  discover keyless     agents run the tasks without a key: how far they get
  discover crawl       crawl the product's pages into inventory.json (crawl credits)
  discover inventory   read a saved inventory

Preference: do agents pick it?
  preference run         the pick study: open prompts and head-to-heads
  preference reclassify  classify a pick run folder's answers again

Experience: can agents do the work?
  experience run       the cases (a config suite) or the tasks with the key (a vendor.json)
  experience fix       try a change against the baseline
  experience validate  check the cases offline (-live: against the product; -judges: the judges)
  experience manifest | plan | list | outcomes | samples

Config and results:
  config check|expand|flatten|schema   offline config tools
  test                 the config's own tests, offline
  report               the run folder's report; report rebuild writes a check's report again
  judge | pin | accept | mcp-auth
  live-notice          the live-key notice for a command's credentials and cap
  doctor               what a run needs, checked: Docker, images, keys (--for a pillar)
  instructions         how to write a config (sax-check instructions <topic>)

Every command takes --format json (stdout one JSON document, stderr one error envelope) and
--non-interactive (also on under an agent with no terminal: a prompt is an error naming its flag).

The full check (probe, keyless runs and the pick study; -keyed with the key):
  sax-check -config vendor.json [flags]   (sax-check -h lists its flags)`

// modernize is an old documented form's new form (docs/check/commands.md, "Old command forms"),
// for the note main prints: ok is false for a new form, the default check, and any combination
// the old forms' table doesn't list. kindOf reads the config's kind, so a mode the file decides
// isn't written out and one it doesn't decide is.
func modernize(args []string, kindOf func(string) (string, error)) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	switch args[0] {
	case "crawl", "inventory":
		return append([]string{"discover"}, args...), true
	case "suite":
		return modernizeSuite(args[1:], kindOf)
	}
	if !strings.HasPrefix(args[0], "-") {
		return nil, false
	}
	// The default check: only -static-only and -report change form.
	var cfg string
	var static, report bool
	var rest []string
	for i := 0; i < len(args); i++ {
		name, value, hasValue, ok := flagName(args[i])
		switch {
		case ok && name == "config" && cfg == "":
			if hasValue {
				cfg = value
			} else if i+1 < len(args) {
				i++
				cfg = args[i]
			}
		case ok && name == "static-only" && !hasValue:
			static = true
		case ok && name == "report" && !hasValue:
			report = true
		default:
			rest = append(rest, args[i])
		}
	}
	for _, a := range rest {
		if n, _, _, ok := flagName(a); ok && (n == "config" || static && slices.Contains(probeRefuses, n)) {
			return nil, false // a second -config, or a flag discover probe refuses: no single new form
		}
	}
	switch {
	case cfg == "" || static == report:
		return nil, false
	case static:
		return append([]string{"discover", "probe", "-config", cfg}, rest...), true
	}
	return append([]string{"report", "rebuild", "-config", cfg}, rest...), true
}

// modernizeSuite is modernize for suite's arguments.
func modernizeSuite(args []string, kindOf func(string) (string, error)) ([]string, bool) {
	i := slices.Index(args, "--")
	if i < 0 || i == len(args)-1 {
		return nil, false
	}
	p, err := takePillarFlags(args[:i], suiteFlags)
	if err != nil || len(p.rest) > 0 {
		return nil, false
	}
	cmd, rest := args[i+1], args[i+2:]
	mode := p.flags["mode"]
	if mode == "" {
		mode = modeKeyed
	}
	cfg := p.flags["config"]
	if cmd == "schema" && mode == modeCases && len(rest) == 0 && len(p.flags) == 1 {
		return []string{"config", "schema", "--v1"}, true
	}
	if cfg == "" {
		return nil, false
	}
	with := func(words []string, keep ...string) []string {
		out := append(words, "-config", cfg)
		for _, f := range suiteFlags[2:] {
			if v, ok := p.flags[f]; ok && slices.Contains(keep, f) {
				if f == "status-only" {
					out = append(out, "-"+f)
				} else {
					out = append(out, "-"+f, v)
				}
			}
		}
		return append(out, rest...)
	}
	// only reports whether p's flags are among allowed (config and mode always are).
	only := func(allowed ...string) bool {
		for f := range p.flags {
			if f != "config" && f != "mode" && !slices.Contains(allowed, f) {
				return false
			}
		}
		return true
	}
	switch {
	case mode == modeKeyless && cmd == "run" && only("sax-dir"):
		kind, err := kindOf(cfg)
		if err != nil {
			return nil, false
		}
		out := with([]string{"discover", "keyless"}, "sax-dir")
		if kind == kindSuite {
			out = slices.Insert(out, 4, "-mode", modeKeyless)
		}
		return out, true
	case mode == modePick && cmd == "pick" && only("sax-dir", "inventory"):
		return with([]string{"preference", "run"}, "sax-dir", "inventory"), true
	case mode == modeCases && cmd == "test" && only("sax-dir"):
		return with([]string{"test"}, "sax-dir"), true
	}
	var words []string
	switch {
	case slices.Contains(experienceCommands, cmd) && (mode == modeKeyed || mode == modeCases || mode == modeAccountless):
		words = []string{"experience", cmd}
	case slices.Contains(supportCommands, cmd):
		words = []string{cmd}
	default:
		return nil, false
	}
	kind, err := kindOf(cfg)
	if err != nil {
		return nil, false
	}
	keep := []string{"assert", "status-only", "sax-dir", "inventory"}
	out := with(words, keep...)
	derived, _ := pillarMode(map[string]string{}, kind)
	switch {
	case mode == modeAccountless:
		out = slices.Insert(out, len(words)+2, "--accountless")
	case mode != derived:
		out = slices.Insert(out, len(words)+2, "-mode", mode)
	}
	return out, true
}

// deprecationNote is the one stderr line an old form prints.
func deprecationNote(old, now []string) string {
	return fmt.Sprintf("note: `%s` is now `%s`; the old form is removed in the next minor release", shownLine(old), shownLine(now))
}

// shownLine is a command line for a note: "sax-check" and its arguments, a config's path as its
// base name.
func shownLine(args []string) string {
	out := []string{"sax-check"}
	for i, a := range args {
		switch n, v, hasV, ok := flagName(a); {
		case i > 0 && (args[i-1] == "-config" || args[i-1] == "--config"):
			a = filepath.Base(a)
		case ok && n == "config" && hasV:
			a = strings.SplitN(a, "=", 2)[0] + "=" + filepath.Base(v)
		}
		if strings.ContainsAny(a, " \t\"'") {
			a = strconv.Quote(a)
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}
