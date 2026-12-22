package saxcmd

// The output contract of the commands that check rather than test (docs/check/output.md): sax
// doctor (sax.doctor.v1, from the checks doctor computed), sax validate (sax.validate.v1: the
// config's findings, computed in memory as config check does, and what validate's own sites
// recorded: its findings, validate --live's reference runs) and sax help --format json
// (sax.help.v1). Each is built in memory; none reads or names a file it didn't write.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/saxrev"
)

// envCodeOf is the environment's error code a failure's text names: an image that isn't there,
// Docker, a key that isn't set or doesn't resolve, the proxy, the network; "" when it names none.
func envCodeOf(text string) string {
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "image") && (strings.Contains(low, "isn't on the docker daemon") || strings.Contains(low, "no such image") ||
		strings.Contains(low, "isn't built") || strings.Contains(low, "pull access denied")):
		return "E-IMAGE"
	case strings.Contains(low, "isn't set") || strings.Contains(low, "is not set") || strings.Contains(low, "needs a key in"):
		return "E-KEY-NOT-SET"
	case strings.Contains(low, "doesn't resolve") || strings.Contains(low, "didn't resolve") || strings.Contains(low, "can't resolve"):
		return "E-KEY-UNRESOLVED"
	case strings.Contains(low, "docker daemon") || strings.Contains(low, "docker's daemon") || strings.HasPrefix(low, "docker: ") ||
		strings.Contains(low, "docker isn't"):
		return "E-DOCKER"
	case strings.Contains(low, "proxy") && (strings.Contains(low, "build") || strings.Contains(low, "start")):
		return "E-PROXY"
	case strings.Contains(low, "network is unreachable") || strings.Contains(low, "no such host") || strings.Contains(low, "connection refused"):
		return "E-NETWORK"
	}
	return ""
}

// doctorFolder runs doctor for its checks as JSON, whatever --format the line gave: the output is
// built from them.
func doctorFolder(o op, _ string) (op, string, bool) {
	var args []string
	for i := 0; i < len(o.Args); i++ {
		if n, _, hasV, ok := flagName(o.Args[i]); ok && n == "format" {
			if !hasV {
				i++
			}
			continue
		}
		args = append(args, o.Args[i])
	}
	return op{o.Handler, append(args, "-format", "json")}, "", false
}

// buildDoctor is sax doctor's output (sax.doctor.v1): each check ok, warn or error with its
// detail and fix; exit 1 with the first failed check's error (E-DOCKER, E-IMAGE, E-KEY-NOT-SET,
// E-KEY-UNRESOLVED, E-PROXY when it names one) when any failed.
func buildDoctor(r contractInput) (clicontract.Output, error) {
	var res struct {
		OK     bool          `json:"ok"`
		For    []string      `json:"for"`
		Config string        `json:"config"`
		Checks []doctorCheck `json:"checks"`
	}
	// No check applying (--for find with a config) is "checks": null: data, an empty table.
	if r.exit == 2 || json.Unmarshal([]byte(strings.TrimSpace(r.stdout)), &res) != nil || res.For == nil {
		return clicontract.Output{}, errNoData
	}
	for i := range res.Checks {
		res.Checks[i].Detail = doctorDetail(res.Checks[i].Detail)
	}
	subject := "this machine"
	if res.Config != "" {
		subject += ", " + res.Config
	}
	h := clicontract.Header{Subject: subject, Stages: res.For, Harnesses: lineHarnesses(r.line.shown), Est: clicontract.Free(), ElapsedS: r.elapsed}
	var rows []clicontract.CheckRow
	var next []clicontract.Next
	var failed *doctorCheck
	for i, c := range res.Checks {
		state := map[string]string{"pass": "ok", "warn": "warn", "fail": "error"}[c.Status]
		rows = append(rows, clicontract.CheckRow{Check: c.Name, State: cmpOr(state, c.Status), Detail: c.Detail, Fix: c.Fix})
		if c.Status == "fail" && failed == nil {
			failed = &res.Checks[i]
		}
		cmd := withConfig(c.Fix, r.line.shown)
		if c.Status != "pass" && strings.HasPrefix(c.Fix, "sax ") && !slices.ContainsFunc(next, func(n clicontract.Next) bool { return n.Command == cmd }) {
			next = append(next, clicontract.Next{Command: cmd, What: "fixes " + c.Name, Cost: clicontract.Free()})
		}
	}
	if res.Config != "" {
		next = append(next, clicontract.Next{Command: withConfig("sax validate", r.line.shown), What: "check " + res.Config + ", offline", Cost: clicontract.Free()})
	}
	o := clicontract.Output{Schema: clicontract.SchemaDoctor, Command: shownLine(r.line.args()), Version: saxVersion(), Exit: r.exit,
		Data: &clicontract.Data{Header: h, Checks: rows,
			NotTested: []clicontract.NotTested{{What: "the agents themselves", Why: "doctor runs no agent and spends nothing"}}}, Next: next}
	if len(rows) == 0 {
		why := "no check applies to " + strings.Join(res.For, ", ")
		if slices.Equal(res.For, []string{"find"}) {
			why += ": it needs no Docker and no key"
		}
		o.Text.Result = []string{why}
	}
	if r.exit != 0 {
		msg, hints := "a check failed: each says its fix", []string{}
		code := ""
		if failed != nil {
			msg = failed.Name + ": " + failed.Detail
			code = envCodeOf(msg)
			if failed.Fix != "" {
				hints = []string{failed.Fix}
			}
		}
		o.Error = runFailure(r.exit, msg, hints)
		if c, ok := clicontract.LookupCode(code); ok && c.Exit == r.exit {
			o.Error = clicontract.NewError(code, msg, "", hints...)
		}
	}
	return o, nil
}

