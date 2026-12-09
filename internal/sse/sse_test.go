package sse

import (
	"reflect"
	"strings"
	"testing"
)

// read writes s to a parser n bytes at a time (all at once for 0) and returns what it dispatched.
func read(p *Parser, s string, n int) []Event {
	var got []Event
	p.On = func(e Event) { got = append(got, e) }
	if n == 0 {
		n = len(s) + 1
	}
	for len(s) > 0 {
		k := min(n, len(s))
		p.Write([]byte(s[:k]))
		s = s[k:]
	}
	return got
}

func ev(typ, data, id string) Event { return Event{Type: typ, Data: data, LastEventID: id} }

// The standard's own examples, and its rules case by case, read whole, three bytes and one byte at
// a time.
func TestSpec(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want []Event
	}{
		"stock ticker": {"data: YHOO\ndata: +2\ndata: 10\n\n", []Event{ev("message", "YHOO\n+2\n10", "")}},
		"comments, ids, one space dropped": {": test stream\n\ndata: first event\nid: 1\n\ndata:second event\nid\n\ndata:  third event\n\n",
			[]Event{ev("message", "first event", "1"), ev("message", "second event", ""), ev("message", " third event", "")}},
		"the end of the stream dispatches nothing": {"data: first\n\ndata: second\n", []Event{ev("message", "first", "")}},
		"data with no colon":                       {"data\n\ndata\ndata\n\ndata:", []Event{ev("message", "", ""), ev("message", "\n", "")}},
		"data:test is data: test":                  {"data:test\n\ndata: test\n\n", []Event{ev("message", "test", ""), ev("message", "test", "")}},
		"CR, LF and CRLF":                          {"data: a\rdata: b\r\ndata: c\n\r\ndata: d\r\r", []Event{ev("message", "a\nb\nc", ""), ev("message", "d", "")}},
		"a named event, its name whole, then reset": {"event: endpoint \ndata: /m\n\nevent:\ndata: x\n\nevent: x\n\ndata: y\n\n",
			[]Event{ev("endpoint ", "/m", ""), ev("message", "x", ""), ev("message", "y", "")}},
		"no data dispatches nothing": {"event: x\nid: 7\n\n: c\n\n", nil},
		"the id persists; a NUL id is ignored": {"id: 7\n\ndata: a\n\nid: 8\x00\ndata: b\n\n",
			[]Event{ev("message", "a", "7"), ev("message", "b", "7")}},
		"a blank line is empty: spaces are a field": {"data: a\n \ndata: b\n\n", []Event{ev("message", "a\nb", "")}},
		"unknown fields are ignored":                {"foo: bar\ndata: a\nData: b\n\n", []Event{ev("message", "a", "")}},
		"one leading BOM is dropped":                {"\xEF\xBB\xBFdata: a\n\n\xEF\xBB\xBFdata: b\n\n", []Event{ev("message", "a", "")}},
	} {
		for _, n := range []int{0, 3, 1} {
			if got := read(&Parser{}, tc.in, n); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s (by %d): got %q, want %q", name, n, got, tc.want)
			}
		}
	}
}

// retry takes ASCII digits only.
func TestRetry(t *testing.T) {
	p := &Parser{}
	for _, l := range []string{"retry: 1500", "retry: +10", "retry: -1", "retry: 10ms", "retry:", "retry: 99999999999999999999"} {
		read(p, l+"\n", 0)
	}
	if p.Retry != 1500 {
		t.Errorf("retry %d, want 1500", p.Retry)
	}
	read(p, "retry: 0\n", 0)
	if p.Retry != 0 {
		t.Errorf("retry %d, want 0", p.Retry)
	}
}

// A line or event past its cap drops its event at once, counted once; the next event reads.
func TestCaps(t *testing.T) {
	p := &Parser{MaxLine: 12, MaxEvent: 5}
	in := "data: 12345\n\ndata: 123456\n\ndata: 12\ndata: 34\n\ndata: 12\ndata: 345\n\ndata: 1234567\n\ndata: ok\n\n"
	for _, n := range []int{0, 1} {
		p := *p
		got := read(&p, in, n)
		if want := []Event{ev("message", "12345", ""), ev("message", "12\n34", ""), ev("message", "ok", "")}; !reflect.DeepEqual(got, want) || p.Dropped != 3 {
			t.Errorf("by %d: got %q, dropped %d", n, got, p.Dropped)
		}
	}
	// The data buffer counts its line feeds: empty data lines alone pass the cap.
	p = &Parser{MaxEvent: 5}
	if got := read(p, strings.Repeat("data\n", 7)+"\n", 0); len(got) != 0 || p.Dropped != 1 || len(p.data) > 6 {
		t.Errorf("empty data lines: got %q, dropped %d", got, p.Dropped)
	}
	p = &Parser{MaxLine: 8}
	got := read(p, "data: 0123456789\ndata: also long, same event", 1)
	if p.Dropped != 1 {
		t.Errorf("dropped %d before the blank line, want 1", p.Dropped)
	}
	got = append(got, read(p, "\n\ndata: ok\n\n", 1)...)
	if len(got) != 1 || got[0].Data != "ok" || p.Dropped != 1 {
		t.Errorf("got %q, dropped %d", got, p.Dropped)
	}
}

// Pending is what a blank line would dispatch now; it leaves the parser as it was.
func TestPending(t *testing.T) {
	p := &Parser{}
	read(p, "data: a\ndata: b", 0)
	if e, ok := p.Pending(); !ok || e.Data != "a\nb" {
		t.Errorf("pending %q %v", e, ok)
	}
	read(p, "\r", 0)
	if e, ok := p.Pending(); !ok || e.Data != "a\nb" {
		t.Errorf("pending after CR %q %v", e, ok)
	}
	if got := read(p, "\nc\n\n", 0); len(got) != 1 || got[0].Data != "a\nb" {
		t.Errorf("after Pending: %q", got)
	}
	if _, ok := p.Pending(); ok {
		t.Error("pending after a dispatch")
	}
}
