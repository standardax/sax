package cli

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/spendplan"
	"github.com/standardax/sax/internal/suite"
)

// recordOf runs f with SAX_REFUSAL_FILE naming a new file, then without it: what each printed and
// returned is the same, and the record written with it, if any, is returned.
func recordOf(t *testing.T, f func() int) (refusal.Record, bool, int, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "refusal.json")
	t.Setenv(refusal.EnvVar, path)
	code, out, errs := captured(t, f)
	r, ok, err := refusal.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(refusal.EnvVar, "")
	code2, out2, errs2 := captured(t, f)
	if code2 != code || out2 != out || errs2 != errs {
		t.Errorf("SAX_REFUSAL_FILE changed what the command did: exit %d/%d\n%s%s\n---\n%s%s", code, code2, out, errs, out2, errs2)
	}
	return r, ok, code, errs
}

// run's spend refusal writes the spend question's record: its notice the question a person would
// be asked, answered with -yes or a cap of at least the estimate; -max-usd 0's is a hard cap's,
// its notice what sax printed; a run that starts writes none. Exit codes are as before.
func TestCostRefusalRecords(t *testing.T) {
	s := &suite.Suite{Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "a/x", LimitUSD: 1}}}}
	dir := t.TempDir()
	main := func(extra ...string) func() int {
		return func() int {
			return Main(append([]string{"run", "-case", "a/x", "-run-dir", filepath.Join(dir, "r")}, extra...), s)
		}
	}
	r, ok, code, errs := recordOf(t, main("-max-usd", "0.05"))
	// No person was asked (no terminal): the notice is the refusal as printed, never the question.
	if !ok || code != 3 || r.Kind != refusal.KindSpend || r.Code != "R-APPROVAL" || !strings.Contains(errs, "sax: "+r.Notice+"\n") ||
		strings.Contains(r.Notice, "[y/N]") ||
		!reflect.DeepEqual(r.RequiredFlags, []string{"-yes", "--max-usd <cap>"}) || len(r.Codes) != 0 ||
		r.Est == nil || r.Est.Kind != "est" || *r.Est.USD <= 0.05 || r.CapUSD == nil || *r.CapUSD != 0.05 ||
		!strings.Contains(errs, "is over -max-usd $0.05") {
		t.Errorf("over the cap: exit %d, %+v (%v)\n%s", code, r, ok, errs)
	}
	r, ok, code, errs = recordOf(t, main("-max-usd", "0"))
	if !ok || code != 3 || r.Kind != refusal.KindCap || r.Code != "R-CAP" || !strings.Contains(errs, "sax: "+r.Notice+"\n") ||
		len(r.RequiredFlags) != 0 || r.CapUSD == nil || *r.CapUSD != 0 {
		t.Errorf("-max-usd 0: exit %d, %+v (%v)\n%s", code, r, ok, errs)
	}
	// The suite's Budget is the cap: a higher -max-usd doesn't raise it, so only -yes answers.
	budget := &suite.Suite{Cases: s.Cases, Budget: 0.05}
	r, ok, code, errs = recordOf(t, func() int {
		return Main([]string{"run", "-case", "a/x", "-run-dir", filepath.Join(dir, "b"), "-max-usd", "9"}, budget)
	})
	if !ok || code != 3 || r.Kind != refusal.KindSpend || !reflect.DeepEqual(r.RequiredFlags, []string{"-yes"}) {
		t.Errorf("the Budget's cap: exit %d, %+v (%v)\n%s", code, r, ok, errs)
	}
	r, ok, code, errs = recordOf(t, func() int {
		return Main([]string{"run", "-case", "a/x", "-run-dir", filepath.Join(dir, "b"), "-max-usd", "0.05"}, budget)
	})
	if !ok || code != 3 || !reflect.DeepEqual(r.RequiredFlags, []string{"-yes"}) {
		t.Errorf("-max-usd at the Budget: exit %d, %+v (%v)\n%s", code, r, ok, errs)
	}
	if _, ok, _, errs := recordOf(t, main("-max-usd", "0.05", "-estimate-only")); ok {
		t.Errorf("-estimate-only wrote a record\n%s", errs)
	}
}

