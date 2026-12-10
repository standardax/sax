package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// sessions reads every session record of e's host as the runner does at collect (final, an end
// line required), failing the test on a record that doesn't read.
func (e *hostEnvT) sessions() []Session {
	e.t.Helper()
	var b bytes.Buffer
	if err := WriteHostRecords(&b, e.records, MaxHostRecords); err != nil {
		e.t.Fatal(err)
	}
	var out []Session
	if _, err := ReadHostRecords(&b, MaxHostRecords, func(name string, rb []byte) error {
		s, err := ParseSession(rb, true, true)
		if err != nil {
			e.t.Errorf("%s: %v\n%s", name, err, rb)
		}
		out = append(out, s)
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// openSession starts a relay session whose stdin stays open until the returned close; its first
// line is sent at once.
func (e *hostEnvT) openSession(first string) (closeConn func(), done <-chan error) {
	e.t.Helper()
	conn, err := net.Dial("tcp", e.h.Addr().String())
	if err != nil {
		e.t.Fatal(err)
	}
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan error, 1)
	go func() {
		_, err := Relay(ctx, conn, "notes", nil, pr, io.Discard)
		ch <- err
	}()
	pw.Write([]byte(first + "\n"))
	return func() { cancel(); conn.Close(); pw.Close() }, ch
}

const initLine = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`

// A session's record says how it ended and whether its server started: a client that gives up on
// a server that never answers (and ignores SIGTERM) ends it, the server's group is killed after
// the grace, and its record ends client_closed with no started line, saying when it began and
// when the client went; a server that answers initialize started; one that takes a tools/call
// started before the call's line; one that exits on its own says its code.
func TestSessionRecordSaysHowItEnded(t *testing.T) {
	t.Run("client gave up", func(t *testing.T) {
		e := startHost(t)
		cfg := e.config()
		ready := filepath.Join(t.TempDir(), "ready")
		// The server reads the client's initialize line before it says it's ready, so the tap has
		// marked the session asked (it does so before forwarding) by the time the test closes it.
		cfg.Cmd = []string{"sh", "-c", `trap "" TERM; read -r _; : > "$0"; while :; do sleep 1; done`, ready} // never answers
		if err := e.init(cfg); err != nil {
			t.Fatal(err)
		}
		closeConn, done := e.openSession(initLine)
		waitReady(t, ready, done)
		closeConn()
		deadline := time.Now().Add(15 * time.Second)
		for len(e.h.running()) > 0 && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if n := len(e.h.running()); n > 0 {
			t.Fatalf("%d session(s) still running after the client went: the server outlived it", n)
		}
		ss := e.sessions()
		if len(ss) != 1 || ss[0].End == nil {
			t.Fatalf("sessions: %+v", ss)
		}
		s := ss[0]
		if s.Started != "" || len(s.Calls) != 0 || s.End.How != EndClientClosed || s.End.Code != nil ||
			s.End.Began.IsZero() || s.End.Canceled.Before(s.End.Began) || s.End.HostFault() || !s.End.Asked {
			t.Errorf("record: started %q, %d calls, end %+v", s.Started, len(s.Calls), s.End)
		}
	})
	t.Run("answered initialize", func(t *testing.T) {
		e := startHost(t)
		if err := e.init(e.config()); err != nil {
			t.Fatal(err)
		}
		if _, _, err := e.session("notes", nil, initLine+"\n"); err != nil {
			t.Fatal(err)
		}
		ss := e.sessions()
		if len(ss) != 1 || ss[0].Started != StartedByInitialize || ss[0].End.How != EndExited || ss[0].End.Code == nil || *ss[0].End.Code != 0 {
			t.Errorf("sessions: %+v", ss)
		}
	})
	t.Run("took a call", func(t *testing.T) {
		e := startHost(t)
		if err := e.init(e.config()); err != nil {
			t.Fatal(err)
		}
		if _, _, err := e.session("notes", nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add"}}`+"\n"); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(onlyRecord(t, e.records))
		if lines := strings.Split(strings.TrimSpace(string(b)), "\n"); len(lines) != 3 || !strings.Contains(lines[0], `"started":"tools/call"`) || !strings.Contains(lines[1], `"tool":"add"`) {
			t.Errorf("record:\n%s", b)
		}
	})
	t.Run("exited", func(t *testing.T) {
		e := startHost(t)
		cfg := e.config()
		cfg.Cmd = []string{"sh", "-c", "exit 3"}
		if err := e.init(cfg); err != nil {
			t.Fatal(err)
		}
		e.session("notes", nil, initLine+"\n")
		ss := e.sessions()
		if len(ss) != 1 || ss[0].Started != "" || ss[0].End.How != EndExited || ss[0].End.Code == nil || *ss[0].End.Code != 3 {
			t.Errorf("sessions: %+v", ss)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		e := startHost(t)
		cfg := e.config()
		ready := filepath.Join(t.TempDir(), "ready")
		cfg.Cmd = []string{"sh", "-c", `trap "" TERM; read -r _; : > "$0"; while :; do sleep 1; done`, ready}
		if err := e.init(cfg); err != nil {
			t.Fatal(err)
		}
		closeConn, done := e.openSession(initLine)
		defer closeConn()
		waitReady(t, ready, done)
		if err := HostStop(e.ctl); err != nil {
			t.Fatal(err)
		}
		ss := e.sessions()
		if len(ss) != 1 || ss[0].End.How != EndStopped || ss[0].End.Code != nil || ss[0].End.Canceled.IsZero() {
			t.Errorf("sessions: %+v", ss)
		}
	})
}

