package mcp

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

func parsed(t *testing.T, s string) []Message {
	t.Helper()
	msgs, _, ok := Parse([]byte(s))
	if !ok {
		t.Fatalf("not parsed: %s", s)
	}
	return msgs
}

func call(id any, tool string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"method":"tools/call","params":{"name":%q}}`, id, tool)
}

func answer(id any, text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"content":[{"type":"text","text":%q}]}}`, id, text)
}

// recorded is each line's tool and result, in emit order: "(unanswered)" for a call recorded as
// no JSON-RPC answer ended (an error, Unanswered, with NoResponseResult), and its flags after a
// result otherwise when it's an error or unanswered.
func recorded(lines []Line) string {
	var out []string
	for _, l := range lines {
		switch {
		case unanswered(l):
			out = append(out, l.Call.Tool+"=(unanswered)")
		case l.Call.IsError || l.Call.Unanswered:
			out = append(out, fmt.Sprintf("%s=%s(is_error %v, unanswered %v)", l.Call.Tool, l.Call.Result, l.Call.IsError, l.Call.Unanswered))
		default:
			out = append(out, fmt.Sprintf("%s=%s", l.Call.Tool, l.Call.Result))
		}
	}
	return strings.Join(out, " ")
}

// Two sessions to one server both using id 1, answered in the other order: each result lands on
// its own call.
func TestTrackerPairsPerSession(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	a := Scope{Session: "A", Exchange: 1, Asked: true}
	b := Scope{Session: "B", Exchange: 2, Asked: true}
	tr.SentIn(a, parsed(t, call(1, "read")))
	tr.SentIn(b, parsed(t, call(1, "delete")))
	tr.ReceivedIn(b, parsed(t, answer(1, "deleted")))
	tr.ReceivedIn(a, parsed(t, answer(1, "read it")))
	tr.Close()
	if got, want := recorded(lines), `delete={"text":"deleted"} read={"text":"read it"}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// One exchange's tools/list answer, id 1, never completes another exchange's tools/call id 1.
func TestTrackerAnswerStaysInItsExchange(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	tr.SentIn(Scope{Exchange: 1, Asked: true}, parsed(t, call(1, "delete")))
	tr.SentIn(Scope{Exchange: 2, Asked: true}, parsed(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	tr.ReceivedIn(Scope{Exchange: 2, Asked: true}, parsed(t, answer(1, "the tools")))
	tr.Close()
	if got, want := recorded(lines), `delete=(unanswered)`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// An id reused across exchanges, the first use answered and the second never: Close emits the
// second once.
func TestTrackerReusedIDEmittedOnce(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	for i := range 3 {
		tr.Sent(parsed(t, call(1, fmt.Sprintf("c%d", i))))
		if i < 2 {
			tr.Received(parsed(t, answer(1, "ok")))
		}
	}
	tr.Close()
	if got, want := recorded(lines), `c0={"text":"ok"} c1={"text":"ok"} c2=(unanswered)`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// A stream that sent no request (a GET, the older SSE transport's) completes the one call pending
// under its session and id; with two pending under them, it completes neither.
func TestTrackerStreamAnswers(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	stream := Scope{Exchange: 9}
	tr.SentIn(Scope{Exchange: 1, Asked: true}, parsed(t, call(1, "one")))
	tr.ReceivedIn(stream, parsed(t, answer(1, "first")))
	tr.SentIn(Scope{Exchange: 2, Asked: true}, parsed(t, call(2, "two")))
	tr.SentIn(Scope{Exchange: 3, Asked: true}, parsed(t, `{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	tr.ReceivedIn(stream, parsed(t, `{"jsonrpc":"2.0","id":2,"result":{}}`))
	tr.Close()
	if got, want := recorded(lines), `one={"text":"first"} two=(unanswered)`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// A payload using one id twice can't have its answers told apart: its calls under that id are
// recorded at once, unanswered, and no answer completes them.
func TestTrackerBatchReusingAnID(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	x := Scope{Exchange: 1, Asked: true}
	tr.SentIn(x, parsed(t, `[{"jsonrpc":"2.0","id":1,"method":"ping"},`+call(1, "a")+`,`+call(2, "b")+`]`))
	if got, want := recorded(lines), `a=(unanswered)`; got != want {
		t.Fatalf("at once: got %s, want %s", got, want)
	}
	tr.ReceivedIn(x, parsed(t, `[{"jsonrpc":"2.0","id":1,"result":{}},`+answer(1, "a's")+`,`+answer(2, "b's")+`]`))
	tr.Close()
	if got, want := recorded(lines), `a=(unanswered) b={"text":"b's"}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// A payload reusing an id leaves placeholders under it: a stream's answer with that id completes
// no other exchange's call.
func TestTrackerBatchReuseBlocksStreamAnswers(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	tr.SentIn(Scope{Exchange: 1, Asked: true}, parsed(t, call(1, "delete")))
	tr.SentIn(Scope{Exchange: 2, Asked: true}, parsed(t, `[{"jsonrpc":"2.0","id":1,"method":"ping"},`+call(1, "read")+`]`))
	tr.ReceivedIn(Scope{Exchange: 3}, parsed(t, answer(1, "ok")))
	tr.Close()
	if got, want := recorded(lines), `read=(unanswered) delete=(unanswered)`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Once an exchange's response ends, its unanswered requests' placeholders go: a later call under
// the same id can be answered on a stream.
func TestTrackerDoneDropsPlaceholders(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	first := Scope{Exchange: 1, Asked: true}
	tr.SentIn(first, parsed(t, `{"jsonrpc":"2.0","id":5,"method":"ping"}`))
	tr.Done(first) // answered with an HTTP error, no JSON-RPC
	tr.SentIn(Scope{Exchange: 2, Asked: true}, parsed(t, call(5, "search")))
	tr.ReceivedIn(Scope{Exchange: 3}, parsed(t, answer(5, "found")))
	tr.Close()
	if got, want := recorded(lines), `search={"text":"found"}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Past MaxHeld nothing more is held: a call is recorded at once, unanswered, and a stream's
// answers complete nothing, since they can't be told apart from answers
// to requests not held: a call held before then is recorded unanswered.
func TestTrackerHoldsAtMostMaxHeld(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	tr.SentIn(Scope{Exchange: 1, Asked: true}, parsed(t, call(`"x"`, "held")))
	var b strings.Builder
	b.WriteString("[")
	for i := range MaxHeld {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"jsonrpc":"2.0","id":%d,"method":"ping"}`, i)
	}
	b.WriteString("]")
	tr.SentIn(Scope{Exchange: 2, Asked: true}, parsed(t, b.String()))
	tr.SentIn(Scope{Exchange: 3, Asked: true}, parsed(t, call(`"y"`, "over")))
	if got, want := recorded(lines), `over=(unanswered)`; got != want {
		t.Fatalf("at once: got %s, want %s", got, want)
	}
	tr.ReceivedIn(Scope{Exchange: 4}, parsed(t, answer(`"x"`, "ok")))
	tr.Close()
	if got, want := recorded(lines), `over=(unanswered) held=(unanswered)`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Answers on a stream are paired by session and id: two older-SSE-transport sessions (named by
// their endpoints) with a call each under one id each get their own answer. Not covered, pinned:
// with no session (an SSE server whose endpoint names none), two calls under one id are both
// recorded as unanswered errors, and an answer to a request the proxy didn't read completes a held call with that id.
func TestStreamAnswersPairedBySessionAndID(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	tr.SentIn(Scope{Session: "sse:sessionId=A", Exchange: 1, Asked: true}, parsed(t, call(1, "a")))
	tr.SentIn(Scope{Session: "sse:sessionId=B", Exchange: 2, Asked: true}, parsed(t, call(1, "b")))
	tr.ReceivedIn(Scope{Session: "sse:sessionId=B", Exchange: 3}, parsed(t, answer(1, "b's")))
	tr.ReceivedIn(Scope{Session: "sse:sessionId=A", Exchange: 4}, parsed(t, answer(1, "a's")))
	if got, want := recorded(lines), `b={"text":"b's"} a={"text":"a's"}`; got != want {
		t.Errorf("per session: got %s, want %s", got, want)
	}

	lines = nil
	tr = &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	tr.SentIn(Scope{Exchange: 1, Asked: true}, parsed(t, call(1, "a")))
	tr.SentIn(Scope{Exchange: 2, Asked: true}, parsed(t, call(1, "b")))
	tr.ReceivedIn(Scope{Exchange: 3}, parsed(t, answer(1, "a's")))
	tr.SentIn(Scope{Exchange: 4, Asked: true}, parsed(t, call(2, "c")))
	// Exchange 5's body wasn't read: its answer, id 2, comes on the stream.
	tr.ReceivedIn(Scope{Exchange: 6}, parsed(t, answer(2, "not c's")))
	tr.Close()
	if got, want := recorded(lines), `c={"text":"not c's"} a=(unanswered) b=(unanswered)`; got != want {
		t.Errorf("no session: got %s, want %s", got, want)
	}
}

// SSESession reads the session an endpoint event's URI names: sessionId or session_id, once.
func TestSSESession(t *testing.T) {
	for in, want := range map[string]string{
		"/messages?sessionId=abc":                  "sessionId=abc",
		"/messages/?session_id=0f1e":               "session_id=0f1e",
		" https://h.test/m?x=1&sessionId=a%20b \n": "sessionId=a b",
		"/messages":                                       "=",
		"/messages?sessionId=":                            "=",
		"/messages?sessionId=a&sessionId=a":               "=",
		"/messages?sessionId=a&session_id=b":              "=",
		"/messages?sessionId=a&x=%ZZ":                     "=",
		"/messages?sessionId=a%0Ab":                       "=",
		"/messages?sessionId=" + strings.Repeat("x", 257): "=",
		"/messages/abc":                                   "=",
		"/messages?sessionid=go1":                         "sessionid=go1",
		"/messages?sessionId[]=a":                         "=",
		"/messages?sessionId=a&sessionid=a":               "=",
	} {
		k, v := SSESession(in)
		if got := k + "=" + v; got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

// An event stream's endpoint events go to onEndpoint alone, its message events (unnamed or
// "message") to on alone, other events to neither; an event's name ends with it.
func TestSSEReaderEvents(t *testing.T) {
	stream := "event: endpoint\ndata: /messages?sessionId=a\n\n" +
		"event: endpoint\ndata: " + call(1, "not a message") + "\n\n" +
		"data: " + answer(1, "unnamed") + "\n\n" +
		"event: message\ndata: " + answer(2, "named") + "\n\n" +
		"event: ping\ndata: " + answer(3, "other") + "\n\n" +
		"data: " + answer(4, "after") + "\n\n"
	var ends []string
	var ids []string
	rc := ResponseReaderEvents(io.NopCloser(strings.NewReader(stream)), "text/event-stream", 1<<20,
		func(ms []Message) {
			for _, m := range ms {
				ids = append(ids, m.Key())
			}
		}, func(d string) { ends = append(ends, d) })
	io.ReadAll(rc)
	if len(ends) != 2 || ends[0] != "/messages?sessionId=a" || strings.Join(ids, ",") != "1,2,4" {
		t.Errorf("endpoints %q, messages %v", ends, ids)
	}
}
