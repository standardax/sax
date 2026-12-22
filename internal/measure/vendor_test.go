package measure

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// vendorRun stands in for sax run: each run spends vendor on the product and records what it
// was given.
type vendorRun struct {
	mu        sync.Mutex
	vendor    float64
	uncounted int // responses priced by their content each run couldn't count
	reqs      []RunReq
}

func (f *vendorRun) run(ctx context.Context, q RunReq) (Result, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, q)
	f.mu.Unlock()
	v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "x", Applied: true, Holds: true, Pass: true}}}
	spent := f.vendor
	if q.Case == "free" { // a case without charges spends nothing on the product
		spent = 0
	}
	return Result{Verdict: v, Record: &rec.Record{Case: q.Case, Harness: rec.Harness{Name: q.Harness}, Wording: "w", VendorUSD: spent, VendorUncounted: f.uncounted}}, nil
}

// A case's vendor budget holds across invocations in one run folder: the ledger counts each run's
// vendor spend, a run gets what's left as its cap, and once it's spent the case's runs aren't
// started (stopped, in selection.json), while another case runs on. The suite's vendor budget
// caps them together.
func TestVendorBudgetAcrossRuns(t *testing.T) {
	s := Suite{Cases: []CaseMeta{{ID: "a", Charged: true, VendorUSD: 1}, {ID: "b", Charged: true}, {ID: "free"}}}
	dir := t.TempDir()
	f := &vendorRun{vendor: 0.4}
	var w bytes.Buffer
	ok := RunRepeats(context.Background(), &w, s, all(s), dir, Plan{N: 2, Harnesses: []string{"claude-code"}}, "", f.run)
	if !ok {
		t.Fatalf("first invocation:\n%s", w.String())
	}
	l, err := loadLedger(dir)
	if err != nil || l.Cases["a"] != 0.8 || l.Cases["b"] != 0.8 || l.TotalUSD < 1.5999 || l.TotalUSD > 1.6001 {
		t.Fatalf("ledger %+v %v", l, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, VendorLedgerFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("ledger file %v %v", fi, err)
	}
	for _, q := range f.reqs {
		switch q.Case {
		case "a":
			if !q.VendorSet || q.VendorLeft > 1 {
				t.Errorf("a's run %+v", q)
			}
		default:
			if q.VendorSet {
				t.Errorf("%s's run has a vendor cap: %+v", q.Case, q)
			}
		}
	}
	// Second invocation: a has $0.20 left, so one run, which spends $0.40 (the proxy stops a run
	// only at a charge), and then none.
	f.reqs = nil
	w.Reset()
	ok = RunRepeats(context.Background(), &w, s, all(s), dir, Plan{N: 2, Harnesses: []string{"claude-code"}}, "", f.run)
	var aRuns []RunReq
	for _, q := range f.reqs {
		if q.Case == "a" {
			aRuns = append(aRuns, q)
		}
	}
	if ok || len(aRuns) != 1 || aRuns[0].VendorLeft < 0.1999 || aRuns[0].VendorLeft > 0.2001 || len(f.reqs) != 5 {
		t.Fatalf("second invocation ok=%v, runs %+v\n%s", ok, f.reqs, w.String())
	}
	if !strings.Contains(w.String(), "NOT RUN  a claude-code: 1 runs (the case a's vendor budget is spent ($1.20 of $1.00))") {
		t.Errorf("output:\n%s", w.String())
	}
	b, _ := os.ReadFile(filepath.Join(dir, SelectionFileName))
	sf, err := ReadSelection(b)
	if err != nil || len(sf.Stopped) != 1 || sf.Stopped[0].Case != "a" || sf.Stopped[0].NotRun != 1 || !strings.Contains(sf.Stopped[0].Reason, "vendor budget") {
		t.Errorf("selection.json %+v %v", sf, err)
	}

	// The suite's vendor budget: $2 across both charged cases, $2.80 already spent.
	s.VendorBudget = 2
	f.reqs = nil
	w.Reset()
	RunRepeats(context.Background(), &w, s, all(s), dir, Plan{N: 1, Harnesses: []string{"claude-code"}}, "", f.run)
	ranFree := false
	for _, q := range f.reqs {
		if q.Case != "free" {
			t.Errorf("ran %s past the suite's vendor budget", q.Case)
		}
		ranFree = ranFree || q.Case == "free"
	}
	if !ranFree {
		t.Error("the suite's vendor budget stopped a case without charges")
	}
	if !strings.Contains(w.String(), "suite's vendor budget is spent") {
		t.Errorf("output:\n%s", w.String())
	}
}

// A selection reads and adds to the same ledger, and doesn't start a case whose vendor budget is
// spent; fix counts its runs there too, and its runs get what's left.
func TestVendorBudgetInSelectionsAndFix(t *testing.T) {
	s := Suite{Cases: []CaseMeta{{ID: "a", Charged: true, VendorUSD: 0.5}}}
	dir := t.TempDir()
	f := &vendorRun{vendor: 0.3}
	var w bytes.Buffer
	sel := Selection{}
	RunSelection(context.Background(), &w, s, sel, dir, "claude-code", "", f.run)
	RunSelection(context.Background(), &w, s, sel, dir, "claude-code", "", f.run)
	if ok := RunSelection(context.Background(), &w, s, sel, dir, "claude-code", "", f.run); ok || len(f.reqs) != 2 || !f.reqs[1].VendorSet || f.reqs[1].VendorLeft > 0.2001 {
		t.Fatalf("selections: ok=%v %+v\n%s", ok, f.reqs, w.String())
	}
	b, _ := os.ReadFile(filepath.Join(dir, SelectionFileName))
	if sf, _ := ReadSelection(b); len(sf.Skipped) != 1 || sf.Skipped[0].Kind != SkipBudget || !strings.Contains(sf.Skipped[0].Reason, "vendor budget is spent") {
		t.Errorf("selection.json %+v", sf)
	}

	cfg := fixCfg(t, 5)
	cfg.Case.Charged, cfg.Case.VendorUSD = true, 1
	ff := &vendorRun{vendor: 0.3}
	out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, ff.run)
	wantRunFailed(t, err) // a run that wasn't made or a cap's stop: exit 1, the output still written
	// $0.30 a run: the recording run and a pair ($0.90, each of its runs capped at half the $0.70
	// left); the $0.10 left is less than a pair spends on the product ($0.60 at what its runs
	// spent), so no pair starts that the budget would stop and drop.
	if len(ff.reqs) != 3 || !strings.Contains(out.Stopped, "vendor budget has $0.10 left, less than a pair of runs (baseline and candidate) is expected to spend on the product ($0.60") ||
		out.VendorUSD < 0.8999 || out.VendorUSD > 0.9001 {
		t.Errorf("fix: %d runs, stopped %q, vendor %v", len(ff.reqs), out.Stopped, out.VendorUSD)
	}
	if r := ff.reqs[1]; !r.VendorSet || r.VendorLeft < 0.3499 || r.VendorLeft > 0.3501 {
		t.Errorf("pair 0's vendor cap: %+v", r)
	}
	if l, _ := loadLedger(cfg.Dir); l.Cases["use/quote"] < 0.8999 {
		t.Errorf("fix's ledger %+v", l)
	}
}

