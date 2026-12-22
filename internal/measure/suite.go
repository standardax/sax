// Package measure is sax's measurement: choosing cases (selection), running them once or
// repeatedly under the suite's budget (the scheduler), pick studies, and aggregating saved runs
// into reports. It never imports sax: it takes plain data (case metadata, the budget, resolved
// harness defaults) and callbacks that make the runs (RunFunc for cases, AgentRunFunc for pick
// studies), and reads results as rec.Record and verdict.Run.
package measure

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// Suite is what measurement knows of a suite: its cases' metadata, its Budget, and what the
// selection's -page and -changed read (Product.Docs, PageSources, and the suite directory the
// cases' Sources are relative to).
type Suite struct {
	Cases  []CaseMeta
	Budget float64 // the suite's Budget: 0 for none
	// VendorBudget is the suite's VendorBudget: what all its runs in a run folder may spend on the
	// product, across invocations (0 for none).
	VendorBudget float64
	Docs         string // Product.Docs, the docs root pages are relative to
	PageSources  func(file string) []string
	Dir          string // the suite's package directory ("": the current directory)
	// Revision is a case's revision, for selection.json (nil, or a nil result: not recorded).
	Revision func(caseID string) *rec.SuiteRev
	// Formats are the suite's registered secret formats (Product.SecretFormats, NotSecrets): what
	// they match is redacted from report -failures and the pick report's rejection quotes.
	Formats detect.Config
	// Product and Studies are the suite's product and pick studies: the names and domains the
	// pick report's evidence matches (for the runs of the same product).
	Product Product
	Studies []Study
}

// CaseMeta is a case's metadata: what selection, runs and reports read.
type CaseMeta struct {
	ID, Summary string
	Labels      map[string]string
	Tags, Pages []string
	Sources     []string // files and directories, relative to Suite.Dir, -changed watches
	Skip        string   // why it's skipped; "" when it runs
	LimitUSD    float64  // Limits.USD: its per-run spend limit, 0 for none
	// Charged: the case declares charges (Limits.Charges), so its runs count toward the vendor
	// budgets; VendorUSD is its CaseVendorUSD (0 for none).
	Charged   bool
	VendorUSD float64
	// Serial says why the case's runs never overlap ("" when they may): it names Exclusive
	// resources, or uses a stored MCP OAuth token, which the runner holds as locks. fix then runs
	// each pair's two runs one after the other, in a random order, not both at once.
	Serial string
}

// Labels are the cases' labels by case ID.
func (s Suite) Labels() map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, c := range s.Cases {
		out[c.ID] = c.Labels
	}
	return out
}

// CheckGroup refuses a -group that names nothing to group by: one of case, harness, model and
// wording, or a label key one of the suite's cases declares (or a run in runs carries) is valid.
func (s Suite) CheckGroup(group string, runs ...map[string]string) error {
	switch group {
	case "", "case", "harness", "model", "wording":
		return nil
	}
	keys := map[string]bool{}
	for _, c := range s.Cases {
		for k := range c.Labels {
			keys[k] = true
		}
	}
	for _, l := range runs {
		for k := range l {
			keys[k] = true
		}
	}
	if keys[group] {
		return nil
	}
	choices := "case, harness, model or wording"
	if len(keys) > 0 {
		choices = "case, harness, model, wording, or a label: " + strings.Join(slices.Sorted(maps.Keys(keys)), ", ")
	}
	return fmt.Errorf("-group %s: no case has the label %q (choose %s)", group, group, choices)
}

// RunReq is one case run to make.
type RunReq struct {
	Case   string // the case's ID
	RunDir string
	// Index is the run's index among runs of the same case: with no wording given, the wording is
	// Index mod the case's wordings.
	Index int
	// BudgetLeft, when BudgetSet, is what the run may spend: its share of what's left of the caps
	// it counts toward.
	BudgetLeft float64
	BudgetSet  bool
	// Harness, when set, is the agent to run, with Model, Image and KeyEnv as given (repeats);
	// "" runs with the caller's own options (a selection).
	Harness, Model, Image, KeyEnv string
	// Arm, for sax fix, is the run's arm: "record" (the pass that fills the cassette),
	// "baseline" or "candidate". "" outside fix.
	Arm string
	// VendorLeft, when VendorSet, is what the run may spend on the product: its share of what's
	// left of the vendor budgets it counts toward.
	VendorLeft float64
	VendorSet  bool
}

