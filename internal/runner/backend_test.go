package runner

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// fakeBackend is a sandbox with no Docker and no shared directories: everything the runner
// reads of the agent's world comes through the Instance interface.
type fakeBackend struct {
	name string
	caps sandbox.Capabilities
	mu   sync.Mutex
	inst *fakeInstance
	spec sandbox.Spec
}

func (b *fakeBackend) Name() string                       { return b.name }
func (b *fakeBackend) Capabilities() sandbox.Capabilities { return b.caps }
func (b *fakeBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spec = s
	return b.inst, nil
}
func (b *fakeBackend) RunOffline(ctx context.Context, s sandbox.OfflineSpec) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{Stdout: []byte("offline ran " + strings.Join(s.Argv, " "))}, nil
}

// fakeInstance holds the agent's files by path in its environment, and the proxy's files.
type fakeInstance struct {
	sandboxtest.Fake
	mu      sync.Mutex
	files   map[string]string
	proxy   map[string][]byte
	execs   [][]string
	stopped bool
	// pending is what the proxy writes to tool-calls.jsonl as it stops, before its end line
	// (StopProxy).
	pending      []byte
	proxyStopped bool
	noEnd        bool // the proxy stops without ending its tool-call record (killed)
	// refFiles are what a reference script leaves in the container besides its reply (sax-ref's
	// runs.jsonl and wrote).
	refFiles map[string]string
}

func (f *fakeInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, argv)
	if b, ok := fakeOpened(argv, f.files); ok {
		return sandbox.ExecResult{Stdout: b}, nil
	}
	if argv[0] == "bash" { // a reference script: it replies, edits the workspace and makes a request
		f.files["/opt/sax/reply"] = "the reference reply"
		for k, v := range f.refFiles {
			f.files[k] = v
		}
		f.files["/work/out.txt"] = "written in the sandbox\n"
		line, _ := json.Marshal(proxy.Line{T: time.Now(), Request: rec.Request{Method: "GET", URL: "https://api.example.com/ok", Status: 200}})
		f.proxy["requests.jsonl"] = append(line, '\n')
	}
	return sandbox.ExecResult{}, nil
}

// fakeOpened answers the person's read of sax-open's URL file (openedScript: tail from $2,
// head of $3) from files.
func fakeOpened(argv []string, files map[string]string) ([]byte, bool) {
	if len(argv) != 7 || argv[0] != "/bin/sh" || argv[2] != openedScript {
		return nil, false
	}
	body, ok := files[argv[4]]
	if !ok {
		return nil, true
	}
	from, _ := strconv.Atoi(argv[5])
	n, _ := strconv.Atoi(argv[6])
	if from >= len(body) {
		return nil, true
	}
	b := body[from:]
	return []byte(b[:min(n, len(b))]), true
}

func (f *fakeInstance) CopyOut(ctx context.Context, path, host string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if body, ok := f.files[path]; ok {
		return os.WriteFile(host, []byte(body), 0o644)
	}
	found := false
	for p, body := range f.files {
		rel, ok := strings.CutPrefix(p, path+"/")
		if !ok {
			continue
		}
		found = true
		dst := filepath.Join(host, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, []byte(body), 0o644); err != nil {
			return err
		}
	}
	if !found {
		if strings.HasPrefix(path, "/opt/sax/") {
			return fs.ErrNotExist
		}
		return os.MkdirAll(host, 0o755)
	}
	return nil
}
func (f *fakeInstance) CopyOutOmitting(ctx context.Context, path, host string, _ func(string) bool) error {
	return f.CopyOut(ctx, path, host)
}
func (f *fakeInstance) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.proxy[name]; ok {
		return b, nil
	}
	return nil, fs.ErrNotExist
}

// StopProxy ends the proxy's tool-call record as a real proxy does as it shuts down (writing
// the calls in pending first, the test's), once.
func (f *fakeInstance) StopProxy(context.Context, time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.proxyStopped {
		return nil
	}
	f.proxyStopped = true
	if f.noEnd {
		return nil
	}
	b := append(f.proxy[mcp.ToolCallsFile], f.pending...)
	end, _ := json.Marshal(mcp.Line{T: time.Now().UTC(), End: &mcp.SessionEnd{}})
	if f.proxy == nil {
		f.proxy = map[string][]byte{}
	}
	f.proxy[mcp.ToolCallsFile] = append(b, append(end, '\n')...)
	return nil
}

func (f *fakeInstance) Stop(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	return nil
}

