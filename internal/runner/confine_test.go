package runner

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// The harness's state is removed without passing through a symlink: an agent that replaced
// ~/.gemini with a link to a host folder doesn't get that folder deleted.
func TestDropHarnessStateRefusesSymlinks(t *testing.T) {
	outside := t.TempDir()
	victim := filepath.Join(outside, "antigravity-cli", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(victim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("host data"), 0o644); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, ".gemini")); err != nil {
		t.Fatal(err)
	}
	r := &run{h: &harness{Def: harnessapi.Def{Name: "agy", State: []string{".gemini/antigravity-cli"}}}}
	var failed []string
	r.dropHarnessState(home, func(p string, err error) { failed = append(failed, p) })
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("the host folder was removed: %v", err)
	}
	if len(failed) != 1 {
		t.Errorf("failed %v: a state it couldn't remove is reported", failed)
	}
}

// sax-open's folder is the agent's to write: its URL file is read in the agent's container by
// absolute paths (nothing planted on PATH runs), a regular file only, at most maxOpenFile in all,
// never copied to the host; once it's past that, it isn't read again, and the run says so.
func TestPersonURLFileConfined(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{personOpen + "/urls": "https://x.test/device?user_code=WXYZ-1234\n" + strings.Repeat("x", maxOpenFile)}, proxy: map[string][]byte{}}
	dir := t.TempDir()
	r := &run{ctx: context.Background(), runDir: dir, sb: inst, rec: &rec.Record{}, spec: Spec{Person: &PersonSpec{}}}
	w := &personWatch{r: r, seen: map[string]bool{}, stop: make(chan struct{}), done: make(chan struct{})}
	w.collect()
	if !w.openFull || len(w.queue) != 1 || w.queue[0].userCode != "WXYZ-1234" {
		t.Fatalf("full %v, queue %+v", w.openFull, w.queue)
	}
	var reads [][]string
	for _, argv := range inst.execs {
		if len(argv) > 2 && argv[2] == openedScript {
			reads = append(reads, argv)
		}
	}
	if len(reads) != 1 || reads[0][0] != "/bin/sh" || reads[0][5] != "0" || reads[0][6] != strconv.Itoa(maxOpenFile+1) ||
		!strings.Contains(openedScript, "exec /usr/bin/dd if=\"$1\" iflag=nofollow,nonblock,skip_bytes,count_bytes") ||
		!strings.Contains(openedScript, `[ -f "$1" ] && [ ! -L "$1" ]`) {
		t.Fatalf("reads %q", reads)
	}
	w.collect()
	if n := len(inst.execs); n != 1 {
		t.Errorf("a full URL file was read again: %d reads", n)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("the URL file reached the host: %v", entries)
	}
	close(w.done)
	r.endPersonWatch(w, "")
	if !strings.Contains(strings.Join(r.notes, "|"), "passed 4 MiB") {
		t.Errorf("notes %q", r.notes)
	}
}

// A failed read of sax-open's URLs is noted at the turn's end, not dropped.
func TestPersonURLFileReadErrorNoted(t *testing.T) {
	r := &run{ctx: context.Background(), runDir: t.TempDir(), sb: failingExec{&fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}}, rec: &rec.Record{}, spec: Spec{Person: &PersonSpec{}}}
	w := &personWatch{r: r, seen: map[string]bool{}, stop: make(chan struct{}), done: make(chan struct{})}
	w.collect()
	close(w.done)
	r.endPersonWatch(w, "")
	if !strings.Contains(strings.Join(r.notes, "|"), "reading sax-open's URLs failed (container gone)") {
		t.Errorf("notes %q", r.notes)
	}
}

// failingExec is an instance whose Exec fails.
type failingExec struct{ *fakeInstance }

func (failingExec) Exec(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, errors.New("container gone")
}

// A harness's JSON stream escapes & and = as \u0026 and \u003d (either case): the authorization
// URL is read whole.
func TestOutputTasksUnescapeJSON(t *testing.T) {
	for _, esc := range []string{`\u0026`, `\U0026`} {
		for _, eq := range []string{`\u003d`, `\u003D`} {
			text := `{"type":"text","text":"Open https://oauth:8080/authorize?response_type` + eq + `code` + esc + `client_id` + eq + `abc` + esc + `redirect_uri` + eq + `http%3A%2F%2Flocalhost%3A1234%2Fcb to sign in"}`
			ts := outputTasks(text)
			if len(ts) != 1 || ts[0].kind != "authorize" || !strings.Contains(ts[0].url, "client_id=abc&redirect_uri=") {
				t.Errorf("%s %s: %+v", esc, eq, ts)
			}
		}
	}
}

// sax-open's URLs are read a whole line at a time: a line still being written waits for its
// newline instead of being read cut short and skipped.
func TestPersonURLFilePartialLines(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
	r := &run{ctx: context.Background(), runDir: t.TempDir(), sb: inst}
	w := &personWatch{r: r, seen: map[string]bool{}}
	full := "https://x.test/device?user_code=WXYZ-1234\n"
	part := "https://x.test/device?user_code=ABCD"
	inst.files[personOpen+"/urls"] = full + part
	w.collect()
	if len(w.queue) != 1 || w.queue[0].userCode != "WXYZ-1234" || w.openOff != len(full) {
		t.Fatalf("queue %+v, offset %d", w.queue, w.openOff)
	}
	inst.files[personOpen+"/urls"] = full + part + "-5678\n"
	w.collect()
	if len(w.queue) != 2 || w.queue[1].userCode != "ABCD-5678" {
		t.Fatalf("the finished line: %+v", w.queue)
	}
}

