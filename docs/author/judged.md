# Judged assertions

```go
t.Require(sax.Judge("The final reply states the total including tax and explains any substitution it made.").Advises())
```

The rubric is plain words graded against the run's turns, its trace (actions, and what the agent said between
them), the final reply, the workspace diff, and the final content, with line numbers, of the files the rubric names
(a path or its end: `src/main.tsx` finds `web/src/main.tsx`) and of small changed files. Name the files a rubric is
about, and "cite the file and line" works. `.Decides()`
and `.Advises()` override the suite's `Verdicts` for one assertion, and a case's `JudgedRole` (`sax.Decide` or
`sax.Advise`; a config case's `"verdicts": {"judged": "decide"}`) for every judged assertion of that case (its own,
not the suite's baselines'): the case's author decides whether its judge decides its verdict. `sax.JudgeSamples(3)`
takes a majority.
Reports show where a judged assertion and the code assertions in the same `t.Run` group disagree.

The judge is Anthropic's (`claude-opus-5-5`) unless the suite chooses: `sax.JudgeWith("openai-decisions", "")`
(a decision-only judge: a probability, no reason; cheap), `"openai"`, `"gemini"` (these need a model) or `"jev"`
(linked with `import _ "github.com/standardax/sax/integrations/jev"` in the suite's `main`).
`sax.EscalateJudge("openai-decisions", "", 0.9, true)` puts a fast judge in front: its answers at least 0.9
confident stand, the rest (and, with `true`, every failure of a deciding assertion) go to the suite's judge for a
reasoned verdict. Each provider reads its own key variable (`OPENAI_API_KEY`, `GEMINI_API_KEY`, `JEV_API_KEY`).
Prefer a generative judge for a deciding assertion, whose failures people read; `pin -judge-provider …` records
the choice in sax.lock.

A vendor.json task's [judged outcome](../check/config.md#a-judged-outcome), and a config case's
[outcome](../check/config-suites.md#outcome-checks-and-the-deliverable-judge), is a narrower judge: it reads the
deliverable's last run alone (its section is `deliverable`), never the conversation. A person's labels of real runs
calibrate it, never `examples`.

## How a judge grades

`sax.Judge(rubric)` is graded by a model from the host (never through the sandbox), by default Anthropic's: `POST
https://api.anthropic.com/v1/messages`, `x-api-key`, `anthropic-version: 2023-06-01`, model `-judge-model` (default
`claude-opus-5-5`), key from `-judge-key-env` (default: the provider's variable, `ANTHROPIC_API_KEY` for anthropic; `run` and `fix` with an anthropic judge of Claude Code use `-harness-key-env`). Other providers and an
escalating judge are in [model providers](../extend/judges.md). The key is never printed, logged or written. `run` and `judge`
refuse a case with deciding judged assertions when the judge can't be called (`CheckAuth`: its key isn't set, or its
secret reference can't be read), and so with a judged `Branch` or `When` condition that has a deciding assertion under
its arm or, in a `Switch`, under any of its arms, and with a `Record.Holds(sax.Judge(...))` in Drive or Check (found
in the suite's source, or reached on the empty record), which without the judge reads false; judging takes the command's context, so Ctrl-C cancels a judge's calls. The
judge gets the rubric and an evidence bundle built from the record (`internal/bundle`). The part every rubric shares
(built once per record): the turns (message and reply); the run's trace, everything the agent did and said in time
order, each labeled by kind and index in the record (`[command 0]`, `[request 9]`, `[edit 2]`, `[fetch 0]`,
`[search 0]`, `[tool_call 1]`, `[rejected 0]`, `[email 1]`, `[person 0]`, `[narration 3]`; a request's WebSocket
messages under it), then Grade's commands (`[graded "tests"]`, their exit, checks and output), harness traffic left
out and World.Prepare's requests only counted (one line: "World.Prepare made N requests before the first turn"), a
body or a narration cut to 2,000 bytes and a command's output to its first and last 1,000 bytes with the size of the
cut between them (a build's verdict is at its end); the final reply; and the workspace changes against
`StartWorkspace`: first every changed file (its state and line counts; binary, large and big git-ignored files named
only, git-ignored by the starting snapshot's rules, never the agent's own `.gitignore`, as for `Files`), then a unified diff of the text files up to 64 KiB, in path order, as many as fit in 40 KB, naming the rest.
It's capped at 150 KB. When the trace doesn't fit, every event keeps its label: bodies are cut from the middle,
down to nothing, before any event is dropped, and then events go from the middle of the trace (the first 40% and
the last 60% of the room kept), with one line naming how many of each kind were cut and their indexes. Every turn
keeps its label, the last turn whole. Each section's header names its key: `turns`, `trace`, `reply`, `workspace`,
`files`. The bundle records each section it cut to fit: the turns (turns cut, or a message or reply over its 8,000
bytes), the trace (parts below the per-item caps, command lines, events), the final reply (over 12,000 bytes), the
workspace diff (files' diffs left out, the file list cut), and a rubric's files (files over the section's limit, a
file too large, cut by lines, unreadable or binary, a name's further matches; that rubric's alone). The judge also names the sections
its answer rests on: every one that could hold what the rubric asks about. A judged assertion that passes when its
rubric isn't met (a `Never`, a `Require` of a `.Not()`, a `Branch` on a `.Not()`) is undecided when the judge says
"not met" and a section its answer rests on was cut, or when it named none (a decision-only judge, an answer
without them, naming a key sax doesn't know, or `files` when the rubric has no files section): it may rest on what the bundle doesn't show, so the run doesn't pass,
and the reason names the cut. An escalating judge's fast answer that would pass such an assertion on a cut bundle
without naming its sections goes to the fallback. This rests on the judge naming its sections honestly: a
best-effort rule, failing safe when it names none. The trace's per-item caps, and large, binary and big git-ignored
files the workspace diff names only, don't count, and a `Branch` or `When` on a judged condition still skips its arm
on "not met": give such a Switch no passing `Otherwise`. Everything the run produced is indented by two spaces and a field shown in a
label line has its line breaks escaped, so only the bundle's own lines (`# …` headers, `[kind N]` labels) start at
the margin, which the judge's prompt says. A narration isn't shown when it repeats its turn's reply: the one with the reply's text (whitespace aside),
or the turn's last narration when it comes after the turn's last action and the turn has a reply (a harness can
reword its reply: agy rewrites file links). Narrations are in no `Check` set. Then each rubric adds, in
`judgeOutcome`, a `<files>` section: the final content, with numbered lines, of the workspace files the rubric names
and of small changed files. Its candidate names are the rubric's words with a slash or an extension (URLs left out,
punctuation and a leading `./` or `/` trimmed), each matched against the workspace's file list as the exact path or
the end of one (`src/main.tsx` finds `apps/web/src/main.tsx`; `/i/v0/e/` matches no file and names nothing); a name
that many files end with shows the 3 shallowest, and git-ignored files (by the starting snapshot's rules) only an exact name. Then come the text files
the run added or changed that are at most 4,000 bytes and not git-ignored by the starting snapshot's rules, with every rubric (after the named ones, so they're never crowded out; they serve rubrics that
name none). Each file is
cut by lines at 16,000 bytes, line numbers included (and recorded as cut whenever a line is left out), the section stops at 40,000 bytes, wrappers included, and lists what it left out (the
first 10), binary files are named
only, a file that can't be read says so, and no section is added when there's nothing to show. Every field is
redacted before it's formatted or cut: with the run's redactor (the run folder's markers, `[redacted
stripe/key]`), passed through `suite.JudgeEnv` by the run and by `judge` (`SavedRedactor`), so a run's bundle
and `judge`'s over the saved run are the same bytes and the cache holds; then anything key-shaped is
`[redacted]`, placeholders and substitutes kept. Without that redactor (Drive's judging), every real value the
record knows (`newRecord`'s secrets, passed tokens included) is `[redacted]`. The judge's prompt calls the timeline the run's trace.
The judge answers
`{"pass": bool, "reason": string, "evidence": [string], "sections": [string]}`; an answer that can't be read (or a failed call) is retried
once, then the sample is undecided. A refusal that would come back the same (a 4xx other than 408 and 429) isn't
retried, a 429 waits for its `Retry-After` (at most 30 s), and a 401 (or Google's invalid or expired key, a 400 or 403) refuses the key for the rest of that judge's calls
(`GradeWithRetry`). `JudgeSamples(n)` grades n times: pass or fail by more than half, otherwise
undecided. Decided samples are cached in the run folder's `judgments.json` (0600) by sha256 of (rubric, bundle
with the rubric's files section, model, the judge's framing) for Anthropic, and of (rubric, bundle, provider/model, the
framing) for the others, whose entries also name the provider. A judge given an endpoint other than its provider's
own is keyed with that endpoint beside the model (`keyFor`): two endpoints serving one model name are two judges. The framing is every provider's prompt text, so a judge
prompt that changes makes old entries miss once rather than return a verdict made under the old prompt. The evidence
is framed between `<evidence>` tags, and a closing tag inside it is escaped, so the run's text can't end it. `judge`
grades only what isn't cached. The file also counts calls and tokens (`by_model` splits them when a provider other
than Anthropic was called; `cached`, input the provider read from its cache, is priced at the cached rate):
every call, decided or not, as it's made. An unreadable `judgments.json` is moved to
`judgments.json.unreadable` rather than overwritten; when it can't be saved, the run's notes say so (`judge cache: …`).
A run's notes say what the judge spent when it made calls.
`judge -reuse-judged` judges a saved run again with the rubric answers it already has: each judged assertion takes
the answer the run folder's earlier `verdict.json` recorded for the same rubric (its samples, or its outcome), so a
case without criteria re-runs its code checks at no model cost and with no key. A rubric it has no answer for (a
changed one, a judged `Branch` or `When` condition, which `verdict.json` doesn't record once decided, a part of an
`Either` or `Both`) is undecided, and the verdict's notes say the answers were reused. A case's criteria are never
reused: they're judged again, a model call with the judge's key, cached in `judgments.json` as any judgment is, and
a case with criteria is refused when no judge that can grade evidence is available (its key isn't set, or its
provider doesn't judge evidence). A keyless attempt's
readiness judgment (`ready_judge_runs`) is replayed only onto the very same readiness pack and rubric; otherwise
its judged parts stay unknown.

A record without a judge (`saxtest` without `saxtest.StubJudge`, offline validation) reports judged assertions "not
judged": undecided, `not_judged`. A judged assertion inside a Branch arm that wasn't taken isn't graded. A `Branch` or
`When` condition left undecided (reached, where its arm could apply) leaves unknown which requirements apply: its arm
isn't taken, and the verdict adds an undecided requirement, "the condition is decided: when …", which decides when a
deciding assertion sits under the arm (or any arm of its `Switch`), so the run doesn't pass, and advises otherwise.

`verdict.Assertion` gains `source` (`code`, `judged`), `role` (`decides`, `advises`), `role_by` (whose setting gave
the role: `assertion`, `case`, `suite`, or `default`; empty for a panic, a run failure or an undecided condition,
which decide whatever the settings, and in older verdicts), `undecided`, `not_judged`,
`reason`, `evidence` and `judge` (`model`, `samples`, `cached`). A sample has `pass`, `undecided`, `reason`,
`evidence`, and, all optional, `sections` (the keys its answer rests on), `provider` and `model` (every provider but Anthropic), `confidence` (a decision-only
provider's) and `escalated`. `measure.PrintRun` and `validate -judges` show the confidence where there's no reason. Roles: an assertion's own (`Decides`, `Advises`),
else, for a judged assertion of the case's own, the case's `JudgedRole`, else the suite's `Verdicts(code, judged)`,
else decides. When a deciding judged assertion applied and was graded in a run, `measure.PrintRun` says the verdict
was decided by an LLM judge (its models) and whose setting made it decide, and `report` says it per case
(`judge_decides`: runs, models, `by`). `Run.Passed()` counts only applied, deciding assertions;
an undecided deciding one makes the run not pass, and so does a verdict that decided nothing (`incomplete`,
[checks](checks.md#the-rules-that-matter)). `measure.PrintRun` shows each assertion's source and section (`requirement` or
`check`), its `t.Run` group, and a judged one's reason and evidence. Where, in one `t.Run` group, a judged assertion's verdict differs from
the code assertions' (all passing, or not), the verdict gets a note.

`validate` lists judged assertions as `needs --judges:` (not findings; judged requirements are exempt from the
empty-record rule offline), and reports a suite with judged assertions and no `Verdicts`, unless every case with
them sets its `JudgedRole` (a baseline's judged assertions always need the suite's), and a `JudgedRole` other than
`Decide`, `Advise` or 0. `validate -judges` grades
each judged requirement and constraint on the empty record (a requirement must fail; a constraint must not be
violated) and each `Judge`'s `Examples` (pass set must pass, fail set must fail), reporting disagreements and
undecided gradings as findings. A Branch on a judged condition isn't validated (listed under needs).
