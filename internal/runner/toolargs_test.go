package runner

import (
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/detect"

	"github.com/standardax/sax/internal/rec"
)

// A registered format never breaks a tool call's arguments in record.json: they stay JSON
// (embedded, not base64), the key is gone, the other arguments stay.
func TestRecordToolArgsStayJSON(t *testing.T) {
	r := secretRun(t)
	r.store.formats = detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `sk-[A-Za-z0-9_-]{8,}`}}}
	recd := &rec.Record{ToolCalls: []rec.ToolCall{{Server: "s", Tool: "t", Args: []byte(`{"key":"sk-12345678","id":"t1"}`)}}}
	var back *rec.Record
	if err := WriteRedactedJSON(r.redactor(), filepath.Join(r.runDir, "record.json"), recd, &back); err != nil {
		t.Fatal(err)
	}
	if got := string(back.ToolCalls[0].Args); got != `{"key":"[redacted format/key-1]","id":"t1"}` {
		t.Errorf("args %s", got)
	}
}