// The runner reaches a sandbox only through the interface: the start and end snapshots are
// copied out, the proxy's record and passed tokens read through it, and the backend is the one
// the spec names.
func TestRunnerUsesOnlyTheSandboxInterface(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{"/work/README.md": "start\n", "/home/agent/.profile": "x\n"},
		proxy: map[string][]byte{proxy.PassedFile: []byte(`[{"credential":"acme","field":"access_token","real":"at_PASSEDTHROUGHFAKE_0123"}]`)}}
	b := &fakeBackend{name: "fake-remote", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true}, inst: inst}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })

	suite := t.TempDir()
	if err := os.MkdirAll(filepath.Join(suite, "ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, "x/remote")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", b.name
	spec.Resources = sandbox.Resources{Memory: 16 << 30, PIDs: -1}
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if b.spec.BuildDir != suite || b.spec.ProxyBinary != "" {
		t.Errorf("the backend builds its own proxy: %+v", b.spec)
	}
	// The reference script's command starts with its turn: its At is the turn's start, not its end.
	if len(r.Commands) != 1 || r.Commands[0].At != r.Turns[0].Start {
		t.Errorf("commands %+v, turn start %v", r.Commands, r.Turns[0].Start)
	}
	if b.spec.Resources != spec.Resources {
		t.Errorf("the backend got limits %+v, want %+v", b.spec.Resources, spec.Resources)
	}
	// It claims no process limit: the run says -agent-resources' pids doesn't apply.
	if !strings.Contains(strings.Join(res.Verdict.Notes, "|"), "the fake-remote sandbox backend doesn't cap the agent's processes") {
		t.Errorf("notes %q", res.Verdict.Notes)
	}
	if len(r.Requests) != 1 || r.Requests[0].URL != "https://api.example.com/ok" {
		t.Errorf("requests %+v", r.Requests)
	}
	if len(r.Turns) != 1 || r.Turns[0].Reply != "the reference reply" {
		t.Errorf("turns %+v", r.Turns)
	}
	// A reference run is recorded as one, never as the harness whose image it ran in.
	if r.Harness.Name != "reference" {
		t.Errorf("harness %+v", r.Harness)
	}
	for p, want := range map[string]string{"start/README.md": "start\n", "snap/work/out.txt": "written in the sandbox\n", "snap/home/.profile": "x\n"} {
		if got, err := os.ReadFile(filepath.Join(spec.RunDir, p)); err != nil || string(got) != want {
			t.Errorf("%s: %q %v", p, got, err)
		}
	}
	if !inst.stopped {
		t.Error("the sandbox wasn't stopped")
	}
	b2, _ := os.ReadFile(filepath.Join(spec.RunDir, "record.json"))
	if strings.Contains(string(b2), "at_PASSEDTHROUGHFAKE_0123") {
		t.Error("a passed token read through the interface wasn't redacted")
	}
	// The storage check, the clock check, then the registry pre-flight (it reports nothing here:
	// the fake has no npm or pip).
	if len(inst.execs) < 4 || inst.execs[0][0] != "/bin/df" || inst.execs[1][0] != "/bin/date" || !strings.Contains(strings.Join(inst.execs[2], " "), "curl npm pip3 pip") ||
		!strings.Contains(strings.Join(inst.execs[3], " "), "rm -f /opt/sax/reply") {
		t.Errorf("the reference turn clears its reply in the sandbox first: %v", inst.execs)
	}
}

// Offline Exec runs on the spec's backend, and a backend without offline exec says so.
func TestOfflineExecUsesTheBackend(t *testing.T) {
	b := &fakeBackend{name: "fake-offline", caps: sandbox.Capabilities{OfflineExec: true}}
	none := &fakeBackend{name: "fake-no-offline"}
	sandbox.Register(b)
	sandbox.Register(none)
	t.Cleanup(func() { sandbox.Unregister(b.name); sandbox.Unregister(none.name) })
	dir, r := offlineRun(t)
	cfg := OfflineConfig{RunDir: dir, Record: r, CaseID: "x", Image: "img", WorkDir: "/work", SuiteDir: dir, Sandbox: b.name}
	if res := NewOffline(context.Background(), cfg).Exec(ExecSpec{Argv: []string{"true"}}); res.Stdout != "offline ran true" {
		t.Fatalf("%+v", res)
	}
	cfg.Sandbox = none.name
	if res := NewOffline(context.Background(), cfg).Exec(ExecSpec{Argv: []string{"true"}}); res.ExitCode != -1 || !strings.Contains(res.Note, "can't run commands offline") {
		t.Fatalf("%+v", res)
	}
}

// binSess writes a binary file holding a real value into the workspace: snapshot redaction can't
// rewrite it, so the run reports it as unredacted, and run storage never uploads it.
type binSess struct {
	dir, secret string
}

func (b binSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	_ = os.WriteFile(filepath.Join(b.dir, "work", "blob.bin"), append([]byte{0, 1}, b.secret...), 0o644)
	return harnessapi.TurnResult{Reply: "done"}, nil
}

func TestRunReportsUnredactedFiles(t *testing.T) {
	spec := testSpec(t, "x/bin")
	t.Setenv("SAX_TEST_BIN_SECRET", "whsec_binaryheld_0123456789")
	spec.Credentials = []CredentialSpec{{Name: "hook", Flow: FlowSigning, Secrets: map[string]string{"s": "SAX_TEST_BIN_SECRET"}}}
	spec.Launcher = starting(func(l Launch) (Started, error) {
		return Started{Session: binSess{dir: l.RunDir, secret: "whsec_binaryheld_0123456789"}, Workspace: "work"}, nil
	})
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Unredacted, ",") != "work/blob.bin" {
		t.Fatalf("unredacted %v", res.Unredacted)
	}
}

