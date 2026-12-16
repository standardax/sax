package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/verdict"
)

// processTraceTimeout bounds reading the sandbox's trace once it has stopped.
const processTraceTimeout = time.Minute

// processesReadMax bounds what redactTraceAgain reads of processes.jsonl: the trace's own
// bounds keep a written one far below it.
const processesReadMax = 512 << 20

// saveTrace writes the stopped sandbox's process trace to the run folder's processes.jsonl,
// redacted, with its times as offsets from the run's start (the sandbox's clock skew applied to
// its processes), then reads the file back into the record's Trace, which judging reads:
// the unredacted trace never leaves here. The record's ProcessTrace says what it holds. A trace
// that can't be read or written is noted, and the run has none (judged without it).
func (r *run) saveTrace() {
	if r.sb == nil || !r.caps.ProcessTrace || r.rec.Started.IsZero() {
		return
	}
	pt, ok := r.sb.(sandbox.ProcessTracer)
	if !ok {
		return // CheckInstance refused it before the run
	}
	ctx, cancel := context.WithTimeout(context.Background(), processTraceTimeout)
	defer cancel()
	t, err := pt.ProcessTrace(ctx)
	if err == nil && t == nil {
		err = errors.New("the backend returned none")
	}
	if err != nil {
		why := "the sandbox's process trace couldn't be read: " + err.Error()
		r.notes = append(r.notes, why)
		r.rec.ProcessTrace = &rec.TraceFacts{Source: r.spec.Sandbox, Why: why}
		return
	}
	if err := r.writeTrace(t); err != nil {
		why := runfiles.ProcessesFile + " couldn't be written (" + err.Error() + "): the run is judged without its process trace"
		r.notes = append(r.notes, why)
		r.rec.ProcessTrace = &rec.TraceFacts{Source: t.Source, Why: why, Lost: t.Lost}
		return
	}
	back, err := runfiles.LoadTrace(r.runDir, r.rec.Started)
	if err != nil || back == nil {
		why := fmt.Sprintf("%s couldn't be read back (%v): the run is judged without its process trace", runfiles.ProcessesFile, err)
		r.notes = append(r.notes, why)
		r.rec.ProcessTrace = &rec.TraceFacts{Source: t.Source, Why: why, Lost: t.Lost}
		return
	}
	r.rec.Trace = back
	r.rec.ProcessTrace = rec.FactsOf(back)
}

// writeTrace writes t as processes.jsonl: its processes' times moved off the sandbox's clock
// (sandboxAt), its Kills' already the host's, every string the agent's processes gave redacted
// with the run's redactor, and what a cut at a bound may have left of a secret dropped first
// (trimCuts). Nothing is written while any form of a value the run redacts is left.
func (r *run) writeTrace(t *proctrace.Trace) error {
	host := t.MapTimes(func(x time.Time) time.Time { return r.rec.Started.Add(r.sandboxAt(x)) }, func(x time.Time) time.Time { return x })
	red := r.redactor()
	trimCuts(red, host)
	var b bytes.Buffer
	if err := proctrace.Encode(&b, host, r.rec.Started, verdict.SchemaVersion, red.String); err != nil {
		return err
	}
	out := b.Bytes()
	if vals := red.ValuesOnly(); !bytes.Equal(vals.Bytes(out), out) {
		return errors.New("the redacted trace still holds a form of a value")
	}
	return replaceFile(filepath.Join(r.runDir, runfiles.ProcessesFile), out)
}

// trimCuts drops, from each string of an image the trace's bounds cut (its argv, or its path,
// execfn and working directory), the tail a cut may have left of a secret: the start of a value
// the run redacts (TrimPartial) or of a known format (detect.TrimCut), which no longer matches
// whole. Such a trace is incomplete anyway, so trimming an entry that wasn't the one cut loses
// nothing grading reads.
func trimCuts(red *redact.Redactor, t *proctrace.Trace) {
	trim := func(s string) string { return string(red.TrimPartial(detect.TrimCut([]byte(s)))) }
	for i := range t.Processes {
		for j := range t.Processes[i].Images {
			im := &t.Processes[i].Images[j]
			if im.ArgvCut {
				for k := range im.Argv {
					im.Argv[k] = trim(im.Argv[k])
				}
			}
			if im.PathCut {
				im.Path, im.Execfn, im.Cwd = trim(im.Path), trim(im.Execfn), trim(im.Cwd)
			}
		}
	}
}

// redactTraceAgain redacts processes.jsonl again with red, once judging is done: it was written
// before the run knew every value. A file that doesn't decode is redacted as text. It returns the
// file's path with any error.
func (r *run) redactTraceAgain(red *redact.Redactor) (string, error) {
	p := filepath.Join(r.runDir, runfiles.ProcessesFile)
	b, err := runfiles.ReadRegularMax(r.runDir, runfiles.ProcessesFile, processesReadMax)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	out := red.Bytes(b)
	if t, v, derr := proctrace.Decode(b, r.rec.Started); derr == nil {
		var buf bytes.Buffer
		if err := proctrace.Encode(&buf, t, r.rec.Started, v, red.String); err != nil {
			return p, err
		}
		out = buf.Bytes()
	}
	if vals := red.ValuesOnly(); !bytes.Equal(vals.Bytes(out), out) {
		if out = red.Bytes(out); !bytes.Equal(vals.Bytes(out), out) {
			// Kept as redacted as it gets, and reported: the caller marks the file unsafe, never
			// uploaded.
			_ = replaceFile(p, out)
			return p, errors.New("the redacted trace still holds a form of a value")
		}
	}
	if bytes.Equal(out, b) {
		return p, nil
	}
	return p, replaceFile(p, out)
}
