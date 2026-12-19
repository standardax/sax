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
var verbs = []string{"test", "fix", "report", "validate", "auth", "help", "config", "doctor", "instructions", "key"}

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
	globalValued = []string{"format", "fail-on", "min-graded"}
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
}

// verbArgs are a verb's arguments split: its own flags (name to value, "true" for a bool), the
// positional arguments, and the rest, the command's flags with their values, in order.
type verbArgs struct {
	own  map[string]string
	pos  []string
	rest []string
}

// splitVerb splits args. own and ownBools are the verb's own flags; cmd is the command its rest
// goes to (lineFlagSet; several, comma-separated, when it isn't known yet: a flag valued in any of
// them takes its value), so a value of one of its flags is never taken for a positional argument.
func splitVerb(args, own, ownBools []string, cmd string) (verbArgs, error) {
	v := verbArgs{own: map[string]string{}}
	var sets []*flag.FlagSet
	for _, c := range strings.Split(cmd, ",") {
		if fs := lineFlagSet(c); fs != nil {
			sets = append(sets, fs)
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return v, errors.New(`the commands take no "--": put the command's flags after it directly`)
		}
		name, value, hasValue, ok := flagName(a)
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
			if valued && !hasValue && i+1 < len(args) {
				i++
				v.rest = append(v.rest, args[i])
			}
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
	}
	return translation{args: args}, nil
}

// translateHelp is help, help <command> and help <topic> (the authoring text, which
// instructions also prints).
func translateHelp(rest []string) (translation, error) {
	if len(rest) == 0 {
		return translation{args: []string{"help"}}, nil
	}
	if verbUsage[rest[0]] != "" && rest[0] != "config" {
		return translation{args: []string{"help", rest[0]}}, nil
	}
	if strings.HasPrefix(rest[0], "-") {
		return translation{args: append([]string{"help"}, rest...)}, nil
	}
	if rest[0] == "config" || slices.Contains(authoring.Topics, rest[0]) || rest[0] == "skill" {
		return translation{args: append([]string{"instructions"}, rest...)}, nil
	}
	return translation{}, fmt.Errorf("help %s: no such command or topic; commands: test, fix, report, validate, doctor, auth, key, config; topics: %s, skill", rest[0], strings.Join(authoring.Topics, ", "))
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
	bools := testBools
	if len(first.pos) == 1 && (first.pos[0] == "find" || first.pos[0] == "pick" || !slices.Contains(stages, first.pos[0])) {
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
			t.contract = contractTestPick // --dry-run keeps its estimate's output
		}
		return t, nil
	case stage == "use":
		return l.translateUse(v, dry || help)
	}
	return l.translateAll(v, dry || help)
}

// translateUse is sax test use: the cases or tasks with the key; --keyless without it,
// --no-account with no account; --list lists what would run.
func (l lowering) translateUse(v verbArgs, noDir bool) (translation, error) {
	if err := v.refuseOn("test use", "full"); err != nil {
		return translation{}, err
	}
	words := []string{"experience", "run"}
	switch {
	case v.on("list"):
		if err := v.refuseOn("test use --list", "dry-run", "keyless", "no-account", "out"); err != nil {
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
	return translation{args: append(append(words, v.rest...), dir...)}, nil
}

// quickRefuses are the flags bare sax test's quick plan chooses itself.
var quickRefuses = []string{"n", "case", "id", "all", "harness", "tag", "label"}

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
	h, err := l.quickAgent(cfg, argValue(p.rest, "harness-key-env"))
	if err != nil && !full {
		return translation{}, err
	}
	if kind == kindSuite {
		use := append([]string{"experience", "run", "-config", cfg}, p.rest...)
		t := translation{notes: []string{"note: the pick study runs on its own: sax test pick"}}
		dir, err := l.runDirOf(v, "use", noDir || !full)
		if err != nil {
			return translation{}, err
		}
		switch {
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
	dir, err := l.runDirOf(v, "test", true) // the check makes its own folder
	if err != nil {
		return translation{}, err
	}
	args := append(append([]string{"-config", cfg}, p.rest...), dir...)
	if full {
		return translation{args: args}, nil
	}
	args = append(args, "-no-pick", "-n", "1", "-harness", h)
	if !v.given("max-usd") {
		args = append(args, "-max-usd", quickMaxUSD)
	}
	runs := "one keyless run of each task"
	if v.given("keyed") {
		runs = "one run of each task with the key"
	}
	note := fmt.Sprintf("quick test: the probe, then %s with %s, capped at $%s; the pick study is skipped (sax test pick runs it); --full runs everything", runs, shownName(h), cmpOr(argValue(args, "max-usd"), quickMaxUSD))
	return translation{args: args, notes: []string{note}}, nil
}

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

// firstHarness is the quick test's one agent: the first of sax's default harnesses whose key is
// set, else the default. Never refused for several keys: it says which it chose.
func (l lowering) firstHarness(cfg string) string {
	getenv := l.env()
	lock := readLock(filepath.Dir(cfg))
	for _, h := range defaultHarnesses {
		if getenv(harnessKeyEnv(h, nil, nil, lock)) != "" {
			return h
		}
	}
	return harness.Default
}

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
	v, err := splitVerb(rest, []string{"out"}, []string{"dry-run"}, "fix")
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
	return translation{args: append(args, dir...)}, nil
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
	v, err := splitVerb(rest, []string{"case"}, []string{"rebuild", "regrade", "outcomes", "compare"}, "report")
	if err != nil {
		return translation{}, err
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
		dir, err := one("--regrade")
		if err != nil {
			return translation{}, err
		}
		if c, ok := v.own["case"]; ok {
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
			return translation{args: append([]string{"preference", "reclassify", "-run-dir", dir}, v.rest...)}, nil
		case "check":
			return translation{args: append(append([]string{"report", "rebuild"}, v.rest...), "-run-dir", dir, "-rejudge")}, nil
		}
		return translation{}, fmt.Errorf("--regrade can't tell what %s holds: --regrade --case <id> grades one case's run again, --rebuild --regrade a check's", dir)
	case v.on("compare"):
		if len(v.pos) != 2 {
			return translation{}, errors.New("--compare reads two run folders: sax report --compare <older> <newer>")
		}
		return translation{args: append(append([]string{"report"}, v.rest...), append([]string{"-compare"}, v.pos...)...)}, nil
	}
	return translation{args: append(append([]string{"report"}, v.rest...), v.pos...)}, nil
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
	for _, on := range []bool{v.on("examples"), v.on("autofix"), accept, v.given("live"), v.given("judges")} {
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
