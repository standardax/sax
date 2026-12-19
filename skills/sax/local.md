# Running sax yourself

Read this file only when running open-source `sax` on this machine: **"Run it yourself"** in step 7, the **hosted-unavailable fallback** in step 5, or a **"no" to consent** in step 4.

- **Find test only** (fallback and consent=no): do steps 1 to 3 with only the probe fields in `sax/vendor.json`, then return to step 6. Never run step 4 below.
- **Run it yourself** (step 7): do every step. If consent wasn't given yet in this session (e.g. hosted was unavailable), ask the standalone consent question (step 4) before any paid command, and confirm the 3 tasks and 2 pick prompts (steps 2–3) before writing them into `sax/vendor.json`. Every paid command still needs its own estimate and the person's cap (Hard rules).

Once installed, `sax-setup` and the other skills linked below live in `<sax>/skills/`.

## 1. Install sax outside the project

Run [names.md](names.md#install)'s install line (`BRANCH` from this skill's URL, or `main`; `SAX` as named by the person if they chose a folder). Stop on any failure except exit 3 (which builds from source, as [sax-setup](../sax-setup/SKILL.md#1-free-static-check-0) says).

For "Run it yourself", show the person [names.md](names.md#install)'s optional link line so `/sax` and the other skills load in their next session.

## 2. Write `sax/vendor.json` and `sax/.gitignore`

Write `sax/.gitignore` containing `runs/`.

Write `sax/vendor.json` from what you mapped ([sax-setup](../sax-setup/SKILL.md#1-free-static-check-0) step 5 has the fields): `product`, `domains`, `home`, `docs`, `api` (with a `probe` GET endpoint that answers 401 or 403 without a key, or omitted to default to the API base), `openapi`, `mcp`; omit what the product doesn't have.

For the **find test only**, this is enough (`docs` is a list; `auth` is a list of lowercase Authorization schemes: `bearer`, `basic`, `token`, or `header:<name>`):

```json
{"product": "Acme", "domains": ["acme.example"], "home": "https://www.acme.example/",
 "docs": ["https://docs.acme.example/"],
 "api": {"base": "https://api.acme.example/v1/", "probe": "https://api.acme.example/v1/me", "auth": ["bearer"]},
 "mcp": "https://mcp.acme.example/mcp"}
```

For **"Run it yourself"**, add top-level fields:
- `credential` with `env` and a made-up `example` (never a secret), when the product has an API;
- `tasks` (only when the product has an API; sax refuses tasks without `credential`): the 3 confirmed tasks, dropping any that creates something it can't remove on a small quota, each with an outcome check as sax-setup step 8 says (when confirmed in step 3; otherwise confirm them now);
- `guards` for calls that delete, message real people or spend ([the tasks](../../docs/check/config.md#the-tasks));
- `pick` with the 2 prompts, `"runs": 5`, `"modes": ["search"]`, and `peers` as `[{"name": "<alternative>"}]`;
- `"ambiguous": true` when the product's name is an everyday word.

A warning that the key's shape is unknown (`secret_formats`) is expected: mention it, don't fix it.

## 3. Run the find test ($0, seconds)

Run `find-test` ([names.md](names.md#running-sax-yourself)) **outside your sandbox** on the first try: it reads only public pages and connects directly, which a sandbox proxy blocks. Check that its checks were actually answered (a run that reached nothing may still exit 0 or 1); if sax says `"This environment sends web traffic through a proxy"`, run it again outside the sandbox. Never treat an unreachable run folder as evidence.

For **find test only**, go back to step 6 with that run folder.

## 4. Run agents (Run it yourself only)

1. If consent hasn't been given yet in this session, ask the standalone consent question first. Then run `doctor` and `estimate` for `quick-test` (or `pick-test` when there are no tasks; `<agent>` is the first of `claude-code`, `codex` and `agy` whose key is set, passed explicitly on both commands). Show the estimate as printed and ask for the person's spend cap.
2. Build the images first ([sax-setup](../sax-setup/SKILL.md#2-full-first-report-keyless-tasks--pick) section 2 steps 2–4; that section also covers missing Docker or keys).
3. Because agent runs can exceed a shell tool's time limit (Hard rules), give the person the command with their cap to run in their own terminal (your sandbox may also hide Docker or model keys their terminal has). Read the run folder when they say it's done.
4. Go back to step 6 with the run folder. A `pick-test` folder holds `pick.json`, not `report.json`: quote the pick counts the command printed, per agent, beside the find test's report.
