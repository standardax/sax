# Picking up earlier work

Read this file when the project already has a `sax/AGENTS.md`. Read that one first, then go by the status it shows. Editing files needs no consent; running agents or a new test asks for consent again.

If `sax/AGENTS.md` holds a report link, print files.md whole and set up `sax/`'s ignore rules first (`sax/.gitignore` lists `report-link.txt` and `runs/`), then move the link to `sax/report-link.txt` and take it out of `AGENTS.md`. If that `AGENTS.md` was ever committed, tell the person the link is in git history, where anyone who can read the repository can open the report, and you can't revoke it.

## A finished test

Read `sax/report.md` and `sax/findings.json`. They stay the record even if the service's link expired; say so in one line if a call fails. Summarize in two lines what was tested, the top fix, and their last choice if any, and give the report's address (`cat sax/report-link.txt`) when that test has a report page. Then ask: **go on** (step 7's reply words, omitting what's done), **check again** (the same test) or a new test (step 1).

For **go on**, print results.md whole for which reply words apply, then next.md once they choose one. For **check again**, or when they open with another reply word, print next.md whole and follow it; with `try later`, print closed.md whole. For a new test, print plan.md whole.

## A hosted test in progress

This holds whatever files are there: the person hasn't seen its results yet.

1. **Run this command first and exactly,** never one of your own, from the project's root, with the folder you downloaded the skill's files to:

```sh
T=$(mktemp -d "${TMPDIR:-/tmp}/sax-test.XXXXXX") && cp "<that folder>/wait.sh" "$T/"
if grep -q '^echo "still running' "$T/wait.sh"; then sh "$T/wait.sh" link; else echo "wait.sh is missing or cut short: download it again"; false; fi
```

   It prints their report's address, then the folder its newest results go in, then waits up to 25 minutes, with a line for each part that finishes. If it finds no saved address (git ignores the file), say so, and ask for the one they got at the start, to save there, or offer a new test.
2. **Tell them you found their test,** with that address in full on its own line. Read none of the product's pages before the results are in. Wait as your harness allows:
   - **It starts a new turn by itself when a background command ends** (Claude Code, Antigravity): run the command in the background with a limit, `link 540` for Claude Code, read its first lines, and end your turn on that message.
   - **It hands back a command that's still running** (Codex): stay in the turn and read its output every 2 minutes or so (an empty `write_stdin`, never a `sleep`).
   - **It stops a command at a time limit:** add a shorter one, `link 100`.

   `still running` means run it again. When it can't read the test, wait a minute first; after 3 times in a row, tell the person what happened, and that the address stays theirs to open. After about 25 minutes altogether, on "stop", or when it can't be read any more, go on with the stages that landed in `report.json`, if any (item 3).
3. **When the test ended,** print results.md whole and do steps 6 and 7, without posting (the write token is gone) and without `hosted-file` (use the `cases` summary), unless you still have the test's first temp folder. When `sax/report.md` is already there, it covers only the stages that had finished: bring it and `sax/findings.json` up to date, and say the findings on the report page are the earlier ones. Delete `sax/send-key.sh` and `sax/runs/key-link.txt`, if they're there, whenever `data.key.state` isn't `awaiting`.
4. **When only the key is missing,** do the same with the stages that landed, say the results aren't final yet, and put `use` in `not_tested`. The test stays `in progress`. When `sax/send-key.sh` and `sax/runs/key-link.txt` are both still there, add one line to the closing message: they can still run `bash sax/send-key.sh` in their own terminal, until an hour after the test started. Never run it yourself.

**It ends with step 7's closing message, the report's address written out in it,** never with the choice a finished test gets.

End of resume.md
