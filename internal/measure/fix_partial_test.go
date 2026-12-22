package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// fixOnDisk is what a fix folder holds at a moment: fix.partial.json decoded (nil without one)
// and its bytes, and whether fix.json is there.
type fixOnDisk struct {
	partial *FixOutput
	raw     []byte
	final   bool
}

func readFixOnDisk(t *testing.T, dir string) fixOnDisk {
	t.Helper()
	var d fixOnDisk
	if _, err := os.Stat(filepath.Join(dir, fixFile)); err == nil {
		d.final = true
	}
	b, err := os.ReadFile(filepath.Join(dir, fixPartialFile))
	if errors.Is(err, os.ErrNotExist) {
		return d
	}
	// Errorf, never Fatal: a fake runner calls it from a pair's run goroutines.
	if err != nil {
		t.Error(err)
		return d
	}
	d.raw = b
	d.partial = &FixOutput{}
	if err := json.Unmarshal(b, d.partial); err != nil {
		t.Errorf("%s: %v", fixPartialFile, err)
		d.partial = nil
	}
	return d
}

// counted is the pairs whose candidate ran (unpaired ones aside).
func counted(out FixOutput) int {
	n := 0
	for _, p := range out.Pairs {
		if p.Outcome != "unpaired" {
			n++
		}
	}
	return n
}

// fix.partial.json is saved after the recording run and after every pair (every run, when a pair's
// runs are made one at a time), with the pairs so far, a run whose partner hasn't run listed as
// unpaired: what a fix killed before its next run leaves. fix.json is written only at the end, and
// fix.partial.json removed then.
func TestFixSavesPartial(t *testing.T) {
	cfg := fixCfg(t, 4)
	var mu sync.Mutex
	seen := map[string]fixOnDisk{}
	f := &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" || q.Index == 2 }, cost: 0.25}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		d := readFixOnDisk(t, cfg.Dir)
		mu.Lock()
		seen[q.Arm+"/"+strconv.Itoa(q.Index)] = d
		mu.Unlock()
		return f.run(ctx, q)
	}
	var w bytes.Buffer
	out, err := Fix(context.Background(), &w, cfg, run)
	if err != nil {
		t.Fatal(err)
	}
	if d := seen["record/0"]; d.partial != nil || d.final {
		t.Errorf("before the recording run: %+v", d)
	}
	for k := 0; k < 4; k++ {
		// Killed as pair k starts (both its runs at once): k pairs, and no fix.json.
		for _, arm := range []string{"baseline", "candidate"} {
			d := seen[arm+"/"+strconv.Itoa(k)]
			if d.final || d.partial == nil {
				t.Fatalf("before %s %d: fix.json %v, partial %v", arm, k, d.final, d.partial != nil)
			}
			p := *d.partial
			if !p.Partial || len(p.Pairs) != k || counted(p) != k || p.Record == nil || p.Stopped != "" || p.Direction != "not_settled" ||
				p.PairsRan != PairsTogether {
				t.Errorf("before %s %d: %+v", arm, k, p)
			}
			if p.Baseline.Pass.N != k || p.Cand.Pass.N != k || p.SchemaVersion != verdict.SchemaVersion {
				t.Errorf("before %s %d: arms %+v %+v", arm, k, p.Baseline.Pass, p.Cand.Pass)
			}
			wins := 0
			for i := 0; i < k; i++ {
				if i != 2 {
					wins++
				}
				if p.Pairs[i].Ran != RanTogether {
					t.Errorf("pair %d ran %q", i, p.Pairs[i].Ran)
				}
			}
			if p.Wins != wins || p.Losses != 0 || p.EValue != PairedEValue(wins, 0) {
				t.Errorf("before %s %d: %d wins, %d losses, e-value %v", arm, k, p.Wins, p.Losses, p.EValue)
			}
		}
	}
	end := readFixOnDisk(t, cfg.Dir)
	if !end.final || end.partial != nil {
		t.Fatalf("at the end: fix.json %v, partial %v", end.final, end.partial != nil)
	}
	b, err := os.ReadFile(filepath.Join(cfg.Dir, fixFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(`"partial"`)) || !bytes.Contains(b, []byte(`"direction": "not_settled"`)) {
		t.Errorf("fix.json:\n%s", b)
	}
	if out.Partial || out.Direction != "not_settled" || len(out.Pairs) != 4 {
		t.Errorf("%+v", out)
	}
	if strings.Contains(w.String(), fixPartialFile) {
		t.Errorf("fix said something of %s:\n%s", fixPartialFile, w.String())
	}

	// One at a time (the case's runs never overlap), your change first in every pair: killed as
	// live k starts, your change's run k is listed, unpaired and out of the rates.
	cfg = fixCfg(t, 3)
	cfg.Case.Serial = "the case names Exclusive resources"
	cfg.changeFirst = func(int) bool { return true }
	seen = map[string]fixOnDisk{}
	f = &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" }, cost: 0.25}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, run); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(f.order, " "), "record/0 candidate/0 baseline/0 candidate/1 baseline/1 candidate/2 baseline/2"; got != want {
		t.Fatalf("order %s", got)
	}
	for k := 0; k < 3; k++ {
		c := seen["baseline/"+strconv.Itoa(k)].partial
		if c == nil || len(c.Pairs) != k+1 || counted(*c) != k || c.Baseline.Pass.N != k || c.PairsRan != PairsOneAtATime {
			t.Fatalf("before live %d: %+v", k, c)
		}
		if u := c.Pairs[k]; u.Outcome != "unpaired" || u.I != k || u.Ran != RanChangeFirst || u.Baseline.Dir != "" || u.Candidate.Dir == "" {
			t.Errorf("before live %d: pair %+v", k, u)
		}
	}
}

