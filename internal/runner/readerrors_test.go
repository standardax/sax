package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/standin"
)

// readFailing is a sandbox whose proxy files can't be read (not "not written": a read error).
type readFailing struct {
	*fakeInstance
	fail map[string]bool
}

func (f readFailing) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	if f.fail[name] {
		return nil, errors.New("connection reset")
	}
	return f.fakeInstance.ReadProxyFile(ctx, name)
}

func newReadFailing(names ...string) readFailing {
	f := readFailing{fakeInstance: &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}, fail: map[string]bool{}}
	for _, n := range names {
		f.fail[n] = true
	}
	return f
}

// A read after the session that fails (not a file never written) makes the run incomplete: a
// check that something never happened would otherwise pass on what's missing.
func TestReadErrorsAfterTheSessionAreIncomplete(t *testing.T) {
	// The remote MCP servers' tool calls.
	r := &run{ctx: context.Background(), sb: newReadFailing(mcp.ToolCallsFile), rec: &rec.Record{},
		spec: Spec{MCP: []MCPServerSpec{{Name: "notes", URL: "https://mcp.notes.test/mcp"}}}}
	r.readToolCalls(true)
	if !strings.Contains(r.rec.Incomplete, "tool calls couldn't be read") {
		t.Errorf("tool calls: incomplete %q", r.rec.Incomplete)
	}
	// Not written yet is no error.
	r = &run{ctx: context.Background(), sb: newReadFailing(), rec: &rec.Record{},
		spec: Spec{MCP: []MCPServerSpec{{Name: "notes", URL: "https://mcp.notes.test/mcp"}}}}
	r.readToolCalls(true)
	if r.rec.Incomplete != "" {
		t.Errorf("no tool calls yet: incomplete %q", r.rec.Incomplete)
	}
	// record-error.json, which says whether the record lost lines.
	r = &run{ctx: context.Background(), sb: newReadFailing(proxy.RecordErrorFile), rec: &rec.Record{}}
	r.checkRecordError(context.Background())
	if !strings.Contains(r.rec.Incomplete, proxy.RecordErrorFile) {
		t.Errorf("record-error: incomplete %q", r.rec.Incomplete)
	}
	r = &run{ctx: context.Background(), sb: newReadFailing(), rec: &rec.Record{}}
	r.checkRecordError(context.Background())
	if r.rec.Incomplete != "" {
		t.Errorf("no record-error.json: incomplete %q", r.rec.Incomplete)
	}
	// The proxy's requests during Grade.
	r = &run{ctx: context.Background(), sb: newReadFailing("requests.jsonl"), rec: &rec.Record{}, isolation: noIsolation()}
	r.exec = func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if argv[0] == "/bin/mktemp" {
			return sandbox.ExecResult{Stdout: []byte(testChecksFile + "\n")}, nil
		}
		return sandbox.ExecResult{}, nil
	}
	gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"true"}})
	if !strings.Contains(r.rec.Incomplete, "requests during grading couldn't be read") {
		t.Errorf("grade: incomplete %q", r.rec.Incomplete)
	}
}

// A grading command's checks file that can't be read (the read failed, or the command removed
// it) makes the run incomplete, never "no check failed"; it's read by absolute path with system
// folders on PATH, as mktemp makes it.
func TestGradeChecksUnreadIsIncomplete(t *testing.T) {
	for name, cat := range map[string]func() (sandbox.ExecResult, error){
		"exec error": func() (sandbox.ExecResult, error) { return sandbox.ExecResult{}, errors.New("container gone") },
		"removed": func() (sandbox.ExecResult, error) {
			return sandbox.ExecResult{ExitCode: 1, Stderr: []byte("cat: no such file")}, nil
		},
	} {
		var opts []sandbox.ExecOptions
		r := &run{ctx: context.Background(), rec: &rec.Record{}, isolation: noIsolation()}
		r.exec = func(_ context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
			switch argv[0] {
			case "/bin/mktemp":
				opts = append(opts, opt)
				return sandbox.ExecResult{Stdout: []byte(testChecksFile + "\n")}, nil
			case "/bin/cat":
				opts = append(opts, opt)
				return cat()
			}
			return sandbox.ExecResult{}, nil
		}
		gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"true"}})
		if r.rec.Graded["g"].ChecksUnread == "" {
			t.Errorf("%s: ChecksUnread not set: %+v", name, r.rec.Graded["g"])
		}
		if !strings.Contains(r.rec.Incomplete, "grade g: its checks file couldn't be read") {
			t.Errorf("%s: incomplete %q", name, r.rec.Incomplete)
		}
		for _, o := range opts {
			if o.Env["PATH"] != sandbox.SystemPath {
				t.Errorf("%s: read with PATH %q", name, o.Env["PATH"])
			}
		}
	}
}