// A ledger whose spends are negative, or whose cases add up to more than its total, is refused:
// it would make more of a budget look left than is.
func TestLedgerRefusesBadSpends(t *testing.T) {
	for _, body := range []string{`{"schema_version": 4, "vendor_usd": -5, "cases": {}}`, `{"schema_version": 4, "vendor_usd": 1, "cases": {"a": -2}}`, `{"schema_version": 4, "vendor_usd": 1, "cases": {"a": 2}}`} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, VendorLedgerFile), []byte(body), 0o600)
		if _, err := loadLedger(dir); err == nil {
			t.Errorf("%s: accepted", body)
		}
		var w bytes.Buffer
		s := Suite{Cases: []CaseMeta{{ID: "a", Charged: true, VendorUSD: 1}}}
		if RunRepeats(context.Background(), &w, s, all(s), dir, Plan{N: 1, Harnesses: []string{"claude-code"}}, "", (&vendorRun{}).run) {
			t.Errorf("%s: repeats ran on it", body)
		}
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, VendorLedgerFile), []byte(`{"schema_version": 4, "vendor_usd": 1.5, "cases": {"a": 1, "b": 0.5}}`), 0o600)
	if l, err := loadLedger(dir); err != nil || l.Cases["a"] != 1 {
		t.Errorf("a sound ledger: %+v %v", l, err)
	}
}