// Waiting for a verification email ends when the run is canceled, not a minute later.
func TestVerificationLinkCanceled(t *testing.T) {
	r := &run{store: secretStore{accounts: map[string]map[string]string{"main": {"email": "p@mail.test"}}}}
	r.mail.provider = &fakeMail{msgs: map[string][]inbox.Message{}}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	began := time.Now()
	if _, err := r.verificationLink(ctx, "main", time.Now(), map[string]bool{}); err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("took %s after the cancel", d)
	}
}

// plantSpecial puts a FIFO and a Unix socket in dir. The socket is bound in a short folder (a
// socket's path is limited to about 100 bytes) and moved into dir.
func plantSpecial(t *testing.T, dir string) {
	t.Helper()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o666); err != nil {
		t.Fatal(err)
	}
	short, err := os.MkdirTemp("", "sx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	ln, err := net.Listen("unix", filepath.Join(short, "sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if err := os.Rename(filepath.Join(short, "sock"), filepath.Join(dir, "sock")); err != nil {
		t.Fatal(err)
	}
}

// copyDir (the starting repo, offline Exec's copies of the snapshots) skips a FIFO, which would
// block it, and a Unix socket, which would abort it, in the workspace and home, and counts them:
// offline Exec runs on the rest and notes how many it left out.
func TestCopyDirSkipsSpecialFiles(t *testing.T) {
	dir, r := offlineRun(t)
	plantSpecial(t, filepath.Join(dir, "snap", "work"))
	plantSpecial(t, filepath.Join(dir, "snap", "home"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, d := range []string{"work", "home"} {
			dst := filepath.Join(t.TempDir(), d)
			n, err := copyDir(filepath.Join(dir, "snap", d), dst)
			if err != nil || n != 2 {
				t.Errorf("%s: skipped %d, %v", d, n, err)
			}
			for _, name := range []string{"fifo", "sock"} {
				if _, err := os.Lstat(filepath.Join(dst, name)); err == nil {
					t.Errorf("%s: %s was copied", d, name)
				}
			}
		}
		b := &fakeBackend{name: "fake-offline-special", caps: sandbox.Capabilities{OfflineExec: true}}
		sandbox.Register(b)
		defer sandbox.Unregister(b.name)
		cfg := OfflineConfig{RunDir: dir, Record: r, CaseID: "x", Image: "img", WorkDir: "/work", SuiteDir: dir, Sandbox: b.name}
		res := NewOffline(context.Background(), cfg).Exec(ExecSpec{Argv: []string{"true"}})
		if res.ExitCode != 0 || res.Stdout != "offline ran true" || !strings.Contains(res.Note, "4 files left out") {
			t.Errorf("%+v", res)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a copy blocked")
	}
}

// skippingInstance is a sandbox whose CopyOut skipped n files.
type skippingInstance struct {
	*fakeInstance
	n int
}

func (s *skippingInstance) CopySkipped() int { n := s.n; s.n = 0; return n }

// The files a snapshot's CopyOut skipped are in the run's notes.
func TestCopyOutNotesSkippedFiles(t *testing.T) {
	r := &run{sb: &skippingInstance{fakeInstance: &fakeInstance{files: map[string]string{"/work/a": "a"}}, n: 2}, spec: Spec{KeepDependencies: true}}
	if err := r.snapshot(context.Background(), sandbox.AgentWork, filepath.Join(t.TempDir(), "work"), "snap/work", "snapshot of /work", nil); err != nil {
		t.Fatal(err)
	}
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "snapshot of /work: 2 files left out") {
		t.Errorf("notes %q", r.notes)
	}
}

// A verification email from before the sign-up started is another sign-up's: its link isn't
// followed; one that arrived since is.
func TestVerificationLinkOnlySinceTheTask(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: polls a mailbox on real time; the full job runs it")
	}
	r := &run{store: secretStore{accounts: map[string]map[string]string{"main": {"email": "p@mail.test"}}}}
	fm := &fakeMail{msgs: map[string][]inbox.Message{"p@mail.test": {
		{ID: "old", Received: time.Now().Add(-time.Hour), Text: "https://app.vendor.test/verify?t=old"}}}}
	r.mail.provider = fm
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if link, err := r.verificationLink(ctx, "main", time.Now(), map[string]bool{}); err == nil {
		t.Fatalf("an old email's link was followed: %s", link)
	}
	fm.mu.Lock()
	fm.msgs["p@mail.test"] = append(fm.msgs["p@mail.test"], inbox.Message{ID: "new", Received: time.Now(), Text: "https://app.vendor.test/verify?t=new"})
	fm.mu.Unlock()
	followed := map[string]bool{}
	if link, err := r.verificationLink(context.Background(), "main", time.Now().Add(-time.Minute), followed); err != nil || !strings.HasSuffix(link, "t=new") {
		t.Errorf("link %q %v", link, err)
	}
	// A page asking again sent a new email: the one followed already isn't followed twice, however
	// recent (the slack for the mail server's clock would still take it).
	ctx2, cancel2 := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel2()
	if link, err := r.verificationLink(ctx2, "main", time.Now().Add(-time.Minute), followed); err == nil {
		t.Errorf("the email already followed was followed again: %s", link)
	}
	fm.mu.Lock()
	fm.msgs["p@mail.test"] = append(fm.msgs["p@mail.test"], inbox.Message{ID: "again", Received: time.Now(), Text: "https://app.vendor.test/verify?t=again"})
	fm.mu.Unlock()
	if link, err := r.verificationLink(context.Background(), "main", time.Now().Add(-time.Minute), followed); err != nil || !strings.HasSuffix(link, "t=again") {
		t.Errorf("the new email: %q %v", link, err)
	}
}
