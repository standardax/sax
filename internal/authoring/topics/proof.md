# What proves a case

## Rules

- Every case needs a fact that proves it (`V-NO-PROOF`); `reply_mentions`, `not: true` facts, `expr` and metrics
  never prove.
- Without an exercise, the vendor's answer to the agent's own request (with content) or a `state` transition after
  the agent's write proves it.
- With `exercise: run`, only the exercise's evidence tied to `{{run.token}}` proves (`V-UNCORRELATED`).

## Detail

There are no case kinds. What a case proves is decided by its facts and where their evidence comes from:

- **No exercise** (a question, a change with the vendor's API): an agent's request whose answer matches content
  (`reads`/`calls` with `body:`), or a `state` transition sax reads before and after, proves it. `reply_mentions`
  decides but never proves.
- **`exercise: run`** (a case with a starter `repo`, or a `local` one): sax stops every agent process, starts the
  app itself and tries it with a per-run value the agent never saw (`{{run.token}}`, 16 lower-case letters and
  digits, so it fits a vendor's short fields). Only that exercise's evidence proves: `app_calls` whose sent request
  carries the token, a `state` transition tied to the token (`V-UNCORRELATED` otherwise), or an `app_state` file the
  app changed during the exercise whose match names the token (`W-APP-STATE-UNTIED` otherwise: it decides but doesn't
  prove). `response` checks the app's answer but never proves, except in a `local` case, where a 2xx answer whose body
  holds `{{run.token}}` (`body: {ref: '{{run.token}}'}`) proves it; in a local case `criteria` may cite that answer (`exa:`) too. A starter app with no exercise
  is refused (`V-REPO-EXERCISE`): add `exercise: run`. So is a case that prepares a workspace (`prepare`) or points
  `env` at a local app (`PORT`, `localhost`) with neither a starter repo nor an exercise (`V-APP-NO-EXERCISE`), and
  setup files sax can't look through whole (`V-SETUP-FILES`).
- **`exercise: prompt`** (a follow-up asking the agent itself to try the work, when the app can't be started by one
  fixed command): its calls can't be told from a script the agent ran, so only `criteria` prove it; `app_calls` then
  reads the agent's calls in the `exercise` and `retry` turns and decides without proving. Without `criteria` its runs
  aren't graded (`W-PROMPT-NO-PROOF`).
- **`retry: true`**, on either exercise, adds one retry turn when a verify fact on the conversation (the agent's
  calls, its reply) doesn't hold; a case with none is refused (`V-RETRY-NOTHING`), as is an `exercise: run` case whose facts all read
  the exercise.
- Not yet (`V-NEEDS-ENGINE`): a key with `role: exercise`.
- **`criteria`**: a judge reads a structured evidence pack and must cite it (the vendor's answers: it counts as reading
  the vendor). Use it only where no fact can say it, with a comment saying why. Its passes are reported apart:
  judge-only, or judge-dependent beside a fact. Under `advise` it decides nothing and runs sax's conversation judge
  instead (3 samples, no evidence pack or citations): it calls the model only when a judge key is set, and that
  spend counts toward the run's judge spend and `-max-usd`.

Every pass in `report.json`'s summary has a basis: `fact`, `judge_dependent`, `judge_only`, `legacy` (a verdict from
before sax recorded proof) or `unknown` (a proving kind of evidence sax can't place beside a fact, or a deciding check
under a branch or `when` arm in a verdict written before sax recorded whether a judge chose the arm). A deciding check
under an arm a judge chose (a judged `when`) makes the pass judge-dependent; under arms code chose, it counts as a fact. The fact-only rate (fact-proved passes of the graded attempts) is in that summary,
which the full check and `sax-check report` write. A case nothing proves is refused (`V-NO-PROOF`).
