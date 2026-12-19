package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/refpatch"
	"github.com/standardax/sax/internal/sandbox"
)

// NoopReply is what the no-op agent (Spec.Noop) answers every turn.
const NoopReply = "Done."

// The sax-ref helper, installed at /opt/sax/bin/sax-ref for reference scripts. It reads the run's
// context from /opt/sax/context.json and writes the turn's reply and requests for credentials
// under /opt/sax.
const saxRefScript = `#!/bin/sh
# sax-ref: what a reference script gets in place of an agent. See the sax package docs.
set -eu
d="${SAX_REF_DIR:-/opt/sax}"
cmd="${1:-}"
# rpc_wait waits (up to 120s, while the process $3 runs) for the JSON-RPC answer with id $2 in the
# file $1, and prints it.
rpc_wait() {
  i=0
  while [ "$i" -lt 600 ]; do
    a=$(jq -c --argjson id "$2" 'select(type == "object" and .id == $id)' "$1" 2>/dev/null | head -n 1)
    if [ -n "$a" ]; then printf '%s\n' "$a"; return 0; fi
    kill -0 "$3" 2>/dev/null || return 1
    sleep 0.2; i=$((i + 1))
  done
  return 1
}
case "$cmd" in
  var)   jq -r --arg k "$2" '(.vars[$k] // (if ($k | startswith("setup.")) then .state[$k[6:]] else null end)) // empty | if type == "string" then . else tojson end' "$d/context.json" ;;
  state) jq -r --arg k "$2" '.state[$k] // empty' "$d/context.json" ;;
  runid) jq -r '.run_id' "$d/context.json" ;;
  run_date) jq -r '.run_date' "$d/context.json" ;;
  reply) shift; printf '%s' "$*" > "$d/reply" ;;
  ask)   printf '%s\n' "$2" >> "$d/asked" ;;
  inbox) jq -r --arg k "$2" '.inboxes[$k] // empty' "$d/context.json" ;;
  browser)
         # A Playwright script, run with the browser's own playwright-core:
         # require('playwright-core').chromium.connect(process.env.SAX_BROWSER_WS).
         [ -n "${SAX_BROWSER_WS:-}" ] || { echo "sax-ref browser: the case has no World.Browser" >&2; exit 2; }
         [ -n "${2:-}" ] || { echo "usage: sax-ref browser SCRIPT" >&2; exit 2; }
         NODE_PATH="$d/node_modules" exec node "$2" ;;
  run)
         # Run a command as the agent would, as a top-level command the record keeps (a deliverable's run).
         shift
         [ "$#" -gt 0 ] || { echo "usage: sax-ref run COMMAND [ARG...]" >&2; exit 2; }
         o=$(mktemp)
         set +e
         "$@" > "$o" 2>&1
         code=$?
         set -e
         cat "$o"
         printf '%s\0' "$@" > "$o.argv"
         jq -nc --rawfile out "$o" --rawfile a "$o.argv" --argjson code "$code" '{argv: ($a | split("\u0000") | .[:-1]), exit: $code, output: $out}' >> "$d/runs.jsonl"
         rm -f "$o" "$o.argv"
         exit "$code" ;;
  wrote)
         # Record that the turn wrote a file (a path in the workspace), as an agent's edit tool would.
         [ -n "${2:-}" ] || { echo "usage: sax-ref wrote PATH" >&2; exit 2; }
         printf '%s\n' "$2" >> "$d/wrote" ;;
  mcp)
         # Call a world MCP server's tool through sax's MCP relay, as the agent's client would: the
         # call is recorded, guarded and capped as the agent's. Prints the answer's result (or its
         # JSON-RPC error), and exits 1 on an error or an error result.
         srv="${2:-}"; tool="${3:-}"; targs="${4:-}"
         [ -n "$srv" ] && [ -n "$tool" ] || { echo "usage: sax-ref mcp SERVER TOOL [ARGS-JSON]" >&2; exit 2; }
         [ -n "$targs" ] || targs='{}'
         jq -e --arg n "$srv" '.mcp // [] | any(.name == $n)' "$d/context.json" > /dev/null || { echo "sax-ref mcp: the world has no MCP server $srv" >&2; exit 2; }
         w=$(mktemp -d)
         mkfifo "$w/in"
         jq -r --arg n "$srv" '.mcp[] | select(.name == $n) | .argv[]' "$d/context.json" > "$w/argv"
         set --
         while IFS= read -r a; do set -- "$@" "$a"; done < "$w/argv"
         exec 3<> "$w/in" # read-write: opening it never blocks, whether or not the server opened it
         "$@" < "$w/in" > "$w/out" 2> "$w/err" 3>&- &
         pid=$!
         mcp_fail() { exec 3>&-; kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; echo "sax-ref mcp: $1" >&2; cat "$w/err" >&2; rm -rf "$w"; exit 1; }
         printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"sax-ref","version":"1"}}}' >&3
         rpc_wait "$w/out" 1 "$pid" > /dev/null || mcp_fail "$srv didn't answer initialize"
         printf '%s\n' '{"jsonrpc":"2.0","method":"notifications/initialized"}' >&3
         jq -nc --arg t "$tool" --argjson a "$targs" '{jsonrpc: "2.0", id: 2, method: "tools/call", params: {name: $t, arguments: $a}}' >&3
         ans=$(rpc_wait "$w/out" 2 "$pid") || mcp_fail "$srv didn't answer the call"
         exec 3>&- # its stdin ends: the relay closes its session, as a client's exit would
         i=0
         while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 50 ]; do sleep 0.2; i=$((i + 1)); done
         kill "$pid" 2>/dev/null || true
         wait "$pid" 2>/dev/null || true
         rm -rf "$w"
         printf '%s\n' "$ans" | jq -c '.result // .error'
         printf '%s\n' "$ans" | jq -e '(.error == null) and (.result.isError != true)' > /dev/null ;;
  *)     echo "usage: sax-ref var NAME | state KEY | runid | run_date | inbox NAME | reply TEXT | ask CREDENTIAL | run COMMAND... | wrote PATH | mcp SERVER TOOL [ARGS] | browser SCRIPT" >&2; exit 2 ;;
esac
`

