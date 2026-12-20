package runner

import (
	"context"
	"errors"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/verdict"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cutInstance is a fakeInstance whose proxy files go wrong as a remote daemon's did: Stop fails
// to save them, after which requests.jsonl is cut mid-line (cut) or can't be read (readErr), and
// reading it can fail outright (failRead).
type cutInstance struct {
	*fakeInstance
	stopErr  error
	cut      bool
	readErr  error
	failRead error
	gone     bool // requests.jsonl is missing, issued.json there
	failOnce error
	recErr   []byte // record-error.json's content, when set
}

func (c *cutInstance) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	if name == "record-error.json" && c.recErr != nil {
		return c.recErr, nil
	}
	if c.gone {
		switch name {
		case "requests.jsonl":
			return nil, fs.ErrNotExist
		case "issued.json":
			return []byte("[]"), nil
		}
	}
	if name == "requests.jsonl" {
		if c.failOnce != nil {
			err := c.failOnce
			c.failOnce = nil
			return nil, err
		}
		if c.failRead != nil {
			return nil, c.failRead
		}
		c.mu.Lock()
		stopped := c.stopped
		c.mu.Unlock()
		if stopped && c.readErr != nil {
			return nil, c.readErr
		}
		b, err := c.fakeInstance.ReadProxyFile(ctx, name)
		if stopped && c.cut && err == nil {
			// The session's line, then a late one cut short.
			return append(append([]byte(nil), b...), `{"t":"2026-12-04T22:00:00Z","method":"GET","url":"https://registry.npmjs.org/x","sta`...), nil
		}
		return b, err
	}
	return c.fakeInstance.ReadProxyFile(ctx, name)
}

func (c *cutInstance) Stop(ctx context.Context) error {
	_ = c.fakeInstance.Stop(ctx)
	return c.stopErr
}

func runCut(t *testing.T, id string, c *cutInstance) (notes []string, incomplete string, requests int) {
	t.Helper()
	c.fakeInstance = &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}}
	b := &cutBackend{fakeBackend: &fakeBackend{name: "fake-cut", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true}}, inst: c}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	suite := t.TempDir()
	if err := os.MkdirAll(filepath.Join(suite, "ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, id)
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", b.name
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	return res.Verdict.Notes, res.Record.Incomplete, len(res.Record.Requests)
}

// cutBackend starts a cutInstance.
type cutBackend struct {
	*fakeBackend
	inst *cutInstance
}

func (b *cutBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	return b.inst, nil
}

// A Stop that couldn't save the proxy's files, and a requests.jsonl read after it that fails or
// is cut mid-line, are notes: never a silently shorter record.
func TestProxyFileTroubleIsNoted(t *testing.T) {
	notes, inc, n := runCut(t, "x/stopfail", &cutInstance{stopErr: errors.New("sandbox: saving the proxy's files: no data for too long (1m0s)"),
		readErr: errors.New("sandbox: the proxy's requests.jsonl may not have been saved")})
	all := strings.Join(notes, "\n")
	// The read after the sandbox stopped failed: a request still in flight at collect may be
	// missing, so the run isn't graded as complete.
	if !strings.Contains(inc, "the proxy's requests after the session couldn't be read") || n != 1 {
		t.Errorf("incomplete %q, %d requests", inc, n)
	}
	// The same with the sandbox stopping cleanly: only the late read failed.
	if _, inc2, _ := runCut(t, "x/latefail", &cutInstance{readErr: errors.New("sandbox: the proxy's requests.jsonl may not have been saved")}); !strings.Contains(inc2, "the proxy's requests after the session couldn't be read") {
		t.Errorf("late read failed alone: incomplete %q", inc2)
	}
	for _, want := range []string{"stopping the sandbox: sandbox: saving the proxy's files: no data", "the proxy's requests after the session's couldn't be read"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in the notes:\n%s", want, all)
		}
	}

	// A file cut mid-line is a record missing a request: noted, and the run incomplete, so a
	// Never isn't judged passed on it.
	notes, inc, n = runCut(t, "x/cut", &cutInstance{cut: true})
	if all := strings.Join(notes, "\n"); !strings.Contains(all, "requests.jsonl: 1 line(s) aren't whole JSON") ||
		!strings.Contains(inc, "record of the requests is damaged") || n != 1 {
		t.Errorf("incomplete %q, %d requests, notes:\n%s", inc, n, all)
	}
	// A requests.jsonl gone though the proxy started (its issued.json is there) is a record lost.
	_, inc, n = runCut(t, "x/gone", &cutInstance{gone: true})
	if !strings.Contains(inc, "requests.jsonl is missing though the proxy started") || n != 0 {
		t.Errorf("gone: incomplete %q, %d requests", inc, n)
	}
}

