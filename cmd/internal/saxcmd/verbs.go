package saxcmd

// The command tree: three stages (find, pick, use) and the verbs test, fix and report
// (docs/check/commands.md). A new form is translated into the operation's internal form (the
// lowering in aliases.go: the same entry points and arguments the old forms ran), so a new form
// runs the code its old form ran. translate runs once, on the command line as typed; an old form
// passes through it unchanged.

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/authoring"
	"github.com/standardax/sax/internal/harness"
)

// verbs are the first words of the command tree.
var verbs = []string{"test", "fix", "report", "validate", "auth", "help", "config", "doctor", "instructions", "key", "version"}

// stages are test's stages, in the order an agent goes through a product.
var stages = []string{"find", "pick", "use"}

// pillarWords are the first words of the commands this tree replaced before any release: each
// is refused, naming its new form.
var pillarWords = map[string]string{
	"discover":   "sax test find (the probe), sax test use --keyless, sax test <domain> (the brief), sax config crawl",
	"preference": "sax test pick, sax report <folder> --regrade",
	"experience": "sax test use, sax fix <case>, sax validate, sax config manifest|plan|samples|record",
	"judge":      "sax report <folder> --regrade --case <id>",
	"pin":        "sax config pin",
	"accept":     "sax validate --accept <folder>",
	"mcp-auth":   "sax auth mcp",
}

// globalValued and globalBools are the flags every command takes (agentmode.go, failon.go): a
// valued one's value is never a positional argument.
var (
	globalValued = []string{"format", "fail-on", "min-graded", jsonFileFlag}
	globalBools  = []string{"quick", "non-interactive"}
)

// pillarValued are the flags the lowering takes before a command's own (aliases.go): a value of
// one is never a positional argument.
var pillarValued = []string{"config", "sax-dir", "mode", "assert", "inventory"}

// translation is a new form's internal form: the arguments the lowering takes, notes to print
// before it runs, and find's free probe to run first (a config's bare sax test), printed.
type translation struct {
	args  []string
	notes []string
	find  []string
	// contract names the new form's builder (contractCommands) when the command prints the output
	// contract; "" when it prints as its old form did. verbose is its -v (or --verbose), taken out
	// of the line; subject is what its header names (test <domain>'s domain).
	contract string
	verbose  bool
	subject  string
	// folder and reportCase are sax report <folder>'s folder and --case (contractReport); with
	// older, sax report --compare <older> <newer>'s folders (folder the newer: contractCompare).
	folder     string
	reportCase string
	older      string
	// reportPair is sax report <fix folder>'s --pair.
	reportPair string
	// capEstimate is sax fix's line lowered with -estimate-only, set when the new form names no
	// --max-usd (U-NEEDS-CAP: fixNeedsCap runs it, then refuses).
	capEstimate []string
	// quickReport: the line reports quick runs' folders only (--compare of two), which their guard
	// takes without --quick.
	quickReport bool
	// estimateOnly: --dry-run lowered the line to -estimate-only; what it runs must read so
	// (checkDryRun), so a malformed line never becomes a paid run.
	estimateOnly bool
}

// verbArgs are a verb's arguments split: its own flags (name to value, "true" for a bool), the
// positional arguments, and the rest, the command's flags with their values, in order.
type verbArgs struct {
	own  map[string]string
	pos  []string
	rest []string
	// flags are rest's flags as the split read them (a flag's value never taken for a flag): each
	// name's last value, "true" for a bool given bare.
	flags map[string]string
}

// restOn reports whether bool flag name of rest is on, as the split read it (=false is off).
func (v verbArgs) restOn(name string) bool {
	b, err := strconv.ParseBool(v.flags[name])
	return err == nil && b
}

// splitVerb splits args. own and ownBools are the verb's own flags; cmd is the command its rest
// goes to (lineFlagSet; several, comma-separated, when it isn't known yet: a flag valued in any of
// them takes its value), so a value of one of its flags is never taken for a positional argument.
func splitVerb(args, own, ownBools []string, cmd string) (verbArgs, error) {
	v := verbArgs{own: map[string]string{}, flags: map[string]string{}}
	var sets []*flag.FlagSet
	for _, c := range strings.Split(cmd, ",") {
		if fs := lineFlagSet(c); fs != nil {
			sets = append(sets, fs)
		}
	}
	sawHelp := false // -h or -help in a flag's place (never a flag's value)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return v, errors.New(`the commands take no "--": put the command's flags after it directly`)
		}
		name, value, hasValue, ok := flagName(a)
		sawHelp = sawHelp || ok && (name == "h" || name == "help")
		switch {
		case !ok:
			v.pos = append(v.pos, a)
		case slices.Contains(ownBools, name):
			b, err := strconv.ParseBool(cmpOr(value, "true"))
			if hasValue && err != nil {
				return v, fmt.Errorf("--%s takes no value but true or false", name)
			}
			if _, dup := v.own[name]; dup {
				return v, fmt.Errorf("--%s is given twice", name)
			}
			v.own[name] = strconv.FormatBool(!hasValue || b)
		case slices.Contains(own, name):
			if _, dup := v.own[name]; dup {
				return v, fmt.Errorf("--%s is given twice", name)
			}
			if !hasValue {
				if i+1 >= len(args) {
					return v, fmt.Errorf("--%s needs a value", name)
				}
				i++
				value = args[i]
			}
			v.own[name] = value
		default:
			v.rest = append(v.rest, a)
			valued := slices.Contains(globalValued, name) || slices.Contains(pillarValued, name) ||
				strings.HasPrefix(cmd, "check") && slices.Contains(briefValueFlags, name) // test <domain>'s reader
			for _, fs := range sets {
				if f := fs.Lookup(name); f != nil && !isBoolFlag(f) {
					valued = true
				}
			}
			if valued && !hasValue {
				// Refused only in the command's own pass (one flag set), and never beside help.
				if i+1 >= len(args) && !strings.Contains(cmd, ",") && !sawHelp {
					// Left dangling, it would take whatever the lowering appends next as its
					// value (--dry-run's -estimate-only, which would then run).
					return v, fmt.Errorf("--%s needs a value", name)
				}
				if i+1 < len(args) {
					i++
					v.rest = append(v.rest, args[i])
					value = args[i]
				}
			} else if !hasValue {
				value = "true" // a bool given bare
			}
			v.flags[name] = value // the last spelling, as the flag package keeps it
		}
	}
	return v, nil
}

