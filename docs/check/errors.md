# sax's error codes

Read this to branch on why a sax command failed. Every error in the [output contract](output.md) carries a `type`, a
`code` and the process's `exit`; this table is every code, kept in step with the registry in
`internal/clicontract/codes.go` by a test (`TestErrorsDocListsEveryCode`), and a command can't use a code the
registry doesn't have (`TestCodesUsedAreRegistered`).

- `V-` codes are the config's own findings (`sax validate`, `sax help config`): any of them is a config error, exit 2.
  A `W-` code is a warning's, never an error's.
- An `E-` code is the environment's (exit 1): fix the machine, not the command.
- A `U-` code is the command line's (exit 2): fix the command.
- An `R-` code is a refusal. `R-APPROVAL` and `R-LIVE` (type `approval`, exit 2) need a person's answer: under
  `--non-interactive` sax never reads stdin, and `data.approval` holds the exact notice, the flags that answer it and
  `cap_flag`. `R-CAP` (type `refused`, exit 3) is a cap that held: a hard cap (only a higher cap answers it), or the
  spend question a person answered no to at a terminal (nothing past it ran, and no approval is printed).
- A `T-` code is a `--fail-on` threshold's (exits 4 and 5), on the same envelope as the run's data.
- A run's own failure (type `run`, exit 1) has no code.
- A new form refused before it has data prints one `sax.error.v1` on stderr, stdout empty: its `U-` code from the
  refusal, its `E-` code when the failure names Docker, an image, a key, the proxy or the network.

| code | type | exit | meaning |
| --- | --- | --- | --- |
| `V-*` | config | 2 | The config has an error: the code is the finding's (`sax help config`). |
| `E-DOCKER` | env | 1 | Docker isn't running, isn't reachable or is too old for a run's network. |
| `E-IMAGE` | env | 1 | An image the run needs isn't built or can't be pulled. |
| `E-KEY-NOT-SET` | env | 1 | A key the config or a harness names isn't set in the environment. |
| `E-KEY-UNRESOLVED` | env | 1 | A key reference (op://, gcpsm:// or the like) didn't resolve. |
| `E-PROXY` | env | 1 | sax's proxy didn't build or start. |
| `E-NETWORK` | env | 1 | The network a run needs couldn't be reached or made. |
| `U-FLAG` | usage | 2 | A flag is unknown, or its value isn't one it takes. |
| `U-ARGS` | usage | 2 | The command's arguments are missing, extra or malformed. |
| `U-COMMAND` | usage | 2 | The command isn't one sax has. |
| `U-NO-CONFIG` | usage | 2 | The command needs a config (sax.yaml), and none was found or named. |
| `U-CONFLICT` | usage | 2 | Two flags or arguments can't be given together. |
| `U-NEEDS-HARNESS` | usage | 2 | A `--full` run needs `--harness`: the harnesses whose keys are set are listed. |
| `U-NEEDS-CAP` | usage | 2 | A paid command needs `--max-usd <cap>`: the estimated range is named. |
| `U-NOT-COMPARABLE` | usage | 2 | `sax report --compare` refused two runs: a pick prompt asked in other words, or no stage or pick cell in common. |
| `R-APPROVAL` | approval | 2 | A person's answer is needed (the spend question, an approval code, an accountless run, custom prices): `data.approval` holds the notice and the flags that answer it. |
| `R-LIVE` | approval | 2 | A live key needs its notice read and answered: `data.approval` holds the notice and the flags that answer it. |
| `R-CAP` | refused | 3 | A cap stopped the command (`--max-usd 0`, the cap reached, or the spend question answered no at a terminal): nothing past it ran. |
| `T-FAIL-ON` | threshold | 4 | A `--fail-on` threshold broke. |
| `T-UNJUDGED` | threshold | 5 | `--fail-on` couldn't judge: too few attempts were graded (`--min-graded`). |
