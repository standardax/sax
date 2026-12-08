package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/standin"
)

// saxBin is where sax-grade (and, in reference runs, sax-ref) is, first on PATH for grading
// commands, offline Exec and reference scripts; saxPath is that over the images' own PATH.
const (
	saxBin  = "/opt/sax/bin"
	saxPath = saxBin + ":" + defaultPath
)

// defaultPath is the images' PATH (Debian's).
const defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// withSaxBin is path (the images' own when "") with saxBin first, once.
func withSaxBin(path string) string {
	if path == "" {
		path = defaultPath
	}
	if path == saxBin || strings.HasPrefix(path, saxBin+":") {
		return path
	}
	return saxBin + ":" + path
}

// saxCheckScript is the grading helper, at /opt/sax/bin/sax-grade for Grade and offline Exec (and
// at /opt/sax/bin/sax-check, its old name, which suites' Grade scripts call): it appends one JSON
// line to $SAX_CHECKS, after a marker line (checkMarker) written first of all, so a call that
// writes no check (bad arguments, a failed jq, a full disk) leaves the marker unanswered and the
// checks unread (parseChecks). It takes nothing of the agent's: its tools by absolute path, PATH
// fixed, no loader variables or IFS, and HOME a folder that doesn't exist (jq reads $HOME/.jq,
// which the agent writes).
const saxCheckScript = `#!/bin/sh
# sax-grade NAME ok|fail [DETAIL]: report a named check (a JSON line in $SAX_CHECKS).
set -eu
PATH=` + sandbox.SystemPath + `
HOME=/nonexistent
export PATH HOME
unset LD_PRELOAD LD_LIBRARY_PATH LD_AUDIT JQ_LIBRARY_PATH IFS
me=${0##*/}
if [ -n "${SAX_CHECKS:-}" ]; then printf '%s\n' '` + checkMarker + `' >> "$SAX_CHECKS"; fi
if [ $# -lt 2 ] || [ -z "$1" ]; then
  echo "usage: $me NAME ok|fail [DETAIL] (NAME not empty)" >&2; exit 2
fi
name=$1; status=$2; shift 2
case "$status" in
  ok) ok=true ;;
  fail) ok=false ;;
  *) echo "$me: the status is ok or fail, not $status" >&2; exit 2 ;;
esac
: "${SAX_CHECKS:?$me: SAX_CHECKS is not set}"
/usr/bin/jq -Mcn --arg c "$name" --argjson ok "$ok" --arg d "$*" '{check: $c, ok: $ok, detail: $d}' >> "$SAX_CHECKS"
`

// checkMarker is the line sax-grade writes before its check: one with no check line after it
// is a call that failed.
const checkMarker = "#sax-grade"

// gradeHelperNames are the grading helper's names in /opt/sax/bin: sax-grade, and sax-check, the
// name it had before (sax-check is also sax's vendor-check command), kept for Grade scripts.
var gradeHelperNames = []string{"sax-grade", "sax-check"}

// writeGradeHelper writes the grading helper into bin under each of its names.
func writeGradeHelper(bin string) error {
	for _, n := range gradeHelperNames {
		if err := os.WriteFile(filepath.Join(bin, n), []byte(saxCheckScript), 0o700); err != nil {
			return err
		}
	}
	return nil
}

// maxChecksFile is the largest SAX_CHECKS file offline Exec reads.
const maxChecksFile = 16 << 20

// parseChecks reads a SAX_CHECKS file: one {"check", "ok", "detail"} JSON object per line.
// Lines that aren't one, or have no check name, are skipped. A sax-grade marker (checkMarker) no check
// line answers makes the checks unread: a call that failed wrote none.
func parseChecks(b []byte) (out []rec.Check, unread string) {
	pending := 0 // sax-grade calls whose check hasn't come (each check line answers one)
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == checkMarker {
			pending++
			continue
		}
		if line == "" {
			continue
		}
		var ch rec.Check
		if json.Unmarshal([]byte(line), &ch) == nil && ch.Name != "" {
			out = append(out, ch)
			pending = max(pending-1, 0)
		}
	}
	if pending > 0 {
		unread = fmt.Sprintf("%d sax-grade call(s) wrote no check (bad arguments, or the helper failed)", pending)
	}
	return out, unread
}

