package saxconfig

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax"
)

// notesAPI is a made-up notes API that records the deletes it gets.
type notesAPI struct {
	mu      sync.Mutex
	deleted []string
}

func (n *notesAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	io.Copy(io.Discard, r.Body)
	if id, ok := strings.CutPrefix(r.URL.Path, "/v1/notes/"); ok && r.Method == "DELETE" {
		n.deleted = append(n.deleted, id)
		switch id {
		case "note_GONE1":
			w.WriteHeader(404)
			return
		case "note_FAIL1":
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(204)
		return
	}
	w.WriteHeader(404)
}

// notesConfig is a config whose case use/x has world (JSON, "" for none), and whose run_objects
// declares the note kind with extra keys (JSON object members, or "").
func notesConfig(base, world, extra, guards string) string {
	host := strings.TrimPrefix(base, "http://")
	if world != "" {
		world = `"world": ` + world + `,`
	}
	if guards == "" {
		guards = `[]`
	}
	return `{
	  "product": "Acme Notes", "domains": ["notes.example"], "home": "https://notes.example/", "docs": ["https://docs.notes.example/"],
	  "credentials": [{"name": "key", "secrets": {"key": "K"}, "agent_env": {"key": "K"}, "placement": {"key": ["header:Authorization"]}, "scope": ["` + host + `/*"]}],
	  "guards": ` + guards + `,
	  "run_objects": [{"kind": "note",
	    "created_by": {"requests": {"method": "POST", "to": "` + host + `/v1/notes"}},
	    "id": "id", "id_shape": {"regex": "^note_[A-Za-z0-9]+$"}` + extra + `,
	    "delete": {"credential": "key", "method": "DELETE", "url": "` + base + `/v1/notes/{{item}}",
	      "headers": {"Authorization": "Bearer {{.key}}"}, "expect": [204, 404]}}],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], ` + world + `
	    "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`
}

// exclusive makes notesConfig's case run alone on its account, as found_by needs.
func exclusive(src string) string {
	return strings.Replace(src, `"cases": [{"id": "use/x",`, `"cases": [{"id": "use/x", "exclusive": ["notes-account"],`, 1)
}

// recordOf is the record a case's check sees for a recorded run.
func recordOf(t *testing.T, c *Config, p sax.Proof) *sax.Record {
	t.Helper()
	var rec *sax.Record
	cs, _ := c.Case("use/x")
	cs.Check = func(_ *sax.T, r *sax.Record) { rec = r }
	saxtestJudge(t, c, cs, p)
	return rec
}

func objectLines(ls *loggingSetup) []string {
	var out []string
	for _, e := range ls.log {
		if e.Object == nil {
			continue
		}
		s := e.Name + ": " + e.Object.ID
		if e.Object.Skipped != "" {
			s += " skipped: " + e.Object.Skipped
		} else {
			s += " " + itoa(e.Status) + ": " + e.Object.Why
		}
		out = append(out, s)
	}
	return out
}

// Cleanup deletes the objects the run's own successful creates returned, of the kind's shape, and
// none that was there before the run (in an earlier response), that a setup state holds or that a
// guard names. Each is a line of the step log with why it counted, or why it was skipped.
func TestRunObjectsDeleteWhatTheRunMade(t *testing.T) {
	withLoopback(t)
	api := &notesAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	guards := `[{"name": "the pinned note", "method": "DELETE", "urls": ["` + host + `/v1/notes/note_PIN9"]}]`
	world := `{"setup": [{"name": "the fixture", "save": [{"state": "fixture", "value": "note_FIX7"}]}]}`
	c, err := Parse([]byte(notesConfig(srv.URL, world, "", guards)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	u := "https://" + host + "/v1/notes"
	rec := recordOf(t, c, func(f *sax.Fake) {
		f.State("fixture", "note_FIX7")
		f.Request("GET", u, 200, "").Response(`{"data": [{"id": "note_OLD1"}]}`)
		f.Request("POST", u, 201, `{"title": "a"}`).Response(`{"id": "note_A1"}`)
		f.Request("POST", u, 200, `{"title": "b"}`).Response(`{"id": "note_OLD1"}`) // an existing one, returned again
		f.Request("POST", u, 400, `{"title": "c"}`).Response(`{"id": "note_BAD1"}`)
		f.Request("POST", u, 201, `{"title": "d"}`).Response(`{"id": "price_X1"}`)
		f.Request("POST", u, 201, `{"title": "e"}`).Response(`{"id": "note_FIX7"}`)
		f.Request("POST", u, 201, `{"title": "f"}`).Response(`{"id": "note_PIN9"}`)
		f.Request("POST", u, 201, `{"title": "g"}`).Response(`{"id": "note_GONE1"}`)
	})
	fs := newFakeSetup()
	fs.Set("fixture", "note_FIX7")
	ls := &loggingSetup{fakeSetup: fs}
	if err := runSteps(ls, nil, rec, c.cleanupOf(t, "use/x"), true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(api.deleted, []string{"note_A1", "note_GONE1"}) {
		t.Errorf("deleted %v", api.deleted)
	}
	want := []string{
		"clean up run objects: note: note_OLD1 skipped: in a response before its create: it was there before the run",
		"clean up run objects: note: note_FIX7 skipped: the run's state or drive vars hold it",
		"clean up run objects: note: note_PIN9 skipped: a guard names it",
		"clean up run objects: note: note_A1 204: returned by its create (request 2)",
		"clean up run objects: note: note_GONE1 404: returned by its create (request 8)",
	}
	if got := objectLines(ls); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("log:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, e := range ls.log {
		if e.Object != nil && e.Object.Skipped == "" && strings.Contains(e.URL, e.Object.ID) {
			t.Errorf("the URL as written carries the ID: %s", e.URL)
		}
	}
	if !slices.ContainsFunc(c.Steps["use/x"], func(s string) bool {
		return strings.HasPrefix(s, "cleanup: clean up run objects: note: for each note the run created, DELETE ")
	}) {
		t.Errorf("the plan doesn't say what cleanup deletes: %v", c.Steps["use/x"])
	}
}

// A create that returned no ID is matched to a new object in a later listing by the same fields,
// outside the baseline the setup saved; more new objects than such creates deletes none of them.
func TestRunObjectsFoundByListing(t *testing.T) {
	withLoopback(t)
	host := ""
	found := `, "baseline": "notes_before", "found_by": {"by": {"requests": {"method": "GET", "to": "HOST/v1/notes"}}, "each": "data.*", "id": "id", "same": {"title": "title"}}`
	world := `{"setup": [{"name": "the notes there before", "credential": "key", "method": "GET", "url": "BASE/v1/notes", "save": [{"state_list": "notes_before", "path": "data.*.id"}]}]}`
	for _, tc := range []struct {
		name    string
		listing string
		want    []string
		skipped string
	}{
		{"one new", `{"data": [{"id": "note_OLD1", "title": "Launch"}, {"id": "note_NEW1", "title": "Launch"}, {"id": "note_OTH1", "title": "Other"}]}`,
			[]string{"note_NEW1"}, ""},
		{"two new for one create", `{"data": [{"id": "note_NEW1", "title": "Launch"}, {"id": "note_NEW2", "title": "Launch"}]}`,
			nil, "ambiguous: 2 new objects with the same fields for 1 creates that returned no ID; another's may be among them"},
		{"only the baseline", `{"data": [{"id": "note_OLD1", "title": "Launch"}]}`,
			nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &notesAPI{}
			srv := httptest.NewServer(api)
			defer srv.Close()
			host = strings.TrimPrefix(srv.URL, "http://")
			src := exclusive(notesConfig(srv.URL, strings.ReplaceAll(world, "BASE", srv.URL), strings.ReplaceAll(found, "HOST", host), ""))
			c, err := Parse([]byte(src), "/suite/vendor.json", nil)
			if err != nil {
				t.Fatal(err)
			}
			u := "https://" + host + "/v1/notes"
			rec := recordOf(t, c, func(f *sax.Fake) {
				f.Request("GET", u, 200, "").Response(`{"data": []}`)
				f.Request("POST", u, 202, `{"title": "Launch"}`).Response(`{}`)
				f.Request("GET", u, 200, "").Response(tc.listing)
			})
			fs := newFakeSetup()
			fs.SetList("notes_before", "note_OLD1")
			ls := &loggingSetup{fakeSetup: fs}
			if err := runSteps(ls, nil, rec, c.cleanupOf(t, "use/x"), true); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(api.deleted, tc.want) {
				t.Errorf("deleted %v, want %v", api.deleted, tc.want)
			}
			got := objectLines(ls)
			if tc.skipped != "" && !slices.ContainsFunc(got, func(s string) bool { return strings.HasSuffix(s, "skipped: "+tc.skipped) }) {
				t.Errorf("no skipped line %q in:\n%s", tc.skipped, strings.Join(got, "\n"))
			}
			if tc.want != nil && !slices.ContainsFunc(got, func(s string) bool {
				return strings.Contains(s, "note_NEW1 204: new in a listing (request 3) after a create that returned no ID (request 2), with its title")
			}) {
				t.Errorf("why isn't logged:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

// An object seen in a listing before the create it would match isn't the run's.
func TestRunObjectsFoundBeforeTheCreate(t *testing.T) {
	withLoopback(t)
	api := &notesAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	found := `, "baseline": "notes_before", "found_by": {"by": {"requests": {"method": "GET", "to": "` + host + `/v1/notes"}}, "each": "data.*", "id": "id", "same": {"title": "title"}}`
	world := `{"setup": [{"name": "before", "credential": "key", "method": "GET", "url": "` + srv.URL + `/v1/notes", "save": [{"state_list": "notes_before", "path": "data.*.id"}]}]}`
	c, err := Parse([]byte(exclusive(notesConfig(srv.URL, world, found, ""))), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	u := "https://" + host + "/v1/notes"
	rec := recordOf(t, c, func(f *sax.Fake) {
		// Another run's note, made after this run's setup listed the account.
		f.Request("GET", u, 200, "").Response(`{"data": [{"id": "note_THEIRS", "title": "Launch"}]}`)
		f.Request("POST", u, 202, `{"title": "Launch"}`).Response(`{}`)
		f.Request("GET", u, 200, "").Response(`{"data": [{"id": "note_THEIRS", "title": "Launch"}]}`)
	})
	fs := newFakeSetup()
	fs.SetList("notes_before")
	if err := runSteps(fs, nil, rec, c.cleanupOf(t, "use/x"), true); err != nil {
		t.Fatal(err)
	}
	if len(api.deleted) != 0 {
		t.Errorf("deleted %v", api.deleted)
	}
}

// What load refuses: a kind that can't be held to the run's own objects.
func TestRunObjectsRefusedAtLoad(t *testing.T) {
	base := "http://127.0.0.1:9"
	host := "127.0.0.1:9"
	fb := `, "baseline": "before", "found_by": {"by": {"requests": {"method": "GET"}}, "each": "*", "id": "id", "same": {"title": "title"}}`
	withLoopback(t)
	for _, tc := range []struct{ src, want string }{
		{strings.Replace(notesConfig(base, "", "", ""), `, "id_shape": {"regex": "^note_[A-Za-z0-9]+$"}`, "", 1), `needs "id_shape"`},
		{strings.Replace(notesConfig(base, "", "", ""), `/v1/notes/{{item}}`, `/v1/notes/all`, 1), `put {{item}}`},
		{notesConfig(base, "", `, "baseline": "b", "found_by": {"by": {"requests": {"method": "GET"}}, "each": "*", "id": "id"}`, ""), `found_by needs "same"`},
		{notesConfig(base, "", `, "found_by": {"by": {"requests": {"method": "GET"}}, "each": "*", "id": "id", "same": {"t": "t"}}`, ""), `found_by needs the kind's "baseline"`},
		{exclusive(notesConfig(base, `{"run_objects": ["note"]}`, fb, "")), `no setup step of the case saves its baseline "before" as a state_list`},
		{notesConfig(base, `{"run_objects": ["note"], "setup": [{"name": "b", "save": [{"state_list": "before", "value": "x"}]}]}`, fb, ""), `the case isn't exclusive`},
		{notesConfig(base, `{"run_objects": ["notes"]}`, "", ""), `no kind "notes" in run_objects`},
		{notesConfig(base, `{"credentials": [], "run_objects": ["note"]}`, "", ""), `deletes with credential "key", which the case doesn't have`},
		{strings.Replace(notesConfig(base, "", "", ""), `"created_by": {"requests": {`, `"created_by": {"graded_requests": "g", "x": {`, 1), `a grading command's aren't the run's creates`},
		{strings.Replace(notesConfig(base, "", "", ""), `"id": "id", "id_shape"`, `"id": "data.token", "id_shape"`, 1), `reads a secret's place (token)`},
		{strings.Replace(notesConfig(base, "", "", ""), `/v1/notes/{{item}}`, `/v1/notes/{{item.id}}`, 1), `has no fields`},
		{strings.Replace(notesConfig(base, "", "", ""), `"^note_[A-Za-z0-9]+$"`, `".+"`, 1), `id_shape matches an empty ID, or any short text`},
		{strings.Replace(notesConfig(base, "", "", ""), `{"regex": "^note_[A-Za-z0-9]+$"}`, `{"present": true}`, 1), `id_shape matches an empty ID`},
		{strings.Replace(notesConfig(base, "", "", ""), `"created_by": {"requests": {"method": "POST", "to": "`+host+`/v1/notes"}}`, `"created_by": {"replies": {}}`, 1), `created_by selects requests`},
		{strings.Replace(notesConfig(base, "", "", ""), `"method": "DELETE"`, `"method": "DELETE", "for_each": []`, 1), `unknown key "for_each" in run object delete`},
	} {
		_, err := Parse([]byte(tc.src), "/suite/vendor.json", nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
	// world.run_objects: [] cleans up nothing; the default is every kind, even with no world.
	c, err := Parse([]byte(notesConfig(base, `{"run_objects": []}`, "", "")), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.cleanupOf(t, "use/x")) != 0 {
		t.Error("run_objects [] still cleans up")
	}
	c, err = Parse([]byte(notesConfig(base, "", "", "")), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cs, _ := c.Case("use/x"); len(c.cleanupOf(t, "use/x")) != 1 || cs.World.Cleanup == nil {
		t.Error("a case with no world doesn't clean up the declared kinds")
	}
	// A delete takes a step's auth.
	src := strings.Replace(notesConfig(base, "", "", ""), `"headers": {"Authorization": "Bearer {{.key}}"}`, `"auth": {"bearer": "key"}`, 1)
	if _, err := Parse([]byte(src), "/suite/vendor.json", nil); err != nil {
		t.Errorf("a delete with auth: %v", err)
	}
}

// What doesn't count as a create, and what's protected: a refused request, a GraphQL answer with
// errors, an ID a guard's condition or URL names (a blanket guard on deletes doesn't stop cleanup),
// an ID matching a secret format; numeric IDs stay exact; an earlier response holding a longer ID
// doesn't hide a shorter one; an ID returned twice is deleted once; a failed delete doesn't stop
// the next.
func TestRunObjectsWhatCounts(t *testing.T) {
	withLoopback(t)
	api := &notesAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	guards := `[{"name": "no deletes", "method": "DELETE", "urls": ["` + host + `/v1/notes/{id}"]},
	  {"name": "pinned in the tool", "tool": {"server": "notes", "tools": ["delete_note"], "when_arg": {"id": {"eq": "note_PINT"}}}},
	  {"name": "seed notes", "method": "PATCH", "urls": ["` + host + `/v1/notes/{id}"], "when_param": {"id": {"prefix": "note_seed"}}}]`
	src := notesConfig(srv.URL, "", "", guards)
	src = strings.Replace(src, `"^note_[A-Za-z0-9]+$"`, `"^(note_[A-Za-z0-9]+|[0-9]{12,20})$"`, 1)
	src = strings.Replace(src, `"credentials":`, `"secret_formats": [{"name": "notes-token", "pattern": "note_tok[A-Za-z0-9]{8,}", "example": "note_tokABCDEFGH"}], "credentials":`, 1)
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	u := "https://" + host + "/v1/notes"
	rec := recordOf(t, c, func(f *sax.Fake) {
		f.Request("GET", u, 200, "").Response(`{"data": [{"id": "note_10"}, {"id": "note_tokZYXWVUTS"}]}`)
		f.Request("POST", u, 201, `{"title": "z"}`).Response(`{"id": "note_tokZYXWVUTS"}`)
		f.Request("POST", u, 201, `{"title": "a"}`).Response(`{"id": "note_1"}`)
		f.Request("POST", u, 201, `{"title": "b"}`).Response(`{"id": "note_REF1"}`).Refused("vendor spend cap")
		f.Request("POST", u, 201, `{"title": "c"}`).Response(`{"id": 9007199254740993}`)
		f.Request("POST", u, 201, `{"title": "d"}`).Response(`{"id": "note_seed1"}`)
		f.Request("POST", u, 201, `{"title": "e"}`).Response(`{"id": "note_tokABCDEFGH"}`)
		f.Request("POST", u, 201, `{"title": "f"}`).Response(`{"id": "note_FAIL1"}`)
		f.Request("POST", u, 201, `{"title": "g"}`).Response(`{"id": "note_1"}`)
		f.Request("POST", u, 201, `{"title": "h"}`).Response(`{"id": "note_LAST"}`)
		f.Request("POST", u, 201, `{"title": "i"}`).Response(`{"id": "note_PINT"}`)
	})
	ls := &loggingSetup{fakeSetup: newFakeSetup()}
	err = runSteps(ls, nil, rec, c.cleanupOf(t, "use/x"), true)
	if !slices.Equal(api.deleted, []string{"note_1", "9007199254740993", "note_FAIL1", "note_LAST"}) {
		t.Errorf("deleted %v", api.deleted)
	}
	if err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("the failed delete isn't reported: %v", err)
	}
	got := strings.Join(objectLines(ls), "\n")
	for _, want := range []string{"note_seed1 skipped: a guard names it", "note_PINT skipped: a guard names it", ":  skipped: an ID looks like a secret"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "note_tok") || strings.Count(got, "skipped: an ID looks like a secret") != 1 {
		t.Errorf("a secret-like ID is in the log:\n%s", got)
	}
}

// found_by without its baseline set (a setup that failed first) counts no listed object; a
// create matched by fields to more listed objects than its group's creates deletes none, even
// when another group's create found none.
func TestRunObjectsFoundByGroups(t *testing.T) {
	withLoopback(t)
	api := &notesAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	found := `, "baseline": "notes_before", "found_by": {"by": {"requests": {"method": "GET", "to": "` + host + `/v1/notes"}}, "each": "data.*", "id": "id", "same": {"title": "title"}}`
	world := `{"setup": [{"name": "before", "credential": "key", "method": "GET", "url": "` + srv.URL + `/v1/notes", "save": [{"state_list": "notes_before", "path": "data.*.id"}]}]}`
	c, err := Parse([]byte(exclusive(notesConfig(srv.URL, world, found, ""))), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	u := "https://" + host + "/v1/notes"
	rec := recordOf(t, c, func(f *sax.Fake) {
		f.Request("POST", u, 202, `title=Alpha`).Response(`{}`)
		f.Request("POST", u, 202, `{"title": "Beta"}`).Response(`{}`)
		f.Request("GET", u, 200, "").Response(`{"data": [{"id": "note_B1", "title": "Beta"}, {"id": "note_B2", "title": "Beta"}]}`)
	})
	fs := newFakeSetup()
	fs.SetList("notes_before")
	if err := runSteps(fs, nil, rec, c.cleanupOf(t, "use/x"), true); err != nil {
		t.Fatal(err)
	}
	if len(api.deleted) != 0 {
		t.Errorf("deleted %v", api.deleted)
	}
	// The baseline never set: nothing found counts.
	ls := &loggingSetup{fakeSetup: newFakeSetup()}
	rec = recordOf(t, c, func(f *sax.Fake) {
		f.Request("POST", u, 202, `{"title": "Beta"}`).Response(`{}`)
		f.Request("GET", u, 200, "").Response(`{"data": [{"id": "note_B1", "title": "Beta"}]}`)
	})
	if err := runSteps(ls, nil, rec, c.cleanupOf(t, "use/x"), true); err != nil {
		t.Fatal(err)
	}
	if len(api.deleted) != 0 || !strings.Contains(strings.Join(objectLines(ls), "\n"), "the baseline isn't set") {
		t.Errorf("deleted %v, log %v", api.deleted, objectLines(ls))
	}
	// A case that isn't exclusive keeps the kind, with found_by off and a warning.
	c, err = Parse([]byte(notesConfig(srv.URL, world, found, "")), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings) == 0 || !strings.Contains(c.Warnings[0].Message, "found_by is off for this case") {
		t.Errorf("warnings %v", c.Warnings)
	}
	if len(c.cleanupOf(t, "use/x")) != 1 || c.cleanupOf(t, "use/x")[0].forEach[0].objects.found {
		t.Error("found_by applies to a case that isn't exclusive")
	}
}

// The exercised app's creates are the run's objects too: cleanup deletes what the app made, after
// the agent's own.
func TestRunObjectsTheAppMade(t *testing.T) {
	withLoopback(t)
	api := &notesAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	c, err := Parse([]byte(notesConfig(srv.URL, "", "", "")), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	u := "https://" + host + "/v1/notes"
	rec := recordOf(t, c, func(f *sax.Fake) {
		f.Request("POST", u, 201, `{"title": "a"}`).Response(`{"id": "note_A1"}`)
		f.ExerciseRequest(sax.PhaseRequest("save"), "POST", u, 201, `{"title": "b"}`, `{"id": "note_APP1"}`)
	})
	if err := runSteps(newFakeSetup(), nil, rec, c.cleanupOf(t, "use/x"), true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(api.deleted, []string{"note_A1", "note_APP1"}) {
		t.Errorf("deleted %v", api.deleted)
	}
}
