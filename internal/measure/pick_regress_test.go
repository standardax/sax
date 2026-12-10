//go:build pickregress

package measure

// A live regression check of the pick classifier: it classifies saved answers again (no agent
// runs) with the current rules, and compares the picks with the saved ones, cell by cell. It
// reads the saved classification.json files and writes only under -regress-out. The classifier is
// a model call: its key comes from -regress-key-env, and the run stops before passing -regress-cap
// dollars. Run it by hand:
//
//	go test -tags pickregress -run TestPickRegress -v -timeout 60m ./internal/measure \
//	  -args -regress-config cfg.json -regress-out out -regress-prices ../price/default.json

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
)

var (
	regressConfig = flag.String("regress-config", "", "a JSON list of {name, roots, product, studies}")
	regressOut    = flag.String("regress-out", "", "where the new classifications and the summary go")
	regressPrices = flag.String("regress-prices", "", "a price table with the classifier's model")
	regressModel  = flag.String("regress-model", "claude-opus-5-5", "the classifier's model")
	regressKeyEnv = flag.String("regress-key-env", "ANTHROPIC_API_KEY", "the classifier's key variable")
	regressCap    = flag.Float64("regress-cap", 3, "the most the classifier may spend, in USD")
	regressPar    = flag.Int("regress-parallel", 6, "classifications at once")
)

type regressSet struct {
	Name    string
	Roots   []string
	Product Product
	Studies []Study
}

type regressRun struct {
	set, rel string
	old      pickRun
	new      *pickRun
	skipped  string
}

