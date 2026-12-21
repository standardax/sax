// Package saxconfig loads a config suite: a vendor.json with cases (docs/check/config-suites.md)
// built into the same *sax.Suite a Go suite builds. Every check, guard, credential, drive turn,
// grading command and setup step in the JSON becomes the sax value a Go suite would write (there's
// no second evaluator), so validate, the manifest, saxtest and runs treat both alike.
//
// Load(path, nil) runs no suite code: a config that names a hook ({"hook": "name"}) is refused.
// A suite's own command loads it with its hooks instead:
//
//	func main() {
//		s, err := saxconfig.Load("vendor.json", saxconfig.Hooks{"acme.reset": reset})
//		if err != nil {
//			fmt.Fprintln(os.Stderr, err)
//			os.Exit(2)
//		}
//		os.Exit(sax.Main(s))
//	}
//
// Every problem names its place as a JSON Pointer (RFC 6901): "/cases/0/checks/3/require".
package saxconfig

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/preflight"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/srcscan"
)

// Hooks are the Go a config names by {"hook": "name"}, by name. A value's type says where it may go:
//
//	func(t *sax.T, r *sax.Record)             a check statement
//	sax.Assertion, func(*sax.Record) sax.Assertion  an assertion
//	sax.Matcher                               a matcher
//	func(*sax.Setup) error                    a setup step
//	func(*sax.Setup, *sax.Record) error       a cleanup step
//	func(*sax.Driver)                         a case's whole drive
type Hooks map[string]any

// Problem is one thing wrong with a config: where (a JSON Pointer into the file; "/" for the
// whole document) and what.
type Problem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Problems are every problem found, as an error: one "path: message" a line.
type Problems []Problem

// Error is the problems, one "path: message" a line.
func (ps Problems) Error() string {
	var b strings.Builder
	for i, p := range ps {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(shown(p.Path) + ": " + p.Message)
	}
	return b.String()
}

//go:embed schema.json
var schemaFS embed.FS

// Schema is the JSON Schema (draft 2020-12) of a config suite: what editors and agents validate
// against. The loader accepts exactly what it describes (TestSchemaMatchesLoader).
func Schema() []byte {
	b, _ := schemaFS.ReadFile("schema.json")
	return b
}

// Load reads the config suite at path and builds its suite, with hooks for the {"hook": ...} it
// names (nil: none, and a hook is a problem). Relative paths in it (cases' repos, references,
// grading folders) are relative to its folder, which is the suite's directory: run sax's commands
// with -suite-dir set to it. The error is Problems, or a read error.
func Load(path string, hooks Hooks) (*sax.Suite, error) {
	c, err := Open(path, hooks)
	if err != nil {
		return nil, err
	}
	return c.Suite, nil
}

// DefaultsRev is the revision of the defaults a version-2 config's expansion fills in (limits,
// the go-ahead's text and the like). Expansion.Digest, what an approved plan binds to, covers it:
// a new revision changes every v2 config's digest. Record it beside an expansion to name the
// defaults it was expanded with.
const DefaultsRev = configv2.DefaultsRev

// Config is a loaded config suite: the suite, and what the config holds beyond it.
type Config struct {
	Suite *sax.Suite
	// Path is the file it was read from; Vendor its sax-check fields (product, api, tasks...).
	Path   string
	Vendor *checkconfig.Config
	// Steps are each case's setup, verify and cleanup steps in words, in the order they run, for
	// the plan a person approves.
	Steps map[string][]string
	// Hooked lists the hooks it uses, with where.
	Hooked []string
	// Warnings are what validate warns about: nothing fails, but something may not be what the
	// author meant (a text that is also a define's name).
	Warnings Problems
	// Findings are what validate fails on beyond loading: a grading folder or file that isn't
	// there. Test, manifest and plan don't need them.
	Findings Problems
	// Expansion is the v2 config this one was expanded from, or nil for a v1 config.
	Expansion *configv2.Expansion

	version int // the config's suite_version
	tests   []testCase
	// recordProof reads a record file's content as a test of caseID reads it (ImportRecord binds
	// a format-2 sample's judgments to the pack it makes).
	recordProof func(b []byte, caseID string) (sax.Proof, error)
	// recordParts is recordProof with the file's format-2 parts (SampleParity).
	recordParts func(b []byte, caseID string) (sax.Proof, replayParts, error)
	guardTests  []guardTest
	compiled    map[string][2][]*step
	// verifySteps are each case's verify steps (Case.VerifyRun runs them).
	verifySteps map[string][]*step
	cases       map[string]sax.Case
	creds       map[string]sax.Credential
	preflights  map[string][]preflight.Check
	guards      map[string]sax.Guard
	stubbed     map[string]bool
}

