package measure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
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
	Dir        string
	Case       string
	Harness    string
	Model      string
	Wording    string
	SuiteRev   *rec.SuiteRev
	SaxRev     string // the revision of sax the run was made with: "" before sax recorded it
	Started    time.Time
	Labels     map[string]string
	Error      string // the run couldn't be made (the run's error)
	Incomplete string
	Stopped    string
	Passed     bool
	CostUSD    float64 // the agent's and the judge's
	AgentUSD   float64
	JudgeUSD   float64
	Unpriced   bool   // the agent's cost is unknown (record.AgentUnpriced: no price, or a turn that didn't report it)
	JudgeUnpr  string // a judge model with no price: its spend isn't in JudgeUSD
	Assertions []verdict.Assertion
	Metrics    []verdict.Metric
	Tokens     llm.Tokens
	HasTokens  bool
	Judge      llm.Usage
	// Candidates are the candidate inputs the run was made with (none: the live surface).
	Candidates []rec.Candidate
}

// turnTokensNote reads the tokens a harness that reports tokens (Codex, agy) notes for each turn.
var turnTokensNote = regexp.MustCompile(`^(?:codex|agy|chat) turn .*: (\d+) input \((\d+) cached\), (\d+) output \((\d+) reasoning\) tokens$`)

// newReportRun reads a finished run: its verdict, record and the error, if it couldn't be made.
func newReportRun(dir string, labels map[string]string, v *verdict.Run, r *rec.Record, err error) reportRun {
	out := reportRun{Dir: dir, Labels: labels}
	if err != nil {
		out.Error = err.Error()
	}
	if r != nil {
		out.Case, out.Harness, out.Model, out.Wording = r.Case, r.Harness.Name, r.Harness.Model, r.Wording
		out.Incomplete, out.Stopped, out.Started = r.Incomplete, r.Stopped, r.Started
		out.SuiteRev, out.Candidates, out.SaxRev = r.SuiteRev, r.Candidates, r.SaxRev
		out.AgentUSD, out.JudgeUSD, out.JudgeUnpr = splitCost(r)
		out.CostUSD = out.AgentUSD + out.JudgeUSD
		out.Unpriced = r.AgentUnpriced != "" // the record's own word, whatever the notes say
	}
	if r != nil {
		// Turn.Usage is the record's own; a record from before it has the tokens in the notes.
		for _, t := range r.Turns {
			if u := t.Usage; u != nil {
				out.Tokens.Add(llm.Tokens{Input: int(u.Input), Cached: int(u.Cached), Output: int(u.Output), Reasoning: int(u.Reasoning)})
				out.HasTokens = true
			}
		}
	}
	structured := out.HasTokens
	if v != nil && err == nil {
		if out.Incomplete == "" {
			out.Incomplete = v.Incomplete // a verdict that decided nothing: incomplete, out of pass rates
		}
		out.Passed = v.Passed() && out.Incomplete == ""
		out.Assertions, out.Metrics = v.Assertions, v.Metrics
		for _, n := range v.Notes {
			if m := turnTokensNote.FindStringSubmatch(n); m != nil && !structured {
				a, _ := strconv.Atoi(m[1])
				b, _ := strconv.Atoi(m[2])
				c, _ := strconv.Atoi(m[3])
				d, _ := strconv.Atoi(m[4])
				out.Tokens.Add(llm.Tokens{Input: a, Cached: b, Output: c, Reasoning: d})
				out.HasTokens = true
			}
			if strings.HasPrefix(n, "no price for model ") {
				out.Unpriced = true // a record from before AgentUnpriced says it only in its notes
			}
		}
	}
	if dir != "" {
		if u, ok := llm.ReadUsage(dir); ok {
			out.Judge = u
		}
	}
	return out
}

// splitCost is a record's agent and judge spend: a record from before AgentUSD has its CostUSD
// as the agent's.
func splitCost(r *rec.Record) (agent, judge float64, unpriced string) {
	return agentSpend(r.AgentUSD, r.JudgeUSD, r.CostUSD), r.JudgeUSD, r.JudgeUnpriced
}

// agentSpend is the agent's spend of a file that splits its cost into agent and judge (a record,
// a classification, a fix): a file from before the split has neither, and its cost is the
// agent's alone.
func agentSpend(agent, judge, cost float64) float64 {
	if agent == 0 && judge == 0 {
		return cost
	}
	return agent
}

// loadRuns reads the run folders under dirs on the local disk (loadRunsFrom).
func loadRuns(dirs []string, labels map[string]map[string]string) ([]reportRun, []pickRun, error) {
	return loadRunsFrom(context.Background(), store.Local{}, dirs, labels)
}

// loadRunsFrom reads run folders from a store, through List and ReadFile: a folder with
// classification.json is a pick run, one with record.json a case run (its verdict.json beside
// it). Neither is read below a run folder. labels are the cases' labels by ID. Runs come in the
// order a walk of the folders would find them.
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
	for _, root := range dirs {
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
		var taken []string
		for _, d := range folders {
			below := false
			for _, t := range taken {
				below = below || strings.HasPrefix(d, t+"/")
			}
			if below {
				continue
			}
			taken = append(taken, d)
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
				if err := verdict.CheckFile(filepath.Join(shown, "classification.json"), b, true); err != nil {
					return nil, nil, nil, err
				}
				if err := json.Unmarshal(b, &pr); err != nil {
					return nil, nil, nil, fmt.Errorf("%s: %w", filepath.Join(shown, "classification.json"), err)
				}
				pr.Dir = shown
				if has[d]["record.json"] {
					if w := backfillFromRecord(&pr, func() ([]byte, error) { return st.ReadFile(ctx, d, "record.json") }, web); w != nil {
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
			if err := verdict.CheckFile(filepath.Join(shown, "record.json"), b, true); err != nil {
				return nil, nil, nil, err
			}
			if err := json.Unmarshal(b, &r); err != nil {
				return nil, nil, nil, fmt.Errorf("%s: %w", filepath.Join(shown, "record.json"), err)
			}
			var v *verdict.Run
			var verr error
			if vb, err := st.ReadFile(ctx, d, "verdict.json"); err == nil {
				var vr verdict.Run
				if err := verdict.CheckFile(filepath.Join(shown, "verdict.json"), vb, true); err != nil {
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
		usd += p.Cost(price.Tokens{Input: int64(m.InputTokens), Cached: int64(m.CachedTokens), Output: int64(m.OutputTokens)})
	}
	return usd, strings.Join(missing, ", ")
}