// on reports whether a bool flag of the verb's was given (and not =false).
func (v verbArgs) on(name string) bool { return v.own[name] == "true" }

// given reports whether the rest holds flag name, in any spelling.
func (v verbArgs) given(name string) bool {
	return slices.ContainsFunc(v.rest, func(a string) bool {
		n, _, _, ok := flagName(a)
		return ok && n == name
	})
}

// refuseOn refuses each of names given to a verb form that takes none of them.
func (v verbArgs) refuseOn(form string, names ...string) error {
	for _, n := range names {
		if _, ok := v.own[n]; ok {
			return fmt.Errorf("%s takes no --%s", form, n)
		}
	}
	return nil
}

// runDirOf is a paid command's run folder flags: --out's, -run-dir's as given, else a new folder
// of its own (paid runs always save, so what they spent is never lost to a closed terminal).
// noDefault: the command runs nothing (--dry-run, -h) or makes its own folder (--quick).
func (l lowering) runDirOf(v verbArgs, stage string, noDefault bool) ([]string, error) {
	out, hasOut := v.own["out"]
	switch {
	case hasOut && v.given("run-dir"):
		return nil, errors.New("--out and -run-dir both name the run folder: give one")
	case hasOut:
		return []string{"-run-dir", out}, nil
	case v.given("run-dir") || noDefault:
		return nil, nil
	}
	return []string{"-run-dir", "sax-" + stage + "-" + l.clock().Format("20060102-150405")}, nil
}

// clock is the lowering's time (tests fix it).
func (l lowering) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// isVerbLine reports whether args start with a word of the command tree.
func isVerbLine(args []string) bool {
	if len(args) > 0 && args[0] == "version" && invokedAs == oldName {
		return false // sax-check has no sax version: its line reads as it always did
	}
	return len(args) > 0 && (slices.Contains(verbs, args[0]) || pillarWords[args[0]] != "")
}

// translate is a command line's internal form. An old form, the default check and anything that
// isn't the tree's passes through unchanged.
func (l lowering) translate(args []string) (translation, error) {
	if len(args) == 0 {
		return translation{args: args}, nil
	}
	if n := pillarWords[args[0]]; n != "" {
		return translation{}, fmt.Errorf("%s isn't a command: it's now %s (sax help lists the commands)", args[0], n)
	}
	rest := args[1:]
	switch args[0] {
	case "test", "fix":
		translate := l.translateTest
		if args[0] == "fix" {
			translate = l.translateFix
		}
		t, err := translate(rest)
		if err == nil && consentLineKey(args) == contractPlan && slices.Contains(t.args, "-estimate-only") {
			t.contract = contractPlan // --dry-run prints its plan (contractconsent.go)
		}
		return t, err
	case "doctor":
		if consentLineKey(args) != contractDoctor {
			return translation{args: args}, nil
		}
		// sax doctor prints the output contract: its -v is the contract's verbose view.
		t := translation{args: []string{"doctor"}, contract: contractDoctor}
		for _, a := range rest {
			if n, _, hasV, ok := flagName(a); ok && slices.Contains(contractVerbose, n) && !hasV {
				t.verbose = true
				continue
			}
			t.args = append(t.args, a)
		}
		return t, nil
	case "report":
		return l.translateReport(rest)
	case "validate":
		return l.translateValidate(rest)
	case "auth":
		if len(rest) == 0 || rest[0] != "mcp" {
			if len(rest) > 0 && helpToken(rest[:1]) {
				return translation{args: []string{"help", "auth"}}, nil
			}
			return translation{}, errors.New("auth needs what to sign in to: sax auth mcp -out <ref> <url>")
		}
		return translation{args: append([]string{"mcp-auth"}, rest[1:]...)}, nil
	case "config":
		if len(rest) == 0 {
			return translation{args: args}, nil // config's own usage, as config -h prints it
		}
		switch sub := rest[0]; sub {
		case "manifest", "plan", "samples", "record":
			return translation{args: append([]string{"experience", sub}, rest[1:]...)}, nil
		case "pin":
			return translation{args: append([]string{"pin"}, rest[1:]...)}, nil
		case "crawl", "inventory":
			return translation{args: append([]string{"discover", sub}, rest[1:]...)}, nil
		case "live-notice":
			return translation{args: append([]string{opLiveNotice}, rest[1:]...)}, nil
		}
		return translation{args: args}, nil
	case "help":
		return translateHelp(rest)
	case "version":
		return translateVersion(rest)
	}
	return translation{args: args}, nil
}

// translateVersion is sax version: -version's line, or with --format json sax.version.v1 (entry).
// It takes only the global flags that say how to print (--format, --non-interactive), passed on
// for entry to read, and -h (its help); anything else is refused.
func translateVersion(rest []string) (translation, error) {
	if helpToken(rest) {
		return translation{args: []string{"help", "version"}}, nil
	}
	t := translation{args: []string{"-version"}}
	for i := 0; i < len(rest); i++ {
		n, _, hasV, ok := flagName(rest[i])
		switch {
		case ok && n == "format":
			t.args = append(t.args, rest[i])
			if !hasV && i+1 < len(rest) {
				i++
				t.args = append(t.args, rest[i])
			}
		case ok && n == "non-interactive":
			t.args = append(t.args, rest[i])
		case ok:
			return translation{}, codedError{code: "U-FLAG", msg: fmt.Sprintf("version takes no flag %s: sax version (--format json for its envelope)", shellWord(rest[i]))}
		default:
			return translation{}, codedError{code: "U-ARGS", msg: fmt.Sprintf("version takes no arguments (%s): sax version (--format json for its envelope)", shellWord(rest[i]))}
		}
	}
	return t, nil
}