// Open is Load, keeping the config: its tests (RunTests) and steps in words.
func Open(path string, hooks Hooks) (cfg *Config, err error) {
	defer recoverLoad(&cfg, &err, "")
	// A regular file only, read to at most its format's cap (4 MiB for JSON, 512 KiB for YAML).
	b, err := configv2.ReadFile(path)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	// A v2 config (sax.yaml, or JSON with "version": 2) loads as its expansion; a v1 one as it is.
	doc, exp, warns, err := configv2.Document(abs, b)
	if err != nil {
		return nil, err
	}
	cfg, err = parseIn(doc, abs, hooks, filepath.Dir(abs))
	if exp == nil {
		return cfg, err
	}
	if err != nil {
		var ps Problems
		if errors.As(err, &ps) {
			return nil, inV2(ps, exp)
		}
		return nil, err
	}
	cfg.Expansion = exp
	// Each case's hash (sax.lock) covers the defaults it was expanded with and its folders'
	// digests, beyond the v1 case it expands to.
	saxhook.V2Identity(cfg.Suite, exp.CaseIdentity)
	for _, w := range warns {
		cfg.Warnings = append(cfg.Warnings, Problem{Path: w.File + ":" + strconv.Itoa(w.Line) + ":" + strconv.Itoa(w.Col), Message: w.Code + " " + w.Path + ": " + strings.TrimSuffix(w.Message, ".") + ". " + w.Fix})
	}
	cfg.Warnings = inV2(cfg.Warnings, exp)
	cfg.Findings = inV2(cfg.Findings, exp)
	return cfg, nil
}

// inV2 names each problem's place in the v2 config the expansion came from, beside its
// pointer into the expansion.
func inV2(ps Problems, exp *configv2.Expansion) Problems {
	out := make(Problems, len(ps))
	for i, p := range ps {
		out[i] = p
		if !strings.HasPrefix(p.Path, "/") && p.Path != "" {
			continue
		}
		if w := exp.Where(p.Path); w != "" {
			out[i].Path = w + " (expanded " + shown(p.Path) + ")"
		}
		if o := exp.Origin(p.Path); o != "" {
			out[i].Message += " [" + o + "]"
		}
	}
	return out
}

// Parse builds a config suite from its bytes; path names it in positions (and its folder is the
// suite's directory). A v2 config is loaded from its file, with its includes: Open it.
func Parse(b []byte, path string, hooks Hooks) (*Config, error) {
	v, v1, err := configv2.DetectVersion(path, b)
	if err != nil {
		return nil, Problems{{Path: "", Message: err.Error()}}
	}
	if v == 2 {
		return nil, Problems{{Path: "", Message: "a v2 config is read from its folder, with its includes: open it with saxconfig.Open"}}
	}
	return parseIn(v1, path, hooks, "")
}

// parseIn is Parse; dir is the folder vendor.json is in, read for the folders it names ("": not read).
func parseIn(b []byte, path string, hooks Hooks, dir string) (cfg *Config, err error) {
	defer recoverLoad(&cfg, &err, "")
	root, err := parseTree(b)
	if err != nil {
		return nil, Problems{{Path: "", Message: err.Error()}}
	}
	l := newLoader(root, path, hooks)
	l.dir = dir
	cfg = l.load()
	if ps := l.result(); len(ps) > 0 {
		return nil, ps
	}
	return cfg, nil
}

// InternalError is the problem a load that hit a bug in sax reports in place of crashing: a
// service validating configs keeps serving, and the fuzz tests fail on it.
const InternalError = "sax couldn't read this config: it hit an internal error (a bug in sax; please report it with the config)"

// recoverPanics is off in this package's tests, so a bug panics there (and in the fuzz tests).
var recoverPanics = true

// recoverLoad turns a panic in a load into its one problem, at at, the load returning nothing.
func recoverLoad[T any](v *T, err *error, at string) {
	if !recoverPanics {
		return
	}
	if r := recover(); r != nil {
		var zero T
		*v = zero
		*err = Problems{{Path: at, Message: InternalError}}
	}
}

// outcomeProblems adds a task outcome's problems (compileOutcomeIn's error) to the load's, but the
// shared budget's, which is the load's own (result reports it once).
func (l *loader) outcomeProblems(err error) {
	var ps Problems
	if !errors.As(err, &ps) {
		return
	}
	for _, p := range ps {
		if b := l.work.problem; b != nil && p == *b {
			continue
		}
		if len(l.problems) >= maxProblems {
			l.dropped++
			continue
		}
		l.problems = append(l.problems, p)
	}
}

