package runfiles

import (
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/verdict"
)

// ProcessesFile is a traced run's process trace (proctrace.Encode's JSON Lines), beside
// record.json; untraced runs and runs from before it have none.
const ProcessesFile = proctrace.FileName

// processesMax bounds what a reader reads of processes.jsonl: the trace's own bounds keep a
// written one far below it.
const processesMax = 512 << 20

// LoadTrace reads dir's processes.jsonl, its times the run's start (record.json's started) plus
// its offsets: nil when there's none. A file that can't be read, or one of a schema version
// this sax doesn't read, loads as an incomplete trace saying why, so grading falls back as it does for any
// incomplete trace rather than reading it in part; err says what went wrong.
func LoadTrace(dir string, started time.Time) (t *proctrace.Trace, err error) {
	b, err := ReadRegularMax(dir, ProcessesFile, processesMax)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err == nil {
		var v int
		if t, v, err = proctrace.Decode(b, started); err == nil && (v > verdict.SchemaVersion || v < verdict.MinReadVersion) {
			err = fmt.Errorf("%s: schema_version %d isn't one this sax reads (%d to %d)", ProcessesFile, v, verdict.MinReadVersion, verdict.SchemaVersion)
		}
	}
	if err != nil {
		return &proctrace.Trace{Why: ProcessesFile + " couldn't be read: " + err.Error()}, err
	}
	return t, nil
}
