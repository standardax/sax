package saxcmd

// The output contract's dispatch (docs/check/output.md): a new form whose command has a builder
// in contractCommands runs its lowered operation as before, with that operation's own stdout
// captured and discarded, then builds one clicontract.Output from what the operation wrote and
// prints it with emitContract. A command without a builder prints as it always did.
//
// A later command joins by setting translation.contract in its translate function and adding its
// contractCommand here: where its operation writes (folder) and how its output is built (build).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/refusal"
)

// The commands that print the output contract, by their translation.contract.
const (
	contractTestFind   = "test find"
	contractTestDomain = "test <domain>"
	// contractPlan is --dry-run's plan (sax test, test use, test pick, fix).
	contractPlan = "--dry-run"
	// contractDoctor is sax doctor (never sax-check doctor, which keeps its earlier output).
	contractDoctor = "doctor"
	// contractValidate is sax validate, offline, --judges or --live.
	contractValidate = "validate"
	contractTestUse  = "test use"
	contractTestAll  = "test"
	contractReport   = "report <folder>"
	contractCompare  = "report --compare"
	// contractVersion is sax version: no builder (entry prints it), named only so its refusals
	// under --format json are the contract's.
	contractVersion = "version"
)

// contractVerbose are the -v flag's names: a new form's verbose view, taken out of its line before
// it lowers (an old form's own -v is never read as it).
var contractVerbose = []string{"v", "verbose"}

// contractCommand is one command's builder. folder points the lowered operation at the folder
// build reads, given a temporary folder that is removed once the output is built: it returns the
// operation to run, the folder, and whether the folder is kept (the command saves it; the output
// may name it and the files in it). build makes the output from what the operation wrote; it
// returns errNoData when the operation wrote nothing to build from.
//
// direct: no operation runs; build reads the line's folder as it is (sax report <folder>).
// gated: the command's output carries --quick and --fail-on (its result's thresholds), so a line
// with them prints the contract too.
type contractCommand struct {
	folder func(o op, temp string) (op, string, bool)
	build  func(r contractInput) (clicontract.Output, error)
	// progress: the operation says its progress on stdout (pick's estimate and a line per run)
	// before its report, so in text mode its stdout up to the first blank line (where the report
	// starts) is shown on stderr as it runs; all of it is captured.
	progress bool
	direct   bool
	gated    bool
}

// contractCommands are the commands that print the contract, by translation.contract.
var contractCommands = map[string]contractCommand{
	contractTestFind:   {folder: findFolder, build: buildFind},
	contractTestDomain: {folder: domainFolder, build: buildDomain},
	contractTestPick:   {folder: testPickFolder, build: buildTestPick, progress: true},
	contractPlan:       {folder: noFolder, build: buildPlan},
	contractDoctor:     {folder: doctorFolder, build: buildDoctor},
	contractValidate:   {folder: validateFolder, build: buildValidate},
	contractTestUse:    {folder: useFolder, build: buildUse, gated: true, progress: true},
	contractTestAll:    {folder: useFolder, build: buildTestAll, gated: true, progress: true},
	contractReport:     {build: buildReport, direct: true},
	contractCompare:    {build: buildCompare, direct: true},
	contractFix:        {folder: fixRunFolder, build: buildFix, progress: true},
}