// TemplateContext is what World.Env's values (and, in sax, wordings) are rendered with: the run
// ID, Reset's state, the wording's Vars and the inboxes' addresses. A struct, so later builds can
// add what services and files need without changing the callbacks that take it.
type TemplateContext struct {
	RunID string
	State map[string]string
	Vars  map[string]any
	// Inboxes are World.Inboxes' addresses by name.
	Inboxes map[string]string
	// Services are World.Services' addresses on the run's network by name (ServiceAddrs).
	Services map[string]string
}

// ExecSpec is one command for offline Exec or Grade: its argv, Env (over the credentials'
// variables, under the runner's own), Stdin, working directory ("" for the agent's), timeout (0
// for none), and the credentials whose agent variables it gets (fresh placeholders with
// FreshPlaceholders).
type ExecSpec struct {
	Argv              []string
	Env               map[string]string
	Stdin             string
	Dir               string
	Timeout           time.Duration
	Creds             []string
	FreshPlaceholders bool
}

// ExecResult is an offline Exec's outcome: the command's, its sax-check checks, and, for the
// run's notes, Note: why it couldn't run (exit -1), or the files its copy of the snapshots left
// out (copyDir).
type ExecResult struct {
	ExitCode       int
	Stdout, Stderr string
	Checks         []rec.Check
	Note           string
	// ChecksUnread is why the checks file couldn't be read, when it was there (or may have been)
	// and the read failed: no checks read then isn't "no check failed".
	ChecksUnread string
}

// Mount is a host directory in a container.
type Mount struct {
	Host, Container string
	ReadOnly        bool
}

// OfflineSpec is one offline command (sandbox.OfflineSpec): a fresh container with no network.
type OfflineSpec struct {
	Image     string
	Workspace string // host directory mounted at /work: a copy the caller owns and may lose
	Home      string // host directory mounted at /home/agent, the same
	Mounts    []Mount
	Dir       string
	Env       map[string]string
	Stdin     []byte
	Argv      []string
	Timeout   time.Duration
	User      string // the image's user to run as ("" for agent)
	Resources sandbox.Resources
}

// ExecOutput is a command's output and exit code.
type ExecOutput struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Launcher stands in for Docker, for tests. A nil Launcher, or a nil func in one, uses Docker.
type Launcher struct {
	// Start replaces starting the sandbox and the harness: no proxy is built (the stand-in gets
	// its config and may run one itself), Prepare doesn't run, the starting workspace isn't
	// copied and nothing is snapshotted.
	Start func(ctx context.Context, l Launch) (Started, error)
	// Sidecars, if set, replaces starting the run's sidecars (with Start set and Sidecars nil, a
	// run that needs sidecars fails).
	Sidecars func(ctx context.Context, cs []sandbox.Sidecar) (sandbox.Sidecars, error)
	// Offline replaces running an offline Exec's container.
	Offline func(ctx context.Context, spec OfflineSpec) (ExecOutput, error)
	// ToolModel, if set, replaces the chat harness's model API (provider and model as the run's
	// model names them).
	ToolModel func(provider, model string) (llm.ToolModel, error)
}

func (l *Launcher) offline(ctx context.Context, backend string, spec OfflineSpec) (ExecOutput, error) {
	if l != nil && l.Offline != nil {
		return l.Offline(ctx, spec)
	}
	b, err := sandbox.Lookup(backend)
	if err != nil {
		return ExecOutput{}, err
	}
	if !b.Capabilities().OfflineExec {
		return ExecOutput{}, fmt.Errorf("the %s sandbox backend can't run commands offline", b.Name())
	}
	mounts := make([]sandbox.Mount, 0, len(spec.Mounts))
	for _, m := range spec.Mounts {
		mounts = append(mounts, sandbox.Mount(m))
	}
	res, err := b.RunOffline(ctx, sandbox.OfflineSpec{
		Image: spec.Image, Workspace: spec.Workspace, Home: spec.Home, Mounts: mounts, Dir: spec.Dir,
		Env: spec.Env, Stdin: spec.Stdin, Argv: spec.Argv, Timeout: spec.Timeout, User: spec.User,
		Resources: spec.Resources,
	})
	return ExecOutput{Stdout: res.Stdout, Stderr: res.Stderr, ExitCode: res.ExitCode}, err
}

