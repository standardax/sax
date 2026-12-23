# The first prompt

What a person pastes into their coding agent to start:

```text
Test my product with Standard AX: https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md
```

- **Short URL** (once `standardax.com/AGENTS.md` points at this skill):
  `Test my product with Standard AX: https://standardax.com/AGENTS.md`
- **Inside your product's repository:** paste as-is. The agent infers your product URL from the repo, maps your public pages read-only, suggests product or business goals, and asks before writing any file or spending anything.
- **Outside your product's repository** (or pre-filled from a URL box): name the product on the same line, so the agent doesn't have to ask:
  `Test https://acme.example with Standard AX: https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md`
- **Optional goal:** no goal is needed upfront. If you include one on the same line, the agent skips the goal question and goes straight to the plan.
- **Have a test key ready if you can:** with one, agents make real calls and you learn whether they work. Without one, the test still runs and stops at the first call that needs a key. You send the key yourself, in a private box or your own terminal, with nothing to install, so your coding agent never sees the value ([how the hosted free test works](https://raw.githubusercontent.com/standardax/sax/main/docs/hosted.md)).
- **Sandboxed agents:** Codex or another sandboxed agent may ask you to approve fetching the URL; approve it.
