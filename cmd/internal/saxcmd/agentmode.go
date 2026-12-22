package saxcmd

// Output for agents: --format json (stdout one JSON document, stderr one error envelope),
// --non-interactive (every prompt is an error naming the flag that answers it), agent detection,
// and sax-check instructions.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/authoring"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/configv2"
)

// agentVars are the variables an agent's harness sets; any of them (or SAX_AGENT=1) with stderr
// not a terminal turns on --non-interactive. They never change the output's format or consent.
var agentVars = []string{"CLAUDECODE", "CODEX_SANDBOX", "CURSOR_AGENT", "GEMINI_CLI"}

// agentDetected reports whether an agent runs sax-check: one of agentVars set, or SAX_AGENT=1,
// and stderr isn't a terminal.
func agentDetected(getenv func(string) string, stderrTTY bool) bool {
	if stderrTTY {
		return false
	}
	if getenv("SAX_AGENT") == "1" {
		return true
	}
	return slices.ContainsFunc(agentVars, func(v string) bool { return getenv(v) != "" })
}

// globalFlags are --format and --non-interactive, taken from a command line before it runs. The
// config commands, doctor and instructions read their own --format; everything else gets the
// line without them.
type globalFlags struct {
	format         string // "text" or "json"
	nonInteractive bool
	quick          bool
	failOn         failOn   // --fail-on and --min-graded
	failOp         op       // the operation --fail-on judges
	failDir        string   // and its run folder
	shown          []string // the line as typed, for the JSON's command (nil: the arguments run)
	typedQuick     bool     // --quick as the person typed it (never the one bare sax test adds itself)
	jsonFile       string   // --json-file's path (jsonfile.go), "" without it
}

// ownFormat are the commands that take --format themselves.
var ownFormat = []string{"config", "doctor", "instructions"}

// takeGlobalFlags splits --format and --non-interactive out of args.
func takeGlobalFlags(args []string) (globalFlags, []string, error) {
	g := globalFlags{format: "text"}
	own := false
	vals := forwardedValues(args) // a forwarded flag's value is never a global flag
	for i := 0; i < len(args); i++ {
		n, _, hasV, ok := flagName(args[i])
		if !ok || n != "format" && n != "non-interactive" && n != "quick" {
			own = slices.Contains(ownFormat, args[i])
			break
		}
		if n == "format" && !hasV {
			i++ // its value
		}
	}
	var rest []string
	before := false
	for i := 0; i < len(args); i++ {
		name, value, hasValue, ok := flagName(args[i])
		switch {
		case vals[i]:
			rest = append(rest, args[i])
			continue
		case args[i] == "--":
			return g, append(rest, args[i:]...), nil // a suite's command's own arguments
		case ok && name == "quick" && (!hasValue || value == "true" || value == "false"):
			g.quick = !hasValue || value == "true"
			continue
		case ok && name == "non-interactive":
			if hasValue && value != "true" && value != "false" {
				return g, nil, fmt.Errorf("--non-interactive takes no value but true or false")
			}
			g.nonInteractive = !hasValue || value == "true"
			continue
		case ok && name == jsonFileFlag:
			if !hasValue {
				if i+1 >= len(args) {
					return g, nil, fmt.Errorf("--json-file needs a value: the file to write the JSON output to")
				}
				i++
				value = args[i]
			}
			if value == "" {
				return g, nil, fmt.Errorf("--json-file needs a value: the file to write the JSON output to")
			}
			if g.jsonFile != "" {
				return g, nil, fmt.Errorf("--json-file is given twice")
			}
			g.jsonFile = value
			continue
		case !ok || name != "format":
			rest = append(rest, args[i])
			continue
		}
		if own && len(rest) > 0 {
			rest = append(rest, args[i])
			if !hasValue && i+1 < len(args) {
				i++
				rest = append(rest, args[i])
				value = args[i]
			}
		} else if !hasValue {
			if i+1 >= len(args) {
				return g, nil, fmt.Errorf("--format needs text or json")
			}
			i++
			value = args[i]
		}
		if value != "text" && value != "json" {
			return g, nil, fmt.Errorf("--format: %q must be text or json", value)
		}
		g.format = value
		before = before || own && len(rest) == 0
	}
	if before {
		rest = append(rest, "--format", g.format) // given before the command, which reads its own
	}
	return g, rest, nil
}

// envelope is stderr's one JSON document when a command fails under --format json.
type envelope struct {
	OK       bool          `json:"ok"`
	Error    envelopeError `json:"error"`
	Warnings []string      `json:"warnings"`
	lines    []string      // stderr's lines that aren't warnings: the result's log
}

