package sandbox

import (
	"encoding/binary"
	"errors"

	"github.com/standardax/sax/internal/proctrace"
)

// gVisor's remote trace sink (gVisor's pkg/sentry/seccheck/sinks/remote): after a handshake,
// each SOCK_SEQPACKET message is an 8-byte little-endian header (header size u16, message type
// u16, dropped count u32) and a protobuf payload. The sentry that writes them is the agent's
// kernel, which gVisor's threat model doesn't trust: everything here is bounded, decoded by hand
// with no recursion past one ContextData, and an error never carries a byte of the message (an
// execve's payload holds the process's environment).

// The message types sax reads (gVisor's common.proto MessageType); the rest are ignored.
const (
	gvMsgContainerStart = 1
	gvMsgClone          = 2
	gvMsgExec           = 3
	gvMsgExitNotify     = 4
)

// gvHeaderSize is the header's size in the wire version sax speaks (1).
const gvHeaderSize = 8

// gvWireVersion is the wire version sax answers the handshake with and accepts.
const gvWireVersion = 1

// gvCloneThread is clone(2)'s CLONE_THREAD: a new thread, not a new process.
const gvCloneThread = 0x10000

// gvMaxID bounds a container ID (Docker's are 64 hex digits).
const gvMaxID = 128

var (
	errGVShort     = errors.New("the message is shorter than its header")
	errGVHeader    = errors.New("the message's header size is out of bounds")
	errGVVarint    = errors.New("a varint is malformed")
	errGVLength    = errors.New("a field's length is out of bounds")
	errGVWireType  = errors.New("a field has an unknown or unexpected wire type")
	errGVFieldZero = errors.New("a field number is zero")
)

// gvHeader is one message's header.
type gvHeader struct {
	size    int // the header's own size: the payload starts there
	typ     int
	dropped uint32
}

// gvParseHeader reads a message's header and returns its payload, checking the header's size
// against the message's.
func gvParseHeader(msg []byte) (gvHeader, []byte, error) {
	if len(msg) < gvHeaderSize {
		return gvHeader{}, nil, errGVShort
	}
	h := gvHeader{
		size:    int(binary.LittleEndian.Uint16(msg[0:2])),
		typ:     int(binary.LittleEndian.Uint16(msg[2:4])),
		dropped: binary.LittleEndian.Uint32(msg[4:8]),
	}
	if h.size < gvHeaderSize || h.size > len(msg) {
		return gvHeader{}, nil, errGVHeader
	}
	return h, msg[h.size:], nil
}

// pbReader walks one protobuf message's fields.
type pbReader struct {
	b []byte
	i int
}

func (r *pbReader) done() bool { return r.i >= len(r.b) }

func (r *pbReader) varint() (uint64, error) {
	var v uint64
	for s := 0; s < 64; s += 7 {
		if r.i >= len(r.b) {
			return 0, errGVVarint
		}
		c := r.b[r.i]
		r.i++
		if s == 63 && c > 1 {
			return 0, errGVVarint
		}
		v |= uint64(c&0x7f) << s
		if c < 0x80 {
			return v, nil
		}
	}
	return 0, errGVVarint
}

// field reads the next field's number and wire type.
func (r *pbReader) field() (int, int, error) {
	k, err := r.varint()
	if err != nil {
		return 0, 0, err
	}
	if k>>3 == 0 {
		return 0, 0, errGVFieldZero
	}
	if k>>3 >= 1<<29 {
		return 0, 0, errGVLength
	}
	return int(k >> 3), int(k & 7), nil
}

// bytes is a length-delimited field's content, a slice of the message (nothing copied).
func (r *pbReader) bytes() ([]byte, error) {
	n, err := r.varint()
	if err != nil {
		return nil, err
	}
	if n > uint64(len(r.b)-r.i) {
		return nil, errGVLength
	}
	b := r.b[r.i : r.i+int(n)]
	r.i += int(n)
	return b, nil
}

// skip passes over a field of wire type wt without reading its content: how an execve's
// environment (and every field sax doesn't read) is passed, never copied.
func (r *pbReader) skip(wt int) error {
	switch wt {
	case 0:
		_, err := r.varint()
		return err
	case 1:
		if len(r.b)-r.i < 8 {
			return errGVLength
		}
		r.i += 8
	case 2:
		_, err := r.bytes()
		return err
	case 5:
		if len(r.b)-r.i < 4 {
			return errGVLength
		}
		r.i += 4
	default:
		return errGVWireType
	}
	return nil
}

// want checks a known field's wire type.
func want(wt, w int) error {
	if wt != w {
		return errGVWireType
	}
	return nil
}

// cutString is b as a string, at most n bytes of it, plus a byte past n when b is longer, so a
// proctrace.Builder sees it passed its bound and cuts it (marking the trace incomplete).
func cutString(b []byte, n int) string {
	if len(b) > n {
		b = b[:n+1]
	}
	return string(b)
}

// gvContext is a message's ContextData: the fields sax reads.
type gvContext struct {
	timeNs      int64
	tgid        int
	tgStart     int64
	containerID string
	realUID     int
	hasCreds    bool
	cwd         string
	ptgid       int
	execSession bool
}

