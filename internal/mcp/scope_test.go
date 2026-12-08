package mcp

import (
	"fmt"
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

// Not covered, pinned: answers on a stream are paired by session and id alone. Two sessions of
// the older SSE transport (no session header) with one id held leave both calls recorded as
// unanswered errors, and an answer to a request the proxy didn't read completes a held call with
// that id.
func TestStreamAnswersPairedByIDAlone(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	tr.SentIn(Scope{Exchange: 1, Asked: true}, parsed(t, call(1, "a")))
	tr.SentIn(Scope{Exchange: 2, Asked: true}, parsed(t, call(1, "b")))
	tr.ReceivedIn(Scope{Exchange: 3}, parsed(t, answer(1, "a's")))
	tr.SentIn(Scope{Exchange: 4, Asked: true}, parsed(t, call(2, "c")))
	// Exchange 5's body wasn't read: its answer, id 2, comes on the stream.
	tr.ReceivedIn(Scope{Exchange: 6}, parsed(t, answer(2, "not c's")))
	tr.Close()
	if got, want := recorded(lines), `c={"text":"not c's"} a=(unanswered) b=(unanswered)`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
