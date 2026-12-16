package sandbox

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

// gvMaxPending bounds the connections waiting for their first message.
const gvMaxPending = 256

// gvFirstWait bounds a connection's handshake and first message.
const gvFirstWait = 10 * time.Second

// gvReadBuf is the trace's read buffer: a message past it is cut (MSG_TRUNC) and counted lost (a
// variable for tests).
var gvReadBuf = 1 << 20

// gvContainerIDRE is a full Docker container ID.
var gvContainerIDRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// gvListener is the trace's socket: one per sax process, at the pod-init config's endpoint. It
// holds the endpoint's lock file for the process's life, so one sax process on a host traces.
type gvListener struct {
	endpoint string
	peerUID  int // the uid a connection must come from: root (runsc), or a test's own
	ln       *net.UnixListener
	lock     *os.File

	mu      sync.Mutex
	reg     map[string]*gvSession // by the agent's container's full ID
	pending int
	closed  bool
}

// listenGV binds the trace's socket at endpoint, taking peerUID's connections. It takes
// endpoint.lock's flock first (another live sax process holding it is an error) and only then
// removes a socket a dead one left.
func listenGV(endpoint string, peerUID int) (*gvListener, error) {
	if err := gvCheckDir(filepath.Dir(endpoint)); err != nil {
		return nil, fmt.Errorf("sandbox: the process trace's socket directory: %w", err)
	}
	lock, err := os.OpenFile(endpoint+".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sandbox: the process trace's lock: %w", err)
	}
	if err := lockFile(lock); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("sandbox: another sax process on this host holds the process trace's socket at %s: run one sax at a time on a host whose gVisor traces processes", endpoint)
		}
		return nil, fmt.Errorf("sandbox: the process trace's lock: %w", err)
	}
	if fi, err := os.Lstat(endpoint); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			lock.Close()
			return nil, fmt.Errorf("sandbox: %s exists and isn't a socket", endpoint)
		}
		if err := os.Remove(endpoint); err != nil {
			lock.Close()
			return nil, fmt.Errorf("sandbox: removing the process trace's old socket: %w", err)
		}
	}
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: endpoint, Net: "unixpacket"})
	if err != nil {
		lock.Close()
		return nil, fmt.Errorf("sandbox: the process trace's socket: %w", err)
	}
	if err := os.Chmod(endpoint, 0o600); err != nil {
		ln.Close()
		lock.Close()
		return nil, fmt.Errorf("sandbox: the process trace's socket: %w", err)
	}
	l := &gvListener{endpoint: endpoint, peerUID: peerUID, ln: ln, lock: lock, reg: map[string]*gvSession{}}
	go l.accept()
	return l, nil
}

var (
	gvMu  sync.Mutex
	gvOne *gvListener // the process's listener, once bound
)

// gvListen is the process's trace listener at endpoint, bound at the first traced Start (runsc
// connects as root).
func gvListen(endpoint string) (*gvListener, error) {
	gvMu.Lock()
	defer gvMu.Unlock()
	if gvOne != nil {
		if gvOne.endpoint != endpoint {
			return nil, fmt.Errorf("sandbox: this sax process listens for the process trace at %s, not %s", gvOne.endpoint, endpoint)
		}
		return gvOne, nil
	}
	l, err := listenGV(endpoint, 0)
	if err != nil {
		return nil, err
	}
	gvOne = l
	return l, nil
}

// register expects the container id's trace.
func (l *gvListener) register(id string, s *gvSession) error {
	if !gvContainerIDRE.MatchString(id) {
		return fmt.Errorf("sandbox: %q isn't a full container ID", id)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reg[id] != nil {
		return fmt.Errorf("sandbox: container %s's process trace is registered already", id)
	}
	l.reg[id] = s
	return nil
}

// unregister forgets id's trace (a connection already bound keeps feeding its session).
func (l *gvListener) unregister(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.reg, id)
}

// close stops listening (for tests; the process's listener lives as long as it does).
func (l *gvListener) close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.ln.Close()
	l.lock.Close()
}

func (l *gvListener) accept() {
	for {
		c, err := l.ln.AcceptUnix()
		if err != nil {
			l.mu.Lock()
			closed := l.closed
			l.mu.Unlock()
			if closed || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if !l.fromPeer(c) {
			c.Close()
			continue
		}
		l.mu.Lock()
		full := l.pending >= gvMaxPending
		if !full {
			l.pending++
		}
		l.mu.Unlock()
		if full {
			c.Close()
			continue
		}
		go l.serve(c)
	}
}

// fromPeer reports whether c's peer is the uid runsc runs as (SO_PEERCRED).
func (l *gvListener) fromPeer(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || cerr != nil || cred == nil {
		return false
	}
	return int(cred.Uid) == l.peerUID
}

// readPacket reads one message into buf: its length, and whether it passed buf (MSG_TRUNC).
// A zero-length read is the connection's end (the sentry never sends an empty message).
func readPacket(c *net.UnixConn, buf []byte) (int, bool, error) {
	n, _, flags, _, err := c.ReadMsgUnix(buf, nil)
	if err != nil {
		return 0, false, err
	}
	if n == 0 && flags&syscall.MSG_TRUNC == 0 {
		return 0, false, errGVEOF
	}
	return n, flags&syscall.MSG_TRUNC != 0, nil
}

var errGVEOF = errors.New("the connection ended")

// serve answers c's handshake, reads its first message, and keeps it only when that's the start
// of a container a live Start registered; then it reads the rest into that sandbox's trace.
func (l *gvListener) serve(c *net.UnixConn) {
	kept := false
	defer func() {
		if !kept {
			l.mu.Lock()
			l.pending--
			l.mu.Unlock()
			c.Close()
		}
	}()
	if c.SetDeadline(time.Now().Add(gvFirstWait)) != nil {
		return
	}
	hs := make([]byte, 1024)
	n, trunc, err := readPacket(c, hs)
	if err != nil || trunc {
		return
	}
	if v, err := gvDecodeHandshake(hs[:n]); err != nil || v != gvWireVersion {
		return
	}
	if _, err := c.Write(gvHandshake); err != nil {
		return
	}
	buf := make([]byte, gvReadBuf)
	n, trunc, err = readPacket(c, buf)
	if err != nil || trunc {
		return
	}
	h, payload, err := gvParseHeader(buf[:n])
	if err != nil || h.typ != gvMsgContainerStart {
		return
	}
	m, err := gvDecode(h.typ, payload, gvTraceLimits)
	if err != nil {
		return
	}
	l.mu.Lock()
	s := l.reg[m.id]
	l.mu.Unlock()
	if s == nil || m.ctx.containerID != m.id || !s.bind(func() { c.Close() }) {
		return
	}
	kept = true
	l.mu.Lock()
	l.pending--
	l.mu.Unlock()
	_ = c.SetDeadline(time.Time{})
	st := &gvStream{s: s}
	st.packet(buf[:n], false)
	for {
		n, trunc, err := readPacket(c, buf)
		if err != nil {
			c.Close()
			if errors.Is(err, errGVEOF) || errors.Is(err, io.EOF) {
				s.readerEnded(true, "")
			} else {
				s.readerEnded(false, "the trace's connection failed")
			}
			return
		}
		if !st.packet(buf[:n], trunc) {
			c.Close()
			s.readerEnded(false, "")
			return
		}
	}
}