type envelopeError struct {
	Type    string   `json:"type"` // config, usage, env, refused, run, threshold
	Code    string   `json:"code,omitempty"`
	Message string   `json:"message"`
	Path    string   `json:"path,omitempty"`
	Hints   []string `json:"hints"`
	Exit    int      `json:"exit"`
}

// result is stdout's one JSON document under --format json.
type result struct {
	OK      bool            `json:"ok"`
	Exit    int             `json:"exit"`
	Command string          `json:"command"`
	Result  json.RawMessage `json:"result,omitempty"` // the command's own stdout, when it was one JSON document
	Output  []string        `json:"output"`           // its stdout's lines otherwise
	// Log is the command's own stderr lines, progress included (not its warnings, which are in
	// Warnings); on a failure the envelope has them too.
	Log      []string `json:"log"`
	Warnings []string `json:"warnings"`
}

// outputCap bounds what --format json keeps of a command's stdout and stderr: the largest
// expansion config expand prints (configv2.MaxExpansionBytes), and 1 MiB of room. A stdout cut
// short is an error, never a result (cutResult).
const outputCap = configv2.MaxExpansionBytes + 1<<20

// cutResult is the failure of a command whose stdout outgrew outputCap: what's left isn't its
// result. The command's own failure (its exit code) stands; a success becomes exit 1.
func cutResult(code int, errw io.Writer) int {
	fmt.Fprintf(errw, "the command printed more than %d bytes: its output was cut, so it isn't returned as a result\n", outputCap)
	if code == 0 {
		return 1
	}
	return code
}

// capWriter keeps the last outputCap bytes written to it, and says whether it cut any.
type capWriter struct {
	mu  sync.Mutex
	buf []byte
	cut bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if over := len(w.buf) - outputCap; over > 0 {
		w.buf, w.cut = w.buf[over:], true
	}
	return len(p), nil
}

func (w *capWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.buf)
}

// captureStd points os.Stdout and os.Stderr at pipes into out and errw while the command runs, so
// what sax's commands print there (cli.Main writes to them directly) is captured too; the command
// gets the same pipes as its writers, so each stream keeps its order. restore puts them back and
// waits for the pipes to drain.
func captureStd(out, errw io.Writer) (wo, we *os.File, restore func(), err error) {
	oldOut, oldErr := os.Stdout, os.Stderr
	ro, wo, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	re, we, err := os.Pipe()
	if err != nil {
		ro.Close()
		wo.Close()
		return nil, nil, nil, err
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); io.Copy(out, ro) }()
	go func() { defer wg.Done(); io.Copy(errw, re) }()
	os.Stdout, os.Stderr = wo, we
	return wo, we, func() {
		os.Stdout, os.Stderr = oldOut, oldErr
		wo.Close()
		we.Close()
		wg.Wait()
		ro.Close()
		re.Close()
	}, nil
}

var (
	// errCodeRE is an error's finding code, warnCodeRE a warning's.
	errCodeRE  = regexp.MustCompile(`\b(V-[A-Z][A-Z0-9-]+)\b`)
	warnCodeRE = regexp.MustCompile(`\bW-[A-Z][A-Z0-9-]+\b`)
	pathRE     = regexp.MustCompile(`^([^\s:]+\.(?:yaml|yml|json)):(\d+)(?::\d+)?`)
)

