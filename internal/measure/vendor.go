package measure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/standardax/sax/internal/lock"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// The vendor budgets: a case's CaseVendorUSD and the suite's VendorBudget cap what runs in one
// run folder spend on the product, across invocations. The folder's ledger (VendorLedgerFile)
// counts each run's rec.Record.VendorUSD by case; repeats, selections and fix read it before
// their first run and add each run's spend as it ends. A run starts only with something left of
// every vendor budget it counts toward, and gets its share of what's left as a further cap on its
// vendor spend (RunReq.VendorLeft).

// VendorLedgerFile is the run folder's vendor spend across runs.
const VendorLedgerFile = runfiles.VendorLedgerFile

// VendorLedger is VendorLedgerFile (runfiles').
type VendorLedger = runfiles.VendorLedger

// vendorLedger is a folder's VendorLedger with where it is.
type vendorLedger struct {
	VendorLedger
	path string
}

// Vendor budget scopes in the spend gate.
const (
	vendorSuite      = "vendor"
	vendorCasePrefix = "vendor:"
)

// vendorSpend is one run's vendor spend: counted (USD), and the responses it couldn't count.
type vendorSpend struct {
	USD       float64
	Uncounted int
}

// uncounted reports whether the ledger holds vendor responses whose price couldn't be counted: a
// vendor budget then closed for a spend that isn't known, not a cap's stop alone.
func (l *vendorLedger) uncounted() bool {
	for _, n := range l.Uncounted {
		if n > 0 {
			return true
		}
	}
	return false
}

// loadLedger reads dir's ledger (empty when there's none yet).
func loadLedger(dir string) (*vendorLedger, error) {
	l := &vendorLedger{VendorLedger: VendorLedger{Cases: map[string]float64{}, Uncounted: map[string]int{}}, path: filepath.Join(dir, VendorLedgerFile)}
	b, err := os.ReadFile(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	if err := verdict.CheckFile(l.path, b, true); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, l); err != nil {
		return nil, fmt.Errorf("%s: %w", l.path, err)
	}
	if l.Cases == nil {
		l.Cases = map[string]float64{}
	}
	if l.Uncounted == nil {
		l.Uncounted = map[string]int{}
	}
	// A spend is never negative, and the cases' never more than the total: a ledger that says
	// otherwise would make more of a budget look left than is.
	sum := 0.0
	bad := !finite(l.TotalUSD) || l.TotalUSD < 0
	for _, v := range l.Cases {
		bad = bad || !finite(v) || v < 0
		sum += v
	}
	for _, n := range l.Uncounted {
		bad = bad || n < 0
	}
	if bad || sum > l.TotalUSD+1e-6 {
		return nil, fmt.Errorf("%s: a spend is negative, or the cases' spends add up to more than the total: fix or remove the file", l.path)
	}
	return l, nil
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// add counts a run's vendor spend in the ledger on disk: under a machine-wide lock on the file,
// it reads the file again (another invocation on the same folder may have added to it), adds
// the spend and its uncounted responses, and rewrites it (0600, through a temporary file renamed
// over it). l then holds what the file holds. A run with nothing to add still reads the file
// again, so other invocations' spend counts from the next run on; a file that doesn't read is
// its error too, so no run starts on a balance that can't be checked. The lock is waited for
// while ctx lasts (up to two minutes), and for ledgerGrace more once it ends: a run's spend,
// already paid, is still counted after Ctrl-C, and Ctrl-C doesn't wait minutes on a held lock.
func (l *vendorLedger) add(ctx context.Context, caseID string, sp vendorSpend) error {
	usd := sp.USD
	if usd <= 0 && sp.Uncounted <= 0 {
		// Writes replace the file whole (a rename), so reading it needs no lock.
		cur, err := loadLedger(filepath.Dir(l.path))
		if err != nil {
			return err
		}
		l.TotalUSD, l.Cases, l.Uncounted = cur.TotalUSD, cur.Cases, cur.Uncounted
		return nil
	}
	usd = math.Max(usd, 0)
	abs, err := filepath.Abs(l.path)
	if err != nil {
		return err
	}
	lctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	grace := ledgerGrace
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(grace, cancel) })
	defer stop()
	release, err := ledgerLocks.Acquire(lctx, []string{"vendor-spend " + abs})
	if err != nil {
		return err
	}
	defer release()
	cur, err := loadLedger(filepath.Dir(l.path))
	if err != nil {
		return err
	}
	cur.TotalUSD += usd
	cur.Cases[caseID] += usd
	if sp.Uncounted > 0 {
		cur.Uncounted[caseID] += sp.Uncounted
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	cur.SchemaVersion = verdict.SchemaVersion
	// Dollars to the micro-dollar, as sax writes every one: each case's, and the total as their
	// rounded sum (add counts every spend in both, so the total is the cases' sum and stays within
	// loadLedger's check).
	sum := 0.0
	for k, v := range cur.Cases {
		cur.Cases[k] = rec.USD(v)
		sum += cur.Cases[k]
	}
	cur.TotalUSD = rec.USD(sum)
	b, err := json.MarshalIndent(cur, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.path), "."+VendorLedgerFile+".*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp.Name(), 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), l.path)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
		return werr
	}
	l.TotalUSD, l.Cases, l.Uncounted = cur.TotalUSD, cur.Cases, cur.Uncounted
	return nil
}

