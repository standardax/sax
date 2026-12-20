package saxcmd

// --quick: a small, deterministic first run of a config suite's cases, its plan printed before it
// runs: one harness, one run of each case (its first task version), the cases tagged quick (else
// the first three in file order), capped at $5 unless -max-usd says otherwise, into a run folder
// of its own marked quick. A report never merges a quick folder with a full one.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxconfig"
)

// quickFile marks a run folder made under --quick.
const quickFile = "quick.json"

// quickMaxUSD is --quick's cap when -max-usd isn't given.
const quickMaxUSD = "5"

// quickMarker is quick.json: what --quick chose.
type quickMarker struct {
	Quick   bool     `json:"quick"`
	Harness string   `json:"harness"`
	Cases   []string `json:"cases"`
	Chosen  string   `json:"chosen"` // "tag" (the cases tagged quick) or "first" (the first three)
	MaxUSD  string   `json:"max_usd"`
	dir     string
}

// quickCases are a config suite's quick cases: those tagged quick, else the first three that
// aren't skipped, in file order.
func quickCases(configPath string) (cases []string, chosen string, err error) {
	c, err := saxconfig.Open(configPath, nil)
	if err != nil {
		return nil, "", err
	}
	var tagged, first []string
	for _, cs := range saxhook.Suite(c.Suite).Cases {
		if cs.Skip != "" {
			continue
		}
		if slices.Contains(cs.Tags, "quick") {
			tagged = append(tagged, cs.ID)
		}
		if len(first) < 3 {
			first = append(first, cs.ID)
		}
	}
	if len(tagged) > 0 {
		return tagged, "tag", nil
	}
	if len(first) == 0 {
		return nil, "", errors.New("--quick: the config has no case to run")
	}
	return first, "first", nil
}

// quickOp is o, an experience run of a config suite's cases, made quick: its plan said on w and
// marked in its run folder. Anything else is refused: --quick chooses what runs, so a selection,
// -n or several runs of the full check are the author's.
func quickOp(o op, w io.Writer) (op, error) {
	l := suiteLineOf(o)
	if o.Handler != opSuite || l.cmd.name != "run" || l.own.value("mode") != modeCases {
		return o, errors.New("--quick goes with sax test use on a config's cases")
	}
	if l.cmd.err != nil {
		return o, l.cmd.err
	}
	// suite's own flags, as given, before its command (and its "--")
	pre := o.Args[:len(o.Args)-len(l.own.pos)]
	if l.own.ended {
		pre = pre[:len(pre)-1]
	}
	for _, n := range []string{"case", "all", "id", "label", "tag", "page", "changed", "n", "wording", "runners", "plan", "suite-dir", "store"} {
		if l.cmd.given(n) {
			return o, fmt.Errorf("--quick chooses the cases, one run each and the first task version: leave out -%s", n)
		}
	}
	cfg := l.own.value("config")
	cases, chosen, err := quickCases(cfg)
	if err != nil {
		return o, err
	}
	h := l.cmd.value("harness")
	if hs := splitHarnesses(h); h != "" && len(hs) > 1 {
		h = hs[0]
	}
	if h == "" {
		if h, err = quickHarness(filepath.Dir(cfg), l.cmd.value("harness-key-env"), os.Getenv); err != nil {
			return o, err
		}
	}
	dir := l.cmd.value("run-dir")
	if dir == "" {
		dir = "sax-quick-" + time.Now().Format("20060102-150405")
	}
	dir = filepath.Clean(dir) // one folder for the marker and the runs: "a/link/../new" is a/new for both
	ents, err := os.ReadDir(dir)
	switch {
	case err == nil && len(ents) > 0:
		return o, fmt.Errorf("--quick runs into a folder of its own: %s isn't empty", dir)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return o, fmt.Errorf("--quick runs into a folder of its own: %v", err)
	case quickAbove(dir):
		return o, fmt.Errorf("--quick runs into a folder of its own: %s is inside another quick run's folder", dir)
	}
	maxUSD := l.cmd.value("max-usd")
	if maxUSD == "" {
		maxUSD = quickMaxUSD
	}
	args := l.cmd.without("harness", "run-dir", "max-usd")
	var sel []string
	if chosen == "tag" {
		sel = []string{"-tag", "quick"}
	} else {
		for _, c := range cases {
			sel = append(sel, "-id", c)
		}
	}
	quick := append(append(append([]string{}, pre...), "--", "run"), sel...)
	quick = append(quick, "-harness", h, "-n", "1", "-run-dir", dir, "-max-usd", maxUSD)
	quick = append(quick, args...)
	why := "the first three cases in file order (tag cases quick to choose)"
	if chosen == "tag" {
		why = "the cases tagged quick"
	}
	fmt.Fprintf(w, "quick: %s, one run of each of %s: %s; each case's first task version; capped at $%s; into %s\n",
		h, why, strings.Join(cases, ", "), maxUSD, dir)
	pendingQuick = &quickMarker{Quick: true, Harness: h, Cases: cases, Chosen: chosen, MaxUSD: maxUSD, dir: dir}
	return op{opSuite, quick}, nil
}