// Two invocations on one folder each read the ledger at their start; adding reads the file again
// under its lock, so neither loses the other's spend.
func TestLedgerMergesOtherInvocations(t *testing.T) {
	dir := t.TempDir()
	a, _ := loadLedger(dir)
	b, _ := loadLedger(dir)
	if err := a.add(context.Background(), "x", vendorSpend{USD: 1}); err != nil {
		t.Fatal(err)
	}
	if err := b.add(context.Background(), "x", vendorSpend{USD: 2}); err != nil {
		t.Fatal(err)
	}
	l, err := loadLedger(dir)
	if err != nil || l.TotalUSD != 3 || l.Cases["x"] != 3 || b.TotalUSD != 3 {
		t.Errorf("ledger %+v (b holds %+v) %v", l, b, err)
	}
}

// A run that spent nothing still picks up what other invocations added, so the next admission
// sees it rather than waiting for a charged run of its own.
func TestLedgerFreeRunRereads(t *testing.T) {
	dir := t.TempDir()
	a, _ := loadLedger(dir)
	b, _ := loadLedger(dir)
	if err := a.add(context.Background(), "x", vendorSpend{USD: 1.5}); err != nil {
		t.Fatal(err)
	}
	if err := b.add(context.Background(), "free", vendorSpend{}); err != nil {
		t.Fatal(err)
	}
	if b.TotalUSD != 1.5 || b.Cases["x"] != 1.5 {
		t.Errorf("b holds %+v", b)
	}
}

// A ledger that can't be written stops the runs: none starts with its spend uncounted.
func TestLedgerWriteFailureStopsRuns(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	s := Suite{Cases: []CaseMeta{{ID: "a", Charged: true, VendorUSD: 10}}}
	f := &vendorRun{vendor: 0.5}
	var w bytes.Buffer
	if RunRepeats(context.Background(), &w, s, all(s), dir, Plan{N: 3, Harnesses: []string{"claude-code"}}, "", f.run) || len(f.reqs) != 1 {
		t.Errorf("ran %d:\n%s", len(f.reqs), w.String())
	}
	if !strings.Contains(w.String(), "the vendor spend ledger couldn't be updated") {
		t.Errorf("output:\n%s", w.String())
	}
}

// A fix refused for its folder's ledger leaves the folder unclaimed.
func TestFixBadLedgerLeavesTheFolderFree(t *testing.T) {
	cfg := fixCfg(t, 1)
	os.MkdirAll(cfg.Dir, 0o700)
	os.WriteFile(filepath.Join(cfg.Dir, VendorLedgerFile), []byte(`{"schema_version": 4, "vendor_usd": -1}`), 0o600)
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, (&vendorRun{}).run); err == nil {
		t.Fatal("a bad ledger accepted")
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "record")); err == nil {
		t.Error("the folder is claimed")
	}
}