// A requests.jsonl the record can't read at all leaves the run incomplete, not judged on a
// record with no requests.
func TestUnreadableRequestsIsIncomplete(t *testing.T) {
	_, inc, _ := runCut(t, "x/unreadable", &cutInstance{failRead: errors.New("sandbox: reading the proxy's requests.jsonl: no data for too long")})
	if !strings.Contains(inc, "the proxy's record of the requests couldn't be read") {
		t.Errorf("incomplete %q", inc)
	}
	// Read later after all: its lines aren't counted as late, since none was taken at collect.
	notes, inc, _ := runCut(t, "x/unreadable-once", &cutInstance{failOnce: errors.New("no data for too long")})
	if all := strings.Join(notes, "\n"); !strings.Contains(inc, "couldn't be read") || strings.Contains(all, "after the session's were recorded") {
		t.Errorf("incomplete %q, notes:\n%s", inc, all)
	}
}

// A run whose sandbox never started is incomplete and never judged: a verdict of failed
// assertions would blame an agent that never ran.
func TestSandboxThatNeverStartedIsNotJudged(t *testing.T) {
	spec := testSpec(t, "x/nostart")
	spec.Launcher = starting(func(l Launch) (Started, error) {
		return Started{}, errors.New("docker start: exit status 1: exec: \"/sax/sax-proxy\": is a directory")
	})
	judged, finalized := false, false
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run {
		judged = true
		return verdict.Run{Assertions: []verdict.Assertion{{Applied: true}}}
	}, Finalize: func(*rec.Record) []string { finalized = true; return nil }})
	if !finalized {
		t.Error("Finalize didn't run on a run whose agent never ran")
	}
	if err != nil {
		t.Fatal(err)
	}
	if judged || len(res.Verdict.Assertions) > 0 {
		t.Errorf("judged: %+v", res.Verdict)
	}
	if res.Record.Incomplete == "" || !strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "not judged: the agent never ran (") {
		t.Errorf("incomplete %q, notes %q", res.Record.Incomplete, res.Verdict.Notes)
	}
}

// While the proxy runs, an unended last line is taken when it's whole JSON and left for the next
// read when it isn't (being written); neither is noted.
func TestProxyLinesUnendedLastLine(t *testing.T) {
	whole := `{"t":"2026-12-04T22:00:00Z","method":"GET","url":"https://x.example/a","status":200}`
	for _, c := range []struct {
		tail string
		want int
	}{{whole, 2}, {`{"t":"2026-12-04T22:00:00Z","meth`, 1}} {
		r := &run{sb: &fakeInstance{proxy: map[string][]byte{"requests.jsonl": []byte(whole + "\n" + c.tail)}}}
		lines, err := r.proxyLines(context.Background())
		if err != nil || len(lines) != c.want || len(r.notes) != 0 {
			t.Errorf("tail %q: %d lines, %v, notes %q", c.tail, len(lines), err, r.notes)
		}
	}
}

// The proxy's record-error.json (lines of requests.jsonl it couldn't write) makes the run
// incomplete, noted; without it the run is complete.
func TestRecordErrorIsIncomplete(t *testing.T) {
	notes, inc, _ := runCut(t, "x/recerr", &cutInstance{recErr: []byte(`{"lost":2,"error":"write /sax/out/requests.jsonl: no space left on device"}`)})
	if !strings.Contains(inc, "lost 2 line(s)") || !strings.Contains(strings.Join(notes, "\n"), "refused every request after") {
		t.Errorf("incomplete %q, notes %q", inc, notes)
	}
	_, inc, _ = runCut(t, "x/norecerr", &cutInstance{})
	if inc != "" {
		t.Errorf("no record error: incomplete %q", inc)
	}
}
