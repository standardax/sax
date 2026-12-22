package saxcmd

// The output contract's consent and plans (docs/check/output.md): a new form whose operation
// stopped for a refusal a person could answer (the spend question, a live key's notice, an
// approval code, custom prices) ends with exit 2 and data.approval, from the refusal's record
// (internal/refusal), never from the text it printed; a hard cap stays exit 3 (R-CAP). --dry-run's
// plan is built from the estimates the operation recorded (internal/outrec).

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/refusal"
)

// answerable is the refusal rec when a person could answer it and the command ended with its
// kind's exit (the reader rule, internal/refusal): 3 for the spend question, 2 for a live key's
// notice, an approval code, an accountless run or custom prices. nil otherwise: a hard cap's, or a
// record the command went on past.
func answerable(rec *refusal.Record, code int) *refusal.Record {
	if rec == nil {
		return nil
	}
	switch rec.Kind {
	case refusal.KindSpend:
		if code == 3 && !rec.Declined {
			return rec
		}
	case refusal.KindLiveNotice, refusal.KindApprovalCode, refusal.KindAccountless, refusal.KindPrices:
		if code == 2 {
			return rec
		}
	}
	return nil
}

// declinedSpend is rec when it is the spend question a person on a terminal answered no to and
// the command ended with the spend question's exit (3); nil otherwise.
func declinedSpend(rec *refusal.Record, code int) *refusal.Record {
	if rec != nil && rec.Kind == refusal.KindSpend && rec.Declined && code == 3 {
		return rec
	}
	return nil
}

// refusalErrorOf types a command's failure before it had data: a hard cap's stop (its record, exit
// 3) is R-CAP with its notice, anything else as contractErrorOf says.
func refusalErrorOf(rec *refusal.Record, code int, stderrText string) *clicontract.Error {
	if rec != nil && rec.Kind == refusal.KindCap && code == 3 {
		return clicontract.NewError("R-CAP", noticeLine(rec.Notice), "")
	}
	return contractErrorOf(code, stderrText)
}

// noticeLine is a notice's first line, trimmed.
func noticeLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(l)
}

// approvalOutput is the output of a command stopped by the refusal rec a person could answer:
// base (the command's own output, its data then carries the approval) or, without one,
// sax.approval.v1. Exit 2, error type approval (R-APPROVAL or R-LIVE); the notice exactly as the
// refusal printed it, the flags that answer it, never an approval code.
func approvalOutput(line contractLine, rec *refusal.Record, base *clicontract.Output) clicontract.Output {
	a := &clicontract.Approval{Kind: rec.Kind, Notice: strings.TrimRight(rec.Notice, "\n"), NoticeHash: rec.NoticeHash,
		RequiredFlags: slices.Clone(rec.RequiredFlags), Answer: clicontract.AnswerAll, Codes: slices.Clone(rec.Codes), CapFlag: clicontract.CapFlag}
	if rec.Kind == refusal.KindSpend {
		a.Answer = clicontract.AnswerAnyOne // -yes, or a cap of at least the estimate
	}
	if rec.Kind == refusal.KindApprovalCode {
		a.Codes = []string{} // never the code: a person reads the plan and passes it
	}
	if rec.Est != nil {
		c := costOfRefusal(*rec.Est)
		a.Est = &c
	}
	e := clicontract.NewError(rec.Code, approvalMessage(rec), "")
	var o clicontract.Output
	if base != nil {
		o = *base
		d := *o.Data
		d.Approval = a
		o.Data = &d
		o.Next = append(slices.Clone(o.Next), approvalNext(line, rec)...)
	} else {
		o = clicontract.Output{Schema: clicontract.SchemaApproval, Command: shownLine(line.args()), Version: saxVersion(),
			Data: &clicontract.Data{Header: refusalHeader(line, rec), Approval: a,
				NotTested: []clicontract.NotTested{{What: "what the answer gates", Why: "waiting for a person's answer: none of it ran"}}},
			Next: approvalNext(line, rec)}
	}
	o.Error, o.Exit = e, e.Exit
	return o
}

