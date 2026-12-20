package clicontract

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
)

// normalized is a copy of d with every list present: facts, evidence and the like empty, never
// null, all the way down. d itself is left as it is.
func normalized(d Data) Data {
	d.Stages = normStages(d.Stages)
	d.Cases = normCases(d.Cases)
	d.Pairs = slices.Clone(d.Pairs)
	for i := range d.Pairs {
		d.Pairs[i].Facts, d.Pairs[i].Evidence = normFacts(d.Pairs[i].Facts), nonNil(d.Pairs[i].Evidence)
	}
	d.Attempts = slices.Clone(d.Attempts)
	for i := range d.Attempts {
		d.Attempts[i].Facts, d.Attempts[i].Evidence = normFacts(d.Attempts[i].Facts), nonNil(d.Attempts[i].Evidence)
		if ra := d.Attempts[i].ReadyUpToAuth; ra != nil {
			c := *ra
			c.Failed = nonNil(c.Failed)
			d.Attempts[i].ReadyUpToAuth = &c
		}
	}
	d.FactChanges = slices.Clone(d.FactChanges)
	for i := range d.FactChanges {
		d.FactChanges[i].Evidence = nonNil(d.FactChanges[i].Evidence)
	}
	d.References = slices.Clone(d.References)
	for i := range d.References {
		d.References[i].Facts, d.References[i].Evidence = normFacts(d.References[i].Facts), nonNil(d.References[i].Evidence)
	}
	if d.Plan != nil {
		pl := *d.Plan
		pl.Stages, pl.Cases = nonNil(pl.Stages), nonNil(pl.Cases)
		d.Plan = &pl
	}
	if d.Result != nil && d.Result.FixResult != nil {
		r, f := *d.Result, *d.Result.FixResult
		f.Change.Differs = nonNil(f.Change.Differs)
		if f.PagesExposure != nil {
			pe := *f.PagesExposure
			pe.Hosts = nonNil(pe.Hosts)
			f.PagesExposure = &pe
		}
		r.FixResult = &f
		d.Result = &r
	}
	d.Commands = slices.Clone(d.Commands)
	for i := range d.Commands {
		d.Commands[i].Spends = nonNil(d.Commands[i].Spends)
	}
	if d.Approval != nil {
		a := *d.Approval
		a.RequiredFlags, a.Codes = nonNil(a.RequiredFlags), nonNil(a.Codes)
		d.Approval = &a
	}
	d.Header.Stages, d.Header.Harnesses = nonNil(d.Header.Stages), nonNil(d.Header.Harnesses)
	d.NotTested = nonNil(d.NotTested)
	return d
}

func normFacts(fs []Fact) []Fact {
	out := make([]Fact, len(fs))
	for i, f := range fs {
		f.Evidence = nonNil(f.Evidence)
		out[i] = f
	}
	return out
}

func normStages(rs []StageRow) []StageRow {
	if rs == nil {
		return nil
	}
	out := make([]StageRow, len(rs))
	for i, r := range rs {
		r.Facts, r.Sub = normFacts(r.Facts), normStages(r.Sub)
		out[i] = r
	}
	return out
}

func normCases(rs []CaseRow) []CaseRow {
	if rs == nil {
		return nil
	}
	out := make([]CaseRow, len(rs))
	for i, r := range rs {
		r.Facts, r.Evidence, r.Harnesses = normFacts(r.Facts), nonNil(r.Evidence), normCases(r.Harnesses)
		if r.Picks != nil {
			pk := *r.Picks
			pk.Candidates = nonNil(pk.Candidates)
			r.Picks = &pk
		}
		r.Reasons = slices.Clone(r.Reasons)
		for j := range r.Reasons {
			r.Reasons[j].Evidence = nonNil(r.Reasons[j].Evidence)
		}
		out[i] = r
	}
	return out
}

// maxUSDRE is a --max-usd flag and its value.
var maxUSDRE = regexp.MustCompile(`--?max-usd(?:=|\s+)(\S+)`)