// quickHarness is --quick's harness without -harness: the one default harness whose key is set
// (its variable, as sax.lock in the config's folder names it); sax's default when none is (its
// run then says the key is missing). Several set is refused: which one is the person's choice.
func quickHarness(cfgDir, keyEnv string, getenv func(string) string) (string, error) {
	if keyEnv != "" {
		// -harness-key-env chose the key: its harness (harness=VAR), else sax's default's. Keys for
		// several harnesses leave the choice to the person.
		var named []string
		for _, e := range strings.Split(keyEnv, ",") {
			if strings.TrimSpace(e) == "" {
				continue // as the run reads them: an empty entry names nothing
			}
			h := harness.Default
			if n, _, ok := strings.Cut(e, "="); ok && strings.TrimSpace(n) != "" {
				// harness=VAR only for a harness sax runs: before any other "=" may be a pasted key.
				if !knownHarness(n) {
					return "", fmt.Errorf("-harness-key-env: %s isn't harness=VARIABLE for a harness sax runs", shownSecrets(e))
				}
				h = strings.TrimSpace(n)
			}
			if !slices.Contains(named, h) {
				named = append(named, h)
			}
		}
		switch len(named) {
		case 0:
			return harness.Default, nil
		case 1:
			return named[0], nil
		}
		return "", fmt.Errorf("--quick runs one agent, and -harness-key-env names keys for %s: pass -harness with one of them", strings.Join(named, ", "))
	}
	lock := readLock(cfgDir)
	var set []string
	for _, h := range defaultHarnesses {
		if getenv(harnessKeyEnv(h, nil, nil, lock)) != "" {
			set = append(set, h)
		}
	}
	switch len(set) {
	case 0:
		return harness.Default, nil
	case 1:
		return set[0], nil
	}
	return "", fmt.Errorf("--quick runs one agent, and %s have their keys set: pass -harness with one of them", strings.Join(set, ", "))
}

// quickMark marks a pending quick run's folder before run's first run (startQuick), or says why
// it can't (ok false: nothing runs). Another command, -h and -estimate-only mark nothing.
func quickMark(l cmdLine, stderr io.Writer) (done func(), ok bool) {
	if l.name != "run" || l.help || l.on("estimate-only") {
		return func() {}, true
	}
	done, err := startQuick()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, false
	}
	return done, true
}

// pendingQuick is the marker of the quick run about to start, set by quickOp: written into its
// folder just before the first run (startQuick), so a refused command leaves no marked folder,
// and cleared when the command returns (entry).
var pendingQuick *quickMarker

// startQuick marks the pending quick run's folder before its first run starts (runCasesCmd, once
// every check of the command passed; never for -estimate-only, which runs nothing): the folder is
// made, and quick.json written into it, or the run is refused. done, after the command, takes the
// marker back out when no run started (the folder holds nothing else), and the folder with it when
// startQuick made it. Without a pending quick run both do nothing.
func startQuick() (done func(), err error) {
	m := pendingQuick
	if m == nil {
		return func() {}, nil
	}
	_, statErr := os.Stat(m.dir)
	made := errors.Is(statErr, os.ErrNotExist)
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return nil, fmt.Errorf("refused: --quick couldn't make its run folder: %v", err)
	}
	mine, wrote, err := markQuick(m)
	if err != nil {
		return nil, fmt.Errorf("refused: --quick couldn't mark its run folder (a quick run's results must never read as a full run's): %v", err)
	}
	return func() {
		root, err := os.OpenRoot(m.dir)
		if err != nil {
			return
		}
		defer root.Close()
		ents, err := rootEntries(root)
		if err != nil || len(ents) != 1 || ents[0].Name() != quickFile {
			return // a run started: the folder stays marked
		}
		fi, err := root.Lstat(quickFile)
		if err != nil || !os.SameFile(fi, mine) || !fi.ModTime().Equal(mine.ModTime()) {
			return // not the marker this command made
		}
		if b, err := runfiles.ReadRegularMax(m.dir, quickFile, quickMarkerMax); err != nil || !bytes.Equal(b, wrote) {
			return // a file system can reuse a removed file's identity: its content says too
		}
		root.Remove(quickFile)
		if made {
			os.Remove(m.dir)
		}
	}, nil
}