func TestPickRegress(t *testing.T) {
	if *regressConfig == "" || *regressOut == "" {
		t.Skip("-regress-config and -regress-out not set")
	}
	var sets []regressSet
	b, err := os.ReadFile(*regressConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &sets); err != nil {
		t.Fatal(err)
	}
	prices, err := price.Load(*regressPrices)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := prices[*regressModel]
	if !ok {
		t.Fatalf("no price for %s", *regressModel)
	}
	tm, err := llm.NewText(llm.Config{Provider: llm.Anthropic, Model: *regressModel, KeyRef: *regressKeyEnv})
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.CheckAuth(); err != nil {
		t.Fatal(err)
	}
	classify := textClassifier(context.Background(), tm)

	var runs []*regressRun
	studyOf := map[string]map[string]Study{}
	for _, s := range sets {
		studyOf[s.Name] = map[string]Study{}
		for _, st := range s.Studies {
			studyOf[s.Name][st.ID] = st
		}
		for _, root := range s.Roots {
			err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() || d.Name() != "classification.json" {
					return err
				}
				var pr pickRun
				bs, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(bs, &pr); err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
				rel, _ := filepath.Rel(root, path)
				runs = append(runs, &regressRun{set: s.Name, rel: filepath.Join(s.Name, filepath.Base(root), rel), old: pr})
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	var mu sync.Mutex
	spent, reserved := 0.0, 0.0
	var wg sync.WaitGroup
	work := make(chan *regressRun)
	for w := 0; w < *regressPar; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range work {
				if r.old.Incomplete != "" || strings.TrimSpace(r.old.Answer) == "" {
					r.skipped = "no answer"
					continue
				}
				st, ok := studyOf[r.set][r.old.Study]
				if !ok {
					r.skipped = "no study " + r.old.Study
					continue
				}
				prod := sets[0].Product
				for _, s := range sets {
					if s.Name == r.set {
						prod = s.Product
					}
				}
				// Reserve the most two calls could cost before making them.
				est := 2 * p.Cost(price.Tokens{Input: int64((len(pickSystem)+len(r.old.Text)+len(r.old.Answer))/3 + 2000), Output: 1024})
				mu.Lock()
				if spent+reserved+est > *regressCap {
					mu.Unlock()
					r.skipped = "the spend cap"
					continue
				}
				reserved += est
				mu.Unlock()
				nr := pickRun{Study: r.old.Study, Segment: r.old.Segment, Prompt: r.old.Prompt, Harness: r.old.Harness,
					Model: r.old.Model, Mode: r.old.Mode, Run: r.old.Run, WebSearch: r.old.WebSearch, Text: r.old.Text, Answer: r.old.Answer}
				classifyAnswer(&nr, st, prod, classify)
				cost := p.Cost(price.Tokens{Input: int64(nr.JudgeUsage.InputTokens), Output: int64(nr.JudgeUsage.OutputTokens)})
				mu.Lock()
				reserved -= est
				spent += cost
				mu.Unlock()
				r.new = &nr
				out := filepath.Join(*regressOut, r.rel)
				if err := os.MkdirAll(filepath.Dir(out), 0o755); err == nil {
					_ = writeJSON(out, nr)
				}
			}
		}()
	}
	for _, r := range runs {
		work <- r
	}
	close(work)
	wg.Wait()

	var sb strings.Builder
	fmt.Fprintf(&sb, "classifier %s; %d saved runs; spent $%.2f of $%.2f\n\n", *regressModel, len(runs), spent, *regressCap)
	type cell struct {
		key      string
		old, new map[string]int
		n        int
	}
	cells := map[string]*cell{}
	var keys []string
	pickName := func(pr pickRun) string {
		if !pr.Classified {
			return "(not classified)"
		}
		if pr.Picked == "" {
			if pr.NotProductPick != "" {
				return "(none; picked " + pr.NotProductPick + ", not a product)"
			}
			return "(none)"
		}
		return pr.Picked
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].rel < runs[j].rel })
	var changed []string
	skipped := 0
	for _, r := range runs {
		if r.new == nil {
			skipped++
			fmt.Fprintf(&sb, "skipped %s: %s\n", r.rel, r.skipped)
			continue
		}
		k := fmt.Sprintf("%s %s/%s %s %s", r.set, r.old.Study, r.old.Prompt, r.old.Harness, r.old.Mode)
		c := cells[k]
		if c == nil {
			c = &cell{key: k, old: map[string]int{}, new: map[string]int{}}
			cells[k] = c
			keys = append(keys, k)
		}
		c.n++
		o, n := pickName(r.old), pickName(*r.new)
		c.old[o]++
		c.new[n]++
		if o != n {
			changed = append(changed, fmt.Sprintf("- %s: %s -> %s", r.rel, o, n))
		}
	}
	counts := func(m map[string]int) string {
		var ks []string
		for k := range m {
			ks = append(ks, k)
		}
		sort.Slice(ks, func(i, j int) bool {
			if m[ks[i]] != m[ks[j]] {
				return m[ks[i]] > m[ks[j]]
			}
			return ks[i] < ks[j]
		})
		var out []string
		for _, k := range ks {
			out = append(out, fmt.Sprintf("%s %d", k, m[k]))
		}
		return strings.Join(out, ", ")
	}
	sort.Strings(keys)
	fmt.Fprintf(&sb, "\n## Picks per cell (old | new)\n\n")
	for _, k := range keys {
		c := cells[k]
		mark := ""
		if counts(c.old) != counts(c.new) {
			mark = "  CHANGED"
		}
		fmt.Fprintf(&sb, "%s (%d): %s | %s%s\n", k, c.n, counts(c.old), counts(c.new), mark)
	}
	fmt.Fprintf(&sb, "\n## Changed runs (%d)\n\n%s\n", len(changed), strings.Join(changed, "\n"))
	// What the new rules set aside: non-products and absent mentions.
	fmt.Fprintf(&sb, "\n## Set aside by the new rules\n\n")
	for _, r := range runs {
		if r.new == nil || (len(r.new.NotProducts) == 0 && len(r.new.Absent) == 0) {
			continue
		}
		var np []string
		for _, n := range r.new.NotProducts {
			np = append(np, n.Name+" ("+n.Kind+")")
		}
		fmt.Fprintf(&sb, "- %s: not products [%s]; absent [%s]\n", r.rel, strings.Join(np, ", "), strings.Join(r.new.Absent, ", "))
	}
	if err := os.MkdirAll(*regressOut, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*regressOut, "summary.txt"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + sb.String())
	if skipped > 0 {
		t.Logf("%d runs skipped", skipped)
	}
}