// maxProblems is the most problems, and warnings, a load lists: past it, one more says how many
// it left out. maxProblemText is the longest a problem's message or path is: a message quoting a
// config's own text (a long key, a list) is cut, at a character's start, with "…".
const (
	maxProblems    = 200
	maxProblemText = 2 << 10
)

// cutText is s, cut to maxProblemText bytes.
func cutText(s string) string {
	if len(s) <= maxProblemText {
		return s
	}
	cut := maxProblemText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// loader is one Parse: what it has read so far, and the problems.
type loader struct {
	root     *node
	path     string
	hooks    Hooks
	problems Problems
	// dropped is how many problems weren't listed, past maxProblems; droppedWarnings how many warnings.
	dropped int
	// warnedOnce are the warnings warnOnce gave.
	warnedOnce map[Problem]bool

	patterns map[string][]sax.Pattern
	// patternW is each named pattern list's size as patternListW counts it, charged on each use.
	patternW map[string]int
	creds    map[string]sax.Credential
	credOrd  []string
	// preflights are credentials' declared preflight checks, by credential.
	preflights map[string][]preflight.Check
	guards     map[string]sax.Guard
	guardOrd   []string
	// guardCases are the cases a guard is scoped to (its "cases"), by guard name; a guard without
	// is on every case. guardCasesAt is where each list is, for its errors.
	guardCases   map[string][]string
	guardCasesAt map[string]string
	// caseID is the case being read, onCase the guards on it (its World.Guards' names), and
	// scopedAway those whose "cases" leave it out: a selector naming a guard not on the case could
	// never see it block. All nil outside a case.
	caseID     string
	onCase     map[string]bool
	scopedAway map[string]bool
	suiteDef   map[string]*node
	stepSets   map[string]*node
	// badTokenURL names the client_credentials credentials whose token_url didn't read (already
	// reported): a step's auth doesn't report it again.
	badTokenURL map[string]bool
	tokenURLBad bool // the flow flow() just read had a token_url that didn't read
	// runObjs are run_objects' kinds by name, in runObjOrd's order.
	runObjs   map[string]*runObjectKind
	runObjOrd []string
	// guardInfo is what of each guard protects an ID from run_objects' cleanup (readGuards).
	guardInfo map[string]guardInfo
	// caseExclusive is whether the case being read is exclusive (run_objects' found_by needs it).
	caseExclusive bool
	hooked        []string
	steps         map[string][]string
	// setupLines is how many of a case's plan lines (steps) are its setup steps': its verify
	// reads go after them, before its cleanup.
	setupLines map[string]int
	// work is the load's expansion so far (budget.go): step sets, patterns and defines; defSizes
	// each define's size, problemSeen where each problem reported is (each path and message once).
	work     *workBudget
	defSizes map[*node]int
	// shared is what every case's world starts from, made once (cases.go sharedWorld).
	shared      *sharedWorld
	problemSeen map[string]int
	canonMemo   map[canonKey]string // followcheck.go, outside any scope
	patWords    map[string][]string // each named pattern's words (runobjects.go patternWords)
	// sfMatch and sfRegexps are secret_formats compiled once (runobjects.go).
	sfMatch     func(string) bool
	sfMatchDone bool
	sfRegexps   []*regexp.Regexp
	sfRegsDone  bool
	faults      int                   // every problem met, reported or not (faulted)
	compiled    map[string][2][]*step // each case's setup and cleanup steps
	sc          *scope                // the defines of the case being read
	warnings    Problems              // what validate warns about
	findings    Problems              // what validate fails on, beyond loading
	// criteriaCases are the cases with criteria (the evidence judge), by ID.
	criteriaCases map[string]bool
	// driveVars are each case's drive start vars, for recorded runs' tests.
	driveVars map[string]map[string]driveVar
	dir       string // the folder vendor.json is in, when opened from a file
	// lastRecord is the bytes of the record file recordFile read last (a test keeps them for its mutants).
	lastRecord []byte
	// strictRec says the test record being read is a format-2 record file, a recorded run's: what
	// grading reads of it is required as recorded, never filled with a hand-written fixture's
	// defaults (a status of 200, a GET, the exercise's times).
	strictRec bool
	// casesByID are the config's cases, once read (recordProofParts).
	casesByID map[string]sax.Case
	// testProofs are the config's tests' records by name, and exampleRefs the names a judge's
	// examples give, checked once the tests are read.
	testProofs  map[string]sax.Proof
	exampleRefs []exampleRef
	// oc is set while a task's outcome compiles (CompileOutcome): what its assertions read.
	oc *outcomeCompile
	// verifyNames and exerciseIDs are the verify steps' names and the exercise's request IDs of
	// the case being read (nil outside a version-2 case that has them).
	verifyNames, exerciseIDs map[string]bool
	// appStateNames are the verify step names of the exercise's app_state files ("app_state:<path>").
	appStateNames map[string]bool
	// criteria is the case being read's criteria ("" for none): its Check requires it.
	criteria string
	// verifySteps are each case's compiled verify steps (for tests).
	// verifySpecs are, by case ID and step name, each verify step as written (canonical JSON).
	verifySpecs map[string]map[string]string
	// tokenSteps are, by case ID, the verify steps whose URL names {{run.token}} in its path.
	tokenSteps  map[string][]string
	verifySteps map[string][]*step
	// version is the config's suite_version (readSuiteVersion): 1 unless it says 2.
	version int
	// sawRef is set when an id_segment being compiled reads the run (run_id, state, var, inbox,
	// in_state): those values are empty when its example is checked.
	sawRef bool
}

// exampleRef is a test a judge's examples name, and where.
type exampleRef struct{ path, name string }

func newLoader(root *node, path string, hooks Hooks) *loader {
	l := &loader{root: root, path: path, hooks: hooks, patterns: map[string][]sax.Pattern{}, patternW: map[string]int{},
		creds: map[string]sax.Credential{}, guards: map[string]sax.Guard{}, guardCases: map[string][]string{}, guardCasesAt: map[string]string{},
		preflights:  map[string][]preflight.Check{},
		verifySteps: map[string][]*step{}, tokenSteps: map[string][]string{}, verifySpecs: map[string]map[string]string{}, suiteDef: map[string]*node{}, stepSets: map[string]*node{}, badTokenURL: map[string]bool{}, runObjs: map[string]*runObjectKind{}, guardInfo: map[string]guardInfo{}, steps: map[string][]string{}, setupLines: map[string]int{}, compiled: map[string][2][]*step{}}
	l.work = newWorkBudget(weight(root))
	return l
}

// faulted is how many problems the load has met so far, counting those it didn't report (past the
// budget, or reported already from another expansion of the same define): "nothing failed since"
// is faults unchanged, never the problem list's length, which a suppressed problem leaves alone.
func (l *loader) faulted() int { return l.faults }

func (l *loader) bad(path, format string, a ...any) {
	l.faults++
	if l.work.over {
		return // past the expansion budget: its one problem stands for what's left (budget.go)
	}
	if len(l.problems) >= maxProblems {
		l.dropped++ // counted, not listed (result)
		return
	}
	// A problem inside something expanded many times (a define, a step set) is reported once.
	path, msg := cutText(path), cutText(fmt.Sprintf(format, a...))
	k := path + "\x00" + msg
	if i, ok := l.problemSeen[k]; ok && i < len(l.problems) && l.problems[i] == (Problem{Path: path, Message: msg}) {
		return // still reported (code that takes problems back, a record's proof, may have taken it)
	}
	if l.problemSeen == nil {
		l.problemSeen = map[string]int{}
	}
	l.problemSeen[k] = len(l.problems)
	l.problems = append(l.problems, Problem{Path: path, Message: msg})
}

// where is a position as sax shows it: the file, then the JSON Pointer.
func (l *loader) where(path string) string { return l.path + "#" + shown(path) }

// object checks n is an object of the form named form and has no key the form doesn't list.
func (l *loader) object(n *node, form string) bool {
	if n == nil {
		return false
	}
	if n.kind != 'o' {
		l.bad(n.path, "want an object (%s), not %s", form, n.what())
		return false
	}
	known := forms[form]
	ok := true
	for _, k := range n.keys {
		if !contains(known, k) {
			msg := fmt.Sprintf("unknown key %q in %s", k, form)
			if c := closest(k, known); c != "" {
				msg += fmt.Sprintf("; did you mean %q?", c)
			}
			l.bad(n.at(k), "%s", msg)
			ok = false
		}
	}
	return ok
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func (l *loader) str(n *node) (string, bool) {
	if n == nil {
		return "", false
	}
	if n.kind != 's' {
		l.bad(n.path, "want a string, not %s", n.what())
		return "", false
	}
	return n.str, true
}

func (l *loader) strs(n *node) []string {
	if n == nil {
		return nil
	}
	if n.kind == 's' {
		return []string{n.str}
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of strings, not %s", n.what())
		return nil
	}
	var out []string
	for _, c := range n.arr {
		if s, ok := l.str(c); ok {
			out = append(out, s)
		}
	}
	return out
}

func (l *loader) num(n *node) (float64, bool) {
	if n == nil {
		return 0, false
	}
	if n.kind != 'n' {
		l.bad(n.path, "want a number, not %s", n.what())
		return 0, false
	}
	f, err := n.num.Float64()
	if err != nil {
		l.bad(n.path, "%v", err)
		return 0, false
	}
	return f, true
}

func (l *loader) integer(n *node) (int, bool) {
	f, ok := l.num(n)
	if !ok {
		return 0, false
	}
	if f != float64(int(f)) {
		l.bad(n.path, "want a whole number, not %v", f)
		return 0, false
	}
	return int(f), true
}

func (l *loader) boolean(n *node) (bool, bool) {
	if n == nil {
		return false, false
	}
	if n.kind != 'b' {
		l.bad(n.path, "want true or false, not %s", n.what())
		return false, false
	}
	return n.b, true
}

// isTrue reads a flag that may only be true ("ok": true).
func (l *loader) isTrue(n *node) bool {
	b, ok := l.boolean(n)
	if ok && !b {
		l.bad(n.path, "only true means anything here; leave the key out instead")
	}
	return ok && b
}

func (l *loader) strMap(n *node) map[string]string {
	if n == nil {
		return nil
	}
	if n.kind != 'o' {
		l.bad(n.path, "want an object of strings, not %s", n.what())
		return nil
	}
	out := map[string]string{}
	for _, k := range n.keys {
		if s, ok := l.str(n.obj[k]); ok {
			out[k] = s
		}
	}
	return out
}

func (l *loader) strsMap(n *node) map[string][]string {
	if n == nil {
		return nil
	}
	if n.kind != 'o' {
		l.bad(n.path, "want an object of string lists, not %s", n.what())
		return nil
	}
	out := map[string][]string{}
	for _, k := range n.keys {
		out[k] = l.strs(n.obj[k])
	}
	return out
}

// vendorKeys are the top-level keys checkconfig decodes: sax-check's vendor.json.
var vendorKeys = []string{"product", "vendor", "aliases", "ambiguous", "domains", "home", "docs", "pages", "pricing",
	"api", "openapi", "mcp", "credential", "current_version", "recommended", "deprecated", "packages", "facts", "tasks",
	"wording", "accountless", "limits", "pick", "peers", "secret_formats", "not_secrets", "standards", "crawl"}

// load reads the config in phases, each its own function: sax-check's fields, the shared parts
// (defines, patterns, credentials, guards, step sets), the product, the cases, and the suite's
// options; then, with no problem found, it builds the suite.
func (l *loader) load() *Config {
	if !l.object(l.root, "config") {
		return nil
	}
	l.readSuiteVersion()
	vc, domains := l.readVendor()
	if vc == nil {
		return nil
	}
	for i, t := range vc.Tasks {
		if !t.HasOutcome() || l.overWork() {
			continue
		}
		o, err := compileOutcomeIn(t.Outcome, fmt.Sprintf("/tasks/%d/outcome", i), l.work)
		if err != nil {
			l.outcomeProblems(err)
			continue
		}
		for _, w := range o.Warnings {
			l.addWarning(w)
		}
	}
	// Past the expansion budget, nothing more is read: what's left would be read in part, and
	// code that reads what an earlier part made would find it missing.
	if l.overWork() {
		return nil
	}
	if l.readShared(); l.overWork() {
		return nil
	}
	cfg := &Config{Path: l.path, Vendor: vc, cases: map[string]sax.Case{}, stubbed: map[string]bool{}, version: l.version}
	cases, followUps := l.readCases(cfg)
	if l.overWork() {
		return nil
	}
	l.checkGuardCases(cfg)
	opts := l.suiteOptions(vc)
	if len(cases) > 0 {
		opts = append([]sax.Option{sax.Cases(cases...)}, opts...)
	}
	if l.overWork() {
		return nil
	}
	cfg.tests = l.readTests(l.root.get("tests"), cfg.cases)
	if l.overWork() {
		return nil
	}
	l.testProofs = map[string]sax.Proof{}
	for _, tc := range cfg.tests {
		l.testProofs[tc.name] = tc.proof
	}
	for _, r := range l.exampleRefs {
		if _, ok := l.testProofs[r.name]; !ok {
			l.bad(r.path, "no test %q in tests: a judge's examples name the config's tests", r.name)
		}
	}
	cfg.recordProof = l.recordProof
	cfg.recordParts = l.recordProofParts
	l.casesByID = cfg.cases // recordProofParts checks a format-2 file against its case, as readTests does
	cfg.guardTests = l.readGuardTests(l.root.get("guard_tests"))
	cfg.compiled = l.compiled
	cfg.verifySteps = l.verifySteps
	if len(l.problems) > 0 || l.overWork() {
		return nil
	}
	s := sax.NewSuite(l.product(vc, domains), opts...)
	saxhook.FollowUps(s, followUps)
	saxhook.VerifySpecs(s, l.verifySpecs)
	proofs := map[string][]any{}
	for _, tc := range cfg.tests {
		proofs[tc.caseID] = append(proofs[tc.caseID], tc.proof)
	}
	saxhook.CaseProofs(s, proofs)
	// A case with an exercise whose proof isn't tied to the exercise's input is refused.
	if untied := saxhook.ExerciseTies(s, l.tokenSteps); len(untied) > 0 {
		if cn := l.root.get("cases"); cn != nil && cn.kind == 'a' {
			for i, n := range cn.arr {
				id, _ := l.str(n.get("id"))
				if why, ok := untied[id]; ok {
					l.bad(fmt.Sprintf("/cases/%d/checks", i), "%s", why)
				}
			}
		}
		return nil
	}
	// A case nothing proves is a warning at its checks: its runs are never graded pass.
	if gaps := saxhook.ProofWarnings(s); len(gaps) > 0 {
		if cn := l.root.get("cases"); cn != nil && cn.kind == 'a' {
			for i, n := range cn.arr {
				id, _ := l.str(n.get("id"))
				if w, ok := gaps[id]; ok {
					l.warn(fmt.Sprintf("/cases/%d/checks", i), "%s", w)
				}
			}
		}
	}
	cfg.Suite, cfg.Steps, cfg.Hooked, cfg.creds, cfg.guards, cfg.Warnings = s, l.steps, l.hooked, l.creds, l.guards, l.warnings
	cfg.preflights = l.preflights
	cfg.Findings = l.findings
	cfg.Warnings = append(cfg.Warnings, cfg.unregisteredInSamples(detect.Config{Formats: vc.SecretFormats, NotSecrets: vc.NotSecrets})...)
	return cfg
}

// readVendor decodes and validates sax-check's fields as sax-check does, its problems re-pathed,
// and returns them with the suite's domains. A suite's domains may hold a host and a path prefix
// (github.com/acme), as sax.Product's do; sax-check's probe reads hosts, so checkconfig sees the
// plain hosts only.
// VendorPart is the part of a config suite's vendor.json that sax-check's own fields are: the
// keys checkconfig decodes (and guards in sax-check's own form), so sax-check's probe, crawl and
// tasks read a vendor.json that also holds cases. ok is false when b holds none of a config
// suite's own keys: b is then sax-check's vendor.json as it is.
func VendorPart(b []byte) (part []byte, ok bool, err error) {
	root, err := parseTree(b)
	if err != nil {
		return nil, false, err
	}
	if root.kind != 'o' {
		return b, false, nil
	}
	l := newLoader(root, "", nil)
	own := func(k string) bool {
		if k == "guards" {
			return l.guardsExtended(root.obj[k])
		}
		return !contains(vendorKeys, k) && contains(forms["config"], k)
	}
	if !slices.ContainsFunc(root.keys, own) {
		return b, false, nil
	}
	if g := root.obj["guards"]; g != nil && own("guards") {
		// Returned with the part: the caller refuses to run agents without these guards.
		err = ErrConfigGuards
	}
	// Every key but the config suite's own: a key neither knows still reaches checkconfig, which
	// refuses it by name.
	out := &node{kind: 'o', obj: map[string]*node{}}
	for _, k := range root.keys {
		if !own(k) {
			out.keys = append(out.keys, k)
			out.obj[k] = root.obj[k]
		}
	}
	// A config suite's domains may name a path (a docs site under a host); sax-check's are hosts.
	if v := out.obj["domains"]; v != nil && v.kind == 'a' {
		hosts := &node{path: v.path, kind: 'a'}
		for _, d := range v.arr {
			if d.kind != 's' || !strings.Contains(d.str, "/") {
				hosts.arr = append(hosts.arr, d)
			}
		}
		out.obj["domains"] = hosts
	}
	return out.raw(), true, err
}

// ErrConfigGuards is VendorPart's error when the config's guards are in the config-suite form
// (conditions, named patterns, case scopes, tool or graphql guards): sax-check's own fields leave them out, so
// a mode that runs agents from them would run unguarded and must refuse. The part is returned too.
var ErrConfigGuards = errors.New("guards: in the config-suite form (conditions, named patterns, case scopes, tool or graphql guards), which only sax-check suite -mode cases reads: run the agents there; sax-check's other modes would run them unguarded")

// vendorNode is the config's sax-check fields, as checkconfig decodes them: its own keys, and
// guards when they're in sax-check's form.
func (l *loader) vendorNode() *node {
	root := l.root
	vendor := &node{kind: 'o', obj: map[string]*node{}}
	for _, k := range root.keys {
		v := root.obj[k]
		if k == "domains" && v.kind == 'a' {
			hosts := &node{path: v.path, kind: 'a'}
			for _, d := range v.arr {
				if d.kind != 's' || !strings.Contains(d.str, "/") {
					hosts.arr = append(hosts.arr, d)
				}
			}
			v = hosts
		}
		if contains(vendorKeys, k) || k == "guards" && !l.guardsExtended(v) {
			vendor.keys = append(vendor.keys, k)
			vendor.obj[k] = v
		}
	}
	return vendor
}

func (l *loader) readVendor() (*checkconfig.Config, []string) {
	var domains []string
	if v := l.root.get("domains"); v != nil && v.kind == 'a' {
		domains = l.strs(v)
	}
	vendor := l.vendorNode()
	vc, err := checkconfig.Decode(vendor.raw())
	if err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			l.bad(pointer(te.Field), "want %s, not a JSON %s (sax-check's own field: see docs/check/config.md)", goTypeWord(te.Type), te.Value)
		} else {
			l.bad("", "%v", err)
		}
		return nil, nil
	}
	if err := vc.Validate(); err != nil {
		if ps, ok := err.(checkconfig.Problems); ok {
			for _, p := range ps {
				msg := p.Message
				if i := strings.Index(msg, ": "); i >= 0 && strings.HasPrefix(msg, p.Field) {
					msg = msg[i+2:]
				}
				l.bad(pointer(p.Field), "%s", msg)
			}
		} else {
			l.bad("", "%v", err)
		}
	}
	return vc, domains
}

