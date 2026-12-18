# What proves a case

There are no case kinds. What a case proves is decided by its facts and where their evidence comes from:

- **No exercise** (a question, a change with the vendor's API): an agent's request whose answer matches content
  (`reads`/`calls` with `body:`), or a `state` transition sax reads before and after, proves it. `reply_mentions`
  decides but never proves.
- **`exercise: run`** (a case with a starter `repo`, or a `local` one): sax stops every agent process, starts the
  app itself and tries it with a per-run value the agent never saw (`{{run.token}}`). Only that exercise's evidence
  proves: `app_calls` whose sent request carries the token, or a `state` transition tied to the token
  (`V-UNCORRELATED` otherwise). `response` checks the app's answer but never proves. A starter app with no exercise
  is refused (`V-REPO-EXERCISE`).
- Not yet (`V-NEEDS-ENGINE`): `exercise: prompt` (a follow-up to the same agent), an exercise's `retry`, and
  `app_state` facts.
- **`criteria`**: a judge reads a structured evidence pack and must cite it. Use it only where no fact can say it,
  with a comment saying why. Its passes are reported apart: judge-only, or judge-dependent beside a fact.

Every pass is reported by its basis: fact-proved, judge-dependent or judge-only, and the fact-only rate (fact-proved
passes of the graded attempts) is always in the summary. A case nothing proves is refused (`V-NO-PROOF`).
