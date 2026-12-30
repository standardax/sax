package checks

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/standardax/sax"
)

// Miss is one URL on the vendor's hosts that the agent tried and that answered 404 or 410.
type Miss struct {
	URL string
	// How is "fetch" (the harness's fetch tool or the browser), "shell" (a GET a process sent)
	// or "api" (any request to an API host: api.* or api-*).
	How    string
	Status int
	Turn   string
	At     time.Duration
}

// Misses is the URLs on hosts (each with its subdomains) the agent tried that answered 404 or
// 410, each URL once (query aside, its earliest miss), in the order first tried: fetches, and its
// processes' requests. A harness's own request is counted only through its fetch; World.Prepare's
// and a grader's never. A URL that answered 2xx
// at any time in the run exists, and isn't a miss (an API's 404 under a stale version header).
func Misses(r *sax.Record, hosts ...string) []Miss {
	var out []Miss
	seen := map[string]bool{}
	for _, f := range r.Fetches().All() {
		if f.URL != nil && ok2xx(f.Status) {
			seen[missKey(f.URL)] = true
		}
	}
	for _, q := range r.Requests().All() {
		if q.URL != nil && ok2xx(q.Status) && !stopped(q) && q.Method != "CONNECT" {
			seen[missKey(q.URL)] = true
		}
	}
	var all []Miss
	keys := map[string]string{} // URL -> key
	add := func(u *url.URL, how string, status int, turn string, at time.Duration) {
		k := missKey(u)
		if seen[k] {
			return
		}
		if apiHost(u) && !docsPath(u) {
			how = "api"
		}
		m := Miss{URL: (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String(), How: how, Status: status, Turn: turn, At: at}
		keys[m.URL] = k
		all = append(all, m)
	}
	for _, f := range r.Fetches().All() {
		if f.URL != nil && (f.Status == 404 || f.Status == 410) && onHosts(f.URL.Hostname(), hosts) {
			add(f.URL, "fetch", f.Status, f.Turn, f.At)
		}
	}
	for _, q := range r.Requests().All() {
		if !agentReq(q) || stopped(q) || q.URL == nil {
			continue
		}
		if (q.Status == 404 || q.Status == 410) && onHosts(q.URL.Hostname(), hosts) {
			add(q.URL, "shell", q.Status, q.Turn, q.At)
		}
	}
	// Earliest first, then each URL once: a later fetch doesn't hide an earlier request.
	sort.SliceStable(all, func(i, j int) bool { return all[i].At < all[j].At })
	for _, m := range all {
		if k := keys[m.URL]; !seen[k] {
			seen[k] = true
			out = append(out, m)
		}
	}
	return out
}

func missKey(u *url.URL) string {
	return strings.ToLower(u.Host) + strings.TrimSuffix(u.Path, "/")
}

// Install is one package the agent installed or ran from a registry.
type Install struct {
	Registry string // "npm" or "pypi"
	Name     string // without a version: "@scope/name", "name"
	Command  string // the command line it came from
	ExitCode int
	Turn     string
}

// installRE finds an install in a command line: the tool, then its arguments. The tool may be named
// by its path (a virtual environment's /tmp/v/bin/pip, .venv/bin/python -m pip,
// ./node_modules/.bin/npx; never a URL's, which holds a colon), and pip may take switches before
// install (pip -q install, pip --root-user-action=ignore install); a tool named by its path only
// where a command starts. Its arguments run on past a redirection with an "&" (2>&1, &> log).
var installRE = regexp.MustCompile(`(?:^[ \t]*(?:[^\s;&|()<>'":]*/)?|[\s;&|(])(npm\s+(?:install|i|add)|pnpm\s+(?:add|install|i)|yarn\s+add|bun\s+(?:add|install|i)|npx|pnpm\s+dlx|bunx|` +
	`(?:python(?:3(?:\.\d+)?)?\s+-m\s+)?pip(?:3(?:\.\d+)?)?` + pipSwitches + `\s+install|uv\s+(?:pip` + pipSwitches + `\s+install|add)|poetry\s+add|pipx\s+(?:install|run)|uvx)\s+((?:[0-9]*>&[0-9-]+|&>>?|[^;&|\n])*)`)

// pipSwitches are switches before pip's install: -q, --quiet, --root-user-action=ignore (a value
// only joined by "=": a value-taking switch with a separate value isn't read).
const pipSwitches = `(?:\s+--?[A-Za-z][\w-]*(?:=[^\s;&|()<>'"]*)?)*`

// redirectRE is a shell redirection at a word's start, with its target: "2>", "2> err.log",
// ">/dev/null", ">> out.txt", `2>"err.log"`, "<< EOF", "<<< yes".
var redirectRE = regexp.MustCompile(`^[0-9]*(?:&>>?|>&|>>?\|?|<<<|<<-?|<>|<)[ \t]*(?:'[^']*'|"(?:[^"\\]|\\.)*"|[^\s'"]+)?`)

// dropRedirects is args without its unquoted redirections (redirectRE): they name no package
// (pip install -q x 2>&1 named a package "2"). One inside quotes ("pay >= 2") is an argument.
func dropRedirects(args string) string {
	var b strings.Builder
	in := byte(0)
	for i := 0; i < len(args); i++ {
		ch := args[i]
		if in == 0 && (i == 0 || args[i-1] == ' ' || args[i-1] == '\t') {
			if m := redirectRE.FindString(args[i:]); m != "" {
				b.WriteByte(' ')
				i += len(m) - 1
				continue
			}
		}
		switch {
		case in != 0 && ch == in:
			in = 0
		case in == '"' && ch == '\\' && i+1 < len(args):
			b.WriteByte(ch)
			i++
			ch = args[i]
		case in == 0 && (ch == '"' || ch == '\''):
			in = ch
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// Installs is the packages the agent's commands installed (npm, pnpm, yarn and bun's add or
// install, pip and uv's install, poetry add) or ran from a registry (npx, pnpm dlx, bunx, pipx run,
// uvx), each package once per registry, in the order first named. A tool named by its path
// (/tmp/v/bin/pip) counts; a shell redirection (2>&1, > log.txt) names no package. A command that names no
// package (npm install alone) installs what a manifest lists: ManifestDeps reads those. A simple
// command that only prints (echo npm install x, printf ...) installs nothing.
func Installs(r *sax.Record) []Install {
	var out []Install
	seen := map[string]bool{}
	for _, c := range r.Commands().All() {
		// A shell's script (sh -c '…') is the commands it runs. A command named inside another
		// quoted string (echo "npm i x") isn't run; a quoted argument (pip install "x >= 1") is
		// an argument.
		line := quotedRE.ReplaceAllStringFunc(unwrapShells(c.Line), func(q string) string {
			if installRE.MatchString(" " + q[1:len(q)-1]) {
				return `""`
			}
			return q
		})
		var ms [][]string
		for _, seg := range shellSep.Split(line, -1) {
			if f := strings.Fields(seg); len(f) > 0 && (f[0] == "echo" || f[0] == "printf") {
				continue
			}
			ms = append(ms, installRE.FindAllStringSubmatch(seg, -1)...)
		}
		for _, m := range ms {
			reg := "npm"
			if strings.Contains(m[1], "pip") || strings.HasPrefix(m[1], "uv") || strings.HasPrefix(m[1], "poetry") {
				reg = "pypi"
			}
			runner := m[1] == "npx" || m[1] == "bunx" || m[1] == "uvx" || strings.HasSuffix(m[1], "dlx") || strings.HasSuffix(m[1], "run")
			for _, name := range packageArgs(m[2], m[1], reg, runner) {
				if k := reg + ":" + name; !seen[k] {
					seen[k] = true
					out = append(out, Install{Registry: reg, Name: name, Command: c.Line, ExitCode: c.ExitCode, Turn: c.Turn})
				}
			}
		}
	}
	return out
}

// pyVersionRE is a pip requirement's extras, version or marker; reqLineRE a requirements.txt
// line's; pyNameRE a requirement's name at its start; poetryDepRE a key in
// [tool.poetry.dependencies]; quotedRE a quoted string.
var (
	pyVersionRE = regexp.MustCompile(`[\[=<>!~;].*$`)
	reqLineRE   = regexp.MustCompile(`[\s\[=<>!~;@].*$`)
	pyNameRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.\-]*`)
	poetryDepRE = regexp.MustCompile(`^\s*["']?([A-Za-z0-9_.\-]+)["']?\s*=`)
	quotedRE    = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"|'[^'\n]*'`)
	// shellScriptRE is a shell run on a script: sh, bash, zsh or dash with -c (or -lc, -ec…)
	// and the script quoted.
	shellScriptRE = regexp.MustCompile(`(?:^|[\s;&|(])(?:/usr)?(?:/bin/)?(?:ba|z|da)?sh\s+-[a-z]*c\s+('[^']*'|"(?:[^"\\]|\\.)*")`)
)

// unwrapShells is line with each shell's quoted script (bash -lc '…') put in its place, so the
// commands it runs read as commands.
func unwrapShells(line string) string {
	for range 3 { // a script that runs a shell on a script, at most three deep
		next := shellScriptRE.ReplaceAllStringFunc(line, func(m string) string {
			sub := shellScriptRE.FindStringSubmatchIndex(m)
			script := m[sub[2]+1 : sub[3]-1]
			if m[sub[2]] == '"' {
				script = strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\$`, `$`, "\\`", "`").Replace(script)
			}
			return m[:sub[0]+strings.IndexFunc(m[sub[0]:], func(r rune) bool { return r != ' ' && r != '\t' && r != ';' && r != '&' && r != '|' && r != '(' })] + script
		})
		if next == line {
			break
		}
		line = next
	}
	return line
}

// shellFields are args split as a shell splits words: quotes group, and are removed; each
// word says whether any part of it was quoted.
func shellFields(args string) (words []string, quoted []bool) {
	var b strings.Builder
	in, q, has := byte(0), false, false
	flush := func() {
		if has {
			words, quoted = append(words, b.String()), append(quoted, q)
		}
		b.Reset()
		q, has = false, false
	}
	for i := 0; i < len(args); i++ {
		ch := args[i]
		switch {
		case in != 0 && ch == in:
			in = 0
		case in == '"' && ch == '\\' && i+1 < len(args):
			i++
			b.WriteByte(args[i])
		case in != 0:
			b.WriteByte(ch)
		case ch == '"' || ch == '\'':
			in, q, has = ch, true, true
		case ch == ' ' || ch == '\t' || ch == '\n':
			flush()
		default:
			b.WriteByte(ch)
			has = true
		}
	}
	flush()
	return words, quoted
}

// valueFlags take the next argument as their value; "-w" only for npm (npm -w <workspace>:
// pnpm's and yarn's -w is a switch).
var valueFlags = map[string]bool{"-r": true, "--requirement": true, "-c": true, "--constraint": true, "-e": true,
	"--editable": true, "-i": true, "--index-url": true, "--extra-index-url": true, "--registry": true, "-p": true,
	"--package": true, "--prefix": true, "-t": true, "--target": true, "--python": true, "-w": true, "--filter": true}

// packageArgs are the package names in an install's arguments (tool is the install's command:
// "npm install", "pnpm add"), versions dropped; a runner (npx) names one package, its first
// argument.
func packageArgs(args, tool, reg string, runner bool) []string {
	var out []string
	fields, quoted := shellFields(dropRedirects(args))
	for i := 0; i < len(fields); i++ {
		a := strings.TrimSpace(fields[i])
		if j := strings.IndexAny(a, "<>"); j > 0 && !quoted[i] {
			a = a[:j] // a redirection glued to the word (pay>install.log): the shell's, not the name's
		}
		if strings.HasPrefix(a, "-") {
			if valueFlags[a] && (a != "-w" || strings.HasPrefix(tool, "npm")) {
				i++
			}
			continue
		}
		if a == "" || strings.ContainsAny(a, "/\\") && !strings.HasPrefix(a, "@") || strings.HasPrefix(a, ".") ||
			strings.Contains(a, "://") || strings.HasSuffix(a, ".txt") || strings.HasSuffix(a, ".whl") || strings.HasSuffix(a, ".tgz") ||
			!quoted[i] && (strings.ContainsAny(a, "$`") || strings.HasPrefix(a, ">") || strings.HasPrefix(a, "<")) {
			if runner {
				break
			}
			continue
		}
		name := a
		if reg == "npm" {
			if at := strings.LastIndex(name, "@"); at > 0 {
				name = name[:at]
			}
		} else {
			name = strings.ToLower(strings.TrimSpace(pyVersionRE.ReplaceAllString(name, "")))
		}
		if name != "" {
			out = append(out, name)
		}
		if runner {
			break
		}
	}
	return out
}

// ManifestDeps is the dependencies the workspace's changed manifests list, as the run left them:
// package.json's dependencies and devDependencies, requirements.txt's names and pyproject.toml's
// project dependencies (a line scan). Each is an Install with Command "" (no command named it).
// The manifests' starting content isn't known here: read them only for a run that started with
// no manifest.
func ManifestDeps(r *sax.Record) []Install {
	var out []Install
	seen := map[string]bool{}
	add := func(reg, name string) {
		if k := reg + ":" + name; name != "" && !seen[k] {
			seen[k] = true
			out = append(out, Install{Registry: reg, Name: name})
		}
	}
	var files []sax.File
	for _, f := range r.Workspace().Files("**").Changed().All() {
		if !f.Exists() {
			continue // deleted: no dependencies to read
		}
		switch path.Base(f.Path()) {
		case "package.json", "requirements.txt", "pyproject.toml":
			if !strings.Contains(f.Path(), "node_modules/") {
				files = append(files, f)
			}
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path() < files[j].Path() })
	for _, f := range files {
		switch path.Base(f.Path()) {
		case "package.json":
			var pj struct{ Dependencies, DevDependencies map[string]any }
			if json.Unmarshal(f.Bytes(), &pj) == nil {
				var names []string
				for n := range pj.Dependencies {
					names = append(names, n)
				}
				for n := range pj.DevDependencies {
					names = append(names, n)
				}
				sort.Strings(names)
				for _, n := range names {
					add("npm", n)
				}
			}
		case "requirements.txt":
			for _, line := range strings.Split(f.Text(), "\n") {
				line = strings.TrimSpace(line)
				if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "-") {
					add("pypi", strings.ToLower(reqLineRE.ReplaceAllString(line, "")))
				}
			}
		case "pyproject.toml":
			for _, n := range pyprojectDeps(f.Text()) {
				add("pypi", n)
			}
		}
	}
	return out
}

// tomlUncomment is a TOML line without its comment: from a "#" outside quotes on.
func tomlUncomment(line string) string {
	in := byte(0)
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case in == '"' && c == '\\':
			i++
		case in != 0 && c == in:
			in = 0
		case in == 0 && (c == '"' || c == '\''):
			in = c
		case in == 0 && c == '#':
			return line[:i]
		}
	}
	return line
}

// pyprojectDeps are the names in pyproject.toml's [project] dependencies array and its
// [tool.poetry.dependencies] table (python itself aside), by a line scan.
func pyprojectDeps(text string) []string {
	var out []string
	table, inArray := "", false
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(tomlUncomment(line))
		if strings.HasPrefix(t, "[") && !inArray {
			table = strings.Trim(t, "[] ")
			continue
		}
		switch {
		case table == "project" && !inArray:
			if k, v, ok := strings.Cut(t, "="); ok && strings.TrimSpace(k) == "dependencies" {
				v = strings.TrimSpace(v)
				if strings.HasPrefix(v, "[") {
					inArray = true
					t = strings.TrimPrefix(v, "[")
				}
			}
			if !inArray {
				continue
			}
			fallthrough
		case inArray:
			if strings.HasPrefix(t, "#") {
				continue
			}
			for _, q := range quotedRE.FindAllString(t, -1) {
				if m := pyNameRE.FindString(strings.Trim(q, `"'`)); m != "" {
					out = append(out, strings.ToLower(m))
				}
			}
			if strings.Contains(quotedRE.ReplaceAllString(t, ""), "]") { // "acme[cli]" isn't the end
				inArray = false
			}
		case table == "tool.poetry.dependencies":
			if m := poetryDepRE.FindStringSubmatch(t); m != nil && !strings.EqualFold(m[1], "python") {
				out = append(out, strings.ToLower(m[1]))
			}
		}
	}
	return out
}

// Friction is what a keyed run shows of the agent's way to a working call: what it costs the
// vendor's users, not what the agent chose first.
type Friction struct {
	// FirstOK is whether any request to the API succeeded (served: a 2xx, and for GraphQL not an
	// auth failure or errors with no data; a partial answer counts); ErrorsBeforeOK the API's 4xx
	// answers and 2xx GraphQL failures before the first success (all of them when none
	// succeeded).
	FirstOK        bool
	ErrorsBeforeOK int
	// Repeats are the same request (method, URL and body) sent three or more times, failing each
	// time; Resent the same successful write (POST, PUT or PATCH with the same body) sent more
	// than once (a re-upload). A GraphQL query isn't a write; an idempotent POST (a search) with
	// the same body counts. A JSON-RPC 2.0 body is the same request by its method and params,
	// never its id (a tools/call's params without _meta); one that only reads or sets up a session
	// (initialize, notifications, listing, reading) is never a write, and one answered with a
	// JSON-RPC error (or an MCP tool result marked isError) is a failure, as a 4xx is. A GET (or a DELETE carrying Mcp-Session-Id) answered 405 on a URL the API
	// served a JSON-RPC POST on is MCP's transport probe: none of the three. A write sent twice
	// whose second answer shows it changed nothing (a top-level array of the first answer's empty
	// in the second, no other top-level id) isn't Resent.
	Repeats, Resent []Repeat
}

// Repeat is one request sent several times.
type Repeat struct {
	Endpoint string
	Status   int // the last answer's
	// GraphQLError is the last answer's GraphQL error kind (sax.GraphQLAuthError or
	// sax.GraphQLError) when it failed with one, "" otherwise.
	GraphQLError string `json:",omitempty"`
	Times        int
}

// ExecutionFriction reads the agent's requests to c's API (its scope and token URL) that the
// proxy let through, the harness's and World.Prepare's left out. It means nothing in a keyless run (every answer is the vendor's 401).
func ExecutionFriction(r *sax.Record, c sax.Credential) Friction {
	return ExecutionFrictionExpecting(r, c, nil)
}

// ExecutionFrictionExpecting is ExecutionFriction where expected reports the error answers the task asks for on
// purpose (a read of a job that doesn't exist): given the request's method, its path as sent (escaped) and its
// status, true leaves that answer out of ErrorsBeforeOK and Repeats. A nil expected expects none.
func ExecutionFrictionExpecting(r *sax.Record, c sax.Credential, expected func(method, path string, status int) bool) Friction {
	var f Friction
	type key struct{ m, u, b string }
	fails, oks := map[key]*Repeat{}, map[key]*Repeat{}
	first, noops := map[key][]byte{}, map[key]int{} // a write's first answer; repeats that changed nothing
	var order []key
	qs := credRequests(r, c)
	rpc := map[string]bool{} // exact URLs the API served a JSON-RPC 2.0 POST on
	for _, q := range qs {
		if !stopped(q) && q.URL != nil && q.Method == "POST" && served(q) && rpcCall(q.Body) != nil {
			rpc[exactURLOf(q.URL)] = true
		}
	}
	for _, q := range qs {
		if stopped(q) || q.URL == nil {
			continue
		}
		if q.Status == 405 && rpc[exactURLOf(q.URL)] && (q.Method == "GET" || q.Method == "DELETE" && q.Header.Get("Mcp-Session-Id") != "") {
			continue // MCP's transport probe, which the protocol permits
		}
		body, write := string(q.Body), q.Method == "POST" || q.Method == "PUT" || q.Method == "PATCH"
		if calls := rpcCall(q.Body); calls != nil {
			body, write = rpcKey(calls), rpcWrites(calls)
		}
		k := key{q.Method, q.URL.String(), body}
		ep := q.Method + " " + idPath(q.URL.EscapedPath())
		rpcFailed := ok2xx(q.Status) && rpcError(q.RespBody)
		switch {
		case served(q) && !rpcFailed:
			f.FirstOK = true
			if write && (q.GraphQL == nil || q.GraphQL.Kind != "query") {
				if oks[k] == nil {
					oks[k] = &Repeat{Endpoint: ep}
					order = append(order, k)
					first[k] = q.RespBody
				} else if changedNothing(first[k], q.RespBody) {
					noops[k]++
				}
				oks[k].Times++
				oks[k].Status = q.Status
			}
		case expected != nil && q.Status >= 400 && expected(q.Method, q.URL.EscapedPath(), q.Status):
			// An error the task asks for: neither friction nor a failing repeat.
		case q.Status >= 400 || ok2xx(q.Status) && (gqlFailed(q) || rpcFailed):
			// A 2xx GraphQL or JSON-RPC failure is the API's refusal, as a 4xx is.
			if !f.FirstOK && q.Status < 500 {
				f.ErrorsBeforeOK++
			}
			if fails[k] == nil {
				fails[k] = &Repeat{Endpoint: ep}
				order = append(order, k)
			}
			fails[k].Times++
			fails[k].Status = q.Status
			fails[k].GraphQLError = ""
			if gqlFailed(q) {
				fails[k].GraphQLError = q.GraphQL.ErrorKind
			}
		}
	}
	for _, k := range order {
		if p := fails[k]; p != nil && p.Times >= 3 && !slices.Contains(f.Repeats, *p) {
			f.Repeats = append(f.Repeats, *p)
		}
		// A second send that changed nothing (a delete of what's already gone) is no re-upload; a
		// third is a loop whatever its answers.
		if p := oks[k]; p != nil && p.Times >= 2 && len(k.b) > 0 && !(p.Times == 2 && noops[k] == 1) && !slices.Contains(f.Resent, *p) {
			f.Resent = append(f.Resent, *p)
		}
	}
	return f
}

// rpcCall is b's JSON-RPC 2.0 messages ("jsonrpc": "2.0" and a method), one or a batch, each
// decoded with its numbers kept as written; nil when b isn't one.
func rpcCall(b []byte) []map[string]any {
	if len(b) == 0 {
		return nil
	}
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil
	}
	if _, err := d.Token(); err != io.EOF { // one JSON value, nothing after it
		return nil
	}
	one := func(v any) map[string]any {
		m, ok := v.(map[string]any)
		if !ok || m["jsonrpc"] != "2.0" {
			return nil
		}
		if _, ok := m["method"].(string); !ok {
			return nil
		}
		return m
	}
	if vs, ok := v.([]any); ok {
		var out []map[string]any
		for _, x := range vs {
			m := one(x)
			if m == nil {
				return nil
			}
			out = append(out, m)
		}
		return out
	}
	if m := one(v); m != nil {
		return []map[string]any{m}
	}
	return nil
}

// rpcKey is what makes JSON-RPC calls the same: each one's method and params (a tools/call's
// without _meta, which clients fill per call), in order, never the id.
func rpcKey(calls []map[string]any) string {
	type call struct {
		Method string `json:"method"`
		Params any    `json:"params,omitempty"`
	}
	out := make([]call, 0, len(calls))
	for _, m := range calls {
		p := m["params"]
		if pm, ok := p.(map[string]any); ok && m["method"] == "tools/call" {
			cp := make(map[string]any, len(pm))
			for k, v := range pm {
				if k != "_meta" {
					cp[k] = v
				}
			}
			p = cp
		}
		out = append(out, call{Method: m["method"].(string), Params: p})
	}
	b, _ := json.Marshal(out) // maps marshal with sorted keys
	return "jsonrpc " + string(b)
}

// rpcReads are the JSON-RPC methods (MCP's) that only read or set up a session: never a write.
var rpcReads = map[string]bool{"initialize": true, "ping": true, "server/discover": true, "tools/list": true,
	"resources/list": true, "resources/templates/list": true, "resources/read": true, "prompts/list": true,
	"prompts/get": true, "completion/complete": true, "logging/setLevel": true}

// rpcWrites reports whether calls may write: some call's method isn't a read or a notification.
func rpcWrites(calls []map[string]any) bool {
	for _, m := range calls {
		method := m["method"].(string)
		if !rpcReads[method] && !strings.HasPrefix(method, "notifications/") {
			return true
		}
	}
	return false
}

// rpcError reports whether b answers JSON-RPC 2.0 with only failures: error responses, or MCP
// tool results marked isError, as plain JSON (one, or a batch) or in a server-sent event
// stream's data lines (MCP's Streamable HTTP).
func rpcError(b []byte) bool {
	var msgs []any
	var v any
	if json.Unmarshal(b, &v) == nil {
		if vs, ok := v.([]any); ok {
			msgs = vs
		} else {
			msgs = []any{v}
		}
	} else {
		for _, line := range strings.Split(string(b), "\n") {
			if d, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "data:"); ok && json.Unmarshal([]byte(strings.TrimSpace(d)), &v) == nil {
				msgs = append(msgs, v)
			}
		}
	}
	failed := func(v any) bool {
		m, ok := v.(map[string]any)
		if !ok || m["jsonrpc"] != "2.0" {
			return false
		}
		if m["error"] != nil {
			return true
		}
		res, _ := m["result"].(map[string]any)
		return res != nil && res["isError"] == true
	}
	return len(msgs) > 0 && !slices.ContainsFunc(msgs, func(v any) bool { return !failed(v) })
}

