package measure

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/standardax/sax/internal/runfiles"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// reportRun is one case run as the report reads it: from a run folder's record.json and
// verdict.json, or from a run this invocation made.
type reportRun struct {
	Dir      string
	Case     string
	Harness  string
	Model    string
	Wording  string
	SuiteRev *rec.SuiteRev
	SaxRev   string // the revision of sax the run was made with: "" before sax recorded it
	Started  time.Time
	Labels   map[string]string
	Error    string // the run couldn't be made (the run's error)
	// State and StateWhy are the run's state (verdict.Settle): only pass and fail count in pass
	// rates; Faults are its faults, the record's included.
	State, StateWhy string
	Faults          []verdict.Fault
	// ChecksPassed is whether every applied deciding assertion passed and the run counts (the
	// rule before states: fix compares arms on it).
	ChecksPassed bool
	Incomplete   string
	Stopped      string
	Passed       bool
	// CutAfterPass: the case's spend limit cut the run off after every deciding require held
	// (verdict.CutAfterPass); it's decided on what was recorded, so Incomplete is empty.
	CutAfterPass bool
	// LaterFault: another fault followed Incomplete's reason (rec.Record.LaterFault), so a limit's
	// stop doesn't account for what's missing.
	LaterFault bool
	CostUSD    float64 // the agent's and the judge's
	AgentUSD   float64
	JudgeUSD   float64
	Unpriced   bool   // the agent's cost is unknown (Record.AgentSpendUnknown: no price, a turn that didn't report it, or a call the proxy couldn't meter)
	Estimated  bool   // a turn's cost was counted from what it streamed or at the cap (record.SpendEstimated)
	JudgeUnpr  string // a judge model with no price: its spend isn't in JudgeUSD
	// CustomPrices are the models the run priced at a price from -prices (record.json's
	// custom_prices).
	CustomPrices []string
	Keyless      bool // a keyless run (record.Keyless): the vendor answered unauthenticated
	Assertions   []verdict.Assertion
	Metrics      []verdict.Metric
	Tokens       llm.Tokens
	HasTokens    bool
	Judge        llm.Usage
	// Candidates are the candidate inputs the run was made with (none: the live surface).
	Candidates []rec.Candidate
	// Ready is its settled readiness up to auth in words (runfiles.ReadyWords), "" without one.
	Ready string
	// VoidKind is what made it void as it settled (the fault's subkind: "rate limit", "guard", …),
	// "" when it didn't settle void.
	VoidKind string
}

// newReportRun reads a finished run: its verdict, record and the error, if it couldn't be made.
func newReportRun(dir string, labels map[string]string, v *verdict.Run, r *rec.Record, err error) reportRun {
	out := reportRun{Dir: dir, Labels: labels}
	if err != nil {
		out.Error = err.Error()
	}
	if r != nil {
		out.Case, out.Harness, out.Model, out.Wording = r.Case, r.Harness.Name, r.Harness.Model, r.Wording
		out.Incomplete, out.Stopped, out.Started, out.LaterFault = r.Incomplete, r.Stopped, r.Started, r.LaterFault
		out.SuiteRev, out.Candidates, out.SaxRev = r.SuiteRev, r.Candidates, r.SaxRev
		out.AgentUSD, out.JudgeUSD, out.JudgeUnpr = r.AgentUSD, r.JudgeUSD, r.JudgeUnpriced
		out.CostUSD = out.AgentUSD + out.JudgeUSD
		out.Unpriced = r.AgentSpendUnknown()
		out.Estimated = r.SpendEstimated()
		for _, p := range r.CustomPrices {
			out.CustomPrices = append(out.CustomPrices, p.Model)
		}
		out.Keyless = r.Keyless != nil
		for _, t := range r.Turns {
			if u := t.Usage; u != nil {
				out.Tokens.Add(llm.Tokens{Input: int(u.Input), Cached: int(u.Cached), CacheWrite: int(u.CacheWrite), Output: int(u.Output),
					Reasoning: int(u.Reasoning)})
				out.HasTokens = true
			}
		}
	}
	if v != nil && err == nil {
		if r != nil && out.Incomplete != "" && verdict.CutAfterPass(r.Stopped, r.Incomplete, r.Unobserved, v) {
			out.Incomplete, out.CutAfterPass = "", true // decided on what was recorded before the cut
		}
		if r != nil && out.Incomplete != "" && verdict.RequestCapDecides(runfiles.Facts(r), v) {
			out.Incomplete = "" // a fail: the agent passed its request cap, then an agent limit stopped it
		}
		if out.Incomplete == "" {
			out.Incomplete = v.Incomplete // a verdict that decided nothing: incomplete, out of pass rates
		}
		sv := *v
		sv.Faults = slices.Clone(v.Faults)
		verdict.Settle(&sv, runfiles.Facts(r))
		out.State, out.StateWhy, out.Faults = sv.State, sv.StateWhy, sv.Faults
		if f, ok := verdict.SettledVoid(*v, runfiles.Facts(r)); ok {
			out.VoidKind = cmp.Or(f.Subkind, "void")
		}
		out.Ready = runfiles.ReadyWords(sv.ReadyUpToAuth)
		out.Passed = sv.State == verdict.StatePass && out.Incomplete == ""
		out.ChecksPassed = v.Passed() && v.RequestCap == "" && out.Incomplete == "" // a run past its request cap never passes, sax fix's arms included
		out.Assertions, out.Metrics = v.Assertions, v.Metrics
	}
	if dir != "" {
		if u, ok := llm.ReadUsage(dir); ok {
			out.Judge = u
		}
	}
	return out
}

