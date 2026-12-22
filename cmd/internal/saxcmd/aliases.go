package saxcmd

// The command tree: Discover, Preference, Experience (docs/check/commands.md). Every
// pillar command lowers to an operation, one of sax-check's entry points and the exact
// arguments it gets, so a new form runs the same code its old form ran. The old forms keep
// working for one minor release: modernize names each documented one's new form, for the note
// main prints, and TestAliasGoldens holds both to the same operation.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/secrets"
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
	opBrief      = "brief"       // sax-check discover brief
	opFind       = "find"        // sax test find without --out: the check -static-only, printed, no folder kept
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
	// hasPicks reports whether a config suite has pick studies of its own (picks) and no pick
	// section: preference run runs them in the cases' mode. nil: none has.
	hasPicks func(path string) bool
	// now, getenv and folderKind stand in for the clock (a paid run's own folder), the
	// environment (the quick test's agent) and a run folder's kind (report --regrade); nil: the
	// real ones.
	now        func() time.Time
	getenv     func(string) string
	folderKind func(dir string) string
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
	hasPicks: picksOfFile,
}

// picksOfFile reports whether path is a v1 config suite with pick studies of its own (a
// non-empty "picks" list) and no vendor pick study ("pick"); false for anything else, or a file
// it can't read. It reads as the config's loader does (configv2.ReadFile: a regular file only,
// never waiting on a FIFO, bounded).
func picksOfFile(path string) bool {
	b, err := configv2.ReadFile(path)
	if err != nil {
		return false
	}
	if v, _, err := configv2.DetectVersion(path, b); err != nil || v >= 2 {
		return false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(b, &top) != nil {
		return false
	}
	var picks []json.RawMessage
	if json.Unmarshal(top["picks"], &picks) != nil || len(picks) == 0 {
		return false
	}
	pick := strings.TrimSpace(string(top["pick"]))
	return pick == "" || pick == "null"
}

// suiteFlags are suite's own flags (before --), in the order an operation lists them.
var suiteFlags = []string{"config", "mode", "assert", "status-only", "sax-dir", "inventory"}

// boolFlags are the pillar flags that take no value.
var boolFlags = []string{"status-only", "accountless"}

// pillarArgs are a pillar command's own flags, taken out of its arguments, and the rest, in order.
type pillarArgs struct {
	flags map[string]string
	rest  []string
	fs    *flag.FlagSet // the command's flags (lineFlagSet), nil when sax-check doesn't parse them
}

// lineFlagSet is the flag set a pillar command's arguments go to: "check" for the default
// check's, a command's (commandFlagSet), nil for none sax-check parses.
func lineFlagSet(cmd string) *flag.FlagSet {
	if cmd == "check" {
		fs, _ := checkFlagSet(&options{})
		return fs
	}
	if fs, ok := commandFlagSet(cmd); ok {
		return fs
	}
	return nil
}

// help reports whether p's command line asks for its help: -h in a flag's place, never a flag's
// value (a command sax-check doesn't parse: anywhere).
func (p pillarArgs) help() bool {
	if p.fs == nil {
		return helpToken(p.rest)
	}
	return parseWith(p.fs, p.rest, p.fs.Name() == "mcp-auth").help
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

// takePillarFlags splits args into the flags in own (each at most once) and the rest, the
// arguments of cmd (lineFlagSet). A new form takes no "--": its command's flags follow its own
// directly. A value of one of cmd's flags is never taken for a pillar flag (-run-dir -config is
// a run folder named -config).
func takePillarFlags(args, own []string, cmd string) (pillarArgs, error) {
	p := pillarArgs{flags: map[string]string{}, fs: lineFlagSet(cmd)}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return p, errors.New(`the new command forms take no "--": put the command's flags after it directly`)
		}
		name, value, hasValue, ok := flagName(a)
		if !ok || !slices.Contains(own, name) {
			p.rest = append(p.rest, a)
			if f := p.lookup(name); ok && f != nil && !hasValue && !isBoolFlag(f) && i+1 < len(args) {
				i++ // its value, the command's
				p.rest = append(p.rest, args[i])
			}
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

// lookup is the command's flag name, nil when it has none (or sax-check doesn't parse it).
func (p pillarArgs) lookup(name string) *flag.Flag {
	if p.fs == nil {
		return nil
	}
	return p.fs.Lookup(name)
}

// config is -config's file, else the one config in the current folder. A command asked for its
// help (-h) needs none: "" when there's none to find.
func (l lowering) config(p pillarArgs) (string, error) {
	if c := p.flags["config"]; c != "" {
		return c, nil
	}
	c, err := l.find()
	if err != nil && p.help() {
		return "", nil
	}
	return c, err
}

// kind is cfg's kind; with no config (a command's help, config), a config suite's.
func (l lowering) kind(cfg string) (string, error) {
	if cfg == "" {
		return kindSuite, nil
	}
	return l.kindOf(cfg)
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
var experienceCommands = []string{"run", "fix", "validate", "manifest", "plan", "list", "outcomes", "samples", "record"}

// supportCommands are the top-level commands that are suite's commands under the file's mode.
var supportCommands = []string{"report", "judge", "pin", "accept", "mcp-auth"}

// lowerPillar is a new-form command line's operation. args[0] is a pillar (isPillar).
func (l lowering) lowerPillar(args []string) (op, error) {
	word, sub := args[0], ""
	rest := args[1:]
	switch word {
	case "discover", "preference", "experience":
		if len(rest) > 0 && helpToken(rest[:1]) {
			return op{Handler: "help", Args: []string{word}}, nil // <pillar> -h: its commands
		}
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
		p, err := takePillarFlags(rest, []string{"config"}, "check")
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		for _, a := range p.rest {
			if n, _, _, ok := flagName(a); ok && slices.Contains(probeRefuses, n) {
				return op{}, fmt.Errorf("test find takes no -%s: it reads the public surfaces only", n)
			}
		}
		return op{opCheck, append([]string{"-config", cfg, "-static-only"}, p.rest...)}, nil
	case "discover keyless":
		return l.lowerKeyless(rest)
	case "discover crawl":
		return op{opCrawl, rest}, nil
	case "discover inventory":
		return op{opInventory, rest}, nil
	case "discover brief":
		return op{opBrief, rest}, nil
	case "preference run", "preference reclassify":
		p, err := takePillarFlags(rest, []string{"config", "sax-dir", "inventory"}, "pick")
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		if sub == "reclassify" {
			if err := refuseOwn(p.rest, "reclassify", "report --regrade"); err != nil {
				return op{}, err
			}
			p.rest = append([]string{"-reclassify"}, p.rest...)
		}
		p.flags["config"], p.flags["mode"] = cfg, modePick
		if l.hasPicks != nil && l.hasPicks(cfg) {
			p.flags["mode"] = modeCases // a config suite's own pick studies (picks): its cases' mode runs them
		}
		return suiteOp(p.flags, "pick", p.rest), nil
	case "test ":
		p, err := takePillarFlags(rest, []string{"config", "sax-dir"}, "test")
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
		p, err := takePillarFlags(rest, []string{"config"}, "check")
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		if err := refuseOwn(p.rest, "report", "report --rebuild"); err != nil {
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
		p, err := takePillarFlags(rest, own, cmd)
		if err != nil {
			return op{}, err
		}
		cfg, err := l.config(p)
		if err != nil {
			return op{}, err
		}
		kind, err := l.kind(cfg)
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
	return op{}, fmt.Errorf("%s isn't a command; sax help lists them", word)
}

// lowerKeyless is discover keyless's operation: a config suite's cases run with run's -keyless,
// a vendor.json's tasks in sax-check's keyless mode; -mode keyless runs a config suite's own tasks
// keyless.
func (l lowering) lowerKeyless(rest []string) (op, error) {
	// A config suite's cases run keyless with run's -keyless; a vendor.json's tasks in
	// sax-check's keyless mode. -mode keyless runs a config suite's own tasks keyless.
	p, err := takePillarFlags(rest, []string{"config", "sax-dir", "mode"}, "run")
	if err != nil {
		return op{}, err
	}
	cfg, err := l.config(p)
	if err != nil {
		return op{}, err
	}
	kind, err := l.kind(cfg)
	if err != nil {
		return op{}, err
	}
	mode, set := p.flags["mode"]
	switch {
	case set && mode != modeKeyless && mode != modeCases:
		return op{}, fmt.Errorf("test use --keyless -mode: %q must be keyless (a vendor.json's tasks) or cases (a config suite's cases)", mode)
	case !set && kind == kindSuite:
		mode = modeCases
	case !set:
		mode = modeKeyless
	}
	// Any -keyless token that doesn't read as true is refused, wherever it stands (even as
	// another flag's value), and run's own -keyless always goes first: no later token can
	// turn it off.
	for _, a := range p.rest {
		if n, v, hasV, ok := flagName(a); ok && n == "keyless" && hasV {
			if b, err := strconv.ParseBool(v); err != nil || !b {
				return op{}, errors.New("test use --keyless runs without the key: it takes no -keyless=" + v)
			}
		}
	}
	if mode == modeCases {
		p.rest = append([]string{"-keyless"}, p.rest...)
	}
	p.flags["config"], p.flags["mode"] = cfg, mode
	return suiteOp(p.flags, "run", p.rest), nil
}

// refuseOwn refuses a flag the command form sets itself (report rebuild's -report, preference
// reclassify's -reclassify), in any spelling and position: a later -report=false would turn a
// rebuild back into a run.
func refuseOwn(rest []string, name, form string) error {
	for _, a := range rest {
		if n, _, _, ok := flagName(a); ok && n == name {
			return fmt.Errorf("%s sets -%s itself: leave it out", form, name)
		}
	}
	return nil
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
		return "", errors.New("-mode keyless is sax test use --keyless")
	case mode == modePick:
		return "", errors.New("-mode pick is sax test pick")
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
	case opLiveNotice:
		return args, true // config live-notice: the same command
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
		case ok && name == "static-only" && boolTrue(hasValue, value):
			static = true
		case ok && name == "report" && boolTrue(hasValue, value):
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
	case cfg == "" || static && report:
		return nil, false
	case !static && !report:
		// The default check: sax test --full, the same flags, on a vendor.json of tasks (on a
		// config, sax test --full runs its cases: no new form runs the check there).
		if k, err := kindOf(cfg); err != nil || k != kindTasks {
			return nil, false
		}
		return args, true
	case static:
		return append([]string{"discover", "probe", "-config", cfg}, rest...), true
	}
	return append([]string{"report", "rebuild", "-config", cfg}, rest...), true
}

// boolTrue reports whether a bool flag given bare, or with a value, reads as true
// (strconv.ParseBool, as Go's flag package reads it).
func boolTrue(hasValue bool, value string) bool {
	if !hasValue {
		return true
	}
	b, err := strconv.ParseBool(value)
	return err == nil && b
}

// suiteCommandAt is the index of suite's command in its arguments: after "--", or, without one,
// the first argument that isn't one of suite's own flags or its value (as suite's flag parse
// stops there); -1 when there's none.
func suiteCommandAt(args []string) int {
	if i := slices.Index(args, "--"); i >= 0 {
		if i == len(args)-1 {
			return -1
		}
		return i + 1
	}
	for i := 0; i < len(args); i++ {
		name, _, hasValue, ok := flagName(args[i])
		switch {
		case !ok:
			return i
		case !slices.Contains(suiteFlags, name):
			return -1 // a flag suite doesn't take: it refuses the line
		case !hasValue && name != "status-only":
			i++ // its value
		}
	}
	return -1
}

// modernizeSuite is modernize for suite's arguments.
func modernizeSuite(args []string, kindOf func(string) (string, error)) ([]string, bool) {
	at := suiteCommandAt(args)
	if at < 0 {
		return nil, false
	}
	own := args[:at]
	if len(own) > 0 && own[len(own)-1] == "--" {
		own = own[:len(own)-1]
	}
	p, err := takePillarFlags(own, suiteFlags, "")
	if err != nil || len(p.rest) > 0 {
		return nil, false
	}
	cmd, rest := args[at], args[at+1:]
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
	case mode == modeCases && cmd == "pick" && only("sax-dir", "inventory") && picksOfFile(cfg):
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

// sensitiveFlag reports whether a flag's value may be a key pasted where its variable belongs:
// any flag whose name has "key" or "secret" in it (-harness-key-env, -judge-key-env,
// -crawler-secret...), the bool -keyed and -keyless aside.
func sensitiveFlag(name string) bool {
	n := strings.ToLower(name)
	return n == "env" || n != "keyed" && n != "keyless" && (strings.Contains(n, "key") || strings.Contains(n, "secret"))
}

// maskedFlag reports whether a flag's value is never shown: a credential that is never a variable's
// name or a reference (a token, a password). -approve's and -live-notice's codes are sax's own,
// printed to the person, and the next lines carry them.
func maskedFlag(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "token") || strings.Contains(n, "password")
}

// shownFlagValue is a flag's value as a command line shows it: masked (maskedFlag), as a secret
// reference (sensitiveFlag), --url's as its scheme and host (a one-time link's path is its
// credential), any other through shownWord.
func shownFlagValue(name, v string) string {
	switch {
	case maskedFlag(name):
		return fmt.Sprintf("(a value of %d characters, not shown)", len(v))
	case sensitiveFlag(name):
		return shownSecrets(v)
	case strings.EqualFold(name, "url"):
		if u, err := url.Parse(v); err == nil && u.Scheme != "" && u.Host != "" && u.User == nil {
			return u.Scheme + "://" + redact.ShownText(u.Host) + "/…"
		}
		return fmt.Sprintf("(a value of %d characters, not shown)", len(v))
	}
	return shownWord(v)
}

// shownWord is any other word of a command line as shown: a URL without its user, password, query
// or fragment, and a value of a built-in secret format as "…" (a key pasted in the wrong place).
func shownWord(w string) string {
	if strings.Contains(w, "://") || strings.HasPrefix(w, "//") || urlishRE.MatchString(w) {
		return redact.ShownURL(w)
	}
	return redact.ShownText(w)
}

// urlishRE is a word with a user and password before a host, and no scheme (admin:pw@host/x).
var urlishRE = regexp.MustCompile(`^[^\s/@]*:[^\s@]*@`)

// shownSecrets is a sensitive flag's value as a note shows it: each comma-separated entry, and in
// a harness=value entry the value, through secrets.Shown (a reference as it is, anything else by
// its length); a harness name before "=" (harness=VAR) is shown as it is.
func shownSecrets(v string) string {
	parts := strings.Split(v, ",")
	for i, p := range parts {
		if h, val, ok := strings.Cut(p, "="); ok && knownHarness(h) {
			parts[i] = h + "=" + secrets.Shown(val)
		} else {
			parts[i] = secrets.Shown(p)
		}
	}
	return strings.Join(parts, ",")
}

// knownHarness reports whether h names a harness sax runs: only then is a value's "h=" its
// harness (a key's own "=" never shows what comes before it).
func knownHarness(h string) bool {
	_, ok := harness.CLI(strings.TrimSpace(h))
	return ok
}

// deprecationNote is the one stderr line an old form prints: the old line under the name it was
// run as, its new form under sax.
func deprecationNote(old, now []string) string {
	return fmt.Sprintf("note: `%s` is now `%s`; the old form is removed in the next minor release", shownLineWith(invokedAs, old, true), shownLineWith("sax", now, true))
}

// shownLine is a command line as typed, under the name sax was run as: an envelope's command, a record of what
// ran, its config's path kept (shell-quoted) so the line runs again from the same folder.
func shownLine(args []string) string { return shownLineAs(invokedAs, args) }

// shownLineAs is shownLine under the command name name: the next commands sax prints are run as given, so a
// config's path is kept as typed.
func shownLineAs(name string, args []string) string { return shownLineWith(name, args, false) }

// shownLineWith is a command line as shown; short names a config by its base name (a deprecation note's
// shorthand, never a line to run). Every other word is redacted as shownWord and the sensitive flags say.
func shownLineWith(name string, args []string, short bool) string {
	out := []string{name}
	keyCmd := false // past `key`: its arguments are where a key gets pasted (S3-SA3-2)
	for i, a := range args {
		prev, _, prevHasV, prevOK := "", "", false, false
		if i > 0 {
			prev, _, prevHasV, prevOK = flagName(args[i-1])
		}
		if keyCmd {
			out = append(out, quotedWord(shownKeyArg(prevKeyFlag(args, i), a), short))
			continue
		}
		if a == "key" && !(prevOK && !prevHasV) {
			keyCmd = true
		}
		switch n, v, hasV, ok := flagName(a); {
		case i > 0 && (args[i-1] == "-config" || args[i-1] == "--config") && secretValueAt(args, i-1):
			// "--config" was a sensitive flag's value (--api-token --config <x>): x is no config, and could be the
			// key the flag was meant to take.
			a = fmt.Sprintf("(a value of %d characters, not shown)", len(a))
		case i > 0 && (args[i-1] == "-config" || args[i-1] == "--config"):
			out = append(out, shownConfig(a, short))
			continue
		case prevOK && !prevHasV && (sensitiveFlag(prev) || maskedFlag(prev) || strings.EqualFold(prev, "url")):
			// A sensitive flag's value, whatever it looks like: a pasted key may start with "-",
			// and the flag takes it as its value all the same.
			a = shownFlagValue(prev, a)
		case ok && n == "config" && hasV:
			out = append(out, strings.SplitN(a, "=", 2)[0]+"="+shownConfig(v, short))
			continue
		case ok && hasV:
			a = strings.SplitN(a, "=", 2)[0] + "=" + shownFlagValue(n, v)
		default: // a positional, or a flag with no value of its own (a pasted key may look like one)
			a = shownWord(a)
		}
		out = append(out, quotedWord(a, short))
	}
	return strings.Join(out, " ")
}

// secretValueAt reports whether args[i] is the value of a sensitive or masked flag (or --url) given without one.
func secretValueAt(args []string, i int) bool {
	if i == 0 {
		return false
	}
	prev, _, hasV, ok := flagName(args[i-1])
	return ok && !hasV && (sensitiveFlag(prev) || maskedFlag(prev) || strings.EqualFold(prev, "url"))
}

// quotedWord is a shown word as a command line prints it: shell-quoted (shellWord) on a line to run, so the
// shell reads it as one word and expands nothing in it; a note's shorthand (short) quotes only a word with a
// space or a quote, as notes always have.
func quotedWord(a string, short bool) string {
	if !short {
		return shellWord(a)
	}
	if strings.ContainsAny(a, " \t\"'") {
		return strconv.Quote(a)
	}
	return a
}

// shownConfig is a config's path on a command line: its base name when short, else the path as typed through
// shownWord (a pasted key or a URL's credentials never shown) and shell-quoted, so the line runs as printed.
func shownConfig(path string, short bool) string {
	if short {
		path = shownWord(filepath.Base(path))
		if strings.ContainsAny(path, " \t\"'") {
			return strconv.Quote(path)
		}
		return path
	}
	return shellWord(shownWord(path))
}

// shownKeyArg is a word after `key` as a command line shows it: the subcommand and key upload's own flag names as they
// are, --env's value as secrets.Shown shows it, and every other word (a flag's value, an unknown flag, a positional)
// by its length: any of them could be a key pasted in the wrong place. prev is the key upload flag a has to be the
// value of ("" for none).
func shownKeyArg(prev, a string) string {
	hidden := func(v string) string { return fmt.Sprintf("(a value of %d characters, not shown)", len(v)) }
	switch {
	case prev == "env":
		return shownEnvName(a)
	case prev != "":
		return hidden(a)
	case a == "upload":
		return a
	}
	if n, v, hasV, ok := flagName(a); ok && slices.Contains(keyUploadFlags, n) {
		switch {
		case !hasV:
			return a
		case n == "env":
			return strings.SplitN(a, "=", 2)[0] + "=" + shownEnvName(v)
		}
		return strings.SplitN(a, "=", 2)[0] + "=" + hidden(v)
	}
	return hidden(a)
}

// shownEnvName is --env's value on a command line: as it is only when secrets.Shown keeps it and keyShapedEnv doesn't
// refuse it, else by its length.
func shownEnvName(v string) string {
	if !keyShapedEnv(v) && secrets.Shown(v) == v {
		return v
	}
	return fmt.Sprintf("(a value of %d characters, not shown)", len(v))
}

// keyUploadFlags are key upload's flags.
var keyUploadFlags = []string{"test", "env", "url", "class", "via-proxy"}

// prevKeyFlag is the key upload flag args[i] is the value of: the one before it, given without its value and not a
// bool ("" otherwise).
func prevKeyFlag(args []string, i int) string {
	if i == 0 {
		return ""
	}
	n, _, hasV, ok := flagName(args[i-1])
	if !ok || hasV || n == "via-proxy" || !slices.Contains(keyUploadFlags, n) {
		return ""
	}
	return n
}

// binaryNote is what a command line run as sax-check says when its form is unchanged: the binary's
// new name. An old form's note (deprecationNote) says it instead: a line prints one note at most.
const binaryNote = "note: `sax-check` is now `sax`; the old name is removed in the next minor release"

// noBinaryNote reports whether a command line prints no binary note: help and -version print
// only what they ask for.
func noBinaryNote(args []string) bool {
	if len(args) == 0 {
		return true
	}
	if n, _, _, ok := flagName(args[0]); ok && n == "version" || args[0] == "help" {
		return true
	}
	return slices.ContainsFunc(args, func(a string) bool { return a == "-h" || a == "-help" || a == "--help" })
}