// envelopeOf types a failed command's stderr: the exit code first, then what the text says.
func envelopeOf(exit int, stderrText string, usage bool) envelope {
	e := envelope{Warnings: []string{}, Error: envelopeError{Exit: exit, Hints: []string{}}}
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(stderrText))
	sc.Buffer(make([]byte, 64*1024), outputCap)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		switch {
		case l == "":
		case strings.HasPrefix(l, "warning:"), strings.HasPrefix(l, "note:"), strings.HasPrefix(l, "sax-check: warning:"), strings.HasPrefix(l, "sax: warning:"):
			e.Warnings = append(e.Warnings, l)
		case strings.HasPrefix(l, "fix:"), strings.HasPrefix(l, "hint:"):
			e.Error.Hints = append(e.Error.Hints, strings.TrimSpace(strings.SplitN(l, ":", 2)[1]))
		default:
			lines = append(lines, l)
		}
	}
	// The message is the first line with an error's code (V-), else the last line that isn't a
	// warning's (W-): a warning's code is never the error's.
	msg := ""
	for i := len(lines) - 1; i >= 0 && msg == ""; i-- {
		if !warnCodeRE.MatchString(lines[i]) || errCodeRE.MatchString(lines[i]) {
			msg = lines[i]
		}
	}
	for _, l := range lines {
		if m := errCodeRE.FindStringSubmatch(l); m != nil && e.Error.Code == "" {
			e.Error.Code, msg = m[1], l
		}
		if m := pathRE.FindStringSubmatch(l); m != nil && e.Error.Path == "" {
			e.Error.Path = m[1] + ":" + m[2]
		}
	}
	e.Error.Message, e.lines = msg, lines
	low := strings.ToLower(stderrText)
	switch {
	case usage && (strings.Contains(low, "no config here") || strings.Contains(low, "several configs") || strings.Contains(low, "no such file")):
		e.Error.Type = "config"
	case usage:
		e.Error.Type = "usage"
	case exit == 4 || exit == 5:
		e.Error.Type = "threshold"
	case exit == 3, strings.HasPrefix(msg, "refused"), strings.Contains(msg, "-allow-live"), strings.Contains(msg, "-allow-accountless"):
		e.Error.Type = "refused"
	case exit == 2 && (e.Error.Code != "" || strings.Contains(low, "config") || strings.Contains(low, "vendor.json") || strings.Contains(low, ".yaml") ||
		strings.Contains(low, "no such file")):
		e.Error.Type = "config"
	case exit == 2:
		e.Error.Type = "usage"
	case strings.Contains(low, "env-precheck") || strings.Contains(low, "docker"):
		e.Error.Type = "env"
	default:
		e.Error.Type = "run"
	}
	return e
}

// runJSON runs args with --format json: the command's output captured, then stdout one
// document and, when it failed, stderr one envelope.
func runJSON(ctx context.Context, args []string, o op, oerr error, notes []string, g globalFlags, stdout, stderr io.Writer) int {
	var out, errw capWriter
	usage := false
	if oerr != nil {
		usage = true
		fmt.Fprintln(&errw, oerr)
	}
	code := 2
	if !usage {
		code = g.failOn.apply(g.failOp, g.failDir, runCaptured(ctx, o, &out, &errw), &errw)
	}
	return writeResult(code, &out, &errw, usage, notes, cmpLine(g.shown, args), stdout, stderr)
}

// writeResult prints a command's captured output under --format json as its old form does: stdout
// one result document (line its command line) and, when it failed, stderr one envelope. A stdout
// cut at the capture's cap is no result (cutResult).
func writeResult(code int, out, errw *capWriter, usage bool, notes, line []string, stdout, stderr io.Writer) int {
	if out.cut {
		code = cutResult(code, errw)
	}
	res := result{OK: code == 0, Exit: code, Command: shownLine(line), Output: []string{}, Log: []string{}, Warnings: append([]string{}, notes...)}
	if errw.cut {
		res.Warnings = append(res.Warnings, fmt.Sprintf("warning: the command's log was longer than %d bytes: only its last are kept", outputCap))
	}
	text := strings.TrimSpace(out.String())
	switch {
	case out.cut:
	case json.Valid([]byte(text)) && (strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")):
		res.Result = json.RawMessage(text)
	case text != "":
		res.Output = strings.Split(text, "\n")
	}
	env := envelopeOf(code, errw.String(), usage)
	res.Warnings = append(res.Warnings, env.Warnings...)
	res.Log = append(res.Log, env.lines...)
	printJSONLine(stdout, res)
	if code != 0 {
		env.Warnings = res.Warnings
		printJSONLine(stderr, env)
	}
	return code
}

// runCaptured runs args with os.Stdout and os.Stderr captured into out and errw; a panic is the
// command's failure (exit 1), said on errw, and the streams are put back either way.
func runCaptured(ctx context.Context, o op, out, errw io.Writer) (code int) {
	wo, we, restore, err := captureStd(out, errw)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	defer restore()
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintln(we, "sax-check failed:", r)
			code = 1
		}
	}()
	return execOp(ctx, o, wo, we)
}

// runOwnJSON runs a command that writes its own JSON (config, doctor, instructions): its stdout as
// it is, or, when it wrote none, a result; and on a failure stderr's text as one envelope.
func runOwnJSON(ctx context.Context, args, shown []string, notes []string, stdout, stderr io.Writer) int {
	var out, errw capWriter
	o, _ := lowerOp(args, defaultLowering) // config, doctor and instructions: their own entry points
	code := runCaptured(ctx, o, &out, &errw)
	text := strings.TrimSpace(out.String())
	usage := code == 2 && text == "" // as the command printed it, before a cut clears it
	if out.cut {
		code, text = cutResult(code, &errw), ""
	}
	env := envelopeOf(code, errw.String(), usage)
	env.Warnings = append(append([]string{}, notes...), env.Warnings...) // a note in the envelope: the command's own JSON has no place for it
	if code != 0 {
		withDiagnostics(&env, text)
		withFailedCheck(&env, text)
	}
	if json.Valid([]byte(text)) && text != "" {
		fmt.Fprintln(stdout, text)
	} else {
		res := result{OK: code == 0, Exit: code, Command: shownLine(cmpLine(shown, args)), Output: []string{}, Log: env.lines, Warnings: env.Warnings}
		if text != "" {
			res.Output = strings.Split(text, "\n")
		}
		if res.Log == nil {
			res.Log = []string{}
		}
		printJSONLine(stdout, res)
	}
	if code != 0 {
		printJSONLine(stderr, env)
	}
	return code
}

