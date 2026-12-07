# Grade and offline Exec

**To exercise the agent's code against the real product after the session,** give the case a `Grade` that runs
scripts in the sandbox, and read their named checks in Check. Runnable:
[`examples/integration`](../../examples/integration/suite.go).

```go
Grading: "grading/use-send-receipt", // the suite's folder, at /grading; the agent never sees it
Grade: func(g *sax.Grader) {
	g.Run("receipt", []string{"bash", "/grading/receipt.sh"}, sax.WithCredentials(postcard))
},
Check: func(t *sax.T, r *sax.Record) {
	t.Require(r.Graded("receipt").Check("receipt found"))
},
```

A script reports each check with `sax-grade NAME ok|fail DETAIL` (`sax-check`, the helper's old name, still
works; it isn't the vendor-check command of that name). `Record.Exec` in Check runs a command offline on
the run's snapshots instead, with no network. The details:

## How Grade runs

Grade runs in the agent's container after the session, on a snapshot the agent can't change. Before each command
every process of the agent's user is stopped and checked gone and its IPC objects removed; the first command's turn
saves what the agent's user owns (the workspace, the home, its files and links in the temp folders, with their modes
and extended attributes) into a folder of root's the agent's user can't reach (`sandbox.SnapshotForGrading`), and every later command starts from that snapshot
put back (`sandbox.RestoreForGrading`). So each command sees what the agent left when its processes were gone, never
what an earlier command changed or left running (what a command starts is stopped when it ends, before its checks are
read; if it can't be, the checks aren't read): a build and the tests that need its output go in one command (`bash -c 'npm run build && npm test'`). A step
that fails makes the run incomplete without running the command. `Grader.Record` reads the snapshots collect took (as
Check does), never the live container. The copy is cloned where the daemon's storage supports reflinks; elsewhere
(Docker Desktop's and most ext4 hosts) it's a full copy in the agent's container, about twice the agent's files at
peak, gone with the container, and only for a Grade that runs a command. Before Grade, the runner also copies in (`Sandbox.CopyIn`, so the
agent never saw them during its turns) the case's `Grading` at `/grading`, the suite's `ReferenceLib` at
`/reference-lib` (already copied in for reference runs) and the `sax-grade` helper at `/opt/sax/bin`. `Grader.Run`'s
environment is built as offline Exec's (World.Env is already the container's): the runner's own that the agent's
container doesn't hold (`SAX_RUN_ID`, `SAX_CASE`, and `SAX_SMTP_HOST`, `SAX_SMTP_PORT` and `SAX_BROWSER_WS` when the
world has them), the agent variables of its
`WithCredentials` credentials (fresh placeholders with `FreshPlaceholders`), its `Env`, then
`SAX_CHECKS` (a file `mktemp` creates fresh for each command, `/tmp/sax-checks-<random>`, so the agent can't have
written it; if it can't be made, the command doesn't run) and PATH: the command's `Env`'s, else the agent's (World.Env's),
else the images' own, with `/opt/sax/bin` put first, so what Prepare installed on the
agent's PATH (`~/.local/bin`) is found. `Env` can't set the runner's variables (`envOwned`: `SAX_*`, HOME, the proxy's,
`NODE_OPTIONS`, the harness key's, the harnesses' state variables such as `CODEX_HOME`, git's `GIT_CONFIG_*`): such a name, or an undeclared credential, fails the command (exit -1, the reason in its Stderr and the run's notes).
Grading sets git's command-line configuration (`GIT_CONFIG_COUNT`): `core.hooksPath=/dev/null` and
`core.fsmonitor=false`, so a git command the grader runs (`git status`, a commit) runs no hook or fsmonitor the agent
configured in the repository or its `~/.gitconfig`. Nothing else of what the command runs is the runner's to vouch for:
a check is as trustworthy as the code its grading command runs (an `npm test`, a `conftest.py`, a git filter the
repository names, a `~/.curlrc` or `~/.jq` run the agent's code with `SAX_CHECKS` set), so run the agent's code in a
command of its own and compute the checks you trust in another, by absolute path with root's folders on PATH
(`curl -q`, `HOME=/nonexistent jq`, `python3 -I`); `validate` warns for each command whose text shows it trusts code
the agent could write (guarantees.md, "Not covered"). It runs in the case's working directory (`/work`,
or `/work/<Folder>`) unless `Dir` says otherwise, with `Stdin`. `ExecTimeout(d)` runs it as `timeout -k 5 <d>s …`
(coreutils, in the images), which kills it in the container (exit 124, or 137), and ends the docker CLI 30 s later
as a backstop; a command past its timeout gets a line in its Stderr and a note. `sax-grade NAME ok|fail [DETAIL]` appends
`{"check", "ok", "detail"}` to `$SAX_CHECKS` (needs `/usr/bin/jq`, in the images), after a `#sax-grade` line; each JSON
line becomes a check (`parseChecks`: lines that aren't JSON or have no name are skipped). A `#sax-grade` line no check
answers (an empty `NAME`, a status that isn't `ok` or `fail`, a helper that failed) makes the command's checks unread:
Grade's run is incomplete, and offline `Passed` and `Check` never hold. The helper takes nothing of the agent's: its
tools by absolute path, PATH fixed, HOME a folder that doesn't exist (jq would read `~/.jq`), no loader variables.

## Requests during grading

A grading command's `GradeResult.Requests()` is the requests the proxy recorded while it ran, and those of what it
left running until it was stopped (after the command, before its checks are read) or that landed before the next
command started: each
command's apart from the commands before it (`runner.newRequests` takes the proxy's lines in the order written,
from where the record last took them). Nothing the agent left running reaches grading: every process of the agent's
user is stopped (and checked gone) before the record is collected and again before each grading command (`Instance.KillProcesses`;
a backend that fails to makes the run incomplete), so a server the agent started isn't
there for Grade to call: Grade starts what it needs. What arrived between the session's requests and the first command
goes in the record's `Requests`; the harness's own traffic goes there whenever it lands, during
grading or after the sandbox stopped (Codex's plugin sync), so `record.json` holds every line of `requests.jsonl`
but another process's request landing after the sandbox stopped, which a note counts. To test a check on them
offline, add them to a fake record with `f.GradeRequest(name, method, url, status, body)`.

## Offline Exec

`Record.Exec` in Check runs for real in `sax run` and `sax judge` (validation records and fakes still run nothing):
a fresh container from the run's image (`rec.Record.Image`, the image `startSandbox` launched; `judge -image` overrides) with no network
(`sandbox.RunOffline`), on a copy of the run's workspace and home snapshots in a temporary directory under the run
folder (removed afterwards; the snapshots never change; they leave out dependency and cache folders such as
`node_modules` unless the world sets `KeepDependencies`: [worlds](worlds.md#what-the-snapshots-leave-out)), the case's `Grading` at `/grading` and `ReferenceLib` at
`/reference-lib` (read-only), `/tmp` writable, `sax-grade` at `/opt/sax/bin`, and the case's working directory.
The environment, each layer over the one before: World.Env (rendered, below), the agent variables of `WithCredentials` credentials
(placeholders, fresh ones with `FreshPlaceholders`; a Signing credential's real value, which `sax judge` reads from
the environment by its Secrets and only when asked for), `Env`, then the runner's own: `SAX_RUN_ID`, `SAX_CASE`,
`HOME=/home/agent`, `NODE_USE_ENV_PROXY` and `SAX_CHECKS=/opt/sax/out/checks.jsonl`, whose lines become the
result's checks, and `PATH` (`Env`'s, else World.Env's, else the images' own) with `/opt/sax/bin` put first. World.Env
can't set what the sandbox's start refuses (`envOwned`: harness keys, `SAX_*`, `HOME`, the proxy variables,
`NODE_USE_ENV_PROXY`, `NODE_OPTIONS`, the variables that move a harness's configuration out of its home (`CODEX_HOME`,
`CLAUDE_CONFIG_DIR`, `XDG_CONFIG_HOME` and the like: each harness's `Traits.StateVars`), credentials' agent variables); `Env` can't set the runner's own (it may set a credential's
variable). Such a name fails the Exec. `Stdin` and `ExecTimeout` apply. Identical calls
in one Check run once: the cache key is a sha256 of the image, command, resolved environment, Stdin, Dir and
timeout, so fresh placeholders or a changed Signing value run again. A failure to run (no snapshot, a missing secret, docker) is exit -1 with
the reason in Stderr and the run's notes.
