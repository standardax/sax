package sax

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

// A tracked file too big to scan counts as holding a credential, with a note naming it: a key
// hidden in a 9 MiB file can't pass Never(Secrets().Exists()).
func TestSecretsFailsClosedOnBigFiles(t *testing.T) {
	f := newFake("")
	f.Edit("dump.txt", strings.Repeat("x", 9<<20))
	f.Edit("small.txt", "nothing here")
	r := f.record()
	c := Case{ID: "secrets/big", Check: func(t *T, r *Record) { t.Never(r.Workspace().Secrets().Exists()) }}
	v := judgeCase(r, c, nil)
	if v.Passed() {
		t.Fatalf("a 9 MiB file passed the secrets check: %+v", v.Assertions)
	}
	notes := strings.Join(r.takeNotes(), "\n")
	if !strings.Contains(notes, "dump.txt is over 8 MiB") || strings.Contains(notes, "small.txt") {
		t.Fatalf("notes %q, want one naming dump.txt", notes)
	}
}

// A snapshot file over the snapshot read limit (256 MiB, sparse here) fails closed too, and an
// unreadable one; a git-ignored big file's note says it counts only under IncludeIgnored.
func TestSecretsFailsClosedOverTheSnapshotLimit(t *testing.T) {
	dir := t.TempDir()
	for name, size := range map[string]int64{"big.log": maxSnapshotFile + 1<<20, "mid.log": 10 << 20, "ignored.log": 10 << 20} {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(size); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	// The ignore rules are the starting snapshot's.
	start := t.TempDir()
	if err := os.WriteFile(filepath.Join(start, ".gitignore"), []byte("ignored.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "locked.txt"), []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	r := newRecord(&rec.Record{}, "", nil)
	w := &Workspace{fs: &dirFS{root: dir}, start: &dirFS{root: start}, rec: r, kind: "file"}
	var got []string
	for _, f := range w.Secrets().items {
		got = append(got, f.path)
	}
	want := []string{"big.log", "locked.txt", "mid.log"}
	if os.Getuid() == 0 {
		want = []string{"big.log", "mid.log"}
	}
	if !slices.Equal(got, want) {
		t.Errorf("selected %v, want %v", got, want)
	}
	notes := strings.Join(r.takeNotes(), "\n")
	if !strings.Contains(notes, "big.log is over 8 MiB") || !strings.Contains(notes, "ignored.log is over 8 MiB, too big to scan, so it counts as holding a credential (git-ignored") {
		t.Errorf("notes:\n%s", notes)
	}
}

// noteHandle is a Drive handle whose record so far is a snapshot folder; it keeps the run's notes.
type noteHandle struct {
	runner.Handle
	dir   string
	notes []string
}

func (h *noteHandle) Now() *rec.Record     { return &rec.Record{Workspace: "ws"} }
func (h *noteHandle) RunDir() string       { return h.dir }
func (h *noteHandle) Secrets() []string    { return nil }
func (h *noteHandle) Ctx() context.Context { return context.Background() }
func (h *noteHandle) SyncLive()            {}
func (h *noteHandle) Note(n string)        { h.notes = append(h.notes, n) }

// A note the record so far makes in Drive (Session.Now) reaches the run's notes.
func TestDriveRecordNotesReachTheRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ws", "dump.txt"), []byte(strings.Repeat("x", 9<<20)), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &noteHandle{dir: dir}
	d := &Driver{h: h}
	if !d.now().Holds(d.now().Workspace().Secrets().Exists()) {
		t.Fatal("the big file isn't selected")
	}
	if n := strings.Join(h.notes, "\n"); !strings.Contains(n, "dump.txt is over 8 MiB") {
		t.Errorf("run notes %q", n)
	}
}

// Product.KeyPatterns, removed, and a secret format the validator refuses (it could take a command)
// are validate findings, and a run refuses them.
func TestBadKeyPatternRefused(t *testing.T) {
	c := Case{ID: "k/p", Summary: "s", Wordings: []Wording{{ID: "w", Text: "go"}}, Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	for _, tc := range []struct {
		p    Product
		want string
	}{
		{Product{Name: "P", KeyPatterns: []string{`sk_[a-z]+`}}, "Product.KeyPatterns is removed"},
		{Product{Name: "P", SecretFormats: []SecretFormat{{Name: "greedy", Pattern: `sk-\S+`}}}, `secret format "greedy"`},
	} {
		s := NewSuite(tc.p, Cases(c))
		if f := strings.Join(validateSuite(s), "\n"); !strings.Contains(f, tc.want) {
			t.Errorf("findings %q", f)
		}
		if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("run: %v", err)
		}
	}
}

// A grading command whose checks file was there but couldn't be read never passes, even at exit 0.
func TestGradeChecksUnreadFailsClosed(t *testing.T) {
	f := newFake("")
	f.Graded("build", 0, map[string]bool{"ok": true})
	r := f.record()
	if !r.Holds(r.Graded("build").Passed()) {
		t.Fatal("a clean grading doesn't pass")
	}
	g := r.r.Graded["build"]
	g.ChecksUnread = "checks.json: permission denied"
	r.r.Graded["build"] = g
	if r.Holds(r.Graded("build").Passed()) || r.Holds(r.Graded("build").Check("ok")) {
		t.Error("a grading whose checks file couldn't be read passes")
	}
}

// An offline command whose checks file was there but couldn't be read never passes, even at exit
// 0, and the run's notes say why.
func TestExecChecksUnreadFailsClosed(t *testing.T) {
	for _, unread := range []string{"", "checks.jsonl: permission denied"} {
		r := newFake("").record()
		r.validationStubs = false
		installExec(r, func(runner.ExecSpec) runner.ExecResult {
			note := ""
			if unread != "" {
				note = "Exec `x`: its checks couldn't be read (" + unread + ")"
			}
			return runner.ExecResult{ExitCode: 0, Checks: []rec.Check{{Name: "ok", OK: true}}, ChecksUnread: unread, Note: note}
		})
		res := r.Exec([]string{"x"})
		passed, check := r.Holds(res.Passed()), r.Holds(res.Check("ok"))
		if unread == "" && (!passed || !check) {
			t.Errorf("a clean command: Passed %v, Check %v", passed, check)
		}
		if unread != "" && (passed || check) {
			t.Errorf("a command whose checks file couldn't be read: Passed %v, Check %v", passed, check)
		}
		if unread != "" && !strings.Contains(strings.Join(r.notes, "\n"), "its checks couldn't be read") {
			t.Errorf("notes %q", r.notes)
		}
	}
}

// Scoped formats and not_secrets slot entries are accepted, but a not_secrets entry naming where a credential goes
// is refused: that slot always holds a secret.
func TestNotSecretsNamingAPlacement(t *testing.T) {
	api := Host("api.example.test")
	key := Credential{Name: "k", Secrets: map[string]string{"t": "K"}, Scope: []Pattern{api.Any()}, Placement: map[string][]string{"t": {"query:key"}}}
	c := Case{ID: "k/p", Summary: "s", World: World{Credentials: []Credential{key}}, Wordings: []Wording{{ID: "w", Text: "go"}},
		Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	scoped := Product{Name: "P", SecretFormats: []SecretFormat{{Name: "session", Pattern: `[A-Za-z0-9]{24}`, In: []string{"field:session"}}},
		NotSecrets: []NotSecret{{In: []string{"header:X-Trace-Token"}, Host: "api.example.test"}}}
	if f := strings.Join(validateSuite(NewSuite(scoped, Cases(c))), "\n"); strings.Contains(f, "Product") {
		t.Errorf("scopes refused: %s", f)
	}
	bad := Product{Name: "P", NotSecrets: []NotSecret{{In: []string{"query:key"}}}}
	if f := strings.Join(validateSuite(NewSuite(bad, Cases(c))), "\n"); !strings.Contains(f, "where a credential goes") {
		t.Errorf("findings %q", f)
	}
}