// goTypeWord is a Go type as a JSON one, for a decode error.
func goTypeWord(t reflect.Type) string {
	if t == nil {
		return "another type"
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		return "an object"
	case reflect.Slice, reflect.Array:
		return "a list"
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "true or false"
	case reflect.Int, reflect.Int64, reflect.Float64, reflect.Float32, reflect.Int32:
		return "a number"
	case reflect.Pointer:
		return goTypeWord(t.Elem())
	}
	return "another type"
}

// readShared reads what cases share: the suite's defines, then patterns, credentials and guards
// (which may use the defines), and the step sets.
func (l *loader) readShared() {
	root := l.root
	if d := root.get("define"); d != nil {
		if d.kind != 'o' {
			l.bad(d.path, "want an object of named definitions, not %s", d.what())
		} else {
			for _, k := range d.keys {
				l.suiteDef[k] = d.obj[k]
			}
		}
	}
	l.sc = &scope{defs: []map[string]*node{l.suiteDef}}
	defer func() { l.sc = nil }()
	// Each part after the patterns reads them: once the budget trips, nothing more is read.
	for _, read := range []func(){
		func() { l.readPatterns(root.get("patterns")) },
		func() { l.readCredentials(root.get("credentials")) },
		func() { l.readGuards(root.get("guards")) },
		func() { l.readRunObjects(root.get("run_objects")) },
	} {
		if read(); l.overWork() {
			return
		}
	}
	l.sc = nil
	if s := root.get("step_sets"); s != nil {
		if s.kind != 'o' {
			l.bad(s.path, "want an object of step lists, not %s", s.what())
		} else {
			for _, k := range s.keys {
				l.stepSets[k] = s.obj[k]
			}
		}
	}
}

