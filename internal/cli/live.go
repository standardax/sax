package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/textfmt"
)

// ValidateLiveV runs each case's Reference against the real product, in place of an agent, and
// reports whether the case passes there: the proof that a case's expectations match the product.
// A case without a Reference counts verified by a run a person accepted (sax accept) while the
// case is unchanged, else unverified. It runs every case first, saying which on stderr, then
// prints the report (PrintLive): a table of the cases, each failing case's stop reason, failed
// requests and checklist, the sandbox's notes once, and the judge's cost. verbose also prints
// every case's checklist with every judge reason and requirement description. It reports
// whether any case failed: skipped and unverified cases never fail it.
func ValidateLiveV(ctx context.Context, w io.Writer, s *suite.Suite, o RunOptions, verbose bool) bool {
	if err := SweepStale(os.Stderr, o.RunDir); err != nil { // diagnostics: stderr
		fmt.Fprintf(w, "validate -live: %v\n", err)
		return true
	}
	lock, err := saxlock.Read(o.SuiteDir)
	if err != nil {
		fmt.Fprintf(w, "validate -live: %v\n", err)
		return true
	}
	var src *srcscan.Pkg
	if lock != nil && len(lock.Accepted) > 0 {
		src, _ = srcscan.Load(o.SuiteDir)
	}
	rep := LiveReport{Suite: s.Product.Name, SaxRev: saxrev.Rev(), Date: time.Now()}
	var todo []suite.CaseInfo
	for _, c := range s.Cases {
		if o.Case == "" || c.ID == o.Case {
			todo = append(todo, c)
		}
	}
	runs, run := 0, 0 // the cases whose Reference runs, for the progress lines
	for _, c := range todo {
		if c.Skip == "" && c.Reference != "" && (len(c.Live) == 0 || o.Live) {
			runs++
		}
	}
	for _, c := range todo {
		lc := LiveCase{ID: c.ID}
		switch {
		case c.Skip != "":
			lc.State, lc.Reason = LiveSkip, c.Skip
		case c.Reference == "":
			// A reviewed run a person accepted stands in for a Reference while the case is unchanged.
			a, ok := lock.AcceptedRun(c.ID)
			if !ok {
				lc.State, lc.Reason = LiveUnverified, "no Reference and no accepted run (sax accept)"
				break
			}
			h, basis, err := s.Engine.CaseHash(suite.CaseRef{ID: c.ID}, o.SuiteDir, src)
			if st := saxlock.AcceptanceState(a, h, basis, err); st != "" {
				lc.State, lc.Reason = LiveUnverified, st
				break
			}
			lc.State, lc.Reason = LiveAccepted, fmt.Sprintf("accepted run %s, %s", a.RunID, a.Date)
		case len(c.Live) > 0 && !o.Live:
			// Live credentials reach real money or real data: only with -allow-live.
			lc.State = LiveRefused
			lc.Reason = fmt.Sprintf("its credentials %s are Live (real money or real data); validate -live runs such a case only with -allow-live",
				strings.Join(c.Live, ", "))
		case ctx.Err() != nil:
			lc.State, lc.Reason = LiveError, "interrupted"
		default:
			co := o
			co.Case, co.Reference = c.ID, true
			co.RunDir = filepath.Join(o.RunDir, strings.ReplaceAll(c.ID, "/", "_"))
			run++
			fmt.Fprintf(os.Stderr, "validate -live: %s (%d/%d): running its Reference\n", c.ID, run, runs)
			v, r, err := RunSuiteCase(ctx, s, co)
			// A run that started and couldn't be saved still spent: its record and the judge's
			// usage count in the cost.
			lc.Record = r
			lc.Usage, _ = llm.ReadUsage(co.RunDir)
			if err == nil && r == nil {
				err = errors.New("the run left no record") // never verified without one
			}
			if err != nil { // a refusal too (runner.Refusal): the case didn't run
				lc.State, lc.Reason = LiveError, err.Error()
				break
			}
			lc.Verdict = &v
			lc.State = liveRunState(lc)
		}
		rep.Cases = append(rep.Cases, lc)
		item := &outrec.Item{Case: lc.ID, State: string(lc.State), Message: lc.Reason}
		if lc.Verdict != nil || lc.Record != nil {
			item.Dir = filepath.Join(o.RunDir, strings.ReplaceAll(c.ID, "/", "_"))
		}
		measure.WriteRecord(outrec.Record{Kind: outrec.KindReference, Item: item})
	}
	PrintLive(w, rep, textfmt.For(textfmt.Plain()), verbose)
	if !o.Calibrate {
		return rep.Failed()
	}
	cal := calibrate(ctx, s, o, rep)
	printCalibration(w, cal)
	if err := writeCalibration(cal, o.RunDir, o.SuiteDir); err != nil {
		fmt.Fprintf(w, "validate -live -calibrate: %v\n", err)
		return true
	}
	return rep.Failed() || !cal.Calibrated
}
