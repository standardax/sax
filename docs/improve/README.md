# Measuring a fix

Read this when you want to know whether a change to the vendor's surface (a reworded API error, a docs page, an SDK
release, an agent skill) helps agents finish a case, before the vendor ships it. `fix` runs one case against the
**live** surface and against **your change**, pair by pair, and stops once a sequential test says the
difference is real, or after `-n` pairs.

This section doesn't cover writing the case ([author](../author/README.md)) or reading ordinary runs
([run](../run/README.md)). Asking agents which product they'd pick is a pick study ([pick studies](../author/pick-studies.md)).

## Recipes

**To test a reworded API error message:** write a shim, a JSON file that rewrites the vendor's matching error
response in your change's arm only, and run fix with it. Runnable: [`examples/fix`](../../examples/fix/suite.go) and
its [`shims/clearer-error.json`](../../examples/fix/shims/clearer-error.json).

```bash
go run ./cmd/<suite> fix -case use/create-invoice -run-dir fix-due-date -shim shims/clearer-error.json -n 20 -history runs
```

**To test a docs page before publishing it:** `-pages https://docs.example.com/guide/=build/guide`: files in the
folder are served in place of the live pages under that prefix. Deployed to a public preview instead:
`-pages-url https://docs.example.com/=https://pr-12.preview.example.app/` fetches them from there (a preview on
localhost or a private network is refused: runs can't reach it). **An SDK release:** `-package npm:@acme/sdk@2.1.0-rc.1`
(or a tarball or wheel). **A skill:** `-skill skills/acme` (Claude Code, OpenCode, Pi and Cursor). **A CLI change, as a wrapper on the
agent's PATH:** `-files wrappers=/usr/local/overrides/bin` ([walkthrough](cli-wrapper.md)); `-files` also places
files in `/work` or `/home/agent`. Several may be combined; each applies to your change's arm only (the live runs get
a `-package`'s released version, so only the version differs: `-no-live-package` leaves it out).

**To try your change once before paying for a fix:** `run -case <id> -run-dir trial` with the same change flags;
read it with `report -failures trial`. The run is recorded as one with a change, so `accept` refuses it.

**To see why the live surface fails first:** `report -failures <runs>` (`-json` for JSON): each failing assertion's
evidence and the raw files' paths. The `sax-fix` skill ([`skills/sax-fix`](../../skills/sax-fix/SKILL.md)) walks an
agent through the whole loop.

**To compare harnesses or models:** fix runs one harness (`-harness`, default `claude-code`); run it once per harness.

## When a shim fires, and what sax refuses

A shim fires only in your change's arm, on a response from a host inside a declared credential's scope, after token
substitution. Its `match` is checked in order: method, pattern and status first, then `request_body_contains` and
`request_header` against the request as the agent sent it (placeholders, never real values), then `body_contains`
against the live body. It never rewrites a request, and skips token URLs, the harness's own traffic, WebSocket
upgrades and blocked requests.

`fix` refuses a shim (before any run) whose `match.method` isn't one literal method (empty, `*`, a list or
`CONNECT`), whose pattern's host isn't literal or isn't inside a credential's scope, whose `match.status` is missing
(it's required), 2xx or 101, whose `respond.status` is 2xx (a shim never turns a failure into a success or changes
a success), that sets a header the proxy computes (`Content-Length`, `Content-Encoding`, `Transfer-Encoding`,
`Connection`, `Set-Cookie`), or whose JSON or template is invalid. Details: [fix in detail](fix.md#shims).

## How fix decides it has seen enough

1. A recording run (`<run-dir>/record/0`) fills the **cassette**: every page the agent reads on the vendor's hosts and
   your change's is recorded once and replayed identically to both arms, so only your change differs. Other
   hosts, and a page read again in the same run (polling), are live.
2. Pairs run one at a time, each pair's live run (`baseline/<i>`) and your change's (`candidate/<i>`) at the same
   time, on the same wording, so neither goes first. A case whose runs never overlap (`Exclusive`, a stored MCP
   OAuth token) runs them one after the other, the first chosen at random.
3. After each pair, the e-value on discordant pairs, `E = 2^m / ((m+1) · C(m, W))` (W pairs only your change
   passed, m pairs where the arms differ), decides: fix stops once `E ≥ 20`, or after `-n` pairs. Stopping at
   `E ≥ 20` keeps the false-positive rate at or under 5% however often it's checked; all wins stop at the 8th pair.
4. A run a case limit stopped (`timeout`, `turn limit`, `usd limit`) counts as a failure, except one the spend
   limit stopped after its requirements held, which keeps its verdict (a pass, unless it broke a never check before
   the stop); a pair with another
   incomplete side (stopped by `suite budget` or `vendor budget`, or one sax couldn't observe) is dropped from both
   arms.
5. It prints **What changed** first (Passed and each assertion whose rate moved, live → your change as `k/n →
   k/n`, no direction word: fix's verdict is its paired e-value; `changes` in `fix.json`, with the difference and its
   95% interval), then a checklist with `Baseline` (live) and `Candidate` (your change) columns, the difference in passes, the e-value
   and `p`, the cost, and writes `fix.json`.

Before anything runs, fix prints the estimate: the per-run cost from `-history` and the most it can spend
(`1 + 2n` runs). When the most is over `-max-usd` (default: the suite's `Budget`), or unknown
under it, it exits 3 with nothing run, unless `-yes`; `-estimate-only` stops there with exit 0. It refuses to run when the suite and your change's folder both have
uncommitted or branch changes (the frozen-cases rule: a change is measured against frozen cases).

## Deeper

- [a CLI wrapper as your change](cli-wrapper.md): `-files`, step by step.
- [fix in detail](fix.md): the cassette, packages, skills, files, page overlays, the shim format, record fields, every
  refusal and the report.
- [The proxy](../internals/proxy.md): where replay and shims hook in.
- `fix`'s flags: [flags](../run/flags.md#fix).