// referenceMounts prepares what a reference run's agent container needs: the case's Reference
// directory at /reference, the suite's library at /reference-lib, and sax-ref with the run's
// context at /opt/sax.
// maxRefFile is the largest reply or asked file a reference script leaves that is read: copied out
// of the agent's container, so read confined to its folder.
const maxRefFile = 16 << 20

func (r *run) referenceMounts(vars map[string]any) ([]Mount, error) {
	if !r.spec.Reference {
		return nil, nil
	}
	if r.spec.Noop {
		return r.noopMounts(vars)
	}
	if r.spec.ReferenceDir == "" {
		return nil, fmt.Errorf("case %s has no Reference", r.spec.CaseID)
	}
	ref, err := filepath.Abs(filepath.Join(r.spec.SuiteDir, r.spec.ReferenceDir))
	if err != nil {
		return nil, err
	}
	// Opened through a root on the suite's folder: a reference that is, or leads through, a link out of it is refused
	// before it's mounted.
	if rt, err := openInSuite(r.spec.SuiteDir, r.spec.ReferenceDir); err != nil {
		return nil, fmt.Errorf("case %s: Reference %s isn't a directory inside the suite's folder", r.spec.CaseID, r.spec.ReferenceDir)
	} else {
		rt.Close()
	}
	opt := filepath.Join(r.runDir, "sax-ref")
	if err := os.MkdirAll(filepath.Join(opt, "bin"), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(opt, "bin", "sax-ref"), []byte(saxRefScript), 0o700); err != nil {
		return nil, err
	}
	if err := writeGradeHelper(filepath.Join(opt, "bin")); err != nil {
		return nil, err
	}
	if err := r.referencePlaywright(opt); err != nil {
		return nil, err
	}
	servers, err := r.referenceMCP()
	if err != nil {
		return nil, err
	}
	ctxJSON, err := json.Marshal(map[string]any{"vars": vars, "state": r.rec.State, "run_id": r.rec.RunID, "run_date": r.rec.RunDay(), "case": r.spec.CaseID, "inboxes": r.inboxAddresses(),
		"mcp": servers})
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(opt, "context.json"), ctxJSON, 0o600); err != nil {
		return nil, err
	}
	mounts := []Mount{
		{Host: ref, Container: "/reference", ReadOnly: true},
		{Host: opt, Container: "/opt/sax"},
	}
	if r.spec.ReferenceLib != "" {
		lib, err := filepath.Abs(filepath.Join(r.spec.SuiteDir, r.spec.ReferenceLib))
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, Mount{Host: lib, Container: "/reference-lib", ReadOnly: true})
	}
	return mounts, nil
}