// ledgerGrace is how long add still waits for the ledger's lock once the invocation's context
// has ended.
var ledgerGrace = 10 * time.Second

// ledgerLocks holds a ledger's file while it's read and rewritten: every sax process of the
// user on this machine shares it.
var ledgerLocks lock.Locker = lock.Local{}

// sync sets the gate's vendor spend to the ledger's, which counts other invocations' runs too.
func (l *vendorLedger) sync(g *spendGate) {
	g.vspent[vendorSuite] = l.TotalUSD
	for id, v := range l.Cases {
		g.vspent[vendorCasePrefix+id] = v
	}
	l.syncUncounted(g)
}

// syncUncounted sets the gate's uncounted responses by vendor scope from the ledger's.
func (l *vendorLedger) syncUncounted(g *spendGate) {
	total := 0
	for id, n := range l.Uncounted {
		g.vuncounted[vendorCasePrefix+id] = n
		total += n
	}
	g.vuncounted[vendorSuite] = total
}

// vendorUnknown is why a vendor budget can't be checked: its runs' responses whose price couldn't
// be counted.
func vendorUnknown(sc string, n int) string {
	return fmt.Sprintf("the %s can't be checked: %d responses priced by their content couldn't be counted, so the spend so far is unknown", scopeName(sc), n)
}

// vendorGate sets the gate's vendor budgets from the suite and the ledger: what the folder's runs
// spent already counts.
func vendorGate(g *spendGate, s Suite, l *vendorLedger) {
	g.vcaps[vendorSuite] = s.VendorBudget
	g.vspent[vendorSuite] = l.TotalUSD
	for _, c := range s.Cases {
		g.vcaps[vendorCasePrefix+c.ID] = c.VendorUSD
		g.vspent[vendorCasePrefix+c.ID] = l.Cases[c.ID]
	}
	l.syncUncounted(g)
}

// vendorScopes are the vendor budgets a run of c counts toward: none for a case without charges.
func vendorScopes(c CaseMeta) []string {
	if !c.Charged {
		return nil
	}
	return []string{vendorSuite, vendorCasePrefix + c.ID}
}

// vendorCost is a run's vendor spend, from its record.
func vendorCost(res Result) vendorSpend {
	if res.Record == nil {
		return vendorSpend{}
	}
	return vendorSpend{USD: res.Record.VendorUSD, Uncounted: res.Record.VendorUncounted}
}

// printVendorSpend prints the folder's vendor spend against the budgets, when there's either.
func printVendorSpend(w io.Writer, s Suite, l *vendorLedger) {
	if s.VendorBudget > 0 {
		fmt.Fprintf(w, "vendor spend in this run folder: $%.2f of the suite's vendor budget of $%.2f\n", l.TotalUSD, s.VendorBudget)
	} else if l.TotalUSD > 0 {
		fmt.Fprintf(w, "vendor spend in this run folder: $%.2f\n", l.TotalUSD)
	}
	for _, c := range s.Cases {
		if c.VendorUSD > 0 && c.Charged {
			fmt.Fprintf(w, "  case %s: $%.2f of its vendor budget of $%.2f\n", c.ID, l.Cases[c.ID], c.VendorUSD)
		}
	}
}

// vendorLeft is what a run of c may spend on the product, from the ledger: the least left of the
// budgets it counts toward, and whether any applies; ok false when one is spent (why says which).
func vendorLeft(s Suite, c CaseMeta, l *vendorLedger) (left float64, set bool, why string) {
	if !c.Charged {
		return 0, false, ""
	}
	total := 0
	for _, n := range l.Uncounted {
		total += n
	}
	for _, b := range []struct {
		sc         string
		cap, spent float64
		uncounted  int
	}{{vendorSuite, s.VendorBudget, l.TotalUSD, total}, {vendorCasePrefix + c.ID, c.VendorUSD, l.Cases[c.ID], l.Uncounted[c.ID]}} {
		if b.cap <= 0 {
			continue
		}
		if b.uncounted > 0 {
			return 0, true, vendorUnknown(b.sc, b.uncounted)
		}
		if b.cap-b.spent <= 1e-9 {
			return 0, true, fmt.Sprintf("the %s is spent ($%.2f of $%.2f)", scopeName(b.sc), b.spent, b.cap)
		}
		if !set || b.cap-b.spent < left {
			left = b.cap - b.spent
		}
		set = true
	}
	return left, set, ""
}
