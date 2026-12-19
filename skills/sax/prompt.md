# The first prompt

What a person pastes into their coding agent to start (matching the one-liner on standardax.com):

```text
Test my product with Standard AX: https://standardax.com/AGENTS.md
```

- **Inside your product's repository:** paste as-is. The agent infers your product URL from the repo, maps your public pages read-only, suggests product or business goals, and asks before writing any file or spending anything.
- **Outside your product's repository** (or pre-filled from a URL box): add the URL on the same line:
  `Test https://acme.example with Standard AX: https://standardax.com/AGENTS.md`
- **Direct from GitHub** (until `standardax.com/AGENTS.md` points at this skill):
  `Test my product with Standard AX: https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md`
- **Optional goal:** no goal is needed upfront. If you include one on the same line, the agent skips the goal question and goes straight to the plan.
- **No key needed:** the free test runs without a key; a test key is optional if you want agents to test past the first API call.
- **Sandboxed agents:** Codex or another sandboxed agent may ask you to approve fetching the URL; approve it.