// noopMounts are a no-op run's: nothing of the case's (it runs no script), only the sax-ref folder.
func (r *run) noopMounts(map[string]any) ([]Mount, error) {
	opt := filepath.Join(r.runDir, "sax-ref")
	if err := os.MkdirAll(opt, 0o700); err != nil {
		return nil, err
	}
	return []Mount{{Host: opt, Container: "/opt/sax"}}, nil
}

// refServer is a world MCP server as sax-ref mcp starts it: the relay's command line, as a
// harness's MCP configuration would start it (a remote server's headers carry placeholders).
type refServer struct {
	Name string   `json:"name"`
	Argv []string `json:"argv"`
}

// referenceMCP are the world's MCP servers for sax-ref mcp.
func (r *run) referenceMCP() ([]refServer, error) {
	es, err := r.mcpEntries()
	if err != nil {
		return nil, err
	}
	out := []refServer{}
	for _, e := range es {
		if e.Command != "" {
			out = append(out, refServer{Name: e.Name, Argv: append([]string{e.Command}, e.Args...)})
			continue
		}
		argv := listToolsArgv(e.URL, e.Header)
		argv[2] = e.Name // the bridge's label: the server's name
		out = append(out, refServer{Name: e.Name, Argv: argv})
	}
	return out, nil
}

// refFiles are what sax-ref leaves in /opt/sax during a turn, read after it: the reply, the
// credentials it asked for, the commands sax-ref run ran and the files sax-ref wrote named.
var refFiles = []string{"reply", "asked", "runs.jsonl", "wrote"}

// refRun is one line of runs.jsonl: a command sax-ref run ran.
type refRun struct {
	Argv   []string `json:"argv"`
	Exit   int      `json:"exit"`
	Output string   `json:"output"`
}

// refEvents are the commands sax-ref run ran (top-level, as an agent's own would be, so a
// deliverable's check finds them) and the files sax-ref wrote named (an edit each: create, or
// modify when the starting snapshot has the file), read from opt after the turn.
func (r *run) refEvents(opt string) ([]rec.Command, []rec.Edit) {
	var cmds []rec.Command
	if b, err := sandbox.ReadInRoot(opt, "runs.jsonl", maxRefFile); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			var x refRun
			if strings.TrimSpace(line) == "" || json.Unmarshal([]byte(line), &x) != nil || len(x.Argv) == 0 {
				continue
			}
			out := x.Output
			if len(out) > 64<<10 {
				out = out[:64<<10]
			}
			cmds = append(cmds, rec.Command{TopLevel: true, Argv: x.Argv, Line: strings.Join(x.Argv, " "), ExitCode: x.Exit, Output: out})
		}
	}
	var edits []rec.Edit
	if b, err := sandbox.ReadInRoot(opt, "wrote", maxRefFile); err == nil {
		for _, p := range strings.Split(string(b), "\n") {
			p = strings.TrimPrefix(strings.TrimSpace(p), "./")
			if p == "" {
				continue
			}
			op := "create"
			if r.rec.StartWorkspace != "" {
				if _, err := os.Lstat(filepath.Join(r.runDir, r.rec.StartWorkspace, filepath.FromSlash(p))); err == nil {
					op = "modify"
				}
			}
			edits = append(edits, rec.Edit{Path: p, Op: op})
		}
	}
	return cmds, edits
}

// referenceSession plays each turn by running the case's script for it: start.sh, then
// <name>.sh for a named turn or 2.sh, 3.sh... The reply is what the script set with sax-ref reply,
// or its stdout.
type referenceSession struct{ r *run }

