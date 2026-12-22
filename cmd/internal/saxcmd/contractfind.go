package saxcmd

// sax test find and sax test <domain> under the output contract: both built from the static
// probe's probe.json, one case per check (docs/check/output.md).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/brief"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/probe"
)

// takeContractVerbose takes -v (--verbose) out of the global flags before a new form: whether it
// was on (the last one given says), and the rest. A value but true or false is refused.
func takeContractVerbose(lead []string) (bool, []string, error) {
	on := false
	var rest []string
	for _, a := range lead {
		if n, v, hasV, ok := flagName(a); ok && slices.Contains(contractVerbose, n) {
			b, err := strconv.ParseBool(cmpOr(v, "true"))
			if hasV && err != nil {
				return false, nil, fmt.Errorf("--%s takes no value but true or false", n)
			}
			on = !hasV || b
			continue
		}
		rest = append(rest, a)
	}
	return on, rest, nil
}

// findFolder is sax test find's folder: --out's (the check's -run-dir), kept; without it, the
// check runs into the temporary folder, as test find always ran (runFindPrinted), and nothing is
// kept.
func findFolder(o op, temp string) (op, string, bool) {
	if o.Handler == opFind {
		dir := filepath.Join(temp, "find")
		return op{opCheck, append(slices.Clone(o.Args), "-run-dir", dir)}, dir, false
	}
	return o, argValue(o.Args, "run-dir"), true
}

// domainFolder is sax test <domain>'s folder: --out's, kept; without it, brief.md, brief.json and
// probe.json are written into the temporary folder in place of the printed brief, and nothing is
// kept.
func domainFolder(o op, temp string) (op, string, bool) {
	if dir := argValue(o.Args, "out-dir"); dir != "" {
		return o, dir, true
	}
	dir := filepath.Join(temp, "brief")
	var args []string
	for _, a := range o.Args {
		if n, _, _, ok := flagName(a); ok && n == "print" {
			continue
		}
		args = append(args, a)
	}
	return op{o.Handler, append(args, "-out-dir", dir)}, dir, false
}

// readProbe reads the probe.json the operation wrote in dir.
func readProbe(r contractInput) (*probe.Report, error) {
	if r.dir == "" {
		return nil, errNoData
	}
	raw, err := freshFile(r, "probe.json")
	if err != nil {
		return nil, err
	}
	var rep probe.Report
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil, fmt.Errorf("probe.json: %v", err)
	}
	return &rep, nil
}

// buildFind is sax test find's output (sax.test.v1): the find stage and a case per check.
func buildFind(r contractInput) (clicontract.Output, error) {
	rep, err := readProbe(r)
	if err != nil {
		return clicontract.Output{}, err
	}
	stage, cases, nt := findRows(rep, r.saved)
	nt = append(nt, clicontract.NotTested{What: "pick, use", Why: "sax test find runs the probe only: sax test pick and sax test use run them"})
	cfg := ""
	if c := argValue(r.line.shown, "config"); c != "" {
		cfg = " --config " + shellWord(c)
	}
	var next []clicontract.Next
	if r.saved {
		next = append(next, clicontract.Next{Command: "sax test find" + cfg + " --out <dir>",
			What: "re-check find after you publish; then sax report --compare " + shellWord(r.dir) + " <dir>", Cost: clicontract.Free()})
	} else {
		next = append(next, clicontract.Next{Command: "sax test find" + cfg + " --out <dir>",
			What: "this test again, saving its run folder (probe.json) for a later compare", Cost: clicontract.Free()})
	}
	next = append(next, clicontract.Next{Command: "sax test" + cfg + " --dry-run", What: "what the config's test would run, and its estimate", Cost: clicontract.Free()})
	o := findOutput(r, rep, findSubject(rep, r.line.subject), stage, cases, nt, next)
	return o, nil
}

