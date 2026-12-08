package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"context"

	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// A turn's transcript that can't be written is noted once and leaves the run incomplete, never
// dropped silently.
func TestTranscriptWriteErrorIsIncomplete(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "turns"), nil, 0o600) // a file where the folder goes
	r := &run{runDir: dir, rec: &rec.Record{}}
	r.writeTranscript("1-start.jsonl", []byte("{}\n"))
	r.writeTranscript("2-next.jsonl", []byte("{}\n"))
	if !strings.Contains(r.rec.Incomplete, "transcript couldn't be written") || len(r.notes) != 1 {
		t.Fatalf("incomplete %q notes %q", r.rec.Incomplete, r.notes)
	}
}

// A run with Cleanup and no Reset still cleans up when sax's own code panics after the session.
// A stand-in plays the session: the real harness would call the model API with the test's fake
// key, and wait out its retries.
func TestCleanupRunsOnAPanicWithoutReset(t *testing.T) {
	spec := testSpec(t, "env/panic")
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}}, nil })
	spec.PostSessionNotes = func(*rec.Record) []string { panic("boom") }
	cleaned := false
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies,
			Cleanup: func(SetupHandle, *rec.Record) error { cleaned = true; return nil }})
	}()
	if recovered != "boom" {
		t.Fatalf("Run ended with %v, not the panic after the session", recovered)
	}
	if !cleaned {
		t.Error("Cleanup didn't run after a panic in a run without Reset")
	}
}

// An email from a provider in a sidecar (Mailpit) carries the sandbox's clock: its time is
// corrected for the skew, as the proxy's are; a hosted provider's is real time.
func TestSidecarMailTimesSkewCorrected(t *testing.T) {
	started := time.Now().Add(-time.Minute)
	r := &run{rec: &rec.Record{Started: started}, clockSkew: 30 * time.Second}
	received := started.Add(40 * time.Second) // the sandbox's clock: 10 s into the run
	if e := r.email(inbox.Inbox{Name: "agent"}, inbox.Message{Received: received}, inbox.Message{}); e.At != 40*time.Second {
		t.Errorf("hosted: at %s", e.At)
	}
	r.mail.sandboxClock = true
	if e := r.email(inbox.Inbox{Name: "agent"}, inbox.Message{Received: received}, inbox.Message{}); e.At != 10*time.Second {
		t.Errorf("sidecar: at %s, want 10s", e.At)
	}
}

// date's "+%s.%N" is read as integers, nanoseconds exact; anything else isn't a reading.
func TestParseEpoch(t *testing.T) {
	for in, want := range map[string]int64{"1765000000.123456789": 1765000000123456789, "1765000000.5": 1765000000500000000, "1765000000": 1765000000000000000} {
		if got, ok := parseEpoch(in); !ok || got.UnixNano() != want {
			t.Errorf("%q: %d %v", in, got.UnixNano(), ok)
		}
	}
	for _, in := range []string{"", "N", "%s.%N", "-5.1", "12.x"} {
		if _, ok := parseEpoch(in); ok {
			t.Errorf("%q read", in)
		}
	}
}

// A clock that can't be read precisely is noted, at the start (times aren't corrected) and at the
// end (a drift wasn't checked), never dropped silently.
func TestUnreadableClockNoted(t *testing.T) {
	r := &run{ctx: context.Background(), rec: &rec.Record{}}
	r.measureSkew(failingExec{&fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}})
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "aren't corrected for its skew") {
		t.Fatalf("start: %q", r.notes)
	}
	r.notes, r.skewRead = nil, true
	r.remeasureSkew(failingExec{&fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}})
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "drift during it wasn't checked") {
		t.Fatalf("end: %q", r.notes)
	}
}

// A harness command named bare runs from root's folders when the lookup finds it there (and only
// a path in one of them is taken), by name when it isn't there, and not at all when the agent could
// replace it; a lookup is kept for the run.
func TestHarnessCommandFromRootsFolders(t *testing.T) {
	for _, tc := range []struct {
		out     string
		code    int
		want    string
		wantErr bool
	}{
		{"/usr/local/bin/claude\n", 0, "/usr/local/bin/claude", false},
		{"/home/agent/.local/bin/claude\n", 0, "", false},
		{"", 1, "", false},
		{"", 3, "", true},
	} {
		calls := 0
		in := &scriptedInstance{fakeInstance: &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}},
			exec: func(argv []string, opt sandbox.ExecOptions) sandbox.ExecResult {
				calls++
				if argv[0] != "/bin/sh" || argv[2] != findCommand || argv[4] != "claude" || opt.Env["PATH"] != sandbox.SystemPath {
					t.Errorf("lookup %q env %v", argv, opt.Env)
				}
				return sandbox.ExecResult{Stdout: []byte(tc.out), ExitCode: tc.code}
			}}
		r := &run{ctx: context.Background(), rec: &rec.Record{}}
		p, err := r.harnessCommand(context.Background(), in, "claude")
		if p != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("%q exit %d: %q %v", tc.out, tc.code, p, err)
		}
		if !tc.wantErr {
			r.harnessCommand(context.Background(), in, "claude")
			if calls != 1 {
				t.Errorf("%q: looked up %d times", tc.out, calls)
			}
		}
	}
}

// scriptedInstance answers Exec with exec.
type scriptedInstance struct {
	*fakeInstance
	exec func([]string, sandbox.ExecOptions) sandbox.ExecResult
}

func (s *scriptedInstance) Exec(_ context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return s.exec(argv, opt), nil
}