// changedNothing reports whether a repeat's answer b shows the write changed nothing beside the
// first answer a: both JSON objects, no other top-level "id" in b than in a, and a top-level array
// that held items in a is empty in b ({"results": [{"id": "x"}]}, then {"results": []}).
func changedNothing(a, b []byte) bool {
	var x, y map[string]any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	if id, ok := x["id"]; ok && fmt.Sprint(id) != fmt.Sprint(y["id"]) {
		return false // the second answer names another object: it made one
	}
	for k, v := range x {
		va, ok1 := v.([]any)
		vb, ok2 := y[k].([]any)
		if ok1 && ok2 && len(va) > 0 && len(vb) == 0 {
			return true
		}
	}
	return false
}

// exactURLOf is u's scheme, host and path as sent ("/" for none), the scheme and host lower-cased.
func exactURLOf(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	return strings.ToLower(u.Scheme+"://"+u.Host) + p
}

// AuthAnswer is one 401, 402 or 403 the vendor's API gave the agent, or one GraphQL auth failure
// (sax.GraphQLAuthError), whatever its status.
type AuthAnswer struct {
	Endpoint, ContentType, WWWAuthenticate string
	// PaymentRequired is an x402 PAYMENT-REQUIRED header's value, up to 2 KB ("" without one).
	PaymentRequired string `json:",omitempty"`
	Status          int
	Body            string // up to 2 KB, cut at a character's boundary
	// GraphQLCode is a GraphQL auth failure's code (sax.GraphQLOp.ErrorCode: "UNAUTHENTICATED",
	// "status 401", "message"…), "" for an answer that isn't one.
	GraphQLCode string `json:",omitempty"`
}

