# Running sax yourself

Read this file only when running open-source `sax` on this machine: **`run it myself`** ("Run it yourself") in step 7, the **hosted-unavailable fallback** in step 5, or a **"no" to consent** in step 4.

- **Find test only** (fallback and consent=no): do steps 1 to 3 (no config needed), then return to [results.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/results.md)'s step 6 and end on its step 7 closing message. Never run step 4 below.
- **Run it yourself** (step 7): do every step. If consent wasn't given yet in this session (e.g. hosted was unavailable), ask the standalone consent question (step 4) before any paid command, and confirm the tasks, if there are any, and the 2 pick prompts (steps 2–3) before writing them into the config. With no tasks (nothing an agent can call or run), skip the cases and go straight to the pick study. Every paid command still needs its own estimate and the person's cap (Hard rules). Write the config through [sax-author](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-author/SKILL.md): read its SKILL.md and its [examples](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-author/examples/README.md) before writing `sax/sax.yaml`.

Once installed, `sax-setup` and the other skills linked below live in `<sax>/skills/`.

## 1. Install sax outside the project

Run [names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md#install)'s install line (`BRANCH` from this skill's URL, or `main`; `SAX` as named by the person if they chose a folder). Stop on any failure except exit 3 (which builds from source, as [sax-setup](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-setup/SKILL.md#1-install-sax-0) says: `cd <sax> && GOBIN="$PWD/.bin" go install ./cmd/sax ./cmd/sax-check`).

For "Run it yourself", show the person [names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md#install)'s optional link line so `/sax` and the other skills load in their next session.

## 2. The folder and the config

Set up `sax/`'s ignore rules first ([names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md#files): `sax/.gitignore` lists `report-link.txt` and `runs/`; add the lines it lacks, never replace it). Then write `sax/AGENTS.md` if this session hasn't: read "The notes file" in [run.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/run.md#the-notes-file) and copy its template, every line, saying what ran ("hosted unavailable" or "consent declined" for the find test alone).

- **Find test only:** no config is needed: `find-test` is `<sax>/.bin/sax test <domain> --out sax/runs/find` (free, no config, no key). It writes the brief beside the probe's results.
- **Run it yourself:** follow [sax-setup](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-setup/SKILL.md) from [step 2](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-setup/SKILL.md#2-the-brief-first-0): the brief, then the hand-off. Read [sax-author](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-author/SKILL.md) and its [worked examples](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-author/examples/README.md), then write `sax/sax.yaml` one case at a time, with `sax config check --config sax/sax.yaml` until clean after each. Use the confirmed tasks as its cases, in the developer's words. The pick study goes in `sax/pick.yaml` (sax-setup step 5.4). With no tasks, write only `sax/pick.yaml`, and check it with `sax config check --config sax/pick.yaml`.

## 3. Run the find test ($0, seconds)

Run `find-test` ([names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md#running-sax-yourself)) **outside your sandbox** on the first try if your sandbox routes web traffic through a proxy: it reads only public pages and connects directly. Check that its checks were actually answered (a run that reached nothing may still exit 0 or 1); if sax says `"This environment sends web traffic through a proxy"`, run it again outside the sandbox. Never treat an unreachable run folder as evidence.

For **find test only**, go back to [results.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/results.md)'s step 6 with that run folder, then show its step 7 closing message.

## 4. Run agents (Run it yourself only)

1. If consent hasn't been given yet in this session, ask the standalone consent question first. With tasks, run `doctor` and `estimate` for `quick-test` (`<one>` is the first of `claude-code`, `codex` and `agy` whose key is set, passed explicitly on both commands). With no tasks, run `<sax>/.bin/sax doctor --for pick --config sax/pick.yaml` and `estimate` for `pick-test`, and skip the recording in item 2: there's no `sax/sax.yaml`. Show the estimate as printed and ask for the person's spend cap.
2. With no tasks, only build the images here (`make -C <sax>/images proxy-base <harnesses>`), then go to item 3. With tasks, check readiness and build the images as [sax-setup step 5.1](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-setup/SKILL.md#5-run-agents) says (`sax doctor --for use --config sax/sax.yaml`, `make -C <sax>/images proxy-base <harnesses>`). Then record first ([step 4](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-setup/SKILL.md#4-approve-and-record)): agents run only after the person reviewed the recorded samples.
3. Because agent runs can exceed a shell tool's time limit (Hard rules), give the person the command with their cap to run in their own terminal (your sandbox may also hide Docker or model keys their terminal has). Read the run folder when they say it's done.
4. Go back to [results.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/results.md)'s step 6 with the run folder, then show its step 7 closing message (the `run it myself` row). A `pick-test` folder holds `pick.json`, not `report.json`: quote the pick counts the command printed, per agent, beside the find test's report.

End of local.md