// doctorDetail is a check's detail as sax doctor shows it: a detail the engine wrote under sax's
// old name says sax (sax-check doctor's own output keeps it).
func doctorDetail(d string) string {
	d = strings.TrimPrefix(d, oldName+": ")
	return strings.ReplaceAll(d, "this "+oldName+" was built from a checkout", "this sax was built from a checkout")
}

// validateFolder is validate's folder: validate --live's run folder, kept; offline, none.
func validateFolder(o op, _ string) (op, string, bool) {
	dir := argValue(o.Args, "run-dir")
	return o, dir, dir != ""
}

// referenceStates are validate --live's states as the references table says them.
var referenceStates = map[string]string{"verified": "pass", "accepted": "pass", "failed": "fail", "incomplete": "fail",
	"skip": "skipped", "unverified": "not_tested", "refused": "refused", "error": "error"}

// buildValidate is sax validate's output (sax.validate.v1): offline, the config's findings (each
// with its code, where in the file and the fix: config check's, computed here) and validate's own
// (its records), what needs --judges as not tested; --live, each case's reference run. Its exit
// is validate's; the error the first V- finding's when the config doesn't load (exit 2).
func buildValidate(r contractInput) (clicontract.Output, error) {
	shown := r.line.shown
	live := lineOn(shown, "live")
	cfg := argValue(r.op.Args, "config")
	var findings []clicontract.Finding
	var refs []clicontract.Reference
	var nt []clicontract.NotTested
	if cfg != "" && (!live || r.exit == 2) {
		for _, d := range checkDiagnostics(cfg) {
			findings = append(findings, findingOf(d))
		}
	}
	for _, x := range r.records {
		switch x.Kind {
		case outrec.KindFinding:
			if x.Item.State == "needs" {
				nt = append(nt, clicontract.NotTested{What: x.Item.Message, Why: "a judge decides it: --judges"})
				continue
			}
			findings = append(findings, clicontract.Finding{State: x.Item.State, Where: x.Item.Where, Message: x.Item.Message})
		case outrec.KindReference:
			ref := clicontract.Reference{Case: x.Item.Case, State: cmpOr(referenceStates[x.Item.State], x.Item.State)}
			if x.Item.Message != "" {
				ref.Facts = []clicontract.Fact{{ID: "reference", Text: x.Item.Message}}
			}
			if x.Item.Dir != "" {
				ref.Evidence = []string{x.Item.Dir}
			}
			refs = append(refs, ref)
		}
	}
	firstV := slices.IndexFunc(findings, func(f clicontract.Finding) bool { return f.State == "error" && strings.HasPrefix(f.Code, "V-") })
	if r.exit == 2 && firstV < 0 {
		return clicontract.Output{}, errNoData // refused before it read the config: a usage error
	}
	if r.exit != 0 && len(findings) == 0 && len(refs) == 0 {
		return clicontract.Output{}, errNoData
	}
	h := clicontract.Header{Subject: "—", Stages: []string{}, Harnesses: []string{}, Est: clicontract.Free(), ElapsedS: r.elapsed}
	if cfg != "" {
		h.Subject = filepath.Base(cfg)
	}
	switch {
	case live:
		h.Stages = []string{"use"}
		if r.saved {
			if _, err := os.Stat(r.dir); err == nil {
				d := r.dir
				h.Saved = &d
			}
		}
		if len(refs) == 0 {
			nt = append(nt, clicontract.NotTested{What: "the references", Why: "none ran"})
		}
	case lineOn(shown, "judges"):
		nt = append(nt, clicontract.NotTested{What: "the product", Why: "--judges checks the judges; --live runs the references"})
	default:
		nt = append(nt, clicontract.NotTested{What: "the product, judges", Why: "offline: no agent, judge or product called (--live, --judges)"})
	}
	var next []clicontract.Next
	errs := slices.ContainsFunc(findings, func(f clicontract.Finding) bool { return f.State == "error" })
	switch {
	case errs:
		next = append(next, clicontract.Next{Command: "sax help config", What: "the config's fields and what each finding's fix means", Cost: clicontract.Free()})
	case !live:
		next = append(next, clicontract.Next{Command: withConfig("sax validate --live", shown), What: "each case's reference run against the product (asks before it spends)", Cost: clicontract.Unknown()})
	case r.exit == 0:
		next = append(next, clicontract.Next{Command: withConfig("sax config record", shown), What: "record the references as samples (asks for an approval code)", Cost: clicontract.Unknown()})
	}
	o := clicontract.Output{Schema: clicontract.SchemaValidate, Command: shownLine(shown), Version: saxVersion(), Exit: r.exit,
		Data: &clicontract.Data{Header: h, Findings: findings, References: refs, NotTested: nt}, Next: next}
	switch {
	case r.exit == 0:
	case r.exit == 2:
		f := findings[firstV] // exit 2 has one: else errNoData above
		var hints []string
		if f.Hint != "" {
			hints = []string{f.Hint}
		}
		o.Error = clicontract.NewError(f.Code, f.Message, f.Where, hints...)
	case live:
		o.Error = runFailure(r.exit, "a reference didn't pass: each case says why", nil)
	default:
		o.Error = runFailure(r.exit, "validate has findings: each says where and what to change", nil)
		var errFindings []clicontract.Finding
		for _, f := range findings {
			if f.State == "error" {
				errFindings = append(errFindings, f)
			}
		}
		if len(errFindings) == 1 {
			// One error failed it: the error is that finding (what a log's last line said before).
			f := errFindings[0]
			o.Error = runFailure(r.exit, f.Message, nil)
			o.Error.Where = f.Where
		}
	}
	return o, nil
}