// Result is what a run gave.
type Result struct {
	Verdict verdict.Run
	Record  *rec.Record // nil when the run couldn't start
	// Unpriced is the model whose spend a turn didn't count (no price for it, or a turn that
	// didn't report it; "" when every turn's was): the run's spend is unknown.
	Unpriced string
}

// RunFunc makes one case run. An error means the run couldn't be made or saved; the result may
// still hold what it got.
type RunFunc func(ctx context.Context, q RunReq) (Result, error)

// SplitList splits a comma-separated flag, dropping empty items.
func SplitList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// PerHarness reads a flag that may differ by harness: "value" for every harness (only when
// there's one), or "claude-code=a,codex=b".
//
// A flag whose name holds "key" (-harness-key-env) is never quoted in an error, nor any part of
// it: its value is most often a key pasted where its variable belongs.
func PerHarness(flagName, v string, harnesses []string) (map[string]string, error) {
	out := map[string]string{}
	if v == "" {
		return out, nil
	}
	show := func(s string) string {
		if strings.Contains(flagName, "key") {
			return fmt.Sprintf("a value of %d characters, not shown", len(s))
		}
		return strconv.Quote(s)
	}
	if !strings.Contains(v, "=") {
		if len(harnesses) > 1 {
			return nil, fmt.Errorf("with several harnesses, give -%s as harness=value,... (%s)", flagName, show(v))
		}
		for _, h := range harnesses {
			out[h] = v
		}
		return out, nil
	}
	known := map[string]bool{}
	for _, h := range harnesses {
		known[h] = true
	}
	for _, kv := range strings.Split(v, ",") {
		k, val, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok || k == "" || val == "" {
			return nil, fmt.Errorf("-%s wants harness=value, not %s", flagName, show(kv))
		}
		if !known[k] {
			if strings.Contains(flagName, "key") {
				return nil, fmt.Errorf("-%s names a harness that isn't among -harness (%s)", flagName, show(k))
			}
			return nil, fmt.Errorf("-%s names %s, which isn't among -harness", flagName, k)
		}
		out[k] = val
	}
	return out, nil
}

// ParseRunners reads sax pick's -runners: harness=model pairs, comma-separated, each pair once and
// in a folder of its own (RunnerClashes). Whether each harness is one sax runs is RunPicks' check.
func ParseRunners(v string) ([]Runner, error) {
	var out []Runner
	for _, kv := range strings.Split(v, ",") {
		h, m, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if h, m = strings.TrimSpace(h), strings.TrimSpace(m); !ok || h == "" || m == "" {
			return nil, fmt.Errorf("-runners wants harness=model,..., not %q", kv)
		}
		if err := CheckRunner(h, m); err != nil {
			return nil, fmt.Errorf("-runners %s=%s: %w", h, m, err)
		}
		out = append(out, Runner{Harness: h, HarnessDefaults: HarnessDefaults{Model: m}})
	}
	if cl := RunnerClashes(out); len(cl) > 0 {
		return nil, fmt.Errorf("-runners: %s", strings.Join(cl, "; "))
	}
	return out, nil
}

// safeName is a case's (or study's, or prompt's) run folder name: its ID with "/" as "_". Two IDs
// can share one ("a/b" and "a_b"): FolderClashes finds them.
func safeName(s string) string { return strings.ReplaceAll(s, "/", "_") }

// FolderClashes says which IDs would share a run folder (safeName), one line per pair, in the
// order given: their runs, selection.json entries and reports would mix.
func FolderClashes(ids []string) []string {
	var out []string
	first := map[string]string{}
	for _, id := range ids {
		n := safeName(id)
		if o, ok := first[n]; ok && o != id {
			out = append(out, fmt.Sprintf("%s and %s share the run folder %s: rename one", o, id, n))
			continue
		}
		first[n] = id
	}
	return out
}

// caseClashes is FolderClashes over a suite's case IDs.
func (s Suite) caseClashes() []string {
	ids := make([]string, len(s.Cases))
	for i, c := range s.Cases {
		ids[i] = c.ID
	}
	return FolderClashes(ids)
}

// nextIndex is the first run index after the numbered folders already in dir, so a new
// invocation adds runs and never overwrites.
func nextIndex(dir string) int {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if i, err := strconv.Atoi(e.Name()); err == nil && e.IsDir() && i+1 > n {
			n = i + 1
		}
	}
	return n
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(withUSDRounded(v), "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// replaceJSON writes v to path whole: to a file beside it, then a rename, so an interruption
// leaves either the old file or the new one.
func replaceJSON(path string, v any) error {
	b, err := json.MarshalIndent(withUSDRounded(v), "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
