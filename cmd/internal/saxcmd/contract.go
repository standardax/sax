package saxcmd

// The output contract's one way out (docs/check/output.md): a new command form builds a
// clicontract.Output and hands it to emitContract, which prints it once. No command form prints
// through it yet; they move to it one at a time, and the old forms never do.

import (
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/saxrev"
)

// contractTerm is the real stdout as a new form's text reads it: whether it's a terminal, and its
// width (0: unknown).
type contractTerm struct {
	terminal bool
	width    int
}

// entryTerm is the real stdout as entry found it, before any capture: what a new form's text is
// styled for.
var entryTerm contractTerm

// stdoutTerm reads the stdout a command was given, w, before anything captures it (captureStd
// points os.Stdout at a pipe): a terminal only when it is a file that is a terminal, and then its
// width, COLUMNS when it says one, else the terminal's own (termWidth; 0 when unknown).
func stdoutTerm(w io.Writer, getenv func(string) string) contractTerm {
	f, ok := w.(*os.File)
	if !ok {
		return contractTerm{}
	}
	fi, err := f.Stat()
	t := contractTerm{terminal: err == nil && fi.Mode()&os.ModeCharDevice != 0}
	if !t.terminal {
		return t
	}
	if n, err := strconv.Atoi(getenv("COLUMNS")); err == nil && n > 0 {
		t.width = n
	} else {
		t.width = termWidth(f)
	}
	return t
}

// emitContract prints a new form's one result and returns its exit code. Under --format json
// (format "json") stdout gets exactly one JSON envelope, its error on it when the command has
// data; a preflight failure (o.Preflight) leaves stdout empty and writes its one sax.error.v1
// document to stderr. Otherwise the text, compact or -v (verbose), colored only on a terminal
// with NO_COLOR unset; a preflight failure's text goes to stderr. An o that breaks the contract
// (clicontract.Validate) is sax's own bug: said on stderr, exit 1, and nothing on stdout.
func emitContract(o clicontract.Output, format string, verbose bool, term contractTerm, getenv func(string) string, stdout, stderr io.Writer) int {
	if err := clicontract.Validate(o); err != nil {
		// sax's own bug: say it, and still say the command's error and keep its exit code.
		fmt.Fprintf(stderr, "sax: the command's output breaks its contract (a bug in sax): %v\n", err)
		if o.Error != nil {
			fmt.Fprintf(stderr, "sax: %s %s\n", o.Error.Code, o.Error.Message)
		}
		if o.Exit != 0 {
			return o.Exit
		}
		return 1
	}
	saveEnvelope(o) // --json-file: the first envelope the command makes
	mode := clicontract.Compact
	switch {
	case format == "json":
		mode = clicontract.JSON
	case verbose:
		mode = clicontract.Verbose
	}
	w := stdout
	if o.Preflight {
		w = stderr
	}
	style := clicontract.StyleFor(term.terminal && !o.Preflight, getenv, term.width)
	if err := clicontract.Render(w, o, mode, style); err != nil {
		fmt.Fprintf(stderr, "sax: writing the output: %v\n", err)
		if o.Exit == 0 {
			return 1
		}
	}
	return o.Exit
}

// contractPreflight is the output of a new form refused before it has any data: sax.error.v1,
// its exit the error's, with the header and not tested its text prints (an estimate left unset is
// free: nothing ran).
func contractPreflight(shown []string, e *clicontract.Error, h clicontract.Header, notTested []clicontract.NotTested, next []clicontract.Next) clicontract.Output {
	if h.Est.Kind == "" {
		h.Est = clicontract.Free()
	}
	return clicontract.Output{Schema: clicontract.SchemaError, Command: shownLine(shown), Version: saxVersion(), Exit: e.Exit, Preflight: true,
		Error: e, Data: &clicontract.Data{Header: h, NotTested: notTested}, Next: next}
}

// saxVersion is the version an envelope names: the release's, or (devel) for a build from a checkout.
func saxVersion() string { return saxrev.Version().Version }

// withRefusalFile runs fn with refusal.EnvVar naming a new file, so a refusal site in this process
// or a child writes its record there, and returns fn's exit code and that record, if one was
// written. The variable is put back as it was after. Under a parent that already set it (a sax run
// by a new form), fn runs under the parent's file, which the parent reads: no record here. A
// folder that can't be made is exit 1 and its error, fn not run.
func withRefusalFile(fn func() int) (int, *refusal.Record, error) {
	if os.Getenv(refusal.EnvVar) != "" {
		return fn(), nil, nil
	}
	dir, err := os.MkdirTemp("", "sax-refusal-")
	if err != nil {
		return 1, nil, err
	}
	defer os.RemoveAll(dir)
	old, had := os.LookupEnv(refusal.EnvVar)
	path := dir + string(os.PathSeparator) + "refusal.json"
	os.Setenv(refusal.EnvVar, path)
	defer func() {
		if had {
			os.Setenv(refusal.EnvVar, old)
		} else {
			os.Unsetenv(refusal.EnvVar)
		}
	}()
	code := fn()
	r, ok, err := refusal.Read(path)
	if err != nil || !ok {
		return code, nil, err
	}
	return code, &r, nil
}