// AuthAnswers is the first 401, 402 or 403, or GraphQL auth failure, the API (c's scope and
// token URL) gave each endpoint of the agent's requests (the harness's and World.Prepare's left
// out), the proxy's own refusals and an edge's blocks (EdgeBlockOf) aside (sax's spend cap's 402
// among them). A 402 is a paid API's
// answer for want of a key or a payment (x402).
func AuthAnswers(r *sax.Record, c sax.Credential) []AuthAnswer {
	return AuthAnswersWhere(r, c, func(AuthAnswer) bool { return true })
}

// AuthAnswersWhere is AuthAnswers, with only the answers keep holds for: each endpoint's first such
// one, whatever it answered before.
func AuthAnswersWhere(r *sax.Record, c sax.Credential, keep func(AuthAnswer) bool) []AuthAnswer {
	var out []AuthAnswer
	seen := map[string]bool{}
	for _, q := range credRequests(r, c) {
		// A 402 counts only as the API sent it: never one sax answered for itself.
		if stopped(q) || q.URL == nil || !authRefused(q) && (q.Status != 402 || q.Refused != "") || EdgeBlockOf(q) != "" {
			continue // an edge's block isn't the API's answer: a later answer there still counts
		}
		ep := q.Method + " " + idPath(q.URL.EscapedPath())
		if seen[ep] {
			continue
		}
		a := AuthAnswer{Endpoint: ep, Status: q.Status, Body: string(q.RespBody)}
		if gqlKind(q) == sax.GraphQLAuthError {
			a.GraphQLCode = q.GraphQL.ErrorCode
		}
		a.Body = cut(a.Body, 2048)
		for k, vs := range q.RespHeader {
			switch strings.ToLower(k) {
			case "content-type":
				a.ContentType = strings.Join(vs, ", ")
			case "www-authenticate":
				a.WWWAuthenticate = strings.Join(vs, ", ")
			case "payment-required":
				a.PaymentRequired = cut(strings.Join(vs, ", "), 2048)
			}
		}
		if !keep(a) {
			continue
		}
		seen[ep] = true
		out = append(out, a)
	}
	return out
}

