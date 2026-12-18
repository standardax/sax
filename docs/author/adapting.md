# Adapting an existing eval format

When the vendor already has evals in a format of its own, keep their files as the source of truth and write the
adapter: a suite that reads them when it's built. Only the folder that knew their old runner is replaced. The
worked shape here is a docs team's: an eval file beside each docs page holds file-level `owner`, `tags`, `status`
and `pages`, and a list of checks, each with an `id`, a `prompt`, a `codebase_to_test`, `criteria` (its own
`rubrics` by name, and `shared` ones such as `builds` and `docs-read`), a `suite` (smoke or deep), and options such
as `append_docs_link` and `attach_mcp`; shared files list the codebases (repo, pinned ref, folder), the shared
rubrics' text and the run settings (harnesses, models, `samples`, MCP servers).

## The steps

1. **Inventory the format:** every field of their files and shared config, and what their runner does with each (a
   prompt, a codebase, a rubric, a run setting, a filter, an output field). A field you can't place is a question
   for the vendor, not a guess.
2. **Map each field** to sax, with the rules below: one check is one case; its prompt a wording; its rubrics judged
   assertions; its codebase `World.RepoGit`; its owner and suite `Labels`; its files `Sources`; its run settings
   `sax.lock` and flags.
3. **Write the loader** in the suite's package: read their files, run their own validation first (the same errors
   their runner gave), then build the cases. Nothing is copied out of their files into Go.
4. **Prove parity before trusting a run:** a test that every file loads, that the case IDs (or whatever keys their
   results use) match what their runner produced, and `saxtest.Validate`. Then `list` and `manifest` against their
   runner's own listing.
5. **Keep their commands:** a small `main` translating their flag names into sax's before `sax.Main`, and their
   results file written in a post-step (the last rule below).
6. **Run it on pull requests:** [`examples/ci`](../../examples/ci/README.md) validates, runs the changed cases
   (`-changed`) under a cap and posts the report.

## The rules

- **Load at build time, in the suite's package.** `Suite()` reads their files (with their own YAML library) and
  builds the cases in a loop. When their repository has no `go.mod` at its root, add a `go.work` there (`use
  ./evals/sax`) so `go run ./evals/sax` works from the root, and pass `-suite-dir evals/sax` (it defaults to the
  current directory): a small `main` that adds it, and their flag names, before calling `sax.Main` keeps their
  commands as they were. A suite's binary takes its folder's name, so one at `evals/sax` builds a binary named `sax`
  that shadows the `sax` CLI on PATH: run it with `go run ./evals/sax` or build it under another name. Keep the loader and the case construction in the package `-suite-dir` names:
  `validate`'s analyzer and `accept`'s hash read only that package's source. A case built in a loop has no
  literal of its own, so `accept` hashes the code that builds the suite's cases (basis `source(suite)`): any
  edit to the loader makes its acceptances stale.
- **Templates are expanded at build time,** never inside Drive or Check: `{folder}` and any value read from the
  vendor's code (a version their docs show) become literal text in the wording and the rubrics. A wording is itself
  a Go template (`{{runid}}`), so escape any `{{` their prompts hold: `{{"{{"}}`.
- **One check, one case.** The ID comes from the file's path and the check's id, so it stays stable. `Labels`
  carry `owner` and `suite` (`run -label suite=smoke`, `report -group owner`), `Tags` the file's tags, and
  `Pages` the page beside the file plus its `pages:`, as docs URLs. `append_docs_link` adds the page's URL to the
  wording.