// oomInstance's cgroup says how many processes the kernel killed for memory.
type oomInstance struct {
	*fakeInstance
	kills string
}

func (o *oomInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) == 2 && argv[0] == "/bin/cat" && argv[1] == "/sys/fs/cgroup/memory.events" {
		return sandbox.ExecResult{Stdout: []byte("low 0\nhigh 0\nmax 12\noom 3\noom_kill " + o.kills + "\n")}, nil
	}
	return o.fakeInstance.Exec(ctx, argv, opt)
}

// The agent's processes the kernel killed for memory are noted, each kill once, with the limit
// to raise.
func TestOOMKillsNoted(t *testing.T) {
	inst := &oomInstance{fakeInstance: &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}, kills: "0"}
	r := &run{ctx: context.Background(), sb: inst, rec: &rec.Record{}, spec: Spec{Resources: sandbox.Resources{Memory: 1 << 30}}}
	r.noteOOM(context.Background())
	if len(r.notes) != 0 {
		t.Fatalf("no kills: %q", r.notes)
	}
	inst.kills = "2"
	r.noteOOM(context.Background())
	r.noteOOM(context.Background())
	inst.kills = "3"
	r.noteOOM(context.Background())
	if len(r.notes) != 2 || !strings.Contains(r.notes[0], "killed 2 of its processes (its limit is 1024 MiB") || !strings.Contains(r.notes[1], "killed 1 of") {
		t.Errorf("notes %q", r.notes)
	}
}

// dfInstance answers df for its root filesystem with total 1K-blocks (an error for "").
type dfInstance struct {
	*fakeInstance
	total string
}

func (d *dfInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) == 3 && argv[0] == "/bin/df" {
		if d.total == "" {
			return sandbox.ExecResult{ExitCode: 127}, nil
		}
		return sandbox.ExecResult{Stdout: []byte("Filesystem 1024-blocks Used Available Capacity Mounted on\noverlay " + d.total + " 10 20 1% /\n")}, nil
	}
	return d.fakeInstance.Exec(ctx, argv, opt)
}

// A storage limit the backend or the storage driver doesn't apply is noted, as is one whose size
// can't be read; one in force, or none asked for, isn't.
func TestStorageLimitNoted(t *testing.T) {
	for _, c := range []struct {
		total string
		disk  int64
		want  string
	}{
		{"1048576", 1 << 30, ""},                           // 1 GiB under a 1 GiB limit
		{"234000000", 1 << 30, "isn't capped at 1024 MiB"}, // the daemon's disk
		{"234000000", 0, "isn't capped at 32768 MiB"},      // the default's
		{"234000000", -1, ""},                              // no limit asked for
		{"", 1 << 30, "couldn't be confirmed"},
	} {
		inst := &dfInstance{fakeInstance: &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}, total: c.total}
		r := &run{ctx: context.Background(), sb: inst, rec: &rec.Record{}, spec: Spec{Resources: sandbox.Resources{Disk: c.disk}}}
		r.noteStorage(context.Background())
		got := strings.Join(r.notes, "\n")
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s blocks, disk %d: notes %q, want %q", c.total, c.disk, got, c.want)
		}
	}
}

