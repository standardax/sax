package saxcmd

// --json-file <path> (docs/check/output.md): a command that prints the output contract also
// writes, to path, the JSON object --format json would have printed (its sax.<command>.v1
// envelope, or the sax.error.v1 of a failure before it had data), whatever --format says. So a
// caller that keeps the text (its progress on stderr as it runs) gets the typed result too. The
// first envelope the command makes is the one written; a write that fails is a warning on stderr
// and changes no exit code. Only lines with the contract take it.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/standardax/sax/internal/clicontract"
)

// jsonFileFlag is the flag's name.
const jsonFileFlag = "json-file"

// jsonOut is this command's --json-file: its path ("" without it), whether its envelope was
// written, where a failed write is said, and the entry depth that set it. Process state, as
// entryTerm and pendingQuick are: entry runs once per process; an entry nested in it (depth
// below) never writes the outer command's file.
var jsonOut struct {
	path   string
	done   bool
	stderr io.Writer
	depth  int
}

// entryDepth is how many entry calls are running in this process (1 for the command itself).
var entryDepth int

// errJSONFileLine refuses --json-file on a line that doesn't print the output contract.
var errJSONFileLine = errors.New("--json-file goes with the commands that print the output contract (sax test, sax test find|pick|use, sax fix, sax validate, sax report <folder>, sax doctor, and --dry-run): this line prints none")

// enterEntry counts an entry running, and returns what ends it: the count back, and the quick
// run's marker (pendingQuick) cleared, as it is this command's alone.
func enterEntry() func() {
	entryDepth++
	return func() {
		pendingQuick = nil
		entryDepth--
	}
}

// takeJSONFile sets the command's --json-file (path, "" without it) when its line prints the
// output contract (dispatch), or is such a line refused before it ran (*err set: its refusal is a
// sax.error.v1); on any other line it refuses the flag (*err, when nothing refused it first). It
// returns what clears it.
func takeJSONFile(path string, dispatch, verb bool, typed []string, err *error, stderr io.Writer) func() {
	switch {
	case path == "":
	case dispatch || *err != nil && refusesAsContract(verb, typed) && contractLineKey(typed) != contractVersion:
		return setJSONFile(path, stderr)
	case *err == nil:
		*err = errJSONFileLine
	}
	return func() {}
}

// refuseText refuses a line before it ran in text mode: err on stderr, exit 2, and for
// --json-file the sax.error.v1 --format json prints for a contract line.
func refuseText(verb bool, typed []string, err error, stderr io.Writer) int {
	if refusesAsContract(verb, typed) {
		saveErrorEnvelope(withoutGlobals(typed), contractUsage(err))
	}
	fmt.Fprintln(stderr, err)
	return 2
}

// setJSONFile sets this command's --json-file, and returns what clears it.
func setJSONFile(path string, stderr io.Writer) func() {
	old := jsonOut
	jsonOut.path, jsonOut.done, jsonOut.stderr, jsonOut.depth = path, false, stderr, entryDepth
	return func() { jsonOut = old }
}

// saveEnvelope writes o's JSON form to --json-file's path, once: the first envelope the command
// makes stands. Nothing without --json-file, and nothing for an output that breaks the contract.
func saveEnvelope(o clicontract.Output) {
	if jsonOut.path == "" || jsonOut.done || jsonOut.depth != entryDepth {
		return
	}
	if clicontract.Validate(o) != nil {
		return
	}
	jsonOut.done = true
	var b bytes.Buffer
	err := clicontract.Render(&b, o, clicontract.JSON, clicontract.StyleFor(false, os.Getenv, 0))
	if err == nil {
		err = writeWhole(jsonOut.path, b.Bytes())
	}
	if err != nil && jsonOut.stderr != nil {
		fmt.Fprintf(jsonOut.stderr, "warning: --json-file: %v\n", err)
	}
}

// saveWithWarnings writes, for --json-file in text mode, o as --format json prints it: warnings
// (the notes and stderr's, which text mode says on stderr) first, then o's own.
func saveWithWarnings(o clicontract.Output, warnings []string) {
	if jsonOut.path == "" {
		return
	}
	o.Warnings = append(slices.Clone(warnings), o.Warnings...)
	saveEnvelope(o)
}

// saveErrorEnvelope writes the sax.error.v1 of a line refused or failed before it had data, as
// --format json prints it, to --json-file's path (saveEnvelope).
func saveErrorEnvelope(shown []string, e *clicontract.Error) {
	if jsonOut.path == "" || e == nil {
		return
	}
	saveEnvelope(contractPreflight(shown, e, clicontract.Header{}, nil, nil))
}

// writeWhole writes b to path, owner-only, whole: a temporary file beside it, renamed over it, so a
// file already there is replaced (a symbolic link there is replaced, never written through). No
// folder is made.
func writeWhole(path string, b []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		os.Remove(tmp)
		return werr
	}
	return nil
}
