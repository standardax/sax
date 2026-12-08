package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

// unanswered reports whether a recorded call is the one sax writes for a request no JSON-RPC
// answer ended: an error, marked unanswered, with the no-response result.
func unanswered(l Line) bool {
	var res struct{ Text string }
	return l.Call.IsError && l.Call.Unanswered && json.Unmarshal(l.Call.Result, &res) == nil && res.Text == NoResponseResult
}

// A stdio server that reads a tools/call and exits without answering it: the call is recorded as
// an error, unanswered, never as a success with no result.
func TestTapUnansweredCallIsError(t *testing.T) {
	client := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_map","arguments":{"top_n":5}}}` + "\n"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var record bytes.Buffer
	if _, err := (&Tap{Server: "notes", Record: &record, Stdin: strings.NewReader(client), Stdout: io.Discard, Stderr: io.Discard}).Run(ctx, []string{"/bin/sh", "-c", "read line; exit 0"}); err != nil {
		t.Fatal(err)
	}
	ls, err := ParseLines(record.Bytes(), true, true)
	if err != nil || len(ls) != 1 {
		t.Fatalf("%d calls, %v\n%s", len(ls), err, record.String())
	}
	if !unanswered(ls[0]) {
		t.Errorf("recorded %+v, want an unanswered error", ls[0].Call)
	}
}

// Close records every call still waiting as unanswered, and so is a call sent after Close: no
// answer can complete it in the record. An answered call isn't.
func TestTrackerCloseMarksUnanswered(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	tr.SentIn(Scope{Exchange: 1, Asked: true}, parsed(t, call(1, "answered")))
	tr.ReceivedIn(Scope{Exchange: 1, Asked: true}, parsed(t, answer(1, "ok")))
	tr.SentIn(Scope{Exchange: 2, Asked: true}, parsed(t, call(2, "dropped")))
	tr.Close()
	tr.SentIn(Scope{Exchange: 3, Asked: true}, parsed(t, call(3, "after")))
	if len(lines) != 3 {
		t.Fatalf("lines %d: %s", len(lines), recorded(lines))
	}
	for _, l := range lines {
		want := l.Call.Tool != "answered"
		if unanswered(l) != want || (!want && (l.Call.IsError || l.Call.Unanswered)) {
			t.Errorf("%s: is_error %v, unanswered %v, result %s", l.Call.Tool, l.Call.IsError, l.Call.Unanswered, l.Call.Result)
		}
	}
}

// Not covered, pinned: a call whose answer can't be paired (sent as a notification, in a payload
// using its id twice, or past MaxHeld) is recorded at once with no result, neither an error nor
// unanswered: its outcome is unknown, and ToolCalls().OK() counts it.
func TestTrackerUnpairableCallsAreNotErrors(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	tr.SentIn(Scope{Exchange: 1, Asked: true}, parsed(t, `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"notified"}}`))
	tr.SentIn(Scope{Exchange: 2, Asked: true}, parsed(t, `[`+call(1, "dup")+`,{"jsonrpc":"2.0","id":1,"method":"ping"}]`))
	tr.Close()
	if got, want := recorded(lines), `notified= dup=`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	for _, l := range lines {
		if l.Call.IsError || l.Call.Unanswered {
			t.Errorf("%s: is_error %v, unanswered %v", l.Call.Tool, l.Call.IsError, l.Call.Unanswered)
		}
	}
}
