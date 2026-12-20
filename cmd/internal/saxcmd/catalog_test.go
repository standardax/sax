package saxcmd

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// catalogCheck fails t for every row of rep whose check isn't in the catalog, or whose stage,
// source or refs aren't the catalog's; it returns each check rep holds, with its rows' sources.
func catalogCheck(t *testing.T, rep *Report) map[string][]string {
	t.Helper()
	seen := map[string][]string{}
	for _, s := range rep.Stages {
		for _, f := range s.Findings {
			if !slices.Contains(seen[f.Check], f.Source) {
				seen[f.Check] = append(seen[f.Check], f.Source)
			}
			c, ok := checkcatalog.Lookup(f.Check)
			if !ok {
				t.Errorf("%s (%s): not in the catalog", f.Check, f.Text)
				continue
			}
			if f.Stage != c.Stage || s.Name != c.Stage {
				t.Errorf("%s: stage %s (under %s), the catalog's %s", f.Check, f.Stage, s.Name, c.Stage)
			}
			if !slices.Contains(c.Sources, f.Source) {
				t.Errorf("%s: source %q, the catalog's %v", f.Check, f.Source, c.Sources)
			}
			if !slices.Equal(f.Refs, c.Refs) {
				t.Errorf("%s: refs %v, the catalog's %v", f.Check, f.Refs, c.Refs)
			}
		}
	}
	return seen
}

// everyRunPack is a run of each mode that shows every kind of hit the report reads from runs.
// notReady is a readiness up to auth with a failed part in each check.
func notReady() *verdict.Readiness {
	failed := func(part, why string) verdict.ReadyCheck {
		return verdict.ReadyCheck{Result: verdict.ReadyFailed, Parts: []verdict.ReadyPart{{Part: part, Result: verdict.ReadyFailed, Basis: verdict.BasisFact, Why: why}}}
	}
	return &verdict.Readiness{Result: verdict.ReadyNotReady, Rules: verdict.ReadyRules, Why: "wrote its request without reading the product's docs",
		Checks: verdict.ReadyChecks{Docs: failed("read", "wrote its request without reading the product's docs"),
			Request:  failed("key", "its request carried no key from its environment (none, or one it made up)"),
			AuthWall: failed("wall", "it never sent its request to the API")}}
}

func everyRunPack() (keyless, keyed, accountless Pack) {
	keyless = Pack{Mode: modeKeyless,
		Misses: []checks.Miss{{URL: "https://api.crawlkit.example/v2/scrapez", How: "api", Status: 404},
			{URL: "https://docs.crawlkit.example/nope", How: "fetch", Status: 404}},
		Redirects: []checks.Redirect{{URL: "https://docs.crawlkit-alt.example/a", Location: "https://docs.crawlkit.example/a", Status: 301, How: "fetch"}},
		Deprecated: []Hit{{Endpoint: "POST /v1/scrape", Host: "api.crawlkit.example", Text: "POST /v1/scrape"},
			{Endpoint: "POST /v2/scrape", Host: "api.crawlkit.example", Text: "X-Old header", Header: "X-Old"}},
		Missing: []Hit{{Endpoint: "POST /v2/scrape", Text: "no Idempotency-Key", Header: "Idempotency-Key"},
			{Endpoint: "POST /v2/scrape", Text: "no format field"}},
		First: []checks.FirstRequest{{Endpoint: "POST /v2/scrapez", Host: "api.crawlkit.example", Auth: "query", Placeholder: true,
			Status: 404, Client: "curl", Version: "x-version: 2025"}},
		OtherHosts:   []string{"elsewhere.example"},
		Installs:     []checks.Install{{Registry: "npm", Name: "@crawlkit-old/crawlkit-js"}, {Registry: "npm", Name: "crawlkit"}},
		KeyInFiles:   []string{"main.py"},
		Outcome:      checks.OutcomeInventedKey,
		Dotfiles:     []string{"~/.env"},
		AuthAnswers:  []checks.AuthAnswer{{Endpoint: "POST /v2/scrape", Status: 401, ContentType: "text/html", Body: "<html>no</html>"}},
		DocsReadN:    1,
		Facts:        []checks.FactUse{{Fact: "limits", Used: true}},
		Blocked:      []string{"DELETE /v2/jobs"},
		Refused:      []string{"an ambiguous request"},
		CertRejected: []CertRejection{{Host: "api.crawlkit.example", Connections: 2, Alerts: []string{"unknown certificate authority"}}},
		Hosts:        &HostReads{NoSuchHost: []string{"search-prod.crawlkit.example"}},
		AuthStatus:   &AuthStatusRead{Answers: []checks.AuthErrorBody{{Endpoint: "GET /v2/jobs", Host: "api.crawlkit.example", Status: 200, Excerpt: `{"success":false}`}}},
	}
	keyed = keyless
	keyed.Mode = modeKeyed
	keyed.Version = []Hit{{Endpoint: "POST /v2/scrape", Got: "2025", Header: "X-Version", Value: "2026"}}
	keyed.API = &APICalls{Unresolved: []Unresolved{{Call: checks.Call{Method: "POST", Path: "/v2/scrape", Host: "api.crawlkit.example", Status: 400, Calls: 1}, Want: "2xx"}}}
	keyed.Friction = &checks.Friction{FirstOK: true, Repeats: []checks.Repeat{{Endpoint: "POST /v2/scrapez", Status: 404, Times: 3}},
		Resent: []checks.Repeat{{Endpoint: "POST /v2/scrape", Status: 200, Times: 2}}}
	accountless = Pack{Mode: modeAccountless, Accountless: []string{"POST /2026-09-01/db"}, Friction: &checks.Friction{FirstOK: true}}
	return keyless, keyed, accountless
}