// withDiagnostics types a failed config command's envelope from the diagnostics it printed as
// JSON (stdout's {"diagnostics": [...]}): the first error's code, message, place and fix, never a
// warning's; the envelope is left as it is without one.
func withDiagnostics(env *envelope, stdoutText string) {
	var out struct {
		Diagnostics []configv2.Diagnostic `json:"diagnostics"`
	}
	if json.Unmarshal([]byte(stdoutText), &out) != nil {
		return
	}
	for _, d := range out.Diagnostics {
		if d.Level != configv2.Error {
			continue
		}
		env.Error.Type, env.Error.Code, env.Error.Message = "config", d.Code, d.Message
		env.Error.Path = d.File
		if d.Line > 0 {
			env.Error.Path = fmt.Sprintf("%s:%d", d.File, d.Line)
		}
		if d.Fix != "" {
			env.Error.Hints = append([]string{d.Fix}, env.Error.Hints...)
		}
		return
	}
}

// withFailedCheck types a failed doctor's envelope from the checks it printed as JSON (stdout's
// {"checks": [...]}): the first failed check's name and detail as the message, its fix as the
// first hint. The envelope is left as it is without one.
func withFailedCheck(env *envelope, stdoutText string) {
	var out struct {
		Checks []doctorCheck `json:"checks"`
	}
	if json.Unmarshal([]byte(stdoutText), &out) != nil {
		return
	}
	for _, c := range out.Checks {
		if c.Status != "fail" {
			continue
		}
		env.Error.Type, env.Error.Message = "env", c.Name+": "+c.Detail
		if slices.Contains([]string{"config", "config suite", "pick study", "pick guards"}, c.Name) {
			env.Error.Type = "config" // the config's own fault, not the environment's
		}
		if c.Fix != "" {
			env.Error.Hints = append([]string{c.Fix}, env.Error.Hints...)
		}
		return
	}
}

// runJSONError is --format json's answer to a command line refused before anything ran.
func runJSONError(err error, stdout, stderr io.Writer) int {
	env := envelopeOf(2, err.Error()+"\n", true)
	printJSONLine(stdout, result{Exit: 2, Output: []string{}, Log: []string{}, Warnings: []string{}})
	printJSONLine(stderr, env)
	return 2
}

// printJSONLine writes v as one line of JSON.
func printJSONLine(w io.Writer, v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	w.Write(b.Bytes())
}

// setNonInteractive makes every prompt in this process and its children an error naming its
// flag (cli.NonInteractiveEnv).
func setNonInteractive() { os.Setenv(cli.NonInteractiveEnv, "1") }

// runInstructionsCmd is sax-check instructions [topic] [--format json].
func runInstructionsCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sax-check instructions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	format := fs.String("format", "text", "text or json")
	var topic string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		topic, args = args[0], args[1:]
	}
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 || (*format != "text" && *format != "json") {
		fmt.Fprintln(stderr, "usage: sax help [topic|skill] [--format json]; topics: "+strings.Join(authoring.Topics, ", "))
		return 2
	}
	text := authoring.Index()
	var err error
	switch topic {
	case "":
	case "skill": // the whole sax-author skill, for an agent without it installed
		text, err = authoring.Skill()
	default:
		text, err = authoring.Text(topic)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if *format == "json" {
		printJSON(stdout, map[string]any{"schema_version": authoring.SchemaVersion, "topic": topic, "topics": authoring.Topics,
			"summaries": authoring.Summary, "text": text})
		return 0
	}
	fmt.Fprint(stdout, text)
	if !strings.HasSuffix(text, "\n") {
		fmt.Fprintln(stdout)
	}
	if topic != "" && topic != "skill" {
		fmt.Fprintf(stdout, "\n(describes %s; the topics: sax help %s)\n", authoring.SchemaVersion, strings.Join(authoring.Topics, "|"))
	}
	return 0
}

// cmpLine is the line as typed when there is one, else the arguments run.
func cmpLine(shown, args []string) []string {
	if shown != nil {
		return shown
	}
	return args
}