// findingOf is a config diagnostic as a finding: its code, error or warning, where (file:line:col
// and the field), its message and its fix as the hint.
func findingOf(d configv2.Diagnostic) clicontract.Finding {
	where := d.File
	if d.Line > 0 {
		where += fmt.Sprintf(":%d:%d", d.Line, d.Col)
	}
	if d.Path != "" {
		where = strings.TrimSpace(where + " " + d.Path)
	}
	return clicontract.Finding{Code: d.Code, State: string(d.Level), Where: where, Message: d.Message, Hint: d.Fix}
}

// helpCommands are sax help's commands, for sax help --format json: what each does, what it may
// spend and what it saves.
var helpCommands = []clicontract.HelpCommand{
	{Name: "sax test", Args: "[find|pick|use] [flags]", Does: "runs the config's stages: every stage (quick unless --full) or one: find (free), pick, use",
		Spends: []string{"model tokens", "the product's API, with the config's key"}, Saves: "a run folder (--out, else sax-<stage>-<time>); find saves one only with --out"},
	{Name: "sax test", Args: "<domain|url> [--out <dir>]", Does: "no config yet: the free find test of a product, and the brief to start sax.yaml",
		Spends: []string{}, Saves: "nothing (--out <dir>: brief.md, brief.json and probe.json)"},
	{Name: "sax fix", Args: "<case> [change flags]", Does: "proves a change on one failing case: paired runs of live and your change until the result is settled",
		Spends: []string{"model tokens", "the product's API, with the config's key"}, Saves: "a run folder (--out, else sax-fix-<time>)"},
	{Name: "sax report", Args: "<folder>... [flags]", Does: "what a saved run found and why; --compare <older> <newer> what changed",
		Spends: []string{"model tokens (--regrade: a judged outcome whose evidence or criteria changed)"}, Saves: "nothing (--rebuild and --regrade write the folder's report again)"},
	{Name: "sax validate", Args: "[--live|--judges|--examples|--autofix|--accept <dir>]", Does: "is the config right: offline, against the product (--live) or the judges (--judges)",
		Spends: []string{"the product's API (--live)", "model tokens (--judges; --accept judges the run again)"}, Saves: "nothing offline; --live a run folder; --accept sax.lock"},
	{Name: "sax doctor", Args: "[--for find|pick|use]", Does: "is this machine ready: Docker, the images, the keys (never printed), the proxy's build",
		Spends: []string{}, Saves: "nothing"},
	{Name: "sax auth mcp", Args: "-out <ref> <url>", Does: "signs in to an OAuth MCP server once and saves its token where <ref> says",
		Spends: []string{}, Saves: "the token, where <ref> says"},
	{Name: "sax config", Args: "<command>", Does: "the config's tools: check, expand, flatten, pack, schema, manifest, plan, samples, record, pin, crawl, inventory, live-notice",
		Spends: []string{"the product's API (record)", "the crawl's provider (crawl)"}, Saves: "what each writes: sax.lock, samples, an inventory"},
	{Name: "sax key upload", Args: "--test <id> --env <VARIABLE> --url <link> [--via-proxy]", Does: "sends a test key from this machine's environment to a hosted free test's one-time upload link, never printed",
		Spends: []string{}, Saves: "nothing here"},
	{Name: "sax version", Args: "[--format json]", Does: "sax's version and the commit it was built from", Spends: []string{}, Saves: "nothing"},
	{Name: "sax help", Args: "[command|topic]", Does: "this list; a command's flags; a topic of the config's reference", Spends: []string{}, Saves: "nothing"},
}