// contractCommandNames lists the commands with a builder, for the -v refusal.
func contractCommandNames() string {
	var names []string
	for n := range contractCommands {
		if n == contractPlan {
			names = append(names, "--dry-run")
			continue
		}
		names = append(names, "sax "+n)
	}
	slices.Sort(names)
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// contractLine is what the typed line says beyond its operation: the line as typed (globals out),
// -v, and the subject its header names when the operation doesn't record one.
//
// For sax report <folder>: folder, and reportCase, --case's (the view of one case). For sax report
// --compare: older, and folder, the newer. For a config's
// bare sax test: find, the probe's lowered operation, run first. fail is --fail-on's, when given.
type contractLine struct {
	shown      []string
	verbose    bool
	subject    string
	folder     string
	reportCase string
	older      string
	find       *op
	fail       *failOnRun
	// reportPair is sax report <fix folder>'s --pair (the view of one pair).
	reportPair string
	// capEstimate is sax fix's estimate with no --max-usd given (U-NEEDS-CAP, fixNeedsCap): it
	// runs in place of the fix, which is then refused naming the range.
	capEstimate *op
}

// failOnRun is a line's --fail-on: its thresholds, and the operation and folder it judges.
type failOnRun struct {
	f   failOn
	o   op
	dir string
}

// contractInput is what a builder reads: the line, the operation as it ran, its folder, and how it
// ended.
type contractInput struct {
	line contractLine
	op   op
	// dir is the folder the operation wrote; saved whether it is kept.
	dir   string
	saved bool
	// exit is the operation's exit code (with --fail-on's judgment, judged.exit, and find's, the
	// worse); stderr its stderr (in text mode also shown as it ran), stdout its discarded stdout.
	exit   int
	stderr string
	// opExit is the operation's own exit code; findExit find's (a config's bare sax test), 0
	// when find didn't run.
	opExit   int
	findExit int
	// probe is the probe.json find wrote before the operation ran (a config's bare sax test), and
	// probeSaved whether it was copied into dir (find/probe.json); nil when find didn't run or
	// wrote none.
	probe      *probe.Report
	probeSaved bool
	// judged is --fail-on's judgment, nil without it.
	judged *judgment
	// heldBefore: dir held files or folders before the operation ran (a run folder given again).
	heldBefore bool
	// refusal is the refusal a site in the operation recorded (internal/refusal), or nil;
	// records what its sites planned or checked (internal/outrec), in the order written.
	refusal *refusal.Record
	records []outrec.Record
	// stdout is what the operation printed, discarded once the output is built.
	stdout string
	// before are the files dir held before the operation ran, by name: one still as it was then is
	// stale (freshFile). elapsed is the operation's seconds (contractClock).
	before    map[string]os.FileInfo
	beforeErr error
	elapsed   float64
}

// errNoData is a builder's answer when the operation wrote nothing to build from.
var errNoData = errors.New("the command wrote nothing to build its result from")

// contractClock is the clock the header's elapsed time reads (tests fix it).
var contractClock = time.Now

// runContract runs a new form that prints the contract: the lowered operation o (oerr its
// lowering's error) with its stdout captured and discarded and its stderr shown as it runs in
// text mode (captured whole under --format json, where stderr stays empty unless the command
// failed before it had data), then cc's output, printed once. A builder that fails prints the
// operation's own stdout as it always did, with a warning, so no result is lost.
func runContract(ctx context.Context, cc contractCommand, line contractLine, o op, oerr error, notes []string, format string, stdout, stderr io.Writer) int {
	asJSON := format == "json"
	preflight := func(e *clicontract.Error) int {
		return emitContract(contractPreflight(line.shown, e, clicontract.Header{}, nil, nil), format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
	}
	if !asJSON {
		for _, n := range notes {
			fmt.Fprintln(stderr, n)
		}
	}
	if cc.direct {
		return runDirect(cc, line, notes, format, stdout, stderr)
	}
	if oerr != nil {
		if asJSON {
			return preflight(contractUsage(oerr))
		}
		fmt.Fprintln(stderr, oerr)
		return 2
	}
	temp, err := os.MkdirTemp("", "sax-contract-")
	if err != nil {
		if asJSON {
			return preflight(clicontract.RunError(err.Error()))
		}
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer os.RemoveAll(temp)
	ro, dir, saved := cc.folder(o, temp)
	var out, errCap capWriter
	var errw io.Writer = &errCap
	var outw io.Writer = &out
	if !asJSON {
		shown := io.Writer(stderr)
		if cc.progress {
			// stdout's and stderr's copies both write to stderr: one at a time.
			shown = &lockedWriter{w: stderr}
			outw = io.MultiWriter(&untilBlank{w: shown}, &out)
		}
		errw = io.MultiWriter(shown, &errCap)
	}
	before, listErr := folderFiles(dir)
	_, existed := os.Stat(dir)
	ents, _ := os.ReadDir(dir)
	clock := contractClock()
	if !asJSON && cli.Terminals(os.Stdin, stderrFile(stderr)) {
		// Its stderr is captured, and shown as it runs on the terminal a person watches: a spend
		// question asked on it is still theirs to answer.
		defer setEnv(cli.StderrTerminalEnv, "1")()
	}
	// A config's bare sax test: find's free probe first, into a folder of its own (the run's
	// folder must be new or empty for --quick and --fail-on), copied into the run's once it ran.
	findCode, findDir := 0, ""
	if line.find != nil {
		var fo op
		fo, findDir, _ = findFolder(*line.find, temp)
		var fout capWriter
		var rerr error
		findCode, _, rerr = withRefusalFile(func() int { return runCaptured(ctx, fo, &fout, errw) })
		if rerr != nil {
			fmt.Fprintf(errw, "warning: reading the probe's refusal: %v\n", rerr)
		}
		if findCode == 2 {
			// find refused the config: use would too (as the earlier form stopped).
			if asJSON {
				return preflight(contractErrorOf(2, errCap.String()))
			}
			io.WriteString(stdout, unnamedFolder(fout.String(), findDir))
			return 2
		}
	}
	var recs []outrec.Record
	code, rec, rerr := withRefusalFile(func() int {
		c, rs, err := withOutputRecords(func() int { return runCaptured(ctx, ro, outw, errw) })
		if err != nil {
			fmt.Fprintf(errw, "warning: reading the command's records: %v\n", err)
		}
		recs = rs
		return c
	})
	if rerr != nil {
		fmt.Fprintf(errw, "warning: reading the command's refusal: %v\n", rerr)
	}
	r := contractInput{line: line, op: ro, dir: dir, saved: saved, exit: worstExit(findCode, code), opExit: code, findExit: findCode, refusal: rec, records: recs,
		before: before, beforeErr: listErr, heldBefore: existed == nil && len(ents) > 0}
	if line.fail != nil {
		j := line.fail.f.judge(line.fail.o, line.fail.dir, code)
		r.judged = &j
		r.exit = worstExit(findCode, j.exit)
	}
	if findDir != "" {
		r.probe, r.probeSaved = keepProbe(findDir, dir, saved, errw)
	}
	r.stderr, r.elapsed = errCap.String(), contractClock().Sub(clock).Seconds()
	if !saved && dir != "" {
		// The folder is removed: an earlier output printed in its place never names it (as
		// runFindPrinted's never did).
		text := unnamedFolder(out.String(), dir)
		out = capWriter{cut: out.cut}
		out.Write([]byte(text))
	}
	r.stdout = out.String()
	res, berr := cc.build(r)
	res, berr = stoppedOutput(r, rec, code, res, berr)
	if berr == nil {
		berr = clicontract.Validate(res) // sax's own bug: the earlier output, not none
	}
	switch {
	case berr == nil:
		if asJSON {
			res.Warnings = append(contractWarnings(notes, errCap.String()), res.Warnings...)
		}
		return emitContract(res, format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
	case errors.Is(berr, errNoData) && r.exit != 0:
		// Refused or failed before it had data: in text, as it always printed; in JSON, one
		// sax.error.v1 on stderr.
		if asJSON {
			return preflight(refusalErrorOf(rec, r.exit, errCap.String()))
		}
		io.WriteString(stdout, out.String())
		return r.exit
	}
	warn := fmt.Sprintf("warning: sax couldn't build this command's result (%v): its output is printed as before", berr)
	if asJSON {
		warns := slices.Clone(notes)
		if r.judged != nil {
			warns = append(warns, r.judged.lines...)
		}
		return writeResult(r.exit, &out, &errCap, false, append(warns, warn), line.shown, stdout, stderr)
	}
	io.WriteString(stdout, out.String())
	if r.judged != nil {
		for _, l := range r.judged.lines {
			fmt.Fprintln(stderr, l)
		}
	}
	fmt.Fprintln(stderr, warn)
	return r.exit
}

// stoppedOutput is the output of an operation a refusal stopped (rec, code its own exit), from
// what its builder made (res, berr): a refusal a person could answer is exit 2 with data.approval;
// the spend question a person answered no to is not run, R-CAP (exit 3), with no approval. Each is
// on the command's own output when it had data, else (a config's bare sax test) on find's, else
// on a document of its own. A hard cap that stopped a bare sax test's use before it had data is
// R-CAP on find's output too. Whenever find failed and use's refusal is the error, a warning says
// find failed. Any other end is res and berr as they were.
func stoppedOutput(r contractInput, rec *refusal.Record, code int, res clicontract.Output, berr error) (clicontract.Output, error) {
	a, no := answerable(rec, code), declinedSpend(rec, code)
	hasData := berr == nil && res.Data != nil
	hardCap := rec != nil && rec.Kind == refusal.KindCap && code == 3 && !hasData && r.line.find != nil
	if a == nil && no == nil && !hardCap {
		return res, berr
	}
	var base *clicontract.Output
	switch {
	case hasData:
		base = &res
	case a != nil:
		base = stoppedTestBase(r, rec, "waiting for a person's answer: none of it ran")
	case no != nil:
		base = stoppedTestBase(r, rec, "you answered no: none of it ran")
	default:
		base = stoppedTestBase(r, rec, "the cap stopped it: none of it ran")
	}
	var o clicontract.Output
	switch {
	case a != nil:
		o = approvalOutput(r.line, a, base)
	case no != nil:
		o = declinedOutput(r.line, no, base)
	case base == nil:
		return res, berr
	default:
		o = *base
		o.Error = clicontract.NewError("R-CAP", noticeLine(rec.Notice), "")
		o.Exit = o.Error.Exit
	}
	if r.line.find != nil && r.findExit != 0 {
		w := fmt.Sprintf("find failed (exit %d): its stage and checks say what it found", r.findExit)
		if r.probe == nil {
			w = fmt.Sprintf("find failed (exit %d) before it wrote probe.json: its stderr says why", r.findExit)
		}
		o.Warnings = append(o.Warnings, w)
	}
	return o, nil
}

// runDirect is a command that runs nothing (sax report <folder>): its output built from the
// line's folder as it is, printed once.
func runDirect(cc contractCommand, line contractLine, notes []string, format string, stdout, stderr io.Writer) int {
	clock := contractClock()
	r := contractInput{line: line, dir: line.folder, saved: true}
	r.elapsed = contractClock().Sub(clock).Seconds()
	res, err := cc.build(r)
	if err == nil {
		err = clicontract.Validate(res)
	}
	var refused contractRefused
	if errors.As(err, &refused) {
		return emitContract(contractPreflight(line.shown, refused.e, refused.h, refused.notTested, refused.next), format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
	}
	if err != nil {
		return emitContract(contractPreflight(line.shown, contractUsage(err), clicontract.Header{}, nil, nil), format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
	}
	if format == "json" {
		res.Warnings = append(contractWarnings(notes, ""), res.Warnings...)
	}
	return emitContract(res, format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
}

// keepProbe copies the probe.json find wrote in findDir into the run's folder dir, as
// find/probe.json, once the run has run (decision B7: the run's folder must be new or empty until
// then), and reads it: whether it's in dir (saved), else the report read from findDir. Nil when
// find wrote none.
func keepProbe(findDir, dir string, saved bool, errw io.Writer) (*probe.Report, bool) {
	raw, err := os.ReadFile(filepath.Join(findDir, "probe.json"))
	if err != nil {
		return nil, false
	}
	var rep probe.Report
	if err := json.Unmarshal(raw, &rep); err != nil {
		fmt.Fprintf(errw, "warning: the probe's probe.json: %v\n", err)
		return nil, false
	}
	if !saved || dir == "" {
		return &rep, false
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return &rep, false // the run made no folder: nothing saved
	}
	to := filepath.Join(dir, "find")
	if err := os.MkdirAll(to, 0o700); err == nil {
		err = os.WriteFile(filepath.Join(to, "probe.json"), raw, 0o600)
		if err == nil {
			return &rep, true
		}
		fmt.Fprintf(errw, "warning: saving find's probe.json in %s: %v\n", dir, err)
	}
	return &rep, false
}

// stderrFile is w as the file it writes, or nil when it isn't one.
func stderrFile(w io.Writer) *os.File {
	f, _ := w.(*os.File)
	return f
}

// setEnv sets the variable k to v, and returns what puts it back as it was.
func setEnv(k, v string) func() {
	old, had := os.LookupEnv(k)
	os.Setenv(k, v)
	return func() {
		if had {
			os.Setenv(k, old)
		} else {
			os.Unsetenv(k)
		}
	}
}

// contractUsage is a command line's refusal as the contract types it: a codedError's code, else
// usageError's.
func contractUsage(err error) *clicontract.Error {
	var ce codedError
	if errors.As(err, &ce) {
		return clicontract.NewError(ce.code, ce.msg, "")
	}
	return usageError(err.Error())
}

// unnamedFolder is a check's printed report with no mention of its run folder dir, which isn't
// kept: the text's "run dir: …", the JSON's run_dir.
func unnamedFolder(text, dir string) string {
	text = regexp.MustCompile(`[ \t]*[·|][ \t]*run dir:\s*`+regexp.QuoteMeta(dir)).ReplaceAllString(text, "")
	text = strings.ReplaceAll(text, strconv.Quote(dir), `""`)
	return strings.ReplaceAll(text, dir, "<temporary folder, removed>")
}

// usageError is a command line refused before anything ran: U-NO-CONFIG when no config was found
// (or several), U-COMMAND for a command sax hasn't, U-CONFLICT for flags given together that
// can't be, U-FLAG for a flag that isn't one or a value it doesn't take, else U-ARGS.
func usageError(msg string) *clicontract.Error {
	low := strings.ToLower(msg)
	code := "U-ARGS"
	switch {
	case strings.Contains(low, "no config here") || strings.Contains(low, "several configs") || strings.Contains(low, "no such file"):
		code = "U-NO-CONFIG"
	case strings.Contains(low, "isn't a command") || strings.Contains(low, "no such command") || strings.Contains(low, "unknown command"):
		code = "U-COMMAND"
	case strings.Contains(low, "give one") || strings.Contains(low, "can't be combined") || strings.Contains(low, "together") ||
		strings.Contains(low, " both "):
		code = "U-CONFLICT"
	case strings.Contains(low, "flag provided but not defined") || strings.Contains(low, "invalid value") || strings.Contains(low, "invalid boolean") ||
		strings.Contains(low, "takes no --") || strings.Contains(low, "takes no -") || strings.Contains(low, "takes no value") ||
		strings.Contains(low, "needs a value") ||
		strings.Contains(low, "is given twice") || strings.Contains(low, "--format"):
		code = "U-FLAG"
	}
	return clicontract.NewError(code, msg, "")
}

// contractLineKey is the contract command a typed new-form line names (translation.contract), read
// without translating it: so a line refused in its translation refuses as the contract does. ""
// for any other line, and for a command's help.
func contractLineKey(typed []string) string {
	if k := consentLineKey(typed); k != "" {
		return k
	}
	if len(typed) == 0 || helpToken(typed[1:]) {
		return ""
	}
	switch typed[0] {
	case "report":
		if _, _, ok := compareLine(typed[1:]); ok {
			return contractCompare
		}
		if _, ok := reportLine(typed[1:]); ok {
			return contractReport
		}
		return ""
	case "fix":
		return contractFix // --dry-run is the plan's (consentLineKey, above)
	case "version":
		return contractVersion // its refusals are sax.error.v1 under --format json (refusesAsContract)
	case "test":
	default:
		return ""
	}
	v, _ := splitVerb(typed[1:], testValued, append(slices.Clone(testBools), contractVerbose...), "check,run,pick")
	if len(v.pos) == 0 {
		if v.on("dry-run") {
			return ""
		}
		return contractTestAll
	}
	stage, domain, err := stageOf(v.pos[0])
	switch {
	case err != nil:
	case stage == "find":
		return contractTestFind
	case stage == "pick" && !v.on("dry-run"):
		return contractTestPick
	case stage == "use" && !v.on("dry-run") && !v.on("list"):
		return contractTestUse
	case domain != "" && argValue(v.rest, "o") == "":
		return contractTestDomain
	}
	return ""
}

// lineHas reports whether args hold any of the flags names.
func lineHas(args []string, names ...string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		n, _, _, ok := flagName(a)
		return ok && slices.Contains(names, n)
	})
}

// shellWord is s as a shell reads it back: as it is when it has nothing a shell would read, else
// in single quotes.
func shellWord(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:@%+=,", r))
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// contractWarnings are the envelope's warnings: the notes said before the command ran, then the
// warnings and notes its stderr said, each without its "warning:" prefix.
func contractWarnings(notes []string, stderrText string) []string {
	var out []string
	for _, w := range append(slices.Clone(notes), envelopeOf(0, stderrText, false).Warnings...) {
		for _, p := range []string{"sax-check: warning:", "sax: warning:", "warning:"} {
			if strings.HasPrefix(w, p) {
				w = strings.TrimSpace(strings.TrimPrefix(w, p))
				break
			}
		}
		if w != "" {
			out = append(out, w)
		}
	}
	return out
}

// contractErrorOf types a command's failure from its exit code and what its stderr said, as
// --format json's envelope does (envelopeOf): a config finding's V- code; a usage error (U-ARGS, or
// U-NO-CONFIG when no config was found); otherwise the run's own failure with its exit code.
func contractErrorOf(code int, stderrText string) *clicontract.Error {
	env := envelopeOf(code, stderrText, false)
	msg := env.Error.Message
	if msg == "" {
		msg = fmt.Sprintf("the command failed (exit %d)", code)
	}
	if c, ok := clicontract.LookupCode(env.Error.Code); ok && c.Exit == code {
		return clicontract.NewError(env.Error.Code, msg, env.Error.Path, env.Error.Hints...)
	}
	if code == 2 && (env.Error.Type == "config" || env.Error.Type == "usage") {
		e := usageError(msg)
		if strings.Contains(strings.ToLower(stderrText), "no config here") {
			e = clicontract.NewError("U-NO-CONFIG", msg, "")
		}
		e.Where, e.Hints = env.Error.Path, append([]string{}, env.Error.Hints...)
		return e
	}
	if c := envCodeOf(msg); c != "" && code == 1 {
		return clicontract.NewError(c, msg, env.Error.Path, env.Error.Hints...)
	}
	return runFailure(code, msg, env.Error.Hints)
}

// runFailure is a run's own failure with its exit code: no code names it.
func runFailure(code int, msg string, hints []string) *clicontract.Error {
	e := clicontract.RunError(msg, hints...)
	e.Exit = code
	return e
}

// folderFiles are the regular files directly in dir, by name: none when dir is "" or isn't there
// yet, and an error when it can't be listed (then no file in it can be told fresh).
func folderFiles(dir string) (map[string]os.FileInfo, error) {
	out := map[string]os.FileInfo{}
	if dir == "" {
		return out, nil
	}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	} else if err != nil {
		return nil, err
	}
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil {
			return nil, err
		}
		if fi.Mode().IsRegular() {
			out[e.Name()] = fi
		}
	}
	return out, nil
}

// freshFile reads the file name in the operation's folder when the operation wrote it: one there
// from before, still the same file with the same time and size, is stale, as good as none
// (errNoData).
func freshFile(r contractInput, name string) ([]byte, error) {
	if r.beforeErr != nil {
		return nil, fmt.Errorf("listing %s before the run: %v", r.dir, r.beforeErr)
	}
	path := filepath.Join(r.dir, name)
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, errNoData
	case err != nil:
		return nil, err
	}
	if old, ok := r.before[name]; ok && os.SameFile(old, fi) && old.ModTime().Equal(fi.ModTime()) && old.Size() == fi.Size() {
		return nil, errNoData
	}
	return os.ReadFile(path)
}

// untilBlank writes to w the lines written to it until the first blank line, then nothing.
type untilBlank struct {
	w       io.Writer
	line    []byte
	stopped bool
}

func (u *untilBlank) Write(p []byte) (int, error) {
	for _, b := range p {
		if u.stopped {
			break
		}
		u.line = append(u.line, b)
		if b != '\n' {
			continue
		}
		if strings.TrimSpace(string(u.line)) == "" {
			u.stopped = true
		} else {
			u.w.Write(u.line) // progress is best effort: a failed write loses nothing captured
		}
		u.line = u.line[:0]
	}
	return len(p), nil
}

// lockedWriter is w written by one writer at a time.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