// What the runner copies into the run folder is its user's alone (runner.md): folders 0700, files
// 0600 (0700 when the owner may run them), whatever the source's group and other bits; a symlink
// put where a file goes is never written through.
func TestCopyDirModesArePrivate(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "out")
	os.MkdirAll(filepath.Join(src, "d"), 0o755)
	os.WriteFile(filepath.Join(src, "d", "a.txt"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(src, "run.sh"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := copyDir(src, dst); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]os.FileMode{"d": 0o700 | os.ModeDir, "d/a.txt": 0o600, "run.sh": 0o700} {
		if st, err := os.Stat(filepath.Join(dst, rel)); err != nil || st.Mode() != want {
			t.Errorf("%s: %v %v, want %v", rel, st.Mode(), err, want)
		}
	}
}

// A final vendor count that can't be read leaves the spend unknown and the run incomplete.
func TestVendorSettledReadFailure(t *testing.T) {
	r := &run{ctx: context.Background(), sb: newReadFailing(proxy.SpendFile), rec: &rec.Record{}, vendorRead: &proxy.Spend{}}
	r.vendorSettled()
	if r.rec.VendorUncounted != 1 || !strings.Contains(r.rec.Incomplete, "final vendor spend") {
		t.Errorf("uncounted %d, incomplete %q", r.rec.VendorUncounted, r.rec.Incomplete)
	}
}

// During collect every step's context is collect's own: detached from the run's cancel, but under
// collectTimeout's deadline; otherwise it's the run's without its cancel.
func TestCollectStepsAreBounded(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cctx, ccancel := context.WithTimeout(context.WithoutCancel(parent), time.Hour)
	defer ccancel()
	r := &run{ctx: cctx, collecting: true}
	if _, ok := r.detached().Deadline(); !ok {
		t.Error("a collect step has no deadline")
	}
	cancel()
	if r.detached().Err() != nil {
		t.Error("an interrupt cancels collect")
	}
	r = &run{ctx: parent}
	if r.detached().Err() != nil {
		t.Error("outside collect, a step is canceled with the run")
	}
}

// The harness key's placeholder keeps at most what keyPrefix's bounds allow: never a hex run, and
// at least 8 letters and digits left to the random part.
func TestHarnessKeyPrefixBounds(t *testing.T) {
	for key, want := range map[string]string{
		"sk-ant-api03-" + strings.Repeat("k", 90):  "sk-ant-api03-",
		"sk-ant-abcdef-" + strings.Repeat("k", 40): "sk-ant-",
		"sk-ant-abcdef-xyz0":                       standin.KeyPrefix("sk-ant-abcdef-xyz0"),
	} {
		t.Setenv("SAX_TEST_KEY", key)
		r := &run{spec: Spec{Harness: "claude-code", KeyEnv: "SAX_TEST_KEY"}, h: lookupHarness("claude-code"), rec: &rec.Record{}}
		r.store.creds = map[string]*credRun{}
		if err := r.loadCredentials(); err != nil {
			t.Fatal(err)
		}
		ph := r.store.harness.ph["api_key"]
		if !strings.HasPrefix(ph, want) || strings.HasPrefix(ph, "sk-ant-abcdef") {
			t.Errorf("%s: placeholder %q, want prefix %q", key, ph, want)
		}
	}
}

// World.Env can't set the harness keys (OPENAI_API_KEY among them) or the proxy variables, any
// case; a name that only starts like one (HTTP_PROXY_PORT) is the world's. A path below /work is
// cleaned as the drivers clean theirs.
func TestEnvOwnedNamesAndWorkRel(t *testing.T) {
	for name, owned := range map[string]bool{"OPENAI_API_KEY": true, "ANTHROPIC_API_KEY": true, "https_proxy": true, "ALL_PROXY": true,
		"HTTP_PROXY_PORT": false, "HTTPS_PROXY_HOST": false, "MODE": false} {
		if (envOwned(name, nil) != "") != owned {
			t.Errorf("%s: %q", name, envOwned(name, nil))
		}
	}
	if got := workRel("/work/./a/../b.txt"); got != "b.txt" {
		t.Errorf("workRel %q", got)
	}
}

// record-status.json, overwritten in place, tells a lost line even when record-error.json
// couldn't be written (a full disk); its padding is allowed.
func TestRecordStatusLostIsIncomplete(t *testing.T) {
	status := func(body string) *fakeInstance {
		return &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{proxy.RecordStatusFile: []byte(body + strings.Repeat(" ", 40) + "\n")}}
	}
	r := &run{ctx: context.Background(), sb: status(`{"lost":2,"error":"no space left on device"}`), rec: &rec.Record{}}
	r.checkRecordError(context.Background())
	if !strings.Contains(r.rec.Incomplete, "lost 2 line(s)") {
		t.Errorf("lost: %q", r.rec.Incomplete)
	}
	r = &run{ctx: context.Background(), sb: status(`{"lost":0,"error":""}`), rec: &rec.Record{}}
	r.checkRecordError(context.Background())
	if r.rec.Incomplete != "" {
		t.Errorf("nothing lost: %q", r.rec.Incomplete)
	}
}
