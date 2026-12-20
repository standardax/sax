package saxcmd

// sax fix's cap: the new form names it (--max-usd). Without it the fix's estimate runs in its
// place and the command is refused U-NEEDS-CAP (decision Q5), naming what a pair costs and the
// range for 8 to -n pairs. --dry-run, -h and -plan <file> are exempt (translateFix); the old form
// keeps its $10 default.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/outrec"
)

// fixNeedsCap is sax fix's new form without --max-usd (U-NEEDS-CAP, decision Q5): the fix's
// estimate runs first (est, the line with -estimate-only: the config, case, harness and prices
// loaded, nothing run), then the fix is refused naming what a pair costs and the range for 8 to
// -n pairs. A refusal or failure of the estimate itself ends the command as the fix would have
// ended with it (an answerable refusal's approval, else its error). Always handled: the fix never
// runs without a cap its person named.
func fixNeedsCap(ctx context.Context, line contractLine, est op, notes []string, format string, stdout, stderr io.Writer) int {
	if format != "json" {
		for _, n := range notes {
			fmt.Fprintln(stderr, n)
		}
	}
	var out, errb bytes.Buffer
	var recs []outrec.Record
	code, rec, rerr := withRefusalFile(func() int {
		c, rs, err := withOutputRecords(func() int { return runCaptured(ctx, est, &out, &errb) })
		if err != nil {
			fmt.Fprintf(&errb, "warning: reading the command's records: %v\n", err)
		}
		recs = rs
		return c
	})
	if rerr != nil {
		fmt.Fprintf(&errb, "warning: reading the command's refusal: %v\n", rerr)
	}
	if a := answerable(rec, code); a != nil {
		if format != "json" {
			// What the estimate said, on stderr: the approval is the command's output.
			io.WriteString(stderr, out.String()+errb.String())
		}
		return emitContract(approvalOutput(line, a, nil), format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
	}
	var e *outrec.Estimate
	for _, r := range recs {
		if r.Kind == outrec.KindEstimate && r.Estimate != nil {
			e = r.Estimate
		}
	}
	if code != 0 || e == nil {
		if format == "json" {
			x := refusalErrorOf(rec, code, errb.String())
			if code == 0 {
				x = clicontract.RunError("sax fix recorded no estimate: its cap can't be named for you")
			}
			return emitContract(contractPreflight(line.shown, x, clicontract.Header{}, nil, nil), format, false, entryTerm, os.Getenv, stdout, stderr)
		}
		x := refusalErrorOf(rec, code, errb.String())
		if code == 0 {
			x = runFailure(1, "sax fix recorded no estimate: its cap can't be named for you", nil)
		}
		saveErrorEnvelope(line.shown, x)
		io.WriteString(stdout, out.String())
		io.WriteString(stderr, errb.String())
		if code == 0 {
			fmt.Fprintln(stderr, "sax fix recorded no estimate: its cap can't be named for you")
			return 1
		}
		return code
	}
	o := needsCapOutput(line, *e)
	if format == "json" {
		o.Warnings = contractWarnings(notes, "")
	} else if jsonOut.path != "" {
		saved := o
		saved.Warnings = contractWarnings(notes, "")
		saveEnvelope(saved)
	}
	return emitContract(o, format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
}

// needsCapOutput is U-NEEDS-CAP's refusal: the price of a pair and the range for 8 to -n pairs, the
// line again with --max-usd <cap>, and its --dry-run.
func needsCapOutput(line contractLine, e outrec.Estimate) clicontract.Output {
	pairs := e.Pairs
	if pairs < 1 {
		pairs = fixDefaultPairs
	}
	lo := min(fixMinPairs, pairs)
	cost := clicontract.Unknown()
	msg := fmt.Sprintf("sax fix needs --max-usd <cap>, the most its runs may spend: its price is unknown (%s), so name the cap yourself", cmpOr(e.PricedAt, "no price and no like runs"))
	if e.PerRunUSD != nil {
		c := fixRange(*e.PerRunUSD, pairs)
		cost = roundedRange(c)
		msg = fmt.Sprintf("sax fix needs --max-usd <cap>, the most its runs may spend: a pair (a run of live and one of your change) costs about %s, so %d to %d pairs with the recording run are est %s to %s",
			money(2**e.PerRunUSD), lo, pairs, money(round2(*c.MinUSD)), money(round2(*c.MaxUSD)))
	}
	again := withoutCap(line.shown)
	x := clicontract.NewError("U-NEEDS-CAP", msg, "", "sax fix --dry-run shows the plan and its estimate; nothing runs")
	h := clicontract.Header{Subject: fixCaseOf(line.shown), Stages: []string{"use"}, Harnesses: slices.Clone(e.Harnesses), Est: cost}
	if h.Harnesses == nil {
		h.Harnesses = lineHarnesses(line.shown)
	}
	next := []clicontract.Next{
		{Command: again + " " + clicontract.CapFlag, What: fmt.Sprintf("runs this fix; the runs stop at the cap you name (%d to %d pairs)", lo, pairs), Cost: cost},
		{Command: dryRunLine(line.shown), What: "the plan and its estimate", Cost: clicontract.Free()},
	}
	return contractPreflight(line.shown, x, h, nil, next)
}

// withoutCap is the line as typed without --max-usd and the view flags: the consent flags it was
// given (-allow-live, -live-notice, -confirm-prices, -yes) kept, so the line runs once a cap is
// added.
func withoutCap(shown []string) string {
	drop := map[string]bool{"max-usd": true, "v": true, "verbose": true, "format": true}
	var out []string
	for i := 0; i < len(shown); i++ {
		n, _, hasV, ok := flagName(shown[i])
		if ok && drop[n] {
			if (n == "max-usd" || n == "format") && !hasV {
				i++
			}
			continue
		}
		out = append(out, shown[i])
	}
	return shownLineAs("sax", out)
}