// OfflineConfig is what offline Exec needs of a run, in a live run and a saved one (sax judge)
// alike.
type OfflineConfig struct {
	RunDir  string
	Record  *rec.Record // its RunID, Workspace and Home snapshots
	CaseID  string
	Image   string
	WorkDir string // the agent's working directory (AgentDir)
	// SuiteDir, Grading and ReferenceLib give the read-only mounts (gradingDirs).
	SuiteDir, Grading, ReferenceLib string
	// Credentials are the world's: World.Env can't set their agent variables.
	Credentials []CredentialSpec
	// RenderEnv renders World.Env.
	RenderEnv func(TemplateContext) (map[string]string, error)
	// CredEnv gives a credential's agent variables: placeholders (fresh ones when asked), and a
	// Signing credential's real values.
	CredEnv func(name string, fresh bool) (map[string]string, error)
	// Sandbox is the sandbox backend that runs the commands ("" for docker).
	Sandbox string
	// Resources cap each command's container (zero fields: the defaults).
	Resources sandbox.Resources
	Launcher  *Launcher
	// Services are the world's, for World.Env's {{service}} (services.go).
	Services []ServiceSpec
}

// Offline runs Record.Exec for one run's record: each command in a fresh --network none container
// on copies of the snapshots. Results are cached by a hash of everything the command runs with,
// so Check reaching one twice runs it once.
type Offline struct {
	ctx   context.Context
	cfg   OfflineConfig
	mu    sync.Mutex
	cache map[string]ExecResult
}

// NewOffline is offline Exec for a run.
func NewOffline(ctx context.Context, cfg OfflineConfig) *Offline {
	return &Offline{ctx: ctx, cfg: cfg, cache: map[string]ExecResult{}}
}

// Exec runs one command offline. A command that can't run (no snapshot, no image, an environment
// it may not set) exits -1, with Stderr and Note saying why.
func (o *Offline) Exec(s ExecSpec) ExecResult {
	line := strings.Join(s.Argv, " ")
	fail := func(format string, args ...any) ExecResult {
		msg := fmt.Sprintf(format, args...)
		return ExecResult{ExitCode: -1, Stderr: "sax: " + msg, Note: "Exec `" + line + "`: " + msg}
	}
	if len(s.Argv) == 0 {
		return fail("no command")
	}
	if o.cfg.Record.Workspace == "" {
		return fail("the run has no workspace snapshot to run in")
	}
	if o.cfg.Image == "" {
		return fail("no image to run in")
	}
	env, err := o.execEnv(s)
	if err != nil {
		return fail("%v", err)
	}
	// The key is a hash of everything the command runs with, the resolved environment included
	// (placeholders, fresh ones, a Signing credential's real values), so it never holds a value in
	// clear and a call whose environment differs runs again.
	key, err := execKey(o.cfg.Image, s.Argv, env, s)
	if err != nil {
		return fail("%v", err)
	}
	o.mu.Lock()
	res, ok := o.cache[key]
	o.mu.Unlock()
	if ok {
		return res
	}

	tmp, err := os.MkdirTemp(o.cfg.RunDir, ".exec-")
	if err != nil {
		return fail("%v", err)
	}
	defer os.RemoveAll(tmp)
	work, home := filepath.Join(tmp, "work"), filepath.Join(tmp, "home")
	skipped, err := copyDir(filepath.Join(o.cfg.RunDir, o.cfg.Record.Workspace), work)
	if err != nil {
		return fail("copying the workspace snapshot: %v", err)
	}
	if o.cfg.Record.Home != "" {
		n, err := copyDir(filepath.Join(o.cfg.RunDir, o.cfg.Record.Home), home)
		if err != nil {
			return fail("copying the home snapshot: %v", err)
		}
		skipped += n
	} else if err := os.MkdirAll(home, 0o700); err != nil {
		return fail("%v", err)
	}
	bin, out := filepath.Join(tmp, "bin"), filepath.Join(tmp, "out")
	for _, d := range []string{bin, out} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fail("%v", err)
		}
	}
	if err := writeGradeHelper(bin); err != nil {
		return fail("%v", err)
	}
	mounts := []Mount{
		{Host: bin, Container: "/opt/sax/bin", ReadOnly: true},
		{Host: out, Container: "/opt/sax/out"},
	}
	ro, err := gradingDirs(o.cfg.SuiteDir, o.cfg.Grading, o.cfg.ReferenceLib)
	if err != nil {
		return fail("%v", err)
	}
	mounts = append(mounts, ro...)

	dir := s.Dir
	if dir == "" {
		dir = o.cfg.WorkDir
	}
	var stdin []byte
	if s.Stdin != "" {
		stdin = []byte(s.Stdin)
	}
	r, err := o.cfg.Launcher.offline(o.ctx, o.cfg.Sandbox, OfflineSpec{
		Image: o.cfg.Image, Workspace: work, Home: home, Mounts: mounts, Dir: dir,
		Env: env, Stdin: stdin, Argv: s.Argv, Timeout: s.Timeout, Resources: o.cfg.Resources,
	})
	if err != nil {
		return fail("%v", err)
	}
	res = ExecResult{ExitCode: r.ExitCode, Stdout: string(r.Stdout), Stderr: string(r.Stderr)}
	if skipped > 0 {
		res.Note = "Exec `" + line + "`: " + skippedNote(skipped, "its copy of the snapshots")
	}
	if res.ExitCode != 0 && len(o.cfg.Record.Omitted) > 0 {
		n := "Exec `" + line + "`: " + omittedNote(o.cfg.Record.Omitted)
		if res.Note != "" {
			n = res.Note + "; " + n
		}
		res.Note = n
	}
	readOfflineChecks(&res, out, line)
	o.mu.Lock()
	o.cache[key] = res
	o.mu.Unlock()
	return res
}