// refusalHeader is the header of a line stopped by rec before it had data: what the command would
// spend is the refusal's estimate (unknown without one), under its cap.
func refusalHeader(line contractLine, rec *refusal.Record) clicontract.Header {
	h := clicontract.Header{Subject: lineSubject(line), Stages: lineStages(line.shown), Harnesses: lineHarnesses(line.shown), Est: clicontract.Unknown()}
	if rec.Est != nil {
		h.Est = costOfRefusal(*rec.Est)
	}
	if rec.CapUSD != nil {
		h.CapUSD = clicontract.USD(*rec.CapUSD)
	}
	return h
}

// declinedOutput is the output of a command whose spend question a person on a terminal answered
// no to (rec, declinedSpend): not run, a cap that held (R-CAP, exit 3), never an approval: nothing
// is left to answer. On base (the command's own output when it had data) or, without one,
// sax.error.v1 with the header and what didn't run. next: the line again with a cap of the
// person's (when a higher cap answers it) and its plan.
func declinedOutput(line contractLine, rec *refusal.Record, base *clicontract.Output) clicontract.Output {
	msg := "you answered no to the spend question: nothing was run"
	if rec.Est != nil && rec.Est.USD != nil && rec.CapUSD != nil {
		msg = fmt.Sprintf("you answered no: the estimate, about $%.2f, is over the cap of $%.2f; nothing was run", *rec.Est.USD, *rec.CapUSD)
	}
	e := clicontract.NewError("R-CAP", msg, "")
	var next []clicontract.Next
	if dry := dryRunLine(line); dry != "" {
		if slices.Contains(rec.RequiredFlags, clicontract.CapFlag) {
			c := clicontract.Unknown()
			if rec.Est != nil {
				c = costOfRefusal(*rec.Est)
			}
			next = append(next, clicontract.Next{Command: strings.TrimSuffix(dry, " --dry-run") + " " + clicontract.CapFlag,
				What: "runs it; the runs stop at the cap you name", Cost: c})
		}
		next = append(next, clicontract.Next{Command: dry, What: "the plan and its estimate", Cost: clicontract.Free()})
	}
	if base == nil {
		return contractPreflight(line.shown, e, refusalHeader(line, rec),
			[]clicontract.NotTested{{What: "what the answer gated", Why: "you answered no: none of it ran"}}, next)
	}
	o := *base
	o.Next = append(slices.Clone(o.Next), next...)
	o.Error, o.Exit = e, e.Exit
	return o
}

// stoppedOutput is the output of an operation a refusal stopped (rec, code its own exit), from
// what its builder made (res, berr): a refusal a person could answer is exit 2 with data.approval;
// the spend question a person answered no to is not run, R-CAP (exit 3), with no approval. Each is
// on the command's own output when it had data, else (a config's bare sax test) on find's, else
// on a document of its own. A hard cap that stopped a bare sax test's use before it had data is
// R-CAP on find's output too. Whenever find failed and use's refusal is the error, a warning says
// find failed. Any other end is res and berr as they were.
func stoppedOutput(r contractInput, rec *refusal.Record, code int, res clicontract.Output, berr error) (clicontract.Output, error) {
	a, no := answerable(rec, code), declinedSpend(rec, code)
	hasData := berr == nil && res.Data != nil
	hardCap := rec != nil && rec.Kind == refusal.KindCap && code == 3 && !hasData && r.line.find != nil
	if a == nil && no == nil && !hardCap {
		return res, berr
	}
	var base *clicontract.Output
	switch {
	case hasData:
		base = &res
	case a != nil:
		base = stoppedTestBase(r, rec, "waiting for a person's answer: none of it ran")
	case no != nil:
		base = stoppedTestBase(r, rec, "you answered no: none of it ran")
	default:
		base = stoppedTestBase(r, rec, "the cap stopped it: none of it ran")
	}
	var o clicontract.Output
	switch {
	case a != nil:
		o = approvalOutput(r.line, a, base)
	case no != nil:
		o = declinedOutput(r.line, no, base)
	case base == nil:
		return res, berr
	default:
		o = *base
		o.Error = clicontract.NewError("R-CAP", noticeLine(rec.Notice), "")
		o.Exit = o.Error.Exit
	}
	if r.line.find != nil && r.findExit != 0 {
		w := fmt.Sprintf("find failed (exit %d): its stage and checks say what it found", r.findExit)
		if r.probe == nil {
			w = fmt.Sprintf("find failed (exit %d) before it wrote probe.json: its stderr says why", r.findExit)
		}
		o.Warnings = append(o.Warnings, w)
	}
	return o, nil
}

