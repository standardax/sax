# How to test whether Claude Code and Codex can use your API

Give each agent a task a customer would do, with only what a customer would have. Then check what happened in your API,
not what the agent says happened. Run it several times on each agent, because results vary.

You can do this by hand, with your own scripts, or with an eval tool such as Standard AX (`sax`). The method is the same.

## The method

1. **Pick one real task.** For example: "Create a customer in Acme with the email test-1@example.com, then find it again
   by that email. The API key is in ACME_API_KEY." Name your product and the key's variable, since the agent has no
   other context, but give no hints about your docs.
2. **Start clean.** Use a new container with an empty folder for each run. On your own machine, the agent also reads
   your personal settings, and a customer's agent won't have those.
3. **Use a test key** for an account where it's fine to create, change and delete things.
4. **Decide what counts as a pass before you run it.** Read the result back from your API. An agent can report success
   when nothing was created.
5. **Run it at least three times on each agent.** One pass or failure tells you little. Use a new value each time, such
   as a different email, or reset the account, so a run can't trip over what an earlier one left.
6. **Read the failed runs.** Look for the first thing that went wrong: a page it couldn't read, a guessed endpoint, a
   key in the wrong place, or an error it couldn't act on.
7. **Change one thing, then compare.** Run the same task with and without the change, side by side. Runs on different
   days can differ for other reasons.

To script the runs, use these commands. They print each step, not only the final reply, so save the output:

```bash
claude -p --output-format stream-json --verbose "<task>"
codex exec --json --skip-git-repo-check "<task>"
```

By default, Claude Code denies calls that need approval in this mode, and Codex can't write files or use the network. To
let them work, add `--dangerously-skip-permissions` for Claude Code (as a non-root user) and
`--dangerously-bypass-approvals-and-sandbox` for Codex. Do this only in a disposable container that holds nothing but the
test key and the agent's own sign-in, never on your own machine.

To learn whether agents choose your product at all, ask for a recommendation without naming it. That's a separate test
from whether they can use it.

## With Standard AX

### Start with the free test

Paste this into your coding agent, inside your product's repository:

```text
Test my product with Standard AX: https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md
```

It runs Claude Code and Codex against your public docs, API and MCP server in hosted sandboxes. You don't need an
account, Docker or model keys, and it typically takes 10 to 15 minutes. Before any test agent runs, you approve the plan
and confirm that you own the product or have its owner's consent. [How the free test works](hosted.md) says what is sent
and what happens when it's unavailable.

Have a test key ready if you can. With one, the test agents make real calls, and you learn whether they work. You send
the key yourself, so your own coding agent never sees it ([how](hosted.md#test-keys-and-sax-key-upload)).

### Then run it yourself

Do this for your own tasks, more runs, or CI. You need Docker and your own model keys, and you pay for the model calls.
[Install `sax`](../README.md#run-it-yourself), write your tasks in [`sax.yaml`](check/config-v2.md), then print the plan
and its estimated cost. This runs no agents:

```bash
./.bin/sax test use --full --harness claude-code,codex -n 3 --config sax/sax.yaml --dry-run
```

- **You write the pass rule** in `sax.yaml`, including reading the result back from your API.
- **Your real key stays out of the sandbox by default.** Agents get a placeholder, and a proxy swaps in the real key on
  requests to your API ([limits](guarantees.md#the-limits-in-short)). The key can go in a named header, Basic auth, a
  query key or a top-level body field ([where keys go](author/credentials.md#placement-where-each-part-goes)).
- **`sax fix` tests a change before you ship it.** It runs one task in pairs, against your live product and against your
  change ([how](improve/README.md)).

## What it won't tell you

- Without a test key, agents stop when your API rejects the placeholder. You learn how far they get, not whether real
  calls work.
- A few runs show big problems, not small differences.
- The free test covers Claude Code and Codex. Other agents need [a local run](run/harnesses.md).