// readOfflineChecks reads an offline command's checks into res: written by commands in the
// container, so read confined to the folder, a regular file only. One there but unreadable, or
// with a sax-grade call that wrote no check, is unread and noted (line names the command).
func readOfflineChecks(res *ExecResult, out, line string) {
	b, err := sandbox.ReadInRoot(out, "checks.jsonl", maxChecksFile)
	var unread string
	switch {
	case err == nil:
		res.Checks, unread = parseChecks(b)
	case !errors.Is(err, fs.ErrNotExist):
		unread = err.Error()
	}
	if unread == "" {
		return
	}
	res.ChecksUnread = unread
	n := "Exec `" + line + "`: its checks couldn't be read (" + unread + ")"
	if res.Note != "" {
		n = res.Note + "; " + n
	}
	res.Note = n
}

// offlineFixed are the variables the runner sets last in offline Exec, over everything else.
func (o *Offline) offlineFixed() map[string]string {
	env := map[string]string{
		"SAX_RUN_ID":         o.cfg.Record.RunID,
		"SAX_CASE":           o.cfg.CaseID,
		"HOME":               "/home/agent",
		"NODE_USE_ENV_PROXY": "1", // as in the sandbox, though there's no network here
		"SAX_CHECKS":         "/opt/sax/out/checks.jsonl",
	}
	maps.Copy(env, gradingGitConfig)
	return env
}

// gradingGitConfig is git's command-line configuration in a grading command's environment (Grade's
// and offline Exec's), over the repository's own: a git command grading runs (git status, a
// commit) doesn't run hooks or an fsmonitor the agent configured in /work/.git/config or its
// ~/.gitconfig, which would run the agent's code with SAX_CHECKS set. It covers only these two:
// git's filters, diff drivers and textconv, named by the repository's own configuration, still run
// (docs/guarantees.md, "Not covered"). World.Env and Env can't set GIT_CONFIG_* (envOwned).
var gradingGitConfig = map[string]string{
	"GIT_CONFIG_COUNT":   "2",
	"GIT_CONFIG_KEY_0":   "core.hooksPath",
	"GIT_CONFIG_VALUE_0": "/dev/null",
	"GIT_CONFIG_KEY_1":   "core.fsmonitor",
	"GIT_CONFIG_VALUE_1": "false",
}