// costOfRefusal is a refusal's estimate as the contract's Cost.
func costOfRefusal(c refusal.Cost) clicontract.Cost {
	switch {
	case c.Kind == clicontract.CostEst && c.USD != nil:
		return clicontract.Est(*c.USD)
	case c.Kind == clicontract.CostRange && c.MinUSD != nil && c.MaxUSD != nil && *c.MinUSD <= *c.MaxUSD:
		return clicontract.Range(*c.MinUSD, *c.MaxUSD)
	case c.Kind == clicontract.CostFree:
		return clicontract.Free()
	}
	return clicontract.Unknown()
}

// approvalMessage is the error's message for a refusal of rec's kind.
func approvalMessage(rec *refusal.Record) string {
	switch rec.Kind {
	case refusal.KindSpend:
		if rec.Est != nil && rec.Est.USD != nil && rec.CapUSD != nil {
			return fmt.Sprintf("the estimate, about $%.2f, is over the cap of $%.2f: a person's answer is needed", *rec.Est.USD, *rec.CapUSD)
		}
		return "the estimate needs a person's answer before anything is spent"
	case refusal.KindLiveNotice:
		return "a credential is marked live: a person must read its notice and answer it"
	case refusal.KindApprovalCode:
		return "sax config record needs -approve <code>: a person reads sax config manifest and sax config plan, then passes the code the manifest shows"
	case refusal.KindPrices:
		return "the run is priced at prices the config sets: a person must confirm them"
	}
	return "a person's answer is needed"
}

// approvalNext are the free commands that help a person answer rec: for an approval code, what
// recording would run and the plan that prints the code; for the spend question or a live key's
// notice, the command's plan (--dry-run) when it has one.
func approvalNext(line contractLine, rec *refusal.Record) []clicontract.Next {
	if rec.Kind == refusal.KindApprovalCode {
		return []clicontract.Next{
			{Command: withConfig("sax config manifest", line.shown), What: "what recording would run, and the approval code a person passes", Cost: clicontract.Free()},
			{Command: withConfig("sax config plan", line.shown), What: "each case's steps, for the person to review", Cost: clicontract.Free()},
		}
	}
	if dry := dryRunLine(line); dry != "" && rec.Kind != refusal.KindPrices {
		return []clicontract.Next{{Command: dry, What: "the plan and its estimate, with any notice it needs", Cost: clicontract.Free()}}
	}
	return nil
}

// dryRunLine is the line as typed with --dry-run, for a command that has one (sax test, sax fix),
// without the flags that answer a refusal or set the cap (the person adds those), "" otherwise.
func dryRunLine(line contractLine) string {
	shown := line.args()
	if len(shown) == 0 || shown[0] != "test" && shown[0] != "fix" {
		return ""
	}
	drop := map[string]bool{"max-usd": true, "yes": true, "allow-live": true, "live-notice": true, "confirm-prices": true, "dry-run": true,
		"v": true, "verbose": true}
	valued := map[string]bool{"max-usd": true, "live-notice": true, "confirm-prices": true}
	var out []string
	for i := 0; i < len(shown); i++ {
		n, _, hasV, ok := flagName(shown[i])
		if ok && drop[n] {
			if valued[n] && !hasV {
				i++
			}
			continue
		}
		out = append(out, shown[i])
	}
	return shownLineAs("sax", append(out, "--dry-run"))
}

// lineSubject is what a header names for a line without data: the subject given, else the config
// the line names or the one in this folder, else "—".
func lineSubject(line contractLine) string {
	if line.subject != "" {
		return line.subject
	}
	if c := argValue(line.shown, "config"); c != "" {
		return filepath.Base(c)
	}
	if wd, err := os.Getwd(); err == nil {
		if p, err := findConfig(wd); err == nil && p != "" {
			return filepath.Base(p)
		}
	}
	return "—"
}

// lineStages are the stages a line names: test's stage, fix's and config record's use; none for
// a bare sax test, which runs what its config holds.
func lineStages(shown []string) []string {
	switch {
	case len(shown) == 0:
	case shown[0] == "fix", shown[0] == "config", shown[0] == "validate":
		return []string{"use"}
	case shown[0] == "test":
		v, _ := splitVerb(shown[1:], testValued, append(slices.Clone(testBools), contractVerbose...), "check,run,pick")
		if len(v.pos) > 0 && slices.Contains(stages, v.pos[0]) {
			return []string{v.pos[0]}
		}
	}
	return []string{}
}