// translateHelp is help, help <command> and help <topic> (the authoring text, which
// instructions also prints).
func translateHelp(rest []string) (translation, error) {
	if len(rest) == 0 {
		return translation{args: []string{"help"}}, nil
	}
	if verbUsage[rest[0]] != "" && rest[0] != "config" && !(rest[0] == "version" && invokedAs == oldName) {
		return translation{args: []string{"help", rest[0]}}, nil
	}
	if strings.HasPrefix(rest[0], "-") {
		return translation{args: append([]string{"help"}, rest...)}, nil
	}
	if rest[0] == "config" || slices.Contains(authoring.Topics, rest[0]) || rest[0] == "skill" {
		return translation{args: append([]string{"instructions"}, rest...)}, nil
	}
	cmds := "test, fix, report, validate, doctor, auth, key, config, version"
	if invokedAs == oldName {
		cmds = strings.TrimSuffix(cmds, ", version")
	}
	return translation{}, fmt.Errorf("help %s: no such command or topic; commands: %s; topics: %s, skill", rest[0], cmds, strings.Join(authoring.Topics, ", "))
}

// stageOf reads test's positional argument: a stage, else a domain or URL. A config file's name
// is refused: it goes with --config.
func stageOf(arg string) (stage, domain string, err error) {
	if slices.Contains(stages, arg) {
		return arg, "", nil
	}
	low := strings.ToLower(arg)
	if strings.Contains(arg, "://") {
		return "", arg, nil
	}
	if st, err := os.Stat(arg); err == nil && !st.IsDir() || strings.HasSuffix(low, ".yaml") || strings.HasSuffix(low, ".yml") || strings.HasSuffix(low, ".json") {
		return "", "", fmt.Errorf("%s is a config file: pass it as --config %s", arg, arg)
	}
	if strings.Contains(arg, "://") || strings.Contains(arg, ".") || strings.Contains(arg, ":") || low == "localhost" {
		return "", arg, nil
	}
	return "", "", fmt.Errorf("test %s: a stage (find, pick or use), or a domain or URL to read (example.com)", arg)
}

// testOwn are test's own flags.
var (
	testValued = []string{"out"}
	testBools  = []string{"full", "dry-run", "list", "keyless", "no-account"}
)

// translateTest is sax test [stage|domain] [flags].
func (l lowering) translateTest(rest []string) (translation, error) {
	if len(rest) > 0 && helpToken(rest[:1]) {
		return translation{args: []string{"help", "test"}}, nil
	}
	// The command the flags go to: read first with every stage's flags to find the positional
	// argument, then with its own (bare test: the config's kind decides).
	first, err := splitVerb(rest, testValued, testBools, "check,run,pick")
	if err != nil {
		return translation{}, err
	}
	cmd := "check"
	if len(first.pos) > 0 {
		cmd = map[string]string{"find": "check", "pick": "pick", "use": "run"}[first.pos[0]]
	} else {
		cfg := argValue(first.rest, "config")
		if cfg == "" && !helpToken(first.rest) {
			cfg, _ = l.find()
		}
		if k, err := l.kind(cfg); err == nil && k == kindSuite && cfg != "" {
			cmd = "run" // a config's bare test: find, then use's run
		}
	}
	if cmd == "" {
		cmd = "check" // not a stage: a domain, or an argument the parse refuses below
	}
	// sax test find and sax test <domain> print the output contract: their -v is its verbose
	// view (contractVerbose), never a flag of the command they lower to.
	// sax test use and bare sax test too, but not their --dry-run or --list (no contract view yet).
	bools := testBools
	if len(first.pos) == 1 && (first.pos[0] == "find" || first.pos[0] == "pick" || !slices.Contains(stages, first.pos[0])) ||
		(len(first.pos) == 0 || first.pos[0] == "use") && !first.on("dry-run") && !first.on("list") {
		bools = append(slices.Clone(testBools), contractVerbose...)
	}
	v, err := splitVerb(rest, testValued, bools, cmd)
	if err != nil {
		return translation{}, err
	}
	verbose := v.on("v") || v.on("verbose")
	if len(v.pos) > 1 {
		return translation{}, fmt.Errorf("test takes one stage or domain, not %s", strings.Join(v.pos, " "))
	}
	stage, domain := "", ""
	if len(v.pos) == 1 {
		if stage, domain, err = stageOf(v.pos[0]); err != nil {
			return translation{}, err
		}
	}
	help := helpToken(v.rest)
	dry := v.on("dry-run")
	if dry {
		v.rest = append(v.rest, "-estimate-only")
	}
	t, err := l.translateTestStage(v, stage, domain, dry, help, verbose)
	t.estimateOnly = err == nil && dry && !help
	return t, err
}

// translateTestStage is translateTest's stage: find, pick, use, a domain, or the default test.
func (l lowering) translateTestStage(v verbArgs, stage, domain string, dry, help, verbose bool) (translation, error) {
	switch {
	case domain != "":
		t, err := translateDomain(domain, v)
		t.verbose = verbose
		if err == nil && !help && !v.given("o") {
			t.contract, t.subject = contractTestDomain, domain
		}
		return t, err
	case stage == "find":
		if err := v.refuseOn("test find", "full", "dry-run", "list", "keyless", "no-account"); err != nil {
			return translation{}, err
		}
		dir, err := l.runDirOf(v, "find", true)
		if err != nil {
			return translation{}, err
		}
		args := append(append([]string{"discover", "probe"}, v.rest...), dir...)
		if dir == nil && !v.given("run-dir") && !help {
			args = append([]string{printWord}, args...) // printed, no folder kept
		}
		t := translation{args: args, verbose: verbose}
		if !help {
			t.contract = contractTestFind
		}
		return t, nil
	case stage == "pick":
		// --full is accepted: the pick study has no quick form, so it runs whole either way.
		if err := v.refuseOn("test pick", "list", "keyless", "no-account"); err != nil {
			return translation{}, err
		}
		dir, err := l.runDirOf(v, "pick", dry || help)
		if err != nil {
			return translation{}, err
		}
		t := translation{args: append(append([]string{"preference", "run"}, v.rest...), dir...), verbose: verbose}
		if !help && !dry {
			t.contract = contractTestPick // --dry-run prints its plan (translate)
		}
		return t, nil
	case stage == "use":
		t, err := l.translateUse(v, dry || help)
		t.verbose = verbose
		if err == nil && !dry && !help && !v.on("list") {
			t.contract = contractTestUse
		}
		return t, err
	}
	t, err := l.translateAll(v, dry || help)
	t.verbose = verbose
	if err == nil && !dry && !help {
		t.contract = contractTestAll
		// Its not tested says that pick runs on its own (sax test pick): no note.
		t.notes = slices.DeleteFunc(t.notes, func(n string) bool { return n == pickOwnNote })
	}
	return t, err
}