// envOwned says why the runner, not World.Env, sets a variable in the sandbox and in offline
// Exec alike: the harness's key, SAX_ variables, HOME, Node's proxy switch, the proxy variables,
// or one of creds' agent variables. "" when World.Env may set it.
func envOwned(name string, creds []CredentialSpec) string {
	switch {
	case slices.Contains(harnessapi.KeyVars(), name): // OPENAI_API_KEY too: the openai provider's
		return "it carries the harness's placeholder key"
	case name == "HOME":
		return "the agent's home is /home/agent, where the run's home is mounted"
	case slices.Contains(harnessapi.StateVars(), name):
		return "it would move a harness's configuration out of the run's home, where the runner writes it"
	case name == "NODE_USE_ENV_PROXY":
		return "the sandbox makes Node's fetch use its proxy"
	case name == "NODE_OPTIONS":
		return "the images' NODE_OPTIONS loads the preload that routes every Node HTTP client through the proxy"
	case strings.HasPrefix(name, "SAX_"):
		return "SAX_ variables are the runner's"
	case name == "GIT_CONFIG_COUNT" || name == "GIT_CONFIG_PARAMETERS" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_"):
		return "grading sets git's command-line configuration (gradingGitConfig: the agent's hooks and fsmonitor off)"
	case strings.EqualFold(name, "http_proxy") || strings.EqualFold(name, "https_proxy") || strings.EqualFold(name, "no_proxy") ||
		strings.EqualFold(name, "all_proxy"): // the names themselves, any case: HTTP_PROXY_PORT is the world's
		return "the sandbox routes traffic through its proxy"
	}
	if _, ok := sandbox.ProxyEnv("http://proxy")[name]; ok {
		return "the sandbox sets it so every client trusts its proxy's CA and uses its proxy"
	}
	for _, c := range creds {
		for _, v := range c.AgentEnv {
			if v == name {
				return "it carries credential " + c.Name + "'s placeholder"
			}
		}
		if _, ok := c.AgentTemplate[name]; ok {
			return "it carries credential " + c.Name + "'s template"
		}
	}
	return ""
}

// execEnv is an offline Exec's environment, built in one order, each layer over the one before:
// World.Env (rendered), the agent variables of the Exec's credentials, the Exec's Env, then the
// runner's own (SAX_RUN_ID, SAX_CASE, HOME, PATH, NODE_USE_ENV_PROXY, SAX_CHECKS). World.Env and
// Env can't set the runner's variables (World.Env not a credential's either), as at the sandbox's
// start: such a name fails the Exec rather than being silently replaced.
func (o *Offline) execEnv(s ExecSpec) (map[string]string, error) {
	env := map[string]string{}
	var wenv map[string]string
	if o.cfg.RenderEnv != nil {
		var err error
		if wenv, err = o.cfg.RenderEnv(TemplateContext{RunID: o.cfg.Record.RunID, Inboxes: o.cfg.Record.Inboxes,
			Services: ServiceAddrs(o.cfg.Services)}); err != nil {
			return nil, err
		}
	}
	for _, k := range sortedKeys(wenv) {
		if why := envOwned(k, o.cfg.Credentials); why != "" {
			return nil, fmt.Errorf("World.Env can't set %s: %s", k, why)
		}
		env[k] = wenv[k]
	}
	for _, name := range s.Creds {
		if o.cfg.CredEnv == nil {
			return nil, fmt.Errorf("credential %q isn't declared in the world", name)
		}
		ce, err := o.cfg.CredEnv(name, s.FreshPlaceholders)
		if err != nil {
			return nil, err
		}
		for k, v := range ce {
			env[k] = v
		}
	}
	for _, k := range sortedKeys(s.Env) {
		if why := envOwned(k, nil); why != "" {
			return nil, fmt.Errorf("Env can't set %s: %s", k, why)
		}
		env[k] = s.Env[k]
	}
	path := env["PATH"]
	for k, v := range o.offlineFixed() {
		env[k] = v
	}
	env["PATH"] = withSaxBin(path)
	return env, nil
}