// lineHarnesses are the harnesses the line names (--harness), none when it names none.
func lineHarnesses(shown []string) []string {
	if h := argValue(shown, "harness"); h != "" {
		return splitHarnesses(h)
	}
	return []string{}
}

// runApprovable runs fn, a new form that prints no contract of its own yet (its earlier output),
// with a refusal file set: a refusal a person could answer ends it with exit 2 and the approval
// (sax.approval.v1: under --format json the only document, stdout's, whatever fn printed; in text
// after what fn printed). Any other end is fn's, byte for byte.
func runApprovable(line contractLine, format string, fn func(stdout, stderr io.Writer) int, stdout, stderr io.Writer) int {
	if format != "json" {
		code, rec, err := withRefusalFile(func() int { return fn(stdout, stderr) })
		if err != nil {
			fmt.Fprintf(stderr, "warning: reading the command's refusal: %v\n", err)
		}
		if a := answerable(rec, code); a != nil {
			return emitContract(approvalOutput(line, a, nil), format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
		}
		return code
	}
	var out, errb bytes.Buffer
	code, rec, err := withRefusalFile(func() int { return fn(&out, &errb) })
	if a := answerable(rec, code); a != nil && err == nil {
		return emitContract(approvalOutput(line, a, nil), format, false, entryTerm, os.Getenv, stdout, stderr)
	}
	stdout.Write(out.Bytes())
	stderr.Write(errb.Bytes())
	return code
}

// withOutputRecords runs fn with outrec.EnvVar naming a new file, so a site in this process or a
// child appends its records there, and returns fn's exit code and those records. The variable is
// put back as it was after. Always a new file: a value already set (left in the environment) never
// takes this command's records or lends it another's. The commands that read records run only at
// the top: the sax processes they start are old forms, which never read them.
func withOutputRecords(fn func() int) (int, []outrec.Record, error) {
	dir, err := os.MkdirTemp("", "sax-records-")
	if err != nil {
		return 1, nil, err
	}
	defer os.RemoveAll(dir)
	old, had := os.LookupEnv(outrec.EnvVar)
	path := filepath.Join(dir, "records.jsonl")
	os.Setenv(outrec.EnvVar, path)
	defer func() {
		if had {
			os.Setenv(outrec.EnvVar, old)
		} else {
			os.Unsetenv(outrec.EnvVar)
		}
	}()
	code := fn()
	recs, err := outrec.Read(path)
	return code, recs, err
}

// consentLineKey is the contract command a typed line names among this file's and doctor's,
// validate's: --dry-run on sax test or sax fix (the plan), sax doctor (not as sax-check: S8 keeps
// its earlier output), sax validate offline, --judges or --live. "" for any other line, and for a
// command's help.
func consentLineKey(typed []string) string {
	if len(typed) == 0 || helpToken(typed[1:]) {
		return ""
	}
	switch typed[0] {
	case "test", "fix":
		// --dry-run as the verb reads it: a bool of its own, true (never =false, a value, or past --).
		own := testValued
		bools := append(slices.Clone(testBools), contractVerbose...)
		cmd := "check,run,pick"
		if typed[0] == "fix" {
			own, bools, cmd = []string{"out"}, []string{"dry-run"}, "fix"
		}
		if v, err := splitVerb(typed[1:], own, bools, cmd); err == nil && v.on("dry-run") {
			return contractPlan
		}
	case "doctor":
		if invokedAs != oldName {
			return contractDoctor
		}
	case "validate":
		if !lineOn(typed[1:], "examples") && !lineOn(typed[1:], "autofix") && !lineHas(typed[1:], "accept") {
			return contractValidate
		}
	}
	return ""
}

// noFolder is a command whose output reads no folder: the operation as lowered.
func noFolder(o op, _ string) (op, string, bool) { return o, "", false }

// buildPlan is --dry-run's output (sax.plan.v1): each stage the estimates recorded, priced as they
// were, the cases planned, the total under its cap, the key when it is a live one, and the
// command to run it.
func buildPlan(r contractInput) (clicontract.Output, error) {
	var ests []outrec.Estimate
	var key *outrec.Key
	for _, x := range r.records {
		switch x.Kind {
		case outrec.KindEstimate:
			ests = append(ests, *x.Estimate)
		case outrec.KindKey:
			key = x.Key
		}
	}
	if r.exit != 0 || len(ests) == 0 || !slices.Contains(r.op.Args, "-estimate-only") {
		return clicontract.Output{}, errNoData // never a plan for a command that ran
	}
	shown := r.line.shown
	bare := len(shown) > 0 && shown[0] == "test" && len(lineStages(shown)) == 0
	full := lineOn(shown, "full")
	quick := bare && !full || r.line.quick // sax test's own quick, or --quick as typed
	plan := &clicontract.Plan{}
	var harnesses, stageNames []string
	if bare {
		plan.Stages = append(plan.Stages, clicontract.PlanStage{Stage: "find", Planned: "the static probe's checks", Est: clicontract.Free(), PricedAt: "—"})
		stageNames = append(stageNames, "find")
	}
	var lo, hi float64
	known, unknown, ranged, capsDiffer := false, false, false, false
	var capUSD *float64
	fixPerRun, fixPairs := (*float64)(nil), 0
	for _, e := range ests {
		c := estimateCost(e)
		if shown[0] == "fix" && e.PerRunUSD != nil && e.Pairs > 0 {
			c = fixRange(*e.PerRunUSD, e.Pairs)
			fixPerRun, fixPairs = e.PerRunUSD, e.Pairs
		}
		priced := cmpOr(e.PricedAt, "—")
		if fixPerRun != nil {
			priced = fmt.Sprintf("%s a run, %s a pair (%s)", money(*fixPerRun), money(2**fixPerRun), cmpOr(e.PricedAt, "—"))
		}
		plan.Stages = append(plan.Stages, clicontract.PlanStage{Stage: e.Stage, Planned: e.Planned, Est: c, PricedAt: priced})
		if !slices.Contains(stageNames, e.Stage) {
			stageNames = append(stageNames, e.Stage)
		}
		for _, h := range e.Harnesses {
			if !slices.Contains(harnesses, h) {
				harnesses = append(harnesses, h)
			}
		}
		switch c.Kind {
		case clicontract.CostEst:
			lo, hi, known = lo+*c.USD, hi+*c.USD, true
		case clicontract.CostRange:
			lo, hi, known, ranged = lo+*c.MinUSD, hi+*c.MaxUSD, true, true
		case clicontract.CostUnknown:
			unknown = true
		}
		unknown = unknown || e.Unknown
		switch {
		case e.CapUSD == nil:
		case capUSD == nil:
			capUSD = clicontract.USD(*e.CapUSD)
		case *capUSD != *e.CapUSD:
			capsDiffer = true // each stage stops at its own cap: no one cap for the total
		}
		for _, x := range e.Cases {
			pc := clicontract.PlanCase{Case: x.Case, Plan: x.Plan, Est: clicontract.Unknown()}
			if x.USD != nil {
				pc.Est = clicontract.Est(*x.USD)
			}
			plan.Cases = append(plan.Cases, pc)
		}
	}
	if fixPerRun != nil {
		plan.Cases = append(plan.Cases, clicontract.PlanCase{Case: fixCaseOf(shown),
			Plan: fmt.Sprintf("1 recording run, then %d to %d pairs (live and your change)", min(fixMinPairs, fixPairs), fixPairs), Est: fixRange(*fixPerRun, fixPairs)})
	}
	total := clicontract.Unknown()
	switch {
	case known && ranged || known && lo != hi:
		total = clicontract.Range(lo, hi)
	case known:
		total = clicontract.Est(hi)
	case !unknown:
		total = clicontract.Free()
	}
	if shown[0] == "fix" && !lineHas(shown, "max-usd") || capsDiffer {
		capUSD = nil // fix's cap is always the person's: --max-usd <cap>; stages with caps of their own have no one cap
	}
	plan.Total = clicontract.PlanTotal{Est: total, CapUSD: capUSD, CapFrom: capFrom(shown, quick, capUSD)}
	if capsDiffer {
		plan.Total.CapFrom = "each stage stops at its own cap"
	}
	if key != nil {
		plan.Key = &clicontract.PlanKey{Ref: key.Ref, Class: key.Class, LiveNotice: key.LiveNotice}
	}
	subject := lineSubject(r.line)
	if quick {
		subject += " (quick)"
	}
	h := clicontract.Header{Subject: subject, Stages: stageNames, Harnesses: harnesses, Est: total, CapUSD: capUSD, ElapsedS: r.elapsed}
	if h.Harnesses == nil {
		h.Harnesses = []string{}
	}
	var nt []clicontract.NotTested
	if bare && !slices.Contains(stageNames, "pick") {
		nt = append(nt, clicontract.NotTested{What: "pick", Why: "it runs on its own: sax test pick"})
	}
	run := strings.TrimSuffix(dryRunLine(r.line), " --dry-run") + " " + clicontract.CapFlag
	what := "runs this plan; the runs stop at the cap you name"
	if fixPerRun != nil {
		what = fmt.Sprintf("runs this fix; name a cap for %d to %d pairs", min(fixMinPairs, fixPairs), fixPairs)
	}
	next := []clicontract.Next{{Command: run, What: what, Cost: total}}
	if total.Kind == clicontract.CostFree {
		next[0].Cost = clicontract.Free()
	}
	o := clicontract.Output{Schema: clicontract.SchemaPlan, Command: shownLine(r.line.args()), Version: saxVersion(),
		Data: &clicontract.Data{Header: h, Plan: plan, NotTested: nt}, Next: next}
	if fixPerRun != nil {
		o.Text.Result = []string{fmt.Sprintf("per pair: %s (a run of live and one of your change, %s each)", money(2**fixPerRun), money(*fixPerRun)),
			fmt.Sprintf("%d to %d pairs: est %s to %s, with the recording run", min(fixMinPairs, fixPairs), fixPairs,
				money(*fixRange(*fixPerRun, fixPairs).MinUSD), money(*fixRange(*fixPerRun, fixPairs).MaxUSD))}
	}
	if known && unknown {
		o.Warnings = append(o.Warnings, "part of the plan couldn't be priced (a model with no price and no like runs): its estimate counts only the priced part")
	}
	if key != nil && key.LiveNotice {
		o.Warnings = append(o.Warnings, "the plan uses a credential marked live: it runs only with -allow-live -live-notice <code>, from the notice this command prints on stderr in text mode")
	}
	return o, nil
}

// fixMinPairs is the fewest pairs a fix's estimate counts (decision b): the e-value can settle
// after about this many.
const fixMinPairs = 8

// fixRange is a fix's estimated range: the recording run and 8 (or -n, when fewer) to -n pairs,
// two runs a pair, at perRun each.
func fixRange(perRun float64, pairs int) clicontract.Cost {
	return clicontract.Range(perRun*float64(1+2*min(fixMinPairs, pairs)), perRun*float64(1+2*pairs))
}

// fixCaseOf is the case a fix line names (its first positional argument).
func fixCaseOf(shown []string) string {
	v, _ := splitVerb(shown[1:], []string{"out"}, []string{"dry-run"}, "fix")
	if len(v.pos) > 0 {
		return v.pos[0]
	}
	return "—"
}

// estimateCost is an estimate's cost: its range, its amount, unknown when nothing of it was
// priced.
func estimateCost(e outrec.Estimate) clicontract.Cost {
	switch {
	case e.MinUSD != nil && e.MaxUSD != nil && *e.MinUSD <= *e.MaxUSD:
		if *e.MinUSD == *e.MaxUSD {
			return clicontract.Est(*e.MaxUSD)
		}
		return clicontract.Range(*e.MinUSD, *e.MaxUSD)
	case e.USD != nil:
		return clicontract.Est(*e.USD)
	}
	return clicontract.Unknown()
}

// capFrom says where a plan's cap comes from: --max-usd as typed, quick's default, the config's.
func capFrom(shown []string, quick bool, capUSD *float64) string {
	switch {
	case capUSD == nil:
		return ""
	case lineHas(shown, "max-usd"):
		return "--max-usd"
	case quick:
		return "quick's default"
	}
	return "the default cap"
}

// money is x in dollars and cents.
func money(x float64) string { return fmt.Sprintf("$%.2f", x) }
