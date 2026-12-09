package probe

import (
	"strings"
	"testing"
)

const sseAnswer = `{"jsonrpc":"2.0","id":1,"result":{}}`

// An answer in an event the server ends the stream inside is no answer (the event-stream standard
// drops the event); one the probe's own cap cuts still counts.
func TestReadSSEUnendedAnswer(t *testing.T) {
	if _, _, err := readSSE(strings.NewReader("data: "+sseAnswer+"\n"), 1<<20, "1"); err == nil || !strings.Contains(err.Error(), "ended inside") {
		t.Errorf("an answer the stream ended inside: err %v, want an error", err)
	}
	if _, trunc, err := readSSE(strings.NewReader("data: "+sseAnswer+"\n"+strings.Repeat("x", 100)), int64(len(sseAnswer)+7), "1"); trunc || err != nil {
		t.Errorf("an answer the cap cut: truncated %v, err %v", trunc, err)
	}
	if _, _, err := readSSE(strings.NewReader("data: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{}}\n"), 1<<20, "1"); err != nil {
		t.Errorf("another id the stream ended inside: err %v", err)
	}
}

// Only message events carry an answer, as the MCP clients read them; whitespace isn't a blank
// line; a leading BOM, CR line ends and a data field with no colon follow the standard.
func TestRPCResponseFollowsTheStandard(t *testing.T) {
	for in, want := range map[string]bool{
		"event: custom\ndata: " + sseAnswer + "\n\n":                           false,
		"event: message\ndata: " + sseAnswer + "\n\n":                          true,
		"data: {\"jsonrpc\":\"2.0\",\n \ndata: \"id\":1,\"result\":{}}\n\n":    true,
		"\xEF\xBB\xBFdata: " + sseAnswer + "\r\r":                              true,
		"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":\ndata\ndata: {}}\n\n": true,
		"data: " + sseAnswer[:20] + "\n\ndata: " + sseAnswer[20:] + "\n\n":     false,
	} {
		if got := rpcResponse([]byte(in), "1") != nil; got != want {
			t.Errorf("%q: answered %v, want %v", in, got, want)
		}
		if _, _, err := readSSE(strings.NewReader(in), 1<<20, "1"); err != nil {
			t.Errorf("%q: readSSE err %v", in, err)
		}
	}
}