// An estimate with an unknown part, under a cap: the question is answered by -yes alone (a higher
// cap leaves it unknown), with no estimate. Under a spend plan the refusal is a hard cap's.
func TestCostCheckRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refusal.json")
	t.Setenv(refusal.EnvVar, path)
	var asked string
	cc := measure.CostCheck{MaxUSD: 2, Capped: true, Confirm: func(q string) bool { asked = q; return false }}
	if err := cc.Allow(&strings.Builder{}, 1, true); err == nil {
		t.Fatal("allowed")
	}
	r, ok, err := refusal.Read(path)
	if err != nil || !ok || r.Kind != refusal.KindSpend || r.Notice != asked || asked == "" ||
		!reflect.DeepEqual(r.RequiredFlags, []string{"-yes"}) || r.Est != nil {
		t.Errorf("unknown part: %+v %v %v (asked %q)", r, ok, err, asked)
	}
	os.Remove(path)
	cc = measure.CostCheck{MaxUSD: 2, Capped: true, Reserve: func(float64) error { return nil }}
	err = cc.Allow(&strings.Builder{}, 3, false)
	r, ok, rerr := refusal.Read(path)
	if rerr != nil || !ok || r.Kind != refusal.KindCap || r.Notice != err.Error() || len(r.RequiredFlags) != 0 {
		t.Errorf("planned: %+v %v %v", r, ok, rerr)
	}
	os.Remove(path)
	cc = measure.CostCheck{MaxUSD: 2, Capped: true, Yes: true}
	if err := cc.Allow(&strings.Builder{}, 3, false); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := refusal.Read(path); ok {
		t.Error("-yes wrote a record")
	}
}

// A cap that stopped the runs short, or a spend plan's money, ends the command with a hard cap's
// record; another error writes none.
func TestCapRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refusal.json")
	t.Setenv(refusal.EnvVar, path)
	for _, tc := range []struct {
		err  error
		code int
		cap  bool
	}{
		{&measure.CapStopped{Err: errors.New("a spend cap stopped the runs short: see the lines above")}, 3, true},
		{&spendplan.Refused{Cap: true, Msg: "the plan's $5.00 is spent or held"}, 3, true},
		{&spendplan.Refused{Msg: "-yes under a plan"}, 2, false},
		{errors.New("something else"), 2, false},
	} {
		os.Remove(path)
		if code := exitOf(tc.err); code != tc.code {
			t.Errorf("%v: exit %d, want %d", tc.err, code, tc.code)
		}
		r, ok, err := refusal.Read(path)
		if err != nil || ok != tc.cap || ok && (r.Kind != refusal.KindCap || r.Code != "R-CAP" || r.Notice != tc.err.Error()) {
			t.Errorf("%v: %+v %v %v", tc.err, r, ok, err)
		}
		var pr *spendplan.Refused
		if !errors.As(tc.err, &pr) {
			continue
		}
		os.Remove(path)
		if code := planExitOf(tc.err); code != tc.code {
			t.Errorf("%v: plan exit %d", tc.err, code)
		}
		if _, ok, _ := refusal.Read(path); ok != tc.cap {
			t.Errorf("%v: plan record %v", tc.err, ok)
		}
	}
}

// Custom prices without their notice's code: the record holds what was printed (the reason and
// the notice, its code with it, as the person reads it), answered with -confirm-prices <code>.
func TestPricesRefusalRecord(t *testing.T) {
	dir := t.TempDir()
	custom := filepath.Join(dir, "custom.json")
	if err := os.WriteFile(custom, []byte(`{"gpt-mini-x": {"input": 0.75, "output": 4.5}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := price.ReadCustomFile(custom)
	if err != nil {
		t.Fatal(err)
	}
	s := &suite.Suite{Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "a/x", LimitUSD: 1}}}}
	for _, extra := range [][]string{nil, {"-confirm-prices", "00000000"}} {
		args := append([]string{"run", "-case", "a/x", "-prices", custom}, extra...)
		r, ok, code, errs := recordOf(t, func() int { return Main(args, s) })
		if !ok || code != 2 || r.Kind != refusal.KindPrices || r.Code != "R-APPROVAL" || r.Notice != errs ||
			!strings.Contains(r.Notice, "CUSTOM PRICE NOTICE") || !reflect.DeepEqual(r.Codes, []string{c.Code}) ||
			!reflect.DeepEqual(r.RequiredFlags, []string{"-confirm-prices <code>"}) {
			t.Errorf("%v: exit %d, %+v (%v)\n%s", extra, code, r, ok, errs)
		}
	}
	args := []string{"run", "-case", "a/x", "-prices", custom, "-estimate-only"}
	if _, ok, _, errs := recordOf(t, func() int { return Main(args, s) }); ok {
		t.Errorf("-estimate-only wrote a record\n%s", errs)
	}
}