// versionOutput is sax version --format json (sax.version.v1): the binary's version and commit.
func versionOutput(shown []string) clicontract.Output {
	v := saxrev.Version()
	return clicontract.Output{Schema: clicontract.SchemaVersion, Command: shownLine(shown), Version: v.Version,
		Data: &clicontract.Data{Header: clicontract.Header{Subject: "sax", Stages: []string{}, Harnesses: []string{}, Est: clicontract.Free()},
			Build: &clicontract.Build{Version: v.Version, Commit: v.Commit}, NotTested: []clicontract.NotTested{}}}
}

// helpOutput is sax help --format json (sax.help.v1): every command, what it does, spends and
// saves, and the help a command or topic gives as next.
func helpOutput(shown []string) clicontract.Output {
	return clicontract.Output{Schema: clicontract.SchemaHelp, Command: shownLine(shown), Version: saxVersion(),
		Data: &clicontract.Data{Header: clicontract.Header{Subject: "sax", Stages: slices.Clone(stages), Harnesses: []string{}, Est: clicontract.Free()},
			Commands: slices.Clone(helpCommands), NotTested: []clicontract.NotTested{}},
		Next: []clicontract.Next{
			{Command: "sax help <command>", What: "a command's forms and flags", Cost: clicontract.Free()},
			{Command: "sax help config", What: "the config's reference, by topic", Cost: clicontract.Free()},
		}}
}