// buildDomain is sax test <domain>'s output (sax.test.v1): find's stage and cases, and the brief,
// whole in data.brief (brief.json's content and brief.md's text as markdown), printed after the
// results.
func buildDomain(r contractInput) (clicontract.Output, error) {
	rep, err := readProbe(r)
	if err != nil {
		return clicontract.Output{}, err
	}
	rawJSON, err := freshFile(r, "brief.json")
	if err != nil {
		return clicontract.Output{}, err
	}
	md, err := freshFile(r, "brief.md")
	if err != nil {
		return clicontract.Output{}, err
	}
	var b brief.Brief
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(rawJSON, &b); err != nil {
		return clicontract.Output{}, fmt.Errorf("brief.json: %v", err)
	}
	if err := json.Unmarshal(rawJSON, &fields); err != nil {
		return clicontract.Output{}, fmt.Errorf("brief.json: %v", err)
	}
	if fields["markdown"], err = marshalPlain(string(md)); err != nil {
		return clicontract.Output{}, err
	}
	data, err := marshalPlain(fields)
	if err != nil {
		return clicontract.Output{}, err
	}
	stage, cases, nt := findRows(rep, r.saved)
	nt = append(nt, clicontract.NotTested{What: "pick, use", Why: "no config (sax.yaml) yet: the brief is for writing one"})
	var next []clicontract.Next
	if !r.saved {
		next = append(next, clicontract.Next{Command: "sax test " + shellWord(r.line.subject) + " --out <dir>",
			What: "this test again, saving brief.md, brief.json and probe.json", Cost: clicontract.Free()})
	}
	next = append(next, clicontract.Next{Command: "sax help config", What: "how to write sax.yaml from the brief", Cost: clicontract.Free()})
	o := findOutput(r, rep, r.line.subject, stage, cases, nt, next)
	o.Data.Brief = data
	o.Text.Post = briefPost(&b, string(md), r, r.line.verbose)
	return o, nil
}