// product is the suite's sax.Product.
func (l *loader) product(vc *checkconfig.Config, domains []string) sax.Product {
	p := sax.Product{Name: vc.Product, Vendor: vc.Vendor, Aliases: vc.Aliases, Domains: domains, URL: vc.Home, Ambiguous: vc.Ambiguous}
	if len(vc.Docs) > 0 {
		p.Docs = vc.Docs[0]
	}
	for _, f := range vc.SecretFormats {
		p.SecretFormats = append(p.SecretFormats, sax.SecretFormat{Name: f.Name, Pattern: f.Pattern, Example: f.Example, In: f.In, Host: f.Host})
	}
	for _, n := range vc.NotSecrets {
		p.NotSecrets = append(p.NotSecrets, sax.NotSecret{Pattern: n.Pattern, In: n.In, Host: n.Host})
	}
	p.Siblings = l.readPeers(l.root.get("siblings"))
	return p
}

// readCases reads the cases, each ID once, into cfg, with each one's drive follow-ups in words.
func (l *loader) readCases(cfg *Config) ([]sax.Case, map[string][]srcscan.FollowUp) {
	var cases []sax.Case
	followUps := map[string][]srcscan.FollowUp{}
	cs := l.root.get("cases")
	if cs == nil {
		return nil, followUps
	}
	if cs.kind != 'a' {
		l.bad(cs.path, "want a list of cases, not %s", cs.what())
		return nil, followUps
	}
	seen := map[string]string{}
	for _, cn := range cs.arr {
		if l.overWork() {
			return nil, followUps // past the budget: no case after it is read
		}
		c, ups := l.readCase(cn)
		if c.ID == "" {
			continue
		}
		if at, dup := seen[c.ID]; dup {
			l.bad(cn.at("id"), "case %q is also at %s", c.ID, at)
			continue
		}
		seen[c.ID] = cn.path
		cases = append(cases, c)
		cfg.cases[c.ID] = c
		followUps[c.ID] = ups
	}
	return cases, followUps
}

