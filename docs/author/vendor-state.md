# Per-run vendor state

A vendor's test account is often shared by every run: one mail sandbox, one document workspace, one payments test
account. What earlier runs left there (their mail, their uploads, their run IDs in names) and what a grader keeps there
(a held-out file) is in what the agent lists. It confuses the task, can hand the agent an answer, and tells it it's
one run of many. Give each run its own view of the account, in this order of preference.

1. **A fresh object per run.** Create the sandbox, branch, project or workspace in `World.Reset`, hand it over with
   `s.Set` (and `s.Issue` for its credentials), delete it in `World.Cleanup`. Nothing is shared. Use it whenever the
   vendor's plan allows. Cleanup runs once Reset has been called, also when Reset failed part way or the run was
   interrupted right after it: it then gets a record with no session (`Started` zero, `Incomplete` saying why), so
   delete only what Reset got to make (`s.State` reads what it set).
2. **Empty it before each run.** When the account holds one shared container the run may empty, `Reset` empties it
   and the case declares `Exclusive` on it, so no run empties it under another (`Exclusive` holds across hosts
   with `-locks gs://`). Wait in `Reset` until it lists nothing. A guard still keeps the agent from emptying it
   itself.
3. **Clean up what each run made, and hide the rest.** When nothing may be emptied (the account holds a grader's
   file, or other people's work), name what a run creates after `s.RunID()`, delete the run's own objects in
   `Cleanup` (found in the record: `r.Requests().Method("POST").To(upload).OK().RespAll("id")`), and sweep in
   `Reset` what an interrupted run left (its name carries a run ID that isn't this one, and it's older than the
   case's time limit: runs of a case can overlap, with `sax test -parallel`, hosted's parallel runs, and a `sax fix`
   pair's two runs, so a newer one is another run's, still running; or declare `Exclusive` and sweep them all). Then hide whatever remains:
   `Reset` lists its IDs with `s.SetList(key, ids...)`, and a guard refuses the agent any request naming one, with
   `sax.InState(key)`, which the proxy evaluates:

```go
var files = sax.Host("api.vendor.example")

// hideOthers refuses the agent reads, edits and deletes of files Reset found in the shared
// workspace: other runs' uploads and Grade's held-out file. Its own uploads stay reachable.
var hideOthers = sax.Block("other runs' files", "*", files.Path("/v1/files/{id}"), files.Path("/v1/files/{id}/*")).
	WhenParam("id", sax.InState("other_files"))

func reset(s *sax.Setup) error {
	ids, err := listFileIDs(s) // the workspace's files now, through s.Client(cred)
	if err != nil {
		return err // fail closed: the agent would see them
	}
	s.SetList("other_files", ids...)
	return nil
}
```

`InState` matches a value equal to one of the listed IDs (a value `s.Set` recorded counts as a list of one), and
nothing when `Reset` listed none. `t.Never(r.Requests().BlockedBy(hideOthers).Exists())` makes reaching for one a
failure; leave it out when looking is harmless. A guard hides a request, not a line in a list: an object stays in
the vendor's list responses until it's deleted, which is why the third way cleans up first and hides second.
(`TestInState`, `TestGuardHidesOtherRunsObjects`.)

## Grade's own objects

A grader's held-out input must not exist while the agent works. Upload it in `Grade` (through
`sax.WithCredentials` in the command, or `g.Client(cred)`), use it, and delete it in `Cleanup`. When it has to live
in the account between runs (its upload is slow or costly), list its ID in `Reset` with the other runs' objects,
so the guard hides it.

## Examples

- **A shared mail sandbox** (Mailtrap, way 2): one free-plan sandbox. `Reset` empties it
  (`PATCH /api/accounts/{a}/inboxes/{id}/clean`), waits until it lists nothing, and lists any message still there
  for the guard `other runs' messages` (`sax.InState("other_runs_messages")` on every path that names one message).
  The cases share `Exclusive: mailtrap-sandbox`; the agent's own `clean` and `DELETE` are blocked.
- **A shared document workspace** (a document-extraction API, way 3): the workspace is shared and can't be emptied, and
  Grade's held-out invoice is in it. Its suite should upload the held-out invoice in `Grade` and delete it in
  `Cleanup`; delete each run's own uploads and extraction runs in `Cleanup`, found from the record's `POST /files`
  and `POST /extract_runs` responses; in `Reset`, delete files whose names carry another run's ID and list the
  remaining file and run IDs with `SetList`; and guard `GET`, `POST` and `DELETE` on `/files/{id}` and
  `/extract_runs/{id}` (and what's under them) with `InState`. Listing the workspace can then be allowed rather
  than blocked.

## A config case of its own

The same first way in a config ([steps](../check/config-suites.md#setup-and-cleanup-steps)), so the wording
stays what a person would ask and isolation is the config's job, not the prompt's ("name everything after a random
suffix, delete what you made, don't touch anything else" is test mechanics, not a request):

- **Setup steps make the run's own objects** and save their IDs in state: a customer, a product, a branch. The
  wording names them through state (`{{state "customer"}}`), as a person would name their own customer.
- **Cleanup steps delete them,** by state, then sweep everything else the run made, found in the record
  (`for_each` over `{"record": {"requests": {"method": "POST", "to": "@customers", "ok": true}}, "resp": "id"}`,
  kept to the shape the run makes with `where`), or declare each kind once in
  [`run_objects`](../check/config-suites.md#cleaning-up-what-the-run-made), which every case then cleans up, creates
  that return no ID included. Cleanup runs whatever the verdict, also after a setup that failed
  part way: a step naming a state setup never saved fails alone, and the next step still runs (cleanup's `on_error`
  is `continue`).
- **A check catches strays:** `{"never": {"stray_writes": {...}}}` fails a run whose write changed an object it
  didn't create. A guard with `in_state` refuses writes to objects setup listed as others'. Prove both in the
  config's `tests` and `guard_tests`: a sample that changes another run's object fails, one that changes only its own
  passes.
- **A single-slot resource** (a free plan's one database) is `exclusive` on every case that makes one, with a setup
  step that sweeps what an interrupted run left, so the slot is free when the next run starts.