// rootEntries are the entries of the folder root was opened on (the folder itself, whatever its
// path names now).
func rootEntries(root *os.Root) ([]os.DirEntry, error) {
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.ReadDir(-1)
}

// markQuick writes m's quick.json into its folder, through the folder's root, only when the
// folder is still empty and has no marker (another quick run may have taken it since it was
// checked): created exclusively, never through a link, 0600. It returns the marker's file info
// and content, so only this marker is ever taken back out.
func markQuick(m *quickMarker) (fs.FileInfo, []byte, error) {
	root, err := os.OpenRoot(m.dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	if ents, err := rootEntries(root); err != nil {
		return nil, nil, err
	} else if len(ents) > 0 {
		return nil, nil, fmt.Errorf("%s isn't empty any more", m.dir)
	}
	f, err := root.OpenFile(quickFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	b = append(b, '\n')
	_, werr := f.Write(b)
	fi, serr := f.Stat()
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if err := errors.Join(werr, serr); err != nil {
		root.Remove(quickFile)
		return nil, nil, err
	}
	return fi, b, nil
}

// quickMarkerMax is the most of a quick.json read: a marker is a few lines.
const quickMarkerMax = 64 << 10

// quickMarkerAt reports whether dir holds a quick run's marker: a regular quick.json (never
// followed through a link, never a FIFO or a device) of valid JSON with "quick": true. A file of
// that name that isn't one (another tool's quick.json) marks nothing.
func quickMarkerAt(dir string) bool {
	b, err := runfiles.ReadRegularMax(dir, quickFile, quickMarkerMax) // no link, FIFO or device; bounded
	if err != nil {
		return false
	}
	var m struct {
		Quick bool `json:"quick"`
	}
	return json.Unmarshal(b, &m) == nil && m.Quick
}

// isQuick reports whether dir, or a folder above it, was made under --quick.
func isQuick(dir string) bool {
	return quickMarkerAt(dir) || quickAbove(dir)
}

// quickAbove reports whether a folder above dir (or dir itself where links lead) was made under
// --quick: both as dir is written and where its links lead (dir, or its deepest folder that
// exists, resolved), so a quick folder reached through a link is still one.
func quickAbove(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	if real := resolvedPath(abs); real != abs && quickMarkerAt(real) {
		return true
	} else if real != abs && climbsToQuick(real) {
		return true
	}
	return climbsToQuick(abs)
}

// quickAncestorsMax bounds quickAbove's climb (a path deeper than this is read to here).
const quickAncestorsMax = 256

// climbsToQuick reports whether a folder above abs holds a quick run's marker.
func climbsToQuick(abs string) bool {
	for range quickAncestorsMax {
		up := filepath.Dir(abs)
		if up == abs {
			return false
		}
		abs = up
		if quickMarkerAt(abs) {
			return true
		}
	}
	return false
}

// resolvedPath is abs with its links followed: its deepest folder that exists resolved, and the
// rest (not made yet) as written.
func resolvedPath(abs string) string {
	rest := ""
	for p := abs; ; {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(real, rest)
		}
		up := filepath.Dir(p)
		if up == p {
			return abs
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = up
	}
}

// quickBelow reports whether a folder under dir (dir itself left out) was made under --quick:
// a report reading dir would read that quick run's runs too. It walks as run discovery does
// (runfiles): into every folder, links not followed, stopping only at a run's own folder, and
// a folder's marker is read before deciding to stop there.
func quickBelow(dir string) bool {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real // a -run-dir given as a link is read where it points, as the runs are
	}
	found := false
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil || !d.IsDir():
			return nil
		case p != dir && quickMarkerAt(p):
			found = true
			return filepath.SkipAll
		case runFolder(p):
			return filepath.SkipDir // a run's own folders (the agent's files, snapshots) hold no run
		}
		return nil
	})
	return found
}