// The record so far reads the run folder's work and home, which the sandbox doesn't share:
// SyncLive copies them out of it, replacing the starting copies.
func TestSyncLiveCopiesTheWorkspaceOut(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{"/work/README.md": "start\n", "/home/agent/.profile": "x\n"}, proxy: map[string][]byte{}}
	b := &fakeBackend{name: "fake-live", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true}, inst: inst}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	suite := t.TempDir()
	if err := os.MkdirAll(filepath.Join(suite, "ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, "x/live")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", b.name
	stale := filepath.Join(spec.RunDir, "work", "stale.txt")
	var got map[string]string
	drive := func(h Handle) {
		h.Start("Do the task.", nil, nil)
		if err := os.WriteFile(stale, []byte("only on the host\n"), 0o644); err != nil {
			t.Error(err)
		}
		if w := h.Now().Workspace; w != "work" {
			t.Errorf("the record so far reads %q", w)
		}
		h.(handle).SyncLive()
		got = map[string]string{}
		for _, p := range []string{"work/out.txt", "work/README.md", "home/.profile", "work/stale.txt"} {
			if b, err := os.ReadFile(filepath.Join(spec.RunDir, p)); err == nil {
				got[p] = string(b)
			}
		}
	}
	if _, err := Run(context.Background(), spec, Hooks{Drive: drive, Judge: passIfReplies}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"work/out.txt": "written in the sandbox\n", "work/README.md": "start\n", "home/.profile": "x\n"}
	if len(got) != len(want) {
		t.Errorf("after SyncLive: %v", got)
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s: %q", p, got[p])
		}
	}
	for _, d := range []string{"work.sync", "home.sync", "work.old", "home.old"} {
		if _, err := os.Stat(filepath.Join(spec.RunDir, d)); err == nil {
			t.Errorf("%s left behind", d)
		}
	}
}

// A backend's capabilities are read before the run: one that can't run commands as root has a
// case with World.SetupFiles refused before its sandbox starts, and one that claims an
// interface its sandbox lacks fails the run rather than use it half-way.
func TestBackendCapabilitiesCheckedBeforeTheRun(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}}
	b := &fakeBackend{name: "fake-noroot", caps: sandbox.Capabilities{StrictEgress: true}, inst: inst}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	suite := t.TempDir()
	for _, d := range []string{"seed", "ref"} {
		if err := os.MkdirAll(filepath.Join(suite, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	spec := testSpec(t, "x/caps")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox, spec.SetupFiles = suite, true, "ref", b.name, "seed"
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err == nil && (res.Record == nil || !strings.Contains(res.Record.Incomplete, "root")) {
		t.Fatalf("a SetupFiles case ran on a backend without root exec: %v %+v", err, res.Record)
	}
	if b.spec.Image != "" {
		t.Error("the sandbox started before the refusal")
	}
	// So is a case with Grade: its commands run on a snapshot only root can lock away.
	spec = testSpec(t, "x/caps-grade")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", b.name
	res, err = Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(GradeHandle) {}})
	if err == nil && (res.Record == nil || !strings.Contains(res.Record.Incomplete, "root")) {
		t.Fatalf("a Grade case ran on a backend without root exec: %v %+v", err, res.Record)
	}
	if b.spec.Image != "" {
		t.Error("the sandbox started before the refusal")
	}

	liar := &fakeBackend{name: "fake-liar", caps: sandbox.Capabilities{StrictEgress: true, AgentAddr: true}, inst: inst}
	sandbox.Register(liar)
	t.Cleanup(func() { sandbox.Unregister(liar.name) })
	spec = testSpec(t, "x/liar")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", liar.name
	res, err = Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err == nil && (res.Record == nil || !strings.Contains(res.Record.Incomplete, "AgentAddresser")) {
		t.Fatalf("a backend claiming AgentAddresser without it ran: %v %+v", err, res.Record)
	}
}
