package saxcmd

// --fail-on under the output contract: the judgment (failon.go) on the output of the command it
// judged, in data.result's thresholds and coverage, and its error on the same output.

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/verdict"
)

// applyJudgment puts --fail-on's judgment on o: each threshold in data.result.thresholds, use's
// coverage, and, when it broke or couldn't be judged (and the run itself didn't fail), the error
// T-FAIL-ON (exit 4) or T-UNJUDGED (exit 5) on the same output. The text says each threshold in
// the result's lines.
func applyJudgment(o *clicontract.Output, r contractInput, u *useRun) {
	j := r.judged
	if j == nil {
		return
	}
	res := &clicontract.Result{}
	var lines []string
	if r.opExit != 0 {
		// The run failed: nothing was judged, and the run's failure is the error. Each threshold
		// says so.
		for _, t := range r.line.fail.f.thresholds {
			metric := t.metric
			if t.id != "" {
				metric += ":" + t.id
			}
			bound, _ := t.value.Float64()
			th := clicontract.Threshold{Metric: metric, NotJudged: fmt.Sprintf("the run failed (exit %d): nothing was judged", r.opExit)}
			if t.max {
				th.Max = clicontract.USD(bound)
			} else {
				th.Min = clicontract.USD(bound)
			}
			res.Thresholds = append(res.Thresholds, th)
			lines = append(lines, fmt.Sprintf("--fail-on %s: not judged: the run failed (exit %d)", t.raw, r.opExit))
		}
		o.Data.Result, o.Text.Result = res, lines
		return
	}
	if j.unreadable != "" {
		lines = append(lines, "--fail-on: not enough to judge: "+j.unreadable)
	}
	var first *thresholdResult
	for i := range j.results {
		t := &j.results[i]
		th := clicontract.Threshold{Metric: t.t.metric, Num: t.m.k, Den: t.m.n}
		if t.t.id != "" {
			th.Metric += ":" + t.t.id
		}
		bound, _ := t.t.value.Float64()
		if t.t.max {
			th.Max = clicontract.USD(bound)
		} else {
			th.Min = clicontract.USD(bound)
		}
		switch {
		case !t.m.rate:
			th.Value, th.Num, th.Den = float64(t.m.count), t.m.count, 0
		case t.m.n > 0:
			v, _ := new(big.Rat).SetFrac64(100*int64(t.m.k), int64(t.m.n)).Float64()
			th.Value = round2(v)
		}
		th.Broke = t.broke
		if !t.judged {
			th.NotJudged = t.why
		}
		res.Thresholds = append(res.Thresholds, th)
		shown := thresholdShown(t)
		switch {
		case !t.judged:
			lines = append(lines, fmt.Sprintf("--fail-on %s: not enough to judge: %s (exit %d)", t.t.raw, t.why, exitNotEnough))
			if first == nil || first.judged {
				first = t
			}
		case t.broke:
			lines = append(lines, fmt.Sprintf("--fail-on %s: %s · broke (exit %d)", t.t.raw, shown, exitThreshold))
			if first == nil {
				first = t
			}
		default:
			lines = append(lines, fmt.Sprintf("--fail-on %s: %s · held", t.t.raw, shown))
		}
	}
	if e := j.src.experience; e != nil && e.Tested {
		every := true
		for _, h := range j.src.planned {
			graded := 0
			for _, c := range j.src.byHarness {
				if c.Harness == h {
					graded += c.Passed + c.Failed
				}
			}
			every = every && graded > 0
		}
		minG, _ := r.line.fail.f.minGraded.Float64()
		enough, _ := r.line.fail.f.experienceCovered(e, j.src)
		res.Coverage = &clicontract.Coverage{Graded: e.Graded, Planned: e.Planned, MinGraded: minG, EveryHarnessGraded: every, Enough: enough}
		cov := fmt.Sprintf("coverage: graded %d of %d planned (%s, min %s%%)", e.Graded, e.Planned, percent(e.Graded, e.Planned), r.line.fail.f.minText)
		if every {
			cov += " · every harness graded"
		} else {
			cov += " · a planned harness has no graded attempt"
		}
		lines = append(lines, cov)
	}
	if hasMetric(r.line.fail.f, metricKeylessReady) {
		if covered, planned, every, ok := readyCoverage(j.src.ready); ok {
			minG, _ := r.line.fail.f.minGraded.Float64()
			_, _, _, enough, _ := r.line.fail.f.readyCovered(j.src.ready)
			res.ReadyCoverage = &clicontract.ReadyCoverage{Decided: covered, Planned: planned, MinGraded: minG, EveryCellDecided: every, Enough: enough}
			cov := fmt.Sprintf("ready coverage: decided %d of %d planned keyless attempts (%s, min %s%%)", covered, planned, percent(covered, planned), r.line.fail.f.minText)
			if every {
				cov += " · every task and harness decided"
			} else {
				cov += " · a planned task and harness has no decided attempt"
			}
			lines = append(lines, cov)
		}
	}
	o.Data.Result = res
	o.Text.Result = lines
	if !thresholdExit(r) {
		return // held, or the run's own failure is the error
	}
	var hints []string
	if u != nil {
		if f := u.failing(func(string) bool { return true }); len(f) > 0 {
			hints = append(hints, "sax report "+shellWord(r.dir)+" --case "+shellWord(f[0][0]))
		}
		for _, a := range u.attempts {
			if len(hints) == 0 && (a.sum.Ready == verdict.ReadyNotReady || a.sum.Ready == verdict.ReadyUnknown) {
				// A keyless run fails no attempt: the first one not ready (or undecided) says why.
				hints = append(hints, "sax report "+shellWord(r.dir)+" --case "+shellWord(a.sum.Task))
			}
		}
	}
	switch {
	case r.exit == exitNotEnough && first != nil && !first.judged:
		o.Error = clicontract.NewError("T-UNJUDGED", fmt.Sprintf("%s: not enough to judge: %s", first.t.metric, first.why), "--fail-on "+first.t.raw, hints...)
	case r.exit == exitNotEnough:
		o.Error = clicontract.NewError("T-UNJUDGED", "not enough to judge: "+cmpOr(j.unreadable, "too little was graded"), "--fail-on", hints...)
	default:
		bound := first.t.raw[strings.LastIndex(first.t.raw, "=")+1:]
		over := "over max"
		if !first.t.max {
			over = "under min"
		}
		o.Error = clicontract.NewError("T-FAIL-ON", fmt.Sprintf("%s = %s, %s %s", first.t.metric, thresholdShown(first), over, bound), "--fail-on "+first.t.raw, hints...)
	}
	o.Exit = o.Error.Exit
}

// hasMetric reports whether f has a threshold on metric.
func hasMetric(f failOn, metric string) bool {
	for _, t := range f.thresholds {
		if t.metric == metric {
			return true
		}
	}
	return false
}

// thresholdExit reports whether the exit is --fail-on's own (4 or 5): the run ran clean, and a
// threshold broke or couldn't be judged.
func thresholdExit(r contractInput) bool {
	return r.judged != nil && r.opExit == 0 && (r.exit == exitThreshold || r.exit == exitNotEnough)
}

// thresholdShown is a threshold's measured value as the text says it: k/n (p%) for a rate, else
// the count.
func thresholdShown(t *thresholdResult) string {
	if !t.m.rate {
		return strconv.Itoa(t.m.count)
	}
	return fmt.Sprintf("%d/%d (%s)", t.m.k, t.m.n, percent(t.m.k, t.m.n))
}