// runFolder reports whether p is a run's folder, by run discovery's markers: a run's record or
// classification, an upload claim, a run folder file, or the proxy's CA.
func runFolder(p string) bool {
	for _, name := range []string{runfiles.RecordMarker, runfiles.ClassificationMarker, runfiles.ClaimFile, runfiles.RunFolderFile} {
		if fi, err := os.Lstat(filepath.Join(p, name)); err == nil && fi.Mode().IsRegular() {
			return true
		}
	}
	// The proxy's CA, each folder on its way a real folder (a link there marks no run).
	parts := strings.Split(runfiles.ProxyCAFile, "/")
	at := p
	for i, part := range parts {
		at = filepath.Join(at, part)
		fi, err := os.Lstat(at)
		if err != nil || i < len(parts)-1 && !fi.IsDir() || i == len(parts)-1 && !fi.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// quickRunGuard refuses a run without --quick into a quick run's folder (or one above or below
// it): its runs would be counted with the quick run's. A run under --quick has its own empty
// folder (quickOp).
func quickRunGuard(o op, quick bool) error {
	if quick {
		return nil
	}
	var dir string
	l := suiteLineOf(o)
	c := l.cmd.name
	switch {
	case o.Handler == opCheck && !reportOp(o):
		p, _ := parsedCheck(o.Args)
		dir = p.runDir
	case c == "run" || c == "fix" || c == "pick" || c == "validate" && l.cmd.on("live"):
		dir = l.cmd.value("run-dir")
	}
	if c == "judge" || c == "accept" || c == "outcomes" {
		// A quick run is a sample: never judged again, accepted into sax.lock or read as the
		// cases' outcomes (no record says it's quick; its folder does).
		// A folder holding a quick one counts too (outcomes reads every run under its folder).
		if d := l.cmd.value("run-dir"); d != "" && (isQuick(d) || quickBelow(d)) {
			return fmt.Errorf("refused: %s is a quick run's folder: %s doesn't take quick runs (a sample, one run each); run the cases in full", d, c)
		}
	}
	if dir == "" {
		return nil
	}
	if isQuick(dir) || quickBelow(dir) {
		return fmt.Errorf("refused: %s holds a quick run's folder: a full run goes into a folder of its own", dir)
	}
	return nil
}

// reportDirs are the run folders a report operation reads: -run-dir, and a suite report's folders.
func reportDirs(o op) []string {
	var dirs []string
	args := o.Args
	if o.Handler == opSuite {
		l := suiteLineOf(o).cmd
		if l.name != "report" {
			return nil
		}
		// The folders report reads: its positional arguments as its parse reads them, never a
		// flag's value; a local folder can hold a quick marker (a store's names can't).
		for _, a := range l.pos {
			if fi, err := os.Stat(a); err == nil && fi.IsDir() {
				dirs = append(dirs, a)
			}
		}
		return dirs
	}
	if reportOp(o) {
		if p, _ := parsedCheck(args); p.runDir != "" {
			dirs = append(dirs, p.runDir)
		}
	}
	return dirs
}

// quickReportGuard refuses a report that mixes quick and full run folders, or one that reads a
// quick folder without --quick (or a full one with it).
func quickReportGuard(o op, quick bool) error {
	dirs := reportDirs(o)
	if len(dirs) == 0 {
		return nil
	}
	n := 0
	for _, d := range dirs {
		if !isQuick(d) && quickBelow(d) {
			return fmt.Errorf("refused: %s holds a quick run's folder beside full runs: report the quick folder on its own (sax report <quick folder>)", d)
		}
		if isQuick(d) {
			n++
		}
	}
	switch {
	case n > 0 && n < len(dirs):
		return errors.New("refused: a quick run folder and a full one aren't reported together")
	case n > 0 && !quick:
		return errors.New("refused: that run folder is a quick run's: report it with sax report <folder>, which reads a quick folder as one, apart from full runs")
	case n == 0 && quick:
		return errors.New("--quick reports a quick run's folder; this one is a full run's")
	}
	return nil
}
