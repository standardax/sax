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
		if n, _, _, ok := flagName(a); ok && slices.Contains([]string{"case", "all", "id", "label", "tag", "page", "changed", "n", "wording", "runners", "plan", "suite-dir"}, n) {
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
		h = harness.Default
	}
	dir := flagValue(args, "run-dir")
	if dir == "" {
		dir = "sax-quick-" + time.Now().Format("20060102-150405")
	}
	if ents, err := os.ReadDir(dir); err == nil && len(ents) > 0 {
		return o, fmt.Errorf("--quick runs into a folder of its own: %s isn't empty", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return o, fmt.Errorf("--quick runs into a folder of its own: %v", err)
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

// pendingQuick is the marker of the quick run about to start: written once it ran (markQuick), so
// a refused command leaves no marked folder.
var pendingQuick *quickMarker

// markQuick writes the quick run's marker into its folder, when the run made one, and returns code.
func markQuick(code int, w io.Writer) int {
	m := pendingQuick
	pendingQuick = nil
	if m == nil {
		return code
	}
	if _, err := os.Stat(m.dir); err != nil {
		return code
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(m.dir, quickFile), append(b, '\n'), 0o600); err != nil {
		fmt.Fprintln(w, "warning: couldn't mark the quick run's folder:", err)
	}
	return code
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
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for {
		if _, err := os.Stat(filepath.Join(abs, quickFile)); err == nil {
			return true
		}
		up := filepath.Dir(abs)
		if up == abs {
			return false
		}
		abs = up
	}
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
	if o.Handler == opCheck && slices.Contains(args, "-report") {
		if d := flagValue(args, "run-dir"); d != "" {
			dirs = append(dirs, d)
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