// translateUse is sax test use: the cases or tasks with the key; --keyless without it,
// --no-account with no account; --list lists what would run.
func (l lowering) translateUse(v verbArgs, noDir bool) (translation, error) {
	words := []string{"experience", "run"}
	switch {
	case v.on("list"):
		if err := v.refuseOn("test use --list", "dry-run", "keyless", "no-account", "out", "full"); err != nil {
			return translation{}, err
		}
		return translation{args: append([]string{"experience", "list"}, v.rest...)}, nil
	case v.on("keyless") && v.on("no-account"):
		return translation{}, errors.New("--keyless and --no-account: give one (no key, or no account)")
	case v.on("keyless"):
		words = []string{"discover", "keyless"}
	case v.on("no-account"):
		words = []string{"experience", "run", "--accountless"}
	}
	dir, err := l.runDirOf(v, "use", noDir || quickOn(v.rest))
	if err != nil {
		return translation{}, err
	}
	args := append(append(words, v.rest...), dir...)
	if v.on("full") {
		// --full: every case (run takes a selection), on the harnesses named, or sax.lock's.
		cfg := l.lineConfig(v.rest)
		if k, err := l.kind(cfg); err == nil && k == kindSuite && !slices.ContainsFunc(selectionFlags, v.given) {
			args = append(args, "-all")
		}
		if !v.given("harness") && !v.given("runners") && !helpToken(v.rest) {
			h, err := l.fullHarnesses("test use", cfg)
			if err != nil {
				return translation{}, err
			}
			args = append(args, "-harness", h)
		}
	}
	return translation{args: args}, nil
}

// lineConfig is the config a line runs on: its --config, else the one in the folder ("" when
// there's none, or several: the lowering says so).
func (l lowering) lineConfig(rest []string) string {
	if c := argValue(rest, "config"); c != "" {
		return c
	}
	c, _ := l.find()
	return c
}

// quickRefuses are the flags bare sax test's quick plan chooses itself.
var quickRefuses = []string{"n", "case", "id", "all", "tag", "label"}

// translateAll is bare sax test: every stage the config's form runs in one go. A vendor.json of
// tasks: the full check (the probe, keyless runs of the tasks and the pick study), quick unless
// --full. A config: find's free probe, printed, then use's cases (--quick unless --full; --full
// runs every case unless a selection is given); its pick study runs on its own (sax test pick).
func (l lowering) translateAll(v verbArgs, noDir bool) (translation, error) {
	if err := v.refuseOn("test", "list", "keyless", "no-account"); err != nil {
		return translation{}, err
	}
	if helpToken(v.rest) {
		return translation{args: append([]string{checkWord}, v.rest...)}, nil // the check's flags (sax help test says the rest)
	}
	p, err := takePillarFlags(v.rest, []string{"config"}, "check")
	if err != nil {
		return translation{}, err
	}
	cfg, err := l.config(p)
	if err != nil {
		return translation{}, err
	}
	kind, err := l.kind(cfg)
	if err != nil {
		return translation{}, err
	}
	full := v.on("full")
	if !full {
		for _, n := range quickRefuses {
			if v.given(n) {
				return translation{}, fmt.Errorf("a quick test chooses -%s itself: give --full to run everything as you say, or sax test use for one stage", n)
			}
		}
	}
	// The harnesses: quick runs one, --harness's when given (one only); --full those named, else
	// sax.lock's pinned ones, else it's refused (fullHarnesses).
	given := argValue(p.rest, "harness")
	var h string
	switch {
	case full && given == "" && argValue(p.rest, "runners") == "" && kind == kindSuite && !helpToken(p.rest):
		// A config's full test: the harnesses named, else sax.lock's, else refused. (A vendor.json
		// of tasks' full check, the next case, keeps its old form's choice, the default harnesses
		// whose keys are set: sax-check -config F is sax test --full --config F.)
		hs, err := l.fullHarnesses("test", cfg)
		if err != nil {
			return translation{}, err
		}
		p.rest = append(p.rest, "-harness", hs)
	case full:
	case given != "":
		if hs := splitHarnesses(given); len(hs) != 1 {
			return translation{}, fmt.Errorf("a quick test runs one harness, and --harness names %s: give one, or --full to run several", strings.Join(hs, ", "))
		}
		h = given
	default:
		if h, err = l.quickAgent(cfg, argValue(p.rest, "harness-key-env")); err != nil {
			return translation{}, err
		}
	}
	if kind == kindSuite {
		use := append([]string{"experience", "run", "-config", cfg}, p.rest...)
		t := translation{notes: []string{pickOwnNote}}
		dir, err := l.runDirOf(v, "use", noDir || !full)
		if err != nil {
			return translation{}, err
		}
		switch {
		case !full && given != "":
			use = append(use, "--quick") // --harness's one harness; --out, if given, is dir
		case !full:
			use = append(use, "--quick", "-harness", h) // --out, if given, is dir
		case !slices.ContainsFunc(selectionFlags, v.given):
			use = append(use, "-all") // every case: the run takes a selection
		}
		t.args = append(use, dir...)
		if !noDir {
			t.find = []string{"discover", "probe", "-config", cfg}
		}
		return t, nil
	}
	dir, err := l.runDirOf(v, "test", noDir) // a folder of its own, named (sax-test-<time>), unless --out says
	if err != nil {
		return translation{}, err
	}
	args := append(append([]string{"-config", cfg}, p.rest...), dir...)
	if full {
		return translation{args: args}, nil
	}
	args = append(args, "-no-pick", "-n", "1")
	if given == "" {
		args = append(args, "-harness", h)
	}
	if !v.given("max-usd") {
		args = append(args, "-max-usd", quickMaxUSD)
	}
	runs := "one keyless run of each task"
	if lineOn(v.rest, "keyed") {
		runs = "one run of each task with the key"
	}
	note := fmt.Sprintf("quick test: the probe, then %s with %s, capped at $%s; the pick study is skipped (sax test pick runs it); --full runs everything", runs, shownName(h), cmpOr(argValue(args, "max-usd"), quickMaxUSD))
	return translation{args: args, notes: []string{note}}, nil
}