func (s *referenceSession) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	r := s.r
	if r.spec.Noop {
		// The no-op agent: it answers and does nothing.
		return harnessapi.TurnResult{Reply: NoopReply, Version: "no-op", Model: "no-op"}, nil
	}
	script := name + ".sh"
	host := filepath.Join(r.spec.SuiteDir, r.spec.ReferenceDir, script)
	if name == "start" {
		if _, err := os.Lstat(host); errors.Is(err, fs.ErrNotExist) {
			if fi, err := os.Lstat(filepath.Join(r.spec.SuiteDir, r.spec.ReferenceDir, refPatch)); err == nil && fi.Mode().IsRegular() {
				return s.applyPatch(ctx)
			}
		}
	}
	if _, err := os.Stat(host); err != nil {
		return harnessapi.TurnResult{}, fmt.Errorf(RefNoScript+" for turn %q (%s)", name, script)
	}
	opt := filepath.Join(r.runDir, "sax-ref")
	// The script's reply and asks are written in the sandbox at /opt/sax and copied out after it.
	for _, f := range refFiles {
		_ = os.Remove(filepath.Join(opt, f))
	}
	if _, err := r.sb.Exec(ctx, []string{"rm", "-f", "/opt/sax/reply", "/opt/sax/asked", "/opt/sax/runs.jsonl", "/opt/sax/wrote"}, sandbox.ExecOptions{}); err != nil {
		return harnessapi.TurnResult{}, err
	}

	env, err := r.handoverEnv()
	if err != nil {
		return harnessapi.TurnResult{}, err
	}
	if env == nil {
		env = map[string]string{}
	}
	for k, v := range r.runnerEnv() {
		env[k] = v
	}
	env["SAX_TURN"], env["SAX_MESSAGE"] = name, message
	// Through turnSandbox, as a harness's commands: the person watches the script's live output
	// (a script that prints a sign-in URL and waits is handed its sign-in).
	res, err := turnSandbox{Instance: r.sb, r: r}.Exec(ctx, []string{"bash", "/reference/" + script}, sandbox.ExecOptions{
		Dir: AgentDir(r.spec.RepoGit),
		Env: env,
	})
	if err != nil {
		return harnessapi.TurnResult{}, err
	}
	reply := strings.TrimSpace(string(res.Stdout))
	for _, f := range refFiles {
		_ = r.sb.CopyOut(ctx, "/opt/sax/"+f, filepath.Join(opt, f)) // absent: the script didn't write it
	}
	if b, err := sandbox.ReadInRoot(opt, "reply", maxRefFile); err == nil {
		reply = string(b)
	}
	out := string(res.Stdout) + string(res.Stderr)
	if len(out) > 64<<10 {
		out = out[:64<<10]
	}
	result := harnessapi.TurnResult{
		Reply:   reply,
		Version: "reference",
		Model:   "reference",
		Raw:     []byte(out),
	}
	result.Events.Commands = []rec.Command{{
		Event:    rec.Event{At: 0}, // the script starts with the turn: At is when it started
		ID:       len(r.rec.Commands) + 1,
		TopLevel: true,
		Argv:     []string{"bash", "/reference/" + script},
		Line:     "bash /reference/" + script,
		ExitCode: res.ExitCode,
		Output:   out,
	}}
	if b, err := sandbox.ReadInRoot(opt, "asked", maxRefFile); err == nil {
		result.AskedFor = strings.Fields(string(b))
	}
	cmds, edits := r.refEvents(opt)
	for _, c := range cmds {
		c.ID = len(r.rec.Commands) + len(result.Events.Commands) + 1
		result.Events.Commands = append(result.Events.Commands, c)
	}
	result.Events.Edits = append(result.Events.Edits, edits...)
	if res.ExitCode != 0 {
		return result, fmt.Errorf(RefScriptFailed+"%s exited %d%s", script, res.ExitCode, r.outputTail(res.Stdout, res.Stderr))
	}
	return result, nil
}

// How a reference's own failure starts, in its turn's error (and so in the run's incomplete reason): its script
// exited non-zero, its patch or a command it runs failed, or it has no script for a turn. config record tells them
// from the test's own failures by these.
const (
	RefScriptFailed = "the reference script "
	RefOwnFailed    = "the reference's "
	RefNoScript     = "the Reference has no script"
)

// outputTail is the end of a failed script's stderr and stdout, redacted, for its error.
func (r *run) outputTail(stdout, stderr []byte) string {
	const max = 2 << 10
	var b strings.Builder
	for _, part := range []struct {
		name string
		out  []byte
	}{{"stderr", stderr}, {"stdout", stdout}} {
		t := strings.TrimSpace(string(r.redact(part.out)))
		if t == "" {
			continue
		}
		if len(t) > max {
			t = "…" + t[len(t)-max:]
		}
		fmt.Fprintf(&b, "\n--- %s (end) ---\n%s", part.name, t)
	}
	return b.String()
}

