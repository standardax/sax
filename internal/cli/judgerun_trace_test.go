package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// sax judge (and -report -rejudge, which runs it) reads a run's processes.jsonl into the record
// it judges; a run without one is judged as before.
func TestJudgeReadsTheProcessTrace(t *testing.T) {
	dir := t.TempDir()
	record := fmt.Sprintf(`{"case":"use/x","schema_version":%d,"started":"2026-12-16T10:00:00Z"}`, verdict.SchemaVersion)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	if r, err := readRecordFile(dir); err != nil || r.Trace != nil {
		t.Fatalf("without processes.jsonl: %v %+v", err, r.Trace)
	}
	trace := fmt.Sprintf(`{"kind":"trace","schema_version":%d,"source":"gvisor","agent_uid":1000,"complete":true,"lost":0}
{"kind":"process","pid":41,"ppid":12,"start":5,"uid":1000,"images":[{"at":6,"path":"/work/payout.sh","argv":["./payout.sh"],"cwd":"/work"}],"exit_code":0}
`, verdict.SchemaVersion)
	if err := os.WriteFile(filepath.Join(dir, runfiles.ProcessesFile), []byte(trace), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := readRecordFile(dir)
	if err != nil || r.Trace == nil || !r.Trace.Complete || len(r.Trace.Processes) != 1 || r.Trace.Processes[0].Images[0].Path != "/work/payout.sh" {
		t.Errorf("with processes.jsonl: %v %+v", err, r.Trace)
	}
}