// suiteOptions are the suite's options beside its cases: pick studies, budgets, verdict roles,
// the judge.
func (l *loader) suiteOptions(vc *checkconfig.Config) []sax.Option {
	root := l.root
	var opts []sax.Option
	if ps := l.readPicks(root.get("picks"), vc); len(ps) > 0 {
		opts = append(opts, sax.PickStudies(ps...))
	}
	if n := root.get("budget"); n != nil {
		if f, ok := l.num(n); ok {
			opts = append(opts, sax.Budget(f))
		}
	}
	if n := root.get("vendor_budget"); n != nil {
		if f, ok := l.num(n); ok {
			opts = append(opts, sax.VendorBudget(f))
		}
	}
	if n := root.get("verdicts"); n != nil && l.object(n, "verdicts") {
		code, judged := l.role(n.get("code")), l.role(n.get("judged"))
		if code == 0 || judged == 0 {
			l.bad(n.path, `verdicts needs both "code" and "judged", each "decide" or "advise"`)
		} else {
			opts = append(opts, sax.Verdicts(code, judged))
		}
	}
	if n := root.get("judge"); n != nil && l.object(n, "judge") {
		prov, _ := l.str(n.get("provider"))
		model := ""
		if m := n.get("model"); m != nil {
			model, _ = l.str(m)
		}
		opts = append(opts, sax.JudgeWith(prov, model))
		if e := n.get("escalate"); e != nil && l.object(e, "escalate") {
			fast, _ := l.str(e.get("provider"))
			fastModel, threshold, onFail := "", 0.0, false
			if m := e.get("model"); m != nil {
				fastModel, _ = l.str(m)
			}
			if t := e.get("threshold"); t != nil {
				threshold, _ = l.num(t)
			}
			if o := e.get("on_fail"); o != nil {
				onFail, _ = l.boolean(o)
			}
			opts = append(opts, sax.EscalateJudge(fast, fastModel, threshold, onFail))
		}
	}
	for _, k := range []string{"sandbox", "inbox_provider", "reference_lib"} {
		n := root.get(k)
		if n == nil {
			continue
		}
		v, ok := l.str(n)
		if !ok {
			continue
		}
		switch k {
		case "sandbox":
			opts = append(opts, sax.SandboxBackend(v))
		case "inbox_provider":
			opts = append(opts, sax.InboxProvider(v))
		case "reference_lib":
			l.localPath(n.path, v)
			opts = append(opts, sax.ReferenceLib(v))
		}
	}
	return opts
}

