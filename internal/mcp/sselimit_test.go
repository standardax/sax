package mcp

import (
	"io"
	"strings"
	"testing"
)

// A line cut at sseLimit makes its event oversized, never read from the part that was kept.
func TestSSECutLineIsOversized(t *testing.T) {
	msg := `{"jsonrpc":"2.0","id":1,"result":{}}`
	var got int
	body := "data: " + msg + strings.Repeat("x", 100) + "\n\n" + "data: " + msg + "\n\n"
	rc := &sseReader{rc: io.NopCloser(strings.NewReader(body)), on: func(m []Message) { got += len(m) }, limit: len("data: " + msg)}
	if _, err := io.ReadAll(rc); err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Errorf("read %d messages, want 1 (the whole event only)", got)
	}
}

// An event whose data lines, each under the cap, together pass it is too large: the bridge stops
// with an error and relays none of it.
func TestBridgeEventCap(t *testing.T) {
	var got int
	err := readEvents(strings.NewReader(strings.Repeat("data: 123456\n", 4)+"\n"), 20, func(event, data string) bool { got++; return false })
	if err == nil || got != 0 {
		t.Errorf("err %v, relayed %d", err, got)
	}
}

// A stream whose lines end in CR alone is read: its answer completes the call.
func TestSSECROnlyLineEnds(t *testing.T) {
	var got int
	rc := ResponseReader(io.NopCloser(strings.NewReader("event: message\rdata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\r\r")), "text/event-stream", 1<<20,
		func(m []Message) { got += len(m) })
	io.ReadAll(rc)
	if got != 1 {
		t.Errorf("read %d messages from a CR-only stream, want 1", got)
	}
}

// The bridge relays no event the stream ends inside, as the event-stream standard says.
func TestBridgeDropsUnterminatedEvent(t *testing.T) {
	var got []string
	if err := readEvents(strings.NewReader("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n"), 1<<20, func(event, data string) bool {
		got = append(got, data)
		return false
	}); err != nil || len(got) != 0 {
		t.Errorf("err %v, relayed %q", err, got)
	}
}