// running is the sessions still running.
func (h *Host) running() []*session {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []*session
	for _, s := range h.sessions {
		out = append(out, s)
	}
	return out
}

func onlyRecord(t *testing.T, dir string) string {
	t.Helper()
	fis, err := os.ReadDir(dir)
	if err != nil || len(fis) != 1 {
		t.Fatalf("records: %d, %v", len(fis), err)
	}
	return filepath.Join(dir, fis[0].Name())
}

// stop fails, a host fault, when it can't end a session (here a child that left the server's
// process group still holds its stdout, and the test's servers run as its own user, with no other
// user to kill), and ends that session's record for it, saying the kill failed, rather than leave
// it without an end. The child says when it has left the group (its pid in ready), and the server
// ignores SIGTERM from before the fork, so stop never comes while either could still die of it.
func TestHostStopFailsOnASessionItCantEnd(t *testing.T) {
	if _, err := os.Stat("/usr/bin/perl"); err != nil {
		t.Skip("needs perl for setsid")
	}
	e := startHost(t)
	ready := filepath.Join(t.TempDir(), "ready")
	// Registered after startHost's, so it runs first: the orphan holding the pipe goes before the
	// host's cleanup waits on the session.
	t.Cleanup(func() {
		if b, err := os.ReadFile(ready); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	cfg := e.config()
	cfg.Cmd = []string{"perl", "-e", `use POSIX;
$SIG{TERM} = "IGNORE";
my $p = fork(); die "fork: $!" unless defined $p;
if ($p == 0) {
  POSIX::setsid() >= 0 or die "setsid: $!";
  open(my $f, ">", "$ARGV[0].tmp") or die $!; print $f $$; close($f);
  rename("$ARGV[0].tmp", $ARGV[0]) or die $!;
  sleep 60; exit 0;
}
sleep 60;`, ready}
	if err := e.init(cfg); err != nil {
		t.Fatal(err)
	}
	closeConn, done := e.openSession(initLine)
	defer closeConn()
	waitReady(t, ready, done)
	err := HostStop(e.ctl)
	if err == nil || !strings.Contains(err.Error(), "didn't end") {
		t.Errorf("stop: %v", err)
	}
	ss := e.sessions()
	if len(ss) != 1 || ss[0].End == nil {
		t.Fatalf("sessions: %+v", ss)
	}
	if end := ss[0].End; end.How != EndKillFailed || !end.HostFault() || end.Error == "" {
		t.Errorf("end: %+v", *end)
	}
}

// waitReady waits for a server to write the file ready, failing if its session ends first or it
// takes 15 seconds.
func waitReady(t *testing.T, ready string, done <-chan error) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("the session ended before its server was ready: %v", err)
		case <-deadline:
			t.Fatal("the server wasn't ready within 15s")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// A session canceled before its server ran ended by its cause, never as a start failure (which
// would make the run incomplete: a client could force that by closing at once); a server that
// can't be run, or a guard that doesn't validate, is one.
func TestTapStartFailedOnlyWhenItCouldntStart(t *testing.T) {
	run := func(ctx context.Context, tap *Tap, argv []string) SessionEnd {
		t.Helper()
		var b bytes.Buffer
		tap.Server, tap.Record, tap.Stdin, tap.Stdout, tap.Stderr = "notes", &b, strings.NewReader(""), io.Discard, io.Discard
		tap.Run(ctx, argv)
		s, err := ParseSession(b.Bytes(), true, true)
		if err != nil || s.End == nil {
			t.Fatalf("%v\n%s", err, b.String())
		}
		return *s.End
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errClientClosed)
	if e := run(ctx, &Tap{}, []string{"/no/such/server"}); e.How != EndClientClosed {
		t.Errorf("closed before it ran: %+v", e)
	}
	ctx, cancel = context.WithCancelCause(context.Background())
	cancel(errStopped)
	if e := run(ctx, &Tap{}, []string{"true"}); e.How != EndStopped {
		t.Errorf("stopped before it ran: %+v", e)
	}
	if e := run(context.Background(), &Tap{}, []string{"/no/such/server"}); e.How != EndStartFailed || !e.HostFault() || e.Error == "" {
		t.Errorf("a command that can't run: %+v", e)
	}
	if e := run(context.Background(), &Tap{}, nil); e.How != EndStartFailed {
		t.Errorf("no command: %+v", e)
	}
	bad := Guard{Name: "g", Server: "x", Tools: []string{"t"}, Args: []Cond{{Path: "a"}}}
	bad.Args[0].Match.Op = "no-such-op"
	if e := run(context.Background(), &Tap{Guards: []Guard{bad}}, []string{"true"}); e.How != EndStartFailed {
		t.Errorf("a bad guard: %+v", e)
	}
}

// A session record's started line: one, of a known kind, before the end; never in the proxy's
// record (ParseLines), nor a line that is two kinds at once.
func TestParseSessionStarted(t *testing.T) {
	line := func(l Line) string {
		b, _ := json.Marshal(l)
		return string(b) + "\n"
	}
	call := line(Line{T: time.Now(), Call: rec.ToolCall{Server: "s", Tool: "a"}})
	end := line(Line{T: time.Now(), End: &SessionEnd{How: EndExited}})
	started := line(Line{T: time.Now(), Started: StartedByInitialize})
	for _, c := range []struct {
		name, b string
		want    string // the started line read
		err     string
	}{
		{"started", started + call + end, StartedByInitialize, ""},
		{"none", call + end, "", ""},
		{"twice", started + line(Line{Started: StartedByCall}) + end, StartedByInitialize, "started again"},
		{"unknown", line(Line{Started: "ping"}) + end, "", "something unknown"},
		{"after the end", end + started, "", "after the session's end"},
		{"two kinds", line(Line{Started: StartedByCall, Call: rec.ToolCall{Server: "s", Tool: "a"}}) + end, "", "isn't a call or an end"},
	} {
		s, err := ParseSession([]byte(c.b), true, true)
		if s.Started != c.want || (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: started %q, %v", c.name, s.Started, err)
		}
	}
	if _, err := ParseLines([]byte(started+end), true, true); err == nil {
		t.Error("the proxy's record read a started line")
	}
	if s, err := ParseSession([]byte(end), true, true); err != nil || s.End == nil || s.End.How != EndExited || s.EndAt.IsZero() {
		t.Errorf("the end: %+v %v", s, err)
	}
}
