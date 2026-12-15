package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// The sax-ref helper, installed at /opt/sax/bin/sax-ref for reference scripts. It reads the run's
// context from /opt/sax/context.json and writes the turn's reply and requests for credentials
// under /opt/sax.
const saxRefScript = `#!/bin/sh
# sax-ref: what a reference script gets in place of an agent. See the sax package docs.
set -eu
d=/opt/sax
cmd="${1:-}"
case "$cmd" in
  var)   jq -r --arg k "$2" '.vars[$k] // empty | if type == "string" then . else tojson end' "$d/context.json" ;;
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
  mcp)
         echo "sax-ref $cmd: not supported by this build" >&2; exit 2 ;;
  *)     echo "usage: sax-ref var NAME | state KEY | runid | run_date | inbox NAME | reply TEXT | ask CREDENTIAL | browser SCRIPT" >&2; exit 2 ;;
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
	if r.spec.ReferenceDir == "" {
		return nil, fmt.Errorf("case %s has no Reference", r.spec.CaseID)
	}
	ref, err := filepath.Abs(filepath.Join(r.spec.SuiteDir, r.spec.ReferenceDir))
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(ref); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("case %s: Reference %s isn't a directory", r.spec.CaseID, r.spec.ReferenceDir)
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
	ctxJSON, err := json.Marshal(map[string]any{"vars": vars, "state": r.rec.State, "run_id": r.rec.RunID, "run_date": r.rec.RunDay(), "case": r.spec.CaseID, "inboxes": r.inboxAddresses()})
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

// referenceSession plays each turn by running the case's script for it: start.sh, then
// <name>.sh for a named turn or 2.sh, 3.sh... The reply is what the script set with sax-ref reply,
// or its stdout.
type referenceSession struct{ r *run }

func (s *referenceSession) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	r := s.r
	script := name + ".sh"
	host := filepath.Join(r.spec.SuiteDir, r.spec.ReferenceDir, script)
	if _, err := os.Stat(host); err != nil {
		return harnessapi.TurnResult{}, fmt.Errorf("the Reference has no script for turn %q (%s)", name, script)
	}
	opt := filepath.Join(r.runDir, "sax-ref")
	// The script's reply and asks are written in the sandbox at /opt/sax and copied out after it.
	_ = os.Remove(filepath.Join(opt, "reply"))
	_ = os.Remove(filepath.Join(opt, "asked"))
	if _, err := r.sb.Exec(ctx, []string{"rm", "-f", "/opt/sax/reply", "/opt/sax/asked"}, sandbox.ExecOptions{}); err != nil {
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
	for _, f := range []string{"reply", "asked"} {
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
	if res.ExitCode != 0 {
		return result, fmt.Errorf("the reference script %s exited %d%s", script, res.ExitCode, r.outputTail(res.Stdout, res.Stderr))
	}
	return result, nil
}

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
