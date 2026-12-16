package sandbox

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gvSocketDir is a directory for a test's trace socket: sax's user's, mode 0700.
func gvSocketDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "gvt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	if err := os.Chmod(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

// gvDial connects as runsc's sink does and does its handshake; ok is false when the listener
// closed the connection instead of answering.
func gvDial(t *testing.T, endpoint string) (*net.UnixConn, bool) {
	t.Helper()
	c, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: endpoint, Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if _, err := c.Write(gvHandshake); err != nil {
		return c, false
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	n, err := c.Read(buf)
	if err != nil || n == 0 {
		return c, false
	}
	if v, err := gvDecodeHandshake(buf[:n]); err != nil || v != 1 {
		t.Fatalf("handshake answer: %d %v", v, err)
	}
	return c, true
}

// closedSoon reports whether the listener closes c (a read sees its end) within a few seconds.
func closedSoon(c *net.UnixConn) bool {
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(make([]byte, 16))
	return err != nil || n == 0
}

// The listener takes a connection from the expected uid, answers its handshake, keeps it only
// when its first message starts a registered container, and feeds that container's trace;
// another container's connection, or one from another uid, is closed. One listener holds an
// endpoint (its lock), and a dead one's socket is replaced.
func TestGVisorListener(t *testing.T) {
	defer func(n int) { gvReadBuf = n }(gvReadBuf)
	gvReadBuf = 8 << 10 // a message past it fits the test's send buffer
	endpoint := filepath.Join(gvSocketDir(t), "trace.sock")
	l, err := listenGV(endpoint, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(endpoint)
	if err != nil || fi.Mode().Perm() != 0o600 || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("the socket: %v %v", fi, err)
	}
	if _, err := listenGV(endpoint, os.Getuid()); err == nil || !strings.Contains(err.Error(), "another sax process") {
		t.Errorf("a second listener: %v", err)
	}
	s := newGVSession(gvTestID, nil)
	if err := l.register(gvTestID, s); err != nil {
		t.Fatal(err)
	}
	if err := l.register("short", s); err == nil {
		t.Error("a short container ID registered")
	}

	// Another container's start: closed.
	other, ok := gvDial(t, endpoint)
	if !ok {
		t.Fatal("no handshake")
	}
	otherID := strings.Repeat("e", 64)
	other.Write(gvPacket(gvMsgContainerStart, 0, gvStartMsg(gvCtx{tgid: 1, container: otherID}, otherID)))
	if !closedSoon(other) {
		t.Error("another container's connection was kept")
	}

	c, ok := gvDial(t, endpoint)
	if !ok {
		t.Fatal("no handshake")
	}
	root := gvCtx{time: ns(1), tgStart: ns(0.5), tgid: 20, uid: 1000, container: gvTestID, session: true}
	child := gvCtx{time: ns(2), tgStart: ns(1), tgid: 21, ptgid: 20, uid: 1000, container: gvTestID, cwd: "/work", session: true}
	for _, p := range [][]byte{
		gvPacket(gvMsgContainerStart, 0, gvStartMsg(gvCtx{time: ns(0), tgid: 1, container: gvTestID}, gvTestID)),
		gvPacket(gvMsgClone, 0, gvCloneMsg(root, 21, ns(1), 0)),
		gvPacket(gvMsgExec, 0, gvExecMsg(child, "/work/pt.sh", "./pt.sh", []string{"./pt.sh"})),
		gvPacket(gvMsgExitNotify, 0, gvExitMsg(child, 3<<8)),
	} {
		if _, err := c.Write(p); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-s.boundCh:
	case <-time.After(5 * time.Second):
		t.Fatal("the registered container's connection wasn't bound")
	}
	// A message past the read buffer is cut and lost.
	if _, err := c.Write(gvPacket(gvMsgExec, 0, make([]byte, 12<<10))); err != nil {
		t.Fatal(err)
	}
	s.setStopping(true)
	c.Close()
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the reader didn't end with its connection")
	}
	tr := s.trace(1000)
	if len(tr.Processes) != 2 || tr.Processes[1].ExitCode == nil || *tr.Processes[1].ExitCode != 3 || tr.Lost != 1 ||
		!strings.Contains(tr.Why, "read buffer") {
		t.Errorf("trace: %+v lost %d %q", tr.Processes, tr.Lost, tr.Why)
	}
	// A second connection for a bound container is closed.
	again, ok := gvDial(t, endpoint)
	if ok {
		again.Write(gvPacket(gvMsgContainerStart, 0, gvStartMsg(gvCtx{tgid: 1, container: gvTestID}, gvTestID)))
		if !closedSoon(again) {
			t.Error("a second connection for a bound container was kept")
		}
	}
	l.unregister(gvTestID)
	l.ln.SetUnlinkOnClose(false) // as a process that died leaves it
	l.close()
	if _, err := os.Lstat(endpoint); err != nil {
		t.Fatal(err)
	}

	// A dead listener's socket is replaced; a listener for another uid closes every connection.
	l2, err := listenGV(endpoint, os.Getuid()+1)
	if err != nil {
		t.Fatalf("over a dead listener's socket: %v", err)
	}
	defer l2.close()
	if _, ok := gvDial(t, endpoint); ok {
		t.Error("a connection from another uid was answered")
	}

	// The directory must be sax's user's alone.
	if err := os.Chmod(filepath.Dir(endpoint), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := listenGV(filepath.Join(filepath.Dir(endpoint), "b.sock"), os.Getuid()); err == nil {
		t.Error("a listener in a directory others can read")
	}
}
