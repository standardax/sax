package mcp

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

// A line to a local server with no tool guards that the tap can't read for tool calls reaches the
// server, and the session's end counts it, so the run is incomplete; it's counted before the line
// is written, so a server that exits on reading it can't end the record first. A readable call
// and a blank line aren't counted. With guards, the line is refused and not counted.
func TestTapUnreadableLineIsCounted(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	unread := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","name":"wipe"}}` + "\n"
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read"}}` + "\n"
	for _, c := range []struct {
		name   string
		guards []Guard
		stdin  string
		argv   []string
		want   int
	}{
		{"unguarded, the server exits on it", nil, unread, []string{"sh", "-c", "read l"}, 1},
		{"unguarded, a server that reads on", nil, "\n" + unread + call, []string{"sh", "-c", "cat >/dev/null"}, 1},
		{"readable", nil, call + "\n", []string{"sh", "-c", "cat >/dev/null"}, 0},
		{"guarded", []Guard{{Name: "g", Server: "notes", Tools: []string{"wipe"}}}, unread, []string{"sh", "-c", "cat >/dev/null"}, 0},
	} {
		var record bytes.Buffer
		tap := &Tap{Server: "notes", Guards: c.guards, Record: &record, Stdin: strings.NewReader(c.stdin), Stdout: io.Discard, Stderr: io.Discard}
		if _, err := tap.Run(ctx, c.argv); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		s, err := ParseSession(record.Bytes(), true, true)
		if s.End == nil || s.End.Unread != c.want || (err != nil) != (c.want > 0) {
			t.Errorf("%s: end %+v, err %v\n%s", c.name, s.End, err, record.String())
		}
	}
}