// Validate reports every way o breaks the contract (docs/check/output.md): an unknown schema, a
// preflight failure that isn't sax.error.v1 or has no error, ok and exit out of step with the
// error, an unregistered code or one whose type or exit isn't its registration's, a next line
// with a number for --max-usd, a cost without its amount, a case ID with "*" or a row that is
// both a case and a harness, an approval code's approval carrying codes.
func Validate(o Output) error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if !slices.Contains(Schemas, o.Schema) {
		bad("schema %q isn't one of the contract's", o.Schema)
	}
	if o.Preflight != (o.Schema == SchemaError) {
		bad("a preflight failure, and only one, is %s", SchemaError)
	}
	switch {
	case o.Preflight && o.Error == nil:
		bad("a preflight failure has no error")
	case !o.Preflight && o.Data == nil:
		bad("only a preflight failure has no data")
	case o.Error == nil && o.Exit != 0:
		bad("exit %d without an error", o.Exit)
	case o.Error != nil && o.Exit != o.Error.Exit:
		bad("exit %d, but the error's is %d", o.Exit, o.Error.Exit)
	}
	if o.Error != nil {
		if err := checkError(o.Error); err != nil {
			errs = append(errs, err)
		}
	}
	for _, n := range o.Next {
		if err := checkNext(n); err != nil {
			errs = append(errs, err)
		}
	}
	for _, w := range o.Warnings {
		if strings.TrimSpace(w) == "" || strings.HasPrefix(w, "warning:") {
			bad("warning %q: empty, or prefixed (the text adds the prefix)", w)
		}
	}
	if o.Data != nil {
		errs = append(errs, checkData(*o.Data)...)
	}
	return errors.Join(errs...)
}

// checkNext reports a next line with a dollar amount for --max-usd, or a cost without its amount.
func checkNext(n Next) error {
	for _, m := range maxUSDRE.FindAllStringSubmatch(n.Command, -1) {
		if m[1] != "<cap>" {
			return fmt.Errorf("next %q: --max-usd takes <cap>, never an amount: the person names the cap", n.Command)
		}
	}
	if n.Cost.Kind != CostFree && paidRun(n.Command) && !strings.Contains(n.Command, CapFlag) {
		return fmt.Errorf("next %q: a paid run names %s: the person names the cap", n.Command, CapFlag)
	}
	return checkCost(n.Cost)
}

// paidRun reports whether a command runs agents for money under --max-usd: sax test or sax fix,
// not a --dry-run.
func paidRun(cmd string) bool {
	f := strings.Fields(cmd)
	return len(f) > 1 && f[0] == "sax" && (f[1] == "test" || f[1] == "fix") && !slices.Contains(f, "--dry-run")
}

// approveRE is an -approve flag and its value.
var approveRE = regexp.MustCompile(`--?approve(?:=|\s+)(\S+)`)

func checkCost(c Cost) error {
	switch {
	case (c.Kind == CostFree || c.Kind == CostUnknown) && c.USD == nil && c.MinUSD == nil && c.MaxUSD == nil:
	case c.Kind == CostEst && c.USD != nil && c.MinUSD == nil && c.MaxUSD == nil:
	case c.Kind == CostRange && c.USD == nil && c.MinUSD != nil && c.MaxUSD != nil && *c.MinUSD <= *c.MaxUSD:
	default:
		return fmt.Errorf("cost %+v: free and unknown have no amount, est one (usd), range two (min_usd ≤ max_usd)", c)
	}
	return nil
}

