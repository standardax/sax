// Package sse reads a text/event-stream as the HTML standard's event stream interpretation does
// (https://html.spec.whatwg.org/multipage/server-sent-events.html#event-stream-interpretation),
// with optional size caps. Bytes aren't decoded as UTF-8: callers parse the data as JSON.
package sse

import (
	"bytes"
	"cmp"
	"io"
	"strconv"
)

// Event is one dispatched event.
type Event struct {
	Type        string // the event field's value; "message" when it was absent or empty
	Data        string
	LastEventID string
}

// Parser reads the stream written to it, calling On with each event a blank line dispatches. An
// event the stream ends inside is never dispatched; Pending shows it to a caller that keeps it.
type Parser struct {
	On func(Event)
	// MaxLine and MaxEvent, when set, cap a line (its end not counted) and an event's data: an
	// event that passes either is dropped at once, its fields ignored up to its blank line.
	MaxLine, MaxEvent int
	Dropped           int   // the events the caps dropped
	Retry             int64 // the reconnection time (ms) the last valid retry field set
	Stop              bool  // set (by On) to end Consume

	line, data         []byte
	typ, id            string
	cr, cut, over, mid bool // a CR ended the last line; the line passed MaxLine; the event was dropped; a line ended
}

// Write reads b; it never fails, so it can be io.TeeReader's writer.
func (p *Parser) Write(b []byte) (int, error) {
	for _, c := range b {
		if p.cr && c == '\n' {
			p.cr = false
			continue
		}
		p.cr = c == '\r'
		switch {
		case c == '\n' || c == '\r':
			if !p.mid {
				p.mid, p.line = true, bytes.TrimPrefix(p.line, []byte("\xEF\xBB\xBF")) // a BOM
			}
			if !p.cut {
				p.field(p.line)
			}
			p.line, p.cut = p.line[:0], false
		case p.MaxLine > 0 && len(p.line) >= p.MaxLine:
			p.cut = true
			p.drop()
		default:
			p.line = append(p.line, c)
		}
	}
	return len(b), nil
}

// Consume writes what r reads to p until r ends (a nil error), Stop is set or a cap drops an event.
func (p *Parser) Consume(r io.Reader) (err error) {
	for buf, k := make([]byte, 32<<10), 0; !p.Stop && p.Dropped == 0 && err == nil; {
		k, err = r.Read(buf)
		p.Write(buf[:k])
	}
	if err == io.EOF {
		return nil
	}
	return err
}

// Pending is the event a blank line would dispatch now, an unfinished last line counted as ended.
func (p *Parser) Pending() (e Event, ok bool) {
	q := *p
	q.line, q.data = p.line[:len(p.line):len(p.line)], p.data[:len(p.data):len(p.data)]
	q.On = func(ev Event) { e, ok = ev, true }
	q.Write([]byte("\n\n"))
	return e, ok
}

func (p *Parser) drop() {
	if !p.over {
		p.over, p.data = true, nil
		p.Dropped++
	}
}

func (p *Parser) field(l []byte) {
	if len(l) == 0 {
		data, typ, over := p.data, p.typ, p.over
		p.data, p.typ, p.over = p.data[:0], "", false
		if !over && len(data) > 0 && p.On != nil {
			p.On(Event{Type: cmp.Or(typ, "message"), Data: string(data[:len(data)-1]), LastEventID: p.id})
		}
		return
	}
	if p.over || l[0] == ':' {
		return
	}
	name, v, _ := bytes.Cut(l, []byte(":"))
	v = bytes.TrimPrefix(v, []byte(" "))
	switch string(name) {
	case "event":
		p.typ = string(v)
	case "data":
		if p.MaxEvent > 0 && len(p.data)+len(v) > p.MaxEvent {
			p.drop()
			return
		}
		p.data = append(append(p.data, v...), '\n')
	case "id":
		if bytes.IndexByte(v, 0) < 0 {
			p.id = string(v)
		}
	case "retry":
		if n, err := strconv.ParseUint(string(v), 10, 63); err == nil { // ASCII digits only
			p.Retry = int64(n)
		}
	}
}
