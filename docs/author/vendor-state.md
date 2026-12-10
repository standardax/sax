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
   `Reset` what an interrupted run left (its name carries a run ID that isn't this one). Then hide whatever remains:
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