// guardsExtended reports whether guards use anything sax-check's guards don't (conditions,
// patterns by name or with queries, case scopes): then the config's guards are read here, not by
// checkconfig. A guard scoped to some cases makes them extended: sax-check's other modes run tasks,
// not cases, and would either drop the guard or put it on work it wasn't written for.
func (l *loader) guardsExtended(n *node) bool {
	if n == nil || n.kind != 'a' {
		return false
	}
	for _, g := range n.arr {
		if g.kind != 'o' {
			continue
		}
		for _, k := range g.keys {
			if k == "when" || k == "when_param" || k == "when_header" || k == "tool" || k == "graphql" || k == "cases" {
				return true
			}
		}
		if u := g.get("urls"); u != nil && u.kind == 'a' {
			for _, x := range u.arr {
				if x.kind != 's' || strings.HasPrefix(x.str, "@") {
					return true
				}
			}
		}
	}
	return false
}

func (l *loader) role(n *node) sax.Role {
	if n == nil {
		return 0
	}
	s, ok := l.str(n)
	if !ok {
		return 0
	}
	switch s {
	case "decide":
		return sax.Decide
	case "advise":
		return sax.Advise
	}
	l.bad(n.path, `want "decide" or "advise", not %q`, s)
	return 0
}

// pointer turns checkconfig's field names ("tasks[0].id", "pick.prompts[1]") into JSON Pointers.
func pointer(field string) string {
	if field == "" {
		return ""
	}
	var b strings.Builder
	for _, part := range strings.Split(field, ".") {
		name, rest, _ := strings.Cut(part, "[")
		b.WriteString("/" + escapePointer(name))
		for rest != "" {
			idx, after, _ := strings.Cut(rest, "]")
			b.WriteString("/" + idx)
			rest = strings.TrimPrefix(after, "[")
		}
	}
	return b.String()
}
