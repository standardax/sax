# A CLI wrapper as your change

Read this when agents misuse a vendor's CLI (a wrong flag, a missing step, an unhelpful error) and you want to know
whether a change to the CLI would help before shipping it. Your change is a wrapper script placed first on the
agent's PATH with `-files`: it stands in for the changed CLI, so no release, and no rules language, is needed. sax
places it; the vendor's agent writes it.

## 1. See what agents do wrong

```bash
go run ./cmd/<suite> test -case use/deploy -n 3 -run-dir runs
go run ./cmd/<suite> report -failures runs
```

Say the failing assertion is "deploys with --region", and the evidence shows `acme deploy` answering
`error: missing option` with no word of which one. Confirm it in the raw transcript the report names.

## 2. Write the wrapper

The wrapper takes the real CLI's name and calls the real binary by its full path, changing only what your change
changes: here, a clearer error when `--region` is missing.

```sh
#!/bin/sh
# wrappers/acme: acme with the clearer error the next release would print.
if [ "$1" = "deploy" ] && ! printf '%s\n' "$@" | grep -q -- '--region'; then
  echo "error: acme deploy needs --region (one of: us, eu). Example: acme deploy --region us" >&2
  exit 2
fi
exec /usr/local/bin/acme "$@"
```

`chmod +x wrappers/acme`, and commit it beside the change it stands for. Keep secrets out of it: sax refuses a file
holding a value shaped like a key, of one of the product's `SecretFormats`, or one of the run's real values (the
credentials stay in the proxy; the wrapper reads the agent's variables like the CLI does). Don't name sax, the suite
or the measurement in it: the agent can read it.

## 3. Try it once

```bash
go run ./cmd/<suite> test -case use/deploy -run-dir trial -files wrappers=/usr/local/overrides/bin
go run ./cmd/<suite> report -failures trial
```

`/usr/local/overrides/bin` is root's, read-only to the agent, and first on its PATH, in login shells too, so `acme`
now runs the wrapper, which runs the real CLI. The files are placed before Prepare, so Prepare sees them and they're
part of the starting workspace, never the agent's edits. The run's record lists `-files` with the folder's hash;
`report` marks it a run with a change (a candidate's, in its words) and `accept` refuses it.

## 4. Measure it

```bash
go run ./cmd/<suite> fix -case use/deploy -run-dir fix-region -files wrappers=/usr/local/overrides/bin -n 20 -history runs
```

Your change's arm has the wrapper; the live arm has the CLI as released. Read **What changed** first, then the
decision ([how fix decides](README.md#how-fix-decides-it-has-seen-enough)). A wrapper that helps is the case for the
CLI's change; the wrapper itself never ships.

Other files go the same way: `-files docs/AGENTS.md=/work/AGENTS.md` (instructions in the repository the agent
starts in), `-files acme-config=/home/agent/.config/acme` (a CLI's default config). The destinations and every
refusal are in [fix in detail](fix.md#files).