// checkData reports the rows that break the contract.
func checkData(d Data) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	var walk func(rs []CaseRow, sub bool)
	walk = func(rs []CaseRow, sub bool) {
		for _, c := range rs {
			switch {
			case strings.Contains(c.Case, "*"):
				bad("case %q: a case ID is a real check's, never a roll-up", c.Case)
			case !sub && (c.Case == "" || c.Harness != ""):
				bad("case row %q/%q: a case row names its case only", c.Case, c.Harness)
			case sub && (c.Harness == "" || c.Case != ""):
				bad("harness row %q/%q: a harness row names its harness only", c.Case, c.Harness)
			}
			walk(c.Harnesses, true)
		}
	}
	walk(d.Cases, false)
	if a := d.Approval; a != nil {
		if a.Kind == ApprovalApprovalCode && len(a.Codes) > 0 {
			bad("an approval code's approval never carries the code")
		}
		for _, f := range a.RequiredFlags {
			for _, m := range approveRE.FindAllStringSubmatch(f, -1) {
				if m[1] != "<code>" {
					bad("required flag %q: -approve takes <code>, never the code itself", f)
				}
			}
		}
		if a.Est != nil {
			if err := checkCost(*a.Est); err != nil {
				errs = append(errs, err)
			}
		}
		if !slices.Contains([]string{ApprovalSpend, ApprovalLiveNotice, ApprovalApprovalCode, ApprovalAccountless, ApprovalPrices}, a.Kind) {
			bad("approval kind %q", a.Kind)
		}
		// The spend question's flags are alternatives (-yes, or a cap of at least the estimate);
		// every other approval's are given together.
		if want := map[bool]string{true: AnswerAnyOne, false: AnswerAll}[a.Kind == ApprovalSpend]; a.Answer != want {
			bad("a %s approval's answer is %s, not %q", a.Kind, want, a.Answer)
		}
		if a.CapFlag != CapFlag {
			bad("approval cap_flag %q isn't %q", a.CapFlag, CapFlag)
		}
	}
	if err := checkCost(d.Header.Est); err != nil {
		errs = append(errs, err)
	}
	if p := d.Plan; p != nil {
		costs := []Cost{p.Total.Est}
		for _, x := range p.Stages {
			costs = append(costs, x.Est)
		}
		for _, x := range p.Cases {
			costs = append(costs, x.Est)
		}
		for _, c := range costs {
			if err := checkCost(c); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return append(errs, checkEncodable(d)...)
}

// checkEncodable reports what would make the envelope fail to encode: a raw JSON field that isn't
// JSON, or a number that is NaN or infinite. Either would leave stdout without its one object.
func checkEncodable(d Data) []error {
	var errs []error
	raw := func(what string, m json.RawMessage) {
		if m != nil && !json.Valid(m) {
			errs = append(errs, fmt.Errorf("%s isn't JSON", what))
		}
	}
	num := func(what string, xs ...float64) {
		for _, x := range xs {
			if math.IsNaN(x) || math.IsInf(x, 0) {
				errs = append(errs, fmt.Errorf("%s is %v: JSON has no such number", what, x))
			}
		}
	}
	facts := func(fs []Fact) {
		for _, f := range fs {
			raw("fact "+f.ID+"'s observed_state", f.ObservedState)
		}
	}
	raw("brief", d.Brief)
	num("header", d.Header.SpentUSD, d.Header.ElapsedS)
	var stages func([]StageRow)
	stages = func(rs []StageRow) {
		for _, r := range rs {
			facts(r.Facts)
			if r.Interval != nil {
				num("interval", r.Interval.Difference, r.Interval.CI95[0], r.Interval.CI95[1])
			}
			stages(r.Sub)
		}
	}
	stages(d.Stages)
	var cases func([]CaseRow)
	cases = func(rs []CaseRow) {
		for _, r := range rs {
			facts(r.Facts)
			if r.Interval != nil {
				num("interval", r.Interval.Difference, r.Interval.CI95[0], r.Interval.CI95[1])
			}
			cases(r.Harnesses)
		}
	}
	cases(d.Cases)
	for _, p := range d.Pairs {
		facts(p.Facts)
		num("pair e", p.E)
	}
	for _, a := range d.Attempts {
		facts(a.Facts)
	}
	for _, x := range d.References {
		facts(x.Facts)
	}
	for _, f := range d.FactChanges {
		raw("fact change "+f.Fact, f.OlderObs)
		raw("fact change "+f.Fact, f.NewerObs)
	}
	if r := d.Result; r != nil {
		for _, t := range r.Thresholds {
			num("threshold "+t.Metric, t.Value)
		}
		if r.FixResult != nil {
			num("fix e", r.E, r.SettlesAt)
		}
	}
	return errs
}