// marshalPlain is v as JSON with <, > and & left as they are (the brief quotes them).
func marshalPlain(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// findOutput is a find command's output around its rows: the header, and the failure when the
// command's exit says one.
func findOutput(r contractInput, rep *probe.Report, subject string, stage clicontract.StageRow, cases []clicontract.CaseRow,
	nt []clicontract.NotTested, next []clicontract.Next) clicontract.Output {
	h := clicontract.Header{Subject: subject, Stages: []string{"find"}, Harnesses: []string{}, Est: clicontract.Free(), ElapsedS: r.elapsed}
	if r.saved {
		d := r.dir
		h.Saved = &d
	}
	o := clicontract.Output{Schema: clicontract.SchemaTest, Command: shownLine(r.line.args()), Version: saxVersion(), Exit: r.exit,
		Data: &clicontract.Data{Header: h, Stages: []clicontract.StageRow{stage}, Cases: cases, NotTested: nt}, Next: next}
	if r.exit != 0 {
		o.Error = contractErrorOf(r.exit, r.stderr)
		if o.Error.Exit != r.exit {
			o.Error = runFailure(r.exit, o.Error.Message, o.Error.Hints)
		}
	}
	return o
}

// findSubject is what a find header names: the probe's home page's host, else the subject given.
func findSubject(rep *probe.Report, given string) string {
	if rep.Target != nil {
		if u, err := url.Parse(rep.Target.Main); err == nil && u.Host != "" {
			return u.Host
		}
	}
	if given != "" {
		return given
	}
	return "find"
}

// findRows are a probe's find stage, its cases and what it didn't test. Every check the probe
// graded is a case (pass, fail, not graded, not tested), in the catalog's order; a check the
// probe reports as a fact (context, never a defect: its kind's, or a non-blocking failure) is one
// of the stage's facts, with llms.txt's state. A catalog probe check missing from probe.json is
// not tested, with why when the target says it. Evidence (probe.json#N, an exchange's number) is
// named only when the folder is saved.
func findRows(rep *probe.Report, saved bool) (clicontract.StageRow, []clicontract.CaseRow, []clicontract.NotTested) {
	ev := func(ns []int) []string {
		if !saved {
			return nil
		}
		var out []string
		for _, n := range ns {
			out = append(out, "probe.json#"+strconv.Itoa(n))
		}
		return out
	}
	byID := map[string][]probe.Result{}
	var order []string
	for _, res := range rep.Results {
		if _, seen := byID[res.ID]; !seen {
			order = append(order, res.ID)
		}
		byID[res.ID] = append(byID[res.ID], res)
	}
	var ids []string
	for _, c := range checkcatalog.All {
		if _, ok := byID[c.ID]; ok || expectedProbeCheck(c, rep.Target) {
			ids = append(ids, c.ID)
		}
	}
	for _, id := range order {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	var cases []clicontract.CaseRow
	var facts []clicontract.Fact
	var why []string
	whyOf := map[string][]string{}
	pass, fail, notGraded, notTested := 0, 0, 0, 0
	for _, id := range ids {
		rule := ""
		if c, ok := checkcatalog.Lookup(id); ok {
			rule = c.Name
		}
		rs := byID[id]
		if len(rs) == 0 {
			w := absentWhy(id, rep)
			cases = append(cases, clicontract.CaseRow{Case: "find/" + id, Stage: "find", Counts: findCounts(0, 0, 0, 1), State: "not_tested", Rule: rule,
				Facts: []clicontract.Fact{{ID: id, Text: w}}})
			notTested++
			if _, ok := whyOf[w]; !ok {
				why = append(why, w)
			}
			whyOf[w] = append(whyOf[w], id)
			continue
		}
		res := rs[0]
		text := resultText(res)
		if res.Status == probe.Fact || res.Status == probe.Fail && !res.Hard {
			facts = append(facts, clicontract.Fact{ID: id, Text: text, ObservedState: observedState(res), Evidence: ev(res.Evidence)})
			continue
		}
		row := clicontract.CaseRow{Case: "find/" + id, Stage: "find", Rule: rule, Evidence: ev(res.Evidence)}
		for _, x := range rs {
			row.Facts = append(row.Facts, clicontract.Fact{ID: id, Text: resultText(x), ObservedState: observedState(x), Evidence: ev(x.Evidence)})
		}
		for i := range row.Facts[1:] {
			row.Facts[i+1].ID = fmt.Sprintf("%s#%d", id, i+2) // unique in the row
		}
		switch res.Status {
		case probe.Pass:
			row.State, row.Counts, pass = "pass", findCounts(1, 0, 0, 0), pass+1
			row.Basis = &clicontract.Basis{Fact: clicontract.N(1), JudgeDependent: clicontract.N(0), JudgeOnly: clicontract.N(0)}
		case probe.Fail:
			row.State, row.Counts, fail = "fail", findCounts(0, 1, 0, 0), fail+1
		case probe.NotSettled:
			row.State, row.Counts, notGraded = "not_graded", findCounts(0, 0, 1, 0), notGraded+1
		default: // not checked: why is its summary
			row.State, row.Counts, notTested = "not_tested", findCounts(0, 0, 0, 1), notTested+1
			if _, ok := whyOf[res.Summary]; !ok {
				why = append(why, res.Summary)
			}
			whyOf[res.Summary] = append(whyOf[res.Summary], id)
		}
		cases = append(cases, row)
	}
	if f, ok := llmsFact(rep, saved); ok {
		facts = append(facts, f)
	}
	stage := clicontract.StageRow{Stage: "find", Tested: fmt.Sprintf("%d probe checks · %d facts", len(cases), len(facts)),
		Counts: findCounts(pass, fail, notGraded, notTested),
		Basis:  &clicontract.Basis{Fact: clicontract.N(pass), JudgeDependent: clicontract.N(0), JudgeOnly: clicontract.N(0)},
		Facts:  facts,
		Sub:    []clicontract.StageRow{{Stage: "named", Tested: "not tested: no pick data", Counts: clicontract.Counts{NotTested: clicontract.N(1)}}}}
	var nt []clicontract.NotTested
	for _, w := range why {
		nt = append(nt, clicontract.NotTested{What: "find: " + strings.Join(whyOf[w], ", "), Why: w})
	}
	nt = append(nt, clicontract.NotTested{What: "find: named", Why: "no pick data"})
	return stage, cases, nt
}

// findCounts are a find row's counts: void doesn't apply to a probe check.
func findCounts(pass, fail, notGraded, notTested int) clicontract.Counts {
	return clicontract.Counts{Pass: clicontract.N(pass), Fail: clicontract.N(fail), Void: clicontract.NA,
		NotGraded: clicontract.N(notGraded), NotTested: clicontract.N(notTested)}
}

// resultText is a probe result's sentence: its summary, and its details unless it passed.
func resultText(res probe.Result) string {
	text := res.Summary
	if len(res.Details) > 0 && res.Status != probe.Pass {
		text += " (" + strings.Join(res.Details, "; ") + ")"
	}
	return text
}

// observedState is a result's structured state (pricing_text's prices, openapi-findable's spec),
// or nil.
func observedState(res probe.Result) json.RawMessage {
	var v any
	switch s := res.ObservedState; {
	case s == nil:
		return nil
	case s.Pricing != nil:
		v = s.Pricing
	case s.OpenAPI != nil:
		v = s.OpenAPI
	default:
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// llmsFact is llms.txt's state as a find fact (llms.txt is no check of its own): false for a
// probe.json written before it was recorded.
func llmsFact(rep *probe.Report, saved bool) (clicontract.Fact, bool) {
	l := rep.LLMSTxt
	if l == nil {
		return clicontract.Fact{}, false
	}
	var text string
	switch {
	case l.Found:
		text = fmt.Sprintf("llms.txt: %s, %d links", strings.Join(l.URLs, ", "), l.Links)
		if len(l.DeadLinks) > 0 {
			text += fmt.Sprintf(", %d dead (%s)", len(l.DeadLinks), strings.Join(l.DeadLinks, ", "))
		}
		if len(l.StaleLinks) > 0 {
			text += fmt.Sprintf(", %d naming deprecated use (%s)", len(l.StaleLinks), strings.Join(l.StaleLinks, ", "))
		}
	case len(l.Unanswered) > 0:
		text = fmt.Sprintf("no llms.txt read: %d of %d tried got no answer", len(l.Unanswered), len(l.Tried))
	default:
		text = fmt.Sprintf("no llms.txt (%d tried)", len(l.Tried))
	}
	state, err := json.Marshal(l)
	if err != nil {
		return clicontract.Fact{}, false
	}
	f := clicontract.Fact{ID: "llms_txt", Text: text, ObservedState: state}
	if saved {
		for _, x := range rep.Exchanges {
			if slices.Contains(l.Tried, x.URL) || slices.Contains(l.URLs, x.FinalURL) {
				f.Evidence = append(f.Evidence, "probe.json#"+strconv.Itoa(x.N))
			}
		}
	}
	return f, true
}

// mcpChecks are the checks that read the MCP server; apiChecks those that read the API.
var (
	mcpChecks = []string{checkcatalog.MCPHandshake, checkcatalog.MCPOAuthMetadata, checkcatalog.MCPOAuthPKCE, checkcatalog.OfflineAccess,
		checkcatalog.ListingKeyless, checkcatalog.MCPResultType, checkcatalog.MCPToolSchema, checkcatalog.MCPToolMetadata,
		checkcatalog.MCPToolList, checkcatalog.MCPToolCatchAll, checkcatalog.MCPToolInjection, checkcatalog.MCPServerCard}
	apiChecks = []string{checkcatalog.DefaultClientUA, checkcatalog.ErrorFormat, checkcatalog.AuthErrorClarity}
)

// expectedProbeCheck reports whether a probe pointed at t runs check c: a probe check (a standard's
// only when t selects its standard; a peer's Find and Choose checks only). Unknown without t (a
// probe.json from before it was recorded): then only the checks it holds are listed.
func expectedProbeCheck(c checkcatalog.Check, t *probe.Targeted) bool {
	if t == nil || !slices.Contains(c.Sources, checkcatalog.SourceProbe) {
		return false
	}
	if c.Kind == checkcatalog.Standard && !c.Selected(t.Standards) {
		return false
	}
	return !t.FindChooseOnly || c.Stage == checkcatalog.StageFind || c.Stage == checkcatalog.StageChoose
}

// absentWhy is why a probe check has no result in probe.json, as the report says it.
func absentWhy(id string, rep *probe.Report) string {
	has := func(id string) (probe.Result, bool) {
		for _, r := range rep.Results {
			if r.ID == id {
				return r, true
			}
		}
		return probe.Result{}, false
	}
	t := rep.Target
	switch {
	case slices.Contains(mcpChecks, id) && t != nil && t.MCP == "":
		return "no MCP server to read"
	case slices.Contains(apiChecks, id) && t != nil && t.API == "":
		return "no API to read"
	case id == checkcatalog.MCPOAuthMetadata || id == checkcatalog.MCPOAuthPKCE || id == checkcatalog.OfflineAccess:
		return "the MCP server's answers named no OAuth sign-in to read"
	case id == checkcatalog.MCPResultType:
		if _, ran := has(checkcatalog.MCPHandshake); ran {
			return "the server answered no server/discover on 2026-07-28 without sign-in"
		}
	case slices.Contains(mcpChecks, id):
		if l, ran := has(checkcatalog.ListingKeyless); ran && !strings.HasPrefix(l.Summary, "agents can list") {
			return "the tools list wasn't read: " + l.Summary
		}
	case id == checkcatalog.StalePages:
		return "no deprecated phrases to look for"
	}
	return "the probe had nothing to read for it"
}

// foundInputs says what sax found for the checks that the person didn't give (brief.json's inputs),
// "" for nothing: "docs <url> (/docs on the site) · API <url> (the spec's servers)".
func foundInputs(b *brief.Brief) string {
	var out []string
	for _, in := range b.Inputs {
		if how, ok := strings.CutPrefix(in.How, "found: "); ok {
			out = append(out, fmt.Sprintf("%s %s (%s)", in.Kind, in.URL, how))
		}
	}
	return strings.Join(out, " · ")
}

// briefPost is the brief as the text prints it after the results: compact, its first lines and
// its length; -v, the whole of brief.md.
func briefPost(b *brief.Brief, md string, r contractInput, verbose bool) []string {
	where := "brief.md: --out saves it, --format json carries it"
	if r.saved {
		where = "saved as " + filepath.Join(r.dir, "brief.md") + " and brief.json"
	}
	lines := strings.Split(strings.TrimRight(md, "\n"), "\n")
	if verbose {
		out := []string{"brief (" + where + ")"}
		for _, l := range lines {
			if l == "" {
				out = append(out, "")
				continue
			}
			out = append(out, "  "+l)
		}
		return out
	}
	title := "brief (" + where + "; -v prints it whole)"
	read := []string{fmt.Sprintf("%d operations", b.Found.Operations), fmt.Sprintf("%d MCP tools", b.Found.Tools), fmt.Sprintf("%d pages", b.Found.Pages)}
	if b.Found.LLMS {
		read = append(read, "llms.txt")
	} else {
		read = append(read, "no llms.txt")
	}
	if b.Found.CLI > 0 {
		read = append(read, fmt.Sprintf("%d CLI commands", b.Found.CLI))
	}
	out := []string{title, "  read: " + strings.Join(read, " · ")}
	if in := foundInputs(b); in != "" {
		out = append(out, "  found: "+in)
	}
	var heads []string
	titled := false
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "# ") && !titled:
			titled = true
			out = append(out, "  "+l)
		case strings.HasPrefix(l, "## "):
			heads = append(heads, l)
		}
	}
	if len(heads) > 0 {
		out = append(out, "  "+strings.Join(heads, " · "))
	}
	return append(out, fmt.Sprintf("  … %d lines", len(lines)))
}