// gvDecodeContext reads a ContextData.
func gvDecodeContext(b []byte, lim proctrace.Limits) (gvContext, error) {
	var c gvContext
	r := pbReader{b: b}
	for !r.done() {
		num, wt, err := r.field()
		if err != nil {
			return c, err
		}
		switch num {
		case 1, 4, 5, 10, 11: // time_ns, thread_group_id, thread_group_start_time_ns, parent_thread_group_id, is_exec_session
			if err := want(wt, 0); err != nil {
				return c, err
			}
			v, err := r.varint()
			if err != nil {
				return c, err
			}
			switch num {
			case 1:
				c.timeNs = int64(v)
			case 4:
				c.tgid = int(int32(v))
			case 5:
				c.tgStart = int64(v)
			case 10:
				c.ptgid = int(int32(v))
			case 11:
				c.execSession = v != 0
			}
		case 6, 8: // container_id, cwd
			if err := want(wt, 2); err != nil {
				return c, err
			}
			s, err := r.bytes()
			if err != nil {
				return c, err
			}
			if num == 6 {
				c.containerID = cutString(s, gvMaxID)
			} else {
				c.cwd = cutString(s, lim.Path)
			}
		case 7: // credentials
			if err := want(wt, 2); err != nil {
				return c, err
			}
			s, err := r.bytes()
			if err != nil {
				return c, err
			}
			if c.realUID, err = gvDecodeRealUID(s); err != nil {
				return c, err
			}
			c.hasCreds = true
		default:
			if err := r.skip(wt); err != nil {
				return c, err
			}
		}
	}
	return c, nil
}

// gvDecodeRealUID reads a Credentials' real_uid.
func gvDecodeRealUID(b []byte) (int, error) {
	uid := 0
	r := pbReader{b: b}
	for !r.done() {
		num, wt, err := r.field()
		if err != nil {
			return 0, err
		}
		if num != 1 {
			if err := r.skip(wt); err != nil {
				return 0, err
			}
			continue
		}
		if err := want(wt, 0); err != nil {
			return 0, err
		}
		v, err := r.varint()
		if err != nil {
			return 0, err
		}
		uid = int(uint32(v))
	}
	return uid, nil
}

// gvMessage is one decoded message of a type sax reads.
type gvMessage struct {
	typ int
	ctx gvContext

	// container/start
	id string
	// sentry/clone
	childTGID  int
	childStart int64
	flags      uint64
	// sentry/execve
	path, execfn string
	argv         []string
	// sentry/exit_notify_parent
	status uint32
}

// gvDecode decodes a payload of message type typ (gvMsgContainerStart, gvMsgClone, gvMsgExec,
// gvMsgExitNotify). Strings are copied out of the payload, each bounded by lim (one byte past a
// bound kept, for the Builder to see and cut); an execve's environment (field 4) and a
// container/start's (field 5) are skipped by length, never copied.
func gvDecode(typ int, payload []byte, lim proctrace.Limits) (gvMessage, error) {
	m := gvMessage{typ: typ}
	r := pbReader{b: payload}
	for !r.done() {
		num, wt, err := r.field()
		if err != nil {
			return m, err
		}
		if num == 1 { // context_data, in every message sax reads
			if err := want(wt, 2); err != nil {
				return m, err
			}
			b, err := r.bytes()
			if err != nil {
				return m, err
			}
			if m.ctx, err = gvDecodeContext(b, lim); err != nil {
				return m, err
			}
			continue
		}
		if err := m.field(&r, num, wt, lim); err != nil {
			return m, err
		}
	}
	return m, nil
}

// field reads one field of m's type other than context_data, skipping what sax doesn't read.
func (m *gvMessage) field(r *pbReader, num, wt int, lim proctrace.Limits) error {
	str := func(n int) (string, error) {
		if err := want(wt, 2); err != nil {
			return "", err
		}
		b, err := r.bytes()
		if err != nil {
			return "", err
		}
		return cutString(b, n), nil
	}
	num64 := func() (uint64, error) {
		if err := want(wt, 0); err != nil {
			return 0, err
		}
		return r.varint()
	}
	var err error
	var v uint64
	switch {
	case m.typ == gvMsgContainerStart && num == 2: // id
		m.id, err = str(gvMaxID)
	case m.typ == gvMsgClone && num == 4: // created_thread_group_id
		v, err = num64()
		m.childTGID = int(int32(v))
	case m.typ == gvMsgClone && num == 5: // created_thread_start_time_ns
		v, err = num64()
		m.childStart = int64(v)
	case m.typ == gvMsgClone && num == 6: // flags
		m.flags, err = num64()
	case m.typ == gvMsgExec && num == 2: // binary_path
		m.path, err = str(lim.Path)
	case m.typ == gvMsgExec && num == 17: // execfn
		m.execfn, err = str(lim.Path)
	case m.typ == gvMsgExec && num == 3: // argv
		if err = want(wt, 2); err != nil {
			return err
		}
		var b []byte
		if b, err = r.bytes(); err != nil {
			return err
		}
		// One entry past the bound is kept, so the Builder sees the argv was longer and cuts it;
		// the rest are passed over.
		if len(m.argv) <= lim.Args {
			m.argv = append(m.argv, cutString(b, lim.Arg))
		}
	case m.typ == gvMsgExitNotify && num == 2: // exit_status
		v, err = num64()
		m.status = uint32(int32(v))
	default:
		// The environment (execve's 4, container/start's 5), the binary's details, the standard
		// descriptors, the pipe peers' contexts, and every field gVisor adds later.
		err = r.skip(wt)
	}
	return err
}

// gvDecodeHandshake reads a Handshake's version.
func gvDecodeHandshake(b []byte) (uint64, error) {
	var ver uint64
	r := pbReader{b: b}
	for !r.done() {
		num, wt, err := r.field()
		if err != nil {
			return 0, err
		}
		if num != 1 {
			if err := r.skip(wt); err != nil {
				return 0, err
			}
			continue
		}
		if err := want(wt, 0); err != nil {
			return 0, err
		}
		if ver, err = r.varint(); err != nil {
			return 0, err
		}
	}
	return ver, nil
}

// gvHandshake is sax's handshake message: Handshake{version: 1}.
var gvHandshake = []byte{0x08, gvWireVersion}