- **What the case is built from goes in `Sources`,** never in `Pages`: the eval file itself and the shared files it
  reads (`evals/shared/`), as paths relative to the suite's package directory (`../../contents/docs/x.eval.yaml`;
  a directory covers every file under it). `run -changed <base>` selects the check when one of them changes, and
  `accept`'s hash covers them, so editing the eval file makes its acceptance stale; the manifest lists them apart
  from the pages. For the snippets and components a page imports, give `sax.PageSources` a function from a changed
  file (a path from the repository's root) to the pages it affects. `-changed` finds the repository's root itself:
  no `-repo` is needed, wherever the command runs.
- **Their filters map onto sax's selection:** `--page` is `-page`, `--tag` is `-tag`, `--suite smoke` is
  `-label suite=smoke`, `--changed [base]` is `-changed <base>`. Repeating a flag widens (`-label suite=smoke -label
  suite=deep`, `-tag a -tag b`), different kinds narrow, and a value no case matches prints a warning, so their
  filters translate one for one.
- **Skip what can't run, with the reason:** `Skip` for `status: draft` or `skipped`, for a check on a placeholder
  codebase (no pinned ref: leave `RepoGit` unset, since `validate` checks a skipped case's world too), and for a
  feature the format names but doesn't have yet.
- **The codebase** is `World.RepoGit` (`URL`, the 40-hex `Ref`). Leave `Folder` empty so the agent starts at the
  repository's root, as the prompt's `{folder}/` assumes, and expand `{folder}` to the folder. An answer-only
  check has no repository. When a codebase needs a runtime the image lacks (uv and Python 3.12, Go), install it in
  Prepare with `sax-runtime.sh` ("Runtimes the image lacks"); keep what each codebase needs in a table in the
  adapter, keyed by the codebase's name, since the eval format doesn't say.
- **Each rubric is a judged assertion** in its own `t.Run`, so results keep the rubric's name. Loops, ifs and
  switches over what the closure captured from the loader, and over variables Check defines from it (the loop's
  `rb`, `name := rb.name`), are fixed for the case, and the analyzer accepts them (the rule is in [checks](checks.md#the-rules-that-matter));
  never branch on the record.

```go
for _, chk := range checks {
	var rubrics []rubric
	for _, rb := range chk.Rubrics {
		rubrics = append(rubrics, rubric{rb.Name, expand(rb.Text, chk)})
	}
	c := sax.Case{
		ID:       "docs/" + chk.Page + "/" + chk.ID,
		Labels:   map[string]string{"owner": chk.Owner, "suite": chk.Suite},
		Pages:    chk.PageURLs,                         // the docs pages it tests
		Sources:  []string{chk.File, "../shared"},      // its eval file and the shared config, from the suite
		Wordings: []sax.Wording{{ID: "baseline", Text: expand(chk.Prompt, chk)}},
		Drive:    func(d *sax.Driver) { d.Start() },
		Check: func(t *sax.T, r *sax.Record) {
			for _, rb := range rubrics {
				t.Run(rb.name, func(t *sax.T) { t.Require(sax.Judge(rb.text)) })
			}
		},
	}
	cases = append(cases, c)
}
```

- **Shared rubrics in code,** beside their judged text: `docs-read` is
  `sax.Custom("the agent read the docs", func(r *sax.Record) bool { return len(checks.DocsRead(r, "docs.example.com")) > 0 })`
  (package `github.com/standardax/sax/checks`): it counts pages the agent opened on the hosts (fetched, GETs a
  process sent answered with a page, never an API's JSON, and installed SDK docs read: `node_modules/<pkg>/README*`,
  `*.d.ts`, `site-packages/<pkg>/…`), each page once, `Page.Hows` saying every way it was read. Report what it was
  shown apart: `checks.DocsSeen(r, hosts...)` is the search results on the hosts. What the agent reached with its own
  web tools on the model provider's side, which sax's proxy never sees, is `checks.DocsFound` and
  `checks.DocsSearches`: count it beside the pages read, never added to them. A Codex run that read the docs only
  with its own web tools reads none in `DocsRead`: a rubric asking whether the agent read the docs at all checks
  both. Its metrics are
  `t.Metric("docs pages read", len(checks.DocsRead(r, "docs.example.com")))` and `t.Metric("docs results seen",
  len(checks.DocsSeen(r, "docs.example.com")))`. Stronger than either is whether the docs reached the work:
  `checks.UsedDocs(r, checks.Text("new_param"), checks.Pattern("2026-11-18\\.\\w+"))` says which doc-only facts
  (a parameter, endpoint or version the model couldn't know) appear in the agent's requests, commands, edits or
  replies, and whether each URL it cites is a page it opened. `builds`
  is a `Grade` that runs the build, `g.Run("build", []string{"npm", "run", "build"}, sax.Dir(folder))`, and
  `t.Require(r.Graded("build").Passed())`. Keep the judged version too when its reason carries something the
  vendor reads (which pages the agent found).
- **Decide or advise** with `sax.Verdicts`: `sax.Verdicts(sax.Decide, sax.Advise)` lets code decide and their
  rubrics advise; `sax.Verdicts(sax.Decide, sax.Decide)` grades as their runner did, every criterion deciding.
- **`samples` is runs, not judge samples:** n runs per check is `run -n`, per harness and model
  (`-harness claude-code,codex`). `sax.JudgeSamples` grades one run several times; it isn't the same thing.
- **A docs preview** (their `--base-url`) is `fix -case <id> -pages <url-prefix>=<dir>`: the built pages served in
  place of the live ones, against the same recorded web. **`attach_mcp`** is a `World.MCP` server, remote, with a
  credential for an account made for evals and its `Header`.
- **Results in their format:** `sax.Main` returns the exit code when it's done (their `main` can write their
  results file before `os.Exit`), and there's no hook inside a run; or write it in a post-step: their `run` starts
  the suite's command as a child process, waits, then reads the run folder with `github.com/standardax/sax/results`:

  ```go
  cmd := exec.Command("go", "run", "./cmd/<vendor>", "run", "-case", id, "-n", "3", "-run-dir", dir)
  _ = cmd.Run() // exit 1: a run couldn't be made; 3: a spend cap stopped runs; failed runs are results (exit 0)
  sel, _ := results.LoadSelection(dir) // what ran, what was skipped or stopped, and why
  runs, _ := results.Walk(dir)         // every run folder: r.Record, r.Verdict, r.Passed()
  ```

  The types are the files' own ([schemas](../run/schemas.md) has the formats); don't declare your own copies. `selection.json` at its top ([the run folder](../run/results.md#selectionjson)) lists the
  cases selected, those skipped with each reason (`kind` `skip`, `refused` or `budget`), the runs that errored and
  the runs a spend cap stopped: that's their "couldn't run" list, with no need to run `list` again. Each run's
  `verdict.json`, with `record.json` beside it (the harness, model, and `cost_usd`, which is `agent_usd` plus the
  judge's `judge_usd`; read the two, not `cost_usd`, which older records filled differently), gives each assertion's
  `group`, `pass`, `role` and `reason` for their fields. sax's built-in price table has the default models (Claude
  Code's, Codex's `gpt-6.2-sol`, agy's, the judge's `claude-opus-5-5`); give `-prices <file>` (USD per million tokens,
  `{"<model>": {"input", "cached_input", "output"}}`, laid over the built-in table) for any other model. A run with
  `Limits.USD` or a suite budget whose model has no price is refused rather than counted as $0.
  The judge's spend can be many times the agent's.
