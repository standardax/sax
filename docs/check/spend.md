# sax-check: spend and exit codes

Read this when you set `-max-usd`, read sax-check's estimate, or script around its exit code. The flags are in
[sax-check](README.md#flags).

## The estimate

sax-check prints an estimate before any agent runs, and exits 3 when it's over `-max-usd` (default $10) unless you
pass `-yes`. It's an expected figure, not a bound: `-max-usd` is the bound ([the cap](#the-cap)). Pass `-estimate-only`
to validate `vendor.json` and print the estimate without creating `-run-dir`, probing the network, calling Docker or
checking keys (exits 0 whether the estimate fits `-max-usd` or not; `-json` prints structured totals).

- **With history:** once `-run-dir` holds runs from an earlier check, each run is estimated at the mean of what runs
  of its kind spent there: a task run by mode and harness (never above its cap, `limits.usd`), a pick run by
  harness and mode (plain, search, research), its classifier included. Runs whose spend is unknown, or that spent nothing, aren't history.
- **Without:** a task run counts at its cap. A pick run counts at $0.07 for the agent plus a typical classification
  (one call on a 6 KB answer) at the classifier's price, about $0.03 on Opus 5.5, so about $0.10 in all. The $0.07
  comes from measured pick runs: Claude Code on Sonnet 5.5 spent about $0.04 an agent run and $0.054 with its Opus 5.5
  classifier. Runs on a larger model cost more (Opus 5.5 agents about $0.22 a run); the estimate learns that from
  the run folder's history, and the cap holds either way.

The line says which parts are which: `estimate about $1.00 (10 pick runs $1.00 (agents $0.70, classifier $0.30); cap
$10.00)`.

## The cap

`-max-usd` is the most the agent runs of one invocation spend, agents, judges and the pick classifier together.

- Each step (a mode and harness's task runs, then the pick study) runs with what's left of `-max-usd` as its suite's
  Budget. What's left counts this invocation's runs only: runs already in a reused `-run-dir` don't count against it.
- The pick classifier's spend counts against it before it happens. A pick run starts only when what's left is more
  than its classifier's most (two calls, the second a retry, each the classifier's prompt with the study's catalog
  and an answer of up to 24 KB, at the classifier's price), and its agent may spend what's left less that. With
  `-parallel`, the last runs run fewer at once, each with a share of at least twice that where it can, rather than
  stop with money left. A classifier model with no price is refused under a cap (env-precheck refuses it first).
- Each run's spend is checked after each turn, so a run can still pass its share by its last turn (a pick run is one
  turn), and an answer over 24 KB can cost its classifier more than was held.
- A run whose agent, judge or classifier model has no price spent an unknown amount, so no later step starts after
  it; nor after a step that ended abnormally (killed or crashed), whose runs in flight saved nothing.
- A step skipped because `-max-usd` is spent is a warning, and sax-check exits 3. `-max-usd 0` runs nothing paid.

## Exit codes

The same contract as `sax.Main`'s ([exit codes](../run/README.md#exit-codes)). Whenever a report is written, the
reason for a non-zero exit is in its warnings, at the top of the text report and in report.json's `warnings`.

- **0:** the report is written (findings are results, not failures), `-estimate-only` printed the estimate, or `-h` printed the flags.
- **2:** a bad config or flag, said before the probe: a `-model` a harness can't use, a `-judge-provider` that isn't a
  text provider or has no default model without `-judge-model`, a `-judge-model` of another provider than the
  classifier's (`-judge-provider`, else `sax.lock`'s judge provider, else Anthropic), a classifier model with no price
  (unless `-max-usd` is 0), `-keyed` without
  `credential.secret`, or a `-sax-dir` that isn't a sax checkout (not required under `-estimate-only`).
- **3:** the estimate is over `-max-usd` (nothing runs and no report is written), or a step was refused for cost
  (the report is written).
- **1:** anything else, the report still written:
  - env-precheck failed (a key unset, a model unpriced, the sandbox image lacking a tool, the proxy not building);
  - a step failed or was interrupted;
  - every run of a step, or of one harness in the pick study, ended incomplete or unclassified, so none has a result (the warning
    gives the first run's reason);
  - the probe couldn't reach the network: every request it sent got no answer (no network, no DNS, a proxy it can't
    use), so its results are Not tested, not findings;
  - a run folder the report can't read (the runs it could read are reported), or what the runs spent can't be
    read, in which case no later step starts.

A warning that isn't an exit code: when robots.txt on the API's host keeps the probe off the API's paths, the
report names the checks the probe left Not tested because of it (`default-client-ua`, `error_format`…), and those the
refusals agents got from the API stand in for (`auth-error-clarity`, and `error_format` as info), whose rows list
them. Allow the `sax-check` token there, or read the rest as untested.

## Interrupting

Ctrl-C (or SIGTERM) stops sax-check after the step in flight: that step's runs get SIGTERM and up to three minutes to
tear down and redact, as an interrupted `sax run` does, and no later step starts. A second Ctrl-C ends sax-check at
once; the step in flight still finishes its teardown (on Windows, it's killed).