// folderKey is a folder's identity across the folders given to one report: on the local disk its
// absolute path, symlinks resolved when they resolve; in another store its clean slash path.
func folderKey(st store.Store, d string) string {
	if st.Name() != "local" {
		return path.Clean(strings.TrimSuffix(d, "/"))
	}
	p, err := filepath.Abs(filepath.FromSlash(d))
	if err != nil {
		return filepath.Clean(filepath.FromSlash(d))
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// uniqueFolders is dirs without a folder given twice (by folderKey), first one kept.
func uniqueFolders(st store.Store, dirs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		if k := folderKey(st, d); !seen[k] {
			seen[k] = true
			out = append(out, d)
		}
	}
	return out
}

// loadRuns reads the run folders under dirs on the local disk (loadRunsFrom).
func loadRuns(dirs []string, labels map[string]map[string]string) ([]reportRun, []pickRun, error) {
	return loadRunsFrom(context.Background(), store.Local{}, dirs, labels)
}

// loadRunsFrom reads run folders from a store, through RunFiles and ReadFile: a folder with
// classification.json is a pick run, one with record.json a case run (its verdict.json beside
// it). Neither is read below a run folder, and a run under two of the folders given (one inside
// the other, or the same folder twice) is read once. labels are the cases' labels by ID. Runs come
// in the order a walk of the folders would find them.
func loadRunsFrom(ctx context.Context, st store.Store, dirs []string, labels map[string]map[string]string) ([]reportRun, []pickRun, error) {
	runs, picks, _, err := loadAllFrom(ctx, st, dirs, labels, false)
	return runs, picks, err
}

// loadAllFrom is loadRunsFrom and, with web, what each agent pick run's record shows of the web,
// by its Dir (the pick report's evidence).
func loadAllFrom(ctx context.Context, st store.Store, dirs []string, labels map[string]map[string]string, web bool) ([]reportRun, []pickRun, map[string]*pickWeb, error) {
	var runs []reportRun
	var picks []pickRun
	webs := map[string]*pickWeb{}
	local := st.Name() == "local"
	read := map[string]bool{} // the runs read, by folderKey, across every folder given
	for _, root := range uniqueFolders(st, dirs) {
		files, err := st.RunFiles(ctx, root)
		if err != nil {
			return nil, nil, nil, err
		}
		has := map[string]map[string]bool{} // folder → the run files it holds
		for _, f := range files {
			dir, name := path.Dir(f), path.Base(f) // "." for a run at the folder given
			if name == "classification.json" || name == "record.json" {
				if has[dir] == nil {
					has[dir] = map[string]bool{}
				}
				has[dir][name] = true
			}
		}
		var folders []string
		for d := range has {
			folders = append(folders, d)
		}
		sort.Slice(folders, func(i, j int) bool { return walkLess(folders[i], folders[j]) })
		// RunFiles lists committed runs only, none below another: a run is skipped only when an
		// earlier folder given (overlapping this one) already read it.
		for _, d := range folders {
			k := folderKey(st, d)
			if read[k] {
				continue
			}
			read[k] = true
			shown := d
			if local {
				shown = filepath.FromSlash(d)
			}
			if has[d]["classification.json"] {
				b, err := st.ReadFile(ctx, d, "classification.json")
				if err != nil {
					return nil, nil, nil, err
				}
				var pr pickRun
				if err := verdict.CheckFile(filepath.Join(shown, "classification.json"), b); err != nil {
					return nil, nil, nil, err
				}
				if err := json.Unmarshal(b, &pr); err != nil {
					return nil, nil, nil, fmt.Errorf("%s: %w", filepath.Join(shown, "classification.json"), err)
				}
				pr.Dir = shown
				if web && has[d]["record.json"] {
					if w := webFromRecord(&pr, func() ([]byte, error) { return st.ReadFile(ctx, d, "record.json") }); w != nil {
						webs[pr.Dir] = w
					}
				}
				picks = append(picks, pr)
				continue
			}
			b, err := st.ReadFile(ctx, d, "record.json")
			if err != nil {
				return nil, nil, nil, err
			}
			var r rec.Record
			if err := verdict.CheckFile(filepath.Join(shown, "record.json"), b); err != nil {
				return nil, nil, nil, err
			}
			if err := json.Unmarshal(b, &r); err != nil {
				return nil, nil, nil, fmt.Errorf("%s: %w", filepath.Join(shown, "record.json"), err)
			}
			var v *verdict.Run
			var verr error
			if vb, err := st.ReadFile(ctx, d, "verdict.json"); err == nil {
				var vr verdict.Run
				if err := verdict.CheckFile(filepath.Join(shown, "verdict.json"), vb); err != nil {
					return nil, nil, nil, err
				}
				if err := json.Unmarshal(vb, &vr); err != nil {
					return nil, nil, nil, fmt.Errorf("%s: %w", filepath.Join(shown, "verdict.json"), err)
				}
				v = &vr
			} else if errors.Is(err, store.ErrNotFound) {
				if r.Incomplete == "" {
					verr = fmt.Errorf("no verdict.json")
				} // else an incomplete run that wasn't judged: counted incomplete, with its own reason
			} else {
				verr = fmt.Errorf("verdict.json: %w", err)
			}
			rr := newReportRun("", labels[r.Case], v, &r, verr)
			rr.Dir = shown
			if jb, err := st.ReadFile(ctx, d, llm.JudgmentsFileName); err == nil {
				if u, ok := llm.ParseUsage(jb); ok {
					rr.Judge = u
				}
			}
			runs = append(runs, rr)
		}
	}
	return runs, picks, webs, nil
}

// walkLess orders slash paths as a walk of their folders finds them: component by component.
func walkLess(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] != bs[i] {
			return as[i] < bs[i]
		}
	}
	return len(as) < len(bs)
}

// UsageUSD prices a judge's (or classifier's) usage by each model's price in prices, its ByModel
// keys being "provider/model". unpriced names the models the table lacks, whose spend isn't in usd.
// A model's calls are priced at its long-prompt rates when its largest call (MaxInput, else the
// sum) was over the tier's threshold.
func UsageUSD(u llm.Usage, prices map[string]price.Price) (usd float64, unpriced string) {
	var missing []string
	keys := make([]string, 0, len(u.ByModel))
	for k := range u.ByModel {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		m := u.ByModel[k]
		_, model, ok := strings.Cut(k, "/")
		if !ok {
			model = k
		}
		p, ok := prices[model]
		if !ok {
			missing = append(missing, model)
			continue
		}
		usd += p.Cost(price.Tokens{Input: int64(m.InputTokens), Cached: int64(m.CachedTokens), CacheWrite: int64(m.CacheWriteTokens),
			Output: int64(m.OutputTokens), Largest: int64(m.MaxInput)})
	}
	return usd, strings.Join(missing, ", ")
}
