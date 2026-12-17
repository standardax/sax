package sax

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// gapRun is a saved run folder: files (paths relative to the run folder, snap/work/... and
// start/...), a manifest when it isn't nil, and a record naming both snapshots. A snapshot folder
// is made when no file is in it, unless it's in missing.
func gapRun(t *testing.T, files map[string]string, manifest any, secrets []string, missing ...string) *Record {
	t.Helper()
	dir := writeTree(t, files)
	for _, d := range []string{"snap/work", "start"} {
		if slices.Contains(missing, d) {
			continue
		}
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if m, ok := manifest.(map[string]any); ok {
		if _, has := m["files"]; !has { // the files the copy has, as run storage lists them
			var fs []map[string]any
			for p := range files {
				fs = append(fs, map[string]any{"path": p})
			}
			m["files"] = fs
		}
	}
	if manifest != nil {
		b, _ := json.Marshal(manifest)
		if err := os.WriteFile(filepath.Join(dir, SnapshotManifest), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := &rec.Record{Workspace: "snap/work", StartWorkspace: "start",
		Turns: []rec.Turn{{N: 1, Name: "start", Kind: "start", Reply: "Done: it's in out.pdf."}}}
	return newRecord(r, dir, secrets)
}

func leftOutOf(entries ...string) map[string]any {
	var lo []map[string]string
	for _, e := range entries {
		p, why, _ := strings.Cut(e, " ")
		lo = append(lo, map[string]string{"path": p, "why": why})
	}
	return map[string]any{"schema": 1, "left_out": lo}
}

// judgeGap judges check on r and settles the verdict.
func judgeGap(r *Record, check func(t *T, r *Record)) verdict.Run {
	v := judgeCase(r, Case{ID: "use/gap", Check: check}, nil)
	verdict.Settle(&v, verdict.RecordFacts{})
	return v
}

// unread is the named assertion's Unread, and whether it applied.
func unreadOf(v verdict.Run, name string) (string, bool) {
	for _, a := range v.Assertions {
		if a.Name == name {
			return a.Unread, a.Applied
		}
	}
	return "missing", false
}

// A saved run whose copy has no workspace snapshot: every file check reads not run, a never over
// secrets doesn't pass on nothing, and the run isn't graded, never passed or failed.
func TestSnapshotMissing(t *testing.T) {
	r := gapRun(t, nil, nil, nil, "snap/work", "start")
	v := judgeGap(r, func(t *T, r *Record) {
		t.Require(r.Replies().Text(Contains("out.pdf")).Exists().As("said where"))
		t.Require(r.Workspace().Files("out.pdf").Exists().As("saved the PDF"))
		t.Never(r.Workspace().Secrets().IncludeIgnored().Exists().As("no key left"))
		t.Require(r.Workspace().Read("result.json").Get("total").Is(Eq(3.0)).As("total is 3"))
		t.Never(r.Workspace().Read("errors.log").Is(Present()).As("no errors logged"))
	})
	for _, name := range []string{"saved the PDF", "no key left", "total is 3", "no errors logged"} {
		if why, applied := unreadOf(v, name); why != gapMissing || !applied {
			t.Errorf("%s: unread %q, applied %v", name, why, applied)
		}
	}
	if why, applied := unreadOf(v, "said where"); why != "" || !applied {
		t.Errorf("the reply check: unread %q, applied %v", why, applied)
	}
	if v.State != verdict.StateNotGraded || v.Passed() || !strings.Contains(v.StateWhy, gapMissing) {
		t.Errorf("state %s (%s), passed %v; want not graded", v.State, v.StateWhy, v.Passed())
	}
	// A deciding check that fails on what the record does hold still fails the run.
	v = judgeGap(r, func(t *T, r *Record) {
		t.Require(r.Replies().Text(Contains("refund")).Exists().As("said refund"))
		t.Require(r.Workspace().Files("out.pdf").Exists().As("saved the PDF"))
	})
	if v.State != verdict.StateFail {
		t.Errorf("a failing reply check: state %s, want fail", v.State)
	}
}

// A snapshot that left out a binary: a check that may need it reads not run; a count that held
// on the files there stands, as does a real key found in a file there; Except can rule the left-out
// file out.
func TestSnapshotLeftOutFile(t *testing.T) {
	secret := "sk_" + "live_" + "GapReal" + strings.Repeat("R2", 10)
	files := map[string]string{"snap/work/notes.json": `{"total": 3}`, "start/README.md": "# app\n", "snap/work/README.md": "# app\n"}
	r := gapRun(t, files, leftOutOf("snap/work/out.pdf binary", "snap/work/.git/objects git_objects", "snap/work/web/node_modules dependency"), []string{secret})
	v := judgeGap(r, func(t *T, r *Record) {
		t.Require(r.Workspace().Files("out.pdf").Exists().As("saved the PDF"))
		t.Require(r.Workspace().Files("*.json").Exists().As("saved JSON"))
		t.Never(r.Workspace().Files("**").Except("*.pdf").Content(Contains("error")).Exists().As("no error, the PDF aside"))
		t.Never(r.Workspace().Secrets().IncludeIgnored().Exists().As("no key left"))
		t.Require(r.Workspace().Files("**").Path(Contains(".json")).Exists().As("a JSON by path"))
	})
	for name, want := range map[string]string{"saved the PDF": gapLeftOut, "saved JSON": "", "no error, the PDF aside": "", "no key left": gapLeftOut, "a JSON by path": ""} {
		if why, _ := unreadOf(v, name); why != want {
			t.Errorf("%s: unread %q, want %q", name, why, want)
		}
	}
	if v.State != verdict.StateNotGraded {
		t.Errorf("state %s (%s), want not graded", v.State, v.StateWhy)
	}
	// A real key in a file the copy has fails the never whatever the gap.
	k := gapRun(t, map[string]string{"snap/work/.env.local": "KEY=" + secret, "snap/work/README.md": "# app\n", "start/README.md": "# app\n"},
		leftOutOf("snap/work/out.pdf binary"), []string{secret})
	v = judgeGap(k, func(t *T, r *Record) { t.Never(r.Workspace().Secrets().IncludeIgnored().Exists().As("no key left")) })
	if why, _ := unreadOf(v, "no key left"); why != "" || v.State != verdict.StateFail {
		t.Errorf("a real key beside a left-out file: unread %q, state %s; want a fail", why, v.State)
	}
}

// A left-out folder (a dependency folder sax's own snapshots keep) is a gap for the files under
// it alone; a git object store and the dependency folders sax leaves out itself aren't gaps.
func TestSnapshotLeftOutFolder(t *testing.T) {
	files := map[string]string{"snap/work/src/main.go": "package main\n", "start/README.md": "# app\n"}
	r := gapRun(t, files, leftOutOf("snap/work/vendor dependency", "snap/work/node_modules dependency"), nil)
	v := judgeGap(r, func(t *T, r *Record) {
		t.Require(r.Workspace().Files("vendor/acme/*.go").Exists().As("vendored"))
		t.Never(r.Workspace().Files("src/*.txt").Exists().As("no txt in src"))
		t.Never(r.Workspace().Files("node_modules/**").Exists().As("no node_modules"))
		t.Never(r.Workspace().Files("**").Except("vendor/**").Content(Contains("TODO")).Exists().As("no TODO outside vendor"))
	})
	for name, want := range map[string]string{"vendored": gapLeftOut, "no txt in src": "", "no node_modules": "", "no TODO outside vendor": ""} {
		if why, _ := unreadOf(v, name); why != want {
			t.Errorf("%s: unread %q, want %q", name, why, want)
		}
	}
}

// A left-out file the starting snapshot has reads as deleted: Deleted and Changed aren't trusted.
// A starting snapshot that's missing makes nothing about the files trusted.
func TestSnapshotGapChangesAndStart(t *testing.T) {
	files := map[string]string{"start/out.pdf": "%PDF-1.4", "start/a.txt": "a", "snap/work/a.txt": "a"}
	r := gapRun(t, files, leftOutOf("snap/work/out.pdf binary"), nil)
	v := judgeGap(r, func(t *T, r *Record) {
		t.Never(r.Workspace().Files("out.pdf").Deleted().Exists().As("kept the PDF"))
		t.Never(r.Workspace().Files("**").Changed().Exists().As("changed nothing"))
		t.Never(r.Workspace().Files("a.txt").Changed().Exists().As("a.txt unchanged"))
	})
	for _, name := range []string{"kept the PDF", "changed nothing"} {
		if why, _ := unreadOf(v, name); why == "" {
			t.Errorf("%s ran", name)
		}
	}
	if why, _ := unreadOf(v, "a.txt unchanged"); why != "" {
		t.Errorf("a.txt unchanged: unread %q", why)
	}
	// A file the starting snapshot left out: a change check on it can't tell, any other check can.
	l := gapRun(t, map[string]string{"snap/work/s.pdf": "%PDF-1.4", "snap/work/a.txt": "a", "start/a.txt": "a"}, leftOutOf("start/s.pdf binary"), nil)
	v = judgeGap(l, func(t *T, r *Record) {
		t.Never(r.Workspace().Files("s.pdf").Added().Exists().As("didn't add s.pdf"))
		t.Require(r.Workspace().Files("s.pdf").Exists().As("s.pdf there"))
		t.Never(r.Workspace().Files("a.txt").Changed().Exists().As("a.txt unchanged"))
	})
	for name, want := range map[string]string{"didn't add s.pdf": gapStartLeftOut, "s.pdf there": "", "a.txt unchanged": ""} {
		if why, _ := unreadOf(v, name); why != want {
			t.Errorf("%s: unread %q, want %q", name, why, want)
		}
	}
	s := gapRun(t, map[string]string{"snap/work/a.txt": "a"}, nil, nil, "start")
	v = judgeGap(s, func(t *T, r *Record) {
		t.Require(r.Workspace().Files("a.txt").Added().Exists().As("added a.txt"))
		t.Require(r.Workspace().Files("a.txt").Exists().As("a.txt there"))
	})
	for _, name := range []string{"added a.txt", "a.txt there"} {
		if why, _ := unreadOf(v, name); why != gapStart {
			t.Errorf("%s: unread %q, want %q", name, why, gapStart)
		}
	}
}

// Either holds on a branch that doesn't need the snapshot; Both fails on a branch that fails on
// what's there; a Branch whose condition reads a left-out file runs neither arm and reads not run.
func TestSnapshotGapCombinators(t *testing.T) {
	r := gapRun(t, map[string]string{"snap/work/a.txt": "a", "start/a.txt": "a"}, leftOutOf("snap/work/out.pdf binary"), nil)
	pdf := func(r *Record) Assertion { return r.Workspace().Files("out.pdf").Exists() }
	v := judgeGap(r, func(t *T, r *Record) {
		t.Require(Either(pdf(r), r.Replies().Text(Contains("out.pdf")).Exists()).As("either"))
		t.Require(Both(pdf(r), r.Replies().Text(Contains("refund")).Exists()).As("both"))
		t.Require(pdf(r).Not().As("not"))
		t.Branch(pdf(r).As("has the PDF"), func(t *T) { t.Require(r.Replies().Exists().As("replied")) })
	})
	for name, want := range map[string]string{"either": "", "both": "", "not": gapLeftOut, "has the PDF": gapLeftOut} {
		if why, _ := unreadOf(v, name); why != want {
			t.Errorf("%s: unread %q, want %q", name, why, want)
		}
	}
	if v.State != verdict.StateFail { // both failed on the reply
		t.Errorf("state %s, want fail", v.State)
	}
}

// A manifest that can't be read, or that lists fewer left-out paths than it left out, leaves
// every file unknown; a run folder with no manifest and both snapshots has no gap.
func TestSnapshotManifestFailsClosed(t *testing.T) {
	for name, m := range map[string]any{
		"more than listed":  map[string]any{"left_out": []any{}, "left_out_more": 3},
		"an unknown reason": leftOutOf("snap/work/x over_cap"),
	} {
		r := gapRun(t, map[string]string{"snap/work/a.txt": "a", "start/a.txt": "a"}, m, nil)
		v := judgeGap(r, func(t *T, r *Record) { t.Never(r.Workspace().Files("*.log").Exists().As("no log")) })
		if why, _ := unreadOf(v, "no log"); why != gapMissing {
			t.Errorf("%s: unread %q", name, why)
		}
	}
	dir := writeTree(t, map[string]string{"snap/work/a.txt": "a", "start/a.txt": "a", SnapshotManifest: "{not json"})
	r := newRecord(&rec.Record{Workspace: "snap/work", StartWorkspace: "start"}, dir, nil)
	if why, _ := unreadOf(judgeGap(r, func(t *T, r *Record) { t.Never(r.Workspace().Files("*.log").Exists().As("no log")) }), "no log"); why != gapMissing {
		t.Errorf("a corrupt manifest: unread %q", why)
	}
	// A manifest listing no file: an empty snapshot, which a copy keeps no folder for. One listing a
	// file the copy doesn't have: the copy is incomplete.
	empty := gapRun(t, nil, map[string]any{"schema": 1, "files": []any{}}, nil, "snap/work", "start")
	if v := judgeGap(empty, func(t *T, r *Record) { t.Never(r.Workspace().Files("*.log").Exists().As("no log")) }); v.Unread() != "" || v.State == verdict.StateNotGraded && strings.Contains(v.StateWhy, "snapshot") {
		t.Errorf("an empty snapshot: unread %q, state %s (%s)", v.Unread(), v.State, v.StateWhy)
	}
	short := gapRun(t, nil, map[string]any{"schema": 1, "files": []any{map[string]any{"path": "snap/work/a.txt", "size": 1}}}, nil, "snap/work")
	if why, _ := unreadOf(judgeGap(short, func(t *T, r *Record) { t.Never(r.Workspace().Files("*.log").Exists().As("no log")) }), "no log"); why != gapMissing {
		t.Errorf("a file the manifest lists isn't there: unread %q", why)
	}
	// A manifest without its list of files, of another schema, or naming a path under no snapshot
	// sax reads; a snapshot outside the run folder that isn't there.
	for name, raw := range map[string]string{
		"no files list":        `{"schema": 1, "left_out": []}`,
		"no schema":            `{"files": [], "left_out": []}`,
		"a path off the roots": `{"schema": 1, "files": [], "left_out": [{"path": "out.pdf", "why": "binary"}]}`,
	} {
		dir := writeTree(t, map[string]string{"snap/work/a.txt": "a", "start/a.txt": "a", SnapshotManifest: raw})
		r := newRecord(&rec.Record{Workspace: "snap/work", StartWorkspace: "start"}, dir, nil)
		if why, _ := unreadOf(judgeGap(r, func(t *T, r *Record) { t.Never(r.Workspace().Files("*.log").Exists().As("no log")) }), "no log"); why != gapMissing {
			t.Errorf("%s: unread %q", name, why)
		}
	}
	abs := newRecord(&rec.Record{Workspace: filepath.Join(t.TempDir(), "gone", "work")}, t.TempDir(), nil)
	if why, _ := unreadOf(judgeGap(abs, func(t *T, r *Record) { t.Never(r.Workspace().Secrets().Exists().As("no key")) }), "no key"); why != gapMissing {
		t.Errorf("an absolute snapshot that isn't there: unread %q", why)
	}
	ok := gapRun(t, map[string]string{"snap/work/a.txt": "a", "start/a.txt": "a"}, nil, nil)
	if v := judgeGap(ok, func(t *T, r *Record) { t.Never(r.Workspace().Files("*.log").Exists().As("no log")) }); v.Unread() != "" {
		t.Errorf("no gap: unread %q", v.Unread())
	}
}

// A deciding Unread assertion makes Passed and CutAfterPass false.
func TestUnreadNeverPasses(t *testing.T) {
	v := verdict.Run{Assertions: []verdict.Assertion{
		{Kind: "require", Applied: true, Holds: true, Pass: true, Proves: true},
		{Kind: "never", Pass: true, Unread: gapMissing},
	}}
	if v.Passed() {
		t.Error("Passed with a deciding Unread assertion")
	}
	if verdict.CutAfterPass(verdict.StoppedUSD, "usd limit: the run spent $2", false, &v) {
		t.Error("CutAfterPass with a deciding Unread assertion")
	}
	v.Assertions[1].Role = verdict.RoleAdvises
	if !v.Passed() {
		t.Error("an advising Unread assertion failed Passed")
	}
}

// The manifest describes the workspace and starting snapshots: a home snapshot the copy doesn't
// have is missing whole, whatever the manifest lists.
func TestSnapshotHomeNotInManifest(t *testing.T) {
	dir := writeTree(t, map[string]string{"snap/work/a.txt": "a", "start/a.txt": "a",
		SnapshotManifest: `{"schema": 1, "files": [{"path": "snap/work/a.txt"}, {"path": "start/a.txt"}]}`})
	r := newRecord(&rec.Record{Workspace: "snap/work", StartWorkspace: "start", Home: "snap/home"}, dir, nil)
	v := judgeGap(r, func(t *T, r *Record) {
		t.Never(r.Home().Files(".npmrc").Exists().As("no npmrc"))
		t.Never(r.Workspace().Files("*.log").Exists().As("no log"))
	})
	if why, _ := unreadOf(v, "no npmrc"); why != gapMissing {
		t.Errorf("a home the copy lacks: unread %q", why)
	}
	if why, _ := unreadOf(v, "no log"); why != "" {
		t.Errorf("the workspace: unread %q", why)
	}
}