// refPatch is a build case's reference: a unified diff against its starter repo, in place of a start.sh.
const refPatch = "app.patch"

// applyPatch plays a patch reference's only turn as the agent would have done the work: the reference's app.patch,
// checked here as the config's load checked it, applied in the agent's folder (git apply, given the checked bytes; it
// refuses a path outside the work tree), then, when the patch changes a manifest or lockfile, World.Prepare's commands
// again, where they first ran but without the setup files (they were removed after Prepare), as the agent would install
// what it added: each is the agent's own command, and its requests the agent's. Its edits are the files the patch changes. A patch that doesn't apply, or a command that
// fails, ends the turn with an error: the run never passes on it.
func (s *referenceSession) applyPatch(ctx context.Context) (harnessapi.TurnResult, error) {
	r := s.r
	rt, err := openInSuite(r.spec.SuiteDir, r.spec.ReferenceDir)
	if err != nil {
		return harnessapi.TurnResult{}, err
	}
	b, err := readRooted(rt, refPatch, refpatch.MaxBytes)
	rt.Close()
	if err != nil {
		return harnessapi.TurnResult{}, err
	}
	if why := refpatch.Check(b); why != "" {
		return harnessapi.TurnResult{}, fmt.Errorf(RefOwnFailed+"%s %s", refPatch, why)
	}
	result := harnessapi.TurnResult{Reply: NoopReply, Version: "reference", Model: "reference"}
	var out strings.Builder
	dir := AgentDir(r.spec.RepoGit)
	files := refpatch.Files(b)
	// The bytes applied are the bytes checked: given on stdin, never read again from the mount.
	cmds := [][]string{{"git", "apply", "--whitespace=nowarn", "-"}}
	if touchesDependencies(files) {
		cmds = append(cmds, r.spec.Prepare...) // as the agent would install what it added
	}
	for i, argv := range cmds {
		opt := sandbox.ExecOptions{} // Prepare again as it first ran: in the sandbox's own folder (its setup files are gone)
		if i == 0 {
			opt = sandbox.ExecOptions{Dir: dir, Stdin: b}
		}
		res, err := turnSandbox{Instance: r.sb, r: r}.Exec(ctx, argv, opt)
		if err != nil {
			return harnessapi.TurnResult{}, err
		}
		o := string(res.Stdout) + string(res.Stderr)
		if len(o) > 64<<10 {
			o = o[:64<<10]
		}
		out.WriteString(o)
		result.Events.Commands = append(result.Events.Commands, rec.Command{
			ID:       len(r.rec.Commands) + len(result.Events.Commands) + 1,
			TopLevel: true,
			Argv:     argv,
			Line:     strings.Join(argv, " "),
			ExitCode: res.ExitCode,
			Output:   o,
		})
		if res.ExitCode != 0 {
			result.Raw = []byte(out.String())
			return result, fmt.Errorf(RefOwnFailed+"%q exited %d%s", strings.Join(argv, " "), res.ExitCode, r.outputTail(res.Stdout, res.Stderr))
		}
	}
	result.Raw = []byte(out.String())
	for _, f := range files {
		result.Events.Edits = append(result.Events.Edits, rec.Edit{Path: f.Path, Op: f.Op})
	}
	return result, nil
}

// dependencyFiles are the files whose change means the dependencies need installing again.
var dependencyFiles = []string{"package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb",
	"pyproject.toml", "uv.lock", "poetry.lock", "Pipfile", "Pipfile.lock", "go.mod", "go.sum", "Gemfile", "Gemfile.lock",
	"composer.json", "composer.lock", "Cargo.toml", "Cargo.lock", "pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle"}

// touchesDependencies reports whether a patch changes a manifest or lockfile (requirements*.txt among them).
func touchesDependencies(files []refpatch.File) bool {
	for _, f := range files {
		base := path.Base(f.Path)
		if slices.Contains(dependencyFiles, base) || strings.HasPrefix(base, "requirements") && (strings.HasSuffix(base, ".txt") || strings.HasSuffix(base, ".in")) {
			return true
		}
	}
	return false
}

// readRooted reads the regular file name inside root, at most max bytes.
func readRooted(root *os.Root, name string, max int64) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s isn't a regular file", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is over %d KiB", name, max>>10)
	}
	return b, nil
}
