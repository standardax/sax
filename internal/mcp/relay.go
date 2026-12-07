package mcp

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// The relay protocol between sax-mcp-tap in the agent's container (mcp-relay) and mcp-host in a local
// server's sidecar: one TCP connection per stdio session, framed both ways as
// [type:1][length:4, big-endian][payload], so the server's output can never pass for the
// protocol's own messages and the harness still sees the server's raw stdio. The relay opens with
// a hello; mcp-host answers ready (or an error, and closes); then stdin frames go one way, ending
// with stdin-EOF, and stdout frames the other, ending with the server's exit code.
const (
	frameHello    byte = 1 // relay → host, first: a JSON hello
	frameReady    byte = 2 // host → relay: a JSON ready, or its error
	frameStdin    byte = 3 // relay → host: the client's bytes for the server's stdin
	frameStdinEOF byte = 4 // relay → host: the client closed stdin
	frameStdout   byte = 5 // host → relay: the server's stdout
	frameExit     byte = 6 // host → relay, last: the server's exit code, 4 bytes, big-endian
)

// maxFrame is the largest payload either end reads; a longer one ends the connection.
const maxFrame = 1 << 20

// frameChunk is the most of a stream one frame carries.
const frameChunk = 64 << 10

// relayVersion is the hello's protocol version.
const relayVersion = 1

// hello is the relay's first frame: the protocol version, the server it wants and the command its
// client gave (shown to the harness; mcp-host runs its own configured command).
type hello struct {
	Relay  int      `json:"relay"`
	Server string   `json:"server"`
	Argv   []string `json:"argv,omitempty"`
}

// ready is mcp-host's answer to a hello.
type ready struct {
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
}

// errFrame is a frame that breaks the protocol: a payload over the limit, or a type out of place.
var errFrame = errors.New("relay protocol error")

func writeFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > maxFrame {
		return errFrame
	}
	b := make([]byte, 5+len(payload))
	b[0] = typ
	binary.BigEndian.PutUint32(b[1:5], uint32(len(payload)))
	copy(b[5:], payload)
	_, err := w.Write(b)
	return err
}

func readFrame(r io.Reader, max int) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:5])
	if int64(n) > int64(max) {
		return 0, nil, errFrame
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return 0, nil, err
	}
	return h[0], b, nil
}

// frameWriter writes a stream as frames of one type, at most frameChunk each, one writer at a
// time; once closed it writes nothing more.
type frameWriter struct {
	mu     sync.Mutex
	w      io.Writer
	typ    byte
	closed bool
}

func (f *frameWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, io.ErrClosedPipe
	}
	for n := 0; n < len(p); n += frameChunk {
		if err := writeFrame(f.w, f.typ, p[n:min(n+frameChunk, len(p))]); err != nil {
			return n, err
		}
	}
	return len(p), nil
}

// last writes one final frame of typ and closes f.
func (f *frameWriter) last(typ byte, payload []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return io.ErrClosedPipe
	}
	f.closed = true
	return writeFrame(f.w, typ, payload)
}

// relayTimeout bounds the hello and its answer.
const relayTimeout = 30 * time.Second

// Relay runs one stdio session with a local server in its sidecar over conn (to mcp-host): the
// client's stdin goes to the server, the server's stdout comes back, and the server's exit code is
// returned. It closes conn. A refusal, or a connection that ends before the server's exit code, is
// an error.
func Relay(ctx context.Context, conn net.Conn, server string, argv []string, stdin io.Reader, stdout io.Writer) (int, error) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	b, err := json.Marshal(hello{Relay: relayVersion, Server: server, Argv: argv})
	if err != nil {
		return 1, err
	}
	conn.SetDeadline(time.Now().Add(relayTimeout))
	if err := writeFrame(conn, frameHello, b); err != nil {
		return 1, fmt.Errorf("the server's host: %w", err)
	}
	typ, p, err := readFrame(conn, maxFrame)
	if err != nil {
		return 1, fmt.Errorf("the server's host didn't answer: %w", err)
	}
	var rd ready
	if typ != frameReady || json.Unmarshal(p, &rd) != nil {
		return 1, fmt.Errorf("the server's host: %w", errFrame)
	}
	if !rd.OK {
		return 1, fmt.Errorf("the server's host refused the session: %s", rd.Error)
	}
	conn.SetDeadline(time.Time{})

	// The client's stdin, as it comes; its end is stdin-EOF.
	go func() {
		w := &frameWriter{w: conn, typ: frameStdin}
		buf := make([]byte, frameChunk)
		for {
			n, err := stdin.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				_ = w.last(frameStdinEOF, nil)
				return
			}
		}
	}()
	for {
		typ, p, err := readFrame(conn, maxFrame)
		if err != nil {
			if ctx.Err() != nil {
				return 1, ctx.Err()
			}
			return 1, fmt.Errorf("the server's session ended without its exit code: %w", err)
		}
		switch typ {
		case frameStdout:
			if _, err := stdout.Write(p); err != nil {
				return 1, err
			}
		case frameExit:
			if len(p) != 4 {
				return 1, errFrame
			}
			return int(int32(binary.BigEndian.Uint32(p))), nil
		default:
			return 1, errFrame
		}
	}
}