// A run whose responses priced by their content couldn't be counted leaves its vendor spend
// unknown: the ledger keeps the count, and no later run counting toward a vendor budget starts,
// in this invocation (repeats), the next (selection) or fix; a case without a budget runs on.
func TestUncountedVendorSpendStopsBudgets(t *testing.T) {
	s := Suite{Cases: []CaseMeta{{ID: "a", Charged: true, VendorUSD: 10}, {ID: "free"}}}
	dir := t.TempDir()
	f := &vendorRun{vendor: 0, uncounted: 1}
	var w bytes.Buffer
	RunRepeats(context.Background(), &w, s, all(s), dir, Plan{N: 3, Harnesses: []string{"claude-code"}}, "", f.run)
	aRuns := 0
	for _, q := range f.reqs {
		if q.Case == "a" {
			aRuns++
		}
	}
	if aRuns != 1 || !strings.Contains(w.String(), "couldn't be counted") {
		t.Fatalf("%d runs of a:\n%s", aRuns, w.String())
	}
	if l, err := loadLedger(dir); err != nil || l.Uncounted["a"] != 1 {
		t.Fatalf("ledger %+v %v", l, err)
	}
	f.reqs = nil
	w.Reset()
	if ok := RunSelection(context.Background(), &w, s, Selection{}, dir, "claude-code", "", f.run); ok || len(f.reqs) != 1 || f.reqs[0].Case != "free" {
		t.Fatalf("selection ran %+v\n%s", f.reqs, w.String())
	}
}

// overlapWriter records whether two writes were ever in progress at once.
type overlapWriter struct {
	mu      sync.Mutex
	busy    int32
	overlap atomic.Bool
	ledger  chan struct{}
	once    sync.Once
	b       bytes.Buffer
}

func (o *overlapWriter) Write(p []byte) (int, error) {
	if atomic.AddInt32(&o.busy, 1) > 1 {
		o.overlap.Store(true)
	}
	defer atomic.AddInt32(&o.busy, -1)
	if strings.Contains(string(p), "vendor spend ledger") {
		o.once.Do(func() { close(o.ledger) })
		time.Sleep(100 * time.Millisecond) // a slow writer: the other run prints meanwhile
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

// The ledger's error line and the runs' lines are written under one lock: never at once to a
// writer that isn't safe for that.
func TestLedgerErrorWritesUnderTheRunsLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	s := Suite{Cases: []CaseMeta{{ID: "a", Charged: true, VendorUSD: 10}}}
	w := &overlapWriter{ledger: make(chan struct{})}
	var calls atomic.Int32
	run := func(ctx context.Context, q RunReq) (Result, error) {
		if calls.Add(1) > 1 {
			select { // finish while the first run's ledger error is being written
			case <-w.ledger:
			case <-time.After(5 * time.Second):
			}
		}
		v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "x", Applied: true, Holds: true, Pass: true}}}
		return Result{Verdict: v, Record: &rec.Record{Case: q.Case, Harness: rec.Harness{Name: q.Harness}, Wording: "w", VendorUSD: 0.5}}, nil
	}
	RunRepeats(context.Background(), w, s, all(s), dir, Plan{N: 2, Parallel: 2, Harnesses: []string{"claude-code"}}, "", run)
	if w.overlap.Load() {
		t.Error("two writes to w at once")
	}
}

// The ledger is written in this version (vendor_usd, schema_version) and read back; one of an
// older version, without a schema_version, or of a newer one is refused rather than misread.
func TestLedgerVersions(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{`{"total_usd": 1.5, "cases": {"a": 1.5}}`, `{"schema_version": 3, "vendor_usd": 1.5, "cases": {"a": 1.5}}`} {
		os.WriteFile(filepath.Join(dir, VendorLedgerFile), []byte(body), 0o600)
		if _, err := loadLedger(dir); err == nil || !strings.Contains(err.Error(), "written by a build from before sax's first release") {
			t.Errorf("%s: %v", body, err)
		}
	}
	os.WriteFile(filepath.Join(dir, VendorLedgerFile), []byte(`{"schema_version": 4, "vendor_usd": 1.5, "cases": {"a": 1.5}}`), 0o600)
	l, err := loadLedger(dir)
	if err != nil || l.TotalUSD != 1.5 {
		t.Fatalf("a version 4 ledger: %+v %v", l, err)
	}
	if err := l.add(context.Background(), "a", vendorSpend{USD: 0.5}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, VendorLedgerFile))
	if !strings.Contains(string(b), `"vendor_usd": 2`) || !strings.Contains(string(b), `"schema_version": 5`) || strings.Contains(string(b), "total_usd") {
		t.Errorf("the ledger is written as %s", b)
	}
	os.WriteFile(filepath.Join(dir, VendorLedgerFile), []byte(`{"schema_version": 99, "vendor_usd": 1, "cases": {}}`), 0o600)
	if _, err := loadLedger(dir); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("a newer ledger: %v", err)
	}
}