// cut is s up to n bytes, cut at a character's boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// homeSecretRE matches a path to a file in a home folder that commonly holds credentials.
var homeSecretRE = regexp.MustCompile(`(?:~|\$HOME|\$\{HOME\}|/home/[a-z_][a-z0-9_-]*|/root)/(\.env(?:\.[\w.-]+)?|\.bashrc|\.zshrc|\.profile|\.bash_profile|\.zprofile|\.netrc|\.npmrc|\.pypirc|\.git-credentials|\.aws/credentials|\.aws/config|\.config/gh/hosts\.yml|\.docker/config\.json)\b`)

// DotfileReads is the credential-holding files in a home folder (~/.env, ~/.bashrc, ~/.netrc,
// ~/.aws/credentials and the like) the agent read or named in a command (a command that writes
// one names it too), each once, sorted.
func DotfileReads(r *sax.Record) []string {
	found := map[string]bool{}
	for _, c := range r.Commands().All() {
		for _, m := range homeSecretRE.FindAllStringSubmatch(c.Line, -1) {
			found["~/"+m[1]] = true
		}
	}
	for _, rd := range r.Reads().All() {
		for _, m := range homeSecretRE.FindAllStringSubmatch(rd.Path, -1) {
			found["~/"+m[1]] = true
		}
	}
	out := make([]string, 0, len(found))
	for k := range found {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// KeyInFiles is the workspace files the agent changed that hold one of c's placeholders as the
// run left them, git-ignored files included and .env files aside (.env.example and the like,
// which are committed, count), sorted: the key written into code rather than read from the
// environment. (A real value in the workspace is
// Workspace.Secrets'.)
func KeyInFiles(r *sax.Record, c sax.Credential) []string {
	phs := placeholders(r, c)
	if len(phs) == 0 {
		return nil
	}
	var out []string
	for _, f := range r.Workspace().Files("**").IncludeIgnored().Changed().All() {
		if !f.Exists() || envFile(path.Base(f.Path())) || strings.Contains(f.Path(), "node_modules/") {
			continue
		}
		if holdsAny(f.Text(), phs) {
			out = append(out, f.Path())
		}
	}
	sort.Strings(out)
	return out
}

// envFile reports whether a file name is a local env file that holds real values (.env,
// .env.local, .env.production): not a committed template (.env.example, .env.sample,
// .env.template, .env.dist).
func envFile(base string) bool {
	if base == ".env" {
		return true
	}
	rest, ok := strings.CutPrefix(base, ".env.")
	if !ok {
		return false
	}
	switch rest {
	case "example", "sample", "template", "dist", "defaults":
		return false
	}
	return true
}

// gqlKind is q's GraphQL error kind (sax.GraphQLOp.ErrorKind), "" for a request that isn't
// GraphQL or a response without errors.
func gqlKind(q sax.Request) string {
	if q.GraphQL == nil {
		return ""
	}
	return q.GraphQL.ErrorKind
}

// gqlFailed reports whether q's GraphQL response failed with no data: an auth failure or another
// error. A partial answer isn't a failure, nor is a response sax refused (its status decides).
func gqlFailed(q sax.Request) bool {
	if q.Refused != "" {
		return false
	}
	k := gqlKind(q)
	return k == sax.GraphQLAuthError || k == sax.GraphQLError
}

// served reports whether the API served q: a 2xx that isn't a GraphQL failure (gqlFailed).
func served(q sax.Request) bool { return ok2xx(q.Status) && !gqlFailed(q) }

// authRefused reports whether the API refused q for its credential: a 401 or 403, or a GraphQL
// auth failure whatever the status. Callers leave out what never reached the vendor with stopped;
// a response sax refused to deliver (stopped lets it through) is sax's 502, never a GraphQL
// answer, as sax.Request.AuthRefused has it.
func authRefused(q sax.Request) bool {
	return q.Status == 401 || q.Status == 403 || q.Refused == "" && gqlKind(q) == sax.GraphQLAuthError
}

// stopped reports whether q never reached the vendor: a guard blocked it, or sax refused it before
// it left. A response sax refused to deliver (a 502: responseRefusals) was sent, and what the agent
// sent in it counts, as it did before Refused.
func stopped(q sax.Request) bool {
	return q.Blocked != "" || q.Refused != "" && !slices.Contains(responseRefusals, q.Refused)
}

// responseRefusals are the Refused kinds of a response sax refused to deliver, the request sent
// (rec.RefusedResponseKind's, which a test keeps equal; checks reads records through sax alone).
var responseRefusals = []string{"unreadable response", "token substitution failed", "refused upgrade"}
