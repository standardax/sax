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
