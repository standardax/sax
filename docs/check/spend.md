# sax: spend and exit codes

Read this when you set `-max-usd`, read sax's estimate, or script around its exit code. The flags are in
[sax test](README.md#flags).

## The estimate

sax prints an estimate before any agent runs, and exits 3 when it's over `-max-usd` (default $10) unless you
pass `-yes`. It's what the runs are expected to cost, not a bound: `-max-usd` is the bound, the most they may spend
([the cap](#the-cap)), so set it at what you're willing to spend, not at the estimate. Pass `--dry-run` (`-estimate-only`)
to validate `vendor.json` and print the estimate without creating `-run-dir`, probing the network or calling Docker
(exits 0 whether the estimate fits `-max-usd` or not; `-json` prints structured totals, with `harnesses`,
`task_cap_usd` (the task runs' worst case, each at `limits.usd`, for a service that reserves money before a run; a
pick run has no limit of its own, and `-max-usd` bounds the whole whatever either figure says),
`skipped` and `lines`: one per harness, with its model, the provider that bills it, its task and pick runs and its
figure, its `pick_model` when its pick runs use another model (agy's), with `pick.runners` a `pick` line per pair on
the run's harnesses (its model, provider, pick runs and figure; the harness lines then carry task runs only), and
one for the pick classifier's classifying, adding up to `estimate_usd`; a line's `priced` is false when the price table lacks its model; and `prompts`, each task's
wording in each mode the command would run, as text prints it after the estimate ([the wording](config.md#the-wording))). A Go program gets the same estimate from package `checkconfig`
(`checkconfig.Estimate`), given the harnesses, models, classifier and prices. The estimate counts only the harnesses that will run: without `-harness`, each default whose key variable
is set (only whether it's set is read; [choosing harnesses](harnesses.md)), so it exits 1 when none
is; pass `-harness claude-code,codex,agy` to estimate them all without keys.

- **With history:** once `-run-dir` holds runs from an earlier check, each run is estimated at the mean of what runs
  of its kind spent there: a task run by mode and harness (never above its cap, `limits.usd`), a pick run's agent by
  harness, mode (plain, search, research) and whether it had the follow-up the study now asks for, each only from
  runs of the model it will use (a `pick.runners` pair's; else `-model`, else `sax.lock`'s, else the harness's
  default (Gemini 4 Hydrogen for agy's pick runs), else the one it's known to
  choose; a date suffix or a chat provider prefix such as `anthropic:` doesn't make another model, an alias such as
  `sonnet` does). A pick run's classifying is always priced at the classifier it will use, as without history; a task
  run's judge model isn't compared. Runs whose spend is unknown, or that spent nothing, aren't history.
- **Without:** a task run counts as a typical run at its harness's model's price, never above its cap (`limits.usd`),
  and at its cap when the model has no price: about 140k cached input, 30k fresh, 4k output and 2 web searches, more
  than about 98 in 100 of about 650 measured task runs cost (the dearest, a Codex run, cost $0.23) (about $0.13 at Sonnet 5.5's and GPT-6.2 Sol's prices, $0.27 at Opus
  5.5's). An agy task run counts 6 times those tokens (about $1.19 at its default model's price): its measured runs cost
  $0.29 to $1.25 on tasks where Claude Code's cost about $0.05. The line gives the expected figure alone (`4 task runs
  $0.54`): set `-max-usd` at what you're willing to spend, which can be more. A pick run counts as a
  typical run of its mode at its agent's model's price (a `pick.runners` pair's; else `-model`, else `sax.lock`'s,
  else the harness's default; agy's pick runs default to Gemini 4 Hydrogen),
  plus a typical classification (one call on a 6 KB answer, about the 90th percentile of measured classifications)
  at the classifier's price, about $0.03 on Opus 5.5. The typical run's tokens come from measured pick runs: plain
  about 20k cached input, 6k fresh and 1k output; research 90k, 12k and 4.5k; search, when the study has a starter
  repository (`pick.repo`, where agents set the project up), 130k, 19k and 5k, and without one, where agents
  answer, 30k, 18k and 2k (more than every measured search run without one read and wrote). Search runs with a
  repository and research runs count 3 web searches each (measured research runs searched about 2.5 times), and
  search runs without one 2, at the model's search fee ([web search fees](#web-search-fees)). A follow-up adds a
  turn of 45k, 1.5k and 1.4k, and a second classification that reads the answer and the follow-up. At Sonnet 5.5's
  and GPT-6.2 Sol's prices a search run is about $0.08 without a repository and $0.13 with one ($0.02 and $0.03 of
  it searches), and a plain one $0.02; at Gemini 4 Neon's (input, cached input and output $3.00, $0.15 and $15.00
  per million tokens, $14 per 1,000 searches) about $0.12, $0.19 and $0.04 (or $0.06, $0.12 and $0.02 on Gemini 4
  Hydrogen, $1.50, $0.075 and $7.50), though agy's output counts its thinking, so its runs can cost more until
  history exists; at Opus 5.5's, a search run is about $0.14 without a repository and $0.23 with one. sax
  runs three harnesses by default (`claude-code,codex,agy`), each whose key is set; pass `-harness` for a subset to
  spend less. An agent that writes code spends more (measured up to $0.26 a search run on Sonnet 5.5); the estimate
  learns that from the run folder's history.
  A model the price table lacks counts at a flat figure by mode, and the line says so: $0.07 a plain agent run, and
  another mode's scaled from it by its typical run (about $0.23 a search run without a repository, $0.38 with one).
  The cap holds either way. A pick study without `modes` runs search, so its runs are search's (plain's on a
  harness with no web search of its own).
- **The steps' own lines:** each step sax runs prints its own estimate too, an expected figure priced as sax's
  `run` and `pick` price theirs (the step's folder's runs, else a typical run at the model's price,
  [refused for cost](../run/running.md#refused-for-cost)), so it can differ from sax's by a few cents. sax
  passes each step `-yes` once its own estimate fits `-max-usd` (or with `-yes`), so a step's own line never refuses
  it: what's left of `-max-usd` caps it, each run able to pass its share by its last turn ([the cap](#the-cap)).

The line says which parts are which, and which harnesses it counts and skipped: `estimate about $1.00 (10 pick runs
$1.00 (agents $0.70, classifier $0.30); harnesses: claude-code (skipped agy: GEMINI_API_KEY isn't set); cap $10.00)`.

## Web search fees

A Codex or agy run's spend counts the fee its model's provider bills per web search, apart from tokens: $10 per 1,000 on
OpenAI's and Anthropic's models, $14 per 1,000 on Gemini's ([the sources](../../internal/price/PRICES.md)). Codex's
searches (not its page opens) and agy's are charged at their model's fee, and so count against `-max-usd` like
tokens. Claude Code's reported dollars already include Anthropic's fee, so nothing is added to them. Gemini's free
monthly quota is counted as none: every search is charged, so a run under a cap never relies on a quota another run
may have used, and a run inside the quota records more than Google bills. Google bills each query a search runs,
and agy doesn't say how many each ran, so a search that ran several costs more than sax records. A `-prices` entry
without `web_search` keeps the built-in model's fee; a model the built-in table lacks has none in the table unless its
entry gives one, and each harness's fallback below applies. Codex always searches with OpenAI's own web search tool, so a Codex model with no fee (`gpt-6-luna`, or one given
in `-prices` without `web_search` or with `"web_search": 0`) is charged OpenAI's highest published fee, $25 per 1,000,
and a typical search run on it is estimated with 3 such searches (a run's admission under a cap reads `-prices`;
sax's estimate reads the built-in table, so a model only `-prices` gives gets its flat figure). agy always
searches with Google's grounding, so an agy model with no fee is charged Google's highest published Gemini API
grounding fee, $35 per 1,000, in its runs and its admission under a cap (sax's estimate reads the built-in
table, where every Gemini model has a fee).

OpenCode's and Cursor's searches run outside the model's provider, and both are charged at an estimate, so a cap
counts them. OpenCode's (on only when its own provider or its hosted search is turned on; off in sax's runs
by default) are charged at the search provider's published price for each call: $7 per 1,000 for a default search, $12 for a deep
one, $15 for any other type, and $1 per 1,000 for each result above 10. The other provider OpenCode can call costs less, and without the
user's own key both are free, so OpenCode's searches record more than they cost. Cursor bills its web and X
searches on the account's plan; each is charged at the model's `web_search`, else at the higher of OpenAI's and Google's
published fees, $35 per 1,000, an explicit `"web_search": 0` included. A typical search run on Cursor is estimated with 3 such searches:
$0.11 more when its model's price has no fee (a run's admission under a cap reads `-prices`; sax's estimate
reads the built-in table, where Cursor's models usually aren't, and uses its flat figure). Runs recorded before sax charged the fee don't include it, so an estimate
from their history expects less; the cap still counts each new run's fees.

## Long prompts

Claude Haiku 5.5 and OpenAI's GPT-6.2 Sol, GPT-6.1 Sol and GPT-6.1 Terra bill a request whose prompt is long at
higher rates, for the whole request: Haiku over 100,000 prompt tokens at five times its rates, the OpenAI models over
272,000 at twice their input rates and 1.5 times output ([the sources](../../internal/price/PRICES.md#long-prompts)).
A prompt counts all its input tokens, cache reads and writes included. sax charges a request over the threshold at
the long rates, so they count against `-max-usd` like any tokens. It prices each request of a turn on its own where
it knows each one's tokens (the chat harness, OpenCode, Pi, and Cursor when its per-call reports add up to the
turn's); where it knows only a turn's total, the total is taken as one request's prompt, so a long turn of
short requests records more than the provider bills, never less. The judge's and the classifier's calls on one model
are all charged the long rates once any of them was long. A typical task run, research pick run, or search pick run in a study with a starter repository, on Haiku (over
100,000 tokens each) is estimated at the long rates. A `-prices` entry may give its own tier (`"long":
{"above", "input", "cached_input", "cache_write", "output"}`); one without `long` keeps the built-in model's.

## The cap

`-max-usd` is the most the agent runs of one invocation spend, agents, judges and the pick classifier together.

- Each step (a mode and harness's task runs, then the pick study) runs with what's left of `-max-usd` as its suite's
  Budget. What's left counts this invocation's runs only: runs already in a reused `-run-dir` don't count against it.
- The pick classifier's spend counts against it before it happens. A pick run starts only when what's left is more
  than its classifier's most (three calls, two tries and the retry on a missed pick, each the classifier's prompt
  with the study's catalog and an answer of up to 24 KB and up to 4,096 tokens out, and with a follow-up two more with 48 KB for the answer and the follow-up, at the
  classifier's price), and its agent may spend what's left less that. With
  `-parallel`, the last runs run fewer at once, each with a share of at least twice that where it can, rather than
  stop with money left. A classifier model with no price is refused under a cap (env-precheck refuses it first).
- A pick run also starts only when its share covers what its agent is expected to spend (the mean of its cell's runs
  so far, else a typical run of its mode at its model's price, as in [the estimate](#the-estimate)) plus its
  classifier's most. Otherwise its cell stops, and another cell that costs less can still run: with $0.15 left, an
  Opus 5.5 search run in a study with a starter repository isn't started. A model the price table lacks has no expected cost, and only the checks below hold.
- Each run's spend is checked after each turn, and the proxy refuses the harness's model calls once what it metered
  of them reaches the run's share (Cursor's aside), so a run that spends more than expected can still pass its share
  by the calls in flight then (at most 4), or by one turn (a pick run's first turn, or its follow-up). An answer whose classifying would cost more than what's left
  of its run's share isn't classified (its cell stops, a cap's stop).
- A run whose agent, judge or classifier model has no price spent an unknown amount, so no later step starts after
  it; nor after a step that failed (its exit 1: a run that couldn't be made or saved, among others), whose spend may
  not all be saved, or that ended abnormally (killed or crashed), whose runs in flight saved nothing. A step whose
  runs were all saved with their spend known, some of them incomplete only because their verdict couldn't be decided
  (no deciding check applied), doesn't stop the steps after it:
  its incomplete runs are a warning and make sax exit 1. A run sax couldn't observe whole (the sandbox, the
  world's setup, the proxy's record or the spend failed, or it was interrupted) still stops them. An unregistered
  secret-looking value the vendor's API sends is a warning in the report, never an incomplete run. Nor does a run that ended incomplete because a package registry didn't
  answer its pre-flight (an HTTP error through the proxy, a timeout, an empty or cut-short reply): its agent never
  started, so it spent no model money, its spend is known, and the proxy's record shows each failed check reached
  it and was sent on. A pre-flight failure that may be the sandbox's, the image's or the proxy's (curl couldn't run
  or reach the proxy, TLS with the proxy failed, the image has no curl, the proxy refused or never logged the
  request) still stops them, as does any other fault in the same run. The proxy's own network being down looks like
  a registry that is down, and the count below stops it. Once 3 runs in a row, across steps, failed
  the pre-flight for their registry, the registries look down for every run, and no later step starts; a step with a
  run past its pre-flight starts that count again (a run whose world checks no registry counts neither way). sax tells its steps to exit 4 for such runs
  (`SAX_UNDECIDED_EXIT`, for sax's own use); a Go suite's `test` without it exits 1, as before. Nor does a run whose turn
  the model provider refused for a rate limit, a quota or its capacity (a 429, `RESOURCE_EXHAUSTED`, `overloaded_error`
  in the harness's failed turn), when that was its only fault and its spend is known: the next harness uses another
  provider. Any other failed turn still stops them.
- Each mode's harnesses run cheapest first by their estimate (ties in `-harness`'s order), so a harness whose runs
  cost many times the others' (agy's) runs after them and can't spend `-max-usd` before they start.
- `limits.parallel` lowers `-parallel` for every step.
- `-max-usd` counts the more of what each harness reports it spent (its dollars, or its tokens at the price table)
  and what the proxy metered of its model calls, from any process in the sandbox: the agent's shell or a script it
  writes calling the provider's API with the harness's key counts too. Once the metered spend reaches a run's share,
  the proxy refuses the harness's later model calls; calls in flight then (at most 4) finish and count. Cursor's model
  calls aren't metered: they count as Cursor reports them after each turn
  ([guarantees](../guarantees.md#recording-what-a-run-keeps), "The harness's spend"). Set a spend limit for each
  harness key with its model provider (a dedicated key or project).
- A step skipped because `-max-usd` is spent, or stopped short by it (a run stopped at its share, a run not started),
  is a warning, and sax exits 3. `-max-usd 0` runs nothing paid.

## A plan's cap

A person who wants one number for several commands (a first check, a keyed pass, a fix and its proof) sets it once
as a plan: `-plan <file> -plan-usd <dollars>` on the first command creates the file (`sax/runs/plan.json`, kept out
of git), and every later command passes `-plan <file>`, on `sax test`, `test use`, `test pick` and `fix` and a Go suite's commands
alike. Each command under it is capped at what's left of the plan (or its own `-max-usd`, the lower): its
estimate must fit, its runs stop there as under `-max-usd`, and what they spent is recorded in the file, which
every command prints (`plan sax/runs/plan.json: $2.10 of $6.00 spent, $3.90 left`). Commands at once each hold their
cap while they run, so together they never get more than the plan has: a command that finds less left when its runs
start than when it was checked (another command started meanwhile) is refused (exit 3) before anything runs or is
held, and run again it gets what's left; a command killed before it settled keeps
its hold, counted as spent. A run's last turn can pass its share ([the cap](#the-cap)), so a plan can end a few cents
past its number; once nothing's left, every command is refused (exit 3). The plan ends when its money is spent or
the person deletes the file.

Some things always go back to the person, whatever's left (refused, exit 2, before anything runs or is held):

- **A model with no price**, an agent's or the pick's classifier's, or a plan whose spend became unknown (a run
  whose model had no price, a run that couldn't be saved, a step that ended abnormally).
- **A model change:** a harness and model, a judge or a classifier the plan wasn't approved for. The first command
  records them (each harness's model as its runs resolve it: `-model`, else `sax.lock`'s, else the harness's default;
  the judge and classifier flags as given); later commands may run fewer harnesses, never others.
- **A live key:** `-allow-live`, or a live credential in keyed runs. A live key runs outside a plan, with its own cap
  and notice.
- **A config change:** `vendor.json` (or, for a Go suite, its cases, pick studies and budgets), `sax.lock`, or the
  `-prices` table differ from the plan's.
- **The plan's money:** an estimate over what's left. `-yes` isn't taken under a plan, and nothing asks on a terminal.

A new number, or anything above, is a new plan: a new file, from the person. The file is a ledger on this machine,
not a lock against whoever runs sax: they can delete it, so only the person's word starts or replaces one.
`pick -reclassify` takes no plan; `judge`, `accept`, `validate -live` and `crawl` take none either and keep their own
approval.

## Exit codes

The same contract as `sax.Main`'s ([exit codes](../run/README.md#exit-codes)). Whenever a report is written, the
reason for a non-zero exit is in its warnings, at the top of the text report and in report.json's `warnings`.

- **0:** the report is written (findings are results, not failures), `-estimate-only` printed the estimate, or `-h` printed the flags.
- **1 before the probe, no report:** without `-harness`, no default harness has its key variable set (each is named).
- **2:** a bad config or flag, said before the probe: a `-model` a harness can't use, a `-classifier-provider` that isn't a
  text provider or has no default model without `-classifier-model`, a `-classifier-model` of another provider than the
  classifier's (`-classifier-provider`, else `sax.lock`'s classifier provider, else Anthropic), a classifier model
  with no price
  (unless `-max-usd` is 0), `-keyed` without
  `credential.secret`, or a `-sax-dir` that isn't a sax checkout or that a release binary refuses (under `-estimate-only`, only a
  `-sax-dir` given is checked). Or, the report
  written, a step that refused its flags, a key or its configuration before running (the step's own exit 2: nothing
  ran or spent, and the steps after it still run).
- **3:** the estimate is over `-max-usd` (nothing runs and no report is written), or a step was refused or stopped
  short for cost: what was left of `-max-usd` ran out, with every spend known (the report is written).
- **1:** anything else, the report still written (when several codes apply, 1 wins over 2, and 2 over 3):
  - env-precheck failed (a key unset, a model unpriced, the sandbox image lacking a tool, the proxy not building);
  - the keyed preflight found a setup failure or couldn't check the account ([the preflight](config.md#the-preflight)): no agent ran;
  - a step failed (no later step runs: what it spent may not all be saved) or was interrupted;
  - a step's runs ended incomplete, each saved with its spend known and only its verdict undecided, or only because a
    package registry didn't answer its pre-flight or the model provider refused a turn for a rate limit or quota (the
    steps after it still run; the warning names the step);
  - 3 runs in a row failed the package registry pre-flight (no later step runs: the registries look down);
  - every run of a step, or of one harness in the pick study, ended incomplete or unclassified, so none has a result (the warning
    gives the first run's reason);
  - the probe couldn't reach the network: every request it sent got no answer, each for want of a network (a name
    that doesn't resolve, a dial that timed out, an unreachable network), so its results are Not tested, not
    findings. A vendor host's TLS alert, certificate error, or refused or reset connection is the vendor's `tls`
    finding instead, which doesn't change the exit code;
  - the probe's deadline (`-probe-timeout`, 120 s by default) left a hard check Not tested (`tls`, `mcp-handshake`…;
    one `vendor.json` doesn't configure aside). Agent runs still run. Soft checks left Not tested, and a peer's
    deadline (`-with-peers`), are a warning only;
  - a run folder the report can't read (the runs it could read are reported), or what the runs spent can't be
    read, in which case no later step starts.

The new command forms (`sax test`, `sax fix`, `sax config record`, `sax validate --live`) change one of these: a
refusal a person could answer (the spend question over `-max-usd`, a live key's notice, an approval code, custom
prices) exits **2**, with the notice and the flags that answer it in the [output contract](output.md)'s
`data.approval`, not 3; a hard cap (`-max-usd 0`, the cap reached mid-run, a spend plan's money) stays **3**
(`R-CAP`). The old forms keep the codes above.

With `--fail-on` (CI's thresholds, [commands](commands.md#thresholds-for-ci)), two more, only once the command
itself ended 0 (a 1, 2 or 3 wins, as above): **5** too little was graded to judge a threshold, then **4** a threshold
broke.

A warning that isn't an exit code: when robots.txt on the API's host keeps the probe off the API's paths, the
report names the checks the probe left Not tested because of it (`default-client-ua`, `error_format`…), and those the
refusals agents got from the API stand in for (`auth-error-clarity`, and `error_format` as info), whose rows list
them. Allow the `sax-check` user-agent token there, or read the rest as untested.

## Interrupting

Ctrl-C (or SIGTERM) stops sax after the step in flight: that step's runs get SIGTERM and up to three minutes to
tear down and redact, as an interrupted `sax test use` does, and no later step starts. A second Ctrl-C ends sax at
once; the step in flight still finishes its teardown.
