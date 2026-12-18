package main

// --quick: a small, deterministic first run of a config suite's cases, its plan printed before it
// runs: one harness, one run of each case (its first task version), the cases tagged quick (else
// the first three in file order), capped at $5 unless -max-usd says otherwise, into a run folder
// of its own marked quick. A report never merges a quick folder with a full one.

import (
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
	if i := slices.Index(o.Args, "--"); o.Handler != opSuite || i < 0 {
		return o, errors.New("--quick goes with experience run on a config suite's cases")
	}
	if suiteCommand(o) != "run" || flagValue(o.Args[:slices.Index(o.Args, "--")], "mode") != modeCases {
		return o, errors.New("--quick goes with experience run on a config suite's cases")
	}
	i := slices.Index(o.Args, "--")
	pre, args := o.Args[:i], o.Args[i+2:]
	for _, a := range args {
		if n, _, _, ok := flagName(a); ok && slices.Contains([]string{"case", "all", "id", "label", "tag", "page", "changed", "n", "wording", "runners", "plan", "suite-dir", "store"}, n) {
			return o, fmt.Errorf("--quick chooses the cases, one run each and the first task version: leave out -%s", n)
		}
	}
	cases, chosen, err := quickCases(flagValue(pre, "config"))
	if err != nil {
		return o, err
	}
	h := flagValue(args, "harness")
	if hs := splitHarnesses(h); h != "" && len(hs) > 1 {
		h = hs[0]
		args = dropFlag(args, "harness")
	}
	if h == "" {
		if h, err = quickHarness(filepath.Dir(flagValue(pre, "config")), flagValue(args, "harness-key-env"), os.Getenv); err != nil {
			return o, err
		}
	}
	dir := flagValue(args, "run-dir")
	if dir == "" {
		dir = "sax-quick-" + time.Now().Format("20060102-150405")
	}
	ents, err := os.ReadDir(dir)
	switch {
	case err == nil && len(ents) > 0:
		return o, fmt.Errorf("--quick runs into a folder of its own: %s isn't empty", dir)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return o, fmt.Errorf("--quick runs into a folder of its own: %v", err)
	case quickAbove(dir):
		return o, fmt.Errorf("--quick runs into a folder of its own: %s is inside another quick run's folder", dir)
	}
	maxUSD := flagValue(args, "max-usd")
	if maxUSD == "" {
		maxUSD = quickMaxUSD
	}
	args = dropFlag(dropFlag(dropFlag(args, "harness"), "run-dir"), "max-usd")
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
		// -harness-key-env chose the key: its harness (harness=VAR), else sax's default's.
		if h, _, ok := strings.Cut(strings.Split(keyEnv, ",")[0], "="); ok && strings.TrimSpace(h) != "" {
			return strings.TrimSpace(h), nil
		}
		return harness.Default, nil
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
func quickMark(cmdName string, help bool, cmdArgs []string, stderr io.Writer) (done func(), ok bool) {
	if cmdName != "run" || help || estimateFlag(cmdArgs) {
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
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(m.dir, quickFile), append(b, '\n'), 0o600); err != nil {
		return nil, fmt.Errorf("refused: --quick couldn't mark its run folder (a quick run's results must never read as a full run's): %v", err)
	}
	return func() {
		ents, err := os.ReadDir(m.dir)
		if err != nil || len(ents) != 1 || ents[0].Name() != quickFile {
			return // a run started: the folder stays marked
		}
		os.Remove(filepath.Join(m.dir, quickFile))
		if made {
			os.Remove(m.dir)
		}
	}, nil
}

// dropFlag is args without -name and its value.
func dropFlag(args []string, name string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		n, _, hasV, ok := flagName(args[i])
		if ok && n == name {
			if !hasV && i+1 < len(args) {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// isQuick reports whether dir, or a folder above it, was made under --quick.
func isQuick(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, quickFile)); err == nil {
		return true
	}
	return quickAbove(dir)
}

// quickAbove reports whether a folder above dir was made under --quick.
func quickAbove(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for {
		up := filepath.Dir(abs)
		if up == abs {
			return false
		}
		abs = up
		if _, err := os.Stat(filepath.Join(abs, quickFile)); err == nil {
			return true
		}
	}
}

// quickBelow reports whether a folder under dir (dir itself left out) was made under --quick:
// a report reading dir would read that quick run's runs too. Symbolic links aren't followed, as
// the run readers don't.
func quickBelow(dir string) bool {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real // a -run-dir given as a link is read where it points, as the runs are
	}
	found := false
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil || !d.IsDir():
			return nil
		case p != dir && skipBelowRun(p, d.Name()):
			return filepath.SkipDir // a run's own folder: the agent's files, never a run folder's marker
		case p != dir:
			if _, err := os.Lstat(filepath.Join(p, quickFile)); err == nil {
				found = true
				return filepath.SkipAll
			}
		}
		return nil
	})
	return found
}

// skipBelowRun reports whether quickBelow leaves folder p out: a run's folder (it holds
// record.json; inside are the agent's files, which may hold anything), or a snapshot's or
// sandbox's folder by its name.
func skipBelowRun(p, name string) bool {
	if slices.Contains([]string{"snap", "start", "work", "home", "bin", "node_modules", ".git"}, name) || strings.HasPrefix(name, ".exec-") {
		return true
	}
	_, err := os.Lstat(filepath.Join(p, "record.json"))
	return err == nil
}

// quickRunGuard refuses a run without --quick into a quick run's folder (or one above or below
// it): its runs would be counted with the quick run's. A run under --quick has its own empty
// folder (quickOp).
func quickRunGuard(o op, quick bool) error {
	if quick {
		return nil
	}
	var dir string
	switch c := suiteCommand(o); {
	case o.Handler == opCheck && !reportOp(o):
		p, _ := parsedCheck(o.Args)
		dir = p.runDir
	case c == "run" || c == "fix" || c == "pick" || c == "validate" && boolFlag(suiteArgs(o), "live"):
		dir = flagValue(suiteArgs(o), "run-dir")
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
		i := slices.Index(args, "--")
		if i < 0 || i+1 >= len(args) || args[i+1] != "report" {
			return nil
		}
		// Every argument that names a folder, a flag's value too: a report's flags differ, and
		// counting one folder too many only refuses more.
		for _, a := range args[i+2:] {
			if _, v, hasV, ok := flagName(a); ok && hasV {
				a = v
			} else if ok {
				continue
			}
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
			return fmt.Errorf("refused: %s holds a quick run's folder beside full runs: report the quick folder on its own, with --quick", d)
		}
		if isQuick(d) {
			n++
		}
	}
	switch {
	case n > 0 && n < len(dirs):
		return errors.New("refused: a quick run folder and a full one aren't reported together")
	case n > 0 && !quick:
		return errors.New("refused: that run folder is a quick run's: report it with --quick, apart from full runs")
	case n == 0 && quick:
		return errors.New("--quick reports a quick run's folder; this one is a full run's")
	}
	return nil
}