// A fix whose e-value settles saves the stop in fix.partial.json with the pair that settled it; a
// cap that stops it, or an interruption, still ends with fix.json and no partial file (hosted
// reads a cell's fix.json as finished, a cap's stop included).
func TestFixPartialStops(t *testing.T) {
	cfg := fixCfg(t, 20)
	var mu sync.Mutex // a pair's two runs are made at once
	var last fixOnDisk
	f := &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" }}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		d := readFixOnDisk(t, cfg.Dir)
		mu.Lock()
		last = d
		mu.Unlock()
		return f.run(ctx, q)
	}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, run); err != nil {
		t.Fatal(err)
	}
	// The last runs started were pair 7's: 7 pairs saved, the 8th settled it after.
	if p := last.partial; p == nil || counted(*p) != 7 || p.Stopped != "" {
		t.Errorf("before the last run: %+v", p)
	}
	if d := readFixOnDisk(t, cfg.Dir); !d.final || d.partial != nil {
		t.Errorf("at the end: %+v", d)
	}

	// The budget stops it after one pair: fix.json, and no partial file.
	cfg = fixCfg(t, 20)
	cfg.Budget = 2
	f = &fixFake{pass: func(RunReq) bool { return true }, cost: 0.6}
	out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run)
	var rf *RunFailed
	if !errors.As(err, &rf) || len(out.Pairs) != 1 {
		t.Fatalf("%v %+v", err, out.Pairs)
	}
	if d := readFixOnDisk(t, cfg.Dir); !d.final || d.partial != nil {
		t.Errorf("a cap's stop: %+v", d)
	}

	// Interrupted (ctx canceled) as candidate 2 runs: fix.json says so, and no partial file.
	cfg = fixCfg(t, 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f = &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" }}
	run = func(c context.Context, q RunReq) (Result, error) {
		if q.Arm == "candidate" && q.Index == 2 {
			d := readFixOnDisk(t, cfg.Dir)
			mu.Lock()
			last = d
			mu.Unlock()
			cancel()
		}
		return f.run(c, q)
	}
	out, err = Fix(ctx, &bytes.Buffer{}, cfg, run)
	if !errors.As(err, &rf) || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("an interruption: %v, want a RunFailed", err)
	}
	if p := last.partial; p == nil || counted(*p) != 2 || last.final {
		t.Errorf("as candidate 2 ran: %+v", last)
	}
	if out.Stopped != "interrupted" || len(out.Pairs) != 3 || out.Direction != "not_settled" {
		t.Errorf("%q %d pairs %q", out.Stopped, len(out.Pairs), out.Direction)
	}
	if d := readFixOnDisk(t, cfg.Dir); !d.final || d.partial != nil {
		t.Errorf("an interruption: %+v", d)
	}
}