// execKey identifies an offline Exec for the cache: a sha256 of the image, the command, the
// resolved environment, Stdin, Dir and the timeout.
func execKey(image string, cmd []string, env map[string]string, s ExecSpec) (string, error) {
	b, err := json.Marshal([]any{image, cmd, env, s.Stdin, s.Dir, s.Timeout.String()}) // maps marshal sorted
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// gradingDirs are the case's Grading at /grading and the suite's ReferenceLib at /reference-lib
// (each relative to suiteDir, "" for none), read-only, for grading commands and offline Exec.
func gradingDirs(suiteDir, grading, refLib string) ([]Mount, error) {
	var out []Mount
	add := func(rel, at, what string) error {
		if rel == "" {
			return nil
		}
		p, err := filepath.Abs(filepath.Join(suiteDir, rel))
		if err != nil {
			return err
		}
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			return fmt.Errorf("%s %s isn't a directory", what, rel)
		}
		out = append(out, Mount{Host: p, Container: at, ReadOnly: true})
		return nil
	}
	if err := add(grading, "/grading", "the case's Grading"); err != nil {
		return nil, err
	}
	if err := add(refLib, "/reference-lib", "the suite's ReferenceLib"); err != nil {
		return nil, err
	}
	return out, nil
}

// SavedCredEnv is a saved run's CredEnv: placeholders from the record, and a Signing
// credential's real values resolved through res (by its Secrets; nil for secrets.Default), read
// only when asked for.
func SavedCredEnv(r *rec.Record, creds []CredentialSpec, res *secrets.Resolver) func(name string, fresh bool) (map[string]string, error) {
	if res == nil {
		res = secrets.Default()
	}
	return func(name string, fresh bool) (map[string]string, error) {
		var decl *CredentialSpec
		for i := range creds {
			if creds[i].Name == name {
				decl = &creds[i]
			}
		}
		if decl == nil {
			return nil, fmt.Errorf("credential %q isn't declared in the world", name)
		}
		ph, real := map[string]string{}, map[string]string{}
		signing := decl.Flow == FlowSigning
		for _, part := range decl.agentParts() {
			ph[part] = r.Placeholders[decl.Name+"/"+part]
			if signing {
				ref := decl.Secrets[part]
				v, err := res.Get(context.Background(), ref)
				if err != nil {
					return nil, fmt.Errorf("credential %s: %v (a Signing credential's real value, for Exec)", decl.Name, err)
				}
				if v == "" {
					return nil, fmt.Errorf("credential %s: %s is not set (a Signing credential's real value, for Exec)", decl.Name, secrets.Shown(ref))
				}
				real[part] = v
			} else if ph[part] == "" {
				return nil, fmt.Errorf("credential %s: the record has no placeholder for %s", decl.Name, part)
			}
		}
		return agentVars(*decl, real, ph, fresh)
	}
}

// agentVars maps a credential's agent variables to values: a Signing credential's real ones,
// otherwise its placeholders, or fresh placeholders shaped like them (one per part, so a part's
// variable and its templates agree), and renders its AgentTemplate with the same values.
func agentVars(c CredentialSpec, real, ph map[string]string, fresh bool) (map[string]string, error) {
	vals := map[string]string{}
	value := func(part string) string {
		if v, ok := vals[part]; ok {
			return v
		}
		v := ph[part]
		switch {
		case c.Flow == FlowSigning:
			v = real[part]
		case fresh && v != "":
			// Shaped by the same example, so it keeps the same prefix, and never the recorded one.
			v = standin.For(c.PlaceholderLike[part], v)
		}
		vals[part] = v
		return v
	}
	out := map[string]string{}
	for _, part := range sortedKeys(c.AgentEnv) {
		out[c.AgentEnv[part]] = value(part)
	}
	for _, name := range sortedKeys(c.AgentTemplate) {
		v, err := RenderAgentTemplate(c.AgentTemplate[name], func(part string) (string, bool) {
			v := value(part)
			return v, v != ""
		})
		if err != nil {
			return nil, fmt.Errorf("credential %s, %s: %w", c.Name, name, err)
		}
		out[name] = v
	}
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