// pickOwnNote is said before a config's bare sax test runs, when its output doesn't say it.
const pickOwnNote = "note: the pick study runs on its own: sax test pick"

// selectionFlags are run's selection flags: with none, a config's full test runs every case.
var selectionFlags = []string{"case", "all", "id", "tag", "group", "changed", "label", "page"}

// quickAgent is the quick test's one agent: -harness-key-env's when it names one (as --quick
// reads it), else the first of sax's default harnesses whose key is set, else the default.
// Never refused for several keys set: the note says which it chose.
func (l lowering) quickAgent(cfg, keyEnv string) (string, error) {
	if keyEnv != "" {
		return quickHarness(filepath.Dir(cfg), keyEnv, l.env())
	}
	return l.firstHarness(cfg), nil
}

// env is the lowering's environment.
func (l lowering) env() func(string) string {
	if l.getenv != nil {
		return l.getenv
	}
	return os.Getenv
}

// cmpOr is a, else b.
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// argValue is the last value of flag name in args ("" when it isn't there).
func argValue(args []string, name string) string {
	v := ""
	for i := 0; i < len(args); i++ {
		if n, val, hasV, ok := flagName(args[i]); ok && n == name {
			if hasV {
				v = val
			} else if i+1 < len(args) {
				v = args[i+1]
			}
		}
	}
	return v
}

// firstHarness is the quick test's one agent. When the config's sax.lock pins harnesses: the
// first of them whose key is set, in pinnedHarnesses' order (Claude Code, Codex, agy, then the
// rest by name), else the first of them (its run says the key is missing). Otherwise the first of
// sax's default harnesses whose key is set (Claude Code first), else the default. Never refused
// for several keys: the header says which it chose.
func (l lowering) firstHarness(cfg string) string {
	getenv := l.env()
	lock := readLock(filepath.Dir(cfg))
	order, fallback := defaultHarnesses, harness.Default
	if pinned := pinnedHarnesses(lock); len(pinned) > 0 {
		order, fallback = pinned, pinned[0]
	}
	for _, h := range order {
		if getenv(harnessKeyEnv(h, nil, nil, lock)) != "" {
			return h
		}
	}
	return fallback
}