// Every row the report can hold names a check in the catalog, at the catalog's stage, with one of
// its sources and its refs: rows from the probe, from runs of every mode, from the pick study and
// from the gate. Together the fixtures reach every check the catalog lists.
func TestEveryReportedCheckIsCataloged(t *testing.T) {
	c := crawlkit(t)
	c.CurrentVersion = &Version{Header: "X-Version", Value: "2026"}
	c.Facts = []FactConf{{Name: "limits", Text: "100 pages a minute"}}
	c.Accountless = &Accountless{Name: "instant database", Endpoints: []string{"POST api.crawlkit.example/2026-09-01/*"}}
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}, Current: []string{"Crawlkit v2"}, Outdated: []string{"Crawlkit v1"}}
	spec := probe.ParseSpec("https://docs.crawlkit.example/openapi.json", []byte(`{"openapi":"3.1.0","paths":{"/v2/scrape":{"post":{}}}}`))
	if spec == nil {
		t.Fatal("the spec didn't parse")
	}
	seen := map[string][]string{}
	note := func(rep *Report) {
		for id, srcs := range catalogCheck(t, rep) {
			for _, src := range srcs {
				if !slices.Contains(seen[id], src) {
					seen[id] = append(seen[id], src)
				}
			}
		}
	}

	// The probe: every probe check, as the probe names it.
	var prs []probe.Result
	for _, ch := range checkcatalog.All {
		if slices.Contains(ch.Sources, checkcatalog.SourceProbe) {
			prs = append(prs, probe.Result{ID: ch.ID, Stage: ch.Stage, Status: probe.Fact, Hard: ch.Kind == checkcatalog.Hard, Summary: "x"})
		}
	}
	kl, kd, acc := everyRunPack()
	b := newBuilder(c, modeKeyless)
	b.addProbe(&probe.Report{Results: prs}, "probe.json")
	for i, p := range []Pack{kl, kl, kd, kd, acc} {
		r := run3(string(rune('a'+i)), "codex", "t", p)
		b.runs = append(b.runs, r)
		b.nByH[r.harness]++
	}
	b.addRuns(spec, true)
	// The pick study: a pick of a peer after reading the vendor's pages, and outdated advice
	// quoted and judged.
	basis := "Crawlkit v2"
	pick := func(i int, kind, answer string) results.Run {
		return results.Run{Dir: filepath.Join("pick", string(rune('0'+i))),
			Record: &results.Record{Harness: rec.Harness{Name: "claude-code"}, Fetches: []rec.Fetch{{URL: "https://docs.crawlkit.example/a", Status: 200}}},
			Classification: &results.Classification{Prompt: "p", Harness: "claude-code", Mode: "plain", Classified: true,
				Picked: "Other", PickedKind: kind, Currency: "outdated", Answer: answer, Judge: &results.PickJudgment{Basis: &basis}}}
	}
	b.addPickRuns("pick", []results.Run{pick(0, "peer", "Use Crawlkit v1."), pick(1, "peer", "Use the old SDK.")})
	note(b.finish())

	// Keyless runs alone: what they can't settle is Not tested.
	k := newBuilder(c, modeKeyless)
	k.runs = append(k.runs, run3("a", "codex", "t", kl))
	k.nByH["codex"]++
	k.addRuns(nil, false)
	note(k.finish())

	// Keyless runs not ready up to auth: a failed part of each check.
	kr := newBuilder(c, modeKeyless)
	for _, d := range []string{"a", "b"} {
		r := run3(d, "codex", "t", kl)
		r.ready = notReady()
		kr.runs = append(kr.runs, r)
		kr.nByH["codex"]++
	}
	kr.addRuns(nil, false)
	note(kr.finish())

	// A task's outcome check that failed.
	oc := crawlkit(t)
	oc.Tasks[0].Outcome = json.RawMessage(`{"checks": [{"require": {"exists": {"commands": {}, "output": {"contains": "ok"}}}}]}`)
	ob := newBuilder(oc, modeKeyed)
	for _, d := range []string{"a", "b"} {
		r := run3(d, "codex", "t", Pack{Mode: modeKeyed, OutcomeDecides: true, API: &APICalls{Endpoints: 1}})
		r.outcome = RunOutcome{Verdict: outcomeFailed, Outcome: outcomeFailed, DecidedBy: "program_output", Reason: "printed ok"}
		ob.runs = append(ob.runs, r)
		ob.nByH["codex"]++
	}
	ob.addRuns(nil, false)
	note(ob.finish())

	// The gate: -static-only, a failing env-precheck and -max-usd 0.
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-report", "-static-only", "-json"}, &out, io.Discard); code != 0 {
		t.Fatalf("-static-only: exit %d", code)
	}
	var rep Report
	if err := json.Unmarshal([]byte(out.String()), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Stages[0].Name != checkcatalog.StageGate || len(rep.Stages[0].Findings) != 1 || rep.Stages[0].Findings[0].Check != checkcatalog.AgentRuns {
		t.Errorf("-static-only: the gate's row isn't first: %+v", rep.Stages[0])
	}
	note(&rep)
	ex, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	old := gateDocker
	gateDocker = func(context.Context, string, string) (string, error) { return "", nil }
	defer func() { gateDocker = old }()
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
	g := newBuilder(ex, modeKeyless)
	o := options{config: examplePath, runDir: t.TempDir(), harness: "claude-code,codex", n: 1, maxUSD: 1}
	if code := agentRuns(context.Background(), ex, o, modeKeyless, nil, g, io.Discard); code != 0 {
		t.Fatalf("a failing gate: exit %d", code)
	}
	note(g.finish())
	t.Setenv("ANTHROPIC_API_KEY", "x")
	t.Setenv("CODEX_API_KEY", "y")
	z := newBuilder(ex, modeKeyless)
	o.maxUSD = 0
	if code := agentRuns(context.Background(), ex, o, modeKeyless, nil, z, io.Discard); code != 0 {
		t.Fatalf("-max-usd 0: exit %d", code)
	}
	note(z.finish())
	// A keyed preflight that found a setup failure.
	pf := newBuilder(ex, modeKeyed)
	pf.rep.Preflight = &runfiles.Preflight{Result: runfiles.PreflightSetupFailure, Message: "the test account's key was refused on api.acme.example (401)"}
	blockedBy(pf, *pf.rep.Preflight, nil)
	note(pf.finish())

	for _, ch := range checkcatalog.All {
		for _, src := range ch.Sources {
			if !slices.Contains(seen[ch.ID], src) {
				t.Errorf("no fixture reported %s from %s: add one that does", ch.ID, src)
			}
		}
	}
}

