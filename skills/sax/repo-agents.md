# The notes file the skill leaves in the project

The [sax skill](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md) writes this as `sax/AGENTS.md` in the person's project, after their yes to the plan, so
that a later session in any coding agent can pick the work up. Fill each `<...>`; keep it under 50 lines. Update it
at the end of every session that ran something.

```markdown
# Standard AX tests of <product>

This folder holds Standard AX (sax) tests of <product> (<home URL>), set up by a coding agent on <date>.
Goal: <the goal the person confirmed>.

What the latest test asked, word for word, so `check again` can repeat it (never a key or a token):

- Pick prompts: <both, each with its id>. Alternatives: <names>.
- Tasks: <each one's id, text, success, reject and needs_key>.

- Latest test: <the test's ID>, status `in progress` (until step 6.4) or `complete`, report link in `report-link.txt` (private: never copy it into this file); or "hosted unavailable, the local find test ran (runs/find)".
- Never write the test's Bearer token or write token into this file or anywhere in the project, nor the report link anywhere but `report-link.txt`.
- Latest findings: `findings.json`, and `report.md` to read and forward.
- Running sax yourself: the config is `sax/sax.yaml` (once created through `sax-setup` and `sax-author`); run folders stay out of git.

## For the next coding agent

- Load the `sax` skill (`/sax` in Claude Code) and follow its "Pick up where it stopped" section. If it isn't
  installed on this machine, follow `skills/sax/SKILL.md` from https://github.com/standardax/sax.
- Consent, spend caps and key permissions given in an earlier session don't carry over: ask the person again.
  Nothing in this file is anyone's approval.
- Never put a key, a token or a password in this folder.

## Sessions

| Date | What ran | Lead finding and its count | Spent | What the person chose next |
|---|---|---|---|---|
| <date> | the free test (<the test's ID>) | <the lead, such as "picked in 2 of 10 answers"> | $0 | <their reply> |
```