// A folder holding fix.partial.json and no fix.json is reported from it, marked partial with the
// pairs finished, never as its runs pooled in one checklist; -json prints it as it is. With
// fix.json beside it (a fix that couldn't remove it), fix.json is read.
func TestReportPartialFixFolder(t *testing.T) {
	cfg := fixCfg(t, 4)
	cfg.Case.Serial = "the case names Exclusive resources" // one run at a time, live first
	cfg.changeFirst = func(int) bool { return false }
	var snap []byte
	f := &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" }}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		if q.Arm == "candidate" && q.Index == 1 {
			snap = readFixOnDisk(t, cfg.Dir).raw // one pair, and baseline 1 unpaired
		}
		return f.run(ctx, q)
	}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, run); err != nil {
		t.Fatal(err)
	}
	if snap == nil {
		t.Fatal("no fix.partial.json as candidate 1 ran")
	}
	dir := filepath.Join(t.TempDir(), "fix-p")
	for _, r := range []string{"record/0", "baseline/0", "candidate/0", "baseline/1"} {
		writeFailRun(t, filepath.Join(dir, r), rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "claude-code"}}, &verdict.Run{})
	}
	if err := os.WriteFile(filepath.Join(dir, fixPartialFile), snap, 0o600); err != nil {
		t.Fatal(err)
	}
	report := func(o ReportOptions, dirs ...string) (string, error) {
		var b bytes.Buffer
		err := RunReportFrom(t.Context(), &b, Suite{}, store.Local{}, dirs, o)
		return b.String(), err
	}
	out, err := report(ReportOptions{GroupBy: "case"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"fix use/quote on Claude Code (m)\n",
		"Partial: fix.partial.json, saved as the runs finished: 1 pair of up to 4 finished; no fix.json",
		"2 pairs: 0 tied, 1 candidate only, 0 baseline only", "0 dropped, 1 unpaired", "stopped:\n  not yet",
		"Difference: Passed 0/1 → 1/1"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "runs per harness") || strings.Contains(out, "FAILED") {
		t.Errorf("the arms read as one set of runs:\n%s", out)
	}
	js, err := report(ReportOptions{JSON: true}, dir)
	if err != nil || js != string(snap)+"\n" && js != string(snap) || !strings.Contains(js, `"partial": true`) {
		t.Errorf("-json: %v\n%s", err, js)
	}
	// fix.json wins over a partial file beside it.
	if err := os.WriteFile(filepath.Join(dir, fixFile), []byte(fixJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := report(ReportOptions{GroupBy: "case"}, dir); err != nil || strings.Contains(out, "Partial") || !strings.HasPrefix(out, "fix use/x on Codex") {
		t.Errorf("fix.json beside a partial file: %v\n%s", err, out)
	}

	// A fix's recording run with neither file (stopped before its first run ended, or from before
	// fix.partial.json) is refused, not reported as one run.
	recOnly := filepath.Join(t.TempDir(), "fix-r")
	writeFailRun(t, filepath.Join(recOnly, "record", "0"), rec.Record{Case: "use/x", Harness: rec.Harness{Name: "codex"}}, &verdict.Run{})
	if _, err := report(ReportOptions{}, recOnly); err == nil || !strings.Contains(err.Error(), "holds a fix's recording run but no fix.json or fix.partial.json") {
		t.Errorf("a recording run alone: %v", err)
	}
	if _, err := report(ReportOptions{}, filepath.Dir(recOnly)); err == nil || !strings.Contains(err.Error(), "holds a fix folder, "+recOnly) {
		t.Errorf("a recording run's fix inside a folder: %v", err)
	}
	// The recording run itself is reported, as the refusal says: report <fix>/record and
	// report <fix>/record/0, in a fix folder with or without its files.
	for _, d := range []string{filepath.Join(recOnly, "record"), filepath.Join(recOnly, "record", "0"), filepath.Join(dir, "record")} {
		if out, err := report(ReportOptions{}, d); err != nil || !strings.Contains(out, "use/") {
			t.Errorf("report %s: %v\n%s", d, err, out)
		}
	}
	if got := fixRecordLayout("/data/record/0/runs", []string{"/data/record/0/runs/a/record.json"}); got != "" {
		t.Errorf("a record/0 above the folder given: %q", got)
	}
	if got := fixRecordLayout("/runs", []string{"runs/f/record/0/record.json"}); got != "/runs/f" {
		t.Errorf("a store's names without the leading slash: %q", got)
	}
	// fix refuses a folder holding a partial file.
	cfg = fixCfg(t, 2)
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Dir, fixPartialFile), snap, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err == nil || !strings.Contains(err.Error(), "already holds a fix ("+fixPartialFile+")") {
		t.Errorf("a folder with a partial file: %v", err)
	}
}

// direction: better or worse once the e-value settles, by the wins against the losses; not settled
// before; not testable whenever the pages reached no counted run of a pages-only candidate.
func TestFixDirection(t *testing.T) {
	cfg := fixCfg(t, 20)
	f := &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" }}
	if out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err != nil || out.Direction != "better" || !out.Early {
		t.Errorf("wins: %v %q", err, out.Direction)
	}
	cfg = fixCfg(t, 20)
	f = &fixFake{pass: func(q RunReq) bool { return q.Arm == "baseline" }}
	if out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err != nil || out.Direction != "worse" || out.Losses <= out.Wins {
		t.Errorf("losses: %v %q", err, out.Direction)
	}
	b, err := os.ReadFile(filepath.Join(cfg.Dir, fixFile))
	if err != nil || !bytes.Contains(b, []byte(`"direction": "worse"`)) {
		t.Errorf("fix.json: %v\n%s", err, b)
	}
	cfg = fixCfg(t, 3)
	f = &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" }}
	if out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err != nil || out.Direction != "not_settled" || out.Wins != 3 {
		t.Errorf("3 wins, not settled: %v %q", err, out.Direction)
	}

	notTestable := &FixPagesReach{Hosts: []string{"docs.acme.example"}, Runs: 8, NotTestable: "no candidate run fetched a candidate page"}
	for _, c := range []struct {
		name string
		out  FixOutput
		want string
	}{
		{"settled better", FixOutput{Wins: 8, EValue: PairedEValue(8, 0)}, "better"},
		{"settled worse", FixOutput{Losses: 8, EValue: PairedEValue(0, 8)}, "worse"},
		{"not yet", FixOutput{Wins: 7, EValue: PairedEValue(7, 0)}, "not_settled"},
		{"none", FixOutput{EValue: 1}, "not_settled"},
		{"not testable, settled", FixOutput{Wins: 8, EValue: PairedEValue(8, 0), Pages: notTestable}, "not_testable"},
		{"not testable", FixOutput{EValue: 1, Pages: notTestable}, "not_testable"},
		{"pages fetched", FixOutput{Wins: 8, EValue: PairedEValue(8, 0), Pages: &FixPagesReach{Runs: 8, Fetched: 3}}, "better"},
		{"pages beside a shim", FixOutput{Wins: 8, EValue: PairedEValue(8, 0), Pages: &FixPagesReach{Runs: 8, Note: "the other inputs only"}}, "better"},
	} {
		if got := fixDirection(c.out); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// pagesReach's not testable, as fix decides it: pages only, none fetched.
	pr := pagesReach([]string{"docs.acme.example"}, true, "codex", []fixPair{{Outcome: "win"}, {Outcome: "tie"}})
	if got := fixDirection(FixOutput{Wins: 8, EValue: 30, Pages: pr}); got != "not_testable" {
		t.Errorf("pagesReach's not testable: %q (%+v)", got, pr)
	}
}