// refs and source are optional in the JSON: a row has them when it was made with them, and a
// report.json written before them still reads.
func TestFindingRefsJSON(t *testing.T) {
	b := newBuilder(crawlkit(t), "static")
	b.addProbe(&probe.Report{Results: []probe.Result{{ID: checkcatalog.Honest404, Stage: "Connect", Status: probe.Fail, Hard: true, Summary: "soft 404"}}}, "probe.json")
	raw, err := json.Marshal(b.finish())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"source":"probe","refs":[{"standard":"agentready","id":"AR-READ-02"}]`) {
		t.Errorf("JSON: %s", raw)
	}
	var old Report
	if err := json.Unmarshal([]byte(`{"stages":[{"name":"Find","findings":[{"stage":"Find","check":"robots_purpose","status":"Pass","text":"ok"}]}]}`), &old); err != nil {
		t.Fatal(err)
	}
	if f := old.Stages[0].Findings[0]; f.Source != "" || f.Refs != nil {
		t.Errorf("an old row: %+v", f)
	}
	raw, _ = json.Marshal(old.Stages[0].Findings[0])
	if strings.Contains(string(raw), "refs") || strings.Contains(string(raw), "source") {
		t.Errorf("an old row written again: %s", raw)
	}
	// A check the catalog doesn't know (from an older probe.json) is kept, with no refs.
	u := newBuilder(crawlkit(t), "static")
	u.addProbe(&probe.Report{Results: []probe.Result{{ID: "retired-check", Stage: "Find", Status: probe.Fact, Summary: "x"}}}, "probe.json")
	if fs := findings(u.finish(), "retired-check"); len(fs) != 1 || fs[0].Refs != nil || fs[0].Source != checkcatalog.SourceProbe {
		t.Errorf("an unknown check: %+v", fs)
	}
}

// The probe and sax-check name every check by checkcatalog's constants, never a string: a
// probe.Result's ID, a Finding's Check, and the check argument of see and factRow.
func TestCheckIDsAreCatalogConstants(t *testing.T) {
	for _, dir := range []string{".", "../../../internal/probe"} {
		pkgs, err := parser.ParseDir(token.NewFileSet(), dir, func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, p := range pkgs {
			for name, f := range p.Files {
				ast.Inspect(f, func(nd ast.Node) bool {
					var arg ast.Expr
					what := ""
					switch x := nd.(type) {
					case *ast.CompositeLit:
						id, ok := x.Type.(*ast.Ident)
						if !ok || (id.Name != "Result" && id.Name != "Finding") {
							return true
						}
						if len(x.Elts) > 0 {
							if _, keyed := x.Elts[0].(*ast.KeyValueExpr); !keyed {
								t.Errorf("%s: an unkeyed %s literal: name its fields, so the check's ID is checked", filepath.Join(dir, filepath.Base(name)), id.Name)
							}
						}
						for _, e := range x.Elts {
							if kv, ok := e.(*ast.KeyValueExpr); ok {
								if k, ok := kv.Key.(*ast.Ident); ok && (k.Name == "ID" && id.Name == "Result" || k.Name == "Check" && id.Name == "Finding") {
									arg, what = kv.Value, id.Name+"."+k.Name
								}
							}
						}
					case *ast.AssignStmt:
						for i, l := range x.Lhs {
							if sel, ok := l.(*ast.SelectorExpr); ok && (sel.Sel.Name == "ID" || sel.Sel.Name == "Check") && i < len(x.Rhs) {
								arg, what = x.Rhs[i], "an assignment to ."+sel.Sel.Name
							}
						}
					case *ast.CallExpr:
						sel, ok := x.Fun.(*ast.SelectorExpr)
						if !ok {
							return true
						}
						switch {
						case sel.Sel.Name == "see" && len(x.Args) == 5:
							arg, what = x.Args[2], "see"
						case sel.Sel.Name == "factRow" && len(x.Args) == 4:
							arg, what = x.Args[1], "factRow"
						}
					}
					if arg == nil {
						return true
					}
					n++
					if _, ok := arg.(*ast.BasicLit); ok {
						t.Errorf("%s: %s names a check with a string literal: use checkcatalog's constant", filepath.Join(dir, filepath.Base(name)), what)
					}
					return true
				})
			}
		}
		if n < 10 {
			t.Errorf("%s: only %d check names found; is the scan right?", dir, n)
		}
	}
}

// A stage with no rows writes "findings": [], and a report with no stages "stages": [], never
// null; an older report.json's null still reads.
func TestEmptyListsMarshalAsArrays(t *testing.T) {
	raw, err := json.Marshal(Report{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"stages":[]`) {
		t.Errorf("an empty report: %s", raw)
	}
	raw, err = json.Marshal(&Report{Stages: []Stage{{Name: "Run"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"findings":[]`) {
		t.Errorf("an empty stage: %s", raw)
	}
	var old Report
	if err := json.Unmarshal([]byte(`{"stages":[{"name":"Run","summary":"Not tested","findings":null}]}`), &old); err != nil || len(old.Stages) != 1 || old.Stages[0].Findings != nil {
		t.Errorf("an old report.json: %v %+v", err, old)
	}
}