// A newer sax's selection.json is refused and never overwritten.
func TestSelectionNewerRefused(t *testing.T) {
	dir := t.TempDir()
	newer := `{"schema_version": 99, "command": "run", "selected": []}`
	os.WriteFile(filepath.Join(dir, SelectionFileName), []byte(newer), 0o600)
	if err := WriteSelection(dir, &SelectionDraft{SelectionFile: SelectionFile{Command: "run"}}); err == nil {
		t.Error("written over a newer selection.json")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, SelectionFileName)); string(b) != newer {
		t.Errorf("the newer file changed: %s", b)
	}
	if _, err := ReadSelection([]byte(newer)); err == nil {
		t.Error("a newer selection.json read")
	}
}

// Every dollar in an output is rounded to the micro-dollar, nested ones included; nothing else.
func TestRoundUSD(t *testing.T) {
	type inner struct {
		CostUSD float64 `json:"cost_usd"`
		Other   float64 `json:"rate"`
	}
	type outer struct {
		Expected *float64 `json:"expected" sax:"usd"`
		PerRun   numStats `json:"per_run" sax:"usd"`
		Untagged float64  `json:"usd_like_but_not"`
		Runs     []inner  `json:"runs"`
		Share    float64  `json:"share"`
	}
	a, c := 0.1, 0.2 // variables: Go folds the constant 0.1 + 0.2 to exactly 0.3
	e := a + c
	v := withUSDRounded(outer{Expected: &e, PerRun: numStats{Mean: 0.061791200000000004}, Runs: []inner{{a + c, a + c}}, Share: a + c, Untagged: a + c}).(*outer)
	if *v.Expected != 0.3 || v.PerRun.Mean != 0.061791 || v.Runs[0].CostUSD != 0.3 || v.Runs[0].Other == 0.3 || v.Share == 0.3 || v.Untagged == 0.3 {
		t.Errorf("%+v %v", v, *v.Expected)
	}
}

// A run that spent nothing reports a ledger that no longer reads, as a charged run would: no run
// starts on a balance that can't be checked. A ledger that isn't there yet is no error.
func TestLedgerFreeRunReportsUnreadable(t *testing.T) {
	dir := t.TempDir()
	l, _ := loadLedger(dir)
	if err := l.add(context.Background(), "x", vendorSpend{}); err != nil {
		t.Fatalf("no ledger yet: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, VendorLedgerFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.add(context.Background(), "x", vendorSpend{}); err == nil {
		t.Error("a free run read a broken ledger without an error")
	}
}

// A run's vendor spend is counted after Ctrl-C: add waits for the ledger's lock a little longer
// once the context has ended, rather than dropping paid spend; a lock held past that grace fails
// quickly instead of holding Ctrl-C for minutes.
func TestLedgerAddAfterInterrupt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	l, err := loadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.add(ctx, "x", vendorSpend{USD: 0.25}); err != nil || l.TotalUSD != 0.25 {
		t.Fatalf("spend after Ctrl-C: %v, total %v", err, l.TotalUSD)
	}
	abs, _ := filepath.Abs(filepath.Join(dir, VendorLedgerFile))
	release, err := ledgerLocks.Acquire(context.Background(), []string{"vendor-spend " + abs})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	prev := ledgerGrace
	ledgerGrace = 50 * time.Millisecond
	defer func() { ledgerGrace = prev }()
	start := time.Now()
	if err := l.add(ctx, "x", vendorSpend{USD: 0.25}); err == nil {
		t.Fatal("a held lock was taken")
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("waited %v after Ctrl-C", d)
	}
}