// pinnedHarnesses are the harnesses sax.lock pins, in a fixed order: sax's default harnesses in
// theirs (Claude Code, Codex, agy), then the rest by name. None without a sax.lock.
func pinnedHarnesses(lock lockFile) []string {
	var out, rest []string
	for _, h := range defaultHarnesses {
		if _, ok := lock.Harnesses[h]; ok {
			out = append(out, h)
		}
	}
	for h := range lock.Harnesses {
		if !slices.Contains(defaultHarnesses, h) {
			rest = append(rest, h)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// keyedHarnesses are sax's default harnesses whose key is set (as the config's sax.lock names
// each key's variable), in order.
func (l lowering) keyedHarnesses(cfg string) []string {
	lock := readLock(filepath.Dir(cfg))
	var out []string
	for _, h := range defaultHarnesses {
		if l.env()(harnessKeyEnv(h, nil, nil, lock)) != "" {
			out = append(out, h)
		}
	}
	return out
}

// fullHarnesses is a full run's -harness when --harness isn't given (decision a): the harnesses
// the config's sax.lock pins, all of them; with none pinned, a codedError U-NEEDS-HARNESS naming
// the harnesses whose keys are set (a full run is the person's choice of harnesses).
func (l lowering) fullHarnesses(form, cfg string) (string, error) {
	if pinned := pinnedHarnesses(readLock(filepath.Dir(cfg))); len(pinned) > 0 {
		return strings.Join(pinned, ","), nil
	}
	set := "none has its key set"
	if hs := l.keyedHarnesses(cfg); len(hs) > 0 {
		set = "the harnesses whose keys are set: " + strings.Join(hs, ", ")
	}
	return "", codedError{code: "U-NEEDS-HARNESS",
		msg: fmt.Sprintf("%s --full runs the harnesses you name: give --harness (%s; or pin harnesses in sax.lock: sax config pin)", form, set)}
}

// codedError is a refusal of a command line whose contract code is known (clicontract's
// registry): a new form under --format json names it.
type codedError struct{ code, msg string }

func (e codedError) Error() string { return e.msg }

// translateDomain is sax test <domain|url>: find's free probe and the authoring brief, read
// with no config, printed (brief.md's text); --out <dir> writes brief.md and brief.json there.
func translateDomain(domain string, v verbArgs) (translation, error) {
	if err := v.refuseOn("test <domain>", "full", "dry-run", "list", "keyless", "no-account"); err != nil {
		return translation{}, err
	}
	args := []string{"discover", "brief", domain}
	if out, ok := v.own["out"]; ok {
		args = append(args, "-out-dir", out)
	} else if !v.given("o") {
		args = append(args, "-print")
	}
	return translation{args: append(args, v.rest...)}, nil
}

// translateFix is sax fix <case> [change flags]: paired runs of live and your change on one case.
func (l lowering) translateFix(rest []string) (translation, error) {
	if len(rest) > 0 && helpToken(rest[:1]) {
		return translation{args: []string{"help", "fix"}}, nil
	}
	v, err := splitVerb(rest, []string{"out"}, append([]string{"dry-run"}, contractVerbose...), "fix")
	if err != nil {
		return translation{}, err
	}
	help := helpToken(v.rest)
	if len(v.pos) != 1 && !help {
		return translation{}, errors.New("fix takes one case: sax fix <case> [change flags] (sax report <folder> lists the failing ones)")
	}
	if v.given("case") {
		return translation{}, errors.New("fix names its case first: sax fix <case>, with no -case")
	}
	args := []string{"experience", "fix"}
	if len(v.pos) == 1 {
		args = append(args, "-case", v.pos[0])
	}
	args = append(args, v.rest...)
	if v.on("dry-run") {
		args = append(args, "-estimate-only")
	}
	dir, err := l.runDirOf(v, "fix", v.on("dry-run") || help)
	if err != nil {
		return translation{}, err
	}
	// sax fix and its --dry-run print the output contract: -v is their verbose view, never fix's.
	t := translation{args: append(args, dir...), verbose: !help && (v.on("v") || v.on("verbose")), estimateOnly: v.on("dry-run") && !help}
	// fix's flags as the split read them (a flag's value is never taken for a flag):
	// -estimate-only=false runs, and needs its cap.
	_, capped := v.flags["max-usd"]
	if !help && !v.on("dry-run") && !v.restOn("estimate-only") {
		// Without --max-usd (or -plan, whose money caps it) the fix's estimate runs in its place
		// and it's refused, naming the range: the person names fix's cap (U-NEEDS-CAP).
		t.contract = contractFix
		if !capped && v.flags["plan"] == "" {
			t.capEstimate = append(slices.Clone(args), "-estimate-only")
		}
	}
	return t, nil
}

// folderKind is what a run folder holds, for report --regrade: "pick" (a pick study's
// pick.json alone), "check" (a check's probe.json alone), "" otherwise.
func folderKind(dir string) string {
	regular := func(name string) bool {
		st, err := os.Lstat(filepath.Join(dir, name))
		return err == nil && st.Mode().IsRegular()
	}
	pick, check := regular("pick.json"), regular("probe.json")
	switch {
	case pick && !check:
		return "pick"
	case check && !pick:
		return "check"
	}
	return ""
}

// translateReport is sax report <folder>... [flags]: what a run found; --compare <older> <newer>;
// --outcomes; --rebuild writes a check's report again; --regrade grades a saved run again.
func (l lowering) translateReport(rest []string) (translation, error) {
	if len(rest) > 0 && helpToken(rest[:1]) {
		return translation{args: []string{"help", "report"}}, nil
	}
	v, err := splitVerb(rest, reportViewOwn, reportBools, "report")
	if err != nil {
		return translation{}, err
	}
	// sax report <folder> [--case <id>] on a folder the contract reads: its view, built from the
	// folder as it is (no config needed); -v is the view's.
	if dir, ok := reportLine(rest); ok {
		if v, err = splitVerb(rest, reportViewOwn, append(slices.Clone(reportBools), contractVerbose...), "report"); err != nil {
			return translation{}, err
		}
		return translation{args: append(append([]string{"report"}, v.rest...), v.pos...), contract: contractReport,
			verbose: v.on("v") || v.on("verbose"), subject: dir, folder: dir, reportCase: v.own["case"], reportPair: v.own["pair"]}, nil
	}
	if _, ok := v.own["pair"]; ok {
		return translation{}, errors.New("--pair views one pair of a fix's folder: sax report <fix folder> --pair <n>")
	}
	// sax report --compare <older> <newer> on two folders the contract compares: built from the
	// folders as they are (no config needed); -v is the compare's.
	if older, newer, ok := compareLine(rest); ok {
		if v, err = splitVerb(rest, []string{"case"}, append(slices.Clone(reportBools), contractVerbose...), "report"); err != nil {
			return translation{}, err
		}
		return translation{args: append(append([]string{"report"}, v.rest...), "-compare", older, newer), contract: contractCompare,
			verbose: v.on("v") || v.on("verbose"), subject: older + " → " + newer, folder: newer, older: older}, nil
	}
	one := func(form string) (string, error) {
		if len(v.pos) != 1 {
			return "", fmt.Errorf("%s reads one run folder: sax report <folder> %s", form, form)
		}
		return v.pos[0], nil
	}
	modes := 0
	for _, n := range []string{"rebuild", "outcomes", "compare"} {
		if v.on(n) {
			modes++
		}
	}
	if modes > 1 || v.on("regrade") && (v.on("outcomes") || v.on("compare")) {
		return translation{}, errors.New("report: give one of --rebuild, --regrade, --outcomes, --compare (--rebuild --regrade together grades a check again)")
	}
	if _, ok := v.own["case"]; ok && !v.on("regrade") {
		return translation{}, errors.New("--case goes with --regrade: sax report <folder> --regrade --case <id>")
	}
	switch {
	case v.on("outcomes"):
		dir, err := one("--outcomes")
		if err != nil {
			return translation{}, err
		}
		return translation{args: append([]string{"experience", "outcomes", "-run-dir", dir}, v.rest...)}, nil
	case v.on("rebuild"):
		dir, err := one("--rebuild")
		if err != nil {
			return translation{}, err
		}
		args := append([]string{"report", "rebuild"}, v.rest...)
		args = append(args, "-run-dir", dir)
		if v.on("regrade") {
			args = append(args, "-rejudge")
		}
		return translation{args: args}, nil
	case v.on("regrade"):
		// Read the flags of the command --regrade lowers to with their values (--max-usd <cap>, a
		// judge's -judge-model <m>), never as a second folder: a pick study's folder lowers to
		// the pick command's reclassify, a paid classifier run that takes the cost flags, and
		// --case to judge. --dry-run prints the reclassify's estimate (-estimate-only), as on
		// the other paid commands.
		cmd := "report,pick"
		if _, ok := v.own["case"]; ok {
			cmd = "report,judge"
		}
		if v, err = splitVerb(rest, reportViewOwn, append(slices.Clone(reportBools), "dry-run"), cmd); err != nil {
			return translation{}, err
		}
		dir, err := one("--regrade")
		if err != nil {
			return translation{}, err
		}
		if c, ok := v.own["case"]; ok {
			if v.on("dry-run") {
				return translation{}, errors.New("--dry-run goes with a pick study's folder: --regrade with --case calls the judge and prints no estimate")
			}
			if _, capped := v.flags["max-usd"]; capped {
				return translation{}, errors.New("--max-usd goes with a pick study's folder: --regrade with --case calls the judge and takes no cap")
			}
			return translation{args: append([]string{"judge", "-case", c, "-run-dir", dir}, v.rest...)}, nil
		}
		if err := refuseQuickFolder(dir); err != nil {
			return translation{}, err
		}
		kind := folderKind(dir)
		if l.folderKind != nil {
			kind = l.folderKind(dir)
		}
		switch kind {
		case "pick":
			args := append([]string{"preference", "reclassify", "-run-dir", dir}, v.rest...)
			if v.on("dry-run") {
				args = append(args, "-estimate-only")
			}
			return translation{args: args, estimateOnly: v.on("dry-run") && !helpToken(v.rest)}, nil
		}
		if v.on("dry-run") {
			return translation{}, errors.New("--dry-run goes with a pick study's folder: --regrade on a check's folder calls the judge and prints no estimate")
		}
		if _, capped := v.flags["max-usd"]; capped {
			return translation{}, errors.New("--max-usd goes with a pick study's folder: --regrade on a check's folder calls the judge and takes no cap")
		}
		switch kind {
		case "check":
			return translation{args: append(append([]string{"report", "rebuild"}, v.rest...), "-run-dir", dir, "-rejudge")}, nil
		}
		return translation{}, fmt.Errorf("--regrade can't tell what %s holds: --regrade --case <id> grades one case's run again, --rebuild --regrade a check's", dir)
	case v.on("compare"):
		if len(v.pos) != 2 {
			return translation{}, errors.New("--compare reads two run folders: sax report --compare <older> <newer>")
		}
		t := translation{args: append(append([]string{"report"}, v.rest...), append([]string{"-compare"}, v.pos...)...)}
		if isQuick(v.pos[0]) && isQuick(v.pos[1]) {
			// Two quick runs compare without --quick, with a warning (the compare's builder may
			// carry it in its own result).
			t.quickReport = true
			t.notes = append(t.notes, quickCompareWarning)
		}
		return t, nil
	}
	if folderlessReport(rest) {
		return translation{}, codedError{code: "U-ARGS", msg: noReportFolder(".")}
	}
	return translation{args: append(append([]string{"report"}, v.rest...), v.pos...)}, nil
}

// folderlessReport reports whether rest is sax report with no folder: no positional, none of report's own
// flags, no help, and only the global flags and the config's (a flag of report's earlier form, -run-dir or
// -failures, keeps its own handling).
func folderlessReport(rest []string) bool {
	v, err := splitVerb(rest, reportViewOwn, append(slices.Clone(reportBools), contractVerbose...), "report")
	if err != nil || len(v.pos) > 0 || len(v.own) > 0 || slices.ContainsFunc(reportBools, v.on) || helpToken(rest) {
		return false
	}
	for _, a := range v.rest {
		if n, _, _, ok := flagName(a); ok && !slices.Contains(reportViewFlags, n) && !slices.Contains(contractVerbose, n) {
			return false
		}
	}
	return true
}

// noReportFolder is sax report's refusal with no folder: what it needs, and the run folders in dir sax named
// itself (sax-<stage>-<time>, sax-quick-<time>, sax-check-…-<time>), newest first, at most three.
func noReportFolder(dir string) string {
	msg := "sax report needs a run folder: sax report <folder>"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return msg
	}
	type found struct{ name, stamp string }
	var runs []found
	for _, e := range entries {
		m := runFolderRE.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsDir() || reportKind(filepath.Join(dir, e.Name())) == "" {
			continue
		}
		runs = append(runs, found{e.Name(), m[1]})
	}
	if len(runs) == 0 {
		return msg
	}
	slices.SortStableFunc(runs, func(a, b found) int { return strings.Compare(b.stamp, a.stamp) })
	var names []string
	for _, r := range runs[:min(3, len(runs))] {
		names = append(names, shellWord(r.name))
	}
	return msg + "; recent run folders here: " + strings.Join(names, ", ")
}

// runFolderRE is a run folder sax names itself, its time the submatch.
var runFolderRE = regexp.MustCompile(`^sax-[a-z][a-z0-9-]*-([0-9]{8}-[0-9]{6})$`)

// reportViewFlags are the flags sax report <folder>'s contract view takes beside --case and -v:
// the global ones, and the config's (it reads none: the folder is read as it is).
var reportViewFlags = append(append(slices.Clone(globalValued), globalBools...), "config", "sax-dir")

// reportViewOwn are sax report's own valued flags: --case (with --regrade too) and --pair (a
// fix's folder).
var reportViewOwn = []string{"case", "pair"}

// reportBools are report's own bool flags.
var reportBools = []string{"rebuild", "regrade", "outcomes", "compare"}

// quickCompareWarning is said when sax report --compare reads two quick runs' folders.
const quickCompareWarning = "warning: both runs are quick runs (one run of each case, one harness): too few to show pick or use moving; compare full runs for that"

// reportLine is the folder of a sax report line the contract prints (sax report <folder>, and its
// --case view): one folder, none of --rebuild, --regrade, --outcomes or --compare, holding what a
// report builder reads (reportBuilders by reportKind). ok false for any other line.
func reportLine(rest []string) (string, bool) {
	v, err := splitVerb(rest, reportViewOwn, append(slices.Clone(reportBools), contractVerbose...), "report")
	if err != nil || len(v.pos) != 1 || slices.ContainsFunc(reportBools, v.on) || helpToken(v.rest) {
		return "", false
	}
	// Only the global flags and the config's: another of report's flags (-failures, -history…) is
	// its earlier form's, which prints as it always did.
	for _, a := range v.rest {
		n, _, _, ok := flagName(a)
		if ok && !slices.Contains(reportViewFlags, n) {
			return "", false
		}
	}
	_, ok := reportBuilders[reportKind(v.pos[0])]
	return v.pos[0], ok
}

// refuseQuickFolder refuses a quick run's folder (quick.json): grading one again is refused as
// judge refuses it.
func refuseQuickFolder(dir string) error {
	if st, err := os.Lstat(filepath.Join(dir, quickFile)); err == nil && st.Mode().IsRegular() {
		return fmt.Errorf("%s is a quick run's folder: --regrade grades a full run's", dir)
	}
	return nil
}

// translateValidate is sax validate: is the config right (offline; --live against the product,
// --judges the judges); --examples runs its examples; --autofix fixes what it can; --accept
// accepts a reviewed run.
func (l lowering) translateValidate(rest []string) (translation, error) {
	if len(rest) > 0 && helpToken(rest[:1]) {
		return translation{args: []string{"help", "validate"}}, nil
	}
	contract := consentLineKey(append([]string{"validate"}, rest...)) == contractValidate
	bools := []string{"examples", "autofix", "dry-run"}
	if contract {
		bools = append(bools, contractVerbose...) // the output contract's verbose view
	}
	v, err := splitVerb(rest, []string{"accept"}, bools, "validate")
	if err != nil {
		return translation{}, err
	}
	if len(v.pos) > 0 {
		return translation{}, fmt.Errorf("validate takes no %s: the config is --config", v.pos[0])
	}
	_, accept := v.own["accept"]
	n := 0
	for _, on := range []bool{v.on("examples"), v.on("autofix"), accept, lineOn(v.rest, "live"), lineOn(v.rest, "judges")} {
		if on {
			n++
		}
	}
	if n > 1 {
		return translation{}, errors.New("validate: give one of --live, --judges, --examples, --autofix, --accept")
	}
	if v.on("dry-run") && !v.on("autofix") {
		return translation{}, errors.New("--dry-run goes with --autofix here (validate --live: its estimate is -estimate-only)")
	}
	switch {
	case v.on("examples"):
		return translation{args: append([]string{"test"}, v.rest...)}, nil
	case v.on("autofix"):
		args := append([]string{"config", "check", "--fix"}, v.rest...)
		if v.on("dry-run") {
			args = append(args, "--dry-run")
		}
		return translation{args: args}, nil
	case accept:
		return translation{args: append([]string{"accept", "-run-dir", v.own["accept"]}, v.rest...)}, nil
	}
	t := translation{args: append([]string{"experience", "validate"}, v.rest...)}
	if contract {
		t.contract, t.verbose = contractValidate, v.on("v") || v.on("verbose")
	}
	return t, nil
}

// fromPillar is an old form's new form (modernize gives it in the internal form): the words a
// person types. An internal form that has no other new form is shown as it is.
func fromPillar(p []string) []string {
	if len(p) == 0 {
		return p
	}
	two := func(word string, rest []string) []string { return append([]string{word}, rest...) }
	sub, rest := "", []string{}
	if len(p) > 1 {
		sub, rest = p[1], p[2:]
	}
	switch p[0] + " " + sub {
	case "discover probe":
		return append([]string{"test", "find"}, rest...)
	case "discover keyless":
		return append([]string{"test", "use", "--keyless"}, rest...)
	case "discover crawl", "discover inventory":
		return append([]string{"config", sub}, rest...)
	case "preference run":
		return append([]string{"test", "pick"}, rest...)
	case "experience run":
		if i := slices.Index(rest, "--accountless"); i >= 0 {
			return append([]string{"test", "use", "--no-account"}, slices.Delete(slices.Clone(rest), i, i+1)...)
		}
		return append([]string{"test", "use"}, rest...)
	case "experience fix":
		if i := slices.Index(rest, "-case"); i >= 0 && i+1 < len(rest) {
			r := slices.Clone(rest)
			c := r[i+1]
			return append([]string{"fix", c}, slices.Delete(r, i, i+2)...)
		}
		return append([]string{"fix"}, rest...)
	case "experience validate":
		return two("validate", rest)
	case "experience list":
		return append([]string{"test", "use", "--list"}, rest...)
	case "experience outcomes":
		if dir, r, ok := takeRunDir(rest); ok {
			return append([]string{"report", dir, "--outcomes"}, r...)
		}
	case "experience manifest", "experience plan", "experience samples", "experience record":
		return append([]string{"config", sub}, rest...)
	case "report rebuild":
		if dir, r, ok := takeRunDir(rest); ok {
			out := []string{"report", dir, "--rebuild"}
			if i := slices.Index(r, "-rejudge"); i >= 0 {
				r = slices.Delete(r, i, i+1)
				out = append(out, "--regrade")
			}
			return append(out, r...)
		}
	}
	switch p[0] {
	case "test":
		return append([]string{"validate", "--examples"}, p[1:]...)
	case "pin":
		return two("config", p)
	case "mcp-auth":
		return append([]string{"auth", "mcp"}, p[1:]...)
	case "accept":
		if dir, r, ok := takeRunDir(p[1:]); ok {
			return append([]string{"validate", "--accept", dir}, r...)
		}
	case "judge":
		r := slices.Clone(p[1:])
		if i := slices.Index(r, "-case"); i >= 0 && i+1 < len(r) {
			c := r[i+1]
			r = slices.Delete(r, i, i+2)
			if dir, r2, ok := takeRunDir(r); ok {
				return append([]string{"report", dir, "--regrade", "--case", c}, r2...)
			}
		}
	case opLiveNotice:
		return two("config", p)
	case "config":
		return p
	}
	if strings.HasPrefix(p[0], "-") {
		return append([]string{"test", "--full"}, p...) // the default check
	}
	return p
}

// takeRunDir takes -run-dir D (written as two words) out of args: D and the rest.
func takeRunDir(args []string) (string, []string, bool) {
	i := slices.Index(args, "-run-dir")
	if i < 0 || i+1 >= len(args) {
		return "", args, false
	}
	return args[i+1], slices.Delete(slices.Clone(args), i, i+2), true
}

// runFindPrinted is sax test find without --out: the probe's check into a folder of its own,
// its report printed as the check prints it, and the folder removed (a free test saves nothing
// unless --out says where).
func runFindPrinted(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	tmp, err := os.MkdirTemp("", "sax-find-")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "find")
	var out bytes.Buffer
	code := runDefaultCheck(ctx, append(slices.Clone(args), "-run-dir", dir), &out, stderr)
	// The report names no folder: none is kept (the text's "run dir: …", the JSON's run_dir).
	text := regexp.MustCompile(`[ \t]*[·|][ \t]*run dir:\s*`+regexp.QuoteMeta(dir)).ReplaceAllString(out.String(), "")
	text = strings.ReplaceAll(text, strconv.Quote(dir), `""`)
	io.WriteString(stdout, text)
	return code
}

// quickOn reports whether args hold --quick reading as true (--quick, --quick=true).
func quickOn(args []string) bool {
	on := false
	for _, a := range args {
		if n, v, hasV, ok := flagName(a); ok && n == "quick" {
			b, err := strconv.ParseBool(cmpOr(v, "true"))
			on = (!hasV || err == nil) && (!hasV || b)
		}
	}
	return on
}
