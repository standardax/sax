# Run storage and Exclusive's locks

## Run storage (`internal/store`)

**To add a store,** implement `store.Store` (`go doc ./internal/store`: `Name`, `PutRun`, `List`, `RunFiles`,
`ReadFile`, `FetchRun`, `PutFile`) and register its scheme with `store.Register` (a locker likewise with
`lock.Register`), from an integration's package with an idempotent `Register()` that a public `integrations/<vendor>`
package calls from its `init` ([extending sax](README.md)). `store.ReadRegular`, `store.SafeRel`, `store.Skipped`,
`store.CheckRunID` and `runfiles.CommittedRuns` (which folders are runs) are what a store shares with the local one. A store's file names are clean relative paths inside the run, refused otherwise, and `FetchRun`
writes only inside its folder (through an `os.Root`; the local store's `PutFile` too, and its `FetchRun` refuses a
folder inside the run's, or holding it).

`-store local` (the default) is today's: the run folder is where it's kept. `-store gs://bucket/prefix` (on `run`,
`report`, `judge`; with `integrations/gcp`, `internal/store/gcs`, else refused with its import line): a run is written locally while it runs, then uploaded once its files are redacted, its `-run-dir`
(a clean relative path) being its name under the prefix. The upload leaves out `bin/` (the proxy binary an older sax built into the first run's folder), `work/` and
`home/` (the starting copies, or the live ones `SyncLive` last copied out; `snap/` holds their end state), the run folder's lock (`.sax-run.lock`) and run folder file (`.sax-run`), `proxy/proxy.json`, `proxy/out/passed-tokens.json` and `rotated-tokens.json` (real values), files ending `.tmp` or `.incomplete` outside `snap/` and `start/` (the agent's own files there are kept),
a reference run's copy of playwright-core (`sax-ref/node_modules`), offline Exec's scratch folders, git object stores (any `objects` folder inside a `.git` folder, a submodule's too, or inside a bare repository's folder, any folder name ending `.git`; a file named `.git`, a submodule's pointer, is uploaded like any other), and every file the runner's redaction couldn't clean (`Result.Unredacted`). An upload first claims the run's folder: a folder that
holds anything (a stored run, part of one, another upload's claim) refuses it, and otherwise it writes a claim object
(`.sax-upload`, with a nonce of its own) only if absent (`ifGenerationMatch=0`), a write only one upload can win, then
checks the folder holds nothing else. Every file is then written only if absent, read as the local store reads (no
symlink followed, no FIFO waited on), and the run's markers (`record.json`, then `classification.json`) last, once every
other file is. Deleting the claim commits the run: a finished upload deletes it (a delete whose answer was lost and
whose retry finds it gone counts as done), and one that fails, there included, leaves it and says which object to
delete, so nothing is added to a partial run and no reader takes it for a run until its folder (or, once every file
is up, its claim) is deleted. Uploads therefore need permission to delete objects. Two uploads never merge.
Every store finds runs by one rule (`runfiles.CommittedRuns`, which `results.Walk` and `-reclassify` use too): a
folder holding a marker, the run's proxy CA (`proxy/out/ca.pem`, written before the agent's first command), the run
folder file (`.sax-run`, written before the starting repo is copied into `work/`; never uploaded) or a claim is a
run's, and nothing below it is read; it's a committed run when it holds a marker and no claim. So a run that crashed
before its `record.json`, or whose upload is going on or died, lists nothing, the `record.json` the agent wrote in its
workspace, or the starting repo's, included. `report` reads through `ReadFile`, finding runs by asking the bucket only for markers, CAs
and claims (`matchGlob`); `judge` fetches the run into `-run-dir` (only a committed run: a folder with no marker at its root is not found, and one whose claim is there is refused as not wholly stored) and writes
`verdict.json` and `judgments.json` back.
The local store reads a run's files through an `os.Root`, regular files only, never through a symlink at their name.
The client is Cloud Storage's JSON API with the standard library only (`internal/gcp`), and tokens from Application
Default Credentials: an authorized user's refresh token, a service account's signed JWT, the metadata server, then
`gcloud auth print-access-token`. A request that fails with a network error, 408, 429 or a 5xx is sent again, up to
five times, with jittered backoff (honoring `Retry-After`) within its context; one refused 401 is sent once more with
a fresh token. Bucket permissions are the bucket's: sax sets no ACLs. S3 and Azure Blob are refused
by name. **Verified live** against a Cloud Storage bucket (upload, list, read, fetch,
write back, `report -store`, `judge -store`; `go test ./internal/store/gcs -run TestLiveGCS` with `SAX_LIVE_GCS` and
`SAX_LIVE_RUN`).

## Exclusive's locks (`internal/lock`)

`Locker.Acquire(ctx, names) (release func(), err error)`, names taken sorted; a locker whose locks can be lost while
held is also a `Losable`. `local` (the default): `flock` files in the user's cache folder (`sax/exclusive`; with none,
`$XDG_RUNTIME_DIR/sax-exclusive`, else `sax-exclusive-<uid>` in the temporary folder), which must be the user's own and
not writable by others; the holder writes its process ID in the file, and `Local.Waiting` is told who holds a name a
run waits for. `-locks gs://bucket/prefix` (with `integrations/gcp`, `internal/lock/gcslease`): a `Lease` per name, the object `<prefix>/locks/<sha256(name)[:8] hex>.lease`
holding `{name, holder, expires}`. Taken by a create with `ifGenerationMatch=0`; renewed every TTL/3 (TTL one minute)
by a rewrite conditional on the holder's generation, a failed renewal tried again every TTL/12; released by deleting
that generation (`holder` names each take, so a run never deletes a lease another run in its process took over); taken over, by a
conditional write that only one waiter wins, once its `expires` has passed (a crashed holder never releases it). A
lease whose body can't be read is never taken over: the waiter fails, naming the object to delete. Release cancels a
renewal in flight. A holder counts its lease's expiry as the `expires` it wrote, stamped before the write. A
write whose answer was lost (a 412 on the next write, a create a retry found done) is read back: a lease still
naming this take is kept, at the generation read. A waiter reads the lease on each poll and writes only once it's
gone or expired. A
holder whose lease was taken over (it stalled past the TTL), or whose renewals keep failing until none could finish
TTL/12 before it expires, stops renewing, says so on stderr, and cancels the run holding it (`Losable.AcquireLosable`; the runner's
`ErrLostLock`: the run ends "lost its lock", unjudged, `TestLostLockStopsTheRun`). Hosts' clocks must
agree to well within the TTL. S3 leases are refused. **Verified live** in a Cloud Storage bucket (take, renew, release,
takeover: `go test ./internal/lock/gcslease -run TestLiveLease` with `SAX_LIVE_GCS`).

### A lock hook

`-locks exec:///path/to/hook` hands the locks to a command of yours, for runs on several machines that share a lock
service of their own (a hosted service's). The hook is an absolute path to an executable file only you (or root) may
write, in a folder others can't write to; it takes no arguments in the spec. Its contract:

- sax starts `<hook> acquire <name>...` for each run that holds names (sorted, without repeats; a task's are
  `<product>:<name>`), with its stdin a pipe, in a process group of its own, in `/`, with only `PATH`, `HOME`,
  `TMPDIR` and the `SAX_LOCK_*` variables of sax's environment: put the hook's own settings and its service's
  credential there, or in its own files. sax passes it no key and reads nothing from it but its output.
- The hook prints a line `held` once it holds every name, waiting as long as it must. sax waits until the run's
  context ends, then kills the hook's group. Anything else first, or an exit, fails the run's start: a hook whose
  service can't be reached must exit non-zero (its first stderr line goes in sax's error).
- While held, the hook keeps its locks alive (renewing a lease, say) and prints `lost <name>` if one is lost; sax
  stops the run holding it, as for a lost lease. Exiting while holding, any other line, or a line over 4 KiB counts as
  a loss too.
- sax closes the hook's stdin to release: the hook releases every name and exits, within 30 seconds, or sax sends its
  group SIGTERM, then SIGKILL two seconds later; whatever of its group is left after it exits is killed. A wait sax
  gives up on ends the same way, so a hook that took the names just as sax gave up must release them on SIGTERM or
  end of input. sax ending in any way closes the stdin too, so release on end of input. A machine that vanishes takes the
  hook with it: the service must expire what a holder that stopped renewing holds.
