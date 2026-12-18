# Proposal: one verb set for the sax CLI

Status: proposal, for review. Nothing here is built yet.

The pillar rename made Discovery, Preference and Experience the CLI's top level. The help is still 36 lines and
about 30 commands, and each pillar has verbs of its own (`discover probe`, `preference run`, `experience fix`). This
proposal starts from what a user wants to do and gives that the fewest words.

The bar: a new user reads `sax --help` and knows what to type within 30 seconds.

## What users want to do

The users are a vendor's engineers (directly or through their coding agent), the people who maintain the config,
and CI.

1. Is this machine ready?
2. Is my config right?
3. How do agents do with my product: all of it, or one pillar?
4. Does my change help, before I ship it?
5. What did that run find, and why?

CI asks question 3 with a threshold.

## The proposal in one table

Each question gets one verb. The verb comes first, and the pillar is an optional word after it.
The same three verbs mean the same thing in every pillar:

| Verb | Discovery | Preference | Experience |
|---|---|---|---|
| `check` | the probe: site, docs, `robots.txt`, `llms.txt`, OpenAPI, MCP (free) | the pick study: open prompts and head-to-heads | the cases or tasks: keyed, `--keyless` or `--signup` |
| `test` | the probe, against live and against the change | paired pick runs, live pages against changed pages | paired runs of a case, live against the change (today's `fix`) |
| `report` | what the run found, and why | the same | the same |

`doctor` and `validate` answer questions 1 and 2 and take no pillar.

## `sax --help` today

```text
usage: sax-check <command> [flags]   (sax-check <command> -h lists a command's flags)

Discover: can agents find and start using the product?
  discover probe       the static probe: site, docs, robots.txt, llms.txt, OpenAPI, MCP (free)
  discover keyless     agents run the tasks without a key: how far they get
  discover crawl       crawl the product's pages into inventory.json (crawl credits)
  discover inventory   read a saved inventory
  discover brief       read the product for an authoring brief: brief.md and brief.json (free)

Preference: do agents pick it?
  preference run         the pick study: open prompts and head-to-heads
  preference reclassify  classify a pick run folder's answers again

Experience: can agents do the work?
  experience run       the cases (a config suite) or the tasks with the key (a vendor.json)
  experience fix       try a change against the baseline
  experience validate  check the cases offline (-live: against the product; -judges: the judges)
  experience manifest | plan | list | outcomes | samples

Config and results:
  config check|expand|flatten|schema   offline config tools
  test                 the config's own tests, offline
  report               the run folder's report; report rebuild writes a check's report again
  judge | pin | accept | mcp-auth
  live-notice          the live-key notice for a command's credentials and cap
  doctor               what a run needs, checked: Docker, images, keys (--for a pillar)
  instructions         how to write a config (sax-check instructions <topic>)

Every command takes --format json (stdout one JSON document, stderr one error envelope) and
--non-interactive (also on under an agent with no terminal: a prompt is an error naming its flag).

The full check (probe, keyless runs and the pick study; -keyed with the key):
  sax-check -config vendor.json [flags]   (sax-check -h lists its flags)
```

## `sax --help` proposed

```text
sax measures how coding agents do with your product.

  sax doctor                  is this machine ready? Docker, images, keys
  sax validate                is sax.yaml right? checked offline, spends nothing
  sax check [pillar]          how do agents do? no pillar checks every pillar the config has
  sax test [pillar] <change>  does a change help? live against the change, before you ship it
  sax report <folder>         what a run found, and why

Pillars:
  discovery    can agents find the product and start? (free: no agents run)
  preference   do agents pick it over the alternatives?
  experience   can agents do the work? (keyed by default; --keyless, --signup)

A change: --pages <dir|url>  --skill <dir>  --package <ver>  --shim <file>  --files <dir>

Before you spend: --dry-run shows the plan and its cost and runs nothing. --max-usd caps the spend.
In CI: sax check --fail-on <metric>

More: brief  crawl  record  pin  auth  config  help <topic>
```

The proposed help is 22 lines, the current one 36. The first five lines answer the five questions.

## Why `test`, and not `fix`

`fix` names the hoped-for result. That holds for Experience: paired runs of a case show whether the change made
agents finish it. For Discovery and Preference it can't always hold. Agents answer from what the model remembers,
and some harnesses read pages on the provider's side, out of sax's reach. A Preference run can show that agents
who read the changed page picked the product more often. It can't show that the change won the market. The verb
should name the method, which is the same in all three pillars: run live and the change side by side, then
compare. The report says what was proved and what the run couldn't reach.

| Verb | Reads as | For | Against |
|---|---|---|---|
| `test` (proposed) | `sax test preference --pages ./preview` | short; names the method; the same claim in every pillar | close to `check`. The help separates them: `test` needs a change and refuses without one |
| `experiment` | `sax experiment preference --pages ./preview` | the most exact word for a controlled comparison | long, and `sax experiment experience` stutters |
| `fix` (today) | `sax fix preference --pages ./preview` | matches today's `experience fix`, the `sax-fix` skill and the docs on fixes | claims an outcome that Discovery and Preference can't always show |
| `compare` | `sax compare preference --pages ./preview` | literal | `report --compare` already compares two saved runs |

The `sax-fix` skill becomes `sax-improve`, after the docs' `improve` section. It covers the whole loop: find
why agents fail, change the vendor's real files, then `sax test`.

## Where today's commands go

| Today | Proposed | Why |
|---|---|---|
| `sax-check` | `sax`, with `sax-check` kept as an alias | one name for the product |
| the default check, `-config F` | `sax check` | the most-used command gets a name |
| `discover probe` | `sax check discovery` | Discovery's whole test is the probe: free, no agents |
| `discover keyless` | `sax check experience --keyless` | agents doing the task is Experience; Discovery stays free |
| `preference run` | `sax check preference` | the pick study is how Preference is checked |
| `experience run [--accountless]` | `sax check experience [--signup]` | "sign up" is plainer than "accountless" |
| `experience fix` | `sax test experience` | see above |
| `experience validate`, `config check`, `test` | `sax validate` (`--live`, `--judges`) | three ways of checking the config before a run |
| `experience list`, `live-notice`, `-estimate-only` | `sax check --dry-run` (`--list`) | all ask "what would this do?" before it spends |
| `report`, `experience outcomes` | `sax report` (`--outcomes`) | both read a saved run |
| `report rebuild` | `sax report` writes the report again from the saved run | one command for a saved run |
| `judge`, `report rebuild -rejudge`, `preference reclassify` | `sax report --regrade` | grading a saved run's answers again; it estimates first and keeps to `--max-usd` |
| `discover brief` | `sax brief` | it reads the product to help write the config, so it's an authoring step |
| `discover crawl`, `discover inventory` | `sax crawl`, `sax crawl --read <folder>` | a crawl collects pages and grades nothing |
| `experience record` | `sax record` | |
| `pin`, `accept` | `sax pin`, `sax pin --accept <folder>` | both write `sax.lock` |
| `mcp-auth` | `sax auth mcp` | |
| `experience manifest`, `plan`, `samples`, `config expand`, `flatten`, `pack`, `schema` | `sax config …` | tools for config authors |
| `instructions <topic>` | `sax help <topic>` | one place for help |

## Other words

| Use | Stop using |
|---|---|
| Discovery, Preference, Experience, as nouns everywhere | `discover` as a verb; Find, Choose, Sign up, Connect and Run as report headings (they become labels on checks); the README's four "modes" |
| config (`sax.yaml`; `vendor.json` is the old form) | suite and config suite, for a config |
| case, everywhere (a v1 task reads as a case) | task, for the same thing |
| run folder | fix folder, pick folder, run dir |
| `--fail-on discovery.*`, `preference.*`, `experience.*` | `discover.*`; keyless reach moves to `experience.*` |
| `summary.pillars` in `report.json` | `summary.picked`, `summary.succeeded`, once `--fail-on` reads the pillars |
| `--long` flags in docs and help | a mix of `-config` and `--format` |

## `test` in every pillar

`sax test <pillar>` is opt-in. It estimates first, stays under `--max-usd`, and runs the most rigorous comparison
the pillar allows.

- **Experience:** today's `experience fix`, unchanged. Paired runs of a case until a sequential test settles it,
  or until `-n` pairs.
- **Discovery:** probe live and the change once each, and list the checks that changed. The probe has no
  randomness, so one run of each is an exact before and after, and it's free. Work needed: probe a preview as if
  it were production (ignore the preview's own `robots.txt`, map its links back to production, count its host as
  the vendor's). Checks of the edge (TLS, bot blocking, redirects) count only when the preview sits behind the
  production edge, and the report says when it doesn't.
- **Preference:** paired pick runs, with the same prompt and harness, on live pages and on changed pages. A pick is
  a yes or a no, so `fix`'s paired sequential test applies unchanged: a pair is a win when the changed run picks
  the product and the live one doesn't.
  - Cost: going from 20% to 40% pick share, a pair is a win 32% of the time (0.4 × 0.8) and a loss 12% of the time
    (0.2 × 0.6). That takes about 81 pairs at a fixed size, or about 155 with the stopping rule: 310 runs per
    prompt per harness. A 10-point gain takes about 630 pairs. `--dry-run` shows this before anything runs, and
    the run cap has to go well past `fix`'s 20 per arm.
  - Reach: only pages that agents open through sax's proxy. A run can't change search ranking or what the model
    remembers, and it can't reach pages that the provider reads on its side. The report lists which harnesses saw
    the changed pages.

## Names already in use

The pillar-first forms are new, but callers already depend on some of them. The sooner this is decided, the
fewer of them move:

- **The hosted service** runs `sax-check experience run|fix|validate`, names a run's part `experience` or
  `preference`, and shows Discovery, Preference and Experience tiles. The pillar names stay. The command forms
  move, and "fix runs" become test runs.
- **The skills:** `sax-fix` and its loop, and `sax-setup`'s and `sax-author`'s command lines, which follow the
  pinned release's forms.
- **CI configs:** `--fail-on discover.*`.
- **The docs:** the commands table, the improve section and the README's modes.

## Moving over

- Both older sets of forms, the original ones and the pillar-first ones, keep working for one minor release. Each
  prints a `note:` that names its new form, as the old forms do today.
- Do it before the release that removes the original forms, so users relearn the commands once, not twice.

## Open questions

1. `test`, `experiment` or `fix`?
2. Should `report --regrade`, a paid action on a command that mostly reads, be its own verb? It estimates first and
   keeps to `--max-usd` either way.
3. With no pillar named, which pillars does `sax test` run: every pillar the change reaches, or Experience only?
4. `test preference`: which harnesses count at first (those whose page reads pass through sax's proxy), and what
   run cap?
